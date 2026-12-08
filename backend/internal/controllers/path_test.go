package controllers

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
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/requests"
	v115open "qmediasync/internal/v115/openapi"
)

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

func TestCheck115FileOperationResult(t *testing.T) {
	upstreamErr := errors.New("115 错误码 1001")
	for _, tc := range []struct {
		name string
		ok   bool
		err  error
	}{
		{name: "成功", ok: true},
		{name: "失败标记但无错误"},
		{name: "上游错误", err: upstreamErr},
		{name: "成功标记伴随错误", ok: true, err: upstreamErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := check115FileOperationResult(tc.ok, tc.err)
			if tc.err != nil {
				if !errors.Is(got, tc.err) {
					t.Fatalf("错误 = %v，期望保留 %v", got, tc.err)
				}
			} else if (got == nil) != tc.ok {
				t.Fatalf("ok=%v 时错误 = %v", tc.ok, got)
			}
		})
	}
}

func TestBuildNetFileListResponse(t *testing.T) {
	tests := []struct {
		name         string
		items        []*FileItem
		total        int64
		page         int
		pageSize     int
		wantTotal    int64
		wantPage     int
		wantPageSize int
	}{
		{
			name: "保留服务端返回的目录总数",
			items: []*FileItem{
				{Id: "1", Name: "电影.mkv", IsDirectory: false, Size: 1024, ModifiedAt: 100},
			},
			total:        305,
			page:         2,
			pageSize:     100,
			wantTotal:    305,
			wantPage:     2,
			wantPageSize: 100,
		},
		{
			name: "服务端没有总数时使用已加载条数兜底",
			items: []*FileItem{
				{Id: "1", Name: "a.mkv"},
				{Id: "2", Name: "b.mkv"},
			},
			total:        0,
			page:         1,
			pageSize:     100,
			wantTotal:    2,
			wantPage:     1,
			wantPageSize: 100,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := buildNetFileListResponse(netFileListResponseOptions{
				List:     tt.items,
				Total:    tt.total,
				Page:     tt.page,
				PageSize: tt.pageSize,
			})

			if len(response.List) != len(tt.items) {
				t.Fatalf("list 数量 = %d，期望 %d", len(response.List), len(tt.items))
			}
			if response.Total != tt.wantTotal {
				t.Fatalf("total = %d，期望 %d", response.Total, tt.wantTotal)
			}
			if response.Page != tt.wantPage {
				t.Fatalf("page = %d，期望 %d", response.Page, tt.wantPage)
			}
			if response.PageSize != tt.wantPageSize {
				t.Fatalf("page_size = %d，期望 %d", response.PageSize, tt.wantPageSize)
			}
		})
	}
}

func TestBuildBaiduTransferItems(t *testing.T) {
	spaced := buildBaiduTransferItems([]string{"/source/A.mkv "}, "/dest ")
	if spaced[0].Path != "/source/A.mkv " || spaced[0].NewName != "A.mkv " || spaced[0].Dest != "/dest " {
		t.Fatalf("路径空白被修改：%+v", spaced[0])
	}
	items := buildBaiduTransferItems([]string{"/source/A.mkv", "source/B.mkv"}, "dest/dir")
	if len(items) != 2 {
		t.Fatalf("len = %d, want 2", len(items))
	}
	if items[0].Path != "/source/A.mkv" || items[0].Dest != "/dest/dir" || items[0].NewName != "A.mkv" {
		t.Fatalf("items[0] = %+v", items[0])
	}
	if items[1].Path != "/source/B.mkv" || items[1].Dest != "/dest/dir" || items[1].NewName != "B.mkv" {
		t.Fatalf("items[1] = %+v", items[1])
	}

	root := buildBaiduTransferItems([]string{"/A.mkv"}, "/")
	if len(root) != 1 || root[0].Dest != "/" {
		t.Fatalf("root dest = %+v", root)
	}
}

func TestSplitOpenListFileIDs(t *testing.T) {
	dir, names, err := splitOpenListFileIDs("/Movies", []string{"/Movies/A.mkv", "/Movies/B"})
	if err != nil {
		t.Fatalf("splitOpenListFileIDs() error = %v", err)
	}
	if dir != "/Movies" || len(names) != 2 || names[0] != "A.mkv" || names[1] != "B" {
		t.Fatalf("dir = %s, names = %+v", dir, names)
	}

	dir, names, err = splitOpenListFileIDs("", []string{"/Movies/A.mkv", "/Movies/B.mkv"})
	if err != nil {
		t.Fatalf("splitOpenListFileIDs() error = %v", err)
	}
	if dir != "/Movies" || len(names) != 2 || names[0] != "A.mkv" || names[1] != "B.mkv" {
		t.Fatalf("dir = %s, names = %+v", dir, names)
	}

	if _, _, err := splitOpenListFileIDs("/", []string{"/"}); err == nil {
		t.Fatal("splitOpenListFileIDs() error = nil, want error for root path")
	}
	if _, _, err := splitOpenListFileIDs("", []string{"/Movies/A.mkv", "/Other/B.mkv"}); err == nil {
		t.Fatal("跨目录批量操作必须在提交前被拒绝")
	}
}

