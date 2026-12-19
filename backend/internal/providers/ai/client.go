package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
)

const maxRetryAfterDelay = 60 * time.Second

var (
	// ErrBaseURLRequired 表示严格模式下接口基础地址为空。
	ErrBaseURLRequired = errors.New("ai: 接口地址不能为空")
	// ErrUnsupportedProtocol 表示请求了不受支持的 AI 协议。
	ErrUnsupportedProtocol = errors.New("ai: 不支持的 AI 协议")
	// ErrModelRequired 表示模型名称为空。
	ErrModelRequired = errors.New("ai: 模型名称不能为空")
	// ErrEmptyResponse 表示上游响应中未包含任何可用文本结果。
	ErrEmptyResponse = errors.New("AI 响应未包含识别结果")
)

// Config 定义多协议 AI 客户端的构造参数。
type Config struct {
	Protocol          string
	BaseURL           string
	APIKey            string
	Model             string
	Prompt            string
	Timeout           time.Duration
	ProxyURL          string
	MaxRetries        *int
	RetryDelay        time.Duration
	MaxResponseBytes  int64
	NoFallbackBaseURL bool
}

// Retries 返回非负整数指针，用于在 Config 中显式指定 MaxRetries（含 0）。
func Retries(n int) *int {
	v := max(0, n)
	return &v
}

// Client 表示统一的多协议 AI 客户端。
type Client struct {
	mu            sync.RWMutex
	httpClient    *cloudkit.Client
	protocol      string
	adapter       ProtocolAdapter
	baseURL       string
	apiKey        string
	modelName     string
	defaultPrompt string
	timeout       time.Duration
	retryDelay    time.Duration
	maxRetries    int
	hasMaxRetries bool
}

type apiErrorEnvelope struct {
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
	Message string `json:"message"`
}

type redactedError struct {
	cause  error
	secret string
}

func (e *redactedError) Error() string {
	if e == nil || e.cause == nil {
		return ""
	}
	return helpers.RedactSensitiveLog(e.cause.Error(), e.secret)
}

func (e *redactedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// NewClient 根据 Config 构造多协议 AI 客户端；若代理或基础地址非法直接返回错误，绝不静默降级。
func NewClient(cfg Config) (*Client, error) {
	protocol := NormalizeProtocol(cfg.Protocol)
	if !IsValidProtocol(protocol) {
		return nil, fmt.Errorf("%w：%s", ErrUnsupportedProtocol, strings.TrimSpace(cfg.Protocol))
	}
	adapter, err := AdapterForProtocol(protocol)
	if err != nil {
		return nil, err
	}

	apiKey := strings.TrimSpace(cfg.APIKey)
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		if cfg.NoFallbackBaseURL {
			return nil, ErrBaseURLRequired
		}
		baseURL = defaultBaseURLForProtocol(protocol)
	}
	parsedBase, err := url.Parse(baseURL)
	if err != nil || parsedBase.Host == "" || (parsedBase.Scheme != "http" && parsedBase.Scheme != "https") {
		return nil, redactWithSecret(errors.New("ai: 接口地址必须是有效的 HTTP/HTTPS URL"), apiKey)
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = time.Duration(DefaultTimeoutSeconds) * time.Second
	}
	retryDelay := cfg.RetryDelay
	if retryDelay <= 0 {
		retryDelay = DefaultRetryDelay
	}
	maxResponseBytes := cfg.MaxResponseBytes
	if maxResponseBytes <= 0 {
		maxResponseBytes = DefaultMaxResponseBytes
	}

	httpClient, err := cloudkit.NewClient(cloudkit.ClientConfig{
		BaseURL:               baseURL,
		Timeout:               timeout,
		ResponseHeaderTimeout: timeout,
		ProxyURL:              strings.TrimSpace(cfg.ProxyURL),
		MaxResponseBytes:      maxResponseBytes,
		DefaultHeaders: map[string]string{
			"Accept":       "application/json",
			"Content-Type": "application/json",
		},
	})
	if err != nil {
		return nil, redactWithSecret(err, apiKey)
	}

	defaultPrompt := strings.TrimSpace(cfg.Prompt)
	if defaultPrompt == "" {
		defaultPrompt = DefaultPrompt
	}

	c := &Client{
		httpClient:    httpClient,
		protocol:      protocol,
		adapter:       adapter,
		baseURL:       baseURL,
		apiKey:        apiKey,
		modelName:     strings.TrimSpace(cfg.Model),
		defaultPrompt: defaultPrompt,
		timeout:       timeout,
		retryDelay:    retryDelay,
	}
	if cfg.MaxRetries != nil {
		c.maxRetries = max(0, *cfg.MaxRetries)
		c.hasMaxRetries = true
	}
	return c, nil
}

