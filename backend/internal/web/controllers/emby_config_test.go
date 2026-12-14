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
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
	embypreload "qmediasync/internal/proxy/emby302/service/emby"
	"qmediasync/internal/proxy/emby302/web/cache"
	"qmediasync/internal/proxy/playback"
)

func setupEmbyConfigControllerTest(t *testing.T) *gin.Engine {
	return setupEmbyConfigControllerTestWithApply(t, nil)
}

func setupEmbyConfigControllerTestWithApply(t *testing.T, apply func(context.Context, *models.MediaServerConfig) error, databasePath ...string) *gin.Engine {
	t.Helper()

	gin.SetMode(gin.TestMode)
	previousLogger := helpers.AppLogger
	t.Cleanup(func() { helpers.AppLogger = previousLogger })
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	filename := ":memory:"
	if len(databasePath) != 0 {
		filename = databasePath[0]
	}
	setupControllerTestDBAt(t, filename, &models.MediaServerConfig{})
	configsettings.StartMediaLibrarySettingsRuntime()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := configsettings.StopMediaLibrarySettingsRuntime(ctx); err != nil {
			t.Fatal(err)
		}
	})

	r := gin.New()
	controller := NewMediaLibraryConfigController(apply)
	r.PUT("/emby/config", controller.UpdateEmby)
	r.PUT("/jellyfin/config", controller.UpdateJellyfin)
	r.GET("/jellyfin/config", GetJellyfinConfig)
	return r
}

func TestUpdateEmbyConfigPathMappingsCompatibilityAndClear(t *testing.T) {
	r := setupEmbyConfigControllerTest(t)
	r.GET("/emby/config", GetEmbyConfig)
	config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, ServerURL: "http://emby.local", APIKey: "key", SyncEnabled: true,
		SyncCron: "0 * * * *", PathMappingsJSON: `[{"emby_root":"/emby","local_root":"/mnt/strm"}]`}
	if err := db.Db.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, field string
		count       int
	}{
		{"omitted", "", 1},
		{"null", `,"path_mappings":null`, 1},
		{"empty clears", `,"path_mappings":[]`, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := `{"emby_url":"http://emby.local","emby_api_key":"key","sync_enabled":1,"sync_cron":"0 * * * *","sync_all_libraries":1` + test.field + `}`
			response := requestMediaLibraryConfig(t, r, models.MediaServerEmby, body)
			if response.Status != http.StatusOK {
				t.Fatalf("save failed: %+v", response)
			}
			stored, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
			if err != nil {
				t.Fatal(err)
			}
			if len(stored.PathMappings) != test.count {
				t.Fatalf("mappings = %+v", stored.PathMappings)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/emby/config", nil))
			if !strings.Contains(w.Body.String(), `"path_mappings":[`) || strings.Contains(w.Body.String(), "path_mappings_json") {
				t.Fatalf("GET contract: %s", w.Body.String())
			}
		})
	}
}

func TestUpdateEmbyConfigPathMappingsValidationAndPersistence(t *testing.T) {
	r := setupEmbyConfigControllerTest(t)
	if err := db.Db.AutoMigrate(&models.SyncPath{}, &models.Account{}); err != nil {
		t.Fatal(err)
	}
	accounts := []models.Account{
		{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceType115, UserId: "mapping-owner"},
		{BaseModel: models.BaseModel{ID: 2}, SourceType: models.SourceTypeBaiduPan, UserId: "other-provider"},
		{BaseModel: models.BaseModel{ID: 3}, SourceType: models.SourceType115},
	}
	if err := db.Db.Create(&accounts).Error; err != nil {
		t.Fatal(err)
	}
	syncPath := models.SyncPath{BaseModel: models.BaseModel{ID: 9}, BaseCid: "9", SourceType: models.SourceType115,
		LocalPath: testfs.LocalPath("/qms"), RemotePath: "/Movies", AccountId: 1}
	if err := db.Db.Create(&syncPath).Error; err != nil {
		t.Fatal(err)
	}
	config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, ServerURL: "http://emby.local", SyncEnabled: true, SyncCron: "0 * * * *", LastFullSyncAt: 20}
	if err := db.Db.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	// QMediaSync 可访问根是本机绝对路径，Windows 需要盘符；Emby 侧根保持原格式。
	localRoot := testfs.LocalPath("/mounted")
	response := requestMediaLibraryConfig(t, r, models.MediaServerEmby, fmt.Sprintf(`{"emby_url":"http://emby.local","sync_enabled":1,"sync_cron":"0 * * * *","sync_all_libraries":1,"path_mappings":[{"emby_root":"/external/","local_root":%q,"sync_path_id":9}]}`, localRoot))
	if response.Status != http.StatusOK {
		t.Fatalf("save failed: %+v", response)
	}
	stored, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.PathMappings) != 1 || stored.PathMappings[0].EmbyRoot != "/external" || stored.PathMappings[0].LocalRoot != localRoot || stored.PathMappings[0].SyncPathID != 9 {
		t.Fatalf("mapped config = %+v", stored.PathMappings)
	}
	if stored.LastFullSyncAt != 0 {
		t.Fatalf("mapping changed without resetting watermark: %d", stored.LastFullSyncAt)
	}
	if models.EmbyServerConfigIdentity(&config) != models.EmbyServerConfigIdentity(stored) {
		t.Fatal("mapping changed connection identity")
	}
	for _, test := range []struct {
		name, mappings string
		source         models.SourceType
		accountID      uint
	}{
		{"unknown root", fmt.Sprintf(`[{"emby_root":"/other","local_root":%q,"sync_path_id":99}]`, localRoot), models.SourceType115, 1},
		{"unsupported root", fmt.Sprintf(`[{"emby_root":"/other","local_root":%q,"sync_path_id":9}]`, localRoot), models.SourceTypeLocal, 1},
		{"overlap", fmt.Sprintf(`[{"emby_root":"/other","local_root":%q},{"emby_root":"/other/sub","local_root":%q}]`, localRoot, localRoot), models.SourceType115, 1},
		{"missing account", fmt.Sprintf(`[{"emby_root":"/other","local_root":%q,"sync_path_id":9}]`, localRoot), models.SourceType115, 99},
		{"wrong account provider", fmt.Sprintf(`[{"emby_root":"/other","local_root":%q,"sync_path_id":9}]`, localRoot), models.SourceType115, 2},
		{"missing account identity", fmt.Sprintf(`[{"emby_root":"/other","local_root":%q,"sync_path_id":9}]`, localRoot), models.SourceType115, 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := db.Db.Model(&syncPath).Updates(map[string]any{"source_type": test.source, "account_id": test.accountID}).Error; err != nil {
				t.Fatal(err)
			}
			response := requestMediaLibraryConfig(t, r, models.MediaServerEmby, `{"emby_url":"http://changed.local","path_mappings":`+test.mappings+`}`)
			if response.Status != http.StatusBadRequest {
				t.Fatalf("accepted invalid mapping: %+v", response)
			}
			fresh, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
			if err != nil {
				t.Fatal(err)
			}
			if fresh.ServerURL != stored.ServerURL || fresh.PathMappingsJSON != stored.PathMappingsJSON {
				t.Fatal("rejected save changed config")
			}
		})
	}
}

