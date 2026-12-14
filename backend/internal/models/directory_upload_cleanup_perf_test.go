//go:build perf

package models_test

import (
	"fmt"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/database/migration"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
)

func TestPerfDirectoryUploadCleanupScale(t *testing.T) {
	h := perfdb.OpenProductionBenchDB(t, "dir-upload-cleanup")
	if err := migration.Migrate(); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	const (
		historicalTasks = 50_000
		pendingTasks    = 50
		rounds          = 50
		scansPerRound   = 4
	)

	tmpDir := t.TempDir()
	account := models.Account{
		SourceType: models.SourceType115,
		UserId:     "dir-upload-cleanup-user",
		Name:       "dir-upload-cleanup-account",
		Token:      "fixture",
	}
	if err := h.DB.Create(&account).Error; err != nil {
		t.Fatalf("create account failed: %v", err)
	}

	syncPath := models.SyncPath{
		SourceType: models.SourceType115,
		AccountId:  account.ID,
		BaseCid:    "9001",
		RemotePath: "/Library/Uploads",
		LocalPath:  filepath.Join(tmpDir, "strm-root"),
	}
	if err := h.DB.Create(&syncPath).Error; err != nil {
		t.Fatalf("create syncPath failed: %v", err)
	}

	rulePrimary := models.DirectoryUploadRule{
		SyncPathId:               models.UintPtr(syncPath.ID),
		AccountId:                account.ID,
		Name:                     "perf-cleanup-primary",
		SourceType:               models.SourceType115,
		Enabled:                  true,
		MonitorPath:              filepath.Join(tmpDir, "monitor-primary"),
		RemoteRootPath:           "/Library/Uploads/primary",
		RemoteRootId:             "9002",
		Recursive:                true,
		WatchMode:                models.DirectoryUploadWatchModeAuto,
		DeleteSourceAfterSuccess: true,
		OverwriteMode:            models.DirectoryUploadOverwriteSkipSame,
		StrmEnabled:              true,
		LocalStrmPath:            syncPath.LocalPath,
		RefreshMediaServers:      true,
	}
	if err := models.CreateDirectoryUploadRuleWithDB(h.DB, &rulePrimary); err != nil {
		t.Fatalf("create primary rule failed: %v", err)
	}

	ruleSecondary := models.DirectoryUploadRule{
		AccountId:                account.ID,
		Name:                     "perf-cleanup-secondary",
		SourceType:               models.SourceType115,
		Enabled:                  true,
		MonitorPath:              filepath.Join(tmpDir, "monitor-secondary"),
		RemoteRootPath:           "/Library/Uploads/secondary",
		RemoteRootId:             "9003",
		Recursive:                true,
		WatchMode:                models.DirectoryUploadWatchModeAuto,
		DeleteSourceAfterSuccess: true,
		OverwriteMode:            models.DirectoryUploadOverwriteSkipSame,
		StrmEnabled:              false,
		LocalStrmPath:            filepath.Join(tmpDir, "strm-secondary"),
		RefreshMediaServers:      false,
	}
	if err := models.CreateDirectoryUploadRuleWithDB(h.DB, &ruleSecondary); err != nil {
		t.Fatalf("create secondary rule failed: %v", err)
	}

	totalTasks := historicalTasks + pendingTasks
	pendingIDs := make([]uint, 0, pendingTasks)
	scopeHash := models.BuildDirectoryUploadScopeHash(&rulePrimary)

	seedDB := h.DB.Session(&gorm.Session{Logger: logger.Discard})
	batchSize := 500
	if h.Engine == "pg18" || h.Engine == "postgres" {
		batchSize = 1000
	}
	if err := seedDB.Transaction(func(tx *gorm.DB) error {
		taskBatch := make([]models.DbUploadTask, 0, batchSize)
		procBatch := make([]models.DirectoryUploadProcessedFile, 0, batchSize)
		flush := func() error {
			if len(taskBatch) == 0 {
				return nil
			}
			if err := tx.CreateInBatches(&taskBatch, len(taskBatch)).Error; err != nil {
				return err
			}
			if err := tx.CreateInBatches(&procBatch, len(procBatch)).Error; err != nil {
				return err
			}
			taskBatch = taskBatch[:0]
			procBatch = procBatch[:0]
			return nil
		}

		for i := 1; i <= totalTasks; i++ {
			taskID := uint(i)
			isPending := i > historicalTasks
			cleanupStatus := models.UploadSourceCleanupStatusCompleted
			if !isPending && i%2 == 0 {
				cleanupStatus = models.UploadSourceCleanupStatusNone
			}
			if isPending {
				cleanupStatus = models.UploadSourceCleanupStatusPending
				pendingIDs = append(pendingIDs, taskID)
			}

			// Half reference rulePrimary via directory_upload_rule_id directly, half rely on processed-file EXISTS join.
			var taskRuleID *uint
			if i%2 == 0 {
				taskRuleID = models.UintPtr(rulePrimary.ID)
			}

			relPath := fmt.Sprintf("batch-%03d/video-%06d.mkv", i%200, i)
			localPath := filepath.Join(rulePrimary.MonitorPath, relPath)
			remotePath := fmt.Sprintf("%s/%s", rulePrimary.RemoteRootPath, relPath)

			taskBatch = append(taskBatch, models.DbUploadTask{
				BaseModel:             models.BaseModel{ID: taskID},
				Source:                models.UploadSourceDirectoryMonitor,
				SourceType:            models.SourceType115,
				AccountId:             account.ID,
				SyncPathId:            syncPath.ID,
				DirectoryUploadRuleId: taskRuleID,
				LocalFullPath:         localPath,
				RelativePath:          relPath,
				RemoteFullPath:        remotePath,
				FileName:              fmt.Sprintf("video-%06d.mkv", i),
				Status:                models.UploadStatusCompleted,
				FileSize:              1024 * 1024 * 10,
				UploadResult:          models.UploadResultMultipartUploaded,
				SourceCleanupStatus:   cleanupStatus,
			})
			procBatch = append(procBatch, models.DirectoryUploadProcessedFile{
				BaseModel:         models.BaseModel{ID: taskID},
				RuleId:            rulePrimary.ID,
				SyncPathId:        syncPath.ID,
				AccountId:         account.ID,
				ScopeHash:         scopeHash,
				SourceKey:         fmt.Sprintf("perf-cleanup-key-%06d", i),
				RelativePath:      relPath,
				LocalFullPath:     localPath,
				SourceFingerprint: fmt.Sprintf("v1:%d:%d", 1024*1024*10, i),
				FileSize:          1024 * 1024 * 10,
				Result:            models.DirectoryUploadProcessedResultUploaded,
				UploadTaskId:      taskID,
			})

			if len(taskBatch) >= batchSize {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		return flush()
	}); err != nil {
		t.Fatalf("seed directory upload cleanup fixture failed: %v", err)
	}

	if h.Engine == "sqlite" {
		if err := seedDB.Exec("ANALYZE").Error; err != nil {
			t.Fatalf("SQLite ANALYZE failed: %v", err)
		}
	} else {
		if err := seedDB.Exec("ANALYZE upload_tasks, directory_upload_processed_files, directory_upload_rules").Error; err != nil {
			t.Fatalf("PostgreSQL ANALYZE failed: %v", err)
		}
	}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	h.ResetCounters()

	var totalErrs perftest.DetailedErrorTracker
	var cancelErrs perftest.DetailedErrorTracker
	var scanErrs perftest.DetailedErrorTracker

	cancelLats := make([]int64, 0, rounds)
	scanLats := make([]int64, 0, rounds*(scansPerRound+1))
	allLats := make([]int64, 0, rounds*(scansPerRound+2))

	var measuredNs int64
	var cancelTotalNs int64
	var scanTotalNs int64

	for round := range rounds {
		// 1. Pending-cleanup candidate scans (status = 2 AND source_cleanup_status = 'pending').
		for range scansPerRound {
			t0 := time.Now()
			var candidates []models.DbUploadTask
			err := h.DB.Model(&models.DbUploadTask{}).
				Where(
					"id > ? AND source = ? AND status = ? AND "+models.UploadTaskPendingSourceCleanupPredicateSQL,
					uint(0),
					models.UploadSourceDirectoryMonitor,
					models.UploadStatusCompleted,
				).
				Order("id ASC").
				Limit(200).
				Find(&candidates).Error
			elapsed := time.Since(t0).Nanoseconds()
			scanLats = append(scanLats, elapsed)
			allLats = append(allLats, elapsed)
			scanTotalNs += elapsed
			measuredNs += elapsed
			if err != nil {
				scanErrs.RecordError(err)
				totalErrs.RecordError(err)
			} else if len(candidates) != pendingTasks {
				e := fmt.Errorf("round %d pending scan count=%d want=%d", round, len(candidates), pendingTasks)
				scanErrs.RecordError(e)
				totalErrs.RecordError(e)
			} else {
				scanErrs.RecordSuccess()
				totalErrs.RecordSuccess()
			}
		}

		// 2. Pending-cleanup scan with processed-file EXISTS join (exercises both partial index and idx_dup_upload_task_rule).
		{
			t0 := time.Now()
			var candidates []models.DbUploadTask
			err := h.DB.Model(&models.DbUploadTask{}).
				Where(
					"id > ? AND source = ? AND status = ? AND "+models.UploadTaskPendingSourceCleanupPredicateSQL,
					uint(0),
					models.UploadSourceDirectoryMonitor,
					models.UploadStatusCompleted,
				).
				Where(
					"EXISTS (SELECT 1 FROM directory_upload_rules AS dur WHERE dur.id = upload_tasks.directory_upload_rule_id AND dur.strm_enabled = ?) "+
						"OR EXISTS (SELECT 1 FROM directory_upload_processed_files AS dupf INNER JOIN directory_upload_rules AS dur ON dur.id = dupf.rule_id WHERE dupf.upload_task_id = upload_tasks.id AND dur.strm_enabled = ?)",
					true,
					true,
				).
				Order("id ASC").
				Limit(200).
				Find(&candidates).Error
			elapsed := time.Since(t0).Nanoseconds()
			scanLats = append(scanLats, elapsed)
			allLats = append(allLats, elapsed)
			scanTotalNs += elapsed
			measuredNs += elapsed
			if err != nil {
				scanErrs.RecordError(err)
				totalErrs.RecordError(err)
			} else if len(candidates) != pendingTasks {
				e := fmt.Errorf("round %d join pending scan count=%d want=%d", round, len(candidates), pendingTasks)
				scanErrs.RecordError(e)
				totalErrs.RecordError(e)
			} else {
				scanErrs.RecordSuccess()
				totalErrs.RecordSuccess()
			}
		}

		// 3. Rule cleanup boundary update via UpdateDirectoryUploadRuleWithDB -> cancelPendingDirectoryUploadCleanupWithDB.
		updatedRule := rulePrimary
		updatedRule.DeleteSourceAfterSuccess = false
		t0 := time.Now()
		err := h.DB.Transaction(func(tx *gorm.DB) error {
			return models.UpdateDirectoryUploadRuleWithDB(tx, &updatedRule)
		})
		elapsed := time.Since(t0).Nanoseconds()
		cancelLats = append(cancelLats, elapsed)
		allLats = append(allLats, elapsed)
		cancelTotalNs += elapsed
		measuredNs += elapsed
		if err != nil {
			cancelErrs.RecordError(err)
			totalErrs.RecordError(err)
		} else {
			cancelErrs.RecordSuccess()
			totalErrs.RecordSuccess()
		}

		// Verify all 50 pending rows were cancelled on the first round.
		if round == 0 && err == nil {
			var remaining int64
			if countErr := seedDB.Model(&models.DbUploadTask{}).
				Where(models.UploadTaskPendingSourceCleanupPredicateSQL).
				Count(&remaining).Error; countErr != nil {
				t.Fatalf("verify remaining pending cleanup count failed: %v", countErr)
			}
			if remaining != 0 {
				t.Fatalf("expected 0 remaining pending cleanup tasks after rule update, got %d", remaining)
			}
		}

		// Reset rule + 50 pending rows for the next round outside measured operation timers.
		if round+1 < rounds {
			if resetErr := seedDB.Transaction(func(tx *gorm.DB) error {
				if err := tx.Model(&models.DirectoryUploadRule{}).
					Where("id = ?", rulePrimary.ID).
					Update("delete_source_after_success", true).Error; err != nil {
					return err
				}
				return tx.Model(&models.DbUploadTask{}).
					Where("id IN ?", pendingIDs).
					Updates(map[string]any{
						"source_cleanup_status": models.UploadSourceCleanupStatusPending,
						"source_cleanup_error":  "",
					}).Error
			}); resetErr != nil {
				t.Fatalf("reset pending cleanup fixture on round %d failed: %v", round, resetErr)
			}
		}
	}

	totalOps := len(allLats)
	measuredSec := float64(measuredNs) / 1e9
	cancelSec := float64(cancelTotalNs) / 1e9
	scanSec := float64(scanTotalNs) / 1e9

	throughput := 0.0
	if measuredSec > 0 {
		throughput = perftest.Round4(float64(totalOps) / measuredSec)
	}
	cancelOpsPerSec := 0.0
	if cancelSec > 0 {
		cancelOpsPerSec = perftest.Round4(float64(len(cancelLats)) / cancelSec)
	}
	scanOpsPerSec := 0.0
	if scanSec > 0 {
		scanOpsPerSec = perftest.Round4(float64(len(scanLats)) / scanSec)
	}

	sqlErrs := h.SQL.Errors.Snapshot()
	memStats := perftest.SnapshotMem(memBefore)
	dbSizeMB := h.DBSizeMB()

	extra := map[string]any{
		"engine":                   h.Engine,
		"skip_default_transaction": h.SkipTx,
		"sql_count":                h.SQL.SQLCount.Load(),
		"sql_cumulative_ms":        perftest.Round4(float64(h.SQL.SQLElapsedNs.Load()) / 1e6),
		"sql_error_count":          sqlErrs.ErrorCount,
		"tx_count":                 h.Tx.TxCount.Load(),
		"tx_rollback_count":        h.Tx.TxRollbackCount.Load(),
		"tx_cumulative_ms":         perftest.Round4(float64(h.Tx.TxElapsedNs.Load()) / 1e6),
		"db_size_mb":               dbSizeMB,
		"error_samples":            totalErrs.Samples(),

		"historical_upload_tasks": historicalTasks,
		"processed_files_rows":    totalTasks,
		"pending_cleanup_tasks":   pendingTasks,
		"cancel_rounds":           len(cancelLats),
		"cancel_duration_ms":      perftest.Round4(float64(cancelTotalNs) / 1e6),
		"cancel_ops_per_sec":      cancelOpsPerSec,
		"cancel_latency_ms":       perftest.ComputeLatency(cancelLats),
		"cancel_errors":           cancelErrs.Snapshot(),
		"scan_rounds":             len(scanLats),
		"scan_duration_ms":        perftest.Round4(float64(scanTotalNs) / 1e6),
		"scan_ops_per_sec":        scanOpsPerSec,
		"scan_latency_ms":         perftest.ComputeLatency(scanLats),
		"scan_errors":             scanErrs.Snapshot(),
	}
	if h.Engine == "pg18" || h.Engine == "postgres" {
		extra["pg_table_sizes_mb"] = perftest.PostgresTableSizesMB(
			h.DB,
			"upload_tasks",
			"directory_upload_processed_files",
			"directory_upload_rules",
		)
	}

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "dir-upload-cleanup",
		Variant:        h.Variant,
		DurationMs:     perftest.Round4(float64(measuredNs) / 1e6),
		Throughput:     throughput,
		ThroughputUnit: "ops/s",
		LatencyMs:      perftest.ComputeLatency(allLats),
		Errors:         totalErrs.Snapshot(),
		Mem:            memStats,
		Extra:          extra,
	})

	if snap := totalErrs.Snapshot(); snap.ErrorCount > 0 {
		t.Fatalf("dir-upload-cleanup encountered %d errors: %v", snap.ErrorCount, totalErrs.Samples())
	}
}
