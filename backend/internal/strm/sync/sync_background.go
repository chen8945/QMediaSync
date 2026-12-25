package syncstrm

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	notificationmanager "qmediasync/internal/notification/manager"
	"qmediasync/internal/realtime"
)

// StrmSyncCompleteHandler 在 STRM 同步生成新文件后接收关联的刮削目录 ID 列表。
type StrmSyncCompleteHandler func(scrapePathIDs []uint)

type strmSyncCompleteHandlerBox struct {
	fn StrmSyncCompleteHandler
}

var strmSyncCompleteHandler atomic.Pointer[strmSyncCompleteHandlerBox]

// SetStrmSyncCompleteCallback 注册 STRM 同步完成触发关联刮削的回调；传 nil 清除回调。
func SetStrmSyncCompleteCallback(fn StrmSyncCompleteHandler) {
	if fn == nil {
		strmSyncCompleteHandler.Store(nil)
		return
	}
	strmSyncCompleteHandler.Store(&strmSyncCompleteHandlerBox{fn: fn})
}

func notifyStrmSyncComplete(scrapePathIDs []uint) {
	if len(scrapePathIDs) == 0 {
		return
	}
	box := strmSyncCompleteHandler.Load()
	if box == nil || box.fn == nil {
		return
	}
	ids := slices.Clone(scrapePathIDs)
	fn := box.fn
	go func() {
		defer func() {
			if r := recover(); r != nil && helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("STRM 同步完成回调执行时发生 panic：%v", r)
			}
		}()
		fn(ids)
	}()
}

// syncBackgroundService 管理后台文件记录更新、通知和后续任务。
type syncBackgroundService struct {
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	stopping bool
	workers  sync.WaitGroup
	done     chan struct{}
}

func newSyncBackgroundService() *syncBackgroundService {
	ctx, cancel := context.WithCancel(context.Background())
	return &syncBackgroundService{ctx: ctx, cancel: cancel, done: make(chan struct{})}
}

var defaultSyncBackgroundService = newSyncBackgroundService()

// InitSyncBackgroundService 在新同步入队前标记上次未正常结束的后台任务。
func InitSyncBackgroundService(ctx context.Context) error {
	return models.InterruptRunningSyncLedgers(ctx)
}

// StopSyncBackgroundService 取消后台工作并在给定期限内等待其实际退出。
func StopSyncBackgroundService(ctx context.Context) error {
	return defaultSyncBackgroundService.stop(ctx)
}

