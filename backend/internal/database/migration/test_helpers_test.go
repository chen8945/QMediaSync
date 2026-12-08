package migration

import (
	"encoding/json"
	"io"
	"log"
	"path"
	"strings"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
)

func setupQueueStatusTestDB(t *testing.T) {
	t.Helper()
	oldDB, oldLogger := db.Db, helpers.AppLogger
	if helpers.AppLogger == nil {
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	}
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDB
	t.Cleanup(func() {
		db.Db, helpers.AppLogger = oldDB, oldLogger
	})
	if err := db.Db.AutoMigrate(&models.DbDownloadTask{}, &models.DbUploadTask{}, &models.UploadSession{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
}

func setupSyncLedgerTestDB(t *testing.T) {
	t.Helper()
	originalDB := db.Db
	originalConfigDir := helpers.ConfigDir
	originalGlobalConfig := helpers.GlobalConfig
	originalLogger := helpers.AppLogger
	oldHub := realtime.GlobalSyncTaskHub
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	db.Db = testDB
	helpers.ConfigDir = t.TempDir()
	helpers.GlobalConfig = *helpers.MakeDefaultConfig()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	realtime.GlobalSyncTaskHub = realtime.NewSyncTaskHub()
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = originalDB
		helpers.ConfigDir = originalConfigDir
		helpers.GlobalConfig = originalGlobalConfig
		helpers.AppLogger = originalLogger
		realtime.GlobalSyncTaskHub = oldHub
	})
	if err := db.Db.AutoMigrate(&models.Sync{}, &models.SyncPath{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
}

func embyJSON(value any) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func embyDirectoryPathRepresentations(directory string) []string {
	directory = strings.TrimSpace(strings.ReplaceAll(directory, "\\", "/"))
	if directory == "" {
		return nil
	}
	if !strings.HasPrefix(directory, "/") {
		directory = "/" + directory
	}
	directory = path.Clean(directory)
	if directory == "/" {
		return []string{"/", "."}
	}
	return []string{directory, strings.TrimPrefix(directory, "/")}
}
