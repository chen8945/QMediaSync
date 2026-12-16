package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync/atomic"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// StrmGenerationSource 是 STRM 生成任务来源。
type StrmGenerationSource string

const (
	StrmGenerationSourceUploadCompleted StrmGenerationSource = "upload_completed"
	StrmGenerationSourceWebhook         StrmGenerationSource = "webhook"
	StrmGenerationSourceRemoteExists    StrmGenerationSource = "remote_exists"
	StrmGenerationSourceScrape          StrmGenerationSource = "scrape"
	StrmGenerationSourceManual          StrmGenerationSource = "manual"
)

// StrmGenerationTaskType 是 STRM 生成任务类型。
type StrmGenerationTaskType string

const (
	StrmGenerationTaskTypeFile          StrmGenerationTaskType = "file"
	StrmGenerationTaskTypeFileDelete    StrmGenerationTaskType = "file_delete"
	StrmGenerationTaskTypeDirectoryScan StrmGenerationTaskType = "directory_scan"
	StrmGenerationTaskTypeBatchFiles    StrmGenerationTaskType = "batch_files"
)

// STRM 任务取消相关哨兵错误。
var (
	ErrStrmGenerationTaskNotCancellable = errors.New("STRM 生成任务已结束，无法取消")
	ErrStrmGenerationTaskCancelled      = errors.New("STRM 生成任务已取消")
)

type strmGenerationEnqueueHook struct{ notify func() }

var strmGenerationEnqueued atomic.Pointer[strmGenerationEnqueueHook]

// SetStrmGenerationEnqueueHook 注册任务入队后的事件唤醒回调。
func SetStrmGenerationEnqueueHook(notify func()) {
	if notify == nil {
		strmGenerationEnqueued.Store(nil)
		return
	}
	strmGenerationEnqueued.Store(&strmGenerationEnqueueHook{notify: notify})
}

// NotifyStrmGenerationEnqueued 触发已注册的 STRM 生成队列唤醒回调。
func NotifyStrmGenerationEnqueued() {
	if hook := strmGenerationEnqueued.Load(); hook != nil && hook.notify != nil {
		hook.notify()
	}
}

// StrmGenerationStatus 是 STRM 生成任务状态。
type StrmGenerationStatus string

const (
	StrmGenerationStatusPending         StrmGenerationStatus = "pending"
	StrmGenerationStatusRunning         StrmGenerationStatus = "running"
	StrmGenerationStatusFinalizing      StrmGenerationStatus = "finalizing"
	StrmGenerationStatusWaitingChildren StrmGenerationStatus = "waiting_children"
	StrmGenerationStatusCompleted       StrmGenerationStatus = "completed"
	StrmGenerationStatusSkipped         StrmGenerationStatus = "skipped"
	StrmGenerationStatusFailed          StrmGenerationStatus = "failed"
	StrmGenerationStatusCancelled       StrmGenerationStatus = "cancelled"
)

// StrmGenerationTask 保存上传完成或 Webhook 触发的 STRM 生成任务。
type StrmGenerationTask struct {
	BaseModel
	Source                StrmGenerationSource   `json:"source" gorm:"size:32;index"`
	TaskType              StrmGenerationTaskType `json:"task_type" gorm:"size:32;index"`
	ParentTaskId          uint                   `json:"parent_task_id" gorm:"index"`
	UploadTaskId          uint                   `json:"upload_task_id" gorm:"index"`
	SyncPathId            uint                   `json:"sync_path_id" gorm:"index"`
	DirectoryUploadRuleId *uint                  `json:"directory_upload_rule_id,omitempty" gorm:"column:directory_upload_rule_id;index"`
	RequestId             string                 `json:"request_id,omitempty" gorm:"column:request_id;size:128;index"`
	AccountId             uint                   `json:"account_id" gorm:"index"`
	LocalTargetDir        string                 `json:"local_target_dir,omitempty" gorm:"column:local_target_dir;type:text;default:''"`

	DownloadMeta bool `json:"download_meta" gorm:"default:false"`
	RefreshEmby  bool `json:"refresh_emby" gorm:"column:refresh_media_servers;default:false"`

	FileId         string `json:"file_id" gorm:"size:128;index"`
	ParentId       string `json:"parent_id" gorm:"size:128"`
	PickCode       string `json:"pick_code" gorm:"size:128;index"`
	Path           string `json:"path" gorm:"type:text;size:1024"`
	RemotePathsStr string `json:"-" gorm:"column:remote_paths_json;type:text;default:''"` // 115 特殊目录的原始父链，避免路径组件边界丢失；在 batch_files 父任务上复用于持久化批量幂等快照 JSON。
	FileName       string `json:"file_name" gorm:"size:512"`
	FileSize       int64  `json:"file_size"`
	Sha1           string `json:"sha1" gorm:"size:64"`
	Mtime          int64  `json:"mtime"` // 文件修改时间（Unix 毫秒）

	DirectoryId   string `json:"directory_id" gorm:"size:128;index"`
	DirectoryPath string `json:"directory_path" gorm:"type:text;size:1024"`
	TotalItems    int    `json:"total_items"`
	AcceptedItems int    `json:"accepted_items"`
	FailedItems   int    `json:"failed_items"`
	SkippedItems  int    `json:"skipped_items" gorm:"default:0"`
	SkipReason    string `json:"skip_reason" gorm:"type:text;default:''"`
	ChangedItems  int    `json:"changed_items"`
	NewMetaItems  int    `json:"new_meta_items"`

	RefreshTargetsStr string `json:"-" gorm:"column:refresh_targets_json;type:text;default:'[]'"`
	RefreshSubmitted  bool   `json:"refresh_submitted" gorm:"default:false"`

	Status        StrmGenerationStatus `json:"status" gorm:"size:32;index"`
	RequestHash   string               `json:"request_hash" gorm:"size:255;uniqueIndex:idx_strm_generation_tasks_request_hash,where:request_hash <> ''"`
	RetryCount    int                  `json:"retry_count" gorm:"default:0"`
	LastRetryTime int64                `json:"last_retry_time" gorm:"column:last_retried_at"` // 最近重试时间（Unix 毫秒）
	LastError     string               `json:"last_error" gorm:"type:text"`
}

// BuildStrmRequestHash 使用固定长度摘要构造 STRM 幂等请求哈希。
func BuildStrmRequestHash(kind string, fields ...string) string {
	var builder strings.Builder
	writeStrmRequestHashField(&builder, kind)
	for _, field := range fields {
		writeStrmRequestHashField(&builder, field)
	}
	sum := sha256.Sum256([]byte(builder.String()))
	return kind + ":v2:" + hex.EncodeToString(sum[:])
}

func writeStrmRequestHashField(builder *strings.Builder, value string) {
	fmt.Fprintf(builder, "%d:%s;", len(value), value)
}

// EnqueueStrmGenerationTask 创建 STRM 生成任务，request_hash 非空时做幂等去重。
func EnqueueStrmGenerationTask(task *StrmGenerationTask) (*StrmGenerationTask, error) {
	created, reused, err := EnqueueStrmGenerationTaskWithStatus(db.Db, task)
	if err == nil && !reused {
		NotifyStrmGenerationEnqueued()
	}
	return created, err
}

