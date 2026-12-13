package taskcontrol

import (
	"context"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
	synccron "qmediasync/internal/scheduler/cron"
)

func setup(t *testing.T) *synccron.NewSyncQueueManager {
	t.Helper()
	oldDB, oldQueue, oldLogger := db.Db, synccron.GlobalNewSyncQueueManager, helpers.AppLogger
	conn, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "tasks.sqlite")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := conn.DB()
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	synccron.GlobalNewSyncQueueManager = nil
	q := synccron.InitNewSyncQueueManager()
	q.GetQueueStatus(models.SourceTypeLocal)
	q.PauseAll()
	if err := conn.AutoMigrate(&models.SyncPath{}, &models.ScrapePath{}, &models.Account{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := q.StopAllContext(context.Background()); err != nil {
			t.Error(err)
		}
		db.Db = oldDB
		synccron.GlobalNewSyncQueueManager = oldQueue
		helpers.AppLogger = oldLogger
		sqlDB.Close()
	})
	return q
}
func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("任务结果未到达")
		var zero T
		return zero
	}
}

func TestSubmissionRejectsWithoutChangingFullIntent(t *testing.T) {
	q := setup(t)
	path := models.SyncPath{SourceType: models.SourceTypeLocal}
	if err := db.Db.Create(&path).Error; err != nil {
		t.Fatal(err)
	}
	s := New(nil)
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	first, err := s.Submit(t.Context(), synccron.SyncTaskTypeStrm, path.ID, true)
	if err != nil || len(first.Accepted) != 1 {
		t.Fatal(first, err)
	}
	duplicate, err := s.Submit(t.Context(), synccron.SyncTaskTypeStrm, path.ID, true)
	if err != nil || len(duplicate.Rejected) != 1 || len(duplicate.Accepted) != 0 {
		t.Fatal(duplicate, err)
	}
	var saved models.SyncPath
	if err := db.Db.First(&saved, path.ID).Error; err != nil {
		t.Fatal(err)
	}
	if saved.IsFullSync {
		t.Fatal("未执行任务改变共享全量标志")
	}
	if q.CheckTaskStatus(path.ID, synccron.SyncTaskTypeStrm) != synccron.TaskStatusWaiting {
		t.Fatal("重复受理改变原任务")
	}
	if err := q.CancelTask(path.ID, synccron.SyncTaskTypeStrm); err != nil {
		t.Fatal(err)
	}
}

func TestSlowSummariesDoNotBlockTaskResultsOrDropAcceptedBatches(t *testing.T) {
	q := setup(t)
	path := models.SyncPath{SourceType: models.SourceTypeLocal}
	if err := db.Db.Create(&path).Error; err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	summaries := make(chan *notification.Notification, 128)
	var once sync.Once
	s := New(func(ctx context.Context, n *notification.Notification) error {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		summaries <- n
		return nil
	})
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	for i := range 128 {
		receipt, err := s.Submit(t.Context(), synccron.SyncTaskTypeStrm, path.ID, false)
		if err != nil || len(receipt.Accepted) != 1 {
			t.Fatal(i, receipt, err)
		}
		if err := q.CancelTask(path.ID, synccron.SyncTaskTypeStrm); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			receive(t, started)
		}
	}
	receipt, err := s.Submit(t.Context(), synccron.SyncTaskTypeStrm, path.ID, false)
	if err == nil || len(receipt.Accepted) > 0 {
		t.Fatal("拥塞未在受理前拒绝")
	}
	if q.CheckTaskStatus(path.ID, synccron.SyncTaskTypeStrm) != synccron.TaskStatusNone {
		t.Fatal("拥塞时偷偷入队")
	}
	close(release)
	for range 128 {
		summary := receive(t, summaries)
		if !strings.Contains(summary.Content, "取消 1") || !strings.Contains(summary.Content, "成功 0") {
			t.Fatal(summary)
		}
		if result := summary.BatchResult; result == nil || result.TaskName != "STRM 同步" || result.Cancelled != 1 || result.Succeeded+result.Failed+result.Partial+result.Incomplete+result.Rejected != 0 {
			t.Fatal("慢汇总丢失结果快照", result)
		}
	}
}

func TestListPagesDoNotDecodeUnusedConfiguration(t *testing.T) {
	setup(t)
	for i := range 105 {
		path := models.SyncPath{SourceType: models.SourceTypeLocal, BaseCid: fmt.Sprintf("directory-%d", i), RemotePath: fmt.Sprintf("/source/%d", i), LocalPath: "/target"}
		if err := db.Db.Create(&path).Error; err != nil {
			t.Fatal(err)
		}
	}
	s := New(nil)
	defer s.Stop(context.Background())
	queries := 0
	if err := db.Db.Callback().Query().Before("gorm:query").Register("test:count_list_queries", func(*gorm.DB) { queries++ }); err != nil {
		t.Fatal(err)
	}
	seen := map[uint]bool{}
	for page := 1; page <= 3; page++ {
		paths, total, err := s.List(t.Context(), synccron.SyncTaskTypeStrm, (page-1)*50, 50, "")
		if err != nil || total != 105 {
			t.Fatal(total, err)
		}
		for _, path := range paths {
			if seen[path.ID] {
				t.Fatal("分页重复目录")
			}
			seen[path.ID] = true
		}
	}
	if queries != 6 {
		t.Fatalf("列表执行了 %d 条查询，期望每页仅计数和目录查询", queries)
	}
	if len(seen) != 105 {
		t.Fatal("分页漏目录")
	}
	if _, _, err := s.List(t.Context(), synccron.SyncTaskTypeStrm, -1, 50, ""); err == nil {
		t.Fatal("负目录偏移未拒绝")
	}
	if _, _, err := s.List(t.Context(), synccron.SyncTaskType("unknown"), 0, 50, ""); err == nil {
		t.Fatal("未知任务类型未拒绝")
	}
}

func TestFastExecutionFailuresAreSealedIntoOneBatch(t *testing.T) {
	q := setup(t)
	for i := range 20 {
		if err := db.Db.Create(&models.SyncPath{BaseCid: fmt.Sprintf("missing-account-%d", i), SourceType: models.SourceTypeLocal, AccountId: 999}).Error; err != nil {
			t.Fatal(err)
		}
	}
	summaries := make(chan *notification.Notification, 2)
	s := New(func(_ context.Context, n *notification.Notification) error { summaries <- n; return nil })
	defer s.Stop(context.Background())
	q.ResumeAll()
	receipt, err := s.Submit(t.Context(), synccron.SyncTaskTypeStrm, 0, false)
	if err != nil || len(receipt.Accepted) != 20 {
		t.Fatal(receipt, err)
	}
	summary := receive(t, summaries)
	if !strings.Contains(summary.Content, "失败 20") || !strings.Contains(summary.Content, "成功 0") {
		t.Fatal("提前执行失败被遗漏或误报成功", summary)
	}
	if result := summary.BatchResult; result == nil || result.Failed != 20 || result.Succeeded+result.Partial+result.Incomplete+result.Cancelled+result.Rejected != 0 {
		t.Fatal("快速执行结果与快照不一致", result)
	}
	if err := q.StopAllContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case duplicate := <-summaries:
		t.Fatal("重复汇总", duplicate)
	default:
	}
}
