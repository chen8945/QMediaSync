package syncstrm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func setupPipelineConcurrentTestDB(t *testing.T) (*models.Account, *models.SyncPath) {
	t.Helper()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	dbPath := filepath.Join(t.TempDir(), "pipeline-test.db")
	testDB, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{SkipDefaultTransaction: true})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("获取 sql.DB 失败: %v", err)
	}
	// 与生产 SQLite 一致：单写连接池保证多线程并发无 SQLITE_BUSY 竞态。
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	db.Db = testDB
	if err := db.Db.AutoMigrate(
		&models.Account{},
		&models.SyncPath{},
		&models.Sync{},
		&models.SyncFile{},
		&models.DbDownloadTask{},
		&models.DbUploadTask{},
		&models.DirectoryUploadRule{},
		&models.StrmGenerationTask{},
		&models.Settings{},
		&models.MediaServerConfig{},
		&models.EmbyLibrary{},
		&models.EmbyLibrarySyncPath{},
		&models.EmbyLibraryRefreshTask{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	configsettings.SettingsGlobal = &models.Settings{
		FileDetailThreads: 2,
		SettingStrm: models.SettingStrm{
			StrmBaseUrl: "http://qms.local:12333",
			VideoExtArr: []string{".mkv", ".mp4"},
			MetaExtArr:  []string{".nfo"},
			AddPath:     2,
		},
	}
	configsettings.SettingsGlobal.SettingStrm = *configsettings.SettingsGlobal.SettingStrm.EncodeArr()
	if err := db.Db.Create(configsettings.SettingsGlobal).Error; err != nil {
		t.Fatalf("创建测试设置失败: %v", err)
	}
	account := &models.Account{
		SourceType: models.SourceType115,
		Name:       "115-pipeline",
		UserId:     "user-115",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	syncPath := &models.SyncPath{
		AccountId:    account.ID,
		SourceType:   models.SourceType115,
		LocalPath:    t.TempDir(),
		RemotePath:   "/remote",
		BaseCid:      "root-115",
		CustomConfig: true,
		SyncPathStrm: models.SyncPathStrm{
			StrmBaseUrl: "http://qms.local:12333",
			VideoExtArr: []string{".mkv", ".mp4"},
			MetaExtArr:  []string{".nfo"},
			AddPath:     2,
		},
	}
	syncPath.SyncPathStrm = *syncPath.SyncPathStrm.EncodeArr()
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}
	return account, syncPath
}

func TestStrmGenerationPipelineEventDrivenWakeLatency(t *testing.T) {
	account, syncPath := setupPipelineConcurrentTestDB(t)
	service := newTestGenerationService(t, syncPath, account)
	service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) {
		return true, nil
	}
	service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) { return nil, nil }
	done := make(chan struct{}, 1)
	service.processStrmFile = func(syncer *SyncStrm, file *SyncFileCache) error {
		if err := NewStrmWriter().WriteAtomic(file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath), "http://qms.local/115/url/video.mkv?pickcode=p1", file.MTime); err != nil {
			return err
		}
		select {
		case done <- struct{}{}:
		default:
		}
		return nil
	}

	pipeline := NewStrmGenerationPipeline(StrmGenerationPipelineOptions{
		Service:          service,
		WorkerCount:      2,
		FallbackInterval: 30 * time.Second, // 极长保底间隔，验证非轮询即时事件唤醒！
	})
	models.SetStrmGenerationEnqueueHook(pipeline.Notify)
	t.Cleanup(func() {
		models.SetStrmGenerationEnqueueHook(nil)
		pipeline.Stop()
	})
	pipeline.Start(context.Background())

	// 等待调度器进入空闲等待状态。
	time.Sleep(40 * time.Millisecond)

	start := time.Now()
	task, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:     models.StrmGenerationSourceWebhook,
		TaskType:   models.StrmGenerationTaskTypeFile,
		SyncPathId: syncPath.ID,
		AccountId:  account.ID,
		FileId:     "wake-file-1",
		ParentId:   "root-115",
		PickCode:   "wake-pick-1",
		Path:       "/remote",
		FileName:   "wake.mkv",
		FileSize:   1024,
		Mtime:      1700000001,
		Sha1:       "sha-wake",
	})
	if err != nil {
		t.Fatalf("入队失败: %v", err)
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("事件驱动管道未及时唤醒（疑似退化为长轮询）")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("唤醒延迟过高：%v", elapsed)
	}

	// 等待状态落库完成。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		saved, _ := models.GetStrmGenerationTaskByID(task.ID)
		if saved != nil && saved.Status == models.StrmGenerationStatusCompleted {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("任务未在预期时间内转为 completed")
}

func TestStrmGenerationPipelineBoundedConcurrency(t *testing.T) {
	account, baseSyncPath := setupPipelineConcurrentTestDB(t)
	const workers = 3
	// 使用 3 个互不重叠的 SyncPath，验证多 worker 在遵循单 SyncPath 范围锁的前提下并发执行且严格受 workers 上界约束。
	syncPaths := make([]*models.SyncPath, 0, workers)
	syncPaths = append(syncPaths, baseSyncPath)
	for i := 1; i < workers; i++ {
		sp := &models.SyncPath{
			AccountId:    account.ID,
			SourceType:   models.SourceType115,
			BaseCid:      fmt.Sprintf("root-115-%d", i),
			RemotePath:   fmt.Sprintf("/remote-%d", i),
			LocalPath:    t.TempDir(),
			StrmBaseUrl:  "http://qms.local",
			AddPath:      2,
			VideoExt:     `[".mkv",".mp4"]`,
			MetaExt:      `[".nfo",".srt"]`,
			VideoExtArr:  []string{".mkv", ".mp4"},
			MetaExtArr:   []string{".nfo", ".srt"},
			MinVideoSize: 1,
		}
		if err := db.Db.Create(sp).Error; err != nil {
			t.Fatalf("创建并发 SyncPath %d 失败: %v", i, err)
		}
		syncPaths = append(syncPaths, sp)
	}

	service := NewStrmGenerationService()
	service.buildSyncer = func(sp *models.SyncPath, acc *models.Account, cfg *SyncStrmConfig) (*SyncStrm, error) {
		return &SyncStrm{
			Account:      acc,
			SyncPathId:   sp.ID,
			SourcePath:   sp.RemotePath,
			SourcePathId: sp.BaseCid,
			TargetPath:   sp.LocalPath,
			Config: SyncStrmConfig{
				StrmBaseUrl:     sp.StrmBaseUrl,
				StrmUrlNeedPath: sp.AddPath,
				VideoExt:        sp.VideoExtArr,
				MetaExt:         sp.MetaExtArr,
			},
			SyncDriver: &fakeDirectoryScanDriver{},
		}, nil
	}
	service.acquireRefreshSubmission = func(context.Context) (func(), error) {
		return func() {}, nil
	}
	service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) {
		return true, nil
	}
	service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) { return nil, nil }

	var inFlight, maxObserved, completed atomic.Int32
	gate := make(chan struct{})
	var gateOnce sync.Once
	allDone := make(chan struct{})

	const totalTasks = 6
	service.processStrmFile = func(syncer *SyncStrm, file *SyncFileCache) error {
		cur := inFlight.Add(1)
		for {
			prev := maxObserved.Load()
			if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
				break
			}
		}
		if cur >= workers {
			gateOnce.Do(func() { close(gate) })
		}
		select {
		case <-gate:
		case <-time.After(500 * time.Millisecond):
		}
		time.Sleep(20 * time.Millisecond)
		inFlight.Add(-1)
		err := NewStrmWriter().WriteAtomic(file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath), "http://qms.local/video", file.MTime)
		if completed.Add(1) == totalTasks {
			close(allDone)
		}
		return err
	}

	for i := range totalTasks {
		sp := syncPaths[i%len(syncPaths)]
		if _, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
			Source:     models.StrmGenerationSourceWebhook,
			TaskType:   models.StrmGenerationTaskTypeFile,
			SyncPathId: sp.ID,
			AccountId:  account.ID,
			FileId:     fmt.Sprintf("conc-file-%d", i),
			ParentId:   sp.BaseCid,
			PickCode:   fmt.Sprintf("conc-pick-%d", i),
			Path:       sp.RemotePath,
			FileName:   fmt.Sprintf("movie-%d.mkv", i),
			FileSize:   2048,
			Mtime:      1700000100 + int64(i),
			Sha1:       fmt.Sprintf("sha-%d", i),
		}); err != nil {
			t.Fatalf("入队任务 %d 失败: %v", i, err)
		}
	}

	pipeline := NewStrmGenerationPipeline(StrmGenerationPipelineOptions{
		Service:          service,
		WorkerCount:      workers,
		FallbackInterval: 5 * time.Second,
	})
	t.Cleanup(pipeline.Stop)
	pipeline.Start(context.Background())

	select {
	case <-allDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("并发任务未完成，completed=%d", completed.Load())
	}

	peak := maxObserved.Load()
	if peak < 2 || peak > workers {
		t.Fatalf("峰值并发 = %d，期望处于 [2, %d]", peak, workers)
	}
	pipeline.Stop()
	if pipeline.ActiveTaskCount() != 0 {
		t.Fatalf("Stop 后仍有残留活跃任务：%d", pipeline.ActiveTaskCount())
	}
}

