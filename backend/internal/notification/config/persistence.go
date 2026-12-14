package config

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/notification"
)

// CreateNotificationChannel 在同一事务内保存渠道、类型配置和默认规则。
func CreateNotificationChannel(ctx context.Context, channel *notification.NotificationChannel, saveConfig func(*gorm.DB, uint) error) error {
	if channel == nil {
		return errors.New("通知渠道为空")
	}
	return db.Db.Session(&gorm.Session{Context: ctx, Logger: logger.Discard}).Transaction(func(tx *gorm.DB) error {
		isEnabled := channel.IsEnabled
		if err := tx.Create(channel).Error; err != nil {
			return err
		}
		if !isEnabled {
			channel.IsEnabled = false
			if err := tx.Model(channel).Update("is_enabled", false).Error; err != nil {
				return err
			}
		}
		if err := saveConfig(tx, channel.ID); err != nil {
			return err
		}
		rules := make([]notification.NotificationRule, 0, len(notification.AllNotificationTypes))
		for _, event := range notification.AllNotificationTypes {
			rules = append(rules, notification.NotificationRule{ChannelID: channel.ID, EventType: string(event), IsEnabled: true})
		}
		return tx.Create(&rules).Error
	})
}

// UpdateNotificationChannel 只保存请求自有字段，不用旧渠道覆盖并发启用状态。
func UpdateNotificationChannel(ctx context.Context, channel *notification.NotificationChannel, cfg any, fields map[string]any, name, description string) error {
	return db.Db.Session(&gorm.Session{Context: ctx, Logger: logger.Discard}).Transaction(func(tx *gorm.DB) error {
		var current notification.NotificationChannel
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, channel.ID).Error; err != nil {
			return err
		}
		if current.ChannelType != channel.ChannelType {
			return fmt.Errorf("通知渠道类型已变化")
		}
		if len(fields) > 0 {
			result := tx.Model(cfg).Where("channel_id = ?", channel.ID).Updates(fields)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return gorm.ErrRecordNotFound
			}
		}
		basic := make(map[string]any)
		if name != "" {
			basic["channel_name"] = name
		}
		if description != "" {
			basic["description"] = description
		}
		if len(basic) > 0 {
			result := tx.Model(&current).Updates(basic)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return gorm.ErrRecordNotFound
			}
		}
		*channel = current
		return nil
	})
}

// UpdateNotificationRule 核对并锁定渠道后保存规则，与渠道删除串行提交。
func UpdateNotificationRule(ctx context.Context, input notification.NotificationRule) error {
	return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var channel notification.NotificationChannel
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&channel, input.ChannelID).Error; err != nil {
			return err
		}
		var rule notification.NotificationRule
		err := tx.Where("channel_id = ? AND event_type = ?", input.ChannelID, input.EventType).First(&rule).Error
		if err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("load notification rule: %w", err)
			}
			// 显式列保存 false，避免结构体创建时被 default:true 替换。
			now := tx.NowFunc().UTC().UnixMilli()
			if err := tx.Model(&notification.NotificationRule{}).Create(map[string]any{
				"channel_id": input.ChannelID, "event_type": input.EventType, "is_enabled": input.IsEnabled,
				"created_at": now, "updated_at": now,
			}).Error; err != nil {
				return fmt.Errorf("create notification rule: %w", err)
			}
		} else if err := tx.Model(&rule).Update("is_enabled", input.IsEnabled).Error; err != nil {
			return fmt.Errorf("update notification rule: %w", err)
		}
		return nil
	})
}

// DeleteNotificationChannel 原子删除规则、类型配置和渠道。
func DeleteNotificationChannel(ctx context.Context, id uint) error {
	return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var channel notification.NotificationChannel
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&channel, id).Error; err != nil {
			return err
		}
		if err := tx.Where("channel_id = ?", id).Delete(&notification.NotificationRule{}).Error; err != nil {
			return err
		}
		var cfg any
		switch channel.ChannelType {
		case "telegram":
			cfg = &notification.TelegramChannelConfig{}
		case "meow":
			cfg = &notification.MeoWChannelConfig{}
		case "bark":
			cfg = &notification.BarkChannelConfig{}
		case "serverchan":
			cfg = &notification.ServerChanChannelConfig{}
		case "webhook":
			cfg = &notification.CustomWebhookChannelConfig{}
		}
		if cfg != nil {
			if err := tx.Where("channel_id = ?", id).Delete(cfg).Error; err != nil {
				return err
			}
		}
		return tx.Delete(&channel).Error
	})
}
