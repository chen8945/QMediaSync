package baidupan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
)

func newTestBaiduClient(serverURL, token string) *Client {
	c := NewBaiDuPanClientWithToken(token)
	c.SetBaseURLs(serverURL, serverURL)
	c.SetAPIRateLimit(0)
	return c
}

func TestFileManagerChecksItemErrors(t *testing.T) {
	ensureBaiduPanTestLoggers()
	items := []MoveOrCopyItem{{Path: "/source/A", Dest: "/target", NewName: "B"}}
	operations := []struct {
		name string
		call func(*Client) error
	}{
		{name: "删除", call: func(c *Client) error { return c.Del(t.Context(), []string{"/source/A"}) }},
		{name: "重命名", call: func(c *Client) error { return c.Rename(t.Context(), "/source/A", "B") }},
		{name: "批量重命名", call: func(c *Client) error {
			return c.RenameBatch(t.Context(), []ReNameItem{{Path: "/source/A", NewName: "B"}})
		}},
		{name: "移动", call: func(c *Client) error { return c.Move(t.Context(), "/source/A", "/target", "B") }},
		{name: "批量移动", call: func(c *Client) error { return c.MoveBatch(t.Context(), items) }},
		{name: "复制", call: func(c *Client) error { return c.Copy(t.Context(), "/source/A", "/target") }},
		{name: "批量复制", call: func(c *Client) error { return c.CopyBatch(t.Context(), items) }},
	}
	for _, tc := range []struct {
		name      string
		body      string
		wantErr   bool
		wantToken bool
	}{
		{name: "全部成功", body: `{"errno":0,"info":[{"errno":0},{"errno":0}]}`},
		{name: "旧版无逐项结果", body: `{"errno":0}`},
		{name: "部分失败", body: `{"errno":0,"info":[{"errno":0},{"errno":-9}]}`, wantErr: true},
		{name: "全部失败", body: `{"errno":0,"info":[{"errno":-9},{"errno":-7}]}`, wantErr: true},
		{name: "顶层失败优先", body: `{"errno":-6,"info":[{"errno":-9}]}`, wantErr: true, wantToken: true},
		{name: "逐项凭据错误", body: `{"errno":0,"info":[{"errno":20016}]}`, wantErr: true, wantToken: true},
		{name: "逐项格式错误", body: `{"errno":0,"info":{"errno":-9}}`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Query().Get("method") != "filemanager" {
					t.Errorf("非文件管理请求：%s", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			client := newTestBaiduClient(server.URL, "test-token")
			for _, operation := range operations {
				t.Run(operation.name, func(t *testing.T) {
					err := operation.call(client)
					if (err != nil) != tc.wantErr {
						t.Fatalf("错误 = %v，期望失败 = %v", err, tc.wantErr)
					}
					if _, ok := errors.AsType[*TokenInvalidError](err); ok != tc.wantToken {
						t.Fatalf("凭据错误分类不符：%v", err)
					}
				})
			}
			if calls != len(operations) {
				t.Fatalf("请求次数 = %d，期望 %d，操作不能自动重发", calls, len(operations))
			}
		})
	}
}

func TestGetFileDetailRejectsEmptyList(t *testing.T) {
	ensureBaiduPanTestLoggers()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errno": 0, "list": []}`))
	}))
	defer server.Close()

	client := newTestBaiduClient(server.URL, "test-token")

	defer func() {
		if recovered := recover(); recovered != nil {
			t.Fatalf("空文件列表不应触发 panic: %v", recovered)
		}
	}()

	_, err := client.GetFileDetail(context.Background(), "123", 1)
	if err == nil || !strings.Contains(err.Error(), "文件详情为空") {
		t.Fatalf("空文件列表错误 = %v，期望明确的文件详情为空错误", err)
	}
}

func resetBaiduClientCache(t *testing.T) {
	t.Helper()
	original := cachedClients
	cachedClients = cloudkit.NewAccountCache[*Client]()
	t.Cleanup(func() {
		cachedClients.ForEach(func(_ uint, c *Client) {
			_ = c.Close()
		})
		cachedClients = original
	})
}

