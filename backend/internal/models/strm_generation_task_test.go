package models

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
)

func setupStrmGenerationTaskTestDB(t *testing.T) {
	t.Helper()
	oldDB, oldLogger := db.Db, helpers.AppLogger
	if helpers.AppLogger == nil {
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	}
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDb, err := testDb.DB()
	if err != nil {
		t.Fatalf("读取底层测试数据库失败: %v", err)
	}
	sqlDb.SetMaxOpenConns(1)
	db.Db = testDb
	t.Cleanup(func() {
		db.Db, helpers.AppLogger = oldDB, oldLogger
		_ = sqlDb.Close()
	})
	if err := db.Db.AutoMigrate(&StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
}

func setupConcurrentStrmGenerationTaskTestDB(t *testing.T) {
	t.Helper()
	oldDB, oldLogger := db.Db, helpers.AppLogger
	if helpers.AppLogger == nil {
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	}
	testDb, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "strm-generation.db")), &gorm.Config{
		SkipDefaultTransaction: true,
	})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDb, err := testDb.DB()
	if err != nil {
		t.Fatalf("读取底层测试数据库失败: %v", err)
	}
	t.Cleanup(func() {
		db.Db, helpers.AppLogger = oldDB, oldLogger
		_ = sqlDb.Close()
	})
	sqlDb.SetMaxOpenConns(16)
	db.Db = testDb
	if err := db.Db.AutoMigrate(&StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
}

func TestBuildStrmRequestHashUsesShortStableDigest(t *testing.T) {
	longPath := "/remote/" + strings.Repeat("very-long-path-segment/", 20)
	longFileName := strings.Repeat("movie-", 60) + ".mkv"

	first := BuildStrmRequestHash("webhook:file", "10", longPath, longFileName)
	second := BuildStrmRequestHash("webhook:file", "10", longPath, longFileName)

	if first != second {
		t.Fatalf("相同输入生成的 request_hash 不稳定: %s != %s", first, second)
	}
	if len(first) > 255 {
		t.Fatalf("request_hash 长度 = %d，期望不超过 255: %s", len(first), first)
	}
	if !strings.HasPrefix(first, "webhook:file:v2:") {
		t.Fatalf("request_hash = %s，期望使用 v2 前缀", first)
	}
	if strings.Contains(first, longPath) || strings.Contains(first, longFileName) {
		t.Fatalf("request_hash 不应包含明文长路径或文件名: %s", first)
	}

	ambiguousA := BuildStrmRequestHash("webhook:file", "ab", "c")
	ambiguousB := BuildStrmRequestHash("webhook:file", "a", "bc")
	if ambiguousA == ambiguousB {
		t.Fatalf("长度前缀序列化应区分字段边界: %s", ambiguousA)
	}
}

func TestEnqueueStrmGenerationTaskDedupesRequestHash(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	first, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeFile,
		SyncPathId:  10,
		AccountId:   2,
		FileId:      "file-1",
		RequestHash: "sync:10:file:file-1",
	})
	if err != nil {
		t.Fatalf("首次入队失败: %v", err)
	}

	second, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeFile,
		SyncPathId:  10,
		AccountId:   2,
		FileId:      "file-1",
		RequestHash: "sync:10:file:file-1",
	})
	if err != nil {
		t.Fatalf("重复入队失败: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("重复 request_hash 应返回已有任务，got %d want %d", second.ID, first.ID)
	}

	var count int64
	if err := db.Db.Model(&StrmGenerationTask{}).Count(&count).Error; err != nil {
		t.Fatalf("统计任务失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("任务数量 = %d，期望 1", count)
	}
}

func TestEnqueueStrmGenerationTaskConcurrentSameRequestHashReusesExisting(t *testing.T) {
	setupConcurrentStrmGenerationTaskTestDB(t)

	const workers = 8
	requestHash := "webhook:file:concurrent-same-request"
	ready := make(chan struct{}, workers)
	release := make(chan struct{})
	var releaseOnce sync.Once
	callbackName := "qms:test_block_strm_concurrent_create"
	if err := db.Db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
		task, ok := tx.Statement.Dest.(*StrmGenerationTask)
		if !ok || task.RequestHash != requestHash {
			return
		}
		ready <- struct{}{}
		<-release
	}); err != nil {
		t.Fatalf("注册测试 callback 失败: %v", err)
	}
	t.Cleanup(func() {
		releaseOnce.Do(func() {
			close(release)
		})
		_ = db.Db.Callback().Create().Remove(callbackName)
	})

	var wg sync.WaitGroup
	start := make(chan struct{})
	ids := make(chan uint, workers)
	errs := make(chan error, workers)
	for i := range workers {
		wg.Go(func() {
			<-start
			task, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
				Source:      StrmGenerationSourceWebhook,
				TaskType:    StrmGenerationTaskTypeFile,
				SyncPathId:  10,
				AccountId:   2,
				FileId:      "file-concurrent",
				PickCode:    "pick-concurrent",
				FileName:    "movie.mkv",
				RequestHash: requestHash,
			})
			if err != nil {
				errs <- err
				return
			}
			if task == nil {
				errs <- errors.New("入队返回空 STRM 任务")
				return
			}
			if task.RequestHash != requestHash {
				errs <- fmt.Errorf("worker %d 返回 request_hash = %s，期望 %s", i, task.RequestHash, requestHash)
				return
			}
			ids <- task.ID
		})
	}
	close(start)
	for i := range workers {
		select {
		case <-ready:
		case <-time.After(3 * time.Second):
			releaseOnce.Do(func() {
				close(release)
			})
			t.Fatalf("等待第 %d 个并发创建进入 callback 超时", i+1)
		}
	}
	releaseOnce.Do(func() {
		close(release)
	})
	wg.Wait()
	close(ids)
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("并发重复入队返回错误: %v", err)
		}
	}
	var firstID uint
	for id := range ids {
		if id == 0 {
			t.Fatal("并发重复入队返回空任务 ID")
		}
		if firstID == 0 {
			firstID = id
			continue
		}
		if id != firstID {
			t.Fatalf("并发重复入队返回不同任务 ID: got %d want %d", id, firstID)
		}
	}

	var count int64
	if err := db.Db.Model(&StrmGenerationTask{}).Where("request_hash = ?", requestHash).Count(&count).Error; err != nil {
		t.Fatalf("统计 request_hash 任务失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("request_hash=%s 的任务数量 = %d，期望 1", requestHash, count)
	}
}

func TestEnqueueStrmGenerationTaskTreatsWaitingChildrenAsActive(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	first, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  10,
		AccountId:   2,
		TotalItems:  2,
		Status:      StrmGenerationStatusWaitingChildren,
		RequestHash: "webhook:batch:10:false:false:hash",
	})
	if err != nil {
		t.Fatalf("首次批量父任务入队失败: %v", err)
	}

	second, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  10,
		AccountId:   2,
		TotalItems:  2,
		Status:      StrmGenerationStatusWaitingChildren,
		RequestHash: "webhook:batch:10:false:false:hash",
	})
	if err != nil {
		t.Fatalf("重复批量父任务入队失败: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("等待子任务完成的父任务应复用，got %d want %d", second.ID, first.ID)
	}
}

func TestEnqueueStrmGenerationTaskTreatsFinalizingAsActive(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	first, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeFile,
		SyncPathId:  10,
		AccountId:   2,
		FileId:      "file-finalizing",
		Status:      StrmGenerationStatusFinalizing,
		RequestHash: "sync:10:file:file-finalizing",
	})
	if err != nil {
		t.Fatalf("首次收尾中任务入队失败: %v", err)
	}

	second, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeFile,
		SyncPathId:  10,
		AccountId:   2,
		FileId:      "file-finalizing",
		RequestHash: "sync:10:file:file-finalizing",
	})
	if err != nil {
		t.Fatalf("重复收尾中任务入队失败: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("收尾中任务应复用，got %d want %d", second.ID, first.ID)
	}
}

func TestEnqueueStrmGenerationFileArchivesFailedRequestHash(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	first, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeFile,
		SyncPathId:  10,
		AccountId:   2,
		FileId:      "file-1",
		RequestHash: "sync:10:file:file-1",
	})
	if err != nil {
		t.Fatalf("首次单文件任务入队失败: %v", err)
	}
	if err := first.MarkFailed("生成 STRM 失败"); err != nil {
		t.Fatalf("标记单文件任务失败失败: %v", err)
	}

	second, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeFile,
		SyncPathId:  10,
		AccountId:   2,
		FileId:      "file-1",
		RequestHash: "sync:10:file:file-1",
	})
	if err != nil {
		t.Fatalf("失败后单文件任务重新入队失败: %v", err)
	}
	if second.ID == first.ID {
		t.Fatalf("失败任务再次入队应创建新任务，仍返回 ID %d", second.ID)
	}
	if second.Status != StrmGenerationStatusPending {
		t.Fatalf("新任务状态 = %s，期望 pending", second.Status)
	}

	var archived StrmGenerationTask
	if err := db.Db.First(&archived, first.ID).Error; err != nil {
		t.Fatalf("读取归档任务失败: %v", err)
	}
	if archived.RequestHash == "sync:10:file:file-1" {
		t.Fatalf("旧失败任务 request_hash 未归档: %s", archived.RequestHash)
	}
}

