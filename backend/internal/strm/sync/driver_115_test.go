package syncstrm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestOpen115DriverFailureLogsDoNotExposeUpstreamCause(t *testing.T) {
	const secret = "opaque-sync-list-cause"
	requestErr := v115open.NewOpenAPIError(123456, secret)
	oldList, oldLevel := list115FilesPage, helpers.ConfiguredLogLevel()
	t.Cleanup(func() {
		list115FilesPage = oldList
		helpers.SetGlobalLogLevel(oldLevel)
	})
	helpers.SetGlobalLogLevel(helpers.LogLevelDebug)
	calls := 0
	list115FilesPage = func(context.Context, *v115open.OpenClient, string, bool, bool, bool, int, int) (*v115open.FileListResp, error) {
		calls++
		return nil, requestErr
	}
	var output bytes.Buffer
	driver := NewOpen115Driver(nil)
	driver.SetSyncStrm(&SyncStrm{
		threadSettings: models.SettingThreadAndRapidWait{SettingThreads: models.SettingThreads{FileListPageSize: 100}},
		Sync:           &models.Sync{}, Logger: &helpers.QLogger{Logger: log.New(&output, "", 0)},
	})
	files, err := driver.GetNetFileFiles(t.Context(), "/media", "dir-1")
	if files != nil || err != requestErr || calls != 1 {
		t.Fatalf("文件列表失败改变了返回或调用次数: files=%v err=%v calls=%d", files, err, calls)
	}
	if strings.Contains(output.String(), secret) || !strings.Contains(output.String(), "获取 115 网盘文件列表失败") || !strings.Contains(output.String(), "dir-1") {
		t.Fatalf("同步日志泄露原始错误或缺少操作标识: %s", output.String())
	}
}

func TestOpen115DriverGetNetFileFilesAccumulatesAllPages(t *testing.T) {
	oldAppLogger, oldV115Log := helpers.AppLogger, helpers.V115Log
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	var offsets []int
	originalList115FilesPage := list115FilesPage
	list115FilesPage = func(_ context.Context, _ *v115open.OpenClient, parentPathID string, _ bool, _ bool, _ bool, offset int, limit int) (*v115open.FileListResp, error) {
		offsets = append(offsets, offset)
		if parentPathID != "dir-1" {
			t.Fatalf("parentPathID = %s，期望 dir-1", parentPathID)
		}
		files := make([]v115open.File, 0, limit)
		for i := offset; i < offset+limit && i < 250; i++ {
			files = append(files, v115open.File{
				FileId:       fmt.Sprintf("file-%d", i),
				Aid:          "1",
				FileCategory: v115open.TypeFile,
				FileName:     "movie.mkv",
				PickCode:     "pick-code",
				FileSize:     1024,
				Sha1:         "sha1",
				Utime:        200,
				Ptime:        100,
			})
		}
		return &v115open.FileListResp{
			RespBaseBool: v115open.RespBaseBool[[]v115open.File]{Data: files},
			Count:        250,
		}, nil
	}
	t.Cleanup(func() {
		list115FilesPage = originalList115FilesPage
		helpers.AppLogger, helpers.V115Log = oldAppLogger, oldV115Log
	})

	driver := NewOpen115Driver(nil)
	driver.SetSyncStrm(&SyncStrm{
		threadSettings: models.SettingThreadAndRapidWait{SettingThreads: models.SettingThreads{FileListPageSize: 100}},
		Sync:           &models.Sync{}, Logger: helpers.AppLogger,
		lastProgressPublishedAt: time.Now(),
	})

	files, err := driver.GetNetFileFiles(context.Background(), "/remote/movies", "dir-1")
	if err != nil {
		t.Fatalf("获取 115 文件列表失败: %v", err)
	}
	if len(files) != 250 {
		t.Fatalf("文件数量 = %d，期望 250", len(files))
	}
	if !slices.Equal(offsets, []int{0, 100, 200}) {
		t.Fatalf("分页偏移 = %v，期望完整的三页", offsets)
	}
	if files[0].FileId != "file-0" || files[249].FileId != "file-249" {
		t.Fatalf("分页结果顺序错误，first=%s last=%s", files[0].FileId, files[249].FileId)
	}
	if files[0].MTime != 200_000 {
		t.Fatalf("文件修改时间 = %d，期望使用 115 upt 字段转换的 200000ms", files[0].MTime)
	}
}

