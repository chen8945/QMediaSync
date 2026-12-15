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
	"gorm.io/gorm/logger"

	v115open "qmediasync/internal/cloud/v115/openapi"
	cloudtypes "qmediasync/internal/cloudkit/types"
	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	syncscope "qmediasync/internal/syncscope"
)

var (
	pipelineTestSchemaOnce sync.Once
	pipelineTestSchemaDDL  []string
	pipelineTestSchemaErr  error
)

func loadPipelineTestSchemaDDL() ([]string, error) {
	pipelineTestSchemaOnce.Do(func() {
		memDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			pipelineTestSchemaErr = err
			return
		}
		if sqlDB, err := memDB.DB(); err == nil {
			sqlDB.SetMaxOpenConns(1)
			defer func() { _ = sqlDB.Close() }()
		}
		if err := memDB.AutoMigrate(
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
			pipelineTestSchemaErr = err
			return
		}
		var statements []string
		if err := memDB.Raw(`
			SELECT sql FROM sqlite_master
			WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%'
			ORDER BY CASE type WHEN 'table' THEN 0 WHEN 'index' THEN 1 ELSE 2 END, rowid
		`).Scan(&statements).Error; err != nil {
			pipelineTestSchemaErr = err
			return
		}
		pipelineTestSchemaDDL = statements
	})
	return pipelineTestSchemaDDL, pipelineTestSchemaErr
}

func setupPipelineConcurrentTestDB(t *testing.T) (*models.Account, *models.SyncPath) {
	t.Helper()
	originalDB, originalSettings := db.Db, configsettings.SettingsGlobal
	originalSnap := configruntime.Current()
	originalAppLogger, original115Logger := helpers.AppLogger, helpers.V115Log
	t.Cleanup(func() {
		db.Db, configsettings.SettingsGlobal = originalDB, originalSettings
		helpers.AppLogger, helpers.V115Log = originalAppLogger, original115Logger
		if originalSnap.Generation == 0 {
			configruntime.Reset()
		} else {
			configruntime.Publish(originalSnap)
		}
	})

	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	dbPath := filepath.Join(t.TempDir(), "pipeline-test.db")
	testDB, err := gorm.Open(sqlite.Open(dbPath+"?_pragma=synchronous(OFF)&_pragma=journal_mode(MEMORY)&_pragma=temp_store(MEMORY)"), &gorm.Config{
		SkipDefaultTransaction: true,
		Logger:                 logger.Default.LogMode(logger.Silent),
	})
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
	statements, err := loadPipelineTestSchemaDDL()
	if err != nil {
		t.Fatalf("构建测试表模板失败: %v", err)
	}
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		for _, stmt := range statements {
			if err := tx.Exec(stmt).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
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
	configruntime.Reset()
	configsettings.PublishSettingsSnapshot(*configsettings.SettingsGlobal)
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
			AccountId:         account.ID,
			SourceType:        models.SourceType115,
			BaseCid:           fmt.Sprintf("root-115-%d", i),
			RemotePath:        fmt.Sprintf("/remote-%d", i),
			LocalPath:         t.TempDir(),
			StrmBaseUrl:       "http://qms.local",
			AddPath:           2,
			VideoExt:          `[".mkv",".mp4"]`,
			MetaExt:           `[".nfo",".srt"]`,
			VideoExtArr:       []string{".mkv", ".mp4"},
			MetaExtArr:        []string{".nfo", ".srt"},
			MinVideoSizeBytes: 1 * 1024 * 1024,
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

func TestManualFileStrmPipelineEnqueueAndGenerate(t *testing.T) {
	account, _ := setupPipelineConcurrentTestDB(t)
	targetDir := t.TempDir()

	t.Run("入队持久化与生成复用GenerateDirect且不写syncs或sync_files", func(t *testing.T) {
		task, reused, err := EnqueueManualFileStrmTask(context.Background(), ManualFileStrmEnqueueRequest{
			AccountID:      account.ID,
			SourceType:     models.SourceType115,
			LocalTargetDir: targetDir,
			FileID:         "manual-f1",
			ParentID:       "parent-1",
			PickCode:       "pick-manual-1",
			Path:           "/Movies/Action",
			FileName:       "hero.mkv",
			FileSize:       2048,
			Sha1:           "sha-manual-1",
			Mtime:          1700001111,
		})
		if err != nil {
			t.Fatalf("EnqueueManualFileStrmTask failed: %v", err)
		}
		if reused {
			t.Fatal("首次入队不应标记 reused")
		}
		if task.Source != models.StrmGenerationSourceManual || task.SyncPathId != 0 || task.LocalTargetDir != targetDir {
			t.Fatalf("持久化字段异常：%+v", task)
		}

		dup, reused2, err := EnqueueManualFileStrmTask(context.Background(), ManualFileStrmEnqueueRequest{
			AccountID:      account.ID,
			SourceType:     models.SourceType115,
			LocalTargetDir: targetDir,
			FileID:         "manual-f1",
			Path:           "/Movies/Action",
			FileName:       "hero.mkv",
		})
		if err != nil {
			t.Fatalf("重复入队失败: %v", err)
		}
		if !reused2 || dup.ID != task.ID {
			t.Fatalf("活跃任务重复入队应复用原任务：reused=%v dup=%+v orig=%+v", reused2, dup, task)
		}

		var refreshCalls int
		service := NewStrmGenerationService()
		service.requestEmbyRefreshTargets = func(_ uint, _ []models.EmbyRefreshTarget) error {
			refreshCalls++
			return nil
		}

		processed, err := ProcessPendingStrmGenerationTasks(context.Background(), service, 10)
		if err != nil {
			t.Fatalf("ProcessPending failed: %v", err)
		}
		if processed != 1 {
			t.Fatalf("processed=%d, want 1", processed)
		}

		saved, err := models.GetStrmGenerationTaskByID(task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Status != models.StrmGenerationStatusCompleted || saved.LocalTargetDir != targetDir {
			t.Fatalf("任务未完成或 local_target_dir 丢失：%+v", saved)
		}

		expectedPath := filepath.Join(targetDir, "Movies", "Action", "hero.strm")
		content, err := os.ReadFile(expectedPath)
		if err != nil {
			t.Fatalf("未生成期望 STRM 文件 %s: %v", expectedPath, err)
		}
		if !strings.Contains(string(content), "pick-manual-1") {
			t.Fatalf("STRM 内容异常：%q", string(content))
		}

		var syncCount, syncFileCount int64
		if err := db.Db.Model(&models.Sync{}).Count(&syncCount).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&models.SyncFile{}).Count(&syncFileCount).Error; err != nil {
			t.Fatal(err)
		}
		if syncCount != 0 || syncFileCount != 0 || refreshCalls != 0 {
			t.Fatalf("手动单文件生成不应写 syncs/sync_files 或触发刷新：syncs=%d sync_files=%d refresh=%d", syncCount, syncFileCount, refreshCalls)
		}
	})

	t.Run("115原始父链字面分隔符与补齐详情和移动拦截", func(t *testing.T) {
		cases := []struct {
			name, parent, fileName, selectedName, localParent, localName string
		}{
			{"ordinary", "Movies", "movie.mkv", "movie.mkv", "Movies", "movie.strm"},
			{"literal_parent_slash", "Extras/Movies", "movie.mkv", "movie.mkv", "Extras／Movies", "movie.strm"},
			{"literal_parent_backslash", `Extras\Movies`, "movie.mkv", "movie.mkv", "Extras＼Movies", "movie.strm"},
			{"literal_file_slash", "Movies", "movie/part.mkv", "movie/part.mkv", "Movies", "movie／part.strm"},
			{"literal_file_backslash", "Movies", `movie\part.mkv`, `movie\part.mkv`, "Movies", "movie＼part.strm"},
			{"renamed_in_same_parent", "Movies", "new.mkv", "old.mkv", "Movies", "new.strm"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				outDir := t.TempDir()
				driver := NewOpen115Driver(nil)
				driver.SetSyncStrm(&SyncStrm{
					Account: account,
					Config:  SyncStrmConfig{VideoExt: []string{".mkv"}},
				})
				detailFile := driver.fileDetailCache(&v115open.FileDetail{
					FileId:       "id-" + tc.name,
					FileName:     tc.fileName,
					FileCategory: v115open.TypeFile,
					FileSizeByte: 4096,
					PickCode:     "pick-" + tc.name,
					Sha1:         "sha-" + tc.name,
					Paths: []v115open.FileDetailPath{
						{FileId: "0"},
						{FileId: "remote", Name: "remote"},
						{FileId: "parent", Name: tc.parent},
					},
				})
				task, _, err := EnqueueManualFileStrmTask(context.Background(), ManualFileStrmEnqueueRequest{
					AccountID:      account.ID,
					SourceType:     models.SourceType115,
					LocalTargetDir: outDir,
					FileID:         detailFile.FileId,
					Path:           "/" + detailFile.Path + "/" + tc.selectedName,
				})
				if err != nil {
					t.Fatalf("入队失败: %v", err)
				}
				queries := 0
				service := NewStrmGenerationService()
				service.detailByFileID = func(_ context.Context, _ *SyncStrm, id string) (*SyncFileCache, error) {
					queries++
					if id != detailFile.FileId {
						t.Fatalf("详情查询 ID=%q, want %q", id, detailFile.FileId)
					}
					return detailFile, nil
				}
				res, err := service.Generate(context.Background(), StrmGenerationInput{Task: task})
				if err != nil || !res.Changed {
					t.Fatalf("Generate failed: res=%+v err=%v", res, err)
				}
				output := filepath.Join(outDir, "remote", tc.localParent, tc.localName)
				content, err := os.ReadFile(output)
				if err != nil || !strings.Contains(string(content), detailFile.PickCode) || queries != 1 {
					t.Fatalf("输出异常：path=%s content=%q err=%v queries=%d", output, string(content), err, queries)
				}
			})
		}

		movedDir := t.TempDir()
		movedTask, _, err := EnqueueManualFileStrmTask(context.Background(), ManualFileStrmEnqueueRequest{
			AccountID:      account.ID,
			SourceType:     models.SourceType115,
			LocalTargetDir: movedDir,
			FileID:         "moved-file-id",
			Path:           "/media/movie.mkv",
		})
		if err != nil {
			t.Fatal(err)
		}
		service := NewStrmGenerationService()
		service.detailByFileID = func(_ context.Context, _ *SyncStrm, _ string) (*SyncFileCache, error) {
			return &SyncFileCache{
				SourceType: models.SourceType115,
				FileType:   cloudtypes.TypeFile,
				FileId:     "moved-file-id",
				ParentId:   "moved-parent",
				Path:       "/moved",
				FileName:   "movie.mkv",
				PickCode:   "pick-moved",
				FileSize:   2048,
				MTime:      1700001234,
				Sha1:       "sha-moved",
			}, nil
		}
		if _, err := service.Generate(context.Background(), StrmGenerationInput{Task: movedTask}); err == nil || !strings.Contains(err.Error(), "文件所在目录已变更") {
			t.Fatalf("移动文件应被拦截，got=%v", err)
		}
	})

	t.Run("全局排除规则与非视频文件标记skipped", func(t *testing.T) {
		prevSnap := configruntime.Current()
		nextSnap := prevSnap
		nextSnap.StrmDefaults.ExcludeNames = []string{"sample.mkv", "extras"}
		nextSnap.StrmDefaults.ExcludeNameRegex = []string{`^Trailer`}
		configruntime.Publish(nextSnap)
		t.Cleanup(func() { configruntime.Publish(prevSnap) })

		cases := []struct {
			name, dirPath, fileName string
		}{
			{"excluded_name", "/Movies", "SAMPLE.mkv"},
			{"excluded_parent", "/Movies/Extras/Season 1", "ep01.mkv"},
			{"excluded_regex", "/Movies", "Trailer01.mkv"},
			{"v115_playback_dir", "/多端播放", "temp.mkv"},
			{"non_video", "/Movies", "poster.jpg"},
		}
		service := NewStrmGenerationService()
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				outDir := t.TempDir()
				task := &models.StrmGenerationTask{
					Source:         models.StrmGenerationSourceManual,
					TaskType:       models.StrmGenerationTaskTypeFile,
					AccountId:      account.ID,
					LocalTargetDir: outDir,
					FileId:         "skip-" + tc.name,
					ParentId:       "p-skip",
					PickCode:       "pick-skip",
					Path:           tc.dirPath,
					FileName:       tc.fileName,
					FileSize:       2048,
					Sha1:           "sha-skip",
					Mtime:          1700002222,
				}
				res, err := service.Generate(context.Background(), StrmGenerationInput{Task: task})
				if err != nil {
					t.Fatalf("跳过场景不应报错：%v", err)
				}
				if res.SkipReason == "" || res.Changed {
					t.Fatalf("期望返回 SkipReason 且不写入：%+v", res)
				}
			})
		}
	})

	t.Run("范围锁等待释放后再写出", func(t *testing.T) {
		outDir := t.TempDir()
		hold, err := syncscope.Acquire(context.Background(), syncscope.Scope{
			SourceType: "other",
			AccountID:  999,
			LocalPath:  filepath.Join(outDir, "Movies"),
		})
		if err != nil {
			t.Fatal(err)
		}
		task := &models.StrmGenerationTask{
			Source:         models.StrmGenerationSourceManual,
			TaskType:       models.StrmGenerationTaskTypeFile,
			AccountId:      account.ID,
			LocalTargetDir: outDir,
			FileId:         "scope-manual-1",
			ParentId:       "p-scope",
			PickCode:       "pick-scope",
			Path:           "/Movies",
			FileName:       "scoped.mkv",
			FileSize:       4096,
			Sha1:           "sha-scope",
			Mtime:          1700003333,
		}
		service := NewStrmGenerationService()
		done := make(chan error, 1)
		go func() {
			_, genErr := service.Generate(context.Background(), StrmGenerationInput{Task: task})
			done <- genErr
		}()
		select {
		case genErr := <-done:
			t.Fatalf("范围被占用时不应提前完成：err=%v", genErr)
		case <-time.After(80 * time.Millisecond):
		}
		hold()
		select {
		case genErr := <-done:
			if genErr != nil {
				t.Fatalf("范围释放后生成失败：%v", genErr)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("范围释放后未完成生成")
		}
		if _, err := os.Stat(filepath.Join(outDir, "Movies", "scoped.strm")); err != nil {
			t.Fatalf("未写出 STRM：%v", err)
		}
	})
}

