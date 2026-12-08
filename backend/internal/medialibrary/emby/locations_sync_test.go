package emby

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestSyncMediaLibrariesPopulatesLocationsJSONEmbyAndJellyfin(t *testing.T) {
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		t.Run(string(kind), func(t *testing.T) {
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
			_ = SetMediaLibrarySyncRunning(kind, false)
			t.Cleanup(func() {
				_ = SetMediaLibrarySyncRunning(kind, false)
				db.Db, helpers.AppLogger = previousDB, previousLogger
				_ = sqlDB.Close()
			})
			setupSnapshotTestTables(t)

			movieID, tvID := "lib-movies", "lib-tv"
			rawMovieID, rawTVID := movieID, tvID
			if kind == models.MediaServerJellyfin {
				movieID = "11111111111111111111111111111111"
				tvID = "22222222222222222222222222222222"
				rawMovieID = "11111111-1111-1111-1111-111111111111"
				rawTVID = "22222222-2222-2222-2222-222222222222"
			}

			var mu sync.RWMutex
			movieLocations := `["/media/movies/","/media/movies","/media/movies2"]`
			tvLocations := `["/media/tv"]`

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.RLock()
				curMovies := movieLocations
				curTV := tvLocations
				mu.RUnlock()
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/System/Ping":
					if kind == models.MediaServerJellyfin {
						fmt.Fprint(w, `"Jellyfin Server"`)
					} else {
						fmt.Fprint(w, "Emby Server")
					}
				case "/System/Info/Public", "/emby/System/Info/Public":
					product := "Emby Server"
					if kind == models.MediaServerJellyfin {
						product = "Jellyfin Server"
					}
					fmt.Fprintf(w, `{"Id":"server-%s","ProductName":%q}`, kind, product)
				case "/Users", "/emby/Users":
					fmt.Fprint(w, `[{"Id":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","Policy":{"EnableAllFolders":true}}]`)
				case "/Library/MediaFolders", "/emby/Library/MediaFolders":
					fmt.Fprintf(w, `{"Items":[{"Id":%q,"Name":"Movies","CollectionType":"movies"},{"Id":%q,"Name":"TV","CollectionType":"tvshows"}]}`, rawMovieID, rawTVID)
				case "/Library/VirtualFolders", "/emby/Library/VirtualFolders":
					fmt.Fprintf(w, `[{"ItemId":%q,"Name":"Movies","CollectionType":"movies","Locations":%s},{"ItemId":%q,"Name":"TV","CollectionType":"tvshows","Locations":%s}]`, rawMovieID, curMovies, rawTVID, curTV)
				case "/Items", "/emby/Items":
					fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)

			config := models.MediaServerConfig{
				MediaServerType:  kind,
				ServerURL:        server.URL,
				APIKey:           "fixture-key",
				Enabled:          true,
				SyncEnabled:      true,
				SyncAllLibraries: true,
			}
			if err := conn.Create(&config).Error; err != nil {
				t.Fatal(err)
			}

			// 1. 媒体库列表拉取刷新（SyncMediaLibrariesCatalogContext）应落库 locations_json。
			libs, err := SyncMediaLibrariesCatalogContext(t.Context(), kind, NewClient(&config))
			if err != nil {
				t.Fatalf("SyncMediaLibrariesCatalogContext() error = %v", err)
			}
			if len(libs) != 2 {
				t.Fatalf("len(libs) = %d, want 2", len(libs))
			}
			assertLocations := func(libID string, want []string) {
				t.Helper()
				var rec models.EmbyLibrary
				if err := conn.Where("media_server_type = ? AND library_id = ?", kind, libID).First(&rec).Error; err != nil {
					t.Fatalf("query library %s failed: %v", libID, err)
				}
				if got := rec.GetLocations(); !reflect.DeepEqual(got, want) {
					t.Fatalf("library %s locations = %v (raw=%s), want %v", libID, got, rec.LocationsJSON, want)
				}
			}
			assertLocations(movieID, []string{"/media/movies", "/media/movies2"})
			assertLocations(tvID, []string{"/media/tv"})

			// 2. 全量同步应同步更新最新的 VirtualFolders locations_json。
			mu.Lock()
			movieLocations = `["/media/movies","/media/movies-4k"]`
			mu.Unlock()
			if _, err := PerformMediaLibrarySyncContext(t.Context(), kind); err != nil {
				t.Fatalf("PerformMediaLibrarySyncContext() error = %v", err)
			}
			assertLocations(movieID, []string{"/media/movies", "/media/movies-4k"})
			assertLocations(tvID, []string{"/media/tv"})

			// 3. 增量同步同样应保持 locations_json 更新。
			mu.Lock()
			tvLocations = `["/media/tv","/media/anime"]`
			mu.Unlock()
			if _, err := PerformMediaLibraryIncrementalSyncContext(t.Context(), kind); err != nil {
				t.Fatalf("PerformMediaLibraryIncrementalSyncContext() error = %v", err)
			}
			assertLocations(tvID, []string{"/media/tv", "/media/anime"})
		})
	}
}
