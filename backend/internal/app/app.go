package app

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	v115open "qmediasync/internal/cloud/v115/openapi"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	logstream "qmediasync/internal/logging/stream"
	"qmediasync/internal/medialibrary/emby"
	notificationmanager "qmediasync/internal/notification/manager"
	"qmediasync/internal/proxy/emby302"
	fnosproxy "qmediasync/internal/proxy/fnos"
	proxyhttp "qmediasync/internal/proxy/http"
	"qmediasync/internal/proxy/playback"
	"qmediasync/internal/realtime"
	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/scheduler/directoryops"
	syncstrm "qmediasync/internal/strm/sync"
	directoryupload "qmediasync/internal/strm/upload"
	"qmediasync/internal/transfer"
	"qmediasync/internal/updater"
	"qmediasync/internal/web/controllers"
)

var QMSApp *App

type App struct {
	isRelease       bool
	serverMu        sync.Mutex
	httpServer      *http.Server
	httpsServer     *http.Server
	fnosProxy       *fnosproxy.Service
	embyProxy       *emby302.Service
	version         string
	publishDate     string
	preloadCancel   context.CancelFunc
	updaterCancel   context.CancelFunc
	preloadOrigins  atomic.Pointer[trustedPreloadOrigins]
	internalOrigins atomic.Pointer[map[string][]string]
	stopEmbyPreload func()
}

func (app *App) initUpdaterLifecycle() {
	if app == nil {
		return
	}
	updateCtx, updateCancel := context.WithCancel(context.Background())
	app.serverMu.Lock()
	oldCancel := app.updaterCancel
	app.updaterCancel = updateCancel
	app.serverMu.Unlock()
	if oldCancel != nil {
		oldCancel()
	}
	if updater.DefaultService != nil {
		updater.DefaultService.SetBaseContext(updateCtx)
	}
}

