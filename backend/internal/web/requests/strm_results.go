package requests

import (
	"strings"

	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

// StrmResultsRequest 查询 STRM 任务列表（GET /api/strm/tasks）。
type StrmResultsRequest struct {
	Page                  int    `form:"page"`
	PageSize              int    `form:"page_size"`
	ID                    uint   `form:"id"`
	ParentTaskID          uint   `form:"parent_task_id"`
	UploadTaskID          uint   `form:"upload_task_id"`
	SyncPathID            uint   `form:"sync_path_id"`
	DirectoryUploadRuleID uint   `form:"directory_upload_rule_id"`
	RequestID             string `form:"request_id"`
	Status                string `form:"status"`
	Source                string `form:"source"`
	TaskType              string `form:"task_type"`
	SourceType            string `form:"source_type"`
}

// Validate 校验并补充默认分页与枚举筛选参数。
func (r *StrmResultsRequest) Validate() error {
	if r.Page == 0 {
		r.Page = 1
	}
	if r.PageSize == 0 {
		r.PageSize = 20
	}
	if r.Page < 1 || r.Page > 1000000 {
		return validation.New("page", "必须在 1 到 1000000 之间")
	}
	if r.PageSize < 1 || r.PageSize > 100 {
		return validation.New("page_size", "必须在 1 到 100 之间")
	}
	for _, item := range []struct {
		field string
		value uint
	}{
		{field: "id", value: r.ID},
		{field: "parent_task_id", value: r.ParentTaskID},
		{field: "upload_task_id", value: r.UploadTaskID},
		{field: "sync_path_id", value: r.SyncPathID},
		{field: "directory_upload_rule_id", value: r.DirectoryUploadRuleID},
	} {
		if err := validation.OptionalID(item.field, item.value); err != nil {
			return err
		}
	}
	r.RequestID = strings.TrimSpace(r.RequestID)
	if len(r.RequestID) > 128 {
		return validation.New("request_id", "长度不能超过 128 个字符")
	}
	r.Status = strings.ToLower(strings.TrimSpace(r.Status))
	if r.Status != "" {
		switch models.StrmGenerationStatus(r.Status) {
		case models.StrmGenerationStatusPending,
			models.StrmGenerationStatusRunning,
			models.StrmGenerationStatusFinalizing,
			models.StrmGenerationStatusWaitingChildren,
			models.StrmGenerationStatusCompleted,
			models.StrmGenerationStatusSkipped,
			models.StrmGenerationStatusFailed,
			models.StrmGenerationStatusCancelled:
		default:
			return validation.New("status", "不支持的任务状态")
		}
	}
	r.Source = strings.ToLower(strings.TrimSpace(r.Source))
	if r.Source != "" {
		switch models.StrmGenerationSource(r.Source) {
		case models.StrmGenerationSourceUploadCompleted,
			models.StrmGenerationSourceWebhook,
			models.StrmGenerationSourceRemoteExists,
			models.StrmGenerationSourceScrape,
			models.StrmGenerationSourceManual:
		default:
			return validation.New("source", "不支持的任务来源")
		}
	}
	r.TaskType = strings.ToLower(strings.TrimSpace(r.TaskType))
	if r.TaskType != "" {
		switch models.StrmGenerationTaskType(r.TaskType) {
		case models.StrmGenerationTaskTypeFile,
			models.StrmGenerationTaskTypeFileDelete,
			models.StrmGenerationTaskTypeBatchFiles,
			models.StrmGenerationTaskTypeDirectoryScan:
		default:
			return validation.New("task_type", "不支持的任务类型")
		}
	}
	r.SourceType = strings.ToLower(strings.TrimSpace(r.SourceType))
	if r.SourceType != "" {
		if err := validateOptionalWebhookSourceType(models.SourceType(r.SourceType)); err != nil {
			return err
		}
	}
	return nil
}
