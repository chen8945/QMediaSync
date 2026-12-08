package models

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	v115open "qmediasync/internal/v115/openapi"
)

// TransferHooks 由 internal/transfer 注册，承载上传/下载队列调度、传输执行与上传后 STRM 收尾逻辑。
// models 仅保留纯持久化实体、DB 读写原语与薄转发桥，保持零反向依赖。
type TransferHooks struct {
	HasDefaultDownloadQueue     func() bool
	HasDefaultUploadQueue       func() bool
	SignalDownloadQueue         func()
	SignalUploadQueue           func()
	IsDownloadQueueRunning      func() bool
	IsUploadQueueRunning        func() bool
	UpdateDownloadConcurrency   func(limit int)
	UpdateUploadConcurrency     func(limit int)
	GetDownloadConcurrency      func() int
	GetUploadConcurrency        func() int
	RestartDownloadQueue        func()
	TriggerMediaLibraryDownload func()

	ExecuteDownload         func(ctx context.Context, task *DbDownloadTask)
	Download115File         func(ctx context.Context, task *DbDownloadTask)
	DownloadOpenListFile    func(ctx context.Context, task *DbDownloadTask)
	DownloadBaiduPanFile    func(ctx context.Context, task *DbDownloadTask)
	DownloadMetadataContext func(ctx context.Context, task *DbDownloadTask, rawURL, ua string) error
	FinishPublishedMetadata func(task *DbDownloadTask) bool

	ExecuteUpload                          func(ctx context.Context, task *DbUploadTask)
	Upload115File                          func(ctx context.Context, task *DbUploadTask) bool
	UploadBaiduPanFile                     func(ctx context.Context, task *DbUploadTask) bool
	UploadOpenListFile                     func(ctx context.Context, task *DbUploadTask) bool
	UploadLocalFile                        func(task *DbUploadTask) bool
	FinalizeRemoteCompletedUploadWithClaim func(ctx context.Context, task *DbUploadTask) error
	FinalizeRemoteCompletedUpload          func(ctx context.Context, task *DbUploadTask) error

	ExecuteUpload115                                          func(ctx context.Context, task *DbUploadTask, client *v115open.OpenClient) (Upload115TaskResult, error)
	Upload115Multipart                                        func(ctx context.Context, task *DbUploadTask, client *v115open.OpenClient, session *UploadSession, info Upload115LocalFileInfo) (Upload115TaskResult, error)
	Prepare115UploadSession                                   func(task *DbUploadTask, info Upload115LocalFileInfo) (*UploadSession, error)
	PrepareStrmGenerationAfterUpload                          func(ctx context.Context, task *DbUploadTask) (*StrmGenerationTask, error)
	MarkDirectoryUploadProcessedAfterUploadComplete           func(task *DbUploadTask) error
	MarkDirectoryUploadProcessedAfterStrmWithDB               func(tx *gorm.DB, task *DbUploadTask) error
	EnqueueStrmGenerationAfterUpload                          func(ctx context.Context, task *DbUploadTask) error
	EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed func(ctx context.Context, task *DbUploadTask) error
}

var registeredTransferHooks atomic.Pointer[TransferHooks]

// RegisterTransferHooks 注册由 internal/transfer 实现的传输队列与执行钩子。
func RegisterTransferHooks(hooks TransferHooks) {
	copyHooks := hooks
	registeredTransferHooks.Store(&copyHooks)
}

func getTransferHooks() *TransferHooks {
	return registeredTransferHooks.Load()
}

// RunUpload115Runner 调用当前 115 上传执行器（保留 models 包内测试替身入口），供 internal/transfer 复用。
func RunUpload115Runner(ctx context.Context, task *DbUploadTask, client *v115open.OpenClient) (Upload115TaskResult, error) {
	return currentUpload115Runner.Upload(ctx, task, client)
}

