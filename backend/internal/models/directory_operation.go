package models

import (
	"crypto/rand"
	"encoding/json"

	"gorm.io/gorm"
)

// DirectoryOperation 保存目录操作的待办及最终结果，页面离开后仍可继续执行。
type DirectoryOperation struct {
	BaseModel
	Kind        string `json:"kind" gorm:"size:40"`
	ResourceKey string `json:"-" gorm:"size:128;index"`
	TargetID    uint   `json:"target_id"`
	KeyHash     string `json:"-" gorm:"size:64;uniqueIndex"`
	Status      string `json:"status" gorm:"size:20;index:idx_directory_operation_pending,priority:1"`
	Payload     string `json:"-" gorm:"type:text"`
	Committed   bool   `json:"-"`
	ResultJSON  string `json:"-" gorm:"type:text"`
}

// Checkpoint 将已提交结果与业务写入放在同一事务，恢复时只需重新应用运行配置。
func (operation *DirectoryOperation) Checkpoint(tx *gorm.DB, result any) error {
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return tx.Model(&DirectoryOperation{}).Where("id = ?", operation.ID).
		Updates(map[string]any{"committed": true, "result_json": string(encoded)}).Error
}

// 运行配置应用与业务操作分开保存，可按服务合并并在失败后重试。
const (
	ApplySyncCron        = "apply_sync_cron"
	ApplyScrapeCron      = "apply_scrape_cron"
	ApplyDirectoryUpload = "apply_directory_upload"
)

// EnqueueDirectoryApplications 在业务事务内登记运行配置应用。
func EnqueueDirectoryApplications(tx *gorm.DB, kinds ...string) error {
	for _, kind := range kinds {
		operation := DirectoryOperation{Kind: kind, ResourceKey: kind, KeyHash: rand.Text(), Status: "pending", Committed: true}
		if err := tx.Create(&operation).Error; err != nil {
			return err
		}
	}
	return nil
}
