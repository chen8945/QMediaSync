package directoryupload

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
)

func TestStartRuleStartupScanAddsExistingFilesToStabilityQueue(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.StartupScanEnabled = true

	service := NewService(ServiceOptions{})
	runtime, err := service.StartRule(context.Background(), rule)
	if err != nil {
		t.Fatalf("启动目录监控规则失败: %v", err)
	}
	defer runtime.Stop()

	waitForPendingPath(t, service, rule.ID, filePath)
}

func TestDirectoryUploadStartupReportsIncompleteRules(t *testing.T) {
	for _, global := range []bool{false, true} {
		t.Run(fmt.Sprint(global), func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			StopDirectoryUploadService()
			t.Cleanup(StopDirectoryUploadService)
			path, healthy := createDirectoryUploadRuleForTest(t, t.TempDir())
			missing := filepath.Join(t.TempDir(), "missing")
			broken := &models.DirectoryUploadRule{SyncPathId: models.UintPtr(path.ID), AccountId: path.AccountId, Enabled: true, MonitorPath: missing, RemoteRootPath: "/remote", RemoteRootId: "remote-root", WatchMode: models.DirectoryUploadWatchModeFSNotify, StartupScanEnabled: true}
			if err := db.Db.Create(broken).Error; err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			service := NewService(ServiceOptions{})
			var err error
			if global {
				err = InitDirectoryUploadServiceWithError()
				service = globalService.service
			} else {
				defer service.Stop()
				err = service.Start(ctx)
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("启动不完整应返回原始目录错误：%v", err)
			}
			if service == nil || service.runtimeByRuleID(healthy.ID) == nil || service.runtimeByRuleID(broken.ID) != nil {
				t.Fatal("启动失败不应丢弃其他已成功的规则")
			}
			if global {
				if err := os.Mkdir(missing, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := ReloadDirectoryUploadServiceWithError(); err != nil {
					t.Fatal(err)
				}
				if globalService.service.runtimeByRuleID(broken.ID) == nil {
					t.Fatal("目录恢复后未启动原失败规则")
				}
			}
		})
	}
}

func TestReloadDirectoryUploadRetriesOnlyMissingRules(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	StopDirectoryUploadService()
	t.Cleanup(StopDirectoryUploadService)
	missing := filepath.Join(t.TempDir(), "missing")
	path, broken := createDirectoryUploadRuleForTest(t, missing)
	if err := db.Db.Model(broken).Updates(map[string]any{"watch_mode": models.DirectoryUploadWatchModePolling, "startup_scan_enabled": true}).Error; err != nil {
		t.Fatal(err)
	}
	monitor := t.TempDir()
	healthy := &models.DirectoryUploadRule{SyncPathId: models.UintPtr(path.ID), AccountId: path.AccountId, Enabled: true, MonitorPath: monitor, RemoteRootPath: "/remote", RemoteRootId: "remote-root", WatchMode: models.DirectoryUploadWatchModePolling}
	if err := db.Db.Create(healthy).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(healthy).Update("startup_scan_enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := InitDirectoryUploadServiceWithError(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("未报告失败规则：%v", err)
	}
	service := globalService.service
	original := service.runtimeByRuleID(healthy.ID)
	file := filepath.Join(monitor, "pending.mkv")
	writeFileWithMtime(t, file, []byte("fixture"), time.Now())
	if accepted, err := service.ScanRule(t.Context(), healthy); err != nil || accepted != 1 {
		t.Fatalf("健康规则未发现候选文件：%d %v", accepted, err)
	}
	assertPreserved := func() {
		t.Helper()
		if globalService.service != service || service.runtimeByRuleID(healthy.ID) != original || !slices.Equal(service.PendingPaths(healthy.ID), []string{file}) {
			t.Fatal("失败规则重试中断了健康监控或丢失待稳定文件")
		}
	}
	for range 2 {
		if err := ReloadDirectoryUploadServiceWithError(); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("失败规则应继续返回错误：%v", err)
		}
		assertPreserved()
	}
	if err := os.Mkdir(missing, 0o755); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := ReloadDirectoryUploadServiceWithError(); err != nil {
			t.Fatal(err)
		}
		assertPreserved()
		if service.runtimeByRuleID(broken.ID) == nil || len(service.runtimeStatuses()) != 2 {
			t.Fatal("恢复后应补启失败规则，且不重复启动已有规则")
		}
	}
}

func TestStopDuringMissingRuleStartupDoesNotLeaveRuntime(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	StopDirectoryUploadService()
	t.Cleanup(StopDirectoryUploadService)
	monitor := filepath.Join(t.TempDir(), "missing")
	_, rule := createDirectoryUploadRuleForTest(t, monitor)
	if err := db.Db.Model(rule).Updates(map[string]any{"watch_mode": models.DirectoryUploadWatchModeFSNotify, "startup_scan_enabled": true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := InitDirectoryUploadServiceWithError(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("未报告启动失败：%v", err)
	}
	if err := os.Mkdir(monitor, 0o755); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	releaseStartup := sync.OnceFunc(func() { close(release) })
	defer releaseStartup()
	watcher := &fakeRuleWatcher{onStart: func() { close(entered); <-release }}
	service := globalService.service
	service.watcherFactory = func(*Service, *models.DirectoryUploadRule) (RuleWatcher, error) { return watcher, nil }
	reloaded := make(chan error, 1)
	go func() { reloaded <- ReloadDirectoryUploadServiceWithError() }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("未开始补启失败规则")
	}
	stopped := make(chan struct{})
	go func() { StopDirectoryUploadService(); close(stopped) }()
	select {
	case <-service.runContext.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("停止未取消补启规则")
	}
	releaseStartup()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("补启与停止未退出")
	}
	if err := <-reloaded; err == nil {
		t.Fatal("停止后不应报告补启成功")
	}
	if !watcher.closed.Load() || len(GetDirectoryUploadRuntimeStatuses()) != 0 || len(service.runtimeStatuses()) != 0 {
		t.Fatal("停止后仍遗留补启的监控")
	}
}

func TestReloadDirectoryUploadPreservesUnchangedRuntimeAndRetriesFailure(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	StopDirectoryUploadService()
	t.Cleanup(StopDirectoryUploadService)
	monitor := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitor)
	if err := db.Db.Model(rule).Updates(map[string]any{"watch_mode": models.DirectoryUploadWatchModePolling, "startup_scan_enabled": false}).Error; err != nil {
		t.Fatal(err)
	}
	if err := InitDirectoryUploadServiceWithError(); err != nil {
		t.Fatal(err)
	}
	service := globalService.service
	original := service.runtimeByRuleID(rule.ID)
	if original == nil {
		t.Fatal("目录监控未启动")
	}
	file := filepath.Join(monitor, "pending.mkv")
	writeFileWithMtime(t, file, []byte("fixture"), time.Now())
	if _, err := service.ScanRule(t.Context(), rule); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(rule).UpdateColumn("updated_at", time.Now().UTC().UnixMilli()+1000).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&models.SyncPath{}).Where("id = ?", rule.SyncPathIDValue()).Update("meta_exts_json", `[".jpg"]`).Error; err != nil {
		t.Fatal(err)
	}
	if err := ReloadDirectoryUploadServiceWithError(); err != nil {
		t.Fatal(err)
	}
	if globalService.service != service || service.runtimeByRuleID(rule.ID) != original || len(service.PendingPaths(rule.ID)) != 1 {
		t.Fatal("时间戳和未启用的元数据扩展名变化不应中断监控或丢失待处理文件")
	}
	failure := errors.New("fixture: query failed")
	if err := db.Db.Callback().Query().Before("gorm:query").Register("directory-reload:read-failure", func(tx *gorm.DB) { tx.AddError(failure) }); err != nil {
		t.Fatal(err)
	}
	err := ReloadDirectoryUploadServiceWithError()
	db.Db.Callback().Query().Remove("directory-reload:read-failure")
	if !errors.Is(err, failure) || globalService.service != service {
		t.Fatal("读取配置失败不应停止已有监控")
	}
	original.recordError(errors.New("fixture: watcher failed"))
	if err := ReloadDirectoryUploadServiceWithError(); err != nil {
		t.Fatal(err)
	}
	recovered := globalService.service.runtimeByRuleID(rule.ID)
	if globalService.service != service || recovered == nil || recovered == original || recovered.status().LastError != "" {
		t.Fatal("相同配置下应按规则粒度恢复异常监控而不销毁整个服务")
	}
	if err := db.Db.Model(rule).Update("recursive", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := ReloadDirectoryUploadServiceWithError(); err != nil {
		t.Fatalf("监控配置变化后应重新应用：%v", err)
	}
	updated := globalService.service.runtimeByRuleID(rule.ID)
	if globalService.service != service || updated == nil || updated == recovered {
		t.Fatal("监控配置变化后应按规则粒度重建该规则运行时而不销毁整个服务")
	}
}

