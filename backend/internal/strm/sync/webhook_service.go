package syncstrm

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

const (
	// MaxWebhookBatchSize 是批量 STRM Webhook 单次允许提交的最大文件数硬上限。
	MaxWebhookBatchSize = 200

	// WebhookFileActionUpsert 表示生成或更新 STRM 文件。
	WebhookFileActionUpsert = "upsert"
	// WebhookFileActionDelete 表示删除本地 STRM 文件及绑定记录。
	WebhookFileActionDelete = "delete"

	webhookBatchTxMaxAttempts = 4
	webhookBatchTxRetryDelay  = 10 * time.Millisecond

	webhookBatchSnapshotVersion = 1
)

type webhookBatchIdempotencySnapshot struct {
	Version     int             `json:"v"`
	ContentHash string          `json:"content_hash"`
	TaskIDByKey map[string]uint `json:"task_id_by_key"`
}

// Webhook / 任务查询领域哨兵错误。
var (
	ErrStrmTaskNotFound       = errors.New("STRM 任务不存在")
	ErrStrmTaskNotCancellable = models.ErrStrmGenerationTaskNotCancellable
	ErrIdempotencyKeyConflict = errors.New("Idempotency-Key 已被不同参数的活跃任务使用")
)

// WebhookBatchAllRejectedError 表示批量请求所有条目均被校验拒绝，附带逐项失败结果供控制器返回 422/400。
type WebhookBatchAllRejectedError struct {
	Result WebhookSubmitResult
}

func (e *WebhookBatchAllRejectedError) Error() string {
	return "批量 STRM 请求全部条目均未通过校验"
}

// WebhookFileItem 描述单个待处理文件条目。
// RemotePath、Path 和 FileName 严格保留 115 原始空格，不做 TrimSpace。
type WebhookFileItem struct {
	Action               string `json:"action,omitempty"`
	RemotePath           string `json:"remote_path,omitempty"`
	Path                 string `json:"path,omitempty"`
	FileName             string `json:"file_name,omitempty"`
	FileID               string `json:"file_id,omitempty"`
	PickCode             string `json:"pick_code,omitempty"`
	ParentID             string `json:"parent_id,omitempty"`
	FileSize             int64  `json:"file_size,omitempty"`
	Sha1                 string `json:"sha1,omitempty"`
	Mtime                int64  `json:"mtime,omitempty"`
	LocalPath            string `json:"local_path,omitempty"`
	ItemDownloadMeta     *bool  `json:"download_meta,omitempty"`
	ItemRefreshMediaFlag *bool  `json:"refresh_media_servers,omitempty"`
}

// WebhookFileRequest 是单文件 STRM Webhook 请求（POST /api/strm/webhook/files）。
type WebhookFileRequest struct {
	SyncPathID            uint              `json:"sync_path_id,omitempty"`
	DirectoryUploadRuleID *uint             `json:"directory_upload_rule_id,omitempty"`
	SourceType            models.SourceType `json:"source_type,omitempty"`
	AccountID             uint              `json:"account_id,omitempty"`
	DownloadMeta          bool              `json:"download_meta,omitempty"`
	RefreshMediaServers   bool              `json:"refresh_media_servers,omitempty"`
	IdempotencyKey        string            `json:"-"`
	WebhookFileItem
}

// WebhookFileBatchRequest 是批量文件 STRM Webhook 请求（POST /api/strm/webhook/files/batch）。
type WebhookFileBatchRequest struct {
	SyncPathID          uint              `json:"sync_path_id,omitempty"`
	SourceType          models.SourceType `json:"source_type,omitempty"`
	AccountID           uint              `json:"account_id,omitempty"`
	Action              string            `json:"action,omitempty"`
	DownloadMeta        bool              `json:"download_meta,omitempty"`
	RefreshMediaServers bool              `json:"refresh_media_servers,omitempty"`
	LocalPath           string            `json:"local_path,omitempty"`
	IdempotencyKey      string            `json:"-"`
	Items               []WebhookFileItem `json:"items"`
}

// WebhookDirectoryRequest 是目录触发 STRM Webhook 请求（POST /api/strm/webhook/directories）。
type WebhookDirectoryRequest struct {
	SyncPathID          uint              `json:"sync_path_id,omitempty"`
	SourceType          models.SourceType `json:"source_type,omitempty"`
	AccountID           uint              `json:"account_id,omitempty"`
	DirectoryID         string            `json:"directory_id,omitempty"`
	DirectoryPath       string            `json:"directory_path,omitempty"`
	RemotePath          string            `json:"remote_path,omitempty"`
	DownloadMeta        bool              `json:"download_meta,omitempty"`
	RefreshMediaServers bool              `json:"refresh_media_servers,omitempty"`
	LocalPath           string            `json:"local_path,omitempty"`
	IdempotencyKey      string            `json:"-"`
}

