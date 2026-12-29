package transfer

import (
	"context"
	"slices"
	"sync"
	"time"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
)

const (
	defaultUploadFinalizeBackoffBase        = 2 * time.Second
	defaultUploadFinalizeBackoffMax         = 60 * time.Second
	uploadQueueStatus5BackoffSplitThreshold = 500
)

type uploadFinalizeBackoffState struct {
	attempts       int
	nextFinalizeAt time.Time
}

type uploadRapidWaitCooldownState struct {
	nextAttemptAt time.Time
	deadline      time.Time
	hasTimeout    bool
	isFinalProbe  bool
}

// UploadQueue 封装基于泛型 Queue[*models.DbUploadTask] 的持久化上传队列调度器。
type UploadQueue struct {
	*Queue[*models.DbUploadTask]

	// 锁序约束：finalizeMu -> Queue.mu（Queue.mu 持锁期间从不调用外部回调，严格单向无环）。
	finalizeMu          sync.Mutex
	finalizeBackoff     map[uint]uploadFinalizeBackoffState
	rapidWaitCooldown   map[uint]uploadRapidWaitCooldownState
	finalizeWakeTimer   *time.Timer
	finalizeWakeDone    chan struct{}
	finalizeWakeTarget  time.Time
	finalizeWakeGen     uint64
	finalizeWakeStopped bool
	finalizeBackoffBase time.Duration
	finalizeBackoffMax  time.Duration
	nowFn               func() time.Time
}

// DefaultUploadQueue 全局上传队列实例。
var DefaultUploadQueue *UploadQueue

// InitUploadQueue 创建全局上传队列实例；启动恢复完成后由应用调用 Start 开放派发。
func InitUploadQueue() bool {
	if DefaultUploadQueue != nil {
		return true
	}
	DefaultUploadQueue = NewUploadQueue(configsettings.GetThreadSettingsSnapshot().UploadThreads)
	return true
}

// NewUploadQueue 创建指定并发上限的上传队列实例。
func NewUploadQueue(limit int) *UploadQueue {
	if limit < models.DefaultUploadThreads || limit > models.MaxUploadThreads {
		limit = models.DefaultUploadThreads
	}
	uq := &UploadQueue{
		finalizeBackoff:     make(map[uint]uploadFinalizeBackoffState),
		rapidWaitCooldown:   make(map[uint]uploadRapidWaitCooldownState),
		finalizeWakeStopped: true,
		finalizeBackoffBase: defaultUploadFinalizeBackoffBase,
		finalizeBackoffMax:  defaultUploadFinalizeBackoffMax,
		nowFn:               time.Now,
	}
	uq.Queue = NewQueue(QueueConfig[*models.DbUploadTask]{
		Concurrency:  limit,
		BaseInterval: time.Second,
		ID:           func(task *models.DbUploadTask) uint { return task.ID },
		FetchCandidates: func(ctx context.Context, limit int, excluded []uint) ([]*models.DbUploadTask, error) {
			return uq.pendingTasks(ctx, limit, excluded)
		},
		ScopeMatched: func(task *models.DbUploadTask, scope models.TransferSuspendScope) bool {
			if task == nil {
				return false
			}
			return matchesTransferSuspendScope(task.AccountId, task.SyncPathId, task.SourceType, scope)
		},
		Run: uq.executeTask,
		OnRunningChanged: func(running bool) {
			if !running {
				uq.stopFinalizeWakeTimer()
			} else {
				uq.armFinalizeWakeTimer()
			}
			realtime.BroadcastQueueStatusChanged(realtime.EventUploadQueueStatusChanged, running)
		},
	})
	return uq
}

func (uq *UploadQueue) executeTask(ctx context.Context, task *models.DbUploadTask) {
	if task == nil || (ctx != nil && ctx.Err() != nil) {
		return
	}
	res := executeUploadTaskWithRapidWait(ctx, task, uq)
	if res.rapidWaitDeferred {
		return
	}
	uq.clearRapidWaitCooldown(task.ID)
	if !res.finalizeAttempted {
		return
	}
	if res.finalizeErr != nil {
		if ctx == nil || ctx.Err() == nil {
			uq.recordFinalizeFailure(task.ID)
		}
		return
	}
	uq.clearFinalizeBackoff(task.ID)
}

