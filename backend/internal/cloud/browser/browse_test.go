package browser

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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

var browserTestAccountID atomic.Uint32

func nextBrowserTestAccountID() uint {
	return uint(4_000_000 + browserTestAccountID.Add(1))
}

func setupOpenListBrowseTestAccount(t *testing.T, handler http.HandlerFunc) *models.Account {
	t.Helper()
	previousLogger := helpers.OpenListLog
	previousCache := SwapDefaultCache(NewBatchCache(200, time.Minute))
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		helpers.OpenListLog = previousLogger
		SwapDefaultCache(previousCache)
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &models.Account{
		BaseModel:  models.BaseModel{ID: nextBrowserTestAccountID()},
		Name:       t.Name(),
		SourceType: models.SourceTypeOpenList,
		BaseUrl:    server.URL,
		Token:      "fixture-token",
	}
}

func Test115DirectorySelectionKeepsLiteralRootComponents(t *testing.T) {
	for _, parentName := range []string{"Media", "Media/../Archive\\2026"} {
		t.Run(parentName, func(t *testing.T) {
			calls := 0
			parents := []v115open.FileParentPath{{FileId: "0"}, {FileId: "parent", Name: parentName}}
			items := []v115open.File{{FileId: "literal", FileName: "Movies/A", FileCategory: v115open.TypeDir}, {FileId: "normal", FileName: "Movies", FileCategory: v115open.TypeDir}}
			dirs, err := read115DirectoryPages(t.Context(), false, func(int) (*v115open.FileListResp, error) {
				calls++
				return &v115open.FileListResp{Count: len(items), Path: parents, PathStr: parentName, RespBaseBool: v115open.RespBaseBool[[]v115open.File]{State: true, Data: items}}, nil
			})
			if err != nil || len(dirs) != 2 || calls != 1 {
				t.Fatalf("目录选择结果或请求数异常：dirs=%+v calls=%d err=%v", dirs, calls, err)
			}
			for i, dir := range dirs {
				special := i == 0 || parentName != "Media"
				if !special {
					if len(dir.RootPathParts) != 0 || dir.LocalRelativePath != "" {
						t.Fatalf("普通目录不应携带额外组件：%+v", dir)
					}
					continue
				}
				root := models.SyncPath{SourceType: models.SourceType115, BaseCid: dir.Id, RemotePath: dir.Path}
				if err := root.Set115RootPaths(dir.RootPathParts); err != nil {
					t.Fatal(err)
				}
				want := filepath.ToSlash(filepath.Join(helpers.Local115Name(parentName), helpers.Local115Name(items[i].FileName)))
				if dir.LocalRelativePath != want || dir.Path != parentName+"/"+items[i].FileName {
					t.Fatalf("原名或本地根组件被拼平：%+v", dir)
				}
			}
		})
	}
}

