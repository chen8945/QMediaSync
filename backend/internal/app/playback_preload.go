package app

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/playback"
	"qmediasync/internal/web/controllers"
)

type trustedPreloadOrigins struct {
	baseURL    string
	generation uint64
	origins    map[string][]string
}

var internalOriginsPublishMu sync.Mutex

var directPreloadTransport = newDirectPreloadTransport()

func newDirectPreloadTransport() *http.Transport {
	if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
		cloned := dt.Clone()
		cloned.Proxy = nil
		return cloned
	}
	return &http.Transport{
		Proxy:                 nil,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

func newPlaybackPreload(rawURL, ua string, forceDirect bool) (string, func(context.Context, *playback.PreloadTask) playback.PreloadResult, bool) {
	return controllers.NewPlaybackPreload(controllers.PlaybackPreloadSource{URL: rawURL, UA: ua, ForceDirect: forceDirect})
}

func (app *App) newEmbyPlaybackPreload(rawURL, ua string, forceDirect bool) (string, func(context.Context, *playback.PreloadTask) playback.PreloadResult, bool) {
	origins := app.currentPreloadOrigins()
	if origins == nil {
		return "", nil, false
	}
	var identity string
	var run func(context.Context, *playback.PreloadTask) playback.PreloadResult
	var ok bool
	if qmsPreloadSource(rawURL, origins) {
		normalized, current := app.normalizePreloadSource(rawURL)
		if current != origins {
			return "", nil, false
		}
		identity, run, ok = newPlaybackPreload(normalized, ua, forceDirect)
	} else {
		var transport http.RoundTripper = directPreloadTransport
		if app.embyProxy != nil {
			transport = app.embyProxy.Transport()
		}
		identity, run, ok = playback.NewExternalPreload(rawURL, ua, transport)
	}
	if !ok {
		return "", nil, false
	}
	return identity, func(ctx context.Context, task *playback.PreloadTask) playback.PreloadResult {
		// 来源通知与提交交错时，也不能让撤销前解析的地址启动新作业。
		if app.preloadOrigins.Load() != origins || configsettings.GetPlaybackSettingsSnapshot().Generation != origins.generation {
			return playback.PreloadResult{Outcome: playback.PreloadSkipped}
		}
		return run(ctx, task)
	}, true
}

func (app *App) playbackPreloadAccount(rawURL string) playback.PreloadAccount {
	origins := app.currentPreloadOrigins()
	if origins == nil {
		return playback.PreloadAccount{}
	}
	if qmsPreloadSource(rawURL, origins) {
		normalized, current := app.normalizePreloadSource(rawURL)
		if current != origins {
			return playback.PreloadAccount{}
		}
		return controllers.PlaybackPreloadAccount(normalized)
	}
	return playback.ExternalPreloadAccount(rawURL)
}

func (app *App) currentPreloadOrigins() *trustedPreloadOrigins {
	current := app.preloadOrigins.Load()
	settings := configsettings.GetPlaybackSettingsSnapshot()
	if current == nil || current.origins == nil || !settings.PreloadEnabled || current.generation != settings.Generation || current.baseURL != settings.StrmBaseURL {
		return nil
	}
	return current
}

func qmsPreloadSource(rawURL string, origins *trustedPreloadOrigins) bool {
	target, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	prefixes, known := origins.origins[preloadOriginKey(target)]
	if !known {
		return false
	}
	isEndpoint := func(endpoint string) bool {
		return preloadEndpoint(endpoint) || endpoint == "/115/url" || endpoint == "/115/url/" || endpoint == "/baidupan/url" || endpoint == "/baidupan/url/"
	}
	// 自有端点即使带编码、穿越或重复参数，也必须通过原有严格校验。
	for _, candidate := range []string{target.Path, path.Clean(target.Path)} {
		if isEndpoint(candidate) {
			return true
		}
		for _, prefix := range prefixes {
			if endpoint, matched := strings.CutPrefix(candidate, prefix); matched && isEndpoint(endpoint) {
				return true
			}
		}
	}
	return false
}

func (app *App) normalizePreloadSource(rawURL string) (string, *trustedPreloadOrigins) {
	target, err := url.Parse(rawURL)
	if err != nil || target.Opaque != "" || target.Fragment != "" || target.RawPath != "" ||
		path.Clean(target.Path) != target.Path || strings.ContainsAny(target.Path, "\\\x00") {
		return "", nil
	}
	current := app.preloadOrigins.Load()
	settings := configsettings.GetPlaybackSettingsSnapshot()
	if current == nil || !settings.PreloadEnabled || current.generation != settings.Generation || current.baseURL != settings.StrmBaseURL {
		return "", nil
	}
	prefixes, trusted := current.origins[preloadOriginKey(target)]
	if !trusted {
		return "", nil
	}
	query, err := url.ParseQuery(target.RawQuery)
	if err != nil {
		return "", nil
	}
	for _, values := range query {
		if len(values) != 1 {
			return "", nil
		}
	}
	if !preloadEndpoint(target.Path) {
		endpoint, longest := "", -1
		for _, prefix := range prefixes {
			if candidate, matched := strings.CutPrefix(target.Path, prefix); matched && len(prefix) > longest && preloadEndpoint(candidate) {
				endpoint, longest = candidate, len(prefix)
			}
		}
		if endpoint == "" {
			return "", nil
		}
		target.Path = endpoint
	}
	return target.String(), current
}

func preloadEndpoint(endpoint string) bool {
	return endpoint == "/115/newurl" ||
		strings.HasPrefix(endpoint, "/115/url/") && len(endpoint) > len("/115/url/") ||
		strings.HasPrefix(endpoint, "/baidupan/url/") && len(endpoint) > len("/baidupan/url/")
}

func (app *App) startPlaybackPreloading(ctx context.Context) {
	ctx, app.preloadCancel = context.WithCancel(ctx)
	playback.DefaultPreloader.Start(ctx)
	configsettings.SetPlaybackSettingsChangeHook(func(configsettings.PlaybackSettingsSnapshot) {
		// 通知可能交错，始终以最新一次成功发布的完整设置为准。
		settings := configsettings.GetPlaybackSettingsSnapshot()
		playback.DefaultPreloader.Apply(settings.PreloadEnabled, settings.Generation)
		origins := app.preloadOrigins.Load()
		if origins == nil || origins.generation != settings.Generation || origins.baseURL != settings.StrmBaseURL || (settings.PreloadEnabled && origins.origins == nil) || (!settings.PreloadEnabled && origins.origins != nil) {
			app.refreshPreloadOrigins(ctx)
		}
	})
	models.SetStrmOriginsChangeHook(func() { app.refreshPreloadOrigins(ctx) })
	app.refreshPreloadOrigins(ctx)
	settings := configsettings.GetPlaybackSettingsSnapshot()
	playback.DefaultPreloader.Apply(settings.PreloadEnabled, settings.Generation)
}

func (app *App) stopPlaybackPreloading() {
	configsettings.SetPlaybackSettingsChangeHook(nil)
	models.SetStrmOriginsChangeHook(nil)
	internalOriginsPublishMu.Lock()
	app.preloadOrigins.Store(nil)
	app.internalOrigins.Store(nil)
	internalOriginsPublishMu.Unlock()
	if app.preloadCancel != nil {
		app.preloadCancel()
	}
	if app.stopEmbyPreload != nil {
		app.stopEmbyPreload()
		app.stopEmbyPreload = nil
	}
	playback.DefaultPreloader.Stop()
}

// 来源列表只在配置提交时重建；先关闭旧准入，再用 CAS 防止迟到的查询覆盖新配置。
func (app *App) refreshPreloadOrigins(ctx context.Context) {
	settings := configsettings.GetPlaybackSettingsSnapshot()
	invalid := &trustedPreloadOrigins{baseURL: settings.StrmBaseURL, generation: settings.Generation}
	for {
		previous := app.preloadOrigins.Load()
		if previous != nil && previous.generation > settings.Generation {
			return
		}
		if app.preloadOrigins.CompareAndSwap(previous, invalid) {
			break
		}
	}
	playback.DefaultPreloader.CancelAll()
	if db.Db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var paths []models.SyncPath
	if err := db.Db.WithContext(ctx).Select("strm_base_url").Find(&paths).Error; err != nil {
		if settings.PreloadEnabled && ctx.Err() == nil && helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("暂时无法读取 STRM 来源配置，已跳过 Emby 预加载，播放仍按正常流程处理")
		}
		return
	}
	var uploadRules []models.DirectoryUploadRule
	if db.Db.WithContext(ctx).Migrator().HasTable(&models.DirectoryUploadRule{}) {
		if err := db.Db.WithContext(ctx).Select("strm_base_url").Where("enabled = ?", true).Find(&uploadRules).Error; err != nil {
			if settings.PreloadEnabled && ctx.Err() == nil && helpers.AppLogger != nil {
				helpers.AppLogger.Warnf("暂时无法读取目录监控 STRM 来源配置，已跳过 Emby 预加载，播放仍按正常流程处理")
			}
			return
		}
	}
	origins := make(map[string][]string, len(paths)+len(uploadRules)+1)
	add := func(raw string) {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Opaque != "" || parsed.Fragment != "" || parsed.RawQuery != "" || parsed.RawPath != "" {
			return
		}
		prefix := strings.TrimRight(parsed.Path, "/")
		if prefix != "" && path.Clean(prefix) != prefix || strings.ContainsAny(prefix, "\\\x00") {
			return
		}
		if key := preloadOriginKey(parsed); key != "" {
			if !slices.Contains(origins[key], prefix) {
				origins[key] = append(origins[key], prefix)
			}
		}
	}
	add(settings.StrmBaseURL)
	for _, path := range paths {
		add(path.StrmBaseUrl)
	}
	for i := range uploadRules {
		add(strings.TrimSpace(uploadRules[i].StrmBaseURL))
	}
	if ctx.Err() == nil {
		next := &trustedPreloadOrigins{baseURL: settings.StrmBaseURL, generation: settings.Generation}
		if settings.PreloadEnabled {
			next.origins = origins
		}
		internalOriginsPublishMu.Lock()
		if app.preloadOrigins.CompareAndSwap(invalid, next) {
			app.internalOrigins.Store(&origins)
		}
		internalOriginsPublishMu.Unlock()
	}
}

