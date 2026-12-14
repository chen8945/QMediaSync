package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
)

func setupLogSettingControllerTest(t *testing.T) (*gin.Engine, *bytes.Buffer) {
	t.Helper()

	gin.SetMode(gin.TestMode)

	oldConfigDir := helpers.ConfigDir
	oldGlobalConfig := helpers.GlobalConfig
	oldSettings := configsettings.SettingsGlobal
	oldLogLevel := helpers.ConfiguredLogLevel()
	oldAppLogger := helpers.AppLogger
	oldV115Log := helpers.V115Log
	oldOpenListLog := helpers.OpenListLog
	oldBaiduPanLog := helpers.BaiduPanLog
	oldTMDBLog := helpers.TMDBLog
	t.Cleanup(func() {
		helpers.ConfigDir = oldConfigDir
		helpers.GlobalConfig = oldGlobalConfig
		configsettings.SettingsGlobal = oldSettings
		configruntime.Reset()
		helpers.SetGlobalLogLevel(oldLogLevel)
		helpers.AppLogger = oldAppLogger
		helpers.V115Log = oldV115Log
		helpers.OpenListLog = oldOpenListLog
		helpers.BaiduPanLog = oldBaiduPanLog
		helpers.TMDBLog = oldTMDBLog
	})

	helpers.ConfigDir = t.TempDir()
	helpers.GlobalConfig = *helpers.MakeDefaultConfig()
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	if err := helpers.SaveConfig(&helpers.GlobalConfig); err != nil {
		t.Fatalf("保存测试配置失败: %v", err)
	}

	var logBuf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	helpers.V115Log = &helpers.QLogger{Logger: log.New(&bytes.Buffer{}, "", 0)}
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(&bytes.Buffer{}, "", 0)}
	helpers.BaiduPanLog = &helpers.QLogger{Logger: log.New(&bytes.Buffer{}, "", 0)}
	helpers.TMDBLog = &helpers.QLogger{Logger: log.New(&bytes.Buffer{}, "", 0)}

	setupControllerTestDB(t, &models.Settings{})
	defaultSettings := models.DefaultV75Settings()
	if err := db.Db.Create(&defaultSettings).Error; err != nil {
		t.Fatalf("初始化测试 settings 失败: %v", err)
	}
	configsettings.LoadSettings()

	r := gin.New()
	r.GET("/setting/log", GetLogSetting)
	r.POST("/setting/log", UpdateLogSetting)
	return r, &logBuf
}

func TestGetLogSettingReturnsCurrentLogLevel(t *testing.T) {
	r, _ := setupLogSettingControllerTest(t)
	if _, err := configsettings.UpdateLogSettingPatchInDB(context.Background(), helpers.LogSettingPatch{Level: helpers.LogLevelWarn}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/setting/log", nil)
	w := httptest.NewRecorder()

	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP = %d, body=%s", w.Code, w.Body.String())
	}
	var resp httpapi.APIResponse[LogSettingResponse]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("Code = %d, want %d", resp.Status, http.StatusOK)
	}
	if resp.Data.Level != "warn" {
		t.Fatalf("level = %q, want warn", resp.Data.Level)
	}
	if strings.Join(resp.Data.Levels, ",") != "debug,info,warn,error" {
		t.Fatalf("levels = %v", resp.Data.Levels)
	}
	if resp.Data.MaxSizeBytes != 10*1024*1024 || resp.Data.MaxBackups != 15 || resp.Data.MaxAgeDays != 7 {
		t.Fatalf("日志轮转参数 = %+v, want 10MiB/15/7", resp.Data)
	}
}

