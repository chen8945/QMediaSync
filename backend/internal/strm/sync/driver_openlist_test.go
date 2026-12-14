package syncstrm

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"qmediasync/internal/cloud/openlist"
	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestOpenListDriverFailureLogsDoNotExposeUpstreamCause(t *testing.T) {
	const secret = "opaque-openlist-sync-cause"
	oldLogger, oldLevel := helpers.OpenListLog, helpers.ConfiguredLogLevel()
	openlist.SetRateLimitConfig(0, openlist.DEFAULT_MAX_RETRIES, openlist.DEFAULT_RETRY_DELAY)
	t.Cleanup(func() {
		helpers.OpenListLog = oldLogger
		helpers.SetGlobalLogLevel(oldLevel)
		openlist.SetRateLimitConfig(0, openlist.DEFAULT_MAX_RETRIES, openlist.DEFAULT_RETRY_DELAY)
	})
	var output bytes.Buffer
	logger := &helpers.QLogger{Logger: log.New(&output, "", 0)}
	helpers.OpenListLog = logger
	helpers.SetGlobalLogLevel(helpers.LogLevelDebug)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 500, "message": secret})
	}))
	t.Cleanup(server.Close)
	client := openlist.NewTemporaryClient(server.URL, "", "", secret)
	t.Cleanup(func() { _ = client.Close() })
	driver := NewOpenListDriver(client)
	driver.SetSyncStrm(&SyncStrm{Sync: &models.Sync{}, Logger: logger})
	files, err := driver.GetNetFileFiles(t.Context(), "/media", "/media")
	if files != nil || err == nil || err.Error() != secret || calls.Load() != 4 {
		t.Fatalf("文件列表失败改变了返回或重试次数: files=%v err=%v calls=%d", files, err, calls.Load())
	}
	if strings.Contains(output.String(), secret) || !strings.Contains(output.String(), "获取 OpenList 文件列表失败") || !strings.Contains(output.String(), "/media") {
		t.Fatalf("同步日志泄露原始错误或缺少操作标识: %s", output.String())
	}
}

func TestOpenListDriverDirectoryAuthenticationStopsLocalComparison(t *testing.T) {
	for _, stage := range []string{"probe", "create"} {
		t.Run(stage, func(t *testing.T) {
			s := newFailureScanSyncer(t)
			s.Account.SourceType = models.SourceTypeOpenList
			s.Config = SyncStrmConfig{MetaExt: []string{".nfo"}, EnableDownloadMeta: 1, NetNotFoundFileAction: models.SyncTreeItemMetaActionUpload}
			oldLogger := helpers.OpenListLog
			helpers.OpenListLog = s.Logger
			t.Cleanup(func() { helpers.OpenListLog = oldLogger })
			var probes, creates atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/fs/get":
					count := probes.Add(1)
					if stage == "probe" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					name := ""
					if count > 1 {
						name = "media"
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"name": name}})
				case "/api/fs/mkdir":
					creates.Add(1)
					w.WriteHeader(http.StatusUnauthorized)
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			t.Cleanup(server.Close)
			client := openlist.NewTemporaryClient(server.URL, "", "", "fixture-token")
			t.Cleanup(func() { _ = client.Close() })
			driver := NewOpenListDriver(client)
			driver.SetSyncStrm(s)
			s.SyncDriver = driver
			for _, name := range []string{"a.nfo", "b.nfo"} {
				writeScopeFile(t, filepath.Join(s.TargetPath, "media/extras", name))
			}
			err := s.compareLocalFilesWithTempTable()
			if !errors.Is(err, openlist.ErrTokenExpired) || !isFatalSyncError(err) {
				t.Fatalf("authentication identity lost: %v", err)
			}
			wantProbes, wantCreates := int64(1), int64(0)
			if stage == "create" {
				wantProbes, wantCreates = 2, 1
			}
			if probes.Load() != wantProbes || creates.Load() != wantCreates || s.NewUpload != 0 {
				t.Fatalf("continued after auth failure: probes=%d creates=%d uploads=%d", probes.Load(), creates.Load(), s.NewUpload)
			}
			for _, name := range []string{"a.nfo", "b.nfo"} {
				requireScopeFile(t, filepath.Join(s.TargetPath, "media/extras", name), true)
			}
		})
	}
}

