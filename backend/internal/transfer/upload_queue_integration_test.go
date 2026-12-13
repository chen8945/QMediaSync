package transfer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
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
