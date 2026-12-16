package directoryupload

import (
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

var remoteClientTestAccountSeq atomic.Uint32

type mockRoundTripper func(*http.Request) (*http.Response, error)

func (fn mockRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestIsSameRemoteFileSupportsMultiHashAndRejectsMissingHash(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "sample.mkv")
	content := []byte("multi-hash-remote-file-content")
	if err := os.WriteFile(filePath, content, 0o600); err != nil {
		t.Fatal(err)
	}
	sha1Sum := sha1.Sum(content)
	md5Sum := md5.Sum(content)
	wantSHA1 := hex.EncodeToString(sha1Sum[:])
	wantMD5 := hex.EncodeToString(md5Sum[:])
	size := int64(len(content))

	tests := []struct {
		name       string
		remoteFile *RemoteFile
		want       bool
	}{
		{
			name:       "空远端文件返回 false",
			remoteFile: nil,
			want:       false,
		},
		{
			name:       "无可靠哈希时返回 false 交由 overwrite_mode 决策",
			remoteFile: &RemoteFile{ID: "fs-1", Name: "sample.mkv", Path: "/remote/sample.mkv", Size: size},
			want:       false,
		},
		{
			name:       "仅 SHA1 一致返回 true",
			remoteFile: &RemoteFile{ID: "f-1", SHA1: strings.ToUpper(wantSHA1), Size: size},
			want:       true,
		},
		{
			name:       "仅 MD5 一致且无 ID 的路径型文件返回 true",
			remoteFile: &RemoteFile{Name: "sample.mkv", Path: "/remote/sample.mkv", MD5: strings.ToUpper(wantMD5), Size: size},
			want:       true,
		},
		{
			name:       "SHA1 与 MD5 同时存在且均一致返回 true",
			remoteFile: &RemoteFile{ID: "f-2", SHA1: wantSHA1, MD5: wantMD5, Size: size},
			want:       true,
		},
		{
			name:       "SHA1 一致但 MD5 不一致返回 false",
			remoteFile: &RemoteFile{ID: "f-3", SHA1: wantSHA1, MD5: "00000000000000000000000000000000", Size: size},
			want:       false,
		},
		{
			name:       "大小不一致返回 false",
			remoteFile: &RemoteFile{ID: "f-4", SHA1: wantSHA1, Size: size + 1},
			want:       false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isSameRemoteFile(tc.remoteFile, filePath, size); got != tc.want {
				t.Fatalf("isSameRemoteFile() = %v，期望 %v", got, tc.want)
			}
		})
	}
}

func TestServiceRemoteDispatchesBySourceTypeAndChecksAccountMismatch(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	svc := NewService(ServiceOptions{})

	acc115 := &models.Account{BaseModel: models.BaseModel{ID: uint(3_100_000 + remoteClientTestAccountSeq.Add(1))}, SourceType: models.SourceType115, Name: "115-dispatch", Token: "t115"}
	accBaidu := &models.Account{BaseModel: models.BaseModel{ID: uint(3_100_000 + remoteClientTestAccountSeq.Add(1))}, SourceType: models.SourceTypeBaiduPan, Name: "baidu-dispatch", Token: "tbaidu"}
	accOpenList := &models.Account{BaseModel: models.BaseModel{ID: uint(3_100_000 + remoteClientTestAccountSeq.Add(1))}, SourceType: models.SourceTypeOpenList, Name: "ol-dispatch", BaseUrl: "http://127.0.0.1:5244", Token: "tol"}
	for _, acc := range []*models.Account{acc115, accBaidu, accOpenList} {
		if err := db.Db.Create(acc).Error; err != nil {
			t.Fatal(err)
		}
	}

	client115, err := svc.remote(t.Context(), &models.DirectoryUploadRule{AccountId: acc115.ID, SourceType: models.SourceType115})
	if err != nil {
		t.Fatalf("分派 115 适配器失败: %v", err)
	}
	if _, ok := client115.(*open115RemoteClient); !ok {
		t.Fatalf("期望 *open115RemoteClient，实际 %T", client115)
	}

	clientBaidu, err := svc.remote(t.Context(), &models.DirectoryUploadRule{AccountId: accBaidu.ID, SourceType: models.SourceTypeBaiduPan})
	if err != nil {
		t.Fatalf("分派百度适配器失败: %v", err)
	}
	if _, ok := clientBaidu.(*baiduPanRemoteClient); !ok {
		t.Fatalf("期望 *baiduPanRemoteClient，实际 %T", clientBaidu)
	}

	clientOL, err := svc.remote(t.Context(), &models.DirectoryUploadRule{AccountId: accOpenList.ID, SourceType: models.SourceTypeOpenList})
	if err != nil {
		t.Fatalf("分派 OpenList 适配器失败: %v", err)
	}
	if _, ok := clientOL.(*openListRemoteClient); !ok {
		t.Fatalf("期望 *openListRemoteClient，实际 %T", clientOL)
	}

	if _, err := svc.remote(t.Context(), &models.DirectoryUploadRule{AccountId: accBaidu.ID, SourceType: models.SourceType115}); err == nil {
		t.Fatal("规则来源与账号类型不一致时应返回错误")
	}
}