// 所有 Token 写入入口都必须允许与持有同一客户端的请求并发。
func TestClientConcurrentTokenUpdates(t *testing.T) {
	ensureBaiduPanTestLoggers()
	for _, tt := range []struct {
		name   string
		update func(*Client, string)
	}{
		{name: "缓存命中", update: func(_ *Client, token string) { NewBaiDuPanClient(1, token) }},
		{name: "刷新 Token", update: func(_ *Client, token string) { UpdateToken(1, token) }},
		{name: "直接设置", update: (*Client).SetAuthToken},
		{name: "条件刷新", update: func(_ *Client, token string) {
			expected := "initial-token"
			if token == "initial-token" {
				expected = "updated-token"
			}
			UpdateTokenIfCurrent(1, expected, token)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resetBaiduClientCache(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				token := r.URL.Query().Get("access_token")
				if token != "initial-token" && token != "updated-token" {
					t.Error("请求未使用完整的 Token 快照")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"errno":0,"total":1024}`)
			}))
			defer server.Close()
			client := NewBaiDuPanClient(1, "initial-token")
			client.SetBaseURLs(server.URL, server.URL)
			client.SetAPIRateLimit(0)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			start := make(chan struct{})
			var workers sync.WaitGroup
			workers.Go(func() {
				<-start
				for i := range 200 {
					token := "updated-token"
					if i%2 == 1 {
						token = "initial-token"
					}
					tt.update(client, token)
					runtime.Gosched()
				}
			})
			for range 4 {
				workers.Go(func() {
					<-start
					for range 10 {
						if _, err := client.GetQuota(ctx); err != nil {
							t.Errorf("并发更新 Token 时请求失败：%v", err)
							return
						}
					}
				})
			}
			close(start)
			workers.Wait()
			tt.update(client, "updated-token")
			if client.getAccessToken() != "updated-token" {
				t.Fatal("更新未对已持有的共享客户端生效")
			}
		})
	}
}

func TestGetCachedClientDoesNotOverwriteCachedCredentials(t *testing.T) {
	resetBaiduClientCache(t)

	initial := GetCachedClient(77, "fresh-token")
	if initial == nil || initial.getAccessToken() != "fresh-token" {
		t.Fatalf("首次创建缓存客户端异常：%v", initial)
	}
	UpdateToken(77, "rotated-token")

	// 旧快照再次调用 GetCachedClient 不能覆盖已轮换的新凭据。
	reused := GetCachedClient(77, "stale-snapshot-token")
	if reused != initial {
		t.Fatal("GetCachedClient 命中缓存时未复用同一实例")
	}
	if got := reused.getAccessToken(); got != "rotated-token" {
		t.Fatalf("GetCachedClient 覆盖了缓存凭据：got=%q want=%q", got, "rotated-token")
	}

	// NewBaiDuPanClient 仍保留覆盖语义，供显式更换授权路径使用。
	updated := NewBaiDuPanClient(77, "reauthorized-token")
	if updated != initial || updated.getAccessToken() != "reauthorized-token" {
		t.Fatalf("NewBaiDuPanClient 未更新已有缓存凭据：got=%q", updated.getAccessToken())
	}
}

func TestUpdateTokenIfCurrentSkipsReplacedCredentials(t *testing.T) {
	resetBaiduClientCache(t)

	client := NewBaiDuPanClient(12, "new-token")
	if UpdateTokenIfCurrent(12, "old-token", "stale-token") {
		t.Fatal("共享客户端凭据已替换时不应接受旧刷新结果")
	}
	if got := client.getAccessToken(); got != "new-token" {
		t.Fatalf("旧刷新结果改变了新共享凭据: %q", got)
	}
	if !UpdateTokenIfCurrent(12, "new-token", "latest-token") {
		t.Fatal("当前共享客户端凭据应允许条件更新")
	}
	if got := client.getAccessToken(); got != "latest-token" {
		t.Fatalf("条件更新未应用: %q", got)
	}
	if !UpdateTokenIfCurrent(12, "latest-token", "") || client.getAccessToken() != "" {
		t.Fatal("当前凭据应允许条件清空")
	}
	if !UpdateTokenIfCurrent(12, "", "restored-token") {
		t.Fatal("空凭据应允许重新授权")
	}
	if UpdateTokenIfCurrent(99, "", "unexpected-token") {
		t.Fatal("条件更新不能创建不存在的缓存客户端")
	}
}

// 长上传后续分片与创建请求必须读取刷新后的 Token，不能固定整次上传的凭据。
func TestUploadReadsTokenForEachRequest(t *testing.T) {
	ensureBaiduPanTestLoggers()
	client := NewBaiDuPanClientWithToken("precreate-token")
	client.SetAPIRateLimit(0)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Query().Get("method")
		if r.URL.Query().Get("access_token") != method+"-token" {
			t.Errorf("%s 请求未读取更新后的 Token", method)
		}
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "precreate":
			client.SetAuthToken("upload-token")
			_, _ = io.WriteString(w, `{"errno":0,"uploadid":"upload-id","block_list":[0]}`)
		case "upload":
			client.SetAuthToken("create-token")
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = io.WriteString(w, `{"errno":0,"md5":"chunk-md5"}`)
		case "create":
			_, _ = io.WriteString(w, `{"errno":0,"fs_id":123}`)
		default:
			t.Errorf("意外的上传请求：%s", method)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	client.SetBaseURLs(server.URL, server.URL)
	localPath := filepath.Join(t.TempDir(), "upload.nfo")
	if err := os.WriteFile(localPath, []byte("upload"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := client.Upload(t.Context(), localPath, "/upload.nfo")
	if err != nil || result == nil || result.FsId == nil || *result.FsId != 123 {
		t.Fatalf("更新 Token 后上传结果 = %+v，错误 = %v", result, err)
	}
	if requests.Load() != 3 {
		t.Fatalf("上传请求次数 = %d，期望 3", requests.Load())
	}
}

func TestUploadCancelsInFlightPart(t *testing.T) {
	ensureBaiduPanTestLoggers()
	client := NewBaiDuPanClientWithToken("upload-token")
	client.SetAPIRateLimit(0)
	requested, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var creates atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("method") {
		case "precreate":
			_, _ = io.WriteString(w, `{"errno":0,"uploadid":"upload-id","block_list":[0]}`)
		case "upload":
			_, _ = io.Copy(io.Discard, r.Body)
			close(requested)
			select {
			case <-r.Context().Done():
				close(cancelled)
			case <-release:
			}
		case "create":
			creates.Add(1)
			_, _ = io.WriteString(w, `{"errno":0,"fs_id":123}`)
		default:
			t.Errorf("意外的上传请求：%s", r.URL.Query().Get("method"))
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(func() { close(release); server.Close() })
	client.SetBaseURLs(server.URL, server.URL)
	localPath := filepath.Join(t.TempDir(), "upload.nfo")
	if err := os.WriteFile(localPath, []byte("upload"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := client.Upload(ctx, localPath, "/upload.nfo")
		result <- err
	}()
	select {
	case <-requested:
	case <-time.After(3 * time.Second):
		t.Fatal("上传没有进入分片请求")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取消上传应保留context错误：%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("取消没有结束分片上传")
	}
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("分片HTTP请求未被取消")
	}
	if creates.Load() != 0 {
		t.Fatal("取消分片后不能创建远端文件")
	}
}

func TestGetFileListRejectsMissingList(t *testing.T) {
	ensureBaiduPanTestLoggers()
	for _, tc := range []struct {
		name, body string
		wantErr    bool
	}{
		{name: "empty array", body: `{"errno":0,"list":[]}`},
		{name: "missing list", body: `{"errno":0}`, wantErr: true},
		{name: "null list", body: `{"errno":0,"list":null}`, wantErr: true},
		{name: "null body", body: `null`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			c := newTestBaiduClient(server.URL, "test")
			_, err := c.GetFileList(t.Context(), "/media", 0, 1, 0, 1000)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestGetFileDetailDistinguishesAbsentFromInvalid(t *testing.T) {
	ensureBaiduPanTestLoggers()
	for _, tc := range []struct {
		name, body string
		absent     bool
	}{
		{name: "confirmed empty", body: `{"errno":0,"list":[]}`, absent: true},
		{name: "missing list", body: `{"errno":0}`},
		{name: "null list", body: `{"errno":0,"list":null}`},
		{name: "missing status", body: `{"list":[]}`},
		{name: "null entry", body: `{"errno":0,"list":[null]}`},
		{name: "business failure", body: `{"errno":-9,"list":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			c := newTestBaiduClient(server.URL, "test")
			_, err := c.GetFileDetail(t.Context(), "10", 0)
			if err == nil || errors.Is(err, ErrFileAbsent) != tc.absent {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestHandleErrorNilRequestAndRedactedDebugLogging(t *testing.T) {
	oldLogger := helpers.BaiduPanLog
	oldLevel := helpers.ConfiguredLogLevel()
	t.Cleanup(func() {
		helpers.BaiduPanLog = oldLogger
		helpers.SetGlobalLogLevel(oldLevel)
	})

	var buf bytes.Buffer
	helpers.BaiduPanLog = &helpers.QLogger{Logger: log.New(&buf, "", 0)}

	client := NewBaiDuPanClientWithToken("secret-access-token-123")

	// resp.Request == nil 时不能 panic，且 respData == nil (非 filemanager) 时应返回错误。
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	respNilReq := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`{"errno":0}`)),
		Request:    nil,
	}
	err := client.handleError(nil, respNilReq, nil)
	if err == nil || !strings.Contains(err.Error(), "响应数据为空") {
		t.Fatalf("respData==nil 时应返回错误，实际: %v", err)
	}
	if strings.Contains(buf.String(), "[DEBUG]") || strings.Contains(buf.String(), "百度 SDK 请求响应") {
		t.Fatalf("INFO 级别不应输出 SDK 响应详情: %s", buf.String())
	}

	// DEBUG 级别下应记录响应但脱敏 URL query/token。
	buf.Reset()
	helpers.SetGlobalLogLevel(helpers.LogLevelDebug)
	t.Setenv(helpers.UnsafeSensitiveLogEnv, "")
	reqURL, _ := url.Parse("https://pan.baidu.com/rest/2.0/xpan/file?method=list&access_token=secret-access-token-123&sign=sensitive-sign")
	respWithQuery := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`{"errno":0,"token":"secret-access-token-123"}`)),
		Request:    &http.Request{Method: http.MethodGet, URL: reqURL},
	}
	if err := client.handleError(nil, respWithQuery, struct{}{}); err != nil {
		t.Fatalf("handleError 不应失败: %v", err)
	}
	gotLog := buf.String()
	if !strings.Contains(gotLog, "[DEBUG]") || !strings.Contains(gotLog, "method=list") {
		t.Fatalf("DEBUG 级别应记录请求方法与脱敏端点: %s", gotLog)
	}
	if strings.Contains(gotLog, "secret-access-token-123") || strings.Contains(gotLog, "sensitive-sign") {
		t.Fatalf("日志不应泄露 access_token 或无关 query 参数: %s", gotLog)
	}
}

func TestHTTP200JSONErrorPropagation(t *testing.T) {
	ensureBaiduPanTestLoggers()
	oldBaseDelay := rateLimitRetryBaseDelay
	rateLimitRetryBaseDelay = time.Millisecond
	t.Cleanup(func() { rateLimitRetryBaseDelay = oldBaseDelay })

	t.Run("GetUserInfo", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"errno":-6,"errmsg":"invalid token"}`)
		}))
		defer server.Close()
		c := newTestBaiduClient(server.URL, "tok")

		_, err := c.GetUserInfo(t.Context())
		if _, ok := errors.AsType[*TokenInvalidError](err); !ok {
			t.Fatalf("GetUserInfo 应返回 TokenInvalidError，实际: %v", err)
		}
	})

	t.Run("GetQuota", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"errno":2,"errmsg":"param error"}`)
		}))
		defer server.Close()
		c := newTestBaiduClient(server.URL, "tok")

		_, err := c.GetQuota(t.Context())
		if err == nil || !strings.Contains(err.Error(), "param error") {
			t.Fatalf("GetQuota 应传播 HTTP 200 JSON 错误，实际: %v", err)
		}
	})

	for _, failStep := range []string{"precreate", "upload", "create"} {
		t.Run("Upload_"+failStep, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method := r.URL.Query().Get("method")
				w.Header().Set("Content-Type", "application/json")
				if method == failStep {
					_, _ = io.WriteString(w, `{"errno":31034,"errmsg":"hit rate limit"}`)
					return
				}
				switch method {
				case "precreate":
					_, _ = io.WriteString(w, `{"errno":0,"uploadid":"up-1","block_list":[0]}`)
				case "upload":
					_, _ = io.Copy(io.Discard, r.Body)
					_, _ = io.WriteString(w, `{"errno":0,"md5":"chunk-md5"}`)
				case "create":
					_, _ = io.WriteString(w, `{"errno":0,"fs_id":1}`)
				}
			}))
			defer server.Close()

			c := newTestBaiduClient(server.URL, "tok")
			localPath := filepath.Join(t.TempDir(), "test.mkv")
			if err := os.WriteFile(localPath, []byte("hello"), 0o600); err != nil {
				t.Fatal(err)
			}

			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("Upload 在 %s 返回 HTTP 200 JSON 错误时不应 panic: %v", failStep, r)
				}
			}()

			_, err := c.Upload(t.Context(), localPath, "/test.mkv")
			if err == nil || !strings.Contains(err.Error(), "hit rate limit") {
				t.Fatalf("%s 返回 HTTP 200 JSON 错误时应传播错误，实际: %v", failStep, err)
			}
		})
	}
}