func TestReloadDirectoryUploadRecoversRecreatedMonitorRoot(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	StopDirectoryUploadService()
	t.Cleanup(StopDirectoryUploadService)
	monitor := filepath.Join(t.TempDir(), "monitor")
	if err := os.Mkdir(monitor, 0o755); err != nil {
		t.Fatal(err)
	}
	_, rule := createDirectoryUploadRuleForTest(t, monitor)
	if err := db.Db.Model(rule).Updates(map[string]any{"watch_mode": models.DirectoryUploadWatchModeFSNotify, "startup_scan_enabled": false}).Error; err != nil {
		t.Fatal(err)
	}
	if err := InitDirectoryUploadServiceWithError(); err != nil {
		t.Fatal(err)
	}
	original := globalService.service
	if err := os.Remove(monitor); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for original.runtimeByRuleID(rule.ID).status().LastError == "" {
		if time.Now().After(deadline) {
			t.Fatal("监控根目录被删除后应报告监听异常")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := os.Mkdir(monitor, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ReloadDirectoryUploadServiceWithError(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(monitor, "new.mkv")
	writeFileWithMtime(t, file, []byte("fixture"), time.Now())
	waitForPendingPath(t, globalService.service, rule.ID, file)
}

func TestReloadDirectoryUploadAppliesEffectiveExtensions(t *testing.T) {
	for _, test := range []struct {
		name     string
		metadata bool
		inherit  bool
	}{
		{name: "目录视频扩展名"},
		{name: "目录元数据扩展名", metadata: true},
		{name: "继承视频扩展名", inherit: true},
		{name: "继承元数据扩展名", metadata: true, inherit: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			StopDirectoryUploadService()
			t.Cleanup(StopDirectoryUploadService)
			monitor := t.TempDir()
			path, rule := createDirectoryUploadRuleForTest(t, monitor)
			column, ext, initial, changed := "video_exts_json", ".avi", `[".mkv"]`, `[".mkv",".avi"]`
			if test.metadata {
				column, ext, initial, changed = "meta_exts_json", ".srt", `[".nfo"]`, `[".nfo",".srt"]`
			}
			if test.inherit {
				initial = "[]"
			}
			if err := db.Db.Model(path).Update(column, initial).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Model(rule).Updates(map[string]any{"watch_mode": models.DirectoryUploadWatchModeFSNotify, "startup_scan_enabled": true, "upload_metadata": test.metadata}).Error; err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(monitor, "existing"+ext)
			writeFileWithMtime(t, file, []byte("fixture"), time.Now())
			if err := InitDirectoryUploadServiceWithError(); err != nil {
				t.Fatal(err)
			}
			original := globalService.service
			waitForRuntimeScanCandidates(t, original.runtimeByRuleID(rule.ID), 0)
			if test.inherit {
				if test.metadata {
					configsettings.SettingsGlobal.MetaExtArr = []string{".nfo", ext}
				} else {
					configsettings.SettingsGlobal.VideoExtArr = []string{".mkv", ext}
				}
				configsettings.PublishSettingsSnapshot(*configsettings.SettingsGlobal)
			} else if err := db.Db.Model(path).Update(column, changed).Error; err != nil {
				t.Fatal(err)
			}
			if err := ReloadDirectoryUploadServiceWithError(); err != nil {
				t.Fatal(err)
			}
			service := globalService.service
			waitForPendingPath(t, service, rule.ID, file)
			waitForRuntimeScanCandidates(t, service.runtimeByRuleID(rule.ID), 1)
			// 顺序、重复项和继承方式变化不改变允许范围，不应重启并丢失待处理文件。
			reordered := `[".avi",".mkv",".avi"]`
			if test.metadata {
				reordered = `[".srt",".nfo",".srt"]`
			}
			if err := db.Db.Model(path).Update(column, reordered).Error; err != nil {
				t.Fatal(err)
			}
			if err := ReloadDirectoryUploadServiceWithError(); err != nil {
				t.Fatal(err)
			}
			if globalService.service != service || !slices.Contains(service.PendingPaths(rule.ID), file) {
				t.Fatal("生效扩展名未变化时应保留监控及待处理文件")
			}
		})
	}
}

func TestRuntimeStatusRecordsStartupWatcherScan(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "startup.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(710, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModeFSNotify
	rule.StartupScanEnabled = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("更新目录监控规则失败: %v", err)
	}

	service := NewService(ServiceOptions{
		StabilityCheckInterval: time.Hour,
		WatcherFactory: func(*Service, *models.DirectoryUploadRule) (RuleWatcher, error) {
			return &fakeRuleWatcher{}, nil
		},
	})
	runtime, err := service.StartRule(context.Background(), rule)
	if err != nil {
		t.Fatalf("启动 fsnotify 目录监控规则失败: %v", err)
	}
	defer runtime.Stop()

	waitForPendingPath(t, service, rule.ID, filePath)

	status := runtime.status()
	if status.ConfiguredMode != string(models.DirectoryUploadWatchModeFSNotify) {
		t.Fatalf("configured_mode=%q，期望 fsnotify", status.ConfiguredMode)
	}
	if status.ActualMode != string(RuleRuntimeModeWatcher) {
		t.Fatalf("actual_mode=%q，期望 watcher", status.ActualMode)
	}
	if status.LastScanAt == 0 {
		t.Fatal("启动扫描应记录 last_scan_at")
	}
	if status.LastScanCandidates != 1 || status.LastScanSkipped != 0 {
		t.Fatalf("scan stats=%+v，期望启动扫描候选 1 跳过 0", status)
	}
}

func TestStartRulePollingFindsNewFiles(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModePolling
	rule.StartupScanEnabled = false

	service := NewService(ServiceOptions{PollInterval: 10 * time.Millisecond})
	runtime, err := service.StartRule(context.Background(), rule)
	if err != nil {
		t.Fatalf("启动 polling 目录监控规则失败: %v", err)
	}
	defer runtime.Stop()

	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
	waitForPendingPath(t, service, rule.ID, filePath)
}

func TestPollingSnapshotTracksOnlyNewAndChangedFiles(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModePolling
	rule.StartupScanEnabled = false

	service := NewService(ServiceOptions{})
	runtime := &RuleRuntime{}
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(100, 0))
	tracked, err := service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
	if err != nil {
		t.Fatalf("执行 polling 快照扫描失败: %v", err)
	}
	if tracked != 1 {
		t.Fatalf("tracked=%d，期望首次发现文件入队", tracked)
	}
	waitForPendingPath(t, service, rule.ID, filePath)

	removePendingPathForTest(t, service, rule.ID, filePath)
	tracked, err = service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
	if err != nil {
		t.Fatalf("执行未变化文件 polling 快照扫描失败: %v", err)
	}
	if tracked != 0 {
		t.Fatalf("tracked=%d，期望未变化文件不重复入队", tracked)
	}
	assertNoPendingPath(t, service, rule.ID, filePath)

	writeFileWithMtime(t, filePath, []byte("movie changed"), time.Unix(101, 0))
	tracked, err = service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
	if err != nil {
		t.Fatalf("执行变化文件 polling 快照扫描失败: %v", err)
	}
	if tracked != 1 {
		t.Fatalf("tracked=%d，期望 fingerprint 变化后重新入队", tracked)
	}
	waitForPendingPath(t, service, rule.ID, filePath)
}

func TestPollingSnapshotBuildsBaselineWhenStartupScanDisabled(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(200, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModePolling
	rule.StartupScanEnabled = false

	service := NewService(ServiceOptions{
		PollInterval:           time.Hour,
		StabilityCheckInterval: time.Hour,
	})
	runtime, err := service.StartRule(context.Background(), rule)
	if err != nil {
		t.Fatalf("启动 polling 目录监控规则失败: %v", err)
	}
	defer runtime.Stop()

	assertNoPendingPath(t, service, rule.ID, filePath)

	writeFileWithMtime(t, filePath, []byte("movie changed"), time.Unix(201, 0))
	tracked, err := service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
	if err != nil {
		t.Fatalf("执行 baseline 后 polling 快照扫描失败: %v", err)
	}
	if tracked != 1 {
		t.Fatalf("tracked=%d，期望 baseline 后文件变化入队", tracked)
	}
	waitForPendingPath(t, service, rule.ID, filePath)
}

func TestPollingSnapshotStartupScanDoesNotRepeatSameFingerprint(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(300, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModePolling
	rule.StartupScanEnabled = true

	service := NewService(ServiceOptions{
		PollInterval:           time.Hour,
		StabilityCheckInterval: time.Hour,
	})
	runtime, err := service.StartRule(context.Background(), rule)
	if err != nil {
		t.Fatalf("启动 polling 目录监控规则失败: %v", err)
	}
	defer runtime.Stop()

	waitForPendingPath(t, service, rule.ID, filePath)
	removePendingPathForTest(t, service, rule.ID, filePath)
	tracked, err := service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
	if err != nil {
		t.Fatalf("执行启动扫描后的 polling 快照扫描失败: %v", err)
	}
	if tracked != 0 {
		t.Fatalf("tracked=%d，期望启动扫描初始化 snapshot 后不重复入队", tracked)
	}
	assertNoPendingPath(t, service, rule.ID, filePath)

	writeFileWithMtime(t, filePath, []byte("movie changed"), time.Unix(301, 0))
	tracked, err = service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
	if err != nil {
		t.Fatalf("执行启动扫描后的变化文件 polling 快照扫描失败: %v", err)
	}
	if tracked != 1 {
		t.Fatalf("tracked=%d，期望启动扫描后 fingerprint 变化重新入队", tracked)
	}
	waitForPendingPath(t, service, rule.ID, filePath)
}

func TestPollingSnapshotPartialErrorTracksDiscoveredChangesWithoutReplacingSnapshot(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie changed"), time.Unix(400, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModePolling

	runtime := &RuleRuntime{}
	runtime.replaceSnapshot(map[string]string{
		"movie.mkv": "v1:5:399000000000",
		"old.mkv":   "v1:3:398000000000",
	})
	service := NewService(ServiceOptions{})
	result := scanResult{
		Accepted: 1,
		Snapshot: map[string]string{
			"movie.mkv": models.BuildDirectoryUploadSourceFingerprint(int64(len("movie changed")), time.Unix(400, 0).UnixNano()),
		},
	}

	tracked := service.applyPollingSnapshotResult(runtime, rule, result, pollingSnapshotDiff, false)

	if tracked != 1 {
		t.Fatalf("tracked=%d，期望部分扫描错误时仍提交已发现的变化文件", tracked)
	}
	waitForPendingPath(t, service, rule.ID, filePath)
	snapshot := runtime.snapshot()
	if _, ok := snapshot["old.mkv"]; !ok {
		t.Fatalf("部分扫描错误不应整体替换 snapshot，got=%v", snapshot)
	}
}

func TestPollingSnapshotSkipsUnsafeRelativePath(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModePolling
	service := NewService(ServiceOptions{})
	runtime := &RuleRuntime{}
	result := scanResult{
		Accepted: 1,
		Snapshot: map[string]string{
			"../outside.mkv": models.BuildDirectoryUploadSourceFingerprint(1, time.Unix(410, 0).UnixNano()),
		},
	}

	tracked := service.applyPollingSnapshotResult(runtime, rule, result, pollingSnapshotDiff, true)

	if tracked != 0 {
		t.Fatalf("tracked=%d，期望跳过越界 relative_path", tracked)
	}
	if got := service.PendingPaths(rule.ID); len(got) != 0 {
		t.Fatalf("越界 relative_path 不应加入稳定性队列，got=%v", got)
	}
	if snapshot := runtime.snapshot(); len(snapshot) != 0 {
		t.Fatalf("越界 relative_path 不应写入 polling snapshot，got=%v", snapshot)
	}
}

func TestLocalPathFromSnapshotRelPreservesBackslashFilenameOnPOSIX(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 使用反斜杠作为路径分隔符，POSIX 合法反斜杠文件名场景不适用")
	}
	monitorPath := t.TempDir()
	tests := []struct {
		name          string
		rel           string
		wantCleanRel  string
		wantLocalPath string
	}{
		{
			name:          "文件名中包含反斜杠",
			rel:           "movie\\part.mkv",
			wantCleanRel:  "movie\\part.mkv",
			wantLocalPath: filepath.Join(monitorPath, "movie\\part.mkv"),
		},
		{
			name:          "文件名以反斜杠开头",
			rel:           "\\leading.mkv",
			wantCleanRel:  "\\leading.mkv",
			wantLocalPath: filepath.Join(monitorPath, "\\leading.mkv"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanRel, localPath, ok := localPathFromSnapshotRel(monitorPath, tt.rel)
			if !ok {
				t.Fatalf("rel=%q 应恢复为监控目录内合法文件路径", tt.rel)
			}
			if cleanRel != tt.wantCleanRel {
				t.Fatalf("cleanRel=%q，期望保留反斜杠文件名 %q", cleanRel, tt.wantCleanRel)
			}
			if localPath != tt.wantLocalPath {
				t.Fatalf("localPath=%q，期望 %q", localPath, tt.wantLocalPath)
			}
		})
	}
}

func TestPollingSnapshotTracksSymlinkTargetFingerprintChange(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	targetPath := filepath.Join(monitorPath, "target.bin")
	linkPath := filepath.Join(monitorPath, "linked.mkv")
	writeFileWithMtime(t, targetPath, []byte("target"), time.Unix(430, 0))
	testfs.Symlink(t, targetPath, linkPath)
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModePolling

	service := NewService(ServiceOptions{})
	runtime := &RuleRuntime{}
	tracked, err := service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
	if err != nil {
		t.Fatalf("执行 symlink polling 快照扫描失败: %v", err)
	}
	if tracked != 1 {
		t.Fatalf("tracked=%d，期望首次发现 symlink 入队", tracked)
	}
	waitForPendingPath(t, service, rule.ID, linkPath)

	removePendingPathForTest(t, service, rule.ID, linkPath)
	writeFileWithMtime(t, targetPath, []byte("target changed"), time.Unix(431, 0))
	tracked, err = service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
	if err != nil {
		t.Fatalf("执行 symlink 目标变化后的 polling 快照扫描失败: %v", err)
	}
	if tracked != 1 {
		t.Fatalf("tracked=%d，期望 symlink 目标 fingerprint 变化后重新入队", tracked)
	}
	waitForPendingPath(t, service, rule.ID, linkPath)
}

func TestPollingSnapshotSkipsSymlinkEscapingMonitor(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	outsideTarget := filepath.Join(t.TempDir(), "outside.mkv")
	linkPath := filepath.Join(monitorPath, "linked.mkv")
	writeFileWithMtime(t, outsideTarget, []byte("outside"), time.Unix(431, 0))
	testfs.Symlink(t, outsideTarget, linkPath)
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModePolling

	service := NewService(ServiceOptions{})
	runtime := &RuleRuntime{}
	tracked, err := service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
	if err != nil {
		t.Fatalf("执行越界 symlink polling 快照扫描失败: %v", err)
	}
	if tracked != 0 {
		t.Fatalf("tracked=%d，期望越界 symlink 不入队", tracked)
	}
	if pending := service.PendingPaths(rule.ID); len(pending) != 0 {
		t.Fatalf("pending paths=%v，期望越界 symlink 不进入稳定性队列", pending)
	}
}

func TestScanRootWithSnapshotKeepsPartialResultWhenWalkDirFails(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "a.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(420, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	service := NewService(ServiceOptions{})
	// 目录在遍历中被替换成文件时，Windows 返回“路径不存在”而 POSIX 返回 ENOTDIR；
	// 用遍历入口注入确定的错误，核对“保留已发现文件并返回错误”在各平台一致。
	injected := errors.New("walk interrupted")
	previous := walkDirectory
	t.Cleanup(func() { walkDirectory = previous })
	walkDirectory = func(root string, fn fs.WalkDirFunc) error {
		if err := previous(root, fn); err != nil {
			return err
		}
		return injected
	}

	result, err := service.scanRootWithSnapshotAndTrack(context.Background(), rule, monitorPath, nil)

	if !errors.Is(err, injected) {
		t.Fatalf("遍历错误未返回：%v", err)
	}
	if result.Accepted != 1 {
		t.Fatalf("accepted=%d，期望保留错误前已发现文件", result.Accepted)
	}
	if _, ok := result.Snapshot["a.mkv"]; !ok {
		t.Fatalf("partial snapshot 未包含错误前已发现文件，got=%v", result.Snapshot)
	}
}

func TestStartRulePollingBaselineFailureDoesNotBlockStartup(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := filepath.Join(t.TempDir(), "missing")
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModePolling
	rule.StartupScanEnabled = false

	service := NewService(ServiceOptions{
		PollInterval:           time.Hour,
		StabilityCheckInterval: time.Hour,
	})
	runtime, err := service.StartRule(context.Background(), rule)
	if err != nil {
		t.Fatalf("polling baseline 建立失败不应阻止规则启动: %v", err)
	}
	defer runtime.Stop()
	if runtime.Mode != RuleRuntimeModePolling {
		t.Fatalf("runtime mode=%s，期望 polling", runtime.Mode)
	}
}

func TestStartRulePollingBaselineCanceledContextReturnsError(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModePolling
	rule.StartupScanEnabled = false
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	service := NewService(ServiceOptions{})
	runtime, err := service.StartRule(ctx, rule)
	if runtime != nil {
		runtime.Stop()
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("baseline ctx 取消应返回 context.Canceled，got=%v", err)
	}
}

func TestScanSubtreeEnqueueMergesSameRuleAndRoot(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	var calls atomic.Int32

	service := NewService(ServiceOptions{})
	service.scanExecutor = newScanExecutorWithScanFunc(1, func(ctx context.Context, _ *models.DirectoryUploadRule, _ string) (int, error) {
		calls.Add(1)
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		close(finished)
		return 0, nil
	})

	service.EnqueueScan(context.Background(), rule, monitorPath)
	waitForSignal(t, started, "等待服务扫描启动")
	service.EnqueueScan(context.Background(), rule, monitorPath)
	service.EnqueueScan(context.Background(), rule, filepath.Join(monitorPath, "."))

	if got := calls.Load(); got != 1 {
		t.Fatalf("scan calls=%d，期望同一目录连续提交只执行一次", got)
	}
	close(release)
	waitForSignal(t, finished, "等待服务扫描结束")
}

func TestStartRuleStartupScanPreflightFailsForInvalidRoot(t *testing.T) {
	tests := []struct {
		name      string
		prepare   func(t *testing.T, rule *models.DirectoryUploadRule)
		wantError string
	}{
		{
			name: "监控目录不存在",
			prepare: func(t *testing.T, rule *models.DirectoryUploadRule) {
				rule.MonitorPath = filepath.Join(t.TempDir(), "missing")
			},
			wantError: "启动补偿扫描失败",
		},
		{
			name: "监控路径不是目录",
			prepare: func(t *testing.T, rule *models.DirectoryUploadRule) {
				filePath := filepath.Join(t.TempDir(), "movie.mkv")
				writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
				rule.MonitorPath = filePath
			},
			wantError: "启动补偿扫描失败",
		},
		{
			name: "同步目录缺失",
			prepare: func(t *testing.T, rule *models.DirectoryUploadRule) {
				rule.SyncPathId = models.UintPtr(999_999)
			},
			wantError: "启动补偿扫描失败",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			monitorPath := t.TempDir()
			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			rule.WatchMode = models.DirectoryUploadWatchModePolling
			rule.StartupScanEnabled = true
			tt.prepare(t, rule)

			service := NewService(ServiceOptions{})
			runtime, err := service.StartRule(context.Background(), rule)
			if runtime != nil {
				runtime.Stop()
			}
			if err == nil {
				t.Fatal("启动查漏基础校验失败时 StartRule 应返回错误")
			}
			if !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("StartRule error=%v，期望包含 %q", err, tt.wantError)
			}
		})
	}
}