func TestOpen115DriverExcludesPlaybackFilesAfterResolvingPath(t *testing.T) {
	originalList := list115FilesPage
	t.Cleanup(func() {
		list115FilesPage = originalList
	})
	for _, tt := range []struct {
		name         string
		parent       string
		responsePath string
		fileName     string
		fileType     v115open.FileType
		want         int
	}{
		{name: "根目录列出临时目录", parent: "/", fileName: "多端播放", fileType: v115open.TypeDir},
		{name: "临时目录直接列出副本", parent: "/多端播放", fileName: "movie.mkv", fileType: v115open.TypeFile},
		{name: "路径为空时使用列表补齐", responsePath: "多端播放/child", fileName: "movie.mkv", fileType: v115open.TypeFile},
		{name: "目录移动后以列表路径过滤", parent: "/Media", responsePath: "多端播放", fileName: "movie.mkv", fileType: v115open.TypeFile},
		{name: "同名非根目录保留", parent: "/Media", responsePath: "Media", fileName: "多端播放", fileType: v115open.TypeDir, want: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			list115FilesPage = func(context.Context, *v115open.OpenClient, string, bool, bool, bool, int, int) (*v115open.FileListResp, error) {
				return &v115open.FileListResp{
					RespBaseBool: v115open.RespBaseBool[[]v115open.File]{Data: []v115open.File{{
						FileId: "entry", FileName: tt.fileName, FileCategory: tt.fileType, Aid: "1",
					}}},
					PathStr: tt.responsePath,
					Count:   1,
				}, nil
			}
			driver := NewOpen115Driver(nil)
			driver.SetSyncStrm(&SyncStrm{
				threadSettings: models.SettingThreadAndRapidWait{SettingThreads: models.SettingThreads{FileListPageSize: 100}},
				Sync:           &models.Sync{}, Logger: &helpers.QLogger{Logger: log.New(io.Discard, "", 0)},
				lastProgressPublishedAt: time.Now(),
			})
			files, err := driver.GetNetFileFiles(context.Background(), tt.parent, "parent")
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != tt.want || driver.s.TotalFile != int64(tt.want) {
				t.Fatalf("扫描得到 %d 条文件、计数 %d，期望 %d", len(files), driver.s.TotalFile, tt.want)
			}
		})
	}
}

func TestOpen115DriverCreateDirPreservesAuthenticationFailure(t *testing.T) {
	for _, stage := range []string{"probe", "create"} {
		t.Run(stage, func(t *testing.T) {
			logger := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
			oldLogger := helpers.V115Log
			helpers.V115Log = logger
			t.Cleanup(func() { helpers.V115Log = oldLogger })
			target := t.TempDir()
			driver := NewOpen115Driver(v115open.NewClient(9902, "fixture", "", ""))
			s := &SyncStrm{
				Context:      t.Context(),
				Account:      &models.Account{SourceType: models.SourceType115},
				TargetPath:   target,
				Sync:         &models.Sync{},
				Logger:       logger,
				memSyncCache: NewMemorySyncCache(1),
			}
			path, prefix := filepath.Join(target, "media", "extras"), "查询目录失败"
			if stage == "create" {
				// 已知父目录存在且目标附属目录缺席时直接进入创建阶段，缺失凭证在客户端本地拒绝，不发远端请求。
				s.SourcePath = "/media"
				s.SourcePathId = "10"
				s.sync115 = &Sync115{
					pathIDs:    map[string]string{"/media": "10"},
					absentDirs: map[string]bool{"/media/extras": true},
				}
				prefix = "创建目录失败"
			}
			driver.SetSyncStrm(s)
			_, _, err := driver.CreateDirRecursively(t.Context(), path)
			apiErr, ok := errors.AsType[*v115open.OpenAPIError](err)
			if !ok || apiErr.Code != v115open.ACCESS_AUTH_INVALID || !isFatalSyncError(err) {
				t.Fatalf("authentication identity lost: %v", err)
			}
			if !strings.HasPrefix(err.Error(), prefix) {
				t.Fatalf("failure stage=%v, want %s", err, stage)
			}
		})
	}
}

type open115DirectoryTransport func(*http.Request) (any, error)

func (transport open115DirectoryTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := transport(request)
	if err != nil {
		return nil, err
	}
	recorder := httptest.NewRecorder()
	recorder.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(recorder).Encode(body); err != nil {
		return nil, err
	}
	response := recorder.Result()
	response.Request = request
	return response, nil
}

