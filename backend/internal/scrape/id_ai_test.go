package scrape

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	configruntime "qmediasync/internal/config/runtime"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/providers/ai"
	"qmediasync/internal/providers/tmdb"
)

type stubTmdbImpl struct {
	checkByNameCalls atomic.Int32
	checkByIDCalls   atomic.Int32
	onCheckByName    func(name string, year int, switchYear bool) (string, int64, int, error)
}

func (s *stubTmdbImpl) CheckByNameAndYear(name string, year int, switchYear bool) (string, int64, int, error) {
	s.checkByNameCalls.Add(1)
	if s.onCheckByName != nil {
		return s.onCheckByName(name, year, switchYear)
	}
	return name, 1001, year, nil
}

func (s *stubTmdbImpl) CheckByTmdbId(tmdbId int64) (string, int, error) {
	s.checkByIDCalls.Add(1)
	return "Matched", 2020, nil
}

func (s *stubTmdbImpl) CheckSeasonByTmdbId(tmdbId int64, seasonNumber int) (*tmdb.SeasonDetail, error) {
	return &tmdb.SeasonDetail{AirDate: "2008-01-20"}, nil
}

func withSilentAppLogger(t *testing.T) {
	t.Helper()
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })
}

func TestBuildScrapeAIClientRules(t *testing.T) {
	withSilentAppLogger(t)
	oldBuiltin := helpers.DEFAULT_SC_API_KEY
	t.Cleanup(func() { helpers.DEFAULT_SC_API_KEY = oldBuiltin })
	helpers.DEFAULT_SC_API_KEY = "sk-builtin-siliconflow-key"

	t.Run("enforce-rejects-empty-creds-without-siliconflow-fallback", func(t *testing.T) {
		client, err := buildScrapeAIClient(models.ScrapeSettings{
			EnableAi:   models.AiActionEnforce,
			AIProtocol: ai.ProtocolOpenAIChat,
		}, models.AiActionEnforce)
		if err == nil || client != nil {
			t.Fatalf("enforce with empty creds must fail without fallback, got client=%v err=%v", client, err)
		}
	})

	t.Run("enforce-rejects-partial-creds", func(t *testing.T) {
		client, err := buildScrapeAIClient(models.ScrapeSettings{
			EnableAi:    models.AiActionEnforce,
			AIProtocol:  ai.ProtocolOpenAIChat,
			AiBaseUrl:   "https://example.com",
			AiModelName: "gpt-4o-mini",
		}, models.AiActionEnforce)
		if err == nil || client != nil {
			t.Fatalf("enforce with partial creds must fail, got client=%v err=%v", client, err)
		}
	})

	t.Run("assist-allows-builtin-siliconflow-only-for-openai_chat-and-all-empty", func(t *testing.T) {
		client, err := buildScrapeAIClient(models.ScrapeSettings{
			EnableAi:   models.AiActionAssist,
			AIProtocol: "",
		}, models.AiActionAssist)
		if err != nil || client == nil {
			t.Fatalf("assist with empty creds and default openai_chat should build builtin client: client=%v err=%v", client, err)
		}
		defer client.Close()
		if client.Protocol() != ai.ProtocolOpenAIChat || client.BaseURL() != ai.DefaultAPIBaseURL || client.Model() != ai.DefaultModel {
			t.Fatalf("unexpected builtin client config: proto=%s base=%s model=%s", client.Protocol(), client.BaseURL(), client.Model())
		}

		// 非 openai_chat 协议不允许回退内置 SiliconFlow。
		nonOpenAI, err := buildScrapeAIClient(models.ScrapeSettings{
			EnableAi:   models.AiActionAssist,
			AIProtocol: ai.ProtocolAnthropicMessages,
		}, models.AiActionAssist)
		if err == nil || nonOpenAI != nil {
			t.Fatalf("assist with non-openai_chat empty creds must fail, got client=%v err=%v", nonOpenAI, err)
		}

		// 部分填写不允许回退内置 SiliconFlow。
		partial, err := buildScrapeAIClient(models.ScrapeSettings{
			EnableAi:   models.AiActionAssist,
			AIProtocol: ai.ProtocolOpenAIChat,
			AiBaseUrl:  "https://custom.example.com",
		}, models.AiActionAssist)
		if err == nil || partial != nil {
			t.Fatalf("assist with partial creds must fail, got client=%v err=%v", partial, err)
		}

		// 未注入内置密钥时，assist 模式下返回 nil 客户端而不阻断正则刮削。
		helpers.DEFAULT_SC_API_KEY = ""
		noKeyClient, err := buildScrapeAIClient(models.ScrapeSettings{
			EnableAi:   models.AiActionAssist,
			AIProtocol: ai.ProtocolOpenAIChat,
		}, models.AiActionAssist)
		if err != nil || noKeyClient != nil {
			t.Fatalf("assist without builtin key should return (nil, nil), got client=%v err=%v", noKeyClient, err)
		}
	})

	t.Run("ai_enable_proxy-uses-configruntime-outbound-proxy", func(t *testing.T) {
		prevSnap := configruntime.Current()
		t.Cleanup(func() { configruntime.Publish(prevSnap) })

		var proxyHits atomic.Int32
		proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxyHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"name\":\"代理识别\",\"year\":2025}"}}]}`))
		}))
		defer proxyServer.Close()

		next := prevSnap
		next.Advanced.OutboundProxyURL = proxyServer.URL
		configruntime.Publish(next)

		client, err := buildScrapeAIClient(models.ScrapeSettings{
			EnableAi:         models.AiActionEnforce,
			AIProtocol:       ai.ProtocolOpenAIChat,
			AIEnableProxy:    true,
			AiBaseUrl:        "http://ai-proxy-target.invalid",
			AiApiKey:         "sk-proxy-custom-key-123456",
			AiModelName:      "gpt-4o-mini",
			AiTimeoutSeconds: 10,
		}, models.AiActionEnforce)
		if err != nil || client == nil {
			t.Fatalf("buildScrapeAIClient with proxy failed: %v", err)
		}
		defer client.Close()
		client.SetMaxRetries(0)

		res, err := client.ExtractMediaInfo(context.Background(), "Proxy.Test.2025.mkv", "")
		if err != nil || res.Name != "代理识别" || proxyHits.Load() != 1 {
			t.Fatalf("expected request via proxy, res=%+v err=%v proxyHits=%d", res, err, proxyHits.Load())
		}
	})
}

func TestIdMovieEnforceStrictNoRegexFallbackAndAssistFallback(t *testing.T) {
	withSilentAppLogger(t)

	t.Run("enforce-nil-client-returns-error-no-panic-no-regex", func(t *testing.T) {
		tmdbStub := &stubTmdbImpl{}
		path := &models.ScrapePath{EnableAi: models.AiActionEnforce, VideoExtList: []string{".mkv"}}
		impl := NewIdMovieImpl(path, context.Background(), tmdbStub, nil, "")
		file := &models.ScrapeMediaFile{
			VideoFilename: "Inception (2010).mkv",
			Path:          "/movies/Inception (2010)",
		}
		info, err := impl.extractInfo(file)
		if err == nil || info != nil {
			t.Fatalf("enforce with nil client must fail, got info=%+v err=%v", info, err)
		}
		if tmdbStub.checkByNameCalls.Load() != 0 || tmdbStub.checkByIDCalls.Load() != 0 {
			t.Fatalf("enforce must not fall back to regex TMDB lookup, calls=%d/%d", tmdbStub.checkByNameCalls.Load(), tmdbStub.checkByIDCalls.Load())
		}
	})

	t.Run("enforce-ai-error-does-not-fall-back-to-regex", func(t *testing.T) {
		var aiCalls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			aiCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream ai failed"}}`))
		}))
		defer server.Close()

		client, err := ai.NewClient(ai.Config{
			Protocol:   ai.ProtocolOpenAIChat,
			BaseURL:    server.URL,
			APIKey:     "sk-enforce-test-key",
			Model:      "test-model",
			Timeout:    5 * time.Second,
			MaxRetries: ai.Retries(0),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		tmdbStub := &stubTmdbImpl{}
		path := &models.ScrapePath{EnableAi: models.AiActionEnforce, VideoExtList: []string{".mkv"}}
		impl := NewIdMovieImpl(path, context.Background(), tmdbStub, client, "")
		file := &models.ScrapeMediaFile{
			VideoFilename: "Inception (2010).mkv",
			Path:          "/movies/Inception (2010)",
		}
		info, err := impl.extractInfo(file)
		if err == nil || !strings.Contains(err.Error(), "upstream ai failed") || info != nil {
			t.Fatalf("enforce must return AI error directly, got info=%+v err=%v", info, err)
		}
		if aiCalls.Load() != 1 {
			t.Fatalf("expected 1 AI call, got %d", aiCalls.Load())
		}
		if tmdbStub.checkByNameCalls.Load() != 0 {
			t.Fatalf("enforce must NEVER call regex fallback when AI fails, tmdb calls=%d", tmdbStub.checkByNameCalls.Load())
		}
	})

	t.Run("enforce-inherited-from-default-settings-mode", func(t *testing.T) {
		tmdbStub := &stubTmdbImpl{}
		path := &models.ScrapePath{EnableAi: "", VideoExtList: []string{".mkv"}}
		impl := NewIdMovieImpl(path, context.Background(), tmdbStub, nil, "")
		impl.defaultAIMode = models.AiActionEnforce
		file := &models.ScrapeMediaFile{
			VideoFilename: "Inception (2010).mkv",
			Path:          "/movies/Inception (2010)",
		}
		if info, err := impl.extractInfo(file); err == nil || info != nil || tmdbStub.checkByNameCalls.Load() != 0 {
			t.Fatalf("inherited enforce mode must fail without regex fallback: info=%+v err=%v tmdbCalls=%d", info, err, tmdbStub.checkByNameCalls.Load())
		}
	})

	t.Run("assist-uses-regex-first-and-falls-back-to-ai-when-regex-fails", func(t *testing.T) {
		var aiCalls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			aiCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{
						"content": "<think>reasoning</think>\n```json\n{\"name\":\"盗梦空间\",\"year\":2010}\n```",
					}},
				},
			})
		}))
		defer server.Close()

		client, err := ai.NewClient(ai.Config{
			Protocol:   ai.ProtocolOpenAIChat,
			BaseURL:    server.URL,
			APIKey:     "sk-assist-test-key",
			Model:      "test-model",
			MaxRetries: ai.Retries(0),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		// 1) 正则可识别时不触发 AI。
		tmdbOK := &stubTmdbImpl{
			onCheckByName: func(name string, year int, switchYear bool) (string, int64, int, error) {
				return "Inception", 27205, 2010, nil
			},
		}
		path := &models.ScrapePath{EnableAi: models.AiActionAssist, VideoExtList: []string{".mkv"}}
		impl := NewIdMovieImpl(path, context.Background(), tmdbOK, client, "")
		info, err := impl.extractInfo(&models.ScrapeMediaFile{
			VideoFilename: "Inception (2010).mkv",
			Path:          "/movies/Inception (2010)",
		})
		if err != nil || info == nil || info.TmdbId != 27205 {
			t.Fatalf("assist regex match failed: info=%+v err=%v", info, err)
		}
		if aiCalls.Load() != 0 {
			t.Fatalf("assist should not call AI when regex already matched, aiCalls=%d", aiCalls.Load())
		}

		// 2) 正则查询 TMDB 失败时，平滑回退到 AI 识别。
		tmdbFallback := &stubTmdbImpl{
			onCheckByName: func(name string, year int, switchYear bool) (string, int64, int, error) {
				if name == "盗梦空间" && year == 2010 {
					return "盗梦空间", 27205, 2010, nil
				}
				return "", 0, 0, errors.New("not found")
			},
		}
		implFallback := NewIdMovieImpl(path, context.Background(), tmdbFallback, client, "")
		info, err = implFallback.extractInfo(&models.ScrapeMediaFile{
			VideoFilename: "[WeirdFansub][UnparseableTitle].mkv",
			Path:          "/movies/misc",
		})
		if err != nil || info == nil || info.Name != "盗梦空间" || info.TmdbId != 27205 {
			t.Fatalf("assist AI fallback failed: info=%+v err=%v", info, err)
		}
		if aiCalls.Load() != 1 {
			t.Fatalf("expected 1 AI assist call, got %d", aiCalls.Load())
		}
	})
}

