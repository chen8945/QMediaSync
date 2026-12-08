package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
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
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func setupTransferTestDB(t *testing.T) {
	t.Helper()
	oldDB, oldAppLog, oldV115Log := db.Db, helpers.AppLogger, helpers.V115Log
	oldDownloadQueue, oldUploadQueue := DefaultDownloadQueue, DefaultUploadQueue
	logger := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.AppLogger = logger
	helpers.V115Log = logger
	testDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "transfer.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("读取测试数据库连接失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	db.Db = testDB
	if err := db.Db.AutoMigrate(
		&models.Account{},
		&models.MediaServerConfig{},
		&models.DbDownloadTask{},
		&models.DbUploadTask{},
		&models.UploadSession{},
		&models.DirectoryUploadRule{},
		&models.DirectoryUploadProcessedFile{},
		&models.StrmGenerationTask{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	DefaultDownloadQueue = nil
	DefaultUploadQueue = nil
	t.Cleanup(func() {
		if DefaultDownloadQueue != nil && DefaultDownloadQueue != oldDownloadQueue {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = DefaultDownloadQueue.Shutdown(ctx)
			cancel()
		}
		if DefaultUploadQueue != nil && DefaultUploadQueue != oldUploadQueue {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = DefaultUploadQueue.Shutdown(ctx)
			cancel()
		}
		DefaultDownloadQueue, DefaultUploadQueue = oldDownloadQueue, oldUploadQueue
		_ = sqlDB.Close()
		db.Db, helpers.AppLogger, helpers.V115Log = oldDB, oldAppLog, oldV115Log
	})
}

func TestQueueImmediateWakeAndIdleBackoff(t *testing.T) {
	if got := MaxIdlePollInterval(time.Hour); got != time.Hour {
		t.Fatalf("大轮询间隔不应被缩短：got=%v", got)
	}
	if got := MaxIdlePollInterval(100 * time.Millisecond); got != 5*time.Second {
		t.Fatalf("100ms 基础间隔最大退避应为 5s：got=%v", got)
	}
	if got := MaxIdlePollInterval(time.Second); got != 10*time.Second {
		t.Fatalf("1s 基础间隔最大退避应为 10s：got=%v", got)
	}
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var deltas []time.Duration
		last := time.Now()
		q := NewQueue(QueueConfig[uint]{
			Concurrency:  1,
			BaseInterval: 100 * time.Millisecond,
			ID:           func(id uint) uint { return id },
			FetchCandidates: func(context.Context, int, []uint) ([]uint, error) {
				mu.Lock()
				now := time.Now()
				deltas = append(deltas, now.Sub(last))
				last = now
				mu.Unlock()
				return nil, nil
			},
			Run: func(context.Context, uint) {},
		})
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := q.Shutdown(ctx); err != nil {
				t.Error(err)
			}
		})
		q.Start()
		time.Sleep(100*time.Millisecond + 100*time.Millisecond + 200*time.Millisecond +
			400*time.Millisecond + 800*time.Millisecond + 1600*time.Millisecond +
			3200*time.Millisecond + 5*time.Second + time.Millisecond)
		synctest.Wait()

		mu.Lock()
		gotDeltas := append([]time.Duration(nil), deltas...)
		deltas = nil
		last = time.Now()
		mu.Unlock()
		want := []time.Duration{
			100 * time.Millisecond,
			100 * time.Millisecond,
			200 * time.Millisecond,
			400 * time.Millisecond,
			800 * time.Millisecond,
			1600 * time.Millisecond,
			3200 * time.Millisecond,
			5 * time.Second,
		}
		if !slices.Equal(gotDeltas, want) {
			t.Fatalf("空闲退避序列不符：got=%v want=%v", gotDeltas, want)
		}

		q.Signal()
		synctest.Wait()
		mu.Lock()
		gotAfterWake := append([]time.Duration(nil), deltas...)
		mu.Unlock()
		if len(gotAfterWake) != 1 || gotAfterWake[0] != 0 {
			t.Fatalf("Signal 后应立即唤醒一次调度：got=%v", gotAfterWake)
		}
	})
}

