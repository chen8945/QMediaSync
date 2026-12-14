package transfer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/gorm"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type controlledUpload115Runner struct {
	started  chan uint
	release  map[uint]chan struct{}
	stopped  chan struct{}
	stopOnce sync.Once
}

func (runner *controlledUpload115Runner) Upload(_ context.Context, task *models.DbUploadTask, _ *v115open.OpenClient) (Upload115TaskResult, error) {
	select {
	case runner.started <- task.ID:
	case <-runner.stopped:
		return Upload115TaskResult{}, nil
	}
	select {
	case <-runner.release[task.ID]:
	case <-runner.stopped:
	}
	return Upload115TaskResult{UploadResult: models.UploadResultRapidUpload}, nil
}

func (runner *controlledUpload115Runner) unblockAll() {
	runner.stopOnce.Do(func() { close(runner.stopped) })
}

func setupUploadQueueTest(t *testing.T, concurrency, taskCount int) (*UploadQueue, *controlledUpload115Runner, []*models.DbUploadTask) {
	t.Helper()
	oldDB := db.Db
	setupUpload115ProcessedTestDB(t)
	sqlDB, err := db.Db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = oldDB
	})
	if err := db.Db.AutoMigrate(&models.Account{}); err != nil {
		t.Fatal(err)
	}
	account := &models.Account{SourceType: models.SourceType115, Name: "上传队列测试"}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	localPath := filepath.Join(t.TempDir(), "movie.nfo")
	if err := os.WriteFile(localPath, []byte("movie"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &controlledUpload115Runner{
		started: make(chan uint, taskCount+models.MaxUploadThreads),
		release: make(map[uint]chan struct{}),
		stopped: make(chan struct{}),
	}
	tasks := make([]*models.DbUploadTask, 0, taskCount)
	for i := range taskCount {
		task := &models.DbUploadTask{
			AccountId:      account.ID,
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			Status:         models.UploadStatusPending,
			LocalFullPath:  localPath,
			RemoteFullPath: fmt.Sprintf("/remote/%d.nfo", i),
			FileName:       fmt.Sprintf("%d.nfo", i),
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
		runner.release[task.ID] = make(chan struct{})
	}
	SetUpload115RunnerForTesting(t, runner)
	queue := NewUploadQueue(concurrency)
	t.Cleanup(func() {
		queue.Stop()
		runner.unblockAll()
		queue.workers.Wait()
	})
	return queue, runner, tasks
}

func expectStartedUploads(t *testing.T, runner *controlledUpload115Runner, want ...uint) {
	t.Helper()
	synctest.Wait()
	var got []uint
	for len(runner.started) > 0 {
		got = append(got, <-runner.started)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("新开始上传的任务 = %v，期望 %v", got, want)
	}
}

func TestUploadClaimsPendingTaskOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, runner, tasks := setupUploadQueueTest(t, 1, 1)
		var uploads sync.WaitGroup
		defer func() {
			runner.unblockAll()
			uploads.Wait()
		}()
		for range models.MaxUploadThreads {
			copy := *tasks[0]
			uploads.Go(copy.Upload)
		}
		expectStartedUploads(t, runner, tasks[0].ID)
		close(runner.release[tasks[0].ID])
		uploads.Wait()
		// 仍持有 pending 状态的旧副本也不能重传已经完成的任务。
		tasks[0].Upload()
		expectStartedUploads(t, runner)
		var got models.DbUploadTask
		if err := db.Db.First(&got, tasks[0].ID).Error; err != nil {
			t.Fatal(err)
		}
		if got.Status != models.UploadStatusCompleted {
			t.Fatalf("任务状态 = %s，期望 completed", got.Status.String())
		}
	})
}

