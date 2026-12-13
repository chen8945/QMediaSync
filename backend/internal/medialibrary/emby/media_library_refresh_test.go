package emby

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestMediaLibraryRefreshScopes(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	testMediaLibraryRefreshScopes(t, db.Db)
}

func TestMediaLibraryRefreshSubmissionSkipsUnavailableConfig(t *testing.T) {
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		for _, state := range []string{"unconfigured", "disabled", "refresh-disabled", "missing-url", "missing-key"} {
			t.Run(string(kind)+"/"+state, func(t *testing.T) {
				setupEmbyRefreshTestDB(t)
				if kind == models.MediaServerJellyfin {
					if err := db.Db.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin, Enabled: true, ServerURL: "http://unused.invalid", APIKey: "fixture", RefreshLibraryEnabled: true}).Error; err != nil {
						t.Fatal(err)
					}
				}
				query := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", kind)
				var err error
				switch state {
				case "unconfigured":
					err = query.Delete(&models.MediaServerConfig{}).Error
				case "disabled":
					err = query.Update("enabled", false).Error
				case "refresh-disabled":
					err = query.Update("refresh_library_enabled", false).Error
				case "missing-url":
					err = query.Update("server_url", "").Error
				case "missing-key":
					err = query.Update("api_key", "").Error
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := RequestMediaLibraryRefreshTargets(10, []models.EmbyRefreshTarget{{MediaServerType: kind, ServerID: "original-server", TargetType: models.EmbyRefreshTargetTypeLibrary, FallbackLibraryId: "library"}}); err != nil {
					t.Fatalf("unavailable refresh config should be skipped: %v", err)
				}
				var count int64
				if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Count(&count).Error; err != nil || count != 0 {
					t.Fatalf("disabled/unconfigured endpoint received refresh: count=%d err=%v", count, err)
				}
			})
		}
	}
}

func TestMediaLibraryRefreshOfflineIdentityRequiresMatchingConnection(t *testing.T) {
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		t.Run(string(kind), func(t *testing.T) {
			setupEmbyRefreshTestDB(t)
			if err := db.Db.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyIndexState{}); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "offline", http.StatusServiceUnavailable) }))
			t.Cleanup(server.Close)
			if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("enabled", false).Error; err != nil {
				t.Fatal(err)
			}
			if kind == models.MediaServerEmby {
				if err := db.Db.Where("media_server_type = ?", models.MediaServerEmby).Delete(&models.MediaServerConfig{}).Error; err != nil {
					t.Fatal(err)
				}
			}
			row := &models.MediaServerConfig{MediaServerType: kind, Enabled: true, ServerURL: server.URL, APIKey: "key", RefreshLibraryEnabled: true}
			if err := db.Db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			config, err := models.ReadMediaLibraryConfigSnapshot(kind)
			if err != nil {
				t.Fatal(err)
			}
			state := models.EmbyIndexState{MediaServerType: kind, ServerID: "original-server", ServerConfigKey: models.EmbyServerConfigIdentity(config)}
			if err := db.Db.Create(&state).Error; err != nil {
				t.Fatal(err)
			}
			targets, err := ResolveMediaLibraryRefreshTargets(nil)
			if err != nil || len(targets) != 1 || targets[0].MediaServerType != kind || targets[0].ServerID != "original-server" {
				t.Fatalf("lost known offline identity: %+v err=%v", targets, err)
			}
			if err := db.Db.Model(&state).Update("server_config_key", "previous-connection").Error; err != nil {
				t.Fatal(err)
			}
			targets, err = ResolveMediaLibraryRefreshTargets(nil)
			if err == nil || len(targets) != 0 {
				t.Fatalf("adopted old connection identity: %+v err=%v", targets, err)
			}
		})
	}
}

