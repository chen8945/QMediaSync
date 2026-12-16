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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
	"qmediasync/internal/providers/ai"
	"qmediasync/internal/providers/tmdb"
	synccron "qmediasync/internal/scheduler/cron"
)

func TestAISettingsFailureKeepsDraftPrivateAndClassifiesTimeout(t *testing.T) {
	conn := setupControllerTestDB(t, &models.ScrapeSettings{})
	previousSettings, previousLogger := configsettings.GetScrapeSettingsSnapshot(), helpers.AppLogger
	var logs bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logs, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = previousLogger })
	saved := previousSettings
	saved.BaseModel = models.BaseModel{}
	saved.AiApiKey, saved.AiBaseUrl, saved.AiModelName, saved.AiTimeoutSeconds = "saved-key", "http://saved.invalid", "saved-model", 60
	if err := conn.Create(&saved).Error; err != nil {
		t.Fatal(err)
	}
	if configsettings.LoadScrapeSettings() == nil {
		t.Fatal("load saved settings")
	}
	if err := configsettings.StartSettingsRuntime(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := configsettings.StopSettingsRuntime(context.Background()); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(func() {
		if err := configsettings.SaveAISettings(context.Background(), previousSettings); err != nil {
			t.Error(err)
		}
	})
	before := configsettings.GetScrapeSettingsSnapshot()
	router := gin.New()
	router.POST("/scrape/ai-test", TestAiSettings)
	const secret, detail = "private-draft-ai-key", "private quota detail"
	for _, test := range []struct {
		name, body, cause string
		upstream, status  int
		code              string
		deadline, cancel  bool
	}{
		{"success", `{"choices":[{"message":{"content":"{\"name\":\"名侦探柯南\",\"year\":2024}"}}]}`, "", 200, 200, "", false, false},
		{"wrong-recognition", `{"choices":[{"message":{"content":"{\"name\":\"Other\",\"year\":2024}"}}]}`, "", 200, 500, "AI_TEST_FAILED", false, false},
		{"nested-quota", `{"error":{"message":"` + detail + ` ` + secret + `","code":"insufficient_quota"},"private":"body-private"}`, detail, 429, 500, "AI_TEST_FAILED", false, false},
		{"unknown-error", `{"private":"body-private"}`, "502", 502, 500, "AI_TEST_FAILED", false, false},
		{"malformed-error", `{"private":"body-private"`, "502", 502, 500, "AI_TEST_FAILED", false, false},
		{"empty-error", "", "502", 502, 500, "AI_TEST_FAILED", false, false},
		{"request-deadline", "", "deadline exceeded", 0, 504, "UPSTREAM_TIMEOUT", true, false},
		{"request-canceled", "", "context canceled", 0, 500, "AI_TEST_FAILED", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			logs.Reset()
			started := make(chan struct{})
			type chatRequestBody struct {
				Model    string `json:"model"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			type received struct {
				auth string
				body chatRequestBody
			}
			requests := make(chan received, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body chatRequestBody
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				requests <- received{r.Header.Get("Authorization"), body}
				close(started)
				if test.deadline || test.cancel {
					<-r.Context().Done()
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.upstream)
				io.WriteString(w, test.body)
			}))
			defer server.Close()
			body, err := json.Marshal(map[string]any{"ai_api_key": secret, "ai_base_url": server.URL, "ai_model_name": "draft-model", "ai_prompt": "draft prompt", "ai_timeout_seconds": 5})
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/scrape/ai-test", bytes.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			if test.deadline {
				ctx, cancel := context.WithTimeout(request.Context(), time.Second)
				defer cancel()
				request = request.WithContext(ctx)
			} else if test.cancel {
				ctx, cancel := context.WithCancel(request.Context())
				defer cancel()
				request = request.WithContext(ctx)
				go func() {
					select {
					case <-started:
						cancel()
					case <-ctx.Done():
					}
				}()
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			var result httpapi.APIResponse[any]
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if test.status == http.StatusOK {
				if response.Code != http.StatusOK || result.Status != http.StatusOK || result.ErrorCode != "" || result.Instance != "" {
					t.Fatalf("successful draft test failed: %s", response.Body)
				}
			} else {
				assertScrapeFailure(t, response, test.status, test.code)
				if !strings.Contains(logs.String(), result.Instance) || !strings.Contains(logs.String(), "cause=") || test.cause != "" && !strings.Contains(logs.String(), test.cause) {
					t.Fatalf("original cause was not correlated: %s", &logs)
				}
			}
			if strings.Contains(response.Body.String(), "private") || strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), "body-private") {
				t.Fatal("draft test exposed a secret or the provider body")
			}
			select {
			case got := <-requests:
				if got.auth != "Bearer "+secret || got.body.Model != "draft-model" || len(got.body.Messages) != 2 || got.body.Messages[0].Role != "system" || !strings.Contains(got.body.Messages[0].Content, "draft prompt") || got.body.Messages[1].Role != "user" {
					t.Fatalf("test did not use its draft settings: %+v", got)
				}
			default:
				t.Fatal("test never reached the AI server")
			}
			var stored models.ScrapeSettings
			if err := conn.First(&stored).Error; err != nil {
				t.Fatal(err)
			}
			if stored != saved || configsettings.GetScrapeSettingsSnapshot() != before {
				t.Fatal("draft test changed persisted or published settings")
			}
		})
	}
}

func TestAISettingsGetSaveAndMultiProtocolTest(t *testing.T) {
	conn := setupControllerTestDB(t, &models.ScrapeSettings{})
	previousSettings, previousLogger := configsettings.GetScrapeSettingsSnapshot(), helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = previousLogger })

	initial := models.ScrapeSettings{
		EnableAi:         models.AiActionEnforce,
		AIProtocol:       ai.ProtocolGemini,
		AIEnableProxy:    true,
		AiApiKey:         "initial-secret-key",
		AiBaseUrl:        "https://generativelanguage.googleapis.com",
		AiModelName:      "gemini-2.0-flash",
		AiPrompt:         "custom ai prompt",
		AiTimeoutSeconds: 90,
	}
	if err := conn.Create(&initial).Error; err != nil {
		t.Fatal(err)
	}
	if configsettings.LoadScrapeSettings() == nil {
		t.Fatal("load initial scrape settings")
	}
	if err := configsettings.StartSettingsRuntime(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := configsettings.StopSettingsRuntime(context.Background()); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(func() {
		if err := configsettings.SaveAISettings(context.Background(), previousSettings); err != nil {
			t.Error(err)
		}
	})

	router := gin.New()
	router.GET("/scrape/ai-settings", GetAiSettings)
	router.POST("/scrape/ai-settings", SaveAiSettings)
	router.POST("/scrape/ai-test", TestAiSettings)

	t.Run("GetAiSettings returns all fields", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/scrape/ai-settings", nil))
		var resp httpapi.APIResponse[AiSettings]
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusOK || resp.Data.EnableAi != models.AiActionEnforce ||
			resp.Data.AIProtocol != ai.ProtocolGemini || !resp.Data.AIEnableProxy ||
			resp.Data.AiApiKey != "initial-secret-key" || resp.Data.AiBaseUrl != "https://generativelanguage.googleapis.com" ||
			resp.Data.AiModelName != "gemini-2.0-flash" || resp.Data.AiPrompt != "custom ai prompt" || resp.Data.AiTimeoutSeconds != 90 {
			t.Fatalf("GetAiSettings dropped fields: %s", rec.Body.String())
		}
	})

	t.Run("SaveAiSettings validates protocol and timeout range 5-300", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			payload   string
			wantField string
		}{
			{"invalid-protocol", `{"ai_protocol":"unknown"}`, "ai_protocol"},
			{"timeout-too-small", `{"ai_timeout_seconds":4}`, "ai_timeout_seconds"},
			{"timeout-too-large", `{"ai_timeout_seconds":301}`, "ai_timeout_seconds"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/scrape/ai-settings", strings.NewReader(tc.payload))
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				assertScrapeFailure(t, rec, http.StatusBadRequest, "INVALID_REQUEST")
				var resp httpapi.APIResponse[any]
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatal(err)
				}
				if len(resp.FieldErrors) != 1 || resp.FieldErrors[0].Field != tc.wantField {
					t.Fatalf("field_errors = %+v, want %s", resp.FieldErrors, tc.wantField)
				}
			})
		}

		req := httptest.NewRequest(http.MethodPost, "/scrape/ai-settings", strings.NewReader(`{
			"enable_ai":"assist",
			"ai_protocol":"anthropic_messages",
			"ai_enable_proxy":true,
			"ai_api_key":"sk-ant-saved-key",
			"ai_base_url":"https://api.anthropic.com",
			"ai_model_name":"claude-sonnet-4-5",
			"ai_prompt":"saved prompt",
			"ai_timeout_seconds":0
		}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("SaveAiSettings failed: %d %s", rec.Code, rec.Body.String())
		}
		snap := configsettings.GetScrapeSettingsSnapshot()
		if snap.EnableAi != models.AiActionAssist || snap.AIProtocol != ai.ProtocolAnthropicMessages ||
			!snap.AIEnableProxy || snap.AiApiKey != "sk-ant-saved-key" || snap.AiPrompt != "saved prompt" || snap.AiTimeoutSeconds != ai.DefaultTimeoutSeconds {
			t.Fatalf("SaveAiSettings snapshot mismatch: %+v", snap)
		}

		// 验证显式清空 ai_prompt 与关闭 ai_enable_proxy。
		clearReq := httptest.NewRequest(http.MethodPost, "/scrape/ai-settings", strings.NewReader(`{
			"enable_ai":"assist",
			"ai_protocol":"anthropic_messages",
			"ai_enable_proxy":false,
			"ai_api_key":"sk-ant-saved-key",
			"ai_base_url":"https://api.anthropic.com",
			"ai_model_name":"claude-sonnet-4-5",
			"ai_prompt":"",
			"ai_timeout_seconds":60
		}`))
		clearReq.Header.Set("Content-Type", "application/json")
		clearRec := httptest.NewRecorder()
		router.ServeHTTP(clearRec, clearReq)
		if clearRec.Code != http.StatusOK {
			t.Fatalf("SaveAiSettings clear prompt failed: %d %s", clearRec.Code, clearRec.Body.String())
		}
		clearedSnap := configsettings.GetScrapeSettingsSnapshot()
		if clearedSnap.AIEnableProxy || clearedSnap.AiPrompt != "" {
			t.Fatalf("SaveAiSettings did not clear ai_prompt or disable ai_enable_proxy: %+v", clearedSnap)
		}
	})

	t.Run("TestAiSettings enforces credentials and supports multi-protocol and proxy", func(t *testing.T) {
		// 1) enforce 空凭据拒绝并返回 3 个 field_errors。
		for _, tc := range []struct {
			name        string
			payload     string
			wantMissing int
		}{
			{"enforce-empty", `{"enable_ai":"enforce","ai_protocol":"openai_chat"}`, 3},
			{"gemini-empty", `{"enable_ai":"assist","ai_protocol":"gemini"}`, 3},
			{"partial-creds", `{"enable_ai":"assist","ai_protocol":"openai_chat","ai_base_url":"https://api.example.com"}`, 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/scrape/ai-test", strings.NewReader(tc.payload))
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				assertScrapeFailure(t, rec, http.StatusBadRequest, "INVALID_REQUEST")
				var resp httpapi.APIResponse[any]
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatal(err)
				}
				if len(resp.FieldErrors) != tc.wantMissing {
					t.Fatalf("field_errors = %+v, want len %d", resp.FieldErrors, tc.wantMissing)
				}
			})
		}

		// 2) assist + openai_chat 空凭据在无内置密钥时清晰报错，不发起无鉴权外网请求。
		oldBuiltin := helpers.DEFAULT_SC_API_KEY
		helpers.DEFAULT_SC_API_KEY = ""
		t.Cleanup(func() { helpers.DEFAULT_SC_API_KEY = oldBuiltin })
		reqBuiltin := httptest.NewRequest(http.MethodPost, "/scrape/ai-test", strings.NewReader(`{"enable_ai":"assist","ai_protocol":"openai_chat"}`))
		reqBuiltin.Header.Set("Content-Type", "application/json")
		recBuiltin := httptest.NewRecorder()
		router.ServeHTTP(recBuiltin, reqBuiltin)
		assertScrapeFailure(t, recBuiltin, http.StatusBadRequest, "AI_TEST_FAILED")

		// 3) anthropic_messages 协议端到端连通测试。
		anthropicServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "sk-ant-test-key" || r.Header.Get("anthropic-version") != "2023-06-01" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"{\"name\":\"名侦探柯南\",\"year\":1996}"}]}`))
		}))
		defer anthropicServer.Close()

		payload, _ := json.Marshal(map[string]any{
			"enable_ai":          "enforce",
			"ai_protocol":        ai.ProtocolAnthropicMessages,
			"ai_api_key":         "sk-ant-test-key",
			"ai_base_url":        anthropicServer.URL,
			"ai_model_name":      "claude-sonnet-4-5",
			"ai_timeout_seconds": 10,
		})
		reqAnt := httptest.NewRequest(http.MethodPost, "/scrape/ai-test", bytes.NewReader(payload))
		reqAnt.Header.Set("Content-Type", "application/json")
		recAnt := httptest.NewRecorder()
		router.ServeHTTP(recAnt, reqAnt)
		if recAnt.Code != http.StatusOK {
			t.Fatalf("anthropic TestAiSettings failed: %d %s", recAnt.Code, recAnt.Body.String())
		}

		// 4) ai_enable_proxy=true 经由 configruntime 出站代理访问。
		prevRuntime := configruntime.Current()
		t.Cleanup(func() { configruntime.Publish(prevRuntime) })
		proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1beta/models/gemini-2.0-flash:generateContent" || r.Header.Get("x-goog-api-key") != "AIza-proxy-key" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"{\"name\":\"名侦探柯南\",\"year\":1996}"}]}}]}`))
		}))
		defer proxyServer.Close()

		nextRuntime := prevRuntime
		nextRuntime.Advanced.OutboundProxyURL = proxyServer.URL
		configruntime.Publish(nextRuntime)

		geminiPayload, _ := json.Marshal(map[string]any{
			"enable_ai":          "enforce",
			"ai_protocol":        ai.ProtocolGemini,
			"ai_enable_proxy":    true,
			"ai_api_key":         "AIza-proxy-key",
			"ai_base_url":        "http://gemini-proxied.invalid",
			"ai_model_name":      "gemini-2.0-flash",
			"ai_timeout_seconds": 10,
		})
		reqGem := httptest.NewRequest(http.MethodPost, "/scrape/ai-test", bytes.NewReader(geminiPayload))
		reqGem.Header.Set("Content-Type", "application/json")
		recGem := httptest.NewRecorder()
		router.ServeHTTP(recGem, reqGem)
		if recGem.Code != http.StatusOK {
			t.Fatalf("gemini proxied TestAiSettings failed: %d %s", recGem.Code, recGem.Body.String())
		}
	})
}

