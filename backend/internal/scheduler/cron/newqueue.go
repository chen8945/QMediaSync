package synccron

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
	"qmediasync/internal/scrape"
	syncstrm "qmediasync/internal/strm/sync"
)

type SyncTaskType string

const (
	SyncTaskTypeStrm   SyncTaskType = "strm_sync"
	SyncTaskTypeScrape SyncTaskType = "scrape_organize"
)

func (t SyncTaskType) DisplayName() string {
	switch t {
	case SyncTaskTypeStrm:
		return "STRM 同步"
	case SyncTaskTypeScrape:
		return "刮削整理"
	default:
		return string(t)
	}
}

func logInfo(format string, args ...any) {
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof(format, args...)
	}
}

func logError(format string, args ...any) {
	if helpers.AppLogger != nil {
		helpers.AppLogger.Errorf(format, args...)
	}
}

func tryBroadcastStrmTaskQueued(task *NewSyncTask) {
	if task == nil || task.TaskType != SyncTaskTypeStrm || task.ID == 0 {
		return
	}
	realtime.TryBroadcastEvent(realtime.EventStrmSyncTaskQueued, map[string]any{
		"sync_path_id": task.ID,
		"is_running":   TaskStatusWaiting,
		"task_type":    string(task.TaskType),
	})
}

var strmTaskQueuedBroadcaster = tryBroadcastStrmTaskQueued

const (
	QueueStatusRunning = "running"
	QueueStatusPaused  = "paused"
	QueueStatusStopped = "stopped"
)

const (
	TaskStatusNone    = 0
	TaskStatusWaiting = 1
	TaskStatusRunning = 2
)

// ErrTaskAlreadyExists 表示同一任务已在等待或运行。
var ErrTaskAlreadyExists = errors.New("任务已存在")

// TaskOutcome 是本次内存任务的真实终结结果。
type TaskOutcome string

const (
	TaskSucceeded  TaskOutcome = "succeeded"
	TaskFailed     TaskOutcome = "failed"
	TaskPartial    TaskOutcome = "partial"
	TaskIncomplete TaskOutcome = "incomplete"
	TaskCancelled  TaskOutcome = "cancelled"
)

type NewSyncTask struct {
	ID           uint
	TaskType     SyncTaskType
	SourcePath   string
	SourcePathId string
	TargetPath   string
	IsFile       bool
	SourceType   models.SourceType
	AccountId    uint
	// ForceFull 要求此目录执行全量同步；队列执行任务时才将该意图写入目录状态。
	ForceFull bool
	// OnComplete 只登记小型结果，不得执行 SQL、网络或阻塞发送。
	OnComplete func(TaskOutcome)
	completion *taskCompletion
}

type taskCompletion struct {
	once       sync.Once
	cancelled  atomic.Bool
	cancelCh   chan struct{}
	queuedDone chan struct{}
	closeOnce  sync.Once
}

func (t *NewSyncTask) cancelSignal() <-chan struct{} {
	if t == nil || t.completion == nil {
		return nil
	}
	return t.completion.cancelCh
}

func (t *NewSyncTask) isCancelled() bool { return t.completion != nil && t.completion.cancelled.Load() }
func (t *NewSyncTask) cancel() {
	if t.completion != nil {
		t.completion.cancelled.Store(true)
		t.completion.closeOnce.Do(func() {
			if t.completion.cancelCh != nil {
				close(t.completion.cancelCh)
			}
		})
	}
}
func (t *NewSyncTask) complete(result TaskOutcome) {
	if t.completion == nil {
		return
	}
	t.completion.once.Do(func() {
		if t.OnComplete != nil {
			t.OnComplete(result)
		}
	})
}

func (t *NewSyncTask) Key() string {
	if t.ID > 0 {
		return fmt.Sprintf("%d-%s", t.ID, string(t.TaskType))
	}
	if t.AccountId > 0 {
		return fmt.Sprintf("%d:%s-%s", t.AccountId, t.SourcePathId, string(t.TaskType))
	}
	return fmt.Sprintf("%s-%s", t.SourcePathId, string(t.TaskType))
}

var newScrapeWorker = scrape.NewScrape

type NewSyncQueuePerType struct {
	sourceType       models.SourceType
	taskChan         chan *NewSyncTask
	waitingQueue     map[string]*NewSyncTask
	channelQueued    map[*NewSyncTask]struct{}
	currentTask      *NewSyncTask
	status           string
	resumeCh         chan struct{}
	mutex            sync.RWMutex
	processorStartMu sync.Mutex
	ctx              context.Context
	cancelFunc       context.CancelFunc
	processorDone    chan struct{}
	runningFlag      atomic.Int32
	scrapeInstance   *scrape.Scrape
	strmSync         *syncstrm.SyncStrm
	onTaskEnd        func(string)
	execSem          chan struct{}
	testExecute      func(*NewSyncTask) TaskOutcome
}

func NewQueuePerType(sourceType models.SourceType) *NewSyncQueuePerType {
	ctx, cancel := context.WithCancel(context.Background())
	return &NewSyncQueuePerType{
		sourceType:    sourceType,
		taskChan:      make(chan *NewSyncTask, 50),
		waitingQueue:  make(map[string]*NewSyncTask),
		channelQueued: make(map[*NewSyncTask]struct{}),
		status:        QueueStatusRunning,
		ctx:           ctx,
		cancelFunc:    cancel,
	}
}

func (q *NewSyncQueuePerType) isTaskExists(task *NewSyncTask) bool {
	q.mutex.RLock()
	defer q.mutex.RUnlock()

	key := task.Key()
	if _, exists := q.waitingQueue[key]; exists {
		return true
	}

	if q.currentTask != nil && q.currentTask.Key() == key {
		return true
	}

	return false
}

