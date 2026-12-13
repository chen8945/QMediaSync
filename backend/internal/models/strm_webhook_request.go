package models

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"qmediasync/internal/db"
)

// StrmWebhookRequest 保存 STRM Webhook 请求的活跃幂等键绑定与全复用批次可查询回执映射。
type StrmWebhookRequest struct {
	BaseModel
	RequestId             string `json:"request_id" gorm:"column:request_id;size:128;index"`
	IdempotencyHash       string `json:"idempotency_hash" gorm:"column:idempotency_hash;size:255;uniqueIndex:idx_strm_webhook_requests_idem_hash,where:idempotency_hash <> ''"`
	Scope                 string `json:"scope" gorm:"column:scope;size:32;index"`
	SyncPathId            uint   `json:"sync_path_id" gorm:"column:sync_path_id;index"`
	DirectoryUploadRuleId *uint  `json:"directory_upload_rule_id,omitempty" gorm:"column:directory_upload_rule_id;index"`
	AccountId             uint   `json:"account_id" gorm:"column:account_id;index"`
	DownloadMeta          bool   `json:"download_meta" gorm:"column:download_meta;default:false"`
	RefreshEmby           bool   `json:"refresh_media_servers" gorm:"column:refresh_media_servers;default:false"`
	ContentHash           string `json:"content_hash" gorm:"column:content_hash;size:255;index"`
	ParentTaskId          uint   `json:"parent_task_id" gorm:"column:parent_task_id;index"`
	TaskIdsJson           string `json:"-" gorm:"column:task_ids_json;type:text;default:'[]'"`
	SnapshotJson          string `json:"-" gorm:"column:snapshot_json;type:text;default:''"`
}

func (*StrmWebhookRequest) TableName() string {
	return "strm_webhook_requests"
}

func activeStrmGenerationStatuses() []StrmGenerationStatus {
	return []StrmGenerationStatus{
		StrmGenerationStatusPending,
		StrmGenerationStatusRunning,
		StrmGenerationStatusFinalizing,
		StrmGenerationStatusWaitingChildren,
	}
}