func testMediaLibraryRefreshScopes(t *testing.T, conn *gorm.DB) {
	t.Helper()
	if err := conn.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyIndexState{}, &models.EmbyMediaItem{}, &models.EmbyMediaSyncFile{}, &models.EmbyLibrarySyncPath{}, &models.EmbyLibraryRefreshTask{}); err != nil {
		t.Fatal(err)
	}
	now := helpers.NowUnixMilli()
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		if err := conn.Create(&models.EmbyLibrarySyncPath{MediaServerType: kind, SyncPathId: 10, LibraryId: "shared-library", LibraryName: string(kind)}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&models.EmbyMediaItem{MediaServerType: kind, ServerId: "same-server-id", ItemId: "shared-item", Type: "Movie", LibraryId: "shared-library"}).Error; err != nil {
			t.Fatal(err)
		}
		target := models.EmbyRefreshTarget{MediaServerType: kind, ServerID: "same-server-id", TargetType: models.EmbyRefreshTargetTypeItem, ItemID: "shared-item"}
		if err := models.UpsertEmbyItemRefreshTaskWithDB(conn, target, 10, now); err != nil {
			t.Fatal(err)
		}
		if err := models.UpsertEmbyLibraryRefreshTaskWithDB(conn, "shared-library", string(kind), 10, now, target); err != nil {
			t.Fatal(err)
		}
		var regrouped bool
		if err := models.ReconcilePendingEmbyRefreshTasksWithDB(conn, now, &regrouped, target); err != nil {
			t.Fatal(err)
		}
	}
	old := models.EmbyRefreshTarget{MediaServerType: models.MediaServerEmby, ServerID: "old-instance", TargetType: models.EmbyRefreshTargetTypeItem, ItemID: "shared-item"}
	if err := models.UpsertEmbyItemRefreshTaskWithDB(conn, old, 10, now); err != nil {
		t.Fatal(err)
	}
	var tasks []models.EmbyLibraryRefreshTask
	if err := conn.Order("id").Find(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 5 {
		t.Fatalf("tasks=%d, want distinct kind and instance identities", len(tasks))
	}
	for _, task := range tasks {
		if task.ServerID == "old-instance" {
			if task.Status != models.EmbyLibraryRefreshStatusPending {
				t.Fatal("new instance absorbed the original pending task")
			}
			continue
		}
		if task.TargetType == models.EmbyLibraryRefreshTargetTypeLibrary && task.LibraryName != string(task.MediaServerType) {
			t.Fatalf("library name crossed endpoints: %+v", task)
		}
		if task.TargetType == models.EmbyLibraryRefreshTargetTypeItem && task.Status != models.EmbyLibraryRefreshStatusCancelled {
			t.Fatal("same endpoint library did not absorb its item")
		}
	}
}

func TestMediaLibraryRefreshExecutesOtherEndpointWhileOneIsSlow(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	const libraryID = "11111111111111111111111111111111"
	entered, release, jellyfinDone := make(chan struct{}), make(chan struct{}), make(chan struct{}, 2)
	var calls atomic.Int32
	embyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/System/Info/Public") {
			fmt.Fprint(w, `{"Id":"original-server","ProductName":"Emby Server"}`)
			return
		}
		if r.Method == http.MethodPost {
			calls.Add(1)
			close(entered)
			<-release
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(embyServer.Close)
	jellyfinServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/System/Info/Public") {
			fmt.Fprint(w, `{"Id":"original-server","ProductName":"Jellyfin Server"}`)
			return
		}
		if r.Method == http.MethodPost {
			jellyfinDone <- struct{}{}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(jellyfinServer.Close)
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("server_url", embyServer.URL).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(&models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin, Enabled: true, ServerURL: jellyfinServer.URL, APIKey: "test-key", RefreshLibraryEnabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		task := models.NewPendingEmbyLibraryRefreshTask(libraryID, string(kind), []uint{10}, helpers.NowUnixMilli()-20_000, models.EmbyRefreshTarget{MediaServerType: kind, ServerID: "original-server"})
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}
	InitRefreshCoordinator()
	t.Cleanup(StopRefreshCoordinator)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("slow endpoint did not start")
	}
	select {
	case <-jellyfinDone:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("slow Emby endpoint blocked Jellyfin")
	}
	next := models.NewPendingEmbyLibraryRefreshTask("22222222222222222222222222222222", "new Jellyfin event", []uint{10}, helpers.NowUnixMilli()-20_000, models.EmbyRefreshTarget{MediaServerType: models.MediaServerJellyfin, ServerID: "original-server"})
	if err := db.Db.Create(next).Error; err != nil {
		close(release)
		t.Fatal(err)
	}
	TriggerRefreshCheck()
	select {
	case <-jellyfinDone:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("new Jellyfin event waited for slow Emby")
	}
	close(release)
	StopRefreshCoordinator()
	if calls.Load() != 1 {
		t.Fatal("same endpoint executed concurrently")
	}
}

