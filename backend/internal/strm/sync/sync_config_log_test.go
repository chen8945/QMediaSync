package syncstrm

import (
	"bytes"
	"log"
	"testing"

	"gorm.io/gorm"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestNewSyncStrmForStrmGenerationDoesNotLogEffectiveStrmConfig(t *testing.T) {
	var logBuf bytes.Buffer
	originalLogger := helpers.AppLogger
	originalConfigDir := helpers.ConfigDir
	originalSettingsGlobal := configsettings.SettingsGlobal
	originalDb := db.Db

	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDb.DB()
	if err != nil {
		t.Fatalf("获取测试数据库连接失败: %v", err)
	}
	t.Cleanup(func() {
		_ = sqlDB.Close()
		helpers.AppLogger = originalLogger
		helpers.ConfigDir = originalConfigDir
		configsettings.SettingsGlobal = originalSettingsGlobal
		db.Db = originalDb
	})

	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	helpers.ConfigDir = t.TempDir()
	configsettings.SettingsGlobal = &models.Settings{}
	db.Db = testDb
	if err := db.Db.AutoMigrate(&models.Settings{}, &models.Sync{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	settings := &models.Settings{
		FileDetailThreads: 2,
		OpenlistQPS:       3,
		VideoExtArr:       []string{".mp4", ".mkv"},
		MetaExtArr:        []string{".nfo", ".jpg"},
	}
	if err := db.Db.Create(settings).Error; err != nil {
		t.Fatalf("创建测试设置失败: %v", err)
	}

	syncPath := &models.SyncPath{
		ID:           7,
		CustomConfig: false,
		LocalPath:    helpers.ConfigDir,
		RemotePath:   "动漫",
		SourceType:   models.SourceTypeLocal,
	}

	syncStrm := NewSyncStrmForStrmGeneration(syncPath, nil)
	if syncStrm == nil {
		t.Fatal("NewSyncStrmForStrmGeneration() 返回 nil")
	}
	t.Cleanup(syncStrm.Cancel)

	if logBuf.Len() != 0 {
		t.Fatalf("STRM 后处理同步器构造阶段应保持静默，实际日志：%s", logBuf.String())
	}
}
