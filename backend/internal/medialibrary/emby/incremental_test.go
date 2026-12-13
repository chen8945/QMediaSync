package emby

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestBuildMinDateLastSavedSubtractsOverlapWithoutNegativeTime(t *testing.T) {
	tests := []struct {
		name      string
		cursorMs  int64
		overlapMs int64
		want      string
	}{
		{name: "正常毫秒游标回退十分钟(600_000ms)", cursorMs: 1_782_698_400_000, overlapMs: embyIncrementalCursorOverlapMs, want: "2026-06-29T01:50:00Z"},
		{name: "含亚秒毫秒游标扣减600_000ms后输出整秒RFC3339", cursorMs: 1_782_698_400_789, overlapMs: embyIncrementalCursorOverlapMs, want: "2026-06-29T01:50:00Z"},
		{name: "初始游标不产生负时间", cursorMs: 0, overlapMs: embyIncrementalCursorOverlapMs, want: "1970-01-01T00:00:00Z"},
		{name: "小于overlap毫秒的游标归零", cursorMs: 300_000, overlapMs: embyIncrementalCursorOverlapMs, want: "1970-01-01T00:00:00Z"},
		{name: "负overlap被钳制为0不前移游标", cursorMs: 1_782_698_400_000, overlapMs: -1000, want: "2026-06-29T02:00:00Z"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildMinDateLastSaved(tt.cursorMs, tt.overlapMs)
			if got != tt.want {
				t.Fatalf("buildMinDateLastSaved(%d, %d) = %q, want %q", tt.cursorMs, tt.overlapMs, got, tt.want)
			}
		})
	}
}

