package synccron

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
	"qmediasync/internal/scrape"
	syncstrm "qmediasync/internal/strm/sync"
)

func cleanupTestSyncQueue(t *testing.T, queue *NewSyncQueuePerType) {
	t.Helper()
	t.Cleanup(func() {
		queue.Stop()
		deadline := time.Now().Add(5 * time.Second)
		for queue.runningFlag.Load() != 0 {
			if time.Now().After(deadline) {
				t.Fatal("队列处理器未在清理后退出")
			}
			time.Sleep(time.Millisecond)
		}
	})
}

func TestAddTask(t *testing.T) {
	for _, test := range []struct {
		name string
		task NewSyncTask
	}{
		{name: "saved STRM", task: NewSyncTask{ID: 7, TaskType: SyncTaskTypeStrm}},
		{name: "saved scrape", task: NewSyncTask{ID: 7, TaskType: SyncTaskTypeScrape}},
		{name: "manual STRM", task: NewSyncTask{SourcePathId: "remote-7", TaskType: SyncTaskTypeStrm}},
	} {
		for _, state := range []string{"waiting", "running"} {
			t.Run(test.name+"/"+state, func(t *testing.T) {
				queue := NewQueuePerType(models.SourceType115)
				queue.Pause()
				cleanupTestSyncQueue(t, queue)
				task := test.task
				if state == "waiting" {
					if err := queue.AddTask(&task); err != nil {
						t.Fatal(err)
					}
				} else {
					queue.currentTask = &task
				}
				duplicate := task
				duplicate.TargetPath = "replacement"
				err := queue.AddTask(&duplicate)
				if !errors.Is(err, ErrTaskAlreadyExists) || !errors.Is(fmt.Errorf("enqueue: %w", err), ErrTaskAlreadyExists) {
					t.Fatalf("duplicate task lost its error identity: %v", err)
				}
				if !strings.Contains(err.Error(), task.TaskType.DisplayName()) || !strings.Contains(err.Error(), fmt.Sprintf("ID=%d", task.ID)) {
					t.Fatalf("duplicate error lost task context: %v", err)
				}
				if !queue.isTaskExists(&task) {
					t.Fatal("duplicate removed original task")
				}
				if state == "waiting" {
					if len(queue.waitingQueue) != 1 || queue.waitingQueue[task.Key()] != &task || queue.currentTask != nil {
						t.Fatal("duplicate changed original waiting task")
					}
				} else if len(queue.waitingQueue) != 0 || queue.currentTask != &task {
					t.Fatal("duplicate changed original running task")
				}
				distinct := task
				if distinct.ID > 0 {
					distinct.ID++
				} else {
					distinct.SourcePathId = "remote-8"
				}
				if err := queue.AddTask(&distinct); err != nil {
					t.Fatalf("distinct task rejected: %v", err)
				}
				differentType := task
				if task.TaskType == SyncTaskTypeStrm {
					differentType.TaskType = SyncTaskTypeScrape
				} else {
					differentType.TaskType = SyncTaskTypeStrm
				}
				if err := queue.AddTask(&differentType); err != nil {
					t.Fatalf("different task type rejected: %v", err)
				}
			})
		}
	}
}

func TestAddTaskQueueFullIsNotDuplicate(t *testing.T) {
	queue := NewQueuePerType(models.SourceType115)
	queue.Pause()
	cleanupTestSyncQueue(t, queue)
	for id := uint(1); id <= 50; id++ {
		if err := queue.AddTask(&NewSyncTask{ID: id, TaskType: SyncTaskTypeStrm}); err != nil {
			t.Fatal(err)
		}
	}
	err := queue.AddTask(&NewSyncTask{ID: 51, TaskType: SyncTaskTypeStrm})
	if err == nil || errors.Is(err, ErrTaskAlreadyExists) {
		t.Fatalf("queue full misclassified: %v", err)
	}
	if len(queue.waitingQueue) != 50 || queue.CheckTaskStatus(51, SyncTaskTypeStrm) != TaskStatusNone {
		t.Fatal("queue full changed accepted work")
	}
}

func TestTaskStatus(t *testing.T) {
	queue := NewQueuePerType(models.SourceType115)
	queue.Pause()
	cleanupTestSyncQueue(t, queue)

	status := queue.CheckTaskStatus(1, SyncTaskTypeStrm)
	if status != TaskStatusNone {
		t.Errorf("Expected status %d, got %d", TaskStatusNone, status)
	}

	task := &NewSyncTask{
		ID:       1,
		TaskType: SyncTaskTypeStrm,
	}

	err := queue.AddTask(task)
	if err != nil {
		t.Fatalf("Failed to add task: %v", err)
	}

	status = queue.CheckTaskStatus(1, SyncTaskTypeStrm)
	if status != TaskStatusWaiting {
		t.Errorf("Expected status %d, got %d", TaskStatusWaiting, status)
	}
}

