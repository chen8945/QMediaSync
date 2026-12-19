package openlist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
)

const maxRetryAfterDelay = 60 * time.Second

// ErrTokenExpired 表示访问凭证失效，或既有认证恢复后仍无法继续请求。
var ErrTokenExpired = errors.New("token expired")

var (
	openlistTestRetryDelayOverride     atomic.Int64
	openlistTestUploadTaskPollOverride atomic.Pointer[[]time.Duration]
)

// OverrideRetryDelayForTest 仅供测试缩短 OpenList 请求重试退避间隔，返回还原函数。
func OverrideRetryDelayForTest(delay time.Duration) func() {
	prev := openlistTestRetryDelayOverride.Swap(int64(delay))
	return func() {
		openlistTestRetryDelayOverride.Store(prev)
	}
}

// OverrideDefaultUploadTaskPollIntervalsForTest 仅供测试覆盖默认异步上传任务轮询间隔，返回还原函数。
func OverrideDefaultUploadTaskPollIntervalsForTest(intervals []time.Duration) func() {
	var next *[]time.Duration
	if len(intervals) > 0 {
		copied := append([]time.Duration(nil), intervals...)
		next = &copied
	}
	prev := openlistTestUploadTaskPollOverride.Swap(next)
	return func() {
		openlistTestUploadTaskPollOverride.Store(prev)
	}
}

type statusSinkContextKey struct{}

// statusObserverTransport 在流式读取响应体失败前记录真实 HTTP 状态码，确保日志保留 HTTP 状态诊断。
type statusObserverTransport struct {
	base http.RoundTripper
}

func (t statusObserverTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if resp != nil {
		if sink, ok := req.Context().Value(statusSinkContextKey{}).(*atomic.Int32); ok && sink != nil {
			sink.Store(int32(resp.StatusCode))
		}
	}
	return resp, err
}

func (t statusObserverTransport) CloseIdleConnections() {
	type idleCloser interface {
		CloseIdleConnections()
	}
	if closer, ok := t.base.(idleCloser); ok {
		closer.CloseIdleConnections()
	}
}

