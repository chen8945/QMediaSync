package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
)

const (
	// ProtocolOpenAIChat 表示 OpenAI Chat Completions 兼容协议（所有存量用户的默认值）。
	ProtocolOpenAIChat = "openai_chat"
	// ProtocolOpenAIResponses 表示 OpenAI Responses API 协议。
	ProtocolOpenAIResponses = "openai_responses"
	// ProtocolAnthropicMessages 表示 Anthropic Messages API 协议。
	ProtocolAnthropicMessages = "anthropic_messages"
	// ProtocolGemini 表示 Google Gemini generateContent API 协议。
	ProtocolGemini = "gemini"

	// DefaultOpenAIBaseURL 是 OpenAI 协议未禁用回退时的默认接口基址。
	DefaultOpenAIBaseURL = "https://api.openai.com"
	// DefaultAnthropicBaseURL 是 Anthropic 协议未禁用回退时的默认接口基址。
	DefaultAnthropicBaseURL = "https://api.anthropic.com"
	// DefaultGeminiBaseURL 是 Gemini 协议未禁用回退时的默认接口基址。
	DefaultGeminiBaseURL = "https://generativelanguage.googleapis.com"

	// DefaultAPIBaseURL 是内置辅助模式使用的 SiliconFlow 默认接口地址。
	DefaultAPIBaseURL = "https://api.siliconflow.cn"
	// DefaultModel 是内置辅助模式使用的默认模型名称。
	DefaultModel = "Qwen/Qwen2.5-7B-Instruct"
	// DefaultPrompt 是默认的影视文件名识别提示词。
	DefaultPrompt = "从文件名中提取电影名称和年份；名称中不能包含点、下划线、横杠、斜杠等特殊字符\n"

	// DefaultTimeoutSeconds 是 AI 请求默认超时时间（秒）。
	DefaultTimeoutSeconds = 60
	// MinTimeoutSeconds 是 AI 请求允许的最小超时时间（秒）。
	MinTimeoutSeconds = 5
	// MaxTimeoutSeconds 是 AI 请求允许的最大超时时间（秒）。
	MaxTimeoutSeconds = 300

	// DefaultMaxRetries 是 AI 请求默认最大重试次数。
	DefaultMaxRetries = 1
	// DefaultRetryDelay 是 AI 请求重试初始退避间隔。
	DefaultRetryDelay = 1 * time.Second
	// DefaultMaxResponseBytes 是单次 AI 响应体允许读取的最大字节数（4 MiB）。
	DefaultMaxResponseBytes int64 = 4 << 20

	// TestMediaFilename 是连通性测试使用的标准影视文件名样本。
	TestMediaFilename = "[银色子弹字幕组][名侦探柯南][第74集 死神阵内杀人事件][WEBRIP][简日双语MP4/繁日双语MP4/简繁日多语MKV][1080P]"
	// TestExpectedMediaName 是连通性测试期望识别出的剧名。
	TestExpectedMediaName = "名侦探柯南"

	defaultAnthropicVersion   = "2023-06-01"
	defaultAnthropicMaxTokens = 1024
)

// SupportedProtocols 返回系统支持的全部 AI 协议机器值副本。
func SupportedProtocols() []string {
	return []string{
		ProtocolOpenAIChat,
		ProtocolOpenAIResponses,
		ProtocolAnthropicMessages,
		ProtocolGemini,
	}
}

// IsValidProtocol 判断给定协议名是否为受支持的 4 种通用 AI 协议之一。
func IsValidProtocol(p string) bool {
	switch p {
	case ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolAnthropicMessages, ProtocolGemini:
		return true
	default:
		return false
	}
}

// NormalizeProtocol 规范化协议名，空值或纯空白统一回退为 openai_chat。
func NormalizeProtocol(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ProtocolOpenAIChat
	}
	return trimmed
}

func defaultBaseURLForProtocol(protocol string) string {
	switch protocol {
	case ProtocolAnthropicMessages:
		return DefaultAnthropicBaseURL
	case ProtocolGemini:
		return DefaultGeminiBaseURL
	default:
		return DefaultOpenAIBaseURL
	}
}

// ProtocolAdapter 定义各 AI 协议适配器统一实现的媒体信息提取接口。
type ProtocolAdapter interface {
	Name() string
	ExtractMediaInfo(ctx context.Context, client *Client, systemPrompt, userInput string) (*MediaInfoResult, error)
}

