package emby

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"qmediasync/internal/models"
)

func TestEmbyLocalDirectoryNoRemainingMedia(t *testing.T) {
	t.Run("missing_dir_and_metadata_only_dir_allowed", func(t *testing.T) {
		root := t.TempDir()
		missing := filepath.Join(root, "ShowA")
		if err := embyLocalDirectoryNoRemainingMedia(root, missing, false); err != nil {
			t.Fatalf("missing directory should be allowed: %v", err)
		}

		metaOnly := filepath.Join(root, "ShowB")
		if err := os.MkdirAll(filepath.Join(metaOnly, "Season 01"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(metaOnly, "tvshow.nfo"), []byte("<tvshow/>"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := embyLocalDirectoryNoRemainingMedia(root, metaOnly, false); err != nil {
			t.Fatalf("metadata-only directory should be allowed: %v", err)
		}
	})

	t.Run("remaining_strm_or_video_blocks_directory_delete", func(t *testing.T) {
		root := t.TempDir()
		showDir := filepath.Join(root, "ShowC")
		seasonDir := filepath.Join(showDir, "Season 02")
		if err := os.MkdirAll(seasonDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(seasonDir, "S02E01.strm"), []byte("http://qms/115"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := embyLocalDirectoryNoRemainingMedia(root, showDir, false); err == nil {
			t.Fatal("directory with remaining .strm must block directory deletion")
		}
	})
}

func TestEmbyDirectoryTargetedChecksLiveChildrenWithoutFullScan(t *testing.T) {
	var parentQueries, fullScans atomic.Int64
	hasChildren := atomic.Bool{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/System/Ping", "/emby/System/Ping":
			fmt.Fprint(w, `"Emby Server"`)
		case "/System/Info/Public", "/emby/System/Info/Public":
			fmt.Fprint(w, `{"Id":"server-a","ProductName":"Emby Server"}`)
		case "/emby/Items", "/Items":
			if r.URL.Query().Get("ParentId") != "" {
				parentQueries.Add(1)
				if hasChildren.Load() {
					fmt.Fprint(w, `{"Items":[{"Id":"ep-new","Type":"Episode","Path":"/media/Show/S02E01.strm"}],"TotalRecordCount":1}`)
					return
				}
				fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
				return
			}
			fullScans.Add(1)
			fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	root := t.TempDir()
	showDir := filepath.Join(root, "Show")
	client := NewClient(&models.MediaServerConfig{MediaServerType: models.MediaServerEmby, ServerURL: server.URL, APIKey: "k"})
	scope := models.EmbyDirectoryScope{
		MediaType: "Series",
		ItemID:    "300",
		LocalPath: showDir,
		Root:      models.EmbyFrozenFile{SourceType: models.SourceType115, AccountID: 1, LocalRoot: root, Path: "/cloud", FileName: "Show"},
	}
	input := models.EmbyDeletionInput{MediaServerType: models.MediaServerEmby, ServerID: "server-a", ItemID: "300", ItemType: "Series"}
	cache := &embyDeletionVerificationState{checkedEmptyParents: map[string]bool{}}

	hasChildren.Store(true)
	if err := verifyEmbyDirectoryTargeted(t.Context(), input, scope, client, cache); err == nil {
		t.Fatal("live Emby child item must block directory deletion")
	}

	hasChildren.Store(false)
	for range 2 {
		if err := verifyEmbyDirectoryTargeted(t.Context(), input, scope, client, cache); err != nil {
			t.Fatalf("empty series directory should pass: %v", err)
		}
	}
	if fullScans.Load() != 0 {
		t.Fatalf("targeted directory verification must not run full library scan: fullScans=%d", fullScans.Load())
	}
	if parentQueries.Load() != 2 {
		t.Fatalf("expected 1 blocked + 1 cached empty parent query, got %d", parentQueries.Load())
	}
}
