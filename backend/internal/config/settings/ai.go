package settings

import (
	"context"
	"errors"
	"strings"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/providers/ai"
)

// GetAIPrompt 获取 AI 识别提示词；留空时回退默认提示词。
func GetAIPrompt(s *models.ScrapeSettings) string {
	if s == nil || strings.TrimSpace(s.AiPrompt) == "" {
		return ai.DefaultPrompt
	}
	return s.AiPrompt
}

// GetAIProtocol 获取规范化后的 AI 协议类型。
func GetAIProtocol(s *models.ScrapeSettings) string {
	if s == nil {
		return ai.NormalizeProtocol("")
	}
	return ai.NormalizeProtocol(s.AIProtocol)
}

// GetAIProxyURL 返回 AI 请求生效的出站代理地址；代理开关关闭时返回空（直连）。
func GetAIProxyURL(s *models.ScrapeSettings) string {
	if s != nil && s.AIEnableProxy {
		return GetHTTPProxy()
	}
	return ""
}

// usesBuiltinAIDefault 仅在辅助模式、OpenAI Chat 协议且三项自定义凭据均留空时启用内置 SiliconFlow 默认配置，
// 避免在用户填写自定义端点或私钥时发生跨供应商凭据泄露或地址错配。
func usesBuiltinAIDefault(s *models.ScrapeSettings) bool {
	if s == nil {
		return false
	}
	return s.EnableAi == models.AiActionAssist &&
		GetAIProtocol(s) == ai.ProtocolOpenAIChat &&
		strings.TrimSpace(s.AiApiKey) == "" &&
		strings.TrimSpace(s.AiBaseUrl) == "" &&
		strings.TrimSpace(s.AiModelName) == ""
}

// GetAIApiKey 返回 AI 识别生效的 API Key；仅在命中内置默认条件时回退内置密钥。
func GetAIApiKey(s *models.ScrapeSettings) string {
	if s == nil {
		return ""
	}
	if usesBuiltinAIDefault(s) {
		return helpers.DEFAULT_SC_API_KEY
	}
	return s.AiApiKey
}

// GetAIBaseURL 返回 AI 识别生效的接口基础地址。
func GetAIBaseURL(s *models.ScrapeSettings) string {
	if s == nil {
		return ""
	}
	if usesBuiltinAIDefault(s) {
		return ai.DefaultAPIBaseURL
	}
	return s.AiBaseUrl
}

// GetAITimeout 返回 AI 识别生效的超时时间（秒）。
func GetAITimeout(s *models.ScrapeSettings) int {
	if s == nil || s.AiTimeoutSeconds <= 0 {
		return ai.DefaultTimeoutSeconds
	}
	return s.AiTimeoutSeconds
}

// GetAIModelName 返回 AI 识别生效的模型名称。
func GetAIModelName(s *models.ScrapeSettings) string {
	if s == nil {
		return ""
	}
	if usesBuiltinAIDefault(s) {
		return ai.DefaultModel
	}
	return s.AiModelName
}

// NewAIClient 根据刮削配置快照构造独立的 AI 客户端。
func NewAIClient(s *models.ScrapeSettings) (*ai.Client, error) {
	if s == nil {
		return nil, errors.New("AI 识别设置为空")
	}
	baseURL := strings.TrimSpace(GetAIBaseURL(s))
	apiKey := strings.TrimSpace(GetAIApiKey(s))
	modelName := strings.TrimSpace(GetAIModelName(s))
	if usesBuiltinAIDefault(s) {
		if apiKey == "" {
			return nil, errors.New("未配置内置 AI 密钥，请填写自定义 AI 接口配置")
		}
	} else if baseURL == "" || apiKey == "" || modelName == "" {
		return nil, errors.New("AI 识别配置不完整，请同时填写 API Key、接口地址和模型名称")
	}
	return ai.NewClient(ai.Config{
		Protocol:          GetAIProtocol(s),
		BaseURL:           baseURL,
		APIKey:            apiKey,
		Model:             modelName,
		Prompt:            GetAIPrompt(s),
		Timeout:           time.Duration(GetAITimeout(s)) * time.Second,
		ProxyURL:          GetAIProxyURL(s),
		NoFallbackBaseURL: true,
	})
}

// TestAI 使用独立草稿客户端及实际请求预算，测试连接不重试以快速暴露上游错误。
func TestAI(ctx context.Context, s *models.ScrapeSettings) error {
	client, err := NewAIClient(s)
	if err != nil {
		return err
	}
	defer client.Close()
	client.SetMaxRetries(0)
	return client.TestConnection(ctx, GetAIPrompt(s))
}

// ExtractByAI 捕获调用者配置，操作结束释放其私有客户端。
func ExtractByAI(ctx context.Context, s *models.ScrapeSettings, filename string) (*ai.MediaInfoResult, error) {
	client, err := NewAIClient(s)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	return client.ExtractMediaInfo(ctx, filename, GetAIPrompt(s))
}