func TestRead115DirectoryPages(t *testing.T) {
	for _, tc := range []struct {
		name                                      string
		total, directoryCount, pageSize, sysCount int
		first                                     bool
		filesAtStart                              bool
		wantCalls                                 int
	}{
		{name: "591目录不截断200", total: 591, directoryCount: 591, pageSize: 200, wantCalls: 3},
		{name: "跨1000分页", total: 1591, directoryCount: 1591, pageSize: 1000, wantCalls: 2},
		{name: "系统目录已计入count", total: 7, directoryCount: 7, pageSize: 2, sysCount: 2, first: true, wantCalls: 4},
		{name: "置顶时不枚举剩余文件", total: 3000, directoryCount: 591, pageSize: 1000, first: true, wantCalls: 1},
		{name: "跟随模式越过文件继续找目录", total: 1591, directoryCount: 591, pageSize: 1000, filesAtStart: true, wantCalls: 2},
		{name: "空目录", pageSize: 1000, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, nextOffset := 0, 0
			got, err := read115DirectoryPages(t.Context(), tc.first, func(offset int) (*v115open.FileListResp, error) {
				calls++
				if offset != nextOffset {
					t.Fatalf("offset=%d，期望原始条目起点%d", offset, nextOffset)
				}
				resp := &v115open.FileListResp{Count: tc.total, SysCount: tc.sysCount, PathStr: "parent"}
				resp.State = true
				for i := offset; i < min(offset+tc.pageSize, tc.total); i++ {
					category := v115open.TypeFile
					if (!tc.filesAtStart && i < tc.directoryCount) || (tc.filesAtStart && i >= tc.total-tc.directoryCount) {
						category = v115open.TypeDir
					}
					resp.Data = append(resp.Data, v115open.File{FileId: strconv.Itoa(i + 1), FileName: fmt.Sprintf("item-%04d", tc.total-i), FileCategory: category})
				}
				nextOffset += len(resp.Data)
				return resp, nil
			})
			if err != nil || len(got) != tc.directoryCount || calls != tc.wantCalls {
				t.Fatalf("目录数=%d，请求数=%d，错误=%v", len(got), calls, err)
			}
			if len(got) > 1 && got[0].Name <= got[1].Name {
				t.Fatal("不能自行按名称重排远端目录")
			}
		})
	}
}

func TestRead115DirectoryPagesRejectsIncompleteResults(t *testing.T) {
	for _, tc := range []struct{ name, mode string }{
		{name: "上游失败", mode: "error"}, {name: "意外空页", mode: "empty"},
		{name: "重复分页", mode: "repeat"}, {name: "取消后不交付部分结果", mode: "cancel"},
		{name: "失败标记", mode: "state"}, {name: "空响应", mode: "nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			got, err := read115DirectoryPages(ctx, false, func(offset int) (*v115open.FileListResp, error) {
				calls++
				resp := &v115open.FileListResp{Count: 2}
				resp.State = true
				resp.Data = []v115open.File{{FileId: "1", FileName: "first", FileCategory: v115open.TypeDir}}
				if calls == 1 {
					return resp, nil
				}
				switch tc.mode {
				case "error":
					return nil, errors.New("upstream unavailable")
				case "empty":
					resp.Data = nil
				case "repeat":
				case "cancel":
					cancel()
					resp.Data[0].FileId = "2"
				case "state":
					resp.State = false
				case "nil":
					return nil, nil
				}
				return resp, nil
			})
			if err == nil {
				t.Fatalf("不完整结果不能成功返回：%+v", got)
			}
			if calls != 2 {
				t.Fatalf("请求次数=%d，期望2", calls)
			}
		})
	}
}

func TestRead115DirectoryPagesRejectsUnknownCategory(t *testing.T) {
	for _, first := range []bool{false, true} {
		for _, category := range []v115open.FileType{"", "unknown"} {
			t.Run(fmt.Sprintf("foldersFirst=%t/category=%q", first, category), func(t *testing.T) {
				calls := 0
				got, err := read115DirectoryPages(t.Context(), first, func(offset int) (*v115open.FileListResp, error) {
					calls++
					resp := &v115open.FileListResp{Count: 3}
					resp.State = true
					resp.Data = []v115open.File{
						{FileId: "1", FileName: "directory", FileCategory: v115open.TypeDir},
						{FileId: "2", FileName: "unclassified", FileCategory: category},
					}
					return resp, nil
				})
				if err == nil || got != nil || calls != 1 {
					t.Fatalf("未知类别不能作为文件结束目录前缀：目录=%v，错误=%v，请求数=%d", got, err, calls)
				}
			})
		}
	}
}