func TestStrmGenerationFileDeleteProtectsRemainingVideoVersions(t *testing.T) {
	account, syncPath := setupPipelineConcurrentTestDB(t)
	service := NewStrmGenerationService()
	var refreshCount int
	service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		return []models.EmbyRefreshTarget{
			{MediaServerType: models.MediaServerEmby, ServerID: "srv-multi", TargetType: models.EmbyRefreshTargetTypeLibrary, SyncPathID: sf.SyncPathId, FallbackLibraryId: "lib-1"},
		}, nil
	}
	service.requestEmbyRefreshTargets = func(syncPathID uint, targets []models.EmbyRefreshTarget) error {
		if syncPathID == syncPath.ID && len(targets) == 1 {
			refreshCount++
		}
		return nil
	}
	service.acquireRefreshSubmission = func(context.Context) (func(), error) { return func() {}, nil }

	strmPath := filepath.ToSlash(filepath.Join(syncPath.LocalPath, "remote", "Movie.strm"))
	initialContent := "http://qms.local/115/url/video.mkv?pickcode=pick-mkv&userid=" + account.UserId
	if err := NewStrmWriter().WriteAtomic(strmPath, initialContent, 1700000200); err != nil {
		t.Fatal(err)
	}

	mkvRow := &models.SyncFile{
		AccountId:      account.ID,
		SyncPathId:     syncPath.ID,
		SourceType:     models.SourceType115,
		FileId:         "movie-mkv",
		V115PickCode:   "pick-mkv",
		RemoteObjectId: "movie-mkv",
		RemoteDirPath:  "/remote",
		FileName:       "Movie.mkv",
		ModifiedAt:     1700000200_000,
		LocalFilePath:  strmPath,
		IsVideo:        true,
	}
	mp4Row := &models.SyncFile{
		AccountId:      account.ID,
		SyncPathId:     syncPath.ID,
		SourceType:     models.SourceType115,
		FileId:         "movie-mp4",
		V115PickCode:   "pick-mp4",
		RemoteObjectId: "movie-mp4",
		RemoteDirPath:  "/remote",
		FileName:       "Movie.mp4",
		ModifiedAt:     1700000100_000,
		LocalFilePath:  strmPath,
		IsVideo:        true,
	}
	if err := db.Db.Create(mkvRow).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(mp4Row).Error; err != nil {
		t.Fatal(err)
	}

	// 1. 删除非当前播放版本（MP4）：保留现有 MKV 的 STRM，不触发多余刷新。
	res, err := service.Generate(context.Background(), StrmGenerationInput{
		Task: &models.StrmGenerationTask{
			Source:      models.StrmGenerationSourceWebhook,
			TaskType:    models.StrmGenerationTaskTypeFileDelete,
			SyncPathId:  syncPath.ID,
			AccountId:   account.ID,
			FileId:      "movie-mp4",
			PickCode:    "pick-mp4",
			Path:        "/remote",
			FileName:    "Movie.mp4",
			RefreshEmby: true,
		},
	})
	if err != nil {
		t.Fatalf("删除非当前版本 MP4 失败：%v", err)
	}
	if res.Changed || refreshCount != 0 {
		t.Fatalf("删除非当前版本不应改动 STRM 或刷新媒体库：changed=%v refreshCount=%d", res.Changed, refreshCount)
	}
	rawAfterMP4Delete, err := os.ReadFile(strmPath)
	if err != nil {
		t.Fatalf("保留的 Movie.strm 读取失败：%v", err)
	}
	if string(rawAfterMP4Delete) != initialContent {
		t.Fatalf("Movie.strm 内容应保持指向 MKV，got=%q want=%q", string(rawAfterMP4Delete), initialContent)
	}
	var mp4Remain int64
	if err := db.Db.Model(&models.SyncFile{}).Where("id = ?", mp4Row.ID).Count(&mp4Remain).Error; err != nil {
		t.Fatal(err)
	}
	if mp4Remain != 0 {
		t.Fatalf("已删版本 MP4 的 SyncFile 记录应已移除，remain=%d", mp4Remain)
	}

	// 2. 重新存在另一版本 MP4，此时删除当前播放版本（MKV）：切换重写为 MP4 的 STRM 并触发刷新。
	mp4Row2 := &models.SyncFile{
		AccountId:      account.ID,
		SyncPathId:     syncPath.ID,
		SourceType:     models.SourceType115,
		FileId:         "movie-mp4-2",
		V115PickCode:   "pick-mp4-2",
		RemoteObjectId: "movie-mp4-2",
		RemoteDirPath:  "/remote",
		FileName:       "Movie.mp4",
		ModifiedAt:     1700000150_000,
		LocalFilePath:  strmPath,
		IsVideo:        true,
	}
	if err := db.Db.Create(mp4Row2).Error; err != nil {
		t.Fatal(err)
	}

	res, err = service.Generate(context.Background(), StrmGenerationInput{
		Task: &models.StrmGenerationTask{
			Source:      models.StrmGenerationSourceWebhook,
			TaskType:    models.StrmGenerationTaskTypeFileDelete,
			SyncPathId:  syncPath.ID,
			AccountId:   account.ID,
			FileId:      "movie-mkv",
			PickCode:    "pick-mkv",
			Path:        "/remote",
			FileName:    "Movie.mkv",
			RefreshEmby: true,
		},
	})
	if err != nil {
		t.Fatalf("删除当前版本 MKV 失败：%v", err)
	}
	if !res.Changed || refreshCount != 1 {
		t.Fatalf("切换重写 STRM 后应标记变更并触发刷新：changed=%v refreshCount=%d", res.Changed, refreshCount)
	}
	rawAfterMKVDelete, err := os.ReadFile(strmPath)
	if err != nil {
		t.Fatalf("重写后的 Movie.strm 读取失败：%v", err)
	}
	parsed, err := ParseStrmContent(string(rawAfterMKVDelete))
	if err != nil {
		t.Fatalf("解析重写后的 Movie.strm 失败：%v", err)
	}
	if !strings.HasSuffix(parsed.UrlPath, ".mp4") || parsed.PickCode != "pick-mp4-2" {
		t.Fatalf("Movie.strm 应切换为 MP4 版本，got=%q", string(rawAfterMKVDelete))
	}

	// 3. 删除最后一个版本（MP4）：真正移除 Movie.strm 并触发刷新。
	res, err = service.Generate(context.Background(), StrmGenerationInput{
		Task: &models.StrmGenerationTask{
			Source:      models.StrmGenerationSourceWebhook,
			TaskType:    models.StrmGenerationTaskTypeFileDelete,
			SyncPathId:  syncPath.ID,
			AccountId:   account.ID,
			FileId:      "movie-mp4-2",
			PickCode:    "pick-mp4-2",
			Path:        "/remote",
			FileName:    "Movie.mp4",
			RefreshEmby: true,
		},
	})
	if err != nil {
		t.Fatalf("删除最后版本 MP4 失败：%v", err)
	}
	if !res.Changed || refreshCount != 2 {
		t.Fatalf("删除最后版本应标记变更并触发刷新：changed=%v refreshCount=%d", res.Changed, refreshCount)
	}
	if _, err := os.Stat(strmPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("删除最后一个版本后应真正删除 Movie.strm，stat err=%v", err)
	}
}

