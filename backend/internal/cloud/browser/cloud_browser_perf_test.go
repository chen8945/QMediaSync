//go:build perf

package browser

import (
	"context"
	"fmt"
	"math/rand/v2"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/perftest"
)

func makeBenchBrowserBatch(path string) Batch {
	items := make([]*FileItem, 20)
	for i := range items {
		items[i] = &FileItem{
			Id:         fmt.Sprintf("%s/f-%02d", path, i),
			Name:       fmt.Sprintf("movie-%02d.mkv", i),
			Size:       1024 * 1024 * int64(i+1),
			ModifiedAt: 1730000000000,
		}
	}
	return Batch{
		Items:      items,
		Total:      20,
		TotalExact: true,
	}
}

func TestPerfCloudBrowser(t *testing.T) {
	const (
		workers           = 64
		totalOps          = 100000
		maxItems          = 200
		hotPathsCount     = 160
		coldPathsCount    = 60
		distinctStormPath = 10000
	)

	cache := NewBatchCache(maxItems, 180*time.Second)

	hotKeys := make([]CacheKey, hotPathsCount)
	for i := range hotPathsCount {
		p := fmt.Sprintf("/media/hot/dir-%03d", i)
		hotKeys[i] = CacheKey{
			SourceType: "openlist", AccountID: 1, Path: p,
			SortBy: "name", SortOrder: "asc", FoldersFirst: true, Filter: "all",
			BatchStart: 0, BatchSize: 50,
		}
		cache.Set(hotKeys[i], makeBenchBrowserBatch(p), time.Now())
	}

	coldKeys := make([]CacheKey, coldPathsCount)
	for i := range coldPathsCount {
		p := fmt.Sprintf("/media/cold/dir-%03d", i)
		coldKeys[i] = CacheKey{
			SourceType: "openlist", AccountID: 1, Path: p,
			SortBy: "name", SortOrder: "asc", FoldersFirst: true, Filter: "all",
			BatchStart: 0, BatchSize: 50,
		}
	}

	stormPaths := make([]string, distinctStormPath)
	for i := range distinctStormPath {
		stormPaths[i] = fmt.Sprintf("/media/storm/sub-%02d/dir-%05d", i%100, i)
	}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	var (
		errTracker      perftest.AtomicErrorTracker
		hitOps          atomic.Int64
		coldOps         atomic.Int64
		coldCacheHits   atomic.Int64
		invalidateOps   atomic.Int64
		upstreamFetches atomic.Int64
		invSeq          atomic.Int64
	)

	perWorkerSamples := make([][]int64, workers)
	baseOps := totalOps / workers
	rem := totalOps % workers
	ctx := context.Background()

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
			rng := rand.New(rand.NewPCG(20260402, uint64(wid+1)))
			for i := range ops {
				p := rng.IntN(100)
				opStart := time.Now()
				switch {
				case p < 60:
					key := hotKeys[rng.IntN(hotPathsCount)]
					_, _, err := cache.getOrFetch(ctx, key, false, func(context.Context) (Batch, error) {
						upstreamFetches.Add(1)
						time.Sleep(500 * time.Microsecond)
						return makeBenchBrowserBatch(key.Path), nil
					})
					hitOps.Add(1)
					if err != nil {
						errTracker.RecordError(err)
					} else {
						errTracker.RecordSuccess()
					}
				case p < 80:
					key := coldKeys[rng.IntN(coldPathsCount)]
					_, fromCache, err := cache.getOrFetch(ctx, key, false, func(context.Context) (Batch, error) {
						upstreamFetches.Add(1)
						time.Sleep(500 * time.Microsecond)
						return makeBenchBrowserBatch(key.Path), nil
					})
					coldOps.Add(1)
					if fromCache {
						coldCacheHits.Add(1)
					}
					if err != nil {
						errTracker.RecordError(err)
					} else {
						errTracker.RecordSuccess()
					}
				default:
					seq := invSeq.Add(1) - 1
					if seq%2 == 0 {
						path := stormPaths[int(seq/2)%distinctStormPath]
						cache.InvalidatePathTree("openlist", 1, path)
					} else {
						path := coldKeys[int(seq/2)%coldPathsCount].Path
						cache.InvalidatePathTree("openlist", 1, path)
					}
					invalidateOps.Add(1)
					errTracker.RecordSuccess()
				}
				lat[i] = time.Since(opStart).Nanoseconds()
			}
		}(w, n, samples)
	}
	wg.Wait()
	elapsed := time.Since(start)

	memLive := perftest.SnapshotMem(memBefore)
	runtime.GC()
	var afterGC runtime.MemStats
	runtime.ReadMemStats(&afterGC)
	retainedHeapInuseMB := float64(afterGC.HeapInuse) / (1024 * 1024)
	retainedAllocMB := float64(afterGC.Alloc) / (1024 * 1024)

	cache.mu.Lock()
	treesLen := len(cache.trees)
	pathsLen := len(cache.paths)
	viewsLen := len(cache.views)
	itemsLen := len(cache.items)
	cache.mu.Unlock()

	allSamples := make([]int64, 0, totalOps)
	for _, s := range perWorkerSamples {
		allSamples = append(allSamples, s...)
	}

	errStats := errTracker.Snapshot()
	fetches := upstreamFetches.Load()
	missOps := coldOps.Load() - coldCacheHits.Load()
	var coalesceRatio float64
	if fetches > 0 {
		coalesceRatio = float64(missOps) / float64(fetches)
	}

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "cloud-browser",
		Variant:        "v75",
		DurationMs:     float64(elapsed.Nanoseconds()) / 1e6,
		Throughput:     float64(errStats.TotalOps) / elapsed.Seconds(),
		ThroughputUnit: "ops/s",
		LatencyMs:      perftest.ComputeLatency(allSamples),
		Errors:         errStats,
		Mem:            memLive,
		Extra: map[string]any{
			"workers":                     workers,
			"max_items":                   maxItems,
			"hit_ops":                     hitOps.Load(),
			"cold_ops":                    coldOps.Load(),
			"cold_cache_hits":             coldCacheHits.Load(),
			"cold_miss_ops":               missOps,
			"invalidate_ops":              invalidateOps.Load(),
			"upstream_fetches":            fetches,
			"singleflight_coalesce_ratio": coalesceRatio,
			"trees_map_len":               treesLen,
			"paths_map_len":               pathsLen,
			"views_map_len":               viewsLen,
			"items_len":                   itemsLen,
			"retained_heap_inuse_mb":      retainedHeapInuseMB,
			"retained_alloc_mb":           retainedAllocMB,
		},
	})
}