func TestPerformEmbyIncrementalSyncUsesMinDateLastSavedAndAdvancesCursor(t *testing.T) {
	oldDB, oldLogger := db.Db, helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb
	t.Cleanup(func() {
		SetEmbySyncRunning(false)
		if sqlDB, err := testDb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.Db, helpers.AppLogger = oldDB, oldLogger
	})
	SetEmbySyncRunning(false)
	setupSnapshotTestTables(t)

	if err := db.Db.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyLibrary{}, &models.EmbyMediaItem{}, &models.EmbyMediaSyncFile{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}

	var capturedMinDateLastSaved string
	var capturedSortBy string
	var capturedSortOrder string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/emby/System/Info/Public":
			fmt.Fprint(w, `{ "Id": "server-a" }`)
		case "/emby/Library/MediaFolders":
			fmt.Fprint(w, `{"Items":[{"Id":"lib-a","Name":"电影"}]}`)
		case "/emby/Items":
			capturedMinDateLastSaved = r.URL.Query().Get("MinDateLastSaved")
			capturedSortBy = r.URL.Query().Get("SortBy")
			capturedSortOrder = r.URL.Query().Get("SortOrder")
			fmt.Fprint(w, `{"TotalRecordCount":0,"Items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	const initialCursorMs = int64(1_782_698_400_000)
	if err := db.Db.Create(&models.MediaServerConfig{
		MediaServerType:   models.MediaServerEmby,
		ServerURL:         server.URL,
		APIKey:            "test-key",
		SyncEnabled:       true,
		Enabled:           true,
		SyncCron:          "0 * * * *",
		SyncAllLibraries:  true,
		LastSavedCursorAt: initialCursorMs,
	}).Error; err != nil {
		t.Fatalf("创建 EmbyConfig 失败: %v", err)
	}

	result, err := PerformEmbyIncrementalSync()
	if err != nil {
		t.Fatalf("PerformEmbyIncrementalSync() error = %v", err)
	}
	if result != 0 {
		t.Fatalf("result = %d, want 0", result)
	}
	if capturedMinDateLastSaved != "2026-06-29T01:50:00Z" {
		t.Fatalf("MinDateLastSaved = %q, want 2026-06-29T01:50:00Z", capturedMinDateLastSaved)
	}
	if capturedSortBy != "DateLastSaved" || capturedSortOrder != "Descending" {
		t.Fatalf("SortBy/SortOrder = %q/%q, want DateLastSaved/Descending", capturedSortBy, capturedSortOrder)
	}

	fresh, err := models.GetEmbyConfigFromDB()
	if err != nil {
		t.Fatalf("GetEmbyConfigFromDB() error = %v", err)
	}
	if fresh.LastSavedCursorAt <= initialCursorMs {
		t.Fatalf("LastSavedCursorAt = %d, want greater than %d", fresh.LastSavedCursorAt, initialCursorMs)
	}
	if fresh.LastIncrementalSyncAt == 0 || fresh.LastSyncedAt == 0 {
		t.Fatalf("增量同步完成时间未更新: %+v", fresh)
	}
}

func TestPerformEmbyIncrementalSyncDoesNotAdvanceCursorWhenSelectedLibrariesIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name        string
		selection   string
		wantQueries int
	}{
		{name: "empty-selection", selection: `[]`, wantQueries: 0},
		{name: "selected-library-missing", selection: `["missing"]`, wantQueries: 0},
		{name: "some-selected-libraries-missing", selection: `["lib-a","missing"]`, wantQueries: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldDB, oldLogger := db.Db, helpers.AppLogger
			helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
			testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
			if err != nil {
				t.Fatalf("打开测试数据库失败: %v", err)
			}
			db.Db = testDb
			t.Cleanup(func() {
				SetEmbySyncRunning(false)
				if sqlDB, err := testDb.DB(); err == nil {
					_ = sqlDB.Close()
				}
				db.Db, helpers.AppLogger = oldDB, oldLogger
			})
			SetEmbySyncRunning(false)
			setupSnapshotTestTables(t)

			if err := db.Db.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyLibrary{}, &models.EmbyMediaItem{}, &models.EmbyMediaSyncFile{}); err != nil {
				t.Fatalf("迁移测试表失败: %v", err)
			}

			var itemQueries int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/emby/System/Info/Public":
					fmt.Fprint(w, `{ "Id": "server-a" }`)
				case "/emby/Library/MediaFolders":
					fmt.Fprint(w, `{"Items":[{"Id":"lib-a","Name":"电影"}]}`)
				case "/emby/Items":
					itemQueries++
					fmt.Fprint(w, `{"TotalRecordCount":0,"Items":[]}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			const initialCursorMs = int64(1_782_698_400_000)
			cfg := &models.MediaServerConfig{
				MediaServerType:   models.MediaServerEmby,
				ServerURL:         server.URL,
				APIKey:            "test-key",
				SyncEnabled:       true,
				Enabled:           true,
				SyncCron:          "0 * * * *",
				SyncAllLibraries:  false,
				SelectedLibraries: tc.selection,
				LastSavedCursorAt: initialCursorMs,
			}
			if err := db.Db.Create(cfg).Error; err != nil {
				t.Fatalf("创建 EmbyConfig 失败: %v", err)
			}
			if err := db.Db.Model(cfg).Updates(map[string]any{
				"sync_all_libraries":   false,
				"selected_libraries":   tc.selection,
				"last_saved_cursor_at": initialCursorMs,
			}).Error; err != nil {
				t.Fatalf("更新 EmbyConfig 失败: %v", err)
			}
			// 预置当前配置对应的索引身份，避免将合法的配置切换重置误判为本用例目标。
			snapshot, err := ReadEmbyConfigSnapshot()
			if err != nil {
				t.Fatalf("读取配置快照失败: %v", err)
			}
			if _, err := BeginEmbyIndexRead("server-a", snapshot); err != nil {
				t.Fatalf("初始化索引版本失败: %v", err)
			}
			if err := db.Db.Model(cfg).Update("last_saved_cursor_at", initialCursorMs).Error; err != nil {
				t.Fatalf("回写初始游标失败: %v", err)
			}

			if _, err := PerformEmbyIncrementalSync(); err != nil {
				t.Fatalf("PerformEmbyIncrementalSync() error = %v", err)
			}
			if itemQueries != tc.wantQueries {
				t.Fatalf("itemQueries = %d, want %d", itemQueries, tc.wantQueries)
			}

			fresh, err := models.GetEmbyConfigFromDB()
			if err != nil {
				t.Fatalf("GetEmbyConfigFromDB() error = %v", err)
			}
			if fresh.LastSavedCursorAt != initialCursorMs {
				t.Fatalf("选库不完整时不应推进增量游标: got=%d want=%d", fresh.LastSavedCursorAt, initialCursorMs)
			}
		})
	}
}
