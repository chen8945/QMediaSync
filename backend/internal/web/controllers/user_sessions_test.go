package controllers

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"

	"github.com/gin-gonic/gin"
)

func setupUserSessionsRouter(t *testing.T) (*gin.Engine, *models.User, *models.UserSession, string, string) {
	t.Helper()

	gin.SetMode(gin.TestMode)
	oldJwtSecret := helpers.GlobalConfig.JwtSecret
	t.Cleanup(func() { helpers.GlobalConfig.JwtSecret = oldJwtSecret })
	helpers.GlobalConfig.JwtSecret = "test-secret"
	setupControllerTestDB(t, &models.User{}, &models.UserSession{})
	user := &models.User{Username: "admin", Password: "hashed"}
	if err := db.Db.Create(user).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	current, csrf, err := models.CreateUserSession(models.CreateUserSessionInput{UserID: user.ID, Username: user.Username, ExpiresAt: time.Now().Add(time.Hour).UnixMilli()})
	if err != nil {
		t.Fatalf("创建当前 session 失败: %v", err)
	}
	other, _, err := models.CreateUserSession(models.CreateUserSessionInput{UserID: user.ID, Username: user.Username, UserAgent: "other", IPAddress: "127.0.0.2", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()})
	if err != nil {
		t.Fatalf("创建其他 session 失败: %v", err)
	}

	r := gin.New()
	r.Use(JWTAuthMiddleware())
	r.GET("/sessions", ListUserSessions)
	r.DELETE("/sessions/:session_id", RevokeUserSessionAction)
	r.POST("/sessions/revoke-others", RevokeOtherUserSessionsAction)
	return r, user, current, other.SessionID, csrf
}

func TestListUserSessionsMarksCurrentSession(t *testing.T) {
	r, _, current, otherSessionID, csrf := setupUserSessionsRouter(t)
	if err := db.Db.Model(&models.UserSession{}).
		Where("session_id = ?", otherSessionID).
		Update("last_seen_at", time.Now().Add(time.Hour).UnixMilli()).Error; err != nil {
		t.Fatalf("设置其他会话最后活跃时间失败: %v", err)
	}
	tokenString := buildSessionCookieTokenForTest(t, current)
	req := httptest.NewRequest(http.MethodGet, "/sessions", nil)
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: tokenString})
	req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrf})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP = %d, body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"current":true`) || !strings.Contains(body, `"current":false`) {
		t.Fatalf("响应应标记当前和其他 session: %s", body)
	}
	var response struct {
		Data []struct {
			SessionID string `json:"session_id"`
			Current   bool   `json:"current"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("解析会话列表响应失败: %v", err)
	}
	if len(response.Data) != 2 {
		t.Fatalf("会话数量 = %d，期望 2，body=%s", len(response.Data), body)
	}
	if !response.Data[0].Current || response.Data[0].SessionID != current.SessionID {
		t.Fatalf("第一项 = %#v，期望当前会话 %s", response.Data[0], current.SessionID)
	}
}

func TestRevokeOtherSession(t *testing.T) {
	r, user, current, otherSessionID, csrf := setupUserSessionsRouter(t)
	var logBuf bytes.Buffer
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })
	tokenString := buildSessionCookieTokenForTest(t, current)
	req := httptest.NewRequest(http.MethodDelete, "/sessions/"+otherSessionID, nil)
	req.Host = "localhost:12333"
	req.Header.Set("Origin", "http://localhost:12333")
	req.Header.Set(csrfHeaderName, csrf)
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: tokenString})
	req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrf})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP = %d, body=%s", w.Code, w.Body.String())
	}
	sessions, err := models.ListActiveUserSessions(user.ID, current.SessionID, time.Now().UnixMilli())
	if err != nil {
		t.Fatalf("查询 session 失败: %v", err)
	}
	if len(sessions) != 1 || sessions[0].SessionID != current.SessionID {
		t.Fatalf("应只剩当前 session: %#v", sessions)
	}
	auditLog := logBuf.String()
	if !strings.Contains(auditLog, "[INFO]") || !strings.Contains(auditLog, "username=admin") {
		t.Fatalf("expected INFO security audit log, got: %s", auditLog)
	}
	if strings.Contains(auditLog, tokenString) || strings.Contains(auditLog, csrf) || strings.Contains(auditLog, otherSessionID) {
		t.Fatalf("audit log must not expose session tokens: %s", auditLog)
	}
}