func TestMediaLibraryRefreshRetainsDisabledAndRejectsChangedIdentity(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	task := models.NewPendingEmbyLibraryRefreshTask("lib", "library", []uint{10}, helpers.NowUnixMilli()-20_000, models.EmbyRefreshTarget{MediaServerType: models.MediaServerEmby, ServerID: "old-instance"})
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	CheckPendingRefreshTasks()
	assertNoScheduledEmbyRefreshCheck(t)
	if err := db.Db.First(task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if task.Status != models.EmbyLibraryRefreshStatusPending || task.LastCheckedAt != 0 {
		t.Fatal("disabled endpoint consumed pending work")
	}
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	CheckPendingRefreshTasks()
	if err := db.Db.First(task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if task.Status != models.EmbyLibraryRefreshStatusCancelled || !strings.Contains(task.Error, "服务器已变更") {
		t.Fatalf("changed instance accepted: %+v", task)
	}
	legacy := models.NewPendingEmbyLibraryRefreshTask("legacy", "legacy", []uint{10}, helpers.NowUnixMilli()-20_000)
	if err := db.Db.Create(legacy).Error; err != nil {
		t.Fatal(err)
	}
	CheckPendingRefreshTasks()
	if err := db.Db.First(legacy, legacy.ID).Error; err != nil {
		t.Fatal(err)
	}
	if legacy.Status != models.EmbyLibraryRefreshStatusCancelled || legacy.ServerID != "" {
		t.Fatal("unproven legacy identity was rebound")
	}
}

func TestMediaLibraryRefreshRetriesWithCurrentConnectionForSameServer(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/System/Info/Public") {
			fmt.Fprint(w, `{"Id":"refresh-test","ProductName":"Emby Server"}`)
			return
		}
		if r.Method != http.MethodPost || r.URL.Query().Get("api_key") != "rotated-key" {
			http.Error(w, "wrong current credentials", http.StatusUnauthorized)
			return
		}
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	task := models.NewPendingEmbyLibraryRefreshTask("lib", "library", []uint{10}, helpers.NowUnixMilli()-20_000, models.EmbyRefreshTarget{MediaServerType: models.MediaServerEmby, ServerID: "refresh-test"})
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Updates(map[string]any{"server_url": server.URL, "api_key": "rotated-key"}).Error; err != nil {
		t.Fatal(err)
	}
	CheckPendingRefreshTasks()
	if err := db.Db.First(task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || task.Status != models.EmbyLibraryRefreshStatusCompleted || task.ServerID != "refresh-test" {
		t.Fatalf("same server current connection rejected: calls=%d task=%+v", calls.Load(), task)
	}
}

func TestMediaLibraryRefreshDisableDuringBatchRetainsRemainingWork(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/System/Info/Public") {
			fmt.Fprint(w, `{"Id":"refresh-test","ProductName":"Emby Server"}`)
			return
		}
		if r.Method == http.MethodPost {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("server_url", server.URL).Error; err != nil {
		t.Fatal(err)
	}
	task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{MediaServerType: models.MediaServerEmby, ServerID: "refresh-test", ItemID: "101"}, 10, helpers.NowUnixMilli()-20_000)
	task.SetItemIds([]string{"101", "102"})
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- refreshEmbyLibraryTask(task) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("batch did not start")
	}
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Updates(map[string]any{"enabled": false, "path_mappings_json": "{broken"}).Error; err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || task.Status != models.EmbyLibraryRefreshStatusPending || task.Error != "" {
		t.Fatalf("disabled batch consumed work: calls=%d task=%+v", calls.Load(), task)
	}
}

