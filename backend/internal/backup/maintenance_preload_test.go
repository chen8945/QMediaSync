package backup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/robfig/cron/v3"
	"gorm.io/gorm"

	v115open "qmediasync/internal/cloud/v115/openapi"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/medialibrary/emby"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/playback"
	synccron "qmediasync/internal/scheduler/cron"
)

func restoreTestPreloader(t *testing.T) *playback.Preloader {
	t.Helper()
	previous := playback.DefaultPreloader
	preloader := playback.NewPreloader()
	playback.DefaultPreloader = preloader
	preloader.Apply(true, 1)
	preloader.Start(t.Context())
	t.Cleanup(func() {
		preloader.Stop()
		playback.DefaultPreloader = previous
	})
	return preloader
}

func TestRestoreStopsPreloadAfterHTTPAdmissionBeforeSQLDrain(t *testing.T) {
	database, _ := setupRestoreMaintenanceTest(t)
	preloader := restoreTestPreloader(t)
	started := make(chan struct{})
	observed := make(chan bool, 1)
	if !preloader.Submit(playback.PreloadCandidate{
		Key: "restore-old-source", Scope: "restore-device", Kind: playback.PreloadNext,
		Run: func(ctx context.Context, task *playback.PreloadTask) playback.PreloadResult {
			if !task.BeginSignature(playback.PreloadAccount{Provider: "115", AccountID: 1, UserID: "test-user"}, "restore-old-source") {
				return playback.PreloadResult{Outcome: playback.PreloadSkipped}
			}
			close(started)
			<-ctx.Done()
			release, admitted := db.AcquireRuntimeRequest()
			if admitted {
				release()
			}
			observed <- !admitted && !db.IsMaintenance(database) && !task.Publish(func() bool { return true })
			return playback.PreloadResult{Outcome: playback.PreloadSkipped}
		},
	}) {
		t.Fatal("恢复测试作业未接纳")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("恢复测试作业未启动")
	}
	maintenance, err := beginRestoreMaintenanceRuntime(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := maintenance.Finish(false, false); err != nil {
		t.Fatal(err)
	}
	select {
	case correctOrder := <-observed:
		if !correctOrder {
			t.Fatal("预加载必须在关闭 HTTP 准入后、SQL 排空前撤销，且禁止旧发布")
		}
	case <-time.After(time.Second):
		t.Fatal("预加载未退出")
	}
	if preloader.Enabled() || !db.IsMaintenance(database) {
		t.Fatal("恢复结束重开了旧运行态")
	}
}

func TestRestoreInvalidArchiveKeepsPreloadRunning(t *testing.T) {
	setupRestoreMaintenanceTest(t)
	preloader := restoreTestPreloader(t)
	archive := filepath.Join(t.TempDir(), "invalid.zip")
	if err := os.WriteFile(archive, []byte("invalid zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Restore(archive); err == nil {
		t.Fatal("无效归档被接受")
	}
	if !preloader.Enabled() {
		t.Fatal("预检失败关闭了正常预加载")
	}
	called := make(chan struct{}, 1)
	if !preloader.Submit(playback.PreloadCandidate{
		Key: "after-invalid-archive", Scope: "active-device", Kind: playback.PreloadNext,
		Run: func(context.Context, *playback.PreloadTask) playback.PreloadResult {
			called <- struct{}{}
			return playback.PreloadResult{Outcome: playback.PreloadSkipped}
		},
	}) {
		t.Fatal("预检失败后无法接纳正常作业")
	}
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("预检失败后预加载未继续工作")
	}
}

type blockingPlaybackTransport struct {
	fn func(*http.Request) (*http.Response, error)
}

func (t blockingPlaybackTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return t.fn(r)
}

func TestStopAllTasksShutsDownPlaybackBeforeGlobalCron(t *testing.T) {
	database, _ := setupRestoreMaintenanceTest(t)
	if err := database.AutoMigrate(&models.MediaServerConfig{}); err != nil {
		t.Fatal(err)
	}
	previousManager := playback.DefaultManager
	previousCron := synccron.GlobalCron
	manager := playback.NewManager()
	playback.DefaultManager = manager
	t.Cleanup(func() {
		_ = manager.Shutdown(context.Background())
		playback.DefaultManager = previousManager
		synccron.GlobalCron = previousCron
	})
	executor := v115open.GetGlobalExecutor()
	executor.Start()
	t.Cleanup(executor.Stop)

	entered, cancelled := make(chan struct{}), make(chan struct{})
	var enteredOnce sync.Once
	client := v115open.NewClient(1, "app", "token", "refresh")
	client.SetTransport(blockingPlaybackTransport{fn: func(r *http.Request) (*http.Response, error) {
		enteredOnce.Do(func() { close(entered) })
		<-r.Context().Done()
		close(cancelled)
		return nil, r.Context().Err()
	}})

	var startedOnce sync.Once
	scheduler := cron.New()
	scheduler.Schedule(cron.Every(20*time.Millisecond), cron.FuncJob(func() {
		startedOnce.Do(func() {
			_ = playback.DefaultManager.CleanupStale(context.Background(), playback.SourceKey{AccountID: 1, UserID: "u"}, client)
		})
	}))
	synccron.GlobalCron = scheduler
	scheduler.Start()
	defer func() { _ = scheduler.Stop() }()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("115 播放清理定时任务未启动")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	t.Cleanup(func() {
		emby.ResumeManualMediaLibrarySync()
		emby.ResumeParseMediaLibraryInfo()
		_ = emby.SetMediaLibrarySyncRunning(models.MediaServerEmby, false)
		_ = emby.SetMediaLibrarySyncRunning(models.MediaServerJellyfin, false)
	})
	if err := stopAllTasks(ctx); err != nil {
		t.Fatalf("stopAllTasks() 应先关闭播放清理再停止 GlobalCron：%v", err)
	}
	select {
	case <-cancelled:
	default:
		t.Fatal("stopAllTasks() 未取消在途的 115 播放清理请求")
	}
}

func TestStopAllTasksCancelsMediaLibrarySyncAndMediaInfo(t *testing.T) {
	database, _ := setupRestoreMaintenanceTest(t)
	emby.ResumeManualMediaLibrarySync()
	emby.ResumeParseMediaLibraryInfo()
	_ = emby.SetMediaLibrarySyncRunning(models.MediaServerEmby, false)
	_ = emby.SetMediaLibrarySyncRunning(models.MediaServerJellyfin, false)
	if err := models.MigrateEmbyDeletionSchema(database); err != nil {
		t.Fatal(err)
	}
	if err := database.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyLibrary{}, &models.EmbyLibrarySyncPath{}, &models.SyncFile{}, &models.SyncPath{}, &models.Account{}, &models.Media{}, &models.ScrapePath{}, &models.SyncRootEvidence{}, &models.DbDownloadTask{}, &models.BackupConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := database.Create(&models.BackupConfig{}).Error; err != nil {
		t.Fatal(err)
	}
	previousSettings, previousCron := configsettings.SettingsGlobal, synccron.GlobalCron
	configsettings.SettingsGlobal = &models.Settings{Cron: "0 * * * *"}
	t.Cleanup(func() {
		<-synccron.StopGlobalCron().Done()
		_ = emby.StopManualMediaLibrarySync(context.Background())
		_ = emby.StopParseMediaLibraryInfo(context.Background())
		emby.ResumeManualMediaLibrarySync()
		emby.ResumeParseMediaLibraryInfo()
		_ = emby.SetMediaLibrarySyncRunning(models.MediaServerEmby, false)
		_ = emby.SetMediaLibrarySyncRunning(models.MediaServerJellyfin, false)
		synccron.GlobalCron = previousCron
		configsettings.SettingsGlobal = previousSettings
	})

	cronEntered, cronCancelled := make(chan struct{}), make(chan struct{})
	manualEntered, manualCancelled := make(chan struct{}), make(chan struct{})
	parseEntered, parseCancelled := make(chan struct{}), make(chan struct{})
	var cronOnce, cronCancelOnce, manualOnce, manualCancelOnce, parseOnce, parseCancelOnce sync.Once

	embyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/emby/System/Ping":
			fmt.Fprint(w, "Emby Server")
		case "/emby/System/Info/Public":
			fmt.Fprint(w, `{"Id":"emby-server","ProductName":"Emby Server"}`)
		case "/emby/Users":
			fmt.Fprint(w, `[{"Id":"u1","Policy":{"EnableAllFolders":true,"EnableMediaPlayback":true}}]`)
		case "/emby/Library/MediaFolders":
			fmt.Fprint(w, `{"Items":[{"Id":"lib-1","Name":"Movies"}]}`)
		case "/emby/Items":
			cronOnce.Do(func() { close(cronEntered) })
			<-r.Context().Done()
			cronCancelOnce.Do(func() { close(cronCancelled) })
		case "/emby/Users/u1/Items":
			parseOnce.Do(func() { close(parseEntered) })
			<-r.Context().Done()
			parseCancelOnce.Do(func() { close(parseCancelled) })
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(embyServer.Close)

	jellyfinServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/System/Ping":
			fmt.Fprint(w, `{"ProductName":"Jellyfin Server"}`)
		case "/System/Info/Public":
			manualOnce.Do(func() { close(manualEntered) })
			<-r.Context().Done()
			manualCancelOnce.Do(func() { close(manualCancelled) })
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(jellyfinServer.Close)

	if err := database.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, SyncEnabled: true, SyncAllLibraries: true, ServerURL: embyServer.URL, APIKey: "k1", SyncCron: "37 4 * * *"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := database.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin, Enabled: true, SyncEnabled: false, ServerURL: jellyfinServer.URL, APIKey: "k2", SyncCron: "38 4 * * *"}).Error; err != nil {
		t.Fatal(err)
	}

	synccron.InitCron()
	var embyEntry cron.Entry
	for _, entry := range synccron.GlobalCron.Entries() {
		if schedule, ok := entry.Schedule.(*cron.SpecSchedule); ok && schedule.Minute == 1<<37 && schedule.Hour == 1<<4 {
			embyEntry = entry
			break
		}
	}
	if embyEntry.Job == nil {
		t.Fatal("GlobalCron did not register Emby media library entry")
	}
	var triggerOnce sync.Once
	synccron.GlobalCron.Remove(embyEntry.ID)
	synccron.GlobalCron.Schedule(cron.Every(20*time.Millisecond), cron.FuncJob(func() {
		triggerOnce.Do(func() { embyEntry.Job.Run() })
	}))

	if err := database.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerJellyfin).Update("sync_enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	if err := emby.StartManualMediaLibrarySync(models.MediaServerJellyfin); err != nil {
		t.Fatalf("StartManualMediaLibrarySync() error = %v", err)
	}
	if err := emby.StartParseMediaLibraryInfo(models.MediaServerEmby); err != nil {
		t.Fatalf("StartParseMediaLibraryInfo() error = %v", err)
	}

	for name, ch := range map[string]chan struct{}{
		"scheduled Emby sync":  cronEntered,
		"manual Jellyfin sync": manualEntered,
		"Emby media info":      parseEntered,
	} {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatalf("%s did not enter HTTP request", name)
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := stopAllTasks(ctx); err != nil {
		t.Fatalf("stopAllTasks() error = %v", err)
	}
	for name, ch := range map[string]chan struct{}{
		"scheduled Emby sync":  cronCancelled,
		"manual Jellyfin sync": manualCancelled,
		"Emby media info":      parseCancelled,
	} {
		select {
		case <-ch:
		case <-time.After(time.Second):
			t.Fatalf("stopAllTasks() did not cancel %s", name)
		}
	}
	if !emby.IsMediaLibrarySyncRunning(models.MediaServerEmby) || !emby.IsMediaLibrarySyncRunning(models.MediaServerJellyfin) {
		t.Fatal("stopAllTasks() did not preserve maintenance running gate after draining syncs")
	}
}

