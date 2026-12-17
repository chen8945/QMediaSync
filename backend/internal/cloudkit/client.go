package cloudkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/logging"
)

const (
	// DefaultTimeout 是客户端单次请求的默认总超时。
	DefaultTimeout = 30 * time.Second
	// DefaultResponseHeaderTimeout 是等待上游响应头的默认超时。
	DefaultResponseHeaderTimeout = 30 * time.Second
	// DefaultIdleConnTimeout 是连接池空闲连接的最大保留时长。
	DefaultIdleConnTimeout = 90 * time.Second
	// DefaultMaxIdleConnsPerHost 是单主机允许保留的最大空闲连接数。
	DefaultMaxIdleConnsPerHost = 16
	// DefaultRetryDelay 是默认重试退避间隔。
	DefaultRetryDelay = 1 * time.Second
	// DefaultMaxResponseBytes 是响应体读取默认上限（32 MiB）。
	DefaultMaxResponseBytes int64 = 32 << 20
	// DefaultMaxRetryAfter 是 HTTP 429 Retry-After 退避等待的封顶时长。
	DefaultMaxRetryAfter = 60 * time.Second
)

var (
	// ErrResponseTooLarge 表示上游响应体超出 MaxResponseBytes 上限。
	ErrResponseTooLarge = errors.New("响应体超过最大限制")
	// ErrEmptyResponseBody 表示响应体为空，无法解码 JSON。
	ErrEmptyResponseBody = errors.New("响应体为空")
)

// ClientConfig 定义 cloudkit HTTP 客户端的初始化参数。
// 所有时间或字节上限零值均会回退到包内安全默认值。
type ClientConfig struct {
	BaseURL               string
	UserAgent             string
	Timeout               time.Duration
	ResponseHeaderTimeout time.Duration
	ProxyURL              string
	Transport             http.RoundTripper
	DefaultHeaders        map[string]string
	MaxResponseBytes      int64
	CheckRedirect         func(req *http.Request, via []*http.Request) error
	Jar                   http.CookieJar
}

// DefaultClientConfig 返回带默认超时与响应体上限的客户端配置。
func DefaultClientConfig() ClientConfig {
	return ClientConfig{
		Timeout:               DefaultTimeout,
		ResponseHeaderTimeout: DefaultResponseHeaderTimeout,
		MaxResponseBytes:      DefaultMaxResponseBytes,
	}
}

// Client 是基于标准库 net/http 封装的并发安全 SDK 基础客户端。
// 内部通过 RWMutex 与不可变 *http.Client 快照保证 SetTransport/SetBaseURL/SetTimeout 与并发请求无数据竞争。
type Client struct {
	mu               sync.RWMutex
	httpClient       *http.Client
	ownsTransport    bool
	baseURL          string
	userAgent        string
	timeout          time.Duration
	defaultHeaders   map[string]string
	maxResponseBytes int64
}

type clientSnapshot struct {
	httpClient       *http.Client
	baseURL          string
	userAgent        string
	timeout          time.Duration
	defaultHeaders   map[string]string
	maxResponseBytes int64
}

