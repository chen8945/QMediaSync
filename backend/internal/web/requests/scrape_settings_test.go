package requests

import (
	"errors"
	"testing"

	"qmediasync/internal/models"
	"qmediasync/internal/providers/ai"
	"qmediasync/internal/validation"
)

func TestScrapeSettingsRequestValidate(t *testing.T) {
	t.Run("TMDB 设置通过", func(t *testing.T) {
		req := TMDBSettingsRequest{
			TmdbURL:           "https://api.themoviedb.org",
			TmdbImageURL:      "https://image.tmdb.org",
			TmdbLanguage:      "zh-CN",
			TmdbImageLanguage: "en-US",
		}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("TMDB URL 非法失败", func(t *testing.T) {
		req := TMDBSettingsRequest{TmdbURL: "ftp://example.com"}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("TMDB 语言代码非法失败", func(t *testing.T) {
		req := TMDBSettingsRequest{TmdbLanguage: "zh-cn"}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("AI 设置通过", func(t *testing.T) {
		for _, proto := range []string{"", ai.ProtocolOpenAIChat, ai.ProtocolOpenAIResponses, ai.ProtocolAnthropicMessages, ai.ProtocolGemini} {
			req := AISettingsRequest{
				EnableAI:         models.AiActionAssist,
				AIProtocol:       proto,
				AIEnableProxy:    true,
				AIBaseURL:        "https://api.example.com",
				AIModelName:      "qwen",
				AIPrompt:         "custom prompt",
				AITimeoutSeconds: 300,
			}
			if err := req.Validate(); err != nil {
				t.Fatalf("Validate(%q) error = %v", proto, err)
			}
		}
		emptyProto := AISettingsRequest{}
		if emptyProto.NormalizedAIProtocol() != ai.ProtocolOpenAIChat || emptyProto.NormalizedAITimeout() != ai.DefaultTimeoutSeconds {
			t.Fatalf("unexpected defaults: proto=%q timeout=%d", emptyProto.NormalizedAIProtocol(), emptyProto.NormalizedAITimeout())
		}
	})

	t.Run("AI 协议非法失败", func(t *testing.T) {
		req := AISettingsRequest{AIProtocol: "invalid_proto"}
		err := req.Validate()
		fieldErr, ok := errors.AsType[validation.Error](err)
		if !ok || fieldErr.Field != "ai_protocol" {
			t.Fatalf("Validate() error = %v, want ai_protocol validation.Error", err)
		}
	})

	t.Run("AI 超时边界校验 5-300", func(t *testing.T) {
		for _, timeout := range []int{-1, 4, 301, 600} {
			req := AISettingsRequest{EnableAI: models.AiActionOff, AITimeoutSeconds: timeout}
			err := req.Validate()
			fieldErr, ok := errors.AsType[validation.Error](err)
			if !ok || fieldErr.Field != "ai_timeout_seconds" {
				t.Fatalf("timeout=%d: Validate() error = %v, want ai_timeout_seconds validation.Error", timeout, err)
			}
		}
		for _, timeout := range []int{0, 5, 60, 300} {
			req := AISettingsRequest{EnableAI: models.AiActionAssist, AITimeoutSeconds: timeout}
			if err := req.Validate(); err != nil {
				t.Fatalf("timeout=%d: Validate() error = %v", timeout, err)
			}
		}
	})
}

func TestTestAISettingsRequestValidate(t *testing.T) {
	t.Run("assist+openai_chat 全空允许测试内置默认配置", func(t *testing.T) {
		req := TestAISettingsRequest{
			AISettingsRequest: AISettingsRequest{
				EnableAI:   models.AiActionAssist,
				AIProtocol: "",
			},
		}
		if !req.UsesBuiltinDefault() {
			t.Fatal("expected UsesBuiltinDefault() == true")
		}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("enforce 模式全空凭据拒绝", func(t *testing.T) {
		req := TestAISettingsRequest{
			AISettingsRequest: AISettingsRequest{
				EnableAI:   models.AiActionEnforce,
				AIProtocol: ai.ProtocolOpenAIChat,
			},
		}
		if req.UsesBuiltinDefault() {
			t.Fatal("enforce must never use builtin default")
		}
		if len(req.MissingCredentialFields()) != 3 {
			t.Fatalf("expected 3 missing fields, got %+v", req.MissingCredentialFields())
		}
		if err := req.Validate(); err == nil {
			t.Fatal("expected Validate() error for enforce with empty creds")
		}
	})

	t.Run("非 openai_chat 协议全空凭据拒绝", func(t *testing.T) {
		for _, proto := range []string{ai.ProtocolOpenAIResponses, ai.ProtocolAnthropicMessages, ai.ProtocolGemini} {
			req := TestAISettingsRequest{
				AISettingsRequest: AISettingsRequest{
					EnableAI:   models.AiActionAssist,
					AIProtocol: proto,
				},
			}
			if req.UsesBuiltinDefault() || req.Validate() == nil {
				t.Fatalf("protocol=%s with empty creds must be rejected", proto)
			}
		}
	})

	t.Run("部分填写凭据拒绝", func(t *testing.T) {
		req := TestAISettingsRequest{
			AISettingsRequest: AISettingsRequest{
				EnableAI:   models.AiActionAssist,
				AIProtocol: ai.ProtocolOpenAIChat,
				AIBaseURL:  "https://api.example.com",
			},
		}
		missing := req.MissingCredentialFields()
		if len(missing) != 2 {
			t.Fatalf("expected 2 missing fields, got %+v", missing)
		}
		if err := req.Validate(); err == nil {
			t.Fatal("expected Validate() error for partial creds")
		}
	})

	t.Run("完整自定义凭据通过", func(t *testing.T) {
		req := TestAISettingsRequest{
			AISettingsRequest: AISettingsRequest{
				EnableAI:         models.AiActionEnforce,
				AIProtocol:       ai.ProtocolGemini,
				AIEnableProxy:    true,
				AIAPIKey:         "AIza-test-key",
				AIBaseURL:        "https://generativelanguage.googleapis.com",
				AIModelName:      "gemini-2.0-flash",
				AITimeoutSeconds: 30,
			},
		}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})
}

func TestCategoryRequestValidate(t *testing.T) {
	t.Run("电影分类通过", func(t *testing.T) {
		req := MovieCategoryRequest{Name: "中文电影", LanguageArray: []string{"zh-CN"}, GenreIDArray: []int{28}}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("电影分类语言非法失败", func(t *testing.T) {
		req := MovieCategoryRequest{Name: "中文电影", LanguageArray: []string{"zh-cn"}}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("电视剧分类通过", func(t *testing.T) {
		req := TVShowCategoryRequest{Name: "美剧", CountryArray: []string{"US"}, GenreIDArray: []int{18}}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("电视剧国家代码非法失败", func(t *testing.T) {
		req := TVShowCategoryRequest{Name: "美剧", CountryArray: []string{"usa"}}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("分类名含路径穿越失败", func(t *testing.T) {
		names := []string{"../../outside", `..\..\outside`, "华语/电影", "..", ".", "   "}
		for _, name := range names {
			movie := MovieCategoryRequest{Name: name, LanguageArray: []string{"zh-CN"}, GenreIDArray: []int{28}}
			if err := movie.Validate(); err == nil {
				t.Errorf("电影分类名 %q 应该校验失败", name)
			}
			tvshow := TVShowCategoryRequest{Name: name, CountryArray: []string{"US"}, GenreIDArray: []int{18}}
			if err := tvshow.Validate(); err == nil {
				t.Errorf("电视剧分类名 %q 应该校验失败", name)
			}
		}
	})
}

func TestTmdbSearchRequestValidate(t *testing.T) {
	t.Run("按名称搜索通过", func(t *testing.T) {
		req := TMDBSearchRequest{Name: "Inception", Year: 2010, Type: models.MediaTypeMovie}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("按 TMDB ID 搜索通过", func(t *testing.T) {
		req := TMDBSearchRequest{TmdbID: 550, Type: models.MediaTypeTvShow}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("名称和 TMDB ID 都为空失败", func(t *testing.T) {
		req := TMDBSearchRequest{Type: models.MediaTypeMovie}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("年份超出范围失败", func(t *testing.T) {
		req := TMDBSearchRequest{Name: "Movie", Year: 1800, Type: models.MediaTypeMovie}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})
}