func newDirectPooledTransport() *http.Transport {
	if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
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

func newObservedRoundTripper(proxyURL string) (http.RoundTripper, *http.Transport, error) {
	if strings.TrimSpace(proxyURL) != "" {
		proxyTransport, err := helpers.GetProxyTransport(proxyURL)
		if err != nil {
			return nil, nil, err
		}
		return statusObserverTransport{base: proxyTransport}, proxyTransport, nil
	}
	direct := newDirectPooledTransport()
	return statusObserverTransport{base: direct}, direct, nil
}

func newRateLimiter(qps int) *rate.Limiter {
	if qps <= 0 {
		return nil
	}
	return rate.NewLimiter(rate.Limit(qps), qps)
}

var (
	defaultConfigMu   sync.RWMutex
	defaultProxyURL   string
	defaultQPS        int
	defaultMaxRetries = DEFAULT_MAX_RETRIES
	defaultRetryDelay = DEFAULT_RETRY_DELAY * time.Second
)

// Client OpenList 客户端。
// 共享后通过 NewClient / GetCachedClient 和 Token 方法读写配置，避免直接访问可变字段。
type Client struct {
	AccountId               uint
	BaseUrl                 string
	Username                string
	Password                string
	AccessToken             string
	httpClient              *cloudkit.Client
	ownedTransport          *http.Transport
	stateMu                 sync.RWMutex
	limiter                 *rate.Limiter
	defaultMaxRetries       int
	defaultRetryDelay       time.Duration
	uploadTaskPollIntervals []time.Duration
	uploadTaskStallTimeout  time.Duration
	refreshGroup            singleflight.Group
}

// APIStatusError 表示 OpenList 返回了非 2xx HTTP 状态码或非 200 业务码。
type APIStatusError struct {
	HTTPStatus   int
	BusinessCode int
	Message      string
}

// Error 返回可读的状态异常说明，保持既有错误日志格式。
func (e *APIStatusError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.BusinessCode != 0 {
		return fmt.Sprintf("OpenList 业务状态异常：%d", e.BusinessCode)
	}
	return fmt.Sprintf("OpenList HTTP 状态异常：%d", e.HTTPStatus)
}

// IsForbidden 判断是否为 OpenList 权限不足错误（HTTP 403 或业务码 403）。
func (e *APIStatusError) IsForbidden() bool {
	return e != nil && (e.HTTPStatus == http.StatusForbidden || e.BusinessCode == http.StatusForbidden)
}

// IsNotFound 判断是否为 OpenList 资源或任务不存在错误（HTTP 404 或业务码 404）。
func (e *APIStatusError) IsNotFound() bool {
	return e != nil && (e.HTTPStatus == http.StatusNotFound || e.BusinessCode == http.StatusNotFound)
}

// 全局账号客户端缓存
var cachedClients = cloudkit.NewAccountCache[*Client]()

// NewClient 获取或创建共享客户端；命中缓存时使用新配置覆盖既有凭据，供账号创建/更新后立即生效。
func NewClient(accountId uint, url, username, password, accessToken string) *Client {
	return cachedClients.Upsert(
		accountId,
		func(client *Client) {
			client.stateMu.Lock()
			client.BaseUrl = url
			client.Username = username
			client.Password = password
			client.AccessToken = accessToken
			client.stateMu.Unlock()
			client.ensureHTTPClient().SetBaseURL(url)
		},
		func() *Client {
			client := NewTemporaryClient(url, username, password, accessToken)
			client.AccountId = accountId
			return client
		},
	)
}

// GetCachedClient 获取账号共享客户端；缓存命中时直接返回原实例，绝不用调用方快照覆盖现有凭据。
func GetCachedClient(accountId uint, url, username, password, accessToken string) *Client {
	return cachedClients.GetOrCreate(accountId, func() *Client {
		client := NewTemporaryClient(url, username, password, accessToken)
		client.AccountId = accountId
		return client
	})
}

// EvictClient 从共享缓存移除指定账号的 OpenList 客户端，并在锁外关闭其空闲 HTTP 连接。
func EvictClient(accountID uint) {
	if evicted, ok := cachedClients.Evict(accountID); ok && evicted != nil {
		_ = evicted.Close()
	}
}

// NewTemporaryClient 创建不进入共享缓存、不发布账号保存事件的临时验证客户端。
func NewTemporaryClient(url, username, password, accessToken string) *Client {
	defaultConfigMu.RLock()
	proxyURL := defaultProxyURL
	qps := defaultQPS
	maxRetries := defaultMaxRetries
	retryDelay := defaultRetryDelay
	defaultConfigMu.RUnlock()

	rt, ownedTransport, err := newObservedRoundTripper(proxyURL)
	if err != nil {
		// 默认代理已在 SetHTTPProxy 校验，此处仅作防御兜底。
		ownedTransport = newDirectPooledTransport()
		rt = statusObserverTransport{base: ownedTransport}
	}
	httpClient, _ := cloudkit.NewClient(cloudkit.ClientConfig{
		BaseURL:   url,
		UserAgent: DEFAULTUA,
		Timeout:   time.Duration(DEFAULT_TIMEOUT) * time.Second,
		Transport: rt,
	})

	return &Client{
		BaseUrl:           url,
		Username:          username,
		Password:          password,
		AccessToken:       accessToken,
		httpClient:        httpClient,
		ownedTransport:    ownedTransport,
		limiter:           newRateLimiter(qps),
		defaultMaxRetries: maxRetries,
		defaultRetryDelay: retryDelay,
	}
}

// SetRateLimitConfig 更新默认与全部已缓存 OpenList 客户端的 QPS 限流和默认重试参数。
// qps <= 0 关闭 QPS 限流；retry < 0 保持当前重试次数；retryDelay <= 0 保持当前重试间隔（秒）。
func SetRateLimitConfig(qps, retry, retryDelay int) {
	defaultConfigMu.Lock()
	defaultQPS = qps
	if retry >= 0 {
		defaultMaxRetries = retry
	}
	if retryDelay > 0 {
		defaultRetryDelay = time.Duration(retryDelay) * time.Second
	}
	defaultConfigMu.Unlock()

	cachedClients.ForEach(func(_ uint, client *Client) {
		client.SetRateLimitConfig(qps, retry, retryDelay)
	})
}

// SetHTTPProxy 更新默认与全部已缓存 OpenList 客户端的出站代理；无效代理返回错误且绝不回退直连。
func SetHTTPProxy(proxyURL string) error {
	trimmed := strings.TrimSpace(proxyURL)
	if trimmed != "" {
		probe, err := helpers.GetProxyTransport(trimmed)
		if err != nil {
			return err
		}
		probe.CloseIdleConnections()
	}
	defaultConfigMu.Lock()
	defaultProxyURL = trimmed
	defaultConfigMu.Unlock()

	var firstErr error
	cachedClients.ForEach(func(_ uint, client *Client) {
		if err := client.SetHTTPProxy(trimmed); err != nil && firstErr == nil {
			firstErr = err
		}
	})
	return firstErr
}

// Close 释放客户端持有的空闲连接资源；临时验证完成后调用，共享客户端不能在单次请求后关闭。
func (c *Client) Close() error {
	c.stateMu.RLock()
	hc := c.httpClient
	c.stateMu.RUnlock()
	if hc != nil {
		return hc.Close()
	}
	return nil
}

func (c *Client) swapTransport(rt http.RoundTripper, nextOwned *http.Transport) {
	c.stateMu.Lock()
	if c.httpClient == nil {
		c.httpClient, _ = cloudkit.NewClient(cloudkit.ClientConfig{
			BaseURL:   c.BaseUrl,
			UserAgent: DEFAULTUA,
			Timeout:   time.Duration(DEFAULT_TIMEOUT) * time.Second,
			Transport: rt,
		})
		old := c.ownedTransport
		c.ownedTransport = nextOwned
		c.stateMu.Unlock()
		if old != nil && old != nextOwned {
			old.CloseIdleConnections()
		}
		return
	}
	hc := c.httpClient
	old := c.ownedTransport
	c.ownedTransport = nextOwned
	hc.SetTransport(rt)
	c.stateMu.Unlock()

	if old != nil && old != nextOwned {
		old.CloseIdleConnections()
	}
}

// SetTransport 替换当前客户端底层传输实现，可与请求并发调用。
func (c *Client) SetTransport(rt http.RoundTripper) {
	if rt == nil {
		direct := newDirectPooledTransport()
		c.swapTransport(statusObserverTransport{base: direct}, direct)
		return
	}
	c.swapTransport(statusObserverTransport{base: rt}, nil)
}

// SetHTTPProxy 为当前客户端配置出站代理；无效代理地址返回错误且保持原传输不变。
func (c *Client) SetHTTPProxy(proxyURL string) error {
	rt, ownedTransport, err := newObservedRoundTripper(proxyURL)
	if err != nil {
		return err
	}
	c.swapTransport(rt, ownedTransport)
	return nil
}

// SetRateLimitConfig 更新当前客户端的 QPS 限流与默认重试参数。
// qps <= 0 关闭 QPS 限流；retry < 0 保持原重试次数；retryDelay <= 0 保持原重试间隔（秒）。
func (c *Client) SetRateLimitConfig(qps, retry, retryDelay int) {
	c.stateMu.Lock()
	c.limiter = newRateLimiter(qps)
	if retry >= 0 {
		c.defaultMaxRetries = retry
	}
	if retryDelay > 0 {
		c.defaultRetryDelay = time.Duration(retryDelay) * time.Second
	}
	c.stateMu.Unlock()
}

// SetAuthToken 更新访问凭证，允许与请求并发调用。
func (c *Client) SetAuthToken(accessToken string) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	c.AccessToken = accessToken
}

