// Package cleanup 提供统一的数据库历史留存清理、手动清理与空间整理服务。
package cleanup

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// ErrCleanupInProgress 表示已有数据库清理任务正在执行，或数据库正处于恢复维护中。
var ErrCleanupInProgress = errors.New("数据库清理正在进行中，请稍后再试")

var errWebhookRefsStale = errors.New("webhook references changed during cleanup")

const (
	syncRetentionDays                   = 7
	transferTaskRetentionDays           = 7
	strmGenerationTaskRetentionDays     = 14
	directoryUploadProcessedTTL         = 30 * 24 * time.Hour
	mediaServerWebhookRetentionDays     = 30
	mediaServerRefreshItemRetentionDays = 7
	mediaServerTombstoneRetentionDays   = 30
	mediaServerEvidenceRetentionDays    = 7
	userSessionRetentionDays            = 7
	syncPathIdempotencyRetentionDays    = 7
	directoryOperationRetentionDays     = 7
	scrapeRecordRetentionDays           = 30
	failedBackupRecordRetentionDays     = 30

	cleanupBatchSize        = 500
	cleanupWebhookBatchSize = 200
)

// CleanupOptions 控制数据库清理任务需要执行的分类项。
type CleanupOptions struct {
	CleanSyncAndTransfer    bool `json:"clean_sync_and_transfer"`
	CleanMediaServerHistory bool `json:"clean_media_server_history"`
	CleanSessionsAndTemp    bool `json:"clean_sessions_and_temp"`
	CleanScrapeRecords      bool `json:"clean_scrape_records"`
	CleanFailedBackups      bool `json:"clean_failed_backups"`
	CompactDatabase         bool `json:"compact_database"`
}

// HasAny 返回是否至少勾选了一项清理或整理操作。
func (o CleanupOptions) HasAny() bool {
	return o.CleanSyncAndTransfer ||
		o.CleanMediaServerHistory ||
		o.CleanSessionsAndTemp ||
		o.CleanScrapeRecords ||
		o.CleanFailedBackups ||
		o.CompactDatabase
}

// CleanupResult 汇总各分类清理条数、空间整理结果以及面向用户的简明提示。
type CleanupResult struct {
	TotalDeleted       int64  `json:"total_deleted"`
	SyncAndTransfer    int64  `json:"sync_and_transfer"`
	MediaServerHistory int64  `json:"media_server_history"`
	SessionsAndTemp    int64  `json:"sessions_and_temp"`
	ScrapeRecords      int64  `json:"scrape_records"`
	FailedBackups      int64  `json:"failed_backups"`
	Compacted          bool   `json:"compacted"`
	Summary            string `json:"summary"`
}

type cleanupDetails struct {
	syncs                     int64
	downloadTasks             int64
	uploadTasks               int64
	uploadSessions            int64
	strmGenerationTasks       int64
	strmWebhookRequests       int64
	directoryUploadProcessed  int64
	webhookRecords            int64
	webhookTargets            int64
	observedEvidenceIndices   int64
	refreshTasks              int64
	itemStates                int64
	itemMemberships           int64
	itemEvidences             int64
	userSessions              int64
	syncPathIdempotency       int64
	directoryOperations       int64
	scrapeMediaFiles          int64
	media                     int64
	mediaSeasons              int64
	mediaEpisodes             int64
	backupRecords             int64
	lightweightSQLiteMaintRan bool
}

// CleanupService 提供进程内单飞防重入的数据库自动留存清理与手动清理能力。
type CleanupService struct {
	dbFn                          func() *gorm.DB
	nowFn                         func() time.Time
	running                       atomic.Bool
	beforeRunHook                 func(context.Context)                                  // 仅供包内测试验证并发单飞，不对外暴露。
	beforeMediaServerDeleteTxHook func(ctx context.Context, stage string, conn *gorm.DB) // 仅供包内测试模拟并发 Webhook 写入，不对外暴露。
}

// DefaultCleanupService 是共享给定时维护与 HTTP 手动清理入口的默认清理服务单例。
var DefaultCleanupService = NewCleanupService(func() *gorm.DB { return db.Db })

// NewCleanupService 创建绑定指定数据库连接获取函数的数据库清理服务。
func NewCleanupService(dbFn func() *gorm.DB) *CleanupService {
	return &CleanupService{
		dbFn:  dbFn,
		nowFn: time.Now,
	}
}

func (s *CleanupService) currentDB() (*gorm.DB, error) {
	if s == nil || s.dbFn == nil {
		return nil, errors.New("数据库连接获取器未初始化")
	}
	conn := s.dbFn()
	if conn == nil {
		return nil, errors.New("数据库连接为空")
	}
	return conn, nil
}

func (s *CleanupService) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// Run 按调用方勾选的分类执行手动数据库清理与可选空间整理。
func (s *CleanupService) Run(ctx context.Context, opts CleanupOptions) (CleanupResult, error) {
	return s.execute(ctx, opts, false)
}

// RunScheduled 执行每日自动留存清理（分类 1–5，不含 VACUUM）及 SQLite 轻量 WAL 回收与优化。
func (s *CleanupService) RunScheduled(ctx context.Context) (CleanupResult, error) {
	opts := CleanupOptions{
		CleanSyncAndTransfer:    true,
		CleanMediaServerHistory: true,
		CleanSessionsAndTemp:    true,
		CleanScrapeRecords:      true,
		CleanFailedBackups:      true,
		CompactDatabase:         false,
	}
	return s.execute(ctx, opts, true)
}

func (s *CleanupService) execute(ctx context.Context, opts CleanupOptions, lightweightMaintenance bool) (CleanupResult, error) {
	if s == nil {
		return CleanupResult{}, errors.New("数据库清理服务未初始化")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !s.running.CompareAndSwap(false, true) {
		return CleanupResult{}, ErrCleanupInProgress
	}
	defer s.running.Store(false)

	if s.beforeRunHook != nil {
		s.beforeRunHook(ctx)
	}

	conn, err := s.currentDB()
	if err != nil {
		return CleanupResult{}, err
	}

	startedAt := time.Now()
	now := s.now()
	var result CleanupResult
	var details cleanupDetails

	if opts.CleanSyncAndTransfer {
		count, err := s.cleanSyncAndTransfer(ctx, conn, now, &details)
		if err != nil {
			return CleanupResult{}, err
		}
		result.SyncAndTransfer = count
	}

	if opts.CleanMediaServerHistory {
		count, err := s.cleanMediaServerHistory(ctx, conn, now, &details)
		if err != nil {
			return CleanupResult{}, err
		}
		result.MediaServerHistory = count
	}

	if opts.CleanSessionsAndTemp {
		count, err := s.cleanSessionsAndTemp(ctx, conn, now, &details)
		if err != nil {
			return CleanupResult{}, err
		}
		result.SessionsAndTemp = count
	}

	if opts.CleanScrapeRecords {
		count, err := s.cleanScrapeRecords(ctx, conn, now, &details)
		if err != nil {
			return CleanupResult{}, err
		}
		result.ScrapeRecords = count
	}

	if opts.CleanFailedBackups {
		count, err := s.cleanFailedBackups(ctx, conn, now, &details)
		if err != nil {
			return CleanupResult{}, err
		}
		result.FailedBackups = count
	}

	if opts.CompactDatabase {
		compacted, err := s.compactDatabase(ctx, conn)
		if err != nil {
			return CleanupResult{}, err
		}
		result.Compacted = compacted
	} else if lightweightMaintenance {
		if err := s.runLightweightSQLiteMaintenance(ctx, conn, &details); err != nil {
			return CleanupResult{}, err
		}
	}

	result.TotalDeleted = result.SyncAndTransfer +
		result.MediaServerHistory +
		result.SessionsAndTemp +
		result.ScrapeRecords +
		result.FailedBackups
	result.Summary = formatCleanupSummary(result.TotalDeleted, result.Compacted)

	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("[数据库清理] %s", result.Summary)
		helpers.AppLogger.Debugf(
			"[数据库清理] 明细：syncs=%d download_tasks=%d upload_tasks=%d upload_sessions=%d strm_generation_tasks=%d strm_webhook_requests=%d directory_upload_processed_files=%d webhook_records=%d webhook_targets=%d observed_evidence_indices=%d refresh_tasks=%d item_states=%d item_memberships=%d item_evidences=%d user_sessions=%d sync_path_idempotency_records=%d directory_operations=%d scrape_media_files=%d media=%d media_seasons=%d media_episodes=%d backup_records=%d compacted=%t lightweight_sqlite=%t elapsed=%s",
			details.syncs,
			details.downloadTasks,
			details.uploadTasks,
			details.uploadSessions,
			details.strmGenerationTasks,
			details.strmWebhookRequests,
			details.directoryUploadProcessed,
			details.webhookRecords,
			details.webhookTargets,
			details.observedEvidenceIndices,
			details.refreshTasks,
			details.itemStates,
			details.itemMemberships,
			details.itemEvidences,
			details.userSessions,
			details.syncPathIdempotency,
			details.directoryOperations,
			details.scrapeMediaFiles,
			details.media,
			details.mediaSeasons,
			details.mediaEpisodes,
			details.backupRecords,
			result.Compacted,
			details.lightweightSQLiteMaintRan,
			time.Since(startedAt).Round(time.Millisecond),
		)
	}

	return result, nil
}

