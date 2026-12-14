package scrape

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/providers/ai"
)

type IdBase struct {
	tmdbImpl      TmdbImpl
	scrapePath    *models.ScrapePath
	ctx           context.Context
	aiClient      *ai.Client
	aiPrompt      string
	settings      models.ScrapeSettings
	defaultAIMode models.AiAction
}

func (b *IdBase) effectiveAIMode() models.AiAction {
	if b != nil && b.scrapePath != nil && b.scrapePath.EnableAi != "" {
		return b.scrapePath.EnableAi
	}
	if b != nil && b.defaultAIMode != "" {
		return b.defaultAIMode
	}
	return models.AiActionOff
}

func resolveSettingsFromTmdb(tmdbImpl TmdbImpl) models.ScrapeSettings {
	switch impl := tmdbImpl.(type) {
	case *TmdbMovieImpl:
		if impl != nil {
			return impl.settings
		}
	case *TmdbTvShowImpl:
		if impl != nil {
			return impl.settings
		}
	}
	return configsettings.GetScrapeSettingsSnapshot()
}

func (b *IdBase) safeErrorReason(err error) string {
	if b == nil {
		return helpers.SafeLogError(err)
	}
	return helpers.SafeLogError(err, scrapeLogSecrets(b.settings, configsettings.GetHTTPProxy())...)
}

func resolveEffectiveAIMode(scrapePath *models.ScrapePath, settings models.ScrapeSettings) models.AiAction {
	if scrapePath != nil && scrapePath.EnableAi != "" {
		return scrapePath.EnableAi
	}
	if settings.EnableAi != "" {
		return settings.EnableAi
	}
	return models.AiActionOff
}

func resolveAIProxyURL(settings models.ScrapeSettings) string {
	if !settings.AIEnableProxy {
		return ""
	}
	if proxyURL := strings.TrimSpace(configsettings.GetHTTPProxy()); proxyURL != "" {
		return proxyURL
	}
	return strings.TrimSpace(configruntime.Current().Advanced.OutboundProxyURL)
}

func buildScrapeAIClient(settings models.ScrapeSettings, effectiveMode models.AiAction) (*ai.Client, error) {
	if effectiveMode == "" || effectiveMode == models.AiActionOff {
		return nil, nil
	}

	protocol := ai.NormalizeProtocol(settings.AIProtocol)
	if !ai.IsValidProtocol(protocol) {
		return nil, fmt.Errorf("不支持的 AI 协议：%s", strings.TrimSpace(settings.AIProtocol))
	}

	baseURL := strings.TrimSpace(settings.AiBaseUrl)
	apiKey := strings.TrimSpace(settings.AiApiKey)
	model := strings.TrimSpace(settings.AiModelName)
	allEmpty := baseURL == "" && apiKey == "" && model == ""
	allFilled := baseURL != "" && apiKey != "" && model != ""

	switch effectiveMode {
	case models.AiActionEnforce:
		// 强制模式严禁静默回退到内置 SiliconFlow 默认凭据或默认地址。
		if !allFilled {
			return nil, errors.New("强制 AI 识别模式必须完整填写 API Key、接口地址和模型名称")
		}
	case models.AiActionAssist:
		if allEmpty {
			if protocol != ai.ProtocolOpenAIChat {
				return nil, fmt.Errorf("AI 协议 %s 不支持内置默认配置，请填写完整的 API Key、接口地址和模型名称", protocol)
			}
			builtinKey := strings.TrimSpace(helpers.DEFAULT_SC_API_KEY)
			if builtinKey == "" {
				return nil, nil
			}
			baseURL = ai.DefaultAPIBaseURL
			apiKey = builtinKey
			model = ai.DefaultModel
		} else if !allFilled {
			return nil, errors.New("AI 识别配置不完整，请同时填写 API Key、接口地址和模型名称")
		}
	default:
		return nil, fmt.Errorf("不支持的 AI 识别模式：%s", effectiveMode)
	}

	timeoutSeconds := settings.AiTimeoutSeconds
	if timeoutSeconds <= 0 {
		timeoutSeconds = ai.DefaultTimeoutSeconds
	}

	return ai.NewClient(ai.Config{
		Protocol:          protocol,
		BaseURL:           baseURL,
		APIKey:            apiKey,
		Model:             model,
		Prompt:            settings.AiPrompt,
		Timeout:           time.Duration(timeoutSeconds) * time.Second,
		ProxyURL:          resolveAIProxyURL(settings),
		NoFallbackBaseURL: true,
	})
}
