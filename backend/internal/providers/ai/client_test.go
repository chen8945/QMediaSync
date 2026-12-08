package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestProtocolValidationAndNormalization(t *testing.T) {
	if got := NormalizeProtocol(""); got != ProtocolOpenAIChat {
		t.Fatalf("NormalizeProtocol(\"\") = %q, want %q", got, ProtocolOpenAIChat)
	}
	if got := NormalizeProtocol("  "); got != ProtocolOpenAIChat {
		t.Fatalf("NormalizeProtocol(blank) = %q, want %q", got, ProtocolOpenAIChat)
	}
	if got := NormalizeProtocol(" gemini "); got != ProtocolGemini {
		t.Fatalf("NormalizeProtocol(\" gemini \") = %q, want %q", got, ProtocolGemini)
	}

	for _, p := range []string{ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolAnthropicMessages, ProtocolGemini} {
		if !IsValidProtocol(p) {
			t.Fatalf("IsValidProtocol(%q) = false, want true", p)
		}
	}
	for _, invalid := range []string{"", "openai", "claude", "vertex", " openai_chat "} {
		if IsValidProtocol(invalid) {
			t.Fatalf("IsValidProtocol(%q) = true, want false", invalid)
		}
	}
	if len(SupportedProtocols()) != 4 {
		t.Fatalf("SupportedProtocols() len = %d, want 4", len(SupportedProtocols()))
	}
}

