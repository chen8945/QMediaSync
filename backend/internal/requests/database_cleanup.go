package requests

import (
	"qmediasync/internal/validation"
)

// DatabaseCleanupRequest 手动数据库历史清理与空间整理请求。
type DatabaseCleanupRequest struct {
	CleanSyncAndTransfer    bool `json:"clean_sync_and_transfer"`
	CleanMediaServerHistory bool `json:"clean_media_server_history"`
	CleanSessionsAndTemp    bool `json:"clean_sessions_and_temp"`
	CleanScrapeRecords      bool `json:"clean_scrape_records"`
	CleanFailedBackups      bool `json:"clean_failed_backups"`
	CompactDatabase         bool `json:"compact_database"`
}

// Validate 校验至少勾选了一项数据库清理或空间整理操作。
func (r DatabaseCleanupRequest) Validate() error {
	if !r.CleanSyncAndTransfer &&
		!r.CleanMediaServerHistory &&
		!r.CleanSessionsAndTemp &&
		!r.CleanScrapeRecords &&
		!r.CleanFailedBackups &&
		!r.CompactDatabase {
		return validation.New("", "请至少选择一项需要清理或整理的内容")
	}
	return nil
}