func TestOpen115DriverSkipsExcludedAttachments(t *testing.T) {
	for _, tt := range []struct {
		name     string
		exact    []string
		patterns []string
	}{
		{name: "directory_name", exact: []string{"extras"}},
		{name: "directory_regex", patterns: []string{"^extras$"}},
		{name: "ancestor_name", exact: []string{"film"}},
		{name: "file_name", exact: []string{"a.nfo", "b.nfo"}},
		{name: "file_regex", patterns: []string{"^[ab]\\.nfo$"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			account, syncPath := setupStrmExclusionTestDB(t)
			s := newSyncStrm(account, syncPath.ID, "Media", "root", t.TempDir(), SyncStrmConfig{
				MetaExt: []string{".nfo"}, EnableDownloadMeta: 1,
				NetNotFoundFileAction: models.SyncTreeItemMetaActionUpload,
				ExcludeNames:          tt.exact,
				ExcludeNameRegexes:    tt.patterns,
			}, false, 0, false, false)
			t.Cleanup(s.Cancel)
			// Start115Sync 即使未取得附件目录信息，也会先初始化本轮状态。
			s.sync115 = &Sync115{}
			localDir := filepath.Join(s.GetLocalBaseDir(), "Film", "extras")
			for _, name := range []string{"a.nfo", "b.nfo"} {
				writeScopeFile(t, filepath.Join(localDir, name))
			}
			requests := 0
			client := v115open.NewClient(account.ID, "fixture", "fixture-token", "")
			client.SetTransport(open115DirectoryTransport(func(request *http.Request) (any, error) {
				requests++
				return map[string]any{"state": true, "data": []any{}}, nil
			}))
			driver := NewOpen115Driver(client)
			driver.SetSyncStrm(s)
			s.SyncDriver = driver

			if err := s.compareLocalFilesWithTempTable(); err != nil {
				t.Fatal(err)
			}
			var uploads []models.DbUploadTask
			if err := db.Db.Where("sync_path_id = ?", s.SyncPathId).Order("file_name").Find(&uploads).Error; err != nil {
				t.Fatal(err)
			}
			if s.NewUpload != 0 || len(uploads) != 0 || requests != 0 {
				t.Fatalf("excluded attachments must not upload or query: uploads=%d tasks=%d requests=%d", s.NewUpload, len(uploads), requests)
			}
			for _, name := range []string{"a.nfo", "b.nfo"} {
				requireScopeFile(t, filepath.Join(localDir, name), true)
			}
			if failures := s.scanResultSnapshot().Failures; len(failures) != 0 {
				t.Fatalf("unexpected failures: %+v", failures)
			}
		})
	}
}

func TestOpen115DriverCreateDirReusesExistingDirectory(t *testing.T) {
	for _, mode := range []string{"probe", "current_evidence"} {
		t.Run(mode, func(t *testing.T) {
			s, host := new115UploadParentSync(t)
			remote := "/Media/Empty/extras"
			if mode == "current_evidence" {
				s.sync115 = &Sync115{
					pathIDs: map[string]string{remote: "existing-extras"},
					paths: map[string]verified115Path{
						"existing-extras": {path: "Media/Empty/extras", parentID: host.FileId, within: true},
					},
				}
			}
			probes, creates := 0, 0
			client := v115open.NewClient(s.Account.ID, "fixture", "fixture-token", "")
			client.SetTransport(open115DirectoryTransport(func(request *http.Request) (any, error) {
				if err := request.ParseForm(); err != nil {
					return nil, err
				}
				if request.URL.Path == "/open/folder/add" {
					creates++
					return nil, errors.New("unexpected directory creation")
				}
				probes++
				if request.Method != http.MethodPost || request.URL.Path != "/open/folder/get_info" || request.Form.Get("path") != remote {
					t.Errorf("unexpected request: %s %s %s", request.Method, request.URL.Path, request.Form.Encode())
				}
				return map[string]any{"state": true, "data": v115open.FileDetail{
					FileId: "existing-extras", FileName: "extras", FileCategory: v115open.TypeDir,
					Paths: []v115open.FileDetailPath{{FileId: "root", Name: "Media"}, {FileId: host.FileId, Name: "Empty"}},
				}}, nil
			}))
			driver := NewOpen115Driver(client)
			driver.SetSyncStrm(s)
			id, path, err := driver.CreateDirRecursively(t.Context(), filepath.Join(host.LocalFilePath, "extras"))
			wantProbes := 0
			if mode == "probe" {
				wantProbes = 1
			}
			if err != nil || id != "existing-extras" || path != remote || probes != wantProbes || creates != 0 {
				t.Fatalf("existing directory: id=%s path=%s err=%v probes=%d creates=%d", id, path, err, probes, creates)
			}
		})
	}
}