func TestFileCreateResponseAndRequestSupportOver2GiBInt64(t *testing.T) {
	ensureBaiduPanTestLoggers()
	const largeSize int64 = 5 * 1024 * 1024 * 1024 // 5 GiB > math.MaxInt32

	var resp fileCreateResponse
	if err := json.Unmarshal([]byte(`{"errno":0,"fs_id":99,"size":5368709120}`), &resp); err != nil {
		t.Fatalf("解码 >2GiB fileCreateResponse 失败: %v", err)
	}
	if resp.Size == nil || *resp.Size != largeSize {
		t.Fatalf("fileCreateResponse.Size = %v，期望 %d", resp.Size, largeSize)
	}

	var gotPrecreateSize, gotCreateSize string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("method") {
		case "precreate":
			gotPrecreateSize = r.FormValue("size")
			_, _ = io.WriteString(w, `{"errno":0,"uploadid":"u1","block_list":[0]}`)
		case "create":
			gotCreateSize = r.FormValue("size")
			_, _ = io.WriteString(w, `{"errno":0,"fs_id":99,"size":5368709120}`)
		}
	}))
	defer server.Close()

	c := newTestBaiduClient(server.URL, "tok")
	if _, err := c.preCreateRequest(t.Context(), "/big.mkv", largeSize, `["abc"]`); err != nil {
		t.Fatalf("preCreateRequest 请求失败: %v", err)
	}
	createResp, err := c.createFileRequest(t.Context(), "/big.mkv", largeSize, "u1", `["abc"]`)
	if err != nil {
		t.Fatalf("createFileRequest 请求失败: %v", err)
	}
	if gotPrecreateSize != "5368709120" || gotCreateSize != "5368709120" {
		t.Fatalf("请求 size 编码溢出: precreate=%q create=%q", gotPrecreateSize, gotCreateSize)
	}
	if createResp.Size == nil || *createResp.Size != largeSize {
		t.Fatalf("createResp.Size = %v，期望 %d", createResp.Size, largeSize)
	}
}