func (uq *UploadQueue) pendingTasks(ctx context.Context, limit int, excluded []uint) ([]*models.DbUploadTask, error) {
	exclusions, epoch := uq.SuspendedScopesWithEpoch()
	total, err := models.CountPendingUploadTasksExcluding(ctx, exclusions)
	if err != nil {
		helpers.AppLogger.Errorf("查询待上传任务失败：%v", err)
		return nil, err
	}
	queryTime := uq.now()
	if total == 0 {
		if exclusions.IsEmpty() {
			uq.pruneMissingDueBackoff(queryTime, excluded, nil)
		}
		uploading, err := models.GetUploadingCount(ctx)
		if err != nil {
			return nil, err
		}
		if uploading != 0 {
			return nil, nil
		}
		if claimed, _ := uq.TryClaimIdleRetry(ctx, epoch); claimed {
			if err := models.RetryFailedUploadTasksExcluding(ctx, models.DefaultQueueRetryMax, exclusions); err != nil {
				uq.ReleaseIdleRetry(epoch)
				helpers.AppLogger.Errorf("上传队列自动重试失败任务失败：%v", err)
				return nil, err
			}
		}
		return nil, nil
	}
	uq.ResetIdleRetry()
	cooledFinalizeSet, cooledRapidWaitSet := uq.cooledDownBackoffSets(queryTime)
	var tasks []*models.DbUploadTask
	if len(cooledFinalizeSet)+len(cooledRapidWaitSet) <= uploadQueueStatus5BackoffSplitThreshold {
		cooledDown := cooledDownIDsFromSets(cooledFinalizeSet, cooledRapidWaitSet)
		queryExcluded := mergeExcludedIDs(excluded, cooledDown)
		if len(queryExcluded) <= uploadQueueStatus5BackoffSplitThreshold {
			tasks, err = models.FindPendingUploadTasksExcluding(ctx, limit, queryExcluded, exclusions)
		} else {
			tasks, err = uq.pendingTasksSplitByStatus(ctx, limit, excluded, cooledFinalizeSet, cooledRapidWaitSet, exclusions)
		}
	} else {
		tasks, err = uq.pendingTasksSplitByStatus(ctx, limit, excluded, cooledFinalizeSet, cooledRapidWaitSet, exclusions)
	}
	if err != nil {
		helpers.AppLogger.Errorf("读取待上传任务失败：%v", err)
		return nil, err
	}
	if len(tasks) < limit && exclusions.IsEmpty() {
		uq.pruneMissingDueBackoff(queryTime, excluded, tasks)
	}
	return tasks, nil
}

func (uq *UploadQueue) pendingTasksSplitByStatus(
	ctx context.Context,
	limit int,
	activeExcluded []uint,
	cooledFinalizeSet map[uint]struct{},
	cooledRapidWaitSet map[uint]struct{},
	exclusions models.TransferScopeExclusions,
) ([]*models.DbUploadTask, error) {
	if limit <= 0 {
		return nil, nil
	}
	var tasks []*models.DbUploadTask

	// 1. 优先按主键游标扫描 status=0 待上传任务并在内存过滤秒传冷却 ID（未水合 upload_sessions，避免丢弃项冗余查库）。
	scanStatus := func(status models.UploadStatus, cooledSet map[uint]struct{}) error {
		batchSize := max(limit*4, 64)
		var afterID uint
		for len(tasks) < limit {
			if ctx != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			batch, err := models.FindPendingUploadTasksByStatusRawWithScope(
				ctx,
				status,
				activeExcluded,
				afterID,
				batchSize,
				exclusions,
			)
			if err != nil {
				return err
			}
			if len(batch) == 0 {
				break
			}
			for _, task := range batch {
				if task == nil {
					continue
				}
				if _, cooled := cooledSet[task.ID]; cooled {
					continue
				}
				tasks = append(tasks, task)
				if len(tasks) == limit {
					break
				}
			}
			if len(batch) < batchSize {
				break
			}
			afterID = batch[len(batch)-1].ID
		}
		return nil
	}

	if err := scanStatus(models.UploadStatusPending, cooledRapidWaitSet); err != nil {
		return nil, err
	}
	if len(tasks) < limit {
		if err := scanStatus(models.UploadStatusRemoteCompletedPendingFinalize, cooledFinalizeSet); err != nil {
			return nil, err
		}
	}
	models.HydrateUploadTaskQueueFields(tasks)
	return tasks, nil
}