func TestUpdateLogSettingTakesEffectImmediatelyAfterSave(t *testing.T) {
	r, logBuf := setupLogSettingControllerTest(t)
	beforeConfigYAML, err := os.ReadFile(filepath.Join(helpers.ConfigDir, "config.yaml"))
	if err != nil {
		t.Fatalf("读取初始 config.yaml 失败: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/setting/log", strings.NewReader(`{"level":"debug","max_size_bytes":20971520,"max_backups":5,"max_age_days":14}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP = %d, body=%s", w.Code, w.Body.String())
	}
	var resp httpapi.APIResponse[LogSettingResponse]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("Code = %d, message=%s", resp.Status, resp.Message)
	}
	if helpers.GlobalConfig.Log.Level != "debug" {
		t.Fatalf("GlobalConfig.Log.Level = %q, want debug", helpers.GlobalConfig.Log.Level)
	}
	if helpers.GlobalConfig.Log.MaxSizeBytes != 20*1024*1024 || helpers.GlobalConfig.Log.MaxBackups != 5 || helpers.GlobalConfig.Log.MaxAgeDays != 14 {
		t.Fatalf("GlobalConfig.Log 轮转参数 = %+v, want 20MiB/5/14", helpers.GlobalConfig.Log)
	}

	var stored models.Settings
	if err := db.Db.First(&stored).Error; err != nil {
		t.Fatalf("读取数据库 settings 失败: %v", err)
	}
	if stored.LogLevel != "debug" || stored.LogMaxSizeBytes != 20*1024*1024 || stored.LogMaxBackups != 5 || stored.LogMaxAgeDays != 14 {
		t.Fatalf("数据库日志设置未持久化: level=%q size=%d backups=%d age=%d", stored.LogLevel, stored.LogMaxSizeBytes, stored.LogMaxBackups, stored.LogMaxAgeDays)
	}
	snap := configruntime.Current()
	if snap.LogPolicy.Level != "debug" || snap.LogPolicy.MaxSizeBytes != 20*1024*1024 || snap.LogPolicy.MaxBackups != 5 || snap.LogPolicy.MaxAgeDays != 14 {
		t.Fatalf("configruntime 日志快照未发布: %+v", snap.LogPolicy)
	}

	afterConfigYAML, err := os.ReadFile(filepath.Join(helpers.ConfigDir, "config.yaml"))
	if err != nil {
		t.Fatalf("读取更新后 config.yaml 失败: %v", err)
	}
	if string(afterConfigYAML) != string(beforeConfigYAML) {
		t.Fatalf("日志设置应持久化到 DB 而不应改写 config.yaml: before=%s after=%s", string(beforeConfigYAML), string(afterConfigYAML))
	}

	helpers.AppLogger.Debug("debug message")
	if got := logBuf.String(); !strings.Contains(got, "[DEBUG] debug message") {
		t.Fatalf("保存后运行中的 logger 未立即切换到 debug: %s", got)
	}
}

func TestUpdateLogSettingSupportsLogLevelOnlyPayload(t *testing.T) {
	r, _ := setupLogSettingControllerTest(t)
	if _, err := configsettings.UpdateLogSettingInDB(context.Background(), "info", 20*1024*1024, 5, 14); err != nil {
		t.Fatalf("初始化 DB 日志轮转参数失败: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/setting/log", strings.NewReader(`{"level":"debug"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP = %d, body=%s", w.Code, w.Body.String())
	}
	var resp httpapi.APIResponse[LogSettingResponse]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("Code = %d, message=%s", resp.Status, resp.Message)
	}
	if helpers.GlobalConfig.Log.Level != "debug" {
		t.Fatalf("GlobalConfig.Log.Level = %q, want debug", helpers.GlobalConfig.Log.Level)
	}
	if helpers.GlobalConfig.Log.MaxSizeBytes != 20*1024*1024 || helpers.GlobalConfig.Log.MaxBackups != 5 || helpers.GlobalConfig.Log.MaxAgeDays != 14 {
		t.Fatalf("缺省轮转参数应沿用当前配置: %+v", helpers.GlobalConfig.Log)
	}
	var stored models.Settings
	if err := db.Db.First(&stored).Error; err != nil {
		t.Fatalf("读取数据库 settings 失败: %v", err)
	}
	if stored.LogLevel != "debug" || stored.LogMaxSizeBytes != 20*1024*1024 || stored.LogMaxBackups != 5 || stored.LogMaxAgeDays != 14 {
		t.Fatalf("缺省轮转参数在 DB 中应保留: level=%q size=%d backups=%d age=%d", stored.LogLevel, stored.LogMaxSizeBytes, stored.LogMaxBackups, stored.LogMaxAgeDays)
	}
}

func TestLogSettingPreservesBootEnvOverrideUntilRuntimeUpdate(t *testing.T) {
	r, logBuf := setupLogSettingControllerTest(t)
	t.Setenv(helpers.BootLogLevelEnv, "error")

	// 重新从数据库加载设置时，QMS_BOOT_LOG_LEVEL 仅覆盖运行态日志等级，不覆盖数据库存储值。
	configsettings.LoadSettings()
	if helpers.ConfiguredLogLevel() != helpers.LogLevelError {
		t.Fatalf("启动环境变量覆盖未生效: configured=%s, want error", helpers.ConfiguredLogLevel())
	}
	var stored models.Settings
	if err := db.Db.First(&stored).Error; err != nil {
		t.Fatalf("读取数据库 settings 失败: %v", err)
	}
	if stored.LogLevel != "info" {
		t.Fatalf("启动覆盖不应改写 DB log_level: got %q, want info", stored.LogLevel)
	}

	helpers.AppLogger.Info("suppressed info message")
	if strings.Contains(logBuf.String(), "suppressed info message") {
		t.Fatalf("QMS_BOOT_LOG_LEVEL=error 时不应输出 info 日志: %s", logBuf.String())
	}

	// 运行时显式通过接口更新日志等级后，应立即覆盖运行态并落库。
	req := httptest.NewRequest(http.MethodPost, "/setting/log", strings.NewReader(`{"level":"debug"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP = %d, body=%s", w.Code, w.Body.String())
	}
	if helpers.ConfiguredLogLevel() != helpers.LogLevelDebug {
		t.Fatalf("显式更新后运行态日志等级未切换: got %s, want debug", helpers.ConfiguredLogLevel())
	}
	helpers.AppLogger.Debug("runtime debug enabled")
	if !strings.Contains(logBuf.String(), "runtime debug enabled") {
		t.Fatalf("显式更新后 debug 日志未输出: %s", logBuf.String())
	}
}

func TestUpdateLogSettingRejectsInvalidLogLevel(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "未知等级", body: `{"level":"verbose","max_size_bytes":10485760,"max_backups":3,"max_age_days":7}`},
		{name: "空白等级", body: `{"level":" ","max_size_bytes":10485760,"max_backups":3,"max_age_days":7}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := setupLogSettingControllerTest(t)

			req := httptest.NewRequest(http.MethodPost, "/setting/log", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			r.ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("HTTP = %d, body=%s", w.Code, w.Body.String())
			}
			var resp httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("解析响应失败: %v", err)
			}
			if resp.Status != http.StatusBadRequest {
				t.Fatalf("Code = %d, want %d", resp.Status, http.StatusBadRequest)
			}
			if helpers.GlobalConfig.Log.Level != "info" {
				t.Fatalf("非法保存不应修改日志等级，got %q", helpers.GlobalConfig.Log.Level)
			}
		})
	}
}