func TestStartRuleAutoFallsBackToPollingWhenWatcherFails(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModeAuto
	rule.StartupScanEnabled = false
	var watcherFactoryCalls atomic.Int32

	service := NewService(ServiceOptions{
		PollInterval: 10 * time.Millisecond,
		watchModeDetector: &fakeWatchModeDetector{
			filesystemType: "ext4",
			limits: inotifyLimits{
				Available:        true,
				MaxUserWatches:   1024,
				MaxUserInstances: 128,
			},
			directoryCount: 1,
		},
		WatcherFactory: func(*Service, *models.DirectoryUploadRule) (RuleWatcher, error) {
			watcherFactoryCalls.Add(1)
			return nil, errors.New("watcher unavailable")
		},
	})
	runtime, err := service.StartRule(context.Background(), rule)
	if err != nil {
		t.Fatalf("auto fallback 启动失败: %v", err)
	}
	defer runtime.Stop()
	if runtime.Mode != RuleRuntimeModePolling {
		t.Fatalf("runtime mode=%s，期望 fallback 到 polling", runtime.Mode)
	}
	if got := watcherFactoryCalls.Load(); got != 1 {
		t.Fatalf("watcher factory calls=%d，期望 auto 先尝试创建 watcher", got)
	}

	filePath := filepath.Join(monitorPath, "episode.mp4")
	writeFileWithMtime(t, filePath, []byte("episode"), time.Now())
	waitForPendingPath(t, service, rule.ID, filePath)
}

