package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/updater/github"
)

func useTestAnnouncementCache(t *testing.T, cache *announcementCache) {
	t.Helper()
	old := globalAnnouncementCache
	globalAnnouncementCache = cache
	t.Cleanup(func() {
		globalAnnouncementCache = old
	})
}

func TestGetAnnounce_FallbackAndCacheLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)

	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		http.DefaultTransport = oldTransport
		github.UpdateNetworkConfig(configsettings.GetHTTPProxy(), "")
	})
	github.UpdateNetworkConfig("", "")

	var directHits, builtinHits atomic.Int32
	var mode atomic.Int32 // 0: 200 首次, 1: 304 续期, 2: 上游故障
	var sawIfNoneMatch atomic.Value

	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "raw.githubusercontent.com" {
			directHits.Add(1)
			return nil, errors.New("direct raw blocked")
		}
		if req.URL.Host == "gh-proxy.968899.xyz" &&
			strings.HasSuffix(req.URL.Path, "/https://raw.githubusercontent.com/chen8945/QMediaSync/announcements/desc.json") {
			builtinHits.Add(1)
			if inm := req.Header.Get("If-None-Match"); inm != "" {
				sawIfNoneMatch.Store(inm)
			}
			switch mode.Load() {
			case 0:
				h := make(http.Header)
				h.Set("ETag", `"ann-v1"`)
				body := `[{"id":1,"title":"维护通知","content":"支持 **Markdown**","time":"2026-12-30","level":"WARNING","pinned":true},{"id":2,"title":"常规","content":"正文","time":"2026-12-29","level":"unknown"}]`
				return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			case 1:
				h := make(http.Header)
				h.Set("ETag", `"ann-v1"`)
				return &http.Response{StatusCode: http.StatusNotModified, Header: h, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			default:
				return &http.Response{StatusCode: http.StatusBadGateway, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("bad gateway")), Request: req}, nil
			}
		}
		return nil, errors.New("unexpected url: " + req.URL.String())
	})

	now := time.Date(2026, 12, 30, 14, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	cache := newAnnouncementCache(15*time.Minute, 1*time.Minute, 5*time.Second, fetchAnnouncementsFromGitHub)
	cache.now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}
	useTestAnnouncementCache(t, cache)

	callAnnounce := func() (int, httpapi.APIResponse[[]Announcement]) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/announce", nil)
		GetAnnounce(c)
		var resp httpapi.APIResponse[[]Announcement]
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("解析响应失败：%v body=%s", err, rec.Body.String())
		}
		return rec.Code, resp
	}

	// 1. 首次拉取：直连失败回退到内置镜像，正确规范化 level 与 pinned。
	code, resp := callAnnounce()
	if code != http.StatusOK || len(resp.Data) != 2 {
		t.Fatalf("首次响应异常：code=%d resp=%+v", code, resp)
	}
	if resp.Data[0].Level != "warning" || !resp.Data[0].Pinned || resp.Data[1].Level != "" {
		t.Fatalf("公告字段规范化不符：%+v", resp.Data)
	}
	if directHits.Load() != 1 || builtinHits.Load() != 1 {
		t.Fatalf("应回退内置镜像：direct=%d builtin=%d", directHits.Load(), builtinHits.Load())
	}

	// 2. TTL 内再次请求直接命中内存缓存，不打上游。
	code, resp = callAnnounce()
	if code != http.StatusOK || len(resp.Data) != 2 || builtinHits.Load() != 1 {
		t.Fatalf("TTL 内应命中缓存：code=%d builtin=%d", code, builtinHits.Load())
	}

	// 3. TTL 过期后携带 If-None-Match 收到 304 续期，保留原有公告，同时刷新内置节点偏好。
	mode.Store(1)
	advance(16 * time.Minute)
	github.UpdateNetworkConfig("", "") // 模拟 10 分钟偏好窗口已过期
	code, resp = callAnnounce()
	if code != http.StatusOK || len(resp.Data) != 2 || builtinHits.Load() != 2 {
		t.Fatalf("304 续期失败：code=%d len=%d builtin=%d", code, len(resp.Data), builtinHits.Load())
	}
	if got, _ := sawIfNoneMatch.Load().(string); got != `"ann-v1"` {
		t.Fatalf("If-None-Match = %q，期望 \"ann-v1\"", got)
	}
	if status := github.GetManager().ActiveChannelStatus(); status.Mode != github.ChannelModeBuiltinMirror {
		t.Fatalf("304 成功后应刷新内置加速节点偏好，实际：%v", status)
	}

	// 4. 再次过期后上游失败，降级返回旧缓存并进入短退避（退避期内不再重复打上游）。
	mode.Store(2)
	advance(16 * time.Minute)
	code, resp = callAnnounce()
	if code != http.StatusOK || len(resp.Data) != 2 || builtinHits.Load() != 3 {
		t.Fatalf("失败应降级保旧：code=%d len=%d builtin=%d", code, len(resp.Data), builtinHits.Load())
	}
	advance(30 * time.Second)
	code, resp = callAnnounce()
	if code != http.StatusOK || len(resp.Data) != 2 || builtinHits.Load() != 3 {
		t.Fatalf("失败退避期内不应重复打上游：code=%d builtin=%d", code, builtinHits.Load())
	}
}

