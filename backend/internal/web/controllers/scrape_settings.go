package controllers

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/providers/ai"
	"qmediasync/internal/web/requests"
)

// 基础配置
// TMDB API Key 或 Access Token 设置
// 1. TMDB API Key 或 Access Token 设置查询和保存
// 2. AI 识别设置查询和保存
// 分类规则
// 1 分类列表（分电影和电视剧）
// 2. 分类添加和编辑（分电影和电视剧）
// 分类数据
// 1. 电影分类数组
// 2. 电视剧分类数组
// 语言数组
// 1. 语言数组

type TmdbSettings struct {
	TmdbApiKey        string `json:"tmdb_api_key" form:"tmdb_api_key"`
	TmdbAccessToken   string `json:"tmdb_access_token" form:"tmdb_access_token"`
	TmdbUrl           string `json:"tmdb_url" form:"tmdb_url"`
	TmdbImageUrl      string `json:"tmdb_image_url" form:"tmdb_image_url"`
	TmdbLanguage      string `json:"tmdb_language" form:"tmdb_language"`
	TmdbImageLanguage string `json:"tmdb_image_language" form:"tmdb_image_language"`
	TmdbEnableProxy   bool   `json:"tmdb_enable_proxy" form:"tmdb_enable_proxy"`
	FanartApiKey      string `json:"fanart_api_key" form:"fanart_api_key"`
}

type AiSettings struct {
	EnableAi         models.AiAction `json:"enable_ai" form:"enable_ai"`
	AIProtocol       string          `json:"ai_protocol" form:"ai_protocol"`
	AIEnableProxy    bool            `json:"ai_enable_proxy" form:"ai_enable_proxy"`
	AiApiKey         string          `json:"ai_api_key" form:"ai_api_key"`
	AiBaseUrl        string          `json:"ai_base_url" form:"ai_base_url"`
	AiModelName      string          `json:"ai_model_name" form:"ai_model_name"`
	AiPrompt         string          `json:"ai_prompt" form:"ai_prompt"`
	AiTimeoutSeconds int             `json:"ai_timeout_seconds" form:"ai_timeout_seconds"`
}

// GetTmdbSettings 获取 TMDB 设置。
func GetTmdbSettings(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	snapshot := configsettings.GetScrapeSettingsSnapshot()
	tmdbSettings := TmdbSettings{
		TmdbApiKey:        snapshot.TmdbApiKey,
		TmdbAccessToken:   snapshot.TmdbAccessToken,
		TmdbUrl:           snapshot.TmdbUrl,
		TmdbImageUrl:      snapshot.TmdbImageUrl,
		TmdbLanguage:      snapshot.TmdbLanguage,
		TmdbImageLanguage: snapshot.TmdbImageLanguage,
		TmdbEnableProxy:   snapshot.TmdbEnableProxy,
		FanartApiKey:      snapshot.FanartApiKey,
	}
	httpapi.Success(c, http.StatusOK, tmdbSettings, "")
}

// SaveTmdbSettings 保存 TMDB 设置。
func SaveTmdbSettings(c *gin.Context) {
	reqData := requests.TMDBSettingsRequest{}
	if err := c.ShouldBindJSON(&reqData); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := reqData.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := configsettings.SaveTmdbSettings(c.Request.Context(), models.ScrapeSettings{
		TmdbApiKey: reqData.TmdbAPIKey, TmdbAccessToken: reqData.TmdbAccessToken, TmdbUrl: reqData.TmdbURL, TmdbImageUrl: reqData.TmdbImageURL,
		TmdbLanguage: reqData.TmdbLanguage, TmdbImageLanguage: reqData.TmdbImageLanguage, TmdbEnableProxy: reqData.TmdbEnableProxy, FanartApiKey: reqData.FanartAPIKey,
	}); err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "保存 TMDB 设置失败", Cause: err, Secrets: []string{reqData.TmdbAPIKey, reqData.TmdbAccessToken, reqData.FanartAPIKey}})
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "TMDB 设置已保存")
}

// TestTmdbSettings 测试 TMDB 设置。
func TestTmdbSettings(c *gin.Context) {
	reqData := requests.TMDBSettingsRequest{}
	if err := c.ShouldBindJSON(&reqData); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := reqData.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	tmpScrapeSetting := &models.ScrapeSettings{
		TmdbApiKey:        reqData.TmdbAPIKey,
		TmdbAccessToken:   reqData.TmdbAccessToken,
		TmdbUrl:           reqData.TmdbURL,
		TmdbImageUrl:      reqData.TmdbImageURL,
		TmdbLanguage:      reqData.TmdbLanguage,
		TmdbImageLanguage: reqData.TmdbImageLanguage,
		TmdbEnableProxy:   reqData.TmdbEnableProxy,
	}
	testResult := configsettings.TestTmdb(c.Request.Context(), tmpScrapeSetting, configsettings.GetHTTPProxy())
	httpapi.Success(c, http.StatusOK, testResult, "")
}

