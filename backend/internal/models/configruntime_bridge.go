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

	baiduPanQPS := settings.BaiduPanApiQPS
	if baiduPanQPS <= 0 {
		baiduPanQPS = DefaultBaiduPanApiQPS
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
			BaiduPanAPIQPS:                 baiduPanQPS,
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
	_, err := runWithSettingsAdmission(ctx, func(admitCtx context.Context) ([]string, error) {
		writeErr := withSettingsWriteLock(func() error {
			id, err := resolveSettingsRowIDLocked()
			if err != nil {
				return err
			}
			result := db.Db.WithContext(admitCtx).Model(&Settings{}).Where("id = ?", id).Updates(map[string]any{
				"log_level":        normalizedLevel,
				"log_max_size_mb":  policy.MaxSizeMB,
				"log_max_backups":  policy.MaxBackups,
				"log_max_age_days": policy.MaxAgeDays,
			})
			if result.Error != nil {
				return errors.Join(result.Error, admitCtx.Err())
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
		return nil, writeErr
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
	_, err := runWithSettingsAdmission(ctx, func(admitCtx context.Context) ([]string, error) {
		writeErr := withSettingsWriteLock(func() error {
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
			result := db.Db.WithContext(admitCtx).Model(&Settings{}).Where("id = ?", id).Updates(map[string]any{
				"log_level":        normalizedLevel,
				"log_max_size_mb":  policy.MaxSizeMB,
				"log_max_backups":  policy.MaxBackups,
				"log_max_age_days": policy.MaxAgeDays,
			})
			if result.Error != nil {
				return errors.Join(result.Error, admitCtx.Err())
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
		return nil, writeErr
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
	_, err := runWithSettingsAdmission(ctx, func(admitCtx context.Context) ([]string, error) {
		writeErr := withSettingsWriteLock(func() error {
			id, err := resolveSettingsRowIDLocked()
			if err != nil {
				return err
			}
			result := db.Db.WithContext(admitCtx).Model(&Settings{}).Where("id = ?", id).Update("cache_size_bytes", sizeBytes)
			if result.Error != nil {
				return errors.Join(result.Error, admitCtx.Err())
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
		return nil, writeErr
	})
	return err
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

// PlaybackSettingsUpdate 表示播放与加速设置的可选补丁。
type PlaybackSettingsUpdate struct {
	LocalProxy                     *int
	MultiPlaybackEnabled           *int
	StrmPreloadEnabled             *int
	URLValidityCheckEnabled        *int
	URLValidityCheckTimeoutSeconds *int
}

// PlaybackSettingsState 表示当前生效的播放与加速设置视图。
type PlaybackSettingsState struct {
	LocalProxy                     int `json:"local_proxy"`
	MultiPlaybackEnabled           int `json:"multi_playback_enabled"`
	StrmPreloadEnabled             int `json:"strm_preload_enabled"`
	URLValidityCheckEnabled        int `json:"url_validity_check_enabled"`
	URLValidityCheckTimeoutSeconds int `json:"url_validity_check_timeout_seconds"`
}

// GetPlaybackSettingsState 读取当前一致的全局播放与加速设置。
func GetPlaybackSettingsState() PlaybackSettingsState {
	if snap := configruntime.Current(); snap.Generation > 0 {
		return PlaybackSettingsState{
			LocalProxy:                     snap.StrmDefaults.LocalProxy,
			MultiPlaybackEnabled:           boolToInt(snap.Playback.MultiPlaybackEnabled),
			StrmPreloadEnabled:             boolToInt(snap.Playback.StrmPreloadEnabled),
			URLValidityCheckEnabled:        boolToInt(snap.Playback.URLValidityCheckEnabled),
			URLValidityCheckTimeoutSeconds: snap.Playback.URLValidityCheckTimeoutSeconds,
		}
	}
	settingsWriteMu.RLock()
	defer settingsWriteMu.RUnlock()
	threads := GetThreadSettingsSnapshot()
	timeout := threads.URLValidityCheckTimeoutSeconds
	if timeout < 1 {
		timeout = DefaultURLValidityCheckTimeoutSeconds
	} else if timeout > MaxURLValidityCheckTimeoutSeconds {
		timeout = MaxURLValidityCheckTimeoutSeconds
	}
	state := PlaybackSettingsState{
		URLValidityCheckEnabled:        threads.URLValidityCheckEnabled,
		URLValidityCheckTimeoutSeconds: timeout,
	}
	if SettingsGlobal != nil {
		state.LocalProxy = SettingsGlobal.LocalProxy
		state.MultiPlaybackEnabled = SettingsGlobal.MultiPlaybackEnabled
		state.StrmPreloadEnabled = SettingsGlobal.StrmPreloadEnabled
	}
	return state
}

// SaveStrmDefaults 保存 STRM 生成默认规则；当 localProxy 为 nil 时保留现有本地代理开关。
func SaveStrmDefaults(ctx context.Context, req SettingStrm, localProxy *int) (SettingStrm, error) {
	if req.VideoExtArr == nil {
		req.VideoExtArr = []string{}
	}
	if req.MetaExtArr == nil {
		req.MetaExtArr = []string{}
	}
	if req.ExcludeNameArr == nil {
		req.ExcludeNameArr = []string{}
	}
	if req.ExcludeNameRegexArr == nil {
		req.ExcludeNameRegexArr = []string{}
	}
	strm := req.EncodeArr()
	if strm == nil {
		return SettingStrm{}, errors.New("编码 STRM 设置失败")
	}
	strm = strm.DecodeArr(true)
	if strm == nil {
		return SettingStrm{}, errors.New("解码 STRM 设置失败")
	}

	var saved SettingStrm
	var snapshot *PlaybackSettingsSnapshot
	_, err := runWithSettingsAdmission(ctx, func(admitCtx context.Context) ([]string, error) {
		writeErr := withSettingsWriteLock(func() error {
			id, err := resolveSettingsRowIDLocked()
			if err != nil {
				return err
			}
			nextStrm := *strm
			if localProxy != nil {
				nextStrm.LocalProxy = *localProxy
			} else if SettingsGlobal != nil {
				nextStrm.LocalProxy = SettingsGlobal.LocalProxy
			}
			updateData := nextStrm.ToMap(true, true)
			if localProxy == nil {
				delete(updateData, "local_proxy_enabled")
			}
			result := db.Db.WithContext(admitCtx).Model(&Settings{}).Where("id = ?", id).Updates(updateData)
			if result.Error != nil {
				return errors.Join(result.Error, admitCtx.Err())
			}
			if result.RowsAffected == 0 {
				return errors.New("没有找到要更新的设置记录")
			}
			if SettingsGlobal == nil {
				SettingsGlobal = &Settings{}
			}
			SettingsGlobal.ID = id
			SettingsGlobal.SettingStrm = nextStrm
			snapshot = publishPlaybackSettingsLocked(SettingsGlobal)
			publishCurrentConfigRuntimeSnapshotLocked()
			saved = nextStrm
			saved.VideoExtArr = slices.Clone(saved.VideoExtArr)
			saved.MetaExtArr = slices.Clone(saved.MetaExtArr)
			saved.ExcludeNameArr = slices.Clone(saved.ExcludeNameArr)
			saved.ExcludeNameRegexArr = slices.Clone(saved.ExcludeNameRegexArr)
			return nil
		})
		return nil, writeErr
	})
	if err != nil {
		return SettingStrm{}, err
	}
	notifyPlaybackSettingsChanged(snapshot)
	return saved, nil
}

// SavePlaybackSettings 持久化并即时热发布全局播放与加速设置（含 115 播放链接检查）。
func SavePlaybackSettings(ctx context.Context, update PlaybackSettingsUpdate) (PlaybackSettingsState, error) {
	var saved PlaybackSettingsState
	var snapshot *PlaybackSettingsSnapshot
	var previousPreload, nextPreload int

	_, err := runWithSettingsAdmission(ctx, func(admitCtx context.Context) ([]string, error) {
		writeErr := withSettingsWriteLock(func() error {
			id, err := resolveSettingsRowIDLocked()
			if err != nil {
				return err
			}
			if SettingsGlobal == nil {
				SettingsGlobal = &Settings{}
			}
			nextLocalProxy := SettingsGlobal.LocalProxy
			nextMultiPlayback := SettingsGlobal.MultiPlaybackEnabled
			previousPreload = SettingsGlobal.StrmPreloadEnabled
			nextPreload = previousPreload
			nextURLCheckEnabled := SettingsGlobal.URLValidityCheckEnabled
			nextURLCheckTimeout := SettingsGlobal.URLValidityCheckTimeoutSeconds
			if snap := committedSettings.Load(); snap != nil {
				nextURLCheckEnabled = snap.Threads.URLValidityCheckEnabled
				nextURLCheckTimeout = snap.Threads.URLValidityCheckTimeoutSeconds
			}
			if nextURLCheckTimeout < 1 {
				nextURLCheckTimeout = DefaultURLValidityCheckTimeoutSeconds
			} else if nextURLCheckTimeout > MaxURLValidityCheckTimeoutSeconds {
				nextURLCheckTimeout = MaxURLValidityCheckTimeoutSeconds
			}

			fields := make(map[string]any, 5)
			if update.LocalProxy != nil {
				nextLocalProxy = *update.LocalProxy
				fields["local_proxy_enabled"] = nextLocalProxy
			}
			if update.MultiPlaybackEnabled != nil {
				nextMultiPlayback = *update.MultiPlaybackEnabled
				fields["multi_playback_enabled"] = nextMultiPlayback
			}
			if update.StrmPreloadEnabled != nil {
				nextPreload = *update.StrmPreloadEnabled
				fields["strm_preload_enabled"] = nextPreload
			}
			if update.URLValidityCheckEnabled != nil {
				nextURLCheckEnabled = *update.URLValidityCheckEnabled
				fields["url_validity_check_enabled"] = nextURLCheckEnabled
			}
			if update.URLValidityCheckTimeoutSeconds != nil {
				nextURLCheckTimeout = *update.URLValidityCheckTimeoutSeconds
				fields["url_validity_check_timeout_seconds"] = nextURLCheckTimeout
			}

			if len(fields) > 0 {
				result := db.Db.WithContext(admitCtx).Model(&Settings{}).Where("id = ?", id).Updates(fields)
				if result.Error != nil {
					return errors.Join(result.Error, admitCtx.Err())
				}
				if result.RowsAffected == 0 {
					return errors.New("没有找到要更新的设置记录")
				}
			}

			SettingsGlobal.ID = id
			SettingsGlobal.LocalProxy = nextLocalProxy
			SettingsGlobal.MultiPlaybackEnabled = nextMultiPlayback
			SettingsGlobal.StrmPreloadEnabled = nextPreload
			SettingsGlobal.URLValidityCheckEnabled = nextURLCheckEnabled
			SettingsGlobal.URLValidityCheckTimeoutSeconds = nextURLCheckTimeout

			nextCommitted := currentSettingsSnapshot()
			nextCommitted.SettingsID = id
			nextCommitted.Threads.URLValidityCheckEnabled = nextURLCheckEnabled
			nextCommitted.Threads.URLValidityCheckTimeoutSeconds = nextURLCheckTimeout
			committedSettings.Store(&nextCommitted)

			snapshot = publishPlaybackSettingsLocked(SettingsGlobal)
			publishCurrentConfigRuntimeSnapshotLocked()

			saved = PlaybackSettingsState{
				LocalProxy:                     nextLocalProxy,
				MultiPlaybackEnabled:           nextMultiPlayback,
				StrmPreloadEnabled:             nextPreload,
				URLValidityCheckEnabled:        nextURLCheckEnabled,
				URLValidityCheckTimeoutSeconds: nextURLCheckTimeout,
			}
			return nil
		})
		return nil, writeErr
	})
	if err != nil {
		return PlaybackSettingsState{}, err
	}
	notifyPlaybackSettingsChanged(snapshot)
	if previousPreload != nextPreload && helpers.AppLogger != nil {
		if nextPreload == 1 {
			helpers.AppLogger.Infof("STRM 预加载已开启")
		} else {
			helpers.AppLogger.Infof("STRM 预加载已关闭")
		}
	}
	return saved, nil
}

// AccessSecuritySettingsUpdate 表示访问与代理安全设置的可选补丁。
type AccessSecuritySettingsUpdate struct {
	TrustedOrigins *[]string
	TrustedProxies *[]string
}

// AccessSecuritySettingsState 表示当前生效的受信任来源与代理网段配置。
type AccessSecuritySettingsState struct {
	TrustedOrigins []string `json:"trusted_origins"`
	TrustedProxies []string `json:"trusted_proxies"`
}

// GetAccessSecuritySettingsState 读取当前生效的访问与代理安全配置。
func GetAccessSecuritySettingsState() AccessSecuritySettingsState {
	sec := configruntime.CurrentAccessSecurity()
	origins := slices.Clone(sec.TrustedOrigins)
	if origins == nil {
		origins = []string{}
	}
	proxies := slices.Clone(sec.TrustedProxyCIDRs)
	if proxies == nil {
		proxies = []string{}
	}
	return AccessSecuritySettingsState{
		TrustedOrigins: origins,
		TrustedProxies: proxies,
	}
}

// SaveAccessSecuritySettings 校验、持久化并热发布受信任来源与受信任反向代理配置。
// 显式传入空切片 []string{} 表示不信任任何代理，绝不回落为默认网段。
func SaveAccessSecuritySettings(ctx context.Context, update AccessSecuritySettingsUpdate) (AccessSecuritySettingsState, error) {
	var encodedOrigins *string
	if update.TrustedOrigins != nil {
		items := *update.TrustedOrigins
		if items == nil {
			items = []string{}
		}
		raw, err := json.Marshal(items)
		if err != nil {
			return AccessSecuritySettingsState{}, err
		}
		s := string(raw)
		encodedOrigins = &s
	}

	var encodedProxies *string
	if update.TrustedProxies != nil {
		items := *update.TrustedProxies
		if items == nil {
			items = []string{}
		}
		if _, err := configruntime.ParseTrustedProxyCIDRs(items); err != nil {
			return AccessSecuritySettingsState{}, err
		}
		raw, err := json.Marshal(items)
		if err != nil {
			return AccessSecuritySettingsState{}, err
		}
		s := string(raw)
		encodedProxies = &s
	}

	_, err := runWithSettingsAdmission(ctx, func(admitCtx context.Context) ([]string, error) {
		writeErr := withSettingsWriteLock(func() error {
			fields := make(map[string]any, 2)
			if encodedOrigins != nil {
				fields["trusted_origins_json"] = *encodedOrigins
			}
			if encodedProxies != nil {
				fields["trusted_proxies_json"] = *encodedProxies
			}
			if len(fields) == 0 {
				return nil
			}
			id, err := resolveSettingsRowIDLocked()
			if err != nil {
				return err
			}
			result := db.Db.WithContext(admitCtx).Model(&Settings{}).Where("id = ?", id).Updates(fields)
			if result.Error != nil {
				return errors.Join(result.Error, admitCtx.Err())
			}
			if result.RowsAffected == 0 {
				return errors.New("没有找到要更新的设置记录")
			}
			if SettingsGlobal == nil {
				SettingsGlobal = &Settings{}
			}
			SettingsGlobal.ID = id
			if encodedOrigins != nil {
				SettingsGlobal.TrustedOriginsJSON = *encodedOrigins
			}
			if encodedProxies != nil {
				SettingsGlobal.TrustedProxiesJSON = *encodedProxies
			}
			publishCurrentConfigRuntimeSnapshotLocked()
			return nil
		})
		return nil, writeErr
	})
	if err != nil {
		return AccessSecuritySettingsState{}, err
	}
	return GetAccessSecuritySettingsState(), nil
}

// AdvancedSettingsUpdate 表示高级系统参数的可选补丁。
type AdvancedSettingsUpdate struct {
	CacheSizeBytes *int
	AuthServer     *string
	NewAuthServer  *string
	BaiduPanAppID  *string
	LogLevel       *string
}

// AdvancedSettingsState 表示当前生效的高级系统参数视图。
type AdvancedSettingsState struct {
	CacheSizeBytes int    `json:"cache_size_bytes"`
	AuthServer     string `json:"auth_server"`
	NewAuthServer  string `json:"new_auth_server"`
	BaiduPanAppID  string `json:"baidupan_app_id"`
	LogLevel       string `json:"log_level"`
}

// GetAdvancedSettingsState 读取当前生效的高级系统参数。
func GetAdvancedSettingsState() AdvancedSettingsState {
	snap := configruntime.Current()
	return AdvancedSettingsState{
		CacheSizeBytes: snap.Advanced.CacheSizeBytes,
		AuthServer:     snap.Advanced.AuthServer,
		NewAuthServer:  snap.Advanced.NewAuthServer,
		BaiduPanAppID:  snap.Advanced.BaiduPanAppID,
		LogLevel:       snap.LogPolicy.Level,
	}
}

// SaveAdvancedSettings 校验、持久化并热应用高级系统参数（含缓存容量热调容与日志等级）。
func SaveAdvancedSettings(ctx context.Context, update AdvancedSettingsUpdate) (AdvancedSettingsState, []string, error) {
	if update.CacheSizeBytes != nil {
		if err := db.ValidateCacheSizeBytes(*update.CacheSizeBytes); err != nil {
			return AdvancedSettingsState{}, nil, err
		}
	}
	if update.LogLevel != nil {
		if _, ok := helpers.ParseLogLevel(*update.LogLevel); !ok {
			return AdvancedSettingsState{}, nil, errors.New("日志等级必须是 debug、info、warn 或 error")
		}
	}

	warnings, err := runWithSettingsAdmission(ctx, func(admitCtx context.Context) ([]string, error) {
		var localWarnings []string
		writeErr := withSettingsWriteLock(func() error {
			fields := make(map[string]any, 5)
			if update.CacheSizeBytes != nil {
				fields["cache_size_bytes"] = *update.CacheSizeBytes
			}
			var nextAuthServer, nextNewAuthServer, nextBaiduPanAppID, nextLogLevel string
			if update.AuthServer != nil {
				nextAuthServer = strings.TrimSpace(*update.AuthServer)
				if nextAuthServer == "" {
					nextAuthServer = helpers.DefaultAuthServer
				}
				fields["auth_server"] = nextAuthServer
			}
			if update.NewAuthServer != nil {
				nextNewAuthServer = strings.TrimSpace(*update.NewAuthServer)
				if nextNewAuthServer == "" {
					nextNewAuthServer = helpers.DefaultNewAuthServer
				}
				fields["new_auth_server"] = nextNewAuthServer
			}
			if update.BaiduPanAppID != nil {
				nextBaiduPanAppID = strings.TrimSpace(*update.BaiduPanAppID)
				if nextBaiduPanAppID == "" {
					nextBaiduPanAppID = helpers.DefaultBaiduPanAppID
				}
				fields["baidupan_app_id"] = nextBaiduPanAppID
			}
			if update.LogLevel != nil {
				nextLogLevel = helpers.NormalizeLogLevel(*update.LogLevel)
				fields["log_level"] = nextLogLevel
			}
			if len(fields) == 0 {
				return nil
			}
			id, err := resolveSettingsRowIDLocked()
			if err != nil {
				return err
			}
			result := db.Db.WithContext(admitCtx).Model(&Settings{}).Where("id = ?", id).Updates(fields)
			if result.Error != nil {
				return errors.Join(result.Error, admitCtx.Err())
			}
			if result.RowsAffected == 0 {
				return errors.New("没有找到要更新的设置记录")
			}
			if SettingsGlobal == nil {
				SettingsGlobal = &Settings{}
			}
			SettingsGlobal.ID = id
			if update.CacheSizeBytes != nil {
				SettingsGlobal.CacheSizeBytes = *update.CacheSizeBytes
			}
			if update.AuthServer != nil {
				SettingsGlobal.AuthServer = nextAuthServer
			}
			if update.NewAuthServer != nil {
				SettingsGlobal.NewAuthServer = nextNewAuthServer
			}
			if update.BaiduPanAppID != nil {
				SettingsGlobal.BaiduPanAppID = nextBaiduPanAppID
			}
			if update.LogLevel != nil {
				SettingsGlobal.LogLevel = nextLogLevel
			}
			publishCurrentConfigRuntimeSnapshotLocked()

			if update.CacheSizeBytes != nil && db.Cache != nil && db.Cache.Available() {
				if resizeErr := db.Cache.Resize(*update.CacheSizeBytes); resizeErr != nil {
					if helpers.AppLogger != nil && helpers.AppLogger.Logger != nil {
						helpers.AppLogger.Warnf("调整内存缓存容量失败（配置已保存，重启后生效）：%v", resizeErr)
					}
					localWarnings = append(localWarnings, "设置已保存，内存缓存热调整失败，重启后生效")
				}
			}
			if update.LogLevel != nil {
				helpers.ApplyRuntimeLogSettings(SettingsGlobal.LogLevel, SettingsGlobal.LogMaxSizeMB, SettingsGlobal.LogMaxBackups, SettingsGlobal.LogMaxAgeDays)
			}
			return nil
		})
		return localWarnings, writeErr
	})
	if err != nil {
		return AdvancedSettingsState{}, nil, err
	}
	return GetAdvancedSettingsState(), warnings, nil
}
