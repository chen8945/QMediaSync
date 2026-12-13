package cache

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/helpers"

	"github.com/gin-gonic/gin"
)

func TestRequestCacherSkipsCanceledRequests(t *testing.T) {
	scope := newCacheScope(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/"+t.Name(), nil)
	key := keyForRequest(t, req)
	router := gin.New()
	router.Use(scope.RequestCacher())
	router.GET("/"+t.Name(), func(c *gin.Context) {
		c.Header(HeaderKeyExpired, Duration(time.Minute))
		c.Header(HeaderKeySpace, t.Name())
		c.Header(HeaderKeySpaceKey, key)
		_, _ = c.Writer.Write([]byte("canceled response"))
		cancel()
	})
	router.ServeHTTP(httptest.NewRecorder(), req)
	if _, ok := scope.getCache(key); ok {
		t.Fatal("canceled response was cached")
	}
	if _, ok := scope.GetSpaceCache(t.Name(), key); ok {
		t.Fatal("canceled response was published to a cache space")
	}
}

func TestRequestCacherStreamsDisabledResponses(t *testing.T) {
	scope := newCacheScope(t)
	router := gin.New()
	router.Use(scope.RequestCacher())
	const body = "uncached media bytes"
	calls := 0
	router.GET("/download", func(c *gin.Context) {
		calls++
		c.Header(HeaderKeyExpired, "-1")
		_, _ = c.Writer.Write([]byte(body))
		if c.Writer.(*respCacheWriter).body.Len() != 0 {
			t.Error("禁用缓存后仍在内存中缓冲媒体内容")
		}
	})
	for _, rangeHeader := range []string{"bytes=0-2", "bytes=3-5"} {
		req := httptest.NewRequest(http.MethodGet, "/download", nil)
		req.Header.Set("Range", rangeHeader)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != body {
			t.Fatalf("禁用缓存改变了流式响应：%d %q", rec.Code, rec.Body.String())
		}
	}
	if calls != 2 {
		t.Fatal("禁用缓存的响应被复用")
	}
}

func TestCalcCacheKeyPreservesRequestValues(t *testing.T) {
	tests := []struct {
		name   string
		first  *http.Request
		second *http.Request
	}{
		{
			name:   "user agent character order",
			first:  cacheKeyRequest("GET", "/stream", "", http.Header{"User-Agent": {"Player/1.2"}}),
			second: cacheKeyRequest("GET", "/stream", "", http.Header{"User-Agent": {"Player/2.1"}}),
		},
		{
			name:   "query value character order",
			first:  cacheKeyRequest("GET", "/stream?value=12", "", nil),
			second: cacheKeyRequest("GET", "/stream?value=21", "", nil),
		},
		{
			name:   "body character order",
			first:  cacheKeyRequest("POST", "/stream", "12", nil),
			second: cacheKeyRequest("POST", "/stream", "21", nil),
		},
		{
			name:   "header value boundaries",
			first:  cacheKeyRequest("GET", "/stream", "", http.Header{"X-Value": {"a|b"}}),
			second: cacheKeyRequest("GET", "/stream", "", http.Header{"X-Value": {"a", "b"}}),
		},
		{
			name:   "header value order",
			first:  cacheKeyRequest("GET", "/stream", "", http.Header{"X-Value": {"a", "b"}}),
			second: cacheKeyRequest("GET", "/stream", "", http.Header{"X-Value": {"b", "a"}}),
		},
		{
			name:   "header name boundaries",
			first:  cacheKeyRequest("GET", "/stream", "", http.Header{"X-A": {"a;X-B=b"}}),
			second: cacheKeyRequest("GET", "/stream", "", http.Header{"X-A": {"a"}, "X-B": {"b"}}),
		},
		{
			name:   "body and header boundaries",
			first:  cacheKeyRequest("POST", "/stream", "X-A=a;", nil),
			second: cacheKeyRequest("POST", "/stream", "", http.Header{"X-A": {"a"}}),
		},
		{
			name:   "raw header bytes",
			first:  cacheKeyRequest("GET", "/stream", "", http.Header{"X-Value": {"\xff"}}),
			second: cacheKeyRequest("GET", "/stream", "", http.Header{"X-Value": {"\xfe"}}),
		},
		{
			name:   "method",
			first:  cacheKeyRequest("GET", "/stream", "", nil),
			second: cacheKeyRequest("HEAD", "/stream", "", nil),
		},
		{
			name:   "URL path",
			first:  cacheKeyRequest("GET", "/stream/12", "", nil),
			second: cacheKeyRequest("GET", "/stream/21", "", nil),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if keyForRequest(t, tt.first) == keyForRequest(t, tt.second) {
				t.Fatal("different request values shared a cache key")
			}
		})
	}
}

