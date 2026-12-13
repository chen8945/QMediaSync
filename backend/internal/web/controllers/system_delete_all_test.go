package controllers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"qmediasync/internal/cloud/browser"
	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/playback"
	"qmediasync/internal/realtime"
)

func setupDeleteAllTestEnv(t *testing.T) (string, *models.User, *models.UserSession, string, *atomic.Int32) {
	t.Helper()

	gin.SetMode(gin.TestMode)
	dbFile := filepath.Join(t.TempDir(), "delete_all_test.db")
	pool, err := db.OpenMaintenanceSQL(sqlite.DriverName, dbFile)
	if err != nil {
		t.Fatalf("打开带维护门禁的 SQLite 连接失败: %v", err)
	}
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	database, err := gorm.Open(sqlite.Dialector{Conn: pool}, &gorm.Config{SkipDefaultTransaction: true})
	if err != nil {
		_ = pool.Close()
		t.Fatalf("初始化 GORM 失败: %v", err)
	}

	controllerTestDBMu.Lock()
	originalDB := db.Db
	originalRunner := runAuthBackgroundTask
	originalLogger := helpers.AppLogger
	originalConfig := helpers.GlobalConfig
	originalSettings := configsettings.SettingsGlobal
	originalV115Login := configsettings.V115Login
	originalLifecycle := realtime.GlobalLifecycle
	originalPreloader := playback.DefaultPreloader
	originalStopBg := stopDeleteAllBackgroundTasks
	prevCacheInst, prevCacheSize := db.Cache.SwapInstance(nil, 0)

	var bgStopCalls atomic.Int32
	db.Db = database
	runAuthBackgroundTask = func(fn func()) { fn() }
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.GlobalConfig = helpers.Config{JwtSecret: "test-secret"}
	realtime.GlobalLifecycle = realtime.NewLifecycle()
	playback.DefaultPreloader = playback.NewPreloader()
	configsettings.SettingsGlobal = &models.Settings{}
	db.Cache.InitWithSize(db.DefaultCacheSizeBytes)
	deleteAllTablesInProgress.Store(false)
	stopDeleteAllBackgroundTasks = func(ctx context.Context) error {
		bgStopCalls.Add(1)
		if playback.DefaultPreloader != nil {
			playback.DefaultPreloader.Stop()
		}
		return errors.Join(
			configsettings.StopSettingsRuntime(ctx),
			configsettings.StopMediaLibrarySettingsRuntime(ctx),
		)
	}

	t.Cleanup(func() {
		_ = pool.Close()
		deleteAllTablesInProgress.Store(false)
		stopDeleteAllBackgroundTasks = originalStopBg
		configsettings.ResetRuntimeSettingsState()
		db.Db = originalDB
		runAuthBackgroundTask = originalRunner
		helpers.AppLogger = originalLogger
		helpers.GlobalConfig = originalConfig
		configsettings.SettingsGlobal = originalSettings
		configsettings.V115Login = originalV115Login
		realtime.GlobalLifecycle = originalLifecycle
		playback.DefaultPreloader = originalPreloader
		db.Cache.SwapInstance(prevCacheInst, prevCacheSize)
		configruntime.Reset()
		browser.ResetCache()
		controllerTestDBMu.Unlock()
	})

	if len(models.AllTables) != 54 {
		t.Fatalf("期望 models.AllTables 为全量 54 张表，实际 %d 张", len(models.AllTables))
	}
	if err := database.AutoMigrate(models.AllTables...); err != nil {
		t.Fatalf("迁移全量 54 张测试表失败: %v", err)
	}
	seedSettings := models.DefaultV75Settings()
	seedSettings.HttpProxy = "http://127.0.0.1:7890"
	seedSettings.GithubMirrorURL = "https://mirror.example.com"
	seedSettings.MultiPlaybackEnabled = 1
	seedSettings.StrmPreloadEnabled = 1
	seedSettings.StrmBaseUrl = "http://strm.local:12333"
	if err := database.Create(&seedSettings).Error; err != nil {
		t.Fatalf("创建测试设置记录失败: %v", err)
	}
	if err := database.Create(&models.ScrapeSettings{EnableAi: models.AiActionAssist}).Error; err != nil {
		t.Fatalf("创建测试刮削设置失败: %v", err)
	}
	configsettings.LoadSettings()
	configsettings.LoadScrapeSettings()

	user := &models.User{Username: "admin", Password: "hashed-password"}
	if err := database.Create(user).Error; err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	session, csrfToken, err := models.CreateUserSession(models.CreateUserSessionInput{
		UserID:    user.ID,
		Username:  user.Username,
		UserAgent: "test-browser",
		IPAddress: "127.0.0.1",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	})
	if err != nil {
		t.Fatalf("创建测试会话失败: %v", err)
	}
	return dbFile, user, session, csrfToken, &bgStopCalls
}