func TestEnqueueStrmGenerationDirectoryScanDedupesOnlyActiveTasks(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	first, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:        StrmGenerationSourceWebhook,
		TaskType:      StrmGenerationTaskTypeDirectoryScan,
		SyncPathId:    10,
		AccountId:     2,
		DirectoryPath: "/remote/show",
		RequestHash:   "webhook:directory:10::/remote/show",
	})
	if err != nil {
		t.Fatalf("首次目录扫描入队失败: %v", err)
	}

	activeDuplicate, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:        StrmGenerationSourceWebhook,
		TaskType:      StrmGenerationTaskTypeDirectoryScan,
		SyncPathId:    10,
		AccountId:     2,
		DirectoryPath: "/remote/show",
		RequestHash:   "webhook:directory:10::/remote/show",
	})
	if err != nil {
		t.Fatalf("运行中目录扫描重复入队失败: %v", err)
	}
	if activeDuplicate.ID != first.ID {
		t.Fatalf("未完成目录扫描应去重，got %d want %d", activeDuplicate.ID, first.ID)
	}

	first.Status = StrmGenerationStatusCompleted
	if err := db.Db.Save(first).Error; err != nil {
		t.Fatalf("标记目录扫描完成失败: %v", err)
	}

	afterCompleted, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:        StrmGenerationSourceWebhook,
		TaskType:      StrmGenerationTaskTypeDirectoryScan,
		SyncPathId:    10,
		AccountId:     2,
		DirectoryPath: "/remote/show",
		RequestHash:   "webhook:directory:10::/remote/show",
	})
	if err != nil {
		t.Fatalf("完成后目录扫描重新入队失败: %v", err)
	}
	if afterCompleted.ID == first.ID {
		t.Fatalf("已完成目录扫描再次请求应创建新任务，仍返回 ID %d", afterCompleted.ID)
	}

	var count int64
	if err := db.Db.Model(&StrmGenerationTask{}).Count(&count).Error; err != nil {
		t.Fatalf("统计任务失败: %v", err)
	}
	if count != 2 {
		t.Fatalf("任务数量 = %d，期望 2", count)
	}
}

func TestStrmGenerationTaskWebhookOptionsDefaultFalse(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	task, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:     StrmGenerationSourceWebhook,
		TaskType:   StrmGenerationTaskTypeFile,
		SyncPathId: 1,
		FileId:     "file-1",
		PickCode:   "pick-1",
	})
	if err != nil {
		t.Fatalf("创建 STRM 任务失败: %v", err)
	}
	if task.DownloadMeta || task.RefreshEmby {
		t.Fatalf("Webhook 开关默认值 = download_meta:%v refresh_emby:%v，期望均为 false", task.DownloadMeta, task.RefreshEmby)
	}
}

func TestStrmGenerationTaskRefreshTargetsMergeAndLibraryOverride(t *testing.T) {
	task := &StrmGenerationTask{}
	task.MergeRefreshTargets([]EmbyRefreshTarget{
		{
			TargetType:        EmbyRefreshTargetTypeItem,
			ItemID:            "movie-1",
			ItemName:          "电影 1",
			FallbackLibraryId: "lib-movie",
		},
		{
			TargetType:          EmbyRefreshTargetTypeLibrary,
			FallbackLibraryId:   "lib-movie",
			FallbackLibraryName: "电影库",
		},
		{
			TargetType:        EmbyRefreshTargetTypeItem,
			ItemID:            "movie-2",
			ItemName:          "电影 2",
			FallbackLibraryId: "lib-movie",
		},
		{
			TargetType:        EmbyRefreshTargetTypeItem,
			ItemID:            "season-1",
			ItemName:          "第一季",
			ItemType:          "Season",
			Recursive:         true,
			FallbackLibraryId: "lib-tv",
		},
	})

	got := task.GetRefreshTargets()
	if len(got) != 2 {
		t.Fatalf("刷新目标数量 = %d，期望电影库 + season 两个目标: %+v", len(got), got)
	}
	if got[0].TargetType != EmbyRefreshTargetTypeLibrary || got[0].FallbackLibraryId != "lib-movie" {
		t.Fatalf("第一个目标 = %+v，期望 lib-movie 媒体库目标", got[0])
	}
	if got[1].TargetType != EmbyRefreshTargetTypeItem || got[1].ItemID != "season-1" {
		t.Fatalf("第二个目标 = %+v，期望 season-1 item 目标", got[1])
	}
}

func TestMergeRefreshLibraryTargetMergesAndDeduplicatesLocalPaths(t *testing.T) {
	task := &StrmGenerationTask{}
	task.MergeRefreshTargets([]EmbyRefreshTarget{
		{
			MediaServerType: MediaServerEmby,
			TargetType:      EmbyRefreshTargetTypeLibrary,
			SyncPathID:      10,
			LocalPath:       "/strm/movies/A.strm",
			LocalPaths:      []string{"/strm/movies/A.strm", "/strm/anime/B.strm"},
		},
		{
			MediaServerType: MediaServerEmby,
			TargetType:      EmbyRefreshTargetTypeLibrary,
			SyncPathID:      10,
			LocalPath:       " /strm/anime/B.strm ",
			LocalPaths:      []string{"/strm/tv/C.strm", ""},
		},
	})

	got := task.GetRefreshTargets()
	if len(got) != 1 {
		t.Fatalf("合并后目标数量 = %d，期望 1: %+v", len(got), got)
	}
	wantPaths := []string{"/strm/movies/A.strm", "/strm/anime/B.strm", "/strm/tv/C.strm"}
	collected := got[0].CollectedLocalPaths()
	if len(collected) != len(wantPaths) {
		t.Fatalf("合并后路径 = %v，期望 %v", collected, wantPaths)
	}
	for idx := range wantPaths {
		if collected[idx] != wantPaths[idx] {
			t.Fatalf("合并后路径[%d] = %q，期望 %q（完整=%v）", idx, collected[idx], wantPaths[idx], collected)
		}
	}
	if got[0].LocalPath != wantPaths[0] || len(got[0].LocalPaths) != len(wantPaths) {
		t.Fatalf("LocalPath=%q LocalPaths=%v，期望保留合并去重后的路径切片", got[0].LocalPath, got[0].LocalPaths)
	}
}

func TestMergeRefreshLibraryTargetPreservesGenericFallbackWhenMixedWithLocalPaths(t *testing.T) {
	generic := EmbyRefreshTarget{
		MediaServerType: MediaServerEmby,
		TargetType:      EmbyRefreshTargetTypeLibrary,
		SyncPathID:      10,
	}
	scoped := EmbyRefreshTarget{
		MediaServerType: MediaServerEmby,
		TargetType:      EmbyRefreshTargetTypeLibrary,
		SyncPathID:      10,
		LocalPath:       "/strm/movies/A.strm",
	}

	for _, tc := range []struct {
		name    string
		targets []EmbyRefreshTarget
	}{
		{name: "generic_then_scoped", targets: []EmbyRefreshTarget{generic, scoped}},
		{name: "scoped_then_generic", targets: []EmbyRefreshTarget{scoped, generic}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := &StrmGenerationTask{}
			task.MergeRefreshTargets(tc.targets)
			got := task.GetRefreshTargets()
			if len(got) != 2 {
				t.Fatalf("合并后应保留无路径通用回退与精准路径目标，got=%+v", got)
			}
			if len(got[0].CollectedLocalPaths()) != 0 {
				t.Fatalf("无路径通用回退目标被窄化为带路径目标：%#v", got[0])
			}
			if paths := got[1].CollectedLocalPaths(); len(paths) != 1 || paths[0] != "/strm/movies/A.strm" {
				t.Fatalf("精准路径目标丢失：got=%v", paths)
			}
		})
	}

	// 防御性校验：直接合并无路径通用回退与带路径目标时，不应窄化为仅刷新单路径。
	direct := mergeRefreshLibraryTarget(scoped, generic)
	if len(direct.CollectedLocalPaths()) != 0 {
		t.Fatalf("mergeRefreshLibraryTarget 混入通用回退时应保持无路径通用语义，got=%+v", direct)
	}
}

func TestStrmGenerationParentReadyForRefresh(t *testing.T) {
	parent := &StrmGenerationTask{
		TotalItems:    3,
		AcceptedItems: 3,
		FailedItems:   0,
		ChangedItems:  1,
		RefreshEmby:   true,
		Status:        StrmGenerationStatusCompleted,
	}
	if !parent.IsReadyToSubmitRefresh() {
		t.Fatal("全部子任务成功完成且有变化时应可提交刷新")
	}
	parent.RefreshSubmitted = true
	if parent.IsReadyToSubmitRefresh() {
		t.Fatal("已提交刷新后不应再次提交")
	}

	parent.RefreshSubmitted = false
	parent.AcceptedItems = 2
	parent.FailedItems = 1
	if parent.IsReadyToSubmitRefresh() {
		t.Fatal("父任务存在失败子项时不应提交刷新")
	}

	parent.AcceptedItems = 3
	parent.FailedItems = 0
	parent.Status = StrmGenerationStatusFailed
	if parent.IsReadyToSubmitRefresh() {
		t.Fatal("父任务失败时不应提交刷新")
	}
	parent.Status = StrmGenerationStatusWaitingChildren
	if parent.IsReadyToSubmitRefresh() {
		t.Fatal("父任务仍在等待子任务时不应提交刷新")
	}
	parent.Status = StrmGenerationStatusFinalizing
	if parent.IsReadyToSubmitRefresh() {
		t.Fatal("父任务仍在收尾时不应提交刷新")
	}
}