func TestUploadSkipsStalePendingCopies(t *testing.T) {
	for _, status := range []models.UploadStatus{models.UploadStatusUploading, models.UploadStatusCompleted, models.UploadStatusFailed, models.UploadStatusCancelled, models.UploadStatusRemoteCompletedPendingFinalize, models.UploadStatusRemoteCompletedFinalizing} {
		t.Run(status.String(), func(t *testing.T) {
			setupUpload115ProcessedTestDB(t)
			task := &models.DbUploadTask{Status: models.UploadStatusPending, LocalFullPath: "/missing/upload-test.nfo"}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Model(task).Update("status", status).Error; err != nil {
				t.Fatal(err)
			}
			task.Status = models.UploadStatusPending
			task.Upload()
			var got models.DbUploadTask
			if err := db.Db.First(&got, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if got.Status != status || got.Error != "" {
				t.Fatalf("旧副本不应改变当前任务：status=%s error=%q", got.Status.String(), got.Error)
			}
		})
	}
}

func TestUploadQueueFinalizesWithoutRetransfer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		queue, runner, tasks := setupUploadQueueTest(t, 2, 1)
		if err := db.Db.Model(tasks[0]).Updates(map[string]any{
			"status":          models.UploadStatusRemoteCompletedPendingFinalize,
			"local_full_path": "/missing/upload-test.nfo",
		}).Error; err != nil {
			t.Fatal(err)
		}
		queue.Start()
		time.Sleep(time.Second)
		expectStartedUploads(t, runner)
		var got models.DbUploadTask
		if err := db.Db.First(&got, tasks[0].ID).Error; err != nil {
			t.Fatal(err)
		}
		if got.Status != models.UploadStatusCompleted {
			t.Fatalf("收尾任务状态 = %s，期望不重新传输即可完成", got.Status.String())
		}
	})
}

func TestUploadQueueShutdownCancelsFinalizeClaimSQL(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	task := &models.DbUploadTask{Status: models.UploadStatusRemoteCompletedPendingFinalize}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	const callback = "test:block_upload_finalize_claim"
	if err := db.Db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		updates, ok := tx.Statement.Dest.(map[string]any)
		if !ok || tx.Statement.Table != "upload_tasks" || updates["status"] != models.UploadStatusRemoteCompletedFinalizing {
			return
		}
		entered <- struct{}{}
		select {
		case <-tx.Statement.Context.Done():
			tx.AddError(tx.Statement.Context.Err())
		case <-release:
		}
	}); err != nil {
		t.Fatal(err)
	}
	queue := NewUploadQueue(1)
	t.Cleanup(func() {
		unblock()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := queue.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		db.Db.Callback().Update().Remove(callback)
	})
	queue.Start()
	queue.Signal()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("上传未进入收尾领取")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := queue.Shutdown(ctx); err != nil {
		t.Fatalf("最终停止没有取消收尾领取SQL：%v", err)
	}
	var stored models.DbUploadTask
	if err := db.Db.First(&stored, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Status != models.UploadStatusRemoteCompletedPendingFinalize {
		t.Fatalf("取消收尾不能重新传输文件：%s", stored.Status.String())
	}
}

type upload115HTTPRunner struct{ client *v115open.OpenClient }

func (runner upload115HTTPRunner) Upload(ctx context.Context, task *models.DbUploadTask, _ *v115open.OpenClient) (Upload115TaskResult, error) {
	return Open115UploadRunner{}.Upload(ctx, task, runner.client)
}

type upload115HTTPTransport func(*http.Request) (*http.Response, error)

