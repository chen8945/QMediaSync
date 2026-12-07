package models

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/ai"
	"qmediasync/internal/baidupan"
	"qmediasync/internal/db"
	"qmediasync/internal/github"
	"qmediasync/internal/helpers"
	"qmediasync/internal/notificationmanager"
	"qmediasync/internal/openlist"
	"qmediasync/internal/tmdb"
	"qmediasync/internal/validation"
)

type AiAction string

const (
	AiActionOff     AiAction = "off"     // 关闭 AI 识别
	AiActionAssist  AiAction = "assist"  // 辅助识别，如果预设规则无法识别，则使用 AI 识别结果
	AiActionEnforce AiAction = "enforce" // 强制识别，仅使用 AI 识别结果
)

// 刮削基本设置
type ScrapeSettings struct {
	BaseModel
	HttpProxy         string   `gorm:"-" json:"-"`                                                                         // 捕获本轮使用的出站代理
	TmdbUrl           string   `json:"tmdb_url" form:"tmdb_url"`                                                           // TMDB API URL，如果不设置则使用默认值
	TmdbImageUrl      string   `json:"tmdb_image_url" form:"tmdb_image_url"`                                               // TMDB 图片 URL，如果不设置则使用默认值
	TmdbApiKey        string   `json:"tmdb_api_key" form:"tmdb_api_key" gorm:"column:tmdb_api_key"`                        // TMDB API Key，如果不设置则使用默认值
	TmdbAccessToken   string   `json:"tmdb_access_token" form:"tmdb_access_token"`                                         // TMDB Access Token，如果不设置则使用默认值
	TmdbLanguage      string   `json:"tmdb_language" form:"tmdb_language"`                                                 // TMDB 语言，默认值为"zh-CN"
	TmdbImageLanguage string   `json:"tmdb_image_language" form:"tmdb_image_language"`                                     // TMDB 图片语言，默认值为"en-US"
	TmdbEnableProxy   bool     `json:"tmdb_enable_proxy" form:"tmdb_enable_proxy"`                                         // 是否启用 TMDB 代理
	EnableAi          AiAction `json:"enable_ai" form:"enable_ai" gorm:"column:ai_mode;default:'assist'"`                  // 是否启用 AI 识别
	AIProtocol        string   `json:"ai_protocol" form:"ai_protocol" gorm:"column:ai_protocol;default:'openai_chat'"`     // AI 协议类型
	AIEnableProxy     bool     `json:"ai_enable_proxy" form:"ai_enable_proxy" gorm:"column:ai_enable_proxy;default:false"` // AI 请求是否使用系统代理
	AiBaseUrl         string   `json:"ai_base_url" form:"ai_base_url"`                                                     // AI 识别基础 URL
	AiApiKey          string   `json:"ai_api_key" form:"ai_api_key"`                                                       // AI 识别 API Key
	AiModelName       string   `json:"ai_model_name" form:"ai_model_name"`                                                 // AI 识别模型名称
	AiPrompt          string   `json:"ai_prompt" form:"ai_prompt"`                                                         // AI 识别提示词，如果留空则使用默认值
	AiTimeout         int      `json:"ai_timeout" form:"ai_timeout" gorm:"column:ai_timeout_seconds"`                      // AI 识别超时时间，单位秒
	FanartApiKey      string   `json:"fanart_api_key" form:"fanart_api_key"`                                               // Fanart.tv API Key，如果不设置则使用默认值
}

const (
	DEFAULT_LOCAL_MAX_THREADS = 5
)

func (s *ScrapeSettings) GetTmdbApiKey() string {
	if s.TmdbApiKey == "" {
		return helpers.DEFAULT_TMDB_API_KEY
	}
	return s.TmdbApiKey
}

func (s *ScrapeSettings) GetTmdbAccessToken() string {
	if s.TmdbAccessToken == "" {
		return helpers.DEFAULT_TMDB_ACCESS_TOKEN
	}
	return s.TmdbAccessToken
}

func (s *ScrapeSettings) GetFanartApiKey() string {
	if s.FanartApiKey == "" {
		return helpers.DEFAULT_FANART_API_KEY
	}
	return s.FanartApiKey
}

