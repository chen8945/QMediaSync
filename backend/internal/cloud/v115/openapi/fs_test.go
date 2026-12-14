package v115open

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/helpers"
)

func TestFileModifiedAtPrefersOfficialModificationTime(t *testing.T) {
	tests := []struct {
		name string
		file File
		want int64
	}{
		{name: "优先列表修改时间", file: File{Utime: 200, Ptime: 100}, want: 200},
		{name: "修改时间缺失回退上传时间", file: File{Ptime: 100}, want: 100},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.file.ModifiedAt(); got != tt.want {
				t.Fatalf("ModifiedAt() = %d，期望 %d", got, tt.want)
			}
		})
	}
}

func TestFileDetailModifiedAtAndFolderCount(t *testing.T) {
	var detail FileDetail
	if err := json.Unmarshal([]byte(`{"utime":"200","ptime":"100","folder_count":3}`), &detail); err != nil {
		t.Fatalf("解析 115 文件详情失败：%v", err)
	}
	if got := detail.ModifiedAt(); got != 200 {
		t.Fatalf("详情 ModifiedAt() = %d，期望 200", got)
	}
	if got := detail.FolderCount.String(); got != "3" {
		t.Fatalf("FolderCount = %s，期望 3", got)
	}

	detail.Utime = "invalid"
	if got := detail.ModifiedAt(); got != 100 {
		t.Fatalf("无效 utime 回退结果 = %d，期望 100", got)
	}
}

func TestFileDetailPathsAcceptOfficialNumericIDs(t *testing.T) {
	var detail FileDetail
	err := json.Unmarshal([]byte(`{"paths":[{"file_id":0,"file_name":"根目录"},{"file_id":2323423573680609857,"file_name":"多端播放"},{"file_id":"legacy-id","file_name":"旧字符串"}]}`), &detail)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Paths) != 3 || detail.Paths[0].FileId != "0" || detail.Paths[1].FileId != "2323423573680609857" || detail.Paths[2].FileId != "legacy-id" {
		t.Fatalf("详情路径 ID 解析错误：%#v", detail.Paths)
	}
}

type capturedOpenAPIRequest struct {
	Method string
	URL    string
	Body   string
}

type captureOpenAPITransport struct {
	response string
	requests chan capturedOpenAPIRequest
}

func newCaptureOpenAPITransport(response string) *captureOpenAPITransport {
	return &captureOpenAPITransport{
		response: response,
		requests: make(chan capturedOpenAPIRequest, 8),
	}
}

func (t *captureOpenAPITransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}
	t.requests <- capturedOpenAPIRequest{
		Method: req.Method,
		URL:    req.URL.String(),
		Body:   string(body),
	}

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(t.response)),
		Request:    req,
	}
	resp.Header.Set("Content-Type", "application/json")
	return resp, nil
}

func newTestOpenClient(transport *captureOpenAPITransport) *OpenClient {
	ensureOpenAPITestLoggers()
	client := NewClient(
		1,
		"test-app-id",
		"test-access-token",
		"test-refresh-token",
	)
	client.client.SetTransport(transport)
	return client
}

func ensureOpenAPITestLoggers() {
	if helpers.AppLogger == nil {
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	}
	if helpers.V115Log == nil {
		helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	}
}

func receiveCapturedRequest(t *testing.T, transport *captureOpenAPITransport) capturedOpenAPIRequest {
	t.Helper()

	select {
	case req := <-transport.requests:
		return req
	case <-time.After(3 * time.Second):
		t.Fatal("未捕获到 115 OpenAPI 请求")
		return capturedOpenAPIRequest{}
	}
}

func mustParseURLPath(t *testing.T, rawURL string) string {
	t.Helper()

	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("解析请求 URL 失败：%v", err)
	}
	return parsedURL.Path
}

