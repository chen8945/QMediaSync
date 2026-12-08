package models

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
)

const (
	EmbyLibraryRefreshTargetTypeLibrary = "library"
	EmbyLibraryRefreshTargetTypeItem    = "item"

	EmbyLibraryRefreshStatusPending    = "pending"
	EmbyLibraryRefreshStatusRefreshing = "refreshing"
	EmbyLibraryRefreshStatusCompleted  = "completed"
	EmbyLibraryRefreshStatusFailed     = "failed"
	EmbyLibraryRefreshStatusCancelled  = "cancelled"

	DefaultEmbyRefreshDebounceSeconds           = int64(10)
	DefaultEmbyRefreshMaxWaitSeconds            = int64(6 * 60 * 60)
	DefaultEmbyRefreshScanSeconds               = int64(60)
	DefaultEmbyRefreshDownloadEventBatchSeconds = int64(5)
	// EmbyRefreshItemAggregationThreshold 是同一媒体库合并 item 刷新任务的阈值。
	EmbyRefreshItemAggregationThreshold = 10
)

var errEmbyRefreshTasksChanged = errors.New("媒体库刷新任务已发生变化")

var IsStrmSyncTaskActiveFunc func(syncPathId uint) bool
var embyRefreshTaskMutationMutex sync.Mutex

func shouldUseEmbyRefreshTaskProcessLock(tx *gorm.DB) bool {
	return tx != nil && tx.Dialector != nil && tx.Dialector.Name() == "sqlite"
}

func withEmbyRefreshTaskMutationLock(tx *gorm.DB, fn func() error) error {
	if fn == nil {
		return nil
	}
	if !shouldUseEmbyRefreshTaskProcessLock(tx) {
		return fn()
	}
	embyRefreshTaskMutationMutex.Lock()
	defer embyRefreshTaskMutationMutex.Unlock()
	return fn()
}

func lockEmbyRefreshTaskQuery(tx *gorm.DB) *gorm.DB {
	if tx == nil || tx.Dialector == nil || tx.Dialector.Name() != "postgres" {
		return tx
	}
	return tx.Clauses(clause.Locking{Strength: "UPDATE"})
}

type EmbyLibraryRefreshTask struct {
	BaseModel
	MediaServerType MediaServerType `json:"media_server_type" gorm:"type:varchar(16);default:emby;uniqueIndex:idx_emby_library_refresh_tasks_task_key,priority:1"`
	ServerID        string          `json:"server_id" gorm:"type:varchar(128);not null;default:'';uniqueIndex:idx_emby_library_refresh_tasks_task_key,priority:2"`
	// TaskKey 用于刷新任务的唯一去重，不承载媒体库 ID 语义。
	TaskKey             string `json:"task_key" gorm:"uniqueIndex:idx_emby_library_refresh_tasks_task_key,priority:3;type:varchar(160)"`
	LibraryId           string `json:"library_id" gorm:"index:idx_emby_library_refresh_tasks_library_id;type:varchar(128)"`
	LibraryName         string `json:"library_name" gorm:"column:target_name;type:text"`
	SyncPathIdsStr      string `json:"sync_path_ids_str" gorm:"column:sync_path_ids_json;type:text;default:'[]'"`
	TargetType          string `json:"target_type" gorm:"type:varchar(32);index;default:library"`
	ItemIdsStr          string `json:"item_ids_str" gorm:"column:item_ids_json;type:text;default:'[]'"`
	ItemRecursive       bool   `json:"item_recursive" gorm:"default:false"`
	FallbackLibraryId   string `json:"fallback_library_id" gorm:"type:varchar(128);index"`
	FallbackLibraryName string `json:"fallback_library_name" gorm:"type:text"`
	Status              string `json:"status" gorm:"index;type:varchar(32)"`
	LastEventAt         int64  `json:"last_event_at" gorm:"index"`
	RefreshAfterAt      int64  `json:"refresh_after_at" gorm:"index"`
	DeadlineAt          int64  `json:"deadline_at" gorm:"index"`
	LastCheckedAt       int64  `json:"last_checked_at"`
	LastRefreshAt       int64  `json:"last_refresh_at"`
	Error               string `json:"error" gorm:"type:text"`
}

func (*EmbyLibraryRefreshTask) TableName() string {
	return "media_server_refresh_tasks"
}

func (t *EmbyLibraryRefreshTask) GetSyncPathIds() []uint {
	var ids []uint
	if t == nil || t.SyncPathIdsStr == "" {
		return ids
	}
	if err := json.Unmarshal([]byte(t.SyncPathIdsStr), &ids); err != nil {
		helpers.AppLogger.Warnf("解析 媒体库刷新任务 sync_path_ids 失败：%v", err)
		return []uint{}
	}
	slices.Sort(ids)
	return ids
}

func (t *EmbyLibraryRefreshTask) SetSyncPathIds(ids []uint) {
	merged := mergeSyncPathIds(ids, nil)
	data, err := json.Marshal(merged)
	if err != nil {
		t.SyncPathIdsStr = "[]"
		return
	}
	t.SyncPathIdsStr = string(data)
}

func (t *EmbyLibraryRefreshTask) GetItemIds() []string {
	var ids []string
	if t == nil || t.ItemIdsStr == "" {
		return ids
	}
	if err := json.Unmarshal([]byte(t.ItemIdsStr), &ids); err != nil {
		helpers.AppLogger.Warnf("解析 媒体条目刷新任务 item_ids 失败：%v", err)
		return []string{}
	}
	sort.Strings(ids)
	return ids
}

func (t *EmbyLibraryRefreshTask) SetItemIds(ids []string) {
	merged := mergeStringIds(ids, nil)
	data, err := json.Marshal(merged)
	if err != nil {
		t.ItemIdsStr = "[]"
		return
	}
	t.ItemIdsStr = string(data)
}

// MergeSyncPathIds 合并并升序去重同步目录 ID 列表。
func MergeSyncPathIds(left []uint, right []uint) []uint {
	return mergeSyncPathIds(left, right)
}

