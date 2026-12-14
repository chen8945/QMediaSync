package notificationmanager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/notification"
)

func setupNotificationManagerTest(t *testing.T) (*EnhancedNotificationManager, *gorm.DB, *bytes.Buffer) {
	t.Helper()
	originalLogger := helpers.AppLogger
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDb.DB()
	if err != nil {
		t.Fatalf("获取测试数据库连接失败: %v", err)
	}
	t.Cleanup(func() {
		helpers.AppLogger = originalLogger
		_ = sqlDB.Close()
	})
	if err := testDb.AutoMigrate(&notification.NotificationChannel{}, &notification.NotificationRule{}, &notification.CustomWebhookChannelConfig{}); err != nil {
		t.Fatalf("迁移通知测试表失败: %v", err)
	}
	var buf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&buf, "", 0)}
	manager := NewEnhancedNotificationManager(testDb, func() string { return "" }, ChannelFactory{Telegram: func(*notification.TelegramChannelConfig, string) (ChannelHandler, error) {
		return &testBackgroundHandler{}, nil
	}})
	return manager, testDb, &buf
}

type testBackgroundHandler struct {
	channelType string
	stopCount   int
	sendCount   atomic.Int32
}

func (h *testBackgroundHandler) Send(context.Context, *notification.Notification) error {
	h.sendCount.Add(1)
	return nil
}

func (h *testBackgroundHandler) GetChannelType() string {
	if h.channelType == "" {
		return "test"
	}
	return h.channelType
}

func (h *testBackgroundHandler) IsHealthy() bool {
	return true
}

func (h *testBackgroundHandler) Start(context.Context)      {}
func (h *testBackgroundHandler) Wait(context.Context) error { return nil }
func (h *testBackgroundHandler) Finished() bool             { return true }

func (h *testBackgroundHandler) Stop() {
	h.stopCount++
}

type drainingBackground struct {
	testBackgroundHandler
	waiting  chan struct{}
	done     chan struct{}
	observed sync.Once
}