// NewClient 根据配置构造 HTTP 客户端；若配置了 ProxyURL 且无效，直接返回错误而绝不回退直连。
func NewClient(cfg ClientConfig) (*Client, error) {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	responseHeaderTimeout := cfg.ResponseHeaderTimeout
	if responseHeaderTimeout <= 0 {
		responseHeaderTimeout = DefaultResponseHeaderTimeout
	}
	maxResponseBytes := cfg.MaxResponseBytes
	if maxResponseBytes <= 0 {
		maxResponseBytes = DefaultMaxResponseBytes
	}

	var (
		transport     http.RoundTripper
		ownsTransport bool
	)
	if cfg.Transport != nil {
		transport = cfg.Transport
	} else if cfg.ProxyURL != "" {
		proxyTransport, err := helpers.GetProxyTransport(cfg.ProxyURL)
		if err != nil {
			return nil, err
		}
		proxyTransport.ResponseHeaderTimeout = responseHeaderTimeout
		proxyTransport.IdleConnTimeout = DefaultIdleConnTimeout
		proxyTransport.MaxIdleConnsPerHost = DefaultMaxIdleConnsPerHost
		transport = proxyTransport
		ownsTransport = true
	} else {
		pooled := cloneDefaultTransport()
		pooled.ResponseHeaderTimeout = responseHeaderTimeout
		pooled.IdleConnTimeout = DefaultIdleConnTimeout
		pooled.MaxIdleConnsPerHost = DefaultMaxIdleConnsPerHost
		transport = pooled
		ownsTransport = true
	}

	var defaultHeaders map[string]string
	if len(cfg.DefaultHeaders) > 0 {
		defaultHeaders = maps.Clone(cfg.DefaultHeaders)
	}

	return &Client{
		httpClient: &http.Client{
			Transport:     transport,
			Timeout:       timeout,
			CheckRedirect: cfg.CheckRedirect,
			Jar:           cfg.Jar,
		},
		ownsTransport:    ownsTransport,
		baseURL:          strings.TrimSpace(cfg.BaseURL),
		userAgent:        cfg.UserAgent,
		timeout:          timeout,
		defaultHeaders:   defaultHeaders,
		maxResponseBytes: maxResponseBytes,
	}, nil
}

func cloneDefaultTransport() *http.Transport {
	if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
		cloned := dt.Clone()
		cloned.Proxy = nil
		return cloned
	}
	return &http.Transport{
		Proxy:                 nil,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

func (c *Client) snapshot() clientSnapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return clientSnapshot{
		httpClient:       c.httpClient,
		baseURL:          c.baseURL,
		userAgent:        c.userAgent,
		timeout:          c.timeout,
		defaultHeaders:   c.defaultHeaders,
		maxResponseBytes: c.maxResponseBytes,
	}
}

// SetTransport 替换客户端使用的底层传输实现，可与请求并发调用。
// 通过发布新的 *http.Client 快照避免与在途请求竞争。
func (c *Client) SetTransport(rt http.RoundTripper) {
	c.mu.Lock()
	oldClient := c.httpClient
	oldOwned := c.ownsTransport
	next := *c.httpClient
	next.Transport = rt
	c.httpClient = &next
	c.ownsTransport = false
	c.mu.Unlock()

	if oldOwned && oldClient != nil && oldClient.Transport != rt {
		oldClient.CloseIdleConnections()
	}
}

// SetBaseURL 更新基础 URL，可与请求并发调用。
func (c *Client) SetBaseURL(baseURL string) {
	c.mu.Lock()
	c.baseURL = strings.TrimSpace(baseURL)
	c.mu.Unlock()
}

// BaseURL 返回当前配置的基础 URL。
func (c *Client) BaseURL() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.baseURL
}

// SetTimeout 更新客户端默认单次请求超时；传入非正数时恢复为 DefaultTimeout（30s）。
func (c *Client) SetTimeout(timeout time.Duration) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	c.mu.Lock()
	next := *c.httpClient
	next.Timeout = timeout
	c.httpClient = &next
	c.timeout = timeout
	c.mu.Unlock()
}

// Timeout 返回当前客户端默认单次请求超时。
func (c *Client) Timeout() time.Duration {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.timeout
}

// HTTPClient 返回当前 *http.Client 快照，调用方不应直接修改其字段。
func (c *Client) HTTPClient() *http.Client {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.httpClient
}

// CloseIdleConnections 关闭当前传输层持有的空闲连接。
func (c *Client) CloseIdleConnections() {
	c.mu.RLock()
	hc := c.httpClient
	c.mu.RUnlock()
	if hc != nil {
		hc.CloseIdleConnections()
	}
}

// Close 释放客户端持有的空闲连接资源，实现 io.Closer。
func (c *Client) Close() error {
	c.CloseIdleConnections()
	return nil
}

// RequestOptions 控制单次 Do 调用的重试、超时、响应体限制和回调钩子。
// MaxRetries 为 nil 或 *MaxRetries == 0 时严格只发送 1 次请求，不存在 0 值回退为默认重试的陷阱。
type RequestOptions struct {
	MaxRetries           *int
	RetryDelay           time.Duration
	Timeout              time.Duration
	MaxResponseBytes     int64
	RetryIf              func(resp *Response, err error) bool
	BeforeSend           func() error
	DispatchGraceTimeout time.Duration
	LogSecrets           []string
}

