package synccron

import (
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	syncstrm "qmediasync/internal/strm/sync"
	"qmediasync/internal/transfer"
)

type pausedLogWriter struct{ entered, release chan struct{} }

func (w pausedLogWriter) Write(data []byte) (int, error) {
	if strings.Contains(string(data), "暂停队列：") {
		close(w.entered)
		<-w.release
	}
	return len(data), nil
}

func TestSlowQueueLogDoesNotHoldLifecycleLocks(t *testing.T) {
	old := helpers.AppLogger
	oldLevel := helpers.ConfiguredLogLevel()
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	defer helpers.SetGlobalLogLevel(oldLevel)
	writer := pausedLogWriter{entered: make(chan struct{}), release: make(chan struct{})}
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(writer, "", 0)}
	defer func() { helpers.AppLogger = old }()
	manager := &NewSyncQueueManager{queues: make(map[models.SourceType]*NewSyncQueuePerType)}
	queue := manager.getQueue(models.SourceTypeLocal)
	paused := make(chan struct{})
	go func() { manager.PauseAll(); close(paused) }()
	<-writer.entered
	stopped := make(chan error, 1)
	go func() { stopped <- manager.StopAllContext(t.Context()) }()
	var failure string
	returned := false
	select {
	case err := <-stopped:
		returned = true
		if err != nil {
			failure = err.Error()
		}
	case <-time.After(time.Second):
		failure = "慢日志占用队列或管理器生命周期锁"
	}
	close(writer.release)
	<-paused
	if failure != "" {
		if !returned {
			<-stopped
		}
		t.Fatal(failure)
	}
	if queue.GetStatus()["status"] != QueueStatusStopped {
		t.Fatal("迟到暂停复活已停止队列")
	}
}

func TestStoppedManagerCannotCreateAnotherSourceQueue(t *testing.T) {
	manager := &NewSyncQueueManager{queues: make(map[models.SourceType]*NewSyncQueuePerType)}
	first := manager.getQueue(models.SourceTypeLocal)
	first.Pause()
	results := make(chan TaskOutcome, 1)
	if err := manager.AddSyncTask(&NewSyncTask{ID: 1, SourceType: models.SourceTypeLocal, TaskType: SyncTaskTypeStrm, OnComplete: func(result TaskOutcome) { results <- result }}); err != nil {
		t.Fatal(err)
	}
	if err := manager.StopAllContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if result := <-results; result != TaskCancelled {
		t.Fatal(result)
	}
	if err := manager.AddSyncTask(&NewSyncTask{ID: 2, SourceType: models.SourceType115, TaskType: SyncTaskTypeStrm}); err == nil {
		t.Fatal("停止后通过新来源复活队列")
	}
}

func TestQueueReportsEachAcceptedExecutionOnce(t *testing.T) {
	q := NewQueuePerType(models.SourceTypeLocal)
	q.Pause()
	cleanupTestSyncQueue(t, q)
	outcomes := make(chan TaskOutcome, 4)
	task := &NewSyncTask{ID: 1, TaskType: SyncTaskTypeStrm, OnComplete: func(result TaskOutcome) { outcomes <- result }}
	if err := q.AddTask(task); err != nil {
		t.Fatal(err)
	}
	rejected := &NewSyncTask{ID: 1, TaskType: SyncTaskTypeStrm, OnComplete: func(TaskOutcome) { t.Error("拒绝项不应产生终结") }}
	if err := q.AddTask(rejected); err == nil {
		t.Fatal("重复任务未拒绝")
	}
	if err := q.CancelTask(1, SyncTaskTypeStrm); err != nil {
		t.Fatal(err)
	}
	if result := <-outcomes; result != TaskCancelled {
		t.Fatal(result)
	}
	// 同目录的新执行有自己的观察句柄，不吸收旧任务结果。
	next := &NewSyncTask{ID: 1, TaskType: SyncTaskTypeStrm, OnComplete: func(result TaskOutcome) { outcomes <- result }}
	if err := q.AddTask(next); err != nil {
		t.Fatal(err)
	}
	q.Stop()
	q.Stop()
	if result := <-outcomes; result != TaskCancelled {
		t.Fatal(result)
	}
	select {
	case result := <-outcomes:
		t.Fatalf("重复终结：%s", result)
	default:
	}
	if err := q.AddTask(&NewSyncTask{ID: 2}); err == nil {
		t.Fatal("停止后仍能入队")
	}
}

