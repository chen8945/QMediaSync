package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coocood/freecache"
	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/playback"
	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/scheduler/directoryops"
	syncstrm "qmediasync/internal/strm/sync"
	directoryupload "qmediasync/internal/strm/upload"
	"qmediasync/internal/web/controllers"
)

type stage3BTestEnv struct {
	router        *gin.Engine
	apiKey        string
	sessionCookie *http.Cookie
	csrfCookie    *http.Cookie
	account       *models.Account
	syncPath      *models.SyncPath
}

func setupStage3BWiringEnv(t *testing.T) *stage3BTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "web_statics"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "web_statics", "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	origRoot := helpers.RootDir
	origConfigDir := helpers.ConfigDir
	origConfig := helpers.GlobalConfig
	origLogger := helpers.AppLogger
	origDB := db.Db
	origSettings := configsettings.SettingsGlobal
	prevCache, prevCacheSize := db.Cache.SwapInstance(freecache.NewCache(1024*1024), 1024*1024)
	origGlobalCron, origSyncCron := synccron.GlobalCron, synccron.SyncCron

	helpers.RootDir = root
	helpers.ConfigDir = t.TempDir()
	helpers.GlobalConfig = *helpers.MakeDefaultConfig()
	helpers.GlobalConfig.JwtSecret = "stage3b-wiring-jwt-secret-0123456789abcdef"
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	testDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "stage3b.db")+"?_pragma=busy_timeout(5000)"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开 Stage 3B 测试数据库失败：%v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	db.Db = testDB

	if err := db.Db.AutoMigrate(
		&models.Settings{},
		&models.User{},
		&models.UserSession{},
		&models.ApiKey{},
		&models.Account{},
		&models.SyncPath{},
		&models.Sync{},
		&models.SyncFile{},
		&models.DirectoryOperation{},
		&models.DirectoryUploadRule{},
		&models.DirectoryUploadProcessedFile{},
		&models.DbUploadTask{},
		&models.StrmGenerationTask{},
		&models.StrmWebhookRequest{},
		&models.MediaServerConfig{},
		&models.EmbyLibrary{},
		&models.EmbyLibrarySyncPath{},
	); err != nil {
		t.Fatalf("迁移 Stage 3B 测试表失败：%v", err)
	}

	if err := db.Db.Create(&models.Settings{
		SettingStrm: models.SettingStrm{
			StrmBaseUrl:       "http://qms.local:12333",
			Cron:              "0 0 * * *",
			VideoExt:          `[".mkv",".mp4"]`,
			MetaExt:           `[".nfo",".srt"]`,
			MinVideoSizeBytes: 0,
		},
	}).Error; err != nil {
		t.Fatal(err)
	}
	configsettings.SettingsGlobal = &models.Settings{}
	configsettings.LoadSettings()

	passwordHash, err := bcrypt.GenerateFromPassword([]byte("Stage3bPass!123"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	user := &models.User{Username: "stage3b-admin", Password: string(passwordHash)}
	if err := db.Db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	_, rawKey, err := models.CreateAPIKey(user.ID, "stage3b-key")
	if err != nil {
		t.Fatal(err)
	}

	account := &models.Account{
		Name:       "115 测试账号",
		SourceType: models.SourceType115,
		UserId:     "u-stage3b-115",
		Token:      "stage3b-token",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	syncPath := &models.SyncPath{
		SourceType: models.SourceType115,
		AccountId:  account.ID,
		BaseCid:    "cid-root",
		LocalPath:  filepath.Join(t.TempDir(), "strm"),
		RemotePath: "/Movies",
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	setRouter(router, controllers.NewMediaLibraryConfigController(nil))

	// 通过真实登录接口签发浏览器会话 Cookie，用于验证 Session 与 API Key 双鉴权。
	loginBody, _ := json.Marshal(map[string]any{"username": user.Username, "password": "Stage3bPass!123"})
	loginRec := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "/api/login", bytes.NewReader(loginBody))
	loginReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("测试登录失败：code=%d body=%s", loginRec.Code, loginRec.Body.String())
	}
	var sessionCookie, csrfCookie *http.Cookie
	for _, ck := range loginRec.Result().Cookies() {
		switch ck.Name {
		case "auth_token":
			sessionCookie = ck
		case "csrf_token":
			csrfCookie = ck
		}
	}
	if sessionCookie == nil || csrfCookie == nil {
		t.Fatalf("登录响应缺少 auth_token 或 csrf_token Cookie")
	}

	playback.DefaultDirectLinkService.Clear()
	playback.DefaultProxyTickets.Clear()

	t.Cleanup(func() {
		directoryupload.StopDirectoryUploadService()
		playback.DefaultDirectLinkService.Clear()
		playback.DefaultProxyTickets.Clear()
		if synccron.GlobalCron != nil && synccron.GlobalCron != origGlobalCron {
			synccron.GlobalCron.Stop()
		}
		if synccron.SyncCron != nil && synccron.SyncCron != origSyncCron {
			synccron.SyncCron.Stop()
		}
		synccron.GlobalCron, synccron.SyncCron = origGlobalCron, origSyncCron
		models.SetOnAccountChangedHook(nil)
		models.SetOnAccountSourceChangedHook(nil)
		models.SetStrmGenerationEnqueueHook(nil)
		_ = sqlDB.Close()
		db.Db = origDB
		db.Cache.SwapInstance(prevCache, prevCacheSize)
		configsettings.SettingsGlobal = origSettings
		configruntime.Reset()
		helpers.RootDir = origRoot
		helpers.ConfigDir = origConfigDir
		helpers.GlobalConfig = origConfig
		helpers.AppLogger = origLogger
	})

	return &stage3BTestEnv{
		router:        router,
		apiKey:        rawKey,
		sessionCookie: sessionCookie,
		csrfCookie:    csrfCookie,
		account:       account,
		syncPath:      syncPath,
	}
}

func (e *stage3BTestEnv) doJSON(t *testing.T, method, path string, payload any, authMode string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, body)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	switch authMode {
	case "apikey":
		req.Header.Set("X-API-Key", e.apiKey)
	case "session":
		req.AddCookie(e.sessionCookie)
		req.AddCookie(e.csrfCookie)
		req.Header.Set("Origin", "http://"+req.Host)
		req.Header.Set("X-CSRF-Token", e.csrfCookie.Value)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

func TestStage3BStrmWebhookCanonicalRoutesAndHardCutover(t *testing.T) {
	env := setupStage3BWiringEnv(t)

	// 1. 旧版 POST /api/strm/webhook 已硬切换删除，必须返回 404。
	legacy := env.doJSON(t, http.MethodPost, "/api/strm/webhook", map[string]any{"action": "file"}, "apikey", nil)
	if legacy.Code != http.StatusNotFound {
		t.Fatalf("旧版 /api/strm/webhook 应返回 404，实际 %d body=%s", legacy.Code, legacy.Body.String())
	}

	// 2. 未鉴权访问新版 6 个路由均返回 401。
	for _, ep := range []struct{ method, path string }{
		{http.MethodPost, "/api/strm/webhook/files"},
		{http.MethodPost, "/api/strm/webhook/files/batch"},
		{http.MethodPost, "/api/strm/webhook/directories"},
		{http.MethodGet, "/api/strm/tasks"},
		{http.MethodGet, "/api/strm/tasks/1"},
		{http.MethodPost, "/api/strm/tasks/1/cancel"},
	} {
		rec := env.doJSON(t, ep.method, ep.path, nil, "none", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s 未鉴权状态码 = %d，期望 401", ep.method, ep.path, rec.Code)
		}
	}

	// 3. API Key 提交单文件 + Idempotency-Key；Session 提交目录触发，验证双鉴权全部可用。
	fileRec := env.doJSON(t, http.MethodPost, "/api/strm/webhook/files", map[string]any{
		"sync_path_id":          env.syncPath.ID,
		"remote_path":           "/Movies/Inception.mkv",
		"refresh_media_servers": true,
	}, "apikey", map[string]string{"Idempotency-Key": "e2e-file-1"})
	if fileRec.Code != http.StatusAccepted {
		t.Fatalf("API Key 单文件提交失败：code=%d body=%s", fileRec.Code, fileRec.Body.String())
	}
	var fileResp httpapi.APIResponse[syncstrm.WebhookSubmitResult]
	if err := json.Unmarshal(fileRec.Body.Bytes(), &fileResp); err != nil {
		t.Fatal(err)
	}
	fileReplay := env.doJSON(t, http.MethodPost, "/api/strm/webhook/files", map[string]any{
		"sync_path_id":          env.syncPath.ID,
		"remote_path":           "/Movies/Inception.mkv",
		"refresh_media_servers": true,
	}, "session", map[string]string{"Idempotency-Key": "e2e-file-1"})
	if fileReplay.Code != http.StatusAccepted {
		t.Fatalf("Session 幂等重放失败：code=%d body=%s", fileReplay.Code, fileReplay.Body.String())
	}
	var replayResp httpapi.APIResponse[syncstrm.WebhookSubmitResult]
	if err := json.Unmarshal(fileReplay.Body.Bytes(), &replayResp); err != nil {
		t.Fatal(err)
	}
	if replayResp.Data.ReusedCount != 1 || replayResp.Data.TaskIDs[0] != fileResp.Data.TaskIDs[0] {
		t.Fatalf("Idempotency-Key 未复用已有任务：first=%+v replay=%+v", fileResp.Data, replayResp.Data)
	}

	// 4. 批量 > 200 拒绝 400；顺序无关幂等复用。
	overItems := make([]map[string]any, syncstrm.MaxWebhookBatchSize+1)
	for i := range overItems {
		overItems[i] = map[string]any{"remote_path": fmt.Sprintf("/Movies/m-%d.mkv", i)}
	}
	overRec := env.doJSON(t, http.MethodPost, "/api/strm/webhook/files/batch", map[string]any{
		"sync_path_id": env.syncPath.ID,
		"items":        overItems,
	}, "apikey", nil)
	if overRec.Code != http.StatusBadRequest {
		t.Fatalf("批量 >200 应返回 400，实际 %d", overRec.Code)
	}

	batch1 := env.doJSON(t, http.MethodPost, "/api/strm/webhook/files/batch", map[string]any{
		"sync_path_id": env.syncPath.ID,
		"items": []map[string]any{
			{"remote_path": "/Movies/b1.mkv"},
			{"remote_path": "/Movies/b2.mkv"},
		},
	}, "apikey", nil)
	if batch1.Code != http.StatusAccepted {
		t.Fatalf("批量提交失败：code=%d body=%s", batch1.Code, batch1.Body.String())
	}
	var b1Resp httpapi.APIResponse[syncstrm.WebhookSubmitResult]
	if err := json.Unmarshal(batch1.Body.Bytes(), &b1Resp); err != nil {
		t.Fatal(err)
	}
	batch2 := env.doJSON(t, http.MethodPost, "/api/strm/webhook/files/batch", map[string]any{
		"sync_path_id": env.syncPath.ID,
		"items": []map[string]any{
			{"remote_path": "/Movies/b2.mkv"},
			{"remote_path": "/Movies/b1.mkv"},
		},
	}, "session", nil)
	if batch2.Code != http.StatusAccepted {
		t.Fatalf("倒序批量重放失败：code=%d body=%s", batch2.Code, batch2.Body.String())
	}
	var b2Resp httpapi.APIResponse[syncstrm.WebhookSubmitResult]
	if err := json.Unmarshal(batch2.Body.Bytes(), &b2Resp); err != nil {
		t.Fatal(err)
	}
	if b2Resp.Data.ParentTaskID != b1Resp.Data.ParentTaskID || b2Resp.Data.ReusedCount != 2 {
		t.Fatalf("顺序无关批量幂等未复用：b1=%+v b2=%+v", b1Resp.Data, b2Resp.Data)
	}

	// 5. 目录触发 + 列表 + 详情 + 实时取消。
	dirRec := env.doJSON(t, http.MethodPost, "/api/strm/webhook/directories", map[string]any{
		"sync_path_id":   env.syncPath.ID,
		"directory_path": "/Movies/2026",
	}, "session", nil)
	if dirRec.Code != http.StatusAccepted {
		t.Fatalf("目录触发失败：code=%d body=%s", dirRec.Code, dirRec.Body.String())
	}
	var dirResp httpapi.APIResponse[syncstrm.WebhookSubmitResult]
	if err := json.Unmarshal(dirRec.Body.Bytes(), &dirResp); err != nil {
		t.Fatal(err)
	}

	listRec := env.doJSON(t, http.MethodGet, "/api/strm/tasks?source_type=115", nil, "apikey", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("任务列表查询失败：code=%d body=%s", listRec.Code, listRec.Body.String())
	}

	detailRec := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/strm/tasks/%d?include_children=true", b1Resp.Data.ParentTaskID), nil, "session", nil)
	if detailRec.Code != http.StatusOK || !strings.Contains(detailRec.Body.String(), `"children"`) {
		t.Fatalf("任务详情查询失败：code=%d body=%s", detailRec.Code, detailRec.Body.String())
	}

	cancelRec := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/strm/tasks/%d/cancel", dirResp.Data.TaskIDs[0]), nil, "apikey", nil)
	if cancelRec.Code != http.StatusOK || !strings.Contains(cancelRec.Body.String(), `"cancelled"`) {
		t.Fatalf("任务取消失败：code=%d body=%s", cancelRec.Code, cancelRec.Body.String())
	}
}

func TestStage3BDirectoryUploadsCRUDAndSyncPathDeleteActions(t *testing.T) {
	env := setupStage3BWiringEnv(t)

	// 启动 directoryops.Default 以便同步目录删除路由端到端执行。
	origOps := directoryops.Default
	svc := &directoryops.Service{}
	if err := svc.StartDefault(db.Db); err != nil {
		t.Fatalf("启动测试 directoryops 失败：%v", err)
	}
	directoryops.Default = svc
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = svc.Stop(stopCtx)
		directoryops.Default = origOps
	})

	monitorDir := t.TempDir()
	strmOutDir := filepath.Join(t.TempDir(), "out")
	if err := os.WriteFile(filepath.Join(monitorDir, "sample.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. 创建独立（未绑定）目录监控规则。
	createRec := env.doJSON(t, http.MethodPost, "/api/directory-uploads", map[string]any{
		"name":             "独立监控",
		"source_type":      "115",
		"account_id":       env.account.ID,
		"monitor_path":     monitorDir,
		"remote_root_path": "/Movies/Inbox",
		"remote_root_id":   "cid-inbox",
		"local_strm_path":  strmOutDir,
		"watch_mode":       "polling",
		"ignore_patterns":  []string{"*.tmp"},
	}, "session", nil)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("创建独立规则失败：code=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var created httpapi.APIResponse[models.DirectoryUploadRule]
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	ruleID := created.Data.ID
	if ruleID == 0 || created.Data.SyncPathId != nil {
		t.Fatalf("期望独立未绑定规则：%+v", created.Data)
	}

	// 2. 列表筛选 unbound=true 与详情查询。
	listUnbound := env.doJSON(t, http.MethodGet, "/api/directory-uploads?unbound=true", nil, "apikey", nil)
	if listUnbound.Code != http.StatusOK || !strings.Contains(listUnbound.Body.String(), `"total":1`) {
		t.Fatalf("查询未绑定规则失败：code=%d body=%s", listUnbound.Code, listUnbound.Body.String())
	}
	getRec := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/directory-uploads/%d", ruleID), nil, "apikey", nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("查询规则详情失败：code=%d body=%s", getRec.Code, getRec.Body.String())
	}

	// 3. 更新规则。
	updateRec := env.doJSON(t, http.MethodPut, fmt.Sprintf("/api/directory-uploads/%d", ruleID), map[string]any{
		"name":             "独立监控已更新",
		"source_type":      "115",
		"account_id":       env.account.ID,
		"monitor_path":     monitorDir,
		"remote_root_path": "/Movies/Inbox",
		"remote_root_id":   "cid-inbox",
		"local_strm_path":  strmOutDir,
		"watch_mode":       "polling",
	}, "session", nil)
	if updateRec.Code != http.StatusOK || !strings.Contains(updateRec.Body.String(), "独立监控已更新") {
		t.Fatalf("更新规则失败：code=%d body=%s", updateRec.Code, updateRec.Body.String())
	}
	disableRec := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/directory-uploads/%d/enabled", ruleID), map[string]any{
		"enabled": false,
	}, "session", nil)
	if disableRec.Code != http.StatusOK || !strings.Contains(disableRec.Body.String(), `"enabled":false`) {
		t.Fatalf("局部停用规则失败：code=%d body=%s", disableRec.Code, disableRec.Body.String())
	}
	enableRec := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/directory-uploads/%d/enabled", ruleID), map[string]any{
		"enabled": true,
	}, "session", nil)
	if enableRec.Code != http.StatusOK || !strings.Contains(enableRec.Body.String(), `"enabled":true`) {
		t.Fatalf("局部启用规则失败：code=%d body=%s", enableRec.Code, enableRec.Body.String())
	}

	// 4. 绑定到同步目录 + 触发单规则扫描 + 解绑。
	bindRec := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/directory-uploads/%d/bind", ruleID), map[string]any{
		"sync_path_id": env.syncPath.ID,
	}, "session", nil)
	if bindRec.Code != http.StatusOK {
		t.Fatalf("绑定规则失败：code=%d body=%s", bindRec.Code, bindRec.Body.String())
	}
	scanRec := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/directory-uploads/%d/scan", ruleID), nil, "apikey", nil)
	if scanRec.Code != http.StatusOK || !strings.Contains(scanRec.Body.String(), `"accepted":1`) {
		t.Fatalf("单规则扫描失败：code=%d body=%s", scanRec.Code, scanRec.Body.String())
	}
	unbindRec := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/directory-uploads/%d/unbind", ruleID), nil, "session", nil)
	if unbindRec.Code != http.StatusOK {
		t.Fatalf("解绑规则失败：code=%d body=%s", unbindRec.Code, unbindRec.Body.String())
	}
	var unboundResp httpapi.APIResponse[models.DirectoryUploadRule]
	if err := json.Unmarshal(unbindRec.Body.Bytes(), &unboundResp); err != nil {
		t.Fatal(err)
	}
	if unboundResp.Data.SyncPathId != nil {
		t.Fatalf("解绑后 sync_path_id 应为 nil，实际 %v", *unboundResp.Data.SyncPathId)
	}

	// 5. DELETE /api/sync/path/:id 非法 action -> 400。
	badDel := env.doJSON(t, http.MethodDelete, fmt.Sprintf("/api/sync/path/%d?directory_upload_action=bogus", env.syncPath.ID), nil, "session", nil)
	if badDel.Code != http.StatusBadRequest {
		t.Fatalf("非法 directory_upload_action 应返回 400，实际 %d", badDel.Code)
	}

	// 6. 重新绑定后执行 DELETE /api/sync/path/:id?directory_upload_action=detach -> 同步目录删除，规则转为独立保留。
	if rec := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/directory-uploads/%d/bind", ruleID), map[string]any{"sync_path_id": env.syncPath.ID}, "session", nil); rec.Code != http.StatusOK {
		t.Fatalf("重新绑定失败：%d %s", rec.Code, rec.Body.String())
	}
	detachRec := env.doJSON(t, http.MethodDelete, fmt.Sprintf("/api/sync/path/%d?directory_upload_action=detach", env.syncPath.ID), nil, "session", nil)
	if detachRec.Code != http.StatusOK {
		t.Fatalf("detach 删除同步目录失败：code=%d body=%s", detachRec.Code, detachRec.Body.String())
	}
	detachedRule, err := models.GetDirectoryUploadRuleByID(ruleID)
	if err != nil || detachedRule.SyncPathId != nil {
		t.Fatalf("detach 后规则应保留并转为独立：rule=%+v err=%v", detachedRule, err)
	}

	// 7. 新建同步目录并绑定后执行 DELETE /api/sync/path/:id?directory_upload_action=delete -> 一并删除规则。
	sp2 := &models.SyncPath{SourceType: models.SourceType115, AccountId: env.account.ID, BaseCid: "cid-2", LocalPath: filepath.Join(t.TempDir(), "strm2"), RemotePath: "/Movies"}
	if err := db.Db.Create(sp2).Error; err != nil {
		t.Fatal(err)
	}
	if rec := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/directory-uploads/%d/bind", ruleID), map[string]any{"sync_path_id": sp2.ID}, "session", nil); rec.Code != http.StatusOK {
		t.Fatalf("绑定 sp2 失败：%d %s", rec.Code, rec.Body.String())
	}
	deleteRec := env.doJSON(t, http.MethodDelete, fmt.Sprintf("/api/sync/path/%d?directory_upload_action=delete", sp2.ID), nil, "session", nil)
	if deleteRec.Code != http.StatusOK {
		t.Fatalf("delete 删除同步目录失败：code=%d body=%s", deleteRec.Code, deleteRec.Body.String())
	}
	if _, err := models.GetDirectoryUploadRuleByID(ruleID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("delete 动作应一并删除已绑定规则，实际 err=%v", err)
	}

	// 8. DELETE /api/sync/path/:id 省略 directory_upload_action 时默认按 detach 处理，同时旧版 POST /api/sync/path-delete 已下线并返回 404。
	legacyDel := env.doJSON(t, http.MethodPost, "/api/sync/path-delete", map[string]any{"id": 1}, "session", nil)
	if legacyDel.Code != http.StatusNotFound {
		t.Fatalf("已删除的 POST /api/sync/path-delete 应返回 404，实际 %d body=%s", legacyDel.Code, legacyDel.Body.String())
	}

	sp3 := &models.SyncPath{SourceType: models.SourceType115, AccountId: env.account.ID, BaseCid: "cid-3", LocalPath: filepath.Join(t.TempDir(), "strm3"), RemotePath: "/Movies"}
	if err := db.Db.Create(sp3).Error; err != nil {
		t.Fatal(err)
	}
	rule3 := &models.DirectoryUploadRule{
		SyncPathId:     models.UintPtr(sp3.ID),
		AccountId:      env.account.ID,
		SourceType:     models.SourceType115,
		Enabled:        true,
		MonitorPath:    t.TempDir(),
		RemoteRootPath: "/Movies/DefaultDetach",
		RemoteRootId:   "cid-default-detach",
	}
	if err := models.CreateDirectoryUploadRule(rule3); err != nil {
		t.Fatal(err)
	}
	defaultDel := env.doJSON(t, http.MethodDelete, fmt.Sprintf("/api/sync/path/%d", sp3.ID), nil, "session", nil)
	if defaultDel.Code != http.StatusOK {
		t.Fatalf("省略 directory_upload_action 删除同步目录失败：code=%d body=%s", defaultDel.Code, defaultDel.Body.String())
	}
	afterDefaultDel, err := models.GetDirectoryUploadRuleByID(rule3.ID)
	if err != nil || afterDefaultDel.SyncPathId != nil {
		t.Fatalf("省略 directory_upload_action 默认应 detach 保留规则：rule=%+v err=%v", afterDefaultDel, err)
	}

	// 9. DELETE /api/directory-uploads/:id 删除独立规则。
	delRuleRec := env.doJSON(t, http.MethodDelete, fmt.Sprintf("/api/directory-uploads/%d", rule3.ID), nil, "session", nil)
	if delRuleRec.Code != http.StatusOK {
		t.Fatalf("删除规则失败：code=%d body=%s", delRuleRec.Code, delRuleRec.Body.String())
	}
	if _, err := models.GetDirectoryUploadRuleByID(rule3.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("删除规则后仍存在：err=%v", err)
	}
}

