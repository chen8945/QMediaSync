package settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/baidupan"
	configruntime "qmediasync/internal/config/runtime"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/providers/ai"
	"qmediasync/internal/providers/tmdb"
	"qmediasync/internal/updater/github"
)

func TestSettingsSavesApplyToNewHTTPScopesAndPreserveCapturedClients(t *testing.T) {
	setupHttpProxyTest(t)
	type chatRequestBody struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	type received struct {
		url, key, language, auth string
		body                     chatRequestBody
	}
	requests := make(chan received, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := received{url: "http://" + r.Host + r.URL.Path, key: r.URL.Query().Get("api_key"), language: r.URL.Query().Get("language"), auth: r.Header.Get("Authorization")}
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&got.body); err != nil {
				t.Error(err)
				http.Error(w, "invalid request", http.StatusBadRequest)
				return
			}
		}
		requests <- got
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"title":"movie","choices":[{"message":{"content":"{\"name\":\"movie\",\"year\":2024}"}}]}`))
	})
	first, second := httptest.NewServer(handler), httptest.NewServer(handler)
	defer first.Close()
	defer second.Close()
	ctx := context.Background()
	s := GetScrapeSettingsSnapshot()
	s.TmdbEnableProxy = false
	s.TmdbUrl, s.TmdbApiKey, s.TmdbLanguage = first.URL, "old-tmdb", "zh-CN"
	s.AiBaseUrl, s.AiApiKey, s.AiModelName = first.URL, "old-ai", "old-model"
	if err := SaveTmdbSettings(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := SaveAISettings(ctx, s); err != nil {
		t.Fatal(err)
	}
	type scope struct {
		settings models.ScrapeSettings
		tmdb     *tmdb.Client
		ai       *ai.Client
	}
	oldSettings := GetScrapeSettingsSnapshot()
	oldClient, err := NewTmdbClient(&oldSettings, GetHTTPProxy())
	if err != nil {
		t.Fatal(err)
	}
	defer oldClient.Close()
	oldAI, err := NewAIClient(&oldSettings)
	if err != nil {
		t.Fatal(err)
	}
	defer oldAI.Close()
	scopes := []scope{{oldSettings, oldClient, oldAI}}
	s.TmdbUrl, s.TmdbApiKey, s.TmdbLanguage = second.URL, "new-tmdb", "en-US"
	s.AiBaseUrl, s.AiApiKey, s.AiModelName = second.URL, "new-ai", "new-model"
	if err := SaveTmdbSettings(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := SaveAISettings(ctx, s); err != nil {
		t.Fatal(err)
	}
	current := GetScrapeSettingsSnapshot()
	draft := current
	draft.TmdbApiKey, draft.TmdbLanguage = "draft-tmdb", "ja-JP"
	draft.AiApiKey, draft.AiModelName = "draft-ai", "draft-model"
	for _, config := range []models.ScrapeSettings{current, draft} {
		client, err := NewTmdbClient(&config, GetHTTPProxy())
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		aiClient, err := NewAIClient(&config)
		if err != nil {
			t.Fatal(err)
		}
		defer aiClient.Close()
		scopes = append(scopes, scope{config, client, aiClient})
	}
	const filename, prompt = "movie.2024.mkv", "keep the original directory title"
	// 草稿请求之后再次使用已保存的作用域，确保测试连接不会改写业务客户端。
	for _, index := range []int{0, 1, 2, 1} {
		operation := scopes[index]
		if _, err := operation.tmdb.GetMovieDetail(ctx, 1, operation.settings.GetTmdbLanguage()); err != nil {
			t.Fatal(err)
		}
		got := <-requests
		if got.url != operation.settings.GetTmdbApiUrl()+"/3/movie/1" || got.key != operation.settings.GetTmdbApiKey() || got.language != operation.settings.GetTmdbLanguage() {
			t.Fatalf("TMDB 请求未使用捕获的已保存配置：%+v", got)
		}
		if _, err := operation.ai.ExtractMediaInfo(ctx, filename, prompt); err != nil {
			t.Fatal(err)
		}
		got = <-requests
		if got.url != GetAIBaseURL(&operation.settings)+"/v1/chat/completions" || got.auth != "Bearer "+GetAIApiKey(&operation.settings) || got.body.Model != GetAIModelName(&operation.settings) || len(got.body.Messages) != 2 || got.body.Messages[0].Role != "system" || !strings.Contains(got.body.Messages[0].Content, prompt) || got.body.Messages[1].Role != "user" || !strings.Contains(got.body.Messages[1].Content, filename) {
			t.Fatalf("AI 请求未使用捕获的已保存配置及目录提示词：%+v", got)
		}
	}
	if GetScrapeSettingsSnapshot() != current {
		t.Fatal("草稿连接改变了已发布配置")
	}
}

func TestTMDBAndFanartSaveIsAtomic(t *testing.T) {
	setupHttpProxyTest(t)
	before := GetScrapeSettingsSnapshot()
	if err := db.Db.Exec(`CREATE TRIGGER fail_fanart BEFORE UPDATE OF fanart_api_key ON scrape_settings BEGIN SELECT RAISE(ABORT, 'fanart save rejected'); END`).Error; err != nil {
		t.Fatal(err)
	}
	updated := before
	updated.TmdbApiKey = "new-tmdb-key"
	updated.FanartApiKey = "new-fanart-key"
	if err := SaveTmdbSettings(context.Background(), updated); err == nil {
		t.Fatal("拒绝同页保存时应返回错误")
	}
	if GetScrapeSettingsSnapshot() != before {
		t.Fatal("失败的同页保存改变了有效配置")
	}
	var saved models.ScrapeSettings
	if err := db.Db.First(&saved).Error; err != nil {
		t.Fatal(err)
	}
	if saved.TmdbApiKey != before.TmdbApiKey || saved.FanartApiKey != before.FanartApiKey {
		t.Fatal("同页字段被部分提交")
	}
}

func TestSettingsSlowCommitKeepsReadersAndPreservesOmittedFields(t *testing.T) {
	setupHttpProxyTest(t)
	before := GetThreadSettingsSnapshot()
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseCommit := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseCommit()
	if err := db.Db.Callback().Update().Before("gorm:update").Register("hold_thread_commit", func(tx *gorm.DB) {
		if tx.Statement.Table == "settings" {
			close(entered)
			<-release
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer db.Db.Callback().Update().Remove("hold_thread_commit")
	upload, timeout := 3, 20
	first := make(chan error, 1)
	go func() {
		_, err := SaveThreadSettings(context.Background(), ThreadSettingsUpdate{SettingThreads: before.SettingThreads, UploadConcurrency: &upload, UploadRapidWaitTimeoutSeconds: &timeout})
		first <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("保存未进入数据库")
	}
	// 保存调用尚未返回时，读者只观察旧的完整已提交值。
	read := make(chan models.SettingThreadAndRapidWait, 1)
	go func() { read <- GetThreadSettingsSnapshot() }()
	select {
	case got := <-read:
		if got != before {
			t.Fatal("提交前发布了部分配置")
		}
	case <-time.After(time.Second):
		t.Fatal("SQL阻塞了配置读者")
	}
	releaseCommit()
	if err := <-first; err != nil {
		t.Fatalf("已开始提交应完成发布：%v", err)
	}
	if err := db.Db.Callback().Update().Remove("hold_thread_commit"); err != nil {
		t.Fatal(err)
	}
	// 此命令在旧配置下构造，省略字段仍按拥有者的最新提交合并。
	second := ThreadSettingsUpdate{SettingThreads: before.SettingThreads}
	second.DownloadThreads = 2
	if _, err := SaveThreadSettings(context.Background(), second); err != nil {
		t.Fatal(err)
	}
	current := GetThreadSettingsSnapshot()
	if current.UploadThreads != upload || current.UploadRapidWaitTimeoutSeconds != timeout || current.DownloadThreads != 2 {
		t.Fatalf("省略字段覆盖了最新提交：%+v", current)
	}
	var saved models.Settings
	if err := db.Db.First(&saved).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved.ThreadAndRapidWait(), current) {
		t.Fatal("数据库与发布快照不一致")
	}
	if before.UploadThreads == current.UploadThreads {
		t.Fatal("旧操作快照被改变")
	}
	// 部分更新仅调大初始等待间隔超过已存最大等待间隔时，应在写入拥有者内合并校验拒绝落库。
	badInterval := 1200
	if _, err := SaveThreadSettings(context.Background(), ThreadSettingsUpdate{
		SettingThreads:                 current.SettingThreads,
		UploadRapidWaitIntervalSeconds: &badInterval,
	}); err == nil {
		t.Fatal("部分更新导致 max_interval < interval 时应被拒绝")
	}
	if got := GetThreadSettingsSnapshot(); got.UploadRapidWaitIntervalSeconds != current.UploadRapidWaitIntervalSeconds {
		t.Fatalf("非法部分更新不应污染快照：got=%d want=%d", got.UploadRapidWaitIntervalSeconds, current.UploadRapidWaitIntervalSeconds)
	}
	// 校验 configruntime 默认快照与 models.DefaultV75Settings() 秒传等待默认值完全一致。
	defaultModel := models.DefaultV75Settings()
	defaultTransfer := configruntime.DefaultAppSettingsSnapshot().Transfer
	if defaultTransfer.UploadRapidWaitTimeoutSeconds != defaultModel.UploadRapidWaitTimeoutSeconds ||
		defaultTransfer.UploadRapidWaitIntervalSeconds != defaultModel.UploadRapidWaitIntervalSeconds ||
		defaultTransfer.UploadRapidWaitMaxIntervalSeconds != defaultModel.UploadRapidWaitMaxIntervalSeconds ||
		defaultTransfer.UploadRapidWaitMaxAttempts != defaultModel.UploadRapidWaitMaxAttempts {
		t.Fatalf("DefaultAppSettingsSnapshot 秒传等待默认值与 DefaultV75Settings 不一致：runtime=%+v model=%+v",
			defaultTransfer, defaultModel.SettingUploadRapidWait)
	}
}

func TestSettingsCancellationBeforeCommitKeepsSnapshot(t *testing.T) {
	setupHttpProxyTestDatabase(t, filepath.Join(t.TempDir(), "settings.db"))
	before := GetScrapeSettingsSnapshot()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := db.Db.Callback().Update().Before("gorm:update").Register("cancel_settings_before_commit", func(tx *gorm.DB) { cancel() }); err != nil {
		t.Fatal(err)
	}
	defer db.Db.Callback().Update().Remove("cancel_settings_before_commit")
	next := before
	next.TmdbApiKey = "must-not-save"
	if err := SaveTmdbSettings(ctx, next); !errors.Is(err, context.Canceled) {
		t.Fatalf("提交前取消应停止写入：%v", err)
	}
	var saved models.ScrapeSettings
	if err := db.Db.First(&saved).Error; err != nil {
		t.Fatal(err)
	}
	if saved.TmdbApiKey != before.TmdbApiKey || GetScrapeSettingsSnapshot() != before {
		t.Fatal("取消的写入改变了数据库或有效快照")
	}
}

func TestSettingsCancellationAfterCommitCompletesPublicationAndApply(t *testing.T) {
	setupHttpProxyTest(t)
	before := GetThreadSettingsSnapshot()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := db.Db.Callback().Update().After("gorm:commit_or_rollback_transaction").Register("cancel_settings_after_commit", func(tx *gorm.DB) { cancel() }); err != nil {
		t.Fatal(err)
	}
	defer db.Db.Callback().Update().Remove("cancel_settings_after_commit")
	var applied models.SettingThreadAndRapidWait
	SetThreadSettingsApplyHook(func(s models.SettingThreadAndRapidWait) error { applied = s; return nil })
	upload := 3
	if _, err := SaveThreadSettings(ctx, ThreadSettingsUpdate{SettingThreads: before.SettingThreads, UploadConcurrency: &upload}); err != nil {
		t.Fatalf("已提交写入必须完成发布：%v", err)
	}
	if ctx.Err() != context.Canceled {
		t.Fatal("测试未在提交后取消请求")
	}
	var saved models.Settings
	if err := db.Db.First(&saved).Error; err != nil {
		t.Fatal(err)
	}
	current := GetThreadSettingsSnapshot()
	if current.UploadThreads != upload || saved.ThreadAndRapidWait() != current || applied != current {
		t.Fatal("请求取消遗漏已提交的发布或本地应用")
	}
}

func TestSettingsStopRejectsNewWritesAndDrainsAcceptedCommit(t *testing.T) {
	setupHttpProxyTest(t)
	before := GetScrapeSettingsSnapshot()
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseCommit := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseCommit()
	if err := db.Db.Callback().Update().Before("gorm:update").Register("hold_settings_shutdown", func(tx *gorm.DB) { close(entered); <-release }); err != nil {
		t.Fatal(err)
	}
	defer db.Db.Callback().Update().Remove("hold_settings_shutdown")
	updated := before
	updated.TmdbApiKey = "new-key"
	done := make(chan error, 1)
	go func() { done <- SaveTmdbSettings(context.Background(), updated) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("保存未进入数据库")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := StopSettingsRuntime(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("未完成提交不能宣称退出：%v", err)
	}
	if err := SaveAISettings(context.Background(), models.ScrapeSettings{}); err == nil {
		t.Fatal("停止接纳后不应接受新写入")
	}
	releaseCommit()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := StopSettingsRuntime(context.Background()); err != nil {
		t.Fatal(err)
	}
	if GetScrapeSettingsSnapshot().TmdbApiKey != updated.TmdbApiKey {
		t.Fatal("退出遗漏已接收的发布")
	}
}

func TestSaveAISettingsPersistsEnableProxyAndAllowsClearingPrompt(t *testing.T) {
	setupHttpProxyTest(t)
	ctx := context.Background()

	initial := models.ScrapeSettings{
		EnableAi:         models.AiActionEnforce,
		AIProtocol:       ai.ProtocolGemini,
		AIEnableProxy:    true,
		AiApiKey:         "k-1",
		AiBaseUrl:        "https://generativelanguage.googleapis.com",
		AiModelName:      "gemini-2.0-flash",
		AiPrompt:         "custom prompt",
		AiTimeoutSeconds: 90,
	}
	if err := SaveAISettings(ctx, initial); err != nil {
		t.Fatalf("首次保存 AI 设置失败：%v", err)
	}
	snap := GetScrapeSettingsSnapshot()
	if !snap.AIEnableProxy || snap.AIProtocol != ai.ProtocolGemini || snap.AiPrompt != "custom prompt" || snap.AiTimeoutSeconds != 90 {
		t.Fatalf("首次保存 AI 快照不符：%+v", snap)
	}

	var stored models.ScrapeSettings
	if err := db.Db.First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if !stored.AIEnableProxy || stored.AIProtocol != ai.ProtocolGemini || stored.AiPrompt != "custom prompt" {
		t.Fatalf("数据库未持久化 AIEnableProxy / AIProtocol / AiPrompt：%+v", stored)
	}

	// 显式清空 ai_prompt 并关闭 ai_enable_proxy，同时传入 ai_timeout=0 验证默认回退为 60s。
	cleared := initial
	cleared.AIEnableProxy = false
	cleared.AiPrompt = ""
	cleared.AiTimeoutSeconds = 0
	if err := SaveAISettings(ctx, cleared); err != nil {
		t.Fatalf("清空提示词与关闭代理保存失败：%v", err)
	}
	snap = GetScrapeSettingsSnapshot()
	if snap.AIEnableProxy || snap.AiPrompt != "" || snap.AiTimeoutSeconds != ai.DefaultTimeoutSeconds {
		t.Fatalf("清空 ai_prompt 或关闭 ai_enable_proxy 未生效：%+v", snap)
	}
	if err := db.Db.First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.AIEnableProxy || stored.AiPrompt != "" || stored.AiTimeoutSeconds != ai.DefaultTimeoutSeconds {
		t.Fatalf("数据库未清空 ai_prompt 或关闭 ai_enable_proxy：%+v", stored)
	}

	// 非法协议与越界超时应被拒绝且不污染已提交快照。
	badProto := cleared
	badProto.AIProtocol = "unsupported"
	if err := SaveAISettings(ctx, badProto); err == nil {
		t.Fatal("非法 AI 协议应返回错误")
	}
	badTimeout := cleared
	badTimeout.AiTimeoutSeconds = 3
	if err := SaveAISettings(ctx, badTimeout); err == nil {
		t.Fatal("小于 5 秒的 AI 超时应返回错误")
	}
	if GetScrapeSettingsSnapshot() != snap {
		t.Fatal("被拒绝的 AI 保存修改了已提交快照")
	}
}

func TestSaveThreadSettingsAppliesBaiduPanQPSAndNetworkPreservesMirror(t *testing.T) {
	setupHttpProxyTest(t)
	prevBaiduQPS := baidupan.CurrentAPIRateLimit()
	t.Cleanup(func() {
		baidupan.SetAPIRateLimit(prevBaiduQPS)
		github.UpdateNetworkConfig("", "")
		configruntime.Reset()
	})

	ctx := context.Background()
	nextQPS := 6
	before := GetThreadSettingsSnapshot()
	if _, err := SaveThreadSettings(ctx, ThreadSettingsUpdate{
		SettingThreads: before.SettingThreads,
		BaiduPanApiQPS: &nextQPS,
	}); err != nil {
		t.Fatalf("保存百度网盘 QPS 失败：%v", err)
	}
	if got := baidupan.CurrentAPIRateLimit(); got != 6 {
		t.Fatalf("baidupan.CurrentAPIRateLimit() = %d，期望 6", got)
	}
	if got := configruntime.Current().Transfer.BaiduPanAPIQPS; got != 6 {
		t.Fatalf("configruntime Transfer.BaiduPanAPIQPS = %d，期望 6", got)
	}

	mirror := "https://mirror.example.com/"
	proxy := "http://127.0.0.1:7890"
	if _, err := SaveNetworkSettings(ctx, NetworkSettingsUpdate{
		OutboundProxyURL: &proxy,
		GitHubMirrorURL:  &mirror,
	}); err != nil {
		t.Fatalf("保存网络设置失败：%v", err)
	}
	if got := github.GetManager().CustomMirrorURL(); got != "https://mirror.example.com" {
		t.Fatalf("github.GetManager().CustomMirrorURL() = %q，期望规范化后的镜像地址", got)
	}
	if got := configruntime.Current().Advanced.GitHubMirrorURL; got != "https://mirror.example.com" {
		t.Fatalf("configruntime Advanced.GitHubMirrorURL = %q", got)
	}

	// 旧接口仅保存 http-proxy 时不得抹掉已配置的 github_mirror_url。
	if _, err := SaveHTTPProxy(ctx, "http://127.0.0.1:7891", nil); err != nil {
		t.Fatalf("SaveHTTPProxy 失败：%v", err)
	}
	if got := github.GetManager().CustomMirrorURL(); got != "https://mirror.example.com" {
		t.Fatalf("SaveHTTPProxy 意外清空了 GitHub 镜像：%q", got)
	}
	if got := GetGitHubMirrorURL(); got != "https://mirror.example.com" {
		t.Fatalf("GetGitHubMirrorURL() = %q", got)
	}
}

func TestScrapeSettingsAICredentialIsolation(t *testing.T) {
	oldBuiltinKey := helpers.DEFAULT_SC_API_KEY
	t.Cleanup(func() { helpers.DEFAULT_SC_API_KEY = oldBuiltinKey })
	helpers.DEFAULT_SC_API_KEY = "sk-builtin-siliconflow-secret"

	t.Run("assist+自定义BaseURL+空ApiKey不得注入内置密钥", func(t *testing.T) {
		s := &models.ScrapeSettings{
			EnableAi:    models.AiActionAssist,
			AIProtocol:  ai.ProtocolOpenAIChat,
			AiBaseUrl:   "https://custom-provider.example.com",
			AiApiKey:    "",
			AiModelName: "custom-model",
		}
		if got := GetAIApiKey(s); got != "" {
			t.Fatalf("自定义 BaseURL 下 GetAIApiKey() 泄露内置密钥：%q", got)
		}
		if got := GetAIBaseURL(s); got != "https://custom-provider.example.com" {
			t.Fatalf("GetAIBaseURL() = %q", got)
		}
		if got := GetAIModelName(s); got != "custom-model" {
			t.Fatalf("GetAIModelName() = %q", got)
		}
		if client, err := NewAIClient(s); err == nil || client != nil {
			if client != nil {
				_ = client.Close()
			}
			t.Fatalf("缺少 api_key 时 NewAIClient() 必须返回错误，got client=%v err=%v", client, err)
		}
	})

	t.Run("assist+用户私有ApiKey+空BaseURL不得指向SiliconFlow或OpenAI默认地址", func(t *testing.T) {
		s := &models.ScrapeSettings{
			EnableAi:    models.AiActionAssist,
			AIProtocol:  ai.ProtocolOpenAIChat,
			AiApiKey:    "sk-user-private-key",
			AiBaseUrl:   "",
			AiModelName: "user-model",
		}
		if got := GetAIBaseURL(s); got != "" {
			t.Fatalf("用户私有 ApiKey 下 GetAIBaseURL() 意外回退：%q", got)
		}
		if client, err := NewAIClient(s); err == nil || client != nil {
			if client != nil {
				_ = client.Close()
			}
			t.Fatalf("缺少 base_url 时 NewAIClient() 必须拒绝构造而非回退 SiliconFlow/api.openai.com，got client=%v err=%v", client, err)
		}
	})

	t.Run("assist+openai_chat+三项均空时使用内置SiliconFlow默认配置", func(t *testing.T) {
		s := &models.ScrapeSettings{
			EnableAi:   models.AiActionAssist,
			AIProtocol: "",
		}
		if got := GetAIApiKey(s); got != "sk-builtin-siliconflow-secret" {
			t.Fatalf("GetAIApiKey() = %q，期望内置密钥", got)
		}
		if got := GetAIBaseURL(s); got != ai.DefaultAPIBaseURL {
			t.Fatalf("GetAIBaseURL() = %q，期望 %q", got, ai.DefaultAPIBaseURL)
		}
		if got := GetAIModelName(s); got != ai.DefaultModel {
			t.Fatalf("GetAIModelName() = %q，期望 %q", got, ai.DefaultModel)
		}
		client, err := NewAIClient(s)
		if err != nil || client == nil {
			t.Fatalf("内置默认配置构造 NewAIClient() 失败：client=%v err=%v", client, err)
		}
		defer client.Close()
		if client.BaseURL() != ai.DefaultAPIBaseURL || client.Model() != ai.DefaultModel || client.Protocol() != ai.ProtocolOpenAIChat {
			t.Fatalf("内置默认客户端配置异常：proto=%s base=%s model=%s", client.Protocol(), client.BaseURL(), client.Model())
		}
	})

	t.Run("非openai_chat协议或enforce模式均不得回退内置默认配置", func(t *testing.T) {
		for _, tc := range []models.ScrapeSettings{
			{EnableAi: models.AiActionAssist, AIProtocol: ai.ProtocolAnthropicMessages},
			{EnableAi: models.AiActionEnforce, AIProtocol: ai.ProtocolOpenAIChat},
			{EnableAi: models.AiActionOff, AIProtocol: ai.ProtocolOpenAIChat},
		} {
			s := tc
			if GetAIApiKey(&s) != "" || GetAIBaseURL(&s) != "" || GetAIModelName(&s) != "" {
				t.Fatalf("配置 %+v 不应返回内置默认值：key=%q base=%q model=%q", s, GetAIApiKey(&s), GetAIBaseURL(&s), GetAIModelName(&s))
			}
			if client, err := NewAIClient(&s); err == nil || client != nil {
				if client != nil {
					_ = client.Close()
				}
				t.Fatalf("配置 %+v 不应构造客户端", s)
			}
		}
	})
}

func TestSettingsRuntimeAdmissionCoversLogCacheAndLegacyUpdateStrm(t *testing.T) {
	setupHttpProxyTest(t)

	// 阻断首次 settings 更新，使 StopSettingsRuntime 处于停止排空中状态以验证准入拒绝。
	entered, release := make(chan struct{}), make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	releaseCommit := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseCommit()
	if err := db.Db.Callback().Update().Before("gorm:update").Register("hold_admission_check", func(tx *gorm.DB) {
		if tx.Statement.Table == "settings" {
			enterOnce.Do(func() {
				close(entered)
				<-release
			})
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer db.Db.Callback().Update().Remove("hold_admission_check")

	inFlightDone := make(chan error, 1)
	go func() {
		_, err := UpdateLogSettingPatchInDB(context.Background(), helpers.LogSettingPatch{Level: helpers.LogLevelDebug})
		inFlightDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("UpdateLogSettingPatchInDB 未进入数据库更新")
	}

	stopCtx, cancelStop := context.WithCancel(context.Background())
	cancelStop()
	if err := StopSettingsRuntime(stopCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("存在在途 UpdateLogSettingPatchInDB 时 StopSettingsRuntime 必须等待而非提前退出：%v", err)
	}

	// 停止接纳后，日志补丁和旧版 UpdateStrm 均须被准入控制拒绝。
	if _, err := UpdateLogSettingPatchInDB(context.Background(), helpers.LogSettingPatch{Level: helpers.LogLevelWarn}); err == nil {
		t.Fatal("停机期间 UpdateLogSettingPatchInDB 应被拒绝")
	}
	if UpdateStrm(models.SettingStrm{Cron: "0 * * * *", StrmBaseUrl: "http://rejected.local"}, 0) {
		t.Fatal("停机期间 UpdateStrm 应被拒绝")
	}

	releaseCommit()
	if err := <-inFlightDone; err != nil {
		t.Fatalf("已受理的 UpdateLogSettingPatchInDB 应完成提交：%v", err)
	}
	if err := StopSettingsRuntime(context.Background()); err != nil {
		t.Fatalf("排空后 StopSettingsRuntime 失败：%v", err)
	}
}

func TestResetRuntimeSettingsStateClearsAllSnapshotsInPlace(t *testing.T) {
	setupHttpProxyTest(t)
	origPtr := SettingsGlobal
	proxy := "http://127.0.0.1:7890"
	mirror := "https://mirror.example.com"
	if _, err := SaveNetworkSettings(context.Background(), NetworkSettingsUpdate{
		OutboundProxyURL: &proxy,
		GitHubMirrorURL:  &mirror,
	}); err != nil {
		t.Fatal(err)
	}
	V115Login = true

	ResetRuntimeSettingsState()

	if SettingsGlobal != origPtr {
		t.Fatal("ResetRuntimeSettingsState 必须原地重置 SettingsGlobal，不得替换指针")
	}
	if SettingsGlobal.ID != 0 || SettingsGlobal.HttpProxy != "" || SettingsGlobal.GithubMirrorURL != "" {
		t.Fatalf("SettingsGlobal 字段未清空：%+v", SettingsGlobal)
	}
	if GetHTTPProxy() != "" || GetGitHubMirrorURL() != "" {
		t.Fatalf("committedSettings 未清空：proxy=%q mirror=%q", GetHTTPProxy(), GetGitHubMirrorURL())
	}
	if pb := GetPlaybackSettingsSnapshot(); pb != (PlaybackSettingsSnapshot{}) {
		t.Fatalf("playbackSettings 未清空：%+v", pb)
	}
	if V115Login {
		t.Fatal("V115Login 未重置为 false")
	}
}

func TestDefaultV75SettingsMatchesConfigRuntimeTrustedProxyCIDRs(t *testing.T) {
	def := models.DefaultV75Settings()
	var got []string
	if err := json.Unmarshal([]byte(def.TrustedProxiesJSON), &got); err != nil {
		t.Fatalf("解析 DefaultV75Settings().TrustedProxiesJSON 失败：%v", err)
	}
	if !reflect.DeepEqual(got, configruntime.DefaultTrustedProxyCIDRs) {
		t.Fatalf("DefaultV75Settings().TrustedProxiesJSON = %v，期望与 configruntime.DefaultTrustedProxyCIDRs %v 一致", got, configruntime.DefaultTrustedProxyCIDRs)
	}
}

func TestLoadSettingsPreserves100MiBMinVideoSizeBytes(t *testing.T) {
	t.Cleanup(configruntime.Reset)
	row, _ := setupHttpProxyTest(t)

	const wantMinVideoSizeBytes int64 = 104857600 // 100 MiB
	if err := db.Db.Model(&models.Settings{}).Where("id = ?", row.ID).
		Update("min_video_size_bytes", wantMinVideoSizeBytes).Error; err != nil {
		t.Fatalf("更新 min_video_size_bytes 失败：%v", err)
	}
	SettingsGlobal = nil
	loadSettings()

	if SettingsGlobal == nil || SettingsGlobal.MinVideoSizeBytes != wantMinVideoSizeBytes {
		t.Fatalf("SettingsGlobal.MinVideoSizeBytes = %v，期望原样保留 %d", SettingsGlobal, wantMinVideoSizeBytes)
	}
	if snap := configruntime.Current().StrmDefaults; snap.MinVideoSizeBytes != wantMinVideoSizeBytes {
		t.Fatalf("configruntime.Current().StrmDefaults.MinVideoSizeBytes = %d，期望 %d", snap.MinVideoSizeBytes, wantMinVideoSizeBytes)
	}
	if snap, _ := StrmSnapshot(); snap.MinVideoSizeBytes != wantMinVideoSizeBytes {
		t.Fatalf("StrmSnapshot().MinVideoSizeBytes = %d，期望 %d", snap.MinVideoSizeBytes, wantMinVideoSizeBytes)
	}
	var reloaded models.Settings
	if err := db.Db.First(&reloaded, row.ID).Error; err != nil {
		t.Fatalf("查询数据库设置失败：%v", err)
	}
	if reloaded.MinVideoSizeBytes != wantMinVideoSizeBytes {
		t.Fatalf("数据库 min_video_size_bytes = %d，期望原样保留 %d", reloaded.MinVideoSizeBytes, wantMinVideoSizeBytes)
	}
}

func TestUpdateSettingsDefaultsSyncAndPersist(t *testing.T) {
	t.Cleanup(configruntime.Reset)
	setupHttpProxyTest(t)

	if models.DefaultUpdateCheckCron != configruntime.DefaultUpdateCheckCron {
		t.Fatalf("DefaultUpdateCheckCron 不一致：models=%q configruntime=%q", models.DefaultUpdateCheckCron, configruntime.DefaultUpdateCheckCron)
	}
	def := models.DefaultV75Settings()
	if !def.AutoCheckUpdate || def.AutoUpdate || def.UpdateCheckCron != models.DefaultUpdateCheckCron {
		t.Fatalf("DefaultV75Settings 更新策略默认值异常：%+v", def)
	}

	initState := GetUpdateSettingsState()
	if !initState.AutoCheckUpdate || initState.AutoUpdate || initState.UpdateCheckCron != models.DefaultUpdateCheckCron {
		t.Fatalf("初始 GetUpdateSettingsState 异常：%+v", initState)
	}

	autoCheck := true
	autoUpdate := true
	cronExpr := "30 6 * * *"
	saved, err := SaveUpdateSettings(t.Context(), UpdateSettingsUpdate{
		AutoCheckUpdate: &autoCheck,
		AutoUpdate:      &autoUpdate,
		UpdateCheckCron: &cronExpr,
	})
	if err != nil {
		t.Fatalf("SaveUpdateSettings() error = %v", err)
	}
	if !saved.AutoCheckUpdate || !saved.AutoUpdate || saved.UpdateCheckCron != cronExpr {
		t.Fatalf("保存返回值异常：%+v", saved)
	}
	if snap := configruntime.Current().UpdatePolicy; snap != (configruntime.UpdatePolicySnapshot{
		AutoCheckUpdate: true,
		AutoUpdate:      true,
		UpdateCheckCron: cronExpr,
	}) {
		t.Fatalf("configruntime.Current().UpdatePolicy = %+v", snap)
	}

	// 关闭自动检查时必须联动关闭自动更新
	disableCheck := false
	saved2, err := SaveUpdateSettings(t.Context(), UpdateSettingsUpdate{
		AutoCheckUpdate: &disableCheck,
	})
	if err != nil {
		t.Fatalf("关闭自动检查失败：%v", err)
	}
	if saved2.AutoCheckUpdate || saved2.AutoUpdate {
		t.Fatalf("关闭自动检查后未联动关闭自动更新：%+v", saved2)
	}

	var stored models.Settings
	if err := db.Db.First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.AutoCheckUpdate || stored.AutoUpdate || stored.UpdateCheckCron != cronExpr {
		t.Fatalf("持久化数据库字段异常：%+v", stored)
	}

	// 运行时快照被重置（Generation == 0）时写入不得发生自死锁
	configruntime.Reset()
	cron2 := "45 5 * * *"
	reEnable := true
	saved3, err := SaveUpdateSettings(t.Context(), UpdateSettingsUpdate{
		AutoCheckUpdate: &reEnable,
		UpdateCheckCron: &cron2,
	})
	if err != nil {
		t.Fatalf("Generation==0 时保存更新设置失败：%v", err)
	}
	if !saved3.AutoCheckUpdate || saved3.AutoUpdate || saved3.UpdateCheckCron != cron2 {
		t.Fatalf("Generation==0 时保存响应异常：%+v", saved3)
	}
}