func TestUploadRapidUploadShortCircuitReturnType2(t *testing.T) {
	ensureBaiduPanTestLoggers()
	const largeSize int64 = 5 * 1024 * 1024 * 1024
	var precreateCalls, uploadCalls, createCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("method") {
		case "precreate":
			precreateCalls.Add(1)
			_, _ = fmt.Fprintf(w, `{"errno":0,"path":"/rapid/movie.mkv","return_type":2,"info":{"fs_id":987654321,"path":"/rapid/movie.mkv","size":%d,"md5":"rapid-md5","mtime":1712345678}}`, largeSize)
		case "upload":
			uploadCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		case "create":
			createCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		default:
			t.Errorf("意外请求：%s", r.URL.RawQuery)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	c := newTestBaiduClient(server.URL, "rapid-token")
	localPath := filepath.Join(t.TempDir(), "movie.mkv")
	if err := os.WriteFile(localPath, []byte("rapid upload content"), 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := c.Upload(t.Context(), localPath, "/rapid/movie.mkv")
	if err != nil {
		t.Fatalf("return_type=2 秒传不应失败：%v", err)
	}
	if precreateCalls.Load() != 1 || uploadCalls.Load() != 0 || createCalls.Load() != 0 {
		t.Fatalf("秒传未短路：precreate=%d upload=%d create=%d", precreateCalls.Load(), uploadCalls.Load(), createCalls.Load())
	}
	if result == nil || result.FsId == nil || *result.FsId != 987654321 ||
		result.Md5 == nil || *result.Md5 != "rapid-md5" ||
		result.Mtime == nil || *result.Mtime != 1712345678 ||
		result.Path == nil || *result.Path != "/rapid/movie.mkv" ||
		result.Size == nil || *result.Size != largeSize {
		t.Fatalf("秒传返回结果异常：%+v", result)
	}
}

func TestUploadStreamingMultiChunkSectionReader(t *testing.T) {
	ensureBaiduPanTestLoggers()
	// 5 MiB 文件按 <= 4 GiB 档位切分为 4 MiB + 1 MiB 两片，验证 SectionReader 流式切片和精确 Content-Length。
	const (
		chunk0Size = 4 * 1024 * 1024
		chunk1Size = 1 * 1024 * 1024
		totalSize  = chunk0Size + chunk1Size
	)
	payload := make([]byte, totalSize)
	for i := range chunk0Size {
		payload[i] = byte(i%251 + 1)
	}
	for i := chunk0Size; i < totalSize; i++ {
		payload[i] = byte((i*7)%251 + 1)
	}
	localPath := filepath.Join(t.TempDir(), "stream.bin")
	if err := os.WriteFile(localPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	received := map[int][]byte{}
	receivedContentLengths := map[int]int64{}
	var gotPrecreateSize, gotCreateSize string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("method") {
		case "precreate":
			_ = r.ParseForm()
			gotPrecreateSize = r.FormValue("size")
			_, _ = io.WriteString(w, `{"errno":0,"uploadid":"stream-up-1","block_list":[0,1]}`)
		case "upload":
			partSeq, err := strconv.Atoi(r.URL.Query().Get("partseq"))
			if err != nil {
				t.Errorf("无效 partseq：%v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if r.ContentLength <= 0 {
				t.Errorf("分片 %d 缺少精确 Content-Length：%d", partSeq, r.ContentLength)
			}
			file, header, err := r.FormFile("file")
			if err != nil {
				t.Errorf("解析分片 %d multipart 失败：%v", partSeq, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			defer file.Close()
			defer r.MultipartForm.RemoveAll()
			if header.Filename != "stream.bin" {
				t.Errorf("分片 %d 文件名 = %q，期望 stream.bin", partSeq, header.Filename)
			}
			data, err := io.ReadAll(file)
			if err != nil {
				t.Errorf("读取分片 %d 失败：%v", partSeq, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			received[partSeq] = data
			receivedContentLengths[partSeq] = r.ContentLength
			mu.Unlock()
			_, _ = io.WriteString(w, `{"errno":0,"md5":"ok"}`)
		case "create":
			_ = r.ParseForm()
			gotCreateSize = r.FormValue("size")
			_, _ = fmt.Fprintf(w, `{"errno":0,"fs_id":555,"size":%d,"path":"/stream.bin"}`, totalSize)
		default:
			t.Errorf("意外请求：%s", r.URL.RawQuery)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	c := newTestBaiduClient(server.URL, "stream-token")
	res, err := c.Upload(t.Context(), localPath, "/stream.bin")
	if err != nil {
		t.Fatalf("流式分片上传失败：%v", err)
	}
	if res == nil || res.FsId == nil || *res.FsId != 555 || res.Size == nil || *res.Size != totalSize {
		t.Fatalf("上传结果异常：%+v", res)
	}
	if gotPrecreateSize != strconv.Itoa(totalSize) || gotCreateSize != strconv.Itoa(totalSize) {
		t.Fatalf("precreate/create size 异常：%s / %s", gotPrecreateSize, gotCreateSize)
	}
	if !bytes.Equal(received[0], payload[:chunk0Size]) {
		t.Fatalf("分片 0 内容不匹配：got %d bytes", len(received[0]))
	}
	if !bytes.Equal(received[1], payload[chunk0Size:]) {
		t.Fatalf("分片 1 内容不匹配：got %d bytes", len(received[1]))
	}
	if receivedContentLengths[0] <= chunk0Size || receivedContentLengths[1] <= chunk1Size {
		t.Fatalf("分片 Content-Length 异常：%v", receivedContentLengths)
	}
}

func TestRateLimitBackoffRetryOn429And31034And20012(t *testing.T) {
	ensureBaiduPanTestLoggers()

	t.Run("read_429_retry_after_and_31034_20012", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			oldBaseDelay := rateLimitRetryBaseDelay
			rateLimitRetryBaseDelay = 200 * time.Millisecond
			t.Cleanup(func() { rateLimitRetryBaseDelay = oldBaseDelay })

			var calls atomic.Int32
			c := NewBaiDuPanClientWithToken("tok")
			c.SetAPIRateLimit(0)
			c.SetTransport(preloadTransportFunc(func(r *http.Request) (*http.Response, error) {
				n := calls.Add(1)
				header := http.Header{"Content-Type": {"application/json"}}
				switch n {
				case 1:
					header.Set("Retry-After", "2")
					return &http.Response{StatusCode: http.StatusTooManyRequests, Header: header, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
				case 2:
					return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(`{"errno":31034,"errmsg":"hit rate limit"}`)), Request: r}, nil
				case 3:
					return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(`{"errno":20012,"errmsg":"quota limit"}`)), Request: r}, nil
				default:
					return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(`{"errno":0,"uk":42,"baidu_name":"ok"}`)), Request: r}, nil
				}
			}))

			start := time.Now()
			info, err := c.GetUserInfo(t.Context())
			elapsed := time.Since(start)
			if err != nil || info == nil || info.Uk == nil || *info.Uk != 42 {
				t.Fatalf("频控退避重试后应成功：info=%+v err=%v", info, err)
			}
			if calls.Load() != 4 {
				t.Fatalf("请求次数 = %d，期望 4", calls.Load())
			}
			// 第 1 次 429 Retry-After=2s，第 2 次 31034=400ms，第 3 次 20012=800ms -> 共 >= 3.2s
			if elapsed < 3*time.Second {
				t.Fatalf("未遵守 Retry-After / 指数退避等待：elapsed=%v", elapsed)
			}
		})
	})

	t.Run("upload_chunk_retries_on_31034_replaying_section", func(t *testing.T) {
		oldBaseDelay := rateLimitRetryBaseDelay
		rateLimitRetryBaseDelay = time.Millisecond
		t.Cleanup(func() { rateLimitRetryBaseDelay = oldBaseDelay })

		var uploadCalls atomic.Int32
		const wantBody = "replayable-chunk-payload"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("method") {
			case "precreate":
				_, _ = io.WriteString(w, `{"errno":0,"uploadid":"up-retry","block_list":[0]}`)
			case "upload":
				file, _, err := r.FormFile("file")
				if err != nil {
					t.Errorf("解析分片失败：%v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				data, _ := io.ReadAll(file)
				_ = file.Close()
				_ = r.MultipartForm.RemoveAll()
				if string(data) != wantBody {
					t.Errorf("重发分片内容不完整：%q", string(data))
				}
				if uploadCalls.Add(1) == 1 {
					_, _ = io.WriteString(w, `{"error_code":31034,"error_msg":"hit rate limit"}`)
					return
				}
				_, _ = io.WriteString(w, `{"errno":0,"md5":"ok"}`)
			case "create":
				_, _ = io.WriteString(w, `{"errno":0,"fs_id":777}`)
			}
		}))
		defer server.Close()

		c := newTestBaiduClient(server.URL, "tok")
		localPath := filepath.Join(t.TempDir(), "chunk.txt")
		if err := os.WriteFile(localPath, []byte(wantBody), 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := c.Upload(t.Context(), localPath, "/chunk.txt")
		if err != nil || res == nil || res.FsId == nil || *res.FsId != 777 {
			t.Fatalf("分片 31034 重试后应成功：res=%+v err=%v", res, err)
		}
		if uploadCalls.Load() != 2 {
			t.Fatalf("分片上传次数 = %d，期望 2", uploadCalls.Load())
		}
	})

	t.Run("cancel_during_retry_after_wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := NewBaiDuPanClientWithToken("tok")
			c.SetAPIRateLimit(0)
			c.SetTransport(preloadTransportFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": {"30"}},
					Body:       io.NopCloser(strings.NewReader(`{}`)),
					Request:    r,
				}, nil
			}))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			errCh := make(chan error, 1)
			go func() {
				_, err := c.GetQuota(ctx)
				errCh <- err
			}()
			synctest.Wait()
			cancel()
			synctest.Wait()
			if err := <-errCh; !errors.Is(err, context.Canceled) {
				t.Fatalf("退避等待期间取消应返回 context.Canceled，实际：%v", err)
			}
		})
	})
}

func TestErrno111ReturnsTokenInvalidErrorWithoutRetry(t *testing.T) {
	ensureBaiduPanTestLoggers()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"errno":111,"errmsg":"Access token expired"}`)
	}))
	defer server.Close()

	c := newTestBaiduClient(server.URL, "expired-tok")
	_, err := c.GetFileList(t.Context(), "/media", 0, 1, 0, 100)
	tokenErr, ok := errors.AsType[*TokenInvalidError](err)
	if !ok || tokenErr.Errno != 111 {
		t.Fatalf("errno 111 应返回 TokenInvalidError{Errno:111}，实际：%v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("errno 111 不应重试，实际请求 %d 次", calls.Load())
	}
}

func TestSetHTTPProxyValidationAndAPIRateLimit(t *testing.T) {
	ensureBaiduPanTestLoggers()

	c := NewBaiDuPanClientWithToken("tok")
	if err := c.SetHTTPProxy("ftp://invalid-proxy:21"); err == nil {
		t.Fatal("无效代理协议应返回错误且不得回退直连")
	}
	if err := c.SetHTTPProxy("http://127.0.0.1:8080"); err != nil {
		t.Fatalf("有效 HTTP 代理不应报错：%v", err)
	}
	if err := c.SetHTTPProxy(""); err != nil {
		t.Fatalf("清空代理恢复直连不应报错：%v", err)
	}

	synctest.Test(t, func(t *testing.T) {
		limited := NewBaiDuPanClientWithToken("tok")
		limited.SetAPIRateLimit(2) // QPS=2, burst=5
		limited.SetTransport(preloadTransportFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"errno":0,"total":100}`)),
				Request:    r,
			}, nil
		}))
		start := time.Now()
		for range 7 {
			if _, err := limited.GetQuota(t.Context()); err != nil {
				t.Fatalf("限流请求失败：%v", err)
			}
		}
		// 前 5 次消耗突发令牌，后 2 次以 2 QPS 需等待 1s。
		if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
			t.Fatalf("SetAPIRateLimit 未生效：7 次请求仅耗时 %v", elapsed)
		}
	})
}