// WebhookItemResult 描述单条 Webhook 条目的入队/复用/拒绝结果。
type WebhookItemResult struct {
	Index    int    `json:"index"`
	Accepted bool   `json:"accepted"`
	Reused   bool   `json:"reused,omitempty"`
	TaskID   uint   `json:"task_id,omitempty"`
	Error    string `json:"error,omitempty"`
}

// WebhookSubmitResult 是 Webhook 提交的标准业务响应体。
type WebhookSubmitResult struct {
	RequestID     string              `json:"request_id"`
	ParentTaskID  uint                `json:"parent_task_id,omitempty"`
	TaskIDs       []uint              `json:"task_ids"`
	AcceptedCount int                 `json:"accepted_count"`
	ReusedCount   int                 `json:"reused_count"`
	FailedCount   int                 `json:"failed_count"`
	Results       []WebhookItemResult `json:"results"`
}

// StrmTaskListQuery 是 GET /api/strm/tasks 的查询条件。
type StrmTaskListQuery struct {
	Page                  int                           `json:"page"`
	PageSize              int                           `json:"page_size"`
	ID                    uint                          `json:"id"`
	ParentTaskID          uint                          `json:"parent_task_id"`
	UploadTaskID          uint                          `json:"upload_task_id"`
	SyncPathID            uint                          `json:"sync_path_id"`
	DirectoryUploadRuleID uint                          `json:"directory_upload_rule_id"`
	RequestID             string                        `json:"request_id"`
	Status                models.StrmGenerationStatus   `json:"status"`
	Source                models.StrmGenerationSource   `json:"source"`
	TaskType              models.StrmGenerationTaskType `json:"task_type"`
	SourceType            models.SourceType             `json:"source_type"`
}

// StrmTaskSummary 是对外展示的安全 STRM 任务摘要（不含 PickCode、RequestHash 等内部字段，错误信息已脱敏）。
type StrmTaskSummary struct {
	ID                    uint                          `json:"id"`
	ParentTaskID          uint                          `json:"parent_task_id"`
	UploadTaskID          uint                          `json:"upload_task_id"`
	SyncPathID            uint                          `json:"sync_path_id"`
	DirectoryUploadRuleID *uint                         `json:"directory_upload_rule_id,omitempty"`
	RequestID             string                        `json:"request_id,omitempty"`
	Source                models.StrmGenerationSource   `json:"source"`
	TaskType              models.StrmGenerationTaskType `json:"task_type"`
	SourceType            models.SourceType             `json:"source_type,omitempty"`
	Path                  string                        `json:"path,omitempty"`
	FileName              string                        `json:"file_name,omitempty"`
	DirectoryPath         string                        `json:"directory_path,omitempty"`
	Status                models.StrmGenerationStatus   `json:"status"`
	SkipReason            string                        `json:"skip_reason,omitempty"`
	ErrorMessage          string                        `json:"error_message,omitempty"`
	TotalItems            int                           `json:"total_items"`
	AcceptedItems         int                           `json:"accepted_items"`
	FailedItems           int                           `json:"failed_items"`
	SkippedItems          int                           `json:"skipped_items"`
	ChangedItems          int                           `json:"changed_items"`
	NewMetaItems          int                           `json:"new_meta_items"`
	RefreshMediaServers   bool                          `json:"refresh_media_servers"`
	RefreshStatus         string                        `json:"refresh_status"`
	CreatedAt             int64                         `json:"created_at"`
	UpdatedAt             int64                         `json:"updated_at"`
}

// StrmTaskListResult 是任务分页列表响应。
type StrmTaskListResult struct {
	Items []StrmTaskSummary `json:"items"`
	Total int64             `json:"total"`
}

// StrmTaskDetailOptions 控制 GET /api/strm/tasks/:id 的附加查询行为。
type StrmTaskDetailOptions struct {
	IncludeChildren bool
	RequestID       string
}

// StrmTaskChildSummary 汇总父任务下各状态子任务数量。
type StrmTaskChildSummary struct {
	Total      int `json:"total"`
	Pending    int `json:"pending"`
	Running    int `json:"running"`
	Finalizing int `json:"finalizing"`
	Completed  int `json:"completed"`
	Skipped    int `json:"skipped"`
	Failed     int `json:"failed"`
	Cancelled  int `json:"cancelled"`
}

// StrmTaskDetail 是任务详情视图。
type StrmTaskDetail struct {
	StrmTaskSummary
	ChildSummary *StrmTaskChildSummary `json:"child_summary,omitempty"`
	Children     []StrmTaskSummary     `json:"children,omitempty"`
}

// StrmTaskCancelResult 是任务取消接口的业务返回。
type StrmTaskCancelResult struct {
	Task             StrmTaskSummary `json:"task"`
	CancelledTaskIDs []uint          `json:"cancelled_task_ids"`
	AlreadyCancelled bool            `json:"already_cancelled"`
}

// WebhookService 承载新版 STRM Webhook 与任务管理全部领域逻辑（零 HTTP N+1，零外部控制层 SQL）。
type WebhookService struct {
	pipeline *StrmGenerationPipeline
	notify   func()
}

