package emby

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
)

func TestVerifyEmbyDeletionHistoricalSourcesStayScopedToOwner(t *testing.T) {
	for _, mode := range []string{"matching owner", "corrupt owner", "unselected corrupt owner"} {
		t.Run(mode, func(t *testing.T) {
			f := newDeletionVerificationFixture(t)
			if mode == "matching owner" {
				if err := f.conn.Create(&models.EmbyMediaItem{
					MediaServerType: models.MediaServerEmby,
					ServerId:        "server-a",
					ItemId:          "4",
					Type:            "Movie",
					Path:            "/other/direct.mkv",
					MediaSourcePath: "/other/direct.mkv",
				}).Error; err != nil {
					t.Fatal(err)
				}
			}
			owner := f.input.Owners[0]
			owner.Item.ItemId = "5"
			owner.Item.Path = filepath.Join(owner.Files[0].LocalRoot, "second.strm")
			owner.Evidence.ID = 5
			owner.Files = []models.EmbyFrozenFile{{
				SourceType:    models.SourceType115,
				LocalRoot:     f.input.Owners[0].Files[0].LocalRoot,
				LocalFilePath: owner.Item.Path,
				Path:          "/other",
				FileName:      "direct.mkv",
			}}
			owner.Evidence.SourcesJSON = `[{"path":"/other/direct.mkv"}]`
			if mode != "matching owner" {
				owner.Evidence.SourcesJSON = "{"
			}
			f.input.Owners = append(f.input.Owners, owner)
			if mode != "unselected corrupt owner" {
				f.target.Owners = append(f.target.Owners, models.EmbyDeletionOwnerRef{ItemID: "5", SnapshotID: 5, Generation: owner.Evidence.Generation})
			}
			err := verifyEmbyDeletion(f.attempt(t.Context()), f.input, f.target)
			switch mode {
			case "matching owner":
				protected, ok := errors.AsType[*embyProtectedOwnersError](err)
				if !ok || len(protected.IDs) != 1 || protected.IDs[0] != "5" {
					t.Fatalf("历史来源跨 owner 混用或未保护匹配 owner：%v", err)
				}
			case "corrupt owner":
				if _, ok := errors.AsType[*json.SyntaxError](err); !ok {
					t.Fatalf("损坏的历史来源未中止核验：%v", err)
				}
			default:
				if err != nil {
					t.Fatalf("无关 owner 影响目标核验：%v", err)
				}
			}
		})
	}
}

