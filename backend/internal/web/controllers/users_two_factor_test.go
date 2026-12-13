package controllers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
)

func TestLoginFailuresDistinguishCredentialRejectionFromInternalError(t *testing.T) {
	oldConfigDir := helpers.ConfigDir
	helpers.ConfigDir = t.TempDir()
	t.Cleanup(func() { helpers.ConfigDir = oldConfigDir })
	secret := "JBSWY3DPEHPK3PXP"
	encrypted, err := helpers.EncryptLocalSecret(secret)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := models.HashUserPassword("password123")
	if err != nil {
		t.Fatal(err)
	}
	// 避免固定六位错误码偶然成为当前窗口的有效验证码。
	validCodes := map[string]bool{}
	for offset := -60; offset <= 60; offset += 30 {
		code, err := helpers.GenerateTOTPCodeForTest(secret, time.Now().Add(time.Duration(offset)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		validCodes[code] = true
	}
	invalidCode := ""
	for i := range 10 {
		code := fmt.Sprintf("%06d", i)
		if !validCodes[code] {
			invalidCode = code
			break
		}
	}
	cases := []struct {
		name        string
		username    string
		password    string
		totp        string
		twoFactor   bool
		failSession bool
	}{
		{name: "用户名不存在", username: "missing", password: "password123"},
		{name: "密码错误", username: "admin", password: "wrong123"},
		{name: "验证码缺失", username: "admin", password: "password123", twoFactor: true},
		{name: "验证码错误", username: "admin", password: "password123", totp: invalidCode, twoFactor: true},
		{name: "创建会话失败", username: "admin", password: "password123", failSession: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, user, _, _ := setupAuthSecurityTest(t)
			oldLimiter := defaultLoginRateLimiter
			defaultLoginRateLimiter = NewLoginRateLimiter(5, 15*time.Minute, 15*time.Minute)
			t.Cleanup(func() { defaultLoginRateLimiter = oldLimiter })
			if err := db.Db.Model(user).Updates(map[string]any{
				"password_hash": hash, "two_factor_enabled": tc.twoFactor, "two_factor_secret": encrypted,
			}).Error; err != nil {
				t.Fatal(err)
			}
			if tc.failSession {
				if err := db.Db.Migrator().DropTable(&models.UserSession{}); err != nil {
					t.Fatal(err)
				}
			}
			r := gin.New()
			r.POST("/api/login", LoginAction)
			payload, err := json.Marshal(map[string]string{"username": tc.username, "password": tc.password, "totp_code": tc.totp})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/login", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			var response httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			wantStatus, wantCode := http.StatusUnauthorized, "AUTHENTICATION_INVALID"
			if tc.failSession {
				wantStatus, wantCode = http.StatusInternalServerError, "INTERNAL_ERROR"
			}
			if w.Code != wantStatus || response.Status != w.Code || response.ErrorCode != wantCode || response.Data != nil || len(response.FieldErrors) != 0 || !strings.HasPrefix(response.Instance, "/request-errors/") {
				t.Fatalf("登录失败分类错误：HTTP=%d body=%s", w.Code, w.Body.String())
			}
			if !tc.failSession && (response.Message != "登录失败" || w.Header().Get("WWW-Authenticate") != `QMediaSyncSession realm="QMediaSync"`) {
				t.Fatalf("凭据拒绝暴露匹配细节或缺少 challenge：%s", w.Body.String())
			}
			if tc.failSession && (w.Header().Get("WWW-Authenticate") != "" || strings.Contains(w.Body.String(), "no such table")) {
				t.Fatalf("内部登录故障被误分类或泄露数据库信息：%s", w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "no-store, private" {
				t.Fatal("登录失败响应不应被缓存")
			}
			if len(w.Result().Cookies()) != 0 {
				t.Fatal("登录失败不得设置会话 Cookie")
			}
		})
	}
}

func TestLoginInvalidInputIsNotCredentialRejection(t *testing.T) {
	for _, tc := range []struct {
		name, payload, field string
	}{
		{name: "JSON 不完整", payload: `{"username":`},
		{name: "密码缺失", payload: `{"username":"admin"}`, field: "password"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := gin.New()
			router.POST("/api/login", LoginAction)
			request := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(tc.payload))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			var body httpapi.APIResponse[any]
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusBadRequest || body.Status != response.Code || body.ErrorCode != "INVALID_REQUEST" || body.Data != nil || body.Instance == "" || response.Header().Get("WWW-Authenticate") != "" {
				t.Fatalf("输入错误被误认为凭据失效：%d %s", response.Code, response.Body)
			}
			if tc.field != "" && (len(body.FieldErrors) != 1 || body.FieldErrors[0].Field != tc.field) {
				t.Fatalf("校验错误缺少字段定位：%s", response.Body)
			}
		})
	}
}

func TestLoginRateLimitResponseCarriesWaitHeader(t *testing.T) {
	for _, tc := range []struct {
		name    string
		wait    time.Duration
		seconds int
	}{
		{name: "不足一秒", wait: 200 * time.Millisecond, seconds: 1},
		{name: "非整秒向上取整", wait: 1500 * time.Millisecond, seconds: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(response)
			context.Request = httptest.NewRequest(http.MethodPost, "/api/login", nil)
			writeLoginRateLimited(context, tc.wait)
			seconds, err := strconv.Atoi(response.Header().Get("Retry-After"))
			var body httpapi.APIResponse[any]
			if jsonErr := json.Unmarshal(response.Body.Bytes(), &body); jsonErr != nil {
				t.Fatal(jsonErr)
			}
			if err != nil || seconds != tc.seconds || response.Code != http.StatusTooManyRequests || body.Status != response.Code || body.ErrorCode != "RATE_LIMITED" {
				t.Fatalf("限流等待协议错误：%v %s", response.Header(), response.Body)
			}
		})
	}
}

