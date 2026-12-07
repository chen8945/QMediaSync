package models

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"qmediasync/internal/db"

	"gorm.io/gorm"
)

func TestDownloadQueueRetriesAfterDatabaseError(t *testing.T) {
	setupMediaDownloadTestDB(t)
	testDownloadQueueRetriesAfterDatabaseError(t)
}

func testDownloadQueueRetriesAfterDatabaseError(t *testing.T) {
	t.Helper()
	if err := db.Db.AutoMigrate(&DbDownloadTask{}, &MediaServerConfig{}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
		saveMediaDownloadConfig(t, kind, "http://media.invalid", "key")
	}
	tasks := []*DbDownloadTask{
		{Source: DownloadSourceEmbyMedia, SourceType: SourceTypeEmbyMedia, MediaServerID: "original", MediaServerItemId: mediaDownloadTestItem},
		{Source: DownloadSourceJellyfinMedia, SourceType: SourceTypeJellyfinMedia, MediaServerID: "original", MediaServerItemId: mediaDownloadTestItem},
		{Source: DownloadSourceLocalFile, SourceType: SourceTypeLocal, LocalSourcePath: "/synthetic/source", LocalFullPath: "/synthetic/target"},
		{Source: DownloadSourceLocalFile, SourceType: SourceTypeLocal, LocalSourcePath: "/synthetic/exhausted", LocalFullPath: "/synthetic/exhausted-target", RetryCount: DefaultQueueRetryMax},
	}
	for _, task := range tasks {
		task.Status, task.Error = DownloadStatusFailed, "earlier error"
		if err := createDownloadTaskWithDB(db.Db, task); err != nil {
			t.Fatal(err)
		}
	}
	var retryQueries atomic.Int32
	const callback = "test:download_retry_database_error"
	if err := db.Db.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table != "download_tasks" {
			return
		}
		if _, ok := tx.Statement.Dest.(*[]DbDownloadTask); ok && retryQueries.Add(1) == 1 {
			tx.AddError(errors.New("temporary database connection failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Db.Callback().Query().Remove(callback) })
	dq := newDownloadPollTestQueue(t)
	pollDownloads(t, dq)
	for _, task := range tasks {
		var stored DbDownloadTask
		if err := db.Db.First(&stored, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != DownloadStatusFailed || stored.RetryCount != task.RetryCount || stored.Error != task.Error {
			t.Fatalf("failed retry query changed task %d: %+v", task.ID, stored)
		}
	}
	for range 4 {
		pollDownloads(t, dq)
	}
	queued := make(map[uint]bool)
	for _, task := range GetPendingDownloadTasks(10) {
		if !dq.claim(t.Context(), task) {
			t.Fatalf("pending task %d was not claimed", task.ID)
		}
		if queued[task.ID] || task.RetryCount != DefaultQueueRetryMax || task.Status != DownloadStatusDownloading || task.Error != "" {
			t.Fatalf("invalid recovered download task: %+v", task)
		}
		queued[task.ID] = true
	}
	for i, task := range tasks {
		if queued[task.ID] != (i < 3) {
			t.Fatalf("recovery queued task %d (%s) = %t, want %t", task.ID, task.Source, queued[task.ID], i < 3)
		}
	}
	if err := db.Db.Model(&DbDownloadTask{}).Where("status = ?", DownloadStatusDownloading).Update("status", DownloadStatusFailed).Error; err != nil {
		t.Fatal(err)
	}
	for range 3 {
		pollDownloads(t, dq)
	}
	if len(GetPendingDownloadTasks(10)) != 0 || retryQueries.Load() != 3 {
		t.Fatalf("exhausted tasks or successful idle retry were repeated: queries=%d", retryQueries.Load())
	}
	for _, task := range tasks {
		var stored DbDownloadTask
		if err := db.Db.First(&stored, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != DownloadStatusFailed || stored.RetryCount != DefaultQueueRetryMax {
			t.Fatalf("retry limit was not preserved: %+v", stored)
		}
	}
}

// 固定慢轮询只隔离自动重试的SQL行为；正常准入由派发测试验证。
func newDownloadPollTestQueue(t *testing.T) *DQ {
	t.Helper()
	queue := NewDq(1)
	queue.interval = time.Hour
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

func pollDownloads(t *testing.T, queue *DQ) []*DbDownloadTask {
	t.Helper()
	queue.mutex.RLock()
	ctx := queue.generation
	queue.mutex.RUnlock()
	tasks, _ := queue.pendingTasks(ctx, 10, nil)
	return tasks
}

func TestDownloadQueuePauseKeepsIOAndShutdownCancelsIt(t *testing.T) {
	setupMediaDownloadTestDB(t)
	requested, cancelled := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(requested)
		<-r.Context().Done()
		close(cancelled)
	}))
	t.Cleanup(server.Close)
	task := &DbDownloadTask{Source: DownloadSourceStrm, SourceType: SourceTypeOpenList, Status: DownloadStatusPending,
		LocalFullPath: filepath.Join(t.TempDir(), "movie.nfo"), RemoteDownloadUrl: server.URL, Size: -1}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	queue := NewDq(1)
	query := queue.candidates
	queue.candidates = func(ctx context.Context, limit int, excluded []uint) ([]*DbDownloadTask, error) {
		tasks, err := query(ctx, limit, excluded)
		for _, task := range tasks {
			task.Account = &Account{SourceType: SourceTypeOpenList}
		}
		return tasks, err
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := queue.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	queue.Start()
	select {
	case <-requested:
	case <-time.After(3 * time.Second):
		t.Fatal("下载没有进入真实HTTP请求")
	}
	queue.Stop()
	select {
	case <-cancelled:
		t.Fatal("网页暂停不应取消在途IO")
	default:
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := queue.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cancelled:
	case <-ctx.Done():
		t.Fatal("最终关闭未取消HTTP请求")
	}
	if _, err := os.Stat(task.LocalFullPath); !os.IsNotExist(err) {
		t.Fatalf("取消不能发布不完整元数据：%v", err)
	}
	var stored DbDownloadTask
	if err := db.Db.First(&stored, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Status != DownloadStatusPending || stored.StartTime != 0 || stored.EndTime != 0 || stored.Error != "" || stored.RetryCount != 0 {
		t.Fatalf("取消的下载应保留完整待办状态：%+v", stored)
	}
}

func TestTransferDispatchImmediateWakeAndIdleBackoff(t *testing.T) {
	if got := maxIdlePollInterval(time.Hour); got != time.Hour {
		t.Fatalf("大轮询间隔不应被缩短：got=%v", got)
	}
	if got := maxIdlePollInterval(100 * time.Millisecond); got != 5*time.Second {
		t.Fatalf("100ms 基础间隔最大退避应为 5s：got=%v", got)
	}
	if got := maxIdlePollInterval(time.Second); got != 10*time.Second {
		t.Fatalf("1s 基础间隔最大退避应为 10s：got=%v", got)
	}
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var deltas []time.Duration
		last := time.Now()
		dispatch := newTransferDispatch[uint](
			1,
			100*time.Millisecond,
			func(id uint) uint { return id },
			func(context.Context, int, []uint) ([]uint, error) {
				mu.Lock()
				now := time.Now()
				deltas = append(deltas, now.Sub(last))
				last = now
				mu.Unlock()
				return nil, nil
			},
			func(context.Context, uint) {},
			nil,
		)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := dispatch.Shutdown(ctx); err != nil {
				t.Error(err)
			}
		})
		dispatch.Start()
		// 连续空闲退避序列：100ms -> 100ms -> 200ms -> 400ms -> 800ms -> 1600ms -> 3200ms -> 5s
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
		if len(gotDeltas) != len(want) {
			t.Fatalf("空闲退避查询次数不符：got=%v want=%v", gotDeltas, want)
		}
		for i := range want {
			if gotDeltas[i] != want[i] {
				t.Fatalf("第 %d 次退避间隔不符：got=%v want=%v (all=%v)", i+1, gotDeltas[i], want[i], gotDeltas)
			}
		}

		// 主动唤醒应立即触发且将后续空闲间隔重置回 100ms。
		dispatch.signal()
		synctest.Wait()
		mu.Lock()
		gotAfterWake := append([]time.Duration(nil), deltas...)
		mu.Unlock()
		if len(gotAfterWake) != 1 || gotAfterWake[0] != 0 {
			t.Fatalf("signal 后应立即唤醒一次调度：got=%v", gotAfterWake)
		}
		time.Sleep(100*time.Millisecond + time.Millisecond)
		synctest.Wait()
		mu.Lock()
		gotAfterReset := append([]time.Duration(nil), deltas...)
		mu.Unlock()
		if len(gotAfterReset) != 2 || gotAfterReset[1] != 100*time.Millisecond {
			t.Fatalf("signal 重置退避后下一次空闲应回到 100ms：got=%v", gotAfterReset)
		}
	})
}

func TestDownloadQueueAddTaskWakesImmediately(t *testing.T) {
	setupMediaDownloadTestDB(t)
	if err := db.Db.AutoMigrate(&DbDownloadTask{}); err != nil {
		t.Fatal(err)
	}
	queue := NewDq(1)
	queue.interval = time.Hour
	woke := make(chan struct{}, 4)
	origCandidates := queue.candidates
	queue.candidates = func(ctx context.Context, limit int, excluded []uint) ([]*DbDownloadTask, error) {
		select {
		case woke <- struct{}{}:
		default:
		}
		return origCandidates(ctx, limit, excluded)
	}
	prev := GlobalDownloadQueue
	GlobalDownloadQueue = queue
	t.Cleanup(func() {
		GlobalDownloadQueue = prev
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := queue.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	queue.Start()

	start := time.Now()
	if err := AddDownloadTaskFromSyncFile(&SyncFile{
		BaseModel:     BaseModel{ID: 1},
		AccountId:     1,
		SourceType:    SourceType115,
		SyncPathId:    2,
		FileName:      "wake.nfo",
		RemoteDirPath: "/movies",
		FileId:        "f-wake",
		V115PickCode:  "pc-wake",
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-woke:
		if elapsed := time.Since(start); elapsed >= 100*time.Millisecond {
			t.Fatalf("入队唤醒耗时过长：%v", elapsed)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("入队后未在 100ms 内唤醒下载队列")
	}
}
