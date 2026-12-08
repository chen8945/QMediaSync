package app

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"go.yaml.in/yaml/v3"
	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/web/controllers"
)

func setupInitialAdminLogTest(t *testing.T) *bytes.Buffer {
	t.Helper()

	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb
	if err := db.Db.AutoMigrate(&models.User{}); err != nil {
		t.Fatalf("迁移用户表失败: %v", err)
	}

	oldLogger := helpers.AppLogger
	oldLevel := helpers.ConfiguredLogLevel()
	var buf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&buf, "", 0)}
	helpers.SetGlobalLogLevel(helpers.LogLevelError)
	t.Cleanup(func() {
		controllers.DisableInitialSetup()
		helpers.AppLogger = oldLogger
		helpers.SetGlobalLogLevel(oldLevel)
	})

	return &buf
}

func TestSyncPathAggregateWriteRoutesReplaceLegacyRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&bytes.Buffer{}, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "web_statics"), 0o755); err != nil {
		t.Fatalf("创建测试静态目录失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "web_statics", "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatalf("创建测试 index.html 失败: %v", err)
	}
	t.Chdir(root)
	router := gin.New()
	setRouter(router, controllers.NewMediaLibraryConfigController(nil))

	routes := make(map[string]struct{})
	for _, route := range router.Routes() {
		routes[route.Method+" "+route.Path] = struct{}{}
	}
	for _, expected := range []string{"POST /api/sync/paths", "PUT /api/sync/paths/:id"} {
		if _, ok := routes[expected]; !ok {
			t.Fatalf("缺少新同步目录写路由 %s", expected)
		}
	}
	for _, removed := range []string{
		"POST /api/sync/path-add",
		"POST /api/sync/path-update",
	} {
		if _, ok := routes[removed]; ok {
			t.Fatalf("旧写路由仍存在：%s", removed)
		}
	}
	for _, retained := range []string{
		"GET /api/sync/path/:id",
		"GET /api/directory-upload/rules",
		"POST /api/directory-upload/sync-paths/:sync_path_id/scan",
		"GET /api/directory-upload/runtime-status",
	} {
		if _, ok := routes[retained]; !ok {
			t.Fatalf("应保留的查询或运行接口缺失：%s", retained)
		}
	}
}

func TestBackupFileRoutesRequireAuthentication(t *testing.T) {
	root := t.TempDir()
	previousRoot := helpers.RootDir
	helpers.RootDir = root
	t.Cleanup(func() { helpers.RootDir = previousRoot })
	if err := os.MkdirAll(filepath.Join(root, "web_statics"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "web_statics", "index.html"), []byte("<html></html>"), 0644); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	setRouter(router, controllers.NewMediaLibraryConfigController(nil))
	for _, scenario := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/backup/files", ""},
		{http.MethodPost, "/api/backup/restore", `{"file_name":"backup.zip"}`},
		{http.MethodPost, "/api/backup/upload-restore", ""},
	} {
		t.Run(scenario.method+" "+scenario.path, func(t *testing.T) {
			request := httptest.NewRequest(scenario.method, scenario.path, strings.NewReader(scenario.body))
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), "AUTHENTICATION_REQUIRED") {
				t.Fatalf("backup route bypassed authentication: HTTP %d %s", response.Code, response.Body)
			}
		})
	}
}

func TestLogFileRoutesRequireAuthentication(t *testing.T) {
	router := testMainRouter(t)
	for _, path := range []string{"/api/logs/view?path=app.log", "/api/logs/download?path=app.log"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), "AUTHENTICATION_REQUIRED") {
			t.Fatalf("log file route bypassed authentication: %s HTTP=%d %s", path, response.Code, response.Body)
		}
	}
}