func TestStrmGenerationPipelineLiveRunningTaskCancellation(t *testing.T) {
	account, syncPath := setupPipelineConcurrentTestDB(t)
	service := newTestGenerationService(t, syncPath, account)

	entered := make(chan struct{})
	cancelledObserved := make(chan struct{})
	service.resolveStrmOwner = func(ctx context.Context, _ *SyncStrm, _ *SyncFileCache, _ *generationDirectory) (bool, error) {
		close(entered)
		<-ctx.Done()
		close(cancelledObserved)
		return false, ctx.Err()
	}

	task, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:     models.StrmGenerationSourceWebhook,
		TaskType:   models.StrmGenerationTaskTypeFile,
		SyncPathId: syncPath.ID,
		AccountId:  account.ID,
		FileId:     "cancel-live-1",
		ParentId:   "root-115",
		PickCode:   "cancel-pick-1",
		Path:       "/remote",
		FileName:   "cancel.mkv",
		FileSize:   2048,
		Mtime:      1700000200,
		Sha1:       "sha-cancel",
	})
	if err != nil {
		t.Fatalf("入队失败: %v", err)
	}

	pipeline := NewStrmGenerationPipeline(StrmGenerationPipelineOptions{
		Service:          service,
		WorkerCount:      2,
		FallbackInterval: 5 * time.Second,
	})
	t.Cleanup(pipeline.Stop)
	pipeline.Start(context.Background())

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("任务未进入运行态")
	}

	cancelledTask, cancelledIDs, already, err := pipeline.CancelTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("CancelTask 失败: %v", err)
	}
	if already || cancelledTask.Status != models.StrmGenerationStatusCancelled || len(cancelledIDs) != 1 || cancelledIDs[0] != task.ID {
		t.Fatalf("CancelTask 返回异常: task=%+v ids=%v already=%v", cancelledTask, cancelledIDs, already)
	}

	select {
	case <-cancelledObserved:
	case <-time.After(2 * time.Second):
		t.Fatal("在途运行任务的 context 未被即时取消")
	}

	pipeline.Stop()

	saved, err := models.GetStrmGenerationTaskByID(task.ID)
	if err != nil {
		t.Fatalf("重新读取任务失败: %v", err)
	}
	if saved.Status != models.StrmGenerationStatusCancelled {
		t.Fatalf("取消后的任务状态被改写为 %s，期望保持 cancelled", saved.Status)
	}
}

func TestUnboundStrmGenerationWritesZeroSyncFilesAndTriggersRefresh(t *testing.T) {
	account, _ := setupPipelineConcurrentTestDB(t)
	localStrmRoot := t.TempDir()
	monitorDir := t.TempDir()

	// 创建独立（未绑定 sync_path_id = NULL）目录监控规则。
	rule := &models.DirectoryUploadRule{
		SyncPathId:          nil,
		AccountId:           account.ID,
		Name:                "独立监控规则",
		SourceType:          models.SourceType115,
		Enabled:             true,
		MonitorPath:         monitorDir,
		RemoteRootPath:      "/unbound_media",
		RemoteRootId:        "unbound-root",
		StrmEnabled:         true,
		LocalStrmPath:       localStrmRoot,
		CustomStrmConfig:    true,
		StrmBaseURL:         "http://qms.local:12333",
		StrmUrlPathMode:     2,
		VideoExtsJSON:       `[".mkv",".mp4"]`,
		RefreshMediaServers: true,
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatalf("创建独立目录监控规则失败: %v", err)
	}

	service := NewStrmGenerationService()
	var refreshSyncPathID uint = 999
	var refreshCount int
	service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		if sf.SyncPathId != 0 {
			t.Errorf("未绑定刷新解析收到非 0 SyncPathId=%d", sf.SyncPathId)
		}
		if !strings.HasSuffix(sf.LocalFilePath, "/unbound_media/Season 1/Episode 01.strm") {
			t.Errorf("未绑定刷新解析路径异常：%q", sf.LocalFilePath)
		}
		return []models.EmbyRefreshTarget{
			{
				MediaServerType:   models.MediaServerEmby,
				ServerID:          "srv-unbound",
				TargetType:        models.EmbyRefreshTargetTypeLibrary,
				SyncPathID:        0,
				FallbackLibraryId: "lib-unbound",
			},
		}, nil
	}
	service.requestEmbyRefreshTargets = func(syncPathID uint, targets []models.EmbyRefreshTarget) error {
		refreshSyncPathID = syncPathID
		refreshCount += len(targets)
		return nil
	}
	service.acquireRefreshSubmission = func(context.Context) (func(), error) { return func() {}, nil }

	// 1. 经 EnqueueDirectoryUploadStrmTask + StrmGenerationPipeline 执行未绑定任务。
	task, err := EnqueueDirectoryUploadStrmTask(context.Background(), DirectoryUploadStrmEnqueueRequest{
		SyncPathID:            0,
		DirectoryUploadRuleID: models.UintPtr(rule.ID),
		AccountID:             account.ID,
		RefreshMediaServers:   true,
		FileID:                "ub-file-1",
		ParentID:              "ub-parent-1",
		PickCode:              "ub-pick-1",
		Path:                  "/unbound_media/Season 1",
		FileName:              "Episode 01.mkv",
		FileSize:              10240,
		Sha1:                  "sha-ub-1",
		Mtime:                 1700000300,
	})
	if err != nil {
		t.Fatalf("入队独立目录监控 STRM 任务失败: %v", err)
	}

	pipeline := NewStrmGenerationPipeline(StrmGenerationPipelineOptions{
		Service:          service,
		WorkerCount:      2,
		FallbackInterval: 5 * time.Second,
	})
	t.Cleanup(pipeline.Stop)
	pipeline.Start(context.Background())

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		saved, _ := models.GetStrmGenerationTaskByID(task.ID)
		if saved != nil && saved.Status == models.StrmGenerationStatusCompleted {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	pipeline.Stop()

	saved, err := models.GetStrmGenerationTaskByID(task.ID)
	if err != nil || saved.Status != models.StrmGenerationStatusCompleted {
		t.Fatalf("未绑定任务未完成: task=%+v err=%v", saved, err)
	}

	expectedStrm := filepath.Join(localStrmRoot, "unbound_media", "Season 1", "Episode 01.strm")
	data, err := os.ReadFile(expectedStrm)
	if err != nil {
		t.Fatalf("未绑定 STRM 文件未生成: %v", err)
	}
	if !strings.Contains(string(data), "pickcode=ub-pick-1") || !strings.Contains(string(data), "path=Episode%2001.mkv") {
		t.Fatalf("未绑定 STRM 内容异常: %q", string(data))
	}

	// Lock #12 硬不变量：sync_files 表中绝不允许出现任何 sync_path_id = 0 行！
	var syncFileCount int64
	if err := db.Db.Model(&models.SyncFile{}).Where("sync_path_id = 0").Count(&syncFileCount).Error; err != nil {
		t.Fatalf("查询 sync_files 失败: %v", err)
	}
	if syncFileCount != 0 {
		t.Fatalf("违反 Lock #12：未绑定 STRM 生成向 sync_files 写入了 %d 行 sync_path_id=0 记录", syncFileCount)
	}
	if refreshSyncPathID != 0 || refreshCount != 1 {
		t.Fatalf("未绑定刷新未触发：syncPathID=%d count=%d", refreshSyncPathID, refreshCount)
	}

	// 2. 直接调用 GenerateDirect（未绑定模式）同样 0 sync_files 写入且通过 RefreshCollector 刷新。
	directRes, err := service.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SyncPathID:          0,
		SourceType:          models.SourceType115,
		Account:             account,
		RemoteRootPath:      "/unbound_media",
		LocalRootPath:       localStrmRoot,
		Config:              &SyncStrmConfig{StrmBaseUrl: "http://qms.local:12333", StrmUrlNeedPath: 2, VideoExt: []string{".mkv"}},
		RefreshMediaServers: true,
		File: &SyncFileCache{
			FileId:   "ub-direct-2",
			ParentId: "ub-parent-1",
			PickCode: "ub-pick-2",
			Path:     "/unbound_media/Season 1",
			FileName: "Episode 01.mkv", // 覆盖更新验证
			FileSize: 20480,
			MTime:    1700000400,
			IsVideo:  true,
		},
	})
	if err != nil {
		t.Fatalf("GenerateDirect(unbound) failed: %v", err)
	}
	if !directRes.Changed || directRes.SyncFile != nil {
		t.Fatalf("GenerateDirect(unbound) result = %+v，期望 Changed=true 且 SyncFile=nil", directRes)
	}
	if err := db.Db.Model(&models.SyncFile{}).Where("sync_path_id = 0").Count(&syncFileCount).Error; err != nil {
		t.Fatal(err)
	}
	if syncFileCount != 0 {
		t.Fatalf("GenerateDirect(unbound) 写入了 sync_files(sync_path_id=0): %d", syncFileCount)
	}
}

