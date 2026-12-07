package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
)

// MediaServerType 是固定媒体入口的业务归属，不由远端产品探测推断。
type MediaServerType string

const (
	MediaServerEmby     MediaServerType = "emby"
	MediaServerJellyfin MediaServerType = "jellyfin"
)

// DisplayName 返回面向用户的产品名，不改变配置和接口中的机器值。
func (kind MediaServerType) DisplayName() string {
	switch kind {
	case MediaServerEmby:
		return "Emby"
	case MediaServerJellyfin:
		return "Jellyfin"
	default:
		return "媒体服务器"
	}
}

func (kind MediaServerType) Validate() error {
	if kind != MediaServerEmby && kind != MediaServerJellyfin {
		return fmt.Errorf("无效媒体服务类型：%q", kind)
	}
	return nil
}

func readMediaLibraryConfigTx(tx *gorm.DB, kind MediaServerType) (*MediaServerConfig, error) {
	if err := kind.Validate(); err != nil {
		return nil, err
	}
	var config MediaServerConfig
	if err := tx.Where("media_server_type = ?", kind).First(&config).Error; err != nil {
		return nil, err
	}
	config.MediaServerType = kind
	normalizeEmbySyncMode(&config)
	return &config, nil
}

// ReadMediaLibraryConfigSnapshot 读取本端独立配置，包括独立解码的嵌套映射。
func ReadMediaLibraryConfigSnapshot(kind MediaServerType) (*MediaServerConfig, error) {
	return readMediaLibraryConfigTx(db.Db, kind)
}

// GetMediaLibraryConfig 按媒体服务器类型读取统一配置快照。
func GetMediaLibraryConfig(kind MediaServerType) (*MediaServerConfig, error) {
	return ReadMediaLibraryConfigSnapshot(kind)
}

// SaveMediaLibraryConfig 通过共享设置写锁按媒体服务器类型创建或更新统一配置记录。
func SaveMediaLibraryConfig(ctx context.Context, config *MediaServerConfig) error {
	if config == nil {
		return errors.New("媒体库配置不能为空")
	}
	if err := config.MediaServerType.Validate(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return withSettingsWriteLock(func() error {
		conn := db.Db.WithContext(ctx)
		if config.PathMappings != nil {
			encoded, err := json.Marshal(config.PathMappings)
			if err != nil {
				return fmt.Errorf("编码媒体库路径映射失败：%w", err)
			}
			config.PathMappingsJSON = string(encoded)
		} else if config.PathMappingsJSON == "" {
			config.PathMappingsJSON = "[]"
		}
		if config.SelectedLibraries == "" {
			config.SelectedLibraries = "[]"
		}
		if config.SyncCron == "" {
			config.SyncCron = "0 * * * *"
		}
		normalizeEmbySyncMode(config)

		var existing MediaServerConfig
		err := conn.Select("id", "created_at").Where("media_server_type = ?", config.MediaServerType).First(&existing).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if err := conn.Create(config).Error; err != nil {
				return err
			}
			PublishConfigRuntimeSnapshot(conn)
			return nil
		}
		if err != nil {
			return err
		}
		config.ID = existing.ID
		config.CreatedAt = existing.CreatedAt
		if err := conn.Save(config).Error; err != nil {
			return err
		}
		PublishConfigRuntimeSnapshot(conn)
		return nil
	})
}

func UpdateMediaLibraryConfig(kind MediaServerType, updates map[string]any) error {
	if err := kind.Validate(); err != nil {
		return err
	}
	return db.Db.Model(&MediaServerConfig{}).Where("media_server_type = ?", kind).Updates(updates).Error
}

func StartMediaLibrarySyncRun(kind MediaServerType, mode string, startedAt int64) (bool, error) {
	if err := kind.Validate(); err != nil {
		return false, err
	}
	if startedAt <= 0 {
		startedAt = helpers.NowUnix()
	}
	if mode == "" {
		mode = EmbySyncModeFull
	}
	result := db.Db.Model(&MediaServerConfig{}).
		Where("media_server_type = ? AND is_running = ? AND enabled = ? AND sync_enabled = ?", kind, false, true, true).
		Updates(map[string]any{"is_running": true, "sync_mode": mode, "started_at": startedAt, "last_error": ""})
	return result.RowsAffected > 0, result.Error
}

func FinishMediaLibrarySyncRun(kind MediaServerType, mode string, processedCount, finishedAt int64, runErr error) error {
	if finishedAt <= 0 {
		finishedAt = helpers.NowUnix()
	}
	if mode == "" {
		mode = EmbySyncModeFull
	}
	updates := map[string]any{"is_running": false, "sync_mode": EmbySyncModeIdle, "started_at": 0, "last_processed_count": processedCount, "last_error": ""}
	if runErr != nil {
		updates["last_error"] = runErr.Error()
	} else {
		updates["last_synced_at"], updates["last_success_sync_mode"] = finishedAt, mode
		switch mode {
		case EmbySyncModeFull:
			updates["last_full_sync_at"] = finishedAt
		case EmbySyncModeIncremental:
			updates["last_incremental_sync_at"] = finishedAt
		}
	}
	return UpdateMediaLibraryConfig(kind, updates)
}

func FinishMediaLibraryIncrementalSyncRun(kind MediaServerType, processedCount, finishedAt, cursorAt int64, runErr error) error {
	if err := FinishMediaLibrarySyncRun(kind, EmbySyncModeIncremental, processedCount, finishedAt, runErr); err != nil {
		return err
	}
	if runErr != nil || cursorAt <= 0 {
		return nil
	}
	return UpdateMediaLibraryConfig(kind, map[string]any{"last_saved_cursor_at": cursorAt})
}

func IsMediaLibrarySyncRunningInDB(kind MediaServerType) bool {
	if db.Db == nil {
		return false
	}
	config, err := ReadMediaLibraryConfigSnapshot(kind)
	return err == nil && config.IsRunning
}

func ResetStaleMediaLibrarySyncRunOnStartup() error {
	if db.Db == nil {
		return nil
	}
	return db.Db.Model(&MediaServerConfig{}).Where("is_running = ?", true).
		Updates(map[string]any{"is_running": false, "sync_mode": EmbySyncModeIdle, "started_at": 0, "last_error": "程序启动时清理上次未完成的媒体库同步运行状态"}).Error
}
