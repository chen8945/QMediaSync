package controllers

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

type credentialSessionListItem struct {
	SessionID string `json:"session_id"`
	Current   bool   `json:"current"`
}

type credentialChangeFixture struct {
	router      *gin.Engine
	user        *models.User
	current     *models.UserSession
	other       *models.UserSession
	expired     *models.UserSession
	currentCSRF string
	otherCSRF   string
}

func setupCredentialChangeRouter(t *testing.T) *credentialChangeFixture {
	t.Helper()

	gin.SetMode(gin.TestMode)
	oldGlobalConfig := helpers.GlobalConfig
	helpers.GlobalConfig = helpers.Config{JwtSecret: "test-secret"}
	t.Cleanup(func() { helpers.GlobalConfig = oldGlobalConfig })
	oldLimiter := defaultLoginRateLimiter
	defaultLoginRateLimiter = NewLoginRateLimiter(loginFailureLimit, loginFailureWindow, loginLockDuration)
	t.Cleanup(func() { defaultLoginRateLimiter = oldLimiter })
	helpers.ResetTOTPReplayCacheForTest()
	t.Cleanup(helpers.ResetTOTPReplayCacheForTest)
	setupConcurrentControllerTestDB(t, &models.User{}, &models.UserSession{}, &models.ApiKey{})

	passwordHash, err := models.HashUserPassword("old-password")
	if err != nil {
		t.Fatalf("生成测试密码哈希失败: %v", err)
	}
	user := &models.User{Username: "admin", Password: passwordHash}
	if err := db.Db.Create(user).Error; err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	current, csrfToken, err := models.CreateUserSession(models.CreateUserSessionInput{
		UserID:    user.ID,
		Username:  user.Username,
		UserAgent: "current-device",
		IPAddress: "127.0.0.1",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	})
	if err != nil {
		t.Fatalf("创建当前会话失败: %v", err)
	}
	other, otherCSRFToken, err := models.CreateUserSession(models.CreateUserSessionInput{
		UserID:    user.ID,
		Username:  user.Username,
		UserAgent: "other-device",
		IPAddress: "127.0.0.2",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	})
	if err != nil {
		t.Fatalf("创建其他会话失败: %v", err)
	}
	expired, _, err := models.CreateUserSession(models.CreateUserSessionInput{
		UserID:    user.ID,
		Username:  user.Username,
		UserAgent: "expired-device",
		IPAddress: "127.0.0.3",
		ExpiresAt: time.Now().Add(-time.Hour).UnixMilli(),
	})
	if err != nil {
		t.Fatalf("创建过期会话失败: %v", err)
	}

	r := gin.New()
	r.POST("/login", LoginAction)
	r.Use(JWTAuthMiddleware())
	r.POST("/user/change", ChangePassword)
	r.GET("/user/sessions", ListUserSessions)
	return &credentialChangeFixture{
		router:      r,
		user:        user,
		current:     current,
		other:       other,
		expired:     expired,
		currentCSRF: csrfToken,
		otherCSRF:   otherCSRFToken,
	}
}

func newCredentialChangeRequest(t *testing.T, current *models.UserSession, csrfToken, username, newPassword string) *http.Request {
	t.Helper()
	return newCredentialChangeRequestWithAuth(t, current, csrfToken, username, "old-password", newPassword, "")
}

func newCredentialChangeRequestWithAuth(t *testing.T, current *models.UserSession, csrfToken, username, currentPassword, newPassword, totpCode string) *http.Request {
	t.Helper()

	payload := map[string]string{
		"username":         username,
		"current_password": currentPassword,
		"new_password":     newPassword,
	}
	if totpCode != "" {
		payload["totp_code"] = totpCode
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("编码修改凭据请求失败: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/user/change", bytes.NewReader(body))
	req.Host = "localhost:12333"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost:12333")
	req.Header.Set(csrfHeaderName, csrfToken)
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: buildSessionCookieTokenForTest(t, current)})
	req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrfToken})
	return req
}