func TestStartRuleAutoUsesPollingDecisionWithoutCreatingWatcher(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModeAuto
	rule.StartupScanEnabled = false
	var watcherFactoryCalls atomic.Int32

	service := NewService(ServiceOptions{
		PollInterval:           time.Hour,
		StabilityCheckInterval: time.Hour,
		watchModeDetector: &fakeWatchModeDetector{
			filesystemType: "fuse.mergerfs",
			limits: inotifyLimits{
				Available:        true,
				MaxUserWatches:   1024,
				MaxUserInstances: 128,
			},
			directoryCount: 1,
		},
		WatcherFactory: func(*Service, *models.DirectoryUploadRule) (RuleWatcher, error) {
			watcherFactoryCalls.Add(1)
			return nil, errors.New("不应创建 watcher")
		},
	})
	runtime, err := service.StartRule(context.Background(), rule)
	if err != nil {
		t.Fatalf("auto 决策为 polling 时启动失败: %v", err)
	}
	defer runtime.Stop()
	if runtime.Mode != RuleRuntimeModePolling {
		t.Fatalf("runtime mode=%s，期望 polling", runtime.Mode)
	}
	if got := watcherFactoryCalls.Load(); got != 0 {
		t.Fatalf("watcher factory calls=%d，auto 决策 polling 时不应创建 watcher", got)
	}
}

type fakeRuleWatcher struct {
	startErr error
	onStart  func()
	closed   atomic.Bool
}

func (watcher *fakeRuleWatcher) Start(context.Context) error {
	if watcher.onStart != nil {
		watcher.onStart()
	}
	return watcher.startErr
}

func (watcher *fakeRuleWatcher) Close() error {
	watcher.closed.Store(true)
	return nil
}

type runtimeAwareFakeWatcher struct {
	recorder        *RuleRuntime
	startRecorder   *RuleRuntime
	startRecorderCh chan *RuleRuntime
}

func (watcher *runtimeAwareFakeWatcher) setRuntimeErrorRecorder(runtime *RuleRuntime) {
	watcher.recorder = runtime
}

func (watcher *runtimeAwareFakeWatcher) Start(context.Context) error {
	watcher.startRecorder = watcher.recorder
	if watcher.startRecorderCh != nil {
		watcher.startRecorderCh <- watcher.recorder
	}
	return nil
}

func (watcher *runtimeAwareFakeWatcher) Close() error {
	return nil
}

func TestStartRuleAutoCancellationDoesNotFallbackToPolling(t *testing.T) {
	tests := []struct {
		name     string
		ctx      func() context.Context
		detector *fakeWatchModeDetector
	}{
		{
			name: "detector 返回 context.Canceled",
			ctx: func() context.Context {
				return context.Background()
			},
			detector: &fakeWatchModeDetector{
				filesystemErr: context.Canceled,
				limits: inotifyLimits{
					Available:        true,
					MaxUserWatches:   1024,
					MaxUserInstances: 128,
				},
				directoryCount: 1,
			},
		},
		{
			name: "启动上下文已取消",
			ctx: func() context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx
			},
			detector: &fakeWatchModeDetector{
				filesystemType: "ext4",
				limits: inotifyLimits{
					Available:        true,
					MaxUserWatches:   1024,
					MaxUserInstances: 128,
				},
				directoryCount: 1,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			monitorPath := t.TempDir()
			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			rule.WatchMode = models.DirectoryUploadWatchModeAuto
			rule.StartupScanEnabled = false
			var watcherFactoryCalls atomic.Int32

			service := NewService(ServiceOptions{
				watchModeDetector: tt.detector,
				WatcherFactory: func(*Service, *models.DirectoryUploadRule) (RuleWatcher, error) {
					watcherFactoryCalls.Add(1)
					return &fakeRuleWatcher{}, nil
				},
			})
			runtime, err := service.StartRule(tt.ctx(), rule)
			if runtime != nil {
				runtime.Stop()
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("StartRule error=%v，期望 context.Canceled", err)
			}
			if runtime != nil {
				t.Fatalf("取消时不应返回可用 runtime，got=%+v", runtime)
			}
			if got := watcherFactoryCalls.Load(); got != 0 {
				t.Fatalf("watcher factory calls=%d，取消时不应继续创建 watcher", got)
			}
		})
	}
}