func TestBaiduPanDirectoryUploadHandleStableFileEndToEnd(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	oldHTTPClient, oldBaiduLog := http.DefaultClient, helpers.BaiduPanLog
	t.Cleanup(func() {
		http.DefaultClient, helpers.BaiduPanLog = oldHTTPClient, oldBaiduLog
	})
	helpers.BaiduPanLog = helpers.AppLogger

	var (
		mkdirPaths   []string
		deletedPaths []string
		existingDir  = map[string]bool{"/apps/media": true}
		remoteFiles  = map[string][]map[string]any{
			"/apps/media/Season 1": {
				{
					"fs_id":           uint64(88990011),
					"path":            "/apps/media/Season 1/ep01.mkv",
					"server_filename": "ep01.mkv",
					"size":            uint64(len("baidu-video-bytes")),
					"server_mtime":    uint64(1700000100),
					"isdir":           uint32(0),
					"md5":             "cloud-obfuscated-not-real-md5",
				},
			},
		}
	)
	http.DefaultClient = &http.Client{Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")
		method := req.URL.Query().Get("method")
		switch method {
		case "list":
			dir := req.URL.Query().Get("dir")
			if !existingDir[dir] {
				_, _ = rec.WriteString(`{"errno":-9,"errmsg":"dir not found"}`)
			} else {
				list := remoteFiles[dir]
				if list == nil {
					list = []map[string]any{}
				}
				_ = json.NewEncoder(rec).Encode(map[string]any{"errno": 0, "list": list})
			}
		case "create":
			_ = req.ParseForm()
			target := req.FormValue("path")
			mkdirPaths = append(mkdirPaths, target)
			existingDir[target] = true
			_, _ = rec.WriteString(`{"errno":0}`)
		case "filemanager":
			_ = req.ParseForm()
			var paths []string
			_ = json.Unmarshal([]byte(req.FormValue("filelist")), &paths)
			deletedPaths = append(deletedPaths, paths...)
			_, _ = rec.WriteString(`{"errno":0}`)
		default:
			rec.WriteHeader(http.StatusBadRequest)
		}
		resp := rec.Result()
		resp.Request = req
		return resp, nil
	})}

	account := &models.Account{
		BaseModel:  models.BaseModel{ID: uint(3_200_000 + remoteClientTestAccountSeq.Add(1))},
		SourceType: models.SourceTypeBaiduPan,
		Name:       "baidu-e2e",
		Token:      "baidu-token",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}

	monitorDir := t.TempDir()
	seasonDir := filepath.Join(monitorDir, "Season 1")
	if err := os.MkdirAll(seasonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(seasonDir, "ep01.mkv")
	if err := os.WriteFile(filePath, []byte("baidu-video-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	rule := &models.DirectoryUploadRule{
		AccountId:                account.ID,
		SourceType:               models.SourceTypeBaiduPan,
		Enabled:                  true,
		MonitorPath:              monitorDir,
		RemoteRootPath:           "/apps/media",
		RemoteRootId:             "",
		Recursive:                true,
		OverwriteMode:            models.DirectoryUploadOverwriteReplaceConflict,
		StrmEnabled:              false,
		DeleteSourceAfterSuccess: true,
	}
	if err := models.CreateDirectoryUploadRule(rule); err != nil {
		t.Fatalf("创建百度规则失败: %v", err)
	}

	svc := NewService(ServiceOptions{Now: func() time.Time { return time.Unix(1700001000, 0) }})
	if err := svc.HandleStableFile(t.Context(), rule, filePath); err != nil {
		t.Fatalf("百度 HandleStableFile 失败: %v", err)
	}

	if len(mkdirPaths) != 1 || mkdirPaths[0] != "/apps/media/Season 1" {
		t.Fatalf("百度 Mkdir 调用 = %v，期望 [/apps/media/Season 1]", mkdirPaths)
	}
	if len(deletedPaths) != 1 || deletedPaths[0] != "/apps/media/Season 1/ep01.mkv" {
		t.Fatalf("百度 replace_conflict 删除路径 = %v，期望 [/apps/media/Season 1/ep01.mkv]", deletedPaths)
	}

	var task models.DbUploadTask
	if err := db.Db.First(&task).Error; err != nil {
		t.Fatalf("查询上传任务失败: %v", err)
	}
	if task.SourceType != models.SourceTypeBaiduPan ||
		task.Status != models.UploadStatusPending ||
		task.RemoteFullPath != "/apps/media/Season 1/ep01.mkv" ||
		task.RemotePathId != "" ||
		task.ReplacedRemoteFileId != "88990011" {
		t.Fatalf("百度上传任务字段异常: %+v", task)
	}
}

func TestOpenListDirectoryUploadHandleStableFileEndToEnd(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	oldOpenListLog := helpers.OpenListLog
	t.Cleanup(func() { helpers.OpenListLog = oldOpenListLog })
	helpers.OpenListLog = helpers.AppLogger

	sameContent := []byte("openlist-same-md5-video")
	sameMD5Sum := md5.Sum(sameContent)
	sameMD5 := hex.EncodeToString(sameMD5Sum[:])

	var (
		mkdirPaths   []string
		removedCalls []string
		existingDirs = map[string]bool{"/": true, "/alist": true}
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/fs/get":
			var body struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if existingDirs[body.Path] {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 200,
					"data": map[string]any{"name": filepath.Base(body.Path), "is_dir": true},
				})
				return
			}
			_, _ = w.Write([]byte(`{"code":500,"message":"object not found"}`))
		case "/api/fs/mkdir":
			var body struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mkdirPaths = append(mkdirPaths, body.Path)
			existingDirs[body.Path] = true
			_, _ = w.Write([]byte(`{"code":200,"message":"success"}`))
		case "/api/fs/list":
			var body struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			var content []map[string]any
			if body.Path == "/alist/media/Show" {
				content = []map[string]any{
					{
						"name":      "same.mkv",
						"size":      int64(len(sameContent)),
						"is_dir":    false,
						"modified":  "2026-09-01T12:00:00Z",
						"id":        "",
						"hash_info": map[string]string{"md5": sameMD5},
					},
					{
						"name":      "nohash.mkv",
						"size":      int64(len("openlist-no-hash")),
						"is_dir":    false,
						"modified":  "2026-09-01T12:00:00Z",
						"id":        "",
						"hash_info": map[string]string{},
					},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"data": map[string]any{
					"total":   len(content),
					"content": content,
				},
			})
		case "/api/fs/remove":
			var body struct {
				Dir   string   `json:"dir"`
				Names []string `json:"names"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			removedCalls = append(removedCalls, fmt.Sprintf("%s|%s", body.Dir, strings.Join(body.Names, ",")))
			_, _ = w.Write([]byte(`{"code":200,"message":"success"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	account := &models.Account{
		BaseModel:  models.BaseModel{ID: uint(3_300_000 + remoteClientTestAccountSeq.Add(1))},
		SourceType: models.SourceTypeOpenList,
		Name:       "openlist-e2e",
		BaseUrl:    server.URL,
		Token:      "ol-token",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}

	monitorDir := t.TempDir()
	showDir := filepath.Join(monitorDir, "Show")
	if err := os.MkdirAll(showDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sameFile := filepath.Join(showDir, "same.mkv")
	if err := os.WriteFile(sameFile, sameContent, 0o600); err != nil {
		t.Fatal(err)
	}
	noHashFile := filepath.Join(showDir, "nohash.mkv")
	if err := os.WriteFile(noHashFile, []byte("openlist-no-hash"), 0o600); err != nil {
		t.Fatal(err)
	}

	rule := &models.DirectoryUploadRule{
		AccountId:                account.ID,
		SourceType:               models.SourceTypeOpenList,
		Enabled:                  true,
		MonitorPath:              monitorDir,
		RemoteRootPath:           "/alist/media",
		Recursive:                true,
		OverwriteMode:            models.DirectoryUploadOverwriteReplaceConflict,
		StrmEnabled:              false,
		DeleteSourceAfterSuccess: true,
	}
	if err := models.CreateDirectoryUploadRule(rule); err != nil {
		t.Fatalf("创建 OpenList 规则失败: %v", err)
	}

	svc := NewService(ServiceOptions{Now: func() time.Time { return time.Unix(1700002000, 0) }})
	// 1. 远端文件仅返回明确 MD5 且无 ID：命中 remote_exists，纯上传模式直接完成并删除源文件。
	if err := svc.HandleStableFile(t.Context(), rule, sameFile); err != nil {
		t.Fatalf("OpenList MD5 命中文件处理失败: %v", err)
	}
	if _, err := os.Stat(sameFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("OpenList remote_exists 纯上传完成后应删除源文件，err=%v", err)
	}

	// 2. 远端文件无哈希：不可误判相同，按 replace_conflict 删除旧文件并创建待上传任务。
	if err := svc.HandleStableFile(t.Context(), rule, noHashFile); err != nil {
		t.Fatalf("OpenList 无哈希冲突文件处理失败: %v", err)
	}
	if len(mkdirPaths) != 2 || mkdirPaths[0] != "/alist/media" || mkdirPaths[1] != "/alist/media/Show" {
		t.Fatalf("OpenList 逐级创建目录 = %v，期望 [/alist/media /alist/media/Show]", mkdirPaths)
	}
	if len(removedCalls) != 1 || removedCalls[0] != "/alist/media/Show|nohash.mkv" {
		t.Fatalf("OpenList 删除调用 = %v，期望 [/alist/media/Show|nohash.mkv]", removedCalls)
	}

	var tasks []models.DbUploadTask
	if err := db.Db.Order("id ASC").Find(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("期望 2 条上传任务，实际 %d", len(tasks))
	}
	if tasks[0].UploadResult != models.UploadResultRemoteExists ||
		tasks[0].Status != models.UploadStatusCompleted ||
		tasks[0].RemoteMd5 != sameMD5 ||
		tasks[0].RemotePathId != "" ||
		tasks[0].SourceCleanupStatus != models.UploadSourceCleanupStatusCompleted {
		t.Fatalf("第 1 条任务（remote_exists）字段异常: %+v", tasks[0])
	}
	if tasks[1].Status != models.UploadStatusPending ||
		tasks[1].RemoteFullPath != "/alist/media/Show/nohash.mkv" ||
		tasks[1].RemotePathId != "" {
		t.Fatalf("第 2 条任务（replace_conflict）字段异常: %+v", tasks[1])
	}
}

func TestHandleStableFileInfersStandaloneSourceTypeFromAccount(t *testing.T) {
	tests := []struct {
		name       string
		sourceType models.SourceType
		remoteRoot string
	}{
		{
			name:       "百度网盘独立规则未填SourceType时从账号推断",
			sourceType: models.SourceTypeBaiduPan,
			remoteRoot: "/apps/media",
		},
		{
			name:       "OpenList独立规则未填SourceType时从账号推断",
			sourceType: models.SourceTypeOpenList,
			remoteRoot: "/alist/media",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			account := &models.Account{
				BaseModel:  models.BaseModel{ID: uint(3_400_000 + remoteClientTestAccountSeq.Add(1))},
				SourceType: tt.sourceType,
				Name:       string(tt.sourceType) + "-infer",
			}
			if err := db.Db.Create(account).Error; err != nil {
				t.Fatal(err)
			}

			monitorDir := t.TempDir()
			filePath := filepath.Join(monitorDir, "movie.mkv")
			writeFileWithMtime(t, filePath, []byte("infer-source-type"), time.Unix(1700003000, 0))

			rule := &models.DirectoryUploadRule{
				BaseModel:                models.BaseModel{ID: 77},
				SyncPathId:               nil,
				AccountId:                account.ID,
				SourceType:               "",
				Enabled:                  true,
				MonitorPath:              monitorDir,
				RemoteRootPath:           tt.remoteRoot,
				RemoteRootId:             "",
				Recursive:                true,
				StrmEnabled:              false,
				ProcessedCacheTTLSeconds: 600,
			}
			if err := db.Db.Create(rule).Error; err != nil {
				t.Fatal(err)
			}
			svc := NewService(ServiceOptions{
				Now:          func() time.Time { return time.Unix(1700003100, 0) },
				RemoteClient: &fakeRemoteClient{parentID: tt.remoteRoot},
			})
			if err := svc.HandleStableFile(t.Context(), rule, filePath); err != nil {
				t.Fatalf("HandleStableFile 失败: %v", err)
			}

			var task models.DbUploadTask
			if err := db.Db.First(&task).Error; err != nil {
				t.Fatalf("读取上传任务失败: %v", err)
			}
			if task.SourceType != tt.sourceType {
				t.Fatalf("上传任务 SourceType = %q，期望从账号推断为 %q", task.SourceType, tt.sourceType)
			}
			if task.RemotePathId != "" {
				t.Fatalf("非 115 上传任务 RemotePathId = %q，期望为空", task.RemotePathId)
			}
		})
	}
}

func TestReplaceConflictPreservesLeadingSpaceFilename(t *testing.T) {
	t.Run("OpenList_仅删除精确冲突文件名不误删无前导空格文件", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		var removedCalls []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/fs/list":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 200,
					"data": map[string]any{
						"total": 2,
						"content": []map[string]any{
							{"name": "nohash.mkv", "size": 100, "is_dir": false, "hash_info": map[string]string{}},
							{"name": " nohash.mkv", "size": 120, "is_dir": false, "hash_info": map[string]string{}},
						},
					},
				})
			case "/api/fs/get":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":    200,
					"message": "success",
					"data":    map[string]any{"id": "dir-id", "name": "Show", "is_dir": true},
				})
			case "/api/fs/remove":
				var body struct {
					Dir   string   `json:"dir"`
					Names []string `json:"names"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				removedCalls = append(removedCalls, fmt.Sprintf("%s|%s", body.Dir, strings.Join(body.Names, ",")))
				_, _ = w.Write([]byte(`{"code":200,"message":"success"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(server.Close)

		account := &models.Account{
			BaseModel:  models.BaseModel{ID: uint(3_500_000 + remoteClientTestAccountSeq.Add(1))},
			SourceType: models.SourceTypeOpenList,
			Name:       "ol-space",
			BaseUrl:    server.URL,
			Token:      "ol-token",
		}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}

		monitorDir := t.TempDir()
		showDir := filepath.Join(monitorDir, "Show")
		if err := os.MkdirAll(showDir, 0o755); err != nil {
			t.Fatal(err)
		}
		leadingSpaceFile := filepath.Join(showDir, " nohash.mkv")
		writeFileWithMtime(t, leadingSpaceFile, []byte("space-payload"), time.Unix(1700004000, 0))

		rule := &models.DirectoryUploadRule{
			AccountId:                account.ID,
			SourceType:               models.SourceTypeOpenList,
			Enabled:                  true,
			MonitorPath:              monitorDir,
			RemoteRootPath:           "/alist/media",
			Recursive:                true,
			OverwriteMode:            models.DirectoryUploadOverwriteReplaceConflict,
			StrmEnabled:              false,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}

		svc := NewService(ServiceOptions{Now: func() time.Time { return time.Unix(1700004100, 0) }})
		if err := svc.HandleStableFile(t.Context(), rule, leadingSpaceFile); err != nil {
			t.Fatalf("HandleStableFile 失败: %v", err)
		}
		if len(removedCalls) != 1 || removedCalls[0] != "/alist/media/Show| nohash.mkv" {
			t.Fatalf("OpenList replace_conflict 删除目标 = %v，期望 [/alist/media/Show| nohash.mkv]", removedCalls)
		}
		var task models.DbUploadTask
		if err := db.Db.First(&task).Error; err != nil {
			t.Fatal(err)
		}
		if task.RemoteFullPath != "/alist/media/Show/ nohash.mkv" {
			t.Fatalf("RemoteFullPath = %q, want %q", task.RemoteFullPath, "/alist/media/Show/ nohash.mkv")
		}
	})

	t.Run("OpenList_远端根目录含尾随空格时覆盖仅作用于精确目录不误删相邻目录", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		var listedDirs []string
		var removedCalls []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/fs/get":
				var body struct {
					Path string `json:"path"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":    200,
					"message": "success",
					"data":    map[string]any{"id": "dir-" + body.Path, "name": "Show", "is_dir": true},
				})
			case "/api/fs/list":
				var body struct {
					Path string `json:"path"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				listedDirs = append(listedDirs, body.Path)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 200,
					"data": map[string]any{
						"total": 1,
						"content": []map[string]any{
							{"name": "episode.mkv", "size": 100, "is_dir": false, "hash_info": map[string]string{}},
						},
					},
				})
			case "/api/fs/remove":
				var body struct {
					Dir   string   `json:"dir"`
					Names []string `json:"names"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				removedCalls = append(removedCalls, fmt.Sprintf("%s|%s", body.Dir, strings.Join(body.Names, ",")))
				_, _ = w.Write([]byte(`{"code":200,"message":"success"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(server.Close)

		account := &models.Account{
			BaseModel:  models.BaseModel{ID: uint(3_550_000 + remoteClientTestAccountSeq.Add(1))},
			SourceType: models.SourceTypeOpenList,
			Name:       "ol-trailing-root-space",
			BaseUrl:    server.URL,
			Token:      "ol-token",
		}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}

		monitorDir := t.TempDir()
		showDir := filepath.Join(monitorDir, "Show")
		if err := os.MkdirAll(showDir, 0o755); err != nil {
			t.Fatal(err)
		}
		srcFile := filepath.Join(showDir, "episode.mkv")
		writeFileWithMtime(t, srcFile, []byte("trailing-root-space-payload"), time.Unix(1700004200, 0))

		rule := &models.DirectoryUploadRule{
			AccountId:      account.ID,
			SourceType:     models.SourceTypeOpenList,
			Enabled:        true,
			MonitorPath:    monitorDir,
			RemoteRootPath: "/alist/media ",
			Recursive:      true,
			OverwriteMode:  models.DirectoryUploadOverwriteReplaceConflict,
			StrmEnabled:    false,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}

		svc := NewService(ServiceOptions{Now: func() time.Time { return time.Unix(1700004300, 0) }})
		if err := svc.HandleStableFile(t.Context(), rule, srcFile); err != nil {
			t.Fatalf("HandleStableFile 失败: %v", err)
		}
		if len(listedDirs) != 1 || listedDirs[0] != "/alist/media /Show" {
			t.Fatalf("OpenList 列表查询目录 = %v，期望 [/alist/media /Show]", listedDirs)
		}
		if len(removedCalls) != 1 || removedCalls[0] != "/alist/media /Show|episode.mkv" {
			t.Fatalf("OpenList replace_conflict 删除目标 = %v，期望 [/alist/media /Show|episode.mkv]", removedCalls)
		}
		var task models.DbUploadTask
		if err := db.Db.First(&task).Error; err != nil {
			t.Fatal(err)
		}
		if task.RemoteFullPath != "/alist/media /Show/episode.mkv" {
			t.Fatalf("RemoteFullPath = %q, want %q", task.RemoteFullPath, "/alist/media /Show/episode.mkv")
		}
	})

	t.Run("BaiduPan_仅删除精确冲突文件名不误删无前导空格文件", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		oldHTTPClient, oldBaiduLog := http.DefaultClient, helpers.BaiduPanLog
		t.Cleanup(func() {
			http.DefaultClient, helpers.BaiduPanLog = oldHTTPClient, oldBaiduLog
		})
		helpers.BaiduPanLog = helpers.AppLogger

		var deletedPaths []string
		existingDir := map[string]bool{"/apps/media": true, "/apps/media/Show": true}
		http.DefaultClient = &http.Client{Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			method := req.URL.Query().Get("method")
			switch method {
			case "list":
				dir := req.URL.Query().Get("dir")
				if !existingDir[dir] {
					_, _ = rec.WriteString(`{"errno":-9,"errmsg":"dir not found"}`)
				} else if dir == "/apps/media/Show" {
					_, _ = rec.WriteString(`{"errno":0,"list":[{"fs_id":2001,"path":"/apps/media/Show/nohash.mkv","server_filename":"nohash.mkv","size":100,"isdir":0},{"fs_id":2002,"path":"/apps/media/Show/ nohash.mkv","server_filename":" nohash.mkv","size":120,"isdir":0}]}`)
				} else {
					_, _ = rec.WriteString(`{"errno":0,"list":[]}`)
				}
			case "create":
				_ = req.ParseForm()
				existingDir[req.FormValue("path")] = true
				_, _ = rec.WriteString(`{"errno":0}`)
			case "filemanager":
				_ = req.ParseForm()
				var paths []string
				_ = json.Unmarshal([]byte(req.FormValue("filelist")), &paths)
				deletedPaths = append(deletedPaths, paths...)
				_, _ = rec.WriteString(`{"errno":0}`)
			default:
				rec.WriteHeader(http.StatusBadRequest)
			}
			resp := rec.Result()
			resp.Request = req
			return resp, nil
		})}

		account := &models.Account{
			BaseModel:  models.BaseModel{ID: uint(3_600_000 + remoteClientTestAccountSeq.Add(1))},
			SourceType: models.SourceTypeBaiduPan,
			Name:       "baidu-space",
			Token:      "baidu-token",
		}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}

		monitorDir := t.TempDir()
		showDir := filepath.Join(monitorDir, "Show")
		if err := os.MkdirAll(showDir, 0o755); err != nil {
			t.Fatal(err)
		}
		leadingSpaceFile := filepath.Join(showDir, " nohash.mkv")
		writeFileWithMtime(t, leadingSpaceFile, []byte("baidu-space-payload"), time.Unix(1700005000, 0))

		rule := &models.DirectoryUploadRule{
			AccountId:                account.ID,
			SourceType:               models.SourceTypeBaiduPan,
			Enabled:                  true,
			MonitorPath:              monitorDir,
			RemoteRootPath:           "/apps/media",
			Recursive:                true,
			OverwriteMode:            models.DirectoryUploadOverwriteReplaceConflict,
			StrmEnabled:              false,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}

		svc := NewService(ServiceOptions{Now: func() time.Time { return time.Unix(1700005100, 0) }})
		if err := svc.HandleStableFile(t.Context(), rule, leadingSpaceFile); err != nil {
			t.Fatalf("HandleStableFile 失败: %v", err)
		}
		if len(deletedPaths) != 1 || deletedPaths[0] != "/apps/media/Show/ nohash.mkv" {
			t.Fatalf("BaiduPan replace_conflict 删除目标 = %v，期望 [/apps/media/Show/ nohash.mkv]", deletedPaths)
		}
		var task models.DbUploadTask
		if err := db.Db.First(&task).Error; err != nil {
			t.Fatal(err)
		}
		if task.ReplacedRemoteFileId != "2002" || task.RemoteFullPath != "/apps/media/Show/ nohash.mkv" {
			t.Fatalf("BaiduPan 上传任务字段异常: %+v", task)
		}
	})

	t.Run("OpenList与BaiduPan保留含尾部空格子目录parentPath原始名称", func(t *testing.T) {
		var openListListPaths, openListRemoveDirs []string
		olServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/fs/list":
				var body struct {
					Path string `json:"path"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				openListListPaths = append(openListListPaths, body.Path)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 200,
					"data": map[string]any{
						"total":   1,
						"content": []map[string]any{{"name": "clip.mkv", "size": 50, "is_dir": false}},
					},
				})
			case "/api/fs/remove":
				var body struct {
					Dir   string   `json:"dir"`
					Names []string `json:"names"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				openListRemoveDirs = append(openListRemoveDirs, body.Dir)
				_, _ = w.Write([]byte(`{"code":200,"message":"success"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer olServer.Close()

		olClient, err := (&openListRemoteClient{client: nil}).FindFile(t.Context(), "/alist/media/Show ", "clip.mkv")
		if olClient != nil || err == nil {
			t.Fatal("nil client guard failed")
		}
		setupDirectoryUploadServiceTestDB(t)
		accOL := &models.Account{
			BaseModel:  models.BaseModel{ID: uint(3_700_000 + remoteClientTestAccountSeq.Add(1))},
			SourceType: models.SourceTypeOpenList,
			Name:       "ol-dir-space",
			BaseUrl:    olServer.URL,
			Token:      "ol-token",
		}
		if err := db.Db.Create(accOL).Error; err != nil {
			t.Fatal(err)
		}
		svc := NewService(ServiceOptions{})
		rcOL, err := svc.remote(t.Context(), &models.DirectoryUploadRule{AccountId: accOL.ID, SourceType: models.SourceTypeOpenList})
		if err != nil {
			t.Fatal(err)
		}
		foundOL, err := rcOL.FindFile(t.Context(), "/alist/media/Show ", "clip.mkv")
		if err != nil || foundOL == nil || foundOL.Path != "/alist/media/Show /clip.mkv" {
			t.Fatalf("OpenList FindFile parentPath 空格未保留：found=%+v err=%v", foundOL, err)
		}
		if err := rcOL.DeleteFile(t.Context(), "/alist/media/Show ", "clip.mkv"); err != nil {
			t.Fatal(err)
		}
		if len(openListListPaths) != 1 || openListListPaths[0] != "/alist/media/Show " || len(openListRemoveDirs) != 1 || openListRemoveDirs[0] != "/alist/media/Show " {
			t.Fatalf("OpenList 目录路径被裁剪：list=%v remove=%v", openListListPaths, openListRemoveDirs)
		}

		oldHTTPClient := http.DefaultClient
		t.Cleanup(func() { http.DefaultClient = oldHTTPClient })
		var baiduListDirs, baiduDeletePaths []string
		http.DefaultClient = &http.Client{Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			switch req.URL.Query().Get("method") {
			case "list":
				baiduListDirs = append(baiduListDirs, req.URL.Query().Get("dir"))
				_, _ = rec.WriteString(`{"errno":0,"list":[{"fs_id":55,"path":"/apps/media/Show /clip.mkv","server_filename":"clip.mkv","size":50,"isdir":0}]}`)
			case "filemanager":
				_ = req.ParseForm()
				var paths []string
				_ = json.Unmarshal([]byte(req.FormValue("filelist")), &paths)
				baiduDeletePaths = append(baiduDeletePaths, paths...)
				_, _ = rec.WriteString(`{"errno":0}`)
			default:
				rec.WriteHeader(http.StatusBadRequest)
			}
			resp := rec.Result()
			resp.Request = req
			return resp, nil
		})}
		accBD := &models.Account{
			BaseModel:  models.BaseModel{ID: uint(3_700_000 + remoteClientTestAccountSeq.Add(1))},
			SourceType: models.SourceTypeBaiduPan,
			Name:       "bd-dir-space",
			Token:      "bd-token",
		}
		if err := db.Db.Create(accBD).Error; err != nil {
			t.Fatal(err)
		}
		rcBD, err := svc.remote(t.Context(), &models.DirectoryUploadRule{AccountId: accBD.ID, SourceType: models.SourceTypeBaiduPan})
		if err != nil {
			t.Fatal(err)
		}
		foundBD, err := rcBD.FindFile(t.Context(), "/apps/media/Show ", "clip.mkv")
		if err != nil || foundBD == nil || foundBD.Path != "/apps/media/Show /clip.mkv" {
			t.Fatalf("BaiduPan FindFile parentPath 空格未保留：found=%+v err=%v", foundBD, err)
		}
		if err := rcBD.DeleteFile(t.Context(), "/apps/media/Show ", "clip.mkv"); err != nil {
			t.Fatal(err)
		}
		if len(baiduListDirs) != 1 || baiduListDirs[0] != "/apps/media/Show " || len(baiduDeletePaths) != 1 || baiduDeletePaths[0] != "/apps/media/Show /clip.mkv" {
			t.Fatalf("BaiduPan 目录路径被裁剪：list=%v del=%v", baiduListDirs, baiduDeletePaths)
		}
	})
}

func TestBaiduPanEnsureDirAndFindFileConflictHandling(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	prevBaiduQPS := baidupan.CurrentAPIRateLimit()
	baidupan.SetAPIRateLimit(1000)
	t.Cleanup(func() { baidupan.SetAPIRateLimit(prevBaiduQPS) })
	oldHTTPClient := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = oldHTTPClient })

	cases := []struct {
		name           string
		secondListBody string
		wantNoRetry    bool
	}{
		{
			name:           "mkdir_conflict_then_absent_means_non_dir_no_retry",
			secondListBody: `{"errno":-9}`,
			wantNoRetry:    true,
		},
		{
			name:           "mkdir_conflict_then_transient_error_remains_retryable",
			secondListBody: `{"errno":500}`,
			wantNoRetry:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var listCalls int
			http.DefaultClient = &http.Client{Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "application/json")
				switch req.URL.Query().Get("method") {
				case "list":
					listCalls++
					if listCalls == 1 {
						_, _ = rec.WriteString(`{"errno":-9}`)
					} else {
						_, _ = rec.WriteString(tc.secondListBody)
					}
				case "create":
					_, _ = rec.WriteString(`{"errno":-8}`)
				default:
					rec.WriteHeader(http.StatusBadRequest)
				}
				resp := rec.Result()
				resp.Request = req
				return resp, nil
			})}
			acc := &models.Account{
				BaseModel:  models.BaseModel{ID: uint(3_800_000 + remoteClientTestAccountSeq.Add(1))},
				SourceType: models.SourceTypeBaiduPan,
				Name:       tc.name,
				Token:      "bd-token",
			}
			if err := db.Db.Create(acc).Error; err != nil {
				t.Fatal(err)
			}
			svc := NewService(ServiceOptions{})
			rule := &models.DirectoryUploadRule{AccountId: acc.ID, SourceType: models.SourceTypeBaiduPan, RemoteRootPath: "/apps/media"}
			rc, err := svc.remote(t.Context(), rule)
			if err != nil {
				t.Fatal(err)
			}
			_, err = rc.EnsureDir(t.Context(), rule, "Show")
			if err == nil {
				t.Fatal("期望 EnsureDir 返回错误")
			}
			if gotNoRetry := errors.Is(err, errStableFileNoRetry); gotNoRetry != tc.wantNoRetry {
				t.Fatalf("EnsureDir errors.Is(errStableFileNoRetry) = %v，期望 %v，err=%v", gotNoRetry, tc.wantNoRetry, err)
			}
		})
	}

	t.Run("find_file_rejects_same_name_directory", func(t *testing.T) {
		http.DefaultClient = &http.Client{Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			_, _ = rec.WriteString(`{"errno":0,"list":[{"fs_id":66,"path":"/apps/media/movie.mkv","server_filename":"movie.mkv","isdir":1}]}`)
			resp := rec.Result()
			resp.Request = req
			return resp, nil
		})}
		acc := &models.Account{
			BaseModel:  models.BaseModel{ID: uint(3_800_000 + remoteClientTestAccountSeq.Add(1))},
			SourceType: models.SourceTypeBaiduPan,
			Name:       "bd-same-name-dir",
			Token:      "bd-token",
		}
		if err := db.Db.Create(acc).Error; err != nil {
			t.Fatal(err)
		}
		svc := NewService(ServiceOptions{})
		rc, err := svc.remote(t.Context(), &models.DirectoryUploadRule{AccountId: acc.ID, SourceType: models.SourceTypeBaiduPan})
		if err != nil {
			t.Fatal(err)
		}
		_, err = rc.FindFile(t.Context(), "/apps/media", "movie.mkv")
		if !errors.Is(err, errStableFileNoRetry) {
			t.Fatalf("同名目录应返回 errStableFileNoRetry，实际 err=%v", err)
		}
	})
}
