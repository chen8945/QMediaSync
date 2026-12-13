package emby

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestIsEmbyLibraryRefreshTaskReadyAllowsUnboundConcreteTargetsAndRejectsEmpty(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()

	// 1. 未绑定同步目录但携带明确 library_id 的刷新任务应就绪。
	unboundLib := models.NewPendingEmbyLibraryRefreshTask("lib-movies", "电影", nil, now-models.DefaultEmbyRefreshDebounceMs-5_000, models.EmbyRefreshTarget{
		MediaServerType: models.MediaServerEmby,
		ServerID:        "refresh-test",
	})
	if err := db.Db.Create(unboundLib).Error; err != nil {
		t.Fatal(err)
	}
	ready, reason, err := models.IsEmbyLibraryRefreshTaskReady(unboundLib, now)
	if err != nil || !ready || reason != "ready" {
		t.Fatalf("unbound library task ready=(%v,%q,%v), want (true,ready,nil)", ready, reason, err)
	}

	// 2. 未绑定同步目录但携带明确 item_ids 的刷新任务应就绪。
	unboundItem := models.NewPendingEmbyItemRefreshTask(models.EmbyRefreshTarget{
		MediaServerType:   models.MediaServerEmby,
		ServerID:          "refresh-test",
		TargetType:        models.EmbyRefreshTargetTypeItem,
		ItemID:            "item-501",
		ItemName:          "Avatar",
		FallbackLibraryId: "lib-movies",
	}, 0, now-models.DefaultEmbyRefreshDebounceMs-5_000)
	if err := db.Db.Create(unboundItem).Error; err != nil {
		t.Fatal(err)
	}
	ready, reason, err = models.IsEmbyLibraryRefreshTaskReady(unboundItem, now)
	if err != nil || !ready || reason != "ready" {
		t.Fatalf("unbound item task ready=(%v,%q,%v), want (true,ready,nil)", ready, reason, err)
	}

	// 3. 若同一媒体库还关联了正在同步或下载的已绑定同步目录，未绑定任务同样等待冲突解除。
	if err := db.Db.Create(&models.EmbyLibrarySyncPath{MediaServerType: models.MediaServerEmby, LibraryId: "lib-movies", LibraryName: "电影", SyncPathId: 42}).Error; err != nil {
		t.Fatal(err)
	}
	models.IsStrmSyncTaskActiveFunc = func(syncPathID uint) bool { return syncPathID == 42 }
	ready, reason, err = models.IsEmbyLibraryRefreshTaskReady(unboundLib, now)
	if err != nil || ready || reason != "sync_running" {
		t.Fatalf("unbound library sharing active sync path = (%v,%q,%v), want (false,sync_running,nil)", ready, reason, err)
	}
	ready, reason, err = models.IsEmbyLibraryRefreshTaskReady(unboundItem, now)
	if err != nil || ready || reason != "sync_running" {
		t.Fatalf("unbound item sharing active sync path = (%v,%q,%v), want (false,sync_running,nil)", ready, reason, err)
	}
	models.IsStrmSyncTaskActiveFunc = nil

	// 4. 既没有 sync_path_ids 又缺少具体 library_id / item_ids 的空任务必须拒绝。
	emptyLib := &models.EmbyLibraryRefreshTask{
		MediaServerType: models.MediaServerEmby,
		ServerID:        "refresh-test",
		TaskKey:         "library:",
		LibraryId:       "",
		TargetType:      models.EmbyLibraryRefreshTargetTypeLibrary,
		SyncPathIdsStr:  "[]",
		Status:          models.EmbyLibraryRefreshStatusPending,
		LastEventAt:     now - 20_000,
		RefreshAfterAt:  now - 10_000,
		DeadlineAt:      now + 3_600_000,
	}
	ready, reason, err = models.IsEmbyLibraryRefreshTaskReady(emptyLib, now)
	if err != nil || ready || reason != "empty_sync_paths" {
		t.Fatalf("empty library task = (%v,%q,%v), want (false,empty_sync_paths,nil)", ready, reason, err)
	}

	emptyItem := &models.EmbyLibraryRefreshTask{
		MediaServerType: models.MediaServerEmby,
		ServerID:        "refresh-test",
		TaskKey:         "item:",
		TargetType:      models.EmbyLibraryRefreshTargetTypeItem,
		SyncPathIdsStr:  "[]",
		ItemIdsStr:      "[]",
		Status:          models.EmbyLibraryRefreshStatusPending,
		LastEventAt:     now - 20_000,
		RefreshAfterAt:  now - 10_000,
		DeadlineAt:      now + 3_600_000,
	}
	ready, reason, err = models.IsEmbyLibraryRefreshTaskReady(emptyItem, now)
	if err != nil || ready || reason != "empty_sync_paths" {
		t.Fatalf("empty item task = (%v,%q,%v), want (false,empty_sync_paths,nil)", ready, reason, err)
	}
}