func TestIdTvShowEnforceStrictNoRegexFallbackAndAssistFallback(t *testing.T) {
	withSilentAppLogger(t)

	t.Run("enforce-ai-error-does-not-fall-back-to-regex", func(t *testing.T) {
		var aiCalls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			aiCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"message":"tvshow ai unavailable"}}`))
		}))
		defer server.Close()

		client, err := ai.NewClient(ai.Config{
			Protocol:   ai.ProtocolOpenAIChat,
			BaseURL:    server.URL,
			APIKey:     "sk-tv-enforce-key",
			Model:      "test-model",
			MaxRetries: ai.Retries(0),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		tmdbStub := &stubTmdbImpl{}
		path := &models.ScrapePath{EnableAi: models.AiActionEnforce, VideoExtList: []string{".mkv"}}
		impl := NewIdTvShowImpl(path, context.Background(), tmdbStub, client, "")
		file := &models.ScrapeMediaFile{
			VideoFilename: "Breaking Bad (2008) S01E01.mkv",
			TvshowPath:    "/tv/Breaking Bad (2008)",
			SeasonNumber:  1,
		}
		info, err := impl.extractInfo(file)
		if err == nil || !strings.Contains(err.Error(), "tvshow ai unavailable") || info != nil {
			t.Fatalf("tvshow enforce must return AI error directly, got info=%+v err=%v", info, err)
		}
		if aiCalls.Load() != 1 || tmdbStub.checkByNameCalls.Load() != 0 {
			t.Fatalf("tvshow enforce must not call regex fallback: aiCalls=%d tmdbCalls=%d", aiCalls.Load(), tmdbStub.checkByNameCalls.Load())
		}
	})

	t.Run("enforce-nil-client-no-panic", func(t *testing.T) {
		tmdbStub := &stubTmdbImpl{}
		path := &models.ScrapePath{EnableAi: models.AiActionEnforce, VideoExtList: []string{".mkv"}}
		impl := NewIdTvShowImpl(path, context.Background(), tmdbStub, nil, "")
		file := &models.ScrapeMediaFile{
			VideoFilename: "Breaking Bad (2008) S01E01.mkv",
			TvshowPath:    "/tv/Breaking Bad (2008)",
			SeasonNumber:  1,
		}
		if info, err := impl.extractInfo(file); err == nil || info != nil || tmdbStub.checkByNameCalls.Load() != 0 {
			t.Fatalf("tvshow enforce nil client must fail cleanly: info=%+v err=%v tmdbCalls=%d", info, err, tmdbStub.checkByNameCalls.Load())
		}
	})

	t.Run("assist-regex-succeeds-even-without-ai-client", func(t *testing.T) {
		tmdbStub := &stubTmdbImpl{
			onCheckByName: func(name string, year int, switchYear bool) (string, int64, int, error) {
				return "Breaking Bad", 1396, 2008, nil
			},
		}
		path := &models.ScrapePath{EnableAi: models.AiActionAssist, VideoExtList: []string{".mkv"}}
		impl := NewIdTvShowImpl(path, context.Background(), tmdbStub, nil, "")
		info, err := impl.extractInfo(&models.ScrapeMediaFile{
			VideoFilename: "Breaking Bad (2008) S01E01.mkv",
			TvshowPath:    "/tv/Breaking Bad (2008)",
			SeasonNumber:  1,
		})
		if err != nil || info == nil || info.TmdbId != 1396 {
			t.Fatalf("tvshow assist regex should succeed without AI client: info=%+v err=%v", info, err)
		}
	})
}

func TestIdImplUsesCapturedBaseSettingsSnapshotInsteadOfGlobalReread(t *testing.T) {
	withSilentAppLogger(t)

	// 构造已捕获 EnableAi=enforce 的 TmdbMovieImpl / TmdbTvShowImpl（即使全局快照为 off 或空，也必须遵守已捕获快照）。
	capturedSettings := models.ScrapeSettings{EnableAi: models.AiActionEnforce}
	path := &models.ScrapePath{EnableAi: "", VideoExtList: []string{".mkv"}}

	movieTmdb := NewTmdbMovieImpl(path, context.Background(), nil, capturedSettings)
	movieID := NewIdMovieImpl(path, context.Background(), movieTmdb, nil, "")
	if got := movieID.effectiveAIMode(); got != models.AiActionEnforce {
		t.Fatalf("NewIdMovieImpl 未复用捕获的 settings.EnableAi：got=%q, want=%q", got, models.AiActionEnforce)
	}

	tvTmdb := NewTmdbTvShowImpl(path, context.Background(), nil, capturedSettings)
	tvID := NewIdTvShowImpl(path, context.Background(), tvTmdb, nil, "")
	if got := tvID.effectiveAIMode(); got != models.AiActionEnforce {
		t.Fatalf("NewIdTvShowImpl 未复用捕获的 settings.EnableAi：got=%q, want=%q", got, models.AiActionEnforce)
	}
}
