package migration

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

type v75PerfIndexSpec struct {
	model     any
	table     string
	name      string
	columns   []string
	predicate string
	ensure    func(*gorm.DB) error
}

var v75PerfIndexSpecs = []v75PerfIndexSpec{
	{
		model:     &models.DbUploadTask{},
		table:     "upload_tasks",
		name:      uploadTaskPendingSourceCleanupIndexName,
		columns:   []string{"source_cleanup_status", "status", "id"},
		predicate: models.UploadTaskPendingSourceCleanupPredicateSQL,
		ensure:    EnsureUploadTaskPendingSourceCleanupIndex,
	},
	{
		model:   &models.DirectoryUploadProcessedFile{},
		table:   "directory_upload_processed_files",
		name:    directoryUploadProcessedTaskRuleIndexName,
		columns: []string{"upload_task_id", "rule_id"},
		ensure:  EnsureDirectoryUploadProcessedTaskRuleIndex,
	},
	{
		model:     &models.StrmGenerationTask{},
		table:     "strm_generation_tasks",
		name:      strmGenerationActivePathNameIndexName,
		columns:   []string{"sync_path_id", "path", "file_name"},
		predicate: models.StrmGenerationActivePathPredicateSQL,
		ensure:    EnsureStrmGenerationActivePathIndex,
	},
}

func assertV75PerfIndexesSQLite(t *testing.T, conn *gorm.DB) {
	t.Helper()
	for _, spec := range v75PerfIndexSpecs {
		if !conn.Migrator().HasIndex(spec.model, spec.name) {
			t.Fatalf("missing v75 perf index %s on %s", spec.name, spec.table)
		}
		var indexList []struct {
			Name   string
			Unique bool
		}
		if err := conn.Raw("PRAGMA index_list(" + spec.table + ")").Scan(&indexList).Error; err != nil {
			t.Fatalf("PRAGMA index_list(%s) failed: %v", spec.table, err)
		}
		for _, idx := range indexList {
			if idx.Name == spec.name && idx.Unique {
				t.Fatalf("perf index %s must be non-unique", spec.name)
			}
		}
		var cols []string
		if err := conn.Raw("SELECT name FROM pragma_index_info(?) ORDER BY seqno", spec.name).Scan(&cols).Error; err != nil {
			t.Fatalf("pragma_index_info(%s) failed: %v", spec.name, err)
		}
		if !slices.Equal(cols, spec.columns) {
			t.Fatalf("index %s columns = %v, want %v", spec.name, cols, spec.columns)
		}
		if spec.predicate != "" {
			var ddl string
			if err := conn.Raw("SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?", spec.name).Scan(&ddl).Error; err != nil {
				t.Fatalf("read sqlite_master for %s failed: %v", spec.name, err)
			}
			if !strings.Contains(strings.ToLower(ddl), strings.ToLower(spec.predicate)) {
				t.Fatalf("index %s DDL %q missing predicate %q", spec.name, ddl, spec.predicate)
			}
		}
	}
}

