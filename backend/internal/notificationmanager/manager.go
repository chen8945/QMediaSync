package notificationmanager

import (
	"context"
	"fmt"
	"sync"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/notification"

	"gorm.io/gorm"
)

// EnhancedNotificationManager 拥有稳定的通知登记与后台生命周期。
type EnhancedNotificationManager struct {
	handlers         map[uint]*channelInfo
	rules            map[string][]uint
	backgrounds      map[BackgroundHandler]struct{}
	mu               sync.RWMutex
	db               *gorm.DB
	getProxyURL      func() string
	factory          ChannelFactory
	revisions        map[uint]uint64
	rulesRevision    uint64
	started, stopped bool
}

// ChannelFactory 由应用装配 Telegram 实现，准备不做网络 I/O。
type ChannelFactory struct {
	// Telegram 根据渠道配置和代理准备 Telegram 通知渠道。
	Telegram func(*notification.TelegramChannelConfig, string) (ChannelHandler, error)
	// Remove 在渠道删除后清理与其关联的 Bot 状态。
	Remove func(uint)
	// Stop 停止并等待工厂拥有的后台服务退出。
	Stop func(context.Context) error
	// StopControl 撤销 Telegram 命令准入并等待在途控制操作结束。
	StopControl func(context.Context) error
}

type channelInfo struct {
	handler ChannelHandler
	config  *notification.NotificationChannel
	ctx     context.Context
	cancel  context.CancelFunc
}

var GlobalEnhancedNotificationManager *EnhancedNotificationManager

// NewEnhancedNotificationManager 创建模块内稳定的通知管理器。
func NewEnhancedNotificationManager(db *gorm.DB, getProxyURL func() string, factory ChannelFactory) *EnhancedNotificationManager {
	return &EnhancedNotificationManager{
		handlers: make(map[uint]*channelInfo), rules: make(map[string][]uint),

		revisions: make(map[uint]uint64), backgrounds: make(map[BackgroundHandler]struct{}), db: db, getProxyURL: getProxyURL, factory: factory,
	}
}

// SendNotification 捕获本次目标；发送不占登记锁，已开始的发送保留原配置。
func (m *EnhancedNotificationManager) SendNotification(ctx context.Context, n *notification.Notification) error {
	m.mu.RLock()
	targets := make([]*channelInfo, 0, len(m.rules[string(n.Type)]))
	for _, id := range m.rules[string(n.Type)] {
		if info := m.handlers[id]; info != nil {
			targets = append(targets, info)
		}
	}
	m.mu.RUnlock()
	var errs []error
	for _, info := range targets {
		sendCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := info.handler.Send(sendCtx, n)
		cancel()
		if err != nil {
			helpers.AppLogger.Errorf("渠道 [%s] 发送失败：%v", info.config.ChannelType, err)
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("部分渠道发送失败：%v", errs)
	}
	return nil
}

// GetChannels 返回已应用渠道的副本。
func (m *EnhancedNotificationManager) GetChannels() []notification.NotificationChannel {
	m.mu.RLock()
	defer m.mu.RUnlock()
	channels := make([]notification.NotificationChannel, 0, len(m.handlers))
	for _, info := range m.handlers {
		channels = append(channels, *info.config)
	}
	return channels
}

// StopControlContext 先关闭控制准入，保留队列收尾阶段的通知路由。
func (m *EnhancedNotificationManager) StopControlContext(ctx context.Context) error {
	if m.factory.StopControl != nil {
		return m.factory.StopControl(ctx)
	}
	return nil
}
