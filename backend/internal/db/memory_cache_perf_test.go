//go:build perf

package db

import (
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/perftest"
)

func TestPerfMemoryCache(t *testing.T) {
	prevAppLog := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = prevAppLog })

	const (
		workers    = 64
		totalOps   = 500000
		cacheBytes = 20 * 1024 * 1024
		keySpace   = 8192
		payloadSz  = 1024
	)

	c := NewCache(cacheBytes)

	keys := make([]string, keySpace)
	for i := range keySpace {
		keys[i] = fmt.Sprintf("qms:bench:memory-cache:media:item:%06d", i)
	}
	payload := make([]byte, payloadSz)
	for i := range payload {
		payload[i] = byte('a' + (i % 26))
	}
	for i := range keySpace {
		if err := c.Set(keys[i], payload, 300); err != nil {
			t.Fatalf("prewarm set failed: %v", err)
		}
	}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	var (
		errTracker perftest.AtomicErrorTracker
		getOps     atomic.Int64
		getHits    atomic.Int64
		setOps     atomic.Int64
		delOps     atomic.Int64
	)

	perWorkerSamples := make([][]int64, workers)
	baseOps := totalOps / workers
	rem := totalOps % workers

	var wg sync.WaitGroup
	start := time.Now()
	for w := range workers {
		n := baseOps
		if w < rem {
			n++
		}
		samples := make([]int64, n)
		perWorkerSamples[w] = samples
		wg.Add(1)
		go func(wid, ops int, lat []int64) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(20260401, uint64(wid+1)))
			for i := range ops {
				key := keys[rng.IntN(keySpace)]
				p := rng.IntN(100)
				opStart := time.Now()
				switch {
				case p < 80:
					v := c.Get(key)
					getOps.Add(1)
					if v != nil {
						getHits.Add(1)
					}
					errTracker.RecordSuccess()
				case p < 95:
					err := c.Set(key, payload, 300)
					setOps.Add(1)
					if err != nil {
						errTracker.RecordError(err)
					} else {
						errTracker.RecordSuccess()
					}
				default:
					c.Delete(key)
					delOps.Add(1)
					errTracker.RecordSuccess()
				}
				lat[i] = time.Since(opStart).Nanoseconds()
			}
		}(w, n, samples)
	}
	wg.Wait()
	elapsed := time.Since(start)

	memStats := perftest.SnapshotMem(memBefore)
	allSamples := make([]int64, 0, totalOps)
	for _, s := range perWorkerSamples {
		allSamples = append(allSamples, s...)
	}

	errStats := errTracker.Snapshot()
	gOps := getOps.Load()
	var hitRate float64
	if gOps > 0 {
		hitRate = float64(getHits.Load()) * 100.0 / float64(gOps)
	}
	throughput := float64(errStats.TotalOps) / elapsed.Seconds()

	extra := map[string]any{
		"workers":       workers,
		"cache_mb":      20,
		"payload_bytes": payloadSz,
		"get_ops":       gOps,
		"get_hits":      getHits.Load(),
		"hit_rate_pct":  hitRate,
		"set_ops":       setOps.Load(),
		"delete_ops":    delOps.Load(),
		"bytes_per_op":  (memStats.TotalAllocMB * 1024 * 1024) / float64(errStats.TotalOps),
		"allocs_per_op": float64(memStats.Mallocs) / float64(errStats.TotalOps),
	}

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "memory-cache",
		Variant:        "v75",
		DurationMs:     float64(elapsed.Nanoseconds()) / 1e6,
		Throughput:     throughput,
		ThroughputUnit: "ops/s",
		LatencyMs:      perftest.ComputeLatency(allSamples),
		Errors:         errStats,
		Mem:            memStats,
		Extra:          extra,
	})
}
