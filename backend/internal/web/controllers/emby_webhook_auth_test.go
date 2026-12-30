package controllers

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"

	"github.com/gin-gonic/gin"
)

func setupWebhookAPIKeyTest(t *testing.T) (*gin.Engine, string) {
	t.Helper()

	gin.SetMode(gin.TestMode)
	previousLogger := helpers.AppLogger
	t.Cleanup(func() { helpers.AppLogger = previousLogger })
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	setupControllerTestDB(t, &models.User{}, &models.ApiKey{}, &models.MediaServerConfig{})
	user := &models.User{Username: "admin", Password: "hashed"}
	if err := db.Db.Create(user).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	_, rawKey, err := models.CreateAPIKey(user.ID, "emby webhook")
	if err != nil {
		t.Fatalf("创建 API Key 失败: %v", err)
	}
	config := &models.MediaServerConfig{
		MediaServerType:    models.MediaServerEmby,
		ServerURL:          "http://emby.example",
		APIKey:             "emby-api-key",
		WebhookAuthEnabled: true,
	}

	if err := db.Db.Create(config).Error; err != nil {
		t.Fatal(err)
	}

	r := gin.New()
	r.POST("/emby/webhook", Webhook)
	return r, rawKey
}

func TestWebhookAPIKeySupportsHeaderAndPreservesQuery(t *testing.T) {
	cases := []struct {
		name       string
		setAPIKey  func(req *http.Request, rawKey string)
		requestURI string
	}{
		{
			name:       "通过 X-API-Key 请求头鉴权",
			requestURI: "/emby/webhook",
			setAPIKey: func(req *http.Request, rawKey string) {
				req.Header.Set(apiKeyHeaderName, rawKey)
			},
		},
		{
			name:       "兼容 api_key 查询参数鉴权",
			requestURI: "/emby/webhook",
			setAPIKey: func(req *http.Request, rawKey string) {
				req.URL.RawQuery = "api_key=" + rawKey
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, rawKey := setupWebhookAPIKeyTest(t)
			req := httptest.NewRequest(http.MethodPost, tc.requestURI, bytes.NewBufferString(`{"Event":"system.test"}`))
			tc.setAPIKey(req, rawKey)
			w := httptest.NewRecorder()

			r.ServeHTTP(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("HTTP = %d, body=%s", w.Code, w.Body.String())
			}
		})
	}
}

func TestWebhookAPIKeyRejectsBeforeReadingBody(t *testing.T) {
	for _, name := range []string{"missing", "invalid", "header_precedes_query", "unconfigured"} {
		t.Run(name, func(t *testing.T) {
			router, rawKey := setupWebhookAPIKeyTest(t)
			request := httptest.NewRequest(http.MethodPost, "/emby/webhook", bytes.NewBufferString("invalid JSON"))
			if name == "unconfigured" {
				if err := db.Db.Model(&models.MediaServerConfig{}).Where("id > 0").Update("server_url", "").Error; err != nil {
					t.Fatal(err)
				}
			} else if name != "missing" {
				request.Header.Set(apiKeyHeaderName, "invalid-key")
			}
			if name == "header_precedes_query" {
				request.URL.RawQuery = "api_key=" + rawKey
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("authentication must precede body parsing: %d %s", response.Code, response.Body.String())
			}
		})
	}
}

func TestWebhookAPIKeyRejectLogsRedactedAndThrottled(t *testing.T) {
	router, _ := setupWebhookAPIKeyTest(t)
	var logs bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logs, "", 0)}
	webhookRejectLogger.mu.Lock()
	clear(webhookRejectLogger.entries)
	webhookRejectLogger.mu.Unlock()

	// 1. 缺少 API Key 应输出明确告警。
	reqMissing := httptest.NewRequest(http.MethodPost, "/emby/webhook", bytes.NewBufferString(`{}`))
	reqMissing.RemoteAddr = "192.0.2.10:12345"
	w1 := httptest.NewRecorder()
	router.ServeHTTP(w1, reqMissing)
	if w1.Code != http.StatusUnauthorized {
		t.Fatalf("missing key status=%d", w1.Code)
	}
	if !strings.Contains(logs.String(), "未携带 API Key") {
		t.Fatalf("缺少 API Key 未输出诊断日志: %q", logs.String())
	}

	// 2. 错误 API Key 应输出脱敏告警（绝不泄露密钥明文），且 1 分钟内同源重复失败应节流。
	const secretWrongKey = "super-secret-wrong-key-12345"
	logs.Reset()
	for range 3 {
		reqWrong := httptest.NewRequest(http.MethodPost, "/emby/webhook?api_key="+secretWrongKey, bytes.NewBufferString(`{}`))
		reqWrong.RemoteAddr = "192.0.2.10:12346"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, reqWrong)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("wrong key status=%d", w.Code)
		}
	}
	out := logs.String()
	if !strings.Contains(out, "API Key 无效或已停用") {
		t.Fatalf("错误 API Key 未输出诊断日志: %q", out)
	}
	if strings.Contains(out, secretWrongKey) {
		t.Fatalf("诊断日志泄露了 API Key 明文: %q", out)
	}
	if strings.Count(strings.TrimSpace(out), "\n") != 0 {
		t.Fatalf("同来源高频鉴权失败未节流: %q", out)
	}

	// 3. Jellyfin 路由缺少 API Key 同样输出脱敏告警。
	jfRouter := gin.New()
	jfRouter.POST("/jellyfin/webhook", JellyfinWebhook)
	if err := db.Db.Create(&models.MediaServerConfig{
		MediaServerType:    models.MediaServerJellyfin,
		ServerURL:          "http://jellyfin.example",
		APIKey:             "jf-key",
		WebhookAuthEnabled: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	reqJF := httptest.NewRequest(http.MethodPost, "/jellyfin/webhook", bytes.NewBufferString(`{}`))
	reqJF.RemoteAddr = "192.0.2.11:12345"
	wJF := httptest.NewRecorder()
	jfRouter.ServeHTTP(wJF, reqJF)
	if wJF.Code != http.StatusUnauthorized || !strings.Contains(logs.String(), "Jellyfin Webhook 鉴权失败") {
		t.Fatalf("Jellyfin 缺 Key 未输出脱敏告警: code=%d log=%q", wJF.Code, logs.String())
	}
}