func TestGenerateDirectBoundReplacesScrapeEngineDWithoutTempSyncRecord(t *testing.T) {
	account, syncPath := setupPipelineConcurrentTestDB(t)
	service := NewStrmGenerationService()
	var refreshedSyncPath uint
	service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		return []models.EmbyRefreshTarget{
			{MediaServerType: models.MediaServerEmby, ServerID: "srv-1", TargetType: models.EmbyRefreshTargetTypeLibrary, SyncPathID: sf.SyncPathId, FallbackLibraryId: "lib-1"},
		}, nil
	}
	service.requestEmbyRefreshTargets = func(syncPathID uint, targets []models.EmbyRefreshTarget) error {
		refreshedSyncPath = syncPathID
		return nil
	}

	res, err := service.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SyncPathID:          syncPath.ID,
		RefreshMediaServers: true,
		File: &SyncFileCache{
			FileId:   "scrape-file-1",
			ParentId: "root-115",
			PickCode: "scrape-pick-1",
			Path:     "/remote/Movies",
			FileName: "Interstellar.mkv",
			FileSize: 1024 * 1024,
			MTime:    1700000500,
			IsVideo:  true,
		},
	})
	if err != nil {
		t.Fatalf("GenerateDirect(bound) failed: %v", err)
	}
	if !res.Changed || res.SyncFile == nil || res.SyncFile.SyncPathId != syncPath.ID {
		t.Fatalf("GenerateDirect(bound) unexpected result: %+v", res)
	}
	if refreshedSyncPath != syncPath.ID {
		t.Fatalf("expected refresh for syncPath=%d got %d", syncPath.ID, refreshedSyncPath)
	}
	// 不得像旧 Engine D 那样创建临时 syncs 表行。
	var syncCount int64
	if err := db.Db.Model(&models.Sync{}).Count(&syncCount).Error; err != nil {
		t.Fatal(err)
	}
	if syncCount != 0 {
		t.Fatalf("GenerateDirect 不应创建临时 syncs 记录，got=%d", syncCount)
	}

	// 验证二次调用更新 pickcode 时能正确覆写已有 .strm（修复旧 Engine D SourceType 为空导致不更新 Bug）。
	res2, err := service.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SyncPathID:          syncPath.ID,
		RefreshMediaServers: false,
		File: &SyncFileCache{
			FileId:   "scrape-file-1",
			ParentId: "root-115",
			PickCode: "scrape-pick-2",
			Path:     "/remote/Movies",
			FileName: "Interstellar.mkv",
			FileSize: 1024 * 1024,
			MTime:    1700000600,
			IsVideo:  true,
		},
	})
	if err != nil || !res2.Changed {
		t.Fatalf("二次更新 pickcode 应重写 STRM: res=%+v err=%v", res2, err)
	}
	raw, err := os.ReadFile(res2.LocalStrmPath)
	if err != nil || !strings.Contains(string(raw), "pickcode=scrape-pick-2") {
		t.Fatalf("更新后 STRM 内容=%q err=%v", string(raw), err)
	}
	_ = account
}

func TestStrmGenerationFileDeleteRemovesStrmAndSyncFile(t *testing.T) {
	account, syncPath := setupPipelineConcurrentTestDB(t)
	service := NewStrmGenerationService()
	var refreshed bool
	service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		return []models.EmbyRefreshTarget{
			{MediaServerType: models.MediaServerEmby, ServerID: "srv-del", TargetType: models.EmbyRefreshTargetTypeLibrary, SyncPathID: sf.SyncPathId, FallbackLibraryId: "lib-1"},
		}, nil
	}
	service.requestEmbyRefreshTargets = func(syncPathID uint, targets []models.EmbyRefreshTarget) error {
		refreshed = syncPathID == syncPath.ID && len(targets) == 1
		return nil
	}
	service.acquireRefreshSubmission = func(context.Context) (func(), error) { return func() {}, nil }

	strmPath := filepath.ToSlash(filepath.Join(syncPath.LocalPath, "remote", "delete_me.strm"))
	if err := NewStrmWriter().WriteAtomic(strmPath, "http://qms.local/115/url/video.mkv?pickcode=del1", 1700000700); err != nil {
		t.Fatal(err)
	}
	row := &models.SyncFile{
		AccountId:      account.ID,
		SyncPathId:     syncPath.ID,
		SourceType:     models.SourceType115,
		FileId:         "del-file-1",
		V115PickCode:   "del1",
		RemoteObjectId: "del-file-1",
		RemoteDirPath:  "/remote",
		FileName:       "delete_me.mkv",
		LocalFilePath:  strmPath,
		IsVideo:        true,
	}
	if err := db.Db.Create(row).Error; err != nil {
		t.Fatal(err)
	}

	res, err := service.Generate(context.Background(), StrmGenerationInput{
		Task: &models.StrmGenerationTask{
			Source:      models.StrmGenerationSourceWebhook,
			TaskType:    models.StrmGenerationTaskTypeFileDelete,
			SyncPathId:  syncPath.ID,
			AccountId:   account.ID,
			FileId:      "del-file-1",
			Path:        "/remote",
			FileName:    "delete_me.mkv",
			RefreshEmby: true,
		},
	})
	if err != nil {
		t.Fatalf("file_delete failed: %v", err)
	}
	if !res.Changed || !refreshed {
		t.Fatalf("file_delete expected changed=true refreshed=true, got changed=%v refreshed=%v", res.Changed, refreshed)
	}
	if _, err := os.Stat(strmPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("STRM 文件应已删除，stat err=%v", err)
	}
	var remain int64
	if err := db.Db.Model(&models.SyncFile{}).Where("id = ?", row.ID).Count(&remain).Error; err != nil {
		t.Fatal(err)
	}
	if remain != 0 {
		t.Fatalf("绑定 SyncFile 记录应已删除，remain=%d", remain)
	}
}

