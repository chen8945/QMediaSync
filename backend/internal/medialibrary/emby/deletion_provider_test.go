package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
)

type embyProviderTestTransport func(http.ResponseWriter, *http.Request)

func (fn embyProviderTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	fn(rec, r)
	return rec.Result(), nil
}

type embyDelete115Stub struct {
	detail *v115open.FileDetail
	err    error
	list   func(int) (*v115open.FileListResp, error)
	delete func([]string, string) (bool, error)
}

func (s *embyDelete115Stub) GetFsDetailByCidForDeletion(context.Context, string) (*v115open.FileDetail, error) {
	return s.detail, s.err
}

func (s *embyDelete115Stub) GetFsListWithOptions(_ context.Context, _ string, cur, dirs, show bool, offset, limit int, options v115open.FileListOptions) (*v115open.FileListResp, error) {
	if !cur || !dirs || !show || limit != embyDeleteListPageSize || options.Order != "file_name" {
		return nil, errors.New("filtered list")
	}
	return s.list(offset)
}

func (s *embyDelete115Stub) DelOnceGuarded(_ context.Context, ids []string, parent string, guard func() error) (bool, error) {
	if err := guard(); err != nil {
		return false, err
	}
	return s.delete(ids, parent)
}

func embyProviderTestFile(source models.SourceType) models.EmbyFrozenFile {
	file := models.EmbyFrozenFile{SourceType: source, AccountID: 1, AccountIdentity: "owner", FileID: "10", ParentID: "7", Path: "/media", FileName: "Movie,\nPart1.mkv", FileSize: 100, MTime: 1_700_000_000_000, SHA1: "hash"}
	if source == models.SourceTypeOpenList {
		file.FileID, file.ParentID = file.Path+"/"+file.FileName, file.Path
		file.SHA1, file.OpenlistObjectID, file.OpenlistSHA1 = "", "object-A", "hash"
		file.PickCode = models.SanitizeEmbyEvidencePath(cloudtypes.MakeOpenListUrl("https://openlist.example", "test-sign", file.FileID))
	}
	return file
}

func embyProviderTestLogger(t *testing.T) {
	t.Helper()
	a, b, c := helpers.AppLogger, helpers.OpenListLog, helpers.BaiduPanLog
	l := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.AppLogger, helpers.OpenListLog, helpers.BaiduPanLog = l, l, l
	t.Cleanup(func() { helpers.AppLogger, helpers.OpenListLog, helpers.BaiduPanLog = a, b, c })
}

func allowEmbyDeleteTest(context.Context, models.EmbyDeletionInput, models.EmbyDeletionTarget) error {
	return nil
}