func withOperationGate(ctx context.Context, conn *gorm.DB, fn func(*gorm.DB) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	release, err := db.AcquireOperation(ctx, conn)
	if err != nil {
		if errors.Is(err, db.ErrMaintenance) {
			return fmt.Errorf("%w: %w", ErrCleanupInProgress, err)
		}
		return err
	}
	defer release()
	if err := fn(conn.WithContext(ctx)); err != nil {
		if errors.Is(err, db.ErrMaintenance) {
			return fmt.Errorf("%w: %w", ErrCleanupInProgress, err)
		}
		return err
	}
	return nil
}

func (s *CleanupService) cleanSyncAndTransfer(ctx context.Context, conn *gorm.DB, now time.Time, details *cleanupDetails) (int64, error) {
	var total int64

	// 1. 超过 7 天的终态同步记录。
	syncCutoff := now.AddDate(0, 0, -syncRetentionDays).UTC().UnixMilli()
	if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
		if !c.Migrator().HasTable(&models.Sync{}) {
			return nil
		}
		deleted, err := models.ClearExpiredSyncRecordsWithDB(ctx, c, syncCutoff)
		if err != nil {
			return err
		}
		details.syncs += deleted
		total += deleted
		return nil
	}); err != nil {
		return total, err
	}

	// 2. 超过 7 天的终态下载任务（含已取消）。
	transferCutoff := now.AddDate(0, 0, -transferTaskRetentionDays).UTC().UnixMilli()
	if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
		if !c.Migrator().HasTable(&models.DbDownloadTask{}) {
			return nil
		}
		deleted, err := models.ClearExpiredDownloadTasksWithDB(c, transferCutoff)
		if err != nil {
			return err
		}
		details.downloadTasks += deleted
		total += deleted
		return nil
	}); err != nil {
		return total, err
	}

	// 3. 超过 7 天且无待删源/待补发 STRM/活跃 STRM 依赖的终态上传任务（含已取消）及关联/孤儿上传会话。
	if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
		if !c.Migrator().HasTable(&models.DbUploadTask{}) {
			return nil
		}
		tasksDeleted, sessionsDeleted, err := models.ClearExpiredUploadTasksWithDB(c, transferCutoff)
		if err != nil {
			return err
		}
		details.uploadTasks += tasksDeleted
		details.uploadSessions += sessionsDeleted
		total += tasksDeleted + sessionsDeleted
		return nil
	}); err != nil {
		return total, err
	}

	// 4. 超过 14 天且无活跃父子依赖及待处理目录监控依赖的终态 STRM 生成任务。
	strmCutoff := now.AddDate(0, 0, -strmGenerationTaskRetentionDays).UTC().UnixMilli()
	strmDeleted, err := s.cleanExpiredStrmGenerationTasks(ctx, conn, strmCutoff)
	if err != nil {
		return total, err
	}
	details.strmGenerationTasks += strmDeleted
	total += strmDeleted

	// 4b. 超过 14 天且不关联任何活跃 STRM 生成任务的 Webhook 请求映射与幂等记录。
	strmWebhookDeleted, err := s.cleanExpiredStrmWebhookRequests(ctx, conn, strmCutoff)
	if err != nil {
		return total, err
	}
	details.strmWebhookRequests += strmWebhookDeleted
	total += strmWebhookDeleted

	// 5. 陈旧目录监控已处理记录（含无活跃上传任务的 pending_replace）。
	if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
		if !c.Migrator().HasTable(&models.DirectoryUploadProcessedFile{}) {
			return nil
		}
		deleted, err := models.CleanupDirectoryUploadProcessedFilesWithDB(c, now, directoryUploadProcessedTTL)
		if err != nil {
			return err
		}
		details.directoryUploadProcessed += deleted
		total += deleted
		return nil
	}); err != nil {
		return total, err
	}

	return total, nil
}

func (s *CleanupService) cleanExpiredStrmGenerationTasks(ctx context.Context, conn *gorm.DB, cutoff int64) (int64, error) {
	terminalStatuses := []models.StrmGenerationStatus{
		models.StrmGenerationStatusCompleted,
		models.StrmGenerationStatusFailed,
		models.StrmGenerationStatusCancelled,
		models.StrmGenerationStatusSkipped,
	}
	pendingProcessedResults := []models.DirectoryUploadProcessedResult{
		models.DirectoryUploadProcessedResultQueued,
		models.DirectoryUploadProcessedResultPendingReplace,
		models.DirectoryUploadProcessedResultUploadedPendingStrm,
		models.DirectoryUploadProcessedResultRemoteExistsPendingStrm,
		models.DirectoryUploadProcessedResultStrmEnqueueFailed,
	}

	var totalDeleted int64
	var lastID uint
	for {
		var batchDeleted int64
		var batchFound int
		if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
			if !c.Migrator().HasTable(&models.StrmGenerationTask{}) {
				return nil
			}
			hasProcessed := c.Migrator().HasTable(&models.DirectoryUploadProcessedFile{})
			hasUploadTasks := c.Migrator().HasTable(&models.DbUploadTask{})

			applyEligibility := func(q *gorm.DB) *gorm.DB {
				q = q.Where("status IN ?", terminalStatuses).
					Where("(CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?", cutoff).
					Where("NOT EXISTS (SELECT 1 FROM strm_generation_tasks child WHERE child.parent_task_id = strm_generation_tasks.id AND child.status NOT IN ?)", terminalStatuses).
					Where("(parent_task_id = 0 OR NOT EXISTS (SELECT 1 FROM strm_generation_tasks parent WHERE parent.id = strm_generation_tasks.parent_task_id AND parent.status NOT IN ?))", terminalStatuses)
				if hasProcessed {
					q = q.Where("(upload_task_id = 0 OR NOT EXISTS (SELECT 1 FROM directory_upload_processed_files p WHERE p.upload_task_id = strm_generation_tasks.upload_task_id AND p.result IN ?))", pendingProcessedResults)
				}
				if hasUploadTasks {
					q = q.Where(
						"(upload_task_id = 0 OR NOT EXISTS (SELECT 1 FROM upload_tasks u WHERE u.id = strm_generation_tasks.upload_task_id AND u.status = ? AND COALESCE(u.upload_result, '') <> ? AND u.source_cleanup_status = ?))",
						models.UploadStatusCompleted,
						models.UploadResultSkippedAfterRapidWait,
						models.UploadSourceCleanupStatusPending,
					)
				}
				return q
			}

			var candidateIDs []uint
			if err := applyEligibility(c.Model(&models.StrmGenerationTask{}).Where("id > ?", lastID)).
				Order("id ASC").
				Limit(cleanupBatchSize).
				Pluck("id", &candidateIDs).Error; err != nil {
				return err
			}
			batchFound = len(candidateIDs)
			if batchFound == 0 {
				return nil
			}
			lastID = candidateIDs[batchFound-1]

			return c.Transaction(func(tx *gorm.DB) error {
				res := applyEligibility(tx.Where("id IN ?", candidateIDs)).Delete(&models.StrmGenerationTask{})
				if res.Error != nil {
					return res.Error
				}
				batchDeleted = res.RowsAffected
				return nil
			})
		}); err != nil {
			return totalDeleted, err
		}
		totalDeleted += batchDeleted
		if batchFound < cleanupBatchSize {
			break
		}
	}
	return totalDeleted, nil
}

