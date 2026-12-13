//go:build perf

package app

import (
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
)

func TestPerfRequestStatWriter(t *testing.T) {
	h := perfdb.OpenProductionBenchDB(t, "request-stat-writer")
	if _, err := migration.InitDB(); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}

	const (
		producers   = 32
		totalEvents = 20000
		perProducer = totalEvents / producers // 625
	)

	writer := NewRequestStatWriter()
	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	h.ResetCounters()
	perWorkerLat := make([][]int64, producers)
	for i := range producers {
		perWorkerLat[i] = make([]int64, perProducer)
	}

	baseTs := helpers.NowUnixMilli()
	totalStart := time.Now()
	var wg sync.WaitGroup
	for p := range producers {
		wg.Add(1)
		go func(pid int) {
			defer wg.Done()
			lats := perWorkerLat[pid]
			for j := range perProducer {
				t0 := time.Now()
				writer.Enqueue(baseTs+int64(j), fmt.Sprintf("/open/ufile/files?p=%d&i=%d", pid, j), "GET", int64(15+j%50), j%20 == 0)
				lats[j] = time.Since(t0).Nanoseconds()
			}
		}(p)
	}
	wg.Wait()
	enqueueDur := time.Since(totalStart)

	drainStart := time.Now()
	writer.Close()
	closeDrainDur := time.Since(drainStart)
	totalDur := time.Since(totalStart)

	sqlCount := h.SQL.SQLCount.Load()
	txCount := h.Tx.TxCount.Load()
	sqlErrs := h.SQL.Errors.Snapshot()
	sqlSamples := h.SQL.Errors.Samples()

	var persisted int64
	if err := db.Db.Model(&models.RequestStat{}).Count(&persisted).Error; err != nil {
		t.Fatalf("count request_stats failed: %v", err)
	}
	dropped := int64(writer.DroppedCount())
	dropRatePct := perftest.Round4(float64(dropped) * 100.0 / float64(totalEvents))

	allLat := make([]int64, 0, totalEvents)
	for _, s := range perWorkerLat {
		allLat = append(allLat, s...)
	}

	var errTracker perftest.DetailedErrorTracker
	errTracker.RecordSuccessN(persisted + dropped)
	if missing := int64(totalEvents) - (persisted + dropped); missing > 0 {
		for range missing {
			errTracker.RecordError(fmt.Errorf("missing request_stat row after drain"))
		}
	}
	opErrs := errTracker.Snapshot()
	if sqlErrs.ErrorCount > opErrs.ErrorCount {
		opErrs.ErrorCount = sqlErrs.ErrorCount
		opErrs.DeadlockCount = max(opErrs.DeadlockCount, sqlErrs.DeadlockCount)
		opErrs.SQLiteBusyCount = max(opErrs.SQLiteBusyCount, sqlErrs.SQLiteBusyCount)
		opErrs.TimeoutCount = max(opErrs.TimeoutCount, sqlErrs.TimeoutCount)
		opErrs.OtherErrorCount = max(opErrs.OtherErrorCount, sqlErrs.OtherErrorCount)
		if opErrs.TotalOps > 0 {
			opErrs.ErrorRatePct = perftest.Round4(float64(opErrs.ErrorCount) * 100.0 / float64(opErrs.TotalOps))
		}
	}

	samples := errTracker.Samples()
	if len(samples) == 0 {
		samples = sqlSamples
	}

	memStats := perftest.SnapshotMem(memBefore)
	totalDurMs := float64(totalDur.Nanoseconds()) / 1e6
	enqueueDurMs := float64(enqueueDur.Nanoseconds()) / 1e6
	closeDrainDurMs := float64(closeDrainDur.Nanoseconds()) / 1e6

	result := perftest.RoundResult{
		Scenario:       "request-stat-writer",
		Variant:        h.Variant,
		DurationMs:     perftest.Round4(totalDurMs),
		Throughput:     perftest.Round4(float64(persisted) / (totalDurMs / 1000.0)),
		ThroughputUnit: "rows/s",
		LatencyMs:      perftest.ComputeLatency(allLat),
		Errors:         opErrs,
		Mem:            memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"skip_default_transaction": h.SkipTx,
			"db_size_mb":               h.DBSizeMB(),
			"sql_count":                sqlCount,
			"tx_count":                 txCount,
			"injected_total":           totalEvents,
			"persisted_rows":           persisted,
			"dropped_count":            dropped,
			"drop_rate_pct":            dropRatePct,
			"enqueue_duration_ms":      perftest.Round4(enqueueDurMs),
			"close_drain_ms":           perftest.Round4(closeDrainDurMs),
			"sql_errors":               sqlErrs,
			"error_samples":            samples,
		},
	}
	perftest.EmitResult(t, result)
}