func TestIndexV75PerfCreationPaths(t *testing.T) {
	t.Run("fresh_InitDB_and_RepairDatabase", func(t *testing.T) {
		setupFreshInitializationSQLite(t)
		existing, err := InitDB()
		if err != nil {
			t.Fatalf("InitDB failed: %v", err)
		}
		if existing {
			t.Fatal("fresh DB unexpectedly reported existing")
		}
		assertV75PerfIndexesSQLite(t, db.Db)

		// Drop all 3 indexes and verify RepairDatabase restores them idempotently.
		for _, spec := range v75PerfIndexSpecs {
			if err := db.Db.Migrator().DropIndex(spec.model, spec.name); err != nil {
				t.Fatalf("drop index %s failed: %v", spec.name, err)
			}
			if db.Db.Migrator().HasIndex(spec.model, spec.name) {
				t.Fatalf("index %s still present after drop", spec.name)
			}
		}
		for range 2 {
			if err := RepairDatabase(db.Db); err != nil {
				t.Fatalf("RepairDatabase failed: %v", err)
			}
			assertV75PerfIndexesSQLite(t, db.Db)
		}

		// Drop again and verify existing v75 Migrate() (ensureV75RuntimeIndexes) restores them.
		for _, spec := range v75PerfIndexSpecs {
			if err := db.Db.Migrator().DropIndex(spec.model, spec.name); err != nil {
				t.Fatalf("drop index %s failed: %v", spec.name, err)
			}
		}
		if err := Migrate(); err != nil {
			t.Fatalf("existing v75 Migrate failed: %v", err)
		}
		assertV75PerfIndexesSQLite(t, db.Db)
	})

	t.Run("upgrade_v74_to_v75", func(t *testing.T) {
		setupIsolatedUpgradeEnv(t)
		conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "upgrade_v75_perf_indexes.db"))
		db.Db = conn
		createCompleteV74Schema(t, conn)
		if err := conn.Create(&v74Settings{V74BaseModel: V74BaseModel{ID: 1}}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&v74ScrapeSettings{V74BaseModel: V74BaseModel{ID: 1}}).Error; err != nil {
			t.Fatal(err)
		}
		if err := Migrate(); err != nil {
			t.Fatalf("v74 -> v75 Migrate failed: %v", err)
		}
		assertV75PerfIndexesSQLite(t, conn)
	})

	t.Run("EnsureRestoreIndexes_all_and_independent", func(t *testing.T) {
		setupFreshInitializationSQLite(t)
		if err := CreateRestoreSchema(db.Db, models.AllTables); err != nil {
			t.Fatalf("CreateRestoreSchema failed: %v", err)
		}
		if err := EnsureRestoreIndexes(db.Db, models.AllTables); err != nil {
			t.Fatalf("EnsureRestoreIndexes failed: %v", err)
		}
		assertV75PerfIndexesSQLite(t, db.Db)

		for _, spec := range v75PerfIndexSpecs {
			t.Run(spec.name, func(t *testing.T) {
				setupFreshInitializationSQLite(t)
				// Absent table must be a no-op without creating the table.
				if err := spec.ensure(db.Db); err != nil {
					t.Fatalf("ensure on absent table failed: %v", err)
				}
				if db.Db.Migrator().HasTable(spec.model) {
					t.Fatalf("ensure helper created absent table %s", spec.table)
				}
				if err := CreateRestoreSchema(db.Db, []any{spec.model}); err != nil {
					t.Fatalf("CreateRestoreSchema(%s) failed: %v", spec.table, err)
				}
				for range 2 {
					if err := EnsureRestoreIndexes(db.Db, []any{spec.model}); err != nil {
						t.Fatalf("EnsureRestoreIndexes(%s) failed: %v", spec.table, err)
					}
					if !db.Db.Migrator().HasIndex(spec.model, spec.name) {
						t.Fatalf("EnsureRestoreIndexes(%s) did not create %s", spec.table, spec.name)
					}
				}
			})
		}
	})
}