// AdapterForProtocol 返回指定协议对应的 ProtocolAdapter 实现。
func AdapterForProtocol(protocol string) (ProtocolAdapter, error) {
	switch NormalizeProtocol(protocol) {
	case ProtocolOpenAIChat:
		return openAIChatAdapter{}, nil
	case ProtocolOpenAIResponses:
		return openAIResponsesAdapter{}, nil
	case ProtocolAnthropicMessages:
		return anthropicMessagesAdapter{}, nil
	case ProtocolGemini:
		return geminiAdapter{}, nil
	default:
		return nil, fmt.Errorf("%w：%s", ErrUnsupportedProtocol, strings.TrimSpace(protocol))
	}
}

func resolveOpenAIEndpoint(baseURL, suffix string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Host == "" {
		return "", errors.New("ai: 无效的接口基础地址")
	}
	trimmedPath := strings.TrimRight(parsed.Path, "/")
	lowerPath := strings.ToLower(trimmedPath)
	lowerSuffix := strings.ToLower(suffix)

	switch {
	case strings.HasSuffix(lowerPath, lowerSuffix):
		parsed.Path = trimmedPath
	case strings.HasSuffix(lowerPath, "/v1"):
		parsed.Path = trimmedPath + suffix
	default:
		parsed.Path = trimmedPath + "/v1" + suffix
	}
	parsed.RawPath = ""
	return parsed.String(), nil
}

func resolveGeminiEndpoint(baseURL, model string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Host == "" {
		return "", errors.New("ai: 无效的 Gemini 接口基础地址")
	}
	cleanModel := strings.TrimPrefix(strings.TrimSpace(model), "models/")
	if cleanModel == "" {
		return "", ErrModelRequired
	}
	trimmedPath := strings.TrimRight(parsed.Path, "/")
	lowerPath := strings.ToLower(trimmedPath)

	if strings.HasSuffix(lowerPath, ":generatecontent") {
		parsed.Path = trimmedPath
		parsed.RawPath = ""
		return parsed.String(), nil
	}

	var prefix string
	switch {
	case strings.HasSuffix(lowerPath, "/models"):
		prefix = trimmedPath
	case strings.HasSuffix(lowerPath, "/v1beta"), strings.HasSuffix(lowerPath, "/v1"):
		prefix = trimmedPath + "/models"
	default:
		prefix = trimmedPath + "/v1beta/models"
	}

	escapedModel := url.PathEscape(cleanModel)
	parsed.Path = prefix + "/" + cleanModel + ":generateContent"
	if escapedModel != cleanModel {
		parsed.RawPath = prefix + "/" + escapedModel + ":generateContent"
	} else {
		parsed.RawPath = ""
	}
	return parsed.String(), nil
}

// --- 1. openai_chat 协议适配器 ---

type openAIChatAdapter struct{}

type openAIChatRequest struct {
	Model          string                `json:"model"`
	Stream         bool                  `json:"stream"`
	Messages       []openAIChatMessage   `json:"messages"`
	ResponseFormat *openAIResponseFormat `json:"response_format,omitempty"`
}

type openAIChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openAIResponseFormat struct {
	Type string `json:"type"`
}

type openAIChatResponse struct {
	Choices []struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

func (openAIChatAdapter) Name() string { return ProtocolOpenAIChat }

func (openAIChatAdapter) ExtractMediaInfo(ctx context.Context, client *Client, systemPrompt, userInput string) (*MediaInfoResult, error) {
	endpoint, err := resolveOpenAIEndpoint(client.baseURL, "/chat/completions")
	if err != nil {
		return nil, err
	}

	send := func(withResponseFormat bool) (*cloudkit.Response, error) {
		body := openAIChatRequest{
			Model:  client.modelName,
			Stream: false,
			Messages: []openAIChatMessage{
				{Role: "system", Content: systemPrompt},
				{Role: "user", Content: userInput},
			},
		}
		if withResponseFormat {
			body.ResponseFormat = &openAIResponseFormat{Type: "json_object"}
		}
		return client.doRequest(ctx, func() cloudkit.RequestSpec {
			headers := make(http.Header)
			if client.apiKey != "" {
				headers.Set("Authorization", "Bearer "+client.apiKey)
			}
			return cloudkit.RequestSpec{
				Method:   http.MethodPost,
				Path:     endpoint,
				Headers:  headers,
				JSONBody: body,
			}
		})
	}

	resp, err := send(true)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusBadRequest && shouldRetryWithoutResponseFormat(resp.Body) {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("AI openai_chat 上游拒绝 response_format 参数，自动移除后重试一次")
		}
		resp, err = send(false)
		if err != nil {
			return nil, err
		}
	}
	if !resp.IsSuccess() {
		return nil, client.parseAPIError(resp)
	}

	var decoded openAIChatResponse
	if err := resp.DecodeJSON(&decoded); err != nil {
		return nil, fmt.Errorf("解析 AI openai_chat 响应失败：%w", err)
	}
	if len(decoded.Choices) == 0 {
		return nil, ErrEmptyResponse
	}
	content := extractOpenAIMessageContent(decoded.Choices[0].Message.Content)
	if strings.TrimSpace(content) == "" {
		return nil, ErrEmptyResponse
	}
	return ParseMediaInfoJSON(content)
}

