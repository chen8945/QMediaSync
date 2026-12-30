package emby

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/clients"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

var cleanupSourceAccountID atomic.Uint32

// cleanupSourceHTTPTransport 执行真实 115／百度客户端的 HTTP 请求，只读写本地云端夹具。
type cleanupSourceHTTPTransport http.HandlerFunc

func (transport cleanupSourceHTTPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	recorder := httptest.NewRecorder()
	transport(recorder, req)
	response := recorder.Result()
	response.Request = req
	return response, nil
}

// TestWebhookCleanupDirectoryFastPathCounts115HTTP 验证 115 整目录删除快路径：
// 仅 1 次目录 Stat（缓存复用）+ 1 次目录删除 POST，0 次 List，0 次删后确认，0 次 Emby 全库扫描。
func TestWebhookCleanupDirectoryFastPathCounts115HTTP(t *testing.T) {
	f := setupCleanupWorkerTest(t, "Movie", true)
	previous115Logger := helpers.V115Log
	helpers.V115Log = helpers.AppLogger
	t.Cleanup(func() { helpers.V115Log = previous115Logger })
	account := models.Account{BaseModel: models.BaseModel{ID: uint(8_000_000 + cleanupSourceAccountID.Add(1))}, SourceType: models.SourceType115, UserId: "source-fixture", Token: "fixture"}
	if err := db.Db.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	var root models.SyncPath
	if err := db.Db.First(&root, f.file.SyncPathId).Error; err != nil {
		t.Fatal(err)
	}
	root.AccountId, root.BaseCid = account.ID, "1"
	if err := db.Db.Save(&root).Error; err != nil {
		t.Fatal(err)
	}
	cloud := map[string]models.EmbyRemoteFile{
		"1":  {FileID: "1", ParentID: "0", Path: "/", FileName: "movies", IsDir: true},
		"2":  {FileID: "2", ParentID: "1", Path: "/movies", FileName: "Feature", IsDir: true},
		"30": {FileID: "30", ParentID: "2", Path: "/movies/Feature", FileName: "notes.txt", FileSize: 5, MTime: 123_000},
		"40": {FileID: "40", ParentID: "2", Path: "/movies/Feature", FileName: "Extras", IsDir: true},
		"41": {FileID: "41", ParentID: "40", Path: "/movies/Feature/Extras", FileName: "bonus.mkv", FileSize: 5, MTime: 123_000},
	}
	var files []models.SyncFile
	if err := db.Db.Order("id").Find(&files).Error; err != nil {
		t.Fatal(err)
	}
	for i := range files {
		file := &files[i]
		file.AccountId, file.FileId, file.ParentId = account.ID, strconv.Itoa(10+i), "2"
		if err := db.Db.Save(file).Error; err != nil {
			t.Fatal(err)
		}
		if file.ID == f.file.ID {
			f.file = *file
		}
		cloud[file.FileId] = models.EmbyRemoteFile{FileID: file.FileId, ParentID: file.ParentId, Path: file.RemoteDirPath, FileName: file.FileName, PickCode: file.V115PickCode, SHA1: file.ContentSHA1, FileSize: file.FileSize, MTime: file.ModifiedAt}
	}
	if err := ApplyEmbySnapshots(f.token, []EmbyItemSnapshot{workerSnapshot(f.file)}); err != nil {
		t.Fatal(err)
	}
	f.directory.Root.AccountID, f.directory.Root.AccountIdentity = account.ID, models.EmbyAccountIdentity(account)
	f.directory.Root.RootFileID, f.directory.Root.FileID, f.directory.Root.ParentID = "1", "2", "1"
	f.directory.Ancestors = []models.EmbyDirectoryAncestor{{FileID: "0", Path: "/"}, {FileID: "1", ParentID: "0", Path: "/movies"}}
	var evidence models.EmbyItemEvidence
	if err := db.Db.Where("item_id = ?", "101").Order("id DESC").First(&evidence).Error; err != nil {
		t.Fatal(err)
	}
	metadata, err := DecodeEmbyMetadata(evidence.SidecarsJSON)
	if err != nil {
		t.Fatal(err)
	}
	metadata.DirectoryScopes = []models.EmbyDirectoryScope{f.directory}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&evidence).Update("sidecars_json", string(encoded)).Error; err != nil {
		t.Fatal(err)
	}

	lists, details, writes := 0, 0, 0
	var detailIDs, deleted []string
	clients.Get115Client(&account).SetTransport(cleanupSourceHTTPTransport(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		writeJSON := func(value any) {
			if err := json.NewEncoder(w).Encode(value); err != nil {
				t.Error(err)
			}
		}
		switch r.URL.Path {
		case "/open/folder/get_info":
			id := r.URL.Query().Get("file_id")
			details++
			detailIDs = append(detailIDs, id)
			file, exists := cloud[id]
			if !exists {
				fmt.Fprint(w, `{"state":false,"code":430004}`)
				return
			}
			ancestors := []map[string]string{}
			for parentID := file.ParentID; parentID != "0"; {
				parent := cloud[parentID]
				ancestors = append(ancestors, map[string]string{"file_id": parentID, "file_name": parent.FileName})
				parentID = parent.ParentID
			}
			ancestors = append(ancestors, map[string]string{"file_id": "0", "file_name": ""})
			slices.Reverse(ancestors)
			category := "1"
			if file.IsDir {
				category = "0"
			}
			writeJSON(map[string]any{"state": true, "data": map[string]any{"file_id": id, "file_name": file.FileName, "file_category": category, "size_byte": file.FileSize, "pick_code": file.PickCode, "sha1": file.SHA1, "utime": strconv.FormatInt(file.MTime/1000, 10), "paths": ancestors}})
		case "/open/ufile/files":
			lists++
			w.WriteHeader(http.StatusBadRequest)
		case "/open/ufile/delete":
			writes++
			ids := strings.Split(r.FormValue("file_ids"), ",")
			deleted = append(deleted, ids...)
			for _, id := range ids {
				file := cloud[id]
				fullPath := path.Join(file.Path, file.FileName)
				for childID, child := range cloud {
					if childID == id || strings.HasPrefix(path.Join(child.Path, child.FileName), fullPath+"/") {
						delete(cloud, childID)
					}
				}
			}
			fmt.Fprint(w, `{"state":true,"code":0,"errno":0}`)
		default:
			t.Errorf("unexpected 115 HTTP request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	f.worker.provider = NewEmbyDeleteProvider
	record := f.receive(t)
	f.worker.process(t.Context(), claimWebhookTest(t))
	assertCleanupWorkerDone(t, record.ID)
	if _, exists := cloud["1"]; !exists {
		t.Fatal("parent root directory was deleted")
	}
	for _, id := range []string{"2", "10", "11", "12", "30", "40", "41"} {
		if _, exists := cloud[id]; exists {
			t.Errorf("directory or child %s was not deleted", id)
		}
	}
	if lists != 0 || details != 1 || !slices.Equal(detailIDs, []string{"2"}) || writes != 1 || !slices.Equal(deleted, []string{"2"}) || f.fullScans.Load() != 0 {
		t.Fatalf("115 整目录快路径请求计数退化: lists=%d details=%v writes=%d deleted=%v fullScans=%d", lists, detailIDs, writes, deleted, f.fullScans.Load())
	}
}

// TestWebhookCleanupDirectoryFastPathCountsBaiduHTTP 验证百度网盘整目录删除快路径：
// 仅 1 次目录 filemetas（缓存复用，不逐级查祖先）+ 1 次目录删除 POST，0 次 list，0 次 Emby 全库扫描。
func TestWebhookCleanupDirectoryFastPathCountsBaiduHTTP(t *testing.T) {
	f := setupCleanupWorkerTest(t, "Movie", true)
	account := models.Account{BaseModel: models.BaseModel{ID: uint(8_000_000 + cleanupSourceAccountID.Add(1))}, SourceType: models.SourceTypeBaiduPan, UserId: "source-fixture", Token: "fixture"}
	if err := db.Db.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	var root models.SyncPath
	if err := db.Db.First(&root, f.file.SyncPathId).Error; err != nil {
		t.Fatal(err)
	}
	root.SourceType, root.AccountId, root.BaseCid = models.SourceTypeBaiduPan, account.ID, "/movies"
	if err := db.Db.Save(&root).Error; err != nil {
		t.Fatal(err)
	}
	var files []models.SyncFile
	if err := db.Db.Order("id").Find(&files).Error; err != nil {
		t.Fatal(err)
	}
	cloud := map[uint64]*baidupan.FileInfo{
		1:  {FsId: 1, Path: "/movies", ServerFilename: "movies", IsDir: 1},
		2:  {FsId: 2, Path: "/movies/Feature", ServerFilename: "Feature", IsDir: 1},
		30: {FsId: 30, Path: "/movies/Feature/notes.txt", ServerFilename: "notes.txt", Size: 5, ServerMtime: 123},
	}
	for i := range files {
		file := &files[i]
		id := uint64(10 + i)
		file.SourceType, file.AccountId = root.SourceType, root.AccountId
		file.FileId, file.ParentId, file.RemoteObjectId, file.V115PickCode, file.ContentMD5, file.ContentSHA1 = path.Join(file.RemoteDirPath, file.FileName), file.RemoteDirPath, strconv.FormatUint(id, 10), "", file.ContentSHA1, ""
		if err := db.Db.Save(file).Error; err != nil {
			t.Fatal(err)
		}
		if file.ID == f.file.ID {
			f.file = *file
		}
		cloud[id] = &baidupan.FileInfo{FsId: id, Path: file.FileId, ServerFilename: file.FileName, Size: uint64(file.FileSize), ServerMtime: uint64(file.ModifiedAt / 1000), Md5: file.ContentMD5}
	}
	snapshot := workerSnapshot(f.file)
	snapshot.Item.PickCode = f.file.RemoteObjectId
	snapshot.Sources[0].Path = "http://qms/stream?pickcode=" + f.file.RemoteObjectId
	snapshot.Sources[0].PickCode = f.file.RemoteObjectId
	if err := ApplyEmbySnapshots(f.token, []EmbyItemSnapshot{snapshot}); err != nil {
		t.Fatal(err)
	}
	f.directory.Root.SourceType, f.directory.Root.AccountID, f.directory.Root.AccountIdentity = root.SourceType, account.ID, models.EmbyAccountIdentity(account)
	f.directory.Root.RootFileID, f.directory.Root.FileID, f.directory.Root.ParentID = root.BaseCid, "2", "1"
	f.directory.Ancestors = []models.EmbyDirectoryAncestor{{FileID: "0", Path: "/"}, {FileID: "1", ParentID: "0", Path: "/movies"}}
	var evidence models.EmbyItemEvidence
	if err := db.Db.Where("item_id = ?", "101").Order("id DESC").First(&evidence).Error; err != nil {
		t.Fatal(err)
	}
	metadata, err := DecodeEmbyMetadata(evidence.SidecarsJSON)
	if err != nil {
		t.Fatal(err)
	}
	metadata.DirectoryScopes = []models.EmbyDirectoryScope{f.directory}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&evidence).Update("sidecars_json", string(encoded)).Error; err != nil {
		t.Fatal(err)
	}

	originalHTTP := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = originalHTTP })
	lists, details, writes := 0, 0, 0
	var detailIDs []uint64
	var deleted []string
	http.DefaultClient = &http.Client{Transport: cleanupSourceHTTPTransport(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("method") {
		case "list":
			lists++
			w.WriteHeader(http.StatusBadRequest)
		case "filemetas":
			var ids []uint64
			if err := json.Unmarshal([]byte(r.URL.Query().Get("fsids")), &ids); err != nil {
				t.Errorf("invalid detail IDs: %v", err)
			}
			details++
			detailIDs = append(detailIDs, ids...)
			entries := []*baidupan.FileDetail{}
			for _, id := range ids {
				if file, exists := cloud[id]; exists {
					entries = append(entries, &baidupan.FileDetail{FsID: id, Path: file.Path, FileName: file.ServerFilename, IsDir: file.IsDir, Size: file.Size, ServerMtime: file.ServerMtime})
				}
			}
			if err := json.NewEncoder(w).Encode(map[string]any{"errno": 0, "list": entries}); err != nil {
				t.Error(err)
			}
		case "filemanager":
			writes++
			var names []string
			if err := json.Unmarshal([]byte(r.FormValue("filelist")), &names); err != nil {
				t.Error(err)
			}
			deleted = append(deleted, names...)
			for _, name := range names {
				for id, file := range cloud {
					if file.Path == name || strings.HasPrefix(file.Path, name+"/") {
						delete(cloud, id)
					}
				}
			}
			fmt.Fprint(w, `{"errno":0}`)
		default:
			t.Errorf("unexpected cloud HTTP request: %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})}
	f.worker.provider = NewEmbyDeleteProvider
	record := f.receive(t)
	f.worker.process(t.Context(), claimWebhookTest(t))
	assertCleanupWorkerDone(t, record.ID)
	if _, exists := cloud[1]; !exists {
		t.Fatal("parent root directory was deleted")
	}
	for _, id := range []uint64{2, 10, 11, 12, 30} {
		if _, exists := cloud[id]; exists {
			t.Errorf("directory or child %d was not deleted", id)
		}
	}
	slices.Sort(detailIDs)
	if lists != 0 || details != 1 || !slices.Equal(detailIDs, []uint64{1, 2}) || writes != 1 || !slices.Equal(deleted, []string{"/movies/Feature"}) || f.fullScans.Load() != 0 {
		t.Fatalf("百度整目录快路径请求计数退化: lists=%d details=%d detailIDs=%v writes=%d deleted=%v fullScans=%d", lists, details, detailIDs, writes, deleted, f.fullScans.Load())
	}
}