func TestDeleteUnboundGeneratedFileSkipsOtherVersion(t *testing.T) {
	account, _ := setupPipelineConcurrentTestDB(t)
	localStrmRoot := t.TempDir()
	rule := &models.DirectoryUploadRule{
		SyncPathId:          nil,
		AccountId:           account.ID,
		Name:                "未绑定同名保护测试规则",
		SourceType:          models.SourceType115,
		Enabled:             true,
		MonitorPath:         t.TempDir(),
		RemoteRootPath:      "/unbound_multi",
		StrmEnabled:         true,
		LocalStrmPath:       localStrmRoot,
		RefreshMediaServers: true,
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatal(err)
	}

	resolver := NewStrmPathResolver(models.SourceType115, rule.RemoteRootPath, localStrmRoot, nil)
	targetLocal, _ := resolver.ResolveLocalPath("/unbound_multi/Movies", "Movie.mkv", true, nil, "")
	mkvContent := "http://qms.local/115/url/video.mkv?pickcode=pick-mkv"
	if err := NewStrmWriter().WriteAtomic(targetLocal, mkvContent, 1700000900); err != nil {
		t.Fatal(err)
	}

	var refreshCalls int
	service := NewStrmGenerationService()
	service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		return []models.EmbyRefreshTarget{{MediaServerType: models.MediaServerEmby, ServerID: "srv-ub", TargetType: models.EmbyRefreshTargetTypeLibrary, FallbackLibraryId: "lib-ub"}}, nil
	}
	service.requestEmbyRefreshTargets = func(_ uint, _ []models.EmbyRefreshTarget) error {
		refreshCalls++
		return nil
	}
	service.acquireRefreshSubmission = func(context.Context) (func(), error) { return func() {}, nil }

	// 删除不同版本 MP4：现有 STRM 指向 MKV，应跳过删除并保留播放入口。
	res, err := service.deleteUnboundGeneratedFile(context.Background(), &models.StrmGenerationTask{
		Source:                models.StrmGenerationSourceWebhook,
		TaskType:              models.StrmGenerationTaskTypeFileDelete,
		DirectoryUploadRuleId: models.UintPtr(rule.ID),
		AccountId:             account.ID,
		PickCode:              "pick-mp4",
		Path:                  "/unbound_multi/Movies",
		FileName:              "Movie.mp4",
		RefreshEmby:           true,
	})
	if err != nil {
		t.Fatalf("未绑定删除其他版本失败：%v", err)
	}
	if res.Changed || res.SkipReason == "" || refreshCalls != 0 {
		t.Fatalf("应跳过删除且不刷新：changed=%v skip=%q refreshCalls=%d", res.Changed, res.SkipReason, refreshCalls)
	}
	raw, err := os.ReadFile(targetLocal)
	if err != nil || string(raw) != mkvContent {
		t.Fatalf("现有 MKV STRM 不应被误删：raw=%q err=%v", string(raw), err)
	}

	// 删除匹配版本 MKV：应真正删除。
	res, err = service.deleteUnboundGeneratedFile(context.Background(), &models.StrmGenerationTask{
		Source:                models.StrmGenerationSourceWebhook,
		TaskType:              models.StrmGenerationTaskTypeFileDelete,
		DirectoryUploadRuleId: models.UintPtr(rule.ID),
		AccountId:             account.ID,
		PickCode:              "pick-mkv",
		Path:                  "/unbound_multi/Movies",
		FileName:              "Movie.mkv",
		RefreshEmby:           true,
	})
	if err != nil {
		t.Fatalf("未绑定删除匹配版本失败：%v", err)
	}
	if !res.Changed || refreshCalls != 1 {
		t.Fatalf("删除匹配版本应成功并触发刷新：changed=%v refreshCalls=%d", res.Changed, refreshCalls)
	}
	if _, err := os.Stat(targetLocal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("匹配版本删除后 STRM 应不存在，stat err=%v", err)
	}
}

func TestManualFileStrmOpenListPreservesSignWithoutDetailLookup(t *testing.T) {
	setupPipelineConcurrentTestDB(t)
	openListAccount := &models.Account{
		Name:       "openlist-manual-test",
		SourceType: models.SourceTypeOpenList,
		BaseUrl:    "http://openlist.local:5244",
	}
	if err := db.Db.Create(openListAccount).Error; err != nil {
		t.Fatal(err)
	}

	targetDir := t.TempDir()
	task, reused, err := EnqueueManualFileStrmTask(context.Background(), ManualFileStrmEnqueueRequest{
		AccountID:      openListAccount.ID,
		SourceType:     models.SourceTypeOpenList,
		LocalTargetDir: targetDir,
		FileID:         "/Movies/Action/hero.mkv",
		ParentID:       "/Movies/Action",
		PickCode:       "openlist-sign-xyz",
		Path:           "/Movies/Action",
		FileName:       "hero.mkv",
		FileSize:       4096,
		Mtime:          1700001234,
	})
	if err != nil {
		t.Fatalf("EnqueueManualFileStrmTask failed: %v", err)
	}
	if reused {
		t.Fatal("首次入队不应复用")
	}

	service := NewStrmGenerationService()
	service.detailByFileID = func(context.Context, *SyncStrm, string) (*SyncFileCache, error) {
		t.Fatal("元数据齐全的 OpenList 手动单文件任务不应回查远端详情")
		return nil, nil
	}

	res, err := service.Generate(context.Background(), StrmGenerationInput{Task: task})
	if err != nil || !res.Changed {
		t.Fatalf("生成 OpenList 手动单文件 STRM 失败：res=%+v err=%v", res, err)
	}

	strmPath := filepath.Join(targetDir, "Movies", "Action", "hero.strm")
	raw, err := os.ReadFile(strmPath)
	if err != nil {
		t.Fatalf("读取生成的 OpenList STRM 失败：%v", err)
	}
	parsed, err := ParseStrmContent(string(raw))
	if err != nil {
		t.Fatalf("解析生成的 OpenList STRM 失败：%v", err)
	}
	wantURL := "http://openlist.local:5244/d/Movies/Action/hero.mkv?sign=openlist-sign-xyz"
	if gotURL := strings.TrimSpace(string(raw)); gotURL != wantURL {
		t.Fatalf("OpenList STRM 应指向账号地址而非全局 strm_base_url：got=%q want=%q", gotURL, wantURL)
	}
	if parsed.BaseUrl != openListAccount.BaseUrl || parsed.Sign != "openlist-sign-xyz" {
		t.Fatalf("OpenList STRM 应携带账号地址与完整签名，got=%q base=%q sign=%q", string(raw), parsed.BaseUrl, parsed.Sign)
	}
}

func TestGenerationOpenListStrmContentMatchingBoundaries(t *testing.T) {
	cases := []struct {
		name      string
		rawURL    string
		baseURL   string
		fileID    string
		fileName  string
		wantOther bool
	}{
		{
			name:      "root_same_file",
			rawURL:    "http://openlist.local:5244/d/Movies/Movie.mkv?sign=s1",
			baseURL:   "http://openlist.local:5244",
			fileID:    "/Movies/Movie.mkv",
			fileName:  "Movie.mkv",
			wantOther: false,
		},
		{
			name:      "reverse_proxy_subpath_same_file",
			rawURL:    "https://nas.example.com/alist/d/Movies/Movie.mkv?sign=s1",
			baseURL:   "https://nas.example.com/alist",
			fileID:    "/Movies/Movie.mkv",
			fileName:  "Movie.mkv",
			wantOther: false,
		},
		{
			name:      "nested_subpath_and_remote_dir_named_d",
			rawURL:    "https://nas.example.com/apps/openlist/d/Movies/d/Movie.mkv?sign=s1",
			baseURL:   "https://nas.example.com/apps/openlist/",
			fileID:    "/Movies/d/Movie.mkv",
			fileName:  "Movie.mkv",
			wantOther: false,
		},
		{
			name:      "subpath_containing_d_segment",
			rawURL:    "https://nas.example.com/d/openlist/d/Movies/Movie.mkv?sign=s1",
			baseURL:   "https://nas.example.com/d/openlist",
			fileID:    "/Movies/Movie.mkv",
			fileName:  "Movie.mkv",
			wantOther: false,
		},
		{
			name:      "root_with_top_dir_named_d",
			rawURL:    "https://nas.example.com/d/d/Movies/Movie.mkv?sign=s1",
			baseURL:   "https://nas.example.com",
			fileID:    "/d/Movies/Movie.mkv",
			fileName:  "Movie.mkv",
			wantOther: false,
		},
		{
			name:      "root_base_detects_other_file_nested_under_d",
			rawURL:    "https://nas.example.com/d/archive/d/Movies/Movie.mkv?sign=s1",
			baseURL:   "https://nas.example.com",
			fileID:    "/Movies/Movie.mkv",
			fileName:  "Movie.mkv",
			wantOther: true,
		},
		{
			name:      "subpath_different_dir_same_filename",
			rawURL:    "https://nas.example.com/alist/d/Movies/SubB/Movie.mkv?sign=s1",
			baseURL:   "https://nas.example.com/alist",
			fileID:    "/Movies/SubA/Movie.mkv",
			fileName:  "Movie.mkv",
			wantOther: true,
		},
		{
			name:      "subpath_different_extension",
			rawURL:    "https://nas.example.com/alist/d/Movies/Movie.mp4?sign=s2",
			baseURL:   "https://nas.example.com/alist",
			fileID:    "/Movies/Movie.mkv",
			fileName:  "Movie.mkv",
			wantOther: true,
		},
		{
			name:      "empty_base_url_fallback_subpath_with_d_dir",
			rawURL:    "https://nas.example.com/alist/d/Movies/d/Movie.mkv?sign=s1",
			baseURL:   "",
			fileID:    "/Movies/d/Movie.mkv",
			fileName:  "Movie.mkv",
			wantOther: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotOther, reason := strmContentExplicitlyPointsToOtherFile(
				tc.rawURL, models.SourceTypeOpenList, tc.fileID, "", tc.fileName, "", tc.baseURL,
			)
			if gotOther != tc.wantOther {
				t.Fatalf("strmContentExplicitlyPointsToOtherFile() = (%v, %q), want %v", gotOther, reason, tc.wantOther)
			}
		})
	}
}