func TestOpen115DriverUploadsToCachedDirectory(t *testing.T) {
	s, host := new115UploadParentSync(t)
	s.sync115 = &Sync115{}
	local := filepath.Join(host.LocalFilePath, "extras", "movie.nfo")
	writeScopeFile(t, local)
	for _, directory := range []*SyncFileCache{
		{FileId: host.FileId, ParentId: "root", Path: "Media", FileName: "Empty", FileType: v115open.TypeDir},
		{FileId: "existing-extras", ParentId: host.FileId, Path: "Media/Empty", FileName: "extras", FileType: v115open.TypeDir},
	} {
		directory.GetLocalFilePath(s.TargetPath, s.SourcePath)
		s.memSyncCache.Insert(directory)
	}
	requests := 0
	client := v115open.NewClient(s.Account.ID, "fixture", "fixture-token", "")
	client.SetTransport(open115DirectoryTransport(func(*http.Request) (any, error) {
		requests++
		return nil, errors.New("unexpected directory request")
	}))
	driver := NewOpen115Driver(client)
	driver.SetSyncStrm(s)
	s.SyncDriver = driver
	if err := s.compareLocalFilesWithTempTable(); err != nil {
		t.Fatal(err)
	}
	var uploads []models.DbUploadTask
	if err := db.Db.Where("sync_path_id = ?", s.SyncPathId).Find(&uploads).Error; err != nil {
		t.Fatal(err)
	}
	if requests != 0 || s.NewUpload != 1 || len(uploads) != 1 {
		t.Fatalf("cached directory: requests=%d uploads=%d tasks=%d", requests, s.NewUpload, len(uploads))
	}
	if uploads[0].RemotePathId != "existing-extras" || normalizeStrmRemotePath(uploads[0].RemoteFullPath) != "/Media/Empty/extras/movie.nfo" {
		t.Fatalf("wrong upload destination: %+v", uploads[0])
	}
	requireScopeFile(t, local, true)
}