func (s *ScrapeSettings) GetTmdbLanguage() string {
	if s.TmdbLanguage == "" {
		return helpers.DEFAULT_TMDB_LANGUAGE
	}
	return s.TmdbLanguage
}

func (s *ScrapeSettings) GetTmdbImageLanguage() string {
	if s.TmdbImageLanguage == "" {
		return helpers.DEFAULT_TMDB_IMAGE_LANGUAGE
	}
	return s.TmdbImageLanguage
}

func (s *ScrapeSettings) GetTmdbApiUrl() string {
	if s.TmdbUrl == "" {
		return helpers.DEFAULT_TMDB_API_URL
	}
	return s.TmdbUrl
}

func (s *ScrapeSettings) GetTmdbImageUrl() string {
	if s.TmdbImageUrl == "" {
		return helpers.DEFAULT_TMDB_IMAGE_URL
	}
	return s.TmdbImageUrl
}

// GetProxyUrl 返回生效的通用代理地址：代理开关开启时用全局 HttpProxy，否则返回空（直连）。TMDB、Fanart 等刮削客户端共用。
func (s *ScrapeSettings) GetProxyUrl() string {
	if s.TmdbEnableProxy {
		return s.HttpProxy
	}
	return ""
}

func (s *ScrapeSettings) GetTmdbClient() (*tmdb.Client, error) {
	return tmdb.NewClient(s.GetTmdbApiKey(), s.GetTmdbAccessToken(), s.GetTmdbApiUrl(), s.GetTmdbLanguage(), s.GetProxyUrl())
}

// GetAiPrompt 获取 AI 识别提示词；留空时回退默认提示词。
func (s *ScrapeSettings) GetAiPrompt() string {
	if strings.TrimSpace(s.AiPrompt) == "" {
		return ai.DefaultPrompt
	}
	return s.AiPrompt
}

// GetAiProtocol 获取规范化后的 AI 协议类型。
func (s *ScrapeSettings) GetAiProtocol() string {
	return ai.NormalizeProtocol(s.AIProtocol)
}

// GetAiProxyUrl 返回 AI 请求生效的出站代理地址；代理开关关闭时返回空（直连）。
func (s *ScrapeSettings) GetAiProxyUrl() string {
	if s.AIEnableProxy {
		return s.HttpProxy
	}
	return ""
}

// usesBuiltinAIDefault 仅在辅助模式、OpenAI Chat 协议且三项自定义凭据均留空时启用内置 SiliconFlow 默认配置，
// 避免在用户填写自定义端点或私钥时发生跨供应商凭据泄露或地址错配。
func (s *ScrapeSettings) usesBuiltinAIDefault() bool {
	if s == nil {
		return false
	}
	return s.EnableAi == AiActionAssist &&
		s.GetAiProtocol() == ai.ProtocolOpenAIChat &&
		strings.TrimSpace(s.AiApiKey) == "" &&
		strings.TrimSpace(s.AiBaseUrl) == "" &&
		strings.TrimSpace(s.AiModelName) == ""
}

func (s *ScrapeSettings) GetAiApiKey() string {
	if s.usesBuiltinAIDefault() {
		return helpers.DEFAULT_SC_API_KEY
	}
	return s.AiApiKey
}

func (s *ScrapeSettings) GetAiBaseUrl() string {
	if s.usesBuiltinAIDefault() {
		return ai.DefaultAPIBaseURL
	}
	return s.AiBaseUrl
}

func (s *ScrapeSettings) GetAiTimeout() int {
	if s.AiTimeout <= 0 {
		return ai.DefaultTimeoutSeconds
	}
	return s.AiTimeout
}

func (s *ScrapeSettings) GetAiModelName() string {
	if s.usesBuiltinAIDefault() {
		return ai.DefaultModel
	}
	return s.AiModelName
}