func TestAnnouncementCache_SingleflightAndIndependentCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var upstreamCalls atomic.Int32

	cache := newAnnouncementCache(15*time.Minute, 1*time.Minute, 5*time.Second, func(ctx context.Context, etag string) ([]Announcement, string, bool, error) {
		if upstreamCalls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return []Announcement{{ID: 7, Title: "共享结果", Content: "OK"}}, `"e7"`, false, nil
		case <-ctx.Done():
			return nil, "", false, ctx.Err()
		}
	})

	// 领跑者提前取消，不得连带取消其他并发等待者。
	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	leaderErrCh := make(chan error, 1)
	go func() {
		_, err := cache.get(leaderCtx)
		leaderErrCh <- err
	}()
	<-started

	const followers = 15
	var wg sync.WaitGroup
	errCh := make(chan error, followers)
	for range followers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			items, err := cache.get(t.Context())
			if err != nil {
				errCh <- err
				return
			}
			if len(items) != 1 || items[0].ID != 7 {
				errCh <- errors.New("unexpected items")
			}
		}()
	}

	// 取消领跑者应立刻退出，随后放行上游供所有等待者共享结果。
	cancelLeader()
	if err := <-leaderErrCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("领跑者取消应返回 context.Canceled，实际：%v", err)
	}
	close(release)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("并发等待者不应受领跑者取消影响：%v", err)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("并发单飞应仅触发 1 次上游请求，实际 %d 次", upstreamCalls.Load())
	}
}

func TestGetAnnounce_ColdStartErrorMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name       string
		fetchFn    announcementFetchFunc
		cancelReq  bool
		wantStatus int
		wantCode   string
	}{
		{
			name: "网络失败映射 ANNOUNCEMENT_FETCH_FAILED",
			fetchFn: func(ctx context.Context, etag string) ([]Announcement, string, bool, error) {
				return nil, "", false, errors.New("network unreachable")
			},
			wantStatus: http.StatusBadGateway,
			wantCode:   "ANNOUNCEMENT_FETCH_FAILED",
		},
		{
			name: "上游超时映射 504 UPSTREAM_TIMEOUT",
			fetchFn: func(ctx context.Context, etag string) ([]Announcement, string, bool, error) {
				return nil, "", false, &net.DNSError{Err: "i/o timeout", IsTimeout: true}
			},
			wantStatus: http.StatusGatewayTimeout,
			wantCode:   "UPSTREAM_TIMEOUT",
		},
		{
			name: "客户端取消映射 503 REQUEST_CANCELED",
			fetchFn: func(ctx context.Context, etag string) ([]Announcement, string, bool, error) {
				return nil, "", false, context.Canceled
			},
			cancelReq:  true,
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   "REQUEST_CANCELED",
		},
		{
			name: "冷启动异常 304 不污染缓存并映射 ANNOUNCEMENT_FETCH_FAILED",
			fetchFn: func(ctx context.Context, etag string) ([]Announcement, string, bool, error) {
				return nil, `"unexpected"`, true, nil
			},
			wantStatus: http.StatusBadGateway,
			wantCode:   "ANNOUNCEMENT_FETCH_FAILED",
		},
		{
			name: "响应体无效映射 ANNOUNCEMENT_RESPONSE_INVALID",
			fetchFn: func(ctx context.Context, etag string) ([]Announcement, string, bool, error) {
				items, err := parseAnnouncementsJSON([]byte(`not-json`))
				return items, "", false, err
			},
			wantStatus: http.StatusBadGateway,
			wantCode:   "ANNOUNCEMENT_RESPONSE_INVALID",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cache := newAnnouncementCache(15*time.Minute, 1*time.Minute, 5*time.Second, tc.fetchFn)
			useTestAnnouncementCache(t, cache)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			reqCtx := t.Context()
			if tc.cancelReq {
				var cancel context.CancelFunc
				reqCtx, cancel = context.WithCancel(reqCtx)
				cancel()
			}
			c.Request = httptest.NewRequest(http.MethodGet, "/api/announce", nil).WithContext(reqCtx)
			GetAnnounce(c)

			var body httpapi.APIResponse[any]
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("解析响应失败：%v", err)
			}
			if rec.Code != tc.wantStatus || body.ErrorCode != tc.wantCode {
				t.Fatalf("响应 = %d %+v，期望 %d %s", rec.Code, body, tc.wantStatus, tc.wantCode)
			}
			if cache.hasCache {
				t.Fatal("冷启动异常响应不应写入有效缓存")
			}
		})
	}
}
