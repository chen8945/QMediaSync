package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

// MediaLibrarySettingsChange 只包含网页拥有的配置和需要保留的省略字段。
type MediaLibrarySettingsChange struct {
	Values                    models.MediaServerConfig
	Enabled                   *bool
	MediaNotificationEnabled  *bool
	DailyFirstFullSyncEnabled *bool
	PathMappings              *[]models.EmbyPathMapping
	ProxyOptionsPatch         *models.EmbyProxyOptionsPatch
	CustomAssetsJSON          *string
}

type mediaLibrarySettingsCommand struct {
	ctx      context.Context
	change   MediaLibrarySettingsChange
	validate func() error
	apply    func(context.Context, *models.MediaServerConfig) []string
	result   chan mediaLibrarySettingsResult
}

type mediaLibrarySettingsResult struct {
	warnings []string
	err      error
}

type mediaLibrarySettingsWriter struct {
	commands chan mediaLibrarySettingsCommand
	done     chan struct{}
}

var mediaLibrarySettingsRuntime = struct {
	sync.Mutex
	writers  map[models.MediaServerType]*mediaLibrarySettingsWriter
	stopping bool
}{}

// StartMediaLibrarySettingsRuntime 在管理入口开放前启动两端独立的有序写入。
func StartMediaLibrarySettingsRuntime() {
	mediaLibrarySettingsRuntime.Lock()
	defer mediaLibrarySettingsRuntime.Unlock()
	if mediaLibrarySettingsRuntime.writers != nil {
		return
	}
	mediaLibrarySettingsRuntime.writers = make(map[models.MediaServerType]*mediaLibrarySettingsWriter, 2)
	mediaLibrarySettingsRuntime.stopping = false
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		writer := &mediaLibrarySettingsWriter{commands: make(chan mediaLibrarySettingsCommand, 16), done: make(chan struct{})}
		mediaLibrarySettingsRuntime.writers[kind] = writer
		go func() {
			defer close(writer.done)
			for command := range writer.commands {
				warnings, err := commitMediaLibrarySettings(kind, command)
				command.result <- mediaLibrarySettingsResult{warnings, err}
			}
		}()
	}
}