// EnqueueStrmGenerationTaskWithLegacyHashes 创建 STRM 生成任务，并允许复用旧格式活跃 request_hash。
func EnqueueStrmGenerationTaskWithLegacyHashes(task *StrmGenerationTask, legacyRequestHashes ...string) (*StrmGenerationTask, error) {
	created, reused, err := EnqueueStrmGenerationTaskWithStatus(db.Db, task, legacyRequestHashes...)
	if err == nil && !reused {
		NotifyStrmGenerationEnqueued()
	}
	return created, err
}

// EnqueueStrmGenerationTaskWithDB 在指定事务中创建 STRM 生成任务，request_hash 非空时做幂等去重。
func EnqueueStrmGenerationTaskWithDB(tx *gorm.DB, task *StrmGenerationTask) (*StrmGenerationTask, error) {
	created, _, err := EnqueueStrmGenerationTaskWithStatus(tx, task)
	return created, err
}

// EnqueueStrmGenerationTaskWithDBAndLegacyHashes 在指定事务中创建 STRM 任务，并允许复用旧格式活跃 request_hash。
func EnqueueStrmGenerationTaskWithDBAndLegacyHashes(tx *gorm.DB, task *StrmGenerationTask, legacyRequestHashes ...string) (*StrmGenerationTask, error) {
	created, _, err := EnqueueStrmGenerationTaskWithStatus(tx, task, legacyRequestHashes...)
	return created, err
}

// EnqueueStrmGenerationTaskWithStatus 在指定数据库连接/事务中创建 STRM 任务，返回是否复用已有活跃任务。
func EnqueueStrmGenerationTaskWithStatus(tx *gorm.DB, task *StrmGenerationTask, legacyRequestHashes ...string) (*StrmGenerationTask, bool, error) {
	if tx == nil {
		return nil, false, errors.New("数据库连接为空")
	}
	if task == nil {
		return nil, false, errors.New("STRM 生成任务为空")
	}
	if task.Status == "" {
		task.Status = StrmGenerationStatusPending
	}
	if task.TaskType == "" {
		task.TaskType = StrmGenerationTaskTypeFile
	}
	if task.RequestHash == "" {
		if err := tx.Create(task).Error; err != nil {
			return nil, false, err
		}
		return task, false, nil
	}
	for range 4 {
		existing, found, err := findStrmGenerationTaskByRequestHash(tx, task.RequestHash)
		if err != nil {
			return nil, false, err
		}
		if found {
			if isActiveStrmGenerationStatus(existing.Status) {
				return existing, true, nil
			}
			archived, err := archiveStrmGenerationTaskRequestHash(tx, existing.ID, task.RequestHash)
			if err != nil {
				return nil, false, err
			}
			if archived {
				continue
			}
			continue
		}
		for _, legacyHash := range legacyRequestHashes {
			if legacyHash == "" || legacyHash == task.RequestHash {
				continue
			}
			existing, found, err := findStrmGenerationTaskByRequestHash(tx, legacyHash)
			if err != nil {
				return nil, false, err
			}
			if found && isActiveStrmGenerationStatus(existing.Status) {
				return existing, true, nil
			}
		}
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(task)
		if result.Error != nil {
			return nil, false, result.Error
		}
		if result.RowsAffected > 0 {
			return task, false, nil
		}
		task.ID = 0
		existing, found, err = findStrmGenerationTaskByRequestHash(tx, task.RequestHash)
		if err != nil {
			return nil, false, err
		}
		if found && isActiveStrmGenerationStatus(existing.Status) {
			return existing, true, nil
		}
		if found {
			archived, err := archiveStrmGenerationTaskRequestHash(tx, existing.ID, task.RequestHash)
			if err != nil {
				return nil, false, err
			}
			if archived {
				continue
			}
		}
	}
	return nil, false, errors.New("STRM 生成任务 request_hash 并发入队失败")
}

// FindActiveStrmGenerationTasksByHashes 一次性按 request_hash 批量查询活跃任务，避免批量入队 N+1。
func FindActiveStrmGenerationTasksByHashes(tx *gorm.DB, hashes []string) (map[string]StrmGenerationTask, error) {
	result := make(map[string]StrmGenerationTask)
	if tx == nil || len(hashes) == 0 {
		return result, nil
	}
	unique := make([]string, 0, len(hashes))
	seen := make(map[string]struct{}, len(hashes))
	for _, h := range hashes {
		if h == "" {
			continue
		}
		if _, ok := seen[h]; ok {
			continue
		}
		seen[h] = struct{}{}
		unique = append(unique, h)
	}
	if len(unique) == 0 {
		return result, nil
	}
	var rows []StrmGenerationTask
	if err := tx.Where("request_hash IN ? AND status IN ?", unique, []StrmGenerationStatus{
		StrmGenerationStatusPending,
		StrmGenerationStatusRunning,
		StrmGenerationStatusFinalizing,
		StrmGenerationStatusWaitingChildren,
	}).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		if _, exists := result[row.RequestHash]; !exists {
			result[row.RequestHash] = row
		}
	}
	return result, nil
}

