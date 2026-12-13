package models

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
)

func TestDownloadRetryPropagatesConfigReadError(t *testing.T) {
	setupMediaDownloadTestDB(t)
	wantErr := errors.New("temporary configuration query failure")
	const callback = "test:retry_config_error_result"
	if err := db.Db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "media_server_configs" && slices.Contains(tx.Statement.Vars, any(MediaServerJellyfin)) {
			tx.AddError(wantErr)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Db.Callback().Query().Remove(callback) })
	if err := RetryFailedDownloadTasks(DefaultQueueRetryMax); !errors.Is(err, wantErr) {
		t.Fatalf("configuration query error was swallowed: %v", err)
	}
}

func TestDownloadRetryKeepsUnconfiguredAndDisabledSourcesPaused(t *testing.T) {
	for _, state := range []string{"missing", "disabled", "incomplete"} {
		t.Run(state, func(t *testing.T) {
			setupMediaDownloadTestDB(t)
			if state != "missing" {
				for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
					config := saveMediaDownloadConfig(t, kind, "http://media.invalid", "key")
					updates := map[string]any{"enabled": false}
					if state == "incomplete" {
						updates = map[string]any{"api_key": ""}
					}
					if err := db.Db.Table("media_server_configs").Where("id = ?", config.ID).Updates(updates).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
				task := DbDownloadTask{Source: DownloadSource(kind + "_media"), SourceType: SourceType(kind + "_media"), MediaServerID: "original", MediaServerItemId: mediaDownloadTestItem, Status: DownloadStatusFailed}
				if err := createDownloadTaskWithDB(db.Db, &task); err != nil {
					t.Fatal(err)
				}
			}
			ordinary := DbDownloadTask{Source: DownloadSourceLocalFile, SourceType: SourceTypeLocal, LocalSourcePath: "/synthetic/source", LocalFullPath: "/synthetic/target", Status: DownloadStatusFailed}
			if err := createDownloadTaskWithDB(db.Db, &ordinary); err != nil {
				t.Fatal(err)
			}
			if err := RetryFailedDownloadTasks(DefaultQueueRetryMax); err != nil {
				t.Fatalf("unconfigured or paused product blocked ordinary downloads: %v", err)
			}
			if pending := GetPendingDownloadTasks(10); len(pending) != 1 || pending[0].ID != ordinary.ID {
				t.Fatalf("unexpected runnable tasks: %+v", pending)
			}
			var paused []DbDownloadTask
			if err := db.Db.Where("source IN ?", []DownloadSource{DownloadSourceEmbyMedia, DownloadSourceJellyfinMedia}).Find(&paused).Error; err != nil {
				t.Fatal(err)
			}
			for _, task := range paused {
				if task.Status != DownloadStatusFailed || task.RetryCount != 0 {
					t.Fatalf("paused extraction consumed retry: %+v", task)
				}
			}
		})
	}
}

