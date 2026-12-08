package models

const (
	EmbySyncModeIdle           = "idle"
	EmbySyncModeFull           = "full"
	EmbySyncModeIncremental    = "incremental"
	EmbySyncModeWebhook        = "webhook"
	EmbySyncModeRefreshLibrary = "refresh_library"
)

// GetEmbyConfig 获取独立的 Emby 配置快照。
func GetEmbyConfig() (*MediaServerConfig, error) {
	return ReadMediaLibraryConfigSnapshot(MediaServerEmby)
}

// GetEmbyConfigFromDB 从数据库读取 Emby 配置快照。
func GetEmbyConfigFromDB() (*MediaServerConfig, error) {
	return ReadMediaLibraryConfigSnapshot(MediaServerEmby)
}

// StartEmbySyncRun 标记 Emby 条目同步任务开始。
func StartEmbySyncRun(mode string, startedAt int64) (bool, error) {
	return StartMediaLibrarySyncRun(MediaServerEmby, mode, startedAt)
}

// FinishEmbySyncRun 标记 Emby 条目同步任务结束。
func FinishEmbySyncRun(mode string, processedCount, finishedAt int64, runErr error) error {
	return FinishMediaLibrarySyncRun(MediaServerEmby, mode, processedCount, finishedAt, runErr)
}

// FinishEmbyIncrementalSyncRun 标记 Emby 增量同步结束并推进游标。
func FinishEmbyIncrementalSyncRun(processedCount, finishedAt, cursorAt int64, runErr error) error {
	return FinishMediaLibraryIncrementalSyncRun(MediaServerEmby, processedCount, finishedAt, cursorAt, runErr)
}

// ResetStaleEmbySyncRunOnStartup 清理媒体库上次未结束的运行标记。
func ResetStaleEmbySyncRunOnStartup() error {
	return ResetStaleMediaLibrarySyncRunOnStartup()
}

// IsEmbySyncRunningInDB 查询 Emby 条目同步运行状态。
func IsEmbySyncRunningInDB() bool {
	return IsMediaLibrarySyncRunningInDB(MediaServerEmby)
}

// NormalizeEmbySyncMode 将空同步模式归一化为空闲状态。
func NormalizeEmbySyncMode(config *MediaServerConfig) {
	if config != nil && config.SyncMode == "" {
		config.SyncMode = EmbySyncModeIdle
	}
}
