package baidupan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	posixpath "path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
	"qmediasync/internal/validation"
)

const (
	defaultPanBaseURL        = "https://pan.baidu.com"
	defaultPCSBaseURL        = "https://d.pcs.baidu.com"
	defaultUserAgent         = "pan.baidu.com"
	defaultAPITimeout        = 60 * time.Second
	defaultUploadPartTimeout = 5 * time.Minute
	defaultAPIRateLimitQPS   = 3
)

var (
	originalDefaultClient    = http.DefaultClient
	originalDefaultTransport = http.DefaultTransport

	rateLimitMaxRetries     = 3
	rateLimitRetryBaseDelay = 1 * time.Second
	rateLimitRetryMaxDelay  = 60 * time.Second

	defaultConfigMu  sync.RWMutex
	defaultProxyURL  string
	defaultRateLimit = defaultAPIRateLimitQPS
)

// defaultFallbackRoundTripper 在未显式配置代理或自定义 Transport 时兼容通过替换
// http.DefaultClient / http.DefaultTransport 注入 Mock 的外部单测，其余情况复用连接池。
type defaultFallbackRoundTripper struct {
	base http.RoundTripper
}

func (rt defaultFallbackRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return rt.resolve().RoundTrip(req)
}

func (rt defaultFallbackRoundTripper) resolve() http.RoundTripper {
	if http.DefaultClient != originalDefaultClient && http.DefaultClient != nil && http.DefaultClient.Transport != nil {
		return http.DefaultClient.Transport
	}
	if http.DefaultTransport != originalDefaultTransport && http.DefaultTransport != nil {
		return http.DefaultTransport
	}
	if rt.base != nil {
		return rt.base
	}
	return http.DefaultTransport
}

func (rt defaultFallbackRoundTripper) CloseIdleConnections() {
	type idleCloser interface {
		CloseIdleConnections()
	}
	if closer, ok := rt.base.(idleCloser); ok {
		closer.CloseIdleConnections()
	}
}

