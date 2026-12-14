package migration

import (
	"gorm.io/gorm"

	"qmediasync/internal/models"
)

const (
	StrmGenerationQueueIndexName          = "idx_strm_generation_tasks_queue"
	strmGenerationQueueIndexName          = StrmGenerationQueueIndexName
	StrmGenerationActivePathNameIndexName = models.StrmGenerationActivePathNameIndexName
	strmGenerationActivePathNameIndexName = StrmGenerationActivePathNameIndexName
)

// EnsureStrmGenerationQueueIndex 为活跃队列补齐公平排序索引，不修改任务记录。
func EnsureStrmGenerationQueueIndex(conn *gorm.DB) error {
	if !conn.Migrator().HasTable(&models.StrmGenerationTask{}) {
		return nil
	}
	return conn.Exec("CREATE INDEX IF NOT EXISTS " + strmGenerationQueueIndexName +
		" ON strm_generation_tasks ((" + models.StrmGenerationQueueOrder + "), id) WHERE " + models.StrmGenerationQueueActive).Error
}

// EnsureStrmGenerationActivePathIndex 为活跃 STRM 任务按同步目录、路径与文件名去重查询补齐部分索引，不修改任务记录。
func EnsureStrmGenerationActivePathIndex(conn *gorm.DB) error {
	if !conn.Migrator().HasTable(&models.StrmGenerationTask{}) {
		return nil
	}
	return conn.Exec("CREATE INDEX IF NOT EXISTS " + strmGenerationActivePathNameIndexName +
		" ON strm_generation_tasks (sync_path_id, path, file_name) WHERE " + models.StrmGenerationActivePathPredicateSQL).Error
}
