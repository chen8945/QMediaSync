package controllers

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
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/robfig/cron/v3"
	"gorm.io/gorm"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/transfer"
	"qmediasync/internal/updater/github"
	"qmediasync/internal/validation"
)

func TestRequiredRequestFieldsUseDomainValidation(t *testing.T) {
	previousLogger := helpers.AppLogger
	t.Cleanup(func() { helpers.AppLogger = previousLogger })
	user, _ := setupAPIKeyControllerTest(t)
	if err := db.Db.AutoMigrate(&models.SyncPath{}); err != nil {
		t.Fatal(err)
	}
	apiKey, _, err := models.CreateAPIKey(user.ID, "existing")
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.Use(func(c *gin.Context) { SetCurrentUser(c, user, authMethodSession) })
	endpoints := []struct {
		name, method, path string
		handler            gin.HandlerFunc
		values             map[string]any
		fields             []string
		nested             bool
	}{
		{"log", http.MethodPost, "/setting/log", UpdateLogSetting, map[string]any{"level": "info"}, []string{"level"}, false},
		{"cron-next", http.MethodGet, "/setting/cron", GetCronNextTime, map[string]any{"cron": "0 * * * *"}, []string{"cron"}, false},
		{"cron-validate", http.MethodPost, "/cron/validate", ValidateCron, map[string]any{"cron_expression": "0 * * * *"}, []string{"cron_expression"}, false},
		{"strm", http.MethodPost, "/setting/strm-defaults", UpdateStrmDefaults, map[string]any{"strm_base_url": "http://qms.test", "cron": "0 * * * *", "add_path": 3}, []string{"strm_base_url", "cron"}, false},
		{"stats-clean", http.MethodPost, "/115/stats/clean", CleanOldRequestStats, map[string]any{"days": 7}, []string{"days"}, false},
		{"api-key-create", http.MethodPost, "/api-keys", CreateAPIKey, map[string]any{"name": "new"}, []string{"name"}, false},
		{"api-key-status", http.MethodPut, "/api-keys/:id/status", UpdateAPIKeyStatus, map[string]any{"is_active": true}, []string{"is_active"}, false},
		{"sync-create", http.MethodPost, "/sync/paths", CreateSyncPathAggregate, map[string]any{"source_type": "local", "base_cid": "root", "local_path": "/local", "remote_path": "/remote"}, []string{"source_type", "base_cid", "local_path", "remote_path"}, true},
		{"tmdb", http.MethodGet, "/scrape/tmdb-search", TmdbSearch, map[string]any{"type": "movie", "name": "fixture"}, []string{"type"}, false},
	}
	for _, endpoint := range endpoints {
		router.Handle(endpoint.method, endpoint.path, endpoint.handler)
	}
	assertField := func(t *testing.T, response *httptest.ResponseRecorder, field string) {
		t.Helper()
		assertScrapeFailure(t, response, http.StatusBadRequest, "INVALID_REQUEST")
		var result httpapi.APIResponse[any]
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.FieldErrors) != 1 || result.FieldErrors[0].Field != field || result.FieldErrors[0].Message == "" {
			t.Fatalf("missing domain field error for %s: %s", field, response.Body)
		}
	}
	for _, endpoint := range endpoints {
		t.Run(endpoint.name, func(t *testing.T) {
			for _, field := range endpoint.fields {
				variants := []string{"missing", "null"}
				if endpoint.method == http.MethodGet {
					variants = []string{"missing", "empty"}
				} else if _, numeric := endpoint.values[field].(int); numeric {
					variants = append(variants, "zero")
				}
				for _, variant := range variants {
					t.Run(field+"/"+variant, func(t *testing.T) {
						values := make(map[string]any, len(endpoint.values))
						for key, value := range endpoint.values {
							values[key] = value
						}
						delete(values, field)
						switch variant {
						case "null":
							values[field] = nil
						case "empty":
							values[field] = ""
						case "zero":
							values[field] = 0
						}
						path := strings.Replace(endpoint.path, ":id", fmt.Sprint(apiKey.ID), 1)
						var body []byte
						if endpoint.method == http.MethodGet {
							query := url.Values{}
							for key, value := range values {
								query.Set(key, fmt.Sprint(value))
							}
							path += "?" + query.Encode()
						} else {
							if endpoint.nested {
								values = map[string]any{"sync_path": values}
							}
							var err error
							body, err = json.Marshal(values)
							if err != nil {
								t.Fatal(err)
							}
						}
						request := httptest.NewRequest(endpoint.method, path, bytes.NewReader(body))
						if endpoint.method != http.MethodGet {
							request.Header.Set("Content-Type", "application/json")
						}
						response := httptest.NewRecorder()
						router.ServeHTTP(response, request)
						assertField(t, response, field)
					})
				}
			}
		})
	}
	t.Run("sync-empty-aggregate", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodPost, "/sync/paths", strings.NewReader(`{"sync_path":{}}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		assertField(t, response, "source_type")
	})
	for _, test := range []struct{ name, method, path, body string }{
		{"wrong-string-type", http.MethodPost, "/setting/log", `{"level":123}`},
		{"wrong-number-type", http.MethodPost, "/115/stats/clean", `{"days":"private-value"}`},
		{"wrong-bool-type", http.MethodPut, fmt.Sprintf("/api-keys/%d/status", apiKey.ID), `{"is_active":"private-value"}`},
		{"malformed-json", http.MethodPost, "/api-keys", `{"name":`},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			assertScrapeFailure(t, response, http.StatusBadRequest, "INVALID_REQUEST")
			var result httpapi.APIResponse[any]
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if len(result.FieldErrors) != 0 || strings.Contains(response.Body.String(), "private-value") {
				t.Fatalf("binding error exposed request contents or invented field errors: %s", response.Body)
			}
		})
	}
	var keyCount, syncCount int64
	if err := db.Db.Model(&models.ApiKey{}).Count(&keyCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&models.SyncPath{}).Count(&syncCount).Error; err != nil {
		t.Fatal(err)
	}
	if keyCount != 1 || syncCount != 0 {
		t.Fatalf("invalid requests changed stored data: keys=%d sync_paths=%d", keyCount, syncCount)
	}
	stored, err := models.GetAPIKeyByIDAndUserID(apiKey.ID, user.ID)
	if err != nil || !stored.IsActive {
		t.Fatalf("invalid requests changed API Key status: stored=%+v err=%v", stored, err)
	}
	t.Run("explicit-false-disables-api-key", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api-keys/%d/status", apiKey.ID), strings.NewReader(`{"is_active":false}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		stored, err := models.GetAPIKeyByIDAndUserID(apiKey.ID, user.ID)
		if response.Code != http.StatusOK || err != nil || stored.IsActive {
			t.Fatalf("explicit false was not accepted: %s, stored=%+v err=%v", response.Body, stored, err)
		}
	})
}