func TestNon2xxEndToEndClassificationAndSafeLogging(t *testing.T) {
	ensureBaiduPanTestLoggers()

	t.Run("HTTP_401_error_code_111_returns_TokenInvalidError_without_retry", func(t *testing.T) {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error_code":111,"error_msg":"Access token expired"}`)
		}))
		defer server.Close()

		c := newTestBaiduClient(server.URL, "expired-tok")
		defer c.Close()

		_, err := c.GetUserInfo(t.Context())
		tokenErr, ok := errors.AsType[*TokenInvalidError](err)
		if !ok || tokenErr.Errno != 111 {
			t.Fatalf("期望 *TokenInvalidError{Errno:111}，实际：%T (%v)", err, err)
		}
		if calls.Load() != 1 {
			t.Fatalf("凭据失效不应重试，实际请求 %d 次", calls.Load())
		}
	})

	t.Run("HTTP_403_error_code_31034_retries_and_recovers", func(t *testing.T) {
		oldBaseDelay := rateLimitRetryBaseDelay
		rateLimitRetryBaseDelay = time.Millisecond
		t.Cleanup(func() { rateLimitRetryBaseDelay = oldBaseDelay })

		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"error_code":31034}`)
				return
			}
			_, _ = io.WriteString(w, `{"errno":0,"uk":88,"baidu_name":"ok"}`)
		}))
		defer server.Close()

		c := newTestBaiduClient(server.URL, "tok")
		defer c.Close()

		info, err := c.GetUserInfo(t.Context())
		if err != nil || info == nil || info.Uk == nil || *info.Uk != 88 {
			t.Fatalf("403+31034 重试后应成功：info=%+v err=%v", info, err)
		}
		if calls.Load() != 2 {
			t.Fatalf("期望重试后共 2 次请求，实际 %d 次", calls.Load())
		}
	})

	t.Run("HTTP_502_returns_UpstreamError_and_GetFileList_logs_safely", func(t *testing.T) {
		const secretToken = "baidupan-list-secret-token"
		var buf bytes.Buffer
		oldAppLogger := helpers.AppLogger
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(&buf, "", 0)}
		t.Cleanup(func() { helpers.AppLogger = oldAppLogger })

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `<html>502 Bad Gateway</html>`)
		}))
		defer server.Close()

		c := newTestBaiduClient(server.URL, secretToken)
		defer c.Close()

		_, err := c.GetFileList(t.Context(), "/media", 0, 1, 0, 100)
		upErr, ok := errors.AsType[cloudkit.UpstreamError](err)
		if !ok || upErr.HTTPStatusCode() != http.StatusBadGateway {
			t.Fatalf("期望实现 cloudkit.UpstreamError(502)，实际：%T (%v)", err, err)
		}
		if strings.Contains(buf.String(), secretToken) {
			t.Fatalf("目录失败日志泄露了访问凭据：%s", buf.String())
		}
	})

	t.Run("GetFileList_SafeLogError_redacts_echoed_token", func(t *testing.T) {
		const secretToken = "baidupan-echoed-secret-token"
		var buf bytes.Buffer
		oldAppLogger := helpers.AppLogger
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(&buf, "", 0)}
		t.Cleanup(func() { helpers.AppLogger = oldAppLogger })

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error_code":2,"error_msg":"rejected token `+secretToken+`"}`)
		}))
		defer server.Close()

		c := newTestBaiduClient(server.URL, secretToken)
		defer c.Close()

		_, err := c.GetFileList(t.Context(), "/media", 0, 1, 0, 100)
		if err == nil {
			t.Fatal("期望返回错误")
		}
		if strings.Contains(buf.String(), secretToken) {
			t.Fatalf("GetFileList 日志泄露了访问凭据：%s", buf.String())
		}
	})
}

func TestSetHTTPProxyClosesIdleConnectionsOnOldTransport(t *testing.T) {
	ensureBaiduPanTestLoggers()

	directIdle := make(chan struct{}, 4)
	directClosed := make(chan struct{}, 4)
	directServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"errno":0,"total":1024}`)
	}))
	directServer.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateIdle:
			select {
			case directIdle <- struct{}{}:
			default:
			}
		case http.StateClosed:
			select {
			case directClosed <- struct{}{}:
			default:
			}
		}
	}
	directServer.Start()
	defer directServer.Close()

	proxyIdle := make(chan struct{}, 4)
	proxyClosed := make(chan struct{}, 4)
	proxyServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"errno":0,"total":2048}`)
	}))
	proxyServer.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateIdle:
			select {
			case proxyIdle <- struct{}{}:
			default:
			}
		case http.StateClosed:
			select {
			case proxyClosed <- struct{}{}:
			default:
			}
		}
	}
	proxyServer.Start()
	defer proxyServer.Close()

	c := newTestBaiduClient(directServer.URL, "tok")
	defer c.Close()

	if _, err := c.GetQuota(t.Context()); err != nil {
		t.Fatalf("直连请求失败：%v", err)
	}
	select {
	case <-directIdle:
	case <-time.After(time.Second):
		t.Fatal("直连连接未进入空闲池")
	}

	if err := c.SetHTTPProxy("://invalid-proxy"); err == nil {
		t.Fatal("无效代理应返回错误")
	}
	select {
	case <-directClosed:
		t.Fatal("无效代理错误不应关闭原空闲连接")
	case <-time.After(30 * time.Millisecond):
	}

	if err := c.SetHTTPProxy(proxyServer.URL); err != nil {
		t.Fatalf("切换至有效代理失败：%v", err)
	}
	select {
	case <-directClosed:
	case <-time.After(time.Second):
		t.Fatal("SetHTTPProxy 切换代理后未关闭旧直连空闲连接")
	}

	c.SetBaseURLs("http://pan.invalid", "http://pcs.invalid")
	if _, err := c.GetQuota(t.Context()); err != nil {
		t.Fatalf("经代理请求失败：%v", err)
	}
	select {
	case <-proxyIdle:
	case <-time.After(time.Second):
		t.Fatal("代理连接未进入空闲池")
	}

	if err := c.SetHTTPProxy(""); err != nil {
		t.Fatalf("清空代理失败：%v", err)
	}
	select {
	case <-proxyClosed:
	case <-time.After(time.Second):
		t.Fatal("SetHTTPProxy 清空代理后未关闭旧代理空闲连接")
	}
}

func TestGlobalAPIRateLimitDefaultClampingAndConcurrency(t *testing.T) {
	ensureBaiduPanTestLoggers()
	resetBaiduClientCache(t)
	prevQPS := CurrentAPIRateLimit()
	t.Cleanup(func() {
		SetAPIRateLimit(prevQPS)
	})

	if defaultAPIRateLimitQPS != 3 {
		t.Fatalf("defaultAPIRateLimitQPS = %d, want 3", defaultAPIRateLimitQPS)
	}
	if got := CurrentAPIRateLimit(); got != 3 {
		t.Fatalf("CurrentAPIRateLimit() = %d, want 3", got)
	}

	c := NewBaiDuPanClient(301, "tok")
	c.mu.RLock()
	initialLimiter := c.limiter
	c.mu.RUnlock()
	if initialLimiter == nil || initialLimiter.Limit() != 3 {
		t.Fatalf("新建客户端默认限流 = %v, want 3 QPS", initialLimiter)
	}

	SetAPIRateLimit(7)
	if got := CurrentAPIRateLimit(); got != 7 {
		t.Fatalf("SetAPIRateLimit(7) 后 CurrentAPIRateLimit() = %d, want 7", got)
	}
	c.mu.RLock()
	updatedLimiter := c.limiter
	c.mu.RUnlock()
	if updatedLimiter == nil || updatedLimiter.Limit() != 7 {
		t.Fatalf("已缓存客户端未热更新至 7 QPS：%v", updatedLimiter)
	}

	for _, invalid := range []int{0, -1, -100} {
		SetAPIRateLimit(invalid)
		if got := CurrentAPIRateLimit(); got != 3 {
			t.Fatalf("SetAPIRateLimit(%d) 应钳位至默认值 3，实际 %d", invalid, got)
		}
		c.mu.RLock()
		clampedLimiter := c.limiter
		c.mu.RUnlock()
		if clampedLimiter == nil || clampedLimiter.Limit() != 3 {
			t.Fatalf("SetAPIRateLimit(%d) 后缓存客户端限流应为 3 QPS，实际 %v", invalid, clampedLimiter)
		}
	}

	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for j := range 25 {
				SetAPIRateLimit((i+j)%5 - 1)
			}
		})
	}
	for i := range 4 {
		wg.Go(func() {
			client := GetCachedClient(uint(400+i), "tok")
			for range 25 {
				_ = CurrentAPIRateLimit()
				client.mu.RLock()
				_ = client.limiter
				client.mu.RUnlock()
			}
		})
	}
	wg.Wait()
}