func TestChangeCredentials_RevokesAllPreviousSessions(t *testing.T) {
	tests := []struct {
		name         string
		username     string
		newPassword  string
		oldLoginName string
		oldLoginPass string
		newLoginName string
		newLoginPass string
	}{
		{
			name:         "仅修改密码",
			username:     "admin",
			newPassword:  "new-password",
			oldLoginName: "admin",
			oldLoginPass: "old-password",
			newLoginName: "admin",
			newLoginPass: "new-password",
		},
		{
			name:         "仅修改用户名",
			username:     "newadmin",
			oldLoginName: "admin",
			oldLoginPass: "old-password",
			newLoginName: "newadmin",
			newLoginPass: "old-password",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := setupCredentialChangeRouter(t)
			oldSessionTokens := map[string]string{
				fixture.current.SessionID: buildSessionCookieTokenForTest(t, fixture.current),
				fixture.other.SessionID:   buildSessionCookieTokenForTest(t, fixture.other),
			}

			changeResponse := httptest.NewRecorder()
			fixture.router.ServeHTTP(changeResponse, newCredentialChangeRequest(t, fixture.current, fixture.currentCSRF, tt.username, tt.newPassword))

			if changeResponse.Code != http.StatusOK {
				t.Fatalf("修改凭据 HTTP = %d，body=%s", changeResponse.Code, changeResponse.Body.String())
			}
			var changed httpapi.APIResponse[bool]
			if err := json.Unmarshal(changeResponse.Body.Bytes(), &changed); err != nil {
				t.Fatalf("解析修改凭据响应失败: %v", err)
			}
			if changed.Status != http.StatusOK || !changed.Data {
				t.Fatalf("修改凭据响应 = %+v，期望成功", changed)
			}
			if !hasClearedSessionCookies(changeResponse.Result().Cookies()) {
				t.Fatalf("修改凭据成功后应清除认证 Cookie: %#v", changeResponse.Result().Cookies())
			}
			if _, err := models.CheckLogin(tt.oldLoginName, tt.oldLoginPass); err == nil {
				t.Fatal("旧凭据不应仍可登录")
			}
			if _, err := models.CheckLogin(tt.newLoginName, tt.newLoginPass); err != nil {
				t.Fatalf("新凭据应可登录: %v", err)
			}

			for sessionID, token := range oldSessionTokens {
				oldSessionRequest := httptest.NewRequest(http.MethodGet, "/user/sessions", nil)
				oldSessionRequest.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
				oldSessionResponse := httptest.NewRecorder()
				fixture.router.ServeHTTP(oldSessionResponse, oldSessionRequest)
				if oldSessionResponse.Code != http.StatusUnauthorized {
					t.Fatalf("旧会话 %s 请求受保护接口 HTTP = %d，期望 %d，body=%s", sessionID, oldSessionResponse.Code, http.StatusUnauthorized, oldSessionResponse.Body.String())
				}
			}

			loginRequest := newLoginRequest(t, tt.newLoginName, tt.newLoginPass)
			loginResponse := httptest.NewRecorder()
			fixture.router.ServeHTTP(loginResponse, loginRequest)
			if loginResponse.Code != http.StatusOK {
				t.Fatalf("重新登录 HTTP = %d，body=%s", loginResponse.Code, loginResponse.Body.String())
			}
			authCookie := findCookieValue(loginResponse.Result().Cookies(), authCookieName)
			if authCookie == "" {
				t.Fatalf("重新登录未返回 %s Cookie: %#v", authCookieName, loginResponse.Result().Cookies())
			}

			listRequest := httptest.NewRequest(http.MethodGet, "/user/sessions", nil)
			listRequest.AddCookie(&http.Cookie{Name: authCookieName, Value: authCookie})
			listResponse := httptest.NewRecorder()
			fixture.router.ServeHTTP(listResponse, listRequest)
			if listResponse.Code != http.StatusOK {
				t.Fatalf("查询登录设备 HTTP = %d，body=%s", listResponse.Code, listResponse.Body.String())
			}
			var sessions httpapi.APIResponse[[]credentialSessionListItem]
			if err := json.Unmarshal(listResponse.Body.Bytes(), &sessions); err != nil {
				t.Fatalf("解析登录设备响应失败: %v", err)
			}
			if sessions.Status != http.StatusOK || len(sessions.Data) != 1 || !sessions.Data[0].Current {
				t.Fatalf("重新登录后的登录设备 = %+v，期望仅有当前设备", sessions)
			}

			active, err := models.ListActiveUserSessions(fixture.user.ID, sessions.Data[0].SessionID, time.Now().UnixMilli())
			if err != nil {
				t.Fatalf("查询活动会话失败: %v", err)
			}
			if len(active) != 1 || active[0].SessionID != sessions.Data[0].SessionID {
				t.Fatalf("活动会话 = %#v，期望仅保留重新登录会话 %s", active, sessions.Data[0].SessionID)
			}
			var allSessions []models.UserSession
			if err := db.Db.Where("user_id = ?", fixture.user.ID).Find(&allSessions).Error; err != nil {
				t.Fatalf("查询全部会话失败: %v", err)
			}
			if len(allSessions) != 4 {
				t.Fatalf("全部会话数量 = %d，期望 4", len(allSessions))
			}
			for _, session := range allSessions {
				if session.SessionID == sessions.Data[0].SessionID {
					continue
				}
				if session.RevokedAt == 0 || session.RevokeReason != "credential_changed" {
					t.Fatalf("旧会话未按凭据变更撤销: %#v", session)
				}
			}
			var expiredSession models.UserSession
			if err := db.Db.First(&expiredSession, fixture.expired.ID).Error; err != nil {
				t.Fatalf("读取过期会话失败: %v", err)
			}
			if expiredSession.RevokedAt == 0 || expiredSession.RevokeReason != "credential_changed" {
				t.Fatalf("过期旧会话未按凭据变更撤销: %#v", expiredSession)
			}
		})
	}
}

