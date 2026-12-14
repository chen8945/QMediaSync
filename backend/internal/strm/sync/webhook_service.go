package syncstrm

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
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

func ListStrmTasks(ctx context.Context, query StrmTaskListQuery) (StrmTaskListResult, error) {
	return NewWebhookService().ListStrmTasks(ctx, query)
}

func GetStrmTaskDetail(ctx context.Context, taskID uint, opts StrmTaskDetailOptions) (*StrmTaskDetail, error) {
	return NewWebhookService().GetStrmTaskDetail(ctx, taskID, opts)
}

func CancelStrmTask(ctx context.Context, taskID uint) (*StrmTaskCancelResult, error) {
	return NewWebhookService().CancelStrmTask(ctx, taskID)
}

// --- 内部解析、校验、幂等哈希与脱敏汇总辅助函数 ---

func isSupportedWebhookSourceType(sourceType models.SourceType) bool {
	switch sourceType {
	case models.SourceType115, models.SourceTypeBaiduPan, models.SourceTypeOpenList, models.SourceTypeLocal:
		return true
	default:
		return false
	}
}

func parseWebhookFileAction(raw string) (models.StrmGenerationTaskType, string, error) {
	action := strings.ToLower(strings.TrimSpace(raw))
	switch action {
	case "", WebhookFileActionUpsert:
		return models.StrmGenerationTaskTypeFile, WebhookFileActionUpsert, nil
	case WebhookFileActionDelete:
		return models.StrmGenerationTaskTypeFileDelete, WebhookFileActionDelete, nil
	default:
		return "", "", validation.New("action", "action 仅支持 upsert 或 delete")
	}
}

type resolvedWebhookTarget struct {
	syncPathID uint
	ruleID     uint
	accountID  uint
	sourceType models.SourceType
	remoteRoot string
}

func (t resolvedWebhookTarget) ruleIDValue() uint { return t.ruleID }
func (t resolvedWebhookTarget) ruleIDPtr() *uint {
	if t.ruleID == 0 {
		return nil
	}
	v := t.ruleID
	return &v
}

func resolveWebhookFileTarget(ctx context.Context, req WebhookFileRequest) (resolvedWebhookTarget, error) {
	if req.SyncPathID > 0 {
		sp, err := loadAndVerifyWebhookSyncPath(ctx, req.SyncPathID, req.SourceType, req.AccountID)
		if err != nil {
			return resolvedWebhookTarget{}, err
		}
		var ruleID uint
		if req.DirectoryUploadRuleID != nil && *req.DirectoryUploadRuleID > 0 {
			rule, err := models.GetDirectoryUploadRuleById(*req.DirectoryUploadRuleID)
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return resolvedWebhookTarget{}, validation.New("directory_upload_rule_id", "directory_upload_rule_id 不存在")
				}
				return resolvedWebhookTarget{}, err
			}
			if rule.SyncPathIDValue() != sp.ID {
				return resolvedWebhookTarget{}, validation.New("directory_upload_rule_id", "directory_upload_rule_id 与 sync_path_id 指向的同步目录不一致")
			}
			ruleID = rule.ID
		}
		return resolvedWebhookTarget{
			syncPathID: sp.ID,
			ruleID:     ruleID,
			accountID:  sp.AccountId,
			sourceType: sp.SourceType,
			remoteRoot: sp.RemotePath,
		}, nil
	}
	if req.DirectoryUploadRuleID != nil && *req.DirectoryUploadRuleID > 0 {
		rule, err := models.GetDirectoryUploadRuleById(*req.DirectoryUploadRuleID)
		if err != nil {
			return resolvedWebhookTarget{}, err
		}
		if rule.SyncPathIDValue() > 0 {
			sp, err := loadAndVerifyWebhookSyncPath(ctx, rule.SyncPathIDValue(), req.SourceType, req.AccountID)
			if err != nil {
				return resolvedWebhookTarget{}, err
			}
			return resolvedWebhookTarget{
				syncPathID: sp.ID,
				ruleID:     rule.ID,
				accountID:  sp.AccountId,
				sourceType: sp.SourceType,
				remoteRoot: sp.RemotePath,
			}, nil
		}
		if req.SourceType != "" && rule.SourceType != "" && rule.SourceType != req.SourceType {
			return resolvedWebhookTarget{}, validation.New("source_type", "source_type 与 directory_upload_rule_id 指向的目录监控规则来源不一致")
		}
		if req.AccountID > 0 && rule.AccountId > 0 && rule.AccountId != req.AccountID {
			return resolvedWebhookTarget{}, validation.New("account_id", "account_id 与 directory_upload_rule_id 指向的目录监控规则账号不一致")
		}
		sourceType := rule.SourceType
		if sourceType == "" {
			sourceType = req.SourceType
		}
		if sourceType == "" {
			sourceType = models.SourceType115
		}
		if !isSupportedWebhookSourceType(sourceType) {
			return resolvedWebhookTarget{}, validation.New("directory_upload_rule_id", fmt.Sprintf("目录监控规则来源 %s 不支持 STRM Webhook", sourceType))
		}
		accountID := rule.AccountId
		if accountID == 0 {
			accountID = req.AccountID
		}
		return resolvedWebhookTarget{
			syncPathID: 0,
			ruleID:     rule.ID,
			accountID:  accountID,
			sourceType: sourceType,
			remoteRoot: rule.RemoteRootPath,
		}, nil
	}
	if !webhookItemHasAutoMatchPath(req.WebhookFileItem) {
		return resolvedWebhookTarget{}, validation.New("remote_path", "sync_path_id 为空时必须提供 remote_path 或 path + file_name")
	}
	candidates, err := loadCandidateWebhookSyncPaths(ctx, req.SourceType, req.AccountID)
	if err != nil {
		return resolvedWebhookTarget{}, err
	}
	sp, err := matchWebhookSyncPathForItemInMemory(candidates, req.WebhookFileItem)
	if err != nil {
		return resolvedWebhookTarget{}, err
	}
	return resolvedWebhookTarget{
		syncPathID: sp.ID,
		accountID:  sp.AccountId,
		sourceType: sp.SourceType,
		remoteRoot: sp.RemotePath,
	}, nil
}