func TestMoveCrossDirectorySameNameAndSameDirNoOp(t *testing.T) {
	ensureBaiduPanTestLoggers()

	type capturedMove struct {
		method string
		opera  string
		items  []MoveOrCopyItem
	}
	var (
		mu       sync.Mutex
		requests []capturedMove
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		var items []MoveOrCopyItem
		_ = json.Unmarshal([]byte(r.FormValue("filelist")), &items)
		mu.Lock()
		requests = append(requests, capturedMove{
			method: r.URL.Query().Get("method"),
			opera:  r.URL.Query().Get("opera"),
			items:  items,
		})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"errno":0,"info":[{"errno":0}]}`)
	}))
	defer server.Close()

	client := newTestBaiduClient(server.URL, "test-token")
	defer client.Close()

	t.Run("同名跨目录必须发起move请求", func(t *testing.T) {
		mu.Lock()
		requests = nil
		mu.Unlock()

		if err := client.Move(t.Context(), "/dest/movie.mkv", "/src", "movie.mkv"); err != nil {
			t.Fatalf("跨目录同名移动不应失败：%v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(requests) != 1 {
			t.Fatalf("请求次数 = %d，期望 1", len(requests))
		}
		req := requests[0]
		if req.method != "filemanager" || req.opera != "move" {
			t.Fatalf("请求参数异常：method=%q opera=%q", req.method, req.opera)
		}
		if len(req.items) != 1 || req.items[0] != (MoveOrCopyItem{
			Path:    "/dest/movie.mkv",
			Dest:    "/src",
			NewName: "movie.mkv",
		}) {
			t.Fatalf("move filelist 异常：%+v", req.items)
		}
	})

	t.Run("无前导斜杠与反斜杠路径规范化后跨目录移动", func(t *testing.T) {
		mu.Lock()
		requests = nil
		mu.Unlock()

		if err := client.Move(t.Context(), `dest\sub\movie.mkv`, `src\sub`, "movie.mkv"); err != nil {
			t.Fatalf("反斜杠路径移动失败：%v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(requests) != 1 || len(requests[0].items) != 1 || requests[0].items[0] != (MoveOrCopyItem{
			Path:    "/dest/sub/movie.mkv",
			Dest:    "/src/sub",
			NewName: "movie.mkv",
		}) {
			t.Fatalf("规范化后 move filelist 异常：%+v", requests)
		}
	})

	t.Run("同目录同名短路无HTTP请求", func(t *testing.T) {
		mu.Lock()
		requests = nil
		mu.Unlock()

		for _, tc := range []struct {
			src, dest, name string
		}{
			{"/src/movie.mkv", "/src", "movie.mkv"},
			{"/src/movie.mkv", "/src/", "movie.mkv"},
			{`src\movie.mkv`, "/src", "movie.mkv"},
		} {
			if err := client.Move(t.Context(), tc.src, tc.dest, tc.name); err != nil {
				t.Fatalf("同目录同名移动 (%q -> %q/%q) 不应报错：%v", tc.src, tc.dest, tc.name, err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if len(requests) != 0 {
			t.Fatalf("同目录同名应为 no-op，不应发送 HTTP 请求，实际 %d 次：%+v", len(requests), requests)
		}
	})

	t.Run("同目录改名必须发起move请求", func(t *testing.T) {
		mu.Lock()
		requests = nil
		mu.Unlock()

		if err := client.Move(t.Context(), "/src/movie.mkv", "/src", "renamed.mkv"); err != nil {
			t.Fatalf("同目录改名移动失败：%v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(requests) != 1 || len(requests[0].items) != 1 || requests[0].items[0] != (MoveOrCopyItem{
			Path:    "/src/movie.mkv",
			Dest:    "/src",
			NewName: "renamed.mkv",
		}) {
			t.Fatalf("同目录改名 filelist 异常：%+v", requests)
		}
	})
}

func TestBaiduPanOverflowGuardsAndPostY2038Mtime(t *testing.T) {
	ensureBaiduPanTestLoggers()

	gotMaxSize, err := SafeFileSize(math.MaxInt64)
	if err != nil || gotMaxSize != math.MaxInt64 {
		t.Fatalf("SafeFileSize(MaxInt64) = (%d, %v)，期望 (%d, nil)", gotMaxSize, err, int64(math.MaxInt64))
	}
	if _, err := SafeFileSize(uint64(math.MaxInt64) + 1); err == nil {
		t.Fatal("SafeFileSize(MaxInt64+1) 必须返回错误，禁止静默溢出")
	}

	if gotZero, err := SafeUnixSecondsToMilli(0); err != nil || gotZero != 0 {
		t.Fatalf("SafeUnixSecondsToMilli(0) = (%d, %v)，期望 (0, nil)", gotZero, err)
	}
	const maxSafeSec = uint64(math.MaxInt64 / 1000)
	gotMaxMilli, err := SafeUnixSecondsToMilli(maxSafeSec)
	if err != nil || gotMaxMilli != int64(maxSafeSec)*1000 {
		t.Fatalf("SafeUnixSecondsToMilli(%d) = (%d, %v)，期望 (%d, nil)", maxSafeSec, gotMaxMilli, err, int64(maxSafeSec)*1000)
	}
	if _, err := SafeUnixSecondsToMilli(maxSafeSec + 1); err == nil {
		t.Fatal("SafeUnixSecondsToMilli(MaxInt64/1000+1) 必须返回错误，禁止静默溢出")
	}

	const postY2038Mtime int64 = 4_102_444_800 // 2100-01-01T00:00:00Z (> math.MaxInt32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("method") != "precreate" {
			t.Errorf("意外请求：%s", r.URL.RawQuery)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprintf(w, `{"errno":0,"path":"/future/movie.mkv","return_type":2,"info":{"fs_id":12345,"path":"/future/movie.mkv","size":20,"md5":"future-md5","mtime":%d}}`, postY2038Mtime)
	}))
	defer server.Close()

	c := newTestBaiduClient(server.URL, "future-token")
	localPath := filepath.Join(t.TempDir(), "movie.mkv")
	if err := os.WriteFile(localPath, []byte("post y2038 upload test"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := c.Upload(t.Context(), localPath, "/future/movie.mkv")
	if err != nil {
		t.Fatalf("Upload 超 Y2038 mtime 不应失败：%v", err)
	}
	if result == nil || result.Mtime == nil || *result.Mtime != postY2038Mtime {
		t.Fatalf("UploadResult.Mtime = %+v，期望 *int64(%d)", result, postY2038Mtime)
	}
}

func TestDirectTransportIgnoresEnvProxy(t *testing.T) {
	ensureBaiduPanTestLoggers()

	tr := newDirectPooledTransport()
	if tr.Proxy != nil {
		t.Fatal("default direct transport must explicitly set Proxy to nil")
	}

	var envProxyHits atomic.Int32
	envProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		envProxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(envProxy.Close)

	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"errno":0,"total":100}`)
	}))
	t.Cleanup(target.Close)

	t.Setenv("HTTP_PROXY", envProxy.URL)
	t.Setenv("HTTPS_PROXY", envProxy.URL)
	t.Setenv("NO_PROXY", "")

	c := NewBaiDuPanClientWithToken("tok")
	defer c.Close()
	c.SetAPIRateLimit(0)
	c.SetBaseURLs(target.URL, target.URL)

	if _, err := c.GetQuota(t.Context()); err != nil {
		t.Fatalf("direct request should ignore env proxy, got err: %v", err)
	}
	if targetHits.Load() != 1 || envProxyHits.Load() != 0 {
		t.Fatalf("targetHits=%d envProxyHits=%d, want 1 and 0", targetHits.Load(), envProxyHits.Load())
	}
}

type baiduIdleCloseTracker struct {
	closed atomic.Int32
}

func (tr *baiduIdleCloseTracker) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected round trip")
}

func (tr *baiduIdleCloseTracker) CloseIdleConnections() {
	tr.closed.Add(1)
}

