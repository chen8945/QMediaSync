package models

import (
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
	NormalizeEmbySyncMode(&config)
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

func UpdateMediaLibraryConfig(kind MediaServerType, updates map[string]any) error {
	if err := kind.Validate(); err != nil {
		return err
	}
	if err := db.Db.Model(&MediaServerConfig{}).Where("media_server_type = ?", kind).Updates(updates).Error; err != nil {
		return err
	}
	InvalidateMediaLibraryDownloadEnabledCache()
	return nil
}

func StartMediaLibrarySyncRun(kind MediaServerType, mode string, startedAt int64) (bool, error) {
	if err := kind.Validate(); err != nil {
		return false, err
	}
	if startedAt <= 0 {
		startedAt = helpers.NowUnixMilli()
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
		finishedAt = helpers.NowUnixMilli()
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
	if err := db.Db.Model(&MediaServerConfig{}).Where("is_running = ?", true).
		Updates(map[string]any{"is_running": false, "sync_mode": EmbySyncModeIdle, "started_at": 0, "last_error": "程序启动时清理上次未完成的媒体库同步运行状态"}).Error; err != nil {
		return err
	}
	InvalidateMediaLibraryDownloadEnabledCache()
	return nil
}

// InitEmbyConfig 为新库初始化默认 Emby 媒体服务器配置记录。
func InitEmbyConfig() {
	if err := InitMediaServerConfig(db.Db, MediaServerEmby); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("初始化 Emby 配置失败：%v", err)
		}
		return
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Info("已默认添加 Emby 配置")
	}
}

// InitMediaServerConfig 在指定数据库连接或事务中写入指定媒体服务器类型的默认配置记录。
func InitMediaServerConfig(conn *gorm.DB, kind MediaServerType) error {
	if err := kind.Validate(); err != nil {
		return err
	}
	var count int64
	if err := conn.Model(&MediaServerConfig{}).Where("media_server_type = ?", kind).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	now := helpers.NowUnixMilli()
	if err := conn.Model(&MediaServerConfig{}).Create(map[string]any{
		"created_at":                    now,
		"updated_at":                    now,
		"media_server_type":             kind,
		"server_url":                    "",
		"api_key":                       "",
		"last_synced_at":                int64(0),
		"enabled":                       false,
		"sync_enabled":                  false,
		"sync_all_libraries":            true,
		"delete_netdisk_enabled":        false,
		"refresh_library_enabled":       false,
		"media_notification_enabled":    false,
		"extract_media_info_enabled":    false,
		"webhook_auth_enabled":          true,
		"daily_first_full_sync_enabled": true,
		"playback_overview_enabled":     false,
		"playback_progress_enabled":     false,
		"sync_cron":                     "0 * * * *",
		"sync_mode":                     EmbySyncModeIdle,
		"selected_libraries":            "[]",
		"path_mappings_json":            "[]",
		"proxy_options_json":            "",
		"custom_assets_json":            "",
	}).Error; err != nil {
		return err
	}
	InvalidateMediaLibraryDownloadEnabledCache()
	return nil
}