func (uq *UploadQueue) now() time.Time {
	if uq != nil && uq.nowFn != nil {
		return uq.nowFn()
	}
	return time.Now()
}

func (uq *UploadQueue) finalizeBackoffDelay(attempts int) time.Duration {
	base := defaultUploadFinalizeBackoffBase
	if uq != nil && uq.finalizeBackoffBase > 0 {
		base = uq.finalizeBackoffBase
	}
	maxDelay := defaultUploadFinalizeBackoffMax
	if uq != nil && uq.finalizeBackoffMax > 0 {
		maxDelay = uq.finalizeBackoffMax
	}
	if maxDelay < base {
		maxDelay = base
	}
	if attempts <= 1 {
		return base
	}
	delay := base
	for i := 1; i < attempts; i++ {
		if delay >= maxDelay/2 {
			return maxDelay
		}
		delay *= 2
	}
	return min(delay, maxDelay)
}

func (uq *UploadQueue) recordFinalizeFailure(taskID uint) {
	if uq == nil || taskID == 0 {
		return
	}
	now := uq.now()
	uq.finalizeMu.Lock()
	if uq.finalizeBackoff == nil {
		uq.finalizeBackoff = make(map[uint]uploadFinalizeBackoffState)
	}
	state := uq.finalizeBackoff[taskID]
	state.attempts++
	state.nextFinalizeAt = now.Add(uq.finalizeBackoffDelay(state.attempts))
	uq.finalizeBackoff[taskID] = state
	uq.rescheduleFinalizeWakeLocked(now)
	uq.finalizeMu.Unlock()
}

func (uq *UploadQueue) clearFinalizeBackoff(taskID uint) {
	if uq == nil || taskID == 0 {
		return
	}
	uq.finalizeMu.Lock()
	if _, exists := uq.finalizeBackoff[taskID]; !exists {
		uq.finalizeMu.Unlock()
		return
	}
	delete(uq.finalizeBackoff, taskID)
	uq.rescheduleFinalizeWakeLocked(uq.now())
	uq.finalizeMu.Unlock()
}

// ClearFinalizeBackoff 清除全部待收尾退避状态并按剩余秒传冷却重排唤醒定时器。
func (uq *UploadQueue) ClearFinalizeBackoff() {
	if uq == nil {
		return
	}
	now := uq.now()
	uq.finalizeMu.Lock()
	clear(uq.finalizeBackoff)
	var done chan struct{}
	if len(uq.rapidWaitCooldown) == 0 || uq.finalizeWakeStopped {
		done = uq.stopFinalizeWakeTimerLocked()
	} else {
		uq.rescheduleFinalizeWakeLocked(now)
	}
	uq.finalizeMu.Unlock()
	if done != nil {
		<-done
	}
}

func (uq *UploadQueue) peekRapidWaitState(taskID uint) (uploadRapidWaitCooldownState, bool) {
	if uq == nil || taskID == 0 {
		return uploadRapidWaitCooldownState{}, false
	}
	uq.finalizeMu.Lock()
	state, ok := uq.rapidWaitCooldown[taskID]
	uq.finalizeMu.Unlock()
	return state, ok
}

