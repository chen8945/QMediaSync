//go:build perf

package configruntime

import (
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/perftest"
)

func TestPerfConfigRuntime(t *testing.T) {
	const (
		readers       = 64
		writers       = 4
		totalReads    = 1000000
		totalWrites   = 2000
		readsPerWrite = totalReads / totalWrites
	)

	store := NewStore()
	base := DefaultAppSettingsSnapshot()
	base.StrmDefaults.Cron = "0 */6 * * *"
	base.StrmDefaults.MinVideoSizeBytes = 100 * 1024 * 1024
	base.StrmDefaults.StrmBaseURL = "http://127.0.0.1:12333"
	base.StrmDefaults.ExcludeNames = []string{"@eaDir", ".DS_Store", "Thumbs.db", "sample"}
	base.StrmDefaults.ExcludeNameRegex = []string{`(?i)^trailer`, `(?i)\.tmp$`}
	base.Playback.MultiPlaybackEnabled = true
	base.Playback.StrmPreloadEnabled = true
	store.Publish(base)

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	var (
		errTracker   perftest.AtomicErrorTracker
		readCounter  atomic.Int64
		writeCounter atomic.Int64
		sink         atomic.Int64
	)

	writeTriggers := make(chan int, totalWrites)
	perReaderSamples := make([][]int64, readers)
	perWriterSamples := make([][]int64, writers)

	var readerWG sync.WaitGroup
	var writerWG sync.WaitGroup

	start := time.Now()

	for w := range writers {
		perWriterSamples[w] = make([]int64, 0, totalWrites/writers+16)
		writerWG.Add(1)
		go func(wid int) {
			defer writerWG.Done()
			for seq := range writeTriggers {
				next := base
				next.StrmDefaults.StrmBaseURL = fmt.Sprintf("http://127.0.0.1:%d", 12333+(seq%100))
				next.StrmDefaults.LocalProxy = seq % 2
				next.StrmDefaults.VideoExts = slices.Clone(base.StrmDefaults.VideoExts)
				next.StrmDefaults.MetaExts = slices.Clone(base.StrmDefaults.MetaExts)
				next.StrmDefaults.ExcludeNames = slices.Clone(base.StrmDefaults.ExcludeNames)
				next.StrmDefaults.ExcludeNameRegex = slices.Clone(base.StrmDefaults.ExcludeNameRegex)
				wStart := time.Now()
				pub := store.Publish(next)
				dur := time.Since(wStart).Nanoseconds()
				perWriterSamples[wid] = append(perWriterSamples[wid], dur)
				sink.Add(int64(pub.Generation))
				writeCounter.Add(1)
				errTracker.RecordSuccess()
			}
		}(w)
	}

	baseReads := totalReads / readers
	remReads := totalReads % readers
	for r := range readers {
		n := baseReads
		if r < remReads {
			n++
		}
		samples := make([]int64, n)
		perReaderSamples[r] = samples
		readerWG.Add(1)
		go func(ops int, lat []int64) {
			defer readerWG.Done()
			var localSink int64
			for i := range ops {
				opStart := time.Now()
				snap := store.Current()
				lat[i] = time.Since(opStart).Nanoseconds()
				localSink += int64(len(snap.StrmDefaults.VideoExts) + len(snap.StrmDefaults.MetaExts) + int(snap.Generation))
				errTracker.RecordSuccess()
				done := readCounter.Add(1)
				if done%int64(readsPerWrite) == 0 {
					idx := int(done / int64(readsPerWrite))
					if idx <= totalWrites {
						writeTriggers <- idx
					}
				}
			}
			sink.Add(localSink)
		}(n, samples)
	}

	readerWG.Wait()
	close(writeTriggers)
	writerWG.Wait()
	elapsed := time.Since(start)

	memStats := perftest.SnapshotMem(memBefore)
	readSamples := make([]int64, 0, totalReads)
	for _, s := range perReaderSamples {
		readSamples = append(readSamples, s...)
	}
	writeSamples := make([]int64, 0, totalWrites)
	for _, s := range perWriterSamples {
		writeSamples = append(writeSamples, s...)
	}

	errStats := errTracker.Snapshot()
	rOps := readCounter.Load()
	wOps := writeCounter.Load()
	totalAllocBytes := memStats.TotalAllocMB * 1024 * 1024

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "config-runtime",
		Variant:        "v75",
		DurationMs:     float64(elapsed.Nanoseconds()) / 1e6,
		Throughput:     float64(rOps) / elapsed.Seconds(),
		ThroughputUnit: "reads/s",
		LatencyMs:      perftest.ComputeLatency(readSamples),
		Errors:         errStats,
		Mem:            memStats,
		Extra: map[string]any{
			"readers":          readers,
			"writers":          writers,
			"read_ops":         rOps,
			"write_ops":        wOps,
			"write_qps":        float64(wOps) / elapsed.Seconds(),
			"write_latency_ms": perftest.ComputeLatency(writeSamples),
			"bytes_per_op":     totalAllocBytes / float64(rOps+wOps),
			"allocs_per_op":    float64(memStats.Mallocs) / float64(rOps+wOps),
			"final_generation": store.Current().Generation,
			"sink_checksum":    sink.Load(),
		},
	})
}