func (q *NewSyncQueuePerType) AddTask(task *NewSyncTask) error {
	accepted := false
	defer func() {
		if accepted {
			logInfo("任务已加入队列：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)
		}
	}()
	q.processorStartMu.Lock()
	defer q.processorStartMu.Unlock()

	q.mutex.Lock()

	if q.status == QueueStatusStopped {
		q.mutex.Unlock()
		return fmt.Errorf("任务队列已停止")
	}

	if q.isTaskExistsUnsafe(task) {
		q.mutex.Unlock()
		return fmt.Errorf("%w：类型=%s，ID=%d", ErrTaskAlreadyExists, task.TaskType.DisplayName(), task.ID)
	}

	if len(q.waitingQueue) >= cap(q.taskChan) {
		q.mutex.Unlock()
		return fmt.Errorf("任务队列已满：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)
	}

	task.completion = &taskCompletion{cancelCh: make(chan struct{})}
	shouldBroadcastQueued := task.TaskType == SyncTaskTypeStrm && task.ID > 0
	if shouldBroadcastQueued {
		task.completion.queuedDone = make(chan struct{})
	}
	q.waitingQueue[task.Key()] = task
	shouldStartProcessor := false

	if q.status == QueueStatusRunning {
		if len(q.taskChan) >= cap(q.taskChan) {
			delete(q.waitingQueue, task.Key())
			q.mutex.Unlock()
			return fmt.Errorf("任务队列已满：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)
		}
		if q.channelQueued == nil {
			q.channelQueued = make(map[*NewSyncTask]struct{})
		}
		select {
		case q.taskChan <- task:
			q.channelQueued[task] = struct{}{}
			shouldStartProcessor = true
		default:
			delete(q.waitingQueue, task.Key())
			q.mutex.Unlock()
			return fmt.Errorf("任务队列已满：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)
		}
	}

	q.mutex.Unlock()

	if shouldBroadcastQueued {
		func() {
			defer close(task.completion.queuedDone)
			strmTaskQueuedBroadcaster(task)
		}()
	}

	if shouldStartProcessor {
		q.mutex.Lock()
		q.startProcessorIfNotRunningUnsafe()
		q.mutex.Unlock()
	}

	accepted = true
	return nil
}

func (q *NewSyncQueuePerType) isTaskExistsUnsafe(task *NewSyncTask) bool {
	key := task.Key()
	if _, exists := q.waitingQueue[key]; exists {
		return true
	}

	if q.currentTask != nil && q.currentTask.Key() == key {
		return true
	}

	return false
}

func (q *NewSyncQueuePerType) startProcessorIfNotRunningUnsafe() {
	if q.status != QueueStatusStopped && q.runningFlag.CompareAndSwap(0, 1) {
		q.processorDone = make(chan struct{})
		go q.process()
	}
}

func (q *NewSyncQueuePerType) StartProcessor() {
	q.processorStartMu.Lock()
	defer q.processorStartMu.Unlock()

	q.mutex.Lock()
	defer q.mutex.Unlock()
	q.startProcessorIfNotRunningUnsafe()
}

func (q *NewSyncQueuePerType) process() {
	logInfo("队列处理协程已启动：SourceType=%s", q.sourceType)
	defer func() { q.runningFlag.Store(0); close(q.processorDone) }()

	for {
		select {
		case <-q.ctx.Done():
			logInfo("队列处理协程已停止：SourceType=%s", q.sourceType)
			return

		case task, ok := <-q.taskChan:
			if !ok {
				logInfo("任务通道已关闭：SourceType=%s", q.sourceType)
				return
			}
			q.runQueuedTask(task)
		}
	}
}

func (q *NewSyncQueuePerType) runQueuedTask(task *NewSyncTask) {
	semAcquired := false
	defer func() {
		if semAcquired {
			<-q.execSem
		}
	}()

	for {
		q.mutex.Lock()
		if queued := q.waitingQueue[task.Key()]; queued != task || task.isCancelled() {
			delete(q.channelQueued, task)
			q.pumpWaitingTasksUnsafe()
			q.mutex.Unlock()
			logInfo("任务已被取消，跳过处理：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)
			return
		}
		if q.status == QueueStatusPaused {
			resumeCh := q.resumeCh
			if resumeCh == nil {
				resumeCh = make(chan struct{})
				q.resumeCh = resumeCh
			}
			q.mutex.Unlock()
			select {
			case <-q.ctx.Done():
				return
			case <-task.cancelSignal():
				q.mutex.Lock()
				delete(q.channelQueued, task)
				q.pumpWaitingTasksUnsafe()
				q.mutex.Unlock()
				logInfo("任务已被取消，跳过处理：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)
				return
			case <-resumeCh:
				continue
			}
		}
		q.mutex.Unlock()

		if q.execSem != nil && !semAcquired {
			select {
			case <-q.ctx.Done():
				return
			case <-task.cancelSignal():
				q.mutex.Lock()
				delete(q.channelQueued, task)
				q.pumpWaitingTasksUnsafe()
				q.mutex.Unlock()
				logInfo("任务已被取消，跳过处理：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)
				return
			case q.execSem <- struct{}{}:
				semAcquired = true
			}
		}

		q.mutex.Lock()
		if queued := q.waitingQueue[task.Key()]; queued != task || task.isCancelled() {
			delete(q.channelQueued, task)
			q.pumpWaitingTasksUnsafe()
			q.mutex.Unlock()
			logInfo("任务已被取消，跳过处理：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)
			return
		}
		if q.status == QueueStatusPaused {
			q.mutex.Unlock()
			if semAcquired {
				<-q.execSem
				semAcquired = false
			}
			continue
		}
		if task.completion == nil {
			task.completion = &taskCompletion{cancelCh: make(chan struct{})}
		}
		q.currentTask = task
		delete(q.waitingQueue, task.Key())
		delete(q.channelQueued, task)
		q.pumpWaitingTasksUnsafe()
		q.mutex.Unlock()
		break
	}

	if task.completion != nil && task.completion.queuedDone != nil {
		select {
		case <-task.completion.queuedDone:
		case <-q.ctx.Done():
		}
	}

	logInfo("开始处理任务：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)

	q.executeTask(task)

	q.mutex.Lock()
	q.currentTask = nil
	q.pumpWaitingTasksUnsafe()
	q.mutex.Unlock()
	if semAcquired {
		<-q.execSem
		semAcquired = false
	}
	if q.onTaskEnd != nil {
		q.onTaskEnd(task.Key())
	}

	logInfo("任务处理完成：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)
}

func (q *NewSyncQueuePerType) executeTask(task *NewSyncTask) {
	result := TaskFailed
	defer func() { task.complete(result) }()
	if task.isCancelled() || q.ctx.Err() != nil {
		result = TaskCancelled
		return
	}
	defer func() {
		if r := recover(); r != nil {
			stack := make([]byte, 4096)
			length := runtime.Stack(stack, false)
			stackStr := string(stack[:length])
			logError("任务执行异常：类型=%s，ID=%d，错误=%v\n堆栈信息：\n%s", task.TaskType.DisplayName(), task.ID, r, stackStr)
		}
	}()

	if q.testExecute != nil {
		result = q.testExecute(task)
		return
	}

	switch task.TaskType {
	case SyncTaskTypeStrm:
		result = q.executeStrmSync(task)
	case SyncTaskTypeScrape:
		result = q.executeScrape(task)
	}
}

func (q *NewSyncQueuePerType) executeStrmSync(task *NewSyncTask) (result TaskOutcome) {
	result = TaskFailed
	var worker *syncstrm.SyncStrm
	if task.ID == 0 {
		// 手动同步
		account, err := models.GetAccountById(task.AccountId)
		if err != nil {
			logError("获取账号失败，ID=%d，错误=%v", task.AccountId, err)
			return
		}
		worker = syncstrm.NewSyncStrmByPath(account, task.SourcePath, task.SourcePathId, task.TargetPath, task.IsFile)
		if worker == nil {
			logError("创建同步任务失败")
			return
		}
	} else {
		syncPath := models.GetSyncPathById(task.ID)
		if syncPath == nil {
			logError("获取同步目录失败，ID=%d", task.ID)
			return
		}

		if syncPath.SourceType != q.sourceType {
			logError("同步目录类型不匹配：预期=%s，实际=%s", q.sourceType, syncPath.SourceType)
			return
		}

		logInfo("开始执行 STRM 同步任务：ID=%d", task.ID)
		worker = syncstrm.NewSyncStrmFromSyncPath(syncPath)
		if worker == nil {
			logError("创建同步任务失败")
			return
		}
	}

	worker.ForceFullSync = task.ForceFull
	q.mutex.Lock()
	q.strmSync = worker
	cancelled := task.isCancelled() || q.ctx.Err() != nil
	q.mutex.Unlock()
	if cancelled {
		worker.Cancel()
	}
	// 触发 STRM 同步任务开始事件
	startPayload := map[string]any{
		"task_id": task.ID,
	}
	if worker != nil && worker.Sync != nil {
		startPayload["sync_id"] = worker.Sync.ID
		startPayload["sync_path_id"] = worker.Sync.SyncPathId
		startPayload["log_path"] = models.SyncLogRelativePath(worker.Sync.ID)
	}
	realtime.BroadcastEvent(realtime.EventStrmSyncTaskStart, startPayload)

	defer func() {
		q.mutex.Lock()
		q.strmSync = nil
		q.mutex.Unlock()
	}()
	startErr := worker.Start()
	if task.isCancelled() {
		result = TaskCancelled
	}
	if worker.Sync != nil {
		switch worker.Sync.Status {
		case models.SyncStatusCompleted:
			result = TaskSucceeded
		case models.SyncStatusPartial:
			result = TaskPartial
		case models.SyncStatusIncomplete:
			result = TaskIncomplete
		case models.SyncStatusCancelled:
			result = TaskCancelled
		case models.SyncStatusFailed:
			result = TaskFailed
		}
	}
	if startErr == nil {
		logInfo("STRM 同步任务执行成功：ID=%d", task.ID)
		// 触发 STRM 同步任务完成事件
		completePayload := map[string]any{
			"task_id": task.ID,
			"success": true,
		}
		if worker != nil && worker.Sync != nil {
			completePayload["status"] = worker.Sync.Status
			completePayload["scan_result"] = worker.Sync.ScanSummary
			completePayload["sync_id"] = worker.Sync.ID
			completePayload["sync_path_id"] = worker.Sync.SyncPathId
			completePayload["log_path"] = models.SyncLogRelativePath(worker.Sync.ID)
		}
		realtime.BroadcastEvent(realtime.EventStrmSyncTaskComplete, completePayload)
	} else {
		var secrets []string
		// 执行实例由当前处理器持有，取消只发送信号。
		if strmSync := worker; strmSync != nil && strmSync.Account != nil {
			secrets = []string{strmSync.Account.Token, strmSync.Account.RefreshToken, strmSync.Account.Password}
		}
		safeErr := helpers.SafeLogError(startErr, secrets...)
		logError("STRM 同步任务执行失败：ID=%d，原因=%q，错误类型=%T", task.ID, safeErr, startErr)
		// 触发 STRM 同步任务完成事件（失败）
		completePayload := map[string]any{
			"task_id": task.ID,
			"success": false,
			"error":   safeErr,
		}
		if worker != nil && worker.Sync != nil {
			completePayload["status"] = worker.Sync.Status
			completePayload["scan_result"] = worker.Sync.ScanSummary
			completePayload["sync_id"] = worker.Sync.ID
			completePayload["sync_path_id"] = worker.Sync.SyncPathId
			completePayload["log_path"] = models.SyncLogRelativePath(worker.Sync.ID)
		}
		realtime.BroadcastEvent(realtime.EventStrmSyncTaskComplete, completePayload)
	}
	return result
}

func (q *NewSyncQueuePerType) executeScrape(task *NewSyncTask) (result TaskOutcome) {
	result = TaskFailed
	scrapePath := models.GetScrapePathByID(task.ID)
	if scrapePath == nil {
		logError("获取刮削目录失败，ID=%d", task.ID)
		return
	}

	if scrapePath.SourceType != q.sourceType {
		logError("刮削目录类型不匹配：预期=%s，实际=%s", q.sourceType, scrapePath.SourceType)
		return
	}

	logInfo("开始执行刮削任务：ID=%d", task.ID)

	worker := newScrapeWorker(scrapePath)
	if worker == nil {
		logError("创建刮削任务失败")
		return
	}
	q.mutex.Lock()
	cancelled := task.isCancelled() || q.ctx.Err() != nil
	if !cancelled {
		q.scrapeInstance = worker
	}
	q.mutex.Unlock()
	if cancelled {
		worker.Cancel()
		return TaskCancelled
	}
	defer func() {
		q.mutex.Lock()
		q.scrapeInstance = nil
		q.mutex.Unlock()
	}()

	// 触发刮削任务开始事件
	realtime.BroadcastEvent(realtime.EventScraperTaskStart, map[string]any{
		"task_id":   task.ID,
		"path_name": scrapePath.SourcePath,
	})

	if success := worker.Start(); success {
		result = TaskSucceeded
		logInfo("刮削任务执行成功：ID=%d", task.ID)
		// 触发刮削任务完成事件
		realtime.BroadcastEvent(realtime.EventScraperTaskComplete, map[string]any{
			"task_id":   task.ID,
			"path_name": scrapePath.SourcePath,
			"success":   true,
		})
	} else {
		if task.isCancelled() {
			result = TaskCancelled
		}
		logError("刮削任务执行失败：ID=%d", task.ID)
		// 触发刮削任务完成事件（失败）
		realtime.BroadcastEvent(realtime.EventScraperTaskComplete, map[string]any{
			"task_id":   task.ID,
			"path_name": scrapePath.SourcePath,
			"success":   false,
		})
	}
	return result
}

func (q *NewSyncQueuePerType) CancelTask(id uint, taskType SyncTaskType) error {
	if id == 0 {
		return q.CancelManualTask(taskType)
	}
	q.mutex.Lock()
	key := fmt.Sprintf("%d-%s", id, string(taskType))
	if task := q.waitingQueue[key]; task != nil {
		delete(q.waitingQueue, key)
		if task.completion == nil {
			task.completion = &taskCompletion{}
		}
		task.cancel()
		q.mutex.Unlock()
		task.complete(TaskCancelled)
		if q.onTaskEnd != nil {
			q.onTaskEnd(key)
		}
		return nil
	}
	if task := q.currentTask; task != nil && task.Key() == key {
		if task.completion == nil {
			task.completion = &taskCompletion{}
		}
		task.cancel()
		strm, scraper := q.strmSync, q.scrapeInstance
		q.mutex.Unlock()
		if strm != nil {
			strm.Cancel()
		}
		if scraper != nil {
			scraper.Cancel()
		}
		return nil
	}
	q.mutex.Unlock()
	return fmt.Errorf("任务未找到：类型=%s，ID=%d", taskType.DisplayName(), id)
}

// CancelTaskByKey 按任务 key 取消等待中或正在运行的任务。
func (q *NewSyncQueuePerType) CancelTaskByKey(key string) error {
	if key == "" {
		return fmt.Errorf("任务 key 不能为空")
	}
	q.mutex.Lock()
	if task := q.waitingQueue[key]; task != nil {
		delete(q.waitingQueue, key)
		if task.completion == nil {
			task.completion = &taskCompletion{}
		}
		task.cancel()
		q.mutex.Unlock()
		task.complete(TaskCancelled)
		if q.onTaskEnd != nil {
			q.onTaskEnd(key)
		}
		return nil
	}
	if task := q.currentTask; task != nil && task.Key() == key {
		if task.completion == nil {
			task.completion = &taskCompletion{}
		}
		task.cancel()
		strm, scraper := q.strmSync, q.scrapeInstance
		q.mutex.Unlock()
		if strm != nil {
			strm.Cancel()
		}
		if scraper != nil {
			scraper.Cancel()
		}
		return nil
	}
	q.mutex.Unlock()
	return fmt.Errorf("任务未找到：key=%s", key)
}

// CancelManualTask 取消指定类型的所有 ID 为 0 的等待中或运行中手动任务。
func (q *NewSyncQueuePerType) CancelManualTask(taskType SyncTaskType) error {
	q.mutex.Lock()
	var waiting []*NewSyncTask
	for key, task := range q.waitingQueue {
		if task != nil && task.ID == 0 && task.TaskType == taskType {
			delete(q.waitingQueue, key)
			if task.completion == nil {
				task.completion = &taskCompletion{}
			}
			task.cancel()
			waiting = append(waiting, task)
		}
	}
	var (
		running *NewSyncTask
		strm    *syncstrm.SyncStrm
		scraper *scrape.Scrape
	)
	if q.currentTask != nil && q.currentTask.ID == 0 && q.currentTask.TaskType == taskType {
		running = q.currentTask
		if running.completion == nil {
			running.completion = &taskCompletion{}
		}
		running.cancel()
		strm, scraper = q.strmSync, q.scrapeInstance
	}
	q.mutex.Unlock()

	for _, task := range waiting {
		task.complete(TaskCancelled)
		if q.onTaskEnd != nil {
			q.onTaskEnd(task.Key())
		}
	}
	if running != nil {
		if strm != nil {
			strm.Cancel()
		}
		if scraper != nil {
			scraper.Cancel()
		}
	}
	if len(waiting) == 0 && running == nil {
		return fmt.Errorf("任务未找到：类型=%s，ID=0", taskType.DisplayName())
	}
	return nil
}

func (q *NewSyncQueuePerType) CheckTaskStatus(id uint, taskType SyncTaskType) int {
	q.mutex.RLock()
	defer q.mutex.RUnlock()

	key := fmt.Sprintf("%d-%s", id, string(taskType))

	if _, exists := q.waitingQueue[key]; exists {
		return TaskStatusWaiting
	}

	if q.currentTask != nil && q.currentTask.Key() == key {
		return TaskStatusRunning
	}

	return TaskStatusNone
}

// CheckTaskStatusByKey 按任务 key 查询等待或运行状态。
func (q *NewSyncQueuePerType) CheckTaskStatusByKey(key string) int {
	if key == "" {
		return TaskStatusNone
	}
	q.mutex.RLock()
	defer q.mutex.RUnlock()

	if _, exists := q.waitingQueue[key]; exists {
		return TaskStatusWaiting
	}

	if q.currentTask != nil && q.currentTask.Key() == key {
		return TaskStatusRunning
	}

	return TaskStatusNone
}

func (q *NewSyncQueuePerType) Pause() {
	q.mutex.Lock()
	if q.status != QueueStatusRunning {
		q.mutex.Unlock()
		return
	}
	q.status = QueueStatusPaused
	if q.resumeCh == nil {
		q.resumeCh = make(chan struct{})
	}
	q.mutex.Unlock()
	logInfo("暂停队列：SourceType=%s", q.sourceType)
}

func (q *NewSyncQueuePerType) Resume() {
	q.processorStartMu.Lock()
	q.mutex.Lock()
	if q.status != QueueStatusPaused {
		q.mutex.Unlock()
		q.processorStartMu.Unlock()
		return
	}
	q.status = QueueStatusRunning
	if q.resumeCh != nil {
		close(q.resumeCh)
		q.resumeCh = nil
	}
	taskCount := q.pumpWaitingTasksUnsafe()
	if len(q.waitingQueue) > 0 {
		q.startProcessorIfNotRunningUnsafe()
	}
	q.mutex.Unlock()
	q.processorStartMu.Unlock()
	logInfo("恢复队列：SourceType=%s，已重新交付 %d 个任务", q.sourceType, taskCount)
}

// pumpWaitingTasksUnsafe 将 waitingQueue 中尚未投递到 taskChan 的任务补投到通道；调用方必须持有 q.mutex 写锁。
func (q *NewSyncQueuePerType) pumpWaitingTasksUnsafe() int {
	if q.status != QueueStatusRunning || len(q.waitingQueue) == 0 {
		return 0
	}
	if q.channelQueued == nil {
		q.channelQueued = make(map[*NewSyncTask]struct{})
	}
	pumped := 0
	for _, task := range q.waitingQueue {
		if task == nil || task.isCancelled() {
			continue
		}
		if _, alreadyQueued := q.channelQueued[task]; alreadyQueued {
			continue
		}
		select {
		case q.taskChan <- task:
			q.channelQueued[task] = struct{}{}
			pumped++
		default:
			return pumped
		}
	}
	return pumped
}

func (q *NewSyncQueuePerType) GetStatus() map[string]any {
	q.mutex.RLock()
	defer q.mutex.RUnlock()

	currentTaskID := uint(0)
	currentTaskType := ""
	if q.currentTask != nil {
		currentTaskID = q.currentTask.ID
		currentTaskType = string(q.currentTask.TaskType)
	}

	return map[string]any{
		"source_type":       q.sourceType,
		"status":            q.status,
		"waiting_count":     len(q.waitingQueue),
		"current_task_id":   currentTaskID,
		"current_task_type": currentTaskType,
		"is_running":        q.runningFlag.Load() == 1,
	}
}

func (q *NewSyncQueuePerType) Stop() {
	q.processorStartMu.Lock()
	q.mutex.Lock()
	q.cancelFunc()
	q.status = QueueStatusStopped
	if q.resumeCh != nil {
		close(q.resumeCh)
		q.resumeCh = nil
	}
	pending := q.waitingQueue
	q.waitingQueue = make(map[string]*NewSyncTask)
	clear(q.channelQueued)
	if q.currentTask != nil {
		q.currentTask.cancel()
	}
	strm, scraper := q.strmSync, q.scrapeInstance
	q.mutex.Unlock()
	q.processorStartMu.Unlock()
	if strm != nil {
		strm.Cancel()
	}
	if scraper != nil {
		scraper.Cancel()
	}
	for _, task := range pending {
		task.cancel()
		task.complete(TaskCancelled)
		if q.onTaskEnd != nil {
			q.onTaskEnd(task.Key())
		}
	}
}

const defaultMaxConcurrentSyncTasks = 4

type accountQueueKey struct {
	sourceType models.SourceType
	accountID  uint
}

type NewSyncQueueManager struct {
	queues            map[models.SourceType]*NewSyncQueuePerType
	accountQueues     map[accountQueueKey]*NewSyncQueuePerType
	taskRoutes        map[string]models.SourceType
	accountTaskRoutes map[string]accountQueueKey
	execSem           chan struct{}
	testExecute       func(*NewSyncTask) TaskOutcome
	paused            bool
	mutex             sync.RWMutex
	stopped           bool
}

var GlobalNewSyncQueueManager *NewSyncQueueManager

func InitNewSyncQueueManager() *NewSyncQueueManager {
	if GlobalNewSyncQueueManager != nil {
		return GlobalNewSyncQueueManager
	}

	GlobalNewSyncQueueManager = &NewSyncQueueManager{
		queues:            make(map[models.SourceType]*NewSyncQueuePerType),
		accountQueues:     make(map[accountQueueKey]*NewSyncQueuePerType),
		taskRoutes:        make(map[string]models.SourceType),
		accountTaskRoutes: make(map[string]accountQueueKey),
		execSem:           make(chan struct{}, defaultMaxConcurrentSyncTasks),
	}
	models.PauseSyncQueuesFunc = func() {
		PauseAllNewSyncQueues()
	}
	models.ResumeSyncQueuesFunc = func() {
		ResumeAllNewSyncQueues()
	}
	models.IsStrmSyncTaskActiveFunc = func(syncPathId uint) bool {
		status := CheckNewTaskStatus(syncPathId, SyncTaskTypeStrm)
		return status == TaskStatusWaiting || status == TaskStatusRunning
	}
	return GlobalNewSyncQueueManager
}

func (m *NewSyncQueueManager) ensureExecSemLocked() chan struct{} {
	if m.execSem == nil {
		m.execSem = make(chan struct{}, defaultMaxConcurrentSyncTasks)
	}
	return m.execSem
}

func (m *NewSyncQueueManager) getQueue(sourceType models.SourceType) *NewSyncQueuePerType {
	m.mutex.RLock()
	queue, exists := m.queues[sourceType]
	stopped := m.stopped
	m.mutex.RUnlock()
	if stopped {
		return nil
	}
	if exists {
		return queue
	}
	m.mutex.Lock()
	if m.stopped {
		m.mutex.Unlock()
		return nil
	}
	if m.queues == nil {
		m.queues = make(map[models.SourceType]*NewSyncQueuePerType)
	}
	if queue, exists := m.queues[sourceType]; exists {
		m.mutex.Unlock()
		return queue
	}
	queue = NewQueuePerType(sourceType)
	queue.execSem = m.ensureExecSemLocked()
	queue.testExecute = m.testExecute
	if m.paused {
		queue.status = QueueStatusPaused
		queue.resumeCh = make(chan struct{})
	}
	queue.onTaskEnd = func(key string) {
		m.removeTaskRoute(key, sourceType)
	}
	m.queues[sourceType] = queue
	m.mutex.Unlock()
	logInfo("创建新队列：SourceType=%s", sourceType)
	return queue
}

// getQueueForAccount 按 (SourceType, AccountId) 获取串行队列，实现同来源跨账号并发执行。
func (m *NewSyncQueueManager) getQueueForAccount(sourceType models.SourceType, accountID uint) *NewSyncQueuePerType {
	if accountID == 0 {
		return m.getQueue(sourceType)
	}
	ak := accountQueueKey{sourceType: sourceType, accountID: accountID}
	m.mutex.RLock()
	queue, exists := m.accountQueues[ak]
	stopped := m.stopped
	m.mutex.RUnlock()
	if stopped {
		return nil
	}
	if exists {
		return queue
	}
	m.mutex.Lock()
	if m.stopped {
		m.mutex.Unlock()
		return nil
	}
	if m.accountQueues == nil {
		m.accountQueues = make(map[accountQueueKey]*NewSyncQueuePerType)
	}
	if queue, exists := m.accountQueues[ak]; exists {
		m.mutex.Unlock()
		return queue
	}
	queue = NewQueuePerType(sourceType)
	queue.execSem = m.ensureExecSemLocked()
	queue.testExecute = m.testExecute
	if m.paused {
		queue.status = QueueStatusPaused
		queue.resumeCh = make(chan struct{})
	}
	queue.onTaskEnd = func(key string) {
		m.removeAccountTaskRoute(key, sourceType, accountID)
	}
	m.accountQueues[ak] = queue
	m.mutex.Unlock()
	logInfo("创建新账号队列：SourceType=%s，AccountID=%d", sourceType, accountID)
	return queue
}

func (m *NewSyncQueueManager) removeTaskRoute(key string, sourceType models.SourceType) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if m.taskRoutes == nil {
		return
	}
	if routed, ok := m.taskRoutes[key]; ok && routed == sourceType {
		if q := m.queues[sourceType]; q == nil || q.CheckTaskStatusByKey(key) == TaskStatusNone {
			if ak, hasAk := m.accountTaskRoutes[key]; hasAk {
				if aq := m.accountQueues[ak]; aq != nil && aq.CheckTaskStatusByKey(key) != TaskStatusNone {
					return
				}
			}
			delete(m.taskRoutes, key)
		}
	}
}

func (m *NewSyncQueueManager) removeAccountTaskRoute(key string, sourceType models.SourceType, accountID uint) {
	ak := accountQueueKey{sourceType: sourceType, accountID: accountID}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if q := m.accountQueues[ak]; q == nil || q.CheckTaskStatusByKey(key) == TaskStatusNone {
		if routedAk, ok := m.accountTaskRoutes[key]; ok && routedAk == ak {
			delete(m.accountTaskRoutes, key)
		}
		if routed, ok := m.taskRoutes[key]; ok && routed == sourceType {
			if sq := m.queues[sourceType]; sq == nil || sq.CheckTaskStatusByKey(key) == TaskStatusNone {
				delete(m.taskRoutes, key)
			}
		}
	}
}

func (m *NewSyncQueueManager) AddSyncTask(task *NewSyncTask) error {
	if task == nil {
		return fmt.Errorf("任务不能为空")
	}
	queue := m.getQueueForAccount(task.SourceType, task.AccountId)
	if queue == nil {
		return fmt.Errorf("任务队列已停止")
	}

	if err := queue.AddTask(task); err != nil {
		return err
	}

	key := task.Key()
	m.mutex.Lock()
	if queue.CheckTaskStatusByKey(key) != TaskStatusNone {
		if m.taskRoutes == nil {
			m.taskRoutes = make(map[string]models.SourceType)
		}
		m.taskRoutes[key] = task.SourceType
		if task.AccountId > 0 {
			if m.accountTaskRoutes == nil {
				m.accountTaskRoutes = make(map[string]accountQueueKey)
			}
			m.accountTaskRoutes[key] = accountQueueKey{sourceType: task.SourceType, accountID: task.AccountId}
		}
	}
	m.mutex.Unlock()

	return nil
}

func (m *NewSyncQueueManager) CancelTask(id uint, taskType SyncTaskType) error {
	if id == 0 {
		return m.CancelManualTask(taskType)
	}
	var sourceType models.SourceType
	var accountID uint
	key := fmt.Sprintf("%d-%s", id, string(taskType))

	m.mutex.RLock()
	ak, hasAk := m.accountTaskRoutes[key]
	routedSource, routed := m.taskRoutes[key]
	var routedQueue *NewSyncQueuePerType
	if hasAk {
		routedQueue = m.accountQueues[ak]
	} else if routed {
		routedQueue = m.queues[routedSource]
	}
	m.mutex.RUnlock()

	if routedQueue != nil {
		if err := routedQueue.CancelTask(id, taskType); err == nil {
			return nil
		}
	}
	if routed {
		sourceType = routedSource
	} else {
		switch taskType {
		case SyncTaskTypeStrm:
			syncPath := models.GetSyncPathById(id)
			if syncPath == nil {
				return fmt.Errorf("获取同步目录失败：ID=%d", id)
			}
			sourceType = syncPath.SourceType
			accountID = syncPath.AccountId

		case SyncTaskTypeScrape:
			scrapePath := models.GetScrapePathByID(id)
			if scrapePath == nil {
				return fmt.Errorf("获取刮削目录失败：ID=%d", id)
			}
			sourceType = scrapePath.SourceType
			accountID = scrapePath.AccountId

		default:
			return fmt.Errorf("未知的任务类型：%s", taskType.DisplayName())
		}
	}

	if accountID > 0 {
		if queue := m.getQueueForAccount(sourceType, accountID); queue != nil {
			if err := queue.CancelTask(id, taskType); err == nil {
				return nil
			}
		}
	}
	queue := m.getQueue(sourceType)
	if queue == nil {
		return fmt.Errorf("任务队列已停止")
	}
	return queue.CancelTask(id, taskType)
}

// CancelTaskByKey 按任务 key 路由到对应队列并取消等待或运行中的任务。
func (m *NewSyncQueueManager) CancelTaskByKey(key string) error {
	if key == "" {
		return fmt.Errorf("任务 key 不能为空")
	}
	m.mutex.RLock()
	if m.stopped {
		m.mutex.RUnlock()
		return fmt.Errorf("任务队列已停止")
	}
	ak, hasAk := m.accountTaskRoutes[key]
	sourceType, routed := m.taskRoutes[key]
	var routedQueue *NewSyncQueuePerType
	if hasAk {
		routedQueue = m.accountQueues[ak]
	} else if routed {
		routedQueue = m.queues[sourceType]
	}
	m.mutex.RUnlock()

	if routedQueue != nil {
		if err := routedQueue.CancelTaskByKey(key); err == nil {
			if hasAk {
				m.removeAccountTaskRoute(key, ak.sourceType, ak.accountID)
			} else {
				m.removeTaskRoute(key, sourceType)
			}
			return nil
		}
	}

	queues := m.allQueuesSnapshot()
	for _, entry := range queues {
		if entry.queue == nil || entry.queue == routedQueue {
			continue
		}
		if err := entry.queue.CancelTaskByKey(key); err == nil {
			if entry.accountID > 0 {
				m.removeAccountTaskRoute(key, entry.sourceType, entry.accountID)
			} else {
				m.removeTaskRoute(key, entry.sourceType)
			}
			return nil
		}
	}
	return fmt.Errorf("任务未找到：key=%s", key)
}

// CancelManualTask 跨来源与账号队列取消指定类型的 ID=0 手动任务（等待和运行中）。
func (m *NewSyncQueueManager) CancelManualTask(taskType SyncTaskType) error {
	m.mutex.RLock()
	if m.stopped {
		m.mutex.RUnlock()
		return fmt.Errorf("任务队列已停止")
	}
	suffix := "-" + string(taskType)
	var priority []*NewSyncQueuePerType
	seenQueues := make(map[*NewSyncQueuePerType]struct{})
	for key, ak := range m.accountTaskRoutes {
		if strings.HasSuffix(key, suffix) {
			if q := m.accountQueues[ak]; q != nil {
				if _, ok := seenQueues[q]; !ok {
					seenQueues[q] = struct{}{}
					priority = append(priority, q)
				}
			}
		}
	}
	for key, sourceType := range m.taskRoutes {
		if strings.HasSuffix(key, suffix) {
			if q := m.queues[sourceType]; q != nil {
				if _, ok := seenQueues[q]; !ok {
					seenQueues[q] = struct{}{}
					priority = append(priority, q)
				}
			}
		}
	}
	all := m.allQueuesSnapshotLocked()
	m.mutex.RUnlock()

	cancelled := false
	for _, q := range priority {
		if err := q.CancelManualTask(taskType); err == nil {
			cancelled = true
		}
	}
	for _, entry := range all {
		if entry.queue == nil {
			continue
		}
		if _, ok := seenQueues[entry.queue]; ok {
			continue
		}
		if err := entry.queue.CancelManualTask(taskType); err == nil {
			cancelled = true
		}
	}
	if cancelled {
		m.mutex.Lock()
		for key, ak := range m.accountTaskRoutes {
			if strings.HasSuffix(key, suffix) {
				if q := m.accountQueues[ak]; q == nil || q.CheckTaskStatusByKey(key) == TaskStatusNone {
					delete(m.accountTaskRoutes, key)
				}
			}
		}
		for key, sourceType := range m.taskRoutes {
			if strings.HasSuffix(key, suffix) {
				if ak, hasAk := m.accountTaskRoutes[key]; hasAk {
					if aq := m.accountQueues[ak]; aq != nil && aq.CheckTaskStatusByKey(key) != TaskStatusNone {
						continue
					}
				}
				if q := m.queues[sourceType]; q == nil || q.CheckTaskStatusByKey(key) == TaskStatusNone {
					delete(m.taskRoutes, key)
				}
			}
		}
		m.mutex.Unlock()
		return nil
	}
	return fmt.Errorf("任务未找到：类型=%s，ID=0", taskType.DisplayName())
}

func (m *NewSyncQueueManager) CheckTaskStatus(id uint, taskType SyncTaskType) int {
	key := fmt.Sprintf("%d-%s", id, string(taskType))
	if status := m.CheckTaskStatusByKey(key); status != TaskStatusNone {
		return status
	}
	var sourceType models.SourceType
	var accountID uint

	switch taskType {
	case SyncTaskTypeStrm:
		syncPath := models.GetSyncPathById(id)
		if syncPath == nil {
			return TaskStatusNone
		}
		sourceType = syncPath.SourceType
		accountID = syncPath.AccountId

	case SyncTaskTypeScrape:
		scrapePath := models.GetScrapePathByID(id)
		if scrapePath == nil {
			return TaskStatusNone
		}
		sourceType = scrapePath.SourceType
		accountID = scrapePath.AccountId

	default:
		return TaskStatusNone
	}

	if accountID > 0 {
		if queue := m.getQueueForAccount(sourceType, accountID); queue != nil {
			if status := queue.CheckTaskStatus(id, taskType); status != TaskStatusNone {
				return status
			}
		}
	}
	queue := m.getQueue(sourceType)
	if queue == nil {
		return TaskStatusNone
	}
	return queue.CheckTaskStatus(id, taskType)
}

// CheckTaskStatusByKey 按任务 key 查询队列中的等待或运行状态。
func (m *NewSyncQueueManager) CheckTaskStatusByKey(key string) int {
	if key == "" {
		return TaskStatusNone
	}
	m.mutex.RLock()
	if m.stopped {
		m.mutex.RUnlock()
		return TaskStatusNone
	}
	ak, hasAk := m.accountTaskRoutes[key]
	sourceType, routed := m.taskRoutes[key]
	var routedQueue *NewSyncQueuePerType
	if hasAk {
		routedQueue = m.accountQueues[ak]
	} else if routed {
		routedQueue = m.queues[sourceType]
	}
	m.mutex.RUnlock()

	if routedQueue != nil {
		if status := routedQueue.CheckTaskStatusByKey(key); status != TaskStatusNone {
			return status
		}
	}

	queues := m.allQueuesSnapshot()
	for _, entry := range queues {
		if entry.queue == nil || entry.queue == routedQueue {
			continue
		}
		if status := entry.queue.CheckTaskStatusByKey(key); status != TaskStatusNone {
			return status
		}
	}
	return TaskStatusNone
}

type queueSnapshotEntry struct {
	sourceType models.SourceType
	accountID  uint
	queue      *NewSyncQueuePerType
}

func (m *NewSyncQueueManager) queueSnapshot() map[models.SourceType]*NewSyncQueuePerType {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	return maps.Clone(m.queues)
}

func (m *NewSyncQueueManager) allQueuesSnapshotLocked() []queueSnapshotEntry {
	entries := make([]queueSnapshotEntry, 0, len(m.queues)+len(m.accountQueues))
	for st, q := range m.queues {
		entries = append(entries, queueSnapshotEntry{sourceType: st, queue: q})
	}
	for ak, q := range m.accountQueues {
		entries = append(entries, queueSnapshotEntry{sourceType: ak.sourceType, accountID: ak.accountID, queue: q})
	}
	return entries
}

func (m *NewSyncQueueManager) allQueuesSnapshot() []queueSnapshotEntry {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	return m.allQueuesSnapshotLocked()
}

func (m *NewSyncQueueManager) PauseAll() {
	m.mutex.Lock()
	m.paused = true
	queues := m.allQueuesSnapshotLocked()
	m.mutex.Unlock()
	logInfo("暂停所有任务队列")
	for _, entry := range queues {
		if entry.queue != nil {
			entry.queue.Pause()
		}
	}
}
func (m *NewSyncQueueManager) ResumeAll() {
	m.mutex.Lock()
	m.paused = false
	queues := m.allQueuesSnapshotLocked()
	m.mutex.Unlock()
	logInfo("恢复所有任务队列")
	for _, entry := range queues {
		if entry.queue != nil {
			entry.queue.Resume()
		}
	}
}

func (m *NewSyncQueueManager) aggregateSourceStatus(sourceType models.SourceType, queues []*NewSyncQueuePerType, defaultStopped, paused bool) map[string]any {
	if len(queues) == 0 {
		status := QueueStatusStopped
		if !defaultStopped {
			if paused {
				status = QueueStatusPaused
			} else {
				status = QueueStatusRunning
			}
		}
		return map[string]any{
			"source_type":       sourceType,
			"status":            status,
			"waiting_count":     0,
			"current_task_id":   uint(0),
			"current_task_type": "",
			"is_running":        false,
		}
	}
	waitingCount := 0
	currentTaskID := uint(0)
	currentTaskType := ""
	isRunning := false
	anyRunning := false
	anyPaused := false
	for _, q := range queues {
		if q == nil {
			continue
		}
		st := q.GetStatus()
		if w, ok := st["waiting_count"].(int); ok {
			waitingCount += w
		}
		if r, ok := st["is_running"].(bool); ok && r {
			isRunning = true
		}
		if currentTaskID == 0 {
			if id, ok := st["current_task_id"].(uint); ok && id != 0 {
				currentTaskID = id
				if tt, ok := st["current_task_type"].(string); ok {
					currentTaskType = tt
				}
			}
		}
		switch st["status"] {
		case QueueStatusRunning:
			anyRunning = true
		case QueueStatusPaused:
			anyPaused = true
		}
	}
	queueStatus := QueueStatusStopped
	if anyRunning {
		queueStatus = QueueStatusRunning
	} else if anyPaused {
		queueStatus = QueueStatusPaused
	}
	return map[string]any{
		"source_type":       sourceType,
		"status":            queueStatus,
		"waiting_count":     waitingCount,
		"current_task_id":   currentTaskID,
		"current_task_type": currentTaskType,
		"is_running":        isRunning,
	}
}

func (m *NewSyncQueueManager) GetAllStatus() map[models.SourceType]map[string]any {
	m.mutex.RLock()
	entries := m.allQueuesSnapshotLocked()
	paused := m.paused
	m.mutex.RUnlock()
	bySource := make(map[models.SourceType][]*NewSyncQueuePerType)
	for _, entry := range entries {
		if entry.queue != nil {
			bySource[entry.sourceType] = append(bySource[entry.sourceType], entry.queue)
		}
	}
	status := make(map[models.SourceType]map[string]any, len(bySource))
	for source, queues := range bySource {
		status[source] = m.aggregateSourceStatus(source, queues, true, paused)
	}
	return status
}

func (m *NewSyncQueueManager) GetQueueStatus(sourceType models.SourceType) map[string]any {
	queue := m.getQueue(sourceType)
	if queue == nil {
		return map[string]any{"source_type": sourceType, "status": QueueStatusStopped, "waiting_count": 0, "current_task_id": uint(0), "current_task_type": "", "is_running": false}
	}
	m.mutex.RLock()
	paused := m.paused
	var list []*NewSyncQueuePerType
	if m.queues[sourceType] != nil {
		list = append(list, m.queues[sourceType])
	}
	for ak, aq := range m.accountQueues {
		if ak.sourceType == sourceType && aq != nil {
			list = append(list, aq)
		}
	}
	m.mutex.RUnlock()
	return m.aggregateSourceStatus(sourceType, list, true, paused)
}

func AddNewSyncTask(task *NewSyncTask) error {
	if GlobalNewSyncQueueManager == nil {
		InitNewSyncQueueManager()
	}
	return GlobalNewSyncQueueManager.AddSyncTask(task)
}

func CancelNewSyncTask(id uint, taskType SyncTaskType) error {
	if GlobalNewSyncQueueManager == nil {
		return fmt.Errorf("队列管理器未初始化")
	}
	return GlobalNewSyncQueueManager.CancelTask(id, taskType)
}

func CheckNewTaskStatus(id uint, taskType SyncTaskType) int {
	if GlobalNewSyncQueueManager == nil {
		return TaskStatusNone
	}
	return GlobalNewSyncQueueManager.CheckTaskStatus(id, taskType)
}

func PauseAllNewSyncQueues() {
	if GlobalNewSyncQueueManager == nil {
		return
	}
	GlobalNewSyncQueueManager.PauseAll()
}

func ResumeAllNewSyncQueues() {
	if GlobalNewSyncQueueManager == nil {
		return
	}
	GlobalNewSyncQueueManager.ResumeAll()
}

func GetAllNewQueueStatus() map[models.SourceType]map[string]any {
	if GlobalNewSyncQueueManager == nil {
		return nil
	}
	return GlobalNewSyncQueueManager.GetAllStatus()
}

// CountQueueTasksByType 统计指定任务类型在内存队列中当前运行中与排队等待的任务数量。
func CountQueueTasksByType(taskType SyncTaskType) (running int64, waiting int64) {
	m := GlobalNewSyncQueueManager
	if m == nil {
		return 0, 0
	}
	m.mutex.RLock()
	entries := m.allQueuesSnapshotLocked()
	m.mutex.RUnlock()

	for _, entry := range entries {
		q := entry.queue
		if q == nil {
			continue
		}
		q.mutex.RLock()
		if q.currentTask != nil && q.currentTask.TaskType == taskType {
			running++
		}
		for _, task := range q.waitingQueue {
			if task != nil && task.TaskType == taskType {
				waiting++
			}
		}
		q.mutex.RUnlock()
	}
	return running, waiting
}

// CheckNewTaskStatusBySource 使用已知来源查询内存队列，不为目录列表重复读库。
func CheckNewTaskStatusBySource(id uint, kind SyncTaskType, source models.SourceType) int {
	m := GlobalNewSyncQueueManager
	if m == nil {
		return TaskStatusNone
	}
	m.mutex.RLock()
	var queues []*NewSyncQueuePerType
	if q := m.queues[source]; q != nil {
		queues = append(queues, q)
	}
	for ak, aq := range m.accountQueues {
		if ak.sourceType == source && aq != nil {
			queues = append(queues, aq)
		}
	}
	m.mutex.RUnlock()
	status := TaskStatusNone
	for _, q := range queues {
		switch s := q.CheckTaskStatus(id, kind); s {
		case TaskStatusRunning:
			return TaskStatusRunning
		case TaskStatusWaiting:
			status = TaskStatusWaiting
		}
	}
	return status
}

// StopAllContext 关闭新增任务，取消所有来源并共用截止时间等待真实退出。
func (m *NewSyncQueueManager) StopAllContext(ctx context.Context) error {
	m.mutex.Lock()
	m.stopped = true
	queues := make([]*NewSyncQueuePerType, 0, len(m.queues)+len(m.accountQueues))
	for _, q := range m.queues {
		if q != nil {
			queues = append(queues, q)
		}
	}
	for _, q := range m.accountQueues {
		if q != nil {
			queues = append(queues, q)
		}
	}
	clear(m.taskRoutes)
	clear(m.accountTaskRoutes)
	m.mutex.Unlock()
	for _, q := range queues {
		q.Stop()
	}
	for _, q := range queues {
		q.mutex.RLock()
		done := q.processorDone
		q.mutex.RUnlock()
		if done != nil {
			select {
			case <-done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}
