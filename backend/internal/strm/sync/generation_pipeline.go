package syncstrm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/clients"
	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	syncscope "qmediasync/internal/syncscope"
)

const (
	// DefaultStrmGenerationWorkers 是生产环境下 STRM 生成管道的默认有界并发 worker 数（2–4）。
	DefaultStrmGenerationWorkers = 2
	// MinStrmGenerationWorkers 是测试/最小模式允许的 worker 数下限。
	MinStrmGenerationWorkers = 1
	// MaxStrmGenerationWorkers 是有界 worker 并发上限。
	MaxStrmGenerationWorkers = 4
)

// StrmGenerationPipelineOptions 配置事件驱动的多 worker STRM 生成管道。
type StrmGenerationPipelineOptions struct {
	Service          *StrmGenerationService
	WorkerCount      int
	FallbackInterval time.Duration
	BatchLimit       int
}

type strmPipelineJob struct {
	task        *models.StrmGenerationTask
	taskCtx     context.Context
	configs     generationConfigs
	blockers    []*models.StrmGenerationTask
	directories *generationDirectories
}

// StrmGenerationPipeline 是事件驱动、2–4 路有界并发、支持实时取消在途任务与未绑定 STRM 生成的执行管道。
type StrmGenerationPipeline struct {
	service          *StrmGenerationService
	workerCount      int
	fallbackInterval time.Duration
	batchLimit       int

	notifyCh    chan struct{}
	slotFreedCh chan struct{}
	jobCh       chan strmPipelineJob

	mu            sync.Mutex
	running       bool
	stopping      bool
	cancel        context.CancelFunc
	activeCancels map[uint]context.CancelFunc
	cancelledIDs  map[uint]struct{}
	wg            sync.WaitGroup
}

// NewStrmGenerationPipeline 创建事件驱动的有界多 worker STRM 生成管道。
func NewStrmGenerationPipeline(opts StrmGenerationPipelineOptions) *StrmGenerationPipeline {
	service := opts.Service
	if service == nil {
		service = NewStrmGenerationService()
	}
	workers := opts.WorkerCount
	if workers <= 0 {
		workers = DefaultStrmGenerationWorkers
	}
	if workers < MinStrmGenerationWorkers {
		workers = MinStrmGenerationWorkers
	}
	if workers > MaxStrmGenerationWorkers {
		workers = MaxStrmGenerationWorkers
	}
	interval := opts.FallbackInterval
	if interval <= 0 {
		interval = strmGenerationWorkerInterval
	}
	batchLimit := opts.BatchLimit
	if batchLimit <= 0 {
		batchLimit = max(workers, strmGenerationWorkerBatch)
	}
	return &StrmGenerationPipeline{
		service:          service,
		workerCount:      workers,
		fallbackInterval: interval,
		batchLimit:       batchLimit,
		notifyCh:         make(chan struct{}, 1),
		slotFreedCh:      make(chan struct{}, 1),
		activeCancels:    make(map[uint]context.CancelFunc),
		cancelledIDs:     make(map[uint]struct{}),
	}
}

// WorkerCount 返回当前管道的有界并发 worker 数。
func (p *StrmGenerationPipeline) WorkerCount() int {
	if p == nil {
		return 0
	}
	return p.workerCount
}

// Notify 立即以非阻塞方式唤醒调度协程领取新任务。
func (p *StrmGenerationPipeline) Notify() {
	if p == nil {
		return
	}
	select {
	case p.notifyCh <- struct{}{}:
	default:
	}
}

// ActiveTaskCount 返回当前正在执行中的任务数量。
func (p *StrmGenerationPipeline) ActiveTaskCount() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.activeCancels)
}

// Start 启动事件驱动调度器与有界 worker 池；重复调用为幂等空操作。
func (p *StrmGenerationPipeline) Start(ctx context.Context) {
	if p == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	if p.running {
		p.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	p.cancel = cancel
	p.running = true
	p.stopping = false
	p.jobCh = make(chan strmPipelineJob, p.workerCount)
	p.activeCancels = make(map[uint]context.CancelFunc)
	p.cancelledIDs = make(map[uint]struct{})

	// 启动有界 worker 协程。
	for range p.workerCount {
		p.wg.Add(1)
		go p.runWorker(runCtx, p.jobCh)
	}
	// 启动单一事件驱动调度协程。
	p.wg.Add(1)
	go p.runDispatcher(runCtx, p.jobCh)
	p.mu.Unlock()
}

// Stop 取消全部在途任务并等待调度协程与全部 worker 完整退出（零协程泄漏）。
func (p *StrmGenerationPipeline) Stop() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if !p.running {
		p.stopping = true
		p.mu.Unlock()
		return
	}
	p.stopping = true
	cancel := p.cancel
	cancels := make([]context.CancelFunc, 0, len(p.activeCancels))
	for _, c := range p.activeCancels {
		if c != nil {
			cancels = append(cancels, c)
		}
	}
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	for _, c := range cancels {
		c()
	}
	p.wg.Wait()

	p.mu.Lock()
	p.running = false
	p.cancel = nil
	p.jobCh = nil
	clear(p.activeCancels)
	clear(p.cancelledIDs)
	p.mu.Unlock()
}

// CancelTask 取消指定任务（待执行、等待子任务、收尾或正在运行中的任务）；
// 若任务正在本管道内执行，会立即取消其上下文，且同时取消父任务下所有活跃子任务。
func (p *StrmGenerationPipeline) CancelTask(ctx context.Context, taskID uint) (*models.StrmGenerationTask, []uint, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	task, cancelledIDs, alreadyCancelled, err := models.CancelStrmGenerationTask(ctx, taskID)
	if err != nil {
		return nil, nil, false, err
	}
	if p != nil && len(cancelledIDs) > 0 {
		p.cancelActiveTaskIDs(cancelledIDs)
	}
	if !alreadyCancelled && task != nil && task.ParentTaskId > 0 {
		var svc *StrmGenerationService
		var notify func()
		if p != nil {
			svc = p.service
			notify = p.Notify
		}
		triggerParentRefreshAfterChildCancel(ctx, svc, task.ParentTaskId, notify)
	}
	return task, cancelledIDs, alreadyCancelled, nil
}

func (p *StrmGenerationPipeline) cancelActiveTaskIDs(ids []uint) {
	p.mu.Lock()
	toCancel := make([]context.CancelFunc, 0, len(ids))
	for _, id := range ids {
		if cancel, ok := p.activeCancels[id]; ok && cancel != nil {
			p.cancelledIDs[id] = struct{}{}
			toCancel = append(toCancel, cancel)
		}
	}
	p.mu.Unlock()
	for _, cancel := range toCancel {
		cancel()
	}
}

func (p *StrmGenerationPipeline) isExplicitlyCancelled(taskID uint) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.cancelledIDs[taskID]
	return ok
}

func (p *StrmGenerationPipeline) registerActiveTask(taskID uint, cancel context.CancelFunc) {
	p.mu.Lock()
	p.activeCancels[taskID] = cancel
	p.mu.Unlock()
}

func (p *StrmGenerationPipeline) finishActiveTask(taskID uint, cancel context.CancelFunc) {
	if cancel != nil {
		cancel()
	}
	p.mu.Lock()
	delete(p.activeCancels, taskID)
	delete(p.cancelledIDs, taskID)
	p.mu.Unlock()
	select {
	case p.slotFreedCh <- struct{}{}:
	default:
	}
}

func (p *StrmGenerationPipeline) activeSnapshot() (int, map[uint]struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	exclude := make(map[uint]struct{}, len(p.activeCancels))
	for id := range p.activeCancels {
		exclude[id] = struct{}{}
	}
	return len(p.activeCancels), exclude
}

func (p *StrmGenerationPipeline) runDispatcher(ctx context.Context, jobCh chan strmPipelineJob) {
	defer p.wg.Done()
	defer close(jobCh)

	ticker := time.NewTicker(p.fallbackInterval)
	defer ticker.Stop()

	zeroDispatchCount := 0
	for {
		if ctx.Err() != nil {
			return
		}
		dispatched, hasMore, err := p.dispatchAvailable(ctx, jobCh)
		if err != nil && !errors.Is(err, context.Canceled) {
			helpers.AppLogger.Errorf("调度 STRM 生成队列失败：%v", err)
		}
		if err == nil && hasMore {
			activeCount, _ := p.activeSnapshot()
			if dispatched > 0 {
				zeroDispatchCount = 0
				// 仍有空闲槽位且队列未清空时继续派发，无需等待定时器。
				if activeCount < p.workerCount {
					continue
				}
			} else if zeroDispatchCount < 3 && activeCount < p.workerCount {
				// 候选任务在派发瞬间均被并发取消或状态变更时，立即复查后续任务而不空等保底周期。
				zeroDispatchCount++
				continue
			} else {
				zeroDispatchCount = 0
			}
		} else {
			zeroDispatchCount = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-p.notifyCh:
		case <-p.slotFreedCh:
		case <-ticker.C:
		}
	}
}

func (p *StrmGenerationPipeline) dispatchAvailable(ctx context.Context, jobCh chan strmPipelineJob) (int, bool, error) {
	activeCount, excludeIDs := p.activeSnapshot()
	available := p.workerCount - activeCount
	if available <= 0 {
		return 0, false, nil
	}
	limit := min(available, p.batchLimit)

	var blockers, tasks []*models.StrmGenerationTask
	for {
		var err error
		blockers, err = models.GetStrmGenerationFinalizingRetries()
		if err != nil {
			return 0, false, err
		}
		tasks, err = selectGenerationTasksExcluding(ctx, limit, blockers, excludeIDs)
		if err == nil {
			break
		}
		missing, ok := errors.AsType[*generationSyncPathMissingError](err)
		if !ok {
			return 0, false, err
		}
		if _, retireErr := models.RetireStrmGenerationTasksForMissingSyncPath(ctx, missing.syncPathID); retireErr != nil {
			return 0, false, retireErr
		}
	}
	if len(tasks) == 0 {
		return 0, false, nil
	}

	configs, err := prepareGenerationConfigs(ctx, tasks)
	if err != nil {
		return 0, false, err
	}
	sharedDirs := &generationDirectories{now: time.Now}
	dispatched := 0
	for _, task := range tasks {
		if ctx.Err() != nil {
			return dispatched, false, ctx.Err()
		}
		// 先登记 taskCancel 再执行 MarkRunning / 复核 finalizing 状态，消除派发窗口内的实时取消竞态。
		taskCtx, taskCancel := context.WithCancel(ctx)
		p.registerActiveTask(task.ID, taskCancel)
		if task.Status != models.StrmGenerationStatusFinalizing {
			if err := task.MarkRunning(); err != nil {
				// 并发取消或状态已变化时清理登记并跳过，不影响批次其他任务。
				p.finishActiveTask(task.ID, taskCancel)
				continue
			}
		} else {
			fresh, err := models.GetStrmGenerationTaskByID(task.ID)
			if err != nil {
				p.finishActiveTask(task.ID, taskCancel)
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				return dispatched, false, err
			}
			if fresh == nil || fresh.Status != models.StrmGenerationStatusFinalizing {
				p.finishActiveTask(task.ID, taskCancel)
				continue
			}
			task = fresh
		}
		if p.isExplicitlyCancelled(task.ID) || taskCtx.Err() != nil {
			p.finishActiveTask(task.ID, taskCancel)
			continue
		}
		job := strmPipelineJob{
			task:        task,
			taskCtx:     taskCtx,
			configs:     configs,
			blockers:    blockers,
			directories: sharedDirs,
		}
		select {
		case jobCh <- job:
			dispatched++
		case <-ctx.Done():
			p.finishActiveTask(task.ID, taskCancel)
			return dispatched, false, ctx.Err()
		}
	}
	return dispatched, len(tasks) == limit, nil
}

