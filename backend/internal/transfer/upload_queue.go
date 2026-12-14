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

// UploadQueue 封装基于泛型 Queue[*models.DbUploadTask] 的持久化上传队列调度器。
type UploadQueue struct {
	*Queue[*models.DbUploadTask]

	finalizeMu          sync.Mutex
	finalizeBackoff     map[uint]uploadFinalizeBackoffState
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
	res := executeUploadTask(ctx, task)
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
			uq.pruneMissingDueFinalizeBackoff(queryTime, excluded, nil)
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
	cooledDownSet := uq.cooledDownFinalizeSet(queryTime)
	var tasks []*models.DbUploadTask
	if len(cooledDownSet) <= uploadQueueStatus5BackoffSplitThreshold {
		cooledDown := cooledDownFinalizeIDsFromSet(cooledDownSet)
		queryExcluded := mergeExcludedIDs(excluded, cooledDown)
		if len(queryExcluded) <= uploadQueueStatus5BackoffSplitThreshold {
			tasks, err = models.FindPendingUploadTasksExcluding(ctx, limit, queryExcluded, exclusions)
		} else {
			tasks, err = uq.pendingTasksSplitByStatus(ctx, limit, excluded, cooledDownSet, exclusions)
		}
	} else {
		tasks, err = uq.pendingTasksSplitByStatus(ctx, limit, excluded, cooledDownSet, exclusions)
	}
	if err != nil {
		helpers.AppLogger.Errorf("读取待上传任务失败：%v", err)
		return nil, err
	}
	if len(tasks) < limit && exclusions.IsEmpty() {
		uq.pruneMissingDueFinalizeBackoff(queryTime, excluded, tasks)
	}
	return tasks, nil
}

func (uq *UploadQueue) pendingTasksSplitByStatus(
	ctx context.Context,
	limit int,
	activeExcluded []uint,
	cooledDownSet map[uint]struct{},
	exclusions models.TransferScopeExclusions,
) ([]*models.DbUploadTask, error) {
	if limit <= 0 {
		return nil, nil
	}
	// 1. 优先读取健康 status=0 待上传任务，activeExcluded 仅包含在途 worker ID（<= UploadThreads），无 NOT IN 膨胀。
	tasks, err := models.FindPendingUploadTasksByStatusWithScope(
		ctx,
		models.UploadStatusPending,
		activeExcluded,
		0,
		limit,
		exclusions,
	)
	if err != nil {
		return nil, err
	}
	if len(tasks) >= limit {
		return tasks, nil
	}

	// 2. 仍有空余名额时，按主键游标分批扫描 status=5 待收尾任务，并在内存中过滤冷却中的任务 ID。
	batchSize := max(limit*4, 64)
	var afterID uint
	for len(tasks) < limit {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		batch, err := models.FindPendingUploadTasksByStatusWithScope(
			ctx,
			models.UploadStatusRemoteCompletedPendingFinalize,
			activeExcluded,
			afterID,
			batchSize,
			exclusions,
		)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		for _, task := range batch {
			if task == nil {
				continue
			}
			if _, cooled := cooledDownSet[task.ID]; cooled {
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

// ClearFinalizeBackoff 清除全部待收尾退避状态并停止退避唤醒定时器。
func (uq *UploadQueue) ClearFinalizeBackoff() {
	if uq == nil {
		return
	}
	uq.finalizeMu.Lock()
	clear(uq.finalizeBackoff)
	done := uq.stopFinalizeWakeTimerLocked()
	uq.finalizeMu.Unlock()
	if done != nil {
		<-done
	}
}

func (uq *UploadQueue) cooledDownFinalizeSet(now time.Time) map[uint]struct{} {
	if uq == nil {
		return nil
	}
	uq.finalizeMu.Lock()
	defer uq.finalizeMu.Unlock()
	if len(uq.finalizeBackoff) == 0 {
		return nil
	}
	var set map[uint]struct{}
	for id, state := range uq.finalizeBackoff {
		if now.Before(state.nextFinalizeAt) {
			if set == nil {
				set = make(map[uint]struct{}, len(uq.finalizeBackoff))
			}
			set[id] = struct{}{}
		}
	}
	return set
}

func cooledDownFinalizeIDsFromSet(set map[uint]struct{}) []uint {
	if len(set) == 0 {
		return nil
	}
	ids := make([]uint, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (uq *UploadQueue) pruneMissingDueFinalizeBackoff(queryTime time.Time, reserved []uint, returned []*models.DbUploadTask) {
	if uq == nil {
		return
	}
	uq.finalizeMu.Lock()
	if len(uq.finalizeBackoff) == 0 {
		uq.finalizeMu.Unlock()
		return
	}
	changed := false
	for id, state := range uq.finalizeBackoff {
		if queryTime.Before(state.nextFinalizeAt) {
			continue
		}
		if slices.Contains(reserved, id) {
			continue
		}
		found := false
		for _, task := range returned {
			if task != nil && task.ID == id {
				found = true
				break
			}
		}
		if !found {
			delete(uq.finalizeBackoff, id)
			changed = true
		}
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
	uq.finalizeWakeStopped = false
	hasDue := false
	for _, state := range uq.finalizeBackoff {
		if !now.Before(state.nextFinalizeAt) {
			hasDue = true
			break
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

// Stop 暂停新任务准入并停止待收尾退避唤醒定时器，同时清除内存退避记录以便重新启动后立即重试。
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

// Shutdown 停机排空上传队列并彻底清理退避唤醒定时器与内存退避状态。
func (uq *UploadQueue) Shutdown(ctx context.Context) error {
	if uq == nil {
		return nil
	}
	uq.stopFinalizeWakeTimer()
	err := uq.Queue.Shutdown(ctx)
	uq.finalizeMu.Lock()
	uq.finalizeWakeStopped = true
	clear(uq.finalizeBackoff)
	done := uq.stopFinalizeWakeTimerLocked()
	uq.finalizeMu.Unlock()
	if done != nil {
		<-done
	}
	return err
}

// Reopen 在队列已排空后重新开放执行上下文，并重置待收尾退避状态。
func (uq *UploadQueue) Reopen() error {
	if uq == nil {
		return nil
	}
	if err := uq.Queue.Reopen(); err != nil {
		return err
	}
	uq.ClearFinalizeBackoff()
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