func TestOpenListDirectoryBrowseRefreshAndOrder(t *testing.T) {
	for _, tc := range []struct {
		name             string
		refresh, failure bool
	}{
		{name: "直接原生目录列表"}, {name: "显式刷新后读取", refresh: true}, {name: "刷新失败停止", refresh: true, failure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths := make([]string, 0)
			account := setupOpenListBrowseTestAccount(t, func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body["path"] != "/parent " {
					t.Errorf("路径空白丢失：%v", body)
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/fs/list":
					if body["refresh"] != true || body["page"] != float64(1) || body["per_page"] != float64(1) {
						t.Errorf("刷新参数=%v", body)
					}
					if tc.failure {
						_, _ = io.WriteString(w, `{"code":500,"message":"refresh failed"}`)
						return
					}
					_, _ = io.WriteString(w, `{"code":200,"data":{"content":[],"total":200}}`)
				case "/api/fs/dirs":
					if body["force_root"] != false {
						t.Errorf("不允许force_root：%v", body)
					}
					if _, exists := body["refresh"]; exists {
						t.Error("dirs不支持refresh参数")
					}
					_, _ = io.WriteString(w, `{"code":200,"data":[{"name":"Z"},{"name":"A "}]}`)
				default:
					t.Errorf("意外路径：%s", r.URL.Path)
				}
			})
			got, err := ListOpenListDirs(t.Context(), "/parent ", account, tc.refresh)
			wantPaths := []string{"/api/fs/dirs"}
			if tc.refresh {
				wantPaths = []string{"/api/fs/list", "/api/fs/dirs"}
			}
			if tc.failure {
				wantPaths = make([]string, len(paths))
				for i := range wantPaths {
					wantPaths[i] = "/api/fs/list"
				}
				if len(paths) == 0 {
					t.Fatal("应先尝试刷新")
				}
			}
			if !slices.Equal(paths, wantPaths) || (err != nil) != tc.failure {
				t.Fatalf("请求=%v，错误=%v", paths, err)
			}
			if !tc.failure && (len(got) != 2 || got[0].Name != "Z" || got[1].Path != "/parent /A ") {
				t.Fatalf("目录顺序或路径错误：%+v", got)
			}
		})
	}
}

func TestBaiduDirectoryBrowseUsesListPagination(t *testing.T) {
	previousCache := SwapDefaultCache(NewBatchCache(200, 180*time.Second))
	t.Cleanup(func() { SwapDefaultCache(previousCache) })
	previousTransport, previousLogger := http.DefaultTransport, helpers.BaiduPanLog
	helpers.BaiduPanLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { http.DefaultTransport, helpers.BaiduPanLog = previousTransport, previousLogger })
	calls := 0
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		query := r.URL.Query()
		wantStart := strconv.Itoa(calls * 1000)
		calls++
		if r.URL.Path != "/rest/2.0/xpan/file" || query.Get("method") != "list" || query.Get("folder") != "1" || query.Get("start") != wantStart || query.Get("limit") != "1000" || query.Get("order") != "time" || query.Get("desc") != "1" || query.Get("web") != "1" {
			t.Fatalf("百度列表请求错误：%s %v", r.URL.Path, query)
		}
		items := make([]map[string]string, 0)
		start, _ := strconv.Atoi(wantStart)
		for i := start; i < min(start+1000, 1591); i++ {
			items = append(items, map[string]string{"path": fmt.Sprintf("/parent /dir-%04d ", 1591-i)})
		}
		payload, _ := json.Marshal(map[string]any{"errno": 0, "list": items})
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(payload)), Request: r}, nil
	})
	account := &models.Account{BaseModel: models.BaseModel{ID: nextBrowserTestAccountID()}, SourceType: models.SourceTypeBaiduPan, Token: "fixture-token"}
	got, err := ListBaiduPanDirs(t.Context(), DirListQuery{Account: account, ParentID: "/parent ", SortBy: "time", SortOrder: "desc"})
	if err != nil || len(got) != 1591 || calls != 2 {
		t.Fatalf("目录数=%d，请求数=%d，错误=%v", len(got), calls, err)
	}
	if got[0].Id != "parent /dir-1591 " || got[1590].Id != "parent /dir-0001 " {
		t.Fatal("百度路径空白或原始顺序被修改")
	}
}

