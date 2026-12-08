package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	configruntime "qmediasync/internal/config/runtime"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/emby302"
	"qmediasync/internal/proxy/emby302/config"
	embypreload "qmediasync/internal/proxy/emby302/service/emby"
	emby302https "qmediasync/internal/proxy/emby302/util/https"
	"qmediasync/internal/proxy/emby302/web/webport"
	"qmediasync/internal/proxy/playback"
)

func currentEmby302ProxyOptions(stored *models.MediaServerConfig) (imagesOriginal, insecureSkipVerify bool) {
	if stored != nil && strings.TrimSpace(stored.ProxyOptionsJSON) != "" {
		if opts, err := stored.GetProxyOptions(); err == nil {
			return opts.ImagesOriginal, opts.InsecureSkipVerify
		}
	}
	if snap := configruntime.Current(); snap.Generation > 0 {
		return snap.Playback.Emby302ImagesOriginal, snap.Playback.Emby302InsecureSkipVerify
	}
	return helpers.GlobalConfig.Emby302.ImagesOriginal, helpers.GlobalConfig.Emby302.InsecureSkipVerify
}

func (app *App) startEmby302() error {
	stored, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		stored = &models.MediaServerConfig{MediaServerType: models.MediaServerEmby}
	} else if err != nil {
		return err
	}
	options, err := app.emby302OptionsWith(stored)
	if err != nil {
		return err
	}
	app.embyProxy = emby302.NewService(options)
	return app.applyEmby302(context.Background(), stored)
}

func (app *App) emby302Options() (emby302.Options, error) {
	return app.emby302OptionsWith(nil)
}

func (app *App) emby302OptionsWith(stored *models.MediaServerConfig) (emby302.Options, error) {
	data, err := fs.ReadFile(build.Resources, "assets/emby302.yaml")
	if err != nil {
		return emby302.Options{}, fmt.Errorf("读取 Emby 302 内嵌配置失败：%w", err)
	}
	if err := config.ReadFromFile(data); err != nil {
		return emby302.Options{}, err
	}
	imagesOriginal, insecureSkipVerify := currentEmby302ProxyOptions(stored)
	proxyOpts := models.DefaultEmbyProxyOptions()
	proxyOpts.ImagesOriginal = imagesOriginal
	proxyOpts.InsecureSkipVerify = insecureSkipVerify
	if stored != nil && strings.TrimSpace(stored.ProxyOptionsJSON) != "" {
		parsedOpts, parseErr := stored.GetProxyOptions()
		if parseErr != nil {
			return emby302.Options{}, fmt.Errorf("解析 Emby 302 运行参数失败：%w", parseErr)
		}
		proxyOpts = parsedOpts
	}
	config.C.Emby.ImagesOriginal = proxyOpts.ImagesOriginal
	config.C.Emby.ImagesQuality = proxyOpts.ImagesQuality
	config.C.Emby.DownloadStrategy = config.DlStrategy(proxyOpts.DownloadStrategy)
	config.C.Emby.ProxyErrorStrategy = config.PeStrategy(proxyOpts.ProxyErrorStrategy)
	config.C.Emby.ResortRandomItems = proxyOpts.ResortRandomItems
	config.C.Emby.LocalMediaRoot = proxyOpts.LocalMediaRoot
	config.C.Emby.EpisodesUnplayPrior = false
	config.C.Cache.Enable = proxyOpts.CacheEnable
	config.C.Cache.Expired = proxyOpts.CacheExpired
	if err := config.C.Cache.Init(); err != nil {
		return emby302.Options{}, err
	}
	config.C.VideoPreview.Enable = false
	config.C.VideoPreview.Containers = nil
	if err := config.C.VideoPreview.Init(); err != nil {
		return emby302.Options{}, err
	}
	config.BasePath = helpers.ConfigDir
	certFile, keyFile, hasCert := helpers.ResolveTLSCertPair()
	if hasCert {
		config.C.Ssl.Enable = true
		config.C.Ssl.SinglePort = false
		config.C.Ssl.Crt, config.C.Ssl.Key = certFile, keyFile
	}
	options := emby302.Options{
		CertificateFile: certFile, KeyFile: keyFile,
		ClientOptions: emby302https.ClientOptions{InsecureSkipVerify: proxyOpts.InsecureSkipVerify},
		Guard:         newEmby302Guard, RuntimeAcquire: db.AcquireRuntimeRequest,
		DirectLink:            playback.DefaultDirectLinkService,
		TrustedInternalOrigin: app.trustedInternalOrigin,
		Preload: embypreload.PreloadOptions{
			Instance: "emby302", TrustedOrigin: app.isTrustedPreloadOrigin,
			Resolve: app.newEmbyPlaybackPreload, Coordinator: playback.DefaultPreloader,
			Account: app.playbackPreloadAccount, DirectLink: playback.DefaultDirectLinkService,
		},
	}
	if !config.C.Ssl.Enable || !config.C.Ssl.SinglePort {
		options.HTTPAddress = "0.0.0.0:" + webport.HTTP
	}
	if config.C.Ssl.Enable {
		options.HTTPSAddress = "0.0.0.0:" + webport.HTTPS
	}
	return options, nil
}

func buildEmby302Configuration(stored *models.MediaServerConfig) (emby302.Configuration, error) {
	if stored == nil {
		imagesOriginal, insecureSkipVerify := currentEmby302ProxyOptions(nil)
		opts := models.DefaultEmbyProxyOptions()
		opts.ImagesOriginal = imagesOriginal
		opts.InsecureSkipVerify = insecureSkipVerify
		return emby302.Configuration{
			ProxyOptions: opts,
		}, nil
	}
	proxyOpts, err := stored.GetProxyOptions()
	if err != nil {
		return emby302.Configuration{}, fmt.Errorf("解析 Emby 302 运行参数失败：%w", err)
	}
	if strings.TrimSpace(stored.ProxyOptionsJSON) == "" {
		proxyOpts.ImagesOriginal, proxyOpts.InsecureSkipVerify = currentEmby302ProxyOptions(stored)
	}
	customAssets, err := stored.GetCustomAssets()
	if err != nil {
		return emby302.Configuration{}, fmt.Errorf("解析 Emby 302 自定义资源失败：%w", err)
	}
	return emby302.Configuration{
		Enabled:      stored.Enabled,
		URL:          stored.ServerURL,
		APIKey:       stored.APIKey,
		ProxyOptions: proxyOpts,
		CustomAssets: customAssets,
	}, nil
}

func (app *App) applyEmby302(ctx context.Context, stored *models.MediaServerConfig) error {
	if app.embyProxy == nil {
		return fmt.Errorf("Emby 302 模块未初始化")
	}
	cfg, err := buildEmby302Configuration(stored)
	if err != nil {
		return err
	}
	if cfg.ProxyOptions.InsecureSkipVerify && helpers.AppLogger != nil {
		helpers.AppLogger.RequiredWarnf("Emby 302 已开启 insecure_skip_verify，出站 HTTPS 请求将跳过证书校验，存在中间人攻击风险，仅建议在受控内网自签名证书场景临时使用")
	}
	return app.embyProxy.Apply(ctx, cfg)
}

func newEmby302Guard(serverURL, apiKey string, transport http.RoundTripper) gin.HandlerFunc {
	client := embyclientrestgo.NewClientForProduct(serverURL, apiKey, embyclientrestgo.ProductEmby, transport)
	return func(c *gin.Context) {
		if _, err := client.CheckConnection(c.Request.Context()); err != nil {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"message": err.Error()})
		}
	}
}