func TestUpdateLogSettingRejectsInvalidRotationParams(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "单文件最大大小为 0", body: `{"level":"info","max_size_bytes":0,"max_backups":3,"max_age_days":7}`},
		{name: "单文件最大大小小于 1 MiB", body: `{"level":"info","max_size_bytes":1048575,"max_backups":3,"max_age_days":7}`},
		{name: "单文件最大大小大于 1024 MiB", body: `{"level":"info","max_size_bytes":1073741825,"max_backups":3,"max_age_days":7}`},
		{name: "备份数为 0", body: `{"level":"info","max_size_bytes":10485760,"max_backups":0,"max_age_days":7}`},
		{name: "保留天数为 0", body: `{"level":"info","max_size_bytes":10485760,"max_backups":3,"max_age_days":0}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := setupLogSettingControllerTest(t)

			req := httptest.NewRequest(http.MethodPost, "/setting/log", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			r.ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("HTTP = %d, body=%s", w.Code, w.Body.String())
			}
			var resp httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("解析响应失败: %v", err)
			}
			if resp.Status != http.StatusBadRequest {
				t.Fatalf("Code = %d, want %d", resp.Status, http.StatusBadRequest)
			}
			if helpers.GlobalConfig.Log.MaxSizeBytes != 10*1024*1024 || helpers.GlobalConfig.Log.MaxBackups != 15 || helpers.GlobalConfig.Log.MaxAgeDays != 7 {
				t.Fatalf("非法保存不应修改轮转参数: %+v", helpers.GlobalConfig.Log)
			}
		})
	}
}