func TestAddTaskBroadcastsQueuedBeforeStartingProcessor(t *testing.T) {
	events := make(chan string, 8)
	executed := make(chan uint, 4)

	queue := NewQueuePerType(models.SourceType115)
	queue.testExecute = func(task *NewSyncTask) TaskOutcome {
		events <- fmt.Sprintf("execute:%d", task.ID)
		executed <- task.ID
		return TaskSucceeded
	}
	cleanupTestSyncQueue(t, queue)

	previousBroadcaster := strmTaskQueuedBroadcaster
	t.Cleanup(func() { strmTaskQueuedBroadcaster = previousBroadcaster })
	strmTaskQueuedBroadcaster = func(task *NewSyncTask) {
		// 广播必须在释放 q.mutex 后调用，否则此处读状态会死锁。
		_ = queue.CheckTaskStatus(task.ID, task.TaskType)
		events <- fmt.Sprintf("queued:%d", task.ID)
	}

	// 冷启动处理器与已有空闲处理器两次入队都必须先发 queued 再进入执行。
	for _, id := range []uint{11, 12} {
		if err := queue.AddTask(&NewSyncTask{ID: id, TaskType: SyncTaskTypeStrm}); err != nil {
			t.Fatalf("入队任务 %d 失败：%v", id, err)
		}
		select {
		case got := <-executed:
			if got != id {
				t.Fatalf("执行任务 ID = %d，期望 %d", got, id)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("等待任务 %d 执行超时", id)
		}
	}

	wantOrder := []string{"queued:11", "execute:11", "queued:12", "execute:12"}
	for i, want := range wantOrder {
		select {
		case got := <-events:
			if got != want {
				t.Fatalf("第 %d 个事件 = %s，期望 %s", i, got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("等待第 %d 个事件（%s）超时", i, want)
		}
	}

	// 入队失败（队列满）时不得误广播 queued 事件。
	fullQueue := NewQueuePerType(models.SourceType115)
	fullQueue.taskChan = make(chan *NewSyncTask, 1)
	cleanupTestSyncQueue(t, fullQueue)
	fullQueue.taskChan <- &NewSyncTask{ID: 99, TaskType: SyncTaskTypeStrm}
	broadcastCount := 0
	strmTaskQueuedBroadcaster = func(*NewSyncTask) {
		broadcastCount++
	}
	if err := fullQueue.AddTask(&NewSyncTask{ID: 100, TaskType: SyncTaskTypeStrm}); err == nil {
		t.Fatal("taskChan 已满时应返回错误")
	}
	if broadcastCount != 0 {
		t.Fatalf("入队失败不应广播 queued 事件，实际广播次数=%d", broadcastCount)
	}
}

func TestStrmQueuedBroadcasterUsesNonBlockingBroadcast(t *testing.T) {
	ch, unsubscribe := realtime.GlobalEventHub.Subscribe(1)
	defer unsubscribe()

	// 先把订阅者缓冲填满，确保后续同步广播若阻塞将卡死。
	realtime.BroadcastEvent(realtime.EventStrmSyncTaskQueued, map[string]any{"prefill": true})

	queue := NewQueuePerType(models.SourceType115)
	queue.Pause()
	cleanupTestSyncQueue(t, queue)

	done := make(chan error, 1)
	go func() {
		done <- queue.AddTask(&NewSyncTask{ID: 21, TaskType: SyncTaskTypeStrm})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("满缓冲订阅者下入队失败：%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("满缓冲订阅者阻塞了 STRM 任务入队广播")
	}
	// 验证预填事件仍在通道中且未被破坏。
	select {
	case <-ch:
	default:
		t.Fatal("订阅者缓冲不应为空")
	}
}

func TestPausePreventsNextTaskExecutionAndResumeDedupsChannel(t *testing.T) {
	started := make(chan uint, 4)
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(releaseFirst) }) })

	var secondExecCount atomic.Int32
	queue := NewQueuePerType(models.SourceType115)
	queue.testExecute = func(task *NewSyncTask) TaskOutcome {
		started <- task.ID
		if task.ID == 1 {
			<-releaseFirst
		} else if task.ID == 2 {
			secondExecCount.Add(1)
		}
		return TaskSucceeded
	}
	cleanupTestSyncQueue(t, queue)

	if err := queue.AddTask(&NewSyncTask{ID: 1, TaskType: SyncTaskTypeStrm}); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-started:
		if id != 1 {
			t.Fatalf("首个启动任务 = %d，期望 1", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待首个任务启动超时")
	}

	// 任务 2 在运行态入队（已写入 taskChan），随后立即暂停队列并释放任务 1。
	if err := queue.AddTask(&NewSyncTask{ID: 2, TaskType: SyncTaskTypeStrm}); err != nil {
		t.Fatal(err)
	}
	queue.Pause()
	releaseOnce.Do(func() { close(releaseFirst) })

	// 暂停期间任务 2 必须等待恢复信号，不能继续执行。
	select {
	case id := <-started:
		t.Fatalf("队列暂停期间不应执行任务 %d", id)
	case <-time.After(100 * time.Millisecond):
	}

	// 多次暂停/恢复切换不应重复往 taskChan 投递任务 2。
	queue.Resume()
	select {
	case id := <-started:
		if id != 2 {
			t.Fatalf("恢复后启动任务 = %d，期望 2", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("恢复后任务 2 未启动")
	}
	time.Sleep(50 * time.Millisecond)
	if got := secondExecCount.Load(); got != 1 {
		t.Fatalf("任务 2 执行次数 = %d，期望 1", got)
	}
}

func TestExecuteScrapeDoesNotBroadcastStartOnNilWorkerOrCancel(t *testing.T) {
	previousDB := db.Db
	handle, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := handle.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		db.Db = previousDB
		_ = sqlDB.Close()
	})
	db.Db = handle
	if err := handle.AutoMigrate(&models.ScrapePath{}); err != nil {
		t.Fatal(err)
	}
	path := &models.ScrapePath{SourceType: models.SourceTypeLocal, SourcePath: "/tmp/scrape-src", DestPath: "/tmp/scrape-dst"}
	if err := handle.Create(path).Error; err != nil {
		t.Fatal(err)
	}

	eventsCh, unsubscribe := realtime.GlobalEventHub.Subscribe(16)
	defer unsubscribe()

	t.Run("nil worker skips start broadcast", func(t *testing.T) {
		prevNew := newScrapeWorker
		t.Cleanup(func() { newScrapeWorker = prevNew })
		newScrapeWorker = func(*models.ScrapePath) *scrape.Scrape { return nil }

		queue := NewQueuePerType(models.SourceTypeLocal)
		cleanupTestSyncQueue(t, queue)
		outcome := queue.executeScrape(&NewSyncTask{ID: path.ID, TaskType: SyncTaskTypeScrape, SourceType: models.SourceTypeLocal})
		if outcome != TaskFailed {
			t.Fatalf("worker 为 nil 时终态 = %s，期望 %s", outcome, TaskFailed)
		}
		select {
		case evt := <-eventsCh:
			if evt.EventType == realtime.EventScraperTaskStart {
				t.Fatalf("worker 为 nil 不应广播 Start 事件：%#v", evt)
			}
		default:
		}
	})

	t.Run("cancelled task skips start broadcast", func(t *testing.T) {
		queue := NewQueuePerType(models.SourceTypeLocal)
		cleanupTestSyncQueue(t, queue)
		task := &NewSyncTask{
			ID:         path.ID,
			TaskType:   SyncTaskTypeScrape,
			SourceType: models.SourceTypeLocal,
			completion: &taskCompletion{cancelCh: make(chan struct{})},
		}
		task.cancel()
		outcome := queue.executeScrape(task)
		if outcome != TaskCancelled {
			t.Fatalf("已取消任务终态 = %s，期望 %s", outcome, TaskCancelled)
		}
		if queue.scrapeInstance != nil {
			t.Fatal("已取消任务不应残留 scrapeInstance")
		}
		select {
		case evt := <-eventsCh:
			if evt.EventType == realtime.EventScraperTaskStart {
				t.Fatalf("已取消任务不应广播 Start 事件：%#v", evt)
			}
		default:
		}
	})
}

func TestNewSyncTaskKeyIncludesAccountIDWhenIDZero(t *testing.T) {
	taskAcc1 := &NewSyncTask{ID: 0, AccountId: 1, SourcePathId: "/shared", SourceType: models.SourceType115, TaskType: SyncTaskTypeStrm}
	taskAcc2 := &NewSyncTask{ID: 0, AccountId: 2, SourcePathId: "/shared", SourceType: models.SourceType115, TaskType: SyncTaskTypeStrm}
	if taskAcc1.Key() == taskAcc2.Key() {
		t.Fatalf("不同账号的 ID=0 手动任务 key 不应碰撞：%s", taskAcc1.Key())
	}

	manager := newTestSyncQueueManager(t)
	manager.PauseAll()
	if err := manager.AddSyncTask(taskAcc1); err != nil {
		t.Fatalf("入队账号 1 手动任务失败：%v", err)
	}
	if err := manager.AddSyncTask(taskAcc2); err != nil {
		t.Fatalf("入队账号 2 手动任务失败：%v", err)
	}
	if got := manager.CheckTaskStatusByKey(taskAcc1.Key()); got != TaskStatusWaiting {
		t.Fatalf("账号 1 任务状态 = %d，期望 %d", got, TaskStatusWaiting)
	}
	if got := manager.CheckTaskStatusByKey(taskAcc2.Key()); got != TaskStatusWaiting {
		t.Fatalf("账号 2 任务状态 = %d，期望 %d", got, TaskStatusWaiting)
	}
	if err := manager.CancelTaskByKey(taskAcc1.Key()); err != nil {
		t.Fatalf("取消账号 1 任务失败：%v", err)
	}
	if got := manager.CheckTaskStatusByKey(taskAcc2.Key()); got != TaskStatusWaiting {
		t.Fatalf("取消账号 1 任务不应影响账号 2：status=%d", got)
	}
}

func TestCancelTask(t *testing.T) {
	queue := NewQueuePerType(models.SourceType115)
	queue.Pause()
	cleanupTestSyncQueue(t, queue)

	task := &NewSyncTask{
		ID:       1,
		TaskType: SyncTaskTypeStrm,
	}

	err := queue.AddTask(task)
	if err != nil {
		t.Fatalf("Failed to add task: %v", err)
	}

	status := queue.CheckTaskStatus(1, SyncTaskTypeStrm)
	if status != TaskStatusWaiting {
		t.Errorf("Expected status %d, got %d", TaskStatusWaiting, status)
	}

	err = queue.CancelTask(1, SyncTaskTypeStrm)
	if err != nil {
		t.Fatalf("Failed to cancel task: %v", err)
	}

	status = queue.CheckTaskStatus(1, SyncTaskTypeStrm)
	if status != TaskStatusNone {
		t.Errorf("Expected status %d after cancellation, got %d", TaskStatusNone, status)
	}
}

func TestPauseResume(t *testing.T) {
	queue := NewQueuePerType(models.SourceType115)
	cleanupTestSyncQueue(t, queue)

	task := &NewSyncTask{
		ID:       1,
		TaskType: SyncTaskTypeStrm,
	}

	err := queue.AddTask(task)
	if err != nil {
		t.Fatalf("Failed to add task: %v", err)
	}

	queue.Pause()
	statusInfo := queue.GetStatus()
	if statusInfo["status"] != QueueStatusPaused {
		t.Errorf("Expected status %s, got %s", QueueStatusPaused, statusInfo["status"])
	}

	task2 := &NewSyncTask{
		ID:       2,
		TaskType: SyncTaskTypeStrm,
	}

	err = queue.AddTask(task2)
	if err != nil {
		t.Fatalf("Failed to add task during pause: %v", err)
	}

	queue.Resume()
	statusInfo = queue.GetStatus()
	if statusInfo["status"] != QueueStatusRunning {
		t.Errorf("Expected status %s, got %s", QueueStatusRunning, statusInfo["status"])
	}

	time.Sleep(100 * time.Millisecond)
}

func TestNewSyncQueueManager(t *testing.T) {
	previousManager := GlobalNewSyncQueueManager
	previousPause := models.PauseSyncQueuesFunc
	previousResume := models.ResumeSyncQueuesFunc
	previousIsActive := models.IsStrmSyncTaskActiveFunc
	GlobalNewSyncQueueManager = nil
	t.Cleanup(func() {
		GlobalNewSyncQueueManager = previousManager
		models.PauseSyncQueuesFunc = previousPause
		models.ResumeSyncQueuesFunc = previousResume
		models.IsStrmSyncTaskActiveFunc = previousIsActive
	})

	manager := InitNewSyncQueueManager()
	if manager == nil {
		t.Fatal("Failed to create manager")
	}

	task := &NewSyncTask{
		ID:       1,
		TaskType: SyncTaskTypeStrm,
	}

	queue := manager.getQueue(models.SourceType115)
	cleanupTestSyncQueue(t, queue)
	// 此处只验证入队状态，暂停领取以免后台协程抢先执行任务。
	queue.Pause()
	err := queue.AddTask(task)
	if err != nil {
		t.Fatalf("Failed to add task: %v", err)
	}

	status := queue.CheckTaskStatus(1, SyncTaskTypeStrm)
	if status != TaskStatusWaiting {
		t.Errorf("Expected status %d, got %d", TaskStatusWaiting, status)
	}
}

func TestPauseResumeAll(t *testing.T) {
	previousManager := GlobalNewSyncQueueManager
	previousPause := models.PauseSyncQueuesFunc
	previousResume := models.ResumeSyncQueuesFunc
	previousIsActive := models.IsStrmSyncTaskActiveFunc
	GlobalNewSyncQueueManager = nil
	t.Cleanup(func() {
		GlobalNewSyncQueueManager = previousManager
		models.PauseSyncQueuesFunc = previousPause
		models.ResumeSyncQueuesFunc = previousResume
		models.IsStrmSyncTaskActiveFunc = previousIsActive
	})
	manager := InitNewSyncQueueManager()

	task1 := &NewSyncTask{
		ID:       1,
		TaskType: SyncTaskTypeStrm,
	}
	task2 := &NewSyncTask{
		ID:       2,
		TaskType: SyncTaskTypeStrm,
	}

	queue115 := manager.getQueue(models.SourceType115)
	queueLocal := manager.getQueue(models.SourceTypeLocal)
	cleanupTestSyncQueue(t, queue115)
	cleanupTestSyncQueue(t, queueLocal)

	queue115.AddTask(task1)
	queueLocal.AddTask(task2)

	manager.PauseAll()

	status115 := queue115.GetStatus()
	statusLocal := queueLocal.GetStatus()

	if status115["status"] != QueueStatusPaused {
		t.Errorf("Expected 115 queue status %s, got %s", QueueStatusPaused, status115["status"])
	}
	if statusLocal["status"] != QueueStatusPaused {
		t.Errorf("Expected Local queue status %s, got %s", QueueStatusPaused, statusLocal["status"])
	}

	manager.ResumeAll()

	status115 = queue115.GetStatus()
	statusLocal = queueLocal.GetStatus()

	if status115["status"] != QueueStatusRunning {
		t.Errorf("Expected 115 queue status %s, got %s", QueueStatusRunning, status115["status"])
	}
	if statusLocal["status"] != QueueStatusRunning {
		t.Errorf("Expected Local queue status %s, got %s", QueueStatusRunning, statusLocal["status"])
	}

	time.Sleep(100 * time.Millisecond)
}

func TestSyncTaskTypeFmtStringUsesMachineValue(t *testing.T) {
	tests := []struct {
		name     string
		taskType SyncTaskType
		want     string
	}{
		{name: "STRM 同步", taskType: SyncTaskTypeStrm, want: "strm_sync"},
		{name: "刮削整理", taskType: SyncTaskTypeScrape, want: "scrape_organize"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fmt.Sprintf("%s", tt.taskType); got != tt.want {
				t.Fatalf("fmt 字符串值 = %s，期望 %s", got, tt.want)
			}
		})
	}
}

