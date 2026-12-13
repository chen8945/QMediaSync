package transfer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"qmediasync/internal/models"
)

// QueueMetrics 描述通用传输队列的实时运行状态与并发占用快照。
type QueueMetrics struct {
	Running         bool
	Concurrency     int
	Active          int
	Reserved        int
	Suspended       int
	ScopedSuspended int
	Closed          bool
}

// QueueConfig 定义通用有界传输队列 Queue[T] 的调度与执行回调。
type QueueConfig[T any] struct {
	Concurrency      int
	BaseInterval     time.Duration
	MaxIdleInterval  time.Duration
	ID               func(T) uint
	FetchCandidates  func(ctx context.Context, limit int, excluded []uint) ([]T, error)
	ScopeMatched     func(task T, scope models.TransferSuspendScope) bool
	Prepare          func(ctx context.Context) error
	Run              func(ctx context.Context, task T)
	OnRunningChanged func(running bool)
}

// Queue 提供泛型的有界传输调度骨架，统一承载并发热调容、去重预留、
// 暂停/恢复引用计数、事件即时唤醒、空闲指数退避及优雅停机排空。
type Queue[T any] struct {
	mu                 sync.RWMutex
	numWorkers         int
	active             int
	reserved           map[uint]struct{}
	running            bool
	wantRunning        bool
	suspended          int
	scopedSuspends     map[models.TransferSuspendScope]int
	scopeEpoch         uint64
	idleRetryTriggered bool
	idleRetryEpoch     uint64
	closed             bool
	generation         context.Context
	cancel             context.CancelFunc
	execution          context.Context
	cancelExecute      context.CancelFunc
	wake               chan struct{}
	workers            sync.WaitGroup
	schedulers         sync.WaitGroup
	shutdownDone       chan struct{}
	baseInterval       time.Duration
	maxIdleInterval    time.Duration
	idFn               func(T) uint
	fetchCandidates    func(context.Context, int, []uint) ([]T, error)
	scopeMatchedFn     func(T, models.TransferSuspendScope) bool
	prepareFn          func(context.Context) error
	runFn              func(context.Context, T)
	onRunningChanged   func(bool)
}