func TestGetFsDetailByPathEmptyArray(t *testing.T) {
	withUnlimitedOpenAPIRequests(t)
	for _, playback := range []bool{false, true} {
		for _, body := range []string{
			`{"state":true,"code":0,"data":[]}`,
			`{"state":true,"code":0,"errno":0,"data":[ ]}`,
			`{"state":1,"data":[]}`,
		} {
			t.Run(fmt.Sprintf("playback=%t/%s", playback, body), func(t *testing.T) {
				var logs bytes.Buffer
				original := helpers.V115Log.Writer()
				helpers.V115Log.SetOutput(&logs)
				t.Cleanup(func() { helpers.V115Log.SetOutput(original) })
				transport := newCaptureOpenAPITransport(body)
				client := newTestOpenClient(transport)
				if playback {
					client = NewPlaybackClient(1, "app", "token", "refresh")
					setPlaybackTestTransport(t, client, transport)
				}
				detail, err := client.GetFsDetailByPath(t.Context(), `media\旧目录`)
				if detail != nil || !errors.Is(err, ErrEmptyPathDetail) || IsAlreadyDeleted(err) {
					t.Fatalf("空路径查询应要求补查，不能确认删除：detail=%+v error=%v", detail, err)
				}
				wrapped := fmt.Errorf("查询父目录：%w", err)
				if !errors.Is(wrapped, ErrEmptyPathDetail) || IsAlreadyDeleted(wrapped) {
					t.Fatalf("包装后错误分类变化：%v", wrapped)
				}
				if len(transport.requests) != 1 {
					t.Fatalf("空数组不应重试路径请求：requests=%d", len(transport.requests))
				}
				request := receiveCapturedRequest(t, transport)
				form, parseErr := url.ParseQuery(request.Body)
				if parseErr != nil || request.Method != http.MethodPost || mustParseURLPath(t, request.URL) != "/open/folder/get_info" || form.Get("path") != "/media/旧目录" {
					t.Fatalf("路径查询请求错误：request=%+v form=%v error=%v", request, form, parseErr)
				}
				if strings.Contains(logs.String(), "cannot unmarshal") || strings.Contains(logs.String(), "解包响应数据失败") {
					t.Fatalf("空数组不应产生 JSON 解码错误日志：%s", logs.String())
				}
			})
		}
	}
}

func TestGetFsDetailByPathValidatesResponse(t *testing.T) {
	withUnlimitedOpenAPIRequests(t)
	const detailJSON = `{"file_id":"9001","file_name":"电影","file_category":"0","paths":[{"file_id":0,"file_name":"根目录"},{"file_id":"7001","file_name":"media"}],"utime":"200","count":1}`
	for _, tt := range []struct {
		name    string
		body    string
		wantOK  bool
		wantAPI int
	}{
		{name: "normal detail", body: `{"state":true,"code":0,"data":` + detailJSON + `}`, wantOK: true},
		{name: "numeric success", body: `{"state":1,"code":0,"data":` + detailJSON + `}`, wantOK: true},
		{name: "empty object", body: `{"state":true,"data":{}}`},
		{name: "null data", body: `{"state":true,"data":null}`},
		{name: "missing data", body: `{"state":true}`},
		{name: "empty file ID", body: `{"state":true,"data":{"file_id":"","file_name":"电影"}}`},
		{name: "nonempty array", body: `{"state":true,"data":[` + detailJSON + `]}`},
		{name: "null array item", body: `{"state":true,"data":[null]}`},
		{name: "string", body: `{"state":true,"data":"[]"}`},
		{name: "number", body: `{"state":true,"data":1}`},
		{name: "boolean", body: `{"state":true,"data":false}`},
		{name: "invalid object field", body: `{"state":true,"data":{"file_id":"9001","count":{}}}`},
		{name: "null response", body: `null`},
		{name: "false state", body: `{"state":false,"code":0,"data":[]}`},
		{name: "missing state", body: `{"code":0,"data":[]}`},
		{name: "null state", body: `{"state":null,"code":0,"data":[]}`},
		{name: "failed detail", body: `{"state":false,"data":` + detailJSON + `}`},
		{name: "detail without state", body: `{"data":` + detailJSON + `}`},
		{name: "success with missing code", body: `{"state":true,"code":430004,"data":[]}`},
		{name: "success with deleted errno", body: `{"state":true,"errno":231011,"data":[]}`},
		{name: "missing state with missing code", body: `{"code":430004,"data":[]}`},
		{name: "conflicting absence codes", body: `{"state":false,"code":430004,"errno":20018,"data":[]}`},
		{name: "errno failure", body: `{"state":false,"errno":20018,"message":"无权访问","data":[]}`, wantAPI: 20018},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := newTestOpenClient(newCaptureOpenAPITransport(tt.body))
			detail, err := client.GetFsDetailByPath(t.Context(), "/media/电影")
			if tt.wantOK {
				if err != nil || detail == nil || detail.FileId != "9001" || detail.FileName != "电影" || detail.Path != "media" || detail.Count != "1" || detail.ModifiedAt() != 200 {
					t.Fatalf("正常详情未保真：detail=%+v error=%v", detail, err)
				}
				return
			}
			if detail != nil || err == nil || errors.Is(err, ErrEmptyPathDetail) || IsAlreadyDeleted(err) {
				t.Fatalf("不确定响应被当成正常、空查询或删除：detail=%+v error=%v", detail, err)
			}
			if tt.wantAPI != 0 {
				apiErr, ok := errors.AsType[*OpenAPIError](err)
				if !ok || apiErr.Code != tt.wantAPI {
					t.Fatalf("丢失业务错误码 %d：%v", tt.wantAPI, err)
				}
			}
		})
	}
}