func setupEmbyProviderDBTest(t *testing.T) (*models.MediaServerConfig, EmbyIndexToken, models.SyncFile) {
	t.Helper()
	previousDB := db.Db
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	db.Db = conn
	t.Cleanup(func() {
		db.Db = previousDB
		if sqlDB, err := conn.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := models.MigrateEmbyDeletionSchema(conn); err != nil {
		t.Fatal(err)
	}
	if err := conn.AutoMigrate(&models.MediaServerConfig{}, &models.EmbyLibrary{}, &models.EmbyLibrarySyncPath{}, &models.SyncFile{}, &models.SyncPath{}, &models.Account{}, &models.SyncRootEvidence{}); err != nil {
		t.Fatal(err)
	}
	config := &models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, ServerURL: "http://emby.invalid", APIKey: "test-key", SyncEnabled: true}
	if err := conn.Create(config).Error; err != nil {
		t.Fatal(err)
	}
	account := models.Account{SourceType: models.SourceType115, UserId: "owner"}
	if err := conn.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	root := models.SyncPath{SourceType: models.SourceType115, AccountId: account.ID, LocalPath: testfs.LocalPath("/strm"), RemotePath: "/movies", BaseCid: "root"}
	if err := conn.Create(&root).Error; err != nil {
		t.Fatal(err)
	}
	file := models.SyncFile{SourceType: models.SourceType115, AccountId: account.ID, SyncPathId: root.ID, FileId: "f1", V115PickCode: "p1", RemoteDirPath: "/movies", LocalFilePath: filepath.Join(root.GetFullLocalPath(), "movie.strm"), FileName: "movie.mkv", FileSize: 100, ContentSHA1: "sha1", ModifiedAt: 123_000, IsVideo: true}
	if err := conn.Create(&file).Error; err != nil {
		t.Fatal(err)
	}
	token, err := BeginEmbyIndexRead("server-a", config)
	if err != nil {
		t.Fatal(err)
	}
	return config, token, file
}

func snapshotForProviderTestFile(file models.SyncFile) EmbyItemSnapshot {
	code := file.V115PickCode
	if code == "" {
		code = file.RemoteObjectId
	}
	return EmbyItemSnapshot{
		Item:            models.EmbyMediaItem{ItemId: "101", Type: "Movie", Path: file.LocalFilePath, LibraryId: "lib", PickCode: code, MediaSourcePath: "http://qms/stream?pickcode=" + code},
		Sources:         []models.EmbySnapshotSource{{ID: "source-101", ItemID: "101", Path: "http://qms/stream?pickcode=" + code, PickCode: code}},
		LibraryName:     "电影",
		MembersComplete: true,
	}
}

func TestEmbyDeleteProviderConstructorOriginalAccount(t *testing.T) {
	setupEmbyProviderDBTest(t)
	var account models.Account
	if err := db.Db.First(&account).Error; err != nil {
		t.Fatal(err)
	}
	file := embyProviderTestFile(models.SourceType115)
	file.AccountID, file.AccountIdentity = account.ID, models.EmbyAccountIdentity(account)
	if _, err := NewDeleteProvider(file); err != nil {
		t.Fatal(err)
	}
	file.AccountID = 999
	if _, err := NewDeleteProvider(file); err == nil {
		t.Fatal("missing original account fell back")
	}
	file.AccountID = account.ID
	file.AccountIdentity = "different-owner"
	if _, err := NewDeleteProvider(file); !errors.Is(err, models.ErrEmbyDeleteUnverified) {
		t.Fatal(err)
	}
	file.SourceType = models.SourceType("unsupported")
	if _, err := NewDeleteProvider(file); !errors.Is(err, ErrEmbyDeleteUnsupported) {
		t.Fatal(err)
	}
}

func TestEmbyDeleteProvider115IdentityAndResults(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mutate     func(*v115open.FileDetail)
		detailErr  error
		ok         bool
		deleteErr  error
		wantAbsent bool
		wantCalls  int
		wantOK     bool
	}{
		{name: "exact file and actual parent", ok: true, wantCalls: 1, wantOK: true},
		{name: "false is failure", wantCalls: 1},
		{name: "provider failure", deleteErr: errors.New("https://secret.invalid/?token=secret"), wantCalls: 1},
		{name: "different parent", mutate: func(d *v115open.FileDetail) { d.Paths[0].FileId = "other" }},
		{name: "replacement hash", mutate: func(d *v115open.FileDetail) { d.Sha1 = "replacement" }},
		{name: "replacement mtime", mutate: func(d *v115open.FileDetail) { d.Utime = "1700000001" }},
		{name: "directory never deleted", mutate: func(d *v115open.FileDetail) { d.FileCategory = v115open.TypeDir }},
		{name: "known absent", detailErr: v115open.NewOpenAPIError(430004, "gone"), wantAbsent: true},
		{name: "unknown notfound text", detailErr: errors.New("not found")},
		{name: "http failure is not absence", detailErr: &v115open.OpenAPIError{Code: 430004, HTTPStatus: 500}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := embyProviderTestFile(models.SourceType115)
			detail := &v115open.FileDetail{FileId: file.FileID, FileName: file.FileName, Path: "media", Paths: []v115open.FileDetailPath{{FileId: "7"}}, Sha1: "hash", Utime: "1700000000", FileSizeByte: 100, FileCategory: v115open.TypeFile}
			if tc.mutate != nil {
				tc.mutate(detail)
			}
			calls := 0
			client := &embyDelete115Stub{detail: detail, err: tc.detailErr, delete: func(ids []string, parent string) (bool, error) {
				calls++
				if len(ids) != 1 || ids[0] != "10" || parent != "7" {
					t.Fatalf("wrong delete args %v %s", ids, parent)
				}
				return tc.ok, tc.deleteErr
			}}
			p := &embyDeleteProvider{source: models.SourceType115, accountID: 1, accountIdentity: "owner", v115: client}
			ok, err := p.Delete(t.Context(), file, func() error { return nil })
			if ok != tc.wantOK || calls != tc.wantCalls || errors.Is(err, ErrEmbyRemoteFileAbsent) != tc.wantAbsent || (!ok && err == nil) {
				t.Fatalf("ok=%v calls=%d error=%v", ok, calls, err)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Fatal("leaked remote error")
			}
		})
	}
}