func TestStartFSNotifyRuleWatcherInjectsRuntimeBeforeStart(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModeFSNotify
	rule.StartupScanEnabled = false
	expectedRuntime := &RuleRuntime{RuleID: rule.ID}
	startRecorderCh := make(chan *RuleRuntime, 1)
	fakeWatcher := &runtimeAwareFakeWatcher{startRecorderCh: startRecorderCh}

	service := NewService(ServiceOptions{
		WatcherFactory: func(*Service, *models.DirectoryUploadRule) (RuleWatcher, error) {
			return fakeWatcher, nil
		},
	})
	watcher, err := service.startFSNotifyRuleWatcher(context.Background(), rule, expectedRuntime)
	if err != nil {
		t.Fatalf("启动 fake watcher 失败: %v", err)
	}
	if watcher != fakeWatcher {
		t.Fatalf("watcher=%+v，期望返回 fake watcher", watcher)
	}
	select {
	case got := <-startRecorderCh:
		if got != expectedRuntime {
			t.Fatalf("Start 中 recorder=%p，期望注入 runtime %p", got, expectedRuntime)
		}
	default:
		t.Fatal("fake watcher Start 未被调用")
	}
	if fakeWatcher.startRecorder != expectedRuntime {
		t.Fatalf("startRecorder=%p，期望注入 runtime %p", fakeWatcher.startRecorder, expectedRuntime)
	}
}

func TestStartRuleAutoWatcherStartCanceledDoesNotFallbackToPolling(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModeAuto
	rule.StartupScanEnabled = false
	var watcherFactoryCalls atomic.Int32

	service := NewService(ServiceOptions{
		PollInterval:           time.Hour,
		StabilityCheckInterval: time.Hour,
		watchModeDetector: &fakeWatchModeDetector{
			filesystemType: "ext4",
			limits: inotifyLimits{
				Available:        true,
				MaxUserWatches:   1024,
				MaxUserInstances: 128,
			},
			directoryCount: 1,
		},
		WatcherFactory: func(*Service, *models.DirectoryUploadRule) (RuleWatcher, error) {
			watcherFactoryCalls.Add(1)
			return &fakeRuleWatcher{startErr: context.Canceled}, nil
		},
	})

	runtime, err := service.StartRule(context.Background(), rule)
	if runtime != nil {
		runtime.Stop()
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("watcher Start 取消时 StartRule error=%v，期望 context.Canceled", err)
	}
	if runtime != nil {
		t.Fatalf("watcher Start 取消时不应 fallback 并返回 runtime，got=%+v", runtime)
	}
	if got := watcherFactoryCalls.Load(); got != 1 {
		t.Fatalf("watcher factory calls=%d，期望只尝试创建一次 watcher", got)
	}
}

func TestStartFSNotifyRuleWatcherClosesWatcherWhenContextCanceledAfterSuccessfulStart(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.StartupScanEnabled = false
	ctx, cancel := context.WithCancel(context.Background())
	fakeWatcher := &fakeRuleWatcher{onStart: cancel}

	service := NewService(ServiceOptions{
		WatcherFactory: func(*Service, *models.DirectoryUploadRule) (RuleWatcher, error) {
			return fakeWatcher, nil
		},
	})
	watcher, err := service.startFSNotifyRuleWatcher(ctx, rule, &RuleRuntime{RuleID: rule.ID})
	if watcher != nil {
		_ = watcher.Close()
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("watcher Start 成功后 ctx 取消应返回 context.Canceled，got=%v", err)
	}
	if watcher != nil {
		t.Fatalf("ctx 取消时不应返回 watcher，got=%+v", watcher)
	}
	if !fakeWatcher.closed.Load() {
		t.Fatal("ctx 取消时应关闭已启动的 watcher")
	}
}

func TestFSNotifyWatcherStartReturnsCanceledWhenContextCanceledDuringRecursiveAdd(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("真实 fsnotify 递归 Add 取消回归测试只在 Linux inotify 环境运行")
	}
	monitorPath := t.TempDir()
	const directoryCount = 4096
	for i := range directoryCount {
		if err := os.Mkdir(filepath.Join(monitorPath, fmt.Sprintf("dir-%04d", i)), 0o755); err != nil {
			t.Fatalf("创建测试目录失败: %v", err)
		}
	}

	service := NewService(ServiceOptions{})
	rule := &models.DirectoryUploadRule{
		MonitorPath: monitorPath,
		Recursive:   true,
	}
	watcher := &fsNotifyRuleWatcher{service: service, rule: rule}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t.Cleanup(func() {
		_ = watcher.Close()
	})

	errCh := make(chan error, 1)
	go func() {
		errCh <- watcher.Start(ctx)
	}()

	deadline := time.Now().Add(time.Second)
	for {
		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("取消前 watcher Start 已失败: %v", err)
			}
			t.Fatal("取消前 watcher Start 已成功返回，测试未覆盖递归 Add 期间取消")
		default:
		}

		watcher.mutex.Lock()
		started := watcher.watcher != nil
		watcher.mutex.Unlock()
		if started {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("等待真实 fsnotify watcher 初始化超时")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("递归 Add 期间 ctx 取消时 Start error=%v，期望 context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("递归 Add 期间 ctx 取消后 watcher Start 未返回")
	}
}

func TestStartRuleFSNotifyFailsWhenWatcherFails(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModeFSNotify
	rule.StartupScanEnabled = false

	service := NewService(ServiceOptions{
		WatcherFactory: func(*Service, *models.DirectoryUploadRule) (RuleWatcher, error) {
			return nil, errors.New("watcher unavailable")
		},
	})
	if _, err := service.StartRule(context.Background(), rule); err == nil {
		t.Fatal("fsnotify 模式下 watcher 初始化失败应直接报错")
	}
}

func TestStartRuleRejectsLegacyWatcherMode(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchMode("watcher")
	rule.StartupScanEnabled = false

	service := NewService(ServiceOptions{})
	if _, err := service.StartRule(context.Background(), rule); err == nil {
		t.Fatal("旧 watcher 监控模式不应继续兼容")
	}
}

func TestStartRunsProcessedCleanupOnStartupAndInterval(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(200_000, 0)}
	oldPath := filepath.Join(t.TempDir(), "missing-startup.mkv")
	startupRecord := &models.DirectoryUploadProcessedFile{
		SourceKey:         "cleanup-startup",
		LocalFullPath:     oldPath,
		SourceFingerprint: "v1:1:1",
		Result:            models.DirectoryUploadProcessedResultUploaded,
		ProcessedAt:       clock.Now().Add(-48 * time.Hour).UTC().UnixMilli(),
		LastSeenAt:        clock.Now().Add(-48 * time.Hour).UTC().UnixMilli(),
	}
	if err := db.Db.Create(startupRecord).Error; err != nil {
		t.Fatalf("创建启动清理 processed 记录失败: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	service := NewService(ServiceOptions{
		Now:                       clock.Now,
		ProcessedCleanupInterval:  10 * time.Millisecond,
		ProcessedMissingSourceTTL: 24 * time.Hour,
	})
	if err := service.Start(ctx); err != nil {
		cancel()
		t.Fatalf("启动目录上传服务失败: %v", err)
	}
	defer func() {
		cancel()
		service.Stop()
	}()

	waitForProcessedCount(t, 0)

	intervalPath := filepath.Join(t.TempDir(), "missing-interval.mkv")
	intervalRecord := &models.DirectoryUploadProcessedFile{
		SourceKey:         "cleanup-interval",
		LocalFullPath:     intervalPath,
		SourceFingerprint: "v1:2:2",
		Result:            models.DirectoryUploadProcessedResultRemoteExists,
		ProcessedAt:       clock.Now().Add(-48 * time.Hour).UTC().UnixMilli(),
		LastSeenAt:        clock.Now().Add(-48 * time.Hour).UTC().UnixMilli(),
	}
	if err := db.Db.Create(intervalRecord).Error; err != nil {
		t.Fatalf("创建周期清理 processed 记录失败: %v", err)
	}
	waitForProcessedCount(t, 0)
	if _, err := os.Stat(intervalPath); !os.IsNotExist(err) {
		t.Fatalf("测试源文件应保持缺失状态: %s err=%v", intervalPath, err)
	}
}

func waitForPendingPath(t *testing.T, service *Service, ruleID uint, filePath string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if slices.Contains(service.PendingPaths(ruleID), filePath) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待 pending path 超时: %s, got=%v", filePath, service.PendingPaths(ruleID))
}

func removePendingPathForTest(t *testing.T, service *Service, ruleID uint, filePath string) {
	t.Helper()
	if service == nil || service.queue == nil {
		t.Fatal("目录上传服务稳定性队列为空")
	}
	service.queue.mutex.Lock()
	defer service.queue.mutex.Unlock()

	delete(service.queue.candidates[ruleID], filePath)
}