func newDirectPooledTransport() *http.Transport {
	if dt, ok := originalDefaultTransport.(*http.Transport); ok && dt != nil {
		cloned := dt.Clone()
		cloned.Proxy = nil
		cloned.ResponseHeaderTimeout = cloudkit.DefaultResponseHeaderTimeout
		cloned.IdleConnTimeout = cloudkit.DefaultIdleConnTimeout
		cloned.MaxIdleConnsPerHost = cloudkit.DefaultMaxIdleConnsPerHost
		return cloned
	}
	return &http.Transport{
		Proxy:                 nil,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   cloudkit.DefaultMaxIdleConnsPerHost,
		IdleConnTimeout:       cloudkit.DefaultIdleConnTimeout,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: cloudkit.DefaultResponseHeaderTimeout,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

func newDefaultRoundTripper(proxyURL string) (http.RoundTripper, *http.Transport, error) {
	if strings.TrimSpace(proxyURL) != "" {
		proxyTransport, err := helpers.GetProxyTransport(proxyURL)
		if err != nil {
			return nil, nil, err
		}
		return proxyTransport, proxyTransport, nil
	}
	direct := newDirectPooledTransport()
	return defaultFallbackRoundTripper{base: direct}, direct, nil
}

func newAPILimiter(qps int) *rate.Limiter {
	if qps <= 0 {
		return nil
	}
	burst := max(qps, 5)
	return rate.NewLimiter(rate.Limit(qps), burst)
}

// Client 按请求读取 Token 快照；首次使用后不得复制。
type Client struct {
	mu              sync.RWMutex
	httpClient      *cloudkit.Client
	ownedTransport  *http.Transport
	sharedTransport bool
	panBaseURL      string
	pcsBaseURL      string
	limiter         *rate.Limiter
	accessToken     atomic.Value // 仅存 string；每次请求读取快照，不持锁执行网络请求。
}

// ErrFileAbsent 表示成功的文件详情响应明确返回空数组。
var ErrFileAbsent = errors.New("百度网盘文件详情为空")

type FileListOptions struct {
	Order string
	Desc  *int32
}

// RefreshResponse 解析百度授权中转返回的刷新凭证响应。
type RefreshResponse struct {
	AccessToken      string `json:"access_token"`
	ExpiresIn        int64  `json:"expires_in"`
	RefreshToken     string `json:"refresh_token"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// 百度 OAuth 刷新错误码（字符串），见 https://openauth.baidu.com/doc/appendix.html
const (
	oauthErrorInvalidGrant = "invalid_grant" // Refresh Token 无效或已撤销，需重新授权
	oauthErrorExpiredToken = "expired_token" // Refresh Token 已过期或已使用，需重新授权
)

// OAuthError 百度 OAuth 接口返回的业务错误（字符串错误码）。
type OAuthError struct {
	Code        string
	Description string
}

func (e *OAuthError) Error() string {
	if e.Description == "" {
		return fmt.Sprintf("百度 OAuth 错误：%s", e.Code)
	}
	return fmt.Sprintf("百度 OAuth 错误（%s）：%s", e.Code, e.Description)
}

// IsRefreshTokenDead 判断刷新访问凭证的错误是否表示 refresh_token 已无法继续使用。
// 仅百度明确返回 invalid_grant（无效或已撤销）或 expired_token（已过期）时返回 true；
// 网络错误、响应格式异常和 invalid_client 等配置类错误返回 false，调用方应保留凭据等待下次刷新。
func IsRefreshTokenDead(err error) bool {
	if err == nil {
		return false
	}
	oauthErr, ok := errors.AsType[*OAuthError](err)
	if !ok {
		return false
	}
	switch oauthErr.Code {
	case oauthErrorInvalidGrant, oauthErrorExpiredToken:
		return true
	}
	return false
}

// 刷新访问凭证的请求内重试与已派发取消宽限参数；使用变量便于测试缩短等待。
// 宽限需显著小于 App.Stop() 给全部定时任务的 5 秒收尾总预算，为写库留出余量。
var (
	refreshRetryCount    = 5
	refreshRetryDelay    = 10 * time.Second
	refreshDispatchGrace = 3 * time.Second
)

const maxOAuthRefreshResponseBytes int64 = 1 << 20

var refreshTokenHTTPClient = &http.Client{
	Timeout:   60 * time.Second,
	Transport: newDirectPooledTransport(),
}

// authServerURL 供单元测试覆写百度 OAuth 刷新中转地址；留空时动态读取 helpers.CurrentAuthServer()。
var authServerURL string

func resolvedAuthServerURL() string {
	if override := strings.TrimSpace(authServerURL); override != "" {
		return override
	}
	return helpers.CurrentAuthServer()
}

// RefreshToken 通过授权中转刷新百度网盘访问凭证。
func RefreshToken(accountId uint, refreshToken string) (*RefreshResponse, error) {
	return RefreshTokenContext(context.Background(), accountId, refreshToken)
}

// withRefreshDispatchGrace 为已派发的单次刷新请求提供有界取消宽限。
func withRefreshDispatchGrace(ctx context.Context, grace time.Duration) (context.Context, func()) {
	if grace <= 0 || ctx == nil {
		return ctx, func() {}
	}
	return cloudkit.WithDispatchGrace(ctx, grace)
}

func doRefreshTokenAttempt(ctx context.Context, oauthURL string) (body []byte, retryable bool, err error) {
	reqCtx, cleanup := withRefreshDispatchGrace(ctx, refreshDispatchGrace)
	defer cleanup()

	req, reqErr := http.NewRequestWithContext(reqCtx, http.MethodGet, oauthURL, nil)
	if reqErr != nil {
		return nil, false, helpers.URLRequestErrorForLog(reqErr)
	}
	resp, err := refreshTokenHTTPClient.Do(req)
	if err != nil {
		return nil, true, helpers.URLRequestErrorForLog(err)
	}
	defer resp.Body.Close()

	body, ioErr := io.ReadAll(io.LimitReader(resp.Body, maxOAuthRefreshResponseBytes+1))
	if ioErr != nil {
		return nil, true, helpers.URLRequestErrorForLog(ioErr)
	}
	if int64(len(body)) > maxOAuthRefreshResponseBytes {
		return nil, false, fmt.Errorf("百度刷新访问凭证响应体超过最大限制")
	}
	return body, false, nil
}

// RefreshTokenContext 支持生命周期取消的百度网盘访问凭证刷新。
func RefreshTokenContext(ctx context.Context, accountId uint, refreshToken string) (*RefreshResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 生成 state 参数
	type stateData struct {
		Time         int64  `json:"time"`
		RefreshToken string `json:"refresh_token"`
	}
	stateObj := stateData{
		Time:         time.Now().Unix(),
		RefreshToken: refreshToken,
	}
	stateJson, _ := json.Marshal(stateObj)
	stateEncoded, err := helpers.Encrypt(string(stateJson))
	if err != nil {
		return nil, err
	}
	// 构建授权 URL
	authServerUrl := fmt.Sprintf("%s/baidupan/oauth-url", strings.TrimRight(resolvedAuthServerURL(), "/"))
	// 注意：redirect_uri 需要与百度开放平台配置一致
	oauthUrl := fmt.Sprintf("%s?action=refresh&state=%s", authServerUrl, stateEncoded)

	var lastErr error
	for attempt := 0; attempt <= refreshRetryCount; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if attempt > 0 {
			timer := time.NewTimer(refreshRetryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		// 发送 GET 请求并读取完整响应，单次尝试在函数返回时立即清理宽限资源。
		body, retryable, err := doRefreshTokenAttempt(ctx, oauthUrl)
		if err != nil {
			err = helpers.WithLogSecrets(err, stateEncoded)
			if !retryable {
				return nil, err
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// 网络错误（DNS、超时、连接失败）保留凭据，重试
			lastErr = err
			continue
		}
		var refreshResp RefreshResponse
		if jsonErr := json.Unmarshal(body, &refreshResp); jsonErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// 非 JSON 响应（如网关错误页）重试，不回显原始响应正文。
			lastErr = fmt.Errorf("百度刷新访问凭证响应格式异常")
			continue
		}
		if refreshResp.Error != "" {
			// OAuth 业务错误不重试，交由调用方按错误码分流
			return nil, &OAuthError{Code: refreshResp.Error, Description: refreshResp.ErrorDescription}
		}
		if refreshResp.AccessToken == "" || refreshResp.ExpiresIn <= 0 {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// 缺少有效凭据字段的异常响应重试
			lastErr = fmt.Errorf("百度刷新访问凭证响应缺少有效凭据字段")
			continue
		}
		if refreshResp.RefreshToken == "" {
			// 中转未返回新 refresh_token 时沿用旧值，避免清空仍有效的凭据
			refreshResp.RefreshToken = refreshToken
		}
		// 设置新的访问凭证
		return &refreshResp, nil
	}
	return nil, lastErr
}

// 全局账号客户端缓存
var cachedClients = cloudkit.NewAccountCache[*Client]()

// NewBaiDuPanClient 获取或创建共享客户端；命中缓存时使用新 accessToken 覆盖已有凭据。
func NewBaiDuPanClient(accountId uint, accessToken string) *Client {
	return cachedClients.Upsert(
		accountId,
		func(client *Client) {
			client.SetAuthToken(accessToken)
		},
		func() *Client {
			return newBaiDuPanClient(accessToken)
		},
	)
}

// GetCachedClient 获取账号共享客户端；缓存命中时直接返回原实例，绝不用旧快照覆盖缓存凭据。
func GetCachedClient(accountID uint, accessToken string) *Client {
	return cachedClients.GetOrCreate(accountID, func() *Client {
		return newBaiDuPanClient(accessToken)
	})
}

// EvictClient 从共享缓存移除指定账号的百度网盘客户端，并在锁外关闭其空闲 HTTP 连接。
func EvictClient(accountID uint) {
	if evicted, ok := cachedClients.Evict(accountID); ok && evicted != nil {
		_ = evicted.Close()
	}
}

var (
	preloadHTTPClient *cloudkit.Client
	preloadPool       *http.Transport
	preloadProxyURL   string
)

func newPreloadHTTPClient(rt http.RoundTripper) *cloudkit.Client {
	hc, _ := cloudkit.NewClient(cloudkit.ClientConfig{
		UserAgent: defaultUserAgent,
		Timeout:   defaultAPITimeout,
		Transport: rt,
		DefaultHeaders: map[string]string{
			"Accept": "application/json; charset=UTF-8",
		},
	})
	return hc
}

func sharedPreloadHTTPClient() *cloudkit.Client {
	defaultConfigMu.RLock()
	if preloadHTTPClient != nil && preloadProxyURL == defaultProxyURL {
		hc := preloadHTTPClient
		defaultConfigMu.RUnlock()
		return hc
	}
	defaultConfigMu.RUnlock()

	defaultConfigMu.Lock()
	if preloadHTTPClient != nil && preloadProxyURL == defaultProxyURL {
		hc := preloadHTTPClient
		defaultConfigMu.Unlock()
		return hc
	}
	proxyURL := defaultProxyURL
	rt, pool, err := newDefaultRoundTripper(proxyURL)
	if err != nil {
		// 默认代理配置已在 SetHTTPProxy 校验，此处仅作防御兜底。
		pool = newDirectPooledTransport()
		rt = defaultFallbackRoundTripper{base: pool}
		proxyURL = ""
	}
	oldPool := preloadPool
	hc := newPreloadHTTPClient(rt)
	preloadHTTPClient = hc
	preloadPool = pool
	preloadProxyURL = proxyURL
	defaultConfigMu.Unlock()

	if oldPool != nil && oldPool != pool {
		oldPool.CloseIdleConnections()
	}
	return hc
}

// NewPreloadClient 创建专用于播放预加载的轻量客户端，复用共享连接池（默认直连且不走环境代理）且不进入账号缓存。
// Close() 不会关闭共享连接池，避免单次预加载结束误伤并发连接。
func NewPreloadClient(accessToken string) *Client {
	client := &Client{
		httpClient:      sharedPreloadHTTPClient(),
		sharedTransport: true,
		panBaseURL:      defaultPanBaseURL,
		pcsBaseURL:      defaultPCSBaseURL,
	}
	client.SetAuthToken(accessToken)
	return client
}

// NewBaiDuPanClientWithToken 创建不进入共享缓存的客户端，用于在授权凭据写入账号前验证新授权。
func NewBaiDuPanClientWithToken(accessToken string) *Client {
	return newBaiDuPanClient(accessToken)
}

func newBaiDuPanClient(accessToken string) *Client {
	defaultConfigMu.RLock()
	proxyURL := defaultProxyURL
	qps := defaultRateLimit
	defaultConfigMu.RUnlock()

	rt, ownedTransport, err := newDefaultRoundTripper(proxyURL)
	if err != nil {
		// 默认代理配置已在 SetHTTPProxy 校验，此处仅作防御兜底。
		ownedTransport = newDirectPooledTransport()
		rt = defaultFallbackRoundTripper{base: ownedTransport}
	}
	httpClient, _ := cloudkit.NewClient(cloudkit.ClientConfig{
		UserAgent: defaultUserAgent,
		Timeout:   defaultAPITimeout,
		Transport: rt,
		DefaultHeaders: map[string]string{
			"Accept": "application/json; charset=UTF-8",
		},
	})
	client := &Client{
		httpClient:     httpClient,
		ownedTransport: ownedTransport,
		panBaseURL:     defaultPanBaseURL,
		pcsBaseURL:     defaultPCSBaseURL,
		limiter:        newAPILimiter(qps),
	}
	client.SetAuthToken(accessToken)
	return client
}

// SetHTTPProxy 更新全局默认出站代理并热更新所有已缓存客户端与共享预加载客户端；代理无效时返回错误且不回退直连。
func SetHTTPProxy(proxyURL string) error {
	trimmed := strings.TrimSpace(proxyURL)
	var (
		nextPreloadRT   http.RoundTripper
		nextPreloadPool *http.Transport
	)
	if trimmed != "" {
		var err error
		nextPreloadRT, nextPreloadPool, err = newDefaultRoundTripper(trimmed)
		if err != nil {
			return err
		}
	}

	var oldPreloadPool *http.Transport
	defaultConfigMu.Lock()
	proxyChanged := defaultProxyURL != trimmed
	defaultProxyURL = trimmed
	if preloadHTTPClient != nil && proxyChanged {
		if trimmed == "" {
			direct := newDirectPooledTransport()
			nextPreloadRT = defaultFallbackRoundTripper{base: direct}
			nextPreloadPool = direct
		}
		oldPreloadPool = preloadPool
		preloadHTTPClient = newPreloadHTTPClient(nextPreloadRT)
		preloadPool = nextPreloadPool
		preloadProxyURL = trimmed
		nextPreloadPool = nil
	}
	defaultConfigMu.Unlock()

	if oldPreloadPool != nil {
		oldPreloadPool.CloseIdleConnections()
	}
	if nextPreloadPool != nil {
		nextPreloadPool.CloseIdleConnections()
	}

	var firstErr error
	cachedClients.ForEach(func(_ uint, client *Client) {
		if err := client.SetHTTPProxy(trimmed); err != nil && firstErr == nil {
			firstErr = err
		}
	})
	return firstErr
}

// SetAPIRateLimit 更新全局默认 API 速率限制（QPS）并热更新所有已缓存客户端。
// 传入 <= 0 时自动回退到默认值（3 QPS），避免配置异常意外关闭全局限流。
func SetAPIRateLimit(qps int) {
	if qps <= 0 {
		qps = defaultAPIRateLimitQPS
	}
	defaultConfigMu.Lock()
	defaultRateLimit = qps
	defaultConfigMu.Unlock()

	cachedClients.ForEach(func(_ uint, client *Client) {
		client.SetAPIRateLimit(qps)
	})
}

// CurrentAPIRateLimit 返回当前全局生效的默认 API 速率限制（QPS）。
func CurrentAPIRateLimit() int {
	defaultConfigMu.RLock()
	qps := defaultRateLimit
	defaultConfigMu.RUnlock()
	if qps <= 0 {
		return defaultAPIRateLimitQPS
	}
	return qps
}

func UpdateToken(accountId uint, accessToken string) {
	if client, exists := cachedClients.Get(accountId); exists {
		client.SetAuthToken(accessToken)
	}
}

// UpdateTokenIfCurrent 仅当缓存客户端仍持有预期令牌时更新 access token。
func UpdateTokenIfCurrent(accountId uint, expectedAccessToken string, accessToken string) bool {
	client, exists := cachedClients.Get(accountId)
	if !exists {
		return false
	}
	return client.accessToken.CompareAndSwap(expectedAccessToken, accessToken)
}

// SetAuthToken 原子更新访问凭据，允许与请求和条件刷新并发调用。
func (c *Client) SetAuthToken(accessToken string) {
	c.accessToken.Store(accessToken)
}

func (c *Client) getAccessToken() string {
	if c == nil {
		return ""
	}
	accessToken, _ := c.accessToken.Load().(string)
	return accessToken
}

// AuthenticateDlink 为百度网盘文件直链补齐当前 access_token 查询参数（若已包含则原样返回）。
func (c *Client) AuthenticateDlink(dlink string) string {
	dlink = strings.TrimSpace(dlink)
	if dlink == "" {
		return ""
	}
	token := c.getAccessToken()
	if token == "" {
		return dlink
	}
	if parsed, err := url.Parse(dlink); err == nil && parsed.Query().Get("access_token") != "" {
		return dlink
	}
	separator := "?"
	if strings.Contains(dlink, "?") {
		separator = "&"
	}
	return dlink + separator + "access_token=" + url.QueryEscape(token)
}

func (c *Client) swapTransport(rt http.RoundTripper, nextOwned *http.Transport) {
	c.mu.Lock()
	if c.httpClient == nil || c.sharedTransport {
		c.httpClient, _ = cloudkit.NewClient(cloudkit.ClientConfig{
			UserAgent: defaultUserAgent,
			Timeout:   defaultAPITimeout,
			Transport: rt,
			DefaultHeaders: map[string]string{
				"Accept": "application/json; charset=UTF-8",
			},
		})
		old := c.ownedTransport
		c.ownedTransport = nextOwned
		c.sharedTransport = false
		c.mu.Unlock()
		if old != nil && old != nextOwned && http.RoundTripper(old) != rt {
			old.CloseIdleConnections()
		}
		return
	}
	hc := c.httpClient
	old := c.ownedTransport
	c.ownedTransport = nextOwned
	hc.SetTransport(rt)
	c.mu.Unlock()

	if old != nil && old != nextOwned && http.RoundTripper(old) != rt {
		old.CloseIdleConnections()
	}
}

// SetTransport 替换当前客户端底层传输实现；传入 nil 时恢复默认直连传输。
func (c *Client) SetTransport(rt http.RoundTripper) {
	if rt == nil {
		direct := newDirectPooledTransport()
		c.swapTransport(defaultFallbackRoundTripper{base: direct}, direct)
		return
	}
	c.swapTransport(rt, nil)
}

// SetHTTPProxy 为当前客户端配置出站代理；无效代理地址返回错误且保持原传输不变。
func (c *Client) SetHTTPProxy(proxyURL string) error {
	rt, ownedTransport, err := newDefaultRoundTripper(proxyURL)
	if err != nil {
		return err
	}
	c.swapTransport(rt, ownedTransport)
	return nil
}

// SetAPIRateLimit 配置当前客户端的 API 请求速率上限（QPS）；传入 <= 0 禁用限流。
func (c *Client) SetAPIRateLimit(qps int) {
	c.mu.Lock()
	c.limiter = newAPILimiter(qps)
	c.mu.Unlock()
}

// SetBaseURLs 覆盖网盘主站与 PCS 上传的基础地址，空值保持现有配置不变。
func (c *Client) SetBaseURLs(panBaseURL, pcsBaseURL string) {
	c.mu.Lock()
	if trimmed := strings.TrimRight(strings.TrimSpace(panBaseURL), "/"); trimmed != "" {
		c.panBaseURL = trimmed
	}
	if trimmed := strings.TrimRight(strings.TrimSpace(pcsBaseURL), "/"); trimmed != "" {
		c.pcsBaseURL = trimmed
	}
	c.mu.Unlock()
}

// Close 释放客户端持有的空闲连接资源；共享预加载连接池不由单个客户端实例关闭。
func (c *Client) Close() error {
	c.mu.RLock()
	hc := c.httpClient
	shared := c.sharedTransport
	c.mu.RUnlock()
	if shared {
		return nil
	}
	if hc != nil {
		return hc.Close()
	}
	return nil
}

func (c *Client) ensureHTTPClient() *cloudkit.Client {
	c.mu.RLock()
	hc := c.httpClient
	c.mu.RUnlock()
	if hc != nil {
		return hc
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.httpClient == nil {
		direct := newDirectPooledTransport()
		c.ownedTransport = direct
		c.httpClient, _ = cloudkit.NewClient(cloudkit.ClientConfig{
			UserAgent: defaultUserAgent,
			Timeout:   defaultAPITimeout,
			Transport: defaultFallbackRoundTripper{base: direct},
			DefaultHeaders: map[string]string{
				"Accept": "application/json; charset=UTF-8",
			},
		})
	}
	return c.httpClient
}

func (c *Client) getPanBaseURL() string {
	c.mu.RLock()
	base := c.panBaseURL
	c.mu.RUnlock()
	if base == "" {
		return defaultPanBaseURL
	}
	return base
}

func (c *Client) getPCSBaseURL() string {
	c.mu.RLock()
	base := c.pcsBaseURL
	c.mu.RUnlock()
	if base == "" {
		return defaultPCSBaseURL
	}
	return base
}

func (c *Client) waitRateLimit(ctx context.Context) error {
	c.mu.RLock()
	limiter := c.limiter
	c.mu.RUnlock()
	if limiter == nil {
		return nil
	}
	return limiter.Wait(ctx)
}

func sanitizeBaiduRequestURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	sanitized := *u
	sanitized.User = nil
	sanitized.Fragment = ""
	if method := u.Query().Get("method"); method != "" {
		q := url.Values{}
		q.Set("method", method)
		sanitized.RawQuery = q.Encode()
	} else {
		sanitized.RawQuery = ""
	}
	return sanitized.String()
}

type baiduErrorEnvelope struct {
	Errmsg    string          `json:"errmsg"`
	Errno     int64           `json:"errno"`
	ErrorCode int64           `json:"error_code"`
	ErrorMsg  string          `json:"error_msg"`
	Info      json.RawMessage `json:"info"`
}

func (e baiduErrorEnvelope) effectiveError() (int64, string) {
	if e.Errno != 0 {
		return e.Errno, e.Errmsg
	}
	if e.ErrorCode != 0 {
		return e.ErrorCode, e.ErrorMsg
	}
	return 0, ""
}

func classifyBaiduErrno(statusCode int, errno int64, errmsg string, retryAfter time.Duration) error {
	msg := errmsg
	if msg == "" {
		var ok bool
		msg, ok = ErrorMap[errno]
		if !ok {
			msg = fmt.Sprintf("未知错误码 %d", errno)
		}
	}
	if isTokenErrno(errno) {
		// 凭证类错误不影响 refresh_token，等待定时任务刷新后自动恢复
		return &TokenInvalidError{Errno: errno, Detail: msg}
	}
	return &APIError{
		HTTPStatus: statusCode,
		Errno:      errno,
		Message:    msg,
		RetryAfter: retryAfter,
	}
}

func (c *Client) classifyResponse(
	reqMethod string,
	reqURL *url.URL,
	statusCode int,
	header http.Header,
	body []byte,
	isFileManager bool,
	hasData bool,
	token string,
) error {
	retryAfter := cloudkit.ParseRetryAfter(header.Get("Retry-After"), time.Now())
	if statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices {
		var env baiduErrorEnvelope
		_ = json.Unmarshal(body, &env)
		if errno, errmsg := env.effectiveError(); errno != 0 {
			return classifyBaiduErrno(statusCode, errno, errmsg, retryAfter)
		}
		return &APIError{
			HTTPStatus: statusCode,
			RetryAfter: retryAfter,
		}
	}

	sanitizedURL := sanitizeBaiduRequestURL(reqURL)
	if helpers.BaiduPanLog != nil {
		helpers.BaiduPanLog.SensitiveDebugText(fmt.Sprintf("百度 SDK 请求响应：%s %s", reqMethod, sanitizedURL), string(body), token)
	}

	var respBody baiduErrorEnvelope
	if err := json.Unmarshal(body, &respBody); err != nil {
		return err
	}

	// 文件管理的顶层成功不代表每个条目成功；其他接口的 info 保持原有语义。
	if isFileManager {
		var envelope struct {
			Errno *int64          `json:"errno"`
			Info  json.RawMessage `json:"info"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil || envelope.Errno == nil {
			return fmt.Errorf("百度网盘文件管理响应缺少明确状态")
		}
		if *envelope.Errno == 0 && len(envelope.Info) > 0 {
			var items []struct {
				Errno *int64 `json:"errno"`
			}
			if err := json.Unmarshal(envelope.Info, &items); err != nil || items == nil {
				return fmt.Errorf("百度网盘文件管理逐项响应无效")
			}
			for _, item := range items {
				if item.Errno == nil {
					return fmt.Errorf("百度网盘文件管理逐项状态缺失")
				}
			}
		}
	}
	if isFileManager && respBody.Errno == 0 && len(respBody.Info) > 0 {
		var items []baiduErrorEnvelope
		if err := json.Unmarshal(respBody.Info, &items); err != nil {
			return err
		}
		for _, item := range items {
			if itemErrno, _ := item.effectiveError(); itemErrno != 0 {
				respBody = item
				break
			}
		}
	}

	errno, errmsg := respBody.effectiveError()
	if errno != 0 {
		return classifyBaiduErrno(statusCode, errno, errmsg, retryAfter)
	}

	if !hasData && !isFileManager {
		if helpers.BaiduPanLog != nil {
			helpers.BaiduPanLog.Errorf("百度 SDK 请求失败：响应数据为空")
		}
		return fmt.Errorf("百度网盘响应数据为空")
	}
	return nil
}

// handleError 供直接解析 *http.Response 的内部测试和兼容路径使用。
func (c *Client) handleError(err error, resp *http.Response, respData any) error {
	if err != nil {
		return err
	}
	if resp == nil || resp.Body == nil {
		return fmt.Errorf("百度网盘响应为空")
	}
	defer resp.Body.Close()

	body, ioErr := io.ReadAll(resp.Body)
	if ioErr != nil {
		return ioErr
	}
	var (
		reqMethod     string
		reqURL        *url.URL
		isFileManager bool
	)
	if resp.Request != nil {
		reqMethod = resp.Request.Method
		reqURL = resp.Request.URL
		if reqURL != nil {
			isFileManager = reqURL.Query().Get("method") == "filemanager"
		}
	}
	return c.classifyResponse(reqMethod, reqURL, resp.StatusCode, resp.Header, body, isFileManager, respData != nil, c.getAccessToken())
}

func (c *Client) doAPIRequest(
	ctx context.Context,
	baseURL string,
	buildSpec func(accessToken string) cloudkit.RequestSpec,
	timeout time.Duration,
	allowRateLimitRetry bool,
	isFileManager bool,
) (*cloudkit.Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	hc := c.ensureHTTPClient()
	maxRetries := 0
	if allowRateLimitRetry {
		maxRetries = max(0, rateLimitMaxRetries)
	}

	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := c.waitRateLimit(ctx); err != nil {
			return nil, err
		}

		token := c.getAccessToken()
		spec := buildSpec(token)
		if !strings.HasPrefix(strings.ToLower(spec.Path), "http://") && !strings.HasPrefix(strings.ToLower(spec.Path), "https://") {
			spec.Path = strings.TrimRight(baseURL, "/") + "/" + strings.TrimLeft(spec.Path, "/")
		}

		opts := cloudkit.WithRetries(0).WithLogSecrets(token)
		if timeout > 0 {
			opts.WithTimeout(timeout)
		}

		resp, err := hc.Do(ctx, spec, opts)
		if err != nil {
			return nil, err
		}

		var (
			reqMethod string
			reqURL    *url.URL
		)
		if resp.Request != nil {
			reqMethod = resp.Request.Method
			reqURL = resp.Request.URL
		}
		checkErr := c.classifyResponse(reqMethod, reqURL, resp.StatusCode, resp.Header, resp.Body, isFileManager, len(resp.Body) > 0, token)
		if checkErr == nil {
			return resp, nil
		}

		if apiErr, ok := errors.AsType[*APIError](checkErr); ok && apiErr.IsRateLimited() && attempt < maxRetries {
			wait := apiErr.RetryAfterDuration()
			if wait <= 0 {
				wait = rateLimitRetryBaseDelay << attempt
			}
			if rateLimitRetryMaxDelay > 0 && wait > rateLimitRetryMaxDelay {
				wait = rateLimitRetryMaxDelay
			}
			if wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				case <-timer.C:
				}
			}
			continue
		}
		return nil, helpers.WithLogSecrets(checkErr, token)
	}
	return nil, fmt.Errorf("百度网盘请求未返回有效结果")
}