func TestGetFsDetailByPathPreservesFailures(t *testing.T) {
	withUnlimitedOpenAPIRequests(t)
	for _, tt := range []struct {
		name         string
		body         string
		status       int
		wantAPI      int
		wantDeleted  bool
		emptyToken   bool
		transportErr error
		cancel       bool
	}{
		{name: "missing", body: `{"state":false,"code":430004}`, wantAPI: 430004, wantDeleted: true},
		{name: "deleted", body: `{"state":false,"code":231011}`, wantAPI: 231011, wantDeleted: true},
		{name: "missing errno", body: `{"state":false,"errno":430004}`, wantAPI: 430004, wantDeleted: true},
		{name: "numeric missing", body: `{"state":0,"code":430004}`, wantAPI: 430004, wantDeleted: true},
		{name: "business failure", body: `{"state":false,"code":20018}`, wantAPI: 20018},
		{name: "authentication", body: `{"state":false,"code":40140125}`, wantAPI: ACCESS_TOKEN_EXPIRY_CODE},
		{name: "missing credentials", emptyToken: true, wantAPI: ACCESS_AUTH_INVALID},
		{name: "http unauthorized", status: http.StatusUnauthorized},
		{name: "http forbidden", status: http.StatusForbidden, body: `{"state":true,"data":[]}`},
		{name: "http missing", status: http.StatusNotFound, body: `{"state":false,"code":430004}`, wantAPI: 430004},
		{name: "http unavailable", status: http.StatusServiceUnavailable, body: `{"state":true,"data":[]}`},
		{name: "malformed response", body: `not json`},
		{name: "network failure", transportErr: io.ErrUnexpectedEOF},
		{name: "cancelled", cancel: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int64
			client := NewClient(1, "app", "token", "refresh")
			client.client.SetTransport(playbackTransportFunc(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				if tt.transportErr != nil {
					return nil, tt.transportErr
				}
				status := tt.status
				if status == 0 {
					status = http.StatusOK
				}
				return playbackTestResponse(req, status, tt.body), nil
			}))
			if tt.emptyToken {
				client.SetAuthToken("", "")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.cancel {
				cancel()
			}
			detail, err := client.GetFsDetailByPath(ctx, "/media/电影")
			if detail != nil || err == nil || errors.Is(err, ErrEmptyPathDetail) || IsAlreadyDeleted(err) != tt.wantDeleted {
				t.Fatalf("失败分类错误：detail=%+v error=%v", detail, err)
			}
			if tt.wantAPI != 0 || tt.status != 0 {
				apiErr, ok := errors.AsType[*OpenAPIError](err)
				if !ok || apiErr.Code != tt.wantAPI || apiErr.HTTPStatus != tt.status {
					t.Fatalf("类型化错误未保真：error=%+v code=%d status=%d", err, tt.wantAPI, tt.status)
				}
			}
			if tt.transportErr != nil && !errors.Is(err, tt.transportErr) || tt.cancel && !errors.Is(err, context.Canceled) {
				t.Fatalf("原错误链丢失：%v", err)
			}
			if (tt.emptyToken || tt.cancel) && calls.Load() != 0 {
				t.Fatalf("取消或无凭据时仍发出 %d 次请求", calls.Load())
			}
		})
	}
}

func TestGetFsListWithOptionsEnablesExplicitOrdering(t *testing.T) {
	follow, mixed := 0, 2
	withUnlimitedOpenAPIRequests(t)
	for _, tt := range []struct {
		name        string
		options     FileListOptions
		customOrder string
	}{
		{name: "默认排序不覆盖网盘设置"},
		{name: "完整排序", options: FileListOptions{Order: "user_utime", Asc: "0"}, customOrder: "1"},
		{name: "跟随网盘", options: FileListOptions{CustomOrder: &follow}, customOrder: "0"},
		{name: "关闭目录置顶", options: FileListOptions{Order: "file_size", Asc: "0", CustomOrder: &mixed}, customOrder: "2"},
		{name: "仅排序字段", options: FileListOptions{Order: "file_name"}, customOrder: "1"},
		{name: "仅排序方向", options: FileListOptions{Asc: "1"}, customOrder: "1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			transport := newCaptureOpenAPITransport(`{"state":true,"data":[],"count":0}`)
			client := newTestOpenClient(transport)
			if _, err := client.GetFsListWithOptions(t.Context(), "123", true, false, true, 0, 20, tt.options); err != nil {
				t.Fatal(err)
			}
			request := receiveCapturedRequest(t, transport)
			endpoint, err := url.Parse(request.URL)
			if err != nil {
				t.Fatal(err)
			}
			query := endpoint.Query()
			if query.Get("custom_order") != tt.customOrder || query.Get("o") != tt.options.Order || query.Get("asc") != tt.options.Asc {
				t.Fatalf("排序参数错误：%v", query)
			}
			if tt.customOrder == "" && (query.Has("custom_order") || query.Has("o") || query.Has("asc")) {
				t.Fatal("空排序选项仍发送了排序参数")
			}
		})
	}
}