type twoFactorTestFixture struct {
	router      *gin.Engine
	user        *models.User
	current     *models.UserSession
	other       *models.UserSession
	currentCSRF string
	otherCSRF   string
}

func setupTwoFactorControllerTest(t *testing.T) *twoFactorTestFixture {
	t.Helper()

	gin.SetMode(gin.TestMode)
	oldConfigDir := helpers.ConfigDir
	helpers.ConfigDir = t.TempDir()
	t.Cleanup(func() { helpers.ConfigDir = oldConfigDir })
	oldGlobalConfig := helpers.GlobalConfig
	helpers.GlobalConfig = helpers.Config{JwtSecret: "test-secret"}
	t.Cleanup(func() { helpers.GlobalConfig = oldGlobalConfig })
	oldLimiter := defaultLoginRateLimiter
	defaultLoginRateLimiter = NewLoginRateLimiter(loginFailureLimit, loginFailureWindow, loginLockDuration)
	t.Cleanup(func() { defaultLoginRateLimiter = oldLimiter })
	helpers.ResetTOTPReplayCacheForTest()
	t.Cleanup(helpers.ResetTOTPReplayCacheForTest)
	setupConcurrentControllerTestDB(t, &models.User{}, &models.UserSession{}, &models.ApiKey{})

	passwordHash, err := models.HashUserPassword("password123")
	if err != nil {
		t.Fatalf("生成测试密码哈希失败: %v", err)
	}
	user := &models.User{Username: "admin", Password: passwordHash}
	if err := db.Db.Create(user).Error; err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	current, currentCSRF, err := models.CreateUserSession(models.CreateUserSessionInput{
		UserID:    user.ID,
		Username:  user.Username,
		UserAgent: "current-device",
		IPAddress: "127.0.0.1",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	})
	if err != nil {
		t.Fatalf("创建当前会话失败: %v", err)
	}
	other, otherCSRF, err := models.CreateUserSession(models.CreateUserSessionInput{
		UserID:    user.ID,
		Username:  user.Username,
		UserAgent: "other-device",
		IPAddress: "127.0.0.2",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	})
	if err != nil {
		t.Fatalf("创建其他会话失败: %v", err)
	}

	r := gin.New()
	r.Use(JWTAuthMiddleware())
	r.GET("/user/two-factor/status", GetTwoFactorStatus)
	r.POST("/user/two-factor/setup", SetupTwoFactor)
	r.POST("/user/two-factor/enable", EnableTwoFactor)
	r.POST("/user/two-factor/disable", DisableTwoFactor)
	r.POST("/user/change", ChangePassword)

	return &twoFactorTestFixture{
		router:      r,
		user:        user,
		current:     current,
		other:       other,
		currentCSRF: currentCSRF,
		otherCSRF:   otherCSRF,
	}
}

func newTwoFactorAuthedRequest(t *testing.T, method, path string, session *models.UserSession, csrfToken string, payload any) *http.Request {
	t.Helper()
	var bodyReader *bytes.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		bodyReader = bytes.NewReader(encoded)
	} else {
		bodyReader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, bodyReader)
	req.Host = "localhost:12333"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost:12333")
	req.Header.Set(csrfHeaderName, csrfToken)
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: buildSessionCookieTokenForTest(t, session)})
	req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrfToken})
	return req
}