func TestEmbyDeleteProvider115CompleteUnfilteredList(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    string
		wantErr bool
	}{
		{name: "two pages include unknown file and subdir"},
		{name: "empty before advertised end", mode: "empty", wantErr: true},
		{name: "count changes", mode: "count", wantErr: true},
		{name: "duplicate page", mode: "duplicate", wantErr: true},
		{name: "wrong parent", mode: "parent", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &embyDelete115Stub{list: func(offset int) (*v115open.FileListResp, error) {
				r := &v115open.FileListResp{Count: 1001, PathStr: "media", Path: []v115open.FileParentPath{{FileId: json.Number("7")}}, Offset: json.Number(strconv.Itoa(offset))}
				if offset == 0 {
					for i := range 1000 {
						r.Data = append(r.Data, v115open.File{FileId: strconv.Itoa(i + 1), Pid: "7", FileName: fmt.Sprintf("file-%d.unknown", i), FileCategory: v115open.TypeFile})
					}
				} else {
					r.Data = []v115open.File{{FileId: "1001", Pid: "7", FileName: "other season", FileCategory: v115open.TypeDir}}
				}
				if offset > 0 {
					switch tc.mode {
					case "empty":
						r.Data = nil
					case "count":
						r.Count = 1002
					case "duplicate":
						r.Data[0].FileId = "1"
					case "parent":
						r.Data[0].Pid = "8"
					}
				}
				return r, nil
			}}
			p := &embyDeleteProvider{source: models.SourceType115, accountID: 1, accountIdentity: "owner", v115: client}
			files, err := p.List(t.Context(), embyProviderTestFile(models.SourceType115))
			if (err != nil) != tc.wantErr {
				t.Fatalf("files=%d err=%v", len(files), err)
			}
			if err == nil && (len(files) != 1001 || !files[1000].IsDir) {
				t.Fatal("filtered inventory")
			}
		})
	}
}

func TestEmbyDeleteProviderBaiduHTTP(t *testing.T) {
	embyProviderTestLogger(t)
	for _, tc := range []struct {
		name      string
		response  string
		absent    bool
		wantCalls int
		wantOK    bool
	}{
		{name: "full path", response: `{"errno":0,"info":[{"errno":0}]}`, wantCalls: 1, wantOK: true},
		{name: "per-file failure", response: `{"errno":0,"info":[{"errno":-9}]}`, wantCalls: 1},
		{name: "unknown failure", response: `{"errno":987654}`, wantCalls: 1},
		{name: "missing status", response: `{}`, wantCalls: 1},
		{name: "null response", response: `null`, wantCalls: 1},
		{name: "missing item status", response: `{"errno":0,"info":[{}]}`, wantCalls: 1},
		{name: "null item status", response: `{"errno":0,"info":[null]}`, wantCalls: 1},
		{name: "confirmed absence", absent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := http.DefaultClient
			t.Cleanup(func() { http.DefaultClient = original })
			file := embyProviderTestFile(models.SourceTypeBaiduPan)
			calls := 0
			http.DefaultClient = &http.Client{Transport: embyProviderTestTransport(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Query().Get("method") {
				case "list":
					if r.URL.Query().Get("folder") != "0" || r.URL.Query().Get("showempty") != "1" || r.URL.Query().Get("dir") != "/media" {
						t.Errorf("incomplete query %v", r.URL.Query())
					}
					entries := []*baidupan.FileInfo{}
					if !tc.absent {
						entries = append(entries, &baidupan.FileInfo{FsId: 10, Path: file.Path + "/" + file.FileName, ServerFilename: file.FileName, Size: 100, ServerMtime: 1700000000, Md5: "hash"})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"errno": 0, "list": entries})
				case "filemetas":
					_, _ = io.WriteString(w, `{"errno":0,"list":[]}`)
				case "filemanager":
					calls++
					var paths []string
					if err := json.Unmarshal([]byte(r.FormValue("filelist")), &paths); err != nil || len(paths) != 1 || paths[0] != file.Path+"/"+file.FileName {
						t.Errorf("wrong path %v err=%v", paths, err)
					}
					_, _ = io.WriteString(w, tc.response)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
			})}
			p := &embyDeleteProvider{source: models.SourceTypeBaiduPan, accountID: 1, accountIdentity: "owner", baidu: baidupan.NewBaiDuPanClientWithToken("test-token")}
			ok, err := p.Delete(t.Context(), file, func() error { return nil })
			if ok != tc.wantOK || calls != tc.wantCalls || errors.Is(err, ErrEmbyRemoteFileAbsent) != tc.absent || (!ok && err == nil) {
				t.Fatalf("ok=%v calls=%d error=%v", ok, calls, err)
			}
		})
	}
}

