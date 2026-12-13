package app

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"go.yaml.in/yaml/v3"
	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/web/controllers"
)

func setupInitialAdminLogTest(t *testing.T) *bytes.Buffer {
	t.Helper()

	oldDB := db.Db
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDb.DB()
	if err != nil {
		t.Fatalf("获取测试数据库连接失败: %v", err)
	}
	db.Db = testDb
	if err := db.Db.AutoMigrate(&models.User{}); err != nil {
		_ = sqlDB.Close()
		db.Db = oldDB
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
		db.Db = oldDB
		_ = sqlDB.Close()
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
		"POST /api/sync/path-delete",
		"GET /api/setting/http-proxy",
		"POST /api/setting/http-proxy",
		"POST /api/setting/test-http-proxy",
		"GET /api/setting/strm-config",
		"POST /api/setting/strm-config",
		"GET /api/setting/threads",
		"POST /api/setting/threads",
		"GET /api/directory-upload/rules",
		"GET /api/directory-upload/runtime-status",
	} {
		if _, ok := routes[removed]; ok {
			t.Fatalf("旧路由仍存在：%s", removed)
		}
	}
	for _, retained := range []string{
		"GET /api/sync/path/:id",
		"GET /api/directory-uploads",
		"POST /api/directory-upload/sync-paths/:sync_path_id/scan",
		"GET /115/newurl",
	} {
		if _, ok := routes[retained]; !ok {
			t.Fatalf("应保留的查询或运行接口缺失：%s", retained)
		}
	}
}

func TestRetiredCompatibilityRoutesReturn404AndRetainedRoutesReachable(t *testing.T) {
	oldDB := db.Db
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDB
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = oldDB
	})
	if err := db.Db.AutoMigrate(&models.User{}, &models.UserSession{}, &models.ApiKey{}); err != nil {
		t.Fatalf("迁移鉴权表失败: %v", err)
	}
	user := &models.User{Username: "route-admin", Password: "hashed-password"}
	if err := db.Db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	oldJWTSecret := helpers.GlobalConfig.JwtSecret
	helpers.GlobalConfig.JwtSecret = "router-regression-jwt-secret"
	t.Cleanup(func() { helpers.GlobalConfig.JwtSecret = oldJWTSecret })

	session, csrfToken, err := models.CreateUserSession(models.CreateUserSessionInput{
		UserID:    user.ID,
		Username:  user.Username,
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	jwtToken, err := controllers.SignSessionJWT(controllers.SessionClaimsInput{
		UserID:    user.ID,
		Username:  user.Username,
		SessionID: session.SessionID,
		TokenID:   session.TokenID,
		ExpiresAt: session.ExpiresAt,
	})
	if err != nil {
		t.Fatal(err)
	}

	router := testMainRouter(t)
	newSessionReq := func(method, path string) *http.Request {
		var body *strings.Reader
		if method == http.MethodPost {
			body = strings.NewReader(`{}`)
		} else {
			body = strings.NewReader("")
		}
		req := httptest.NewRequest(method, path, body)
		req.Host = "localhost:12333"
		req.Header.Set("Origin", "http://localhost:12333")
		req.Header.Set("X-CSRF-Token", csrfToken)
		req.AddCookie(&http.Cookie{Name: "auth_token", Value: jwtToken})
		req.AddCookie(&http.Cookie{Name: "csrf_token", Value: csrfToken})
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
		}
		return req
	}

	retired := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/setting/http-proxy"},
		{http.MethodPost, "/api/setting/http-proxy"},
		{http.MethodPost, "/api/setting/test-http-proxy"},
		{http.MethodGet, "/api/setting/strm-config"},
		{http.MethodPost, "/api/setting/strm-config"},
		{http.MethodGet, "/api/setting/threads"},
		{http.MethodPost, "/api/setting/threads"},
		{http.MethodPost, "/api/sync/path-delete"},
		{http.MethodGet, "/api/directory-upload/rules"},
		{http.MethodGet, "/api/directory-upload/runtime-status"},
	}
	for _, tc := range retired {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, newSessionReq(tc.method, tc.path))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("已删旧路由 %s %s 应返回 404，实际 %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 保留路由 POST /api/directory-upload/sync-paths/:sync_path_id/scan 仍受鉴权保护并进入处理器参数校验。
	scanUnauth := httptest.NewRecorder()
	router.ServeHTTP(scanUnauth, httptest.NewRequest(http.MethodPost, "/api/directory-upload/sync-paths/1/scan", nil))
	if scanUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("POST /api/directory-upload/sync-paths/1/scan 未鉴权应返回 401，实际 %d body=%s", scanUnauth.Code, scanUnauth.Body.String())
	}
	scanAuthed := httptest.NewRecorder()
	router.ServeHTTP(scanAuthed, newSessionReq(http.MethodPost, "/api/directory-upload/sync-paths/0/scan"))
	if scanAuthed.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/directory-upload/sync-paths/0/scan 应到达控制器并返回 400，实际 %d body=%s", scanAuthed.Code, scanAuthed.Body.String())
	}

	// 保留路由 GET /115/newurl 仍挂载可达，缺少参数时进入控制器校验返回 400（非 404）。
	newURLRec := httptest.NewRecorder()
	router.ServeHTTP(newURLRec, httptest.NewRequest(http.MethodGet, "/115/newurl", nil))
	if newURLRec.Code != http.StatusBadRequest {
		t.Fatalf("GET /115/newurl 缺少参数应返回 400，实际 %d body=%s", newURLRec.Code, newURLRec.Body.String())
	}
}

