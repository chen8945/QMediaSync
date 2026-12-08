package emby

import (
	"context"
	"net/http"
	"net/url"

	"qmediasync/internal/models"
	"qmediasync/internal/proxy/emby302/config"
	"qmediasync/internal/proxy/emby302/web/cache"
	"qmediasync/internal/proxy/playback"
)

// SessionOptions 只保存一条已提交连接需要的依赖。
type SessionOptions struct {
	Origin                string
	Client                *http.Client
	Cache                 *cache.Scope
	Assets                *CustomAssetsStore
	ProxyOptions          *models.EmbyProxyOptions
	Preload               PreloadOptions
	DirectLink            *playback.DirectLinkService
	TrustedInternalOrigin func(*url.URL) ([]string, bool)
	RunAuxiliary          func(func(context.Context)) bool
}

// Session 在一次请求及其辅助工作期间固定连接、运行参数、授权和响应缓存。
type Session struct {
	Origin                string
	Client                *http.Client
	Cache                 *cache.Scope
	RunAuxiliary          func(func(context.Context)) bool
	assets                *CustomAssetsStore
	proxyOptions          *models.EmbyProxyOptions
	preload               *embyPreloader
	directLink            *playback.DirectLinkService
	trustedInternalOrigin func(*url.URL) ([]string, bool)
	validApiKeys          apiKeyCache
}

// NewSession 构造独立上游身份，不探测远端。
func NewSession(options SessionOptions) *Session {
	var proxyOptions *models.EmbyProxyOptions
	if options.ProxyOptions != nil {
		normalized := models.NormalizeEmbyProxyOptions(*options.ProxyOptions)
		proxyOptions = &normalized
	}
	preloadOpts := options.Preload
	if preloadOpts.DirectLink == nil {
		preloadOpts.DirectLink = options.DirectLink
	}
	if preloadOpts.TrustedInternalOrigin == nil {
		preloadOpts.TrustedInternalOrigin = options.TrustedInternalOrigin
	}
	return &Session{
		Origin:                options.Origin,
		Client:                options.Client,
		Cache:                 options.Cache,
		RunAuxiliary:          options.RunAuxiliary,
		assets:                options.Assets,
		proxyOptions:          proxyOptions,
		preload:               newPreloader(preloadOpts, options.Origin, options.Client),
		directLink:            options.DirectLink,
		trustedInternalOrigin: options.TrustedInternalOrigin,
	}
}

func (s *Session) directLinkService() *playback.DirectLinkService {
	if s != nil && s.directLink != nil {
		return s.directLink
	}
	return playback.DefaultDirectLinkService
}

func (s *Session) matchInternalQMSOrigin(target *url.URL) ([]string, bool) {
	if target == nil {
		return nil, false
	}
	if s != nil && s.trustedInternalOrigin != nil {
		return s.trustedInternalOrigin(target)
	}
	if s != nil && s.preload != nil && s.preload.options.TrustedOrigin != nil && s.preload.options.TrustedOrigin(target) {
		prefixes, _ := playback.ConfiguredQMSOriginPrefixes(target)
		return prefixes, true
	}
	return playback.ConfiguredQMSOriginPrefixes(target)
}

// Deactivate 在发布锁内撤销后台准入，实际取消和清理在锁外执行。
func (s *Session) Deactivate() { s.preload.stopped.Store(true) }

// Retire 不取消已进入的业务请求。
func (s *Session) Retire() { s.preload.stop() }

// Close 由模块在请求引用归零后清理本会话响应。
func (s *Session) Close() { s.Retire(); s.Cache.Close() }

func (s *Session) imagesOriginal() bool {
	if s != nil && s.proxyOptions != nil {
		return s.proxyOptions.ImagesOriginal
	}
	return config.C != nil && config.C.Emby != nil && config.C.Emby.ImagesOriginal
}

func (s *Session) imagesQuality() int {
	if s != nil && s.proxyOptions != nil {
		return s.proxyOptions.ImagesQuality
	}
	if config.C != nil && config.C.Emby != nil {
		return config.C.Emby.ImagesQuality
	}
	return models.DefaultEmbyProxyOptions().ImagesQuality
}

func (s *Session) downloadStrategy() config.DlStrategy {
	if s != nil && s.proxyOptions != nil {
		return config.DlStrategy(s.proxyOptions.DownloadStrategy)
	}
	if config.C != nil && config.C.Emby != nil {
		return config.C.Emby.DownloadStrategy
	}
	return config.DlStrategyDirect
}

func (s *Session) proxyErrorStrategy() config.PeStrategy {
	if s != nil && s.proxyOptions != nil {
		return config.PeStrategy(s.proxyOptions.ProxyErrorStrategy)
	}
	if config.C != nil && config.C.Emby != nil {
		return config.C.Emby.ProxyErrorStrategy
	}
	return config.PeStrategyOrigin
}

func (s *Session) resortRandomItems() bool {
	if s != nil && s.proxyOptions != nil {
		return s.proxyOptions.ResortRandomItems
	}
	return config.C != nil && config.C.Emby != nil && config.C.Emby.ResortRandomItems
}

func (s *Session) cacheEnabled() bool {
	if s != nil && s.proxyOptions != nil {
		return s.proxyOptions.CacheEnable
	}
	return config.C != nil && config.C.Cache != nil && config.C.Cache.Enable
}

func (s *Session) isLocalMediaPath(p string) bool {
	if s != nil && s.proxyOptions != nil {
		return config.IsLocalMediaPath(p, s.proxyOptions.LocalMediaRoot)
	}
	if config.C != nil && config.C.Emby != nil {
		return config.C.Emby.IsLocalMediaPath(p)
	}
	return config.IsLocalMediaPath(p, "")
}

func (s *Session) episodesUnplayPrior() bool {
	if s != nil && s.proxyOptions != nil {
		return false
	}
	return config.C != nil && config.C.Emby != nil && config.C.Emby.EpisodesUnplayPrior
}

func (s *Session) videoPreviewEnabled() bool {
	if s != nil && s.proxyOptions != nil {
		return false
	}
	return config.C != nil && config.C.VideoPreview != nil && config.C.VideoPreview.Enable
}
