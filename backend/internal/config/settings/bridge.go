package settings

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"

	"gorm.io/gorm"

	configruntime "qmediasync/internal/config/runtime"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/logging"
	"qmediasync/internal/models"
)

// settingsWriteMu 串行化所有配置表（settings、scrape_settings、backup_configs、media_server_configs 等）
// 的写库与内存快照发布；读路径一律无锁读取原子快照。
var settingsWriteMu sync.RWMutex

func withSettingsWriteLock(fn func() error) error {
	settingsWriteMu.Lock()
	defer settingsWriteMu.Unlock()
	return fn()
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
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

func buildStrmDefaultsSnapshot(strm models.SettingStrm) configruntime.StrmDefaultsSnapshot {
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
		Cron:              cron,
		MinVideoSizeBytes: decoded.MinVideoSizeBytes,
		VideoExts:         slices.Clone(videoExts),
		MetaExts:          slices.Clone(metaExts),
		StrmBaseURL:       decoded.StrmBaseUrl,
		LocalProxy:        decoded.LocalProxy,
		UploadMeta:        decoded.UploadMeta,
		DownloadMeta:      decoded.DownloadMeta,
		DeleteDir:         decoded.DeleteDir,
		AddPath:           decoded.AddPath,
		CheckMetaMtime:    decoded.CheckMetaMtime,
		ExcludeNames:      slices.Clone(decoded.ExcludeNameArr),
		ExcludeNameRegex:  slices.Clone(decoded.ExcludeNameRegexArr),
	}
}

// BuildConfigRuntimeSnapshot 将数据库 Settings 转换为不可变 configruntime 快照。
func BuildConfigRuntimeSnapshot(s models.Settings) configruntime.AppSettingsSnapshot {
	current := configruntime.Current()

	origins, _ := decodeStringSliceJSON(s.TrustedOriginsJSON)
	trustedProxies, hasProxies := decodeStringSliceJSON(s.TrustedProxiesJSON)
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

	normalizedLogLevel := helpers.NormalizeLogLevel(s.LogLevel)
	parsedLogLevel, _ := helpers.ParseLogLevel(normalizedLogLevel)
	logPolicy := logging.Normalize(logging.Settings{
		Level:        parsedLogLevel,
		MaxSizeBytes: s.LogMaxSizeBytes,
		MaxBackups:   s.LogMaxBackups,
		MaxAgeDays:   s.LogMaxAgeDays,
	})

	uploadThreads := s.UploadThreads
	if uploadThreads < 1 || uploadThreads > models.MaxUploadThreads {
		uploadThreads = models.DefaultUploadThreads
	}
	urlTimeout := s.URLValidityCheckTimeoutSeconds
	if urlTimeout < 1 {
		urlTimeout = models.DefaultURLValidityCheckTimeoutSeconds
	} else if urlTimeout > models.MaxURLValidityCheckTimeoutSeconds {
		urlTimeout = models.MaxURLValidityCheckTimeoutSeconds
	}

	baiduPanQPS := s.BaiduPanApiQPS
	if baiduPanQPS <= 0 {
		baiduPanQPS = models.DefaultBaiduPanApiQPS
	}

	return configruntime.AppSettingsSnapshot{
		AccessSecurity: accessSecurity,
		LogPolicy: configruntime.LogPolicySnapshot{
			Level:        normalizedLogLevel,
			MaxSizeBytes: logPolicy.MaxSizeBytes,
			MaxBackups:   logPolicy.MaxBackups,
			MaxAgeDays:   logPolicy.MaxAgeDays,
		},
		StrmDefaults: buildStrmDefaultsSnapshot(s.SettingStrm),
		Playback: configruntime.PlaybackSnapshot{
			Emby302InsecureSkipVerify:      current.Playback.Emby302InsecureSkipVerify,
			Emby302ImagesOriginal:          current.Playback.Emby302ImagesOriginal,
			MultiPlaybackEnabled:           s.MultiPlaybackEnabled == 1,
			StrmPreloadEnabled:             s.StrmPreloadEnabled == 1,
			URLValidityCheckEnabled:        s.URLValidityCheckEnabled == 1,
			URLValidityCheckTimeoutSeconds: urlTimeout,
		},
		Transfer: configruntime.TransferSnapshot{
			DownloadThreads:                   s.DownloadThreads,
			UploadThreads:                     uploadThreads,
			FileDetailThreads:                 s.FileDetailThreads,
			OpenlistQPS:                       s.OpenlistQPS,
			OpenlistRetry:                     s.OpenlistRetry,
			OpenlistRetryDelaySeconds:         s.OpenlistRetryDelaySeconds,
			BaiduPanAPIQPS:                    baiduPanQPS,
			FileListPageSize:                  s.GetFileListPageSize(),
			UploadRapidWaitEnabled:            s.UploadRapidWaitEnabled == 1,
			UploadRapidWaitTimeoutSeconds:     s.UploadRapidWaitTimeoutSeconds,
			UploadRapidWaitIntervalSeconds:    s.UploadRapidWaitIntervalSeconds,
			UploadRapidWaitMaxIntervalSeconds: s.UploadRapidWaitMaxIntervalSeconds,
			UploadRapidWaitMaxAttempts:        s.UploadRapidWaitMaxAttempts,
			UploadRapidWaitMinSize:            s.UploadRapidWaitMinSize,
			UploadRapidWaitForceSize:          s.UploadRapidWaitForceSize,
			UploadRapidWaitSkipUpload:         s.UploadRapidWaitSkipUpload == 1,
		},
		Advanced: configruntime.AdvancedSnapshot{
			OutboundProxyURL: s.HttpProxy,
			GitHubMirrorURL:  s.GithubMirrorURL,
		},
		UpdatePolicy: configruntime.UpdatePolicySnapshot{
			AutoCheckUpdate: s.AutoCheckUpdate,
			AutoUpdate:      s.AutoCheckUpdate && s.AutoUpdate,
			UpdateCheckCron: normalizeUpdateCheckCronOrDefault(s.UpdateCheckCron),
		},
	}
}

