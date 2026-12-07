package controllers

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/httpapi"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/requests"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

func loginFailureMessage() string {
	return "登录失败"
}

func writeLoginFailure(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	c.Header("WWW-Authenticate", sessionAuthenticationChallenge)
	httpapi.Failure(c, http.StatusUnauthorized, httpapi.Error{Code: ErrorCodeAuthenticationInvalid, Message: loginFailureMessage()})
}

// credentialSessionMu 在单进程部署中串行化登录会话创建和凭据修改，避免旧凭据并发创建存活会话。
var credentialSessionMu sync.Mutex

// LoginAction 用户登录
func LoginAction(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	var req requests.LoginRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	username := strings.TrimSpace(req.Username)
	password := req.Password

	clientIP := c.ClientIP()
	if allowed, wait := defaultLoginRateLimiter.Allow(clientIP, username); !allowed {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("登录限流：ip=%s username=%s wait=%s", clientIP, username, wait)
		}
		writeLoginRateLimited(c, wait)
		return
	}

	// 在锁外执行用户名查询与 bcrypt 密码核验，避免慢哈希阻塞并发登录与凭据修改。
	snapshotUser, userErr := models.GetUserByUsername(username)
	if userErr != nil {
		if errors.Is(userErr, gorm.ErrRecordNotFound) {
			models.CompareDummyPassword(password)
			defaultLoginRateLimiter.RecordFailure(clientIP, username, "password_or_user_invalid")
			writeLoginFailure(c)
			return
		}
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "登录暂时不可用，请稍后重试", Cause: userErr})
		return
	}
	if snapshotUser == nil || snapshotUser.ID == 0 {
		models.CompareDummyPassword(password)
		defaultLoginRateLimiter.RecordFailure(clientIP, username, "password_or_user_invalid")
		writeLoginFailure(c)
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(snapshotUser.Password), []byte(password)); err != nil {
		if !errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "登录暂时不可用，请稍后重试", Cause: err})
			return
		}
		defaultLoginRateLimiter.RecordFailure(clientIP, username, "password_or_user_invalid")
		writeLoginFailure(c)
		return
	}

	credentialSessionMu.Lock()
	defer credentialSessionMu.Unlock()

	user, userErr := models.GetUserById(snapshotUser.ID)
	if userErr != nil {
		if errors.Is(userErr, gorm.ErrRecordNotFound) {
			defaultLoginRateLimiter.RecordFailure(clientIP, username, "password_or_user_invalid")
			writeLoginFailure(c)
			return
		}
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "登录暂时不可用，请稍后重试", Cause: userErr})
		return
	}
	if user == nil || user.ID == 0 ||
		user.Username != snapshotUser.Username ||
		user.Password != snapshotUser.Password ||
		user.TwoFactorEnabled != snapshotUser.TwoFactorEnabled ||
		user.TwoFactorSecret != snapshotUser.TwoFactorSecret {
		defaultLoginRateLimiter.RecordFailure(clientIP, username, "password_or_user_invalid")
		writeLoginFailure(c)
		return
	}
	user.EnsurePasswordHashCost(password)

	if user.IsTwoFactorEnabled() {
		secret, err := helpers.DecryptLocalSecret(user.TwoFactorSecret)
		if err != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "登录暂时不可用，请稍后重试", Cause: err})
			return
		}
		if !helpers.ValidateTOTPCode(secret, req.TOTPCode) {
			defaultLoginRateLimiter.RecordFailure(clientIP, username, "totp_invalid")
			writeLoginFailure(c)
			return
		}
	}

	// 根据 rememberMe 参数设置 token 和 Cookie 有效期
	tokenExpire := time.Hour * 24
	cookieMaxAge := 0
	if req.RememberMe {
		tokenExpire = time.Hour * 24 * 30
		cookieMaxAge = int(tokenExpire.Seconds())
	}
	expiresAt := time.Now().Add(tokenExpire).Unix()
	session, csrfToken, err := models.CreateUserSession(models.CreateUserSessionInput{
		UserID:    user.ID,
		Username:  user.Username,
		UserAgent: c.Request.UserAgent(),
		IPAddress: clientIP,
		ExpiresAt: expiresAt,
	})
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "登录暂时不可用，请稍后重试", Cause: err})
		return
	}
	tokenString, err := SignSessionJWT(SessionClaimsInput{
		UserID:    user.ID,
		Username:  user.Username,
		SessionID: session.SessionID,
		TokenID:   session.TokenID,
		ExpiresAt: expiresAt,
	})
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "登录暂时不可用，请稍后重试", Cause: err})
		return
	}
	setSessionCookies(c, tokenString, csrfToken, cookieMaxAge)
	defaultLoginRateLimiter.Reset(clientIP, username)

	httpapi.Success(c, http.StatusOK, gin.H{
		"user":       buildLoginUserResponse(user),
		"session":    buildSessionResponse(session, session.SessionID),
		"csrf_token": csrfToken,
	}, "登录成功")
}