// Retries 返回整数指针，便于在结构体字面量中显式设置 MaxRetries（含 0）。
func Retries(n int) *int {
	v := max(0, n)
	return &v
}

// DefaultRequestOptions 返回安全默认请求配置（默认 0 次重试，默认重试间隔 1s）。
func DefaultRequestOptions() *RequestOptions {
	return &RequestOptions{
		MaxRetries: Retries(0),
		RetryDelay: DefaultRetryDelay,
	}
}

// WithRetries 返回一个配置了指定重试次数（0 表示严格不重试）的请求选项。
func WithRetries(n int) *RequestOptions {
	return DefaultRequestOptions().WithRetries(n)
}

// WithRetries 设置最大重试次数；传入 0 严格表示 0 次重试（只发起 1 次请求）。
func (o *RequestOptions) WithRetries(n int) *RequestOptions {
	if o == nil {
		o = DefaultRequestOptions()
	}
	o.MaxRetries = Retries(n)
	return o
}

// WithRetryDelay 设置重试等待间隔（0 表示立即重试）。
func (o *RequestOptions) WithRetryDelay(d time.Duration) *RequestOptions {
	if o == nil {
		o = DefaultRequestOptions()
	}
	o.RetryDelay = max(0, d)
	return o
}

// WithTimeout 设置单次尝试超时；0 表示沿用客户端默认超时。
func (o *RequestOptions) WithTimeout(d time.Duration) *RequestOptions {
	if o == nil {
		o = DefaultRequestOptions()
	}
	o.Timeout = d
	return o
}

// WithMaxResponseBytes 设置本次请求允许读取的最大响应体字节数；0 表示沿用客户端默认限制。
func (o *RequestOptions) WithMaxResponseBytes(n int64) *RequestOptions {
	if o == nil {
		o = DefaultRequestOptions()
	}
	o.MaxResponseBytes = n
	return o
}

// WithRetryIf 设置自定义重试判定函数。
func (o *RequestOptions) WithRetryIf(fn func(resp *Response, err error) bool) *RequestOptions {
	if o == nil {
		o = DefaultRequestOptions()
	}
	o.RetryIf = fn
	return o
}

// WithBeforeSend 设置每次实际发起 HTTP 请求前的钩子（如限流器等待）。
func (o *RequestOptions) WithBeforeSend(fn func() error) *RequestOptions {
	if o == nil {
		o = DefaultRequestOptions()
	}
	o.BeforeSend = fn
	return o
}

// WithDispatchGrace 设置已派发请求的取消宽限时长。
func (o *RequestOptions) WithDispatchGrace(d time.Duration) *RequestOptions {
	if o == nil {
		o = DefaultRequestOptions()
	}
	o.DispatchGraceTimeout = d
	return o
}

// WithLogSecrets 附加到错误链中的敏感字符串列表，供 logging.SafeLogError 脱敏。
func (o *RequestOptions) WithLogSecrets(secrets ...string) *RequestOptions {
	if o == nil {
		o = DefaultRequestOptions()
	}
	o.LogSecrets = append(o.LogSecrets, secrets...)
	return o
}

// RequestSpec 描述单次 API 调用的无状态请求模板。
// Do 在每次尝试时都会依据该模板构造全新的 *http.Request，绝不修改或复用已发送请求，也不会向 Query 累积参数。
// 请求体字段（Body、JSONBody、FormBody、GetBody、BodyReader）至多指定一个；
// 仅指定 BodyReader 时视为单次不可重放流，即使配置了 MaxRetries 也自动降级为只发 1 次。
type RequestSpec struct {
	Method        string
	Path          string
	Query         url.Values
	Headers       http.Header
	Body          []byte
	JSONBody      any
	FormBody      url.Values
	BodyReader    io.Reader
	GetBody       func() (io.ReadCloser, error)
	ContentType   string
	ContentLength int64
}

// Response 封装完整读取并关闭连接后的 HTTP 响应。
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	Request    *http.Request
}

