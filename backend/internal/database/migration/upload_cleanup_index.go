package migration

import (
	"gorm.io/gorm"

	"qmediasync/internal/models"
)

const (
	UploadTaskPendingSourceCleanupIndexName   = models.UploadTaskPendingSourceCleanupIndexName
	uploadTaskPendingSourceCleanupIndexName   = UploadTaskPendingSourceCleanupIndexName
	DirectoryUploadProcessedTaskRuleIndexName = models.DirectoryUploadProcessedTaskRuleIndexName
	directoryUploadProcessedTaskRuleIndexName = DirectoryUploadProcessedTaskRuleIndexName
)

// EnsureUploadTaskPendingSourceCleanupIndex 为待清理源文件的上传任务补齐部分索引，不修改已有记录。
// 复合键 (source_cleanup_status, status, id) 让 SQLite（含 ANALYZE 前后）与 PostgreSQL 均可避开
// 全表 idx_status_new，稳定命中部分索引并按 id 升序输出。
func EnsureUploadTaskPendingSourceCleanupIndex(conn *gorm.DB) error {
	if !conn.Migrator().HasTable(&models.DbUploadTask{}) {
		return nil
	}
	return conn.Exec("CREATE INDEX IF NOT EXISTS " + uploadTaskPendingSourceCleanupIndexName +
		" ON upload_tasks (source_cleanup_status, status, id) WHERE " + models.UploadTaskPendingSourceCleanupPredicateSQL).Error
}

// EnsureDirectoryUploadProcessedTaskRuleIndex 为目录监控已处理账本补齐 (upload_task_id, rule_id) 复合索引，不修改已有记录。
func EnsureDirectoryUploadProcessedTaskRuleIndex(conn *gorm.DB) error {
	if !conn.Migrator().HasTable(&models.DirectoryUploadProcessedFile{}) {
		return nil
	}
	return conn.Exec("CREATE INDEX IF NOT EXISTS " + directoryUploadProcessedTaskRuleIndexName +
		" ON directory_upload_processed_files (upload_task_id, rule_id)").Error
}