func TestMediaLibraryRefreshRejectsStaleIndexedTargets(t *testing.T) {
	for _, targetKind := range []string{"item", "sibling", "library"} {
		t.Run(targetKind, func(t *testing.T) {
			setupEmbyRefreshTestDB(t)
			var refreshes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					refreshes.Add(1)
				}
				fmt.Fprint(w, `{"Id":"server-b","ProductName":"Emby Server"}`)
			}))
			t.Cleanup(server.Close)
			if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("server_url", server.URL).Error; err != nil {
				t.Fatal(err)
			}
			sf := createEmbyRefreshSyncFile(t, 10, "/remote/movie", "movie.mkv", "new-item")
			if err := db.Db.Create(&models.EmbyIndexState{MediaServerType: models.MediaServerEmby, ServerID: "server-a"}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Create(&models.EmbyLibrarySyncPath{MediaServerType: models.MediaServerEmby, SyncPathId: 10, LibraryId: "old-library"}).Error; err != nil {
				t.Fatal(err)
			}
			if targetKind != "library" {
				relationFile := sf
				if targetKind == "sibling" {
					relationFile = createEmbyRefreshSyncFile(t, 10, sf.RemoteDirPath, "old.mkv", "old-sibling")
				}
				item := models.EmbyMediaItem{MediaServerType: models.MediaServerEmby, ServerId: "server-a", ItemId: "old-item", Type: "Episode", SeasonId: "old-season", LibraryId: "old-library"}
				if err := db.Db.Create(&item).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Db.Create(&models.EmbyMediaSyncFile{MediaServerType: models.MediaServerEmby, SyncPathId: 10, SyncFileId: relationFile.ID, EmbyItemId: item.ItemId}).Error; err != nil {
					t.Fatal(err)
				}
			} else {
				sf.LocalFilePath = ""
			}
			targets, err := ResolveMediaLibraryRefreshTargets(sf)
			if err == nil || len(targets) != 0 {
				t.Fatalf("stale index was rebound: targets=%+v err=%v", targets, err)
			}
			target, err := ResolveMediaLibraryRefreshTarget(models.MediaServerEmby, sf)
			if err != nil {
				t.Fatal(err)
			}
			if targetKind != "library" && target.ServerID != "server-a" {
				t.Fatalf("original item identity lost: %+v", target)
			}
			submitErr := RequestMediaLibraryRefreshTargets(10, []models.EmbyRefreshTarget{target})
			if targetKind == "library" && submitErr == nil {
				t.Fatal("unproven library target was accepted")
			}
			if targetKind != "library" && submitErr != nil {
				t.Fatalf("original target was not retained: %v", submitErr)
			}
			var count int64
			if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if targetKind == "library" {
				if count != 0 {
					t.Fatalf("created %d tasks for unproven library", count)
				}
				return
			}
			var task models.EmbyLibraryRefreshTask
			if count != 1 || db.Db.First(&task).Error != nil || task.ServerID != "server-a" {
				t.Fatalf("lost original target: count=%d task=%+v", count, task)
			}
			if err := db.Db.Model(&task).Update("refresh_after_at", helpers.NowUnixMilli()-1).Error; err != nil {
				t.Fatal(err)
			}
			CheckPendingRefreshTasks()
			if err := db.Db.First(&task, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if task.Status != models.EmbyLibraryRefreshStatusCancelled || task.ServerID != "server-a" || refreshes.Load() != 0 {
				t.Fatalf("stale target reached replacement server: %+v refreshes=%d", task, refreshes.Load())
			}
		})
	}
}

func TestMediaLibraryRefreshPreservesOriginalFallbackAfterIndexSwitch(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	if err := db.Db.Create(&models.EmbyIndexState{MediaServerType: models.MediaServerEmby, ServerID: "server-b"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(&models.EmbyLibrarySyncPath{MediaServerType: models.MediaServerEmby, SyncPathId: 10, LibraryId: "new-library"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(&models.EmbyMediaItem{MediaServerType: models.MediaServerEmby, ServerId: "server-b", ItemId: "shared-item", LibraryId: "new-library"}).Error; err != nil {
		t.Fatal(err)
	}
	task := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{MediaServerType: models.MediaServerEmby, ServerID: "server-a", ItemID: "shared-item", FallbackLibraryId: "old-library", FallbackLibraryName: "old library"}, 10, helpers.NowUnixMilli())
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.ReconcilePendingEmbyRefreshTasks(helpers.NowUnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if task.ServerID != "server-a" || task.FallbackLibraryId != "old-library" || task.FallbackLibraryName != "old library" {
		t.Fatalf("original fallback was replaced: %+v", task)
	}
}