func TestCalcCacheKeyStableWithoutMutatingRequest(t *testing.T) {
	firstHeader := make(http.Header)
	firstHeader.Set("User-Agent", "Player/1.2")
	firstHeader["X-Value"] = []string{"a", "b"}
	firstHeader.Set("Range", "bytes=0-1")
	secondHeader := make(http.Header)
	secondHeader.Set("Range", "bytes=2-3")
	secondHeader["X-Value"] = []string{"a", "b"}
	secondHeader.Set("User-Agent", "Player/1.2")
	const body = "{\"value\": \"12\"}\x00\xff"
	first := cacheKeyRequest("POST", "/stream?z=12&StartTimeTicks=1&a=x%20y", body, firstHeader)
	second := cacheKeyRequest("POST", "/stream?a=x+y&z=12&StartTimeTicks=2", body, secondHeader)
	wantURL := *first.URL
	wantURI := first.RequestURI
	wantHeader := first.Header.Clone()
	key := keyForRequest(t, first)
	if key != keyForRequest(t, second) || key != keyForRequest(t, first) {
		t.Fatal("equivalent requests did not reuse the same cache key")
	}
	if *first.URL != wantURL || first.RequestURI != wantURI || !reflect.DeepEqual(first.Header, wantHeader) {
		t.Fatal("cache key calculation changed the forwarded request")
	}
	gotBody, err := io.ReadAll(first.Body)
	if err != nil || !bytes.Equal(gotBody, []byte(body)) {
		t.Fatalf("request body changed: body=%q, err=%v", gotBody, err)
	}
}

func TestCalcCacheKeyRejectsMalformedQueryWithoutChangingRequest(t *testing.T) {
	req := cacheKeyRequest("POST", "/stream?value=%zz", "body", nil)
	wantURL := *req.URL
	if _, err := calcCacheKey(&gin.Context{Request: req}); err == nil {
		t.Fatal("malformed query produced a cache key")
	}
	body, err := io.ReadAll(req.Body)
	if err != nil || string(body) != "body" || *req.URL != wantURL {
		t.Fatal("failed cache key calculation changed the request")
	}
}

func cacheKeyRequest(method, target, body string, header http.Header) *http.Request {
	req := httptest.NewRequest(method, target, bytes.NewBufferString(body))
	req.Header = header
	return req
}

func keyForRequest(t *testing.T, req *http.Request) string {
	t.Helper()
	c := &gin.Context{Request: req}
	key, err := calcCacheKey(c)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestRequestCacherLogsOnlyPlaybackRedirectHits(t *testing.T) {
	scope := newCacheScope(t)
	var output bytes.Buffer
	oldLogger, oldLevel := helpers.AppLogger, helpers.ConfiguredLogLevel()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&output, "", 0)}
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	t.Cleanup(func() {
		helpers.AppLogger = oldLogger
		helpers.SetGlobalLogLevel(oldLevel)
	})
	for _, test := range []struct {
		name, path, location string
		status               int
		canceled, want       bool
	}{
		{"video", "/Videos/movie/stream", "https://cdn.example/movie.mkv?k=signature", 307, false, true},
		{"audio", "/emby/Audio/music/universal.mp3", "https://cdn.example/music.mp3?k=signature", 307, false, true},
		{"metadata", "/Items/movie/PlaybackInfo", "https://cdn.example/movie.mkv", 307, false, false},
		{"subtitle", "/Videos/movie/Subtitles/0/0/Stream.srt", "https://cdn.example/movie.srt", 307, false, false},
		{"list", "/Users/user/Items/with_limit?SortBy=Random", "https://cdn.example/list", 307, false, false},
		{"download", "/Items/123/Download", "https://cdn.example/movie.mkv", 307, false, false},
		{"nonredirect", "/Videos/movie/stream", "", 200, false, false},
		{"missing location", "/Videos/movie/stream", "", 307, false, false},
		{"canceled", "/Videos/movie/stream", "https://cdn.example/movie.mkv", 307, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, test.path, nil)
			request.Header.Set("User-Agent", "Cache Player")
			key := keyForRequest(t, request)
			scope.putCache(key, test.status, []byte("cached body"), respHeader{
				expired: Duration(time.Minute), header: http.Header{"Location": {test.location}},
			})
			if _, ok := scope.getCache(key); !ok {
				t.Fatal("test response was not cached")
			}
			if test.canceled {
				cancel()
			}
			router := gin.New()
			router.Use(CacheableRouteMarker(), scope.RequestCacher())
			router.NoRoute(func(*gin.Context) { t.Error("cached response reached handler") })
			output.Reset()
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			got := output.String()
			wantCount := 0
			if test.want {
				wantCount = 1
			}
			if strings.Count(got, "播放请求命中缓存") != wantCount || response.Code != test.status {
				t.Fatalf("unexpected cached response/log: code=%d log=%s", response.Code, got)
			}
			if test.want && (!strings.Contains(got, "入口=Emby，缓存=播放跳转") || !strings.Contains(got, `UA="Cache Player"`)) {
				t.Fatalf("missing cache context: %s", got)
			}
			if strings.Contains(got, "signature") || strings.Contains(got, "https://") {
				t.Fatal("cached redirect log exposed signed URL")
			}
		})
	}
}

