package controllers

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
)

// 请求错误码独立于 HTTP 状态和历史业务 code，供客户端稳定分类。
const (
	ErrorCodeAuthenticationRequired = "AUTHENTICATION_REQUIRED"
	ErrorCodeAuthenticationInvalid  = "AUTHENTICATION_INVALID"
	ErrorCodeSessionInvalid         = "SESSION_INVALID"
	ErrorCodeRequestOriginInvalid   = "REQUEST_ORIGIN_INVALID"
	ErrorCodeCSRFTokenInvalid       = "CSRF_TOKEN_INVALID"
	ErrorCodeForbidden              = "FORBIDDEN"
)

const (
	apiKeyLastUsedThrottleWindow     = 30 * time.Second
	apiKeyLastUsedThrottleMaxEntries = 1024
	userSessionTouchIntervalMs       = 60_000
)

type apiKeyLastUsedEntry struct {
	keyHash      string
	lastUsedNano int64
}

type apiKeyLastUsedThrottle struct {
	mu      sync.RWMutex
	entries map[uint]apiKeyLastUsedEntry
	window  time.Duration
	now     func() time.Time
}

func newAPIKeyLastUsedThrottle(window time.Duration) *apiKeyLastUsedThrottle {
	return &apiKeyLastUsedThrottle{
		entries: make(map[uint]apiKeyLastUsedEntry),
		window:  window,
		now:     time.Now,
	}
}

// allow 按 API Key 粒度执行内存时间窗节流：首次使用立即放行，窗口内重复鉴权直接跳过多余异步写库。
func (t *apiKeyLastUsedThrottle) allow(apiKeyID uint, keyHash string) bool {
	t.mu.RLock()
	window := t.window
	nowFn := t.now
	if nowFn == nil {
		nowFn = time.Now
	}
	nowNano := nowFn().UnixNano()
	windowNano := window.Nanoseconds()
	if windowNano <= 0 {
		t.mu.RUnlock()
		return true
	}
	if entry, ok := t.entries[apiKeyID]; ok && entry.keyHash == keyHash &&
		nowNano >= entry.lastUsedNano && nowNano-entry.lastUsedNano < windowNano {
		t.mu.RUnlock()
		return false
	}
	t.mu.RUnlock()

	t.mu.Lock()
	defer t.mu.Unlock()
	windowNano = t.window.Nanoseconds()
	if windowNano <= 0 {
		return true
	}
	if t.now != nil {
		nowNano = t.now().UnixNano()
	} else {
		nowNano = time.Now().UnixNano()
	}
	if entry, ok := t.entries[apiKeyID]; ok && entry.keyHash == keyHash &&
		nowNano >= entry.lastUsedNano && nowNano-entry.lastUsedNano < windowNano {
		return false
	}
	if len(t.entries) >= apiKeyLastUsedThrottleMaxEntries {
		t.pruneLocked(nowNano, windowNano)
	}
	t.entries[apiKeyID] = apiKeyLastUsedEntry{
		keyHash:      keyHash,
		lastUsedNano: nowNano,
	}
	return true
}

func (t *apiKeyLastUsedThrottle) pruneLocked(nowNano, windowNano int64) {
	for id, entry := range t.entries {
		if nowNano < entry.lastUsedNano || nowNano-entry.lastUsedNano >= windowNano {
			delete(t.entries, id)
		}
	}
	if len(t.entries) >= apiKeyLastUsedThrottleMaxEntries {
		clear(t.entries)
	}
}

func (t *apiKeyLastUsedThrottle) reset() {
	t.mu.Lock()
	clear(t.entries)
	t.window = apiKeyLastUsedThrottleWindow
	t.now = time.Now
	t.mu.Unlock()
}

var defaultAPIKeyLastUsedThrottle = newAPIKeyLastUsedThrottle(apiKeyLastUsedThrottleWindow)

func resetAPIKeyLastUsedThrottleForTest() {
	defaultAPIKeyLastUsedThrottle.reset()
}

var runAuthBackgroundTask = func(fn func()) {
	go fn()
}

// JWTAuthMiddleware 基于 JWT 的认证中间件，用于验证用户是否登录。
func JWTAuthMiddleware() func(c *gin.Context) {
	return func(c *gin.Context) {
		apiKey := apiKeyFromRequest(c)
		if apiKey != "" {
			if !authenticateAPIKey(c, apiKey) {
				c.Abort()
				return
			}
			c.Next()
			return
		}

		if !authenticateCookieSession(c) {
			c.Abort()
			return
		}
		if !validateCSRF(c) {
			c.Abort()
			return
		}
		c.Next()
	}
}

