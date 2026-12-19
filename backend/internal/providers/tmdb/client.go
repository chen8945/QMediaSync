package tmdb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

const (
	// DefaultBaseURL is the default TMDB API base URL
	DefaultBaseURL = "https://api.tmdb.org"
	// 重试配置
	DEFAULT_MAX_RETRIES = 3
	DEFAULT_RETRY_DELAY = 1

	// 超时配置
	DEFAULT_TIMEOUT = 30 // 秒

	defaultUserAgent       = "qmediasync-tmdb/1.0"
	defaultCacheTTL        = 5 * time.Minute
	defaultCacheMaxEntries = 1024
	maxRetryAfterDelay     = 60 * time.Second
)

// Client represents a TMDB API client.
type Client struct {
	httpClient  *cloudkit.Client
	apiKey      string
	accessToken string
	language    string
	proxyUrl    string
	rateLimiter *rate.Limiter
	sf          singleflight.Group
	cache       *responseCache
}

// 单个客户端不能重置整个进程的 TMDB 请求配额；约 35 req/10s（burst 20）。
var requestLimiter = rate.NewLimiter(rate.Limit(3.5), 20)

var (
	tmdbTestRetryDelayOverride atomic.Int64
	tmdbTestTimeoutOverride    atomic.Int64
	tmdbTestDisableRateLimit   atomic.Bool
)

// OverrideRetryTimingForTest 仅供测试覆盖 TMDB 重试间隔、单次超时与限流等待，返回还原函数。
func OverrideRetryTimingForTest(retryDelay, timeout time.Duration, disableRateLimit bool) func() {
	prevDelay := tmdbTestRetryDelayOverride.Swap(int64(retryDelay))
	prevTimeout := tmdbTestTimeoutOverride.Swap(int64(timeout))
	prevDisable := tmdbTestDisableRateLimit.Swap(disableRateLimit)
	return func() {
		tmdbTestRetryDelayOverride.Store(prevDelay)
		tmdbTestTimeoutOverride.Store(prevTimeout)
		tmdbTestDisableRateLimit.Store(prevDisable)
	}
}

type cacheEntry struct {
	body      []byte
	expiresAt time.Time
}

type responseCache struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	entries    map[string]cacheEntry
}

func newResponseCache(ttl time.Duration, maxEntries int) *responseCache {
	return &responseCache{
		ttl:        ttl,
		maxEntries: maxEntries,
		entries:    make(map[string]cacheEntry),
	}
}

func (c *responseCache) get(key string, now time.Time) ([]byte, bool) {
	if c == nil || c.ttl <= 0 || c.maxEntries <= 0 {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if !entry.expiresAt.After(now) {
		delete(c.entries, key)
		return nil, false
	}
	return entry.body, true
}

func (c *responseCache) set(key string, body []byte, now time.Time) {
	if c == nil || c.ttl <= 0 || c.maxEntries <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, exists := c.entries[key]; !exists && len(c.entries) >= c.maxEntries {
		for k, entry := range c.entries {
			if !entry.expiresAt.After(now) {
				delete(c.entries, k)
			}
		}
		for len(c.entries) >= c.maxEntries {
			var oldestKey string
			var oldestExp time.Time
			first := true
			for k, entry := range c.entries {
				if first || entry.expiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = entry.expiresAt
					first = false
				}
			}
			if first {
				break
			}
			delete(c.entries, oldestKey)
		}
	}

	copied := make([]byte, len(body))
	copy(copied, body)
	c.entries[key] = cacheEntry{
		body:      copied,
		expiresAt: now.Add(c.ttl),
	}
}

// NewClient 创建持有固定配置和私有连接池的 TMDB 客户端。
func NewClient(apiKey, accessToken, baseUrl, language, proxyUrl string) (*Client, error) {
	trimmedBase := strings.TrimSpace(baseUrl)
	if trimmedBase == "" {
		trimmedBase = DefaultBaseURL
	}
	apiBaseURL := strings.TrimRight(trimmedBase, "/") + "/3"

	httpClient, err := cloudkit.NewClient(cloudkit.ClientConfig{
		BaseURL:   apiBaseURL,
		UserAgent: defaultUserAgent,
		Timeout:   time.Duration(DEFAULT_TIMEOUT) * time.Second,
		ProxyURL:  proxyUrl,
		DefaultHeaders: map[string]string{
			"Accept": "application/json",
		},
	})
	if err != nil {
		return nil, err
	}

	return &Client{
		httpClient:  httpClient,
		apiKey:      apiKey,
		accessToken: strings.TrimSpace(accessToken),
		language:    strings.TrimSpace(language),
		proxyUrl:    proxyUrl,
		rateLimiter: requestLimiter,
		cache:       newResponseCache(defaultCacheTTL, defaultCacheMaxEntries),
	}, nil
}

// Close 释放本客户端持有的私有连接资源。
func (c *Client) Close() error {
	if c == nil || c.httpClient == nil {
		return nil
	}
	return c.httpClient.Close()
}

// ProxyURL 返回本客户端构造时捕获的代理地址。
func (c *Client) ProxyURL() string { return c.proxyUrl }