func applyEmbyProxyOptionsFromDB(conn *gorm.DB, snap *configruntime.AppSettingsSnapshot) {
	if conn == nil || snap == nil || !conn.Migrator().HasTable(&models.MediaServerConfig{}) {
		return
	}
	var row struct {
		ProxyOptionsJSON string `gorm:"column:proxy_options_json"`
	}
	if err := conn.Model(&models.MediaServerConfig{}).
		Select("proxy_options_json").
		Where("media_server_type = ?", models.MediaServerEmby).
		Take(&row).Error; err != nil {
		return
	}
	opts, err := models.ParseEmbyProxyOptions(row.ProxyOptionsJSON)
	if err != nil {
		return
	}
	snap.Playback.Emby302InsecureSkipVerify = opts.InsecureSkipVerify
	snap.Playback.Emby302ImagesOriginal = opts.ImagesOriginal
}

// PublishSettingsSnapshot 基于给定的 Settings（并同步读取 Emby 代理选项）构建并发布新的 configruntime 快照。
func PublishSettingsSnapshot(s models.Settings) configruntime.AppSettingsSnapshot {
	snap := BuildConfigRuntimeSnapshot(s)
	applyEmbyProxyOptionsFromDB(db.Db, &snap)
	return configruntime.Publish(snap)
}

// PublishConfigRuntimeSnapshot 从当前设置与数据库连接读取媒体服务器代理选项并发布最新 configruntime 快照。
func PublishConfigRuntimeSnapshot(conn *gorm.DB) configruntime.AppSettingsSnapshot {
	if conn == nil {
		conn = db.Db
	}
	var s models.Settings
	if SettingsGlobal != nil && SettingsGlobal.ID != 0 {
		s = *SettingsGlobal
	} else if conn != nil && conn.Migrator().HasTable(&models.Settings{}) {
		if err := conn.Take(&s).Error; err != nil {
			s = models.DefaultV75Settings()
		}
	} else {
		s = models.DefaultV75Settings()
	}
	snap := BuildConfigRuntimeSnapshot(s)
	applyEmbyProxyOptionsFromDB(conn, &snap)
	return configruntime.Publish(snap)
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
	var row models.Settings
	if err := db.Db.Select("id").Take(&row).Error; err != nil {
		return 0, err
	}
	return row.ID, nil
}