func normalizeBaiduPath(raw string) string {
	normalized := strings.ReplaceAll(raw, "\\", "/")
	if normalized == "" {
		return "/"
	}
	if !strings.HasPrefix(normalized, "/") {
		normalized = "/" + normalized
	}
	return posixpath.Clean(normalized)
}

func hasBaiduDotSegment(normalized string) bool {
	for segment := range strings.SplitSeq(normalized, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

// normalizeBaiduMutablePath 校验并规范化文件变更操作的源/目标条目路径，拒绝空路径、"."/".." 路径段与根目录 "/"，同时保留 "/ " 等合法空格名称。
func normalizeBaiduMutablePath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("百度网盘操作路径不能为空")
	}
	slashed := strings.ReplaceAll(raw, "\\", "/")
	if hasBaiduDotSegment(slashed) {
		return "", fmt.Errorf("百度网盘操作路径包含无效路径段")
	}
	normPath := normalizeBaiduPath(slashed)
	if normPath == "/" {
		return "", fmt.Errorf("禁止对百度网盘根目录执行文件变更操作")
	}
	return normPath, nil
}

// normalizeBaiduDestDir 校验并规范化移动或复制的目标目录路径，允许根目录 "/" 与 "/ " 等合法空格目录名，拒绝空路径及 "."/".." 路径段。
func normalizeBaiduDestDir(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("新路径不能为空")
	}
	slashed := strings.ReplaceAll(raw, "\\", "/")
	if hasBaiduDotSegment(slashed) {
		return "", fmt.Errorf("百度网盘目标目录包含无效路径段")
	}
	return normalizeBaiduPath(slashed), nil
}