func TestDeleteUnboundGeneratedFileRefreshFailureFinalizesAndGuardsScopeAndLock(t *testing.T) {
	account, _ := setupPipelineConcurrentTestDB(t)
	localStrmRoot := t.TempDir()
	rule := &models.DirectoryUploadRule{
		SyncPathId:          nil,
		AccountId:           account.ID,
		Name:                "未绑定删除测试规则",
		SourceType:          models.SourceType115,
		Enabled:             true,
		MonitorPath:         t.TempDir(),
		RemoteRootPath:      "/unbound_del",
		StrmEnabled:         true,
		LocalStrmPath:       localStrmRoot,
		RefreshMediaServers: true,
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatal(err)
	}

	service := NewStrmGenerationService()
	service.acquireRefreshSubmission = func(context.Context) (func(), error) { return func() {}, nil }

	// 1. 远端根越界与路径穿越均必须被拒绝。
	for _, badTask := range []*models.StrmGenerationTask{
		{
			TaskType:              models.StrmGenerationTaskTypeFileDelete,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			AccountId:             account.ID,
			Path:                  "/other_root",
			FileName:              "escape.mkv",
		},
		{
			TaskType:              models.StrmGenerationTaskTypeFileDelete,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			AccountId:             account.ID,
			Path:                  "/unbound_del",
			FileName:              "../other_root/escape.mkv",
		},
	} {
		if _, err := service.deleteUnboundGeneratedFile(context.Background(), badTask); err == nil {
			t.Fatalf("越界未绑定删除任务必须被拒绝: %+v", badTask)
		}
	}

	// 2. 正常删除时释放目标锁后再做媒体库刷新，且刷新失败转入 finalizing 可重试恢复。
	resolver := NewStrmPathResolver(models.SourceType115, rule.RemoteRootPath, localStrmRoot, nil)
	targetLocal, _ := resolver.ResolveLocalPath("/unbound_del/Show", "ep01.mkv", true, nil, "")
	if err := NewStrmWriter().WriteAtomic(targetLocal, "http://qms.local/115/url/video.mkv?pickcode=ubdel", 1700000800); err != nil {
		t.Fatal(err)
	}

	var lockReleasedBeforeResolve, lockReleasedBeforeSubmit bool
	var submitAttempts atomic.Int32
	service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		if unlock, ok := defaultStrmTargetLockTable.TryLock(targetLocal); ok {
			lockReleasedBeforeResolve = true
			unlock()
		}
		return []models.EmbyRefreshTarget{{
			MediaServerType:   models.MediaServerEmby,
			ServerID:          "srv-ub-del",
			TargetType:        models.EmbyRefreshTargetTypeLibrary,
			SyncPathID:        0,
			FallbackLibraryId: "lib-ub-del",
		}}, nil
	}
	service.requestEmbyRefreshTargets = func(syncPathID uint, targets []models.EmbyRefreshTarget) error {
		if unlock, ok := defaultStrmTargetLockTable.TryLock(targetLocal); ok {
			lockReleasedBeforeSubmit = true
			unlock()
		}
		if submitAttempts.Add(1) == 1 {
			return errors.New("emby temporarily down")
		}
		return nil
	}

	delTask, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:                models.StrmGenerationSourceWebhook,
		TaskType:              models.StrmGenerationTaskTypeFileDelete,
		SyncPathId:            0,
		DirectoryUploadRuleId: models.UintPtr(rule.ID),
		AccountId:             account.ID,
		Path:                  "/unbound_del/Show",
		FileName:              "ep01.mkv",
		RefreshEmby:           true,
		Status:                models.StrmGenerationStatusPending,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 第一次执行：文件已删除，刷新失败 -> 必须转为 finalizing（不可卡死在 running）。
	if _, err := ProcessPendingStrmGenerationTasks(context.Background(), service, 5); err == nil {
		t.Fatal("首次刷新失败应返回错误")
	}
	if !lockReleasedBeforeResolve || !lockReleasedBeforeSubmit {
		t.Fatalf("目标锁未在媒体库刷新 I/O 前释放: resolve=%v submit=%v", lockReleasedBeforeResolve, lockReleasedBeforeSubmit)
	}
	if _, err := os.Stat(targetLocal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("未绑定 STRM 文件应已删除，stat err=%v", err)
	}
	afterFirst, err := models.GetStrmGenerationTaskByID(delTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterFirst.Status != models.StrmGenerationStatusFinalizing || len(afterFirst.GetRefreshTargets()) != 1 || afterFirst.ChangedItems != 1 {
		t.Fatalf("刷新失败后任务应进入 finalizing 并保留目标与 changed_items: %+v", afterFirst)
	}

	// 清除退避时间后重试，应完成刷新并转为 completed + RefreshSubmitted=true。
	if err := db.Db.Model(afterFirst).Update("last_retried_at", 0).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := ProcessPendingStrmGenerationTasks(context.Background(), service, 5); err != nil {
		t.Fatalf("重试收尾失败: %v", err)
	}
	afterRetry, err := models.GetStrmGenerationTaskByID(delTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterRetry.Status != models.StrmGenerationStatusCompleted || !afterRetry.RefreshSubmitted || afterRetry.ChangedItems != 1 {
		t.Fatalf("重试完成后状态异常: %+v", afterRetry)
	}
}

func TestBatchCancelChildTaskConvergesParentAndSubmitsRefresh(t *testing.T) {
	account, syncPath := setupPipelineConcurrentTestDB(t)
	service := newTestGenerationService(t, syncPath, account)
	service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) {
		return true, nil
	}
	service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		return []models.EmbyRefreshTarget{{
			MediaServerType:   models.MediaServerEmby,
			ServerID:          "srv-batch",
			TargetType:        models.EmbyRefreshTargetTypeItem,
			ItemID:            "item-" + sf.FileId,
			SyncPathID:        sf.SyncPathId,
			FallbackLibraryId: "lib-batch",
		}}, nil
	}
	var submittedMu sync.Mutex
	var submitted []models.EmbyRefreshTarget
	service.requestEmbyRefreshTargets = func(_ uint, targets []models.EmbyRefreshTarget) error {
		submittedMu.Lock()
		submitted = append(submitted, targets...)
		submittedMu.Unlock()
		return nil
	}
	service.processStrmFile = func(syncer *SyncStrm, file *SyncFileCache) error {
		return NewStrmWriter().WriteAtomic(file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath), "http://qms.local/115/url/video.mkv?pickcode="+file.PickCode, file.MTime)
	}

	// 场景 A：3 文件批次 -> 先取消子项 #1 -> 执行子项 #2 & #3 -> 父任务收敛为 completed 并提交 #2 & #3 刷新。
	parent, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:      models.StrmGenerationSourceWebhook,
		TaskType:    models.StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  syncPath.ID,
		AccountId:   account.ID,
		RefreshEmby: true,
		TotalItems:  3,
		Status:      models.StrmGenerationStatusWaitingChildren,
		RequestHash: "batch-cancel-e2e:1",
	})
	if err != nil {
		t.Fatal(err)
	}
	var children []*models.StrmGenerationTask
	for i := range 3 {
		child, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
			Source:       models.StrmGenerationSourceWebhook,
			TaskType:     models.StrmGenerationTaskTypeFile,
			ParentTaskId: parent.ID,
			SyncPathId:   syncPath.ID,
			AccountId:    account.ID,
			RefreshEmby:  true,
			FileId:       fmt.Sprintf("bc-f-%d", i+1),
			ParentId:     "root-115",
			PickCode:     fmt.Sprintf("bc-p-%d", i+1),
			Path:         "/remote",
			FileName:     fmt.Sprintf("ep%d.mkv", i+1),
			FileSize:     4096,
			Sha1:         fmt.Sprintf("sha-%d", i+1),
			Mtime:        1700002000 + int64(i),
			Status:       models.StrmGenerationStatusPending,
			RequestHash:  fmt.Sprintf("batch-cancel-e2e:c-%d", i+1),
		})
		if err != nil {
			t.Fatal(err)
		}
		children = append(children, child)
	}

	pipeline := NewStrmGenerationPipeline(StrmGenerationPipelineOptions{
		Service:          service,
		WorkerCount:      2,
		FallbackInterval: 5 * time.Second,
	})
	t.Cleanup(pipeline.Stop)

	if _, _, _, err := pipeline.CancelTask(context.Background(), children[0].ID); err != nil {
		t.Fatalf("取消子项 #1 失败: %v", err)
	}
	if _, err := ProcessPendingStrmGenerationTasks(context.Background(), service, 10); err != nil {
		t.Fatalf("执行剩余子项 #2/#3 失败: %v", err)
	}

	gotParent, err := models.GetStrmGenerationTaskByID(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotParent.Status != models.StrmGenerationStatusCompleted || !gotParent.RefreshSubmitted || gotParent.AcceptedItems != 2 || gotParent.SkippedItems != 1 || gotParent.ChangedItems != 2 {
		t.Fatalf("父任务未收敛或未提交刷新: %+v", gotParent)
	}
	submittedMu.Lock()
	gotCount := len(submitted)
	submittedMu.Unlock()
	if gotCount != 2 {
		t.Fatalf("刷新目标数 = %d，期望仅包含 #2 与 #3 共 2 个: %+v", gotCount, submitted)
	}

	// 场景 B：先完成子项 #2 & #3，最后取消仍 pending 的子项 #1 -> CancelTask 触发父任务收敛并立即提交刷新。
	submittedMu.Lock()
	submitted = nil
	submittedMu.Unlock()

	parent2, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:      models.StrmGenerationSourceWebhook,
		TaskType:    models.StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  syncPath.ID,
		AccountId:   account.ID,
		RefreshEmby: true,
		TotalItems:  2,
		Status:      models.StrmGenerationStatusWaitingChildren,
		RequestHash: "batch-cancel-e2e:2",
	})
	if err != nil {
		t.Fatal(err)
	}
	cDone, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:       models.StrmGenerationSourceWebhook,
		TaskType:     models.StrmGenerationTaskTypeFile,
		ParentTaskId: parent2.ID,
		SyncPathId:   syncPath.ID,
		AccountId:    account.ID,
		RefreshEmby:  true,
		FileId:       "bc2-done",
		ParentId:     "root-115",
		PickCode:     "bc2-p-done",
		Path:         "/remote",
		FileName:     "done.mkv",
		FileSize:     4096,
		Sha1:         "sha-done",
		Mtime:        1700003000,
		Status:       models.StrmGenerationStatusPending,
		RequestHash:  "batch-cancel-e2e:2:done",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ProcessPendingStrmGenerationTasks(context.Background(), service, 1); err != nil {
		t.Fatal(err)
	}
	cLastCancel, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:       models.StrmGenerationSourceWebhook,
		TaskType:     models.StrmGenerationTaskTypeFile,
		ParentTaskId: parent2.ID,
		SyncPathId:   syncPath.ID,
		AccountId:    account.ID,
		RefreshEmby:  true,
		FileId:       "bc2-cancel",
		ParentId:     "root-115",
		PickCode:     "bc2-p-cancel",
		Path:         "/remote",
		FileName:     "cancel_last.mkv",
		FileSize:     4096,
		Sha1:         "sha-cancel-last",
		Mtime:        1700003001,
		Status:       models.StrmGenerationStatusPending,
		RequestHash:  "batch-cancel-e2e:2:cancel",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := pipeline.CancelTask(context.Background(), cLastCancel.ID); err != nil {
		t.Fatalf("取消最后一个子项失败: %v", err)
	}
	gotParent2, err := models.GetStrmGenerationTaskByID(parent2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotParent2.Status != models.StrmGenerationStatusCompleted || !gotParent2.RefreshSubmitted {
		t.Fatalf("最后取消子项后父任务未收敛并提交刷新: %+v", gotParent2)
	}
	_ = cDone
}

