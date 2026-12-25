package emby

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
)

func setupEmbyRefreshTestDB(t *testing.T) {
	t.Helper()
	resetEmbyRefreshTimerState()
	drainEmbyRefreshCheckChan()
	t.Cleanup(resetEmbyRefreshTimerState)
	t.Cleanup(drainEmbyRefreshCheckChan)
	previousDB, previousLogger, previousActive := db.Db, helpers.AppLogger, models.IsStrmSyncTaskActiveFunc
	if helpers.AppLogger == nil {
		helpers.AppLogger = &helpers.QLogger{
			Logger: log.New(io.Discard, "", 0),
		}
	}
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDb.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		db.Db, helpers.AppLogger, models.IsStrmSyncTaskActiveFunc = previousDB, previousLogger, previousActive
		_ = sqlDB.Close()
	})
	db.Db = testDb
	if err := db.Db.AutoMigrate(
		&models.MediaServerConfig{},
		&models.EmbyIndexState{},
		&models.EmbyMediaItem{},
		&models.EmbyMediaSyncFile{},
		&models.EmbyLibrarySyncPath{},
		&models.EmbyLibraryRefreshTask{},
		&models.SyncFile{},
		&models.DbDownloadTask{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/System/Info/Public") {
			io.WriteString(w, `{"Id":"refresh-test","ProductName":"Emby Server"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/System/Ping") {
			io.WriteString(w, "Emby Server")
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	if err := db.Db.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, ServerURL: server.URL, APIKey: "test-key", RefreshLibraryEnabled: true}).Error; err != nil {
		t.Fatal(err)
	}

	models.IsStrmSyncTaskActiveFunc = nil
	resetRefreshTestState()
}

func TestRequestEmbyLibraryRefreshBySyncPathIdUsesResolvedItemTargets(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	const syncPathID = 10
	syncFile := &models.SyncFile{SyncPathId: syncPathID, FileId: "remote-file", V115PickCode: "pick-code", IsVideo: true}
	if err := db.Db.Create(syncFile).Error; err != nil {
		t.Fatalf("创建同步文件失败: %v", err)
	}
	item := &models.EmbyMediaItem{ItemId: "emby-movie", ItemIdInt: 1001, Type: "Movie", Name: "电影", LibraryId: "lib-movie"}
	if err := db.Db.Create(item).Error; err != nil {
		t.Fatalf("创建 Emby 条目失败: %v", err)
	}
	if err := db.Db.Create(&models.EmbyMediaSyncFile{SyncPathId: syncPathID, SyncFileId: syncFile.ID, EmbyItemId: item.ItemId, PickCode: syncFile.V115PickCode}).Error; err != nil {
		t.Fatalf("创建 Emby 文件关联失败: %v", err)
	}
	if err := db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影库", SyncPathId: syncPathID}).Error; err != nil {
		t.Fatalf("创建媒体库关联失败: %v", err)
	}

	if err := RequestEmbyLibraryRefreshBySyncPathId(syncPathID); err != nil {
		t.Fatalf("提交 Emby 刷新任务失败: %v", err)
	}

	var itemTask models.EmbyLibraryRefreshTask
	if err := db.Db.Where("task_key = ?", models.EmbyItemRefreshTaskKey("emby-movie")).First(&itemTask).Error; err != nil {
		t.Fatalf("应创建 item 定向刷新任务: %v", err)
	}
	if itemTask.TargetType != models.EmbyLibraryRefreshTargetTypeItem || itemTask.FallbackLibraryId != "lib-movie" {
		t.Fatalf("item 刷新任务 = %+v，期望使用真实媒体库", itemTask)
	}
	var libraryTaskCount int64
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
		Where("library_id = ? AND target_type = ?", "lib-movie", models.EmbyLibraryRefreshTargetTypeLibrary).
		Count(&libraryTaskCount).Error; err != nil {
		t.Fatalf("统计纯媒体库任务失败: %v", err)
	}
	if libraryTaskCount != 0 {
		t.Fatalf("已有 item 目标时不应退化为纯媒体库任务，数量=%d", libraryTaskCount)
	}
}

func drainEmbyRefreshCheckChan() {
	drainRefreshCheckChan()
}

func refreshCheckSignalChanForTest() <-chan struct{} {
	return refreshCheckSignalChan()
}

func assertScheduledEmbyRefreshCheckAt(t *testing.T, want int64) {
	t.Helper()
	hasTimer, nextCheckAt := scheduledRefreshCheckState()
	if !hasTimer {
		t.Fatalf("Emby 刷新调度 timer 未设置，期望 nextCheckAt=%d", want)
	}
	if nextCheckAt != want {
		t.Fatalf("Emby 刷新 nextCheckAt=%d，期望 %d", nextCheckAt, want)
	}
}

func assertNoScheduledEmbyRefreshCheck(t *testing.T) {
	t.Helper()
	hasTimer, nextCheckAt := scheduledRefreshCheckState()
	if hasTimer || nextCheckAt != 0 {
		t.Fatalf("不应设置 Emby 刷新调度 timer，hasTimer=%v nextCheckAt=%d", hasTimer, nextCheckAt)
	}
}

func TestEmbyLibraryRefreshTaskSyncPathIds(t *testing.T) {
	task := &models.EmbyLibraryRefreshTask{}
	task.SetSyncPathIds([]uint{5, 2})
	got := task.GetSyncPathIds()
	want := []uint{2, 5}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("解析 sync_path_ids = %v，期望 %v", got, want)
	}
	if task.SyncPathIdsStr != "[2,5]" {
		t.Fatalf("sync_path_ids 字符串 = %s，期望 [2,5]", task.SyncPathIdsStr)
	}
}

func TestRequestEmbyLibraryRefreshBySyncPathCreatesTask(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})

	if err := RequestEmbyLibraryRefreshBySyncPathId(10); err != nil {
		t.Fatalf("提交刷新任务失败: %v", err)
	}

	var task models.EmbyLibraryRefreshTask
	if err := db.Db.Where("library_id = ?", "lib-movie").First(&task).Error; err != nil {
		t.Fatalf("查询刷新任务失败: %v", err)
	}
	if task.Status != models.EmbyLibraryRefreshStatusPending {
		t.Fatalf("刷新任务状态 = %s，期望 pending", task.Status)
	}
	if !reflect.DeepEqual(task.GetSyncPathIds(), []uint{10}) {
		t.Fatalf("sync_path_ids = %v，期望 [10]", task.GetSyncPathIds())
	}
}

func TestRequestEmbyLibraryRefreshMergesSameLibrary(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 11})

	if err := RequestEmbyLibraryRefreshBySyncPathId(10); err != nil {
		t.Fatalf("第一次提交刷新任务失败: %v", err)
	}
	if err := RequestEmbyLibraryRefreshBySyncPathId(11); err != nil {
		t.Fatalf("第二次提交刷新任务失败: %v", err)
	}

	var tasks []models.EmbyLibraryRefreshTask
	db.Db.Find(&tasks)
	if len(tasks) != 1 {
		t.Fatalf("同一媒体库应合并为 1 条任务，实际 %d", len(tasks))
	}
	if !reflect.DeepEqual(tasks[0].GetSyncPathIds(), []uint{10, 11}) {
		t.Fatalf("sync_path_ids = %v，期望 [10 11]", tasks[0].GetSyncPathIds())
	}
}

func TestRequestEmbyLibraryRefreshSkipsDisabledConfig(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("refresh_library_enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})

	if err := RequestEmbyLibraryRefreshBySyncPathId(10); err != nil {
		t.Fatalf("关闭刷新时应安静跳过，实际错误: %v", err)
	}

	var total int64
	db.Db.Model(&models.EmbyLibraryRefreshTask{}).Count(&total)
	if total != 0 {
		t.Fatalf("关闭刷新时不应创建任务，实际 %d", total)
	}
}

func TestRequestEmbyLibraryRefreshSkipsUnlinkedSyncPath(t *testing.T) {
	setupEmbyRefreshTestDB(t)

	if err := RequestEmbyLibraryRefreshBySyncPathId(99); err != nil {
		t.Fatalf("无媒体库关联时应安静跳过，实际错误: %v", err)
	}

	var total int64
	db.Db.Model(&models.EmbyLibraryRefreshTask{}).Count(&total)
	if total != 0 {
		t.Fatalf("无关联时不应创建任务，实际 %d", total)
	}
}

func TestRefreshTaskWaitsForRelatedDownloadsOnly(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	db.Db.Create(&models.SyncFile{ID: 1, SyncPathId: 10})
	db.Db.Create(&models.SyncFile{ID: 2, SyncPathId: 20})
	db.Db.Create(&models.DbDownloadTask{SyncFileId: 1, Status: models.DownloadStatusPending})
	db.Db.Create(&models.DbDownloadTask{SyncFileId: 2, Status: models.DownloadStatusPending})

	count, err := models.CountActiveDownloadTasksBySyncPathIds([]uint{10})
	if err != nil {
		t.Fatalf("统计下载任务失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("只应统计当前媒体库相关下载任务，实际 %d", count)
	}
}

func TestRefreshTaskWaitsForDownloadTaskWithSyncPathId(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	db.Db.Create(&models.DbDownloadTask{SyncPathId: 10, Status: models.DownloadStatusPending})
	db.Db.Create(&models.DbDownloadTask{SyncPathId: 20, Status: models.DownloadStatusPending})

	count, err := models.CountActiveDownloadTasksBySyncPathIds([]uint{10})
	if err != nil {
		t.Fatalf("统计下载任务失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("应按 sync_path_id 统计当前同步目录下载任务，实际 %d", count)
	}
}

func TestRefreshTaskKeepsSyncFileFallbackForOldDownloadTasks(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	db.Db.Create(&models.SyncFile{ID: 1, SyncPathId: 10})
	db.Db.Create(&models.DbDownloadTask{SyncFileId: 1, Status: models.DownloadStatusPending})

	count, err := models.CountActiveDownloadTasksBySyncPathIds([]uint{10})
	if err != nil {
		t.Fatalf("统计旧下载任务失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("旧下载任务应继续通过 sync_file_id 兼容统计，实际 %d", count)
	}
}

func TestRefreshTaskKeepsSyncFileFallbackForNullSyncPathIDOldDownloadTasks(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	db.Db.Create(&models.SyncFile{ID: 1, SyncPathId: 10})
	if err := db.Db.Exec("INSERT INTO download_tasks (sync_file_id, sync_path_id, status) VALUES (?, NULL, ?)", 1, models.DownloadStatusPending).Error; err != nil {
		t.Fatalf("插入 NULL sync_path_id 旧下载任务失败: %v", err)
	}

	count, err := models.CountActiveDownloadTasksBySyncPathIds([]uint{10})
	if err != nil {
		t.Fatalf("统计 NULL sync_path_id 旧下载任务失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("NULL sync_path_id 旧下载任务应继续通过 sync_file_id 兼容统计，实际 %d", count)
	}
}

func TestRefreshTaskWaitsForActiveSyncTask(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	models.IsStrmSyncTaskActiveFunc = func(syncPathId uint) bool {
		return syncPathId == 10
	}

	if !models.HasActiveStrmSyncTask([]uint{10, 11}) {
		t.Fatal("存在活跃同步任务时应等待")
	}
	if models.HasActiveStrmSyncTask([]uint{11}) {
		t.Fatal("无活跃同步任务时不应等待")
	}
}

func TestRefreshTaskWaitsForSameLibraryQueuedSyncPath(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 11})
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, now-100)
	task.RefreshAfterAt = now - 1
	db.Db.Create(task)
	models.IsStrmSyncTaskActiveFunc = func(syncPathId uint) bool {
		return syncPathId == 11
	}

	ready, reason, err := models.IsEmbyLibraryRefreshTaskReady(task, now)
	if err != nil {
		t.Fatalf("判断刷新任务失败: %v", err)
	}
	if ready {
		t.Fatalf("同一媒体库还有同步目录在队列中时不应刷新")
	}
	if reason != "sync_running" {
		t.Fatalf("等待原因 = %s，期望 sync_running", reason)
	}
}

func TestRefreshTaskWaitsForSameLibraryDownloadOutsideTaskSyncPaths(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 11})
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, now-100)
	task.RefreshAfterAt = now - 1
	db.Db.Create(task)
	db.Db.Create(&models.DbDownloadTask{SyncPathId: 11, Status: models.DownloadStatusPending})

	ready, reason, err := models.IsEmbyLibraryRefreshTaskReady(task, now)
	if err != nil {
		t.Fatalf("判断刷新任务失败: %v", err)
	}
	if ready {
		t.Fatalf("同一媒体库其他同步目录还有下载任务时不应刷新")
	}
	if reason != "download_running" {
		t.Fatalf("等待原因 = %s，期望 download_running", reason)
	}
}

func TestRefreshTaskItemUsesFallbackLibraryForWaitSyncPaths(t *testing.T) {
	tests := []struct {
		name       string
		arrange    func()
		wantReason string
	}{
		{
			name: "同媒体库其他同步目录有活跃同步任务",
			arrange: func() {
				models.IsStrmSyncTaskActiveFunc = func(syncPathId uint) bool {
					return syncPathId == 11
				}
			},
			wantReason: "sync_running",
		},
		{
			name: "同媒体库其他同步目录有下载任务",
			arrange: func() {
				db.Db.Create(&models.DbDownloadTask{SyncPathId: 11, Status: models.DownloadStatusPending})
			},
			wantReason: "download_running",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupEmbyRefreshTestDB(t)
			now := helpers.NowUnixMilli()
			db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-tv", LibraryName: "剧集", SyncPathId: 10})
			db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-tv", LibraryName: "剧集", SyncPathId: 11})
			task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
				TargetType:          models.EmbyRefreshTargetTypeItem,
				ItemID:              "301",
				ItemName:            "第一季",
				ItemType:            "Season",
				Recursive:           true,
				FallbackLibraryId:   "lib-tv",
				FallbackLibraryName: "剧集",
			}, 10, now-100)
			task.RefreshAfterAt = now - 1
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatalf("创建 item 刷新任务失败: %v", err)
			}
			tt.arrange()

			ready, reason, err := models.IsEmbyLibraryRefreshTaskReady(task, now)
			if err != nil {
				t.Fatalf("判断刷新任务失败: %v", err)
			}
			if ready {
				t.Fatalf("item 任务所属媒体库还有未完成工作时不应刷新")
			}
			if reason != tt.wantReason {
				t.Fatalf("等待原因 = %s，期望 %s", reason, tt.wantReason)
			}
		})
	}
}

func TestRefreshTaskItemUsesIndexedLibraryForWaitSyncPathsWhenFallbackMissing(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-tv", LibraryName: "剧集", SyncPathId: 10})
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-tv", LibraryName: "剧集", SyncPathId: 11})
	db.Db.Create(&models.EmbyMediaItem{ItemId: "301", ItemIdInt: 301, LibraryId: "lib-tv", Name: "第一季", Type: "Season"})
	task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
		TargetType: models.EmbyRefreshTargetTypeItem,
		ItemID:     "301",
		ItemName:   "第一季",
		ItemType:   "Season",
		Recursive:  true,
	}, 10, now-100)
	task.RefreshAfterAt = now - 1
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建缺少 fallback 的 item 刷新任务失败: %v", err)
	}
	db.Db.Create(&models.DbDownloadTask{SyncPathId: 11, Status: models.DownloadStatusPending})

	ready, reason, err := models.IsEmbyLibraryRefreshTaskReady(task, now)
	if err != nil {
		t.Fatalf("判断刷新任务失败: %v", err)
	}
	if ready {
		t.Fatal("fallback 为空时应按 item 所属媒体库等待其他同步目录下载完成")
	}
	if reason != "download_running" {
		t.Fatalf("等待原因 = %s，期望 download_running", reason)
	}
}

func TestRefreshTaskItemPrefersIndexedLibraryOverIncorrectFallbackForWaitSyncPaths(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-tv", LibraryName: "剧集", SyncPathId: 10})
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-tv", LibraryName: "剧集", SyncPathId: 11})
	db.Db.Create(&models.EmbyMediaItem{ItemId: "301", ItemIdInt: 301, LibraryId: "lib-tv", Name: "第 1 集", Type: "Episode"})
	task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
		TargetType:          models.EmbyRefreshTargetTypeItem,
		ItemID:              "301",
		ItemName:            "第 1 集",
		ItemType:            "Episode",
		FallbackLibraryId:   "lib-movie",
		FallbackLibraryName: "电影",
	}, 10, now-100)
	task.RefreshAfterAt = now - 1
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建旧错误 fallback 任务失败: %v", err)
	}
	db.Db.Create(&models.DbDownloadTask{SyncPathId: 11, Status: models.DownloadStatusPending})

	ready, reason, err := models.IsEmbyLibraryRefreshTaskReady(task, now)
	if err != nil {
		t.Fatalf("判断刷新任务失败: %v", err)
	}
	if ready || reason != "download_running" {
		t.Fatalf("ready=%v reason=%s，期望按本地真实 lib-tv 等待下载", ready, reason)
	}
}

func TestRefreshTaskDownloadEventPrefersIndexedLibraryOverIncorrectFallback(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-tv", LibraryName: "剧集", SyncPathId: 10})
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-tv", LibraryName: "剧集", SyncPathId: 11})
	db.Db.Create(&models.EmbyMediaItem{ItemId: "301", ItemIdInt: 301, LibraryId: "lib-tv", Name: "第 1 集", Type: "Episode"})
	task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
		TargetType:          models.EmbyRefreshTargetTypeItem,
		ItemID:              "301",
		ItemName:            "第 1 集",
		ItemType:            "Episode",
		FallbackLibraryId:   "lib-movie",
		FallbackLibraryName: "电影",
	}, 10, now-100)
	task.RefreshAfterAt = now - 1
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建旧错误 fallback 任务失败: %v", err)
	}

	if err := models.NotifyEmbyRefreshDownloadTasksChangedBySyncPathIds([]uint{11}); err != nil {
		t.Fatalf("处理下载事件失败: %v", err)
	}
	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.First(&updated, task.ID).Error; err != nil {
		t.Fatalf("查询刷新任务失败: %v", err)
	}
	if updated.RefreshAfterAt <= now {
		t.Fatalf("真实 lib-tv 的下载事件应延长稳定窗口，实际 refresh_after_at=%d", updated.RefreshAfterAt)
	}
}

func TestRefreshItemFailureRepairsIncorrectFallbackBeforeLibraryRefresh(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	output := captureRefreshTaskLogs(t)
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-tv", LibraryName: "剧集", SyncPathId: 10})
	db.Db.Create(&models.EmbyMediaItem{ServerId: "server-a", ItemId: "301", ItemIdInt: 301, LibraryId: "lib-tv", Name: "第 1 集", Type: "Episode"})
	requestedLibrary := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/System/Info/Public" {
			fmt.Fprint(w, `{"Id":"server-a","ProductName":"Emby"}`)
			return
		}
		if strings.Contains(r.URL.Path, "/Items/301/Refresh") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if strings.Contains(r.URL.Path, "/Items/lib-") && strings.HasSuffix(r.URL.Path, "/Refresh") {
			parts := strings.Split(r.URL.Path, "/")
			requestedLibrary = parts[len(parts)-2]
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("server_url", server.URL).Error; err != nil {
		t.Fatal(err)
	}

	task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
		ServerID:            "server-a",
		TargetType:          models.EmbyRefreshTargetTypeItem,
		ItemID:              "301",
		ItemName:            "第 1 集",
		ItemType:            "Episode",
		FallbackLibraryId:   "lib-movie",
		FallbackLibraryName: "电影",
	}, 10, helpers.NowUnixMilli()-100)
	task.RefreshAfterAt = helpers.NowUnixMilli() - 1
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建刷新任务失败: %v", err)
	}

	if err := refreshEmbyLibraryTask(task); err != nil {
		t.Fatalf("item 失败后刷新真实媒体库失败: %v", err)
	}
	if requestedLibrary != "lib-tv" {
		t.Fatalf("fallback 刷新媒体库 = %s，期望 lib-tv", requestedLibrary)
	}
	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.First(&updated, task.ID).Error; err != nil {
		t.Fatalf("查询刷新任务失败: %v", err)
	}
	if updated.FallbackLibraryId != "lib-tv" || updated.FallbackLibraryName != "剧集" {
		t.Fatalf("持久化 fallback = %s/%s，期望 lib-tv/剧集", updated.FallbackLibraryId, updated.FallbackLibraryName)
	}
	if got := output.String(); strings.Count(got, "已触发 ") != 1 || !strings.Contains(got, "lib-tv => 剧集") || strings.Contains(got, "条目刷新") {
		t.Fatalf("回退刷新应只记录真实媒体库的成功日志：%s", got)
	}
}

func captureRefreshTaskLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	oldLogger, oldLevel := helpers.AppLogger, helpers.ConfiguredLogLevel()
	t.Cleanup(func() {
		helpers.AppLogger = oldLogger
		helpers.SetGlobalLogLevel(oldLevel)
	})
	var output bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&output, "", 0)}
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	return &output
}

func TestExecuteEmbyRefreshTaskLogsAcceptedRequests(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		for _, target := range []string{models.EmbyLibraryRefreshTargetTypeLibrary, models.EmbyLibraryRefreshTargetTypeItem} {
			for _, status := range []int{http.StatusNoContent, http.StatusInternalServerError} {
				t.Run(fmt.Sprintf("%s/%s/%d", kind, target, status), func(t *testing.T) {
					output := captureRefreshTaskLogs(t)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if strings.HasSuffix(r.URL.Path, "/System/Ping") {
							fmt.Fprint(w, kind.DisplayName())
							return
						}
						if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/Refresh") {
							w.WriteHeader(status)
							return
						}
						http.NotFound(w, r)
					}))
					defer server.Close()
					const targetID = "123456781234123412341234567890ab"
					task := &models.EmbyLibraryRefreshTask{MediaServerType: kind, ServerID: "server-a", TargetType: target, LibraryId: targetID, LibraryName: "动漫", ItemRecursive: true}
					task.SetItemIds([]string{targetID})
					client := embyclientrestgo.NewClientForProduct(server.URL, "refresh-private-key", embyclientrestgo.Product(kind))
					err := executeEmbyRefreshTask(client, task)
					got := output.String()
					if status == http.StatusNoContent {
						if err != nil {
							t.Fatal(err)
						}
						for _, part := range []string{"[INFO]", kind.DisplayName(), targetID, "动漫"} {
							if !strings.Contains(got, part) {
								t.Errorf("成功日志缺少 %q：%s", part, got)
							}
						}
						if strings.Count(got, "已触发 ") != 1 {
							t.Errorf("每次接受的请求应只记录一次成功：%s", got)
						}
					} else if err == nil || strings.Contains(got, "已触发 ") {
						t.Errorf("失败请求不能记录成功：err=%v log=%s", err, got)
					}
					if strings.Contains(got, server.URL) || strings.Contains(got, "refresh-private-key") || strings.Contains(got, "api_key") {
						t.Errorf("日志不应包含连接 URL 或凭据：%s", got)
					}
				})
			}
		}
	}
}

func TestExecuteEmbyRefreshTaskDoesNotUseFallbackWithoutItemIDs(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	refreshRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/System/Info/Public" {
			fmt.Fprint(w, `{"Id":"server-a","ProductName":"Emby"}`)
			return
		}
		refreshRequests++
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("server_url", server.URL).Error; err != nil {
		t.Fatal(err)
	}

	client := embyclientrestgo.NewClient(server.URL, "test-key")
	err := executeEmbyRefreshTask(client, &models.EmbyLibraryRefreshTask{
		TargetType:          models.EmbyLibraryRefreshTargetTypeItem,
		FallbackLibraryId:   "lib-movie",
		FallbackLibraryName: "电影",
	})
	if err == nil {
		t.Fatal("缺少 item ID 的历史任务应失败，不能直接刷新 fallback 媒体库")
	}
	if refreshRequests != 0 {
		t.Fatalf("缺少 item ID 时刷新请求次数 = %d，期望 0", refreshRequests)
	}
}

func TestRefreshTaskWaitsForRetryableFailedDownload(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	db.Db.Create(&models.SyncFile{ID: 1, SyncPathId: 10})
	db.Db.Create(&models.DbDownloadTask{SyncFileId: 1, Status: models.DownloadStatusFailed, RetryCount: 0})

	count, err := models.CountActiveDownloadTasksBySyncPathIds([]uint{10})
	if err != nil {
		t.Fatalf("统计下载任务失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("可自动重试的失败任务应继续阻塞刷新，实际 %d", count)
	}
}

func TestRefreshTaskWaitsForDownloadingDownload(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	db.Db.Create(&models.DbDownloadTask{SyncPathId: 10, Status: models.DownloadStatusDownloading})

	count, err := models.CountActiveDownloadTasksBySyncPathIds([]uint{10})
	if err != nil {
		t.Fatalf("统计下载中任务失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("下载中任务应继续阻塞刷新，实际 %d", count)
	}
}

func TestScheduleNextEmbyLibraryRefreshCheckUsesEarliestFuturePendingTask(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	dueTask := models.NewPendingEmbyLibraryRefreshTask("lib-due", "已到期", []uint{10}, now)
	dueTask.ServerID = "server-a"
	dueTask.RefreshAfterAt = now - 1
	firstFutureTask := models.NewPendingEmbyLibraryRefreshTask("lib-first", "最早未来任务", []uint{11}, now)
	firstFutureTask.RefreshAfterAt = now + 10_000
	secondFutureTask := models.NewPendingEmbyLibraryRefreshTask("lib-second", "较晚未来任务", []uint{12}, now)
	secondFutureTask.RefreshAfterAt = now + 30_000
	completedTask := models.NewPendingEmbyLibraryRefreshTask("lib-completed", "已完成任务", []uint{13}, now)
	completedTask.Status = models.EmbyLibraryRefreshStatusCompleted
	completedTask.RefreshAfterAt = now + 5_000
	if err := db.Db.Create([]*models.EmbyLibraryRefreshTask{dueTask, firstFutureTask, secondFutureTask, completedTask}).Error; err != nil {
		t.Fatalf("创建测试刷新任务失败: %v", err)
	}

	ScheduleNextRefreshCheck()

	assertScheduledEmbyRefreshCheckAt(t, firstFutureTask.RefreshAfterAt)
}

func TestScheduleNextEmbyLibraryRefreshCheckDoesNotTriggerFuturePendingTask(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	drainEmbyRefreshCheckChan()
	now := helpers.NowUnixMilli()
	task := models.NewPendingEmbyLibraryRefreshTask("lib-future", "未来任务", []uint{10}, now)
	task.RefreshAfterAt = now + 10_000
	task.LastCheckedAt = 0
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建测试刷新任务失败: %v", err)
	}

	ScheduleNextRefreshCheck()

	select {
	case <-refreshCheckSignalChanForTest():
		t.Fatal("未到 refresh_after_at 的 pending 任务不应立即触发检查")
	default:
	}
	assertScheduledEmbyRefreshCheckAt(t, task.RefreshAfterAt)
}

func TestSetNextEmbyLibraryRefreshCheckTimerKeepsEarlierScheduleWhenLaterResultArrives(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	earlierCheckAt := now + 10_000

	setNextEmbyLibraryRefreshCheckTimer(earlierCheckAt, true)
	setNextEmbyLibraryRefreshCheckTimer(now+30_000, true)

	assertScheduledEmbyRefreshCheckAt(t, earlierCheckAt)
}

func TestSetNextEmbyLibraryRefreshCheckTimerKeepsEarlierScheduleWhenNoTaskResultArrives(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	earlierCheckAt := now + 10_000

	setNextEmbyLibraryRefreshCheckTimer(earlierCheckAt, true)
	setNextEmbyLibraryRefreshCheckTimer(0, false)

	assertScheduledEmbyRefreshCheckAt(t, earlierCheckAt)
}

func TestScheduleNextEmbyLibraryRefreshCheckIgnoresAlreadyCheckedDuePendingTasks(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	task := models.NewPendingEmbyLibraryRefreshTask("lib-due", "已到期", []uint{10}, now)
	task.RefreshAfterAt = now - 1
	task.LastCheckedAt = now
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建测试刷新任务失败: %v", err)
	}

	ScheduleNextRefreshCheck()

	assertNoScheduledEmbyRefreshCheck(t)
}

func TestScheduleNextEmbyLibraryRefreshCheckTriggersDueUncheckedTaskAndKeepsFutureTimer(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	drainEmbyRefreshCheckChan()
	now := helpers.NowUnixMilli()
	dueTask := models.NewPendingEmbyLibraryRefreshTask("lib-due", "已到期未检查", []uint{10}, now)
	dueTask.RefreshAfterAt = now - 1
	dueTask.LastCheckedAt = 0
	futureTask := models.NewPendingEmbyLibraryRefreshTask("lib-future", "未来任务", []uint{11}, now)
	futureTask.RefreshAfterAt = now + 10_000
	if err := db.Db.Create([]*models.EmbyLibraryRefreshTask{dueTask, futureTask}).Error; err != nil {
		t.Fatalf("创建测试刷新任务失败: %v", err)
	}

	ScheduleNextRefreshCheck()

	select {
	case <-refreshCheckSignalChanForTest():
	default:
		t.Fatal("已到期且未按 refresh_after_at 检查过的 pending 任务应立即触发检查")
	}
	assertScheduledEmbyRefreshCheckAt(t, futureTask.RefreshAfterAt)
}

func TestDownloadTaskChangedSchedulesNextEmbyRefreshCheck(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, now-100)
	task.RefreshAfterAt = now - 1
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建媒体库刷新任务失败: %v", err)
	}

	if err := models.NotifyEmbyRefreshDownloadTasksChangedBySyncPathIds([]uint{10}); err != nil {
		t.Fatalf("处理下载任务变化失败: %v", err)
	}

	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.Where("library_id = ?", "lib-movie").First(&updated).Error; err != nil {
		t.Fatalf("查询媒体库刷新任务失败: %v", err)
	}
	if updated.RefreshAfterAt <= now {
		t.Fatalf("下载事件应延长稳定窗口，实际 refresh_after_at=%d now=%d", updated.RefreshAfterAt, now)
	}
	assertScheduledEmbyRefreshCheckAt(t, updated.RefreshAfterAt)
}

func TestRefreshTaskDownloadEventDelaysItemByFallbackLibrary(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-tv", LibraryName: "剧集", SyncPathId: 10})
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-tv", LibraryName: "剧集", SyncPathId: 11})
	task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
		TargetType:          models.EmbyRefreshTargetTypeItem,
		ItemID:              "301",
		ItemName:            "第一季",
		ItemType:            "Season",
		Recursive:           true,
		FallbackLibraryId:   "lib-tv",
		FallbackLibraryName: "剧集",
	}, 10, now-100)
	task.RefreshAfterAt = now - 1
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建 item 刷新任务失败: %v", err)
	}

	if err := models.NotifyEmbyRefreshDownloadTasksChangedBySyncPathIds([]uint{11}); err != nil {
		t.Fatalf("处理下载任务变化失败: %v", err)
	}

	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.Where("task_key = ?", models.EmbyItemRefreshTaskKey("301")).First(&updated).Error; err != nil {
		t.Fatalf("查询 item 刷新任务失败: %v", err)
	}
	if updated.RefreshAfterAt <= now {
		t.Fatalf("来自同媒体库其他同步目录的下载事件应延长 item 任务稳定窗口，实际 refresh_after_at=%d now=%d", updated.RefreshAfterAt, now)
	}
	assertScheduledEmbyRefreshCheckAt(t, updated.RefreshAfterAt)
}

func TestRefreshTaskDownloadEventMatchesItemOwnSyncPathWhenLibraryUnresolved(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
		TargetType: models.EmbyRefreshTargetTypeItem,
		ItemID:     "unresolved-item",
		ItemName:   "未知条目",
	}, 10, now-100)
	task.RefreshAfterAt = now - 1
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建 unresolved item 任务失败: %v", err)
	}

	if err := models.NotifyEmbyRefreshDownloadTasksChangedBySyncPathIds([]uint{10}); err != nil {
		t.Fatalf("处理下载事件失败: %v", err)
	}
	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.First(&updated, task.ID).Error; err != nil {
		t.Fatalf("查询刷新任务失败: %v", err)
	}
	if updated.RefreshAfterAt <= now {
		t.Fatalf("任务自身同步目录事件应延长稳定窗口，实际 refresh_after_at=%d", updated.RefreshAfterAt)
	}
}

func TestCheckPendingEmbyLibraryRefreshTasksReschedulesFutureTask(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	task := models.NewPendingEmbyLibraryRefreshTask("lib-future", "未来任务", []uint{10}, now)
	task.RefreshAfterAt = now + 10_000
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建媒体库刷新任务失败: %v", err)
	}

	CheckPendingRefreshTasks()

	assertScheduledEmbyRefreshCheckAt(t, task.RefreshAfterAt)
}

func TestCheckPendingEmbyLibraryRefreshTasksRefreshesOnlyDueLibraries(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	calledLibraries := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/System/Info/Public" {
			fmt.Fprint(w, `{"Id":"server-a","ProductName":"Emby"}`)
			return
		}
		parts := strings.Split(r.URL.Path, "/")
		if len(parts) >= 5 {
			calledLibraries <- parts[3]
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("server_url", server.URL).Error; err != nil {
		t.Fatal(err)
	}

	now := helpers.NowUnixMilli()
	dueTask := models.NewPendingEmbyLibraryRefreshTask("lib-due", "已到期媒体库", []uint{10}, now-100)
	dueTask.ServerID = "server-a"
	dueTask.RefreshAfterAt = now - 1
	futureTask := models.NewPendingEmbyLibraryRefreshTask("lib-future", "未来媒体库", []uint{11}, now)
	futureTask.RefreshAfterAt = now + 10_000
	if err := db.Db.Create([]*models.EmbyLibraryRefreshTask{dueTask, futureTask}).Error; err != nil {
		t.Fatalf("创建媒体库刷新任务失败: %v", err)
	}

	CheckPendingRefreshTasks()

	var updatedDue models.EmbyLibraryRefreshTask
	if err := db.Db.Where("library_id = ?", "lib-due").First(&updatedDue).Error; err != nil {
		t.Fatalf("查询已到期媒体库任务失败: %v", err)
	}
	if updatedDue.Status != models.EmbyLibraryRefreshStatusCompleted {
		t.Fatalf("已到期媒体库状态 = %s，期望 completed", updatedDue.Status)
	}
	var updatedFuture models.EmbyLibraryRefreshTask
	if err := db.Db.Where("library_id = ?", "lib-future").First(&updatedFuture).Error; err != nil {
		t.Fatalf("查询未来媒体库任务失败: %v", err)
	}
	if updatedFuture.Status != models.EmbyLibraryRefreshStatusPending {
		t.Fatalf("未来媒体库状态 = %s，期望 pending", updatedFuture.Status)
	}

	select {
	case got := <-calledLibraries:
		if got != "lib-due" {
			t.Fatalf("刷新媒体库 ID = %s，期望 lib-due", got)
		}
	default:
		t.Fatal("已到期媒体库应触发刷新")
	}
	select {
	case got := <-calledLibraries:
		t.Fatalf("不应刷新未到期媒体库，实际刷新 %s", got)
	default:
	}
	assertScheduledEmbyRefreshCheckAt(t, updatedFuture.RefreshAfterAt)
}

func TestEmbyRefreshTimerTriggersCheckChannel(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	drainEmbyRefreshCheckChan()
	now := helpers.NowUnixMilli()
	task := models.NewPendingEmbyLibraryRefreshTask("lib-timer", "定时唤醒", []uint{10}, now)
	task.RefreshAfterAt = now + 200
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建媒体库刷新任务失败: %v", err)
	}

	ScheduleNextRefreshCheck()

	timeout := max(time.Until(time.UnixMilli(task.RefreshAfterAt))+500*time.Millisecond, 500*time.Millisecond)
	select {
	case <-refreshCheckSignalChanForTest():
	case <-time.After(timeout):
		t.Fatalf("Emby 刷新 timer 未在 %s 内触发检查", timeout)
	}
}

func TestClearDownloadPendingTasksCancelsPendingEmbyRefreshTask(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, now)
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建媒体库刷新任务失败: %v", err)
	}
	if err := db.Db.Create(&models.DbDownloadTask{
		SyncPathId: 10,
		Status:     models.DownloadStatusPending,
		Source:     models.DownloadSourceStrm,
	}).Error; err != nil {
		t.Fatalf("创建等待下载任务失败: %v", err)
	}

	if err := models.ClearDownloadPendingTasks(); err != nil {
		t.Fatalf("清空等待下载任务失败: %v", err)
	}

	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.Where("library_id = ?", "lib-movie").First(&updated).Error; err != nil {
		t.Fatalf("查询媒体库刷新任务失败: %v", err)
	}
	if updated.Status != models.EmbyLibraryRefreshStatusCancelled {
		t.Fatalf("媒体库刷新任务状态 = %s，期望 cancelled", updated.Status)
	}
	if !strings.Contains(updated.Error, "清空等待下载任务") {
		t.Fatalf("媒体库刷新任务取消原因 = %s，期望包含 清空等待下载任务", updated.Error)
	}
}

func TestRefreshTaskClearDownloadPendingCancelsItemByFallbackLibrary(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-tv", LibraryName: "剧集", SyncPathId: 10})
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-tv", LibraryName: "剧集", SyncPathId: 11})
	task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
		TargetType:          models.EmbyRefreshTargetTypeItem,
		ItemID:              "301",
		ItemName:            "第一季",
		ItemType:            "Season",
		Recursive:           true,
		FallbackLibraryId:   "lib-tv",
		FallbackLibraryName: "剧集",
	}, 10, now)
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建 item 刷新任务失败: %v", err)
	}
	if err := db.Db.Create(&models.DbDownloadTask{
		SyncPathId: 11,
		Status:     models.DownloadStatusPending,
		Source:     models.DownloadSourceStrm,
	}).Error; err != nil {
		t.Fatalf("创建等待下载任务失败: %v", err)
	}

	if err := models.ClearDownloadPendingTasks(); err != nil {
		t.Fatalf("清空等待下载任务失败: %v", err)
	}

	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.Where("task_key = ?", models.EmbyItemRefreshTaskKey("301")).First(&updated).Error; err != nil {
		t.Fatalf("查询 item 刷新任务失败: %v", err)
	}
	if updated.Status != models.EmbyLibraryRefreshStatusCancelled {
		t.Fatalf("item 刷新任务状态 = %s，期望 cancelled", updated.Status)
	}
	if !strings.Contains(updated.Error, "清空等待下载任务") {
		t.Fatalf("item 刷新任务取消原因 = %s，期望包含 清空等待下载任务", updated.Error)
	}
}

func TestRefreshTaskClearDownloadPendingCancelsUnresolvedItemByOwnSyncPath(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
		TargetType: models.EmbyRefreshTargetTypeItem,
		ItemID:     "unresolved-item",
		ItemName:   "未知条目",
	}, 10, now)
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建 unresolved item 任务失败: %v", err)
	}
	if err := db.Db.Create(&models.DbDownloadTask{SyncPathId: 10, Status: models.DownloadStatusPending, Source: models.DownloadSourceStrm}).Error; err != nil {
		t.Fatalf("创建等待下载任务失败: %v", err)
	}

	if err := models.ClearDownloadPendingTasks(); err != nil {
		t.Fatalf("清空等待下载任务失败: %v", err)
	}
	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.First(&updated, task.ID).Error; err != nil {
		t.Fatalf("查询刷新任务失败: %v", err)
	}
	if updated.Status != models.EmbyLibraryRefreshStatusCancelled {
		t.Fatalf("item 刷新任务状态 = %s，期望 cancelled", updated.Status)
	}
}

func TestRetryFailedDownloadTasksKeepsPendingEmbyRefreshTask(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, now)
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建媒体库刷新任务失败: %v", err)
	}
	if err := db.Db.Create(&models.DbDownloadTask{
		SyncPathId: 10,
		Status:     models.DownloadStatusFailed,
		RetryCount: 0,
		Source:     models.DownloadSourceStrm,
	}).Error; err != nil {
		t.Fatalf("创建失败下载任务失败: %v", err)
	}

	if err := models.RetryFailedDownloadTasks(models.DefaultQueueRetryMax); err != nil {
		t.Fatalf("重试失败下载任务失败: %v", err)
	}

	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.Where("library_id = ?", "lib-movie").First(&updated).Error; err != nil {
		t.Fatalf("查询媒体库刷新任务失败: %v", err)
	}
	if updated.Status != models.EmbyLibraryRefreshStatusPending {
		t.Fatalf("媒体库刷新任务状态 = %s，期望 pending", updated.Status)
	}
}

func TestRefreshTaskCancelsAfterDeadline(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	var refreshCalled atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/System/Info/Public" {
			fmt.Fprint(w, `{"Id":"server-a","ProductName":"Emby"}`)
			return
		}
		refreshCalled.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("server_url", server.URL).Error; err != nil {
		t.Fatal(err)
	}

	now := helpers.NowUnixMilli()
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, now-models.DefaultEmbyRefreshMaxWaitMs-1000)
	task.RefreshAfterAt = now - 1
	task.DeadlineAt = now - 1
	db.Db.Create(task)

	CheckPendingRefreshTasks()

	var updated models.EmbyLibraryRefreshTask
	db.Db.First(&updated, task.ID)
	if updated.Status != models.EmbyLibraryRefreshStatusCancelled {
		t.Fatalf("deadline 到期后状态 = %s，期望 cancelled", updated.Status)
	}
	if updated.LastRefreshAt != 0 {
		t.Fatalf("取消刷新后不应记录刷新时间，实际 last_refresh_at=%d", updated.LastRefreshAt)
	}
	if refreshCalled.Load() {
		t.Fatal("deadline 到期取消刷新时不应调用 Emby 刷新接口")
	}
}

func TestDownloadTaskChangedEventIsBatched(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, now-100)
	task.RefreshAfterAt = now - 1
	db.Db.Create(task)
	db.Db.Create(&models.SyncFile{ID: 1, SyncPathId: 10})

	EnqueueRefreshDownloadTaskChanged(0, 1, now)

	var updated models.EmbyLibraryRefreshTask
	db.Db.Where("library_id = ?", "lib-movie").First(&updated)
	if updated.RefreshAfterAt > now {
		t.Fatalf("下载事件应先进入批量队列，不应立即更新DB，实际 refresh_after_at=%d now=%d", updated.RefreshAfterAt, now)
	}

	if err := flushPendingEmbyRefreshDownloadTaskChanges(); err != nil {
		t.Fatalf("批量处理下载事件失败: %v", err)
	}

	db.Db.Where("library_id = ?", "lib-movie").First(&updated)
	if updated.RefreshAfterAt != now+models.DefaultEmbyRefreshDebounceMs {
		t.Fatalf("批量处理下载事件后应按 eventAt+10s 更新稳定窗口，实际 refresh_after_at=%d 期望=%d", updated.RefreshAfterAt, now+models.DefaultEmbyRefreshDebounceMs)
	}
}

func TestDownloadTaskChangedEventUsesSyncPathId(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, now-100)
	task.RefreshAfterAt = now - 1
	db.Db.Create(task)

	EnqueueRefreshDownloadTaskChanged(10, 0, now)

	if err := flushPendingEmbyRefreshDownloadTaskChanges(); err != nil {
		t.Fatalf("批量处理下载事件失败: %v", err)
	}

	var updated models.EmbyLibraryRefreshTask
	db.Db.Where("library_id = ?", "lib-movie").First(&updated)
	if updated.RefreshAfterAt != now+models.DefaultEmbyRefreshDebounceMs {
		t.Fatalf("sync_path_id 下载事件应按 eventAt+10s 更新稳定窗口，实际 refresh_after_at=%d 期望=%d", updated.RefreshAfterAt, now+models.DefaultEmbyRefreshDebounceMs)
	}
}

func TestDownloadEventBatchAnchorsDebounceToEventTimeWithoutRollback(t *testing.T) {
	t.Run("按真实完成时间起算防抖并挂短timer不白白顺延5秒", func(t *testing.T) {
		setupEmbyRefreshTestDB(t)
		drainEmbyRefreshCheckChan()
		now := helpers.NowUnixMilli()
		db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})
		db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 11})

		task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, now-20_000)
		task.RefreshAfterAt = now - 10_000
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建刷新任务失败: %v", err)
		}

		// 模拟 5 秒前完成的事件在合批窗末尾才冲刷；同目录更早的乱序事件不应覆盖较晚事件；
		// 同媒体库另一目录 4 秒前完成，冲刷时应取范围最大 eventAt。
		eventAt10 := now - 5_000
		eventAt11 := now - 4_000
		EnqueueRefreshDownloadTaskChanged(10, 0, eventAt10)
		EnqueueRefreshDownloadTaskChanged(10, 0, now-8_000)
		EnqueueRefreshDownloadTaskChanged(11, 0, eventAt11)

		if err := flushPendingEmbyRefreshDownloadTaskChanges(); err != nil {
			t.Fatalf("冲刷下载事件批次失败: %v", err)
		}

		var updated models.EmbyLibraryRefreshTask
		if err := db.Db.First(&updated, task.ID).Error; err != nil {
			t.Fatalf("查询刷新任务失败: %v", err)
		}
		wantRefreshAfter := eventAt11 + models.DefaultEmbyRefreshDebounceMs
		if updated.LastEventAt != eventAt11 || updated.RefreshAfterAt != wantRefreshAfter {
			t.Fatalf("防抖未锚定真实完成时间: last_event_at=%d refresh_after_at=%d，期望 %d / %d",
				updated.LastEventAt, updated.RefreshAfterAt, eventAt11, wantRefreshAfter)
		}
		assertScheduledEmbyRefreshCheckAt(t, wantRefreshAfter)
		select {
		case <-refreshCheckSignalChanForTest():
			t.Fatal("距离 eventAt+10s 仍有剩余防抖时间，不应立即触发扫描")
		default:
		}
	})

	t.Run("不会覆盖已存在的更晚防抖时间", func(t *testing.T) {
		setupEmbyRefreshTestDB(t)
		now := helpers.NowUnixMilli()
		db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})

		newerEventAt := now + 20_000
		newerRefreshAfter := now + 30_000
		task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, newerEventAt)
		task.RefreshAfterAt = newerRefreshAfter
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建刷新任务失败: %v", err)
		}

		EnqueueRefreshDownloadTaskChanged(10, 0, now-3_000)
		if err := flushPendingEmbyRefreshDownloadTaskChanges(); err != nil {
			t.Fatalf("冲刷旧下载事件失败: %v", err)
		}

		var updated models.EmbyLibraryRefreshTask
		if err := db.Db.First(&updated, task.ID).Error; err != nil {
			t.Fatalf("查询刷新任务失败: %v", err)
		}
		if updated.LastEventAt != newerEventAt || updated.RefreshAfterAt != newerRefreshAfter {
			t.Fatalf("旧下载事件回退了更晚的防抖窗口: last=%d after=%d，期望 %d / %d",
				updated.LastEventAt, updated.RefreshAfterAt, newerEventAt, newerRefreshAfter)
		}
	})

	t.Run("积压超过10秒已到期时冲刷后立刻触发检查", func(t *testing.T) {
		setupEmbyRefreshTestDB(t)
		drainEmbyRefreshCheckChan()
		now := helpers.NowUnixMilli()
		db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影", SyncPathId: 10})

		task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, now-30_000)
		task.RefreshAfterAt = now - 20_000
		task.LastCheckedAt = now - 1_000
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建刷新任务失败: %v", err)
		}

		staleEventAt := now - 15_000
		EnqueueRefreshDownloadTaskChanged(10, 0, staleEventAt)
		if err := flushPendingEmbyRefreshDownloadTaskChanges(); err != nil {
			t.Fatalf("冲刷积压下载事件失败: %v", err)
		}

		var updated models.EmbyLibraryRefreshTask
		if err := db.Db.First(&updated, task.ID).Error; err != nil {
			t.Fatalf("查询刷新任务失败: %v", err)
		}
		wantRefreshAfter := staleEventAt + models.DefaultEmbyRefreshDebounceMs
		if updated.LastEventAt != staleEventAt || updated.RefreshAfterAt != wantRefreshAfter || updated.LastCheckedAt != 0 {
			t.Fatalf("积压任务状态异常: last=%d after=%d checked=%d，期望 %d / %d / 0",
				updated.LastEventAt, updated.RefreshAfterAt, updated.LastCheckedAt, staleEventAt, wantRefreshAfter)
		}
		select {
		case <-refreshCheckSignalChanForTest():
		default:
			t.Fatal("积压已到期的刷新任务冲刷后应立刻触发检查")
		}
	})
}

func TestDownloadTaskCompleteEnqueuesRefreshBatchOnceSynchronously(t *testing.T) {
	setupEmbyRefreshTestDB(t)

	task := &models.DbDownloadTask{
		SyncPathId: 10,
		SyncFileId: 1,
		Status:     models.DownloadStatusDownloading,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建下载任务失败: %v", err)
	}

	task.Complete()

	syncPathTimes, syncFileTimes := drainPendingEmbyRefreshDownloadTaskChanges()
	if len(syncFileTimes) != 0 || len(syncPathTimes) != 1 || syncPathTimes[10] != task.EndTime || task.EndTime <= 0 {
		t.Fatalf("Complete 后应同步单次入队真实完成时间: syncPathTimes=%v syncFileTimes=%v endTime=%d",
			syncPathTimes, syncFileTimes, task.EndTime)
	}

	// 冲刷/取出后再稍等片刻，确认不再存在异步 goroutine 回灌二次入队。
	time.Sleep(30 * time.Millisecond)
	replayedPaths, replayedFiles := drainPendingEmbyRefreshDownloadTaskChanges()
	if len(replayedPaths) != 0 || len(replayedFiles) != 0 {
		t.Fatalf("检测到异步回灌二次入队: syncPathTimes=%v syncFileTimes=%v", replayedPaths, replayedFiles)
	}
}

func TestMarkEmbyRefreshTaskCompleted(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, helpers.NowUnixMilli())
	task.Status = models.EmbyLibraryRefreshStatusRefreshing
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建刷新任务失败: %v", err)
	}

	if err := models.MarkEmbyRefreshTaskCompleted(task); err != nil {
		t.Fatalf("标记完成失败: %v", err)
	}

	var updated models.EmbyLibraryRefreshTask
	db.Db.First(&updated, task.ID)
	if updated.Status != models.EmbyLibraryRefreshStatusCompleted {
		t.Fatalf("完成后状态 = %s，期望 completed", updated.Status)
	}
	if updated.LastRefreshAt == 0 {
		t.Fatal("完成后应记录 last_refresh_at")
	}
}

func TestReconcilePendingEmbyRefreshTasksPromotesTenItems(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	for i := range models.EmbyRefreshItemAggregationThreshold {
		task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
			TargetType:          models.EmbyRefreshTargetTypeItem,
			ItemID:              fmt.Sprintf("item-%02d", i),
			ItemName:            "电影",
			FallbackLibraryId:   "lib-movie",
			FallbackLibraryName: "电影库",
		}, 10, now-int64(i))
		task.RefreshAfterAt = now - 1
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建 item 刷新任务失败: %v", err)
		}
	}

	if err := models.ReconcilePendingEmbyRefreshTasks(now); err != nil {
		t.Fatalf("聚合刷新任务失败: %v", err)
	}

	var libraryTask models.EmbyLibraryRefreshTask
	if err := db.Db.Where("task_key = ?", models.EmbyLibraryRefreshTaskKey("lib-movie")).First(&libraryTask).Error; err != nil {
		t.Fatalf("应创建媒体库刷新任务: %v", err)
	}
	if libraryTask.TargetType != models.EmbyLibraryRefreshTargetTypeLibrary || libraryTask.Status != models.EmbyLibraryRefreshStatusPending {
		t.Fatalf("媒体库任务 = %+v，期望 pending library", libraryTask)
	}
	if libraryTask.RefreshAfterAt > now {
		t.Fatalf("阈值转换后不应重新延长防抖窗口，refresh_after_at=%d now=%d", libraryTask.RefreshAfterAt, now)
	}
	var cancelled int64
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
		Where("target_type = ? AND status = ?", models.EmbyLibraryRefreshTargetTypeItem, models.EmbyLibraryRefreshStatusCancelled).
		Count(&cancelled).Error; err != nil {
		t.Fatalf("统计被吸收的 item 任务失败: %v", err)
	}
	if cancelled != models.EmbyRefreshItemAggregationThreshold {
		t.Fatalf("被吸收的 item 任务数量 = %d，期望 %d", cancelled, models.EmbyRefreshItemAggregationThreshold)
	}
}

func TestReconcilePendingEmbyRefreshTasksHandlesCreateConflict(t *testing.T) {
	tests := []struct {
		name    string
		saveErr error
	}{
		{name: "冲突后二次合并持久化"},
		{name: "二次合并保存失败时回滚", saveErr: errors.New("保存冲突合并结果失败")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupEmbyRefreshTestDB(t)
			now := helpers.NowUnixMilli()
			expectedItemIDs := []string{"existing-item"}
			expectedSyncPathIDs := make([]uint, 0, models.EmbyRefreshItemAggregationThreshold+1)
			for i := range models.EmbyRefreshItemAggregationThreshold {
				itemID := fmt.Sprintf("item-%02d", i)
				syncPathID := uint(10 + i)
				task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
					TargetType:          models.EmbyRefreshTargetTypeItem,
					ItemID:              itemID,
					ItemName:            "电影",
					FallbackLibraryId:   "lib-movie",
					FallbackLibraryName: "电影库",
				}, syncPathID, now)
				task.LastEventAt = now + int64(i)
				task.RefreshAfterAt = now - 1
				task.DeadlineAt = now + 100 + int64(i)
				if err := db.Db.Create(task).Error; err != nil {
					t.Fatalf("创建 item 刷新任务失败: %v", err)
				}
				expectedItemIDs = append(expectedItemIDs, itemID)
				expectedSyncPathIDs = append(expectedSyncPathIDs, syncPathID)
			}
			expectedSyncPathIDs = append(expectedSyncPathIDs, 99)

			existingLibraryTask := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影库", []uint{99}, now-100)
			existingLibraryTask.LastEventAt = now - 100
			existingLibraryTask.RefreshAfterAt = now - 50
			existingLibraryTask.DeadlineAt = now + 500
			existingLibraryTask.SetItemIds([]string{"existing-item"})

			var injected atomic.Bool
			createCallbackName := "test:inject_emby_library_refresh_create_conflict"
			if err := db.Db.Callback().Create().Before("gorm:create").Register(createCallbackName, func(tx *gorm.DB) {
				task, ok := tx.Statement.Dest.(*models.EmbyLibraryRefreshTask)
				if !ok || task.TaskKey != existingLibraryTask.TaskKey || !injected.CompareAndSwap(false, true) {
					return
				}
				if err := tx.Session(&gorm.Session{NewDB: true}).Create(existingLibraryTask).Error; err != nil {
					tx.AddError(err)
				}
			}); err != nil {
				t.Fatalf("注册创建冲突回调失败: %v", err)
			}
			t.Cleanup(func() {
				if err := db.Db.Callback().Create().Remove(createCallbackName); err != nil {
					t.Errorf("移除创建冲突回调失败: %v", err)
				}
			})

			var saveFailed atomic.Bool
			if tt.saveErr != nil {
				updateCallbackName := "test:fail_emby_library_refresh_conflict_merge_save"
				if err := db.Db.Callback().Update().Before("gorm:update").Register(updateCallbackName, func(tx *gorm.DB) {
					task, ok := tx.Statement.Dest.(*models.EmbyLibraryRefreshTask)
					if !ok || task.TaskKey != existingLibraryTask.TaskKey || !saveFailed.CompareAndSwap(false, true) {
						return
					}
					tx.AddError(tt.saveErr)
				}); err != nil {
					t.Fatalf("注册保存失败回调失败: %v", err)
				}
				t.Cleanup(func() {
					if err := db.Db.Callback().Update().Remove(updateCallbackName); err != nil {
						t.Errorf("移除保存失败回调失败: %v", err)
					}
				})
			}

			err := models.ReconcilePendingEmbyRefreshTasks(now)
			if tt.saveErr != nil {
				if !errors.Is(err, tt.saveErr) {
					t.Fatalf("协调错误=%v，期望 %v", err, tt.saveErr)
				}
				if !injected.Load() || !saveFailed.Load() {
					t.Fatalf("创建冲突=%v，保存失败=%v，期望均已触发", injected.Load(), saveFailed.Load())
				}

				var libraryCount int64
				if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
					Where("task_key = ?", models.EmbyLibraryRefreshTaskKey("lib-movie")).
					Count(&libraryCount).Error; err != nil {
					t.Fatalf("统计媒体库刷新任务失败: %v", err)
				}
				if libraryCount != 0 {
					t.Fatalf("事务回滚后媒体库刷新任务数量=%d，期望 0", libraryCount)
				}

				var pendingItems int64
				if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
					Where("target_type = ? AND status = ?", models.EmbyLibraryRefreshTargetTypeItem, models.EmbyLibraryRefreshStatusPending).
					Count(&pendingItems).Error; err != nil {
					t.Fatalf("统计 pending item 任务失败: %v", err)
				}
				if pendingItems != models.EmbyRefreshItemAggregationThreshold {
					t.Fatalf("事务回滚后 pending item 数量=%d，期望 %d", pendingItems, models.EmbyRefreshItemAggregationThreshold)
				}
				return
			}

			if err != nil {
				t.Fatalf("协调 pending 刷新任务失败: %v", err)
			}
			if !injected.Load() {
				t.Fatal("未触发媒体库任务创建冲突")
			}

			var libraryTasks []models.EmbyLibraryRefreshTask
			if err := db.Db.Where("task_key = ?", models.EmbyLibraryRefreshTaskKey("lib-movie")).Find(&libraryTasks).Error; err != nil {
				t.Fatalf("查询媒体库刷新任务失败: %v", err)
			}
			if len(libraryTasks) != 1 {
				t.Fatalf("媒体库刷新任务数量=%d，期望 1", len(libraryTasks))
			}
			libraryTask := libraryTasks[0]
			if !reflect.DeepEqual(libraryTask.GetItemIds(), expectedItemIDs) {
				t.Fatalf("item_ids=%v，期望 %v", libraryTask.GetItemIds(), expectedItemIDs)
			}
			if !reflect.DeepEqual(libraryTask.GetSyncPathIds(), expectedSyncPathIDs) {
				t.Fatalf("sync_path_ids=%v，期望 %v", libraryTask.GetSyncPathIds(), expectedSyncPathIDs)
			}
			if libraryTask.LastEventAt != now+models.EmbyRefreshItemAggregationThreshold-1 {
				t.Fatalf("last_event_at=%d，期望 %d", libraryTask.LastEventAt, now+models.EmbyRefreshItemAggregationThreshold-1)
			}
			if libraryTask.RefreshAfterAt != now-1 {
				t.Fatalf("refresh_after_at=%d，期望 %d", libraryTask.RefreshAfterAt, now-1)
			}
			if libraryTask.DeadlineAt != now+100 {
				t.Fatalf("deadline_at=%d，期望 %d", libraryTask.DeadlineAt, now+100)
			}

			var cancelledItems int64
			if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
				Where("target_type = ? AND status = ?", models.EmbyLibraryRefreshTargetTypeItem, models.EmbyLibraryRefreshStatusCancelled).
				Count(&cancelledItems).Error; err != nil {
				t.Fatalf("统计被吸收的 item 任务失败: %v", err)
			}
			if cancelledItems != models.EmbyRefreshItemAggregationThreshold {
				t.Fatalf("被吸收的 item 任务数量=%d，期望 %d", cancelledItems, models.EmbyRefreshItemAggregationThreshold)
			}
		})
	}
}

func TestReconcilePendingEmbyRefreshTasksThresholdBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name          string
		count         int
		expectLibrary bool
	}{
		{name: "8个", count: 8, expectLibrary: false},
		{name: "9个", count: 9, expectLibrary: false},
		{name: "10个", count: 10, expectLibrary: true},
		{name: "11个", count: 11, expectLibrary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupEmbyRefreshTestDB(t)
			now := helpers.NowUnixMilli()
			for i := 0; i < tc.count; i++ {
				task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
					TargetType:          models.EmbyRefreshTargetTypeItem,
					ItemID:              fmt.Sprintf("item-%02d", i),
					ItemName:            "电影",
					FallbackLibraryId:   "lib-movie",
					FallbackLibraryName: "电影库",
				}, 10, now)
				task.RefreshAfterAt = now - 1
				if err := db.Db.Create(task).Error; err != nil {
					t.Fatalf("创建 item 刷新任务失败: %v", err)
				}
			}

			if err := models.ReconcilePendingEmbyRefreshTasks(now); err != nil {
				t.Fatalf("协调 pending 刷新任务失败: %v", err)
			}
			var libraryCount int64
			if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
				Where("target_type = ? AND status = ?", models.EmbyLibraryRefreshTargetTypeLibrary, models.EmbyLibraryRefreshStatusPending).
				Count(&libraryCount).Error; err != nil {
				t.Fatalf("统计媒体库刷新任务失败: %v", err)
			}
			if (libraryCount > 0) != tc.expectLibrary {
				t.Fatalf("媒体库任务数量 = %d，期望是否存在=%v", libraryCount, tc.expectLibrary)
			}
		})
	}
}

func TestReconcilePendingEmbyRefreshTasksRepairsStaleFallbackBeforeGrouping(t *testing.T) {
	tests := []struct {
		name                 string
		count                int
		createOldLibraryTask bool
		actualLibrary        func(int) string
		expectedLibraries    []string
		expectedPendingItems int64
		expectedLibACount    int64
		expectedLibBCount    int64
	}{
		{
			name:          "10个旧hint全部修复到新媒体库后聚合",
			count:         models.EmbyRefreshItemAggregationThreshold,
			actualLibrary: func(int) string { return "lib-b" },
			expectedLibraries: []string{
				"lib-b",
			},
			expectedLibBCount: models.EmbyRefreshItemAggregationThreshold,
		},
		{
			name:                 "已有旧媒体库任务不吸收已改属其他库的item",
			count:                1,
			createOldLibraryTask: true,
			actualLibrary:        func(int) string { return "lib-b" },
			expectedLibraries:    []string{"lib-a"},
			expectedPendingItems: 1,
			expectedLibBCount:    1,
		},
		{
			name:  "9个真实旧库加1个已改属新库均不达到阈值",
			count: models.EmbyRefreshItemAggregationThreshold,
			actualLibrary: func(index int) string {
				if index == models.EmbyRefreshItemAggregationThreshold-1 {
					return "lib-b"
				}
				return "lib-a"
			},
			expectedLibraries:    []string{},
			expectedPendingItems: models.EmbyRefreshItemAggregationThreshold,
			expectedLibACount:    models.EmbyRefreshItemAggregationThreshold - 1,
			expectedLibBCount:    1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupEmbyRefreshTestDB(t)
			now := helpers.NowUnixMilli()
			for _, relation := range []models.EmbyLibrarySyncPath{
				{LibraryId: "lib-a", LibraryName: "媒体库 A", SyncPathId: 10},
				{LibraryId: "lib-b", LibraryName: "媒体库 B", SyncPathId: 10},
			} {
				if err := db.Db.Create(&relation).Error; err != nil {
					t.Fatalf("创建媒体库关联失败: %v", err)
				}
			}
			if tt.createOldLibraryTask {
				libraryTask := models.NewPendingEmbyLibraryRefreshTask("lib-a", "媒体库 A", []uint{10}, now)
				if err := db.Db.Create(libraryTask).Error; err != nil {
					t.Fatalf("创建旧媒体库刷新任务失败: %v", err)
				}
			}
			for i := 0; i < tt.count; i++ {
				itemID := fmt.Sprintf("stale-item-%02d", i)
				if err := db.Db.Create(&models.EmbyMediaItem{
					ItemId:    itemID,
					Name:      itemID,
					Type:      "Movie",
					LibraryId: tt.actualLibrary(i),
				}).Error; err != nil {
					t.Fatalf("创建 Emby item 索引失败: %v", err)
				}
				task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
					TargetType:          models.EmbyRefreshTargetTypeItem,
					ItemID:              itemID,
					ItemName:            itemID,
					FallbackLibraryId:   "lib-a",
					FallbackLibraryName: "媒体库 A",
				}, 10, now)
				task.RefreshAfterAt = now - 1
				if err := db.Db.Create(task).Error; err != nil {
					t.Fatalf("创建旧 hint item 刷新任务失败: %v", err)
				}
			}

			if err := models.ReconcilePendingEmbyRefreshTasks(now); err != nil {
				t.Fatalf("协调 pending 刷新任务失败: %v", err)
			}

			var libraryTasks []models.EmbyLibraryRefreshTask
			if err := db.Db.Where("target_type = ?", models.EmbyLibraryRefreshTargetTypeLibrary).
				Order("library_id ASC").Find(&libraryTasks).Error; err != nil {
				t.Fatalf("查询媒体库刷新任务失败: %v", err)
			}
			libraryIDs := make([]string, 0, len(libraryTasks))
			for i := range libraryTasks {
				libraryIDs = append(libraryIDs, libraryTasks[i].LibraryId)
			}
			if !reflect.DeepEqual(libraryIDs, tt.expectedLibraries) {
				t.Fatalf("媒体库刷新任务=%v，期望 %v", libraryIDs, tt.expectedLibraries)
			}

			var pendingItems int64
			if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
				Where("target_type = ? AND status = ?", models.EmbyLibraryRefreshTargetTypeItem, models.EmbyLibraryRefreshStatusPending).
				Count(&pendingItems).Error; err != nil {
				t.Fatalf("统计 pending item 失败: %v", err)
			}
			if pendingItems != tt.expectedPendingItems {
				t.Fatalf("pending item 数量=%d，期望 %d", pendingItems, tt.expectedPendingItems)
			}

			var libACount int64
			if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
				Where("target_type = ? AND fallback_library_id = ?", models.EmbyLibraryRefreshTargetTypeItem, "lib-a").
				Count(&libACount).Error; err != nil {
				t.Fatalf("统计 lib-a item 失败: %v", err)
			}
			if libACount != tt.expectedLibACount {
				t.Fatalf("lib-a item 数量=%d，期望 %d", libACount, tt.expectedLibACount)
			}
			var libBCount int64
			if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
				Where("target_type = ? AND fallback_library_id = ?", models.EmbyLibraryRefreshTargetTypeItem, "lib-b").
				Count(&libBCount).Error; err != nil {
				t.Fatalf("统计 lib-b item 失败: %v", err)
			}
			if libBCount != tt.expectedLibBCount {
				t.Fatalf("lib-b item 数量=%d，期望 %d", libBCount, tt.expectedLibBCount)
			}
		})
	}
}

func TestReconcilePendingEmbyRefreshTasksResetsHistoricalItemIDsForNewCycle(t *testing.T) {
	tests := []struct {
		name               string
		status             string
		preserveHistorical bool
	}{
		{name: "pending保留当前周期item", status: models.EmbyLibraryRefreshStatusPending, preserveHistorical: true},
		{name: "completed开始新周期", status: models.EmbyLibraryRefreshStatusCompleted},
		{name: "failed开始新周期", status: models.EmbyLibraryRefreshStatusFailed},
		{name: "cancelled开始新周期", status: models.EmbyLibraryRefreshStatusCancelled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupEmbyRefreshTestDB(t)
			now := helpers.NowUnixMilli()
			libraryTask := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影库", []uint{10}, now-100)
			libraryTask.Status = tt.status
			libraryTask.SetItemIds([]string{"historical-item"})
			if err := db.Db.Create(libraryTask).Error; err != nil {
				t.Fatalf("创建已有媒体库刷新任务失败: %v", err)
			}
			expectedItemIDs := make([]string, 0, models.EmbyRefreshItemAggregationThreshold+1)
			for i := range models.EmbyRefreshItemAggregationThreshold {
				itemID := fmt.Sprintf("current-item-%02d", i)
				task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
					TargetType:          models.EmbyRefreshTargetTypeItem,
					ItemID:              itemID,
					ItemName:            itemID,
					FallbackLibraryId:   "lib-movie",
					FallbackLibraryName: "电影库",
				}, 10, now)
				task.RefreshAfterAt = now - 1
				if err := db.Db.Create(task).Error; err != nil {
					t.Fatalf("创建当前周期 item 任务失败: %v", err)
				}
				expectedItemIDs = append(expectedItemIDs, itemID)
			}
			if tt.preserveHistorical {
				expectedItemIDs = append(expectedItemIDs, "historical-item")
			}

			if err := models.ReconcilePendingEmbyRefreshTasks(now); err != nil {
				t.Fatalf("协调 pending 刷新任务失败: %v", err)
			}
			var updated models.EmbyLibraryRefreshTask
			if err := db.Db.First(&updated, libraryTask.ID).Error; err != nil {
				t.Fatalf("查询媒体库刷新任务失败: %v", err)
			}
			if !reflect.DeepEqual(updated.GetItemIds(), expectedItemIDs) {
				t.Fatalf("item_ids=%v，期望 %v", updated.GetItemIds(), expectedItemIDs)
			}
		})
	}
}

func TestReconcilePendingEmbyRefreshTasksKeepsNineItemsAndSharesDebounce(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	maxRefreshAfter := now + 20_000
	for i := range models.EmbyRefreshItemAggregationThreshold - 1 {
		task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
			TargetType:          models.EmbyRefreshTargetTypeItem,
			ItemID:              fmt.Sprintf("item-%02d", i),
			ItemName:            "电影",
			FallbackLibraryId:   "lib-movie",
			FallbackLibraryName: "电影库",
		}, 10, now)
		task.RefreshAfterAt = now + int64(i+1)
		if task.RefreshAfterAt == maxRefreshAfter {
			task.RefreshAfterAt++
		}
		if i == models.EmbyRefreshItemAggregationThreshold-2 {
			task.RefreshAfterAt = maxRefreshAfter
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建 item 刷新任务失败: %v", err)
		}
	}

	if err := models.ReconcilePendingEmbyRefreshTasks(now); err != nil {
		t.Fatalf("协调 pending 刷新任务失败: %v", err)
	}

	var tasks []models.EmbyLibraryRefreshTask
	if err := db.Db.Where("target_type = ?", models.EmbyLibraryRefreshTargetTypeItem).Find(&tasks).Error; err != nil {
		t.Fatalf("查询 item 刷新任务失败: %v", err)
	}
	if len(tasks) != models.EmbyRefreshItemAggregationThreshold-1 {
		t.Fatalf("item 刷新任务数量 = %d，期望 %d", len(tasks), models.EmbyRefreshItemAggregationThreshold-1)
	}
	for _, task := range tasks {
		if task.Status != models.EmbyLibraryRefreshStatusPending || task.RefreshAfterAt != maxRefreshAfter {
			t.Fatalf("item 任务未共享防抖时间: %+v", task)
		}
	}
}

func TestReconcilePendingEmbyRefreshTasksLibraryFallbackAbsorbsItems(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	libraryTask := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影库", []uint{10}, now)
	libraryTask.RefreshAfterAt = now + 30_000
	if err := db.Db.Create(libraryTask).Error; err != nil {
		t.Fatalf("创建媒体库刷新任务失败: %v", err)
	}
	for i := range 3 {
		task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
			TargetType:          models.EmbyRefreshTargetTypeItem,
			ItemID:              fmt.Sprintf("item-%02d", i),
			ItemName:            "电影",
			FallbackLibraryId:   "lib-movie",
			FallbackLibraryName: "电影库",
		}, 10, now)
		task.RefreshAfterAt = now + int64(i+1)
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建 item 刷新任务失败: %v", err)
		}
	}

	if err := models.ReconcilePendingEmbyRefreshTasks(now); err != nil {
		t.Fatalf("协调 pending 刷新任务失败: %v", err)
	}

	var pendingItems int64
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
		Where("target_type = ? AND status = ?", models.EmbyLibraryRefreshTargetTypeItem, models.EmbyLibraryRefreshStatusPending).
		Count(&pendingItems).Error; err != nil {
		t.Fatalf("统计 pending item 任务失败: %v", err)
	}
	if pendingItems != 0 {
		t.Fatalf("已有 library fallback 时仍有 %d 个 pending item 任务", pendingItems)
	}
	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.First(&updated, libraryTask.ID).Error; err != nil {
		t.Fatalf("查询媒体库刷新任务失败: %v", err)
	}
	if updated.RefreshAfterAt != libraryTask.RefreshAfterAt {
		t.Fatalf("library 防抖时间 = %d，期望 %d", updated.RefreshAfterAt, libraryTask.RefreshAfterAt)
	}
}

func TestReconcilePendingEmbyRefreshTasksExcludesUnresolvedItem(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	for i := range models.EmbyRefreshItemAggregationThreshold - 1 {
		task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
			TargetType:          models.EmbyRefreshTargetTypeItem,
			ItemID:              fmt.Sprintf("resolved-%02d", i),
			ItemName:            "电影",
			FallbackLibraryId:   "lib-movie",
			FallbackLibraryName: "电影库",
		}, 10, now)
		task.RefreshAfterAt = now - 1
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建已解析 item 任务失败: %v", err)
		}
	}
	unresolved := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
		TargetType: models.EmbyRefreshTargetTypeItem,
		ItemID:     "unresolved",
		ItemName:   "未知条目",
	}, 10, now)
	unresolved.RefreshAfterAt = now - 1
	if err := db.Db.Create(unresolved).Error; err != nil {
		t.Fatalf("创建 unresolved item 任务失败: %v", err)
	}

	if err := models.ReconcilePendingEmbyRefreshTasks(now); err != nil {
		t.Fatalf("协调 pending 刷新任务失败: %v", err)
	}

	var libraryCount int64
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
		Where("target_type = ?", models.EmbyLibraryRefreshTargetTypeLibrary).
		Count(&libraryCount).Error; err != nil {
		t.Fatalf("统计媒体库任务失败: %v", err)
	}
	if libraryCount != 0 {
		t.Fatalf("unresolved item 不应使 9 个已解析 item 达到阈值，媒体库任务数量=%d", libraryCount)
	}
}

func TestReconcilePendingEmbyRefreshTasksKeepsLibrariesIndependent(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	for i := range models.EmbyRefreshItemAggregationThreshold {
		for _, libraryID := range []string{"lib-a", "lib-b"} {
			task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
				TargetType:          models.EmbyRefreshTargetTypeItem,
				ItemID:              fmt.Sprintf("%s-item-%02d", libraryID, i),
				ItemName:            libraryID,
				FallbackLibraryId:   libraryID,
				FallbackLibraryName: libraryID,
			}, 10, now)
			task.RefreshAfterAt = now - 1
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatalf("创建 item 刷新任务失败: %v", err)
			}
		}
	}

	if err := models.ReconcilePendingEmbyRefreshTasks(now); err != nil {
		t.Fatalf("协调 pending 刷新任务失败: %v", err)
	}
	var libraryTasks []models.EmbyLibraryRefreshTask
	if err := db.Db.Where("target_type = ? AND status = ?", models.EmbyLibraryRefreshTargetTypeLibrary, models.EmbyLibraryRefreshStatusPending).
		Order("library_id ASC").Find(&libraryTasks).Error; err != nil {
		t.Fatalf("查询媒体库刷新任务失败: %v", err)
	}
	if len(libraryTasks) != 2 || libraryTasks[0].LibraryId != "lib-a" || libraryTasks[1].LibraryId != "lib-b" {
		t.Fatalf("媒体库刷新任务 = %+v，期望分别生成 lib-a、lib-b", libraryTasks)
	}
}

func TestReconcilePendingEmbyRefreshTasksDoesNotAbsorbIntoRefreshingLibrary(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	libraryTask := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影库", []uint{10}, now)
	libraryTask.Status = models.EmbyLibraryRefreshStatusRefreshing
	if err := db.Db.Create(libraryTask).Error; err != nil {
		t.Fatalf("创建 refreshing 媒体库任务失败: %v", err)
	}
	for i := range models.EmbyRefreshItemAggregationThreshold {
		task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
			TargetType:          models.EmbyRefreshTargetTypeItem,
			ItemID:              fmt.Sprintf("item-%02d", i),
			ItemName:            "电影",
			FallbackLibraryId:   "lib-movie",
			FallbackLibraryName: "电影库",
		}, 10, now)
		task.RefreshAfterAt = now - 1
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建 item 刷新任务失败: %v", err)
		}
	}

	if err := models.ReconcilePendingEmbyRefreshTasks(now); err != nil {
		t.Fatalf("协调 pending 刷新任务失败: %v", err)
	}

	var pendingItems int64
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
		Where("target_type = ? AND status = ?", models.EmbyLibraryRefreshTargetTypeItem, models.EmbyLibraryRefreshStatusPending).
		Count(&pendingItems).Error; err != nil {
		t.Fatalf("统计 pending item 任务失败: %v", err)
	}
	if pendingItems != models.EmbyRefreshItemAggregationThreshold {
		t.Fatalf("refreshing library 不应吸收新 item，pending item 数量=%d", pendingItems)
	}
}

func TestMarkEmbyRefreshTaskCompletedDoesNotOverwriteRequeuedPendingTask(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, helpers.NowUnixMilli())
	task.Status = models.EmbyLibraryRefreshStatusRefreshing
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建刷新任务失败: %v", err)
	}
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Where("id = ?", task.ID).Updates(map[string]any{
		"status": models.EmbyLibraryRefreshStatusPending,
	}).Error; err != nil {
		t.Fatalf("模拟刷新任务重新排队失败: %v", err)
	}

	if err := models.MarkEmbyRefreshTaskCompleted(task); err != nil {
		t.Fatalf("标记完成失败: %v", err)
	}
	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.First(&updated, task.ID).Error; err != nil {
		t.Fatalf("查询刷新任务失败: %v", err)
	}
	if updated.Status != models.EmbyLibraryRefreshStatusPending {
		t.Fatalf("重新排队任务状态 = %s，期望保持 pending", updated.Status)
	}
}

func TestMarkEmbyRefreshTaskFailedDoesNotOverwriteRequeuedPendingTask(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影", []uint{10}, helpers.NowUnixMilli())
	task.Status = models.EmbyLibraryRefreshStatusRefreshing
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建刷新任务失败: %v", err)
	}
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Where("id = ?", task.ID).Update("status", models.EmbyLibraryRefreshStatusPending).Error; err != nil {
		t.Fatalf("模拟刷新任务重新排队失败: %v", err)
	}

	if err := models.MarkEmbyRefreshTaskFailed(task, "旧请求失败"); err != nil {
		t.Fatalf("标记失败失败: %v", err)
	}
	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.First(&updated, task.ID).Error; err != nil {
		t.Fatalf("查询刷新任务失败: %v", err)
	}
	if updated.Status != models.EmbyLibraryRefreshStatusPending {
		t.Fatalf("重新排队任务状态 = %s，期望保持 pending", updated.Status)
	}
}

func TestUpsertEmbyLibraryRefreshTaskKeepsActiveDeadlineWhenAddingSyncPath(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影库", []uint{10}, now-100)
	task.DeadlineAt = now + 120
	task.SetItemIds([]string{"current-cycle-item"})
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建媒体库刷新任务失败: %v", err)
	}

	if err := models.UpsertEmbyLibraryRefreshTask("lib-movie", "电影库", 11, now); err != nil {
		t.Fatalf("更新媒体库刷新任务失败: %v", err)
	}

	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.First(&updated, task.ID).Error; err != nil {
		t.Fatalf("查询媒体库刷新任务失败: %v", err)
	}
	if updated.DeadlineAt != task.DeadlineAt {
		t.Fatalf("活动周期新增同步目录后 deadline_at=%d，期望保留 %d", updated.DeadlineAt, task.DeadlineAt)
	}
	if !reflect.DeepEqual(updated.GetSyncPathIds(), []uint{10, 11}) {
		t.Fatalf("sync_path_ids=%v，期望 [10 11]", updated.GetSyncPathIds())
	}
	if !reflect.DeepEqual(updated.GetItemIds(), []string{"current-cycle-item"}) {
		t.Fatalf("活动周期 item_ids=%v，期望保留当前周期记录", updated.GetItemIds())
	}
}

func TestUpsertEmbyItemRefreshTaskKeepsActiveDeadlineWhenAddingSyncPath(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	for _, syncPathID := range []uint{10, 11} {
		if err := db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影库", SyncPathId: syncPathID}).Error; err != nil {
			t.Fatalf("创建媒体库关联失败: %v", err)
		}
	}
	target := models.EmbyRefreshTarget{
		TargetType:          models.EmbyRefreshTargetTypeItem,
		ItemID:              "item-1",
		ItemName:            "电影",
		FallbackLibraryId:   "lib-movie",
		FallbackLibraryName: "电影库",
	}
	task := models.NewPendingEmbyItemRefreshTask(target, 10, now-100)
	task.DeadlineAt = now + 120
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建 item 刷新任务失败: %v", err)
	}

	if err := models.UpsertEmbyItemRefreshTask(target, 11, now); err != nil {
		t.Fatalf("更新 item 刷新任务失败: %v", err)
	}

	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.First(&updated, task.ID).Error; err != nil {
		t.Fatalf("查询 item 刷新任务失败: %v", err)
	}
	if updated.DeadlineAt != task.DeadlineAt {
		t.Fatalf("活动周期新增同步目录后 deadline_at=%d，期望保留 %d", updated.DeadlineAt, task.DeadlineAt)
	}
	if !reflect.DeepEqual(updated.GetSyncPathIds(), []uint{10, 11}) {
		t.Fatalf("sync_path_ids=%v，期望 [10 11]", updated.GetSyncPathIds())
	}
}

func TestUpsertEmbyLibraryRefreshTaskStartsNewDeadlineForTerminalStatus(t *testing.T) {
	for _, status := range []string{
		models.EmbyLibraryRefreshStatusCompleted,
		models.EmbyLibraryRefreshStatusFailed,
		models.EmbyLibraryRefreshStatusCancelled,
	} {
		t.Run(status, func(t *testing.T) {
			setupEmbyRefreshTestDB(t)
			now := helpers.NowUnixMilli()
			task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影库", []uint{10}, now-100)
			task.Status = status
			task.DeadlineAt = now + 120
			task.SetItemIds([]string{"historical-item"})
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatalf("创建 terminal 刷新任务失败: %v", err)
			}

			if err := models.UpsertEmbyLibraryRefreshTask("lib-movie", "电影库", 10, now); err != nil {
				t.Fatalf("重新提交刷新任务失败: %v", err)
			}
			var updated models.EmbyLibraryRefreshTask
			if err := db.Db.First(&updated, task.ID).Error; err != nil {
				t.Fatalf("查询刷新任务失败: %v", err)
			}
			if updated.Status != models.EmbyLibraryRefreshStatusPending {
				t.Fatalf("状态=%s，期望 pending", updated.Status)
			}
			if updated.DeadlineAt != now+models.DefaultEmbyRefreshMaxWaitMs {
				t.Fatalf("terminal 任务 deadline_at=%d，期望 %d", updated.DeadlineAt, now+models.DefaultEmbyRefreshMaxWaitMs)
			}
			if len(updated.GetItemIds()) != 0 {
				t.Fatalf("terminal 任务新周期 item_ids=%v，期望清空", updated.GetItemIds())
			}
		})
	}
}

func TestEmbyRefreshAggregationCoversPendingItemsAcrossSubmissions(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	db.Db.Create(&models.EmbyLibrarySyncPath{LibraryId: "lib-movie", LibraryName: "电影库", SyncPathId: 10})
	makeTarget := func(index int) models.EmbyRefreshTarget {
		return models.EmbyRefreshTarget{
			TargetType:          models.EmbyRefreshTargetTypeItem,
			ItemID:              fmt.Sprintf("item-%02d", index),
			ItemName:            "电影",
			FallbackLibraryId:   "lib-movie",
			FallbackLibraryName: "电影库",
		}
	}
	for i := range 6 {
		if err := RequestEmbyRefreshTargets(10, []models.EmbyRefreshTarget{makeTarget(i)}); err != nil {
			t.Fatalf("第一批提交刷新目标失败: %v", err)
		}
	}
	for i := 6; i < 10; i++ {
		if err := RequestEmbyRefreshTargets(10, []models.EmbyRefreshTarget{makeTarget(i)}); err != nil {
			t.Fatalf("第二批提交刷新目标失败: %v", err)
		}
	}

	now := helpers.NowUnixMilli()
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
		Where("target_type = ? AND status = ?", models.EmbyLibraryRefreshTargetTypeItem, models.EmbyLibraryRefreshStatusPending).
		Updates(map[string]any{"refresh_after_at": now - 1}).Error; err != nil {
		t.Fatalf("设置测试防抖时间失败: %v", err)
	}
	if err := models.ReconcilePendingEmbyRefreshTasks(now); err != nil {
		t.Fatalf("协调跨批次刷新任务失败: %v", err)
	}

	var libraryTask models.EmbyLibraryRefreshTask
	if err := db.Db.Where("task_key = ?", models.EmbyLibraryRefreshTaskKey("lib-movie")).First(&libraryTask).Error; err != nil {
		t.Fatalf("跨批次达到阈值后应创建 library 任务: %v", err)
	}
	if libraryTask.TargetType != models.EmbyLibraryRefreshTargetTypeLibrary {
		t.Fatalf("任务类型=%s，期望 library", libraryTask.TargetType)
	}
}

func TestReconcilePendingEmbyRefreshTasksCancelsExpiredLibraryBeforeAggregation(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	libraryTask := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影库", []uint{10}, now-100)
	libraryTask.DeadlineAt = now - 1
	if err := db.Db.Create(libraryTask).Error; err != nil {
		t.Fatalf("创建过期媒体库刷新任务失败: %v", err)
	}
	for i := range 3 {
		itemTask := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
			TargetType:          models.EmbyRefreshTargetTypeItem,
			ItemID:              fmt.Sprintf("item-%d", i),
			FallbackLibraryId:   "lib-movie",
			FallbackLibraryName: "电影库",
		}, 10, now)
		itemTask.RefreshAfterAt = now - 1
		if err := db.Db.Create(itemTask).Error; err != nil {
			t.Fatalf("创建 item 刷新任务失败: %v", err)
		}
	}

	if err := models.ReconcilePendingEmbyRefreshTasks(now); err != nil {
		t.Fatalf("协调 pending 刷新任务失败: %v", err)
	}

	var updatedLibrary models.EmbyLibraryRefreshTask
	if err := db.Db.First(&updatedLibrary, libraryTask.ID).Error; err != nil {
		t.Fatalf("查询过期媒体库刷新任务失败: %v", err)
	}
	if updatedLibrary.Status != models.EmbyLibraryRefreshStatusCancelled {
		t.Fatalf("过期媒体库任务状态=%s，期望 cancelled", updatedLibrary.Status)
	}
	var pendingItems int64
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).
		Where("target_type = ? AND status = ?", models.EmbyLibraryRefreshTargetTypeItem, models.EmbyLibraryRefreshStatusPending).
		Count(&pendingItems).Error; err != nil {
		t.Fatalf("统计 pending item 失败: %v", err)
	}
	if pendingItems != 3 {
		t.Fatalf("pending item 数量=%d，期望 3", pendingItems)
	}
}

func TestUpdatePendingEmbyRefreshTaskCheckResultDoesNotOverwriteChangedTask(t *testing.T) {
	tests := []struct {
		name             string
		checkErr         error
		concurrentStatus string
	}{
		{name: "暂不可执行时丢弃旧检查结果"},
		{name: "检查失败时丢弃旧错误", checkErr: errors.New("旧检查失败")},
		{name: "状态已变为refreshing时丢弃旧检查结果", checkErr: errors.New("旧检查失败"), concurrentStatus: models.EmbyLibraryRefreshStatusRefreshing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupEmbyRefreshTestDB(t)
			now := helpers.NowUnixMilli()
			task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影库", []uint{10}, now-100)
			task.RefreshAfterAt = now - 1
			task.DeadlineAt = now + 100
			task.Error = "旧错误"
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatalf("创建媒体库刷新任务失败: %v", err)
			}
			snapshot := *task

			if tt.concurrentStatus != "" {
				if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Where("id = ?", task.ID).
					Updates(map[string]any{"status": tt.concurrentStatus, "error": ""}).Error; err != nil {
					t.Fatalf("模拟并发状态变化失败: %v", err)
				}
			} else {
				updatedTask := *task
				updatedTask.SetSyncPathIds([]uint{10, 11})
				if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Where("id = ?", task.ID).Updates(map[string]any{
					"last_event_at":      now + 1,
					"refresh_after_at":   now + models.DefaultEmbyRefreshDebounceMs + 1,
					"deadline_at":        now + 200,
					"sync_path_ids_json": updatedTask.SyncPathIdsStr,
					"error":              "",
				}).Error; err != nil {
					t.Fatalf("模拟并发新事件失败: %v", err)
				}
			}

			if err := models.UpdatePendingEmbyRefreshTaskCheckResult(&snapshot, now, tt.checkErr); err != nil {
				t.Fatalf("保存扫描检查结果失败: %v", err)
			}

			var current models.EmbyLibraryRefreshTask
			if err := db.Db.First(&current, task.ID).Error; err != nil {
				t.Fatalf("查询媒体库刷新任务失败: %v", err)
			}
			if tt.concurrentStatus != "" {
				if current.Status != tt.concurrentStatus {
					t.Fatalf("并发状态=%s，期望 %s", current.Status, tt.concurrentStatus)
				}
			} else {
				if current.LastEventAt != now+1 || current.RefreshAfterAt != now+models.DefaultEmbyRefreshDebounceMs+1 || current.DeadlineAt != now+200 {
					t.Fatalf("新事件时间被旧快照覆盖: last_event_at=%d refresh_after_at=%d deadline_at=%d", current.LastEventAt, current.RefreshAfterAt, current.DeadlineAt)
				}
				if !reflect.DeepEqual(current.GetSyncPathIds(), []uint{10, 11}) {
					t.Fatalf("新同步目录被旧快照覆盖: sync_path_ids=%v", current.GetSyncPathIds())
				}
			}
			if current.LastCheckedAt != 0 || current.Error != "" {
				t.Fatalf("旧检查结果不应写入已变化任务: last_checked_at=%d error=%q", current.LastCheckedAt, current.Error)
			}
		})
	}
}

func TestUpdatePendingEmbyRefreshTaskCheckResultUpdatesCurrentTask(t *testing.T) {
	tests := []struct {
		name      string
		checkErr  error
		wantError string
	}{
		{name: "暂不可执行时只记录检查时间", wantError: "原错误"},
		{name: "检查失败时记录错误", checkErr: errors.New("查询下载任务失败"), wantError: "查询下载任务失败"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupEmbyRefreshTestDB(t)
			now := helpers.NowUnixMilli()
			task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影库", []uint{10}, now-100)
			task.RefreshAfterAt = now - 1
			task.Error = "原错误"
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatalf("创建媒体库刷新任务失败: %v", err)
			}

			if err := models.UpdatePendingEmbyRefreshTaskCheckResult(task, now, tt.checkErr); err != nil {
				t.Fatalf("保存扫描检查结果失败: %v", err)
			}

			var current models.EmbyLibraryRefreshTask
			if err := db.Db.First(&current, task.ID).Error; err != nil {
				t.Fatalf("查询媒体库刷新任务失败: %v", err)
			}
			if current.LastCheckedAt != now || current.Error != tt.wantError {
				t.Fatalf("检查结果 last_checked_at=%d error=%q，期望 %d/%q", current.LastCheckedAt, current.Error, now, tt.wantError)
			}
		})
	}
}

func TestMarkEmbyRefreshTaskCancelledDoesNotCancelRenewedDeadline(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影库", []uint{10}, now-100)
	task.RefreshAfterAt = now - 10
	task.DeadlineAt = now - 1
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建已过期刷新任务失败: %v", err)
	}
	snapshot := *task

	newDeadlineAt := now + 120
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Where("id = ?", task.ID).Updates(map[string]any{
		"last_event_at":    now + 1,
		"refresh_after_at": now + models.DefaultEmbyRefreshDebounceMs + 1,
		"deadline_at":      newDeadlineAt,
	}).Error; err != nil {
		t.Fatalf("模拟新事件续期失败: %v", err)
	}

	if err := models.MarkEmbyRefreshTaskCancelled(&snapshot, "等待超过最大时长，取消刷新"); err != nil {
		t.Fatalf("取消旧快照刷新任务失败: %v", err)
	}

	var current models.EmbyLibraryRefreshTask
	if err := db.Db.First(&current, task.ID).Error; err != nil {
		t.Fatalf("查询媒体库刷新任务失败: %v", err)
	}
	if current.Status != models.EmbyLibraryRefreshStatusPending || current.DeadlineAt != newDeadlineAt {
		t.Fatalf("续期任务状态=%s deadline_at=%d，期望 pending/%d", current.Status, current.DeadlineAt, newDeadlineAt)
	}
	if current.LastCheckedAt != 0 || current.Error != "" {
		t.Fatalf("旧取消结果不应写入续期任务: last_checked_at=%d error=%q", current.LastCheckedAt, current.Error)
	}
}

func TestRefreshEmbyLibraryTaskDoesNotClaimExtendedDebounceTask(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("server_url", server.URL).Error; err != nil {
		t.Fatal(err)
	}

	now := helpers.NowUnixMilli()
	task := models.NewPendingEmbyLibraryRefreshTask("lib-movie", "电影库", []uint{10}, now-100)
	task.RefreshAfterAt = now - 1
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建媒体库刷新任务失败: %v", err)
	}
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Where("id = ?", task.ID).
		Update("refresh_after_at", now+30_000).Error; err != nil {
		t.Fatalf("模拟并发事件延长防抖失败: %v", err)
	}

	if err := refreshEmbyLibraryTask(task); err != nil {
		t.Fatalf("领取媒体库刷新任务失败: %v", err)
	}
	var updated models.EmbyLibraryRefreshTask
	if err := db.Db.First(&updated, task.ID).Error; err != nil {
		t.Fatalf("查询媒体库刷新任务失败: %v", err)
	}
	if updated.Status != models.EmbyLibraryRefreshStatusPending {
		t.Fatalf("防抖已延长任务状态=%s，期望保持 pending", updated.Status)
	}
	if requests.Load() != 0 {
		t.Fatalf("防抖已延长任务不应请求 Emby，实际请求=%d", requests.Load())
	}
}

func TestResolveTargetLibraryRemoteNilConfigDoesNotPanic(t *testing.T) {
	target := models.EmbyRefreshTarget{
		MediaServerType: models.MediaServerEmby,
		TargetType:      models.EmbyRefreshTargetTypeItem,
		ItemID:          "item-1",
	}

	if got := ResolveTargetLibraryRemoteContext(t.Context(), target, nil); got.Resolved || len(got.Candidates) != 0 {
		t.Fatalf("显式传入 nil 配置应返回空结果且不 panic，实际：%+v", got)
	}
	if got := resolveEmbyTargetLibraryRemoteUncachedContext(t.Context(), target, nil); got.Resolved || len(got.Candidates) != 0 {
		t.Fatalf("未缓存解析传入 nil 配置应返回空结果且不 panic，实际：%+v", got)
	}
}