func validateBaiduNewName(newName string) error {
	if newName == "" {
		return fmt.Errorf("新文件名不能为空")
	}
	if newName == "." || newName == ".." || strings.ContainsAny(newName, "/\\") {
		return fmt.Errorf("新文件名无效")
	}
	return nil
}

type uinfoResponse struct {
	Uk        *int64  `json:"uk,omitempty"`
	BaiduName *string `json:"baidu_name,omitempty"`
	VipType   *int32  `json:"vip_type,omitempty"`
}

func (c *Client) GetUserInfo(ctx context.Context) (*UserInfo, error) {
	resp, err := c.doAPIRequest(ctx, c.getPanBaseURL(), func(token string) cloudkit.RequestSpec {
		return cloudkit.RequestSpec{
			Method: http.MethodGet,
			Path:   "/rest/2.0/xpan/nas",
			Query: url.Values{
				"method":       {"uinfo"},
				"openapi":      {"xpansdk"},
				"access_token": {token},
			},
		}
	}, defaultAPITimeout, true, false)
	if err != nil {
		return nil, err
	}
	var data uinfoResponse
	if err := resp.DecodeJSON(&data); err != nil {
		return nil, err
	}
	return &UserInfo{
		Uk:        data.Uk,
		BaiduName: data.BaiduName,
		VipType:   data.VipType,
	}, nil
}

type quotaResponse struct {
	Used  *int64 `json:"used,omitempty"`
	Total *int64 `json:"total,omitempty"`
}