func TestStrmGenerationTaskRetryAndRunningReset(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	task, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:       StrmGenerationSourceUploadCompleted,
		TaskType:     StrmGenerationTaskTypeFile,
		SyncPathId:   10,
		AccountId:    2,
		FileId:       "file-2",
		UploadTaskId: 99,
		RequestHash:  "sync:10:file:file-2",
	})
	if err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	if task.UploadTaskId != 99 {
		t.Fatalf("upload_task_id = %d，期望 99", task.UploadTaskId)
	}

	if err := task.MarkFailed("生成 STRM 失败"); err != nil {
		t.Fatalf("标记失败失败: %v", err)
	}
	var failed StrmGenerationTask
	if err := db.Db.First(&failed, task.ID).Error; err != nil {
		t.Fatalf("读取失败任务失败: %v", err)
	}
	if failed.Status != StrmGenerationStatusFailed || failed.RetryCount != 1 || failed.LastError != "生成 STRM 失败" {
		t.Fatalf("失败任务 = %+v，期望 failed/retry_count=1/last_error", failed)
	}

	running := &StrmGenerationTask{
		Source:     StrmGenerationSourceWebhook,
		TaskType:   StrmGenerationTaskTypeFile,
		SyncPathId: 10,
		AccountId:  2,
		FileId:     "file-running",
		Status:     StrmGenerationStatusRunning,
	}
	if err := db.Db.Create(running).Error; err != nil {
		t.Fatalf("创建 running 任务失败: %v", err)
	}
	if err := ResetRunningStrmGenerationTasks(); err != nil {
		t.Fatalf("恢复 running 任务失败: %v", err)
	}
	var reset StrmGenerationTask
	if err := db.Db.First(&reset, running.ID).Error; err != nil {
		t.Fatalf("读取重置任务失败: %v", err)
	}
	if reset.Status != StrmGenerationStatusPending {
		t.Fatalf("running 重置后 status = %s，期望 pending", reset.Status)
	}
}

func TestStrmGenerationTaskRunningAndCompletedTransitions(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	task, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:     StrmGenerationSourceUploadCompleted,
		TaskType:   StrmGenerationTaskTypeFile,
		SyncPathId: 10,
		AccountId:  2,
		FileId:     "file-transition",
	})
	if err != nil {
		t.Fatalf("入队失败: %v", err)
	}

	if err := task.MarkRunning(); err != nil {
		t.Fatalf("标记 running 失败: %v", err)
	}
	var running StrmGenerationTask
	if err := db.Db.First(&running, task.ID).Error; err != nil {
		t.Fatalf("读取 running 任务失败: %v", err)
	}
	if running.Status != StrmGenerationStatusRunning || running.LastError != "" {
		t.Fatalf("running 任务 = %+v，期望 status=running 且清空 last_error", running)
	}

	if err := running.MarkCompleted(); err != nil {
		t.Fatalf("标记 completed 失败: %v", err)
	}
	var completed StrmGenerationTask
	if err := db.Db.First(&completed, task.ID).Error; err != nil {
		t.Fatalf("读取 completed 任务失败: %v", err)
	}
	if completed.Status != StrmGenerationStatusCompleted || completed.LastError != "" {
		t.Fatalf("completed 任务 = %+v，期望 completed 且无错误", completed)
	}
}

func TestStrmGenerationTaskMarkDirectoryScanExpanded(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	tests := []struct {
		name       string
		totalItems int
		wantStatus StrmGenerationStatus
	}{
		{
			name:       "有子任务时等待子任务汇总",
			totalItems: 2,
			wantStatus: StrmGenerationStatusWaitingChildren,
		},
		{
			name:       "空目录直接完成",
			totalItems: 0,
			wantStatus: StrmGenerationStatusCompleted,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
				Source:      StrmGenerationSourceWebhook,
				TaskType:    StrmGenerationTaskTypeDirectoryScan,
				SyncPathId:  10,
				AccountId:   2,
				Status:      StrmGenerationStatusRunning,
				TotalItems:  99,
				RequestHash: "webhook:directory:expanded:" + tt.name,
			})
			if err != nil {
				t.Fatalf("创建目录扫描任务失败: %v", err)
			}

			if err := task.MarkDirectoryScanExpanded(tt.totalItems); err != nil {
				t.Fatalf("标记目录扫描展开完成失败: %v", err)
			}

			var got StrmGenerationTask
			if err := db.Db.First(&got, task.ID).Error; err != nil {
				t.Fatalf("读取目录扫描任务失败: %v", err)
			}
			if got.Status != tt.wantStatus ||
				got.TotalItems != tt.totalItems ||
				got.AcceptedItems != 0 ||
				got.FailedItems != 0 ||
				got.LastError != "" {
				t.Fatalf("目录扫描任务 = %+v，期望 status=%s total_items=%d 且清空统计", got, tt.wantStatus, tt.totalItems)
			}
		})
	}
}

func TestGetPendingStrmGenerationTasksFiltersAndOrders(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	first, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:     StrmGenerationSourceWebhook,
		TaskType:   StrmGenerationTaskTypeFile,
		SyncPathId: 10,
		AccountId:  2,
		FileId:     "file-pending-1",
	})
	if err != nil {
		t.Fatalf("创建第一个 pending 任务失败: %v", err)
	}
	if _, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:     StrmGenerationSourceWebhook,
		TaskType:   StrmGenerationTaskTypeFile,
		SyncPathId: 10,
		AccountId:  2,
		FileId:     "file-running",
		Status:     StrmGenerationStatusRunning,
	}); err != nil {
		t.Fatalf("创建 running 任务失败: %v", err)
	}
	if _, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:     StrmGenerationSourceWebhook,
		TaskType:   StrmGenerationTaskTypeFile,
		SyncPathId: 10,
		AccountId:  2,
		FileId:     "file-failed",
		Status:     StrmGenerationStatusFailed,
	}); err != nil {
		t.Fatalf("创建 failed 任务失败: %v", err)
	}
	finalizing := &StrmGenerationTask{
		Source:     StrmGenerationSourceWebhook,
		TaskType:   StrmGenerationTaskTypeFile,
		SyncPathId: 10,
		AccountId:  2,
		FileId:     "file-finalizing",
		Status:     StrmGenerationStatusFinalizing,
	}
	if err := db.Db.Create(finalizing).Error; err != nil {
		t.Fatalf("创建 finalizing 任务失败: %v", err)
	}
	second, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:     StrmGenerationSourceWebhook,
		TaskType:   StrmGenerationTaskTypeFile,
		SyncPathId: 10,
		AccountId:  2,
		FileId:     "file-pending-2",
	})
	if err != nil {
		t.Fatalf("创建第二个 pending 任务失败: %v", err)
	}

	tasks, err := GetPendingStrmGenerationTasks(1)
	if err != nil {
		t.Fatalf("查询 pending 任务失败: %v", err)
	}
	if len(tasks) != 1 || tasks[0].ID != first.ID {
		t.Fatalf("limit=1 返回 = %+v，期望只返回第一个 pending", tasks)
	}

	tasks, err = GetPendingStrmGenerationTasks(10)
	if err != nil {
		t.Fatalf("查询 pending 任务失败: %v", err)
	}
	if len(tasks) != 3 || tasks[0].ID != first.ID || tasks[1].ID != finalizing.ID || tasks[2].ID != second.ID {
		t.Fatalf("待处理任务 = %+v，期望按 ID 返回 pending/finalizing/pending", tasks)
	}
}

func TestStrmGenerationDirectoryParentChildStats(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	parent, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:        StrmGenerationSourceWebhook,
		TaskType:      StrmGenerationTaskTypeDirectoryScan,
		SyncPathId:    10,
		AccountId:     2,
		DirectoryId:   "dir-1",
		DirectoryPath: "/remote/show",
		RequestHash:   "sync:10:dir:dir-1",
	})
	if err != nil {
		t.Fatalf("目录扫描父任务入队失败: %v", err)
	}

	child, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:       StrmGenerationSourceWebhook,
		TaskType:     StrmGenerationTaskTypeFile,
		ParentTaskId: parent.ID,
		SyncPathId:   10,
		AccountId:    2,
		FileId:       "file-child",
		RequestHash:  "sync:10:file:file-child",
	})
	if err != nil {
		t.Fatalf("目录扫描子任务入队失败: %v", err)
	}
	if child.ParentTaskId != parent.ID {
		t.Fatalf("parent_task_id = %d，期望 %d", child.ParentTaskId, parent.ID)
	}

	if err := IncrementStrmGenerationDirectoryStats(parent.ID, 1, 2); err != nil {
		t.Fatalf("累计目录扫描统计失败: %v", err)
	}
	var got StrmGenerationTask
	if err := db.Db.First(&got, parent.ID).Error; err != nil {
		t.Fatalf("读取目录扫描父任务失败: %v", err)
	}
	if got.AcceptedItems != 1 || got.FailedItems != 2 || got.TotalItems != 3 {
		t.Fatalf("目录统计 = accepted:%d failed:%d total:%d，期望 1/2/3", got.AcceptedItems, got.FailedItems, got.TotalItems)
	}
}

