package models

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"

	"qmediasync/internal/configruntime"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/logging"

	"gorm.io/gorm"
)

// settingsWriteMu 串行化所有配置表（settings、scrape_settings、backup_configs、media_server_configs 等）
// 的写库与内存快照发布；读路径一律无锁读取原子快照。
var settingsWriteMu sync.RWMutex

func withSettingsWriteLock(fn func() error) error {
	settingsWriteMu.Lock()
	defer settingsWriteMu.Unlock()
	return fn()
}

// DefaultV75Settings 返回 v75 全新安装与 74->75 迁移等价的默认全局设置。
func DefaultV75Settings() Settings {
	trustedProxiesBytes, _ := json.Marshal(configruntime.DefaultTrustedProxyCIDRs)
	strm := SettingStrm{
		LocalProxy:          0,
		StrmBaseUrl:         "",
		Cron:                helpers.DefaultStrmCron,
		MinVideoSize:        helpers.DefaultStrmMinVideoSizeMB,
		VideoExtArr:         slices.Clone(helpers.DefaultStrmVideoExts),
		MetaExtArr:          slices.Clone(helpers.DefaultStrmMetaExts),
		ExcludeNameArr:      []string{},
		ExcludeNameRegexArr: []string{},
		UploadMeta:          0,
		DownloadMeta:        0,
		DeleteDir:           1,
		AddPath:             3,
		CheckMetaMtime:      0,
	}
	if encoded := strm.EncodeArr(); encoded != nil {
		strm = *encoded
	}
	return Settings{
		SettingThreads: SettingThreads{
			DownloadThreads:    1,
			UploadThreads:      DefaultUploadThreads,
			FileDetailThreads:  3,
			OpenlistQPS:        3,
			OpenlistRetry:      1,
			OpenlistRetryDelay: 60,
			FileListPageSize:   1150,
		},
		SettingStrm: strm,
		SettingUploadRapidWait: SettingUploadRapidWait{
			UploadRapidWaitIntervalSeconds: 60,
		},
		SettingURLValidityCheck: SettingURLValidityCheck{
			URLValidityCheckEnabled:        DefaultURLValidityCheckEnabled,
			URLValidityCheckTimeoutSeconds: DefaultURLValidityCheckTimeoutSeconds,
		},
		BaiduPanApiQPS:     DefaultBaiduPanApiQPS,
		LogLevel:           helpers.LogLevelInfo.String(),
		LogMaxSizeMB:       logging.DefaultMaxSizeMB,
		LogMaxBackups:      logging.DefaultMaxBackups,
		LogMaxAgeDays:      logging.DefaultMaxAgeDays,
		TrustedOriginsJSON: "[]",
		TrustedProxiesJSON: string(trustedProxiesBytes),
		AuthServer:         helpers.DefaultAuthServer,
		NewAuthServer:      helpers.DefaultNewAuthServer,
		BaiduPanAppID:      helpers.DefaultBaiduPanAppID,
		CacheSizeBytes:     db.DefaultCacheSizeBytes,
	}
}

func decodeStringSliceJSON(raw string) ([]string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false
	}
	var out []string
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil, false
	}
	if out == nil {
		return []string{}, true
	}
	return out, true
}

func buildStrmDefaultsSnapshot(strm SettingStrm) configruntime.StrmDefaultsSnapshot {
	decoded := strm
	if d := strm.DecodeArr(true); d != nil {
		decoded = *d
	}
	cron := decoded.Cron
	if cron == "" {
		cron = helpers.DefaultStrmCron
	}
	videoExts := decoded.VideoExtArr
	if len(videoExts) == 0 {
		videoExts = helpers.DefaultStrmVideoExts
	}
	metaExts := decoded.MetaExtArr
	if len(metaExts) == 0 {
		metaExts = helpers.DefaultStrmMetaExts
	}
	return configruntime.StrmDefaultsSnapshot{
		Cron:             cron,
		MinVideoSizeMB:   decoded.MinVideoSize,
		VideoExts:        slices.Clone(videoExts),
		MetaExts:         slices.Clone(metaExts),
		StrmBaseURL:      decoded.StrmBaseUrl,
		LocalProxy:       decoded.LocalProxy,
		UploadMeta:       decoded.UploadMeta,
		DownloadMeta:     decoded.DownloadMeta,
		DeleteDir:        decoded.DeleteDir,
		AddPath:          decoded.AddPath,
		CheckMetaMtime:   decoded.CheckMetaMtime,
		ExcludeNames:     slices.Clone(decoded.ExcludeNameArr),
		ExcludeNameRegex: slices.Clone(decoded.ExcludeNameRegexArr),
	}
}