func mergeSyncPathIds(left []uint, right []uint) []uint {
	seen := make(map[uint]bool)
	for _, id := range left {
		if id > 0 {
			seen[id] = true
		}
	}
	for _, id := range right {
		if id > 0 {
			seen[id] = true
		}
	}
	ids := make([]uint, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// MergeStringIds 合并并升序去重非空字符串 ID 列表。
func MergeStringIds(left []string, right []string) []string {
	return mergeStringIds(left, right)
}

func mergeStringIds(left []string, right []string) []string {
	seen := make(map[string]bool)
	for _, id := range left {
		if id != "" {
			seen[id] = true
		}
	}
	for _, id := range right {
		if id != "" {
			seen[id] = true
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func newPendingEmbyLibraryRefreshTask(libraryId string, libraryName string, syncPathIds []uint, now int64, scopes ...EmbyRefreshTarget) *EmbyLibraryRefreshTask {
	task := &EmbyLibraryRefreshTask{
		MediaServerType: refreshTargetServerType(refreshScope(scopes...)),
		ServerID:        refreshScope(scopes...).ServerID,
		TaskKey:         embyLibraryRefreshTaskKey(libraryId),
		LibraryId:       libraryId,
		LibraryName:     libraryName,
		TargetType:      EmbyLibraryRefreshTargetTypeLibrary,
		Status:          EmbyLibraryRefreshStatusPending,
		LastEventAt:     now,
		RefreshAfterAt:  now + DefaultEmbyRefreshDebounceSeconds,
		DeadlineAt:      now + DefaultEmbyRefreshMaxWaitSeconds,
	}
	task.SetSyncPathIds(syncPathIds)
	return task
}

func embyLibraryRefreshTaskKey(libraryId string) string {
	return "library:" + libraryId
}

func isEmbyLibraryRefreshEnabled() bool { return isMediaLibraryRefreshEnabled(MediaServerEmby) }

// IsMediaLibraryRefreshEnabled 检查指定媒体服务器是否已启用且配置完整的刷新能力。
func IsMediaLibraryRefreshEnabled(kind MediaServerType) bool {
	return isMediaLibraryRefreshEnabled(kind)
}

func isMediaLibraryRefreshEnabled(kind MediaServerType) bool {
	if db.Db == nil || db.IsMaintenance(db.Db) {
		return false
	}
	config, err := ReadMediaLibraryConfigSnapshot(kind)
	return err == nil && config.Enabled && config.ServerURL != "" && config.APIKey != "" && config.RefreshLibraryEnabled
}

// EnabledMediaLibraryRefreshTypes 返回当前所有已启用刷新能力的媒体服务器类型。
func EnabledMediaLibraryRefreshTypes() []MediaServerType {
	return enabledMediaLibraryRefreshTypes()
}

func enabledMediaLibraryRefreshTypes() []MediaServerType {
	var kinds []MediaServerType
	for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
		if isMediaLibraryRefreshEnabled(kind) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

func refreshScope(scopes ...EmbyRefreshTarget) EmbyRefreshTarget {
	if len(scopes) == 0 {
		return EmbyRefreshTarget{MediaServerType: MediaServerEmby}
	}
	return scopes[0]
}

func refreshTaskScopeQuery(tx *gorm.DB, scopes ...EmbyRefreshTarget) *gorm.DB {
	scope := refreshScope(scopes...)
	return tx.Where("media_server_type = ? AND server_id = ?", refreshTargetServerType(scope), scope.ServerID)
}

// RequestEmbyLibraryRefreshBySyncPathId 按同步目录提交 Emby 刷新任务（委托 internal/emby 执行）。
func RequestEmbyLibraryRefreshBySyncPathId(syncPathId uint) error {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.RequestEmbyLibraryRefreshBySyncPathId != nil {
		return hooks.RequestEmbyLibraryRefreshBySyncPathId(syncPathId)
	}
	return nil
}

// RequestEmbyRefreshTargets 批量提交已解析的 Emby 刷新目标（委托 internal/emby 执行）。
func RequestEmbyRefreshTargets(syncPathId uint, targets []EmbyRefreshTarget) error {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.RequestEmbyRefreshTargets != nil {
		return hooks.RequestEmbyRefreshTargets(syncPathId, targets)
	}
	return nil
}

// RequestMediaLibraryRefreshTargets 提交各端目标；失败只影响该端（委托 internal/emby 执行）。
func RequestMediaLibraryRefreshTargets(syncPathID uint, targets []EmbyRefreshTarget) error {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.RequestMediaLibraryRefreshTargets != nil {
		return hooks.RequestMediaLibraryRefreshTargets(syncPathID, targets)
	}
	return nil
}

// RequestMediaLibraryRefreshByLocalPaths 按未绑定本地 STRM/目录路径向所有已启用媒体服务器提交双轨刷新任务。
func RequestMediaLibraryRefreshByLocalPaths(localPaths []string) error {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.RequestMediaLibraryRefreshByLocalPaths != nil {
		return hooks.RequestMediaLibraryRefreshByLocalPaths(localPaths)
	}
	return nil
}

// RequestEmbyRefreshBySyncFile 根据 STRM 对应的 SyncFile 提交 Emby 刷新任务。
func RequestEmbyRefreshBySyncFile(syncFile *SyncFile) error {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.RequestEmbyRefreshBySyncFile != nil {
		return hooks.RequestEmbyRefreshBySyncFile(syncFile)
	}
	return nil
}

// RequestMediaLibraryRefreshBySyncFile 从普通 STRM 后处理提交两端刷新。
func RequestMediaLibraryRefreshBySyncFile(syncFile *SyncFile) error {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.RequestMediaLibraryRefreshBySyncFile != nil {
		return hooks.RequestMediaLibraryRefreshBySyncFile(syncFile)
	}
	return nil
}

type embyRefreshLibraryGroup struct {
	existingLibraryTask *EmbyLibraryRefreshTask
	libraryTask         *EmbyLibraryRefreshTask
	items               []*EmbyLibraryRefreshTask
}

// ReconcilePendingEmbyRefreshTasks 协调待执行刷新任务（清理超时、聚合高密度条目为库级刷新）。
func ReconcilePendingEmbyRefreshTasks(now int64) error {
	return reconcilePendingEmbyRefreshTasks(now)
}

func reconcilePendingEmbyRefreshTasks(now int64) error {
	enabledKinds := enabledMediaLibraryRefreshTypes()
	return withEmbyRefreshTaskMutationLock(db.Db, func() error {
		for range 2 {
			regrouped := false
			err := db.Db.Transaction(func(tx *gorm.DB) error {
				var scopes []EmbyLibraryRefreshTask
				if err := tx.Model(&EmbyLibraryRefreshTask{}).Select("media_server_type, server_id").Distinct().Where("status = ?", EmbyLibraryRefreshStatusPending).Find(&scopes).Error; err != nil {
					return err
				}
				for _, task := range scopes {
					if !slices.Contains(enabledKinds, task.MediaServerType) {
						continue
					}
					if err := reconcilePendingEmbyRefreshTasksWithDB(tx, now, &regrouped, EmbyRefreshTarget{MediaServerType: task.MediaServerType, ServerID: task.ServerID}); err != nil {
						return err
					}
				}
				return nil
			})
			if errors.Is(err, errEmbyRefreshTasksChanged) {
				TriggerEmbyLibraryRefreshCheck()
				return nil
			}
			if err != nil {
				return err
			}
			if !regrouped {
				return nil
			}
		}
		TriggerEmbyLibraryRefreshCheck()
		return nil
	})
}

func repairPendingEmbyGroupItemFallbackLibrariesWithDB(tx *gorm.DB, items []*EmbyLibraryRefreshTask) ([]*EmbyLibraryRefreshTask, bool, error) {
	if tx == nil || len(items) == 0 {
		return items, false, nil
	}
	keptItems := make([]*EmbyLibraryRefreshTask, 0, len(items))
	regrouped := false
	for _, task := range items {
		if task == nil {
			continue
		}
		syncPathIDs := task.GetSyncPathIds()
		resolvedLibraryIDs := []string{}
		resolvedLibraryNames := make(map[string]string)
		for _, itemID := range task.GetItemIds() {
			resolution, err := resolveEmbyTargetLibraryWithDB(tx, EmbyRefreshTarget{MediaServerType: task.MediaServerType, ServerID: task.ServerID,
				TargetType:          EmbyRefreshTargetTypeItem,
				ItemID:              itemID,
				FallbackLibraryId:   task.FallbackLibraryId,
				FallbackLibraryName: task.FallbackLibraryName,
			}, syncPathIDs)
			if err != nil {
				return nil, false, err
			}
			if resolution.Resolved {
				resolvedLibraryIDs = mergeStringIds(resolvedLibraryIDs, []string{resolution.LibraryID})
				if resolution.LibraryName != "" {
					resolvedLibraryNames[resolution.LibraryID] = resolution.LibraryName
				}
			}
		}

		fallbackLibraryID := task.FallbackLibraryId
		fallbackLibraryName := task.FallbackLibraryName
		switch {
		case len(resolvedLibraryIDs) == 1:
			fallbackLibraryID = resolvedLibraryIDs[0]
			resolvedLibraryName := resolvedLibraryNames[fallbackLibraryID]
			if resolvedLibraryName == "" {
				resolvedLibraryName = embyLibraryNameWithDB(tx, fallbackLibraryID, "", task.MediaServerType)
			}
			if resolvedLibraryName != "" || fallbackLibraryID != task.FallbackLibraryId {
				fallbackLibraryName = resolvedLibraryName
			}
		case len(resolvedLibraryIDs) > 1:
			fallbackLibraryID = ""
			fallbackLibraryName = ""
		}
		if task.LibraryId == fallbackLibraryID &&
			task.FallbackLibraryId == fallbackLibraryID &&
			task.FallbackLibraryName == fallbackLibraryName {
			keptItems = append(keptItems, task)
			continue
		}
		result := tx.Model(&EmbyLibraryRefreshTask{}).
			Where("id = ? AND status = ? AND target_type = ?", task.ID, EmbyLibraryRefreshStatusPending, EmbyLibraryRefreshTargetTypeItem).
			Updates(map[string]any{
				"library_id":            fallbackLibraryID,
				"fallback_library_id":   fallbackLibraryID,
				"fallback_library_name": fallbackLibraryName,
			})
		if result.Error != nil {
			return nil, false, result.Error
		}
		if result.RowsAffected != 1 {
			return nil, false, errEmbyRefreshTasksChanged
		}
		if fallbackLibraryID != task.FallbackLibraryId {
			regrouped = true
			continue
		}
		task.LibraryId = fallbackLibraryID
		task.FallbackLibraryName = fallbackLibraryName
		keptItems = append(keptItems, task)
	}
	return keptItems, regrouped, nil
}

func reconcilePendingEmbyRefreshTasksWithDB(tx *gorm.DB, now int64, regrouped *bool, scopes ...EmbyRefreshTarget) error {
	if tx == nil {
		return nil
	}
	if err := cancelExpiredPendingEmbyRefreshTasksWithDB(tx, now, scopes...); err != nil {
		return err
	}
	libraryIDs, err := getActivePendingEmbyRefreshLibraryIDsWithDB(tx, now, scopes...)
	if err != nil || len(libraryIDs) == 0 {
		return err
	}
	libraryTasks, err := findEmbyRefreshLibraryTasksWithDB(tx, libraryIDs, scopes...)
	if err != nil {
		return err
	}
	items, err := findActivePendingEmbyItemRefreshTasksWithDB(tx, now, libraryIDs, scopes...)
	if err != nil {
		return err
	}

	groups := make(map[string]*embyRefreshLibraryGroup)
	for i := range libraryTasks {
		task := &libraryTasks[i]
		if task.LibraryId == "" {
			continue
		}
		group := groups[task.LibraryId]
		if group == nil {
			group = &embyRefreshLibraryGroup{}
			groups[task.LibraryId] = group
		}
		group.existingLibraryTask = task
		if task.Status == EmbyLibraryRefreshStatusPending {
			group.libraryTask = task
		}
	}
	for i := range items {
		task := &items[i]
		group := groups[task.FallbackLibraryId]
		if group == nil {
			group = &embyRefreshLibraryGroup{}
			groups[task.FallbackLibraryId] = group
		}
		group.items = append(group.items, task)
	}

	for _, libraryID := range libraryIDs {
		group := groups[libraryID]
		if group == nil || len(group.items) == 0 {
			continue
		}

		if group.libraryTask != nil {
			items, changed, err := repairPendingEmbyGroupItemFallbackLibrariesWithDB(tx, group.items)
			if err != nil {
				return err
			}
			group.items = items
			if changed && regrouped != nil {
				*regrouped = true
			}
			if len(group.items) == 0 {
				continue
			}
			if err := absorbPendingEmbyItemsIntoLibraryWithDB(tx, group.libraryTask, group.items, now); err != nil {
				return err
			}
			continue
		}
		if group.existingLibraryTask != nil && group.existingLibraryTask.Status == EmbyLibraryRefreshStatusRefreshing {
			continue
		}

		maxRefreshAfter := maxEmbyRefreshAfterAt(group.items)
		if now >= maxRefreshAfter && len(group.items) >= EmbyRefreshItemAggregationThreshold {
			items, changed, err := repairPendingEmbyGroupItemFallbackLibrariesWithDB(tx, group.items)
			if err != nil {
				return err
			}
			group.items = items
			if changed && regrouped != nil {
				*regrouped = true
			}
			if len(group.items) == 0 {
				continue
			}
			maxRefreshAfter = maxEmbyRefreshAfterAt(group.items)
		}
		itemIDs := make([]uint, 0, len(group.items))
		for _, itemTask := range group.items {
			itemIDs = append(itemIDs, itemTask.ID)
		}
		if len(itemIDs) > 0 {
			if err := tx.Model(&EmbyLibraryRefreshTask{}).
				Where("id IN ? AND status = ? AND refresh_after_at < ?", itemIDs, EmbyLibraryRefreshStatusPending, maxRefreshAfter).
				Update("refresh_after_at", maxRefreshAfter).Error; err != nil {
				return err
			}
			for _, itemTask := range group.items {
				itemTask.RefreshAfterAt = maxRefreshAfter
			}
		}
		if now < maxRefreshAfter || len(group.items) < EmbyRefreshItemAggregationThreshold {
			continue
		}

		var target *EmbyLibraryRefreshTask
		preservePendingTimes := false
		if group.existingLibraryTask != nil {
			target = group.existingLibraryTask
			preservePendingTimes = target.Status == EmbyLibraryRefreshStatusPending
		} else {
			target = newPendingEmbyLibraryRefreshTask(libraryID, group.items[0].FallbackLibraryName, nil, now, scopes...)
		}
		if err := mergePendingEmbyItemsIntoLibraryTask(target, group.items, now, preservePendingTimes); err != nil {
			return err
		}
		needsSave := target.ID != 0
		if target.ID == 0 {
			created, createErr := createEmbyLibraryRefreshTaskIfAbsent(tx, target)
			if createErr != nil {
				return createErr
			}
			if !created {
				if err := lockEmbyRefreshTaskQuery(refreshTaskScopeQuery(tx, scopes...)).Where("task_key = ?", target.TaskKey).First(target).Error; err != nil {
					return err
				}
				if target.Status == EmbyLibraryRefreshStatusRefreshing {
					continue
				}
				if err := mergePendingEmbyItemsIntoLibraryTask(target, group.items, now, target.Status == EmbyLibraryRefreshStatusPending); err != nil {
					return err
				}
				needsSave = true
			}
		}
		if needsSave {
			if err := tx.Save(target).Error; err != nil {
				return err
			}
		}
		if err := cancelAbsorbedEmbyItemTasksWithDB(tx, group.items, libraryID); err != nil {
			return err
		}
	}
	return nil
}

func maxEmbyRefreshAfterAt(items []*EmbyLibraryRefreshTask) int64 {
	maxRefreshAfter := int64(0)
	for _, itemTask := range items {
		if itemTask != nil && itemTask.RefreshAfterAt > maxRefreshAfter {
			maxRefreshAfter = itemTask.RefreshAfterAt
		}
	}
	return maxRefreshAfter
}

func getActivePendingEmbyRefreshLibraryIDsWithDB(tx *gorm.DB, now int64, scopes ...EmbyRefreshTarget) ([]string, error) {
	if tx == nil {
		return nil, nil
	}
	var libraryIDs []string
	err := refreshTaskScopeQuery(tx, scopes...).Model(&EmbyLibraryRefreshTask{}).
		Where("status = ? AND target_type = ? AND fallback_library_id <> ''", EmbyLibraryRefreshStatusPending, EmbyLibraryRefreshTargetTypeItem).
		Where("deadline_at = 0 OR deadline_at > ?", now).
		Distinct("fallback_library_id").
		Pluck("fallback_library_id", &libraryIDs).Error
	if err != nil {
		return nil, err
	}
	return mergeStringIds(libraryIDs, nil), nil
}

func findEmbyRefreshLibraryTasksWithDB(tx *gorm.DB, libraryIDs []string, scopes ...EmbyRefreshTarget) ([]EmbyLibraryRefreshTask, error) {
	if tx == nil || len(libraryIDs) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(libraryIDs))
	for _, libraryID := range libraryIDs {
		keys = append(keys, embyLibraryRefreshTaskKey(libraryID))
	}
	var tasks []EmbyLibraryRefreshTask
	err := lockEmbyRefreshTaskQuery(refreshTaskScopeQuery(tx, scopes...)).
		Where("task_key IN ?", keys).
		Order("task_key ASC").
		Find(&tasks).Error
	return tasks, err
}

func findActivePendingEmbyItemRefreshTasksWithDB(tx *gorm.DB, now int64, libraryIDs []string, scopes ...EmbyRefreshTarget) ([]EmbyLibraryRefreshTask, error) {
	if tx == nil || len(libraryIDs) == 0 {
		return nil, nil
	}
	var tasks []EmbyLibraryRefreshTask
	err := lockEmbyRefreshTaskQuery(refreshTaskScopeQuery(tx, scopes...)).
		Where("status = ? AND target_type = ? AND fallback_library_id IN ?", EmbyLibraryRefreshStatusPending, EmbyLibraryRefreshTargetTypeItem, libraryIDs).
		Where("deadline_at = 0 OR deadline_at > ?", now).
		Order("id ASC").
		Find(&tasks).Error
	return tasks, err
}

func cancelExpiredPendingEmbyRefreshTasksWithDB(tx *gorm.DB, now int64, scopes ...EmbyRefreshTarget) error {
	if tx == nil {
		return nil
	}
	return refreshTaskScopeQuery(tx, scopes...).Model(&EmbyLibraryRefreshTask{}).
		Where("status = ?", EmbyLibraryRefreshStatusPending).
		Where("deadline_at > 0 AND deadline_at <= ?", now).
		Updates(map[string]any{
			"status":          EmbyLibraryRefreshStatusCancelled,
			"last_checked_at": now,
			"error":           "等待超过最大时长，取消刷新",
		}).Error
}

func absorbPendingEmbyItemsIntoLibraryWithDB(tx *gorm.DB, libraryTask *EmbyLibraryRefreshTask, items []*EmbyLibraryRefreshTask, now int64) error {
	if libraryTask == nil || libraryTask.Status != EmbyLibraryRefreshStatusPending {
		return nil
	}
	if err := mergePendingEmbyItemsIntoLibraryTask(libraryTask, items, now, true); err != nil {
		return err
	}
	if err := tx.Save(libraryTask).Error; err != nil {
		return err
	}
	return cancelAbsorbedEmbyItemTasksWithDB(tx, items, libraryTask.LibraryId)
}

func mergePendingEmbyItemsIntoLibraryTask(libraryTask *EmbyLibraryRefreshTask, items []*EmbyLibraryRefreshTask, now int64, preservePendingTimes bool) error {
	if libraryTask == nil || len(items) == 0 {
		return nil
	}
	for _, item := range items {
		if item != nil && (item.MediaServerType != libraryTask.MediaServerType || item.ServerID != libraryTask.ServerID) {
			return errors.New("不能合并不同媒体服务器的刷新任务")
		}
	}
	if libraryTask.LibraryId == "" {
		libraryTask.LibraryId = items[0].FallbackLibraryId
	}
	if libraryTask.LibraryName == "" {
		libraryTask.LibraryName = items[0].FallbackLibraryName
	}
	libraryTask.TaskKey = embyLibraryRefreshTaskKey(libraryTask.LibraryId)
	libraryTask.TargetType = EmbyLibraryRefreshTargetTypeLibrary
	libraryTask.Status = EmbyLibraryRefreshStatusPending
	libraryTask.LastCheckedAt = 0
	libraryTask.Error = ""

	lastEventAt := int64(0)
	refreshAfterAt := int64(0)
	deadlineAt := int64(0)
	syncPathIDs := libraryTask.GetSyncPathIds()
	itemIDs := []string{}
	if preservePendingTimes {
		lastEventAt = libraryTask.LastEventAt
		refreshAfterAt = libraryTask.RefreshAfterAt
		itemIDs = libraryTask.GetItemIds()
		if libraryTask.DeadlineAt > now {
			deadlineAt = libraryTask.DeadlineAt
		}
	}
	for _, itemTask := range items {
		if itemTask == nil {
			continue
		}
		if itemTask.LastEventAt > lastEventAt {
			lastEventAt = itemTask.LastEventAt
		}
		if itemTask.RefreshAfterAt > refreshAfterAt {
			refreshAfterAt = itemTask.RefreshAfterAt
		}
		if itemTask.DeadlineAt > now && (deadlineAt == 0 || itemTask.DeadlineAt < deadlineAt) {
			deadlineAt = itemTask.DeadlineAt
		}
		syncPathIDs = mergeSyncPathIds(syncPathIDs, itemTask.GetSyncPathIds())
		itemIDs = mergeStringIds(itemIDs, itemTask.GetItemIds())
		if libraryTask.LibraryName == "" && itemTask.FallbackLibraryName != "" {
			libraryTask.LibraryName = itemTask.FallbackLibraryName
		}
	}
	if lastEventAt == 0 {
		lastEventAt = now
	}
	if refreshAfterAt == 0 {
		refreshAfterAt = now + DefaultEmbyRefreshDebounceSeconds
	}
	if deadlineAt == 0 {
		deadlineAt = now + DefaultEmbyRefreshMaxWaitSeconds
	}
	libraryTask.LastEventAt = lastEventAt
	libraryTask.RefreshAfterAt = refreshAfterAt
	libraryTask.DeadlineAt = deadlineAt
	libraryTask.SetSyncPathIds(syncPathIDs)
	libraryTask.SetItemIds(itemIDs)
	return nil
}

func cancelAbsorbedEmbyItemTasksWithDB(tx *gorm.DB, items []*EmbyLibraryRefreshTask, libraryID string) error {
	ids := make([]uint, 0, len(items))
	for _, itemTask := range items {
		if itemTask != nil && itemTask.ID > 0 {
			ids = append(ids, itemTask.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	result := tx.Model(&EmbyLibraryRefreshTask{}).
		Where("id IN ? AND target_type = ? AND status = ?", ids, EmbyLibraryRefreshTargetTypeItem, EmbyLibraryRefreshStatusPending).
		Updates(map[string]any{
			"status": EmbyLibraryRefreshStatusCancelled,
			"error":  "已由媒体库刷新任务 " + embyLibraryRefreshTaskKey(libraryID) + " 覆盖",
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != int64(len(ids)) {
		return errEmbyRefreshTasksChanged
	}
	return nil
}

// UpsertEmbyLibraryRefreshTask 新增或合并库级媒体库刷新待办任务。
func UpsertEmbyLibraryRefreshTask(libraryId string, libraryName string, syncPathId uint, now int64, scopes ...EmbyRefreshTarget) error {
	return upsertEmbyLibraryRefreshTask(libraryId, libraryName, syncPathId, now, scopes...)
}

func upsertEmbyLibraryRefreshTask(libraryId string, libraryName string, syncPathId uint, now int64, scopes ...EmbyRefreshTarget) error {
	return withEmbyRefreshTaskMutationLock(db.Db, func() error {
		return db.Db.Transaction(func(tx *gorm.DB) error {
			return upsertEmbyLibraryRefreshTaskWithDB(tx, libraryId, libraryName, syncPathId, now, scopes...)
		})
	})
}

func upsertEmbyLibraryRefreshTaskWithDB(tx *gorm.DB, libraryId string, libraryName string, syncPathId uint, now int64, scopes ...EmbyRefreshTarget) error {
	var task EmbyLibraryRefreshTask
	taskKey := embyLibraryRefreshTaskKey(libraryId)
	err := lockEmbyRefreshTaskQuery(refreshTaskScopeQuery(tx, scopes...)).Where("task_key = ?", taskKey).First(&task).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		task = *newPendingEmbyLibraryRefreshTask(libraryId, libraryName, []uint{syncPathId}, now, scopes...)
		created, err := createEmbyLibraryRefreshTaskIfAbsent(tx, &task)
		if err != nil {
			return err
		}
		if created {
			return nil
		}
		if err := lockEmbyRefreshTaskQuery(refreshTaskScopeQuery(tx, scopes...)).Where("task_key = ?", taskKey).First(&task).Error; err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}

	existingIds := task.GetSyncPathIds()
	mergedIds := mergeSyncPathIds(existingIds, []uint{syncPathId})
	oldStatus := task.Status
	task.LibraryName = libraryName
	task.TargetType = EmbyLibraryRefreshTargetTypeLibrary
	task.Status = EmbyLibraryRefreshStatusPending
	task.LastEventAt = now
	task.RefreshAfterAt = now + DefaultEmbyRefreshDebounceSeconds
	if shouldResetEmbyRefreshDeadline(oldStatus, task.DeadlineAt, now) {
		task.DeadlineAt = now + DefaultEmbyRefreshMaxWaitSeconds
		task.SetItemIds(nil)
	}
	task.LastCheckedAt = 0
	task.Error = ""
	task.SetSyncPathIds(mergedIds)
	return tx.Save(&task).Error
}

func newPendingEmbyItemRefreshTask(target EmbyRefreshTarget, syncPathId uint, now int64) *EmbyLibraryRefreshTask {
	task := &EmbyLibraryRefreshTask{
		MediaServerType:     refreshTargetServerType(target),
		ServerID:            target.ServerID,
		TaskKey:             embyItemRefreshTaskKey(target.ItemID),
		LibraryId:           target.FallbackLibraryId,
		LibraryName:         target.ItemName,
		TargetType:          EmbyLibraryRefreshTargetTypeItem,
		ItemRecursive:       target.Recursive,
		FallbackLibraryId:   target.FallbackLibraryId,
		FallbackLibraryName: target.FallbackLibraryName,
		Status:              EmbyLibraryRefreshStatusPending,
		LastEventAt:         now,
		RefreshAfterAt:      now + DefaultEmbyRefreshDebounceSeconds,
		DeadlineAt:          now + DefaultEmbyRefreshMaxWaitSeconds,
	}
	task.SetSyncPathIds([]uint{syncPathId})
	task.SetItemIds([]string{target.ItemID})
	return task
}

func embyItemRefreshTaskKey(itemID string) string {
	return "item:" + itemID
}

// UpsertEmbyItemRefreshTask 新增或合并条目级媒体库刷新待办任务。
func UpsertEmbyItemRefreshTask(target EmbyRefreshTarget, syncPathId uint, now int64) error {
	return upsertEmbyItemRefreshTask(target, syncPathId, now)
}

func upsertEmbyItemRefreshTask(target EmbyRefreshTarget, syncPathId uint, now int64) error {
	return withEmbyRefreshTaskMutationLock(db.Db, func() error {
		return db.Db.Transaction(func(tx *gorm.DB) error {
			return upsertEmbyItemRefreshTaskWithDB(tx, target, syncPathId, now)
		})
	})
}

func upsertEmbyItemRefreshTaskWithDB(tx *gorm.DB, target EmbyRefreshTarget, syncPathId uint, now int64) error {
	target = ensureEmbyItemRefreshTargetFallbackLibrary(tx, target, syncPathId)
	key := embyItemRefreshTaskKey(target.ItemID)
	var task EmbyLibraryRefreshTask
	err := lockEmbyRefreshTaskQuery(refreshTaskScopeQuery(tx, target)).Where("task_key = ?", key).First(&task).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		task = *newPendingEmbyItemRefreshTask(target, syncPathId, now)
		created, err := createEmbyLibraryRefreshTaskIfAbsent(tx, &task)
		if err != nil {
			return err
		}
		if created {
			return nil
		}
		if err := lockEmbyRefreshTaskQuery(refreshTaskScopeQuery(tx, target)).Where("task_key = ?", key).First(&task).Error; err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}

	existingSyncPathIds := task.GetSyncPathIds()
	mergedSyncPathIds := mergeSyncPathIds(existingSyncPathIds, []uint{syncPathId})
	existingItemIds := task.GetItemIds()
	mergedItemIds := mergeStringIds(existingItemIds, []string{target.ItemID})
	oldStatus := task.Status
	task.LibraryName = target.ItemName
	if target.FallbackLibraryId != "" {
		task.LibraryId = target.FallbackLibraryId
	}
	task.TargetType = EmbyLibraryRefreshTargetTypeItem
	task.ItemRecursive = target.Recursive
	if target.FallbackLibraryId != "" {
		if task.FallbackLibraryId != target.FallbackLibraryId || target.FallbackLibraryName != "" {
			task.FallbackLibraryName = target.FallbackLibraryName
		}
		task.FallbackLibraryId = target.FallbackLibraryId
	}
	task.Status = EmbyLibraryRefreshStatusPending
	task.LastEventAt = now
	task.RefreshAfterAt = now + DefaultEmbyRefreshDebounceSeconds
	if shouldResetEmbyRefreshDeadline(oldStatus, task.DeadlineAt, now) {
		task.DeadlineAt = now + DefaultEmbyRefreshMaxWaitSeconds
	}
	task.LastCheckedAt = 0
	task.Error = ""
	task.SetSyncPathIds(mergedSyncPathIds)
	task.SetItemIds(mergedItemIds)
	return tx.Save(&task).Error
}

func shouldResetEmbyRefreshDeadline(status string, deadlineAt, now int64) bool {
	return deadlineAt <= now ||
		status == EmbyLibraryRefreshStatusCompleted ||
		status == EmbyLibraryRefreshStatusFailed ||
		status == EmbyLibraryRefreshStatusCancelled
}

func ensureEmbyItemRefreshTargetFallbackLibrary(tx *gorm.DB, target EmbyRefreshTarget, syncPathId uint) EmbyRefreshTarget {
	resolution, err := resolveEmbyTargetLibraryWithDB(tx, target, []uint{syncPathId})
	if err == nil && resolution.Resolved {
		target.FallbackLibraryId = resolution.LibraryID
		target.FallbackLibraryName = resolution.LibraryName
		return target
	}
	if syncPathId == 0 && len(resolution.Candidates) == 0 && strings.TrimSpace(target.FallbackLibraryId) != "" {
		if target.FallbackLibraryName == "" {
			target.FallbackLibraryName = embyLibraryNameWithDB(tx, target.FallbackLibraryId, "", target.MediaServerType)
		}
		return target
	}
	target.FallbackLibraryId = ""
	target.FallbackLibraryName = ""
	return target
}

func cancelPendingEmbyLibraryRefreshTasksBySyncPathIdsWithDB(tx *gorm.DB, syncPathIds []uint, reason string) error {
	syncPathIds = mergeSyncPathIds(syncPathIds, nil)
	if len(syncPathIds) == 0 {
		return nil
	}

	libraryIds, err := getEmbyLibraryIdsBySyncPathIdsWithDB(tx, syncPathIds)
	if err != nil {
		return err
	}
	taskIds, err := getPendingEmbyRefreshTaskIdsByScopeWithDB(tx, syncPathIds, libraryIds)
	if err != nil {
		return err
	}
	if len(taskIds) == 0 {
		return nil
	}

	now := nowUnix()
	return tx.Model(&EmbyLibraryRefreshTask{}).
		Where("id IN ? AND status = ?", taskIds, EmbyLibraryRefreshStatusPending).
		Updates(map[string]any{
			"status":          EmbyLibraryRefreshStatusCancelled,
			"last_checked_at": now,
			"error":           reason,
		}).Error
}

// CancelPendingEmbyLibraryRefreshTasksBySyncPathIds 按同步目录取消待执行的 媒体库刷新任务。
func CancelPendingEmbyLibraryRefreshTasksBySyncPathIds(syncPathIds []uint, reason string) error {
	return withEmbyRefreshTaskMutationLock(db.Db, func() error {
		return db.Db.Transaction(func(tx *gorm.DB) error {
			return cancelPendingEmbyLibraryRefreshTasksBySyncPathIdsWithDB(tx, syncPathIds, reason)
		})
	})
}

func createEmbyLibraryRefreshTaskIfAbsent(tx *gorm.DB, task *EmbyLibraryRefreshTask) (bool, error) {
	if tx == nil || task == nil {
		return false, errors.New("媒体库刷新任务为空")
	}
	result := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "media_server_type"}, {Name: "server_id"}, {Name: "task_key"}},
		DoNothing: true,
	}).Create(task)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

type DownloadTaskStatusChangedPayload struct {
	TaskId     uint           `json:"task_id"`
	SyncFileId uint           `json:"sync_file_id"`
	SyncPathId uint           `json:"sync_path_id"`
	Status     DownloadStatus `json:"status"`
	Source     DownloadSource `json:"source"`
}

// TriggerEmbyLibraryRefreshCheck 唤醒后台刷新调度扫描器（委托 internal/emby 执行）。
func TriggerEmbyLibraryRefreshCheck() {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.TriggerRefreshCheck != nil {
		hooks.TriggerRefreshCheck()
	}
}

// ScheduleNextEmbyLibraryRefreshCheck 调度最近一个未来的 媒体库刷新检查（委托 internal/emby 执行）。
func ScheduleNextEmbyLibraryRefreshCheck() {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.ScheduleNextRefreshCheck != nil {
		hooks.ScheduleNextRefreshCheck()
	}
}

// InitEmbyLibraryRefreshCoordinator 恢复任务后启动共享管理者及两个有界执行分支（委托 internal/emby 执行）。
func InitEmbyLibraryRefreshCoordinator() {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.InitRefreshCoordinator != nil {
		hooks.InitRefreshCoordinator()
	}
}

// StopEmbyLibraryRefreshCoordinator 等待全部在途刷新退出，再允许恢复或重新启动（委托 internal/emby 执行）。
func StopEmbyLibraryRefreshCoordinator() {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.StopRefreshCoordinator != nil {
		hooks.StopRefreshCoordinator()
	}
}

// CheckPendingEmbyLibraryRefreshTasks 主动执行一轮待刷新任务检查与派发（委托 internal/emby 执行）。
func CheckPendingEmbyLibraryRefreshTasks() {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.CheckPendingRefreshTasks != nil {
		hooks.CheckPendingRefreshTasks()
	}
}

// HandleDownloadTaskStatusChanged 处理下载队列状态变更事件（委托 internal/emby 执行）。
func HandleDownloadTaskStatusChanged(payload DownloadTaskStatusChangedPayload) {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.HandleDownloadTaskStatusChanged != nil {
		hooks.HandleDownloadTaskStatusChanged(payload)
	}
}

func enqueueEmbyRefreshDownloadTaskChanged(syncPathId uint, syncFileId uint) {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.EnqueueRefreshDownloadTaskChanged != nil {
		hooks.EnqueueRefreshDownloadTaskChanged(syncPathId, syncFileId)
	}
}

func flushPendingEmbyRefreshDownloadTaskChanges() error {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.FlushRefreshDownloadEventBatch != nil {
		return hooks.FlushRefreshDownloadEventBatch()
	}
	return nil
}

func resetEmbyRefreshTimerState() {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.ResetRefreshTestState != nil {
		hooks.ResetRefreshTestState()
	}
}

func setNextEmbyLibraryRefreshCheckTimer(nextCheckAt int64, hasNext bool) {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.SetNextRefreshCheckTimer != nil {
		hooks.SetNextRefreshCheckTimer(nextCheckAt, hasNext)
	}
}

func schedulableMediaLibraryRefreshTypes() []MediaServerType {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.SchedulableMediaLibraryRefreshTypes != nil {
		return hooks.SchedulableMediaLibraryRefreshTypes()
	}
	return enabledMediaLibraryRefreshTypes()
}

func refreshEmbyLibraryTask(task *EmbyLibraryRefreshTask) error {
	return refreshEmbyLibraryTaskContext(context.Background(), task)
}

func refreshEmbyLibraryTaskContext(ctx context.Context, task *EmbyLibraryRefreshTask) error {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.RefreshLibraryTaskContext != nil {
		return hooks.RefreshLibraryTaskContext(ctx, task)
	}
	return nil
}

// NextPendingEmbyLibraryRefreshCheckAt 查询下一个尚未到期的待刷新任务计划时间。
func NextPendingEmbyLibraryRefreshCheckAt(now int64, kinds []MediaServerType) (int64, bool, error) {
	if len(kinds) == 0 {
		return 0, false, nil
	}
	var task EmbyLibraryRefreshTask
	err := db.Db.Select("refresh_after_at").
		Where("status = ? AND media_server_type IN ?", EmbyLibraryRefreshStatusPending, kinds).
		Where("refresh_after_at > ?", now).
		Order("refresh_after_at ASC").
		First(&task).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return task.RefreshAfterAt, true, nil
}

// HasDueUncheckedEmbyLibraryRefreshTask 检查是否存在已到期且在最新防抖窗口内尚未检查的待刷新任务。
func HasDueUncheckedEmbyLibraryRefreshTask(now int64, kinds []MediaServerType) (bool, error) {
	if len(kinds) == 0 {
		return false, nil
	}
	var count int64
	err := db.Db.Model(&EmbyLibraryRefreshTask{}).
		Where("status = ? AND media_server_type IN ?", EmbyLibraryRefreshStatusPending, kinds).
		Where("refresh_after_at <= ?", now).
		Where("(last_checked_at = 0 OR last_checked_at < refresh_after_at)").
		Count(&count).Error
	return count > 0, err
}

func CountActiveDownloadTasksBySyncPathIds(syncPathIds []uint) (int64, error) {
	if len(syncPathIds) == 0 {
		return 0, nil
	}
	var count int64
	err := db.Db.Model(&DbDownloadTask{}).
		Joins("LEFT JOIN sync_files ON sync_files.id = download_tasks.sync_file_id").
		Where(
			"(download_tasks.sync_path_id IN ? OR ((download_tasks.sync_path_id = 0 OR download_tasks.sync_path_id IS NULL) AND sync_files.sync_path_id IN ?))",
			syncPathIds,
			syncPathIds,
		).
		Where(
			"(download_tasks.status IN ? OR (download_tasks.status = ? AND download_tasks.retry_count < ?))",
			[]DownloadStatus{DownloadStatusPending, DownloadStatusDownloading},
			DownloadStatusFailed,
			DefaultQueueRetryMax,
		).
		Count(&count).Error
	return count, err
}

func HasActiveStrmSyncTask(syncPathIds []uint) bool {
	if IsStrmSyncTaskActiveFunc == nil {
		return false
	}
	return slices.ContainsFunc(syncPathIds, IsStrmSyncTaskActiveFunc)
}

func getEmbyRefreshTaskLibraryIds(task *EmbyLibraryRefreshTask) []string {
	libraryIds, err := getEmbyRefreshTaskLibraryIdsWithDB(db.Db, task)
	if err != nil {
		helpers.AppLogger.Errorf("查询媒体库刷新任务真实媒体库失败：%v", err)
		return []string{}
	}
	return libraryIds
}

func getEmbyRefreshTaskLibraryIdsWithDB(tx *gorm.DB, task *EmbyLibraryRefreshTask) ([]string, error) {
	if tx == nil || task == nil {
		return []string{}, nil
	}
	if task.TargetType != EmbyLibraryRefreshTargetTypeItem {
		return mergeStringIds([]string{task.LibraryId}, nil), nil
	}
	itemIds := task.GetItemIds()
	if len(itemIds) == 0 {
		return []string{}, nil
	}
	libraryIDs := make([]string, 0, len(itemIds))
	for _, itemId := range itemIds {
		resolution, err := resolveEmbyTargetLibraryWithDB(tx, EmbyRefreshTarget{MediaServerType: task.MediaServerType, ServerID: task.ServerID,
			TargetType:          EmbyRefreshTargetTypeItem,
			ItemID:              itemId,
			FallbackLibraryId:   task.FallbackLibraryId,
			FallbackLibraryName: task.FallbackLibraryName,
		}, task.GetSyncPathIds())
		if err != nil {
			return nil, err
		}
		if resolution.Resolved {
			libraryIDs = append(libraryIDs, resolution.LibraryID)
		}
	}
	if len(libraryIDs) == 0 && len(task.GetSyncPathIds()) == 0 && strings.TrimSpace(task.FallbackLibraryId) != "" {
		return []string{task.FallbackLibraryId}, nil
	}
	return mergeStringIds(libraryIDs, nil), nil
}

// GetEmbySyncPathIdsByLibraryIds 查询多个 媒体库关联的同步目录。
func GetEmbySyncPathIdsByLibraryIds(libraryIds []string) []uint {
	syncPathIds, err := getEmbySyncPathIdsByLibraryIdsWithDB(db.Db, libraryIds)
	if err != nil {
		helpers.AppLogger.Errorf("查询 媒体库关联同步目录失败：%v", err)
		return []uint{}
	}
	return syncPathIds
}

func GetEmbySyncPathIdsByLibraryId(libraryId string) []uint {
	return GetEmbySyncPathIdsByLibraryIds([]string{libraryId})
}

func getEmbySyncPathIdsByLibraryIdsWithDB(tx *gorm.DB, libraryIds []string, kinds ...MediaServerType) ([]uint, error) {
	if tx == nil {
		return []uint{}, nil
	}
	libraryIds = mergeStringIds(libraryIds, nil)
	if len(libraryIds) == 0 {
		return []uint{}, nil
	}
	var relations []EmbyLibrarySyncPath
	if err := tx.Where("media_server_type = ?", refreshServerType(kinds...)).Where("library_id IN ?", libraryIds).Find(&relations).Error; err != nil {
		return nil, err
	}
	ids := make([]uint, 0, len(relations))
	for _, rel := range relations {
		if rel.SyncPathId > 0 {
			ids = append(ids, rel.SyncPathId)
		}
	}
	return mergeSyncPathIds(ids, nil), nil
}

func getEmbyLibraryIdsBySyncPathIds(syncPathIds []uint) []string {
	libraryIds, err := getEmbyLibraryIdsBySyncPathIdsWithDB(db.Db, syncPathIds)
	if err != nil {
		helpers.AppLogger.Errorf("查询同步目录关联 媒体库失败：%v", err)
		return []string{}
	}
	return libraryIds
}

func getEmbyLibraryIdsBySyncPathIdsWithDB(tx *gorm.DB, syncPathIds []uint, kinds ...MediaServerType) ([]string, error) {
	if tx == nil {
		return []string{}, nil
	}
	syncPathIds = mergeSyncPathIds(syncPathIds, nil)
	if len(syncPathIds) == 0 {
		return []string{}, nil
	}
	var relations []EmbyLibrarySyncPath
	if err := tx.Where("media_server_type = ?", refreshServerType(kinds...)).Where("sync_path_id IN ?", syncPathIds).Find(&relations).Error; err != nil {
		return nil, err
	}
	libraryIds := make([]string, 0, len(relations))
	for _, relation := range relations {
		if relation.LibraryId != "" {
			libraryIds = append(libraryIds, relation.LibraryId)
		}
	}
	return mergeStringIds(libraryIds, nil), nil
}

func getPendingEmbyRefreshTaskIdsByLibraryIdsWithDB(tx *gorm.DB, libraryIds []string) ([]uint, error) {
	return getPendingEmbyRefreshTaskIdsByScopeWithDB(tx, nil, libraryIds)
}

func getPendingEmbyRefreshTaskIdsByScopeWithDB(tx *gorm.DB, syncPathIDs []uint, libraryIds []string) ([]uint, error) {
	if tx == nil {
		return []uint{}, nil
	}
	syncPathIDs = mergeSyncPathIds(syncPathIDs, nil)
	libraryIds = mergeStringIds(libraryIds, nil)
	if len(syncPathIDs) == 0 && len(libraryIds) == 0 {
		return []uint{}, nil
	}
	var tasks []EmbyLibraryRefreshTask
	if err := tx.Where("status = ?", EmbyLibraryRefreshStatusPending).Find(&tasks).Error; err != nil {
		return nil, err
	}
	taskIds := make([]uint, 0, len(tasks))
	for i := range tasks {
		if hasUintIntersection(tasks[i].GetSyncPathIds(), syncPathIDs) {
			taskIds = append(taskIds, tasks[i].ID)
			continue
		}
		taskLibraryIds, err := getEmbyRefreshTaskLibraryIdsWithDB(tx, &tasks[i])
		if err != nil {
			return nil, err
		}
		taskRelatedLibraryIDs, err := getEmbyLibraryIdsBySyncPathIdsWithDB(tx, syncPathIDs, tasks[i].MediaServerType)
		if err != nil {
			return nil, err
		}
		if len(syncPathIDs) == 0 && tasks[i].MediaServerType == MediaServerEmby {
			taskRelatedLibraryIDs = libraryIds
		}
		if hasStringIntersection(taskLibraryIds, taskRelatedLibraryIDs) {
			taskIds = append(taskIds, tasks[i].ID)
		}
	}
	return mergeSyncPathIds(taskIds, nil), nil
}

func hasUintIntersection(left []uint, right []uint) bool {
	if len(left) == 0 || len(right) == 0 {
		return false
	}
	seen := make(map[uint]struct{}, len(left))
	for _, value := range left {
		if value > 0 {
			seen[value] = struct{}{}
		}
	}
	for _, value := range right {
		if _, ok := seen[value]; ok {
			return true
		}
	}
	return false
}

func hasStringIntersection(left []string, right []string) bool {
	if len(left) == 0 || len(right) == 0 {
		return false
	}
	seen := make(map[string]struct{}, len(left))
	for _, value := range left {
		if value != "" {
			seen[value] = struct{}{}
		}
	}
	for _, value := range right {
		if _, ok := seen[value]; ok {
			return true
		}
	}
	return false
}

func hasConcreteEmbyRefreshTarget(task *EmbyLibraryRefreshTask) bool {
	if task == nil {
		return false
	}
	if task.TargetType == EmbyLibraryRefreshTargetTypeItem {
		return len(task.GetItemIds()) > 0
	}
	return strings.TrimSpace(task.LibraryId) != ""
}

func IsEmbyLibraryRefreshTaskReady(task *EmbyLibraryRefreshTask, now int64) (bool, string, error) {
	if task == nil {
		return false, "empty_task", nil
	}
	if task.Status != EmbyLibraryRefreshStatusPending {
		return false, "not_pending", nil
	}
	if task.DeadlineAt > 0 && task.DeadlineAt <= now {
		return false, "deadline_expired", nil
	}
	if task.RefreshAfterAt > now && task.DeadlineAt > now {
		return false, "debounce", nil
	}

	syncPathIds := task.GetSyncPathIds()
	if len(syncPathIds) == 0 && !hasConcreteEmbyRefreshTarget(task) {
		return false, "empty_sync_paths", nil
	}
	libraryIds, err := getEmbyRefreshTaskLibraryIdsWithDB(db.Db, task)
	if err != nil {
		return false, "library_query_error", err
	}
	librarySyncPathIds, err := getEmbySyncPathIdsByLibraryIdsWithDB(db.Db, libraryIds, task.MediaServerType)
	if err != nil {
		return false, "library_query_error", err
	}
	waitSyncPathIds := mergeSyncPathIds(syncPathIds, librarySyncPathIds)

	if HasActiveStrmSyncTask(waitSyncPathIds) {
		return false, "sync_running", nil
	}

	activeDownloads, err := CountActiveDownloadTasksBySyncPathIds(waitSyncPathIds)
	if err != nil {
		return false, "download_query_error", err
	}
	if activeDownloads > 0 {
		return false, "download_running", nil
	}

	return true, "ready", nil
}

func NotifyEmbyRefreshDownloadTaskChanged(syncFileId uint) error {
	if syncFileId == 0 {
		return nil
	}
	return NotifyEmbyRefreshDownloadTasksChanged([]uint{syncFileId})
}

func NotifyEmbyRefreshDownloadTasksChanged(syncFileIds []uint) error {
	syncFileIds = uniqueUintIds(syncFileIds)
	if len(syncFileIds) == 0 {
		return nil
	}

	var syncFiles []SyncFile
	if err := db.Db.Select("id", "sync_path_id").Where("id IN ?", syncFileIds).Find(&syncFiles).Error; err != nil {
		return err
	}
	syncPathIds := make([]uint, 0, len(syncFiles))
	for _, syncFile := range syncFiles {
		if syncFile.SyncPathId > 0 {
			syncPathIds = append(syncPathIds, syncFile.SyncPathId)
		}
	}
	syncPathIds = mergeSyncPathIds(syncPathIds, nil)
	return NotifyEmbyRefreshDownloadTasksChangedBySyncPathIds(syncPathIds)
}

func NotifyEmbyRefreshDownloadTasksChangedBySyncPathIds(syncPathIds []uint) error {
	var changed bool
	err := withEmbyRefreshTaskMutationLock(db.Db, func() error {
		return db.Db.Transaction(func(tx *gorm.DB) error {
			var err error
			changed, err = notifyEmbyRefreshDownloadTasksChangedBySyncPathIdsWithDB(tx, syncPathIds)
			return err
		})
	})
	if err != nil {
		return err
	}
	if changed {
		ScheduleNextEmbyLibraryRefreshCheck()
		TriggerEmbyLibraryRefreshCheck()
	}
	return nil
}

func notifyEmbyRefreshDownloadTasksChangedBySyncPathIdsWithDB(tx *gorm.DB, syncPathIds []uint) (bool, error) {
	if tx == nil {
		return false, nil
	}
	syncPathIds = mergeSyncPathIds(syncPathIds, nil)
	if len(syncPathIds) == 0 {
		return false, nil
	}

	libraryIds, err := getEmbyLibraryIdsBySyncPathIdsWithDB(tx, syncPathIds)
	if err != nil {
		return false, err
	}
	taskIds, err := getPendingEmbyRefreshTaskIdsByScopeWithDB(tx, syncPathIds, libraryIds)
	if err != nil {
		return false, err
	}
	if len(taskIds) == 0 {
		return false, nil
	}

	now := nowUnix()
	if err := tx.Model(&EmbyLibraryRefreshTask{}).
		Where("id IN ? AND status = ?", taskIds, EmbyLibraryRefreshStatusPending).
		Updates(map[string]any{
			"last_event_at":    now,
			"refresh_after_at": now + DefaultEmbyRefreshDebounceSeconds,
		}).Error; err != nil {
		return false, err
	}
	return true, nil
}

// ResetRefreshingEmbyLibraryRefreshTasks 服务启动时将遗留的刷新中任务安全回退为待执行状态。
func ResetRefreshingEmbyLibraryRefreshTasks() {
	resetRefreshingEmbyLibraryRefreshTasks()
}

func resetRefreshingEmbyLibraryRefreshTasks() {
	now := nowUnix()
	if err := db.Db.Model(&EmbyLibraryRefreshTask{}).
		Where("status = ?", EmbyLibraryRefreshStatusRefreshing).
		Updates(map[string]any{
			"status":           EmbyLibraryRefreshStatusPending,
			"last_event_at":    now,
			"refresh_after_at": now + DefaultEmbyRefreshDebounceSeconds,
			"error":            "服务重启后重置刷新中任务",
		}).Error; err != nil {
		helpers.AppLogger.Errorf("重置 媒体库刷新中任务失败：%v", err)
	}
}

// UpdatePendingEmbyRefreshTaskCheckResult 记录待刷新任务的最新检查时间与可选检查错误。
func UpdatePendingEmbyRefreshTaskCheckResult(task *EmbyLibraryRefreshTask, now int64, checkErr error) error {
	return updatePendingEmbyRefreshTaskCheckResult(task, now, checkErr)
}

func updatePendingEmbyRefreshTaskCheckResult(task *EmbyLibraryRefreshTask, now int64, checkErr error) error {
	if task == nil || task.ID == 0 {
		return nil
	}
	updates := map[string]any{
		"last_checked_at": now,
	}
	if checkErr != nil {
		updates["error"] = checkErr.Error()
	}
	return withEmbyRefreshTaskMutationLock(db.Db, func() error {
		result := db.Db.Model(&EmbyLibraryRefreshTask{}).
			Where(
				"id = ? AND status = ? AND last_event_at = ? AND refresh_after_at = ? AND deadline_at = ?",
				task.ID,
				EmbyLibraryRefreshStatusPending,
				task.LastEventAt,
				task.RefreshAfterAt,
				task.DeadlineAt,
			).
			Updates(updates)
		return result.Error
	})
}

// ClaimEmbyRefreshTaskForExecution 在事务与连接一致性约束下原子认领待执行刷新任务。
func ClaimEmbyRefreshTaskForExecution(task *EmbyLibraryRefreshTask, expectedConfigs ...*MediaServerConfig) (bool, error) {
	return claimEmbyRefreshTaskForExecution(task, expectedConfigs...)
}

func claimEmbyRefreshTaskForExecution(task *EmbyLibraryRefreshTask, expectedConfigs ...*MediaServerConfig) (bool, error) {
	if task == nil || task.ID == 0 {
		return false, nil
	}
	now := nowUnix()
	var claimed bool
	err := withEmbyRefreshTaskMutationLock(db.Db, func() error {
		return db.Db.Transaction(func(tx *gorm.DB) error {
			var current EmbyLibraryRefreshTask
			if err := lockEmbyRefreshTaskQuery(tx).First(&current, task.ID).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil
				}
				return err
			}
			if err := current.MediaServerType.Validate(); err != nil {
				return err
			}
			var config struct {
				Enabled               bool   `gorm:"column:enabled"`
				RefreshLibraryEnabled bool   `gorm:"column:refresh_library_enabled"`
				ServerURL             string `gorm:"column:server_url"`
				APIKey                string `gorm:"column:api_key"`
			}
			configErr := tx.Model(&MediaServerConfig{}).
				Select("enabled, refresh_library_enabled, server_url, api_key").
				Where("media_server_type = ?", current.MediaServerType).
				Take(&config).Error
			if configErr != nil {
				return configErr
			}
			if len(expectedConfigs) > 0 && (config.ServerURL != expectedConfigs[0].ServerURL || config.APIKey != expectedConfigs[0].APIKey) {
				return nil
			}
			if !config.Enabled || !config.RefreshLibraryEnabled || db.IsMaintenance(tx) {
				return nil
			}
			if current.Status != EmbyLibraryRefreshStatusPending ||
				current.RefreshAfterAt > now ||
				(current.DeadlineAt > 0 && current.DeadlineAt <= now) {
				return nil
			}
			result := tx.Model(&EmbyLibraryRefreshTask{}).
				Where("id = ? AND status = ?", current.ID, EmbyLibraryRefreshStatusPending).
				Updates(map[string]any{
					"status":          EmbyLibraryRefreshStatusRefreshing,
					"last_checked_at": now,
				})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 0 {
				return nil
			}
			current.Status = EmbyLibraryRefreshStatusRefreshing
			current.LastCheckedAt = now
			*task = current
			claimed = true
			return nil
		})
	})
	return claimed, err
}

// RequeueRefreshingEmbyRefreshTask 在配置变更中断时将刷新中任务安全回退到 pending。
func RequeueRefreshingEmbyRefreshTask(taskID uint, now int64) error {
	return db.Db.Model(&EmbyLibraryRefreshTask{}).
		Where("id = ? AND status = ?", taskID, EmbyLibraryRefreshStatusRefreshing).
		Updates(map[string]any{"status": EmbyLibraryRefreshStatusPending, "last_checked_at": now, "error": ""}).Error
}

// UpdateEmbyRefreshTaskFallbackLibrary 持久化条目级任务回退解析出的媒体库归属。
func UpdateEmbyRefreshTaskFallbackLibrary(taskID uint, libraryID, libraryName string) error {
	return db.Db.Model(&EmbyLibraryRefreshTask{}).Where("id = ?", taskID).Updates(map[string]any{
		"fallback_library_id":   libraryID,
		"fallback_library_name": libraryName,
	}).Error
}

// MarkEmbyRefreshTaskCompleted 将刷新中任务标记为已完成。
func MarkEmbyRefreshTaskCompleted(task *EmbyLibraryRefreshTask) error {
	return markEmbyRefreshTaskCompleted(task)
}

func markEmbyRefreshTaskCompleted(task *EmbyLibraryRefreshTask) error {
	if task == nil {
		return nil
	}
	now := nowUnix()
	result := db.Db.Model(&EmbyLibraryRefreshTask{}).
		Where("id = ? AND status = ?", task.ID, EmbyLibraryRefreshStatusRefreshing).
		Updates(map[string]any{
			"status":          EmbyLibraryRefreshStatusCompleted,
			"last_refresh_at": now,
			"last_checked_at": now,
			"error":           "",
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return nil
	}
	task.Status = EmbyLibraryRefreshStatusCompleted
	task.LastRefreshAt = now
	task.LastCheckedAt = now
	task.Error = ""
	return nil
}

// MarkEmbyRefreshTaskFailed 将刷新中任务标记为失败并记录原因。
func MarkEmbyRefreshTaskFailed(task *EmbyLibraryRefreshTask, reason string) error {
	return markEmbyRefreshTaskFailed(task, reason)
}

func markEmbyRefreshTaskFailed(task *EmbyLibraryRefreshTask, reason string) error {
	if task == nil {
		return nil
	}
	result := db.Db.Model(&EmbyLibraryRefreshTask{}).
		Where("id = ? AND status = ?", task.ID, EmbyLibraryRefreshStatusRefreshing).
		Updates(map[string]any{
			"status": EmbyLibraryRefreshStatusFailed,
			"error":  reason,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected > 0 {
		task.Status = EmbyLibraryRefreshStatusFailed
		task.Error = reason
	}
	return nil
}

// MarkEmbyRefreshTaskCancelled 将已超时的待执行刷新任务标记为已取消。
func MarkEmbyRefreshTaskCancelled(task *EmbyLibraryRefreshTask, reason string) error {
	return markEmbyRefreshTaskCancelled(task, reason)
}

func markEmbyRefreshTaskCancelled(task *EmbyLibraryRefreshTask, reason string) error {
	if task == nil || task.ID == 0 {
		return nil
	}
	now := nowUnix()
	return withEmbyRefreshTaskMutationLock(db.Db, func() error {
		result := db.Db.Model(&EmbyLibraryRefreshTask{}).
			Where(
				"id = ? AND status = ? AND deadline_at = ? AND deadline_at > ? AND deadline_at <= ?",
				task.ID,
				EmbyLibraryRefreshStatusPending,
				task.DeadlineAt,
				0,
				now,
			).
			Updates(map[string]any{
				"status":          EmbyLibraryRefreshStatusCancelled,
				"last_checked_at": now,
				"error":           reason,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 1 {
			task.Status = EmbyLibraryRefreshStatusCancelled
			task.LastCheckedAt = now
			task.Error = reason
		}
		return nil
	})
}

func uniqueUintIds(ids []uint) []uint {
	return mergeSyncPathIds(ids, nil)
}

// NowUnix 返回当前秒级 Unix 时间戳。
func NowUnix() int64 {
	return nowUnix()
}

func nowUnix() int64 {
	return time.Now().Unix()
}

// CancelEmbyRefreshTaskForIdentity 在服务器身份缺失或漂移时取消待执行刷新任务。
func CancelEmbyRefreshTaskForIdentity(task *EmbyLibraryRefreshTask, reason string) error {
	return cancelEmbyRefreshTaskForIdentity(task, reason)
}

func cancelEmbyRefreshTaskForIdentity(task *EmbyLibraryRefreshTask, reason string) error {
	return db.Db.Model(&EmbyLibraryRefreshTask{}).Where("id = ? AND status = ? AND server_id = ? AND last_event_at = ?", task.ID, EmbyLibraryRefreshStatusPending, task.ServerID, task.LastEventAt).Updates(map[string]any{"status": EmbyLibraryRefreshStatusCancelled, "error": reason, "last_checked_at": nowUnix()}).Error
}