type sessionResponseData struct {
	Authenticated bool              `json:"authenticated"`
	User          map[string]string `json:"user,omitempty"`
	Session       gin.H             `json:"session,omitempty"`
	CSRFToken     string            `json:"csrf_token,omitempty"`
}

func writeAnonymousSession(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	httpapi.Success(c, http.StatusOK, sessionResponseData{
		Authenticated: false,
	}, "未登录")
}

func writeSessionInternalError(c *gin.Context, message string, err error) {
	httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "获取会话失败", Cause: fmt.Errorf("%s：%w", message, err)})
}

// SessionAction 查询当前浏览器会话状态。
func SessionAction(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")

	cookie, err := c.Request.Cookie(authCookieName)
	if err != nil || cookie.Value == "" {
		writeAnonymousSession(c)
		return
	}
	loginUser, err := ValidateJWT(cookie.Value)
	if err != nil {
		clearSessionCookies(c)
		writeAnonymousSession(c)
		return
	}
	session, err := models.GetActiveUserSession(loginUser.SessionID, time.Now().Unix())
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			clearSessionCookies(c)
			writeAnonymousSession(c)
			return
		}
		writeSessionInternalError(c, "查询登录会话失败", err)
		return
	}
	if session.UserID != loginUser.ID {
		clearSessionCookies(c)
		writeAnonymousSession(c)
		return
	}
	user, err := models.GetUserById(session.UserID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			clearSessionCookies(c)
			writeAnonymousSession(c)
			return
		}
		writeSessionInternalError(c, "查询登录用户失败", err)
		return
	}
	if user == nil || user.ID == 0 {
		clearSessionCookies(c)
		writeAnonymousSession(c)
		return
	}
	csrfCookie, err := c.Request.Cookie(csrfCookieName)
	if err != nil || csrfCookie.Value == "" || !session.ValidateCSRFToken(csrfCookie.Value) {
		csrfToken, csrfErr := models.GenerateSessionSecret(32)
		if csrfErr != nil {
			writeSessionInternalError(c, "生成 CSRF Token 失败", csrfErr)
			return
		}
		session.CSRFTokenHash = models.HashSessionSecret(csrfToken)
		if err := models.UpdateUserSessionCSRFHash(session); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				clearSessionCookies(c)
				writeAnonymousSession(c)
				return
			}
			writeSessionInternalError(c, "刷新登录会话失败", err)
			return
		}
		setCSRFCookie(c, csrfToken, 0)
		csrfCookie = &http.Cookie{Name: csrfCookieName, Value: csrfToken}
	}
	httpapi.Success(c, http.StatusOK, sessionResponseData{
		Authenticated: true,
		User:          buildLoginUserResponse(user),
		Session:       buildSessionResponse(session, session.SessionID),
		CSRFToken:     csrfCookie.Value,
	}, "获取会话成功")
}

// LogoutAction 清除登录 Cookie
func LogoutAction(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	if user, ok := CurrentUser(c); ok {
		if session, ok := CurrentSession(c); ok {
			_ = models.RevokeUserSession(user.ID, session.SessionID, "logout")
		}
	}
	clearSessionCookies(c)
	httpapi.Success(c, http.StatusOK, nil, "退出登录成功")
}

func buildLoginUserResponse(user *models.User) map[string]string {
	return map[string]string{
		"id":       fmt.Sprintf("%d", user.ID),
		"username": user.Username,
		"email":    "",
		"role":     "admin",
	}
}

func buildSessionResponse(session *models.UserSession, currentSessionID string) gin.H {
	return gin.H{
		"session_id":   session.SessionID,
		"current":      session.SessionID == currentSessionID,
		"ip_address":   session.IPAddress,
		"user_agent":   session.UserAgent,
		"last_seen_at": session.LastSeenAt,
		"expires_at":   session.ExpiresAt,
		"created_at":   session.CreatedAt,
	}
}