func TestSyncTaskTypeValuesAndDisplayNames(t *testing.T) {
	tests := []struct {
		name        string
		taskType    SyncTaskType
		wantValue   string
		wantDisplay string
	}{
		{name: "STRM 同步", taskType: SyncTaskTypeStrm, wantValue: "strm_sync", wantDisplay: "STRM 同步"},
		{name: "刮削整理", taskType: SyncTaskTypeScrape, wantValue: "scrape_organize", wantDisplay: "刮削整理"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if string(tt.taskType) != tt.wantValue {
				t.Fatalf("任务类型存储值 = %s，期望 %s", tt.taskType, tt.wantValue)
			}
			if tt.taskType.DisplayName() != tt.wantDisplay {
				t.Fatalf("任务类型展示名 = %s，期望 %s", tt.taskType.DisplayName(), tt.wantDisplay)
			}
		})
	}
}

func TestNewSyncTaskKeyUsesMachineTaskTypeValue(t *testing.T) {
	tests := []struct {
		name string
		task NewSyncTask
		want string
	}{
		{
			name: "ID 任务使用机器值",
			task: NewSyncTask{ID: 7, TaskType: SyncTaskTypeStrm},
			want: "7-strm_sync",
		},
		{
			name: "路径任务使用机器值",
			task: NewSyncTask{SourcePathId: "/movie", TaskType: SyncTaskTypeScrape},
			want: "/movie-scrape_organize",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.task.Key(); got != tt.want {
				t.Fatalf("任务 key = %s，期望 %s", got, tt.want)
			}
		})
	}
}