func (c *Client) GetQuota(ctx context.Context) (*Quota, error) {
	resp, err := c.doAPIRequest(ctx, c.getPanBaseURL(), func(token string) cloudkit.RequestSpec {
		return cloudkit.RequestSpec{
			Method: http.MethodGet,
			Path:   "/api/quota",
			Query: url.Values{
				"openapi":      {"xpansdk"},
				"access_token": {token},
			},
		}
	}, defaultAPITimeout, true, false)
	if err != nil {
		return nil, err
	}
	var data quotaResponse
	if err := resp.DecodeJSON(&data); err != nil {
		return nil, err
	}
	return &Quota{
		Used:  data.Used,
		Total: data.Total,
	}, nil
}

func (c *Client) GetFileList(ctx context.Context, parentPath string, onlyDir int, showEmby int32, start int32, limit int32) ([]*FileInfo, error) {
	return c.GetFileListWithOptions(ctx, parentPath, onlyDir, showEmby, start, limit, FileListOptions{})
}

func (c *Client) GetFileListWithOptions(ctx context.Context, parentPath string, onlyDir int, showEmby int32, start int32, limit int32, options FileListOptions) ([]*FileInfo, error) {
	parentPath = normalizeBaiduPath(parentPath)
	resp, err := c.doAPIRequest(ctx, c.getPanBaseURL(), func(token string) cloudkit.RequestSpec {
		q := url.Values{
			"method":       {"list"},
			"openapi":      {"xpansdk"},
			"access_token": {token},
			"web":          {"1"},
			"dir":          {parentPath},
			"folder":       {strconv.Itoa(onlyDir)},
			"showempty":    {strconv.FormatInt(int64(showEmby), 10)},
			"start":        {strconv.FormatInt(int64(start), 10)},
			"limit":        {strconv.FormatInt(int64(limit), 10)},
		}
		if options.Order != "" {
			q.Set("order", options.Order)
		}
		if options.Desc != nil {
			q.Set("desc", strconv.FormatInt(int64(*options.Desc), 10))
		}
		return cloudkit.RequestSpec{
			Method: http.MethodGet,
			Path:   "/rest/2.0/xpan/file",
			Query:  q,
		}
	}, defaultAPITimeout, true, false)
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("获取百度网盘目录列表失败，目录：%s，错误：%s", parentPath, helpers.SafeLogError(err))
		}
		return nil, err
	}

	var listStatus struct {
		Errno *int32 `json:"errno"`
	}
	if err := json.Unmarshal(resp.Body, &listStatus); err != nil || listStatus.Errno == nil || *listStatus.Errno != 0 {
		return nil, fmt.Errorf("百度网盘目录响应缺少明确成功状态")
	}
	var fileList FileListResponse
	if err := json.Unmarshal(resp.Body, &fileList); err != nil {
		return nil, err
	}
	if fileList.List == nil {
		return nil, fmt.Errorf("百度网盘目录响应缺少完整 list 数组")
	}
	for _, item := range fileList.List {
		if item == nil {
			continue
		}
		if _, err := SafeFileSize(item.Size); err != nil {
			return nil, err
		}
	}
	return fileList.List, nil
}

// GetAllFiles 调用递归接口获取所有文件，必须传入文件修改时间（上一次同步时间，Unix 秒）。
func (c *Client) GetAllFiles(ctx context.Context, parentPath string, start int, limit int, mtime int64) (*FileListAllResponse, error) {
	if helpers.AppLogger != nil {
		var mtimeMs int64
		if mtime > 0 {
			if scaled, ok := helpers.SafeMultiplyInt64(mtime, 1000); ok {
				mtimeMs = scaled
			}
		}
		helpers.AppLogger.Infof("递归获取百度网盘文件列表：父目录：%s，开始：%d，限制：%d，修改时间：%s", parentPath, start, limit, helpers.FormatUnixMilliLogTime(mtimeMs))
	}
	parentPath = normalizeBaiduPath(parentPath)
	resp, err := c.doAPIRequest(ctx, c.getPanBaseURL(), func(token string) cloudkit.RequestSpec {
		q := url.Values{
			"method":       {"listall"},
			"openapi":      {"xpansdk"},
			"access_token": {token},
			"recursion":    {"1"},
			"path":         {parentPath},
			"start":        {strconv.Itoa(start)},
			"limit":        {strconv.Itoa(limit)},
		}
		if mtime > 0 {
			q.Set("mtime", strconv.FormatInt(mtime, 10))
		}
		return cloudkit.RequestSpec{
			Method: http.MethodGet,
			Path:   "/rest/2.0/xpan/multimedia",
			Query:  q,
		}
	}, defaultAPITimeout, true, false)
	if err != nil {
		return nil, err
	}
	var fileList *FileListAllResponse
	if err := json.Unmarshal(resp.Body, &fileList); err != nil {
		return nil, err
	}
	if fileList == nil {
		return nil, fmt.Errorf("百度网盘目录响应为空")
	}
	if fileList.List == nil {
		fileList.List = []*FileListAllItem{}
	}
	for _, item := range fileList.List {
		if item == nil {
			continue
		}
		if _, err := SafeFileSize(item.Size); err != nil {
			return nil, err
		}
	}
	return fileList, nil
}

// GetFileDetails 批量查询多个文件/目录详情（单次 filemetas HTTP 请求，上限 100 个 fs_id）。
func (c *Client) GetFileDetails(ctx context.Context, fileIDs []string, dlink int32) ([]*FileDetail, error) {
	if len(fileIDs) == 0 {
		return nil, nil
	}
	fsidsArr := make([]int64, 0, len(fileIDs))
	seen := make(map[int64]struct{}, len(fileIDs))
	for _, raw := range fileIDs {
		id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("百度网盘批量详情包含无效 fs_id: %q", raw)
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		fsidsArr = append(fsidsArr, id)
	}
	if len(fsidsArr) == 0 || len(fsidsArr) > 100 {
		return nil, fmt.Errorf("百度网盘批量详情数量超限: %d", len(fsidsArr))
	}
	fsidsJson, err := json.Marshal(fsidsArr)
	if err != nil {
		return nil, err
	}
	fsids := string(fsidsJson)
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("批量查询百度网盘文件详情：文件 ID：%s，获取下载链接：%d", fsidsJson, dlink)
	}
	resp, err := c.doAPIRequest(ctx, c.getPanBaseURL(), func(token string) cloudkit.RequestSpec {
		q := url.Values{
			"method":       {"filemetas"},
			"openapi":      {"xpansdk"},
			"access_token": {token},
			"fsids":        {fsids},
		}
		if dlink == 1 {
			q.Set("dlink", "1")
		}
		return cloudkit.RequestSpec{
			Method: http.MethodGet,
			Path:   "/rest/2.0/xpan/multimedia",
			Query:  q,
		}
	}, defaultAPITimeout, true, false)
	if err != nil {
		return nil, err
	}
	var status struct {
		Errno *int64 `json:"errno"`
	}
	if err := json.Unmarshal(resp.Body, &status); err != nil || status.Errno == nil || *status.Errno != 0 {
		return nil, fmt.Errorf("百度网盘详情响应缺少明确成功状态")
	}
	var fileDetail FileDetailResponse
	if err := json.Unmarshal(resp.Body, &fileDetail); err != nil {
		return nil, err
	}
	if fileDetail.List == nil {
		return nil, fmt.Errorf("百度网盘详情响应缺少 list 数组")
	}
	for _, item := range fileDetail.List {
		if item == nil || item.FsID == 0 {
			return nil, fmt.Errorf("百度网盘详情响应条目无效")
		}
		if _, err := SafeFileSize(item.Size); err != nil {
			return nil, err
		}
	}
	return fileDetail.List, nil
}

// GetFileDetail 查询文件详情，也能返回下载链接。
func (c *Client) GetFileDetail(ctx context.Context, fileId string, dlink int32) (*FileDetail, error) {
	fsidsArr := []int64{helpers.StringToInt64(fileId)}
	fsidsJson, err := json.Marshal(fsidsArr)
	if err != nil {
		return nil, err
	}
	fsids := string(fsidsJson)
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("查询百度网盘文件详情：文件 ID：%s，获取下载链接：%d", fsidsJson, dlink)
	}
	resp, err := c.doAPIRequest(ctx, c.getPanBaseURL(), func(token string) cloudkit.RequestSpec {
		q := url.Values{
			"method":       {"filemetas"},
			"openapi":      {"xpansdk"},
			"access_token": {token},
			"fsids":        {fsids},
		}
		if dlink == 1 {
			q.Set("dlink", "1")
		}
		return cloudkit.RequestSpec{
			Method: http.MethodGet,
			Path:   "/rest/2.0/xpan/multimedia",
			Query:  q,
		}
	}, defaultAPITimeout, true, false)
	if err != nil {
		return nil, err
	}
	var status struct {
		Errno *int64 `json:"errno"`
	}
	if err := json.Unmarshal(resp.Body, &status); err != nil || status.Errno == nil || *status.Errno != 0 {
		return nil, fmt.Errorf("百度网盘详情响应缺少明确成功状态")
	}
	var fileDetail FileDetailResponse
	if err := json.Unmarshal(resp.Body, &fileDetail); err != nil {
		return nil, err
	}
	if fileDetail.List == nil {
		return nil, fmt.Errorf("百度网盘详情响应缺少 list 数组")
	}
	if len(fileDetail.List) == 0 {
		return nil, ErrFileAbsent
	}
	if len(fileDetail.List) != 1 || fileDetail.List[0] == nil {
		return nil, fmt.Errorf("百度网盘详情响应条目无效")
	}
	if _, err := SafeFileSize(fileDetail.List[0].Size); err != nil {
		return nil, err
	}
	return fileDetail.List[0], nil
}