func TestQueueCompletesImmediateFailuresWithoutPolling(t *testing.T) {
	q := NewQueuePerType(models.SourceTypeLocal)
	cleanupTestSyncQueue(t, q)
	outcomes := make(chan TaskOutcome, 50)
	for i := range 50 {
		task := &NewSyncTask{ID: uint(i + 1), TaskType: SyncTaskType("unknown"), OnComplete: func(result TaskOutcome) { outcomes <- result }}
		if err := q.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	for range 50 {
		select {
		case result := <-outcomes:
			if result != TaskFailed {
				t.Fatal(result)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("提前退出遗漏结果")
		}
	}
}

type terminalLogWriter struct {
	message          string
	entered, release chan struct{}
}

func (w terminalLogWriter) Write(data []byte) (int, error) {
	if strings.Contains(string(data), w.message) {
		close(w.entered)
		<-w.release
	}
	return len(data), nil
}

func TestQueueLateCancellationPreservesTerminalOutcome(t *testing.T) {
	mode := os.Getenv("QMS_TEST_QUEUE_TERMINAL")
	if mode == "" {
		// 后台账本停止不可逆，子进程隔离它与本包其他队列用例。
		for _, mode := range []string{"完成后取消", "完成后停止", "失败后取消"} {
			t.Run(mode, func(t *testing.T) {
				binary, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				command := exec.CommandContext(t.Context(), binary, "-test.run=^TestQueueLateCancellationPreservesTerminalOutcome$", "-test.timeout=20s")
				command.Env = append(os.Environ(), "QMS_TEST_QUEUE_TERMINAL="+mode)
				if output, err := command.CombinedOutput(); err != nil {
					t.Fatalf("%v\n%s", err, output)
				}
			})
		}
		return
	}

	conn, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "terminal.sqlite")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	db.Db = conn
	if err := conn.AutoMigrate(&models.Settings{}, &models.Account{}, &models.SyncPath{}, &models.Sync{}, &models.SyncFile{}, &models.DbDownloadTask{}, &models.DbUploadTask{}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.Settings{}).Error; err != nil {
		t.Fatal(err)
	}
	helpers.ConfigDir = t.TempDir()
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	transfer.DefaultDownloadQueue, transfer.DefaultUploadQueue = transfer.NewDownloadQueue(1), transfer.NewUploadQueue(1)
	wantStatus, wantOutcome := models.SyncStatusCompleted, TaskSucceeded
	writer := terminalLogWriter{message: "STRM 同步任务执行成功", entered: make(chan struct{}), release: make(chan struct{})}
	root := t.TempDir()
	if mode == "失败后取消" {
		root = filepath.Join(root, "missing")
		wantStatus, wantOutcome = models.SyncStatusFailed, TaskFailed
		writer.message = "STRM 同步任务执行失败"
	}
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(writer, "", 0)}
	path := models.SyncPath{SourceType: models.SourceTypeLocal, RemotePath: root, LocalPath: t.TempDir()}
	if err := conn.Create(&path).Error; err != nil {
		t.Fatal(err)
	}
	queue := NewQueuePerType(models.SourceTypeLocal)
	released := false
	t.Cleanup(func() {
		if !released {
			close(writer.release)
		}
		queue.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if queue.processorDone != nil {
			select {
			case <-queue.processorDone:
			case <-ctx.Done():
				t.Error(ctx.Err())
			}
		}
		if err := syncstrm.StopSyncBackgroundService(ctx); err != nil {
			t.Error(err)
		}
	})
	outcomes := make(chan TaskOutcome, 1)
	if err := queue.AddTask(&NewSyncTask{ID: path.ID, TaskType: SyncTaskTypeStrm, SourceType: path.SourceType, OnComplete: func(result TaskOutcome) { outcomes <- result }}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-writer.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("执行器没有发布终态")
	}
	var persisted models.Sync
	if err := conn.Where("sync_path_id = ?", path.ID).First(&persisted).Error; err != nil || persisted.Status != wantStatus {
		t.Fatalf("真实生成终态=%v，期望=%v：%v", persisted.Status, wantStatus, err)
	}
	if mode == "完成后停止" {
		queue.Stop()
	} else if err := queue.CancelTask(path.ID, SyncTaskTypeStrm); err != nil {
		t.Fatal(err)
	}
	close(writer.release)
	released = true
	select {
	case result := <-outcomes:
		if result != wantOutcome {
			t.Fatalf("迟到取消将 %s 改成 %s", wantOutcome, result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("终态结果未送达")
	}
}
