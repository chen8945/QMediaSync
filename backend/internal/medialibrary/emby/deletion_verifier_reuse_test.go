package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/models"
)

type deletionVerificationFixture struct {
	conn      *gorm.DB
	input     models.EmbyDeletionInput
	target    models.EmbyDeletionTarget
	config    models.MediaServerConfig
	clock     atomic.Int64
	fullScans atomic.Int64
	parents   atomic.Int64
	ids       atomic.Int64
	servers   atomic.Int64
	alive     atomic.Bool
	liveChild atomic.Bool
}

func newDeletionVerificationFixture(t *testing.T) *deletionVerificationFixture {
	t.Helper()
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
	t.Cleanup(func() { db.Db = previous; _ = sqlDB.Close() })
	if err := conn.AutoMigrate(
		&models.MediaServerConfig{},
		&models.EmbyIndexState{},
		&models.EmbyItemEvidence{},
		&models.EmbyMediaItem{},
		&models.EmbyMediaSyncFile{},
		&models.SyncFile{},
	); err != nil {
		t.Fatal(err)
	}
	f := &deletionVerificationFixture{conn: conn}
	f.clock.Store(time.Now().UnixNano())
	root := t.TempDir()
	original := filepath.Join(root, "movie", "original.strm")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/System/Ping", "/emby/System/Ping":
			fmt.Fprint(w, `"Emby Server"`)
		case "/System/Info/Public", "/emby/System/Info/Public":
			f.servers.Add(1)
			fmt.Fprint(w, `{"Id":"server-a","ProductName":"Emby Server"}`)
		case "/emby/Items", "/Items":
			if r.URL.Query().Get("Ids") != "" {
				f.ids.Add(1)
				if f.alive.Load() {
					fmt.Fprint(w, `{"Items":[{"Id":"1","Type":"Movie"}],"TotalRecordCount":1}`)
					return
				}
				fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
				return
			}
			if parentID := r.URL.Query().Get("ParentId"); parentID != "" {
				f.parents.Add(1)
				if f.liveChild.Load() && parentID == "10" {
					fmt.Fprint(w, `{"Items":[{"Id":"2","Type":"Episode","Path":"/other/main.strm","SeasonId":"10"}],"TotalRecordCount":1}`)
					return
				}
				fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
				return
			}
			f.fullScans.Add(1)
			fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	f.config = models.MediaServerConfig{MediaServerType: models.MediaServerEmby, ServerURL: server.URL, APIKey: "fixture", SyncEnabled: true, Enabled: true, DeleteNetdiskEnabled: true}
	if err := conn.Create(&f.config).Error; err != nil {
		t.Fatal(err)
	}
	state := models.EmbyIndexState{BaseModel: models.BaseModel{ID: 1}, ServerID: "server-a", ServerConfigKey: models.EmbyServerConfigIdentity(&f.config), ConfigKey: models.EmbyConfigIdentity(&f.config), Revision: 1}
	if err := conn.Create(&state).Error; err != nil {
		t.Fatal(err)
	}
	sources, err := json.Marshal([]models.EmbySnapshotSource{{ID: "original-source", Path: "http://qms/stream?pickcode=original"}})
	if err != nil {
		t.Fatal(err)
	}
	owner := models.EmbyDeletionOwner{
		Item:     models.EmbyMediaItem{MediaServerType: models.MediaServerEmby, ItemId: "1", Path: original},
		Evidence: models.EmbyItemEvidence{BaseModel: models.BaseModel{ID: 1}, Generation: 1, SourcesJSON: string(sources)},
		Files:    []models.EmbyFrozenFile{{LocalRoot: root, LocalFilePath: original, PickCode: "original", SourceID: "original-source"}},
	}
	f.input = models.EmbyDeletionInput{MediaServerType: models.MediaServerEmby, ServerID: "server-a", ServerConfigKey: state.ServerConfigKey, ItemID: "1", ItemType: "Movie", Owners: []models.EmbyDeletionOwner{owner}, CleanupPolicy: models.CurrentEmbyCleanupPolicy()}
	f.target = models.EmbyDeletionTarget{Owners: []models.EmbyDeletionOwnerRef{{ItemID: "1", SnapshotID: 1, Generation: 1}}}
	return f
}

func (f *deletionVerificationFixture) attempt(ctx context.Context) context.Context {
	ctx = newEmbyDeletionVerificationContext(ctx)
	cache := ctx.Value(embyDeletionVerificationKey{}).(*embyDeletionVerificationState)
	cache.now = func() time.Time { return time.Unix(0, f.clock.Load()) }
	return ctx
}

