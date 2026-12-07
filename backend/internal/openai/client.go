package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
)

const (
	// DefaultBaseURL 是默认的 OpenAI API 基础地址。
	DefaultBaseURL = "https://api.openai.com"
	// 重试配置
	DEFAULT_MAX_RETRIES = 1
	DEFAULT_RETRY_DELAY = 1

	// 超时配置
	DEFAULT_TIMEOUT = 60 // 秒

	DEFAULT_API_BASE_URL = "https://api.siliconflow.cn"
	DEFAULT_MODEL_NAME   = "Qwen/Qwen2.5-7B-Instruct"

	DEFAULT_MOVIE_PROMPT = "从文件名中提取电影名称和年份；名称中不能包含点、下划线、横杠、斜杠等特殊字符\n"

	maxRetryAfterDelay = 60 * time.Second
)

// Client 表示 OpenAI API 客户端。
type Client struct {
	mu            sync.RWMutex
	httpClient    *cloudkit.Client
	apiKey        string
	modelName     string
	timeout       time.Duration
	maxRetries    int
	hasMaxRetries bool
}

// ChatCompletionRequest 表示聊天补全请求。
type ChatCompletionRequest struct {
	Model    string    `json:"model"`
	Stream   bool      `json:"stream"`
	Messages []Message `json:"messages"`
}

// Message 表示聊天补全消息。
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ChatCompletionResponse 表示聊天补全响应。
type ChatCompletionResponse struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	Model   string   `json:"model"`
	Choices []Choice `json:"choices"`
	Usage   Usage    `json:"usage"`
}

// Choice 表示聊天补全响应中的候选项。
type Choice struct {
	Index        int     `json:"index"`
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

// Usage 表示 Token 用量信息。
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// RequestConfig 表示请求配置。
type RequestConfig struct {
	Timeout    time.Duration
	MaxRetries int
	RetryDelay time.Duration
}

type OpenAIError struct {
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
	Message string `json:"message"`
}

// DefaultRequestConfig 返回默认请求配置。
func DefaultRequestConfig() *RequestConfig {
	return &RequestConfig{
		Timeout:    time.Duration(DEFAULT_TIMEOUT) * time.Second,
		MaxRetries: DEFAULT_MAX_RETRIES,
		RetryDelay: time.Duration(DEFAULT_RETRY_DELAY) * time.Second,
	}
}

// NewClient 创建新的 OpenAI API 客户端。
func NewClient(apiKey, baseUrl, modelName string, timeout int) *Client {
	client, err := NewClientWithProxy(apiKey, baseUrl, modelName, timeout, "")
	if err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Errorf("初始化 OpenAI 客户端失败：%s", helpers.SafeLogError(err, apiKey))
	}
	return client
}

// NewClientWithProxy 创建带可选出站代理的 OpenAI API 客户端。
func NewClientWithProxy(apiKey, baseUrl, modelName string, timeout int, proxyURL string) (*Client, error) {
	if timeout <= 0 {
		timeout = DEFAULT_TIMEOUT
	}
	if strings.TrimSpace(baseUrl) == "" {
		baseUrl = DefaultBaseURL
	}
	reqTimeout := time.Duration(timeout) * time.Second

	httpClient, err := cloudkit.NewClient(cloudkit.ClientConfig{
		BaseURL:  baseUrl,
		Timeout:  reqTimeout,
		ProxyURL: proxyURL,
		DefaultHeaders: map[string]string{
			"Accept":       "application/json",
			"Content-Type": "application/json",
		},
	})
	if err != nil {
		return nil, err
	}

	return &Client{
		httpClient: httpClient,
		apiKey:     apiKey,
		modelName:  modelName,
		timeout:    reqTimeout,
	}, nil
}

// SetTransport 替换底层 HTTP 传输实现，主要用于测试。
func (c *Client) SetTransport(rt http.RoundTripper) {
	if c == nil || c.httpClient == nil {
		return
	}
	c.httpClient.SetTransport(rt)
}

// SetMaxRetries 设置客户端默认最大重试次数（小于 0 时夹断为 0）。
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
	return DEFAULT_MAX_RETRIES
}

// Close 释放本客户端持有的私有连接资源。
func (c *Client) Close() error {
	if c == nil || c.httpClient == nil {
		return nil
	}
	return c.httpClient.Close()
}

type MediaInfoAI struct {
	Name string `json:"name"`
	Year int    `json:"year"`
}