func TestStopAllTasksReturnsErrorWhenManualSyncIgnoresCancel(t *testing.T) {
	database, _ := setupRestoreMaintenanceTest(t)
	emby.ResumeManualMediaLibrarySync()
	emby.ResumeParseMediaLibraryInfo()
	_ = emby.SetMediaLibrarySyncRunning(models.MediaServerEmby, false)
	_ = emby.SetMediaLibrarySyncRunning(models.MediaServerJellyfin, false)
	if err := models.MigrateEmbyDeletionSchema(database); err != nil {
		t.Fatal(err)
	}
	if err := database.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyLibrary{}, &models.EmbyLibrarySyncPath{}, &models.SyncFile{}, &models.SyncPath{}, &models.Account{}, &models.Media{}, &models.ScrapePath{}, &models.SyncRootEvidence{}); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	if err := database.Callback().Update().Before("gorm:update").Register("test:stall_manual_sync", func(tx *gorm.DB) {
		if tx.Statement.Table == "media_server_configs" {
			enteredOnce.Do(func() {
				close(entered)
				<-release
			})
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		_ = emby.StopManualMediaLibrarySync(context.Background())
		database.Callback().Update().Remove("test:stall_manual_sync")
		emby.ResumeManualMediaLibrarySync()
		emby.ResumeParseMediaLibraryInfo()
		_ = emby.SetMediaLibrarySyncRunning(models.MediaServerEmby, false)
		_ = emby.SetMediaLibrarySyncRunning(models.MediaServerJellyfin, false)
	})
	if err := database.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, SyncEnabled: true, ServerURL: "http://127.0.0.1:1", APIKey: "k1"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := emby.StartManualMediaLibrarySync(models.MediaServerEmby); err != nil {
		t.Fatalf("StartManualMediaLibrarySync() error = %v", err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("manual sync did not enter stalled DB call")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := stopAllTasks(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stopAllTasks() with stalled manual sync = %v, want context.DeadlineExceeded", err)
	}
	releaseOnce.Do(func() { close(release) })
}
