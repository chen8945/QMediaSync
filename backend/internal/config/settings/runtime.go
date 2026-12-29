package settings

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	notificationmanager "qmediasync/internal/notification/manager"
	"qmediasync/internal/providers/ai"
	"qmediasync/internal/updater/github"
	"qmediasync/internal/validation"
)

var (
	// V115Login 记录 115 登录运行态标志。
	V115Login bool
	// SettingsGlobal 保存当前已加载的全局设置内存缓存，由 settingsWriteMu 保护。
	SettingsGlobal = &models.Settings{}
)

// RegisterModelHooks 向 models 注册只读配置快照提供者，保持 models 对 config/* 零导入。
// 由 app/bootstrap.go 在启动期统一装配，避免包导入产生进程级副作用。
func RegisterModelHooks() {
	models.SetStrmDefaultsProvider(currentStrmDefaultsForModel)
	models.SetScrapeSettingsProvider(GetScrapeSettingsSnapshot)
}

// PlaybackSettingsSnapshot 保存同一次发布的播放模式和预加载代际。
type PlaybackSettingsSnapshot struct {
	LocalProxy           int
	MultiPlaybackEnabled bool
	PreloadEnabled       bool
	StrmBaseURL          string
	Generation           uint64
}

type playbackSettingsChangeHook struct {
	changed func(PlaybackSettingsSnapshot)
}

var (
	playbackSettings     atomic.Pointer[PlaybackSettingsSnapshot]
	playbackSettingsHook atomic.Pointer[playbackSettingsChangeHook]
)

// GetPlaybackSettingsSnapshot 返回不可变播放配置；首次加载前默认关闭预加载。
func GetPlaybackSettingsSnapshot() PlaybackSettingsSnapshot {
	if current := playbackSettings.Load(); current != nil {
		return *current
	}
	return PlaybackSettingsSnapshot{}
}

// SetPlaybackSettingsChangeHook 注册成功发布后的通知，回调在设置写锁外同步执行。
// 并发保存的通知可能交错，接收方应按 Generation 或最新快照处理。
func SetPlaybackSettingsChangeHook(changed func(PlaybackSettingsSnapshot)) {
	if changed == nil {
		playbackSettingsHook.Store(nil)
		return
	}
	playbackSettingsHook.Store(&playbackSettingsChangeHook{changed: changed})
}

func publishPlaybackSettingsLocked(s *models.Settings) *PlaybackSettingsSnapshot {
	previous := playbackSettings.Load()
	next := PlaybackSettingsSnapshot{
		LocalProxy: s.LocalProxy, MultiPlaybackEnabled: s.MultiPlaybackEnabled == 1,
		PreloadEnabled: s.StrmPreloadEnabled == 1, StrmBaseURL: s.StrmBaseUrl, Generation: 1,
	}
	if previous != nil {
		if previous.LocalProxy == next.LocalProxy &&
			previous.MultiPlaybackEnabled == next.MultiPlaybackEnabled && previous.PreloadEnabled == next.PreloadEnabled &&
			previous.StrmBaseURL == next.StrmBaseURL {
			return nil
		}
		next.Generation = previous.Generation + 1
	}
	playbackSettings.Store(&next)
	return &next
}

func notifyPlaybackSettingsChanged(snapshot *PlaybackSettingsSnapshot) {
	if snapshot != nil {
		if hook := playbackSettingsHook.Load(); hook != nil {
			hook.changed(*snapshot)
		}
	}
}

// ResetRuntimeSettingsState 在写锁保护下清空运行期设置缓存，原地重置 SettingsGlobal 避免指针替换引发数据竞争。
func ResetRuntimeSettingsState() {
	_ = withSettingsWriteLock(func() error {
		if SettingsGlobal != nil {
			*SettingsGlobal = models.Settings{}
		}
		committedSettings.Store(nil)
		playbackSettings.Store(nil)
		V115Login = false
		return nil
	})
}