// IsSuccess 判断 HTTP 状态码是否位于 2xx 区间。
func (r *Response) IsSuccess() bool {
	return r != nil && r.StatusCode >= http.StatusOK && r.StatusCode < http.StatusMultipleChoices
}

// DecodeJSON 将响应正文反序列化到目标结构体指针。
func (r *Response) DecodeJSON(v any) error {
	if r == nil || len(r.Body) == 0 {
		return ErrEmptyResponseBody
	}
	return json.Unmarshal(r.Body, v)
}

// DoJSON 执行请求并在 HTTP 2xx 时反序列化 JSON 为类型 T；非 2xx 状态返回实现 UpstreamError 的 *HTTPStatusError 及原始响应。
func DoJSON[T any](ctx context.Context, client *Client, spec RequestSpec, opts *RequestOptions) (T, *Response, error) {
	var zero T
	if client == nil {
		return zero, nil, errors.New("cloudkit: client 不能为空")
	}
	resp, err := client.Do(ctx, spec, opts)
	if err != nil {
		return zero, resp, err
	}
	var secrets []string
	if opts != nil {
		secrets = opts.LogSecrets
	}
	if !resp.IsSuccess() {
		statusErr := &HTTPStatusError{
			StatusCode: resp.StatusCode,
			Header:     resp.Header,
			Body:       resp.Body,
			RetryAfter: ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now()),
		}
		return zero, resp, logging.WithLogSecrets(statusErr, secrets...)
	}
	var out T
	if err := resp.DecodeJSON(&out); err != nil {
		return zero, resp, logging.WithLogSecrets(err, secrets...)
	}
	return out, resp, nil
}

// Do 按 RequestSpec 与 RequestOptions 执行 HTTP 请求，支持每次尝试独立构建请求、超时、响应体大小上限与重试控制。
func (c *Client) Do(ctx context.Context, spec RequestSpec, opts *RequestOptions) (*Response, error) {
	if c == nil {
		return nil, errors.New("cloudkit: client 不能为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var secrets []string
	if opts != nil && len(opts.LogSecrets) > 0 {
		secrets = slices.Clone(opts.LogSecrets)
	}
	wrapErr := func(err error) error {
		return logging.WithLogSecrets(err, secrets...)
	}

	snap := c.snapshot()

	method := strings.ToUpper(strings.TrimSpace(spec.Method))
	if method == "" {
		method = http.MethodGet
	}

	targetURL, err := buildRequestURL(snap.baseURL, spec.Path, spec.Query)
	if err != nil {
		return nil, wrapErr(err)
	}

	preparedBody, err := prepareRequestBody(spec)
	if err != nil {
		return nil, wrapErr(err)
	}

	maxRetries := 0
	if opts != nil && opts.MaxRetries != nil {
		maxRetries = max(0, *opts.MaxRetries)
	}
	if !preparedBody.replayable {
		// 单次 io.Reader 消费后无法重放，自动禁重试防止发空包或读残流。
		maxRetries = 0
	}

	retryDelay := DefaultRetryDelay
	if opts != nil {
		retryDelay = max(0, opts.RetryDelay)
	}

	attemptTimeout := snap.timeout
	if opts != nil && opts.Timeout > 0 {
		attemptTimeout = opts.Timeout
	}

	maxBytes := snap.maxResponseBytes
	if opts != nil && opts.MaxResponseBytes > 0 {
		maxBytes = opts.MaxResponseBytes
	}

	var dispatchGrace time.Duration
	if opts != nil && opts.DispatchGraceTimeout > 0 {
		dispatchGrace = opts.DispatchGraceTimeout
	}

	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, wrapErr(err)
		}
		if opts != nil && opts.BeforeSend != nil {
			if err := opts.BeforeSend(); err != nil {
				return nil, wrapErr(err)
			}
			if err := ctx.Err(); err != nil {
				return nil, wrapErr(err)
			}
		}

		resp, err := c.executeAttempt(
			ctx,
			snap,
			method,
			targetURL,
			spec,
			preparedBody,
			attemptTimeout,
			maxBytes,
			dispatchGrace,
		)

		if ctxErr := ctx.Err(); ctxErr != nil {
			// 已派发请求若开启调度宽限并在宽限窗口内拿到无错终态响应，则保留结果避免丢弃远端已提交状态。
			if err == nil && dispatchGrace > 0 && (opts == nil || opts.RetryIf == nil || !opts.RetryIf(resp, nil)) {
				return resp, nil
			}
			return nil, wrapErr(ctxErr)
		}

		shouldRetry := false
		if attempt < maxRetries {
			if opts != nil && opts.RetryIf != nil {
				shouldRetry = opts.RetryIf(resp, err)
			} else {
				shouldRetry = defaultRetryIf(resp, err)
			}
		}

		if !shouldRetry {
			if err != nil {
				return nil, wrapErr(err)
			}
			return resp, nil
		}

		wait := retryDelay
		if resp != nil && resp.StatusCode == http.StatusTooManyRequests {
			if retryAfter := ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now()); retryAfter > 0 {
				wait = min(retryAfter, DefaultMaxRetryAfter)
			}
		}
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, wrapErr(ctx.Err())
			case <-timer.C:
			}
		}
	}

	return nil, wrapErr(errors.New("cloudkit: 请求未返回有效结果"))
}