func TestEmbyDeleteProviderOpenListHTTP(t *testing.T) {
	embyProviderTestLogger(t)
	for _, tc := range []struct {
		name      string
		response  string
		change    string
		wantCalls int
		wantOK    bool
	}{
		{name: "exact name and directory", response: `{"code":200,"message":"success","data":null}`, wantCalls: 1, wantOK: true},
		{name: "server failure no blind retry", response: `{"code":500,"message":"failed","data":null}`, wantCalls: 1},
		{name: "authentication failure no replay", response: `{"code":401,"message":"expired"}`, wantCalls: 1},
		{name: "missing code", response: `{}`, wantCalls: 1},
		{name: "null body", response: `null`, wantCalls: 1},
		{name: "missing message", response: `{"code":500}`, wantCalls: 1},
		{name: "wrong status type", response: `{"code":"200"}`, wantCalls: 1},
		{name: "path-only identity refused", change: "weak"},
		{name: "case sensitive object ID", change: "case"},
		{name: "fresh list and detail disagree", change: "mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := embyProviderTestFile(models.SourceTypeOpenList)
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				f := map[string]any{"name": file.FileName, "size": 100, "id": "object-A", "modified": time.UnixMilli(file.MTime).UTC().Format(time.RFC3339), "hash_info": map[string]string{"sha1": "hash"}}
				if tc.change == "case" {
					f["id"] = "object-a"
				}
				switch r.URL.Path {
				case "/api/fs/list":
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["refresh"] != true {
						t.Error("list was not fresh")
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"content": []any{f}, "total": 1}})
				case "/api/fs/get":
					if tc.change == "mismatch" {
						f["id"] = "new-object"
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": f})
				case "/api/fs/remove":
					calls++
					var body struct {
						Dir   string   `json:"dir"`
						Names []string `json:"names"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Dir != file.Path || len(body.Names) != 1 || body.Names[0] != file.FileName {
						t.Errorf("wrong args %+v %v", body, err)
					}
					_, _ = io.WriteString(w, tc.response)
				default:
					t.Errorf("unexpected %s", r.URL.Path)
				}
			}))
			defer server.Close()
			client := openlist.NewTemporaryClient(server.URL, "user", "password", "token")
			t.Cleanup(func() {
				if err := client.Close(); err != nil {
					t.Error(err)
				}
			})
			if tc.change == "weak" {
				file.OpenlistObjectID, file.OpenlistSHA1 = "", ""
			}
			p := &embyDeleteProvider{source: models.SourceTypeOpenList, accountID: 1, accountIdentity: "owner", openlist: client}
			ok, err := p.Delete(t.Context(), file, func() error { return nil })
			if ok != tc.wantOK || calls != tc.wantCalls || (!ok && err == nil) {
				t.Fatalf("ok=%v calls=%d err=%v", ok, calls, err)
			}
		})
	}
}

func TestEmbyDeleteProviderFinalGuardAndCancellation(t *testing.T) {
	file := embyProviderTestFile(models.SourceType115)
	detail := &v115open.FileDetail{FileId: file.FileID, FileName: file.FileName, Path: "media", Paths: []v115open.FileDetailPath{{FileId: "7"}}, Sha1: "hash", Utime: "1700000000", FileSizeByte: 100, FileCategory: v115open.TypeFile}
	p := &embyDeleteProvider{source: models.SourceType115, accountID: 1, accountIdentity: "owner", v115: &embyDelete115Stub{detail: detail, delete: func([]string, string) (bool, error) { t.Fatal("guarded deletion sent"); return false, nil }}}
	if _, err := p.Delete(t.Context(), file, func() error { return ErrEmbyDeleteDisabled }); !errors.Is(err, ErrEmbyDeleteDisabled) {
		t.Fatal(err)
	}
	if _, err := p.Delete(t.Context(), file, nil); !errors.Is(err, models.ErrEmbyDeleteUnverified) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Delete(ctx, file, func() error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestEmbyDeleteProviderBaiduMissingPathNeedsOriginalIDCheck(t *testing.T) {
	embyProviderTestLogger(t)
	for _, tc := range []struct {
		name, detail string
		wantAbsent   bool
	}{
		{name: "old ID absent", detail: `{"errno":0,"list":[]}`, wantAbsent: true},
		{name: "old ID moved", detail: `{"errno":0,"list":[{"filename":"renamed.mkv","size":100,"server_mtime":1700000000}]}`},
		{name: "detail unavailable", detail: `{"errno":500}`},
		{name: "detail malformed", detail: `{"errno":0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := http.DefaultClient
			t.Cleanup(func() { http.DefaultClient = original })
			details := 0
			http.DefaultClient = &http.Client{Transport: embyProviderTestTransport(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Query().Get("method") {
				case "list":
					_, _ = io.WriteString(w, `{"errno":0,"list":[]}`)
				case "filemetas":
					details++
					if r.URL.Query().Get("fsids") != "[10]" {
						t.Errorf("looked up different ID: %s", r.URL.Query().Get("fsids"))
					}
					_, _ = io.WriteString(w, tc.detail)
				default:
					t.Fatal("unexpected destructive request")
				}
			})}
			p := &embyDeleteProvider{source: models.SourceTypeBaiduPan, accountID: 1, accountIdentity: "owner", baidu: baidupan.NewBaiDuPanClientWithToken("test")}
			_, err := p.Stat(t.Context(), embyProviderTestFile(models.SourceTypeBaiduPan))
			if details != 1 || err == nil || errors.Is(err, ErrEmbyRemoteFileAbsent) != tc.wantAbsent {
				t.Fatalf("details=%d err=%v", details, err)
			}
		})
	}
}