// Protocol 返回客户端当前使用的协议名。
func (c *Client) Protocol() string {
	if c == nil {
		return ""
	}
	return c.protocol
}

// BaseURL 返回客户端当前使用的接口基础地址。
func (c *Client) BaseURL() string {
	if c == nil {
		return ""
	}
	return c.baseURL
}

// Model 返回客户端当前配置的模型名称。
func (c *Client) Model() string {
	if c == nil {
		return ""
	}
	return c.modelName
}

// Timeout 返回客户端单次请求超时时间。
func (c *Client) Timeout() time.Duration {
	if c == nil {
		return 0
	}
	return c.timeout
}

// SetTransport 替换底层 HTTP 传输实现，主要用于测试。
func (c *Client) SetTransport(rt http.RoundTripper) {
	if c == nil || c.httpClient == nil {
		return
	}
	c.httpClient.SetTransport(rt)
}

// SetMaxRetries 设置客户端默认最大重试次数（小于 0 时夹断为 0），并发安全。
func (c *Client) SetMaxRetries(n int) {
	if c == nil {
		return
	}
	n = max(0, n)
	c.mu.Lock()
	c.maxRetries = n
	c.hasMaxRetries = true
	c.mu.Unlock()
}

func (c *Client) defaultMaxRetries() int {
	c.mu.RLock()
	hasOverride := c.hasMaxRetries
	maxRetries := c.maxRetries
	c.mu.RUnlock()
	if hasOverride {
		return maxRetries
	}
	return DefaultMaxRetries
}

// Close 释放客户端持有的底层连接资源。
func (c *Client) Close() error {
	if c == nil || c.httpClient == nil {
		return nil
	}
	return c.httpClient.Close()
}

// ExtractMediaInfo 调用当前协议适配器从文件名或目录名中提取影视名称与年份。
func (c *Client) ExtractMediaInfo(ctx context.Context, filename string, prompt string) (*MediaInfoResult, error) {
	if c == nil || c.httpClient == nil || c.adapter == nil {
		return nil, errors.New("ai: client 不能为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(c.modelName) == "" {
		return nil, ErrModelRequired
	}

	effectivePrompt := strings.TrimSpace(prompt)
	if effectivePrompt == "" {
		effectivePrompt = c.defaultPrompt
	}
	if strings.TrimSpace(effectivePrompt) == "" {
		effectivePrompt = DefaultPrompt
	}

	systemPrompt := fmt.Sprintf("%s\n输出格式：请严格按以下 JSON 格式返回，不要添加任何其他内容：{\"name\": \"提取出的影视剧名称\", \"year\": 年份或 0}", effectivePrompt)
	userInput := fmt.Sprintf("现在请处理文件名：%s", filename)

	result, err := c.adapter.ExtractMediaInfo(ctx, c, systemPrompt, userInput)
	if err != nil {
		return nil, redactWithSecret(err, c.apiKey)
	}
	return result, nil
}

// TakeMediaInfo 是 ExtractMediaInfo 的兼容别名。
func (c *Client) TakeMediaInfo(ctx context.Context, filename string, prompt string) (*MediaInfoResult, error) {
	return c.ExtractMediaInfo(ctx, filename, prompt)
}

// TestConnection 使用标准样本测试 AI 连通性与识别结果准确性。
func (c *Client) TestConnection(ctx context.Context, prompt string) error {
	media, err := c.ExtractMediaInfo(ctx, TestMediaFilename, prompt)
	if err != nil {
		return err
	}
	if media == nil || strings.TrimSpace(media.Name) != TestExpectedMediaName {
		return fmt.Errorf("测试 AI 识别失败，识别出的电影名称不是%s", TestExpectedMediaName)
	}
	return nil
}

// doRequest 执行带指数退避重试的 HTTP 请求：仅对传输错误、429（遵循 Retry-After 且对 insufficient_quota 短路）和 5xx 重试，其余 4xx 立即返回。
func (c *Client) doRequest(ctx context.Context, buildSpec func() cloudkit.RequestSpec) (*cloudkit.Response, error) {
	maxRetries := c.defaultMaxRetries()
	baseDelay := c.retryDelay
	if baseDelay <= 0 {
		baseDelay = DefaultRetryDelay
	}
	attemptOpts := cloudkit.WithRetries(0).WithTimeout(c.timeout).WithLogSecrets(c.apiKey)

	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, redactWithSecret(err, c.apiKey)
		}

		resp, err := c.httpClient.Do(ctx, buildSpec(), attemptOpts)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, redactWithSecret(ctxErr, c.apiKey)
		}

		if err == nil && resp.IsSuccess() {
			return resp, nil
		}

		shouldRetry, delay := classifyRetry(resp, err, baseDelay, attempt)
		if !shouldRetry || attempt >= maxRetries {
			if err != nil {
				return nil, redactWithSecret(err, c.apiKey)
			}
			return resp, nil
		}

		if helpers.AppLogger != nil {
			if err != nil {
				helpers.AppLogger.Warnf("AI %s 请求失败，将在 %s后重试（第 %d 次），原因：%s",
					c.protocol, helpers.FormatDuration(delay), attempt+1, helpers.SafeLogError(err, c.apiKey))
			} else {
				helpers.AppLogger.Warnf("AI %s 返回 HTTP %d，将在 %s后重试（第 %d 次）",
					c.protocol, resp.StatusCode, helpers.FormatDuration(delay), attempt+1)
			}
		}

		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, redactWithSecret(ctx.Err(), c.apiKey)
			case <-timer.C:
			}
		}
	}

	return nil, errors.New("ai: 请求未返回有效结果")
}