func TestOpenListDriverUsesPosixRemotePaths(t *testing.T) {
	logger := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	oldLogger := helpers.OpenListLog
	helpers.OpenListLog = logger
	t.Cleanup(func() { helpers.OpenListLog = oldLogger })

	var getPaths, mkdirPaths []string
	var delDir string
	var delNames []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		switch r.URL.Path {
		case "/api/fs/get":
			p, _ := payload["path"].(string)
			getPaths = append(getPaths, p)
			if p == "/media" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"name": "media", "is_dir": true}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 500, "message": "not found"})
		case "/api/fs/mkdir":
			p, _ := payload["path"].(string)
			mkdirPaths = append(mkdirPaths, p)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": nil})
		case "/api/fs/remove":
			delDir, _ = payload["dir"].(string)
			if raw, ok := payload["names"].([]any); ok {
				for _, item := range raw {
					if name, ok := item.(string); ok {
						delNames = append(delNames, name)
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": nil})
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	client := openlist.NewTemporaryClient(server.URL, "", "", "fixture-token")
	t.Cleanup(func() { _ = client.Close() })
	target := t.TempDir()
	driver := NewOpenListDriver(client)
	driver.SetSyncStrm(&SyncStrm{
		TargetPath:   target,
		SourcePath:   "/media",
		Sync:         &models.Sync{},
		Logger:       logger,
		memSyncCache: NewMemorySyncCache(1),
	})

	_, remotePath, err := driver.CreateDirRecursively(t.Context(), filepath.Join(target, "media", "extras"))
	if err != nil || remotePath != "/media/extras" {
		t.Fatalf("CreateDirRecursively failed: remote=%q err=%v", remotePath, err)
	}
	for _, p := range append(getPaths, mkdirPaths...) {
		if strings.Contains(p, `\`) {
			t.Fatalf("OpenList remote path contained backslash: %q", p)
		}
	}
	if err := driver.DeleteFile(t.Context(), "/media/extras", []string{"/media/extras/poster.jpg"}); err != nil {
		t.Fatalf("DeleteFile failed: %v", err)
	}
	if delDir != "/media/extras" || len(delNames) != 1 || delNames[0] != "poster.jpg" {
		t.Fatalf("DeleteFile sent dir=%q names=%v", delDir, delNames)
	}
}

func TestOpenListDriverCreateDirRecursivelyCanonicalPathsAndCache(t *testing.T) {
	logger := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	oldLogger := helpers.OpenListLog
	helpers.OpenListLog = logger
	t.Cleanup(func() { helpers.OpenListLog = oldLogger })

	t.Run("creates_missing_hierarchy_without_probing_or_creating_root", func(t *testing.T) {
		var getPaths, mkdirPaths []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			p, _ := payload["path"].(string)
			switch r.URL.Path {
			case "/api/fs/get":
				getPaths = append(getPaths, p)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"name": ""}})
			case "/api/fs/mkdir":
				mkdirPaths = append(mkdirPaths, p)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": nil})
			default:
				t.Errorf("unexpected request: %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(server.Close)

		client := openlist.NewTemporaryClient(server.URL, "", "", "fixture-token")
		t.Cleanup(func() { _ = client.Close() })
		target := t.TempDir()
		cache := NewMemorySyncCache(1)
		driver := NewOpenListDriver(client)
		driver.SetSyncStrm(&SyncStrm{
			TargetPath:   target,
			SourcePath:   "/media",
			Sync:         &models.Sync{},
			Logger:       logger,
			memSyncCache: cache,
		})

		pathID, remotePath, err := driver.CreateDirRecursively(t.Context(), filepath.Join(target, "media", "extras"))
		if err != nil {
			t.Fatalf("CreateDirRecursively() error = %v", err)
		}
		if pathID != "/media/extras" || remotePath != "/media/extras" {
			t.Fatalf("CreateDirRecursively() = (%q, %q), want (/media/extras, /media/extras)", pathID, remotePath)
		}
		if !slices.Equal(getPaths, []string{"/media/extras", "/media"}) {
			t.Fatalf("getPaths = %v, want [/media/extras /media] (root must never be probed)", getPaths)
		}
		if !slices.Equal(mkdirPaths, []string{"/media", "/media/extras"}) {
			t.Fatalf("mkdirPaths = %v, want [/media /media/extras] (root must never be created)", mkdirPaths)
		}

		topDir, err := cache.GetByFileId("/media")
		if err != nil || topDir == nil {
			t.Fatalf("cache.GetByFileId(/media) failed: dir=%+v err=%v", topDir, err)
		}
		wantTopLocal := filepath.ToSlash(filepath.Join(target, "media"))
		if topDir.ParentId != "/" || topDir.FileName != "media" || topDir.GetFileId() != "/media" ||
			topDir.GetPath() != "/" || topDir.LocalFilePath != wantTopLocal || topDir.FileType != cloudtypes.TypeDir {
			t.Fatalf("unexpected cached top dir: %+v", topDir)
		}
		if byLocal, err := cache.GetByLocalPath(wantTopLocal); err != nil || byLocal != topDir {
			t.Fatalf("cache.GetByLocalPath(%q) = (%+v, %v), want %+v", wantTopLocal, byLocal, err, topDir)
		}

		leafDir, err := cache.GetByFileId("/media/extras")
		if err != nil || leafDir == nil {
			t.Fatalf("cache.GetByFileId(/media/extras) failed: dir=%+v err=%v", leafDir, err)
		}
		wantLeafLocal := filepath.ToSlash(filepath.Join(target, "media", "extras"))
		if leafDir.ParentId != "/media" || leafDir.FileName != "extras" || leafDir.GetFileId() != "/media/extras" ||
			leafDir.GetPath() != "/media" || leafDir.LocalFilePath != wantLeafLocal || leafDir.FileType != cloudtypes.TypeDir {
			t.Fatalf("unexpected cached leaf dir: %+v", leafDir)
		}
		if byLocal, err := cache.GetByLocalPath(wantLeafLocal); err != nil || byLocal != leafDir {
			t.Fatalf("cache.GetByLocalPath(%q) = (%+v, %v), want %+v", wantLeafLocal, byLocal, err, leafDir)
		}
	})

	t.Run("only_creates_missing_leaf_and_rejects_invalid_paths", func(t *testing.T) {
		var getPaths, mkdirPaths []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			p, _ := payload["path"].(string)
			switch r.URL.Path {
			case "/api/fs/get":
				getPaths = append(getPaths, p)
				if p == "/media" {
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"name": "media", "is_dir": true}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"name": ""}})
			case "/api/fs/mkdir":
				mkdirPaths = append(mkdirPaths, p)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": nil})
			default:
				t.Errorf("unexpected request: %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(server.Close)

		client := openlist.NewTemporaryClient(server.URL, "", "", "fixture-token")
		t.Cleanup(func() { _ = client.Close() })
		target := t.TempDir()
		cache := NewMemorySyncCache(1)
		driver := NewOpenListDriver(client)
		driver.SetSyncStrm(&SyncStrm{
			TargetPath:   target,
			SourcePath:   "/media",
			Sync:         &models.Sync{},
			Logger:       logger,
			memSyncCache: cache,
		})

		pathID, remotePath, err := driver.CreateDirRecursively(t.Context(), filepath.Join(target, "media", "extras"))
		if err != nil || pathID != "/media/extras" || remotePath != "/media/extras" {
			t.Fatalf("CreateDirRecursively() = (%q, %q, %v)", pathID, remotePath, err)
		}
		if !slices.Equal(getPaths, []string{"/media/extras", "/media"}) {
			t.Fatalf("getPaths = %v, want [/media/extras /media]", getPaths)
		}
		if !slices.Equal(mkdirPaths, []string{"/media/extras"}) {
			t.Fatalf("mkdirPaths = %v, want [/media/extras]", mkdirPaths)
		}
		leafDir, err := cache.GetByFileId("/media/extras")
		if err != nil || leafDir == nil || leafDir.ParentId != "/media" || leafDir.GetFileId() != "/media/extras" {
			t.Fatalf("unexpected cached leaf dir: %+v err=%v", leafDir, err)
		}

		outsideDir := t.TempDir()
		for _, invalid := range []string{
			target,
			filepath.Join(target, "..", "escape"),
			filepath.Join(outsideDir, "media", "extras"),
		} {
			if _, _, err := driver.CreateDirRecursively(t.Context(), invalid); err == nil {
				t.Fatalf("越界或根路径 %q 未被拒绝", invalid)
			}
		}
		if len(getPaths) != 2 || len(mkdirPaths) != 1 {
			t.Fatalf("越界路径不应触发远端请求: getPaths=%v mkdirPaths=%v", getPaths, mkdirPaths)
		}
	})
}
