package synccron

import (
	"context"
	"errors"
	"io"
	"log"
	"sync"
	"testing"
	"time"

	"github.com/robfig/cron/v3"
	"gorm.io/gorm"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestMediaLibraryCronUpdatesOnlyRequestedEndpoint(t *testing.T) {
	oldDB, oldCron, oldEntries, oldPerform := db.Db, GlobalCron, mediaLibraryCronEntries, performScheduledMediaLibrarySync
	t.Cleanup(func() {
		db.Db = oldDB
		GlobalCron = oldCron
		mediaLibraryCronEntries = oldEntries
		performScheduledMediaLibrarySync = oldPerform
	})
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	db.Db = testDB
	if err := testDB.AutoMigrate(&models.MediaServerConfig{}); err != nil {
		t.Fatal(err)
	}
	config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, SyncEnabled: true, ServerURL: "http://media.local", APIKey: "test-key", SyncCron: "0 * * * *", DailyFirstFullSyncEnabled: true}
	if err := testDB.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	jellyfin := config
	jellyfin.ID = 0
	jellyfin.MediaServerType = models.MediaServerJellyfin
	if err := testDB.Create(&jellyfin).Error; err != nil {
		t.Fatal(err)
	}
	GlobalCron = cron.New()
	mediaLibraryCronEntries = make(map[models.MediaServerType]cron.EntryID)
	unrelated, err := GlobalCron.AddFunc("*/5 * * * *", func() {})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		if err := UpdateMediaLibraryCron(kind); err != nil {
			t.Fatal(err)
		}
	}
	jellyfinEntry := mediaLibraryCronEntries[models.MediaServerJellyfin]
	var calledKind models.MediaServerType
	var calledMode string
	performScheduledMediaLibrarySync = func(ctx context.Context, kind models.MediaServerType, mode string) (int, error) {
		calledKind, calledMode = kind, mode
		return 0, nil
	}
	GlobalCron.Entry(mediaLibraryCronEntries[models.MediaServerEmby]).Job.Run()
	if calledKind != models.MediaServerEmby || calledMode != models.EmbySyncModeFull {
		t.Fatalf("scheduled=%s/%s", calledKind, calledMode)
	}
	if err := testDB.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := UpdateMediaLibraryCron(models.MediaServerEmby); err != nil {
		t.Fatal(err)
	}
	if _, exists := mediaLibraryCronEntries[models.MediaServerEmby]; exists {
		t.Fatal("disabled endpoint retained schedule")
	}
	if mediaLibraryCronEntries[models.MediaServerJellyfin] != jellyfinEntry || GlobalCron.Entry(unrelated).ID != unrelated {
		t.Fatal("other schedules replaced")
	}
	GlobalCron.Entry(jellyfinEntry).Job.Run()
	if calledKind != models.MediaServerJellyfin {
		t.Fatal("Jellyfin schedule lost its endpoint")
	}
}