// UpdateLogSettingInDB 将日志等级与轮转策略持久化到 settings 表并热发布到日志引擎与 configruntime。
func UpdateLogSettingInDB(ctx context.Context, level string, maxSizeBytes int64, maxBackups, maxAgeDays int) (helpers.ConfigLog, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalizedLevel := helpers.NormalizeLogLevel(level)
	parsedLevel, _ := helpers.ParseLogLevel(normalizedLevel)
	policy := logging.Normalize(logging.Settings{
		Level:        parsedLevel,
		MaxSizeBytes: maxSizeBytes,
		MaxBackups:   maxBackups,
		MaxAgeDays:   maxAgeDays,
	})
	var applied helpers.ConfigLog
	_, err := runWithSettingsAdmission(ctx, func(admitCtx context.Context) ([]string, error) {
		writeErr := withSettingsWriteLock(func() error {
			id, err := resolveSettingsRowIDLocked()
			if err != nil {
				return err
			}
			result := db.Db.WithContext(admitCtx).Model(&models.Settings{}).Where("id = ?", id).Updates(map[string]any{
				"log_level":          normalizedLevel,
				"log_max_size_bytes": policy.MaxSizeBytes,
				"log_max_backups":    policy.MaxBackups,
				"log_max_age_days":   policy.MaxAgeDays,
			})
			if result.Error != nil {
				return errors.Join(result.Error, admitCtx.Err())
			}
			if result.RowsAffected == 0 {
				return errors.New("没有找到要更新的设置记录")
			}
			if SettingsGlobal == nil {
				SettingsGlobal = &models.Settings{}
			}
			SettingsGlobal.ID = id
			SettingsGlobal.LogLevel = normalizedLevel
			SettingsGlobal.LogMaxSizeBytes = policy.MaxSizeBytes
			SettingsGlobal.LogMaxBackups = policy.MaxBackups
			SettingsGlobal.LogMaxAgeDays = policy.MaxAgeDays
			applied = helpers.ApplyRuntimeLogSettings(normalizedLevel, policy.MaxSizeBytes, policy.MaxBackups, policy.MaxAgeDays)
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
				if SettingsGlobal.LogMaxSizeBytes > 0 {
					current.MaxSizeBytes = SettingsGlobal.LogMaxSizeBytes
				}
				if SettingsGlobal.LogMaxBackups > 0 {
					current.MaxBackups = SettingsGlobal.LogMaxBackups
				}
				if SettingsGlobal.LogMaxAgeDays > 0 {
					current.MaxAgeDays = SettingsGlobal.LogMaxAgeDays
				}
			}
			maxSizeBytes := current.MaxSizeBytes
			maxBackups := current.MaxBackups
			maxAgeDays := current.MaxAgeDays
			if patch.MaxSizeBytes != nil {
				maxSizeBytes = *patch.MaxSizeBytes
			}
			if patch.MaxBackups != nil {
				maxBackups = *patch.MaxBackups
			}
			if patch.MaxAgeDays != nil {
				maxAgeDays = *patch.MaxAgeDays
			}
			normalizedLevel := helpers.NormalizeLogLevel(patch.Level.String())
			parsedLevel, _ := helpers.ParseLogLevel(normalizedLevel)
			policy := logging.Normalize(logging.Settings{
				Level:        parsedLevel,
				MaxSizeBytes: maxSizeBytes,
				MaxBackups:   maxBackups,
				MaxAgeDays:   maxAgeDays,
			})
			id, err := resolveSettingsRowIDLocked()
			if err != nil {
				return err
			}
			result := db.Db.WithContext(admitCtx).Model(&models.Settings{}).Where("id = ?", id).Updates(map[string]any{
				"log_level":          normalizedLevel,
				"log_max_size_bytes": policy.MaxSizeBytes,
				"log_max_backups":    policy.MaxBackups,
				"log_max_age_days":   policy.MaxAgeDays,
			})
			if result.Error != nil {
				return errors.Join(result.Error, admitCtx.Err())
			}
			if result.RowsAffected == 0 {
				return errors.New("没有找到要更新的设置记录")
			}
			if SettingsGlobal == nil {
				SettingsGlobal = &models.Settings{}
			}
			SettingsGlobal.ID = id
			SettingsGlobal.LogLevel = normalizedLevel
			SettingsGlobal.LogMaxSizeBytes = policy.MaxSizeBytes
			SettingsGlobal.LogMaxBackups = policy.MaxBackups
			SettingsGlobal.LogMaxAgeDays = policy.MaxAgeDays
			applied = helpers.ApplyRuntimeLogSettings(normalizedLevel, policy.MaxSizeBytes, policy.MaxBackups, policy.MaxAgeDays)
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

func currentStrmDefaultsForModel() models.SettingStrm {
	snap := currentStrmDefaultsForSyncPath()
	return models.SettingStrm{
		LocalProxy:          snap.LocalProxy,
		StrmBaseUrl:         snap.StrmBaseURL,
		Cron:                snap.Cron,
		MinVideoSizeBytes:   snap.MinVideoSizeBytes,
		VideoExtArr:         snap.VideoExts,
		MetaExtArr:          snap.MetaExts,
		ExcludeNameArr:      snap.ExcludeNames,
		ExcludeNameRegexArr: snap.ExcludeNameRegex,
		UploadMeta:          snap.UploadMeta,
		DownloadMeta:        snap.DownloadMeta,
		DeleteDir:           snap.DeleteDir,
		AddPath:             snap.AddPath,
		CheckMetaMtime:      snap.CheckMetaMtime,
	}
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
		timeout = models.DefaultURLValidityCheckTimeoutSeconds
	} else if timeout > models.MaxURLValidityCheckTimeoutSeconds {
		timeout = models.MaxURLValidityCheckTimeoutSeconds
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
func SaveStrmDefaults(ctx context.Context, req models.SettingStrm, localProxy *int) (models.SettingStrm, error) {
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
		return models.SettingStrm{}, errors.New("编码 STRM 设置失败")
	}
	strm = strm.DecodeArr(true)
	if strm == nil {
		return models.SettingStrm{}, errors.New("解码 STRM 设置失败")
	}

	var saved models.SettingStrm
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
			result := db.Db.WithContext(admitCtx).Model(&models.Settings{}).Where("id = ?", id).Updates(updateData)
			if result.Error != nil {
				return errors.Join(result.Error, admitCtx.Err())
			}
			if result.RowsAffected == 0 {
				return errors.New("没有找到要更新的设置记录")
			}
			if SettingsGlobal == nil {
				SettingsGlobal = &models.Settings{}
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
		return models.SettingStrm{}, err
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
				SettingsGlobal = &models.Settings{}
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
				nextURLCheckTimeout = models.DefaultURLValidityCheckTimeoutSeconds
			} else if nextURLCheckTimeout > models.MaxURLValidityCheckTimeoutSeconds {
				nextURLCheckTimeout = models.MaxURLValidityCheckTimeoutSeconds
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
				result := db.Db.WithContext(admitCtx).Model(&models.Settings{}).Where("id = ?", id).Updates(fields)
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
			result := db.Db.WithContext(admitCtx).Model(&models.Settings{}).Where("id = ?", id).Updates(fields)
			if result.Error != nil {
				return errors.Join(result.Error, admitCtx.Err())
			}
			if result.RowsAffected == 0 {
				return errors.New("没有找到要更新的设置记录")
			}
			if SettingsGlobal == nil {
				SettingsGlobal = &models.Settings{}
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

func normalizeUpdateCheckCronOrDefault(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return models.DefaultUpdateCheckCron
	}
	return trimmed
}

// UpdateSettingsUpdate 表示自动检查与自动更新策略的可选补丁。
type UpdateSettingsUpdate struct {
	AutoCheckUpdate *bool
	AutoUpdate      *bool
	UpdateCheckCron *string
}

// UpdateSettingsState 表示当前生效的更新策略配置。
type UpdateSettingsState struct {
	AutoCheckUpdate bool   `json:"auto_check_update"`
	AutoUpdate      bool   `json:"auto_update"`
	UpdateCheckCron string `json:"update_check_cron"`
}

func getUpdateSettingsStateLocked() UpdateSettingsState {
	if SettingsGlobal != nil && SettingsGlobal.ID != 0 {
		return UpdateSettingsState{
			AutoCheckUpdate: SettingsGlobal.AutoCheckUpdate,
			AutoUpdate:      SettingsGlobal.AutoCheckUpdate && SettingsGlobal.AutoUpdate,
			UpdateCheckCron: normalizeUpdateCheckCronOrDefault(SettingsGlobal.UpdateCheckCron),
		}
	}
	return UpdateSettingsState{
		AutoCheckUpdate: true,
		AutoUpdate:      false,
		UpdateCheckCron: models.DefaultUpdateCheckCron,
	}
}

// GetUpdateSettingsState 无锁读取当前生效的自动检查更新与自动更新配置。
func GetUpdateSettingsState() UpdateSettingsState {
	if snap := configruntime.Current(); snap.Generation > 0 {
		return UpdateSettingsState{
			AutoCheckUpdate: snap.UpdatePolicy.AutoCheckUpdate,
			AutoUpdate:      snap.UpdatePolicy.AutoCheckUpdate && snap.UpdatePolicy.AutoUpdate,
			UpdateCheckCron: normalizeUpdateCheckCronOrDefault(snap.UpdatePolicy.UpdateCheckCron),
		}
	}
	settingsWriteMu.RLock()
	defer settingsWriteMu.RUnlock()
	return getUpdateSettingsStateLocked()
}

// SaveUpdateSettings 在统一设置写锁内持久化更新策略并热发布到运行时快照。
func SaveUpdateSettings(ctx context.Context, update UpdateSettingsUpdate) (UpdateSettingsState, error) {
	if update.UpdateCheckCron != nil && strings.TrimSpace(*update.UpdateCheckCron) == "" {
		return UpdateSettingsState{}, errors.New("检查更新定时表达式不能为空")
	}

	var saved UpdateSettingsState
	_, err := runWithSettingsAdmission(ctx, func(admitCtx context.Context) ([]string, error) {
		writeErr := withSettingsWriteLock(func() error {
			id, err := resolveSettingsRowIDLocked()
			if err != nil {
				return err
			}
			current := getUpdateSettingsStateLocked()

			nextAutoCheck := current.AutoCheckUpdate
			if update.AutoCheckUpdate != nil {
				nextAutoCheck = *update.AutoCheckUpdate
			}
			nextAutoUpdate := current.AutoUpdate
			if update.AutoUpdate != nil {
				nextAutoUpdate = *update.AutoUpdate
			}
			if !nextAutoCheck {
				nextAutoUpdate = false
			}
			nextCron := current.UpdateCheckCron
			if update.UpdateCheckCron != nil {
				nextCron = strings.TrimSpace(*update.UpdateCheckCron)
			}
			if nextCron == "" {
				nextCron = models.DefaultUpdateCheckCron
			}

			fields := map[string]any{
				"auto_check_update": nextAutoCheck,
				"auto_update":       nextAutoUpdate,
				"update_check_cron": nextCron,
			}
			result := db.Db.WithContext(admitCtx).Model(&models.Settings{}).Where("id = ?", id).Updates(fields)
			if result.Error != nil {
				return errors.Join(result.Error, admitCtx.Err())
			}
			if result.RowsAffected == 0 {
				return errors.New("没有找到要更新的设置记录")
			}
			if SettingsGlobal == nil {
				SettingsGlobal = &models.Settings{}
			}
			SettingsGlobal.ID = id
			SettingsGlobal.AutoCheckUpdate = nextAutoCheck
			SettingsGlobal.AutoUpdate = nextAutoUpdate
			SettingsGlobal.UpdateCheckCron = nextCron
			publishCurrentConfigRuntimeSnapshotLocked()

			saved = UpdateSettingsState{
				AutoCheckUpdate: nextAutoCheck,
				AutoUpdate:      nextAutoUpdate,
				UpdateCheckCron: nextCron,
			}
			return nil
		})
		return nil, writeErr
	})
	if err != nil {
		return UpdateSettingsState{}, err
	}
	return saved, nil
}
