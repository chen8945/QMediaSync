package config

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/notification"
)

func setupNotificationPersistenceTest(t *testing.T) *gorm.DB {
	t.Helper()
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	useNotificationPersistenceDB(t, conn)
	return conn
}

func useNotificationPersistenceDB(t *testing.T, conn *gorm.DB) {
	t.Helper()
	old := db.Db
	db.Db = conn
	t.Cleanup(func() { db.Db = old })
	if err := conn.AutoMigrate(&notification.NotificationChannel{}, &notification.NotificationRule{}, &notification.CustomWebhookChannelConfig{}); err != nil {
		t.Fatal(err)
	}
}

func testNotificationPersistence(t *testing.T, conn *gorm.DB) {
	t.Helper()
	channel := notification.NotificationChannel{ChannelType: "webhook", ChannelName: "before", IsEnabled: true}
	cfg := notification.CustomWebhookChannelConfig{Endpoint: "https://example.invalid/old", Method: "POST", Format: "text", Template: "{{content}}"}
	failure := errors.New("rule write failed")
	if err := conn.Callback().Create().Before("gorm:create").Register("test:fail_rule", func(tx *gorm.DB) {
		if tx.Statement.Table == "notification_rules" {
			tx.AddError(failure)
		}
	}); err != nil {
		t.Fatal(err)
	}
	err := CreateNotificationChannel(context.Background(), &channel, func(tx *gorm.DB, id uint) error { cfg.ChannelID = id; return tx.Create(&cfg).Error })
	if !errors.Is(err, failure) {
		t.Fatalf("create failure = %v", err)
	}
	for _, model := range []any{&notification.NotificationChannel{}, &notification.CustomWebhookChannelConfig{}, &notification.NotificationRule{}} {
		var count int64
		if err := conn.Model(model).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("failed create left %T rows: %d", model, count)
		}
	}
	if err := conn.Callback().Create().Remove("test:fail_rule"); err != nil {
		t.Fatal(err)
	}
	channel.ID = 0
	cfg.ID = 0
	if err := CreateNotificationChannel(context.Background(), &channel, func(tx *gorm.DB, id uint) error { cfg.ChannelID = id; return tx.Create(&cfg).Error }); err != nil {
		t.Fatal(err)
	}
	if err := conn.Model(&notification.NotificationChannel{}).Where("id = ?", channel.ID).Update("is_enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := UpdateNotificationChannel(context.Background(), &channel, &cfg, map[string]any{"endpoint": "https://example.invalid/new"}, "after", ""); err != nil {
		t.Fatal(err)
	}
	if channel.IsEnabled {
		t.Fatal("config save overwrote concurrent disable")
	}
	if err := conn.First(&cfg, cfg.ID).Error; err != nil {
		t.Fatal(err)
	}
	if cfg.Endpoint != "https://example.invalid/new" {
		t.Fatal("config was not updated")
	}
	if err := conn.Callback().Update().Before("gorm:update").Register("test:fail_channel", func(tx *gorm.DB) {
		if tx.Statement.Table == "notification_channels" {
			tx.AddError(failure)
		}
	}); err != nil {
		t.Fatal(err)
	}
	err = UpdateNotificationChannel(context.Background(), &channel, &cfg, map[string]any{"endpoint": "https://example.invalid/rejected"}, "rejected", "")
	if !errors.Is(err, failure) {
		t.Fatalf("update failure = %v", err)
	}
	if err := conn.First(&cfg, cfg.ID).Error; err != nil {
		t.Fatal(err)
	}
	if cfg.Endpoint != "https://example.invalid/new" {
		t.Fatal("partial config write survived transaction failure")
	}
	if err := conn.Callback().Update().Remove("test:fail_channel"); err != nil {
		t.Fatal(err)
	}
	var rule notification.NotificationRule
	for _, missing := range []bool{false, true} {
		if missing {
			if err := conn.Delete(&rule).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := UpdateNotificationRule(t.Context(), notification.NotificationRule{ChannelID: channel.ID, EventType: string(notification.SystemAlert), IsEnabled: false}); err != nil {
			t.Fatal(err)
		}
		rule = notification.NotificationRule{}
		if err := conn.Where("channel_id = ? AND event_type = ?", channel.ID, notification.SystemAlert).First(&rule).Error; err != nil {
			t.Fatal(err)
		}
		if rule.IsEnabled || rule.CreatedAt == 0 || rule.UpdatedAt == 0 {
			t.Fatalf("规则未保留显式 false 或时间字段: %+v", rule)
		}
	}
	if err := DeleteNotificationChannel(context.Background(), channel.ID); err != nil {
		t.Fatal(err)
	}
	for _, model := range []any{&notification.NotificationChannel{}, &notification.CustomWebhookChannelConfig{}, &notification.NotificationRule{}} {
		var count int64
		if err := conn.Model(model).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("delete left %T rows: %d", model, count)
		}
	}
}

func TestNotificationPersistence(t *testing.T) {
	testNotificationPersistence(t, setupNotificationPersistenceTest(t))
}

func TestCreateNotificationChannelPreservesExplicitDisabled(t *testing.T) {
	conn := setupNotificationPersistenceTest(t)
	channel := notification.NotificationChannel{
		ChannelType: "webhook",
		ChannelName: "disabled-on-create",
		IsEnabled:   false,
	}
	cfg := notification.CustomWebhookChannelConfig{
		Endpoint: "https://example.invalid/disabled",
		Method:   "POST",
		Format:   "text",
		Template: "{{content}}",
	}
	if err := CreateNotificationChannel(context.Background(), &channel, func(tx *gorm.DB, id uint) error {
		cfg.ChannelID = id
		return tx.Create(&cfg).Error
	}); err != nil {
		t.Fatalf("CreateNotificationChannel failed: %v", err)
	}
	if channel.IsEnabled {
		t.Fatal("in-memory channel.IsEnabled was overwritten to true")
	}
	var reloaded notification.NotificationChannel
	if err := conn.First(&reloaded, channel.ID).Error; err != nil {
		t.Fatalf("reload channel failed: %v", err)
	}
	if reloaded.IsEnabled {
		t.Fatal("persisted channel.IsEnabled was overwritten to true by default:true")
	}
}