func (transport upload115HTTPTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func buildTestUpload115LocalFileInfo(t *testing.T, filePath string, fileName string) Upload115LocalFileInfo {
	t.Helper()
	stat, err := os.Stat(filePath)
	if err != nil {
		t.Fatal(err)
	}
	fileSha1, err := helpers.FileSHA1(filePath)
	if err != nil {
		t.Fatal(err)
	}
	preid, err := helpers.FileSHA1Partial(filePath, 0, 128*1024-1)
	if err != nil {
		t.Fatal(err)
	}
	mtime := stat.ModTime().UTC().UnixMilli()
	return Upload115LocalFileInfo{
		FileName:       fileName,
		FileSize:       stat.Size(),
		LocalMtime:     mtime,
		LocalSignature: fmt.Sprintf("%d:%d:%s:%s", stat.Size(), mtime, fileSha1, preid),
		FileSha1:       fileSha1,
		Preid:          preid,
	}
}

func TestUploadQueueShutdownPreserves115ResumeCheckpoint(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&models.Account{}); err != nil {
		t.Fatal(err)
	}
	account := &models.Account{SourceType: models.SourceType115, Name: "续传关闭测试"}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	localPath := filepath.Join(t.TempDir(), "movie.nfo")
	if err := os.WriteFile(localPath, make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	info := buildTestUpload115LocalFileInfo(t, localPath, "movie.nfo")
	task := &models.DbUploadTask{
		AccountId: account.ID, Source: models.UploadSourceStrm, SourceType: models.SourceType115,
		Status: models.UploadStatusPending, LocalFullPath: localPath, FileName: info.FileName,
		RemoteFullPath: "/remote/movie.nfo", RemotePathId: "100", UploadedBytes: 512,
		RetryCount: 1,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	session := &models.UploadSession{
		UploadTaskId: task.ID, AccountId: account.ID, LocalFullPath: localPath,
		FileName: info.FileName, FileSize: info.FileSize, LocalMtime: info.LocalMtime,
		LocalSignature: info.LocalSignature, FileSha1: info.FileSha1, Preid: info.Preid,
		ParentFileId: "100", PickCode: "pick-1", Bucket: "bucket-1", Object: "object-1",
		UploadId: "upload-1", PartSize: 256, TotalParts: 4, UploadedBytes: 512,
		UploadedParts: 2, LastPartNumber: 2, LastPartEtag: "etag-2",
		Status: models.UploadSessionStatusMultipart, ResumeState: models.UploadResumeStateNewSession,
	}
	if err := session.Save(); err != nil {
		t.Fatal(err)
	}
	resuming, requestDone, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := r.ParseForm(); err != nil {
			t.Error(err)
			return
		}
		switch r.URL.Path {
		case "/open/folder/get_info":
			if r.Method == http.MethodGet {
				fmt.Fprint(w, `{"state":true,"data":{"file_id":"100"}}`)
			} else {
				fmt.Fprint(w, `{"state":true,"data":{}}`)
			}
		case "/open/upload/resume":
			if r.Form.Get("pick_code") != "pick-1" {
				t.Errorf("续传请求未复用原 PickCode：%q", r.Form.Get("pick_code"))
			}
			close(resuming)
			defer close(requestDone)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		default:
			t.Errorf("取消续传不应重新初始化上传：%s", r.URL.Path)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	client := v115open.NewClient(account.ID, "", "test-token", "")
	client.SetTransport(upload115HTTPTransport(func(request *http.Request) (*http.Response, error) {
		request = request.Clone(request.Context())
		request.URL.Scheme, request.URL.Host = serverURL.Scheme, serverURL.Host
		return transport.RoundTrip(request)
	}))
	SetUpload115RunnerForTesting(t, upload115HTTPRunner{client: client})
	queue := NewUploadQueue(1)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := queue.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		unblock()
		server.Close()
		transport.CloseIdleConnections()
	})
	queue.Start()
	queue.Signal()
	select {
	case <-resuming:
	case <-time.After(3 * time.Second):
		t.Fatal("上传未进入真实续传请求")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := queue.Shutdown(ctx); err != nil {
		t.Fatalf("关闭队列未取消续传请求：%v", err)
	}
	select {
	case <-requestDone:
	case <-time.After(time.Second):
		t.Fatal("续传 HTTP 请求仍未退出")
	}
	got, err := models.GetUploadSessionByUploadTaskId(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.UploadId != session.UploadId || got.PartSize != session.PartSize || got.TotalParts != session.TotalParts ||
		got.UploadedBytes != session.UploadedBytes || got.UploadedParts != session.UploadedParts ||
		got.LastPartNumber != session.LastPartNumber || got.LastPartEtag != session.LastPartEtag || got.PickCode != session.PickCode {
		t.Fatalf("正常关闭丢失了有效上传 checkpoint：%+v", got)
	}
	if got.ResumeState != models.UploadResumeStateResumedSession || got.Status != models.UploadSessionStatusMultipart {
		t.Fatalf("正常关闭不能将续传会话标为失效：%s/%s", got.ResumeState, got.Status)
	}
	var stored models.DbUploadTask
	if err := db.Db.First(&stored, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Status != models.UploadStatusPending || stored.UploadedBytes != session.UploadedBytes ||
		stored.RetryCount != 1 || stored.Error != "" || stored.StartTime != 0 || stored.EndTime != 0 {
		t.Fatalf("取消上传应保留进度和重试预算回到 pending：%+v", stored)
	}
}

func TestUploadQueueFinalizeFailureBacksOffAndAvoidsHeadOfLineStarvation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupTransferTestDB(t)
		account := &models.Account{SourceType: models.SourceType115, Name: "finalize-backoff-test"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		localPath := filepath.Join(t.TempDir(), "second.nfo")
		if err := os.WriteFile(localPath, []byte("second-payload"), 0o600); err != nil {
			t.Fatal(err)
		}

		// Task 1: lowest ID, already remote-completed pending finalize (status 5).
		task1 := &models.DbUploadTask{
			AccountId:      account.ID,
			SyncPathId:     1,
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			Status:         models.UploadStatusRemoteCompletedPendingFinalize,
			LocalFullPath:  "/missing/must-not-reupload.mkv",
			RemoteFullPath: "/remote/first.mkv",
			RemotePathId:   "parent-1",
			RemoteFileId:   "remote-file-1",
			RemotePickCode: "remote-pick-1",
			FileName:       "first.mkv",
			FileSize:       1024,
			UploadResult:   models.UploadResultMultipartUploaded,
		}
		if err := db.Db.Create(task1).Error; err != nil {
			t.Fatal(err)
		}

		// Task 2: higher ID, ordinary pending upload behind Task 1.
		task2 := &models.DbUploadTask{
			AccountId:      account.ID,
			SyncPathId:     1,
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			Status:         models.UploadStatusPending,
			LocalFullPath:  localPath,
			RemoteFullPath: "/remote/second.nfo",
			RemotePathId:   "parent-1",
			FileName:       "second.nfo",
			FileSize:       14,
		}
		if err := db.Db.Create(task2).Error; err != nil {
			t.Fatal(err)
		}

		runner := &controlledUpload115Runner{
			started: make(chan uint, 4),
			release: map[uint]chan struct{}{
				task1.ID: make(chan struct{}),
				task2.ID: make(chan struct{}),
			},
			stopped: make(chan struct{}),
		}
		SetUpload115RunnerForTesting(t, runner)

		var failTask1Finalize atomic.Bool
		failTask1Finalize.Store(true)
		var task1FinalizeAttempts atomic.Int32
		const failStrmCB = "test:fail_task1_strm_enqueue"
		if err := db.Db.Callback().Create().Before("gorm:create").Register(failStrmCB, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "strm_generation_tasks" {
				return
			}
			if strmTask, ok := tx.Statement.Dest.(*models.StrmGenerationTask); ok && strmTask.UploadTaskId == task1.ID {
				task1FinalizeAttempts.Add(1)
				if failTask1Finalize.Load() {
					tx.AddError(errors.New("persistent finalize failure for task1"))
				}
			}
		}); err != nil {
			t.Fatal(err)
		}

		queue := NewUploadQueue(1)
		t.Cleanup(func() {
			runner.unblockAll()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := queue.Shutdown(ctx); err != nil {
				t.Error(err)
			}
			_ = db.Db.Callback().Create().Remove(failStrmCB)
		})

		queue.Start()
		queue.Signal()
		synctest.Wait()

		// (a) Under UploadThreads = 1, Task 1 fails finalize #1 -> enters 2s backoff -> Task 2 dispatches immediately!
		if got := task1FinalizeAttempts.Load(); got != 1 {
			t.Fatalf("Task 1 首次收尾尝试次数 = %d，期望 1", got)
		}
		expectStartedUploads(t, runner, task2.ID)
		close(runner.release[task2.ID])
		synctest.Wait()

		var storedTask2 models.DbUploadTask
		if err := db.Db.First(&storedTask2, task2.ID).Error; err != nil {
			t.Fatal(err)
		}
		if storedTask2.Status != models.UploadStatusCompleted {
			t.Fatalf("队列后续待上传任务 Task 2 状态 = %s，期望立即完成而不被 status-5 队头饿死", storedTask2.Status.String())
		}

		// During Task 1's 2s cooldown window, Task 1 must NOT busy-loop.
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		if got := task1FinalizeAttempts.Load(); got != 1 {
			t.Fatalf("2s 退避窗口内 Task 1 收尾尝试次数 = %d，期望保持 1（不得忙循环）", got)
		}

		// Once 2s expires, coalesced wakeup timer fires -> attempt #2 fails -> enters 4s backoff.
		time.Sleep(600 * time.Millisecond)
		synctest.Wait()
		if got := task1FinalizeAttempts.Load(); got != 2 {
			t.Fatalf("2s 退避到期后 Task 1 收尾尝试次数 = %d，期望 2", got)
		}

		// During the 4s cooldown window, Task 1 must NOT retry early.
		time.Sleep(3500 * time.Millisecond)
		synctest.Wait()
		if got := task1FinalizeAttempts.Load(); got != 2 {
			t.Fatalf("4s 退避窗口内 Task 1 收尾尝试次数 = %d，期望保持 2", got)
		}

		// (b) Clear the underlying error; once 4s expires, Task 1 finalizes cleanly without re-uploading.
		failTask1Finalize.Store(false)
		time.Sleep(600 * time.Millisecond)
		synctest.Wait()

		if got := task1FinalizeAttempts.Load(); got != 3 {
			t.Fatalf("错误恢复且退避到期后 Task 1 收尾尝试次数 = %d，期望 3", got)
		}
		expectStartedUploads(t, runner)

		var storedTask1 models.DbUploadTask
		if err := db.Db.First(&storedTask1, task1.ID).Error; err != nil {
			t.Fatal(err)
		}
		if storedTask1.Status != models.UploadStatusCompleted {
			t.Fatalf("Task 1 恢复后状态 = %s，期望 completed", storedTask1.Status.String())
		}
		var strmCount int64
		if err := db.Db.Model(&models.StrmGenerationTask{}).Where("upload_task_id = ?", task1.ID).Count(&strmCount).Error; err != nil {
			t.Fatal(err)
		}
		if strmCount != 1 {
			t.Fatalf("Task 1 收尾后 STRM 任务数 = %d，期望 1", strmCount)
		}
		queue.finalizeMu.Lock()
		remainingBackoff := len(queue.finalizeBackoff)
		queue.finalizeMu.Unlock()
		if remainingBackoff != 0 {
			t.Fatalf("Task 1 完成后应清除内存退避状态，实际残留 %d 项", remainingBackoff)
		}
	})
}

func TestUploadQueueFinalizeBackoffScheduleAndLifecycleCleanup(t *testing.T) {
	uq := NewUploadQueue(1)
	want := []struct {
		attempt int
		delay   time.Duration
	}{
		{1, 2 * time.Second},
		{2, 4 * time.Second},
		{3, 8 * time.Second},
		{4, 16 * time.Second},
		{5, 32 * time.Second},
		{6, 60 * time.Second},
		{7, 60 * time.Second},
		{100, 60 * time.Second},
	}
	for _, tc := range want {
		if got := uq.finalizeBackoffDelay(tc.attempt); got != tc.delay {
			t.Fatalf("attempt=%d backoff=%s，期望 %s", tc.attempt, got, tc.delay)
		}
	}

	synctest.Test(t, func(t *testing.T) {
		setupTransferTestDB(t)
		queue := NewUploadQueue(1)
		queue.Start()
		synctest.Wait()

		// Record two tasks with staggered deadlines; single coalesced timer targets earliest.
		queue.recordFinalizeFailure(10)
		time.Sleep(500 * time.Millisecond)
		queue.recordFinalizeFailure(20)
		queue.finalizeMu.Lock()
		hasTimer := queue.finalizeWakeTimer != nil
		target := queue.finalizeWakeTarget
		firstDeadline := queue.finalizeBackoff[10].nextFinalizeAt
		queue.finalizeMu.Unlock()
		if !hasTimer || !target.Equal(firstDeadline) {
			t.Fatalf("单一定时器应合并指向最早到期任务：hasTimer=%v target=%v want=%v", hasTimer, target, firstDeadline)
		}

		// Stop must clear backoff and stop timer cleanly without leaks.
		queue.Stop()
		queue.finalizeMu.Lock()
		stoppedTimer := queue.finalizeWakeTimer
		backoffCount := len(queue.finalizeBackoff)
		queue.finalizeMu.Unlock()
		if stoppedTimer != nil || backoffCount != 0 {
			t.Fatalf("Stop 后应停止唤醒定时器并清理退避状态：timer=%v backoff=%d", stoppedTimer, backoffCount)
		}

		// Shutdown after Restart must also exit cleanly without timer or goroutine leaks.
		queue.Restart()
		queue.recordFinalizeFailure(30)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := queue.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown 失败: %v", err)
		}
	})
}

