package helpers

import (
	"os"
	"strings"
	"sync"

	"qmediasync/internal/logging"
)

// BootLogLevelEnv 指定仅在启动阶段生效、不回写配置文件的日志等级环境变量。
const BootLogLevelEnv = "QMS_BOOT_LOG_LEVEL"

var logConfigMu sync.RWMutex
var logSaveMu sync.Mutex
var saveLogConfig = SaveConfig

// LogSetting 表示可运行时更新的日志设置。
type LogSetting = logging.Settings

// LogSettingPatch 中省略的轮转字段在保存串行段内合并。
type LogSettingPatch struct {
	Level        LogLevel
	MaxSizeBytes *int64
	MaxBackups   *int
	MaxAgeDays   *int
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
	logConfig.Web = ""
	if logConfig.SyncLogDir == "" {
		logConfig.SyncLogDir = defaultLog.SyncLogDir
	}
	maxSizeBytes := logConfig.MaxSizeBytes
	if maxSizeBytes <= 0 && logConfig.MaxSizeMB > 0 {
		if converted, ok := SafeMultiplyInt64(int64(logConfig.MaxSizeMB), 1024*1024); ok {
			maxSizeBytes = converted
		}
	}
	logConfig.MaxSizeMB = 0
	policy := logging.Normalize(logging.Settings{
		MaxSizeBytes: maxSizeBytes,
		MaxBackups:   logConfig.MaxBackups,
		MaxAgeDays:   logConfig.MaxAgeDays,
	})
	logConfig.MaxSizeBytes = policy.MaxSizeBytes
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
	next.Log.Web = ""
	next.Log.MaxSizeMB = 0
	next.Log.Level = patch.Level.String()
	if patch.MaxSizeBytes != nil {
		next.Log.MaxSizeBytes = *patch.MaxSizeBytes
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
	_, err := UpdateLogSetting(LogSettingPatch{
		Level:        s.Level,
		MaxSizeBytes: &s.MaxSizeBytes,
		MaxBackups:   &s.MaxBackups,
		MaxAgeDays:   &s.MaxAgeDays,
	})
	return err
}

// SaveLogLevel 保留最近提交的轮转参数。
func SaveLogLevel(level LogLevel) error {
	_, err := UpdateLogSetting(LogSettingPatch{Level: level})
	return err
}

// BootLogLevelOverride 解析启动环境变量 QMS_BOOT_LOG_LEVEL 中的有效日志等级覆盖。
func BootLogLevelOverride() (LogLevel, bool) {
	raw := strings.TrimSpace(os.Getenv(BootLogLevelEnv))
	if raw == "" {
		return LogLevelInfo, false
	}
	return ParseLogLevel(raw)
}

// ApplyBootLogLevelOverride 在启动阶段按 QMS_BOOT_LOG_LEVEL 临时覆盖内存日志等级，不回写配置文件。
func ApplyBootLogLevelOverride() bool {
	level, ok := BootLogLevelOverride()
	if !ok {
		return false
	}
	SetGlobalLogLevel(level)
	return true
}

func applyLogSettings(level string, maxSizeBytes int64, maxBackups, maxAgeDays int, respectBootOverride bool) ConfigLog {
	logConfigMu.Lock()
	defer logConfigMu.Unlock()
	next := GlobalConfig.Log
	next.Level = NormalizeLogLevel(level)
	policy := logging.Normalize(logging.Settings{
		MaxSizeBytes: maxSizeBytes,
		MaxBackups:   maxBackups,
		MaxAgeDays:   maxAgeDays,
	})
	next.MaxSizeBytes = policy.MaxSizeBytes
	next.MaxBackups = policy.MaxBackups
	next.MaxAgeDays = policy.MaxAgeDays
	normalizeLogConfig(&next)
	GlobalConfig.Log = next

	published := next
	if respectBootOverride {
		if bootLevel, ok := BootLogLevelOverride(); ok {
			published.Level = bootLevel.String()
		}
	}
	publishLogConfig(published)
	return next
}

// ApplyDBLogSettings 从数据库设置热发布内存日志等级与轮转策略，不写回 config.yaml，
// 同时保持 QMS_BOOT_LOG_LEVEL 启动环境变量的覆盖优先级。
func ApplyDBLogSettings(level string, maxSizeBytes int64, maxBackups, maxAgeDays int) ConfigLog {
	return applyLogSettings(level, maxSizeBytes, maxBackups, maxAgeDays, true)
}

// ApplyRuntimeLogSettings 将运行时显式保存的日志设置立即发布到内存日志引擎，不写回 config.yaml。
func ApplyRuntimeLogSettings(level string, maxSizeBytes int64, maxBackups, maxAgeDays int) ConfigLog {
	return applyLogSettings(level, maxSizeBytes, maxBackups, maxAgeDays, false)
}