func TestBoundDirectoryUploadRuleHonorsRefreshMediaServersFalse(t *testing.T) {
	account, syncPath := setupPipelineConcurrentTestDB(t)
	rule := &models.DirectoryUploadRule{
		SyncPathId:          models.UintPtr(syncPath.ID),
		AccountId:           account.ID,
		Name:                "绑定规则关闭刷新",
		SourceType:          models.SourceType115,
		Enabled:             true,
		MonitorPath:         t.TempDir(),
		RemoteRootPath:      syncPath.RemotePath,
		StrmEnabled:         true,
		RefreshMediaServers: false,
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatal(err)
	}

	service := newTestGenerationService(t, syncPath, account)
	service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) {
		return true, nil
	}
	var resolveCalls, submitCalls int
	service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		resolveCalls++
		return []models.EmbyRefreshTarget{{
			MediaServerType:   models.MediaServerEmby,
			ServerID:          "srv-bound",
			TargetType:        models.EmbyRefreshTargetTypeLibrary,
			SyncPathID:        sf.SyncPathId,
			FallbackLibraryId: "lib-bound",
		}}, nil
	}
	service.requestEmbyRefreshTargets = func(uint, []models.EmbyRefreshTarget) error {
		submitCalls++
		return nil
	}
	service.processStrmFile = func(syncer *SyncStrm, file *SyncFileCache) error {
		return NewStrmWriter().WriteAtomic(file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath), "http://qms.local/115/url/video.mkv?pickcode="+file.PickCode, file.MTime)
	}

	// refresh_media_servers = false -> 绝不解析也不提交媒体库刷新！
	resOff, err := service.Generate(context.Background(), StrmGenerationInput{
		Task: &models.StrmGenerationTask{
			Source:                models.StrmGenerationSourceUploadCompleted,
			TaskType:              models.StrmGenerationTaskTypeFile,
			SyncPathId:            syncPath.ID,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			AccountId:             account.ID,
			RefreshEmby:           false,
			FileId:                "rule-off-1",
			ParentId:              "root-115",
			PickCode:              "pick-off-1",
			Path:                  "/remote",
			FileName:              "bound_no_refresh.mkv",
			FileSize:              4096,
			Sha1:                  "sha-off-1",
			Mtime:                 1700004000,
		},
	})
	if err != nil || !resOff.Changed {
		t.Fatalf("bound rule (refresh=false) generate failed: res=%+v err=%v", resOff, err)
	}
	if resolveCalls != 0 || submitCalls != 0 {
		t.Fatalf("绑定规则 refresh_media_servers=false 必须 0 次刷新，got resolve=%d submit=%d", resolveCalls, submitCalls)
	}

	// refresh_media_servers = true -> 正常提交 1 次刷新。
	resOn, err := service.Generate(context.Background(), StrmGenerationInput{
		Task: &models.StrmGenerationTask{
			Source:                models.StrmGenerationSourceUploadCompleted,
			TaskType:              models.StrmGenerationTaskTypeFile,
			SyncPathId:            syncPath.ID,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			AccountId:             account.ID,
			RefreshEmby:           true,
			FileId:                "rule-on-1",
			ParentId:              "root-115",
			PickCode:              "pick-on-1",
			Path:                  "/remote",
			FileName:              "bound_with_refresh.mkv",
			FileSize:              4096,
			Sha1:                  "sha-on-1",
			Mtime:                 1700004001,
		},
	})
	if err != nil || !resOn.Changed || !resOn.RefreshSubmitted || resolveCalls != 1 || submitCalls != 1 {
		t.Fatalf("bound rule (refresh=true) expected 1 refresh: res=%+v resolve=%d submit=%d err=%v", resOn, resolveCalls, submitCalls, err)
	}
}

