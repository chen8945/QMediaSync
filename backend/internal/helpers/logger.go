package helpers

import (
	"io"
	"os"
	"path/filepath"

	"qmediasync/internal/logging"
)

type QLogger = logging.QLogger
type LogLevel = logging.LogLevel

const (
	UnsafeSensitiveLogEnv = logging.UnsafeSensitiveLogEnv
	SensitiveLogMask      = logging.SensitiveLogMask
	LogLevelDebug         = logging.LogLevelDebug
	LogLevelInfo          = logging.LogLevelInfo
	LogLevelWarn          = logging.LogLevelWarn
	LogLevelError         = logging.LogLevelError
)

var (
	AppLogger                 *QLogger
	V115Log                   *QLogger
	OpenListLog               *QLogger
	BaiduPanLog               *QLogger
	TMDBLog                   *QLogger
	LogRuntime                = logging.NewRuntime()
	RedactSensitiveLog        = logging.RedactSensitiveLog
	SafeLogText               = logging.SafeLogText
	WithLogSecrets            = logging.WithLogSecrets
	SafeLogError              = logging.SafeLogError
	UnsafeSensitiveLogEnabled = logging.UnsafeSensitiveLogEnabled
	ParseLogLevel             = logging.ParseLogLevel
	NormalizeLogLevel         = logging.NormalizeLogLevel
	LogLevelNames             = logging.LogLevelNames
	ConfiguredLogLevel        = logging.ConfiguredLogLevel
	SetGlobalLogLevel         = logging.SetGlobalLogLevel
)

// WarnUnsafeSensitiveLogIfEnabled 在启用 unsafe 敏感日志时输出显式风险提示。
func WarnUnsafeSensitiveLogIfEnabled() {
	if AppLogger != nil && UnsafeSensitiveLogEnabled() {
		AppLogger.RequiredWarnf("%s 已启用，敏感 Debug 日志可能包含 API Key、Token、Cookie 或密码，请勿分享日志文件", UnsafeSensitiveLogEnv)
	}
}

// LogPlaybackCacheHit 只记录已使用的缓存结果，不回显签名地址或推断缓存来源。
func LogPlaybackCacheHit(entry, cache, rawURL, ua string) {
	if name := URLFileName(rawURL); name != "" {
		AppLogger.Infof("播放请求命中缓存：入口=%s，缓存=%s，文件=%q，UA=%q", entry, cache, name, ua)
		return
	}
	AppLogger.Infof("播放请求命中缓存：入口=%s，缓存=%s，UA=%q", entry, cache, ua)
}

// ApplyGlobalLogRotationConfig 发布全局设置并唤醒维护，不重建 writer。
func ApplyGlobalLogRotationConfig() { publishLogConfig(LogConfigSnapshot()) }
func publishLogConfig(c ConfigLog) {
	level, _ := ParseLogLevel(c.Level)
	logging.Publish(logging.Settings{
		Level:        level,
		MaxSizeBytes: c.MaxSizeBytes,
		MaxBackups:   c.MaxBackups,
		MaxAgeDays:   c.MaxAgeDays,
	})
	LogRuntime.Notify()
}
func NewLogger(name string, console, rotate bool) *QLogger {
	var output io.Writer
	if console && !IsFnOS {
		output = os.Stdout
	}
	if rotate {
		ApplyGlobalLogRotationConfig()
	}
	return LogRuntime.NewLogger(filepath.Join(ConfigDir, name), output, rotate)
}
func CloseLogger() {
	LogRuntime.Stop()
	for _, logger := range []*QLogger{AppLogger, V115Log, OpenListLog, TMDBLog, BaiduPanLog} {
		logger.Close()
	}
}