func (s *CleanupService) cleanExpiredStrmWebhookRequests(ctx context.Context, conn *gorm.DB, cutoff int64) (int64, error) {
	activeStatuses := []models.StrmGenerationStatus{
		models.StrmGenerationStatusPending,
		models.StrmGenerationStatusRunning,
		models.StrmGenerationStatusFinalizing,
		models.StrmGenerationStatusWaitingChildren,
	}

	var totalDeleted int64
	var lastID uint
	for {
		var batchDeleted int64
		var batchFound int
		if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
			if !c.Migrator().HasTable(&models.StrmWebhookRequest{}) {
				return nil
			}
			hasStrmTasks := c.Migrator().HasTable(&models.StrmGenerationTask{})

			var candidates []models.StrmWebhookRequest
			if err := c.Model(&models.StrmWebhookRequest{}).
				Where("id > ?", lastID).
				Where("(CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?", cutoff).
				Order("id ASC").
				Limit(cleanupBatchSize).
				Find(&candidates).Error; err != nil {
				return err
			}
			batchFound = len(candidates)
			if batchFound == 0 {
				return nil
			}
			lastID = candidates[batchFound-1].ID

			candidateIDs := make([]uint, 0, len(candidates))
			for i := range candidates {
				candidateIDs = append(candidateIDs, candidates[i].ID)
			}

			return c.Transaction(func(tx *gorm.DB) error {
				var current []models.StrmWebhookRequest
				if err := tx.Model(&models.StrmWebhookRequest{}).
					Where("id IN ?", candidateIDs).
					Where("(CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?", cutoff).
					Find(&current).Error; err != nil {
					return err
				}
				if len(current) == 0 {
					return nil
				}

				refTaskIDSet := make(map[uint]struct{})
				refTaskIDs := make([]uint, 0, len(current))
				for i := range current {
					for _, taskID := range current[i].AssociatedTaskIDs() {
						if _, ok := refTaskIDSet[taskID]; ok {
							continue
						}
						refTaskIDSet[taskID] = struct{}{}
						refTaskIDs = append(refTaskIDs, taskID)
					}
				}

				activeTaskSet := make(map[uint]struct{})
				if hasStrmTasks && len(refTaskIDs) > 0 {
					for start := 0; start < len(refTaskIDs); start += cleanupBatchSize {
						end := min(start+cleanupBatchSize, len(refTaskIDs))
						var activeIDs []uint
						if err := tx.Model(&models.StrmGenerationTask{}).
							Where("id IN ? AND status IN ?", refTaskIDs[start:end], activeStatuses).
							Pluck("id", &activeIDs).Error; err != nil {
							return err
						}
						for _, id := range activeIDs {
							activeTaskSet[id] = struct{}{}
						}
					}
				}

				deletableIDs := make([]uint, 0, len(current))
				for i := range current {
					protected := false
					for _, taskID := range current[i].AssociatedTaskIDs() {
						if _, active := activeTaskSet[taskID]; active {
							protected = true
							break
						}
					}
					if !protected {
						deletableIDs = append(deletableIDs, current[i].ID)
					}
				}
				if len(deletableIDs) == 0 {
					return nil
				}

				res := tx.Where("id IN ?", deletableIDs).
					Where("(CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?", cutoff).
					Delete(&models.StrmWebhookRequest{})
				if res.Error != nil {
					return res.Error
				}
				batchDeleted = res.RowsAffected
				return nil
			})
		}); err != nil {
			return totalDeleted, err
		}
		totalDeleted += batchDeleted
		if batchFound < cleanupBatchSize {
			break
		}
	}
	return totalDeleted, nil
}

type mediaServerStateKey struct {
	mediaServerType models.MediaServerType
	serverID        string
	itemID          string
}

type mediaServerTargetItemKey struct {
	serverID string
	itemID   string
}

type mediaServerWebhookRefs struct {
	evidenceIDs         map[uint]struct{}
	stateIDs            map[uint]struct{}
	stateKeys           map[mediaServerStateKey]struct{}
	targetItemKeys      map[mediaServerTargetItemKey]struct{}
	unsafeServerIDs     map[string]struct{}
	hasWebhookRecords   bool
	hasWebhookTargets   bool
	sampledAt           int64
	maxRecordID         uint
	maxRecordUpdatedAt  int64
	maxTargetID         uint
	maxTargetUpdatedAt  int64
	recentRecordDigests map[uint][sha256.Size]byte
	recentTargetDigests map[uint][sha256.Size]byte
}

func newMediaServerWebhookRefs() *mediaServerWebhookRefs {
	return &mediaServerWebhookRefs{
		evidenceIDs:         make(map[uint]struct{}),
		stateIDs:            make(map[uint]struct{}),
		stateKeys:           make(map[mediaServerStateKey]struct{}),
		targetItemKeys:      make(map[mediaServerTargetItemKey]struct{}),
		unsafeServerIDs:     make(map[string]struct{}),
		recentRecordDigests: make(map[uint][sha256.Size]byte),
		recentTargetDigests: make(map[uint][sha256.Size]byte),
	}
}

func hashWebhookRecordFields(inputJSON, planJSON, observationJSON string) [sha256.Size]byte {
	h := sha256.New()
	_, _ = h.Write([]byte(inputJSON))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(planJSON))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(observationJSON))
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out
}

func (r *mediaServerWebhookRefs) markEvidence(id uint) {
	if id > 0 {
		r.evidenceIDs[id] = struct{}{}
	}
}

func (r *mediaServerWebhookRefs) markStateID(id uint) {
	if id > 0 {
		r.stateIDs[id] = struct{}{}
	}
}

func (r *mediaServerWebhookRefs) markStateKey(kind models.MediaServerType, serverID, itemID string) {
	if serverID != "" && itemID != "" {
		r.stateKeys[mediaServerStateKey{mediaServerType: kind, serverID: serverID, itemID: itemID}] = struct{}{}
	}
}

func (r *mediaServerWebhookRefs) markTargetItem(serverID, itemID string) {
	if serverID != "" && itemID != "" {
		r.targetItemKeys[mediaServerTargetItemKey{serverID: serverID, itemID: itemID}] = struct{}{}
	}
}

func (r *mediaServerWebhookRefs) isStateProtected(state models.EmbyItemState) bool {
	if _, unsafe := r.unsafeServerIDs[state.ServerID]; unsafe {
		return true
	}
	if _, ok := r.stateIDs[state.ID]; ok {
		return true
	}
	if _, ok := r.stateKeys[mediaServerStateKey{
		mediaServerType: state.MediaServerType,
		serverID:        state.ServerID,
		itemID:          state.ItemID,
	}]; ok {
		return true
	}
	if _, ok := r.targetItemKeys[mediaServerTargetItemKey{
		serverID: state.ServerID,
		itemID:   state.ItemID,
	}]; ok {
		return true
	}
	return false
}