func TestOpen115DriverMappedUploadUsesParentIdentity(t *testing.T) {
	for _, mode := range []string{"created", "listed", "cached", "ambiguous_host", "ordinary", "incomplete_list"} {
		t.Run(mode, func(t *testing.T) {
			account, sp := setupStrmExclusionTestDB(t)
			s := newSyncStrm(account, sp.ID, "Media", "10", t.TempDir(), SyncStrmConfig{
				MetaExt: []string{".nfo"}, EnableDownloadMeta: 1,
				NetNotFoundFileAction: models.SyncTreeItemMetaActionUpload,
			}, false, 0, false, false)
			t.Cleanup(func() { s.Cancel(); s.Logger.Close() })
			s.sync115 = &Sync115{}
			hostID, hostPath := "20", "Media/A"
			parts := []v115open.FileParentPath{{FileId: "10", Name: "Media"}, {FileId: "20", Name: "A"}}
			facts := map[string]verified115Path{
				"10": {path: "Media", name: "Media", parentID: "0", localPath: "Media", within: true, root: true},
				"20": {path: "Media/A", name: "A", parentPath: "Media", parentID: "10", localPath: "Media/A", within: true},
			}
			if mode == "ambiguous_host" {
				hostID, hostPath = "21", "Media/A/B"
				parts = append(parts, v115open.FileParentPath{FileId: "21", Name: "B"})
				facts["21"] = verified115Path{path: hostPath, name: "B", parentPath: "Media/A", parentID: "20", localPath: hostPath, within: true}
				facts["31"] = verified115Path{path: hostPath, name: "A/B", parentPath: "Media", parentID: "10", localPath: "Media/A／B", within: true}
			}
			aliasName := strings.TrimPrefix(hostPath, "Media/") + "/extras"
			if mode == "ordinary" {
				aliasName = "Unrelated/Folder"
			}
			facts["30"] = verified115Path{path: "Media/" + aliasName, name: aliasName, parentPath: "Media", parentID: "10",
				localPath: "Media/" + helpers.Local115Name(aliasName), within: true}
			remoteDir := hostPath + "/extras"
			if mode == "cached" {
				facts["40"] = verified115Path{path: remoteDir, name: "extras", parentPath: hostPath, parentID: hostID, localPath: remoteDir, within: true}
			}
			if err := s.publish115Paths(s.Context, facts); err != nil {
				t.Fatal(err)
			}
			if err := s.apply115Paths(); err != nil {
				t.Fatal(err)
			}
			localDir := filepath.Join(s.TargetPath, remoteDir)
			for _, name := range []string{"a.nfo", "b.nfo"} {
				writeScopeFile(t, filepath.Join(localDir, name))
			}
			lookups, lists, creates := 0, 0, 0
			client := v115open.NewClient(account.ID, "fixture", "fixture-token", "")
			client.SetTransport(open115DirectoryTransport(func(request *http.Request) (any, error) {
				if err := request.ParseForm(); err != nil {
					return nil, err
				}
				switch request.URL.Path {
				case "/open/folder/get_info":
					lookups++
					if mode != "ordinary" || request.Form.Get("path") != normalizeStrmRemotePath(remoteDir) {
						t.Fatalf("不应按拼平路径查询：%s", request.Form.Encode())
					}
					return map[string]any{"state": true, "data": v115open.FileDetail{
						FileId: "40", FileName: "extras", FileCategory: v115open.TypeDir,
						Paths: []v115open.FileDetailPath{{FileId: "10", Name: "Media"}, {FileId: "20", Name: "A"}},
					}}, nil
				case "/open/ufile/files":
					lists++
					if request.Form.Get("cid") != hostID {
						t.Fatalf("列举了错误父目录：%s", request.Form.Encode())
					}
					var children []v115open.File
					if mode == "listed" {
						children = []v115open.File{{FileId: "40", Pid: hostID, FileName: "extras", FileCategory: v115open.TypeDir, Aid: "1"}}
					}
					count := len(children)
					if mode == "incomplete_list" {
						count = 1
					}
					return v115open.FileListResp{Count: count, Path: parts, PathStr: hostPath,
						RespBaseBool: v115open.RespBaseBool[[]v115open.File]{State: true, Data: children}}, nil
				case "/open/folder/add":
					creates++
					if request.Form.Get("pid") != hostID || request.Form.Get("file_name") != "extras" {
						t.Fatalf("在错误父目录补建：%s", request.Form.Encode())
					}
					return map[string]any{"state": true, "data": v115open.MkDirData{FileId: "40", FileName: "extras"}}, nil
				default:
					t.Fatalf("意外网盘请求：%s %s", request.Method, request.URL.Path)
					return nil, errors.New("unexpected directory request")
				}
			}))
			driver := NewOpen115Driver(client)
			driver.SetSyncStrm(s)
			s.SyncDriver = driver
			if err := s.compareLocalFilesWithTempTable(); err != nil {
				t.Fatal(err)
			}
			var uploads []models.DbUploadTask
			if err := db.Db.Where("sync_path_id = ?", s.SyncPathId).Find(&uploads).Error; err != nil {
				t.Fatal(err)
			}
			if mode == "incomplete_list" {
				if len(uploads) != 0 || s.NewUpload != 0 || lookups != 0 || lists != 1 || creates != 0 || len(s.scanResultSnapshot().Failures) == 0 {
					t.Fatalf("缺页不能用于补建：tasks=%d uploads=%d path/list/create=%d/%d/%d failures=%+v", len(uploads), s.NewUpload, lookups, lists, creates, s.scanResultSnapshot().Failures)
				}
				for _, name := range []string{"a.nfo", "b.nfo"} {
					requireScopeFile(t, filepath.Join(localDir, name), true)
				}
				return
			}
			if len(uploads) != 2 || s.NewUpload != 2 {
				t.Fatalf("元数据未正常入队：tasks=%d uploads=%d failures=%+v", len(uploads), s.NewUpload, s.scanResultSnapshot().Failures)
			}
			for _, upload := range uploads {
				if upload.RemotePathId != "40" || normalizeStrmRemotePath(filepath.Dir(upload.RemoteFullPath)) != normalizeStrmRemotePath(remoteDir) {
					t.Fatalf("实际上传目标错误：%+v", upload)
				}
				requireScopeFile(t, upload.LocalFullPath, true)
			}
			wantLookups, wantLists, wantCreates := 0, 1, 1
			if mode == "listed" {
				wantCreates = 0
			} else if mode == "cached" {
				wantLists, wantCreates = 0, 0
			} else if mode == "ordinary" {
				wantLookups, wantLists, wantCreates = 1, 0, 0
			}
			if lookups != wantLookups || lists != wantLists || creates != wantCreates {
				t.Fatalf("path/list/create=%d/%d/%d want=%d/%d/%d", lookups, lists, creates, wantLookups, wantLists, wantCreates)
			}
			if failures := s.scanResultSnapshot().Failures; len(failures) != 0 {
				t.Fatalf("合法目录不应被保护性拒绝：%+v", failures)
			}
		})
	}
}

