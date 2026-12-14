package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"qmediasync/internal/backup"
	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/clients"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/db/database"
	"qmediasync/internal/helpers"
	"qmediasync/internal/logging"
	"qmediasync/internal/medialibrary/emby"
	"qmediasync/internal/mediautil"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
	notificationmanager "qmediasync/internal/notification/manager"
	"qmediasync/internal/proxy/playback"
	"qmediasync/internal/realtime"
	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/scheduler/directoryops"
	"qmediasync/internal/scheduler/taskcontrol"
	"qmediasync/internal/scheduler/telegram"
	"qmediasync/internal/scrape"
	syncstrm "qmediasync/internal/strm/sync"
	directoryupload "qmediasync/internal/strm/upload"
	"qmediasync/internal/transfer"
	"qmediasync/internal/updater"
	"qmediasync/internal/updater/github"
	"qmediasync/internal/web/controllers"
)

var requestStatWriter *RequestStatWriter

func (app *App) StartDatabase() error {
	if err := helpers.GlobalConfig.Db.Validate(); err != nil {
		return err
	}
	// 根据配置启动数据库连接
	if helpers.GlobalConfig.Db.Engine == helpers.DbEngineSqlite {
		// 如果是 SQLite，直接初始化 SQLite 连接
		sqliteFile := filepath.Join(helpers.ConfigDir, helpers.GlobalConfig.Db.SqliteFile)
		helpers.AppLogger.Debugf("SQLite 数据库文件路径：%s", sqliteFile)
		db.Db = db.InitSqlite3(sqliteFile)
		if err := migration.Migrate(); err != nil {
			return err
		}
		if err := models.ResetStaleMediaLibrarySyncRunOnStartup(); err != nil {
			return err
		}
		return nil
	}

	// 初始化数据库配置
	dbConfig := &database.Config{
		Host:         helpers.GlobalConfig.Db.PostgresConfig.Host,
		Port:         helpers.GlobalConfig.Db.PostgresConfig.Port,
		User:         helpers.GlobalConfig.Db.PostgresConfig.User,
		Password:     helpers.GlobalConfig.Db.PostgresConfig.Password,
		DBName:       helpers.GlobalConfig.Db.PostgresConfig.Database,
		SSLMode:      "disable",
		MaxOpenConns: helpers.GlobalConfig.Db.PostgresConfig.MaxOpenConns,
		MaxIdleConns: helpers.GlobalConfig.Db.PostgresConfig.MaxIdleConns,
	}
	if helpers.GlobalConfig.Db.PostgresConfig.SSL {
		dbConfig.SSLMode = "require"
	}
	if err := db.ConnectPostgres(dbConfig); err != nil {
		return err
	}
	if err := migration.Migrate(); err != nil {
		return err
	}
	if err := models.ResetStaleMediaLibrarySyncRunOnStartup(); err != nil {
		return err
	}
	return nil
}

func configureInitialAdminSetup() error {
	hasUser, err := models.HasAnyUser()
	if err != nil {
		return err
	}
	token, err := controllers.ConfigureInitialSetup(!hasUser)
	if err != nil {
		return err
	}
	if token != "" {
		helpers.AppLogger.RequiredWarnf(
			"检测到系统尚未创建管理员，请使用以下初始化码完成首次管理员创建：%s",
			token,
		)
		helpers.AppLogger.RequiredWarnf("初始化码只会在本次启动日志中显示，创建管理员成功后立即失效")
	}
	return nil
}

func initTimeZone() {
	cstZone := time.FixedZone("CST", 8*3600)
	time.Local = cstZone
}