func TestQueueHotConcurrencyResizeSuspendAndMetrics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		pending := map[uint]bool{1: true, 2: true, 3: true, 4: true, 5: true}
		release := make(map[uint]chan struct{}, 5)
		for id := uint(1); id <= 5; id++ {
			release[id] = make(chan struct{})
		}
		started := make(chan uint, 5)
		q := NewQueue(QueueConfig[uint]{
			Concurrency:  1,
			BaseInterval: 100 * time.Millisecond,
			ID:           func(id uint) uint { return id },
			FetchCandidates: func(_ context.Context, limit int, excluded []uint) ([]uint, error) {
				mu.Lock()
				defer mu.Unlock()
				var ids []uint
				for id := uint(1); id <= 5 && len(ids) < limit; id++ {
					if pending[id] && !slices.Contains(excluded, id) {
						ids = append(ids, id)
					}
				}
				return ids, nil
			},
			Run: func(ctx context.Context, id uint) {
				mu.Lock()
				delete(pending, id)
				mu.Unlock()
				started <- id
				select {
				case <-release[id]:
				case <-ctx.Done():
				}
			},
		})
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := q.Shutdown(ctx); err != nil {
				t.Error(err)
			}
		})

		q.Start()
		q.Signal()
		synctest.Wait()
		if len(started) != 1 || <-started != 1 {
			t.Fatalf("初始并发 1 应启动任务 1")
		}
		if m := q.Metrics(); !m.Running || m.Concurrency != 1 || m.Active != 1 || m.Reserved != 1 {
			t.Fatalf("初始队列指标异常：%+v", m)
		}

		// 热扩容到 3 应立即补入 2 和 3。
		q.UpdateConcurrency(3)
		synctest.Wait()
		got := []uint{<-started, <-started}
		slices.Sort(got)
		if !slices.Equal(got, []uint{2, 3}) {
			t.Fatalf("热扩容后启动任务 = %v，期望 [2 3]", got)
		}

		// 挂起引用计数重叠释放不提前恢复，且不覆盖用户 Stop 意图。
		relA, relB := q.Suspend(), q.Suspend()
		relA()
		relA()
		if q.IsRunning() || q.Metrics().Suspended != 1 {
			t.Fatalf("重叠挂起不应提前恢复：%+v", q.Metrics())
		}
		q.Stop()
		relB()
		if q.IsRunning() {
			t.Fatal("释放临时挂起不应覆盖用户显式停止")
		}

		close(release[1])
		close(release[2])
		close(release[3])
		synctest.Wait()
		if len(started) != 0 {
			t.Fatal("停止状态下释放名额不应补位")
		}
		if m := q.Metrics(); m.Running || m.Active != 0 || m.Reserved != 0 {
			t.Fatalf("停止排空后指标异常：%+v", m)
		}
	})
}