func TestMediaLibraryRoutesRequireAuthentication(t *testing.T) {
	root := t.TempDir()
	previousRoot := helpers.RootDir
	helpers.RootDir = root
	t.Cleanup(func() { helpers.RootDir = previousRoot })
	if err := os.MkdirAll(filepath.Join(root, "web_statics"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "web_statics", "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	setRouter(router, controllers.NewMediaLibraryConfigController(nil))
	for _, kind := range []string{"emby", "jellyfin"} {
		for _, endpoint := range []struct{ method, path string }{
			{http.MethodGet, "/api/setting/" + kind + "-config"},
			{http.MethodPost, "/api/setting/" + kind + "-config"},
			{http.MethodGet, "/api/" + kind + "/libraries"},
			{http.MethodGet, "/api/" + kind + "/sync/status"},
			{http.MethodPost, "/api/" + kind + "/sync/start"},
			{http.MethodPost, "/api/setting/" + kind + "/parse"},
		} {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(endpoint.method, endpoint.path, nil))
			if response.Code != http.StatusUnauthorized {
				t.Errorf("%s %s: status=%d", endpoint.method, endpoint.path, response.Code)
			}
		}
	}
}

func TestConfigureInitialAdminSetup在Error日志等级仍输出初始化码(t *testing.T) {
	buf := setupInitialAdminLogTest(t)

	if err := configureInitialAdminSetup(); err != nil {
		t.Fatalf("configureInitialAdminSetup() error = %v", err)
	}

	got := buf.String()
	linePrefix := "[WARN] 检测到系统尚未创建管理员，请使用以下初始化码完成首次管理员创建："
	idx := strings.Index(got, linePrefix)
	if idx < 0 {
		t.Fatalf("Error 日志等级下应仍输出初始化码 Warn 日志: %s", got)
	}
	tokenLine := got[idx+len(linePrefix):]
	token := strings.TrimSpace(strings.SplitN(tokenLine, "\n", 2)[0])
	if token == "" {
		t.Fatalf("初始化码日志缺少 token: %s", got)
	}
	if !strings.Contains(got, "[WARN] 初始化码只会在本次启动日志中显示，创建管理员成功后立即失效") {
		t.Fatalf("初始化码失效提示应随初始化码一起输出: %s", got)
	}
}

func TestInitialDatabaseConfigSelection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		engine    helpers.DbEngine
		mode      helpers.PostgresType
		wantError bool
	}{
		{name: "SQLite", engine: helpers.DbEngineSqlite},
		{name: "PostgreSQL", engine: helpers.DbEnginePostgres},
		{name: "legacy external client", engine: helpers.DbEnginePostgres, mode: helpers.PostgresTypeExternal},
		{name: "embedded client", engine: helpers.DbEnginePostgres, mode: helpers.PostgresTypeEmbedded, wantError: true},
		{name: "unknown mode", engine: helpers.DbEnginePostgres, mode: "unknown", wantError: true},
		{name: "unknown engine", engine: "mysql", wantError: true},
		{name: "missing engine", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldDir := helpers.ConfigDir
			helpers.ConfigDir = t.TempDir()
			t.Cleanup(func() { helpers.ConfigDir = oldDir })
			req := databaseConfigRequest{
				Engine: tc.engine, PostgresType: tc.mode,
				Host: "db.example", Port: 5433, User: "postgres", Password: "test-password",
				Database: "qmediasync", SSL: true,
			}
			config, err := req.toConfig()
			if (err != nil) != tc.wantError {
				t.Fatalf("toConfig() error = %v, wantError %v", err, tc.wantError)
			}
			if tc.wantError {
				return
			}
			if err := helpers.SaveConfig(config); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(helpers.ConfigFilePath())
			if err != nil {
				t.Fatal(err)
			}
			var saved helpers.Config
			if err := yaml.Unmarshal(data, &saved); err != nil {
				t.Fatal(err)
			}
			if saved.Db.Engine != tc.engine || bytes.Contains(data, []byte("postgresType:")) {
				t.Fatalf("saved database engine or legacy mode is wrong: %+v", saved.Db)
			}
			if tc.engine == helpers.DbEnginePostgres {
				pg := saved.Db.PostgresConfig
				if pg.Host != req.Host || pg.Port != req.Port || pg.User != req.User ||
					pg.Password != req.Password || pg.Database != req.Database || !pg.SSL {
					t.Fatal("saved PostgreSQL connection settings do not match the selection")
				}
			}
		})
	}
}

