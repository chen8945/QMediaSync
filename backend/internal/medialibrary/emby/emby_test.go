package emby

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestPerformEmbyFullSyncAdvancesIncrementalCursorWithOverlap(t *testing.T) {
	previousDB, previousLogger := db.Db, helpers.AppLogger
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	SetEmbySyncRunning(false)
	t.Cleanup(func() {
		SetEmbySyncRunning(false)
		db.Db, helpers.AppLogger = previousDB, previousLogger
		_ = sqlDB.Close()
	})
	setupSnapshotTestTables(t)
	var scanStarted atomic.Int64
	queries := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/emby/System/Info/Public":
			fmt.Fprint(w, `{"Id":"server-a"}`)
		case "/emby/Users":
			fmt.Fprint(w, `[{"Id":"u","Policy":{"EnableAllFolders":true}}]`)
		case "/emby/Library/MediaFolders":
			fmt.Fprint(w, `{"Items":[{"Id":"lib","Name":"library"}]}`)
		case "/emby/Items":
			cursor := r.URL.Query().Get("MinDateLastSaved")
			if cursor == "" {
				var running models.MediaServerConfig
				if err := conn.First(&running).Error; err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				scanStarted.Store(running.StartedAt)
			}
			queries <- cursor
			fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	config := models.MediaServerConfig{
		MediaServerType: models.MediaServerEmby,
		ServerURL:       server.URL, APIKey: "fixture", SyncEnabled: true, Enabled: true, SyncAllLibraries: true,
		LastSavedCursorAt: 100, LastIncrementalSyncAt: 50,
	}
	if err := conn.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	seedCursor := func(t *testing.T) {
		t.Helper()
		current, err := ReadEmbyConfigSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		// 历史水位属于当前选库身份，不能混入切换配置时的合法重置。
		if _, err := BeginEmbyIndexRead("server-a", current); err != nil {
			t.Fatal(err)
		}
		if err := conn.Model(current).Updates(map[string]any{
			"last_saved_cursor_at":     100,
			"last_incremental_sync_at": 50,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	var fresh models.MediaServerConfig
	for _, test := range []struct {
		name      string
		selection string
		queries   int
	}{
		{name: "empty-selection", selection: `[]`},
		{name: "selected-library-missing", selection: `["missing"]`},
		{name: "some-selected-libraries-missing", selection: `["lib","missing"]`, queries: 1},
	} {
		if !t.Run(test.name, func(t *testing.T) {
			if err := conn.Model(&config).Updates(map[string]any{
				"sync_all_libraries": false,
				"selected_libraries": test.selection,
			}).Error; err != nil {
				t.Fatal(err)
			}
			seedCursor(t)
			if count, err := PerformEmbySync(); err != nil || count != 0 {
				t.Fatalf("incomplete selection full sync: count=%d err=%v", count, err)
			}
			if err := conn.First(&fresh).Error; err != nil {
				t.Fatal(err)
			}
			if len(queries) != test.queries || fresh.LastSavedCursorAt != 100 || fresh.LastIncrementalSyncAt != 50 {
				t.Fatalf("未完整扫描选中媒体库却推进游标或改变扫描范围：queries=%d config=%+v", len(queries), fresh)
			}
			if test.queries > 0 && <-queries != "" {
				t.Fatal("全量扫描意外添加增量过滤")
			}
		}) {
			return
		}
	}
	if err := conn.Model(&config).Update("sync_all_libraries", true).Error; err != nil {
		t.Fatal(err)
	}
	seedCursor(t)
	if count, err := PerformEmbySync(); err != nil || count != 0 {
		t.Fatalf("full sync: count=%d err=%v", count, err)
	}
	if cursor := <-queries; cursor != "" {
		t.Fatalf("全量扫描意外添加增量过滤：%q", cursor)
	}
	if err := conn.First(&fresh).Error; err != nil {
		t.Fatal(err)
	}
	if scanStarted.Load() == 0 || fresh.LastSavedCursorAt != scanStarted.Load() || fresh.LastFullSyncAt == 0 || fresh.LastIncrementalSyncAt != 50 {
		t.Fatalf("全量未保存扫描起点或误写增量完成时间：started=%d config=%+v", scanStarted.Load(), fresh)
	}
	if count, err := PerformEmbyIncrementalSync(); err != nil || count != 0 {
		t.Fatalf("incremental sync: count=%d err=%v", count, err)
	}
	want := time.UnixMilli(scanStarted.Load() - embyIncrementalCursorOverlapMs).UTC().Format(time.RFC3339)
	if cursor := <-queries; cursor != want {
		t.Fatalf("后续增量未保留十分钟重叠：cursor=%q want=%q", cursor, want)
	}
}

func TestPerformMediaLibrarySyncContextCancelsInFlightHTTP(t *testing.T) {
	for _, mode := range []string{"full", "incremental"} {
		t.Run(mode, func(t *testing.T) {
			previousDB, previousLogger := db.Db, helpers.AppLogger
			tempDir := t.TempDir()
			conn, err := gorm.Open(sqlite.Open(fastTestSQLiteDSN(filepath.Join(tempDir, "sync-cancel.db"))), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
			if err != nil {
				t.Fatal(err)
			}
			sqlDB, err := conn.DB()
			if err != nil {
				t.Fatal(err)
			}
			db.Db = conn
			helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
			SetEmbySyncRunning(false)
			t.Cleanup(func() {
				SetEmbySyncRunning(false)
				db.Db, helpers.AppLogger = previousDB, previousLogger
				_ = sqlDB.Close()
			})
			setupSnapshotTestTables(t)

			entered, cancelled := make(chan struct{}), make(chan struct{})
			var enteredOnce, cancelledOnce sync.Once
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/emby/System/Info/Public":
					fmt.Fprint(w, `{"Id":"server-a"}`)
				case "/emby/Users":
					fmt.Fprint(w, `[{"Id":"u","Policy":{"EnableAllFolders":true}}]`)
				case "/emby/Library/MediaFolders":
					fmt.Fprint(w, `{"Items":[{"Id":"lib","Name":"library"}]}`)
				case "/emby/Items":
					enteredOnce.Do(func() { close(entered) })
					<-r.Context().Done()
					cancelledOnce.Do(func() { close(cancelled) })
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)

			config := models.MediaServerConfig{
				MediaServerType:   models.MediaServerEmby,
				ServerURL:         server.URL,
				APIKey:            "fixture",
				SyncEnabled:       true,
				SyncAllLibraries:  true,
				Enabled:           true,
				LastSavedCursorAt: 100,
				LastFullSyncAt:    50,
			}
			if err := conn.Create(&config).Error; err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				var runErr error
				if mode == "full" {
					_, runErr = PerformMediaLibrarySyncContext(ctx, models.MediaServerEmby)
				} else {
					_, runErr = PerformMediaLibraryIncrementalSyncContext(ctx, models.MediaServerEmby)
				}
				done <- runErr
			}()

			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("sync did not enter paged /Items HTTP request")
			}

			cancel()
			select {
			case runErr := <-done:
				if !errors.Is(runErr, context.Canceled) {
					t.Fatalf("sync err = %v, want context.Canceled", runErr)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("PerformMediaLibrarySyncContext did not abort promptly on cancel")
			}
			select {
			case <-cancelled:
			case <-time.After(time.Second):
				t.Fatal("in-flight HTTP request did not observe cancellation")
			}

			var fresh models.MediaServerConfig
			if err := conn.First(&fresh, config.ID).Error; err != nil {
				t.Fatal(err)
			}
			if fresh.IsRunning || fresh.LastSavedCursorAt != 100 || fresh.LastFullSyncAt != 50 {
				t.Fatalf("canceled sync left dirty runtime or advanced cursor: %+v", fresh)
			}
		})
	}
}

func TestManualMediaLibrarySyncLifecycle(t *testing.T) {
	previousDB, previousLogger := db.Db, helpers.AppLogger
	tempDir := t.TempDir()
	conn, err := gorm.Open(sqlite.Open(fastTestSQLiteDSN(filepath.Join(tempDir, "manual-sync.db"))), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	SetEmbySyncRunning(false)
	t.Cleanup(func() {
		_ = StopManualMediaLibrarySync(context.Background())
		manualMediaSyncLifecycle.mu.Lock()
		manualMediaSyncLifecycle.stopped = false
		manualMediaSyncLifecycle.shutdown = false
		manualMediaSyncLifecycle.mu.Unlock()
		SetEmbySyncRunning(false)
		db.Db, helpers.AppLogger = previousDB, previousLogger
		_ = sqlDB.Close()
	})
	setupSnapshotTestTables(t)

	entered, cancelled := make(chan struct{}), make(chan struct{})
	var enteredOnce, cancelledOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/System/Info/Public") {
			enteredOnce.Do(func() { close(entered) })
			<-r.Context().Done()
			cancelledOnce.Do(func() { close(cancelled) })
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)

	config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, ServerURL: server.URL, APIKey: "fixture", SyncEnabled: true, SyncAllLibraries: true, Enabled: true}
	if err := conn.Create(&config).Error; err != nil {
		t.Fatal(err)
	}

	if err := StartManualMediaLibrarySync(models.MediaServerEmby); err != nil {
		t.Fatalf("StartManualMediaLibrarySync() error = %v", err)
	}
	if err := StartManualMediaLibrarySync(models.MediaServerEmby); !errors.Is(err, ErrEmbySyncBusy) {
		t.Fatalf("duplicate manual sync err = %v, want ErrEmbySyncBusy", err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("manual sync did not start HTTP request")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := StopManualMediaLibrarySync(ctx); err != nil {
		t.Fatalf("StopManualMediaLibrarySync() error = %v", err)
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("StopManualMediaLibrarySync() did not cancel manual sync HTTP request")
	}
	if err := StartManualMediaLibrarySync(models.MediaServerEmby); !errors.Is(err, ErrMediaLibraryUnavailable) {
		t.Fatalf("stopped manual sync accepted new task: err=%v", err)
	}

	ResumeManualMediaLibrarySync()
	if err := ShutdownManualMediaLibrarySync(ctx); err != nil {
		t.Fatalf("ShutdownManualMediaLibrarySync() error = %v", err)
	}
	ResumeManualMediaLibrarySync()
	if err := StartManualMediaLibrarySync(models.MediaServerEmby); !errors.Is(err, ErrMediaLibraryUnavailable) {
		t.Fatalf("shutdown manual sync reopened admission: err=%v", err)
	}
}