func TestUploadQueueStatus5BackoffScaleAvoidsNotInExplosionAndStarvation(t *testing.T) {
	setupTransferTestDB(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "status5-backoff-scale"}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	suspendedAccount := &models.Account{SourceType: models.SourceType115, Name: "status5-backoff-suspended"}
	if err := db.Db.Create(suspendedAccount).Error; err != nil {
		t.Fatal(err)
	}

	localPath := filepath.Join(t.TempDir(), "healthy.nfo")
	if err := os.WriteFile(localPath, []byte("healthy-payload"), 0o600); err != nil {
		t.Fatal(err)
	}

	const cooledCount = 650
	cooledTasks := make([]*models.DbUploadTask, cooledCount)
	for i := range cooledCount {
		cooledTasks[i] = &models.DbUploadTask{
			AccountId:      account.ID,
			SyncPathId:     1,
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			Status:         models.UploadStatusRemoteCompletedPendingFinalize,
			LocalFullPath:  fmt.Sprintf("/missing/cooled-%04d.mkv", i),
			RemoteFullPath: fmt.Sprintf("/remote/cooled-%04d.mkv", i),
			RemotePathId:   "parent-cooled",
			RemoteFileId:   fmt.Sprintf("fid-cooled-%04d", i),
			RemotePickCode: fmt.Sprintf("pc-cooled-%04d", i),
			FileName:       fmt.Sprintf("cooled-%04d.mkv", i),
			FileSize:       1024,
			UploadResult:   models.UploadResultMultipartUploaded,
		}
	}
	if err := db.Db.CreateInBatches(cooledTasks, 200).Error; err != nil {
		t.Fatalf("seed cooled status-5 tasks failed: %v", err)
	}

	suspendedPending := &models.DbUploadTask{
		AccountId:      suspendedAccount.ID,
		SyncPathId:     2,
		Source:         models.UploadSourceStrm,
		SourceType:     models.SourceType115,
		Status:         models.UploadStatusPending,
		LocalFullPath:  localPath,
		RemoteFullPath: "/remote/suspended-0.nfo",
		RemotePathId:   "parent-suspended",
		FileName:       "suspended-0.nfo",
		FileSize:       15,
	}
	if err := db.Db.Create(suspendedPending).Error; err != nil {
		t.Fatalf("seed suspended pending task failed: %v", err)
	}

	pendingTasks := make([]*models.DbUploadTask, 3)
	for i := range pendingTasks {
		pendingTasks[i] = &models.DbUploadTask{
			AccountId:      account.ID,
			SyncPathId:     1,
			Source:         models.UploadSourceStrm,
			SourceType:     models.SourceType115,
			Status:         models.UploadStatusPending,
			LocalFullPath:  localPath,
			RemoteFullPath: fmt.Sprintf("/remote/healthy-%d.nfo", i),
			RemotePathId:   "parent-healthy",
			FileName:       fmt.Sprintf("healthy-%d.nfo", i),
			FileSize:       15,
		}
	}
	if err := db.Db.Create(pendingTasks).Error; err != nil {
		t.Fatalf("seed healthy status-0 tasks failed: %v", err)
	}

	dueStatus5 := &models.DbUploadTask{
		AccountId:      account.ID,
		SyncPathId:     1,
		Source:         models.UploadSourceStrm,
		SourceType:     models.SourceType115,
		Status:         models.UploadStatusRemoteCompletedPendingFinalize,
		LocalFullPath:  "/missing/due-status5.mkv",
		RemoteFullPath: "/remote/due-status5.mkv",
		RemotePathId:   "parent-due",
		RemoteFileId:   "fid-due-status5",
		RemotePickCode: "pc-due-status5",
		FileName:       "due-status5.mkv",
		FileSize:       2048,
		UploadResult:   models.UploadResultMultipartUploaded,
	}
	if err := db.Db.Create(dueStatus5).Error; err != nil {
		t.Fatalf("seed due status-5 task failed: %v", err)
	}

	var maxUploadTaskBindVars atomic.Int64
	var maxAnyBindVars atomic.Int64
	const bindGuardCB = "test:status5_backoff_max_bind_vars"
	if err := db.Db.Callback().Query().After("gorm:query").Register(bindGuardCB, func(tx *gorm.DB) {
		if tx.Statement == nil {
			return
		}
		n := int64(len(tx.Statement.Vars))
		for cur := maxAnyBindVars.Load(); n > cur && !maxAnyBindVars.CompareAndSwap(cur, n); cur = maxAnyBindVars.Load() {
		}
		if tx.Statement.Table == "upload_tasks" {
			for cur := maxUploadTaskBindVars.Load(); n > cur && !maxUploadTaskBindVars.CompareAndSwap(cur, n); cur = maxUploadTaskBindVars.Load() {
			}
		}
	}); err != nil {
		t.Fatalf("register bind guard callback failed: %v", err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(bindGuardCB) })

	now := time.Unix(2000, 0)
	queue := NewUploadQueue(4)
	queue.nowFn = func() time.Time { return now }
	queue.finalizeMu.Lock()
	for _, task := range cooledTasks {
		queue.finalizeBackoff[task.ID] = uploadFinalizeBackoffState{
			attempts:       3,
			nextFinalizeAt: now.Add(time.Minute),
		}
	}
	// Mark dueStatus5 as previously backed off and now expired/due.
	queue.finalizeBackoff[dueStatus5.ID] = uploadFinalizeBackoffState{
		attempts:       1,
		nextFinalizeAt: now.Add(-time.Second),
	}
	queue.finalizeMu.Unlock()

	// Scope suspension must still be enforced in SQL on the split >500 path.
	releaseScope := queue.SuspendScope(models.TransferSuspendScope{AccountID: suspendedAccount.ID})
	got, err := queue.pendingTasks(t.Context(), 2, nil)
	if err != nil {
		t.Fatalf("pendingTasks(limit=2) 失败: %v", err)
	}
	gotIDs := []uint{got[0].ID, got[1].ID}
	wantIDs := []uint{pendingTasks[0].ID, pendingTasks[1].ID}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("挂起作用域下优先派发的健康 status=0 任务 = %v，期望 %v", gotIDs, wantIDs)
	}

	// Asking for 4 tasks with pendingTasks[0] active must return remaining 2 status-0 + the 1 due status-5 task after scanning past 650 cooled rows.
	got, err = queue.pendingTasks(t.Context(), 4, []uint{pendingTasks[0].ID})
	if err != nil {
		t.Fatalf("pendingTasks(limit=4) 失败: %v", err)
	}
	gotIDs = make([]uint, 0, len(got))
	for _, task := range got {
		gotIDs = append(gotIDs, task.ID)
	}
	wantIDs = []uint{pendingTasks[1].ID, pendingTasks[2].ID, dueStatus5.ID}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("拆分路径返回任务 = %v，期望 %v（跳过 650 条冷却 status=5 并拾取到期 status=5）", gotIDs, wantIDs)
	}
	if binds := maxUploadTaskBindVars.Load(); binds > 16 {
		t.Fatalf("upload_tasks 查询绑定参数峰值 = %d，期望 <= 16（零 NOT IN 参数膨胀）", binds)
	}
	if binds := maxAnyBindVars.Load(); binds > 64 {
		t.Fatalf("任意 SQL 绑定参数峰值 = %d，期望 <= 64（受批大小约束）", binds)
	}

	// End-to-end dispatch: release scope suspension? Keep suspendedAccount suspended, start real UploadQueue and verify all 3 healthy status-0 + 1 due status-5 complete immediately!
	runner := &controlledUpload115Runner{
		started: make(chan uint, 10),
		release: map[uint]chan struct{}{
			pendingTasks[0].ID: make(chan struct{}),
			pendingTasks[1].ID: make(chan struct{}),
			pendingTasks[2].ID: make(chan struct{}),
		},
		stopped: make(chan struct{}),
	}
	for _, ch := range runner.release {
		close(ch)
	}
	SetUpload115RunnerForTesting(t, runner)
	t.Cleanup(func() {
		releaseScope()
		runner.unblockAll()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := queue.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})

	queue.Start()
	queue.Signal()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var completed int64
		if err := db.Db.Model(&models.DbUploadTask{}).
			Where("id IN ? AND status = ?", []uint{pendingTasks[0].ID, pendingTasks[1].ID, pendingTasks[2].ID, dueStatus5.ID}, models.UploadStatusCompleted).
			Count(&completed).Error; err != nil {
			t.Fatal(err)
		}
		if completed == 4 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	var completed int64
	if err := db.Db.Model(&models.DbUploadTask{}).
		Where("id IN ? AND status = ?", []uint{pendingTasks[0].ID, pendingTasks[1].ID, pendingTasks[2].ID, dueStatus5.ID}, models.UploadStatusCompleted).
		Count(&completed).Error; err != nil {
		t.Fatal(err)
	}
	if completed != 4 {
		t.Fatalf("健康 status=0 (3) + 到期 status=5 (1) 完成数 = %d，期望 4", completed)
	}

	var stillCooled int64
	if err := db.Db.Model(&models.DbUploadTask{}).
		Where("status = ?", models.UploadStatusRemoteCompletedPendingFinalize).
		Count(&stillCooled).Error; err != nil {
		t.Fatal(err)
	}
	if stillCooled != cooledCount {
		t.Fatalf("仍在冷却中的 status=5 数量 = %d，期望保持 %d", stillCooled, cooledCount)
	}

	var stillSuspended models.DbUploadTask
	if err := db.Db.First(&stillSuspended, suspendedPending.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stillSuspended.Status != models.UploadStatusPending {
		t.Fatalf("被作用域挂起的任务状态 = %s，期望保持 pending", stillSuspended.Status.String())
	}
	if binds := maxUploadTaskBindVars.Load(); binds > 16 {
		t.Fatalf("端到端派发 upload_tasks 绑定参数峰值 = %d，期望 <= 16", binds)
	}
	if binds := maxAnyBindVars.Load(); binds > 64 {
		t.Fatalf("端到端派发任意 SQL 绑定参数峰值 = %d，期望 <= 64", binds)
	}
}
