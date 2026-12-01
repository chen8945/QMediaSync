package synccron

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"sync"
	"sync/atomic"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
	"qmediasync/internal/scrape"
	"qmediasync/internal/syncstrm"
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
	once      sync.Once
	cancelled atomic.Bool
}

func (t *NewSyncTask) isCancelled() bool { return t.completion != nil && t.completion.cancelled.Load() }
func (t *NewSyncTask) cancel() {
	if t.completion != nil {
		t.completion.cancelled.Store(true)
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
	return fmt.Sprintf("%s-%s", t.SourcePathId, string(t.TaskType))
}

type NewSyncQueuePerType struct {
	sourceType       models.SourceType
	taskChan         chan *NewSyncTask
	waitingQueue     map[string]*NewSyncTask
	currentTask      *NewSyncTask
	status           string
	mutex            sync.RWMutex
	processorStartMu sync.Mutex
	ctx              context.Context
	cancelFunc       context.CancelFunc
	processorDone    chan struct{}
	runningFlag      atomic.Int32
	scrapeInstance   *scrape.Scrape
	strmSync         *syncstrm.SyncStrm
}

func NewQueuePerType(sourceType models.SourceType) *NewSyncQueuePerType {
	ctx, cancel := context.WithCancel(context.Background())
	return &NewSyncQueuePerType{
		sourceType:   sourceType,
		taskChan:     make(chan *NewSyncTask, 50),
		waitingQueue: make(map[string]*NewSyncTask),
		status:       QueueStatusRunning,
		ctx:          ctx,
		cancelFunc:   cancel,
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

	task.completion = nil
	if task.OnComplete != nil {
		task.completion = &taskCompletion{}
	}
	q.waitingQueue[task.Key()] = task
	shouldBroadcastQueued := task.TaskType == SyncTaskTypeStrm && task.ID > 0
	shouldStartProcessor := false

	if q.status == QueueStatusRunning {
		if len(q.taskChan) >= cap(q.taskChan) {
			delete(q.waitingQueue, task.Key())
			q.mutex.Unlock()
			return fmt.Errorf("任务队列已满：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)
		}
		if shouldBroadcastQueued {
			strmTaskQueuedBroadcaster(task)
		}
		select {
		case q.taskChan <- task:
			shouldStartProcessor = true
		default:
			delete(q.waitingQueue, task.Key())
			q.mutex.Unlock()
			return fmt.Errorf("任务队列已满：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)
		}
	}

	q.mutex.Unlock()

	if shouldBroadcastQueued && !shouldStartProcessor {
		strmTaskQueuedBroadcaster(task)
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

			q.mutex.Lock()

			if queued := q.waitingQueue[task.Key()]; queued != task {
				q.mutex.Unlock()
				logInfo("任务已被取消，跳过处理：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)
				continue
			}

			if task.completion == nil {
				task.completion = &taskCompletion{}
			}
			q.currentTask = task
			delete(q.waitingQueue, task.Key())
			q.mutex.Unlock()

			logInfo("开始处理任务：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)

			q.executeTask(task)

			q.mutex.Lock()
			q.currentTask = nil
			q.mutex.Unlock()

			logInfo("任务处理完成：类型=%s，ID=%d", task.TaskType.DisplayName(), task.ID)
		}
	}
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
			completePayload["scan_result"] = worker.Sync.ScanResult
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
		logError("STRM 同步任务执行失败：ID=%d，原因=%q，错误类型=%T", task.ID, helpers.SafeLogError(startErr, secrets...), startErr)
		// 触发 STRM 同步任务完成事件（失败）
		completePayload := map[string]any{
			"task_id": task.ID,
			"success": false,
			"error":   startErr.Error(),
		}
		if worker != nil && worker.Sync != nil {
			completePayload["status"] = worker.Sync.Status
			completePayload["scan_result"] = worker.Sync.ScanResult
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

	// 触发刮削任务开始事件
	realtime.BroadcastEvent(realtime.EventScraperTaskStart, map[string]any{
		"task_id":   task.ID,
		"path_name": scrapePath.SourcePath,
	})

	worker := scrape.NewScrape(scrapePath)
	if worker == nil {
		logError("创建刮削任务失败")
		return
	}
	q.mutex.Lock()
	q.scrapeInstance = worker
	cancelled := task.isCancelled() || q.ctx.Err() != nil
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
	q.mutex.Lock()
	key := fmt.Sprintf("%d-%s", id, string(taskType))
	if task := q.waitingQueue[key]; task != nil {
		delete(q.waitingQueue, key)
		task.cancel()
		q.mutex.Unlock()
		task.complete(TaskCancelled)
		return nil
	}
	if task := q.currentTask; task != nil && task.Key() == key {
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

func (q *NewSyncQueuePerType) Pause() {
	q.mutex.Lock()
	if q.status != QueueStatusRunning {
		q.mutex.Unlock()
		return
	}
	q.status = QueueStatusPaused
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
	taskCount := 0
	for _, task := range q.waitingQueue {
		select {
		case q.taskChan <- task:
			taskCount++
		default:
			goto done
		}
	}
done:
	if taskCount > 0 {
		q.startProcessorIfNotRunningUnsafe()
	}
	q.mutex.Unlock()
	q.processorStartMu.Unlock()
	logInfo("恢复队列：SourceType=%s，已重新交付 %d 个任务", q.sourceType, taskCount)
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
	pending := q.waitingQueue
	q.waitingQueue = make(map[string]*NewSyncTask)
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
	}
}

type NewSyncQueueManager struct {
	queues  map[models.SourceType]*NewSyncQueuePerType
	mutex   sync.RWMutex
	stopped bool
}

var GlobalNewSyncQueueManager *NewSyncQueueManager

func InitNewSyncQueueManager() *NewSyncQueueManager {
	if GlobalNewSyncQueueManager != nil {
		return GlobalNewSyncQueueManager
	}

	GlobalNewSyncQueueManager = &NewSyncQueueManager{
		queues: make(map[models.SourceType]*NewSyncQueuePerType),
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
	if queue, exists := m.queues[sourceType]; exists {
		m.mutex.Unlock()
		return queue
	}
	queue = NewQueuePerType(sourceType)
	m.queues[sourceType] = queue
	m.mutex.Unlock()
	logInfo("创建新队列：SourceType=%s", sourceType)
	return queue
}

func (m *NewSyncQueueManager) AddSyncTask(task *NewSyncTask) error {
	queue := m.getQueue(task.SourceType)
	if queue == nil {
		return fmt.Errorf("任务队列已停止")
	}

	if err := queue.AddTask(task); err != nil {
		return err
	}

	return nil
}

func (m *NewSyncQueueManager) CancelTask(id uint, taskType SyncTaskType) error {
	var sourceType models.SourceType

	switch taskType {
	case SyncTaskTypeStrm:
		syncPath := models.GetSyncPathById(id)
		if syncPath == nil {
			return fmt.Errorf("获取同步目录失败：ID=%d", id)
		}
		sourceType = syncPath.SourceType

	case SyncTaskTypeScrape:
		scrapePath := models.GetScrapePathByID(id)
		if scrapePath == nil {
			return fmt.Errorf("获取刮削目录失败：ID=%d", id)
		}
		sourceType = scrapePath.SourceType

	default:
		return fmt.Errorf("未知的任务类型：%s", taskType.DisplayName())
	}

	queue := m.getQueue(sourceType)
	if queue == nil {
		return fmt.Errorf("任务队列已停止")
	}
	return queue.CancelTask(id, taskType)
}

func (m *NewSyncQueueManager) CheckTaskStatus(id uint, taskType SyncTaskType) int {
	var sourceType models.SourceType

	switch taskType {
	case SyncTaskTypeStrm:
		syncPath := models.GetSyncPathById(id)
		if syncPath == nil {
			return TaskStatusNone
		}
		sourceType = syncPath.SourceType

	case SyncTaskTypeScrape:
		scrapePath := models.GetScrapePathByID(id)
		if scrapePath == nil {
			return TaskStatusNone
		}
		sourceType = scrapePath.SourceType

	default:
		return TaskStatusNone
	}

	queue := m.getQueue(sourceType)
	if queue == nil {
		return TaskStatusNone
	}
	return queue.CheckTaskStatus(id, taskType)
}

func (m *NewSyncQueueManager) queueSnapshot() map[models.SourceType]*NewSyncQueuePerType {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	return maps.Clone(m.queues)
}
func (m *NewSyncQueueManager) PauseAll() {
	queues := m.queueSnapshot()
	logInfo("暂停所有任务队列")
	for _, queue := range queues {
		queue.Pause()
	}
}
func (m *NewSyncQueueManager) ResumeAll() {
	queues := m.queueSnapshot()
	logInfo("恢复所有任务队列")
	for _, queue := range queues {
		queue.Resume()
	}
}
func (m *NewSyncQueueManager) GetAllStatus() map[models.SourceType]map[string]any {
	queues := m.queueSnapshot()
	status := make(map[models.SourceType]map[string]any, len(queues))
	for source, queue := range queues {
		status[source] = queue.GetStatus()
	}
	return status
}

func (m *NewSyncQueueManager) GetQueueStatus(sourceType models.SourceType) map[string]any {
	queue := m.getQueue(sourceType)
	if queue == nil {
		return map[string]any{"source_type": sourceType, "status": QueueStatusStopped, "waiting_count": 0, "current_task_id": uint(0), "current_task_type": "", "is_running": false}
	}
	return queue.GetStatus()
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

// CheckNewTaskStatusBySource 使用已知来源查询内存队列，不为目录列表重复读库。
func CheckNewTaskStatusBySource(id uint, kind SyncTaskType, source models.SourceType) int {
	m := GlobalNewSyncQueueManager
	if m == nil {
		return TaskStatusNone
	}
	m.mutex.RLock()
	q := m.queues[source]
	m.mutex.RUnlock()
	if q == nil {
		return TaskStatusNone
	}
	return q.CheckTaskStatus(id, kind)
}

// StopAllContext 关闭新增任务，取消所有来源并共用截止时间等待真实退出。
func (m *NewSyncQueueManager) StopAllContext(ctx context.Context) error {
	m.mutex.Lock()
	m.stopped = true
	queues := make([]*NewSyncQueuePerType, 0, len(m.queues))
	for _, q := range m.queues {
		queues = append(queues, q)
	}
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