func (app *App) isTrustedPreloadOrigin(target *url.URL) bool {
	current := app.currentPreloadOrigins()
	if current == nil || target == nil {
		return false
	}
	return qmsPreloadSource(target.String(), current)
}

// trustedInternalOrigin 判断 Emby 302 收到的 STRM URL 是否指向本机 QMediaSync 自有直链来源，
// 独立于预加载开关生效且不在热路径查询数据库，并合并全局 StrmBaseURL 与同步目录自定义子路径前缀。
func (app *App) trustedInternalOrigin(target *url.URL) ([]string, bool) {
	if target == nil {
		return nil, false
	}
	var prefixes []string
	matched := false
	if globalPrefixes, ok := playback.ConfiguredQMSOriginPrefixes(target); ok {
		matched = true
		for _, prefix := range globalPrefixes {
			if prefix != "" && !slices.Contains(prefixes, prefix) {
				prefixes = append(prefixes, prefix)
			}
		}
	}
	key := preloadOriginKey(target)
	if key != "" && app != nil {
		if origins := app.internalOrigins.Load(); origins != nil {
			if configured, ok := (*origins)[key]; ok {
				matched = true
				for _, prefix := range configured {
					if prefix != "" && !slices.Contains(prefixes, prefix) {
						prefixes = append(prefixes, prefix)
					}
				}
			}
		}
	}
	if matched {
		return prefixes, true
	}
	if isConfiguredLoopbackQMSOrigin(target) {
		return nil, true
	}
	return nil, false
}

func isConfiguredLoopbackQMSOrigin(target *url.URL) bool {
	if target == nil || target.User != nil || (target.Scheme != "http" && target.Scheme != "https") {
		return false
	}
	host := strings.ToLower(target.Hostname())
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return false
	}
	targetPort := target.Port()
	if targetPort == "" {
		if target.Scheme == "https" {
			targetPort = "443"
		} else {
			targetPort = "80"
		}
	}
	checkHost := helpers.GlobalConfig.HttpHost
	if target.Scheme == "https" {
		checkHost = helpers.GlobalConfig.HttpsHost
	}
	if strings.TrimSpace(checkHost) == "" {
		return false
	}
	_, configuredPort, err := net.SplitHostPort(checkHost)
	return err == nil && configuredPort != "" && targetPort == configuredPort
}

func preloadOriginKey(target *url.URL) string {
	if target == nil || target.User != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" {
		return ""
	}
	port := target.Port()
	if port == "" {
		port = "80"
		if target.Scheme == "https" {
			port = "443"
		}
	} else {
		port = strings.TrimLeft(port, "0")
		if port == "" {
			port = "0"
		}
	}
	return target.Scheme + "://" + net.JoinHostPort(strings.ToLower(target.Hostname()), port)
}