func TestCalcCacheKeyIgnoresSensitiveQMSHeadersCaseInsensitively(t *testing.T) {
	var output bytes.Buffer
	oldLogger, oldLevel := helpers.AppLogger, helpers.ConfiguredLogLevel()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&output, "", 0)}
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	t.Cleanup(func() {
		helpers.AppLogger = oldLogger
		helpers.SetGlobalLogLevel(oldLevel)
	})

	base := cacheKeyRequest("GET", "/Items/1/PlaybackInfo?api_key=emby-user-1", "", http.Header{
		"Authorization": {"MediaBrowser Token=\"emby-user-1\""},
		"User-Agent":    {"Player/1.0"},
	})
	withQMSHeaders := cacheKeyRequest("GET", "/Items/1/PlaybackInfo?api_key=emby-user-1&cookie=a&x-api-key=b&X-Csrf-Token=c&x-restore-receipt=d", "", http.Header{
		"Authorization":     {"MediaBrowser Token=\"emby-user-1\""},
		"User-Agent":        {"Player/1.0"},
		"Cookie":            {"auth_token=qms-secret; csrf_token=qms-csrf"},
		"cookie":            {"extra=ignored"},
		"X-API-Key":         {"qms-api-key"},
		"x-api-key":         {"qms-api-key-lower"},
		"X-CSRF-Token":      {"qms-csrf-token"},
		"x-csrf-token":      {"qms-csrf-token-lower"},
		"X-Restore-Receipt": {"qms-receipt"},
		"x-restore-receipt": {"qms-receipt-lower"},
	})
	differentEmbyAuth := cacheKeyRequest("GET", "/Items/1/PlaybackInfo?api_key=emby-user-2", "", http.Header{
		"Authorization": {"MediaBrowser Token=\"emby-user-2\""},
		"User-Agent":    {"Player/1.0"},
	})

	if keyForRequest(t, base) != keyForRequest(t, withQMSHeaders) {
		t.Fatal("QMS Cookie 与保留头应忽略大小写且不参与 cache key")
	}
	if keyForRequest(t, base) == keyForRequest(t, differentEmbyAuth) {
		t.Fatal("不同 Emby 用户凭据不得共享 cache key")
	}
	if logText := output.String(); strings.Contains(logText, "参与 cache key 计算的请求头") || strings.Contains(logText, "emby-user-1") {
		t.Fatalf("cache key 计算不得向日志转储请求头: %q", logText)
	}
}

type trackingReadCloser struct {
	io.Reader
	closed atomic.Int32
}

func (r *trackingReadCloser) Close() error {
	r.closed.Add(1)
	return nil
}