// BuildConfigRuntimeSnapshot 将数据库 Settings 转换为不可变 configruntime 快照。
func BuildConfigRuntimeSnapshot(settings Settings) configruntime.AppSettingsSnapshot {
	current := configruntime.Current()

	origins, _ := decodeStringSliceJSON(settings.TrustedOriginsJSON)
	trustedProxies, hasProxies := decodeStringSliceJSON(settings.TrustedProxiesJSON)
	if !hasProxies {
		trustedProxies = slices.Clone(configruntime.DefaultTrustedProxyCIDRs)
	}
	accessSecurity, err := configruntime.NewAccessSecuritySnapshot(origins, trustedProxies)
	if err != nil {
		accessSecurity = configruntime.AccessSecuritySnapshot{
			TrustedOrigins:    slices.Clone(origins),
			TrustedProxyCIDRs: slices.Clone(trustedProxies),
		}
	}

	logPolicy := logging.Normalize(logging.Settings{
		MaxSizeMB:  settings.LogMaxSizeMB,
		MaxBackups: settings.LogMaxBackups,
		MaxAgeDays: settings.LogMaxAgeDays,
	})

	cacheSize, _ := db.ClampCacheSizeBytes(settings.CacheSizeBytes)

	authServer := strings.TrimSpace(settings.AuthServer)
	if authServer == "" {
		authServer = helpers.DefaultAuthServer
	}
	newAuthServer := strings.TrimSpace(settings.NewAuthServer)
	if newAuthServer == "" {
		newAuthServer = helpers.DefaultNewAuthServer
	}
	baiduPanAppID := strings.TrimSpace(settings.BaiduPanAppID)
	if baiduPanAppID == "" {
		baiduPanAppID = helpers.DefaultBaiduPanAppID
	}

	uploadThreads := settings.UploadThreads
	if uploadThreads < 1 || uploadThreads > MaxUploadThreads {
		uploadThreads = DefaultUploadThreads
	}
	urlTimeout := settings.URLValidityCheckTimeoutSeconds
	if urlTimeout < 1 {
		urlTimeout = DefaultURLValidityCheckTimeoutSeconds
	} else if urlTimeout > MaxURLValidityCheckTimeoutSeconds {
		urlTimeout = MaxURLValidityCheckTimeoutSeconds
	}

	return configruntime.AppSettingsSnapshot{
		AccessSecurity: accessSecurity,
		LogPolicy: configruntime.LogPolicySnapshot{
			Level:      helpers.NormalizeLogLevel(settings.LogLevel),
			MaxSizeMB:  logPolicy.MaxSizeMB,
			MaxBackups: logPolicy.MaxBackups,
			MaxAgeDays: logPolicy.MaxAgeDays,
		},
		StrmDefaults: buildStrmDefaultsSnapshot(settings.SettingStrm),
		Playback: configruntime.PlaybackSnapshot{
			Emby302InsecureSkipVerify:      current.Playback.Emby302InsecureSkipVerify,
			Emby302ImagesOriginal:          current.Playback.Emby302ImagesOriginal,
			MultiPlaybackEnabled:           settings.MultiPlaybackEnabled == 1,
			StrmPreloadEnabled:             settings.StrmPreloadEnabled == 1,
			URLValidityCheckEnabled:        settings.URLValidityCheckEnabled == 1,
			URLValidityCheckTimeoutSeconds: urlTimeout,
		},
		Transfer: configruntime.TransferSnapshot{
			DownloadThreads:                settings.DownloadThreads,
			UploadThreads:                  uploadThreads,
			FileDetailThreads:              settings.FileDetailThreads,
			OpenlistQPS:                    settings.OpenlistQPS,
			OpenlistRetry:                  settings.OpenlistRetry,
			OpenlistRetryDelaySeconds:      settings.OpenlistRetryDelay,
			FileListPageSize:               settings.GetFileListPageSize(),
			UploadRapidWaitEnabled:         settings.UploadRapidWaitEnabled == 1,
			UploadRapidWaitTimeoutSeconds:  settings.UploadRapidWaitTimeoutSeconds,
			UploadRapidWaitIntervalSeconds: settings.UploadRapidWaitIntervalSeconds,
			UploadRapidWaitMinSize:         settings.UploadRapidWaitMinSize,
			UploadRapidWaitForceSize:       settings.UploadRapidWaitForceSize,
			UploadRapidWaitSkipUpload:      settings.UploadRapidWaitSkipUpload == 1,
		},
		Advanced: configruntime.AdvancedSnapshot{
			CacheSizeBytes:   cacheSize,
			AuthServer:       authServer,
			NewAuthServer:    newAuthServer,
			BaiduPanAppID:    baiduPanAppID,
			OutboundProxyURL: settings.HttpProxy,
			GitHubMirrorURL:  settings.GithubMirrorURL,
		},
	}
}