func (app *App) Start() {
	app.initUpdaterLifecycle()
	if err := emby.StartMediaLibraryNotifications(); err != nil {
		helpers.AppLogger.Warnf("媒体库通知未能启动：%v", err)
	}
	app.startPlaybackPreloading(context.Background())
	// 启动外网 302 服务
	if err := app.startEmby302(); err != nil {
		helpers.AppLogger.Warnf("Emby 302 未能完全应用：%v", err)
	}
	if helpers.IsRelease {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	_ = r.SetTrustedProxies(nil)
	r.Use(controllers.Cors())
	setRouter(r, controllers.NewMediaLibraryConfigController(app.applyEmby302))
	app.startFnosProxy(r)
	app.StartHttpServer(r)
	app.StartHttpsServer(r)
	if runtime.GOOS == "windows" {
		// 监听 Ctrl+C 信号
		go func() {
			quit := make(chan os.Signal, 1)
			signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
			<-quit
			log.Println("收到 Ctrl+C 信号")
			helpers.StopApp()
		}()
		<-helpers.ExitChan
		log.Println("收到停止信号")
		app.Stop()
		close(helpers.ExitChan)
		log.Println("应用程序正常退出")
		return
	} else {
		quit := make(chan os.Signal, 1)
		signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
		<-quit
		log.Println("收到停止信号")
		// 停止应用
		app.Stop()
		log.Println("应用程序正常退出")
	}
}

func (app *App) Stop() {
	drained := true
	// 先停止后台取链，再关闭代理、播放管理器及共享连接池。
	app.stopPlaybackPreloading()
	realtime.GlobalLifecycle.Shutdown()
	if app.fnosProxy != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := app.fnosProxy.Stop(ctx); err != nil {
			drained = false
			helpers.AppLogger.Warnf("停止飞牛影视反代失败：%v", err)
		}
		cancel()
	}
	if err := app.shutdownHTTPServers(); err != nil {
		drained = false
	}
	if logstream.GlobalManager != nil {
		logstream.GlobalManager.Close()
	}
	app.serverMu.Lock()
	updaterCancel := app.updaterCancel
	app.updaterCancel = nil
	app.serverMu.Unlock()
	if updaterCancel != nil {
		updaterCancel()
	}
	if updater.DefaultService != nil {
		updaterCtx, cancelUpdater := context.WithTimeout(context.Background(), 10*time.Second)
		if err := updater.DefaultService.WaitContext(updaterCtx); err != nil {
			drained = false
			if helpers.AppLogger != nil {
				helpers.AppLogger.Warnf("在线更新任务尚未退出：%v", err)
			}
		}
		cancelUpdater()
	}
	if notificationmanager.GlobalEnhancedNotificationManager != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := notificationmanager.GlobalEnhancedNotificationManager.StopControlContext(ctx); err != nil {
			drained = false
			helpers.AppLogger.Warnf("Telegram 控制后台尚未退出：%v", err)
		}
		cancel()
	}
	directoryCtx, cancelDirectory := context.WithTimeout(context.Background(), 30*time.Second)
	if err := directoryops.Default.Stop(directoryCtx); err != nil {
		drained = false
		helpers.AppLogger.Warnf("等待目录操作退出失败：%v", err)
	}
	cancelDirectory()
	settingsCtx, cancelSettings := context.WithTimeout(context.Background(), 10*time.Second)
	settingsErr := configsettings.StopSettingsRuntime(settingsCtx)
	mediaSettingsErr := configsettings.StopMediaLibrarySettingsRuntime(settingsCtx)
	cancelSettings()
	if settingsErr != nil || mediaSettingsErr != nil {
		drained = false
		helpers.AppLogger.Warnf("设置保存尚未结束：settings=%v media=%v", settingsErr, mediaSettingsErr)
	}
	if app.embyProxy != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := app.embyProxy.Stop(ctx); err != nil {
			drained = false
			helpers.AppLogger.Warnf("等待 Emby 302 退出失败：%v", err)
		}
		cancel()
	}
	notificationCtx, cancelNotifications := context.WithTimeout(context.Background(), 10*time.Second)
	if err := emby.StopMediaLibraryNotifications(notificationCtx); err != nil {
		drained = false
		helpers.AppLogger.Warnf("等待媒体库通知发送结束失败：%v", err)
	}
	cancelNotifications()
	webhookCtx, cancelWebhook := context.WithTimeout(context.Background(), 10*time.Second)
	if err := emby.ShutdownWebhookWorker(webhookCtx); err != nil {
		drained = false
		helpers.AppLogger.Warnf("等待媒体库通知后台处理结束失败：%v", err)
	}
	cancelWebhook()
	embyTaskCtx, cancelEmbyTasks := context.WithTimeout(context.Background(), 10*time.Second)
	var embyTaskMu sync.Mutex
	var embyTaskErrs []error
	var embyTaskWG sync.WaitGroup
	for _, stopFn := range []func(context.Context) error{
		emby.ShutdownManualMediaLibrarySync,
		emby.ShutdownParseMediaLibraryInfo,
	} {
		embyTaskWG.Go(func() {
			if err := stopFn(embyTaskCtx); err != nil {
				embyTaskMu.Lock()
				embyTaskErrs = append(embyTaskErrs, err)
				embyTaskMu.Unlock()
			}
		})
	}
	embyTaskWG.Wait()
	cancelEmbyTasks()
	if len(embyTaskErrs) > 0 {
		drained = false
		helpers.AppLogger.Warnf("等待媒体库手动任务退出失败：%v", errors.Join(embyTaskErrs...))
	}
	emby.StopRefreshCoordinator()
	// 关闭同步任务执行队列
	if queue := synccron.GlobalNewSyncQueueManager; queue != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := queue.StopAllContext(ctx); err != nil {
			drained = false
			helpers.AppLogger.Warnf("同步任务队列尚未退出：%v", err)
		}
		cancel()
	}
	// 已交接账本使用独立生命周期；在日志关闭前有界取消和保存已知退出结果。
	ledgerCtx, cancelLedger := context.WithTimeout(context.Background(), 10*time.Second)
	if err := syncstrm.StopSyncBackgroundService(ledgerCtx); err != nil {
		drained = false
		helpers.AppLogger.Warnf("等待 STRM 同步文件记录更新结束失败：%v", err)
	}
	cancelLedger()
	// 关闭上传下载队列
	transferCtx, cancelTransfers := context.WithTimeout(context.Background(), 10*time.Second)
	if transfer.DefaultDownloadQueue != nil {
		if err := transfer.DefaultDownloadQueue.Shutdown(transferCtx); err != nil {
			drained = false
			helpers.AppLogger.Warnf("下载队列尚未退出：%v", err)
		}
	}
	if transfer.DefaultUploadQueue != nil {
		if err := transfer.DefaultUploadQueue.Shutdown(transferCtx); err != nil {
			drained = false
			helpers.AppLogger.Warnf("上传队列尚未退出：%v", err)
		}
	}
	cancelTransfers()

	if notificationmanager.GlobalEnhancedNotificationManager != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := notificationmanager.GlobalEnhancedNotificationManager.StopAllContext(ctx); err != nil {
			drained = false
			helpers.AppLogger.Warnf("通知后台尚未退出：%v", err)
		}
		cancel()
	}
	// 关闭目录监控上传服务
	directoryupload.StopDirectoryUploadService()
	// 关闭 STRM 生成 worker
	syncstrm.StopStrmGenerationWorker()
	// 先取消并等待 115 多端播放清理，避免每小时清理阻塞 GlobalCron.Stop() 并导致共享资源跳过关闭。
	cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 10*time.Second)
	if err := playback.DefaultManager.Shutdown(cleanupCtx); err != nil {
		drained = false
		helpers.AppLogger.Warnf("等待 115 多端播放清理退出失败：%v", err)
	}
	cancelCleanup()
	// 关闭定时任务（包含备份定时任务）
	cronCtx, cancelCron := context.WithTimeout(context.Background(), 5*time.Second)
	cronStops := []context.Context{synccron.StopScrapeCron(), synccron.StopTokenCron(), synccron.StopGlobalCron()}
	if synccron.SyncCron != nil {
		cronStops = append(cronStops, synccron.SyncCron.Stop())
	}
	for _, stopped := range cronStops {
		select {
		case <-stopped.Done():
		case <-cronCtx.Done():
			drained = false
			helpers.AppLogger.Warnf("定时任务尚未退出：%v", cronCtx.Err())
		}
	}
	// GlobalCron 退出后再停止回滚协程，防止退出前最后一次调度重新拉起回滚任务。
	rollbackStopped := synccron.StopScrapeRollbackCron()
	select {
	case <-rollbackStopped.Done():
	default:
		select {
		case <-rollbackStopped.Done():
		case <-cronCtx.Done():
			drained = false
			helpers.AppLogger.Warnf("刮削回滚定时任务尚未退出：%v", cronCtx.Err())
		}
	}
	cancelCron()
	db.StopKeepAlive()
	if !drained {
		helpers.AppLogger.Warnf("仍有后台工作未退出，保留它们使用的共享连接与日志")
		return
	}
	if err := v115open.ClosePlaybackClient(); err != nil {
		helpers.AppLogger.Warnf("关闭 115 播放客户端失败：%v", err)
	}
	// 停止统计写入 worker，并在关闭数据库前尽量刷完已入队记录。
	if requestStatWriter != nil {
		requestStatWriter.Close()
	}
	if db.Db != nil && db.Db.Config != nil {
		sqlDB, err := db.Db.DB()
		if err != nil {
			helpers.AppLogger.Warnf("获取数据库连接失败：%v", err)
		} else if sqlDB != nil {
			if err := sqlDB.Close(); err != nil {
				helpers.AppLogger.Warnf("关闭数据库连接失败：%v", err)
			}
		}
	}
	helpers.CloseLogger() // 关闭日志
}