func TestScrapeRecordsDistinguishEmptyResultsFromDatabaseFailure(t *testing.T) {
	conn := setupControllerTestDB(t, &models.ScrapeMediaFile{})
	router := gin.New()
	router.GET("/records", GetScrapeRecords)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/records", nil))
	var result httpapi.APIResponse[struct {
		Total int64             `json:"total"`
		List  []json.RawMessage `json:"list"`
	}]
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || result.Data.Total != 0 || result.Data.List == nil || len(result.Data.List) != 0 {
		t.Fatalf("empty records = %s", response.Body)
	}
	if err := conn.Callback().Query().Before("gorm:query").Register("fixture_read_failure", func(tx *gorm.DB) {
		tx.AddError(errors.New("private database failure"))
	}); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/records", nil))
	assertScrapeFailure(t, response, http.StatusInternalServerError, "INTERNAL_ERROR")
	if strings.Contains(response.Body.String(), "private database failure") {
		t.Fatal("database cause exposed in response")
	}
}

func TestFinishScrapeRecordMissingAndFailedWrite(t *testing.T) {
	conn := setupControllerTestDB(t, &models.ScrapeMediaFile{})
	router := gin.New()
	router.POST("/finish", FinishScrapeMediaFile)
	router.POST("/rename", RenameFailedScrapeMediaFile)
	perform := func(id string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/finish", strings.NewReader(`{"id":`+id+`}`))
		request.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(response, request)
		return response
	}
	assertScrapeFailure(t, perform("999"), http.StatusNotFound, "SCRAPE_RECORD_NOT_FOUND")
	record := models.ScrapeMediaFile{BaseModel: models.BaseModel{ID: 1}, Status: models.ScrapeMediaStatusScraped}
	if err := conn.Create(&record).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Callback().Update().Before("gorm:update").Register("fixture_write_failure", func(tx *gorm.DB) {
		tx.AddError(errors.New("private write failure"))
	}); err != nil {
		t.Fatal(err)
	}
	response := perform("1")
	assertScrapeFailure(t, response, http.StatusInternalServerError, "INTERNAL_ERROR")
	rename := httptest.NewRecorder()
	router.ServeHTTP(rename, httptest.NewRequest(http.MethodPost, "/rename?ids=1", nil))
	assertScrapeFailure(t, rename, http.StatusInternalServerError, "INTERNAL_ERROR")
	if strings.Contains(response.Body.String(), "private write failure") {
		t.Fatal("write cause exposed in response")
	}
	var stored models.ScrapeMediaFile
	if err := conn.First(&stored, 1).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Status != models.ScrapeMediaStatusScraped {
		t.Fatalf("failed write changed status: %s", stored.Status)
	}
}