func TestOpenClient_FileMutationEndpointsUseOfficialPaths(t *testing.T) {
	tests := []struct {
		name     string
		response string
		wantPath string
		action   func(context.Context, *OpenClient) error
	}{
		{
			name:     "重命名使用文件更新接口",
			response: `{"state":true,"code":0,"data":{}}`,
			wantPath: "/open/ufile/update",
			action: func(ctx context.Context, client *OpenClient) error {
				_, err := client.ReName(ctx, "1001", "new-name")
				return err
			},
		},
		{
			name:     "移动使用文件移动接口",
			response: `{"state":true,"code":0,"data":[]}`,
			wantPath: "/open/ufile/move",
			action: func(ctx context.Context, client *OpenClient) error {
				_, err := client.Move(ctx, []string{"1001"}, "2001")
				return err
			},
		},
		{
			name:     "复制使用文件复制接口",
			response: `{"state":true,"code":0,"data":[]}`,
			wantPath: "/open/ufile/copy",
			action: func(ctx context.Context, client *OpenClient) error {
				_, err := client.Copy(ctx, []string{"1001"}, "2001", false)
				return err
			},
		},
		{
			name:     "删除使用文件删除接口",
			response: `{"state":true,"code":0,"data":[]}`,
			wantPath: "/open/ufile/delete",
			action: func(ctx context.Context, client *OpenClient) error {
				_, err := client.Del(ctx, []string{"1001"}, "2001")
				return err
			},
		},
		{
			name:     "新建文件夹使用新建文件夹接口",
			response: `{"state":true,"code":0,"data":{"file_name":"new-dir","file_id":"new-dir-id"}}`,
			wantPath: "/open/folder/add",
			action: func(ctx context.Context, client *OpenClient) error {
				_, err := client.MkDir(ctx, "parent-cid", "new-dir")
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transport := newCaptureOpenAPITransport(tt.response)
			client := newTestOpenClient(transport)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			if err := tt.action(ctx, client); err != nil {
				t.Fatalf("调用 115 OpenAPI 失败：%v", err)
			}

			req := receiveCapturedRequest(t, transport)
			if req.Method != http.MethodPost {
				t.Fatalf("请求方法 = %s，want %s", req.Method, http.MethodPost)
			}
			gotPath := mustParseURLPath(t, req.URL)
			if gotPath != tt.wantPath {
				t.Fatalf("请求路径 = %s，want %s", gotPath, tt.wantPath)
			}
		})
	}
}