func TestTwoFactorAlreadyEnabledReturns409AndPreservesSecret(t *testing.T) {
	fixture := setupTwoFactorControllerTest(t)
	existingSecret := "JBSWY3DPEHPK3PXP"
	encryptedExisting, err := helpers.EncryptLocalSecret(existingSecret)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(fixture.user).Updates(map[string]any{
		"two_factor_enabled":        true,
		"two_factor_secret":         encryptedExisting,
		"two_factor_pending_secret": "",
	}).Error; err != nil {
		t.Fatal(err)
	}

	// SetupTwoFactor 不应覆盖已启用的 TOTP 密钥，应返回 409 TWO_FACTOR_ALREADY_ENABLED
	setupW := httptest.NewRecorder()
	fixture.router.ServeHTTP(setupW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/setup", fixture.current, fixture.currentCSRF, nil))
	var setupResp httpapi.APIResponse[any]
	if err := json.Unmarshal(setupW.Body.Bytes(), &setupResp); err != nil {
		t.Fatal(err)
	}
	if setupW.Code != http.StatusConflict || setupResp.Status != http.StatusConflict || setupResp.ErrorCode != "TWO_FACTOR_ALREADY_ENABLED" {
		t.Fatalf("已启用 2FA 时 SetupTwoFactor 应返回 409 TWO_FACTOR_ALREADY_ENABLED，实际 HTTP=%d body=%s", setupW.Code, setupW.Body.String())
	}

	// EnableTwoFactor 同样应返回 409 TWO_FACTOR_ALREADY_ENABLED
	code, err := helpers.GenerateTOTPCodeForTest(existingSecret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	enableW := httptest.NewRecorder()
	fixture.router.ServeHTTP(enableW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/enable", fixture.current, fixture.currentCSRF, map[string]string{
		"current_password": "password123",
		"totp_code":        code,
	}))
	var enableResp httpapi.APIResponse[any]
	if err := json.Unmarshal(enableW.Body.Bytes(), &enableResp); err != nil {
		t.Fatal(err)
	}
	if enableW.Code != http.StatusConflict || enableResp.Status != http.StatusConflict || enableResp.ErrorCode != "TWO_FACTOR_ALREADY_ENABLED" {
		t.Fatalf("已启用 2FA 时 EnableTwoFactor 应返回 409 TWO_FACTOR_ALREADY_ENABLED，实际 HTTP=%d body=%s", enableW.Code, enableW.Body.String())
	}

	var stored models.User
	if err := db.Db.First(&stored, fixture.user.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !stored.IsTwoFactorEnabled() || stored.TwoFactorSecret != encryptedExisting || stored.TwoFactorPendingSecret != "" {
		t.Fatalf("已启用 2FA 被意外覆盖：%+v", stored)
	}
}

func TestTwoFactorRejectsRevokedSessionWhileWaitingForLock(t *testing.T) {
	for _, action := range []struct {
		name    string
		path    string
		handler gin.HandlerFunc
		body    any
	}{
		{name: "setup", path: "/user/two-factor/setup", handler: SetupTwoFactor},
		{name: "enable", path: "/user/two-factor/enable", handler: EnableTwoFactor, body: map[string]string{"current_password": "password123", "totp_code": "123456"}},
		{name: "disable", path: "/user/two-factor/disable", handler: DisableTwoFactor, body: map[string]string{"password": "password123", "totp_code": "123456"}},
	} {
		t.Run(action.name, func(t *testing.T) {
			fixture := setupTwoFactorControllerTest(t)

			const updateCallback = "test:block_credential_change_for_two_factor"
			changeEntered := make(chan struct{})
			releaseChange := make(chan struct{})
			var changeOnce sync.Once
			if err := db.Db.Callback().Update().Before("gorm:update").Register(updateCallback, func(tx *gorm.DB) {
				if tx.Statement.Table == (models.User{}).TableName() {
					changeOnce.Do(func() {
						close(changeEntered)
						<-releaseChange
					})
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Db.Callback().Update().Remove(updateCallback) })

			twoFactorPassedAuth := make(chan struct{})
			var passedOnce sync.Once
			router := gin.New()
			router.Use(JWTAuthMiddleware())
			router.POST("/user/change", ChangePassword)
			router.POST(action.path, func(c *gin.Context) {
				passedOnce.Do(func() { close(twoFactorPassedAuth) })
				c.Next()
			}, action.handler)

			// 会话1 修改密码（持锁并在事务内撤销所有会话）
			changeW := httptest.NewRecorder()
			changeDone := make(chan struct{})
			go func() {
				defer close(changeDone)
				router.ServeHTTP(changeW, newCredentialChangeRequestWithAuth(t, fixture.current, fixture.currentCSRF, "admin", "password123", "new-password123", ""))
			}()
			waitForCredentialTestSignal(t, "修改密码进入事务", changeEntered)

			// 会话2 通过中间件鉴权后在 credentialSessionMu 上阻塞等待
			twoFactorW := httptest.NewRecorder()
			twoFactorDone := make(chan struct{})
			go func() {
				defer close(twoFactorDone)
				router.ServeHTTP(twoFactorW, newTwoFactorAuthedRequest(t, http.MethodPost, action.path, fixture.other, fixture.otherCSRF, action.body))
			}()
			waitForCredentialTestSignal(t, "2FA 请求完成中间件鉴权", twoFactorPassedAuth)
			time.Sleep(10 * time.Millisecond)
			close(releaseChange)
			waitForCredentialTestSignal(t, "修改密码完成", changeDone)
			waitForCredentialTestSignal(t, "2FA 请求完成", twoFactorDone)

			if changeW.Code != http.StatusOK {
				t.Fatalf("修改密码失败：HTTP=%d body=%s", changeW.Code, changeW.Body.String())
			}
			var resp httpapi.APIResponse[any]
			if err := json.Unmarshal(twoFactorW.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if twoFactorW.Code != http.StatusUnauthorized || resp.Status != http.StatusUnauthorized || resp.ErrorCode != ErrorCodeSessionInvalid {
				t.Fatalf("等待锁期间被撤销的会话应返回 401 SESSION_INVALID，实际 HTTP=%d body=%s", twoFactorW.Code, twoFactorW.Body.String())
			}
			if !hasClearedSessionCookies(twoFactorW.Result().Cookies()) {
				t.Fatalf("拒绝已撤销会话时应清除 Cookie：%#v", twoFactorW.Result().Cookies())
			}
		})
	}

	// 直接携带已撤销会话上下文调用处理函数也应被拒绝
	for _, tc := range []struct {
		name    string
		handler gin.HandlerFunc
		body    any
	}{
		{name: "SetupTwoFactor", handler: SetupTwoFactor},
		{name: "EnableTwoFactor", handler: EnableTwoFactor, body: map[string]string{"current_password": "password123", "totp_code": "123456"}},
		{name: "DisableTwoFactor", handler: DisableTwoFactor, body: map[string]string{"password": "password123", "totp_code": "123456"}},
	} {
		t.Run("direct/"+tc.name, func(t *testing.T) {
			fixture := setupTwoFactorControllerTest(t)
			if err := models.RevokeUserSession(fixture.user.ID, fixture.current.SessionID, "test_revoke"); err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = newTwoFactorAuthedRequest(t, http.MethodPost, "/", fixture.current, fixture.currentCSRF, tc.body)
			SetCurrentUser(c, fixture.user, authMethodSession)
			SetCurrentSession(c, fixture.current)

			tc.handler(c)

			var resp httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusUnauthorized || resp.ErrorCode != ErrorCodeSessionInvalid {
				t.Fatalf("已撤销会话未被拒绝：HTTP=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

func TestTwoFactorSetupEnableAndDisableFlow(t *testing.T) {
	fixture := setupTwoFactorControllerTest(t)

	// 1. 生成草稿密钥
	setupW := httptest.NewRecorder()
	fixture.router.ServeHTTP(setupW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/setup", fixture.current, fixture.currentCSRF, nil))
	if setupW.Code != http.StatusOK {
		t.Fatalf("SetupTwoFactor 失败：HTTP=%d body=%s", setupW.Code, setupW.Body.String())
	}
	var setupResp httpapi.APIResponse[struct {
		Secret     string `json:"secret"`
		OTPAuthURL string `json:"otpauth_url"`
	}]
	if err := json.Unmarshal(setupW.Body.Bytes(), &setupResp); err != nil {
		t.Fatal(err)
	}
	if setupResp.Data.Secret == "" || !strings.HasPrefix(setupResp.Data.OTPAuthURL, "otpauth://") {
		t.Fatalf("SetupTwoFactor 返回密钥无效：%+v", setupResp.Data)
	}

	// 2. 启用 2FA：缺失或错误当前密码均被拒绝
	code, err := helpers.GenerateTOTPCodeForTest(setupResp.Data.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	missingPassW := httptest.NewRecorder()
	fixture.router.ServeHTTP(missingPassW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/enable", fixture.current, fixture.currentCSRF, map[string]string{
		"totp_code": code,
	}))
	var missingPassResp httpapi.APIResponse[any]
	if err := json.Unmarshal(missingPassW.Body.Bytes(), &missingPassResp); err != nil {
		t.Fatal(err)
	}
	if missingPassW.Code != http.StatusBadRequest || missingPassResp.ErrorCode != "INVALID_REQUEST" || len(missingPassResp.FieldErrors) != 1 || missingPassResp.FieldErrors[0].Field != "current_password" {
		t.Fatalf("缺失当前密码启用 2FA 响应异常：HTTP=%d body=%s", missingPassW.Code, missingPassW.Body.String())
	}

	wrongPassEnableW := httptest.NewRecorder()
	fixture.router.ServeHTTP(wrongPassEnableW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/enable", fixture.current, fixture.currentCSRF, map[string]string{
		"current_password": "wrong-password",
		"totp_code":        code,
	}))
	var wrongPassEnableResp httpapi.APIResponse[any]
	if err := json.Unmarshal(wrongPassEnableW.Body.Bytes(), &wrongPassEnableResp); err != nil {
		t.Fatal(err)
	}
	if wrongPassEnableW.Code != http.StatusBadRequest || wrongPassEnableResp.ErrorCode != "CURRENT_PASSWORD_INVALID" {
		t.Fatalf("错误当前密码启用 2FA 响应异常：HTTP=%d body=%s", wrongPassEnableW.Code, wrongPassEnableW.Body.String())
	}

	enableW := httptest.NewRecorder()
	fixture.router.ServeHTTP(enableW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/enable", fixture.current, fixture.currentCSRF, map[string]string{
		"current_password": "password123",
		"totp_code":        code,
	}))
	if enableW.Code != http.StatusOK {
		t.Fatalf("EnableTwoFactor 失败：HTTP=%d body=%s", enableW.Code, enableW.Body.String())
	}

	// 启用后保留当前会话，撤销其他会话
	if _, err := models.GetActiveUserSession(fixture.current.SessionID, time.Now().UnixMilli()); err != nil {
		t.Fatalf("当前会话应保持有效: %v", err)
	}
	if _, err := models.GetActiveUserSession(fixture.other.SessionID, time.Now().UnixMilli()); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("其他会话应被撤销，实际 err=%v", err)
	}

	// 3. 新建另一个会话，用于验证关闭 2FA 时也会撤销其他会话
	third, _, err := models.CreateUserSession(models.CreateUserSessionInput{
		UserID:    fixture.user.ID,
		Username:  fixture.user.Username,
		UserAgent: "third-device",
		IPAddress: "127.0.0.3",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 错误密码应返回 400 TWO_FACTOR_CONFIRMATION_INVALID
	badPassW := httptest.NewRecorder()
	fixture.router.ServeHTTP(badPassW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/disable", fixture.current, fixture.currentCSRF, map[string]string{
		"password":  "wrong-password",
		"totp_code": code,
	}))
	var badPassResp httpapi.APIResponse[any]
	if err := json.Unmarshal(badPassW.Body.Bytes(), &badPassResp); err != nil {
		t.Fatal(err)
	}
	if badPassW.Code != http.StatusBadRequest || badPassResp.ErrorCode != "TWO_FACTOR_CONFIRMATION_INVALID" {
		t.Fatalf("错误密码关闭 2FA 响应异常：HTTP=%d body=%s", badPassW.Code, badPassW.Body.String())
	}

	// 4. 正确密码 + 下一个有效时间步（±1 skew）TOTP 码关闭 2FA（同时间步码已被启用流程消费）
	disableCode, err := helpers.GenerateTOTPCodeForTest(setupResp.Data.Secret, time.Now().Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	disableW := httptest.NewRecorder()
	fixture.router.ServeHTTP(disableW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/disable", fixture.current, fixture.currentCSRF, map[string]string{
		"password":  "password123",
		"totp_code": disableCode,
	}))
	if disableW.Code != http.StatusOK {
		t.Fatalf("DisableTwoFactor 失败：HTTP=%d body=%s", disableW.Code, disableW.Body.String())
	}

	var stored models.User
	if err := db.Db.First(&stored, fixture.user.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.IsTwoFactorEnabled() || stored.TwoFactorSecret != "" || stored.TwoFactorPendingSecret != "" {
		t.Fatalf("关闭 2FA 后状态或密钥未清空：%+v", stored)
	}
	if _, err := models.GetActiveUserSession(fixture.current.SessionID, time.Now().UnixMilli()); err != nil {
		t.Fatalf("关闭 2FA 后当前会话应保持有效: %v", err)
	}
	if _, err := models.GetActiveUserSession(third.SessionID, time.Now().UnixMilli()); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("关闭 2FA 后其他会话应被撤销，实际 err=%v", err)
	}
}

func TestTwoFactorHandlesSessionRevocationError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		enable bool
	}{
		{name: "enable", enable: true},
		{name: "disable", enable: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := setupTwoFactorControllerTest(t)
			secret := "JBSWY3DPEHPK3PXP"
			encrypted, err := helpers.EncryptLocalSecret(secret)
			if err != nil {
				t.Fatal(err)
			}
			updates := map[string]any{"two_factor_pending_secret": encrypted}
			if !tc.enable {
				updates = map[string]any{"two_factor_enabled": true, "two_factor_secret": encrypted}
			}
			if err := db.Db.Model(fixture.user).Updates(updates).Error; err != nil {
				t.Fatal(err)
			}

			const cbName = "test:fail_two_factor_revoke_other_sessions"
			if err := db.Db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement.Table == (models.UserSession{}).TableName() {
					tx.AddError(errors.New("simulate session table failure"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Db.Callback().Update().Remove(cbName) })

			code, err := helpers.GenerateTOTPCodeForTest(secret, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			if tc.enable {
				fixture.router.ServeHTTP(w, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/enable", fixture.current, fixture.currentCSRF, map[string]string{
					"current_password": "password123",
					"totp_code":        code,
				}))
			} else {
				fixture.router.ServeHTTP(w, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/disable", fixture.current, fixture.currentCSRF, map[string]string{
					"password":  "password123",
					"totp_code": code,
				}))
			}

			var resp httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusInternalServerError || resp.Status != http.StatusInternalServerError || resp.ErrorCode != "INTERNAL_ERROR" {
				t.Fatalf("撤销会话失败不应被吞掉：HTTP=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

func TestDisableTwoFactorRateLimitsAndConcurrentWithLoginRaceSafe(t *testing.T) {
	t.Run("连续错误密码触发限流", func(t *testing.T) {
		fixture := setupTwoFactorControllerTest(t)
		defaultLoginRateLimiter = NewLoginRateLimiter(2, 15*time.Minute, 15*time.Minute)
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
		code, err := helpers.GenerateTOTPCodeForTest(secret, time.Now())
		if err != nil {
			t.Fatal(err)
		}

		for range 2 {
			w := httptest.NewRecorder()
			fixture.router.ServeHTTP(w, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/disable", fixture.current, fixture.currentCSRF, map[string]string{
				"password":  "wrong-password",
				"totp_code": code,
			}))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("错误密码关闭 2FA 应返回 400，实际 HTTP=%d body=%s", w.Code, w.Body.String())
			}
		}

		lockedW := httptest.NewRecorder()
		fixture.router.ServeHTTP(lockedW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/disable", fixture.current, fixture.currentCSRF, map[string]string{
			"password":  "password123",
			"totp_code": code,
		}))
		var resp httpapi.APIResponse[any]
		if err := json.Unmarshal(lockedW.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if lockedW.Code != http.StatusTooManyRequests || resp.ErrorCode != "RATE_LIMITED" {
			t.Fatalf("达到失败阈值后关闭 2FA 应返回 429 RATE_LIMITED，实际 HTTP=%d body=%s", lockedW.Code, lockedW.Body.String())
		}
	})

	t.Run("并发登录与关闭两步验证无数据竞争且锁外 bcrypt 不阻塞", func(t *testing.T) {
		fixture := setupTwoFactorControllerTest(t)
		defaultLoginRateLimiter = NewLoginRateLimiter(100, 15*time.Minute, 15*time.Minute)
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
		fixture.router.POST("/login", LoginAction)

		code, err := helpers.GenerateTOTPCodeForTest(secret, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				body, _ := json.Marshal(map[string]string{"username": "admin", "password": "password123", "totp_code": code})
				req := httptest.NewRequest(http.MethodPost, "/login", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				fixture.router.ServeHTTP(w, req)
				if w.Code != http.StatusOK && w.Code != http.StatusUnauthorized {
					t.Errorf("并发登录返回意外状态：HTTP=%d body=%s", w.Code, w.Body.String())
				}
			})
		}
		disableW := httptest.NewRecorder()
		wg.Go(func() {
			fixture.router.ServeHTTP(disableW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/disable", fixture.current, fixture.currentCSRF, map[string]string{
				"password":  "password123",
				"totp_code": code,
			}))
		})
		wg.Wait()

		if disableW.Code != http.StatusOK {
			t.Fatalf("并发关闭两步验证失败：HTTP=%d body=%s", disableW.Code, disableW.Body.String())
		}
		var stored models.User
		if err := db.Db.First(&stored, fixture.user.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.IsTwoFactorEnabled() {
			t.Fatalf("关闭两步验证后状态应为禁用：%+v", stored)
		}
	})
}