func (uq *UploadQueue) scheduleRapidWaitCooldown(taskID uint, state uploadRapidWaitCooldownState) {
	_ = uq.scheduleRapidWaitCooldownIf(taskID, state, nil)
}

func (uq *UploadQueue) scheduleRapidWaitCooldownIf(taskID uint, state uploadRapidWaitCooldownState, allow func() bool) bool {
	if uq == nil || taskID == 0 {
		return false
	}
	now := uq.now()
	uq.finalizeMu.Lock()
	if allow != nil && !allow() {
		uq.finalizeMu.Unlock()
		return false
	}
	if uq.rapidWaitCooldown == nil {
		uq.rapidWaitCooldown = make(map[uint]uploadRapidWaitCooldownState)
	}
	uq.rapidWaitCooldown[taskID] = state
	uq.rescheduleFinalizeWakeLocked(now)
	uq.finalizeMu.Unlock()
	return true
}

func (uq *UploadQueue) clearRapidWaitCooldown(taskID uint) {
	if uq == nil || taskID == 0 {
		return
	}
	uq.finalizeMu.Lock()
	if _, exists := uq.rapidWaitCooldown[taskID]; !exists {
		uq.finalizeMu.Unlock()
		return
	}
	delete(uq.rapidWaitCooldown, taskID)
	uq.rescheduleFinalizeWakeLocked(uq.now())
	uq.finalizeMu.Unlock()
}

// ClearRapidWaitCooldown 清除全部内存秒传等待冷却状态并重排唤醒定时器（供队列重置使用）。
func (uq *UploadQueue) ClearRapidWaitCooldown() {
	if uq == nil {
		return
	}
	now := uq.now()
	uq.finalizeMu.Lock()
	clear(uq.rapidWaitCooldown)
	var done chan struct{}
	if len(uq.finalizeBackoff) == 0 || uq.finalizeWakeStopped {
		done = uq.stopFinalizeWakeTimerLocked()
	} else {
		uq.rescheduleFinalizeWakeLocked(now)
	}
	uq.finalizeMu.Unlock()
	if done != nil {
		<-done
	}
}

// PruneRapidWaitCooldown 按数据库存续状态精准裁剪内存秒传冷却表，仅清理已删除任务的残留项，
// 保留未被删除的覆盖补传任务与在途任务的冷却进度。
func (uq *UploadQueue) PruneRapidWaitCooldown() {
	if uq == nil {
		return
	}
	uq.finalizeMu.Lock()
	if len(uq.rapidWaitCooldown) == 0 {
		uq.finalizeMu.Unlock()
		return
	}
	ids := make([]uint, 0, len(uq.rapidWaitCooldown))
	for id := range uq.rapidWaitCooldown {
		ids = append(ids, id)
	}
	uq.finalizeMu.Unlock()

	existing, err := models.ExistingUploadTaskIDs(ids)
	if err != nil {
		helpers.AppLogger.Warnf("[上传队列] 裁剪秒传等待冷却表时查询任务失败：%v", err)
		return
	}

	now := uq.now()
	uq.finalizeMu.Lock()
	removed := false
	for _, id := range ids {
		if _, ok := existing[id]; !ok {
			if _, present := uq.rapidWaitCooldown[id]; present {
				delete(uq.rapidWaitCooldown, id)
				removed = true
			}
		}
	}
	var done chan struct{}
	if removed {
		if (len(uq.finalizeBackoff) == 0 && len(uq.rapidWaitCooldown) == 0) || uq.finalizeWakeStopped {
			done = uq.stopFinalizeWakeTimerLocked()
		} else {
			uq.rescheduleFinalizeWakeLocked(now)
		}
	}
	uq.finalizeMu.Unlock()
	if done != nil {
		<-done
	}
}

// WakeRapidWaitTasks 立即解除所有内存秒传冷却并唤醒上传队列（仅在用户热关闭秒传等待策略时调用）。
func (uq *UploadQueue) WakeRapidWaitTasks() {
	if uq == nil {
		return
	}
	now := uq.now()
	uq.finalizeMu.Lock()
	hadCooldown := len(uq.rapidWaitCooldown) > 0
	clear(uq.rapidWaitCooldown)
	uq.rescheduleFinalizeWakeLocked(now)
	uq.finalizeMu.Unlock()
	if hadCooldown {
		uq.Signal()
	}
}