func TestStrmGenerationDirectoryStatsKeepsExpandedTotal(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	parent, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:        StrmGenerationSourceWebhook,
		TaskType:      StrmGenerationTaskTypeDirectoryScan,
		SyncPathId:    10,
		AccountId:     2,
		DirectoryId:   "dir-1",
		DirectoryPath: "/remote/show",
		TotalItems:    2,
		RequestHash:   "sync:10:dir:dir-1",
	})
	if err != nil {
		t.Fatalf("目录扫描父任务入队失败: %v", err)
	}

	if err := IncrementStrmGenerationDirectoryStats(parent.ID, 1, 0); err != nil {
		t.Fatalf("累计目录扫描统计失败: %v", err)
	}
	var got StrmGenerationTask
	if err := db.Db.First(&got, parent.ID).Error; err != nil {
		t.Fatalf("读取目录扫描父任务失败: %v", err)
	}
	if got.AcceptedItems != 1 || got.FailedItems != 0 || got.TotalItems != 2 {
		t.Fatalf("目录统计 = accepted:%d failed:%d total:%d，期望 1/0/2", got.AcceptedItems, got.FailedItems, got.TotalItems)
	}
}

func TestUpdateStrmGenerationParentProgressCompletesWaitingParent(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	parent, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  10,
		AccountId:   2,
		TotalItems:  2,
		Status:      StrmGenerationStatusWaitingChildren,
		RequestHash: "webhook:batch:10:false:false:progress",
	})
	if err != nil {
		t.Fatalf("批量父任务入队失败: %v", err)
	}

	updated, err := UpdateStrmGenerationParentProgress(parent.ID, StrmGenerationParentProgress{Accepted: 1})
	if err != nil {
		t.Fatalf("首次累计父任务进度失败: %v", err)
	}
	if updated.Status != StrmGenerationStatusWaitingChildren {
		t.Fatalf("部分子任务完成后 status = %s，期望 waiting_children", updated.Status)
	}

	updated, err = UpdateStrmGenerationParentProgress(parent.ID, StrmGenerationParentProgress{Accepted: 1})
	if err != nil {
		t.Fatalf("第二次累计父任务进度失败: %v", err)
	}
	if updated.Status != StrmGenerationStatusCompleted {
		t.Fatalf("全部子任务完成后 status = %s，期望 completed", updated.Status)
	}
}

func TestUpdateStrmGenerationParentProgressUsesAtomicIncrements(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	parent, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  10,
		AccountId:   2,
		TotalItems:  3,
		Status:      StrmGenerationStatusWaitingChildren,
		RequestHash: "webhook:batch:10:false:false:atomic",
	})
	if err != nil {
		t.Fatalf("批量父任务入队失败: %v", err)
	}

	var injected atomic.Int32
	callbackName := "test:inject_strm_parent_progress_increment"
	if err := db.Db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if injected.CompareAndSwap(0, 1) {
			if err := tx.Exec("UPDATE strm_generation_tasks SET accepted_items = accepted_items + 1 WHERE id = ?", parent.ID).Error; err != nil {
				t.Fatalf("注入并发父任务进度失败: %v", err)
			}
		}
	}); err != nil {
		t.Fatalf("注册更新回调失败: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Db.Callback().Update().Remove(callbackName)
	})

	updated, err := UpdateStrmGenerationParentProgress(parent.ID, StrmGenerationParentProgress{Accepted: 1})
	if err != nil {
		t.Fatalf("累计父任务进度失败: %v", err)
	}
	if updated.AcceptedItems != 2 {
		t.Fatalf("父任务 accepted_items = %d，期望保留外部增量后为 2", updated.AcceptedItems)
	}
}

func TestUpdateStrmGenerationParentProgressKeepsZeroTotalWaiting(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	parent, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  10,
		AccountId:   2,
		Status:      StrmGenerationStatusWaitingChildren,
		RequestHash: "webhook:batch:10:false:false:zero-total",
	})
	if err != nil {
		t.Fatalf("批量父任务入队失败: %v", err)
	}

	updated, err := UpdateStrmGenerationParentProgress(parent.ID, StrmGenerationParentProgress{Accepted: 1})
	if err != nil {
		t.Fatalf("累计零总数父任务进度失败: %v", err)
	}
	if updated.Status != StrmGenerationStatusWaitingChildren {
		t.Fatalf("total_items=0 时 status = %s，期望保持 waiting_children", updated.Status)
	}
}

func TestUpdateStrmGenerationParentProgressFailsWaitingParent(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	parent, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  10,
		AccountId:   2,
		TotalItems:  2,
		Status:      StrmGenerationStatusWaitingChildren,
		RequestHash: "webhook:batch:10:false:false:failed-child",
	})
	if err != nil {
		t.Fatalf("批量父任务入队失败: %v", err)
	}

	if _, err := UpdateStrmGenerationParentProgress(parent.ID, StrmGenerationParentProgress{Accepted: 1}); err != nil {
		t.Fatalf("累计成功子任务进度失败: %v", err)
	}
	updated, err := UpdateStrmGenerationParentProgress(parent.ID, StrmGenerationParentProgress{Failed: 1})
	if err != nil {
		t.Fatalf("累计失败子任务进度失败: %v", err)
	}
	if updated.Status != StrmGenerationStatusFailed {
		t.Fatalf("存在失败子任务时 status = %s，期望 failed", updated.Status)
	}
}

func TestMarkStrmGenerationChildFailedUpdatesChildAndParent(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)
	parent, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  10,
		AccountId:   2,
		TotalItems:  1,
		Status:      StrmGenerationStatusWaitingChildren,
		RequestHash: "webhook:batch:atomic-failure",
	})
	if err != nil {
		t.Fatalf("创建父任务失败: %v", err)
	}
	child, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:       StrmGenerationSourceWebhook,
		TaskType:     StrmGenerationTaskTypeFile,
		ParentTaskId: parent.ID,
		SyncPathId:   10,
		AccountId:    2,
		Status:       StrmGenerationStatusRunning,
		RequestHash:  "webhook:file:atomic-failure",
	})
	if err != nil {
		t.Fatalf("创建子任务失败: %v", err)
	}

	updated, err := MarkStrmGenerationChildFailed(child.ID, parent.ID, "生成失败")
	if err != nil {
		t.Fatalf("原子标记子任务失败: %v", err)
	}
	if updated.Status != StrmGenerationStatusFailed || updated.FailedItems != 1 {
		t.Fatalf("父任务 = %+v，期望 failed 且 failed_items=1", updated)
	}
	var gotChild StrmGenerationTask
	if err := db.Db.First(&gotChild, child.ID).Error; err != nil {
		t.Fatalf("读取子任务失败: %v", err)
	}
	if gotChild.Status != StrmGenerationStatusFailed || gotChild.RetryCount != 1 || gotChild.LastError != "生成失败" {
		t.Fatalf("子任务 = %+v，期望 failed、retry_count=1 且保存错误", gotChild)
	}
}

func TestStrmGenerationRetryLegacyNulls(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)
	task := &StrmGenerationTask{Status: StrmGenerationStatusFinalizing}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(task).Updates(map[string]any{"retry_count": nil, "last_retried_at": nil}).Error; err != nil {
		t.Fatal(err)
	}
	tasks, err := GetPendingStrmGenerationTasks(1)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks=%v err=%v", tasks, err)
	}
	if err := tasks[0].MarkFinalizingRetry("retry"); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if task.RetryCount != 1 || task.LastRetryTime <= 0 {
		t.Fatalf("task=%+v", task)
	}
	tasks, err = GetPendingStrmGenerationTasks(1)
	if err != nil || len(tasks) != 0 {
		t.Fatalf("backoff tasks=%v err=%v", tasks, err)
	}
}