func TestChangeCredentialsRejectsUnchangedCredentials(t *testing.T) {
	tests := []struct {
		name        string
		username    string
		newPassword string
	}{
		{
			name:        "新密码与当前密码相同",
			username:    "admin",
			newPassword: "old-password",
		},
		{
			name:     "用户名和密码均未变化",
			username: "admin",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := setupCredentialChangeRouter(t)

			response := httptest.NewRecorder()
			fixture.router.ServeHTTP(response, newCredentialChangeRequest(t, fixture.current, fixture.currentCSRF, tt.username, tt.newPassword))

			if response.Code != http.StatusConflict {
				t.Fatalf("修改凭据 HTTP = %d，body=%s", response.Code, response.Body.String())
			}
			var changed httpapi.APIResponse[json.RawMessage]
			if err := json.Unmarshal(response.Body.Bytes(), &changed); err != nil {
				t.Fatalf("解析修改凭据响应失败: %v", err)
			}
			if changed.Status != response.Code || changed.ErrorCode != "CREDENTIALS_UNCHANGED" || string(changed.Data) != "null" {
				t.Fatalf("修改未变化凭据响应 = %+v，期望状态冲突", changed)
			}
			if hasClearedSessionCookies(response.Result().Cookies()) {
				t.Fatalf("拒绝未变化凭据时不应清除 Cookie: %#v", response.Result().Cookies())
			}
			if _, err := models.CheckLogin("admin", "old-password"); err != nil {
				t.Fatalf("拒绝未变化凭据后原密码应仍可登录: %v", err)
			}
			if _, err := models.GetActiveUserSession(fixture.current.SessionID, time.Now().UnixMilli()); err != nil {
				t.Fatalf("拒绝未变化凭据后当前会话应保持有效: %v", err)
			}
			if _, err := models.GetActiveUserSession(fixture.other.SessionID, time.Now().UnixMilli()); err != nil {
				t.Fatalf("拒绝未变化凭据后其他会话应保持有效: %v", err)
			}
		})
	}
}

func TestChangeCredentials_RollsBackWhenSessionRevocationFails(t *testing.T) {
	fixture := setupCredentialChangeRouter(t)
	const callbackName = "test:fail_credential_session_revocation"
	if err := db.Db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == (models.UserSession{}).TableName() {
			tx.AddError(errors.New("simulate session revocation failure"))
		}
	}); err != nil {
		t.Fatalf("注册测试回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Db.Callback().Update().Remove(callbackName); err != nil {
			t.Fatalf("移除测试回调失败: %v", err)
		}
	})

	changeResponse := httptest.NewRecorder()
	fixture.router.ServeHTTP(changeResponse, newCredentialChangeRequest(t, fixture.current, fixture.currentCSRF, "admin", "new-password"))

	var changed httpapi.APIResponse[json.RawMessage]
	if err := json.Unmarshal(changeResponse.Body.Bytes(), &changed); err != nil {
		t.Fatalf("解析修改凭据响应失败: %v", err)
	}
	if changeResponse.Code != http.StatusInternalServerError || changed.Status != changeResponse.Code || changed.ErrorCode != "INTERNAL_ERROR" || string(changed.Data) != "null" {
		t.Fatalf("会话撤销失败时修改凭据响应 = %+v，期望失败", changed)
	}
	if strings.Contains(changeResponse.Body.String(), "simulate session revocation failure") {
		t.Fatalf("响应不应暴露数据库错误: %s", changeResponse.Body.String())
	}
	if _, err := models.CheckLogin("admin", "old-password"); err != nil {
		t.Fatalf("事务回滚后旧密码应可登录: %v", err)
	}
	if _, err := models.CheckLogin("admin", "new-password"); err == nil {
		t.Fatal("事务回滚后新密码不应可登录")
	}
	if _, err := models.GetActiveUserSession(fixture.current.SessionID, time.Now().UnixMilli()); err != nil {
		t.Fatalf("事务回滚后原会话应保持有效: %v", err)
	}
	if _, err := models.GetActiveUserSession(fixture.other.SessionID, time.Now().UnixMilli()); err != nil {
		t.Fatalf("事务回滚后其他活动会话应保持有效: %v", err)
	}
	var expiredSession models.UserSession
	if err := db.Db.First(&expiredSession, fixture.expired.ID).Error; err != nil {
		t.Fatalf("读取事务回滚后的过期会话失败: %v", err)
	}
	if expiredSession.RevokedAt != 0 || expiredSession.RevokeReason != "" {
		t.Fatalf("事务回滚后过期会话不应被撤销: %#v", expiredSession)
	}
	if hasClearedSessionCookies(changeResponse.Result().Cookies()) {
		t.Fatalf("事务失败不应清除 Cookie: %#v", changeResponse.Result().Cookies())
	}
	if fixture.user.Username != "admin" {
		t.Fatalf("测试用户用户名 = %q，期望 admin", fixture.user.Username)
	}
}

