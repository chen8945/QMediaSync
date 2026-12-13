package logging

import (
	"strings"
	"sync/atomic"
)

type LogLevel int32

const (
	LogLevelDebug LogLevel = -1
	LogLevelInfo  LogLevel = 0
	LogLevelWarn  LogLevel = 1
	LogLevelError LogLevel = 2
)
const (
	MinMaxSizeBytes     int64 = 1 * 1024 * 1024
	DefaultMaxSizeBytes int64 = 10 * 1024 * 1024
	MaxMaxSizeBytes     int64 = 1024 * 1024 * 1024
	DefaultMaxBackups         = 15
	DefaultMaxAgeDays         = 7
)

// Settings 是一次发布的完整运行设置。
type Settings struct {
	Level        LogLevel
	MaxSizeBytes int64
	MaxBackups   int
	MaxAgeDays   int
}

var settings atomic.Pointer[Settings]

func init() { Publish(Settings{}) }

// Normalize 仅归一配置文件值；HTTP 输入仍由请求层校验。
func Normalize(s Settings) Settings {
	if s.Level < LogLevelDebug || s.Level > LogLevelError {
		s.Level = LogLevelInfo
	}
	if s.MaxSizeBytes < MinMaxSizeBytes || s.MaxSizeBytes > MaxMaxSizeBytes {
		s.MaxSizeBytes = DefaultMaxSizeBytes
	}
	if s.MaxBackups < 1 || s.MaxBackups > 100 {
		s.MaxBackups = DefaultMaxBackups
	}
	if s.MaxAgeDays < 1 || s.MaxAgeDays > 365 {
		s.MaxAgeDays = DefaultMaxAgeDays
	}
	return s
}

// Snapshot 无锁读取完整设置。
func Snapshot() Settings { return *settings.Load() }

// Publish 发布完整设置，不替换文件或创建后台任务。
func Publish(s Settings)           { s = Normalize(s); settings.Store(&s) }
func ConfiguredLogLevel() LogLevel { return Snapshot().Level }
func SetGlobalLogLevel(level LogLevel) {
	for {
		old := settings.Load()
		next := *old
		next.Level = level
		if settings.CompareAndSwap(old, &next) {
			return
		}
	}
}
func (l LogLevel) String() string {
	switch l {
	case LogLevelDebug:
		return "debug"
	case LogLevelWarn:
		return "warn"
	case LogLevelError:
		return "error"
	default:
		return "info"
	}
}

func (l LogLevel) Label() string {
	return strings.ToUpper(l.String())
}

// ParseLogLevel 将配置或接口中的日志等级转换为内部枚举。
func ParseLogLevel(value string) (LogLevel, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "debug":
		return LogLevelDebug, true
	case "info":
		return LogLevelInfo, true
	case "warn", "warning":
		return LogLevelWarn, true
	case "error", "err":
		return LogLevelError, true
	default:
		return LogLevelInfo, false
	}
}

// NormalizeLogLevel 返回可写入配置文件的规范日志等级。
func NormalizeLogLevel(value string) string {
	level, ok := ParseLogLevel(value)
	if !ok {
		return LogLevelInfo.String()
	}
	return level.String()
}

// LogLevelNames 返回前后端共用的日志等级顺序。
func LogLevelNames() []string {
	return []string{
		LogLevelDebug.String(),
		LogLevelInfo.String(),
		LogLevelWarn.String(),
		LogLevelError.String(),
	}
}
