//go:build perf

package directoryupload

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
)

func TestPerfDirectoryUploadScanStability(t *testing.T) {
	prevAppLog := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = prevAppLog })

	fileCount := 5000
	if raw := strings.TrimSpace(os.Getenv("QMS_BENCH_STABILITY_FILES")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			fileCount = parsed
		}
	}
	const subDirCount = 50

	variant := strings.TrimSpace(os.Getenv("QMS_BENCH_VARIANT"))
	if variant == "" {
		variant = "v75"
	}

	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	monitorRoot := filepath.Join(t.TempDir(), "watch")
	subDirs := make([]string, subDirCount)
	for i := range subDirCount {
		subDir := filepath.Join(monitorRoot, fmt.Sprintf("series-%02d", i/10), fmt.Sprintf("season-%02d", i%10))
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatalf("mkdir nested dir failed: %v", err)
		}
		subDirs[i] = subDir
	}

	payload := []byte("perf-stability-video-fixture")
	relPaths := make([]string, fileCount)
	fingerprints := make([]string, fileCount)
	baseTime := clock.Now()
	for i := range fileCount {
		subIdx := i % subDirCount
		name := fmt.Sprintf("ep-%05d.mkv", i)
		fullPath := filepath.Join(subDirs[subIdx], name)
		if err := os.WriteFile(fullPath, payload, 0o644); err != nil {
			t.Fatalf("seed file %d failed: %v", i, err)
		}
		if err := os.Chtimes(fullPath, baseTime, baseTime); err != nil {
			t.Fatalf("chtimes file %d failed: %v", i, err)
		}
		relPaths[i] = fmt.Sprintf("series-%02d/season-%02d/%s", subIdx/10, subIdx%10, name)
		fingerprints[i] = models.BuildDirectoryUploadSourceFingerprint(int64(len(payload)), baseTime.UnixNano())
	}

	rule := &models.DirectoryUploadRule{
		BaseModel:                models.BaseModel{ID: 1},
		Enabled:                  true,
		MonitorPath:              monitorRoot,
		Recursive:                true,
		VideoExtsJSON:            `["mp4","mkv"]`,
		ProcessedCacheTTLSeconds: 600,
	}
	svc := NewService(ServiceOptions{Now: clock.Now})

	var errTracker perftest.DetailedErrorTracker

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	totalStart := time.Now()

	// Phase 1: Full nested scan with snapshot + stability tracking.
	scanStart := time.Now()
	scanRes, err := svc.scanRootWithSnapshotAndTrack(context.Background(), rule, monitorRoot, func(_ string, path string, _ string, _ int64) {
		svc.queue.Track(rule.ID, path)
	})
	scanDur := time.Since(scanStart)
	if err != nil {
		errTracker.RecordError(err)
		t.Fatalf("scanRootWithSnapshotAndTrack failed: %v", err)
	}
	if scanRes.Accepted != fileCount {
		t.Fatalf("scan accepted = %d, want %d", scanRes.Accepted, fileCount)
	}
	errTracker.RecordSuccessN(int64(scanRes.Accepted))

	// Phase 2: StabilityQueue.Check ticks (1 initial baseline tick + 3 stable ticks after 15s window).
	stabilityStart := time.Now()
	tickLatNs := make([]int64, 0, 4)
	var readyTotal int
	for tick := range 4 {
		if tick == 1 {
			clock.Add(time.Duration(models.DirectoryUploadDefaultStabilitySeconds) * time.Second)
		}
		t0 := time.Now()
		ready, checkErr := svc.queue.Check(rule)
		tickLatNs = append(tickLatNs, time.Since(t0).Nanoseconds())
		if checkErr != nil {
			errTracker.RecordError(checkErr)
			t.Fatalf("StabilityQueue.Check tick %d failed: %v", tick+1, checkErr)
		}
		readyTotal += len(ready)
		errTracker.RecordSuccessN(int64(fileCount))
	}
	stabilityDur := time.Since(stabilityStart)
	if readyTotal != fileCount {
		t.Fatalf("stabilized files = %d, want %d", readyTotal, fileCount)
	}
	if pending := svc.queue.PendingPaths(rule.ID); len(pending) != 0 {
		t.Fatalf("remaining pending paths = %d, want 0", len(pending))
	}

	// Phase 3: 5,000-event unique trackRecentlyQueued burst + 5,000 dedup hits.
	burstLatNs := make([]int64, 0, fileCount*2)
	burstStart := time.Now()
	for i := range fileCount {
		t0 := time.Now()
		dup := svc.trackRecentlyQueued(rule, relPaths[i], fingerprints[i])
		burstLatNs = append(burstLatNs, time.Since(t0).Nanoseconds())
		if dup {
			errTracker.RecordError(fmt.Errorf("unexpected duplicate on first insert %s", relPaths[i]))
		} else {
			errTracker.RecordSuccess()
		}
	}
	for i := range fileCount {
		t0 := time.Now()
		dup := svc.trackRecentlyQueued(rule, relPaths[i], fingerprints[i])
		burstLatNs = append(burstLatNs, time.Since(t0).Nanoseconds())
		if !dup {
			errTracker.RecordError(fmt.Errorf("expected duplicate hit on %s", relPaths[i]))
		} else {
			errTracker.RecordSuccess()
		}
	}
	burstDur := time.Since(burstStart)
	totalDur := time.Since(totalStart)

	memStats := perftest.SnapshotMem(memBefore)
	errStats := errTracker.Snapshot()
	if errStats.ErrorCount > 0 {
		t.Fatalf("dir-upload-stability recorded %d errors: %v", errStats.ErrorCount, errTracker.Samples())
	}

	totalOps := int64(fileCount) + int64(fileCount*4) + int64(fileCount*2)
	totalDurMs := float64(totalDur.Nanoseconds()) / 1e6
	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "dir-upload-stability",
		Variant:        variant,
		DurationMs:     perftest.Round4(totalDurMs),
		Throughput:     perftest.Round4(float64(totalOps) / totalDur.Seconds()),
		ThroughputUnit: "ops/s",
		LatencyMs:      perftest.ComputeLatency(burstLatNs),
		Errors:         errStats,
		Mem:            memStats,
		Extra: map[string]any{
			"files_seeded":              fileCount,
			"subdirs":                   subDirCount,
			"files_scanned":             scanRes.Accepted,
			"files_stabilized":          readyTotal,
			"recently_queued_events":    fileCount * 2,
			"scan_duration_ms":          perftest.Round4(float64(scanDur.Nanoseconds()) / 1e6),
			"stability_duration_ms":     perftest.Round4(float64(stabilityDur.Nanoseconds()) / 1e6),
			"stability_tick_latency_ms": perftest.ComputeLatency(tickLatNs),
			"recently_queued_burst_ms":  perftest.Round4(float64(burstDur.Nanoseconds()) / 1e6),
			"error_samples":             errTracker.Samples(),
		},
	})
}
