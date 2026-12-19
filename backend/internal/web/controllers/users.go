package controllers

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/web/requests"
)

func loginFailureMessage() string {
	return "登录失败"
}

func writeLoginFailure(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	c.Header("WWW-Authenticate", sessionAuthenticationChallenge)
	httpapi.Failure(c, http.StatusUnauthorized, httpapi.Error{Code: ErrorCodeAuthenticationInvalid, Message: loginFailureMessage()})
}

func totpReplayUserKey(userID uint) string {
	return fmt.Sprintf("user:%d", userID)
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

	clientIP := httpapi.ClientIP(c)
	if allowed, wait := defaultLoginRateLimiter.Allow(clientIP, username); !allowed {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("登录限流：ip=%s username=%s wait=%s", clientIP, username, helpers.FormatDuration(wait))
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

	// 在锁外预计算低成本密码的 bcrypt 升级哈希，避免在全局凭据锁内执行耗时重哈希。
	var upgradedPasswordHash string
	if cost, err := bcrypt.Cost([]byte(snapshotUser.Password)); err == nil && cost < models.EffectivePasswordBcryptCost() {
		nextHash, hashErr := models.HashUserPassword(password)
		if hashErr != nil {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Warnf("升级用户密码哈希成本失败：%v", hashErr)
			}
		} else {
			upgradedPasswordHash = nextHash
		}
	}

	// 根据 rememberMe 参数设置 token 和 Cookie 有效期（HTTP Cookie MaxAge 单位为秒，内部会话过期时间为 UTC Unix 毫秒）
	tokenExpire := time.Hour * 24
	cookieMaxAge := 0
	if req.RememberMe {
		tokenExpire = time.Hour * 24 * 30
		cookieMaxAge = int(tokenExpire.Seconds())
	}
	expiresAt := time.Now().Add(tokenExpire).UTC().UnixMilli()

	var (
		user            *models.User
		session         *models.UserSession
		csrfToken       string
		failureReason   string
		internalErr     error
		rehashUpdateErr error
	)
	func() {
		credentialSessionMu.Lock()
		defer credentialSessionMu.Unlock()

		freshUser, userErr := models.GetUserById(snapshotUser.ID)
		if userErr != nil {
			if errors.Is(userErr, gorm.ErrRecordNotFound) {
				failureReason = "password_or_user_invalid"
				return
			}
			internalErr = userErr
			return
		}
		if freshUser == nil || freshUser.ID == 0 ||
			freshUser.Username != snapshotUser.Username ||
			freshUser.Password != snapshotUser.Password ||
			freshUser.TwoFactorEnabled != snapshotUser.TwoFactorEnabled ||
			freshUser.TwoFactorSecret != snapshotUser.TwoFactorSecret {
			failureReason = "password_or_user_invalid"
			return
		}

		if freshUser.IsTwoFactorEnabled() {
			secret, err := helpers.DecryptLocalSecret(freshUser.TwoFactorSecret)
			if err != nil {
				internalErr = err
				return
			}
			if !helpers.ConsumeTOTPCode(totpReplayUserKey(freshUser.ID), secret, strings.TrimSpace(req.TOTPCode), time.Now()) {
				failureReason = "totp_invalid"
				return
			}
		}

		if upgradedPasswordHash != "" {
			result := db.Db.WithContext(c.Request.Context()).Model(&models.User{}).
				Where("id = ? AND password_hash = ?", freshUser.ID, freshUser.Password).
				Update("password_hash", upgradedPasswordHash)
			if result.Error != nil {
				rehashUpdateErr = result.Error
			} else if result.RowsAffected > 0 {
				freshUser.Password = upgradedPasswordHash
			}
		}

		createdSession, createdCSRF, err := models.CreateUserSession(models.CreateUserSessionInput{
			UserID:    freshUser.ID,
			Username:  freshUser.Username,
			UserAgent: c.Request.UserAgent(),
			IPAddress: clientIP,
			ExpiresAt: expiresAt,
		})
		if err != nil {
			internalErr = err
			return
		}
		user = freshUser
		session = createdSession
		csrfToken = createdCSRF
	}()

	if rehashUpdateErr != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("保存升级后的用户密码哈希失败：%v", rehashUpdateErr)
	}
	if internalErr != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "登录暂时不可用，请稍后重试", Cause: internalErr})
		return
	}
	if failureReason != "" {
		defaultLoginRateLimiter.RecordFailure(clientIP, username, failureReason)
		writeLoginFailure(c)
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
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("安全审计：用户登录成功，username=%s ip=%s remember_me=%t", user.Username, clientIP, req.RememberMe)
	}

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
	session, err := models.GetActiveUserSession(loginUser.SessionID, helpers.NowUnixMilli())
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
		if helpers.AppLogger != nil {
			helpers.AppLogger.Infof("安全审计：用户退出登录，username=%s ip=%s", user.Username, httpapi.ClientIP(c))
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

// checkRateLimitOrRespond 在凭据核验前检查限流状态，被锁定时直接返回 HTTP 429。
func checkRateLimitOrRespond(c *gin.Context, clientIP, username, action string) bool {
	if allowed, wait := defaultLoginRateLimiter.Allow(clientIP, username); !allowed {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("%s限流：ip=%s username=%s wait=%s", action, clientIP, username, helpers.FormatDuration(wait))
		}
		writeLoginRateLimited(c, wait)
		return false
	}
	return true
}

