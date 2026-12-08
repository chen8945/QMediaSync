package notificationmanager

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/notification"
	"qmediasync/internal/validation"

	"gorm.io/gorm"
)

// LoadChannels 重载现有实例；逐实体重新读库，旧的列表不能卸载后来创建的渠道。
func (m *EnhancedNotificationManager) LoadChannels() error {
	var channels []notification.NotificationChannel
	if err := m.db.Select("id").Find(&channels).Error; err != nil {
		return err
	}
	ids := make(map[uint]struct{}, len(channels))
	for _, channel := range channels {
		ids[channel.ID] = struct{}{}
	}
	m.mu.RLock()
	for id := range m.handlers {
		ids[id] = struct{}{}
	}
	m.mu.RUnlock()
	var errs []error
	for id := range ids {
		if err := m.ReloadChannel(id); err != nil {
			errs = append(errs, err)
		}
	}
	if err := m.ReloadRules(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// ReloadChannel 锁外准备一致候选，只有最新请求可以发布。
func (m *EnhancedNotificationManager) ReloadChannel(channelID uint) error {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return fmt.Errorf("通知管理器已停止")
	}
	m.revisions[channelID]++
	revision := m.revisions[channelID]
	m.mu.Unlock()
	var candidate *channelInfo
	var prepare func() (ChannelHandler, error)
	var channel notification.NotificationChannel
	var rules []notification.NotificationRule
	deleted := false
	err := m.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.First(&channel, channelID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				deleted = true
				return nil
			}
			return err
		}
		if !channel.IsEnabled {
			return nil
		}
		var err error
		prepare, err = m.prepareChannelHandler(tx, &channel)
		if err != nil {
			return err
		}
		if err := tx.Where("channel_id = ? AND is_enabled = ?", channelID, true).Find(&rules).Error; err != nil {
			return err
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		retireChannel(candidate)
		return err
	}
	if prepare != nil {
		handler, err := prepare()
		if err != nil {
			return err
		}
		ctx, cancel := context.WithCancel(context.Background())
		candidate = &channelInfo{handler: handler, config: &channel, ctx: ctx, cancel: cancel}
	}
	m.mu.Lock()
	if m.stopped || revision != m.revisions[channelID] {
		m.mu.Unlock()
		retireChannel(candidate)
		return fmt.Errorf("通知渠道应用已被后续重载或停止替代，请重新保存重试")
	}
	old := m.handlers[channelID]
	if old != nil && old.cancel != nil {
		old.cancel()
	}
	if candidate == nil {
		delete(m.handlers, channelID)
	} else {
		m.handlers[channelID] = candidate
		if bg, ok := candidate.handler.(BackgroundHandler); ok {
			m.backgrounds[bg] = struct{}{}
		}
	}
	m.rulesRevision++
	m.replaceChannelRules(channelID, rules)
	started := m.started
	m.mu.Unlock()
	retireChannel(old)
	if deleted && m.factory.Remove != nil {
		m.factory.Remove(channelID)
	}
	m.pruneBackgrounds()
	if started {
		startChannel(candidate)
	}
	return nil
}

// ReloadRules 失败保留旧路由，锁外读库，发布时过滤当前登记。
func (m *EnhancedNotificationManager) ReloadRules() error {
	m.mu.Lock()
	m.rulesRevision++
	revision := m.rulesRevision
	for id := range m.revisions {
		m.revisions[id]++
	}
	m.mu.Unlock()
	var rules []notification.NotificationRule
	if err := m.db.Model(&notification.NotificationRule{}).
		Joins("JOIN notification_channels ON notification_channels.id = notification_rules.channel_id").
		Where("notification_rules.is_enabled = ? AND notification_channels.is_enabled = ?", true, true).
		Find(&rules).Error; err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped || revision != m.rulesRevision {
		return fmt.Errorf("通知规则应用已被后续重载或停止替代，请重新保存重试")
	}
	routes := make(map[string][]uint)
	for _, rule := range rules {
		if _, ok := m.handlers[rule.ChannelID]; ok {
			routes[rule.EventType] = append(routes[rule.EventType], rule.ChannelID)
		}
	}
	m.rules = routes
	return nil
}