func Test115BrowseSharesRawBatchAcrossFilesAndDirectories(t *testing.T) {
	previousCache := SwapDefaultCache(NewBatchCache(200, 180*time.Second))
	t.Cleanup(func() { SwapDefaultCache(previousCache) })
	account := &models.Account{BaseModel: models.BaseModel{ID: nextBrowserTestAccountID()}, SourceType: models.SourceType115}
	raw := &v115open.FileListResp{Count: 3, PathStr: "parent"}
	raw.State = true
	raw.Data = []v115open.File{
		{FileId: "1", FileName: "Z folder", FileCategory: v115open.TypeDir},
		{FileId: "2", FileName: "A folder", FileCategory: v115open.TypeDir},
		{FileId: "3", FileName: "video.mp4", FileCategory: v115open.TypeFile, FileSize: 42, Utime: 1234},
	}
	key := CacheKey{
		SourceType: "115", AccountID: account.ID, Path: "20", SortBy: "name", SortOrder: "asc",
		FoldersFirst: true, Filter: "none", BatchSize: 1000,
	}
	calls := 0
	cache := DefaultCache()
	_, _, err := cache.getOrFetch(t.Context(), key, false, func(context.Context) (Batch, error) {
		calls++
		return Batch{Raw115: raw, Total: 3, TotalExact: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// 空 Token 确保任一入口若错误地绕过共享批次就会失败，测试不会访问真实网盘。
	for range 2 {
		dirs, err := List115Dirs(t.Context(), DirListQuery{Account: account, ParentID: "20", SortBy: "name", SortOrder: "asc"})
		if err != nil || len(dirs) != 2 || dirs[0].Path != "parent/Z folder" || dirs[1].Id != "2" {
			t.Fatalf("目录过滤必须共享并保序：%+v %v", dirs, err)
		}
		files, err := ListNetFiles(t.Context(), FileListQuery{Account: account, ParentID: "20", SortBy: "name", SortOrder: "asc", Page: 1, PageSize: 50})
		if err != nil || len(files.List) != 3 || files.List[2].Size != 42 || files.List[2].ModifiedAt != 1234000 || files.Cache.Status != CacheHit {
			t.Fatalf("目录过滤不能覆盖文件批次：%+v %v", files, err)
		}
	}
	if batch, ok := cache.Get(key, time.Now()); !ok || batch.Raw115 != raw || batch.Items != nil || calls != 1 {
		t.Fatal("115 应只保留同一份原始批次")
	}
	if _, err := List115Dirs(t.Context(), DirListQuery{Account: account, ParentID: "20"}); err == nil {
		t.Fatal("旧目录请求不能误用显式名称排序缓存")
	}
}

func TestOpenListBrowseSharesInvalidationButNotEndpointData(t *testing.T) {
	lists, dirs := 0, 0
	account := setupOpenListBrowseTestAccount(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/fs/list":
			lists++
			_, _ = io.WriteString(w, `{"code":200,"data":{"content":[{"name":"file.mkv","is_dir":false}],"total":1}}`)
		case "/api/fs/dirs":
			dirs++
			_, _ = io.WriteString(w, `{"code":200,"data":[{"name":"folder"}]}`)
		default:
			t.Errorf("意外请求 %s", r.URL.Path)
		}
	})
	readFiles := func(refresh bool) {
		t.Helper()
		files, err := ListNetFiles(t.Context(), FileListQuery{Account: account, ParentID: "/parent", Page: 1, PageSize: 50, Refresh: refresh})
		if err != nil || len(files.List) != 1 || files.List[0].Name != "file.mkv" {
			t.Fatalf("文件列表=%+v %v", files, err)
		}
	}
	readDirs := func(refresh bool) {
		t.Helper()
		folders, err := ListOpenListDirs(t.Context(), "/parent", account, refresh)
		if err != nil || len(folders) != 1 || folders[0].Name != "folder" {
			t.Fatalf("目录列表=%+v %v", folders, err)
		}
	}
	for range 2 {
		readFiles(false)
		readDirs(false)
	}
	if lists != 1 || dirs != 1 {
		t.Fatalf("两个原生接口各请求一次后应缓存：list=%d dirs=%d", lists, dirs)
	}
	readDirs(true)
	readFiles(false)
	if lists != 3 || dirs != 2 {
		t.Fatalf("刷新目录应失效文件视图：list=%d dirs=%d", lists, dirs)
	}
	readFiles(true)
	readDirs(false)
	if lists != 4 || dirs != 3 {
		t.Fatalf("刷新文件应失效目录视图：list=%d dirs=%d", lists, dirs)
	}
}

func TestBaiduBrowseCacheSeparatesFolderFilterAndRefreshesAllSorts(t *testing.T) {
	previousTransport := http.DefaultTransport
	previousCache := SwapDefaultCache(NewBatchCache(200, 180*time.Second))
	previousLogger := helpers.BaiduPanLog
	helpers.BaiduPanLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		http.DefaultTransport = previousTransport
		SwapDefaultCache(previousCache)
		helpers.BaiduPanLog = previousLogger
	})
	calls := make(map[string]int)
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		calls[q.Get("folder")+":"+q.Get("order")]++
		payload := `{"errno":0,"list":[{"path":"/parent/file.mkv","isdir":0}]}`
		if q.Get("folder") == "1" {
			payload = `{"errno":0,"list":[{"path":"/parent/folder"}]}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(payload)), Request: r}, nil
	})
	account := &models.Account{BaseModel: models.BaseModel{ID: nextBrowserTestAccountID()}, SourceType: models.SourceTypeBaiduPan, Token: "fixture-token"}
	readFiles := func(sortBy string) {
		t.Helper()
		files, err := ListNetFiles(t.Context(), FileListQuery{Account: account, ParentID: "/parent", SortBy: sortBy, Page: 1, PageSize: 50})
		if err != nil || len(files.List) != 1 || files.List[0].Id != "/parent/file.mkv" {
			t.Fatalf("文件列表=%+v %v", files, err)
		}
	}
	readDirs := func(refresh bool) {
		t.Helper()
		folders, err := ListBaiduPanDirs(t.Context(), DirListQuery{Account: account, ParentID: "/parent", SortBy: "name", SortOrder: "asc", Refresh: refresh})
		if err != nil || len(folders) != 1 || folders[0].Id != "parent/folder" {
			t.Fatalf("目录列表=%+v %v", folders, err)
		}
	}
	for range 2 {
		readFiles("name")
		readFiles("time")
		readDirs(false)
	}
	for _, key := range []string{"0:name", "0:time", "1:name"} {
		if calls[key] != 1 {
			t.Fatalf("不同筛选及排序应独立缓存：%v", calls)
		}
	}
	readDirs(true)
	readFiles("name")
	readFiles("time")
	for _, key := range []string{"0:name", "0:time", "1:name"} {
		if calls[key] != 2 {
			t.Fatalf("刷新目录应失效全部排序及文件视图：%v", calls)
		}
	}
}

func TestValidate115BrowseBatchRejectsCountMismatch(t *testing.T) {
	for _, tc := range []struct {
		name         string
		start, count int
	}{
		{name: "非空页但总数为零"},
		{name: "后页超过总数", start: 10, count: 10},
		{name: "后页超出总数范围", start: 20, count: 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &v115open.FileListResp{Count: tc.count}
			resp.State = true
			resp.Data = []v115open.File{{FileId: "1", FileCategory: v115open.TypeDir}}
			if err := validate115BrowseBatch(resp, tc.start); err == nil {
				t.Fatal("不能缓存条目数量超过上游总数的响应")
			}
		})
	}
}