func TestGenerateDirectRootBoundaryDBErrorAndStaleStrmCleanup(t *testing.T) {
	_, syncPath := setupPipelineConcurrentTestDB(t)
	service := NewStrmGenerationService()

	// 1. 远端越界必须被拒绝。
	if _, err := service.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SyncPathID: syncPath.ID,
		File: &SyncFileCache{
			FileId:   "escape-1",
			ParentId: "root-115",
			PickCode: "pick-escape",
			Path:     "/outside_remote",
			FileName: "escape.mkv",
			FileSize: 4096,
			MTime:    1700005000,
			IsVideo:  true,
		},
	}); err == nil {
		t.Fatal("GenerateDirect 必须拒绝越出 RemoteRootPath 的文件")
	}

	// 2. 首次生成在 /remote/OldDir/Movie.strm，随后同一 FileId 移动/改名到 /remote/NewDir/MovieRenamed.strm，旧 .strm 必须被清理！
	first, err := service.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SyncPathID: syncPath.ID,
		File: &SyncFileCache{
			FileId:   "move-file-1",
			ParentId: "dir-old",
			PickCode: "pick-move-1",
			Path:     "/remote/OldDir",
			FileName: "Movie.mkv",
			FileSize: 4096,
			MTime:    1700005001,
			IsVideo:  true,
		},
	})
	if err != nil || !first.Changed {
		t.Fatalf("首次 GenerateDirect 失败: res=%+v err=%v", first, err)
	}
	if _, err := os.Stat(first.LocalStrmPath); err != nil {
		t.Fatalf("旧 STRM 未生成: %v", err)
	}

	moved, err := service.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SyncPathID: syncPath.ID,
		File: &SyncFileCache{
			FileId:   "move-file-1",
			ParentId: "dir-new",
			PickCode: "pick-move-1",
			Path:     "/remote/NewDir",
			FileName: "MovieRenamed.mkv",
			FileSize: 4096,
			MTime:    1700005002,
			IsVideo:  true,
		},
	})
	if err != nil || !moved.Changed {
		t.Fatalf("移动后 GenerateDirect 失败: res=%+v err=%v", moved, err)
	}
	if _, err := os.Stat(first.LocalStrmPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("移动改名后的旧 STRM 未清理: %s stat err=%v", first.LocalStrmPath, err)
	}
	if _, err := os.Stat(moved.LocalStrmPath); err != nil {
		t.Fatalf("新 STRM 不存在: %v", err)
	}

	// 3. findExistingGeneratedSyncFile 数据库故障必须向上传播，不能被吞掉。
	dbBoom := errors.New("injected sync_files query failure")
	const cbName = "test:generate_direct_find_existing_err"
	if err := db.Db.Callback().Query().Before("gorm:query").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement.Table == "sync_files" {
			tx.AddError(dbBoom)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(cbName) })

	if _, err := service.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SyncPathID: syncPath.ID,
		File: &SyncFileCache{
			FileId:   "move-file-1",
			ParentId: "dir-new",
			PickCode: "pick-move-1",
			Path:     "/remote/NewDir",
			FileName: "MovieRenamed.mkv",
			FileSize: 4096,
			MTime:    1700005003,
			IsVideo:  true,
		},
	}); !errors.Is(err, dbBoom) {
		t.Fatalf("GenerateDirect 必须传播 findExistingGeneratedSyncFile 数据库错误，got=%v", err)
	}
}

func TestExpandDirectoryScanChildrenAbortsWhenParentCancelled(t *testing.T) {
	account, syncPath := setupPipelineConcurrentTestDB(t)
	parent, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:        models.StrmGenerationSourceWebhook,
		TaskType:      models.StrmGenerationTaskTypeDirectoryScan,
		SyncPathId:    syncPath.ID,
		AccountId:     account.ID,
		DirectoryId:   "dir-cancel-expand",
		DirectoryPath: "/remote/expand",
		Status:        models.StrmGenerationStatusRunning,
		RequestHash:   "expand:cancel:parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := models.CancelStrmGenerationTask(context.Background(), parent.ID); err != nil {
		t.Fatal(err)
	}

	driver := &fakeDirectoryScanDriver{
		filesByID: map[string][]*SyncFileCache{
			"dir-cancel-expand": {
				{FileId: "ec-1", ParentId: "dir-cancel-expand", Path: "/remote/expand", FileName: "a.mkv", FileSize: 2048, MTime: 1, SourceType: models.SourceType115},
				{FileId: "ec-2", ParentId: "dir-cancel-expand", Path: "/remote/expand", FileName: "b.mkv", FileSize: 2048, MTime: 2, SourceType: models.SourceType115},
			},
		},
	}
	service := newTestGenerationService(t, syncPath, account)
	syncer, err := service.buildSyncer(syncPath, account, nil)
	if err != nil {
		t.Fatal(err)
	}
	syncer.SyncDriver = driver

	total, err := service.expandDirectoryScanChildren(context.Background(), parent, syncer, syncPath, "/remote/expand", "dir-cancel-expand")
	if !errors.Is(err, models.ErrStrmGenerationTaskCancelled) || total != 0 {
		t.Fatalf("已取消父任务展开应立即中止且不插入子任务: total=%d err=%v", total, err)
	}
	var childCount int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("parent_task_id = ?", parent.ID).Count(&childCount).Error; err != nil {
		t.Fatal(err)
	}
	if childCount != 0 {
		t.Fatalf("已取消目录扫描不应创建任何子任务，got=%d", childCount)
	}
}

type blockingDirectoryScanDriver struct {
	fakeDirectoryScanDriver
	onList func(ctx context.Context, path, pathID string) error
}

func (d *blockingDirectoryScanDriver) GetNetFileFiles(ctx context.Context, path, pathID string) ([]*SyncFileCache, error) {
	if d.onList != nil {
		if err := d.onList(ctx, path, pathID); err != nil {
			return nil, err
		}
	}
	return d.fakeDirectoryScanDriver.GetNetFileFiles(ctx, path, pathID)
}