func TestQueuePrepareRechecksLimitAndShutdownReportsTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		prepared := make(chan struct{}, 3)
		releasePrep := make(chan struct{})
		started := make(chan uint, 3)
		doneTask := make(chan struct{})
		q := NewQueue(QueueConfig[uint]{
			Concurrency:  3,
			BaseInterval: 100 * time.Millisecond,
			ID:           func(id uint) uint { return id },
			FetchCandidates: func(_ context.Context, limit int, excluded []uint) ([]uint, error) {
				var ids []uint
				for id := uint(1); id <= 3 && len(ids) < limit; id++ {
					if !slices.Contains(excluded, id) {
						ids = append(ids, id)
					}
				}
				return ids, nil
			},
			Prepare: func(ctx context.Context) error {
				select {
				case prepared <- struct{}{}:
				case <-ctx.Done():
					return ctx.Err()
				default:
				}
				select {
				case <-releasePrep:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
			Run: func(ctx context.Context, id uint) {
				select {
				case started <- id:
				default:
				}
				select {
				case <-doneTask:
				case <-ctx.Done():
				}
			},
		})
		q.Start()
		q.Signal()
		synctest.Wait()
		if len(prepared) != 3 {
			t.Fatalf("期望 3 个候选进入 Prepare，实际 %d", len(prepared))
		}
		// 降容后放行 Prepare，只能接受 1 个在途执行。
		q.UpdateConcurrency(1)
		close(releasePrep)
		synctest.Wait()
		if len(started) != 1 {
			t.Fatalf("Prepare 后应按最新上限 1 准入，实际 started=%d", len(started))
		}
		close(doneTask)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := q.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown 失败：%v", err)
		}
		q.Start()
		if q.IsRunning() || !q.Metrics().Closed {
			t.Fatal("Shutdown 后队列不应重新启动")
		}
	})

	synctest.Test(t, func(t *testing.T) {
		queried, release := make(chan struct{}), make(chan struct{})
		started := false
		q := NewQueue(QueueConfig[uint]{
			Concurrency:  1,
			BaseInterval: 100 * time.Millisecond,
			ID:           func(id uint) uint { return id },
			FetchCandidates: func(context.Context, int, []uint) ([]uint, error) {
				close(queried)
				<-release
				return []uint{1}, nil
			},
			Run: func(context.Context, uint) { started = true },
		})
		q.Start()
		q.Signal()
		<-queried
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := q.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("慢查询未结束时应返回 DeadlineExceeded，实际：%v", err)
		}
		close(release)
		if err := q.Shutdown(t.Context()); err != nil {
			t.Fatalf("释放慢查询后 Shutdown 失败：%v", err)
		}
		if started {
			t.Fatal("Shutdown 期间迟到的查询不应再启动任务")
		}
	})
}

func TestDownloadAndUploadQueueStatusSnapshots(t *testing.T) {
	setupTransferTestDB(t)
	DefaultDownloadQueue = NewDownloadQueue(1)
	DefaultUploadQueue = NewUploadQueue(2)

	db.Db.Create(&models.DbDownloadTask{Status: models.DownloadStatusPending})
	db.Db.Create(&models.DbDownloadTask{Status: models.DownloadStatusDownloading})
	db.Db.Create(&models.DbDownloadTask{Status: models.DownloadStatusCompleted})

	db.Db.Create(&models.DbUploadTask{Status: models.UploadStatusPending})
	db.Db.Create(&models.DbUploadTask{Status: models.UploadStatusRemoteCompletedFinalizing})
	db.Db.Create(&models.DbUploadTask{Status: models.UploadStatusFailed})
	db.Db.Create(&models.DbUploadTask{Status: models.UploadStatusCancelled})

	dlBefore := GetDownloadQueueStatusSnapshot()
	if dlBefore.Running || dlBefore.Pending != 1 || dlBefore.Processing != 1 || dlBefore.Completed != 1 || dlBefore.Total != 3 {
		t.Fatalf("停止态下载队列快照异常：%+v", dlBefore)
	}
	DefaultDownloadQueue.Start()
	dlRunning := GetDownloadQueueStatusSnapshot()
	if !dlRunning.Running {
		t.Fatal("启动后下载队列快照应显示运行中")
	}
	if modelsSnap := models.GetDownloadQueueStatusSnapshot(); !modelsSnap.Running || modelsSnap.Total != 3 {
		t.Fatalf("models 转发下载队列快照异常：%+v", modelsSnap)
	}

	ulSnap := GetUploadQueueStatusSnapshot()
	if ulSnap.Running || ulSnap.Pending != 1 || ulSnap.Processing != 1 || ulSnap.Failed != 1 || ulSnap.Cancelled != 1 || ulSnap.Total != 4 {
		t.Fatalf("上传队列快照异常：%+v", ulSnap)
	}
	if modelsSnap := models.GetUploadQueueStatusSnapshot(); modelsSnap.Running || modelsSnap.Total != 4 {
		t.Fatalf("models 转发上传队列快照异常：%+v", modelsSnap)
	}
}

