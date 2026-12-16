package syncstrm

import (
	"context"
	"errors"
	"strings"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

// ListStrmTasks 分页查询 STRM 任务列表，支持 status/source/task_type/source_type/request_id 等筛选。
func (s *WebhookService) ListStrmTasks(ctx context.Context, query StrmTaskListQuery) (StrmTaskListResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	page := query.Page
	if page <= 0 {
		page = 1
	}
	pageSize := query.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}

	const resolvedSourceTypeExpr = "COALESCE(NULLIF(sp.source_type, ''), NULLIF(dur.source_type, ''), NULLIF(acc.source_type, ''), '')"
	tx := db.Db.WithContext(ctx).Table("strm_generation_tasks AS t").
		Joins("LEFT JOIN sync_paths AS sp ON sp.id = t.sync_path_id").
		Joins("LEFT JOIN directory_upload_rules AS dur ON dur.id = t.directory_upload_rule_id").
		Joins("LEFT JOIN accounts AS acc ON acc.id = t.account_id")

	if query.ID > 0 {
		tx = tx.Where("t.id = ?", query.ID)
	}
	if query.ParentTaskID > 0 {
		tx = tx.Where("t.parent_task_id = ?", query.ParentTaskID)
	} else if query.ID == 0 && query.UploadTaskID == 0 && strings.TrimSpace(query.RequestID) == "" {
		tx = tx.Where("t.parent_task_id = 0 OR t.parent_task_id IS NULL")
	}
	if query.UploadTaskID > 0 {
		tx = tx.Where("t.upload_task_id = ?", query.UploadTaskID)
	}
	if query.SyncPathID > 0 {
		tx = tx.Where("t.sync_path_id = ?", query.SyncPathID)
	}
	if query.DirectoryUploadRuleID > 0 {
		tx = tx.Where("t.directory_upload_rule_id = ?", query.DirectoryUploadRuleID)
	}
	if reqID := strings.TrimSpace(query.RequestID); reqID != "" {
		var receiptTaskIDs []uint
		if rec, err := models.GetStrmWebhookRequestByRequestID(ctx, reqID); err == nil {
			if rec != nil && rec.ParentTaskId == 0 {
				receiptTaskIDs = rec.GetTaskIDs()
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return StrmTaskListResult{}, err
		}
		if len(receiptTaskIDs) > 0 {
			tx = tx.Where("(t.request_id = ? OR t.id IN ?)", reqID, receiptTaskIDs)
		} else {
			tx = tx.Where("t.request_id = ?", reqID)
		}
	}
	if query.Status != "" {
		tx = tx.Where("t.status = ?", query.Status)
	}
	if query.Source != "" {
		tx = tx.Where("t.source = ?", query.Source)
	}
	if query.TaskType != "" {
		tx = tx.Where("t.task_type = ?", query.TaskType)
	}
	if query.SourceType != "" {
		tx = tx.Where(resolvedSourceTypeExpr+" = ?", query.SourceType)
	}

	var total int64
	if err := tx.Count(&total).Error; err != nil {
		return StrmTaskListResult{}, err
	}

	type taskListRow struct {
		models.StrmGenerationTask
		SyncPathSourceType models.SourceType `gorm:"column:sync_path_source_type"`
	}
	var rows []taskListRow
	if err := tx.Select("t.*, " + resolvedSourceTypeExpr + " AS sync_path_source_type").
		Order("t.id DESC").
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		Scan(&rows).Error; err != nil {
		return StrmTaskListResult{}, err
	}

	items := make([]StrmTaskSummary, 0, len(rows))
	for i := range rows {
		items = append(items, buildStrmTaskSummary(&rows[i].StrmGenerationTask, rows[i].SyncPathSourceType))
	}
	return StrmTaskListResult{
		Items: items,
		Total: total,
	}, nil
}

// GetStrmTaskDetail 读取单条 STRM 任务详情（支持按 ID 或 request_id 查询，以及 include_children 子项汇总）。
func (s *WebhookService) GetStrmTaskDetail(ctx context.Context, taskID uint, opts StrmTaskDetailOptions) (*StrmTaskDetail, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var task *models.StrmGenerationTask
	var err error
	reqID := strings.TrimSpace(opts.RequestID)
	if taskID > 0 {
		task, err = models.GetStrmGenerationTaskByID(taskID)
	} else if reqID != "" {
		task, err = models.GetStrmGenerationTaskByRequestID(ctx, reqID)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return s.getStrmTaskDetailByWebhookRequest(ctx, reqID, opts)
		}
	} else {
		return nil, validation.New("id", "task_id 或 request_id 至少需要提供一个")
	}
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrStrmTaskNotFound
		}
		return nil, err
	}
	if task == nil {
		return nil, ErrStrmTaskNotFound
	}
	return s.buildStrmTaskDetailFromTask(ctx, task, opts)
}