func applyEmbyProxyOptionsFromDB(conn *gorm.DB, snap *configruntime.AppSettingsSnapshot) {
	if conn == nil || snap == nil || !conn.Migrator().HasTable(&MediaServerConfig{}) {
		return
	}
	var row struct {
		ProxyOptionsJSON string `gorm:"column:proxy_options_json"`
	}
	if err := conn.Model(&MediaServerConfig{}).
		Select("proxy_options_json").
		Where("media_server_type = ?", MediaServerEmby).
		Take(&row).Error; err != nil {
		return
	}
	opts, err := ParseEmbyProxyOptions(row.ProxyOptionsJSON)
	if err != nil {
		return
	}
	snap.Playback.Emby302InsecureSkipVerify = opts.InsecureSkipVerify
	snap.Playback.Emby302ImagesOriginal = opts.ImagesOriginal
}

// PublishSettingsSnapshot 基于给定的 Settings（并同步读取 Emby 代理选项）构建并发布新的 configruntime 快照。
func PublishSettingsSnapshot(settings Settings) configruntime.AppSettingsSnapshot {
	snap := BuildConfigRuntimeSnapshot(settings)
	applyEmbyProxyOptionsFromDB(db.Db, &snap)
	return configruntime.Publish(snap)
}

// PublishConfigRuntimeSnapshot 从当前设置与数据库连接读取媒体服务器代理选项并发布最新 configruntime 快照。
func PublishConfigRuntimeSnapshot(conn *gorm.DB) configruntime.AppSettingsSnapshot {
	if conn == nil {
		conn = db.Db
	}
	var settings Settings
	if SettingsGlobal != nil && SettingsGlobal.ID != 0 {
		settings = *SettingsGlobal
	} else if conn != nil && conn.Migrator().HasTable(&Settings{}) {
		if err := conn.Take(&settings).Error; err != nil {
			settings = DefaultV75Settings()
		}
	} else {
		settings = DefaultV75Settings()
	}
	snap := BuildConfigRuntimeSnapshot(settings)
	applyEmbyProxyOptionsFromDB(conn, &snap)
	return configruntime.Publish(snap)
}