func TestGenerationOpenListSubpathDeleteAndMultiVersionSwitch(t *testing.T) {
	setupPipelineConcurrentTestDB(t)
	openListAccount := &models.Account{
		Name:       "openlist-subpath",
		SourceType: models.SourceTypeOpenList,
		BaseUrl:    "https://openlist.local/alist",
	}
	if err := db.Db.Create(openListAccount).Error; err != nil {
		t.Fatal(err)
	}

	t.Run("未绑定反代子路径OpenList删除正常清理", func(t *testing.T) {
		localStrmRoot := t.TempDir()
		rule := &models.DirectoryUploadRule{
			SyncPathId:          nil,
			AccountId:           openListAccount.ID,
			Name:                "openlist-subpath-unbound",
			SourceType:          models.SourceTypeOpenList,
			Enabled:             true,
			MonitorPath:         t.TempDir(),
			RemoteRootPath:      "/unbound_ol",
			StrmEnabled:         true,
			LocalStrmPath:       localStrmRoot,
			RefreshMediaServers: false,
		}
		if err := db.Db.Create(rule).Error; err != nil {
			t.Fatal(err)
		}

		resolver := NewStrmPathResolver(models.SourceTypeOpenList, rule.RemoteRootPath, localStrmRoot, nil)
		targetLocal, _ := resolver.ResolveLocalPath("/unbound_ol/Movies/d", "Movie.mkv", true, nil, "")
		strmURL := cloudtypes.MakeOpenListUrl(openListAccount.BaseUrl, "sign-mkv", "/unbound_ol/Movies/d/Movie.mkv")
		if err := NewStrmWriter().WriteAtomic(targetLocal, strmURL, 1700000900); err != nil {
			t.Fatal(err)
		}

		service := NewStrmGenerationService()
		res, err := service.deleteUnboundGeneratedFile(context.Background(), &models.StrmGenerationTask{
			Source:                models.StrmGenerationSourceWebhook,
			TaskType:              models.StrmGenerationTaskTypeFileDelete,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			AccountId:             openListAccount.ID,
			FileId:                "/unbound_ol/Movies/d/Movie.mkv",
			Path:                  "/unbound_ol/Movies/d",
			FileName:              "Movie.mkv",
		})
		if err != nil {
			t.Fatalf("未绑定 OpenList 反代子路径删除失败：%v", err)
		}
		if !res.Changed || res.SkipReason != "" {
			t.Fatalf("应删除反代子路径下的 STRM：changed=%v skip=%q", res.Changed, res.SkipReason)
		}
		if _, err := os.Stat(targetLocal); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("目标 STRM 应已删除，stat err=%v", err)
		}
	})

	t.Run("绑定反代子路径OpenList同名多版本删除当前版本切换重写为剩余版本", func(t *testing.T) {
		olSyncPath := &models.SyncPath{
			AccountId:    openListAccount.ID,
			SourceType:   models.SourceTypeOpenList,
			LocalPath:    t.TempDir(),
			RemotePath:   "/media",
			CustomConfig: true,
			SyncPathStrm: models.SyncPathStrm{
				VideoExtArr: []string{".mkv", ".mp4"},
				MetaExtArr:  []string{".nfo"},
			},
		}
		olSyncPath.SyncPathStrm = *olSyncPath.SyncPathStrm.EncodeArr()
		if err := db.Db.Create(olSyncPath).Error; err != nil {
			t.Fatal(err)
		}

		strmPath := filepath.ToSlash(filepath.Join(olSyncPath.LocalPath, "media", "Movies", "Movie.strm"))
		mkvURL := cloudtypes.MakeOpenListUrl(openListAccount.BaseUrl, "sign-mkv", "/media/Movies/Movie.mkv")
		if err := NewStrmWriter().WriteAtomic(strmPath, mkvURL, 1700000200); err != nil {
			t.Fatal(err)
		}

		mkvRow := &models.SyncFile{
			AccountId:     openListAccount.ID,
			SyncPathId:    olSyncPath.ID,
			SourceType:    models.SourceTypeOpenList,
			FileId:        "/media/Movies/Movie.mkv",
			ParentId:      "/media/Movies",
			RemoteDirPath: "/media/Movies",
			FileName:      "Movie.mkv",
			OpenlistSign:  "sign-mkv",
			ModifiedAt:    1700000200_000,
			LocalFilePath: strmPath,
			IsVideo:       true,
		}
		mp4Row := &models.SyncFile{
			AccountId:     openListAccount.ID,
			SyncPathId:    olSyncPath.ID,
			SourceType:    models.SourceTypeOpenList,
			FileId:        "/media/Movies/Movie.mp4",
			RemoteDirPath: "/media/Movies",
			FileName:      "Movie.mp4",
			OpenlistSign:  "sign-mp4",
			ModifiedAt:    1700000100_000,
			LocalFilePath: strmPath,
			IsVideo:       true,
		}
		if err := db.Db.Create(mkvRow).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Create(mp4Row).Error; err != nil {
			t.Fatal(err)
		}

		service := NewStrmGenerationService()
		res, err := service.Generate(context.Background(), StrmGenerationInput{
			Task: &models.StrmGenerationTask{
				Source:     models.StrmGenerationSourceWebhook,
				TaskType:   models.StrmGenerationTaskTypeFileDelete,
				SyncPathId: olSyncPath.ID,
				AccountId:  openListAccount.ID,
				FileId:     "/media/Movies/Movie.mkv",
				Path:       "/media/Movies",
				FileName:   "Movie.mkv",
			},
		})
		if err != nil {
			t.Fatalf("删除当前 OpenList 版本 MKV 失败：%v", err)
		}
		if !res.Changed {
			t.Fatalf("删除当前版本应切换重写 STRM，got changed=%v", res.Changed)
		}
		rawAfter, err := os.ReadFile(strmPath)
		if err != nil {
			t.Fatalf("读取重写后的 OpenList STRM 失败：%v", err)
		}
		wantAfter := cloudtypes.MakeOpenListUrl(openListAccount.BaseUrl, "sign-mp4", "/media/Movies/Movie.mp4")
		if gotAfter := strings.TrimSpace(string(rawAfter)); gotAfter != wantAfter {
			t.Fatalf("应切换重写为剩余 MP4 版本：got=%q want=%q", gotAfter, wantAfter)
		}
	})
}

func TestGenerationBoundOpenListPreservesSignWithoutDetailLookup(t *testing.T) {
	setupPipelineConcurrentTestDB(t)
	openListAccount := &models.Account{
		Name:       "openlist-bound-sign",
		SourceType: models.SourceTypeOpenList,
		BaseUrl:    "https://openlist.local/alist",
	}
	if err := db.Db.Create(openListAccount).Error; err != nil {
		t.Fatal(err)
	}
	olSyncPath := &models.SyncPath{
		AccountId:    openListAccount.ID,
		SourceType:   models.SourceTypeOpenList,
		LocalPath:    t.TempDir(),
		RemotePath:   "/media",
		CustomConfig: true,
		SyncPathStrm: models.SyncPathStrm{
			VideoExtArr: []string{".mkv", ".mp4"},
			MetaExtArr:  []string{".nfo"},
		},
	}
	olSyncPath.SyncPathStrm = *olSyncPath.SyncPathStrm.EncodeArr()
	if err := db.Db.Create(olSyncPath).Error; err != nil {
		t.Fatal(err)
	}

	service := NewStrmGenerationService()
	service.detailByFileID = func(context.Context, *SyncStrm, string) (*SyncFileCache, error) {
		t.Fatal("元数据齐全的绑定 OpenList 任务不应补查远端详情")
		return nil, nil
	}
	service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) {
		return true, nil
	}
	service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		return nil, nil
	}

	task := &models.StrmGenerationTask{
		Source:     models.StrmGenerationSourceWebhook,
		TaskType:   models.StrmGenerationTaskTypeFile,
		SyncPathId: olSyncPath.ID,
		AccountId:  openListAccount.ID,
		FileId:     "/media/Movies/hero.mkv",
		ParentId:   "/media/Movies",
		PickCode:   "bound-openlist-sign-999",
		Path:       "/media/Movies",
		FileName:   "hero.mkv",
		FileSize:   4096,
		Mtime:      1700001234,
	}
	res, err := service.Generate(context.Background(), StrmGenerationInput{Task: task})
	if err != nil || !res.Changed {
		t.Fatalf("生成绑定 OpenList STRM 失败：res=%+v err=%v", res, err)
	}

	strmPath := filepath.Join(olSyncPath.LocalPath, "media", "Movies", "hero.strm")
	raw, err := os.ReadFile(strmPath)
	if err != nil {
		t.Fatalf("读取生成的绑定 OpenList STRM 失败：%v", err)
	}
	wantURL := "https://openlist.local/alist/d/media/Movies/hero.mkv?sign=bound-openlist-sign-999"
	if gotURL := strings.TrimSpace(string(raw)); gotURL != wantURL {
		t.Fatalf("绑定 OpenList STRM 签名或地址异常：got=%q want=%q", gotURL, wantURL)
	}

	var saved models.SyncFile
	if err := db.Db.Where("sync_path_id = ? AND file_id = ?", olSyncPath.ID, "/media/Movies/hero.mkv").First(&saved).Error; err != nil {
		t.Fatalf("查询 sync_files 记录失败：%v", err)
	}
	if saved.OpenlistSign != "bound-openlist-sign-999" {
		t.Fatalf("sync_files.openlist_sign = %q，期望 %q", saved.OpenlistSign, "bound-openlist-sign-999")
	}
}