func TestStrmConfigMultiPlaybackSave(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalSettings, originalLogger := configsettings.SettingsGlobal, helpers.AppLogger
	t.Cleanup(func() {
		configsettings.SettingsGlobal, helpers.AppLogger = originalSettings, originalLogger
		configruntime.Reset()
	})
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	for _, tt := range []struct {
		name                  string
		previous, next, proxy int
		failWrite             bool
	}{
		{name: "启用并读回", next: 1},
		{name: "代理开启保留多端播放", next: 1, proxy: 1},
		{name: "关闭并读回", previous: 1},
		{name: "启用失败保留全部设置", next: 1, proxy: 1, failWrite: true},
		{name: "关闭失败保留全部设置", previous: 1, failWrite: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setupControllerTestDB(t, &models.Settings{})
			configruntime.Reset()
			configsettings.SettingsGlobal = &models.Settings{
				MultiPlaybackEnabled: tt.previous,
				SettingStrm:          models.SettingStrm{Cron: "0 * * * *", StrmBaseUrl: "http://old.local"},
			}
			if err := db.Db.Create(configsettings.SettingsGlobal).Error; err != nil {
				t.Fatal(err)
			}
			previous := *configsettings.SettingsGlobal
			if tt.failWrite {
				if err := db.Db.Exec(`CREATE TRIGGER fail_strm_update BEFORE UPDATE ON settings BEGIN SELECT RAISE(ABORT, 'test write failure'); END`).Error; err != nil {
					t.Fatal(err)
				}
			}
			router := gin.New()
			router.POST("/setting/playback", UpdatePlaybackSettings)
			router.GET("/setting/playback", GetPlaybackSettings)
			body, err := json.Marshal(map[string]any{
				"local_proxy": tt.proxy, "multi_playback_enabled": tt.next,
			})
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/setting/playback", bytes.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			var result httpapi.APIResponse[any]
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			var stored models.Settings
			if err := db.Db.First(&stored).Error; err != nil {
				t.Fatal(err)
			}
			if tt.failWrite {
				if response.Code != http.StatusInternalServerError || result.Status != http.StatusInternalServerError {
					t.Fatalf("保存失败应返回业务错误：HTTP %d，%s", response.Code, response.Body)
				}
				if !reflect.DeepEqual(*configsettings.SettingsGlobal, previous) || !reflect.DeepEqual(stored, previous) {
					t.Fatal("保存失败不能修改运行时或数据库中的任意设置")
				}
				return
			}
			if response.Code != http.StatusOK || result.Status != http.StatusOK {
				t.Fatalf("保存失败：HTTP %d，%s", response.Code, response.Body)
			}
			for _, settings := range []*models.Settings{configsettings.SettingsGlobal, &stored} {
				if settings.MultiPlaybackEnabled != tt.next || settings.LocalProxy != tt.proxy || settings.StrmBaseUrl != "http://old.local" {
					t.Fatal("多端播放与本地代理应一起保存，且不改动原有 STRM 默认字段")
				}
			}
			response = httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/setting/playback", nil))
			var loaded httpapi.APIResponse[configsettings.PlaybackSettingsState]
			if err := json.Unmarshal(response.Body.Bytes(), &loaded); err != nil {
				t.Fatal(err)
			}
			if loaded.Status != http.StatusOK || loaded.Data.MultiPlaybackEnabled != tt.next || loaded.Data.LocalProxy != tt.proxy {
				t.Fatalf("设置读回与保存值不一致：%s", response.Body)
			}
		})
	}
}

func TestStrmConfigRegexSaveRoundTripAndValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalSettings, originalLogger := configsettings.SettingsGlobal, helpers.AppLogger
	t.Cleanup(func() {
		configsettings.SettingsGlobal, helpers.AppLogger = originalSettings, originalLogger
	})
	setupControllerTestDB(t, &models.Settings{})
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	configsettings.SettingsGlobal = &models.Settings{SettingStrm: models.SettingStrm{Cron: "0 * * * *"}}
	if err := db.Db.Create(configsettings.SettingsGlobal).Error; err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.POST("/setting/strm-defaults", UpdateStrmDefaults)
	router.GET("/setting/strm-defaults", GetStrmDefaults)
	patterns := []string{`(?i)^Sample\.[^.]+$`, `  \D{1,3};[A-Z]+,  `, " "}
	save := func(t *testing.T, values []string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"strm_base_url":          "http://qms.local",
			"cron":                   "0 * * * *",
			"video_ext_arr":          []string{".mkv"},
			"meta_ext_arr":           []string{".nfo"},
			"exclude_name_arr":       []string{"SaMpLe"},
			"exclude_name_regex_arr": values,
			"add_path":               3,
		})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/setting/strm-defaults", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	checkReloaded := func(t *testing.T, want []string) {
		t.Helper()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/setting/strm-defaults", nil))
		var result httpapi.APIResponse[models.SettingStrm]
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Status != http.StatusOK || !reflect.DeepEqual(result.Data.ExcludeNameRegexArr, want) {
			t.Fatalf("设置读回未保留原文：%s，期望 %q", response.Body, want)
		}
		if !reflect.DeepEqual(result.Data.ExcludeNameArr, []string{"sample"}) {
			t.Fatalf("原名称列表大小写行为改变：%q", result.Data.ExcludeNameArr)
		}
	}
	if response := save(t, patterns); response.Code != http.StatusOK {
		t.Fatalf("保存合法规则失败：%s", response.Body)
	}
	checkReloaded(t, patterns)
	for _, pattern := range []string{"[", "(?=sample)", `\p{UnknownClass}`, ""} {
		t.Run("拒绝_"+pattern, func(t *testing.T) {
			response := save(t, []string{"sample", pattern})
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "exclude_name_regex_arr[1]") {
				t.Fatalf("非法规则未返回下标错误：HTTP %d，%s", response.Code, response.Body)
			}
			checkReloaded(t, patterns)
		})
	}
	if response := save(t, []string{}); response.Code != http.StatusOK {
		t.Fatalf("清空正则失败：%s", response.Body)
	}
	checkReloaded(t, []string{})
}