// GetPlaybackSettings 返回同一次发布的本地代理和多端播放配置。
func GetPlaybackSettings() (localProxy int, multiPlaybackEnabled bool) {
	current := GetPlaybackSettingsSnapshot()
	return current.LocalProxy, current.MultiPlaybackEnabled
}

func cloneStrmConfigSnapshotLocked(s *models.Settings) (models.SettingStrm, int, int) {
	if s == nil {
		return models.SettingStrm{}, 0, 0
	}
	strm := s.SettingStrm
	strm.VideoExtArr = slices.Clone(strm.VideoExtArr)
	strm.MetaExtArr = slices.Clone(strm.MetaExtArr)
	strm.ExcludeNameArr = slices.Clone(strm.ExcludeNameArr)
	strm.ExcludeNameRegexArr = slices.Clone(strm.ExcludeNameRegexArr)
	return strm, s.MultiPlaybackEnabled, s.StrmPreloadEnabled
}

// StrmSnapshot 返回全局设置中独立的 STRM 设置副本及多端播放开关。
func StrmSnapshot() (models.SettingStrm, int) {
	strm, multiPlaybackEnabled, _ := StrmConfigSnapshot()
	return strm, multiPlaybackEnabled
}

// StrmSnapshotOf 返回指定设置对象中独立的 STRM 设置副本及多端播放开关。
func StrmSnapshotOf(s *models.Settings) (models.SettingStrm, int) {
	settingsWriteMu.RLock()
	defer settingsWriteMu.RUnlock()
	strm, multiPlaybackEnabled, _ := cloneStrmConfigSnapshotLocked(s)
	return strm, multiPlaybackEnabled
}

// StrmConfigSnapshot 返回全局设置中独立的 STRM 配置及两个全局开关。
func StrmConfigSnapshot() (models.SettingStrm, int, int) {
	settingsWriteMu.RLock()
	defer settingsWriteMu.RUnlock()
	return cloneStrmConfigSnapshotLocked(SettingsGlobal)
}

// UpdateStrm 持久化并热发布全局 STRM 设置及播放开关。
func UpdateStrm(req models.SettingStrm, multiPlaybackEnabled int, preloadEnabled ...*int) bool {
	if req.VideoExtArr == nil {
		req.VideoExtArr = []string{}
	}
	if req.MetaExtArr == nil {
		req.MetaExtArr = []string{}
	}
	strm := req.EncodeArr()
	if strm == nil {
		helpers.AppLogger.Errorf("编码 STRM 设置失败")
		return false
	}
	strm = strm.DecodeArr(true)
	if strm == nil {
		helpers.AppLogger.Errorf("解码 STRM 设置失败")
		return false
	}
	var snapshot *PlaybackSettingsSnapshot
	var previousPreload, nextPreload int
	_, err := runWithSettingsAdmission(context.Background(), func(admitCtx context.Context) ([]string, error) {
		writeErr := withSettingsWriteLock(func() error {
			if SettingsGlobal == nil {
				return errors.New("全局设置未初始化")
			}
			// 使用副本，避免 GORM 在写库失败时改写运行时设置。
			updated := *SettingsGlobal
			updated.SettingStrm = *strm
			updated.MultiPlaybackEnabled = multiPlaybackEnabled
			if len(preloadEnabled) > 0 && preloadEnabled[0] != nil {
				updated.StrmPreloadEnabled = *preloadEnabled[0]
			}

			updateData := strm.ToMap(true, true)
			updateData["multi_playback_enabled"] = multiPlaybackEnabled
			updateData["strm_preload_enabled"] = updated.StrmPreloadEnabled
			if err := db.Db.WithContext(admitCtx).Model(&updated).Where("id = ?", SettingsGlobal.ID).Updates(updateData).Error; err != nil {
				return err
			}
			SettingsGlobal.SettingStrm = updated.SettingStrm
			SettingsGlobal.MultiPlaybackEnabled = updated.MultiPlaybackEnabled
			previousPreload = SettingsGlobal.StrmPreloadEnabled
			SettingsGlobal.StrmPreloadEnabled = updated.StrmPreloadEnabled
			nextPreload = updated.StrmPreloadEnabled
			SettingsGlobal.UpdatedAt = updated.UpdatedAt
			snapshot = publishPlaybackSettingsLocked(SettingsGlobal)
			PublishSettingsSnapshot(*SettingsGlobal)
			return nil
		})
		return nil, writeErr
	})
	if err != nil {
		helpers.AppLogger.Errorf("更新 STRM 设置失败：%v", err)
		return false
	}
	notifyPlaybackSettingsChanged(snapshot)
	if previousPreload != nextPreload {
		if nextPreload == 1 {
			helpers.AppLogger.Infof("STRM 预加载已开启")
		} else {
			helpers.AppLogger.Infof("STRM 预加载已关闭")
		}
	}
	return true
}

