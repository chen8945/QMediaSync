package backup

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/medialibrary/emby"
	"qmediasync/internal/models"
	notificationmanager "qmediasync/internal/notification/manager"
	"qmediasync/internal/proxy/playback"
	"qmediasync/internal/transfer"
)

func TestStopBackgroundTasksDoesNotDeadlockUnderRuntimeRequestLease(t *testing.T) {
	originalStopWebhook := stopWebhookWorker
	originalPreloader := playback.DefaultPreloader
	originalManager := playback.DefaultManager
	originalNotif := notificationmanager.GlobalEnhancedNotificationManager
	t.Cleanup(func() {
		stopWebhookWorker = originalStopWebhook
		playback.DefaultPreloader = originalPreloader
		playback.DefaultManager = originalManager
		notificationmanager.GlobalEnhancedNotificationManager = originalNotif
		emby.ResumeManualMediaLibrarySync()
		emby.ResumeParseMediaLibraryInfo()
		_ = emby.SetMediaLibrarySyncRunning(models.MediaServerEmby, false)
		_ = emby.SetMediaLibrarySyncRunning(models.MediaServerJellyfin, false)
	})

	var webhookStopped atomic.Int32
	stopWebhookWorker = func(ctx context.Context) error {
		webhookStopped.Add(1)
		return nil
	}

	preloader := playback.NewPreloader()
	preloader.Apply(true, 1)
	preloader.Start(t.Context())
	playback.DefaultPreloader = preloader
	playback.DefaultManager = playback.NewManager()

	// 模拟 DeleteAllTabble 在 RestoreMaintenanceMiddleware 持有的 HTTP 请求租约内调用 StopBackgroundTasks。
	releaseLease, admitted := db.AcquireRuntimeRequest()
	if !admitted {
		t.Fatal("AcquireRuntimeRequest() 预期准入失败")
	}
	defer releaseLease()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- StopBackgroundTasks(ctx)
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("StopBackgroundTasks() 在持有 HTTP 请求租约时失败：%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("StopBackgroundTasks() 在持有 HTTP 请求租约时发生死锁")
	}

	if preloader.Enabled() {
		t.Fatal("StopBackgroundTasks() 未停止播放预加载器")
	}
	if webhookStopped.Load() != 1 {
		t.Fatalf("StopBackgroundTasks() 未停止 Webhook 后台处理：calls=%d", webhookStopped.Load())
	}

	// 验证重复调用幂等安全。
	if err := StopBackgroundTasks(ctx); err != nil {
		t.Fatalf("第二次调用 StopBackgroundTasks() 失败：%v", err)
	}
}

func TestStartAllTasksReopensShutdownTransferQueues(t *testing.T) {
	setupRestoreMaintenanceTest(t)
	originalStopWebhook := stopWebhookWorker
	originalStartWebhook := startWebhookWorker
	originalDownloadQueue := transfer.DefaultDownloadQueue
	originalUploadQueue := transfer.DefaultUploadQueue
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = stopAllTasks(ctx)
		cancel()
		stopWebhookWorker = originalStopWebhook
		startWebhookWorker = originalStartWebhook
		transfer.DefaultDownloadQueue = originalDownloadQueue
		transfer.DefaultUploadQueue = originalUploadQueue
		emby.ResumeManualMediaLibrarySync()
		emby.ResumeParseMediaLibraryInfo()
		_ = emby.SetMediaLibrarySyncRunning(models.MediaServerEmby, false)
		_ = emby.SetMediaLibrarySyncRunning(models.MediaServerJellyfin, false)
	})

	stopWebhookWorker = func(context.Context) error { return nil }
	startWebhookWorker = func() error { return nil }

	transfer.DefaultDownloadQueue = transfer.NewDownloadQueue(1)
	transfer.DefaultUploadQueue = transfer.NewUploadQueue(1)
	transfer.DefaultDownloadQueue.Start()
	transfer.DefaultUploadQueue.Start()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := stopAllTasks(ctx); err != nil {
		t.Fatalf("stopAllTasks() 失败：%v", err)
	}
	if !transfer.DefaultDownloadQueue.Metrics().Closed || !transfer.DefaultUploadQueue.Metrics().Closed {
		t.Fatal("stopAllTasks() 应关闭下载与上传队列")
	}

	if err := startAllTasks(); err != nil {
		t.Fatalf("startAllTasks() 回滚恢复失败：%v", err)
	}
	if !transfer.DefaultDownloadQueue.IsRunning() || transfer.DefaultDownloadQueue.Metrics().Closed {
		t.Fatalf("startAllTasks() 后下载队列未恢复运行：%+v", transfer.DefaultDownloadQueue.Metrics())
	}
	if !transfer.DefaultUploadQueue.IsRunning() || transfer.DefaultUploadQueue.Metrics().Closed {
		t.Fatalf("startAllTasks() 后上传队列未恢复运行：%+v", transfer.DefaultUploadQueue.Metrics())
	}
}