// ChangePassword 修改密码或用户名
func ChangePassword(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	var req requests.ChangeUserCredentialRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	currentUser, ok := CurrentUser(c)
	if !ok {
		setAuthenticationChallenge(c)
		httpapi.Failure(c, http.StatusUnauthorized, httpapi.Error{Code: ErrorCodeAuthenticationRequired, Message: "用户未登录", Data: nil})
		return
	}

	credentialSessionMu.Lock()
	defer credentialSessionMu.Unlock()

	if currentSession, ok := CurrentSession(c); ok {
		if _, err := models.GetActiveUserSession(currentSession.SessionID, time.Now().Unix()); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				clearSessionCookies(c)
				setAuthenticationChallenge(c)
				httpapi.Failure(c, http.StatusUnauthorized, httpapi.Error{Code: ErrorCodeSessionInvalid, Message: "登录会话已失效", Data: nil})
				return
			}
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "修改失败，请稍后重试", Cause: err})
			return
		}
	}

	freshUser, err := models.GetUserById(currentUser.ID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if _, ok := CurrentSession(c); ok {
				clearSessionCookies(c)
			}
			setAuthenticationChallenge(c)
			httpapi.Failure(c, http.StatusUnauthorized, httpapi.Error{Code: ErrorCodeAuthenticationRequired, Message: "用户未登录", Data: nil})
			return
		}
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "修改失败，请稍后重试", Cause: err})
		return
	}
	if freshUser == nil || freshUser.ID == 0 {
		if _, ok := CurrentSession(c); ok {
			clearSessionCookies(c)
		}
		setAuthenticationChallenge(c)
		httpapi.Failure(c, http.StatusUnauthorized, httpapi.Error{Code: ErrorCodeAuthenticationRequired, Message: "用户未登录", Data: nil})
		return
	}

	isChange, err := freshUser.ChangeUsernameAndPasswordAndRevokeSessions(req.Username, req.NewPassword)
	if err != nil {
		if errors.Is(err, models.ErrNewPasswordMatchesCurrent) || errors.Is(err, models.ErrUserCredentialsUnchanged) {
			httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "CREDENTIALS_UNCHANGED", Message: err.Error(), Cause: err})
			return
		}
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "修改失败，请稍后重试", Cause: err})
		return
	}
	if isChange {
		clearSessionCookies(c)
	}
	httpapi.Success(c, http.StatusOK, isChange, "修改成功")
}

func writeUserLookupFailure(c *gin.Context, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		setAuthenticationChallenge(c)
		httpapi.Failure(c, http.StatusUnauthorized, httpapi.Error{Code: ErrorCodeAuthenticationRequired, Message: "用户未登录"})
		return
	}
	httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "获取用户失败", Cause: err})
}

// GetTwoFactorStatus 获取两步验证状态。
func GetTwoFactorStatus(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	currentUser, ok := CurrentUser(c)
	if !ok {
		writeUserLookupFailure(c, gorm.ErrRecordNotFound)
		return
	}
	user, err := models.GetUserById(currentUser.ID)
	if err != nil {
		writeUserLookupFailure(c, err)
		return
	}
	httpapi.Success(c, http.StatusOK, gin.H{"enabled": user.IsTwoFactorEnabled()}, "获取两步验证状态成功")
}

// verifyActiveSessionAndLoadUser 在持有 credentialSessionMu 时核验会话仍有效并加载最新用户。
func verifyActiveSessionAndLoadUser(c *gin.Context, currentUser *models.User, internalMessage string) (*models.User, bool) {
	if currentSession, ok := CurrentSession(c); ok {
		session, err := models.GetActiveUserSession(currentSession.SessionID, time.Now().Unix())
		if err != nil || session == nil || session.UserID != currentUser.ID {
			if err == nil || errors.Is(err, gorm.ErrRecordNotFound) {
				clearSessionCookies(c)
				setAuthenticationChallenge(c)
				httpapi.Failure(c, http.StatusUnauthorized, httpapi.Error{Code: ErrorCodeSessionInvalid, Message: "登录会话已失效"})
				return nil, false
			}
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: internalMessage, Cause: err})
			return nil, false
		}
	}
	user, err := models.GetUserById(currentUser.ID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if _, ok := CurrentSession(c); ok {
				clearSessionCookies(c)
			}
		}
		writeUserLookupFailure(c, err)
		return nil, false
	}
	if user == nil || user.ID == 0 {
		if _, ok := CurrentSession(c); ok {
			clearSessionCookies(c)
		}
		writeUserLookupFailure(c, gorm.ErrRecordNotFound)
		return nil, false
	}
	return user, true
}

// SetupTwoFactor 创建两步验证配置草稿。
func SetupTwoFactor(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	currentUser, ok := CurrentUser(c)
	if !ok {
		writeUserLookupFailure(c, gorm.ErrRecordNotFound)
		return
	}

	credentialSessionMu.Lock()
	defer credentialSessionMu.Unlock()

	user, ok := verifyActiveSessionAndLoadUser(c, currentUser, "生成两步验证配置失败")
	if !ok {
		return
	}
	if user.IsTwoFactorEnabled() {
		httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "TWO_FACTOR_ALREADY_ENABLED", Message: "两步验证已启用"})
		return
	}
	secret, otpURL, err := helpers.GenerateTOTPSecret("QMediaSync", user.Username)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "生成两步验证配置失败", Cause: err})
		return
	}
	encryptedSecret, err := helpers.EncryptLocalSecret(secret)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "生成两步验证配置失败，请检查配置目录是否可写", Cause: err})
		return
	}
	user.TwoFactorPendingSecret = encryptedSecret
	if err := models.SaveUserTwoFactor(user); err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "保存两步验证配置失败，请检查数据库状态", Cause: err})
		return
	}
	httpapi.Success(c, http.StatusOK, gin.H{"secret": secret, "otpauth_url": otpURL}, "生成两步验证密钥成功")
}

