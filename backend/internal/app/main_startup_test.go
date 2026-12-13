package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	logstream "qmediasync/internal/logging/stream"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
	"qmediasync/internal/transfer"
	"qmediasync/internal/updater"
	"qmediasync/internal/updater/github"
)

func TestAppWebhookStartup(t *testing.T) {
	const childEnv = "QMS_TEST_WEBHOOK_STARTUP"
	mode := os.Getenv(childEnv)
	if mode == "" {
		for _, mode := range []string{"recovery_failure", "download_recovery_failure", "upload_recovery_failure", "backup_reconciliation_failure", "success"} {
			t.Run(mode, func(t *testing.T) {
				// 最终停机不可在同一进程恢复，使用独立进程验证真实初始化和退出。
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAppWebhookStartup$", "-test.count=1")
				cmd.Env = append(os.Environ(), childEnv+"="+mode)
				output, err := cmd.CombinedOutput()
				if ctx.Err() != nil {
					t.Fatalf("startup did not finish: %v\n%s", ctx.Err(), output)
				}
				if mode != "recovery_failure" && mode != "download_recovery_failure" && mode != "upload_recovery_failure" {
					if err != nil {
						t.Fatalf("successful startup failed: %v\n%s", err, output)
					}
					return
				}
				if exitErr, ok := errors.AsType[*exec.ExitError](err); !ok || exitErr.ExitCode() == 0 {
					t.Fatalf("failed startup did not exit nonzero: %v\n%s", err, output)
				}
				for _, message := range []string{
					"startup recovery rejected", "panic: 初始化环境失败", "startup resources cleaned",
				} {
					if !strings.Contains(string(output), message) {
						t.Fatalf("startup did not report %q:\n%s", message, output)
					}
				}
			})
		}
		return
	}

	rootDir := t.TempDir()
	t.Setenv("TRIM_APPDEST", rootDir)
	t.Setenv("TRIM_PKGETC", "")
	t.Setenv("TRIM_DATA_SHARE_PATHS", "")
	t.Setenv("LOCALAPPDATA", t.TempDir())
	helpers.RootDir = rootDir
	helpers.ConfigDir = filepath.Join(rootDir, "config")
	if err := os.MkdirAll(helpers.ConfigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	config := helpers.MakeDefaultConfig()
	config.Db = helpers.ConfigDb{Engine: helpers.DbEngineSqlite, SqliteFile: "startup.db"}
	config.HttpHost = "127.0.0.1:0"
	helpers.GlobalConfig = *config
	if err := helpers.SaveConfig(config); err != nil {
		t.Fatal(err)
	}
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	if err := (&App{}).StartDatabase(); err != nil {
		t.Fatal(err)
	}
	record := models.EmbyWebhookRecord{
		Status: models.EmbyWebhookRunning, ClaimToken: "previous-process", Attempts: 2,
		NextAttemptAt: time.Now().Add(time.Hour).UnixMilli(),
	}
	if err := db.Db.Create(&record).Error; err != nil {
		t.Fatal(err)
	}
	interruptedBackup := models.BackupRecord{Status: models.BackupStatusRunning}
	if err := db.Db.Create(&interruptedBackup).Error; err != nil {
		t.Fatal(err)
	}
	if mode == "backup_reconciliation_failure" {
		if err := db.Db.Exec(`CREATE TRIGGER reject_backup_reconciliation
			BEFORE UPDATE ON backup_records
			BEGIN SELECT RAISE(FAIL, 'backup reconciliation rejected'); END`).Error; err != nil {
			t.Fatal(err)
		}
	}
	if mode == "recovery_failure" {
		// 迁移仍可完成，只有恢复遗留 running 工作时才触发真实 SQL 错误。
		if err := db.Db.Exec(`CREATE TRIGGER reject_webhook_recovery
			BEFORE UPDATE ON media_server_webhook_records
			BEGIN SELECT RAISE(FAIL, 'startup recovery rejected'); END`).Error; err != nil {
			t.Fatal(err)
		}
	}
	if mode == "download_recovery_failure" || mode == "upload_recovery_failure" {
		table := "download_tasks"
		var task any = &models.DbDownloadTask{Status: models.DownloadStatusDownloading}
		if mode == "upload_recovery_failure" {
			table = "upload_tasks"
			task = &models.DbUploadTask{Status: models.UploadStatusUploading}
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Exec(fmt.Sprintf(`CREATE TRIGGER reject_transfer_recovery
			BEFORE UPDATE OF status ON %s
			BEGIN SELECT RAISE(FAIL, 'startup recovery rejected'); END`, table)).Error; err != nil {
			t.Fatal(err)
		}
	}
	fixtureDB, err := db.Db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := fixtureDB.Close(); err != nil {
		t.Fatal(err)
	}
	db.Db = nil
	t.Cleanup(func() {
		if db.Db != nil {
			conn, err := db.Db.DB()
			if err != nil {
				t.Error(err)
			} else if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}
	})

	if mode == "backup_reconciliation_failure" {
		if initEnv() {
			QMSApp.Stop()
			t.Fatal("backup reconciliation failure accepted application initialization")
		}
		defer instanceLock.Close()
		defer helpers.CloseLogger()
		if transfer.DefaultDownloadQueue != nil || transfer.DefaultUploadQueue != nil {
			t.Fatal("backup reconciliation failure started background queues")
		}
		if QMSApp == nil || QMSApp.httpServer != nil || QMSApp.httpsServer != nil {
			t.Fatal("backup reconciliation failure entered HTTP serving")
		}
		return
	}
	if mode == "recovery_failure" || mode == "download_recovery_failure" || mode == "upload_recovery_failure" {
		defer func() {
			if QMSApp == nil || QMSApp.httpServer != nil || QMSApp.httpsServer != nil {
				t.Error("failed startup entered HTTP serving")
				return
			}
			if transfer.DefaultDownloadQueue == nil || transfer.DefaultDownloadQueue.IsRunning() ||
				transfer.DefaultUploadQueue == nil || transfer.DefaultUploadQueue.IsRunning() {
				t.Error("failed startup left initialized queues running")
				return
			}
			if !realtime.GlobalLifecycle.IsStopped() || helpers.AppLogger.Writer() != io.Discard {
				t.Error("failed startup skipped application cleanup")
				return
			}
			lock, err := helpers.AcquireInstanceLock(helpers.ConfigDir)
			if err != nil {
				t.Errorf("failed startup retained the instance lock: %v", err)
				return
			}
			if err := lock.Close(); err != nil {
				t.Error(err)
				return
			}
			fmt.Println("startup resources cleaned")
		}()
		flag.CommandLine = flag.NewFlagSet("startup", flag.ContinueOnError)
		os.Args = []string{"qmediasync-startup-test"}
		Run(Options{})
		t.Fatal("failed startup returned without a nonzero exit")
	}

	if !initEnv() {
		t.Fatal("successful recovery rejected application initialization")
	}
	defer QMSApp.Stop()
	defer instanceLock.Close()
	if !transfer.DefaultDownloadQueue.IsRunning() || !transfer.DefaultUploadQueue.IsRunning() || realtime.GlobalLifecycle.IsStopped() {
		t.Fatal("successful startup stopped background resources")
	}
	var recovered models.EmbyWebhookRecord
	if err := db.Db.First(&recovered, record.ID).Error; err != nil {
		t.Fatal(err)
	}
	if recovered.Status != models.EmbyWebhookRetry || recovered.ClaimToken != "" || recovered.Attempts != record.Attempts {
		t.Fatalf("startup did not recover persisted work: %+v", recovered)
	}
	var recoveredBackup models.BackupRecord
	if err := db.Db.First(&recoveredBackup, interruptedBackup.ID).Error; err != nil {
		t.Fatal(err)
	}
	if recoveredBackup.Status != models.BackupStatusUnconfirmed || recoveredBackup.CompletedAt != 0 {
		t.Fatalf("startup did not preserve uncertain backup outcome: %+v", recoveredBackup)
	}
}

func TestFnOSConfigDirectoryPreservation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fnOS 配置路径仅用于 Linux")
	}
	oldRoot, oldDir, oldLock, oldConfig := helpers.RootDir, helpers.ConfigDir, instanceLock, helpers.GlobalConfig
	t.Cleanup(func() {
		helpers.RootDir, helpers.ConfigDir, instanceLock, helpers.GlobalConfig = oldRoot, oldDir, oldLock, oldConfig
	})
	for _, scenario := range []string{"fresh", "migrate yaml", "migrate yml", "shared yaml", "shared yml", "conflicting key"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			src, share := filepath.Join(root, "old"), filepath.Join(root, "share")
			dst := filepath.Join(share, "config")
			for _, dir := range []string{src, dst} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write := func(dir, name, content string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			name := "config.yaml"
			if strings.Contains(scenario, "yml") {
				name = "config.yml"
			}
			if scenario != "fresh" {
				write(src, name, "db:\n    engine: sqlite\n    sqliteFile: existing.db\n")
				write(src, "encryption.key", "old key")
			}
			if strings.HasPrefix(scenario, "shared") {
				write(dst, name, "db:\n    engine: sqlite\n    sqliteFile: shared.db\n")
				write(dst, "encryption.key", "shared key")
			}
			if scenario == "conflicting key" {
				write(dst, "encryption.key", "shared key")
			}
			t.Setenv("TRIM_PKGETC", src)
			t.Setenv("TRIM_DATA_SHARE_PATHS", share)
			helpers.RootDir = root
			instanceLock = nil
			err := getDataAndConfigDir()
			if instanceLock != nil {
				defer instanceLock.Close()
			}
			if scenario == "conflicting key" {
				if err == nil {
					t.Fatal("must reject merging partial instances")
				}
				if key, _ := os.ReadFile(filepath.Join(dst, "encryption.key")); string(key) != "shared key" {
					t.Fatal("shared key overwritten")
				}
				if _, err := os.Stat(filepath.Join(src, name)); err != nil {
					t.Fatal("source changed on conflict")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(filepath.Join(dst, fnOSConfigMigrationPendingFile)); !os.IsNotExist(err) {
				t.Fatalf("successful startup left a migration marker: %v", err)
			}
			if helpers.ConfigDir != dst {
				t.Fatalf("config dir=%s", helpers.ConfigDir)
			}
			if helpers.HasConfigFile() != (scenario != "fresh") {
				t.Fatal("first-run config detection changed")
			}
			if strings.HasPrefix(scenario, "migrate") {
				if err := helpers.LoadExistingConfig(); err != nil {
					t.Fatal(err)
				}
				if helpers.GlobalConfig.Db.SqliteFile != "existing.db" {
					t.Fatal("existing configuration changed")
				}
				if _, err := os.Stat(filepath.Join(src, name)); !os.IsNotExist(err) {
					t.Fatal("old file not migrated")
				}
			}
			if strings.HasPrefix(scenario, "shared") {
				if err := helpers.LoadExistingConfig(); err != nil {
					t.Fatal(err)
				}
				if helpers.GlobalConfig.Db.SqliteFile != "shared.db" {
					t.Fatal("shared configuration overwritten")
				}
				if key, _ := os.ReadFile(filepath.Join(dst, "encryption.key")); string(key) != "shared key" {
					t.Fatal("shared key overwritten")
				}
				if key, _ := os.ReadFile(filepath.Join(src, "encryption.key")); string(key) != "old key" {
					t.Fatal("old key removed")
				}
			}
		})
	}
}

func TestFnOSConfigMigrationSourceLockRetry(t *testing.T) {
	root := t.TempDir()
	src, dst := filepath.Join(root, "old"), filepath.Join(root, "shared")
	for _, dir := range []string{src, dst} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"config.yaml":    "db:\n    engine: sqlite\n    sqliteFile: existing.db\n",
		"encryption.key": "original key",
		"existing.db":    "original database",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(src, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	targetLock, err := helpers.AcquireInstanceLock(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer targetLock.Close()
	sourceLock, err := helpers.AcquireInstanceLock(src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sourceLock != nil {
			sourceLock.Close()
		}
	})
	before := make(map[string]os.FileInfo)
	for _, dir := range []string{src, dst} {
		before[dir], err = os.Stat(filepath.Join(dir, ".qmediasync.lock"))
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateFnOSConfig(src, dst); err == nil || !strings.Contains(err.Error(), "配置目录正被") {
		t.Fatalf("migration did not reject a locked source: %v", err)
	}
	for name, want := range files {
		if content, err := os.ReadFile(filepath.Join(src, name)); err != nil || string(content) != want {
			t.Fatalf("locked migration changed source %s: %q, %v", name, content, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dst, fnOSConfigMigrationPendingFile)); !os.IsNotExist(err) {
		t.Errorf("source lock conflict left a migration marker: %v", err)
	}
	if err := sourceLock.Close(); err != nil {
		t.Fatal(err)
	}
	sourceLock = nil
	if err := migrateFnOSConfig(src, dst); err != nil {
		t.Fatalf("retry after releasing the source lock failed: %v", err)
	}
	for name, want := range files {
		if content, err := os.ReadFile(filepath.Join(dst, name)); err != nil || string(content) != want {
			t.Errorf("retry did not preserve %s: %q, %v", name, content, err)
		}
		if _, err := os.Stat(filepath.Join(src, name)); !os.IsNotExist(err) {
			t.Errorf("retry did not move %s: %v", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dst, fnOSConfigMigrationPendingFile)); !os.IsNotExist(err) {
		t.Errorf("successful retry left a migration marker: %v", err)
	}
	for dir, info := range before {
		if after, err := os.Stat(filepath.Join(dir, ".qmediasync.lock")); err != nil || !os.SameFile(info, after) {
			t.Errorf("migration replaced the instance lock in %s: %v", dir, err)
		}
	}
	sourceLock, err = helpers.AcquireInstanceLock(src)
	if err != nil {
		t.Fatalf("migration retained the source lock: %v", err)
	}
}

func TestFnOSConfigIncompleteMigration(t *testing.T) {
	for _, scenario := range []string{"missing source", "empty source", "source lock file only", "all files moved"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "old"), filepath.Join(root, "shared")
			if err := os.MkdirAll(dst, 0o700); err != nil {
				t.Fatal(err)
			}
			if scenario != "missing source" {
				if err := os.MkdirAll(src, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "source lock file only" {
				if err := os.WriteFile(filepath.Join(src, ".qmediasync.lock"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			files := map[string]string{
				fnOSConfigMigrationPendingFile: src + "\n",
				"config.yaml":                  "db:\n    engine: sqlite\n    sqliteFile: existing.db\n",
			}
			if scenario == "all files moved" {
				files["encryption.key"] = "original key"
				files["existing.db"] = "original database"
			}
			for name, content := range files {
				if err := os.WriteFile(filepath.Join(dst, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := migrateFnOSConfig(src, dst); err == nil || !strings.Contains(err.Error(), "迁移尚未完成") {
				t.Fatalf("unfinished migration was not rejected: %v", err)
			}
			for name, want := range files {
				if content, err := os.ReadFile(filepath.Join(dst, name)); err != nil || string(content) != want {
					t.Errorf("unfinished migration changed %s: %q, %v", name, content, err)
				}
			}
		})
	}
}

func TestFnOSConfigMigrationFailureRetry(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("跨文件系统迁移故障仅在 Linux 验证")
	}
	src, err := os.MkdirTemp("/dev/shm", "qms-migration-")
	if err != nil {
		t.Skipf("没有可用的第二文件系统：%v", err)
	}
	t.Cleanup(func() { os.RemoveAll(src) })
	dst := t.TempDir()
	probe := filepath.Join(src, "probe")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(probe, filepath.Join(dst, "probe")); err == nil {
		t.Skip("临时目录和 /dev/shm 位于同一文件系统")
	} else if !strings.Contains(err.Error(), "cross-device link") {
		t.Fatal(err)
	}
	if err := os.Remove(probe); err != nil {
		t.Fatal(err)
	}
	lock, err := helpers.AcquireInstanceLock(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	files := map[string]string{
		"config.yaml":    "db:\n    engine: sqlite\n    sqliteFile: existing.db\n",
		"encryption.key": "original key",
		"existing.db":    "original database",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(src, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// 按文件名顺序，YAML 先搬走，断链导致跨盘复制失败，密钥和数据库尚未移动。
	brokenLink := filepath.Join(src, "d-broken-link")
	if err := os.Symlink(filepath.Join(src, "missing"), brokenLink); err != nil {
		t.Fatal(err)
	}
	if err := migrateFnOSConfig(src, dst); err == nil {
		t.Fatal("migration unexpectedly succeeded with a broken source file")
	}
	sourceLock, err := helpers.AcquireInstanceLock(src)
	if err != nil {
		t.Fatalf("failed migration retained the source lock: %v", err)
	}
	if err := sourceLock.Close(); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(filepath.Join(dst, "config.yaml")); err != nil || string(content) != files["config.yaml"] {
		t.Fatalf("YAML was not moved before failure: %q, %v", content, err)
	}
	if _, err := os.Stat(filepath.Join(src, "config.yaml")); !os.IsNotExist(err) {
		t.Fatalf("source YAML still exists: %v", err)
	}
	if err := os.Remove(brokenLink); err != nil {
		t.Fatal(err)
	}
	if err := migrateFnOSConfig(src, dst); err == nil || !strings.Contains(err.Error(), "迁移尚未完成") {
		t.Fatalf("retry did not reject the incomplete shared instance: %v", err)
	}
	for _, name := range []string{"encryption.key", "existing.db"} {
		if content, err := os.ReadFile(filepath.Join(src, name)); err != nil || string(content) != files[name] {
			t.Errorf("old %s changed after failure: %q, %v", name, content, err)
		}
		if _, err := os.Stat(filepath.Join(dst, name)); !os.IsNotExist(err) {
			t.Errorf("retry changed shared %s: %v", name, err)
		}
	}
}

func TestAppStopDrainsUpdaterAndLogStream(t *testing.T) {
	const childEnv = "QMS_TEST_APP_STOP_DRAIN_UPDATER_LOGSTREAM"
	if os.Getenv(childEnv) == "" {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAppStopDrainsUpdaterAndLogStream$", "-test.count=1")
		cmd.Env = append(os.Environ(), childEnv+"=1")
		output, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			t.Fatalf("子进程验证超时：%v\n%s", ctx.Err(), output)
		}
		if err != nil {
			t.Fatalf("子进程验证失败：%v\n%s", err, output)
		}
		return
	}

	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	oldKey := updater.ReleaseSigningPublicKeyHex
	updater.ReleaseSigningPublicKeyHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	defer func() { updater.ReleaseSigningPublicKeyHex = oldKey }()

	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "app.log")
	initialLog := "2026/12/08 00:00:00.000000 [INFO] init\n"
	if err := os.WriteFile(logPath, []byte(initialLog), 0o600); err != nil {
		t.Fatal(err)
	}
	logCh, _, err := logstream.GlobalManager.Subscribe(context.Background(), logPath, int64(len(initialLog)), 8, "")
	if err != nil {
		t.Fatalf("订阅测试日志流失败：%v", err)
	}
	if got := logstream.GlobalManager.TailerCount(); got != 1 {
		t.Fatalf("停机前活跃 tailer 数 = %d，期望 1", got)
	}

	configDir := t.TempDir()
	downloadEntered := make(chan struct{})
	cancelObserved := make(chan struct{})
	releaseDownload := make(chan struct{})
	const officialArchiveURL = "https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/QMediaSync_linux_x86_64.tar.gz"
	const officialChecksumURL = "https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/checksums.txt"
	const officialChecksumSigURL = "https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/checksums.txt.sig"

	updater.DefaultService = updater.NewService(updater.ServiceOptions{
		ConfigDir:      func() string { return configDir },
		DetectPlatform: func() updater.PlatformMode { return updater.PlatformDocker },
		ResolveRelease: func(ctx context.Context, versionTag string) (string, string, *updater.ReleaseInfo, error) {
			return officialArchiveURL, officialChecksumURL, &updater.ReleaseInfo{
				Version:        versionTag,
				ChecksumSigURL: officialChecksumSigURL,
			}, nil
		},
		GetDownloadAccess: func(ctx context.Context) (*github.GitHubAccess, error) {
			return &github.GitHubAccess{Type: github.ConnectionTypeDirect, Client: &http.Client{}}, nil
		},
		DownloadAsset: func(ctx context.Context, _ *http.Client, _, fileName, _ string, _ func(int64, int64)) error {
			if err := os.WriteFile(fileName, []byte("partial"), 0o600); err != nil {
				return err
			}
			close(downloadEntered)
			<-ctx.Done()
			close(cancelObserved)
			<-releaseDownload
			return ctx.Err()
		},
	})

	app := &App{}
	app.initUpdaterLifecycle()

	if _, err := updater.DefaultService.StartUpdate(context.Background(), "v2.0.0", "github"); err != nil {
		t.Fatalf("StartUpdate 失败：%v", err)
	}
	select {
	case <-downloadEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("更新下载任务未启动")
	}

	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		app.Stop()
	}()

	select {
	case <-cancelObserved:
	case <-time.After(3 * time.Second):
		close(releaseDownload)
		t.Fatal("App.Stop 未取消 updater 基础上下文")
	}

	// logstream.GlobalManager.Close 应在等待 updater 之前已释放全部 tailer。
	if got := logstream.GlobalManager.TailerCount(); got != 0 {
		close(releaseDownload)
		t.Fatalf("App.Stop 未关闭 logstream.GlobalManager，剩余 tailer=%d", got)
	}
	if _, open := <-logCh; open {
		close(releaseDownload)
		t.Fatal("App.Stop 后日志订阅通道未关闭")
	}
	if err := os.RemoveAll(logDir); err != nil {
		close(releaseDownload)
		t.Fatalf("App.Stop 后日志目录仍被句柄占用：%v", err)
	}

	// 在更新下载协程尚未退出前，App.Stop 必须阻塞等待 WaitContext。
	select {
	case <-stopDone:
		t.Fatal("App.Stop 未等待 updater 后台协程退出即返回")
	case <-time.After(100 * time.Millisecond):
	}

	close(releaseDownload)
	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("释放更新协程后 App.Stop 未及时完成")
	}

	if updater.DefaultService.IsRunning() {
		t.Fatal("App.Stop 返回后 updater.DefaultService 不应仍处于运行态")
	}
}