func resolveWebhookBatchSyncPath(ctx context.Context, req WebhookFileBatchRequest) (*models.SyncPath, error) {
	if req.SyncPathID > 0 {
		return loadAndVerifyWebhookSyncPath(ctx, req.SyncPathID, req.SourceType, req.AccountID)
	}
	candidates, err := loadCandidateWebhookSyncPaths(ctx, req.SourceType, req.AccountID)
	if err != nil {
		return nil, err
	}
	var matched *models.SyncPath
	for i, item := range req.Items {
		if !webhookItemHasAutoMatchPath(item) {
			return nil, validation.New(fmt.Sprintf("items[%d]", i), "sync_path_id 为空时每个条目必须提供 remote_path 或 path + file_name")
		}
		sp, err := matchWebhookSyncPathForItemInMemory(candidates, item)
		if err != nil {
			return nil, err
		}
		if matched == nil {
			matched = sp
			continue
		}
		if matched.ID != sp.ID {
			return nil, validation.New("sync_path_id", "批量条目匹配到多个同步目录，请拆分请求或显式提供 sync_path_id")
		}
	}
	if matched == nil {
		return nil, validation.New("items", "items 不能为空")
	}
	return matched, nil
}

func resolveWebhookDirectorySyncPath(ctx context.Context, req WebhookDirectoryRequest, rawDirPath string) (*models.SyncPath, error) {
	if req.SyncPathID > 0 {
		return loadAndVerifyWebhookSyncPath(ctx, req.SyncPathID, req.SourceType, req.AccountID)
	}
	if rawDirPath == "" {
		return nil, validation.New("directory_path", "sync_path_id 为空时目录请求必须提供 directory_path 或 remote_path")
	}
	candidates, err := loadCandidateWebhookSyncPaths(ctx, req.SourceType, req.AccountID)
	if err != nil {
		return nil, err
	}
	return matchWebhookSyncPathInMemory(candidates, rawDirPath)
}

func loadAndVerifyWebhookSyncPath(ctx context.Context, syncPathID uint, sourceType models.SourceType, accountID uint) (*models.SyncPath, error) {
	sp, err := models.GetSyncPathByID(ctx, syncPathID)
	if err != nil {
		return nil, err
	}
	if !isSupportedWebhookSourceType(sp.SourceType) {
		return nil, validation.New("sync_path_id", fmt.Sprintf("同步目录来源 %s 不支持 STRM Webhook", sp.SourceType))
	}
	if sourceType != "" && sp.SourceType != sourceType {
		return nil, validation.New("source_type", "source_type 与 sync_path_id 指向的同步目录来源不一致")
	}
	if accountID > 0 && sp.AccountId != accountID {
		return nil, validation.New("account_id", "account_id 与 sync_path_id 指向的同步目录账号不一致")
	}
	return sp, nil
}

func loadCandidateWebhookSyncPaths(ctx context.Context, sourceType models.SourceType, accountID uint) ([]models.SyncPath, error) {
	q := db.Db.WithContext(ctx).Model(&models.SyncPath{}).
		Where("source_type IN ?", []models.SourceType{
			models.SourceType115,
			models.SourceTypeBaiduPan,
			models.SourceTypeOpenList,
			models.SourceTypeLocal,
		})
	if sourceType != "" {
		q = q.Where("source_type = ?", sourceType)
	}
	if accountID > 0 {
		q = q.Where("account_id = ?", accountID)
	}
	var syncPaths []models.SyncPath
	if err := q.Order("id ASC").Find(&syncPaths).Error; err != nil {
		return nil, fmt.Errorf("查询同步目录失败：%w", err)
	}
	return syncPaths, nil
}

func matchWebhookSyncPathInMemory(syncPaths []models.SyncPath, remotePath string) (*models.SyncPath, error) {
	if remotePath == "" {
		return nil, validation.New("remote_path", "远端路径为空，无法自动匹配同步目录")
	}
	return matchWebhookSyncPathByResolver(syncPaths, func(models.SourceType) string {
		return remotePath
	})
}

func matchWebhookSyncPathForItemInMemory(syncPaths []models.SyncPath, item WebhookFileItem) (*models.SyncPath, error) {
	if !webhookItemHasAutoMatchPath(item) {
		return nil, validation.New("remote_path", "远端路径为空，无法自动匹配同步目录")
	}
	return matchWebhookSyncPathByResolver(syncPaths, func(sourceType models.SourceType) string {
		return webhookItemDirOrFullPath(sourceType, item)
	})
}

