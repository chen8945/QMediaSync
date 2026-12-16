package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/scheduler/directoryops"
	directoryupload "qmediasync/internal/strm/upload"
)

func setupDirectoryUploadControllerTest(t *testing.T) (*gin.Engine, *models.SyncPath) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	setupControllerTestDB(
		t,
		&models.Account{},
		&models.SyncPath{},
		&models.DirectoryUploadRule{},
		&models.DirectoryUploadProcessedFile{},
	)
	oldSettings := configsettings.SettingsGlobal
	t.Cleanup(func() { configsettings.SettingsGlobal = oldSettings })
	configsettings.SettingsGlobal = &models.Settings{
		SettingStrm: models.SettingStrm{
			VideoExtArr:       []string{".mkv", ".mp4"},
			MetaExtArr:        []string{".nfo"},
			MinVideoSizeBytes: 0,
		},
	}
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	syncPath := &models.SyncPath{
		SourceType:             models.SourceType115,
		AccountId:              account.ID,
		BaseCid:                "root",
		LocalPath:              filepath.Join(t.TempDir(), "strm"),
		RemotePath:             "/remote",
		DirectoryUploadEnabled: true,
		SyncPathStrm:           models.SyncPathStrm{VideoExtArr: []string{".mkv", ".mp4"}, MinVideoSizeBytes: 0},
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}

	router := gin.New()
	router.GET("/api/directory-uploads", ListDirectoryUploads)
	router.POST("/sync-paths/:sync_path_id/scan", ScanDirectoryUploadSyncPathRules)
	return router, syncPath
}