func TestInitEnvRejectsLegacyDatabaseState(t *testing.T) {
	const childEnv = "QMS_TEST_INIT_ENV_REJECTS_LEGACY_DATABASE_STATE"
	childCase := os.Getenv(childEnv)
	for _, tc := range []struct {
		name       string
		config     string
		legacyPath string
		wantError  string
	}{
		{
			name: "old database without config", legacyPath: "postgres/data/PG_VERSION",
			wantError: "已移除内嵌数据库和自动迁移",
		},
		{
			name: "pending migration", legacyPath: "backups/migrate.zip",
			config: "db:\n  engine: sqlite\n  sqliteFile: existing.db\n", wantError: "已不提供自动迁移",
		},
		{
			name: "pending migration without config", legacyPath: "backups/migrate.zip",
			wantError: "已不提供自动迁移",
		},
		{
			name: "embedded configuration", config: "db:\n  engine: postgres\n  postgresType: embedded\n",
			wantError: "已移除内嵌 PostgreSQL",
		},
		{
			name: "unknown engine", config: "db:\n  engine: unknown\n", wantError: "不支持的数据库引擎",
		},
	} {
		if childCase != "" && childCase != tc.name {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			// initEnv 修改全局时区；各用例独立运行，避免与父进程后台定时器竞争。
			if childCase == "" {
				command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestInitEnvRejectsLegacyDatabaseState$", "-test.timeout=30s", "-test.v")
				command.Env = append(os.Environ(), childEnv+"="+tc.name)
				if output, err := command.CombinedOutput(); err != nil {
					t.Fatalf("旧数据库状态启动检查失败：%v\n%s", err, output)
				}
				return
			}
			oldRoot, oldDir, oldConfig := helpers.RootDir, helpers.ConfigDir, helpers.GlobalConfig
			oldLock, oldDB, oldFirstRun := instanceLock, db.Db, helpers.IsFirstRun
			oldOutput := log.Writer()
			t.Cleanup(func() {
				if instanceLock != nil && instanceLock != oldLock {
					instanceLock.Close()
				}
				helpers.RootDir, helpers.ConfigDir, helpers.GlobalConfig = oldRoot, oldDir, oldConfig
				instanceLock, db.Db, helpers.IsFirstRun = oldLock, oldDB, oldFirstRun
				log.SetOutput(oldOutput)
			})
			t.Setenv("TRIM_PKGETC", "")
			t.Setenv("TRIM_DATA_SHARE_PATHS", "")
			t.Setenv("LOCALAPPDATA", t.TempDir())
			helpers.RootDir = t.TempDir()
			dir := filepath.Join(helpers.RootDir, "config")
			files := map[string]string{"existing.db": "existing database contents"}
			if tc.config != "" {
				files["config.yaml"] = tc.config
			}
			if tc.legacyPath != "" {
				files[tc.legacyPath] = "legacy data"
			}
			for path, content := range files {
				path = filepath.Join(dir, path)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var output bytes.Buffer
			log.SetOutput(&output)
			if initEnv() || db.Db != oldDB {
				t.Fatal("startup opened a database despite unsupported legacy state")
			}
			// 实例锁持有 config/.qmediasync.lock，Windows 下必须在 TempDir 清理前释放；
			// 该 cleanup 晚于 TempDirs 注册，按 LIFO 先执行。
			t.Cleanup(func() {
				if current := instanceLock; current != nil && current != oldLock {
					current.Close()
					instanceLock = oldLock
				}
			})
			if !strings.Contains(output.String(), tc.wantError) {
				t.Fatalf("missing error %q in startup log: %s", tc.wantError, output.String())
			}
			for path, before := range files {
				after, err := os.ReadFile(filepath.Join(dir, path))
				if err != nil || string(after) != before {
					t.Fatalf("startup changed existing file %s", path)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "encryption.key")); !os.IsNotExist(err) {
				t.Fatal("rejected startup generated an encryption key")
			}
			if tc.config == "" && helpers.HasConfigFile() {
				t.Fatal("rejected startup generated a new configuration")
			}
		})
	}
}
