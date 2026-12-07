package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMainRouterRegistersDatabaseCleanupRoute(t *testing.T) {
	router := testMainRouter(t)

	// POST /api/database/cleanup 必须已注册并受 JWTAuthMiddleware 保护（无凭据返回 401，而非 404）。
	postRec := httptest.NewRecorder()
	postReq := httptest.NewRequest(http.MethodPost, "/api/database/cleanup", strings.NewReader(`{"clean_sessions_and_temp":true}`))
	postReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusUnauthorized {
		t.Fatalf("未认证 POST /api/database/cleanup 应返回 401，实际 HTTP=%d body=%s", postRec.Code, postRec.Body)
	}

	// GET /api/database/cleanup 应返回 405 METHOD_NOT_ALLOWED（验证路由已注册为 POST）。
	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/database/cleanup", nil))
	if getRec.Code != http.StatusMethodNotAllowed || getRec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET /api/database/cleanup 应返回 405 Allow=POST，实际 HTTP=%d Allow=%q body=%s", getRec.Code, getRec.Header().Get("Allow"), getRec.Body)
	}
}
