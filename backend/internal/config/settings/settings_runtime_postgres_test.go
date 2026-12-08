//go:build integration

package settings

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func setupSettingsPostgres(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("QMS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires QMS_TEST_POSTGRES_DSN for an isolated PostgreSQL test database")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.User == nil || parsed.Host == "" {
		t.Fatal("QMS_TEST_POSTGRES_DSN must be a PostgreSQL URL")
	}
	admin, err := gorm.Open(postgres.New(postgres.Config{DriverName: "pgx", DSN: dsn}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	adminSQL, err := admin.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { adminSQL.Close() })
	schema := fmt.Sprintf("qms_settings_%d_%d", os.Getpid(), time.Now().UnixNano())
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	})
	query := parsed.Query()
	query.Set("search_path", schema)
	query.Set("application_name", schema)
	query.Set("statement_timeout", "15000")
	parsed.RawQuery = query.Encode()
	conn, err := gorm.Open(postgres.New(postgres.Config{DriverName: "pgx", DSN: parsed.String()}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(4)
	sqlDB.SetMaxIdleConns(4)
	previousDB, previousLogger := db.Db, helpers.AppLogger
	ctx, cancel := context.WithCancel(t.Context())
	conn = conn.WithContext(ctx)
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		cancel()
		if err := sqlDB.Close(); err != nil {
			t.Error(err)
		}
		db.Db, helpers.AppLogger = previousDB, previousLogger
	})
	return conn
}

func TestSettingsPostgresCommittedValuesAndAtomicFailure(t *testing.T) {
	conn := setupSettingsPostgres(t)
	oldSettings, oldSnapshot := SettingsGlobal, committedSettings.Load()
	oldHook := threadSettingsApply.Load()
	threadSettingsApply.Store(nil)
	if err := conn.AutoMigrate(&models.Settings{}, &models.ScrapeSettings{}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.Settings{
		SettingThreads: models.SettingThreads{
			DownloadThreads:   1,
			UploadThreads:     2,
			FileDetailThreads: 3,
		},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.ScrapeSettings{TmdbApiKey: "old", FanartApiKey: "old-fanart"}).Error; err != nil {
		t.Fatal(err)
	}
	LoadSettings()
	LoadScrapeSettings()
	if err := StartSettingsRuntime(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = StopSettingsRuntime(context.Background())
		SettingsGlobal = oldSettings
		committedSettings.Store(oldSnapshot)
		threadSettingsApply.Store(oldHook)
	})
	ctx := context.Background()
	next := GetScrapeSettingsSnapshot()
	next.TmdbApiKey = "committed"
	next.FanartApiKey = "committed-fanart"
	if err := SaveTmdbSettings(ctx, next); err != nil {
		t.Fatal(err)
	}
	if current := GetScrapeSettingsSnapshot(); current.TmdbApiKey != next.TmdbApiKey || current.FanartApiKey != next.FanartApiKey {
		t.Fatal("成功提交未发布完整同页配置")
	}
	if err := conn.Exec(`ALTER TABLE scrape_settings ADD CONSTRAINT reject_tmdb_key CHECK (tmdb_api_key <> 'reject')`).Error; err != nil {
		t.Fatal(err)
	}
	rejected := next
	rejected.TmdbApiKey = "reject"
	rejected.FanartApiKey = "should-not-save"
	if err := SaveTmdbSettings(ctx, rejected); err == nil {
		t.Fatal("数据库约束失败应返回错误")
	}
	var saved models.ScrapeSettings
	if err := db.Db.First(&saved).Error; err != nil {
		t.Fatal(err)
	}
	current := GetScrapeSettingsSnapshot()
	if saved.TmdbApiKey != next.TmdbApiKey || saved.FanartApiKey != next.FanartApiKey || current.TmdbApiKey != next.TmdbApiKey || current.FanartApiKey != next.FanartApiKey {
		t.Fatal("失败更新改变了提交值或运行时")
	}
	if err := conn.Delete(&models.ScrapeSettings{}, next.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := SaveAISettings(ctx, models.ScrapeSettings{AiApiKey: "unmatched"}); err == nil {
		t.Fatal("不存在记录不应报告保存成功")
	}
	if GetScrapeSettingsSnapshot() != current {
		t.Fatal("无匹配更新不应改变有效快照")
	}
}