func TestChangeCredentialsRejectsSessionRevokedWhileWaitingForLock(t *testing.T) {
	fixture := setupCredentialChangeRouter(t)

	const updateCallbackName = "test:block_first_credential_update"
	firstUpdateStarted := make(chan struct{})
	releaseFirstUpdate := make(chan struct{})
	var updateOnce sync.Once
	if err := db.Db.Callback().Update().Before("gorm:update").Register(updateCallbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == (models.User{}).TableName() {
			updateOnce.Do(func() {
				close(firstUpdateStarted)
				<-releaseFirstUpdate
			})
		}
	}); err != nil {
		t.Fatalf("注册用户更新阻塞回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Db.Callback().Update().Remove(updateCallbackName); err != nil {
			t.Fatalf("移除用户更新阻塞回调失败: %v", err)
		}
	})

	const queryCallbackName = "test:observe_second_session_authentication"
	secondSessionAuthenticated := make(chan struct{})
	var queryOnce sync.Once
	if err := db.Db.Callback().Query().Before("gorm:query").Register(queryCallbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == (models.UserSession{}).TableName() {
			queryOnce.Do(func() {
				close(secondSessionAuthenticated)
			})
		}
	}); err != nil {
		t.Fatalf("注册会话查询观察回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Db.Callback().Query().Remove(queryCallbackName); err != nil {
			t.Fatalf("移除会话查询观察回调失败: %v", err)
		}
	})

	firstResponse := httptest.NewRecorder()
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		fixture.router.ServeHTTP(firstResponse, newCredentialChangeRequest(t, fixture.current, fixture.currentCSRF, "admin", "new-password"))
	}()
	waitForCredentialTestSignal(t, "首个凭据更新进入事务", firstUpdateStarted)

	secondResponse := httptest.NewRecorder()
	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		fixture.router.ServeHTTP(secondResponse, newCredentialChangeRequest(t, fixture.other, fixture.otherCSRF, "admin", "another-password"))
	}()
	waitForCredentialTestSignal(t, "第二个会话完成中间件鉴权", secondSessionAuthenticated)
	close(releaseFirstUpdate)
	waitForCredentialTestSignal(t, "首个凭据更新结束", firstDone)
	waitForCredentialTestSignal(t, "第二个凭据更新结束", secondDone)

	if firstResponse.Code != http.StatusOK {
		t.Fatalf("首个凭据更新 HTTP = %d，body=%s", firstResponse.Code, firstResponse.Body.String())
	}
	if secondResponse.Code != http.StatusUnauthorized {
		t.Fatalf("已撤销会话的并发凭据更新 HTTP = %d，期望 %d，body=%s", secondResponse.Code, http.StatusUnauthorized, secondResponse.Body.String())
	}
	if _, err := models.CheckLogin(fixture.user.Username, "new-password"); err != nil {
		t.Fatalf("首个凭据更新后的密码应可登录: %v", err)
	}
}

func TestChangeCredentialsRevokesConcurrentOldPasswordLogin(t *testing.T) {
	fixture := setupCredentialChangeRouter(t)

	const createCallbackName = "test:block_old_password_login_session_creation"
	loginSessionCreationStarted := make(chan struct{})
	releaseLoginSessionCreation := make(chan struct{})
	var createOnce sync.Once
	if err := db.Db.Callback().Create().Before("gorm:create").Register(createCallbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == (models.UserSession{}).TableName() {
			createOnce.Do(func() {
				close(loginSessionCreationStarted)
				<-releaseLoginSessionCreation
			})
		}
	}); err != nil {
		t.Fatalf("注册登录会话创建阻塞回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Db.Callback().Create().Remove(createCallbackName); err != nil {
			t.Fatalf("移除登录会话创建阻塞回调失败: %v", err)
		}
	})

	loginResponse := httptest.NewRecorder()
	loginDone := make(chan struct{})
	loginRequest := newLoginRequest(t, "admin", "old-password")
	go func() {
		defer close(loginDone)
		fixture.router.ServeHTTP(loginResponse, loginRequest)
	}()
	waitForCredentialTestSignal(t, "旧密码登录开始创建会话", loginSessionCreationStarted)

	const queryCallbackName = "test:observe_credential_change_authentication"
	credentialChangeAuthenticated := make(chan struct{})
	var queryOnce sync.Once
	if err := db.Db.Callback().Query().Before("gorm:query").Register(queryCallbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == (models.UserSession{}).TableName() {
			queryOnce.Do(func() {
				close(credentialChangeAuthenticated)
			})
		}
	}); err != nil {
		t.Fatalf("注册凭据修改鉴权观察回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Db.Callback().Query().Remove(queryCallbackName); err != nil {
			t.Fatalf("移除凭据修改鉴权观察回调失败: %v", err)
		}
	})

	changeResponse := httptest.NewRecorder()
	changeDone := make(chan struct{})
	changeRequest := newCredentialChangeRequest(t, fixture.current, fixture.currentCSRF, "admin", "new-password")
	go func() {
		defer close(changeDone)
		fixture.router.ServeHTTP(changeResponse, changeRequest)
	}()
	waitForCredentialTestSignal(t, "凭据修改完成中间件鉴权", credentialChangeAuthenticated)
	close(releaseLoginSessionCreation)
	waitForCredentialTestSignal(t, "旧密码登录结束", loginDone)
	waitForCredentialTestSignal(t, "凭据修改结束", changeDone)

	if loginResponse.Code != http.StatusOK {
		t.Fatalf("旧密码并发登录 HTTP = %d，body=%s", loginResponse.Code, loginResponse.Body.String())
	}
	if changeResponse.Code != http.StatusOK {
		t.Fatalf("凭据修改 HTTP = %d，body=%s", changeResponse.Code, changeResponse.Body.String())
	}
	authCookie := findCookieValue(loginResponse.Result().Cookies(), authCookieName)
	if authCookie == "" {
		t.Fatalf("旧密码并发登录未返回 %s Cookie: %#v", authCookieName, loginResponse.Result().Cookies())
	}

	oldLoginRequest := httptest.NewRequest(http.MethodGet, "/user/sessions", nil)
	oldLoginRequest.AddCookie(&http.Cookie{Name: authCookieName, Value: authCookie})
	oldLoginResponse := httptest.NewRecorder()
	fixture.router.ServeHTTP(oldLoginResponse, oldLoginRequest)
	if oldLoginResponse.Code != http.StatusUnauthorized {
		t.Fatalf("旧密码并发登录产生的会话 HTTP = %d，期望 %d，body=%s", oldLoginResponse.Code, http.StatusUnauthorized, oldLoginResponse.Body.String())
	}
	active, err := models.ListActiveUserSessions(fixture.user.ID, "", time.Now().UnixMilli())
	if err != nil {
		t.Fatalf("查询活动会话失败: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("凭据修改后不应保留旧密码并发登录的活动会话: %#v", active)
	}
}

