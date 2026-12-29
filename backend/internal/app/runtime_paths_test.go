package app

import (
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"qmediasync/internal/helpers"
	emby302cfg "qmediasync/internal/proxy/emby302/config"
)

func saveAppRuntimeEnvState(t *testing.T) {
	t.Helper()
	oldBuild := build
	oldRoot := helpers.RootDir
	oldConfigDir := helpers.ConfigDir
	oldGlobalConfig := helpers.GlobalConfig
	oldVersion := helpers.Version
	oldReleaseDate := helpers.ReleaseDate
	oldSC := helpers.DEFAULT_SC_API_KEY
	oldTMDBKey := helpers.DEFAULT_TMDB_API_KEY
	oldTMDBToken := helpers.DEFAULT_TMDB_ACCESS_TOKEN
	oldFanart := helpers.DEFAULT_FANART_API_KEY
	oldOAuthRelay := helpers.OAuthRelayEncryptionKey
	oldAuthServer := helpers.AuthServer
	oldNewAuthServer := helpers.NewAuthServer
	oldBaiduPanAppID := helpers.BaiduPanAppID
	oldLock := instanceLock

	t.Cleanup(func() {
		if instanceLock != nil && instanceLock != oldLock {
			_ = instanceLock.Close()
		}
		build = oldBuild
		helpers.RootDir = oldRoot
		helpers.ConfigDir = oldConfigDir
		helpers.GlobalConfig = oldGlobalConfig
		helpers.Version = oldVersion
		helpers.ReleaseDate = oldReleaseDate
		helpers.DEFAULT_SC_API_KEY = oldSC
		helpers.DEFAULT_TMDB_API_KEY = oldTMDBKey
		helpers.DEFAULT_TMDB_ACCESS_TOKEN = oldTMDBToken
		helpers.DEFAULT_FANART_API_KEY = oldFanart
		helpers.OAuthRelayEncryptionKey = oldOAuthRelay
		helpers.AuthServer = oldAuthServer
		helpers.NewAuthServer = oldNewAuthServer
		helpers.BaiduPanAppID = oldBaiduPanAppID
		instanceLock = oldLock
	})
}