func TestOpenClientCopyWithResultPreservesCandidateIdentity(t *testing.T) {
	withUnlimitedOpenAPIRequests(t)
	tests := []struct {
		name string
		data string
		want []CopyCandidate
	}{
		{name: "对象数组", data: `[{"file_id":"2323423573680609857","pick_code":"copy-pick"}]`, want: []CopyCandidate{{FileID: "2323423573680609857", PickCode: "copy-pick"}}},
		{name: "数字 ID 数组不丢精度", data: `[2323423573680609857]`, want: []CopyCandidate{{FileID: "2323423573680609857"}}},
		{name: "字符串 ID 数组", data: `["2323423573680609857"]`, want: []CopyCandidate{{FileID: "2323423573680609857"}}},
		{name: "空数组是合法成功结果", data: `[]`},
		{name: "对象数字 ID", data: `[{"file_id":2323423573680609857}]`, want: []CopyCandidate{{FileID: "2323423573680609857"}}},
		{name: "未知对象保持原数据", data: `[{"source_id":"100","target_id":"200"}]`},
		{name: "未知顶层保持原数据", data: `{"ids":[123]}`},
		{name: "拒绝负数小数零和布尔值", data: `[-1,1.5,0,true,{"file_id":null}]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transport := newCaptureOpenAPITransport(`{"state":true,"data":` + tt.data + `}`)
			client := NewPlaybackClient(1, "app", "token", "refresh")
			setPlaybackTestTransport(t, client, transport)
			result, err := client.CopyWithResult(t.Context(), []string{"100"}, "200", true)
			if err != nil {
				t.Fatal(err)
			}
			if string(result.Data) != tt.data || !reflect.DeepEqual(result.Candidates, tt.want) {
				t.Fatalf("复制结果 = %#v，候选期望 %#v", result, tt.want)
			}
			req := receiveCapturedRequest(t, transport)
			values, err := url.ParseQuery(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			if values.Get("nodupli") != "0" || values.Get("file_id") != "100" || values.Get("pid") != "200" {
				t.Fatalf("复制参数不匹配：%v", values)
			}
		})
	}
}

func TestOpenClientCopyKeepsLegacyDuplicateFlag(t *testing.T) {
	withUnlimitedOpenAPIRequests(t)
	for _, tt := range []struct {
		name      string
		overwrite bool
		state     bool
		response  string
		wantFlag  string
		wantErr   bool
	}{
		{name: "允许重复", overwrite: true, state: true, response: `{"state":true,"data":[],"count":0}`, wantFlag: "0"},
		{name: "禁止重复", state: true, response: `{"state":true,"data":[],"count":0}`, wantFlag: "1"},
		{name: "失败响应返回错误", response: `{"state":false,"data":[]}`, wantFlag: "1", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			transport := newCaptureOpenAPITransport(tt.response)
			client := newTestOpenClient(transport)
			ok, err := client.Copy(t.Context(), []string{"1"}, "2", tt.overwrite)
			if (err != nil) != tt.wantErr || ok != tt.state {
				t.Fatalf("原 Copy 返回值改变：ok=%v err=%v", ok, err)
			}
			req := receiveCapturedRequest(t, transport)
			values, err := url.ParseQuery(req.Body)
			if err != nil || values.Get("nodupli") != tt.wantFlag {
				t.Fatalf("原 Copy 重复标记改变：%s", req.Body)
			}
		})
	}
}

func TestFileListSortEchoPreservesAbsentAndDescending(t *testing.T) {
	var descending, absent FileListResp
	if err := json.Unmarshal([]byte(`{"count":7,"sys_count":2,"order":"user_utime","is_asc":0}`), &descending); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{}`), &absent); err != nil {
		t.Fatal(err)
	}
	if descending.Order == nil || *descending.Order != "user_utime" || descending.IsAsc == nil || *descending.IsAsc != 0 || absent.Order != nil || absent.IsAsc != nil {
		t.Fatal("实际降序与缺失回显必须可区分")
	}
	if descending.Count != 7 {
		t.Fatal("系统目录已经计入count")
	}
}

func TestFileListRejectsInvalidCustomOrdering(t *testing.T) {
	for _, tc := range []struct {
		name   string
		custom int
		order  string
	}{
		{name: "负数", custom: -1}, {name: "未知模式", custom: 3}, {name: "跟随同时指定字段", custom: 0, order: "file_name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := newCaptureOpenAPITransport(`{"state":true,"data":[],"count":0}`)
			client := newTestOpenClient(transport)
			if _, err := client.GetFsListWithOptions(t.Context(), "0", true, false, true, 0, 1000, FileListOptions{Order: tc.order, CustomOrder: &tc.custom}); err == nil {
				t.Fatal("非法排序参数应在发起请求前拒绝")
			}
		})
	}
}

func TestGetFsListRejectsFailedResponseWithoutCode(t *testing.T) {
	withUnlimitedOpenAPIRequests(t)
	for _, body := range []string{`{"state":false,"count":0,"data":[]}`, `{"state":true,"errno":40140125,"count":0,"data":[]}`} {
		t.Run(body, func(t *testing.T) {
			client := newRefreshTestClient(&refreshStubTransport{response: body})
			files, err := client.GetFsList(t.Context(), "root", false, false, false, 0, 1)
			if err == nil || files != nil {
				t.Fatalf("failed response accepted as empty view: files=%+v error=%v", files, err)
			}
		})
	}
}

func TestDelOnceNeverReplaysUnknownResult(t *testing.T) {
	withUnlimitedOpenAPIRequests(t)
	for _, tc := range []struct {
		name, body string
		wantOK     bool
	}{
		{name: "success", body: `{"state":true,"code":0}`, wantOK: true},
		{name: "false", body: `{"state":false,"code":123456,"message":"unknown"}`},
		{name: "bad response", body: `not json`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := newCaptureOpenAPITransport(tc.body)
			client := newTestOpenClient(transport)
			ok, err := client.DelOnce(t.Context(), []string{"9001"}, "7001")
			if ok != tc.wantOK || (!ok && err == nil) {
				t.Fatalf("ok=%v err=%v", ok, err)
			}
			req := receiveCapturedRequest(t, transport)
			values, parseErr := url.ParseQuery(req.Body)
			if parseErr != nil || values.Get("file_ids") != "9001" || values.Get("parent_id") != "7001" {
				t.Fatalf("wrong params %s %v", req.Body, parseErr)
			}
			if len(transport.requests) != 0 {
				t.Fatal("destructive request retried")
			}
		})
	}
}