func (p *StrmGenerationPipeline) runWorker(pipelineCtx context.Context, jobCh <-chan strmPipelineJob) {
	defer p.wg.Done()
	for job := range jobCh {
		p.executeJob(pipelineCtx, job)
	}
}

func (p *StrmGenerationPipeline) executeJob(pipelineCtx context.Context, job strmPipelineJob) {
	task := job.task
	p.mu.Lock()
	taskCancel := p.activeCancels[task.ID]
	p.mu.Unlock()
	defer p.finishActiveTask(task.ID, taskCancel)

	ctx := job.taskCtx
	finish := func() {
		err := completeStrmGenerationTaskAfterSideEffects(ctx, p.service, task)
		if err == nil || errors.Is(err, models.ErrStrmGenerationTaskCancelled) {
			return
		}
		if missing, ok := errors.AsType[*generationSyncPathMissingError](err); ok {
			_, _ = models.RetireStrmGenerationTasksForMissingSyncPath(pipelineCtx, missing.syncPathID)
			return
		}
		if !errors.Is(err, context.Canceled) {
			helpers.AppLogger.Errorf("收尾 STRM 生成任务失败：task_id=%d err=%v", task.ID, err)
		}
	}

	if task.Status == models.StrmGenerationStatusFinalizing {
		finish()
		return
	}

	result, err := processStrmGenerationTask(ctx, p.service, task, job.configs, job.blockers, job.directories)
	if err != nil {
		if result != nil {
			return
		}
		if p.isExplicitlyCancelled(task.ID) || errors.Is(err, models.ErrStrmGenerationTaskCancelled) {
			return
		}
		if missing, ok := errors.AsType[*generationSyncPathMissingError](err); ok {
			_, _ = models.RetireStrmGenerationTasksForMissingSyncPath(pipelineCtx, missing.syncPathID)
			if task.SyncPathId != missing.syncPathID {
				_ = task.ReturnPending()
			}
			return
		}
		if errors.Is(err, errGenerationDependencyWait) || errors.Is(err, errGenerationDependencyCheck) {
			_ = task.ReturnPending()
			return
		}
		if pipelineCtx.Err() != nil || errors.Is(err, context.Canceled) {
			return
		}
		if task.ParentTaskId > 0 {
			parent, progressErr := models.MarkStrmGenerationChildFailed(task.ID, task.ParentTaskId, helpers.SafeLogError(err))
			if progressErr == nil {
				_ = submitStrmGenerationParentRefreshIfReady(ctx, p.service, parent)
			} else if !errors.Is(progressErr, models.ErrStrmGenerationTaskCancelled) && helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("标记 STRM 子任务失败时出错：task_id=%d parent_task_id=%d err=%v", task.ID, task.ParentTaskId, progressErr)
			}
		} else {
			if markErr := task.MarkFailed(helpers.SafeLogError(err)); markErr != nil && !errors.Is(markErr, models.ErrStrmGenerationTaskCancelled) && helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("标记 STRM 任务失败时出错：task_id=%d err=%v", task.ID, markErr)
			}
		}
		return
	}
	if p.isExplicitlyCancelled(task.ID) {
		return
	}
	if result != nil && result.SkipReason != "" {
		if _, err := task.MarkSkipping(result.SkipReason); err != nil {
			if !errors.Is(err, models.ErrStrmGenerationTaskCancelled) && helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("标记 STRM 任务跳过时出错：task_id=%d parent_task_id=%d err=%v", task.ID, task.ParentTaskId, err)
			}
			return
		}
		finish()
		return
	}
	if task.TaskType == models.StrmGenerationTaskTypeDirectoryScan {
		if err := task.MarkDirectoryScanExpanded(task.TotalItems); err != nil {
			if !errors.Is(err, models.ErrStrmGenerationTaskCancelled) && helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("标记目录扫描展开完成失败：task_id=%d err=%v", task.ID, err)
			}
			return
		}
		if task.IsReadyToSubmitRefresh() {
			_ = submitReadyParentRefreshOrFinalize(ctx, p.service, task, p.Notify)
			return
		}
		// 目录扫描展开了新子任务且尚未全部终态，立即唤醒管道处理子任务。
		if task.Status == models.StrmGenerationStatusWaitingChildren && task.TotalItems > 0 {
			p.Notify()
		}
		return
	}
	if task.ParentTaskId > 0 {
		if _, err := markStrmGenerationChildFinalizing(task, result); err != nil {
			if !errors.Is(err, models.ErrStrmGenerationTaskCancelled) && helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("推进 STRM 子任务进入收尾状态失败：task_id=%d parent_task_id=%d err=%v", task.ID, task.ParentTaskId, err)
			}
			return
		}
	} else {
		applyStrmGenerationResultToTask(task, result, true)
	}
	finish()
}

// CancelStrmGenerationTask 通过当前活跃的全局 STRM 生成管道取消任务（含正在运行中的任务上下文）。
func CancelStrmGenerationTask(ctx context.Context, taskID uint) (*models.StrmGenerationTask, []uint, bool, error) {
	strmGenerationWorkerState.mu.RLock()
	pipeline := strmGenerationWorkerState.pipeline
	strmGenerationWorkerState.mu.RUnlock()
	if pipeline != nil {
		return pipeline.CancelTask(ctx, taskID)
	}
	task, cancelledIDs, alreadyCancelled, err := models.CancelStrmGenerationTask(ctx, taskID)
	if err != nil {
		return nil, nil, false, err
	}
	if !alreadyCancelled && task != nil && task.ParentTaskId > 0 {
		triggerParentRefreshAfterChildCancel(ctx, nil, task.ParentTaskId, NotifyStrmGenerationQueue)
	}
	return task, cancelledIDs, alreadyCancelled, nil
}