func matchWebhookSyncPathByResolver(syncPaths []models.SyncPath, candidatePathFor func(models.SourceType) string) (*models.SyncPath, error) {
	var matched *models.SyncPath
	matchedBaseLen := -1
	ambiguous := false
	for i := range syncPaths {
		sp := &syncPaths[i]
		candidatePath := candidatePathFor(sp.SourceType)
		if candidatePath == "" {
			continue
		}
		if !RemotePathWithinForSource(sp.SourceType, candidatePath, sp.RemotePath) {
			continue
		}
		normBase := NormalizeRemotePathForSource(sp.SourceType, sp.RemotePath)
		baseLen := len(normBase)
		if baseLen > matchedBaseLen {
			matched = sp
			matchedBaseLen = baseLen
			ambiguous = false
			continue
		}
		if baseLen == matchedBaseLen {
			ambiguous = true
		}
	}
	if matched == nil {
		return nil, validation.New("remote_path", "远端路径未匹配到同步目录，请显式提供 sync_path_id")
	}
	if ambiguous {
		return nil, validation.New("sync_path_id", "远端路径匹配到多个同步目录，请显式提供 sync_path_id 或补充 source_type/account_id")
	}
	matched.ParseVideoAndMetaExt()
	return matched, nil
}

func webhookItemHasAutoMatchPath(item WebhookFileItem) bool {
	return item.RemotePath != "" || (item.Path != "" && item.FileName != "")
}

func webhookItemDirOrFullPath(sourceType models.SourceType, item WebhookFileItem) string {
	if item.RemotePath != "" {
		dir, _ := SplitRemotePath(sourceType, item.RemotePath)
		if dir != "" {
			return dir
		}
		return item.RemotePath
	}
	if item.Path != "" && item.FileName != "" {
		return item.Path
	}
	return ""
}

type preparedBatchItem struct {
	index        int
	action       string
	taskType     models.StrmGenerationTaskType
	item         WebhookFileItem
	canonicalKey string
	fileHash     string
}

func validateWebhookFileName(sourceType models.SourceType, fileName string) error {
	if fileName == "" || fileName == "." || fileName == ".." || strings.ContainsRune(fileName, 0) {
		return validation.New("file_name", "file_name 无效")
	}
	if strings.ContainsAny(fileName, "/\\") {
		return validation.New("file_name", "file_name 不允许包含路径分隔符")
	}
	if sourceType == models.SourceType115 {
		if !valid115FileName(fileName) {
			return validation.New("file_name", "file_name 无效")
		}
		return nil
	}
	if strings.TrimSpace(fileName) == "" {
		return validation.New("file_name", "file_name 不能为空白字符")
	}
	return nil
}

// prepareWebhookFileItem 规范化单条文件项，严格保留 115 文件名/路径首尾空格并校验同步根目录边界。
func prepareWebhookFileItem(sourceType models.SourceType, remoteRoot string, action string, raw WebhookFileItem) (WebhookFileItem, error) {
	item := raw
	item.Action = action
	item.FileID = strings.TrimSpace(item.FileID)
	item.PickCode = strings.TrimSpace(item.PickCode)
	item.ParentID = strings.TrimSpace(item.ParentID)
	item.Sha1 = strings.TrimSpace(item.Sha1)
	item.LocalPath = strings.TrimSpace(item.LocalPath)
	if item.FileSize < 0 {
		return WebhookFileItem{}, validation.New("file_size", "file_size 不能为负数")
	}
	if item.Mtime < 0 {
		return WebhookFileItem{}, validation.New("mtime", "mtime 不能为负数")
	}

	if item.RemotePath != "" {
		dir, name := SplitRemotePath(sourceType, item.RemotePath)
		if item.Path == "" {
			item.Path = dir
		}
		if item.FileName == "" {
			item.FileName = name
		}
	}
	if sourceType != models.SourceType115 && (item.Path == "" || item.FileName == "") && item.FileID != "" {
		// 路径型来源（baidupan / openlist / local）允许以 file_id 传入完整路径。
		dir, name := SplitRemotePath(sourceType, item.FileID)
		if item.Path == "" && dir != "" {
			item.Path = dir
		}
		if item.FileName == "" && name != "" {
			item.FileName = name
		}
	}
	if item.Path != "" {
		item.Path = NormalizeRemotePathForSource(sourceType, item.Path)
	}

	hasPathName := item.Path != "" && item.FileName != ""
	if item.FileID == "" && !hasPathName {
		if item.PickCode != "" {
			return WebhookFileItem{}, validation.New("remote_path", "仅提供 pick_code 无法定位文件，请提供 remote_path、path + file_name 或 file_id")
		}
		if item.RemotePath != "" || item.Path != "" {
			return WebhookFileItem{}, validation.New("file_name", "file_name 不能为空")
		}
		return WebhookFileItem{}, validation.New("remote_path", "remote_path、path + file_name 或 file_id 至少需要提供一组")
	}

	// 在 RemotePath 与非 115 FileID 全部拆分后再校验 file_name，防止路径穿越、分隔符与空白名绕过。
	if item.FileName != "" || item.Path != "" || item.RemotePath != "" || sourceType != models.SourceType115 {
		if err := validateWebhookFileName(sourceType, item.FileName); err != nil {
			return WebhookFileItem{}, err
		}
	}
	if sourceType != models.SourceType115 && item.Path == "" {
		return WebhookFileItem{}, validation.New("remote_path", "远端路径无效")
	}

	if item.Path != "" && remoteRoot != "" {
		if !RemotePathWithinForSource(sourceType, item.Path, remoteRoot) {
			return WebhookFileItem{}, validation.New("remote_path", "远端路径不在同步远端目录下")
		}
		if item.FileName != "" {
			joinedRemote := JoinRemotePath(sourceType, item.Path, item.FileName)
			if !RemotePathWithinForSource(sourceType, joinedRemote, remoteRoot) {
				return WebhookFileItem{}, validation.New("remote_path", "远端路径不在同步远端目录下")
			}
		}
	}
	return item, nil
}

