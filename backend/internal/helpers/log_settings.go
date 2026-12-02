package helpers

import (
	"sync"

	"qmediasync/internal/logging"
)

var logConfigMu sync.RWMutex
var logSaveMu sync.Mutex
var saveLogConfig = SaveConfig

// LogSetting 表示可运行时更新的日志设置。
type LogSetting = logging.Settings

// LogSettingPatch 中省略的轮转字段在保存串行段内合并。
type LogSettingPatch struct {
	Level                             LogLevel
	MaxSizeMB, MaxBackups, MaxAgeDays *int
}

// LogConfigSnapshot 返回已提交配置，不等待编码或磁盘写入。
func LogConfigSnapshot() ConfigLog {
	logConfigMu.RLock()
	defer logConfigMu.RUnlock()
	return GlobalConfig.Log
}
func normalizeLogConfig(logConfig *ConfigLog) {
	defaultLog := MakeDefaultConfig().Log
	logConfig.Level = NormalizeLogLevel(logConfig.Level)
	if logConfig.App == "" {
		if logConfig.File != "" {
			logConfig.App = logConfig.File
		} else {
			logConfig.App = defaultLog.App
		}
	}
	logConfig.File = ""
	if logConfig.V115 == "" {
		logConfig.V115 = defaultLog.V115
	}
	if logConfig.OpenList == "" {
		logConfig.OpenList = defaultLog.OpenList
	}
	if logConfig.TMDB == "" {
		logConfig.TMDB = defaultLog.TMDB
	}
	if logConfig.BaiduPan == "" {
		logConfig.BaiduPan = defaultLog.BaiduPan
	}
	if logConfig.Web == "" {
		logConfig.Web = defaultLog.Web
	}
	if logConfig.SyncLogDir == "" {
		logConfig.SyncLogDir = defaultLog.SyncLogDir
	}
	policy := logging.Normalize(logging.Settings{MaxSizeMB: logConfig.MaxSizeMB, MaxBackups: logConfig.MaxBackups, MaxAgeDays: logConfig.MaxAgeDays})
	logConfig.MaxSizeMB = policy.MaxSizeMB
	logConfig.MaxBackups = policy.MaxBackups
	logConfig.MaxAgeDays = policy.MaxAgeDays
}

// UpdateLogSetting 保存设置并返回本次提交的快照；落盘失败不会发布。
func UpdateLogSetting(patch LogSettingPatch) (ConfigLog, error) {
	logSaveMu.Lock()
	defer logSaveMu.Unlock()
	logConfigMu.RLock()
	next := GlobalConfig
	logConfigMu.RUnlock()
	next.Log.File = ""
	next.Log.Level = patch.Level.String()
	if patch.MaxSizeMB != nil {
		next.Log.MaxSizeMB = *patch.MaxSizeMB
	}
	if patch.MaxBackups != nil {
		next.Log.MaxBackups = *patch.MaxBackups
	}
	if patch.MaxAgeDays != nil {
		next.Log.MaxAgeDays = *patch.MaxAgeDays
	}
	normalizeLogConfig(&next.Log)
	if err := saveLogConfig(&next); err != nil {
		return ConfigLog{}, err
	}
	logConfigMu.Lock()
	GlobalConfig.Log = next.Log
	publishLogConfig(next.Log)
	logConfigMu.Unlock()
	return next.Log, nil
}

// SaveLogSetting 保存完整设置。
func SaveLogSetting(s LogSetting) error {
	_, err := UpdateLogSetting(LogSettingPatch{Level: s.Level, MaxSizeMB: &s.MaxSizeMB, MaxBackups: &s.MaxBackups, MaxAgeDays: &s.MaxAgeDays})
	return err
}

// SaveLogLevel 保留最近提交的轮转参数。
func SaveLogLevel(level LogLevel) error {
	_, err := UpdateLogSetting(LogSettingPatch{Level: level})
	return err
}