func TestLoginActionRejectsWhenCredentialsChangeBeforeLock(t *testing.T) {
	fixture := setupCredentialChangeRouter(t)

	// 在 GetUserByUsername（锁外快照）之后且 LoginAction 进入 GetUserById（锁内重查）前修改凭据，
	// 验证 unlocked bcrypt 期间被修改密码的旧登录会被拒绝且不创建会话。
	const queryHook = "test:change_credentials_during_login_bcrypt"
	var hookOnce sync.Once
	userQueries := 0
	if err := db.Db.Callback().Query().After("gorm:query").Register(queryHook, func(tx *gorm.DB) {
		if tx.Statement.Table == (models.User{}).TableName() {
			userQueries++
			if userQueries == 1 {
				hookOnce.Do(func() {
					changeResp := httptest.NewRecorder()
					fixture.router.ServeHTTP(changeResp, newCredentialChangeRequest(t, fixture.current, fixture.currentCSRF, "admin", "changed-during-bcrypt"))
					if changeResp.Code != http.StatusOK {
						t.Errorf("并发修改凭据失败: HTTP=%d body=%s", changeResp.Code, changeResp.Body.String())
					}
				})
			}
		}
	}); err != nil {
		t.Fatalf("注册测试钩子失败: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Db.Callback().Query().Remove(queryHook)
	})

	loginResponse := httptest.NewRecorder()
	fixture.router.ServeHTTP(loginResponse, newLoginRequest(t, "admin", "old-password"))
	if loginResponse.Code != http.StatusUnauthorized {
		t.Fatalf("锁外 bcrypt 期间凭据已变更时应拒绝登录，实际 HTTP=%d body=%s", loginResponse.Code, loginResponse.Body.String())
	}
	active, err := models.ListActiveUserSessions(fixture.user.ID, "", time.Now().UnixMilli())
	if err != nil {
		t.Fatalf("查询活动会话失败: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("被拒绝的旧密码登录不应创建活动会话：%#v", active)
	}
}

func TestChangeCredentialsKeepsAPIKeyUsable(t *testing.T) {
	fixture := setupCredentialChangeRouter(t)
	_, rawAPIKey, err := models.CreateAPIKey(fixture.user.ID, "automation")
	if err != nil {
		t.Fatalf("创建 API Key 失败: %v", err)
	}

	changeResponse := httptest.NewRecorder()
	fixture.router.ServeHTTP(changeResponse, newCredentialChangeRequest(t, fixture.current, fixture.currentCSRF, "admin", "new-password"))
	if changeResponse.Code != http.StatusOK {
		t.Fatalf("修改凭据 HTTP = %d，body=%s", changeResponse.Code, changeResponse.Body.String())
	}

	request := httptest.NewRequest(http.MethodGet, "/user/sessions", nil)
	request.Header.Set(apiKeyHeaderName, rawAPIKey)
	response := httptest.NewRecorder()
	fixture.router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("凭据修改后的 API Key 请求 HTTP = %d，body=%s", response.Code, response.Body.String())
	}
	var sessions httpapi.APIResponse[[]credentialSessionListItem]
	if err := json.Unmarshal(response.Body.Bytes(), &sessions); err != nil {
		t.Fatalf("解析 API Key 会话列表响应失败: %v", err)
	}
	if sessions.Status != http.StatusOK || len(sessions.Data) != 0 {
		t.Fatalf("API Key 会话列表 = %+v，期望不显示已撤销浏览器会话", sessions)
	}
}

