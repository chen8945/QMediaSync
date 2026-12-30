package emby

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func TestJellyfinDeletionProtectsIndexedSharedSourceAndDeletesIndependent(t *testing.T) {
	for _, shared := range []bool{true, false} {
		name := "independent"
		if shared {
			name = "shared"
		}
		t.Run(name, func(t *testing.T) {
			f := setupWebhookWorkerTest(t, false)
			if err := db.Db.AutoMigrate(&models.MediaServerConfig{}, &models.Settings{}); err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Create(&models.Settings{SettingStrm: models.SettingStrm{StrmBaseUrl: "http://qms.local"}}).Error; err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/System/Info/Public":
					fmt.Fprint(w, `{"Id":"server-a","ProductName":"Jellyfin Server"}`)
				case "/Items":
					fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
				case "/Users":
					fmt.Fprintf(w, `[{"Id":%q,"Policy":{"EnableAllFolders":true}}]`, jellyfinLibrary)
				case "/Items/" + jellyfinVersionA:
					w.WriteHeader(http.StatusNotFound)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			config := models.MediaServerConfig{MediaServerType: models.MediaServerJellyfin, Enabled: true, ServerURL: server.URL, APIKey: "fixture", SyncEnabled: true, SyncAllLibraries: true, DeleteNetdiskEnabled: true}
			if err := db.Db.Create(&config).Error; err != nil {
				t.Fatal(err)
			}
			token, err := BeginEmbyIndexRead("server-a", &config)
			if err != nil {
				t.Fatal(err)
			}
			snapshot := workerSnapshot(f.file)
			snapshot.Item.MediaServerType, snapshot.Item.ItemId = models.MediaServerJellyfin, jellyfinVersionA
			snapshot.Sources[0].ID, snapshot.Sources[0].ItemID = jellyfinVersionA, jellyfinVersionA
			if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
				t.Fatal(err)
			}
			if shared {
				if err := db.Db.Create(&models.EmbyMediaItem{
					MediaServerType: models.MediaServerJellyfin,
					ServerId:        "server-a",
					ItemId:          jellyfinVersionB,
					Type:            "Movie",
					Path:            filepath.Join(filepath.Dir(f.file.LocalFilePath), "live.strm"),
					PickCode:        f.file.V115PickCode,
				}).Error; err != nil {
					t.Fatal(err)
				}
			}
			envelope := f.envelope("library.deleted")
			envelope.MediaServerType, envelope.ItemID = models.MediaServerJellyfin, jellyfinVersionA
			record, err := SaveEmbyWebhook(t.Context(), envelope)
			if err != nil {
				t.Fatal(err)
			}
			claimed, err := ClaimEmbyWebhook(t.Context(), models.MediaServerJellyfin, time.Now().Add(time.Hour).UTC().UnixMilli())
			if err != nil || claimed == nil {
				t.Fatalf("claim: %+v %v", claimed, err)
			}
			f.worker.process(t.Context(), *claimed)

			got := readWebhookTest(t, record.ID)
			if shared {
				if f.provider.calls != 0 || got.Status != models.EmbyWebhookUnresolved {
					t.Fatalf("shared indexed source must retain cloud file: calls=%d status=%s reason=%s", f.provider.calls, got.Status, got.Reason)
				}
				return
			}
			if f.provider.calls != 1 || got.Status != models.EmbyWebhookDone {
				t.Fatalf("independent source should delete cleanly: calls=%d status=%s reason=%s", f.provider.calls, got.Status, got.Reason)
			}
		})
	}
}