func (s *WebhookService) buildStrmTaskDetailFromTask(ctx context.Context, task *models.StrmGenerationTask, opts StrmTaskDetailOptions) (*StrmTaskDetail, error) {
	sourceType := lookupTaskSourceType(ctx, task)
	detail := &StrmTaskDetail{
		StrmTaskSummary: buildStrmTaskSummary(task, sourceType),
	}
	if task.ParentTaskId > 0 && task.Status == models.StrmGenerationStatusCompleted && detail.RefreshStatus == "pending" {
		if parent, err := models.GetStrmGenerationTaskByID(task.ParentTaskId); err == nil && parent != nil {
			detail.RefreshStatus = projectParentRefreshStatus(detail.RefreshStatus, computeStrmRefreshStatus(parent))
		}
	}

	if opts.IncludeChildren || task.TaskType == models.StrmGenerationTaskTypeBatchFiles || task.TaskType == models.StrmGenerationTaskTypeDirectoryScan {
		children, err := models.GetStrmGenerationTasksByParentID(ctx, task.ID)
		if err != nil {
			return nil, err
		}
		summary := buildStrmTaskChildSummary(children)
		detail.ChildSummary = summary
		if opts.IncludeChildren {
			detail.Children = make([]StrmTaskSummary, 0, len(children))
			for i := range children {
				childSummary := buildStrmTaskSummary(&children[i], sourceType)
				if children[i].Status == models.StrmGenerationStatusCompleted {
					childSummary.RefreshStatus = projectParentRefreshStatus(childSummary.RefreshStatus, detail.RefreshStatus)
				}
				detail.Children = append(detail.Children, childSummary)
			}
		}
	}
	return detail, nil
}

func projectParentRefreshStatus(childStatus, parentStatus string) string {
	if childStatus != "pending" {
		return childStatus
	}
	switch parentStatus {
	case "submitted", "retrying", "skipped":
		return parentStatus
	default:
		return childStatus
	}
}

func (s *WebhookService) getStrmTaskDetailByWebhookRequest(ctx context.Context, reqID string, opts StrmTaskDetailOptions) (*StrmTaskDetail, error) {
	rec, err := models.GetStrmWebhookRequestByRequestID(ctx, reqID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrStrmTaskNotFound
		}
		return nil, err
	}
	if rec == nil {
		return nil, ErrStrmTaskNotFound
	}
	if rec.ParentTaskId > 0 {
		parent, err := models.GetStrmGenerationTaskByID(rec.ParentTaskId)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, ErrStrmTaskNotFound
			}
			return nil, err
		}
		if parent == nil {
			return nil, ErrStrmTaskNotFound
		}
		return s.buildStrmTaskDetailFromTask(ctx, parent, opts)
	}
	tasks, err := models.GetStrmGenerationTasksByIDs(ctx, rec.GetTaskIDs())
	if err != nil {
		return nil, err
	}
	if len(tasks) == 0 {
		return nil, ErrStrmTaskNotFound
	}
	if rec.Scope != "batch" {
		return s.buildStrmTaskDetailFromTask(ctx, &tasks[0], opts)
	}
	return buildStrmTaskDetailFromBatchReceipt(ctx, rec, tasks, opts.IncludeChildren), nil
}

func buildStrmTaskChildSummary(children []models.StrmGenerationTask) *StrmTaskChildSummary {
	summary := &StrmTaskChildSummary{Total: len(children)}
	for i := range children {
		switch children[i].Status {
		case models.StrmGenerationStatusPending:
			summary.Pending++
		case models.StrmGenerationStatusRunning:
			summary.Running++
		case models.StrmGenerationStatusFinalizing:
			summary.Finalizing++
		case models.StrmGenerationStatusCompleted:
			summary.Completed++
		case models.StrmGenerationStatusSkipped:
			summary.Skipped++
		case models.StrmGenerationStatusFailed:
			summary.Failed++
		case models.StrmGenerationStatusCancelled:
			summary.Cancelled++
		}
	}
	return summary
}