type preparedRequestBody struct {
	bytes             []byte
	reader            io.Reader
	getBody           func() (io.ReadCloser, error)
	defaultType       string
	replayable        bool
	hasExplicitBytes  bool
	explicitContentLn int64
}

func prepareRequestBody(spec RequestSpec) (preparedRequestBody, error) {
	bodyCount := 0
	if spec.Body != nil {
		bodyCount++
	}
	if spec.JSONBody != nil {
		bodyCount++
	}
	if spec.FormBody != nil {
		bodyCount++
	}
	if spec.GetBody != nil {
		bodyCount++
	}
	if spec.BodyReader != nil {
		bodyCount++
	}
	if bodyCount > 1 {
		return preparedRequestBody{}, errors.New("cloudkit: RequestSpec 只能指定一种请求体")
	}

	switch {
	case spec.Body != nil:
		return preparedRequestBody{
			bytes:            spec.Body,
			replayable:       true,
			hasExplicitBytes: true,
		}, nil
	case spec.JSONBody != nil:
		encoded, err := json.Marshal(spec.JSONBody)
		if err != nil {
			return preparedRequestBody{}, fmt.Errorf("cloudkit: 编码 JSON 请求体失败：%w", err)
		}
		return preparedRequestBody{
			bytes:            encoded,
			defaultType:      "application/json",
			replayable:       true,
			hasExplicitBytes: true,
		}, nil
	case spec.FormBody != nil:
		encoded := []byte(spec.FormBody.Encode())
		return preparedRequestBody{
			bytes:            encoded,
			defaultType:      "application/x-www-form-urlencoded",
			replayable:       true,
			hasExplicitBytes: true,
		}, nil
	case spec.GetBody != nil:
		return preparedRequestBody{
			getBody:           spec.GetBody,
			replayable:        true,
			explicitContentLn: spec.ContentLength,
		}, nil
	case spec.BodyReader != nil:
		return preparedRequestBody{
			reader:            spec.BodyReader,
			replayable:        false,
			explicitContentLn: spec.ContentLength,
		}, nil
	default:
		return preparedRequestBody{
			replayable: true,
		}, nil
	}
}

func buildRequestURL(baseURL, rawPath string, query url.Values) (string, error) {
	rawPath = strings.TrimSpace(rawPath)
	baseURL = strings.TrimSpace(baseURL)

	var combined string
	if isAbsoluteHTTPURL(rawPath) {
		combined = rawPath
	} else if baseURL == "" {
		combined = rawPath
	} else if rawPath == "" {
		combined = baseURL
	} else if strings.HasPrefix(rawPath, "?") {
		combined = strings.TrimRight(baseURL, "/") + rawPath
	} else {
		combined = strings.TrimRight(baseURL, "/") + "/" + strings.TrimLeft(rawPath, "/")
	}

	if combined == "" {
		return "", errors.New("cloudkit: 请求 URL 不能为空")
	}

	parsed, err := url.Parse(combined)
	if err != nil {
		return "", fmt.Errorf("cloudkit: 解析请求 URL 失败：%w", err)
	}
	if len(query) > 0 {
		q := parsed.Query()
		for k, vals := range query {
			q.Del(k)
			for _, v := range vals {
				q.Add(k, v)
			}
		}
		parsed.RawQuery = q.Encode()
	}
	return parsed.String(), nil
}