func (uq *UploadQueue) cooledDownBackoffSets(now time.Time) (map[uint]struct{}, map[uint]struct{}) {
	if uq == nil {
		return nil, nil
	}
	uq.finalizeMu.Lock()
	defer uq.finalizeMu.Unlock()
	var finalizeSet map[uint]struct{}
	for id, state := range uq.finalizeBackoff {
		if now.Before(state.nextFinalizeAt) {
			if finalizeSet == nil {
				finalizeSet = make(map[uint]struct{}, len(uq.finalizeBackoff))
			}
			finalizeSet[id] = struct{}{}
		}
	}
	var rapidWaitSet map[uint]struct{}
	for id, state := range uq.rapidWaitCooldown {
		if now.Before(state.nextAttemptAt) {
			if rapidWaitSet == nil {
				rapidWaitSet = make(map[uint]struct{}, len(uq.rapidWaitCooldown))
			}
			rapidWaitSet[id] = struct{}{}
		}
	}
	return finalizeSet, rapidWaitSet
}

func cooledDownIDsFromSets(finalizeSet map[uint]struct{}, rapidWaitSet map[uint]struct{}) []uint {
	total := len(finalizeSet) + len(rapidWaitSet)
	if total == 0 {
		return nil
	}
	ids := make([]uint, 0, total)
	for id := range finalizeSet {
		ids = append(ids, id)
	}
	for id := range rapidWaitSet {
		if _, dup := finalizeSet[id]; !dup {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (uq *UploadQueue) pruneMissingDueBackoff(queryTime time.Time, reserved []uint, returned []*models.DbUploadTask) {
	if uq == nil {
		return
	}
	uq.finalizeMu.Lock()
	if len(uq.finalizeBackoff) == 0 && len(uq.rapidWaitCooldown) == 0 {
		uq.finalizeMu.Unlock()
		return
	}
	isPresent := func(id uint) bool {
		if slices.Contains(reserved, id) {
			return true
		}
		for _, task := range returned {
			if task != nil && task.ID == id {
				return true
			}
		}
		return false
	}
	changed := false
	for id, state := range uq.finalizeBackoff {
		if queryTime.Before(state.nextFinalizeAt) || isPresent(id) {
			continue
		}
		delete(uq.finalizeBackoff, id)
		changed = true
	}
	for id, state := range uq.rapidWaitCooldown {
		if queryTime.Before(state.nextAttemptAt) || isPresent(id) {
			continue
		}
		delete(uq.rapidWaitCooldown, id)
		changed = true
	}
	if changed {
		uq.rescheduleFinalizeWakeLocked(uq.now())
	}
	uq.finalizeMu.Unlock()
}

func (uq *UploadQueue) armFinalizeWakeTimer() {
	if uq == nil {
		return
	}
	now := uq.now()
	uq.finalizeMu.Lock()
	// 防 OnRunningChanged(true) 与并发 Stop()/Shutdown() 乱序：持锁后复核当前真实运行态，非运行态绝不重启定时器。
	if !uq.IsRunning() {
		uq.finalizeWakeStopped = true
		done := uq.stopFinalizeWakeTimerLocked()
		uq.finalizeMu.Unlock()
		if done != nil {
			<-done
		}
		return
	}
	uq.finalizeWakeStopped = false
	hasDue := false
	for _, state := range uq.finalizeBackoff {
		if !now.Before(state.nextFinalizeAt) {
			hasDue = true
			break
		}
	}
	if !hasDue {
		for _, state := range uq.rapidWaitCooldown {
			if !now.Before(state.nextAttemptAt) {
				hasDue = true
				break
			}
		}
	}
	uq.rescheduleFinalizeWakeLocked(now)
	uq.finalizeMu.Unlock()
	if hasDue {
		uq.Signal()
	}
}

func (uq *UploadQueue) stopFinalizeWakeTimer() {
	if uq == nil {
		return
	}
	uq.finalizeMu.Lock()
	uq.finalizeWakeStopped = true
	done := uq.stopFinalizeWakeTimerLocked()
	uq.finalizeMu.Unlock()
	if done != nil {
		<-done
	}
}

func (uq *UploadQueue) rescheduleFinalizeWakeLocked(now time.Time) {
	if uq.finalizeWakeStopped {
		uq.stopFinalizeWakeTimerLocked()
		return
	}
	var earliest time.Time
	for _, state := range uq.finalizeBackoff {
		if state.nextFinalizeAt.After(now) {
			if earliest.IsZero() || state.nextFinalizeAt.Before(earliest) {
				earliest = state.nextFinalizeAt
			}
		}
	}
	for _, state := range uq.rapidWaitCooldown {
		if state.nextAttemptAt.After(now) {
			if earliest.IsZero() || state.nextAttemptAt.Before(earliest) {
				earliest = state.nextAttemptAt
			}
		}
	}
	if earliest.IsZero() {
		uq.stopFinalizeWakeTimerLocked()
		return
	}
	if uq.finalizeWakeTimer != nil && uq.finalizeWakeTarget.Equal(earliest) {
		return
	}
	uq.stopFinalizeWakeTimerLocked()
	delay := earliest.Sub(now)
	gen := uq.finalizeWakeGen
	done := make(chan struct{})
	uq.finalizeWakeTarget = earliest
	uq.finalizeWakeDone = done
	uq.finalizeWakeTimer = time.AfterFunc(delay, func() {
		defer close(done)
		uq.onFinalizeWakeTimer(gen)
	})
}

func (uq *UploadQueue) stopFinalizeWakeTimerLocked() chan struct{} {
	timer := uq.finalizeWakeTimer
	done := uq.finalizeWakeDone
	uq.finalizeWakeTimer = nil
	uq.finalizeWakeDone = nil
	uq.finalizeWakeTarget = time.Time{}
	uq.finalizeWakeGen++
	if timer == nil {
		return nil
	}
	if timer.Stop() {
		return nil
	}
	return done
}

func (uq *UploadQueue) onFinalizeWakeTimer(gen uint64) {
	uq.finalizeMu.Lock()
	if uq.finalizeWakeStopped || uq.finalizeWakeGen != gen {
		uq.finalizeMu.Unlock()
		return
	}
	uq.finalizeWakeTimer = nil
	uq.finalizeWakeDone = nil
	uq.finalizeWakeTarget = time.Time{}
	uq.rescheduleFinalizeWakeLocked(uq.now())
	uq.Signal()
	uq.finalizeMu.Unlock()
}

func mergeExcludedIDs(excluded []uint, extra []uint) []uint {
	if len(extra) == 0 {
		return excluded
	}
	if len(excluded) == 0 {
		return extra
	}
	merged := make([]uint, 0, len(excluded)+len(extra))
	merged = append(merged, excluded...)
	for _, id := range extra {
		if !slices.Contains(excluded, id) {
			merged = append(merged, id)
		}
	}
	return merged
}

// Start 启动上传队列派发。
func (uq *UploadQueue) Start() {
	if uq == nil {
		return
	}
	uq.Queue.Start()
}

// Stop 暂停新任务准入并停止唤醒定时器；清除待收尾退避以便恢复后重试，但保留秒传冷却进度防止短暂暂停提前烧掉秒传次数。
func (uq *UploadQueue) Stop() {
	if uq == nil {
		return
	}
	uq.finalizeMu.Lock()
	uq.finalizeWakeStopped = true
	clear(uq.finalizeBackoff)
	done := uq.stopFinalizeWakeTimerLocked()
	uq.finalizeMu.Unlock()
	if done != nil {
		<-done
	}
	uq.Queue.Stop()
}

// Shutdown 停机排空上传队列并彻底清理唤醒定时器与全部内存退避/冷却状态。
func (uq *UploadQueue) Shutdown(ctx context.Context) error {
	if uq == nil {
		return nil
	}
	uq.stopFinalizeWakeTimer()
	err := uq.Queue.Shutdown(ctx)
	uq.finalizeMu.Lock()
	uq.finalizeWakeStopped = true
	clear(uq.finalizeBackoff)
	clear(uq.rapidWaitCooldown)
	done := uq.stopFinalizeWakeTimerLocked()
	uq.finalizeMu.Unlock()
	if done != nil {
		<-done
	}
	return err
}

// Reopen 在队列已排空后重新开放执行上下文，并重置待收尾退避与秒传冷却状态。
func (uq *UploadQueue) Reopen() error {
	if uq == nil {
		return nil
	}
	if err := uq.Queue.Reopen(); err != nil {
		return err
	}
	uq.ClearFinalizeBackoff()
	uq.ClearRapidWaitCooldown()
	return nil
}

// UpdateConcurrency 热更新上传队列并发上限，不改变暂停状态。
func (uq *UploadQueue) UpdateConcurrency(limit int) {
	if uq == nil || limit < models.DefaultUploadThreads || limit > models.MaxUploadThreads {
		return
	}
	uq.Queue.UpdateConcurrency(limit)
}

// Restart 恢复派发并清除待收尾退避，保留已有在途预留。
func (uq *UploadQueue) Restart() {
	if uq == nil {
		return
	}
	uq.ClearFinalizeBackoff()
	uq.Queue.Start()
	uq.Signal()
}

// SignalUploadQueue 立即唤醒全局上传队列。
func SignalUploadQueue() {
	if uq := DefaultUploadQueue; uq != nil {
		uq.Signal()
	}
}

// StartUploadQueue 启动全局上传队列。
func StartUploadQueue() {
	if uq := DefaultUploadQueue; uq != nil {
		uq.Start()
	}
}

// StopUploadQueue 停止全局上传队列。
func StopUploadQueue() {
	if uq := DefaultUploadQueue; uq != nil {
		uq.Stop()
	}
}

// RestartUploadQueue 恢复全局上传队列派发。
func RestartUploadQueue() {
	if uq := DefaultUploadQueue; uq != nil {
		uq.Restart()
	}
}

// SuspendUploadQueue 临时挂起全局上传队列并返回幂等恢复函数。
func SuspendUploadQueue() func() {
	if uq := DefaultUploadQueue; uq != nil {
		return uq.Suspend()
	}
	return func() {}
}

// SuspendUploadQueueScope 按受影响作用域临时挂起上传队列候选领取并返回幂等恢复函数。
func SuspendUploadQueueScope(scope models.TransferSuspendScope) func() {
	if uq := DefaultUploadQueue; uq != nil {
		return uq.SuspendScope(scope)
	}
	return func() {}
}

// UpdateUploadConcurrency 更新全局上传队列并发上限。
func UpdateUploadConcurrency(limit int) {
	if uq := DefaultUploadQueue; uq != nil {
		uq.UpdateConcurrency(limit)
	}
}

// GetUploadConcurrency 返回全局上传队列并发上限。
func GetUploadConcurrency() int {
	if uq := DefaultUploadQueue; uq != nil {
		return uq.GetConcurrency()
	}
	return 0
}

// PruneUploadRapidWaitCooldown 精准裁剪全局上传队列中已删除任务的秒传等待冷却记录（供清空待上传任务联动）。
func PruneUploadRapidWaitCooldown() {
	if uq := DefaultUploadQueue; uq != nil {
		uq.PruneRapidWaitCooldown()
	}
}

// WakeUploadRapidWaitTasks 立即唤醒全局上传队列中处于秒传等待冷却的任务（供热关闭秒传等待策略联动）。
func WakeUploadRapidWaitTasks() {
	if uq := DefaultUploadQueue; uq != nil {
		uq.WakeRapidWaitTasks()
	}
}