func TestEmbyDelete115BusyReason(t *testing.T) {
	for _, tt := range []struct {
		code, status int
		want         string
	}{
		{990019, 200, "115 上一项删除尚未完成"},
		{990019, 500, "115 删除失败，远端结果未确认"},
		{12345, 200, "115 删除失败，远端结果未确认"},
	} {
		calls := 0
		p := &embyDeleteProvider{v115: &embyDelete115Stub{delete: func([]string, string) (bool, error) {
			calls++
			return false, &v115open.OpenAPIError{Code: tt.code, HTTPStatus: tt.status, Message: "private upstream text"}
		}}}
		ok, err := p.delete115(t.Context(), []string{"10"}, "7", func() error { return nil })
		if ok || err == nil || err.Error() != tt.want || calls != 1 {
			t.Fatalf("ok=%v err=%v calls=%d", ok, err, calls)
		}
	}
}

func TestEmbyOpenListPlanDeletesVideoAndSidecarWithDownloadURLs(t *testing.T) {
	embyProviderTestLogger(t)
	config, token, video := setupEmbyProviderDBTest(t)
	entries := map[string]openlist.FileListItemInfo{}
	writes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/fs/list":
			content := make([]openlist.FileListItemInfo, 0, len(entries))
			for _, file := range entries {
				content = append(content, file)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"content": content, "total": len(content)}})
		case "/api/fs/get":
			var body struct {
				Path string `json:"path"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			file, found := entries[path.Base(body.Path)]
			if !found {
				t.Errorf("unexpected detail of absent file %q", body.Path)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": file})
		case "/api/fs/remove":
			var body struct {
				Dir   string   `json:"dir"`
				Names []string `json:"names"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			slices.Sort(body.Names)
			if body.Dir != "/movies" || !slices.Equal(body.Names, []string{"movie.mkv", "movie.nfo"}) {
				t.Errorf("wrong deletion scope: %+v", body)
			}
			writes++
			for _, name := range body.Names {
				delete(entries, name)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success"})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer server.Close()
	var account models.Account
	if err := db.Db.First(&account, video.AccountId).Error; err != nil {
		t.Fatal(err)
	}
	account.SourceType, account.BaseUrl, account.Username = models.SourceTypeOpenList, server.URL, "user"
	if err := db.Db.Save(&account).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&models.SyncPath{}).Where("id = ?", video.SyncPathId).Updates(map[string]any{"source_type": models.SourceTypeOpenList, "remote_root_id": "/movies"}).Error; err != nil {
		t.Fatal(err)
	}
	video.SourceType, video.FileId, video.ParentId = models.SourceTypeOpenList, "/movies/movie.mkv", "/movies"
	video.RemoteObjectId, video.ContentSHA1, video.V115PickCode = "video-object", "video-hash", ""
	videoURL := cloudtypes.MakeOpenListUrl(server.URL, "test-sign", video.FileId)
	if err := db.Db.Save(&video).Error; err != nil {
		t.Fatal(err)
	}
	sidecar := video
	sidecar.BaseModel = models.BaseModel{}
	sidecar.FileId, sidecar.FileName = "/movies/movie.nfo", "movie.nfo"
	sidecar.LocalFilePath = filepath.Join(filepath.Dir(video.LocalFilePath), "movie.nfo")
	sidecar.RemoteObjectId, sidecar.ContentSHA1, sidecar.V115PickCode = "nfo-object", "nfo-hash", ""
	sidecar.IsVideo, sidecar.IsMeta = false, true
	if err := db.Db.Create(&sidecar).Error; err != nil {
		t.Fatal(err)
	}
	for _, file := range []models.SyncFile{video, sidecar} {
		entries[file.FileName] = openlist.FileListItemInfo{Name: file.FileName, ID: file.RemoteObjectId, Size: file.FileSize, Modified: time.UnixMilli(file.ModifiedAt).UTC().Format(time.RFC3339), HashInfoMap: map[string]string{"sha1": file.ContentSHA1}}
	}
	entries["notes.txt"] = openlist.FileListItemInfo{Name: "notes.txt", ID: "unknown-object"}
	if err := db.Db.Model(config).Update("delete_netdisk_enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	snapshot := snapshotForProviderTestFile(video)
	snapshot.Item.MediaSourcePath, snapshot.Sources[0].Path, snapshot.Sources[0].PickCode = videoURL, videoURL, videoURL
	if err := ApplyEmbySnapshots(token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	var input models.EmbyDeletionInput
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		var err error
		input, err = CaptureEmbyDeletionTx(tx, models.MediaServerEmby, token.ServerID, "101", "Movie")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	client := openlist.NewTemporaryClient(server.URL, "user", "password", "token")
	t.Cleanup(func() { _ = client.Close() })
	provider := &embyDeleteProvider{source: models.SourceTypeOpenList, accountID: account.ID, accountIdentity: models.EmbyAccountIdentity(account), openlist: client}
	plan, err := BuildEmbyDeletionPlan(t.Context(), input, func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return provider, nil }, allowEmbyDeleteTest)
	if err != nil || len(plan.Issues) != 0 || len(plan.Targets) != 2 {
		t.Fatalf("targets=%d issues=%v error=%v", len(plan.Targets), plan.Issues, err)
	}
	for _, target := range plan.Targets {
		if target.File.OpenlistObjectID == "" || strings.Contains(target.File.PickCode, "test-sign") || target.Key != EmbyDeletionFileKey(target.File) {
			t.Fatalf("frozen OpenList identity or key changed: %+v", target)
		}
	}
	results := ExecuteEmbyDeletionBatch(t.Context(), plan, plan.Targets, provider, allowEmbyDeleteTest, func([]models.EmbyDeletionTarget) error { return nil })
	if writes != 1 || len(results) != 2 || len(entries) != 1 || entries["notes.txt"].ID == "" {
		t.Fatalf("writes=%d results=%+v remaining=%v", writes, results, entries)
	}
	for _, result := range results {
		if result.Outcome != models.EmbyDeletionDeleted {
			t.Fatalf("unfinished target: %+v", result)
		}
	}
}

func TestEmbyRemoteMatchesCrossCloudSameSecondAlignment(t *testing.T) {
	base := func(source models.SourceType, frozenMTime, remoteMTime int64) (models.EmbyFrozenFile, models.EmbyRemoteFile) {
		frozen := models.EmbyFrozenFile{
			SourceType: source,
			FileID:     "file-1",
			ParentID:   "dir-1",
			Path:       "/media",
			FileName:   "movie.mkv",
			FileSize:   4096,
			MTime:      frozenMTime,
		}
		remote := models.EmbyRemoteFile{
			FileID:   "file-1",
			ParentID: "dir-1",
			Path:     "/media",
			FileName: "movie.mkv",
			FileSize: 4096,
			MTime:    remoteMTime,
		}
		switch source {
		case models.SourceType115:
			frozen.PickCode = "pick-1"
			remote.PickCode = "pick-1"
		case models.SourceTypeBaiduPan:
			frozen.FileID = "/media/movie.mkv"
			frozen.PickCode = "101"
			frozen.ParentID = "/media"
			remote.FileID = "101"
			remote.ParentID = "/media"
		}
		return frozen, remote
	}

	tests := []struct {
		name        string
		source      models.SourceType
		frozenMTime int64
		remoteMTime int64
		want        bool
	}{
		{
			name:        "115_本地亚秒.456ms与远端整秒.000ms经SameSecondUnixMilli匹配",
			source:      models.SourceType115,
			frozenMTime: 1_700_000_000_456,
			remoteMTime: 1_700_000_000_000,
			want:        true,
		},
		{
			name:        "百度网盘_本地亚秒.999ms与远端整秒.000ms经SameSecondUnixMilli匹配",
			source:      models.SourceTypeBaiduPan,
			frozenMTime: 1_700_000_000_999,
			remoteMTime: 1_700_000_000_000,
			want:        true,
		},
		{
			name:        "OpenList_同秒不同亚秒毫秒匹配",
			source:      models.SourceTypeOpenList,
			frozenMTime: 1_700_000_000_456,
			remoteMTime: 1_700_000_000_123,
			want:        true,
		},
		{
			name:        "115_跨秒1ms边界(.999ms vs 下一秒.000ms)拒绝",
			source:      models.SourceType115,
			frozenMTime: 1_700_000_000_999,
			remoteMTime: 1_700_000_001_000,
			want:        false,
		},
		{
			name:        "百度网盘_不同秒拒绝",
			source:      models.SourceTypeBaiduPan,
			frozenMTime: 1_700_000_000_456,
			remoteMTime: 1_700_000_001_000,
			want:        false,
		},
		{
			name:        "115_远端mtime缺失为0时拒绝",
			source:      models.SourceType115,
			frozenMTime: 1_700_000_000_456,
			remoteMTime: 0,
			want:        false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frozen, remote := base(tt.source, tt.frozenMTime, tt.remoteMTime)
			if got := embyRemoteMatches(frozen, remote); got != tt.want {
				t.Fatalf("embyRemoteMatches(%s, frozen=%d, remote=%d) = %v，期望 %v",
					tt.source, tt.frozenMTime, tt.remoteMTime, got, tt.want)
			}
		})
	}
}