func TestRequestCacherLargeBodyRestoresBodyCloserAndSkipsCaching(t *testing.T) {
	scope := newCacheScope(t)
	var handlerCalls atomic.Int32
	router := gin.New()
	router.Use(scope.RequestCacher())
	router.POST("/Items/1/PlaybackInfo", func(c *gin.Context) {
		call := handlerCalls.Add(1)
		got, err := io.ReadAll(c.Request.Body)
		if err != nil {
			t.Fatalf("handler failed reading restored body: %v", err)
		}
		if err := c.Request.Body.Close(); err != nil {
			t.Fatalf("handler failed closing restored body: %v", err)
		}
		c.Header(HeaderKeyExpired, Duration(time.Minute))
		c.String(http.StatusOK, "call=%d;len=%d", call, len(got))
	})

	payload := strings.Repeat("0123456789abcdef", (maxCacheKeyBodyBytes+1024)/16)
	for i := range 2 {
		spy := &trackingReadCloser{Reader: strings.NewReader(payload)}
		req := httptest.NewRequest(http.MethodPost, "/Items/1/PlaybackInfo?api_key=token", spy)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		want := fmt.Sprintf("call=%d;len=%d", i+1, len(payload))
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Fatalf("attempt %d: status=%d body=%q, want %q", i+1, rec.Code, rec.Body.String(), want)
		}
		if spy.closed.Load() != 1 {
			t.Fatalf("attempt %d: original body Closer calls=%d, want 1", i+1, spy.closed.Load())
		}
	}
	if handlerCalls.Load() != 2 {
		t.Fatalf("超过 8 MiB 请求体不应命中或写入缓存: handlerCalls=%d", handlerCalls.Load())
	}

	// 验证超过 8 MiB 后通过 calcCacheKey 也能无损还原可读 Body 且未提前 Close 原 Closer。
	spy := &trackingReadCloser{Reader: strings.NewReader(payload)}
	req := httptest.NewRequest(http.MethodPost, "/Items/1/PlaybackInfo?api_key=token", spy)
	c := &gin.Context{Request: req}
	if _, err := calcCacheKey(c); err == nil {
		t.Fatal("calcCacheKey 应对超过 8 MiB 请求体返回错误")
	}
	if spy.closed.Load() != 0 {
		t.Fatalf("calcCacheKey 不得提前关闭原始 Body Closer: closed=%d", spy.closed.Load())
	}
	restored, err := io.ReadAll(c.Request.Body)
	if err != nil || string(restored) != payload {
		t.Fatalf("还原后的请求体不完整: len=%d err=%v", len(restored), err)
	}
	_ = c.Request.Body.Close()
	if spy.closed.Load() != 1 {
		t.Fatalf("关闭还原后请求体必须关闭原始 Closer: closed=%d", spy.closed.Load())
	}
}

func TestRequestCacherStripsInternalCacheHeadersFromClientResponses(t *testing.T) {
	assertNoInternalHeaders := func(t *testing.T, label string, h http.Header) {
		t.Helper()
		for _, k := range []string{HeaderKeyExpired, HeaderKeySpace, HeaderKeySpaceKey} {
			if v := h.Get(k); v != "" {
				t.Fatalf("%s leaked internal cache header %s=%q", label, k, v)
			}
		}
	}

	t.Run("normal_and_cache_hit", func(t *testing.T) {
		scope := newCacheScope(t)
		router := gin.New()
		router.Use(scope.RequestCacher())
		router.GET("/items", func(c *gin.Context) {
			c.Header(HeaderKeyExpired, Duration(time.Minute))
			c.Header(HeaderKeySpace, "items")
			c.Header(HeaderKeySpaceKey, "k1")
			c.String(http.StatusOK, "hello")
		})

		req1 := httptest.NewRequest(http.MethodGet, "/items", nil)
		rec1 := httptest.NewRecorder()
		router.ServeHTTP(rec1, req1)
		if rec1.Code != http.StatusOK || rec1.Body.String() != "hello" {
			t.Fatalf("unexpected miss response: %d %q", rec1.Code, rec1.Body.String())
		}
		assertNoInternalHeaders(t, "miss", rec1.Result().Header)

		// Verify cache metadata is preserved internally for GetRequestCache callers.
		rc, ok := scope.GetRequestCache(req1)
		if !ok || rc.Header(HeaderKeyExpired) == "" || rc.Space() != "items" || rc.SpaceKey() != "k1" {
			t.Fatalf("internal cache metadata lost: ok=%v space=%q spaceKey=%q", ok, rc.Space(), rc.SpaceKey())
		}

		req2 := httptest.NewRequest(http.MethodGet, "/items", nil)
		rec2 := httptest.NewRecorder()
		router.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK || rec2.Body.String() != "hello" {
			t.Fatalf("unexpected hit response: %d %q", rec2.Code, rec2.Body.String())
		}
		assertNoInternalHeaders(t, "hit", rec2.Result().Header)
	})

	t.Run("write_header_now", func(t *testing.T) {
		scope := newCacheScope(t)
		router := gin.New()
		router.Use(scope.RequestCacher())
		router.GET("/stream-headers", func(c *gin.Context) {
			c.Status(http.StatusOK)
			c.Header("X-Custom", "visible")
			c.Header(HeaderKeyExpired, Duration(time.Minute))
			c.Header(HeaderKeySpace, "items")
			c.Header(HeaderKeySpaceKey, "k2")
			c.Writer.WriteHeaderNow()
			_, _ = c.Writer.Write([]byte("chunk"))
		})

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stream-headers", nil))
		assertNoInternalHeaders(t, "WriteHeaderNow", rec.Result().Header)
		if rec.Result().Header.Get("X-Custom") != "visible" {
			t.Fatalf("lost normal header X-Custom: %v", rec.Result().Header)
		}
	})

	t.Run("early_return_and_disabled", func(t *testing.T) {
		scope := newCacheScope(t)
		router := gin.New()
		router.Use(func(c *gin.Context) {
			if c.Query("pre") == "1" {
				c.Header(HeaderKeyExpired, "-1")
				c.Header(HeaderKeySpace, "pre")
			}
			c.Next()
		}, scope.RequestCacher())
		router.GET("/skip", func(c *gin.Context) {
			c.Header(HeaderKeyExpired, "-1")
			c.Header(HeaderKeySpace, "disabled")
			c.Header(HeaderKeySpaceKey, "skip")
			c.String(http.StatusOK, "bypassed")
		})

		for _, u := range []string{"/skip?pre=1", "/skip"} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, u, nil))
			if rec.Code != http.StatusOK || rec.Body.String() != "bypassed" {
				t.Fatalf("%s unexpected response: %d %q", u, rec.Code, rec.Body.String())
			}
			assertNoInternalHeaders(t, u, rec.Result().Header)
		}
	})
}

func TestStripInternalHeadersMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)

	assertNoInternalHeaders := func(t *testing.T, label string, header http.Header) {
		t.Helper()
		for _, key := range []string{HeaderKeyExpired, HeaderKeySpace, HeaderKeySpaceKey} {
			if got := header.Get(key); got != "" {
				t.Fatalf("%s leaked internal header %s=%q", label, key, got)
			}
		}
	}

	t.Run("strips_without_request_cacher", func(t *testing.T) {
		router := gin.New()
		router.Use(StripInternalHeaders())
		router.GET("/body", func(c *gin.Context) {
			c.Header("X-Visible", "ok")
			c.Header(HeaderKeyExpired, Duration(time.Minute))
			c.Header(HeaderKeySpace, "items")
			c.Header(HeaderKeySpaceKey, "k1")
			c.String(http.StatusOK, "done")
		})
		router.HEAD("/abort", func(c *gin.Context) {
			c.Header("X-Visible", "abort")
			c.Header(HeaderKeyExpired, "-1")
			c.AbortWithStatus(http.StatusForbidden)
		})

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/body", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "done" || rec.Result().Header.Get("X-Visible") != "ok" {
			t.Fatalf("unexpected /body response: %d %q %v", rec.Code, rec.Body.String(), rec.Result().Header)
		}
		assertNoInternalHeaders(t, "/body", rec.Result().Header)

		recAbort := httptest.NewRecorder()
		router.ServeHTTP(recAbort, httptest.NewRequest(http.MethodHead, "/abort", nil))
		if recAbort.Code != http.StatusForbidden || recAbort.Result().Header.Get("X-Visible") != "abort" {
			t.Fatalf("unexpected /abort response: %d %v", recAbort.Code, recAbort.Result().Header)
		}
		assertNoInternalHeaders(t, "/abort", recAbort.Result().Header)
	})

	t.Run("preserves_inner_request_cacher_capture", func(t *testing.T) {
		scope := newCacheScope(t)
		calls := 0
		router := gin.New()
		router.Use(StripInternalHeaders(), func(c *gin.Context) {
			if c.Query("early") == "1" {
				c.Header(HeaderKeyExpired, "-1")
				c.String(http.StatusForbidden, "denied")
				c.Abort()
				return
			}
			c.Next()
		}, scope.RequestCacher())
		router.GET("/cached", func(c *gin.Context) {
			calls++
			c.Header(HeaderKeyExpired, Duration(time.Minute))
			c.Header(HeaderKeySpace, "items")
			c.Header(HeaderKeySpaceKey, "k1")
			c.String(http.StatusOK, "cached-body")
		})

		earlyRec := httptest.NewRecorder()
		router.ServeHTTP(earlyRec, httptest.NewRequest(http.MethodGet, "/cached?early=1", nil))
		if earlyRec.Code != http.StatusForbidden {
			t.Fatalf("early abort status = %d, want 403", earlyRec.Code)
		}
		assertNoInternalHeaders(t, "early_abort", earlyRec.Result().Header)

		for i := range 2 {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cached", nil))
			if rec.Code != http.StatusOK || rec.Body.String() != "cached-body" {
				t.Fatalf("attempt %d unexpected response: %d %q", i, rec.Code, rec.Body.String())
			}
			assertNoInternalHeaders(t, "cached", rec.Result().Header)
		}
		if calls != 1 {
			t.Fatalf("handler calls = %d, want 1", calls)
		}
		if rc, ok := scope.GetSpaceCache("items", "k1"); !ok || rc.Header(HeaderKeyExpired) == "" {
			t.Fatalf("expected outer StripInternalHeaders not to block inner RequestCacher capture")
		}
	})
}