func (s *ScrapeSettings) GetAiClient() (*ai.Client, error) {
	if s == nil {
		return nil, errors.New("AI 识别设置为空")
	}
	baseURL := strings.TrimSpace(s.GetAiBaseUrl())
	apiKey := strings.TrimSpace(s.GetAiApiKey())
	modelName := strings.TrimSpace(s.GetAiModelName())
	if s.usesBuiltinAIDefault() {
		if apiKey == "" {
			return nil, errors.New("未配置内置 AI 密钥，请填写自定义 AI 接口配置")
		}
	} else if baseURL == "" || apiKey == "" || modelName == "" {
		return nil, errors.New("AI 识别配置不完整，请同时填写 API Key、接口地址和模型名称")
	}
	return ai.NewClient(ai.Config{
		Protocol:          s.GetAiProtocol(),
		BaseURL:           baseURL,
		APIKey:            apiKey,
		Model:             modelName,
		Prompt:            s.GetAiPrompt(),
		Timeout:           time.Duration(s.GetAiTimeout()) * time.Second,
		ProxyURL:          s.GetAiProxyUrl(),
		NoFallbackBaseURL: true,
	})
}

// settingsSnapshot 只发布已提交字段，刮削及关联代理使用同一次快照。
type settingsSnapshot struct {
	Scrape          ScrapeSettings
	Threads         SettingThreadAndRapidWait
	GitHubMirrorURL string
	SettingsID      uint
}

var committedSettings atomic.Pointer[settingsSnapshot]

// GetScrapeSettingsSnapshot 返回本次操作拥有的完整配置副本。
func GetScrapeSettingsSnapshot() ScrapeSettings {
	if snapshot := committedSettings.Load(); snapshot != nil {
		return snapshot.Scrape
	}
	return ScrapeSettings{}
}

// GetThreadSettingsSnapshot 返回线程组及传输参数的已提交副本。
func GetThreadSettingsSnapshot() SettingThreadAndRapidWait {
	if snapshot := committedSettings.Load(); snapshot != nil {
		return snapshot.Threads
	}
	return SettingThreadAndRapidWait{
		SettingThreads: SettingThreads{
			UploadThreads: DefaultUploadThreads,
		},
		SettingURLValidityCheck: SettingURLValidityCheck{
			URLValidityCheckEnabled:        DefaultURLValidityCheckEnabled,
			URLValidityCheckTimeoutSeconds: DefaultURLValidityCheckTimeoutSeconds,
		},
		BaiduPanApiQPS: DefaultBaiduPanApiQPS,
	}
}

// GetHTTPProxy 返回已提交的通用出站代理，不应用刮削代理开关。
func GetHTTPProxy() string {
	return GetScrapeSettingsSnapshot().HttpProxy
}

// GetGitHubMirrorURL 返回已提交的用户自定义 GitHub 更新加速镜像地址。
func GetGitHubMirrorURL() string {
	if snapshot := committedSettings.Load(); snapshot != nil {
		return snapshot.GitHubMirrorURL
	}
	return ""
}

func currentSettingsSnapshot() settingsSnapshot {
	if snapshot := committedSettings.Load(); snapshot != nil {
		return *snapshot
	}
	return settingsSnapshot{Threads: GetThreadSettingsSnapshot()}
}

// publishLoadedSettings 仅由启动加载或有序写入拥有者调用。
func publishLoadedSettings(settings Settings) {
	next := currentSettingsSnapshot()
	next.SettingsID = settings.ID
	next.Threads = settings.ThreadAndRapidWait()
	next.Scrape.HttpProxy = settings.HttpProxy
	next.GitHubMirrorURL = settings.GithubMirrorURL
	committedSettings.Store(&next)
}

func loadScrapeSettingsLocked() (*ScrapeSettings, error) {
	var loaded ScrapeSettings
	if err := db.Db.First(&loaded).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		if err := initScrapeSetting(db.Db, true); err != nil {
			return nil, err
		}
		if err := db.Db.First(&loaded).Error; err != nil {
			return nil, err
		}
	}
	next := currentSettingsSnapshot()
	loaded.HttpProxy = next.Scrape.HttpProxy
	next.Scrape = loaded
	committedSettings.Store(&next)
	return &loaded, nil
}