func TestDirectoryScanMultiWorkerConcurrentChildCompletionSubmitsRefreshWithoutDeadlock(t *testing.T) {
	t.Run("mid-expand child cancel preserved across MarkDirectoryScanExpanded", func(t *testing.T) {
		account, syncPath := setupPipelineConcurrentTestDB(t)

		child1Inserted := make(chan struct{})
		releaseSecondList := make(chan struct{})
		var closeInsertedOnce sync.Once

		driver := &blockingDirectoryScanDriver{
			fakeDirectoryScanDriver: fakeDirectoryScanDriver{
				filesByID: map[string][]*SyncFileCache{
					"dir-root": {
						{FileId: "sub-1", ParentId: "dir-root", Path: "/remote/show", FileName: "S01", FileType: "0", SourceType: models.SourceType115},
						{FileId: "sub-2", ParentId: "dir-root", Path: "/remote/show", FileName: "S02", FileType: "0", SourceType: models.SourceType115},
					},
					"sub-1": {
						{FileId: "vid-1", ParentId: "sub-1", PickCode: "pk-1", Path: "/remote/show/S01", FileName: "ep01.mkv", FileType: "1", FileSize: 4096, MTime: 1700006001, Sha1: "sha-1", SourceType: models.SourceType115},
					},
					"sub-2": {
						{FileId: "vid-2", ParentId: "sub-2", PickCode: "pk-2", Path: "/remote/show/S02", FileName: "ep02.mkv", FileType: "1", FileSize: 4096, MTime: 1700006002, Sha1: "sha-2", SourceType: models.SourceType115},
					},
				},
			},
			onList: func(ctx context.Context, _ string, pathID string) error {
				if pathID == "sub-2" {
					closeInsertedOnce.Do(func() { close(child1Inserted) })
					select {
					case <-releaseSecondList:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return nil
			},
		}

		service := newTestGenerationService(t, syncPath, account)
		baseBuild := service.buildSyncer
		service.buildSyncer = func(sp *models.SyncPath, acc *models.Account, cfg *SyncStrmConfig) (*SyncStrm, error) {
			s, err := baseBuild(sp, acc, cfg)
			if err == nil {
				s.SyncDriver = driver
			}
			return s, err
		}
		service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) {
			return true, nil
		}
		service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
			return []models.EmbyRefreshTarget{{
				MediaServerType:   models.MediaServerEmby,
				ServerID:          "srv-dir-conc",
				TargetType:        models.EmbyRefreshTargetTypeItem,
				ItemID:            "item-" + sf.FileId,
				SyncPathID:        sf.SyncPathId,
				FallbackLibraryId: "lib-dir-conc",
			}}, nil
		}
		var refreshedMu sync.Mutex
		var refreshedTargets []models.EmbyRefreshTarget
		service.requestEmbyRefreshTargets = func(_ uint, targets []models.EmbyRefreshTarget) error {
			refreshedMu.Lock()
			refreshedTargets = append(refreshedTargets, targets...)
			refreshedMu.Unlock()
			return nil
		}
		service.processStrmFile = func(syncer *SyncStrm, file *SyncFileCache) error {
			return NewStrmWriter().WriteAtomic(file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath), "http://qms.local/115/url/video.mkv?pickcode="+file.PickCode, file.MTime)
		}

		parent, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
			Source:        models.StrmGenerationSourceWebhook,
			TaskType:      models.StrmGenerationTaskTypeDirectoryScan,
			SyncPathId:    syncPath.ID,
			AccountId:     account.ID,
			RefreshEmby:   true,
			DirectoryId:   "dir-root",
			DirectoryPath: "/remote/show",
			Status:        models.StrmGenerationStatusPending,
			RequestHash:   "dir-conc:multi-worker-cancel-child",
		})
		if err != nil {
			t.Fatal(err)
		}

		pipeline := NewStrmGenerationPipeline(StrmGenerationPipelineOptions{
			Service:          service,
			WorkerCount:      2,
			FallbackInterval: 5 * time.Second,
		})
		t.Cleanup(pipeline.Stop)
		pipeline.Start(context.Background())

		// 等待子目录 #1 展开完成（child #1 已入库），在 MarkDirectoryScanExpanded 前取消 child #1！
		select {
		case <-child1Inserted:
		case <-time.After(3 * time.Second):
			t.Fatal("目录扫描未进入子目录 #2")
		}
		var c1 models.StrmGenerationTask
		if err := db.Db.Where("parent_task_id = ? AND file_id = ?", parent.ID, "vid-1").First(&c1).Error; err != nil {
			t.Fatalf("未找到已入库的 child #1: %v", err)
		}
		if _, _, _, err := pipeline.CancelTask(context.Background(), c1.ID); err != nil {
			t.Fatalf("展开中途取消 child #1 失败: %v", err)
		}
		// 放行子目录 #2 展开，验证 MarkDirectoryScanExpanded 保留 SkippedItems=1 并在 child #2 完成后提交刷新（零死锁）。
		close(releaseSecondList)

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			saved, _ := models.GetStrmGenerationTaskByID(parent.ID)
			if saved != nil && saved.Status == models.StrmGenerationStatusCompleted && saved.RefreshSubmitted {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		pipeline.Stop()

		savedParent, err := models.GetStrmGenerationTaskByID(parent.ID)
		if err != nil {
			t.Fatal(err)
		}
		if savedParent.Status != models.StrmGenerationStatusCompleted || !savedParent.RefreshSubmitted ||
			savedParent.TotalItems != 2 || savedParent.AcceptedItems != 1 || savedParent.SkippedItems != 1 || savedParent.ChangedItems != 1 {
			t.Fatalf("展开中途取消子项后父任务未正确收敛: %+v", savedParent)
		}
		refreshedMu.Lock()
		gotTargets := len(refreshedTargets)
		refreshedMu.Unlock()
		if gotTargets != 1 || refreshedTargets[0].ItemID != "item-vid-2" {
			t.Fatalf("期望父任务提交 child #2 的 1 个刷新目标，got=%+v", refreshedTargets)
		}
	})

	t.Run("all children completed before MarkDirectoryScanExpanded triggers parent refresh and retry recovery", func(t *testing.T) {
		account, syncPath := setupPipelineConcurrentTestDB(t)
		driver := &fakeDirectoryScanDriver{
			filesByID: map[string][]*SyncFileCache{
				"dir-all-done": {
					{FileId: "ad-1", ParentId: "dir-all-done", PickCode: "ad-p1", Path: "/remote/alldone", FileName: "ep01.mkv", FileType: "1", FileSize: 4096, MTime: 1700006101, Sha1: "sha-ad1", SourceType: models.SourceType115},
					{FileId: "ad-2", ParentId: "dir-all-done", PickCode: "ad-p2", Path: "/remote/alldone", FileName: "ep02.mkv", FileType: "1", FileSize: 4096, MTime: 1700006102, Sha1: "sha-ad2", SourceType: models.SourceType115},
				},
			},
		}
		service := newTestGenerationService(t, syncPath, account)
		baseBuild := service.buildSyncer
		service.buildSyncer = func(sp *models.SyncPath, acc *models.Account, cfg *SyncStrmConfig) (*SyncStrm, error) {
			s, err := baseBuild(sp, acc, cfg)
			if err == nil {
				s.SyncDriver = driver
			}
			return s, err
		}
		service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) {
			return true, nil
		}
		service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
			return []models.EmbyRefreshTarget{{
				MediaServerType:   models.MediaServerEmby,
				ServerID:          "srv-ad",
				TargetType:        models.EmbyRefreshTargetTypeItem,
				ItemID:            "item-" + sf.FileId,
				SyncPathID:        sf.SyncPathId,
				FallbackLibraryId: "lib-ad",
			}}, nil
		}
		var submitAttempts atomic.Int32
		var submittedTargets []models.EmbyRefreshTarget
		service.requestEmbyRefreshTargets = func(_ uint, targets []models.EmbyRefreshTarget) error {
			if submitAttempts.Add(1) == 1 {
				return errors.New("media server temporarily unavailable")
			}
			submittedTargets = append(submittedTargets, targets...)
			return nil
		}
		service.processStrmFile = func(syncer *SyncStrm, file *SyncFileCache) error {
			return NewStrmWriter().WriteAtomic(file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath), "http://qms.local/115/url/video.mkv?pickcode="+file.PickCode, file.MTime)
		}

		parent, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
			Source:        models.StrmGenerationSourceWebhook,
			TaskType:      models.StrmGenerationTaskTypeDirectoryScan,
			SyncPathId:    syncPath.ID,
			AccountId:     account.ID,
			RefreshEmby:   true,
			DirectoryId:   "dir-all-done",
			DirectoryPath: "/remote/alldone",
			Status:        models.StrmGenerationStatusRunning,
			RequestHash:   "dir-conc:all-done-before-expand",
		})
		if err != nil {
			t.Fatal(err)
		}

		// 1. 先展开出 2 个子项并释放同步目录范围（模拟多 worker 窗口：展开返回后、MarkDirectoryScanExpanded 前子项已被其他 worker 跑完）。
		total, err := service.ExpandDirectoryScan(context.Background(), parent)
		if err != nil || total != 2 {
			t.Fatalf("ExpandDirectoryScan failed: total=%d err=%v", total, err)
		}
		if _, err := ProcessPendingStrmGenerationTasks(context.Background(), service, 10); err != nil {
			t.Fatalf("并发子项完成失败: %v", err)
		}

		// 2. 此时全部子项已完成，调用 MarkDirectoryScanExpanded(2) 必须直接收敛为 completed 且 IsReadyToSubmitRefresh()=true！
		if err := parent.MarkDirectoryScanExpanded(total); err != nil {
			t.Fatalf("MarkDirectoryScanExpanded failed: %v", err)
		}
		if parent.Status != models.StrmGenerationStatusCompleted || !parent.IsReadyToSubmitRefresh() || parent.AcceptedItems != 2 || parent.ChangedItems != 2 {
			t.Fatalf("全子项先完成时 MarkDirectoryScanExpanded 未直接收敛就绪: %+v", parent)
		}

		// 3. 首次刷新失败时转入 finalizing，清除退避后重试完成刷新提交！
		if err := submitReadyParentRefreshOrFinalize(context.Background(), service, parent, nil); err == nil {
			t.Fatal("首次刷新失败应返回错误并转入 finalizing")
		}
		afterFail, err := models.GetStrmGenerationTaskByID(parent.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterFail.Status != models.StrmGenerationStatusFinalizing || afterFail.RefreshSubmitted {
			t.Fatalf("刷新失败后父任务应转入 finalizing，got=%+v", afterFail)
		}
		if err := db.Db.Model(afterFail).Update("last_retried_at", 0).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := ProcessPendingStrmGenerationTasks(context.Background(), service, 5); err != nil {
			t.Fatalf("重试父任务 finalizing 刷新失败: %v", err)
		}
		finalParent, err := models.GetStrmGenerationTaskByID(parent.ID)
		if err != nil {
			t.Fatal(err)
		}
		if finalParent.Status != models.StrmGenerationStatusCompleted || !finalParent.RefreshSubmitted || len(submittedTargets) != 2 {
			t.Fatalf("重试完成后父任务状态或目标异常: parent=%+v targets=%+v", finalParent, submittedTargets)
		}
	})
}