func findInvalidTOTPCodeForTest(t *testing.T, secret string) string {
	t.Helper()
	validCodes := map[string]bool{}
	for offset := -60; offset <= 60; offset += 30 {
		code, err := helpers.GenerateTOTPCodeForTest(secret, time.Now().Add(time.Duration(offset)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		validCodes[code] = true
	}
	for i := range 100 {
		candidate := fmt.Sprintf("%06d", i)
		if !validCodes[candidate] {
			return candidate
		}
	}
	t.Fatal("未能构造无效 TOTP 验证码")
	return ""
}

func TestTwoFactorRateLimitsTOTPFailuresAndEnablePasswordBruteForce(t *testing.T) {
	const secret = "JBSWY3DPEHPK3PXP"

	t.Run("EnableTwoFactor连续错误密码触发限流", func(t *testing.T) {
		fixture := setupTwoFactorControllerTest(t)
		defaultLoginRateLimiter = NewLoginRateLimiter(2, 15*time.Minute, 15*time.Minute)
		encrypted, err := helpers.EncryptLocalSecret(secret)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(fixture.user).Update("two_factor_pending_secret", encrypted).Error; err != nil {
			t.Fatal(err)
		}
		validCode, err := helpers.GenerateTOTPCodeForTest(secret, time.Now())
		if err != nil {
			t.Fatal(err)
		}

		for range 2 {
			w := httptest.NewRecorder()
			fixture.router.ServeHTTP(w, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/enable", fixture.current, fixture.currentCSRF, map[string]string{
				"current_password": "wrong-password",
				"totp_code":        validCode,
			}))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("错误当前密码启用 2FA 应返回 400，实际 HTTP=%d body=%s", w.Code, w.Body.String())
			}
		}

		lockedW := httptest.NewRecorder()
		fixture.router.ServeHTTP(lockedW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/enable", fixture.current, fixture.currentCSRF, map[string]string{
			"current_password": "password123",
			"totp_code":        validCode,
		}))
		var resp httpapi.APIResponse[any]
		if err := json.Unmarshal(lockedW.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if lockedW.Code != http.StatusTooManyRequests || resp.ErrorCode != "RATE_LIMITED" || lockedW.Header().Get("Retry-After") == "" {
			t.Fatalf("EnableTwoFactor 达到密码失败阈值后应返回 429 RATE_LIMITED，实际 HTTP=%d body=%s", lockedW.Code, lockedW.Body.String())
		}
	})

	t.Run("EnableTwoFactor连续错误TOTP计入限流", func(t *testing.T) {
		fixture := setupTwoFactorControllerTest(t)
		defaultLoginRateLimiter = NewLoginRateLimiter(2, 15*time.Minute, 15*time.Minute)
		encrypted, err := helpers.EncryptLocalSecret(secret)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(fixture.user).Update("two_factor_pending_secret", encrypted).Error; err != nil {
			t.Fatal(err)
		}
		invalidCode := findInvalidTOTPCodeForTest(t, secret)
		validCode, err := helpers.GenerateTOTPCodeForTest(secret, time.Now())
		if err != nil {
			t.Fatal(err)
		}

		for range 2 {
			w := httptest.NewRecorder()
			fixture.router.ServeHTTP(w, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/enable", fixture.current, fixture.currentCSRF, map[string]string{
				"current_password": "password123",
				"totp_code":        invalidCode,
			}))
			var errResp httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &errResp); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusBadRequest || errResp.ErrorCode != "TWO_FACTOR_CODE_INVALID" {
				t.Fatalf("错误 TOTP 启用 2FA 应返回 400 TWO_FACTOR_CODE_INVALID，实际 HTTP=%d body=%s", w.Code, w.Body.String())
			}
		}

		lockedW := httptest.NewRecorder()
		fixture.router.ServeHTTP(lockedW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/enable", fixture.current, fixture.currentCSRF, map[string]string{
			"current_password": "password123",
			"totp_code":        validCode,
		}))
		var resp httpapi.APIResponse[any]
		if err := json.Unmarshal(lockedW.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if lockedW.Code != http.StatusTooManyRequests || resp.ErrorCode != "RATE_LIMITED" {
			t.Fatalf("EnableTwoFactor 连续错误 TOTP 后应触发 429 RATE_LIMITED，实际 HTTP=%d body=%s", lockedW.Code, lockedW.Body.String())
		}
	})

	t.Run("DisableTwoFactor连续错误TOTP计入限流", func(t *testing.T) {
		fixture := setupTwoFactorControllerTest(t)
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
			fixture.router.ServeHTTP(w, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/disable", fixture.current, fixture.currentCSRF, map[string]string{
				"password":  "password123",
				"totp_code": invalidCode,
			}))
			var errResp httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &errResp); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusBadRequest || errResp.ErrorCode != "TWO_FACTOR_CONFIRMATION_INVALID" {
				t.Fatalf("错误 TOTP 关闭 2FA 应返回 400 TWO_FACTOR_CONFIRMATION_INVALID，实际 HTTP=%d body=%s", w.Code, w.Body.String())
			}
		}

		lockedW := httptest.NewRecorder()
		fixture.router.ServeHTTP(lockedW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/disable", fixture.current, fixture.currentCSRF, map[string]string{
			"password":  "password123",
			"totp_code": validCode,
		}))
		var resp httpapi.APIResponse[any]
		if err := json.Unmarshal(lockedW.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if lockedW.Code != http.StatusTooManyRequests || resp.ErrorCode != "RATE_LIMITED" {
			t.Fatalf("DisableTwoFactor 连续错误 TOTP 后应触发 429 RATE_LIMITED，实际 HTTP=%d body=%s", lockedW.Code, lockedW.Body.String())
		}
	})
}