func TestUnboundRuleHonorsTaskRefreshSnapshotForUpsertAndDelete(t *testing.T) {
	account, _ := setupPipelineConcurrentTestDB(t)
	localStrmRoot := t.TempDir()
	rule := &models.DirectoryUploadRule{
		SyncPathId:          nil,
		AccountId:           account.ID,
		Name:                "未绑定刷新快照规则",
		SourceType:          models.SourceType115,
		Enabled:             true,
		MonitorPath:         t.TempDir(),
		RemoteRootPath:      "/unbound_snap",
		RemoteRootId:        "root-snap",
		StrmEnabled:         true,
		LocalStrmPath:       localStrmRoot,
		CustomStrmConfig:    true,
		StrmBaseURL:         "http://qms.local:12333",
		StrmUrlPathMode:     2,
		VideoExtsJSON:       `[".mkv"]`,
		RefreshMediaServers: true, // 规则默认开启刷新，不应覆盖任务快照 RefreshEmby=false
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatal(err)
	}

	var resolveCalls, submitCalls int
	service := NewStrmGenerationService()
	service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		resolveCalls++
		return []models.EmbyRefreshTarget{{
			MediaServerType:   models.MediaServerEmby,
			ServerID:          "srv-snap",
			TargetType:        models.EmbyRefreshTargetTypeLibrary,
			FallbackLibraryId: "lib-snap",
		}}, nil
	}
	service.requestEmbyRefreshTargets = func(_ uint, _ []models.EmbyRefreshTarget) error {
		submitCalls++
		return nil
	}
	service.acquireRefreshSubmission = func(context.Context) (func(), error) { return func() {}, nil }

	// 1. Webhook upsert with RefreshEmby=false must NOT refresh even though rule.RefreshMediaServers=true.
	upsertRes, err := service.Generate(context.Background(), StrmGenerationInput{
		Task: &models.StrmGenerationTask{
			Source:                models.StrmGenerationSourceWebhook,
			TaskType:              models.StrmGenerationTaskTypeFile,
			SyncPathId:            0,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			AccountId:             account.ID,
			FileId:                "snap-1",
			ParentId:              "root-snap",
			PickCode:              "pick-snap-1",
			Path:                  "/unbound_snap/Show",
			FileName:              "ep01.mkv",
			FileSize:              10240,
			Sha1:                  "sha-snap-1",
			Mtime:                 1700001000_000,
			RefreshEmby:           false,
		},
	})
	if err != nil || !upsertRes.Changed {
		t.Fatalf("未绑定 upsert 失败：res=%+v err=%v", upsertRes, err)
	}
	if resolveCalls != 0 || submitCalls != 0 || upsertRes.RefreshSubmitted {
		t.Fatalf("RefreshEmby=false 不应触发解析或刷新：resolve=%d submit=%d submitted=%v", resolveCalls, submitCalls, upsertRes.RefreshSubmitted)
	}

	// 2. Webhook delete with RefreshEmby=false must delete STRM without resolving or submitting refresh.
	delRes, err := service.deleteUnboundGeneratedFile(context.Background(), &models.StrmGenerationTask{
		Source:                models.StrmGenerationSourceWebhook,
		TaskType:              models.StrmGenerationTaskTypeFileDelete,
		SyncPathId:            0,
		DirectoryUploadRuleId: models.UintPtr(rule.ID),
		AccountId:             account.ID,
		FileId:                "snap-1",
		PickCode:              "pick-snap-1",
		Path:                  "/unbound_snap/Show",
		FileName:              "ep01.mkv",
		RefreshEmby:           false,
	})
	if err != nil || !delRes.Changed {
		t.Fatalf("未绑定 delete 失败：res=%+v err=%v", delRes, err)
	}
	if resolveCalls != 0 || submitCalls != 0 || delRes.RefreshSubmitted {
		t.Fatalf("delete RefreshEmby=false 不应触发解析或刷新：resolve=%d submit=%d submitted=%v", resolveCalls, submitCalls, delRes.RefreshSubmitted)
	}

	// 3. Directory upload task with RefreshEmby=true MUST refresh.
	uploadRes, err := service.Generate(context.Background(), StrmGenerationInput{
		Task: &models.StrmGenerationTask{
			Source:                models.StrmGenerationSourceUploadCompleted,
			TaskType:              models.StrmGenerationTaskTypeFile,
			SyncPathId:            0,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			AccountId:             account.ID,
			FileId:                "snap-2",
			ParentId:              "root-snap",
			PickCode:              "pick-snap-2",
			Path:                  "/unbound_snap/Show",
			FileName:              "ep02.mkv",
			FileSize:              10240,
			Sha1:                  "sha-snap-2",
			Mtime:                 1700001001_000,
			RefreshEmby:           true,
		},
	})
	if err != nil || !uploadRes.Changed || !uploadRes.RefreshSubmitted || resolveCalls != 1 || submitCalls != 1 {
		t.Fatalf("RefreshEmby=true 应触发一次刷新：res=%+v resolve=%d submit=%d err=%v", uploadRes, resolveCalls, submitCalls, err)
	}
}

func TestDeleteUnboundPreResolvesRefreshTargetsAndPreservesFileOnResolutionError(t *testing.T) {
	account, _ := setupPipelineConcurrentTestDB(t)
	localStrmRoot := t.TempDir()
	rule := &models.DirectoryUploadRule{
		SyncPathId:          nil,
		AccountId:           account.ID,
		Name:                "未绑定预解析删除测试规则",
		SourceType:          models.SourceType115,
		Enabled:             true,
		MonitorPath:         t.TempDir(),
		RemoteRootPath:      "/unbound_preresolve",
		StrmEnabled:         true,
		LocalStrmPath:       localStrmRoot,
		RefreshMediaServers: true,
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatal(err)
	}

	resolver := NewStrmPathResolver(models.SourceType115, rule.RemoteRootPath, localStrmRoot, nil)
	targetLocal, _ := resolver.ResolveLocalPath("/unbound_preresolve/Show", "ep01.mkv", true, nil, "")
	strmContent := "http://qms.local/115/url/video.mkv?pickcode=pick-ep01"
	if err := NewStrmWriter().WriteAtomic(targetLocal, strmContent, 1700001200_000); err != nil {
		t.Fatal(err)
	}

	failResolve := true
	var lockFreeDuringResolve bool
	var submitCount int
	service := NewStrmGenerationService()
	service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		if unlock, ok := defaultStrmTargetLockTable.TryLock(targetLocal); ok {
			lockFreeDuringResolve = true
			unlock()
		}
		if failResolve {
			return nil, errors.New("media server config unavailable")
		}
		return []models.EmbyRefreshTarget{{
			MediaServerType:   models.MediaServerEmby,
			ServerID:          "srv-pre",
			TargetType:        models.EmbyRefreshTargetTypeLibrary,
			FallbackLibraryId: "lib-pre",
		}}, nil
	}
	service.requestEmbyRefreshTargets = func(_ uint, _ []models.EmbyRefreshTarget) error {
		submitCount++
		return nil
	}
	service.acquireRefreshSubmission = func(context.Context) (func(), error) { return func() {}, nil }

	// 1. 解析失败时跳过其他版本（不触发删盘）应干净返回跳过，不误报解析错误。
	skipRes, err := service.deleteUnboundGeneratedFile(context.Background(), &models.StrmGenerationTask{
		Source:                models.StrmGenerationSourceWebhook,
		TaskType:              models.StrmGenerationTaskTypeFileDelete,
		DirectoryUploadRuleId: models.UintPtr(rule.ID),
		AccountId:             account.ID,
		PickCode:              "pick-other",
		Path:                  "/unbound_preresolve/Show",
		FileName:              "ep01.mp4",
		RefreshEmby:           true,
	})
	if err != nil || skipRes.Changed || skipRes.SkipReason == "" {
		t.Fatalf("跳过其他版本不应受预解析错误影响：res=%+v err=%v", skipRes, err)
	}

	// 2. 命中目标且预解析失败时，返回错误并保留本地 STRM 文件，确保重试可恢复。
	delTask := &models.StrmGenerationTask{
		Source:                models.StrmGenerationSourceWebhook,
		TaskType:              models.StrmGenerationTaskTypeFileDelete,
		DirectoryUploadRuleId: models.UintPtr(rule.ID),
		AccountId:             account.ID,
		PickCode:              "pick-ep01",
		Path:                  "/unbound_preresolve/Show",
		FileName:              "ep01.mkv",
		RefreshEmby:           true,
	}
	if _, err := service.deleteUnboundGeneratedFile(context.Background(), delTask); err == nil {
		t.Fatal("刷新目标预解析失败时应返回错误")
	}
	if !lockFreeDuringResolve {
		t.Fatal("刷新目标预解析必须在文件路径锁外执行")
	}
	if raw, readErr := os.ReadFile(targetLocal); readErr != nil || string(raw) != strmContent {
		t.Fatalf("预解析失败时本地 STRM 文件必须保持完整：raw=%q err=%v", string(raw), readErr)
	}
	if submitCount != 0 {
		t.Fatalf("预解析失败不应提交刷新：submitCount=%d", submitCount)
	}

	// 3. 解析恢复后重试：成功删除本地 STRM 并提交媒体库刷新。
	failResolve = false
	retryRes, err := service.deleteUnboundGeneratedFile(context.Background(), delTask)
	if err != nil || !retryRes.Changed || !retryRes.RefreshSubmitted || submitCount != 1 {
		t.Fatalf("恢复后重试应删除文件并刷新：res=%+v submitCount=%d err=%v", retryRes, submitCount, err)
	}
	if _, err := os.Stat(targetLocal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("重试成功后本地 STRM 应已删除：err=%v", err)
	}

	// 4. 幂等重复删除（文件已不存在），即使解析失败也应干净返回 Changed=false、无错误、无刷新。
	failResolve = true
	idempotentRes, err := service.deleteUnboundGeneratedFile(context.Background(), delTask)
	if err != nil || idempotentRes.Changed || idempotentRes.RefreshSubmitted || submitCount != 1 {
		t.Fatalf("幂等重复删除应干净返回：res=%+v submitCount=%d err=%v", idempotentRes, submitCount, err)
	}
}

