package emby

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestApiKeyCheckerPublicRoutesBypassAuth(t *testing.T) {
	var authCalls atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authCalls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer origin.Close()

	session := newTestSessionWithClient(t, origin.URL, origin.Client(), PreloadOptions{})
	router := gin.New()
	router.Use(session.ApiKeyChecker())
	router.Any("/*path", func(c *gin.Context) {
		c.String(http.StatusOK, "public-ok")
	})

	for _, uri := range []string{
		"/System/Info/Public",
		"/web/index.html",
		"/Items/123/Images/Primary",
		"/Users/AuthenticateByName",
		"/ge2o/custom.js",
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, uri, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "public-ok" {
			t.Fatalf("公开路由 %s 被错误拦截: status=%d body=%q", uri, rec.Code, rec.Body.String())
		}
	}
	if authCalls.Load() != 0 {
		t.Fatalf("公开路由不应触发上游鉴权: calls=%d", authCalls.Load())
	}
}

func TestApiKeyCheckerProtectedRoutesEmptyCredentialsReturn401(t *testing.T) {
	var authCalls atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer origin.Close()

	session := newTestSessionWithClient(t, origin.URL, origin.Client(), PreloadOptions{})
	router := gin.New()
	router.Use(session.ApiKeyChecker())
	router.Any("/*path", func(c *gin.Context) {
		t.Errorf("无凭据请求不应进入下游处理器: %s", c.Request.RequestURI)
		c.Status(http.StatusOK)
	})

	for _, tc := range []struct {
		name   string
		uri    string
		header http.Header
	}{
		{name: "no credentials", uri: "/Items/1/PlaybackInfo"},
		{name: "empty api_key query", uri: "/Videos/1/stream?api_key="},
		{name: "whitespace api_key query", uri: "/Items/1/Download?api_key=%20%20"},
		{name: "whitespace header token", uri: "/Users/1/Items/20", header: http.Header{"X-Emby-Token": {"   "}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.uri, nil)
			if tc.header != nil {
				req.Header = tc.header.Clone()
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status=%d, want 401 (body=%q)", rec.Code, rec.Body.String())
			}
		})
	}
	if authCalls.Load() != 0 {
		t.Fatalf("空凭据请求不应访问上游鉴权接口: calls=%d", authCalls.Load())
	}
}

func TestApiKeyCheckerUpstreamStatusFailClosedAndCaching(t *testing.T) {
	const oversizedBody = 1<<20 + 64

	tests := []struct {
		name        string
		closeOrigin bool
		handler     http.HandlerFunc
		wantStatus  int
		wantCached  bool
	}{
		{
			name: "200 ok caches",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, `{}`)
			},
			wantStatus: http.StatusOK,
			wantCached: true,
		},
		{
			name: "204 no content caches",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			},
			wantStatus: http.StatusOK,
			wantCached: true,
		},
		{
			name: "403 non-admin token allowed and cached",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusForbidden)
			},
			wantStatus: http.StatusOK,
			wantCached: true,
		},
		{
			name: "401 arbitrary body returns 401 and does not cache",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":"denied"}`)
			},
			wantStatus: http.StatusUnauthorized,
			wantCached: false,
		},
		{
			name: "401 empty body returns 401",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
			},
			wantStatus: http.StatusUnauthorized,
			wantCached: false,
		},
		{
			name: "500 returns 502 and does not cache",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			},
			wantStatus: http.StatusBadGateway,
			wantCached: false,
		},
		{
			name: "404 returns 502 and does not cache",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			},
			wantStatus: http.StatusBadGateway,
			wantCached: false,
		},
		{
			name:        "upstream transport error returns 502",
			closeOrigin: true,
			wantStatus:  http.StatusBadGateway,
			wantCached:  false,
		},
		{
			name: "upstream body read error returns 502",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "short")
			},
			wantStatus: http.StatusBadGateway,
			wantCached: false,
		},
		{
			name: "upstream body over 1 MiB fails closed with 502",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, strings.Repeat("a", oversizedBody))
			},
			wantStatus: http.StatusBadGateway,
			wantCached: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var authCalls atomic.Int32
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				authCalls.Add(1)
				if tt.handler != nil {
					tt.handler(w, r)
				}
			}))
			if tt.closeOrigin {
				origin.Close()
			} else {
				defer origin.Close()
			}

			session := newTestSessionWithClient(t, origin.URL, origin.Client(), PreloadOptions{})
			router := gin.New()
			router.Use(session.ApiKeyChecker())
			var nextCalls atomic.Int32
			router.GET("/Items/1/PlaybackInfo", func(c *gin.Context) {
				nextCalls.Add(1)
				c.Status(http.StatusOK)
			})

			for i := range 2 {
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/Items/1/PlaybackInfo?api_key=token-1", nil))
				if rec.Code != tt.wantStatus {
					t.Fatalf("attempt %d: status=%d, want %d (body=%q)", i+1, rec.Code, tt.wantStatus, rec.Body.String())
				}
			}

			if tt.wantCached {
				if authCalls.Load() != 1 || nextCalls.Load() != 2 {
					t.Fatalf("cached auth mismatch: authCalls=%d nextCalls=%d", authCalls.Load(), nextCalls.Load())
				}
			} else {
				wantAuth := int32(2)
				if tt.closeOrigin {
					wantAuth = 0
				}
				if authCalls.Load() != wantAuth || nextCalls.Load() != 0 {
					t.Fatalf("uncached fail-closed mismatch: authCalls=%d nextCalls=%d", authCalls.Load(), nextCalls.Load())
				}
			}
		})
	}
}

func TestApiKeyCacheTTLAndBoundedCapacity(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var mu sync.Mutex
	cache := apiKeyCache{
		ttl:     apiKeyCacheTTL,
		maxSize: apiKeyCacheMaxEntries,
		now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
	}

	cache.set("k1")
	if !cache.get("k1") {
		t.Fatal("新写入的 key 应该命中缓存")
	}

	mu.Lock()
	now = now.Add(apiKeyCacheTTL - time.Second)
	mu.Unlock()
	if !cache.get("k1") {
		t.Fatal("未达到 TTL 的 key 不应过期")
	}

	mu.Lock()
	now = now.Add(time.Second)
	mu.Unlock()
	if cache.get("k1") {
		t.Fatal("达到 10m TTL 的 key 应该过期")
	}

	for i := range apiKeyCacheMaxEntries + 64 {
		cache.set(fmt.Sprintf("key-%d", i))
	}
	cache.mu.Lock()
	size := len(cache.entries)
	listLen := cache.order.Len()
	cache.mu.Unlock()
	if size != apiKeyCacheMaxEntries || listLen != apiKeyCacheMaxEntries {
		t.Fatalf("缓存容量超过上限: entries=%d list=%d max=%d", size, listLen, apiKeyCacheMaxEntries)
	}
	if cache.get("key-0") {
		t.Fatal("最旧条目应该被淘汰")
	}
	if !cache.get(fmt.Sprintf("key-%d", apiKeyCacheMaxEntries+63)) {
		t.Fatal("最新条目应该保留")
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 200 {
				k := fmt.Sprintf("worker-%d-%d", g, i)
				cache.set(k)
				_ = cache.get(k)
			}
		})
	}
	wg.Wait()
}