func TestListDirectoryUploadRulesReturnsIgnorePatterns(t *testing.T) {
	router, syncPath := setupDirectoryUploadControllerTest(t)
	rule := &models.DirectoryUploadRule{
		SyncPathId:               models.UintPtr(syncPath.ID),
		AccountId:                syncPath.AccountId,
		Enabled:                  true,
		MonitorPath:              t.TempDir(),
		RemoteRootPath:           "/remote/uploads",
		RemoteRootId:             "remote-root",
		Recursive:                true,
		WatchMode:                models.DirectoryUploadWatchModeAuto,
		StartupScanEnabled:       true,
		ProcessedCacheTTLSeconds: 600,
		IgnorePatternsStr:        `["**/sample/**","*.tmp"]`,
		OverwriteMode:            models.DirectoryUploadOverwriteSkipSame,
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatalf("创建目录上传规则失败: %v", err)
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/directory-uploads?sync_path_id=%d", syncPath.ID), nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("查询规则响应状态异常: code=%d body=%s", w.Code, w.Body.String())
	}

	var response struct {
		Status int `json:"status"`
		Data   struct {
			Items []struct {
				IgnorePatterns []string `json:"ignore_patterns"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("解析规则列表响应失败: %v, body=%s", err, w.Body.String())
	}
	if response.Status != http.StatusOK || len(response.Data.Items) != 1 {
		t.Fatalf("规则列表响应 = %+v，期望返回 1 条成功数据", response)
	}
	want := []string{"**/sample/**", "*.tmp"}
	if !reflect.DeepEqual(response.Data.Items[0].IgnorePatterns, want) {
		t.Fatalf("ignore_patterns=%v，期望 %v", response.Data.Items[0].IgnorePatterns, want)
	}
}

func TestScanDirectoryUploadSyncPathRuleReturnsAcceptedCount(t *testing.T) {
	router, syncPath := setupDirectoryUploadControllerTest(t)
	monitorPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(monitorPath, "movie.mkv"), []byte("movie"), 0o644); err != nil {
		t.Fatalf("写入测试视频失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(monitorPath, "ignore.tmp"), []byte("tmp"), 0o644); err != nil {
		t.Fatalf("写入测试临时文件失败: %v", err)
	}
	if err := db.Db.Create(&models.DirectoryUploadRule{
		SyncPathId:               models.UintPtr(syncPath.ID),
		AccountId:                syncPath.AccountId,
		Enabled:                  true,
		MonitorPath:              monitorPath,
		RemoteRootPath:           "/remote",
		RemoteRootId:             "remote-root",
		Recursive:                true,
		WatchMode:                models.DirectoryUploadWatchModePolling,
		ProcessedCacheTTLSeconds: 600,
	}).Error; err != nil {
		t.Fatalf("创建目录上传规则失败: %v", err)
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/sync-paths/%d/scan", syncPath.ID), nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"accepted":1`) {
		t.Fatalf("扫描响应异常: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestScanDirectoryUploadSyncPathRulesScansAllEnabledRules(t *testing.T) {
	router, syncPath := setupDirectoryUploadControllerTest(t)
	monitorOne := t.TempDir()
	monitorTwo := t.TempDir()
	monitorDisabled := t.TempDir()
	if err := os.WriteFile(filepath.Join(monitorOne, "movie-one.mkv"), []byte("movie"), 0o644); err != nil {
		t.Fatalf("写入第一个测试视频失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(monitorTwo, "movie-two.mkv"), []byte("movie"), 0o644); err != nil {
		t.Fatalf("写入第二个测试视频失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(monitorDisabled, "disabled.mkv"), []byte("movie"), 0o644); err != nil {
		t.Fatalf("写入停用规则测试视频失败: %v", err)
	}
	rules := []*models.DirectoryUploadRule{
		{
			SyncPathId:               models.UintPtr(syncPath.ID),
			AccountId:                syncPath.AccountId,
			Enabled:                  true,
			MonitorPath:              monitorOne,
			RemoteRootPath:           "/remote/one",
			RemoteRootId:             "remote-one",
			Recursive:                true,
			WatchMode:                models.DirectoryUploadWatchModePolling,
			ProcessedCacheTTLSeconds: 600,
		},
		{
			SyncPathId:               models.UintPtr(syncPath.ID),
			AccountId:                syncPath.AccountId,
			Enabled:                  true,
			MonitorPath:              monitorTwo,
			RemoteRootPath:           "/remote/two",
			RemoteRootId:             "remote-two",
			Recursive:                true,
			WatchMode:                models.DirectoryUploadWatchModePolling,
			ProcessedCacheTTLSeconds: 600,
		},
		{
			SyncPathId:               models.UintPtr(syncPath.ID),
			AccountId:                syncPath.AccountId,
			Enabled:                  false,
			MonitorPath:              monitorDisabled,
			RemoteRootPath:           "/remote/disabled",
			RemoteRootId:             "remote-disabled",
			Recursive:                true,
			WatchMode:                models.DirectoryUploadWatchModePolling,
			ProcessedCacheTTLSeconds: 600,
		},
	}
	if err := db.Db.Create(&rules).Error; err != nil {
		t.Fatalf("创建目录上传规则失败: %v", err)
	}
	if err := db.Db.Model(rules[2]).Update("enabled", false).Error; err != nil {
		t.Fatalf("停用第三条目录上传规则失败: %v", err)
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/sync-paths/%d/scan", syncPath.ID), nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("批量扫描状态异常: code=%d body=%s", w.Code, w.Body.String())
	}

	var response struct {
		Status int `json:"status"`
		Data   struct {
			Accepted int `json:"accepted"`
			Items    []struct {
				RuleID   uint `json:"rule_id"`
				Accepted int  `json:"accepted"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("解析批量扫描响应失败: %v, body=%s", err, w.Body.String())
	}
	if response.Status != http.StatusOK || response.Data.Accepted != 2 || len(response.Data.Items) != 2 {
		t.Fatalf("批量扫描响应 = %+v，期望只扫描 2 条启用规则并加入 2 个候选文件", response)
	}
}

func TestScanDirectoryUploadSyncPathRulesUsesRequestContext(t *testing.T) {
	router, syncPath := setupDirectoryUploadControllerTest(t)
	monitorPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(monitorPath, "movie.mkv"), []byte("movie"), 0o644); err != nil {
		t.Fatalf("写入测试视频失败: %v", err)
	}
	if err := db.Db.Create(&models.DirectoryUploadRule{
		SyncPathId:               models.UintPtr(syncPath.ID),
		AccountId:                syncPath.AccountId,
		Enabled:                  true,
		MonitorPath:              monitorPath,
		RemoteRootPath:           "/remote",
		RemoteRootId:             "remote-root",
		Recursive:                true,
		WatchMode:                models.DirectoryUploadWatchModePolling,
		ProcessedCacheTTLSeconds: 600,
	}).Error; err != nil {
		t.Fatalf("创建目录上传规则失败: %v", err)
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/sync-paths/%d/scan", syncPath.ID), nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	req = req.WithContext(ctx)

	router.ServeHTTP(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("取消请求扫描 HTTP 状态异常: code=%d body=%s", w.Code, w.Body.String())
	}
	var response struct {
		Status int `json:"status"`
		Data   struct {
			Accepted int `json:"accepted"`
		} `json:"data"`
		ErrorCode string `json:"error_code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("解析取消请求扫描响应失败: %v, body=%s", err, w.Body.String())
	}
	if response.Status != http.StatusInternalServerError || response.Data.Accepted != 0 || response.ErrorCode != "INTERNAL_ERROR" {
		t.Fatalf("取消请求扫描响应 = %+v，期望使用请求 context 且未受理扫描", response)
	}
}

func TestDirectoryUploadRuntimeStatusReturnsItems(t *testing.T) {
	router, syncPath := setupDirectoryUploadControllerTest(t)
	directoryupload.StopDirectoryUploadService()
	t.Cleanup(directoryupload.StopDirectoryUploadService)

	monitorPath := t.TempDir()
	rule := &models.DirectoryUploadRule{
		SyncPathId:               models.UintPtr(syncPath.ID),
		AccountId:                syncPath.AccountId,
		Enabled:                  true,
		MonitorPath:              monitorPath,
		RemoteRootPath:           "/remote",
		RemoteRootId:             "remote-root",
		Recursive:                true,
		WatchMode:                models.DirectoryUploadWatchModePolling,
		StartupScanEnabled:       false,
		ProcessedCacheTTLSeconds: 600,
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatalf("创建目录上传规则失败: %v", err)
	}
	directoryupload.InitDirectoryUploadService()

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/directory-uploads?sync_path_id=%d", syncPath.ID), nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("运行状态响应状态异常: code=%d body=%s", w.Code, w.Body.String())
	}

	var response struct {
		Status int `json:"status"`
		Data   struct {
			Items []struct {
				RuntimeStatus *struct {
					RuleID         uint   `json:"rule_id"`
					ConfiguredMode string `json:"configured_mode"`
					ActualMode     string `json:"actual_mode"`
					PendingCount   int    `json:"pending_count"`
				} `json:"runtime_status"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("解析运行状态响应失败: %v, body=%s", err, w.Body.String())
	}
	if response.Status != http.StatusOK || len(response.Data.Items) != 1 || response.Data.Items[0].RuntimeStatus == nil {
		t.Fatalf("运行状态响应 = %+v，期望返回 1 条包含 runtime_status 的成功数据", response)
	}
	item := response.Data.Items[0].RuntimeStatus
	if item.RuleID != rule.ID ||
		item.ConfiguredMode != string(models.DirectoryUploadWatchModePolling) ||
		item.ActualMode != "polling" ||
		item.PendingCount != 0 {
		t.Fatalf("运行状态 item=%+v，期望 polling 规则状态", item)
	}
}

func TestScanDirectoryUploadSyncPathRulesRejectsDisabledRules(t *testing.T) {
	router, syncPath := setupDirectoryUploadControllerTest(t)
	monitorPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(monitorPath, "movie.mkv"), []byte("movie"), 0o644); err != nil {
		t.Fatalf("写入测试视频失败: %v", err)
	}
	rule := &models.DirectoryUploadRule{
		SyncPathId:               models.UintPtr(syncPath.ID),
		AccountId:                syncPath.AccountId,
		Enabled:                  true,
		MonitorPath:              monitorPath,
		RemoteRootPath:           "/remote",
		RemoteRootId:             "remote-root",
		Recursive:                true,
		WatchMode:                models.DirectoryUploadWatchModePolling,
		ProcessedCacheTTLSeconds: 600,
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatalf("创建目录上传规则失败: %v", err)
	}
	rule.Enabled = false
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("停用目录上传规则失败: %v", err)
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/sync-paths/%d/scan", syncPath.ID), nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), `"error_code":"DIRECTORY_UPLOAD_DISABLED"`) {
		t.Fatalf("停用规则扫描响应异常: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestDirectoryUploadControllerRejectsInvalidID(t *testing.T) {
	router, _ := setupDirectoryUploadControllerTest(t)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/sync-paths/abc/scan", nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 ID 状态码 = %d，期望 %d", w.Code, http.StatusBadRequest)
	}
}

func TestScanDirectoryUploadSyncPathRulesWithMissingSyncPath(t *testing.T) {
	router, _ := setupDirectoryUploadControllerTest(t)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/sync-paths/999/scan", nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("缺失同步目录状态码 = %d，期望 %d", w.Code, http.StatusNotFound)
	}
}

func TestDirectoryUploadRuleScanIgnoresFutureMtime(t *testing.T) {
	router, syncPath := setupDirectoryUploadControllerTest(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "future.mkv")
	if err := os.WriteFile(filePath, []byte("movie"), 0o644); err != nil {
		t.Fatalf("写入测试视频失败: %v", err)
	}
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(filePath, future, future); err != nil {
		t.Fatalf("设置测试视频 mtime 失败: %v", err)
	}
	if err := db.Db.Create(&models.DirectoryUploadRule{
		SyncPathId:               models.UintPtr(syncPath.ID),
		AccountId:                syncPath.AccountId,
		Enabled:                  true,
		MonitorPath:              monitorPath,
		RemoteRootPath:           "/remote",
		RemoteRootId:             "remote-root",
		Recursive:                true,
		WatchMode:                models.DirectoryUploadWatchModePolling,
		ProcessedCacheTTLSeconds: 600,
	}).Error; err != nil {
		t.Fatalf("创建目录上传规则失败: %v", err)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/sync-paths/%d/scan", syncPath.ID), nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"accepted":1`) {
		t.Fatalf("扫描响应异常: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestScanDirectoryUploadRulesPreservesPartialAcceptance(t *testing.T) {
	router, syncPath := setupDirectoryUploadControllerTest(t)
	monitorPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(monitorPath, "movie.mkv"), []byte("movie"), 0o644); err != nil {
		t.Fatal(err)
	}
	rules := []models.DirectoryUploadRule{
		{SyncPathId: models.UintPtr(syncPath.ID), AccountId: syncPath.AccountId, Enabled: true, MonitorPath: monitorPath, RemoteRootPath: "/remote", RemoteRootId: "root", Recursive: true, WatchMode: models.DirectoryUploadWatchModePolling, ProcessedCacheTTLSeconds: 600},
		{SyncPathId: models.UintPtr(syncPath.ID), AccountId: syncPath.AccountId, Enabled: true, MonitorPath: filepath.Join(t.TempDir(), "missing"), RemoteRootPath: "/remote", RemoteRootId: "root", Recursive: true, WatchMode: models.DirectoryUploadWatchModePolling, ProcessedCacheTTLSeconds: 600},
	}
	for i := range rules {
		if err := db.Db.Create(&rules[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/sync-paths/%d/scan", syncPath.ID), nil))
	var response httpapi.APIResponse[struct {
		Accepted int                     `json:"accepted"`
		Items    []directoryops.ScanItem `json:"items"`
	}]
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusInternalServerError || response.ErrorCode != "DIRECTORY_SCAN_FAILED" || response.Data.Accepted != 1 || len(response.Data.Items) != 2 || response.Instance == "" {
		t.Fatalf("partial scan result lost: HTTP=%d body=%s", w.Code, w.Body.String())
	}
	var accepted, rejected int
	for _, item := range response.Data.Items {
		accepted += item.Accepted
		if item.Error != "" {
			rejected++
		}
	}
	if accepted != 1 || rejected != 1 {
		t.Fatalf("partial scan items: %+v", response.Data.Items)
	}
	if strings.Contains(w.Body.String(), rules[1].MonitorPath) {
		t.Fatalf("internal file error leaked: %s", w.Body.String())
	}
}

func TestDirectoryUploadScanDoesNotMisclassifyDatabaseFailure(t *testing.T) {
	router, syncPath := setupDirectoryUploadControllerTest(t)
	if err := db.Db.Migrator().DropTable(&models.SyncPath{}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/sync-paths/%d/scan", syncPath.ID), nil))
	var response httpapi.APIResponse[any]
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusInternalServerError || response.ErrorCode != "INTERNAL_ERROR" || response.Data != nil {
		t.Fatalf("database failure was treated as missing path: HTTP=%d body=%s", w.Code, w.Body.String())
	}
}

func TestIndependentDirectoryUploadCRUDBindUnbindAndScan(t *testing.T) {
	_, syncPath := setupDirectoryUploadControllerTest(t)
	router := gin.New()
	router.GET("/api/directory-uploads", ListDirectoryUploads)
	router.GET("/api/directory-uploads/:id", GetDirectoryUpload)
	router.POST("/api/directory-uploads", CreateDirectoryUpload)
	router.PUT("/api/directory-uploads/:id", UpdateDirectoryUpload)
	router.DELETE("/api/directory-uploads/:id", DeleteDirectoryUpload)
	router.POST("/api/directory-uploads/:id/bind", BindDirectoryUpload)
	router.POST("/api/directory-uploads/:id/unbind", UnbindDirectoryUpload)
	router.POST("/api/directory-uploads/:id/scan", ScanDirectoryUploadRule)

	monitorDir := t.TempDir()
	strmDir := filepath.Join(t.TempDir(), "out")
	if err := os.WriteFile(filepath.Join(monitorDir, "clip.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 创建独立未绑定规则。
	createBody := fmt.Sprintf(`{"name":"独立规则","source_type":"115","account_id":%d,"monitor_path":%q,"remote_root_path":"/remote/independent","remote_root_id":"cid-ind","local_strm_path":%q,"watch_mode":"polling"}`, syncPath.AccountId, monitorDir, strmDir)
	createRec := httptest.NewRecorder()
	createReq := httptest.NewRequest(http.MethodPost, "/api/directory-uploads", strings.NewReader(createBody))
	createReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("创建独立规则失败：code=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var created httpapi.APIResponse[models.DirectoryUploadRule]
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Data.ID == 0 || created.Data.SyncPathId != nil {
		t.Fatalf("期望创建未绑定规则：%+v", created.Data)
	}

	// 过滤查询 unbound=true 与单条详情。
	listRec := httptest.NewRecorder()
	router.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/directory-uploads?unbound=true&source_type=115", nil))
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), `"total":1`) {
		t.Fatalf("过滤未绑定规则失败：code=%d body=%s", listRec.Code, listRec.Body.String())
	}
	detailRec := httptest.NewRecorder()
	router.ServeHTTP(detailRec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/directory-uploads/%d", created.Data.ID), nil))
	if detailRec.Code != http.StatusOK {
		t.Fatalf("查询单条规则详情失败：code=%d body=%s", detailRec.Code, detailRec.Body.String())
	}

	// 绑定同步目录并触发单规则扫描。
	bindRec := httptest.NewRecorder()
	bindReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/directory-uploads/%d/bind", created.Data.ID), strings.NewReader(fmt.Sprintf(`{"sync_path_id":%d}`, syncPath.ID)))
	bindReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(bindRec, bindReq)
	if bindRec.Code != http.StatusOK {
		t.Fatalf("绑定失败：code=%d body=%s", bindRec.Code, bindRec.Body.String())
	}
	scanRec := httptest.NewRecorder()
	router.ServeHTTP(scanRec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/directory-uploads/%d/scan", created.Data.ID), nil))
	if scanRec.Code != http.StatusOK || !strings.Contains(scanRec.Body.String(), `"accepted":1`) {
		t.Fatalf("单规则扫描失败：code=%d body=%s", scanRec.Code, scanRec.Body.String())
	}

	// 解绑并删除规则。
	unbindRec := httptest.NewRecorder()
	router.ServeHTTP(unbindRec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/directory-uploads/%d/unbind", created.Data.ID), nil))
	if unbindRec.Code != http.StatusOK {
		t.Fatalf("解绑失败：code=%d body=%s", unbindRec.Code, unbindRec.Body.String())
	}
	delRec := httptest.NewRecorder()
	router.ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/directory-uploads/%d", created.Data.ID), nil))
	if delRec.Code != http.StatusOK {
		t.Fatalf("删除规则失败：code=%d body=%s", delRec.Code, delRec.Body.String())
	}
	missingRec := httptest.NewRecorder()
	router.ServeHTTP(missingRec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/directory-uploads/%d", created.Data.ID), nil))
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("删除后查询应返回 404，实际 %d", missingRec.Code)
	}
}

func TestDirectoryUploadValidationAndExplicitFalseBooleans(t *testing.T) {
	_, syncPath := setupDirectoryUploadControllerTest(t)
	router := gin.New()
	router.POST("/api/directory-uploads", CreateDirectoryUpload)
	router.PUT("/api/directory-uploads/:id", UpdateDirectoryUpload)
	router.POST("/api/directory-uploads/:id/bind", BindDirectoryUpload)

	sendJSON := func(method string, target string, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. 显式 false 布尔值（strm_enabled、enabled、recursive、refresh_media_servers）创建与更新均完整保留。
	monitorFalse := t.TempDir()
	createFalseBody := fmt.Sprintf(`{
		"name":"显式false规则",
		"source_type":"115",
		"account_id":%d,
		"enabled":false,
		"monitor_path":%q,
		"remote_root_path":"/remote/false-rule",
		"remote_root_id":"cid-false",
		"recursive":false,
		"strm_enabled":false,
		"refresh_media_servers":false,
		"watch_mode":"polling"
	}`, syncPath.AccountId, monitorFalse)
	createRec := sendJSON(http.MethodPost, "/api/directory-uploads", createFalseBody)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("创建显式 false 规则失败：code=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var createdResp httpapi.APIResponse[models.DirectoryUploadRule]
	if err := json.Unmarshal(createRec.Body.Bytes(), &createdResp); err != nil {
		t.Fatal(err)
	}
	reloaded, err := models.GetDirectoryUploadRuleByID(createdResp.Data.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Enabled || reloaded.Recursive || reloaded.StrmEnabled || reloaded.RefreshMediaServers {
		t.Fatalf("显式 false 布尔值未正确落库：enabled=%v recursive=%v strm_enabled=%v refresh_media_servers=%v",
			reloaded.Enabled, reloaded.Recursive, reloaded.StrmEnabled, reloaded.RefreshMediaServers)
	}

	// 更新为 true 再显式改回 false，并验证 created_at 不被置零。
	if err := db.Db.Model(reloaded).UpdateColumn("created_at", int64(1700005678000)).Error; err != nil {
		t.Fatal(err)
	}
	updateFalseBody := fmt.Sprintf(`{
		"name":"显式false规则-更新",
		"source_type":"115",
		"account_id":%d,
		"enabled":false,
		"monitor_path":%q,
		"remote_root_path":"/remote/false-rule",
		"remote_root_id":"cid-false",
		"recursive":false,
		"strm_enabled":false,
		"refresh_media_servers":false,
		"watch_mode":"polling"
	}`, syncPath.AccountId, monitorFalse)
	updateRec := sendJSON(http.MethodPut, fmt.Sprintf("/api/directory-uploads/%d", reloaded.ID), updateFalseBody)
	if updateRec.Code != http.StatusOK {
		t.Fatalf("更新显式 false 规则失败：code=%d body=%s", updateRec.Code, updateRec.Body.String())
	}
	reloadedAfterUpdate, err := models.GetDirectoryUploadRuleByID(reloaded.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloadedAfterUpdate.Enabled || reloadedAfterUpdate.Recursive || reloadedAfterUpdate.StrmEnabled || reloadedAfterUpdate.RefreshMediaServers {
		t.Fatalf("更新后显式 false 布尔值被覆盖：%+v", reloadedAfterUpdate)
	}
	if reloadedAfterUpdate.CreatedAt != 1700005678000 {
		t.Fatalf("更新后 created_at=%d，期望保留 1700005678000", reloadedAfterUpdate.CreatedAt)
	}

	// 2. 缺失 sync_path_id 必须返回 404（而非 500）。
	missingSyncPathBody := fmt.Sprintf(`{
		"sync_path_id":999999,
		"source_type":"115",
		"account_id":%d,
		"monitor_path":%q,
		"remote_root_path":"/remote/missing-sp",
		"remote_root_id":"cid-missing-sp"
	}`, syncPath.AccountId, t.TempDir())
	missingRec := sendJSON(http.MethodPost, "/api/directory-uploads", missingSyncPathBody)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("缺失 sync_path_id 应返回 404，实际 code=%d body=%s", missingRec.Code, missingRec.Body.String())
	}

	// 3. 递归监控目录内包含 local_strm_path（独立规则与绑定规则）必须返回 400 + 清晰中文文案（而非 500）。
	recursiveWatch := t.TempDir()
	nestedStrm := filepath.Join(recursiveWatch, "strm-nested")
	standaloneNestedBody := fmt.Sprintf(`{
		"source_type":"115",
		"account_id":%d,
		"enabled":true,
		"monitor_path":%q,
		"remote_root_path":"/remote/nested",
		"remote_root_id":"cid-nested",
		"recursive":true,
		"strm_enabled":true,
		"local_strm_path":%q
	}`, syncPath.AccountId, recursiveWatch, nestedStrm)
	nestedRec := sendJSON(http.MethodPost, "/api/directory-uploads", standaloneNestedBody)
	var nestedResp httpapi.APIResponse[any]
	if err := json.Unmarshal(nestedRec.Body.Bytes(), &nestedResp); err != nil {
		t.Fatal(err)
	}
	if nestedRec.Code != http.StatusBadRequest || nestedResp.ErrorCode != "INVALID_REQUEST" || nestedResp.Message != "STRM 本地输出目录不能位于递归监控目录内" {
		t.Fatalf("独立规则递归自触发应返回 400 且文案清晰：code=%d body=%s", nestedRec.Code, nestedRec.Body.String())
	}

	boundNestedWatch := t.TempDir()
	boundNestedSyncPath := &models.SyncPath{
		SourceType: models.SourceType115,
		AccountId:  syncPath.AccountId,
		BaseCid:    "cid-bound-nested",
		LocalPath:  filepath.Join(boundNestedWatch, "strm-out"),
		RemotePath: "/remote",
	}
	if err := db.Db.Create(boundNestedSyncPath).Error; err != nil {
		t.Fatal(err)
	}
	boundNestedBody := fmt.Sprintf(`{
		"sync_path_id":%d,
		"enabled":true,
		"monitor_path":%q,
		"remote_root_path":"/remote/bound-nested",
		"remote_root_id":"cid-bound-nested-up",
		"recursive":true,
		"strm_enabled":true
	}`, boundNestedSyncPath.ID, boundNestedWatch)
	boundNestedRec := sendJSON(http.MethodPost, "/api/directory-uploads", boundNestedBody)
	var boundNestedResp httpapi.APIResponse[any]
	if err := json.Unmarshal(boundNestedRec.Body.Bytes(), &boundNestedResp); err != nil {
		t.Fatal(err)
	}
	if boundNestedRec.Code != http.StatusBadRequest || boundNestedResp.ErrorCode != "INVALID_REQUEST" || boundNestedResp.Message != "STRM 本地输出目录不能位于递归监控目录内" {
		t.Fatalf("绑定规则递归自触发应返回 400 且文案清晰：code=%d body=%s", boundNestedRec.Code, boundNestedRec.Body.String())
	}

	// 4. 跨账号绑定必须返回 400（INVALID_REQUEST）。
	otherAccount := &models.Account{SourceType: models.SourceType115, Name: "115-other"}
	if err := db.Db.Create(otherAccount).Error; err != nil {
		t.Fatal(err)
	}
	otherSyncPath := &models.SyncPath{
		SourceType: models.SourceType115,
		AccountId:  otherAccount.ID,
		BaseCid:    "cid-other-acc",
		LocalPath:  filepath.Join(t.TempDir(), "other-strm"),
		RemotePath: "/remote",
	}
	if err := db.Db.Create(otherSyncPath).Error; err != nil {
		t.Fatal(err)
	}
	crossAccountBindRec := sendJSON(
		http.MethodPost,
		fmt.Sprintf("/api/directory-uploads/%d/bind", reloaded.ID),
		fmt.Sprintf(`{"sync_path_id":%d}`, otherSyncPath.ID),
	)
	var crossBindResp httpapi.APIResponse[any]
	if err := json.Unmarshal(crossAccountBindRec.Body.Bytes(), &crossBindResp); err != nil {
		t.Fatal(err)
	}
	if crossAccountBindRec.Code != http.StatusBadRequest || crossBindResp.ErrorCode != "INVALID_REQUEST" {
		t.Fatalf("跨账号绑定应返回 400 INVALID_REQUEST：code=%d body=%s", crossAccountBindRec.Code, crossAccountBindRec.Body.String())
	}

	// 5. 跨规则监控目录重叠必须返回 400（INVALID_REQUEST）。
	activeWatch := t.TempDir()
	activeRuleBody := fmt.Sprintf(`{
		"source_type":"115",
		"account_id":%d,
		"enabled":true,
		"monitor_path":%q,
		"remote_root_path":"/remote/active-parent",
		"remote_root_id":"cid-active-parent",
		"recursive":true,
		"strm_enabled":false,
		"watch_mode":"polling"
	}`, syncPath.AccountId, activeWatch)
	if rec := sendJSON(http.MethodPost, "/api/directory-uploads", activeRuleBody); rec.Code != http.StatusCreated {
		t.Fatalf("创建父级监控规则失败：code=%d body=%s", rec.Code, rec.Body.String())
	}
	overlapBody := fmt.Sprintf(`{
		"source_type":"115",
		"account_id":%d,
		"enabled":true,
		"monitor_path":%q,
		"remote_root_path":"/remote/active-child",
		"remote_root_id":"cid-active-child",
		"recursive":true,
		"strm_enabled":false,
		"watch_mode":"polling"
	}`, syncPath.AccountId, filepath.Join(activeWatch, "nested-child"))
	overlapRec := sendJSON(http.MethodPost, "/api/directory-uploads", overlapBody)
	var overlapResp httpapi.APIResponse[any]
	if err := json.Unmarshal(overlapRec.Body.Bytes(), &overlapResp); err != nil {
		t.Fatal(err)
	}
	if overlapRec.Code != http.StatusBadRequest || overlapResp.ErrorCode != "INVALID_REQUEST" {
		t.Fatalf("跨规则重叠监控目录应返回 400 INVALID_REQUEST：code=%d body=%s", overlapRec.Code, overlapRec.Body.String())
	}
}

func TestSetDirectoryUploadEnabledPreservesOtherPolicyFieldsAndChecksOverlap(t *testing.T) {
	_, syncPath := setupDirectoryUploadControllerTest(t)
	router := gin.New()
	router.POST("/api/directory-uploads/:id/enabled", SetDirectoryUploadEnabled)

	send := func(ruleID uint, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/directory-uploads/%d/enabled", ruleID), strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	watchA := t.TempDir()
	rule := &models.DirectoryUploadRule{
		AccountId:                syncPath.AccountId,
		SourceType:               models.SourceType115,
		Name:                     "防误覆写规则",
		Enabled:                  false,
		MonitorPath:              watchA,
		RemoteRootPath:           "/remote/policy-safe ",
		RemoteRootId:             "cid-policy-safe",
		Recursive:                true,
		DeleteSourceAfterSuccess: false,
		OverwriteMode:            models.DirectoryUploadOverwriteSkipSame,
		StrmEnabled:              false,
		WatchMode:                models.DirectoryUploadWatchModePolling,
	}
	if err := models.CreateDirectoryUploadRule(rule); err != nil {
		t.Fatal(err)
	}

	// 1. 仅启停规则时只修改 enabled，绝不覆写其他策略字段（如 delete_source_after_success、overwrite_mode、含空格 remote_root_path）。
	enableRec := send(rule.ID, `{"enabled":true}`)
	if enableRec.Code != http.StatusOK {
		t.Fatalf("启用目录监控规则失败：code=%d body=%s", enableRec.Code, enableRec.Body.String())
	}
	var reloaded models.DirectoryUploadRule
	if err := db.Db.First(&reloaded, rule.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !reloaded.Enabled || reloaded.DeleteSourceAfterSuccess || reloaded.OverwriteMode != models.DirectoryUploadOverwriteSkipSame || reloaded.RemoteRootPath != "/remote/policy-safe " {
		t.Fatalf("局部启停不得改写其他策略字段：%+v", reloaded)
	}

	// 2. 启用与已有启用规则监控目录重叠的停用规则必须被拒绝（400 INVALID_REQUEST）。
	overlapRule := &models.DirectoryUploadRule{
		AccountId:      syncPath.AccountId,
		SourceType:     models.SourceType115,
		Name:           "重叠子目录规则",
		Enabled:        false,
		MonitorPath:    filepath.Join(watchA, "child"),
		RemoteRootPath: "/remote/policy-child",
		RemoteRootId:   "cid-policy-child",
		Recursive:      true,
		StrmEnabled:    false,
		WatchMode:      models.DirectoryUploadWatchModePolling,
	}
	if err := models.CreateDirectoryUploadRule(overlapRule); err != nil {
		t.Fatal(err)
	}
	overlapRec := send(overlapRule.ID, `{"enabled":true}`)
	var overlapResp httpapi.APIResponse[any]
	if err := json.Unmarshal(overlapRec.Body.Bytes(), &overlapResp); err != nil {
		t.Fatal(err)
	}
	if overlapRec.Code != http.StatusBadRequest || overlapResp.ErrorCode != "INVALID_REQUEST" {
		t.Fatalf("启用重叠监控目录规则应返回 400 INVALID_REQUEST：code=%d body=%s", overlapRec.Code, overlapRec.Body.String())
	}

	// 3. 缺少 enabled 字段返回 400；不存在的规则返回 404 DIRECTORY_UPLOAD_RULE_NOT_FOUND。
	missingFieldRec := send(rule.ID, `{}`)
	if missingFieldRec.Code != http.StatusBadRequest {
		t.Fatalf("缺少 enabled 应返回 400：code=%d body=%s", missingFieldRec.Code, missingFieldRec.Body.String())
	}
	notFoundRec := send(999999, `{"enabled":false}`)
	var notFoundResp httpapi.APIResponse[any]
	if err := json.Unmarshal(notFoundRec.Body.Bytes(), &notFoundResp); err != nil {
		t.Fatal(err)
	}
	if notFoundRec.Code != http.StatusNotFound || notFoundResp.ErrorCode != "DIRECTORY_UPLOAD_RULE_NOT_FOUND" {
		t.Fatalf("不存在规则应返回 404 DIRECTORY_UPLOAD_RULE_NOT_FOUND：code=%d body=%s", notFoundRec.Code, notFoundRec.Body.String())
	}

	// 4. 关联账号已失效的历史停用规则在启用时被拦截返回 404 RESOURCE_NOT_FOUND，且保持停用状态。
	orphanRule := &models.DirectoryUploadRule{
		AccountId:      999888,
		SourceType:     models.SourceType115,
		Name:           "关联账号失效规则",
		Enabled:        false,
		MonitorPath:    t.TempDir(),
		RemoteRootPath: "/remote/orphan",
		RemoteRootId:   "cid-orphan",
		Recursive:      true,
		StrmEnabled:    false,
		WatchMode:      models.DirectoryUploadWatchModePolling,
	}
	if err := db.Db.Create(orphanRule).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(orphanRule).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	orphanRec := send(orphanRule.ID, `{"enabled":true}`)
	var orphanResp httpapi.APIResponse[any]
	if err := json.Unmarshal(orphanRec.Body.Bytes(), &orphanResp); err != nil {
		t.Fatal(err)
	}
	if orphanRec.Code != http.StatusNotFound || orphanResp.ErrorCode != "RESOURCE_NOT_FOUND" {
		t.Fatalf("启用关联账号失效规则应返回 404 RESOURCE_NOT_FOUND：code=%d body=%s", orphanRec.Code, orphanRec.Body.String())
	}
}