func canonicalWebhookItemKey(sourceType models.SourceType, action string, item WebhookFileItem) string {
	normPath := ""
	if item.Path != "" {
		normPath = NormalizeRemotePathForSource(sourceType, item.Path)
	}
	return models.BuildStrmRequestHash("webhook:item", action, item.FileID, item.PickCode, normPath, item.FileName)
}

func encodeWebhookBatchSnapshot(contentHash string, taskIDByKey map[string]uint) (string, error) {
	encoded, err := json.Marshal(webhookBatchIdempotencySnapshot{
		Version:     webhookBatchSnapshotVersion,
		ContentHash: contentHash,
		TaskIDByKey: taskIDByKey,
	})
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func parseWebhookBatchSnapshot(raw string) (*webhookBatchIdempotencySnapshot, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, false
	}
	var snap webhookBatchIdempotencySnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return nil, false
	}
	if snap.Version != webhookBatchSnapshotVersion || snap.ContentHash == "" || len(snap.TaskIDByKey) == 0 {
		return nil, false
	}
	return &snap, true
}

func replayWebhookBatchFromSnapshot(
	snap *webhookBatchIdempotencySnapshot,
	batchContentHash string,
	prepared []preparedBatchItem,
	results []WebhookItemResult,
) error {
	if snap == nil || snap.ContentHash != batchContentHash {
		return ErrIdempotencyKeyConflict
	}
	for _, p := range prepared {
		if snap.TaskIDByKey[p.canonicalKey] == 0 {
			return ErrIdempotencyKeyConflict
		}
	}
	for _, p := range prepared {
		results[p.index] = WebhookItemResult{
			Index:    p.index,
			Accepted: true,
			Reused:   true,
			TaskID:   snap.TaskIDByKey[p.canonicalKey],
		}
	}
	return nil
}

func replayWebhookBatchFromReceipt(
	tx *gorm.DB,
	rec *models.StrmWebhookRequest,
	sourceType models.SourceType,
	req WebhookFileBatchRequest,
	batchContentHash string,
	prepared []preparedBatchItem,
	seenKeys map[string]struct{},
	results []WebhookItemResult,
) (uint, string, error) {
	if rec == nil || rec.ContentHash != batchContentHash ||
		rec.DownloadMeta != req.DownloadMeta || rec.RefreshEmby != req.RefreshMediaServers {
		return 0, "", ErrIdempotencyKeyConflict
	}
	if snap, ok := parseWebhookBatchSnapshot(rec.SnapshotJson); ok {
		if err := replayWebhookBatchFromSnapshot(snap, batchContentHash, prepared, results); err != nil {
			return 0, "", err
		}
		return rec.ParentTaskId, rec.RequestId, nil
	}
	if rec.ParentTaskId > 0 {
		var parent models.StrmGenerationTask
		if err := tx.First(&parent, rec.ParentTaskId).Error; err != nil {
			return 0, "", err
		}
		if err := replayWebhookBatchFromParent(tx, &parent, sourceType, req, batchContentHash, prepared, seenKeys, results); err != nil {
			return 0, "", err
		}
		reqID := rec.RequestId
		if reqID == "" {
			reqID = parent.RequestId
		}
		return parent.ID, reqID, nil
	}
	return 0, "", ErrIdempotencyKeyConflict
}

func buildBatchSnapshotAndTaskIDs(
	existingSnapshot string,
	batchContentHash string,
	prepared []preparedBatchItem,
	results []WebhookItemResult,
) (string, []uint, error) {
	seenIDs := make(map[uint]struct{}, len(prepared))
	taskIDs := make([]uint, 0, len(prepared))
	taskIDByKey := make(map[string]uint, len(prepared))
	for _, p := range prepared {
		tid := results[p.index].TaskID
		if tid == 0 {
			continue
		}
		taskIDByKey[p.canonicalKey] = tid
		if _, ok := seenIDs[tid]; !ok {
			seenIDs[tid] = struct{}{}
			taskIDs = append(taskIDs, tid)
		}
	}
	slices.Sort(taskIDs)
	if snap, ok := parseWebhookBatchSnapshot(existingSnapshot); ok && snap.ContentHash == batchContentHash {
		return existingSnapshot, taskIDs, nil
	}
	encoded, err := encodeWebhookBatchSnapshot(batchContentHash, taskIDByKey)
	if err != nil {
		return "", nil, fmt.Errorf("编码批量 STRM 幂等快照失败：%w", err)
	}
	return encoded, taskIDs, nil
}