// SaveAiSettings 保存 AI 识别设置。
func SaveAiSettings(c *gin.Context) {
	reqData := requests.AISettingsRequest{}
	if err := c.ShouldBindJSON(&reqData); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := reqData.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := configsettings.SaveAISettings(c.Request.Context(), reqData.ToModel()); err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "保存 AI 识别设置失败", Cause: err, Secrets: []string{reqData.NormalizedAIAPIKey()}})
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "AI 识别设置已保存")
}

// TestAiSettings 测试 AI 识别设置。
func TestAiSettings(c *gin.Context) {
	reqData := requests.TestAISettingsRequest{}
	if err := c.ShouldBindJSON(&reqData); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := reqData.AISettingsRequest.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if missing := reqData.MissingCredentialFields(); len(missing) > 0 {
		fields := make([]httpapi.FieldError, 0, len(missing))
		for _, item := range missing {
			fields = append(fields, httpapi.FieldError{Field: item.Field, Message: item.Message})
		}
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "请填写 API Key、接口地址和模型名称", FieldErrors: fields})
		return
	}

	protocol := reqData.NormalizedAIProtocol()
	apiKey := reqData.NormalizedAIAPIKey()
	baseURL := reqData.NormalizedAIBaseURL()
	modelName := reqData.NormalizedAIModelName()
	if reqData.UsesBuiltinDefault() {
		apiKey = strings.TrimSpace(helpers.DEFAULT_SC_API_KEY)
		if apiKey == "" {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "AI_TEST_FAILED", Message: "未配置内置 AI 密钥，请填写自定义 AI 接口配置"})
			return
		}
		baseURL = ai.DefaultAPIBaseURL
		modelName = ai.DefaultModel
	}

	proxyURL := ""
	if reqData.AIEnableProxy {
		proxyURL = strings.TrimSpace(configruntime.Current().Advanced.OutboundProxyURL)
		if proxyURL == "" {
			proxyURL = strings.TrimSpace(configsettings.GetHTTPProxy())
		}
	}

	client, err := ai.NewClient(ai.Config{
		Protocol:          protocol,
		BaseURL:           baseURL,
		APIKey:            apiKey,
		Model:             modelName,
		Prompt:            reqData.AIPrompt,
		Timeout:           time.Duration(reqData.NormalizedAITimeout()) * time.Second,
		ProxyURL:          proxyURL,
		MaxRetries:        ai.Retries(0),
		NoFallbackBaseURL: true,
	})
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "AI_TEST_FAILED", Message: "初始化 AI 识别客户端失败", Cause: err, Secrets: []string{apiKey}})
		return
	}
	defer client.Close()

	testResult := client.TestConnection(c.Request.Context(), reqData.AIPrompt)
	if testResult != nil {
		status, code, message := http.StatusInternalServerError, "AI_TEST_FAILED", "AI 识别连接测试失败"
		if timeout, ok := errors.AsType[net.Error](testResult); errors.Is(testResult, context.DeadlineExceeded) || ok && timeout.Timeout() {
			status, code, message = http.StatusGatewayTimeout, "UPSTREAM_TIMEOUT", "AI 识别连接测试超时"
		}
		httpapi.Failure(c, status, httpapi.Error{Code: code, Message: message, Cause: testResult, Secrets: []string{apiKey}})
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "AI 识别连接测试成功")
}

// GetAiSettings 获取 AI 识别设置。
func GetAiSettings(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	snapshot := configsettings.GetScrapeSettingsSnapshot()
	timeout := snapshot.AiTimeoutSeconds
	if timeout <= 0 {
		timeout = ai.DefaultTimeoutSeconds
	}
	aiSettings := AiSettings{
		EnableAi:         snapshot.EnableAi,
		AIProtocol:       ai.NormalizeProtocol(snapshot.AIProtocol),
		AIEnableProxy:    snapshot.AIEnableProxy,
		AiApiKey:         snapshot.AiApiKey,
		AiBaseUrl:        snapshot.AiBaseUrl,
		AiModelName:      snapshot.AiModelName,
		AiPrompt:         snapshot.AiPrompt,
		AiTimeoutSeconds: timeout,
	}
	httpapi.Success(c, http.StatusOK, aiSettings, "")
}
