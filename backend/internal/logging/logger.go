package logging

import (
	"fmt"
	"io"
	"log"
	"sync"
)

type QLogger struct {
	*log.Logger
	closeOnce sync.Once
	release   func() error
}

// New 包装借用的输出；关闭日志入口不会关闭调用方的 writer。
func New(output io.Writer) *QLogger {
	return &QLogger{Logger: log.New(output, "", log.Ldate|log.Ltime|log.Lmicroseconds)}
}

// Close 等待在途输出结束，禁用后续输出并释放自有文件。
func (q *QLogger) Close() {
	if q == nil {
		return
	}
	q.closeOnce.Do(func() {
		if q.Logger != nil {
			q.Logger.SetOutput(io.Discard)
		}
		if q.release != nil {
			if err := q.release(); err != nil {
				reportError("关闭日志", err)
			}
		}
	})
}
func (q *QLogger) SetLevel(level LogLevel) {
	SetGlobalLogLevel(level)
}

func (q *QLogger) Level() LogLevel {
	return ConfiguredLogLevel()
}

func (q *QLogger) shouldLog(level LogLevel) bool {
	return level >= q.Level()
}

func (q *QLogger) logf(level LogLevel, format string, args ...any) {
	if q == nil || q.Logger == nil || !q.shouldLog(level) {
		return
	}
	q.Logger.Printf("[%s] %s", level.Label(), RedactSensitiveLog(fmt.Sprintf(format, args...)))
}

func (q *QLogger) logfUnfiltered(level LogLevel, format string, args ...any) {
	if q == nil || q.Logger == nil {
		return
	}
	q.Logger.Printf("[%s] %s", level.Label(), RedactSensitiveLog(fmt.Sprintf(format, args...)))
}

func (q *QLogger) log(level LogLevel, message string) {
	if q == nil || q.Logger == nil || !q.shouldLog(level) {
		return
	}
	q.Logger.Println("[" + level.Label() + "] " + RedactSensitiveLog(message))
}

func (q *QLogger) Infof(format string, args ...any) {
	q.logf(LogLevelInfo, format, args...)
}

func (q *QLogger) Info(format string) {
	q.log(LogLevelInfo, format)
}

func (q *QLogger) Debugf(format string, args ...any) {
	q.logf(LogLevelDebug, format, args...)
}

func (q *QLogger) Debug(format string) {
	q.log(LogLevelDebug, format)
}

func (q *QLogger) SensitiveDebugf(format string, args ...any) {
	if q == nil || q.Logger == nil || !q.shouldLog(LogLevelDebug) {
		return
	}
	message := fmt.Sprintf(format, args...)
	if !UnsafeSensitiveLogEnabled() {
		message = RedactSensitiveLog(message)
	}
	q.Logger.Printf("[DEBUG] %s", message)
}

// SensitiveDebugText 对原始正文先脱敏再引用，保留单行、完整的 DEBUG 诊断。
func (q *QLogger) SensitiveDebugText(label, rawText string, secrets ...string) {
	if q == nil || q.Logger == nil || !q.shouldLog(LogLevelDebug) {
		return
	}
	if !UnsafeSensitiveLogEnabled() {
		label = RedactSensitiveLog(label, secrets...)
		rawText = RedactSensitiveLog(rawText, secrets...)
		label = sensitiveLogURLUserinfoRegexp.ReplaceAllString(label, "${1}"+redactedLogValue+"@")
		rawText = sensitiveLogURLUserinfoRegexp.ReplaceAllString(rawText, "${1}"+redactedLogValue+"@")
	}
	q.Logger.Printf("[DEBUG] %s=%q", label, rawText)
}

func (q *QLogger) SensitiveDebug(format string) {
	if q == nil || q.Logger == nil || !q.shouldLog(LogLevelDebug) {
		return
	}
	message := format
	if !UnsafeSensitiveLogEnabled() {
		message = RedactSensitiveLog(message)
	}
	q.Logger.Println("[DEBUG] " + message)
}

func (q *QLogger) Errorf(format string, args ...any) {
	q.logf(LogLevelError, format, args...)
}

func (q *QLogger) Error(format string) {
	q.log(LogLevelError, format)
}

func (q *QLogger) Fatalf(format string, args ...any) {
	if q == nil || q.Logger == nil {
		log.Fatalf("[FATAL] %s", RedactSensitiveLog(fmt.Sprintf(format, args...)))
	}
	q.Logger.Fatalf("[FATAL] %s", RedactSensitiveLog(fmt.Sprintf(format, args...)))
}

func (q *QLogger) Panicf(format string, args ...any) {
	if q == nil || q.Logger == nil {
		log.Panicf("[PANIC] %s", RedactSensitiveLog(fmt.Sprintf(format, args...)))
	}
	q.Logger.Panicf("[PANIC] %s", RedactSensitiveLog(fmt.Sprintf(format, args...)))
}

func (q *QLogger) Warnf(format string, args ...any) {
	q.logf(LogLevelWarn, format, args...)
}

func (q *QLogger) Warn(format string) {
	q.log(LogLevelWarn, format)
}

// RequiredWarnf 输出运行必要的 Warn 日志，忽略当前日志等级过滤。
func (q *QLogger) RequiredWarnf(format string, args ...any) {
	q.logfUnfiltered(LogLevelWarn, format, args...)
}