// PreloadDownloadError 只公开可记录的分类标量，不携带 URL、响应正文或外部错误文字。
type PreloadDownloadError struct {
	HTTPStatus   int
	Code         int
	RetryAfter   time.Duration
	Risk         bool
	Unauthorized bool
	Transient    bool
}

func (e *PreloadDownloadError) Error() string { return "百度网盘预加载取链未完成" }

type preloadDownloadTransport struct{ base http.RoundTripper }

func (t preloadDownloadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(req)
	if response != nil && response.Body != nil {
		response.Body = &preloadDownloadBody{ReadCloser: response.Body, remaining: 65536}
	}
	return response, err
}

type preloadDownloadBody struct {
	io.ReadCloser
	remaining int64
}

func (b *preloadDownloadBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if int64(len(p)) > b.remaining+1 {
		p = p[:b.remaining+1]
	}
	n, err := b.ReadCloser.Read(p)
	if int64(n) > b.remaining {
		return 0, errors.New("百度网盘预加载响应超限")
	}
	b.remaining -= int64(n)
	return n, err
}

// GetPreloadDownloadURL 使用固定 Token，仅执行一次受限文件元数据请求。
// HTTP 客户端按本次调用独立构造，不能改变普通共享客户端或触发媒体重定向。
func (c *Client) GetPreloadDownloadURL(ctx context.Context, fileID string) (string, error) {
	failure := &PreloadDownloadError{}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	id, err := strconv.ParseUint(fileID, 10, 64)
	token := c.getAccessToken()
	if err != nil || id == 0 || token == "" {
		return "", failure
	}

	baseHTTP := c.ensureHTTPClient().HTTPClient()
	transport := baseHTTP.Transport
	if transport == nil {
		transport = defaultFallbackRoundTripper{base: newDirectPooledTransport()}
	}
	httpClient := &http.Client{
		Transport:     preloadDownloadTransport{base: transport},
		Timeout:       baseHTTP.Timeout,
		Jar:           nil,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	targetURL, err := url.Parse(strings.TrimRight(c.getPanBaseURL(), "/") + "/rest/2.0/xpan/multimedia")
	if err != nil {
		return "", failure
	}
	q := url.Values{
		"method":       {"filemetas"},
		"openapi":      {"xpansdk"},
		"access_token": {token},
		"fsids":        {"[" + strconv.FormatUint(id, 10) + "]"},
		"dlink":        {"1"},
	}
	targetURL.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL.String(), nil)
	if err != nil {
		return "", failure
	}
	req.Header.Set("User-Agent", defaultUserAgent)
	req.Header.Set("Accept", "application/json; UTF-8")
	// 禁止自动解压，未知压缩响应直接拒绝，编码体和解码体都受同一上限约束。
	req.Header.Set("Accept-Encoding", "identity")

	response, requestErr := httpClient.Do(req)
	if ctx.Err() != nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		return "", ctx.Err()
	}
	if response == nil {
		if errors.Is(requestErr, context.Canceled) || errors.Is(requestErr, context.DeadlineExceeded) {
			return "", requestErr
		}
		if dns, ok := errors.AsType[*net.DNSError](requestErr); ok && dns.IsNotFound {
			return "", failure
		}
		if _, ok := errors.AsType[*net.OpError](requestErr); ok {
			failure.Transient = true
		}
		return "", failure
	}
	defer response.Body.Close()

	failure.HTTPStatus = response.StatusCode
	failure.RetryAfter = cloudkit.ParseRetryAfter(response.Header.Get("Retry-After"), time.Now())

	bodyBytes, readErr := io.ReadAll(response.Body)
	var envelope struct {
		Errno *int          `json:"errno"`
		List  []*FileDetail `json:"list"`
	}
	var parseErr error
	if readErr == nil {
		parseErr = json.Unmarshal(bodyBytes, &envelope)
	}
	if envelope.Errno != nil {
		failure.Code = *envelope.Errno
	}
	failure.Risk = response.StatusCode == http.StatusTooManyRequests || failure.Code == 20012 || failure.Code == 31034
	failure.Unauthorized = response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden || isTokenErrno(int64(failure.Code))
	if failure.Risk || failure.Unauthorized {
		return "", failure
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		failure.Transient = failure.Code == 0 && (response.StatusCode == 502 || response.StatusCode == 503 || response.StatusCode == 504)
		return "", failure
	}
	if requestErr != nil || readErr != nil || parseErr != nil ||
		(response.Header.Get("Content-Encoding") != "" && response.Header.Get("Content-Encoding") != "identity") ||
		envelope.Errno == nil || failure.Code != 0 || len(envelope.List) != 1 || envelope.List[0] == nil {
		return "", failure
	}
	file := envelope.List[0]
	if _, sizeErr := SafeFileSize(file.Size); sizeErr != nil {
		return "", failure
	}
	if file.IsDir != 0 || file.FsID != id || validation.DownloadProxyURL("url", file.Dlink) != nil {
		return "", failure
	}
	download, err := url.Parse(file.Dlink)
	if err != nil || download.User != nil || download.Fragment != "" {
		return "", failure
	}
	host := strings.ToLower(strings.TrimSuffix(download.Hostname(), "."))
	if host != "d.pcs.baidu.com" && host != "baidupcs.com" && !strings.HasSuffix(host, ".baidupcs.com") {
		return "", failure
	}
	separator := "?"
	if strings.Contains(file.Dlink, "?") {
		separator = "&"
	}
	return file.Dlink + separator + "access_token=" + url.QueryEscape(token), nil
}

func (c *Client) Mkdir(ctx context.Context, path string) error {
	if path == "" {
		return fmt.Errorf("路径不能为空")
	}
	path = normalizeBaiduPath(path)
	_, err := c.doAPIRequest(ctx, c.getPanBaseURL(), func(token string) cloudkit.RequestSpec {
		return cloudkit.RequestSpec{
			Method: http.MethodPost,
			Path:   "/rest/2.0/xpan/file",
			Query: url.Values{
				"method":       {"create"},
				"openapi":      {"xpansdk"},
				"access_token": {token},
			},
			FormBody: url.Values{
				"path":  {path},
				"isdir": {"1"},
				"rtype": {"0"},
			},
		}
	}, defaultAPITimeout, false, false)
	return err
}

func (c *Client) Del(ctx context.Context, pathes []string) error {
	if len(pathes) == 0 {
		return fmt.Errorf("文件列表不能为空")
	}
	newPathes := make([]string, 0, len(pathes))
	for _, path := range pathes {
		normPath, err := normalizeBaiduMutablePath(path)
		if err != nil {
			return err
		}
		newPathes = append(newPathes, normPath)
	}
	fileList, err := json.Marshal(newPathes)
	if err != nil {
		return err
	}
	return c.fileManagerRequest(ctx, "delete", string(fileList), "")
}

// CalculateChunkSizeByFileSize 按百度网盘会员等级上限计算单分片大小（4 MiB / 16 MiB / 32 MiB）。
func CalculateChunkSizeByFileSize(fileSize int64) int64 {
	// <= 4 GiB，4 MiB 分片
	if fileSize <= 4*1024*1024*1024 {
		return 4 * 1024 * 1024
	}
	// <= 10 GiB，16 MiB 分片
	if fileSize <= 10*1024*1024*1024 {
		return 16 * 1024 * 1024
	}
	// <= 20 GiB，32 MiB 分片
	if fileSize <= 20*1024*1024*1024 {
		return 32 * 1024 * 1024
	}
	return 0
}

type precreateInfo struct {
	FsID  *int64  `json:"fs_id,omitempty"`
	Path  *string `json:"path,omitempty"`
	Size  *int64  `json:"size,omitempty"`
	Md5   *string `json:"md5,omitempty"`
	Mtime *int64  `json:"mtime,omitempty"`
	Ctime *int64  `json:"ctime,omitempty"`
	Isdir *int32  `json:"isdir,omitempty"`
}