func assertNoPendingPath(t *testing.T, service *Service, ruleID uint, filePath string) {
	t.Helper()
	for _, pending := range service.PendingPaths(ruleID) {
		if pending == filePath {
			t.Fatalf("文件不应在稳定性队列中: %s, got=%v", filePath, service.PendingPaths(ruleID))
		}
	}
}

func waitForProcessedCount(t *testing.T, want int64) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		var got int64
		if err := db.Db.Model(&models.DirectoryUploadProcessedFile{}).Count(&got).Error; err != nil {
			t.Fatalf("统计 processed 记录失败: %v", err)
		}
		if got == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	var got int64
	if err := db.Db.Model(&models.DirectoryUploadProcessedFile{}).Count(&got).Error; err != nil {
		t.Fatalf("统计 processed 记录失败: %v", err)
	}
	t.Fatalf("等待 processed 记录数量超时: got=%d want=%d", got, want)
}

func TestStopDuringMonitorReloadKeepsStateAccessibleAndPreventsRestart(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	StopDirectoryUploadService()
	t.Cleanup(StopDirectoryUploadService)
	_, rule := createDirectoryUploadRuleForTest(t, t.TempDir())
	if err := db.Db.Model(rule).Updates(map[string]any{"watch_mode": models.DirectoryUploadWatchModePolling, "startup_scan_enabled": false}).Error; err != nil {
		t.Fatal(err)
	}
	if err := InitDirectoryUploadServiceWithError(); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(rule).Update("recursive", false).Error; err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	if err := db.Db.Callback().Query().Before("gorm:query").Register("fixture:slow-reload", func(tx *gorm.DB) {
		if tx.Statement.Table == "directory_upload_rules" && once.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer db.Db.Callback().Query().Remove("fixture:slow-reload")
	reloaded := make(chan error, 1)
	go func() { reloaded <- ReloadDirectoryUploadServiceWithError() }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("未开始重载")
	}
	stopped := make(chan struct{})
	go func() { StopDirectoryUploadService(); close(stopped) }()
	// 状态读取必须能在 SQL 被延迟时推进；停止只在锁外等重载退出。
	deadline := time.Now().Add(5 * time.Second)
	for {
		globalService.Lock()
		detached := globalService.service == nil
		globalService.Unlock()
		if detached {
			break
		}
		if time.Now().After(deadline) {
			close(release)
			t.Fatal("慢重载持有共享状态锁")
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("停止与重载相互等待")
	}
	if err := <-reloaded; err == nil {
		t.Fatal("停止后的重载不应发布实例")
	}
	globalService.Lock()
	current := globalService.service
	globalService.Unlock()
	if current != nil {
		t.Fatal("退出后监控被旧重载复活")
	}
}

func TestServiceStopConcurrentWithReloadRuleAndGlobalExtensionsChanged(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	StopDirectoryUploadService()
	t.Cleanup(StopDirectoryUploadService)

	monitorA := t.TempDir()
	monitorB := t.TempDir()
	_, ruleA := createDirectoryUploadRuleForTest(t, monitorA)
	if err := db.Db.FirstOrCreate(&models.Account{
		BaseModel:  models.BaseModel{ID: ruleA.AccountId},
		Name:       "test-115-account",
		SourceType: models.SourceType115,
	}, models.Account{BaseModel: models.BaseModel{ID: ruleA.AccountId}}).Error; err != nil {
		t.Fatalf("创建测试账号失败: %v", err)
	}
	ruleB := &models.DirectoryUploadRule{
		AccountId:           ruleA.AccountId,
		SourceType:          models.SourceType115,
		Name:                "shutdown-race-b",
		Enabled:             true,
		MonitorPath:         monitorB,
		RemoteRootPath:      "/remote/b",
		RemoteRootId:        "cid-b",
		Recursive:           true,
		WatchMode:           models.DirectoryUploadWatchModeFSNotify,
		StartupScanEnabled:  false,
		StrmEnabled:         false,
		RefreshMediaServers: false,
	}
	if err := models.CreateDirectoryUploadRule(ruleB); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(ruleA).Updates(map[string]any{
		"watch_mode":           models.DirectoryUploadWatchModePolling,
		"startup_scan_enabled": false,
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 1. 直接针对 Service.Stop() 与 ReloadRule / Reload / OnGlobalExtensionsChanged 并发竞态压测。
	for i := range 12 {
		service := NewService(ServiceOptions{
			PollInterval:           time.Hour,
			StabilityCheckInterval: time.Hour,
		})
		if err := service.Start(context.Background()); err != nil {
			service.Stop()
			t.Fatalf("第 %d 轮启动服务失败: %v", i, err)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(4)
		go func() {
			defer wg.Done()
			<-start
			_ = service.ReloadRule(ruleA.ID)
			_ = service.ReloadRule(ruleB.ID)
		}()
		go func() {
			defer wg.Done()
			<-start
			_ = service.Reload()
		}()
		go func() {
			defer wg.Done()
			<-start
			configsettings.SettingsGlobal.VideoExtArr = []string{".mkv", fmt.Sprintf(".v%d", i)}
			configsettings.PublishSettingsSnapshot(*configsettings.SettingsGlobal)
			_ = service.OnGlobalExtensionsChanged()
		}()
		go func() {
			defer wg.Done()
			<-start
			service.Stop()
		}()
		close(start)
		wg.Wait()

		// Stop 结束后绝不能残留运行时、watcher 订阅或调度器规则。
		if statuses := service.runtimeStatuses(); len(statuses) != 0 {
			t.Fatalf("第 %d 轮 Stop 后仍残留运行时: %+v", i, statuses)
		}
		if service.mux != nil && service.mux.ActiveSubscriptionCount() != 0 {
			t.Fatalf("第 %d 轮 Stop 后仍残留 watcher 订阅: %d", i, service.mux.ActiveSubscriptionCount())
		}
		if service.scheduler != nil && service.scheduler.ActiveRuleCount() != 0 {
			t.Fatalf("第 %d 轮 Stop 后仍残留调度器规则: %d", i, service.scheduler.ActiveRuleCount())
		}

		// Stop 之后再次调用 ReloadRule / OnGlobalExtensionsChanged 绝不能复活任何运行时或后台任务。
		if err := service.ReloadRule(ruleA.ID); !errors.Is(err, context.Canceled) {
			t.Fatalf("Stop 后 ReloadRule 应返回 context.Canceled，实际: %v", err)
		}
		if err := service.OnGlobalExtensionsChanged(); err != nil {
			t.Fatalf("Stop 后 OnGlobalExtensionsChanged 不应报错: %v", err)
		}
		if statuses := service.runtimeStatuses(); len(statuses) != 0 {
			t.Fatalf("Stop 后再次重载不应复活运行时: %+v", statuses)
		}
	}

	// 2. 包级 StopDirectoryUploadService() 与 ReloadRule() / NotifyGlobalExtensionsChanged() 并发竞态。
	for i := range 8 {
		if err := InitDirectoryUploadServiceWithError(); err != nil {
			t.Fatalf("第 %d 轮全局初始化失败: %v", i, err)
		}
		service := globalService.service
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			<-start
			_ = ReloadRule(ruleA.ID)
			_ = ReloadRule(ruleB.ID)
		}()
		go func() {
			defer wg.Done()
			<-start
			_ = NotifyGlobalExtensionsChanged()
		}()
		go func() {
			defer wg.Done()
			<-start
			StopDirectoryUploadService()
		}()
		close(start)
		wg.Wait()

		if len(GetDirectoryUploadRuntimeStatuses()) != 0 {
			t.Fatalf("全局 Stop 后不应残留运行状态")
		}
		if service != nil && len(service.runtimeStatuses()) != 0 {
			t.Fatalf("全局 Stop 后旧服务实例不应残留运行时")
		}
	}
}

func TestRuleRuntimeStopDrainsInflightScanAndSkipsCanceledTracking(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(500, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModePolling
	rule.StartupScanEnabled = true

	walkEntered := make(chan struct{})
	releaseWalk := make(chan struct{})
	walkExited := make(chan struct{})
	var enterOnce sync.Once
	var exitOnce sync.Once

	previousWalk := walkDirectory
	t.Cleanup(func() {
		walkDirectory = previousWalk
	})
	walkDirectory = func(root string, fn fs.WalkDirFunc) error {
		enterOnce.Do(func() { close(walkEntered) })
		<-releaseWalk
		err := previousWalk(root, fn)
		exitOnce.Do(func() { close(walkExited) })
		return err
	}

	service := NewService(ServiceOptions{
		PollInterval:           time.Hour,
		StabilityCheckInterval: time.Hour,
	})
	runtime, err := service.StartRule(context.Background(), rule)
	if err != nil {
		t.Fatalf("启动规则失败: %v", err)
	}
	t.Cleanup(func() {
		select {
		case <-releaseWalk:
		default:
			close(releaseWalk)
		}
		runtime.Stop()
	})

	select {
	case <-walkEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("等待启动扫描进入目录遍历超时")
	}

	stopReturned := make(chan struct{})
	go func() {
		runtime.Stop()
		service.queue.ClearRule(rule.ID)
		close(stopReturned)
	}()

	select {
	case <-stopReturned:
		t.Fatal("在途 scanExecutor 扫描尚未退出时 RuleRuntime.Stop 不应提前返回")
	case <-time.After(25 * time.Millisecond):
	}

	close(releaseWalk)
	select {
	case <-stopReturned:
	case <-time.After(2 * time.Second):
		t.Fatal("释放目录遍历后 RuleRuntime.Stop 未返回")
	}
	select {
	case <-walkExited:
	default:
		t.Fatal("RuleRuntime.Stop 返回时在途目录遍历尚未退出")
	}
	if pending := service.PendingPaths(rule.ID); len(pending) != 0 {
		t.Fatalf("取消后的 polling 扫描不应向稳定性队列写入路径，got=%v", pending)
	}

	// Verify canceled scanPollingSnapshot, scanRoot, and trackCandidatePath never track paths.
	walkDirectory = previousWalk
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if tracked, err := service.scanPollingSnapshot(canceledCtx, runtime, rule, monitorPath, pollingSnapshotDiff); err == nil || tracked != 0 {
		t.Fatalf("取消上下文的 scanPollingSnapshot 应返回错误且 tracked=0，got tracked=%d err=%v", tracked, err)
	}
	if _, err := service.scanRoot(canceledCtx, rule, monitorPath); err == nil {
		t.Fatal("取消上下文的 scanRoot 应返回错误")
	}
	if tracked, err := service.trackCandidatePath(canceledCtx, rule, filePath); err == nil || tracked {
		t.Fatalf("取消上下文的 trackCandidatePath 应返回错误且不追踪，got tracked=%v err=%v", tracked, err)
	}
	if pending := service.PendingPaths(rule.ID); len(pending) != 0 {
		t.Fatalf("取消上下文扫描后 pending paths=%v，期望为空", pending)
	}
}

func TestPollingStartupBaselineFailureRecoversWithoutMassUpload(t *testing.T) {
	t.Run("missing_mount_at_startup_recovers_cleanly", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := filepath.Join(t.TempDir(), "delayed-mount")
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.WatchMode = models.DirectoryUploadWatchModePolling
		rule.StartupScanEnabled = false

		service := NewService(ServiceOptions{
			PollInterval:           time.Hour,
			StabilityCheckInterval: time.Hour,
		})
		runtime, err := service.StartRule(context.Background(), rule)
		if err != nil {
			t.Fatalf("挂载暂不可用时 polling 规则应允许启动: %v", err)
		}
		t.Cleanup(runtime.Stop)

		if !runtime.isPollingBaselinePending() {
			t.Fatal("启动 baseline 失败时应标记 pollingBaselinePending=true")
		}
		if runtime.status().LastError == "" {
			t.Fatal("启动 baseline 失败时应记录 LastError")
		}

		// Simulate mount becoming available with pre-existing files.
		if err := os.MkdirAll(monitorPath, 0o755); err != nil {
			t.Fatal(err)
		}
		existingA := filepath.Join(monitorPath, "existing_a.mkv")
		existingB := filepath.Join(monitorPath, "existing_b.mkv")
		writeFileWithMtime(t, existingA, []byte("old-a"), time.Unix(600, 0))
		writeFileWithMtime(t, existingB, []byte("old-b"), time.Unix(600, 0))

		// First clean poll establishes baseline with 0 files tracked.
		tracked, err := service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
		if err != nil {
			t.Fatalf("挂载恢复后的首次 clean polling 失败: %v", err)
		}
		if tracked != 0 {
			t.Fatalf("恢复 baseline 首轮 tracked=%d，期望 0（绝不批量上传存量文件）", tracked)
		}
		if runtime.isPollingBaselinePending() {
			t.Fatal("首次 clean polling 后应清除 pollingBaselinePending")
		}
		if pending := service.PendingPaths(rule.ID); len(pending) != 0 {
			t.Fatalf("恢复 baseline 后 pending paths=%v，期望为空", pending)
		}
		if gotErr := runtime.status().LastError; gotErr != "" {
			t.Fatalf("恢复 baseline 后 LastError=%q，期望清空", gotErr)
		}

		// Subsequent poll with no changes still tracks 0 files.
		tracked, err = service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
		if err != nil || tracked != 0 {
			t.Fatalf("存量未变化时 tracked=%d err=%v，期望 0/nil", tracked, err)
		}

		// File added AFTER baseline recovery is queued normally.
		newFile := filepath.Join(monitorPath, "new_after_recovery.mkv")
		writeFileWithMtime(t, newFile, []byte("new-video"), time.Unix(610, 0))
		tracked, err = service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
		if err != nil {
			t.Fatalf("恢复后新增文件 polling 失败: %v", err)
		}
		if tracked != 1 {
			t.Fatalf("新增文件 tracked=%d，期望 1", tracked)
		}
		if pending := service.PendingPaths(rule.ID); !slices.Equal(pending, []string{newFile}) {
			t.Fatalf("pending paths=%v，期望仅包含恢复后新增文件 %s", pending, newFile)
		}
	})

	t.Run("partial_walk_error_waits_for_clean_baseline_before_diffing", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		existingA := filepath.Join(monitorPath, "a.mkv")
		existingB := filepath.Join(monitorPath, "b.mkv")
		writeFileWithMtime(t, existingA, []byte("a"), time.Unix(620, 0))
		writeFileWithMtime(t, existingB, []byte("b"), time.Unix(620, 0))
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.WatchMode = models.DirectoryUploadWatchModePolling
		rule.StartupScanEnabled = false

		var failWalk atomic.Bool
		failWalk.Store(true)
		walkErr := errors.New("partial walk io error")
		previousWalk := walkDirectory
		t.Cleanup(func() { walkDirectory = previousWalk })
		walkDirectory = func(root string, fn fs.WalkDirFunc) error {
			if !failWalk.Load() {
				return previousWalk(root, fn)
			}
			// Simulate seeing only a.mkv before failing mid-walk.
			return previousWalk(root, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.Name() == "b.mkv" {
					return walkErr
				}
				return fn(path, d, nil)
			})
		}

		service := NewService(ServiceOptions{
			PollInterval:           time.Hour,
			StabilityCheckInterval: time.Hour,
		})
		runtime, err := service.StartRule(context.Background(), rule)
		if err != nil {
			t.Fatalf("partial walk 失败不应阻止 polling 规则启动: %v", err)
		}
		t.Cleanup(runtime.Stop)

		if !runtime.isPollingBaselinePending() {
			t.Fatal("partial walk 失败后应保持 pollingBaselinePending=true")
		}

		// Another failing poll must not track existing files or clear pending baseline.
		tracked, err := service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
		if !errors.Is(err, walkErr) || tracked != 0 {
			t.Fatalf("重试仍失败时 tracked=%d err=%v，期望 0 和 walkErr", tracked, err)
		}
		if !runtime.isPollingBaselinePending() {
			t.Fatal("重试仍失败时不应清除 pollingBaselinePending")
		}
		if pending := service.PendingPaths(rule.ID); len(pending) != 0 {
			t.Fatalf("baseline 未完成前不应追踪文件，got=%v", pending)
		}

		// Once walk succeeds cleanly, establish full baseline with 0 tracked (including previously unseen b.mkv).
		failWalk.Store(false)
		tracked, err = service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
		if err != nil || tracked != 0 {
			t.Fatalf("首次 clean scan 应仅建立完整 baseline：tracked=%d err=%v", tracked, err)
		}
		if runtime.isPollingBaselinePending() {
			t.Fatal("clean scan 后应清除 pollingBaselinePending")
		}
		if pending := service.PendingPaths(rule.ID); len(pending) != 0 {
			t.Fatalf("clean baseline 建立后不应追踪任何存量文件，got=%v", pending)
		}

		// New file created after baseline recovery is tracked.
		added := filepath.Join(monitorPath, "c.mkv")
		writeFileWithMtime(t, added, []byte("c"), time.Unix(630, 0))
		tracked, err = service.scanPollingSnapshot(context.Background(), runtime, rule, monitorPath, pollingSnapshotDiff)
		if err != nil || tracked != 1 {
			t.Fatalf("baseline 恢复后新增文件 tracked=%d err=%v，期望 1/nil", tracked, err)
		}
		if pending := service.PendingPaths(rule.ID); !slices.Equal(pending, []string{added}) {
			t.Fatalf("pending paths=%v，期望 [%s]", pending, added)
		}
	})
}

func TestReloadRuleWithWaitReturnsBeforeBlockedStopAndDoesNotBlockOtherRules(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)

	monitorA := t.TempDir()
	monitorB := t.TempDir()
	writeFileWithMtime(t, filepath.Join(monitorA, "a.mkv"), []byte("movie-a"), time.Unix(500, 0))
	writeFileWithMtime(t, filepath.Join(monitorB, "b.mkv"), []byte("movie-b"), time.Unix(500, 0))

	syncPath, ruleA := createDirectoryUploadRuleForTest(t, monitorA)
	ruleA.WatchMode = models.DirectoryUploadWatchModePolling
	ruleA.StartupScanEnabled = true
	if err := db.Db.Save(ruleA).Error; err != nil {
		t.Fatalf("保存 ruleA 失败: %v", err)
	}
	ruleB := &models.DirectoryUploadRule{
		SyncPathId:               models.UintPtr(syncPath.ID),
		AccountId:                syncPath.AccountId,
		SourceType:               models.SourceType115,
		Enabled:                  false,
		MonitorPath:              monitorB,
		RemoteRootPath:           "/remote/b",
		RemoteRootId:             "remote-b",
		Recursive:                true,
		WatchMode:                models.DirectoryUploadWatchModePolling,
		StartupScanEnabled:       false,
		ProcessedCacheTTLSeconds: 600,
		OverwriteMode:            models.DirectoryUploadOverwriteSkipSame,
	}
	if err := db.Db.Create(ruleB).Error; err != nil {
		t.Fatalf("创建 ruleB 失败: %v", err)
	}

	walkAEntered := make(chan struct{})
	releaseWalkA := make(chan struct{})
	var enterAOnce sync.Once
	previousWalk := walkDirectory
	t.Cleanup(func() { walkDirectory = previousWalk })
	walkDirectory = func(root string, fn fs.WalkDirFunc) error {
		if filepath.Clean(root) == filepath.Clean(monitorA) {
			enterAOnce.Do(func() { close(walkAEntered) })
			<-releaseWalkA
		}
		return previousWalk(root, fn)
	}

	service := NewService(ServiceOptions{
		PollInterval:           time.Hour,
		StabilityCheckInterval: time.Hour,
	})
	t.Cleanup(func() {
		select {
		case <-releaseWalkA:
		default:
			close(releaseWalkA)
		}
		service.Stop()
	})

	if err := service.Start(context.Background()); err != nil {
		t.Fatalf("启动服务失败: %v", err)
	}
	select {
	case <-walkAEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("等待 ruleA 扫描阻塞超时")
	}

	// 停用 ruleA 时旧运行时的 scanExecutor.WaitRule 会卡在 walkA 上；
	// ReloadRuleWithWait 应在短超时内立刻返回 (false, nil) 转后台收敛，不拖垮 HTTP。
	if _, err := models.SetDirectoryUploadRuleEnabled(ruleA.ID, false); err != nil {
		t.Fatalf("停用 ruleA 失败: %v", err)
	}
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 40*time.Millisecond)
	completed, err := service.ReloadRuleWithWait(waitCtx, ruleA.ID)
	cancelWait()
	if err != nil {
		t.Fatalf("ruleA 有界等待不应返回错误: %v", err)
	}
	if completed {
		t.Fatal("ruleA 停止正被在途扫描阻塞，有界等待应返回 completed=false 转后台继续收敛")
	}

	// ruleA 后台仍在等旧任务退出期间，无关规则 ruleB 的热重载必须立即成功，绝不被跨规则锁阻塞。
	if _, err := models.SetDirectoryUploadRuleEnabled(ruleB.ID, true); err != nil {
		t.Fatalf("启用 ruleB 失败: %v", err)
	}
	ruleBCtx, cancelRuleB := context.WithTimeout(context.Background(), 2*time.Second)
	bCompleted, bErr := service.ReloadRuleWithWait(ruleBCtx, ruleB.ID)
	cancelRuleB()
	if bErr != nil || !bCompleted {
		t.Fatalf("无关规则 ruleB 热重载被阻塞或失败: completed=%v err=%v", bCompleted, bErr)
	}

	// 同一规则 ruleA 在后台重载未完成时再次变更并触发重载，应单飞合并并在放行后按最新 DB 状态（重新启用）收敛。
	ruleA.StartupScanEnabled = false
	ruleA.Enabled = true
	if err := db.Db.Save(ruleA).Error; err != nil {
		t.Fatalf("重新启用 ruleA 失败: %v", err)
	}
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- service.ReloadRule(ruleA.ID)
	}()

	close(releaseWalkA)
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("ruleA 合并重载最终收敛失败: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("放行后 ruleA 合并重载未收敛")
	}

	rtA, _, existsA := service.findRuleEntry(ruleA.ID)
	rtB, _, existsB := service.findRuleEntry(ruleB.ID)
	if !existsA || rtA == nil || !existsB || rtB == nil {
		t.Fatalf("最终 ruleA/ruleB 均应处于运行态: existsA=%v rtA=%v existsB=%v rtB=%v", existsA, rtA != nil, existsB, rtB != nil)
	}
}

