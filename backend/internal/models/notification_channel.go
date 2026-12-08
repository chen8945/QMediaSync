package models

import (
	"context"
	"sync/atomic"

	"qmediasync/internal/notification"
)

// NotificationChannel 通知渠道基础配置 - 别名供 models 包使用
type NotificationChannel = notification.NotificationChannel

// TelegramChannelConfig Telegram 渠道配置 - 别名供 models 包使用
type TelegramChannelConfig = notification.TelegramChannelConfig

// MeoWChannelConfig MeoW 渠道配置 - 别名供 models 包使用
type MeoWChannelConfig = notification.MeoWChannelConfig

// BarkChannelConfig Bark 渠道配置 - 别名供 models 包使用
type BarkChannelConfig = notification.BarkChannelConfig

// ServerChanChannelConfig Server酱渠道配置 - 别名供 models 包使用
type ServerChanChannelConfig = notification.ServerChanChannelConfig

// NotificationRule 通知规则 - 别名供 models 包使用
type NotificationRule = notification.NotificationRule

// NotificationType 通知类型枚举 - 从 internal/notification 导入
type NotificationType = notification.NotificationType

const (
	SyncFinished   NotificationType = notification.SyncFinished
	SyncError      NotificationType = notification.SyncError
	ScrapeFinished NotificationType = notification.ScrapeFinished
	ScrapeError    NotificationType = notification.ScrapeError
	SystemAlert    NotificationType = notification.SystemAlert
	MediaAdded     NotificationType = notification.MediaAdded
	MediaRemoved   NotificationType = notification.MediaRemoved
	PlaybackStart  NotificationType = notification.PlaybackStart
	PlaybackPause  NotificationType = notification.PlaybackPause
	PlaybackStop   NotificationType = notification.PlaybackStop
)

// NotificationPriority 通知优先级 - 从 internal/notification 导入
type NotificationPriority = notification.NotificationPriority

const (
	HighPriority   NotificationPriority = notification.HighPriority
	NormalPriority NotificationPriority = notification.NormalPriority
	LowPriority    NotificationPriority = notification.LowPriority
)

// Notification 统一通知对象 - 从 internal/notification 导入
type Notification = notification.Notification

// CustomWebhookChannelConfig 自定义 Webhook 渠道配置 - 别名供 models 包使用
type CustomWebhookChannelConfig = notification.CustomWebhookChannelConfig

// NotificationHooks 由组合层（app/bootstrap）注入通知派发能力，保持 models 对 notification/manager 零依赖。
type NotificationHooks struct {
	Enqueue func(notif *Notification)
	Send    func(ctx context.Context, notif *Notification) error
}

var registeredNotificationHooks atomic.Pointer[NotificationHooks]

// RegisterNotificationHooks 注册通知异步入队与同步发送钩子；未注册时静默忽略，确保零 nil panic。
func RegisterNotificationHooks(hooks NotificationHooks) {
	copyHooks := hooks
	registeredNotificationHooks.Store(&copyHooks)
}

func enqueueNotification(notif *Notification) {
	if notif == nil {
		return
	}
	if hooks := registeredNotificationHooks.Load(); hooks != nil && hooks.Enqueue != nil {
		hooks.Enqueue(notif)
	}
}

func sendNotification(ctx context.Context, notif *Notification) error {
	if notif == nil {
		return nil
	}
	if hooks := registeredNotificationHooks.Load(); hooks != nil && hooks.Send != nil {
		return hooks.Send(ctx, notif)
	}
	return nil
}