type precreateResponse struct {
	Errno      *int64         `json:"errno,omitempty"`
	Path       *string        `json:"path,omitempty"`
	UploadID   *string        `json:"uploadid,omitempty"`
	ReturnType *int32         `json:"return_type,omitempty"`
	BlockList  *[]int         `json:"block_list,omitempty"`
	Info       *precreateInfo `json:"info,omitempty"`
	RequestID  *int64         `json:"request_id,omitempty"`
}

type fileCreateResponse struct {
	Errno          *int64  `json:"errno,omitempty"`
	FsID           *int64  `json:"fs_id,omitempty"`
	Md5            *string `json:"md5,omitempty"`
	Mtime          *int64  `json:"mtime,omitempty"`
	Ctime          *int64  `json:"ctime,omitempty"`
	Path           *string `json:"path,omitempty"`
	ServerFilename *string `json:"server_filename,omitempty"`
	Size           *int64  `json:"size,omitempty"`
	Category       *int32  `json:"category,omitempty"`
	Isdir          *int32  `json:"isdir,omitempty"`
}

func (c *Client) preCreateRequest(ctx context.Context, remotePath string, size int64, blockListJSON string) (*precreateResponse, error) {
	resp, err := c.doAPIRequest(ctx, c.getPanBaseURL(), func(token string) cloudkit.RequestSpec {
		return cloudkit.RequestSpec{
			Method: http.MethodPost,
			Path:   "/rest/2.0/xpan/file",
			Query: url.Values{
				"method":       {"precreate"},
				"openapi":      {"xpansdk"},
				"access_token": {token},
			},
			FormBody: url.Values{
				"path":       {remotePath},
				"size":       {strconv.FormatInt(size, 10)},
				"isdir":      {"0"},
				"autoinit":   {"1"},
				"block_list": {blockListJSON},
				"rtype":      {"2"},
			},
		}
	}, defaultAPITimeout, false, false)
	if err != nil {
		return nil, err
	}
	var preResp precreateResponse
	if err := resp.DecodeJSON(&preResp); err != nil {
		return nil, err
	}
	return &preResp, nil
}

// preCreate 预上传本地文件并计算分片 MD5。
func (c *Client) preCreate(ctx context.Context, localPath string, remotePath string) (*precreateResponse, *helpers.FileChunkMD5Result, error) {
	stat, err := os.Stat(localPath)
	if err != nil {
		return nil, nil, fmt.Errorf("本地文件不存在")
	}
	size := stat.Size()
	chunkSize := CalculateChunkSizeByFileSize(size)
	if chunkSize <= 0 {
		return nil, nil, fmt.Errorf("文件大小超出最大支持范围")
	}
	chunkMD5, err := helpers.CalculateFileChunkMD5(localPath, chunkSize)
	if err != nil {
		return nil, nil, fmt.Errorf("计算文件分片 MD5 失败")
	}
	chunkMD5sJson, err := json.Marshal(chunkMD5.ChunkMD5s)
	if err != nil {
		return nil, nil, fmt.Errorf("将 ChunkMD5.ChunkMD5s 转为 JSON 失败")
	}
	chunkMD5s := string(chunkMD5sJson)
	chunkMD5.ChunkMD5sJsonStr = chunkMD5s

	preResp, err := c.preCreateRequest(ctx, remotePath, size, chunkMD5s)
	if err != nil {
		return nil, nil, err
	}
	return preResp, chunkMD5, nil
}

func (c *Client) uploadPart(
	ctx context.Context,
	localFile *os.File,
	fileName string,
	remotePath string,
	uploadID string,
	seqNum int,
	offset int64,
	chunkLen int64,
) error {
	var headerBuf bytes.Buffer
	mw := multipart.NewWriter(&headerBuf)
	if _, err := mw.CreateFormFile("file", fileName); err != nil {
		return fmt.Errorf("构建分片表单头失败：%w", err)
	}
	contentType := mw.FormDataContentType()
	headerBytes := headerBuf.Bytes()
	trailerBytes := []byte("\r\n--" + mw.Boundary() + "--\r\n")
	contentLength := int64(len(headerBytes)) + chunkLen + int64(len(trailerBytes))

	_, err := c.doAPIRequest(ctx, c.getPCSBaseURL(), func(token string) cloudkit.RequestSpec {
		return cloudkit.RequestSpec{
			Method: http.MethodPost,
			Path:   "/rest/2.0/pcs/superfile2",
			Query: url.Values{
				"method":       {"upload"},
				"openapi":      {"xpansdk"},
				"access_token": {token},
				"partseq":      {strconv.Itoa(seqNum)},
				"path":         {remotePath},
				"uploadid":     {uploadID},
				"type":         {"tmpfile"},
			},
			Headers: http.Header{
				"Accept": {"text/html;charset=utf8"},
			},
			ContentType:   contentType,
			ContentLength: contentLength,
			GetBody: func() (io.ReadCloser, error) {
				section := io.NewSectionReader(localFile, offset, chunkLen)
				return io.NopCloser(io.MultiReader(
					bytes.NewReader(headerBytes),
					section,
					bytes.NewReader(trailerBytes),
				)), nil
			},
		}
	}, defaultUploadPartTimeout, true, false)
	return err
}

func (c *Client) createFileRequest(ctx context.Context, remotePath string, size int64, uploadID string, blockListJSON string) (*fileCreateResponse, error) {
	resp, err := c.doAPIRequest(ctx, c.getPanBaseURL(), func(token string) cloudkit.RequestSpec {
		return cloudkit.RequestSpec{
			Method: http.MethodPost,
			Path:   "/rest/2.0/xpan/file",
			Query: url.Values{
				"method":       {"create"},
				"openapi":      {"xpansdk"},
				"access_token": {token},
			},
			FormBody: url.Values{
				"path":       {remotePath},
				"isdir":      {"0"},
				"size":       {strconv.FormatInt(size, 10)},
				"uploadid":   {uploadID},
				"block_list": {blockListJSON},
				"rtype":      {"2"},
			},
		}
	}, defaultAPITimeout, false, false)
	if err != nil {
		return nil, err
	}
	var createResp fileCreateResponse
	if err := resp.DecodeJSON(&createResp); err != nil {
		return nil, err
	}
	return &createResp, nil
}

// Upload 流式分片上传本地文件到百度网盘，支持 return_type == 2 秒传短路与 >= 2 GiB int64 文件大小。
func (c *Client) Upload(ctx context.Context, localPath string, remotePath string) (*UploadResult, error) {
	normRemotePath, err := normalizeBaiduMutablePath(remotePath)
	if err != nil {
		return nil, err
	}
	remotePath = normRemotePath
	preResp, chunkMD5, err := c.preCreate(ctx, localPath, remotePath)
	if err != nil {
		return nil, fmt.Errorf("预上传失败：%w", err)
	}
	if preResp == nil {
		return nil, fmt.Errorf("预上传响应为空")
	}
	// return_type == 2 表示云端已存在同内容文件（秒传命中），无需分片上传和 create。
	if preResp.ReturnType != nil && *preResp.ReturnType == 2 {
		result := &UploadResult{Path: preResp.Path}
		if preResp.Info != nil {
			result.FsId = preResp.Info.FsID
			result.Md5 = preResp.Info.Md5
			if preResp.Info.Path != nil {
				result.Path = preResp.Info.Path
			}
			result.Size = preResp.Info.Size
			if preResp.Info.Mtime != nil {
				mtime := *preResp.Info.Mtime
				result.Mtime = &mtime
			}
		}
		return result, nil
	}

	if preResp.BlockList != nil && len(*preResp.BlockList) > 0 {
		if preResp.UploadID == nil || *preResp.UploadID == "" {
			return nil, fmt.Errorf("预上传响应缺少 uploadid")
		}
		localFile, err := os.Open(localPath)
		if err != nil {
			return nil, fmt.Errorf("打开本地文件失败：%w", err)
		}
		defer localFile.Close()

		fileName := filepath.Base(localPath)
		for _, seqNum := range *preResp.BlockList {
			if seqNum < 0 {
				return nil, fmt.Errorf("上传文件分片 %d 失败：无效的分片序号", seqNum)
			}
			offset := int64(seqNum) * chunkMD5.ChunkSize
			if (chunkMD5.FileSize > 0 && offset >= chunkMD5.FileSize) || (chunkMD5.FileSize == 0 && seqNum > 0) {
				return nil, fmt.Errorf("上传文件分片 %d 失败：分片偏移越界", seqNum)
			}
			chunkLen := min(chunkMD5.ChunkSize, chunkMD5.FileSize-offset)
			if chunkLen < 0 {
				chunkLen = 0
			}
			if err := c.uploadPart(ctx, localFile, fileName, remotePath, *preResp.UploadID, seqNum, offset, chunkLen); err != nil {
				return nil, fmt.Errorf("上传文件分片 %d 失败：%w", seqNum, err)
			}
		}
	}

	uploadID := ""
	if preResp.UploadID != nil {
		uploadID = *preResp.UploadID
	}
	createResp, err := c.createFileRequest(ctx, remotePath, chunkMD5.FileSize, uploadID, chunkMD5.ChunkMD5sJsonStr)
	if err != nil {
		return nil, fmt.Errorf("创建文件失败：%w", err)
	}
	return &UploadResult{
		FsId:  createResp.FsID,
		Md5:   createResp.Md5,
		Mtime: createResp.Mtime,
		Path:  createResp.Path,
		Size:  createResp.Size,
	}, nil
}