func (r *mediaServerWebhookRefs) isEvidenceProtected(id uint, serverID string) bool {
	if _, unsafe := r.unsafeServerIDs[serverID]; unsafe {
		return true
	}
	_, ok := r.evidenceIDs[id]
	return ok
}

func (s *CleanupService) cleanMediaServerHistory(ctx context.Context, conn *gorm.DB, now time.Time, details *cleanupDetails) (int64, error) {
	var total int64

	// 1. 超过 30 天的终态 Webhook 记录（done / unresolved），级联清理关联目标和观测索引。
	webhookCutoff := now.AddDate(0, 0, -mediaServerWebhookRetentionDays).UTC().UnixMilli()
	webhookDeleted, err := s.cleanExpiredWebhookRecords(ctx, conn, webhookCutoff, details)
	if err != nil {
		return total, err
	}
	total += webhookDeleted

	// 2. 超过 7 天的终态 item:* 媒体条目刷新任务（保留 library:* 刷新任务及所有活跃任务）。
	refreshCutoff := now.AddDate(0, 0, -mediaServerRefreshItemRetentionDays).UTC().UnixMilli()
	if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
		if !c.Migrator().HasTable(&models.EmbyLibraryRefreshTask{}) {
			return nil
		}
		res := c.Where("(target_type = ? OR task_key LIKE ?) AND target_type <> ? AND status IN ? AND (CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?",
			models.EmbyLibraryRefreshTargetTypeItem,
			"item:%",
			models.EmbyLibraryRefreshTargetTypeLibrary,
			[]string{
				models.EmbyLibraryRefreshStatusCompleted,
				models.EmbyLibraryRefreshStatusFailed,
				models.EmbyLibraryRefreshStatusCancelled,
			},
			refreshCutoff,
		).Delete(&models.EmbyLibraryRefreshTask{})
		if res.Error != nil {
			return res.Error
		}
		details.refreshTasks += res.RowsAffected
		total += res.RowsAffected
		return nil
	}); err != nil {
		return total, err
	}

	// 3. 扫描仍保留的 Webhook 记录与目标，收集全部受保护的条目状态与证据 ID。
	refs, err := s.collectRetainedWebhookRefs(ctx, conn)
	if err != nil {
		return total, err
	}

	// 4. 超过 30 天且未被保留 Webhook 引用的已删除条目墓碑，级联清理其成员投影。
	tombstoneCutoff := now.AddDate(0, 0, -mediaServerTombstoneRetentionDays).UTC().UnixMilli()
	tombstoneDeleted, refs, err := s.cleanExpiredMediaItemTombstones(ctx, conn, tombstoneCutoff, refs, details)
	if err != nil {
		return total, err
	}
	total += tombstoneDeleted

	// 5. 超过 7 天且不再被任何条目状态、成员投影、当前索引、观测索引或保留 Webhook 引用的旧证据快照。
	evidenceCutoff := now.AddDate(0, 0, -mediaServerEvidenceRetentionDays).UTC().UnixMilli()
	evidenceDeleted, _, err := s.cleanUnreferencedMediaItemEvidences(ctx, conn, evidenceCutoff, refs, details)
	if err != nil {
		return total, err
	}
	total += evidenceDeleted

	return total, nil
}

func (s *CleanupService) cleanExpiredWebhookRecords(ctx context.Context, conn *gorm.DB, cutoff int64, details *cleanupDetails) (int64, error) {
	terminalStatuses := []string{models.EmbyWebhookDone, models.EmbyWebhookUnresolved}
	var totalDeleted int64
	var lastID uint

	for {
		var batchFound int
		if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
			if !c.Migrator().HasTable(&models.EmbyWebhookRecord{}) {
				return nil
			}
			hasTargets := c.Migrator().HasTable(&models.EmbyWebhookTarget{})
			hasObservedIndices := c.Migrator().HasTable(&models.EmbyObservedEvidenceIndex{})

			var batchRecords, batchTargets, batchObserved int64
			if err := c.Transaction(func(tx *gorm.DB) error {
				var ids []uint
				if err := tx.Model(&models.EmbyWebhookRecord{}).
					Where("id > ? AND status IN ? AND (CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?", lastID, terminalStatuses, cutoff).
					Order("id ASC").
					Limit(cleanupWebhookBatchSize).
					Pluck("id", &ids).Error; err != nil {
					return err
				}
				batchFound = len(ids)
				if batchFound == 0 {
					return nil
				}
				lastID = ids[batchFound-1]

				// 先在事务内按终态与截止时间精确删除父记录，再仅删除已无父记录对应的子目标和观测索引，
				// 确保并发状态变更时不会提前删空仍存活父记录的关联表。
				recRes := tx.Where(
					"id IN ? AND status IN ? AND (CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?",
					ids, terminalStatuses, cutoff,
				).Delete(&models.EmbyWebhookRecord{})
				if recRes.Error != nil {
					return recRes.Error
				}
				batchRecords = recRes.RowsAffected
				if batchRecords == 0 {
					return nil
				}

				if hasTargets {
					res := tx.Where("webhook_record_id IN ?", ids).
						Where("NOT EXISTS (SELECT 1 FROM media_server_webhook_records r WHERE r.id = media_server_webhook_targets.webhook_record_id)").
						Delete(&models.EmbyWebhookTarget{})
					if res.Error != nil {
						return res.Error
					}
					batchTargets = res.RowsAffected
				}
				if hasObservedIndices {
					res := tx.Where("record_id IN ?", ids).
						Where("NOT EXISTS (SELECT 1 FROM media_server_webhook_records r WHERE r.id = media_server_observed_evidence_indices.record_id)").
						Delete(&models.EmbyObservedEvidenceIndex{})
					if res.Error != nil {
						return res.Error
					}
					batchObserved = res.RowsAffected
				}
				return nil
			}); err != nil {
				return err
			}
			details.webhookRecords += batchRecords
			details.webhookTargets += batchTargets
			details.observedEvidenceIndices += batchObserved
			totalDeleted += batchRecords + batchTargets + batchObserved
			return nil
		}); err != nil {
			return totalDeleted, err
		}
		if batchFound < cleanupWebhookBatchSize {
			break
		}
	}

	// 兜底清理历史遗留的孤儿目标与孤儿观测索引。
	if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
		if !c.Migrator().HasTable(&models.EmbyWebhookRecord{}) {
			return nil
		}
		if c.Migrator().HasTable(&models.EmbyWebhookTarget{}) {
			res := c.Where("NOT EXISTS (SELECT 1 FROM media_server_webhook_records r WHERE r.id = media_server_webhook_targets.webhook_record_id)").
				Delete(&models.EmbyWebhookTarget{})
			if res.Error != nil {
				return res.Error
			}
			details.webhookTargets += res.RowsAffected
			totalDeleted += res.RowsAffected
		}
		if c.Migrator().HasTable(&models.EmbyObservedEvidenceIndex{}) {
			res := c.Where("NOT EXISTS (SELECT 1 FROM media_server_webhook_records r WHERE r.id = media_server_observed_evidence_indices.record_id)").
				Delete(&models.EmbyObservedEvidenceIndex{})
			if res.Error != nil {
				return res.Error
			}
			details.observedEvidenceIndices += res.RowsAffected
			totalDeleted += res.RowsAffected
		}
		return nil
	}); err != nil {
		return totalDeleted, err
	}

	return totalDeleted, nil
}