func TestRuntimeDotEnvResolutionConfigDirPriorityAndFallback(t *testing.T) {
	saveAppRuntimeEnvState(t)

	for _, key := range []string{
		"TMDB_API_KEY",
		"TMDB_ACCESS_TOKEN",
		"SC_API_KEY",
		"FANART_API_KEY",
		"OAUTH_RELAY_ENCRYPTION_KEY",
		"AUTH_SERVER",
		"NEW_AUTH_SERVER",
		"BAIDUPAN_APP_ID",
	} {
		t.Setenv(key, "")
	}

	root := t.TempDir()
	rootDir := filepath.Join(root, "app-root")
	rootCfgDir := filepath.Join(rootDir, "config")
	shareCfgDir := filepath.Join(root, "fnos-share", "config")
	for _, dir := range []string{rootCfgDir, shareCfgDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(
		filepath.Join(rootCfgDir, ".env"),
		[]byte("TMDB_API_KEY=from-root\nOAUTH_RELAY_ENCRYPTION_KEY=relay-from-root\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	build = Options{
		TMDBAPIKey:              "from-ldflags",
		OAuthRelayEncryptionKey: "relay-from-ldflags",
	}
	helpers.RootDir = rootDir
	helpers.ConfigDir = shareCfgDir

	// 1. ConfigDir/.env 不存在时，回退读取 RootDir/config/.env。
	loadBootEnvFromResolvedFile()
	if helpers.DEFAULT_TMDB_API_KEY != "from-root" || helpers.OAuthRelayEncryptionKey != "relay-from-root" {
		t.Fatalf("RootDir/config/.env 回退未生效: tmdb=%q relay=%q", helpers.DEFAULT_TMDB_API_KEY, helpers.OAuthRelayEncryptionKey)
	}

	// 2. ConfigDir/.env 存在时，优先读取 ConfigDir/.env 并覆盖同键配置。
	if err := os.WriteFile(
		filepath.Join(shareCfgDir, ".env"),
		[]byte("TMDB_API_KEY=from-config-dir\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	loadBootEnvFromResolvedFile()
	if helpers.DEFAULT_TMDB_API_KEY != "from-config-dir" {
		t.Fatalf("ConfigDir/.env 优先级未生效: tmdb=%q, want from-config-dir", helpers.DEFAULT_TMDB_API_KEY)
	}
}

func TestLoadBootEnvOAuthAndBaiduPanOverrides(t *testing.T) {
	saveAppRuntimeEnvState(t)

	for _, key := range []string{
		"AUTH_SERVER",
		"NEW_AUTH_SERVER",
		"BAIDUPAN_APP_ID",
	} {
		t.Setenv(key, "")
	}

	root := t.TempDir()
	cfgDir := filepath.Join(root, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	helpers.RootDir = root
	helpers.ConfigDir = cfgDir

	// 1. 未配置或仅为空白时回退内置默认值。
	t.Setenv("AUTH_SERVER", "   ")
	t.Setenv("NEW_AUTH_SERVER", "")
	t.Setenv("BAIDUPAN_APP_ID", "\t ")
	loadBootEnvFromResolvedFile()
	if helpers.AuthServer != helpers.DefaultAuthServer || helpers.CurrentAuthServer() != helpers.DefaultAuthServer {
		t.Fatalf("未配置 AUTH_SERVER 时未回退默认值: var=%q current=%q", helpers.AuthServer, helpers.CurrentAuthServer())
	}
	if helpers.NewAuthServer != helpers.DefaultNewAuthServer || helpers.CurrentNewAuthServer() != helpers.DefaultNewAuthServer {
		t.Fatalf("未配置 NEW_AUTH_SERVER 时未回退默认值: var=%q current=%q", helpers.NewAuthServer, helpers.CurrentNewAuthServer())
	}
	if helpers.BaiduPanAppID != helpers.DefaultBaiduPanAppID || helpers.CurrentBaiduPanAppID() != helpers.DefaultBaiduPanAppID {
		t.Fatalf("未配置 BAIDUPAN_APP_ID 时未回退默认值: var=%q current=%q", helpers.BaiduPanAppID, helpers.CurrentBaiduPanAppID())
	}

	// 2. 进程环境变量生效并裁剪首尾空白。
	t.Setenv("AUTH_SERVER", "  https://env-auth.example.com  ")
	t.Setenv("NEW_AUTH_SERVER", " https://env-new-auth.example.com ")
	t.Setenv("BAIDUPAN_APP_ID", " EnvBaiduApp ")
	loadBootEnvFromResolvedFile()
	if helpers.CurrentAuthServer() != "https://env-auth.example.com" {
		t.Fatalf("环境变量 AUTH_SERVER 未生效: got=%q", helpers.CurrentAuthServer())
	}
	if helpers.CurrentNewAuthServer() != "https://env-new-auth.example.com" {
		t.Fatalf("环境变量 NEW_AUTH_SERVER 未生效: got=%q", helpers.CurrentNewAuthServer())
	}
	if helpers.CurrentBaiduPanAppID() != "EnvBaiduApp" {
		t.Fatalf("环境变量 BAIDUPAN_APP_ID 未生效: got=%q", helpers.CurrentBaiduPanAppID())
	}

	// 3. config/.env 覆盖进程环境变量，且与 OAUTH_RELAY_ENCRYPTION_KEY 保持一致优先级。
	dotEnvContent := "AUTH_SERVER=https://dotenv-auth.example.com\nNEW_AUTH_SERVER=https://dotenv-new-auth.example.com\nBAIDUPAN_APP_ID=DotEnvBaiduApp\n"
	if err := os.WriteFile(filepath.Join(cfgDir, ".env"), []byte(dotEnvContent), 0o600); err != nil {
		t.Fatal(err)
	}
	loadBootEnvFromResolvedFile()
	if helpers.CurrentAuthServer() != "https://dotenv-auth.example.com" {
		t.Fatalf("config/.env AUTH_SERVER 未生效: got=%q", helpers.CurrentAuthServer())
	}
	if helpers.CurrentNewAuthServer() != "https://dotenv-new-auth.example.com" {
		t.Fatalf("config/.env NEW_AUTH_SERVER 未生效: got=%q", helpers.CurrentNewAuthServer())
	}
	if helpers.CurrentBaiduPanAppID() != "DotEnvBaiduApp" {
		t.Fatalf("config/.env BAIDUPAN_APP_ID 未生效: got=%q", helpers.CurrentBaiduPanAppID())
	}

	// 4. config/.env 中显式置空时回退内置默认值。
	if err := os.WriteFile(filepath.Join(cfgDir, ".env"), []byte("AUTH_SERVER=\nNEW_AUTH_SERVER=   \nBAIDUPAN_APP_ID=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loadBootEnvFromResolvedFile()
	if helpers.CurrentAuthServer() != helpers.DefaultAuthServer ||
		helpers.CurrentNewAuthServer() != helpers.DefaultNewAuthServer ||
		helpers.CurrentBaiduPanAppID() != helpers.DefaultBaiduPanAppID {
		t.Fatalf("config/.env 置空后未回退默认值: auth=%q newAuth=%q appID=%q",
			helpers.CurrentAuthServer(), helpers.CurrentNewAuthServer(), helpers.CurrentBaiduPanAppID())
	}
}

func TestRuntimeInitEnvDirResolutionBeforeDotEnv(t *testing.T) {
	// 环境初始化涉及进程级状态，使用独立子进程运行。
	const childEnv = "QMS_TEST_RUNTIME_INIT_ENV_DIR_RESOLUTION"
	if os.Getenv(childEnv) != "1" {
		command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRuntimeInitEnvDirResolutionBeforeDotEnv$", "-test.timeout=30s", "-test.v")
		command.Env = append(os.Environ(), childEnv+"=1")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("子进程执行 initEnv 目录解析校验失败：%v\n%s", err, output)
		}
		return
	}
	saveAppRuntimeEnvState(t)

	for _, key := range []string{
		"TMDB_API_KEY",
		"TMDB_ACCESS_TOKEN",
		"SC_API_KEY",
		"FANART_API_KEY",
		"OAUTH_RELAY_ENCRYPTION_KEY",
		"AUTH_SERVER",
		"NEW_AUTH_SERVER",
		"BAIDUPAN_APP_ID",
	} {
		t.Setenv(key, "")
	}

	root := t.TempDir()
	rootDir := filepath.Join(root, "app-root")
	rootCfgDir := filepath.Join(rootDir, "config")
	if err := os.MkdirAll(rootCfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootCfgDir, ".env"), []byte("TMDB_API_KEY=root-env-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	expectedCfgDir := rootCfgDir
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", filepath.Join(root, "localappdata"))
		t.Setenv("APPDATA", "")
	} else {
		oldPkgEtc := filepath.Join(root, "fnos-old")
		shareDir := filepath.Join(root, "fnos-share")
		expectedCfgDir = filepath.Join(shareDir, "config")
		for _, dir := range []string{oldPkgEtc, expectedCfgDir} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("TRIM_PKGETC", oldPkgEtc)
		t.Setenv("TRIM_DATA_SHARE_PATHS", shareDir)
		if err := os.WriteFile(filepath.Join(expectedCfgDir, ".env"), []byte("TMDB_API_KEY=fnos-share-env-key\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 写入遗留迁移标记，使 initEnv 在完成目录解析与 .env 加载后于 checkLegacyDatabaseState 安全退出，避免进入配置 Web 阻塞监听。
	if err := os.MkdirAll(filepath.Join(expectedCfgDir, "backups"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(expectedCfgDir, "backups", "migrate.zip"), []byte("stop-before-setup"), 0o600); err != nil {
		t.Fatal(err)
	}

	build = Options{
		Version:     "test-ver",
		PublishDate: "2026-12-07",
		AppName:     "QMediaSyncTest",
		TMDBAPIKey:  "ldflags-key",
	}
	helpers.RootDir = rootDir
	helpers.ConfigDir = ""
	instanceLock = nil
	t.Cleanup(func() {
		if instanceLock != nil {
			_ = instanceLock.Close()
			instanceLock = nil
		}
	})

	runtimeLocation := time.Local
	if initEnv() {
		t.Fatal("initEnv() expected false due to migrate.zip marker")
	}
	if time.Local != runtimeLocation {
		t.Fatal("initEnv 覆盖了运行环境时区")
	}
	if helpers.ConfigDir != expectedCfgDir {
		t.Fatalf("ConfigDir = %q, want %q", helpers.ConfigDir, expectedCfgDir)
	}
	wantKey := "root-env-key"
	if runtime.GOOS != "windows" {
		wantKey = "fnos-share-env-key"
	}
	if helpers.DEFAULT_TMDB_API_KEY != wantKey {
		t.Fatalf("DEFAULT_TMDB_API_KEY = %q, want %q", helpers.DEFAULT_TMDB_API_KEY, wantKey)
	}
}

func TestRuntimeEmby302CertResolutionOrder(t *testing.T) {
	saveAppRuntimeEnvState(t)
	prevEmbyCfg, prevBasePath := emby302cfg.C, emby302cfg.BasePath
	t.Cleanup(func() {
		emby302cfg.C, emby302cfg.BasePath = prevEmbyCfg, prevBasePath
	})

	build.Resources = fstest.MapFS{
		"assets/emby302.yaml": {Data: []byte("emby:\n  host: http://unused\ncache:\n  enable: false\n")},
	}
	helpers.GlobalConfig = *helpers.MakeDefaultConfig()

	root := t.TempDir()
	rootDir := filepath.Join(root, "app-root")
	rootCfgDir := filepath.Join(rootDir, "config")
	shareCfgDir := filepath.Join(root, "share", "config")
	for _, dir := range []string{rootCfgDir, shareCfgDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	helpers.RootDir = rootDir
	helpers.ConfigDir = shareCfgDir

	app := &App{}

	// 1. 跨目录残缺证书不得混配。
	if err := os.WriteFile(filepath.Join(shareCfgDir, "server.crt"), []byte("share-crt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootCfgDir, "server.key"), []byte("root-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err := app.emby302Options()
	if err != nil {
		t.Fatalf("emby302Options() error = %v", err)
	}
	if opts.HTTPSAddress != "" || opts.CertificateFile != "" || opts.KeyFile != "" {
		t.Fatalf("cross-dir certs must not enable HTTPS: %+v", opts)
	}

	// 2. RootDir/config 成对证书完整时回退生效。
	if err := os.WriteFile(filepath.Join(rootCfgDir, "server.crt"), []byte("root-crt"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err = app.emby302Options()
	if err != nil {
		t.Fatalf("emby302Options() fallback error = %v", err)
	}
	if opts.HTTPSAddress == "" || opts.CertificateFile != filepath.Join(rootCfgDir, "server.crt") || opts.KeyFile != filepath.Join(rootCfgDir, "server.key") {
		t.Fatalf("RootDir/config cert fallback failed: %+v", opts)
	}

	// 3. ConfigDir 成对证书完整时优先于 RootDir/config。
	if err := os.WriteFile(filepath.Join(shareCfgDir, "server.key"), []byte("share-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err = app.emby302Options()
	if err != nil {
		t.Fatalf("emby302Options() ConfigDir priority error = %v", err)
	}
	if opts.CertificateFile != filepath.Join(shareCfgDir, "server.crt") || opts.KeyFile != filepath.Join(shareCfgDir, "server.key") {
		t.Fatalf("ConfigDir cert priority failed: %+v", opts)
	}
}

func TestRuntimeInitLoggerAppliesBootLogLevelOverride(t *testing.T) {
	saveAppRuntimeEnvState(t)
	oldLoggers := []*helpers.QLogger{helpers.AppLogger, helpers.V115Log, helpers.OpenListLog, helpers.TMDBLog, helpers.BaiduPanLog}
	oldLevel := helpers.ConfiguredLogLevel()
	t.Cleanup(func() {
		helpers.CloseLogger()
		helpers.AppLogger, helpers.V115Log, helpers.OpenListLog, helpers.TMDBLog, helpers.BaiduPanLog =
			oldLoggers[0], oldLoggers[1], oldLoggers[2], oldLoggers[3], oldLoggers[4]
		helpers.SetGlobalLogLevel(oldLevel)
	})

	helpers.ConfigDir = t.TempDir()
	helpers.GlobalConfig = *helpers.MakeDefaultConfig()
	helpers.GlobalConfig.Log.Level = "warn"
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	t.Setenv(helpers.BootLogLevelEnv, "debug")
	initLogger()
	if got := helpers.ConfiguredLogLevel(); got != helpers.LogLevelDebug {
		t.Fatalf("initLogger() with QMS_BOOT_LOG_LEVEL=debug got %s, want debug", got.String())
	}
	if helpers.GlobalConfig.Log.Level != "warn" {
		t.Fatalf("GlobalConfig.Log.Level mutated to %q, want warn", helpers.GlobalConfig.Log.Level)
	}
	helpers.CloseLogger()

	t.Setenv(helpers.BootLogLevelEnv, "not-a-level")
	initLogger()
	if got := helpers.ConfiguredLogLevel(); got != helpers.LogLevelWarn {
		t.Fatalf("initLogger() with invalid QMS_BOOT_LOG_LEVEL got %s, want warn", got.String())
	}
	helpers.CloseLogger()

	helpers.ConfigDir = t.TempDir()
	helpers.GlobalConfig.Log.Level = "error"
	t.Setenv(helpers.BootLogLevelEnv, "not-a-level")
	initLogger()
	helpers.CloseLogger()
	if got := helpers.ConfiguredLogLevel(); got != helpers.LogLevelError {
		t.Fatalf("initLogger() with error level and invalid QMS_BOOT_LOG_LEVEL got %s, want error", got.String())
	}
	logBytes, err := os.ReadFile(filepath.Join(helpers.ConfigDir, "logs", "app.log"))
	if err != nil {
		t.Fatalf("read app.log: %v", err)
	}
	if !strings.Contains(string(logBytes), "忽略无效的环境变量 QMS_BOOT_LOG_LEVEL") {
		t.Fatalf("invalid QMS_BOOT_LOG_LEVEL warning suppressed at log.level=error: %s", string(logBytes))
	}
}

func TestPerformAdminRecoveryPreservesBootLogLevelOverride(t *testing.T) {
	dir := prepareAdminRecoveryTest(t)
	t.Setenv(helpers.BootLogLevelEnv, "debug")
	if _, err := performAdminRecovery(t.Context(), dir, false); err != nil {
		t.Fatalf("performAdminRecovery() with QMS_BOOT_LOG_LEVEL=debug error = %v", err)
	}
	if got := helpers.ConfiguredLogLevel(); got != helpers.LogLevelDebug {
		t.Fatalf("performAdminRecovery() ConfiguredLogLevel() = %s, want debug", got.String())
	}

	dirInvalid := prepareAdminRecoveryTest(t)
	t.Setenv(helpers.BootLogLevelEnv, "not-a-level")
	if _, err := performAdminRecovery(t.Context(), dirInvalid, false); err != nil {
		t.Fatalf("performAdminRecovery() with invalid QMS_BOOT_LOG_LEVEL error = %v", err)
	}
	if got := helpers.ConfiguredLogLevel(); got != helpers.LogLevelError {
		t.Fatalf("performAdminRecovery() with invalid QMS_BOOT_LOG_LEVEL got %s, want error", got.String())
	}
	logBytes, err := os.ReadFile(filepath.Join(dirInvalid, "logs", "app.log"))
	if err != nil {
		t.Fatalf("read recovery app.log: %v", err)
	}
	if !strings.Contains(string(logBytes), "忽略无效的环境变量 QMS_BOOT_LOG_LEVEL") {
		t.Fatalf("performAdminRecovery() suppressed invalid QMS_BOOT_LOG_LEVEL warning at log.level=error: %s", string(logBytes))
	}
}