// PublishEmby302ProxyOptions 将 Emby 302 代理选项发布到 configruntime 播放快照。
func PublishEmby302ProxyOptions(insecureSkipVerify, imagesOriginal bool) configruntime.AppSettingsSnapshot {
	next := configruntime.Current()
	next.Playback.Emby302InsecureSkipVerify = insecureSkipVerify
	next.Playback.Emby302ImagesOriginal = imagesOriginal
	return configruntime.Publish(next)
}

func publishCurrentConfigRuntimeSnapshotLocked() {
	if SettingsGlobal == nil {
		return
	}
	PublishSettingsSnapshot(*SettingsGlobal)
}

func resolveSettingsRowIDLocked() (uint, error) {
	if SettingsGlobal != nil && SettingsGlobal.ID != 0 {
		return SettingsGlobal.ID, nil
	}
	if snap := committedSettings.Load(); snap != nil && snap.SettingsID != 0 {
		return snap.SettingsID, nil
	}
	var row Settings
	if err := db.Db.Select("id").Take(&row).Error; err != nil {
		return 0, err
	}
	return row.ID, nil
}

// UpdateLogSettingInDB 将日志等级与轮转策略持久化到 settings 表并热发布到日志引擎与 configruntime。
func UpdateLogSettingInDB(ctx context.Context, level string, maxSizeMB, maxBackups, maxAgeDays int) (helpers.ConfigLog, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalizedLevel := helpers.NormalizeLogLevel(level)
	policy := logging.Normalize(logging.Settings{
		MaxSizeMB:  maxSizeMB,
		MaxBackups: maxBackups,
		MaxAgeDays: maxAgeDays,
	})
	var applied helpers.ConfigLog
	err := withSettingsWriteLock(func() error {
		id, err := resolveSettingsRowIDLocked()
		if err != nil {
			return err
		}
		result := db.Db.WithContext(ctx).Model(&Settings{}).Where("id = ?", id).Updates(map[string]any{
			"log_level":        normalizedLevel,
			"log_max_size_mb":  policy.MaxSizeMB,
			"log_max_backups":  policy.MaxBackups,
			"log_max_age_days": policy.MaxAgeDays,
		})
		if result.Error != nil {
			return errors.Join(result.Error, ctx.Err())
		}
		if result.RowsAffected == 0 {
			return errors.New("没有找到要更新的设置记录")
		}
		if SettingsGlobal == nil {
			SettingsGlobal = &Settings{}
		}
		SettingsGlobal.ID = id
		SettingsGlobal.LogLevel = normalizedLevel
		SettingsGlobal.LogMaxSizeMB = policy.MaxSizeMB
		SettingsGlobal.LogMaxBackups = policy.MaxBackups
		SettingsGlobal.LogMaxAgeDays = policy.MaxAgeDays
		applied = helpers.ApplyRuntimeLogSettings(normalizedLevel, policy.MaxSizeMB, policy.MaxBackups, policy.MaxAgeDays)
		publishCurrentConfigRuntimeSnapshotLocked()
		return nil
	})
	if err != nil {
		return helpers.ConfigLog{}, err
	}
	return applied, nil
}