// StopMediaLibrarySettingsRuntime 停止接收，锁外等待已接受保存与本地应用结束。
func StopMediaLibrarySettingsRuntime(ctx context.Context) error {
	mediaLibrarySettingsRuntime.Lock()
	writers := mediaLibrarySettingsRuntime.writers
	if !mediaLibrarySettingsRuntime.stopping {
		mediaLibrarySettingsRuntime.stopping = true
		for _, writer := range writers {
			close(writer.commands)
		}
	}
	mediaLibrarySettingsRuntime.Unlock()
	for _, writer := range writers {
		select {
		case <-writer.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	mediaLibrarySettingsRuntime.Lock()
	mediaLibrarySettingsRuntime.writers = nil
	mediaLibrarySettingsRuntime.Unlock()
	return nil
}

// SaveMediaLibrarySettings 在本端序列中合并最新值、提交并完成应用；接受后不提前释放请求许可。
func SaveMediaLibrarySettings(ctx context.Context, kind models.MediaServerType, change MediaLibrarySettingsChange,
	validate func() error, apply func(context.Context, *models.MediaServerConfig) []string,
) ([]string, error) {
	if err := kind.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	command := mediaLibrarySettingsCommand{ctx: ctx, change: change, validate: validate, apply: apply, result: make(chan mediaLibrarySettingsResult, 1)}
	mediaLibrarySettingsRuntime.Lock()
	writer := mediaLibrarySettingsRuntime.writers[kind]
	if writer == nil || mediaLibrarySettingsRuntime.stopping {
		mediaLibrarySettingsRuntime.Unlock()
		return nil, fmt.Errorf("媒体库设置保存已停止")
	}
	select {
	case writer.commands <- command:
		mediaLibrarySettingsRuntime.Unlock()
	default:
		mediaLibrarySettingsRuntime.Unlock()
		return nil, fmt.Errorf("媒体库设置保存繁忙，请重试")
	}
	result := <-command.result
	return result.warnings, result.err
}

func commitMediaLibrarySettings(kind models.MediaServerType, command mediaLibrarySettingsCommand) ([]string, error) {
	if err := command.ctx.Err(); err != nil {
		return nil, err
	}
	ctx := command.ctx
	if command.validate != nil {
		if err := command.validate(); err != nil {
			return nil, err
		}
	}
	var values models.MediaServerConfig
	err := withSettingsWriteLock(func() error {
		config, readErr := models.ReadMediaLibraryConfigTx(db.Db.WithContext(ctx), kind)
		if readErr != nil && !errors.Is(readErr, gorm.ErrRecordNotFound) {
			return fmt.Errorf("查询媒体库配置失败：%w", readErr)
		}
		isNew := errors.Is(readErr, gorm.ErrRecordNotFound)
		if isNew {
			config = &models.MediaServerConfig{MediaServerType: kind}
		}
		oldIdentity := models.EmbyConfigIdentity(config)
		change := command.change
		values = change.Values
		values.ID, values.MediaServerType = config.ID, kind
		values.Enabled = config.Enabled
		if change.Enabled != nil {
			values.Enabled = *change.Enabled
		}
		values.MediaNotificationEnabled = config.MediaNotificationEnabled
		if change.MediaNotificationEnabled != nil {
			values.MediaNotificationEnabled = *change.MediaNotificationEnabled
		}
		values.DailyFirstFullSyncEnabled = config.DailyFirstFullSyncEnabled
		if change.DailyFirstFullSyncEnabled != nil {
			values.DailyFirstFullSyncEnabled = *change.DailyFirstFullSyncEnabled
		} else if isNew {
			values.DailyFirstFullSyncEnabled = true
		}
		values.PathMappings, values.PathMappingsJSON = config.PathMappings, config.PathMappingsJSON
		if change.PathMappings != nil {
			encoded, marshalErr := json.Marshal(*change.PathMappings)
			if marshalErr != nil {
				return fmt.Errorf("编码媒体库路径映射失败：%w", marshalErr)
			}
			values.PathMappings, values.PathMappingsJSON = *change.PathMappings, string(encoded)
		}
		values.ProxyOptionsJSON = config.ProxyOptionsJSON
		if change.ProxyOptionsPatch != nil {
			if patchErr := change.ProxyOptionsPatch.Validate(); patchErr != nil {
				return validation.New("proxy_options", patchErr.Error())
			}
			base, getErr := config.GetProxyOptions()
			if getErr != nil {
				return fmt.Errorf("解析现有 Emby 302 运行参数失败：%w", getErr)
			}
			merged := change.ProxyOptionsPatch.ApplyTo(base)
			encoded, marshalErr := models.MarshalEmbyProxyOptions(merged)
			if marshalErr != nil {
				return validation.New("proxy_options", marshalErr.Error())
			}
			values.ProxyOptionsJSON = encoded
		}
		values.CustomAssetsJSON = config.CustomAssetsJSON
		if change.CustomAssetsJSON != nil {
			values.CustomAssetsJSON = *change.CustomAssetsJSON
		}
		if values.SyncCron == "" {
			values.SyncCron = "0 * * * *"
		}
		fields := map[string]any{
			"enabled":                       values.Enabled,
			"server_url":                    values.ServerURL,
			"api_key":                       values.APIKey,
			"delete_netdisk_enabled":        values.DeleteNetdiskEnabled,
			"refresh_library_enabled":       values.RefreshLibraryEnabled,
			"media_notification_enabled":    values.MediaNotificationEnabled,
			"extract_media_info_enabled":    values.ExtractMediaInfoEnabled,
			"webhook_auth_enabled":          values.WebhookAuthEnabled,
			"sync_enabled":                  values.SyncEnabled,
			"sync_cron":                     values.SyncCron,
			"selected_libraries":            values.SelectedLibraries,
			"sync_all_libraries":            values.SyncAllLibraries,
			"daily_first_full_sync_enabled": values.DailyFirstFullSyncEnabled,
			"playback_overview_enabled":     values.PlaybackOverviewEnabled,
			"playback_progress_enabled":     values.PlaybackProgressEnabled,
		}
		if change.PathMappings != nil {
			fields["path_mappings_json"] = values.PathMappingsJSON
		}
		if change.ProxyOptionsPatch != nil {
			fields["proxy_options_json"] = values.ProxyOptionsJSON
		}
		if change.CustomAssetsJSON != nil {
			fields["custom_assets_json"] = values.CustomAssetsJSON
		}
		if oldIdentity != models.EmbyConfigIdentity(&values) {
			for _, field := range []string{"last_saved_cursor_at", "last_full_sync_at", "last_incremental_sync_at", "last_synced_at"} {
				fields[field] = int64(0)
			}
			fields["last_success_sync_mode"] = ""
		}
		if isNew {
			now := helpers.NowUnixMilli()
			fields["media_server_type"] = kind
			fields["created_at"], fields["updated_at"] = now, now
			if values.SelectedLibraries == "" {
				fields["selected_libraries"] = "[]"
			}
			if change.PathMappings == nil {
				fields["path_mappings_json"] = "[]"
			}
			if createErr := db.Db.WithContext(ctx).Model(&models.MediaServerConfig{}).Create(fields).Error; createErr != nil {
				return fmt.Errorf("保存配置失败：%w", createErr)
			}
			var created models.MediaServerConfig
			if findErr := db.Db.WithContext(ctx).Select("id").Where("media_server_type = ?", kind).Take(&created).Error; findErr == nil {
				values.ID = created.ID
			}
			models.InvalidateMediaLibraryDownloadEnabledCache()
			PublishConfigRuntimeSnapshot(db.Db.WithContext(ctx))
			return nil
		}
		if updateErr := db.Db.WithContext(ctx).Model(&models.MediaServerConfig{}).Where("id = ? AND media_server_type = ?", values.ID, kind).Updates(fields).Error; updateErr != nil {
			return fmt.Errorf("保存配置失败：%w", updateErr)
		}
		models.InvalidateMediaLibraryDownloadEnabledCache()
		PublishConfigRuntimeSnapshot(db.Db.WithContext(ctx))
		return nil
	})
	if err != nil {
		return nil, err
	}
	if command.apply == nil {
		return []string{}, nil
	}
	applyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return command.apply(applyCtx, &values), nil
}

// SaveMediaLibraryConfig 通过共享设置写锁按媒体服务器类型创建或更新统一配置记录，并刷新运行时配置快照。
func SaveMediaLibraryConfig(ctx context.Context, config *models.MediaServerConfig) error {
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
		models.NormalizeEmbySyncMode(config)

		var existing models.MediaServerConfig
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
