package emby

import (
	"container/list"
	"io"
	"net/http"
	"regexp"
	"sync"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/proxy/emby302/constant"
	"qmediasync/internal/proxy/emby302/util/https"
	"qmediasync/internal/proxy/emby302/util/logs"
	"qmediasync/internal/proxy/emby302/util/strs"
	"qmediasync/internal/proxy/emby302/util/urls"

	"github.com/gin-gonic/gin"
)

// AuthUri 鉴权地址
//
// 通过此 URI 可以判断客户端传递的 api_key 是否被 Emby 服务器认可
const AuthUri = "/emby/Auth/Keys"

const (
	apiKeyCacheTTL        = 10 * time.Minute
	apiKeyCacheMaxEntries = 4096
	authRespBodyMaxBytes  = 1 << 20 // 1 MiB
)

// ApiKeyType 标记 Emby 支持的不同 api_key 传递方式
type ApiKeyType string

const (
	Query  ApiKeyType = "query"  // query 参数中的 api_key
	Header ApiKeyType = "header" // 请求头中的 Authorization
)

const (
	QueryApiKeyName    = "api_key"
	QueryTokenName     = "X-Emby-Token"
	HeaderAuthName     = "Authorization"
	HeaderFullAuthName = "X-Emby-Authorization"
)

const UnauthorizedResp = "Access token is invalid or expired."

// AuthorizationTokenExtractReg 匹配 Authorization 头中 Token 字段
var AuthorizationTokenExtractReg = regexp.MustCompile(`(?i)token="([^"]+)"`)

type apiKeyCacheEntry struct {
	key       string
	expiresAt time.Time
}

type apiKeyCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	maxSize int
	now     func() time.Time
	entries map[string]*list.Element
	order   list.List
}

func (c *apiKeyCache) currentNow() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *apiKeyCache) currentTTL() time.Duration {
	if c.ttl > 0 {
		return c.ttl
	}
	return apiKeyCacheTTL
}

func (c *apiKeyCache) currentMaxSize() int {
	if c.maxSize > 0 {
		return c.maxSize
	}
	return apiKeyCacheMaxEntries
}

func (c *apiKeyCache) get(key string) bool {
	if key == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.entries[key]
	if !ok {
		return false
	}
	entry := elem.Value.(*apiKeyCacheEntry)
	now := c.currentNow()
	if !now.Before(entry.expiresAt) {
		c.order.Remove(elem)
		delete(c.entries, key)
		return false
	}
	c.order.MoveToFront(elem)
	return true
}

func (c *apiKeyCache) set(key string) {
	if key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*list.Element)
	}
	now := c.currentNow()
	expiresAt := now.Add(c.currentTTL())
	if elem, ok := c.entries[key]; ok {
		entry := elem.Value.(*apiKeyCacheEntry)
		entry.expiresAt = expiresAt
		c.order.MoveToFront(elem)
		return
	}
	maxSize := c.currentMaxSize()
	if len(c.entries) >= maxSize {
		for back := c.order.Back(); back != nil; {
			prev := back.Prev()
			entry := back.Value.(*apiKeyCacheEntry)
			if !now.Before(entry.expiresAt) {
				c.order.Remove(back)
				delete(c.entries, entry.key)
			}
			back = prev
		}
		for len(c.entries) >= maxSize {
			back := c.order.Back()
			if back == nil {
				break
			}
			entry := back.Value.(*apiKeyCacheEntry)
			c.order.Remove(back)
			delete(c.entries, entry.key)
		}
	}
	elem := c.order.PushFront(&apiKeyCacheEntry{key: key, expiresAt: expiresAt})
	c.entries[key] = elem
}

func abortAuth(c *gin.Context, status int) {
	if c.Request != nil && c.Request.Method == http.MethodHead {
		c.AbortWithStatus(status)
		return
	}
	c.String(status, "鉴权失败")
	c.Abort()
}