func TestOnGlobalExtensionsChangedConvergesDuringInflightRuleReload(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)

	prevSettings := configsettings.SettingsGlobal
	initial := models.Settings{
		VideoExt:    `[".mkv"]`,
		VideoExtArr: []string{".mkv"},
		MetaExt:     `[".nfo"]`,
		MetaExtArr:  []string{".nfo"},
	}
	configsettings.SettingsGlobal = &initial
	configsettings.PublishSettingsSnapshot(initial)
	t.Cleanup(func() {
		configsettings.SettingsGlobal = prevSettings
		if prevSettings != nil {
			configsettings.PublishSettingsSnapshot(*prevSettings)
		}
	})

	monitorPath := t.TempDir()
	writeFileWithMtime(t, filepath.Join(monitorPath, "a.mkv"), []byte("movie"), time.Unix(500, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.WatchMode = models.DirectoryUploadWatchModePolling
	rule.StartupScanEnabled = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("保存规则失败: %v", err)
	}

	walkEntered := make(chan struct{})
	releaseWalk := make(chan struct{})
	var enterOnce sync.Once
	previousWalk := walkDirectory
	t.Cleanup(func() { walkDirectory = previousWalk })
	walkDirectory = func(root string, fn fs.WalkDirFunc) error {
		enterOnce.Do(func() { close(walkEntered) })
		<-releaseWalk
		return previousWalk(root, fn)
	}

	service := NewService(ServiceOptions{
		PollInterval:           time.Hour,
		StabilityCheckInterval: time.Hour,
	})
	t.Cleanup(func() {
		select {
		case <-releaseWalk:
		default:
			close(releaseWalk)
		}
		service.Stop()
	})

	if err := service.Start(context.Background()); err != nil {
		t.Fatalf("启动服务失败: %v", err)
	}
	select {
	case <-walkEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("等待启动扫描进入阻塞超时")
	}

	// 修改规则并触发单规则热重载，使其卡在旧运行时 rt.Stop() 上（已从 service.runtimes 摘除）。
	rule.StartupScanEnabled = false
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("更新规则失败: %v", err)
	}
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 40*time.Millisecond)
	completed, err := service.ReloadRuleWithWait(waitCtx, rule.ID)
	cancelWait()
	if err != nil || completed {
		t.Fatalf("预期在途重载先转后台：completed=%v err=%v", completed, err)
	}

	// 在规则重载阻塞窗口内更新全局扩展名新增 .mp4 并调用 OnGlobalExtensionsChanged。
	updated := models.Settings{
		VideoExt:    `[".mkv",".mp4"]`,
		VideoExtArr: []string{".mkv", ".mp4"},
		MetaExt:     `[".nfo"]`,
		MetaExtArr:  []string{".nfo"},
	}
	configsettings.SettingsGlobal = &updated
	configsettings.PublishSettingsSnapshot(updated)
	if err := service.OnGlobalExtensionsChanged(); err != nil {
		t.Fatalf("OnGlobalExtensionsChanged 失败: %v", err)
	}

	// 放行旧扫描后，在途重载 worker 必须因 requestedGen 抬高而再收敛一轮，最终 matcher 与 loadedRules 均含 .mp4。
	close(releaseWalk)
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, cfg, exists := service.findRuleEntry(rule.ID)
		service.mutex.Lock()
		matcher := service.ruleMatchers[rule.ID]
		reloading := service.ruleReloads[rule.ID] != nil
		service.mutex.Unlock()
		if exists && !reloading && matcher != nil &&
			slices.Contains(cfg.extensions, ".mp4") &&
			slices.Contains(matcher.sortedExts, ".mp4") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("放行后全局扩展名未收敛到最新值：exists=%v reloading=%v cfgExts=%v matcher=%v", exists, reloading, cfg.extensions, matcher)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