// WaitSyncBackgroundWorkers 等待默认后台服务当前已提交的任务执行完成，不关闭服务。
func WaitSyncBackgroundWorkers(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		defaultSyncBackgroundService.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (service *syncBackgroundService) submit(run func(context.Context)) bool {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.stopping {
		return false
	}
	service.workers.Add(1)
	go func() {
		defer service.workers.Done()
		run(service.ctx)
	}()
	return true
}

func (service *syncBackgroundService) stop(ctx context.Context) error {
	service.mu.Lock()
	if !service.stopping {
		service.stopping = true
		service.cancel()
		go func() {
			service.workers.Wait()
			close(service.done)
		}()
	}
	service.mu.Unlock()
	select {
	case <-service.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// backgroundLedgerView 在文件处理结束后，把缓存和目录使用权交给后台。
// 后台单独保存失败文件的保护信息，前台只保留已经确定的生成结果。
func (s *SyncStrm) backgroundLedgerView(record *models.Sync) *SyncStrm {
	account := &models.Account{BaseModel: models.BaseModel{ID: s.Account.ID}, SourceType: s.Account.SourceType, BaseUrl: s.Account.BaseUrl}
	config := s.Config
	config.VideoExt = slices.Clone(s.Config.VideoExt)
	config.MetaExt = slices.Clone(s.Config.MetaExt)
	config.ExcludeNames = slices.Clone(s.Config.ExcludeNames)
	config.ExcludeNameRegexes = slices.Clone(s.Config.ExcludeNameRegexes)
	config.excludeNameRegexes = slices.Clone(s.Config.excludeNameRegexes)

	var sync115View *Sync115
	rootConflict := false
	if s.sync115 != nil {
		s.sync115.pathMu.Lock()
		rootConflict = s.sync115.pathConflict
		if s.sync115.hasMappedPaths || len(s.sync115.mappedLocalPaths) > 0 {
			sync115View = &Sync115{
				hasMappedPaths:   s.sync115.hasMappedPaths,
				mappedLocalPaths: maps.Clone(s.sync115.mappedLocalPaths),
				paths:            maps.Clone(s.sync115.mappedDirFacts),
			}
		}
		s.sync115.pathMu.Unlock()
	}

	s.scanMu.Lock()
	view := &SyncStrm{
		Sync: record, Logger: s.Logger, timing: s.timing, Account: account,
		SourcePath: s.SourcePath, SourcePathId: s.SourcePathId, TargetPath: s.TargetPath, SyncPathId: s.SyncPathId,
		Config:       config,
		memSyncCache: s.memSyncCache, scopeRelease: s.scopeRelease, scopeLocalRoot: s.scopeLocalRoot,
		scanSucceededCount: s.scanSucceededCount, scanSkippedCount: s.scanSkippedCount, scanFailedCount: s.scanFailedCount,
		scanSkippedIDs: maps.Clone(s.scanSkippedIDs), scanBaiduSucceeded: maps.Clone(s.scanBaiduSucceeded),
		scanFailures:     maps.Clone(s.scanFailures),
		protectedFileIDs: maps.Clone(s.protectedFileIDs), protectedPickCodes: maps.Clone(s.protectedPickCodes),
		protectedLocalPaths: maps.Clone(s.protectedLocalPaths), missingCleanupReason: s.missingCleanupReason,
		protectedLocalDirectories: maps.Clone(s.protectedLocalDirectories),
		excludedLocalPaths:        maps.Clone(s.excludedLocalPaths),
		exclusionsPrepared:        s.exclusionsPrepared,
		sync115:                   sync115View,
		rootEvidence:              s.rootEvidence, rootEvidenceConflict: s.rootEvidenceConflict || rootConflict,
		rootEvidenceBaseID: s.rootEvidenceBaseID,
		root115Parts:       slices.Clone(s.root115Parts),
		local115Root:       s.local115Root,
	}
	s.scanMu.Unlock()
	s.memSyncCache = nil
	s.scopeRelease = nil
	s.scopeLocalRoot = ""
	s.rootEvidence = nil
	return view
}

func generationSnapshot(record *models.Sync) models.Sync {
	snapshot := *record
	if record.ScanSummary != nil {
		summary := *record.ScanSummary
		snapshot.ScanSummary = &summary
	}
	if record.ScanFailures != nil {
		failures := slices.Clone(*record.ScanFailures)
		snapshot.ScanFailures = &failures
	}
	if record.LedgerStatus != nil {
		status := *record.LedgerStatus
		snapshot.LedgerStatus = &status
	}
	if record.LedgerFinishedAt != nil {
		finishedAt := *record.LedgerFinishedAt
		snapshot.LedgerFinishedAt = &finishedAt
	}
	return snapshot
}

func (s *SyncStrm) startBackground(withLedger bool) {
	service := s.backgroundService
	if service == nil {
		service = defaultSyncBackgroundService
	}
	record := generationSnapshot(s.Sync)
	logger := s.Logger
	if logger == nil {
		logger = effectiveSyncLogger()
	}
	sourceType, ownsLogger := s.Account.SourceType, s.ownsLogger
	targets := s.drainEmbyRefreshTargets()
	var ledger *SyncStrm
	if withLedger {
		ledgerRecord := generationSnapshot(&record)
		ledger = s.backgroundLedgerView(&ledgerRecord)
	} else {
		s.releaseScope()
	}
	run := func(ctx context.Context) {
		if ownsLogger {
			defer logger.Close()
		}
		// 通知送达、下游队列与账本互不等待；所有日志使用者退出后才关闭句柄。
		var callbacks sync.WaitGroup
		callbacks.Go(func() { notifySyncGeneration(ctx, &record, sourceType) })
		if withLedger {
			callbacks.Go(func() { submitGenerationDownstream(ctx, &record, logger, targets) })
			ledger.Context = ctx
			ledger.runBackgroundLedger()
		}
		callbacks.Wait()
	}
	if service.submit(run) {
		return
	}
	// 关闭期间不再运行新账本，也不能留下永远待执行的记录。
	if ledger != nil {
		ledger.Context = service.ctx
		ledger.finishBackgroundLedger(realtime.SyncLedgerInterrupted, fmt.Errorf("后台服务已停止，同步文件记录更新未开始"))
		ledger.releaseScope()
	}
	logger.Warnf("后台服务已停止，跳过尚未发送的生成通知及下游提交：sync_id=%d", record.ID)
	if ownsLogger {
		logger.Close()
	}
}

func (s *SyncStrm) runBackgroundLedger() {
	defer s.releaseScope()
	if err := s.Context.Err(); err != nil {
		s.finishBackgroundLedger(realtime.SyncLedgerInterrupted, err)
		return
	}
	// 删除历史只移除展示记录，不能丢弃已经生成的文件账本。
	if err := s.Sync.UpdateLedger(s.Context, realtime.SyncLedgerRunning, nil, "", &s.timing); err != nil && !errors.Is(err, models.ErrSyncLedgerRecordDeleted) {
		s.finishBackgroundLedger(realtime.SyncLedgerFailed, fmt.Errorf("保存同步文件记录更新的开始状态失败：%w", err))
		return
	}
	s.Logger.Debugf("开始更新同步文件记录：sync_id=%d，sync_path_id=%d", s.Sync.ID, s.SyncPathId)
	err := s.handleTempTableDiff()
	status := realtime.SyncLedgerCompleted
	if s.Context.Err() != nil {
		status, err = realtime.SyncLedgerInterrupted, s.Context.Err()
	} else if err != nil {
		status = realtime.SyncLedgerFailed
	}
	s.finishBackgroundLedger(status, err)
}

func (s *SyncStrm) finishBackgroundLedger(status realtime.SyncLedgerStatus, cause error) {
	finishedAt := time.Now()
	message := "同步文件记录更新结束"
	switch status {
	case realtime.SyncLedgerCompleted:
		message = "同步文件记录更新完成"
	case realtime.SyncLedgerFailed:
		message = "同步文件记录更新失败"
	case realtime.SyncLedgerInterrupted:
		message = "同步文件记录更新中断"
	}
	reason := ""
	if cause != nil {
		reason = helpers.RedactSensitiveLog(cause.Error())
		s.Logger.Errorf(
			"%s：sync_id=%d，结果=%s，错误=%s",
			message,
			s.Sync.ID,
			status,
			reason,
		)
	} else {
		s.Logger.Infof(
			"%s：sync_id=%d，结果=%s",
			message,
			s.Sync.ID,
			status,
		)
	}
	// 服务停止后仍留出 5 秒保存结果；保存失败就保留未确认状态。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.Context), 5*time.Second)
	defer cancel()
	if err := s.Sync.UpdateLedger(ctx, status, &finishedAt, reason, &s.timing); err != nil && !errors.Is(err, models.ErrSyncLedgerRecordDeleted) {
		s.Logger.Errorf("同步文件记录更新结果未能保存，结束时间暂不可确认：sync_id=%d，错误=%v", s.Sync.ID, err)
		effectiveSyncLogger().Errorf("同步文件记录更新结果未能保存，结束时间暂不可确认：sync_id=%d，错误=%v", s.Sync.ID, err)
	}
}

func notifySyncGeneration(ctx context.Context, record *models.Sync, sourceType models.SourceType) {
	notif := record.BuildGenerationNotification(sourceType)
	if notif == nil {
		return
	}
	if manager := notificationmanager.GlobalEnhancedNotificationManager; manager != nil {
		if err := manager.SendNotification(ctx, notif); err != nil {
			helpers.AppLogger.Errorf("发送同步结果通知失败：%v", err)
		}
	}
}

// SubmitGenerationDownstream 触发同步完成后的媒体库刷新与关联刮削下游动作。
func SubmitGenerationDownstream(ctx context.Context, record *models.Sync, targets []models.EmbyRefreshTarget) {
	submitGenerationDownstream(ctx, record, effectiveSyncLogger(), targets)
}

func submitGenerationDownstream(ctx context.Context, record *models.Sync, logger *helpers.QLogger, targets []models.EmbyRefreshTarget) {
	if ctx.Err() != nil {
		return
	}
	if logger == nil {
		logger = effectiveSyncLogger()
	}
	if shouldRequestEmbyLibraryRefresh(int64(record.NewMeta), int64(record.NewStrm)) {
		logger.Info("检测到新的元数据或 STRM 文件，将根据媒体库设置安排是否刷新媒体库")
		if len(targets) == 0 {
			targets = []models.EmbyRefreshTarget{{MediaServerType: models.MediaServerEmby, TargetType: models.EmbyRefreshTargetTypeLibrary}, {MediaServerType: models.MediaServerJellyfin, TargetType: models.EmbyRefreshTargetTypeLibrary}}
		}
		if err := models.RequestMediaLibraryRefreshTargets(record.SyncPathId, targets); err != nil {
			logger.Errorf("提交媒体库刷新任务失败：%v", err)
		}
	}
	if ctx.Err() != nil {
		return
	}
	if record.NewStrm <= 0 {
		logger.Info("没有新的 STRM 生成，跳过关联的刮削任务")
		return
	}
	logger.Info("准备触发关联的刮削任务")
	var syncPath models.SyncPath
	if err := db.Db.WithContext(ctx).First(&syncPath, record.SyncPathId).Error; err != nil {
		logger.Errorf("查询关联刮削目录失败：%v", err)
		return
	}
	if ids := syncPath.GetScrapePathIds(); len(ids) > 0 {
		notifyStrmSyncComplete(ids)
	} else {
		logger.Info("关联的刮削目录为空，跳过触发刮削任务")
	}
}