func replayWebhookBatchFromParent(
	tx *gorm.DB,
	existingParent *models.StrmGenerationTask,
	sourceType models.SourceType,
	req WebhookFileBatchRequest,
	batchContentHash string,
	prepared []preparedBatchItem,
	seenKeys map[string]struct{},
	results []WebhookItemResult,
) error {
	if existingParent.DownloadMeta != req.DownloadMeta || existingParent.RefreshEmby != req.RefreshMediaServers {
		return ErrIdempotencyKeyConflict
	}
	if snap, ok := parseWebhookBatchSnapshot(existingParent.RemotePathsStr); ok {
		return replayWebhookBatchFromSnapshot(snap, batchContentHash, prepared, results)
	}
	existingChildren, err := getWebhookChildrenWithDB(tx, existingParent.ID)
	if err != nil {
		return err
	}
	childByKey := make(map[string]models.StrmGenerationTask, len(existingChildren))
	for _, child := range existingChildren {
		k := canonicalKeyFromTask(sourceType, &child)
		if _, exists := childByKey[k]; !exists {
			childByKey[k] = child
		}
		if _, inIncoming := seenKeys[k]; !inIncoming {
			return ErrIdempotencyKeyConflict
		}
	}
	for _, p := range prepared {
		if _, ok := childByKey[p.canonicalKey]; !ok {
			return ErrIdempotencyKeyConflict
		}
	}
	for _, p := range prepared {
		child := childByKey[p.canonicalKey]
		results[p.index] = WebhookItemResult{
			Index:    p.index,
			Accepted: true,
			Reused:   true,
			TaskID:   child.ID,
		}
	}
	return nil
}

func canonicalKeyFromTask(sourceType models.SourceType, task *models.StrmGenerationTask) string {
	action := WebhookFileActionUpsert
	if task.TaskType == models.StrmGenerationTaskTypeFileDelete {
		action = WebhookFileActionDelete
	}
	return canonicalWebhookItemKey(sourceType, action, WebhookFileItem{
		FileID:   task.FileId,
		PickCode: task.PickCode,
		Path:     task.Path,
		FileName: task.FileName,
	})
}

func webhookIdempotencyHash(scope string, syncPathID uint, idempotencyKey string) string {
	return models.BuildStrmRequestHash("webhook:idem", scope, fmt.Sprint(syncPathID), idempotencyKey)
}

func webhookFileIdempotencyHash(syncPathID uint, ruleID uint, idempotencyKey string) string {
	if syncPathID == 0 && ruleID > 0 {
		return models.BuildStrmRequestHash("webhook:idem", "file", fmt.Sprintf("rule:%d", ruleID), idempotencyKey)
	}
	return webhookIdempotencyHash("file", syncPathID, idempotencyKey)
}

func webhookFileContentHash(syncPathID uint, ruleID uint, taskType models.StrmGenerationTaskType, downloadMeta, refreshMedia bool, item WebhookFileItem) string {
	return models.BuildStrmRequestHash(
		"webhook:file",
		fmt.Sprint(syncPathID),
		fmt.Sprint(ruleID),
		string(taskType),
		fmt.Sprint(downloadMeta),
		fmt.Sprint(refreshMedia),
		item.FileID,
		item.PickCode,
		item.Path,
		item.FileName,
	)
}

func webhookBatchContentHash(syncPathID uint, downloadMeta, refreshMedia bool, sortedCanonicalKeys []string) string {
	fields := make([]string, 0, 3+len(sortedCanonicalKeys))
	fields = append(fields,
		fmt.Sprint(syncPathID),
		fmt.Sprint(downloadMeta),
		fmt.Sprint(refreshMedia),
	)
	fields = append(fields, sortedCanonicalKeys...)
	return models.BuildStrmRequestHash("webhook:batch", fields...)
}

func webhookBatchChildHash(syncPathID, parentTaskID uint, taskType models.StrmGenerationTaskType, downloadMeta, refreshMedia bool, canonicalKey string) string {
	return models.BuildStrmRequestHash(
		"webhook:batch_item",
		fmt.Sprint(syncPathID),
		fmt.Sprint(parentTaskID),
		string(taskType),
		fmt.Sprint(downloadMeta),
		fmt.Sprint(refreshMedia),
		canonicalKey,
	)
}

func webhookDirectoryContentHash(syncPathID uint, downloadMeta, refreshMedia bool, directoryID, directoryPath string) string {
	return models.BuildStrmRequestHash(
		"webhook:directory",
		fmt.Sprint(syncPathID),
		fmt.Sprint(downloadMeta),
		fmt.Sprint(refreshMedia),
		directoryID,
		directoryPath,
	)
}

func newWebhookChildTask(syncPath *models.SyncPath, parentID uint, requestID string, downloadMeta, refreshMedia bool, taskType models.StrmGenerationTaskType, item WebhookFileItem, requestHash string) *models.StrmGenerationTask {
	return &models.StrmGenerationTask{
		Source:       models.StrmGenerationSourceWebhook,
		TaskType:     taskType,
		ParentTaskId: parentID,
		SyncPathId:   syncPath.ID,
		RequestId:    requestID,
		AccountId:    syncPath.AccountId,
		DownloadMeta: downloadMeta,
		RefreshEmby:  refreshMedia,
		FileId:       item.FileID,
		ParentId:     item.ParentID,
		PickCode:     item.PickCode,
		Path:         item.Path,
		FileName:     item.FileName,
		FileSize:     item.FileSize,
		Sha1:         item.Sha1,
		Mtime:        item.Mtime,
		Status:       models.StrmGenerationStatusPending,
		RequestHash:  requestHash,
	}
}