func TestDualTrackRefreshEmbyTier3FindItemByPathHitAndParentDirHit(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	if err := db.Db.AutoMigrate(&models.EmbyLibrary{}); err != nil {
		t.Fatal(err)
	}
	libTV := models.EmbyLibrary{MediaServerType: models.MediaServerEmby, LibraryId: "lib-tv", Name: "剧集"}
	libTV.SetLocations([]string{"/emby/tv"})
	if err := db.Db.Create(&libTV).Error; err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var refreshedCalls []string
	var queriedPaths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/System/Ping":
			fmt.Fprint(w, "Emby Server")
		case r.URL.Path == "/System/Info/Public":
			fmt.Fprint(w, `{"Id":"emby-server-1","ProductName":"Emby Server"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/emby/Items":
			qPath := r.URL.Query().Get("Path")
			mu.Lock()
			queriedPaths = append(queriedPaths, qPath)
			mu.Unlock()
			switch qPath {
			case "/emby/tv/Show/Season 01/S01E01.strm":
				fmt.Fprint(w, `{"Items":[{"Id":"item-ep1","Name":"S01E01","Type":"Episode","Path":"/emby/tv/Show/Season 01/S01E01.strm"}],"TotalRecordCount":1}`)
			case "/emby/tv/Show/Season 01":
				fmt.Fprint(w, `{"Items":[{"Id":"folder-s01","Name":"Season 01","Type":"Folder","Path":"/emby/tv/Show/Season 01"}],"TotalRecordCount":1}`)
			case "/emby/tv/BoundShow/S01E01.strm":
				fmt.Fprint(w, `{"Items":[{"Id":"item-bound","Name":"BoundS01E01","Type":"Episode","Path":"/emby/tv/BoundShow/S01E01.strm"}],"TotalRecordCount":1}`)
			default:
				fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
			}
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/emby/Items/") && strings.HasSuffix(r.URL.Path, "/Refresh"):
			mu.Lock()
			refreshedCalls = append(refreshedCalls, r.URL.Path+"?Recursive="+r.URL.Query().Get("Recursive"))
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	mappingsJSON, _ := json.Marshal([]models.EmbyPathMapping{
		{LocalRoot: "/qms/strm", EmbyRoot: "/emby/all"},
		{LocalRoot: "/qms/strm/tv", EmbyRoot: "/emby/tv"},
	})
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Updates(map[string]any{
		"server_url":         server.URL,
		"path_mappings_json": string(mappingsJSON),
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 1. Track 2 未绑定（sync_path_id == 0）：精确文件命中 FindItemByPath -> 触发非递归 Item 刷新。
	if err := RequestMediaLibraryRefreshByLocalPaths([]string{"/qms/strm/tv/Show/Season 01/S01E01.strm"}); err != nil {
		t.Fatalf("RequestMediaLibraryRefreshByLocalPaths(exact) error = %v", err)
	}
	// 2. Track 2 未绑定（sync_path_id == 0）：新增文件未入库但父目录命中 FindItemByPath -> 触发递归 Folder 刷新。
	if err := RequestMediaLibraryRefreshTargets(0, []models.EmbyRefreshTarget{{
		MediaServerType: models.MediaServerEmby,
		LocalPath:       "/qms/strm/tv/Show/Season 01/S01E02.strm",
	}}); err != nil {
		t.Fatalf("RequestMediaLibraryRefreshTargets(parent) error = %v", err)
	}
	// 3. Track 1 已绑定（sync_path_id > 0）但未建立本地索引 -> Tier 3 同样套用反向路径映射命中 FindItemByPath。
	boundSF := &models.SyncFile{SyncPathId: 10, LocalFilePath: "/qms/strm/tv/BoundShow/S01E01.strm", IsVideo: true}
	boundTarget, err := ResolveMediaLibraryRefreshTarget(models.MediaServerEmby, boundSF)
	if err != nil {
		t.Fatalf("ResolveMediaLibraryRefreshTarget(bound) error = %v", err)
	}
	if boundTarget.TargetType != models.EmbyRefreshTargetTypeItem || boundTarget.ItemID != "item-bound" || boundTarget.FallbackLibraryId != "lib-tv" {
		t.Fatalf("bound Tier 3 target = %+v, want item-bound with lib-tv fallback", boundTarget)
	}

	// 推进防抖时间并执行协调器派发。
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Where("status = ?", models.EmbyLibraryRefreshStatusPending).Update("refresh_after_at", helpers.NowUnixMilli()-1).Error; err != nil {
		t.Fatal(err)
	}
	CheckPendingRefreshTasks()

	mu.Lock()
	gotRefreshes := append([]string(nil), refreshedCalls...)
	gotPaths := append([]string(nil), queriedPaths...)
	mu.Unlock()

	if len(gotRefreshes) != 2 {
		t.Fatalf("refreshedCalls = %v, want 2 targeted item refreshes (exact + parent dir)", gotRefreshes)
	}
	joined := strings.Join(gotRefreshes, ",")
	if !strings.Contains(joined, "/emby/Items/item-ep1/Refresh?Recursive=false") {
		t.Fatalf("missing exact episode refresh in %v", gotRefreshes)
	}
	if !strings.Contains(joined, "/emby/Items/folder-s01/Refresh?Recursive=true") {
		t.Fatalf("missing recursive parent folder refresh in %v", gotRefreshes)
	}
	if strings.Contains(strings.Join(gotPaths, ","), "/qms/strm/") {
		t.Fatalf("FindItemByPath leaked unmapped local path: %v", gotPaths)
	}
}

func TestDualTrackRefreshFindItemMissLocationsJSONLongestPrefixHitEmbyAndJellyfin(t *testing.T) {
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		t.Run(string(kind), func(t *testing.T) {
			setupEmbyRefreshTestDB(t)
			if err := db.Db.AutoMigrate(&models.EmbyLibrary{}); err != nil {
				t.Fatal(err)
			}
			// 停用另一端以免互相干扰。
			if kind == models.MediaServerJellyfin {
				if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("enabled", false).Error; err != nil {
					t.Fatal(err)
				}
			}

			libAllID, libMoviesID, lib4KID, lib4K2ID := "lib-all", "lib-movies", "lib-movies-4k", "lib-movies-4k2"
			if kind == models.MediaServerJellyfin {
				libAllID = "11111111111111111111111111111111"
				libMoviesID = "22222222222222222222222222222222"
				lib4KID = "33333333333333333333333333333333"
				lib4K2ID = "44444444444444444444444444444444"
			}
			for _, seed := range []struct {
				id, name, loc string
			}{
				{libAllID, "全部媒体", "/remote/media"},
				{libMoviesID, "电影", "/remote/media/movies"},
				{lib4KID, "4K 电影", "/remote/media/movies/4k"},
				{lib4K2ID, "4K2 电影", "/remote/media/movies/4k2"},
			} {
				lib := models.EmbyLibrary{MediaServerType: kind, LibraryId: seed.id, Name: seed.name}
				lib.SetLocations([]string{seed.loc})
				if err := db.Db.Create(&lib).Error; err != nil {
					t.Fatal(err)
				}
			}

			var mu sync.Mutex
			var refreshedPaths []string
			var pathQueries atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/System/Ping":
					if kind == models.MediaServerJellyfin {
						fmt.Fprint(w, `"Jellyfin Server"`)
					} else {
						fmt.Fprint(w, "Emby Server")
					}
				case r.URL.Path == "/System/Info/Public":
					product := "Emby Server"
					if kind == models.MediaServerJellyfin {
						product = "Jellyfin Server"
					}
					fmt.Fprintf(w, `{"Id":"server-%s","ProductName":%q}`, kind, product)
				case r.Method == http.MethodGet && (r.URL.Path == "/emby/Items" || r.URL.Path == "/Items"):
					pathQueries.Add(1)
					if kind == models.MediaServerJellyfin {
						t.Errorf("Jellyfin 不应发送 Path 查询: %s", r.URL.RawQuery)
					}
					fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/Refresh"):
					mu.Lock()
					refreshedPaths = append(refreshedPaths, r.URL.Path)
					mu.Unlock()
					w.WriteHeader(http.StatusNoContent)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)

			mappingsJSON, _ := json.Marshal([]models.EmbyPathMapping{
				{LocalRoot: "/qms/media", EmbyRoot: "/remote/media"},
			})
			if kind == models.MediaServerEmby {
				if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Updates(map[string]any{
					"server_url":         server.URL,
					"path_mappings_json": string(mappingsJSON),
				}).Error; err != nil {
					t.Fatal(err)
				}
			} else {
				if err := db.Db.Create(&models.MediaServerConfig{
					MediaServerType:       models.MediaServerJellyfin,
					Enabled:               true,
					RefreshLibraryEnabled: true,
					ServerURL:             server.URL,
					APIKey:                "jf-key",
					PathMappingsJSON:      string(mappingsJSON),
				}).Error; err != nil {
					t.Fatal(err)
				}
			}

			// Brand-new STRM：FindItemByPath 未命中（Jellyfin 直接跳过），应按 locations_json 最长前缀仅刷新 lib-movies-4k。
			if err := RequestMediaLibraryRefreshByLocalPaths([]string{"/qms/media/movies/4k/Dune (2024)/Dune.strm"}); err != nil {
				t.Fatalf("RequestMediaLibraryRefreshByLocalPaths() error = %v", err)
			}

			var tasks []models.EmbyLibraryRefreshTask
			if err := db.Db.Where("media_server_type = ?", kind).Find(&tasks).Error; err != nil {
				t.Fatal(err)
			}
			if len(tasks) != 1 || tasks[0].TargetType != models.EmbyLibraryRefreshTargetTypeLibrary || tasks[0].LibraryId != lib4KID || len(tasks[0].GetSyncPathIds()) != 0 {
				t.Fatalf("tasks = %+v, want single unbound library task for %s", tasks, lib4KID)
			}

			if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Where("id = ?", tasks[0].ID).Update("refresh_after_at", helpers.NowUnixMilli()-1).Error; err != nil {
				t.Fatal(err)
			}
			CheckPendingRefreshTasks()

			mu.Lock()
			gotRefreshes := append([]string(nil), refreshedPaths...)
			mu.Unlock()
			wantPath := "/emby/Items/" + lib4KID + "/Refresh"
			if kind == models.MediaServerJellyfin {
				wantPath = "/Items/" + lib4KID + "/Refresh"
			}
			if len(gotRefreshes) != 1 || gotRefreshes[0] != wantPath {
				t.Fatalf("refreshedPaths = %v, want single targeted library refresh [%s]", gotRefreshes, wantPath)
			}
			if kind == models.MediaServerJellyfin && pathQueries.Load() != 0 {
				t.Fatalf("Jellyfin pathQueries = %d, want 0", pathQueries.Load())
			}

			// 验证已完成状态。
			var after models.EmbyLibraryRefreshTask
			if err := db.Db.First(&after, tasks[0].ID).Error; err != nil || after.Status != models.EmbyLibraryRefreshStatusCompleted {
				t.Fatalf("task status after dispatch = %+v, err=%v, want completed", after, err)
			}
		})
	}
}

func TestDualTrackRefreshZeroMatchSafeSkipNeverFullRefresh(t *testing.T) {
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		t.Run(string(kind), func(t *testing.T) {
			setupEmbyRefreshTestDB(t)
			if err := db.Db.AutoMigrate(&models.EmbyLibrary{}); err != nil {
				t.Fatal(err)
			}
			var logBuf bytes.Buffer
			helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
			if kind == models.MediaServerJellyfin {
				if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("enabled", false).Error; err != nil {
					t.Fatal(err)
				}
			}

			libID := "lib-movies"
			if kind == models.MediaServerJellyfin {
				libID = "22222222222222222222222222222222"
			}
			lib := models.EmbyLibrary{MediaServerType: kind, LibraryId: libID, Name: "电影"}
			lib.SetLocations([]string{"/emby/movies"})
			if err := db.Db.Create(&lib).Error; err != nil {
				t.Fatal(err)
			}

			var refreshCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/System/Ping":
					if kind == models.MediaServerJellyfin {
						fmt.Fprint(w, `"Jellyfin Server"`)
					} else {
						fmt.Fprint(w, "Emby Server")
					}
				case r.URL.Path == "/System/Info/Public":
					product := "Emby Server"
					if kind == models.MediaServerJellyfin {
						product = "Jellyfin Server"
					}
					fmt.Fprintf(w, `{"Id":"server-%s","ProductName":%q}`, kind, product)
				case r.Method == http.MethodGet && (r.URL.Path == "/emby/Items" || r.URL.Path == "/Items"):
					fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
				case r.Method == http.MethodPost:
					refreshCalls.Add(1)
					t.Errorf("零匹配路径绝不能触发任何刷新请求: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNoContent)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)

			mappingsJSON, _ := json.Marshal([]models.EmbyPathMapping{
				{LocalRoot: "/qms/movies", EmbyRoot: "/emby/movies"},
			})
			if kind == models.MediaServerEmby {
				if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Updates(map[string]any{
					"server_url":         server.URL,
					"path_mappings_json": string(mappingsJSON),
				}).Error; err != nil {
					t.Fatal(err)
				}
			} else {
				if err := db.Db.Create(&models.MediaServerConfig{
					MediaServerType:       models.MediaServerJellyfin,
					Enabled:               true,
					RefreshLibraryEnabled: true,
					ServerURL:             server.URL,
					APIKey:                "jf-key",
					PathMappingsJSON:      string(mappingsJSON),
				}).Error; err != nil {
					t.Fatal(err)
				}
			}

			// 测试路径段边界陷阱（/qms/movies2 与 /emby/movies2）以及完全无映射路径。
			unmatchedPaths := []string{"/qms/movies2/Avatar.strm", "/emby/movies2/Avatar.strm", "/outside/random/foo.strm"}
			for _, p := range unmatchedPaths {
				targets, err := ResolveMediaLibraryRefreshTargets(&models.SyncFile{SyncPathId: 0, LocalFilePath: p})
				if err != nil || len(targets) != 0 {
					t.Fatalf("ResolveMediaLibraryRefreshTargets(%q) = (%+v, %v), want empty safe skip", p, targets, err)
				}
			}
			if err := RequestMediaLibraryRefreshByLocalPaths(unmatchedPaths); err != nil {
				t.Fatalf("RequestMediaLibraryRefreshByLocalPaths(unmatched) error = %v", err)
			}
			if err := RequestMediaLibraryRefreshTargets(0, []models.EmbyRefreshTarget{
				{MediaServerType: kind, LocalPaths: unmatchedPaths},
				{MediaServerType: kind, TargetType: models.EmbyRefreshTargetTypeLibrary}, // 空泛目标也必须跳过
			}); err != nil {
				t.Fatalf("RequestMediaLibraryRefreshTargets(0, unmatched) error = %v", err)
			}

			CheckPendingRefreshTasks()

			var taskCount int64
			if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Count(&taskCount).Error; err != nil {
				t.Fatal(err)
			}
			if taskCount != 0 {
				t.Fatalf("zero-match safe skip created %d refresh tasks, want 0", taskCount)
			}
			if refreshCalls.Load() != 0 {
				t.Fatalf("zero-match safe skip issued %d refresh HTTP calls, want 0", refreshCalls.Load())
			}
			if !strings.Contains(logBuf.String(), "刷新已安全跳过") {
				t.Fatalf("expected user-friendly safe-skip log, got: %s", logBuf.String())
			}
		})
	}
}

func TestDualTrackRefreshJellyfinLocalIndexedPathHit(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	if err := db.Db.AutoMigrate(&models.EmbyLibrary{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}

	const (
		jfLibID  = "11111111111111111111111111111111"
		jfItemID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	lib := models.EmbyLibrary{MediaServerType: models.MediaServerJellyfin, LibraryId: jfLibID, Name: "电影"}
	lib.SetLocations([]string{"/jf/movies"})
	if err := db.Db.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(&models.EmbyMediaItem{
		MediaServerType: models.MediaServerJellyfin,
		ServerId:        "jf-server-1",
		ItemId:          jfItemID,
		Name:            "Inception",
		Type:            "Movie",
		LibraryId:       jfLibID,
		Path:            "/jf/movies/Inception/Inception.strm",
	}).Error; err != nil {
		t.Fatal(err)
	}

	var refreshed []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/System/Ping":
			fmt.Fprint(w, `"Jellyfin Server"`)
		case r.URL.Path == "/System/Info/Public":
			fmt.Fprint(w, `{"Id":"jf-server-1","ProductName":"Jellyfin Server"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/Items/"+jfItemID+"/Refresh":
			refreshed = append(refreshed, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected Jellyfin request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	mappingsJSON, _ := json.Marshal([]models.EmbyPathMapping{{LocalRoot: "/qms/movies", EmbyRoot: "/jf/movies"}})
	if err := db.Db.Create(&models.MediaServerConfig{
		MediaServerType:       models.MediaServerJellyfin,
		Enabled:               true,
		RefreshLibraryEnabled: true,
		ServerURL:             server.URL,
		APIKey:                "jf-key",
		PathMappingsJSON:      string(mappingsJSON),
	}).Error; err != nil {
		t.Fatal(err)
	}

	if err := RequestMediaLibraryRefreshByLocalPaths([]string{"/qms/movies/Inception/Inception.strm"}); err != nil {
		t.Fatalf("RequestMediaLibraryRefreshByLocalPaths() error = %v", err)
	}
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Where("status = ?", models.EmbyLibraryRefreshStatusPending).Update("refresh_after_at", helpers.NowUnixMilli()-1).Error; err != nil {
		t.Fatal(err)
	}
	CheckPendingRefreshTasks()

	if len(refreshed) != 1 || refreshed[0] != "/Items/"+jfItemID+"/Refresh" {
		t.Fatalf("refreshed = %v, want single Jellyfin item refresh", refreshed)
	}
}

func TestDualTrackRefreshUnboundItemFailureFallsBackToVerifiedLocationsLibrary(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	if err := db.Db.AutoMigrate(&models.EmbyLibrary{}); err != nil {
		t.Fatal(err)
	}
	lib := models.EmbyLibrary{MediaServerType: models.MediaServerEmby, LibraryId: "lib-tv", Name: "剧集"}
	lib.SetLocations([]string{"/emby/tv"})
	if err := db.Db.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}

	var refreshed []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/System/Ping":
			fmt.Fprint(w, "Emby Server")
		case r.URL.Path == "/System/Info/Public":
			fmt.Fprint(w, `{"Id":"emby-server-1","ProductName":"Emby Server"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/emby/Items/stale-item/Refresh":
			http.NotFound(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/emby/Items/lib-tv/Refresh":
			refreshed = append(refreshed, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	if err := db.Db.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", models.MediaServerEmby).Update("server_url", server.URL).Error; err != nil {
		t.Fatal(err)
	}

	if err := RequestMediaLibraryRefreshTargets(0, []models.EmbyRefreshTarget{{
		MediaServerType:     models.MediaServerEmby,
		ServerID:            "emby-server-1",
		TargetType:          models.EmbyRefreshTargetTypeItem,
		ItemID:              "stale-item",
		ItemName:            "Old Episode",
		FallbackLibraryId:   "lib-tv",
		FallbackLibraryName: "剧集",
	}}); err != nil {
		t.Fatalf("submit unbound item target error = %v", err)
	}
	if err := db.Db.Model(&models.EmbyLibraryRefreshTask{}).Where("status = ?", models.EmbyLibraryRefreshStatusPending).Update("refresh_after_at", helpers.NowUnixMilli()-1).Error; err != nil {
		t.Fatal(err)
	}
	CheckPendingRefreshTasks()

	if len(refreshed) != 1 || refreshed[0] != "/emby/Items/lib-tv/Refresh" {
		t.Fatalf("refreshed = %v, want fallback to verified lib-tv", refreshed)
	}
}