// shutdownHTTPServers 停止接收新请求并等待现有 handler 退出。
func (app *App) shutdownHTTPServers() error {
	if app == nil {
		return nil
	}
	app.serverMu.Lock()
	servers := []*http.Server{app.httpServer, app.httpsServer}
	app.serverMu.Unlock()

	var shutdownErr error
	for _, server := range servers {
		if server == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := server.Shutdown(ctx); err != nil {
			shutdownErr = errors.Join(shutdownErr, err)
			log.Println("HTTP Server Shutdown:", err)
		}
		cancel()
	}
	return shutdownErr
}

func newMainHTTPServer(addr string, handler http.Handler, tlsConfig *tls.Config) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    1 << 20,
		TLSConfig:         tlsConfig,
	}
}

func logServerListenError(protocol string, err error) {
	if helpers.AppLogger != nil && helpers.AppLogger.Logger != nil {
		helpers.AppLogger.Errorf("%s 服务监听异常退出：%v", protocol, err)
		return
	}
	log.Printf("%s 服务监听异常退出：%v", protocol, err)
}

func newMainHTTPSServer(addr string, handler http.Handler, certFile, keyFile string, opts ...proxyhttp.CertReloaderOption) (*http.Server, error) {
	reloaderOpts := make([]proxyhttp.CertReloaderOption, 0, len(opts)+1)
	reloaderOpts = append(reloaderOpts, proxyhttp.WithWarnHandler(func(err error) {
		if helpers.AppLogger != nil && helpers.AppLogger.Logger != nil {
			helpers.AppLogger.Warnf("主站 HTTPS 证书热重载失败：%v", err)
			return
		}
		log.Printf("主站 HTTPS 证书热重载失败：%v", err)
	}))
	reloaderOpts = append(reloaderOpts, opts...)
	reloader, err := proxyhttp.NewCertReloader(certFile, keyFile, reloaderOpts...)
	if err != nil {
		return nil, err
	}
	return newMainHTTPServer(addr, handler, reloader.TLSConfig()), nil
}