type webhookPathNamePair struct {
	path     string
	fileName string
}

func isSQLiteDB(tx *gorm.DB) bool {
	return tx != nil && tx.Dialector != nil && tx.Dialector.Name() == "sqlite"
}

func appendUniqueStrmTasksByID(dst []models.StrmGenerationTask, seen map[uint]struct{}, rows []models.StrmGenerationTask) []models.StrmGenerationTask {
	for _, row := range rows {
		if _, ok := seen[row.ID]; ok {
			continue
		}
		seen[row.ID] = struct{}{}
		dst = append(dst, row)
	}
	return dst
}

func findActiveStandaloneTasksForBatchItems(
	tx *gorm.DB,
	syncPathID uint,
	ruleID uint,
	sourceType models.SourceType,
	downloadMeta bool,
	refreshMedia bool,
	items []preparedBatchItem,
) (map[int]models.StrmGenerationTask, error) {
	matched := make(map[int]models.StrmGenerationTask)
	if tx == nil || len(items) == 0 {
		return matched, nil
	}
	taskTypeSet := make(map[models.StrmGenerationTaskType]struct{}, 2)
	taskTypes := make([]models.StrmGenerationTaskType, 0, 2)
	fileIDSet := make(map[string]struct{}, len(items))
	fileIDs := make([]string, 0, len(items))
	pairSet := make(map[webhookPathNamePair]struct{}, len(items))
	pairs := make([]webhookPathNamePair, 0, len(items))
	for _, p := range items {
		if _, ok := taskTypeSet[p.taskType]; !ok {
			taskTypeSet[p.taskType] = struct{}{}
			taskTypes = append(taskTypes, p.taskType)
		}
		if fid := strings.TrimSpace(p.item.FileID); fid != "" {
			if _, ok := fileIDSet[fid]; !ok {
				fileIDSet[fid] = struct{}{}
				fileIDs = append(fileIDs, fid)
			}
		}
		if p.item.Path != "" && p.item.FileName != "" {
			normPath := NormalizeRemotePathForSource(sourceType, p.item.Path)
			pair := webhookPathNamePair{path: normPath, fileName: p.item.FileName}
			if _, ok := pairSet[pair]; !ok {
				pairSet[pair] = struct{}{}
				pairs = append(pairs, pair)
			}
		}
	}
	if len(fileIDs) == 0 && len(pairs) == 0 {
		return matched, nil
	}

	buildBaseQuery := func(preferFileIDIndex bool) *gorm.DB {
		q := tx.Model(&models.StrmGenerationTask{})
		if preferFileIDIndex && isSQLiteDB(tx) {
			// 未执行 ANALYZE 时避免 SQLite 在等权单列索引间退化到 sync_path_id 全量扫描。
			q = q.Where("+sync_path_id = ? AND COALESCE(parent_task_id, 0) = 0 AND download_meta = ? AND refresh_media_servers = ?",
				syncPathID, downloadMeta, refreshMedia).
				Where("+task_type IN ?", taskTypes)
		} else {
			q = q.Where("sync_path_id = ? AND COALESCE(parent_task_id, 0) = 0 AND download_meta = ? AND refresh_media_servers = ?",
				syncPathID, downloadMeta, refreshMedia).
				Where("task_type IN ?", taskTypes)
		}
		// 使用与部分索引 idx_strm_gen_active_path_name 一致的字面量状态谓词，保证 SQLite 与 PostgreSQL 均可命中部分索引。
		q = q.Where(models.StrmGenerationActivePathPredicateSQL)
		if ruleID > 0 {
			q = q.Where("directory_upload_rule_id = ?", ruleID)
		} else {
			q = q.Where("directory_upload_rule_id IS NULL OR directory_upload_rule_id = 0")
		}
		return q
	}

	seenIDs := make(map[uint]struct{}, len(items))
	rows := make([]models.StrmGenerationTask, 0, len(items))

	// 1. 拆分 OR：优先按 file_id 批量查活跃独立任务（走 idx_strm_generation_tasks_file_id）。
	if len(fileIDs) > 0 {
		var fileIDRows []models.StrmGenerationTask
		if err := buildBaseQuery(true).
			Where("file_id <> '' AND file_id IN ?", fileIDs).
			Find(&fileIDRows).Error; err != nil {
			return nil, err
		}
		rows = appendUniqueStrmTasksByID(rows, seenIDs, fileIDRows)
	}

	// 2. 仅对尚未由 file_id 找到无冲突匹配的条目按 (sync_path_id, path, file_name) 查部分索引。
	var remainingPairs []webhookPathNamePair
	if len(pairs) > 0 {
		if len(rows) == 0 {
			remainingPairs = pairs
		} else {
			slices.SortFunc(rows, func(a, b models.StrmGenerationTask) int {
				return cmp.Compare(a.ID, b.ID)
			})
			byFileIDFast := make(map[string][]models.StrmGenerationTask, len(rows))
			for _, row := range rows {
				if rowFileID := strings.TrimSpace(row.FileId); rowFileID != "" {
					key := string(row.TaskType) + "\x00" + rowFileID
					byFileIDFast[key] = append(byFileIDFast[key], row)
				}
			}
			remSet := make(map[webhookPathNamePair]struct{}, len(pairs))
			for _, p := range items {
				if p.item.Path == "" || p.item.FileName == "" {
					continue
				}
				matchedByFID := false
				if fid := strings.TrimSpace(p.item.FileID); fid != "" {
					for _, row := range byFileIDFast[string(p.taskType)+"\x00"+fid] {
						if !webhookTaskConflictsWithItem(sourceType, row, p.item) {
							matchedByFID = true
							break
						}
					}
				}
				if !matchedByFID {
					normPath := NormalizeRemotePathForSource(sourceType, p.item.Path)
					pair := webhookPathNamePair{path: normPath, fileName: p.item.FileName}
					if _, ok := remSet[pair]; !ok {
						remSet[pair] = struct{}{}
						remainingPairs = append(remainingPairs, pair)
					}
				}
			}
		}
	}

	if len(remainingPairs) > 0 {
		for start := 0; start < len(remainingPairs); start += MaxWebhookBatchSize {
			chunk := remainingPairs[start:min(start+MaxWebhookBatchSize, len(remainingPairs))]
			q := buildBaseQuery(false)
			if len(chunk) == 1 {
				q = q.Where("path = ? AND file_name = ?", chunk[0].path, chunk[0].fileName)
			} else {
				var expr strings.Builder
				expr.WriteString("(path, file_name) IN (VALUES ")
				args := make([]any, 0, len(chunk)*2)
				for i, pair := range chunk {
					if i > 0 {
						expr.WriteString(", ")
					}
					expr.WriteString("(CAST(? AS TEXT), CAST(? AS TEXT))")
					args = append(args, pair.path, pair.fileName)
				}
				expr.WriteByte(')')
				q = q.Where(expr.String(), args...)
			}
			var pathRows []models.StrmGenerationTask
			if err := q.Find(&pathRows).Error; err != nil {
				return nil, err
			}
			rows = appendUniqueStrmTasksByID(rows, seenIDs, pathRows)
		}
	}

	if len(rows) == 0 {
		return matched, nil
	}
	slices.SortFunc(rows, func(a, b models.StrmGenerationTask) int {
		return cmp.Compare(a.ID, b.ID)
	})

	byFileID := make(map[string][]models.StrmGenerationTask, len(rows))
	byPathName := make(map[string][]models.StrmGenerationTask, len(rows))
	for _, row := range rows {
		if rowFileID := strings.TrimSpace(row.FileId); rowFileID != "" {
			key := string(row.TaskType) + "\x00" + rowFileID
			byFileID[key] = append(byFileID[key], row)
		}
		if row.Path != "" && row.FileName != "" {
			normPath := NormalizeRemotePathForSource(sourceType, row.Path)
			key := string(row.TaskType) + "\x00" + normPath + "\x00" + row.FileName
			byPathName[key] = append(byPathName[key], row)
		}
	}
	for _, p := range items {
		found := false
		if fid := strings.TrimSpace(p.item.FileID); fid != "" {
			for _, row := range byFileID[string(p.taskType)+"\x00"+fid] {
				if webhookTaskConflictsWithItem(sourceType, row, p.item) {
					continue
				}
				matched[p.index] = row
				found = true
				break
			}
			if found {
				continue
			}
		}
		if p.item.Path != "" && p.item.FileName != "" {
			normPath := NormalizeRemotePathForSource(sourceType, p.item.Path)
			for _, row := range byPathName[string(p.taskType)+"\x00"+normPath+"\x00"+p.item.FileName] {
				if webhookTaskConflictsWithItem(sourceType, row, p.item) {
					continue
				}
				matched[p.index] = row
				break
			}
		}
	}
	return matched, nil
}