// transferDispatch 仅共用传输的内存名额与生命周期，候选和持久化仍由各队列负责。
type transferDispatch[T any] struct {
	mutex         sync.RWMutex
	numWorkers    int
	active        int
	reserved      map[uint]struct{}
	running       bool
	wantRunning   bool
	suspended     int
	closed        bool
	generation    context.Context
	cancel        context.CancelFunc
	execution     context.Context
	cancelExecute context.CancelFunc
	wake          chan struct{}
	workers       sync.WaitGroup
	schedulers    sync.WaitGroup
	shutdownDone  chan struct{}
	interval      time.Duration
	id            func(T) uint
	candidates    func(context.Context, int, []uint) ([]T, error)
	prepare       func(context.Context) error
	run           func(context.Context, T)
	changed       func(bool)
}

func newTransferDispatch[T any](limit int, interval time.Duration, id func(T) uint,
	candidates func(context.Context, int, []uint) ([]T, error), run func(context.Context, T), changed func(bool),
) *transferDispatch[T] {
	ctx, cancel := context.WithCancel(context.Background())
	return &transferDispatch[T]{
		numWorkers: limit, reserved: make(map[uint]struct{}), execution: ctx, cancelExecute: cancel,
		wake: make(chan struct{}, 1), interval: interval, id: id, candidates: candidates, run: run, changed: changed,
	}
}

func (dispatch *transferDispatch[T]) signal() {
	if dispatch == nil {
		return
	}
	select {
	case dispatch.wake <- struct{}{}:
	default:
	}
}