func (s *CleanupService) collectRetainedWebhookRefs(ctx context.Context, conn *gorm.DB) (*mediaServerWebhookRefs, error) {
	refs := newMediaServerWebhookRefs()
	refs.sampledAt = s.now().UTC().UnixMilli()

	// 先采样当前 Webhook 记录与目标表的高水位，用于后续删除事务检测并发新写入/更新。
	type webhookHighWater struct {
		MaxID        uint  `gorm:"column:max_id"`
		MaxUpdatedAt int64 `gorm:"column:max_updated_at"`
	}
	if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
		if c.Migrator().HasTable(&models.EmbyWebhookRecord{}) {
			refs.hasWebhookRecords = true
			var hw webhookHighWater
			if err := c.Model(&models.EmbyWebhookRecord{}).
				Select("COALESCE(MAX(id), 0) AS max_id, COALESCE(MAX(updated_at), 0) AS max_updated_at").
				Scan(&hw).Error; err != nil {
				return err
			}
			refs.maxRecordID = hw.MaxID
			refs.maxRecordUpdatedAt = hw.MaxUpdatedAt
		}
		if c.Migrator().HasTable(&models.EmbyWebhookTarget{}) {
			refs.hasWebhookTargets = true
			var hw webhookHighWater
			if err := c.Model(&models.EmbyWebhookTarget{}).
				Select("COALESCE(MAX(id), 0) AS max_id, COALESCE(MAX(updated_at), 0) AS max_updated_at").
				Scan(&hw).Error; err != nil {
				return err
			}
			refs.maxTargetID = hw.MaxID
			refs.maxTargetUpdatedAt = hw.MaxUpdatedAt
		}
		return nil
	}); err != nil {
		return nil, err
	}

	// 1. 扫描所有保留的 media_server_webhook_records。
	if refs.hasWebhookRecords {
		var lastRecordID uint
		for {
			var batchLen int
			if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
				var records []models.EmbyWebhookRecord
				if err := c.Select("id", "updated_at", "media_server_type", "server_id", "item_id", "input_json", "plan_json", "observation_json").
					Where("id > ?", lastRecordID).
					Order("id ASC").
					Limit(cleanupWebhookBatchSize).
					Find(&records).Error; err != nil {
					return err
				}
				batchLen = len(records)
				for _, rec := range records {
					lastRecordID = rec.ID
					if rec.UpdatedAt >= refs.sampledAt {
						refs.recentRecordDigests[rec.ID] = hashWebhookRecordFields(rec.InputJSON, rec.PlanJSON, rec.ObservationJSON)
					}
					refs.markStateKey(rec.MediaServerType, rec.ServerID, rec.ItemID)
					if rec.ObservationJSON != "" {
						var obsRefs []struct {
							EvidenceID uint `json:"evidence_id"`
							StateID    uint `json:"expected_state_id"`
							SnapshotID uint `json:"expected_snapshot_id"`
						}
						if err := json.Unmarshal([]byte(rec.ObservationJSON), &obsRefs); err != nil {
							refs.unsafeServerIDs[rec.ServerID] = struct{}{}
						} else {
							for _, ref := range obsRefs {
								refs.markEvidence(ref.EvidenceID)
								refs.markEvidence(ref.SnapshotID)
								refs.markStateID(ref.StateID)
							}
						}
					}
					if rec.InputJSON != "" {
						var input models.EmbyDeletionInput
						if err := json.Unmarshal([]byte(rec.InputJSON), &input); err != nil {
							refs.unsafeServerIDs[rec.ServerID] = struct{}{}
						} else {
							collectDeletionInputRefs(refs, rec.MediaServerType, rec.ServerID, input)
						}
					}
					if rec.PlanJSON != "" {
						var plan models.EmbyDeletionPlan
						if err := json.Unmarshal([]byte(rec.PlanJSON), &plan); err != nil {
							refs.unsafeServerIDs[rec.ServerID] = struct{}{}
						} else {
							planServerID := rec.ServerID
							if planServerID == "" {
								planServerID = plan.Input.ServerID
							}
							collectDeletionInputRefs(refs, rec.MediaServerType, rec.ServerID, plan.Input)
							for _, sup := range plan.Supplements {
								refs.markEvidence(sup.Owner.SnapshotID)
								refs.markStateKey(rec.MediaServerType, planServerID, sup.Owner.ItemID)
							}
							for _, target := range plan.Targets {
								for _, owner := range target.Owners {
									refs.markEvidence(owner.SnapshotID)
									refs.markStateKey(rec.MediaServerType, planServerID, owner.ItemID)
								}
								for _, binding := range target.SourceBindings {
									refs.markEvidence(binding.Owner.SnapshotID)
									refs.markStateKey(rec.MediaServerType, planServerID, binding.Owner.ItemID)
								}
							}
						}
					}
				}
				return nil
			}); err != nil {
				return nil, err
			}
			if batchLen < cleanupWebhookBatchSize {
				break
			}
		}
	}

	// 2. 扫描所有保留的 media_server_webhook_targets。
	if refs.hasWebhookTargets {
		var lastTargetID uint
		for {
			var batchLen int
			if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
				var targets []models.EmbyWebhookTarget
				if err := c.Select("id", "updated_at", "server_id", "target_json").
					Where("id > ?", lastTargetID).
					Order("id ASC").
					Limit(cleanupWebhookBatchSize).
					Find(&targets).Error; err != nil {
					return err
				}
				batchLen = len(targets)
				for _, row := range targets {
					lastTargetID = row.ID
					if row.UpdatedAt >= refs.sampledAt {
						refs.recentTargetDigests[row.ID] = sha256.Sum256([]byte(row.TargetJSON))
					}
					if row.TargetJSON == "" {
						continue
					}
					var target models.EmbyDeletionTarget
					if err := json.Unmarshal([]byte(row.TargetJSON), &target); err != nil {
						refs.unsafeServerIDs[row.ServerID] = struct{}{}
						continue
					}
					for _, owner := range target.Owners {
						refs.markEvidence(owner.SnapshotID)
						refs.markTargetItem(row.ServerID, owner.ItemID)
					}
					for _, binding := range target.SourceBindings {
						refs.markEvidence(binding.Owner.SnapshotID)
						refs.markTargetItem(row.ServerID, binding.Owner.ItemID)
					}
				}
				return nil
			}); err != nil {
				return nil, err
			}
			if batchLen < cleanupWebhookBatchSize {
				break
			}
		}
	}

	return refs, nil
}