// generateUnbound 为未绑定同步目录（sync_path_id == 0）的独立目录监控规则直接经共享纯核心写入 STRM，
// 绝不向 sync_files 插入 sync_path_id = 0 的行，并通过 RefreshCollector 触发双轨媒体库刷新。
func (service *StrmGenerationService) generateUnbound(ctx context.Context, task *models.StrmGenerationTask) (*StrmGenerationResult, error) {
	if task.DirectoryUploadRuleId == nil || *task.DirectoryUploadRuleId == 0 {
		return nil, errors.New("未绑定 STRM 任务缺少目录监控规则 ID")
	}
	rule, err := models.GetDirectoryUploadRuleById(*task.DirectoryUploadRuleId)
	if err != nil {
		return nil, fmt.Errorf("读取目录监控规则失败：%w", err)
	}
	if !rule.StrmEnabled {
		return &StrmGenerationResult{SkipReason: "目录监控规则未启用 STRM 生成"}, nil
	}
	if strings.TrimSpace(rule.LocalStrmPath) == "" {
		return nil, errors.New("独立目录监控规则未配置本地 STRM 输出目录")
	}

	sourceType := rule.SourceType
	accountID := task.AccountId
	if accountID == 0 {
		accountID = rule.AccountId
	}
	account, err := loadAccountForSource(ctx, sourceType, accountID)
	if err != nil {
		return nil, err
	}
	if sourceType == "" && account != nil {
		sourceType = account.SourceType
	}
	if sourceType == "" {
		sourceType = models.SourceType115
	}

	defaults := loadStrmDefaultsSnapshot()
	cfg := configFromDirectoryUploadRule(rule, defaults)
	if (sourceType == models.SourceType115 || sourceType == models.SourceTypeBaiduPan) && cfg.StrmBaseUrl == "" {
		return nil, errors.New("独立目录监控规则未配置 STRM 直连地址")
	}
	filterEval, err := NewFilterEvaluator(cfg, sourceType, rule.RemoteRootPath, nil)
	if err != nil {
		return nil, err
	}

	file := &SyncFileCache{
		FileId:     task.FileId,
		ParentId:   task.ParentId,
		FileType:   cloudtypes.TypeFile,
		FileName:   task.FileName,
		Path:       task.Path,
		FileSize:   task.FileSize,
		MTime:      task.Mtime,
		PickCode:   task.PickCode,
		Sha1:       task.Sha1,
		SourceType: sourceType,
	}
	if sourceType == models.SourceTypeOpenList && task.PickCode != "" {
		file.OpenlistSign = task.PickCode
	}
	if sourceType == models.SourceType115 && task.RemotePathsStr != "" {
		if err := json.Unmarshal([]byte(task.RemotePathsStr), &file.Paths); err != nil {
			return nil, fmt.Errorf("读取 STRM 任务原始目录组件失败：%w", err)
		}
	}
	if fileNeedsRemoteDetail(file) {
		syncer := newUnboundSyncerHelper(account, rule.RemoteRootPath, rule.LocalStrmPath, cfg)
		if sourceType == models.SourceType115 && strings.TrimSpace(file.FileId) == "" && file.Path != "" && file.FileName != "" {
			detail, err := service.detailByPath(ctx, syncer, JoinRemotePath(models.SourceType115, file.Path, file.FileName))
			if err != nil {
				return nil, fmt.Errorf("补齐远端文件详情失败：%w", err)
			}
			mergeFileCache(file, detail)
		} else {
			locator, err := remoteDetailLocator(file)
			if err != nil {
				return nil, err
			}
			if locator != "" {
				detail, err := service.detailByFileID(ctx, syncer, locator)
				if err != nil {
					return nil, fmt.Errorf("补齐远端文件详情失败：%w", err)
				}
				mergeFileCache(file, detail)
			}
		}
	}
	if file.FileType == cloudtypes.TypeDir {
		return nil, fmt.Errorf("远端目标 %s 是目录而非文件", file.GetFullRemotePath())
	}
	if file.Path == "" {
		file.Path = rule.RemoteRootPath
	}
	if file.FileName == "" {
		return nil, errors.New("STRM 生成任务缺少文件名")
	}
	if sourceType == models.SourceType115 && cloudtypes.IsV115PlaybackPath(file.GetFullRemotePath()) {
		return nil, fmt.Errorf("115 多端播放临时目录不参与 STRM 生成：%s", file.GetFullRemotePath())
	}
	file.IsVideo = filterEval.IsVideoExt(file.FileName)
	file.IsMeta = filterEval.IsMetaExt(file.FileName)

	remoteForScope := file.GetFullRemotePath()
	if sourceType == models.SourceType115 && valid115FileName(file.FileName) {
		remoteForScope = file.Path
	}
	if !RemotePathWithinForSource(sourceType, remoteForScope, rule.RemoteRootPath) {
		return nil, fmt.Errorf("远端文件 %s 不在独立监控远端根目录 %s 下", file.GetFullRemotePath(), rule.RemoteRootPath)
	}

	resolver := NewStrmPathResolver(sourceType, rule.RemoteRootPath, rule.LocalStrmPath, nil)
	localPath := resolver.ResolveFileLocalPath(file)
	if err := EnsureLocalPathWithinRoot(rule.LocalStrmPath, localPath); err != nil {
		return nil, err
	}

	scope := syncscope.Scope{
		SourceType: string(sourceType),
		AccountID:  account.ID,
		RemotePath: file.GetFullRemotePath(),
		LocalPath:  localPath,
	}
	releaseScope, err := syncscope.Acquire(ctx, scope)
	if err != nil {
		return nil, err
	}
	defer releaseScope()

	excluded := filterEval.IsExcludedName(file.FileName)
	if !excluded {
		if sourceType == models.SourceType115 && len(file.Paths) > 0 {
			excluded = filterEval.IsExcluded115Parts(file.Path, file.Paths)
		} else {
			excluded = filterEval.IsExcludedPath(file.GetPath())
		}
	}
	if reason := filterEval.GenerationSkipReason(file, excluded); reason != "" {
		return &StrmGenerationResult{SkipReason: reason}, nil
	}

	shouldRefresh := task.RefreshEmby
	var refreshTargets []models.EmbyRefreshTarget
	var refreshResolutionErr error
	if shouldRefresh && file.IsVideo {
		refreshTargets, refreshResolutionErr = service.resolveUnboundRefreshTargets(localPath, sourceType, account.ID, file.GetPath(), file.FileName)
	}

	builder := NewStrmContentBuilder(sourceType, cfg.StrmBaseUrl, cfg.StrmUrlNeedPath, account)
	writer := NewStrmWriter()

	var unlockTarget func()
	if file.IsVideo {
		unlockTarget = lockStrmTarget(localPath)
		defer func() {
			if unlockTarget != nil {
				unlockTarget()
			}
		}()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	changed := false
	if file.IsVideo {
		unchanged, _ := builder.CompareExisting(localPath, file)
		if !unchanged {
			if refreshResolutionErr != nil {
				return nil, refreshResolutionErr
			}
			content, err := builder.Build(file)
			if err != nil {
				return nil, fmt.Errorf("生成 STRM 内容失败：%w", err)
			}
			if err := writer.WriteAtomic(localPath, content, file.MTime); err != nil {
				return nil, fmt.Errorf("写入 STRM 文件失败：%w", err)
			}
			changed = true
		}
	}

	if file.IsMeta && !file.IsVideo && task.UploadTaskId > 0 {
		helperSyncer := &SyncStrm{TargetPath: rule.LocalStrmPath, SourcePath: rule.RemoteRootPath}
		if err := copyDirectoryUploadMetadata(helperSyncer, task, file); err != nil {
			return nil, fmt.Errorf("复制目录监控元数据失败：%w", err)
		}
	}

	if unlockTarget != nil {
		unlockTarget()
		unlockTarget = nil
	}

	// Lock #12 硬不变量：sync_path_id == 0 时绝不写入 sync_files！
	result := &StrmGenerationResult{
		SyncFile: nil,
		Changed:  changed,
	}
	return service.finalizeUnboundRefresh(ctx, task, result, refreshTargets)
}

func (service *StrmGenerationService) resolveUnboundRefreshTargets(localPath string, sourceType models.SourceType, accountID uint, remoteDir, fileName string) ([]models.EmbyRefreshTarget, error) {
	collector := NewRefreshCollector(
		WithRefreshTargetResolver(service.resolveRefreshTargets),
		WithRefreshTargetSubmitter(service.requestEmbyRefreshTargets),
	)
	return collector.RecordUnboundLocalPath(localPath, sourceType, accountID, remoteDir, fileName)
}

func (service *StrmGenerationService) finalizeUnboundRefresh(ctx context.Context, task *models.StrmGenerationTask, result *StrmGenerationResult, refreshTargets []models.EmbyRefreshTarget) (*StrmGenerationResult, error) {
	if result == nil || !result.Changed || !task.RefreshEmby {
		return result, nil
	}
	result.RefreshTargets = refreshTargets
	if task.ParentTaskId == 0 {
		remaining, err := service.submitEmbyRefreshTargets(ctx, 0, result.RefreshTargets)
		if err != nil {
			result.RefreshTargets = remaining
			if task.ID > 0 {
				applyStrmGenerationResultToTask(task, result, true)
				if saveErr := task.MarkRefreshFinalizing(context.WithoutCancel(ctx), result.RefreshTargets, helpers.SafeLogError(err)); saveErr != nil {
					return result, errors.Join(err, saveErr)
				}
			}
			return result, fmt.Errorf("提交媒体库刷新任务失败：%w", err)
		}
		result.RefreshSubmitted = true
	}
	return result, nil
}

// deleteGeneratedFile 处理 file_delete 任务：安全删除本地 .strm（含范围校验与锁保护）、清理绑定 sync_files 并按需刷新媒体库。
func (service *StrmGenerationService) deleteGeneratedFile(ctx context.Context, task *models.StrmGenerationTask, configs generationConfigs, blockers []*models.StrmGenerationTask) (*StrmGenerationResult, error) {
	if task == nil {
		return nil, errors.New("STRM 删除任务为空")
	}
	if task.SyncPathId == 0 {
		return service.deleteUnboundGeneratedFile(ctx, task)
	}
	syncPath, release, err := models.AcquireSyncFileScope(ctx, task.SyncPathId, task.FileId, task.PickCode)
	if err != nil {
		return nil, generationScopeError(ctx, task.SyncPathId, err)
	}
	defer release()

	if err := checkGenerationDependencies(ctx, task, nil, blockers); err != nil {
		return nil, err
	}

	var existing *models.SyncFile
	if task.FileId != "" || task.PickCode != "" {
		existing, err = findExistingSyncFileForDelete(ctx, task.SyncPathId, syncPath.SourceType, task)
		if err != nil {
			return nil, err
		}
	}
	if existing == nil && task.Path != "" && task.FileName != "" {
		var byPathRows []models.SyncFile
		dirNorm := NormalizeRemotePathForSource(syncPath.SourceType, task.Path)
		candidates := []string{task.Path, dirNorm, strings.TrimPrefix(dirNorm, "/")}
		if err := db.Db.WithContext(ctx).
			Where("sync_path_id = ? AND file_name = ? AND remote_dir_path IN ?", task.SyncPathId, task.FileName, candidates).
			Order("id ASC").Find(&byPathRows).Error; err != nil {
			return nil, err
		}
		for i := range byPathRows {
			if syncFileConflictsWithDeleteTask(syncPath.SourceType, byPathRows[i], task) {
				continue
			}
			matched := byPathRows[i]
			existing = &matched
			break
		}
	}

	if task.Path != "" {
		if !RemotePathWithinForSource(syncPath.SourceType, task.Path, syncPath.RemotePath) {
			return nil, fmt.Errorf("远端路径 %s 不在同步目录 %s 下", task.Path, syncPath.RemotePath)
		}
		if task.FileName != "" {
			joinedRemote := JoinRemotePath(syncPath.SourceType, task.Path, task.FileName)
			if !RemotePathWithinForSource(syncPath.SourceType, joinedRemote, syncPath.RemotePath) {
				return nil, fmt.Errorf("远端路径 %s 不在同步目录 %s 下", joinedRemote, syncPath.RemotePath)
			}
		}
	}

	resolver := NewStrmPathResolver(syncPath.SourceType, syncPath.RemotePath, syncPath.LocalPath, syncPath.RootPathParts)
	targetLocalPath := ""
	if existing != nil && existing.LocalFilePath != "" {
		targetLocalPath = existing.LocalFilePath
	} else if task.Path != "" && task.FileName != "" {
		targetLocalPath, _ = resolver.ResolveLocalPath(task.Path, task.FileName, true, nil, "")
	} else {
		return &StrmGenerationResult{SkipReason: "未找到待删除的本地 STRM 目标"}, nil
	}

	if !strings.EqualFold(filepath.Ext(targetLocalPath), ".strm") {
		return &StrmGenerationResult{SkipReason: "目标文件不是 STRM 文件"}, nil
	}
	rootForCheck := syncPath.GetFullLocalPath()
	if syncPath.ScopeLocalRoot != "" {
		if err := EnsureLocalPathWithinResolvedRoot(syncPath.ScopeLocalRoot, targetLocalPath); err != nil {
			return nil, err
		}
	} else if err := EnsureLocalPathWithinRoot(rootForCheck, targetLocalPath); err != nil {
		return nil, err
	}

	if existing == nil && targetLocalPath != "" && task.Path != "" && task.FileName != "" {
		rows, err := querySyncFilesByTargetLocalPath(ctx, syncPath.ID, targetLocalPath, false)
		if err != nil {
			return nil, fmt.Errorf("按目标路径查询待删除同步记录失败：%w", err)
		}
		wantDir := NormalizeRemotePathForSource(syncPath.SourceType, task.Path)
		for i := range rows {
			if syncFileConflictsWithDeleteTask(syncPath.SourceType, rows[i], task) {
				continue
			}
			if rows[i].FileName == task.FileName && NormalizeRemotePathForSource(syncPath.SourceType, rows[i].RemoteDirPath) == wantDir {
				matched := rows[i]
				existing = &matched
				break
			}
		}
	}

	var refreshTargets []models.EmbyRefreshTarget
	if task.RefreshEmby {
		refreshFile := existing
		if refreshFile == nil {
			refreshFile = &models.SyncFile{
				SyncPathId:    syncPath.ID,
				AccountId:     syncPath.AccountId,
				SourceType:    syncPath.SourceType,
				FileId:        task.FileId,
				RemoteDirPath: task.Path,
				FileName:      task.FileName,
				LocalFilePath: targetLocalPath,
				IsVideo:       true,
			}
		}
		refreshTargets, err = service.resolveRefreshTargets(refreshFile)
		if err != nil {
			return nil, err
		}
	}

	openlistBaseURL := ""
	var openlistAccount *models.Account
	if syncPath.SourceType == models.SourceTypeOpenList {
		openlistBaseURL = strings.TrimSpace(syncPath.StrmBaseUrl)
		if openlistBaseURL == "" {
			accountID := syncPath.AccountId
			if accountID == 0 {
				accountID = task.AccountId
			}
			if accountID > 0 {
				if acc, accErr := loadAccountForSource(ctx, models.SourceTypeOpenList, accountID); accErr == nil && acc != nil {
					openlistAccount = acc
					openlistBaseURL = strings.TrimSpace(acc.BaseUrl)
				}
			}
		}
	}

	unlockTarget := lockStrmTarget(targetLocalPath)
	defer func() {
		if unlockTarget != nil {
			unlockTarget()
		}
	}()

	remainingRows, err := findRemainingVideoSyncFilesForTarget(ctx, syncPath.ID, targetLocalPath, syncPath.SourceType, existing, task)
	if err != nil {
		return nil, err
	}

	var (
		needRewrite    bool
		rewriteWinner  *SyncFileCache
		rewriteContent string
		keepReason     string
		skipReason     string
	)
	if len(remainingRows) > 0 {
		rawContent, readErr := os.ReadFile(targetLocalPath)
		switch {
		case errors.Is(readErr, os.ErrNotExist):
			needRewrite = true
		case readErr != nil:
			return nil, fmt.Errorf("读取本地 STRM 文件失败：%w", readErr)
		default:
			delFileID, delPickCode, delFileName, delRemoteDir := deletedTargetIdentity(syncPath.SourceType, existing, task)
			if other, reason := strmContentExplicitlyPointsToOtherFile(string(rawContent), syncPath.SourceType, delFileID, delPickCode, delFileName, delRemoteDir, openlistBaseURL); other {
				keepReason = reason
			} else {
				needRewrite = true
			}
		}
		if needRewrite {
			rewriteWinner = selectWinnerSyncFileForStrm(remainingRows, syncPath.SourceType)
			if rewriteWinner != nil {
				cfg, ok := configs[generationConfigKey{syncPath.SourceType, syncPath.AccountId, syncPath.ID}]
				if !ok {
					cfg = configFromSyncPathDefaults(syncPath, loadStrmDefaultsSnapshot())
				}
				accountID := syncPath.AccountId
				if accountID == 0 {
					accountID = task.AccountId
				}
				var account *models.Account
				if rewriteWinner.SourceType != models.SourceTypeLocal {
					if rewriteWinner.SourceType == models.SourceTypeOpenList && openlistAccount != nil && openlistAccount.ID == accountID {
						account = openlistAccount
					} else {
						account, err = loadAccountForSource(ctx, rewriteWinner.SourceType, accountID)
						if err != nil {
							return nil, err
						}
					}
				}
				builder := NewStrmContentBuilder(rewriteWinner.SourceType, cfg.StrmBaseUrl, cfg.StrmUrlNeedPath, account)
				rewriteContent, err = builder.Build(rewriteWinner)
				if err != nil {
					return nil, fmt.Errorf("构建剩余视频版本 STRM 内容失败：%w", err)
				}
				if readErr == nil && strings.TrimSpace(string(rawContent)) == strings.TrimSpace(rewriteContent) {
					needRewrite = false
					keepReason = "现有 STRM 已指向保留的视频版本"
				}
			}
		}
	}

	changed := false
	switch {
	case len(remainingRows) == 0:
		rawContent, readErr := os.ReadFile(targetLocalPath)
		switch {
		case errors.Is(readErr, os.ErrNotExist):
			if existing != nil {
				changed = true
			}
		case readErr != nil:
			return nil, fmt.Errorf("读取本地 STRM 文件失败：%w", readErr)
		default:
			delFileID, delPickCode, delFileName, delRemoteDir := deletedTargetIdentity(syncPath.SourceType, existing, task)
			if other, reason := strmContentExplicitlyPointsToOtherFile(string(rawContent), syncPath.SourceType, delFileID, delPickCode, delFileName, delRemoteDir, openlistBaseURL); other {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Infof("绑定 STRM 指向其他同名文件，跳过删除：path=%s file=%s reason=%s", targetLocalPath, delFileName, reason)
				}
				if existing == nil {
					skipReason = fmt.Sprintf("现有 STRM 指向其他同名版本（%s），已保留", reason)
				}
			} else {
				if err := os.Remove(targetLocalPath); err == nil {
					changed = true
				} else if !errors.Is(err, os.ErrNotExist) {
					return nil, fmt.Errorf("删除本地 STRM 文件失败：%w", err)
				}
				if existing != nil {
					changed = true
				}
			}
		}
	case needRewrite && rewriteWinner != nil:
		if err := NewStrmWriter().WriteAtomic(targetLocalPath, rewriteContent, rewriteWinner.MTime); err != nil {
			return nil, fmt.Errorf("切换重写剩余视频版本 STRM 文件失败：%w", err)
		}
		changed = true
	default:
		if helpers.AppLogger != nil {
			helpers.AppLogger.Infof("同路径存在其他视频版本，保留现有 STRM：path=%s reason=%s", targetLocalPath, keepReason)
		}
		if existing == nil && keepReason != "" {
			skipReason = fmt.Sprintf("现有 STRM 指向其他同名版本（%s），已保留", keepReason)
		}
	}

	// 先完成磁盘删除或切换重写，成功后再清理 sync_files 记录，防止纯 file_id 删除因磁盘瞬时失败重试时丢失目标路径。
	if existing != nil {
		finishMutation := models.BeginSyncPositionPathMutation(syncPath.ID)
		delErr := db.Db.WithContext(ctx).Where("sync_path_id = ? AND id = ?", syncPath.ID, existing.ID).Delete(&models.SyncFile{}).Error
		finishMutation()
		if delErr != nil {
			return nil, fmt.Errorf("清理 SyncFile 记录失败：%w", delErr)
		}
	}

	unlockTarget()
	unlockTarget = nil

	result := &StrmGenerationResult{SyncFile: existing, Changed: changed, SkipReason: skipReason}
	if task.RefreshEmby && changed {
		result.RefreshTargets = refreshTargets
		if task.ParentTaskId == 0 {
			remaining, err := service.submitEmbyRefreshTargets(ctx, syncPath.ID, result.RefreshTargets)
			if err != nil {
				result.RefreshTargets = remaining
				if task.ID > 0 {
					applyStrmGenerationResultToTask(task, result, true)
					if saveErr := task.MarkRefreshFinalizing(context.WithoutCancel(ctx), result.RefreshTargets, helpers.SafeLogError(err)); saveErr != nil {
						return result, errors.Join(err, saveErr)
					}
				}
				return result, fmt.Errorf("提交媒体库刷新任务失败：%w", err)
			}
			result.RefreshSubmitted = true
		}
	}
	return result, nil
}