func TestMediaLibraryDownloadEnabledCacheHitInvalidationDBSwitchAndConcurrency(t *testing.T) {
	setupMediaDownloadTestDB(t)
	embyCfg := saveMediaDownloadConfig(t, MediaServerEmby, "http://emby.invalid", "emby-key")
	jfCfg := saveMediaDownloadConfig(t, MediaServerJellyfin, "http://jellyfin.invalid", "jf-key")

	for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
		task := DbDownloadTask{
			Source:            DownloadSource(kind + "_media"),
			SourceType:        SourceType(kind + "_media"),
			MediaServerID:     "server-1",
			MediaServerItemId: "item-" + string(kind),
			Status:            DownloadStatusPending,
		}
		if err := createDownloadTaskWithDB(db.Db, &task); err != nil {
			t.Fatal(err)
		}
	}

	var configQueries atomic.Int32
	const callback = "test:count_media_server_config_queries"
	if err := db.Db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "media_server_configs" {
			configQueries.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(callback) })

	// Cold cache: single query populates both Emby and Jellyfin; subsequent calls hit cache.
	if tasks := GetPendingDownloadTasks(10); len(tasks) != 2 {
		t.Fatalf("cold cache pending count = %d, want 2", len(tasks))
	}
	if got := configQueries.Load(); got != 1 {
		t.Fatalf("cold cache media_server_configs query count = %d, want 1", got)
	}
	for range 5 {
		if _, err := CountRunnablePendingDownloadTasksExcluding(context.Background(), TransferScopeExclusions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := CountRunnableDownloadingTasks(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := configQueries.Load(); got != 1 {
		t.Fatalf("cache hit should avoid repeat SQL queries, got %d queries", got)
	}

	// UpdateMediaLibraryConfig invalidates cache.
	if err := UpdateMediaLibraryConfig(MediaServerEmby, map[string]any{"enabled": false}); err != nil {
		t.Fatal(err)
	}
	if tasks := GetPendingDownloadTasks(10); len(tasks) != 1 || tasks[0].Source != DownloadSourceJellyfinMedia {
		t.Fatalf("expected only jellyfin runnable after UpdateMediaLibraryConfig, got %+v", tasks)
	}
	if got := configQueries.Load(); got != 2 {
		t.Fatalf("expected 1 reload query after UpdateMediaLibraryConfig, got %d", got)
	}

	// GORM Save (AfterSave hook) invalidates cache.
	embyCfg.Enabled = true
	if err := db.Db.Save(embyCfg).Error; err != nil {
		t.Fatal(err)
	}
	if tasks := GetPendingDownloadTasks(10); len(tasks) != 2 {
		t.Fatalf("expected both sources runnable after Save, got %d", len(tasks))
	}
	if got := configQueries.Load(); got != 3 {
		t.Fatalf("expected 1 reload query after AfterSave, got %d", got)
	}

	// GORM Delete (AfterDelete hook) invalidates cache.
	if err := db.Db.Delete(jfCfg).Error; err != nil {
		t.Fatal(err)
	}
	if tasks := GetPendingDownloadTasks(10); len(tasks) != 1 || tasks[0].Source != DownloadSourceEmbyMedia {
		t.Fatalf("expected only emby runnable after Delete, got %+v", tasks)
	}
	if got := configQueries.Load(); got != 4 {
		t.Fatalf("expected 1 reload query after AfterDelete, got %d", got)
	}

	// InitMediaServerConfig invalidates cache when inserting missing config.
	if err := InitMediaServerConfig(db.Db, MediaServerJellyfin); err != nil {
		t.Fatal(err)
	}
	beforeInitRead := configQueries.Load()
	if tasks := GetPendingDownloadTasks(10); len(tasks) != 1 {
		t.Fatalf("expected 1 runnable task after InitMediaServerConfig (default disabled), got %d", len(tasks))
	}
	if got := configQueries.Load() - beforeInitRead; got != 1 {
		t.Fatalf("expected 1 reload query after InitMediaServerConfig, got %d", got)
	}

	// ResetStaleMediaLibrarySyncRunOnStartup invalidates cache.
	if err := ResetStaleMediaLibrarySyncRunOnStartup(); err != nil {
		t.Fatal(err)
	}
	beforeResetRead := configQueries.Load()
	if _, err := CountRunnableDownloadingTasks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := configQueries.Load() - beforeResetRead; got != 1 {
		t.Fatalf("expected 1 reload query after ResetStaleMediaLibrarySyncRunOnStartup, got %d", got)
	}

	// Explicit InvalidateMediaLibraryDownloadEnabledCache invalidates cache.
	InvalidateMediaLibraryDownloadEnabledCache()
	beforeManualRead := configQueries.Load()
	if _, err := CountRunnableDownloadingTasks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := configQueries.Load() - beforeManualRead; got != 1 {
		t.Fatalf("expected 1 reload query after manual invalidation, got %d", got)
	}

	// Concurrency under -race: concurrent readers and invalidators/updaters.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_, _ = CountRunnablePendingDownloadTasksExcluding(context.Background(), TransferScopeExclusions{})
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 20 {
			_ = UpdateMediaLibraryConfig(MediaServerEmby, map[string]any{"enabled": i%2 == 0})
			InvalidateMediaLibraryDownloadEnabledCache()
		}
	}()
	wg.Wait()

	// DB switch invalidates implicitly because cache is keyed by *gorm.DB pointer.
	firstDB := db.Db
	secondDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "second.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	secondSQLDB, err := secondDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	secondSQLDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		db.Db = firstDB
		_ = secondSQLDB.Close()
	})
	if err := secondDB.AutoMigrate(&DbDownloadTask{}, &MediaServerConfig{}); err != nil {
		t.Fatal(err)
	}
	// Warm cache on firstDB with Emby enabled.
	if err := UpdateMediaLibraryConfig(MediaServerEmby, map[string]any{"enabled": true}); err != nil {
		t.Fatal(err)
	}
	if tasks := GetPendingDownloadTasks(10); len(tasks) != 1 {
		t.Fatalf("expected 1 task on firstDB, got %d", len(tasks))
	}
	// Switch db.Db to secondDB (which has NO enabled MediaServerConfig) without calling Invalidate.
	db.Db = secondDB
	task2 := DbDownloadTask{
		Source:            DownloadSourceEmbyMedia,
		SourceType:        SourceTypeEmbyMedia,
		MediaServerID:     "server-2",
		MediaServerItemId: "item-2",
		Status:            DownloadStatusPending,
	}
	if err := createDownloadTaskWithDB(db.Db, &task2); err != nil {
		t.Fatal(err)
	}
	if tasks := GetPendingDownloadTasks(10); len(tasks) != 0 {
		t.Fatalf("DB switch must not serve stale cache from previous *gorm.DB, got %+v", tasks)
	}
}