func TestQueueStatusReturnsMachineTaskTypeValue(t *testing.T) {
	queue := NewQueuePerType(models.SourceType115)
	cleanupTestSyncQueue(t, queue)
	queue.currentTask = &NewSyncTask{ID: 8, TaskType: SyncTaskTypeStrm}

	status := queue.GetStatus()
	if status["current_task_type"] != "strm_sync" {
		t.Fatalf("current_task_type = %v，期望 strm_sync", status["current_task_type"])
	}
}

func newTestSyncQueueManager(t *testing.T) *NewSyncQueueManager {
	t.Helper()
	previousManager := GlobalNewSyncQueueManager
	previousPause := models.PauseSyncQueuesFunc
	previousResume := models.ResumeSyncQueuesFunc
	previousIsActive := models.IsStrmSyncTaskActiveFunc
	GlobalNewSyncQueueManager = nil
	t.Cleanup(func() {
		GlobalNewSyncQueueManager = previousManager
		models.PauseSyncQueuesFunc = previousPause
		models.ResumeSyncQueuesFunc = previousResume
		models.IsStrmSyncTaskActiveFunc = previousIsActive
	})
	return InitNewSyncQueueManager()
}

func TestManagerCheckTaskStatusByKeyAndCancelTaskByKey(t *testing.T) {
	manager := newTestSyncQueueManager(t)
	q115 := manager.getQueue(models.SourceType115)
	qLocal := manager.getQueue(models.SourceTypeLocal)
	q115.Pause()
	qLocal.Pause()
	cleanupTestSyncQueue(t, q115)
	cleanupTestSyncQueue(t, qLocal)

	if manager.CheckTaskStatusByKey("") != TaskStatusNone || manager.CheckTaskStatusByKey("missing-strm_sync") != TaskStatusNone {
		t.Fatal("不存在的任务 key 不应返回活跃状态")
	}
	if err := manager.CancelTaskByKey("missing-strm_sync"); err == nil {
		t.Fatal("取消不存在的任务 key 应返回错误")
	}

	waitingOutcomes := make(chan TaskOutcome, 2)
	manualTask := &NewSyncTask{
		ID:           0,
		SourcePathId: "manual-dir-1",
		SourceType:   models.SourceType115,
		TaskType:     SyncTaskTypeStrm,
		OnComplete:   func(outcome TaskOutcome) { waitingOutcomes <- outcome },
	}
	savedTask := &NewSyncTask{
		ID:         7,
		SourceType: models.SourceTypeLocal,
		TaskType:   SyncTaskTypeScrape,
		OnComplete: func(outcome TaskOutcome) { waitingOutcomes <- outcome },
	}
	if err := manager.AddSyncTask(manualTask); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddSyncTask(savedTask); err != nil {
		t.Fatal(err)
	}

	if got := manager.CheckTaskStatusByKey(manualTask.Key()); got != TaskStatusWaiting {
		t.Fatalf("manualTask 状态 = %d，期望 %d", got, TaskStatusWaiting)
	}
	if got := manager.CheckTaskStatusByKey(savedTask.Key()); got != TaskStatusWaiting {
		t.Fatalf("savedTask 状态 = %d，期望 %d", got, TaskStatusWaiting)
	}
	manager.mutex.RLock()
	routed115 := manager.taskRoutes[manualTask.Key()]
	routedLocal := manager.taskRoutes[savedTask.Key()]
	manager.mutex.RUnlock()
	if routed115 != models.SourceType115 || routedLocal != models.SourceTypeLocal {
		t.Fatalf("taskRoutes 记录错误：manual=%s saved=%s", routed115, routedLocal)
	}

	if err := manager.CancelTaskByKey(manualTask.Key()); err != nil {
		t.Fatalf("按 key 取消等待任务失败：%v", err)
	}
	select {
	case outcome := <-waitingOutcomes:
		if outcome != TaskCancelled {
			t.Fatalf("等待任务终态 = %s，期望 %s", outcome, TaskCancelled)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未收到等待任务取消回调")
	}
	if got := manager.CheckTaskStatusByKey(manualTask.Key()); got != TaskStatusNone {
		t.Fatalf("取消后状态 = %d，期望 %d", got, TaskStatusNone)
	}
	manager.mutex.RLock()
	_, stillRouted := manager.taskRoutes[manualTask.Key()]
	manager.mutex.RUnlock()
	if stillRouted {
		t.Fatal("等待任务取消后应清理 taskRoutes")
	}
	if got := manager.CheckTaskStatusByKey(savedTask.Key()); got != TaskStatusWaiting {
		t.Fatalf("无关任务状态受影响 = %d，期望 %d", got, TaskStatusWaiting)
	}

	// 验证运行中任务按 key 查询和取消。
	runCtx, runCancel := context.WithCancel(t.Context())
	defer runCancel()
	runningTask := &NewSyncTask{
		ID:           0,
		SourcePathId: "manual-running",
		SourceType:   models.SourceType115,
		TaskType:     SyncTaskTypeStrm,
		completion:   &taskCompletion{},
	}
	q115.mutex.Lock()
	q115.currentTask = runningTask
	q115.strmSync = &syncstrm.SyncStrm{Context: runCtx, Cancel: runCancel}
	q115.mutex.Unlock()
	manager.mutex.Lock()
	manager.taskRoutes[runningTask.Key()] = models.SourceType115
	manager.mutex.Unlock()
	t.Cleanup(func() {
		q115.mutex.Lock()
		q115.currentTask = nil
		q115.strmSync = nil
		q115.mutex.Unlock()
	})

	if got := manager.CheckTaskStatusByKey(runningTask.Key()); got != TaskStatusRunning {
		t.Fatalf("运行任务状态 = %d，期望 %d", got, TaskStatusRunning)
	}
	if err := manager.CancelTaskByKey(runningTask.Key()); err != nil {
		t.Fatalf("按 key 取消运行任务失败：%v", err)
	}
	if !runningTask.isCancelled() || !errors.Is(runCtx.Err(), context.Canceled) {
		t.Fatalf("运行任务上下文未取消：isCancelled=%v ctxErr=%v", runningTask.isCancelled(), runCtx.Err())
	}
}

func TestResumePumpsOverflowWaitingTasksWhenTaskChanHasCancelledSlots(t *testing.T) {
	queue := NewQueuePerType(models.SourceType115)
	queue.taskChan = make(chan *NewSyncTask, 3)
	cleanupTestSyncQueue(t, queue)

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(releaseFirst) }) })

	executed := make(chan uint, 10)
	queue.testExecute = func(task *NewSyncTask) TaskOutcome {
		if task.ID == 1 {
			close(firstStarted)
			<-releaseFirst
			return TaskSucceeded
		}
		executed <- task.ID
		return TaskSucceeded
	}

	// 1. 启动任务 1 占住 processor，再向 cap=3 的 taskChan 塞满 3 个等待任务（2, 3, 4）。
	if err := queue.AddTask(&NewSyncTask{ID: 1, TaskType: SyncTaskTypeStrm}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("任务 1 未启动")
	}
	for _, id := range []uint{2, 3, 4} {
		if err := queue.AddTask(&NewSyncTask{ID: id, TaskType: SyncTaskTypeStrm}); err != nil {
			t.Fatalf("添加占位任务 %d 失败: %v", id, err)
		}
	}

	// 2. 暂停队列后取消 2, 3, 4：它们从 waitingQueue 移除，但 3 个失效指针仍占满 taskChan。
	queue.Pause()
	for _, id := range []uint{2, 3, 4} {
		if err := queue.CancelTask(id, SyncTaskTypeStrm); err != nil {
			t.Fatalf("取消任务 %d 失败: %v", id, err)
		}
	}

	// 3. 暂停态新增 3 个任务（101, 102, 103），waitingQueue 合法容纳全部 3 个。
	doneCh := make(chan uint, 3)
	for _, id := range []uint{101, 102, 103} {
		taskID := id
		if err := queue.AddTask(&NewSyncTask{
			ID:       taskID,
			TaskType: SyncTaskTypeStrm,
			OnComplete: func(outcome TaskOutcome) {
				if outcome == TaskSucceeded {
					doneCh <- taskID
				}
			},
		}); err != nil {
			t.Fatalf("暂停态添加新任务 %d 失败: %v", taskID, err)
		}
	}

	// 4. Resume 时 taskChan 仍被 3 个取消指针占满；释放任务 1 后 processor 消耗空槽并必须泵出全部 3 个等待任务。
	queue.Resume()
	releaseOnce.Do(func() { close(releaseFirst) })

	gotExecuted := make(map[uint]bool, 3)
	gotCompleted := make(map[uint]bool, 3)
	deadline := time.After(3 * time.Second)
	for len(gotCompleted) < 3 {
		select {
		case id := <-executed:
			gotExecuted[id] = true
		case id := <-doneCh:
			gotCompleted[id] = true
		case <-deadline:
			t.Fatalf("Resume 后等待任务被孤立未执行：executed=%v completed=%v status=%+v", gotExecuted, gotCompleted, queue.GetStatus())
		}
	}
	for _, id := range []uint{101, 102, 103} {
		if !gotCompleted[id] {
			t.Fatalf("任务 %d 未完成", id)
		}
	}
	if status := queue.GetStatus(); status["waiting_count"] != 0 {
		t.Fatalf("全部执行后 waiting_count=%v，期望 0", status["waiting_count"])
	}
}