// LoadScrapeSettings 加载刮削设置；运行中与保存共用同一写锁顺序。
func LoadScrapeSettings() *ScrapeSettings {
	if isSettingsRuntimeStarted() {
		if _, err := submitSettingsCommand(context.Background(), settingsCommand{kind: settingsReloadScrape}); err != nil {
			helpers.AppLogger.Errorf("加载刮削设置失败：%v", err)
			return nil
		}
		loaded := GetScrapeSettingsSnapshot()
		return &loaded
	}
	var loaded *ScrapeSettings
	err := withSettingsWriteLock(func() error {
		var loadErr error
		loaded, loadErr = loadScrapeSettingsLocked()
		return loadErr
	})
	if err != nil {
		helpers.AppLogger.Errorf("加载刮削设置失败：%v", err)
		return nil
	}
	return loaded
}

// ThreadSettingsUpdate 保留可选字段的省略信息，进入写入序列后合并最新值。
type ThreadSettingsUpdate struct {
	SettingThreads
	UploadConcurrency              *int
	BaiduPanApiQPS                 *int
	UploadRapidWaitEnabled         *int
	UploadRapidWaitTimeoutSeconds  *int
	UploadRapidWaitIntervalSeconds *int
	UploadRapidWaitMinSize         *int64
	UploadRapidWaitForceSize       *int64
	UploadRapidWaitSkipUpload      *int
	URLValidityCheckEnabled        *int
	URLValidityCheckTimeoutSeconds *int
}

// Merge 在同一写入拥有者内保留当前已提交的可选字段。
func (update ThreadSettingsUpdate) Merge(current SettingThreadAndRapidWait) SettingThreadAndRapidWait {
	uploadThreads := current.UploadThreads
	current.SettingThreads = update.SettingThreads
	if update.UploadConcurrency != nil {
		current.UploadThreads = *update.UploadConcurrency
	} else {
		current.UploadThreads = uploadThreads
		if current.UploadThreads < 1 || current.UploadThreads > MaxUploadThreads {
			current.UploadThreads = DefaultUploadThreads
		}
	}
	if update.BaiduPanApiQPS != nil {
		current.BaiduPanApiQPS = *update.BaiduPanApiQPS
	} else if current.BaiduPanApiQPS <= 0 {
		current.BaiduPanApiQPS = DefaultBaiduPanApiQPS
	}
	if update.UploadRapidWaitEnabled != nil {
		current.UploadRapidWaitEnabled = *update.UploadRapidWaitEnabled
	}
	if update.UploadRapidWaitTimeoutSeconds != nil {
		current.UploadRapidWaitTimeoutSeconds = *update.UploadRapidWaitTimeoutSeconds
	}
	if update.UploadRapidWaitIntervalSeconds != nil {
		current.UploadRapidWaitIntervalSeconds = *update.UploadRapidWaitIntervalSeconds
	}
	if update.UploadRapidWaitMinSize != nil {
		current.UploadRapidWaitMinSize = *update.UploadRapidWaitMinSize
	}
	if update.UploadRapidWaitForceSize != nil {
		current.UploadRapidWaitForceSize = *update.UploadRapidWaitForceSize
	}
	if update.UploadRapidWaitSkipUpload != nil {
		current.UploadRapidWaitSkipUpload = *update.UploadRapidWaitSkipUpload
	}
	if update.URLValidityCheckEnabled != nil {
		current.URLValidityCheckEnabled = *update.URLValidityCheckEnabled
	}
	if update.URLValidityCheckTimeoutSeconds != nil {
		current.URLValidityCheckTimeoutSeconds = *update.URLValidityCheckTimeoutSeconds
	}
	return current
}

// NetworkSettingsUpdate 表示网络代理与 GitHub 更新镜像的可选补丁。
type NetworkSettingsUpdate struct {
	OutboundProxyURL    *string
	PreserveCredentials *bool
	GitHubMirrorURL     *string
}

type settingsCommandKind uint8

const (
	settingsSaveTMDB settingsCommandKind = iota
	settingsSaveAI
	settingsSaveNetwork
	settingsSaveThreads
	settingsReload
	settingsReloadScrape
)

type settingsCommand struct {
	kind    settingsCommandKind
	scrape  ScrapeSettings
	threads ThreadSettingsUpdate
	network NetworkSettingsUpdate
}

type settingsCommandResult struct {
	warnings []string
	err      error
}

type settingsRuntime struct {
	accepting bool
	inFlight  int
	drained   chan struct{}
	closed    bool
}

var settingsRuntimeMu sync.Mutex
var activeSettingsRuntime *settingsRuntime