func TestChangeCredentialsRequiresCurrentPasswordAndValidTOTPWhen2FAEnabled(t *testing.T) {
	oldConfigDir := helpers.ConfigDir
	helpers.ConfigDir = t.TempDir()
	t.Cleanup(func() { helpers.ConfigDir = oldConfigDir })

	t.Run("缺失或错误当前密码均拒绝且保留会话", func(t *testing.T) {
		fixture := setupCredentialChangeRouter(t)

		missingResp := httptest.NewRecorder()
		fixture.router.ServeHTTP(missingResp, newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "", "new-password1", ""))
		var missingBody httpapi.APIResponse[any]
		if err := json.Unmarshal(missingResp.Body.Bytes(), &missingBody); err != nil {
			t.Fatal(err)
		}
		if missingResp.Code != http.StatusBadRequest || missingBody.ErrorCode != "INVALID_REQUEST" || len(missingBody.FieldErrors) != 1 || missingBody.FieldErrors[0].Field != "current_password" {
			t.Fatalf("缺失当前密码响应异常：HTTP=%d body=%s", missingResp.Code, missingResp.Body.String())
		}

		wrongResp := httptest.NewRecorder()
		fixture.router.ServeHTTP(wrongResp, newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "wrong-password", "new-password1", ""))
		var wrongBody httpapi.APIResponse[any]
		if err := json.Unmarshal(wrongResp.Body.Bytes(), &wrongBody); err != nil {
			t.Fatal(err)
		}
		if wrongResp.Code != http.StatusBadRequest || wrongBody.ErrorCode != "CURRENT_PASSWORD_INVALID" {
			t.Fatalf("错误当前密码响应异常：HTTP=%d body=%s", wrongResp.Code, wrongResp.Body.String())
		}
		if _, err := models.CheckLogin("admin", "old-password"); err != nil {
			t.Fatalf("错误当前密码后原密码应仍可登录: %v", err)
		}
		if _, err := models.GetActiveUserSession(fixture.current.SessionID, time.Now().UnixMilli()); err != nil {
			t.Fatalf("错误当前密码后会话应保持有效: %v", err)
		}
	})

	t.Run("开启两步验证后修改凭据必须提供有效验证码", func(t *testing.T) {
		fixture := setupCredentialChangeRouter(t)
		secret := "JBSWY3DPEHPK3PXP"
		encrypted, err := helpers.EncryptLocalSecret(secret)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(fixture.user).Updates(map[string]any{
			"two_factor_enabled": true,
			"two_factor_secret":  encrypted,
		}).Error; err != nil {
			t.Fatal(err)
		}

		// 缺少 TOTP 码
		missingTOTP := httptest.NewRecorder()
		fixture.router.ServeHTTP(missingTOTP, newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "old-password", "new-password1", ""))
		var missingResp httpapi.APIResponse[any]
		if err := json.Unmarshal(missingTOTP.Body.Bytes(), &missingResp); err != nil {
			t.Fatal(err)
		}
		if missingTOTP.Code != http.StatusBadRequest || missingResp.ErrorCode != "TWO_FACTOR_CODE_REQUIRED" || len(missingResp.FieldErrors) != 1 || missingResp.FieldErrors[0].Field != "totp_code" {
			t.Fatalf("缺失两步验证码响应异常：HTTP=%d body=%s", missingTOTP.Code, missingTOTP.Body.String())
		}

		// 错误 TOTP 码
		validCodes := map[string]bool{}
		for offset := -60; offset <= 60; offset += 30 {
			code, err := helpers.GenerateTOTPCodeForTest(secret, time.Now().Add(time.Duration(offset)*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			validCodes[code] = true
		}
		invalidCode := "000000"
		for i := range 20 {
			candidate := "00000" + string(rune('0'+(i%10)))
			if !validCodes[candidate] {
				invalidCode = candidate
				break
			}
		}
		badTOTP := httptest.NewRecorder()
		fixture.router.ServeHTTP(badTOTP, newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "old-password", "new-password1", invalidCode))
		var badResp httpapi.APIResponse[any]
		if err := json.Unmarshal(badTOTP.Body.Bytes(), &badResp); err != nil {
			t.Fatal(err)
		}
		if badTOTP.Code != http.StatusBadRequest || badResp.ErrorCode != "TWO_FACTOR_CODE_INVALID" {
			t.Fatalf("错误两步验证码响应异常：HTTP=%d body=%s", badTOTP.Code, badTOTP.Body.String())
		}

		// 有效当前密码 + 有效 TOTP 码成功修改并撤销会话
		validCode, err := helpers.GenerateTOTPCodeForTest(secret, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		okW := httptest.NewRecorder()
		fixture.router.ServeHTTP(okW, newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "old-password", "new-password1", validCode))
		if okW.Code != http.StatusOK {
			t.Fatalf("有效当前密码与验证码修改失败：HTTP=%d body=%s", okW.Code, okW.Body.String())
		}
		if _, err := models.CheckLogin("admin", "new-password1"); err != nil {
			t.Fatalf("修改后的新密码应可登录: %v", err)
		}
	})
}

func TestChangeCredentialsRateLimitsBruteForceAttempts(t *testing.T) {
	fixture := setupCredentialChangeRouter(t)
	defaultLoginRateLimiter = NewLoginRateLimiter(3, 15*time.Minute, 15*time.Minute)

	// 即使客户端在非受信任公网地址下伪造变化的 X-Forwarded-For，仍应按真实对端 IP 触发限流。
	for i := range 3 {
		req := newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "wrong-password", "new-password1", "")
		req.RemoteAddr = "198.51.100.77:54321"
		req.Header.Set("X-Forwarded-For", "203.0.113."+string(rune('1'+i)))
		w := httptest.NewRecorder()
		fixture.router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("第 %d 次错误当前密码应返回 400，实际 HTTP=%d body=%s", i+1, w.Code, w.Body.String())
		}
	}

	lockedReq := newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "old-password", "new-password1", "")
	lockedReq.RemoteAddr = "198.51.100.77:54321"
	lockedReq.Header.Set("X-Forwarded-For", "203.0.113.99")
	lockedW := httptest.NewRecorder()
	fixture.router.ServeHTTP(lockedW, lockedReq)
	var resp httpapi.APIResponse[any]
	if err := json.Unmarshal(lockedW.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if lockedW.Code != http.StatusTooManyRequests || resp.ErrorCode != "RATE_LIMITED" || lockedW.Header().Get("Retry-After") == "" {
		t.Fatalf("达到失败阈值后应返回 429 RATE_LIMITED，实际 HTTP=%d body=%s", lockedW.Code, lockedW.Body.String())
	}
}