func TestNewClientStrictBaseURLAndValidation(t *testing.T) {
	if _, err := NewClient(Config{
		Protocol:          ProtocolOpenAIChat,
		BaseURL:           "",
		NoFallbackBaseURL: true,
	}); !errors.Is(err, ErrBaseURLRequired) {
		t.Fatalf("expected ErrBaseURLRequired when NoFallbackBaseURL=true, got %v", err)
	}

	if _, err := NewClient(Config{
		Protocol: "unsupported_proto",
		BaseURL:  "https://example.com",
	}); !errors.Is(err, ErrUnsupportedProtocol) {
		t.Fatalf("expected ErrUnsupportedProtocol, got %v", err)
	}

	if _, err := NewClient(Config{
		Protocol: ProtocolOpenAIChat,
		BaseURL:  "ftp://example.com",
	}); err == nil {
		t.Fatal("expected invalid scheme BaseURL to fail")
	}

	if _, err := NewClient(Config{
		Protocol: ProtocolOpenAIChat,
		BaseURL:  "https://example.com",
		ProxyURL: "://invalid-proxy",
	}); err == nil {
		t.Fatal("expected invalid ProxyURL to fail")
	}

	// Non-strict mode defaults BaseURL by protocol.
	for _, tc := range []struct {
		protocol string
		wantBase string
	}{
		{ProtocolOpenAIChat, DefaultOpenAIBaseURL},
		{ProtocolOpenAIResponses, DefaultOpenAIBaseURL},
		{ProtocolAnthropicMessages, DefaultAnthropicBaseURL},
		{ProtocolGemini, DefaultGeminiBaseURL},
	} {
		client, err := NewClient(Config{Protocol: tc.protocol, Model: "m"})
		if err != nil {
			t.Fatalf("NewClient(%s) error = %v", tc.protocol, err)
		}
		if client.BaseURL() != tc.wantBase {
			t.Fatalf("NewClient(%s) BaseURL = %q, want %q", tc.protocol, client.BaseURL(), tc.wantBase)
		}
		_ = client.Close()
	}

	// Empty model fails cleanly on ExtractMediaInfo.
	client, err := NewClient(Config{Protocol: ProtocolOpenAIChat, BaseURL: "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.ExtractMediaInfo(context.Background(), "movie.mkv", ""); !errors.Is(err, ErrModelRequired) {
		t.Fatalf("expected ErrModelRequired, got %v", err)
	}
}

func TestEndpointResolution(t *testing.T) {
	openAICases := []struct {
		base   string
		suffix string
		want   string
	}{
		{"https://api.openai.com", "/chat/completions", "https://api.openai.com/v1/chat/completions"},
		{"https://api.openai.com/", "/chat/completions", "https://api.openai.com/v1/chat/completions"},
		{"https://api.openai.com/v1", "/chat/completions", "https://api.openai.com/v1/chat/completions"},
		{"https://api.openai.com/v1/", "/chat/completions", "https://api.openai.com/v1/chat/completions"},
		{"https://api.openai.com/v1/chat/completions", "/chat/completions", "https://api.openai.com/v1/chat/completions"},
		{"https://proxy.example.com/openai/v1", "/chat/completions", "https://proxy.example.com/openai/v1/chat/completions"},
		{"https://proxy.example.com/openai", "/chat/completions", "https://proxy.example.com/openai/v1/chat/completions"},
		{"https://api.openai.com", "/responses", "https://api.openai.com/v1/responses"},
		{"https://api.openai.com/v1", "/responses", "https://api.openai.com/v1/responses"},
		{"https://api.openai.com/v1/responses", "/responses", "https://api.openai.com/v1/responses"},
		{"https://api.anthropic.com", "/messages", "https://api.anthropic.com/v1/messages"},
		{"https://api.anthropic.com/v1/", "/messages", "https://api.anthropic.com/v1/messages"},
		{"https://api.anthropic.com/v1/messages", "/messages", "https://api.anthropic.com/v1/messages"},
	}
	for _, tc := range openAICases {
		got, err := resolveOpenAIEndpoint(tc.base, tc.suffix)
		if err != nil {
			t.Fatalf("resolveOpenAIEndpoint(%q, %q) error = %v", tc.base, tc.suffix, err)
		}
		if got != tc.want {
			t.Fatalf("resolveOpenAIEndpoint(%q, %q) = %q, want %q", tc.base, tc.suffix, got, tc.want)
		}
	}

	geminiCases := []struct {
		base  string
		model string
		want  string
	}{
		{"https://generativelanguage.googleapis.com", "gemini-2.0-flash", "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.0-flash:generateContent"},
		{"https://generativelanguage.googleapis.com/", "gemini-2.0-flash", "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.0-flash:generateContent"},
		{"https://generativelanguage.googleapis.com/v1beta", "gemini-2.0-flash", "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.0-flash:generateContent"},
		{"https://generativelanguage.googleapis.com/v1beta/", "models/gemini-2.0-flash", "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.0-flash:generateContent"},
		{"https://generativelanguage.googleapis.com/v1", "gemini-2.0-flash", "https://generativelanguage.googleapis.com/v1/models/gemini-2.0-flash:generateContent"},
		{"https://generativelanguage.googleapis.com/v1beta/models", "gemini-2.0-flash", "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.0-flash:generateContent"},
		{"https://proxy.example.com/gemini/v1beta", "gemini-2.5-pro", "https://proxy.example.com/gemini/v1beta/models/gemini-2.5-pro:generateContent"},
		{"https://generativelanguage.googleapis.com/v1beta/models/gemini-2.0-flash:generateContent", "gemini-2.0-flash", "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.0-flash:generateContent"},
	}
	for _, tc := range geminiCases {
		got, err := resolveGeminiEndpoint(tc.base, tc.model)
		if err != nil {
			t.Fatalf("resolveGeminiEndpoint(%q, %q) error = %v", tc.base, tc.model, err)
		}
		if got != tc.want {
			t.Fatalf("resolveGeminiEndpoint(%q, %q) = %q, want %q", tc.base, tc.model, got, tc.want)
		}
	}
}

func TestOpenAIChatProtocolAndResponseFormatFallback(t *testing.T) {
	t.Run("standard-request-and-v1-dedup", func(t *testing.T) {
		var gotPath, gotAuth string
		var gotBody openAIChatRequest
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"name\":\"盗梦空间\",\"year\":2010}"}}]}`))
		}))
		defer server.Close()

		client, err := NewClient(Config{
			Protocol:          ProtocolOpenAIChat,
			BaseURL:           server.URL + "/v1/",
			APIKey:            "sk-chat-secret-123456",
			Model:             "gpt-4o-mini",
			Timeout:           5 * time.Second,
			NoFallbackBaseURL: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		res, err := client.TakeMediaInfo(context.Background(), "Inception.2010.mkv", "提取电影信息")
		if err != nil {
			t.Fatalf("TakeMediaInfo error = %v", err)
		}
		if res.Name != "盗梦空间" || res.Year != 2010 {
			t.Fatalf("unexpected result: %+v", res)
		}
		if gotPath != "/v1/chat/completions" {
			t.Fatalf("path = %q, want /v1/chat/completions", gotPath)
		}
		if gotAuth != "Bearer sk-chat-secret-123456" {
			t.Fatalf("auth = %q", gotAuth)
		}
		if gotBody.Model != "gpt-4o-mini" || gotBody.ResponseFormat == nil || gotBody.ResponseFormat.Type != "json_object" {
			t.Fatalf("unexpected body: %+v", gotBody)
		}
		if len(gotBody.Messages) != 2 || gotBody.Messages[0].Role != "system" || !strings.Contains(gotBody.Messages[0].Content, "提取电影信息") || gotBody.Messages[1].Role != "user" || !strings.Contains(gotBody.Messages[1].Content, "Inception.2010.mkv") {
			t.Fatalf("unexpected messages: %+v", gotBody.Messages)
		}
	})

	t.Run("graceful-retry-without-response-format-on-400", func(t *testing.T) {
		var attempts atomic.Int32
		var secondHasFormat bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			n := attempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				if _, ok := body["response_format"]; !ok {
					t.Error("first attempt should include response_format")
				}
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"'response_format' json_object is not supported for this model"}}`))
				return
			}
			_, secondHasFormat = body["response_format"]
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"name\":\"星际穿越\",\"year\":2014}"}}]}`))
		}))
		defer server.Close()

		client, err := NewClient(Config{
			Protocol:   ProtocolOpenAIChat,
			BaseURL:    server.URL,
			APIKey:     "sk-fallback-key-123456",
			Model:      "legacy-model",
			MaxRetries: Retries(0),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		res, err := client.ExtractMediaInfo(context.Background(), "Interstellar.2014.mkv", "")
		if err != nil {
			t.Fatalf("expected graceful fallback to succeed, got %v", err)
		}
		if res.Name != "星际穿越" || res.Year != 2014 {
			t.Fatalf("unexpected result: %+v", res)
		}
		if attempts.Load() != 2 || secondHasFormat {
			t.Fatalf("attempts=%d secondHasFormat=%v, want 2 and false", attempts.Load(), secondHasFormat)
		}
	})

	t.Run("unrelated-400-does-not-retry", func(t *testing.T) {
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid model name"}}`))
		}))
		defer server.Close()

		client, err := NewClient(Config{
			Protocol: ProtocolOpenAIChat,
			BaseURL:  server.URL,
			APIKey:   "sk-key-123456",
			Model:    "bad-model",
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		if _, err := client.ExtractMediaInfo(context.Background(), "movie.mkv", ""); err == nil || !strings.Contains(err.Error(), "invalid model name") {
			t.Fatalf("unexpected err: %v", err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", attempts.Load())
		}
	})

	t.Run("multipart-content-skips-thinking-and-reasoning-parts", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":[{"type":"thinking","text":"先猜一个 {\"name\":\"Wrong\",\"year\":2000}"},{"type":"reasoning","text":"另一个思考 {\"name\":\"AlsoWrong\",\"year\":1999}"},{"type":"text","text":"{\"name\":\"Right\",\"year\":2024}"}]}}]}`))
		}))
		defer server.Close()

		client, err := NewClient(Config{
			Protocol:   ProtocolOpenAIChat,
			BaseURL:    server.URL,
			APIKey:     "sk-key-123456",
			Model:      "thinking-model",
			MaxRetries: Retries(0),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		res, err := client.ExtractMediaInfo(context.Background(), "Right.2024.mkv", "")
		if err != nil {
			t.Fatalf("ExtractMediaInfo error = %v", err)
		}
		if res.Name != "Right" || res.Year != 2024 {
			t.Fatalf("unexpected result: %+v, want Right (2024)", res)
		}
	})
}

func TestOpenAIResponsesProtocol(t *testing.T) {
	for _, tc := range []struct {
		name     string
		basePath string
		respJSON string
		wantName string
		wantYear int
	}{
		{
			name:     "output_text-shortcut",
			basePath: "",
			respJSON: `{"output_text":"{\"name\":\"名侦探柯南\",\"year\":1996}"}`,
			wantName: "名侦探柯南",
			wantYear: 1996,
		},
		{
			name:     "nested-output-content-array",
			basePath: "/v1",
			respJSON: `{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"{\"name\":\"流浪地球\",\"year\":2019}"}]}]}`,
			wantName: "流浪地球",
			wantYear: 2019,
		},
		{
			name:     "skips-reasoning-output-item-before-message",
			basePath: "/v1",
			respJSON: `{"output":[{"type":"reasoning","content":[{"type":"text","text":"分析草稿 {\"name\":\"Wrong\",\"year\":2000}"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"{\"name\":\"真实电影\",\"year\":2024}"}]}]}`,
			wantName: "真实电影",
			wantYear: 2024,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath, gotAuth string
			var gotBody openAIResponsesRequest
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotAuth = r.Header.Get("Authorization")
				if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.respJSON))
			}))
			defer server.Close()

			client, err := NewClient(Config{
				Protocol: ProtocolOpenAIResponses,
				BaseURL:  server.URL + tc.basePath,
				APIKey:   "sk-resp-secret-123456",
				Model:    "gpt-4.1-mini",
			})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()

			res, err := client.ExtractMediaInfo(context.Background(), "sample.mkv", "custom prompt")
			if err != nil {
				t.Fatalf("ExtractMediaInfo error = %v", err)
			}
			if res.Name != tc.wantName || res.Year != tc.wantYear {
				t.Fatalf("result = %+v, want %s (%d)", res, tc.wantName, tc.wantYear)
			}
			if gotPath != "/v1/responses" {
				t.Fatalf("path = %q, want /v1/responses", gotPath)
			}
			if gotAuth != "Bearer sk-resp-secret-123456" {
				t.Fatalf("auth = %q", gotAuth)
			}
			if gotBody.Model != "gpt-4.1-mini" || !strings.Contains(gotBody.Instructions, "custom prompt") || !strings.Contains(gotBody.Input, "sample.mkv") || gotBody.Text == nil || gotBody.Text.Format == nil || gotBody.Text.Format.Type != "json_object" {
				t.Fatalf("unexpected responses request body: %+v", gotBody)
			}
		})
	}
}

func TestAnthropicMessagesProtocol(t *testing.T) {
	var gotPath, gotKey, gotVersion, gotAuth string
	var gotBody anthropicMessagesRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-api-key")
		gotVersion = r.Header.Get("anthropic-version")
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[{"type":"thinking","text":"internal thoughts"},{"type":"text","text":"{\"name\":\"千与千寻\",\"year\":2001}"}]}`))
	}))
	defer server.Close()

	client, err := NewClient(Config{
		Protocol: ProtocolAnthropicMessages,
		BaseURL:  server.URL + "/v1",
		APIKey:   "sk-ant-secret-123456",
		Model:    "claude-sonnet-4-5",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	res, err := client.ExtractMediaInfo(context.Background(), "Spirited.Away.2001.mkv", "extract anime")
	if err != nil {
		t.Fatalf("ExtractMediaInfo error = %v", err)
	}
	if res.Name != "千与千寻" || res.Year != 2001 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("path = %q, want /v1/messages", gotPath)
	}
	if gotKey != "sk-ant-secret-123456" || gotVersion != "2023-06-01" || gotAuth != "" {
		t.Fatalf("headers mismatch: x-api-key=%q anthropic-version=%q auth=%q", gotKey, gotVersion, gotAuth)
	}
	if gotBody.Model != "claude-sonnet-4-5" || gotBody.MaxTokens != 1024 || !strings.Contains(gotBody.System, "extract anime") || len(gotBody.Messages) != 1 || gotBody.Messages[0].Role != "user" {
		t.Fatalf("unexpected request body: %+v", gotBody)
	}
}