func (h *drainingBackground) Wait(ctx context.Context) error {
	h.observed.Do(func() { close(h.waiting) })
	select {
	case <-h.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (h *drainingBackground) Finished() bool {
	select {
	case <-h.done:
		return true
	default:
		return false
	}
}

func TestNotificationShutdownWaitsForRetiredBackground(t *testing.T) {
	manager, _, _ := setupNotificationManagerTest(t)
	handler := &drainingBackground{waiting: make(chan struct{}), done: make(chan struct{})}
	owner, cancel := context.WithCancel(context.Background())
	manager.handlers[1] = &channelInfo{handler: handler, config: &notification.NotificationChannel{ID: 1}, ctx: owner, cancel: cancel}
	manager.backgrounds[handler] = struct{}{}
	manager.StartAll()
	manager.RemoveChannel(1)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	returned := make(chan error, 1)
	go func() { returned <- manager.StopAllContext(ctx) }()
	<-handler.waiting
	stop()
	if err := <-returned; !errors.Is(err, context.Canceled) {
		t.Fatalf("仍有旧后台时假报退出：%v", err)
	}
	close(handler.done)
	if err := manager.StopAllContext(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestControlStopKeepsNotificationRoutesUntilFinalShutdown(t *testing.T) {
	manager, _, _ := setupNotificationManagerTest(t)
	stopped := false
	manager.factory.StopControl = func(context.Context) error { stopped = true; return nil }
	handler := &testBackgroundHandler{}
	manager.handlers[1] = &channelInfo{handler: handler, config: &notification.NotificationChannel{ID: 1}}
	manager.rules[string(notification.SystemAlert)] = []uint{1}
	if err := manager.StopControlContext(t.Context()); err != nil || !stopped {
		t.Fatal(err)
	}
	if err := manager.SendNotification(t.Context(), &notification.Notification{Type: notification.SystemAlert}); err != nil {
		t.Fatal(err)
	}
	if handler.sendCount.Load() != 1 {
		t.Fatal("控制停收提前删除了任务收尾通知路由")
	}
	if err := manager.StopAllContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := manager.SendNotification(t.Context(), &notification.Notification{Type: notification.SystemAlert}); err != nil {
		t.Fatal(err)
	}
	if handler.sendCount.Load() != 1 {
		t.Fatal("最终停止后仍路由新通知")
	}
}

func TestSendNotificationWithoutChannelsIsQuiet(t *testing.T) {
	manager, _, buf := setupNotificationManagerTest(t)
	if err := manager.LoadChannels(); err != nil {
		t.Fatalf("加载渠道失败: %v", err)
	}
	notif := &notification.Notification{
		Type:      notification.SyncFinished,
		Title:     "同步完成",
		Timestamp: time.Now(),
	}
	if err := manager.SendNotification(context.Background(), notif); err != nil {
		t.Fatalf("未配置通知时应静默返回，实际错误: %v", err)
	}
	if strings.Contains(buf.String(), "未找到事件类型") {
		t.Fatalf("未配置通知时不应写未找到规则日志，实际日志：%s", buf.String())
	}
}

func TestLoadChannelsRoutesEnabledRulesForDuplicateChannelTypes(t *testing.T) {
	manager, testDb, _ := setupNotificationManagerTest(t)
	channels := []notification.NotificationChannel{
		{ChannelType: "webhook", ChannelName: "Webhook A", IsEnabled: true},
		{ChannelType: "webhook", ChannelName: "Webhook B", IsEnabled: true},
		{ChannelType: "webhook", ChannelName: "Webhook C", IsEnabled: false},
	}
	if err := testDb.Create(&channels).Error; err != nil {
		t.Fatalf("创建通知渠道失败: %v", err)
	}
	if err := testDb.Model(&notification.NotificationChannel{}).Where("id = ?", channels[2].ID).Update("is_enabled", false).Error; err != nil {
		t.Fatalf("禁用通知渠道失败: %v", err)
	}
	for _, channel := range channels {
		if err := testDb.Create(&notification.CustomWebhookChannelConfig{
			ChannelID: channel.ID,
			Endpoint:  "https://example.invalid/webhook",
			Method:    "POST",
			Template:  `{"title":"{{title}}"}`,
			Format:    "json",
		}).Error; err != nil {
			t.Fatalf("创建 webhook 配置失败: %v", err)
		}
		if err := testDb.Create(&notification.NotificationRule{
			ChannelID: channel.ID,
			EventType: string(notification.SyncFinished),
			IsEnabled: true,
		}).Error; err != nil {
			t.Fatalf("创建通知规则失败: %v", err)
		}
	}

	if err := manager.LoadChannels(); err != nil {
		t.Fatalf("加载通知渠道失败: %v", err)
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	if got := len(manager.rules[string(notification.SyncFinished)]); got != 2 {
		t.Fatalf("sync_finish 启用渠道数量 = %d，期望 2", got)
	}
}

func TestReloadRulesPreservesBackgroundHandlers(t *testing.T) {
	manager, testDb, _ := setupNotificationManagerTest(t)
	channel := notification.NotificationChannel{ChannelType: "telegram", ChannelName: "Telegram", IsEnabled: true}
	if err := testDb.Create(&channel).Error; err != nil {
		t.Fatalf("创建通知渠道失败: %v", err)
	}
	handler := &testBackgroundHandler{channelType: "telegram"}
	manager.handlers[channel.ID] = &channelInfo{handler: handler, config: &channel}
	rule := notification.NotificationRule{
		ChannelID: channel.ID,
		EventType: string(notification.SyncFinished),
		IsEnabled: true,
	}
	if err := testDb.Create(&rule).Error; err != nil {
		t.Fatalf("创建通知规则失败: %v", err)
	}

	manager.ReloadRules()

	manager.mu.RLock()
	gotHandler := manager.handlers[channel.ID].handler
	gotRuleIDs := append([]uint(nil), manager.rules[string(notification.SyncFinished)]...)
	manager.mu.RUnlock()
	if gotHandler != handler {
		t.Fatal("刷新通知规则不应替换已有后台 handler")
	}
	if handler.stopCount != 0 {
		t.Fatalf("刷新通知规则不应停止后台 handler，实际停止次数: %d", handler.stopCount)
	}
	if len(gotRuleIDs) != 1 || gotRuleIDs[0] != channel.ID {
		t.Fatalf("sync_finish 规则路由 = %v，期望仅包含渠道 %d", gotRuleIDs, channel.ID)
	}
}

func TestRemoveChannelStopsBackgroundHandlerAndDropsRules(t *testing.T) {
	manager, testDb, _ := setupNotificationManagerTest(t)
	channel := notification.NotificationChannel{ChannelType: "telegram", ChannelName: "Telegram", IsEnabled: true}
	if err := testDb.Create(&channel).Error; err != nil {
		t.Fatalf("创建通知渠道失败: %v", err)
	}
	handler := &testBackgroundHandler{channelType: "telegram"}
	manager.handlers[channel.ID] = &channelInfo{handler: handler, config: &channel}
	if err := testDb.Create(&notification.NotificationRule{
		ChannelID: channel.ID,
		EventType: string(notification.SyncFinished),
		IsEnabled: true,
	}).Error; err != nil {
		t.Fatalf("创建通知规则失败: %v", err)
	}
	manager.ReloadRules()

	manager.RemoveChannel(channel.ID)

	manager.mu.RLock()
	_, handlerExists := manager.handlers[channel.ID]
	gotRuleIDs := append([]uint(nil), manager.rules[string(notification.SyncFinished)]...)
	manager.mu.RUnlock()
	if handlerExists {
		t.Fatal("卸载通知渠道后不应保留 handler")
	}
	if handler.stopCount != 1 {
		t.Fatalf("卸载通知渠道应停止一次后台 handler，实际停止次数: %d", handler.stopCount)
	}
	if len(gotRuleIDs) != 0 {
		t.Fatalf("卸载通知渠道后不应保留规则路由，实际: %v", gotRuleIDs)
	}
}

type blockedNotificationHandler struct {
	started chan struct{}
	release chan struct{}
}

func (h *blockedNotificationHandler) Send(context.Context, *notification.Notification) error {
	close(h.started)
	<-h.release
	return nil
}
func (*blockedNotificationHandler) GetChannelType() string { return "test" }
func (*blockedNotificationHandler) IsHealthy() bool        { return true }

func TestNotificationReloadDoesNotWaitForOldSend(t *testing.T) {
	manager, conn, _ := setupNotificationManagerTest(t)
	received := make(chan struct{}, 1)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { received <- struct{}{} }))
	defer remote.Close()
	channel := notification.NotificationChannel{ChannelType: "webhook", ChannelName: "new", IsEnabled: true}
	if err := conn.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&notification.CustomWebhookChannelConfig{ChannelID: channel.ID, Endpoint: remote.URL, Method: "POST", Format: "text", Template: "{{title}}"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&notification.NotificationRule{ChannelID: channel.ID, EventType: string(notification.SystemAlert), IsEnabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	old := &blockedNotificationHandler{started: make(chan struct{}), release: make(chan struct{})}
	manager.handlers[channel.ID] = &channelInfo{handler: old, config: &channel}
	if err := manager.ReloadRules(); err != nil {
		t.Fatal(err)
	}
	message := &notification.Notification{Type: notification.SystemAlert, Title: "test"}
	done := make(chan error, 1)
	go func() { done <- manager.SendNotification(context.Background(), message) }()
	<-old.started
	reloaded := make(chan error, 1)
	go func() { reloaded <- manager.ReloadChannel(channel.ID) }()
	select {
	case err := <-reloaded:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		close(old.release)
		t.Fatal("slow send blocked reload")
	}
	if err := manager.SendNotification(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	select {
	case <-received:
	case <-time.After(time.Second):
		t.Fatal("next send did not use new config")
	}
	close(old.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestNotificationPrepareFailureKeepsEffectiveChannel(t *testing.T) {
	manager, conn, _ := setupNotificationManagerTest(t)
	channel := notification.NotificationChannel{ChannelType: "webhook", IsEnabled: true}
	if err := conn.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	old := &testBackgroundHandler{}
	manager.handlers[channel.ID] = &channelInfo{handler: old, config: &channel}
	if err := manager.ReloadChannel(channel.ID); err == nil {
		t.Fatal("missing config must fail")
	}
	if got := manager.GetChannels(); len(got) != 1 {
		t.Fatalf("effective channels=%v", got)
	}
	if old.stopCount != 0 {
		t.Fatal("prepare failure retired effective handler")
	}
	if err := conn.Create(&notification.CustomWebhookChannelConfig{ChannelID: channel.ID, Endpoint: "https://example.invalid", Method: "POST", Format: "text", Template: "{{title}}"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := manager.ReloadChannel(channel.ID); err != nil {
		t.Fatal(err)
	}
	if old.stopCount != 1 {
		t.Fatal("successful retry did not retire old handler")
	}
}

func TestNotificationLateCandidateCannotReviveDisabledChannel(t *testing.T) {
	manager, _, _ := setupNotificationManagerTest(t)
	conn, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "notifications.sqlite")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec("PRAGMA journal_mode=WAL").Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.AutoMigrate(&notification.NotificationChannel{}, &notification.NotificationRule{}, &notification.TelegramChannelConfig{}); err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	manager.db = conn
	channel := notification.NotificationChannel{ChannelType: "telegram", ChannelName: "before", IsEnabled: true}
	if err := conn.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&notification.TelegramChannelConfig{ChannelID: channel.ID, BotToken: "token", ChatID: "123"}).Error; err != nil {
		t.Fatal(err)
	}
	prepared, release := make(chan struct{}), make(chan struct{})
	manager.getProxyURL = func() string { close(prepared); <-release; return "" }
	done := make(chan error, 1)
	go func() { done <- manager.ReloadChannel(channel.ID) }()
	<-prepared
	if err := conn.Model(&notification.NotificationChannel{}).Where("id = ?", channel.ID).Update("is_enabled", false).Error; err != nil {
		close(release)
		t.Fatal(err)
	}
	if err := manager.ReloadChannel(channel.ID); err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("superseded candidate reported application success")
		}
	case <-time.After(time.Second):
		t.Fatal("old candidate did not complete")
	}
	if got := manager.GetChannels(); len(got) != 0 {
		t.Fatalf("old candidate revived disabled channel: %v", got)
	}
	manager.StartAll()
	if err := manager.StopAllContext(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationSupersededRulesWarnAndPreserveRoutingUntilRetry(t *testing.T) {
	manager, conn, _ := setupNotificationManagerTest(t)
	channel := notification.NotificationChannel{ChannelType: "telegram", IsEnabled: true}
	if err := conn.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	handler := &testBackgroundHandler{}
	manager.handlers[channel.ID] = &channelInfo{handler: handler, config: &channel}
	rule := notification.NotificationRule{ChannelID: channel.ID, EventType: string(notification.SystemAlert), IsEnabled: true}
	if err := conn.Create(&rule).Error; err != nil {
		t.Fatal(err)
	}
	if err := manager.ReloadRules(); err != nil {
		t.Fatal(err)
	}
	if err := conn.Model(&rule).Update("is_enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	prepared, release := make(chan struct{}), make(chan struct{})
	var prepareCalls atomic.Int32
	var failReload atomic.Bool
	if err := conn.Callback().Query().After("gorm:query").Register("test:hold_rules", func(tx *gorm.DB) {
		if tx.Statement.Table == "notification_rules" && prepareCalls.Add(1) == 1 {
			close(prepared)
			<-release
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Callback().Query().Before("gorm:query").Register("test:fail_rules", func(tx *gorm.DB) {
		if failReload.Load() && tx.Statement.Table == "notification_rules" {
			tx.AddError(errors.New("newer rules unavailable"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- manager.ReloadRules() }()
	<-prepared
	failReload.Store(true)
	if err := manager.ReloadRules(); err == nil {
		close(release)
		t.Fatal("newer rules failure was hidden")
	}
	close(release)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("superseded rule application reported success")
		}
	case <-time.After(time.Second):
		t.Fatal("superseded rule application did not finish")
	}
	message := &notification.Notification{Type: notification.SystemAlert}
	if err := manager.SendNotification(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if handler.sendCount.Load() != 1 {
		t.Fatal("failed rule preparations did not preserve effective routing")
	}
	failReload.Store(false)
	if err := manager.ReloadRules(); err != nil {
		t.Fatal(err)
	}
	if err := manager.SendNotification(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if handler.sendCount.Load() != 1 || handler.stopCount != 0 {
		t.Fatal("rule retry must disable routing while preserving the background handler")
	}
}

func TestNotificationRulePreparationFailureKeepsWholeChannelUntilRetry(t *testing.T) {
	manager, conn, _ := setupNotificationManagerTest(t)
	var oldSends, newSends atomic.Int32
	server := func(counter *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { counter.Add(1) }))
	}
	oldRemote, newRemote := server(&oldSends), server(&newSends)
	defer oldRemote.Close()
	defer newRemote.Close()
	channel := notification.NotificationChannel{ChannelType: "webhook", IsEnabled: true}
	if err := conn.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	config := notification.CustomWebhookChannelConfig{ChannelID: channel.ID, Endpoint: oldRemote.URL, Method: "POST", Format: "text", Template: "{{title}}"}
	if err := conn.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	rule := notification.NotificationRule{ChannelID: channel.ID, EventType: string(notification.SystemAlert), IsEnabled: true}
	if err := conn.Create(&rule).Error; err != nil {
		t.Fatal(err)
	}
	if err := manager.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	if err := conn.Model(&config).Update("endpoint", newRemote.URL).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Model(&rule).Update("is_enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	var failRules atomic.Bool
	failRules.Store(true)
	if err := conn.Callback().Query().Before("gorm:query").Register("test:fail_channel_rules", func(tx *gorm.DB) {
		if failRules.Load() && tx.Statement.Table == "notification_rules" {
			tx.AddError(errors.New("rules unavailable"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.ReloadChannel(channel.ID); err == nil {
		t.Fatal("rule preparation failure was hidden")
	}
	message := &notification.Notification{Type: notification.SystemAlert, Title: "test"}
	if err := manager.SendNotification(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if oldSends.Load() != 1 || newSends.Load() != 0 {
		t.Fatal("failed rules preparation mixed the new handler with old routing")
	}
	failRules.Store(false)
	if err := manager.ReloadChannel(channel.ID); err != nil {
		t.Fatal(err)
	}
	if err := manager.SendNotification(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if oldSends.Load() != 1 || newSends.Load() != 0 {
		t.Fatal("retry did not apply the saved disabled rule")
	}
	if err := conn.Model(&rule).Update("is_enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	if err := manager.ReloadRules(); err != nil {
		t.Fatal(err)
	}
	if err := manager.SendNotification(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if newSends.Load() != 1 {
		t.Fatal("successful retry did not retain the newly applied handler")
	}
}

func TestNotificationLateRulesCannotOverwritePublishedChannelRouting(t *testing.T) {
	manager, conn, _ := setupNotificationManagerTest(t)
	channel := notification.NotificationChannel{ChannelType: "webhook", IsEnabled: true}
	if err := conn.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&notification.CustomWebhookChannelConfig{ChannelID: channel.ID, Endpoint: "https://example.invalid", Method: "POST", Format: "text", Template: "{{title}}"}).Error; err != nil {
		t.Fatal(err)
	}
	rule := notification.NotificationRule{ChannelID: channel.ID, EventType: string(notification.SystemAlert), IsEnabled: true}
	if err := conn.Create(&rule).Error; err != nil {
		t.Fatal(err)
	}
	if err := manager.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	if err := conn.Model(&rule).Update("is_enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	prepared, release := make(chan struct{}), make(chan struct{})
	var queries atomic.Int32
	if err := conn.Callback().Query().After("gorm:query").Register("test:hold_old_rules", func(tx *gorm.DB) {
		if tx.Statement.Table == "notification_rules" && queries.Add(1) == 1 {
			close(prepared)
			<-release
		}
	}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- manager.ReloadRules() }()
	<-prepared
	if err := conn.Model(&rule).Update("is_enabled", true).Error; err != nil {
		close(release)
		t.Fatal(err)
	}
	if err := manager.ReloadChannel(channel.ID); err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("old rule snapshot reported success")
	}
	manager.mu.RLock()
	ids := append([]uint(nil), manager.rules[string(notification.SystemAlert)]...)
	manager.mu.RUnlock()
	if len(ids) != 1 || ids[0] != channel.ID {
		t.Fatal("old rules overwrote the newly published channel route")
	}
}

func TestNotificationLateChannelCannotOverwriteReloadedRules(t *testing.T) {
	manager, _, _ := setupNotificationManagerTest(t)
	conn, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "channel-rules.sqlite")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec("PRAGMA journal_mode=WAL").Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.AutoMigrate(&notification.NotificationChannel{}, &notification.NotificationRule{}, &notification.TelegramChannelConfig{}); err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	manager.db = conn
	channel := notification.NotificationChannel{ChannelType: "telegram", IsEnabled: true}
	if err := conn.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&notification.TelegramChannelConfig{ChannelID: channel.ID, BotToken: "token", ChatID: "123"}).Error; err != nil {
		t.Fatal(err)
	}
	rule := notification.NotificationRule{ChannelID: channel.ID, EventType: string(notification.SystemAlert), IsEnabled: true}
	if err := conn.Create(&rule).Error; err != nil {
		t.Fatal(err)
	}
	handler := &testBackgroundHandler{}
	manager.handlers[channel.ID] = &channelInfo{handler: handler, config: &channel}
	if err := manager.ReloadRules(); err != nil {
		t.Fatal(err)
	}
	prepared, release := make(chan struct{}), make(chan struct{})
	manager.getProxyURL = func() string { close(prepared); <-release; return "" }
	done := make(chan error, 1)
	go func() { done <- manager.ReloadChannel(channel.ID) }()
	<-prepared
	if err := conn.Model(&rule).Update("is_enabled", false).Error; err != nil {
		close(release)
		t.Fatal(err)
	}
	if err := manager.ReloadRules(); err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("old channel preparation reported success")
	}
	if err := manager.SendNotification(context.Background(), &notification.Notification{Type: notification.SystemAlert}); err != nil {
		t.Fatal(err)
	}
	if handler.sendCount.Load() != 0 || handler.stopCount != 0 {
		t.Fatal("old channel preparation overwrote newer rules or retired the effective handler")
	}
}

type blockingFanoutHandler struct {
	started chan struct{}
	release chan struct{}
	err     error
}

func (h *blockingFanoutHandler) Send(ctx context.Context, _ *notification.Notification) error {
	close(h.started)
	select {
	case <-h.release:
		return h.err
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (*blockingFanoutHandler) GetChannelType() string { return "test" }
func (*blockingFanoutHandler) IsHealthy() bool        { return true }

func TestSendNotificationFansOutConcurrentlyAndJoinsErrors(t *testing.T) {
	manager, _, _ := setupNotificationManagerTest(t)
	h1 := &blockingFanoutHandler{started: make(chan struct{}), release: make(chan struct{}), err: errors.New("err-one")}
	h2 := &blockingFanoutHandler{started: make(chan struct{}), release: make(chan struct{}), err: errors.New("err-two")}
	manager.handlers[1] = &channelInfo{handler: h1, config: &notification.NotificationChannel{ID: 1, ChannelType: "meow"}}
	manager.handlers[2] = &channelInfo{handler: h2, config: &notification.NotificationChannel{ID: 2, ChannelType: "bark"}}
	manager.rules[string(notification.SystemAlert)] = []uint{1, 2}

	done := make(chan error, 1)
	go func() {
		done <- manager.SendNotification(t.Context(), &notification.Notification{Type: notification.SystemAlert, Title: "fanout"})
	}()

	// 两个渠道应同时启动，而非串行阻塞。
	select {
	case <-h1.started:
	case <-time.After(time.Second):
		t.Fatal("渠道 1 未启动")
	}
	select {
	case <-h2.started:
	case <-time.After(time.Second):
		close(h1.release)
		t.Fatal("渠道 2 未与渠道 1 并发执行")
	}

	close(h1.release)
	close(h2.release)
	err := <-done
	if err == nil || !strings.Contains(err.Error(), "err-one") || !strings.Contains(err.Error(), "err-two") {
		t.Fatalf("并发发送错误未通过 errors.Join 聚合：%v", err)
	}
}

func TestEnqueueNotificationDropsWhenFullAndDrainsOnStopAllContext(t *testing.T) {
	manager, _, buf := setupNotificationManagerTest(t)
	gate := make(chan struct{})
	var delivered atomic.Int32
	gated := &testCallbackHandler{
		fn: func(ctx context.Context, _ *notification.Notification) error {
			select {
			case <-gate:
				delivered.Add(1)
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	manager.handlers[1] = &channelInfo{handler: gated, config: &notification.NotificationChannel{ID: 1, ChannelType: "gated"}}
	manager.rules[string(notification.SystemAlert)] = []uint{1}

	// 占住 4 个 worker 并填满 256 个队列槽位。
	accepted := 0
	for i := range notificationQueueCapacity + notificationWorkerCount + 10 {
		if manager.EnqueueNotification(&notification.Notification{Type: notification.SystemAlert, Title: fmt.Sprintf("msg-%d", i)}) {
			accepted++
		}
		if i == notificationWorkerCount-1 {
			// 等待 4 个 worker 取出前 4 条并阻塞在 gate，确保后续 256 条稳定填满缓冲通道。
			deadline := time.Now().Add(time.Second)
			for len(manager.queue) > 0 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
		}
	}
	if accepted != notificationQueueCapacity+notificationWorkerCount {
		t.Fatalf("被接纳的通知数量=%d，期望 %d", accepted, notificationQueueCapacity+notificationWorkerCount)
	}
	if !strings.Contains(buf.String(), "通知队列已满") {
		t.Fatalf("队列满丢弃时应输出 WARN 日志：%s", buf.String())
	}

	// 释放 gate 后调用 StopAllContext，必须在取消渠道前全部排空送达。
	stopDone := make(chan error, 1)
	go func() {
		stopDone <- manager.StopAllContext(t.Context())
	}()
	// 确认在 drain 期间入队已被拒绝。
	deadline := time.Now().Add(time.Second)
	for manager.EnqueueNotification(&notification.Notification{Type: notification.SystemAlert, Title: "late"}) {
		if time.Now().After(deadline) {
			t.Fatal("StopAllContext 未拒绝新入队")
		}
		time.Sleep(time.Millisecond)
	}
	close(gate)
	if err := <-stopDone; err != nil {
		t.Fatalf("StopAllContext 失败：%v", err)
	}
	if int(delivered.Load()) != accepted {
		t.Fatalf("StopAllContext 未排空所有已入队通知：delivered=%d accepted=%d", delivered.Load(), accepted)
	}
}

func TestReloadChannelPropagatesProxyToHTTPHandlers(t *testing.T) {
	manager, conn, _ := setupNotificationManagerTest(t)
	var proxied atomic.Int32
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer proxyServer.Close()

	manager.getProxyURL = func() string { return proxyServer.URL }

	channel := notification.NotificationChannel{ChannelType: "webhook", ChannelName: "proxied", IsEnabled: true}
	if err := conn.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&notification.CustomWebhookChannelConfig{
		ChannelID: channel.ID, Endpoint: "http://upstream.invalid/hook", Method: "POST", Format: "text", Template: "{{title}}",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&notification.NotificationRule{
		ChannelID: channel.ID, EventType: string(notification.SystemAlert), IsEnabled: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := manager.LoadChannels(); err != nil {
		t.Fatalf("LoadChannels 失败：%v", err)
	}
	if err := manager.SendNotification(t.Context(), &notification.Notification{Type: notification.SystemAlert, Title: "via-proxy"}); err != nil {
		t.Fatalf("经由重载代理发送失败：%v", err)
	}
	if proxied.Load() != 1 {
		t.Fatalf("代理请求数=%d，期望 1", proxied.Load())
	}

	// 代理配置非法时 ReloadChannel 必须失败而不回退直连。
	manager.getProxyURL = func() string { return "://bad-proxy" }
	if err := manager.ReloadChannel(channel.ID); err == nil {
		t.Fatal("非法代理配置下 ReloadChannel 应返回错误")
	}
}

type testCallbackHandler struct {
	fn func(context.Context, *notification.Notification) error
}

func (h *testCallbackHandler) Send(ctx context.Context, n *notification.Notification) error {
	return h.fn(ctx, n)
}
func (*testCallbackHandler) GetChannelType() string { return "callback" }
func (*testCallbackHandler) IsHealthy() bool        { return true }

type trackingBackgroundHandler struct {
	testBackgroundHandler
	waited atomic.Bool
}

func (h *trackingBackgroundHandler) Wait(context.Context) error {
	h.waited.Store(true)
	return nil
}

func TestStopAllContextReturnsBoundedWhenHandlerIgnoresContext(t *testing.T) {
	manager, _, _ := setupNotificationManagerTest(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(func() {
		unblock()
		manager.workerWG.Wait()
	})

	stuck := &testCallbackHandler{
		fn: func(_ context.Context, _ *notification.Notification) error {
			startOnce.Do(func() { close(started) })
			// 故意忽略 ctx.Done()，验证 StopAllContext 不会被 <-done 无限阻塞。
			<-release
			return nil
		},
	}
	bg := &trackingBackgroundHandler{}
	var factoryStopped atomic.Bool
	manager.factory.Stop = func(context.Context) error {
		factoryStopped.Store(true)
		return nil
	}
	manager.handlers[1] = &channelInfo{handler: stuck, config: &notification.NotificationChannel{ID: 1, ChannelType: "stuck"}}
	manager.backgrounds[bg] = struct{}{}
	manager.rules[string(notification.SystemAlert)] = []uint{1}

	if !manager.EnqueueNotification(&notification.Notification{Type: notification.SystemAlert, Title: "hang"}) {
		t.Fatal("测试通知入队失败")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("worker 未进入阻塞处理器")
	}

	stopCtx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- manager.StopAllContext(stopCtx)
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("期望返回 DeadlineExceeded，实际：%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("处理器忽略 ctx.Done() 时 StopAllContext 无限阻塞")
	}
	if !factoryStopped.Load() {
		t.Fatal("排空超时后未继续调用 factory.Stop")
	}
	if !bg.waited.Load() {
		t.Fatal("排空超时后未继续调用后台 handler.Wait")
	}
	manager.mu.RLock()
	stopped := manager.stopped
	manager.mu.RUnlock()
	if !stopped {
		t.Fatal("排空超时后未执行 StopAll")
	}
}

func TestStopAllContextCancelDropsRemainingQueuedItemsImmediately(t *testing.T) {
	manager, _, buf := setupNotificationManagerTest(t)
	gate := make(chan struct{})
	var sendCalls atomic.Int32
	gated := &testCallbackHandler{
		fn: func(ctx context.Context, _ *notification.Notification) error {
			sendCalls.Add(1)
			select {
			case <-gate:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	manager.handlers[1] = &channelInfo{handler: gated, config: &notification.NotificationChannel{ID: 1, ChannelType: "gated"}}
	manager.rules[string(notification.SystemAlert)] = []uint{1}

	for i := range notificationQueueCapacity + notificationWorkerCount {
		if !manager.EnqueueNotification(&notification.Notification{Type: notification.SystemAlert, Title: fmt.Sprintf("msg-%d", i)}) {
			t.Fatalf("第 %d 条通知意外入队失败", i)
		}
		if i == notificationWorkerCount-1 {
			deadline := time.Now().Add(time.Second)
			for sendCalls.Load() < notificationWorkerCount && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
		}
	}
	if sendCalls.Load() != notificationWorkerCount {
		t.Fatalf("应有 %d 个 worker 阻塞在发送中，实际 %d", notificationWorkerCount, sendCalls.Load())
	}

	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	err := manager.StopAllContext(cancelCtx)
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("取消停止返回意外错误：%v", err)
	}

	workersDone := make(chan struct{})
	go func() {
		manager.workerWG.Wait()
		close(workersDone)
	}()
	select {
	case <-workersDone:
	case <-time.After(time.Second):
		close(gate)
		t.Fatal("worker 取消后未及时退出")
	}

	if got := sendCalls.Load(); got != notificationWorkerCount {
		t.Fatalf("取消后仍处理了剩余排队通知：sendCalls=%d，期望 %d", got, notificationWorkerCount)
	}
	if failLogs := strings.Count(buf.String(), "发送失败"); failLogs > notificationWorkerCount {
		t.Fatalf("关闭期间产生多余错误日志风暴：failLogs=%d（上限 %d）", failLogs, notificationWorkerCount)
	}
}

type rawURLErrorHandler struct {
	err error
}

func (h rawURLErrorHandler) Send(context.Context, *notification.Notification) error { return h.err }
func (h rawURLErrorHandler) GetChannelType() string                                 { return "custom" }
func (h rawURLErrorHandler) IsHealthy() bool                                        { return true }

func TestNotificationManagerRedactsChannelSecretsInErrorLogs(t *testing.T) {
	manager, _, buf := setupNotificationManagerTest(t)

	closedServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedServer.URL
	closedServer.Close()

	manager.handlers[1] = &channelInfo{
		handler: NewServerChanChannelHandler(&notification.ServerChanChannelConfig{
			Endpoint: closedURL,
			SCKEY:    "SCT987654SECRETKEY",
		}),
		config: &notification.NotificationChannel{ID: 1, ChannelType: "serverchan"},
	}
	manager.handlers[2] = &channelInfo{
		handler: NewCustomWebhookChannelHandler(&notification.CustomWebhookChannelConfig{
			Endpoint:     closedURL + "/notify",
			Method:       "POST",
			Format:       "text",
			Template:     "{{title}}",
			AuthType:     "query",
			AuthQueryKey: "x_sig",
			AuthToken:    "WEBHOOK_SECRET_TOKEN_99",
		}),
		config: &notification.NotificationChannel{ID: 2, ChannelType: "webhook"},
	}
	manager.handlers[3] = &channelInfo{
		handler: rawURLErrorHandler{
			err: &url.Error{
				Op:  "Post",
				URL: "https://sc.ftqq.com/SCT_RAW_LEAK.send?x_sig=RAW_QUERY_SECRET",
				Err: errors.New("dial tcp 127.0.0.1:1: connection refused"),
			},
		},
		config: &notification.NotificationChannel{ID: 3, ChannelType: "custom"},
	}
	manager.rules[string(notification.SystemAlert)] = []uint{1, 2, 3}

	err := manager.SendNotification(t.Context(), &notification.Notification{
		Type:    notification.SystemAlert,
		Title:   "alert",
		Content: "body",
	})
	if err == nil {
		t.Fatal("expected SendNotification to return an error")
	}

	logged := buf.String()
	for _, secret := range []string{
		"SCT987654SECRETKEY",
		"WEBHOOK_SECRET_TOKEN_99",
		"x_sig",
		"SCT_RAW_LEAK",
		"RAW_QUERY_SECRET",
		closedURL,
	} {
		if strings.Contains(logged, secret) {
			t.Fatalf("error log leaked %q: %s", secret, logged)
		}
	}
	if !strings.Contains(logged, "发送失败") {
		t.Fatalf("expected failure log entry, got %q", logged)
	}
}