func TestIndexV75PerfSQLiteQueryPlans(t *testing.T) {
	setupFreshInitializationSQLite(t)
	if _, err := InitDB(); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	assertV75PerfIndexesSQLite(t, db.Db)

	rule := models.DirectoryUploadRule{
		AccountId:                1,
		SourceType:               models.SourceType115,
		Enabled:                  true,
		MonitorPath:              "/monitor/movies",
		RemoteRootPath:           "/remote/movies",
		RemoteRootId:             "cid-1",
		DeleteSourceAfterSuccess: true,
		StrmEnabled:              true,
		LocalStrmPath:            "/strm/movies",
	}
	if err := db.Db.Create(&rule).Error; err != nil {
		t.Fatalf("create rule failed: %v", err)
	}

	const (
		historicalCount = 2000
		pendingCount    = 20
	)
	ruleID := rule.ID
	uploadTasks := make([]models.DbUploadTask, 0, historicalCount+pendingCount)
	processedFiles := make([]models.DirectoryUploadProcessedFile, 0, historicalCount+pendingCount)
	strmTasks := make([]models.StrmGenerationTask, 0, historicalCount+pendingCount)

	for i := 1; i <= historicalCount+pendingCount; i++ {
		cleanupStatus := models.UploadSourceCleanupStatusCompleted
		if i > historicalCount {
			cleanupStatus = models.UploadSourceCleanupStatusPending
		}
		if i%2 == 0 && i <= historicalCount {
			cleanupStatus = models.UploadSourceCleanupStatusNone
		}
		var taskRuleID *uint
		if i%2 == 0 {
			taskRuleID = models.UintPtr(ruleID)
		}
		uploadTasks = append(uploadTasks, models.DbUploadTask{
			BaseModel:             models.BaseModel{ID: uint(i)},
			Source:                models.UploadSourceDirectoryMonitor,
			SourceType:            models.SourceType115,
			AccountId:             1,
			SyncPathId:            10,
			DirectoryUploadRuleId: taskRuleID,
			LocalFullPath:         fmt.Sprintf("/monitor/movies/item-%05d.mkv", i),
			RemoteFullPath:        fmt.Sprintf("/remote/movies/item-%05d.mkv", i),
			FileName:              fmt.Sprintf("item-%05d.mkv", i),
			Status:                models.UploadStatusCompleted,
			SourceCleanupStatus:   cleanupStatus,
		})
		processedFiles = append(processedFiles, models.DirectoryUploadProcessedFile{
			BaseModel:     models.BaseModel{ID: uint(i)},
			RuleId:        ruleID,
			SyncPathId:    10,
			AccountId:     1,
			ScopeHash:     "scope-hash-1",
			SourceKey:     fmt.Sprintf("source-key-%05d", i),
			RelativePath:  fmt.Sprintf("item-%05d.mkv", i),
			LocalFullPath: fmt.Sprintf("/monitor/movies/item-%05d.mkv", i),
			Result:        models.DirectoryUploadProcessedResultUploaded,
			UploadTaskId:  uint(i),
		})
		strmStatus := models.StrmGenerationStatusCompleted
		parentID := uint(0)
		if i > historicalCount {
			strmStatus = models.StrmGenerationStatusPending
			if i%2 == 0 {
				strmStatus = models.StrmGenerationStatusRunning
				parentID = 1
			}
		}
		strmTasks = append(strmTasks, models.StrmGenerationTask{
			BaseModel:    models.BaseModel{ID: uint(i)},
			Source:       models.StrmGenerationSourceWebhook,
			TaskType:     models.StrmGenerationTaskTypeFile,
			ParentTaskId: parentID,
			UploadTaskId: uint(i),
			SyncPathId:   10,
			AccountId:    1,
			Path:         fmt.Sprintf("/remote/movies/dir-%02d", i%20),
			FileName:     fmt.Sprintf("item-%05d.mkv", i),
			Status:       strmStatus,
		})
	}
	if err := db.Db.CreateInBatches(&uploadTasks, 500).Error; err != nil {
		t.Fatalf("seed upload_tasks failed: %v", err)
	}
	if err := db.Db.CreateInBatches(&processedFiles, 500).Error; err != nil {
		t.Fatalf("seed directory_upload_processed_files failed: %v", err)
	}
	if err := db.Db.CreateInBatches(&strmTasks, 500).Error; err != nil {
		t.Fatalf("seed strm_generation_tasks failed: %v", err)
	}
	if err := db.Db.Exec("ANALYZE").Error; err != nil {
		t.Fatalf("ANALYZE failed: %v", err)
	}

	assertPlanUsesIndexes := func(t *testing.T, query string, args []any, requiredIndexes ...string) {
		t.Helper()
		var plan []struct {
			Detail string
		}
		if err := db.Db.Raw("EXPLAIN QUERY PLAN "+query, args...).Scan(&plan).Error; err != nil {
			t.Fatalf("EXPLAIN QUERY PLAN failed: %v", err)
		}
		details := make([]string, len(plan))
		for i, step := range plan {
			details[i] = step.Detail
		}
		joined := strings.Join(details, " | ")
		for _, wantIdx := range requiredIndexes {
			if !strings.Contains(joined, wantIdx) {
				t.Fatalf("query plan did not use index %s:\nquery: %s\nplan:  %s", wantIdx, query, joined)
			}
		}
		t.Logf("plan=%s", joined)
	}

	t.Run("cancelPendingDirectoryUploadCleanupWithDB", func(t *testing.T) {
		updateSQL := `UPDATE upload_tasks
			SET source_cleanup_status = ?, source_cleanup_error = ?
			WHERE ` + models.UploadTaskPendingSourceCleanupPredicateSQL + `
			  AND (directory_upload_rule_id IN (?) OR EXISTS (
			    SELECT 1 FROM directory_upload_processed_files p
			    WHERE p.upload_task_id = upload_tasks.id AND p.rule_id IN (?)
			  ))`
		assertPlanUsesIndexes(
			t,
			updateSQL,
			[]any{models.UploadSourceCleanupStatusNone, "cancelled", ruleID, ruleID},
			uploadTaskPendingSourceCleanupIndexName,
			directoryUploadProcessedTaskRuleIndexName,
		)
	})

	t.Run("CleanupCompletedStrmDependencies_query", func(t *testing.T) {
		cleanupSQL := `SELECT * FROM upload_tasks
			WHERE id > ? AND source = ? AND status = ? AND ` + models.UploadTaskPendingSourceCleanupPredicateSQL + `
			  AND (
			    (EXISTS (
			      SELECT 1 FROM strm_generation_tasks AS strm
			      WHERE strm.upload_task_id = upload_tasks.id
			        AND strm.task_type = ? AND strm.status = ?
			        AND NOT EXISTS (
			          SELECT 1 FROM strm_generation_tasks AS newer
			          WHERE newer.upload_task_id = strm.upload_task_id AND newer.id > strm.id
			        )
			    )
			    AND NOT EXISTS (
			      SELECT 1 FROM strm_generation_tasks AS active
			      WHERE active.upload_task_id = upload_tasks.id
			        AND active.status IN ('pending', 'running', 'finalizing', 'waiting_children')
			    ))
			    OR (EXISTS (
			      SELECT 1 FROM directory_upload_rules AS dur
			      WHERE dur.id = upload_tasks.directory_upload_rule_id
			        AND dur.strm_enabled = ?
			    )
			    OR EXISTS (
			      SELECT 1 FROM directory_upload_processed_files AS dupf
			      INNER JOIN directory_upload_rules AS dur ON dur.id = dupf.rule_id
			      WHERE dupf.upload_task_id = upload_tasks.id
			        AND dur.strm_enabled = ?
			    ))
			  )
			ORDER BY id ASC LIMIT ?`
		assertPlanUsesIndexes(
			t,
			cleanupSQL,
			[]any{
				0,
				models.UploadSourceDirectoryMonitor,
				models.UploadStatusCompleted,
				models.StrmGenerationTaskTypeFile,
				models.StrmGenerationStatusCompleted,
				false,
				false,
				200,
			},
			uploadTaskPendingSourceCleanupIndexName,
			directoryUploadProcessedTaskRuleIndexName,
		)
	})

	t.Run("active_webhook_path_name_lookup_single", func(t *testing.T) {
		singleSQL := `SELECT * FROM strm_generation_tasks
			WHERE sync_path_id = ? AND task_type = ? AND parent_task_id > 0
			  AND download_meta = ? AND refresh_media_servers = ?
			  AND (directory_upload_rule_id IS NULL OR directory_upload_rule_id = 0)
			  AND ` + models.StrmGenerationActivePathPredicateSQL + `
			  AND path = ? AND file_name = ?
			ORDER BY id ASC`
		assertPlanUsesIndexes(
			t,
			singleSQL,
			[]any{
				10,
				models.StrmGenerationTaskTypeFile,
				false,
				false,
				"/remote/movies/dir-02",
				"item-02002.mkv",
			},
			strmGenerationActivePathNameIndexName,
		)
	})

	t.Run("active_webhook_path_name_lookup_batch", func(t *testing.T) {
		batchSQL := `SELECT * FROM strm_generation_tasks
			WHERE sync_path_id = ? AND COALESCE(parent_task_id, 0) = 0
			  AND download_meta = ? AND refresh_media_servers = ?
			  AND task_type IN (?, ?)
			  AND ` + models.StrmGenerationActivePathPredicateSQL + `
			  AND (directory_upload_rule_id IS NULL OR directory_upload_rule_id = 0)
			  AND path IN (?, ?) AND file_name IN (?, ?)
			ORDER BY id ASC`
		assertPlanUsesIndexes(
			t,
			batchSQL,
			[]any{
				10,
				false,
				false,
				models.StrmGenerationTaskTypeFile,
				models.StrmGenerationTaskTypeFileDelete,
				"/remote/movies/dir-01",
				"/remote/movies/dir-03",
				"item-02001.mkv",
				"item-02003.mkv",
			},
			strmGenerationActivePathNameIndexName,
		)
	})
}
