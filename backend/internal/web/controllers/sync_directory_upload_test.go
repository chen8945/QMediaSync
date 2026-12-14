package controllers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	directoryupload "qmediasync/internal/strm/upload"
)

func TestSyncPathAggregatePreservesLiteralRootOnSettingsUpdate(t *testing.T) {
	gin.SetMode(gin.TestMode)

	handle := setupDirectoryOperations(t)
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := handle.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	parts := []cloudtypes.PathSegment{{FileId: "0"}, {FileId: "media", Name: "Media"}, {FileId: "root", Name: "Movies\\2026"}}
	local := t.TempDir()
	input := map[string]any{
		"source_type": "115", "account_id": account.ID, "base_cid": "root", "local_path": local,
		"remote_path": models.Raw115RootPath(parts), "root_path_parts": parts,
	}
	router := gin.New()
	router.POST("/sync/paths", CreateSyncPathAggregate)
	router.PUT("/sync/paths/:id", UpdateSyncPathAggregate)
	save := func(method, url string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]any{"sync_path": input})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(method, url, bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	if response := save(http.MethodPost, "/sync/paths"); response.Code != http.StatusCreated {
		t.Fatalf("创建失败：HTTP=%d %s", response.Code, response.Body)
	}
	var before models.SyncPath
	if err := handle.First(&before, 1).Error; err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(local, "Media", "Movies＼2026")
	if before.RootPathsStr == "" || !directoryExists(want) {
		t.Fatalf("未按原始组件创建根：path=%q created=%q", before.RemotePath, want)
	}
	delete(input, "root_path_parts")
	input["enable_cron"] = true
	if response := save(http.MethodPut, "/sync/paths/1"); response.Code != http.StatusOK {
		t.Fatalf("修改设置失败：HTTP=%d %s", response.Code, response.Body)
	}
	var after models.SyncPath
	if err := handle.First(&after, 1).Error; err != nil {
		t.Fatal(err)
	}
	if !after.EnableCron || after.BaseCid != before.BaseCid || after.RemotePath != before.RemotePath ||
		after.RootPathsStr != before.RootPathsStr || !directoryExists(want) {
		t.Fatalf("仅修改设置丢失原始根：root=%+v created=%q", after, want)
	}
	input["base_cid"], input["remote_path"] = "other", `\Other\2026`
	if response := save(http.MethodPut, "/sync/paths/1"); response.Code != http.StatusOK {
		t.Fatalf("更换普通根失败：HTTP=%d %s", response.Code, response.Body)
	}
	if err := handle.First(&after, 1).Error; err != nil || after.RootPathsStr != "" || after.RemotePath != "Other/2026" ||
		!directoryExists(filepath.Join(local, "Other", "2026")) {
		t.Fatalf("更换根未清除旧组件或沿用普通规范化：root=%+v created=%q err=%v", after, want, err)
	}
}

