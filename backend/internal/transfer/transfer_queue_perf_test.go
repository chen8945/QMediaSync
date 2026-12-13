//go:build perf

package transfer

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
)

func TestPerfTransferQueue(t *testing.T) {
	h := perfdb.OpenProductionBenchDB(t, "transfer-queue")
	if _, err := migration.InitDB(); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}

	const (
		dlCount       = 1000
		ulCount       = 1000
		dlConcurrency = 8
		ulConcurrency = 4
		idleWindow    = 15 * time.Second
	)

	// Seed 1,000 pending download tasks + 1,000 pending upload tasks.
	dlTasks := make([]*models.DbDownloadTask, dlCount)
	for i := range dlCount {
		dlTasks[i] = &models.DbDownloadTask{
			AccountId:      1,
			SyncPathId:     1,
			SourceType:     models.SourceTypeLocal,
			RemoteFileId:   fmt.Sprintf("dl-fid-%05d", i),
			FileName:       fmt.Sprintf("meta_%05d.nfo", i),
			RemotePath:     "/remote/movies",
			RemoteFullPath: fmt.Sprintf("/remote/movies/meta_%05d.nfo", i),
			LocalFullPath:  fmt.Sprintf("/tmp/bench/dl/meta_%05d.nfo", i),
			Source:         models.DownloadSourceLocalFile,
			Status:         models.DownloadStatusPending,
			Size:           4096,
		}
	}
	if err := db.Db.CreateInBatches(dlTasks, 200).Error; err != nil {
		t.Fatalf("seed download tasks failed: %v", err)
	}

	ulTasks := make([]*models.DbUploadTask, ulCount)
	for i := range ulCount {
		ulTasks[i] = &models.DbUploadTask{
			AccountId:      1,
			SyncPathId:     1,
			SourceType:     models.SourceTypeLocal,
			Source:         models.UploadSourceStrm,
			FileName:       fmt.Sprintf("sub_%05d.ass", i),
			LocalFullPath:  fmt.Sprintf("/tmp/bench/ul/sub_%05d.ass", i),
			RemoteFullPath: fmt.Sprintf("/remote/movies/sub_%05d.ass", i),
			Status:         models.UploadStatusPending,
			FileSize:       2048,
		}
	}
	if err := db.Db.CreateInBatches(ulTasks, 200).Error; err != nil {
		t.Fatalf("seed upload tasks failed: %v", err)
	}

	var errTracker perftest.DetailedErrorTracker
	claimLatMu := sync.Mutex{}
	claimLatNs := make([]int64, 0, dlCount+ulCount)
	dlClaimLatNs := make([]int64, 0, dlCount)
	ulClaimLatNs := make([]int64, 0, ulCount)

	var dlDone atomic.Int64
	var ulDone atomic.Int64
	var dlDoneAtNs atomic.Int64
	var ulDoneAtNs atomic.Int64
	allDoneCh := make(chan struct{})
	var allDoneOnce sync.Once
	checkAllDone := func() {
		if dlDone.Load() >= dlCount && ulDone.Load() >= ulCount {
			allDoneOnce.Do(func() { close(allDoneCh) })
		}
	}

	dq := NewDownloadQueue(dlConcurrency)
	// Remove artificial rate.Limiter(8/s) sleep so we measure queue dispatch & DB claim throughput cleanly.
	dq.Queue.prepareFn = nil
	dq.Queue.runFn = func(ctx context.Context, task *models.DbDownloadTask) {
		t0 := time.Now()
		claimed := dq.Claim(ctx, task)
		claimNs := time.Since(t0).Nanoseconds()
		if !claimed {
			return
		}
		// 0ms mock executor: immediately persist completion via production Complete().
		task.Complete()
		claimLatMu.Lock()
		claimLatNs = append(claimLatNs, claimNs)
		dlClaimLatNs = append(dlClaimLatNs, claimNs)
		claimLatMu.Unlock()
		errTracker.RecordSuccess()
		if n := dlDone.Add(1); n == dlCount {
			dlDoneAtNs.Store(time.Now().UnixNano())
		}
		checkAllDone()
	}

	uq := NewUploadQueue(ulConcurrency)
	uq.Queue.runFn = func(ctx context.Context, task *models.DbUploadTask) {
		t0 := time.Now()
		claimed, err := task.ClaimPendingUpload(ctx)
		claimNs := time.Since(t0).Nanoseconds()
		if err != nil {
			errTracker.RecordError(err)
			return
		}
		if !claimed {
			return
		}
		// 0ms mock executor: immediately persist completion via production Complete().
		task.Complete()
		claimLatMu.Lock()
		claimLatNs = append(claimLatNs, claimNs)
		ulClaimLatNs = append(ulClaimLatNs, claimNs)
		claimLatMu.Unlock()
		errTracker.RecordSuccess()
		if n := ulDone.Add(1); n == ulCount {
			ulDoneAtNs.Store(time.Now().UnixNano())
		}
		checkAllDone()
	}

	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = dq.Shutdown(shutdownCtx)
		_ = uq.Shutdown(shutdownCtx)
	})

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	// Sub-phase 1: Full-load dispatch of 2,000 tasks (1,000 DL + 1,000 UL).
	h.ResetCounters()
	sub1Start := time.Now()
	dq.Start()
	uq.Start()
	// Trigger v75 event-driven immediate wakeup upon pending task availability.
	dq.Signal()
	uq.Signal()

	select {
	case <-allDoneCh:
	case <-time.After(180 * time.Second):
		t.Fatalf("transfer-queue full-load dispatch timed out: dl=%d/%d ul=%d/%d", dlDone.Load(), dlCount, ulDone.Load(), ulCount)
	}
	sub1Dur := time.Since(sub1Start)
	// Wait briefly for the final workers' defer signal to settle.
	time.Sleep(150 * time.Millisecond)

	sub1SQL := h.SQL.SQLCount.Load()
	sub1Tx := h.Tx.TxCount.Load()
	sub1SQLErrs := h.SQL.Errors.Snapshot()
	sub1SQLErrSamples := h.SQL.Errors.Samples()

	dlDurMs := float64(dlDoneAtNs.Load()-sub1Start.UnixNano()) / 1e6
	ulDurMs := float64(ulDoneAtNs.Load()-sub1Start.UnixNano()) / 1e6
	sub1DurMs := float64(sub1Dur.Nanoseconds()) / 1e6

	// Sub-phase 2: 15-second idle backoff observation (0 pending tasks).
	h.ResetCounters()
	idleStart := time.Now()
	time.Sleep(idleWindow)
	idleElapsedMs := float64(time.Since(idleStart).Nanoseconds()) / 1e6
	idleSQL := h.SQL.SQLCount.Load()
	idleTx := h.Tx.TxCount.Load()
	idleSQLErrs := h.SQL.Errors.Snapshot()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := dq.Shutdown(shutdownCtx); err != nil {
		errTracker.RecordError(err)
	}
	if err := uq.Shutdown(shutdownCtx); err != nil {
		errTracker.RecordError(err)
	}

	memStats := perftest.SnapshotMem(memBefore)
	opErrs := errTracker.Snapshot()

	mergedErrs := opErrs
	totalSQLErrCount := sub1SQLErrs.ErrorCount + idleSQLErrs.ErrorCount
	if totalSQLErrCount > mergedErrs.ErrorCount {
		mergedErrs.ErrorCount = totalSQLErrCount
		mergedErrs.DeadlockCount = max(mergedErrs.DeadlockCount, sub1SQLErrs.DeadlockCount+idleSQLErrs.DeadlockCount)
		mergedErrs.SQLiteBusyCount = max(mergedErrs.SQLiteBusyCount, sub1SQLErrs.SQLiteBusyCount+idleSQLErrs.SQLiteBusyCount)
		mergedErrs.TimeoutCount = max(mergedErrs.TimeoutCount, sub1SQLErrs.TimeoutCount+idleSQLErrs.TimeoutCount)
		mergedErrs.OtherErrorCount = max(mergedErrs.OtherErrorCount, sub1SQLErrs.OtherErrorCount+idleSQLErrs.OtherErrorCount)
		if mergedErrs.TotalOps > 0 {
			mergedErrs.ErrorRatePct = perftest.Round4(float64(mergedErrs.ErrorCount) * 100.0 / float64(mergedErrs.TotalOps))
		}
	}

	samples := errTracker.Samples()
	if len(samples) == 0 {
		samples = sub1SQLErrSamples
	}

	totalTasks := dlDone.Load() + ulDone.Load()
	result := perftest.RoundResult{
		Scenario:       "transfer-queue",
		Variant:        h.Variant,
		DurationMs:     perftest.Round4(sub1DurMs),
		Throughput:     perftest.Round4(float64(totalTasks) / (sub1DurMs / 1000.0)),
		ThroughputUnit: "tasks/s",
		LatencyMs:      perftest.ComputeLatency(claimLatNs),
		Errors:         mergedErrs,
		Mem:            memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"skip_default_transaction": h.SkipTx,
			"db_size_mb":               h.DBSizeMB(),
			"sql_count":                sub1SQL,
			"tx_count":                 sub1Tx,
			"dl_completed":             dlDone.Load(),
			"ul_completed":             ulDone.Load(),
			"dl_duration_ms":           perftest.Round4(dlDurMs),
			"ul_duration_ms":           perftest.Round4(ulDurMs),
			"dl_tps":                   perftest.Round4(float64(dlDone.Load()) / (dlDurMs / 1000.0)),
			"ul_tps":                   perftest.Round4(float64(ulDone.Load()) / (ulDurMs / 1000.0)),
			"dl_claim_latency_ms":      perftest.ComputeLatency(dlClaimLatNs),
			"ul_claim_latency_ms":      perftest.ComputeLatency(ulClaimLatNs),
			"idle_window_ms":           perftest.Round4(idleElapsedMs),
			"idle_sql_count":           idleSQL,
			"idle_tx_count":            idleTx,
			"idle_sql_per_sec":         perftest.Round4(float64(idleSQL) / (idleElapsedMs / 1000.0)),
			"sub1_sql_errors":          sub1SQLErrs,
			"idle_sql_errors":          idleSQLErrs,
			"error_samples":            samples,
		},
	}
	perftest.EmitResult(t, result)
}