// NewWebhookService 创建 STRM Webhook 领域服务；pipeline 可选（为空时复用全局活跃管道）。
func NewWebhookService(pipeline ...*StrmGenerationPipeline) *WebhookService {
	var p *StrmGenerationPipeline
	if len(pipeline) > 0 {
		p = pipeline[0]
	}
	svc := &WebhookService{pipeline: p}
	svc.notify = func() {
		if svc.pipeline != nil {
			svc.pipeline.Notify()
			return
		}
		NotifyStrmGenerationQueue()
	}
	return svc
}

// SubmitWebhookFile 受理单文件 STRM Webhook（支持 upsert/delete、四类存储来源、保留 115 空格、零 HTTP N+1 与 Idempotency-Key）。
func (s *WebhookService) SubmitWebhookFile(ctx context.Context, req WebhookFileRequest) (WebhookSubmitResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.LocalPath) != "" {
		return WebhookSubmitResult{}, validation.New("local_path", "不允许通过 local_path 指定本地写入路径")
	}
	if req.SourceType != "" && !isSupportedWebhookSourceType(req.SourceType) {
		return WebhookSubmitResult{}, validation.New("source_type", "source_type 仅支持 115、baidupan、openlist 或 local")
	}
	taskType, action, err := parseWebhookFileAction(req.Action)
	if err != nil {
		return WebhookSubmitResult{}, err
	}

	target, err := resolveWebhookFileTarget(ctx, req)
	if err != nil {
		return WebhookSubmitResult{}, err
	}
	if req.DownloadMeta && target.syncPathID == 0 {
		return WebhookSubmitResult{}, validation.New("download_meta", "未绑定同步目录的独立目录监控规则不支持 download_meta=true")
	}
	item, err := prepareWebhookFileItem(target.sourceType, target.remoteRoot, action, req.WebhookFileItem)
	if err != nil {
		return WebhookSubmitResult{}, err
	}
	if target.syncPathID == 0 && action == WebhookFileActionDelete && (item.Path == "" || item.FileName == "") {
		return WebhookSubmitResult{}, validation.New("remote_path", "未绑定同步目录的独立目录监控规则执行删除时必须提供 remote_path 或 path + file_name")
	}

	requestID := newWebhookRequestID()
	idemKey := strings.TrimSpace(req.IdempotencyKey)
	contentHash := webhookFileContentHash(target.syncPathID, target.ruleIDValue(), taskType, req.DownloadMeta, req.RefreshMediaServers, item)
	idemHash := ""
	if idemKey != "" {
		idemHash = webhookFileIdempotencyHash(target.syncPathID, target.ruleIDValue(), idemKey)
	}

	var taskID uint
	var reused bool
	responseRequestID := requestID
	err = withSQLiteLockRetry(func() error {
		taskID = 0
		reused = false
		responseRequestID = requestID
		return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if idemHash != "" {
				existingReq, found, findErr := models.FindStrmWebhookRequestByIdempotencyHash(tx, idemHash)
				if findErr != nil {
					return findErr
				}
				if found {
					active, activeErr := models.HasActiveStrmGenerationTasks(tx, existingReq.AssociatedTaskIDs())
					if activeErr != nil {
						return activeErr
					}
					if active {
						if existingReq.ContentHash != contentHash {
							return ErrIdempotencyKeyConflict
						}
						ids := existingReq.GetTaskIDs()
						if len(ids) > 0 {
							taskID = ids[0]
							if existingReq.RequestId != "" {
								responseRequestID = existingReq.RequestId
							}
							reused = true
							return nil
						}
					}
					if relErr := models.ReleaseStrmWebhookRequestIdempotencyHash(tx, existingReq.ID, idemHash); relErr != nil {
						return relErr
					}
				}
			}

			var created *models.StrmGenerationTask
			// 仅无绑定目录监控规则时检查同一文件的活跃批量子任务（批量子任务不携带规则覆盖配置）。
			if target.ruleID == 0 {
				existing, ok, findErr := findActiveWebhookBatchChildByItem(tx, target.syncPathID, target.ruleIDValue(), target.sourceType, taskType, req.DownloadMeta, req.RefreshMediaServers, item)
				if findErr != nil {
					return findErr
				}
				if ok {
					created = existing
					reused = true
				}
			}
			if created == nil {
				task := &models.StrmGenerationTask{
					Source:                models.StrmGenerationSourceWebhook,
					TaskType:              taskType,
					SyncPathId:            target.syncPathID,
					DirectoryUploadRuleId: target.ruleIDPtr(),
					RequestId:             requestID,
					AccountId:             target.accountID,
					DownloadMeta:          req.DownloadMeta,
					RefreshEmby:           req.RefreshMediaServers,
					FileId:                item.FileID,
					ParentId:              item.ParentID,
					PickCode:              item.PickCode,
					Path:                  item.Path,
					FileName:              item.FileName,
					FileSize:              item.FileSize,
					Sha1:                  item.Sha1,
					Mtime:                 item.Mtime,
					Status:                models.StrmGenerationStatusPending,
					RequestHash:           contentHash,
				}
				var enqueueErr error
				created, reused, enqueueErr = models.EnqueueStrmGenerationTaskWithStatus(tx, task)
				if enqueueErr != nil {
					return enqueueErr
				}
			}

			taskID = created.ID
			createdByThisTx := !reused
			if reused && created.RequestId != "" {
				responseRequestID = created.RequestId
			}
			if idemHash != "" {
				rec := &models.StrmWebhookRequest{
					RequestId:             responseRequestID,
					IdempotencyHash:       idemHash,
					Scope:                 "file",
					SyncPathId:            target.syncPathID,
					DirectoryUploadRuleId: target.ruleIDPtr(),
					AccountId:             target.accountID,
					DownloadMeta:          req.DownloadMeta,
					RefreshEmby:           req.RefreshMediaServers,
					ContentHash:           contentHash,
				}
				rec.SetTaskIDs([]uint{created.ID})
				bound, existed, bindErr := models.BindStrmWebhookRequest(tx, rec)
				if bindErr != nil {
					return bindErr
				}
				if existed {
					if bound.ContentHash != contentHash {
						return ErrIdempotencyKeyConflict
					}
					if ids := bound.GetTaskIDs(); len(ids) > 0 {
						taskID = ids[0]
					}
					if createdByThisTx && taskID != created.ID {
						if delErr := tx.Delete(&models.StrmGenerationTask{}, created.ID).Error; delErr != nil {
							return delErr
						}
					}
					if bound.RequestId != "" {
						responseRequestID = bound.RequestId
					}
					reused = true
				}
			}
			return nil
		})
	})
	if err != nil {
		return WebhookSubmitResult{}, err
	}
	if !reused {
		s.notify()
	}

	reusedCount := 0
	if reused {
		reusedCount = 1
	}
	return WebhookSubmitResult{
		RequestID:     responseRequestID,
		TaskIDs:       []uint{taskID},
		AcceptedCount: 1,
		ReusedCount:   reusedCount,
		FailedCount:   0,
		Results: []WebhookItemResult{
			{
				Index:    0,
				Accepted: true,
				Reused:   reused,
				TaskID:   taskID,
			},
		},
	}, nil
}

