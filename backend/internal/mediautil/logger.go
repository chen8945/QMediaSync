package mediautil

import (
	"strconv"
	"sync/atomic"

	"qmediasync/internal/logging"
)

var (
	customLogger   atomic.Pointer[logging.QLogger]
	loggerProvider atomic.Pointer[func() *logging.QLogger]
)

// SetLogger 设置媒体工具包显式日志器；传入 nil 时清除覆盖并回退到日志提供器。
func SetLogger(logger *logging.QLogger) {
	customLogger.Store(logger)
}

// SetLoggerProvider 注册动态日志提供器，用于在初始化阶段接入应用全局日志器。
func SetLoggerProvider(provider func() *logging.QLogger) {
	if provider == nil {
		loggerProvider.Store(nil)
		return
	}
	loggerProvider.Store(&provider)
}

func currentLogger() *logging.QLogger {
	if logger := customLogger.Load(); logger != nil {
		return logger
	}
	if provider := loggerProvider.Load(); provider != nil && *provider != nil {
		return (*provider)()
	}
	return nil
}

func parseYearFromDate(date string) int {
	if len(date) < 4 {
		return 0
	}
	year, err := strconv.Atoi(date[:4])
	if err != nil {
		return 0
	}
	return year
}
