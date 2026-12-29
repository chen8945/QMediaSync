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
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/gorm"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
)

func TestMain(m *testing.M) {
	RegisterHooks()
	v115open.SetGlobalExecutorConfig(50, 6000, 360000)
	os.Exit(m.Run())
}

func setupTransferTestDB(t *testing.T) {
	t.Helper()
	oldDB, oldAppLog, oldV115Log := db.Db, helpers.AppLogger, helpers.V115Log
	oldDownloadQueue, oldUploadQueue := DefaultDownloadQueue, DefaultUploadQueue
	logger := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.AppLogger = logger
	helpers.V115Log = logger
	testDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "transfer.db")+"?_pragma=synchronous(OFF)&_pragma=journal_mode(MEMORY)&_pragma=temp_store(MEMORY)"), &gorm.Config{})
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
			if kind == "download-config" {
				models.InvalidateMediaLibraryDownloadEnabledCache()
			}
			queried, release := make(chan struct{}, 1), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			const callback = "test:block_transfer_retry"
			if err := db.Db.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
				blocked := false
				if kind == "download-config" && tx.Statement != nil && tx.Statement.Table == "media_server_configs" {
					blocked = true
				}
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

func TestTransferScopeSuspendSQLFilterAllowsUnrelatedAndPreventsHOL(t *testing.T) {
	setupTransferTestDB(t)
	if err := db.Db.Create(&models.MediaServerConfig{
		MediaServerType: models.MediaServerEmby,
		Enabled:         true,
		ServerURL:       "http://127.0.0.1:8096",
		APIKey:          "test-key",
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 制造队头阻塞风险：账号 1 的两条任务排在最前，账号 2、媒体提取与本地同步目录任务排在后面。
	downloadTasks := []*models.DbDownloadTask{
		{AccountId: 1, SyncPathId: 10, SourceType: models.SourceType115, Source: models.DownloadSourceStrm, FileName: "a1.nfo", Status: models.DownloadStatusPending},
		{AccountId: 1, SyncPathId: 11, SourceType: models.SourceType115, Source: models.DownloadSourceStrm, FileName: "a2.nfo", Status: models.DownloadStatusPending},
		{AccountId: 2, SyncPathId: 20, SourceType: models.SourceType115, Source: models.DownloadSourceStrm, FileName: "b1.nfo", Status: models.DownloadStatusPending},
		{AccountId: 0, SyncPathId: 0, SourceType: models.SourceTypeEmbyMedia, Source: models.DownloadSourceEmbyMedia, MediaServerItemId: "item-1", FileName: "media.nfo", Status: models.DownloadStatusPending},
		{AccountId: 0, SyncPathId: 30, SourceType: models.SourceTypeLocal, Source: models.DownloadSourceLocalFile, FileName: "local30.nfo", Status: models.DownloadStatusPending},
		{AccountId: 0, SyncPathId: 31, SourceType: models.SourceTypeLocal, Source: models.DownloadSourceLocalFile, FileName: "local31.nfo", Status: models.DownloadStatusPending},
	}
	for _, task := range downloadTasks {
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}

	dq := NewDownloadQueue(2)
	// 本测试直接断言 pendingTasks SQL 过滤，屏蔽后台调度循环避免在并发负载下抢先消费待测记录。
	dq.fetchCandidates = func(context.Context, int, []uint) ([]*models.DbDownloadTask, error) { return nil, nil }
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = dq.Shutdown(ctx)
	})
	dq.Start()
	events, unsubscribe := realtime.GlobalEventHub.Subscribe(8)
	defer unsubscribe()

	scopeA := models.TransferSuspendScope{AccountID: 1, SyncPathID: 10}
	scopeLocal30 := models.TransferSuspendScope{SyncPathID: 30}
	relA1 := dq.SuspendScope(scopeA)
	relA2 := dq.SuspendScope(scopeA)
	relLocal30 := dq.SuspendScope(scopeLocal30)

	if !dq.IsRunning() {
		t.Fatal("作用域暂停不应修改全局 running 状态")
	}
	if got := dq.Metrics().ScopedSuspended; got != 2 {
		t.Fatalf("ScopedSuspended = %d，期望 2", got)
	}
	select {
	case ev := <-events:
		if ev.EventType == realtime.EventDownloadQueueStatusChanged {
			t.Fatalf("作用域暂停不应推送全站下载队列暂停 SSE：%#v", ev)
		}
	default:
	}

	gotDownloads, err := dq.pendingTasks(t.Context(), 2, nil)
	if err != nil {
		t.Fatalf("pendingTasks 失败：%v", err)
	}
	if len(gotDownloads) != 2 || gotDownloads[0].ID != downloadTasks[2].ID || gotDownloads[1].ID != downloadTasks[3].ID {
		t.Fatalf("SQL 过滤应直接跳过队头暂停账号并返回账号 B 与媒体提取任务，实际 got=%+v", gotDownloads)
	}
	gotDownloads2, err := dq.pendingTasks(t.Context(), 4, []uint{downloadTasks[2].ID, downloadTasks[3].ID})
	if err != nil {
		t.Fatalf("第二次 pendingTasks 失败：%v", err)
	}
	if len(gotDownloads2) != 1 || gotDownloads2[0].ID != downloadTasks[5].ID {
		t.Fatalf("按 SyncPathID 暂停本地目录 30 时应仅放行本地目录 31，实际 got=%+v", gotDownloads2)
	}

	// 释放一次引用计数仍保持暂停；释放全部后恢复账号 1 候选可见性。
	relA1()
	relA1() // 幂等
	stillExcluded, err := dq.pendingTasks(t.Context(), 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range stillExcluded {
		if task.AccountId == 1 {
			t.Fatalf("引用计数未归零时不应放行账号 1 任务：%+v", task)
		}
	}
	relA2()
	relLocal30()
	afterRelease, err := dq.pendingTasks(t.Context(), 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterRelease) != 2 || afterRelease[0].ID != downloadTasks[0].ID || afterRelease[1].ID != downloadTasks[1].ID {
		t.Fatalf("释放作用域暂停后应立即恢复账号 1 任务领取，实际 got=%+v", afterRelease)
	}

	// 上传队列作用域暂停：队头账号 1 被暂停，账号 2 正常放行。
	uploadTasks := []*models.DbUploadTask{
		{AccountId: 1, SyncPathId: 10, SourceType: models.SourceType115, Source: models.UploadSourceDirectoryMonitor, FileName: "u1.mkv", Status: models.UploadStatusPending},
		{AccountId: 1, SyncPathId: 0, SourceType: models.SourceType115, Source: models.UploadSourceDirectoryMonitor, FileName: "u2.mkv", Status: models.UploadStatusPending},
		{AccountId: 2, SyncPathId: 20, SourceType: models.SourceType115, Source: models.UploadSourceDirectoryMonitor, FileName: "u3.mkv", Status: models.UploadStatusPending},
	}
	for _, task := range uploadTasks {
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}
	uq := NewUploadQueue(1)
	uq.fetchCandidates = func(context.Context, int, []uint) ([]*models.DbUploadTask, error) { return nil, nil }
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = uq.Shutdown(ctx)
	})
	uq.Start()
	relUploadA := uq.SuspendScope(scopeA)
	if !uq.IsRunning() {
		t.Fatal("上传队列作用域暂停不应修改全局 running 状态")
	}
	gotUploads, err := uq.pendingTasks(t.Context(), 1, nil)
	if err != nil {
		t.Fatalf("上传 pendingTasks 失败：%v", err)
	}
	if len(gotUploads) != 1 || gotUploads[0].ID != uploadTasks[2].ID {
		t.Fatalf("上传队列 SQL 过滤应绕过队头账号 1 并放行账号 2，实际 got=%+v", gotUploads)
	}
	relUploadA()
	gotUploadsAfter, err := uq.pendingTasks(t.Context(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotUploadsAfter) != 1 || gotUploadsAfter[0].ID != uploadTasks[0].ID {
		t.Fatalf("释放上传作用域暂停后应恢复账号 1 任务，实际 got=%+v", gotUploadsAfter)
	}
}

func TestQueueReopenAllowsRestartAfterShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		nextID := uint(1)
		ran := make(chan uint, 4)
		q := NewQueue(QueueConfig[uint]{
			Concurrency:  1,
			BaseInterval: 50 * time.Millisecond,
			ID:           func(id uint) uint { return id },
			FetchCandidates: func(context.Context, int, []uint) ([]uint, error) {
				mu.Lock()
				defer mu.Unlock()
				if nextID > 2 {
					return nil, nil
				}
				id := nextID
				nextID++
				return []uint{id}, nil
			},
			Run: func(_ context.Context, id uint) {
				ran <- id
			},
		})
		q.Start()
		q.Signal()
		synctest.Wait()
		if got := <-ran; got != 1 {
			t.Fatalf("首次启动执行任务 = %d，期望 1", got)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := q.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown 失败：%v", err)
		}
		q.Start()
		if q.IsRunning() || !q.Metrics().Closed {
			t.Fatal("未 Reopen 时 Start 不应解除 Shutdown")
		}
		if err := q.Reopen(); err != nil {
			t.Fatalf("Reopen 失败：%v", err)
		}
		q.Start()
		if !q.IsRunning() || q.Metrics().Closed {
			t.Fatal("Reopen 后 Start 应恢复队列运行状态")
		}
		q.Signal()
		synctest.Wait()
		if got := <-ran; got != 2 {
			t.Fatalf("Reopen 后应继续派发任务 2，实际 %d", got)
		}
		if err := q.Shutdown(ctx); err != nil {
			t.Fatalf("Reopen 后二次 Shutdown 失败：%v", err)
		}
	})
}