func TestStrmConfigEmptyExtensionsUseConfiguredDefaults(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalSettings, originalLogger := configsettings.SettingsGlobal, helpers.AppLogger
	t.Cleanup(func() {
		configsettings.SettingsGlobal, helpers.AppLogger = originalSettings, originalLogger
	})
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	for _, tt := range []struct {
		name                string
		video, meta         []string
		wantVideo, wantMeta []string
		omitExtensions      bool
		failWrite           bool
	}{
		{name: "清空视频扩展名", video: []string{}, meta: []string{".nfo"}, wantVideo: helpers.DefaultStrmVideoExts, wantMeta: []string{".nfo"}},
		{name: "清空元数据扩展名", video: []string{".mkv"}, meta: []string{}, wantVideo: []string{".mkv"}, wantMeta: helpers.DefaultStrmMetaExts},
		{name: "清空两类扩展名", video: []string{}, meta: []string{}, wantVideo: helpers.DefaultStrmVideoExts, wantMeta: helpers.DefaultStrmMetaExts},
		{name: "null 扩展名使用默认值", wantVideo: helpers.DefaultStrmVideoExts, wantMeta: helpers.DefaultStrmMetaExts},
		{name: "省略扩展名使用默认值", omitExtensions: true, wantVideo: helpers.DefaultStrmVideoExts, wantMeta: helpers.DefaultStrmMetaExts},
		{name: "保存失败保留旧设置", video: []string{}, meta: []string{}, failWrite: true},
		{name: "null 扩展名保存失败保留旧设置", failWrite: true},
		{name: "省略扩展名保存失败保留旧设置", omitExtensions: true, failWrite: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setupControllerTestDB(t, &models.Settings{})
			initial := (models.SettingStrm{
				StrmBaseUrl:      "http://old.local",
				Cron:             "0 * * * *",
				VideoExt:         `[".old-video"]`,
				MetaExt:          `[".old-meta"]`,
				ExcludeName:      `["sample"]`,
				ExcludeNameRegex: `["(?i)sample"]`,
			}).DecodeArr(true)
			if initial == nil {
				t.Fatal("解码初始 STRM 设置失败")
			}
			configsettings.SettingsGlobal = &models.Settings{SettingStrm: *initial}
			if err := db.Db.Create(configsettings.SettingsGlobal).Error; err != nil {
				t.Fatal(err)
			}
			previous := *configsettings.SettingsGlobal
			if tt.failWrite {
				if err := db.Db.Exec(`CREATE TRIGGER fail_strm_update BEFORE UPDATE ON settings BEGIN SELECT RAISE(ABORT, 'test write failure'); END`).Error; err != nil {
					t.Fatal(err)
				}
			}
			router := gin.New()
			router.POST("/setting/strm-defaults", UpdateStrmDefaults)
			router.GET("/setting/strm-defaults", GetStrmDefaults)
			payload := map[string]any{
				"strm_base_url":          "http://qms.local",
				"cron":                   "0 * * * *",
				"video_ext_arr":          tt.video,
				"meta_ext_arr":           tt.meta,
				"exclude_name_arr":       []string{},
				"exclude_name_regex_arr": []string{},
				"add_path":               3,
			}
			if tt.omitExtensions {
				delete(payload, "video_ext_arr")
				delete(payload, "meta_ext_arr")
			}
			body, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/setting/strm-defaults", bytes.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			var savedResult httpapi.APIResponse[any]
			if err := json.Unmarshal(response.Body.Bytes(), &savedResult); err != nil {
				t.Fatal(err)
			}
			var stored models.Settings
			if err := db.Db.Take(&stored, previous.ID).Error; err != nil {
				t.Fatal(err)
			}
			if tt.failWrite {
				if response.Code != http.StatusInternalServerError || savedResult.Status != http.StatusInternalServerError {
					t.Fatalf("保存失败应返回业务错误：HTTP %d，%s", response.Code, response.Body)
				}
				if !reflect.DeepEqual(*configsettings.SettingsGlobal, previous) {
					t.Fatal("保存失败修改了运行时 STRM 设置")
				}
				stored.SettingStrm = *stored.SettingStrm.DecodeArr(true)
				if !reflect.DeepEqual(stored, previous) {
					t.Fatal("保存失败修改了数据库 STRM 设置")
				}
				return
			}
			if response.Code != http.StatusOK || savedResult.Status != http.StatusOK {
				t.Fatalf("清空扩展名保存失败：HTTP %d，%s", response.Code, response.Body)
			}
			if (len(tt.video) == 0 && stored.VideoExt != "[]") || (len(tt.meta) == 0 && stored.MetaExt != "[]") {
				t.Fatalf("清空扩展名应持久化为空数组：video=%q，meta=%q", stored.VideoExt, stored.MetaExt)
			}
			if stored.ExcludeName != "[]" || stored.ExcludeNameRegex != "[]" {
				t.Fatal("排除列表未持久化为空数组")
			}
			checkEffective := func(got models.SettingStrm) {
				t.Helper()
				if !reflect.DeepEqual(got.VideoExtArr, tt.wantVideo) || !reflect.DeepEqual(got.MetaExtArr, tt.wantMeta) {
					t.Fatalf("有效扩展名 = %q / %q，期望 %q / %q", got.VideoExtArr, got.MetaExtArr, tt.wantVideo, tt.wantMeta)
				}
				if !reflect.DeepEqual(got.ExcludeNameArr, []string{}) || !reflect.DeepEqual(got.ExcludeNameRegexArr, []string{}) {
					t.Fatalf("清空后的排除列表应保持为空：%q / %q", got.ExcludeNameArr, got.ExcludeNameRegexArr)
				}
			}
			checkEffective(configsettings.SettingsGlobal.SettingStrm)
			response = httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/setting/strm-defaults", nil))
			var loaded httpapi.APIResponse[models.SettingStrm]
			if err := json.Unmarshal(response.Body.Bytes(), &loaded); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusOK || loaded.Status != http.StatusOK {
				t.Fatalf("读取设置失败：HTTP %d，%s", response.Code, response.Body)
			}
			checkEffective(loaded.Data)
		})
	}
}