func findStrmGenerationTaskByRequestHash(tx *gorm.DB, requestHash string) (*StrmGenerationTask, bool, error) {
	var existing StrmGenerationTask
	err := tx.Where("request_hash = ?", requestHash).First(&existing).Error
	if err == nil {
		return &existing, true, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	return nil, false, err
}

func archiveStrmGenerationTaskRequestHash(tx *gorm.DB, taskID uint, requestHash string) (bool, error) {
	if tx == nil {
		return false, errors.New("数据库连接为空")
	}
	if taskID == 0 || requestHash == "" {
		return false, nil
	}
	archivedHash := archivedStrmGenerationRequestHash(requestHash, taskID)
	result := tx.Model(&StrmGenerationTask{}).
		Where("id = ? AND request_hash = ? AND status NOT IN ?", taskID, requestHash, []StrmGenerationStatus{
			StrmGenerationStatusPending,
			StrmGenerationStatusRunning,
			StrmGenerationStatusFinalizing,
			StrmGenerationStatusWaitingChildren,
		}).
		Update("request_hash", archivedHash)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// StrmGenerationParentProgress 描述父任务需要累计的子任务结果。
type StrmGenerationParentProgress struct {
	Accepted       int
	Skipped        int
	Failed         int
	Changed        int
	NewMeta        int
	RefreshTargets []EmbyRefreshTarget
}

// GetRefreshTargets 返回父任务已累计的 Emby 刷新目标。
func (task *StrmGenerationTask) GetRefreshTargets() []EmbyRefreshTarget {
	var targets []EmbyRefreshTarget
	if task == nil || task.RefreshTargetsStr == "" {
		return targets
	}
	if err := json.Unmarshal([]byte(task.RefreshTargetsStr), &targets); err != nil {
		helpers.AppLogger.Warnf("解析 STRM 生成任务刷新目标失败：%v", err)
		return []EmbyRefreshTarget{}
	}
	// 升级前的持久目标仅属于 Emby；新提交入口仍严格要求端归属。
	for i := range targets {
		if targets[i].MediaServerType == "" {
			targets[i].MediaServerType = MediaServerEmby
		}
	}
	return normalizeEmbyRefreshTargets(targets)
}

// SetRefreshTargets 保存父任务已累计的 Emby 刷新目标。
func (task *StrmGenerationTask) SetRefreshTargets(targets []EmbyRefreshTarget) {
	data, err := json.Marshal(normalizeEmbyRefreshTargets(targets))
	if err != nil {
		task.RefreshTargetsStr = "[]"
		return
	}
	task.RefreshTargetsStr = string(data)
}

// MergeRefreshTargets 合并并去重父任务 Emby 刷新目标。
func (task *StrmGenerationTask) MergeRefreshTargets(targets []EmbyRefreshTarget) {
	if task == nil || len(targets) == 0 {
		return
	}
	task.SetRefreshTargets(append(task.GetRefreshTargets(), targets...))
}

// IsReadyToSubmitRefresh 判断父任务是否已经可以提交一次批量 Emby 刷新。
func (task *StrmGenerationTask) IsReadyToSubmitRefresh() bool {
	if task == nil || !task.RefreshEmby || task.RefreshSubmitted {
		return false
	}
	if task.Status != StrmGenerationStatusCompleted {
		return false
	}
	if task.FailedItems > 0 {
		return false
	}
	if task.ChangedItems == 0 && task.NewMetaItems == 0 {
		return false
	}
	if task.TotalItems == 0 {
		return false
	}
	return task.AcceptedItems+task.FailedItems+task.SkippedItems >= task.TotalItems
}

func normalizeEmbyRefreshTargets(targets []EmbyRefreshTarget) []EmbyRefreshTarget {
	libraries := make(map[string]EmbyRefreshTarget)
	for _, target := range targets {
		if target.TargetType != EmbyRefreshTargetTypeLibrary {
			continue
		}
		key := refreshTargetLibraryBucketKey(target)
		if existing, ok := libraries[key]; ok {
			libraries[key] = mergeRefreshLibraryTarget(existing, target)
			continue
		}
		libraries[key] = target
	}

	items := make(map[string]EmbyRefreshTarget)
	for _, target := range targets {
		if target.TargetType == "" {
			target.TargetType = EmbyRefreshTargetTypeLibrary
		}
		if target.TargetType == EmbyRefreshTargetTypeLibrary {
			continue
		}
		if target.TargetType != EmbyRefreshTargetTypeItem || target.ItemID == "" {
			continue
		}
		if _, covered := libraries[refreshTargetLibraryKey(target)]; covered {
			continue
		}
		key := string(refreshTargetServerType(target)) + ":" + target.ServerID + ":" + string(target.TargetType) + ":" + target.ItemID
		if existing, ok := items[key]; ok {
			items[key] = mergeRefreshItemTarget(existing, target)
			continue
		}
		items[key] = target
	}

	result := make([]EmbyRefreshTarget, 0, len(libraries)+len(items))
	for _, target := range libraries {
		result = append(result, target)
	}
	for _, target := range items {
		result = append(result, target)
	}
	sort.Slice(result, func(i, j int) bool {
		return refreshTargetSortKey(result[i]) < refreshTargetSortKey(result[j])
	})
	return result
}

func refreshTargetLibraryKey(target EmbyRefreshTarget) string {
	prefix := string(refreshTargetServerType(target)) + ":" + target.ServerID + ":"
	if target.FallbackLibraryId != "" {
		return prefix + target.FallbackLibraryId
	}
	if target.SyncPathID > 0 {
		return prefix + fmt.Sprintf("sync_path:%d", target.SyncPathID)
	}
	return prefix + "__default_library__"
}

func refreshTargetLibraryBucketKey(target EmbyRefreshTarget) string {
	key := refreshTargetLibraryKey(target)
	if target.FallbackLibraryId == "" && target.SyncPathID > 0 && len(target.CollectedLocalPaths()) > 0 {
		return key + ":paths"
	}
	return key
}

func refreshTargetSortKey(target EmbyRefreshTarget) string {
	switch target.TargetType {
	case EmbyRefreshTargetTypeLibrary:
		return "0:" + refreshTargetLibraryBucketKey(target)
	default:
		return "1:" + refreshTargetLibraryKey(target) + ":" + target.ItemID
	}
}

func mergeRefreshLibraryTarget(left EmbyRefreshTarget, right EmbyRefreshTarget) EmbyRefreshTarget {
	if left.FallbackLibraryId == "" {
		left.FallbackLibraryId = right.FallbackLibraryId
	}
	if left.FallbackLibraryName == "" {
		left.FallbackLibraryName = right.FallbackLibraryName
	}
	if left.SyncPathID == 0 {
		left.SyncPathID = right.SyncPathID
	}
	leftPaths := left.CollectedLocalPaths()
	rightPaths := right.CollectedLocalPaths()
	// 同一 sync_path_id 未指定具体媒体库时，仅两端都携带路径才合并为精准路径集；
	// 若任一端为无路径通用回退，保持通用回退语义避免窄化丢刷其余关联库。
	if left.FallbackLibraryId == "" && left.SyncPathID > 0 && (len(leftPaths) == 0 || len(rightPaths) == 0) {
		left.LocalPath = ""
		left.LocalPaths = nil
		return left
	}
	mergedPaths := make([]string, 0, len(leftPaths)+len(rightPaths))
	appendUnique := func(paths []string) {
		for _, path := range paths {
			if slices.Contains(mergedPaths, path) {
				continue
			}
			mergedPaths = append(mergedPaths, path)
		}
	}
	appendUnique(leftPaths)
	appendUnique(rightPaths)
	if len(mergedPaths) > 0 {
		left.LocalPath = mergedPaths[0]
		if len(mergedPaths) > 1 {
			left.LocalPaths = mergedPaths
		} else {
			left.LocalPaths = nil
		}
	}
	return left
}

func mergeRefreshItemTarget(left EmbyRefreshTarget, right EmbyRefreshTarget) EmbyRefreshTarget {
	if left.ItemName == "" {
		left.ItemName = right.ItemName
	}
	if left.ItemType == "" {
		left.ItemType = right.ItemType
	}
	left.Recursive = left.Recursive || right.Recursive
	if left.SyncPathID == 0 {
		left.SyncPathID = right.SyncPathID
	}
	if left.FallbackLibraryId == "" {
		left.FallbackLibraryId = right.FallbackLibraryId
	}
	if left.FallbackLibraryName == "" {
		left.FallbackLibraryName = right.FallbackLibraryName
	}
	return left
}

func isActiveStrmGenerationStatus(status StrmGenerationStatus) bool {
	return status == StrmGenerationStatusPending ||
		status == StrmGenerationStatusRunning ||
		status == StrmGenerationStatusFinalizing ||
		status == StrmGenerationStatusWaitingChildren
}

// lockStrmGenerationTaskRow 锁定并读取单条 STRM 生成任务行；PostgreSQL 下加行级 FOR UPDATE，SQLite 下直接读取。
// 所有涉及父子两行的事务必须先锁父行、再改子行，防止 PostgreSQL 并发互锁死锁。
func lockStrmGenerationTaskRow(tx *gorm.DB, taskID uint) (*StrmGenerationTask, error) {
	var row StrmGenerationTask
	q := tx
	if tx.Dialector != nil && tx.Dialector.Name() == "postgres" {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := q.First(&row, taskID).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

func archivedStrmGenerationRequestHash(requestHash string, taskID uint) string {
	const maxRequestHashLength = 255
	suffix := fmt.Sprintf(":history:%d", taskID)
	if len(requestHash)+len(suffix) <= maxRequestHashLength {
		return requestHash + suffix
	}
	keep := maxRequestHashLength - len(suffix)
	if keep <= 0 {
		return suffix[:maxRequestHashLength]
	}
	return requestHash[:keep] + suffix
}

// MarkFailed 标记 STRM 生成任务失败并累计重试次数，绝不覆盖已取消状态。
func (task *StrmGenerationTask) MarkFailed(message string) error {
	if task == nil {
		return errors.New("STRM 生成任务为空")
	}
	message = helpers.SafeLogText(message)
	now := helpers.NowUnixMilli()
	model := *task
	model.Status = StrmGenerationStatusFailed
	model.LastRetryTime = now
	model.LastError = message
	result := db.Db.Model(&model).
		Where("id = ? AND status <> ?", task.ID, StrmGenerationStatusCancelled).
		Updates(map[string]any{
			"status":          StrmGenerationStatusFailed,
			"retry_count":     gorm.Expr("COALESCE(retry_count, 0) + 1"),
			"last_retried_at": now,
			"last_error":      message,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		var current StrmGenerationTask
		if err := db.Db.Select("status").First(&current, task.ID).Error; err == nil && current.Status == StrmGenerationStatusCancelled {
			task.Status = StrmGenerationStatusCancelled
			return ErrStrmGenerationTaskCancelled
		}
		return errors.New("STRM 生成任务不存在")
	}
	task.Status = StrmGenerationStatusFailed
	task.RetryCount++
	task.LastRetryTime = now
	task.LastError = message
	return nil
}

// MarkRunningFinalizationFailed 仅将仍在运行的独立文件任务记为收尾失败，不覆盖其他终态。
func (task *StrmGenerationTask) MarkRunningFinalizationFailed(ctx context.Context, message string) error {
	message = helpers.SafeLogText(message)
	now := helpers.NowUnixMilli()
	result := db.Db.WithContext(ctx).Model(&StrmGenerationTask{}).
		Where("id = ? AND status = ? AND COALESCE(parent_task_id, 0) = 0", task.ID, StrmGenerationStatusRunning).
		Where("COALESCE(task_type, '') IN ?", []StrmGenerationTaskType{StrmGenerationTaskTypeFile, StrmGenerationTaskTypeFileDelete, ""}).
		Updates(map[string]any{
			"status":          StrmGenerationStatusFailed,
			"retry_count":     gorm.Expr("COALESCE(retry_count, 0) + 1"),
			"last_retried_at": now,
			"last_error":      message,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("STRM 独立文件任务状态已变化，未标记收尾失败")
	}
	task.Status = StrmGenerationStatusFailed
	task.RetryCount++
	task.LastRetryTime = now
	task.LastError = message
	return nil
}

// RetireStrmGenerationTasksForMissingSyncPath 重新确认目录缺失，并原子保存任务组和父进度。
// 返回 true 表示目录确实缺失；数据库错误和取消不能被当作目录删除。
func RetireStrmGenerationTasksForMissingSyncPath(ctx context.Context, syncPathID uint) (bool, error) {
	missing := false
	err := db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var sp SyncPath
		err := tx.Where("id = ?", syncPathID).First(&sp).Error
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		missing = true
		message := fmt.Sprintf("同步目录已删除（ID: %d），STRM 任务无法继续；保留已生成文件和上传源文件", syncPathID)
		var retiredUploadTaskIDs []uint
		var afterID uint
		for {
			var tasks []StrmGenerationTask
			if err := tx.Where("sync_path_id = ? AND id > ? AND status IN ?", syncPathID, afterID,
				[]StrmGenerationStatus{StrmGenerationStatusPending, StrmGenerationStatusRunning, StrmGenerationStatusFinalizing, StrmGenerationStatusWaitingChildren}).
				Order("id ASC").Limit(256).Find(&tasks).Error; err != nil {
				return err
			}
			for _, task := range tasks {
				var lockedParent *StrmGenerationTask
				if task.ParentTaskId > 0 {
					var err error
					lockedParent, err = lockStrmGenerationTaskRow(tx, task.ParentTaskId)
					if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
						return err
					}
					if errors.Is(err, gorm.ErrRecordNotFound) {
						lockedParent = nil
					}
				}
				result := tx.Model(&StrmGenerationTask{}).Where("id = ? AND status = ?", task.ID, task.Status).
					Updates(map[string]any{"status": StrmGenerationStatusFailed, "last_error": message})
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected > 0 && task.UploadTaskId > 0 {
					retiredUploadTaskIDs = append(retiredUploadTaskIDs, task.UploadTaskId)
				}
				if result.RowsAffected == 0 || task.ParentTaskId == 0 || lockedParent == nil {
					continue
				}
				// finalizing 已累计生成或跳过结果，只记录收尾失败，不能再累计一次。
				if task.Status == StrmGenerationStatusPending || task.Status == StrmGenerationStatusRunning {
					if _, err := updateStrmGenerationParentProgressWithDB(tx, task.ParentTaskId, StrmGenerationParentProgress{Failed: 1}); err != nil {
						return err
					}
				}
				if err := tx.Model(&StrmGenerationTask{}).Where("id = ?", task.ParentTaskId).
					Updates(map[string]any{"status": StrmGenerationStatusFailed, "last_error": message}).Error; err != nil {
					return err
				}
			}
			if len(tasks) < 256 {
				return ClearPendingSourceCleanupForUploadTasksWithDB(tx, retiredUploadTaskIDs)
			}
			afterID = tasks[len(tasks)-1].ID
		}
	})
	return missing && err == nil, err
}

// MarkStrmGenerationChildFailed 原子标记子任务失败并累计父任务失败进度。
func MarkStrmGenerationChildFailed(childTaskID uint, parentTaskID uint, message string) (*StrmGenerationTask, error) {
	if childTaskID == 0 {
		return nil, errors.New("STRM 子任务为空")
	}
	if parentTaskID == 0 {
		return nil, errors.New("STRM 父任务为空")
	}
	message = helpers.SafeLogText(message)
	now := helpers.NowUnixMilli()
	var parent *StrmGenerationTask
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		parentRow, err := lockStrmGenerationTaskRow(tx, parentTaskID)
		if err != nil {
			return err
		}
		if parentRow.Status == StrmGenerationStatusCancelled {
			return ErrStrmGenerationTaskCancelled
		}

		result := tx.Model(&StrmGenerationTask{}).
			Where("id = ? AND status = ?", childTaskID, StrmGenerationStatusRunning).
			Updates(map[string]any{
				"status":          StrmGenerationStatusFailed,
				"retry_count":     gorm.Expr("COALESCE(retry_count, 0) + ?", 1),
				"last_retried_at": now,
				"last_error":      message,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			var current StrmGenerationTask
			if err := tx.Select("status").First(&current, childTaskID).Error; err == nil && current.Status == StrmGenerationStatusCancelled {
				return ErrStrmGenerationTaskCancelled
			}
			return errors.New("STRM 子任务状态不可标记失败")
		}
		parent, err = updateStrmGenerationParentProgressWithDB(tx, parentTaskID, StrmGenerationParentProgress{Failed: 1})
		return err
	})
	if err != nil {
		return nil, err
	}
	return parent, nil
}

// MarkRunning 标记 STRM 生成任务开始执行。
func (task *StrmGenerationTask) MarkRunning() error {
	if task == nil {
		return errors.New("STRM 生成任务为空")
	}
	result := db.Db.Model(task).
		Where("id = ? AND status = ?", task.ID, StrmGenerationStatusPending).
		Updates(map[string]any{
			"status":     StrmGenerationStatusRunning,
			"last_error": "",
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.New("STRM 生成任务状态不可执行")
	}
	task.Status = StrmGenerationStatusRunning
	task.LastError = ""
	return nil
}

// ReturnPending 将尚未写入文件、仍需等待依赖的任务放回队列。
func (task *StrmGenerationTask) ReturnPending() error {
	result := db.Db.Model(&StrmGenerationTask{}).Where("id = ? AND status = ?", task.ID, StrmGenerationStatusRunning).
		Updates(map[string]any{"status": StrmGenerationStatusPending, "file_id": task.FileId, "pick_code": task.PickCode,
			"parent_id": task.ParentId, "path": task.Path, "file_name": task.FileName, "file_size": task.FileSize, "mtime": task.Mtime, "sha1": task.Sha1})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("STRM 生成任务状态已变化")
	}
	task.Status = StrmGenerationStatusPending
	return nil
}

// MarkCompleted 标记 STRM 生成任务执行完成，绝不覆盖已取消状态。
func (task *StrmGenerationTask) MarkCompleted() error {
	if task == nil {
		return errors.New("STRM 生成任务为空")
	}
	nextStatus := StrmGenerationStatusCompleted
	if task.SkipReason != "" {
		nextStatus = StrmGenerationStatusSkipped
	}
	model := *task
	model.Status = nextStatus
	model.LastError = ""
	result := db.Db.Model(&model).
		Where("id = ? AND status <> ?", task.ID, StrmGenerationStatusCancelled).
		Updates(map[string]any{
			"status":               nextStatus,
			"skip_reason":          task.SkipReason,
			"total_items":          task.TotalItems,
			"accepted_items":       task.AcceptedItems,
			"skipped_items":        task.SkippedItems,
			"changed_items":        task.ChangedItems,
			"new_meta_items":       task.NewMetaItems,
			"refresh_targets_json": task.RefreshTargetsStr,
			"refresh_submitted":    task.RefreshSubmitted,
			"last_error":           "",
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		var current StrmGenerationTask
		if err := db.Db.Select("status").First(&current, task.ID).Error; err == nil && current.Status == StrmGenerationStatusCancelled {
			task.Status = StrmGenerationStatusCancelled
			return ErrStrmGenerationTaskCancelled
		}
		return errors.New("STRM 生成任务不存在")
	}
	task.Status = nextStatus
	task.LastError = ""
	return nil
}

// MarkDirectoryScanExpanded 标记目录扫描任务已展开，保留并发子任务已累计的进度并在全部完成时直接收敛终态。
func (task *StrmGenerationTask) MarkDirectoryScanExpanded(totalItems int) error {
	if task == nil {
		return errors.New("STRM 生成任务为空")
	}
	return db.Db.Transaction(func(tx *gorm.DB) error {
		return task.MarkDirectoryScanExpandedWithDB(tx, totalItems)
	})
}

// MarkDirectoryScanExpandedWithDB 在给定事务中标记目录扫描任务已展开，绝不清空已累计的子任务进度。
func (task *StrmGenerationTask) MarkDirectoryScanExpandedWithDB(tx *gorm.DB, totalItems int) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	if task == nil {
		return errors.New("STRM 生成任务为空")
	}
	if totalItems < 0 {
		totalItems = 0
	}

	lockedCurrent, err := lockStrmGenerationTaskRow(tx, task.ID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errors.New("STRM 生成任务不存在")
		}
		return err
	}
	current := *lockedCurrent
	if current.Status == StrmGenerationStatusCancelled {
		*task = current
		return ErrStrmGenerationTaskCancelled
	}

	processedItems := current.AcceptedItems + current.FailedItems + current.SkippedItems
	finalTotal := max(totalItems, processedItems)

	updates := map[string]any{
		"total_items": finalTotal,
		"skip_reason": "",
		"last_error":  "",
	}
	current.TotalItems = finalTotal
	current.SkipReason = ""
	current.LastError = ""

	if finalTotal == 0 {
		current.Status = StrmGenerationStatusCompleted
		updates["status"] = current.Status
	} else if processedItems >= finalTotal {
		if err := resolveStrmGenerationParentTerminalUpdates(tx, &current, updates); err != nil {
			return err
		}
	} else {
		current.Status = StrmGenerationStatusWaitingChildren
		updates["status"] = current.Status
	}

	result := tx.Model(&StrmGenerationTask{}).
		Where("id = ? AND status <> ?", current.ID, StrmGenerationStatusCancelled).
		Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		if err := tx.First(&current, task.ID).Error; err == nil && current.Status == StrmGenerationStatusCancelled {
			*task = current
			return ErrStrmGenerationTaskCancelled
		}
		return errors.New("STRM 生成任务不存在")
	}
	if err := tx.First(&current, task.ID).Error; err != nil {
		return err
	}
	*task = current
	return nil
}

