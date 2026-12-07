package models

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
)

func TestInitEmbyConfig默认开启Webhook鉴权(t *testing.T) {
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb

	if err := db.Db.AutoMigrate(&MediaServerConfig{}); err != nil {
		t.Fatalf("迁移 MediaServerConfig 失败: %v", err)
	}

	InitEmbyConfig()

	config, err := GetEmbyConfigFromDB()
	if err != nil {
		t.Fatalf("查询 Emby 配置失败: %v", err)
	}
	if !config.WebhookAuthEnabled {
		t.Fatalf("WebhookAuthEnabled = %v, want true", config.WebhookAuthEnabled)
	}
}

func TestEmbyConfig状态字段迁移默认值(t *testing.T) {
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb

	type minimalMediaServerConfig struct {
		BaseModel
		MediaServerType MediaServerType `gorm:"column:media_server_type;size:16;uniqueIndex:idx_media_server_configs_type;not null"`
		ServerURL       string          `gorm:"column:server_url;type:text"`
		APIKey          string          `gorm:"column:api_key;type:text"`
		SyncEnabled     bool            `gorm:"column:sync_enabled;default:false"`
		SyncCron        string          `gorm:"column:sync_cron;type:text;default:'0 * * * *'"`
		LastSyncedAt    int64           `gorm:"column:last_synced_at;default:0"`
	}
	if err := db.Db.Table("media_server_configs").AutoMigrate(&minimalMediaServerConfig{}); err != nil {
		t.Fatalf("创建最小 media_server_configs 表失败: %v", err)
	}
	if err := db.Db.Exec(`
		INSERT INTO media_server_configs (created_at, updated_at, media_server_type, server_url, api_key, sync_enabled, sync_cron, last_synced_at)
		VALUES (1, 1, 'emby', 'http://emby.local', 'key', 1, '0 * * * *', 123)
	`).Error; err != nil {
		t.Fatalf("插入测试 MediaServerConfig 失败: %v", err)
	}

	if err := db.Db.AutoMigrate(&MediaServerConfig{}); err != nil {
		t.Fatalf("迁移 MediaServerConfig 失败: %v", err)
	}

	config, err := GetEmbyConfigFromDB()
	if err != nil {
		t.Fatalf("查询 MediaServerConfig 失败: %v", err)
	}
	if config.IsRunning {
		t.Fatal("IsRunning = true, want false")
	}
	if config.SyncMode != "" && config.SyncMode != EmbySyncModeIdle {
		t.Fatalf("SyncMode = %q, want empty or idle", config.SyncMode)
	}
	if config.StartedAt != 0 || config.LastFullSyncAt != 0 || config.LastIncrementalSyncAt != 0 || config.LastSavedCursorAt != 0 {
		t.Fatalf("状态时间字段默认值异常: %+v", config)
	}
	if config.LastProcessedCount != 0 || config.LastError != "" {
		t.Fatalf("状态结果字段默认值异常: %+v", config)
	}
}

func TestEmbySyncRunStateLifecycle(t *testing.T) {
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb

	if err := db.Db.AutoMigrate(&MediaServerConfig{}); err != nil {
		t.Fatalf("迁移 MediaServerConfig 失败: %v", err)
	}
	config := &MediaServerConfig{MediaServerType: MediaServerEmby, Enabled: true, SyncEnabled: true, SyncCron: "0 * * * *"}
	if err := db.Db.Create(config).Error; err != nil {
		t.Fatalf("创建 Emby 配置失败: %v", err)
	}

	started, err := StartEmbySyncRun(EmbySyncModeFull, 100)
	if err != nil {
		t.Fatalf("StartEmbySyncRun() error = %v", err)
	}
	if !started {
		t.Fatal("StartEmbySyncRun() started = false, want true")
	}

	started, err = StartEmbySyncRun(EmbySyncModeIncremental, 101)
	if err != nil {
		t.Fatalf("StartEmbySyncRun() second error = %v", err)
	}
	if started {
		t.Fatal("StartEmbySyncRun() second started = true, want false")
	}

	fresh, err := GetEmbyConfigFromDB()
	if err != nil {
		t.Fatalf("GetEmbyConfigFromDB() error = %v", err)
	}
	if !fresh.IsRunning || fresh.SyncMode != EmbySyncModeFull || fresh.StartedAt != 100 {
		t.Fatalf("运行中状态异常: %+v", fresh)
	}

	if err := FinishEmbySyncRun(EmbySyncModeFull, 42, 200, nil); err != nil {
		t.Fatalf("FinishEmbySyncRun() success error = %v", err)
	}
	fresh, err = GetEmbyConfigFromDB()
	if err != nil {
		t.Fatalf("GetEmbyConfigFromDB() after success error = %v", err)
	}
	if fresh.IsRunning || fresh.SyncMode != EmbySyncModeIdle || fresh.StartedAt != 0 {
		t.Fatalf("完成后运行状态异常: %+v", fresh)
	}
	if fresh.LastSyncedAt != 200 || fresh.LastFullSyncAt != 200 || fresh.LastProcessedCount != 42 || fresh.LastError != "" || fresh.LastSuccessSyncMode != EmbySyncModeFull {
		t.Fatalf("完成后结果状态异常: %+v", fresh)
	}
}