// registerCrossLayerHooks 在启动早期统一注册跨层领域回调，保持 models 包零反向依赖。
func registerCrossLayerHooks() {
	mediautil.SetLoggerProvider(func() *logging.QLogger { return helpers.AppLogger })
	configsettings.RegisterModelHooks()
	models.RegisterNotificationHooks(models.NotificationHooks{
		Enqueue: func(notif *models.Notification) {
			if manager := notificationmanager.GlobalEnhancedNotificationManager; manager != nil {
				manager.EnqueueNotification(notif)
			}
		},
		Send: func(ctx context.Context, notif *models.Notification) error {
			if manager := notificationmanager.GlobalEnhancedNotificationManager; manager != nil {
				return manager.SendNotification(ctx, notif)
			}
			return nil
		},
	})
	emby.RegisterOrchestrationHooks()
	transfer.RegisterHooks()
	scrape.RegisterHooks()
	models.SetOnAccountSourceChangedHook(playback.InvalidateAccountSourceCache)
	models.SetDirectoryUploadPureUploadCleanupHook(directoryupload.CleanupSourceAfterPureUploadSuccess)
	models.SetStrmGenerationEnqueueHook(syncstrm.NotifyStrmGenerationQueue)
	models.SetOnDownloadTaskStatusChangedHook(emby.HandleDownloadTaskStatusChanged)
	v115open.SetTokenInvalidCallback(clients.HandleV115TokenInvalid)
	openlist.SetTokenSaveCallback(clients.HandleOpenListTokenSaveSync)
	synccron.SetBackupCronCallback(func() {
		backup.Backup(models.BackupTypeAuto, "定时备份")
	})
	if updater.DefaultService != nil {
		updater.DefaultService.SetAutoCheckEnabledProvider(func() bool {
			return configsettings.GetUpdateSettingsState().AutoCheckUpdate
		})
		updater.DefaultService.SetOnStatusChanged(func(summary updater.UpdateStatusSummary) {
			realtime.TryBroadcastEvent(realtime.EventUpdateStatusChanged, summary)
		})
	}
	synccron.SetUpdateCronCallback(func(ctx context.Context) {
		if updater.DefaultService == nil {
			return
		}
		updater.DefaultService.RunScheduledCheckAndAutoUpdate(
			ctx,
			func() (bool, bool) {
				state := configsettings.GetUpdateSettingsState()
				return state.AutoCheckUpdate, state.AutoUpdate
			},
			isSystemBusyForAutoUpdate,
		)
	})
	syncstrm.SetStrmSyncCompleteCallback(func(scrapePathIDs []uint) {
		for _, scrapePathID := range scrapePathIDs {
			scrapePath := models.GetScrapePathByID(scrapePathID)
			if scrapePath == nil {
				helpers.AppLogger.Errorf("获取刮削目录失败：%v", scrapePathID)
				continue
			}
			if err := taskcontrol.EnqueueScrape(scrapePath, nil); err != nil {
				helpers.AppLogger.Errorf("添加刮削任务失败：%v", err)
			} else {
				helpers.AppLogger.Infof("已创建刮削任务并加入队列，刮削目录 ID：%d", scrapePathID)
			}
		}
	})
}

