package synccron

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/models"
)

func setupRollbackCronTest(t *testing.T) {
	t.Helper()
	<-StopScrapeRollbackCron().Done()
	previousDB := db.Db
	previousFn := rollbackScrapeMediaFile
	previousDelay := rollbackBatchDelay

	handle, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := handle.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := handle.AutoMigrate(&models.ScrapePath{}, &models.ScrapeMediaFile{}); err != nil {
		_ = sqlDB.Close()
		t.Fatal(err)
	}

	db.Db = handle
	rollbackBatchDelay = time.Millisecond

	t.Cleanup(func() {
		<-StopScrapeRollbackCron().Done()
		rollbackScrapeMediaFile = previousFn
		rollbackBatchDelay = previousDelay
		db.Db = previousDB
		_ = sqlDB.Close()
	})
}

func TestStartScrapeRollbackCronNonOverlappingAndStopsOnCancel(t *testing.T) {
	setupRollbackCronTest(t)

	path := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie}
	if err := db.Db.Create(path).Error; err != nil {
		t.Fatal(err)
	}
	// 创建超过单批 limit(10) 的记录以覆盖批间等待及取消退出。
	for i := range 11 {
		rec := &models.ScrapeMediaFile{
			ScrapePathId: path.ID,
			MediaType:    models.MediaTypeMovie,
			Name:         fmt.Sprintf("movie-%d", i),
			Status:       models.ScrapeMediaStatusRollbacking,
		}
		if err := db.Db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	rollbackBatchDelay = 5 * time.Second
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	var active atomic.Int32
	var calls atomic.Int32
	var overlapDetected atomic.Bool

	rollbackScrapeMediaFile = func(_ *models.ScrapePath, mf *models.ScrapeMediaFile) error {
		if active.Add(1) > 1 {
			overlapDetected.Store(true)
		}
		defer active.Add(-1)
		calls.Add(1)
		startOnce.Do(func() { close(started) })
		<-release
		return db.Db.Delete(&models.ScrapeMediaFile{}, mf.ID).Error
	}

	StartScrapeRollbackCron()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("首个回滚任务未启动")
	}

	// 并发触发多次，必须全部跳过，不能重叠启动。
	var triggers sync.WaitGroup
	for range 8 {
		triggers.Go(StartScrapeRollbackCron)
	}
	triggers.Wait()

	close(release)

	// 在第一批完成后立即停止，批间 5s 等待必须响应取消及时退出。
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() < 10 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if calls.Load() != 10 {
		t.Fatalf("首批处理数量 = %d，期望 10", calls.Load())
	}

	stopDone := make(chan struct{})
	go func() {
		<-StopScrapeRollbackCron().Done()
		close(stopDone)
	}()
	select {
	case <-stopDone:
	case <-time.After(time.Second):
		t.Fatal("StopScrapeRollbackCron 未能在批间等待期间取消并退出")
	}
	if overlapDetected.Load() {
		t.Fatal("检测到并发重叠执行刮削回滚")
	}
}