// RemoveChannel 同时失效准备中的候选和已有路由。
func (m *EnhancedNotificationManager) RemoveChannel(channelID uint) {
	m.mu.Lock()
	m.revisions[channelID]++
	old := m.handlers[channelID]
	if old != nil && old.cancel != nil {
		old.cancel()
	}
	delete(m.handlers, channelID)
	m.replaceChannelRules(channelID, nil)
	m.mu.Unlock()
	retireChannel(old)
	if m.factory.Remove != nil {
		m.factory.Remove(channelID)
	}
}

// replaceChannelRules 与渠道登记在同一状态锁下发布，不影响其他渠道。
func (m *EnhancedNotificationManager) replaceChannelRules(channelID uint, rules []notification.NotificationRule) {
	for event, ids := range m.rules {
		next := make([]uint, 0, len(ids))
		for _, id := range ids {
			if id != channelID {
				next = append(next, id)
			}
		}
		m.rules[event] = next
	}
	for _, rule := range rules {
		m.rules[rule.EventType] = append(m.rules[rule.EventType], channelID)
	}
}

func (m *EnhancedNotificationManager) pruneBackgrounds() {
	m.mu.RLock()
	items := make([]BackgroundHandler, 0, len(m.backgrounds))
	for h := range m.backgrounds {
		items = append(items, h)
	}
	m.mu.RUnlock()
	for _, h := range items {
		if h.Finished() {
			m.mu.Lock()
			delete(m.backgrounds, h)
			m.mu.Unlock()
		}
	}
}

// StartAll 启动已登记后台；重复调用不重复启动。
func (m *EnhancedNotificationManager) StartAll() {
	m.mu.Lock()
	if m.started || m.stopped {
		m.mu.Unlock()
		return
	}
	m.started = true
	infos := make([]*channelInfo, 0, len(m.handlers))
	for _, info := range m.handlers {
		infos = append(infos, info)
	}
	m.mu.Unlock()
	for _, info := range infos {
		startChannel(info)
	}
}

// StopAll 关闭后台准入，迟到候选不能再次发布。
func (m *EnhancedNotificationManager) StopAll() {
	m.mu.Lock()
	m.stopped = true
	shouldCloseQueue := m.workersStarted && !m.queueClosed
	m.queueClosed = true
	if shouldCloseQueue && m.queue != nil {
		close(m.queue)
	}
	workerCancel := m.workerCancel
	infos := make([]*channelInfo, 0, len(m.handlers))
	for _, info := range m.handlers {
		if info.cancel != nil {
			info.cancel()
		}
		infos = append(infos, info)
	}
	m.handlers = make(map[uint]*channelInfo)
	m.rules = make(map[string][]uint)
	m.mu.Unlock()
	if workerCancel != nil {
		workerCancel()
	}
	for _, info := range infos {
		retireChannel(info)
	}
}