func maxIdlePollInterval(base time.Duration) time.Duration {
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

// reconcileLocked 只交换准入代次；取消和状态通知由调用方在锁外完成。
func (dispatch *transferDispatch[T]) reconcileLocked() (context.CancelFunc, bool) {
	running := dispatch.wantRunning && dispatch.suspended == 0 && !dispatch.closed
	if running == dispatch.running {
		return nil, false
	}
	dispatch.running = running
	if !running {
		cancel := dispatch.cancel
		dispatch.generation, dispatch.cancel = nil, nil
		return cancel, true
	}
	ctx, cancel := context.WithCancel(dispatch.execution)
	dispatch.generation, dispatch.cancel = ctx, cancel
	dispatch.schedulers.Add(1)
	go dispatch.schedule(ctx)
	return nil, true
}

func (dispatch *transferDispatch[T]) notify(cancel context.CancelFunc, changed bool) {
	if cancel != nil {
		cancel()
	}
	if changed && dispatch.changed != nil {
		dispatch.changed(dispatch.IsRunning())
	}
}

func (dispatch *transferDispatch[T]) Start() {
	dispatch.mutex.Lock()
	dispatch.wantRunning = true
	cancel, changed := dispatch.reconcileLocked()
	dispatch.mutex.Unlock()
	dispatch.notify(cancel, changed)
}

// Stop 只暂停新准入，不等待慢查询，不取消已经接受的传输。
func (dispatch *transferDispatch[T]) Stop() {
	dispatch.mutex.Lock()
	dispatch.wantRunning = false
	cancel, changed := dispatch.reconcileLocked()
	dispatch.mutex.Unlock()
	dispatch.notify(cancel, changed)
}

// Suspend 暂时暂停，最后一份释放只恢复用户仍希望运行的队列。
func (dispatch *transferDispatch[T]) Suspend() func() {
	dispatch.mutex.Lock()
	dispatch.suspended++
	cancel, changed := dispatch.reconcileLocked()
	dispatch.mutex.Unlock()
	dispatch.notify(cancel, changed)
	return sync.OnceFunc(func() {
		dispatch.mutex.Lock()
		dispatch.suspended--
		cancel, changed := dispatch.reconcileLocked()
		dispatch.mutex.Unlock()
		dispatch.notify(cancel, changed)
	})
}

func (dispatch *transferDispatch[T]) UpdateConcurrency(limit int) {
	dispatch.mutex.Lock()
	dispatch.numWorkers = limit
	dispatch.mutex.Unlock()
	dispatch.signal()
}

func (dispatch *transferDispatch[T]) GetConcurrency() int {
	dispatch.mutex.RLock()
	defer dispatch.mutex.RUnlock()
	return dispatch.numWorkers
}

func (dispatch *transferDispatch[T]) IsRunning() bool {
	dispatch.mutex.RLock()
	defer dispatch.mutex.RUnlock()
	return dispatch.running
}

func (dispatch *transferDispatch[T]) schedule(ctx context.Context) {
	defer dispatch.schedulers.Done()
	baseInterval := dispatch.interval
	if baseInterval <= 0 {
		baseInterval = time.Millisecond
	}
	maxIdle := maxIdlePollInterval(baseInterval)
	wait := baseInterval
	idleTicks := 0
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		woken := false
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-dispatch.wake:
			woken = true
		}
		didWork := dispatch.dispatch(ctx)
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

func (dispatch *transferDispatch[T]) dispatch(ctx context.Context) bool {
	dispatch.mutex.RLock()
	if !dispatch.running || dispatch.generation != ctx {
		dispatch.mutex.RUnlock()
		return false
	}
	activeOrReserved := len(dispatch.reserved) > 0 || dispatch.active > 0
	limit := dispatch.numWorkers - len(dispatch.reserved)
	excluded := make([]uint, 0, len(dispatch.reserved))
	for id := range dispatch.reserved {
		excluded = append(excluded, id)
	}
	dispatch.mutex.RUnlock()
	if limit <= 0 {
		return true
	}
	tasks, err := dispatch.candidates(ctx, limit, excluded)
	if err != nil {
		return activeOrReserved // 各领域查询记录错误；下一次轮询可重试。
	}
	dispatched := false
	for _, task := range tasks {
		id := dispatch.id(task)
		dispatch.mutex.Lock()
		_, reserved := dispatch.reserved[id]
		if !dispatch.running || dispatch.generation != ctx || len(dispatch.reserved) >= dispatch.numWorkers {
			dispatch.mutex.Unlock()
			return true
		}
		if reserved {
			dispatch.mutex.Unlock()
			continue
		}
		dispatch.reserved[id] = struct{}{}
		dispatch.workers.Add(1)
		dispatch.mutex.Unlock()
		dispatched = true
		go dispatch.execute(ctx, task, id)
	}
	if dispatched || activeOrReserved {
		return true
	}
	dispatch.mutex.RLock()
	hasActive := len(dispatch.reserved) > 0 || dispatch.active > 0
	dispatch.mutex.RUnlock()
	return hasActive
}

func (dispatch *transferDispatch[T]) execute(ctx context.Context, task T, id uint) {
	accepted := false
	defer func() {
		dispatch.mutex.Lock()
		delete(dispatch.reserved, id)
		if accepted {
			dispatch.active--
		}
		dispatch.mutex.Unlock()
		dispatch.workers.Done()
		dispatch.signal()
	}()
	if dispatch.prepare != nil {
		if err := dispatch.prepare(ctx); err != nil {
			return
		}
	}
	dispatch.mutex.Lock()
	// 预留或限速等待不等于在途；这里按最新上限接受执行。
	if !dispatch.running || dispatch.generation != ctx || ctx.Err() != nil || dispatch.active >= dispatch.numWorkers {
		dispatch.mutex.Unlock()
		return
	}
	dispatch.active++
	accepted = true
	dispatch.mutex.Unlock()
	dispatch.run(dispatch.execution, task)
}

// Shutdown 终止准入、取消真实执行，并等待查询、准备及完整收尾；超时不会伪报退出。
func (dispatch *transferDispatch[T]) Shutdown(ctx context.Context) error {
	dispatch.mutex.Lock()
	first := !dispatch.closed
	dispatch.closed = true
	cancel, changed := dispatch.reconcileLocked()
	if first {
		dispatch.shutdownDone = make(chan struct{})
	}
	done := dispatch.shutdownDone
	dispatch.mutex.Unlock()
	dispatch.notify(cancel, changed)
	if first {
		dispatch.cancelExecute()
		go func() {
			dispatch.schedulers.Wait()
			dispatch.workers.Wait()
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