func TestGeminiProtocol(t *testing.T) {
	var gotPath, gotKey string
	var gotBody geminiGenerateContentRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-goog-api-key")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"thinking...","thought":true},{"text":"{\"name\":\"沙丘\",\"year\":2021}"}]}}]}`))
	}))
	defer server.Close()

	client, err := NewClient(Config{
		Protocol: ProtocolGemini,
		BaseURL:  server.URL + "/v1beta/",
		APIKey:   "AIza-secret-key-123456",
		Model:    "gemini-2.0-flash",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	res, err := client.ExtractMediaInfo(context.Background(), "Dune.2021.2160p.mkv", "extract sci-fi")
	if err != nil {
		t.Fatalf("ExtractMediaInfo error = %v", err)
	}
	if res.Name != "沙丘" || res.Year != 2021 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if gotPath != "/v1beta/models/gemini-2.0-flash:generateContent" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotKey != "AIza-secret-key-123456" {
		t.Fatalf("x-goog-api-key = %q", gotKey)
	}
	if gotBody.SystemInstruction == nil || len(gotBody.SystemInstruction.Parts) != 1 || !strings.Contains(gotBody.SystemInstruction.Parts[0].Text, "extract sci-fi") {
		t.Fatalf("unexpected systemInstruction: %+v", gotBody.SystemInstruction)
	}
	if len(gotBody.Contents) != 1 || gotBody.Contents[0].Role != "user" || len(gotBody.Contents[0].Parts) != 1 || !strings.Contains(gotBody.Contents[0].Parts[0].Text, "Dune.2021.2160p.mkv") {
		t.Fatalf("unexpected contents: %+v", gotBody.Contents)
	}
	if gotBody.GenerationConfig == nil || gotBody.GenerationConfig.ResponseMimeType != "application/json" {
		t.Fatalf("unexpected generationConfig: %+v", gotBody.GenerationConfig)
	}
}

func TestResponseSanitizer(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		wantName    string
		wantYear    int
		wantSeason  int
		wantEpisode int
		wantType    string
		wantErr     bool
	}{
		{
			name:     "plain-json",
			raw:      `{"name":"盗梦空间","year":2010}`,
			wantName: "盗梦空间",
			wantYear: 2010,
		},
		{
			name:     "think-multiline-and-markdown-json-fence",
			raw:      "<THINK>\nStep 1: analyze {\"fake\":true}\nStep 2: conclude\n</THINK>\n以下是结果：\n```json\n{\"name\": \"名侦探柯南\", \"year\": 1996}\n```\n希望对您有帮助。",
			wantName: "名侦探柯南",
			wantYear: 1996,
		},
		{
			name:     "multiple-think-blocks-and-plain-fence",
			raw:      "<think>first</think>前文<think>second</think>\n```\n{\"name\":\"阿凡达\",\"year\":2009}\n```",
			wantName: "阿凡达",
			wantYear: 2009,
		},
		{
			name:     "orphan-closing-think-tag",
			raw:      "分析文件名中...\n</think>\n{\"name\":\"进击的巨人\",\"year\":2013}",
			wantName: "进击的巨人",
			wantYear: 2013,
		},
		{
			name:     "trailing-unclosed-think-tag",
			raw:      "{\"name\":\"星际穿越\",\"year\":2014}\n<think>unfinished thought",
			wantName: "星际穿越",
			wantYear: 2014,
		},
		{
			name:    "only-unclosed-think-tag-errors",
			raw:     "<think>unfinished {\"name\":\"wrong\",\"year\":2020}",
			wantErr: true,
		},
		{
			name:        "prose-wrapped-json-with-braces-in-string-and-string-year",
			raw:         `好的，识别结果是：{"name":"Movie {Director's Cut}","year":"2023","season":"2","episode":5,"type":"tvshow"}，请查收！`,
			wantName:    "Movie {Director's Cut}",
			wantYear:    2023,
			wantSeason:  2,
			wantEpisode: 5,
			wantType:    "tvshow",
		},
		{
			name:     "null-year-tolerated",
			raw:      `{"name":"黑客帝国","year":null}`,
			wantName: "黑客帝国",
			wantYear: 0,
		},
		{
			name:     "leading-prose-with-unmatched-open-brace-before-json",
			raw:      `文件名 "Movie {Part 1" 提取结果：{"name":"Movie","year":2024}`,
			wantName: "Movie",
			wantYear: 2024,
		},
		{
			name:     "leading-prose-with-unmatched-brace-and-quote-before-json",
			raw:      `说明 {"Broken 文本：{"name":"BrokenFix","year":2025}`,
			wantName: "BrokenFix",
			wantYear: 2025,
		},
		{
			name:    "no-json-errors",
			raw:     "无法识别该文件名",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseMediaInfoJSON(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseMediaInfoJSON error = %v", err)
			}
			if got.Name != tc.wantName || got.Year != tc.wantYear || got.Season != tc.wantSeason || got.Episode != tc.wantEpisode || got.Type != tc.wantType {
				t.Fatalf("got %+v, want name=%q year=%d season=%d episode=%d type=%q", got, tc.wantName, tc.wantYear, tc.wantSeason, tc.wantEpisode, tc.wantType)
			}
		})
	}
}