func TestCancelStrmGenerationTaskPendingRunningParentCascadeAndTerminal(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)
	ctx := context.Background()

	// 1. 缺失或 0 ID 返回 ErrRecordNotFound
	if _, _, _, err := CancelStrmGenerationTask(ctx, 0); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("taskID=0 err=%v，期望 ErrRecordNotFound", err)
	}
	if _, _, _, err := CancelStrmGenerationTask(ctx, 999999); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing task err=%v，期望 ErrRecordNotFound", err)
	}

	// 2. pending 任务取消及幂等重入
	pending, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeFile,
		SyncPathId:  10,
		FileId:      "cancel-pending",
		RequestHash: "cancel:pending",
	})
	if err != nil {
		t.Fatalf("创建 pending 任务失败: %v", err)
	}
	got, cancelledIDs, already, err := CancelStrmGenerationTask(ctx, pending.ID)
	if err != nil {
		t.Fatalf("取消 pending 任务失败: %v", err)
	}
	if already || got.Status != StrmGenerationStatusCancelled || len(cancelledIDs) != 1 || cancelledIDs[0] != pending.ID {
		t.Fatalf("取消 pending 返回 got=%+v ids=%v already=%v", got, cancelledIDs, already)
	}
	gotAgain, idsAgain, alreadyAgain, err := CancelStrmGenerationTask(ctx, pending.ID)
	if err != nil || !alreadyAgain || len(idsAgain) != 0 || gotAgain.Status != StrmGenerationStatusCancelled {
		t.Fatalf("重复取消应幂等: got=%+v ids=%v already=%v err=%v", gotAgain, idsAgain, alreadyAgain, err)
	}

	// 3. running 任务取消
	running, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeFile,
		SyncPathId:  10,
		FileId:      "cancel-running",
		Status:      StrmGenerationStatusRunning,
		RequestHash: "cancel:running",
	})
	if err != nil {
		t.Fatalf("创建 running 任务失败: %v", err)
	}
	gotRun, idsRun, alreadyRun, err := CancelStrmGenerationTask(ctx, running.ID)
	if err != nil || alreadyRun || gotRun.Status != StrmGenerationStatusCancelled || len(idsRun) != 1 || idsRun[0] != running.ID {
		t.Fatalf("取消 running 返回 got=%+v ids=%v already=%v err=%v", gotRun, idsRun, alreadyRun, err)
	}

	// 4. 批量父任务级联取消活跃子任务，不覆盖已完成子任务
	parent, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  10,
		TotalItems:  3,
		Status:      StrmGenerationStatusWaitingChildren,
		RequestHash: "cancel:parent",
	})
	if err != nil {
		t.Fatalf("创建父任务失败: %v", err)
	}
	childPending, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:       StrmGenerationSourceWebhook,
		TaskType:     StrmGenerationTaskTypeFile,
		ParentTaskId: parent.ID,
		SyncPathId:   10,
		FileId:       "c-pending",
		Status:       StrmGenerationStatusPending,
		RequestHash:  "cancel:c-pending",
	})
	if err != nil {
		t.Fatalf("创建子任务1失败: %v", err)
	}
	childRunning, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:       StrmGenerationSourceWebhook,
		TaskType:     StrmGenerationTaskTypeFile,
		ParentTaskId: parent.ID,
		SyncPathId:   10,
		FileId:       "c-running",
		Status:       StrmGenerationStatusRunning,
		RequestHash:  "cancel:c-running",
	})
	if err != nil {
		t.Fatalf("创建子任务2失败: %v", err)
	}
	childCompleted, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:       StrmGenerationSourceWebhook,
		TaskType:     StrmGenerationTaskTypeFile,
		ParentTaskId: parent.ID,
		SyncPathId:   10,
		FileId:       "c-done",
		Status:       StrmGenerationStatusCompleted,
		RequestHash:  "cancel:c-done",
	})
	if err != nil {
		t.Fatalf("创建子任务3失败: %v", err)
	}

	gotParent, parentIDs, alreadyParent, err := CancelStrmGenerationTask(ctx, parent.ID)
	if err != nil || alreadyParent || gotParent.Status != StrmGenerationStatusCancelled {
		t.Fatalf("取消父任务失败: got=%+v already=%v err=%v", gotParent, alreadyParent, err)
	}
	if len(parentIDs) != 3 || parentIDs[0] != parent.ID || parentIDs[1] != childPending.ID || parentIDs[2] != childRunning.ID {
		t.Fatalf("级联取消 ID 列表 = %v，期望 [%d %d %d]", parentIDs, parent.ID, childPending.ID, childRunning.ID)
	}
	children, err := GetStrmGenerationTasksByParentID(ctx, parent.ID)
	if err != nil || len(children) != 3 {
		t.Fatalf("查询子任务失败: len=%d err=%v", len(children), err)
	}
	if children[0].Status != StrmGenerationStatusCancelled ||
		children[1].Status != StrmGenerationStatusCancelled ||
		children[2].Status != StrmGenerationStatusCompleted {
		t.Fatalf("子任务状态 = [%s %s %s]，期望 [cancelled cancelled completed]",
			children[0].Status, children[1].Status, children[2].Status)
	}

	// 5. 已结束非取消任务返回 ErrStrmGenerationTaskNotCancellable
	for _, st := range []StrmGenerationStatus{
		StrmGenerationStatusCompleted,
		StrmGenerationStatusFailed,
		StrmGenerationStatusSkipped,
	} {
		done := &StrmGenerationTask{
			Source:   StrmGenerationSourceWebhook,
			TaskType: StrmGenerationTaskTypeFile,
			Status:   st,
		}
		if err := db.Db.Create(done).Error; err != nil {
			t.Fatalf("创建终态任务(%s)失败: %v", st, err)
		}
		if _, _, _, err := CancelStrmGenerationTask(ctx, done.ID); !errors.Is(err, ErrStrmGenerationTaskNotCancellable) {
			t.Fatalf("终态任务(%s)取消 err=%v，期望 ErrStrmGenerationTaskNotCancellable", st, err)
		}
	}
	_ = childCompleted
}

func TestCancelledStrmGenerationTaskCannotBeOverwrittenByCompletionOrFailure(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)
	ctx := context.Background()

	task, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeDirectoryScan,
		SyncPathId:  10,
		Status:      StrmGenerationStatusRunning,
		RequestHash: "cancel:guard",
	})
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	if _, _, _, err := CancelStrmGenerationTask(ctx, task.ID); err != nil {
		t.Fatalf("取消任务失败: %v", err)
	}

	if err := task.MarkCompleted(); !errors.Is(err, ErrStrmGenerationTaskCancelled) {
		t.Fatalf("已取消任务 MarkCompleted err=%v，期望 ErrStrmGenerationTaskCancelled", err)
	}
	if err := task.MarkFailed("boom"); !errors.Is(err, ErrStrmGenerationTaskCancelled) {
		t.Fatalf("已取消任务 MarkFailed err=%v，期望 ErrStrmGenerationTaskCancelled", err)
	}
	if err := task.MarkDirectoryScanExpanded(3); !errors.Is(err, ErrStrmGenerationTaskCancelled) {
		t.Fatalf("已取消任务 MarkDirectoryScanExpanded err=%v，期望 ErrStrmGenerationTaskCancelled", err)
	}

	got, err := GetStrmGenerationTaskByID(task.ID)
	if err != nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	if got.Status != StrmGenerationStatusCancelled {
		t.Fatalf("任务最终状态 = %s，期望保持 cancelled", got.Status)
	}
}

func TestFindActiveStrmGenerationTasksByHashesAndRequestIDQuery(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)
	ctx := context.Background()

	activePending, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		RequestId:   "req-shared-1",
		Status:      StrmGenerationStatusWaitingChildren,
		RequestHash: "hash:active:1",
	})
	if err != nil {
		t.Fatalf("创建活跃父任务失败: %v", err)
	}
	child, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:       StrmGenerationSourceWebhook,
		TaskType:     StrmGenerationTaskTypeFile,
		ParentTaskId: activePending.ID,
		RequestId:    "req-shared-1",
		Status:       StrmGenerationStatusPending,
		RequestHash:  "hash:active:2",
	})
	if err != nil {
		t.Fatalf("创建活跃子任务失败: %v", err)
	}
	if err := db.Db.Create(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeFile,
		Status:      StrmGenerationStatusCompleted,
		RequestHash: "hash:done:1",
	}).Error; err != nil {
		t.Fatalf("创建已完成任务失败: %v", err)
	}
	if err := db.Db.Create(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeFile,
		Status:      StrmGenerationStatusCancelled,
		RequestHash: "hash:cancelled:1",
	}).Error; err != nil {
		t.Fatalf("创建已取消任务失败: %v", err)
	}

	found, err := FindActiveStrmGenerationTasksByHashes(db.Db, []string{
		"",
		"hash:active:1",
		"hash:active:1",
		"hash:active:2",
		"hash:done:1",
		"hash:cancelled:1",
		"hash:missing",
	})
	if err != nil {
		t.Fatalf("批量查询活跃哈希失败: %v", err)
	}
	if len(found) != 2 || found["hash:active:1"].ID != activePending.ID || found["hash:active:2"].ID != child.ID {
		t.Fatalf("批量查询结果 = %+v，期望仅包含两个活跃任务", found)
	}

	byReq, err := GetStrmGenerationTaskByRequestID(ctx, "req-shared-1")
	if err != nil {
		t.Fatalf("按 request_id 查询失败: %v", err)
	}
	if byReq.ID != activePending.ID {
		t.Fatalf("GetStrmGenerationTaskByRequestID = %d，期望优先返回顶层父任务 %d", byReq.ID, activePending.ID)
	}
}

func TestSetStrmGenerationEnqueueHookFiresOnlyOnNewTask(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)
	var hits atomic.Int32
	SetStrmGenerationEnqueueHook(func() {
		hits.Add(1)
	})
	t.Cleanup(func() {
		SetStrmGenerationEnqueueHook(nil)
	})

	if _, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeFile,
		RequestHash: "hook:dedup:1",
	}); err != nil {
		t.Fatalf("首次入队失败: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("首次入队后 hook 触发次数 = %d，期望 1", hits.Load())
	}

	if _, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeFile,
		RequestHash: "hook:dedup:1",
	}); err != nil {
		t.Fatalf("重复入队失败: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("复用活跃任务不应重复触发 hook，当前次数 = %d", hits.Load())
	}
}