// NewQueue 根据配置创建通用传输队列实例；创建后默认处于停止态，需调用 Start 开放派发。
func NewQueue[T any](cfg QueueConfig[T]) *Queue[T] {
	concurrency := cfg.Concurrency
	if concurrency <= 0 {
		concurrency = 1
	}
	baseInterval := cfg.BaseInterval
	if baseInterval <= 0 {
		baseInterval = 100 * time.Millisecond
	}
	maxIdle := cfg.MaxIdleInterval
	if maxIdle <= 0 {
		maxIdle = MaxIdlePollInterval(baseInterval)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Queue[T]{
		numWorkers:       concurrency,
		reserved:         make(map[uint]struct{}),
		scopedSuspends:   make(map[models.TransferSuspendScope]int),
		execution:        ctx,
		cancelExecute:    cancel,
		wake:             make(chan struct{}, 1),
		baseInterval:     baseInterval,
		maxIdleInterval:  maxIdle,
		idFn:             cfg.ID,
		fetchCandidates:  cfg.FetchCandidates,
		scopeMatchedFn:   cfg.ScopeMatched,
		prepareFn:        cfg.Prepare,
		runFn:            cfg.Run,
		onRunningChanged: cfg.OnRunningChanged,
	}
}

// MaxIdlePollInterval 根据基础轮询间隔计算空闲指数退避的保底上限。
func MaxIdlePollInterval(base time.Duration) time.Duration {
	if base <= 0 {
		return 5 * time.Second
	}
	if base >= 10*time.Second {
		return base
	}
	idle := min(max(base*10, 5*time.Second), 10*time.Second)
	if idle < base {
		return base
	}
	return idle
}

// Signal 以非阻塞方式立即唤醒调度协程并重置空闲退避。
func (q *Queue[T]) Signal() {
	if q == nil {
		return
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// reconcileLocked 只在锁内切换准入代次；取消与外部状态广播统一放到锁外执行。
func (q *Queue[T]) reconcileLocked() (context.CancelFunc, bool) {
	running := q.wantRunning && q.suspended == 0 && !q.closed
	if running == q.running {
		return nil, false
	}
	q.running = running
	if !running {
		cancel := q.cancel
		q.generation, q.cancel = nil, nil
		return cancel, true
	}
	ctx, cancel := context.WithCancel(q.execution)
	q.generation, q.cancel = ctx, cancel
	q.schedulers.Add(1)
	go q.schedule(ctx)
	return nil, true
}

func (q *Queue[T]) notify(cancel context.CancelFunc, changed bool) {
	if cancel != nil {
		cancel()
	}
	if changed && q.onRunningChanged != nil {
		q.onRunningChanged(q.IsRunning())
	}
}

// Start 开启队列派发；若当前仍被 Suspend 挂起则仅记录用户期望运行，待挂起释放后恢复。
func (q *Queue[T]) Start() {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.wantRunning = true
	cancel, changed := q.reconcileLocked()
	q.mu.Unlock()
	q.notify(cancel, changed)
}

// Stop 只暂停新任务准入，不等待慢查询，也不取消已进入执行的在途传输。
func (q *Queue[T]) Stop() {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.wantRunning = false
	cancel, changed := q.reconcileLocked()
	q.mu.Unlock()
	q.notify(cancel, changed)
}

// Suspend 增加一次临时挂起引用计数，返回幂等的释放函数；仅在全部挂起释放且用户仍期望运行时恢复。
func (q *Queue[T]) Suspend() func() {
	if q == nil {
		return func() {}
	}
	q.mu.Lock()
	q.suspended++
	cancel, changed := q.reconcileLocked()
	q.mu.Unlock()
	q.notify(cancel, changed)
	return sync.OnceFunc(func() {
		q.mu.Lock()
		q.suspended--
		cancel, changed := q.reconcileLocked()
		q.mu.Unlock()
		q.notify(cancel, changed)
	})
}

// SuspendScope 增加一次按作用域的临时挂起引用计数，返回幂等的释放函数。
// 作用域挂起不改变队列全局 running 状态，也不广播全站暂停事件；变更时递增作用域代次，
// 释放时同步重置空闲自动重试标记并立即唤醒调度器。
func (q *Queue[T]) SuspendScope(scope models.TransferSuspendScope) func() {
	if q == nil || scope.IsEmpty() {
		return func() {}
	}
	q.mu.Lock()
	if q.scopedSuspends == nil {
		q.scopedSuspends = make(map[models.TransferSuspendScope]int)
	}
	q.scopedSuspends[scope]++
	q.scopeEpoch++
	q.mu.Unlock()
	return sync.OnceFunc(func() {
		q.mu.Lock()
		if count := q.scopedSuspends[scope]; count <= 1 {
			delete(q.scopedSuspends, scope)
		} else {
			q.scopedSuspends[scope] = count - 1
		}
		q.scopeEpoch++
		q.idleRetryTriggered = false
		q.mu.Unlock()
		q.Signal()
	})
}

// SuspendedScopesWithEpoch 原子返回当前生效的作用域暂停排除条件快照及对应的作用域代次。
func (q *Queue[T]) SuspendedScopesWithEpoch() (models.TransferScopeExclusions, uint64) {
	if q == nil {
		return models.TransferScopeExclusions{}, 0
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	epoch := q.scopeEpoch
	if len(q.scopedSuspends) == 0 {
		return models.TransferScopeExclusions{}, epoch
	}
	var accountSet map[uint]struct{}
	var syncPathSet map[uint]struct{}
	var sourceTypeSet map[models.SourceType]struct{}
	for scope, count := range q.scopedSuspends {
		if count <= 0 {
			continue
		}
		if scope.AccountID > 0 {
			if accountSet == nil {
				accountSet = make(map[uint]struct{})
			}
			accountSet[scope.AccountID] = struct{}{}
		}
		if scope.SyncPathID > 0 {
			if syncPathSet == nil {
				syncPathSet = make(map[uint]struct{})
			}
			syncPathSet[scope.SyncPathID] = struct{}{}
		}
		if scope.AccountID == 0 && scope.SyncPathID == 0 && scope.SourceType != "" {
			if sourceTypeSet == nil {
				sourceTypeSet = make(map[models.SourceType]struct{})
			}
			sourceTypeSet[scope.SourceType] = struct{}{}
		}
	}
	var exclusions models.TransferScopeExclusions
	if len(accountSet) > 0 {
		exclusions.AccountIDs = make([]uint, 0, len(accountSet))
		for id := range accountSet {
			exclusions.AccountIDs = append(exclusions.AccountIDs, id)
		}
		slices.Sort(exclusions.AccountIDs)
	}
	if len(syncPathSet) > 0 {
		exclusions.SyncPathIDs = make([]uint, 0, len(syncPathSet))
		for id := range syncPathSet {
			exclusions.SyncPathIDs = append(exclusions.SyncPathIDs, id)
		}
		slices.Sort(exclusions.SyncPathIDs)
	}
	if len(sourceTypeSet) > 0 {
		exclusions.SourceTypes = make([]models.SourceType, 0, len(sourceTypeSet))
		for sourceType := range sourceTypeSet {
			exclusions.SourceTypes = append(exclusions.SourceTypes, sourceType)
		}
		slices.Sort(exclusions.SourceTypes)
	}
	return exclusions, epoch
}

// SuspendedScopes 返回当前生效的作用域暂停排除条件快照，供锁外 SQL 查询过滤使用。
func (q *Queue[T]) SuspendedScopes() models.TransferScopeExclusions {
	exclusions, _ := q.SuspendedScopesWithEpoch()
	return exclusions
}

// ResetIdleRetry 在观察到可派发待处理任务时重置空闲自动重试标记，不改变作用域代次也不主动唤醒。
func (q *Queue[T]) ResetIdleRetry() {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.idleRetryTriggered = false
	q.mu.Unlock()
}

// TriggerIdleRetryCheck 递增作用域代次、清除空闲自动重试标记并立即唤醒调度器重新检查失败任务。
func (q *Queue[T]) TriggerIdleRetryCheck() {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.scopeEpoch++
	q.idleRetryTriggered = false
	q.mu.Unlock()
	q.Signal()
}

// TryClaimIdleRetry 在指定调度代次空闲且作用域快照未过期时抢占一次空闲自动重试资格。
// 若 SQL 查询期间作用域已释放或触发重置，不置位 idleRetryTriggered，立即唤醒调度器并返回 (false, true)。
func (q *Queue[T]) TryClaimIdleRetry(ctx context.Context, snapshotEpoch uint64) (claimed bool, stale bool) {
	if q == nil {
		return false, false
	}
	q.mu.Lock()
	if !q.running || q.generation != ctx || q.active != 0 {
		q.mu.Unlock()
		return false, false
	}
	if q.scopeEpoch != snapshotEpoch {
		q.mu.Unlock()
		q.Signal()
		return false, true
	}
	if q.idleRetryTriggered {
		q.mu.Unlock()
		return false, false
	}
	q.idleRetryTriggered = true
	q.idleRetryEpoch = snapshotEpoch
	q.mu.Unlock()
	return true, false
}

// ReleaseIdleRetry 在自动重试 SQL 执行失败时回滚对应快照代次的抢占标记，允许后续轮询再次重试。
func (q *Queue[T]) ReleaseIdleRetry(snapshotEpoch uint64) {
	if q == nil {
		return
	}
	q.mu.Lock()
	if q.idleRetryTriggered && q.idleRetryEpoch == snapshotEpoch {
		q.idleRetryTriggered = false
	}
	q.mu.Unlock()
}

func (q *Queue[T]) isScopeSuspendedLocked(task T) bool {
	if q.scopeMatchedFn == nil || len(q.scopedSuspends) == 0 {
		return false
	}
	for scope, count := range q.scopedSuspends {
		if count > 0 && q.scopeMatchedFn(task, scope) {
			return true
		}
	}
	return false
}

// UpdateConcurrency 热更新并发工作上限并立即唤醒调度器尝试补位，不改变暂停状态。
func (q *Queue[T]) UpdateConcurrency(limit int) {
	if q == nil || limit <= 0 {
		return
	}
	q.mu.Lock()
	q.numWorkers = limit
	q.mu.Unlock()
	q.Signal()
}

// GetConcurrency 返回当前配置的并发上限。
func (q *Queue[T]) GetConcurrency() int {
	if q == nil {
		return 0
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.numWorkers
}

// IsRunning 返回队列当前是否正在开放派发。
func (q *Queue[T]) IsRunning() bool {
	if q == nil {
		return false
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.running
}

// Metrics 返回当前队列运行与并发占用的原子一致性快照。
func (q *Queue[T]) Metrics() QueueMetrics {
	if q == nil {
		return QueueMetrics{}
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	return QueueMetrics{
		Running:         q.running,
		Concurrency:     q.numWorkers,
		Active:          q.active,
		Reserved:        len(q.reserved),
		Suspended:       q.suspended,
		ScopedSuspended: len(q.scopedSuspends),
		Closed:          q.closed,
	}
}

// IsIdleGeneration 判断队列是否仍处于指定调度代次且当前无在途执行任务。
func (q *Queue[T]) IsIdleGeneration(ctx context.Context) bool {
	if q == nil {
		return false
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.running && q.generation == ctx && q.active == 0
}

// Generation 返回当前调度代次上下文，供测试驱动精确调度检查。
func (q *Queue[T]) Generation() context.Context {
	if q == nil {
		return nil
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.generation
}

// WaitWorkers 等待全部已派发的 worker 退出。
func (q *Queue[T]) WaitWorkers() {
	if q == nil {
		return
	}
	q.workers.Wait()
}

func (q *Queue[T]) schedule(ctx context.Context) {
	defer q.schedulers.Done()
	baseInterval := q.baseInterval
	if baseInterval <= 0 {
		baseInterval = time.Millisecond
	}
	maxIdle := q.maxIdleInterval
	if maxIdle < baseInterval {
		maxIdle = baseInterval
	}
	wait := baseInterval
	idleTicks := 0
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		woken := false
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-q.wake:
			if ctx.Err() != nil {
				q.Signal()
				return
			}
			woken = true
		}
		didWork := q.DispatchOnce(ctx)
		if woken || didWork {
			idleTicks = 0
			wait = baseInterval
		} else {
			idleTicks++
			if idleTicks >= 2 && wait < maxIdle {
				wait = min(wait*2, maxIdle)
			}
		}
		timer.Reset(wait)
	}
}

// DispatchOnce 在指定代次上下文内尝试抓取并派发一轮候选任务。
func (q *Queue[T]) DispatchOnce(ctx context.Context) bool {
	if q == nil || q.fetchCandidates == nil || q.idFn == nil || q.runFn == nil {
		return false
	}
	q.mu.RLock()
	if !q.running || q.generation != ctx {
		q.mu.RUnlock()
		return false
	}
	activeOrReserved := len(q.reserved) > 0 || q.active > 0
	limit := q.numWorkers - len(q.reserved)
	excluded := make([]uint, 0, len(q.reserved))
	for id := range q.reserved {
		excluded = append(excluded, id)
	}
	q.mu.RUnlock()
	if limit <= 0 {
		return true
	}
	tasks, err := q.fetchCandidates(ctx, limit, excluded)
	if err != nil {
		return activeOrReserved
	}
	dispatched := false
	for _, task := range tasks {
		id := q.idFn(task)
		q.mu.Lock()
		_, reserved := q.reserved[id]
		if !q.running || q.generation != ctx || len(q.reserved) >= q.numWorkers {
			q.mu.Unlock()
			return true
		}
		if reserved {
			q.mu.Unlock()
			continue
		}
		q.reserved[id] = struct{}{}
		q.workers.Add(1)
		q.mu.Unlock()
		dispatched = true
		go q.execute(ctx, task, id)
	}
	if dispatched || activeOrReserved {
		return true
	}
	q.mu.RLock()
	hasActive := len(q.reserved) > 0 || q.active > 0
	q.mu.RUnlock()
	return hasActive
}

func (q *Queue[T]) execute(ctx context.Context, task T, id uint) {
	accepted := false
	defer func() {
		q.mu.Lock()
		delete(q.reserved, id)
		if accepted {
			q.active--
		}
		q.mu.Unlock()
		q.workers.Done()
		q.Signal()
	}()
	if q.prepareFn != nil {
		if err := q.prepareFn(ctx); err != nil {
			return
		}
	}
	q.mu.Lock()
	// 预留或限速等待不等于在途；此处按最新并发上限做最终准入判定。
	if !q.running || q.generation != ctx || ctx.Err() != nil || q.active >= q.numWorkers || q.isScopeSuspendedLocked(task) {
		q.mu.Unlock()
		return
	}
	q.active++
	accepted = true
	q.mu.Unlock()
	q.runFn(q.execution, task)
}

// Reopen 在队列已完全 Shutdown 排空后重新开放执行上下文，供维护回滚恢复使用。
// 普通 Start 不会自动解除 Shutdown，避免停机竞态期间意外重启。
func (q *Queue[T]) Reopen() error {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	if !q.closed {
		q.mu.Unlock()
		return nil
	}
	done := q.shutdownDone
	q.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		default:
			return errors.New("传输队列仍在停机排空中，无法重新开放")
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		return nil
	}
	if q.shutdownDone != nil {
		select {
		case <-q.shutdownDone:
		default:
			return errors.New("传输队列仍在停机排空中，无法重新开放")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	q.execution = ctx
	q.cancelExecute = cancel
	q.shutdownDone = nil
	q.closed = false
	return nil
}

// Shutdown 终止新任务准入、取消在途执行上下文并等待调度与 worker 排空；超时返回错误且不伪报已退出。
func (q *Queue[T]) Shutdown(ctx context.Context) error {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	first := !q.closed
	q.closed = true
	cancel, changed := q.reconcileLocked()
	var cancelExecute context.CancelFunc
	if first {
		cancelExecute = q.cancelExecute
		q.shutdownDone = make(chan struct{})
	}
	done := q.shutdownDone
	q.mu.Unlock()
	q.notify(cancel, changed)
	if first {
		if cancelExecute != nil {
			cancelExecute()
		}
		go func() {
			q.schedulers.Wait()
			q.workers.Wait()
			close(done)
		}()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("传输队列尚未退出：%w", ctx.Err())
	}
}
