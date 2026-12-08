package models_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/mediautil"
	"qmediasync/internal/models"
)

func TestFnosProxyMigrationRejectsPreV74SQLite(t *testing.T) {
	models.SetupFreshInitializationSQLiteForTest(t)
	if err := migration.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&models.Migrator{}).Where("id = 1").UpdateColumn("schema_version", 68).Error; err != nil {
		t.Fatal(err)
	}
	if err := migration.Migrate(); err == nil {
		t.Fatal("v68 database should be rejected by v74 online upgrade floor")
	}
}

func testMetadataDownloadMigration(t *testing.T, conn *gorm.DB) {
	t.Helper()
	previousDB := db.Db
	db.Db = conn
	t.Cleanup(func() { db.Db = previousDB })
	if err := migration.Migrate(); err != nil {
		t.Fatal(err)
	}
	var version models.Migrator
	if err := conn.First(&version).Error; err != nil || version.SchemaVersion != models.MaxVersionCode {
		t.Fatalf("version=%+v err=%v", version, err)
	}
	source := filepath.Join(t.TempDir(), "source")
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(source, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	baseline, err := mediautil.MetadataFingerprint(target)
	if err != nil {
		t.Fatal(err)
	}
	task := models.DbDownloadTask{
		Source:          models.DownloadSourceLocalFile,
		LocalSourcePath: source,
		LocalFullPath:   target,
		Size:            3,
		MTime:           100,
		ReplaceBaseline: baseline,
	}
	if err := conn.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	var loaded models.DbDownloadTask
	if err := conn.First(&loaded, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if loaded.ReplaceBaseline != baseline {
		t.Fatal("baseline not persisted")
	}
	loaded.Download()
	if err := conn.Model(&loaded).Update("status", models.DownloadStatusDownloading).Error; err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	var retry models.DbDownloadTask
	if err := conn.First(&retry, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	retry.Download()
	if retry.Status != models.DownloadStatusCompleted || retry.PublishedSHA256 == "" {
		t.Fatalf("recovery failed: %+v", retry)
	}
}

func TestMetadataDownloadMigrationSQLite(t *testing.T) {
	models.SetupFreshInitializationSQLiteForTest(t)
	testMetadataDownloadMigration(t, db.Db)
}

func TestStrmGenerationQueueMigration(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			testStrmGenerationQueueMigration(t, dialect)
		})
	}
}

func testStrmGenerationQueueMigration(t *testing.T, dialect string) {
	t.Helper()
	for _, failIndex := range []bool{false, true} {
		t.Run(fmt.Sprintf("index_failure_%t", failIndex), func(t *testing.T) {
			previousDB := db.Db
			t.Cleanup(func() { db.Db = previousDB })
			models.SetupStrmGenerationTaskTestDBForTest(t)
			if dialect == "postgres" {
				db.Db = models.SetupStrmGenerationQueuePostgresForTest(t)
			}
			if err := db.Db.AutoMigrate(&models.Migrator{}, &models.DbUploadTask{}, &models.DbDownloadTask{}, &models.Settings{}); err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Create(&models.Migrator{BaseModel: models.BaseModel{ID: 1}, SchemaVersion: models.MaxVersionCode}).Error; err != nil {
				t.Fatal(err)
			}
			want := models.StrmGenerationTask{
				BaseModel:     models.BaseModel{CreatedAt: 11, UpdatedAt: 12},
				Status:        models.StrmGenerationStatusFinalizing,
				LastRetryTime: 15,
				SkipReason:    "existing reason",
				SkippedItems:  2,
			}
			if err := db.Db.Create(&want).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Callback().Raw().Before("gorm:raw").Register("test:fail_queue_index", func(tx *gorm.DB) {
				if failIndex && strings.Contains(tx.Statement.SQL.String(), "CREATE INDEX IF NOT EXISTS "+migration.StrmGenerationQueueIndexName) {
					tx.AddError(errors.New("queue index creation failed"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			err := migration.Migrate()
			if failIndex {
				if err == nil || db.Db.Migrator().HasIndex(&models.StrmGenerationTask{}, migration.StrmGenerationQueueIndexName) {
					t.Fatalf("索引创建失败应返回错误且不创建索引：err=%v", err)
				}
				failIndex = false
				if err := migration.Migrate(); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if err := migration.Migrate(); err != nil {
				t.Fatal(err)
			}
			var version models.Migrator
			if err := db.Db.First(&version).Error; err != nil {
				t.Fatal(err)
			}
			if version.SchemaVersion != models.MaxVersionCode || !db.Db.Migrator().HasIndex(&models.StrmGenerationTask{}, migration.StrmGenerationQueueIndexName) {
				t.Fatalf("queue index migration incomplete: version %d", version.SchemaVersion)
			}
			var got models.StrmGenerationTask
			if err := db.Db.First(&got, want.ID).Error; err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("迁移及重试不能改写任务：got %+v, want %+v", got, want)
			}
		})
	}
}

func TestStrmGenerationQueueRepair(t *testing.T) {
	models.SetupStrmGenerationTaskTestDBForTest(t)
	if err := migration.BatchCreateTable(); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Migrator().DropIndex(&models.StrmGenerationTask{}, migration.StrmGenerationQueueIndexName); err != nil {
		t.Fatal(err)
	}
	if err := migration.BatchCreateTable(); err != nil {
		t.Fatal(err)
	}
	if !db.Db.Migrator().HasIndex(&models.StrmGenerationTask{}, migration.StrmGenerationQueueIndexName) {
		t.Fatal("repair missed queue index")
	}
}

func TestSyncPositionCacheResetPartialFailure(t *testing.T) {
	sp := models.SetupSyncScopeTestForTest(t)
	file := &models.SyncFile{
		SyncPathId:    sp.ID,
		SourceType:    sp.SourceType,
		AccountId:     sp.AccountId,
		RemoteDirPath: "/old",
		LocalFilePath: filepath.Join(t.TempDir(), "old.strm"),
	}
	if err := models.SaveSyncFilePosition(db.Db, file); err != nil {
		t.Fatal(err)
	}
	before, err := models.ReadSyncLogicalPositionsForTest(t.Context(), db.Db, sp.ID, true, "", "")
	if err != nil || len(before) != 1 {
		t.Fatalf("warm: %v %v", before, err)
	}
	tables := models.AllTables
	models.AllTables = []any{&models.SyncFile{}, &models.SyncPath{}}
	t.Cleanup(func() { models.AllTables = tables })
	if err := db.Db.Callback().Raw().Before("gorm:raw").Register("fail_second_drop", func(tx *gorm.DB) {
		if strings.Contains(tx.Statement.SQL.String(), "DROP TABLE") && strings.Contains(tx.Statement.SQL.String(), "sync_paths") {
			tx.AddError(errors.New("drop failed"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	err = migration.BatchDropTable()
	_ = db.Db.Callback().Raw().Remove("fail_second_drop")
	if err == nil {
		t.Fatal("expected partial reset error")
	}
	if err := db.Db.AutoMigrate(&models.SyncFile{}); err != nil {
		t.Fatal(err)
	}
	after, err := models.ReadSyncLogicalPositionsForTest(t.Context(), db.Db, sp.ID, true, "", "")
	if err != nil || len(after) != 0 {
		t.Fatalf("reset reused deleted positions: %v %v", after, err)
	}
}
