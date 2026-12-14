package controllers

import (
	"bytes"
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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/cloud/browser"
	"qmediasync/internal/cloud/clients"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/web/requests"
)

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
	previousLogger := helpers.OpenListLog
	previousCache := browser.SwapDefaultCache(browser.NewBatchCache(200, time.Minute))
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		helpers.OpenListLog = previousLogger
		browser.SwapDefaultCache(previousCache)
	})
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
				keyFor := func(path string) browser.CacheKey {
					return browser.CacheKey{SourceType: "openlist", AccountID: account.ID, Path: path, BatchSize: 500}
				}
				cache := browser.DefaultCache()
				generations := make(map[string]uint64)
				for _, item := range cached {
					key := keyFor(item.path)
					generations[item.path] = cache.Generation(key)
					cache.Set(key, browser.Batch{}, time.Now())
				}
				foreignKey := keyFor("/source/item ")
				foreignKey.AccountID++
				cache.Set(foreignKey, browser.Batch{}, time.Now())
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
					_, exists := cache.Get(key, time.Now())
					if exists == item.changed {
						t.Errorf("缓存 %q 存在=%v，期望失效=%v", item.path, exists, item.changed)
					}
					if item.changed && cache.SetIfGeneration(key, browser.Batch{}, time.Now(), generations[item.path]) {
						t.Errorf("旧请求重新写入了缓存 %q", item.path)
					}
				}
				if _, exists := cache.Get(foreignKey, time.Now()); !exists {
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
	directories, err := browser.ListLocalDirs(t.Context(), parent)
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
					_, _ = io.WriteString(w, `{"code":500,"message":"private upstream failure"}`)
					return
				}
				_, _ = io.WriteString(w, `{"code":200,"data":{"content":[{"name":"file.mkv","is_dir":false}],"total":1}}`)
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
				client := clients.Get115Client(account)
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
				var result httpapi.APIResponse[browser.FileListResult]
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

func restoreFnOSPathsAfterTest(t *testing.T) {
	t.Helper()
	oldFnOS := helpers.IsFnOS
	oldAccessible := helpers.AccessiblePathesSnapshot()
	oldShare := helpers.SharePathesSnapshot()
	t.Cleanup(func() {
		helpers.IsFnOS = oldFnOS
		if oldAccessible == "" {
			helpers.ResetAccessiblePathesForTest()
		} else {
			helpers.SetAccessiblePathes(oldAccessible)
		}
		helpers.SetSharePathes(oldShare)
	})
}

func TestUpdateFNPathRejectsNonFnOSAndNonLoopback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	restoreFnOSPathsAfterTest(t)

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
	restoreFnOSPathsAfterTest(t)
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

func TestUpdateFNPathExplicitClearAndMissingPath(t *testing.T) {
	gin.SetMode(gin.TestMode)

	postUpdate := func(contentType, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		req := httptest.NewRequest(http.MethodPost, "/api/update-fn-access-path", strings.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		req.RemoteAddr = "127.0.0.1:45678"
		c.Request = req
		UpdateFNPath(c)
		return w
	}

	assertClearsAndFailsClosed := func(t *testing.T, contentType, body string) {
		t.Helper()
		restoreFnOSPathsAfterTest(t)
		helpers.IsFnOS = true
		t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", "/vol1/media")
		t.Setenv("TRIM_DATA_SHARE_PATHS", "")
		helpers.SetAccessiblePathes("/vol1/media")

		w := postUpdate(contentType, body)
		var resp httpapi.APIResponse[any]
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("解析响应失败: %v, body=%s", err, w.Body.String())
		}
		if w.Code != http.StatusOK || resp.Status != http.StatusOK {
			t.Fatalf("显式清空应返回 200 OK，实际 HTTP=%d body=%s", w.Code, w.Body.String())
		}
		if got := helpers.AccessiblePathesSnapshot(); got != "" {
			t.Fatalf("AccessiblePathes = %q, want empty", got)
		}
		if dirs := browser.FnOSLocalPaths(); len(dirs) != 0 {
			t.Fatalf("显式清空后不应复活 TRIM_DATA_ACCESSIBLE_PATHS，got %#v", dirs)
		}

		listW := httptest.NewRecorder()
		listC, _ := gin.CreateTestContext(listW)
		listC.Request = httptest.NewRequest(http.MethodGet, "/api/path/list?source_type=local&parent_id=/vol1/media", nil)
		GetPathList(listC)

		var listResp httpapi.APIResponse[any]
		if err := json.Unmarshal(listW.Body.Bytes(), &listResp); err != nil {
			t.Fatalf("解析目录列表响应失败: %v, body=%s", err, listW.Body.String())
		}
		if listW.Code != http.StatusForbidden || listResp.Status != http.StatusForbidden || listResp.ErrorCode != ErrorCodeForbidden {
			t.Fatalf("显式清空后访问旧授权目录应返回 403 FORBIDDEN，实际 HTTP=%d body=%s", listW.Code, listW.Body.String())
		}
	}

	assertRejectsMissingPath := func(t *testing.T, contentType, body string) {
		t.Helper()
		restoreFnOSPathsAfterTest(t)
		helpers.IsFnOS = true
		t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", "")
		t.Setenv("TRIM_DATA_SHARE_PATHS", "")
		helpers.SetAccessiblePathes("/vol1/preserved")

		w := postUpdate(contentType, body)
		var resp httpapi.APIResponse[any]
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("解析响应失败: %v, body=%s", err, w.Body.String())
		}
		if w.Code != http.StatusBadRequest || resp.Status != http.StatusBadRequest || resp.ErrorCode != "INVALID_REQUEST" {
			t.Fatalf("缺失 path 应返回 400 INVALID_REQUEST，实际 HTTP=%d body=%s", w.Code, w.Body.String())
		}
		if len(resp.FieldErrors) != 1 || resp.FieldErrors[0].Field != "path" {
			t.Fatalf("缺失 path 应返回 path 字段错误，实际 body=%s", w.Body.String())
		}
		if got := helpers.AccessiblePathesSnapshot(); got != "/vol1/preserved" {
			t.Fatalf("被拒绝的请求不应修改已有授权目录，got %q", got)
		}
	}

	t.Run("form_explicit_empty_path_clears_allowlist_and_fails_closed", func(t *testing.T) {
		assertClearsAndFailsClosed(t, "application/x-www-form-urlencoded", "path=")
	})
	t.Run("form_missing_path_returns_400", func(t *testing.T) {
		assertRejectsMissingPath(t, "application/x-www-form-urlencoded", "")
	})
	t.Run("json_explicit_empty_path_clears_allowlist_and_fails_closed", func(t *testing.T) {
		assertClearsAndFailsClosed(t, "application/json", `{"path":""}`)
	})
	t.Run("json_missing_path_returns_400", func(t *testing.T) {
		assertRejectsMissingPath(t, "application/json", `{}`)
	})
	t.Run("json_null_path_returns_400", func(t *testing.T) {
		assertRejectsMissingPath(t, "application/json", `{"path":null}`)
	})
}