// GetAuthToken 返回当前访问凭证，允许与配置更新及 Token 刷新并发调用。
func (c *Client) GetAuthToken() string {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.AccessToken
}

func (c *Client) ensureHTTPClient() *cloudkit.Client {
	c.stateMu.RLock()
	hc := c.httpClient
	c.stateMu.RUnlock()
	if hc != nil {
		return hc
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if c.httpClient == nil {
		direct := newDirectPooledTransport()
		c.ownedTransport = direct
		c.httpClient, _ = cloudkit.NewClient(cloudkit.ClientConfig{
			BaseURL:   c.BaseUrl,
			UserAgent: DEFAULTUA,
			Timeout:   time.Duration(DEFAULT_TIMEOUT) * time.Second,
			Transport: statusObserverTransport{base: direct},
		})
	}
	return c.httpClient
}

func (c *Client) defaultRequestConfig() *RequestConfig {
	c.stateMu.RLock()
	retries := c.defaultMaxRetries
	delay := c.defaultRetryDelay
	c.stateMu.RUnlock()
	if delay <= 0 {
		delay = DEFAULT_RETRY_DELAY * time.Second
	}
	return &RequestConfig{
		MaxRetries: retries,
		RetryDelay: delay,
		Timeout:    DEFAULT_TIMEOUT * time.Second,
	}
}

func (c *Client) waitRateLimit(ctx context.Context) error {
	c.stateMu.RLock()
	limiter := c.limiter
	c.stateMu.RUnlock()
	if limiter == nil {
		return nil
	}
	return limiter.Wait(ctx)
}

type clientState struct {
	accountID   uint
	baseURL     string
	username    string
	password    string
	accessToken string
}

func (state clientState) sameLogin(other clientState) bool {
	return state.accountID == other.accountID && state.baseURL == other.baseURL &&
		state.username == other.username && state.password == other.password
}

func (c *Client) snapshot() clientState {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.snapshotLocked()
}

// snapshotLocked 的调用方必须持有 stateMu。
func (c *Client) snapshotLocked() clientState {
	return clientState{
		accountID:   c.AccountId,
		baseURL:     c.BaseUrl,
		username:    c.Username,
		password:    c.Password,
		accessToken: c.AccessToken,
	}
}

type openlistRequest struct {
	ctx           context.Context
	method        string
	query         url.Values
	headers       http.Header
	body          []byte
	jsonBody      any
	formBody      url.Values
	bodyReader    io.Reader
	getBody       func() (io.ReadCloser, error)
	contentType   string
	contentLength int64
	result        any
	uploadMeta    string
}

// doRequest 执行 HTTP 请求。
func (c *Client) doRequest(path string, req *openlistRequest, options *RequestConfig) (*cloudkit.Response, error) {
	return c.doRequestWithState(path, req, options, c.snapshot())
}

func (c *Client) doRequestWithState(path string, req *openlistRequest, options *RequestConfig, state clientState) (response *cloudkit.Response, err error) {
	var status int
	var code *int
	if req == nil {
		req = &openlistRequest{method: http.MethodGet}
	}
	ctx := req.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	secrets := requestLogSecrets(state, req)
	defer func() {
		c.logRequestFailure(req.method, path, status, code, err, state, secrets...)
		err = helpers.WithLogSecrets(err, secrets...)
	}()
	if options == nil {
		options = c.defaultRequestConfig()
	}
	var lastErr error
	authRetried := false
	for attempt := 0; attempt <= options.MaxRetries; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := c.waitRateLimit(ctx); err != nil {
			return nil, err
		}
		resp, respStatus, responseCode, retryable, retryAfter, reqErr := c.request(ctx, path, req, options.Timeout, &state, &secrets)
		status, code = respStatus, responseCode
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		if reqErr == nil {
			return resp, nil
		}
		lastErr = reqErr
		if errors.Is(reqErr, ErrTokenExpired) {
			if options.skipAuthRetry {
				return resp, ErrTokenExpired
			}
			if path == "/api/auth/login" || state.username == "" || state.password == "" {
				return nil, reqErr
			}
			// 每个业务请求仅允许一次认证恢复，不消耗普通重试预算。
			if authRetried {
				return nil, fmt.Errorf("访问凭证刷新后仍被拒绝：%w", ErrTokenExpired)
			}
			// 同一客户端按地址和登录凭据合并并发刷新，避免跨地址复用 Token。
			key := strings.TrimRight(state.baseURL, "/") + "\x00" + state.username + "\x00" + state.password
			refresh := c.refreshGroup.DoChan(key, func() (any, error) {
				current := c.snapshot()
				if current.sameLogin(state) && current.accessToken != "" && current.accessToken != state.accessToken {
					return &TokenData{Token: current.accessToken}, nil
				}
				return c.getToken(state)
			})
			// 共享登录继续服务其他等待者；取消当前浏览只结束当前等待。
			select {
			case <-ctx.Done():
				if options.waitAuthRefresh {
					<-refresh
				}
				return nil, ctx.Err()
			case refreshed := <-refresh:
				if refreshed.Err != nil {
					return nil, ErrTokenExpired
				}
				state.accessToken = refreshed.Val.(*TokenData).Token
				secrets = append(secrets, state.accessToken)
			}
			authRetried = true
			if helpers.OpenListLog != nil {
				helpers.OpenListLog.Warn("访问凭证已更新，重新发送请求")
			}
			continue
		}
		// 明确的业务/客户端错误或不可重放流直接短路，不执行无效重试。
		if !retryable {
			return nil, lastErr
		}
		if attempt < options.MaxRetries {
			wait := options.RetryDelay
			if retryAfter > 0 {
				wait = min(retryAfter, maxRetryAfterDelay)
			}
			if override := time.Duration(openlistTestRetryDelayOverride.Load()); override > 0 && override < wait {
				wait = override
			}
			if helpers.OpenListLog != nil {
				helpers.OpenListLog.Warnf("%s %s 请求失败，%s后重试（第 %d 次尝试），错误类型=%T", req.method, path, helpers.FormatDuration(wait), attempt+1, lastErr)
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
		}
		attempt++
	}
	return nil, lastErr
}

func isRetryableTransportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, cloudkit.ErrResponseTooLarge) {
		return false
	}
	if urlErr, ok := errors.AsType[*url.Error](err); ok && errors.Is(urlErr.Err, context.Canceled) {
		return false
	}
	return true
}