func initOthers() error {
	registerCrossLayerHooks()
	configsettings.LoadSettings() // 从数据库加载设置并发布 configruntime 快照
	snap := configruntime.Current()
	db.InitCache()
	httpProxy := snap.Advanced.OutboundProxyURL
	if httpProxy == "" {
		httpProxy = configsettings.GetHTTPProxy()
	}
	github.SetWarnPrintf(func(format string, args ...any) {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf(format, args...)
		}
	})
	// 初始化 GitHub 访问管理器（115 / 百度网盘 / OpenList 始终直连，不绑定出站代理）
	github.InitManagerWithMirror(httpProxy, snap.Advanced.GitHubMirrorURL)
	baidupan.SetAPIRateLimit(snap.Transfer.BaiduPanAPIQPS)
	threadSettings := configsettings.GetThreadSettingsSnapshot()
	helpers.AppLogger.Debugf("已加载配置，准备初始化 115 请求队列，线程数：%d", threadSettings.FileDetailThreads)
	qps := threadSettings.FileDetailThreads
	if qps <= 0 {
		qps = 2
	}
	v115open.SetGlobalExecutorConfig(qps, qps*60, qps*3600)
	openlist.SetRateLimitConfig(threadSettings.OpenlistQPS, threadSettings.OpenlistRetry, threadSettings.OpenlistRetryDelaySeconds)
	configsettings.LoadScrapeSettings()
	transfer.InitDownloadQueue()
	transfer.InitUploadQueue()
	if err := recoverTransferQueues(); err != nil {
		return err
	}
	configsettings.SetThreadSettingsApplyHook(func(settings models.SettingThreadAndRapidWait) error {
		qps := settings.FileDetailThreads
		if qps <= 0 {
			qps = 2
		}
		v115open.SetGlobalExecutorConfig(qps, qps*60, qps*3600)
		return nil
	})
	if err := configsettings.StartSettingsRuntime(); err != nil {
		return err
	}
	configsettings.StartMediaLibrarySettingsRuntime()
	tasks := taskcontrol.New(func(ctx context.Context, n *notification.Notification) error {
		return notificationmanager.GlobalEnhancedNotificationManager.SendNotification(ctx, n)
	})
	telegramRuntime := telegram.NewRuntime(tasks)
	factory := telegramRuntime.Factory()
	factory.Stop = func(ctx context.Context) error { return errors.Join(telegramRuntime.Stop(ctx), tasks.Stop(ctx)) }
	notificationmanager.GlobalEnhancedNotificationManager = notificationmanager.NewEnhancedNotificationManager(db.Db, configsettings.GetHTTPProxy, factory)
	configsettings.InitNotificationManager()
	models.FailAllRunningSyncTasks() // 将所有运行中的同步任务设置为失败状态
	ledgerCtx, cancelLedger := context.WithTimeout(context.Background(), 10*time.Second)
	if err := syncstrm.InitSyncBackgroundService(ledgerCtx); err != nil {
		helpers.AppLogger.Errorf("标记上次未结束的 STRM 同步文件记录更新任务失败：%v", err)
	}
	cancelLedger()

	// 设置 115 请求队列的非阻塞统计写入回调。
	requestStatWriter = NewRequestStatWriter()
	v115open.SetGlobalExecutorStatSaver(requestStatWriter.Enqueue)

	// 启动同步任务队列管理器
	synccron.InitNewSyncQueueManager()
	emby.InitRefreshCoordinator()
	syncstrm.InitStrmGenerationWorker()
	directoryupload.InitDirectoryUploadService()
	// 初始化实时事件中心
	realtime.GlobalEventHub = realtime.NewEventHub()
	realtime.GlobalSyncTaskHub = realtime.NewSyncTaskHub()
	synccron.InitCron()     // 初始化定时任务（包含备份定时任务）
	synccron.InitSyncCron() // 初始化同步目录的定时任务
	if err := synccron.InitScrapeCronWithError(); err != nil {
		return fmt.Errorf("初始化刮削定时任务失败：%w", err)
	}
	synccron.InitTokenCron()              // 初始化定时刷新 115 的访问凭证
	synccron.TriggerInitialOAuthRefresh() // 启动后异步执行首轮访问凭证刷新，不阻塞服务监听与退出信号
	// 初始化备份服务
	models.InitBackupService()
	// 将所有刮削中和整理中的记录改为未执行
	models.ResetScrapePathStatus()
	// 将所有刮削中改为待刮削
	models.UpdateScrapeMediaStatus(models.ScrapeMediaStatusScraping, models.ScrapeMediaStatusScanned, 0)
	// 将所有整理中的记录改为待整理
	models.UpdateScrapeMediaStatus(models.ScrapeMediaStatusRenaming, models.ScrapeMediaStatusScraped, 0)
	if err := directoryops.Default.StartDefault(db.Db); err != nil {
		return fmt.Errorf("恢复目录操作失败：%w", err)
	}
	return nil
}