func TestStage3BBootstrapCrossLayerHooksAndTrustedOrigins(t *testing.T) {
	env := setupStage3BWiringEnv(t)
	registerCrossLayerHooks()

	// 1. 验证账号变更回调自动失效 playback.DefaultDirectLinkService 缓存。
	if err := db.Db.Model(&models.Settings{}).Where("id > 0").Update("url_validity_check_enabled", 0).Error; err != nil {
		t.Fatal(err)
	}
	configsettings.LoadSettings()
	cacheKey := fmt.Sprintf("115url:hook-pick, mode=direct, ua=HookPlayer")
	db.Cache.Set(cacheKey, []byte("https://cdn.115cdn.net/cached.mkv?t=4102444800"), 3600)
	firstLink, err := playback.DefaultDirectLinkService.Resolve(context.Background(), playback.DirectLinkRequest{
		SourceType:  models.SourceType115,
		AccountID:   env.account.ID,
		FileKey:     "hook-pick",
		UserAgent:   "HookPlayer",
		ForceDirect: true,
	})
	if err != nil || !firstLink.FromCache {
		t.Fatalf("预期命中初始直链缓存：link=%+v err=%v", firstLink, err)
	}
	// 1b. 验证 bootstrap 仅注册按来源精准过滤的账号变更回调，刷新 115 账号不得误撤销外部 http 预加载作业。
	origPreloader := playback.DefaultPreloader
	testPreloader := playback.NewMediaPreloadEngine(playback.MediaPreloadEngineConfig{Workers: 2})
	testPreloader.Apply(true, 1)
	testPreloader.Start(t.Context())
	playback.DefaultPreloader = testPreloader
	t.Cleanup(func() {
		testPreloader.Stop()
		playback.DefaultPreloader = origPreloader
	})

	httpJobEntered := make(chan *playback.PreloadTask, 1)
	httpJobRelease := make(chan struct{})
	defer close(httpJobRelease)
	if !testPreloader.Submit(playback.PreloadCandidate{
		Key:     "ext-http-job",
		Scope:   "scope-ext-http",
		Kind:    playback.PreloadNext,
		Account: playback.PreloadAccount{Provider: "http", AccountID: 0, UserID: "third.example:443"},
		Run: func(ctx context.Context, task *playback.PreloadTask) playback.PreloadResult {
			httpJobEntered <- task
			select {
			case <-httpJobRelease:
			case <-ctx.Done():
			}
			return playback.PreloadResult{Outcome: playback.PreloadSkipped}
		},
	}) {
		t.Fatal("外部 HTTP 预加载作业未接纳")
	}
	httpTask := <-httpJobEntered

	// 触发账号凭据变更事件 -> 必须清理 DefaultDirectLinkService 内存缓存与共享缓存，且不得误杀外部 HTTP 预加载作业。
	if !env.account.UpdateToken("rotated-token", "rotated-refresh", 7200) {
		t.Fatal("更新账号 Token 失败")
	}
	if len(db.Cache.Get(cacheKey)) != 0 {
		t.Fatal("账号变更回调未清除共享直链缓存")
	}
	if !httpTask.Valid() {
		t.Fatal("115 账号刷新不应误撤销 Provider=http、AccountID=0 的外部预加载作业")
	}

	// 2. 验证纯上传删源回调已通过 bootstrap 挂接。
	monitorDir := t.TempDir()
	srcFile := filepath.Join(monitorDir, "pure-upload.mkv")
	if err := os.WriteFile(srcFile, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(srcFile)
	if err != nil {
		t.Fatal(err)
	}
	rule := &models.DirectoryUploadRule{
		AccountId:                env.account.ID,
		SourceType:               models.SourceType115,
		Enabled:                  true,
		MonitorPath:              monitorDir,
		RemoteRootPath:           "/Pure",
		RemoteRootId:             "cid-pure",
		StrmEnabled:              false,
		DeleteSourceAfterSuccess: true,
	}
	if err := models.CreateDirectoryUploadRule(rule); err != nil {
		t.Fatal(err)
	}
	task := &models.DbUploadTask{
		Source:                models.UploadSourceDirectoryMonitor,
		SourceType:            models.SourceType115,
		DirectoryUploadRuleId: models.UintPtr(rule.ID),
		AccountId:             env.account.ID,
		LocalFullPath:         srcFile,
		SourceFingerprint:     models.BuildDirectoryUploadSourceFingerprint(fi.Size(), fi.ModTime().UnixNano()),
		FileSize:              fi.Size(),
		LocalMtime:            fi.ModTime().UnixMilli(),
		LocalMtimeNs:          fi.ModTime().UnixNano(),
		Status:                models.UploadStatusCompleted,
		UploadResult:          models.UploadResultRapidUpload,
		RemoteFileId:          "remote-fid-1",
		SourceCleanupStatus:   models.UploadSourceCleanupStatusPending,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	handled, err := models.InvokeDirectoryUploadPureUploadCleanupHook(task.ID)
	if !handled || err != nil {
		t.Fatalf("纯上传源文件清理回调执行失败：handled=%v err=%v", handled, err)
	}
	if _, err := os.Stat(srcFile); !os.IsNotExist(err) {
		t.Fatalf("纯上传完成后源文件应已删除，stat err=%v", err)
	}

	// 3. 验证 trustedInternalOrigin 独立于预加载开关工作，合并 SyncPath 自定义子路径前缀，且防止慢查询覆盖新来源。
	appInst := &App{}
	helpers.GlobalConfig.HttpHost = "0.0.0.0:12333"
	if err := db.Db.Model(env.syncPath).Update("strm_base_url", "https://nas.example.com/qms").Error; err != nil {
		t.Fatal(err)
	}
	appInst.refreshPreloadOrigins(t.Context())

	syncURL, _ := url.Parse("http://qms.local:12333/115/newurl?pickcode=abc")
	customSubpathURL, _ := url.Parse("https://nas.example.com/qms/115/url/movie.mkv?pickcode=abc&userid=u1")
	loopbackURL, _ := url.Parse("http://127.0.0.1:12333/openlist/url?account_id=1&path=/a.mkv")
	ephemeralURL, _ := url.Parse("http://127.0.0.1:54321/115/newurl?pickcode=abc")
	externalURL, _ := url.Parse("https://third-party.example/video.mkv")
	if _, ok := appInst.trustedInternalOrigin(syncURL); !ok {
		t.Fatal("全局 StrmBaseURL 应被识别为可信内部来源")
	}
	subPrefixes, subOK := appInst.trustedInternalOrigin(customSubpathURL)
	if !subOK || !slices.Contains(subPrefixes, "/qms") {
		t.Fatalf("SyncPath 自定义子路径 StrmBaseUrl 应返回前缀 /qms：prefixes=%v ok=%v", subPrefixes, subOK)
	}
	if _, ok := appInst.trustedInternalOrigin(loopbackURL); !ok {
		t.Fatal("配置 HttpHost 端口的回环地址应被识别为可信内部来源")
	}
	if _, ok := appInst.trustedInternalOrigin(ephemeralURL); ok {
		t.Fatal("未配置的临时本地端口不应被误判为可信内部来源")
	}
	if _, ok := appInst.trustedInternalOrigin(externalURL); ok {
		t.Fatal("第三方域名不应被误判为可信内部来源")
	}

	// 验证较慢的 DB 刷新完成后不得覆盖更新后的 internalOrigins。
	slowEntered, slowRelease := make(chan struct{}), make(chan struct{})
	var slowOnce atomic.Bool
	if err := db.Db.Callback().Query().After("gorm:query").Register("test:stage3b_slow_internal_origins", func(tx *gorm.DB) {
		if tx.Statement.Table == "sync_paths" && slowOnce.CompareAndSwap(false, true) {
			close(slowEntered)
			<-slowRelease
		}
	}); err != nil {
		t.Fatal(err)
	}
	slowDone := make(chan struct{})
	go func() {
		defer close(slowDone)
		appInst.refreshPreloadOrigins(t.Context())
	}()
	<-slowEntered
	if err := db.Db.Model(env.syncPath).Update("strm_base_url", "https://newer.example.com/v2").Error; err != nil {
		t.Fatal(err)
	}
	appInst.refreshPreloadOrigins(t.Context())
	close(slowRelease)
	<-slowDone
	_ = db.Db.Callback().Query().Remove("test:stage3b_slow_internal_origins")

	newerURL, _ := url.Parse("https://newer.example.com/v2/115/newurl?pickcode=abc")
	newerPrefixes, newerOK := appInst.trustedInternalOrigin(newerURL)
	if !newerOK || !slices.Contains(newerPrefixes, "/v2") {
		t.Fatalf("最新 SyncPath 来源不应被迟到的慢查询覆盖：prefixes=%v ok=%v", newerPrefixes, newerOK)
	}
	if _, staleOK := appInst.trustedInternalOrigin(customSubpathURL); staleOK {
		t.Fatal("旧 SyncPath 来源在慢查询结束后不应复活")
	}
}

func TestStage3BStrmDefaultsNotifiesDirectoryUploadExtensionsChanged(t *testing.T) {
	env := setupStage3BWiringEnv(t)

	monitorDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(monitorDir, "disc.iso"), []byte("iso-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	rule := &models.DirectoryUploadRule{
		AccountId:                env.account.ID,
		SourceType:               models.SourceType115,
		Enabled:                  true,
		MonitorPath:              monitorDir,
		RemoteRootPath:           "/ISO",
		RemoteRootId:             "cid-iso",
		WatchMode:                models.DirectoryUploadWatchModePolling,
		StartupScanEnabled:       false,
		StrmEnabled:              false,
		ProcessedCacheTTLSeconds: 600,
	}
	if err := models.CreateDirectoryUploadRule(rule); err != nil {
		t.Fatal(err)
	}
	directoryupload.InitDirectoryUploadService()

	// 初始全局扩展名不含 .iso，扫描应接受 0 个文件。
	beforeAccepted, err := directoryupload.TriggerRuleScan(context.Background(), rule.ID)
	if err != nil {
		t.Fatalf("初始扫描失败：%v", err)
	}
	if beforeAccepted != 0 {
		t.Fatalf("扩展名未包含 .iso 时应接受 0 个文件，实际 %d", beforeAccepted)
	}

	// 通过 POST /api/setting/strm-defaults 新增 .iso -> 应立即通知目录监控刷新运行态扩展名。
	updateRec := env.doJSON(t, http.MethodPost, "/api/setting/strm-defaults", map[string]any{
		"strm_base_url":        "http://qms.local:12333",
		"cron":                 "0 0 * * *",
		"min_video_size_bytes": 0,
		"video_ext_arr":        []string{".mkv", ".mp4", ".iso"},
		"meta_ext_arr":         []string{".nfo", ".srt"},
		"upload_meta":          0,
		"download_meta":        0,
		"delete_dir":           0,
		"add_path":             1,
		"check_meta_mtime":     0,
		"local_proxy":          0,
	}, "session", nil)
	if updateRec.Code != http.StatusOK {
		t.Fatalf("保存 strm-defaults 失败：code=%d body=%s", updateRec.Code, updateRec.Body.String())
	}

	afterAccepted, err := directoryupload.TriggerRuleScan(context.Background(), rule.ID)
	if err != nil {
		t.Fatalf("更新扩展名后扫描失败：%v", err)
	}
	if afterAccepted != 1 {
		t.Fatalf("更新全局 video_ext_arr 后目录监控未即时刷新扩展名：accepted=%d，期望 1", afterAccepted)
	}
}

func TestStage3BDualTrackLibraryListingPersistsLocationsJSON(t *testing.T) {
	env := setupStage3BWiringEnv(t)

	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		t.Run(string(kind), func(t *testing.T) {
			libID := "201"
			mediaPath := "/emby/Library/MediaFolders"
			virtualPath := "/emby/Library/VirtualFolders"
			pingBody := "Emby Server"
			endpoint := "/api/emby/libraries"
			if kind == models.MediaServerJellyfin {
				libID = "22222222222222222222222222222222"
				mediaPath = "/Library/MediaFolders"
				virtualPath = "/Library/VirtualFolders"
				pingBody = `"Jellyfin Server"`
				endpoint = "/api/jellyfin/libraries"
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/System/Ping":
					_, _ = fmt.Fprint(w, pingBody)
				case mediaPath:
					_, _ = fmt.Fprintf(w, `{"Items":[{"Id":%q,"Name":"Shows","CollectionType":"tvshows"}]}`, libID)
				case virtualPath:
					_, _ = fmt.Fprintf(w, `[{"ItemId":%q,"Name":"Shows","Locations":["/data/strm/shows","/data/strm/anime"]}]`, libID)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			if err := db.Db.Create(&models.MediaServerConfig{
				MediaServerType: kind,
				Enabled:         true,
				ServerURL:       srv.URL,
				APIKey:          "test-api-key",
			}).Error; err != nil {
				t.Fatal(err)
			}

			rec := env.doJSON(t, http.MethodGet, endpoint, nil, "apikey", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s 失败：code=%d body=%s", endpoint, rec.Code, rec.Body.String())
			}
			var resp httpapi.APIResponse[[]models.EmbyLibrary]
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if len(resp.Data) != 1 {
				t.Fatalf("期望返回 1 个媒体库，实际 %d", len(resp.Data))
			}
			gotLocs := resp.Data[0].GetLocations()
			if len(gotLocs) != 2 || gotLocs[0] != "/data/strm/shows" || gotLocs[1] != "/data/strm/anime" {
				t.Fatalf("响应缺少 locations_json：got=%v raw=%q", gotLocs, resp.Data[0].LocationsJSON)
			}

			// 校验数据库已真实落库 locations_json。
			var stored models.EmbyLibrary
			if err := db.Db.Where("media_server_type = ? AND library_id = ?", kind, libID).First(&stored).Error; err != nil {
				t.Fatal(err)
			}
			dbLocs := stored.GetLocations()
			if len(dbLocs) != 2 || dbLocs[0] != "/data/strm/shows" || dbLocs[1] != "/data/strm/anime" {
				t.Fatalf("数据库未持久化 locations_json：got=%v raw=%q", dbLocs, stored.LocationsJSON)
			}
		})
	}
}