func TestUpdateEmbyConfigMappingWriteFailureAndConcurrentState(t *testing.T) {
	r := setupEmbyConfigControllerTest(t)
	config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, ServerURL: "http://emby.local", SyncEnabled: true, SyncAllLibraries: true, SyncCron: "0 * * * *",
		PathMappingsJSON: `[{"emby_root":"/emby","local_root":"/mnt/old"}]`}
	if err := db.Db.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Callback().Update().Before("gorm:update").Register("test:reject_mapping_write", func(tx *gorm.DB) {
		if tx.Statement.Table == "media_server_configs" {
			tx.AddError(errors.New("injected mapping write failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	response := requestMediaLibraryConfig(t, r, models.MediaServerEmby, `{"emby_url":"http://emby.local","path_mappings":[]}`)
	if response.Status != http.StatusInternalServerError {
		t.Fatalf("failed write returned success: %+v", response)
	}
	if err := db.Db.Callback().Update().Remove("test:reject_mapping_write"); err != nil {
		t.Fatal(err)
	}
	stored, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
	if err != nil {
		t.Fatal(err)
	}
	if stored.PathMappingsJSON != config.PathMappingsJSON {
		t.Fatal("failed write lost mappings")
	}
	// 同步状态更新不拥有路径配置，不能由空类型化数组触发清空。
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("id = ?", config.ID).Updates(map[string]any{"is_running": true, "last_saved_cursor_at": 99}).Error; err != nil {
		t.Fatal(err)
	}
	response = requestMediaLibraryConfig(t, r, models.MediaServerEmby, `{"emby_url":"http://emby.local","sync_enabled":1,"sync_cron":"0 * * * *","sync_all_libraries":1}`)
	if response.Status != http.StatusOK {
		t.Fatalf("save failed: %+v", response)
	}
	stored, err = models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
	if err != nil {
		t.Fatal(err)
	}
	if stored.PathMappingsJSON != config.PathMappingsJSON || !stored.IsRunning || stored.LastSavedCursorAt != 99 {
		t.Fatalf("lost independent state: %+v", stored)
	}
}

func TestUpdateEmbyConfigMappingLookupAndDecodeFailure(t *testing.T) {
	r := setupEmbyConfigControllerTest(t)
	config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, ServerURL: "http://emby.local", PathMappingsJSON: `[]`}
	if err := db.Db.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	response := requestMediaLibraryConfig(t, r, models.MediaServerEmby, fmt.Sprintf(`{"emby_url":"http://changed.local","path_mappings":[{"emby_root":"/emby","local_root":%q,"sync_path_id":99}]}`, testfs.LocalPath("/mounted")))
	if response.Status != http.StatusInternalServerError || response.ErrorCode != "INTERNAL_ERROR" {
		t.Fatalf("lookup failure hidden: %+v", response)
	}
	if err := db.Db.Model(&config).Update("path_mappings_json", "{corrupt").Error; err != nil {
		t.Fatal(err)
	}
	response = requestMediaLibraryConfig(t, r, models.MediaServerEmby, `{"emby_url":"http://changed.local","path_mappings":[]}`)
	if response.Status != http.StatusInternalServerError || response.ErrorCode != "INTERNAL_ERROR" {
		t.Fatalf("decode failure hidden: %+v", response)
	}
	var persistedURL string
	if err := db.Db.Model(&models.MediaServerConfig{}).Select("server_url").Row().Scan(&persistedURL); err != nil {
		t.Fatal(err)
	}
	if persistedURL != config.ServerURL {
		t.Fatal("failed read overwrote configuration")
	}
}

func requestMediaLibraryConfig(t *testing.T, router *gin.Engine, kind models.MediaServerType, body string) httpapi.APIResponse[json.RawMessage] {
	t.Helper()
	request := httptest.NewRequest(http.MethodPut, "/"+string(kind)+"/config", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, request)
	var response httpapi.APIResponse[json.RawMessage]
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Status != w.Code {
		t.Fatalf("HTTP/body status mismatch: %d %+v", w.Code, response)
	}
	return response
}

func TestGetEmbyLibrariesHidesSecretsOnConnectionFailure(t *testing.T) {
	r := setupEmbyConfigControllerTest(t)
	r.GET("/emby/libraries", GetEmbyLibraries)
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	if err := db.Db.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, ServerURL: server.URL, APIKey: "private-emby-key"}).Error; err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/emby/libraries", nil))
	if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "private-emby-key") {
		t.Fatalf("应返回不含密钥的连接失败：%s", w.Body.String())
	}
}

