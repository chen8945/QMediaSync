package transfer

import "qmediasync/internal/models"

// QueueStatusSnapshot 复用 models 中的统一队列状态统计结构，保证 HTTP 响应契约一致。
type QueueStatusSnapshot = models.QueueStatusSnapshot

// GetDownloadQueueStatusSnapshot 获取全局下载队列运行态与任务统计快照。
func GetDownloadQueueStatusSnapshot() QueueStatusSnapshot {
	running := DefaultDownloadQueue != nil && DefaultDownloadQueue.IsRunning()
	return models.QueryDownloadQueueStatusSnapshot(running)
}

// GetUploadQueueStatusSnapshot 获取全局上传队列运行态与任务统计快照。
func GetUploadQueueStatusSnapshot() QueueStatusSnapshot {
	running := DefaultUploadQueue != nil && DefaultUploadQueue.IsRunning()
	return models.QueryUploadQueueStatusSnapshot(running)
}
