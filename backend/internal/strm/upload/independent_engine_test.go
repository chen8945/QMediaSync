package directoryupload

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func createUnboundRuleForTest(t *testing.T, monitorPath string, localStrmPath string, strmEnabled bool, deleteSource bool) *models.DirectoryUploadRule {
	t.Helper()
	if err := db.Db.FirstOrCreate(&models.Account{
		BaseModel:  models.BaseModel{ID: 1},
		Name:       "test-115-account",
		SourceType: models.SourceType115,
	}, models.Account{BaseModel: models.BaseModel{ID: 1}}).Error; err != nil {
		t.Fatalf("创建测试账号失败: %v", err)
	}
	rule := &models.DirectoryUploadRule{
		AccountId:                     1,
		SourceType:                    models.SourceType115,
		Name:                          "unbound-test",
		Enabled:                       true,
		MonitorPath:                   monitorPath,
		RemoteRootPath:                "/remote/unbound",
		RemoteRootId:                  "cid-unbound",
		Recursive:                     true,
		WatchMode:                     models.DirectoryUploadWatchModeAuto,
		StabilitySeconds:              0,
		StabilityCheckIntervalSeconds: 1,
		StabilityRequiredCount:        1,
		ProcessedCacheTTLSeconds:      600,
		DeleteSourceAfterSuccess:      deleteSource,
		StrmEnabled:                   strmEnabled,
		LocalStrmPath:                 localStrmPath,
		StrmBaseURL:                   "http://127.0.0.1:12333",
		RefreshMediaServers:           strmEnabled,
	}
	if err := models.CreateDirectoryUploadRule(rule); err != nil {
		t.Fatalf("创建独立未绑定规则失败: %v", err)
	}
	return rule
}