// LoadSettings 从数据库加载全局设置并发布所有运行时快照。
func LoadSettings() {
	if isSettingsRuntimeStarted() {
		if _, err := submitSettingsCommand(context.Background(), settingsCommand{kind: settingsReload}); err != nil {
			helpers.AppLogger.Errorf("加载设置失败：%v", err)
		}
		return
	}
	loadSettings()
}

func loadSettings() {
	var snapshot *PlaybackSettingsSnapshot
	_ = withSettingsWriteLock(func() error {
		var loaded models.Settings
		if err := db.Db.Take(&loaded).Error; err != nil {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("load settings failed: %v", err)
			}
			return err
		}
		strm := loaded.SettingStrm.DecodeArr(true)
		if strm == nil {
			return nil
		}
		loaded.SettingStrm = *strm
		if SettingsGlobal == nil {
			SettingsGlobal = &models.Settings{}
		}
		*SettingsGlobal = loaded
		publishLoadedSettings(loaded)
		snapshot = publishPlaybackSettingsLocked(SettingsGlobal)
		PublishSettingsSnapshot(loaded)
		helpers.ApplyDBLogSettings(loaded.LogLevel, loaded.LogMaxSizeBytes, loaded.LogMaxBackups, loaded.LogMaxAgeDays)
		return nil
	})
	notifyPlaybackSettingsChanged(snapshot)
}

// InitNotificationManager 加载全局通知渠道配置。
func InitNotificationManager() {
	if notificationmanager.GlobalEnhancedNotificationManager == nil {
		return
	}

	if err := notificationmanager.GlobalEnhancedNotificationManager.LoadChannels(); err != nil {
		helpers.AppLogger.Warnf("加载通知渠道失败：%v", err)
	}
}

// GetFileListPageSize 获取 115 文件列表每页查询数量。
// 如果配置不存在或不在范围内（100-1150），返回默认值 1150。
func GetFileListPageSize() int {
	return GetThreadSettingsSnapshot().GetFileListPageSize()
}

// IsURLValidityCheckEnabled 返回 115 直链缓存有效性检查是否启用。
func IsURLValidityCheckEnabled() bool {
	return GetThreadSettingsSnapshot().URLValidityCheckEnabled == 1
}

// URLValidityCheckTimeout 返回 115 直链缓存有效性检查总超时。
func URLValidityCheckTimeout() time.Duration {
	timeoutSeconds := models.DefaultURLValidityCheckTimeoutSeconds
	current := GetThreadSettingsSnapshot()
	if current.URLValidityCheckTimeoutSeconds >= 1 {
		timeoutSeconds = min(current.URLValidityCheckTimeoutSeconds, models.MaxURLValidityCheckTimeoutSeconds)
	}
	return time.Duration(timeoutSeconds) * time.Second
}

// settingsSnapshot 只发布已提交字段，刮削及关联代理使用同一次快照。
type settingsSnapshot struct {
	Scrape          models.ScrapeSettings
	Threads         models.SettingThreadAndRapidWait
	HTTPProxy       string
	GitHubMirrorURL string
	SettingsID      uint
}

var committedSettings atomic.Pointer[settingsSnapshot]

// GetScrapeSettingsSnapshot 返回本次操作拥有的完整配置副本。
func GetScrapeSettingsSnapshot() models.ScrapeSettings {
	if snapshot := committedSettings.Load(); snapshot != nil {
		return snapshot.Scrape
	}
	return models.ScrapeSettings{}
}

