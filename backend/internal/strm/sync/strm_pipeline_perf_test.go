//go:build perf

package syncstrm

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
)

func TestPerfStrmPipeline(t *testing.T) {
	workerCount := 2
	if v := strings.TrimSpace(os.Getenv("QMS_BENCH_STRM_WORKERS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 4 {
			workerCount = n
		}
	}

	h := perfdb.OpenProductionBenchDB(t, fmt.Sprintf("strm-pipeline-w%d", workerCount))
	if _, err := migration.InitDB(); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}

	prevSettings := configsettings.SettingsGlobal
	prevSnap := configruntime.Current()
	t.Cleanup(func() {
		configsettings.SettingsGlobal = prevSettings
		if prevSnap.Generation == 0 {
			configruntime.Reset()
		} else {
			configruntime.Publish(prevSnap)
		}
	})
	var dbSettings models.Settings
	if err := db.Db.First(&dbSettings).Error; err != nil {
		t.Fatalf("load settings failed: %v", err)
	}
	dbSettings.FileDetailThreads = 2
	dbSettings.SettingStrm = models.SettingStrm{
		StrmBaseUrl:       "http://qms.local:12333",
		MinVideoSizeBytes: 0,
		VideoExtArr:       []string{".mkv", ".mp4"},
		MetaExtArr:        []string{".nfo"},
		AddPath:           2,
	}
	dbSettings.SettingStrm = *dbSettings.SettingStrm.EncodeArr()
	if err := db.Db.Save(&dbSettings).Error; err != nil {
		t.Fatalf("save settings failed: %v", err)
	}
	configsettings.SettingsGlobal = &dbSettings
	configruntime.Reset()
	configsettings.PublishSettingsSnapshot(dbSettings)

	account := &models.Account{
		SourceType: models.SourceType115,
		Name:       "115-strm-pipeline-bench",
		UserId:     "strm-pipeline-user-115",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("create account failed: %v", err)
	}
	localRoot := t.TempDir()
	syncPath := &models.SyncPath{
		AccountId:    account.ID,
		SourceType:   models.SourceType115,
		LocalPath:    localRoot,
		RemotePath:   "/remote",
		BaseCid:      "root-115",
		CustomConfig: true,
		SyncPathStrm: models.SyncPathStrm{
			StrmBaseUrl:       "http://qms.local:12333",
			MinVideoSizeBytes: 0,
			VideoExtArr:       []string{".mkv", ".mp4"},
			MetaExtArr:        []string{".nfo"},
			AddPath:           2,
		},
	}
	syncPath.SyncPathStrm = *syncPath.SyncPathStrm.EncodeArr()
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("create syncPath failed: %v", err)
	}

	const (
		totalTasks   = 200
		cancelTarget = 40 // 20%
	)

	var wakeProbeDone atomic.Bool
	wakeDoneCh := make(chan int64, 1)
	var processedInBatch atomic.Int64
	var mockWorkEnabled atomic.Bool

	service := newTestGenerationService(t, syncPath, account)
	service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) {
		return true, nil
	}
	service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) { return nil, nil }
	service.processStrmFile = func(syncer *SyncStrm, file *SyncFileCache) error {
		if !wakeProbeDone.Load() && file.FileName == "wake_probe.mkv" {
			wakeProbeDone.Store(true)
			select {
			case wakeDoneCh <- time.Now().UnixNano():
			default:
			}
			return nil
		}
		// Lightweight local STRM write mock (~5ms simulated I/O + atomic STRM write into temp dir)
		// so 1/2/4 worker scaling and mid-flight cancellation are faithfully exercised.
		if mockWorkEnabled.Load() {
			time.Sleep(5 * time.Millisecond)
		}
		targetPath := file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath)
		if err := NewStrmWriter().WriteAtomic(targetPath, "http://qms.local/115/url/"+file.FileName+"?pickcode="+file.PickCode, file.MTime); err != nil {
			return err
		}
		processedInBatch.Add(1)
		return nil
	}

	baselineGoroutines := runtime.NumGoroutine()
	pipeline := NewStrmGenerationPipeline(StrmGenerationPipelineOptions{
		Service:          service,
		WorkerCount:      workerCount,
		FallbackInterval: 30 * time.Second, // Long fallback proves immediate event wakeup via Notify()
		BatchLimit:       max(workerCount*2, 4),
	})
	models.SetStrmGenerationEnqueueHook(pipeline.Notify)
	t.Cleanup(func() {
		models.SetStrmGenerationEnqueueHook(nil)
		pipeline.Stop()
	})

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	pipeline.Start(context.Background())
	// Let dispatcher settle into idle wait state before measuring event wake latency.
	time.Sleep(40 * time.Millisecond)

	// Sub-phase 1: Measure single-task event-driven wakeup latency.
	wakeEnqueueAt := time.Now()
	_, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:     models.StrmGenerationSourceWebhook,
		TaskType:   models.StrmGenerationTaskTypeFile,
		SyncPathId: syncPath.ID,
		AccountId:  account.ID,
		FileId:     "wake-probe-file",
		ParentId:   "root-115",
		PickCode:   "wake-probe-pc",
		Path:       "/remote",
		FileName:   "wake_probe.mkv",
		FileSize:   1024,
		Mtime:      1_700_000_001_000,
		Sha1:       "sha-wake-probe",
	})
	if err != nil {
		t.Fatalf("enqueue wake probe failed: %v", err)
	}
	var wakeLatencyMs float64
	select {
	case doneNs := <-wakeDoneCh:
		wakeLatencyMs = float64(doneNs-wakeEnqueueAt.UnixNano()) / 1e6
	case <-time.After(5 * time.Second):
		t.Fatalf("event wake probe timed out")
	}
	// Wait briefly for probe task DB status to complete.
	time.Sleep(30 * time.Millisecond)

	// Sub-phase 2: Enqueue 200 tasks + mid-flight online cancel of 40 tasks (20%).
	var errTracker perftest.DetailedErrorTracker
	mockWorkEnabled.Store(true)
	h.ResetCounters()

	batchStart := time.Now()
	enqueuedIDs := make([]uint, 0, totalTasks)
	for i := range totalTasks {
		dirIdx := i / 10
		task, enqErr := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
			Source:     models.StrmGenerationSourceWebhook,
			TaskType:   models.StrmGenerationTaskTypeFile,
			SyncPathId: syncPath.ID,
			AccountId:  account.ID,
			FileId:     fmt.Sprintf("strm-pipe-fid-%04d", i),
			ParentId:   fmt.Sprintf("dir-%02d", dirIdx),
			PickCode:   fmt.Sprintf("sppc%06d", i),
			Path:       fmt.Sprintf("/remote/dir_%02d", dirIdx),
			FileName:   fmt.Sprintf("Episode_%04d.mkv", i),
			FileSize:   1024 * 1024 * 500,
			Mtime:      1_700_001_000_000 + int64(i)*1000,
			Sha1:       fmt.Sprintf("sha1sp%034d", i),
		})
		if enqErr != nil {
			errTracker.RecordError(enqErr)
			continue
		}
		enqueuedIDs = append(enqueuedIDs, task.ID)
	}

	// Cancel 40 tasks (20%, picked from tail/mid indices so they are pending or active in-flight).
	cancelIDs := make([]uint, 0, cancelTarget)
	for i := len(enqueuedIDs) - 1; i >= 0 && len(cancelIDs) < cancelTarget; i -= 4 {
		cancelIDs = append(cancelIDs, enqueuedIDs[i])
	}
	// Brief pause so pipeline is actively processing tasks when online cancellation begins.
	time.Sleep(15 * time.Millisecond)

	cancelLatNs := make([]int64, 0, len(cancelIDs))
	var cancelMu sync.Mutex
	var cancelRequested int64
	cancelPhaseStart := time.Now()
	for _, id := range cancelIDs {
		ct0 := time.Now()
		_, _, _, cErr := pipeline.CancelTask(context.Background(), id)
		dt := time.Since(ct0).Nanoseconds()
		cancelMu.Lock()
		cancelLatNs = append(cancelLatNs, dt)
		cancelMu.Unlock()
		if cErr != nil {
			errTracker.RecordError(cErr)
		} else {
			cancelRequested++
		}
	}
	cancelPhaseDur := time.Since(cancelPhaseStart)

	// Poll until all 200 tasks reach terminal status (completed / cancelled / failed / skipped).
	terminalStatuses := []models.StrmGenerationStatus{
		models.StrmGenerationStatusCompleted,
		models.StrmGenerationStatusCancelled,
		models.StrmGenerationStatusFailed,
		models.StrmGenerationStatusSkipped,
	}
	deadline := time.Now().Add(120 * time.Second)
	for {
		var remaining int64
		if err := db.Db.Model(&models.StrmGenerationTask{}).
			Where("id IN ? AND status NOT IN ?", enqueuedIDs, terminalStatuses).
			Count(&remaining).Error; err != nil {
			t.Fatalf("poll remaining tasks failed: %v", err)
		}
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("strm-pipeline drain timed out with %d tasks remaining", remaining)
		}
		time.Sleep(10 * time.Millisecond)
	}
	batchDur := time.Since(batchStart)

	sqlCount := h.SQL.SQLCount.Load()
	txCount := h.Tx.TxCount.Load()
	sqlErrs := h.SQL.Errors.Snapshot()
	sqlSamples := h.SQL.Errors.Samples()

	// Stop pipeline and verify clean drain & 0 goroutine leak.
	stopStart := time.Now()
	pipeline.Stop()
	stopDrainDur := time.Since(stopStart)
	models.SetStrmGenerationEnqueueHook(nil)
	// Allow Go runtime scheduler to finish unwinding exited goroutines.
	time.Sleep(20 * time.Millisecond)
	afterStopGoroutines := runtime.NumGoroutine()
	goroutineDelta := afterStopGoroutines - baselineGoroutines

	var completedCnt, cancelledCnt, failedCnt, skippedCnt int64
	_ = db.Db.Model(&models.StrmGenerationTask{}).Where("id IN ? AND status = ?", enqueuedIDs, models.StrmGenerationStatusCompleted).Count(&completedCnt).Error
	_ = db.Db.Model(&models.StrmGenerationTask{}).Where("id IN ? AND status = ?", enqueuedIDs, models.StrmGenerationStatusCancelled).Count(&cancelledCnt).Error
	_ = db.Db.Model(&models.StrmGenerationTask{}).Where("id IN ? AND status = ?", enqueuedIDs, models.StrmGenerationStatusFailed).Count(&failedCnt).Error
	_ = db.Db.Model(&models.StrmGenerationTask{}).Where("id IN ? AND status = ?", enqueuedIDs, models.StrmGenerationStatusSkipped).Count(&skippedCnt).Error

	errTracker.RecordSuccessN(completedCnt + cancelledCnt + skippedCnt)
	for range failedCnt {
		errTracker.RecordError(fmt.Errorf("strm generation task failed"))
	}

	memStats := perftest.SnapshotMem(memBefore)
	batchDurMs := float64(batchDur.Nanoseconds()) / 1e6
	stopDrainMs := float64(stopDrainDur.Nanoseconds()) / 1e6
	cancelPhaseMs := float64(cancelPhaseDur.Nanoseconds()) / 1e6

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

	result := perftest.RoundResult{
		Scenario:       "strm-pipeline",
		Variant:        fmt.Sprintf("%s-w%d", h.Variant, workerCount),
		DurationMs:     perftest.Round4(batchDurMs),
		Throughput:     perftest.Round4(float64(completedCnt+cancelledCnt) / (batchDurMs / 1000.0)),
		ThroughputUnit: "tasks/s",
		LatencyMs:      perftest.ComputeLatency(cancelLatNs),
		Errors:         opErrs,
		Mem:            memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"skip_default_transaction": h.SkipTx,
			"worker_count":             workerCount,
			"db_size_mb":               h.DBSizeMB(),
			"sql_count":                sqlCount,
			"tx_count":                 txCount,
			"wake_latency_ms":          perftest.Round4(wakeLatencyMs),
			"total_tasks":              totalTasks,
			"completed_tasks":          completedCnt,
			"cancelled_tasks":          cancelledCnt,
			"failed_tasks":             failedCnt,
			"skipped_tasks":            skippedCnt,
			"cancel_requested":         cancelRequested,
			"cancel_phase_ms":          perftest.Round4(cancelPhaseMs),
			"cancel_latency_ms":        perftest.ComputeLatency(cancelLatNs),
			"stop_drain_ms":            perftest.Round4(stopDrainMs),
			"goroutines_before":        baselineGoroutines,
			"goroutines_after_stop":    afterStopGoroutines,
			"goroutine_delta":          goroutineDelta,
			"sql_errors":               sqlErrs,
			"error_samples":            samples,
		},
	}
	perftest.EmitResult(t, result)
}