// UpdateLogSettingPatchInDB 按补丁方式持久化并热发布日志等级与轮转策略。
func UpdateLogSettingPatchInDB(ctx context.Context, patch helpers.LogSettingPatch) (helpers.ConfigLog, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var applied helpers.ConfigLog
	err := withSettingsWriteLock(func() error {
		current := helpers.LogConfigSnapshot()
		if SettingsGlobal != nil && SettingsGlobal.ID != 0 {
			if SettingsGlobal.LogMaxSizeMB > 0 {
				current.MaxSizeMB = SettingsGlobal.LogMaxSizeMB
			}
			if SettingsGlobal.LogMaxBackups > 0 {
				current.MaxBackups = SettingsGlobal.LogMaxBackups
			}
			if SettingsGlobal.LogMaxAgeDays > 0 {
				current.MaxAgeDays = SettingsGlobal.LogMaxAgeDays
			}
		}
		maxSizeMB := current.MaxSizeMB
		maxBackups := current.MaxBackups
		maxAgeDays := current.MaxAgeDays
		if patch.MaxSizeMB != nil {
			maxSizeMB = *patch.MaxSizeMB
		}
		if patch.MaxBackups != nil {
			maxBackups = *patch.MaxBackups
		}
		if patch.MaxAgeDays != nil {
			maxAgeDays = *patch.MaxAgeDays
		}
		normalizedLevel := helpers.NormalizeLogLevel(patch.Level.String())
		policy := logging.Normalize(logging.Settings{
			MaxSizeMB:  maxSizeMB,
			MaxBackups: maxBackups,
			MaxAgeDays: maxAgeDays,
		})
		id, err := resolveSettingsRowIDLocked()
		if err != nil {
			return err
		}
		result := db.Db.WithContext(ctx).Model(&Settings{}).Where("id = ?", id).Updates(map[string]any{
			"log_level":        normalizedLevel,
			"log_max_size_mb":  policy.MaxSizeMB,
			"log_max_backups":  policy.MaxBackups,
			"log_max_age_days": policy.MaxAgeDays,
		})
		if result.Error != nil {
			return errors.Join(result.Error, ctx.Err())
		}
		if result.RowsAffected == 0 {
			return errors.New("没有找到要更新的设置记录")
		}
		if SettingsGlobal == nil {
			SettingsGlobal = &Settings{}
		}
		SettingsGlobal.ID = id
		SettingsGlobal.LogLevel = normalizedLevel
		SettingsGlobal.LogMaxSizeMB = policy.MaxSizeMB
		SettingsGlobal.LogMaxBackups = policy.MaxBackups
		SettingsGlobal.LogMaxAgeDays = policy.MaxAgeDays
		applied = helpers.ApplyRuntimeLogSettings(normalizedLevel, policy.MaxSizeMB, policy.MaxBackups, policy.MaxAgeDays)
		publishCurrentConfigRuntimeSnapshotLocked()
		return nil
	})
	if err != nil {
		return helpers.ConfigLog{}, err
	}
	return applied, nil
}

// UpdateCacheSizeBytes 校验并持久化内存缓存大小，同时在缓存可用时热迁移调整容量。
func UpdateCacheSizeBytes(ctx context.Context, sizeBytes int) error {
	if err := db.ValidateCacheSizeBytes(sizeBytes); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return withSettingsWriteLock(func() error {
		id, err := resolveSettingsRowIDLocked()
		if err != nil {
			return err
		}
		result := db.Db.WithContext(ctx).Model(&Settings{}).Where("id = ?", id).Update("cache_size_bytes", sizeBytes)
		if result.Error != nil {
			return errors.Join(result.Error, ctx.Err())
		}
		if result.RowsAffected == 0 {
			return errors.New("没有找到要更新的设置记录")
		}
		if SettingsGlobal == nil {
			SettingsGlobal = &Settings{}
		}
		SettingsGlobal.ID = id
		SettingsGlobal.CacheSizeBytes = sizeBytes
		publishCurrentConfigRuntimeSnapshotLocked()
		if db.Cache != nil && db.Cache.Available() {
			if resizeErr := db.Cache.Resize(sizeBytes); resizeErr != nil && helpers.AppLogger != nil && helpers.AppLogger.Logger != nil {
				helpers.AppLogger.Warnf("调整内存缓存容量失败（配置已保存，重启后生效）：%v", resizeErr)
			}
		}
		return nil
	})
}

func currentStrmDefaultsForSyncPath() configruntime.StrmDefaultsSnapshot {
	snap := configruntime.Current()
	if snap.Generation > 0 {
		return snap.StrmDefaults
	}
	settingsWriteMu.RLock()
	defer settingsWriteMu.RUnlock()
	if SettingsGlobal != nil {
		return buildStrmDefaultsSnapshot(SettingsGlobal.SettingStrm)
	}
	return snap.StrmDefaults
}