// EnableTwoFactor 启用两步验证。
func EnableTwoFactor(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	var req requests.EnableTwoFactorRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	currentUser, ok := CurrentUser(c)
	if !ok {
		writeUserLookupFailure(c, gorm.ErrRecordNotFound)
		return
	}

	credentialSessionMu.Lock()
	defer credentialSessionMu.Unlock()

	user, ok := verifyActiveSessionAndLoadUser(c, currentUser, "启用两步验证失败")
	if !ok {
		return
	}
	if user.IsTwoFactorEnabled() {
		httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "TWO_FACTOR_ALREADY_ENABLED", Message: "两步验证已启用"})
		return
	}
	if user.TwoFactorPendingSecret == "" {
		httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "TWO_FACTOR_NOT_PREPARED", Message: "请先生成两步验证密钥"})
		return
	}
	secret, err := helpers.DecryptLocalSecret(user.TwoFactorPendingSecret)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "读取两步验证配置失败", Cause: err})
		return
	}
	if !helpers.ValidateTOTPCode(secret, req.TOTPCode) {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "TWO_FACTOR_CODE_INVALID", Message: "验证码错误"})
		return
	}
	user.EnableTwoFactor(user.TwoFactorPendingSecret)
	if err := models.SaveUserTwoFactor(user); err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "启用两步验证失败", Cause: err})
		return
	}
	currentSessionID := ""
	if session, ok := CurrentSession(c); ok {
		currentSessionID = session.SessionID
	}
	if err := models.RevokeOtherUserSessions(currentUser.ID, currentSessionID, "two_factor_changed"); err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "两步验证已启用，但撤销其他登录会话失败", Cause: err})
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "启用两步验证成功")
}

// DisableTwoFactor 关闭两步验证。
func DisableTwoFactor(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	var req requests.DisableTwoFactorRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	currentUser, ok := CurrentUser(c)
	if !ok {
		writeUserLookupFailure(c, gorm.ErrRecordNotFound)
		return
	}

	credentialSessionMu.Lock()
	defer credentialSessionMu.Unlock()

	user, ok := verifyActiveSessionAndLoadUser(c, currentUser, "关闭两步验证失败")
	if !ok {
		return
	}
	if !user.IsTwoFactorEnabled() {
		httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "TWO_FACTOR_NOT_ENABLED", Message: "关闭两步验证失败"})
		return
	}
	if _, err := models.CheckLogin(user.Username, req.Password); err != nil {
		if !errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) && !errors.Is(err, gorm.ErrRecordNotFound) {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "关闭两步验证失败", Cause: err})
			return
		}
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "TWO_FACTOR_CONFIRMATION_INVALID", Message: "关闭两步验证失败"})
		return
	}
	secret, err := helpers.DecryptLocalSecret(user.TwoFactorSecret)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "关闭两步验证失败", Cause: err})
		return
	}
	if !helpers.ValidateTOTPCode(secret, req.TOTPCode) {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "TWO_FACTOR_CONFIRMATION_INVALID", Message: "关闭两步验证失败"})
		return
	}
	user.DisableTwoFactor()
	if err := models.SaveUserTwoFactor(user); err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "关闭两步验证失败", Cause: err})
		return
	}
	currentSessionID := ""
	if session, ok := CurrentSession(c); ok {
		currentSessionID = session.SessionID
	}
	if err := models.RevokeOtherUserSessions(currentUser.ID, currentSessionID, "two_factor_changed"); err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "两步验证已关闭，但撤销其他登录会话失败", Cause: err})
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "关闭两步验证成功")
}

// GetUserInfo 获取当前用户信息
func GetUserInfo(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	currentUser, ok := CurrentUser(c)
	if !ok {
		setAuthenticationChallenge(c)
		httpapi.Failure(c, http.StatusUnauthorized, httpapi.Error{Code: ErrorCodeAuthenticationRequired, Message: "用户未登录", Data: nil})
		return
	}
	// 返回当前用户 ID 和用户名
	respData := make(map[string]string)
	respData["id"] = fmt.Sprintf("%d", currentUser.ID)
	respData["username"] = currentUser.Username
	httpapi.Success(c, http.StatusOK, respData, "获取用户信息成功")
}