func TestChangeCredentialsConcurrentWithLoginRaceSafe(t *testing.T) {
	fixture := setupCredentialChangeRouter(t)
	defaultLoginRateLimiter = NewLoginRateLimiter(100, 15*time.Minute, 15*time.Minute)

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			w := httptest.NewRecorder()
			fixture.router.ServeHTTP(w, newLoginRequest(t, "admin", "old-password"))
			if w.Code != http.StatusOK && w.Code != http.StatusUnauthorized {
				t.Errorf("并发登录返回意外状态：HTTP=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
	changeW := httptest.NewRecorder()
	wg.Go(func() {
		fixture.router.ServeHTTP(changeW, newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "old-password", "new-password1", ""))
	})
	wg.Wait()

	if changeW.Code != http.StatusOK {
		t.Fatalf("并发登录期间修改密码失败：HTTP=%d body=%s", changeW.Code, changeW.Body.String())
	}
	if _, err := models.CheckLogin("admin", "new-password1"); err != nil {
		t.Fatalf("最终新密码应可登录: %v", err)
	}
}

func TestChangeCredentialsTOTPRateLimitAndUnchangedPasswordCheckOrder(t *testing.T) {
	oldConfigDir := helpers.ConfigDir
	helpers.ConfigDir = t.TempDir()
	t.Cleanup(func() { helpers.ConfigDir = oldConfigDir })

	const secret = "JBSWY3DPEHPK3PXP"

	t.Run("开启2FA且新旧密码相同时先校验TOTP再返回409 CREDENTIALS_UNCHANGED", func(t *testing.T) {
		fixture := setupCredentialChangeRouter(t)
		defaultLoginRateLimiter = NewLoginRateLimiter(10, 15*time.Minute, 15*time.Minute)
		encrypted, err := helpers.EncryptLocalSecret(secret)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(fixture.user).Updates(map[string]any{
			"two_factor_enabled": true,
			"two_factor_secret":  encrypted,
		}).Error; err != nil {
			t.Fatal(err)
		}

		// 缺失 TOTP 时应先返回 400 TWO_FACTOR_CODE_REQUIRED，而不是直接返回 409 CREDENTIALS_UNCHANGED。
		missingW := httptest.NewRecorder()
		fixture.router.ServeHTTP(missingW, newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "old-password", "old-password", ""))
		var missingResp httpapi.APIResponse[any]
		if err := json.Unmarshal(missingW.Body.Bytes(), &missingResp); err != nil {
			t.Fatal(err)
		}
		if missingW.Code != http.StatusBadRequest || missingResp.ErrorCode != "TWO_FACTOR_CODE_REQUIRED" {
			t.Fatalf("开启 2FA 缺失验证码且新旧密码相同时应先报 400 TWO_FACTOR_CODE_REQUIRED，实际 HTTP=%d body=%s", missingW.Code, missingW.Body.String())
		}

		// 错误 TOTP 时应先返回 400 TWO_FACTOR_CODE_INVALID。
		invalidCode := findInvalidTOTPCodeForTest(t, secret)
		badTOTP := httptest.NewRecorder()
		fixture.router.ServeHTTP(badTOTP, newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "old-password", "old-password", invalidCode))
		var badResp httpapi.APIResponse[any]
		if err := json.Unmarshal(badTOTP.Body.Bytes(), &badResp); err != nil {
			t.Fatal(err)
		}
		if badTOTP.Code != http.StatusBadRequest || badResp.ErrorCode != "TWO_FACTOR_CODE_INVALID" {
			t.Fatalf("开启 2FA 错误验证码且新旧密码相同时应先报 400 TWO_FACTOR_CODE_INVALID，实际 HTTP=%d body=%s", badTOTP.Code, badTOTP.Body.String())
		}

		// 有效 TOTP 且 new_password == current_password 时应返回 409 CREDENTIALS_UNCHANGED（锁内零 bcrypt）。
		validCode, err := helpers.GenerateTOTPCodeForTest(secret, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		sameW := httptest.NewRecorder()
		fixture.router.ServeHTTP(sameW, newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "old-password", "old-password", validCode))
		var sameResp httpapi.APIResponse[any]
		if err := json.Unmarshal(sameW.Body.Bytes(), &sameResp); err != nil {
			t.Fatal(err)
		}
		if sameW.Code != http.StatusConflict || sameResp.ErrorCode != "CREDENTIALS_UNCHANGED" {
			t.Fatalf("有效 TOTP 且新旧密码相同时应返回 409 CREDENTIALS_UNCHANGED，实际 HTTP=%d body=%s", sameW.Code, sameW.Body.String())
		}
		if _, err := models.GetActiveUserSession(fixture.current.SessionID, time.Now().UnixMilli()); err != nil {
			t.Fatalf("409 拒绝后当前会话应保持有效: %v", err)
		}
	})

	t.Run("ChangePassword连续错误TOTP计入限流", func(t *testing.T) {
		fixture := setupCredentialChangeRouter(t)
		defaultLoginRateLimiter = NewLoginRateLimiter(2, 15*time.Minute, 15*time.Minute)
		encrypted, err := helpers.EncryptLocalSecret(secret)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(fixture.user).Updates(map[string]any{
			"two_factor_enabled": true,
			"two_factor_secret":  encrypted,
		}).Error; err != nil {
			t.Fatal(err)
		}
		invalidCode := findInvalidTOTPCodeForTest(t, secret)
		validCode, err := helpers.GenerateTOTPCodeForTest(secret, time.Now())
		if err != nil {
			t.Fatal(err)
		}

		for range 2 {
			w := httptest.NewRecorder()
			fixture.router.ServeHTTP(w, newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "old-password", "new-password1", invalidCode))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("错误 TOTP 修改凭据应返回 400，实际 HTTP=%d body=%s", w.Code, w.Body.String())
			}
		}

		lockedW := httptest.NewRecorder()
		fixture.router.ServeHTTP(lockedW, newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "old-password", "new-password1", validCode))
		var resp httpapi.APIResponse[any]
		if err := json.Unmarshal(lockedW.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if lockedW.Code != http.StatusTooManyRequests || resp.ErrorCode != "RATE_LIMITED" || lockedW.Header().Get("Retry-After") == "" {
			t.Fatalf("ChangePassword 连续错误 TOTP 后应触发 429 RATE_LIMITED，实际 HTTP=%d body=%s", lockedW.Code, lockedW.Body.String())
		}
	})
}