func (service *StrmGenerationService) deleteUnboundGeneratedFile(ctx context.Context, task *models.StrmGenerationTask) (*StrmGenerationResult, error) {
	if task.DirectoryUploadRuleId == nil || *task.DirectoryUploadRuleId == 0 {
		return nil, errors.New("未绑定 STRM 删除任务缺少目录监控规则 ID")
	}
	rule, err := models.GetDirectoryUploadRuleById(*task.DirectoryUploadRuleId)
	if err != nil {
		return nil, fmt.Errorf("读取目录监控规则失败：%w", err)
	}
	if task.Path == "" || task.FileName == "" || rule.LocalStrmPath == "" {
		return &StrmGenerationResult{SkipReason: "未找到待删除的本地 STRM 目标"}, nil
	}
	sourceType := rule.SourceType
	if sourceType == "" {
		sourceType = models.SourceType115
	}
	accountID := task.AccountId
	if accountID == 0 {
		accountID = rule.AccountId
	}
	joinedRemote := JoinRemotePath(sourceType, task.Path, task.FileName)
	if rule.RemoteRootPath != "" {
		if !RemotePathWithinForSource(sourceType, task.Path, rule.RemoteRootPath) {
			return nil, fmt.Errorf("远端路径 %s 不在独立监控远端根目录 %s 下", task.Path, rule.RemoteRootPath)
		}
		if !RemotePathWithinForSource(sourceType, joinedRemote, rule.RemoteRootPath) {
			return nil, fmt.Errorf("远端路径 %s 不在独立监控远端根目录 %s 下", joinedRemote, rule.RemoteRootPath)
		}
	}

	resolver := NewStrmPathResolver(sourceType, rule.RemoteRootPath, rule.LocalStrmPath, nil)
	targetLocalPath, _ := resolver.ResolveLocalPath(task.Path, task.FileName, true, nil, "")
	if !strings.EqualFold(filepath.Ext(targetLocalPath), ".strm") {
		return &StrmGenerationResult{SkipReason: "目标文件不是 STRM 文件"}, nil
	}
	if err := EnsureLocalPathWithinRoot(rule.LocalStrmPath, targetLocalPath); err != nil {
		return nil, err
	}

	scope := syncscope.Scope{
		SourceType: string(sourceType),
		AccountID:  accountID,
		RemotePath: joinedRemote,
		LocalPath:  targetLocalPath,
	}
	releaseScope, err := syncscope.Acquire(ctx, scope)
	if err != nil {
		return nil, err
	}
	defer releaseScope()

	openlistBaseURL := ""
	if sourceType == models.SourceTypeOpenList {
		openlistBaseURL = strings.TrimSpace(rule.StrmBaseURL)
		if openlistBaseURL == "" && accountID > 0 {
			if acc, accErr := loadAccountForSource(ctx, models.SourceTypeOpenList, accountID); accErr == nil && acc != nil {
				openlistBaseURL = strings.TrimSpace(acc.BaseUrl)
			}
		}
	}

	// 锁外按任务刷新快照预解析媒体库刷新目标，绝不跨文件路径锁执行外部 I/O。
	var refreshTargets []models.EmbyRefreshTarget
	var refreshResolutionErr error
	if task.RefreshEmby {
		refreshTargets, refreshResolutionErr = service.resolveUnboundRefreshTargets(targetLocalPath, sourceType, accountID, task.Path, task.FileName)
	}

	unlock := lockStrmTarget(targetLocalPath)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	changed := false
	skipReason := ""
	rawContent, readErr := os.ReadFile(targetLocalPath)
	switch {
	case errors.Is(readErr, os.ErrNotExist):
	case readErr != nil:
		return nil, fmt.Errorf("读取本地 STRM 文件失败：%w", readErr)
	default:
		delFileID, delPickCode, delFileName, delRemoteDir := deletedTargetIdentity(sourceType, nil, task)
		if other, reason := strmContentExplicitlyPointsToOtherFile(string(rawContent), sourceType, delFileID, delPickCode, delFileName, delRemoteDir, openlistBaseURL); other {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Infof("未绑定 STRM 指向其他同名文件，跳过删除：path=%s file=%s reason=%s", targetLocalPath, delFileName, reason)
			}
			skipReason = fmt.Sprintf("现有 STRM 指向其他同名版本（%s），已保留", reason)
		} else {
			if refreshResolutionErr != nil {
				return nil, refreshResolutionErr
			}
			if err := os.Remove(targetLocalPath); err == nil {
				changed = true
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("删除本地 STRM 文件失败：%w", err)
			}
		}
	}

	// 删除完成后立即释放路径锁，绝不跨媒体库刷新 I/O 持锁。
	unlock()
	unlock = nil

	result := &StrmGenerationResult{Changed: changed, SkipReason: skipReason}
	return service.finalizeUnboundRefresh(ctx, task, result, refreshTargets)
}

