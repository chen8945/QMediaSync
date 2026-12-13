package transfer

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func setupDownloadRetryTestDB(t *testing.T) {
	t.Helper()
	oldDB, oldLogger := db.Db, helpers.AppLogger
	if helpers.AppLogger == nil {
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	}
	testDB := db.InitSqlite3(filepath.Join(t.TempDir(), "download-retry.db"))
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("读取测试数据库连接失败: %v", err)
	}
	db.Db = testDB
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db, helpers.AppLogger = oldDB, oldLogger
	})
	if err := db.Db.AutoMigrate(&models.DbDownloadTask{}, &models.MediaServerConfig{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
}

func saveDownloadRetryMediaConfig(t *testing.T, kind models.MediaServerType, url, key string) *models.MediaServerConfig {
	t.Helper()
	cfg := &models.MediaServerConfig{
		MediaServerType: kind,
		Enabled:         true,
		ServerURL:       url,
		APIKey:          key,
	}
	if err := db.Db.Create(cfg).Error; err != nil {
		t.Fatal(err)
	}
	return cfg
}

func newDownloadPollTestQueue(t *testing.T) *DownloadQueue {
	t.Helper()
	queue := NewDownloadQueue(1)
	queue.baseInterval = time.Hour
	queue.Start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := queue.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	return queue
}

func pollDownloads(t *testing.T, queue *DownloadQueue) []*models.DbDownloadTask {
	t.Helper()
	queue.mu.RLock()
	ctx := queue.generation
	queue.mu.RUnlock()
	tasks, _ := queue.pendingTasks(ctx, 10, nil)
	return tasks
}

func TestDownloadQueueRetriesAfterDatabaseError(t *testing.T) {
	setupDownloadRetryTestDB(t)
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		saveDownloadRetryMediaConfig(t, kind, "http://media.invalid", "key")
	}
	tasks := []*models.DbDownloadTask{
		{Source: models.DownloadSourceEmbyMedia, SourceType: models.SourceTypeEmbyMedia, MediaServerID: "original", MediaServerItemId: "item-1"},
		{Source: models.DownloadSourceJellyfinMedia, SourceType: models.SourceTypeJellyfinMedia, MediaServerID: "original", MediaServerItemId: "item-1"},
		{Source: models.DownloadSourceLocalFile, SourceType: models.SourceTypeLocal, LocalSourcePath: "/synthetic/source", LocalFullPath: "/synthetic/target"},
		{Source: models.DownloadSourceLocalFile, SourceType: models.SourceTypeLocal, LocalSourcePath: "/synthetic/exhausted", LocalFullPath: "/synthetic/exhausted-target", RetryCount: models.DefaultQueueRetryMax},
	}
	for _, task := range tasks {
		task.Status, task.Error = models.DownloadStatusFailed, "earlier error"
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}
	var retryQueries atomic.Int32
	const callback = "test:download_retry_database_error"
	if err := db.Db.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table != "download_tasks" {
			return
		}
		if _, ok := tx.Statement.Dest.(*[]models.DbDownloadTask); ok && retryQueries.Add(1) == 1 {
			tx.AddError(errors.New("temporary database connection failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(callback) })

	dq := newDownloadPollTestQueue(t)
	pollDownloads(t, dq)
	for _, task := range tasks {
		var stored models.DbDownloadTask
		if err := db.Db.First(&stored, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != models.DownloadStatusFailed || stored.RetryCount != task.RetryCount || stored.Error != task.Error {
			t.Fatalf("failed retry query changed task %d: %+v", task.ID, stored)
		}
	}
	for range 4 {
		pollDownloads(t, dq)
	}
	queued := make(map[uint]bool)
	for _, task := range models.GetPendingDownloadTasks(10) {
		if !dq.Claim(t.Context(), task) {
			t.Fatalf("pending task %d was not claimed", task.ID)
		}
		if queued[task.ID] || task.RetryCount != models.DefaultQueueRetryMax || task.Status != models.DownloadStatusDownloading || task.Error != "" {
			t.Fatalf("invalid recovered download task: %+v", task)
		}
		queued[task.ID] = true
	}
	for i, task := range tasks {
		if queued[task.ID] != (i < 3) {
			t.Fatalf("recovery queued task %d (%s) = %t, want %t", task.ID, task.Source, queued[task.ID], i < 3)
		}
	}
	if err := db.Db.Model(&models.DbDownloadTask{}).Where("status = ?", models.DownloadStatusDownloading).Update("status", models.DownloadStatusFailed).Error; err != nil {
		t.Fatal(err)
	}
	for range 3 {
		pollDownloads(t, dq)
	}
	if len(models.GetPendingDownloadTasks(10)) != 0 || retryQueries.Load() != 3 {
		t.Fatalf("exhausted tasks or successful idle retry were repeated: queries=%d", retryQueries.Load())
	}
	for _, task := range tasks {
		var stored models.DbDownloadTask
		if err := db.Db.First(&stored, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != models.DownloadStatusFailed || stored.RetryCount != models.DefaultQueueRetryMax {
			t.Fatalf("retry limit was not preserved: %+v", stored)
		}
	}
}

func TestDownloadQueueRetriesAfterConfigReadError(t *testing.T) {
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		t.Run(string(kind), func(t *testing.T) {
			setupDownloadRetryTestDB(t)
			for _, product := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
				saveDownloadRetryMediaConfig(t, product, "http://media.invalid", "key")
			}
			task := models.DbDownloadTask{
				Source:            models.DownloadSource(kind + "_media"),
				SourceType:        models.SourceType(kind + "_media"),
				MediaServerID:     "original",
				MediaServerItemId: "item-1",
				Status:            models.DownloadStatusFailed,
				Error:             "earlier error",
			}
			if err := db.Db.Create(&task).Error; err != nil {
				t.Fatal(err)
			}
			var configReads atomic.Int32
			const callback = "test:retry_config_read_error"
			if err := db.Db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table == "media_server_configs" && slices.Contains(tx.Statement.Vars, any(kind)) && configReads.Add(1) == 2 {
					tx.AddError(errors.New("temporary configuration query failure"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(callback) })

			dq := newDownloadPollTestQueue(t)
			pollDownloads(t, dq)
			var stored models.DbDownloadTask
			if err := db.Db.First(&stored, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if stored.Status != models.DownloadStatusFailed || stored.RetryCount != 0 || stored.Error != task.Error {
				t.Fatalf("failed configuration query changed task: %+v", stored)
			}
			for range 4 {
				pollDownloads(t, dq)
			}
			pending := models.GetPendingDownloadTasks(10)
			if len(pending) != 1 {
				t.Fatalf("database recovered but extraction was not retried: pending=%d", len(pending))
			}
			queued := pending[0]
			if !dq.Claim(t.Context(), queued) {
				t.Fatal("recovered pending extraction was not claimed")
			}
			if queued.ID != task.ID || queued.Status != models.DownloadStatusDownloading || queued.RetryCount != models.DefaultQueueRetryMax || queued.Error != "" {
				t.Fatalf("invalid recovered extraction: %+v", queued)
			}
		})
	}
}

func TestDownloadQueueConcurrentSchedulersClaimEachEndpointOnce(t *testing.T) {
	setupDownloadRetryTestDB(t)
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		cfg := saveDownloadRetryMediaConfig(t, kind, "http://media.invalid", "key")
		if err := models.AddDownloadTaskFromMediaLibrary(cfg, "shared-server", "item-1", "movie"); err != nil {
			t.Fatal(err)
		}
	}
	fetched := make(chan struct{}, 2)
	release := make(chan struct{})
	releaseQuery := sync.OnceFunc(func() { close(release) })
	var wg sync.WaitGroup
	if err := db.Db.Callback().Query().After("gorm:query").Register("review:both_pending_snapshots", func(tx *gorm.DB) {
		if tx.Statement.Table != "download_tasks" {
			return
		}
		if _, ok := tx.Statement.Dest.(*[]*models.DbDownloadTask); !ok {
			return
		}
		fetched <- struct{}{}
		<-release
	}); err != nil {
		t.Fatal(err)
	}
	dq := NewDownloadQueue(2)
	dq.baseInterval = time.Hour
	t.Cleanup(func() {
		releaseQuery()
		wg.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := dq.Shutdown(ctx); err != nil {
			t.Error(err)
			return
		}
		_ = db.Db.Callback().Query().Remove("review:both_pending_snapshots")
	})
	claimed := make(chan uint, 4)
	dq.prepareFn = nil
	dq.runFn = func(ctx context.Context, task *models.DbDownloadTask) {
		if dq.Claim(ctx, task) {
			claimed <- task.ID
		}
	}
	dq.Start()
	wg.Add(2)
	go func() { defer wg.Done(); dq.DispatchOnce(dq.generation) }()
	go func() { defer wg.Done(); dq.DispatchOnce(dq.generation) }()
	for range 2 {
		select {
		case <-fetched:
		case <-time.After(3 * time.Second):
			releaseQuery()
			wg.Wait()
			t.Fatal("did not fetch both pending snapshots")
		}
	}
	releaseQuery()
	wg.Wait()
	var ids []uint
	for range 2 {
		select {
		case id := <-claimed:
			ids = append(ids, id)
		case <-time.After(3 * time.Second):
			t.Fatal("重叠查询没有完成条件领取")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := dq.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	for len(claimed) > 0 {
		ids = append(ids, <-claimed)
	}
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatalf("each endpoint must be claimed once by overlapping schedulers: %v", ids)
	}
}

func TestDownloadQueueRetriesWithoutRemoteAuthorization(t *testing.T) {
	setupDownloadRetryTestDB(t)
	var remoteCalls atomic.Int32
	requested, release := make(chan struct{}, 1), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteCalls.Add(1)
		select {
		case requested <- struct{}{}:
		default:
		}
		<-release
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		saveDownloadRetryMediaConfig(t, kind, server.URL, "key")
	}
	tasks := []*models.DbDownloadTask{
		{Source: models.DownloadSourceEmbyMedia, SourceType: models.SourceTypeEmbyMedia, MediaServerID: "original", MediaServerItemId: "item-1"},
		{Source: models.DownloadSourceJellyfinMedia, SourceType: models.SourceTypeJellyfinMedia, MediaServerID: "original", MediaServerItemId: "item-1"},
		{Source: models.DownloadSourceLocalFile, SourceType: models.SourceTypeLocal, LocalSourcePath: "/synthetic/source", LocalFullPath: "/synthetic/target"},
	}
	expected := make(map[uint]*models.DbDownloadTask)
	for _, task := range tasks {
		task.Status, task.Error = models.DownloadStatusFailed, "earlier error"
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		expected[task.ID] = task
	}
	dq := newDownloadPollTestQueue(t)
	t.Cleanup(unblock)
	pollDownloads(t, dq)
	pending := pollDownloads(t, dq)
	queued := make(map[uint]bool)
	for _, task := range pending {
		want := expected[task.ID]
		if want == nil || queued[task.ID] || task.RetryCount != 1 || task.MediaServerID != want.MediaServerID || task.Source != want.Source || task.SourceType != want.SourceType {
			t.Fatalf("retry lost its identity or budget: %+v", task)
		}
		queued[task.ID] = true
	}
	if remoteCalls.Load() != 0 {
		t.Fatalf("retry scheduling made %d remote requests", remoteCalls.Load())
	}
	for _, task := range tasks {
		if !queued[task.ID] {
			t.Fatalf("task was not queued: %+v", task)
		}
	}
}

func TestDownloadQueueScopeReleaseAndResetRetryTriggerDuringCountSQL(t *testing.T) {
	t.Run("统计SQL期间释放作用域暂停后自动重试失败下载任务", func(t *testing.T) {
		for _, tc := range []struct {
			name           string
			pauseOnNthCall int
		}{
			{name: "CountRunnablePendingDownloadTasksExcluding期间释放", pauseOnNthCall: 1},
			{name: "CountRunnableDownloadingTasks期间释放", pauseOnNthCall: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				setupDownloadRetryTestDB(t)
				task := &models.DbDownloadTask{
					AccountId:  9,
					SyncPathId: 90,
					Source:     models.DownloadSourceStrm,
					SourceType: models.SourceType115,
					FileName:   "failed-download.nfo",
					Status:     models.DownloadStatusFailed,
					Error:      "transient download error",
					RetryCount: 0,
				}
				if err := db.Db.Create(task).Error; err != nil {
					t.Fatal(err)
				}

				dq := NewDownloadQueue(1)
				dq.baseInterval = time.Hour
				dq.prepareFn = nil
				dq.runFn = func(context.Context, *models.DbDownloadTask) {}
				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer cancel()
					if err := dq.Shutdown(ctx); err != nil {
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
					queryCallback  = "test:download_scope_release_during_count"
					updateCallback = "test:download_scope_release_retry_observed"
				)
				if err := db.Db.Callback().Query().After("gorm:query").Register(queryCallback, func(tx *gorm.DB) {
					if tx.Statement.Table != "download_tasks" {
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
					if tx.Statement.Table != "download_tasks" {
						return
					}
					updates, ok := tx.Statement.Dest.(map[string]any)
					if !ok || updates["status"] != models.DownloadStatusPending {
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

				releaseScope := dq.SuspendScope(models.TransferSuspendScope{AccountID: 9, SyncPathID: 90})
				dq.Start()
				dq.Signal()

				select {
				case <-paused:
				case <-time.After(3 * time.Second):
					t.Fatal("下载队列未进入目标统计 SQL")
				}

				releaseScope()
				resumeOnce()

				select {
				case <-retried:
				case <-time.After(3 * time.Second):
					t.Fatal("解除作用域暂停后失败下载任务未被自动重试")
				}

				var stored models.DbDownloadTask
				if err := db.Db.First(&stored, task.ID).Error; err != nil {
					t.Fatal(err)
				}
				if stored.Status != models.DownloadStatusPending || stored.RetryCount != 1 {
					t.Fatalf("失败下载任务未正确进入重试状态：status=%d retry=%d", stored.Status, stored.RetryCount)
				}
			})
		}
	})

	t.Run("统计SQL与重试SQL期间并发ResetRetryTrigger不会锁死空闲重试", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			pauseDuring string
		}{
			{name: "CountRunnableDownloadingTasks期间触发ResetRetryTrigger", pauseDuring: "count"},
			{name: "RetryFailedDownloadTasksExcluding期间触发ResetRetryTrigger", pauseDuring: "retry"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				setupDownloadRetryTestDB(t)
				cfg := &models.MediaServerConfig{
					MediaServerType: models.MediaServerEmby,
					Enabled:         false,
					ServerURL:       "http://media.invalid",
					APIKey:          "key",
				}
				if err := db.Db.Create(cfg).Error; err != nil {
					t.Fatal(err)
				}
				task := &models.DbDownloadTask{
					Source:            models.DownloadSourceEmbyMedia,
					SourceType:        models.SourceTypeEmbyMedia,
					MediaServerID:     "emby-1",
					MediaServerItemId: "item-99",
					Status:            models.DownloadStatusFailed,
					Error:             "earlier error",
					RetryCount:        0,
				}
				if err := db.Db.Create(task).Error; err != nil {
					t.Fatal(err)
				}

				dq := NewDownloadQueue(1)
				dq.baseInterval = time.Hour
				dq.prepareFn = nil
				dq.runFn = func(context.Context, *models.DbDownloadTask) {}
				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer cancel()
					if err := dq.Shutdown(ctx); err != nil {
						t.Error(err)
					}
				})

				var countQueries, retryQueries atomic.Int32
				paused := make(chan struct{})
				resume := make(chan struct{})
				retried := make(chan struct{}, 1)
				resumeOnce := sync.OnceFunc(func() { close(resume) })
				const (
					queryCallback  = "test:download_reset_retry_trigger_concurrent"
					updateCallback = "test:download_reset_retry_trigger_observed"
				)
				if err := db.Db.Callback().Query().After("gorm:query").Register(queryCallback, func(tx *gorm.DB) {
					if tx.Statement.Table != "download_tasks" {
						return
					}
					switch tx.Statement.Dest.(type) {
					case *int64:
						if tc.pauseDuring == "count" && countQueries.Add(1) == 2 {
							close(paused)
							<-resume
						}
					case *[]models.DbDownloadTask:
						if tc.pauseDuring == "retry" && retryQueries.Add(1) == 1 {
							close(paused)
							<-resume
						} else if tc.pauseDuring == "count" {
							retryQueries.Add(1)
						}
					}
				}); err != nil {
					t.Fatal(err)
				}
				if err := db.Db.Callback().Update().After("gorm:update").Register(updateCallback, func(tx *gorm.DB) {
					if tx.Statement.Table != "download_tasks" {
						return
					}
					updates, ok := tx.Statement.Dest.(map[string]any)
					if !ok || updates["status"] != models.DownloadStatusPending {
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

				dq.Start()
				dq.Signal()

				select {
				case <-paused:
				case <-time.After(3 * time.Second):
					t.Fatal("下载队列未进入目标 SQL 拦截点")
				}

				if err := db.Db.Model(cfg).Update("enabled", true).Error; err != nil {
					t.Fatal(err)
				}
				dq.ResetRetryTrigger()
				resumeOnce()

				select {
				case <-retried:
				case <-time.After(3 * time.Second):
					t.Fatal("并发 ResetRetryTrigger 后失败的 Emby 提取任务未被重新重试")
				}

				var stored models.DbDownloadTask
				if err := db.Db.First(&stored, task.ID).Error; err != nil {
					t.Fatal(err)
				}
				if stored.Status != models.DownloadStatusPending || stored.RetryCount != 1 {
					t.Fatalf("Emby 提取任务未进入重试状态：status=%d retry=%d", stored.Status, stored.RetryCount)
				}
				if tc.pauseDuring == "count" && retryQueries.Load() != 1 {
					t.Fatalf("过期统计快照应被直接跳过，仅在新轮询执行 1 次重试查询，实际 %d 次", retryQueries.Load())
				}
			})
		}
	})
}