func TestCancelIndividualChildTaskAdvancesParentOutOfWaitingChildren(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)
	ctx := context.Background()

	// 场景 1：3 子项批量任务 -> 取消子项 #1 -> 完成子项 #2/#3 -> 父任务收敛为 completed 并满足 IsReadyToSubmitRefresh。
	parent, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  10,
		AccountId:   2,
		RefreshEmby: true,
		TotalItems:  3,
		Status:      StrmGenerationStatusWaitingChildren,
		RequestHash: "cancel-child:batch:1",
	})
	if err != nil {
		t.Fatalf("创建父任务失败: %v", err)
	}
	var children []*StrmGenerationTask
	for i := range 3 {
		child, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
			Source:       StrmGenerationSourceWebhook,
			TaskType:     StrmGenerationTaskTypeFile,
			ParentTaskId: parent.ID,
			SyncPathId:   10,
			AccountId:    2,
			RefreshEmby:  true,
			FileId:       fmt.Sprintf("f-%d", i),
			Status:       StrmGenerationStatusPending,
			RequestHash:  fmt.Sprintf("cancel-child:c-%d", i),
		})
		if err != nil {
			t.Fatalf("创建子任务 %d 失败: %v", i, err)
		}
		children = append(children, child)
	}

	if _, _, _, err := CancelStrmGenerationTask(ctx, children[0].ID); err != nil {
		t.Fatalf("取消子任务 #1 失败: %v", err)
	}
	midParent, err := GetStrmGenerationTaskByID(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if midParent.Status != StrmGenerationStatusWaitingChildren || midParent.SkippedItems != 1 {
		t.Fatalf("取消子项 #1 后父状态异常: %+v", midParent)
	}

	for _, idx := range []int{1, 2} {
		if err := children[idx].MarkRunning(); err != nil {
			t.Fatal(err)
		}
		if _, err := MarkStrmGenerationChildFinalizing(children[idx].ID, parent.ID, StrmGenerationParentProgress{
			Accepted: 1,
			Changed:  1,
			RefreshTargets: []EmbyRefreshTarget{
				{MediaServerType: MediaServerEmby, ServerID: "srv-1", TargetType: EmbyRefreshTargetTypeItem, ItemID: fmt.Sprintf("item-%d", idx)},
			},
		}); err != nil {
			t.Fatalf("子任务 #%d 进入收尾失败: %v", idx+1, err)
		}
	}
	// 验证子任务 #2 在 finalizing 时被取消不会重复累加父进度。
	if _, _, _, err := CancelStrmGenerationTask(ctx, children[1].ID); err != nil {
		t.Fatalf("取消 finalizing 子任务失败: %v", err)
	}

	finalParent, err := GetStrmGenerationTaskByID(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if finalParent.Status != StrmGenerationStatusCompleted || finalParent.AcceptedItems != 2 || finalParent.SkippedItems != 1 || finalParent.ChangedItems != 2 {
		t.Fatalf("父任务未正确收敛: %+v", finalParent)
	}
	if !finalParent.IsReadyToSubmitRefresh() || len(finalParent.GetRefreshTargets()) != 2 {
		t.Fatalf("父任务应就绪提交 2 个刷新目标: ready=%v targets=%+v", finalParent.IsReadyToSubmitRefresh(), finalParent.GetRefreshTargets())
	}

	// 场景 2：全部子项逐个取消 -> 父任务收敛为 cancelled。
	allCancelParent, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  10,
		TotalItems:  2,
		Status:      StrmGenerationStatusWaitingChildren,
		RequestHash: "cancel-child:batch:all-cancel",
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		c, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
			Source:       StrmGenerationSourceWebhook,
			TaskType:     StrmGenerationTaskTypeFile,
			ParentTaskId: allCancelParent.ID,
			SyncPathId:   10,
			FileId:       fmt.Sprintf("ac-%d", i),
			Status:       StrmGenerationStatusPending,
			RequestHash:  fmt.Sprintf("cancel-child:ac-%d", i),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := CancelStrmGenerationTask(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
	}
	gotAllCancel, err := GetStrmGenerationTaskByID(allCancelParent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotAllCancel.Status != StrmGenerationStatusCancelled {
		t.Fatalf("全部子项逐一取消后父状态 = %s，期望 cancelled", gotAllCancel.Status)
	}
}

func TestMarkDirectoryScanExpandedPreservesConcurrentChildProgressAndConverges(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)
	ctx := context.Background()

	// 场景 A：子项 #1 在 MarkDirectoryScanExpanded(2) 之前已完成 -> 保留计数，等待 #2，完成后收敛。
	parentA, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeDirectoryScan,
		SyncPathId:  10,
		AccountId:   2,
		RefreshEmby: true,
		Status:      StrmGenerationStatusRunning,
		RequestHash: "dir-expand-concurrent:A",
	})
	if err != nil {
		t.Fatal(err)
	}
	cA1, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:       StrmGenerationSourceWebhook,
		TaskType:     StrmGenerationTaskTypeFile,
		ParentTaskId: parentA.ID,
		SyncPathId:   10,
		FileId:       "a1",
		Status:       StrmGenerationStatusRunning,
		RequestHash:  "dir-expand-concurrent:A:1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := MarkStrmGenerationChildFinalizing(cA1.ID, parentA.ID, StrmGenerationParentProgress{
		Accepted: 1,
		Changed:  1,
		RefreshTargets: []EmbyRefreshTarget{
			{MediaServerType: MediaServerEmby, ServerID: "srv-1", TargetType: EmbyRefreshTargetTypeItem, ItemID: "item-a1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := parentA.MarkDirectoryScanExpanded(2); err != nil {
		t.Fatalf("MarkDirectoryScanExpanded(2) failed: %v", err)
	}
	if parentA.Status != StrmGenerationStatusWaitingChildren || parentA.TotalItems != 2 || parentA.AcceptedItems != 1 || parentA.ChangedItems != 1 {
		t.Fatalf("展开后应保留并发子项进度: %+v", parentA)
	}
	cA2, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:       StrmGenerationSourceWebhook,
		TaskType:     StrmGenerationTaskTypeFile,
		ParentTaskId: parentA.ID,
		SyncPathId:   10,
		FileId:       "a2",
		Status:       StrmGenerationStatusRunning,
		RequestHash:  "dir-expand-concurrent:A:2",
	})
	if err != nil {
		t.Fatal(err)
	}
	updatedA, err := MarkStrmGenerationChildFinalizing(cA2.ID, parentA.ID, StrmGenerationParentProgress{
		Accepted: 1,
		Changed:  1,
		RefreshTargets: []EmbyRefreshTarget{
			{MediaServerType: MediaServerEmby, ServerID: "srv-1", TargetType: EmbyRefreshTargetTypeItem, ItemID: "item-a2"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if updatedA.Status != StrmGenerationStatusCompleted || !updatedA.IsReadyToSubmitRefresh() || len(updatedA.GetRefreshTargets()) != 2 {
		t.Fatalf("第二子项完成后父任务未收敛就绪: %+v targets=%+v", updatedA, updatedA.GetRefreshTargets())
	}

	// 场景 B：子项 #1 取消、子项 #2 完成均发生在 MarkDirectoryScanExpanded(2) 之前 -> 展开立即收敛为 completed 且刷新就绪。
	parentB, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeDirectoryScan,
		SyncPathId:  10,
		AccountId:   2,
		RefreshEmby: true,
		Status:      StrmGenerationStatusRunning,
		RequestHash: "dir-expand-concurrent:B",
	})
	if err != nil {
		t.Fatal(err)
	}
	cB1, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:       StrmGenerationSourceWebhook,
		TaskType:     StrmGenerationTaskTypeFile,
		ParentTaskId: parentB.ID,
		SyncPathId:   10,
		FileId:       "b1",
		Status:       StrmGenerationStatusPending,
		RequestHash:  "dir-expand-concurrent:B:1",
	})
	if err != nil {
		t.Fatal(err)
	}
	cB2, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:       StrmGenerationSourceWebhook,
		TaskType:     StrmGenerationTaskTypeFile,
		ParentTaskId: parentB.ID,
		SyncPathId:   10,
		FileId:       "b2",
		Status:       StrmGenerationStatusRunning,
		RequestHash:  "dir-expand-concurrent:B:2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := CancelStrmGenerationTask(ctx, cB1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := MarkStrmGenerationChildFinalizing(cB2.ID, parentB.ID, StrmGenerationParentProgress{
		Accepted: 1,
		Changed:  1,
		RefreshTargets: []EmbyRefreshTarget{
			{MediaServerType: MediaServerEmby, ServerID: "srv-1", TargetType: EmbyRefreshTargetTypeItem, ItemID: "item-b2"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := parentB.MarkDirectoryScanExpanded(2); err != nil {
		t.Fatalf("MarkDirectoryScanExpanded(2) for B failed: %v", err)
	}
	if parentB.Status != StrmGenerationStatusCompleted || parentB.TotalItems != 2 || parentB.AcceptedItems != 1 || parentB.SkippedItems != 1 || !parentB.IsReadyToSubmitRefresh() {
		t.Fatalf("场景 B 展开后应直接收敛为 completed 且刷新就绪: %+v", parentB)
	}

	// 场景 C：所有子项在展开完成前均被取消 -> 展开直接收敛为 cancelled。
	parentC, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeDirectoryScan,
		SyncPathId:  10,
		Status:      StrmGenerationStatusRunning,
		RequestHash: "dir-expand-concurrent:C",
	})
	if err != nil {
		t.Fatal(err)
	}
	cC1, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:       StrmGenerationSourceWebhook,
		TaskType:     StrmGenerationTaskTypeFile,
		ParentTaskId: parentC.ID,
		SyncPathId:   10,
		FileId:       "c1",
		Status:       StrmGenerationStatusPending,
		RequestHash:  "dir-expand-concurrent:C:1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := CancelStrmGenerationTask(ctx, cC1.ID); err != nil {
		t.Fatal(err)
	}
	if err := parentC.MarkDirectoryScanExpanded(1); err != nil {
		t.Fatalf("MarkDirectoryScanExpanded(1) for C failed: %v", err)
	}
	if parentC.Status != StrmGenerationStatusCancelled {
		t.Fatalf("场景 C 展开后应收敛为 cancelled，got=%+v", parentC)
	}
}