func extractOpenAIMessageContent(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var direct string
	if err := json.Unmarshal(raw, &direct); err == nil {
		return direct
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var chunks []string
		for _, p := range parts {
			if p.Type != "" && p.Type != "text" && p.Type != "output_text" {
				continue
			}
			if strings.TrimSpace(p.Text) != "" {
				chunks = append(chunks, p.Text)
			}
		}
		return strings.Join(chunks, "\n")
	}
	return ""
}

func shouldRetryWithoutResponseFormat(body []byte) bool {
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "response_format") || strings.Contains(lower, "json_object")
}

// --- 2. openai_responses 协议适配器 ---

type openAIResponsesAdapter struct{}

type openAIResponsesRequest struct {
	Model        string                  `json:"model"`
	Instructions string                  `json:"instructions,omitempty"`
	Input        string                  `json:"input"`
	Text         *openAIResponsesTextCfg `json:"text,omitempty"`
}

type openAIResponsesTextCfg struct {
	Format *openAIResponseFormat `json:"format,omitempty"`
}

type openAIResponsesResponse struct {
	OutputText string `json:"output_text"`
	Output     []struct {
		Type    string `json:"type"`
		Role    string `json:"role"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"output"`
}

func (openAIResponsesAdapter) Name() string { return ProtocolOpenAIResponses }

func (openAIResponsesAdapter) ExtractMediaInfo(ctx context.Context, client *Client, systemPrompt, userInput string) (*MediaInfoResult, error) {
	endpoint, err := resolveOpenAIEndpoint(client.baseURL, "/responses")
	if err != nil {
		return nil, err
	}

	send := func(withFormat bool) (*cloudkit.Response, error) {
		body := openAIResponsesRequest{
			Model:        client.modelName,
			Instructions: systemPrompt,
			Input:        userInput,
		}
		if withFormat {
			body.Text = &openAIResponsesTextCfg{
				Format: &openAIResponseFormat{Type: "json_object"},
			}
		}
		return client.doRequest(ctx, func() cloudkit.RequestSpec {
			headers := make(http.Header)
			if client.apiKey != "" {
				headers.Set("Authorization", "Bearer "+client.apiKey)
			}
			return cloudkit.RequestSpec{
				Method:   http.MethodPost,
				Path:     endpoint,
				Headers:  headers,
				JSONBody: body,
			}
		})
	}

	resp, err := send(true)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusBadRequest && shouldRetryWithoutResponsesFormat(resp.Body) {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("AI openai_responses 上游拒绝 text.format 参数，自动移除后重试一次")
		}
		resp, err = send(false)
		if err != nil {
			return nil, err
		}
	}
	if !resp.IsSuccess() {
		return nil, client.parseAPIError(resp)
	}

	var decoded openAIResponsesResponse
	if err := resp.DecodeJSON(&decoded); err != nil {
		return nil, fmt.Errorf("解析 AI openai_responses 响应失败：%w", err)
	}

	text := strings.TrimSpace(decoded.OutputText)
	if text == "" {
		var chunks []string
		for _, item := range decoded.Output {
			if item.Type != "" && item.Type != "message" {
				continue
			}
			for _, part := range item.Content {
				if part.Type != "" && part.Type != "output_text" && part.Type != "text" {
					continue
				}
				if strings.TrimSpace(part.Text) != "" {
					chunks = append(chunks, part.Text)
				}
			}
		}
		text = strings.Join(chunks, "\n")
	}
	if strings.TrimSpace(text) == "" {
		return nil, ErrEmptyResponse
	}
	return ParseMediaInfoJSON(text)
}

func shouldRetryWithoutResponsesFormat(body []byte) bool {
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "text.format") || strings.Contains(lower, "json_object") || strings.Contains(lower, "response_format")
}

// --- 3. anthropic_messages 协议适配器 ---

type anthropicMessagesAdapter struct{}

type anthropicMessagesRequest struct {
	Model     string              `json:"model"`
	MaxTokens int                 `json:"max_tokens"`
	System    string              `json:"system,omitempty"`
	Messages  []openAIChatMessage `json:"messages"`
}

type anthropicMessagesResponse struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

func (anthropicMessagesAdapter) Name() string { return ProtocolAnthropicMessages }