func TestCancelTaskZeroAndCancelManualTask(t *testing.T) {
	t.Run("取消跨来源等待中的手动任务", func(t *testing.T) {
		manager := newTestSyncQueueManager(t)
		q115 := manager.getQueue(models.SourceType115)
		qLocal := manager.getQueue(models.SourceTypeLocal)
		q115.Pause()
		qLocal.Pause()
		cleanupTestSyncQueue(t, q115)
		cleanupTestSyncQueue(t, qLocal)

		if err := manager.CancelTask(0, SyncTaskTypeStrm); err == nil {
			t.Fatal("无手动任务时 CancelTask(0) 应返回错误")
		}

		outcomes := make(chan TaskOutcome, 4)
		manual115A := &NewSyncTask{ID: 0, SourcePathId: "115-a", SourceType: models.SourceType115, TaskType: SyncTaskTypeStrm, OnComplete: func(o TaskOutcome) { outcomes <- o }}
		manual115B := &NewSyncTask{ID: 0, SourcePathId: "115-b", SourceType: models.SourceType115, TaskType: SyncTaskTypeStrm, OnComplete: func(o TaskOutcome) { outcomes <- o }}
		manualLocal := &NewSyncTask{ID: 0, SourcePathId: "local-a", SourceType: models.SourceTypeLocal, TaskType: SyncTaskTypeStrm, OnComplete: func(o TaskOutcome) { outcomes <- o }}
		saved115 := &NewSyncTask{ID: 9, SourceType: models.SourceType115, TaskType: SyncTaskTypeStrm, OnComplete: func(o TaskOutcome) { outcomes <- o }}
		manualScrape := &NewSyncTask{ID: 0, SourcePathId: "scrape-a", SourceType: models.SourceTypeLocal, TaskType: SyncTaskTypeScrape, OnComplete: func(o TaskOutcome) { outcomes <- o }}

		for _, task := range []*NewSyncTask{manual115A, manual115B, manualLocal, saved115, manualScrape} {
			if err := manager.AddSyncTask(task); err != nil {
				t.Fatal(err)
			}
		}

		if err := manager.CancelTask(0, SyncTaskTypeStrm); err != nil {
			t.Fatalf("CancelTask(0, SyncTaskTypeStrm) 失败：%v", err)
		}

		for i := range 3 {
			select {
			case outcome := <-outcomes:
				if outcome != TaskCancelled {
					t.Fatalf("第 %d 个手动任务终态 = %s，期望 %s", i, outcome, TaskCancelled)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("等待第 %d 个手动任务取消回调超时", i)
			}
		}
		select {
		case unexpected := <-outcomes:
			t.Fatalf("非目标任务被意外取消：%s", unexpected)
		default:
		}

		for _, task := range []*NewSyncTask{manual115A, manual115B, manualLocal} {
			if got := manager.CheckTaskStatusByKey(task.Key()); got != TaskStatusNone {
				t.Fatalf("手动任务 %s 状态 = %d，期望 %d", task.Key(), got, TaskStatusNone)
			}
		}
		if got := manager.CheckTaskStatusByKey(saved115.Key()); got != TaskStatusWaiting {
			t.Fatalf("保存型任务不应被 CancelTask(0) 取消：status=%d", got)
		}
		if got := manager.CheckTaskStatusByKey(manualScrape.Key()); got != TaskStatusWaiting {
			t.Fatalf("其他任务类型不应被取消：status=%d", got)
		}
		if err := manager.CancelManualTask(SyncTaskTypeStrm); err == nil {
			t.Fatal("重复取消应返回未找到错误")
		}
	})

	t.Run("取消正在运行的手动STRM与刮削任务", func(t *testing.T) {
		manager := newTestSyncQueueManager(t)
		q115 := manager.getQueue(models.SourceType115)
		qLocal := manager.getQueue(models.SourceTypeLocal)
		q115.Pause()
		qLocal.Pause()
		cleanupTestSyncQueue(t, q115)
		cleanupTestSyncQueue(t, qLocal)

		strmCtx, strmCancel := context.WithCancel(t.Context())
		defer strmCancel()
		runningStrm := &NewSyncTask{
			ID:           0,
			SourcePathId: "running-manual-strm",
			SourceType:   models.SourceType115,
			TaskType:     SyncTaskTypeStrm,
			completion:   &taskCompletion{},
		}
		q115.mutex.Lock()
		q115.currentTask = runningStrm
		q115.strmSync = &syncstrm.SyncStrm{Context: strmCtx, Cancel: strmCancel}
		q115.mutex.Unlock()
		manager.mutex.Lock()
		manager.taskRoutes[runningStrm.Key()] = models.SourceType115
		manager.mutex.Unlock()

		waitingOutcome := make(chan TaskOutcome, 1)
		waitingStrm := &NewSyncTask{
			ID:           0,
			SourcePathId: "waiting-manual-strm",
			SourceType:   models.SourceType115,
			TaskType:     SyncTaskTypeStrm,
			OnComplete:   func(o TaskOutcome) { waitingOutcome <- o },
		}
		if err := manager.AddSyncTask(waitingStrm); err != nil {
			t.Fatal(err)
		}

		scraperWorker := scrape.NewScrape(&models.ScrapePath{SourceType: models.SourceTypeLocal})
		runningScrape := &NewSyncTask{
			ID:           0,
			SourcePathId: "running-manual-scrape",
			SourceType:   models.SourceTypeLocal,
			TaskType:     SyncTaskTypeScrape,
			completion:   &taskCompletion{},
		}
		qLocal.mutex.Lock()
		qLocal.currentTask = runningScrape
		qLocal.scrapeInstance = scraperWorker
		qLocal.mutex.Unlock()
		manager.mutex.Lock()
		manager.taskRoutes[runningScrape.Key()] = models.SourceTypeLocal
		manager.mutex.Unlock()
		t.Cleanup(func() {
			q115.mutex.Lock()
			q115.currentTask = nil
			q115.strmSync = nil
			q115.mutex.Unlock()
			qLocal.mutex.Lock()
			qLocal.currentTask = nil
			qLocal.scrapeInstance = nil
			qLocal.mutex.Unlock()
			scraperWorker.Cancel()
		})

		if err := manager.CancelTask(0, SyncTaskTypeStrm); err != nil {
			t.Fatalf("CancelTask(0, SyncTaskTypeStrm) 取消运行任务失败：%v", err)
		}
		if !runningStrm.isCancelled() || !errors.Is(strmCtx.Err(), context.Canceled) {
			t.Fatalf("运行中手动 STRM 任务上下文未取消：isCancelled=%v ctxErr=%v", runningStrm.isCancelled(), strmCtx.Err())
		}
		select {
		case outcome := <-waitingOutcome:
			if outcome != TaskCancelled {
				t.Fatalf("同类型等待手动任务终态 = %s，期望 %s", outcome, TaskCancelled)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("同类型等待手动任务未取消")
		}
		if runningScrape.isCancelled() {
			t.Fatal("取消 STRM 手动任务不应影响刮削手动任务")
		}

		if err := manager.CancelManualTask(SyncTaskTypeScrape); err != nil {
			t.Fatalf("CancelManualTask(SyncTaskTypeScrape) 取消运行任务失败：%v", err)
		}
		if !runningScrape.isCancelled() {
			t.Fatal("运行中手动刮削任务未标记取消")
		}
	})
}

func TestCrossAccountConcurrentAndSameAccountSerialExecution(t *testing.T) {
	started := make(chan uint, 8)
	releaseAcc1 := make(chan struct{})
	releaseAcc2 := make(chan struct{})
	var releaseOnce1, releaseOnce2 sync.Once
	t.Cleanup(func() {
		releaseOnce1.Do(func() { close(releaseAcc1) })
		releaseOnce2.Do(func() { close(releaseAcc2) })
	})

	manager := &NewSyncQueueManager{
		queues:            make(map[models.SourceType]*NewSyncQueuePerType),
		accountQueues:     make(map[accountQueueKey]*NewSyncQueuePerType),
		taskRoutes:        make(map[string]models.SourceType),
		accountTaskRoutes: make(map[string]accountQueueKey),
		execSem:           make(chan struct{}, defaultMaxConcurrentSyncTasks),
		testExecute: func(task *NewSyncTask) TaskOutcome {
			started <- task.ID
			switch task.AccountId {
			case 1:
				<-releaseAcc1
			case 2:
				<-releaseAcc2
			}
			return TaskSucceeded
		},
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := manager.StopAllContext(ctx); err != nil {
			t.Error(err)
		}
	})

	acc1First := &NewSyncTask{ID: 101, AccountId: 1, SourceType: models.SourceType115, TaskType: SyncTaskTypeStrm}
	acc1Second := &NewSyncTask{ID: 102, AccountId: 1, SourceType: models.SourceType115, TaskType: SyncTaskTypeStrm}
	acc2First := &NewSyncTask{ID: 201, AccountId: 2, SourceType: models.SourceType115, TaskType: SyncTaskTypeStrm}

	for _, task := range []*NewSyncTask{acc1First, acc1Second, acc2First} {
		if err := manager.AddSyncTask(task); err != nil {
			t.Fatalf("入队失败 %+v: %v", task, err)
		}
	}

	// 同来源不同账号应并发开始：101 与 201 都应立即启动，而同账号的 102 必须等待 101 完成。
	gotFirstTwo := map[uint]bool{}
	for range 2 {
		select {
		case id := <-started:
			gotFirstTwo[id] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("同来源跨账号任务未并发执行，已启动=%v", gotFirstTwo)
		}
	}
	if !gotFirstTwo[101] || !gotFirstTwo[201] {
		t.Fatalf("期望 101 与 201 并发启动，实际=%v", gotFirstTwo)
	}
	select {
	case id := <-started:
		t.Fatalf("同账号第二任务 %d 不应提前并发执行", id)
	case <-time.After(80 * time.Millisecond):
	}

	if got := manager.CheckTaskStatusByKey(acc1Second.Key()); got != TaskStatusWaiting {
		t.Fatalf("同账号排队任务状态 = %d，期望 %d", got, TaskStatusWaiting)
	}

	prevGlobal := GlobalNewSyncQueueManager
	GlobalNewSyncQueueManager = manager
	t.Cleanup(func() { GlobalNewSyncQueueManager = prevGlobal })
	if got := CheckNewTaskStatusBySource(101, SyncTaskTypeStrm, models.SourceType115); got != TaskStatusRunning {
		t.Fatalf("按来源查询账号1运行任务状态 = %d，期望 %d", got, TaskStatusRunning)
	}
	if got := CheckNewTaskStatusBySource(102, SyncTaskTypeStrm, models.SourceType115); got != TaskStatusWaiting {
		t.Fatalf("按来源查询账号1排队任务状态 = %d，期望 %d", got, TaskStatusWaiting)
	}

	releaseOnce1.Do(func() { close(releaseAcc1) })
	select {
	case id := <-started:
		if id != 102 {
			t.Fatalf("账号1释放后启动任务 ID=%d，期望 102", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("同账号后续任务 102 未在 101 完成后启动")
	}
	releaseOnce2.Do(func() { close(releaseAcc2) })
}

func TestNewSyncQueueManagerEnforcesProcessConcurrencyCap(t *testing.T) {
	var active atomic.Int32
	var maxActive atomic.Int32
	entered := make(chan uint, 8)
	releaseSlots := make(chan struct{}, 8)
	outcomes := make(chan TaskOutcome, 8)

	manager := &NewSyncQueueManager{
		queues:            make(map[models.SourceType]*NewSyncQueuePerType),
		accountQueues:     make(map[accountQueueKey]*NewSyncQueuePerType),
		taskRoutes:        make(map[string]models.SourceType),
		accountTaskRoutes: make(map[string]accountQueueKey),
		execSem:           make(chan struct{}, defaultMaxConcurrentSyncTasks),
		testExecute: func(task *NewSyncTask) TaskOutcome {
			cur := active.Add(1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			entered <- task.ID
			<-releaseSlots
			active.Add(-1)
			return TaskSucceeded
		},
	}
	t.Cleanup(func() {
		close(releaseSlots)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := manager.StopAllContext(ctx); err != nil {
			t.Error(err)
		}
	})

	for accountID := uint(1); accountID <= 6; accountID++ {
		task := &NewSyncTask{
			ID:         accountID * 10,
			AccountId:  accountID,
			SourceType: models.SourceType115,
			TaskType:   SyncTaskTypeStrm,
			OnComplete: func(o TaskOutcome) { outcomes <- o },
		}
		if err := manager.AddSyncTask(task); err != nil {
			t.Fatalf("入队账号 %d 失败: %v", accountID, err)
		}
	}

	activeIDs := make(map[uint]bool, defaultMaxConcurrentSyncTasks)
	for range defaultMaxConcurrentSyncTasks {
		select {
		case id := <-entered:
			activeIDs[id] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("未达到并发上限 %d，当前活跃=%d", defaultMaxConcurrentSyncTasks, active.Load())
		}
	}
	select {
	case extra := <-entered:
		t.Fatalf("超过进程级并发上限 %d，额外任务 %d 已启动", defaultMaxConcurrentSyncTasks, extra)
	case <-time.After(80 * time.Millisecond):
	}
	if got := active.Load(); got != defaultMaxConcurrentSyncTasks {
		t.Fatalf("活跃任务数 = %d，期望 %d", got, defaultMaxConcurrentSyncTasks)
	}

	var waitingID uint
	for _, id := range []uint{10, 20, 30, 40, 50, 60} {
		if !activeIDs[id] {
			waitingID = id
			break
		}
	}
	if waitingID == 0 {
		t.Fatalf("未找到信号量等待中的任务，活跃任务=%v", activeIDs)
	}

	// 队列在信号量等待期间仍可取消，且不泄露信号量名额。
	if err := manager.CancelTaskByKey(fmt.Sprintf("%d-strm_sync", waitingID)); err != nil {
		t.Fatalf("取消信号量等待中的任务失败：%v", err)
	}
	select {
	case o := <-outcomes:
		if o != TaskCancelled {
			t.Fatalf("被取消任务终态 = %s，期望 %s", o, TaskCancelled)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("被取消任务未收到终态回调")
	}

	// 释放一个在途名额，第 5 个账号任务应补位进入，且全过程最大并发不超过 4。
	releaseSlots <- struct{}{}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("释放名额后等待中的第 5 个账号任务未启动")
	}
	for range 4 {
		releaseSlots <- struct{}{}
	}
	for range 5 {
		select {
		case o := <-outcomes:
			if o != TaskSucceeded {
				t.Fatalf("完成任务终态 = %s，期望 %s", o, TaskSucceeded)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("等待其余任务完成超时")
		}
	}
	if max := maxActive.Load(); max > defaultMaxConcurrentSyncTasks {
		t.Fatalf("最大并发数超过上限 %d：got=%d", defaultMaxConcurrentSyncTasks, max)
	}
}