func TestBound115StaleFileDeletePreservesLiveReplacement(t *testing.T) {
	account, syncPath := setupPipelineConcurrentTestDB(t)
	service := NewStrmGenerationService()
	var refreshCount int
	service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		return []models.EmbyRefreshTarget{{
			MediaServerType:   models.MediaServerEmby,
			ServerID:          "srv-115-stale",
			TargetType:        models.EmbyRefreshTargetTypeLibrary,
			SyncPathID:        sf.SyncPathId,
			FallbackLibraryId: "lib-115",
		}}, nil
	}
	service.requestEmbyRefreshTargets = func(syncPathID uint, targets []models.EmbyRefreshTarget) error {
		if syncPathID == syncPath.ID && len(targets) == 1 {
			refreshCount++
		}
		return nil
	}
	service.acquireRefreshSubmission = func(context.Context) (func(), error) { return func() {}, nil }

	cfg115 := configFromSyncPathDefaults(syncPath, loadStrmDefaultsSnapshot())
	builder := NewStrmContentBuilder(models.SourceType115, cfg115.StrmBaseUrl, cfg115.StrmUrlNeedPath, account)

	t.Run("single_version_replacement_and_empty_ledger_guard", func(t *testing.T) {
		refreshCount = 0
		strmPath := filepath.ToSlash(filepath.Join(syncPath.LocalPath, "remote", "Single115.strm"))
		liveCache := &SyncFileCache{
			SourceType: models.SourceType115,
			FileId:     "115-new-id",
			PickCode:   "pc-115-new",
			Path:       "/remote",
			FileName:   "Single115.mkv",
			MTime:      1700000200_000,
			IsVideo:    true,
		}
		liveContent, err := builder.Build(liveCache)
		if err != nil {
			t.Fatal(err)
		}
		if err := NewStrmWriter().WriteAtomic(strmPath, liveContent, liveCache.MTime); err != nil {
			t.Fatal(err)
		}
		liveRow := &models.SyncFile{
			AccountId:      account.ID,
			SyncPathId:     syncPath.ID,
			SourceType:     models.SourceType115,
			FileId:         "115-new-id",
			V115PickCode:   "pc-115-new",
			RemoteObjectId: "115-new-id",
			RemoteDirPath:  "/remote",
			FileName:       "Single115.mkv",
			ModifiedAt:     1700000200_000,
			LocalFilePath:  strmPath,
			IsVideo:        true,
		}
		if err := db.Db.Create(liveRow).Error; err != nil {
			t.Fatal(err)
		}

		// 1. 迟到的旧文件删除（file_id + pick_code 均冲突）：保留存活 STRM 与 sync_files 行，不触发刷新。
		res, err := service.Generate(context.Background(), StrmGenerationInput{
			Task: &models.StrmGenerationTask{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  syncPath.ID,
				AccountId:   account.ID,
				FileId:      "115-old-id",
				PickCode:    "pc-115-old",
				Path:        "/remote",
				FileName:    "Single115.mkv",
				RefreshEmby: true,
			},
		})
		if err != nil {
			t.Fatalf("stale 115 file_delete error: %v", err)
		}
		if res.Changed || res.SkipReason == "" || refreshCount != 0 {
			t.Fatalf("stale 115 delete should keep live replacement: res=%+v refreshCount=%d", res, refreshCount)
		}
		raw, err := os.ReadFile(strmPath)
		if err != nil || strings.TrimSpace(string(raw)) != liveContent {
			t.Fatalf("live 115 STRM should remain intact: raw=%q err=%v", string(raw), err)
		}
		var liveCount int64
		if err := db.Db.Model(&models.SyncFile{}).Where("id = ?", liveRow.ID).Count(&liveCount).Error; err != nil {
			t.Fatal(err)
		}
		if liveCount != 1 {
			t.Fatalf("live 115 sync_files row should remain intact, count=%d", liveCount)
		}

		// 2. 迟到的旧文件删除仅携带 file_id（无 pick_code）：仍不得删除存活行或重写存活 STRM。
		resOnlyID, err := service.Generate(context.Background(), StrmGenerationInput{
			Task: &models.StrmGenerationTask{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  syncPath.ID,
				AccountId:   account.ID,
				FileId:      "115-old-id",
				Path:        "/remote",
				FileName:    "Single115.mkv",
				RefreshEmby: true,
			},
		})
		if err != nil {
			t.Fatalf("stale 115 file_id-only delete error: %v", err)
		}
		if resOnlyID.Changed || refreshCount != 0 {
			t.Fatalf("stale 115 file_id-only delete should not change or refresh: res=%+v refreshCount=%d", resOnlyID, refreshCount)
		}
		if raw, readErr := os.ReadFile(strmPath); readErr != nil || strings.TrimSpace(string(raw)) != liveContent {
			t.Fatalf("live 115 STRM should remain unchanged after file_id-only stale delete: raw=%q err=%v", string(raw), readErr)
		}
		if err := db.Db.Model(&models.SyncFile{}).Where("id = ?", liveRow.ID).Count(&liveCount).Error; err != nil || liveCount != 1 {
			t.Fatalf("live 115 sync_files row should remain intact after file_id-only stale delete: count=%d err=%v", liveCount, err)
		}

		// 3. 若旧行仍留在新行之后（新行 ID 更小），按路径 + 旧 pick_code 删除应跳过冲突新行、只清理旧行并保留存活 STRM。
		staleRow := &models.SyncFile{
			AccountId:      account.ID,
			SyncPathId:     syncPath.ID,
			SourceType:     models.SourceType115,
			FileId:         "115-old-id",
			V115PickCode:   "pc-115-old",
			RemoteObjectId: "115-old-id",
			RemoteDirPath:  "/remote",
			FileName:       "Single115.mkv",
			ModifiedAt:     1700000100_000,
			LocalFilePath:  strmPath,
			IsVideo:        true,
		}
		if err := db.Db.Create(staleRow).Error; err != nil {
			t.Fatal(err)
		}
		resCleanupOld, err := service.Generate(context.Background(), StrmGenerationInput{
			Task: &models.StrmGenerationTask{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  syncPath.ID,
				AccountId:   account.ID,
				PickCode:    "pc-115-old",
				Path:        "/remote",
				FileName:    "Single115.mkv",
				RefreshEmby: true,
			},
		})
		if err != nil {
			t.Fatalf("cleanup old shadowed 115 row error: %v", err)
		}
		if resCleanupOld.Changed || refreshCount != 0 {
			t.Fatalf("cleaning stale 115 row while live STRM points to new version should not refresh: res=%+v refreshCount=%d", resCleanupOld, refreshCount)
		}
		var staleCount int64
		if err := db.Db.Model(&models.SyncFile{}).Where("id = ?", staleRow.ID).Count(&staleCount).Error; err != nil || staleCount != 0 {
			t.Fatalf("stale 115 row should be removed, count=%d err=%v", staleCount, err)
		}
		if err := db.Db.Model(&models.SyncFile{}).Where("id = ?", liveRow.ID).Count(&liveCount).Error; err != nil || liveCount != 1 {
			t.Fatalf("live 115 row must survive stale row cleanup, count=%d err=%v", liveCount, err)
		}

		// 4. sync_files 无记录（len(remainingRows)==0）但磁盘 STRM 指向 pc-115-new：迟到的 pc-115-old 删除不得误删磁盘文件。
		if err := db.Db.Delete(&models.SyncFile{}, liveRow.ID).Error; err != nil {
			t.Fatal(err)
		}
		resNoRow, err := service.Generate(context.Background(), StrmGenerationInput{
			Task: &models.StrmGenerationTask{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  syncPath.ID,
				AccountId:   account.ID,
				FileId:      "115-old-id",
				PickCode:    "pc-115-old",
				Path:        "/remote",
				FileName:    "Single115.mkv",
				RefreshEmby: true,
			},
		})
		if err != nil {
			t.Fatalf("stale delete with empty ledger error: %v", err)
		}
		if resNoRow.Changed || resNoRow.SkipReason == "" || refreshCount != 0 {
			t.Fatalf("empty-ledger stale delete should preserve STRM pointing to another pickcode: res=%+v refreshCount=%d", resNoRow, refreshCount)
		}
		if raw, readErr := os.ReadFile(strmPath); readErr != nil || strings.TrimSpace(string(raw)) != liveContent {
			t.Fatalf("STRM should remain intact when remainingRows is empty and pickcode differs: raw=%q err=%v", string(raw), readErr)
		}

		// 5. 真正匹配存活版本的删除（无冲突）必须正常删盘并刷新。
		resGenuine, err := service.Generate(context.Background(), StrmGenerationInput{
			Task: &models.StrmGenerationTask{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  syncPath.ID,
				AccountId:   account.ID,
				FileId:      "115-new-id",
				PickCode:    "pc-115-new",
				Path:        "/remote",
				FileName:    "Single115.mkv",
				RefreshEmby: true,
			},
		})
		if err != nil || !resGenuine.Changed || refreshCount != 1 {
			t.Fatalf("genuine 115 delete should remove STRM and refresh: res=%+v refreshCount=%d err=%v", resGenuine, refreshCount, err)
		}
		if _, err := os.Stat(strmPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("STRM should be deleted after genuine delete, stat err=%v", err)
		}
	})

	t.Run("multi_version_folder_replacement_and_genuine_fallback", func(t *testing.T) {
		refreshCount = 0
		strmPath := filepath.ToSlash(filepath.Join(syncPath.LocalPath, "remote", "Multi115.strm"))
		liveMKV := &SyncFileCache{
			SourceType: models.SourceType115,
			FileId:     "115-mkv-new",
			PickCode:   "pc-mkv-new",
			Path:       "/remote",
			FileName:   "Multi115.mkv",
			MTime:      1700000300_000,
			IsVideo:    true,
		}
		liveContent, err := builder.Build(liveMKV)
		if err != nil {
			t.Fatal(err)
		}
		if err := NewStrmWriter().WriteAtomic(strmPath, liveContent, liveMKV.MTime); err != nil {
			t.Fatal(err)
		}
		mkvRow := &models.SyncFile{
			AccountId:      account.ID,
			SyncPathId:     syncPath.ID,
			SourceType:     models.SourceType115,
			FileId:         "115-mkv-new",
			V115PickCode:   "pc-mkv-new",
			RemoteObjectId: "115-mkv-new",
			RemoteDirPath:  "/remote",
			FileName:       "Multi115.mkv",
			ModifiedAt:     1700000300_000,
			LocalFilePath:  strmPath,
			IsVideo:        true,
		}
		mp4Row := &models.SyncFile{
			AccountId:      account.ID,
			SyncPathId:     syncPath.ID,
			SourceType:     models.SourceType115,
			FileId:         "115-mp4-old",
			V115PickCode:   "pc-mp4-old",
			RemoteObjectId: "115-mp4-old",
			RemoteDirPath:  "/remote",
			FileName:       "Multi115.mp4",
			ModifiedAt:     1700000100_000,
			LocalFilePath:  strmPath,
			IsVideo:        true,
		}
		if err := db.Db.Create(mkvRow).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Create(mp4Row).Error; err != nil {
			t.Fatal(err)
		}

		// 1. 迟到的旧 MKV 删除：不得删除新 MKV 行，也不得将 STRM 回退覆写为旧 MP4。
		resStale, err := service.Generate(context.Background(), StrmGenerationInput{
			Task: &models.StrmGenerationTask{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  syncPath.ID,
				AccountId:   account.ID,
				FileId:      "115-mkv-old",
				PickCode:    "pc-mkv-old",
				Path:        "/remote",
				FileName:    "Multi115.mkv",
				RefreshEmby: true,
			},
		})
		if err != nil {
			t.Fatalf("multi-version stale 115 delete error: %v", err)
		}
		if resStale.Changed || refreshCount != 0 {
			t.Fatalf("multi-version stale 115 delete should not rewrite or refresh: res=%+v refreshCount=%d", resStale, refreshCount)
		}
		if raw, readErr := os.ReadFile(strmPath); readErr != nil || strings.TrimSpace(string(raw)) != liveContent {
			t.Fatalf("multi-version live STRM must stay on new MKV: raw=%q want=%q err=%v", string(raw), liveContent, readErr)
		}
		var rowsCount int64
		if err := db.Db.Model(&models.SyncFile{}).Where("id IN ?", []uint{mkvRow.ID, mp4Row.ID}).Count(&rowsCount).Error; err != nil || rowsCount != 2 {
			t.Fatalf("both live multi-version rows must remain, count=%d err=%v", rowsCount, err)
		}

		// 2. 真实删除新 MKV：切换重写为剩余 MP4 并删除 MKV 行。
		resDeleteMKV, err := service.Generate(context.Background(), StrmGenerationInput{
			Task: &models.StrmGenerationTask{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  syncPath.ID,
				AccountId:   account.ID,
				FileId:      "115-mkv-new",
				PickCode:    "pc-mkv-new",
				Path:        "/remote",
				FileName:    "Multi115.mkv",
				RefreshEmby: true,
			},
		})
		if err != nil || !resDeleteMKV.Changed || refreshCount != 1 {
			t.Fatalf("genuine multi-version MKV delete should rewrite to MP4: res=%+v refreshCount=%d err=%v", resDeleteMKV, refreshCount, err)
		}
		rawAfterSwitch, err := os.ReadFile(strmPath)
		if err != nil || !strings.Contains(string(rawAfterSwitch), "pickcode=pc-mp4-old") {
			t.Fatalf("STRM should switch to remaining MP4: raw=%q err=%v", string(rawAfterSwitch), err)
		}

		// 3. 真实路径删除最后一个版本 MP4（无 file_id/pick_code）：彻底清理 STRM 与行。
		resDeleteMP4, err := service.Generate(context.Background(), StrmGenerationInput{
			Task: &models.StrmGenerationTask{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  syncPath.ID,
				AccountId:   account.ID,
				Path:        "/remote",
				FileName:    "Multi115.mp4",
				RefreshEmby: true,
			},
		})
		if err != nil || !resDeleteMP4.Changed || refreshCount != 2 {
			t.Fatalf("genuine last-version MP4 delete failed: res=%+v refreshCount=%d err=%v", resDeleteMP4, refreshCount, err)
		}
		if _, err := os.Stat(strmPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("STRM should be removed after deleting last version, stat err=%v", err)
		}
	})
}