type threadSettingsApplyHook struct {
	apply func(SettingThreadAndRapidWait) error
}

var threadSettingsApply atomic.Pointer[threadSettingsApplyHook]

// SetThreadSettingsApplyHook 接入组合层的 115 请求额度应用，不引入反向依赖。
func SetThreadSettingsApplyHook(apply func(SettingThreadAndRapidWait) error) {
	if apply == nil {
		threadSettingsApply.Store(nil)
		return
	}
	threadSettingsApply.Store(&threadSettingsApplyHook{apply: apply})
}

// StartSettingsRuntime 在加载完成后开放设置写入并由统一 settingsWriteMu 同步串行执行。
func StartSettingsRuntime() error {
	settingsRuntimeMu.Lock()
	defer settingsRuntimeMu.Unlock()
	if activeSettingsRuntime != nil {
		if activeSettingsRuntime.accepting {
			return nil
		}
		if !activeSettingsRuntime.closed {
			return errors.New("设置写入仍在停止中")
		}
	}
	activeSettingsRuntime = &settingsRuntime{
		accepting: true,
		drained:   make(chan struct{}),
	}
	return nil
}

func isSettingsRuntimeStarted() bool {
	settingsRuntimeMu.Lock()
	defer settingsRuntimeMu.Unlock()
	return activeSettingsRuntime != nil
}

// StopSettingsRuntime 先拒绝新写入，再等待已受理的在途写入与发布完成。
func StopSettingsRuntime(ctx context.Context) error {
	settingsRuntimeMu.Lock()
	runtime := activeSettingsRuntime
	if runtime == nil {
		settingsRuntimeMu.Unlock()
		return nil
	}
	if runtime.accepting {
		runtime.accepting = false
		if runtime.inFlight == 0 && !runtime.closed {
			runtime.closed = true
			close(runtime.drained)
		}
	}
	drained := runtime.drained
	settingsRuntimeMu.Unlock()

	select {
	case <-drained:
		settingsRuntimeMu.Lock()
		if activeSettingsRuntime == runtime {
			activeSettingsRuntime = nil
		}
		settingsRuntimeMu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func submitSettingsCommand(ctx context.Context, command settingsCommand) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	settingsRuntimeMu.Lock()
	runtime := activeSettingsRuntime
	if runtime == nil || !runtime.accepting {
		settingsRuntimeMu.Unlock()
		return nil, errors.New("设置写入当前不可用")
	}
	runtime.inFlight++
	settingsRuntimeMu.Unlock()

	defer func() {
		settingsRuntimeMu.Lock()
		runtime.inFlight--
		if !runtime.accepting && runtime.inFlight == 0 && !runtime.closed {
			runtime.closed = true
			close(runtime.drained)
		}
		settingsRuntimeMu.Unlock()
	}()

	// 受理后同步持有统一写锁完成落库、快照发布与本地应用。
	result := applySettingsCommand(ctx, command)
	return result.warnings, result.err
}

// runWithSettingsAdmission 在 settingsRuntime 已启动时复用相同的准入控制与停机排空计数；
// 未启动时（如独立单测）直接执行，确保全部分域设置写入在生产环境停机时均能优雅排空。
func runWithSettingsAdmission(ctx context.Context, fn func(context.Context) ([]string, error)) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	settingsRuntimeMu.Lock()
	runtime := activeSettingsRuntime
	if runtime == nil {
		settingsRuntimeMu.Unlock()
		return fn(ctx)
	}
	if !runtime.accepting {
		settingsRuntimeMu.Unlock()
		return nil, errors.New("设置写入当前不可用")
	}
	runtime.inFlight++
	settingsRuntimeMu.Unlock()

	defer func() {
		settingsRuntimeMu.Lock()
		runtime.inFlight--
		if !runtime.accepting && runtime.inFlight == 0 && !runtime.closed {
			runtime.closed = true
			close(runtime.drained)
		}
		settingsRuntimeMu.Unlock()
	}()

	return fn(ctx)
}

// SaveTmdbSettings 将 TMDB 与 Fanart 同页字段一次提交并发布。
func SaveTmdbSettings(ctx context.Context, settings ScrapeSettings) error {
	_, err := submitSettingsCommand(ctx, settingsCommand{kind: settingsSaveTMDB, scrape: settings})
	return err
}