func querySyncFilesByTargetLocalPath(ctx context.Context, syncPathID uint, targetLocalPath string, videoOnly bool) ([]models.SyncFile, error) {
	normTarget := filepath.ToSlash(filepath.Clean(targetLocalPath))
	query := db.Db.WithContext(ctx).Model(&models.SyncFile{}).
		Where("sync_path_id = ?", syncPathID)
	if videoOnly {
		query = query.Where("is_video = ?", true)
	}
	if filepath.Separator == '\\' {
		foldedPath := models.SyncFileLocalPathFoldSQL(db.Db)
		query = query.Where(foldedPath+" = ?", strmTargetKey(normTarget))
	} else {
		candidates := []string{targetLocalPath}
		if normTarget != targetLocalPath {
			candidates = append(candidates, normTarget)
		}
		query = query.Where("local_file_path IN ?", candidates)
	}

	var rows []models.SyncFile
	if err := query.Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func isBaiduObjectIDCandidate(fileID, fileName string) bool {
	if fileID == "" || strings.ContainsAny(fileID, "/\\") {
		return false
	}
	if fileName != "" && strings.EqualFold(fileID, fileName) {
		return false
	}
	return true
}

// syncFileConflictsWithDeleteTask 按存储来源判断现有 sync_files 行与待删除任务是否存在明确身份冲突，
// 防止同路径文件被新版本替换后，迟到的旧文件 file_delete Webhook 误删当前存活的记录或 STRM。
func syncFileConflictsWithDeleteTask(sourceType models.SourceType, row models.SyncFile, task *models.StrmGenerationTask) bool {
	if task == nil {
		return false
	}
	effectiveSource := sourceType
	if effectiveSource == "" {
		effectiveSource = row.SourceType
	}
	taskFileID := strings.TrimSpace(task.FileId)
	taskPickCode := strings.TrimSpace(task.PickCode)
	rowFileID := strings.TrimSpace(row.FileId)

	switch effectiveSource {
	case models.SourceType115:
		if rowFileID == "" {
			rowFileID = strings.TrimSpace(row.RemoteObjectId)
		}
		if taskFileID != "" && rowFileID != "" && rowFileID != taskFileID {
			return true
		}
		rowPickCode := strings.TrimSpace(row.V115PickCode)
		if taskPickCode != "" && rowPickCode != "" && rowPickCode != taskPickCode {
			return true
		}
		return false
	case models.SourceTypeBaiduPan:
		rowObjectID := strings.TrimSpace(row.RemoteObjectId)
		if rowObjectID == "" {
			rowObjectID = strings.TrimSpace(row.V115PickCode)
		}
		if taskPickCode != "" && rowObjectID != "" && rowObjectID != taskPickCode {
			return true
		}
		if taskFileID != "" {
			if isBaiduObjectIDCandidate(taskFileID, task.FileName) {
				if rowObjectID != "" && rowObjectID != taskFileID {
					return true
				}
			} else if rowFileID != "" &&
				NormalizeRemotePathForSource(models.SourceTypeBaiduPan, rowFileID) != NormalizeRemotePathForSource(models.SourceTypeBaiduPan, taskFileID) {
				return true
			}
		}
		return false
	case models.SourceTypeOpenList:
		if taskFileID != "" && rowFileID != "" &&
			NormalizeRemotePathForSource(models.SourceTypeOpenList, rowFileID) != NormalizeRemotePathForSource(models.SourceTypeOpenList, taskFileID) {
			return true
		}
		return false
	case models.SourceTypeLocal:
		if taskFileID != "" && rowFileID != "" {
			normRow := NormalizeRemotePathForSource(models.SourceTypeLocal, rowFileID)
			normTask := NormalizeRemotePathForSource(models.SourceTypeLocal, taskFileID)
			if !models.SameSyncFileLocalPath(normRow, normTask) {
				return true
			}
		}
		return false
	default:
		if taskFileID != "" && rowFileID != "" && rowFileID != taskFileID {
			return true
		}
		rowPickCode := strings.TrimSpace(row.V115PickCode)
		if taskPickCode != "" && rowPickCode != "" && rowPickCode != taskPickCode {
			return true
		}
		return false
	}
}

func findExistingSyncFileForDelete(ctx context.Context, syncPathID uint, sourceType models.SourceType, task *models.StrmGenerationTask) (*models.SyncFile, error) {
	if task == nil {
		return nil, nil
	}
	fileID := strings.TrimSpace(task.FileId)
	pickCode := strings.TrimSpace(task.PickCode)
	if fileID == "" && pickCode == "" {
		return nil, nil
	}
	query := db.Db.WithContext(ctx).Where("sync_path_id = ?", syncPathID)
	fileIDCandidates := make([]string, 0, 2)
	if fileID != "" {
		fileIDCandidates = append(fileIDCandidates, fileID)
		if sourceType == models.SourceTypeBaiduPan || sourceType == models.SourceTypeOpenList || sourceType == models.SourceTypeLocal {
			if norm := NormalizeRemotePathForSource(sourceType, fileID); norm != "" && norm != fileID {
				fileIDCandidates = append(fileIDCandidates, norm)
			}
		}
	}
	switch {
	case len(fileIDCandidates) > 0 && pickCode != "":
		if sourceType == models.SourceTypeBaiduPan && isBaiduObjectIDCandidate(fileID, task.FileName) {
			query = query.Where("(file_id IN ? OR v115_pick_code = ? OR remote_object_id IN ?)", fileIDCandidates, pickCode, []string{pickCode, fileID})
		} else {
			query = query.Where("(file_id IN ? OR v115_pick_code = ? OR remote_object_id = ?)", fileIDCandidates, pickCode, pickCode)
		}
	case len(fileIDCandidates) > 0:
		if sourceType == models.SourceTypeBaiduPan && isBaiduObjectIDCandidate(fileID, task.FileName) {
			query = query.Where("(file_id IN ? OR remote_object_id = ?)", fileIDCandidates, fileID)
		} else {
			query = query.Where("file_id IN ?", fileIDCandidates)
		}
	default:
		query = query.Where("(v115_pick_code = ? OR remote_object_id = ?)", pickCode, pickCode)
	}
	var rows []models.SyncFile
	if err := query.Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	for i := range rows {
		if syncFileConflictsWithDeleteTask(sourceType, rows[i], task) {
			continue
		}
		matched := rows[i]
		return &matched, nil
	}
	return nil, nil
}

func findRemainingVideoSyncFilesForTarget(ctx context.Context, syncPathID uint, targetLocalPath string, sourceType models.SourceType, existing *models.SyncFile, task *models.StrmGenerationTask) ([]models.SyncFile, error) {
	rows, err := querySyncFilesByTargetLocalPath(ctx, syncPathID, targetLocalPath, true)
	if err != nil {
		return nil, fmt.Errorf("查询同路径剩余视频记录失败：%w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}

	remaining := make([]models.SyncFile, 0, len(rows))
	for _, row := range rows {
		if existing != nil && row.ID == existing.ID {
			continue
		}
		if existing == nil && task != nil {
			if syncFileConflictsWithDeleteTask(sourceType, row, task) {
				remaining = append(remaining, row)
				continue
			}
			if task.FileId != "" && row.FileId == task.FileId {
				continue
			}
			if task.PickCode != "" && (row.V115PickCode == task.PickCode || row.RemoteObjectId == task.PickCode || row.OpenlistSign == task.PickCode) {
				continue
			}
			if task.FileName != "" && row.FileName == task.FileName &&
				(task.Path == "" || NormalizeRemotePathForSource(sourceType, row.RemoteDirPath) == NormalizeRemotePathForSource(sourceType, task.Path)) {
				continue
			}
		}
		remaining = append(remaining, row)
	}
	return remaining, nil
}

func selectWinnerSyncFileForStrm(rows []models.SyncFile, fallbackSource models.SourceType) *SyncFileCache {
	var winner *SyncFileCache
	for i := range rows {
		candidate := syncFileToCache(&rows[i], fallbackSource)
		if candidate == nil {
			continue
		}
		if winner == nil || isNewerStrmCandidate(candidate, winner) {
			winner = candidate
		}
	}
	return winner
}

func syncFileToCache(row *models.SyncFile, fallbackSource models.SourceType) *SyncFileCache {
	if row == nil {
		return nil
	}
	sourceType := row.SourceType
	if sourceType == "" {
		sourceType = fallbackSource
	}
	pickCode := row.V115PickCode
	sha1 := row.ContentSHA1
	switch sourceType {
	case models.SourceTypeBaiduPan:
		if row.RemoteObjectId != "" {
			pickCode = row.RemoteObjectId
		}
		if sha1 == "" {
			sha1 = row.ContentMD5
		}
	case models.SourceTypeOpenList:
		if row.OpenlistSign != "" {
			pickCode = row.OpenlistSign
		}
	}
	parentID := row.ParentId
	if parentID == "" && (sourceType == models.SourceTypeOpenList || sourceType == models.SourceTypeLocal) {
		parentID = row.RemoteDirPath
	}
	return &SyncFileCache{
		FileId:           row.FileId,
		ParentId:         parentID,
		FileType:         cloudtypes.TypeFile,
		FileName:         row.FileName,
		Path:             row.RemoteDirPath,
		FileSize:         row.FileSize,
		MTime:            row.ModifiedAt,
		PickCode:         pickCode,
		Sha1:             sha1,
		OpenlistSign:     row.OpenlistSign,
		OpenlistObjectId: row.RemoteObjectId,
		OpenlistSHA1:     row.ContentSHA1,
		OpenlistMD5:      row.ContentMD5,
		LocalFilePath:    row.LocalFilePath,
		SourceType:       sourceType,
		IsVideo:          row.IsVideo,
		IsMeta:           row.IsMeta,
	}
}

func deletedTargetIdentity(sourceType models.SourceType, existing *models.SyncFile, task *models.StrmGenerationTask) (fileID, pickCode, fileName, remoteDir string) {
	if task != nil {
		fileID = task.FileId
		pickCode = task.PickCode
		fileName = task.FileName
		remoteDir = task.Path
	}
	if existing == nil {
		if sourceType == models.SourceTypeBaiduPan && strings.TrimSpace(pickCode) == "" && isBaiduObjectIDCandidate(strings.TrimSpace(fileID), fileName) {
			pickCode = strings.TrimSpace(fileID)
		}
		return fileID, pickCode, fileName, remoteDir
	}
	if existing.FileId != "" {
		fileID = existing.FileId
	}
	switch sourceType {
	case models.SourceTypeBaiduPan:
		if existing.RemoteObjectId != "" {
			pickCode = existing.RemoteObjectId
		} else if existing.V115PickCode != "" {
			pickCode = existing.V115PickCode
		}
	case models.SourceTypeOpenList:
		if existing.OpenlistSign != "" {
			pickCode = existing.OpenlistSign
		}
	default:
		if existing.V115PickCode != "" {
			pickCode = existing.V115PickCode
		}
	}
	if existing.FileName != "" {
		fileName = existing.FileName
	}
	if existing.RemoteDirPath != "" {
		remoteDir = existing.RemoteDirPath
	}
	return fileID, pickCode, fileName, remoteDir
}

func strmContentExplicitlyPointsToOtherFile(rawContent string, sourceType models.SourceType, fileID, pickCode, fileName, remoteDir, openlistBaseURL string) (bool, string) {
	trimmed := strings.TrimSpace(rawContent)
	if trimmed == "" {
		return false, ""
	}
	switch sourceType {
	case models.SourceType115, models.SourceTypeBaiduPan:
		strmData, err := ParseStrmContent(trimmed)
		if err != nil {
			return false, ""
		}
		if pickCode != "" && strmData.PickCode != "" && strmData.PickCode != pickCode {
			return true, "pickcode 不匹配"
		}
		if fileName != "" {
			if strmData.Path != "" {
				strmBase := pathpkg.Base(strings.ReplaceAll(strmData.Path, "\\", "/"))
				if strmBase != "" && strmBase != "." && strmBase != "/" && !strings.EqualFold(strmBase, fileName) {
					return true, "文件名不匹配"
				}
			}
			strmExt := filepath.Ext(strmData.UrlPath)
			deletedExt := filepath.Ext(fileName)
			if strmExt != "" && deletedExt != "" && !strings.EqualFold(strmExt, deletedExt) {
				return true, "扩展名不匹配"
			}
		}
		return false, ""
	case models.SourceTypeOpenList:
		strmData, err := ParseStrmContent(trimmed)
		if err != nil {
			return false, ""
		}
		if fileName != "" {
			strmBase := pathpkg.Base(strmData.UrlPath)
			if strmBase != "" && strmBase != "." && strmBase != "/" && !strings.EqualFold(strmBase, fileName) {
				return true, "文件名不匹配"
			}
			strmExt := filepath.Ext(strmData.UrlPath)
			deletedExt := filepath.Ext(fileName)
			if strmExt != "" && deletedExt != "" && !strings.EqualFold(strmExt, deletedExt) {
				return true, "扩展名不匹配"
			}
		}
		if fileID != "" {
			if !openListStrmURLMatchesRemotePath(strmData.UrlPath, openlistBaseURL, fileID) {
				return true, "远端路径不匹配"
			}
		}
		return false, ""
	case models.SourceTypeLocal:
		normRaw := filepath.ToSlash(filepath.Clean(trimmed))
		expectedPath := fileID
		if expectedPath == "" && remoteDir != "" && fileName != "" {
			expectedPath = JoinRemotePath(models.SourceTypeLocal, remoteDir, fileName)
		}
		if expectedPath != "" {
			normExpected := filepath.ToSlash(filepath.Clean(expectedPath))
			if !models.SameSyncFileLocalPath(normRaw, normExpected) {
				return true, "本地源路径不匹配"
			}
			return false, ""
		}
		if fileName != "" {
			rawBase := pathpkg.Base(normRaw)
			if rawBase != "" && rawBase != "." && rawBase != "/" && !strings.EqualFold(rawBase, fileName) {
				return true, "文件名不匹配"
			}
		}
		return false, ""
	default:
		return false, ""
	}
}

func openListStrmURLMatchesRemotePath(urlPath, baseURL, fileID string) bool {
	expected := NormalizeRemotePathForSource(models.SourceTypeOpenList, fileID)
	if expected == "" || expected == "/" {
		return true
	}
	normURLPath := NormalizeRemotePathForSource(models.SourceTypeOpenList, urlPath)
	if normURLPath == "" {
		return true
	}
	if basePrefix := openListDownloadPathPrefix(baseURL); basePrefix != "" && strings.HasPrefix(normURLPath, basePrefix) {
		rel := NormalizeRemotePathForSource(models.SourceTypeOpenList, strings.TrimPrefix(normURLPath, strings.TrimSuffix(basePrefix, "/")))
		return rel == expected
	}
	// 未提供基准地址或反代子路径已变更时，按完整 `/d/<remote_path>` 段边界匹配，避免误剥目录中的同名 `d` 段。
	return strings.HasSuffix(normURLPath, "/d"+expected)
}

func openListDownloadPathPrefix(baseURL string) string {
	trimmed := strings.TrimSpace(baseURL)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	basePath := NormalizeRemotePath(parsed.Path)
	if basePath == "/" {
		basePath = ""
	}
	return basePath + "/d/"
}

func loadAccountForSource(ctx context.Context, sourceType models.SourceType, accountID uint) (*models.Account, error) {
	if accountID == 0 {
		if sourceType != models.SourceTypeLocal {
			return nil, errors.New("STRM 任务缺少网盘账号")
		}
		return &models.Account{SourceType: models.SourceTypeLocal}, nil
	}
	account := &models.Account{}
	if err := db.Db.WithContext(ctx).First(account, accountID).Error; err != nil {
		return nil, fmt.Errorf("获取网盘账号失败：%w", err)
	}
	if sourceType != "" && account.SourceType != sourceType {
		return nil, errors.New("网盘账号来源与规则来源不一致")
	}
	return account, nil
}

func newUnboundSyncerHelper(account *models.Account, remoteRoot, localRoot string, cfg SyncStrmConfig) *SyncStrm {
	if account == nil {
		account = &models.Account{SourceType: models.SourceTypeLocal}
	}
	var driver StorageDriver
	switch account.SourceType {
	case models.SourceType115:
		driver = NewOpen115Driver(clients.Get115Client(account))
	case models.SourceTypeBaiduPan:
		driver = NewBaiduPanDriver(clients.GetBaiDuPanClient(account))
	case models.SourceTypeOpenList:
		driver = NewOpenListDriver(clients.GetOpenListClient(account))
	case models.SourceTypeLocal:
		driver = NewLocalDriver()
	}
	s := &SyncStrm{
		SyncDriver:  driver,
		Account:     account,
		SourcePath:  remoteRoot,
		TargetPath:  localRoot,
		Config:      cfg,
		TmpSyncPath: true,
		Sync:        &models.Sync{}, Logger: effectiveSyncLogger(),
	}
	if driver != nil {
		driver.SetSyncStrm(s)
	}
	return s
}

// DirectStrmGenerationRequest 是面向 Wave 2 刮削（替代 Engine D）与独立直写调用方的统一单文件 STRM 生成输入。
// 当 SyncPathID == 0 时按未绑定模式执行：直接通过共享纯核心写 .strm 并收集 RefreshCollector，绝不写 sync_files。
type DirectStrmGenerationRequest struct {
	SyncPathID            uint
	DirectoryUploadRuleID *uint
	SourceType            models.SourceType
	AccountID             uint
	Account               *models.Account
	RemoteRootPath        string
	LocalRootPath         string
	Root115Parts          []cloudtypes.PathSegment
	File                  *SyncFileCache
	Config                *SyncStrmConfig
	RefreshMediaServers   bool
	Collector             *RefreshCollector
}

// DirectStrmGenerationResult 描述同步单文件 STRM 生成结果。
type DirectStrmGenerationResult struct {
	LocalStrmPath  string
	StrmContent    string
	Changed        bool
	Skipped        bool
	SkipReason     string
	SyncFile       *models.SyncFile
	RefreshTargets []models.EmbyRefreshTarget
}

// GenerateStrmDirect 是包级便捷入口，供刮削与独立目录监控直接调用共享纯核心生成单文件 STRM。
func GenerateStrmDirect(ctx context.Context, req DirectStrmGenerationRequest) (*DirectStrmGenerationResult, error) {
	return NewStrmGenerationService().GenerateDirect(ctx, req)
}

// GenerateDirect 通过唯一共享 STRM 纯核心完成同步单文件生成（兼容绑定与未绑定模式，替代刮削旧 Engine D）。
func (service *StrmGenerationService) GenerateDirect(ctx context.Context, req DirectStrmGenerationRequest) (*DirectStrmGenerationResult, error) {
	if service == nil {
		service = NewStrmGenerationService()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if req.File == nil {
		return nil, errors.New("待生成 STRM 的文件信息为空")
	}

	var syncPath *models.SyncPath
	if req.SyncPathID > 0 {
		sp, err := models.GetSyncPathByID(ctx, req.SyncPathID)
		if err != nil {
			return nil, fmt.Errorf("读取同步目录失败：%w", err)
		}
		sp.ParseVideoAndMetaExt()
		syncPath = sp
		if req.SourceType == "" {
			req.SourceType = sp.SourceType
		}
		if req.AccountID == 0 {
			req.AccountID = sp.AccountId
		}
		if req.RemoteRootPath == "" {
			req.RemoteRootPath = sp.RemotePath
		}
		if req.LocalRootPath == "" {
			req.LocalRootPath = sp.LocalPath
		}
		if len(req.Root115Parts) == 0 {
			req.Root115Parts = sp.RootPathParts
		}
	}

	account := req.Account
	if account == nil {
		var err error
		account, err = loadAccountForSource(ctx, req.SourceType, req.AccountID)
		if err != nil {
			return nil, err
		}
	}
	sourceType := req.SourceType
	if sourceType == "" && account != nil {
		sourceType = account.SourceType
	}
	if sourceType == "" {
		sourceType = req.File.SourceType
	}
	if sourceType == "" {
		return nil, errors.New("无法确定 STRM 存储来源")
	}

	var cfg SyncStrmConfig
	switch {
	case req.Config != nil:
		cfg = cloneGenerationConfig(*req.Config)
	case syncPath != nil:
		cfg = configFromSyncPathDefaults(syncPath, loadStrmDefaultsSnapshot())
		if req.DirectoryUploadRuleID != nil && *req.DirectoryUploadRuleID > 0 {
			rule, err := loadBoundDirectoryUploadRule(ctx, *req.DirectoryUploadRuleID)
			if err != nil {
				return nil, fmt.Errorf("读取目录监控规则失败：%w", err)
			}
			cfg = applyDirectoryUploadRuleOverrides(cfg, rule)
		}
	case req.DirectoryUploadRuleID != nil && *req.DirectoryUploadRuleID > 0:
		rule, err := models.GetDirectoryUploadRuleById(*req.DirectoryUploadRuleID)
		if err != nil {
			return nil, fmt.Errorf("读取目录监控规则失败：%w", err)
		}
		cfg = configFromDirectoryUploadRule(rule, loadStrmDefaultsSnapshot())
		if req.RemoteRootPath == "" {
			req.RemoteRootPath = rule.RemoteRootPath
		}
		if req.LocalRootPath == "" {
			req.LocalRootPath = rule.LocalStrmPath
		}
	default:
		cfg = configFromGlobalDefaults(loadStrmDefaultsSnapshot())
	}

	if req.LocalRootPath == "" {
		return nil, errors.New("缺少本地 STRM 输出根目录")
	}
	if (sourceType == models.SourceType115 || sourceType == models.SourceTypeBaiduPan) && cfg.StrmBaseUrl == "" {
		return nil, errors.New("缺少 STRM 直连地址配置")
	}

	filterEval, err := NewFilterEvaluator(cfg, sourceType, req.RemoteRootPath, req.Root115Parts)
	if err != nil {
		return nil, err
	}

	file := *req.File
	file.SourceType = sourceType
	if file.FileType == "" {
		file.FileType = cloudtypes.TypeFile
	} else if file.FileType == cloudtypes.TypeDir {
		return nil, errors.New("单文件 STRM 生成不支持目录条目")
	}
	file.LocalFilePath = "" // 始终由唯一 StrmPathResolver 统一计算本地路径，杜绝旧 Engine D 手拼错位
	if !file.IsVideo && !file.IsMeta {
		file.IsVideo = filterEval.IsVideoExt(file.FileName)
		file.IsMeta = filterEval.IsMetaExt(file.FileName)
	}
	if file.FileName == "" {
		return nil, errors.New("STRM 文件缺少文件名")
	}
	if sourceType == models.SourceTypeLocal && file.ParentId == "" {
		file.ParentId = file.Path
	}
	if sourceType == models.SourceTypeOpenList && file.ParentId == "" {
		file.ParentId = file.Path
	}

	if req.RemoteRootPath != "" {
		if file.GetPath() != "" && !RemotePathWithinForSource(sourceType, file.GetPath(), req.RemoteRootPath) {
			return nil, fmt.Errorf("远端路径 %s 不在 STRM 远端根目录 %s 下", file.GetPath(), req.RemoteRootPath)
		}
		remotePath := file.GetFullRemotePath()
		if !RemotePathWithinForSource(sourceType, remotePath, req.RemoteRootPath) {
			return nil, fmt.Errorf("远端文件 %s 不在 STRM 远端根目录 %s 下", remotePath, req.RemoteRootPath)
		}
	}

	resolver := NewStrmPathResolver(sourceType, req.RemoteRootPath, req.LocalRootPath, req.Root115Parts)
	localPath := resolver.ResolveFileLocalPath(&file)
	if localPath == "" {
		return nil, errors.New("无法计算 STRM 本地输出路径")
	}
	if err := EnsureLocalPathWithinRoot(resolver.LocalBaseDir(), localPath); err != nil {
		return nil, err
	}

	excluded := filterEval.IsExcludedName(file.FileName)
	if !excluded {
		if sourceType == models.SourceType115 && len(file.Paths) > 0 {
			excluded = filterEval.IsExcluded115Parts(file.Path, file.Paths)
		} else {
			excluded = filterEval.IsExcludedPath(file.GetPath())
		}
	}
	if reason := filterEval.GenerationSkipReason(&file, excluded); reason != "" {
		return &DirectStrmGenerationResult{
			LocalStrmPath: localPath,
			Skipped:       true,
			SkipReason:    reason,
		}, nil
	}

	builder := NewStrmContentBuilder(sourceType, cfg.StrmBaseUrl, cfg.StrmUrlNeedPath, account)
	content, err := builder.Build(&file)
	if err != nil {
		return nil, err
	}

	unlock := lockStrmTarget(localPath)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()

	unchanged, _ := builder.CompareExisting(localPath, &file)
	changed := !unchanged
	if changed {
		if err := NewStrmWriter().WriteAtomic(localPath, content, file.MTime); err != nil {
			return nil, fmt.Errorf("写入 STRM 文件失败：%w", err)
		}
	}

	var savedSyncFile *models.SyncFile
	var existing *models.SyncFile
	var oldLocalPath string
	if req.SyncPathID > 0 {
		// 仅绑定同步目录（sync_path_id > 0）更新 sync_files 账本；未绑定模式绝不写 sync_files。
		syncHelper := &SyncStrm{
			Account:    account,
			SyncPathId: req.SyncPathID,
			SourcePath: req.RemoteRootPath,
			TargetPath: req.LocalRootPath,
		}
		sf := file.GetSyncFile(syncHelper, account.BaseUrl)
		existing, err = findExistingGeneratedSyncFile(ctx, req.SyncPathID, file.GetFileId(), file.PickCode)
		if err != nil {
			return nil, fmt.Errorf("查询已有 SyncFile 失败：%w", err)
		}
		if existing != nil {
			sf.BaseModel = existing.BaseModel
			oldLocalPath = existing.LocalFilePath
		}
		if err := models.SaveSyncFilePosition(db.Db.WithContext(ctx), sf); err != nil {
			return nil, fmt.Errorf("保存 SyncFile 失败：%w", err)
		}
		savedSyncFile = sf
	}

	// 先释放新路径目标锁，再执行目录缓存失效与旧路径清理，避免持锁拉长与双向移动 AB-BA 死锁。
	unlock()
	unlock = nil

	if savedSyncFile != nil {
		if err := invalidateStale115DirCache(ctx, savedSyncFile); err != nil && helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("清理失效 115 目录缓存失败：%v", err)
		}
	}

	if req.SyncPathID > 0 && oldLocalPath != "" && oldLocalPath != localPath {
		scopeLocalRoot := ""
		if syncPath != nil {
			scopeLocalRoot = syncPath.ScopeLocalRoot
		}
		if err := cleanupOldGeneratedStrm(ctx, oldStrmCleanupOptions{
			LocalBaseDir:    resolver.LocalBaseDir(),
			ScopeLocalRoot:  scopeLocalRoot,
			OldLocalPath:    oldLocalPath,
			NewLocalPath:    localPath,
			SyncPathID:      req.SyncPathID,
			SourceType:      sourceType,
			Existing:        existing,
			Account:         account,
			StrmBaseURL:     cfg.StrmBaseUrl,
			StrmUrlNeedPath: cfg.StrmUrlNeedPath,
		}); err != nil && helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("清理旧 STRM 文件失败：%v", err)
		}
	}

	res := &DirectStrmGenerationResult{
		LocalStrmPath: localPath,
		StrmContent:   content,
		Changed:       changed,
		SyncFile:      savedSyncFile,
	}

	if changed && req.RefreshMediaServers {
		collector := req.Collector
		ownCollector := collector == nil
		if ownCollector {
			collector = NewRefreshCollector(
				WithRefreshTargetResolver(service.resolveRefreshTargets),
				WithRefreshTargetSubmitter(service.requestEmbyRefreshTargets),
			)
		}
		var targets []models.EmbyRefreshTarget
		if savedSyncFile != nil {
			targets, err = collector.RecordSyncFile(savedSyncFile)
		} else {
			targets, err = collector.RecordUnboundLocalPath(localPath, sourceType, account.ID, file.GetPath(), file.FileName)
		}
		if err != nil {
			return res, err
		}
		res.RefreshTargets = targets
		if ownCollector {
			if err := collector.Flush(ctx); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

// DirectoryUploadStrmEnqueueRequest 是 Wave 2 目录监控（支持绑定与独立未绑定模式）入队 STRM 任务的请求结构。
type DirectoryUploadStrmEnqueueRequest struct {
	UploadTaskID          uint
	SyncPathID            uint  // 0 表示独立未绑定模式
	DirectoryUploadRuleID *uint // 独立目录监控规则 ID
	AccountID             uint
	Source                models.StrmGenerationSource
	RefreshMediaServers   bool
	FileID                string
	ParentID              string
	PickCode              string
	Path                  string
	RemotePaths           []cloudtypes.PathSegment
	FileName              string
	FileSize              int64
	Sha1                  string
	Mtime                 int64
}

// EnqueueDirectoryUploadStrmTask 将目录监控上传完成的文件入队到事件驱动的 STRM 生成管道并立即唤醒处理。
func EnqueueDirectoryUploadStrmTask(ctx context.Context, req DirectoryUploadStrmEnqueueRequest) (*models.StrmGenerationTask, error) {
	if req.SyncPathID == 0 && (req.DirectoryUploadRuleID == nil || *req.DirectoryUploadRuleID == 0) {
		return nil, errors.New("目录监控 STRM 任务必须指定 sync_path_id 或 directory_upload_rule_id")
	}
	source := req.Source
	if source == "" {
		source = models.StrmGenerationSourceUploadCompleted
	}
	remotePathsStr := ""
	if len(req.RemotePaths) > 0 {
		if encoded, err := json.Marshal(req.RemotePaths); err == nil {
			remotePathsStr = string(encoded)
		}
	}
	ruleIDStr := "0"
	if req.DirectoryUploadRuleID != nil {
		ruleIDStr = fmt.Sprint(*req.DirectoryUploadRuleID)
	}
	task := &models.StrmGenerationTask{
		Source:                source,
		TaskType:              models.StrmGenerationTaskTypeFile,
		UploadTaskId:          req.UploadTaskID,
		SyncPathId:            req.SyncPathID,
		DirectoryUploadRuleId: req.DirectoryUploadRuleID,
		AccountId:             req.AccountID,
		RefreshEmby:           req.RefreshMediaServers,
		FileId:                req.FileID,
		ParentId:              req.ParentID,
		PickCode:              req.PickCode,
		Path:                  req.Path,
		RemotePathsStr:        remotePathsStr,
		FileName:              req.FileName,
		FileSize:              req.FileSize,
		Sha1:                  req.Sha1,
		Mtime:                 req.Mtime,
		Status:                models.StrmGenerationStatusPending,
		RequestHash: models.BuildStrmRequestHash(
			"dirupload:file",
			fmt.Sprint(req.SyncPathID),
			ruleIDStr,
			fmt.Sprint(req.AccountID),
			req.FileID,
			req.PickCode,
			req.Path,
			req.FileName,
		),
	}
	created, reused, err := models.EnqueueStrmGenerationTaskWithStatus(db.Db.WithContext(ctx), task)
	if err != nil {
		return nil, err
	}
	if !reused {
		NotifyStrmGenerationQueue()
	}
	return created, nil
}

// ManualFileStrmEnqueueRequest 是手动单文件同步入队 STRM 生成管道的请求结构。
type ManualFileStrmEnqueueRequest struct {
	AccountID      uint
	SourceType     models.SourceType
	LocalTargetDir string
	FileID         string
	ParentID       string
	PickCode       string
	Path           string
	RemotePaths    []cloudtypes.PathSegment
	FileName       string
	FileSize       int64
	Sha1           string
	Mtime          int64
}

// EnqueueManualFileStrmTask 将手动单文件同步请求入队到事件驱动的 STRM 生成管道并立即唤醒。
func EnqueueManualFileStrmTask(ctx context.Context, req ManualFileStrmEnqueueRequest) (*models.StrmGenerationTask, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	localTargetDir := strings.TrimSpace(req.LocalTargetDir)
	if localTargetDir == "" {
		return nil, false, errors.New("手动单文件 STRM 任务缺少本地目标目录")
	}
	if req.AccountID == 0 && req.SourceType != models.SourceTypeLocal {
		return nil, false, errors.New("手动单文件 STRM 任务缺少网盘账号")
	}
	dirPath := req.Path
	fileName := req.FileName
	if fileName == "" && dirPath != "" {
		dirPath, fileName = SplitRemotePath(req.SourceType, dirPath)
	}
	fileID := strings.TrimSpace(req.FileID)
	if fileID == "" && dirPath == "" && fileName == "" {
		return nil, false, errors.New("手动单文件 STRM 任务缺少远端文件定位信息")
	}
	remotePathsStr := ""
	if len(req.RemotePaths) > 0 {
		if encoded, err := json.Marshal(req.RemotePaths); err == nil {
			remotePathsStr = string(encoded)
		}
	}
	task := &models.StrmGenerationTask{
		Source:         models.StrmGenerationSourceManual,
		TaskType:       models.StrmGenerationTaskTypeFile,
		SyncPathId:     0,
		AccountId:      req.AccountID,
		LocalTargetDir: localTargetDir,
		DownloadMeta:   false,
		RefreshEmby:    false,
		FileId:         fileID,
		ParentId:       req.ParentID,
		PickCode:       req.PickCode,
		Path:           dirPath,
		RemotePathsStr: remotePathsStr,
		FileName:       fileName,
		FileSize:       req.FileSize,
		Sha1:           req.Sha1,
		Mtime:          req.Mtime,
		Status:         models.StrmGenerationStatusPending,
		RequestHash: models.BuildStrmRequestHash(
			"manual:file",
			fmt.Sprint(req.AccountID),
			fileID,
			dirPath,
			fileName,
			filepath.Clean(localTargetDir),
		),
	}
	created, reused, err := models.EnqueueStrmGenerationTaskWithStatus(db.Db.WithContext(ctx), task)
	if err != nil {
		return nil, false, err
	}
	if !reused {
		NotifyStrmGenerationQueue()
	}
	return created, reused, nil
}

// generateManualFile 处理手动单文件同步任务（source=manual, sync_path_id=0），
// 复用 GenerateDirect 与唯一共享 STRM 纯核心，不写 sync_files 也不触发媒体库刷新。
func (service *StrmGenerationService) generateManualFile(ctx context.Context, task *models.StrmGenerationTask) (*StrmGenerationResult, error) {
	localTargetDir := strings.TrimSpace(task.LocalTargetDir)
	if localTargetDir == "" {
		return nil, errors.New("手动单文件 STRM 任务缺少本地目标目录")
	}
	account, err := loadAccountForSource(ctx, "", task.AccountId)
	if err != nil {
		return nil, err
	}
	sourceType := account.SourceType
	if sourceType == "" {
		return nil, errors.New("无法确定手动单文件 STRM 存储来源")
	}

	cfg := configFromGlobalDefaults(loadStrmDefaultsSnapshot())
	if sourceType == models.SourceTypeOpenList {
		// OpenList 不使用全局 STRM 直连地址，留空后交由 StrmContentBuilder 回退至账号 BaseUrl。
		cfg.StrmBaseUrl = ""
	}
	if (sourceType == models.SourceType115 || sourceType == models.SourceTypeBaiduPan) && cfg.StrmBaseUrl == "" {
		return nil, errors.New("缺少 STRM 直连地址配置")
	}

	file := &SyncFileCache{
		FileId:     task.FileId,
		ParentId:   task.ParentId,
		FileType:   cloudtypes.TypeFile,
		FileName:   task.FileName,
		Path:       task.Path,
		FileSize:   task.FileSize,
		MTime:      task.Mtime,
		PickCode:   task.PickCode,
		Sha1:       task.Sha1,
		SourceType: sourceType,
	}
	if sourceType == models.SourceTypeOpenList && task.PickCode != "" {
		file.OpenlistSign = task.PickCode
	}
	if sourceType == models.SourceType115 && task.RemotePathsStr != "" {
		if err := json.Unmarshal([]byte(task.RemotePathsStr), &file.Paths); err != nil {
			return nil, fmt.Errorf("读取 STRM 任务原始目录组件失败：%w", err)
		}
	}

	expectedParent := task.Path
	expectedFullPath := ""
	if task.Path != "" && task.FileName != "" {
		expectedFullPath = JoinRemotePath(sourceType, task.Path, task.FileName)
	}
	if fileNeedsRemoteDetail(file) {
		syncer := newUnboundSyncerHelper(account, "", localTargetDir, cfg)
		var detail *SyncFileCache
		if sourceType == models.SourceType115 && strings.TrimSpace(file.FileId) == "" && file.Path != "" && file.FileName != "" {
			detail, err = service.detailByPath(ctx, syncer, JoinRemotePath(models.SourceType115, file.Path, file.FileName))
			if err != nil {
				return nil, fmt.Errorf("补齐远端文件详情失败：%w", err)
			}
		} else {
			locator, locErr := remoteDetailLocator(file)
			if locErr != nil {
				return nil, locErr
			}
			if locator != "" {
				detail, err = service.detailByFileID(ctx, syncer, locator)
				if err != nil {
					return nil, fmt.Errorf("补齐远端文件详情失败：%w", err)
				}
			}
		}
		if detail != nil {
			if detail.FileType == cloudtypes.TypeDir {
				return nil, fmt.Errorf("远端目标 %s 是目录而非文件", detail.GetFullRemotePath())
			}
			if expectedParent != "" && detail.GetPath() != "" && !sameSourceDirectory(expectedParent, detail.GetPath()) {
				normExpected := strings.ReplaceAll(strings.TrimPrefix(expectedFullPath, "/"), "\\", "/")
				normActual := strings.ReplaceAll(strings.TrimPrefix(detail.GetFullRemotePath(), "/"), "\\", "/")
				sameFull := expectedFullPath != "" && normExpected == normActual
				if !sameFull {
					return nil, fmt.Errorf("文件所在目录已变更，请重新生成 STRM：%s", detail.GetFullRemotePath())
				}
			}
			mergeFileCache(file, detail)
		}
	}
	if file.FileType == cloudtypes.TypeDir {
		return nil, fmt.Errorf("远端目标 %s 是目录而非文件", file.GetFullRemotePath())
	}
	if file.FileName == "" {
		return nil, errors.New("STRM 生成任务缺少文件名")
	}

	remoteRootPath := ""
	if sourceType == models.SourceTypeLocal {
		remoteRootPath = file.GetPath()
	}
	filterEval, err := NewFilterEvaluator(cfg, sourceType, remoteRootPath, nil)
	if err != nil {
		return nil, err
	}
	file.IsVideo = filterEval.IsVideoExt(file.FileName)
	file.IsMeta = filterEval.IsMetaExt(file.FileName)
	if !file.IsVideo {
		return &StrmGenerationResult{SkipReason: "文件不是视频文件"}, nil
	}

	resolver := NewStrmPathResolver(sourceType, remoteRootPath, localTargetDir, nil)
	localPath := resolver.ResolveFileLocalPath(file)
	if localPath == "" {
		return nil, errors.New("无法计算 STRM 本地输出路径")
	}
	if err := EnsureLocalPathWithinRoot(resolver.LocalBaseDir(), localPath); err != nil {
		return nil, err
	}

	scope := syncscope.Scope{
		SourceType: string(sourceType),
		AccountID:  account.ID,
		RemotePath: file.GetFullRemotePath(),
		LocalPath:  localPath,
	}
	releaseScope, err := syncscope.Acquire(ctx, scope)
	if err != nil {
		return nil, err
	}
	defer releaseScope()

	directRes, err := service.GenerateDirect(ctx, DirectStrmGenerationRequest{
		Account:             account,
		AccountID:           account.ID,
		SourceType:          sourceType,
		RemoteRootPath:      remoteRootPath,
		LocalRootPath:       localTargetDir,
		Config:              &cfg,
		File:                file,
		RefreshMediaServers: false,
	})
	if err != nil {
		return nil, err
	}
	return &StrmGenerationResult{
		SyncFile:   nil,
		Changed:    directRes.Changed,
		SkipReason: directRes.SkipReason,
	}, nil
}

// ScrapeStrmEnqueueRequest 是 Wave 2 刮削完成异步入队 STRM 任务的请求结构。
type ScrapeStrmEnqueueRequest struct {
	SyncPathID          uint
	AccountID           uint
	RefreshMediaServers bool
	FileID              string
	ParentID            string
	PickCode            string
	Path                string
	FileName            string
	FileSize            int64
	Sha1                string
	Mtime               int64
}

// EnqueueScrapeStrmTask 将刮削整理完成的视频文件入队到 STRM 生成管道并立即唤醒。
func EnqueueScrapeStrmTask(ctx context.Context, req ScrapeStrmEnqueueRequest) (*models.StrmGenerationTask, error) {
	if req.SyncPathID == 0 {
		return nil, errors.New("刮削异步入队 STRM 任务缺少 sync_path_id")
	}
	task := &models.StrmGenerationTask{
		Source:      models.StrmGenerationSourceScrape,
		TaskType:    models.StrmGenerationTaskTypeFile,
		SyncPathId:  req.SyncPathID,
		AccountId:   req.AccountID,
		RefreshEmby: req.RefreshMediaServers,
		FileId:      req.FileID,
		ParentId:    req.ParentID,
		PickCode:    req.PickCode,
		Path:        req.Path,
		FileName:    req.FileName,
		FileSize:    req.FileSize,
		Sha1:        req.Sha1,
		Mtime:       req.Mtime,
		Status:      models.StrmGenerationStatusPending,
		RequestHash: models.BuildStrmRequestHash(
			"scrape:file",
			fmt.Sprint(req.SyncPathID),
			fmt.Sprint(req.AccountID),
			req.FileID,
			req.PickCode,
			req.Path,
			req.FileName,
		),
	}
	created, reused, err := models.EnqueueStrmGenerationTaskWithStatus(db.Db.WithContext(ctx), task)
	if err != nil {
		return nil, err
	}
	if !reused {
		NotifyStrmGenerationQueue()
	}
	return created, nil
}