// SetTransport 替换底层 HTTP 传输实现，主要用于测试。
func (c *Client) SetTransport(rt http.RoundTripper) {
	if c == nil || c.httpClient == nil {
		return
	}
	c.httpClient.SetTransport(rt)
}

func (c *Client) resolveLanguage(language string) string {
	if trimmed := strings.TrimSpace(language); trimmed != "" {
		return trimmed
	}
	return c.language
}

func (c *Client) authScopeHash() string {
	var raw string
	if c.accessToken != "" {
		raw = "bearer:" + c.accessToken
	} else {
		raw = "apikey:" + c.apiKey
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:8])
}

func (c *Client) cacheKey(method, path string, query url.Values) string {
	return method + "|" + c.httpClient.BaseURL() + "|" + path + "|" + query.Encode() + "|" + c.authScopeHash()
}

func fallbackImageLanguage(primary string) string {
	if primary == "en-US" {
		return "zh-CN"
	}
	return "en-US"
}

func (c *Client) TestToken(ctx context.Context) bool {
	type testResp struct {
		Success bool `json:"success"`
	}
	respResult, err := doTMDBJSON[testResp](c, ctx, "测试 Token 失败", http.MethodGet, "/authentication", nil, MakeRequestConfig(2, 5, 5), false, false)
	if err != nil {
		return false
	}
	return respResult.Success
}

type ImageConfig struct {
	BaseURL       string `json:"base_url"`
	SecureBaseURL string `json:"secure_base_url"`
}

type Configuration struct {
	Images *ImageConfig `json:"images"`
}

// GetConfiguration 获取 TMDB 配置，包含图片基础 URL 等信息
func (c *Client) GetConfiguration(ctx context.Context) (*Configuration, error) {
	return doTMDBJSON[Configuration](c, ctx, "获取配置失败", http.MethodGet, "/configuration", nil, MakeRequestConfig(2, 5, 5), false, false)
}

func doTMDBJSON[T any](
	c *Client,
	ctx context.Context,
	errLabel string,
	method string,
	path string,
	query url.Values,
	options *RequestConfig,
	useSingleflight bool,
	useCache bool,
) (*T, error) {
	if c == nil || c.httpClient == nil {
		return nil, errors.New("tmdb: client 不能为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	logger := helpers.TMDBLog
	key := c.cacheKey(method, path, query)
	if useCache {
		if cached, ok := c.cache.get(key, time.Now()); ok {
			var out T
			if err := json.Unmarshal(cached, &out); err == nil {
				return &out, nil
			}
		}
	}

	fetch := func(fetchCtx context.Context, fetchLogger *helpers.QLogger) ([]byte, error) {
		resp, err := c.doRequestWithLogger(fetchCtx, fetchLogger, method, path, query, options)
		if err != nil {
			if fetchLogger != nil {
				fetchLogger.Errorf("%s：%s", errLabel, helpers.SafeLogError(err, c.apiKey, c.accessToken))
			}
			return nil, err
		}
		if !resp.IsSuccess() {
			detail := formatErrorDetail(resp)
			errMsg := helpers.WithLogSecrets(fmt.Errorf("%s：%s", errLabel, detail), c.apiKey, c.accessToken)
			if fetchLogger != nil {
				fetchLogger.Errorf("%s：%s", errLabel, helpers.SafeLogError(errMsg))
			}
			return nil, errMsg
		}
		var check T
		if err := json.Unmarshal(resp.Body, &check); err != nil {
			decodeErr := helpers.WithLogSecrets(fmt.Errorf("%s：%w", errLabel, err), c.apiKey, c.accessToken)
			if fetchLogger != nil {
				fetchLogger.Errorf("%s：%s", errLabel, helpers.SafeLogError(decodeErr))
			}
			return nil, decodeErr
		}
		if useCache {
			c.cache.set(key, resp.Body, time.Now())
		}
		return resp.Body, nil
	}

	var raw []byte
	var err error
	if useSingleflight {
		ch := c.sf.DoChan(key, func() (any, error) {
			flightTimeout := singleflightTimeout(c.httpClient.Timeout(), options)
			flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flightTimeout)
			defer cancel()
			return fetch(flightCtx, logger)
		})
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case res := <-ch:
			if res.Err != nil {
				return nil, res.Err
			}
			raw, _ = res.Val.([]byte)
		}
	} else {
		raw, err = fetch(ctx, logger)
		if err != nil {
			return nil, err
		}
	}

	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, helpers.WithLogSecrets(fmt.Errorf("%s：%w", errLabel, err), c.apiKey, c.accessToken)
	}
	return &out, nil
}

func singleflightTimeout(clientTimeout time.Duration, options *RequestConfig) time.Duration {
	flightTimeout := clientTimeout
	if flightTimeout <= 0 {
		flightTimeout = time.Duration(DEFAULT_TIMEOUT) * time.Second
	}
	if options != nil {
		attemptTimeout := options.Timeout
		if attemptTimeout <= 0 {
			attemptTimeout = time.Duration(DEFAULT_TIMEOUT) * time.Second
		}
		retries := max(0, options.MaxRetries)
		retryDelay := max(0, options.RetryDelay)
		budget := time.Duration(retries+1)*attemptTimeout + time.Duration(retries)*retryDelay
		if budget > flightTimeout {
			flightTimeout = budget
		}
	}
	return max(flightTimeout, 60*time.Second)
}

