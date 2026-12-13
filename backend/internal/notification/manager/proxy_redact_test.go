package notificationmanager

import (
	"strings"
	"testing"

	"qmediasync/internal/helpers"
	"qmediasync/internal/notification"
)

// useTestLogLevel 临时把日志级别调到 Debug，结束后还原。Send 的代理日志是 Debug 级。
func useTestLogLevel(t *testing.T) {
	t.Helper()
	oldLevel := helpers.ConfiguredLogLevel()
	helpers.SetGlobalLogLevel(helpers.LogLevelDebug)
	t.Cleanup(func() {
		helpers.SetGlobalLogLevel(oldLevel)
	})
}

// TestCreateChannelHandlerRedactsProxyLog 渠道重载会在每次保存代理时执行，日志不得泄露代理凭据。
func TestCreateChannelHandlerRedactsProxyLog(t *testing.T) {
	manager, testDb, buf := setupNotificationManagerTest(t)
	if err := testDb.AutoMigrate(&notification.TelegramChannelConfig{}); err != nil {
		t.Fatalf("迁移 Telegram 配置表失败: %v", err)
	}
	var captured string
	manager.factory.Telegram = func(_ *notification.TelegramChannelConfig, proxy string) (ChannelHandler, error) {
		captured = proxy
		return &testBackgroundHandler{}, nil
	}
	t.Cleanup(func() {
		if captured != "socks5://user:secret@10.0.0.5:1080" {
			t.Error("代理被脱敏后用于传输")
		}
	})
	manager.getProxyURL = func() string { return "socks5://user:secret@10.0.0.5:1080" }

	channel := notification.NotificationChannel{ChannelType: "telegram", ChannelName: "Telegram", IsEnabled: true}
	if err := testDb.Create(&channel).Error; err != nil {
		t.Fatalf("创建通知渠道失败: %v", err)
	}
	if err := testDb.Create(&notification.TelegramChannelConfig{
		ChannelID: channel.ID,
		BotToken:  "bot-token",
		ChatID:    "chat-id",
	}).Error; err != nil {
		t.Fatalf("创建 Telegram 配置失败: %v", err)
	}

	if err := manager.LoadChannels(); err != nil {
		t.Fatalf("加载通知渠道失败: %v", err)
	}

	logged := buf.String()
	if !strings.Contains(logged, "为 Telegram 渠道使用代理") {
		t.Fatalf("未写入代理日志，实际：%s", logged)
	}
	if strings.Contains(logged, "secret") {
		t.Fatalf("渠道重载日志泄露了密码：%s", logged)
	}
	if strings.Contains(logged, "user:") || strings.Contains(logged, "//user@") {
		t.Fatalf("渠道重载日志泄露了用户名：%s", logged)
	}
	if !strings.Contains(logged, "socks5://******@10.0.0.5:1080") {
		t.Fatalf("渠道重载日志应包含脱敏后的代理地址，实际：%s", logged)
	}
}