func TestDownloadQueuePauseKeepsIOAndShutdownCancelsIt(t *testing.T) {
	setupTransferTestDB(t)
	requested, cancelled := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(requested)
		<-r.Context().Done()
		close(cancelled)
	}))
	t.Cleanup(server.Close)

	account := &models.Account{SourceType: models.SourceTypeOpenList, Name: "openlist-dl", BaseUrl: server.URL}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	task := &models.DbDownloadTask{
		AccountId:         account.ID,
		Source:            models.DownloadSourceStrm,
		SourceType:        models.SourceTypeOpenList,
		Status:            models.DownloadStatusPending,
		LocalFullPath:     filepath.Join(t.TempDir(), "movie.nfo"),
		RemoteDownloadUrl: server.URL,
		Size:              -1,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}

	queue := NewDownloadQueue(1)
	DefaultDownloadQueue = queue
	queue.Start()
	queue.Signal()

	select {
	case <-requested:
	case <-time.After(3 * time.Second):
		t.Fatal("下载未进入 HTTP 请求")
	}
	queue.Stop()
	select {
	case <-cancelled:
		t.Fatal("普通停止不应取消在途下载 IO")
	default:
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := queue.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown 失败：%v", err)
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("Shutdown 未取消在途下载 HTTP 请求")
	}
	if _, err := os.Stat(task.LocalFullPath); !os.IsNotExist(err) {
		t.Fatalf("取消下载不应发布不完整文件：%v", err)
	}
	var stored models.DbDownloadTask
	if err := db.Db.First(&stored, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Status != models.DownloadStatusPending || stored.StartTime != 0 || stored.Error != "" {
		t.Fatalf("取消下载应还原为可恢复 pending 状态：%+v", stored)
	}
}

type controlledTransfer115Runner struct {
	started  chan uint
	release  map[uint]chan struct{}
	stopped  chan struct{}
	stopOnce sync.Once
}

func (r *controlledTransfer115Runner) Upload(_ context.Context, task *models.DbUploadTask, _ *v115open.OpenClient) (Upload115TaskResult, error) {
	select {
	case r.started <- task.ID:
	case <-r.stopped:
		return Upload115TaskResult{}, nil
	}
	select {
	case <-r.release[task.ID]:
	case <-r.stopped:
	}
	return Upload115TaskResult{
		UploadResult:          models.UploadResultRapidUpload,
		CompletedRemoteFileId: fmt.Sprintf("fid-%d", task.ID),
		CompletedPickCode:     fmt.Sprintf("pc-%d", task.ID),
	}, nil
}

func (r *controlledTransfer115Runner) unblockAll() {
	r.stopOnce.Do(func() { close(r.stopped) })
}