func TestParseBuildUnixTimeAndVersionEndpointReturnMillis(t *testing.T) {
	wantUTC := time.Date(2026, 12, 13, 5, 0, 0, 0, time.UTC).UnixMilli()
	wantDateOnly := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC).UnixMilli()
	for _, tc := range []struct {
		name string
		raw  string
		want int64
	}{
		{name: "RFC3339 UTC", raw: "2026-12-13T05:00:00Z", want: wantUTC},
		{name: "RFC3339 offset", raw: "2026-12-13T13:00:00+08:00", want: wantUTC},
		{name: "datetime", raw: "2026-12-13 05:00:00", want: wantUTC},
		{name: "date only", raw: "2026-12-13", want: wantDateOnly},
		{name: "empty", raw: "", want: 0},
		{name: "invalid", raw: "not-a-date", want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseBuildUnixTime(tc.raw); got != tc.want {
				t.Fatalf("parseBuildUnixTime(%q) = %d, want %d", tc.raw, got, tc.want)
			}
		})
	}

	oldDB := db.Db
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	db.Db = testDB
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = oldDB
	})
	if err := db.Db.AutoMigrate(&models.User{}, &models.ApiKey{}); err != nil {
		t.Fatal(err)
	}
	user := &models.User{Username: "ver-admin", Password: "hashed-password"}
	if err := db.Db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	_, rawAPIKey, err := models.CreateAPIKey(user.ID, "version-key")
	if err != nil {
		t.Fatal(err)
	}

	oldBuild := build
	build.PublishDate = "2026-12-13T05:00:00Z"
	t.Cleanup(func() { build = oldBuild })

	router := testMainRouter(t)
	req := httptest.NewRequest(http.MethodGet, "/api/version", nil)
	req.Header.Set("X-API-Key", rawAPIKey)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/version HTTP=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp httpapi.APIResponse[map[string]any]
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	buildTime, ok := resp.Data["build_time"].(float64)
	if !ok || int64(buildTime) != wantUTC || int64(buildTime) < 1_000_000_000_000 {
		t.Fatalf("GET /api/version build_time = %v, want %d (ms)", resp.Data["build_time"], wantUTC)
	}
	if resp.Data["date"] != build.PublishDate {
		t.Fatalf("GET /api/version date = %v, want %q", resp.Data["date"], build.PublishDate)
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
	for _, scenario := range []struct {
		method, path, body, wantAllow string
		wantStatus                    int
		wantCode                      string
	}{
		{method: http.MethodGet, path: "/api/backup/files", wantStatus: http.StatusUnauthorized, wantCode: "AUTHENTICATION_REQUIRED"},
		{method: http.MethodPost, path: "/api/backup/restore", body: `{"file_name":"backup.zip"}`, wantStatus: http.StatusUnauthorized, wantCode: "AUTHENTICATION_REQUIRED"},
		{method: http.MethodPost, path: "/api/backup/upload-restore", wantStatus: http.StatusUnauthorized, wantCode: "AUTHENTICATION_REQUIRED"},
		{method: http.MethodPost, path: "/api/database/cleanup", body: `{"clean_sessions_and_temp":true}`, wantStatus: http.StatusUnauthorized, wantCode: "AUTHENTICATION_REQUIRED"},
		{method: http.MethodGet, path: "/api/database/cleanup", wantStatus: http.StatusMethodNotAllowed, wantAllow: http.MethodPost, wantCode: "METHOD_NOT_ALLOWED"},
	} {
		t.Run(scenario.method+" "+scenario.path, func(t *testing.T) {
			request := httptest.NewRequest(scenario.method, scenario.path, strings.NewReader(scenario.body))
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != scenario.wantStatus || !strings.Contains(response.Body.String(), scenario.wantCode) {
				t.Fatalf("route guard mismatch: HTTP %d %s (want %d %s)", response.Code, response.Body, scenario.wantStatus, scenario.wantCode)
			}
			if scenario.wantAllow != "" && response.Header().Get("Allow") != scenario.wantAllow {
				t.Fatalf("Allow header = %q, want %q", response.Header().Get("Allow"), scenario.wantAllow)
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

func TestConfigureInitialAdminSetupLogsValidInitCodeAtErrorLevel(t *testing.T) {
	buf := setupInitialAdminLogTest(t)

	if err := configureInitialAdminSetup(); err != nil {
		t.Fatalf("configureInitialAdminSetup() error = %v", err)
	}

	got := buf.String()
	tokenPattern := regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)
	var initToken string
	for _, line := range strings.Split(got, "\n") {
		if !strings.Contains(line, "[WARN]") {
			continue
		}
		if candidate := tokenPattern.FindString(line); candidate != "" {
			initToken = candidate
			break
		}
	}
	if initToken == "" {
		t.Fatalf("LogLevelError 下未在 [WARN] 日志中找到有效初始化码：%s", got)
	}

	router := testMainRouter(t)
	payload, err := json.Marshal(map[string]string{
		"setup_token": initToken,
		"username":    "initadmin",
		"password":    "StrongPassword123!",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/setup/admin", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("日志中提取的初始化码未被首次创建管理员接口接受：HTTP=%d body=%s", rec.Code, rec.Body.String())
	}

	statusRec := httptest.NewRecorder()
	router.ServeHTTP(statusRec, httptest.NewRequest(http.MethodGet, "/api/setup/status", nil))
	statusBody := readHTTPResponse[map[string]bool](t, statusRec)
	if statusRec.Code != http.StatusOK || statusBody.Data["required"] {
		t.Fatalf("创建首个管理员后初始化状态未关闭：HTTP=%d body=%s", statusRec.Code, statusRec.Body.String())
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