func TestOpenListFileTransferResponses(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testDB := setupControllerTestDB(t, &models.Account{})
	previousLogger := helpers.OpenListLog
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.OpenListLog = previousLogger })
	for _, operation := range []struct {
		name    string
		handler gin.HandlerFunc
	}{
		{name: "move", handler: MoveFiles},
		{name: "copy", handler: CopyFiles},
	} {
		for _, response := range []struct {
			name    string
			body    string
			status  string
			taskIDs []string
			wantErr bool
		}{
			{name: "同步完成", body: `{"code":200,"message":"success","data":{"message":"completed immediately"}}`, status: "completed", taskIDs: []string{}},
			{name: "旧版空数据", body: `{"code":200,"message":"success","data":null}`, status: "completed", taskIDs: []string{}},
			{name: "已提交后台任务", body: `{"code":200,"message":"success","data":{"tasks":[{"id":"task-b","progress":1.5},{"id":"task-a"}]}}`, status: "submitted", taskIDs: []string{"task-b", "task-a"}},
			{name: "上游失败", body: `{"code":500,"message":"transfer rejected","data":null}`, wantErr: true},
		} {
			t.Run(operation.name+"/"+response.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPost || r.URL.Path != "/api/fs/"+operation.name {
						t.Errorf("上游请求 = %s %s", r.Method, r.URL.Path)
					}
					var request struct {
						Source string   `json:"src_dir"`
						Target string   `json:"dst_dir"`
						Names  []string `json:"names"`
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Errorf("解析上游请求失败：%v", err)
					}
					if request.Source != "/source" || request.Target != "/target" || !slices.Equal(request.Names, []string{"A.mkv", "B.mkv"}) {
						t.Errorf("上游请求内容 = %+v", request)
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, response.body)
				}))
				t.Cleanup(server.Close)
				account := models.Account{BaseModel: models.BaseModel{ID: nextControllerTestAccountID()}, Name: t.Name(), SourceType: models.SourceTypeOpenList, BaseUrl: server.URL, Token: "fixture-token"}
				if err := testDB.Create(&account).Error; err != nil {
					t.Fatal(err)
				}
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				body := fmt.Sprintf(`{"account_id":%d,"parent_id":"/source","target_parent_id":"/target","file_ids":["/source/A.mkv","/source/B.mkv"]}`, account.ID)
				c.Request = httptest.NewRequest(http.MethodPost, "/api/path/"+operation.name, strings.NewReader(body))
				c.Request.Header.Set("Content-Type", "application/json")
				operation.handler(c)
				var got httpapi.APIResponse[*struct {
					Status  string   `json:"status"`
					TaskIDs []string `json:"task_ids"`
				}]
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				wantStatus := http.StatusOK
				if response.wantErr {
					wantStatus = http.StatusBadGateway
				} else if response.status == "submitted" {
					wantStatus = http.StatusAccepted
				}
				if w.Code != wantStatus {
					t.Fatalf("HTTP = %d，期望 %d", w.Code, wantStatus)
				}
				if response.wantErr {
					if got.Status != http.StatusBadGateway || got.Data != nil || got.ErrorCode != "UPSTREAM_ERROR" || strings.Contains(got.Message, "transfer rejected") {
						t.Fatalf("失败响应 = %s", w.Body.String())
					}
					return
				}
				if got.Status != wantStatus || got.Data == nil || got.Data.Status != response.status || got.Data.TaskIDs == nil || !slices.Equal(got.Data.TaskIDs, response.taskIDs) {
					t.Fatalf("操作响应 = %s，期望 status=%s task_ids=%v", w.Body.String(), response.status, response.taskIDs)
				}
			})
		}
	}
}

// 跨测试分配独立账号 ID，避免内存 SQLite 从 1 重排后命中进程级网盘客户端缓存。
var controllerTestAccountID atomic.Uint32

func nextControllerTestAccountID() uint {
	return uint(3_000_000 + controllerTestAccountID.Add(1))
}

func setupOpenListFileOperationTest(t *testing.T, handler http.HandlerFunc) *models.Account {
	t.Helper()
	db := setupControllerTestDB(t, &models.Account{})
	previousLogger, previousCache := helpers.OpenListLog, netFileCache
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	netFileCache = newNetFileBatchCache(200, time.Minute)
	t.Cleanup(func() { helpers.OpenListLog, netFileCache = previousLogger, previousCache })
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	account := &models.Account{BaseModel: models.BaseModel{ID: nextControllerTestAccountID()}, Name: t.Name(), SourceType: models.SourceTypeOpenList, BaseUrl: server.URL, Token: "fixture-token"}
	if err := db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	return account
}