func TestUploadQueueConcurrencyAndImmediateWake(t *testing.T) {
	setupTransferTestDB(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "upload-115"}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	localPath := filepath.Join(t.TempDir(), "movie.nfo")
	if err := os.WriteFile(localPath, []byte("metadata"), 0o644); err != nil {
		t.Fatal(err)
	}

	runner := &controlledTransfer115Runner{
		started: make(chan uint, 8),
		release: make(map[uint]chan struct{}),
		stopped: make(chan struct{}),
	}
	SetUpload115RunnerForTesting(t, runner)
	t.Cleanup(runner.unblockAll)

	tasks := make([]*models.DbUploadTask, 0, 3)
	for i := range 3 {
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
		runner.release[task.ID] = make(chan struct{})
		tasks = append(tasks, task)
	}

	queue := NewUploadQueue(1)
	DefaultUploadQueue = queue
	queue.Start()
	SignalUploadQueue()

	select {
	case id := <-runner.started:
		if id != tasks[0].ID {
			t.Fatalf("首个执行任务 = %d，期望 %d", id, tasks[0].ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("上传队列未在 Signal 后立即启动首个任务")
	}

	// 通过 models 热更新并发，应同步调整 transfer.DefaultUploadQueue 并发并立即唤醒第 2 个任务。
	models.UpdateGlobalUploadQueueConcurrency(2)
	if got := models.GetGlobalUploadQueueConcurrency(); got != 2 {
		t.Fatalf("全局上传并发 = %d，期望 2", got)
	}
	select {
	case id := <-runner.started:
		if id != tasks[1].ID {
			t.Fatalf("热扩容后第 2 个任务 = %d，期望 %d", id, tasks[1].ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("热扩容后上传队列未立即启动第 2 个任务")
	}

	close(runner.release[tasks[0].ID])
	select {
	case id := <-runner.started:
		if id != tasks[2].ID {
			t.Fatalf("释放名额后第 3 个任务 = %d，期望 %d", id, tasks[2].ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("首个任务完成后未启动第 3 个任务")
	}

	close(runner.release[tasks[1].ID])
	close(runner.release[tasks[2].ID])
	queue.Stop()
	queue.WaitWorkers()

	for _, task := range tasks {
		var got models.DbUploadTask
		if err := db.Db.First(&got, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if got.Status != models.UploadStatusCompleted {
			t.Fatalf("任务 %d 状态 = %s，期望 completed（err=%q）", task.ID, got.Status.String(), got.Error)
		}
	}
}

func TestQueueExitingGenerationDoesNotStealWakeSignal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for round := range 20 {
			gen1Entered := make(chan struct{})
			releaseGen1 := make(chan struct{})
			gen2Called := make(chan struct{}, 1)

			var mu sync.Mutex
			callNum := 0
			q := NewQueue(QueueConfig[uint]{
				Concurrency:  1,
				BaseInterval: time.Hour,
				ID:           func(id uint) uint { return id },
				FetchCandidates: func(ctx context.Context, _ int, _ []uint) ([]uint, error) {
					mu.Lock()
					callNum++
					n := callNum
					mu.Unlock()
					if n == 1 {
						close(gen1Entered)
						<-releaseGen1
						return nil, nil
					}
					select {
					case gen2Called <- struct{}{}:
					default:
					}
					return nil, nil
				},
				Run: func(context.Context, uint) {},
			})

			q.Start()
			q.Signal()
			<-gen1Entered

			// 停止旧代次并在旧代次退出前预置唤醒信号，验证旧代次不会窃取新代次的 wake 信号。
			q.Stop()
			q.Signal()
			close(releaseGen1)
			synctest.Wait()

			q.Start()
			synctest.Wait()
			select {
			case <-gen2Called:
			default:
				t.Fatalf("第 %d 轮：旧代次退出时窃取了缓冲的 wake 信号，导致新代次未能立即调度", round)
			}

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			err := q.Shutdown(ctx)
			cancel()
			if err != nil {
				t.Fatalf("第 %d 轮 Shutdown 失败：%v", round, err)
			}
		}
	})
}

func TestDownloadQueueRetainsStartQPS(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		queue := NewDownloadQueue(1)
		var next uint
		queue.fetchCandidates = func(context.Context, int, []uint) ([]*models.DbDownloadTask, error) {
			next++
			if next > 3 {
				return nil, nil
			}
			return []*models.DbDownloadTask{{BaseModel: models.BaseModel{ID: next}}}, nil
		}
		starts := make(chan time.Time, 3)
		queue.runFn = func(context.Context, *models.DbDownloadTask) { starts <- time.Now() }
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := queue.Shutdown(ctx); err != nil {
				t.Error(err)
			}
		})
		queue.Start()
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		first := <-starts
		time.Sleep(900 * time.Millisecond)
		synctest.Wait()
		if len(starts) != 0 {
			t.Fatal("并发空闲不能绕过启动QPS")
		}
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		second := <-starts
		if second.Sub(first) < time.Second {
			t.Fatalf("启动间隔不足：%s", second.Sub(first))
		}
	})
}