func TestScopeHashV2BindUnbindZeroReuploads(t *testing.T) {
	t.Run("绑定上传后解绑重扫零重复上传", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		filePath := filepath.Join(monitorPath, "ep01.mkv")
		writeFileWithMtime(t, filePath, []byte("video-bound-to-unbound"), time.Unix(1700000100, 0))

		remote := &fakeRemoteClient{
			parentID: "dir-1",
		}
		service1 := NewService(ServiceOptions{
			Now:          func() time.Time { return time.Unix(1700000200, 0) },
			RemoteClient: remote,
		})
		if err := service1.HandleStableFile(context.Background(), rule, filePath); err != nil {
			t.Fatalf("绑定规则首次处理失败: %v", err)
		}
		var firstTask models.DbUploadTask
		if err := db.Db.First(&firstTask).Error; err != nil {
			t.Fatalf("读取首次上传任务失败: %v", err)
		}
		// 模拟上传完成进入终态。
		if err := db.Db.Model(&firstTask).Update("status", models.UploadStatusCompleted).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&models.DirectoryUploadProcessedFile{}).
			Where("upload_task_id = ?", firstTask.ID).
			Update("result", models.DirectoryUploadProcessedResultUploaded).Error; err != nil {
			t.Fatal(err)
		}

		// 解绑 SyncPath（sync_path_id = NULL）。
		detachedRule, err := models.UnbindDirectoryUploadRuleSyncPath(rule.ID)
		if err != nil {
			t.Fatalf("解绑规则失败: %v", err)
		}
		if detachedRule.SyncPathId != nil {
			t.Fatalf("解绑后 sync_path_id 应为 nil，实际=%v", detachedRule.SyncPathId)
		}

		// 使用全新的 Service（无内存缓存）重新扫描并处理同一稳定文件 -> 必须 0 次重复上传！
		service2 := NewService(ServiceOptions{
			Now:          func() time.Time { return time.Unix(1700000300, 0) },
			RemoteClient: remote,
		})
		if err := service2.HandleStableFile(context.Background(), detachedRule, filePath); err != nil {
			t.Fatalf("解绑后重扫处理失败: %v", err)
		}
		var taskCount int64
		if err := db.Db.Model(&models.DbUploadTask{}).Count(&taskCount).Error; err != nil {
			t.Fatal(err)
		}
		if taskCount != 1 {
			t.Fatalf("解绑后重扫不应触发重复上传：upload_tasks=%d，期望 1", taskCount)
		}
	})

	t.Run("未绑定上传后绑定同步目录重扫零重复上传", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		syncPath := &models.SyncPath{
			AccountId:  1,
			SourceType: models.SourceType115,
			BaseCid:    "cid-root",
			LocalPath:  filepath.Join(t.TempDir(), "strm"),
			RemotePath: "/remote",
		}
		if err := db.Db.Create(syncPath).Error; err != nil {
			t.Fatal(err)
		}
		monitorPath := t.TempDir()
		rule := createUnboundRuleForTest(t, monitorPath, filepath.Join(t.TempDir(), "local-strm"), true, false)
		filePath := filepath.Join(monitorPath, "movie.mkv")
		writeFileWithMtime(t, filePath, []byte("video-unbound-to-bound"), time.Unix(1700000400, 0))

		remote := &fakeRemoteClient{
			parentID: "dir-2",
		}
		service1 := NewService(ServiceOptions{
			Now:          func() time.Time { return time.Unix(1700000500, 0) },
			RemoteClient: remote,
		})
		if err := service1.HandleStableFile(context.Background(), rule, filePath); err != nil {
			t.Fatalf("未绑定规则首次处理失败: %v", err)
		}
		var firstTask models.DbUploadTask
		if err := db.Db.First(&firstTask).Error; err != nil {
			t.Fatal(err)
		}
		if firstTask.SyncPathId != 0 || firstTask.DirectoryUploadRuleId == nil || *firstTask.DirectoryUploadRuleId != rule.ID {
			t.Fatalf("未绑定上传任务归属异常：sync_path_id=%d rule_id=%v", firstTask.SyncPathId, firstTask.DirectoryUploadRuleId)
		}
		if err := db.Db.Model(&firstTask).Update("status", models.UploadStatusCompleted).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&models.DirectoryUploadProcessedFile{}).
			Where("upload_task_id = ?", firstTask.ID).
			Update("result", models.DirectoryUploadProcessedResultUploaded).Error; err != nil {
			t.Fatal(err)
		}

		// 绑定到 SyncPath。
		boundRule, err := models.BindDirectoryUploadRuleSyncPath(rule.ID, syncPath.ID)
		if err != nil {
			t.Fatalf("绑定规则失败: %v", err)
		}
		service2 := NewService(ServiceOptions{
			Now:          func() time.Time { return time.Unix(1700000600, 0) },
			RemoteClient: remote,
		})
		if err := service2.HandleStableFile(context.Background(), boundRule, filePath); err != nil {
			t.Fatalf("绑定后重扫处理失败: %v", err)
		}
		var taskCount int64
		if err := db.Db.Model(&models.DbUploadTask{}).Count(&taskCount).Error; err != nil {
			t.Fatal(err)
		}
		if taskCount != 1 {
			t.Fatalf("未绑定规则绑定 SyncPath 后重扫不应触发重复上传：upload_tasks=%d，期望 1", taskCount)
		}
	})

	t.Run("历史v1记录在解绑后仍命中且零重复上传并回填v2", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		syncPath, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		filePath := filepath.Join(monitorPath, "legacy.mkv")
		writeFileWithMtime(t, filePath, []byte("legacy-v1-content"), time.Unix(1700000700, 0))
		info, err := os.Stat(filePath)
		if err != nil {
			t.Fatal(err)
		}

		// 手动写入历史 v1 scope_hash/source_key 终态记录。
		v1Scope := models.BuildDirectoryUploadScopeHashV1(rule, syncPath.ID)
		v1Key := models.BuildDirectoryUploadSourceKey(v1Scope, "legacy.mkv")
		legacy := &models.DirectoryUploadProcessedFile{
			RuleId:            rule.ID,
			SyncPathId:        syncPath.ID,
			AccountId:         rule.AccountId,
			ScopeHash:         v1Scope,
			SourceKey:         v1Key,
			RelativePath:      "legacy.mkv",
			LocalFullPath:     filePath,
			SourceFingerprint: models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano()),
			FileSize:          info.Size(),
			LocalMtimeNs:      info.ModTime().UnixNano(),
			Result:            models.DirectoryUploadProcessedResultUploaded,
			UploadTaskId:      999,
		}
		if err := db.Db.Create(legacy).Error; err != nil {
			t.Fatal(err)
		}

		detached, err := models.UnbindDirectoryUploadRuleSyncPath(rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		service := NewService(ServiceOptions{
			Now:          func() time.Time { return time.Unix(1700000800, 0) },
			RemoteClient: &fakeRemoteClient{parentID: "dir-3"},
		})
		if err := service.HandleStableFile(context.Background(), detached, filePath); err != nil {
			t.Fatalf("历史 v1 记录解绑后重扫失败: %v", err)
		}

		var taskCount int64
		if err := db.Db.Model(&models.DbUploadTask{}).Count(&taskCount).Error; err != nil {
			t.Fatal(err)
		}
		if taskCount != 0 {
			t.Fatalf("历史 v1 记录解绑后重扫应 0 次重复上传，实际=%d", taskCount)
		}
		var updated models.DirectoryUploadProcessedFile
		if err := db.Db.First(&updated, legacy.ID).Error; err != nil {
			t.Fatal(err)
		}
		wantV2Scope := models.BuildDirectoryUploadScopeHash(detached)
		if updated.ScopeHash != wantV2Scope {
			t.Fatalf("历史 v1 记录应回填为 v2 scope_hash：got=%q want=%q", updated.ScopeHash, wantV2Scope)
		}
	})
}