func TestVerifyEmbyDeletionProtectsSurvivorsAndLocalSharedIndex(t *testing.T) {
	for _, name := range []string{"absent", "original alive", "STRM alive", "missing root", "renamed source", "server changed", "query failure"} {
		t.Run(name, func(t *testing.T) {
			previous := db.Db
			t.Cleanup(func() { db.Db = previous })
			conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
			if err != nil {
				t.Fatal(err)
			}
			db.Db = conn
			if err := conn.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyMediaItem{}, &models.EmbyMediaSyncFile{}); err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			original := filepath.Join(root, "movie.strm")
			if name == "STRM alive" {
				if err := os.WriteFile(original, []byte("source"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if name == "missing root" {
				if err := os.Remove(root); err != nil {
					t.Fatal(err)
				}
			}
			if name == "renamed source" {
				if err := conn.Create(&models.EmbyMediaItem{
					MediaServerType: models.MediaServerEmby,
					ServerId:        "server-a",
					ItemId:          "2",
					Type:            "Movie",
					Path:            "/different/renamed.strm",
					PickCode:        "pc",
					MediaSourcePath: "http://qms/stream?pickcode=pc&token=new",
				}).Error; err != nil {
					t.Fatal(err)
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/emby/System/Info/Public":
					id := "server-a"
					if name == "server changed" {
						id = "server-b"
					}
					fmt.Fprintf(w, `{"Id":%q}`, id)
				case "/emby/Items":
					if name == "query failure" {
						w.WriteHeader(500)
						return
					}
					if r.URL.Query().Get("Ids") != "" {
						if name == "original alive" {
							fmt.Fprint(w, `{"Items":[{"Id":"1","Type":"Movie"}],"TotalRecordCount":1}`)
							return
						}
						fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
						return
					}
					t.Error("targeted verification should not trigger full library scan")
					fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, ServerURL: server.URL, APIKey: "fixture", SyncEnabled: true, Enabled: true, SyncAllLibraries: false, SelectedLibraries: `["unrelated"]`}
			if err := conn.Create(&config).Error; err != nil {
				t.Fatal(err)
			}
			sources, _ := json.Marshal([]models.EmbySnapshotSource{{ID: "old", Path: "http://qms/stream?pickcode=pc"}})
			owner := models.EmbyDeletionOwner{Item: models.EmbyMediaItem{MediaServerType: models.MediaServerEmby, ItemId: "1", Path: original}, Evidence: models.EmbyItemEvidence{BaseModel: models.BaseModel{ID: 1}, Generation: 1, SourcesJSON: string(sources)}, Files: []models.EmbyFrozenFile{{LocalRoot: root, LocalFilePath: original, PickCode: "pc", SourceID: "old"}}}
			input := models.EmbyDeletionInput{MediaServerType: models.MediaServerEmby, ServerID: "server-a", ServerConfigKey: models.EmbyServerConfigIdentity(&config), ItemID: "1", ItemType: "Movie", Owners: []models.EmbyDeletionOwner{owner}}
			target := models.EmbyDeletionTarget{Owners: []models.EmbyDeletionOwnerRef{{ItemID: "1", SnapshotID: 1, Generation: 1}}}
			err = verifyEmbyDeletion(t.Context(), input, target)
			if (err == nil) != (name == "absent") {
				t.Fatalf("verification err=%v", err)
			}
		})
	}
}

func TestEmbyOriginalPathAbsentPreservesDanglingSymlink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	link := filepath.Join(root, "dangling.strm")
	testfs.Symlink(t, filepath.Join(root, "missing-target"), link)
	if err := embyOriginalPathAbsent(root, link, false); err == nil {
		t.Fatal("dangling STRM link treated as deleted")
	}
}

func TestVerifyEmbyDeletionProtectsCloudFileByPOSIXSourcePath(t *testing.T) {
	tests := []struct {
		name       string
		sourceType models.SourceType
		localDir   bool
	}{
		{name: "openlist", sourceType: models.SourceTypeOpenList},
		{name: "115", sourceType: models.SourceType115},
		{name: "baidupan", sourceType: models.SourceTypeBaiduPan},
		{name: "local", sourceType: models.SourceTypeLocal, localDir: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			previous := db.Db
			conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
			if err != nil {
				t.Fatal(err)
			}
			sqlDB, err := conn.DB()
			if err != nil {
				t.Fatal(err)
			}
			sqlDB.SetMaxOpenConns(1)
			db.Db = conn
			t.Cleanup(func() {
				db.Db = previous
				_ = sqlDB.Close()
			})
			if err := conn.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyMediaItem{}, &models.EmbyMediaSyncFile{}); err != nil {
				t.Fatal(err)
			}

			root := t.TempDir()
			original := filepath.Join(root, "Avatar.strm")
			fileDir := "/Movies/Avatar"
			fileName := "Avatar.mkv"
			liveSourcePath := "/Movies/Avatar/Avatar.mkv"
			if tt.localDir {
				fileDir = filepath.Join(root, "local", "Avatar")
				liveSourcePath = filepath.Join(fileDir, fileName)
			}
			if err := conn.Create(&models.EmbyMediaItem{
				MediaServerType: models.MediaServerEmby,
				ServerId:        "server-a",
				ItemId:          "2",
				Type:            "Movie",
				Path:            "/other/Avatar.strm",
				MediaSourcePath: liveSourcePath,
			}).Error; err != nil {
				t.Fatal(err)
			}

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/emby/System/Info/Public":
					fmt.Fprint(w, `{"Id":"server-a"}`)
				case "/emby/Items":
					if r.URL.Query().Get("Ids") != "" {
						fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
						return
					}
					payload := map[string]any{
						"Items": []map[string]any{
							{
								"Id":   "2",
								"Type": "Movie",
								"Path": "/other/Avatar.strm",
								"MediaSources": []map[string]any{
									{
										"Id":   "new-source-id",
										"Path": liveSourcePath,
									},
								},
							},
						},
						"TotalRecordCount": 1,
					}
					if err := json.NewEncoder(w).Encode(payload); err != nil {
						t.Error(err)
					}
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)

			config := models.MediaServerConfig{
				MediaServerType:  models.MediaServerEmby,
				ServerURL:        server.URL,
				APIKey:           "fixture",
				SyncEnabled:      true,
				Enabled:          true,
				SyncAllLibraries: true,
			}
			if err := conn.Create(&config).Error; err != nil {
				t.Fatal(err)
			}

			sources, err := json.Marshal([]models.EmbySnapshotSource{
				{ID: "old-source-id", Path: "http://qms/stream?file=unrelated"},
			})
			if err != nil {
				t.Fatal(err)
			}
			owner := models.EmbyDeletionOwner{
				Item: models.EmbyMediaItem{
					MediaServerType: models.MediaServerEmby,
					ItemId:          "1",
					Path:            original,
				},
				Evidence: models.EmbyItemEvidence{
					BaseModel:   models.BaseModel{ID: 1},
					Generation:  1,
					SourcesJSON: string(sources),
				},
				Files: []models.EmbyFrozenFile{
					{
						SourceType:      tt.sourceType,
						AccountID:       1,
						AccountIdentity: "account-1",
						LocalRoot:       root,
						LocalFilePath:   original,
						Path:            fileDir,
						FileName:        fileName,
						SourceID:        "old-source-id",
					},
				},
			}
			input := models.EmbyDeletionInput{
				MediaServerType: models.MediaServerEmby,
				ServerID:        "server-a",
				ServerConfigKey: models.EmbyServerConfigIdentity(&config),
				ItemID:          "1",
				ItemType:        "Movie",
				Owners:          []models.EmbyDeletionOwner{owner},
			}
			target := models.EmbyDeletionTarget{
				Owners: []models.EmbyDeletionOwnerRef{
					{ItemID: "1", SnapshotID: 1, Generation: 1},
				},
			}

			err = verifyEmbyDeletion(t.Context(), input, target)
			protected, ok := errors.AsType[*embyProtectedOwnersError](err)
			if !ok || len(protected.IDs) != 1 || protected.IDs[0] != "1" {
				t.Fatalf("expected surviving item %q to protect %s frozen file, got err=%v", liveSourcePath, tt.sourceType, err)
			}
		})
	}
}