func baiduWebhookIdentity(fileID, pickCode, fileName string) (objectID, pathID string) {
	objectID = pickCode
	if fileID == "" {
		return objectID, ""
	}
	if isBaiduObjectIDCandidate(fileID, fileName) {
		if objectID == "" {
			objectID = fileID
		}
		return objectID, ""
	}
	return objectID, NormalizeRemotePathForSource(models.SourceTypeBaiduPan, fileID)
}

// webhookTaskConflictsWithItem 按存储来源判断既有活跃任务与新 Webhook 条目是否存在明确身份冲突，
// 防止同路径文件被替换后，跨模式去重误复用旧版本任务而静默丢弃新版本的 upsert 或 file_delete。
func webhookTaskConflictsWithItem(sourceType models.SourceType, row models.StrmGenerationTask, item WebhookFileItem) bool {
	rowFileID := strings.TrimSpace(row.FileId)
	rowPickCode := strings.TrimSpace(row.PickCode)
	itemFileID := strings.TrimSpace(item.FileID)
	itemPickCode := strings.TrimSpace(item.PickCode)

	switch sourceType {
	case models.SourceTypeBaiduPan:
		if rowPickCode != "" && itemPickCode != "" && rowPickCode != itemPickCode {
			return true
		}
		rowObjID, rowPathID := baiduWebhookIdentity(rowFileID, rowPickCode, row.FileName)
		itemObjID, itemPathID := baiduWebhookIdentity(itemFileID, itemPickCode, item.FileName)
		if rowObjID != "" && itemObjID != "" && rowObjID != itemObjID {
			return true
		}
		if rowPathID != "" && itemPathID != "" && rowPathID != itemPathID {
			return true
		}
		return false
	case models.SourceTypeOpenList:
		if rowPickCode != "" && itemPickCode != "" && rowPickCode != itemPickCode {
			return true
		}
		if rowFileID != "" && itemFileID != "" &&
			NormalizeRemotePathForSource(models.SourceTypeOpenList, rowFileID) != NormalizeRemotePathForSource(models.SourceTypeOpenList, itemFileID) {
			return true
		}
		return false
	case models.SourceTypeLocal:
		if rowPickCode != "" && itemPickCode != "" && rowPickCode != itemPickCode {
			return true
		}
		if rowFileID != "" && itemFileID != "" {
			normRow := NormalizeRemotePathForSource(models.SourceTypeLocal, rowFileID)
			normItem := NormalizeRemotePathForSource(models.SourceTypeLocal, itemFileID)
			if !models.SameSyncFileLocalPath(normRow, normItem) {
				return true
			}
		}
		return false
	default:
		if rowFileID != "" && itemFileID != "" && rowFileID != itemFileID {
			return true
		}
		if rowPickCode != "" && itemPickCode != "" && rowPickCode != itemPickCode {
			return true
		}
		return false
	}
}