// SubmitWebhookFileBatch 受理批量文件 STRM Webhook（硬上限 200、顺序无关幂等哈希、Idempotency-Key、零 HTTP/DB N+1）。
func (s *WebhookService) SubmitWebhookFileBatch(ctx context.Context, req WebhookFileBatchRequest) (WebhookSubmitResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.LocalPath) != "" {
		return WebhookSubmitResult{}, validation.New("local_path", "不允许通过 local_path 指定本地写入路径")
	}
	if req.SourceType != "" && !isSupportedWebhookSourceType(req.SourceType) {
		return WebhookSubmitResult{}, validation.New("source_type", "source_type 仅支持 115、baidupan、openlist 或 local")
	}
	if len(req.Items) == 0 {
		return WebhookSubmitResult{}, validation.New("items", "items 不能为空")
	}
	if len(req.Items) > MaxWebhookBatchSize {
		return WebhookSubmitResult{}, validation.New("items", fmt.Sprintf("批量请求单次最多支持 %d 个文件", MaxWebhookBatchSize))
	}
	defaultTaskType, defaultAction, err := parseWebhookFileAction(req.Action)
	if err != nil {
		return WebhookSubmitResult{}, err
	}
	for i, item := range req.Items {
		if strings.TrimSpace(item.LocalPath) != "" {
			return WebhookSubmitResult{}, validation.New(fmt.Sprintf("items[%d].local_path", i), "不允许通过 local_path 指定本地写入路径")
		}
		if item.ItemDownloadMeta != nil || item.ItemRefreshMediaFlag != nil {
			return WebhookSubmitResult{}, validation.New(fmt.Sprintf("items[%d]", i), "items[] 不允许设置 download_meta 或 refresh_media_servers，请使用请求顶层字段统一控制")
		}
	}

	// 单次 DB 查询定位并校验同步目录（零 DB N+1）。
	syncPath, err := resolveWebhookBatchSyncPath(ctx, req)
	if err != nil {
		return WebhookSubmitResult{}, err
	}

	results := make([]WebhookItemResult, len(req.Items))
	prepared := make([]preparedBatchItem, 0, len(req.Items))
	for i, rawItem := range req.Items {
		itemAction := defaultAction
		itemTaskType := defaultTaskType
		if strings.TrimSpace(rawItem.Action) != "" {
			var actionErr error
			itemTaskType, itemAction, actionErr = parseWebhookFileAction(rawItem.Action)
			if actionErr != nil {
				results[i] = WebhookItemResult{Index: i, Accepted: false, Error: webhookPublicValidationMessage(actionErr)}
				continue
			}
		}
		normItem, prepErr := prepareWebhookFileItem(syncPath.SourceType, syncPath.RemotePath, itemAction, rawItem)
		if prepErr != nil {
			results[i] = WebhookItemResult{Index: i, Accepted: false, Error: webhookPublicValidationMessage(prepErr)}
			continue
		}
		canonicalKey := canonicalWebhookItemKey(syncPath.SourceType, itemAction, normItem)
		fileHash := webhookFileContentHash(syncPath.ID, 0, itemTaskType, req.DownloadMeta, req.RefreshMediaServers, normItem)
		prepared = append(prepared, preparedBatchItem{
			index:        i,
			action:       itemAction,
			taskType:     itemTaskType,
			item:         normItem,
			canonicalKey: canonicalKey,
			fileHash:     fileHash,
		})
	}

	requestID := newWebhookRequestID()
	if len(prepared) == 0 {
		out := WebhookSubmitResult{
			RequestID:     requestID,
			TaskIDs:       make([]uint, 0),
			AcceptedCount: 0,
			ReusedCount:   0,
			FailedCount:   len(req.Items),
			Results:       results,
		}
		return out, &WebhookBatchAllRejectedError{Result: out}
	}

	// 计算顺序无关的批量内容幂等哈希（按去重排序后的规范化条目键求摘要）。
	sortedKeys := make([]string, 0, len(prepared))
	seenKeys := make(map[string]struct{}, len(prepared))
	for _, p := range prepared {
		if _, ok := seenKeys[p.canonicalKey]; ok {
			continue
		}
		seenKeys[p.canonicalKey] = struct{}{}
		sortedKeys = append(sortedKeys, p.canonicalKey)
	}
	slices.Sort(sortedKeys)

	batchContentHash := webhookBatchContentHash(syncPath.ID, req.DownloadMeta, req.RefreshMediaServers, sortedKeys)
	idemKey := strings.TrimSpace(req.IdempotencyKey)
	idemHash := ""
	if idemKey != "" {
		idemHash = webhookIdempotencyHash("batch", syncPath.ID, idemKey)
	}

	responseRequestID := requestID
	var parentTaskID uint
	createdNewTask := false

	err = withSQLiteLockRetry(func() error {
		responseRequestID = requestID
		parentTaskID = 0
		createdNewTask = false
		for _, p := range prepared {
			results[p.index] = WebhookItemResult{Index: p.index}
		}
		return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			bindBatchReceipt := func(recRequestID string, recParentID uint, existingSnapshot string, cleanupNewParentID uint) (bool, error) {
				snapshotJSON, taskIDs, snapErr := buildBatchSnapshotAndTaskIDs(existingSnapshot, batchContentHash, prepared, results)
				if snapErr != nil {
					return false, snapErr
				}
				rec := &models.StrmWebhookRequest{
					RequestId:       recRequestID,
					IdempotencyHash: idemHash,
					Scope:           "batch",
					SyncPathId:      syncPath.ID,
					AccountId:       syncPath.AccountId,
					DownloadMeta:    req.DownloadMeta,
					RefreshEmby:     req.RefreshMediaServers,
					ContentHash:     batchContentHash,
					ParentTaskId:    recParentID,
					SnapshotJson:    snapshotJSON,
				}
				rec.SetTaskIDs(taskIDs)
				bound, existed, bindErr := models.BindStrmWebhookRequest(tx, rec)
				if bindErr != nil {
					return false, bindErr
				}
				if !existed {
					return false, nil
				}
				if bound.ContentHash != batchContentHash {
					return false, ErrIdempotencyKeyConflict
				}
				if cleanupNewParentID > 0 && bound.ParentTaskId != cleanupNewParentID {
					if delErr := tx.Where("parent_task_id = ? OR id = ?", cleanupNewParentID, cleanupNewParentID).
						Delete(&models.StrmGenerationTask{}).Error; delErr != nil {
						return false, delErr
					}
				}
				replayedParentID, replayedReqID, replayErr := replayWebhookBatchFromReceipt(tx, bound, syncPath.SourceType, req, batchContentHash, prepared, seenKeys, results)
				if replayErr != nil {
					return false, replayErr
				}
				parentTaskID = replayedParentID
				if replayedReqID != "" {
					responseRequestID = replayedReqID
				}
				return true, nil
			}

			// 1. 优先校验活跃 Idempotency-Key 绑定记录。
			if idemHash != "" {
				existingReq, found, findErr := models.FindStrmWebhookRequestByIdempotencyHash(tx, idemHash)
				if findErr != nil {
					return findErr
				}
				if found {
					active, activeErr := models.HasActiveStrmGenerationTasks(tx, existingReq.AssociatedTaskIDs())
					if activeErr != nil {
						return activeErr
					}
					if active {
						replayedParentID, replayedReqID, replayErr := replayWebhookBatchFromReceipt(tx, existingReq, syncPath.SourceType, req, batchContentHash, prepared, seenKeys, results)
						if replayErr != nil {
							return replayErr
						}
						parentTaskID = replayedParentID
						if replayedReqID != "" {
							responseRequestID = replayedReqID
						}
						return nil
					}
					if relErr := models.ReleaseStrmWebhookRequestIdempotencyHash(tx, existingReq.ID, idemHash); relErr != nil {
						return relErr
					}
				}
			}

			// 2. 按纯内容哈希检查是否命中已有活跃批量父任务（顺序无关）。
			activeParents, findErr := models.FindActiveStrmGenerationTasksByHashes(tx, []string{batchContentHash})
			if findErr != nil {
				return findErr
			}
			if existingParent, ok := activeParents[batchContentHash]; ok {
				if err := replayWebhookBatchFromParent(tx, &existingParent, syncPath.SourceType, req, batchContentHash, prepared, seenKeys, results); err != nil {
					return err
				}
				parentTaskID = existingParent.ID
				if existingParent.RequestId != "" {
					responseRequestID = existingParent.RequestId
				}
				if idemHash != "" {
					if _, err := bindBatchReceipt(responseRequestID, existingParent.ID, existingParent.RemotePathsStr, 0); err != nil {
						return err
					}
				}
				return nil
			}

			// 3. 无活跃批量父任务：一次 SQL 批量检查是否存在活跃单文件任务（零 N+1）。
			activeStandalone, err := findActiveStandaloneTasksForBatchItems(tx, syncPath.ID, 0, syncPath.SourceType, req.DownloadMeta, req.RefreshMediaServers, prepared)
			if err != nil {
				return err
			}

			// 划分已复用项与真正需要新建的唯一子项，防止独立活跃任务卡住新父任务计数。
			uniqueNewByKey := make(map[string]preparedBatchItem)
			uniqueNewOrder := make([]string, 0, len(prepared))
			reusedRequestIDs := make(map[string]struct{})
			hasEmptyReusedRequestID := false

			for _, p := range prepared {
				if existing, ok := activeStandalone[p.index]; ok {
					if existing.RequestId != "" {
						reusedRequestIDs[existing.RequestId] = struct{}{}
					} else {
						hasEmptyReusedRequestID = true
					}
					results[p.index] = WebhookItemResult{
						Index:    p.index,
						Accepted: true,
						Reused:   true,
						TaskID:   existing.ID,
					}
					continue
				}
				if _, exists := uniqueNewByKey[p.canonicalKey]; !exists {
					uniqueNewByKey[p.canonicalKey] = p
					uniqueNewOrder = append(uniqueNewOrder, p.canonicalKey)
				}
			}

			if len(uniqueNewOrder) == 0 {
				// 所有条目都复用到了已有活跃单文件任务，不向 strm_generation_tasks 创建空父任务；
				// 通过 strm_webhook_requests 持久化可查询回执映射与可选 Idempotency-Key 绑定。
				encodedSnapshot, reusedTaskIDs, snapErr := buildBatchSnapshotAndTaskIDs("", batchContentHash, prepared, results)
				if snapErr != nil {
					return snapErr
				}
				needWriteReceipt := false
				if !hasEmptyReusedRequestID && len(reusedRequestIDs) == 1 && len(reusedTaskIDs) == 1 {
					for rid := range reusedRequestIDs {
						responseRequestID = rid
					}
					needWriteReceipt = idemHash != ""
				} else {
					existingReceipt, found, receiptErr := models.FindLatestActiveStrmWebhookBatchReceipt(tx, batchContentHash)
					if receiptErr != nil {
						return receiptErr
					}
					if found && slices.Equal(existingReceipt.GetTaskIDs(), reusedTaskIDs) && existingReceipt.RequestId != "" {
						responseRequestID = existingReceipt.RequestId
						needWriteReceipt = idemHash != ""
					} else {
						responseRequestID = requestID
						needWriteReceipt = true
					}
				}
				if needWriteReceipt {
					if _, err := bindBatchReceipt(responseRequestID, 0, encodedSnapshot, 0); err != nil {
						return err
					}
				}
				return nil
			}

			// 4. 创建新批量父任务 + 一次性批量写入所有新子任务。
			parentTask := &models.StrmGenerationTask{
				Source:       models.StrmGenerationSourceWebhook,
				TaskType:     models.StrmGenerationTaskTypeBatchFiles,
				SyncPathId:   syncPath.ID,
				RequestId:    requestID,
				AccountId:    syncPath.AccountId,
				DownloadMeta: req.DownloadMeta,
				RefreshEmby:  req.RefreshMediaServers,
				TotalItems:   len(uniqueNewOrder),
				Status:       models.StrmGenerationStatusWaitingChildren,
				RequestHash:  batchContentHash,
			}
			createdParent, parentReused, err := models.EnqueueStrmGenerationTaskWithStatus(tx, parentTask)
			if err != nil {
				return err
			}
			parentTaskID = createdParent.ID
			if parentReused {
				if err := replayWebhookBatchFromParent(tx, createdParent, syncPath.SourceType, req, batchContentHash, prepared, seenKeys, results); err != nil {
					return err
				}
				if createdParent.RequestId != "" {
					responseRequestID = createdParent.RequestId
				}
				if idemHash != "" {
					if _, err := bindBatchReceipt(responseRequestID, createdParent.ID, createdParent.RemotePathsStr, 0); err != nil {
						return err
					}
				}
				return nil
			}

			childrenToCreate := make([]*models.StrmGenerationTask, 0, len(uniqueNewOrder))
			for _, key := range uniqueNewOrder {
				p := uniqueNewByKey[key]
				childHash := webhookBatchChildHash(syncPath.ID, createdParent.ID, p.taskType, req.DownloadMeta, req.RefreshMediaServers, key)
				childrenToCreate = append(childrenToCreate, newWebhookChildTask(
					syncPath,
					createdParent.ID,
					requestID,
					req.DownloadMeta,
					req.RefreshMediaServers,
					p.taskType,
					p.item,
					childHash,
				))
			}
			if err := tx.CreateInBatches(&childrenToCreate, 100).Error; err != nil {
				return fmt.Errorf("批量创建 STRM 子任务失败：%w", err)
			}

			createdIDByKey := make(map[string]uint, len(childrenToCreate))
			for i, key := range uniqueNewOrder {
				createdIDByKey[key] = childrenToCreate[i].ID
			}
			snapshotTaskIDByKey := make(map[string]uint, len(sortedKeys))
			for _, p := range prepared {
				if existing, ok := activeStandalone[p.index]; ok {
					snapshotTaskIDByKey[p.canonicalKey] = existing.ID
					continue
				}
				snapshotTaskIDByKey[p.canonicalKey] = createdIDByKey[p.canonicalKey]
			}
			encodedSnapshot, err := encodeWebhookBatchSnapshot(batchContentHash, snapshotTaskIDByKey)
			if err != nil {
				return fmt.Errorf("编码批量 STRM 幂等快照失败：%w", err)
			}
			if err := tx.Model(&models.StrmGenerationTask{}).
				Where("id = ?", createdParent.ID).
				Update("remote_paths_json", encodedSnapshot).Error; err != nil {
				return fmt.Errorf("保存批量 STRM 幂等快照失败：%w", err)
			}

			firstSeenInBatch := make(map[string]bool, len(uniqueNewOrder))
			for _, p := range prepared {
				if results[p.index].Accepted {
					continue
				}
				taskID := createdIDByKey[p.canonicalKey]
				isDupInBatch := firstSeenInBatch[p.canonicalKey]
				firstSeenInBatch[p.canonicalKey] = true
				results[p.index] = WebhookItemResult{
					Index:    p.index,
					Accepted: true,
					Reused:   isDupInBatch,
					TaskID:   taskID,
				}
			}

			if idemHash != "" {
				replayed, err := bindBatchReceipt(requestID, createdParent.ID, encodedSnapshot, createdParent.ID)
				if err != nil {
					return err
				}
				if replayed {
					return nil
				}
			}

			createdNewTask = true
			return nil
		})
	})
	if err != nil {
		return WebhookSubmitResult{}, err
	}
	if createdNewTask {
		s.notify()
	}

	out := WebhookSubmitResult{
		RequestID:    responseRequestID,
		ParentTaskID: parentTaskID,
		TaskIDs:      make([]uint, 0, len(prepared)),
		Results:      results,
	}
	for _, r := range results {
		if r.Accepted {
			out.AcceptedCount++
			if r.Reused {
				out.ReusedCount++
			}
			out.TaskIDs = append(out.TaskIDs, r.TaskID)
		} else {
			out.FailedCount++
		}
	}
	return out, nil
}