// GetThreadSettingsSnapshot 返回线程组及传输参数的已提交副本。
func GetThreadSettingsSnapshot() models.SettingThreadAndRapidWait {
	if snapshot := committedSettings.Load(); snapshot != nil {
		return snapshot.Threads
	}
	return models.SettingThreadAndRapidWait{
		SettingThreads: models.SettingThreads{
			UploadThreads: models.DefaultUploadThreads,
		},
		SettingUploadRapidWait: models.SettingUploadRapidWait{
			UploadRapidWaitTimeoutSeconds:     models.DefaultUploadRapidWaitTimeoutSeconds,
			UploadRapidWaitIntervalSeconds:    models.DefaultUploadRapidWaitIntervalSeconds,
			UploadRapidWaitMaxIntervalSeconds: models.DefaultUploadRapidWaitMaxIntervalSeconds,
			UploadRapidWaitMaxAttempts:        models.DefaultUploadRapidWaitMaxAttempts,
		},
		SettingURLValidityCheck: models.SettingURLValidityCheck{
			URLValidityCheckEnabled:        models.DefaultURLValidityCheckEnabled,
			URLValidityCheckTimeoutSeconds: models.DefaultURLValidityCheckTimeoutSeconds,
		},
		BaiduPanApiQPS: models.DefaultBaiduPanApiQPS,
	}
}

// GetHTTPProxy 返回已提交的通用出站代理，不应用刮削代理开关。
func GetHTTPProxy() string {
	return currentSettingsSnapshot().HTTPProxy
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
func publishLoadedSettings(s models.Settings) {
	next := currentSettingsSnapshot()
	next.SettingsID = s.ID
	next.Threads = s.ThreadAndRapidWait()
	next.HTTPProxy = s.HttpProxy
	next.GitHubMirrorURL = s.GithubMirrorURL
	committedSettings.Store(&next)
}

func loadScrapeSettingsLocked() (*models.ScrapeSettings, error) {
	var loaded models.ScrapeSettings
	if err := db.Db.First(&loaded).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		if err := models.InitScrapeSettingWithDB(db.Db, true); err != nil {
			return nil, err
		}
		if err := db.Db.First(&loaded).Error; err != nil {
			return nil, err
		}
	}
	next := currentSettingsSnapshot()
	next.Scrape = loaded
	committedSettings.Store(&next)
	return &loaded, nil
}

// LoadScrapeSettings 加载刮削设置；运行中与保存共用同一写锁顺序。
func LoadScrapeSettings() *models.ScrapeSettings {
	if isSettingsRuntimeStarted() {
		if _, err := submitSettingsCommand(context.Background(), settingsCommand{kind: settingsReloadScrape}); err != nil {
			helpers.AppLogger.Errorf("加载刮削设置失败：%v", err)
			return nil
		}
		loaded := GetScrapeSettingsSnapshot()
		return &loaded
	}
	var loaded *models.ScrapeSettings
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
	models.SettingThreads
	UploadConcurrency                 *int
	BaiduPanApiQPS                    *int
	UploadRapidWaitEnabled            *int
	UploadRapidWaitTimeoutSeconds     *int
	UploadRapidWaitIntervalSeconds    *int
	UploadRapidWaitMaxIntervalSeconds *int
	UploadRapidWaitMaxAttempts        *int
	UploadRapidWaitMinSize            *int64
	UploadRapidWaitForceSize          *int64
	UploadRapidWaitSkipUpload         *int
	URLValidityCheckEnabled           *int
	URLValidityCheckTimeoutSeconds    *int
}

