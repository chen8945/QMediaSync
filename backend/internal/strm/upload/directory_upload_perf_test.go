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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
)

func TestPerfDirectoryUpload(t *testing.T) {
	prevAppLog := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = prevAppLog })

	const (
		numRules       = 16
		writesPerFile  = 10
		totalWriteOps  = 2000 // 8 rules * 13 files + 8 rules * 12 files = 200 files * 10 writes
		expectedUnique = 200
	)

	tmpDir := t.TempDir()
	testDB, err := gorm.Open(sqlite.Open(filepath.Join(tmpDir, "directory_upload.db")+"?_pragma=journal_mode(WAL)&_pragma=synchronous(OFF)&_pragma=busy_timeout(5000)"), &gorm.Config{
		Logger: logger.Discard,
	})
	if err != nil {
		t.Fatalf("open sqlite failed: %v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("sqlDB failed: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer func() { _ = sqlDB.Close() }()

	prevDB := db.Db
	db.Db = testDB
	defer func() { db.Db = prevDB }()

	if err := db.Db.AutoMigrate(&models.SyncPath{}, &models.DirectoryUploadRule{}); err != nil {
		t.Fatalf("migrate failed: %v", err)
	}

	var trackCandidateCalls atomic.Int64
	_ = db.Db.Callback().Query().After("gorm:query").Register("perf_directory_upload_count", func(tx *gorm.DB) {
		trackCandidateCalls.Add(1)
	})

	svc := NewService(ServiceOptions{})
	rules := make([]*models.DirectoryUploadRule, numRules)
	watchers := make([]RuleWatcher, numRules)
	subDirs := make([]string, numRules)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	for i := range numRules {
		sp := &models.SyncPath{
			BaseModel: models.BaseModel{ID: uint(i + 1)},
			BaseCid:   fmt.Sprintf("bench-dir-upload-root-%02d", i),
			SyncPathStrm: models.SyncPathStrm{
				VideoExt: `["mp4","mkv"]`,
				MetaExt:  `["nfo"]`,
			},
		}
		if err := db.Db.Create(sp).Error; err != nil {
			t.Fatalf("create syncpath failed: %v", err)
		}
		ruleRoot := filepath.Join(tmpDir, fmt.Sprintf("rule-%02d", i))
		sub := filepath.Join(ruleRoot, "sub")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatalf("mkdir failed: %v", err)
		}
		subDirs[i] = sub
		spID := sp.ID
		rule := &models.DirectoryUploadRule{
			BaseModel:   models.BaseModel{ID: uint(i + 1)},
			SyncPathId:  &spID,
			Enabled:     true,
			MonitorPath: ruleRoot,
			Recursive:   true,
			WatchMode:   models.DirectoryUploadWatchModeFSNotify,
		}
		rules[i] = rule
		w, err := NewFSNotifyRuleWatcher(svc, rule)
		if err != nil {
			t.Fatalf("NewFSNotifyRuleWatcher failed: %v", err)
		}
		if err := w.Start(ctx); err != nil {
			t.Fatalf("watcher Start failed: %v", err)
		}
		watchers[i] = w
	}
	defer func() {
		for _, w := range watchers {
			_ = w.Close()
		}
	}()

	trackCandidateCalls.Store(0)
	baseFDs, baseInotify := perftest.CountProcFDs()

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	var (
		errTracker    perftest.AtomicErrorTracker
		peakFDs       atomic.Int64
		peakInotify   atomic.Int64
		peakHeapInuse atomic.Uint64
	)
	peakFDs.Store(int64(baseFDs))
	peakInotify.Store(int64(baseInotify))

	monitorStop := make(chan struct{})
	var monWG sync.WaitGroup
	monWG.Add(1)
	go func() {
		defer monWG.Done()
		tk := time.NewTicker(20 * time.Millisecond)
		defer tk.Stop()
		var ms runtime.MemStats
		for {
			select {
			case <-monitorStop:
				return
			case <-tk.C:
				fds, ino := perftest.CountProcFDs()
				for cur := peakFDs.Load(); int64(fds) > cur && !peakFDs.CompareAndSwap(cur, int64(fds)); cur = peakFDs.Load() {
				}
				for cur := peakInotify.Load(); int64(ino) > cur && !peakInotify.CompareAndSwap(cur, int64(ino)); cur = peakInotify.Load() {
				}
				runtime.ReadMemStats(&ms)
				for cur := peakHeapInuse.Load(); ms.HeapInuse > cur && !peakHeapInuse.CompareAndSwap(cur, ms.HeapInuse); cur = peakHeapInuse.Load() {
				}
			}
		}
	}()

	payload := make([]byte, 256)
	for i := range payload {
		payload[i] = byte('A' + (i % 26))
	}

	perWorkerWriteLat := make([][]int64, numRules)
	start := time.Now()
	var wg sync.WaitGroup
	for r := range numRules {
		filesForRule := 12
		if r < 8 {
			filesForRule = 13
		}
		perWorkerWriteLat[r] = make([]int64, 0, filesForRule*writesPerFile)
		wg.Add(1)
		go func(rid, nFiles int) {
			defer wg.Done()
			for f := range nFiles {
				fpath := filepath.Join(subDirs[rid], fmt.Sprintf("clip-%02d-%03d.mp4", rid, f))
				for w := range writesPerFile {
					opStart := time.Now()
					fp, err := os.OpenFile(fpath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
					if err != nil {
						errTracker.RecordError(err)
						continue
					}
					_, werr := fp.Write(payload)
					cerr := fp.Close()
					dur := time.Since(opStart).Nanoseconds()
					perWorkerWriteLat[rid] = append(perWorkerWriteLat[rid], dur)
					if werr != nil {
						errTracker.RecordError(werr)
					} else if cerr != nil {
						errTracker.RecordError(cerr)
					} else {
						errTracker.RecordSuccess()
					}
					_ = w
				}
			}
		}(r, filesForRule)
	}
	wg.Wait()
	writeElapsed := time.Since(start)

	waitDeadline := time.Now().Add(15 * time.Second)
	var trackedUnique int
	for time.Now().Before(waitDeadline) {
		trackedUnique = 0
		for i := range numRules {
			trackedUnique += len(svc.queue.PendingPaths(uint(i + 1)))
		}
		if trackedUnique >= expectedUnique {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	lastCalls := trackCandidateCalls.Load()
	quiescentSince := time.Now()
	for time.Now().Before(waitDeadline) {
		time.Sleep(25 * time.Millisecond)
		cur := trackCandidateCalls.Load()
		if cur != lastCalls {
			lastCalls = cur
			quiescentSince = time.Now()
		} else if time.Since(quiescentSince) >= 150*time.Millisecond {
			break
		}
	}
	totalElapsed := time.Since(start) - 150*time.Millisecond
	if totalElapsed < writeElapsed {
		totalElapsed = writeElapsed
	}

	close(monitorStop)
	monWG.Wait()

	memStats := perftest.SnapshotMem(memBefore)
	allLat := make([]int64, 0, totalWriteOps)
	for _, s := range perWorkerWriteLat {
		allLat = append(allLat, s...)
	}

	errStats := errTracker.Snapshot()
	calls := trackCandidateCalls.Load()
	var coalesceRatio float64
	if calls > 0 {
		coalesceRatio = float64(totalWriteOps) / float64(calls)
	}
	if trackedUnique < expectedUnique {
		errTracker.RecordError(fmt.Errorf("incomplete tracking: got %d/%d", trackedUnique, expectedUnique))
		errStats = errTracker.Snapshot()
	}

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "directory-upload",
		Variant:        "v75",
		DurationMs:     float64(totalElapsed.Nanoseconds()) / 1e6,
		Throughput:     float64(totalWriteOps) / totalElapsed.Seconds(),
		ThroughputUnit: "events/s",
		LatencyMs:      perftest.ComputeLatency(allLat),
		Errors:         errStats,
		Mem:            memStats,
		Extra: map[string]any{
			"rules":                  numRules,
			"raw_write_events":       totalWriteOps,
			"expected_unique_files":  expectedUnique,
			"tracked_unique_files":   trackedUnique,
			"track_candidate_calls":  calls,
			"dedup_coalesce_ratio":   coalesceRatio,
			"write_phase_ms":         float64(writeElapsed.Nanoseconds()) / 1e6,
			"base_fd_count":          baseFDs,
			"peak_fd_count":          peakFDs.Load(),
			"base_inotify_instances": baseInotify,
			"peak_inotify_instances": peakInotify.Load(),
			"peak_heap_inuse_mb":     float64(peakHeapInuse.Load()) / (1024 * 1024),
		},
	})
}