func (app *App) StartHttpsServer(r *gin.Engine) {
	certFile, keyFile, ok := helpers.ResolveTLSCertPair()
	if !ok {
		return
	}
	// 在 12332 端口上启动 HTTPS 服务
	sslHost := helpers.GlobalConfig.HttpsHost
	if !helpers.IsRelease {
		sslHost = "localhost:12332"
	}
	server, err := newMainHTTPSServer(sslHost, r, certFile, keyFile)
	if err != nil {
		logServerListenError("HTTPS", err)
		return
	}
	app.serverMu.Lock()
	app.httpsServer = server
	app.serverMu.Unlock()

	go func(srv *http.Server) {
		// TLSConfig 已提供动态 GetCertificate 且 Certificates 为 nil，必须传空路径，
		// 避免标准库填充 Certificates 导致无 SNI（纯 IP）客户端绕过热重载。
		weberr := srv.ListenAndServeTLS("", "")
		if weberr != nil && !errors.Is(weberr, http.ErrServerClosed) {
			logServerListenError("HTTPS", weberr)
		}
	}(server)
}

func (app *App) StartHttpServer(r *gin.Engine) {
	host := helpers.GlobalConfig.HttpHost
	// 同时在 12333 端口上启动 HTTP 服务
	server := newMainHTTPServer(host, r, nil)
	app.serverMu.Lock()
	app.httpServer = server
	app.serverMu.Unlock()

	go func(srv *http.Server) {
		weberr := srv.ListenAndServe()
		if weberr != nil && !errors.Is(weberr, http.ErrServerClosed) {
			logServerListenError("HTTP", weberr)
		}
	}(server)
}

func newApp() {
	if QMSApp != nil {
		log.Println("App 已经初始化，不能再次初始化")
		return
	}
	// 初始化 App
	QMSApp = &App{
		isRelease:   helpers.IsRelease,
		version:     build.Version,
		publishDate: build.PublishDate,
	}
}