func TestTransferQueuesShutdownCancelsIdleRetrySQL(t *testing.T) {
	for _, kind := range []string{"download", "upload", "download-config", "download-account", "upload-account"} {
		t.Run(kind, func(t *testing.T) {
			setupTransferTestDB(t)
			var accountID uint
			if kind == "download-account" || kind == "upload-account" {
				account := &models.Account{SourceType: models.SourceTypeOpenList}
				if err := db.Db.Create(account).Error; err != nil {
					t.Fatal(err)
				}
				accountID = account.ID
			}
			var queue interface {
				Start()
				IsRunning() bool
				UpdateConcurrency(int)
				Shutdown(context.Context) error
			}
			if kind == "upload" || kind == "upload-account" {
				task := &models.DbUploadTask{Status: models.UploadStatusFailed, SourceType: models.SourceTypeLocal}
				if accountID != 0 {
					task.AccountId, task.Status, task.SourceType = accountID, models.UploadStatusPending, models.SourceTypeOpenList
					task.LocalFullPath = filepath.Join(t.TempDir(), "movie.nfo")
					if err := os.WriteFile(task.LocalFullPath, []byte("movie"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := db.Db.Create(task).Error; err != nil {
					t.Fatal(err)
				}
				upload := NewUploadQueue(1)
				upload.baseInterval = 10 * time.Millisecond
				queue = upload
			} else {
				task := &models.DbDownloadTask{Status: models.DownloadStatusFailed, Source: models.DownloadSourceLocalFile, SourceType: models.SourceTypeLocal}
				if accountID != 0 {
					task.AccountId, task.Status, task.Source, task.SourceType = accountID, models.DownloadStatusPending, models.DownloadSourceStrm, models.SourceTypeOpenList
					task.LocalFullPath = filepath.Join(t.TempDir(), "movie.nfo")
				}
				if err := db.Db.Create(task).Error; err != nil {
					t.Fatal(err)
				}
				download := NewDownloadQueue(1)
				download.baseInterval = 10 * time.Millisecond
				queue = download
			}
			queried, release := make(chan struct{}, 1), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			const callback = "test:block_transfer_retry"
			if err := db.Db.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
				blocked := false
				switch tx.Statement.Dest.(type) {
				case *[]models.DbUploadTask:
					blocked = kind == "upload"
				case *[]models.DbDownloadTask:
					blocked = kind == "download"
				case *models.MediaServerConfig:
					blocked = kind == "download-config"
				case *models.Account:
					blocked = kind == "download-account" || kind == "upload-account"
				}
				if !blocked {
					return
				}
				select {
				case queried <- struct{}{}:
				default:
				}
				select {
				case <-tx.Statement.Context.Done():
					tx.AddError(tx.Statement.Context.Err())
				case <-release:
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				unblock()
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := queue.Shutdown(ctx); err != nil {
					t.Error(err)
				}
				_ = db.Db.Callback().Query().Remove(callback)
			})
			queue.Start()
			select {
			case <-queried:
			case <-time.After(3 * time.Second):
				t.Fatal("队列没有进入受阻查询")
			}
			if !queue.IsRunning() {
				t.Fatal("慢SQL不能阻塞运行状态读取")
			}
			queue.UpdateConcurrency(2)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := queue.Shutdown(ctx); err != nil {
				t.Fatalf("最终停止应取消受阻SQL并等待真实退出：%v", err)
			}
			if queue.IsRunning() {
				t.Fatal("最终停止仍在准入")
			}
		})
	}
}