func TestEmbySyncRunFailureState(t *testing.T) {
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb

	if err := db.Db.AutoMigrate(&MediaServerConfig{}); err != nil {
		t.Fatalf("迁移 MediaServerConfig 失败: %v", err)
	}
	if err := db.Db.Create(&MediaServerConfig{MediaServerType: MediaServerEmby, Enabled: true, SyncEnabled: true, SyncCron: "0 * * * *"}).Error; err != nil {
		t.Fatalf("创建 Emby 配置失败: %v", err)
	}
	if started, err := StartEmbySyncRun(EmbySyncModeIncremental, 300); err != nil || !started {
		t.Fatalf("StartEmbySyncRun() = %v, %v, want true, nil", started, err)
	}

	if err := FinishEmbySyncRun(EmbySyncModeIncremental, 7, 400, errTestEmbySyncFailure{}); err != nil {
		t.Fatalf("FinishEmbySyncRun() failure error = %v", err)
	}

	fresh, err := GetEmbyConfigFromDB()
	if err != nil {
		t.Fatalf("GetEmbyConfigFromDB() error = %v", err)
	}
	if fresh.IsRunning || fresh.SyncMode != EmbySyncModeIdle || fresh.StartedAt != 0 {
		t.Fatalf("失败后运行状态异常: %+v", fresh)
	}
	if fresh.LastSyncedAt != 0 || fresh.LastIncrementalSyncAt != 0 {
		t.Fatalf("失败后不应推进同步时间: %+v", fresh)
	}
	if fresh.LastError != "同步失败" || fresh.LastProcessedCount != 7 {
		t.Fatalf("失败后错误状态异常: %+v", fresh)
	}
}

func TestResetStaleEmbySyncRunOnStartup清理遗留运行标记且不推进游标(t *testing.T) {
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb

	if err := db.Db.AutoMigrate(&MediaServerConfig{}); err != nil {
		t.Fatalf("迁移 MediaServerConfig 失败: %v", err)
	}
	if err := db.Db.Create(&MediaServerConfig{
		MediaServerType:       MediaServerEmby,
		SyncEnabled:           true,
		SyncCron:              "0 * * * *",
		LastSyncedAt:          1000,
		LastFullSyncAt:        900,
		LastIncrementalSyncAt: 800,
		LastSavedCursorAt:     700,
		LastProcessedCount:    6,
		IsRunning:             true,
		SyncMode:              EmbySyncModeIncremental,
		StartedAt:             600,
	}).Error; err != nil {
		t.Fatalf("创建 Emby 配置失败: %v", err)
	}

	if err := ResetStaleEmbySyncRunOnStartup(); err != nil {
		t.Fatalf("ResetStaleEmbySyncRunOnStartup() error = %v", err)
	}

	fresh, err := GetEmbyConfigFromDB()
	if err != nil {
		t.Fatalf("GetEmbyConfigFromDB() error = %v", err)
	}
	if fresh.IsRunning || fresh.SyncMode != EmbySyncModeIdle || fresh.StartedAt != 0 {
		t.Fatalf("启动清理后运行状态异常: %+v", fresh)
	}
	if fresh.LastSyncedAt != 1000 || fresh.LastFullSyncAt != 900 || fresh.LastIncrementalSyncAt != 800 || fresh.LastSavedCursorAt != 700 {
		t.Fatalf("启动清理不应推进或清空同步时间和游标: %+v", fresh)
	}
	if fresh.LastProcessedCount != 6 {
		t.Fatalf("LastProcessedCount = %d, want 6", fresh.LastProcessedCount)
	}
	if fresh.LastError == "" {
		t.Fatal("启动清理应记录 last_error")
	}
}

func TestFinishEmbyIncrementalSyncRun推进游标(t *testing.T) {
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb

	if err := db.Db.AutoMigrate(&MediaServerConfig{}); err != nil {
		t.Fatalf("迁移 MediaServerConfig 失败: %v", err)
	}
	if err := db.Db.Create(&MediaServerConfig{MediaServerType: MediaServerEmby, Enabled: true, SyncEnabled: true, SyncCron: "0 * * * *"}).Error; err != nil {
		t.Fatalf("创建 Emby 配置失败: %v", err)
	}
	if started, err := StartEmbySyncRun(EmbySyncModeIncremental, 500); err != nil || !started {
		t.Fatalf("StartEmbySyncRun() = %v, %v, want true, nil", started, err)
	}

	if err := FinishEmbyIncrementalSyncRun(9, 600, 550, nil); err != nil {
		t.Fatalf("FinishEmbyIncrementalSyncRun() error = %v", err)
	}

	fresh, err := GetEmbyConfigFromDB()
	if err != nil {
		t.Fatalf("GetEmbyConfigFromDB() error = %v", err)
	}
	if fresh.LastSyncedAt != 600 || fresh.LastIncrementalSyncAt != 600 || fresh.LastSuccessSyncMode != EmbySyncModeIncremental {
		t.Fatalf("增量同步时间异常: %+v", fresh)
	}
	if fresh.LastSavedCursorAt != 550 {
		t.Fatalf("LastSavedCursorAt = %d, want 550", fresh.LastSavedCursorAt)
	}
}