// handleRevokedSessionIfNeeded 在锁外密码比对失败后复核当前浏览器会话是否已被并发撤销；
// 若会话已撤销则返回 401 SESSION_INVALID 并清理 Cookie，避免误记限流失败。
func handleRevokedSessionIfNeeded(c *gin.Context, currentUser *models.User, internalMessage string) bool {
	currentSession, ok := CurrentSession(c)
	if !ok {
		return false
	}
	session, err := models.GetActiveUserSession(currentSession.SessionID, helpers.NowUnixMilli())
	if err == nil && session != nil && session.UserID == currentUser.ID {
		return false
	}
	if err == nil || errors.Is(err, gorm.ErrRecordNotFound) {
		clearSessionCookies(c)
		setAuthenticationChallenge(c)
		httpapi.Failure(c, http.StatusUnauthorized, httpapi.Error{Code: ErrorCodeSessionInvalid, Message: "登录会话已失效"})
		return true
	}
	httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: internalMessage, Cause: err})
	return true
}

// verifyCurrentPasswordOutsideLock 在 credentialSessionMu 锁外加载用户快照并执行当前密码 bcrypt 核验。
func verifyCurrentPasswordOutsideLock(
	c *gin.Context,
	currentUser *models.User,
	clientIP string,
	password string,
	action string,
	internalMessage string,
	invalidCode string,
	invalidMessage string,
) (*models.User, string, bool) {
	rateLimitUser := currentUser.Username
	if !checkRateLimitOrRespond(c, clientIP, rateLimitUser, action) {
		return nil, "", false
	}
	snapshotUser, ok := verifyActiveSessionAndLoadUser(c, currentUser, internalMessage)
	if !ok {
		return nil, "", false
	}
	if snapshotUser.Username != rateLimitUser {
		rateLimitUser = snapshotUser.Username
		if !checkRateLimitOrRespond(c, clientIP, rateLimitUser, action) {
			return nil, "", false
		}
	}
	if err := bcrypt.CompareHashAndPassword([]byte(snapshotUser.Password), []byte(password)); err != nil {
		if !errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: internalMessage, Cause: err})
			return nil, "", false
		}
		if handleRevokedSessionIfNeeded(c, currentUser, internalMessage) {
			return nil, "", false
		}
		defaultLoginRateLimiter.RecordFailure(clientIP, rateLimitUser, "password_or_user_invalid")
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: invalidCode, Message: invalidMessage})
		return nil, "", false
	}
	return snapshotUser, rateLimitUser, true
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

	clientIP := httpapi.ClientIP(c)
	snapshotUser, rateLimitUser, ok := verifyCurrentPasswordOutsideLock(
		c,
		currentUser,
		clientIP,
		req.CurrentPassword,
		"修改凭据",
		"修改失败，请稍后重试",
		"CURRENT_PASSWORD_INVALID",
		"当前密码错误",
	)
	if !ok {
		return
	}

	// 在获取全局凭据锁之前预计算新密码的 bcrypt 哈希，避免在锁内执行耗时加密。
	var newPasswordHash string
	if req.NewPassword != "" && req.NewPassword != req.CurrentPassword {
		hash, err := models.HashUserPassword(req.NewPassword)
		if err != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "修改失败，请稍后重试", Cause: err})
			return
		}
		newPasswordHash = hash
	}

	var (
		isChange       bool
		changeErr      error
		failureReason  string
		failureStatus  int
		failurePayload httpapi.Error
		responded      bool
	)
	func() {
		credentialSessionMu.Lock()
		defer credentialSessionMu.Unlock()

		freshUser, ok := verifyActiveSessionAndLoadUser(c, currentUser, "修改失败，请稍后重试")
		if !ok {
			responded = true
			return
		}
		if freshUser.Password != snapshotUser.Password ||
			freshUser.TwoFactorEnabled != snapshotUser.TwoFactorEnabled ||
			freshUser.TwoFactorSecret != snapshotUser.TwoFactorSecret {
			failureReason = "password_or_user_invalid"
			failureStatus = http.StatusBadRequest
			failurePayload = httpapi.Error{Code: "CURRENT_PASSWORD_INVALID", Message: "当前凭据状态已变化，请重新验证"}
			return
		}
		if freshUser.IsTwoFactorEnabled() {
			totpCode := strings.TrimSpace(req.TOTPCode)
			if totpCode == "" {
				failureReason = "totp_invalid"
				failureStatus = http.StatusBadRequest
				failurePayload = httpapi.Error{
					Code:        "TWO_FACTOR_CODE_REQUIRED",
					Message:     "请填写两步验证码",
					FieldErrors: []httpapi.FieldError{{Field: "totp_code", Message: "不能为空"}},
				}
				return
			}
			secret, err := helpers.DecryptLocalSecret(freshUser.TwoFactorSecret)
			if err != nil {
				httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "修改失败，请稍后重试", Cause: err})
				responded = true
				return
			}
			if !helpers.ConsumeTOTPCode(totpReplayUserKey(freshUser.ID), secret, totpCode, time.Now()) {
				failureReason = "totp_invalid"
				failureStatus = http.StatusBadRequest
				failurePayload = httpapi.Error{Code: "TWO_FACTOR_CODE_INVALID", Message: "验证码错误"}
				return
			}
		}

		// freshUser.Password 已确认与锁外校验通过的 snapshotUser.Password 一致，直接以 O(1) 字符串比较判定新旧密码是否相同，锁内零 bcrypt。
		if req.NewPassword != "" && req.NewPassword == req.CurrentPassword {
			changeErr = models.ErrNewPasswordMatchesCurrent
			return
		}

		isChange, changeErr = freshUser.ChangeUsernameAndPasswordHashAndRevokeSessions(req.Username, newPasswordHash)
	}()

	if responded {
		return
	}
	if failureReason != "" {
		defaultLoginRateLimiter.RecordFailure(clientIP, rateLimitUser, failureReason)
		httpapi.Failure(c, failureStatus, failurePayload)
		return
	}
	if changeErr != nil {
		if errors.Is(changeErr, models.ErrNewPasswordMatchesCurrent) || errors.Is(changeErr, models.ErrUserCredentialsUnchanged) {
			httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "CREDENTIALS_UNCHANGED", Message: changeErr.Error(), Cause: changeErr})
			return
		}
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "修改失败，请稍后重试", Cause: changeErr})
		return
	}
	defaultLoginRateLimiter.Reset(clientIP, rateLimitUser)
	if isChange {
		clearSessionCookies(c)
		if helpers.AppLogger != nil {
			helpers.AppLogger.Infof("安全审计：用户凭据已更新，user_id=%d username=%s password_changed=%t ip=%s", currentUser.ID, req.Username, newPasswordHash != "", clientIP)
		}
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
		session, err := models.GetActiveUserSession(currentSession.SessionID, helpers.NowUnixMilli())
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
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("安全审计：已生成两步验证配置草稿，user_id=%d username=%s ip=%s", user.ID, user.Username, httpapi.ClientIP(c))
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

	clientIP := httpapi.ClientIP(c)
	snapshotUser, rateLimitUser, ok := verifyCurrentPasswordOutsideLock(
		c,
		currentUser,
		clientIP,
		req.CurrentPassword,
		"启用两步验证",
		"启用两步验证失败",
		"CURRENT_PASSWORD_INVALID",
		"当前密码错误",
	)
	if !ok {
		return
	}

	var (
		failureReason  string
		failureStatus  int
		failurePayload httpapi.Error
		responded      bool
	)
	func() {
		credentialSessionMu.Lock()
		defer credentialSessionMu.Unlock()

		user, ok := verifyActiveSessionAndLoadUser(c, currentUser, "启用两步验证失败")
		if !ok {
			responded = true
			return
		}
		if user.IsTwoFactorEnabled() {
			httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "TWO_FACTOR_ALREADY_ENABLED", Message: "两步验证已启用"})
			responded = true
			return
		}
		if user.Password != snapshotUser.Password {
			failureReason = "password_or_user_invalid"
			failureStatus = http.StatusBadRequest
			failurePayload = httpapi.Error{Code: "CURRENT_PASSWORD_INVALID", Message: "当前凭据状态已变化，请重新验证"}
			return
		}
		if user.TwoFactorPendingSecret == "" {
			httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "TWO_FACTOR_NOT_PREPARED", Message: "请先生成两步验证密钥"})
			responded = true
			return
		}
		secret, err := helpers.DecryptLocalSecret(user.TwoFactorPendingSecret)
		if err != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "读取两步验证配置失败", Cause: err})
			responded = true
			return
		}
		if !helpers.ConsumeTOTPCode(totpReplayUserKey(user.ID), secret, strings.TrimSpace(req.TOTPCode), time.Now()) {
			failureReason = "totp_invalid"
			failureStatus = http.StatusBadRequest
			failurePayload = httpapi.Error{Code: "TWO_FACTOR_CODE_INVALID", Message: "验证码错误"}
			return
		}
		user.EnableTwoFactor(user.TwoFactorPendingSecret)
		if err := models.SaveUserTwoFactor(user); err != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "启用两步验证失败", Cause: err})
			responded = true
			return
		}
		currentSessionID := ""
		if session, ok := CurrentSession(c); ok {
			currentSessionID = session.SessionID
		}
		if err := models.RevokeOtherUserSessions(currentUser.ID, currentSessionID, "two_factor_changed"); err != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "两步验证已启用，但撤销其他登录会话失败", Cause: err})
			responded = true
			return
		}
	}()

	if responded {
		return
	}
	if failureReason != "" {
		defaultLoginRateLimiter.RecordFailure(clientIP, rateLimitUser, failureReason)
		httpapi.Failure(c, failureStatus, failurePayload)
		return
	}
	defaultLoginRateLimiter.Reset(clientIP, rateLimitUser)
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("安全审计：已启用两步验证，user_id=%d username=%s ip=%s", currentUser.ID, rateLimitUser, clientIP)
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

	clientIP := httpapi.ClientIP(c)
	snapshotUser, rateLimitUser, ok := verifyCurrentPasswordOutsideLock(
		c,
		currentUser,
		clientIP,
		req.Password,
		"关闭两步验证",
		"关闭两步验证失败",
		"TWO_FACTOR_CONFIRMATION_INVALID",
		"关闭两步验证失败",
	)
	if !ok {
		return
	}

	var (
		failureReason  string
		failureStatus  int
		failurePayload httpapi.Error
		responded      bool
	)
	func() {
		credentialSessionMu.Lock()
		defer credentialSessionMu.Unlock()

		user, ok := verifyActiveSessionAndLoadUser(c, currentUser, "关闭两步验证失败")
		if !ok {
			responded = true
			return
		}
		if !user.IsTwoFactorEnabled() {
			httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "TWO_FACTOR_NOT_ENABLED", Message: "关闭两步验证失败"})
			responded = true
			return
		}
		if user.Password != snapshotUser.Password ||
			user.TwoFactorEnabled != snapshotUser.TwoFactorEnabled ||
			user.TwoFactorSecret != snapshotUser.TwoFactorSecret {
			failureReason = "password_or_user_invalid"
			failureStatus = http.StatusBadRequest
			failurePayload = httpapi.Error{Code: "TWO_FACTOR_CONFIRMATION_INVALID", Message: "关闭两步验证失败"}
			return
		}
		secret, err := helpers.DecryptLocalSecret(user.TwoFactorSecret)
		if err != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "关闭两步验证失败", Cause: err})
			responded = true
			return
		}
		if !helpers.ConsumeTOTPCode(totpReplayUserKey(user.ID), secret, strings.TrimSpace(req.TOTPCode), time.Now()) {
			failureReason = "totp_invalid"
			failureStatus = http.StatusBadRequest
			failurePayload = httpapi.Error{Code: "TWO_FACTOR_CONFIRMATION_INVALID", Message: "关闭两步验证失败"}
			return
		}
		user.DisableTwoFactor()
		if err := models.SaveUserTwoFactor(user); err != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "关闭两步验证失败", Cause: err})
			responded = true
			return
		}
		currentSessionID := ""
		if session, ok := CurrentSession(c); ok {
			currentSessionID = session.SessionID
		}
		if err := models.RevokeOtherUserSessions(currentUser.ID, currentSessionID, "two_factor_changed"); err != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "两步验证已关闭，但撤销其他登录会话失败", Cause: err})
			responded = true
			return
		}
	}()

	if responded {
		return
	}
	if failureReason != "" {
		defaultLoginRateLimiter.RecordFailure(clientIP, rateLimitUser, failureReason)
		httpapi.Failure(c, failureStatus, failurePayload)
		return
	}
	defaultLoginRateLimiter.Reset(clientIP, rateLimitUser)
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("安全审计：已关闭两步验证，user_id=%d username=%s ip=%s", currentUser.ID, rateLimitUser, clientIP)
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