// SaveAISettings 提交 AI 页面字段，失败不改变有效设置。
func SaveAISettings(ctx context.Context, settings ScrapeSettings) error {
	_, err := submitSettingsCommand(ctx, settingsCommand{kind: settingsSaveAI, scrape: settings})
	return err
}

// SaveNetworkSettings 持久化并热应用出站代理与 GitHub 更新镜像配置；省略字段保留原值。
func SaveNetworkSettings(ctx context.Context, update NetworkSettingsUpdate) ([]string, error) {
	return submitSettingsCommand(ctx, settingsCommand{kind: settingsSaveNetwork, network: update})
}

// SaveHTTPProxy 按最新提交值解析凭据保留意图，并完成本地应用（保留现有 GitHub 镜像配置）。
func SaveHTTPProxy(ctx context.Context, submitted string, preserveCredentials *bool) ([]string, error) {
	return SaveNetworkSettings(ctx, NetworkSettingsUpdate{
		OutboundProxyURL:    &submitted,
		PreserveCredentials: preserveCredentials,
	})
}

// SaveThreadSettings 提交线程组并有序应用队列及网盘请求额度。
func SaveThreadSettings(ctx context.Context, update ThreadSettingsUpdate) ([]string, error) {
	return submitSettingsCommand(ctx, settingsCommand{kind: settingsSaveThreads, threads: update})
}

// ResolveHTTPProxy 在同一配置副本内还原当前代理凭据，端点变化不会转发旧凭据。
func ResolveHTTPProxy(submitted, stored string, preserveCredentials *bool) string {
	preserve := submitted != "" && submitted == validation.RedactProxyURL(stored)
	if preserveCredentials != nil {
		preserve = *preserveCredentials
	}
	if submitted == "" || stored == "" || !preserve {
		return submitted
	}
	current, err := url.Parse(stored)
	if err != nil || current.User == nil {
		return submitted
	}
	next, err := url.Parse(submitted)
	if err != nil {
		return submitted
	}
	if !strings.EqualFold(current.Scheme, next.Scheme) || !strings.EqualFold(current.Host, next.Host) {
		return submitted
	}
	next.User = current.User
	return next.String()
}

