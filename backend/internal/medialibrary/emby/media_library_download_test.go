package emby

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

const mediaDownloadTestItem = "11111111111111111111111111111111"
const mediaDownloadTestUser = "22222222222222222222222222222222"

func setupMediaDownloadTestDB(t *testing.T) {
	t.Helper()
	oldDB := db.Db
	setupQueueStatusTestDB(t)
	sqlDB, err := db.Db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.Close(); db.Db = oldDB })
	if err := db.Db.AutoMigrate(&models.MediaServerConfig{}); err != nil {
		t.Fatal(err)
	}
}

func saveMediaDownloadConfig(t *testing.T, kind models.MediaServerType, address, key string) *models.MediaServerConfig {
	t.Helper()
	config := &models.MediaServerConfig{MediaServerType: kind, Enabled: true, ServerURL: address, APIKey: key}
	if err := db.Db.Create(config).Error; err != nil {
		t.Fatal(err)
	}
	return config
}

func mediaDownloadTestServer(t *testing.T, kind models.MediaServerType, serverID, key string, status int, body string, allowPlayback bool, playbackCalls *atomic.Int32) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix, product := "/emby", "Emby Server"
		if kind == models.MediaServerJellyfin {
			prefix, product = "", "Jellyfin Server"
		}
		if r.URL.Path == "/System/Info/Public" {
			fmt.Fprintf(w, `{"Id":%q,"ProductName":%q}`, serverID, product)
			return
		}
		if r.URL.Path == "/System/Ping" {
			fmt.Fprintf(w, "%q", product)
			return
		}
		if kind == models.MediaServerJellyfin {
			if !strings.Contains(r.Header.Get("Authorization"), `Token="`+key+`"`) || r.URL.Query().Has("api_key") {
				t.Errorf("Jellyfin authentication not native")
			}
		} else if r.URL.Query().Get("api_key") != key {
			t.Errorf("Emby authentication mismatch")
		}
		switch r.URL.Path {
		case prefix + "/Users":
			fmt.Fprintf(w, `[{"Id":"reader","Policy":{"EnableAllFolders":true,"EnableMediaPlayback":false}},{"Id":%q,"Policy":{"EnableAllFolders":true,"EnableMediaPlayback":%t}}]`, mediaDownloadTestUser, allowPlayback)
		case prefix + "/Users/" + mediaDownloadTestUser + "/Items/" + mediaDownloadTestItem, prefix + "/Items/" + mediaDownloadTestItem:
			fmt.Fprintf(w, `{"Id":%q,"Type":"Movie"}`, mediaDownloadTestItem)
		case prefix + "/Items/" + mediaDownloadTestItem + "/PlaybackInfo":
			playbackCalls.Add(1)
			var values map[string]any
			if err := json.NewDecoder(r.Body).Decode(&values); err != nil || values["UserId"] != mediaDownloadTestUser || len(values) != 1 {
				t.Errorf("incorrect playback user or unexpected playback options: %v", values)
			}
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func mediaDownloadPendingTask(t *testing.T, kind models.MediaServerType) models.DbDownloadTask {
	t.Helper()
	var task models.DbDownloadTask
	if err := db.Db.Where("source = ? AND status = ?", models.DownloadSource(kind+"_media"), models.DownloadStatusPending).First(&task).Error; err != nil {
		t.Fatal(err)
	}
	return task
}

func TestMediaDownloadDeduplicationKeepsProductAndServerIdentity(t *testing.T) {
	setupMediaDownloadTestDB(t)
	emby := saveMediaDownloadConfig(t, models.MediaServerEmby, "http://emby.invalid", "key")
	jellyfin := saveMediaDownloadConfig(t, models.MediaServerJellyfin, "http://jellyfin.invalid", "key")
	for _, config := range []*models.MediaServerConfig{emby, jellyfin} {
		if err := models.AddDownloadTaskFromMediaLibrary(config, "server-1", mediaDownloadTestItem, "movie"); err != nil {
			t.Fatal(err)
		}
	}
	if err := models.AddDownloadTaskFromMediaLibrary(emby, "server-1", mediaDownloadTestItem, "movie"); !errors.Is(err, models.ErrActiveDownloadTaskExists) {
		t.Fatalf("duplicate: %v", err)
	}
	if err := models.AddDownloadTaskFromMediaLibrary(emby, "server-2", mediaDownloadTestItem, "new server"); err != nil {
		t.Fatal(err)
	}
	var tasks []models.DbDownloadTask
	db.Db.Find(&tasks)
	if len(tasks) != 3 {
		t.Fatalf("different media server types must not share queue target: configs=%d/%d tasks=%+v", emby.ID, jellyfin.ID, tasks)
	}
	for _, task := range tasks {
		if task.RemoteDownloadUrl != "" || task.MediaServerID == "" || task.MediaServerItemId != mediaDownloadTestItem {
			t.Fatalf("new task must store identity without a credential URL: %+v", task)
		}
	}
}

func TestMediaDownloadUsesCurrentConnectionOnlyForOriginalServer(t *testing.T) {
	for _, serverID := range []string{"original", "replacement"} {
		t.Run(serverID, func(t *testing.T) {
			setupMediaDownloadTestDB(t)
			config := saveMediaDownloadConfig(t, models.MediaServerJellyfin, "http://old.invalid", "old-key")
			if err := models.AddDownloadTaskFromMediaLibrary(config, "original", mediaDownloadTestItem, "movie"); err != nil {
				t.Fatal(err)
			}
			task := mediaDownloadPendingTask(t, models.MediaServerJellyfin)
			var calls atomic.Int32
			server := mediaDownloadTestServer(t, models.MediaServerJellyfin, serverID, "new-key", 200,
				`{"MediaSources":[{"MediaStreams":[{"Type":"Video","Codec":"h264"}]}]}`, true, &calls)
			if err := models.UpdateMediaLibraryConfig(models.MediaServerJellyfin, map[string]any{"server_url": server.URL, "api_key": "new-key"}); err != nil {
				t.Fatal(err)
			}
			if serverID == "original" {
				current, _ := models.ReadMediaLibraryConfigSnapshot(models.MediaServerJellyfin)
				if err := models.AddDownloadTaskFromMediaLibrary(current, "original", mediaDownloadTestItem, "movie"); !errors.Is(err, models.ErrActiveDownloadTaskExists) {
					t.Fatalf("rotated URL/key must retain deduplication: %v", err)
				}
			}
			task.Download()
			wantStatus, wantCalls := models.DownloadStatusFailed, int32(0)
			if serverID == "original" {
				wantStatus, wantCalls = models.DownloadStatusCompleted, 1
			}
			if task.Status != wantStatus || calls.Load() != wantCalls || task.MediaServerID != "original" {
				t.Fatalf("status=%v calls=%d original=%s error=%s", task.Status, calls.Load(), task.MediaServerID, task.Error)
			}
		})
	}
}

func TestMediaDownloadErrorsAndMissingPlaybackPermissionNeverComplete(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		allow  bool
	}{
		{"unauthorized", 401, "", true}, {"forbidden", 403, "", true}, {"missing", 404, "", true}, {"server", 500, "", true},
		{"bad JSON", 200, "<html>error</html>", true}, {"no stream", 200, `{"MediaSources":[]}`, true},
		{"playback disabled", 200, `{"MediaSources":[]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupMediaDownloadTestDB(t)
			var calls atomic.Int32
			server := mediaDownloadTestServer(t, models.MediaServerEmby, "original", "key", tc.status, tc.body, tc.allow, &calls)
			config := saveMediaDownloadConfig(t, models.MediaServerEmby, server.URL, "key")
			if err := models.AddDownloadTaskFromMediaLibrary(config, "original", mediaDownloadTestItem, "movie"); err != nil {
				t.Fatal(err)
			}
			task := mediaDownloadPendingTask(t, models.MediaServerEmby)
			task.Download()
			if task.Status != models.DownloadStatusFailed || task.Error == "" || !tc.allow && calls.Load() != 0 {
				t.Fatalf("status=%v calls=%d error=%s", task.Status, calls.Load(), task.Error)
			}
		})
	}
}

func TestMediaDownloadDisabledEndpointKeepsPendingAndRetryCount(t *testing.T) {
	setupMediaDownloadTestDB(t)
	var calls atomic.Int32
	server := mediaDownloadTestServer(t, models.MediaServerEmby, "original", "key", 200,
		`{"MediaSources":[{"MediaStreams":[{"Type":"Video","Codec":"h264"}]}]}`, true, &calls)
	emby := saveMediaDownloadConfig(t, models.MediaServerEmby, server.URL, "key")
	jellyfin := saveMediaDownloadConfig(t, models.MediaServerJellyfin, "http://jellyfin.invalid", "key")
	for _, config := range []*models.MediaServerConfig{emby, jellyfin} {
		if err := models.AddDownloadTaskFromMediaLibrary(config, "original", mediaDownloadTestItem, "movie"); err != nil {
			t.Fatal(err)
		}
	}
	embyTask := mediaDownloadPendingTask(t, models.MediaServerEmby)
	if err := models.UpdateMediaLibraryConfig(models.MediaServerEmby, map[string]any{"enabled": false}); err != nil {
		t.Fatal(err)
	}
	tasks := models.GetPendingDownloadTasks(10)
	if len(tasks) != 1 || tasks[0].Source != models.DownloadSourceJellyfinMedia {
		t.Fatalf("disabled Emby should not hide Jellyfin pending task: %+v", tasks)
	}
	embyTask.Downloading()
	embyTask.Download()
	if embyTask.Status != models.DownloadStatusPending || embyTask.RetryCount != 0 {
		t.Fatalf("disabled in-channel task: %+v", embyTask)
	}
	embyTask.Fail(errors.New("earlier error"))
	if err := models.RetryFailedDownloadTasks(1); err != nil {
		t.Fatal(err)
	}
	var fresh models.DbDownloadTask
	db.Db.First(&fresh, embyTask.ID)
	if fresh.Status != models.DownloadStatusFailed || fresh.RetryCount != 0 {
		t.Fatalf("disabled failed task must retain retry budget: %+v", fresh)
	}
	if err := models.UpdateMediaLibraryConfig(models.MediaServerEmby, map[string]any{"enabled": true}); err != nil {
		t.Fatal(err)
	}
	if err := models.RetryFailedDownloadTasks(1); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(&fresh, embyTask.ID).Error; err != nil {
		t.Fatal(err)
	}
	if fresh.Status != models.DownloadStatusPending || fresh.RetryCount != 1 || calls.Load() != 0 {
		t.Fatalf("reenabled task must regain one retry without executing: %+v calls=%d", fresh, calls.Load())
	}
	if tasks = models.GetPendingDownloadTasks(10); len(tasks) != 2 {
		t.Fatalf("both endpoints should be runnable after enabling: %+v", tasks)
	}
}

func TestLegacyMediaDownloadCannotBorrowChangedCredentials(t *testing.T) {
	setupMediaDownloadTestDB(t)
	config := saveMediaDownloadConfig(t, models.MediaServerEmby, "http://emby.invalid/base", "new-key")
	task := &models.DbDownloadTask{Source: models.DownloadSourceEmbyMedia, SourceType: models.SourceTypeEmbyMedia, MediaServerItemId: mediaDownloadTestItem,
		RemoteDownloadUrl: config.ServerURL + "/emby/Items/" + mediaDownloadTestItem + "/PlaybackInfo?api_key=old-key"}
	if err := ValidateLegacyMediaDownload(task, config); err == nil {
		t.Fatal("legacy task cannot borrow new credentials")
	}
	config.APIKey = "old-key"
	if err := ValidateLegacyMediaDownload(task, config); err != nil {
		t.Fatalf("unchanged legacy connection: %v", err)
	}
	if task.MediaServerID != "" {
		t.Fatal("legacy task must not fabricate historical identity")
	}
}

func TestMediaDownloadDisabledDuringAuthorizationKeepsPending(t *testing.T) {
	setupMediaDownloadTestDB(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/System/Info/Public":
			fmt.Fprint(w, `{"Id":"original","ProductName":"Emby Server"}`)
		case "/emby/Users":
			if err := models.UpdateMediaLibraryConfig(models.MediaServerEmby, map[string]any{"enabled": false}); err != nil {
				t.Error(err)
			}
			fmt.Fprintf(w, `[{"Id":%q,"Policy":{"EnableAllFolders":true,"EnableMediaPlayback":true}}]`, mediaDownloadTestUser)
		case "/emby/Users/" + mediaDownloadTestUser + "/Items/" + mediaDownloadTestItem, "/emby/Items/" + mediaDownloadTestItem:
			fmt.Fprintf(w, `{"Id":%q,"Type":"Movie"}`, mediaDownloadTestItem)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	config := saveMediaDownloadConfig(t, models.MediaServerEmby, server.URL, "key")
	if err := models.AddDownloadTaskFromMediaLibrary(config, "original", mediaDownloadTestItem, "movie"); err != nil {
		t.Fatal(err)
	}
	task := mediaDownloadPendingTask(t, models.MediaServerEmby)
	task.Download()
	var fresh models.DbDownloadTask
	if err := db.Db.First(&fresh, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if fresh.Status != models.DownloadStatusPending || fresh.RetryCount != 0 {
		t.Fatalf("disabled during remote permission lookup must retain retry budget: %+v", fresh)
	}
}

func TestMediaDownloadDisableDuringDetailKeepsPendingWithDamagedMapping(t *testing.T) {
	setupMediaDownloadTestDB(t)
	var playbackCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/System/Info/Public":
			fmt.Fprint(w, `{"Id":"original","ProductName":"Emby Server"}`)
		case "/emby/Users":
			fmt.Fprintf(w, `[{"Id":%q,"Policy":{"EnableAllFolders":true,"EnableMediaPlayback":true}}]`, mediaDownloadTestUser)
		case "/emby/Users/" + mediaDownloadTestUser + "/Items/" + mediaDownloadTestItem, "/emby/Items/" + mediaDownloadTestItem:
			if err := models.UpdateMediaLibraryConfig(models.MediaServerEmby, map[string]any{"enabled": false, "path_mappings_json": "{broken"}); err != nil {
				t.Error(err)
			}
			fmt.Fprintf(w, `{"Id":%q,"Type":"Movie"}`, mediaDownloadTestItem)
		default:
			playbackCalls.Add(1)
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)
	config := saveMediaDownloadConfig(t, models.MediaServerEmby, server.URL, "key")
	if err := models.AddDownloadTaskFromMediaLibrary(config, "original", mediaDownloadTestItem, "movie"); err != nil {
		t.Fatal(err)
	}
	task := mediaDownloadPendingTask(t, models.MediaServerEmby)
	task.DownloadMediaLibraryInfo()
	if err := db.Db.First(&task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if task.Status != models.DownloadStatusPending || task.RetryCount != 0 || playbackCalls.Load() != 0 {
		t.Fatalf("disabled task lost its pending state: %+v, playback calls=%d", task, playbackCalls.Load())
	}
}