func (anthropicMessagesAdapter) ExtractMediaInfo(ctx context.Context, client *Client, systemPrompt, userInput string) (*MediaInfoResult, error) {
	endpoint, err := resolveOpenAIEndpoint(client.baseURL, "/messages")
	if err != nil {
		return nil, err
	}

	body := anthropicMessagesRequest{
		Model:     client.modelName,
		MaxTokens: defaultAnthropicMaxTokens,
		System:    systemPrompt,
		Messages: []openAIChatMessage{
			{Role: "user", Content: userInput},
		},
	}

	resp, err := client.doRequest(ctx, func() cloudkit.RequestSpec {
		headers := make(http.Header)
		if client.apiKey != "" {
			headers.Set("x-api-key", client.apiKey)
		}
		headers.Set("anthropic-version", defaultAnthropicVersion)
		return cloudkit.RequestSpec{
			Method:   http.MethodPost,
			Path:     endpoint,
			Headers:  headers,
			JSONBody: body,
		}
	})
	if err != nil {
		return nil, err
	}
	if !resp.IsSuccess() {
		return nil, client.parseAPIError(resp)
	}

	var decoded anthropicMessagesResponse
	if err := resp.DecodeJSON(&decoded); err != nil {
		return nil, fmt.Errorf("解析 AI anthropic_messages 响应失败：%w", err)
	}

	var chunks []string
	for _, block := range decoded.Content {
		if block.Type != "" && block.Type != "text" {
			continue
		}
		if strings.TrimSpace(block.Text) != "" {
			chunks = append(chunks, block.Text)
		}
	}
	text := strings.Join(chunks, "\n")
	if strings.TrimSpace(text) == "" {
		return nil, ErrEmptyResponse
	}
	return ParseMediaInfoJSON(text)
}

// --- 4. gemini 协议适配器 ---

type geminiAdapter struct{}

type geminiGenerateContentRequest struct {
	SystemInstruction *geminiContent          `json:"systemInstruction,omitempty"`
	Contents          []geminiContent         `json:"contents"`
	GenerationConfig  *geminiGenerationConfig `json:"generationConfig,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text    string `json:"text,omitempty"`
	Thought bool   `json:"thought,omitempty"`
}

type geminiGenerationConfig struct {
	ResponseMimeType string `json:"responseMimeType,omitempty"`
}

type geminiGenerateContentResponse struct {
	Candidates []struct {
		Content struct {
			Parts []geminiPart `json:"parts"`
		} `json:"content"`
	} `json:"candidates"`
}

func (geminiAdapter) Name() string { return ProtocolGemini }

func (geminiAdapter) ExtractMediaInfo(ctx context.Context, client *Client, systemPrompt, userInput string) (*MediaInfoResult, error) {
	endpoint, err := resolveGeminiEndpoint(client.baseURL, client.modelName)
	if err != nil {
		return nil, err
	}

	send := func(withMimeType bool) (*cloudkit.Response, error) {
		body := geminiGenerateContentRequest{
			SystemInstruction: &geminiContent{
				Parts: []geminiPart{{Text: systemPrompt}},
			},
			Contents: []geminiContent{
				{
					Role:  "user",
					Parts: []geminiPart{{Text: userInput}},
				},
			},
		}
		if withMimeType {
			body.GenerationConfig = &geminiGenerationConfig{
				ResponseMimeType: "application/json",
			}
		}
		return client.doRequest(ctx, func() cloudkit.RequestSpec {
			headers := make(http.Header)
			if client.apiKey != "" {
				headers.Set("x-goog-api-key", client.apiKey)
			}
			return cloudkit.RequestSpec{
				Method:   http.MethodPost,
				Path:     endpoint,
				Headers:  headers,
				JSONBody: body,
			}
		})
	}

	resp, err := send(true)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusBadRequest && shouldRetryWithoutGeminiMimeType(resp.Body) {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("AI gemini 上游拒绝 responseMimeType 参数，自动移除后重试一次")
		}
		resp, err = send(false)
		if err != nil {
			return nil, err
		}
	}
	if !resp.IsSuccess() {
		return nil, client.parseAPIError(resp)
	}

	var decoded geminiGenerateContentResponse
	if err := resp.DecodeJSON(&decoded); err != nil {
		return nil, fmt.Errorf("解析 AI gemini 响应失败：%w", err)
	}
	if len(decoded.Candidates) == 0 {
		return nil, ErrEmptyResponse
	}
	var chunks []string
	for _, part := range decoded.Candidates[0].Content.Parts {
		if part.Thought {
			continue
		}
		if strings.TrimSpace(part.Text) != "" {
			chunks = append(chunks, part.Text)
		}
	}
	text := strings.Join(chunks, "\n")
	if strings.TrimSpace(text) == "" {
		return nil, ErrEmptyResponse
	}
	return ParseMediaInfoJSON(text)
}

func shouldRetryWithoutGeminiMimeType(body []byte) bool {
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "responsemimetype") || strings.Contains(lower, "response_mime_type")
}