// PathExists 判断远端路径是否存在。
func (c *Client) PathExists(ctx context.Context, path string) (bool, error) {
	if path == "" {
		return false, fmt.Errorf("路径不能为空")
	}
	_, err := c.GetFileList(ctx, path, 0, 1, 0, 1)
	if err != nil {
		return false, err
	}
	return true, nil
}

// FileExists 查询文件是否存在并返回对应条目。
func (c *Client) FileExists(ctx context.Context, path string) (*FileInfo, error) {
	if path == "" {
		return nil, fmt.Errorf("路径不能为空")
	}
	normPath := normalizeBaiduPath(path)
	parentPath := posixpath.Dir(normPath)
	fileName := posixpath.Base(normPath)
	start := 0
	for {
		fsList, err := c.GetFileList(ctx, parentPath, 0, 1, int32(start), 1000)
		if err != nil {
			return nil, err
		}
		for _, file := range fsList {
			if file.ServerFilename == fileName {
				return file, nil
			}
		}
		if len(fsList) < 1000 {
			break
		}
		start += 1000
	}
	return nil, nil
}

type ReNameItem struct {
	Path    string `json:"path"`
	NewName string `json:"newname"`
}

type MoveOrCopyItem struct {
	Path    string `json:"path"`
	Dest    string `json:"dest"`
	NewName string `json:"newname"`
}

func (c *Client) fileManagerRequest(ctx context.Context, opera string, fileListJSON string, ondup string) error {
	_, err := c.doAPIRequest(ctx, c.getPanBaseURL(), func(token string) cloudkit.RequestSpec {
		form := url.Values{
			"async":    {"0"},
			"filelist": {fileListJSON},
		}
		if ondup != "" {
			form.Set("ondup", ondup)
		}
		return cloudkit.RequestSpec{
			Method: http.MethodPost,
			Path:   "/rest/2.0/xpan/file",
			Query: url.Values{
				"method":       {"filemanager"},
				"opera":        {opera},
				"openapi":      {"xpansdk"},
				"access_token": {token},
			},
			FormBody: form,
		}
	}, defaultAPITimeout, false, true)
	return err
}

// Rename 重命名单个文件或目录。
// path：包含文件名的完整路径；newName：新文件名。
func (c *Client) Rename(ctx context.Context, path string, newName string) error {
	normPath, err := normalizeBaiduMutablePath(path)
	if err != nil {
		return err
	}
	if err := validateBaiduNewName(newName); err != nil {
		return err
	}
	oldName := posixpath.Base(normPath)
	if oldName == newName {
		return nil
	}
	fileList := []ReNameItem{
		{
			Path:    normPath,
			NewName: newName,
		},
	}
	fileListStr, err := json.Marshal(fileList)
	if err != nil {
		return fmt.Errorf("将 fileList 转为 JSON 失败：%w", err)
	}
	return c.fileManagerRequest(ctx, "rename", string(fileListStr), "fail")
}

// RenameBatch 批量重命名文件或目录。
func (c *Client) RenameBatch(ctx context.Context, fileList []ReNameItem) error {
	if len(fileList) == 0 {
		return fmt.Errorf("文件列表不能为空")
	}
	normalized := make([]ReNameItem, 0, len(fileList))
	for _, item := range fileList {
		normPath, err := normalizeBaiduMutablePath(item.Path)
		if err != nil {
			return err
		}
		if err := validateBaiduNewName(item.NewName); err != nil {
			return err
		}
		item.Path = normPath
		normalized = append(normalized, item)
	}
	fileListStr, err := json.Marshal(normalized)
	if err != nil {
		return fmt.Errorf("将 fileList 转为 JSON 失败：%w", err)
	}
	return c.fileManagerRequest(ctx, "rename", string(fileListStr), "fail")
}

// Move 移动单个文件或目录；若 newName 不等于旧文件名则同时改名。
// path：包含文件名的完整路径；newPath：新路径，不包含文件名。
func (c *Client) Move(ctx context.Context, path string, newPath string, newName string) error {
	normPath, err := normalizeBaiduMutablePath(path)
	if err != nil {
		return err
	}
	normDestDir, err := normalizeBaiduDestDir(newPath)
	if err != nil {
		return err
	}
	if err := validateBaiduNewName(newName); err != nil {
		return err
	}
	normSrcDir := posixpath.Dir(normPath)
	oldName := posixpath.Base(normPath)
	if normSrcDir == normDestDir && oldName == newName {
		return nil
	}
	fileList := []MoveOrCopyItem{
		{
			Path:    normPath,
			Dest:    normDestDir,
			NewName: newName,
		},
	}
	fileListStr, err := json.Marshal(fileList)
	if err != nil {
		return fmt.Errorf("将 fileList 转为 JSON 失败：%w", err)
	}
	return c.fileManagerRequest(ctx, "move", string(fileListStr), "fail")
}

// MoveBatch 批量移动文件或目录。
func (c *Client) MoveBatch(ctx context.Context, fileList []MoveOrCopyItem) error {
	if len(fileList) == 0 {
		return fmt.Errorf("文件列表不能为空")
	}
	newFileList := make([]MoveOrCopyItem, 0, len(fileList))
	for _, item := range fileList {
		normPath, err := normalizeBaiduMutablePath(item.Path)
		if err != nil {
			return err
		}
		normDestDir, err := normalizeBaiduDestDir(item.Dest)
		if err != nil {
			return err
		}
		if err := validateBaiduNewName(item.NewName); err != nil {
			return err
		}
		item.Path = normPath
		item.Dest = normDestDir
		newFileList = append(newFileList, item)
	}
	fileListStr, err := json.Marshal(newFileList)
	if err != nil {
		return fmt.Errorf("将 fileList 转为 JSON 失败：%w", err)
	}
	if helpers.BaiduPanLog != nil {
		helpers.BaiduPanLog.Debugf("移动文件列表：%s", string(fileListStr))
	}
	return c.fileManagerRequest(ctx, "move", string(fileListStr), "fail")
}

// Copy 复制单个文件或目录。
// path：包含文件名的完整路径；newPath：新路径，不包含文件名。
func (c *Client) Copy(ctx context.Context, path string, newPath string) error {
	normPath, err := normalizeBaiduMutablePath(path)
	if err != nil {
		return err
	}
	normDestDir, err := normalizeBaiduDestDir(newPath)
	if err != nil {
		return err
	}
	oldName := posixpath.Base(normPath)
	if err := validateBaiduNewName(oldName); err != nil {
		return err
	}
	fileList := []MoveOrCopyItem{
		{
			Path:    normPath,
			Dest:    normDestDir,
			NewName: oldName,
		},
	}
	fileListStr, err := json.Marshal(fileList)
	if err != nil {
		return fmt.Errorf("将 fileList 转为 JSON 失败：%w", err)
	}
	return c.fileManagerRequest(ctx, "copy", string(fileListStr), "fail")
}

// CopyBatch 批量复制文件或目录。
func (c *Client) CopyBatch(ctx context.Context, fileList []MoveOrCopyItem) error {
	if len(fileList) == 0 {
		return fmt.Errorf("文件列表不能为空")
	}
	newFileList := make([]MoveOrCopyItem, 0, len(fileList))
	for _, item := range fileList {
		normPath, err := normalizeBaiduMutablePath(item.Path)
		if err != nil {
			return err
		}
		normDestDir, err := normalizeBaiduDestDir(item.Dest)
		if err != nil {
			return err
		}
		if err := validateBaiduNewName(item.NewName); err != nil {
			return err
		}
		item.Path = normPath
		item.Dest = normDestDir
		newFileList = append(newFileList, item)
	}
	fileListStr, err := json.Marshal(newFileList)
	if err != nil {
		return fmt.Errorf("将 fileList 转为 JSON 失败：%w", err)
	}
	return c.fileManagerRequest(ctx, "copy", string(fileListStr), "fail")
}