// SubmitWebhookDirectory 受理目录级 STRM 生成触发（支持 4 类来源、保留 115 空格、零 HTTP N+1、Idempotency-Key）。
func (s *WebhookService) SubmitWebhookDirectory(ctx context.Context, req WebhookDirectoryRequest) (WebhookSubmitResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.LocalPath) != "" {
		return WebhookSubmitResult{}, validation.New("local_path", "不允许通过 local_path 指定本地写入路径")
	}
	if req.SourceType != "" && !isSupportedWebhookSourceType(req.SourceType) {
		return WebhookSubmitResult{}, validation.New("source_type", "source_type 仅支持 115、baidupan、openlist 或 local")
	}

	rawDirPath := req.DirectoryPath
	if rawDirPath == "" {
		rawDirPath = req.RemotePath
	}
	dirID := strings.TrimSpace(req.DirectoryID)
	if dirID == "" && rawDirPath == "" {
		return WebhookSubmitResult{}, validation.New("directory_path", "directory_path、remote_path 或 directory_id 至少需要提供一个")
	}

	syncPath, err := resolveWebhookDirectorySyncPath(ctx, req, rawDirPath)
	if err != nil {
		return WebhookSubmitResult{}, err
	}

	normDirPath := ""
	if rawDirPath != "" {
		normDirPath = NormalizeRemotePathForSource(syncPath.SourceType, rawDirPath)
		if !RemotePathWithinForSource(syncPath.SourceType, normDirPath, syncPath.RemotePath) {
			return WebhookSubmitResult{}, validation.New("directory_path", "远端目录不在同步远端目录下")
		}
	}

	requestID := newWebhookRequestID()
	contentHash := webhookDirectoryContentHash(syncPath.ID, req.DownloadMeta, req.RefreshMediaServers, dirID, normDirPath)
	idemKey := strings.TrimSpace(req.IdempotencyKey)
	idemHash := ""
	if idemKey != "" {
		idemHash = webhookIdempotencyHash("directory", syncPath.ID, idemKey)
	}

	var taskID uint
	var reused bool
	responseRequestID := requestID
	err = withSQLiteLockRetry(func() error {
		taskID = 0
		reused = false
		responseRequestID = requestID
		return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if idemHash != "" {
				existingReq, found, findErr := models.FindStrmWebhookRequestByIdempotencyHash(tx, idemHash)
				if findErr != nil {
					return findErr
				}
				if found {
					active, activeErr := models.HasActiveStrmGenerationTasks(tx, existingReq.AssociatedTaskIDs())
					if activeErr != nil {
						return activeErr
					}
					if active {
						if existingReq.ContentHash != contentHash {
							return ErrIdempotencyKeyConflict
						}
						if ids := existingReq.GetTaskIDs(); len(ids) > 0 {
							taskID = ids[0]
						} else {
							taskID = existingReq.ParentTaskId
						}
						if existingReq.RequestId != "" {
							responseRequestID = existingReq.RequestId
						}
						reused = true
						return nil
					}
					if relErr := models.ReleaseStrmWebhookRequestIdempotencyHash(tx, existingReq.ID, idemHash); relErr != nil {
						return relErr
					}
				}
			}

			task := &models.StrmGenerationTask{
				Source:        models.StrmGenerationSourceWebhook,
				TaskType:      models.StrmGenerationTaskTypeDirectoryScan,
				SyncPathId:    syncPath.ID,
				RequestId:     requestID,
				AccountId:     syncPath.AccountId,
				DownloadMeta:  req.DownloadMeta,
				RefreshEmby:   req.RefreshMediaServers,
				DirectoryId:   dirID,
				DirectoryPath: normDirPath,
				Status:        models.StrmGenerationStatusPending,
				RequestHash:   contentHash,
			}
			created, taskReused, enqueueErr := models.EnqueueStrmGenerationTaskWithStatus(tx, task)
			if enqueueErr != nil {
				return enqueueErr
			}
			taskID = created.ID
			reused = taskReused
			createdByThisTx := !taskReused
			if reused && created.RequestId != "" {
				responseRequestID = created.RequestId
			}

			if idemHash != "" {
				rec := &models.StrmWebhookRequest{
					RequestId:       responseRequestID,
					IdempotencyHash: idemHash,
					Scope:           "directory",
					SyncPathId:      syncPath.ID,
					AccountId:       syncPath.AccountId,
					DownloadMeta:    req.DownloadMeta,
					RefreshEmby:     req.RefreshMediaServers,
					ContentHash:     contentHash,
					ParentTaskId:    created.ID,
				}
				rec.SetTaskIDs([]uint{created.ID})
				bound, existed, bindErr := models.BindStrmWebhookRequest(tx, rec)
				if bindErr != nil {
					return bindErr
				}
				if existed {
					if bound.ContentHash != contentHash {
						return ErrIdempotencyKeyConflict
					}
					if ids := bound.GetTaskIDs(); len(ids) > 0 {
						taskID = ids[0]
					} else {
						taskID = bound.ParentTaskId
					}
					if createdByThisTx && taskID != created.ID {
						if delErr := tx.Delete(&models.StrmGenerationTask{}, created.ID).Error; delErr != nil {
							return delErr
						}
					}
					if bound.RequestId != "" {
						responseRequestID = bound.RequestId
					}
					reused = true
				}
			}
			return nil
		})
	})
	if err != nil {
		return WebhookSubmitResult{}, err
	}
	if !reused {
		s.notify()
	}
	reusedCount := 0
	if reused {
		reusedCount = 1
	}
	return WebhookSubmitResult{
		RequestID:     responseRequestID,
		ParentTaskID:  taskID,
		TaskIDs:       []uint{taskID},
		AcceptedCount: 1,
		ReusedCount:   reusedCount,
		FailedCount:   0,
		Results: []WebhookItemResult{
			{
				Index:    0,
				Accepted: true,
				Reused:   reused,
				TaskID:   taskID,
			},
		},
	}, nil
}

// 包级便捷门面，供 Wave 3 薄控制器直接调用。
func SubmitWebhookFile(ctx context.Context, req WebhookFileRequest) (WebhookSubmitResult, error) {
	return NewWebhookService().SubmitWebhookFile(ctx, req)
}

func SubmitWebhookFileBatch(ctx context.Context, req WebhookFileBatchRequest) (WebhookSubmitResult, error) {
	return NewWebhookService().SubmitWebhookFileBatch(ctx, req)
}

func SubmitWebhookDirectory(ctx context.Context, req WebhookDirectoryRequest) (WebhookSubmitResult, error) {
	return NewWebhookService().SubmitWebhookDirectory(ctx, req)
}