func TestDeleteAllTabbleResetsRuntimeClearsCookiesAndEngagesMaintenance(t *testing.T) {
	dbFile, _, session, csrfToken, bgStopCalls := setupDeleteAllTestEnv(t)

	// 预置运行时缓存、配置快照与全局状态，确认清空前均已生效。
	if configsettings.GetHTTPProxy() != "http://127.0.0.1:7890" ||
		configsettings.GetGitHubMirrorURL() != "https://mirror.example.com" ||
		configsettings.GetPlaybackSettingsSnapshot().Generation == 0 {
		t.Fatalf("前置运行时设置快照未生效：proxy=%q mirror=%q playback=%+v",
			configsettings.GetHTTPProxy(), configsettings.GetGitHubMirrorURL(), configsettings.GetPlaybackSettingsSnapshot())
	}
	origSettingsPtr := configsettings.SettingsGlobal
	snap := configruntime.DefaultAppSettingsSnapshot()
	snap.AccessSecurity.TrustedOrigins = []string{"https://custom.example.com"}
	published := configruntime.Publish(snap)
	if published.Generation == 0 {
		t.Fatal("测试前置发布 configruntime 快照失败")
	}
	if err := db.Cache.Set("stale-key", []byte("stale-value"), 300); err != nil {
		t.Fatalf("写入内存缓存失败: %v", err)
	}
	configsettings.V115Login = true
	browser.DefaultCache().Set(browser.CacheKey{SourceType: "115", AccountID: 1, Path: "/"}, browser.Batch{Total: 1}, time.Now())

	router := gin.New()
	router.Use(RestoreMaintenanceMiddleware())
	router.GET("/", func(c *gin.Context) { c.Status(http.StatusOK) })
	router.GET("/api/session", SessionAction)
	api := router.Group("/api")
	api.Use(JWTAuthMiddleware())
	api.GET("/user/info", GetUserInfo)
	api.POST("/database/delete-all-table", RequireSessionAuthMiddleware(), DeleteAllTabble)

	req := httptest.NewRequest(http.MethodPost, "/api/database/delete-all-table", nil)
	req.Host = "localhost:12333"
	req.Header.Set("Origin", "http://localhost:12333")
	req.Header.Set(csrfHeaderName, csrfToken)
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: buildSessionCookieTokenForTest(t, session)})
	req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrfToken})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("清空数据库返回异常 HTTP=%d body=%s", w.Code, w.Body.String())
	}
	var resp httpapi.APIResponse[struct {
		RestartRequired bool `json:"restart_required"`
	}]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if resp.Status != http.StatusOK || !resp.Data.RestartRequired {
		t.Fatalf("响应必须声明 restart_required=true：%+v", resp)
	}
	if resp.Message != "已清空数据库，请重启应用并重新初始化" {
		t.Fatalf("响应文案不符合预期：%q", resp.Message)
	}
	if w.Header().Get("Cache-Control") != "no-store, private" {
		t.Fatalf("响应头 Cache-Control = %q，期望 no-store, private", w.Header().Get("Cache-Control"))
	}
	if !hasClearedSessionCookies(w.Result().Cookies()) {
		t.Fatalf("清空数据库后必须清除浏览器认证与 CSRF Cookie：%#v", w.Result().Cookies())
	}
	if bgStopCalls.Load() < 1 {
		t.Fatal("清空数据库前未调用后台任务停止逻辑")
	}

	// 验证进程内运行态已全部清空/原地重置。
	if gen := configruntime.Current().Generation; gen != 0 {
		t.Fatalf("configruntime 未重置：generation=%d", gen)
	}
	if got := db.Cache.Get("stale-key"); got != nil {
		t.Fatalf("db.Cache 未清空：got=%q", got)
	}
	if configsettings.SettingsGlobal != origSettingsPtr {
		t.Fatal("configsettings.SettingsGlobal 必须原地重置，不得替换指针")
	}
	if configsettings.SettingsGlobal.ID != 0 || configsettings.SettingsGlobal.GithubMirrorURL != "" || configsettings.SettingsGlobal.HttpProxy != "" {
		t.Fatalf("configsettings.SettingsGlobal 未重置：%+v", configsettings.SettingsGlobal)
	}
	if got := configsettings.GetHTTPProxy(); got != "" {
		t.Fatalf("configsettings.GetHTTPProxy() 未清空：%q", got)
	}
	if got := configsettings.GetGitHubMirrorURL(); got != "" {
		t.Fatalf("configsettings.GetGitHubMirrorURL() 未清空：%q", got)
	}
	if pb := configsettings.GetPlaybackSettingsSnapshot(); pb != (configsettings.PlaybackSettingsSnapshot{}) {
		t.Fatalf("configsettings.GetPlaybackSettingsSnapshot() 未清空：%+v", pb)
	}
	if configsettings.V115Login {
		t.Fatal("configsettings.V115Login 未重置为 false")
	}
	if cacheLen := browser.DefaultCache().Len(); cacheLen != 0 {
		t.Fatalf("browser.DefaultCache() 未清空：len=%d", cacheLen)
	}
	if !realtime.GlobalLifecycle.IsStopped() {
		t.Fatal("realtime.GlobalLifecycle 未进入停止状态")
	}
	if !db.IsMaintenance(db.Db) {
		t.Fatal("数据库未进入维护状态")
	}

	// 验证全量 54 张物理表均已删除（通过独立探测连接查询 sqlite_master）。
	probeDB, err := sql.Open(sqlite.DriverName, dbFile)
	if err != nil {
		t.Fatalf("打开探测连接失败: %v", err)
	}
	defer probeDB.Close()
	var remainingTables int
	if err := probeDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`).Scan(&remainingTables); err != nil {
		t.Fatalf("查询 sqlite_master 失败: %v", err)
	}
	if remainingTables != 0 {
		t.Fatalf("数据库全量 54 张表未清空：剩余 %d 张表", remainingTables)
	}

	// 验证普通数据库访问立即被维护门禁拒绝。
	var userCount int64
	if err := db.Db.Model(&models.User{}).Count(&userCount).Error; !errors.Is(err, db.ErrMaintenance) {
		t.Fatalf("维护态下普通 SQL 应返回 db.ErrMaintenance，实际 err=%v", err)
	}

	// 验证后续业务 API 请求统一返回 503 DATABASE_MAINTENANCE。
	for _, tc := range []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/api/session"},
		{method: http.MethodGet, path: "/api/user/info"},
		{method: http.MethodPost, path: "/api/database/delete-all-table"},
	} {
		followW := httptest.NewRecorder()
		router.ServeHTTP(followW, httptest.NewRequest(tc.method, tc.path, nil))
		var errResp httpapi.APIResponse[any]
		if err := json.Unmarshal(followW.Body.Bytes(), &errResp); err != nil {
			t.Fatalf("解析 %s %s 响应失败: %v", tc.method, tc.path, err)
		}
		if followW.Code != http.StatusServiceUnavailable || errResp.Status != http.StatusServiceUnavailable || errResp.ErrorCode != "DATABASE_MAINTENANCE" {
			t.Fatalf("%s %s 维护态未返回 503 DATABASE_MAINTENANCE：HTTP=%d body=%s", tc.method, tc.path, followW.Code, followW.Body.String())
		}
	}

	// 静态维护入口保持可用。
	staticW := httptest.NewRecorder()
	router.ServeHTTP(staticW, httptest.NewRequest(http.MethodGet, "/", nil))
	if staticW.Code != http.StatusOK {
		t.Fatalf("维护态下静态首页不可访问：HTTP=%d", staticW.Code)
	}
}

func TestDeleteAllTabbleRejectsDirectCallWhenAlreadyInMaintenance(t *testing.T) {
	_, _, _, _, bgStopCalls := setupDeleteAllTestEnv(t)

	playback.DefaultPreloader.Apply(true, 1)
	if _, err := db.BeginMaintenance(t.Context(), db.Db); err != nil {
		t.Fatalf("进入维护态失败: %v", err)
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/database/delete-all-table", nil)
	DeleteAllTabble(c)

	var resp httpapi.APIResponse[struct {
		RestartRequired bool `json:"restart_required"`
	}]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusServiceUnavailable || resp.ErrorCode != "DATABASE_MAINTENANCE" || w.Header().Get("Retry-After") == "" || !resp.Data.RestartRequired {
		t.Fatalf("重复清空数据库应返回 503 DATABASE_MAINTENANCE 且声明 restart_required：HTTP=%d body=%s", w.Code, w.Body.String())
	}
	if bgStopCalls.Load() != 0 || !playback.DefaultPreloader.Enabled() {
		t.Fatalf("已处于维护态时应快速失败，不得停止运行态：bgStopCalls=%d preloaderEnabled=%v", bgStopCalls.Load(), playback.DefaultPreloader.Enabled())
	}
}

func TestDeleteAllTabblePartialDropFailureRunsTeardownAndRequiresRestart(t *testing.T) {
	_, _, session, csrfToken, _ := setupDeleteAllTestEnv(t)

	if err := db.Cache.Set("partial-key", []byte("partial-value"), 300); err != nil {
		t.Fatal(err)
	}
	configsettings.V115Login = true

	// 仅在删除 settings 表时注入错误，模拟部分表已删但某表删除失败的半途故障。
	const failDropCB = "test:fail_drop_settings_table"
	if err := db.Db.Callback().Raw().Before("gorm:raw").Register(failDropCB, func(tx *gorm.DB) {
		if strings.Contains(strings.ToUpper(tx.Statement.SQL.String()), "DROP TABLE") &&
			strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "settings") {
			tx.AddError(errors.New("simulated partial drop failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Raw().Remove(failDropCB) })

	router := gin.New()
	router.POST("/api/database/delete-all-table", DeleteAllTabble)

	req := httptest.NewRequest(http.MethodPost, "/api/database/delete-all-table", nil)
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: buildSessionCookieTokenForTest(t, session)})
	req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrfToken})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	var resp httpapi.APIResponse[struct {
		RestartRequired bool `json:"restart_required"`
	}]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析部分删表失败响应失败: %v body=%s", err, w.Body.String())
	}
	if w.Code != http.StatusInternalServerError || resp.ErrorCode != "INTERNAL_ERROR" || !resp.Data.RestartRequired {
		t.Fatalf("部分删表失败必须返回 500 且声明 restart_required=true：HTTP=%d body=%s", w.Code, w.Body.String())
	}
	if !hasClearedSessionCookies(w.Result().Cookies()) {
		t.Fatalf("锁存后部分删表失败也必须清除会话 Cookie：%#v", w.Result().Cookies())
	}
	if configruntime.Current().Generation != 0 ||
		db.Cache.Get("partial-key") != nil ||
		configsettings.GetHTTPProxy() != "" ||
		configsettings.GetGitHubMirrorURL() != "" ||
		configsettings.GetPlaybackSettingsSnapshot() != (configsettings.PlaybackSettingsSnapshot{}) ||
		configsettings.V115Login ||
		!realtime.GlobalLifecycle.IsStopped() ||
		!db.IsMaintenance(db.Db) {
		t.Fatal("维护门禁锁存后部分删表失败必须完成不可逆运行态清理")
	}
}

func TestDeleteAllTabbleClientDisconnectDoesNotAbortDrainAndSerializesConcurrentCalls(t *testing.T) {
	dbFile, _, _, _, _ := setupDeleteAllTestEnv(t)

	if err := db.Cache.Set("disconnect-key", []byte("stale"), 300); err != nil {
		t.Fatal(err)
	}
	releaseOp, err := db.AcquireOperation(t.Context(), db.Db)
	if err != nil {
		t.Fatalf("获取在途数据库操作租约失败: %v", err)
	}
	defer releaseOp()

	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()

	firstW := httptest.NewRecorder()
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		c, _ := gin.CreateTestContext(firstW)
		c.Request = httptest.NewRequestWithContext(reqCtx, http.MethodPost, "/api/database/delete-all-table", nil)
		DeleteAllTabble(c)
	}()

	// 等待首个请求完成后台停机并锁存维护门禁、阻塞在在途操作排空处。
	deadline := time.After(5 * time.Second)
	for !db.IsMaintenance(db.Db) {
		select {
		case <-deadline:
			t.Fatal("首个 DeleteAllTabble 未锁存维护门禁")
		case <-time.After(2 * time.Millisecond):
		}
	}

	// 并发第二个调用必须立即快速失败 503 DATABASE_MAINTENANCE。
	secondW := httptest.NewRecorder()
	secondCtx, _ := gin.CreateTestContext(secondW)
	secondCtx.Request = httptest.NewRequest(http.MethodPost, "/api/database/delete-all-table", nil)
	DeleteAllTabble(secondCtx)
	if secondW.Code != http.StatusServiceUnavailable {
		t.Fatalf("并发 DeleteAllTabble 应立即返回 503，实际 HTTP=%d body=%s", secondW.Code, secondW.Body.String())
	}

	// 模拟客户端在排空期间断开连接：drainCtx 通过 WithoutCancel 隔离，不得中途终止排空与清理。
	cancelReq()
	select {
	case <-firstDone:
		t.Fatalf("客户端断连提前打断了排空流程：HTTP=%d body=%s", firstW.Code, firstW.Body.String())
	case <-time.After(30 * time.Millisecond):
	}

	// 释放阻塞的数据库操作，验证删表与全部进程内收尾顺利完成。
	releaseOp()
	select {
	case <-firstDone:
	case <-time.After(5 * time.Second):
		t.Fatal("释放阻塞操作后 DeleteAllTabble 未完成")
	}

	if firstW.Code != http.StatusOK {
		t.Fatalf("客户端断连后排空完成应正常收尾：HTTP=%d body=%s", firstW.Code, firstW.Body.String())
	}
	if db.Cache.Get("disconnect-key") != nil ||
		configruntime.Current().Generation != 0 ||
		configsettings.GetHTTPProxy() != "" ||
		configsettings.GetGitHubMirrorURL() != "" ||
		configsettings.GetPlaybackSettingsSnapshot() != (configsettings.PlaybackSettingsSnapshot{}) ||
		!realtime.GlobalLifecycle.IsStopped() {
		t.Fatal("客户端断连后未完成全部运行态清理")
	}

	probeDB, err := sql.Open(sqlite.DriverName, dbFile)
	if err != nil {
		t.Fatal(err)
	}
	defer probeDB.Close()
	var remaining int
	if err := probeDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("客户端断连后表未完整删除：剩余 %d 张表", remaining)
	}
}