func TestBoundBaiduPanStaleFileDeletePreservesLiveReplacement(t *testing.T) {
	setupPipelineConcurrentTestDB(t)
	baiduAccount := &models.Account{
		Name:       "baidu-stale-delete",
		SourceType: models.SourceTypeBaiduPan,
		UserId:     "u-baidu",
	}
	if err := db.Db.Create(baiduAccount).Error; err != nil {
		t.Fatal(err)
	}
	baiduSyncPath := &models.SyncPath{
		AccountId:    baiduAccount.ID,
		SourceType:   models.SourceTypeBaiduPan,
		LocalPath:    t.TempDir(),
		RemotePath:   "/baidu",
		CustomConfig: true,
		SyncPathStrm: models.SyncPathStrm{
			StrmBaseUrl: "http://qms.local:12333",
			AddPath:     2,
			VideoExtArr: []string{".mkv", ".mp4"},
			MetaExtArr:  []string{".nfo"},
		},
	}
	baiduSyncPath.SyncPathStrm = *baiduSyncPath.SyncPathStrm.EncodeArr()
	if err := db.Db.Create(baiduSyncPath).Error; err != nil {
		t.Fatal(err)
	}

	service := NewStrmGenerationService()
	var refreshCount int
	service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		return []models.EmbyRefreshTarget{{
			MediaServerType:   models.MediaServerEmby,
			ServerID:          "srv-baidu-stale",
			TargetType:        models.EmbyRefreshTargetTypeLibrary,
			SyncPathID:        sf.SyncPathId,
			FallbackLibraryId: "lib-baidu",
		}}, nil
	}
	service.requestEmbyRefreshTargets = func(syncPathID uint, targets []models.EmbyRefreshTarget) error {
		if syncPathID == baiduSyncPath.ID && len(targets) == 1 {
			refreshCount++
		}
		return nil
	}
	service.acquireRefreshSubmission = func(context.Context) (func(), error) { return func() {}, nil }

	builder := NewStrmContentBuilder(models.SourceTypeBaiduPan, baiduSyncPath.StrmBaseUrl, baiduSyncPath.AddPath, baiduAccount)

	t.Run("single_version_replacement", func(t *testing.T) {
		refreshCount = 0
		strmPath := filepath.ToSlash(filepath.Join(baiduSyncPath.LocalPath, "baidu", "SingleBaidu.strm"))
		liveCache := &SyncFileCache{
			SourceType: models.SourceTypeBaiduPan,
			FileId:     "/baidu/SingleBaidu.mkv",
			PickCode:   "900200",
			Path:       "/baidu",
			FileName:   "SingleBaidu.mkv",
			MTime:      1700000400_000,
			IsVideo:    true,
		}
		liveContent, err := builder.Build(liveCache)
		if err != nil {
			t.Fatal(err)
		}
		if err := NewStrmWriter().WriteAtomic(strmPath, liveContent, liveCache.MTime); err != nil {
			t.Fatal(err)
		}
		liveRow := &models.SyncFile{
			AccountId:      baiduAccount.ID,
			SyncPathId:     baiduSyncPath.ID,
			SourceType:     models.SourceTypeBaiduPan,
			FileId:         "/baidu/SingleBaidu.mkv",
			RemoteObjectId: "900200",
			RemoteDirPath:  "/baidu",
			FileName:       "SingleBaidu.mkv",
			ModifiedAt:     1700000400_000,
			LocalFilePath:  strmPath,
			IsVideo:        true,
		}
		if err := db.Db.Create(liveRow).Error; err != nil {
			t.Fatal(err)
		}

		// 同路径替换后的 3 种迟到旧文件删除形态：file_id=路径+旧pick_code、仅旧pick_code、file_id=旧fs_id。
		staleTasks := []*models.StrmGenerationTask{
			{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  baiduSyncPath.ID,
				AccountId:   baiduAccount.ID,
				FileId:      "/baidu/SingleBaidu.mkv",
				PickCode:    "900100",
				Path:        "/baidu",
				FileName:    "SingleBaidu.mkv",
				RefreshEmby: true,
			},
			{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  baiduSyncPath.ID,
				AccountId:   baiduAccount.ID,
				PickCode:    "900100",
				Path:        "/baidu",
				FileName:    "SingleBaidu.mkv",
				RefreshEmby: true,
			},
			{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  baiduSyncPath.ID,
				AccountId:   baiduAccount.ID,
				FileId:      "900100",
				Path:        "/baidu",
				FileName:    "SingleBaidu.mkv",
				RefreshEmby: true,
			},
		}
		for i, task := range staleTasks {
			res, err := service.Generate(context.Background(), StrmGenerationInput{Task: task})
			if err != nil {
				t.Fatalf("stale BaiduPan delete #%d error: %v", i, err)
			}
			if res.Changed || res.SkipReason == "" || refreshCount != 0 {
				t.Fatalf("stale BaiduPan delete #%d should preserve live replacement: res=%+v refreshCount=%d", i, res, refreshCount)
			}
			if raw, readErr := os.ReadFile(strmPath); readErr != nil || strings.TrimSpace(string(raw)) != liveContent {
				t.Fatalf("live BaiduPan STRM must stay intact after stale delete #%d: raw=%q err=%v", i, string(raw), readErr)
			}
			var count int64
			if err := db.Db.Model(&models.SyncFile{}).Where("id = ?", liveRow.ID).Count(&count).Error; err != nil || count != 1 {
				t.Fatalf("live BaiduPan row must stay intact after stale delete #%d: count=%d err=%v", i, count, err)
			}
		}

		// 真实删除（匹配 fs_id）必须移除 STRM 与 sync_files 行。
		resGenuine, err := service.Generate(context.Background(), StrmGenerationInput{
			Task: &models.StrmGenerationTask{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  baiduSyncPath.ID,
				AccountId:   baiduAccount.ID,
				FileId:      "/baidu/SingleBaidu.mkv",
				PickCode:    "900200",
				Path:        "/baidu",
				FileName:    "SingleBaidu.mkv",
				RefreshEmby: true,
			},
		})
		if err != nil || !resGenuine.Changed || refreshCount != 1 {
			t.Fatalf("genuine BaiduPan delete failed: res=%+v refreshCount=%d err=%v", resGenuine, refreshCount, err)
		}
		if _, err := os.Stat(strmPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("BaiduPan STRM should be removed after genuine delete, stat err=%v", err)
		}
		var remain int64
		if err := db.Db.Model(&models.SyncFile{}).Where("id = ?", liveRow.ID).Count(&remain).Error; err != nil || remain != 0 {
			t.Fatalf("BaiduPan sync_files row should be deleted, remain=%d err=%v", remain, err)
		}
	})

	t.Run("multi_version_folder_replacement_and_genuine_switch", func(t *testing.T) {
		refreshCount = 0
		strmPath := filepath.ToSlash(filepath.Join(baiduSyncPath.LocalPath, "baidu", "MultiBaidu.strm"))
		liveMKV := &SyncFileCache{
			SourceType: models.SourceTypeBaiduPan,
			FileId:     "/baidu/MultiBaidu.mkv",
			PickCode:   "910200",
			Path:       "/baidu",
			FileName:   "MultiBaidu.mkv",
			MTime:      1700000500_000,
			IsVideo:    true,
		}
		liveContent, err := builder.Build(liveMKV)
		if err != nil {
			t.Fatal(err)
		}
		if err := NewStrmWriter().WriteAtomic(strmPath, liveContent, liveMKV.MTime); err != nil {
			t.Fatal(err)
		}
		mkvRow := &models.SyncFile{
			AccountId:      baiduAccount.ID,
			SyncPathId:     baiduSyncPath.ID,
			SourceType:     models.SourceTypeBaiduPan,
			FileId:         "/baidu/MultiBaidu.mkv",
			RemoteObjectId: "910200",
			RemoteDirPath:  "/baidu",
			FileName:       "MultiBaidu.mkv",
			ModifiedAt:     1700000500_000,
			LocalFilePath:  strmPath,
			IsVideo:        true,
		}
		mp4Row := &models.SyncFile{
			AccountId:      baiduAccount.ID,
			SyncPathId:     baiduSyncPath.ID,
			SourceType:     models.SourceTypeBaiduPan,
			FileId:         "/baidu/MultiBaidu.mp4",
			RemoteObjectId: "910050",
			RemoteDirPath:  "/baidu",
			FileName:       "MultiBaidu.mp4",
			ModifiedAt:     1700000100_000,
			LocalFilePath:  strmPath,
			IsVideo:        true,
		}
		if err := db.Db.Create(mkvRow).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Create(mp4Row).Error; err != nil {
			t.Fatal(err)
		}

		// 1. 迟到的旧 MKV 删除：保留存活新 MKV STRM 与两条 sync_files 记录，不回退到 MP4。
		resStale, err := service.Generate(context.Background(), StrmGenerationInput{
			Task: &models.StrmGenerationTask{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  baiduSyncPath.ID,
				AccountId:   baiduAccount.ID,
				FileId:      "/baidu/MultiBaidu.mkv",
				PickCode:    "910100",
				Path:        "/baidu",
				FileName:    "MultiBaidu.mkv",
				RefreshEmby: true,
			},
		})
		if err != nil {
			t.Fatalf("multi-version stale BaiduPan delete error: %v", err)
		}
		if resStale.Changed || refreshCount != 0 {
			t.Fatalf("multi-version stale BaiduPan delete should not change or refresh: res=%+v refreshCount=%d", resStale, refreshCount)
		}
		if raw, readErr := os.ReadFile(strmPath); readErr != nil || strings.TrimSpace(string(raw)) != liveContent {
			t.Fatalf("multi-version BaiduPan STRM should remain on live MKV: raw=%q want=%q err=%v", string(raw), liveContent, readErr)
		}
		var rowsCount int64
		if err := db.Db.Model(&models.SyncFile{}).Where("id IN ?", []uint{mkvRow.ID, mp4Row.ID}).Count(&rowsCount).Error; err != nil || rowsCount != 2 {
			t.Fatalf("both BaiduPan rows must remain after stale delete, count=%d err=%v", rowsCount, err)
		}

		// 2. 真实删除新 MKV（匹配 fs_id）：切换重写为 MP4 并清理 MKV 行。
		resSwitch, err := service.Generate(context.Background(), StrmGenerationInput{
			Task: &models.StrmGenerationTask{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  baiduSyncPath.ID,
				AccountId:   baiduAccount.ID,
				FileId:      "/baidu/MultiBaidu.mkv",
				PickCode:    "910200",
				Path:        "/baidu",
				FileName:    "MultiBaidu.mkv",
				RefreshEmby: true,
			},
		})
		if err != nil || !resSwitch.Changed || refreshCount != 1 {
			t.Fatalf("genuine BaiduPan MKV delete should switch to MP4: res=%+v refreshCount=%d err=%v", resSwitch, refreshCount, err)
		}
		if raw, readErr := os.ReadFile(strmPath); readErr != nil || !strings.Contains(string(raw), "pickcode=910050") {
			t.Fatalf("BaiduPan STRM should switch to MP4 pickcode=910050: raw=%q err=%v", string(raw), readErr)
		}

		// 3. 真实删除最后一个版本 MP4（仅路径无 pick_code）：删除 STRM 与行。
		resLast, err := service.Generate(context.Background(), StrmGenerationInput{
			Task: &models.StrmGenerationTask{
				Source:      models.StrmGenerationSourceWebhook,
				TaskType:    models.StrmGenerationTaskTypeFileDelete,
				SyncPathId:  baiduSyncPath.ID,
				AccountId:   baiduAccount.ID,
				FileId:      "/baidu/MultiBaidu.mp4",
				Path:        "/baidu",
				FileName:    "MultiBaidu.mp4",
				RefreshEmby: true,
			},
		})
		if err != nil || !resLast.Changed || refreshCount != 2 {
			t.Fatalf("genuine BaiduPan last MP4 delete failed: res=%+v refreshCount=%d err=%v", resLast, refreshCount, err)
		}
		if _, err := os.Stat(strmPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("BaiduPan STRM should be removed after last delete, stat err=%v", err)
		}
	})
}