func TestTwoFactorRejectsReplayedTOTPCode(t *testing.T) {
	fixture := setupTwoFactorControllerTest(t)
	loginRouter := gin.New()
	loginRouter.POST("/login", LoginAction)

	setupW := httptest.NewRecorder()
	fixture.router.ServeHTTP(setupW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/setup", fixture.current, fixture.currentCSRF, nil))
	if setupW.Code != http.StatusOK {
		t.Fatalf("SetupTwoFactor failed: HTTP=%d body=%s", setupW.Code, setupW.Body.String())
	}
	var setupResp httpapi.APIResponse[struct {
		Secret string `json:"secret"`
	}]
	if err := json.Unmarshal(setupW.Body.Bytes(), &setupResp); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	enableCode, err := helpers.GenerateTOTPCodeForTest(setupResp.Data.Secret, now)
	if err != nil {
		t.Fatal(err)
	}
	enableW := httptest.NewRecorder()
	fixture.router.ServeHTTP(enableW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/enable", fixture.current, fixture.currentCSRF, map[string]string{
		"current_password": "password123",
		"totp_code":        enableCode,
	}))
	if enableW.Code != http.StatusOK {
		t.Fatalf("EnableTwoFactor failed: HTTP=%d body=%s", enableW.Code, enableW.Body.String())
	}

	// Replaying the consumed enable code on LoginAction must be rejected.
	replayPayload, err := json.Marshal(map[string]string{
		"username":  "admin",
		"password":  "password123",
		"totp_code": enableCode,
	})
	if err != nil {
		t.Fatal(err)
	}
	replayLoginReq := httptest.NewRequest(http.MethodPost, "/login", bytes.NewReader(replayPayload))
	replayLoginReq.Header.Set("Content-Type", "application/json")
	replayLoginW := httptest.NewRecorder()
	loginRouter.ServeHTTP(replayLoginW, replayLoginReq)
	if replayLoginW.Code != http.StatusUnauthorized {
		t.Fatalf("replayed TOTP code on LoginAction should return 401, got %d body=%s", replayLoginW.Code, replayLoginW.Body.String())
	}

	// Next valid ±1 skew step succeeds on LoginAction, then replay on Login/ChangePassword/DisableTwoFactor is rejected.
	nextStepCode, err := helpers.GenerateTOTPCodeForTest(setupResp.Data.Secret, now.Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	loginPayload, err := json.Marshal(map[string]string{
		"username":  "admin",
		"password":  "password123",
		"totp_code": nextStepCode,
	})
	if err != nil {
		t.Fatal(err)
	}
	loginReq := httptest.NewRequest(http.MethodPost, "/login", bytes.NewReader(loginPayload))
	loginReq.Header.Set("Content-Type", "application/json")
	loginW := httptest.NewRecorder()
	loginRouter.ServeHTTP(loginW, loginReq)
	if loginW.Code != http.StatusOK {
		t.Fatalf("LoginAction with fresh skew step should succeed, got %d body=%s", loginW.Code, loginW.Body.String())
	}

	replayLoginReq2 := httptest.NewRequest(http.MethodPost, "/login", bytes.NewReader(loginPayload))
	replayLoginReq2.Header.Set("Content-Type", "application/json")
	replayLoginW2 := httptest.NewRecorder()
	loginRouter.ServeHTTP(replayLoginW2, replayLoginReq2)
	if replayLoginW2.Code != http.StatusUnauthorized {
		t.Fatalf("replayed login TOTP code should return 401, got %d body=%s", replayLoginW2.Code, replayLoginW2.Body.String())
	}

	replayChangeW := httptest.NewRecorder()
	fixture.router.ServeHTTP(replayChangeW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/change", fixture.current, fixture.currentCSRF, map[string]string{
		"username":         "admin",
		"current_password": "password123",
		"new_password":     "new-password123",
		"totp_code":        nextStepCode,
	}))
	if replayChangeW.Code != http.StatusBadRequest {
		t.Fatalf("replayed TOTP code on ChangePassword should return 400, got %d body=%s", replayChangeW.Code, replayChangeW.Body.String())
	}

	replayDisableW := httptest.NewRecorder()
	fixture.router.ServeHTTP(replayDisableW, newTwoFactorAuthedRequest(t, http.MethodPost, "/user/two-factor/disable", fixture.current, fixture.currentCSRF, map[string]string{
		"password":  "password123",
		"totp_code": nextStepCode,
	}))
	if replayDisableW.Code != http.StatusBadRequest {
		t.Fatalf("replayed TOTP code on DisableTwoFactor should return 400, got %d body=%s", replayDisableW.Code, replayDisableW.Body.String())
	}
}
