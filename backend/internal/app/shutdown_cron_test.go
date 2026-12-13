package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/robfig/cron/v3"

	v115open "qmediasync/internal/cloud/v115/openapi"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/medialibrary/emby"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/playback"
	synccron "qmediasync/internal/scheduler/cron"
)

func TestAppStopWaitsForActiveCronCallback(t *testing.T) {
	const childEnv = "QMS_TEST_STOP_ACTIVE_CRON"
	if os.Getenv(childEnv) != "1" {
		command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAppStopWaitsForActiveCronCallback$", "-test.timeout=15s")
		command.Env = append(os.Environ(), childEnv+"=1")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("shutdown cron integration failed: %v\n%s", err, output)
		}
		return
	}
	setupFnosStartupTest(t)
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	finishCallback := sync.OnceFunc(func() { close(release) })
	var callbacks sync.Once
	scheduler := cron.New()
	scheduler.Schedule(cron.Every(time.Second), cron.FuncJob(func() {
		callbacks.Do(func() {
			close(started)
			<-release
			close(finished)
		})
	}))
	synccron.TokenCron = scheduler
	scheduler.Start()
	defer func() { finishCallback(); <-scheduler.Stop().Done() }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("cron callback did not start")
	}
	stopped := make(chan struct{})
	go func() { (&App{}).Stop(); close(stopped) }()
	defer func() { finishCallback(); <-stopped }()
	select {
	case <-stopped:
		t.Fatal("application stop returned while a cron callback was active")
	case <-time.After(100 * time.Millisecond):
	}
	finishCallback()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("application stop did not finish after cron callback exited")
	}
	select {
	case <-finished:
	default:
		t.Fatal("application resources closed before cron callback completed")
	}
}

func TestAppStopShutsDownPlaybackBeforeGlobalCron(t *testing.T) {
	const childEnv = "QMS_TEST_STOP_PLAYBACK_BEFORE_CRON"
	if os.Getenv(childEnv) != "1" {
		command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAppStopShutsDownPlaybackBeforeGlobalCron$", "-test.timeout=15s")
		command.Env = append(os.Environ(), childEnv+"=1")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("playback shutdown ordering integration failed: %v\n%s", err, output)
		}
		return
	}
	setupFnosStartupTest(t)
	entered, cancelled := make(chan struct{}), make(chan struct{})
	var enteredOnce, cancelledOnce sync.Once
	client := v115open.NewPlaybackClient(1, "app", "token", "refresh")
	client.SetTransport(fnosPlaybackTransport(func(r *http.Request) (*http.Response, error) {
		enteredOnce.Do(func() { close(entered) })
		<-r.Context().Done()
		cancelledOnce.Do(func() { close(cancelled) })
		return nil, r.Context().Err()
	}))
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
		t.Fatal("playback cleanup cron did not start")
	}
	started := time.Now()
	(&App{}).Stop()
	if elapsed := time.Since(started); elapsed >= 2*time.Second {
		t.Fatalf("App.Stop() blocked on playback cleanup before GlobalCron.Stop(): elapsed=%v", elapsed)
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("playback cleanup request was not cancelled by App.Stop()")
	}
}

func TestAppStopCancelsGlobalCronMediaLibrarySyncAndManualTasks(t *testing.T) {
	const childEnv = "QMS_TEST_STOP_MEDIA_LIBRARY_TASKS"
	if os.Getenv(childEnv) != "1" {
		command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAppStopCancelsGlobalCronMediaLibrarySyncAndManualTasks$", "-test.timeout=20s")
		command.Env = append(os.Environ(), childEnv+"=1")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("media library shutdown integration failed: %v\n%s", err, output)
		}
		return
	}
	setupFnosStartupTest(t)
	if err := models.MigrateEmbyDeletionSchema(db.Db); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyLibrary{}, &models.EmbyLibrarySyncPath{}, &models.SyncFile{}, &models.SyncPath{}, &models.Account{}, &models.Media{}, &models.ScrapePath{}, &models.SyncRootEvidence{}, &models.DbDownloadTask{}, &models.BackupConfig{}); err != nil {
		t.Fatal(err)
	}
	configsettings.SettingsGlobal = &models.Settings{SettingStrm: models.SettingStrm{Cron: "0 * * * *"}}
	if err := db.Db.Create(&models.BackupConfig{}).Error; err != nil {
		t.Fatal(err)
	}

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
	defer embyServer.Close()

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
	defer jellyfinServer.Close()

	// 使用不与 InitCron 其他内置任务重叠的表达式定位 Emby 定时条目。
	embyCfg := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, SyncEnabled: true, SyncAllLibraries: true, ServerURL: embyServer.URL, APIKey: "k1", SyncCron: "37 4 * * *"}
	if err := db.Db.Create(&embyCfg).Error; err != nil {
		t.Fatal(err)
	}
	jfCfg := models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin, Enabled: true, SyncEnabled: false, ServerURL: jellyfinServer.URL, APIKey: "k2", SyncCron: "38 4 * * *"}
	if err := db.Db.Create(&jfCfg).Error; err != nil {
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
	// 通过 GlobalCron 自身调度立即触发该真实条目回调，使 Stop() 真实等待其退出。
	var triggerOnce sync.Once
	synccron.GlobalCron.Remove(embyEntry.ID)
	synccron.GlobalCron.Schedule(cron.Every(20*time.Millisecond), cron.FuncJob(func() {
		triggerOnce.Do(func() { embyEntry.Job.Run() })
	}))

	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerJellyfin).Update("sync_enabled", true).Error; err != nil {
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

	started := time.Now()
	(&App{}).Stop()
	if elapsed := time.Since(started); elapsed >= 2*time.Second {
		t.Fatalf("App.Stop() blocked on media library tasks: %v", elapsed)
	}
	for name, ch := range map[string]chan struct{}{
		"scheduled Emby sync":  cronCancelled,
		"manual Jellyfin sync": manualCancelled,
		"Emby media info":      parseCancelled,
	} {
		select {
		case <-ch:
		case <-time.After(time.Second):
			t.Fatalf("%s request was not cancelled by App.Stop()", name)
		}
	}
	_ = strings.TrimSpace("")
}
