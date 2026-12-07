package models

// GetJellyfinConfig 获取独立的 Jellyfin 配置快照。
func GetJellyfinConfig() (*MediaServerConfig, error) {
	return ReadMediaLibraryConfigSnapshot(MediaServerJellyfin)
}

// GetJellyfinConfigFromDB 从数据库读取 Jellyfin 配置快照。
func GetJellyfinConfigFromDB() (*MediaServerConfig, error) {
	return ReadMediaLibraryConfigSnapshot(MediaServerJellyfin)
}

// StartJellyfinSyncRun 标记 Jellyfin 条目同步任务开始。
func StartJellyfinSyncRun(mode string, startedAt int64) (bool, error) {
	return StartMediaLibrarySyncRun(MediaServerJellyfin, mode, startedAt)
}

// FinishJellyfinSyncRun 标记 Jellyfin 条目同步任务结束。
func FinishJellyfinSyncRun(mode string, processedCount, finishedAt int64, runErr error) error {
	return FinishMediaLibrarySyncRun(MediaServerJellyfin, mode, processedCount, finishedAt, runErr)
}

// FinishJellyfinIncrementalSyncRun 标记 Jellyfin 增量同步结束并推进游标。
func FinishJellyfinIncrementalSyncRun(processedCount, finishedAt, cursorAt int64, runErr error) error {
	return FinishMediaLibraryIncrementalSyncRun(MediaServerJellyfin, processedCount, finishedAt, cursorAt, runErr)
}

// IsJellyfinSyncRunningInDB 查询 Jellyfin 条目同步运行状态。
func IsJellyfinSyncRunningInDB() bool {
	return IsMediaLibrarySyncRunningInDB(MediaServerJellyfin)
}