func TestStartScrapeRollbackCronExitsOnPersistentFailureAndUnsupportedRows(t *testing.T) {
	setupRollbackCronTest(t)

	path := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow}
	if err := db.Db.Create(path).Error; err != nil {
		t.Fatal(err)
	}

	failing := &models.ScrapeMediaFile{
		ScrapePathId: path.ID,
		MediaType:    models.MediaTypeMovie,
		Name:         "persistent-fail",
		Status:       models.ScrapeMediaStatusRollbacking,
	}
	unsupported := &models.ScrapeMediaFile{
		ScrapePathId: path.ID,
		MediaType:    models.MediaTypeTvShow,
		Name:         "tv-unsupported",
		Status:       models.ScrapeMediaStatusRollbacking,
	}
	succeeding := &models.ScrapeMediaFile{
		ScrapePathId: path.ID,
		MediaType:    models.MediaTypeMovie,
		Name:         "ok-movie",
		Status:       models.ScrapeMediaStatusRollbacking,
	}
	for _, rec := range []*models.ScrapeMediaFile{failing, unsupported, succeeding} {
		if err := db.Db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	var calls atomic.Int32
	rollbackScrapeMediaFile = func(_ *models.ScrapePath, mf *models.ScrapeMediaFile) error {
		calls.Add(1)
		switch mf.ID {
		case failing.ID:
			return errors.New("disk error")
		case unsupported.ID:
			// 模拟 tvShowScrapeImpl.Rollback 返回 nil 但未删除记录
			return nil
		case succeeding.ID:
			return db.Db.Delete(&models.ScrapeMediaFile{}, mf.ID).Error
		default:
			return nil
		}
	}

	StartScrapeRollbackCron()
	deadline := time.Now().Add(2 * time.Second)
	for rollbackCronRunning.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if rollbackCronRunning.Load() {
		t.Fatal("回滚任务未在有限失败后自然退出")
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("每条记录应各自仅处理 1 次，实际 %d 次", got)
	}

	var gotFailing, gotUnsupported models.ScrapeMediaFile
	if err := db.Db.First(&gotFailing, failing.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(&gotUnsupported, unsupported.ID).Error; err != nil {
		t.Fatal(err)
	}
	if gotFailing.Status != models.ScrapeMediaStatusRenameFailed || gotFailing.FailedReason == "" {
		t.Fatalf("失败记录未移出 rollbacking 状态：%+v", gotFailing)
	}
	if gotUnsupported.Status != models.ScrapeMediaStatusRenameFailed || gotUnsupported.FailedReason == "" {
		t.Fatalf("未支持回滚的记录未移出 rollbacking 状态：%+v", gotUnsupported)
	}
	var remaining int64
	if err := db.Db.Model(&models.ScrapeMediaFile{}).Where("status = ?", models.ScrapeMediaStatusRollbacking).Count(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("不应残留 rollbacking 记录，实际 %d 条", remaining)
	}
	_ = context.Canceled
}

func TestStartStopScrapeRollbackCronConcurrentRace(t *testing.T) {
	setupRollbackCronTest(t)

	path := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie}
	if err := db.Db.Create(path).Error; err != nil {
		t.Fatal(err)
	}
	rec := &models.ScrapeMediaFile{
		ScrapePathId: path.ID,
		MediaType:    models.MediaTypeMovie,
		Name:         "race-movie",
		Status:       models.ScrapeMediaStatusRollbacking,
	}
	if err := db.Db.Create(rec).Error; err != nil {
		t.Fatal(err)
	}

	t.Run("concurrent_start_and_stop_leave_no_active_run", func(t *testing.T) {
		var active atomic.Int32
		var overlapDetected atomic.Bool

		rollbackScrapeMediaFile = func(_ *models.ScrapePath, _ *models.ScrapeMediaFile) error {
			if active.Add(1) > 1 {
				overlapDetected.Store(true)
			}
			defer active.Add(-1)
			time.Sleep(time.Millisecond)
			return errors.New("simulated failure")
		}

		for round := range 50 {
			if err := db.Db.Model(&models.ScrapeMediaFile{}).
				Where("id = ?", rec.ID).
				Update("status", models.ScrapeMediaStatusRollbacking).Error; err != nil {
				t.Fatal(err)
			}

			startGate := make(chan struct{})
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() {
					<-startGate
					StartScrapeRollbackCron()
				})
				wg.Go(func() {
					<-startGate
					<-StopScrapeRollbackCron().Done()
				})
			}
			close(startGate)
			wg.Wait()

			stopDone := make(chan struct{})
			go func() {
				<-StopScrapeRollbackCron().Done()
				close(stopDone)
			}()
			select {
			case <-stopDone:
			case <-time.After(2 * time.Second):
				t.Fatalf("第 %d 轮 StopScrapeRollbackCron 等待超时", round)
			}

			if active.Load() != 0 {
				t.Fatalf("第 %d 轮 StopScrapeRollbackCron 返回后仍有活跃回滚执行：active=%d", round, active.Load())
			}
			if rollbackCronRunning.Load() {
				t.Fatalf("第 %d 轮 StopScrapeRollbackCron 返回后状态仍为运行中", round)
			}
		}

		if overlapDetected.Load() {
			t.Fatal("并发 Start/Stop 期间检测到重叠执行刮削回滚")
		}
	})

	t.Run("concurrent_stop_calls_all_wait_until_exit", func(t *testing.T) {
		if err := db.Db.Model(&models.ScrapeMediaFile{}).
			Where("id = ?", rec.ID).
			Update("status", models.ScrapeMediaStatusRollbacking).Error; err != nil {
			t.Fatal(err)
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		var enteredOnce sync.Once

		rollbackScrapeMediaFile = func(_ *models.ScrapePath, _ *models.ScrapeMediaFile) error {
			enteredOnce.Do(func() { close(entered) })
			<-release
			return errors.New("simulated failure")
		}

		StartScrapeRollbackCron()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("回滚任务未启动")
		}

		stop1 := StopScrapeRollbackCron()
		stop2 := StopScrapeRollbackCron()

		select {
		case <-stop1.Done():
			close(release)
			t.Fatal("首个 StopScrapeRollbackCron 在回滚退出前提前返回")
		case <-stop2.Done():
			close(release)
			t.Fatal("并发第二个 StopScrapeRollbackCron 在回滚退出前提前返回")
		case <-time.After(30 * time.Millisecond):
		}

		close(release)
		for i, stopCtx := range []context.Context{stop1, stop2} {
			select {
			case <-stopCtx.Done():
			case <-time.After(2 * time.Second):
				t.Fatalf("StopScrapeRollbackCron #%d 在回滚退出后未完成等待", i+1)
			}
		}
		if rollbackCronRunning.Load() {
			t.Fatal("所有 StopScrapeRollbackCron 返回后状态仍为运行中")
		}
	})
}