func TestUnboundBaiduPanStaleFileDeletePreservesLiveReplacement(t *testing.T) {
	setupPipelineConcurrentTestDB(t)
	baiduAccount := &models.Account{
		Name:       "baidu-unbound-stale-delete",
		SourceType: models.SourceTypeBaiduPan,
		UserId:     "u-baidu-unbound",
	}
	if err := db.Db.Create(baiduAccount).Error; err != nil {
		t.Fatal(err)
	}
	localStrmRoot := t.TempDir()
	rule := &models.DirectoryUploadRule{
		SyncPathId:          nil,
		AccountId:           baiduAccount.ID,
		Name:                "unbound-baidu-stale-delete-rule",
		SourceType:          models.SourceTypeBaiduPan,
		Enabled:             true,
		MonitorPath:         t.TempDir(),
		RemoteRootPath:      "/baidu",
		StrmEnabled:         true,
		LocalStrmPath:       localStrmRoot,
		CustomStrmConfig:    true,
		StrmBaseURL:         "http://qms.local:12333",
		StrmUrlPathMode:     2,
		VideoExtsJSON:       `[".mkv",".mp4"]`,
		RefreshMediaServers: true,
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatal(err)
	}

	resolver := NewStrmPathResolver(models.SourceTypeBaiduPan, rule.RemoteRootPath, localStrmRoot, nil)
	strmPath, _ := resolver.ResolveLocalPath("/baidu", "Movie.mkv", true, nil, "")
	builder := NewStrmContentBuilder(models.SourceTypeBaiduPan, rule.StrmBaseURL, rule.StrmUrlPathMode, baiduAccount)
	liveCache := &SyncFileCache{
		SourceType: models.SourceTypeBaiduPan,
		FileId:     "/baidu/Movie.mkv",
		PickCode:   "910200",
		Path:       "/baidu",
		FileName:   "Movie.mkv",
		MTime:      1700000600_000,
		IsVideo:    true,
	}
	liveContent, err := builder.Build(liveCache)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(liveContent, "pickcode=910200") {
		t.Fatalf("expected live BaiduPan STRM to contain pickcode=910200, got %q", liveContent)
	}
	if err := NewStrmWriter().WriteAtomic(strmPath, liveContent, liveCache.MTime); err != nil {
		t.Fatal(err)
	}

	service := NewStrmGenerationService()
	var refreshCount int
	service.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		return []models.EmbyRefreshTarget{{
			MediaServerType:   models.MediaServerEmby,
			ServerID:          "srv-baidu-unbound",
			TargetType:        models.EmbyRefreshTargetTypeLibrary,
			FallbackLibraryId: "lib-baidu-unbound",
		}}, nil
	}
	service.requestEmbyRefreshTargets = func(_ uint, targets []models.EmbyRefreshTarget) error {
		if len(targets) == 1 {
			refreshCount++
		}
		return nil
	}
	service.acquireRefreshSubmission = func(context.Context) (func(), error) { return func() {}, nil }

	// 1. Stale delete carrying old fs_id in file_id (with empty pick_code) and stale delete carrying old pick_code must preserve live STRM.
	staleTasks := []*models.StrmGenerationTask{
		{
			Source:                models.StrmGenerationSourceWebhook,
			TaskType:              models.StrmGenerationTaskTypeFileDelete,
			SyncPathId:            0,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			AccountId:             baiduAccount.ID,
			FileId:                "910100",
			PickCode:              "",
			Path:                  "/baidu",
			FileName:              "Movie.mkv",
			RefreshEmby:           true,
		},
		{
			Source:                models.StrmGenerationSourceWebhook,
			TaskType:              models.StrmGenerationTaskTypeFileDelete,
			SyncPathId:            0,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			AccountId:             baiduAccount.ID,
			FileId:                "/baidu/Movie.mkv",
			PickCode:              "910100",
			Path:                  "/baidu",
			FileName:              "Movie.mkv",
			RefreshEmby:           true,
		},
	}
	for i, task := range staleTasks {
		res, err := service.Generate(context.Background(), StrmGenerationInput{Task: task})
		if err != nil {
			t.Fatalf("stale unbound BaiduPan delete #%d failed: %v", i, err)
		}
		if res.Changed || res.SkipReason == "" || res.RefreshSubmitted || refreshCount != 0 {
			t.Fatalf("stale unbound BaiduPan delete #%d should preserve live STRM: res=%+v refreshCount=%d", i, res, refreshCount)
		}
		raw, readErr := os.ReadFile(strmPath)
		if readErr != nil || strings.TrimSpace(string(raw)) != liveContent {
			t.Fatalf("live unbound BaiduPan STRM must stay intact after stale delete #%d: raw=%q err=%v", i, string(raw), readErr)
		}
	}

	// 2. Genuine delete carrying matching fs_id in file_id (with empty pick_code) must delete live STRM and submit refresh.
	resMatch, err := service.Generate(context.Background(), StrmGenerationInput{
		Task: &models.StrmGenerationTask{
			Source:                models.StrmGenerationSourceWebhook,
			TaskType:              models.StrmGenerationTaskTypeFileDelete,
			SyncPathId:            0,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			AccountId:             baiduAccount.ID,
			FileId:                "910200",
			PickCode:              "",
			Path:                  "/baidu",
			FileName:              "Movie.mkv",
			RefreshEmby:           true,
		},
	})
	if err != nil {
		t.Fatalf("matching unbound BaiduPan delete failed: %v", err)
	}
	if !resMatch.Changed || resMatch.SkipReason != "" || !resMatch.RefreshSubmitted || refreshCount != 1 {
		t.Fatalf("matching unbound BaiduPan delete should remove STRM and refresh: res=%+v refreshCount=%d", resMatch, refreshCount)
	}
	if _, err := os.Stat(strmPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unbound BaiduPan STRM should be removed after matching delete, stat err=%v", err)
	}
}