func TestGetFsListRejectsIncompleteResponse(t *testing.T) {
	withUnlimitedOpenAPIRequests(t)
	for _, tc := range []struct {
		name, body string
		wantErr    bool
	}{
		{name: "empty", body: `{"state":true,"count":0,"data":[]}`},
		{name: "explicit empty null", body: `{"state":true,"count":0,"data":null}`},
		{name: "missing count", body: `{"state":true,"data":[]}`, wantErr: true},
		{name: "missing data", body: `{"state":true,"count":0}`, wantErr: true},
		{name: "null with nonzero count", body: `{"state":true,"count":1,"data":null}`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestOpenClient(newCaptureOpenAPITransport(tc.body))
			_, err := client.GetFsList(t.Context(), "7", true, true, true, 0, 1000)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestDelOnceTransportFailureDoesNotReplay(t *testing.T) {
	withUnlimitedOpenAPIRequests(t)
	client := NewClient(1, "test-app", "test-token", "test-refresh")
	calls := 0
	client.client.SetTransport(playbackTransportFunc(func(r *http.Request) (*http.Response, error) { calls++; return nil, io.ErrUnexpectedEOF }))
	if ok, err := client.DelOnce(t.Context(), []string{"10"}, "7"); ok || err == nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if calls != 1 {
		t.Fatalf("transport calls=%d", calls)
	}
}

func TestOpenClientFileMutationsReturnErrorOnFailurePayload(t *testing.T) {
	withUnlimitedOpenAPIRequests(t)
	cases := []struct {
		name     string
		response string
		wantCode int
	}{
		{name: "state为false且无错误码", response: `{"state":false,"code":0}`},
		{name: "state为false且携带errno", response: `{"state":false,"errno":20018,"message":"无权操作"}`, wantCode: 20018},
		{name: "state为true但code非零", response: `{"state":true,"code":20018,"message":"操作失败"}`, wantCode: 20018},
		{name: "state为true但errno非零", response: `{"state":true,"errno":430004,"error":"目标不存在"}`, wantCode: 430004},
		{name: "非JSON响应", response: `not json`},
	}

	for _, tc := range cases {
		t.Run("ReName/"+tc.name, func(t *testing.T) {
			client := newTestOpenClient(newCaptureOpenAPITransport(tc.response))
			ok, err := client.ReName(t.Context(), "1001", "new-name")
			if ok || err == nil {
				t.Fatalf("ReName 应返回错误：ok=%v err=%v", ok, err)
			}
			if tc.wantCode != 0 {
				apiErr, matched := errors.AsType[*OpenAPIError](err)
				if !matched || apiErr.Code != tc.wantCode {
					t.Fatalf("ReName 错误码不匹配：got=%v wantCode=%d", err, tc.wantCode)
				}
			}
		})

		t.Run("Move/"+tc.name, func(t *testing.T) {
			client := newTestOpenClient(newCaptureOpenAPITransport(tc.response))
			ok, err := client.Move(t.Context(), []string{"1001"}, "2001")
			if ok || err == nil {
				t.Fatalf("Move 应返回错误：ok=%v err=%v", ok, err)
			}
			if tc.wantCode != 0 {
				apiErr, matched := errors.AsType[*OpenAPIError](err)
				if !matched || apiErr.Code != tc.wantCode {
					t.Fatalf("Move 错误码不匹配：got=%v wantCode=%d", err, tc.wantCode)
				}
			}
		})

		t.Run("Copy/"+tc.name, func(t *testing.T) {
			client := newTestOpenClient(newCaptureOpenAPITransport(tc.response))
			ok, err := client.Copy(t.Context(), []string{"1001"}, "2001", false)
			if ok || err == nil {
				t.Fatalf("Copy 应返回错误：ok=%v err=%v", ok, err)
			}
			if tc.wantCode != 0 {
				apiErr, matched := errors.AsType[*OpenAPIError](err)
				if !matched || apiErr.Code != tc.wantCode {
					t.Fatalf("Copy 错误码不匹配：got=%v wantCode=%d", err, tc.wantCode)
				}
			}
		})

		t.Run("CopyWithResult/"+tc.name, func(t *testing.T) {
			client := newTestOpenClient(newCaptureOpenAPITransport(tc.response))
			res, err := client.CopyWithResult(t.Context(), []string{"1001"}, "2001", true)
			if res != nil || err == nil {
				t.Fatalf("CopyWithResult 应返回错误：res=%+v err=%v", res, err)
			}
			if tc.wantCode != 0 {
				apiErr, matched := errors.AsType[*OpenAPIError](err)
				if !matched || apiErr.Code != tc.wantCode {
					t.Fatalf("CopyWithResult 错误码不匹配：got=%v wantCode=%d", err, tc.wantCode)
				}
			}
		})
	}

	mkdirCases := []struct {
		name     string
		response string
		wantCode int
	}{
		{name: "state为false且带有效file_id", response: `{"state":false,"code":0,"data":{"file_id":"new-dir"}}`},
		{name: "state为false且携带errno", response: `{"state":false,"errno":20018,"message":"创建失败"}`, wantCode: 20018},
		{name: "state为true但code非零", response: `{"state":true,"code":20018,"message":"失败","data":{"file_id":"new-dir"}}`, wantCode: 20018},
		{name: "state为true但errno非零", response: `{"state":true,"errno":20019,"error":"目录已存在","data":{"file_id":"new-dir"}}`, wantCode: 20019},
		{name: "file_id为空字符串", response: `{"state":true,"code":0,"data":{"file_id":""}}`},
		{name: "file_id为空白字符串", response: `{"state":true,"code":0,"data":{"file_id":"   "}}`},
		{name: "data缺少file_id", response: `{"state":true,"code":0,"data":{}}`},
		{name: "data为数组导致file_id为空", response: `{"state":true,"code":0,"data":[]}`},
		{name: "非JSON响应", response: `not json`},
	}

	for _, tc := range mkdirCases {
		t.Run("MkDir/"+tc.name, func(t *testing.T) {
			client := newTestOpenClient(newCaptureOpenAPITransport(tc.response))
			dirID, err := client.MkDir(t.Context(), "parent-1", "new-dir")
			if dirID != "" || err == nil {
				t.Fatalf("MkDir 应返回错误：dirID=%q err=%v", dirID, err)
			}
			if tc.wantCode != 0 {
				apiErr, matched := errors.AsType[*OpenAPIError](err)
				if !matched || apiErr.Code != tc.wantCode {
					t.Fatalf("MkDir 错误码不匹配：got=%v wantCode=%d", err, tc.wantCode)
				}
			}
		})
	}
}

func TestOpenClientFileMutationsRejectRootAndBlankSourceIDsWithoutHTTP(t *testing.T) {
	withUnlimitedOpenAPIRequests(t)

	transport := newCaptureOpenAPITransport(`{"state":true,"code":0,"data":[]}`)
	client := newTestOpenClient(transport)

	invalidIDs := []struct {
		name string
		id   string
	}{
		{name: "empty", id: ""},
		{name: "spaces_only", id: "   "},
		{name: "root_zero", id: "0"},
		{name: "untrimmed_root_zero", id: " 0 "},
		{name: "tab_root_zero", id: "\t0\n"},
		{name: "double_zero", id: "00"},
		{name: "triple_zero", id: "000"},
		{name: "plus_zero", id: "+0"},
		{name: "minus_zero", id: "-0"},
		{name: "signed_positive", id: "+123"},
		{name: "signed_negative", id: "-123"},
		{name: "comma_injection_root", id: "123,0"},
		{name: "comma_injection_multi", id: "123,456"},
		{name: "leading_comma", id: ",123"},
		{name: "trailing_comma", id: "123,"},
		{name: "internal_whitespace", id: "123 456"},
		{name: "internal_tab", id: "123\t0"},
		{name: "slash", id: "123/456"},
		{name: "backslash", id: `123\456`},
		{name: "non_digit_alpha", id: "file-id"},
		{name: "decimal", id: "123.45"},
		{name: "fullwidth_digits", id: "１２３"},
	}

	for _, tc := range invalidIDs {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if ok, err := client.Del(t.Context(), []string{tc.id}, "0"); ok || err == nil {
				t.Fatalf("Del(%q) = (%v, %v), want error", tc.id, ok, err)
			}
			if ok, err := client.Del(t.Context(), []string{"123", tc.id}, "0"); ok || err == nil {
				t.Fatalf("Del(mixed %q) = (%v, %v), want error", tc.id, ok, err)
			}
			if ok, err := client.DelOnce(t.Context(), []string{tc.id}, "0"); ok || err == nil {
				t.Fatalf("DelOnce(%q) = (%v, %v), want error", tc.id, ok, err)
			}
			if ok, err := client.DelOnceGuarded(t.Context(), []string{tc.id}, "0", func() error { return nil }); ok || err == nil {
				t.Fatalf("DelOnceGuarded(%q) = (%v, %v), want error", tc.id, ok, err)
			}
			if ok, err := client.ReName(t.Context(), tc.id, "renamed.mkv"); ok || err == nil {
				t.Fatalf("ReName(%q) = (%v, %v), want error", tc.id, ok, err)
			}
			if ok, err := client.Move(t.Context(), []string{tc.id}, "200"); ok || err == nil {
				t.Fatalf("Move(%q) = (%v, %v), want error", tc.id, ok, err)
			}
			if ok, err := client.Copy(t.Context(), []string{tc.id}, "200", false); ok || err == nil {
				t.Fatalf("Copy(%q) = (%v, %v), want error", tc.id, ok, err)
			}
			if res, err := client.CopyWithResult(t.Context(), []string{tc.id}, "200", false); res != nil || err == nil {
				t.Fatalf("CopyWithResult(%q) = (%+v, %v), want error", tc.id, res, err)
			}
		})
	}

	if ok, err := client.Del(t.Context(), nil, "0"); ok || err == nil {
		t.Fatalf("Del(nil) = (%v, %v), want error", ok, err)
	}
	if ok, err := client.Move(t.Context(), nil, "0"); ok || err == nil {
		t.Fatalf("Move(nil) = (%v, %v), want error", ok, err)
	}
	if ok, err := client.Copy(t.Context(), nil, "0", false); ok || err == nil {
		t.Fatalf("Copy(nil) = (%v, %v), want error", ok, err)
	}

	if got := len(transport.requests); got != 0 {
		t.Fatalf("invalid source IDs triggered %d upstream HTTP requests, want 0", got)
	}

	t.Run("allow_root_destination_and_trimmed_source_id", func(t *testing.T) {
		if ok, err := client.Move(t.Context(), []string{" 100 "}, "0"); !ok || err != nil {
			t.Fatalf("Move into root failed: ok=%v err=%v", ok, err)
		}
		moveReq := receiveCapturedRequest(t, transport)
		moveForm, err := url.ParseQuery(moveReq.Body)
		if err != nil || moveForm.Get("file_ids") != "100" || moveForm.Get("to_cid") != "0" {
			t.Fatalf("Move form = %v, err = %v", moveForm, err)
		}

		if ok, err := client.Copy(t.Context(), []string{" 101 "}, "0", false); !ok || err != nil {
			t.Fatalf("Copy into root failed: ok=%v err=%v", ok, err)
		}
		copyReq := receiveCapturedRequest(t, transport)
		copyForm, err := url.ParseQuery(copyReq.Body)
		if err != nil || copyForm.Get("file_id") != "101" || copyForm.Get("pid") != "0" {
			t.Fatalf("Copy form = %v, err = %v", copyForm, err)
		}

		if ok, err := client.Del(t.Context(), []string{" 102 "}, "0"); !ok || err != nil {
			t.Fatalf("Del from root parent failed: ok=%v err=%v", ok, err)
		}
		delReq := receiveCapturedRequest(t, transport)
		delForm, err := url.ParseQuery(delReq.Body)
		if err != nil || delForm.Get("file_ids") != "102" || delForm.Get("parent_id") != "0" {
			t.Fatalf("Del form = %v, err = %v", delForm, err)
		}
	})
}

func TestGetFsDetailByPathRejectsRootAndBackslashPaths(t *testing.T) {
	withUnlimitedOpenAPIRequests(t)

	rootInputs := []struct {
		name string
		path string
	}{
		{name: "single_backslash", path: `\`},
		{name: "double_backslash", path: `\\`},
		{name: "root_slash", path: "/"},
		{name: "double_slash", path: "//"},
		{name: "empty", path: ""},
		{name: "dot", path: "."},
		{name: "slash_dot", path: "/."},
		{name: "dot_backslash", path: `.\`},
	}

	for _, tc := range rootInputs {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			transport := newCaptureOpenAPITransport(`{"state":true,"code":0,"data":{"file_id":"9001"}}`)
			client := newTestOpenClient(transport)

			detail, err := client.GetFsDetailByPath(t.Context(), tc.path)
			if detail != nil || err == nil {
				t.Fatalf("GetFsDetailByPath(%q) = (%+v, %v), want error", tc.path, detail, err)
			}
			if got := len(transport.requests); got != 0 {
				t.Fatalf("GetFsDetailByPath(%q) sent %d HTTP requests, want 0", tc.path, got)
			}
		})
	}

	t.Run("normalizes_backslash_subpath", func(t *testing.T) {
		transport := newCaptureOpenAPITransport(`{"state":true,"code":0,"data":{"file_id":"9001","file_name":"movie"}}`)
		client := newTestOpenClient(transport)

		detail, err := client.GetFsDetailByPath(t.Context(), `\media\\movie\`)
		if err != nil || detail == nil || detail.FileId != "9001" {
			t.Fatalf("GetFsDetailByPath normalized path failed: detail=%+v err=%v", detail, err)
		}
		req := receiveCapturedRequest(t, transport)
		form, parseErr := url.ParseQuery(req.Body)
		if parseErr != nil || form.Get("path") != "/media/movie" {
			t.Fatalf("normalized form path = %q, err = %v", form.Get("path"), parseErr)
		}
	})
}
