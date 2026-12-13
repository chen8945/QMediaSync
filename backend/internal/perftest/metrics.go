//go:build perf

package perftest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

type LatencyStats struct {
	Count  int     `json:"count"`
	MinMs  float64 `json:"min_ms"`
	P50Ms  float64 `json:"p50_ms"`
	P95Ms  float64 `json:"p95_ms"`
	P99Ms  float64 `json:"p99_ms"`
	MaxMs  float64 `json:"max_ms"`
	MeanMs float64 `json:"mean_ms"`
}

type MemStats struct {
	AllocMB      float64 `json:"alloc_mb"`
	TotalAllocMB float64 `json:"total_alloc_mb"`
	HeapInuseMB  float64 `json:"heap_inuse_mb"`
	HeapObjects  uint64  `json:"heap_objects"`
	NumGC        uint32  `json:"num_gc"`
	Mallocs      uint64  `json:"mallocs"`
	RSSMB        float64 `json:"rss_mb"`
	PeakRSSMB    float64 `json:"peak_rss_mb"`
}

type ErrorStats struct {
	TotalOps        int64   `json:"total_ops"`
	SuccessOps      int64   `json:"success_ops"`
	ErrorCount      int64   `json:"error_count"`
	ErrorRatePct    float64 `json:"error_rate_pct"`
	DeadlockCount   int64   `json:"deadlock_count"`
	SQLiteBusyCount int64   `json:"sqlite_busy_count"`
	TimeoutCount    int64   `json:"timeout_count"`
	OtherErrorCount int64   `json:"other_error_count"`
}

type RoundResult struct {
	Scenario       string         `json:"scenario"`
	Variant        string         `json:"variant"`
	DurationMs     float64        `json:"duration_ms"`
	Throughput     float64        `json:"throughput"`
	ThroughputUnit string         `json:"throughput_unit"`
	LatencyMs      LatencyStats   `json:"latency_ms"`
	Errors         ErrorStats     `json:"errors"`
	Mem            MemStats       `json:"mem"`
	Extra          map[string]any `json:"extra,omitempty"`
}

type AtomicErrorTracker struct {
	totalOps        atomic.Int64
	successOps      atomic.Int64
	errorCount      atomic.Int64
	deadlockCount   atomic.Int64
	sqliteBusyCount atomic.Int64
	timeoutCount    atomic.Int64
	otherErrorCount atomic.Int64
}

func (e *AtomicErrorTracker) RecordSuccess() {
	e.totalOps.Add(1)
	e.successOps.Add(1)
}

func (e *AtomicErrorTracker) RecordSuccessN(n int64) {
	e.totalOps.Add(n)
	e.successOps.Add(n)
}

func (e *AtomicErrorTracker) RecordError(err error) {
	e.totalOps.Add(1)
	e.errorCount.Add(1)
	if err == nil {
		e.otherErrorCount.Add(1)
		return
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "deadlock") || strings.Contains(msg, "40p01"):
		e.deadlockCount.Add(1)
	case strings.Contains(msg, "sqlite_busy") || strings.Contains(msg, "database is locked") || strings.Contains(msg, "database table is locked"):
		e.sqliteBusyCount.Add(1)
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded"):
		e.timeoutCount.Add(1)
	default:
		e.otherErrorCount.Add(1)
	}
}

func (e *AtomicErrorTracker) Snapshot() ErrorStats {
	total := e.totalOps.Load()
	errCnt := e.errorCount.Load()
	var rate float64
	if total > 0 {
		rate = float64(errCnt) * 100.0 / float64(total)
	}
	return ErrorStats{
		TotalOps:        total,
		SuccessOps:      e.successOps.Load(),
		ErrorCount:      errCnt,
		ErrorRatePct:    round4(rate),
		DeadlockCount:   e.deadlockCount.Load(),
		SQLiteBusyCount: e.sqliteBusyCount.Load(),
		TimeoutCount:    e.timeoutCount.Load(),
		OtherErrorCount: e.otherErrorCount.Load(),
	}
}

func ComputeLatency(samplesNs []int64) LatencyStats {
	n := len(samplesNs)
	if n == 0 {
		return LatencyStats{}
	}
	cp := make([]int64, n)
	copy(cp, samplesNs)
	slices.Sort(cp)
	var sum float64
	for _, v := range cp {
		sum += float64(v)
	}
	pct := func(p float64) float64 {
		idx := int(math.Ceil(p*float64(n))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= n {
			idx = n - 1
		}
		return round6(float64(cp[idx]) / 1e6)
	}
	return LatencyStats{
		Count:  n,
		MinMs:  round6(float64(cp[0]) / 1e6),
		P50Ms:  pct(0.50),
		P95Ms:  pct(0.95),
		P99Ms:  pct(0.99),
		MaxMs:  round6(float64(cp[n-1]) / 1e6),
		MeanMs: round6((sum / float64(n)) / 1e6),
	}
}

func SnapshotMem(before runtime.MemStats) MemStats {
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	var totalAllocDelta uint64
	if after.TotalAlloc >= before.TotalAlloc {
		totalAllocDelta = after.TotalAlloc - before.TotalAlloc
	}
	var mallocsDelta uint64
	if after.Mallocs >= before.Mallocs {
		mallocsDelta = after.Mallocs - before.Mallocs
	}
	var numGCDelta uint32
	if after.NumGC >= before.NumGC {
		numGCDelta = after.NumGC - before.NumGC
	}
	rssMB, peakRSSMB := readProcRSSMB()
	return MemStats{
		AllocMB:      round4(float64(after.Alloc) / (1024 * 1024)),
		TotalAllocMB: round4(float64(totalAllocDelta) / (1024 * 1024)),
		HeapInuseMB:  round4(float64(after.HeapInuse) / (1024 * 1024)),
		HeapObjects:  after.HeapObjects,
		NumGC:        numGCDelta,
		Mallocs:      mallocsDelta,
		RSSMB:        round4(rssMB),
		PeakRSSMB:    round4(peakRSSMB),
	}
}

func readProcRSSMB() (float64, float64) {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, 0
	}
	var rssKB, hwmKB float64
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if v, err := strconv.ParseFloat(fields[1], 64); err == nil {
					rssKB = v
				}
			}
		} else if strings.HasPrefix(line, "VmHWM:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if v, err := strconv.ParseFloat(fields[1], 64); err == nil {
					hwmKB = v
				}
			}
		}
	}
	return rssKB / 1024.0, hwmKB / 1024.0
}

func CountProcFDs() (total int, inotify int) {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return 0, 0
	}
	total = len(entries)
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err != nil {
			continue
		}
		if strings.Contains(target, "inotify") {
			inotify++
		}
	}
	return total, inotify
}

func EmitResult(t *testing.T, r RoundResult) {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal perf result failed: %v", err)
	}
	fmt.Printf("PERF_RESULT:%s\n", string(b))
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func round6(v float64) float64 {
	return math.Round(v*1000000) / 1000000
}