func TestSyncPathAggregateRegexSaveRoundTripAndValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	testDB := setupDirectoryOperations(t)
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	router := gin.New()
	router.POST("/sync/paths", CreateSyncPathAggregate)
	router.PUT("/sync/paths/:id", UpdateSyncPathAggregate)
	router.GET("/sync/path/:id", GetSyncPathById)
	patterns := []string{`(?i)^Sample\.[^.]+$`, `  \D{1,3};[A-Z]+,  `, " "}
	setting := map[string]any{
		"exclude_name_arr": []string{"SaMpLe"}, "exclude_name_regex_arr": patterns, "add_path": 3,
	}
	payload := map[string]any{"sync_path": map[string]any{
		"source_type": "local", "base_cid": "/media", "remote_path": "/media",
		"local_path": t.TempDir(), "custom_config": true, "setting": setting,
	}}
	save := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(method, path, bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", "strm-regex-roundtrip")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	if response := save(http.MethodPost, "/sync/paths"); response.Code != http.StatusCreated ||
		!strings.Contains(response.Body.String(), `"status":201`) {
		t.Fatalf("创建含正则的同步目录失败：%s", response.Body)
	}
	checkReloaded := func(want []string) {
		t.Helper()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sync/path/1", nil))
		var result httpapi.APIResponse[models.SyncPath]
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Status != http.StatusOK || !reflect.DeepEqual(result.Data.ExcludeNameRegexArr, want) {
			t.Fatalf("同步目录读回未保留原文：%s，期望 %q", response.Body, want)
		}
		if !reflect.DeepEqual(result.Data.ExcludeNameArr, []string{"sample"}) {
			t.Fatalf("原名称列表大小写行为改变：%q", result.Data.ExcludeNameArr)
		}
	}
	checkReloaded(patterns)
	replay := save(http.MethodPost, "/sync/paths")
	if replay.Code != http.StatusCreated || replay.Header().Get("Location") != "/api/sync/path/1" {
		t.Fatalf("idempotent create replay: HTTP=%d headers=%v body=%s", replay.Code, replay.Header(), replay.Body.String())
	}
	var count int64
	if err := testDB.Model(&models.SyncPath{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("idempotent create made %d paths", count)
	}
	setting["exclude_name_regex_arr"] = []string{`\p{UnknownClass}`}
	response := save(http.MethodPut, "/sync/paths/1")
	if response.Code != http.StatusBadRequest ||
		!strings.Contains(response.Body.String(), `"field":"exclude_name_regex_arr[0]"`) {
		t.Fatalf("后端校验未返回可定位字段：HTTP %d，%s", response.Code, response.Body)
	}
	checkReloaded(patterns)
	setting["exclude_name_regex_arr"] = []string{}
	if response := save(http.MethodPut, "/sync/paths/1"); response.Code != http.StatusOK {
		t.Fatalf("清空目录正则失败：%s", response.Body)
	}
	checkReloaded([]string{})
}

func TestUpdateSyncPathAggregateReloadsDirectoryUploadServiceWhenMasterSwitchChanges(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldLogger, oldSettings := helpers.AppLogger, configsettings.SettingsGlobal
	t.Cleanup(func() {
		helpers.AppLogger = oldLogger
		configsettings.SettingsGlobal = oldSettings
	})
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	setupDirectoryOperations(t)
	configsettings.SettingsGlobal = &models.Settings{
		SettingStrm: models.SettingStrm{
			VideoExtArr: []string{".mkv"}, MinVideoSizeBytes: 0,
		},
	}
	t.Cleanup(directoryupload.StopDirectoryUploadService)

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
		SyncPathStrm:           models.SyncPathStrm{VideoExtArr: []string{".mkv"}, MinVideoSizeBytes: 0},
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}
	rule := &models.DirectoryUploadRule{
		SyncPathId:               models.UintPtr(syncPath.ID),
		AccountId:                account.ID,
		Enabled:                  true,
		MonitorPath:              t.TempDir(),
		RemoteRootPath:           "/remote/uploads",
		RemoteRootId:             "remote-root",
		Recursive:                true,
		WatchMode:                models.DirectoryUploadWatchModePolling,
		StartupScanEnabled:       false,
		ProcessedCacheTTLSeconds: 600,
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatalf("创建目录监控规则失败: %v", err)
	}

	directoryupload.InitDirectoryUploadService()
	if got := len(directoryupload.GetDirectoryUploadRuntimeStatuses()); got != 1 {
		t.Fatalf("关闭前运行规则数量 = %d，期望 1", got)
	}

	router := gin.New()
	router.PUT("/sync/paths/:id", UpdateSyncPathAggregate)
	body, _ := json.Marshal(map[string]any{
		"sync_path": map[string]any{
			"source_type":   string(models.SourceType115),
			"account_id":    account.ID,
			"base_cid":      syncPath.BaseCid,
			"local_path":    syncPath.LocalPath,
			"remote_path":   syncPath.RemotePath,
			"enable_cron":   false,
			"custom_config": false,
		},
		"directory_upload": map[string]any{
			"enabled": false,
			"rules": []map[string]any{{
				"id":                          rule.ID,
				"client_id":                   "rule-1",
				"enabled":                     true,
				"monitor_path":                rule.MonitorPath,
				"remote_root_path":            rule.RemoteRootPath,
				"remote_root_id":              rule.RemoteRootId,
				"recursive":                   rule.Recursive,
				"watch_mode":                  rule.WatchMode,
				"startup_scan_enabled":        rule.StartupScanEnabled,
				"processed_cache_ttl_seconds": rule.ProcessedCacheTTLSeconds,
			}},
		},
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/sync/paths/1", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte(`"status":200`)) {
		t.Fatalf("更新同步目录响应异常: code=%d body=%s", w.Code, w.Body.String())
	}
	waitDirectoryApplications(t, db.Db)
	if got := len(directoryupload.GetDirectoryUploadRuntimeStatuses()); got != 0 {
		t.Fatalf("关闭总开关后运行规则数量 = %d，期望服务重载后为 0", got)
	}
}

func TestUpdateSyncPathAggregateRejectsInvalidIDWithStructuredError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.PUT("/sync/paths/:id", UpdateSyncPathAggregate)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/sync/paths/abc", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest ||
		!bytes.Contains(w.Body.Bytes(), []byte(`"error_code":"INVALID_REQUEST"`)) ||
		!bytes.Contains(w.Body.Bytes(), []byte(`"field":"id"`)) {
		t.Fatalf("非法 ID 结构化错误响应异常: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestCreateSyncPathAggregateRollsBackWhenRuleValidationFails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldLogger := helpers.AppLogger
	t.Cleanup(func() { helpers.AppLogger = oldLogger })
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDB := setupDirectoryOperations(t)
	account := &models.Account{SourceType: models.SourceType115, Name: "115"}
	if err := testDB.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}

	router := gin.New()
	router.POST("/sync/paths", CreateSyncPathAggregate)
	body, _ := json.Marshal(map[string]any{
		"sync_path": map[string]any{
			"source_type": "115",
			"account_id":  account.ID,
			"base_cid":    "root",
			"local_path":  filepath.Join(t.TempDir(), "strm"),
			"remote_path": "/remote",
		},
		"directory_upload": map[string]any{
			"enabled": true,
			"rules": []map[string]any{{
				"client_id":        "rule-2",
				"enabled":          true,
				"monitor_path":     t.TempDir(),
				"remote_root_path": "/outside",
				"remote_root_id":   "outside",
			}},
		},
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/sync/paths", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "controller-rollback")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest ||
		!bytes.Contains(w.Body.Bytes(), []byte(`"error_code":"DIRECTORY_UPLOAD_RULE_BOUNDARY"`)) ||
		!bytes.Contains(w.Body.Bytes(), []byte(`"client_id":"rule-2"`)) ||
		!bytes.Contains(w.Body.Bytes(), []byte(`"field":"remote_root_path"`)) {
		t.Fatalf("规则失败响应异常: code=%d body=%s", w.Code, w.Body.String())
	}
	var total int64
	if err := testDB.Model(&models.SyncPath{}).Count(&total).Error; err != nil {
		t.Fatalf("统计同步目录失败: %v", err)
	}
	if total != 0 {
		t.Fatalf("规则失败后同步目录数量 = %d，期望事务回滚为 0", total)
	}
}

func TestCreateSyncPathAggregateReturnsFieldErrorForMissingBaseField(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/sync/paths", CreateSyncPathAggregate)
	body, _ := json.Marshal(map[string]any{
		"sync_path": map[string]any{
			"source_type": "local",
			"base_cid":    "root",
			"remote_path": "/remote",
		},
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/sync/paths", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest ||
		!bytes.Contains(w.Body.Bytes(), []byte(`"field":"local_path"`)) ||
		!bytes.Contains(w.Body.Bytes(), []byte(`"message":"不能为空"`)) {
		t.Fatalf("基础字段校验响应异常: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestCreateSyncPathAggregateReturnsFieldErrorForUnknownAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupDirectoryOperations(t)
	router := gin.New()
	router.POST("/sync/paths", CreateSyncPathAggregate)
	body, _ := json.Marshal(map[string]any{
		"sync_path": map[string]any{
			"source_type": "115",
			"account_id":  999,
			"base_cid":    "root",
			"local_path":  filepath.Join(t.TempDir(), "strm"),
			"remote_path": "/remote",
		},
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/sync/paths", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest || !bytes.Contains(w.Body.Bytes(), []byte(`"field":"account_id"`)) {
		t.Fatalf("账号字段校验响应异常: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestToggleSyncCronSavesBeforeFailedApplyAndRecovers(t *testing.T) {
	handle := setupDirectoryOperations(t)
	path := &models.SyncPath{BaseCid: "fixture", SourceType: models.SourceType115, EnableCron: false}
	if err := handle.Create(path).Error; err != nil {
		t.Fatal(err)
	}
	var failed atomic.Bool
	if err := handle.Callback().Query().Before("gorm:query").Register("sync-toggle:reload-failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "sync_paths" && tx.Statement.Selects != nil && len(tx.Statement.Selects) > 0 &&
			(tx.Statement.Selects[0] == "id, account_id, source_type, cron" || tx.Statement.Selects[0] == "id, account_id, source_type, cron_expression") {
			failed.Store(true)
			tx.AddError(errors.New("fixture: scheduler read failed"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { handle.Callback().Query().Remove("sync-toggle:reload-failure") })
	router := gin.New()
	router.POST("/toggle", ToggleSyncByPath)
	request := httptest.NewRequest(http.MethodPost, "/toggle", strings.NewReader(fmt.Sprintf(`{"id":%d,"enabled":true}`, path.ID)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Prefer", "respond-async")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("保存被应用阻塞：%s", response.Body)
	}
	var saved models.SyncPath
	if err := handle.First(&saved, path.ID).Error; err != nil || !saved.EnableCron {
		t.Fatalf("配置未提交：%v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !failed.Load() {
		if time.Now().After(deadline) {
			t.Fatal("未开始应用")
		}
		time.Sleep(5 * time.Millisecond)
	}
	handle.Callback().Query().Remove("sync-toggle:reload-failure")
	waitDirectoryApplications(t, handle)
}

func TestSyncPathAggregateUpdateNullDirectoryUploadPreservesBoundRules(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldLogger := helpers.AppLogger
	t.Cleanup(func() { helpers.AppLogger = oldLogger })
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	for _, tc := range []struct {
		name         string
		sourceType   models.SourceType
		baseCid      string
		remotePath   string
		remoteRoot   string
		remoteRootID string
	}{
		{name: "115", sourceType: models.SourceType115, baseCid: "root-115", remotePath: "/remote", remoteRoot: "/remote/uploads", remoteRootID: "cid-up"},
		{name: "baidupan", sourceType: models.SourceTypeBaiduPan, baseCid: "/apps/media", remotePath: "/apps/media", remoteRoot: "/apps/media/uploads"},
		{name: "openlist", sourceType: models.SourceTypeOpenList, baseCid: "/alist/media", remotePath: "/alist/media", remoteRoot: "/alist/media/uploads"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handle := setupDirectoryOperations(t)
			t.Cleanup(directoryupload.StopDirectoryUploadService)

			account := &models.Account{SourceType: tc.sourceType, Name: tc.name}
			if err := handle.Create(account).Error; err != nil {
				t.Fatal(err)
			}
			oldLocal := t.TempDir()
			syncPath := &models.SyncPath{
				SourceType: tc.sourceType,
				AccountId:  account.ID,
				BaseCid:    tc.baseCid,
				LocalPath:  oldLocal,
				RemotePath: tc.remotePath,
			}
			if err := handle.Create(syncPath).Error; err != nil {
				t.Fatal(err)
			}
			rule := &models.DirectoryUploadRule{
				SyncPathId:               models.UintPtr(syncPath.ID),
				AccountId:                account.ID,
				SourceType:               tc.sourceType,
				Enabled:                  true,
				MonitorPath:              t.TempDir(),
				RemoteRootPath:           tc.remoteRoot,
				RemoteRootId:             tc.remoteRootID,
				Recursive:                true,
				WatchMode:                models.DirectoryUploadWatchModePolling,
				ProcessedCacheTTLSeconds: 600,
				StrmEnabled:              true,
				LocalStrmPath:            oldLocal,
			}
			if err := handle.Create(rule).Error; err != nil {
				t.Fatal(err)
			}
			processed := &models.DirectoryUploadProcessedFile{
				RuleId:            rule.ID,
				SyncPathId:        syncPath.ID,
				AccountId:         account.ID,
				ScopeHash:         "http-scope-" + tc.name,
				SourceKey:         "http-key-" + tc.name,
				RelativePath:      "episode.mkv",
				LocalFullPath:     filepath.Join(rule.MonitorPath, "episode.mkv"),
				SourceFingerprint: "v1:512:9",
				FileSize:          512,
				Result:            models.DirectoryUploadProcessedResultUploaded,
			}
			if err := handle.Create(processed).Error; err != nil {
				t.Fatal(err)
			}

			router := gin.New()
			router.PUT("/api/sync/paths/:id", UpdateSyncPathAggregate)
			newLocal := t.TempDir()
			body, _ := json.Marshal(map[string]any{
				"sync_path": map[string]any{
					"source_type":   string(tc.sourceType),
					"account_id":    account.ID,
					"base_cid":      tc.baseCid,
					"local_path":    newLocal,
					"remote_path":   tc.remotePath,
					"enable_cron":   true,
					"custom_config": false,
				},
				"directory_upload": nil,
			})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/sync/paths/%d", syncPath.ID), bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("PUT /api/sync/paths/%d 失败：code=%d body=%s", syncPath.ID, rec.Code, rec.Body.String())
			}
			waitDirectoryApplications(t, handle)

			var reloadedRule models.DirectoryUploadRule
			if err := handle.First(&reloadedRule, rule.ID).Error; err != nil {
				t.Fatalf("绑定规则被意外删除：%v", err)
			}
			if reloadedRule.LocalStrmPath != newLocal || !reloadedRule.Enabled {
				t.Fatalf("绑定规则未保留或未同步 local_strm_path：%+v wantLocal=%q", reloadedRule, newLocal)
			}
			var processedCount int64
			if err := handle.Model(&models.DirectoryUploadProcessedFile{}).Where("rule_id = ?", rule.ID).Count(&processedCount).Error; err != nil || processedCount != 1 {
				t.Fatalf("已处理账本被意外删除：count=%d err=%v", processedCount, err)
			}
		})
	}
}

func TestSyncPathAggregateBodyLimitReturns413(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = previousLogger })

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 128)
		c.Next()
	})
	router.POST("/sync/paths", CreateSyncPathAggregate)

	oversized := `{"sync_path":{"local_path":"` + strings.Repeat("a", 256) + `"}}`
	req := httptest.NewRequest(http.MethodPost, "/sync/paths", strings.NewReader(oversized))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	var body httpapi.APIResponse[any]
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析响应失败：%v，body=%s", err, rec.Body)
	}
	if rec.Code != http.StatusRequestEntityTooLarge ||
		body.Status != http.StatusRequestEntityTooLarge ||
		body.ErrorCode != "REQUEST_TOO_LARGE" ||
		body.Message != "请求内容过大" ||
		body.Instance == "" {
		t.Fatalf("超限请求体应返回 413 REQUEST_TOO_LARGE 且文案为请求内容过大：HTTP=%d body=%s", rec.Code, rec.Body)
	}
}

func directoryExists(path string) bool { info, err := os.Stat(path); return err == nil && info.IsDir() }