func isAbsoluteHTTPURL(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func (c *Client) executeAttempt(
	ctx context.Context,
	snap clientSnapshot,
	method string,
	targetURL string,
	spec RequestSpec,
	prepared preparedRequestBody,
	attemptTimeout time.Duration,
	maxBytes int64,
	dispatchGrace time.Duration,
) (*Response, error) {
	attemptCtx := ctx
	cancelGrace := func() {}
	if dispatchGrace > 0 {
		attemptCtx, cancelGrace = WithDispatchGrace(ctx, dispatchGrace)
	}
	defer cancelGrace()

	cancelTimeout := func() {}
	if attemptTimeout > 0 {
		attemptCtx, cancelTimeout = context.WithTimeout(attemptCtx, attemptTimeout)
	}
	defer cancelTimeout()

	var (
		bodyReader io.Reader
		ownedBody  io.ReadCloser
	)
	switch {
	case prepared.hasExplicitBytes:
		bodyReader = bytes.NewReader(prepared.bytes)
	case prepared.getBody != nil:
		rc, err := prepared.getBody()
		if err != nil {
			return nil, fmt.Errorf("cloudkit: 构建请求体流失败：%w", err)
		}
		ownedBody = rc
		bodyReader = rc
	case prepared.reader != nil:
		bodyReader = prepared.reader
	}

	req, err := http.NewRequestWithContext(attemptCtx, method, targetURL, bodyReader)
	if err != nil {
		if ownedBody != nil {
			_ = ownedBody.Close()
		}
		return nil, fmt.Errorf("cloudkit: 创建 HTTP 请求失败：%w", err)
	}
	if prepared.getBody != nil {
		req.GetBody = prepared.getBody
	}
	if prepared.explicitContentLn > 0 {
		req.ContentLength = prepared.explicitContentLn
	}

	applyRequestHeaders(req.Header, snap.defaultHeaders, snap.userAgent, prepared.defaultType, spec.ContentType, spec.Headers)

	hc := *snap.httpClient
	// 超时已统一注入 attemptCtx，覆盖头读取与 Body 读取全过程，避免被客户端默认 Timeout 截断更长的单次请求。
	hc.Timeout = 0

	httpResp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer httpResp.Body.Close()

	limit := maxBytes + 1
	if maxBytes == math.MaxInt64 {
		limit = maxBytes
	}
	bodyData, readErr := io.ReadAll(io.LimitReader(httpResp.Body, limit))
	if readErr != nil {
		return nil, readErr
	}
	if maxBytes < math.MaxInt64 && int64(len(bodyData)) > maxBytes {
		return nil, fmt.Errorf("%w（限制 %s）", ErrResponseTooLarge, helpers.FormatBytes(maxBytes))
	}

	return &Response{
		StatusCode: httpResp.StatusCode,
		Header:     httpResp.Header.Clone(),
		Body:       bodyData,
		Request:    req,
	}, nil
}

func applyRequestHeaders(
	dst http.Header,
	defaultHeaders map[string]string,
	userAgent string,
	inferredContentType string,
	explicitContentType string,
	specHeaders http.Header,
) {
	for k, v := range defaultHeaders {
		dst.Set(k, v)
	}
	if userAgent != "" && dst.Get("User-Agent") == "" {
		dst.Set("User-Agent", userAgent)
	}
	if inferredContentType != "" {
		dst.Set("Content-Type", inferredContentType)
	}
	if explicitContentType != "" {
		dst.Set("Content-Type", explicitContentType)
	}
	for k, vals := range specHeaders {
		dst.Del(k)
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func defaultRetryIf(resp *Response, err error) bool {
	if err != nil {
		if errors.Is(err, ErrResponseTooLarge) || errors.Is(err, context.Canceled) {
			return false
		}
		if urlErr, ok := errors.AsType[*url.Error](err); ok && errors.Is(urlErr.Err, context.Canceled) {
			return false
		}
		return true
	}
	if resp != nil {
		return resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError
	}
	return false
}