func TestEmbyDeletionVerificationTargetedReuseAndZeroHTTPFinalGuard(t *testing.T) {
	f := newDeletionVerificationFixture(t)
	ctx := f.attempt(t.Context())
	for range 3 {
		if err := verifyEmbyDeletion(ctx, f.input, f.target); err != nil {
			t.Fatal(err)
		}
	}
	if f.fullScans.Load() != 0 {
		t.Fatalf("expected 0 full library scans, got %d", f.fullScans.Load())
	}
	if f.servers.Load() != 1 || f.ids.Load() != 1 {
		t.Fatalf("expected cached server+ID checks within single attempt: servers=%d ids=%d", f.servers.Load(), f.ids.Load())
	}

	// FinalGuard（BeforeSend 守卫）必须零 HTTP 纯本地核验，绝不阻塞网盘队列。
	if err := verifyEmbyDeletion(WithEmbyDeletionFinalGuard(ctx), f.input, f.target); err != nil {
		t.Fatalf("fresh final guard should pass: %v", err)
	}
	if f.servers.Load() != 1 || f.ids.Load() != 1 || f.fullScans.Load() != 0 {
		t.Fatalf("final guard must not issue HTTP: servers=%d ids=%d fullScans=%d", f.servers.Load(), f.ids.Load(), f.fullScans.Load())
	}

	// 窗口过期或索引 Revision 变化后，FinalGuard 必须拦截。
	f.clock.Add(int64(embyDeletionVerificationWindow))
	if err := verifyEmbyDeletion(WithEmbyDeletionFinalGuard(ctx), f.input, f.target); !errors.Is(err, models.ErrEmbySnapshotStale) {
		t.Fatalf("expired final guard err=%v, want ErrEmbySnapshotStale", err)
	}
}

func TestEmbyDeletionVerificationProtectsLocalSharedItemAndOriginalSTRM(t *testing.T) {
	t.Run("local_indexed_shared_item_protects_file", func(t *testing.T) {
		f := newDeletionVerificationFixture(t)
		if err := f.conn.Create(&models.EmbyMediaItem{
			MediaServerType: models.MediaServerEmby,
			ServerId:        "server-a",
			ItemId:          "99",
			Type:            "Movie",
			Path:            "/other/shared.strm",
			PickCode:        "original",
		}).Error; err != nil {
			t.Fatal(err)
		}
		err := verifyEmbyDeletion(f.attempt(t.Context()), f.input, f.target)
		if _, ok := errors.AsType[*embyProtectedOwnersError](err); !ok {
			t.Fatalf("expected embyProtectedOwnersError for shared local item, got %v", err)
		}
	})

	t.Run("existing_local_strm_blocks_deletion", func(t *testing.T) {
		f := newDeletionVerificationFixture(t)
		original := f.input.Owners[0].Item.Path
		if err := os.MkdirAll(filepath.Dir(original), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(original, []byte("http://qms/115"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := verifyEmbyDeletion(f.attempt(t.Context()), f.input, f.target); err == nil {
			t.Fatal("existing original .strm must block deletion")
		}
	})
}

func TestEmbyScopedMetadataProtectsLiveSeasonViaTargetedQuery(t *testing.T) {
	f := newDeletionVerificationFixture(t)
	f.liveChild.Store(true)
	f.input.ItemID, f.input.ItemType = "20", "Series"
	allowed := models.EmbyFrozenFile{FileID: "season11-poster"}
	retained := models.EmbyFrozenFile{FileID: "season10-poster"}
	f.input.ScopedFiles = []models.EmbyScopedFile{
		{File: allowed, ScopeType: "Season", ScopeItemID: "11"},
		{File: retained, ScopeType: "Season", ScopeItemID: "10"},
	}
	f.target.Kind, f.target.File = "scoped_metadata", allowed
	f.target.ScopedMetadata = []models.EmbyFrozenFile{allowed, retained}

	ctx := f.attempt(t.Context())
	err := verifyEmbyDeletion(ctx, f.input, f.target)
	conflict, ok := errors.AsType[*EmbyDeletionTargetConflict](err)
	if !ok || len(conflict.Keys) != 1 || conflict.Keys[0] != EmbyDeletionFileKey(retained) {
		t.Fatalf("expected only season 10 poster protected, got err=%v", err)
	}
	if f.fullScans.Load() != 0 {
		t.Fatalf("scoped metadata check must not run full scan: %d", f.fullScans.Load())
	}

	f.target.ScopedMetadata = []models.EmbyFrozenFile{allowed}
	if err := verifyEmbyDeletion(ctx, f.input, f.target); err != nil {
		t.Fatalf("empty season 11 poster should be allowed: %v", err)
	}
}
