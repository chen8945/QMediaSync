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

func TestPerfUploadBackoffScale(t *testing.T) {
	h := perfdb.OpenProductionBenchDB(t, "upload-backoff")
	if _, err := migration.InitDB(); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}

	const (
		cooledStatus5Count = 2000
		healthyStatus0Cnt  = 500
		dueStatus5Count    = 10
		probeCalls         = 50
		concurrency        = 4
	)

	// Seed 2,000 status-5 tasks (IDs 1..2000) placed into backoff, followed by 500 healthy status-0 tasks and 10 due status-5 tasks.
	cooledTasks := make([]*models.DbUploadTask, cooledStatus5Count)
	for i := range cooledStatus5Count {
		cooledTasks[i] = &models.DbUploadTask{
			AccountId:      1,
			SyncPathId:     1,
			SourceType:     models.SourceType115,
			Source:         models.UploadSourceStrm,
			FileName:       fmt.Sprintf("cooled_%05d.mkv", i),
			LocalFullPath:  fmt.Sprintf("/tmp/bench/backoff/cooled_%05d.mkv", i),
			RemoteFullPath: fmt.Sprintf("/remote/backoff/cooled_%05d.mkv", i),
			RemotePathId:   "parent-backoff",
			RemoteFileId:   fmt.Sprintf("fid-cooled-%05d", i),
			RemotePickCode: fmt.Sprintf("pc-cooled-%05d", i),
			Status:         models.UploadStatusRemoteCompletedPendingFinalize,
			UploadResult:   models.UploadResultMultipartUploaded,
			FileSize:       4096,
		}
	}
	if err := db.Db.CreateInBatches(cooledTasks, 200).Error; err != nil {
		t.Fatalf("seed cooled status-5 tasks failed: %v", err)
	}

	healthyTasks := make([]*models.DbUploadTask, healthyStatus0Cnt)
	for i := range healthyStatus0Cnt {
		healthyTasks[i] = &models.DbUploadTask{
			AccountId:      1,
			SyncPathId:     1,
			SourceType:     models.SourceTypeLocal,
			Source:         models.UploadSourceStrm,
			FileName:       fmt.Sprintf("healthy_%05d.nfo", i),
			LocalFullPath:  fmt.Sprintf("/tmp/bench/backoff/healthy_%05d.nfo", i),
			RemoteFullPath: fmt.Sprintf("/remote/backoff/healthy_%05d.nfo", i),
			Status:         models.UploadStatusPending,
			FileSize:       1024,
		}
	}
	if err := db.Db.CreateInBatches(healthyTasks, 200).Error; err != nil {
		t.Fatalf("seed healthy status-0 tasks failed: %v", err)
	}

	dueTasks := make([]*models.DbUploadTask, dueStatus5Count)
	for i := range dueStatus5Count {
		dueTasks[i] = &models.DbUploadTask{
			AccountId:      1,
			SyncPathId:     1,
			SourceType:     models.SourceType115,
			Source:         models.UploadSourceStrm,
			FileName:       fmt.Sprintf("due_%05d.mkv", i),
			LocalFullPath:  fmt.Sprintf("/tmp/bench/backoff/due_%05d.mkv", i),
			RemoteFullPath: fmt.Sprintf("/remote/backoff/due_%05d.mkv", i),
			RemotePathId:   "parent-due",
			RemoteFileId:   fmt.Sprintf("fid-due-%05d", i),
			RemotePickCode: fmt.Sprintf("pc-due-%05d", i),
			Status:         models.UploadStatusRemoteCompletedPendingFinalize,
			UploadResult:   models.UploadResultMultipartUploaded,
			FileSize:       4096,
		}
	}
	if err := db.Db.CreateInBatches(dueTasks, 200).Error; err != nil {
		t.Fatalf("seed due status-5 tasks failed: %v", err)
	}

	cooledIDSet := make(map[uint]struct{}, cooledStatus5Count)
	uq := NewUploadQueue(concurrency)
	now := time.Now()
	uq.finalizeMu.Lock()
	for _, task := range cooledTasks {
		cooledIDSet[task.ID] = struct{}{}
		uq.finalizeBackoff[task.ID] = uploadFinalizeBackoffState{
			attempts:       5,
			nextFinalizeAt: now.Add(10 * time.Minute),
		}
	}
	for _, task := range dueTasks {
		uq.finalizeBackoff[task.ID] = uploadFinalizeBackoffState{
			attempts:       1,
			nextFinalizeAt: now.Add(-time.Second),
		}
	}
	uq.finalizeMu.Unlock()

	var errTracker perftest.DetailedErrorTracker
	var latMu sync.Mutex
	dispatchLatNs := make([]int64, 0, healthyStatus0Cnt+dueStatus5Count)
	probeLatNs := make([]int64, 0, probeCalls)

	var status0Done atomic.Int64
	var dueStatus5Done atomic.Int64
	var cooledDispatched atomic.Int64
	allDoneCh := make(chan struct{})
	var allDoneOnce sync.Once
	targetTotal := int64(healthyStatus0Cnt + dueStatus5Count)
	checkAllDone := func() {
		if status0Done.Load()+dueStatus5Done.Load() >= targetTotal {
			allDoneOnce.Do(func() { close(allDoneCh) })
		}
	}

	uq.Queue.runFn = func(ctx context.Context, task *models.DbUploadTask) {
		if task == nil {
			return
		}
		if _, isCooled := cooledIDSet[task.ID]; isCooled {
			cooledDispatched.Add(1)
			errTracker.RecordError(fmt.Errorf("cooled status-5 task %d dispatched prematurely", task.ID))
			return
		}
		t0 := time.Now()
		if task.Status == models.UploadStatusRemoteCompletedPendingFinalize {
			claimed, err := task.ClaimRemoteCompletedFinalize(ctx)
			if err != nil {
				errTracker.RecordError(err)
				return
			}
			if !claimed {
				return
			}
			if err := task.CompleteUpload(); err != nil {
				errTracker.RecordError(err)
				return
			}
			uq.clearFinalizeBackoff(task.ID)
			dur := time.Since(t0).Nanoseconds()
			latMu.Lock()
			dispatchLatNs = append(dispatchLatNs, dur)
			latMu.Unlock()
			errTracker.RecordSuccess()
			dueStatus5Done.Add(1)
			checkAllDone()
			return
		}
		claimed, err := task.ClaimPendingUpload(ctx)
		if err != nil {
			errTracker.RecordError(err)
			return
		}
		if !claimed {
			return
		}
		task.Complete()
		dur := time.Since(t0).Nanoseconds()
		latMu.Lock()
		dispatchLatNs = append(dispatchLatNs, dur)
		latMu.Unlock()
		errTracker.RecordSuccess()
		status0Done.Add(1)
		checkAllDone()
	}

	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = uq.Shutdown(shutdownCtx)
	})

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	h.ResetCounters()
	benchStart := time.Now()

	// Phase 1: Direct pendingTasks scheduling probes under 2,000 cooled-down status-5 tasks.
	probeStart := time.Now()
	for i := range probeCalls {
		t0 := time.Now()
		got, err := uq.pendingTasks(context.Background(), concurrency, nil)
		probeLatNs = append(probeLatNs, time.Since(t0).Nanoseconds())
		if err != nil {
			errTracker.RecordError(err)
			t.Fatalf("pendingTasks probe %d failed: %v", i, err)
		}
		if len(got) != concurrency {
			t.Fatalf("pendingTasks probe %d returned %d tasks, want %d", i, len(got), concurrency)
		}
		for _, task := range got {
			if task.Status != models.UploadStatusPending {
				t.Fatalf("pendingTasks probe %d returned status=%d, expected healthy status=0 first", i, task.Status)
			}
		}
		errTracker.RecordSuccess()
	}
	probeDur := time.Since(probeStart)

	// Phase 2: Full UploadQueue concurrent dispatch of all 500 healthy status-0 + 10 due status-5 tasks.
	dispatchStart := time.Now()
	uq.Start()
	uq.Signal()

	select {
	case <-allDoneCh:
	case <-time.After(120 * time.Second):
		t.Fatalf("upload-backoff dispatch timed out: status0=%d/%d due5=%d/%d cooled_dispatched=%d",
			status0Done.Load(), healthyStatus0Cnt, dueStatus5Done.Load(), dueStatus5Count, cooledDispatched.Load())
	}
	dispatchDur := time.Since(dispatchStart)
	totalDur := time.Since(benchStart)

	sqlCount := h.SQL.SQLCount.Load()
	txCount := h.Tx.TxCount.Load()
	sqlErrs := h.SQL.Errors.Snapshot()
	sqlErrSamples := h.SQL.Errors.Samples()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := uq.Shutdown(shutdownCtx); err != nil {
		errTracker.RecordError(err)
	}

	var remainingCooled int64
	if err := db.Db.Model(&models.DbUploadTask{}).
		Where("status = ?", models.UploadStatusRemoteCompletedPendingFinalize).
		Count(&remainingCooled).Error; err != nil {
		t.Fatalf("count remaining cooled status-5 tasks failed: %v", err)
	}
	if remainingCooled != cooledStatus5Count {
		t.Fatalf("remaining cooled status-5 tasks = %d, want %d", remainingCooled, cooledStatus5Count)
	}
	if cooledDispatched.Load() != 0 {
		t.Fatalf("cooled status-5 tasks dispatched = %d, want 0", cooledDispatched.Load())
	}
	if status0Done.Load() != healthyStatus0Cnt {
		t.Fatalf("healthy status-0 completed = %d, want %d", status0Done.Load(), healthyStatus0Cnt)
	}
	if dueStatus5Done.Load() != dueStatus5Count {
		t.Fatalf("due status-5 completed = %d, want %d", dueStatus5Done.Load(), dueStatus5Count)
	}

	memStats := perftest.SnapshotMem(memBefore)
	mergedErrs := errTracker.Snapshot()
	if sqlErrs.ErrorCount > mergedErrs.ErrorCount {
		mergedErrs.ErrorCount = sqlErrs.ErrorCount
		mergedErrs.DeadlockCount = max(mergedErrs.DeadlockCount, sqlErrs.DeadlockCount)
		mergedErrs.SQLiteBusyCount = max(mergedErrs.SQLiteBusyCount, sqlErrs.SQLiteBusyCount)
		mergedErrs.TimeoutCount = max(mergedErrs.TimeoutCount, sqlErrs.TimeoutCount)
		mergedErrs.OtherErrorCount = max(mergedErrs.OtherErrorCount, sqlErrs.OtherErrorCount)
		if mergedErrs.TotalOps > 0 {
			mergedErrs.ErrorRatePct = perftest.Round4(float64(mergedErrs.ErrorCount) * 100.0 / float64(mergedErrs.TotalOps))
		}
	}
	samples := errTracker.Samples()
	if len(samples) == 0 {
		samples = sqlErrSamples
	}
	if mergedErrs.ErrorCount > 0 {
		t.Fatalf("upload-backoff recorded %d errors (expected 0 bind/SQL errors): %v", mergedErrs.ErrorCount, samples)
	}

	totalDurMs := float64(totalDur.Nanoseconds()) / 1e6
	completedTasks := status0Done.Load() + dueStatus5Done.Load()
	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "upload-backoff",
		Variant:        h.Variant,
		DurationMs:     perftest.Round4(totalDurMs),
		Throughput:     perftest.Round4(float64(completedTasks) / (float64(dispatchDur.Nanoseconds()) / 1e9)),
		ThroughputUnit: "tasks/s",
		LatencyMs:      perftest.ComputeLatency(dispatchLatNs),
		Errors:         mergedErrs,
		Mem:            memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"skip_default_transaction": h.SkipTx,
			"db_size_mb":               h.DBSizeMB(),
			"sql_count":                sqlCount,
			"tx_count":                 txCount,
			"cooled_status5_tasks":     cooledStatus5Count,
			"healthy_status0_done":     status0Done.Load(),
			"due_status5_done":         dueStatus5Done.Load(),
			"cooled_dispatched":        cooledDispatched.Load(),
			"probe_calls":              probeCalls,
			"probe_duration_ms":        perftest.Round4(float64(probeDur.Nanoseconds()) / 1e6),
			"probe_latency_ms":         perftest.ComputeLatency(probeLatNs),
			"dispatch_duration_ms":     perftest.Round4(float64(dispatchDur.Nanoseconds()) / 1e6),
			"sql_errors":               sqlErrs,
			"error_samples":            samples,
		},
	})
}