// Merge 在同一写入拥有者内保留当前已提交的可选字段。
func (update ThreadSettingsUpdate) Merge(current models.SettingThreadAndRapidWait) models.SettingThreadAndRapidWait {
	uploadThreads := current.UploadThreads
	current.SettingThreads = update.SettingThreads
	if update.UploadConcurrency != nil {
		current.UploadThreads = *update.UploadConcurrency
	} else {
		current.UploadThreads = uploadThreads
		if current.UploadThreads < 1 || current.UploadThreads > models.MaxUploadThreads {
			current.UploadThreads = models.DefaultUploadThreads
		}
	}
	if update.BaiduPanApiQPS != nil {
		current.BaiduPanApiQPS = *update.BaiduPanApiQPS
	} else if current.BaiduPanApiQPS <= 0 {
		current.BaiduPanApiQPS = models.DefaultBaiduPanApiQPS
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
	if update.UploadRapidWaitMaxIntervalSeconds != nil {
		current.UploadRapidWaitMaxIntervalSeconds = *update.UploadRapidWaitMaxIntervalSeconds
	}
	if update.UploadRapidWaitMaxAttempts != nil {
		current.UploadRapidWaitMaxAttempts = *update.UploadRapidWaitMaxAttempts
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
	scrape  models.ScrapeSettings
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

var (
	settingsRuntimeMu     sync.Mutex
	activeSettingsRuntime *settingsRuntime
)

type threadSettingsApplyHook struct {
	apply func(models.SettingThreadAndRapidWait) error
}

var threadSettingsApply atomic.Pointer[threadSettingsApplyHook]

// SetThreadSettingsApplyHook 接入组合层的 115 请求额度应用，不引入反向依赖。
func SetThreadSettingsApplyHook(apply func(models.SettingThreadAndRapidWait) error) {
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
func SaveTmdbSettings(ctx context.Context, s models.ScrapeSettings) error {
	_, err := submitSettingsCommand(ctx, settingsCommand{kind: settingsSaveTMDB, scrape: s})
	return err
}

// SaveAISettings 提交 AI 页面字段，失败不改变有效设置。
func SaveAISettings(ctx context.Context, s models.ScrapeSettings) error {
	_, err := submitSettingsCommand(ctx, settingsCommand{kind: settingsSaveAI, scrape: s})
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
			timeout := s.AiTimeoutSeconds
			if timeout == 0 {
				timeout = ai.DefaultTimeoutSeconds
			}
			if timeout < ai.MinTimeoutSeconds || timeout > ai.MaxTimeoutSeconds {
				result = settingsCommandResult{err: fmt.Errorf("AI 超时时间必须在 %d 到 %d 秒之间", ai.MinTimeoutSeconds, ai.MaxTimeoutSeconds)}
				return result.err
			}
			if s.EnableAi != "" {
				switch s.EnableAi {
				case models.AiActionOff, models.AiActionAssist, models.AiActionEnforce:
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
			next.Scrape.AiTimeoutSeconds = timeout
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
				next.HTTPProxy = ResolveHTTPProxy(*command.network.OutboundProxyURL, next.HTTPProxy, command.network.PreserveCredentials)
				update["outbound_proxy_url"] = next.HTTPProxy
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
			model = &models.Settings{BaseModel: models.BaseModel{ID: next.SettingsID}}
		case settingsSaveThreads:
			next.Threads = command.threads.Merge(next.Threads)
			if err := models.ValidateRapidWaitIntervalBounds(
				next.Threads.UploadRapidWaitIntervalSeconds,
				next.Threads.UploadRapidWaitMaxIntervalSeconds,
			); err != nil {
				result = settingsCommandResult{err: err}
				return result.err
			}
			update = next.Threads.ToMap()
			model = &models.Settings{BaseModel: models.BaseModel{ID: next.SettingsID}}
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
				SettingsGlobal.HttpProxy = next.HTTPProxy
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
			github.UpdateNetworkConfig(next.HTTPProxy, next.GitHubMirrorURL)
		case settingsSaveThreads:
			models.UpdateGlobalDownloadQueueConcurrency(next.Threads.DownloadThreads)
			models.UpdateGlobalUploadQueueConcurrency(next.Threads.UploadThreads)
			openlist.SetRateLimitConfig(next.Threads.OpenlistQPS, next.Threads.OpenlistRetry, next.Threads.OpenlistRetryDelaySeconds)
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