func TestFNPathConcurrentReadsAndWrites(t *testing.T) {
	gin.SetMode(gin.TestMode)
	restoreFnOSPathsAfterTest(t)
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
				dirs := browser.FnOSLocalPaths()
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
			client := clients.Get115Client(&account)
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

func TestFnOSPathNotAllowedReturnsForbidden(t *testing.T) {
	gin.SetMode(gin.TestMode)

	assertForbidden := func(t *testing.T, w *httptest.ResponseRecorder) {
		t.Helper()
		var resp httpapi.APIResponse[any]
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("解析响应失败: %v, body=%s", err, w.Body.String())
		}
		if w.Code != http.StatusForbidden || resp.Status != http.StatusForbidden || resp.ErrorCode != ErrorCodeForbidden || resp.Message != browser.ErrFnOSPathNotAllowed.Error() {
			t.Fatalf("期望 403 FORBIDDEN (%q)，实际 HTTP=%d body=%s", browser.ErrFnOSPathNotAllowed.Error(), w.Code, w.Body.String())
		}
	}

	t.Run("restrictive_allowlist_blocks_list_and_create", func(t *testing.T) {
		restoreFnOSPathsAfterTest(t)
		t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", "")
		t.Setenv("TRIM_DATA_SHARE_PATHS", "")
		helpers.IsFnOS = true
		helpers.SetAccessiblePathes("/vol1/media")

		listW := httptest.NewRecorder()
		listC, _ := gin.CreateTestContext(listW)
		listC.Request = httptest.NewRequest(http.MethodGet, "/api/path/list?source_type=local&parent_id=/etc", nil)
		GetPathList(listC)
		assertForbidden(t, listW)

		createBody, err := json.Marshal(requests.CreateDirRequest{
			SourceType: models.SourceTypeLocal,
			ParentID:   "/etc",
			ParentPath: "/etc",
			Name:       "forbidden-child",
		})
		if err != nil {
			t.Fatal(err)
		}
		createW := httptest.NewRecorder()
		createC, _ := gin.CreateTestContext(createW)
		createC.Request = httptest.NewRequest(http.MethodPost, "/api/path/create", bytes.NewReader(createBody))
		createC.Request.Header.Set("Content-Type", "application/json")
		CreateDir(createC)
		assertForbidden(t, createW)
	})

	t.Run("empty_allowlist_after_clear_blocks_list_and_create", func(t *testing.T) {
		restoreFnOSPathsAfterTest(t)
		t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", "/vol1/stale-startup")
		t.Setenv("TRIM_DATA_SHARE_PATHS", "")
		helpers.IsFnOS = true
		helpers.SetAccessiblePathes("")

		listW := httptest.NewRecorder()
		listC, _ := gin.CreateTestContext(listW)
		listC.Request = httptest.NewRequest(http.MethodGet, "/api/path/list?source_type=local&parent_id=/etc", nil)
		GetPathList(listC)
		assertForbidden(t, listW)

		createBody, err := json.Marshal(requests.CreateDirRequest{
			SourceType: models.SourceTypeLocal,
			ParentID:   "/etc",
			ParentPath: "/etc",
			Name:       "forbidden-child",
		})
		if err != nil {
			t.Fatal(err)
		}
		createW := httptest.NewRecorder()
		createC, _ := gin.CreateTestContext(createW)
		createC.Request = httptest.NewRequest(http.MethodPost, "/api/path/create", bytes.NewReader(createBody))
		createC.Request.Header.Set("Content-Type", "application/json")
		CreateDir(createC)
		assertForbidden(t, createW)
	})

	t.Run("wrapped_err_not_exist_maps_to_forbidden", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/path/list", nil)
		writePathOperationError(c, fmt.Errorf("%w：%w", browser.ErrFnOSPathNotAllowed, os.ErrNotExist), "获取目录列表失败")
		assertForbidden(t, w)
	})
}