// ApiKeyChecker 对指定 API 进行鉴权
//
// 该中间件会将客户端传递的 api_key 发送给 Emby 服务器。如果 Emby 未返回 2xx 或 403,
// 说明该 api_key 未通过校验或上游鉴权不可用, 阻断客户端请求。
func (upstream *Session) ApiKeyChecker() gin.HandlerFunc {

	patterns := []*regexp.Regexp{
		regexp.MustCompile(constant.Reg_ResourceStream),
		regexp.MustCompile(constant.Reg_PlaybackInfo),
		regexp.MustCompile(constant.Reg_ItemDownload),
		regexp.MustCompile(constant.Reg_ItemSyncDownload),
		regexp.MustCompile(constant.Reg_ProxyPlaylist),
		regexp.MustCompile(constant.Reg_ProxyTs),
		regexp.MustCompile(constant.Reg_ProxySubtitle),
		regexp.MustCompile(constant.Reg_ShowEpisodes),
		regexp.MustCompile(constant.Reg_UserItems),
	}

	return func(c *gin.Context) {
		if c == nil || c.Request == nil {
			return
		}

		// 1 先判断当前请求的 URI 是否需要校验，公开路由直接放行
		targetURI := c.Request.RequestURI
		if targetURI == "" && c.Request.URL != nil {
			targetURI = c.Request.URL.RequestURI()
		}
		needCheck := false
		for _, pattern := range patterns {
			if pattern.MatchString(targetURI) {
				needCheck = true
				break
			}
		}
		if !needCheck {
			return
		}

		// 2 取出 api_key，缺失凭据时直接拒绝
		kType, kName, apiKey := getApiKey(c)
		if strs.AnyEmpty(apiKey) {
			abortAuth(c, http.StatusUnauthorized)
			return
		}

		// 3 如果该 key 在有效缓存内, 跳过校验
		if upstream.validApiKeys.get(apiKey) {
			return
		}

		// 4 发出请求验证 api_key
		u := upstream.Origin + AuthUri
		var header http.Header
		if kType == Query {
			u = urls.AppendArgs(u, kName, apiKey)
		} else {
			header = make(http.Header)
			header.Set(kName, apiKey)
		}
		resp, err := https.Get(u).Client(upstream.Client).Context(c.Request.Context()).Header(header).Do()
		if err != nil {
			logs.Error("鉴权失败: %v", err)
			abortAuth(c, http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()

		// 5 按上游状态码严格收敛：仅 2xx 与 403 放行并缓存；401 返回 401；其余状态或读取异常返回 502
		if resp.StatusCode == http.StatusUnauthorized {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, authRespBodyMaxBytes))
			abortAuth(c, http.StatusUnauthorized)
			return
		}
		isAllowed := (resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices) ||
			resp.StatusCode == http.StatusForbidden
		if !isAllowed {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, authRespBodyMaxBytes))
			logs.Error("鉴权上游返回异常状态码: %d", resp.StatusCode)
			abortAuth(c, http.StatusBadGateway)
			return
		}

		bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, authRespBodyMaxBytes+1))
		if err != nil {
			logs.Error("鉴权中间件读取源服务器响应失败: %v", err)
			abortAuth(c, http.StatusBadGateway)
			return
		}
		if len(bodyBytes) > authRespBodyMaxBytes {
			logs.Error("鉴权中间件响应体超过大小上限 %s", helpers.FormatBytes(authRespBodyMaxBytes))
			abortAuth(c, http.StatusBadGateway)
			return
		}

		// 6 校验通过, 加入信任缓存
		upstream.validApiKeys.set(apiKey)
	}
}

// getApiKey 获取请求中的 api_key 信息
func getApiKey(c *gin.Context) (keyType ApiKeyType, keyName string, apiKey string) {
	if c == nil {
		return Query, "", ""
	}

	keyName = QueryApiKeyName
	keyType = Query
	apiKey = c.Query(keyName)
	if strs.AllNotEmpty(apiKey) {
		return
	}

	keyName = QueryTokenName
	apiKey = c.Query(keyName)
	if strs.AllNotEmpty(apiKey) {
		return
	}

	keyType = Header
	apiKey = c.GetHeader(keyName)
	if strs.AllNotEmpty(apiKey) {
		if AuthorizationTokenExtractReg.MatchString(apiKey) {
			keyType = Query
			keyName = QueryTokenName
			apiKey = AuthorizationTokenExtractReg.FindStringSubmatch(apiKey)[1]
		}
		return
	}

	keyName = HeaderAuthName
	apiKey = c.GetHeader(keyName)
	if strs.AllNotEmpty(apiKey) {
		if AuthorizationTokenExtractReg.MatchString(apiKey) {
			keyType = Query
			keyName = QueryTokenName
			apiKey = AuthorizationTokenExtractReg.FindStringSubmatch(apiKey)[1]
		}
		return
	}

	keyName = HeaderFullAuthName
	apiKey = c.GetHeader(keyName)
	if strs.AllNotEmpty(apiKey) {
		if AuthorizationTokenExtractReg.MatchString(apiKey) {
			keyType = Query
			keyName = QueryTokenName
			apiKey = AuthorizationTokenExtractReg.FindStringSubmatch(apiKey)[1]
		}
		return
	}

	return
}