func webhookRefsStaleTx(tx *gorm.DB, refs *mediaServerWebhookRefs) (bool, error) {
	if refs == nil {
		return false, nil
	}
	if refs.hasWebhookRecords {
		// 快路径：先用 EXISTS 短路检测新插入或更高毫秒更新，零 JSON 列读取。
		var changed bool
		if err := tx.Raw(
			"SELECT EXISTS (SELECT 1 FROM media_server_webhook_records WHERE id > ? OR updated_at > ?)",
			refs.maxRecordID, refs.maxRecordUpdatedAt,
		).Scan(&changed).Error; err != nil {
			return false, err
		}
		if changed {
			return true, nil
		}
		// 仅当高水位落在采样同毫秒边界内时，再对当前毫秒内记录做摘要核验，防止同毫秒原地更新漏检。
		if refs.maxRecordUpdatedAt >= refs.sampledAt {
			var rows []models.EmbyWebhookRecord
			if err := tx.Model(&models.EmbyWebhookRecord{}).
				Select("id", "input_json", "plan_json", "observation_json").
				Where("updated_at >= ?", refs.sampledAt).
				Find(&rows).Error; err != nil {
				return false, err
			}
			for _, row := range rows {
				prev, ok := refs.recentRecordDigests[row.ID]
				if !ok || prev != hashWebhookRecordFields(row.InputJSON, row.PlanJSON, row.ObservationJSON) {
					return true, nil
				}
			}
		}
	}
	if refs.hasWebhookTargets {
		var changed bool
		if err := tx.Raw(
			"SELECT EXISTS (SELECT 1 FROM media_server_webhook_targets WHERE id > ? OR updated_at > ?)",
			refs.maxTargetID, refs.maxTargetUpdatedAt,
		).Scan(&changed).Error; err != nil {
			return false, err
		}
		if changed {
			return true, nil
		}
		if refs.maxTargetUpdatedAt >= refs.sampledAt {
			var rows []models.EmbyWebhookTarget
			if err := tx.Model(&models.EmbyWebhookTarget{}).
				Select("id", "target_json").
				Where("updated_at >= ?", refs.sampledAt).
				Find(&rows).Error; err != nil {
				return false, err
			}
			for _, row := range rows {
				prev, ok := refs.recentTargetDigests[row.ID]
				if !ok || prev != sha256.Sum256([]byte(row.TargetJSON)) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func collectDeletionInputRefs(refs *mediaServerWebhookRefs, kind models.MediaServerType, serverID string, input models.EmbyDeletionInput) {
	if input.ServerID != "" {
		serverID = input.ServerID
	}
	if input.ItemID != "" {
		refs.markStateKey(kind, serverID, input.ItemID)
	}
	for _, owner := range input.Owners {
		refs.markEvidence(owner.Evidence.ID)
		refs.markEvidence(owner.Item.SnapshotID)
		if owner.Item.ItemId != "" {
			refs.markStateKey(kind, serverID, owner.Item.ItemId)
		}
		if owner.Evidence.ItemID != "" {
			refs.markStateKey(kind, serverID, owner.Evidence.ItemID)
		}
		for _, link := range owner.Links {
			refs.markEvidence(link.SnapshotID)
		}
	}
}

func (s *CleanupService) cleanExpiredMediaItemTombstones(ctx context.Context, conn *gorm.DB, cutoff int64, refs *mediaServerWebhookRefs, details *cleanupDetails) (int64, *mediaServerWebhookRefs, error) {
	var totalDeleted int64
	var lastID uint
	var batchRetries int

	for {
		var batchFound int
		nextLastID := lastID
		var batchStates, batchMemberships int64

		err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
			if !c.Migrator().HasTable(&models.EmbyItemState{}) {
				return nil
			}
			hasWebhookRecords := c.Migrator().HasTable(&models.EmbyWebhookRecord{})
			hasObservedIndices := c.Migrator().HasTable(&models.EmbyObservedEvidenceIndex{})
			hasMediaItems := c.Migrator().HasTable(&models.EmbyMediaItem{})
			hasMemberships := c.Migrator().HasTable(&models.EmbyItemMembership{})

			applyGuards := func(q *gorm.DB) *gorm.DB {
				q = q.Where("deleted = ? AND (CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?", true, cutoff)
				if hasWebhookRecords {
					q = q.Where("NOT EXISTS (SELECT 1 FROM media_server_webhook_records r WHERE r.media_server_type = media_server_item_states.media_server_type AND r.server_id = media_server_item_states.server_id AND r.item_id = media_server_item_states.item_id)")
				}
				if hasObservedIndices {
					q = q.Where("NOT EXISTS (SELECT 1 FROM media_server_observed_evidence_indices o WHERE o.media_server_type = media_server_item_states.media_server_type AND o.server_id = media_server_item_states.server_id AND o.item_id = media_server_item_states.item_id)")
				}
				if hasMediaItems {
					q = q.Where("NOT EXISTS (SELECT 1 FROM media_server_items i WHERE i.media_server_type = media_server_item_states.media_server_type AND i.server_id = media_server_item_states.server_id AND i.item_id = media_server_item_states.item_id)")
				}
				return q
			}

			var candidates []models.EmbyItemState
			if err := applyGuards(c.Model(&models.EmbyItemState{}).Where("id > ?", lastID)).
				Order("id ASC").
				Limit(cleanupWebhookBatchSize).
				Find(&candidates).Error; err != nil {
				return err
			}
			batchFound = len(candidates)
			if batchFound == 0 {
				return nil
			}

			eligible := make([]models.EmbyItemState, 0, len(candidates))
			for _, state := range candidates {
				nextLastID = state.ID
				if refs.isStateProtected(state) {
					continue
				}
				eligible = append(eligible, state)
			}
			if len(eligible) == 0 {
				return nil
			}

			if s.beforeMediaServerDeleteTxHook != nil {
				s.beforeMediaServerDeleteTxHook(ctx, "tombstones", c)
			}

			return c.Transaction(func(tx *gorm.DB) error {
				stale, staleErr := webhookRefsStaleTx(tx, refs)
				if staleErr != nil {
					return staleErr
				}
				if stale {
					return errWebhookRefsStale
				}
				var txStates, txMemberships int64
				for _, state := range eligible {
					res := applyGuards(tx.Where("id = ?", state.ID)).Delete(&models.EmbyItemState{})
					if res.Error != nil {
						return res.Error
					}
					if res.RowsAffected == 0 {
						continue
					}
					txStates += res.RowsAffected

					if hasMemberships {
						memRes := tx.Where("media_server_type = ? AND server_id = ? AND item_id = ?", state.MediaServerType, state.ServerID, state.ItemID).
							Delete(&models.EmbyItemMembership{})
						if memRes.Error != nil {
							return memRes.Error
						}
						txMemberships += memRes.RowsAffected
					}
				}
				batchStates = txStates
				batchMemberships = txMemberships
				return nil
			})
		})
		if err != nil {
			if errors.Is(err, errWebhookRefsStale) {
				if batchRetries < 1 {
					batchRetries++
					refreshed, refreshErr := s.collectRetainedWebhookRefs(ctx, conn)
					if refreshErr != nil {
						return totalDeleted, refs, refreshErr
					}
					refs = refreshed
					continue
				}
				// 重试 1 次后仍检测到并发 Webhook 变更，安全跳过本批以避免误删新引用墓碑。
				lastID = nextLastID
				batchRetries = 0
				if batchFound < cleanupWebhookBatchSize {
					break
				}
				continue
			}
			return totalDeleted, refs, err
		}

		details.itemStates += batchStates
		details.itemMemberships += batchMemberships
		totalDeleted += batchStates + batchMemberships
		lastID = nextLastID
		batchRetries = 0
		if batchFound < cleanupWebhookBatchSize {
			break
		}
	}

	// 清理已失去对应条目的孤儿成员投影。
	if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
		if !c.Migrator().HasTable(&models.EmbyItemMembership{}) || !c.Migrator().HasTable(&models.EmbyItemState{}) {
			return nil
		}
		res := c.Where("NOT EXISTS (SELECT 1 FROM media_server_item_states s WHERE s.media_server_type = media_server_item_memberships.media_server_type AND s.server_id = media_server_item_memberships.server_id AND s.item_id = media_server_item_memberships.item_id)").
			Delete(&models.EmbyItemMembership{})
		if res.Error != nil {
			return res.Error
		}
		details.itemMemberships += res.RowsAffected
		totalDeleted += res.RowsAffected
		return nil
	}); err != nil {
		return totalDeleted, refs, err
	}

	return totalDeleted, refs, nil
}