// RequireSessionAuthMiddleware 限制高危管理接口仅允许网页登录会话执行，拒绝 API Key 或非会话请求。
func RequireSessionAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if CurrentAuthMethod(c) != authMethodSession {
			c.Header("Cache-Control", "no-store, private")
			httpapi.Failure(c, http.StatusForbidden, httpapi.Error{
				Code:    ErrorCodeForbidden,
				Message: "此操作仅允许网页登录会话执行，不支持使用 API Key",
			})
			c.Abort()
			return
		}
		c.Next()
	}
}

// 凭据拒绝与存储故障使用不同的 HTTP 状态和会话语义。
func writeAuthenticationFailure(c *gin.Context, err error, code, message string) {
	c.Header("Cache-Control", "no-store, private")
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "认证服务暂时不可用，请稍后重试", Cause: err})
		return
	}
	setAuthenticationChallenge(c)
	httpapi.Failure(c, http.StatusUnauthorized, httpapi.Error{Code: code, Message: message, Cause: err})
}

func apiKeyFromRequest(c *gin.Context) string {
	apiKey := c.Request.Header.Get(apiKeyHeaderName)
	if apiKey == "" {
		apiKey = c.Query("api_key")
	}
	return apiKey
}

func authenticateAPIKey(c *gin.Context, apiKey string) bool {
	apiKeyModel, err := models.ValidateAPIKey(apiKey)
	if err != nil || apiKeyModel == nil {
		writeAuthenticationFailure(c, err, ErrorCodeAuthenticationInvalid, "API Key 无效")
		return false
	}
	user, err := models.GetUserById(apiKeyModel.UserID)
	if err != nil || user == nil || user.ID == 0 {
		writeAuthenticationFailure(c, err, ErrorCodeAuthenticationInvalid, "API Key 无效")
		return false
	}
	SetCurrentUser(c, user, authMethodAPIKey)
	if defaultAPIKeyLastUsedThrottle.allow(apiKeyModel.ID, apiKeyModel.KeyHash) {
		if targetDB := db.Db; targetDB != nil {
			logger := helpers.AppLogger
			runAuthBackgroundTask(func() {
				if err := apiKeyModel.UpdateLastUsedAtWithDB(targetDB); err != nil {
					logger.Errorf("更新 API Key 最后使用时间失败：%v", err)
				}
			})
		}
	}
	return true
}

func authenticateCookieSession(c *gin.Context) bool {
	cookie, err := c.Request.Cookie(authCookieName)
	if err != nil || cookie.Value == "" {
		writeAuthenticationFailure(c, nil, ErrorCodeAuthenticationRequired, "登录凭证不存在")
		return false
	}
	loginUser, err := ValidateJWT(cookie.Value)
	if err != nil {
		writeAuthenticationFailure(c, nil, ErrorCodeAuthenticationInvalid, "登录凭证无效")
		return false
	}
	now := helpers.NowUnixMilli()
	session, err := models.GetActiveUserSession(loginUser.SessionID, now)
	if err != nil || session == nil || session.UserID != loginUser.ID {
		writeAuthenticationFailure(c, err, ErrorCodeSessionInvalid, "登录会话已失效")
		return false
	}
	user, err := models.GetUserById(loginUser.ID)
	if err != nil || user == nil || user.ID == 0 {
		writeAuthenticationFailure(c, err, ErrorCodeAuthenticationInvalid, "登录用户不存在")
		return false
	}
	SetCurrentUser(c, user, authMethodSession)
	SetCurrentSession(c, session)
	if now-session.LastSeenAt >= userSessionTouchIntervalMs {
		if targetDB := db.Db; targetDB != nil {
			sessionID := session.SessionID
			runAuthBackgroundTask(func() {
				_ = models.TouchUserSessionWithDB(targetDB, sessionID, now)
			})
		}
	}
	return true
}

func Cors() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" {
			c.Header("Vary", "Origin")
		}
		if origin != "" && originAllowed(c, origin) {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Access-Control-Allow-Methods", "POST, GET, OPTIONS, PUT, DELETE,UPDATE")
			c.Header("Access-Control-Allow-Headers", "Authorization, X-API-Key, Prefer, Idempotency-Key, Content-Length, X-CSRF-Token, X-Restore-Receipt, Token, session, X_Requested_With, Accept, Origin, Host, Connection, Accept-Encoding, Accept-Language, DNT, X-CustomHeader, Keep-Alive, User-Agent, X-Requested-With, If-Modified-Since, Cache-Control, Content-Type, Pragma")
			c.Header("Access-Control-Expose-Headers", "Content-Length, Access-Control-Allow-Origin, Access-Control-Allow-Headers,Cache-Control,Content-Language,Content-Type,Expires,Last-Modified,Pragma,FooBar,Retry-After,WWW-Authenticate,Location,Preference-Applied")
			c.Header("Access-Control-Max-Age", "172800")
			c.Header("Access-Control-Allow-Credentials", "true")
		}
		if c.Request.Method == http.MethodOptions {
			c.Writer.Header().Del("Allow")
			c.AbortWithStatus(http.StatusOK)
			return
		}
		c.Next()
	}
}
