package backup

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/directoryops"
	"qmediasync/internal/directoryupload"
	"qmediasync/internal/emby"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/notificationmanager"
	"qmediasync/internal/playback"
	"qmediasync/internal/realtime"
	"qmediasync/internal/synccron"
	"qmediasync/internal/syncstrm"
	"qmediasync/internal/transfer"
)

var pauseTasks = stopAllTasks
var resumeTasks = startAllTasks
var zipDir = helpers.ZipDir
var stopWebhookWorker = emby.StopWebhookWorker
var startWebhookWorker = emby.StartWebhookWorker

// StopBackgroundTasks 停止全部后台调度、队列、通知控制入口、播放预加载与媒体库任务。
// 该方法不会等待 restoreRequests HTTP 请求门禁排空，避免在持有 RestoreMaintenanceMiddleware 租约的 HTTP 处理器内死锁，且可幂等重复调用。
func StopBackgroundTasks(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if playback.DefaultPreloader != nil {
		playback.DefaultPreloader.Stop()
	}
	var controlErr error
	if manager := notificationmanager.GlobalEnhancedNotificationManager; manager != nil {
		controlErr = manager.StopControlContext(ctx)
	}
	tasksErr := stopAllTasks(ctx)
	return errors.Join(controlErr, tasksErr)
}

// 恢复维护期间停止任务入口，门禁始终拒绝旧后台任务的后续 SQL。
func stopAllTasks(ctx context.Context) error {
	// Webhook 收件和后台执行独立于同步 busy 标记，先等待其退出。
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := directoryops.Default.Stop(ctx); err != nil {
		return fmt.Errorf("等待目录操作退出失败：%w", err)
	}
	if err := models.StopSettingsRuntime(ctx); err != nil {
		return fmt.Errorf("等待设置保存结束失败：%w", err)
	}
	if err := models.StopMediaLibrarySettingsRuntime(ctx); err != nil {
		return fmt.Errorf("等待媒体库设置保存结束失败：%w", err)
	}
	if manager := notificationmanager.GlobalEnhancedNotificationManager; manager != nil {
		if err := manager.StopAllContext(ctx); err != nil {
			return fmt.Errorf("等待通知后台退出失败：%w", err)
		}
	}
	if err := stopWebhookWorker(ctx); err != nil {
		return fmt.Errorf("停止媒体服务器 Webhook 后台处理失败：%w", err)
	}
	var embyTaskMu sync.Mutex
	var embyTaskErrs []error
	var embyTaskWG sync.WaitGroup
	for _, stopFn := range []func(context.Context) error{
		emby.StopManualMediaLibrarySync,
		emby.StopParseMediaLibraryInfo,
	} {
		embyTaskWG.Go(func() {
			if err := stopFn(ctx); err != nil {
				embyTaskMu.Lock()
				embyTaskErrs = append(embyTaskErrs, err)
				embyTaskMu.Unlock()
			}
		})
	}
	embyTaskWG.Wait()
	if len(embyTaskErrs) > 0 {
		return fmt.Errorf("停止媒体库后台任务失败：%w", errors.Join(embyTaskErrs...))
	}
	models.StopEmbyLibraryRefreshCoordinator()
	// 先取消并等待 115 多端播放清理，避免每小时清理阻塞 GlobalCron.Stop() 耗尽恢复排空预算。
	if playback.DefaultManager != nil {
		if err := playback.DefaultManager.Shutdown(ctx); err != nil {
			return fmt.Errorf("等待 115 多端播放清理退出失败：%w", err)
		}
	}
	if queue := synccron.GlobalNewSyncQueueManager; queue != nil {
		if err := queue.StopAllContext(ctx); err != nil {
			return fmt.Errorf("等待同步任务队列退出失败：%w", err)
		}
	}
	if synccron.SyncCron != nil {
		select {
		case <-synccron.SyncCron.Stop().Done():
		case <-ctx.Done():
			return fmt.Errorf("等待定时任务退出失败：%w", ctx.Err())
		}
	}
	select {
	case <-synccron.StopGlobalCron().Done():
	case <-ctx.Done():
		return fmt.Errorf("等待定时任务退出失败：%w", ctx.Err())
	}
	select {
	case <-synccron.StopTokenCron().Done():
	case <-ctx.Done():
		return fmt.Errorf("等待 Token 刷新定时任务退出失败：%w", ctx.Err())
	}
	select {
	case <-synccron.StopScrapeCron().Done():
	case <-ctx.Done():
		return fmt.Errorf("等待刮削定时任务退出失败：%w", ctx.Err())
	}
	select {
	case <-synccron.StopScrapeRollbackCron().Done():
	case <-ctx.Done():
		return fmt.Errorf("等待刮削回滚定时任务退出失败：%w", ctx.Err())
	}
	if transfer.DefaultDownloadQueue != nil {
		if err := transfer.DefaultDownloadQueue.Shutdown(ctx); err != nil {
			return fmt.Errorf("等待下载队列退出失败：%w", err)
		}
	}
	if transfer.DefaultUploadQueue != nil {
		if err := transfer.DefaultUploadQueue.Shutdown(ctx); err != nil {
			return fmt.Errorf("等待上传队列退出失败：%w", err)
		}
	}
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		if err := emby.SetMediaLibrarySyncRunning(kind, true); err != nil {
			return err
		}
	}
	// 这些服务已有取消与等待接口；超时后保留门禁，不触碰待恢复的表。
	stopped := make(chan error, 1)
	go func() {
		directoryupload.StopDirectoryUploadService()
		syncstrm.StopStrmGenerationWorker()
		stopped <- syncstrm.StopSyncBackgroundService(ctx)
	}()
	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
		return fmt.Errorf("等待后台任务退出失败：%w", ctx.Err())
	}
}

