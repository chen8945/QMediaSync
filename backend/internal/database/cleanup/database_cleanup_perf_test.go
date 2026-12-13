//go:build perf

package cleanup

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
	"qmediasync/internal/realtime"
)

func TestPerfDatabaseCleanup(t *testing.T) {
	h := perfdb.OpenProductionBenchDB(t, "database-cleanup")
	if _, err := migration.InitDB(); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}

	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	old45d := now.AddDate(0, 0, -45).UTC().UnixMilli()
	doneLedger := realtime.SyncLedgerCompleted

	// Seed 25,000 expired historical rows evenly across all 5 categories (5,000 each).
	// Category 1: Sync & Transfer (5,000 = 1500 Sync + 1500 Download + 1000 Upload + 1000 StrmGenTask)
	syncs := make([]*models.Sync, 1500)
	for i := range syncs {
		syncs[i] = &models.Sync{
			BaseModel:    models.BaseModel{CreatedAt: old45d, UpdatedAt: old45d},
			SyncPathId:   1,
			Status:       models.SyncStatusCompleted,
			LedgerStatus: &doneLedger,
		}
	}
	if err := db.Db.CreateInBatches(syncs, 500).Error; err != nil {
		t.Fatalf("seed expired syncs failed: %v", err)
	}

	dls := make([]*models.DbDownloadTask, 1500)
	for i := range dls {
		dls[i] = &models.DbDownloadTask{
			BaseModel:     models.BaseModel{CreatedAt: old45d, UpdatedAt: old45d},
			SyncPathId:    1,
			SourceType:    models.SourceTypeLocal,
			RemoteFileId:  fmt.Sprintf("exp-dl-%05d", i),
			FileName:      fmt.Sprintf("exp_%05d.nfo", i),
			LocalFullPath: fmt.Sprintf("/tmp/exp/dl_%05d.nfo", i),
			Source:        models.DownloadSourceLocalFile,
			Status:        models.DownloadStatusCompleted,
			EndTime:       old45d,
		}
	}
	if err := db.Db.CreateInBatches(dls, 500).Error; err != nil {
		t.Fatalf("seed expired download tasks failed: %v", err)
	}

	uls := make([]*models.DbUploadTask, 1000)
	for i := range uls {
		uls[i] = &models.DbUploadTask{
			BaseModel:      models.BaseModel{CreatedAt: old45d, UpdatedAt: old45d},
			SyncPathId:     1,
			SourceType:     models.SourceTypeLocal,
			Source:         models.UploadSourceStrm,
			FileName:       fmt.Sprintf("exp_%05d.ass", i),
			LocalFullPath:  fmt.Sprintf("/tmp/exp/ul_%05d.ass", i),
			RemoteFullPath: fmt.Sprintf("/remote/exp/ul_%05d.ass", i),
			Status:         models.UploadStatusCompleted,
			EndTime:        old45d,
		}
	}
	if err := db.Db.CreateInBatches(uls, 500).Error; err != nil {
		t.Fatalf("seed expired upload tasks failed: %v", err)
	}

	strmTasks := make([]*models.StrmGenerationTask, 1000)
	for i := range strmTasks {
		strmTasks[i] = &models.StrmGenerationTask{
			BaseModel:   models.BaseModel{CreatedAt: old45d, UpdatedAt: old45d},
			Source:      models.StrmGenerationSourceWebhook,
			TaskType:    models.StrmGenerationTaskTypeFile,
			SyncPathId:  1,
			FileId:      fmt.Sprintf("exp-strm-%05d", i),
			FileName:    fmt.Sprintf("exp_%05d.mkv", i),
			Status:      models.StrmGenerationStatusCompleted,
			RequestHash: fmt.Sprintf("exp-hash-%05d", i),
		}
	}
	if err := db.Db.CreateInBatches(strmTasks, 500).Error; err != nil {
		t.Fatalf("seed expired strm tasks failed: %v", err)
	}

	// Category 2: Media Server History (5,000 = 1500 WebhookRecord + 1500 RefreshTask + 1000 Tombstone ItemState + 1000 Unreferenced ItemEvidence)
	webhooks := make([]*models.EmbyWebhookRecord, 1500)
	for i := range webhooks {
		webhooks[i] = &models.EmbyWebhookRecord{
			MediaServerType: models.MediaServerEmby,
			BaseModel:       models.BaseModel{CreatedAt: old45d, UpdatedAt: old45d},
			Event:           "library.new",
			ServerID:        "srv-cleanup",
			ItemID:          fmt.Sprintf("wh-item-%05d", i),
			ItemType:        "Movie",
			Status:          models.EmbyWebhookDone,
			PayloadJSON:     `{"Item":{"Id":"x"}}`,
		}
	}
	if err := db.Db.CreateInBatches(webhooks, 500).Error; err != nil {
		t.Fatalf("seed expired webhooks failed: %v", err)
	}

	refreshes := make([]*models.EmbyLibraryRefreshTask, 1500)
	for i := range refreshes {
		refreshes[i] = &models.EmbyLibraryRefreshTask{
			BaseModel:       models.BaseModel{CreatedAt: old45d, UpdatedAt: old45d},
			MediaServerType: models.MediaServerEmby,
			ServerID:        "srv-cleanup",
			TaskKey:         fmt.Sprintf("item:exp-%05d", i),
			TargetType:      models.EmbyLibraryRefreshTargetTypeItem,
			LibraryId:       "lib-1",
			Status:          models.EmbyLibraryRefreshStatusCompleted,
		}
	}
	if err := db.Db.CreateInBatches(refreshes, 500).Error; err != nil {
		t.Fatalf("seed expired refresh tasks failed: %v", err)
	}

	tombstones := make([]*models.EmbyItemState, 1000)
	for i := range tombstones {
		tombstones[i] = &models.EmbyItemState{
			BaseModel:       models.BaseModel{CreatedAt: old45d, UpdatedAt: old45d},
			MediaServerType: models.MediaServerEmby,
			ServerID:        "srv-cleanup",
			ItemID:          fmt.Sprintf("tomb-item-%05d", i),
			IdentityKey:     fmt.Sprintf("idkey-tomb-%05d", i),
			Deleted:         true,
		}
	}
	if err := db.Db.CreateInBatches(tombstones, 500).Error; err != nil {
		t.Fatalf("seed expired tombstones failed: %v", err)
	}

	evidences := make([]*models.EmbyItemEvidence, 1000)
	for i := range evidences {
		evidences[i] = &models.EmbyItemEvidence{
			BaseModel:       models.BaseModel{CreatedAt: old45d, UpdatedAt: old45d},
			MediaServerType: models.MediaServerEmby,
			ServerID:        "srv-cleanup",
			ItemID:          fmt.Sprintf("ev-item-%05d", i),
			IdentityKey:     fmt.Sprintf("ev-id-%05d", i),
			EvidenceKey:     fmt.Sprintf("ev-key-%05d", i),
			ItemJSON:        `{"id":"ev"}`,
		}
	}
	if err := db.Db.CreateInBatches(evidences, 500).Error; err != nil {
		t.Fatalf("seed expired evidences failed: %v", err)
	}

	// Category 3: Sessions & Temp (5,000 = 2500 UserSession + 1500 SyncPathIdempotencyRecord + 1000 DirectoryOperation)
	sessions := make([]*models.UserSession, 2500)
	for i := range sessions {
		sessions[i] = &models.UserSession{
			BaseModel: models.BaseModel{CreatedAt: old45d, UpdatedAt: old45d},
			SessionID: fmt.Sprintf("exp-sess-%05d", i),
			TokenID:   fmt.Sprintf("exp-tok-%05d", i),
			UserID:    1,
			Username:  "bench",
			ExpiresAt: old45d,
		}
	}
	if err := db.Db.CreateInBatches(sessions, 500).Error; err != nil {
		t.Fatalf("seed expired user_sessions failed: %v", err)
	}

	idems := make([]*models.SyncPathIdempotencyRecord, 1500)
	for i := range idems {
		idems[i] = &models.SyncPathIdempotencyRecord{
			BaseModel:  models.BaseModel{CreatedAt: old45d, UpdatedAt: old45d},
			KeyHash:    fmt.Sprintf("exp-idem-%05d", i),
			SyncPathId: 1,
			Status:     "completed",
		}
	}
	if err := db.Db.CreateInBatches(idems, 500).Error; err != nil {
		t.Fatalf("seed expired idempotency records failed: %v", err)
	}

	dirOps := make([]*models.DirectoryOperation, 1000)
	for i := range dirOps {
		dirOps[i] = &models.DirectoryOperation{
			BaseModel:   models.BaseModel{CreatedAt: old45d, UpdatedAt: old45d},
			Kind:        "delete",
			ResourceKey: fmt.Sprintf("res-%05d", i),
			TargetID:    1,
			KeyHash:     fmt.Sprintf("exp-dirop-%05d", i),
			Status:      "completed",
			Payload:     `{}`,
		}
	}
	if err := db.Db.CreateInBatches(dirOps, 500).Error; err != nil {
		t.Fatalf("seed expired directory_operations failed: %v", err)
	}

	// Category 4: Scrape Records (5,000 ScrapeMediaFile)
	scrapes := make([]*models.ScrapeMediaFile, 5000)
	for i := range scrapes {
		scrapes[i] = &models.ScrapeMediaFile{
			BaseModel:    models.BaseModel{CreatedAt: old45d, UpdatedAt: old45d},
			ScrapePathId: 1,
			MediaType:    models.MediaTypeMovie,
			SourceType:   models.SourceTypeLocal,
			ScrapeType:   models.ScrapeTypeOnly,
			Name:         fmt.Sprintf("Expired Movie %05d", i),
			Status:       models.ScrapeMediaStatusRenamed,
			RenameTime:   old45d,
		}
		scrapes[i].VideoFilename = fmt.Sprintf("exp_%05d.mkv", i)
		scrapes[i].VideoFileId = fmt.Sprintf("/exp/exp_%05d.mkv", i)
	}
	if err := db.Db.CreateInBatches(scrapes, 500).Error; err != nil {
		t.Fatalf("seed expired scrape_media_files failed: %v", err)
	}

	// Category 5: Failed Backups (5,000 BackupRecord)
	backups := make([]*models.BackupRecord, 5000)
	for i := range backups {
		backups[i] = &models.BackupRecord{
			BaseModel:     models.BaseModel{CreatedAt: old45d, UpdatedAt: old45d},
			Status:        models.BackupStatusFailed,
			BackupType:    models.BackupTypeAuto,
			FailureReason: "bench expired failed backup",
		}
	}
	if err := db.Db.CreateInBatches(backups, 500).Error; err != nil {
		t.Fatalf("seed expired backup_records failed: %v", err)
	}

	// Seed 500 active SyncFile rows for 16 concurrent business R/W workers.
	activeFiles := make([]*models.SyncFile, 500)
	for i := range activeFiles {
		activeFiles[i] = &models.SyncFile{
			SourceType:    models.SourceType115,
			AccountId:     1,
			SyncPathId:    1,
			FileId:        fmt.Sprintf("biz-fid-%04d", i),
			FileName:      fmt.Sprintf("Biz_%04d.mkv", i),
			V115PickCode:  fmt.Sprintf("bizpc%05d", i),
			LocalFilePath: fmt.Sprintf("/mnt/biz/Biz_%04d.strm", i),
			RemoteDirPath: "/remote/biz",
			ModifiedAt:    nowMs,
			IsVideo:       true,
		}
	}
	if err := db.Db.CreateInBatches(activeFiles, 250).Error; err != nil {
		t.Fatalf("seed active sync_files failed: %v", err)
	}

	// Force a checkpoint before measuring starting DB size so WAL reflects seeded state cleanly.
	if h.Engine == "sqlite" {
		_ = db.Db.Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error
	}
	dbSizeBeforeMB := h.DBSizeMB()

	// Helper to run 16 concurrent business R/W workers (12 readers + 4 writers) while stopCh is open.
	var bizPhase atomic.Int32 // 0=baseline, 1=during_cleanup
	var baseLatMu, duringLatMu sync.Mutex
	baseLatNs := make([]int64, 0, 8192)
	duringLatNs := make([]int64, 0, 16384)
	var bizErrTracker perftest.DetailedErrorTracker
	var bizOpsBase, bizOpsDuring atomic.Int64

	stopBiz := make(chan struct{})
	var bizWG sync.WaitGroup
	for w := range 16 {
		bizWG.Add(1)
		isWriter := w < 4
		go func(wid int, writer bool) {
			defer bizWG.Done()
			localBase := make([]int64, 0, 1024)
			localDuring := make([]int64, 0, 2048)
			for iter := 0; ; iter++ {
				select {
				case <-stopBiz:
					baseLatMu.Lock()
					baseLatNs = append(baseLatNs, localBase...)
					baseLatMu.Unlock()
					duringLatMu.Lock()
					duringLatNs = append(duringLatNs, localDuring...)
					duringLatMu.Unlock()
					return
				default:
				}
				target := activeFiles[(wid*31+iter)%len(activeFiles)]
				t0 := time.Now()
				var err error
				if writer {
					err = db.Db.Model(&models.SyncFile{}).Where("id = ?", target.ID).Update("modified_at", nowMs+int64(iter)*1000).Error
				} else {
					var row models.SyncFile
					err = db.Db.Where("sync_path_id = ? AND v115_pick_code = ?", 1, target.V115PickCode).First(&row).Error
				}
				dtNs := time.Since(t0).Nanoseconds()
				if err != nil {
					bizErrTracker.RecordError(err)
				} else {
					bizErrTracker.RecordSuccess()
				}
				if bizPhase.Load() == 0 {
					bizOpsBase.Add(1)
					localBase = append(localBase, dtNs)
				} else {
					bizOpsDuring.Add(1)
					localDuring = append(localDuring, dtNs)
				}
			}
		}(w, isWriter)
	}

	// Phase A: 1.5s baseline business workload without cleanup.
	time.Sleep(1500 * time.Millisecond)

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	// Phase B: Switch latency bucket and run full scheduled cleanup concurrently with 16 business workers.
	bizPhase.Store(1)
	h.ResetCounters()

	svc := NewCleanupService(func() *gorm.DB { return db.Db })
	svc.nowFn = func() time.Time { return now }

	var singleFlightRejected atomic.Bool
	var secondTriggerDone sync.WaitGroup
	svc.beforeRunHook = func(ctx context.Context) {
		secondTriggerDone.Add(1)
		go func() {
			defer secondTriggerDone.Done()
			_, reErr := svc.RunScheduled(ctx)
			if errors.Is(reErr, ErrCleanupInProgress) {
				singleFlightRejected.Store(true)
			}
		}()
		// Give the concurrent reentry goroutine a tiny window to execute while svc.running is true.
		time.Sleep(5 * time.Millisecond)
	}

	cleanupStart := time.Now()
	cleanRes, cleanErr := svc.RunScheduled(context.Background())
	cleanupDur := time.Since(cleanupStart)
	secondTriggerDone.Wait()

	// Stop business workers after cleanup completes.
	close(stopBiz)
	bizWG.Wait()

	if cleanErr != nil {
		bizErrTracker.RecordError(cleanErr)
		t.Fatalf("CleanupService.RunScheduled failed: %v", cleanErr)
	}
	if !singleFlightRejected.Load() {
		t.Fatalf("expected concurrent reentry to return ErrCleanupInProgress")
	}

	sqlCount := h.SQL.SQLCount.Load()
	txCount := h.Tx.TxCount.Load()
	sqlErrs := h.SQL.Errors.Snapshot()
	sqlSamples := h.SQL.Errors.Samples()
	dbSizeAfterMB := h.DBSizeMB()
	memStats := perftest.SnapshotMem(memBefore)

	baseStats := perftest.ComputeLatency(baseLatNs)
	duringStats := perftest.ComputeLatency(duringLatNs)
	var p99JitterRatio float64
	if baseStats.P99Ms > 0 {
		p99JitterRatio = perftest.Round4(duringStats.P99Ms / baseStats.P99Ms)
	}

	cleanupDurMs := float64(cleanupDur.Nanoseconds()) / 1e6
	opErrs := bizErrTracker.Snapshot()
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
	samples := bizErrTracker.Samples()
	if len(samples) == 0 {
		samples = sqlSamples
	}

	result := perftest.RoundResult{
		Scenario:       "database-cleanup",
		Variant:        h.Variant,
		DurationMs:     perftest.Round4(cleanupDurMs),
		Throughput:     perftest.Round4(float64(cleanRes.TotalDeleted) / (cleanupDurMs / 1000.0)),
		ThroughputUnit: "rows/s",
		LatencyMs:      duringStats,
		Errors:         opErrs,
		Mem:            memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"skip_default_transaction": h.SkipTx,
			"sql_count":                sqlCount,
			"tx_count":                 txCount,
			"total_deleted":            cleanRes.TotalDeleted,
			"deleted_sync_transfer":    cleanRes.SyncAndTransfer,
			"deleted_media_history":    cleanRes.MediaServerHistory,
			"deleted_sessions_temp":    cleanRes.SessionsAndTemp,
			"deleted_scrape_records":   cleanRes.ScrapeRecords,
			"deleted_failed_backups":   cleanRes.FailedBackups,
			"single_flight_rejected":   singleFlightRejected.Load(),
			"db_size_before_mb":        dbSizeBeforeMB,
			"db_size_mb":               dbSizeAfterMB,
			"db_size_after_mb":         dbSizeAfterMB,
			"db_size_delta_mb":         perftest.Round4(dbSizeAfterMB - dbSizeBeforeMB),
			"baseline_biz_ops":         bizOpsBase.Load(),
			"during_cleanup_biz_ops":   bizOpsDuring.Load(),
			"baseline_biz_latency_ms":  baseStats,
			"during_biz_latency_ms":    duringStats,
			"p99_jitter_ratio":         p99JitterRatio,
			"sql_errors":               sqlErrs,
			"error_samples":            samples,
		},
	}
	perftest.EmitResult(t, result)
}
