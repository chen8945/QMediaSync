package notificationmanager

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/notification"

	"gorm.io/gorm"
)

const (
	notificationQueueCapacity = 256
	notificationWorkerCount   = 4
	notificationDrainTimeout  = 5 * time.Second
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

	queue          chan *notification.Notification
	queueClosed    bool
	workersStarted bool
	workerCtx      context.Context
	workerCancel   context.CancelFunc
	workerWG       sync.WaitGroup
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

func (m *EnhancedNotificationManager) ensureWorkersLocked() {
	if m.workersStarted {
		return
	}
	m.queue = make(chan *notification.Notification, notificationQueueCapacity)
	m.workerCtx, m.workerCancel = context.WithCancel(context.Background())
	m.workersStarted = true
	for range notificationWorkerCount {
		m.workerWG.Go(func() {
			for {
				if m.workerCtx.Err() != nil {
					return
				}
				select {
				case <-m.workerCtx.Done():
					return
				case n, ok := <-m.queue:
					if !ok || m.workerCtx.Err() != nil {
						return
					}
					_ = m.SendNotification(m.workerCtx, n)
				}
			}
		})
	}
}

// EnqueueNotification 将通知放入有界异步队列；队列满或管理器已停止时不阻塞并丢弃。
func (m *EnhancedNotificationManager) EnqueueNotification(n *notification.Notification) bool {
	if n == nil {
		return false
	}
	m.mu.Lock()
	if m.stopped || m.queueClosed {
		m.mu.Unlock()
		return false
	}
	m.ensureWorkersLocked()
	select {
	case m.queue <- n:
		m.mu.Unlock()
		return true
	default:
		m.mu.Unlock()
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("通知队列已满（容量=%d），丢弃通知：type=%s title=%q", notificationQueueCapacity, n.Type, n.Title)
		}
		return false
	}
}

// SendNotification 捕获本次目标并并发向各匹配渠道发送；发送不占登记锁，已开始的发送保留原配置。
func (m *EnhancedNotificationManager) SendNotification(ctx context.Context, n *notification.Notification) error {
	if n == nil {
		return nil
	}
	m.mu.RLock()
	targets := make([]*channelInfo, 0, len(m.rules[string(n.Type)]))
	for _, id := range m.rules[string(n.Type)] {
		if info := m.handlers[id]; info != nil {
			targets = append(targets, info)
		}
	}
	m.mu.RUnlock()
	if len(targets) == 0 {
		return nil
	}
	if len(targets) == 1 {
		return m.sendToTarget(ctx, targets[0], n)
	}

	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, info := range targets {
		wg.Go(func() {
			errs[i] = m.sendToTarget(ctx, info, n)
		})
	}
	wg.Wait()
	if joined := errors.Join(errs...); joined != nil {
		return fmt.Errorf("部分渠道发送失败：%w", joined)
	}
	return nil
}

func (m *EnhancedNotificationManager) sendToTarget(ctx context.Context, info *channelInfo, n *notification.Notification) error {
	startedAt := time.Now()
	sendCtx, cancel := context.WithTimeout(ctx, notificationHTTPTimeout)
	defer cancel()
	if err := info.handler.Send(sendCtx, n); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("渠道 [%s] 发送失败：%s", info.config.ChannelType, sanitizeNotificationRequestError(err, handlerLogSecrets(info.handler)...))
		}
		return err
	}
	elapsed := time.Since(startedAt)
	if helpers.AppLogger != nil {
		if elapsed > 3*time.Second {
			helpers.AppLogger.Warnf("渠道 [%s] 发送耗时较长：%s", info.config.ChannelType, helpers.FormatDuration(elapsed))
		} else {
			helpers.AppLogger.Debugf("渠道 [%s] 发送成功，耗时 %s", info.config.ChannelType, helpers.FormatDuration(elapsed))
		}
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