// firstNonEmpty 返回参数中第一个非空字符串，用于按优先级取环境变量/默认值。
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func loadBootEnvFromResolvedFile() {
	// 优先加载 ConfigDir/.env，缺失时回退 RootDir/config/.env；不阻塞启动流程。
	if err := helpers.LoadEnvFromFile(helpers.ResolveConfigFilePath(".env")); err != nil {
		log.Printf("加载环境变量配置文件失败：%v", err)
	}
	// 取值优先级：环境变量（.env 已经过上面的 LoadEnvFromFile 覆盖真实 env） > 编译期 ldflags 注入值。
	helpers.DEFAULT_SC_API_KEY = firstNonEmpty(os.Getenv("SC_API_KEY"), build.SCAPIKey)
	helpers.DEFAULT_TMDB_API_KEY = firstNonEmpty(os.Getenv("TMDB_API_KEY"), build.TMDBAPIKey)
	helpers.DEFAULT_TMDB_ACCESS_TOKEN = firstNonEmpty(os.Getenv("TMDB_ACCESS_TOKEN"), build.TMDBAccessToken)
	// 默认密钥基线只在启动读取，网页配置由任务快照按优先级解析。
	helpers.DEFAULT_FANART_API_KEY = firstNonEmpty(os.Getenv("FANART_API_KEY"), build.FanartAPIKey)
	helpers.OAuthRelayEncryptionKey = firstNonEmpty(os.Getenv("OAUTH_RELAY_ENCRYPTION_KEY"), build.OAuthRelayEncryptionKey)
	helpers.AuthServer = firstNonEmpty(strings.TrimSpace(os.Getenv("AUTH_SERVER")), helpers.DefaultAuthServer)
	helpers.NewAuthServer = firstNonEmpty(strings.TrimSpace(os.Getenv("NEW_AUTH_SERVER")), helpers.DefaultNewAuthServer)
	helpers.BaiduPanAppID = firstNonEmpty(strings.TrimSpace(os.Getenv("BAIDUPAN_APP_ID")), helpers.DefaultBaiduPanAppID)
}

func initEnv() bool {
	log.Printf("当前版本号：%s，发布日期：%s\n", build.Version, build.PublishDate)
	// 将版本写入 helper
	helpers.Version = build.Version
	helpers.ReleaseDate = build.PublishDate
	initTimeZone() // 设置东 8 区
	// getDataAndConfigDir 仅读取进程环境中的系统目录变量，必须先于 .env 加载以确定最终 ConfigDir。
	if err := getDataAndConfigDir(); err != nil {
		log.Printf("初始化配置目录失败：%v", err)
		return false
	}
	loadBootEnvFromResolvedFile()
	log.Printf("当前工作目录：%s\n", helpers.RootDir)
	log.Printf("当前配置文件目录：%s\n", helpers.ConfigDir)
	if err := checkLegacyDatabaseState(); err != nil {
		log.Printf("数据库状态不支持：%v", err)
		return false
	}
	if err := backup.CleanupTemporaryFiles(helpers.ConfigDir); err != nil {
		log.Printf("清理备份临时文件失败，保留未清理项：%v", err)
	}
	ipv4, _ := helpers.GetLocalIP()
	log.Printf("本机 IPv4 地址：%s\n", ipv4)
	// 检查配置文件是否存在
	helpers.IsFirstRun = !helpers.HasConfigFile()
	// 如果不存在，启动一个简易 Web 服务来配置数据库连接信息
	if helpers.IsFirstRun {
		log.Printf("配置文件不存在，启动简单配置服务：%s", helpers.ConfigFilePath())
		StartConfigWebServer()
		return false
	}
	configPath := helpers.ExistingConfigFilePath()
	log.Printf("配置文件存在，加载配置文件：%s", configPath)
	// 如果存在，则加载配置文件，进行其他的初始化工作
	err := helpers.InitConfig()
	if err != nil {
		log.Printf("初始化配置文件失败：%v", err)
		return false
	}
	if err := helpers.InitEncryptionKey(); err != nil {
		log.Printf("初始化本机加密密钥失败：%v\n", err)
		return false
	}
	initLogger()
	// 创建 App
	newApp()
	helpers.AppLogger.Infof("当前版本号：%s，发布日期：%s", build.Version, build.PublishDate)

	if err := QMSApp.StartDatabase(); err != nil {
		helpers.AppLogger.Errorf("数据库启动失败：%v", err)
		return false
	}
	// 数据库初始化或升级提交后再持久化自动生成的 JWT 密钥，避免迁移失败前提前覆写旧配置。
	if err := helpers.EnsureJWTSecret(); err != nil {
		helpers.AppLogger.Errorf("保存自动生成的 JWT 密钥失败：%v", err)
		return false
	}
	// 后台任务和 Cron 启动前归并旧进程的备份状态，避免误改本次运行的任务。
	if err := models.ReconcileInterruptedBackups(); err != nil {
		helpers.AppLogger.Errorf("更新上次未结束的备份状态失败：%v", err)
		return false
	}

	if err := configureInitialAdminSetup(); err != nil {
		helpers.AppLogger.Errorf("初始化管理员创建状态失败：%v", err)
		return false
	}

	if err := initOthers(); err != nil {
		helpers.AppLogger.Errorf("初始化后台服务失败：%v", err)
		QMSApp.Stop()
		return false
	}
	// 托盘和 HTTP 启动前完成恢复，失败时清理已启动的队列并交给主流程退出。
	if err := emby.StartWebhookWorker(); err != nil {
		helpers.AppLogger.Errorf("启动媒体通知后台处理失败：%v", err)
		QMSApp.Stop()
		return false
	}
	// 恢复完成后才开放外部控制，避免启动命令被遗留状态重置覆盖。
	notificationmanager.GlobalEnhancedNotificationManager.StartAll()
	helpers.LogRuntime.Start(context.Background())
	return true
}