func TestOpen115DriverCreateDirRequiresCurrentEvidence(t *testing.T) {
	for _, mode := range []string{"target_unknown", "host_unknown", "host_absent", "host_confirmed"} {
		t.Run(mode, func(t *testing.T) {
			s, host := new115UploadParentSync(t)
			s.Config.ExcludeNames = []string{"unrelated"}
			s.sync115 = &Sync115{}
			remote := "/Media/Empty/extras"
			if mode != "target_unknown" {
				s.sync115.absentDirs = map[string]bool{remote: true}
			}
			if mode == "host_absent" {
				s.sync115.absentDirs["/Media/Empty"] = true
			}
			if mode == "host_confirmed" {
				s.sync115.pathIDs = map[string]string{"/Media/Empty": host.FileId}
				s.sync115.paths = map[string]verified115Path{host.FileId: {path: "Media/Empty", parentID: "root", within: true}}
			}
			requests := 0
			client := v115open.NewClient(s.Account.ID, "fixture", "fixture-token", "")
			client.SetTransport(open115DirectoryTransport(func(request *http.Request) (any, error) {
				requests++
				if err := request.ParseForm(); err != nil {
					return nil, err
				}
				if mode != "host_confirmed" || request.Method != http.MethodPost || request.URL.Path != "/open/folder/add" ||
					request.Form.Get("pid") != host.FileId || request.Form.Get("file_name") != "extras" {
					t.Errorf("unexpected directory request: %s %s %s", request.Method, request.URL.Path, request.Form.Encode())
					return map[string]any{"state": false, "code": 430004}, nil
				}
				return map[string]any{"state": true, "data": v115open.MkDirData{FileId: "created-extras", FileName: "extras"}}, nil
			}))
			driver := NewOpen115Driver(client)
			driver.SetSyncStrm(s)
			id, path, err := driver.CreateDirRecursively(t.Context(), filepath.Join(host.LocalFilePath, "extras"))
			if mode != "host_confirmed" {
				if err == nil || requests != 0 {
					t.Fatalf("unconfirmed or absent ordinary host must not be recreated: id=%s err=%v requests=%d", id, err, requests)
				}
				return
			}
			if err != nil || id != "created-extras" || path != remote || requests != 1 {
				t.Fatalf("confirmed host creation: id=%s path=%s err=%v requests=%d", id, path, err, requests)
			}
			if known, absent, err := s.known115UploadDirectory(remote); err != nil || known != id || absent {
				t.Fatalf("created directory not confirmed: id=%s absent=%v err=%v", known, absent, err)
			}
		})
	}
}

func TestOpen115DriverRetriesOnOpenAPIRateLimit(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{name: "code_770004", err: v115open.NewOpenAPIError(v115open.REQUEST_RATE_LIMIT_CODE, "访问频率过高")},
		{name: "http_429", err: &v115open.OpenAPIError{HTTPStatus: http.StatusTooManyRequests, Message: "too many requests"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oldList := list115FilesPage
			oldWait := wait115RateLimitRetry
			t.Cleanup(func() {
				list115FilesPage = oldList
				wait115RateLimitRetry = oldWait
			})

			waits := 0
			wait115RateLimitRetry = func(ctx context.Context) error {
				waits++
				return ctx.Err()
			}

			// 1. GetNetFileFiles 遇到 OpenAPIError 限流应重试并成功返回。
			calls := 0
			list115FilesPage = func(_ context.Context, _ *v115open.OpenClient, _ string, _, _, _ bool, _, _ int) (*v115open.FileListResp, error) {
				calls++
				if calls == 1 {
					return nil, tc.err
				}
				return &v115open.FileListResp{
					RespBaseBool: v115open.RespBaseBool[[]v115open.File]{
						Data: []v115open.File{{FileId: "f1", FileName: "movie.mkv", PickCode: "p1", Aid: "1", FileCategory: v115open.TypeFile}},
					},
					Count:   1,
					PathStr: "/Media",
					Path: []v115open.FileParentPath{
						{FileId: json.Number("0"), Name: "根目录"},
						{FileId: json.Number("10"), Name: "Media"},
					},
				}, nil
			}
			driver := NewOpen115Driver(nil)
			driver.SetSyncStrm(&SyncStrm{
				threadSettings: models.SettingThreadAndRapidWait{SettingThreads: models.SettingThreads{FileListPageSize: 100}},
				Sync:           &models.Sync{},
				Logger:         &helpers.QLogger{Logger: log.New(io.Discard, "", 0)},
			})
			files, err := driver.GetNetFileFiles(t.Context(), "/Media", "10")
			if err != nil || len(files) != 1 || calls != 2 || waits != 1 {
				t.Fatalf("GetNetFileFiles rate limit retry failed: files=%d calls=%d waits=%d err=%v", len(files), calls, waits, err)
			}

			// 2. GetDirsByPath 遇到 OpenAPIError 限流应重试并成功返回。
			calls = 0
			waits = 0
			list115FilesPage = func(_ context.Context, _ *v115open.OpenClient, _ string, _, _, _ bool, _, _ int) (*v115open.FileListResp, error) {
				calls++
				if calls == 1 {
					return nil, tc.err
				}
				return &v115open.FileListResp{
					RespBaseBool: v115open.RespBaseBool[[]v115open.File]{
						Data: []v115open.File{{FileId: "20", Pid: "10", FileName: "Sub", Aid: "1", FileCategory: v115open.TypeDir}},
					},
					Count:   1,
					PathStr: "/Media",
					Path: []v115open.FileParentPath{
						{FileId: json.Number("0"), Name: "根目录"},
						{FileId: json.Number("10"), Name: "Media"},
					},
				}, nil
			}
			dirs, err := driver.GetDirsByPath(t.Context(), "/Media", "10")
			if err != nil || len(dirs) != 1 || calls != 2 || waits != 1 {
				t.Fatalf("GetDirsByPath rate limit retry failed: dirs=%d calls=%d waits=%d err=%v", len(dirs), calls, waits, err)
			}
		})
	}
}