func TestProxyRouting(t *testing.T) {
	var proxyHit atomic.Int32
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHit.Add(1)
		if r.Host != "ai-upstream.invalid" {
			t.Errorf("unexpected proxied host: %q", r.Host)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"name\":\"代理电影\",\"year\":2025}"}}]}`))
	}))
	defer proxyServer.Close()

	client, err := NewClient(Config{
		Protocol:          ProtocolOpenAIChat,
		BaseURL:           "http://ai-upstream.invalid",
		APIKey:            "sk-proxy-secret-123456",
		Model:             "gpt-4o-mini",
		ProxyURL:          proxyServer.URL,
		MaxRetries:        Retries(0),
		NoFallbackBaseURL: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	res, err := client.ExtractMediaInfo(context.Background(), "Proxy.Movie.2025.mkv", "")
	if err != nil {
		t.Fatalf("ExtractMediaInfo via proxy error = %v", err)
	}
	if res.Name != "代理电影" || res.Year != 2025 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if proxyHit.Load() != 1 {
		t.Fatalf("proxyHit = %d, want 1", proxyHit.Load())
	}
}

func TestRetryInsufficientQuota502AndSecretRedaction(t *testing.T) {
	const secretKey = "sk-ai-super-secret-token"
	var logs bytes.Buffer
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logs, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previousStdout := os.Stdout
	os.Stdout = writer
	t.Cleanup(func() {
		os.Stdout = previousStdout
		writer.Close()
		reader.Close()
	})

	t.Run("429-insufficient_quota-short-circuits-and-redacts-secret", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{"by-code", `{"error":{"message":"Quota exceeded for ` + secretKey + `","code":"insufficient_quota"},"private":"body-private"}`},
			{"by-type", `{"error":{"message":"Quota exhausted ` + secretKey + `","code":429,"type":"insufficient_quota"}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var attempts atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					attempts.Add(1)
					w.Header().Set("Retry-After", "5")
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer server.Close()

				client, err := NewClient(Config{
					Protocol:   ProtocolOpenAIChat,
					BaseURL:    server.URL,
					APIKey:     secretKey,
					Model:      "model",
					MaxRetries: Retries(2),
					RetryDelay: 10 * time.Millisecond,
				})
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()

				start := time.Now()
				_, err = client.ExtractMediaInfo(context.Background(), "movie.mkv", "")
				elapsed := time.Since(start)
				if err == nil {
					t.Fatal("expected error for insufficient_quota")
				}
				if attempts.Load() != 1 {
					t.Fatalf("attempts = %d, want 1", attempts.Load())
				}
				if elapsed >= 500*time.Millisecond {
					t.Fatalf("insufficient_quota should not sleep on Retry-After, elapsed=%v", elapsed)
				}
				if strings.Contains(err.Error(), secretKey) || strings.Contains(err.Error(), "body-private") {
					t.Fatalf("error leaked secret or raw body: %v", err)
				}
				if strings.Contains(helpers.SafeLogError(err), secretKey) {
					t.Fatalf("SafeLogError leaked secret: %s", helpers.SafeLogError(err))
				}
			})
		}
	})

	t.Run("502-retries-with-backoff-and-sanitized-logs", func(t *testing.T) {
		logs.Reset()
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if attempts.Add(1) <= 2 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"error":{"message":"raw-secret-provider-body ` + secretKey + `"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"name\":\"恢复成功\",\"year\":2025}"}}]}`))
		}))
		defer server.Close()

		client, err := NewClient(Config{
			Protocol:   ProtocolOpenAIChat,
			BaseURL:    server.URL,
			APIKey:     secretKey,
			Model:      "model",
			MaxRetries: Retries(2),
			RetryDelay: 10 * time.Millisecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		res, err := client.ExtractMediaInfo(context.Background(), "movie.mkv", "")
		if err != nil || res.Name != "恢复成功" {
			t.Fatalf("expected 502 retry to succeed, res=%+v err=%v", res, err)
		}
		if attempts.Load() != 3 {
			t.Fatalf("attempts = %d, want 3", attempts.Load())
		}
		logged := logs.String()
		if !strings.Contains(logged, "[WARN]") {
			t.Fatalf("expected sanitized retry warning in logs, got %q", logged)
		}
		if strings.Contains(logged, secretKey) || strings.Contains(logged, "raw-secret-provider-body") {
			t.Fatalf("logs leaked secret or raw body: %s", logged)
		}
	})

	t.Run("set-max-retries-zero-and-concurrent-race-safety", func(t *testing.T) {
		var nilClient *Client
		nilClient.SetMaxRetries(0)
		_ = nilClient.Close()

		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.Header().Set("Retry-After", "2")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
		}))
		defer server.Close()

		client, err := NewClient(Config{
			Protocol: ProtocolOpenAIChat,
			BaseURL:  server.URL,
			APIKey:   secretKey,
			Model:    "model",
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		client.SetMaxRetries(-5)

		start := time.Now()
		_, err = client.ExtractMediaInfo(context.Background(), "movie.mkv", "")
		if err == nil {
			t.Fatal("expected error for 429")
		}
		if attempts.Load() != 1 || time.Since(start) >= 500*time.Millisecond {
			t.Fatalf("SetMaxRetries(0) should fail fast: attempts=%d elapsed=%v", attempts.Load(), time.Since(start))
		}

		okServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"name\":\"Test\",\"year\":2025}"}}]}`))
		}))
		defer okServer.Close()

		raceClient, err := NewClient(Config{
			Protocol: ProtocolOpenAIChat,
			BaseURL:  okServer.URL,
			APIKey:   secretKey,
			Model:    "model",
		})
		if err != nil {
			t.Fatal(err)
		}
		defer raceClient.Close()

		var wg sync.WaitGroup
		errs := make(chan error, 16)
		for i := range 16 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				raceClient.SetMaxRetries(idx%2 - 1)
				if _, err := raceClient.ExtractMediaInfo(context.Background(), "Test.2025.mkv", ""); err != nil {
					errs <- err
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
	})

	t.Run("response-size-cap-does-not-retry", func(t *testing.T) {
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(strings.Repeat("a", 512)))
		}))
		defer server.Close()

		client, err := NewClient(Config{
			Protocol:         ProtocolOpenAIChat,
			BaseURL:          server.URL,
			APIKey:           secretKey,
			Model:            "model",
			MaxRetries:       Retries(2),
			MaxResponseBytes: 64,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		_, err = client.ExtractMediaInfo(context.Background(), "movie.mkv", "")
		if !errors.Is(err, cloudkit.ErrResponseTooLarge) {
			t.Fatalf("expected ErrResponseTooLarge, got %v", err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", attempts.Load())
		}
	})

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = previousStdout
	printed, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(printed) != 0 {
		t.Fatalf("expected 0 stdout bytes, got %q", string(printed))
	}
}

func TestRetryAfterCappedAndExponentialBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		client, err := NewClient(Config{
			Protocol:   ProtocolOpenAIChat,
			BaseURL:    "https://ai.invalid",
			APIKey:     "sk-test-secret-123456",
			Model:      "model",
			MaxRetries: Retries(1),
			RetryDelay: 100 * time.Millisecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if attempts.Add(1) == 1 {
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": {"86400"}, "Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited"}}`)),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"{\"name\":\"ok\",\"year\":2025}"}}]}`)),
				Request:    r,
			}, nil
		}))

		start := time.Now()
		res, err := client.ExtractMediaInfo(t.Context(), "movie.mkv", "")
		elapsed := time.Since(start)
		if err != nil || res.Name != "ok" {
			t.Fatalf("expected 429 retry to succeed, res=%+v err=%v", res, err)
		}
		if attempts.Load() != 2 || elapsed != 60*time.Second {
			t.Fatalf("attempts=%d elapsed=%v, want 2 and 60s", attempts.Load(), elapsed)
		}
	})

	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		client, err := NewClient(Config{
			Protocol:   ProtocolOpenAIChat,
			BaseURL:    "https://ai.invalid",
			APIKey:     "sk-test-secret-123456",
			Model:      "model",
			MaxRetries: Retries(2),
			RetryDelay: 1 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if attempts.Add(1) <= 2 {
				return &http.Response{
					StatusCode: http.StatusBadGateway,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"bad gateway"}}`)),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"{\"name\":\"ok\",\"year\":2025}"}}]}`)),
				Request:    r,
			}, nil
		}))

		start := time.Now()
		res, err := client.ExtractMediaInfo(t.Context(), "movie.mkv", "")
		elapsed := time.Since(start)
		if err != nil || res.Name != "ok" {
			t.Fatalf("expected 502 retry to succeed, res=%+v err=%v", res, err)
		}
		// attempt 0 -> 1s, attempt 1 -> 2s, total 3s.
		if attempts.Load() != 3 || elapsed != 3*time.Second {
			t.Fatalf("attempts=%d elapsed=%v, want 3 and 3s", attempts.Load(), elapsed)
		}
	})
}

func TestTimeoutAndCancellationReachRequest(t *testing.T) {
	started := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		started <- struct{}{}
		<-r.Context().Done()
	}))
	defer server.Close()

	client, err := NewClient(Config{
		Protocol:   ProtocolOpenAIChat,
		BaseURL:    server.URL,
		APIKey:     "sk-timeout-secret-123456",
		Model:      "model",
		Timeout:    300 * time.Millisecond,
		MaxRetries: Retries(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	_, err = client.ExtractMediaInfo(context.Background(), "movie.mkv", "")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	for len(started) > 0 {
		<-started
	}
	done := make(chan error, 1)
	go func() {
		_, callErr := client.ExtractMediaInfo(ctx, "movie.mkv", "")
		done <- callErr
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not abort immediately")
	}
}
