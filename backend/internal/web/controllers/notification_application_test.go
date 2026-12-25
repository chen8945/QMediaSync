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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
	notifconfig "qmediasync/internal/notification/config"
	notificationmanager "qmediasync/internal/notification/manager"
	"qmediasync/internal/scheduler/telegram"
)

func setupNotificationApplicationTest(t *testing.T, getProxyURL func() string) (*gorm.DB, *notificationmanager.EnhancedNotificationManager) {
	t.Helper()
	conn, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "notifications.sqlite")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(2)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := conn.Exec("PRAGMA journal_mode=WAL").Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.AutoMigrate(&models.NotificationChannel{}, &models.NotificationRule{}, &models.CustomWebhookChannelConfig{}, &models.TelegramChannelConfig{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldManager, oldLogger := db.Db, notificationmanager.GlobalEnhancedNotificationManager, helpers.AppLogger
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	manager := notificationmanager.NewEnhancedNotificationManager(conn, getProxyURL, telegram.NewRuntime(nil).Factory())
	notificationmanager.GlobalEnhancedNotificationManager = manager
	t.Cleanup(func() {
		db.Db = oldDB
		notificationmanager.GlobalEnhancedNotificationManager = oldManager
		helpers.AppLogger = oldLogger
	})
	return conn, manager
}

func TestNotificationSavedApplyWarningCanRetryWithoutRestart(t *testing.T) {
	conn, manager := setupNotificationApplicationTest(t, nil)
	received := make(chan struct{}, 1)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { received <- struct{}{} }))
	defer remote.Close()
	failReload := true
	if err := conn.Callback().Query().Before("gorm:query").Register("test:reload_failure", func(tx *gorm.DB) {
		if failReload && tx.Statement.Table == "notification_channels" {
			tx.AddError(errors.New("reload unavailable"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.POST("/create", CreateCustomWebhookChannel)
	router.PUT("/update", UpdateCustomWebhookChannel)
	send := func(method, path string, payload any) map[string]json.RawMessage {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		expectedStatus := http.StatusOK
		if method == http.MethodPost {
			expectedStatus = http.StatusCreated
		}
		if response.Code != expectedStatus {
			t.Fatalf("response=%d %s", response.Code, response.Body.String())
		}
		var result map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if string(result["status"]) != fmt.Sprint(expectedStatus) {
			t.Fatalf("write=%s", response.Body.String())
		}
		return result
	}
	result := send(http.MethodPost, "/create", map[string]any{"channel_name": "webhook", "endpoint": remote.URL, "method": "POST", "format": "text", "template": "{{title}}"})
	var warnings []string
	if raw := result["warnings"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &warnings); err != nil {
			t.Fatal(err)
		}
	}
	if len(warnings) == 0 {
		t.Fatal("saved-but-unapplied response hid its warning")
	}
	var saved notificationChannelResponse
	if err := json.Unmarshal(result["data"], &saved); err != nil {
		t.Fatal(err)
	}
	failReload = false
	var persisted models.NotificationChannel
	if err := conn.First(&persisted, saved.ID).Error; err != nil {
		t.Fatalf("warning discarded committed config: %v", err)
	}
	result = send(http.MethodPut, "/update", map[string]any{"channel_id": saved.ID, "channel_name": "retry"})
	warnings = nil
	if raw := result["warnings"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &warnings); err != nil {
			t.Fatal(err)
		}
	}
	if len(warnings) != 0 {
		t.Fatalf("retry warnings=%v", warnings)
	}
	if err := manager.SendNotification(context.Background(), &notification.Notification{Type: notification.SystemAlert, Title: "new config"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-received:
	case <-time.After(time.Second):
		t.Fatal("same-process retry did not apply to the next notification")
	}
}

func TestNotificationSupersededSaveWarnsWhenNewerReloadFails(t *testing.T) {
	prepared, release := make(chan struct{}), make(chan struct{})
	var blockPrepare, failReload atomic.Bool
	conn, manager := setupNotificationApplicationTest(t, func() string {
		if blockPrepare.Load() {
			close(prepared)
			<-release
		}
		return ""
	})
	channel := models.NotificationChannel{ChannelType: "telegram", ChannelName: "before", IsEnabled: true}
	if err := notifconfig.CreateNotificationChannel(context.Background(), &channel, func(tx *gorm.DB, id uint) error {
		return tx.Create(&models.TelegramChannelConfig{ChannelID: id, BotToken: "token", ChatID: "123"}).Error
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	if err := conn.Callback().Query().Before("gorm:query").Register("test:newer_reload_failure", func(tx *gorm.DB) {
		if failReload.Load() && tx.Statement.Table == "notification_channels" {
			tx.AddError(errors.New("newer reload unavailable"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.PUT("/update", UpdateTelegramChannel)
	body, err := json.Marshal(map[string]any{"channel_id": channel.ID, "channel_name": "saved"})
	if err != nil {
		t.Fatal(err)
	}
	request := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/update", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		return response
	}
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	completed := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 1)
	t.Cleanup(func() {
		unblock()
		select {
		case <-completed:
		case <-time.After(time.Second):
			t.Error("pending save did not finish")
		}
	})
	blockPrepare.Store(true)
	go func() { defer close(completed); responses <- request() }()
	select {
	case <-prepared:
	case <-time.After(time.Second):
		t.Fatal("saved settings did not begin application")
	}
	failReload.Store(true)
	if err := manager.ReloadChannel(channel.ID); err == nil {
		t.Fatal("newer failed preparation was hidden")
	}
	unblock()
	var response *httptest.ResponseRecorder
	select {
	case response = <-responses:
	case <-time.After(time.Second):
		t.Fatal("superseded save did not finish")
	}
	var result struct {
		Status   int                         `json:"status"`
		Data     notificationChannelResponse `json:"data"`
		Warnings []string                    `json:"warnings"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || result.Status != http.StatusOK || result.Data.ChannelName != "saved" || len(result.Warnings) == 0 {
		t.Fatalf("superseded save response=%d %s", response.Code, response.Body.String())
	}
	if current := manager.GetChannels(); len(current) != 1 || current[0].ChannelName != "before" {
		t.Fatalf("failed applications changed effective channel: %v", current)
	}
	blockPrepare.Store(false)
	failReload.Store(false)
	response = request()
	result.Warnings = nil
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != http.StatusOK || len(result.Warnings) != 0 {
		t.Fatalf("retry response=%s", response.Body.String())
	}
	if current := manager.GetChannels(); len(current) != 1 || current[0].ChannelName != "saved" {
		t.Fatalf("same-process retry did not apply saved channel: %v", current)
	}
}

func TestNotificationWriteErrorsDistinguishInputMissingAndDatabase(t *testing.T) {
	conn, manager := setupNotificationApplicationTest(t, nil)
	channel := models.NotificationChannel{ChannelType: "webhook", ChannelName: "existing", IsEnabled: true}
	if err := notifconfig.CreateNotificationChannel(t.Context(), &channel, func(tx *gorm.DB, id uint) error {
		return tx.Create(&models.CustomWebhookChannelConfig{
			ChannelID: id,
			Endpoint:  "https://example.com/hook",
			Method:    "POST",
			Format:    "json",
			Template:  `{"text":"{{title}}"}`,
		}).Error
	}); err != nil {
		t.Fatal(err)
	}
	var originalRules []models.NotificationRule
	if err := conn.Order("id").Find(&originalRules).Error; err != nil {
		t.Fatal(err)
	}
	failRead := false
	if err := conn.Callback().Query().Before("gorm:query").Register("test:notification_error_projection", func(tx *gorm.DB) {
		if failRead && tx.Statement.Table == "notification_channels" {
			tx.AddError(errors.New("private-database-cause"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	type errorCase struct {
		name            string
		method          string
		handler         gin.HandlerFunc
		payload         map[string]any
		id              uint
		template        string
		databaseFailure bool
		status          int
		code            string
		field           string
	}
	tests := []errorCase{
		{
			name:     "invalid template",
			id:       channel.ID,
			template: "{",
			status:   http.StatusBadRequest,
			code:     "INVALID_REQUEST",
			field:    "template",
		},
		{name: "missing channel", id: channel.ID + 1, status: http.StatusNotFound, code: "NOTIFICATION_CHANNEL_NOT_FOUND"},
		{
			name: "rule missing channel", method: http.MethodPut, handler: UpdateNotificationRule,
			payload: map[string]any{"channel_id": channel.ID + 1, "event_type": "system_alert", "is_enabled": false},
			status:  http.StatusNotFound, code: "NOTIFICATION_CHANNEL_NOT_FOUND",
		},
		{
			name: "rule channel database failure", method: http.MethodPut, handler: UpdateNotificationRule,
			payload:         map[string]any{"channel_id": channel.ID, "event_type": "system_alert", "is_enabled": false},
			databaseFailure: true, status: http.StatusInternalServerError, code: "INTERNAL_ERROR",
		},
		{
			name:            "database failure",
			id:              channel.ID,
			databaseFailure: true,
			status:          http.StatusInternalServerError,
			code:            "INTERNAL_ERROR",
		},
	}
	for _, operation := range []struct {
		name    string
		method  string
		handler gin.HandlerFunc
		payload map[string]any
		fields  []string
	}{
		{"create telegram", http.MethodPost, CreateTelegramChannel, map[string]any{"channel_name": "telegram", "bot_token": "token", "chat_id": "chat"}, []string{"channel_name", "bot_token", "chat_id"}},
		{"create meow", http.MethodPost, CreateMeoWChannel, map[string]any{"channel_name": "meow", "nickname": "qms"}, []string{"channel_name", "nickname"}},
		{"create bark", http.MethodPost, CreateBarkChannel, map[string]any{"channel_name": "bark", "device_key": "key"}, []string{"channel_name", "device_key"}},
		{"create serverchan", http.MethodPost, CreateServerChanChannel, map[string]any{"channel_name": "serverchan", "sc_key": "key"}, []string{"channel_name", "sc_key"}},
		{"update telegram", http.MethodPut, UpdateTelegramChannel, map[string]any{}, []string{"channel_id"}},
		{"update meow", http.MethodPut, UpdateMeoWChannel, map[string]any{}, []string{"channel_id"}},
		{"update bark", http.MethodPut, UpdateBarkChannel, map[string]any{}, []string{"channel_id"}},
		{"update serverchan", http.MethodPut, UpdateServerChanChannel, map[string]any{}, []string{"channel_id"}},
		{"update status", http.MethodPost, UpdateChannelStatus, map[string]any{"is_enabled": false}, []string{"channel_id"}},
		{"update rule", http.MethodPut, UpdateNotificationRule, map[string]any{"channel_id": channel.ID, "event_type": "system_alert", "is_enabled": false}, []string{"channel_id", "event_type"}},
	} {
		for _, field := range operation.fields {
			zero := any("")
			if field == "channel_id" {
				zero = 0
			}
			for _, input := range []struct {
				name  string
				value any
			}{
				{"missing", nil}, {"null", nil}, {"zero", zero},
				{"wrong type", map[string]string{"private": "private-request-value"}},
			} {
				payload := make(map[string]any, len(operation.payload))
				for key, value := range operation.payload {
					payload[key] = value
				}
				if input.name != "missing" {
					payload[field] = input.value
				} else {
					delete(payload, field)
				}
				wantField := field
				if input.name == "wrong type" {
					wantField = ""
				}
				tests = append(tests, errorCase{
					name:   operation.name + "/" + field + "/" + input.name,
					method: operation.method, handler: operation.handler, payload: payload,
					status: http.StatusBadRequest, code: "INVALID_REQUEST", field: wantField,
				})
			}
		}
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			failRead = test.databaseFailure
			method, handler := test.method, test.handler
			if method == "" {
				method, handler = http.MethodPut, UpdateCustomWebhookChannel
			}
			payload := test.payload
			if payload == nil {
				payload = map[string]any{"channel_id": test.id, "template": test.template}
			}
			body, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(method, "/write", bytes.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router := gin.New()
			router.Handle(method, "/write", handler)
			router.ServeHTTP(response, request)
			var result httpapi.APIResponse[any]
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if response.Code != test.status || result.Status != test.status {
				t.Fatalf("error projection=%d %s", response.Code, response.Body.String())
			}
			if result.ErrorCode != test.code || result.Instance == "" {
				t.Fatalf("error diagnosis=%s", response.Body.String())
			}
			if result.Data != nil {
				t.Fatalf("failed write returned success data=%v", result.Data)
			}
			if result.Message == "" || bytes.Contains(response.Body.Bytes(), []byte("private-database-cause")) || bytes.Contains(response.Body.Bytes(), []byte("private-request-value")) {
				t.Fatal("internal cause leaked through notification response")
			}
			if test.field != "" && (len(result.FieldErrors) != 1 || result.FieldErrors[0].Field != test.field) {
				t.Fatalf("field location=%v", result.FieldErrors)
			}
			if test.field == "" && len(result.FieldErrors) != 0 {
				t.Fatalf("unknown error exposed field details=%v", result.FieldErrors)
			}
		})
	}
	failRead = false
	var count int64
	if err := conn.Model(&models.NotificationChannel{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 || len(manager.GetChannels()) != 0 {
		t.Fatal("invalid writes persisted or applied notification channels")
	}
	var persisted models.NotificationChannel
	if err := conn.First(&persisted, channel.ID).Error; err != nil {
		t.Fatal(err)
	}
	if persisted.ChannelName != channel.ChannelName || persisted.IsEnabled != channel.IsEnabled {
		t.Fatal("invalid writes changed the existing channel")
	}
	var rules []models.NotificationRule
	if err := conn.Order("id").Find(&rules).Error; err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rules, originalRules) {
		t.Fatal("invalid writes changed notification rules")
	}
}

func TestNotificationConnectionUnclassifiedSendFailureUsesSafeServerError(t *testing.T) {
	setupNotificationApplicationTest(t, nil)
	remoteCause := "remote-private-failure"
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, remoteCause)
	}))
	defer remote.Close()
	channel := models.NotificationChannel{ChannelType: "webhook", ChannelName: "test", IsEnabled: true}
	if err := notifconfig.CreateNotificationChannel(t.Context(), &channel, func(tx *gorm.DB, id uint) error {
		return tx.Create(&models.CustomWebhookChannelConfig{
			ChannelID: id,
			Endpoint:  remote.URL,
			Method:    "POST",
			Format:    "text",
			Template:  "{{title}}",
		}).Error
	}); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"channel_id": channel.ID})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/test", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router := gin.New()
	router.POST("/test", TestChannelConnection)
	router.ServeHTTP(response, request)
	var result httpapi.APIResponse[any]
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusInternalServerError || result.Status != response.Code {
		t.Fatalf("unclassified send failure response=%d %s", response.Code, response.Body.String())
	}
	if result.ErrorCode != "NOTIFICATION_TEST_FAILED" || result.Instance == "" {
		t.Fatalf("send failure diagnosis=%s", response.Body.String())
	}
	if result.Data != nil || bytes.Contains(response.Body.Bytes(), []byte(remoteCause)) {
		t.Fatalf("send failure leaked its cause=%s", response.Body.String())
	}
}

func TestNotificationCredentialsAreNotCacheable(t *testing.T) {
	const credential = "test-private-notification-credential"
	for _, test := range []struct {
		channelType string
		handler     gin.HandlerFunc
		config      func(uint) any
	}{
		{"telegram", GetTelegramChannel, func(id uint) any {
			return &models.TelegramChannelConfig{ChannelID: id, BotToken: credential}
		}},
		{"meow", GetMeoWChannel, func(id uint) any {
			return &models.MeoWChannelConfig{ChannelID: id, Nickname: credential}
		}},
		{"bark", GetBarkChannel, func(id uint) any {
			return &models.BarkChannelConfig{ChannelID: id, DeviceKey: credential}
		}},
		{"serverchan", GetServerChanChannel, func(id uint) any {
			return &models.ServerChanChannelConfig{ChannelID: id, SCKEY: credential}
		}},
		{"webhook", GetCustomWebhookChannel, func(id uint) any {
			return &models.CustomWebhookChannelConfig{ChannelID: id, AuthToken: credential}
		}},
	} {
		t.Run(test.channelType, func(t *testing.T) {
			conn, _ := setupNotificationApplicationTest(t, nil)
			config := test.config(0)
			if err := conn.AutoMigrate(config); err != nil {
				t.Fatal(err)
			}
			channel := models.NotificationChannel{ChannelType: test.channelType, ChannelName: "test"}
			if err := notifconfig.CreateNotificationChannel(t.Context(), &channel, func(tx *gorm.DB, id uint) error {
				return tx.Create(test.config(id)).Error
			}); err != nil {
				t.Fatal(err)
			}
			router := gin.New()
			router.GET("/:id", test.handler)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/%d", channel.ID), nil))
			if response.Code != http.StatusOK || !bytes.Contains(response.Body.Bytes(), []byte(credential)) {
				t.Fatal("credential query did not return the stored configuration")
			}
			if response.Header().Get("Cache-Control") != "no-store, private" {
				t.Fatalf("credential response cache policy=%q", response.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestNotificationUnifiedChannelCRUDAndTestConnectionValidation(t *testing.T) {
	conn, _ := setupNotificationApplicationTest(t, nil)
	if err := conn.AutoMigrate(
		&models.MeoWChannelConfig{},
		&models.BarkChannelConfig{},
		&models.ServerChanChannelConfig{},
	); err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.POST("/channels/telegram", CreateTelegramChannel)
	router.GET("/channels/telegram/:id", GetTelegramChannel)
	router.PUT("/channels/telegram", UpdateTelegramChannel)
	router.POST("/channels/meow", CreateMeoWChannel)
	router.GET("/channels/meow/:id", GetMeoWChannel)
	router.PUT("/channels/meow", UpdateMeoWChannel)
	router.POST("/channels/bark", CreateBarkChannel)
	router.GET("/channels/bark/:id", GetBarkChannel)
	router.PUT("/channels/bark", UpdateBarkChannel)
	router.POST("/channels/serverchan", CreateServerChanChannel)
	router.GET("/channels/serverchan/:id", GetServerChanChannel)
	router.PUT("/channels/serverchan", UpdateServerChanChannel)
	router.POST("/channels/webhook", CreateCustomWebhookChannel)
	router.GET("/channels/webhook/:id", GetCustomWebhookChannel)
	router.PUT("/channels/webhook", UpdateCustomWebhookChannel)
	router.DELETE("/channels/:id", DeleteChannel)
	router.POST("/channels/test", TestChannelConnection)

	doReq := func(method, path string, payload any) *httptest.ResponseRecorder {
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
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	cases := []struct {
		channelType string
		createBody  map[string]any
		updateBody  func(id uint) map[string]any
		wrongGet    string
	}{
		{
			channelType: "telegram",
			createBody:  map[string]any{"channel_name": "tg-1", "bot_token": "bot-token", "chat_id": "1001"},
			updateBody:  func(id uint) map[string]any { return map[string]any{"channel_id": id, "channel_name": "tg-updated"} },
			wrongGet:    "/channels/meow/%d",
		},
		{
			channelType: "meow",
			createBody:  map[string]any{"channel_name": "meow-1", "nickname": "nick"},
			updateBody:  func(id uint) map[string]any { return map[string]any{"channel_id": id, "channel_name": "meow-updated"} },
			wrongGet:    "/channels/bark/%d",
		},
		{
			channelType: "bark",
			createBody:  map[string]any{"channel_name": "bark-1", "device_key": "dev-key"},
			updateBody:  func(id uint) map[string]any { return map[string]any{"channel_id": id, "channel_name": "bark-updated"} },
			wrongGet:    "/channels/serverchan/%d",
		},
		{
			channelType: "serverchan",
			createBody:  map[string]any{"channel_name": "sc-1", "sc_key": "sct-key"},
			updateBody:  func(id uint) map[string]any { return map[string]any{"channel_id": id, "channel_name": "sc-updated"} },
			wrongGet:    "/channels/telegram/%d",
		},
		{
			channelType: "webhook",
			createBody: map[string]any{
				"channel_name": "wh-1",
				"endpoint":     "https://example.com/hook",
				"method":       "POST",
				"format":       "json",
				"template":     `{"text":"{{title}}"}`,
				"headers":      map[string]string{"X-Test": "ok"},
			},
			updateBody: func(id uint) map[string]any { return map[string]any{"channel_id": id, "channel_name": "wh-updated"} },
			wrongGet:   "/channels/telegram/%d",
		},
	}

	for _, tc := range cases {
		t.Run(tc.channelType, func(t *testing.T) {
			createRec := doReq(http.MethodPost, "/channels/"+tc.channelType, tc.createBody)
			if createRec.Code != http.StatusCreated {
				t.Fatalf("create %s = %d %s", tc.channelType, createRec.Code, createRec.Body.String())
			}
			var created httpapi.APIResponse[notificationChannelResponse]
			if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
				t.Fatal(err)
			}
			wantLoc := fmt.Sprintf("/api/setting/notification/channels/%s/%d", tc.channelType, created.Data.ID)
			if createRec.Header().Get("Location") != wantLoc {
				t.Fatalf("Location = %q, want %q", createRec.Header().Get("Location"), wantLoc)
			}

			// Telegram 代理凭据脱敏回归验证。
			if tc.channelType == "telegram" {
				if err := conn.Model(&models.TelegramChannelConfig{}).Where("channel_id = ?", created.Data.ID).Update("proxy_url", "http://alice:secretpass@127.0.0.1:7890").Error; err != nil {
					t.Fatal(err)
				}
			}

			getRec := doReq(http.MethodGet, fmt.Sprintf("/channels/%s/%d", tc.channelType, created.Data.ID), nil)
			if getRec.Code != http.StatusOK || getRec.Header().Get("Cache-Control") != "no-store, private" {
				t.Fatalf("get %s = %d headers=%v body=%s", tc.channelType, getRec.Code, getRec.Header(), getRec.Body.String())
			}
			if tc.channelType == "telegram" && bytes.Contains(getRec.Body.Bytes(), []byte("secretpass")) {
				t.Fatalf("telegram proxy_url 未脱敏: %s", getRec.Body.String())
			}
			if tc.channelType == "webhook" && !bytes.Contains(getRec.Body.Bytes(), []byte(`"X-Test":"ok"`)) {
				t.Fatalf("webhook headers JSON 未正确展开为对象: %s", getRec.Body.String())
			}

			// 渠道类型不匹配返回 400 NOTIFICATION_CHANNEL_TYPE_MISMATCH。
			mismatchRec := doReq(http.MethodGet, fmt.Sprintf(tc.wrongGet, created.Data.ID), nil)
			var mismatch httpapi.APIResponse[any]
			if err := json.Unmarshal(mismatchRec.Body.Bytes(), &mismatch); err != nil {
				t.Fatal(err)
			}
			if mismatchRec.Code != http.StatusBadRequest || mismatch.ErrorCode != "NOTIFICATION_CHANNEL_TYPE_MISMATCH" {
				t.Fatalf("type mismatch = %d %s", mismatchRec.Code, mismatchRec.Body.String())
			}

			// 更新返回 200 并更新名称。
			updateRec := doReq(http.MethodPut, "/channels/"+tc.channelType, tc.updateBody(created.Data.ID))
			var updated httpapi.APIResponse[notificationChannelResponse]
			if err := json.Unmarshal(updateRec.Body.Bytes(), &updated); err != nil {
				t.Fatal(err)
			}
			if updateRec.Code != http.StatusOK || updated.Data.ChannelName != tc.updateBody(created.Data.ID)["channel_name"] {
				t.Fatalf("update %s = %d %s", tc.channelType, updateRec.Code, updateRec.Body.String())
			}

			// 删除返回 200。
			delRec := doReq(http.MethodDelete, fmt.Sprintf("/channels/%d", created.Data.ID), nil)
			if delRec.Code != http.StatusOK {
				t.Fatalf("delete %s = %d %s", tc.channelType, delRec.Code, delRec.Body.String())
			}
		})
	}

	// TestChannelConnection 迁移 DTO 后对缺失/零值 channel_id 返回 400 INVALID_REQUEST + field_errors。
	for _, payload := range []map[string]any{{}, {"channel_id": 0}} {
		rec := doReq(http.MethodPost, "/channels/test", payload)
		var failure httpapi.APIResponse[any]
		if err := json.Unmarshal(rec.Body.Bytes(), &failure); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusBadRequest || failure.ErrorCode != "INVALID_REQUEST" || len(failure.FieldErrors) != 1 || failure.FieldErrors[0].Field != "channel_id" {
			t.Fatalf("TestChannelConnection(%v) = %d %s", payload, rec.Code, rec.Body.String())
		}
	}
}

func TestNotificationTestChannelConnectionUsesOutboundProxy(t *testing.T) {
	conn, _ := setupNotificationApplicationTest(t, nil)
	if err := conn.AutoMigrate(
		&models.Settings{},
		&models.MeoWChannelConfig{},
		&models.BarkChannelConfig{},
		&models.ServerChanChannelConfig{},
	); err != nil {
		t.Fatal(err)
	}

	oldSettings := configsettings.SettingsGlobal
	t.Cleanup(func() {
		configsettings.ResetRuntimeSettingsState()
		configsettings.SettingsGlobal = oldSettings
	})

	var directHits, proxyHits atomic.Int32
	directServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"status":200,"code":0}`)
	}))
	defer directServer.Close()

	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"status":200,"code":0}`)
	}))
	defer proxyServer.Close()

	setOutboundProxy := func(t *testing.T, proxyURL string) {
		t.Helper()
		if err := conn.Where("1 = 1").Delete(&models.Settings{}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&models.Settings{HttpProxy: proxyURL}).Error; err != nil {
			t.Fatal(err)
		}
		configsettings.SettingsGlobal = &models.Settings{}
		configsettings.LoadSettings()
		if got := configsettings.GetHTTPProxy(); got != proxyURL {
			t.Fatalf("outbound proxy 未生效：got=%q want=%q", got, proxyURL)
		}
	}

	channelSpecs := []struct {
		channelType string
		create      func(tx *gorm.DB, id uint) error
	}{
		{
			channelType: "meow",
			create: func(tx *gorm.DB, id uint) error {
				return tx.Create(&models.MeoWChannelConfig{
					ChannelID: id,
					Nickname:  "nick",
					Endpoint:  directServer.URL,
				}).Error
			},
		},
		{
			channelType: "bark",
			create: func(tx *gorm.DB, id uint) error {
				return tx.Create(&models.BarkChannelConfig{
					ChannelID: id,
					DeviceKey: "device-key",
					ServerURL: directServer.URL,
				}).Error
			},
		},
		{
			channelType: "serverchan",
			create: func(tx *gorm.DB, id uint) error {
				return tx.Create(&models.ServerChanChannelConfig{
					ChannelID: id,
					SCKEY:     "sc-key",
					Endpoint:  directServer.URL,
				}).Error
			},
		},
		{
			channelType: "webhook",
			create: func(tx *gorm.DB, id uint) error {
				return tx.Create(&models.CustomWebhookChannelConfig{
					ChannelID: id,
					Endpoint:  directServer.URL,
					Method:    "POST",
					Format:    "text",
					Template:  "{{title}}",
				}).Error
			},
		},
	}

	channelIDs := make(map[string]uint, len(channelSpecs))
	for _, spec := range channelSpecs {
		channel := models.NotificationChannel{
			ChannelType: spec.channelType,
			ChannelName: "proxy-test-" + spec.channelType,
			IsEnabled:   true,
		}
		if err := notifconfig.CreateNotificationChannel(t.Context(), &channel, spec.create); err != nil {
			t.Fatal(err)
		}
		channelIDs[spec.channelType] = channel.ID
	}

	router := gin.New()
	router.POST("/test", TestChannelConnection)

	sendTest := func(t *testing.T, channelID uint) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]any{"channel_id": channelID})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/test", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	t.Run("合法出站代理生效且不直连上游", func(t *testing.T) {
		setOutboundProxy(t, proxyServer.URL)
		for _, spec := range channelSpecs {
			t.Run(spec.channelType, func(t *testing.T) {
				directHits.Store(0)
				proxyHits.Store(0)

				rec := sendTest(t, channelIDs[spec.channelType])
				if rec.Code != http.StatusOK {
					t.Fatalf("%s 通过合法代理测试失败：%d %s", spec.channelType, rec.Code, rec.Body.String())
				}
				if proxyHits.Load() != 1 {
					t.Fatalf("%s 未经由出站代理转发：proxyHits=%d", spec.channelType, proxyHits.Load())
				}
				if directHits.Load() != 0 {
					t.Fatalf("%s 绕过代理直连上游：directHits=%d", spec.channelType, directHits.Load())
				}
			})
		}
	})

	t.Run("非法出站代理直接报错绝不裸连", func(t *testing.T) {
		const proxySecret = "proxy-secret-token"
		setOutboundProxy(t, "ftp://user:"+proxySecret+"@invalid-proxy.example:21")
		for _, spec := range channelSpecs {
			t.Run(spec.channelType, func(t *testing.T) {
				directHits.Store(0)
				proxyHits.Store(0)

				rec := sendTest(t, channelIDs[spec.channelType])
				var result httpapi.APIResponse[any]
				if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if rec.Code != http.StatusInternalServerError || result.ErrorCode != "NOTIFICATION_TEST_FAILED" {
					t.Fatalf("%s 非法代理应返回 500 NOTIFICATION_TEST_FAILED，实际：%d %s", spec.channelType, rec.Code, rec.Body.String())
				}
				if bytes.Contains(rec.Body.Bytes(), []byte(proxySecret)) {
					t.Fatalf("%s 非法代理错误响应泄露了代理凭据：%s", spec.channelType, rec.Body.String())
				}
				if directHits.Load() != 0 {
					t.Fatalf("%s 非法代理时回退裸连上游：directHits=%d", spec.channelType, directHits.Load())
				}
			})
		}
	})
}

func TestGetNotificationRulesValidatesChannelIDQuery(t *testing.T) {
	conn, _ := setupNotificationApplicationTest(t, nil)
	ch1 := models.NotificationChannel{ChannelType: "custom_webhook", ChannelName: "ch1", IsEnabled: true}
	ch2 := models.NotificationChannel{ChannelType: "custom_webhook", ChannelName: "ch2", IsEnabled: true}
	if err := conn.Create(&ch1).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&ch2).Error; err != nil {
		t.Fatal(err)
	}
	rules := []models.NotificationRule{
		{ChannelID: ch1.ID, EventType: "strm_sync_complete", IsEnabled: true},
		{ChannelID: ch2.ID, EventType: "scrape_finish", IsEnabled: true},
	}
	if err := conn.Create(&rules).Error; err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.GET("/notification/rules", GetNotificationRules)

	for _, invalid := range []string{"abc", "0", "-1", "1.5"} {
		t.Run("invalid_"+invalid, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/notification/rules?channel_id="+invalid, nil))
			var resp httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusBadRequest || resp.ErrorCode != "INVALID_REQUEST" || len(resp.FieldErrors) != 1 || resp.FieldErrors[0].Field != "channel_id" {
				t.Fatalf("channel_id=%q got HTTP=%d body=%s", invalid, w.Code, w.Body.String())
			}
		})
	}

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notification/rules?channel_id=%d", ch1.ID), nil))
	var okResp httpapi.APIResponse[[]models.NotificationRule]
	if err := json.Unmarshal(w.Body.Bytes(), &okResp); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || len(okResp.Data) != 1 || okResp.Data[0].ChannelID != ch1.ID {
		t.Fatalf("valid channel_id got HTTP=%d body=%s", w.Code, w.Body.String())
	}
}

func TestGetNotificationChannelsOrdersByIDAsc(t *testing.T) {
	conn, _ := setupNotificationApplicationTest(t, nil)
	for _, ch := range []*models.NotificationChannel{
		{ID: 30, ChannelType: "webhook", ChannelName: "ch-30", IsEnabled: true},
		{ID: 10, ChannelType: "webhook", ChannelName: "ch-10", IsEnabled: true},
		{ID: 20, ChannelType: "webhook", ChannelName: "ch-20", IsEnabled: true},
	} {
		if err := conn.Create(ch).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Model(&models.NotificationChannel{}).Where("id = ?", 10).Update("channel_name", "ch-10-updated").Error; err != nil {
		t.Fatal(err)
	}

	var sawOrderAsc bool
	const cb = "test:notification_channels_order_asc"
	if err := conn.Callback().Query().After("gorm:query").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "notification_channels" && strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "order by id asc") {
			sawOrderAsc = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Callback().Query().Remove(cb) })

	router := gin.New()
	router.GET("/notification/channels", GetNotificationChannels)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/notification/channels", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GetNotificationChannels HTTP=%d body=%s", w.Code, w.Body.String())
	}
	var resp httpapi.APIResponse[[]notificationChannelResponse]
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Data) != 3 || resp.Data[0].ID != 10 || resp.Data[1].ID != 20 || resp.Data[2].ID != 30 {
		t.Fatalf("通知渠道列表未按 id ASC 返回：%+v", resp.Data)
	}
	if !sawOrderAsc {
		t.Fatal("GetNotificationChannels 未生成 ORDER BY id ASC 子句")
	}
}

func TestGetNotificationRulesOrdersByIDAsc(t *testing.T) {
	conn, _ := setupNotificationApplicationTest(t, nil)
	ch1 := models.NotificationChannel{ChannelType: "webhook", ChannelName: "ch-1", IsEnabled: true}
	ch2 := models.NotificationChannel{ChannelType: "webhook", ChannelName: "ch-2", IsEnabled: true}
	if err := conn.Create(&ch1).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&ch2).Error; err != nil {
		t.Fatal(err)
	}
	for _, rule := range []*models.NotificationRule{
		{ID: 30, ChannelID: ch1.ID, EventType: "scrape_finish", IsEnabled: true},
		{ID: 10, ChannelID: ch1.ID, EventType: "strm_sync_complete", IsEnabled: true},
		{ID: 20, ChannelID: ch2.ID, EventType: "system_alert", IsEnabled: true},
	} {
		if err := conn.Create(rule).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Model(&models.NotificationRule{}).Where("id = ?", 10).Update("is_enabled", false).Error; err != nil {
		t.Fatal(err)
	}

	var sawOrderAsc bool
	const cb = "test:notification_rules_order_asc"
	if err := conn.Callback().Query().After("gorm:query").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "notification_rules" && strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "order by id asc") {
			sawOrderAsc = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Callback().Query().Remove(cb) })

	router := gin.New()
	router.GET("/notification/rules", GetNotificationRules)

	// 1. 全量查询按 id ASC 返回。
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/notification/rules", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GetNotificationRules HTTP=%d body=%s", w.Code, w.Body.String())
	}
	var allResp httpapi.APIResponse[[]models.NotificationRule]
	if err := json.Unmarshal(w.Body.Bytes(), &allResp); err != nil {
		t.Fatal(err)
	}
	if len(allResp.Data) != 3 || allResp.Data[0].ID != 10 || allResp.Data[1].ID != 20 || allResp.Data[2].ID != 30 {
		t.Fatalf("通知规则列表未按 id ASC 返回：%+v", allResp.Data)
	}
	if !sawOrderAsc {
		t.Fatal("GetNotificationRules 未生成 ORDER BY id ASC 子句")
	}

	// 2. 指定 channel_id 筛选同样按 id ASC 返回。
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notification/rules?channel_id=%d", ch1.ID), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GetNotificationRules(channel_id) HTTP=%d body=%s", w.Code, w.Body.String())
	}
	var filteredResp httpapi.APIResponse[[]models.NotificationRule]
	if err := json.Unmarshal(w.Body.Bytes(), &filteredResp); err != nil {
		t.Fatal(err)
	}
	if len(filteredResp.Data) != 2 || filteredResp.Data[0].ID != 10 || filteredResp.Data[1].ID != 30 {
		t.Fatalf("按渠道筛选通知规则未按 id ASC 返回：%+v", filteredResp.Data)
	}
}
