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

func TestGetDashboardSummarySelectiveSections(t *testing.T) {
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

	account := models.Account{Name: "115-test", SourceType: models.SourceType115, UserId: "u1", Token: "tok"}
	if err := db.Db.Create(&account).Error; err != nil {
		t.Fatalf("创建测试账号失败：%v", err)
	}
	syncPath := models.SyncPath{BaseCid: "cid-1", LocalPath: "/strm", RemotePath: "/Movies", SourceType: models.SourceType115, AccountId: account.ID, EnableCron: true}
	if err := db.Db.Create(&syncPath).Error; err != nil {
		t.Fatalf("创建测试同步目录失败：%v", err)
	}
	uploadTask := models.DbUploadTask{Status: models.UploadStatusPending, FileName: "clip.mkv", LocalFullPath: "/in/clip.mkv"}
	if err := db.Db.Create(&uploadTask).Error; err != nil {
		t.Fatalf("创建测试上传任务失败：%v", err)
	}

	_, rawKey, err := models.CreateAPIKey(user.ID, "dashboard-sections-key")
	if err != nil {
		t.Fatalf("创建 API Key 失败：%v", err)
	}

	r := gin.New()
	api := r.Group("/api")
	api.Use(JWTAuthMiddleware())
	api.GET("/dashboard/summary", GetDashboardSummary)

	doGet := func(url string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req.Header.Set(apiKeyHeaderName, rawKey)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	t.Run("按需查询 sync 与 queues 子域", func(t *testing.T) {
		rec := doGet("/api/dashboard/summary?sections=sync,queues")
		if rec.Code != http.StatusOK {
			t.Fatalf("状态码 = %d，期望 200，body=%s", rec.Code, rec.Body.String())
		}
		var resp httpapi.APIResponse[dashboard.Summary]
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("解析响应失败：%v，body=%s", err, rec.Body.String())
		}
		if !resp.Data.Sync.Available || resp.Data.Sync.Total != 1 || !resp.Data.Queues.Available || resp.Data.Queues.UploadActive != 1 {
			t.Fatalf("请求子域 sync/queues 应已填充：%+v", resp.Data)
		}
		if resp.Data.Accounts.Available || resp.Data.Accounts.Total != 0 ||
			resp.Data.Scrape.Available || resp.Data.MediaLibrary.Available ||
			resp.Data.Backup.Available || resp.Data.RecentActivities.Available || resp.Data.Onboarding.Available {
			t.Fatalf("未请求子域应保持 available=false 且不填充：%+v", resp.Data)
		}
	})

	t.Run("空 sections 参数保持返回全部 8 个子域", func(t *testing.T) {
		rec := doGet("/api/dashboard/summary?sections=")
		if rec.Code != http.StatusOK {
			t.Fatalf("状态码 = %d，期望 200，body=%s", rec.Code, rec.Body.String())
		}
		var resp httpapi.APIResponse[dashboard.Summary]
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("解析响应失败：%v，body=%s", err, rec.Body.String())
		}
		if !resp.Data.Accounts.Available || resp.Data.Accounts.Total != 1 ||
			!resp.Data.Sync.Available || !resp.Data.Queues.Available ||
			!resp.Data.Scrape.Available || !resp.Data.MediaLibrary.Available ||
			!resp.Data.Backup.Available || !resp.Data.RecentActivities.Available || !resp.Data.Onboarding.Available {
			t.Fatalf("空 sections 应返回全部 8 个可用子域：%+v", resp.Data)
		}
	})

	t.Run("未知 sections 返回 400 INVALID_REQUEST", func(t *testing.T) {
		rec := doGet("/api/dashboard/summary?sections=unknown")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("状态码 = %d，期望 400，body=%s", rec.Code, rec.Body.String())
		}
		var resp httpapi.APIResponse[any]
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("解析错误响应失败：%v，body=%s", err, rec.Body.String())
		}
		if resp.Status != http.StatusBadRequest || resp.ErrorCode != "INVALID_REQUEST" {
			t.Fatalf("错误响应异常：%+v", resp)
		}
		if len(resp.FieldErrors) != 1 || resp.FieldErrors[0].Field != "sections" {
			t.Fatalf("field_errors 应定位 sections 字段：%+v", resp.FieldErrors)
		}
	})

	t.Run("仅包含逗号无有效子域返回 400 INVALID_REQUEST", func(t *testing.T) {
		rec := doGet("/api/dashboard/summary?sections=,")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("状态码 = %d，期望 400，body=%s", rec.Code, rec.Body.String())
		}
		var resp httpapi.APIResponse[any]
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("解析错误响应失败：%v，body=%s", err, rec.Body.String())
		}
		if resp.Status != http.StatusBadRequest || resp.ErrorCode != "INVALID_REQUEST" {
			t.Fatalf("错误响应异常：%+v", resp)
		}
	})
}