func TestFileOperationsInvalidateAffectedCaches(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, operation := range []struct {
		name          string
		handler       gin.HandlerFunc
		sourceChanged bool
		targetChanged bool
	}{
		{name: "delete", handler: DeleteFiles, sourceChanged: true},
		{name: "move", handler: MoveFiles, sourceChanged: true, targetChanged: true},
		{name: "copy", handler: CopyFiles, targetChanged: true},
		{name: "rename", handler: RenameFile, sourceChanged: true, targetChanged: true},
	} {
		for _, failed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/failed=%v", operation.name, failed), func(t *testing.T) {
				calls := 0
				account := setupOpenListFileOperationTest(t, func(w http.ResponseWriter, r *http.Request) {
					calls++
					var body struct {
						Source string   `json:"src_dir"`
						Target string   `json:"dst_dir"`
						Dir    string   `json:"dir"`
						Names  []string `json:"names"`
						Path   string   `json:"path"`
						Name   string   `json:"name"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					switch operation.name {
					case "rename":
						if r.URL.Path != "/api/fs/rename" || body.Path != "/source/item " || body.Name != "renamed" {
							t.Errorf("重命名身份发生变化：%s %+v", r.URL.Path, body)
						}
					case "delete":
						if body.Dir != "/source" || !slices.Equal(body.Names, []string{"item "}) {
							t.Errorf("删除身份发生变化：%+v", body)
						}
					default:
						if body.Source != "/source" || body.Target != "/target " || !slices.Equal(body.Names, []string{"item "}) {
							t.Errorf("移动/复制身份发生变化：%+v", body)
						}
					}
					w.Header().Set("Content-Type", "application/json")
					if failed {
						_, _ = io.WriteString(w, `{"code":500,"message":"operation interrupted","data":null}`)
					} else {
						_, _ = io.WriteString(w, `{"code":200,"data":null}`)
					}
				})
				targetParent, targetPath := "/target ", "/target /item "
				if operation.name == "rename" {
					targetParent, targetPath = "/source", "/source/renamed"
				}
				cached := []struct {
					path    string
					changed bool
				}{
					{path: "/source", changed: operation.sourceChanged},
					{path: "/source/item ", changed: operation.sourceChanged},
					{path: "/source/item /child", changed: operation.sourceChanged},
					{path: targetParent, changed: operation.targetChanged},
					{path: targetPath, changed: operation.targetChanged},
					{path: targetPath + "/child", changed: operation.targetChanged},
					{path: "/source/item 2"},
					{path: targetPath + "2"},
				}
				keyFor := func(path string) netFileBatchCacheKey {
					return netFileBatchCacheKey{SourceType: "openlist", AccountID: account.ID, Path: path, BatchSize: 500}
				}
				generations := make(map[string]uint64)
				for _, item := range cached {
					key := keyFor(item.path)
					generations[item.path] = netFileCache.Generation(key)
					netFileCache.Set(key, netFileBatch{}, time.Now())
				}
				foreignKey := keyFor("/source/item ")
				foreignKey.AccountID++
				netFileCache.Set(foreignKey, netFileBatch{}, time.Now())
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				// 省略父目录仍须从完整 ID 推导实际源目录并失效其缓存。
				body := fmt.Sprintf(`{"account_id":%d,"file_ids":["/source/item "],"file_id":"/source/item ","target_parent_id":"/target ","new_name":"renamed"}`, account.ID)
				c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
				c.Request.Header.Set("Content-Type", "application/json")
				operation.handler(c)
				var result httpapi.APIResponse[any]
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if (result.Status >= http.StatusBadRequest) != failed || calls == 0 {
					t.Fatalf("结果=%s，请求次数=%d", w.Body.String(), calls)
				}
				for _, item := range cached {
					key := keyFor(item.path)
					_, exists := netFileCache.Get(key, time.Now())
					if exists == item.changed {
						t.Errorf("缓存 %q 存在=%v，期望失效=%v", item.path, exists, item.changed)
					}
					if item.changed && netFileCache.SetIfGeneration(key, netFileBatch{}, time.Now(), generations[item.path]) {
						t.Errorf("旧请求重新写入了缓存 %q", item.path)
					}
				}
				if _, exists := netFileCache.Get(foreignKey, time.Now()); !exists {
					t.Fatal("不应清理其他账号的缓存")
				}
			})
		}
	}
}

func TestOpenListOperationsRejectMismatchedParents(t *testing.T) {
	for _, operation := range []struct {
		name    string
		handler gin.HandlerFunc
	}{
		{name: "delete", handler: DeleteFiles},
		{name: "move", handler: MoveFiles},
		{name: "copy", handler: CopyFiles},
		{name: "rename", handler: RenameFile},
	} {
		t.Run(operation.name, func(t *testing.T) {
			calls := 0
			account := setupOpenListFileOperationTest(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"code":200,"data":null}`)
			})
			body := fmt.Sprintf(`{"account_id":%d,"parent_id":"/A","file_ids":["/A/one","/B/two"],"file_id":"/B/two","target_parent_id":"/target","new_name":"new"}`, account.ID)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			operation.handler(c)
			var result httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Status < http.StatusBadRequest || calls != 0 {
				t.Fatalf("错误路径不应发往上游：结果=%s，请求次数=%d", w.Body.String(), calls)
			}
		})
	}
}

func TestFileOperationsRedactUpstreamErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testDB := setupControllerTestDB(t, &models.Account{})
	account := models.Account{
		BaseModel: models.BaseModel{ID: nextControllerTestAccountID()},
		Name:      t.Name(), SourceType: models.SourceTypeBaiduPan,
		Token: "fixture-access+token", RefreshToken: "fixture-refresh-token", Password: "fixture-password",
	}
	if err := testDB.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	previousTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previousTransport })
	calls := 0
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Query().Get("access_token") != account.Token {
			t.Error("上游请求缺少预期的测试凭据")
		}
		return nil, fmt.Errorf("connection failed; echoed %s %s %s", account.Token, account.RefreshToken, account.Password)
	})
	for _, operation := range []struct {
		name    string
		handler gin.HandlerFunc
	}{
		{name: "delete", handler: DeleteFiles},
		{name: "move", handler: MoveFiles},
		{name: "copy", handler: CopyFiles},
		{name: "rename", handler: RenameFile},
	} {
		t.Run(operation.name, func(t *testing.T) {
			before := calls
			body := fmt.Sprintf(`{"account_id":%d,"parent_id":"/source","file_ids":["/source/item"],"file_id":"/source/item","target_parent_id":"/target","new_name":"renamed"}`, account.ID)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			operation.handler(c)
			var result httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if calls == before || w.Code != http.StatusBadGateway || result.Status != w.Code || result.Data != nil ||
				result.ErrorCode != "UPSTREAM_ERROR" || result.Message == "" || strings.Contains(result.Message, "connection failed") {
				t.Fatalf("错误响应契约发生变化：%s", w.Body.String())
			}
			for _, secret := range []string{account.Token, "fixture-access%2Btoken", account.RefreshToken, account.Password} {
				if strings.Contains(result.Message, secret) {
					t.Errorf("响应泄露测试凭据：%s", result.Message)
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
			account := setupOpenListFileOperationTest(t, func(w http.ResponseWriter, r *http.Request) {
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
			got, err := GetOpenListPath(t.Context(), "/parent ", account, tc.refresh)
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
	previousCache := netFileCache
	netFileCache = newNetFileBatchCache(200, 180*time.Second)
	t.Cleanup(func() { netFileCache = previousCache })
	setupControllerTestDB(t, &models.Account{})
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
	account := &models.Account{ID: 900001, SourceType: models.SourceTypeBaiduPan, Token: "fixture-token"}
	got, err := GetBaiduPanPathList(t.Context(), requests.PathListRequest{ParentID: "/parent ", SortBy: "time", SortOrder: "desc"}, account)
	if err != nil || len(got) != 1591 || calls != 2 {
		t.Fatalf("目录数=%d，请求数=%d，错误=%v", len(got), calls, err)
	}
	if got[0].Id != "parent /dir-1591 " || got[1590].Id != "parent /dir-0001 " {
		t.Fatal("百度路径空白或原始顺序被修改")
	}
}

func TestLocalDirectoryBrowseIncludesModificationTime(t *testing.T) {
	parent := t.TempDir()
	directory := filepath.Join(parent, "visible")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(parent, ".hidden"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "file.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	modified := time.Unix(1234567890, 0)
	if err := os.Chtimes(directory, modified, modified); err != nil {
		t.Fatal(err)
	}
	got, err := GetLocalPath(parent)
	if err != nil || len(got) != 1 || got[0].Name != "visible" || got[0].ModifiedTime == nil || *got[0].ModifiedTime != modified.Unix() {
		t.Fatalf("目录列表=%+v，错误=%v", got, err)
	}
}

func TestCreateLocalDirectoryIDMatchesBrowse(t *testing.T) {
	parent := filepath.ToSlash(t.TempDir())
	body, err := json.Marshal(requests.CreateDirRequest{
		ParentID: parent, ParentPath: parent, SourceType: models.SourceTypeLocal, Name: "new folder",
	})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/path/create", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	CreateDir(c)
	var result httpapi.APIResponse[DirResp]
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusCreated || result.Status != http.StatusCreated {
		t.Fatalf("创建目录失败：%s", w.Body.String())
	}
	directories, err := GetLocalPath(parent)
	if err != nil || len(directories) != 1 {
		t.Fatalf("目录列表=%+v，错误=%v", directories, err)
	}
	want := parent + "/new folder"
	if result.Data.Id != want || result.Data.Path != want || directories[0].Id != result.Data.Id {
		t.Fatalf("创建结果=%+v，刷新结果=%+v，期望路径=%q", result.Data, directories[0], want)
	}
}

func TestGetPathListRejectsAccountSourceMismatch(t *testing.T) {
	calls := 0
	account := setupOpenListFileOperationTest(t, func(w http.ResponseWriter, r *http.Request) { calls++ })
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/path/list?source_type=%s&account_id=%d", models.SourceType115, account.ID), nil)
	GetPathList(c)
	var result httpapi.APIResponse[any]
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != http.StatusBadRequest || calls != 0 || len(result.FieldErrors) != 1 || result.FieldErrors[0].Field != "source_type" {
		t.Fatalf("来源不匹配响应=%s，上游请求=%d", w.Body.String(), calls)
	}
}

func TestGetBrowseSortOptionsResponse(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		success     bool
	}{
		{name: "115文件能力", query: "source_type=115&scope=files", success: true},
		{name: "来源非法", query: "source_type=unknown&scope=files"},
		{name: "场景缺失", query: "source_type=115"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, "/api/path/sort-options?"+tc.query, nil)
			GetBrowseSortOptions(c)
			var result httpapi.APIResponse[requests.BrowseSortOptions]
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			wantHTTP := http.StatusBadRequest
			if tc.success {
				wantHTTP = http.StatusOK
			}
			if w.Code != wantHTTP || result.Status != wantHTTP {
				t.Fatalf("能力响应=%s", w.Body.String())
			}
			if tc.success && (!result.Data.FoldersFirst || result.Data.Default.FoldersFirst == nil || !*result.Data.Default.FoldersFirst || result.Data.Default.SortBy != "name" || !slices.Contains(result.Data.Fields, "default")) {
				t.Fatalf("115默认能力不完整：%s", w.Body.String())
			}
		})
	}
}

func Test115BrowseSharesRawBatchAcrossFilesAndDirectories(t *testing.T) {
	previous := netFileCache
	netFileCache = newNetFileBatchCache(200, 180*time.Second)
	t.Cleanup(func() { netFileCache = previous })
	account := &models.Account{ID: 900011, SourceType: models.SourceType115}
	raw := &v115open.FileListResp{Count: 3, PathStr: "parent"}
	raw.State = true
	raw.Data = []v115open.File{
		{FileId: "1", FileName: "Z folder", FileCategory: v115open.TypeDir},
		{FileId: "2", FileName: "A folder", FileCategory: v115open.TypeDir},
		{FileId: "3", FileName: "video.mp4", FileCategory: v115open.TypeFile, FileSize: 42, Utime: 1234},
	}
	key := netFileBatchCacheKey{
		SourceType: "115", AccountID: account.ID, Path: "20", SortBy: "name", SortOrder: "asc",
		FoldersFirst: true, Filter: "none", BatchSize: 1000,
	}
	calls := 0
	_, _, err := netFileCache.getOrFetch(t.Context(), key, false, func(context.Context) (netFileBatch, error) {
		calls++
		return netFileBatch{Raw115: raw, Total: 3, TotalExact: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// 空 Token 确保任一入口若错误地绕过共享批次就会失败，测试不会访问真实网盘。
	for range 2 {
		dirs, err := Get115PathList(t.Context(), requests.PathListRequest{ParentID: "20", SortBy: "name", SortOrder: "asc"}, account)
		if err != nil || len(dirs) != 2 || dirs[0].Path != "parent/Z folder" || dirs[1].Id != "2" {
			t.Fatalf("目录过滤必须共享并保序：%+v %v", dirs, err)
		}
		files, err := getNetFileListPage(t.Context(), netFileListQuery{Account: account, ParentID: "20", SortBy: "name", SortOrder: "asc", Page: 1, PageSize: 50})
		if err != nil || len(files.List) != 3 || files.List[2].Size != 42 || files.List[2].ModifiedAt != 1234 || files.Cache.Status != netFileCacheHit {
			t.Fatalf("目录过滤不能覆盖文件批次：%+v %v", files, err)
		}
	}
	if batch, ok := netFileCache.Get(key, time.Now()); !ok || batch.Raw115 != raw || batch.Items != nil || calls != 1 {
		t.Fatal("115 应只保留同一份原始批次")
	}
	if _, err := Get115PathList(t.Context(), requests.PathListRequest{ParentID: "20"}, account); err == nil {
		t.Fatal("旧目录请求不能误用显式名称排序缓存")
	}
}

func TestOpenListBrowseSharesInvalidationButNotEndpointData(t *testing.T) {
	lists, dirs := 0, 0
	account := setupOpenListFileOperationTest(t, func(w http.ResponseWriter, r *http.Request) {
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
		files, err := getNetFileListPage(t.Context(), netFileListQuery{Account: account, ParentID: "/parent", Page: 1, PageSize: 50, Refresh: refresh})
		if err != nil || len(files.List) != 1 || files.List[0].Name != "file.mkv" {
			t.Fatalf("文件列表=%+v %v", files, err)
		}
	}
	readDirs := func(refresh bool) {
		t.Helper()
		folders, err := GetOpenListPath(t.Context(), "/parent", account, refresh)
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
	setupControllerTestDB(t, &models.Account{})
	previousTransport, previousCache := http.DefaultTransport, netFileCache
	previousLogger := helpers.BaiduPanLog
	helpers.BaiduPanLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	netFileCache = newNetFileBatchCache(200, 180*time.Second)
	t.Cleanup(func() {
		http.DefaultTransport, netFileCache = previousTransport, previousCache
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
	account := &models.Account{ID: 900012, SourceType: models.SourceTypeBaiduPan, Token: "fixture-token"}
	readFiles := func(sortBy string) {
		t.Helper()
		files, err := getNetFileListPage(t.Context(), netFileListQuery{Account: account, ParentID: "/parent", SortBy: sortBy, Page: 1, PageSize: 50})
		if err != nil || len(files.List) != 1 || files.List[0].Id != "/parent/file.mkv" {
			t.Fatalf("文件列表=%+v %v", files, err)
		}
	}
	readDirs := func(refresh int) {
		t.Helper()
		folders, err := GetBaiduPanPathList(t.Context(), requests.PathListRequest{ParentID: "/parent", SortBy: "name", SortOrder: "asc", Refresh: refresh}, account)
		if err != nil || len(folders) != 1 || folders[0].Id != "parent/folder" {
			t.Fatalf("目录列表=%+v %v", folders, err)
		}
	}
	for range 2 {
		readFiles("name")
		readFiles("time")
		readDirs(0)
	}
	for _, key := range []string{"0:name", "0:time", "1:name"} {
		if calls[key] != 1 {
			t.Fatalf("不同筛选及排序应独立缓存：%v", calls)
		}
	}
	readDirs(1)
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

func TestGetNetFileListClassifiesSourceSortValidation(t *testing.T) {
	for _, tc := range []struct {
		name            string
		source          models.SourceType
		query, field    string
		upstreamFailure bool
	}{
		{name: "OpenList不支持名称排序", source: models.SourceTypeOpenList, query: "sort_by=name", field: "sort_by"},
		{name: "OpenList不支持文件夹置顶", source: models.SourceTypeOpenList, query: "folders_first=false", field: "sort_by"},
		{name: "115跟随网盘不能降序", source: models.SourceType115, query: "sort_by=default&sort_order=desc", field: "sort_by"},
		{name: "115跟随网盘不能指定置顶", source: models.SourceType115, query: "sort_by=default&folders_first=false", field: "sort_by"},
		{name: "百度不支持类型排序", source: models.SourceTypeBaiduPan, query: "sort_by=type", field: "sort_by"},
		{name: "百度不支持文件夹置顶", source: models.SourceTypeBaiduPan, query: "folders_first=false", field: "folders_first"},
		{name: "合法排序读取上游", source: models.SourceTypeOpenList, query: "sort_by=default"},
		{name: "上游失败保留分类", source: models.SourceTypeOpenList, query: "sort_by=default", upstreamFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			account := setupOpenListFileOperationTest(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.Header().Set("Content-Type", "application/json")
				if tc.upstreamFailure {
					io.WriteString(w, `{"code":500,"message":"private upstream failure"}`)
					return
				}
				io.WriteString(w, `{"code":200,"data":{"content":[{"name":"file.mkv","is_dir":false}],"total":1}}`)
			})
			account.SourceType = tc.source
			if err := db.Db.Save(account).Error; err != nil {
				t.Fatal(err)
			}
			previousTransport := http.DefaultTransport
			rejectRemote := roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, errors.New("invalid sort must not read remote files")
			})
			if tc.source != models.SourceTypeOpenList {
				http.DefaultTransport = rejectRemote
				t.Cleanup(func() { http.DefaultTransport = previousTransport })
			}
			if tc.source == models.SourceType115 {
				client := account.Get115Client()
				client.SetTransport(rejectRemote)
				t.Cleanup(func() { client.SetTransport(previousTransport) })
			}
			router := gin.New()
			router.GET("/api/path/files", GetNetFileList)
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/path/files?account_id=%d&path=/parent&%s", account.ID, tc.query), nil)
			router.ServeHTTP(response, request)
			if tc.field != "" {
				assertScrapeFailure(t, response, http.StatusBadRequest, "INVALID_REQUEST")
				var result httpapi.APIResponse[any]
				if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if len(result.FieldErrors) != 1 || result.FieldErrors[0].Field != tc.field || result.FieldErrors[0].Message == "" || calls != 0 {
					t.Fatalf("invalid sort must preserve field and avoid upstream: response=%s calls=%d", response.Body, calls)
				}
			} else if tc.upstreamFailure {
				assertScrapeFailure(t, response, http.StatusBadGateway, "UPSTREAM_ERROR")
				if calls == 0 || strings.Contains(response.Body.String(), "private upstream failure") {
					t.Fatalf("upstream failure was not safely projected: %s", response.Body)
				}
			} else {
				var result httpapi.APIResponse[netFileListResponse]
				if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if response.Code != http.StatusOK || calls != 1 || len(result.Data.List) != 1 || result.Data.List[0].Name != "file.mkv" {
					t.Fatalf("valid sort lost listing: %s calls=%d", response.Body, calls)
				}
			}
		})
	}
}

func TestUpdateFNPathRejectsNonFnOSAndNonLoopback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldFnOS := helpers.IsFnOS
	oldAccessible := helpers.AccessiblePathesSnapshot()
	t.Cleanup(func() {
		helpers.IsFnOS = oldFnOS
		helpers.SetAccessiblePathes(oldAccessible)
	})

	for _, tc := range []struct {
		name       string
		isFnOS     bool
		remoteAddr string
		headers    map[string]string
	}{
		{name: "非飞牛环境拒绝回环请求", isFnOS: false, remoteAddr: "127.0.0.1:12345"},
		{name: "飞牛环境拒绝非回环来源", isFnOS: true, remoteAddr: "192.0.2.1:12345"},
		{
			name:       "伪造转发头不能绕过RemoteAddr回环校验",
			isFnOS:     true,
			remoteAddr: "192.0.2.1:12345",
			headers:    map[string]string{"X-Forwarded-For": "127.0.0.1", "X-Real-IP": "127.0.0.1"},
		},
		{name: "缺少端口的RemoteAddr拒绝", isFnOS: true, remoteAddr: "127.0.0.1"},
		{name: "空RemoteAddr拒绝", isFnOS: true, remoteAddr: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			helpers.IsFnOS = tc.isFnOS
			helpers.SetAccessiblePathes("/vol1/preserved")

			form := url.Values{"path": {"/vol1/new"}}.Encode()
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			req := httptest.NewRequest(http.MethodPost, "/api/update-fn-access-path", strings.NewReader(form))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.RemoteAddr = tc.remoteAddr
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			c.Request = req

			UpdateFNPath(c)

			var resp httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusForbidden || resp.Status != http.StatusForbidden || resp.ErrorCode != ErrorCodeForbidden {
				t.Fatalf("应拒绝未授权来源：HTTP=%d body=%s", w.Code, w.Body.String())
			}
			if got := helpers.AccessiblePathesSnapshot(); got != "/vol1/preserved" {
				t.Fatalf("被拒绝请求不应修改 AccessiblePathes，got %q", got)
			}
		})
	}
}

func TestUpdateFNPathValidLoopbackAndPrefixBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldFnOS := helpers.IsFnOS
	oldAccessible := helpers.AccessiblePathesSnapshot()
	t.Cleanup(func() {
		helpers.IsFnOS = oldFnOS
		helpers.SetAccessiblePathes(oldAccessible)
	})
	helpers.IsFnOS = true

	// 前缀边界检查：/vol10 不应被误判为 /vol1 的子路径
	if isPathWithinPrefix("/vol10", "/vol1") {
		t.Fatal("/vol10 不应匹配 /vol1 前缀边界")
	}
	if !isPathWithinPrefix("/vol1", "/vol1") || !isPathWithinPrefix("/vol1/movies", "/vol1") {
		t.Fatal("/vol1 及其子路径应匹配边界")
	}
	if isPathWithinPrefix("/etc2", "/etc") || !isPathWithinPrefix("/etc/passwd", "/etc") {
		t.Fatal("系统目录前缀边界校验异常")
	}

	for _, remoteAddr := range []string{"127.0.0.1:45678", "[::1]:45678"} {
		t.Run("loopback="+remoteAddr, func(t *testing.T) {
			helpers.SetAccessiblePathes("")
			rawPaths := strings.Join([]string{
				"",
				" ",
				".",
				"/",
				"/.",
				"/..",
				"/vol1/../..",
				"relative/path",
				"vol1",
				"/etc",
				"/etc/passwd",
				"/sys",
				"/sys/kernel",
				"/vol1/../etc",
				"/vol1/../etc/shadow",
				"/vol1",
				"/vol10",
				"/etc2",
				"/system/media",
				"/vol1/../vol2/",
				"/media/中文 A&B+%",
			}, ":")
			form := url.Values{"path": {rawPaths}}.Encode()
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			req := httptest.NewRequest(http.MethodPost, "/api/update-fn-access-path", strings.NewReader(form))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.RemoteAddr = remoteAddr
			c.Request = req

			UpdateFNPath(c)

			var resp httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusOK || resp.Status != http.StatusOK {
				t.Fatalf("回环更新失败：HTTP=%d body=%s", w.Code, w.Body.String())
			}
			want := "/vol1:/vol10:/etc2:/system/media:/vol2:/media/中文 A&B+%"
			if got := helpers.AccessiblePathesSnapshot(); got != want {
				t.Fatalf("AccessiblePathes = %q, want %q", got, want)
			}
		})
	}

	// 若全部片段均为非法/系统路径，也不得保留任何系统或根路径
	helpers.SetAccessiblePathes("/vol1")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodPost, "/api/update-fn-access-path", strings.NewReader(url.Values{"path": {"/:/etc:.:relative"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "127.0.0.1:45678"
	c.Request = req
	UpdateFNPath(c)
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP = %d, want 200", w.Code)
	}
	if got := helpers.AccessiblePathesSnapshot(); got != "" {
		t.Fatalf("非法路径不应写入 AccessiblePathes，got %q", got)
	}
}

func TestFNPathConcurrentReadsAndWrites(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldFnOS := helpers.IsFnOS
	oldAccessible := helpers.AccessiblePathesSnapshot()
	oldShare := helpers.SharePathesSnapshot()
	t.Cleanup(func() {
		helpers.IsFnOS = oldFnOS
		helpers.SetAccessiblePathes(oldAccessible)
		helpers.SetSharePathes(oldShare)
	})
	helpers.IsFnOS = true
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", "/vol1/fallback")
	t.Setenv("TRIM_DATA_SHARE_PATHS", "/vol1/share")

	var wg sync.WaitGroup
	for worker := range 4 {
		wg.Go(func() {
			for i := range 50 {
				pathValue := fmt.Sprintf("/vol%d/media:/vol10/media", (worker+i)%3+1)
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				req := httptest.NewRequest(http.MethodPost, "/api/update-fn-access-path", strings.NewReader(url.Values{"path": {pathValue}}.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.RemoteAddr = "127.0.0.1:45678"
				c.Request = req
				UpdateFNPath(c)
				if w.Code != http.StatusOK {
					t.Errorf("并发更新失败：HTTP=%d", w.Code)
					return
				}
			}
		})
	}
	for range 4 {
		wg.Go(func() {
			for range 50 {
				dirs := getFnOSLocalPaths()
				if len(dirs) == 0 {
					t.Error("并发读取飞牛目录不应为空")
					return
				}
				for _, dir := range dirs {
					if dir.Path == "" || dir.Path == "/" || dir.Path == "." {
						t.Errorf("并发读取返回非法目录：%#v", dir)
						return
					}
				}
			}
		})
	}
	wg.Wait()
}

func TestDeleteDir115ChecksOperationResult(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for i, tc := range []struct {
		name       string
		body       string
		wantStatus int
		wantCode   string
	}{
		{name: "115确认删除成功", body: `{"state":true,"code":0,"errno":0}`, wantStatus: http.StatusOK},
		{name: "115未确认删除成功", body: `{"state":false,"code":0,"errno":0}`, wantStatus: http.StatusBadGateway, wantCode: "UPSTREAM_ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testDB := setupControllerTestDB(t, &models.Account{})
			previousLogger := helpers.V115Log
			helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
			t.Cleanup(func() { helpers.V115Log = previousLogger })
			executor := v115open.GetGlobalExecutor()
			executor.Start()
			t.Cleanup(executor.Stop)

			account := models.Account{
				BaseModel:  models.BaseModel{ID: 99115 + uint(i)},
				Name:       t.Name(),
				SourceType: models.SourceType115,
				Token:      "fixture-115-token",
			}
			if err := testDB.Create(&account).Error; err != nil {
				t.Fatal(err)
			}
			client := account.Get115Client()
			client.SetAuthToken(account.Token, account.RefreshToken)
			previousTransport := http.DefaultTransport
			client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(tc.body)),
					Request:    r,
				}, nil
			}))
			t.Cleanup(func() { client.SetTransport(previousTransport) })

			body := fmt.Sprintf(`{"account_id":%d,"parent_id":"0","file_id":"12345"}`, account.ID)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/path/delete", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")

			DeleteDir(c)

			var resp httpapi.APIResponse[any]
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if w.Code != tc.wantStatus || resp.Status != tc.wantStatus || resp.ErrorCode != tc.wantCode {
				t.Fatalf("DeleteDir 响应 = HTTP %d %s，期望 status=%d code=%s", w.Code, w.Body.String(), tc.wantStatus, tc.wantCode)
			}
		})
	}
}

func TestPathGetLocalRootUsesPlatformLogicalDrives(t *testing.T) {
	oldListDrives := listLogicalDrivesContext
	oldFnOS := helpers.IsFnOS
	oldLogger := helpers.AppLogger
	helpers.IsFnOS = false
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		listLogicalDrivesContext = oldListDrives
		helpers.IsFnOS = oldFnOS
		helpers.AppLogger = oldLogger
	})

	t.Run("枚举驱动器并保持既有 DirResp 字段格式", func(t *testing.T) {
		tempRoot := t.TempDir()
		if err := os.Mkdir(filepath.Join(tempRoot, "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
		listLogicalDrivesContext = func(ctx context.Context) ([]string, error) {
			if ctx == nil {
				t.Error("expected non-nil context")
			}
			if runtime.GOOS == "windows" {
				return []string{"C:\\", "D:\\"}, nil
			}
			return []string{tempRoot}, nil
		}

		got, err := getLocalPathContext(t.Context(), "")
		if err != nil {
			t.Fatalf("getLocalPathContext(\"\") error = %v", err)
		}
		if runtime.GOOS == "windows" {
			if len(got) != 2 || got[0].Id != "C:\\" || got[0].Name != "C:" || got[0].Path != "C:\\" ||
				got[1].Id != "D:\\" || got[1].Name != "D:" || got[1].Path != "D:\\" {
				t.Fatalf("Windows 盘符映射 = %+v", got)
			}
		} else {
			if len(got) != 1 || got[0].Name != "sub" {
				t.Fatalf("非 Windows 根目录列举 = %+v", got)
			}
		}
	})

	t.Run("枚举失败或上下文取消透传错误", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		listLogicalDrivesContext = func(c context.Context) ([]string, error) {
			return nil, c.Err()
		}
		if _, err := getLocalPathContext(ctx, ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("取消上下文应返回 context.Canceled，实际 %v", err)
		}
	})

	if runtime.GOOS == "windows" {
		t.Run("Windows 真实盘符查询包含 C 盘", func(t *testing.T) {
			listLogicalDrivesContext = oldListDrives
			got, err := GetLocalPath("")
			if err != nil {
				t.Fatalf("GetLocalPath(\"\") error = %v", err)
			}
			foundC := false
			for _, d := range got {
				if d.Id == "C:\\" && d.Name == "C:" && d.Path == "C:\\" {
					foundC = true
					break
				}
			}
			if !foundC {
				t.Fatalf("Windows 盘符结果未包含 C:\\: %+v", got)
			}
		})
	}
}
