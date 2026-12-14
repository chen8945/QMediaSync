package controllers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/db"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/web/dashboard"
)

func TestGetDashboardSummaryAuthAndEnvelope(t *testing.T) {
	_, user, _, _ := setupAuthSecurityTest(t)

	if err := db.Db.AutoMigrate(
		&models.Account{},
		&models.SyncPath{},
		&models.Sync{},
		&models.DbUploadTask{},
		&models.DbDownloadTask{},
		&models.ScrapePath{},
		&models.ScrapeMediaFile{},
		&models.MediaServerConfig{},
		&models.BackupConfig{},
		&models.BackupRecord{},
		&models.Settings{},
	); err != nil {
		t.Fatalf("迁移测试表失败：%v", err)
	}

	_, rawKey, err := models.CreateAPIKey(user.ID, "dashboard-read-key")
	if err != nil {
		t.Fatalf("创建 API Key 失败：%v", err)
	}

	r := gin.New()
	api := r.Group("/api")
	api.Use(JWTAuthMiddleware())
	api.GET("/dashboard/summary", GetDashboardSummary)

	// 未鉴权必须返回 401
	unauthRec := httptest.NewRecorder()
	r.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/api/dashboard/summary", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("未鉴权访问返回 %d，期望 401，body=%s", unauthRec.Code, unauthRec.Body.String())
	}

	// 已鉴权返回 200 及完整聚合结构
	authReq := httptest.NewRequest(http.MethodGet, "/api/dashboard/summary", nil)
	authReq.Header.Set(apiKeyHeaderName, rawKey)
	authRec := httptest.NewRecorder()
	r.ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusOK {
		t.Fatalf("已鉴权访问返回 %d，期望 200，body=%s", authRec.Code, authRec.Body.String())
	}

	var resp httpapi.APIResponse[dashboard.Summary]
	if err := json.Unmarshal(authRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败：%v，body=%s", err, authRec.Body.String())
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("resp.Status = %d，期望 200", resp.Status)
	}
	if !resp.Data.Accounts.Available || !resp.Data.Sync.Available || !resp.Data.Queues.Available ||
		!resp.Data.Scrape.Available || !resp.Data.MediaLibrary.Available || !resp.Data.Backup.Available ||
		!resp.Data.RecentActivities.Available || !resp.Data.Onboarding.Available {
		t.Fatalf("全部子域应可用：%+v", resp.Data)
	}
	if resp.Data.RecentActivities.Items == nil {
		t.Fatal("recent_activities.items 不得为 nil")
	}
}