// CancelStrmGenerationTask 原子取消活跃的 STRM 任务及其活跃子任务，并返回所有本次取消的任务 ID 列表。
func CancelStrmGenerationTask(ctx context.Context, taskID uint) (*StrmGenerationTask, []uint, bool, error) {
	if taskID == 0 {
		return nil, nil, false, gorm.ErrRecordNotFound
	}
	var target StrmGenerationTask
	var cancelledIDs []uint
	alreadyCancelled := false
	err := db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var probe StrmGenerationTask
		if err := tx.Select("id", "parent_task_id").First(&probe, taskID).Error; err != nil {
			return err
		}

		// 涉及父子两行时严格先锁父行再锁子行，与子任务收尾/失败/跳过事务保持同一锁序。
		var lockedParent *StrmGenerationTask
		if probe.ParentTaskId > 0 {
			var err error
			lockedParent, err = lockStrmGenerationTaskRow(tx, probe.ParentTaskId)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if errors.Is(err, gorm.ErrRecordNotFound) {
				lockedParent = nil
			}
		}

		var prevStatus StrmGenerationStatus
		updated := false
		for range 4 {
			lockedTarget, err := lockStrmGenerationTaskRow(tx, taskID)
			if err != nil {
				return err
			}
			target = *lockedTarget
			if target.Status == StrmGenerationStatusCancelled {
				alreadyCancelled = true
				return nil
			}
			if !isActiveStrmGenerationStatus(target.Status) {
				return ErrStrmGenerationTaskNotCancellable
			}
			prevStatus = target.Status
			res := tx.Model(&StrmGenerationTask{}).
				Where("id = ? AND status = ?", target.ID, prevStatus).
				Updates(map[string]any{
					"status":     StrmGenerationStatusCancelled,
					"last_error": "任务已取消",
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected > 0 {
				updated = true
				break
			}
		}
		if !updated {
			return ErrStrmGenerationTaskNotCancellable
		}
		cancelledIDs = append(cancelledIDs, target.ID)
		target.Status = StrmGenerationStatusCancelled
		target.LastError = "任务已取消"

		// 取消尚未计入父进度的单个子任务（pending/running）时，在父行仍未终态的前提下原子更新父任务进度；
		// finalizing 子任务已累计父进度，不重复计入。
		if target.ParentTaskId > 0 &&
			(prevStatus == StrmGenerationStatusPending || prevStatus == StrmGenerationStatusRunning) &&
			lockedParent != nil &&
			isActiveStrmGenerationStatus(lockedParent.Status) {
			if _, err := updateStrmGenerationParentProgressWithDB(tx, target.ParentTaskId, StrmGenerationParentProgress{Skipped: 1}); err != nil {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
			}
		}

		var cancelledUploadTaskIDs []uint
		if target.UploadTaskId > 0 {
			cancelledUploadTaskIDs = append(cancelledUploadTaskIDs, target.UploadTaskId)
		}
		if target.TaskType == StrmGenerationTaskTypeBatchFiles || target.TaskType == StrmGenerationTaskTypeDirectoryScan {
			type cancelledChildRow struct {
				ID           uint `gorm:"column:id"`
				UploadTaskID uint `gorm:"column:upload_task_id"`
			}
			var cancelledChildRows []cancelledChildRow
			if err := tx.Raw(
				`UPDATE strm_generation_tasks
				 SET status = ?, last_error = ?, updated_at = ?
				 WHERE parent_task_id = ? AND status IN (?, ?, ?, ?)
				 RETURNING id, upload_task_id`,
				StrmGenerationStatusCancelled,
				"父任务已取消",
				helpers.NowUnixMilli(),
				target.ID,
				StrmGenerationStatusPending,
				StrmGenerationStatusRunning,
				StrmGenerationStatusFinalizing,
				StrmGenerationStatusWaitingChildren,
			).Scan(&cancelledChildRows).Error; err != nil {
				return err
			}
			cancelledChildren := make([]uint, 0, len(cancelledChildRows))
			for _, row := range cancelledChildRows {
				cancelledChildren = append(cancelledChildren, row.ID)
				if row.UploadTaskID > 0 {
					cancelledUploadTaskIDs = append(cancelledUploadTaskIDs, row.UploadTaskID)
				}
			}
			slices.Sort(cancelledChildren)
			cancelledIDs = append(cancelledIDs, cancelledChildren...)
		}
		if err := ClearPendingSourceCleanupForUploadTasksWithDB(tx, cancelledUploadTaskIDs); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, nil, false, err
	}
	return &target, cancelledIDs, alreadyCancelled, nil
}

// GetStrmGenerationTasksByParentID 按父任务 ID 查询所有子任务。
func GetStrmGenerationTasksByParentID(ctx context.Context, parentTaskID uint) ([]StrmGenerationTask, error) {
	if parentTaskID == 0 {
		return nil, nil
	}
	var children []StrmGenerationTask
	if err := db.Db.WithContext(ctx).
		Where("parent_task_id = ?", parentTaskID).
		Order("id ASC").
		Find(&children).Error; err != nil {
		return nil, err
	}
	return children, nil
}

// GetStrmGenerationTaskByRequestID 按请求 ID 读取最早创建的顶层（或首条）STRM 生成任务。
func GetStrmGenerationTaskByRequestID(ctx context.Context, requestID string) (*StrmGenerationTask, error) {
	if strings.TrimSpace(requestID) == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var task StrmGenerationTask
	if err := db.Db.WithContext(ctx).
		Where("request_id = ?", requestID).
		Order("CASE WHEN COALESCE(parent_task_id, 0) = 0 THEN 0 ELSE 1 END ASC, id ASC").
		First(&task).Error; err != nil {
		return nil, err
	}
	return &task, nil
}

// StrmGenerationQueueOrder、StrmGenerationQueueActive 和 StrmGenerationActivePathPredicateSQL 是 STRM 队列与去重部分索引共用的 SQL 片段。
const (
	StrmGenerationQueueOrder               = "CASE WHEN status = 'finalizing' AND last_retried_at > 0 THEN last_retried_at ELSE created_at END"
	StrmGenerationQueueActive              = "status IN ('pending', 'finalizing')"
	StrmGenerationActivePathPredicateSQL   = "status IN ('pending', 'running', 'finalizing')"
	strmGenerationQueueOrder               = StrmGenerationQueueOrder
	strmGenerationQueueActive              = StrmGenerationQueueActive
	strmGenerationFinalizingRetryBackoffMs = int64(5000)
)

// StrmGenerationTaskCursor 保存队列排序位置，避免前页状态变化导致跳过后续项。
type StrmGenerationTaskCursor struct {
	Time int64
	ID   uint
}

// QueueCursor 返回任务当前的公平排队位置。
func (task *StrmGenerationTask) QueueCursor() *StrmGenerationTaskCursor {
	queuedAt := task.CreatedAt
	if task.Status == StrmGenerationStatusFinalizing && task.LastRetryTime > 0 {
		queuedAt = task.LastRetryTime
	}
	return &StrmGenerationTaskCursor{Time: queuedAt, ID: task.ID}
}

// GetPendingStrmGenerationTasks 获取已到执行时间的任务，较早等待的任务优先。
func GetPendingStrmGenerationTasks(limit int) ([]*StrmGenerationTask, error) {
	return GetPendingStrmGenerationTaskPage(limit, nil, helpers.NowUnixMilli())
}

func pendingStrmGenerationTaskQuery(conn *gorm.DB, limit int, after *StrmGenerationTaskCursor, nowMs int64) *gorm.DB {
	if limit <= 0 {
		limit = 10
	}
	// 固定状态谓词与部分索引一致，PostgreSQL 的预备语句也能确定索引适用。
	query := conn.Model(&StrmGenerationTask{}).Where(strmGenerationQueueActive).
		Where("status = 'pending' OR last_retried_at IS NULL OR last_retried_at = 0 OR last_retried_at <= ?", nowMs-strmGenerationFinalizingRetryBackoffMs)
	if after != nil {
		// SQLite 对表达式元组比较只做过滤；显式下界让它从游标时间开始索引查找。
		query = query.Where(strmGenerationQueueOrder+" >= ?", after.Time).
			Where("("+strmGenerationQueueOrder+", id) > (?, ?)", after.Time, after.ID)
	}
	return query.Order(strmGenerationQueueOrder + " ASC").Order("id ASC").Limit(limit)
}

// GetPendingStrmGenerationTaskPage 按排序游标筛选依赖；筛选完成前不要更新队列。
func GetPendingStrmGenerationTaskPage(limit int, after *StrmGenerationTaskCursor, nowMs int64) ([]*StrmGenerationTask, error) {
	var tasks []*StrmGenerationTask
	err := pendingStrmGenerationTaskQuery(db.Db, limit, after, nowMs).Find(&tasks).Error
	return tasks, err
}

// GetStrmGenerationFinalizingRetries 返回尚未成功收尾的重试项，包括退避中的任务。
func GetStrmGenerationFinalizingRetries() ([]*StrmGenerationTask, error) {
	var tasks []*StrmGenerationTask
	err := db.Db.Where("status = ? AND retry_count > 0", StrmGenerationStatusFinalizing).Order("id ASC").Find(&tasks).Error
	return tasks, err
}

// MarkRefreshFinalizing 保留已生成文件的刷新目标，重试时不再次生成。
func (task *StrmGenerationTask) MarkRefreshFinalizing(ctx context.Context, targets []EmbyRefreshTarget, message string) error {
	message = helpers.SafeLogText(message)
	task.SetRefreshTargets(targets)
	now := helpers.NowUnixMilli()
	result := db.Db.WithContext(ctx).Model(&StrmGenerationTask{}).
		Where("id = ? AND status = ?", task.ID, StrmGenerationStatusRunning).
		Updates(map[string]any{
			"status":               StrmGenerationStatusFinalizing,
			"total_items":          task.TotalItems,
			"accepted_items":       task.AcceptedItems,
			"changed_items":        task.ChangedItems,
			"new_meta_items":       task.NewMetaItems,
			"refresh_targets_json": task.RefreshTargetsStr,
			"retry_count":          gorm.Expr("COALESCE(retry_count, 0) + 1"),
			"last_retried_at":      now,
			"last_error":           message,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("STRM 刷新任务状态已变化")
	}
	task.Status = StrmGenerationStatusFinalizing
	task.RetryCount++
	task.LastRetryTime = now
	task.LastError = message
	return nil
}

// MarkParentRefreshFinalizing 将已完成但刷新提交失败的父任务转入 finalizing，由后台 worker 自动重试提交。
func (task *StrmGenerationTask) MarkParentRefreshFinalizing(ctx context.Context, message string) error {
	if task == nil || task.ID == 0 {
		return errors.New("STRM 父任务为空")
	}
	message = helpers.SafeLogText(message)
	now := helpers.NowUnixMilli()
	result := db.Db.WithContext(ctx).Model(&StrmGenerationTask{}).
		Where("id = ? AND status = ? AND refresh_submitted = ?", task.ID, StrmGenerationStatusCompleted, false).
		Updates(map[string]any{
			"status":          StrmGenerationStatusFinalizing,
			"retry_count":     gorm.Expr("COALESCE(retry_count, 0) + 1"),
			"last_retried_at": now,
			"last_error":      message,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 1 {
		task.Status = StrmGenerationStatusFinalizing
		task.RetryCount++
		task.LastRetryTime = now
		task.LastError = message
	}
	return nil
}

// MarkFinalizingRetry 保存收尾错误；生成结果和父任务计数保持不变。
func (task *StrmGenerationTask) MarkFinalizingRetry(message string) error {
	message = helpers.SafeLogText(message)
	now := helpers.NowUnixMilli()
	result := db.Db.Model(&StrmGenerationTask{}).Where("id = ? AND status = ?", task.ID, StrmGenerationStatusFinalizing).
		Updates(map[string]any{"retry_count": gorm.Expr("COALESCE(retry_count, 0) + 1"), "last_retried_at": now, "last_error": message})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("STRM 收尾任务状态已变化")
	}
	task.RetryCount++
	task.LastRetryTime = now
	task.LastError = message
	return nil
}

// ResetRunningStrmGenerationTasks 将进程退出前的运行中任务恢复为待处理。
func ResetRunningStrmGenerationTasks() error {
	return db.Db.Model(&StrmGenerationTask{}).
		Where("status = ?", StrmGenerationStatusRunning).
		Update("status", StrmGenerationStatusPending).Error
}

// IncrementStrmGenerationDirectoryStats 累加目录扫描任务统计。
func IncrementStrmGenerationDirectoryStats(parentTaskId uint, accepted int, failed int) error {
	_, err := UpdateStrmGenerationParentProgress(parentTaskId, StrmGenerationParentProgress{
		Accepted: accepted,
		Failed:   failed,
	})
	return err
}

// UpdateStrmGenerationParentProgress 以事务方式累计父任务进度和刷新目标。
func UpdateStrmGenerationParentProgress(parentTaskId uint, progress StrmGenerationParentProgress) (*StrmGenerationTask, error) {
	if parentTaskId == 0 {
		return nil, nil
	}
	var updated *StrmGenerationTask
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		parent, err := updateStrmGenerationParentProgressWithDB(tx, parentTaskId, progress)
		if err != nil {
			return err
		}
		updated = parent
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// MarkStrmGenerationChildFinalizing 累计父任务进度，并把成功子任务标记为收尾中。
func MarkStrmGenerationChildFinalizing(childTaskId uint, parentTaskId uint, progress StrmGenerationParentProgress) (*StrmGenerationTask, error) {
	if childTaskId == 0 {
		return nil, errors.New("STRM 子任务为空")
	}
	if parentTaskId == 0 {
		return nil, nil
	}
	var updated *StrmGenerationTask
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		parentRow, err := lockStrmGenerationTaskRow(tx, parentTaskId)
		if err != nil {
			return err
		}
		if parentRow.Status == StrmGenerationStatusCancelled {
			return ErrStrmGenerationTaskCancelled
		}

		result := tx.Model(&StrmGenerationTask{}).
			Where("id = ? AND status = ?", childTaskId, StrmGenerationStatusRunning).
			Updates(map[string]any{
				"status":         StrmGenerationStatusFinalizing,
				"total_items":    1,
				"accepted_items": progress.Accepted,
				"changed_items":  progress.Changed,
				"new_meta_items": progress.NewMeta,
				"last_error":     "",
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			var current StrmGenerationTask
			if err := tx.Select("status").First(&current, childTaskId).Error; err == nil && current.Status == StrmGenerationStatusCancelled {
				return ErrStrmGenerationTaskCancelled
			}
			return errors.New("STRM 子任务状态不可收尾")
		}

		parent, err := updateStrmGenerationParentProgressWithDB(tx, parentTaskId, progress)
		if err != nil {
			return err
		}
		updated = parent
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func updateStrmGenerationParentProgressWithDB(tx *gorm.DB, parentTaskId uint, progress StrmGenerationParentProgress) (*StrmGenerationTask, error) {
	if err := tx.Model(&StrmGenerationTask{}).
		Where("id = ?", parentTaskId).
		Updates(map[string]any{
			"accepted_items": gorm.Expr("accepted_items + ?", progress.Accepted),
			"failed_items":   gorm.Expr("failed_items + ?", progress.Failed),
			"skipped_items":  gorm.Expr("COALESCE(skipped_items, 0) + ?", progress.Skipped),
			"changed_items":  gorm.Expr("changed_items + ?", progress.Changed),
			"new_meta_items": gorm.Expr("new_meta_items + ?", progress.NewMeta),
		}).Error; err != nil {
		return nil, err
	}

	var parent StrmGenerationTask
	if err := tx.First(&parent, parentTaskId).Error; err != nil {
		return nil, err
	}
	processedItems := parent.AcceptedItems + parent.FailedItems + parent.SkippedItems
	hasFixedTotalItems := parent.TotalItems > 0
	updates := map[string]any{}
	if parent.TotalItems < processedItems {
		parent.TotalItems = processedItems
		updates["total_items"] = parent.TotalItems
	}
	if hasFixedTotalItems &&
		processedItems >= parent.TotalItems &&
		parent.Status == StrmGenerationStatusWaitingChildren {
		if err := resolveStrmGenerationParentTerminalUpdates(tx, &parent, updates); err != nil {
			return nil, err
		}
	}
	if len(progress.RefreshTargets) > 0 {
		parent.MergeRefreshTargets(progress.RefreshTargets)
		updates["refresh_targets_json"] = parent.RefreshTargetsStr
	}
	if len(updates) > 0 {
		if err := tx.Model(&StrmGenerationTask{}).
			Where("id = ?", parentTaskId).
			Updates(updates).Error; err != nil {
			return nil, err
		}
		if err := tx.First(&parent, parentTaskId).Error; err != nil {
			return nil, err
		}
	}
	return &parent, nil
}

func resolveStrmGenerationParentTerminalUpdates(tx *gorm.DB, parent *StrmGenerationTask, updates map[string]any) error {
	if parent.FailedItems > 0 {
		parent.Status = StrmGenerationStatusFailed
		updates["status"] = parent.Status
		return nil
	}
	if parent.AcceptedItems == 0 && parent.SkippedItems > 0 {
		var skippedChildren int64
		if err := tx.Model(&StrmGenerationTask{}).
			Where("parent_task_id = ? AND (status = ? OR (status = ? AND skip_reason <> ''))",
				parent.ID, StrmGenerationStatusSkipped, StrmGenerationStatusFinalizing).
			Count(&skippedChildren).Error; err != nil {
			return err
		}
		var cancelledChildren int64
		if skippedChildren == 0 {
			if err := tx.Model(&StrmGenerationTask{}).
				Where("parent_task_id = ? AND status = ?", parent.ID, StrmGenerationStatusCancelled).
				Count(&cancelledChildren).Error; err != nil {
				return err
			}
		}
		if skippedChildren == 0 && cancelledChildren > 0 {
			parent.Status = StrmGenerationStatusCancelled
			parent.SkipReason = ""
			parent.LastError = "所有子任务均已取消"
			updates["status"] = parent.Status
			updates["skip_reason"] = ""
			updates["last_error"] = parent.LastError
			return nil
		}
		parent.Status = StrmGenerationStatusSkipped
		parent.SkipReason = "所有子项均已跳过"
		updates["status"] = parent.Status
		updates["skip_reason"] = parent.SkipReason
		return nil
	}
	parent.Status = StrmGenerationStatusCompleted
	parent.SkipReason = ""
	parent.LastError = ""
	updates["status"] = parent.Status
	updates["skip_reason"] = ""
	updates["last_error"] = ""
	return nil
}

// GetStrmGenerationTaskByID 按 ID 读取 STRM 生成任务。
func GetStrmGenerationTaskByID(taskID uint) (*StrmGenerationTask, error) {
	if taskID == 0 {
		return nil, nil
	}
	var task StrmGenerationTask
	if err := db.Db.First(&task, taskID).Error; err != nil {
		return nil, err
	}
	return &task, nil
}

// SaveRefreshSubmissionProgress 仅保留尚未成功提交的目标，全部成功时标记已提交。
func (task *StrmGenerationTask) SaveRefreshSubmissionProgress(ctx context.Context, remaining []EmbyRefreshTarget) error {
	if task.Status != StrmGenerationStatusFinalizing && task.Status != StrmGenerationStatusCompleted {
		return errors.New("STRM 刷新任务尚未进入收尾")
	}
	updated := *task
	updated.SetRefreshTargets(remaining)
	result := db.Db.WithContext(ctx).Model(&StrmGenerationTask{}).
		Where("id = ? AND status = ? AND refresh_submitted = ? AND COALESCE(refresh_targets_json, '') = ?", task.ID, task.Status, false, task.RefreshTargetsStr).
		Updates(map[string]any{"refresh_targets_json": updated.RefreshTargetsStr, "refresh_submitted": len(remaining) == 0})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("STRM 刷新提交进度已变化")
	}
	task.RefreshTargetsStr = updated.RefreshTargetsStr
	task.RefreshSubmitted = len(remaining) == 0
	return nil
}

// MarkSkipping 保存跳过原因并累计父任务，随后完成刷新等收尾。
func (task *StrmGenerationTask) MarkSkipping(reason string) (*StrmGenerationTask, error) {
	if task == nil {
		return nil, errors.New("STRM 生成任务为空")
	}
	skipped := 1
	// 未展开的目录没有已枚举子项，不猜测跳过的文件数量。
	if task.TaskType == StrmGenerationTaskTypeDirectoryScan {
		skipped = 0
	}
	var parent *StrmGenerationTask
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		if task.ParentTaskId > 0 {
			parentRow, err := lockStrmGenerationTaskRow(tx, task.ParentTaskId)
			if err != nil {
				return err
			}
			if parentRow.Status == StrmGenerationStatusCancelled {
				return ErrStrmGenerationTaskCancelled
			}
		}
		result := tx.Model(&StrmGenerationTask{}).Where("id = ? AND status = ?", task.ID, StrmGenerationStatusRunning).
			Updates(map[string]any{"status": StrmGenerationStatusFinalizing, "skip_reason": reason, "skipped_items": skipped, "last_error": ""})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			var current StrmGenerationTask
			if err := tx.Select("status").First(&current, task.ID).Error; err == nil && current.Status == StrmGenerationStatusCancelled {
				return ErrStrmGenerationTaskCancelled
			}
			return errors.New("STRM 任务状态不可跳过")
		}
		if task.ParentTaskId > 0 {
			var err error
			parent, err = updateStrmGenerationParentProgressWithDB(tx, task.ParentTaskId, StrmGenerationParentProgress{Skipped: 1})
			return err
		}
		return nil
	})
	if err == nil {
		task.Status = StrmGenerationStatusFinalizing
		task.SkipReason = reason
		task.SkippedItems = skipped
		task.LastError = ""
	} else if errors.Is(err, ErrStrmGenerationTaskCancelled) {
		task.Status = StrmGenerationStatusCancelled
	}
	return parent, err
}