func TestStrmGenerationTaskManualSourceAndLocalTargetDir(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)

	created, err := EnqueueStrmGenerationTask(&StrmGenerationTask{
		Source:         StrmGenerationSourceManual,
		TaskType:       StrmGenerationTaskTypeFile,
		SyncPathId:     0,
		AccountId:      9,
		LocalTargetDir: "/data/manual-strm",
		FileId:         "manual-file-1",
		Path:           "/Movies",
		FileName:       "clip.mkv",
		Status:         StrmGenerationStatusPending,
		RequestHash:    BuildStrmRequestHash("manual:file", "9", "manual-file-1", "/Movies", "clip.mkv", "/data/manual-strm"),
	})
	if err != nil {
		t.Fatalf("EnqueueStrmGenerationTask(manual) failed: %v", err)
	}

	reloaded, err := GetStrmGenerationTaskByID(created.ID)
	if err != nil {
		t.Fatalf("GetStrmGenerationTaskByID failed: %v", err)
	}
	if reloaded.Source != StrmGenerationSourceManual || reloaded.LocalTargetDir != "/data/manual-strm" || reloaded.SyncPathId != 0 {
		t.Fatalf("manual 任务持久化异常：%+v", reloaded)
	}

	pending, err := GetPendingStrmGenerationTasks(10)
	if err != nil {
		t.Fatalf("GetPendingStrmGenerationTasks failed: %v", err)
	}
	if len(pending) != 1 || pending[0].ID != created.ID || pending[0].Source != StrmGenerationSourceManual || pending[0].LocalTargetDir != "/data/manual-strm" {
		t.Fatalf("待处理列表中的 manual 任务异常：%+v", pending)
	}
}

func TestCancelStrmGenerationTaskLargeDirectoryExceedsSQLiteBindLimit(t *testing.T) {
	prevDB := db.Db
	t.Cleanup(func() { db.Db = prevDB })
	setupStrmGenerationTaskTestDB(t)

	const childCount = 33000
	ctx := context.Background()

	parent := &StrmGenerationTask{
		Source:        StrmGenerationSourceWebhook,
		TaskType:      StrmGenerationTaskTypeDirectoryScan,
		SyncPathId:    10,
		AccountId:     2,
		DirectoryPath: "/remote/large-dir",
		TotalItems:    childCount,
		Status:        StrmGenerationStatusWaitingChildren,
		RequestHash:   "cancel:large-directory:33000",
	}
	if err := db.Db.Create(parent).Error; err != nil {
		t.Fatalf("创建大目录父任务失败: %v", err)
	}

	children := make([]StrmGenerationTask, childCount)
	activePool := []StrmGenerationStatus{
		StrmGenerationStatusPending,
		StrmGenerationStatusRunning,
		StrmGenerationStatusFinalizing,
	}
	for i := range childCount {
		children[i] = StrmGenerationTask{
			Source:       StrmGenerationSourceWebhook,
			TaskType:     StrmGenerationTaskTypeFile,
			ParentTaskId: parent.ID,
			SyncPathId:   10,
			AccountId:    2,
			FileId:       fmt.Sprintf("large-f-%d", i),
			Status:       activePool[i%len(activePool)],
		}
	}
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		return tx.CreateInBatches(&children, 500).Error
	}); err != nil {
		t.Fatalf("批量创建 %d 个子任务失败: %v", childCount, err)
	}

	gotParent, cancelledIDs, alreadyCancelled, err := CancelStrmGenerationTask(ctx, parent.ID)
	if err != nil {
		t.Fatalf("取消大目录父任务失败（疑似 SQL IN 参数超限）: %v", err)
	}
	if alreadyCancelled {
		t.Fatal("首次取消大目录父任务不应标记 alreadyCancelled")
	}
	if gotParent.Status != StrmGenerationStatusCancelled {
		t.Fatalf("父任务返回状态 = %s，期望 cancelled", gotParent.Status)
	}
	if len(cancelledIDs) != childCount+1 {
		t.Fatalf("返回取消 ID 数量 = %d，期望 %d", len(cancelledIDs), childCount+1)
	}
	if cancelledIDs[0] != parent.ID {
		t.Fatalf("cancelledIDs[0] = %d，期望父任务 ID %d", cancelledIDs[0], parent.ID)
	}
	if !slices.IsSorted(cancelledIDs[1:]) {
		t.Fatal("返回的子任务取消 ID 列表未保持稳定升序")
	}

	reloadedParent, err := GetStrmGenerationTaskByID(parent.ID)
	if err != nil {
		t.Fatalf("重新读取父任务失败: %v", err)
	}
	if reloadedParent.Status != StrmGenerationStatusCancelled {
		t.Fatalf("落库父任务状态 = %s，期望 cancelled", reloadedParent.Status)
	}

	var cancelledChildren int64
	if err := db.Db.Model(&StrmGenerationTask{}).
		Where("parent_task_id = ? AND status = ?", parent.ID, StrmGenerationStatusCancelled).
		Count(&cancelledChildren).Error; err != nil {
		t.Fatalf("统计已取消子任务失败: %v", err)
	}
	if cancelledChildren != childCount {
		t.Fatalf("已取消子任务数量 = %d，期望 %d", cancelledChildren, childCount)
	}
}