func TestSelectScheduledEmbySyncMode(t *testing.T) {
	loc := time.FixedZone("CST", 8*60*60)
	now := time.Date(2026, 6, 30, 1, 30, 0, 0, loc)
	todayFullSync := time.Date(2026, 6, 30, 0, 5, 0, 0, loc).UTC().UnixMilli()
	yesterdayFullSync := time.Date(2026, 6, 29, 23, 50, 0, 0, loc).UTC().UnixMilli()

	tests := []struct {
		name   string
		config *models.MediaServerConfig
		want   string
	}{
		{
			name: "关闭每日首次全量同步时执行增量",
			config: &models.MediaServerConfig{
				DailyFirstFullSyncEnabled: false,
				LastFullSyncAt:            0,
			},
			want: models.EmbySyncModeIncremental,
		},
		{
			name: "启用且从未全量同步时执行全量",
			config: &models.MediaServerConfig{
				DailyFirstFullSyncEnabled: true,
				LastFullSyncAt:            0,
			},
			want: models.EmbySyncModeFull,
		},
		{
			name: "启用且今天尚未全量成功时执行全量",
			config: &models.MediaServerConfig{
				DailyFirstFullSyncEnabled: true,
				LastFullSyncAt:            yesterdayFullSync,
			},
			want: models.EmbySyncModeFull,
		},
		{
			name: "启用且今天已有全量成功时执行增量",
			config: &models.MediaServerConfig{
				DailyFirstFullSyncEnabled: true,
				LastFullSyncAt:            todayFullSync,
			},
			want: models.EmbySyncModeIncremental,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := selectScheduledEmbySyncMode(tt.config, now)
			if got != tt.want {
				t.Fatalf("selectScheduledEmbySyncMode() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestStopGlobalCronCancelsScheduledMediaLibrarySync(t *testing.T) {
	oldDB, oldCron, oldEntries, oldPerform := db.Db, GlobalCron, mediaLibraryCronEntries, performScheduledMediaLibrarySync
	globalCronMu.Lock()
	oldCtx, oldCancel := globalCronCtx, globalCronCancel
	globalCronCtx, globalCronCancel = nil, nil
	globalCronMu.Unlock()
	t.Cleanup(func() {
		<-StopGlobalCron().Done()
		globalCronMu.Lock()
		globalCronCtx, globalCronCancel = oldCtx, oldCancel
		globalCronMu.Unlock()
		db.Db = oldDB
		GlobalCron = oldCron
		mediaLibraryCronEntries = oldEntries
		performScheduledMediaLibrarySync = oldPerform
	})

	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	db.Db = testDB
	if err := testDB.AutoMigrate(&models.MediaServerConfig{}); err != nil {
		t.Fatal(err)
	}
	config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, SyncEnabled: true, ServerURL: "http://media.local", APIKey: "test-key", SyncCron: "0 * * * *"}
	if err := testDB.Create(&config).Error; err != nil {
		t.Fatal(err)
	}

	GlobalCron = cron.New()
	mediaLibraryCronEntries = make(map[models.MediaServerType]cron.EntryID)
	if err := UpdateMediaLibraryCron(models.MediaServerEmby); err != nil {
		t.Fatal(err)
	}
	entry := mediaLibraryCronEntries[models.MediaServerEmby]

	entered := make(chan struct{})
	cancelled := make(chan error, 1)
	var enteredOnce sync.Once
	performScheduledMediaLibrarySync = func(ctx context.Context, kind models.MediaServerType, mode string) (int, error) {
		enteredOnce.Do(func() { close(entered) })
		<-ctx.Done()
		cancelled <- ctx.Err()
		return 0, ctx.Err()
	}

	GlobalCron.Start()
	done := make(chan struct{})
	go func() {
		GlobalCron.Entry(entry).Job.Run()
		close(done)
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("scheduled media library sync did not enter callback")
	}

	started := time.Now()
	<-StopGlobalCron().Done()
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("StopGlobalCron() blocked too long: %v", elapsed)
	}
	select {
	case err := <-cancelled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("scheduled media sync err = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("StopGlobalCron() did not cancel scheduled media library sync context")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("scheduled media library sync job did not exit")
	}

	// 验证重启更新后重新获得未取消的生命周期上下文。
	GlobalCron = cron.New()
	if err := UpdateMediaLibraryCron(models.MediaServerEmby); err != nil {
		t.Fatal(err)
	}
	restartedCtx := make(chan error, 1)
	performScheduledMediaLibrarySync = func(ctx context.Context, kind models.MediaServerType, mode string) (int, error) {
		restartedCtx <- ctx.Err()
		return 0, nil
	}
	GlobalCron.Entry(mediaLibraryCronEntries[models.MediaServerEmby]).Job.Run()
	if err := <-restartedCtx; err != nil {
		t.Fatalf("restarted schedule inherited canceled context: %v", err)
	}
}

func TestUpdateStrmCronAndInitCronPreserveInFlightMediaLibrarySync(t *testing.T) {
	oldDB, oldCron, oldEntries, oldPerform := db.Db, GlobalCron, mediaLibraryCronEntries, performScheduledMediaLibrarySync
	oldSettings, oldLogger := configsettings.SettingsGlobal, helpers.AppLogger
	oldStrmPlan, oldStrmEntry, oldStrmExpr := strmCronPlan, strmCronEntry, strmCronExpression
	oldBackupPlan, oldBackupEntry, oldBackupExpr := backupCronPlan, backupCronEntry, backupCronExpression
	globalCronMu.Lock()
	oldCtx, oldCancel, oldRetired := globalCronCtx, globalCronCancel, retiredCronStops
	globalCronCtx, globalCronCancel, retiredCronStops = nil, nil, nil
	globalCronMu.Unlock()

	release := make(chan struct{})
	releaseSync := sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() {
		releaseSync()
		<-StopGlobalCron().Done()
		globalCronMu.Lock()
		globalCronCtx, globalCronCancel, retiredCronStops = oldCtx, oldCancel, oldRetired
		strmCronPlan, strmCronEntry, strmCronExpression = oldStrmPlan, oldStrmEntry, oldStrmExpr
		backupCronPlan, backupCronEntry, backupCronExpression = oldBackupPlan, oldBackupEntry, oldBackupExpr
		globalCronMu.Unlock()
		db.Db = oldDB
		GlobalCron = oldCron
		mediaLibraryCronEntries = oldEntries
		performScheduledMediaLibrarySync = oldPerform
		configsettings.SettingsGlobal = oldSettings
		helpers.AppLogger = oldLogger
	})

	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	db.Db = testDB
	if err := testDB.AutoMigrate(&models.MediaServerConfig{}, &models.BackupConfig{}); err != nil {
		t.Fatal(err)
	}
	configsettings.SettingsGlobal = &models.Settings{SettingStrm: models.SettingStrm{Cron: "11 2 * * *"}}
	if err := testDB.Create(&models.BackupConfig{}).Error; err != nil {
		t.Fatal(err)
	}
	embyCfg := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, SyncEnabled: true, ServerURL: "http://media.local", APIKey: "test-key", SyncCron: "37 4 * * *"}
	if err := testDB.Create(&embyCfg).Error; err != nil {
		t.Fatal(err)
	}

	GlobalCron = nil
	mediaLibraryCronEntries = make(map[models.MediaServerType]cron.EntryID)
	InitCron()

	initialCron := GlobalCron
	initialStrmEntry := strmCronEntry
	initialEmbyEntry := mediaLibraryCronEntries[models.MediaServerEmby]
	if initialCron == nil || initialStrmEntry == 0 || initialEmbyEntry == 0 {
		t.Fatalf("InitCron() missing schedules: cron=%v strm=%d emby=%d", initialCron, initialStrmEntry, initialEmbyEntry)
	}

	entered := make(chan struct{})
	cancelled := make(chan error, 1)
	var enteredOnce sync.Once
	var capturedCtx context.Context
	performScheduledMediaLibrarySync = func(ctx context.Context, kind models.MediaServerType, mode string) (int, error) {
		capturedCtx = ctx
		enteredOnce.Do(func() { close(entered) })
		<-ctx.Done()
		cancelled <- ctx.Err()
		<-release
		return 0, ctx.Err()
	}

	// 通过 GlobalCron 调度触发真实 Emby 回调，使 robfig/cron 追踪在途任务退出。
	embyJob := initialCron.Entry(initialEmbyEntry).Job
	var triggerOnce sync.Once
	initialCron.Remove(initialEmbyEntry)
	mediaLibraryCronEntries[models.MediaServerEmby] = initialCron.Schedule(cron.Every(20*time.Millisecond), cron.FuncJob(func() {
		triggerOnce.Do(func() { embyJob.Run() })
	}))

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("scheduled Emby sync did not enter callback")
	}

	// 1. 仅更新 STRM 全局 Cron：不替换 GlobalCron，不移除媒体库条目，也不取消在途媒体库同步。
	updatedStrm := configsettings.SettingsGlobal.SettingStrm
	updatedStrm.Cron = "22 3 * * *"
	configsettings.SettingsGlobal.SettingStrm = updatedStrm
	if err := UpdateStrmCron(); err != nil {
		t.Fatalf("UpdateStrmCron() error = %v", err)
	}
	if GlobalCron != initialCron {
		t.Fatal("UpdateStrmCron() replaced GlobalCron scheduler")
	}
	if strmCronEntry == initialStrmEntry || strmCronExpression != "22 3 * * *" {
		t.Fatalf("UpdateStrmCron() did not update STRM entry cleanly: entry=%d expr=%q", strmCronEntry, strmCronExpression)
	}
	if initialCron.Entry(initialStrmEntry).ID != 0 {
		t.Fatal("UpdateStrmCron() left previous STRM schedule registered")
	}
	if mediaLibraryCronEntries[models.MediaServerEmby] == 0 {
		t.Fatal("UpdateStrmCron() lost Emby schedule entry")
	}
	if err := capturedCtx.Err(); err != nil {
		t.Fatalf("UpdateStrmCron() cancelled in-flight media library sync: %v", err)
	}

	// 2. InitCron 重建调度器同样保留已有活跃上下文，并保存旧调度器的 Stop 句柄以便停机排空。
	InitCron()
	if GlobalCron == initialCron {
		t.Fatal("InitCron() did not allocate a fresh GlobalCron scheduler")
	}
	if err := capturedCtx.Err(); err != nil {
		t.Fatalf("InitCron() cancelled in-flight media library sync: %v", err)
	}
	select {
	case err := <-cancelled:
		t.Fatalf("InitCron() cancelled in-flight media library sync: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	// 3. 停机/维护 StopGlobalCron() 必须取消并等待被 InitCron() 替换的旧调度器在途回调退出。
	stopCtx := StopGlobalCron()
	select {
	case err := <-cancelled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("StopGlobalCron() err = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("StopGlobalCron() did not cancel retired scheduler media library sync")
	}
	select {
	case <-stopCtx.Done():
		t.Fatal("StopGlobalCron() returned done before retired scheduler callback exited")
	case <-time.After(50 * time.Millisecond):
	}
	releaseSync()
	select {
	case <-stopCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("StopGlobalCron() did not complete after retired scheduler callback exited")
	}
}