func buildStrmTaskDetailFromBatchReceipt(
	ctx context.Context,
	rec *models.StrmWebhookRequest,
	tasks []models.StrmGenerationTask,
	includeChildren bool,
) *StrmTaskDetail {
	sourceType := lookupSourceTypeByRefs(ctx, rec.SyncPathId, rec.DirectoryUploadRuleId, rec.AccountId)
	summary := buildStrmTaskChildSummary(tasks)

	var (
		hasActive             bool
		hasRetrying           bool
		hasPendingParentChild bool
		anyRefSubmitted       bool
		acceptedItems         int
		failedItems           int
		skippedItems          int
		changedItems          int
		newMetaItems          int
		firstError            string
		createdAt             = rec.CreatedAt
		updatedAt             = rec.UpdatedAt
	)
	for i := range tasks {
		t := &tasks[i]
		changedItems += t.ChangedItems
		newMetaItems += t.NewMetaItems
		if rec.CreatedAt == 0 && t.CreatedAt > 0 && (createdAt == 0 || t.CreatedAt < createdAt) {
			createdAt = t.CreatedAt
		}
		if t.UpdatedAt > updatedAt {
			updatedAt = t.UpdatedAt
		}
		if t.RefreshSubmitted {
			anyRefSubmitted = true
		}
		childRefreshStatus := computeStrmRefreshStatus(t)
		if childRefreshStatus == "retrying" {
			hasRetrying = true
		}
		if childRefreshStatus == "pending" && t.ParentTaskId > 0 {
			hasPendingParentChild = true
		}
		switch t.Status {
		case models.StrmGenerationStatusPending,
			models.StrmGenerationStatusRunning,
			models.StrmGenerationStatusFinalizing,
			models.StrmGenerationStatusWaitingChildren:
			hasActive = true
		case models.StrmGenerationStatusCompleted:
			acceptedItems += max(t.AcceptedItems, 1)
		case models.StrmGenerationStatusFailed:
			failedItems += max(t.FailedItems, 1)
			if firstError == "" && strings.TrimSpace(t.LastError) != "" {
				firstError = helpers.RedactSensitiveLog(t.LastError)
			}
		case models.StrmGenerationStatusSkipped:
			skippedItems += max(t.SkippedItems, 1)
		}
	}

	var (
		aggStatus    models.StrmGenerationStatus
		skipReason   string
		errorMessage string
	)
	switch {
	case hasActive || summary.Pending > 0 || summary.Running > 0 || summary.Finalizing > 0:
		aggStatus = models.StrmGenerationStatusWaitingChildren
	case summary.Failed > 0:
		aggStatus = models.StrmGenerationStatusFailed
		errorMessage = firstError
	case summary.Completed == 0 && summary.Skipped == 0 && summary.Cancelled > 0:
		aggStatus = models.StrmGenerationStatusCancelled
		errorMessage = "所有子任务均已取消"
	case summary.Completed == 0 && summary.Skipped > 0:
		aggStatus = models.StrmGenerationStatusSkipped
		skipReason = "所有子项均已跳过"
	default:
		aggStatus = models.StrmGenerationStatusCompleted
	}

	refreshStatus := "not_requested"
	if rec.RefreshEmby {
		switch aggStatus {
		case models.StrmGenerationStatusWaitingChildren:
			if hasRetrying {
				refreshStatus = "retrying"
			} else {
				refreshStatus = "pending"
			}
		case models.StrmGenerationStatusFailed, models.StrmGenerationStatusCancelled, models.StrmGenerationStatusSkipped:
			refreshStatus = "skipped"
		case models.StrmGenerationStatusCompleted:
			if anyRefSubmitted {
				refreshStatus = "submitted"
			} else if changedItems == 0 && newMetaItems == 0 {
				refreshStatus = "no_changes"
			} else if hasPendingParentChild {
				refreshStatus = "pending"
			} else {
				refreshStatus = "skipped"
			}
		default:
			refreshStatus = "pending"
		}
	}

	detail := &StrmTaskDetail{
		StrmTaskSummary: StrmTaskSummary{
			ID:                    0,
			ParentTaskID:          0,
			SyncPathID:            rec.SyncPathId,
			DirectoryUploadRuleID: rec.DirectoryUploadRuleId,
			RequestID:             rec.RequestId,
			Source:                models.StrmGenerationSourceWebhook,
			TaskType:              models.StrmGenerationTaskTypeBatchFiles,
			SourceType:            sourceType,
			Status:                aggStatus,
			SkipReason:            skipReason,
			ErrorMessage:          errorMessage,
			TotalItems:            len(tasks),
			AcceptedItems:         acceptedItems,
			FailedItems:           failedItems,
			SkippedItems:          skippedItems,
			ChangedItems:          changedItems,
			NewMetaItems:          newMetaItems,
			RefreshMediaServers:   rec.RefreshEmby,
			RefreshStatus:         refreshStatus,
			CreatedAt:             createdAt,
			UpdatedAt:             updatedAt,
		},
		ChildSummary: summary,
	}
	if includeChildren {
		detail.Children = make([]StrmTaskSummary, 0, len(tasks))
		for i := range tasks {
			detail.Children = append(detail.Children, buildStrmTaskSummary(&tasks[i], sourceType))
		}
	}
	return detail
}