func formatErrorDetail(resp *cloudkit.Response) string {
	if resp == nil {
		return "空响应"
	}
	if len(bytes.TrimSpace(resp.Body)) > 0 {
		return string(resp.Body)
	}
	if text := http.StatusText(resp.StatusCode); text != "" {
		return fmt.Sprintf("HTTP %d %s", resp.StatusCode, text)
	}
	return fmt.Sprintf("HTTP %d", resp.StatusCode)
}

func cloneQuery(q url.Values) url.Values {
	if len(q) == 0 {
		return make(url.Values)
	}
	copied := make(url.Values, len(q))
	for k, vals := range q {
		copied[k] = append([]string(nil), vals...)
	}
	return copied
}

// doRequest 执行 HTTP 请求，支持限流配额、HTTP 429 Retry-After 与 5xx/传输错误重试。
func (c *Client) doRequest(ctx context.Context, method string, path string, query url.Values, options *RequestConfig) (*cloudkit.Response, error) {
	return c.doRequestWithLogger(ctx, helpers.TMDBLog, method, path, query, options)
}

func (c *Client) doRequestWithLogger(ctx context.Context, logger *helpers.QLogger, method string, path string, query url.Values, options *RequestConfig) (*cloudkit.Response, error) {
	if options == nil {
		options = DefaultRequestConfig()
	}
	maxRetries := max(0, options.MaxRetries)
	retryDelay := max(0, options.RetryDelay)
	if override := time.Duration(tmdbTestRetryDelayOverride.Load()); override > 0 && (retryDelay == 0 || override < retryDelay) {
		retryDelay = override
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = time.Duration(DEFAULT_TIMEOUT) * time.Second
	}
	if override := time.Duration(tmdbTestTimeoutOverride.Load()); override > 0 && override < timeout {
		timeout = override
	}

	attemptOpts := cloudkit.WithRetries(0).WithTimeout(timeout).WithLogSecrets(c.apiKey, c.accessToken)

	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if c.rateLimiter != nil && !tmdbTestDisableRateLimit.Load() {
			if err := c.rateLimiter.Wait(ctx); err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return nil, fmt.Errorf("等待限流令牌失败：%w", ctxErr)
				}
				if _, hasDeadline := ctx.Deadline(); hasDeadline && strings.Contains(err.Error(), "exceed context deadline") {
					return nil, errors.Join(fmt.Errorf("等待限流令牌失败：%w", err), context.DeadlineExceeded)
				}
				return nil, fmt.Errorf("等待限流令牌失败：%w", err)
			}
		}

		reqQuery := cloneQuery(query)
		reqHeaders := make(http.Header)
		if c.accessToken != "" {
			reqHeaders.Set("Authorization", "Bearer "+c.accessToken)
		} else if c.apiKey != "" {
			reqQuery.Set("api_key", c.apiKey)
		}

		spec := cloudkit.RequestSpec{
			Method:  method,
			Path:    path,
			Query:   reqQuery,
			Headers: reqHeaders,
		}

		resp, err := c.httpClient.Do(ctx, spec, attemptOpts)
		if logger != nil {
			logger.Infof("%s %s 请求", method, path)
		}

		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if err == nil && resp.IsSuccess() {
			return resp, nil
		}

		shouldRetry, delay := classifyTMDBRetry(resp, err, retryDelay)
		if !shouldRetry || attempt >= maxRetries {
			if err != nil {
				return nil, helpers.WithLogSecrets(err, c.apiKey, c.accessToken)
			}
			return resp, nil
		}

		if logger != nil {
			if err != nil {
				logger.Warnf("%s %s 请求失败，%s后重试（第 %d 次尝试），错误：%s",
					method, path, helpers.FormatDuration(delay), attempt+1, helpers.SafeLogError(err, c.apiKey, c.accessToken))
			} else {
				logger.Warnf("%s %s 返回 HTTP %d，%s后重试（第 %d 次尝试）",
					method, path, resp.StatusCode, helpers.FormatDuration(delay), attempt+1)
			}
		}

		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
	}

	return nil, errors.New("tmdb: 请求未返回有效结果")
}

func classifyTMDBRetry(resp *cloudkit.Response, err error, defaultDelay time.Duration) (bool, time.Duration) {
	if err != nil {
		if errors.Is(err, cloudkit.ErrResponseTooLarge) || errors.Is(err, context.Canceled) {
			return false, 0
		}
		return true, defaultDelay
	}
	if resp == nil {
		return false, 0
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		delay := cloudkit.ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		if delay <= 0 {
			delay = defaultDelay
		} else {
			delay = min(delay, maxRetryAfterDelay)
		}
		return true, delay
	}
	if resp.StatusCode >= http.StatusInternalServerError {
		return true, defaultDelay
	}
	return false, 0
}