func TestUpdateThreadsApplies115RateConfigAfterSaving(t *testing.T) {
	gin.SetMode(gin.TestMode)

	oldSettings := configsettings.SettingsGlobal
	oldDownloadQueue := transfer.DefaultDownloadQueue
	oldAppLogger := helpers.AppLogger
	oldDownloadQueueRunning := oldDownloadQueue != nil && oldDownloadQueue.IsRunning()
	if oldDownloadQueueRunning {
		oldDownloadQueue.Stop()
	}
	transfer.DefaultDownloadQueue = nil

	setupControllerTestDB(t, &models.Settings{})
	t.Cleanup(func() {
		if transfer.DefaultDownloadQueue != nil && transfer.DefaultDownloadQueue != oldDownloadQueue {
			transfer.DefaultDownloadQueue.Stop()
		}
		transfer.DefaultDownloadQueue = oldDownloadQueue
		if oldDownloadQueueRunning {
			oldDownloadQueue.Start()
		}
		configsettings.SettingsGlobal = oldSettings
		configsettings.SetThreadSettingsApplyHook(nil)
		openlist.SetRateLimitConfig(0, openlist.DEFAULT_MAX_RETRIES, openlist.DEFAULT_RETRY_DELAY)
		helpers.AppLogger = oldAppLogger
	})

	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	settings := &models.Settings{
		SettingThreads: models.SettingThreads{
			DownloadThreads:           1,
			FileDetailThreads:         2,
			OpenlistQPS:               2,
			OpenlistRetry:             1,
			OpenlistRetryDelaySeconds: 30,
			FileListPageSize:          1150,
		},
	}
	if err := db.Db.Create(settings).Error; err != nil {
		t.Fatalf("创建测试 settings 失败：%v", err)
	}
	configsettings.SettingsGlobal = settings
	configsettings.LoadSettings()
	if err := configsettings.StartSettingsRuntime(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = configsettings.StopSettingsRuntime(context.Background()) })

	var (
		setCalls       int
		gotQPS         int
		gotQPM         int
		gotQPH         int
		savedQPS       int
		setCallbackErr error
	)
	configsettings.SetThreadSettingsApplyHook(func(config models.SettingThreadAndRapidWait) error {
		qps, qpm, qph := config.FileDetailThreads, config.FileDetailThreads*60, config.FileDetailThreads*3600
		setCalls++
		gotQPS, gotQPM, gotQPH = qps, qpm, qph
		var saved models.Settings
		setCallbackErr = db.Db.Take(&saved, settings.ID).Error
		if setCallbackErr == nil {
			savedQPS = saved.FileDetailThreads
		}
		return nil
	})

	r := gin.New()
	r.POST("/setting/transfer-providers", UpdateTransferProviders)
	req := httptest.NewRequest(http.MethodPost, "/setting/transfer-providers", strings.NewReader(`{
		"download_threads": 1,
		"file_detail_threads": 4,
		"openlist_qps": 2,
		"openlist_retry": 1,
		"openlist_retry_delay_seconds": 30,
		"file_list_page_size": 1150
	}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP = %d，期望 200，body=%s", w.Code, w.Body.String())
	}
	if setCallbackErr != nil {
		t.Fatalf("运行时配置回调读取 settings 失败：%v", setCallbackErr)
	}
	if setCalls != 1 {
		t.Fatalf("运行时配置回调次数 = %d，期望 1", setCalls)
	}
	if gotQPS != 4 || gotQPM != 240 || gotQPH != 14400 {
		t.Fatalf("115 运行时配置 = %d/%d/%d，期望 4/240/14400", gotQPS, gotQPM, gotQPH)
	}
	if savedQPS != 4 {
		t.Fatalf("运行时配置回调执行时数据库 QPS = %d，期望已保存为 4", savedQPS)
	}
}

func TestUpdateThreadsUploadConcurrency(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldSettings, oldUploadQueue, oldDownloadQueue := configsettings.SettingsGlobal, transfer.DefaultUploadQueue, transfer.DefaultDownloadQueue
	oldLogger := helpers.AppLogger
	oldDownloadRunning := oldDownloadQueue != nil && oldDownloadQueue.IsRunning()
	if oldDownloadRunning {
		oldDownloadQueue.Stop()
	}
	transfer.DefaultDownloadQueue = nil
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		configsettings.SettingsGlobal, transfer.DefaultUploadQueue, transfer.DefaultDownloadQueue = oldSettings, oldUploadQueue, oldDownloadQueue
		helpers.AppLogger = oldLogger
		configsettings.SetThreadSettingsApplyHook(nil)
		openlist.SetRateLimitConfig(0, openlist.DEFAULT_MAX_RETRIES, openlist.DEFAULT_RETRY_DELAY)
		if oldDownloadRunning {
			oldDownloadQueue.Start()
		}
	})

	for _, tt := range []struct {
		name       string
		field      string
		value      any
		omit       bool
		failWrite  bool
		wantHTTP   int
		wantUpload int
	}{
		{name: "允许最小值", value: 1, wantHTTP: http.StatusOK, wantUpload: 1},
		{name: "允许最大值", value: 10, wantHTTP: http.StatusOK, wantUpload: 10},
		{name: "旧客户端省略字段保留配置", omit: true, wantHTTP: http.StatusOK, wantUpload: 7},
		{name: "空值沿用可选字段兼容行为", value: nil, wantHTTP: http.StatusOK, wantUpload: 7},
		{name: "拒绝零", value: 0, wantHTTP: http.StatusBadRequest, wantUpload: 7},
		{name: "拒绝负数", value: -1, wantHTTP: http.StatusBadRequest, wantUpload: 7},
		{name: "拒绝大于上限", value: 11, wantHTTP: http.StatusBadRequest, wantUpload: 7},
		{name: "拒绝小数", value: 1.5, wantHTTP: http.StatusBadRequest, wantUpload: 7},
		{name: "拒绝字符串", value: "3", wantHTTP: http.StatusBadRequest, wantUpload: 7},
		{name: "拒绝布尔值", value: true, wantHTTP: http.StatusBadRequest, wantUpload: 7},
		{name: "写入失败保留配置", value: 3, failWrite: true, wantHTTP: http.StatusInternalServerError, wantUpload: 7},
		{name: "下载线程空值定位字段", field: "download_threads", value: nil, wantHTTP: http.StatusBadRequest, wantUpload: 7},
		{name: "文件详情线程空值定位字段", field: "file_detail_threads", value: nil, wantHTTP: http.StatusBadRequest, wantUpload: 7},
		{name: "OpenList QPS 空值定位字段", field: "openlist_qps", value: nil, wantHTTP: http.StatusBadRequest, wantUpload: 7},
		{name: "OpenList 重试次数空值定位字段", field: "openlist_retry", value: nil, wantHTTP: http.StatusBadRequest, wantUpload: 7},
		{name: "OpenList 重试间隔空值定位字段", field: "openlist_retry_delay_seconds", value: nil, wantHTTP: http.StatusBadRequest, wantUpload: 7},
		{name: "文件列表分页大小空值定位字段", field: "file_list_page_size", value: nil, wantHTTP: http.StatusBadRequest, wantUpload: 7},
		{name: "下载线程缺失定位字段", field: "download_threads", omit: true, wantHTTP: http.StatusBadRequest, wantUpload: 7},
		{name: "下载线程零值定位字段", field: "download_threads", value: 0, wantHTTP: http.StatusBadRequest, wantUpload: 7},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setupControllerTestDB(t, &models.Settings{}, &models.DbDownloadTask{})
			settings := &models.Settings{
				SettingThreads: models.SettingThreads{
					DownloadThreads: 1, UploadThreads: 7, FileDetailThreads: 3,
					OpenlistQPS: 2, OpenlistRetry: 1, OpenlistRetryDelaySeconds: 30, FileListPageSize: 1150,
				},
			}
			if err := db.Db.Create(settings).Error; err != nil {
				t.Fatal(err)
			}
			configsettings.SettingsGlobal = settings
			configsettings.LoadSettings()
			if err := configsettings.StartSettingsRuntime(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = configsettings.StopSettingsRuntime(context.Background()) })
			queue := transfer.NewUploadQueue(7)
			transfer.DefaultUploadQueue = queue
			t.Cleanup(func() {
				if transfer.DefaultDownloadQueue != nil {
					transfer.DefaultDownloadQueue.Stop()
					transfer.DefaultDownloadQueue = nil
				}
			})
			previous := settings.ThreadAndRapidWait()
			if tt.failWrite {
				if err := db.Db.Exec("CREATE TRIGGER fail_threads_update BEFORE UPDATE ON settings BEGIN SELECT RAISE(ABORT, 'test write failure'); END").Error; err != nil {
					t.Fatal(err)
				}
			}
			rateCalls := 0
			configsettings.SetThreadSettingsApplyHook(func(models.SettingThreadAndRapidWait) error { rateCalls++; return nil })
			payload := map[string]any{
				"download_threads": 1, "file_detail_threads": 4,
				"openlist_qps": 2, "openlist_retry": 1, "openlist_retry_delay_seconds": 30,
				"file_list_page_size": 1150,
			}
			field := tt.field
			if field == "" {
				field = "upload_threads"
			}
			if tt.omit {
				delete(payload, field)
			} else {
				payload[field] = tt.value
			}
			body, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			router := gin.New()
			router.POST("/setting/transfer-providers", UpdateTransferProviders)
			router.GET("/setting/transfer-providers", GetTransferProviders)
			request := httptest.NewRequest(http.MethodPost, "/setting/transfer-providers", bytes.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			var result httpapi.APIResponse[any]
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			wantCode := tt.wantHTTP
			if response.Code != tt.wantHTTP || result.Status != wantCode {
				t.Fatalf("保存响应 = HTTP %d，%s", response.Code, response.Body)
			}
			if wantCode != http.StatusOK && (configsettings.GetThreadSettingsSnapshot() != previous || rateCalls != 0) {
				t.Fatal("拒绝请求或保存失败后不应修改内存配置或运行时速率")
			}
			if transfer.DefaultUploadQueue != queue || queue.IsRunning() || queue.GetConcurrency() != tt.wantUpload {
				t.Fatalf("应保留原暂停队列并设置并发为 %d；实际并发 %d、运行中 %t", tt.wantUpload, queue.GetConcurrency(), queue.IsRunning())
			}
			var saved models.Settings
			if err := db.Db.Take(&saved, settings.ID).Error; err != nil {
				t.Fatal(err)
			}
			if saved.UploadThreads != tt.wantUpload || configsettings.GetThreadSettingsSnapshot().UploadThreads != tt.wantUpload {
				t.Fatalf("数据库/内存上传并发 = %d/%d，期望 %d", saved.UploadThreads, configsettings.GetThreadSettingsSnapshot().UploadThreads, tt.wantUpload)
			}
			if wantCode != http.StatusOK && saved.ThreadAndRapidWait() != previous {
				t.Fatal("拒绝请求或保存失败后不应修改已保存配置")
			}
			if tt.field != "" {
				if result.ErrorCode != "INVALID_REQUEST" || result.Message == "" || result.Instance == "" || result.Data != nil ||
					len(result.FieldErrors) != 1 || result.FieldErrors[0].Field != tt.field || result.FieldErrors[0].Message == "" {
					t.Fatalf("字段拒绝应保留安全说明和 JSON 字段定位：%s", response.Body)
				}
				if strings.Contains(response.Body.String(), "UpdateThreadsRequest") || strings.Contains(response.Body.String(), "required") {
					t.Fatalf("字段拒绝不应暴露绑定器细节：%s", response.Body)
				}
			}
			response = httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/setting/transfer-providers", nil))
			var loaded httpapi.APIResponse[TransferProvidersResponse]
			if err := json.Unmarshal(response.Body.Bytes(), &loaded); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusOK || loaded.Status != http.StatusOK || loaded.Data.UploadThreads != tt.wantUpload {
				t.Fatalf("上传并发读取结果不一致：%s", response.Body)
			}
		})
	}
}

func TestParseMediaLibraryDistinguishesReadFailureFromUnavailable(t *testing.T) {
	for _, handler := range []struct {
		name  string
		parse gin.HandlerFunc
	}{
		{name: "Emby", parse: ParseEmby},
		{name: "Jellyfin", parse: ParseJellyfin},
	} {
		for _, failRead := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/readFailure=%v", handler.name, failRead), func(t *testing.T) {
				conn := setupControllerTestDB(t, &models.MediaServerConfig{})
				var logs bytes.Buffer
				previous := helpers.AppLogger
				helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logs, "", 0)}
				t.Cleanup(func() { helpers.AppLogger = previous })
				if failRead {
					if err := conn.Callback().Query().Before("gorm:query").Register("fixture_media_read_failure", func(tx *gorm.DB) {
						tx.AddError(errors.New("private media configuration read failure"))
					}); err != nil {
						t.Fatal(err)
					}
				}
				router := gin.New()
				router.POST("/parse", handler.parse)
				response := httptest.NewRecorder()
				router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/parse", nil))
				status, code := http.StatusConflict, "MEDIA_LIBRARY_UNAVAILABLE"
				if failRead {
					status, code = http.StatusInternalServerError, "INTERNAL_ERROR"
				}
				assertScrapeFailure(t, response, status, code)
				if failRead {
					var result httpapi.APIResponse[any]
					if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
						t.Fatal(err)
					}
					if strings.Contains(response.Body.String(), "private media configuration") || !strings.Contains(logs.String(), "private media configuration read failure") || !strings.Contains(logs.String(), result.Instance) {
						t.Fatalf("read cause must be private and correlated: response=%s logs=%s", response.Body, &logs)
					}
				}
			})
		}
	}
}

func TestUpdateStrmConfigUpdatesOnlyStrmCronEntry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalSettings, originalLogger, originalCron := configsettings.SettingsGlobal, helpers.AppLogger, synccron.GlobalCron
	t.Cleanup(func() {
		<-synccron.StopGlobalCron().Done()
		configsettings.SettingsGlobal, helpers.AppLogger, synccron.GlobalCron = originalSettings, originalLogger, originalCron
	})
	setupControllerTestDB(t, &models.Settings{})
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	configsettings.SettingsGlobal = &models.Settings{
		SettingStrm: models.SettingStrm{
			Cron:        "11 2 * * *",
			StrmBaseUrl: "http://old.local",
			AddPath:     3,
		},
	}
	if err := db.Db.Create(configsettings.SettingsGlobal).Error; err != nil {
		t.Fatal(err)
	}

	synccron.GlobalCron = cron.New()
	unrelatedEntry, err := synccron.GlobalCron.AddFunc("37 4 * * *", func() {})
	if err != nil {
		t.Fatal(err)
	}
	if err := synccron.UpdateStrmCron(); err != nil {
		t.Fatal(err)
	}
	synccron.GlobalCron.Start()
	initialScheduler := synccron.GlobalCron

	findEntryByMinuteHour := func(minute, hour uint) cron.EntryID {
		for _, entry := range synccron.GlobalCron.Entries() {
			if schedule, ok := entry.Schedule.(*cron.SpecSchedule); ok && schedule.Minute == 1<<minute && schedule.Hour == 1<<hour {
				return entry.ID
			}
		}
		return 0
	}
	if findEntryByMinuteHour(11, 2) == 0 {
		t.Fatal("initial STRM schedule not registered")
	}

	router := gin.New()
	router.POST("/setting/strm-defaults", UpdateStrmDefaults)

	postStrm := func(cronExpr, baseURL string) {
		body, err := json.Marshal(map[string]any{
			"strm_base_url": baseURL,
			"cron":          cronExpr,
			"add_path":      3,
		})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/setting/strm-defaults", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		var result httpapi.APIResponse[any]
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK || result.Status != http.StatusOK || len(result.Warnings) != 0 {
			t.Fatalf("unexpected UpdateStrmDefaults response: HTTP %d body=%s err=%v", response.Code, response.Body, err)
		}
	}

	postStrm("23 5 * * *", "http://new.local")
	updatedEntry := findEntryByMinuteHour(23, 5)
	if updatedEntry == 0 || findEntryByMinuteHour(11, 2) != 0 {
		t.Fatalf("STRM schedule not updated cleanly: entries=%+v", synccron.GlobalCron.Entries())
	}
	if synccron.GlobalCron != initialScheduler || synccron.GlobalCron.Entry(unrelatedEntry).ID != unrelatedEntry {
		t.Fatal("UpdateStrmDefaults replaced GlobalCron or disturbed unrelated cron entries")
	}

	// 重复保存相同 Cron 不重建已有 STRM 定时条目。
	postStrm("23 5 * * *", "http://again.local")
	if findEntryByMinuteHour(23, 5) != updatedEntry {
		t.Fatal("unchanged STRM Cron rebuilt existing entry")
	}
}

func TestCanonicalDomainSettingsAPIsHotApply(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldSettings, oldLogger := configsettings.SettingsGlobal, helpers.AppLogger
	oldBaiduQPS := baidupan.CurrentAPIRateLimit()
	prevCacheInst, prevCacheSize := db.Cache.SwapInstance(nil, 0)
	t.Cleanup(func() {
		baidupan.SetAPIRateLimit(oldBaiduQPS)
		github.UpdateNetworkConfig("", "")
		_ = baidupan.SetHTTPProxy("")
		_ = openlist.SetHTTPProxy("")
		openlist.SetRateLimitConfig(0, openlist.DEFAULT_MAX_RETRIES, openlist.DEFAULT_RETRY_DELAY)
		db.Cache.SwapInstance(prevCacheInst, prevCacheSize)
		configsettings.SettingsGlobal = oldSettings
		helpers.AppLogger = oldLogger
		configruntime.Reset()
	})
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	setupControllerTestDB(t, &models.Settings{}, &models.ScrapeSettings{})
	def := models.DefaultV75Settings()
	if err := db.Db.Create(&def).Error; err != nil {
		t.Fatal(err)
	}
	configsettings.LoadSettings()
	db.Cache.InitWithSize(db.DefaultCacheSizeBytes)
	if err := configsettings.StartSettingsRuntime(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = configsettings.StopSettingsRuntime(context.Background()) })

	r := gin.New()
	_ = r.SetTrustedProxies(nil)
	r.GET("/setting/strm-defaults", GetStrmDefaults)
	r.POST("/setting/strm-defaults", UpdateStrmDefaults)
	r.GET("/setting/playback", GetPlaybackSettings)
	r.POST("/setting/playback", UpdatePlaybackSettings)
	r.GET("/setting/transfer-providers", GetTransferProviders)
	r.POST("/setting/transfer-providers", UpdateTransferProviders)
	r.GET("/setting/access-security", GetAccessSecuritySettings)
	r.POST("/setting/access-security", UpdateAccessSecuritySettings)
	r.GET("/setting/network", GetNetworkSettings)
	r.POST("/setting/network", UpdateNetworkSettings)
	r.POST("/setting/network/test", TestNetworkSettings)
	r.GET("/client-ip-probe", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ip": httpapi.ClientIP(c), "https": httpapi.IsHTTPS(c)})
	})

	doJSON := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	t.Run("strm-defaults and playback stay decoupled", func(t *testing.T) {
		rec := doJSON(http.MethodPost, "/setting/playback", `{"local_proxy":1,"multi_playback_enabled":1,"strm_preload_enabled":1,"url_validity_check_enabled":0,"url_validity_check_timeout_seconds":7}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /setting/playback failed: %d %s", rec.Code, rec.Body)
		}
		// 更新 strm-defaults 且省略 local_proxy，不得覆盖播放开关。
		rec = doJSON(http.MethodPost, "/setting/strm-defaults", `{"strm_base_url":"http://strm.local:12333","cron":"15 * * * *","min_video_size_bytes":52428800,"video_ext_arr":[".mkv"],"meta_ext_arr":[".nfo"],"exclude_name_arr":[],"exclude_name_regex_arr":[],"upload_meta":0,"download_meta":1,"delete_dir":1,"add_path":2,"check_meta_mtime":1}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /setting/strm-defaults failed: %d %s", rec.Code, rec.Body)
		}
		strmRec := doJSON(http.MethodGet, "/setting/strm-defaults", "")
		var strmResp httpapi.APIResponse[models.SettingStrm]
		if err := json.Unmarshal(strmRec.Body.Bytes(), &strmResp); err != nil {
			t.Fatal(err)
		}
		if strmResp.Data.MinVideoSizeBytes != 52428800 {
			t.Fatalf("GET /setting/strm-defaults min_video_size_bytes = %d, want 52428800", strmResp.Data.MinVideoSizeBytes)
		}
		pbRec := doJSON(http.MethodGet, "/setting/playback", "")
		var pbResp httpapi.APIResponse[configsettings.PlaybackSettingsState]
		if err := json.Unmarshal(pbRec.Body.Bytes(), &pbResp); err != nil {
			t.Fatal(err)
		}
		if pbResp.Data.LocalProxy != 1 || pbResp.Data.MultiPlaybackEnabled != 1 || pbResp.Data.StrmPreloadEnabled != 1 ||
			pbResp.Data.URLValidityCheckEnabled != 0 || pbResp.Data.URLValidityCheckTimeoutSeconds != 7 {
			t.Fatalf("playback settings unexpected after strm-defaults save: %+v", pbResp.Data)
		}
		if configsettings.IsURLValidityCheckEnabled() {
			t.Fatal("IsURLValidityCheckEnabled() should immediately reflect false")
		}
	})

	t.Run("transfer-providers updates baidupan_api_qps live", func(t *testing.T) {
		rec := doJSON(http.MethodPost, "/setting/transfer-providers", `{"download_threads":2,"upload_threads":3,"file_detail_threads":4,"openlist_qps":5,"openlist_retry":2,"openlist_retry_delay_seconds":45,"baidupan_api_qps":7,"file_list_page_size":500}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /setting/transfer-providers failed: %d %s", rec.Code, rec.Body)
		}
		if got := baidupan.CurrentAPIRateLimit(); got != 7 {
			t.Fatalf("baidupan.CurrentAPIRateLimit() = %d, want 7", got)
		}
		if got := configruntime.Current().Transfer.BaiduPanAPIQPS; got != 7 {
			t.Fatalf("configruntime Transfer.BaiduPanAPIQPS = %d, want 7", got)
		}
		getRec := doJSON(http.MethodGet, "/setting/transfer-providers", "")
		var resp httpapi.APIResponse[TransferProvidersResponse]
		if err := json.Unmarshal(getRec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data.BaiduPanApiQPS != 7 || resp.Data.UploadThreads != 3 || resp.Data.OpenlistRetryDelaySeconds != 45 {
			t.Fatalf("GET /setting/transfer-providers mismatch: %+v", resp.Data)
		}

		// 部分更新仅调大初始等待间隔使之大于库内已存最大间隔（900s），应返回 HTTP 400 + INVALID_REQUEST + field_errors。
		badRec := doJSON(http.MethodPost, "/setting/transfer-providers", `{"download_threads":2,"upload_threads":3,"file_detail_threads":4,"openlist_qps":5,"openlist_retry":2,"openlist_retry_delay_seconds":45,"file_list_page_size":500,"upload_rapid_wait_interval_seconds":1200}`)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("部分更新违反 max_interval >= interval 应返回 400，实际 %d %s", badRec.Code, badRec.Body)
		}
		var errResp httpapi.APIResponse[any]
		if err := json.Unmarshal(badRec.Body.Bytes(), &errResp); err != nil {
			t.Fatal(err)
		}
		if errResp.ErrorCode != "INVALID_REQUEST" || len(errResp.FieldErrors) != 1 || errResp.FieldErrors[0].Field != "upload_rapid_wait_max_interval_seconds" {
			t.Fatalf("部分更新 400 响应格式异常：%+v", errResp)
		}
	})

	t.Run("access-security hot-publishes trusted_proxies and supports explicit empty slice", func(t *testing.T) {
		probe := func(remoteAddr, xff, proto string) (string, bool) {
			req := httptest.NewRequest(http.MethodGet, "/client-ip-probe", nil)
			req.RemoteAddr = remoteAddr
			req.Header.Set("X-Forwarded-For", xff)
			req.Header.Set("X-Forwarded-Proto", proto)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			var out struct {
				IP    string `json:"ip"`
				HTTPS bool   `json:"https"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			return out.IP, out.HTTPS
		}

		// 默认信任 127.0.0.1/8，应采信转发头。
		ip, isHTTPS := probe("127.0.0.1:4444", "203.0.113.10", "https")
		if ip != "203.0.113.10" || !isHTTPS {
			t.Fatalf("default trusted proxy failed: ip=%s https=%v", ip, isHTTPS)
		}

		// 显式置空 [] 表示不信任任何代理，立即热生效。
		rec := doJSON(http.MethodPost, "/setting/access-security", `{"trusted_origins":["https://ui.example.com"],"trusted_proxies":[]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /setting/access-security empty failed: %d %s", rec.Code, rec.Body)
		}
		ip, isHTTPS = probe("127.0.0.1:4444", "203.0.113.10", "https")
		if ip != "127.0.0.1" || isHTTPS {
			t.Fatalf("empty trusted_proxies should reject forwarded headers immediately: ip=%s https=%v", ip, isHTTPS)
		}

		// 非法 CIDR 返回 400 且不破坏已有配置。
		badRec := doJSON(http.MethodPost, "/setting/access-security", `{"trusted_proxies":["invalid-cidr"]}`)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("invalid CIDR should return 400: %d %s", badRec.Code, badRec.Body)
		}
		// 单独添加公网反代 IP 后立即生效。
		rec = doJSON(http.MethodPost, "/setting/access-security", `{"trusted_proxies":["198.51.100.2/32"]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /setting/access-security custom CIDR failed: %d %s", rec.Code, rec.Body)
		}
		ip, isHTTPS = probe("198.51.100.2:4444", "203.0.113.20", "https")
		if ip != "203.0.113.20" || !isHTTPS {
			t.Fatalf("custom trusted proxy did not take effect: ip=%s https=%v", ip, isHTTPS)
		}
	})

	t.Run("network save and test mirror without mutating saved config", func(t *testing.T) {
		mirrorServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "github.com/chen8945/QMediaSync/releases") ||
				(r.URL.Path == "/fetch" && strings.Contains(r.URL.Query().Get("url"), "github.com/chen8945/QMediaSync/releases")) {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer mirrorServer.Close()

		var deadProxyHits atomic.Int32
		deadProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			deadProxyHits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer deadProxy.Close()

		// 测试接口不修改已保存配置；自定义镜像带查询令牌时必须脱敏回显，且直连镜像不经出站代理（与运行期 Tier 1 一致）。
		tokenMirror := mirrorServer.URL + "/fetch?token=mirrorsecret123&url={url}"
		testRec := doJSON(http.MethodPost, "/setting/network/test", fmt.Sprintf(`{"target":"github_mirror","github_mirror_url":%q,"outbound_proxy_url":%q}`, tokenMirror, deadProxy.URL))
		if testRec.Code != http.StatusOK {
			t.Fatalf("POST /setting/network/test failed: %d %s", testRec.Code, testRec.Body)
		}
		if deadProxyHits.Load() != 0 {
			t.Fatalf("测试自定义 GitHub 镜像应直连而非走代理：proxyHits=%d", deadProxyHits.Load())
		}
		if strings.Contains(testRec.Body.String(), "mirrorsecret123") {
			t.Fatalf("POST /setting/network/test 泄露了镜像查询令牌：%s", testRec.Body)
		}
		var testResp httpapi.APIResponse[NetworkTestResult]
		if err := json.Unmarshal(testRec.Body.Bytes(), &testResp); err != nil {
			t.Fatalf("解析测试响应失败：%v", err)
		}
		if testResp.Data.GitHubMirror == nil || testResp.Data.GitHubMirror.MirrorURL != mirrorServer.URL+"/fetch" {
			t.Fatalf("mirror_url 未按展示规则脱敏：%+v", testResp.Data.GitHubMirror)
		}
		if got := github.GetManager().CustomMirrorURL(); got != "" {
			t.Fatalf("network/test mutated github manager mirror: %q", got)
		}

		// 镜像探测失败场景同样不得回显查询令牌。
		failMirror := mirrorServer.URL + "/missing?token=failsecret456&url={url}"
		failRec := doJSON(http.MethodPost, "/setting/network/test", fmt.Sprintf(`{"target":"github_mirror","github_mirror_url":%q}`, failMirror))
		if failRec.Code != http.StatusInternalServerError {
			t.Fatalf("不可达镜像测试预期 500，实际 %d %s", failRec.Code, failRec.Body)
		}
		if strings.Contains(failRec.Body.String(), "failsecret456") {
			t.Fatalf("失败响应泄露了镜像查询令牌：%s", failRec.Body)
		}

		// 保存网络配置热更新 github.Manager 与 configruntime，并脱敏回显代理凭据及审计日志中的镜像令牌。
		var auditLogs bytes.Buffer
		prevAuditLogger := helpers.AppLogger
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(&auditLogs, "", 0)}
		t.Cleanup(func() { helpers.AppLogger = prevAuditLogger })

		tokenSaveMirror := mirrorServer.URL + "/fetch?token=savesecret789&url={url}"
		saveTokenRec := doJSON(http.MethodPost, "/setting/network", fmt.Sprintf(`{"outbound_proxy_url":"http://alice:topsecret@127.0.0.1:7890","github_mirror_url":%q}`, tokenSaveMirror))
		if saveTokenRec.Code != http.StatusOK {
			t.Fatalf("POST /setting/network (token mirror) failed: %d %s", saveTokenRec.Code, saveTokenRec.Body)
		}
		if strings.Contains(auditLogs.String(), "topsecret") || strings.Contains(auditLogs.String(), "alice") || strings.Contains(auditLogs.String(), "savesecret789") {
			t.Fatalf("POST /setting/network audit log leaked secret: %s", auditLogs.String())
		}
		if !strings.Contains(auditLogs.String(), mirrorServer.URL+"/fetch") {
			t.Fatalf("POST /setting/network audit log missing sanitized mirror endpoint: %s", auditLogs.String())
		}

		saveRec := doJSON(http.MethodPost, "/setting/network", fmt.Sprintf(`{"outbound_proxy_url":"http://alice:topsecret@127.0.0.1:7890","github_mirror_url":%q}`, mirrorServer.URL+"/"))
		if saveRec.Code != http.StatusOK {
			t.Fatalf("POST /setting/network failed: %d %s", saveRec.Code, saveRec.Body)
		}
		if strings.Contains(saveRec.Body.String(), "topsecret") || strings.Contains(saveRec.Body.String(), "alice") {
			t.Fatalf("POST /setting/network leaked credentials: %s", saveRec.Body)
		}
		if got := github.GetManager().CustomMirrorURL(); got != mirrorServer.URL {
			t.Fatalf("github.GetManager().CustomMirrorURL() = %q, want %q", got, mirrorServer.URL)
		}
		if got := configruntime.Current().Advanced.GitHubMirrorURL; got != mirrorServer.URL {
			t.Fatalf("configruntime Advanced.GitHubMirrorURL = %q, want %q", got, mirrorServer.URL)
		}
	})
}

func TestHTTPProxyCredentialIntent(t *testing.T) {
	const stored = "socks5://user:secret@10.0.0.5:1080"
	masked := validation.RedactProxyURL(stored)
	preserve, replace := true, false
	for _, tc := range []struct {
		name, submitted, current, want string
		preserve                       *bool
	}{
		{"脱敏回传显式保留", masked, stored, stored, &preserve},
		{"旧调用方脱敏回传兼容", masked, stored, stored, nil},
		{"主动更换xxxxx凭据", masked, stored, masked, &replace},
		{"更换无凭据代理", "http://127.0.0.1:7890", stored, "http://127.0.0.1:7890", &replace},
		{"更换凭据", "socks5://alice:pw@10.0.0.5:1080", stored, "socks5://alice:pw@10.0.0.5:1080", &replace},
		{"协议改变不转发旧凭据", "http://xxxxx:xxxxx@10.0.0.5:1080", stored, "http://xxxxx:xxxxx@10.0.0.5:1080", &preserve},
		{"主机改变不转发旧凭据", "socks5://xxxxx:xxxxx@10.0.0.9:1080", stored, "socks5://xxxxx:xxxxx@10.0.0.9:1080", &preserve},
		{"端口改变不转发旧凭据", "socks5://xxxxx:xxxxx@10.0.0.5:1081", stored, "socks5://xxxxx:xxxxx@10.0.0.5:1081", &preserve},
		{"清空优先于保留", "", stored, "", &preserve},
		{"无凭据原值", "http://127.0.0.1:7890", "http://127.0.0.1:7890", "http://127.0.0.1:7890", &preserve},
		{"尚无存储配置", stored, "", stored, &preserve},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := configsettings.ResolveHTTPProxy(tc.submitted, tc.current, tc.preserve); got != tc.want {
				t.Fatalf("代理=%q，期望%q", got, tc.want)
			}
		})
	}
	if strings.Contains(masked, "secret") || strings.Contains(masked, "user") || !strings.Contains(masked, "10.0.0.5:1080") {
		t.Fatal("接口脱敏必须隐藏凭据并保留端点")
	}
}

func setupCronControllerTest() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/setting/cron", GetCronNextTime)
	r.POST("/cron/validate", ValidateCron)
	return r
}

func TestValidateCronUsesNormalizedExpression(t *testing.T) {
	r := setupCronControllerTest()
	req := httptest.NewRequest(http.MethodPost, "/cron/validate", strings.NewReader(`{"cron_expression":" 0 2 * * * "}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP = %d, body=%s", w.Code, w.Body.String())
	}
	var resp httpapi.APIResponse[map[string]string]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("Code = %d, message=%s", resp.Status, resp.Message)
	}
	if resp.Data["description"] == "无效的 Cron 表达式" {
		t.Fatalf("Cron 描述未使用规范化表达式: %+v", resp.Data)
	}
}

func TestGetCronNextTimeUsesNormalizedExpression(t *testing.T) {
	r := setupCronControllerTest()
	req := httptest.NewRequest(http.MethodGet, "/setting/cron?cron=+0+2+*+*+*+", nil)
	w := httptest.NewRecorder()

	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP = %d, body=%s", w.Code, w.Body.String())
	}
	var resp httpapi.APIResponse[[]string]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("Code = %d, message=%s", resp.Status, resp.Message)
	}
	if len(resp.Data) != 5 {
		t.Fatalf("下次执行时间数量 = %d, want 5", len(resp.Data))
	}
}