type lockCheckResponseWriter struct {
	*httptest.ResponseRecorder
	lockedDuringWrite bool
	checked           bool
}

func (w *lockCheckResponseWriter) Write(p []byte) (int, error) {
	if !w.checked {
		w.checked = true
		if credentialSessionMu.TryLock() {
			credentialSessionMu.Unlock()
		} else {
			w.lockedDuringWrite = true
		}
	}
	return w.ResponseRecorder.Write(p)
}

func TestLoginActionUpgradesLowCostPasswordAndWritesOutsideLock(t *testing.T) {
	fixture := setupCredentialChangeRouter(t)
	t.Cleanup(models.OverridePasswordBcryptCostForTest(models.UserPasswordBcryptCost))
	lowCostHash, err := bcrypt.GenerateFromPassword([]byte("old-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(fixture.user).Update("password_hash", string(lowCostHash)).Error; err != nil {
		t.Fatal(err)
	}

	writer := &lockCheckResponseWriter{ResponseRecorder: httptest.NewRecorder()}
	fixture.router.ServeHTTP(writer, newLoginRequest(t, "admin", "old-password"))

	if writer.Code != http.StatusOK {
		t.Fatalf("LoginAction failed: HTTP=%d body=%s", writer.Code, writer.Body.String())
	}
	if !writer.checked || writer.lockedDuringWrite {
		t.Fatalf("credentialSessionMu must be released before writing HTTP response (checked=%v locked=%v)", writer.checked, writer.lockedDuringWrite)
	}
	var stored models.User
	if err := db.Db.First(&stored, fixture.user.ID).Error; err != nil {
		t.Fatal(err)
	}
	cost, err := bcrypt.Cost([]byte(stored.Password))
	if err != nil || cost < models.UserPasswordBcryptCost {
		t.Fatalf("expected password hash cost >= %d, got %d (err=%v)", models.UserPasswordBcryptCost, cost, err)
	}
}

func TestChangePasswordRejectsNewPasswordExceeding72BytesAndLoginReturns401(t *testing.T) {
	for _, tc := range []struct {
		name     string
		password string
	}{
		{name: "73_ascii_bytes", password: strings.Repeat("a", 72) + "1"},
		{name: "76_utf8_bytes_cjk_plus_digit", password: strings.Repeat("密", 25) + "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := setupCredentialChangeRouter(t)

			w := httptest.NewRecorder()
			fixture.router.ServeHTTP(w, newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "old-password", tc.password, ""))
			var resp httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusBadRequest || resp.Status != http.StatusBadRequest || resp.ErrorCode != "INVALID_REQUEST" {
				t.Fatalf("超长新密码应返回 400 INVALID_REQUEST，实际 HTTP=%d body=%s", w.Code, w.Body.String())
			}
			if len(resp.FieldErrors) != 1 || resp.FieldErrors[0].Field != "new_password" {
				t.Fatalf("期望 field_errors 指向 new_password，实际 body=%s", w.Body.String())
			}

			// 登录接口保留 401 语义，不对超长错误密码返回 400 或 500。
			loginW := httptest.NewRecorder()
			fixture.router.ServeHTTP(loginW, newLoginRequest(t, "admin", tc.password))
			var loginResp httpapi.APIResponse[any]
			if err := json.Unmarshal(loginW.Body.Bytes(), &loginResp); err != nil {
				t.Fatal(err)
			}
			if loginW.Code != http.StatusUnauthorized || loginResp.Status != http.StatusUnauthorized {
				t.Fatalf("超长错误密码登录应返回 401，实际 HTTP=%d body=%s", loginW.Code, loginW.Body.String())
			}
		})
	}
}

func newLoginRequest(t *testing.T, username, password string) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]string{"username": username, "password": password})
	if err != nil {
		t.Fatalf("编码登录请求失败: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func findCookieValue(cookies []*http.Cookie, name string) string {
	for _, cookie := range cookies {
		if cookie.Name == name {
			return cookie.Value
		}
	}
	return ""
}

func waitForCredentialTestSignal(t *testing.T, name string, signal <-chan struct{}) {
	t.Helper()
	waitUntil := time.Now().Add(30 * time.Second)
	if deadline, ok := t.Deadline(); ok {
		testLimit := deadline.Add(-time.Second)
		if testLimit.Before(waitUntil) {
			waitUntil = testLimit
		}
	}
	waitDuration := time.Until(waitUntil)
	if waitDuration <= 0 {
		t.Fatalf("等待%s超时", name)
	}
	timer := time.NewTimer(waitDuration)
	defer timer.Stop()
	select {
	case <-signal:
	case <-timer.C:
		t.Fatalf("等待%s超时", name)
	}
}