func TestPureUploadModeZeroStrmTaskAndSourceDeletion(t *testing.T) {
	t.Run("远端已存在同内容文件在纯上传模式下跳过STRM并删除源文件", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		nestedDir := filepath.Join(monitorPath, "Anime", "S01")
		if err := os.MkdirAll(nestedDir, 0o755); err != nil {
			t.Fatal(err)
		}
		filePath := filepath.Join(nestedDir, "ep01.mkv")
		content := []byte("pure-upload-remote-exists-payload")
		writeFileWithMtime(t, filePath, content, time.Unix(1700001000, 0))
		sha1Hex, err := helpers.FileSHA1(filePath)
		if err != nil {
			t.Fatal(err)
		}

		rule := createUnboundRuleForTest(t, monitorPath, "", false, true)
		remote := &fakeRemoteClient{
			parentID: "cid-s01",
			files: map[string]*RemoteFile{
				"ep01.mkv": {
					ID:       "remote-id-1",
					PickCode: "pick-1",
					SHA1:     sha1Hex,
					Size:     int64(len(content)),
					Mtime:    1700001000,
				},
			},
		}
		service := NewService(ServiceOptions{
			Now:          func() time.Time { return time.Unix(1700001100, 0) },
			RemoteClient: remote,
		})
		if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
			t.Fatalf("纯上传远端已存在处理失败: %v", err)
		}

		var strmCount int64
		if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&strmCount).Error; err != nil {
			t.Fatal(err)
		}
		if strmCount != 0 {
			t.Fatalf("纯上传模式不应入队 StrmGenerationTask，got=%d", strmCount)
		}
		var processed models.DirectoryUploadProcessedFile
		if err := db.Db.Where("rule_id = ?", rule.ID).First(&processed).Error; err != nil {
			t.Fatal(err)
		}
		if processed.Result != models.DirectoryUploadProcessedResultRemoteExists {
			t.Fatalf("processed.result=%s，期望 %s", processed.Result, models.DirectoryUploadProcessedResultRemoteExists)
		}
		if _, err := os.Stat(filePath); !os.IsNotExist(err) {
			t.Fatalf("纯上传源文件应已删除，stat err=%v", err)
		}
		if _, err := os.Stat(nestedDir); !os.IsNotExist(err) {
			t.Fatalf("纯上传空子目录应已清理，stat err=%v", err)
		}
		if _, err := os.Stat(monitorPath); err != nil {
			t.Fatalf("监控根目录必须保留，stat err=%v", err)
		}
	})

	t.Run("正常上传完成在纯上传模式下跳过STRM并删除源文件", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		nestedDir := filepath.Join(monitorPath, "Drama")
		if err := os.MkdirAll(nestedDir, 0o755); err != nil {
			t.Fatal(err)
		}
		filePath := filepath.Join(nestedDir, "ep02.mkv")
		writeFileWithMtime(t, filePath, []byte("pure-upload-normal-payload"), time.Unix(1700001200, 0))

		rule := createUnboundRuleForTest(t, monitorPath, "", false, true)
		remote := &fakeRemoteClient{
			parentID: "cid-drama",
		}
		service := NewService(ServiceOptions{
			Now:          func() time.Time { return time.Unix(1700001300, 0) },
			RemoteClient: remote,
		})
		if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
			t.Fatalf("创建纯上传任务失败: %v", err)
		}

		var task models.DbUploadTask
		if err := db.Db.First(&task).Error; err != nil {
			t.Fatal(err)
		}
		task.Status = models.UploadStatusCompleted
		task.UploadResult = models.UploadResultMultipartUploaded
		task.RemoteFileId = "remote-id-2"
		task.RemotePickCode = "pick-2"
		if err := db.Db.Save(&task).Error; err != nil {
			t.Fatal(err)
		}
		if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err != nil {
			t.Fatalf("纯上传完成后处理失败: %v", err)
		}

		var strmCount int64
		if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&strmCount).Error; err != nil {
			t.Fatal(err)
		}
		if strmCount != 0 {
			t.Fatalf("纯上传模式不应入队 StrmGenerationTask，got=%d", strmCount)
		}
		var processed models.DirectoryUploadProcessedFile
		if err := db.Db.Where("upload_task_id = ?", task.ID).First(&processed).Error; err != nil {
			t.Fatal(err)
		}
		if processed.Result != models.DirectoryUploadProcessedResultUploaded {
			t.Fatalf("processed.result=%s，期望 %s", processed.Result, models.DirectoryUploadProcessedResultUploaded)
		}
		if _, err := os.Stat(filePath); !os.IsNotExist(err) {
			t.Fatalf("纯上传源文件应已删除，stat err=%v", err)
		}
		if _, err := os.Stat(nestedDir); !os.IsNotExist(err) {
			t.Fatalf("空父目录应已删除，stat err=%v", err)
		}
		if _, err := os.Stat(monitorPath); err != nil {
			t.Fatalf("监控根目录必须保留，stat err=%v", err)
		}
		var reloadedTask models.DbUploadTask
		if err := db.Db.First(&reloadedTask, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if reloadedTask.SourceCleanupStatus != models.UploadSourceCleanupStatusCompleted {
			t.Fatalf("清理状态=%s，期望 completed", reloadedTask.SourceCleanupStatus)
		}
	})
}