func TestUpdateEmbyConfigPreservesDailyFullSyncWhenOmitted(t *testing.T) {
	r := setupEmbyConfigControllerTest(t)
	if err := db.Db.Create(&models.MediaServerConfig{
		MediaServerType:           models.MediaServerEmby,
		ServerURL:                 "http://emby.local",
		APIKey:                    "api-key",
		SyncEnabled:               true,
		SyncCron:                  "0 * * * *",
		DailyFirstFullSyncEnabled: true,
	}).Error; err != nil {
		t.Fatalf("创建 MediaServerConfig 失败: %v", err)
	}

	body := bytes.NewBufferString(`{
		"emby_url": "http://emby.local",
		"emby_api_key": "api-key",
		"sync_enabled": 1,
		"sync_cron": "0 * * * *",
		"sync_all_libraries": 1
	}`)
	req := httptest.NewRequest(http.MethodPut, "/emby/config", body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP = %d, body=%s", w.Code, w.Body.String())
	}
	var config models.MediaServerConfig
	if err := db.Db.Where("media_server_type = ?", models.MediaServerEmby).First(&config).Error; err != nil {
		t.Fatalf("查询 MediaServerConfig 失败: %v", err)
	}
	if !config.DailyFirstFullSyncEnabled {
		t.Fatalf("DailyFirstFullSyncEnabled = %v, want true", config.DailyFirstFullSyncEnabled)
	}
}

func TestUpdateEmbyConfigDoesNotOverwriteConcurrentSyncState(t *testing.T) {
	r := setupEmbyConfigControllerTest(t)
	config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, ServerURL: "http://emby.local", APIKey: "key", SyncEnabled: true, SyncAllLibraries: true, SyncCron: "0 * * * *", LastSavedCursorAt: 10}
	if err := db.Db.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	triggered := false
	if err := db.Db.Callback().Update().Before("gorm:update").Register("test:advance_emby_cursor", func(tx *gorm.DB) {
		if triggered || tx.Statement.Table != "media_server_configs" {
			return
		}
		triggered = true
		if err := tx.Session(&gorm.Session{NewDB: true}).Model(&models.MediaServerConfig{}).Where("id = ?", config.ID).Updates(map[string]any{"last_saved_cursor_at": 99, "is_running": true, "sync_mode": models.EmbySyncModeIncremental}).Error; err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer db.Db.Callback().Update().Remove("test:advance_emby_cursor")
	body := bytes.NewBufferString(`{"emby_url":"http://emby.local","emby_api_key":"key","sync_enabled":1,"sync_cron":"0 * * * *","sync_all_libraries":1}`)
	request := httptest.NewRequest(http.MethodPut, "/emby/config", body)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	r.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatal(response.Body.String())
	}
	var fresh models.MediaServerConfig
	db.Db.Where("media_server_type = ?", models.MediaServerEmby).First(&fresh)
	if !triggered || fresh.LastSavedCursorAt != 99 || !fresh.IsRunning || fresh.SyncMode != models.EmbySyncModeIncremental {
		t.Fatalf("settings overwrote concurrent state: %+v", fresh)
	}
}