func TestOpen115DriverCreateDirUsesPosixRemotePaths(t *testing.T) {
	logger := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	oldLogger := helpers.V115Log
	helpers.V115Log = logger
	t.Cleanup(func() { helpers.V115Log = oldLogger })

	target := t.TempDir()
	var probedPaths []string
	var createdNames []string
	client := v115open.NewClient(9910, "fixture", "fixture-token", "")
	client.SetTransport(open115DirectoryTransport(func(request *http.Request) (any, error) {
		switch request.URL.Path {
		case "/open/folder/get_info":
			if err := request.ParseForm(); err != nil {
				return nil, err
			}
			p := request.Form.Get("path")
			probedPaths = append(probedPaths, p)
			if p == "/Media" {
				return map[string]any{"state": true, "data": map[string]any{"file_id": "cid-media", "file_name": "Media", "file_category": "0"}}, nil
			}
			return map[string]any{"state": false, "code": 430004, "message": "not found"}, nil
		case "/open/folder/add":
			if err := request.ParseForm(); err != nil {
				return nil, err
			}
			createdNames = append(createdNames, request.Form.Get("file_name"))
			return map[string]any{"state": true, "data": v115open.MkDirData{FileId: "cid-extras", FileName: request.Form.Get("file_name")}}, nil
		default:
			t.Errorf("unexpected request: %s", request.URL.Path)
			return map[string]any{"state": false}, nil
		}
	}))
	driver := NewOpen115Driver(client)
	driver.SetSyncStrm(&SyncStrm{
		TargetPath:   target,
		SourcePath:   "/Media",
		Sync:         &models.Sync{},
		Logger:       logger,
		memSyncCache: NewMemorySyncCache(1),
	})
	id, remotePath, err := driver.CreateDirRecursively(t.Context(), filepath.Join(target, "Media", "extras"))
	if err != nil || id != "cid-extras" || remotePath != "/Media/extras" {
		t.Fatalf("CreateDirRecursively failed: id=%q remote=%q err=%v", id, remotePath, err)
	}
	for _, p := range probedPaths {
		if strings.Contains(p, `\`) {
			t.Fatalf("remote probe path contained OS backslash: %q", p)
		}
	}
	if !slices.Equal(createdNames, []string{"extras"}) {
		t.Fatalf("createdNames=%v, want [extras]", createdNames)
	}
}

func TestOpen115DriverCreateDirRecursivelyRootAndBounds(t *testing.T) {
	logger := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	oldLogger := helpers.V115Log
	helpers.V115Log = logger
	t.Cleanup(func() { helpers.V115Log = oldLogger })

	t.Run("root_source_with_sync115_creates_top_level_and_nested_upload_dirs", func(t *testing.T) {
		target := t.TempDir()
		var created []string
		client := v115open.NewClient(9911, "fixture", "fixture-token", "")
		client.SetTransport(open115DirectoryTransport(func(request *http.Request) (any, error) {
			if err := request.ParseForm(); err != nil {
				return nil, err
			}
			if request.URL.Path != "/open/folder/add" {
				t.Errorf("unexpected request: %s %s", request.Method, request.URL.Path)
				return map[string]any{"state": false}, nil
			}
			pid := request.Form.Get("pid")
			name := request.Form.Get("file_name")
			created = append(created, pid+":"+name)
			return map[string]any{"state": true, "data": v115open.MkDirData{FileId: "cid-" + name, FileName: name}}, nil
		}))
		cache := NewMemorySyncCache(1)
		s := &SyncStrm{
			Context:      t.Context(),
			TargetPath:   target,
			SourcePath:   "/",
			SourcePathId: "0",
			Sync:         &models.Sync{},
			Logger:       logger,
			memSyncCache: cache,
			sync115: &Sync115{
				completeDirs: map[string]bool{"0": true},
			},
		}
		driver := NewOpen115Driver(client)
		driver.SetSyncStrm(s)

		id, remotePath, err := driver.CreateDirRecursively(t.Context(), filepath.Join(target, "extras"))
		if err != nil || id != "cid-extras" || remotePath != "/extras" {
			t.Fatalf("top-level CreateDirRecursively(/extras) = (%q, %q, %v)", id, remotePath, err)
		}
		if !slices.Equal(created, []string{"0:extras"}) {
			t.Fatalf("created = %v, want [0:extras]", created)
		}
		cached, err := cache.GetByFileId("cid-extras")
		if err != nil || cached == nil || cached.ParentId != "0" || cached.Path != "/" || cached.FileName != "extras" {
			t.Fatalf("unexpected cached dir: %+v err=%v", cached, err)
		}
		if known, absent, err := s.known115UploadDirectory("/extras"); err != nil || known != "cid-extras" || absent {
			t.Fatalf("known115UploadDirectory(/extras) = (%q, %v, %v)", known, absent, err)
		}

		s.sync115.absentDirs = map[string]bool{"/extras/extrafanart": true}
		id, remotePath, err = driver.CreateDirRecursively(t.Context(), filepath.Join(target, "extras", "extrafanart"))
		if err != nil || id != "cid-extrafanart" || remotePath != "/extras/extrafanart" {
			t.Fatalf("nested CreateDirRecursively(/extras/extrafanart) = (%q, %q, %v)", id, remotePath, err)
		}
		if !slices.Equal(created, []string{"0:extras", "cid-extras:extrafanart"}) {
			t.Fatalf("created = %v, want [0:extras cid-extras:extrafanart]", created)
		}
	})

	t.Run("root_source_without_sync115_does_not_probe_or_mkdir_dot", func(t *testing.T) {
		target := t.TempDir()
		var probed, created []string
		client := v115open.NewClient(9912, "fixture", "fixture-token", "")
		client.SetTransport(open115DirectoryTransport(func(request *http.Request) (any, error) {
			if err := request.ParseForm(); err != nil {
				return nil, err
			}
			switch request.URL.Path {
			case "/open/folder/get_info":
				probed = append(probed, request.Form.Get("path"))
				return map[string]any{"state": false, "code": 430004, "message": "not found"}, nil
			case "/open/folder/add":
				pid := request.Form.Get("pid")
				name := request.Form.Get("file_name")
				created = append(created, pid+":"+name)
				return map[string]any{"state": true, "data": v115open.MkDirData{FileId: "cid-" + name, FileName: name}}, nil
			default:
				t.Errorf("unexpected request: %s", request.URL.Path)
				return map[string]any{"state": false}, nil
			}
		}))
		driver := NewOpen115Driver(client)
		driver.SetSyncStrm(&SyncStrm{
			Context:      t.Context(),
			TargetPath:   target,
			SourcePath:   "/",
			SourcePathId: "0",
			Sync:         &models.Sync{},
			Logger:       logger,
			memSyncCache: NewMemorySyncCache(1),
		})

		id, remotePath, err := driver.CreateDirRecursively(t.Context(), filepath.Join(target, "extras"))
		if err != nil || id != "cid-extras" || remotePath != "/extras" {
			t.Fatalf("CreateDirRecursively(/extras) = (%q, %q, %v)", id, remotePath, err)
		}
		if !slices.Equal(probed, []string{"/extras"}) {
			t.Fatalf("probed = %v, want [/extras]", probed)
		}
		if !slices.Equal(created, []string{"0:extras"}) {
			t.Fatalf("created = %v, want [0:extras]", created)
		}
	})

	t.Run("rejects_out_of_bounds_and_root_paths_without_remote_requests", func(t *testing.T) {
		target := t.TempDir()
		outside := t.TempDir()
		requests := 0
		client := v115open.NewClient(9913, "fixture", "fixture-token", "")
		client.SetTransport(open115DirectoryTransport(func(request *http.Request) (any, error) {
			requests++
			t.Errorf("unexpected remote request for invalid path: %s", request.URL.Path)
			return map[string]any{"state": false}, nil
		}))
		driver := NewOpen115Driver(client)
		if _, _, err := driver.CreateDirRecursively(t.Context(), filepath.Join(target, "extras")); err == nil {
			t.Fatal("nil SyncStrm must be rejected")
		}
		driver.SetSyncStrm(&SyncStrm{TargetPath: "", Sync: &models.Sync{}, Logger: logger})
		if _, _, err := driver.CreateDirRecursively(t.Context(), filepath.Join(target, "extras")); err == nil {
			t.Fatal("empty TargetPath must be rejected")
		}
		driver.SetSyncStrm(&SyncStrm{
			Context:      t.Context(),
			TargetPath:   target,
			SourcePath:   "/",
			SourcePathId: "0",
			Sync:         &models.Sync{},
			Logger:       logger,
			memSyncCache: NewMemorySyncCache(1),
		})
		for _, invalid := range []string{
			target,
			filepath.Join(target, "..", "escape"),
			filepath.Join(outside, "extras"),
		} {
			if _, _, err := driver.CreateDirRecursively(t.Context(), invalid); err == nil {
				t.Fatalf("invalid or out-of-bounds path %q must be rejected", invalid)
			}
		}
		if requests != 0 {
			t.Fatalf("invalid paths triggered %d remote requests, want 0", requests)
		}
	})
}