func TestFinishEmbyIncrementalSyncRun失败不推进游标(t *testing.T) {
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb

	if err := db.Db.AutoMigrate(&MediaServerConfig{}); err != nil {
		t.Fatalf("迁移 MediaServerConfig 失败: %v", err)
	}
	if err := db.Db.Create(&MediaServerConfig{MediaServerType: MediaServerEmby, Enabled: true, SyncEnabled: true, SyncCron: "0 * * * *", LastSavedCursorAt: 123}).Error; err != nil {
		t.Fatalf("创建 Emby 配置失败: %v", err)
	}
	if started, err := StartEmbySyncRun(EmbySyncModeIncremental, 500); err != nil || !started {
		t.Fatalf("StartEmbySyncRun() = %v, %v, want true, nil", started, err)
	}

	if err := FinishEmbyIncrementalSyncRun(3, 600, 550, errTestEmbySyncFailure{}); err != nil {
		t.Fatalf("FinishEmbyIncrementalSyncRun() error = %v", err)
	}

	fresh, err := GetEmbyConfigFromDB()
	if err != nil {
		t.Fatalf("GetEmbyConfigFromDB() error = %v", err)
	}
	if fresh.LastSavedCursorAt != 123 {
		t.Fatalf("LastSavedCursorAt = %d, want 123", fresh.LastSavedCursorAt)
	}
	if fresh.LastIncrementalSyncAt != 0 || fresh.LastSyncedAt != 0 {
		t.Fatalf("失败后不应推进同步时间: %+v", fresh)
	}
}

type errTestEmbySyncFailure struct{}

func (errTestEmbySyncFailure) Error() string {
	return "同步失败"
}

func TestMediaLibraryConfigClientRejectsInvalidOwner(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	for _, kind := range []MediaServerType{"", "other"} {
		config := &MediaServerConfig{MediaServerType: kind, ServerURL: server.URL, APIKey: "key"}
		if _, err := config.Client().CheckConnection(t.Context()); err == nil {
			t.Fatalf("invalid owner %q silently used Emby", kind)
		}
		if _, err := config.Client().GetServerID(t.Context()); err == nil {
			t.Fatalf("invalid owner %q queried a server identity", kind)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("invalid owner reached a remote server")
	}
}

func TestMediaLibrarySyncRunIsolatedAndGated(t *testing.T) {
	connection, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	previous := db.Db
	db.Db = connection
	t.Cleanup(func() { db.Db = previous })
	if err := connection.AutoMigrate(&MediaServerConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := connection.Create(&MediaServerConfig{MediaServerType: MediaServerEmby, Enabled: true, SyncEnabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := connection.Create(&MediaServerConfig{MediaServerType: MediaServerJellyfin}).Error; err != nil {
		t.Fatal(err)
	}
	if started, err := StartMediaLibrarySyncRun(MediaServerJellyfin, EmbySyncModeFull, 100); err != nil || started {
		t.Fatalf("disabled service started: %v %v", started, err)
	}
	if started, err := StartMediaLibrarySyncRun(MediaServerEmby, EmbySyncModeFull, 101); err != nil || !started {
		t.Fatalf("enabled Emby did not start: %v %v", started, err)
	}
	if err := connection.Model(&MediaServerConfig{}).Where("media_server_type = ?", MediaServerJellyfin).Updates(map[string]any{"enabled": true, "sync_enabled": false}).Error; err != nil {
		t.Fatal(err)
	}
	if started, err := StartMediaLibrarySyncRun(MediaServerJellyfin, EmbySyncModeFull, 102); err != nil || started {
		t.Fatalf("disabled sync started: %v %v", started, err)
	}
	if err := connection.Model(&MediaServerConfig{}).Where("media_server_type = ?", MediaServerJellyfin).Update("sync_enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	if started, err := StartMediaLibrarySyncRun(MediaServerJellyfin, EmbySyncModeIncremental, 103); err != nil || !started {
		t.Fatalf("Emby running blocked independent Jellyfin: %v %v", started, err)
	}
	if err := FinishMediaLibrarySyncRun(MediaServerEmby, EmbySyncModeFull, 7, 200, errTestEmbySyncFailure{}); err != nil {
		t.Fatal(err)
	}
	embyConfig, err := ReadMediaLibraryConfigSnapshot(MediaServerEmby)
	if err != nil {
		t.Fatal(err)
	}
	jellyfin, err := ReadMediaLibraryConfigSnapshot(MediaServerJellyfin)
	if err != nil {
		t.Fatal(err)
	}
	if embyConfig.IsRunning || embyConfig.LastProcessedCount != 7 || embyConfig.LastError == "" || !jellyfin.IsRunning || jellyfin.StartedAt != 103 || jellyfin.SyncMode != EmbySyncModeIncremental || jellyfin.LastError != "" {
		t.Fatalf("run state crossed owners: Emby=%+v Jellyfin=%+v", embyConfig, jellyfin)
	}
}