func TestUpdateEmbyConfigScopeChangeResetsSuccessfulWatermarks(t *testing.T) {
	r := setupEmbyConfigControllerTest(t)
	config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, ServerURL: "http://old-emby.local", APIKey: "key", SyncEnabled: true, SyncCron: "0 * * * *", LastSavedCursorAt: 10, LastFullSyncAt: 20, LastSyncedAt: 20}
	if err := db.Db.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPut, "/emby/config", bytes.NewBufferString(`{"emby_url":"http://new-emby.local","emby_api_key":"key","sync_enabled":1,"sync_cron":"0 * * * *","sync_all_libraries":1}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	r.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatal(response.Body.String())
	}
	var fresh models.MediaServerConfig
	db.Db.Where("media_server_type = ?", models.MediaServerEmby).First(&fresh)
	if fresh.LastSavedCursorAt != 0 || fresh.LastFullSyncAt != 0 || fresh.LastSyncedAt != 0 {
		t.Fatalf("new server retained old watermarks: %+v", fresh)
	}
}

func TestMediaLibraryConfigSaveIsolatedAndExplicitZeros(t *testing.T) {
	router := setupEmbyConfigControllerTest(t)
	router.GET("/emby/config", GetEmbyConfig)
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		body := fmt.Sprintf(`{"%s_url":"http://offline.invalid/%s","%s_api_key":"%s-key","enabled":false,"enable_media_notification":0,"enable_auth":0,"sync_enabled":0,"sync_all_libraries":0,"enable_daily_first_full_sync":0}`, kind, kind, kind, kind)
		response := requestMediaLibraryConfig(t, router, kind, body)
		if response.Status != http.StatusOK {
			t.Fatalf("%s save failed: %+v", kind, response)
		}
		config, err := models.ReadMediaLibraryConfigSnapshot(kind)
		if err != nil {
			t.Fatal(err)
		}
		if config.MediaServerType != kind || config.ID == 0 || config.Enabled || config.MediaNotificationEnabled || config.WebhookAuthEnabled || config.SyncEnabled || config.SyncAllLibraries || config.DailyFirstFullSyncEnabled {
			t.Fatalf("%s explicit zero or ownership changed: %+v", kind, config)
		}
		if config.CreatedAt <= 0 || config.UpdatedAt <= 0 || config.SyncMode != models.EmbySyncModeIdle || config.SelectedLibraries != "[]" {
			t.Fatalf("%s new configuration lost defaults: %+v", kind, config)
		}
	}
	for _, body := range []string{
		`{"jellyfin_url":"http://offline.invalid/jellyfin","jellyfin_api_key":"jellyfin-key","enabled":true,"enable_media_notification":1}`,
		`{"jellyfin_url":"http://offline.invalid/jellyfin","jellyfin_api_key":"jellyfin-key"}`,
		`{"jellyfin_url":"http://offline.invalid/jellyfin","jellyfin_api_key":"jellyfin-key","enabled":null,"enable_media_notification":null}`,
	} {
		if response := requestMediaLibraryConfig(t, router, models.MediaServerJellyfin, body); response.Status != http.StatusOK {
			t.Fatalf("offline save failed: %+v", response)
		}
		config, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerJellyfin)
		if err != nil || !config.Enabled || !config.MediaNotificationEnabled {
			t.Fatalf("omitted enabled/notification lost saved values: %+v %v", config, err)
		}
	}
	if response := requestMediaLibraryConfig(t, router, models.MediaServerJellyfin, `{"jellyfin_url":"http://offline.invalid/jellyfin","enabled":false,"enable_media_notification":0}`); response.Status != http.StatusOK {
		t.Fatal(response)
	}
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		config, err := models.ReadMediaLibraryConfigSnapshot(kind)
		if err != nil || config.Enabled || config.MediaNotificationEnabled || config.ServerURL != "http://offline.invalid/"+string(kind) {
			t.Fatalf("%s explicit disable changed other configuration: %+v %v", kind, config, err)
		}
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/jellyfin/config", nil))
	if !strings.Contains(response.Body.String(), `"jellyfin_url"`) || strings.Contains(response.Body.String(), `"emby_url"`) || !strings.Contains(response.Body.String(), `"last_sync_time"`) || !strings.Contains(response.Body.String(), `"sync_enabled":0`) {
		t.Fatalf("Jellyfin response fields: %s", response.Body)
	}
	embyResponse := httptest.NewRecorder()
	router.ServeHTTP(embyResponse, httptest.NewRequest(http.MethodGet, "/emby/config", nil))
	if !strings.Contains(embyResponse.Body.String(), `"emby_url"`) || strings.Contains(embyResponse.Body.String(), `"jellyfin_url"`) || !strings.Contains(embyResponse.Body.String(), `"last_sync_time"`) || !strings.Contains(embyResponse.Body.String(), `"sync_enabled":0`) {
		t.Fatalf("Emby response fields: %s", embyResponse.Body)
	}
}

func TestMediaLibraryConfigSavedWarningCanRetrySameValues(t *testing.T) {
	router := setupEmbyConfigControllerTest(t)
	if err := db.Db.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin, ServerURL: "http://offline.invalid", APIKey: "old-key"}).Error; err != nil {
		t.Fatal(err)
	}
	saved := false
	if err := db.Db.Callback().Update().After("gorm:after_update").Register("test:mark_config_saved", func(tx *gorm.DB) {
		if tx.Statement.Table == "media_server_configs" {
			saved = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Db.Callback().Update().Remove("test:mark_config_saved") })
	if err := db.Db.Callback().Query().Before("gorm:query").Register("test:fail_config_apply", func(tx *gorm.DB) {
		if saved && tx.Statement.Table == "media_server_configs" {
			tx.AddError(errors.New("injected post-commit reload failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Db.Callback().Query().Remove("test:fail_config_apply") })
	body := `{"jellyfin_url":"http://offline.invalid","jellyfin_api_key":"new-key","enabled":true,"sync_enabled":1}`
	response := requestMediaLibraryConfig(t, router, models.MediaServerJellyfin, body)
	var result struct {
		RestartRequired bool `json:"restart_required"`
	}
	if err := json.Unmarshal(response.Data, &result); err != nil {
		t.Fatal(err)
	}
	if response.Status != http.StatusOK || len(response.Warnings) != 1 || result.RestartRequired {
		t.Fatalf("committed save reported failure or lost application warning: %+v %+v", response, result)
	}
	if err := db.Db.Callback().Query().Remove("test:fail_config_apply"); err != nil {
		t.Fatal(err)
	}
	config, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerJellyfin)
	if err != nil || !config.Enabled || config.APIKey != "new-key" {
		t.Fatalf("application failure rolled back saved values: %+v %v", config, err)
	}
	response = requestMediaLibraryConfig(t, router, models.MediaServerJellyfin, body)
	if err := json.Unmarshal(response.Data, &result); err != nil {
		t.Fatal(err)
	}
	if response.Status != http.StatusOK || len(response.Warnings) != 0 || result.RestartRequired {
		t.Fatalf("same-value application retry failed: %+v %+v", response, result)
	}
}

func TestMediaLibraryLibrariesCanConfigureDisabledService(t *testing.T) {
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		t.Run(string(kind), func(t *testing.T) {
			router := setupEmbyConfigControllerTest(t)
			if err := db.Db.AutoMigrate(&models.EmbyLibrary{}, &models.EmbyLibrarySyncPath{}); err != nil {
				t.Fatal(err)
			}
			id := "101"
			if kind == models.MediaServerJellyfin {
				id = "11111111111111111111111111111111"
			}
			otherKind := models.MediaServerJellyfin
			if kind == models.MediaServerJellyfin {
				otherKind = models.MediaServerEmby
			}
			for _, source := range []models.MediaServerType{kind, otherKind} {
				for _, libraryID := range []string{id, "stale"} {
					if err := db.Db.Create(&models.EmbyLibrary{MediaServerType: source, LibraryId: libraryID, Name: "cached"}).Error; err != nil {
						t.Fatal(err)
					}
					if err := db.Db.Create(&models.EmbyLibrarySyncPath{MediaServerType: source, LibraryId: libraryID, SyncPathId: 1}).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			mode := "nonempty"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/System/Ping" {
					if kind == models.MediaServerJellyfin {
						fmt.Fprint(w, `"Jellyfin Server"`)
					} else {
						fmt.Fprint(w, "Emby Server")
					}
					return
				}
				mediaFoldersPath := "/emby/Library/MediaFolders"
				virtualFoldersPath := "/emby/Library/VirtualFolders"
				if kind == models.MediaServerJellyfin {
					mediaFoldersPath = "/Library/MediaFolders"
					virtualFoldersPath = "/Library/VirtualFolders"
				}
				if r.URL.Path == virtualFoldersPath {
					fmt.Fprintf(w, `[{"ItemId":%q,"Name":"Movies","Locations":["/media/movies","/media/4k"]}]`, id)
					return
				}
				if r.URL.Path != mediaFoldersPath {
					t.Errorf("unexpected configuration lookup: %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				if mode == "upstream-failure" {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				if mode == "missing-items" {
					fmt.Fprint(w, `{}`)
					return
				}
				if mode == "null-items" {
					fmt.Fprint(w, `{"Items":null}`)
					return
				}
				if mode == "filtered-empty" {
					fmt.Fprintf(w, `{"Items":[{"Id":%q,"Name":"Collections","CollectionType":"boxsets"}]}`, id)
					return
				}
				if mode != "nonempty" {
					fmt.Fprint(w, `{"Items":[]}`)
					return
				}
				fmt.Fprintf(w, `{"Items":[{"Id":%q,"Name":"Movies"}]}`, id)
			}))
			defer server.Close()
			config := &models.MediaServerConfig{MediaServerType: kind, ServerURL: server.URL, APIKey: "key"}
			if err := db.Db.Create(config).Error; err != nil {
				t.Fatal(err)
			}
			endpoint := "/" + string(kind) + "/libraries"
			if kind == models.MediaServerJellyfin {
				router.GET(endpoint, GetJellyfinLibraries)
			} else {
				router.GET(endpoint, GetEmbyLibraries)
			}
			for _, stage := range []string{"nonempty", "upstream-failure", "missing-items", "null-items", "empty-cleanup-failure", "empty", "filtered-empty"} {
				t.Run(stage, func(t *testing.T) {
					mode = stage
					if stage == "filtered-empty" {
						if err := db.Db.Create(&models.EmbyLibrary{MediaServerType: kind, LibraryId: id, Name: "cached"}).Error; err != nil {
							t.Fatal(err)
						}
						if err := db.Db.Create(&models.EmbyLibrarySyncPath{MediaServerType: kind, LibraryId: id, SyncPathId: 1}).Error; err != nil {
							t.Fatal(err)
						}
					}
					if stage == "empty-cleanup-failure" {
						if err := db.Db.Callback().Delete().Before("gorm:delete").Register("test:fail_library_cleanup", func(tx *gorm.DB) {
							if tx.Statement.Table == "media_server_library_sync_paths" {
								tx.AddError(errors.New("injected library cleanup failure"))
							}
						}); err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() {
							if err := db.Db.Callback().Delete().Remove("test:fail_library_cleanup"); err != nil {
								t.Fatal(err)
							}
						})
					}
					response := httptest.NewRecorder()
					router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, endpoint, nil))
					var result httpapi.APIResponse[[]models.EmbyLibrary]
					if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
						t.Fatal(err)
					}
					if stage == "upstream-failure" || stage == "missing-items" || stage == "null-items" {
						assertScrapeFailure(t, response, http.StatusBadGateway, "UPSTREAM_ERROR")
					} else {
						wantLibraries, wantWarnings := 1, 0
						if stage == "empty" || stage == "filtered-empty" {
							wantLibraries = 0
						} else if stage == "empty-cleanup-failure" {
							wantWarnings = 1
						}
						if response.Code != http.StatusOK || result.Status != http.StatusOK || len(result.Data) != wantLibraries || len(result.Warnings) != wantWarnings {
							t.Fatalf("unexpected library refresh: %s", response.Body)
						}
						if wantLibraries == 1 && (result.Data[0].LibraryId != id || result.Data[0].Name != "Movies") {
							t.Fatalf("active library was not preserved and refreshed: %s", response.Body)
						}
						if stage == "nonempty" {
							gotLocs := result.Data[0].GetLocations()
							if len(gotLocs) != 2 || gotLocs[0] != "/media/movies" || gotLocs[1] != "/media/4k" {
								t.Fatalf("locations_json 未从 VirtualFolders 持久化：got=%v raw=%q", gotLocs, result.Data[0].LocationsJSON)
							}
						}
					}
					for _, source := range []models.MediaServerType{kind, otherKind} {
						want := int64(1)
						if source == otherKind {
							want = 2
						} else if stage == "empty" || stage == "filtered-empty" {
							want = 0
						}
						for _, table := range []any{&models.EmbyLibrary{}, &models.EmbyLibrarySyncPath{}} {
							var count int64
							if err := db.Db.Model(table).Where("media_server_type = ?", source).Count(&count).Error; err != nil {
								t.Fatal(err)
							}
							if count != want {
								t.Fatalf("%s %T count=%d, want %d", source, table, count, want)
							}
						}
					}
				})
			}
			stored, err := models.ReadMediaLibraryConfigSnapshot(kind)
			if err != nil || stored.Enabled {
				t.Fatalf("lookup enabled the service: %+v %v", stored, err)
			}
		})
	}
}

func TestMediaLibrarySyncStatusDoesNotHideCountFailure(t *testing.T) {
	router := setupEmbyConfigControllerTest(t)
	if err := db.Db.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerEmby}).Error; err != nil {
		t.Fatal(err)
	}
	router.GET("/emby/status", GetEmbySyncStatus)
	for _, available := range []bool{false, true} {
		if available {
			if err := db.Db.AutoMigrate(&models.EmbyMediaItem{}); err != nil {
				t.Fatal(err)
			}
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/emby/status", nil))
		var result httpapi.APIResponse[json.RawMessage]
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if !available && (result.Status != http.StatusInternalServerError || result.ErrorCode != "INTERNAL_ERROR") || available && result.Status != http.StatusOK {
			t.Fatalf("count availability=%v: %s", available, response.Body)
		}
	}
}

func TestMediaLibraryDisableCancelsOnlyCommittedEmbyPreloads(t *testing.T) {
	for _, test := range []struct {
		name string
		kind models.MediaServerType
		fail bool
	}{
		{"Emby disabled", models.MediaServerEmby, false},
		{"Jellyfin disabled", models.MediaServerJellyfin, false},
		{"failed Emby save", models.MediaServerEmby, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var session *embypreload.Session
			router := setupEmbyConfigControllerTestWithApply(t, func(_ context.Context, config *models.MediaServerConfig) error {
				if !config.Enabled {
					session.Deactivate()
					session.Retire()
				}
				return nil
			})
			if err := db.Db.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, ServerURL: "http://offline.invalid", APIKey: "key"}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin, Enabled: true, ServerURL: "http://offline.invalid", APIKey: "key"}).Error; err != nil {
				t.Fatal(err)
			}
			if test.fail {
				if err := db.Db.Callback().Update().Before("gorm:update").Register("test:reject_preload_disable", func(tx *gorm.DB) {
					if tx.Statement.Table == "media_server_configs" {
						tx.AddError(errors.New("injected config failure"))
					}
				}); err != nil {
					t.Fatal(err)
				}
			}
			previous := playback.DefaultPreloader
			preloader := playback.NewPreloader()
			playback.DefaultPreloader = preloader
			defer func() { preloader.Stop(); playback.DefaultPreloader = previous }()
			preloader.Start(t.Context())
			preloader.Apply(true, 1)
			store := cache.NewStore(time.Hour)
			session = embypreload.NewSession(embypreload.SessionOptions{Cache: store.NewScope(), Client: http.DefaultClient,
				Preload: embypreload.PreloadOptions{Instance: "emby302", Coordinator: preloader}})
			defer func() { session.Close(); _ = store.Stop(context.Background()) }()
			started, completed := make(chan string, 2), make(chan string, 2)
			release := make(chan struct{})
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			for index, instance := range []string{"emby302", "fnos:independent"} {
				if !preloader.Submit(playback.PreloadCandidate{Key: instance, Scope: instance, Instance: instance, Kind: playback.PreloadNext,
					Account: playback.PreloadAccount{Provider: "115", AccountID: uint(index + 1), UserID: instance},
					Run: func(ctx context.Context, task *playback.PreloadTask) playback.PreloadResult {
						started <- instance
						select {
						case <-release:
						case <-ctx.Done():
						}
						state := "valid"
						if ctx.Err() != nil || !task.Valid() {
							state = "canceled"
						}
						completed <- instance + ":" + state
						return playback.PreloadResult{Outcome: playback.PreloadSkipped}
					}}) {
					t.Fatal("preload was not admitted")
				}
			}
			for range 2 {
				select {
				case <-started:
				case <-time.After(time.Second):
					t.Fatal("preloads did not start")
				}
			}
			body := fmt.Sprintf(`{"%s_url":"http://offline.invalid","%s_api_key":"key","enabled":false}`, test.kind, test.kind)
			response := requestMediaLibraryConfig(t, router, test.kind, body)
			if (response.Status == http.StatusOK) == test.fail {
				t.Fatalf("unexpected save: %+v", response)
			}
			close(release)
			for range 2 {
				select {
				case result := <-completed:
					want := "valid"
					if strings.HasPrefix(result, "emby302:") && test.kind == models.MediaServerEmby && !test.fail {
						want = "canceled"
					}
					if !strings.HasSuffix(result, ":"+want) {
						t.Fatalf("preload after save: %s, want %s", result, want)
					}
				case <-time.After(time.Second):
					t.Fatal("preloads did not finish")
				}
			}
		})
	}
}

func TestMediaLibraryConfigSavesKeepCommitOrderWithinEachService(t *testing.T) {
	firstCommitted, releaseFirst := make(chan struct{}), make(chan struct{})
	var blockFirst atomic.Bool
	var releaseOnce sync.Once
	var saves sync.WaitGroup
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	defer func() { release(); saves.Wait() }()
	router := setupEmbyConfigControllerTestWithApply(t, func(_ context.Context, config *models.MediaServerConfig) error {
		if config.MediaServerType == models.MediaServerEmby && blockFirst.CompareAndSwap(false, true) {
			close(firstCommitted)
			<-releaseFirst
		}
		return nil
	})
	if err := db.Db.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, ServerURL: "http://offline.invalid", APIKey: "key"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin}).Error; err != nil {
		t.Fatal(err)
	}
	submit := func(kind models.MediaServerType, enabled bool, done chan<- *httptest.ResponseRecorder) {
		defer saves.Done()
		body := fmt.Sprintf(`{"%s_url":"http://offline.invalid","%s_api_key":"key","enabled":%t}`, kind, kind, enabled)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/"+string(kind)+"/config", strings.NewReader(body)))
		done <- response
	}
	waitResponse := func(done <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		t.Helper()
		select {
		case response := <-done:
			return response
		case <-time.After(time.Second):
			release()
			t.Fatal("configuration save did not finish")
			return nil
		}
	}
	firstDone, secondDone, jellyfinDone := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	saves.Add(1)
	go submit(models.MediaServerEmby, false, firstDone)
	select {
	case <-firstCommitted:
	case <-time.After(time.Second):
		t.Fatal("first save did not reach its commit boundary")
	}
	saves.Add(2)
	go submit(models.MediaServerEmby, true, secondDone)
	go submit(models.MediaServerJellyfin, true, jellyfinDone)
	responses := []*httptest.ResponseRecorder{waitResponse(jellyfinDone)}
	var overtaking *httptest.ResponseRecorder
	select {
	case overtaking = <-secondDone:
	case <-time.After(100 * time.Millisecond):
	}
	release()
	responses = append(responses, waitResponse(firstDone))
	if overtaking == nil {
		responses = append(responses, waitResponse(secondDone))
	} else {
		responses = append(responses, overtaking)
	}
	for _, response := range responses {
		var result httpapi.APIResponse[json.RawMessage]
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Status != http.StatusOK {
			t.Fatalf("configuration save failed: %s (%v)", response.Body, err)
		}
	}
	if overtaking != nil {
		t.Fatal("a later Emby save overtook the first committed save and its runtime publication")
	}
	config, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
	if err != nil || !config.Enabled {
		t.Fatalf("last committed Emby value was lost: %+v %v", config, err)
	}
}

func TestMediaLibraryConfigCancellationFollowsCommitBoundary(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprintf("committed=%t", committed), func(t *testing.T) {
			applied := make(chan error, 1)
			// 取消可能丢弃 SQLite 的唯一连接，文件库保留需要核验的回滚结果。
			router := setupEmbyConfigControllerTestWithApply(t, func(ctx context.Context, config *models.MediaServerConfig) error {
				applied <- ctx.Err()
				return nil
			}, filepath.Join(t.TempDir(), "emby-cancel.db"))
			if err := db.Db.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerEmby, ServerURL: "http://original.invalid", APIKey: "old"}).Error; err != nil {
				t.Fatal(err)
			}
			reached, release := make(chan struct{}), make(chan struct{})
			releaseSave := sync.OnceFunc(func() { close(release) })
			callback := func(tx *gorm.DB) {
				if tx.Statement.Table == "media_server_configs" {
					close(reached)
					<-release
				}
			}
			var err error
			if committed {
				err = db.Db.Callback().Update().After("gorm:commit_or_rollback_transaction").Register("test:cancel_media_save", callback)
			} else {
				err = db.Db.Callback().Update().Before("gorm:update").Register("test:cancel_media_save", callback)
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Db.Callback().Update().Remove("test:cancel_media_save") })
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			finished := make(chan *httptest.ResponseRecorder, 1)
			var saves sync.WaitGroup
			defer func() { releaseSave(); saves.Wait() }()
			saves.Go(func() {
				request := httptest.NewRequest(http.MethodPut, "/emby/config", strings.NewReader(`{"emby_url":"http://saved.invalid","emby_api_key":"new","enabled":true}`)).WithContext(ctx)
				response := httptest.NewRecorder()
				router.ServeHTTP(response, request)
				finished <- response
			})
			select {
			case <-reached:
			case <-time.After(time.Second):
				t.Fatal("save did not reach commit boundary")
			}
			cancel()
			releaseSave()
			select {
			case response := <-finished:
				var result httpapi.APIResponse[json.RawMessage]
				if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || (result.Status == http.StatusOK) != committed {
					t.Fatalf("cancelled save response: %s (%v)", response.Body, err)
				}
			case <-time.After(time.Second):
				t.Fatal("cancelled save did not finish")
			}
			config, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
			wantURL := "http://original.invalid"
			if committed {
				wantURL = "http://saved.invalid"
			}
			if err != nil || config.ServerURL != wantURL {
				t.Fatalf("saved configuration=%+v, err=%v", config, err)
			}
			if committed {
				select {
				case err := <-applied:
					if err != nil {
						t.Fatalf("committed application inherited browser cancellation: %v", err)
					}
				default:
					t.Fatal("committed configuration was not applied")
				}
			} else {
				select {
				case <-applied:
					t.Fatal("cancelled uncommitted configuration was applied")
				default:
				}
			}
		})
	}
}

func TestEmbyConfigProxyOptionsAndCustomAssetsRoundTripPreserveAndClear(t *testing.T) {
	var appliedConfigs []*models.MediaServerConfig
	r := setupEmbyConfigControllerTestWithApply(t, func(_ context.Context, cfg *models.MediaServerConfig) error {
		cloned := *cfg
		appliedConfigs = append(appliedConfigs, &cloned)
		return nil
	})
	r.GET("/emby/config", GetEmbyConfig)

	// 1) 保存带 proxy_options 与 custom_assets 的 Emby 配置。
	saveBody := `{
		"enabled": true,
		"emby_url": "http://emby.local:8096",
		"emby_api_key": "emby-key",
		"proxy_options": {
			"insecure_skip_verify": true,
			"images_original": true,
			"images_quality": 85,
			"download_strategy": "origin",
			"proxy_error_strategy": "reject",
			"resort_random_items": false,
			"cache_enable": true,
			"cache_expired": "12h"
		},
		"custom_assets": [
			{"name": "theme", "kind": "inline", "asset_type": "css", "content": "body{background:#000}", "enabled": true},
			{"name": "plugin", "kind": "url", "asset_type": "js", "content": "https://cdn.example.com/plugin.js", "enabled": false}
		]
	}`
	resp := requestMediaLibraryConfig(t, r, models.MediaServerEmby, saveBody)
	if resp.Status != http.StatusOK {
		t.Fatalf("save with proxy_options/custom_assets failed: %+v", resp)
	}
	if len(appliedConfigs) != 1 {
		t.Fatalf("expected apply called once, got %d", len(appliedConfigs))
	}
	appliedOpts, err := appliedConfigs[0].GetProxyOptions()
	if err != nil || !appliedOpts.InsecureSkipVerify || !appliedOpts.ImagesOriginal || appliedOpts.ImagesQuality != 85 || appliedOpts.CacheExpired != "12h" || appliedOpts.ResortRandomItems {
		t.Fatalf("applied proxy_options mismatch: %+v err=%v", appliedOpts, err)
	}
	appliedAssets, err := appliedConfigs[0].GetCustomAssets()
	if err != nil || len(appliedAssets) != 2 || appliedAssets[0].Name != "theme" || appliedAssets[1].Content != "https://cdn.example.com/plugin.js" {
		t.Fatalf("applied custom_assets mismatch: %+v err=%v", appliedAssets, err)
	}

	// 2) GET /emby/config 应完整返回 proxy_options 和 custom_assets。
	getW := httptest.NewRecorder()
	r.ServeHTTP(getW, httptest.NewRequest(http.MethodGet, "/emby/config", nil))
	var getResp httpapi.APIResponse[struct {
		Exists bool                  `json:"exists"`
		Config embyConfigResponseDTO `json:"config"`
	}]
	if err := json.Unmarshal(getW.Body.Bytes(), &getResp); err != nil {
		t.Fatal(err)
	}
	if !getResp.Data.Exists || !getResp.Data.Config.ProxyOptions.InsecureSkipVerify || getResp.Data.Config.ProxyOptions.ImagesQuality != 85 || len(getResp.Data.Config.CustomAssets) != 2 {
		t.Fatalf("GET /emby/config mismatch: %s", getW.Body.String())
	}

	// 3) 旧调用方省略 proxy_options 和 custom_assets 时，绝不清空已保存值。
	resp = requestMediaLibraryConfig(t, r, models.MediaServerEmby, `{"enabled":true,"emby_url":"http://emby.local:8096","emby_api_key":"emby-key"}`)
	if resp.Status != http.StatusOK {
		t.Fatalf("legacy omit save failed: %+v", resp)
	}
	stored, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
	if err != nil {
		t.Fatal(err)
	}
	if opts, err := stored.GetProxyOptions(); err != nil || !opts.InsecureSkipVerify || opts.ImagesQuality != 85 {
		t.Fatalf("omitted proxy_options wiped saved options: %+v err=%v", opts, err)
	}
	if assets, err := stored.GetCustomAssets(); err != nil || len(assets) != 2 {
		t.Fatalf("omitted custom_assets wiped saved assets: %+v err=%v", assets, err)
	}

	// 4) 显式传入 custom_assets: [] 应清空自定义资源列表，同时保留 proxy_options。
	resp = requestMediaLibraryConfig(t, r, models.MediaServerEmby, `{"enabled":true,"emby_url":"http://emby.local:8096","emby_api_key":"emby-key","custom_assets":[]}`)
	if resp.Status != http.StatusOK {
		t.Fatalf("explicit clear custom_assets failed: %+v", resp)
	}
	stored, err = models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
	if err != nil {
		t.Fatal(err)
	}
	if assets, err := stored.GetCustomAssets(); err != nil || len(assets) != 0 {
		t.Fatalf("explicit empty custom_assets did not clear: %+v err=%v", assets, err)
	}
	if opts, err := stored.GetProxyOptions(); err != nil || !opts.InsecureSkipVerify {
		t.Fatalf("clearing custom_assets modified proxy_options: %+v err=%v", opts, err)
	}

	// 5) 非法 custom_assets URL 应返回 400 且保留现有数据。
	badResp := requestMediaLibraryConfig(t, r, models.MediaServerEmby, `{"enabled":true,"emby_url":"http://emby.local:8096","emby_api_key":"emby-key","custom_assets":[{"name":"xss","kind":"url","asset_type":"js","content":"javascript:alert(1)","enabled":true}]}`)
	if badResp.Status != http.StatusBadRequest {
		t.Fatalf("invalid custom_assets should return 400: %+v", badResp)
	}
}

func TestEmbyConfigPartialProxyOptionsPatchPreservesSavedNonDefaultFields(t *testing.T) {
	var lastApplied *models.MediaServerConfig
	r := setupEmbyConfigControllerTestWithApply(t, func(_ context.Context, cfg *models.MediaServerConfig) error {
		cloned := *cfg
		lastApplied = &cloned
		return nil
	})
	r.GET("/emby/config", GetEmbyConfig)

	// 1) 保存一组非默认 proxy_options（cache_enable 初始为 false）。
	initialBody := `{
		"enabled": true,
		"emby_url": "http://emby.local:8096",
		"emby_api_key": "emby-key",
		"proxy_options": {
			"insecure_skip_verify": true,
			"images_original": true,
			"images_quality": 85,
			"download_strategy": "origin",
			"proxy_error_strategy": "reject",
			"resort_random_items": false,
			"cache_enable": false,
			"cache_expired": "12h"
		}
	}`
	resp := requestMediaLibraryConfig(t, r, models.MediaServerEmby, initialBody)
	if resp.Status != http.StatusOK {
		t.Fatalf("initial save failed: %+v", resp)
	}

	// 2) 发送仅包含 {"cache_enable": true} 的部分 proxy_options 更新。
	patchBody := `{
		"enabled": true,
		"emby_url": "http://emby.local:8096",
		"emby_api_key": "emby-key",
		"proxy_options": {
			"cache_enable": true
		}
	}`
	resp = requestMediaLibraryConfig(t, r, models.MediaServerEmby, patchBody)
	if resp.Status != http.StatusOK {
		t.Fatalf("partial patch save failed: %+v", resp)
	}

	want := models.EmbyProxyOptions{
		InsecureSkipVerify: true,
		ImagesOriginal:     true,
		ImagesQuality:      85,
		DownloadStrategy:   "origin",
		ProxyErrorStrategy: "reject",
		ResortRandomItems:  false,
		CacheEnable:        true,
		CacheExpired:       "12h",
	}

	// 3) 校验持久化快照、apply 回调以及 GET /emby/config 均完整保留全部非默认字段。
	stored, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
	if err != nil {
		t.Fatal(err)
	}
	storedOpts, err := stored.GetProxyOptions()
	if err != nil || storedOpts != want {
		t.Fatalf("stored proxy_options = %+v (err=%v), want %+v", storedOpts, err, want)
	}
	if lastApplied == nil {
		t.Fatal("apply callback was not invoked")
	}
	appliedOpts, err := lastApplied.GetProxyOptions()
	if err != nil || appliedOpts != want {
		t.Fatalf("applied proxy_options = %+v (err=%v), want %+v", appliedOpts, err, want)
	}

	getW := httptest.NewRecorder()
	r.ServeHTTP(getW, httptest.NewRequest(http.MethodGet, "/emby/config", nil))
	var getResp httpapi.APIResponse[struct {
		Exists bool                  `json:"exists"`
		Config embyConfigResponseDTO `json:"config"`
	}]
	if err := json.Unmarshal(getW.Body.Bytes(), &getResp); err != nil {
		t.Fatal(err)
	}
	if !getResp.Data.Exists || getResp.Data.Config.ProxyOptions != want {
		t.Fatalf("GET /emby/config proxy_options = %+v, want %+v", getResp.Data.Config.ProxyOptions, want)
	}
	if strings.Contains(getW.Body.String(), "local_media_root") {
		t.Fatalf("GET /emby/config must not expose local_media_root: %s", getW.Body.String())
	}

	// 4) 显式非法部分补丁返回 400，且不破坏已保存配置。
	badPatch := requestMediaLibraryConfig(t, r, models.MediaServerEmby, `{"enabled":true,"emby_url":"http://emby.local:8096","emby_api_key":"emby-key","proxy_options":{"images_quality":0}}`)
	if badPatch.Status != http.StatusBadRequest {
		t.Fatalf("invalid partial patch should return 400: %+v", badPatch)
	}
	storedAfterBad, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
	if err != nil {
		t.Fatal(err)
	}
	afterBadOpts, err := storedAfterBad.GetProxyOptions()
	if err != nil || afterBadOpts != want {
		t.Fatalf("invalid partial patch modified stored options: %+v (err=%v), want %+v", afterBadOpts, err, want)
	}
}