func TestQueueIdleRetryEpochInvariants(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fetched := make(chan struct{}, 8)
		q := NewQueue(QueueConfig[uint]{
			Concurrency:  1,
			BaseInterval: time.Hour,
			ID:           func(id uint) uint { return id },
			FetchCandidates: func(context.Context, int, []uint) ([]uint, error) {
				select {
				case fetched <- struct{}{}:
				default:
				}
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
		drainFetched := func() int {
			synctest.Wait()
			count := 0
			for len(fetched) > 0 {
				<-fetched
				count++
			}
			return count
		}

		q.Start()
		synctest.Wait()
		gen := q.Generation()

		scope := models.TransferSuspendScope{AccountID: 11, SyncPathID: 110}
		release := q.SuspendScope(scope)
		exclusions, epoch1 := q.SuspendedScopesWithEpoch()
		if !slices.Equal(exclusions.AccountIDs, []uint{11}) || !slices.Equal(exclusions.SyncPathIDs, []uint{110}) {
			t.Fatalf("SuspendedScopesWithEpoch exclusions = %+v", exclusions)
		}

		// 释放作用域会递增 epoch 并唤醒一次调度；消耗这次唤醒后再验证过期 TryClaimIdleRetry 也会唤醒。
		release()
		if got := drainFetched(); got != 1 {
			t.Fatalf("释放作用域暂停应唤醒 1 次调度，实际 %d", got)
		}
		claimed, stale := q.TryClaimIdleRetry(gen, epoch1)
		if claimed || !stale {
			t.Fatalf("过期 epoch TryClaimIdleRetry = (%v, %v)，期望 (false, true)", claimed, stale)
		}
		if got := drainFetched(); got != 1 {
			t.Fatalf("TryClaimIdleRetry 发现过期快照后必须唤醒调度器，实际唤醒 %d 次", got)
		}

		// 新 epoch 应成功抢占一次，同代次二次抢占返回 (false, false)。
		exclusions2, epoch2 := q.SuspendedScopesWithEpoch()
		if !exclusions2.IsEmpty() || epoch2 <= epoch1 {
			t.Fatalf("释放后快照异常：exclusions=%+v epoch1=%d epoch2=%d", exclusions2, epoch1, epoch2)
		}
		if claimed, stale = q.TryClaimIdleRetry(gen, epoch2); !claimed || stale {
			t.Fatalf("当前 epoch 首次抢占 = (%v, %v)，期望 (true, false)", claimed, stale)
		}
		if claimed, stale = q.TryClaimIdleRetry(gen, epoch2); claimed || stale {
			t.Fatalf("当前 epoch 重复抢占 = (%v, %v)，期望 (false, false)", claimed, stale)
		}

		// 旧 epoch 的 ReleaseIdleRetry 不得覆盖新 epoch 已抢占状态；当前 epoch 的 ReleaseIdleRetry 应回滚。
		q.ReleaseIdleRetry(epoch1)
		if claimed, stale = q.TryClaimIdleRetry(gen, epoch2); claimed || stale {
			t.Fatalf("旧 epoch ReleaseIdleRetry 不应清除新 epoch 标记：(%v, %v)", claimed, stale)
		}
		q.ReleaseIdleRetry(epoch2)
		if claimed, stale = q.TryClaimIdleRetry(gen, epoch2); !claimed || stale {
			t.Fatalf("当前 epoch ReleaseIdleRetry 后应允许再次抢占：(%v, %v)", claimed, stale)
		}

		// ResetIdleRetry 只清标记不改 epoch 且不主动唤醒；TriggerIdleRetryCheck 递增 epoch、清标记并唤醒。
		q.ResetIdleRetry()
		if got := drainFetched(); got != 0 {
			t.Fatalf("ResetIdleRetry 不应主动唤醒调度器，实际唤醒 %d 次", got)
		}
		_, epochAfterReset := q.SuspendedScopesWithEpoch()
		if epochAfterReset != epoch2 {
			t.Fatalf("ResetIdleRetry 不应修改 scopeEpoch：%d != %d", epochAfterReset, epoch2)
		}
		if claimed, stale = q.TryClaimIdleRetry(gen, epoch2); !claimed || stale {
			t.Fatalf("ResetIdleRetry 后应允许重新抢占：(%v, %v)", claimed, stale)
		}
		q.TriggerIdleRetryCheck()
		_, epoch3 := q.SuspendedScopesWithEpoch()
		if epoch3 <= epoch2 {
			t.Fatalf("TriggerIdleRetryCheck 必须递增 scopeEpoch：%d <= %d", epoch3, epoch2)
		}
		if got := drainFetched(); got != 1 {
			t.Fatalf("TriggerIdleRetryCheck 必须唤醒调度器 1 次，实际 %d", got)
		}
		if claimed, stale = q.TryClaimIdleRetry(gen, epoch3); !claimed || stale {
			t.Fatalf("TriggerIdleRetryCheck 后新 epoch 应允许抢占：(%v, %v)", claimed, stale)
		}
	})
}

func TestUploadQueueScopeReleaseDuringCountSQLStillRetriesFailedTasks(t *testing.T) {
	for _, tc := range []struct {
		name           string
		pauseOnNthCall int
	}{
		{name: "CountPendingUploadTasksExcluding期间释放作用域暂停", pauseOnNthCall: 1},
		{name: "GetUploadingCount期间释放作用域暂停", pauseOnNthCall: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupTransferTestDB(t)
			task := &models.DbUploadTask{
				AccountId:  7,
				SyncPathId: 70,
				SourceType: models.SourceType115,
				Source:     models.UploadSourceDirectoryMonitor,
				FileName:   "failed-scoped.mkv",
				Status:     models.UploadStatusFailed,
				Error:      "transient upload error",
				RetryCount: 0,
			}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}

			uq := NewUploadQueue(1)
			uq.baseInterval = time.Hour
			uq.runFn = func(context.Context, *models.DbUploadTask) {}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if err := uq.Shutdown(ctx); err != nil {
					t.Error(err)
				}
			})

			var countQueries int
			var callbackMu sync.Mutex
			paused := make(chan struct{})
			resume := make(chan struct{})
			retried := make(chan struct{}, 1)
			resumeOnce := sync.OnceFunc(func() { close(resume) })
			const (
				queryCallback  = "test:upload_scope_release_during_count"
				updateCallback = "test:upload_scope_release_retry_observed"
			)
			if err := db.Db.Callback().Query().After("gorm:query").Register(queryCallback, func(tx *gorm.DB) {
				if tx.Statement.Table != "upload_tasks" {
					return
				}
				if _, ok := tx.Statement.Dest.(*int64); !ok {
					return
				}
				callbackMu.Lock()
				countQueries++
				n := countQueries
				callbackMu.Unlock()
				if n != tc.pauseOnNthCall {
					return
				}
				close(paused)
				<-resume
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Callback().Update().After("gorm:update").Register(updateCallback, func(tx *gorm.DB) {
				if tx.Statement.Table != "upload_tasks" {
					return
				}
				updates, ok := tx.Statement.Dest.(map[string]any)
				if !ok || updates["status"] != models.UploadStatusPending {
					return
				}
				select {
				case retried <- struct{}{}:
				default:
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				resumeOnce()
				_ = db.Db.Callback().Query().Remove(queryCallback)
				_ = db.Db.Callback().Update().Remove(updateCallback)
			})

			releaseScope := uq.SuspendScope(models.TransferSuspendScope{AccountID: 7, SyncPathID: 70})
			uq.Start()
			uq.Signal()

			select {
			case <-paused:
			case <-time.After(3 * time.Second):
				t.Fatal("上传队列未进入目标统计 SQL")
			}

			// 在统计 SQL 尚未提交空闲重试判断前释放作用域暂停，旧快照绝不能把 idleRetryTriggered 锁死。
			releaseScope()
			resumeOnce()

			select {
			case <-retried:
			case <-time.After(3 * time.Second):
				t.Fatal("解除作用域暂停后失败上传任务未被自动重试")
			}

			var stored models.DbUploadTask
			if err := db.Db.First(&stored, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if stored.Status != models.UploadStatusPending || stored.RetryCount != 1 {
				t.Fatalf("失败上传任务未正确进入重试状态：status=%s retry=%d", stored.Status.String(), stored.RetryCount)
			}
		})
	}
}

func TestQueuePartialConcurrencyDoesNotBusyPollAndWakesImmediately(t *testing.T) {
	var mu sync.Mutex
	pending := []uint{1}
	var fetches atomic.Int32
	started := make(chan uint, 8)
	release := map[uint]chan struct{}{
		1: make(chan struct{}),
		2: make(chan struct{}),
		3: make(chan struct{}),
	}

	q := NewQueue(QueueConfig[uint]{
		Concurrency:     2,
		BaseInterval:    10 * time.Millisecond,
		MaxIdleInterval: 500 * time.Millisecond,
		ID:              func(id uint) uint { return id },
		FetchCandidates: func(_ context.Context, limit int, excluded []uint) ([]uint, error) {
			fetches.Add(1)
			mu.Lock()
			defer mu.Unlock()
			out := make([]uint, 0, min(limit, len(pending)))
			for _, id := range pending {
				if slices.Contains(excluded, id) {
					continue
				}
				out = append(out, id)
				if len(out) >= limit {
					break
				}
			}
			return out, nil
		},
		Run: func(_ context.Context, id uint) {
			mu.Lock()
			for i, item := range pending {
				if item == id {
					pending = append(pending[:i], pending[i+1:]...)
					break
				}
			}
			ch := release[id]
			mu.Unlock()
			started <- id
			<-ch
		},
	})
	t.Cleanup(func() {
		for _, ch := range release {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = q.Shutdown(ctx)
	})

	q.Start()
	q.Signal()

	select {
	case id := <-started:
		if id != 1 {
			t.Fatalf("期望先启动任务 1，实际=%d", id)
		}
	case <-time.After(time.Second):
		t.Fatal("任务 1 未启动")
	}

	// 部分并发活跃（active=1 < concurrency=2）且队列为空时，DispatchOnce 必须返回 false。
	if dispatched := q.DispatchOnce(q.Generation()); dispatched {
		t.Fatal("部分并发活跃且无新候选时 DispatchOnce 应返回 false，避免锁死 100ms 忙轮询")
	}

	// 验证退避生效：等待一小段时间后查询次数受指数退避抑制，而新任务入队 + Signal 应立即唤醒。
	time.Sleep(60 * time.Millisecond)
	beforeSignal := fetches.Load()
	time.Sleep(120 * time.Millisecond)
	duringIdle := fetches.Load() - beforeSignal
	if duringIdle > 4 {
		t.Fatalf("部分并发空闲期仍高频轮询：120ms 内触发 %d 次查询", duringIdle)
	}

	mu.Lock()
	pending = append(pending, 2, 3)
	mu.Unlock()
	q.Signal()

	select {
	case id := <-started:
		if id != 2 {
			t.Fatalf("Signal 后期望立即启动任务 2，实际=%d", id)
		}
	case <-time.After(time.Second):
		t.Fatal("新任务入队并 Signal 后未即时唤醒")
	}

	// 满并发（active=2 == concurrency=2）时 DispatchOnce 也返回 false，释放一个 worker 后应立即唤醒派发任务 3。
	if dispatched := q.DispatchOnce(q.Generation()); dispatched {
		t.Fatal("名额已满时 DispatchOnce 应返回 false")
	}
	close(release[1])
	select {
	case id := <-started:
		if id != 3 {
			t.Fatalf("worker 完成后期望立即派发任务 3，实际=%d", id)
		}
	case <-time.After(time.Second):
		t.Fatal("worker 完成后未通过 Signal 即时唤醒派发任务 3")
	}
}
