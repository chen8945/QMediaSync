package controllers

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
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