func TestCancelledParentOrChildRejectsChildTransitionsWithoutCorruptingParent(t *testing.T) {
	prevDB := db.Db
	t.Cleanup(func() { db.Db = prevDB })
	setupStrmGenerationTaskTestDB(t)
	ctx := context.Background()

	// 场景 1：父任务已取消时，并发滞后到达的子任务 Finalizing/Failed/MarkSkipping 均返回 ErrStrmGenerationTaskCancelled，且绝不改写父终态与计数。
	cancelledParent := &StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  10,
		AccountId:   2,
		TotalItems:  3,
		Status:      StrmGenerationStatusCancelled,
		LastError:   "任务已取消",
		RequestHash: "cancel-guard:parent-already-cancelled",
	}
	if err := db.Db.Create(cancelledParent).Error; err != nil {
		t.Fatalf("创建已取消父任务失败: %v", err)
	}
	makeChild := func(parentID uint, status StrmGenerationStatus, name string) *StrmGenerationTask {
		child := &StrmGenerationTask{
			Source:       StrmGenerationSourceWebhook,
			TaskType:     StrmGenerationTaskTypeFile,
			ParentTaskId: parentID,
			SyncPathId:   10,
			AccountId:    2,
			FileId:       name,
			Status:       status,
		}
		if err := db.Db.Create(child).Error; err != nil {
			t.Fatalf("创建子任务 %s 失败: %v", name, err)
		}
		return child
	}
	cFin := makeChild(cancelledParent.ID, StrmGenerationStatusRunning, "c-fin")
	cFail := makeChild(cancelledParent.ID, StrmGenerationStatusRunning, "c-fail")
	cSkip := makeChild(cancelledParent.ID, StrmGenerationStatusRunning, "c-skip")

	if p, err := MarkStrmGenerationChildFinalizing(cFin.ID, cancelledParent.ID, StrmGenerationParentProgress{Accepted: 1, Changed: 1}); !errors.Is(err, ErrStrmGenerationTaskCancelled) || p != nil {
		t.Fatalf("父已取消时 MarkStrmGenerationChildFinalizing 返回 parent=%+v err=%v，期望 ErrStrmGenerationTaskCancelled", p, err)
	}
	if p, err := MarkStrmGenerationChildFailed(cFail.ID, cancelledParent.ID, "child-err"); !errors.Is(err, ErrStrmGenerationTaskCancelled) || p != nil {
		t.Fatalf("父已取消时 MarkStrmGenerationChildFailed 返回 parent=%+v err=%v，期望 ErrStrmGenerationTaskCancelled", p, err)
	}
	if p, err := cSkip.MarkSkipping("excluded"); !errors.Is(err, ErrStrmGenerationTaskCancelled) || p != nil || cSkip.Status != StrmGenerationStatusCancelled {
		t.Fatalf("父已取消时 MarkSkipping 返回 parent=%+v status=%s err=%v，期望 ErrStrmGenerationTaskCancelled", p, cSkip.Status, err)
	}

	reloadedParent, err := GetStrmGenerationTaskByID(cancelledParent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloadedParent.Status != StrmGenerationStatusCancelled ||
		reloadedParent.AcceptedItems != 0 ||
		reloadedParent.FailedItems != 0 ||
		reloadedParent.SkippedItems != 0 ||
		reloadedParent.LastError != "任务已取消" {
		t.Fatalf("已取消父任务终态或计数被篡改: %+v", reloadedParent)
	}

	// 场景 2：父任务仍活跃，但单个子任务被提前取消后，该子任务的 Finalizing/Failed/MarkSkipping 返回 ErrStrmGenerationTaskCancelled 且不重复累计。
	activeParent := &StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  10,
		AccountId:   2,
		TotalItems:  4,
		Status:      StrmGenerationStatusWaitingChildren,
		RequestHash: "cancel-guard:single-child-cancelled",
	}
	if err := db.Db.Create(activeParent).Error; err != nil {
		t.Fatalf("创建活跃父任务失败: %v", err)
	}
	scFin := makeChild(activeParent.ID, StrmGenerationStatusRunning, "sc-fin")
	scFail := makeChild(activeParent.ID, StrmGenerationStatusRunning, "sc-fail")
	scSkip := makeChild(activeParent.ID, StrmGenerationStatusRunning, "sc-skip")
	_ = makeChild(activeParent.ID, StrmGenerationStatusPending, "sc-pending")

	for _, c := range []*StrmGenerationTask{scFin, scFail, scSkip} {
		if _, _, _, err := CancelStrmGenerationTask(ctx, c.ID); err != nil {
			t.Fatalf("取消单子任务 %d 失败: %v", c.ID, err)
		}
	}
	if _, err := MarkStrmGenerationChildFinalizing(scFin.ID, activeParent.ID, StrmGenerationParentProgress{Accepted: 1}); !errors.Is(err, ErrStrmGenerationTaskCancelled) {
		t.Fatalf("已取消子任务 Finalizing err=%v，期望 ErrStrmGenerationTaskCancelled", err)
	}
	if _, err := MarkStrmGenerationChildFailed(scFail.ID, activeParent.ID, "boom"); !errors.Is(err, ErrStrmGenerationTaskCancelled) {
		t.Fatalf("已取消子任务 Failed err=%v，期望 ErrStrmGenerationTaskCancelled", err)
	}
	if _, err := scSkip.MarkSkipping("excluded"); !errors.Is(err, ErrStrmGenerationTaskCancelled) || scSkip.Status != StrmGenerationStatusCancelled {
		t.Fatalf("已取消子任务 MarkSkipping status=%s err=%v，期望 ErrStrmGenerationTaskCancelled", scSkip.Status, err)
	}

	reloadedActive, err := GetStrmGenerationTaskByID(activeParent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloadedActive.Status != StrmGenerationStatusWaitingChildren ||
		reloadedActive.AcceptedItems != 0 ||
		reloadedActive.FailedItems != 0 ||
		reloadedActive.SkippedItems != 3 {
		t.Fatalf("活跃父任务计数异常: %+v", reloadedActive)
	}

	// 场景 3：父任务已处于终态（failed）时取消残留子任务，绝不篡改父计数或状态。
	failedParent := &StrmGenerationTask{
		Source:      StrmGenerationSourceWebhook,
		TaskType:    StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  10,
		TotalItems:  1,
		FailedItems: 1,
		Status:      StrmGenerationStatusFailed,
		LastError:   "已失败",
		RequestHash: "cancel-guard:terminal-parent-child-cancel",
	}
	if err := db.Db.Create(failedParent).Error; err != nil {
		t.Fatal(err)
	}
	strayChild := makeChild(failedParent.ID, StrmGenerationStatusPending, "stray-pending")
	if _, _, _, err := CancelStrmGenerationTask(ctx, strayChild.ID); err != nil {
		t.Fatalf("取消残留子任务失败: %v", err)
	}
	reloadedFailed, err := GetStrmGenerationTaskByID(failedParent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloadedFailed.Status != StrmGenerationStatusFailed || reloadedFailed.FailedItems != 1 || reloadedFailed.SkippedItems != 0 {
		t.Fatalf("终态父任务不应被子任务取消修改: %+v", reloadedFailed)
	}
}

func TestStrmGenerationTaskPersistedLastErrorRedactsCredentials(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)
	ctx := t.Context()

	const (
		secretA = "baidu-super-secret-token-alpha"
		secretB = "baidu-super-secret-token-beta"
	)
	rawErr := "请求百度接口失败 https://pan.baidu.com/rest/2.0/xpan/file?method=list&access_token=" + secretA + " (access_token=" + secretB + ")"

	assertNoSecret := func(t *testing.T, label string, taskID uint, memVal string) {
		t.Helper()
		reloaded, err := GetStrmGenerationTaskByID(taskID)
		if err != nil {
			t.Fatalf("%s 读取任务失败: %v", label, err)
		}
		for name, text := range map[string]string{"memory": memVal, "db": reloaded.LastError} {
			if strings.Contains(text, secretA) || strings.Contains(text, secretB) {
				t.Fatalf("%s (%s) 持久化错误泄露明文 access_token: %q", label, name, text)
			}
			if text == "" {
				t.Fatalf("%s (%s) 错误文本为空", label, name)
			}
		}
	}

	// 1. MarkFailed
	tFailed := &StrmGenerationTask{
		Source: StrmGenerationSourceWebhook, TaskType: StrmGenerationTaskTypeFile,
		SyncPathId: 1, Status: StrmGenerationStatusRunning, RequestHash: "redact:mark-failed",
	}
	if err := db.Db.Create(tFailed).Error; err != nil {
		t.Fatal(err)
	}
	if err := tFailed.MarkFailed(rawErr); err != nil {
		t.Fatal(err)
	}
	assertNoSecret(t, "MarkFailed", tFailed.ID, tFailed.LastError)

	// 2. MarkRunningFinalizationFailed
	tRunningFin := &StrmGenerationTask{
		Source: StrmGenerationSourceWebhook, TaskType: StrmGenerationTaskTypeFile,
		SyncPathId: 1, Status: StrmGenerationStatusRunning, RequestHash: "redact:running-fin",
	}
	if err := db.Db.Create(tRunningFin).Error; err != nil {
		t.Fatal(err)
	}
	if err := tRunningFin.MarkRunningFinalizationFailed(ctx, rawErr); err != nil {
		t.Fatal(err)
	}
	assertNoSecret(t, "MarkRunningFinalizationFailed", tRunningFin.ID, tRunningFin.LastError)

	// 3. MarkStrmGenerationChildFailed
	parent := &StrmGenerationTask{
		Source: StrmGenerationSourceWebhook, TaskType: StrmGenerationTaskTypeBatchFiles,
		SyncPathId: 1, TotalItems: 1, Status: StrmGenerationStatusWaitingChildren, RequestHash: "redact:parent",
	}
	if err := db.Db.Create(parent).Error; err != nil {
		t.Fatal(err)
	}
	child := &StrmGenerationTask{
		Source: StrmGenerationSourceWebhook, TaskType: StrmGenerationTaskTypeFile,
		ParentTaskId: parent.ID, SyncPathId: 1, Status: StrmGenerationStatusRunning, RequestHash: "redact:child",
	}
	if err := db.Db.Create(child).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := MarkStrmGenerationChildFailed(child.ID, parent.ID, rawErr); err != nil {
		t.Fatal(err)
	}
	assertNoSecret(t, "MarkStrmGenerationChildFailed", child.ID, "checked-via-db")

	// 4. MarkRefreshFinalizing
	tRefreshFin := &StrmGenerationTask{
		Source: StrmGenerationSourceWebhook, TaskType: StrmGenerationTaskTypeFile,
		SyncPathId: 1, Status: StrmGenerationStatusRunning, RequestHash: "redact:refresh-fin",
	}
	if err := db.Db.Create(tRefreshFin).Error; err != nil {
		t.Fatal(err)
	}
	if err := tRefreshFin.MarkRefreshFinalizing(ctx, []EmbyRefreshTarget{{LocalPath: "/a/b.strm"}}, rawErr); err != nil {
		t.Fatal(err)
	}
	assertNoSecret(t, "MarkRefreshFinalizing", tRefreshFin.ID, tRefreshFin.LastError)

	// 5. MarkParentRefreshFinalizing
	tParentRefresh := &StrmGenerationTask{
		Source: StrmGenerationSourceWebhook, TaskType: StrmGenerationTaskTypeBatchFiles,
		SyncPathId: 1, Status: StrmGenerationStatusCompleted, RefreshSubmitted: false, RequestHash: "redact:parent-refresh",
	}
	if err := db.Db.Create(tParentRefresh).Error; err != nil {
		t.Fatal(err)
	}
	if err := tParentRefresh.MarkParentRefreshFinalizing(ctx, rawErr); err != nil {
		t.Fatal(err)
	}
	assertNoSecret(t, "MarkParentRefreshFinalizing", tParentRefresh.ID, tParentRefresh.LastError)

	// 6. MarkFinalizingRetry
	tFinRetry := &StrmGenerationTask{
		Source: StrmGenerationSourceWebhook, TaskType: StrmGenerationTaskTypeFile,
		SyncPathId: 1, Status: StrmGenerationStatusFinalizing, RequestHash: "redact:fin-retry",
	}
	if err := db.Db.Create(tFinRetry).Error; err != nil {
		t.Fatal(err)
	}
	if err := tFinRetry.MarkFinalizingRetry(rawErr); err != nil {
		t.Fatal(err)
	}
	assertNoSecret(t, "MarkFinalizingRetry", tFinRetry.ID, tFinRetry.LastError)
}