func (s *CleanupService) cleanUnreferencedMediaItemEvidences(ctx context.Context, conn *gorm.DB, cutoff int64, refs *mediaServerWebhookRefs, details *cleanupDetails) (int64, *mediaServerWebhookRefs, error) {
	type evidenceCandidate struct {
		ID       uint
		ServerID string
	}

	var totalDeleted int64
	var lastID uint
	var batchRetries int

	for {
		var batchFound int
		nextLastID := lastID
		var batchEvidences int64

		err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
			if !c.Migrator().HasTable(&models.EmbyItemEvidence{}) {
				return nil
			}
			hasStates := c.Migrator().HasTable(&models.EmbyItemState{})
			hasMemberships := c.Migrator().HasTable(&models.EmbyItemMembership{})
			hasObservedIndices := c.Migrator().HasTable(&models.EmbyObservedEvidenceIndex{})
			hasItems := c.Migrator().HasTable(&models.EmbyMediaItem{})
			hasSyncFiles := c.Migrator().HasTable(&models.EmbyMediaSyncFile{})

			applyGuards := func(q *gorm.DB) *gorm.DB {
				q = q.Where("(CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?", cutoff)
				if hasStates {
					q = q.Where("NOT EXISTS (SELECT 1 FROM media_server_item_states s WHERE s.evidence_id = media_server_item_evidences.id)")
				}
				if hasMemberships {
					q = q.Where("NOT EXISTS (SELECT 1 FROM media_server_item_memberships m WHERE m.evidence_id = media_server_item_evidences.id)")
				}
				if hasObservedIndices {
					q = q.Where("NOT EXISTS (SELECT 1 FROM media_server_observed_evidence_indices o WHERE o.evidence_id = media_server_item_evidences.id)")
				}
				if hasItems {
					q = q.Where("NOT EXISTS (SELECT 1 FROM media_server_items i WHERE i.snapshot_id = media_server_item_evidences.id)")
				}
				if hasSyncFiles {
					q = q.Where("NOT EXISTS (SELECT 1 FROM media_server_item_sync_files l WHERE l.snapshot_id = media_server_item_evidences.id)")
				}
				return q
			}

			var candidates []evidenceCandidate
			if err := applyGuards(c.Model(&models.EmbyItemEvidence{}).Select("id", "server_id").Where("id > ?", lastID)).
				Order("id ASC").
				Limit(cleanupWebhookBatchSize).
				Find(&candidates).Error; err != nil {
				return err
			}
			batchFound = len(candidates)
			if batchFound == 0 {
				return nil
			}

			deleteIDs := make([]uint, 0, len(candidates))
			for _, candidate := range candidates {
				nextLastID = candidate.ID
				if refs.isEvidenceProtected(candidate.ID, candidate.ServerID) {
					continue
				}
				deleteIDs = append(deleteIDs, candidate.ID)
			}
			if len(deleteIDs) == 0 {
				return nil
			}

			if s.beforeMediaServerDeleteTxHook != nil {
				s.beforeMediaServerDeleteTxHook(ctx, "evidences", c)
			}

			return c.Transaction(func(tx *gorm.DB) error {
				stale, staleErr := webhookRefsStaleTx(tx, refs)
				if staleErr != nil {
					return staleErr
				}
				if stale {
					return errWebhookRefsStale
				}
				res := applyGuards(tx.Where("id IN ?", deleteIDs)).Delete(&models.EmbyItemEvidence{})
				if res.Error != nil {
					return res.Error
				}
				batchEvidences = res.RowsAffected
				return nil
			})
		})
		if err != nil {
			if errors.Is(err, errWebhookRefsStale) {
				if batchRetries < 1 {
					batchRetries++
					refreshed, refreshErr := s.collectRetainedWebhookRefs(ctx, conn)
					if refreshErr != nil {
						return totalDeleted, refs, refreshErr
					}
					refs = refreshed
					continue
				}
				// 重试 1 次后仍检测到并发 Webhook 变更，安全跳过本批以避免误删新引用证据快照。
				lastID = nextLastID
				batchRetries = 0
				if batchFound < cleanupWebhookBatchSize {
					break
				}
				continue
			}
			return totalDeleted, refs, err
		}

		details.itemEvidences += batchEvidences
		totalDeleted += batchEvidences
		lastID = nextLastID
		batchRetries = 0
		if batchFound < cleanupWebhookBatchSize {
			break
		}
	}

	return totalDeleted, refs, nil
}

func (s *CleanupService) cleanSessionsAndTemp(ctx context.Context, conn *gorm.DB, now time.Time, details *cleanupDetails) (int64, error) {
	var total int64

	// 1. 过期或已撤销超过 7 天的登录会话。
	sessionCutoff := now.AddDate(0, 0, -userSessionRetentionDays).UTC().UnixMilli()
	if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
		if !c.Migrator().HasTable(&models.UserSession{}) {
			return nil
		}
		res := c.Where("(revoked_at > 0 AND revoked_at < ?) OR (expires_at > 0 AND expires_at < ?)", sessionCutoff, sessionCutoff).
			Delete(&models.UserSession{})
		if res.Error != nil {
			return res.Error
		}
		details.userSessions += res.RowsAffected
		total += res.RowsAffected
		return nil
	}); err != nil {
		return total, err
	}

	// 2. 超过 7 天的同步目录创建幂等记录。
	idemCutoff := now.AddDate(0, 0, -syncPathIdempotencyRetentionDays).UTC().UnixMilli()
	if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
		if !c.Migrator().HasTable(&models.SyncPathIdempotencyRecord{}) {
			return nil
		}
		res := c.Where("(CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?", idemCutoff).
			Delete(&models.SyncPathIdempotencyRecord{})
		if res.Error != nil {
			return res.Error
		}
		details.syncPathIdempotency += res.RowsAffected
		total += res.RowsAffected
		return nil
	}); err != nil {
		return total, err
	}

	// 3. 超过 7 天的终态（completed / failed）目录后台操作记录，绝不删除 pending / running。
	dirOpCutoff := now.AddDate(0, 0, -directoryOperationRetentionDays).UTC().UnixMilli()
	if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
		if !c.Migrator().HasTable(&models.DirectoryOperation{}) {
			return nil
		}
		res := c.Where("status IN ? AND (CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?",
			[]string{"completed", "failed"}, dirOpCutoff).
			Delete(&models.DirectoryOperation{})
		if res.Error != nil {
			return res.Error
		}
		details.directoryOperations += res.RowsAffected
		total += res.RowsAffected
		return nil
	}); err != nil {
		return total, err
	}

	return total, nil
}