func (c *Client) TakeMoiveName(ctx context.Context, filename string, prompt string) (*MediaInfoAI, error) {
	message := []Message{{
		Role:    "user",
		Content: fmt.Sprintf("%s\n输出格式：请严格按以下 JSON 格式返回，不要添加任何其他内容：{\"name\": \"提取出的影视剧名称\", \"year\": 年份或 0}\n现在请处理文件名：%s", prompt, filename),
	}}

	resp, err := c.CreateChatCompletion(ctx, message, nil)
	if err != nil {
		return nil, err
	}
	if len(resp.Choices) == 0 {
		return nil, fmt.Errorf("AI 响应未包含识别结果")
	}
	jsonContent := resp.Choices[0].Message.Content
	var mediaInfo MediaInfoAI
	// 先去掉首尾的特殊字符
	startChars := "```json\n"
	endChars := "\n```"
	jsonContent = strings.TrimPrefix(jsonContent, startChars)
	jsonContent = strings.TrimSuffix(jsonContent, endChars)
	if err := json.Unmarshal([]byte(jsonContent), &mediaInfo); err != nil {
		return nil, fmt.Errorf("解析 JSON 响应失败：%v，原始数据：%s", err, jsonContent)
	}
	return &mediaInfo, nil
}

// CreateChatCompletion 创建聊天补全。
func (c *Client) CreateChatCompletion(ctx context.Context, message []Message, options *RequestConfig) (*ChatCompletionResponse, error) {
	if c == nil || c.httpClient == nil {
		return nil, errors.New("openai: client 不能为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	reqBody := ChatCompletionRequest{
		Model:    c.modelName,
		Stream:   false,
		Messages: message,
	}

	buildSpec := func() cloudkit.RequestSpec {
		headers := make(http.Header)
		headers.Set("Authorization", "Bearer "+c.apiKey)
		return cloudkit.RequestSpec{
			Method:   http.MethodPost,
			Path:     "/v1/chat/completions",
			Headers:  headers,
			JSONBody: reqBody,
		}
	}

	response, err := c.doRequest(ctx, buildSpec, options)
	if err != nil {
		return nil, err
	}

	if !response.IsSuccess() {
		var openAIError OpenAIError
		if err := json.Unmarshal(response.Body, &openAIError); err == nil {
			msg := openAIError.Error.Message
			if strings.TrimSpace(msg) == "" {
				msg = openAIError.Message
			}
			if strings.TrimSpace(msg) != "" {
				return nil, helpers.WithLogSecrets(fmt.Errorf("%s", msg), c.apiKey)
			}
		}
		return nil, helpers.WithLogSecrets(fmt.Errorf("OpenAI API 请求失败（HTTP %d）", response.StatusCode), c.apiKey)
	}

	var resp ChatCompletionResponse
	if err := response.DecodeJSON(&resp); err != nil {
		return nil, helpers.WithLogSecrets(fmt.Errorf("解析 OpenAI 响应失败：%w", err), c.apiKey)
	}
	return &resp, nil
}

// doRequest 执行带重试逻辑的 HTTP 请求；仅对传输错误、429（遵循 Retry-After）和 5xx 重试，4xx 客户端错误立即短路。
func (c *Client) doRequest(ctx context.Context, buildSpec func() cloudkit.RequestSpec, options *RequestConfig) (*cloudkit.Response, error) {
	cfg := DefaultRequestConfig()
	cfg.Timeout = c.timeout
	cfg.MaxRetries = c.defaultMaxRetries()
	if options != nil {
		cfg.MaxRetries = max(0, options.MaxRetries)
		cfg.RetryDelay = max(0, options.RetryDelay)
		if options.Timeout > 0 {
			cfg.Timeout = options.Timeout
		}
	}

	attemptOpts := cloudkit.WithRetries(0).WithTimeout(cfg.Timeout).WithLogSecrets(c.apiKey)

	for attempt := 0; attempt <= cfg.MaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		resp, err := c.httpClient.Do(ctx, buildSpec(), attemptOpts)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}

		if err == nil && resp.IsSuccess() {
			return resp, nil
		}

		shouldRetry, delay := classifyRetry(resp, err, cfg.RetryDelay)
		if !shouldRetry || attempt >= cfg.MaxRetries {
			if err != nil {
				return nil, helpers.WithLogSecrets(err, c.apiKey)
			}
			return resp, nil
		}

		if helpers.AppLogger != nil {
			if err != nil {
				helpers.AppLogger.Warnf("OpenAI POST /v1/chat/completions 请求失败，将在 %.2f 秒后重试（第 %d 次），原因：%s",
					delay.Seconds(), attempt+1, helpers.SafeLogError(err, c.apiKey))
			} else {
				helpers.AppLogger.Warnf("OpenAI POST /v1/chat/completions 返回 HTTP %d，将在 %.2f 秒后重试（第 %d 次）",
					resp.StatusCode, delay.Seconds(), attempt+1)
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

	return nil, errors.New("openai: 请求未返回有效结果")
}

func classifyRetry(resp *cloudkit.Response, err error, defaultDelay time.Duration) (bool, time.Duration) {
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
		if isInsufficientQuotaError(resp.Body) {
			return false, 0
		}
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