func findActiveWebhookBatchChildByItem(tx *gorm.DB, syncPathID uint, ruleID uint, sourceType models.SourceType, taskType models.StrmGenerationTaskType, downloadMeta, refreshMedia bool, item WebhookFileItem) (*models.StrmGenerationTask, bool, error) {
	if tx == nil || syncPathID == 0 || ruleID > 0 {
		return nil, false, nil
	}
	fileID := strings.TrimSpace(item.FileID)
	normPath := ""
	if item.Path != "" {
		normPath = NormalizeRemotePathForSource(sourceType, item.Path)
	}
	if fileID == "" && (normPath == "" || item.FileName == "") {
		return nil, false, nil
	}

	// 1. 拆分 OR：优先按 file_id 索引查找活跃批量子任务，避免 OR 导致索引失效。
	if fileID != "" {
		q := tx.Model(&models.StrmGenerationTask{})
		if isSQLiteDB(tx) {
			q = q.Where("+sync_path_id = ? AND +task_type = ? AND parent_task_id > 0 AND download_meta = ? AND refresh_media_servers = ?",
				syncPathID, taskType, downloadMeta, refreshMedia)
		} else {
			q = q.Where("sync_path_id = ? AND task_type = ? AND parent_task_id > 0 AND download_meta = ? AND refresh_media_servers = ?",
				syncPathID, taskType, downloadMeta, refreshMedia)
		}
		var rows []models.StrmGenerationTask
		if err := q.Where("directory_upload_rule_id IS NULL OR directory_upload_rule_id = 0").
			Where(models.StrmGenerationActivePathPredicateSQL).
			Where("file_id = ?", fileID).
			Order("id ASC").
			Find(&rows).Error; err != nil {
			return nil, false, err
		}
		for i := range rows {
			if !webhookTaskConflictsWithItem(sourceType, rows[i], item) {
				matched := rows[i]
				return &matched, true, nil
			}
		}
	}

	// 2. 未命中无冲突 file_id 时，按 (sync_path_id, path, file_name) 直接走部分索引 idx_strm_gen_active_path_name。
	if normPath != "" && item.FileName != "" {
		var rows []models.StrmGenerationTask
		if err := tx.Model(&models.StrmGenerationTask{}).
			Where("sync_path_id = ? AND path = ? AND file_name = ? AND task_type = ? AND parent_task_id > 0 AND download_meta = ? AND refresh_media_servers = ?",
				syncPathID, normPath, item.FileName, taskType, downloadMeta, refreshMedia).
			Where("directory_upload_rule_id IS NULL OR directory_upload_rule_id = 0").
			Where(models.StrmGenerationActivePathPredicateSQL).
			Order("id ASC").
			Find(&rows).Error; err != nil {
			return nil, false, err
		}
		for i := range rows {
			if !webhookTaskConflictsWithItem(sourceType, rows[i], item) {
				matched := rows[i]
				return &matched, true, nil
			}
		}
	}

	return nil, false, nil
}

func getWebhookChildrenWithDB(tx *gorm.DB, parentID uint) ([]models.StrmGenerationTask, error) {
	var children []models.StrmGenerationTask
	if err := tx.Where("parent_task_id = ?", parentID).Order("id ASC").Find(&children).Error; err != nil {
		return nil, err
	}
	return children, nil
}

func newWebhookRequestID() string {
	return "strm_" + helpers.RandStr(16)
}

func webhookPublicValidationMessage(err error) string {
	if vErr, ok := errors.AsType[validation.Error](err); ok {
		return vErr.Message
	}
	return "STRM 项参数校验失败"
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

func withSQLiteLockRetry(fn func() error) error {
	var err error
	for attempt := range webhookBatchTxMaxAttempts {
		err = fn()
		if err == nil {
			return nil
		}
		if !isWebhookRetryableSQLiteLockError(err) || attempt == webhookBatchTxMaxAttempts-1 {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * webhookBatchTxRetryDelay)
	}
	return err
}

func isWebhookRetryableSQLiteLockError(err error) bool {
	if err == nil {
		return false
	}
	type sqliteError interface {
		error
		Code() int
	}
	sqliteErr, ok := errors.AsType[sqliteError](err)
	if !ok {
		return false
	}
	switch sqliteErr.Code() & 0xff {
	case 5, 6: // SQLITE_BUSY、SQLITE_LOCKED
		return true
	default:
		return false
	}
}