func applySettingsCommand(ctx context.Context, command settingsCommand) settingsCommandResult {
	if command.kind == settingsReload {
		loadSettings()
		return settingsCommandResult{}
	}
	if command.kind == settingsReloadScrape {
		var err error
		_ = withSettingsWriteLock(func() error {
			_, err = loadScrapeSettingsLocked()
			return err
		})
		return settingsCommandResult{err: err}
	}

	var result settingsCommandResult
	_ = withSettingsWriteLock(func() error {
		if err := ctx.Err(); err != nil {
			result = settingsCommandResult{err: err}
			return err
		}
		next := currentSettingsSnapshot()
		var update map[string]any
		var model any
		switch command.kind {
		case settingsSaveTMDB:
			s := command.scrape
			next.Scrape.TmdbApiKey, next.Scrape.TmdbAccessToken = s.TmdbApiKey, s.TmdbAccessToken
			next.Scrape.TmdbUrl, next.Scrape.TmdbImageUrl = s.TmdbUrl, s.TmdbImageUrl
			next.Scrape.TmdbLanguage, next.Scrape.TmdbImageLanguage = s.TmdbLanguage, s.TmdbImageLanguage
			next.Scrape.TmdbEnableProxy, next.Scrape.FanartApiKey = s.TmdbEnableProxy, s.FanartApiKey
			update = map[string]any{
				"tmdb_api_key":        s.TmdbApiKey,
				"tmdb_access_token":   s.TmdbAccessToken,
				"tmdb_url":            s.TmdbUrl,
				"tmdb_image_url":      s.TmdbImageUrl,
				"tmdb_language":       s.TmdbLanguage,
				"tmdb_image_language": s.TmdbImageLanguage,
				"tmdb_enable_proxy":   s.TmdbEnableProxy,
				"fanart_api_key":      s.FanartApiKey,
			}
			model = &next.Scrape
		case settingsSaveAI:
			s := command.scrape
			protocol := ai.NormalizeProtocol(s.AIProtocol)
			if !ai.IsValidProtocol(protocol) {
				result = settingsCommandResult{err: fmt.Errorf("%w：%s", ai.ErrUnsupportedProtocol, strings.TrimSpace(s.AIProtocol))}
				return result.err
			}
			timeout := s.AiTimeout
			if timeout == 0 {
				timeout = ai.DefaultTimeoutSeconds
			}
			if timeout < ai.MinTimeoutSeconds || timeout > ai.MaxTimeoutSeconds {
				result = settingsCommandResult{err: fmt.Errorf("AI 超时时间必须在 %d 到 %d 秒之间", ai.MinTimeoutSeconds, ai.MaxTimeoutSeconds)}
				return result.err
			}
			if s.EnableAi != "" {
				switch s.EnableAi {
				case AiActionOff, AiActionAssist, AiActionEnforce:
				default:
					result = settingsCommandResult{err: fmt.Errorf("不支持的 AI 识别模式：%s", s.EnableAi)}
					return result.err
				}
			}
			next.Scrape.AIProtocol = protocol
			next.Scrape.AIEnableProxy = s.AIEnableProxy
			next.Scrape.AiApiKey = s.AiApiKey
			next.Scrape.AiBaseUrl = s.AiBaseUrl
			next.Scrape.AiModelName = s.AiModelName
			next.Scrape.AiPrompt = s.AiPrompt
			next.Scrape.AiTimeout = timeout
			update = map[string]any{
				"ai_protocol":        protocol,
				"ai_enable_proxy":    s.AIEnableProxy,
				"ai_api_key":         s.AiApiKey,
				"ai_base_url":        s.AiBaseUrl,
				"ai_model_name":      s.AiModelName,
				"ai_prompt":          s.AiPrompt,
				"ai_timeout_seconds": timeout,
			}
			if s.EnableAi != "" {
				next.Scrape.EnableAi = s.EnableAi
				update["ai_mode"] = s.EnableAi
			}
			model = &next.Scrape
		case settingsSaveNetwork:
			update = make(map[string]any, 2)
			if command.network.OutboundProxyURL != nil {
				next.Scrape.HttpProxy = ResolveHTTPProxy(*command.network.OutboundProxyURL, next.Scrape.HttpProxy, command.network.PreserveCredentials)
				update["outbound_proxy_url"] = next.Scrape.HttpProxy
			}
			if command.network.GitHubMirrorURL != nil {
				rawMirror := strings.TrimSpace(*command.network.GitHubMirrorURL)
				if rawMirror == "" {
					next.GitHubMirrorURL = ""
				} else {
					normalizedMirror, mirrorErr := github.NormalizeMirrorURL(rawMirror)
					if mirrorErr != nil {
						result = settingsCommandResult{err: mirrorErr}
						return result.err
					}
					next.GitHubMirrorURL = normalizedMirror
				}
				update["github_mirror_url"] = next.GitHubMirrorURL
			}
			if len(update) == 0 {
				result = settingsCommandResult{warnings: []string{}}
				return nil
			}
			model = &Settings{BaseModel: BaseModel{ID: next.SettingsID}}
		case settingsSaveThreads:
			next.Threads = command.threads.Merge(next.Threads)
			update = next.Threads.ToMap()
			model = &Settings{BaseModel: BaseModel{ID: next.SettingsID}}
		}
		dbResult := db.Db.WithContext(ctx).Model(model).Updates(update)
		if dbResult.Error != nil {
			// GORM 追加回滚错误时可能丢失原取消错误链。
			result = settingsCommandResult{err: errors.Join(dbResult.Error, ctx.Err())}
			return result.err
		}
		if dbResult.RowsAffected == 0 {
			result = settingsCommandResult{err: errors.New("没有找到要更新的设置记录")}
			return result.err
		}
		committedSettings.Store(&next)
		if SettingsGlobal != nil {
			switch command.kind {
			case settingsSaveNetwork:
				SettingsGlobal.HttpProxy = next.Scrape.HttpProxy
				SettingsGlobal.GithubMirrorURL = next.GitHubMirrorURL
				publishCurrentConfigRuntimeSnapshotLocked()
			case settingsSaveThreads:
				SettingsGlobal.SettingThreads = next.Threads.SettingThreads
				SettingsGlobal.SettingUploadRapidWait = next.Threads.SettingUploadRapidWait
				SettingsGlobal.SettingURLValidityCheck = next.Threads.SettingURLValidityCheck
				SettingsGlobal.BaiduPanApiQPS = next.Threads.BaiduPanApiQPS
				publishCurrentConfigRuntimeSnapshotLocked()
			}
		}
		warnings := make([]string, 0)
		switch command.kind {
		case settingsSaveNetwork:
			github.UpdateNetworkConfig(next.Scrape.HttpProxy, next.GitHubMirrorURL)
			if command.network.OutboundProxyURL != nil {
				if err := baidupan.SetHTTPProxy(next.Scrape.HttpProxy); err != nil {
					helpers.AppLogger.Warnf("代理已保存，百度网盘客户端应用失败：%v", err)
					warnings = append(warnings, "设置已保存，百度网盘客户端代理应用失败，请重新保存重试")
				}
				if err := openlist.SetHTTPProxy(next.Scrape.HttpProxy); err != nil {
					helpers.AppLogger.Warnf("代理已保存，OpenList 客户端应用失败：%v", err)
					warnings = append(warnings, "设置已保存，OpenList 客户端代理应用失败，请重新保存重试")
				}
			}
		case settingsSaveThreads:
			if GlobalDownloadQueue != nil {
				GlobalDownloadQueue.UpdateConcurrency(next.Threads.DownloadThreads)
			}
			if GlobalUploadQueue != nil {
				GlobalUploadQueue.UpdateConcurrency(next.Threads.UploadThreads)
			}
			openlist.SetRateLimitConfig(next.Threads.OpenlistQPS, next.Threads.OpenlistRetry, next.Threads.OpenlistRetryDelay)
			baidupan.SetAPIRateLimit(next.Threads.BaiduPanApiQPS)
			if hook := threadSettingsApply.Load(); hook != nil {
				if err := hook.apply(next.Threads); err != nil {
					helpers.AppLogger.Warnf("线程设置已保存，请求额度应用失败：%v", err)
					warnings = append(warnings, "设置已保存，请求额度应用失败，请重新保存重试")
				}
			}
		}
		result = settingsCommandResult{warnings: warnings}
		return nil
	})
	if result.err == nil && command.kind == settingsSaveNetwork && command.network.OutboundProxyURL != nil {
		if manager := notificationmanager.GlobalEnhancedNotificationManager; manager != nil {
			if err := manager.LoadChannels(); err != nil {
				helpers.AppLogger.Warnf("代理已保存，通知渠道应用失败：%v", err)
				result.warnings = append(result.warnings, "设置已保存，通知渠道应用失败，请重新保存重试")
			}
		}
	}
	return result
}