// CancelStrmTask 取消待执行或正在运行中的 STRM 任务（含活跃父子任务），立即中止运行中上下文。
func (s *WebhookService) CancelStrmTask(ctx context.Context, taskID uint) (*StrmTaskCancelResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var (
		task             *models.StrmGenerationTask
		cancelledIDs     []uint
		alreadyCancelled bool
		err              error
	)
	if s != nil && s.pipeline != nil {
		task, cancelledIDs, alreadyCancelled, err = s.pipeline.CancelTask(ctx, taskID)
	} else {
		task, cancelledIDs, alreadyCancelled, err = CancelStrmGenerationTask(ctx, taskID)
	}
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrStrmTaskNotFound
		}
		return nil, err
	}
	if cancelledIDs == nil {
		cancelledIDs = make([]uint, 0)
	}
	return &StrmTaskCancelResult{
		Task:             buildStrmTaskSummary(task, lookupTaskSourceType(ctx, task)),
		CancelledTaskIDs: cancelledIDs,
		AlreadyCancelled: alreadyCancelled,
	}, nil
}

func ListStrmTasks(ctx context.Context, query StrmTaskListQuery) (StrmTaskListResult, error) {
	return NewWebhookService().ListStrmTasks(ctx, query)
}

func GetStrmTaskDetail(ctx context.Context, taskID uint, opts StrmTaskDetailOptions) (*StrmTaskDetail, error) {
	return NewWebhookService().GetStrmTaskDetail(ctx, taskID, opts)
}

func CancelStrmTask(ctx context.Context, taskID uint) (*StrmTaskCancelResult, error) {
	return NewWebhookService().CancelStrmTask(ctx, taskID)
}

func buildStrmTaskSummary(task *models.StrmGenerationTask, sourceType models.SourceType) StrmTaskSummary {
	if task == nil {
		return StrmTaskSummary{}
	}
	return StrmTaskSummary{
		ID:                    task.ID,
		ParentTaskID:          task.ParentTaskId,
		UploadTaskID:          task.UploadTaskId,
		SyncPathID:            task.SyncPathId,
		DirectoryUploadRuleID: task.DirectoryUploadRuleId,
		RequestID:             task.RequestId,
		Source:                task.Source,
		TaskType:              task.TaskType,
		SourceType:            sourceType,
		Path:                  task.Path,
		FileName:              task.FileName,
		DirectoryPath:         task.DirectoryPath,
		Status:                task.Status,
		SkipReason:            task.SkipReason,
		ErrorMessage:          helpers.RedactSensitiveLog(task.LastError),
		TotalItems:            task.TotalItems,
		AcceptedItems:         task.AcceptedItems,
		FailedItems:           task.FailedItems,
		SkippedItems:          task.SkippedItems,
		ChangedItems:          task.ChangedItems,
		NewMetaItems:          task.NewMetaItems,
		RefreshMediaServers:   task.RefreshEmby,
		RefreshStatus:         computeStrmRefreshStatus(task),
		CreatedAt:             task.CreatedAt,
		UpdatedAt:             task.UpdatedAt,
	}
}

func computeStrmRefreshStatus(task *models.StrmGenerationTask) string {
	if task == nil || !task.RefreshEmby {
		return "not_requested"
	}
	if task.RefreshSubmitted {
		return "submitted"
	}
	if task.Status == models.StrmGenerationStatusFailed || task.Status == models.StrmGenerationStatusCancelled {
		return "skipped"
	}
	if task.Status == models.StrmGenerationStatusSkipped {
		return "skipped"
	}
	if task.Status == models.StrmGenerationStatusFinalizing && task.RetryCount > 0 {
		return "retrying"
	}
	if task.Status == models.StrmGenerationStatusCompleted {
		if task.ChangedItems == 0 && task.NewMetaItems == 0 && len(task.GetRefreshTargets()) == 0 {
			return "no_changes"
		}
		if task.ParentTaskId > 0 {
			return "pending"
		}
		return "skipped"
	}
	return "pending"
}

func lookupTaskSourceType(ctx context.Context, task *models.StrmGenerationTask) models.SourceType {
	if task == nil {
		return ""
	}
	return lookupSourceTypeByRefs(ctx, task.SyncPathId, task.DirectoryUploadRuleId, task.AccountId)
}

func lookupSourceTypeByRefs(ctx context.Context, syncPathID uint, ruleID *uint, accountID uint) models.SourceType {
	if syncPathID > 0 {
		var sp models.SyncPath
		if err := db.Db.WithContext(ctx).Select("source_type").First(&sp, syncPathID).Error; err == nil {
			return sp.SourceType
		}
	}
	if ruleID != nil && *ruleID > 0 {
		var rule models.DirectoryUploadRule
		if err := db.Db.WithContext(ctx).Select("source_type").First(&rule, *ruleID).Error; err == nil {
			return rule.SourceType
		}
	}
	if accountID > 0 {
		var acc models.Account
		if err := db.Db.WithContext(ctx).Select("source_type").First(&acc, accountID).Error; err == nil {
			return acc.SourceType
		}
	}
	return ""
}