func TestNotificationConfigWritesDoNotLeakSecretsToGormLogger(t *testing.T) {
	var sqlLog bytes.Buffer
	activeLogger := logger.New(log.New(&sqlLog, "", 0), logger.Config{
		SlowThreshold:             time.Nanosecond,
		LogLevel:                  logger.Warn,
		IgnoreRecordNotFoundError: true,
		ParameterizedQueries:      false,
		Colorful:                  false,
	})
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: activeLogger})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	oldDB := db.Db
	db.Db = conn
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = oldDB
	})

	if err := conn.Session(&gorm.Session{Logger: logger.Discard}).AutoMigrate(
		&notification.NotificationChannel{},
		&notification.NotificationRule{},
		&notification.TelegramChannelConfig{},
		&notification.CustomWebhookChannelConfig{},
	); err != nil {
		t.Fatal(err)
	}

	const (
		tgBotTokenCreate  = "tg-bot-token-create-sentinel-111"
		tgBotTokenUpdate  = "tg-bot-token-update-sentinel-222"
		tgProxySecret     = "http://proxyuser:proxypass-sentinel-333@127.0.0.1:7890"
		whAuthTokenCreate = "wh-auth-token-create-sentinel-444"
		whAuthPassCreate  = "wh-auth-pass-create-sentinel-555"
		whHeaderSecret    = "wh-header-secret-sentinel-666"
		whAuthTokenUpdate = "wh-auth-token-update-sentinel-777"
		whAuthPassUpdate  = "wh-auth-pass-update-sentinel-888"
		whQuerySecret     = "token=wh-query-secret-sentinel-999"
	)

	sqlLog.Reset()

	// 1. Create + Update Telegram channel
	tgChannel := notification.NotificationChannel{ChannelType: "telegram", ChannelName: "tg-main", IsEnabled: true}
	tgCfg := notification.TelegramChannelConfig{BotToken: tgBotTokenCreate, ChatID: "123456", ProxyURL: tgProxySecret}
	if err := CreateNotificationChannel(t.Context(), &tgChannel, func(tx *gorm.DB, id uint) error {
		tgCfg.ChannelID = id
		return tx.Create(&tgCfg).Error
	}); err != nil {
		t.Fatalf("CreateNotificationChannel(telegram) failed: %v", err)
	}
	if err := UpdateNotificationChannel(t.Context(), &tgChannel, &tgCfg, map[string]any{
		"bot_token": tgBotTokenUpdate,
	}, "tg-updated", ""); err != nil {
		t.Fatalf("UpdateNotificationChannel(telegram) failed: %v", err)
	}

	// 2. Create + Update CustomWebhook channel (and error path on update)
	whChannel := notification.NotificationChannel{ChannelType: "webhook", ChannelName: "wh-main", IsEnabled: true}
	whCfg := notification.CustomWebhookChannelConfig{
		Endpoint:  "https://hook.example.invalid/notify",
		Method:    "POST",
		Format:    "json",
		Template:  `{"text":"{{content}}"}`,
		AuthType:  "bearer",
		AuthToken: whAuthTokenCreate,
		AuthPass:  whAuthPassCreate,
		Headers:   `{"X-Secret":"` + whHeaderSecret + `"}`,
	}
	if err := CreateNotificationChannel(t.Context(), &whChannel, func(tx *gorm.DB, id uint) error {
		whCfg.ChannelID = id
		return tx.Create(&whCfg).Error
	}); err != nil {
		t.Fatalf("CreateNotificationChannel(webhook) failed: %v", err)
	}
	if err := UpdateNotificationChannel(t.Context(), &whChannel, &whCfg, map[string]any{
		"auth_token":  whAuthTokenUpdate,
		"auth_pass":   whAuthPassUpdate,
		"query_param": whQuerySecret,
	}, "wh-updated", ""); err != nil {
		t.Fatalf("UpdateNotificationChannel(webhook) failed: %v", err)
	}

	// 3. Inject an error during update to confirm error logging also stays silent.
	injectedErr := errors.New("injected notification write failure")
	if err := conn.Callback().Update().Before("gorm:update").Register("test:notif_secret_err", func(tx *gorm.DB) {
		if tx.Statement.Table == "custom_webhook_channel_configs" {
			tx.AddError(injectedErr)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Callback().Update().Remove("test:notif_secret_err") })
	if err := UpdateNotificationChannel(t.Context(), &whChannel, &whCfg, map[string]any{
		"auth_token": whAuthTokenUpdate,
	}, "", ""); !errors.Is(err, injectedErr) {
		t.Fatalf("UpdateNotificationChannel(error path) err = %v, want injectedErr", err)
	}

	capturedSQL := sqlLog.String()
	for _, secret := range []string{
		tgBotTokenCreate, tgBotTokenUpdate, tgProxySecret,
		whAuthTokenCreate, whAuthPassCreate, whHeaderSecret,
		whAuthTokenUpdate, whAuthPassUpdate, whQuerySecret,
	} {
		if strings.Contains(capturedSQL, secret) {
			t.Fatalf("GORM SQL logger leaked notification secret %q:\n%s", secret, capturedSQL)
		}
	}
}