func (c *Client) parseAPIError(resp *cloudkit.Response) error {
	if resp == nil {
		return errors.New("AI API 请求失败：响应为空")
	}
	var envelope apiErrorEnvelope
	if err := json.Unmarshal(resp.Body, &envelope); err == nil {
		msg := strings.TrimSpace(envelope.Error.Message)
		if msg == "" {
			msg = strings.TrimSpace(envelope.Message)
		}
		if msg != "" {
			return redactWithSecret(errors.New(msg), c.apiKey)
		}
	}
	if statusText := http.StatusText(resp.StatusCode); statusText != "" {
		return redactWithSecret(fmt.Errorf("AI API 请求失败（HTTP %d %s）", resp.StatusCode, statusText), c.apiKey)
	}
	return redactWithSecret(fmt.Errorf("AI API 请求失败（HTTP %d）", resp.StatusCode), c.apiKey)
}

func redactWithSecret(err error, secret string) error {
	if err == nil || secret == "" {
		return err
	}
	return helpers.WithLogSecrets(&redactedError{cause: err, secret: secret}, secret)
}

func classifyRetry(resp *cloudkit.Response, err error, baseDelay time.Duration, attempt int) (bool, time.Duration) {
	if err != nil {
		if errors.Is(err, cloudkit.ErrResponseTooLarge) || errors.Is(err, context.Canceled) {
			return false, 0
		}
		return true, exponentialBackoff(baseDelay, attempt)
	}
	if resp == nil {
		return false, 0
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		if isInsufficientQuotaError(resp.Body) {
			return false, 0
		}
		delay := cloudkit.ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		if delay <= 0 {
			delay = exponentialBackoff(baseDelay, attempt)
		} else {
			delay = min(delay, maxRetryAfterDelay)
		}
		return true, delay
	}
	if resp.StatusCode >= http.StatusInternalServerError {
		return true, exponentialBackoff(baseDelay, attempt)
	}
	return false, 0
}

func exponentialBackoff(baseDelay time.Duration, attempt int) time.Duration {
	if baseDelay <= 0 {
		return 0
	}
	shift := min(max(attempt, 0), 10)
	delay := baseDelay << shift
	if delay <= 0 || delay > maxRetryAfterDelay {
		return maxRetryAfterDelay
	}
	return delay
}

func isInsufficientQuotaError(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	var payload struct {
		Error struct {
			Code json.RawMessage `json:"code"`
			Type json.RawMessage `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return false
	}
	for _, raw := range []json.RawMessage{payload.Error.Code, payload.Error.Type} {
		if len(raw) == 0 {
			continue
		}
		var value string
		if err := json.Unmarshal(raw, &value); err == nil && strings.EqualFold(strings.TrimSpace(value), "insufficient_quota") {
			return true
		}
	}
	return false
}
