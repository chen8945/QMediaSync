package app

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func TestStage3CScrapeCanonicalAndLegacyRoutes(t *testing.T) {
	env := setupStage3BWiringEnv(t)

	if err := db.Db.AutoMigrate(
		&models.ScrapePath{},
		&models.ScrapePathCategory{},
		&models.ScrapeStrmPath{},
		&models.SyncPathScrapePath{},
		&models.ScrapeMediaFile{},
	); err != nil {
		t.Fatalf("迁移刮削路由测试表失败：%v", err)
	}

	scrapePath := &models.ScrapePath{
		SourceType: models.SourceTypeLocal,
		MediaType:  models.MediaTypeMovie,
		SourcePath: t.TempDir(),
		DestPath:   t.TempDir(),
		ScrapeType: models.ScrapeTypeOnly,
		RenameType: models.RenameTypeSame,
		VideoExt:   `[".mkv"]`,
	}
	if err := db.Db.Create(scrapePath).Error; err != nil {
		t.Fatalf("创建测试刮削路径失败：%v", err)
	}

	// 1. 验证全部 9 组规范路由均已挂载并受鉴权保护，旧版拼写别名已下线并返回 404。
	type routePair struct {
		method    string
		canonical string
		legacy    string
		payload   any
	}
	id := scrapePath.ID
	routePairs := []routePair{
		{http.MethodGet, "/api/scrape/paths", "/api/scrape/pathes", nil},
		{http.MethodPost, "/api/scrape/paths", "/api/scrape/pathes", map[string]any{}},
		{http.MethodDelete, fmt.Sprintf("/api/scrape/paths/%d", id), fmt.Sprintf("/api/scrape/pathes/%d", id), nil},
		{http.MethodGet, fmt.Sprintf("/api/scrape/paths/%d", id), fmt.Sprintf("/api/scrape/pathes/%d", id), nil},
		{http.MethodPost, "/api/scrape/paths/start", "/api/scrape/pathes/start", map[string]any{"id": 0}},
		{http.MethodPost, "/api/scrape/paths/stop", "/api/scrape/pathes/stop", map[string]any{"id": 0}},
		{http.MethodPost, "/api/scrape/paths/toggle-cron", "/api/scrape/pathes/toggle-cron", map[string]any{"id": 0}},
		{http.MethodPost, "/api/scrape/sync-paths", "/api/scrape/sync-pathes", map[string]any{"scrape_path_id": id, "sync_path_ids": []uint{env.syncPath.ID}}},
		{http.MethodGet, fmt.Sprintf("/api/scrape/sync-paths?scrape_path_id=%d", id), fmt.Sprintf("/api/scrape/sync-pathes?scrape_path_id=%d", id), nil},
	}

	for _, pair := range routePairs {
		unauth := env.doJSON(t, pair.method, pair.canonical, pair.payload, "none", nil)
		if unauth.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s 未鉴权返回 %d，期望 401（不得返回 404 未挂载）", pair.method, pair.canonical, unauth.Code)
		}
		for _, authMode := range []string{"none", "apikey"} {
			legacyResp := env.doJSON(t, pair.method, pair.legacy, pair.payload, authMode, nil)
			if legacyResp.Code != http.StatusNotFound || !strings.Contains(legacyResp.Body.String(), `"RESOURCE_NOT_FOUND"`) {
				t.Fatalf("%s %s (auth=%s) 旧路由应返回 404 RESOURCE_NOT_FOUND，实际 %d %s", pair.method, pair.legacy, authMode, legacyResp.Code, legacyResp.Body.String())
			}
		}
	}

	// 2. 端到端验证全部 9 组规范路由行为正常（不删除测试路径的前提下验证其余 8 组，再验证 DELETE 路由参数校验）。
	listRec := env.doJSON(t, http.MethodGet, "/api/scrape/paths", nil, "apikey", nil)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), fmt.Sprintf(`"id":%d`, id)) {
		t.Fatalf("GET /api/scrape/paths = %d %s", listRec.Code, listRec.Body.String())
	}

	detailPath := fmt.Sprintf("/api/scrape/paths/%d", id)
	detailRec := env.doJSON(t, http.MethodGet, detailPath, nil, "apikey", nil)
	if detailRec.Code != http.StatusOK || !strings.Contains(detailRec.Body.String(), fmt.Sprintf(`"id":%d`, id)) {
		t.Fatalf("GET %s = %d %s", detailPath, detailRec.Code, detailRec.Body.String())
	}

	saveRec := env.doJSON(t, http.MethodPost, "/api/scrape/paths", map[string]any{}, "apikey", nil)
	if saveRec.Code != http.StatusBadRequest || !strings.Contains(saveRec.Body.String(), `"INVALID_REQUEST"`) {
		t.Fatalf("POST /api/scrape/paths 空参数应进入 SaveScrapePath 校验返回 400，实际 %d %s", saveRec.Code, saveRec.Body.String())
	}

	for _, suffix := range []string{"start", "stop", "toggle-cron"} {
		rec := env.doJSON(t, http.MethodPost, "/api/scrape/paths/"+suffix, map[string]any{"id": 0}, "apikey", nil)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"INVALID_REQUEST"`) {
			t.Fatalf("POST /api/scrape/paths/%s 应进入控制器 DTO 校验返回 400，实际 %d %s", suffix, rec.Code, rec.Body.String())
		}
	}

	deleteRec := env.doJSON(t, http.MethodDelete, "/api/scrape/paths/0", nil, "apikey", nil)
	if deleteRec.Code != http.StatusBadRequest || !strings.Contains(deleteRec.Body.String(), `"INVALID_REQUEST"`) {
		t.Fatalf("DELETE /api/scrape/paths/0 应进入 DeleteScrapePath 校验返回 400，实际 %d %s", deleteRec.Code, deleteRec.Body.String())
	}

	// 3. 保存、查询与清空刮削-同步目录关联在规范路由上正常工作。
	saveCanonical := env.doJSON(t, http.MethodPost, "/api/scrape/sync-paths", map[string]any{
		"scrape_path_id": id,
		"sync_path_ids":  []uint{env.syncPath.ID},
	}, "apikey", nil)
	if saveCanonical.Code != http.StatusOK {
		t.Fatalf("POST /api/scrape/sync-paths = %d %s", saveCanonical.Code, saveCanonical.Body.String())
	}
	getSyncPaths := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/scrape/sync-paths?scrape_path_id=%d", id), nil, "apikey", nil)
	if getSyncPaths.Code != http.StatusOK || !strings.Contains(getSyncPaths.Body.String(), fmt.Sprintf("[%d]", env.syncPath.ID)) {
		t.Fatalf("GET /api/scrape/sync-paths = %d %s", getSyncPaths.Code, getSyncPaths.Body.String())
	}
	clearCanonical := env.doJSON(t, http.MethodPost, "/api/scrape/sync-paths", map[string]any{
		"scrape_path_id": id,
		"sync_path_ids":  []uint{},
	}, "apikey", nil)
	if clearCanonical.Code != http.StatusOK {
		t.Fatalf("POST /api/scrape/sync-paths 清空失败 = %d %s", clearCanonical.Code, clearCanonical.Body.String())
	}
	afterClear := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/scrape/sync-paths?scrape_path_id=%d", id), nil, "apikey", nil)
	if afterClear.Code != http.StatusOK || !strings.Contains(afterClear.Body.String(), `"data":[]`) {
		t.Fatalf("清空后 GET /api/scrape/sync-paths = %d %s", afterClear.Code, afterClear.Body.String())
	}
}

func TestDashboardSummaryRouteRequiresAuthAndResponds(t *testing.T) {
	env := setupStage3BWiringEnv(t)

	if err := db.Db.AutoMigrate(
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
		t.Fatalf("迁移首页聚合路由测试表失败：%v", err)
	}

	unauth := env.doJSON(t, http.MethodGet, "/api/dashboard/summary", nil, "none", nil)
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/dashboard/summary 未鉴权返回 %d，期望 401", unauth.Code)
	}

	authed := env.doJSON(t, http.MethodGet, "/api/dashboard/summary", nil, "apikey", nil)
	if authed.Code != http.StatusOK || !strings.Contains(authed.Body.String(), `"accounts"`) || !strings.Contains(authed.Body.String(), `"onboarding"`) {
		t.Fatalf("GET /api/dashboard/summary 已鉴权返回异常：%d %s", authed.Code, authed.Body.String())
	}
}
