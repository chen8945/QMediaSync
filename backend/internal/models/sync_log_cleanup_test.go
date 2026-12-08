package models

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/platform/testfs"
)

func seedOrphanSyncLogs(t *testing.T) {
	t.Helper()
	dir := filepath.Join(helpers.ConfigDir, helpers.SyncLogDir())
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	record := Sync{BaseModel: BaseModel{ID: 101}, Status: SyncStatusCompleted}
	if err := db.Db.Create(&record).Error; err != nil {
		t.Fatal(err)
	}
	// 使用实际全局日志路径检验特殊配置排除。
	helpers.GlobalConfig.Log.App = filepath.ToSlash(filepath.Join(helpers.SyncLogDir(), "sync_999.log"))
	for _, path := range []string{SyncLogFullPath(101), SyncLogFullPath(102), SyncLogFullPath(999), LegacySyncLogFullPath(103), filepath.Join(dir, "sync_001.log"), filepath.Join(dir, "sync_104.log.gz"), filepath.Join(dir, "sync_bad.log")} {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
func assertOrphanSyncCleanup(t *testing.T) {
	t.Helper()
	ClearExpiredSyncRecords(7)
	for _, id := range []uint{102, 103} {
		path := SyncLogFullPath(id)
		if id == 103 {
			path = LegacySyncLogFullPath(id)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("orphan retained %s: %v", path, err)
		}
	}
	for _, path := range []string{SyncLogFullPath(101), SyncLogFullPath(999), filepath.Join(helpers.ConfigDir, helpers.SyncLogDir(), "sync_001.log"), filepath.Join(helpers.ConfigDir, helpers.SyncLogDir(), "sync_104.log.gz"), filepath.Join(helpers.ConfigDir, helpers.SyncLogDir(), "sync_bad.log")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("protected log removed: %s", path)
		}
	}
}
func TestOrphanSyncLogCleanupWithoutExpiredRecords(t *testing.T) {
	setupSyncDeleteTestDB(t)
	seedOrphanSyncLogs(t)
	assertOrphanSyncCleanup(t)
}
func TestOrphanSyncLogQueryFailurePreservesFiles(t *testing.T) {
	setupSyncDeleteTestDB(t)
	seedOrphanSyncLogs(t)
	const hook = "test:orphan_query_failure"
	if err := db.Db.Callback().Query().Before("gorm:query").Register(hook, func(tx *gorm.DB) { tx.AddError(errors.New("query failed")) }); err != nil {
		t.Fatal(err)
	}
	if err := clearOrphanSyncLogs(t.Context()); err == nil {
		t.Fatal("query error ignored")
	}
	for _, id := range []uint{101, 102, 999} {
		if _, err := os.Stat(SyncLogFullPath(id)); err != nil {
			t.Fatal(err)
		}
	}
	db.Db.Callback().Query().Remove(hook)
	assertOrphanSyncCleanup(t)
}
func TestOrphanSyncLogRechecksRecordBeforeDelete(t *testing.T) {
	setupSyncDeleteTestDB(t)
	seedOrphanSyncLogs(t)
	if err := removeOrphanSyncLog(t.Context(), 101, SyncLogFullPath(101)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(SyncLogFullPath(101)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := removeOrphanSyncLog(ctx, 102, SyncLogFullPath(102)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := os.Stat(SyncLogFullPath(102)); err != nil {
		t.Fatal(err)
	}
}
func TestOrphanSyncLogSymlinkPreserved(t *testing.T) {
	setupSyncDeleteTestDB(t)
	dir := filepath.Join(helpers.ConfigDir, helpers.SyncLogDir())
	os.MkdirAll(dir, 0755)
	target := filepath.Join(helpers.ConfigDir, "target")
	os.WriteFile(target, []byte("keep"), 0600)
	link := SyncLogFullPath(201)
	testfs.Symlink(t, target, link)
	if err := clearOrphanSyncLogs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatal(err)
	}
}

func TestOrphanSyncLogMaintenancePreservesFiles(t *testing.T) {
	setupSyncDeleteTestDB(t)
	database := db.InitSqlite3(filepath.Join(t.TempDir(), "maintenance.db"))
	pool, err := database.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	db.Db = database
	if err := database.AutoMigrate(&Sync{}); err != nil {
		t.Fatal(err)
	}
	seedOrphanSyncLogs(t)
	if _, err := db.BeginMaintenance(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	if err := clearOrphanSyncLogs(t.Context()); !errors.Is(err, db.ErrMaintenance) {
		t.Fatalf("maintenance ignored: %v", err)
	}
	if _, err := os.Stat(SyncLogFullPath(102)); err != nil {
		t.Fatal(err)
	}
}