func TestScrapeTmpImagePreservesBytesAndClassifiesReadFailures(t *testing.T) {
	previousConfigDir := helpers.ConfigDir
	helpers.ConfigDir = t.TempDir()
	t.Cleanup(func() { helpers.ConfigDir = previousConfigDir })
	root := filepath.Join(helpers.ConfigDir, "tmp", "刮削临时文件", "电影或其他")
	if err := os.MkdirAll(filepath.Join(root, "directory", "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	payload := []byte{0xff, 0xd8, 0xff, 0x00, 0xd9}
	if err := os.WriteFile(filepath.Join(root, "poster.jpg"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.GET("/image", ScrapeTmpImage)
	perform := func(path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/image?type=movie&path="+path, nil))
		return response
	}
	image := perform("poster.jpg")
	if image.Code != http.StatusOK || image.Header().Get("Content-Type") != "image/jpeg" || !bytes.Equal(image.Body.Bytes(), payload) {
		t.Fatalf("image response changed: status=%d type=%s bytes=%x", image.Code, image.Header().Get("Content-Type"), image.Body.Bytes())
	}
	assertScrapeFailure(t, perform("missing.jpg"), http.StatusNotFound, "SCRAPE_IMAGE_NOT_FOUND")
	assertScrapeFailure(t, perform("directory"), http.StatusBadRequest, "INVALID_REQUEST")
	assertScrapeFailure(t, perform("directory/nested"), http.StatusBadRequest, "INVALID_REQUEST")

	t.Run("symlinks_rejected", func(t *testing.T) {
		symlinkPath := filepath.Join(root, "link.jpg")
		testfs.Symlink(t, filepath.Join(root, "poster.jpg"), symlinkPath)
		assertScrapeFailure(t, perform("link.jpg"), http.StatusBadRequest, "INVALID_REQUEST")

		outsideDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(outsideDir, "secret.jpg"), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		symlinkDir := filepath.Join(root, "nested-link")
		testfs.Symlink(t, outsideDir, symlinkDir)
		assertScrapeFailure(t, perform("nested-link/secret.jpg"), http.StatusBadRequest, "INVALID_REQUEST")
	})
}

func TestScrapeExportPreservesDownloadJSON(t *testing.T) {
	conn := setupControllerTestDB(t, &models.ScrapeMediaFile{})
	record := models.ScrapeMediaFile{BaseModel: models.BaseModel{ID: 1}, Name: "Example", Year: 2024, VideoFilename: "Example.mkv", Path: "/Movies"}
	if err := conn.Create(&record).Error; err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.GET("/export", ExportScrapeRecords)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/export?ids=1", nil))
	var records []struct {
		Name     string `json:"name"`
		Filename string `json:"filename"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &records); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || len(records) != 1 || records[0].Name != "Example" || records[0].Filename != "Example.mkv" {
		t.Fatalf("download records = %s", response.Body)
	}
	if !strings.HasPrefix(response.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatal("download disposition missing")
	}
	invalid := httptest.NewRecorder()
	router.ServeHTTP(invalid, httptest.NewRequest(http.MethodGet, "/export?ids=invalid", nil))
	assertScrapeFailure(t, invalid, http.StatusBadRequest, "INVALID_REQUEST")
	var failure httpapi.APIResponse[json.RawMessage]
	if err := json.Unmarshal(invalid.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if len(failure.FieldErrors) != 1 || failure.FieldErrors[0].Field != "ids" || invalid.Header().Get("Content-Disposition") != "" {
		t.Fatalf("invalid selection = %s", invalid.Body)
	}
}

func assertScrapeFailure(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var result httpapi.APIResponse[json.RawMessage]
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != status || result.Status != status || result.ErrorCode != code || result.Instance == "" {
		t.Fatalf("failure response = %d %s", response.Code, response.Body)
	}
}

func TestReScrapePreservesTMDBFailureSource(t *testing.T) {
	t.Cleanup(tmdb.OverrideRetryTimingForTest(time.Millisecond, 0, true))
	for _, tt := range []struct {
		name            string
		media           models.MediaType
		id              int
		status          int
		code            string
		deadline        bool
		failWrite       bool
		season, episode int
		network         bool
		searchResult    string
	}{
		{name: "movie-detail", media: models.MediaTypeMovie, id: 7, status: 502, code: "UPSTREAM_ERROR"},
		{name: "movie-search", media: models.MediaTypeMovie, status: 502, code: "UPSTREAM_ERROR"},
		{name: "tv-detail", media: models.MediaTypeTvShow, id: 7, status: 502, code: "UPSTREAM_ERROR"},
		{name: "tv-search", media: models.MediaTypeTvShow, status: 502, code: "UPSTREAM_ERROR"},
		{name: "tv-season", media: models.MediaTypeTvShow, id: 7, season: 1, status: 502, code: "UPSTREAM_ERROR"},
		{name: "tv-episode", media: models.MediaTypeTvShow, id: 7, season: 1, episode: 1, status: 502, code: "UPSTREAM_ERROR"},
		{name: "network", media: models.MediaTypeMovie, id: 7, status: 502, code: "UPSTREAM_ERROR", network: true},
		{name: "ambiguous", media: models.MediaTypeMovie, status: 400, code: "SCRAPE_MEDIA_AMBIGUOUS", searchResult: `{"results":[{"id":7},{"id":8}]}`},
		{name: "not-found", media: models.MediaTypeMovie, status: 404, code: "TMDB_MEDIA_NOT_FOUND", searchResult: `{"results":[]}`},
		{name: "timeout", media: models.MediaTypeMovie, id: 7, status: 504, code: "UPSTREAM_TIMEOUT", deadline: true},
		{name: "database-write", media: models.MediaTypeMovie, id: 7, status: 500, code: "INTERNAL_ERROR", failWrite: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			conn := setupControllerTestDB(t, &models.ScrapeMediaFile{}, &models.ScrapePath{}, &models.ScrapeSettings{}, &models.Media{}, &models.MediaSeason{}, &models.MediaEpisode{})
			previousSettings := configsettings.GetScrapeSettingsSnapshot()
			previousLogger, previousTMDB := helpers.AppLogger, helpers.TMDBLog
			var logs bytes.Buffer
			helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logs, "", 0)}
			helpers.TMDBLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
			t.Cleanup(func() { helpers.AppLogger, helpers.TMDBLog = previousLogger, previousTMDB })
			const secret, accessToken = "private-original-tmdb-key", "private-original-tmdb-token"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.deadline {
					<-r.Context().Done()
					return
				}
				if tt.searchResult != "" {
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, tt.searchResult)
					return
				}
				if tt.season > 0 && (r.URL.Path == "/3/tv/7" || tt.episode > 0 && r.URL.Path == "/3/tv/7/season/1") {
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"id":7,"name":"Matched","first_air_date":"2020-01-01"}`)
					return
				}
				if tt.failWrite {
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"id":7,"title":"Matched","release_date":"2020-01-01"}`)
					return
				}
				rotated := configsettings.GetScrapeSettingsSnapshot()
				rotated.TmdbApiKey = "rotated-private-tmdb-key"
				rotated.TmdbAccessToken = "rotated-private-tmdb-token"
				if err := configsettings.SaveTmdbSettings(context.Background(), rotated); err != nil {
					t.Error(err)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				io.WriteString(w, "private TMDB cause "+secret+" "+accessToken)
			}))
			defer func() {
				server.CloseClientConnections()
				server.Close()
			}()
			if tt.network {
				server.Close()
			}
			settings := &models.ScrapeSettings{TmdbUrl: server.URL, TmdbApiKey: secret, TmdbAccessToken: accessToken}
			if err := conn.Create(settings).Error; err != nil {
				t.Fatal(err)
			}
			if configsettings.LoadScrapeSettings() == nil {
				t.Fatal("load settings")
			}
			if err := configsettings.StartSettingsRuntime(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := configsettings.StopSettingsRuntime(context.Background()); err != nil {
					t.Error(err)
				}
			})
			t.Cleanup(func() {
				if err := configsettings.SaveTmdbSettings(context.Background(), previousSettings); err != nil {
					t.Error(err)
				}
			})
			path := &models.ScrapePath{BaseModel: models.BaseModel{ID: 1}}
			if err := conn.Create(path).Error; err != nil {
				t.Fatal(err)
			}
			record := &models.ScrapeMediaFile{BaseModel: models.BaseModel{ID: 1}, ScrapePathId: 1, Name: "Original", Status: models.ScrapeMediaStatusScrapeFailed, MediaType: tt.media}
			if err := conn.Create(record).Error; err != nil {
				t.Fatal(err)
			}
			if tt.failWrite {
				if err := conn.Callback().Delete().Before("gorm:delete").Register("fixture_rescrape_delete_failure", func(tx *gorm.DB) { tx.AddError(errors.New("private database write cause")) }); err != nil {
					t.Fatal(err)
				}
			}
			router := gin.New()
			router.POST("/rescrape", ReScrape)
			request := httptest.NewRequest(http.MethodPost, "/rescrape", strings.NewReader(fmt.Sprintf(`{"id":1,"name":"Requested","tmdb_id":%d,"season":%d,"episode":%d}`, tt.id, tt.season, tt.episode)))
			request.Header.Set("Content-Type", "application/json")
			if tt.deadline {
				ctx, cancel := context.WithTimeout(request.Context(), 50*time.Millisecond)
				defer cancel()
				request = request.WithContext(ctx)
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			assertScrapeFailure(t, response, tt.status, tt.code)
			var result httpapi.APIResponse[any]
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(logs.String(), result.Instance) || strings.Contains(response.Body.String(), "private") || strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), accessToken) {
				t.Fatalf("unsafe or uncorrelated error: %s logs=%s", response.Body, &logs)
			}
			cause := "private TMDB cause"
			if tt.failWrite {
				cause = "private database write cause"
			} else if tt.network {
				// 连接拒绝的文案随平台不同（POSIX connection refused / Windows connectex），
				// 这里断言保留了拨号错误本身，仍能证明原始原因未被吞掉。
				cause = "dial tcp"
			} else if tt.searchResult != "" {
				cause = "matching media"
			}
			if !tt.deadline && !strings.Contains(logs.String(), cause) {
				t.Fatalf("original cause lost: %s", &logs)
			}
			var stored models.ScrapeMediaFile
			if err := conn.First(&stored, 1).Error; err != nil {
				t.Fatal(err)
			}
			if tt.season > 0 {
				// 季/集校验发生在原有重新标记步骤之后，失败保留已提交的重新扫描状态。
				if stored.Name != "Matched" || stored.Status != models.ScrapeMediaStatusScanned || !stored.IsReScrape {
					t.Fatalf("season failure lost existing rescan state: %+v", stored)
				}
			} else if stored.Name != record.Name || stored.Status != record.Status {
				t.Fatalf("failed scrape changed record: %+v", stored)
			}
		})
	}
}

func TestRescrapeErrorPreservesLocalConfigurationCause(t *testing.T) {
	settings := &models.ScrapeSettings{TmdbEnableProxy: true}
	_, cause := configsettings.NewTmdbClient(settings, "://invalid-proxy")
	if cause == nil {
		t.Fatal("invalid proxy must fail before any TMDB request")
	}
	wrapped := fmt.Errorf("rescrape setup: %w", cause)
	status, failure := rescrapeError(wrapped)
	if status != http.StatusInternalServerError || failure.Code != "INTERNAL_ERROR" || !errors.Is(failure.Cause, cause) {
		t.Fatalf("local configuration error misclassified: %d %+v", status, failure)
	}
}

func TestScrapePathDeletionCascadesRecordsAndHandlesOrphansAndFaults(t *testing.T) {
	conn := setupDirectoryOperations(t)
	previousLogger := helpers.AppLogger
	var logs bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logs, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = previousLogger })
	t.Cleanup(func() { <-synccron.StopScrapeCron().Done() })
	deletedPath := &models.ScrapePath{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceType115, RenameType: models.RenameTypeMove, ScrapeType: models.ScrapeTypeOnlyRename}
	livePath := &models.ScrapePath{BaseModel: models.BaseModel{ID: 2}, SourceType: models.SourceTypeLocal, RenameType: models.RenameTypeCopy, ScrapeType: models.ScrapeTypeScrapeAndRename, IsScraping: true}
	for _, path := range []*models.ScrapePath{deletedPath, livePath} {
		if err := conn.Create(path).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, record := range []*models.ScrapeMediaFile{
		{BaseModel: models.BaseModel{ID: 1}, ScrapePathId: 1, MediaType: models.MediaTypeMovie, Status: models.ScrapeMediaStatusRenamed, Name: "History movie", Path: "/original/movie", SourcePath: "/original", DestPath: "/library", NewPathName: "movie", VideoFilename: "old.mkv", NewVideoBaseName: "new", VideoExt: ".mkv", RenameTime: 1234},
		{BaseModel: models.BaseModel{ID: 2}, ScrapePathId: 1, MediaType: models.MediaTypeTvShow, Status: models.ScrapeMediaStatusRenamed, Name: "History episode", Path: "/original/show/Season 1", TvshowPath: "/original/show", SourcePath: "/original", DestPath: "/library", NewPathName: "show", NewSeasonPathName: "Season 1", VideoFilename: "old.mkv", NewVideoBaseName: "new", VideoExt: ".mkv", RenameTime: 1235},
		{BaseModel: models.BaseModel{ID: 3}, ScrapePathId: 2, MediaType: models.MediaTypeMovie, Status: models.ScrapeMediaStatusScanned, Name: "Current movie"},
		{BaseModel: models.BaseModel{ID: 4}, ScrapePathId: 1, MediaType: models.MediaTypeMovie, Status: models.ScrapeMediaStatusScanned, Name: "Unfinished movie"},
	} {
		if err := conn.Create(record).Error; err != nil {
			t.Fatal(err)
		}
	}
	router := gin.New()
	router.DELETE("/paths/:id", DeleteScrapePath)
	router.GET("/records", GetScrapeRecords)
	deleted := httptest.NewRecorder()
	router.ServeHTTP(deleted, httptest.NewRequest(http.MethodDelete, "/paths/1", nil))
	if deleted.Code != http.StatusOK {
		t.Fatalf("delete path: %s", deleted.Body)
	}
	if _, err := models.ReadScrapePath(t.Context(), 1); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("path not deleted: %v", err)
	}
	var remainingPath1Records int64
	if err := conn.Model(&models.ScrapeMediaFile{}).Where("scrape_path_id = ?", 1).Count(&remainingPath1Records).Error; err != nil {
		t.Fatal(err)
	}
	if remainingPath1Records != 0 {
		t.Fatalf("delete path must cascade-delete all path 1 records (including renamed), remaining=%d", remainingPath1Records)
	}

	type scrapeRecordsResponse = httpapi.APIResponse[struct {
		Total int64 `json:"total"`
		List  []*struct {
			ID             uint   `json:"id"`
			Name           string `json:"media_name"`
			Status         string `json:"status"`
			FileName       string `json:"file_name"`
			RenamedAt      int64  `json:"renamed_at"`
			SourceFullPath string `json:"source_full_path"`
			DestFullPath   string `json:"dest_full_path"`
			SourceType     string `json:"source_type"`
			RenameType     string `json:"rename_type"`
			ScrapeType     string `json:"scrape_type"`
			PathIsScraping bool   `json:"path_is_scraping"`
			PathIsRenaming bool   `json:"path_is_renaming"`
		} `json:"list"`
	}]

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/records", nil))
	var result scrapeRecordsResponse
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || result.Data.Total != 1 || len(result.Data.List) != 1 {
		t.Fatalf("expected only live path record after cascade deletion: %s", response.Body)
	}
	liveRow := result.Data.List[0]
	if liveRow == nil || liveRow.ID != 3 || liveRow.Name != "Current movie" || !liveRow.PathIsScraping || liveRow.SourceType != "local" || liveRow.RenameType != "copy" || liveRow.ScrapeType != "scrape_and_rename" {
		t.Fatalf("live path projection lost: %+v", liveRow)
	}

	// 防御性回归：若库中仍存在指向缺失 scrape_path_id 的历史孤儿记录，列表应安全降级返回空目录属性，而非返回 null 或报错。
	orphan := &models.ScrapeMediaFile{
		BaseModel:        models.BaseModel{ID: 10},
		ScrapePathId:     999,
		MediaType:        models.MediaTypeMovie,
		Status:           models.ScrapeMediaStatusRenamed,
		Name:             "Orphan movie",
		Path:             "/original/orphan",
		SourcePath:       "/original",
		DestPath:         "/library",
		NewPathName:      "orphan",
		VideoFilename:    "old.mkv",
		NewVideoBaseName: "new",
		VideoExt:         ".mkv",
		RenameTime:       1236,
	}
	if err := conn.Create(orphan).Error; err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/records", nil))
	var withOrphan scrapeRecordsResponse
	if err := json.Unmarshal(response.Body.Bytes(), &withOrphan); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || withOrphan.Data.Total != 2 || len(withOrphan.Data.List) != 2 {
		t.Fatalf("expected orphan and live records: %s", response.Body)
	}
	orphanRow := withOrphan.Data.List[0]
	if orphanRow == nil || orphanRow.ID != 10 || orphanRow.Name != "Orphan movie" || orphanRow.Status != "renamed" || orphanRow.FileName != "old.mkv" || orphanRow.RenamedAt != 1236 || orphanRow.SourceFullPath == "" || orphanRow.DestFullPath == "" || orphanRow.SourceType != "" || orphanRow.RenameType != "" || orphanRow.ScrapeType != "" || orphanRow.PathIsScraping || orphanRow.PathIsRenaming {
		t.Fatalf("orphan history fields lost: %+v", orphanRow)
	}
	liveRow = withOrphan.Data.List[1]
	if liveRow == nil || liveRow.ID != 3 || liveRow.Name != "Current movie" || !liveRow.PathIsScraping || liveRow.SourceType != "local" || liveRow.RenameType != "copy" || liveRow.ScrapeType != "scrape_and_rename" {
		t.Fatalf("live path projection lost alongside orphan: %+v", liveRow)
	}

	cause := errors.New("private directory read failure")
	if err := conn.Callback().Query().Before("gorm:query").Register("fixture_history_path_read_failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "scrape_paths" {
			tx.AddError(cause)
		}
	}); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/records", nil))
	assertScrapeFailure(t, response, http.StatusInternalServerError, "INTERNAL_ERROR")
	var failed httpapi.APIResponse[any]
	if err := json.Unmarshal(response.Body.Bytes(), &failed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(response.Body.String(), cause.Error()) || !strings.Contains(logs.String(), cause.Error()) || !strings.Contains(logs.String(), failed.Instance) {
		t.Fatalf("directory fault must remain private and correlated: %s logs=%s", response.Body, &logs)
	}
}

func TestScrapeRecordsPageSizeCanonical(t *testing.T) {
	conn := setupControllerTestDB(t, &models.ScrapePath{}, &models.ScrapeMediaFile{})
	if err := conn.Create(&models.ScrapePath{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceTypeLocal}).Error; err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		if err := conn.Create(&models.ScrapeMediaFile{
			BaseModel:     models.BaseModel{ID: uint(i)},
			ScrapePathId:  1,
			MediaType:     models.MediaTypeMovie,
			Status:        models.ScrapeMediaStatusScanned,
			Name:          fmt.Sprintf("Movie %d", i),
			VideoFilename: fmt.Sprintf("movie-%d.mkv", i),
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	router := gin.New()
	router.GET("/api/scrape/records", GetScrapeRecords)
	router.GET("/api/scrape/sync-paths", GetScrapeStrmPaths)

	queryList := func(query string) (int, int64, int) {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/scrape/records?"+query, nil))
		var resp httpapi.APIResponse[struct {
			Total int64             `json:"total"`
			List  []json.RawMessage `json:"list"`
		}]
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("query=%s decode error=%v body=%s", query, err, w.Body.String())
		}
		return w.Code, resp.Data.Total, len(resp.Data.List)
	}

	// 1. 规范参数 page_size 生效。
	if code, total, count := queryList("page=1&page_size=2"); code != http.StatusOK || total != 5 || count != 2 {
		t.Fatalf("canonical page_size=2 got code=%d total=%d count=%d", code, total, count)
	}
	// 2. 旧参数 pageSize 已下线不再绑定，未传 page_size 时使用默认值 100。
	if code, total, count := queryList("page=1&pageSize=3"); code != http.StatusOK || total != 5 || count != 5 {
		t.Fatalf("ignored legacy pageSize=3 got code=%d total=%d count=%d", code, total, count)
	}

	// 3. 非法分页参数返回 400 INVALID_REQUEST + field_errors。
	for _, tc := range []struct {
		query string
		field string
	}{
		{"page=-1", "page"},
		{"page_size=-1", "page_size"},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/scrape/records?"+tc.query, nil))
		var failure httpapi.APIResponse[any]
		if err := json.Unmarshal(w.Body.Bytes(), &failure); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusBadRequest || failure.ErrorCode != "INVALID_REQUEST" || len(failure.FieldErrors) != 1 || failure.FieldErrors[0].Field != tc.field {
			t.Fatalf("GetScrapeRecords(%s) = %d %s", tc.query, w.Code, w.Body.String())
		}
	}

	// 4. GetScrapeStrmPaths 缺少或零值 scrape_path_id 返回 400 INVALID_REQUEST + field_errors。
	badRel := httptest.NewRecorder()
	router.ServeHTTP(badRel, httptest.NewRequest(http.MethodGet, "/api/scrape/sync-paths?scrape_path_id=0", nil))
	var relFailure httpapi.APIResponse[any]
	if err := json.Unmarshal(badRel.Body.Bytes(), &relFailure); err != nil {
		t.Fatal(err)
	}
	if badRel.Code != http.StatusBadRequest || relFailure.ErrorCode != "INVALID_REQUEST" || len(relFailure.FieldErrors) != 1 || relFailure.FieldErrors[0].Field != "scrape_path_id" {
		t.Fatalf("GetScrapeStrmPaths(0) = %d %s", badRel.Code, badRel.Body.String())
	}
}

func TestScrapePathEnableAiFollowGlobalRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupDirectoryOperations(t)
	previousLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = previousLogger })
	t.Cleanup(func() { <-synccron.StopScrapeCron().Done() })

	router := gin.New()
	router.POST("/api/scrape/paths", SaveScrapePath)
	router.GET("/api/scrape/paths", GetScrapePathes)
	router.GET("/api/scrape/paths/:id", GetScrapePath)

	sourceDir := t.TempDir()
	save := func(payload map[string]any) uint {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/scrape/paths", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("SaveScrapePath failed: code=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp httpapi.APIResponse[struct {
			ID uint `json:"id"`
		}]
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp.Data.ID
	}

	assertDetailAndListEnableAi := func(id uint, want models.AiAction) {
		t.Helper()
		detailRec := httptest.NewRecorder()
		router.ServeHTTP(detailRec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/scrape/paths/%d", id), nil))
		if detailRec.Code != http.StatusOK {
			t.Fatalf("GetScrapePath failed: code=%d body=%s", detailRec.Code, detailRec.Body.String())
		}
		var detailResp httpapi.APIResponse[models.ScrapePath]
		if err := json.Unmarshal(detailRec.Body.Bytes(), &detailResp); err != nil {
			t.Fatal(err)
		}
		if detailResp.Data.EnableAi != want {
			t.Fatalf("GET /api/scrape/paths/%d enable_ai = %q, want %q (body=%s)", id, detailResp.Data.EnableAi, want, detailRec.Body.String())
		}

		listRec := httptest.NewRecorder()
		router.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/scrape/paths", nil))
		if listRec.Code != http.StatusOK {
			t.Fatalf("GetScrapePathes failed: code=%d body=%s", listRec.Code, listRec.Body.String())
		}
		var listResp httpapi.APIResponse[[]models.ScrapePath]
		if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
			t.Fatal(err)
		}
		if len(listResp.Data) != 1 || listResp.Data[0].EnableAi != want {
			t.Fatalf("GET /api/scrape/paths enable_ai = %+v, want %q", listResp.Data, want)
		}
	}

	basePayload := func(id uint, enableAi models.AiAction) map[string]any {
		return map[string]any{
			"id":          id,
			"source_type": models.SourceTypeLocal,
			"media_type":  models.MediaTypeMovie,
			"source_path": sourceDir,
			"scrape_type": models.ScrapeTypeOnly,
			"rename_type": models.RenameTypeSame,
			"enable_ai":   enableAi,
			"max_threads": 2,
		}
	}

	// 1. 新建 enable_ai=""（跟随全局）后，详情和列表都必须返回 ""（绝不能被覆盖为 "off"）。
	id := save(basePayload(0, ""))
	if id == 0 {
		t.Fatal("expected positive scrape path ID")
	}
	assertDetailAndListEnableAi(id, "")

	// 2. 更新为显式 "assist"，再更新回 ""（跟随全局），再更新为显式 "off"。
	save(basePayload(id, models.AiActionAssist))
	assertDetailAndListEnableAi(id, models.AiActionAssist)

	save(basePayload(id, ""))
	assertDetailAndListEnableAi(id, "")

	save(basePayload(id, models.AiActionOff))
	assertDetailAndListEnableAi(id, models.AiActionOff)
}

func TestSaveScrapeStrmPathDeduplicatesDuplicateIDs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	conn := setupControllerTestDB(t, &models.ScrapePath{}, &models.ScrapeStrmPath{})
	sp := &models.ScrapePath{
		BaseModel:  models.BaseModel{ID: 1},
		SourceType: models.SourceTypeLocal,
		SourcePath: t.TempDir(),
	}
	if err := conn.Create(sp).Error; err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.POST("/api/scrape/sync-paths", SaveScrapeStrmPath)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/scrape/sync-paths", strings.NewReader(`{"scrape_path_id":1,"sync_path_ids":[2,2]}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/scrape/sync-paths duplicate IDs status=%d body=%s", rec.Code, rec.Body.String())
	}
	var links []models.ScrapeStrmPath
	if err := conn.Where("scrape_path_id = ?", sp.ID).Find(&links).Error; err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].StrmPathID != 2 {
		t.Fatalf("expected single unique link to sync_path_id=2, got %+v", links)
	}
}