func (s *CleanupService) cleanScrapeRecords(ctx context.Context, conn *gorm.DB, now time.Time, details *cleanupDetails) (int64, error) {
	cutoff := now.AddDate(0, 0, -scrapeRecordRetentionDays).UTC().UnixMilli()
	allowedStatuses := []models.ScrapeMediaStatus{
		models.ScrapeMediaStatusRenamed,
		models.ScrapeMediaStatusIgnore,
	}

	type scrapeMediaCandidate struct {
		ID             uint
		MediaId        uint
		MediaSeasonId  uint
		MediaEpisodeId uint
	}

	var total int64
	var lastID uint
	for {
		var batchFound int
		if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
			if !c.Migrator().HasTable(&models.ScrapeMediaFile{}) {
				return nil
			}
			var batchFilesDeleted, mediaDeleted, seasonDeleted, episodeDeleted int64
			if err := c.Transaction(func(tx *gorm.DB) error {
				var candidates []scrapeMediaCandidate
				if err := tx.Model(&models.ScrapeMediaFile{}).
					Select("id", "media_id", "media_season_id", "media_episode_id").
					Where(
						"id > ? AND status IN ? AND (CASE WHEN status = ? AND renamed_at > 0 THEN renamed_at WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?",
						lastID,
						allowedStatuses,
						models.ScrapeMediaStatusRenamed,
						cutoff,
					).
					Order("id ASC").
					Limit(cleanupBatchSize).
					Find(&candidates).Error; err != nil {
					return err
				}
				batchFound = len(candidates)
				if batchFound == 0 {
					return nil
				}
				lastID = candidates[batchFound-1].ID

				ids := make([]uint, 0, len(candidates))
				mediaIDs := make([]uint, 0, len(candidates))
				seasonIDs := make([]uint, 0, len(candidates))
				episodeIDs := make([]uint, 0, len(candidates))
				seenMedia := make(map[uint]struct{}, len(candidates))
				seenSeason := make(map[uint]struct{}, len(candidates))
				seenEpisode := make(map[uint]struct{}, len(candidates))
				for _, item := range candidates {
					ids = append(ids, item.ID)
					if item.MediaId > 0 {
						if _, ok := seenMedia[item.MediaId]; !ok {
							seenMedia[item.MediaId] = struct{}{}
							mediaIDs = append(mediaIDs, item.MediaId)
						}
					}
					if item.MediaSeasonId > 0 {
						if _, ok := seenSeason[item.MediaSeasonId]; !ok {
							seenSeason[item.MediaSeasonId] = struct{}{}
							seasonIDs = append(seasonIDs, item.MediaSeasonId)
						}
					}
					if item.MediaEpisodeId > 0 {
						if _, ok := seenEpisode[item.MediaEpisodeId]; !ok {
							seenEpisode[item.MediaEpisodeId] = struct{}{}
							episodeIDs = append(episodeIDs, item.MediaEpisodeId)
						}
					}
				}

				for chunk := range slices.Chunk(ids, cleanupBatchSize) {
					res := tx.Where(
						"id IN ? AND status IN ? AND (CASE WHEN status = ? AND renamed_at > 0 THEN renamed_at WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?",
						chunk,
						allowedStatuses,
						models.ScrapeMediaStatusRenamed,
						cutoff,
					).Delete(&models.ScrapeMediaFile{})
					if res.Error != nil {
						return res.Error
					}
					batchFilesDeleted += res.RowsAffected
				}

				var err error
				mediaDeleted, seasonDeleted, episodeDeleted, err = models.DeleteUnreferencedScrapeMetadataTx(tx, mediaIDs, seasonIDs, episodeIDs)
				return err
			}); err != nil {
				return err
			}
			details.scrapeMediaFiles += batchFilesDeleted
			details.media += mediaDeleted
			details.mediaSeasons += seasonDeleted
			details.mediaEpisodes += episodeDeleted
			total += batchFilesDeleted + mediaDeleted + seasonDeleted + episodeDeleted
			return nil
		}); err != nil {
			return total, err
		}
		if batchFound < cleanupBatchSize {
			break
		}
	}

	// 兜底按严格引用计数 == 0 且超过 30 天清理历史遗留的孤儿 media_episodes、media_seasons、media，
	// 防止并发刮削任务刚插入、尚未被 ScrapeMediaFile.Save 关联的新元数据被误删。
	if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
		hasFiles := c.Migrator().HasTable(&models.ScrapeMediaFile{})
		hasEpisodes := c.Migrator().HasTable(&models.MediaEpisode{})
		hasSeasons := c.Migrator().HasTable(&models.MediaSeason{})
		hasMedia := c.Migrator().HasTable(&models.Media{})
		if !hasFiles {
			return nil
		}
		var epDeleted, seasonDeleted, mediaDeleted int64
		if err := c.Transaction(func(tx *gorm.DB) error {
			if hasEpisodes {
				res := tx.Where("(CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?", cutoff).
					Where("NOT EXISTS (SELECT 1 FROM scrape_media_files f WHERE f.media_episode_id = media_episodes.id)").
					Delete(&models.MediaEpisode{})
				if res.Error != nil {
					return res.Error
				}
				epDeleted = res.RowsAffected
			}
			if hasSeasons {
				q := tx.Where("(CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?", cutoff).
					Where("NOT EXISTS (SELECT 1 FROM scrape_media_files f WHERE f.media_season_id = media_seasons.id)")
				if hasEpisodes {
					q = q.Where("NOT EXISTS (SELECT 1 FROM media_episodes e WHERE e.media_season_id = media_seasons.id)")
				}
				res := q.Delete(&models.MediaSeason{})
				if res.Error != nil {
					return res.Error
				}
				seasonDeleted = res.RowsAffected
			}
			if hasMedia {
				q := tx.Where("(CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?", cutoff).
					Where("NOT EXISTS (SELECT 1 FROM scrape_media_files f WHERE f.media_id = media.id)")
				if hasSeasons {
					q = q.Where("NOT EXISTS (SELECT 1 FROM media_seasons s WHERE s.media_id = media.id)")
				}
				if hasEpisodes {
					q = q.Where("NOT EXISTS (SELECT 1 FROM media_episodes e WHERE e.media_id = media.id)")
				}
				res := q.Delete(&models.Media{})
				if res.Error != nil {
					return res.Error
				}
				mediaDeleted = res.RowsAffected
			}
			return nil
		}); err != nil {
			return err
		}
		details.mediaEpisodes += epDeleted
		details.mediaSeasons += seasonDeleted
		details.media += mediaDeleted
		total += epDeleted + seasonDeleted + mediaDeleted
		return nil
	}); err != nil {
		return total, err
	}

	return total, nil
}

func (s *CleanupService) cleanFailedBackups(ctx context.Context, conn *gorm.DB, now time.Time, details *cleanupDetails) (int64, error) {
	cutoff := now.AddDate(0, 0, -failedBackupRecordRetentionDays).UTC().UnixMilli()
	var total int64
	if err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
		if !c.Migrator().HasTable(&models.BackupRecord{}) {
			return nil
		}
		// 仅清理失败、取消或未确认的历史状态记录，绝不删除 completed 记录，也不触碰磁盘备份文件。
		res := c.Where("status IN ? AND (CASE WHEN updated_at > 0 THEN updated_at ELSE created_at END) < ?",
			[]string{
				models.BackupStatusFailed,
				models.BackupStatusCancelled,
				models.BackupStatusUnconfirmed,
			},
			cutoff,
		).Delete(&models.BackupRecord{})
		if res.Error != nil {
			return res.Error
		}
		details.backupRecords += res.RowsAffected
		total += res.RowsAffected
		return nil
	}); err != nil {
		return total, err
	}
	return total, nil
}

func (s *CleanupService) runLightweightSQLiteMaintenance(ctx context.Context, conn *gorm.DB, details *cleanupDetails) error {
	if conn == nil || conn.Config == nil || conn.Dialector == nil || conn.Dialector.Name() != "sqlite" {
		return nil
	}
	return withOperationGate(ctx, conn, func(c *gorm.DB) error {
		if err := c.Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error; err != nil {
			return err
		}
		if err := db.OptimizeSQLite(c); err != nil {
			return err
		}
		details.lightweightSQLiteMaintRan = true
		return nil
	})
}

func (s *CleanupService) compactDatabase(ctx context.Context, conn *gorm.DB) (bool, error) {
	if conn == nil || conn.Config == nil || conn.Dialector == nil {
		return false, nil
	}
	switch conn.Dialector.Name() {
	case "sqlite":
		// 必须在任何数据库事务之外执行 VACUUM，同时通过 AcquireOperation 与恢复维护门禁协同。
		err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
			if err := c.Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error; err != nil {
				return err
			}
			if err := db.OptimizeSQLite(c); err != nil {
				return err
			}
			return c.Exec("VACUUM").Error
		})
		return err == nil, err
	case "postgres":
		err := withOperationGate(ctx, conn, func(c *gorm.DB) error {
			return c.Exec("ANALYZE").Error
		})
		return err == nil, err
	default:
		return false, nil
	}
}

func formatCleanupSummary(totalDeleted int64, compacted bool) string {
	switch {
	case totalDeleted > 0 && compacted:
		return fmt.Sprintf("清理完成，共清理 %s 条无用历史记录，并已完成数据库空间整理", formatIntWithCommas(totalDeleted))
	case totalDeleted > 0:
		return fmt.Sprintf("清理完成，共清理 %s 条无用历史记录", formatIntWithCommas(totalDeleted))
	case compacted:
		return "整理完成，当前没有需要清理的历史记录，已完成数据库空间整理"
	default:
		return "清理完成，当前没有需要清理的历史记录"
	}
}

func formatIntWithCommas(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	raw := strconv.FormatInt(n, 10)
	if len(raw) <= 3 {
		if neg {
			return "-" + raw
		}
		return raw
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(raw) % 3
	if rem > 0 {
		b.WriteString(raw[:rem])
		if len(raw) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(raw); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(raw[i : i+3])
	}
	return b.String()
}
