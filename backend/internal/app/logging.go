package app

import (
	"os"
	"path/filepath"
	"strings"

	"qmediasync/internal/helpers"
	"qmediasync/internal/updater/github"
)

func initLogger() {
	logPath := filepath.Join(helpers.ConfigDir, "logs")
	os.MkdirAll(logPath, 0755) // 如果没有 logs 目录则创建
	syncLogPath := filepath.Join(helpers.ConfigDir, helpers.SyncLogDir())
	os.MkdirAll(syncLogPath, 0755) // 如果没有同步任务日志目录则创建
	logConfig := helpers.LogConfigSnapshot()
	helpers.AppLogger = helpers.NewLogger(logConfig.App, true, true)
	helpers.V115Log = helpers.NewLogger(logConfig.V115, false, true)
	helpers.OpenListLog = helpers.NewLogger(logConfig.OpenList, false, true)
	helpers.TMDBLog = helpers.NewLogger(logConfig.TMDB, false, true)
	helpers.BaiduPanLog = helpers.NewLogger(logConfig.BaiduPan, false, true)
	applyBootLogLevelOverrideWithWarn(helpers.AppLogger, logConfig.Level)
	github.SetLogPrintf(func(format string, args ...any) { helpers.AppLogger.Infof(format, args...) })
	helpers.WarnUnsafeSensitiveLogIfEnabled()
}

func applyBootLogLevelOverrideWithWarn(logger *helpers.QLogger, configLevel string) {
	if raw := strings.TrimSpace(os.Getenv(helpers.BootLogLevelEnv)); raw != "" && !helpers.ApplyBootLogLevelOverride() {
		logger.RequiredWarnf("忽略无效的环境变量 %s=%q，继续使用配置日志等级 %s", helpers.BootLogLevelEnv, raw, configLevel)
	}
}