func (c *Client) request(
	ctx context.Context,
	path string,
	req *openlistRequest,
	timeout time.Duration,
	state *clientState,
	secrets *[]string,
) (response *cloudkit.Response, status int, code *int, retryable bool, retryAfter time.Duration, err error) {
	// URL 和凭据来自同一快照，锁不跨 HTTP 请求或同步事件回调。
	requestURL := strings.TrimRight(state.baseURL, "/") + path
	if state.baseURL == "" {
		requestURL = path
	}
	defer func() {
		logRequestDetails(path, requestURL, state.accountID, req, response, status, err, *secrets)
	}()

	headers := make(http.Header)
	for k, vals := range req.headers {
		headers[k] = append([]string(nil), vals...)
	}
	if headers.Get("User-Agent") == "" {
		headers.Set("User-Agent", DEFAULTUA)
	}
	if state.accessToken != "" {
		headers.Set("Authorization", state.accessToken)
	}

	method := strings.ToUpper(strings.TrimSpace(req.method))
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut:
	default:
		return nil, 0, nil, false, 0, fmt.Errorf("不支持的 HTTP 方法：%s", req.method)
	}

	spec := cloudkit.RequestSpec{
		Method:        method,
		Path:          requestURL,
		Query:         req.query,
		Headers:       headers,
		Body:          req.body,
		JSONBody:      req.jsonBody,
		FormBody:      req.formBody,
		BodyReader:    req.bodyReader,
		GetBody:       req.getBody,
		ContentType:   req.contentType,
		ContentLength: req.contentLength,
	}
	opts := cloudkit.WithRetries(0).WithLogSecrets((*secrets)...)
	if timeout > 0 {
		opts.WithTimeout(timeout)
	}

	var observedStatus atomic.Int32
	reqCtx := context.WithValue(ctx, statusSinkContextKey{}, &observedStatus)
	response, err = c.ensureHTTPClient().Do(reqCtx, spec, opts)
	if response != nil {
		status = response.StatusCode
		if response.Request != nil && response.Request.URL != nil {
			requestURL = response.Request.URL.String()
		}
	} else if s := int(observedStatus.Load()); s > 0 {
		status = s
	}

	if path == "/api/auth/login" && response != nil && len(response.Body) > 0 {
		var loginResp Resp[TokenData]
		if json.Unmarshal(response.Body, &loginResp) == nil && loginResp.Data.Token != "" {
			*secrets = append(*secrets, loginResp.Data.Token)
		}
	}

	if err != nil {
		canRetry := isRetryableTransportError(err) && (req.bodyReader == nil || req.getBody != nil)
		return response, status, nil, canRetry, 0, err
	}

	if response.StatusCode == http.StatusUnauthorized {
		return response, status, nil, false, 0, ErrTokenExpired
	}
	if response.StatusCode == http.StatusTooManyRequests {
		wait := cloudkit.ParseRetryAfter(response.Header.Get("Retry-After"), time.Now())
		return response, status, nil, true, wait, fmt.Errorf("OpenList HTTP 状态异常：%d", response.StatusCode)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		canRetry := response.StatusCode >= http.StatusInternalServerError
		return response, status, nil, canRetry, 0, &APIStatusError{
			HTTPStatus: response.StatusCode,
			Message:    fmt.Sprintf("OpenList HTTP 状态异常：%d", response.StatusCode),
		}
	}

	var envelope struct {
		Code    *int   `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(response.Body, &envelope); err != nil {
		return response, status, nil, false, 0, fmt.Errorf("OpenList 响应格式无效：%w", err)
	}
	if envelope.Code == nil {
		return response, status, nil, false, 0, fmt.Errorf("OpenList 响应缺少业务状态")
	}

	source, apiPath := requestLogLocation(requestURL, *secrets)
	if helpers.OpenListLog != nil {
		helpers.OpenListLog.Infof("OpenList %s %s，账号=%d，来源=%q，接口路径=%q，HTTP=%d，code=%d", method, path, state.accountID, source, apiPath, response.StatusCode, *envelope.Code)
	}
	if *envelope.Code == http.StatusUnauthorized {
		return response, status, envelope.Code, false, 0, ErrTokenExpired
	}
	if *envelope.Code != http.StatusOK {
		canRetry := *envelope.Code == http.StatusTooManyRequests || *envelope.Code >= http.StatusInternalServerError
		var wait time.Duration
		if *envelope.Code == http.StatusTooManyRequests {
			wait = cloudkit.ParseRetryAfter(response.Header.Get("Retry-After"), time.Now())
		}
		return response, status, envelope.Code, canRetry, wait, &APIStatusError{
			HTTPStatus:   response.StatusCode,
			BusinessCode: *envelope.Code,
			Message:      envelope.Message,
		}
	}

	if req.result != nil {
		if err := json.Unmarshal(response.Body, req.result); err != nil {
			return response, status, envelope.Code, false, 0, fmt.Errorf("OpenList 响应格式无效：%w", err)
		}
	}
	if path == "/api/me" {
		if result, ok := req.result.(*RespWrapper); ok && helpers.OpenListLog != nil {
			helpers.OpenListLog.Infof("Token 验证成功，用户 ID：%d，用户名=%q", result.Data.ID, helpers.RedactSensitiveLog(result.Data.Username, (*secrets)...))
		}
	}

	return response, status, envelope.Code, false, 0, nil
}

func requestLogSecrets(state clientState, req *openlistRequest) []string {
	secrets := []string{state.password, state.accessToken}
	if req != nil && req.headers != nil {
		secrets = append(secrets, req.headers.Get("Authorization"))
	}
	if parsed, err := url.Parse(state.baseURL); err == nil && parsed.User != nil {
		password, _ := parsed.User.Password()
		secrets = append(secrets, password)
	}
	return secrets
}

func requestLogLocation(requestURL string, secrets []string) (source, apiPath string) {
	source = helpers.SafeLogText(requestURL, secrets...)
	if parsed, err := url.Parse(requestURL); err == nil {
		apiPath = helpers.RedactSensitiveLog(parsed.EscapedPath(), secrets...)
	}
	return source, apiPath
}

func logRequestDetails(path, requestURL string, accountID uint, req *openlistRequest, response *cloudkit.Response, status int, requestErr error, secrets []string) {
	if helpers.OpenListLog == nil || helpers.ConfiguredLogLevel() > helpers.LogLevelDebug {
		return
	}
	label := fmt.Sprintf("OpenList %s %s，账号=%d", req.method, path, accountID)
	if response != nil && response.Request != nil && response.Request.URL != nil {
		requestURL = response.Request.URL.String()
	} else if len(req.query) > 0 {
		if parsed, err := url.Parse(requestURL); err == nil {
			q := parsed.Query()
			for k, vals := range req.query {
				q.Del(k)
				for _, v := range vals {
					q.Add(k, v)
				}
			}
			parsed.RawQuery = q.Encode()
			requestURL = parsed.String()
		}
	}
	helpers.OpenListLog.SensitiveDebugText(label+" 请求地址", requestURL, secrets...)
	switch {
	case req.uploadMeta != "":
		helpers.OpenListLog.SensitiveDebugText(label+" 流式上传参数（不记录文件内容）", req.uploadMeta, secrets...)
	case len(req.formBody) != 0:
		helpers.OpenListLog.SensitiveDebugText(label+" 请求表单", req.formBody.Encode(), secrets...)
	case req.bodyReader != nil || req.getBody != nil:
		helpers.OpenListLog.Debugf("%s 请求体未读取（发送流）", label)
	case req.body != nil:
		helpers.OpenListLog.SensitiveDebugText(label+" 请求体", string(req.body), secrets...)
	case req.jsonBody != nil:
		data, err := json.Marshal(req.jsonBody)
		if err != nil {
			helpers.OpenListLog.Debugf("%s 无法生成请求体 JSON 表示，原因=%q", label, helpers.SafeLogText(err.Error(), secrets...))
		} else {
			helpers.OpenListLog.SensitiveDebugText(label+" 请求体 JSON 表示", string(data), secrets...)
		}
	}

	if response == nil {
		if status != 0 {
			helpers.OpenListLog.Debugf("%s 响应正文未缓存（请求失败），HTTP=%d", label, status)
		}
		return
	}
	if requestErr != nil && response.Body == nil {
		helpers.OpenListLog.Debugf("%s 响应正文未缓存（请求失败），HTTP=%d", label, response.StatusCode)
		return
	}
	if requestErr != nil {
		label += " 响应（请求失败时已取得的内容）"
	} else {
		label += " 响应"
	}
	helpers.OpenListLog.SensitiveDebugText(label, string(response.Body), secrets...)
}

func (c *Client) logRequestFailure(method, path string, status int, code *int, err error, state clientState, secrets ...string) {
	if err == nil || helpers.OpenListLog == nil {
		return
	}
	category := "请求失败"
	logf := helpers.OpenListLog.Errorf
	if errors.Is(err, context.Canceled) {
		category, logf = "已取消", helpers.OpenListLog.Debugf
	} else if networkErr, ok := errors.AsType[net.Error](err); ok {
		category = "网络错误"
		if networkErr.Timeout() || errors.Is(err, context.DeadlineExceeded) {
			category = "超时"
		}
	} else if errors.Is(err, context.DeadlineExceeded) {
		category = "超时"
	} else if errors.Is(err, ErrTokenExpired) {
		category = "访问凭据失效"
	} else if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		category = "响应解析失败"
	} else if _, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		category = "响应解析失败"
	} else if status != 0 && (status < http.StatusOK || status >= http.StatusMultipleChoices) {
		category = "HTTP 拒绝"
	} else if code != nil && *code != http.StatusOK {
		category = "业务拒绝"
	}
	var businessCode any = "unknown"
	if code != nil {
		businessCode = *code
	}
	source, apiPath := requestLogLocation(strings.TrimRight(state.baseURL, "/")+path, secrets)
	logf("OpenList %s %s 最终失败，账号=%d，来源=%q，接口路径=%q，HTTP=%d，code=%v，类别=%s，原因=%q，错误类型=%T", method, path, state.accountID, source, apiPath, status, businessCode, category, helpers.SafeLogError(err, secrets...), err)
}