// TestTmdb 测试独立草稿客户端，不发布业务配置。
func (s *ScrapeSettings) TestTmdb(ctx context.Context) bool {
	client, err := s.GetTmdbClient()
	if err != nil {
		return false
	}
	defer client.Close()
	return client.TestToken(ctx)
}

// TestAi 使用独立草稿客户端及实际请求预算，测试连接不重试以快速暴露上游错误。
func (s *ScrapeSettings) TestAi(ctx context.Context) error {
	client, err := s.GetAiClient()
	if err != nil {
		return err
	}
	defer client.Close()
	client.SetMaxRetries(0)
	return client.TestConnection(ctx, s.GetAiPrompt())
}

// ExtractByAi 捕获调用者配置，操作结束释放其私有客户端。
func (s *ScrapeSettings) ExtractByAi(ctx context.Context, filename string) (*ai.MediaInfoResult, error) {
	client, err := s.GetAiClient()
	if err != nil {
		return nil, err
	}
	defer client.Close()
	return client.ExtractMediaInfo(ctx, filename, s.GetAiPrompt())
}

// ImageURL 将本轮元数据的图片路径转换为当前配置地址。
func (s *ScrapeSettings) ImageURL(path string) string {
	return fmt.Sprintf("%s/t/p/original%s", s.GetTmdbImageUrl(), path)
}