func startAllTasks() error {
	synccron.ResumeAllNewSyncQueues()
	synccron.InitCron()
	synccron.InitSyncCron()
	synccron.InitScrapeCron()
	if transfer.DefaultDownloadQueue != nil {
		transfer.DefaultDownloadQueue.Start()
	}
	if transfer.DefaultUploadQueue != nil {
		transfer.DefaultUploadQueue.Start()
	}
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		if err := emby.SetMediaLibrarySyncRunning(kind, false); err != nil {
			return err
		}
	}
	emby.ResumeManualMediaLibrarySync()
	emby.ResumeParseMediaLibraryInfo()
	models.InitEmbyLibraryRefreshCoordinator()
	if err := startWebhookWorker(); err != nil {
		return fmt.Errorf("恢复媒体服务器 Webhook 后台处理失败：%w", err)
	}
	return nil
}

// restoreMaintenance 只向本轮恢复暴露数据库许可；结束后必须重启进程。
type restoreMaintenance struct {
	database *gorm.DB
	cancel   context.CancelFunc
}

var beginRestoreMaintenance = beginRestoreMaintenanceRuntime

var restoreRequests = struct {
	sync.Mutex
	blocked bool
	active  int
	changed chan struct{}
}{changed: make(chan struct{})}

// AcquireRuntimeRequest 登记可能读写数据库的 HTTP 请求；维护开始后拒绝新请求。
func AcquireRuntimeRequest() (func(), bool) {
	if db.IsMaintenance(db.Db) {
		return nil, false
	}
	restoreRequests.Lock()
	defer restoreRequests.Unlock()
	if restoreRequests.blocked {
		return nil, false
	}
	restoreRequests.active++
	return sync.OnceFunc(func() {
		restoreRequests.Lock()
		defer restoreRequests.Unlock()
		restoreRequests.active--
		if restoreRequests.blocked {
			close(restoreRequests.changed)
			restoreRequests.changed = make(chan struct{})
		}
	}), true
}

func beginRestoreMaintenanceRuntime(ctx context.Context) (*restoreMaintenance, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	// 从关闭请求入口起就可能有服务退出，所有后续分支都要求重启。
	restoreRequests.Lock()
	restoreRequests.blocked = true
	restoreRequests.Unlock()
	// HTTP 退出后预加载仍由应用持有，先撤销它再排空数据库。
	playback.DefaultPreloader.Stop()
	progressMu.Lock()
	runningResult.RestartRequired = true
	progressMu.Unlock()
	realtime.GlobalLifecycle.Shutdown()
	// 控制入口先于 SQL 门禁关闭，已准入命令仍有机会在原数据库中排空。
	var controlErr error
	if manager := notificationmanager.GlobalEnhancedNotificationManager; manager != nil {
		controlErr = manager.StopControlContext(ctx)
	}

	// 已接收的设置仍须完成提交及本地应用，再关闭它们使用的 SQL 入口。
	settingsErr := models.StopSettingsRuntime(ctx)
	mediaSettingsErr := models.StopMediaLibrarySettingsRuntime(ctx)
	// 先关闭新的数据库操作，再等此前事务与结果集退出。专用许可仍使用原连接池。
	maintenance, err := db.BeginMaintenance(ctx, db.Db)
	if err != nil {
		cancel()
		return nil, errors.Join(err, controlErr, settingsErr, mediaSettingsErr)
	}
	if controlErr != nil {
		cancel()
		return nil, fmt.Errorf("等待 Telegram 控制退出失败：%w", controlErr)
	}
	if settingsErr != nil || mediaSettingsErr != nil {
		cancel()
		return nil, fmt.Errorf("等待设置应用退出失败：%w", errors.Join(settingsErr, mediaSettingsErr))
	}
	// 等待先前接收的 HTTP handler 退出，避免它们继续修改外部文件或任务状态。
	restoreRequests.Lock()
	for restoreRequests.active != 0 {
		changed := restoreRequests.changed
		restoreRequests.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			cancel()
			return nil, fmt.Errorf("等待请求退出失败：%w", ctx.Err())
		}
		restoreRequests.Lock()
	}
	restoreRequests.Unlock()
	if err := pauseTasks(ctx); err != nil {
		cancel()
		return nil, err
	}
	// drain 的期限不限制恢复大包。许可只在这里交给恢复事务。
	database := maintenance.Database().WithContext(context.WithoutCancel(maintenance.Database().Statement.Context))
	cancel()
	return &restoreMaintenance{database: database}, nil
}

func (maintenance *restoreMaintenance) Database() *gorm.DB { return maintenance.database }

func (maintenance *restoreMaintenance) Finish(committed, uncertain bool) error {
	if maintenance.cancel != nil {
		maintenance.cancel()
	}
	// 不解除 SQL/HTTP 门禁，也不启动持有旧配置与旧任务的后台服务。
	return nil
}