func normalizeUniqueTaskIDs(ids []uint) []uint {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[uint]struct{}, len(ids))
	out := make([]uint, 0, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// GetTaskIDs 解析去重升序的任务 ID 列表。
func (r *StrmWebhookRequest) GetTaskIDs() []uint {
	if r == nil || strings.TrimSpace(r.TaskIdsJson) == "" {
		return nil
	}
	var ids []uint
	if err := json.Unmarshal([]byte(r.TaskIdsJson), &ids); err != nil {
		return nil
	}
	return normalizeUniqueTaskIDs(ids)
}

// SetTaskIDs 持久化去重升序的任务 ID 列表。
func (r *StrmWebhookRequest) SetTaskIDs(ids []uint) {
	if r == nil {
		return
	}
	normalized := normalizeUniqueTaskIDs(ids)
	if len(normalized) == 0 {
		r.TaskIdsJson = "[]"
		return
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		r.TaskIdsJson = "[]"
		return
	}
	r.TaskIdsJson = string(raw)
}

// AssociatedTaskIDs 返回用于活跃状态判定与清理保护的全部关联任务 ID（含 ParentTaskId 与 TaskIds）。
func (r *StrmWebhookRequest) AssociatedTaskIDs() []uint {
	if r == nil {
		return nil
	}
	ids := r.GetTaskIDs()
	if r.ParentTaskId > 0 {
		ids = append(ids, r.ParentTaskId)
	}
	return normalizeUniqueTaskIDs(ids)
}

// FindStrmWebhookRequestByIdempotencyHash 在事务中按活跃幂等键哈希查找请求记录。
func FindStrmWebhookRequestByIdempotencyHash(tx *gorm.DB, idemHash string) (*StrmWebhookRequest, bool, error) {
	if tx == nil {
		return nil, false, errors.New("数据库连接为空")
	}
	if idemHash == "" {
		return nil, false, nil
	}
	var rec StrmWebhookRequest
	err := tx.Where("idempotency_hash = ?", idemHash).First(&rec).Error
	if err == nil {
		return &rec, true, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	return nil, false, err
}

// FindLatestActiveStrmWebhookBatchReceipt 查找最近一条仍关联活跃任务的全复用批量请求回执。
func FindLatestActiveStrmWebhookBatchReceipt(tx *gorm.DB, contentHash string) (*StrmWebhookRequest, bool, error) {
	if tx == nil {
		return nil, false, errors.New("数据库连接为空")
	}
	if contentHash == "" {
		return nil, false, nil
	}
	var rows []StrmWebhookRequest
	if err := tx.Where("scope = ? AND parent_task_id = 0 AND content_hash = ?", "batch", contentHash).
		Order("id DESC").
		Limit(16).
		Find(&rows).Error; err != nil {
		return nil, false, err
	}
	for i := range rows {
		active, err := HasActiveStrmGenerationTasks(tx, rows[i].AssociatedTaskIDs())
		if err != nil {
			return nil, false, err
		}
		if active {
			rec := rows[i]
			return &rec, true, nil
		}
	}
	return nil, false, nil
}

// GetStrmWebhookRequestByRequestID 按 request_id 读取最早写入的 Webhook 请求映射记录。
func GetStrmWebhookRequestByRequestID(ctx context.Context, requestID string) (*StrmWebhookRequest, error) {
	reqID := strings.TrimSpace(requestID)
	if reqID == "" {
		return nil, gorm.ErrRecordNotFound
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var rec StrmWebhookRequest
	if err := db.Db.WithContext(ctx).
		Where("request_id = ?", reqID).
		Order("id ASC").
		First(&rec).Error; err != nil {
		return nil, err
	}
	return &rec, nil
}

// GetStrmGenerationTasksByIDs 按任务 ID 集合升序批量读取 STRM 生成任务。
func GetStrmGenerationTasksByIDs(ctx context.Context, ids []uint) ([]StrmGenerationTask, error) {
	uniqueIDs := normalizeUniqueTaskIDs(ids)
	if len(uniqueIDs) == 0 {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var tasks []StrmGenerationTask
	if err := db.Db.WithContext(ctx).
		Where("id IN ?", uniqueIDs).
		Order("id ASC").
		Find(&tasks).Error; err != nil {
		return nil, err
	}
	return tasks, nil
}

// HasActiveStrmGenerationTasks 检查给定任务 ID 集合中是否仍有处于活跃状态的 STRM 生成任务。
func HasActiveStrmGenerationTasks(tx *gorm.DB, taskIDs []uint) (bool, error) {
	if tx == nil {
		return false, errors.New("数据库连接为空")
	}
	uniqueIDs := normalizeUniqueTaskIDs(taskIDs)
	if len(uniqueIDs) == 0 {
		return false, nil
	}
	var count int64
	if err := tx.Model(&StrmGenerationTask{}).
		Where("id IN ? AND status IN ?", uniqueIDs, activeStrmGenerationStatuses()).
		Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// ReleaseStrmWebhookRequestIdempotencyHash 释放终态请求记录上的活跃幂等键（置为空串）。
func ReleaseStrmWebhookRequestIdempotencyHash(tx *gorm.DB, id uint, idemHash string) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	if id == 0 || idemHash == "" {
		return nil
	}
	return tx.Model(&StrmWebhookRequest{}).
		Where("id = ? AND idempotency_hash = ?", id, idemHash).
		Update("idempotency_hash", "").Error
}

// BindStrmWebhookRequest 原子写入 Webhook 请求映射或绑定活跃幂等键。
// 若相同 IdempotencyHash 已被仍关联活跃任务的记录占用，返回 (existing, true, nil)；
// 若冲突记录关联任务已全部终态，自动释放旧幂等键并重试插入。
func BindStrmWebhookRequest(tx *gorm.DB, rec *StrmWebhookRequest) (*StrmWebhookRequest, bool, error) {
	if tx == nil {
		return nil, false, errors.New("数据库连接为空")
	}
	if rec == nil {
		return nil, false, errors.New("STRM Webhook 请求记录为空")
	}
	if strings.TrimSpace(rec.TaskIdsJson) == "" {
		rec.TaskIdsJson = "[]"
	}
	if rec.IdempotencyHash == "" {
		if err := tx.Create(rec).Error; err != nil {
			return nil, false, err
		}
		return rec, false, nil
	}
	for range 4 {
		rec.ID = 0
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(rec)
		if res.Error != nil {
			return nil, false, res.Error
		}
		if res.RowsAffected > 0 {
			return rec, false, nil
		}
		rec.ID = 0
		existing, found, err := FindStrmWebhookRequestByIdempotencyHash(tx, rec.IdempotencyHash)
		if err != nil {
			return nil, false, err
		}
		if !found {
			continue
		}
		active, err := HasActiveStrmGenerationTasks(tx, existing.AssociatedTaskIDs())
		if err != nil {
			return nil, false, err
		}
		if active {
			return existing, true, nil
		}
		if err := ReleaseStrmWebhookRequestIdempotencyHash(tx, existing.ID, rec.IdempotencyHash); err != nil {
			return nil, false, err
		}
	}
	return nil, false, errors.New("STRM Webhook 幂等键并发绑定失败")
}