func TestEvictClientRemovesCachedInstanceAndClosesIdleConnections(t *testing.T) {
	const accountID uint = 987652
	t.Cleanup(func() { EvictClient(accountID) })

	first := NewBaiDuPanClient(accountID, "tok-1")
	tracker := &baiduIdleCloseTracker{}
	first.SetTransport(tracker)

	EvictClient(accountID)
	if tracker.closed.Load() != 1 {
		t.Fatalf("EvictClient 应关闭空闲连接，实际调用次数 = %d", tracker.closed.Load())
	}
	if _, ok := cachedClients.Get(accountID); ok {
		t.Fatal("EvictClient 后缓存中不应仍存在该账号客户端")
	}

	second := GetCachedClient(accountID, "tok-2")
	if second == first {
		t.Fatal("EvictClient 后再次获取应创建新客户端实例")
	}
}

func TestRenameAndCopyUsePosixPathsAndFixEmptyNewNameError(t *testing.T) {
	ensureBaiduPanTestLoggers()

	c := NewBaiDuPanClientWithToken("tok")
	defer c.Close()
	if err := c.Rename(t.Context(), "/media/old.mkv", ""); err == nil || !strings.Contains(err.Error(), "新文件名不能为空") {
		t.Fatalf("Rename 空 newName 错误 = %v，期望包含 新文件名不能为空", err)
	}

	var seenOps []string
	var seenFileLists []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm failed: %v", err)
		}
		seenOps = append(seenOps, r.URL.Query().Get("opera"))
		seenFileLists = append(seenFileLists, r.Form.Get("filelist"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"errno":0}`)
	}))
	defer server.Close()

	c = newTestBaiduClient(server.URL, "tok")
	if err := c.Rename(t.Context(), "media/sub/movie.mkv", "renamed.mkv"); err != nil {
		t.Fatalf("Rename failed: %v", err)
	}
	if err := c.Copy(t.Context(), "media/sub/movie.mkv", "dest/dir/"); err != nil {
		t.Fatalf("Copy failed: %v", err)
	}
	if len(seenOps) != 2 || seenOps[0] != "rename" || seenOps[1] != "copy" {
		t.Fatalf("seenOps = %v", seenOps)
	}
	var renameItems []ReNameItem
	if err := json.Unmarshal([]byte(seenFileLists[0]), &renameItems); err != nil {
		t.Fatalf("unmarshal rename filelist failed: %v", err)
	}
	if len(renameItems) != 1 || renameItems[0].Path != "/media/sub/movie.mkv" || renameItems[0].NewName != "renamed.mkv" {
		t.Fatalf("renameItems = %+v", renameItems)
	}
	var copyItems []MoveOrCopyItem
	if err := json.Unmarshal([]byte(seenFileLists[1]), &copyItems); err != nil {
		t.Fatalf("unmarshal copy filelist failed: %v", err)
	}
	if len(copyItems) != 1 || copyItems[0].Path != "/media/sub/movie.mkv" || copyItems[0].Dest != "/dest/dir" || copyItems[0].NewName != "movie.mkv" {
		t.Fatalf("copyItems = %+v", copyItems)
	}
}

func TestGetAllFilesGuardsNilResponseAndNilList(t *testing.T) {
	ensureBaiduPanTestLoggers()

	for _, tc := range []struct {
		name    string
		body    string
		wantErr bool
	}{
		{name: "null_json", body: `null`, wantErr: true},
		{name: "missing_list_normalized_to_empty", body: `{"errno":0,"has_more":0}`, wantErr: false},
		{name: "null_list_normalized_to_empty", body: `{"errno":0,"has_more":0,"list":null}`, wantErr: false},
		{name: "empty_list_ok", body: `{"errno":0,"has_more":0,"list":[]}`, wantErr: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()

			c := newTestBaiduClient(server.URL, "tok")
			resp, err := c.GetAllFiles(t.Context(), "/media", 0, 100, 0)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("GetAllFiles(%s) 应返回错误，实际 resp=%+v", tc.body, resp)
				}
				return
			}
			if err != nil || resp == nil || resp.List == nil || len(resp.List) != 0 {
				t.Fatalf("GetAllFiles(%s) 应返回非 nil 空数组：resp=%+v err=%v", tc.body, resp, err)
			}
		})
	}
}

func TestFileManagerRejectsRootAndBlankSourcePathsWithoutHTTP(t *testing.T) {
	ensureBaiduPanTestLoggers()

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"errno":0,"info":[{"errno":0}]}`)
	}))
	t.Cleanup(server.Close)

	client := newTestBaiduClient(server.URL, "test-token")

	invalidPaths := []struct {
		name string
		path string
	}{
		{name: "empty", path: ""},
		{name: "spaces_only", path: "   "},
		{name: "root_slash", path: "/"},
		{name: "double_slash", path: "//"},
		{name: "dot", path: "."},
		{name: "dotdot", path: ".."},
		{name: "slash_dot", path: "/."},
		{name: "traversal_to_root", path: "/a/.."},
		{name: "nested_dotdot", path: "/a/../b"},
		{name: "nested_dot", path: "/a/./b"},
		{name: "backslash_root", path: `\`},
		{name: "backslash_traversal_to_root", path: `\a\..`},
		{name: "backslash_nested_dotdot", path: `\a\..\b`},
	}

	for _, tc := range invalidPaths {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if err := client.Del(t.Context(), []string{tc.path}); err == nil {
				t.Fatalf("Del(%q) = nil, want error", tc.path)
			}
			if err := client.Rename(t.Context(), tc.path, "new.mkv"); err == nil {
				t.Fatalf("Rename(%q) = nil, want error", tc.path)
			}
			if err := client.RenameBatch(t.Context(), []ReNameItem{{Path: tc.path, NewName: "new.mkv"}}); err == nil {
				t.Fatalf("RenameBatch(%q) = nil, want error", tc.path)
			}
			if err := client.Move(t.Context(), tc.path, "/dest", "new.mkv"); err == nil {
				t.Fatalf("Move(%q) = nil, want error", tc.path)
			}
			if err := client.MoveBatch(t.Context(), []MoveOrCopyItem{{Path: tc.path, Dest: "/dest", NewName: "new.mkv"}}); err == nil {
				t.Fatalf("MoveBatch(%q) = nil, want error", tc.path)
			}
			if err := client.Copy(t.Context(), tc.path, "/dest"); err == nil {
				t.Fatalf("Copy(%q) = nil, want error", tc.path)
			}
			if err := client.CopyBatch(t.Context(), []MoveOrCopyItem{{Path: tc.path, Dest: "/dest", NewName: "new.mkv"}}); err == nil {
				t.Fatalf("CopyBatch(%q) = nil, want error", tc.path)
			}
		})
	}

	invalidNewNames := []struct {
		name    string
		newName string
	}{
		{name: "empty", newName: ""},
		{name: "dot", newName: "."},
		{name: "dotdot", newName: ".."},
		{name: "slash", newName: "a/b"},
		{name: "backslash", newName: `a\b`},
		{name: "traversal", newName: "../escape"},
	}
	for _, tc := range invalidNewNames {
		t.Run("reject_newname_"+tc.name, func(t *testing.T) {
			if err := client.Rename(t.Context(), "/dir/a.mkv", tc.newName); err == nil {
				t.Fatalf("Rename(newName=%q) = nil, want error", tc.newName)
			}
			if err := client.RenameBatch(t.Context(), []ReNameItem{{Path: "/dir/a.mkv", NewName: tc.newName}}); err == nil {
				t.Fatalf("RenameBatch(newName=%q) = nil, want error", tc.newName)
			}
			if err := client.Move(t.Context(), "/dir/a.mkv", "/dest", tc.newName); err == nil {
				t.Fatalf("Move(newName=%q) = nil, want error", tc.newName)
			}
			if err := client.MoveBatch(t.Context(), []MoveOrCopyItem{{Path: "/dir/a.mkv", Dest: "/dest", NewName: tc.newName}}); err == nil {
				t.Fatalf("MoveBatch(newName=%q) = nil, want error", tc.newName)
			}
			if err := client.CopyBatch(t.Context(), []MoveOrCopyItem{{Path: "/dir/a.mkv", Dest: "/dest", NewName: tc.newName}}); err == nil {
				t.Fatalf("CopyBatch(newName=%q) = nil, want error", tc.newName)
			}
		})
	}

	for _, badDest := range []string{"", "   ", "/dest/../escape", "/dest/./sub", `dest\..\escape`} {
		t.Run("reject_dest_"+badDest, func(t *testing.T) {
			if err := client.Move(t.Context(), "/dir/a.mkv", badDest, "a.mkv"); err == nil {
				t.Fatalf("Move(dest=%q) = nil, want error", badDest)
			}
			if err := client.MoveBatch(t.Context(), []MoveOrCopyItem{{Path: "/dir/a.mkv", Dest: badDest, NewName: "a.mkv"}}); err == nil {
				t.Fatalf("MoveBatch(dest=%q) = nil, want error", badDest)
			}
			if err := client.Copy(t.Context(), "/dir/a.mkv", badDest); err == nil {
				t.Fatalf("Copy(dest=%q) = nil, want error", badDest)
			}
			if err := client.CopyBatch(t.Context(), []MoveOrCopyItem{{Path: "/dir/a.mkv", Dest: badDest, NewName: "a.mkv"}}); err == nil {
				t.Fatalf("CopyBatch(dest=%q) = nil, want error", badDest)
			}
		})
	}

	if err := client.Del(t.Context(), nil); err == nil {
		t.Fatal("Del(nil) = nil, want error")
	}

	if got := calls.Load(); got != 0 {
		t.Fatalf("invalid source paths triggered %d upstream HTTP requests, want 0", got)
	}

	t.Run("allow_root_dest_and_literal_space_entry", func(t *testing.T) {
		if err := client.Move(t.Context(), "/dir/a.mkv", "/", "a.mkv"); err != nil {
			t.Fatalf("Move into root failed: %v", err)
		}
		if err := client.MoveBatch(t.Context(), []MoveOrCopyItem{{Path: "/dir/a.mkv", Dest: "/", NewName: " "}}); err != nil {
			t.Fatalf("MoveBatch literal space newName into root failed: %v", err)
		}
		if err := client.Copy(t.Context(), "/dir/a.mkv", "/"); err != nil {
			t.Fatalf("Copy into root failed: %v", err)
		}
		if err := client.CopyBatch(t.Context(), []MoveOrCopyItem{{Path: "/dir/Good, Bad.mkv", Dest: "/", NewName: "Good, Bad.mkv"}}); err != nil {
			t.Fatalf("CopyBatch comma filename into root failed: %v", err)
		}
		if err := client.Rename(t.Context(), "/ ", "a.mkv"); err != nil {
			t.Fatalf("Rename literal space entry failed: %v", err)
		}
		if err := client.RenameBatch(t.Context(), []ReNameItem{{Path: "/dir/a.mkv", NewName: " "}}); err != nil {
			t.Fatalf("RenameBatch literal space newName failed: %v", err)
		}
		if err := client.Del(t.Context(), []string{"/ "}); err != nil {
			t.Fatalf("Del literal space entry failed: %v", err)
		}
	})
}

func TestUploadNormalizesBackslashRemotePathAndRejectsInvalid(t *testing.T) {
	ensureBaiduPanTestLoggers()

	localPath := filepath.Join(t.TempDir(), "movie.nfo")
	if err := os.WriteFile(localPath, []byte("<movie><title>Avatar</title></movie>"), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		mu             sync.Mutex
		precreatePath  string
		uploadPartPath string
		createPath     string
		httpCalls      atomic.Int32
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("method") {
		case "precreate":
			_ = r.ParseForm()
			mu.Lock()
			precreatePath = r.FormValue("path")
			mu.Unlock()
			_, _ = io.WriteString(w, `{"errno":0,"uploadid":"up-norm-1","block_list":[0]}`)
		case "upload":
			_, _ = io.Copy(io.Discard, r.Body)
			mu.Lock()
			uploadPartPath = r.URL.Query().Get("path")
			mu.Unlock()
			_, _ = io.WriteString(w, `{"errno":0,"md5":"chunk-ok"}`)
		case "create":
			_ = r.ParseForm()
			mu.Lock()
			createPath = r.FormValue("path")
			mu.Unlock()
			_, _ = io.WriteString(w, `{"errno":0,"fs_id":1001,"path":"/movies/Avatar (2009)/movie.nfo","size":37}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	c := newTestBaiduClient(server.URL, "tok")
	t.Cleanup(func() { _ = c.Close() })

	const wantPath = "/movies/Avatar (2009)/movie.nfo"
	res, err := c.Upload(t.Context(), localPath, `\movies\Avatar (2009)\movie.nfo`)
	if err != nil {
		t.Fatalf("Upload with backslash remote path failed: %v", err)
	}
	if res == nil || res.FsId == nil || *res.FsId != 1001 {
		t.Fatalf("unexpected upload result: %+v", res)
	}
	mu.Lock()
	gotPre, gotPart, gotCreate := precreatePath, uploadPartPath, createPath
	mu.Unlock()
	if gotPre != wantPath || gotPart != wantPath || gotCreate != wantPath {
		t.Fatalf("Upload did not normalize remotePath across all steps: precreate=%q upload=%q create=%q want=%q", gotPre, gotPart, gotCreate, wantPath)
	}

	callsBeforeInvalid := httpCalls.Load()
	for _, invalidPath := range []string{"", "   ", "/", `\`, `\\`, "/movies/../etc/passwd", `\movies\.\movie.nfo`} {
		if _, err := c.Upload(t.Context(), localPath, invalidPath); err == nil {
			t.Fatalf("Upload(remotePath=%q) = nil, want validation error", invalidPath)
		}
	}
	if httpCalls.Load() != callsBeforeInvalid {
		t.Fatalf("invalid remote paths should fail before HTTP requests: got %d extra calls", httpCalls.Load()-callsBeforeInvalid)
	}
}

func TestFileManagerMoveAndRenameUseOndupFail(t *testing.T) {
	ensureBaiduPanTestLoggers()

	var (
		mu       sync.Mutex
		gotCalls []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = r.ParseForm()
		mu.Lock()
		gotCalls = append(gotCalls, r.URL.Query().Get("opera")+":"+r.FormValue("ondup"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"errno":0,"info":[{"errno":0}]}`)
	}))
	defer server.Close()

	c := newTestBaiduClient(server.URL, "tok")
	t.Cleanup(func() { _ = c.Close() })

	if err := c.Rename(t.Context(), "/dir/old.mkv", "new.mkv"); err != nil {
		t.Fatalf("Rename failed: %v", err)
	}
	if err := c.RenameBatch(t.Context(), []ReNameItem{{Path: "/dir/old.mkv", NewName: "new.mkv"}}); err != nil {
		t.Fatalf("RenameBatch failed: %v", err)
	}
	if err := c.Move(t.Context(), "/dir/old.mkv", "/dest", "new.mkv"); err != nil {
		t.Fatalf("Move failed: %v", err)
	}
	if err := c.MoveBatch(t.Context(), []MoveOrCopyItem{{Path: "/dir/old.mkv", Dest: "/dest", NewName: "new.mkv"}}); err != nil {
		t.Fatalf("MoveBatch failed: %v", err)
	}
	if err := c.Copy(t.Context(), "/dir/old.mkv", "/dest"); err != nil {
		t.Fatalf("Copy failed: %v", err)
	}
	if err := c.CopyBatch(t.Context(), []MoveOrCopyItem{{Path: "/dir/old.mkv", Dest: "/dest", NewName: "new.mkv"}}); err != nil {
		t.Fatalf("CopyBatch failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{"rename:fail", "rename:fail", "move:fail", "move:fail", "copy:fail", "copy:fail"}
	if len(gotCalls) != len(want) {
		t.Fatalf("gotCalls=%v want=%v", gotCalls, want)
	}
	for i := range want {
		if gotCalls[i] != want[i] {
			t.Fatalf("call[%d]=%q want=%q (all=%v)", i, gotCalls[i], want[i], gotCalls)
		}
	}
}