func (m *EnhancedNotificationManager) drainQueuedNotifications(ctx context.Context) error {
	m.mu.Lock()
	if !m.workersStarted {
		m.queueClosed = true
		m.mu.Unlock()
		return nil
	}
	if !m.queueClosed {
		m.queueClosed = true
		if m.queue != nil {
			close(m.queue)
		}
	}
	workerCancel := m.workerCancel
	m.mu.Unlock()

	done := make(chan struct{})
	go func() {
		m.workerWG.Wait()
		close(done)
	}()

	drainTimer := time.NewTimer(notificationDrainTimeout)
	defer drainTimer.Stop()
	select {
	case <-done:
		return nil
	case <-drainTimer.C:
	case <-ctx.Done():
	}
	if workerCancel != nil {
		workerCancel()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// StopAllContext 先排空异步通知队列（最多等待 5 秒），再取消渠道并等待真实 Bot/命令后台退出。
func (m *EnhancedNotificationManager) StopAllContext(ctx context.Context) error {
	var errs []error
	if err := m.drainQueuedNotifications(ctx); err != nil {
		errs = append(errs, err)
	}
	m.StopAll()
	if m.factory.Stop != nil {
		if err := m.factory.Stop(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	m.mu.RLock()
	handlers := make([]BackgroundHandler, 0, len(m.backgrounds))
	for handler := range m.backgrounds {
		handlers = append(handlers, handler)
	}
	m.mu.RUnlock()
	for _, handler := range handlers {
		if err := handler.Wait(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	m.pruneBackgrounds()
	return errors.Join(errs...)
}

func startChannel(info *channelInfo) {
	if info == nil || info.ctx == nil || info.ctx.Err() != nil {
		return
	}
	if bg, ok := info.handler.(BackgroundHandler); ok {
		bg.Start(info.ctx)
	}
}

func retireChannel(info *channelInfo) {
	if info == nil {
		return
	}
	if info.cancel != nil {
		info.cancel()
	}
	if bg, ok := info.handler.(BackgroundHandler); ok {
		bg.Stop()
	}
	if closer, ok := info.handler.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (m *EnhancedNotificationManager) currentProxyURL() string {
	if m.getProxyURL != nil {
		return m.getProxyURL()
	}
	return ""
}

func (m *EnhancedNotificationManager) prepareChannelHandler(tx *gorm.DB, channel *notification.NotificationChannel) (func() (ChannelHandler, error), error) {
	switch channel.ChannelType {
	case "telegram":
		var config notification.TelegramChannelConfig
		if err := tx.Where("channel_id = ?", channel.ID).First(&config).Error; err != nil {
			return nil, fmt.Errorf("Telegram 配置不存在：%v", err)
		}
		return func() (ChannelHandler, error) {
			proxyURL := m.currentProxyURL()
			if helpers.AppLogger != nil {
				helpers.AppLogger.Infof("为 Telegram 渠道使用代理：%s", validation.RedactProxyURL(proxyURL))
			}
			if m.factory.Telegram == nil {
				return nil, fmt.Errorf("Telegram 渠道工厂未装配")
			}
			return m.factory.Telegram(&config, proxyURL)
		}, nil

	case "meow":
		var config notification.MeoWChannelConfig
		if err := tx.Where("channel_id = ?", channel.ID).First(&config).Error; err != nil {
			return nil, fmt.Errorf("MeoW 配置不存在：%v", err)
		}
		return func() (ChannelHandler, error) {
			return newMeoWChannelHandlerWithProxy(&config, m.currentProxyURL())
		}, nil

	case "bark":
		var config notification.BarkChannelConfig
		if err := tx.Where("channel_id = ?", channel.ID).First(&config).Error; err != nil {
			return nil, fmt.Errorf("Bark 配置不存在：%v", err)
		}
		return func() (ChannelHandler, error) {
			return newBarkChannelHandlerWithProxy(&config, m.currentProxyURL())
		}, nil

	case "serverchan":
		var config notification.ServerChanChannelConfig
		if err := tx.Where("channel_id = ?", channel.ID).First(&config).Error; err != nil {
			return nil, fmt.Errorf("Server酱配置不存在：%v", err)
		}
		return func() (ChannelHandler, error) {
			return newServerChanChannelHandlerWithProxy(&config, m.currentProxyURL())
		}, nil

	case "webhook":
		var config notification.CustomWebhookChannelConfig
		if err := tx.Where("channel_id = ?", channel.ID).First(&config).Error; err != nil {
			return nil, fmt.Errorf("Webhook 配置不存在：%v", err)
		}
		return func() (ChannelHandler, error) {
			return newCustomWebhookChannelHandlerWithProxy(&config, m.currentProxyURL())
		}, nil

	default:
		return nil, fmt.Errorf("未知的渠道类型：%s", channel.ChannelType)
	}
}