func TestSharedFSNotifyWatchMultiplexerSingleWatcherAndPrefixRouting(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)

	dirA := t.TempDir()
	dirB := t.TempDir()
	dirC := t.TempDir()
	ruleA := createUnboundRuleForTest(t, dirA, "", false, false)
	ruleB := createUnboundRuleForTest(t, dirB, "", false, false)
	ruleC := createUnboundRuleForTest(t, dirC, "", false, false)
	for _, r := range []*models.DirectoryUploadRule{ruleA, ruleB, ruleC} {
		r.WatchMode = models.DirectoryUploadWatchModeFSNotify
		r.StartupScanEnabled = false
	}

	var watcherCreates atomic.Int32
	service := NewService(ServiceOptions{
		NewFSNotifyWatcher: func() (*fsnotify.Watcher, error) {
			watcherCreates.Add(1)
			return fsnotify.NewWatcher()
		},
		StabilityCheckInterval: time.Hour,
	})
	t.Cleanup(service.Stop)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	rtA, err := service.StartRule(ctx, ruleA)
	if err != nil {
		t.Fatalf("启动 ruleA 失败: %v", err)
	}
	rtB, err := service.StartRule(ctx, ruleB)
	if err != nil {
		t.Fatalf("启动 ruleB 失败: %v", err)
	}
	rtC, err := service.StartRule(ctx, ruleC)
	if err != nil {
		t.Fatalf("启动 ruleC 失败: %v", err)
	}

	if got := watcherCreates.Load(); got != 1 {
		t.Fatalf("3 条规则应共享单一 fsnotify.Watcher，实际创建次数=%d", got)
	}
	if got := service.mux.ActiveSubscriptionCount(); got != 3 {
		t.Fatalf("活跃订阅数=%d，期望 3", got)
	}

	// 向三个目录分别写入文件（含动态新建子目录）并验证按前缀精确路由。
	fileA := filepath.Join(dirA, "a.mkv")
	fileB := filepath.Join(dirB, "b.mkv")
	subDirC := filepath.Join(dirC, "Season 01")
	writeFileWithMtime(t, fileA, []byte("part1"), time.Now())
	// 高频重复写入同一路径验证合并去重。
	for range 5 {
		if err := os.WriteFile(fileA, []byte("part-burst"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFileWithMtime(t, fileB, []byte("movie-b"), time.Now())
	if err := os.Mkdir(subDirC, 0o755); err != nil {
		t.Fatal(err)
	}
	fileC := filepath.Join(subDirC, "c.mkv")
	writeFileWithMtime(t, fileC, []byte("movie-c"), time.Now())

	waitForPendingPath(t, service, ruleA.ID, fileA)
	waitForPendingPath(t, service, ruleB.ID, fileB)
	waitForPendingPath(t, service, ruleC.ID, fileC)
	assertNoPendingPath(t, service, ruleA.ID, fileB)
	assertNoPendingPath(t, service, ruleB.ID, fileA)

	// 停止 ruleA 后共享 watcher 保持运行，ruleB 继续接收新文件事件。
	rtA.Stop()
	if got := service.mux.ActiveSubscriptionCount(); got != 2 {
		t.Fatalf("停止 ruleA 后活跃订阅数=%d，期望 2", got)
	}
	fileB2 := filepath.Join(dirB, "b2.mkv")
	writeFileWithMtime(t, fileB2, []byte("movie-b2"), time.Now())
	waitForPendingPath(t, service, ruleB.ID, fileB2)

	// 停止全部规则后自动回收共享 watcher（0 泄漏）。
	rtB.Stop()
	rtC.Stop()
	if got := service.mux.ActiveSubscriptionCount(); got != 0 {
		t.Fatalf("全部规则停止后活跃订阅数=%d，期望 0", got)
	}
	if got := service.mux.WatchedDirectoryCount(); got != 0 {
		t.Fatalf("全部规则停止后监听目录数=%d，期望 0", got)
	}
}

func TestStabilityQueueCheckRunsStatOutsideLock(t *testing.T) {
	dir := t.TempDir()
	fileA := filepath.Join(dir, "a.mkv")
	fileB := filepath.Join(dir, "b.mkv")
	writeFileWithMtime(t, fileA, []byte("a"), time.Unix(1700002000, 0))
	writeFileWithMtime(t, fileB, []byte("b"), time.Unix(1700002000, 0))

	enteredStat := make(chan struct{})
	releaseStat := make(chan struct{})
	var statBlockedOnce atomic.Bool

	queue := NewStabilityQueue(StabilityQueueOptions{
		Now: func() time.Time { return time.Unix(1700002000, 0) },
		Stat: func(path string) (os.FileInfo, error) {
			if path == fileA && statBlockedOnce.CompareAndSwap(false, true) {
				close(enteredStat)
				<-releaseStat
			}
			return os.Stat(path)
		},
	})
	queue.Track(1, fileA)

	rule := &models.DirectoryUploadRule{
		BaseModel:   models.BaseModel{ID: 1},
		MonitorPath: dir,
	}
	checkDone := make(chan error, 1)
	go func() {
		_, err := queue.Check(rule)
		checkDone <- err
	}()

	select {
	case <-enteredStat:
	case <-time.After(2 * time.Second):
		t.Fatal("Check 未进入 Stat")
	}

	// 当 Check 阻塞在 Stat 中时，Track 与 PendingPaths 绝不能被互斥锁阻塞。
	concurrentOpDone := make(chan struct{})
	go func() {
		queue.Track(1, fileB)
		pending := queue.PendingPaths(1)
		if !slices.Contains(pending, fileB) {
			t.Errorf("并发 Track 后 PendingPaths 未包含 fileB: %v", pending)
		}
		close(concurrentOpDone)
	}()

	select {
	case <-concurrentOpDone:
	case <-time.After(500 * time.Millisecond):
		close(releaseStat)
		t.Fatal("StabilityQueue.Check 在持锁状态下执行了 Stat，阻塞了并发 Track/PendingPaths")
	}

	close(releaseStat)
	select {
	case err := <-checkDone:
		if err != nil {
			t.Fatalf("Check 返回错误: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("释放 Stat 后 Check 未完成")
	}
}

func TestGlobalStabilitySchedulerBoundedConcurrencyAndRaceSafety(t *testing.T) {
	var current atomic.Int32
	var maxConcurrent atomic.Int32
	var hits [7]atomic.Int32

	scheduler := NewStabilityScheduler(StabilitySchedulerOptions{
		WorkerCount: 2,
		Process: func(ctx context.Context, rule *models.DirectoryUploadRule) {
			c := current.Add(1)
			for {
				prev := maxConcurrent.Load()
				if c <= prev || maxConcurrent.CompareAndSwap(prev, c) {
					break
				}
			}
			defer current.Add(-1)
			if rule != nil && rule.ID >= 1 && rule.ID <= 6 {
				hits[rule.ID].Add(1)
			}
			select {
			case <-time.After(8 * time.Millisecond):
			case <-ctx.Done():
			}
		},
	})
	t.Cleanup(scheduler.Stop)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	for id := uint(1); id <= 6; id++ {
		scheduler.Register(ctx, &models.DirectoryUploadRule{BaseModel: models.BaseModel{ID: id}}, 5*time.Millisecond)
	}
	if got := scheduler.ActiveRuleCount(); got != 6 {
		t.Fatalf("ActiveRuleCount=%d，期望 6", got)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		allHit := true
		for id := 1; id <= 6; id++ {
			if hits[id].Load() == 0 {
				allHit = false
				break
			}
		}
		if allHit {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for id := 1; id <= 6; id++ {
		if hits[id].Load() == 0 {
			t.Fatalf("规则 %d 未被全局稳定性调度器执行", id)
		}
	}

	// 并发热更新与注销一半规则（-race 压测）。
	var wg sync.WaitGroup
	for id := uint(1); id <= 3; id++ {
		wg.Add(1)
		go func(ruleID uint) {
			defer wg.Done()
			scheduler.UpdateRule(&models.DirectoryUploadRule{BaseModel: models.BaseModel{ID: ruleID}, Name: "updated"})
			scheduler.Unregister(ruleID)
		}(id)
	}
	wg.Wait()

	if got := maxConcurrent.Load(); got > 2 {
		t.Fatalf("全局稳定性调度器并发峰值=%d，超出有界上限 2", got)
	}
	scheduler.Stop()
	if got := scheduler.ActiveRuleCount(); got != 0 {
		t.Fatalf("Stop 后 ActiveRuleCount=%d，期望 0", got)
	}
}

func TestStaggeredPollingAndMaxTwoConcurrentDirectoryScans(t *testing.T) {
	interval := 30 * time.Second
	if got := pollingStaggerDelay(0, interval); got != 0 {
		t.Fatalf("slot 0 stagger=%v，期望 0", got)
	}
	if got := pollingStaggerDelay(1, interval); got != 15*time.Second {
		t.Fatalf("slot 1 stagger=%v，期望 15s", got)
	}
	if got := pollingStaggerDelay(2, interval); got != 7500*time.Millisecond {
		t.Fatalf("slot 2 stagger=%v，期望 7.5s", got)
	}
	if got := pollingStaggerDelay(3, interval); got != 22500*time.Millisecond {
		t.Fatalf("slot 3 stagger=%v，期望 22.5s", got)
	}

	// 验证全局目录扫描并发硬上限 <= 2（含异步 EnqueueScan 与同步 ScanRule 混跑）。
	setupDirectoryUploadServiceTestDB(t)
	service := NewService(ServiceOptions{})
	t.Cleanup(service.Stop)

	var active atomic.Int32
	var maxActive atomic.Int32
	var completed atomic.Int32

	oldWalk := walkDirectory
	walkDirectory = func(root string, fn fs.WalkDirFunc) error {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer func() {
			active.Add(-1)
			completed.Add(1)
		}()
		time.Sleep(30 * time.Millisecond)
		return oldWalk(root, fn)
	}
	t.Cleanup(func() { walkDirectory = oldWalk })

	rules := make([]*models.DirectoryUploadRule, 0, 6)
	for range 6 {
		dir := t.TempDir()
		writeFileWithMtime(t, filepath.Join(dir, "video.mkv"), []byte("v"), time.Now())
		rules = append(rules, createUnboundRuleForTest(t, dir, "", false, false))
	}

	var wg sync.WaitGroup
	for i, rule := range rules {
		if i < 3 {
			service.EnqueueScan(context.Background(), rule, rule.MonitorPath)
		} else {
			wg.Add(1)
			go func(r *models.DirectoryUploadRule) {
				defer wg.Done()
				if _, err := service.ScanRule(context.Background(), r); err != nil {
					t.Errorf("并发 ScanRule 失败: %v", err)
				}
			}(rule)
		}
	}
	wg.Wait()
	service.ensureScanExecutor().Wait()

	if got := completed.Load(); got != 6 {
		t.Fatalf("完成扫描次数=%d，期望 6", got)
	}
	if got := maxActive.Load(); got > 2 {
		t.Fatalf("并发扫描峰值=%d，超出硬上限 2", got)
	}
}

func TestPerRuleDiffReloadGlobalExtensionsCallbackAndTriggerRuleScan(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	StopDirectoryUploadService()
	t.Cleanup(StopDirectoryUploadService)

	// 初始全局扩展名仅包含 .mkv。
	configsettings.SettingsGlobal.VideoExtArr = []string{".mkv"}
	configsettings.SettingsGlobal.MetaExtArr = []string{".nfo"}
	configsettings.PublishSettingsSnapshot(*configsettings.SettingsGlobal)

	dirA := t.TempDir()
	dirB := t.TempDir()
	ruleA := createUnboundRuleForTest(t, dirA, "", false, false) // 继承全局扩展名
	ruleB := createUnboundRuleForTest(t, dirB, "", false, false)
	if err := db.Db.Model(ruleA).Updates(map[string]any{
		"watch_mode":           models.DirectoryUploadWatchModePolling,
		"startup_scan_enabled": false,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(ruleB).Updates(map[string]any{
		"watch_mode":           models.DirectoryUploadWatchModePolling,
		"startup_scan_enabled": false,
		"video_exts_json":      `[".mkv"]`,
	}).Error; err != nil {
		t.Fatal(err)
	}

	if err := InitDirectoryUploadServiceWithError(); err != nil {
		t.Fatalf("初始化目录上传服务失败: %v", err)
	}
	service := globalService.service
	rtA := service.runtimeByRuleID(ruleA.ID)
	rtB := service.runtimeByRuleID(ruleB.ID)
	if rtA == nil || rtB == nil {
		t.Fatal("规则 A/B 未启动")
	}

	pendingA := filepath.Join(dirA, "keep.mkv")
	writeFileWithMtime(t, pendingA, []byte("keep"), time.Now())
	service.TrackPath(ruleA.ID, pendingA)

	// 1. 仅修改 ruleB -> Reload() 绝不重建 rtA，且保留 ruleA 待稳定文件。
	if err := db.Db.Model(ruleB).Update("overwrite_mode", models.DirectoryUploadOverwriteFailConflict).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.Reload(); err != nil {
		t.Fatalf("Reload 失败: %v", err)
	}
	if service.runtimeByRuleID(ruleA.ID) != rtA {
		t.Fatal("修改 ruleB 不应重建未变更的 ruleA 运行时")
	}
	if !slices.Contains(service.PendingPaths(ruleA.ID), pendingA) {
		t.Fatal("修改 ruleB 不应丢失 ruleA 的待稳定文件")
	}
	rtB2 := service.runtimeByRuleID(ruleB.ID)
	if rtB2 == nil || rtB2 == rtB {
		t.Fatal("修改后的 ruleB 应重建运行时")
	}

	// 2. 全局扩展名新增 .ts -> NotifyGlobalExtensionsChanged() 无需重启服务或 rtA 即可即时生效！
	tsA := filepath.Join(dirA, "live.ts")
	tsB := filepath.Join(dirB, "live.ts")
	writeFileWithMtime(t, tsA, []byte("ts-a"), time.Now())
	writeFileWithMtime(t, tsB, []byte("ts-b"), time.Now())

	configsettings.SettingsGlobal.VideoExtArr = []string{".mkv", ".ts"}
	configsettings.PublishSettingsSnapshot(*configsettings.SettingsGlobal)
	if err := NotifyGlobalExtensionsChanged(); err != nil {
		t.Fatalf("NotifyGlobalExtensionsChanged 失败: %v", err)
	}
	if globalService.service != service || service.runtimeByRuleID(ruleA.ID) != rtA {
		t.Fatal("全局扩展名刷新不应重启服务或替换 ruleA 运行时")
	}
	waitForPendingPath(t, service, ruleA.ID, tsA)
	// ruleB 显式配置了 [".mkv"]，不继承全局 .ts，因此不应接收 tsB。
	assertNoPendingPath(t, service, ruleB.ID, tsB)

	// 3. 新增 ruleC -> ReloadRule(ruleC.ID) 单条热加载 + TriggerRuleScan 按 ID 手动扫描。
	dirC := t.TempDir()
	fileC := filepath.Join(dirC, "manual.mkv")
	writeFileWithMtime(t, fileC, []byte("manual-scan"), time.Now())
	ruleC := createUnboundRuleForTest(t, dirC, "", false, false)
	if err := db.Db.Model(ruleC).Updates(map[string]any{
		"watch_mode":           models.DirectoryUploadWatchModePolling,
		"startup_scan_enabled": false,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := ReloadRule(ruleC.ID); err != nil {
		t.Fatalf("ReloadRule(ruleC) 失败: %v", err)
	}
	if service.runtimeByRuleID(ruleC.ID) == nil || service.runtimeByRuleID(ruleA.ID) != rtA {
		t.Fatal("ReloadRule 应启动 ruleC 且不中断 ruleA")
	}
	accepted, err := TriggerRuleScan(context.Background(), ruleC.ID)
	if err != nil {
		t.Fatalf("TriggerRuleScan 失败: %v", err)
	}
	if accepted != 1 || !slices.Contains(service.PendingPaths(ruleC.ID), fileC) {
		t.Fatalf("TriggerRuleScan 结果异常：accepted=%d pending=%v", accepted, service.PendingPaths(ruleC.ID))
	}
}

func TestWatchMultiplexerHighContentionNoDeadlock(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)

	service := NewService(ServiceOptions{
		StabilityCheckInterval: time.Hour,
	})
	t.Cleanup(service.Stop)
	mux := service.ensureWatchMultiplexer()

	// 先验证 fsWatcher.Add 失败时（目录不存在）正确回滚引用计数且不残留。
	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	missingRule := &models.DirectoryUploadRule{
		BaseModel:   models.BaseModel{ID: 9991},
		MonitorPath: missingDir,
		Recursive:   true,
	}
	if _, err := mux.Register(context.Background(), missingRule, nil, nil); err == nil {
		t.Fatal("注册不存在的监控目录应返回错误")
	}
	if got := mux.ActiveSubscriptionCount(); got != 0 {
		t.Fatalf("Add 失败回滚后 ActiveSubscriptionCount=%d，期望 0", got)
	}
	if got := mux.WatchedDirectoryCount(); got != 0 {
		t.Fatalf("Add 失败回滚后 WatchedDirectoryCount=%d，期望 0", got)
	}

	// 高竞争 -race 死锁回归压测：并发 Register/Unregister、动态子目录增删与高频文件写入事件风暴。
	const dirCount = 4
	dirs := make([]string, dirCount)
	for i := range dirCount {
		dirs[i] = t.TempDir()
	}

	testCtx, testCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer testCancel()

	done := make(chan struct{})
	go func() {
		defer close(done)

		stopFlood := make(chan struct{})
		var floodWG sync.WaitGroup
		for i, dir := range dirs {
			floodWG.Add(1)
			go func(idx int, root string) {
				defer floodWG.Done()
				seq := 0
				for {
					select {
					case <-stopFlood:
						return
					default:
					}
					seq++
					subDir := filepath.Join(root, fmt.Sprintf("sub-%d-%d", idx, seq%6))
					_ = os.MkdirAll(subDir, 0o755)
					filePath := filepath.Join(subDir, fmt.Sprintf("clip-%d.mkv", seq%8))
					_ = os.WriteFile(filePath, []byte("burst-event-payload"), 0o644)
					if seq%3 == 0 {
						_ = os.Remove(filePath)
						_ = os.Remove(subDir)
					}
				}
			}(i, dir)
		}

		var churnWG sync.WaitGroup
		for worker := range 4 {
			churnWG.Add(1)
			go func(workerID int) {
				defer churnWG.Done()
				for iter := range 25 {
					dir := dirs[(workerID+iter)%dirCount]
					rule := &models.DirectoryUploadRule{
						BaseModel:   models.BaseModel{ID: uint(workerID*100 + iter + 1)},
						AccountId:   1,
						SourceType:  models.SourceType115,
						Enabled:     true,
						MonitorPath: dir,
						Recursive:   true,
						WatchMode:   models.DirectoryUploadWatchModeFSNotify,
					}
					subCtx, subCancel := context.WithCancel(testCtx)
					sub, err := mux.Register(subCtx, rule, nil, nil)
					if err == nil && sub != nil {
						mux.UpdateRule(sub, rule)
						_ = mux.ActiveSubscriptionCount()
						_ = mux.WatchedDirectoryCount()
						time.Sleep(2 * time.Millisecond)
						subCancel()
						_ = mux.Unregister(sub)
					} else {
						subCancel()
					}
				}
			}(worker)
		}

		churnWG.Wait()
		close(stopFlood)
		floodWG.Wait()
		_ = mux.Close()
	}()

	select {
	case <-done:
	case <-testCtx.Done():
		t.Fatal("watchMultiplexer 高竞争压测超时，疑似发生三方 AB-BA 死锁")
	}

	if got := mux.ActiveSubscriptionCount(); got != 0 {
		t.Fatalf("关闭后 ActiveSubscriptionCount=%d，期望 0", got)
	}
	if got := mux.WatchedDirectoryCount(); got != 0 {
		t.Fatalf("关闭后 WatchedDirectoryCount=%d，期望 0", got)
	}
}