func TestDirectoryScanMultiWorkerConcurrentParentCancelLeavesZeroOrphanChildren(t *testing.T) {
	account, syncPath := setupPipelineConcurrentTestDB(t)

	const totalFiles = 24
	files := make([]*SyncFileCache, 0, totalFiles)
	for i := range totalFiles {
		files = append(files, &SyncFileCache{
			FileId:     fmt.Sprintf("orphan-f-%02d", i),
			ParentId:   "dir-cancel-race",
			PickCode:   fmt.Sprintf("orphan-p-%02d", i),
			Path:       "/remote/cancel_race",
			FileName:   fmt.Sprintf("ep%02d.mkv", i),
			FileType:   "1",
			FileSize:   4096,
			MTime:      1700007000 + int64(i),
			Sha1:       fmt.Sprintf("sha-%02d", i),
			SourceType: models.SourceType115,
		})
	}

	listed := make(chan struct{})
	var listedOnce sync.Once
	driver := &blockingDirectoryScanDriver{
		fakeDirectoryScanDriver: fakeDirectoryScanDriver{
			filesByID: map[string][]*SyncFileCache{
				"dir-cancel-race": files,
			},
		},
		onList: func(context.Context, string, string) error {
			listedOnce.Do(func() { close(listed) })
			return nil
		},
	}

	service := newTestGenerationService(t, syncPath, account)
	baseBuild := service.buildSyncer
	service.buildSyncer = func(sp *models.SyncPath, acc *models.Account, cfg *SyncStrmConfig) (*SyncStrm, error) {
		s, err := baseBuild(sp, acc, cfg)
		if err == nil {
			s.SyncDriver = driver
		}
		return s, err
	}
	service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) {
		return true, nil
	}
	service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) { return nil, nil }

	parent, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:        models.StrmGenerationSourceWebhook,
		TaskType:      models.StrmGenerationTaskTypeDirectoryScan,
		SyncPathId:    syncPath.ID,
		AccountId:     account.ID,
		DirectoryId:   "dir-cancel-race",
		DirectoryPath: "/remote/cancel_race",
		Status:        models.StrmGenerationStatusPending,
		RequestHash:   "dir-conc:cancel-race",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 在插入第 3 个子任务时并发触发 CancelTask，验证原子事务阻止后续孤儿子任务插入且已插子项全部级联取消。
	var insertedCount atomic.Int32
	cancelDone := make(chan error, 1)
	var cancelOnce sync.Once
	pipeline := NewStrmGenerationPipeline(StrmGenerationPipelineOptions{
		Service:          service,
		WorkerCount:      2,
		FallbackInterval: 5 * time.Second,
	})
	t.Cleanup(pipeline.Stop)

	const cbName = "test:cancel_dir_parent_mid_expand"
	if err := db.Db.Callback().Create().After("gorm:create").Register(cbName, func(tx *gorm.DB) {
		row, ok := tx.Statement.Dest.(*models.StrmGenerationTask)
		if !ok || row.ParentTaskId != parent.ID {
			return
		}
		if insertedCount.Add(1) == 3 {
			cancelOnce.Do(func() {
				go func() {
					_, _, _, err := pipeline.CancelTask(context.Background(), parent.ID)
					cancelDone <- err
				}()
			})
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Create().Remove(cbName) })

	pipeline.Start(context.Background())

	select {
	case <-listed:
	case <-time.After(3 * time.Second):
		t.Fatal("目录扫描未开始列举")
	}
	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatalf("并发取消目录扫描父任务失败: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("并发取消目录扫描父任务未触发")
	}
	pipeline.Stop()

	savedParent, err := models.GetStrmGenerationTaskByID(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if savedParent.Status != models.StrmGenerationStatusCancelled {
		t.Fatalf("目录扫描父任务应保持 cancelled，got=%+v", savedParent)
	}
	var activeOrphans int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).
		Where("parent_task_id = ? AND status IN ?", parent.ID, []models.StrmGenerationStatus{
			models.StrmGenerationStatusPending,
			models.StrmGenerationStatusRunning,
			models.StrmGenerationStatusFinalizing,
			models.StrmGenerationStatusWaitingChildren,
		}).Count(&activeOrphans).Error; err != nil {
		t.Fatal(err)
	}
	if activeOrphans != 0 {
		t.Fatalf("取消父任务后存在 %d 个活跃孤儿子任务", activeOrphans)
	}
}