func isSystemBusyForAutoUpdate() (bool, string) {
	if db.IsMaintenance(db.Db) {
		return true, "数据库正在维护"
	}
	if backup.IsRunning() {
		return true, "备份或恢复任务运行中"
	}
	strmRun, strmWait := synccron.CountQueueTasksByType(synccron.SyncTaskTypeStrm)
	if strmRun+strmWait > 0 {
		return true, "STRM 同步队列存在活跃任务"
	}
	scrapeRun, scrapeWait := synccron.CountQueueTasksByType(synccron.SyncTaskTypeScrape)
	if scrapeRun+scrapeWait > 0 {
		return true, "刮削整理队列存在活跃任务"
	}
	if emby.IsMediaLibrarySyncRunning(models.MediaServerEmby) || emby.IsMediaLibrarySyncRunning(models.MediaServerJellyfin) {
		return true, "媒体库同步正在运行"
	}
	if db.Db == nil {
		return true, "数据库连接未就绪"
	}
	var count int64
	if err := db.Db.Model(&models.DbUploadTask{}).
		Where("status IN ?", []models.UploadStatus{
			models.UploadStatusPending,
			models.UploadStatusUploading,
			models.UploadStatusRemoteCompletedPendingFinalize,
			models.UploadStatusRemoteCompletedFinalizing,
		}).
		Limit(1).
		Count(&count).Error; err != nil {
		return true, "上传队列状态查询失败"
	}
	if count > 0 {
		return true, "存在进行中的上传任务"
	}
	if err := db.Db.Model(&models.DbDownloadTask{}).
		Where("status IN ?", []models.DownloadStatus{
			models.DownloadStatusPending,
			models.DownloadStatusDownloading,
		}).
		Limit(1).
		Count(&count).Error; err != nil {
		return true, "下载队列状态查询失败"
	}
	if count > 0 {
		return true, "存在进行中的下载任务"
	}
	if err := db.Db.Model(&models.StrmGenerationTask{}).
		Where("status IN ?", []models.StrmGenerationStatus{
			models.StrmGenerationStatusPending,
			models.StrmGenerationStatusRunning,
			models.StrmGenerationStatusFinalizing,
			models.StrmGenerationStatusWaitingChildren,
		}).
		Limit(1).
		Count(&count).Error; err != nil {
		return true, "STRM 生成任务状态查询失败"
	}
	if count > 0 {
		return true, "存在进行中的 STRM 生成任务"
	}
	if err := db.Db.Model(&models.DirectoryOperation{}).
		Where("status IN ?", []string{"pending", "running"}).
		Limit(1).
		Count(&count).Error; err != nil {
		return true, "目录操作状态查询失败"
	}
	if count > 0 {
		return true, "存在进行中的目录操作"
	}
	return false, ""
}

func recoverTransferQueues() error {
	if err := models.UpdateDownloadingToPending(); err != nil {
		return fmt.Errorf("恢复下载任务失败：%w", err)
	}
	if err := models.UpdateUploadingToPending(); err != nil {
		return fmt.Errorf("恢复上传任务失败：%w", err)
	}
	transfer.DefaultDownloadQueue.Start()
	transfer.DefaultUploadQueue.Start()
	return nil
}
