package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/database/cleanup"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
)

func TestCleanupDatabaseRejectsAllFalseWith400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/api/database/cleanup", CleanupDatabase)

	for _, tc := range []struct {
		name string
		body string
	}{
		{"all_false", `{"clean_sync_and_transfer":false,"clean_media_server_history":false,"clean_sessions_and_temp":false,"clean_scrape_records":false,"clean_failed_backups":false,"compact_database":false}`},
		{"empty_object", `{}`},
		{"malformed_json", `{invalid`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/database/cleanup", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(rec, req)

			var resp httpapi.APIResponse[any]
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("解析响应失败: %v (%s)", err, rec.Body)
			}
			if rec.Code != http.StatusBadRequest || resp.Status != http.StatusBadRequest || resp.ErrorCode != "INVALID_REQUEST" {
				t.Fatalf("期望 400 INVALID_REQUEST，实际 HTTP=%d body=%s", rec.Code, rec.Body)
			}
		})
	}
}

func TestCleanupDatabaseReturns409OnConcurrentCleanup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	origRunner := databaseCleanupRunner
	t.Cleanup(func() { databaseCleanupRunner = origRunner })
	databaseCleanupRunner = func(context.Context, cleanup.CleanupOptions) (cleanup.CleanupResult, error) {
		return cleanup.CleanupResult{}, cleanup.ErrCleanupInProgress
	}

	router := gin.New()
	router.POST("/api/database/cleanup", CleanupDatabase)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/database/cleanup", strings.NewReader(`{"clean_sessions_and_temp":true}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	var resp httpapi.APIResponse[any]
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if rec.Code != http.StatusConflict || resp.Status != http.StatusConflict || resp.ErrorCode != "CLEANUP_IN_PROGRESS" {
		t.Fatalf("期望 409 CLEANUP_IN_PROGRESS，实际 HTTP=%d body=%s", rec.Code, rec.Body)
	}
}

func TestCleanupDatabaseHidesInternalErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	origRunner := databaseCleanupRunner
	origLogger := helpers.AppLogger
	var logs bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logs, "", 0)}
	t.Cleanup(func() {
		databaseCleanupRunner = origRunner
		helpers.AppLogger = origLogger
	})

	secretErr := "sqlite internal table media_server_item_evidences locked"
	databaseCleanupRunner = func(context.Context, cleanup.CleanupOptions) (cleanup.CleanupResult, error) {
		return cleanup.CleanupResult{}, errors.New(secretErr)
	}

	router := gin.New()
	router.POST("/api/database/cleanup", CleanupDatabase)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/database/cleanup", strings.NewReader(`{"clean_media_server_history":true}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	var resp httpapi.APIResponse[any]
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if rec.Code != http.StatusInternalServerError || resp.ErrorCode != "INTERNAL_ERROR" || resp.Instance == "" {
		t.Fatalf("期望 500 INTERNAL_ERROR，实际 HTTP=%d body=%s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), secretErr) || strings.Contains(rec.Body.String(), "media_server_item_evidences") {
		t.Fatalf("错误响应泄露内部细节: %s", rec.Body)
	}
	if !strings.Contains(logs.String(), secretErr) || !strings.Contains(logs.String(), resp.Instance) {
		t.Fatalf("诊断日志未记录原因与 instance: %s", &logs)
	}
}

func TestCleanupDatabaseSuccessPayloadAndUserFriendlySummary(t *testing.T) {
	conn := setupControllerTestDB(t, &models.UserSession{}, &models.BackupRecord{})
	old40d := time.Now().AddDate(0, 0, -40).UnixMilli()
	if err := conn.Create(&models.UserSession{
		SessionID:     "ctrl-expired",
		TokenID:       "ctrl-tok",
		UserID:        1,
		Username:      "admin",
		CSRFTokenHash: "h",
		ExpiresAt:     old40d,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.BackupRecord{
		BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d},
		Status:    models.BackupStatusFailed,
	}).Error; err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/api/database/cleanup", CleanupDatabase)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(
		http.MethodPost,
		"/api/database/cleanup",
		strings.NewReader(`{"clean_sessions_and_temp":true,"clean_failed_backups":true}`),
	)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	var resp httpapi.APIResponse[cleanup.CleanupResult]
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析成功响应失败: %v (%s)", err, rec.Body)
	}
	if rec.Code != http.StatusOK || resp.Status != http.StatusOK {
		t.Fatalf("期望 200 OK，实际 HTTP=%d body=%s", rec.Code, rec.Body)
	}
	if resp.Data.TotalDeleted != 2 || resp.Data.SessionsAndTemp != 1 || resp.Data.FailedBackups != 1 || resp.Data.Compacted {
		t.Fatalf("清理结果计数不符预期: %+v", resp.Data)
	}
	if resp.Data.Summary == "" || resp.Message != resp.Data.Summary {
		t.Fatalf("响应 summary/message 异常: message=%q summary=%q", resp.Message, resp.Data.Summary)
	}
	for _, internalName := range []string{
		"user_sessions", "backup_records", "syncs", "upload_tasks",
		"media_server_", "scrape_media_files", "directory_operations",
		"VACUUM", "ANALYZE", "PRAGMA",
	} {
		if strings.Contains(resp.Data.Summary, internalName) || strings.Contains(resp.Message, internalName) {
			t.Fatalf("用户可见 summary 不得包含内部表名或 SQL 术语 %q: %s", internalName, resp.Data.Summary)
		}
	}
}
