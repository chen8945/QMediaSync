package emby

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	configruntime "qmediasync/internal/config/runtime"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/emby302/config"
	"qmediasync/internal/proxy/emby302/util/https"
	"qmediasync/internal/proxy/emby302/web/cache"
	"qmediasync/internal/proxy/playback"

	"github.com/coocood/freecache"
	"github.com/gin-gonic/gin"
)

func TestRedirect2OpenlistLinkLocalMediaPaths(t *testing.T) {
	for _, tt := range []struct {
		name string
		path string
	}{
		{"Linux", "/media/movie.mkv"},
		{"Windows", `D:\media\movie.mkv`},
		{"UNC", `\\nas\media\movie.mkv`},
		{"SMB", "smb://nas/media/movie.mkv"},
		{"SMB 大小写", "SmB://nas/media/movie.mkv"},
		{"正斜杠共享", "//nas/media/movie.mkv"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			router, _, session := newSTRMRedirectTestRouter(t, tt.path, false)
			config.C.Emby.LocalMediaRoot = "/"
			router.GET("/Videos/movie/original", session.ProxyOriginalResource)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/Videos/movie/stream?MediaSourceId=ms&api_key=test", nil))
			const original = "/Videos/movie/original?MediaSourceId=ms&api_key=test"
			if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != original {
				t.Fatalf("本地媒体应走 original：status=%d Location=%q", rec.Code, rec.Header().Get("Location"))
			}
			rec = httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, original, nil))
			if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" || rec.Body.Len() == 0 {
				t.Fatalf("original 应直接回源：status=%d Location=%q body=%q", rec.Code, rec.Header().Get("Location"), rec.Body.String())
			}
		})
	}
}

func TestDirectDownloadLocalAndProxyResources(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer proxy.Close()
	for _, source := range []string{"/media/movie.mkv", proxy.URL + "/proxy-115?url=fixture"} {
		t.Run(source, func(t *testing.T) {
			var downloads atomic.Int32
			origin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/Items":
					_, _ = io.WriteString(w, `{"Items":[{"Id":"123","CanDownload":true}]}`)
				case "/Items/123/PlaybackInfo":
					_ = json.NewEncoder(w).Encode(map[string]any{"MediaSources": []any{map[string]any{"Id": "ms", "Path": source}}})
				case "/Items/123/Download":
					downloads.Add(1)
					if r.Header.Get("X-Emby-Token") != "user-token" || r.URL.Query().Get("MediaSourceId") != "ms" {
						t.Error("回源下载丢失了原凭据或媒体源")
					}
					body, contentRange := "cde", "bytes 2-4/8"
					if r.Header.Get("Range") == "bytes=5-7" {
						body, contentRange = "fgh", "bytes 5-7/8"
					}
					w.Header().Set("Content-Type", "video/mp4")
					w.Header().Set("Content-Range", contentRange)
					w.Header().Set("Content-Length", "3")
					w.Header().Set("Content-Disposition", `attachment; filename="movie.mkv"`)
					w.WriteHeader(http.StatusPartialContent)
					if r.Method != http.MethodHead {
						_, _ = io.WriteString(w, body)
					}
				default:
					http.NotFound(w, r)
				}
			})
			_, _, session := newSTRMRedirectTestRouter(t, source, true, origin)
			config.C.Emby.DownloadStrategy = config.DlStrategyDirect
			router := gin.New()
			router.Use(session.DownloadStrategyChecker(), cache.CacheableRouteMarker(), session.Cache.RequestCacher())
			router.Match([]string{http.MethodGet, http.MethodHead}, "/Items/123/Download", session.Redirect2OpenlistLink)
			for _, request := range []struct{ method, rangeHeader, body string }{
				{http.MethodGet, "bytes=2-4", "cde"},
				{http.MethodGet, "bytes=5-7", "fgh"},
				{http.MethodHead, "bytes=2-4", ""},
			} {
				req := httptest.NewRequest(request.method, "/Items/123/Download?MediaSourceId=ms", nil)
				req.Header.Set("X-Emby-Token", "user-token")
				req.Header.Set("Range", request.rangeHeader)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				header := rec.Result().Header
				if rec.Code != http.StatusPartialContent || header.Get("Location") != "" || rec.Body.String() != request.body ||
					header.Get("Content-Length") != "3" || header.Get("Content-Disposition") != `attachment; filename="movie.mkv"` {
					t.Fatalf("下载响应被改变：method=%s status=%d headers=%v body=%q", request.method, rec.Code, header, rec.Body.String())
				}
			}
			if downloads.Load() != 3 {
				t.Fatalf("不同 Range 和 HEAD 必须分别回源，实际次数=%d", downloads.Load())
			}
		})
	}
}

func TestRedirect2OpenlistLinkNFSSTRM(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 文件名不支持冒号，无法构造 NFS STRM 测试路径")
	}
	t.Chdir(t.TempDir())
	var calls atomic.Int32
	resolver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer resolver.Close()
	if err := os.MkdirAll("nfs:/media", 0o700); err != nil {
		t.Fatal(err)
	}
	const path = "nfs:/media/movie.strm"
	if err := os.WriteFile(path, []byte(resolver.URL+"/movie.mkv"), 0o600); err != nil {
		t.Fatal(err)
	}

	rec, _ := runSTRMRedirectTest(t, path, "Emby Test Player")
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != resolver.URL+"/movie.mkv" || calls.Load() != 1 {
		t.Fatalf("NFS STRM 应继续解析内容：status=%d Location=%q calls=%d", rec.Code, rec.Header().Get("Location"), calls.Load())
	}
}

func TestRedirect2OpenlistLinkResolverBoundaries(t *testing.T) {
	tests := []struct {
		name   string
		path   string
		ua     string
		status int
		qms    bool
	}{
		{"QMS filename route", "/115/url/video.mkv?pickcode=test", "RodelPlayer/2.2607.7.0", http.StatusFound, true},
		{"QMS legacy route", "/115/newurl?pickcode=test", "Yamby/2.1.0.8", http.StatusTemporaryRedirect, true},
		{"QMS replaces duplicate force", "/115/url/video.mkv?pickcode=test&force=0&force=2", "RodelPlayer/2.2607.7.0", http.StatusMovedPermanently, true},
		{"QMS starts query", "/115/newurl", "Yamby/2.1.0.8", http.StatusPermanentRedirect, true},
		{"QMS smartstrm filename", "/115/url/video.mkv?pickcode=test&path=smartstrm.mkv", "Yamby/2.1.0.8", http.StatusSeeOther, true},
		{"MoviePilot route", "/api/v1/plugin/P115StrmHelper/redirect_url?pickcode=test", "Yamby/2.1.0.8", http.StatusFound, false},
		{"smartstrm prefix", "/smartstrm/115/url/video.mkv?pickcode=test", "RodelPlayer/2.2607.7.0", http.StatusFound, false},
		{"query contains QMS route", "/redirect?url=/115/url/video.mkv", "Yamby/2.1.0.8", http.StatusFound, false},
		{"similar route", "/115/url-other/video.mkv?pickcode=test", "RodelPlayer/2.2607.7.0", http.StatusFound, false},
		{"legacy route suffix", "/115/newurl/other?pickcode=test", "Yamby/2.1.0.8", http.StatusFound, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cdnRequests atomic.Int32
			cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				cdnRequests.Add(1)
				if r.UserAgent() != tt.ua || r.Header.Get("Range") != "bytes=0-1023" {
					t.Errorf("CDN headers: UA=%q Range=%q", r.UserAgent(), r.Header.Get("Range"))
				}
				w.WriteHeader(http.StatusPartialContent)
			}))
			defer cdn.Close()
			target := cdn.URL + "/%E5%BD%B1%E7%89%87%20%2B%252F.mkv?k=a%2fb%2B+z&t=2000000000&x=1&x=2"
			var resolverRequests atomic.Int32
			resolver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				resolverRequests.Add(1)
				if r.Method != http.MethodGet || r.UserAgent() != tt.ua || r.Header.Get("Range") != "bytes=0-1023" {
					t.Errorf("resolver request: method=%q UA=%q Range=%q", r.Method, r.UserAgent(), r.Header.Get("Range"))
				}
				force := r.URL.Query()["force"]
				if tt.qms {
					if len(force) != 1 || force[0] != "1" {
						t.Errorf("force values = %v, want exactly [1]", force)
					}
					w.Header().Set("Location", target)
					w.WriteHeader(tt.status)
					return
				}
				if len(force) != 0 {
					t.Errorf("third-party resolver received force=%v", force)
				}
				if r.URL.Path != "/next" {
					w.Header().Set("Location", "/next")
				} else {
					w.Header().Set("Location", target)
				}
				w.WriteHeader(http.StatusFound)
			}))
			defer resolver.Close()

			rec, output := runSTRMRedirectTest(t, resolver.URL+tt.path, tt.ua)
			if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != target {
				t.Fatalf("player response: status=%d Location=%q, want 307 and unmodified %q", rec.Code, rec.Header().Get("Location"), target)
			}
			wantCDNRequests, wantResolverRequests, wantStatus := int32(1), int32(2), http.StatusPartialContent
			if tt.qms {
				wantCDNRequests, wantResolverRequests, wantStatus = 0, 1, tt.status
				if strings.Contains(output, resolver.URL+tt.path) || strings.Contains(output, target) {
					t.Fatalf("QMS outer redirect repeated long links: %s", output)
				}
			} else if !strings.Contains(output, "获取最终重定向链接成功") {
				t.Fatalf("third-party resolution log missing: %s", output)
			}
			if cdnRequests.Load() != wantCDNRequests || resolverRequests.Load() != wantResolverRequests {
				t.Fatalf("requests: CDN=%d resolver=%d, want CDN=%d resolver=%d", cdnRequests.Load(), resolverRequests.Load(), wantCDNRequests, wantResolverRequests)
			}
			for _, field := range []string{
				`文件="影片 +%2F.mkv"`, `UA="` + tt.ua + `"`, fmt.Sprintf("接口状态=%d", wantStatus), "跳转状态=307", "目标域名=127.0.0.1",
			} {
				if !strings.Contains(output, field) {
					t.Errorf("missing log field %q: %s", field, output)
				}
			}
		})
	}
}

func TestRedirect2OpenlistLinkQMS115Failures(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		location   string
		wantStatus int
	}{
		{"non-redirect success", http.StatusOK, "valid", http.StatusOK},
		{"upstream error", http.StatusForbidden, "valid", http.StatusForbidden},
		{"missing location", http.StatusFound, "", http.StatusFound},
		{"relative location", http.StatusFound, "/movie.mkv", http.StatusFound},
		{"scheme-relative location", http.StatusFound, "//cdn.invalid/movie.mkv", http.StatusFound},
		{"non-HTTP location", http.StatusFound, "ftp://cdn.invalid/movie.mkv", http.StatusFound},
		{"missing host", http.StatusFound, "https:///movie.mkv", http.StatusFound},
		{"port without host", http.StatusFound, "https://:443/movie.mkv", http.StatusFound},
		{"malformed Location rejected by HTTP client", http.StatusFound, "https://cdn.invalid/%zz", 0},
		{"malformed scheme-relative Location", http.StatusFound, "//private-user:private-pass@cdn.invalid/%zz", 0},
		{"network failure", 0, "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cdnRequests atomic.Int32
			cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				cdnRequests.Add(1)
			}))
			defer cdn.Close()
			location := tt.location
			if location == "valid" {
				location = cdn.URL + "/movie.mkv"
			}
			resolver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", location)
				w.WriteHeader(tt.status)
			}))
			defer resolver.Close()
			if tt.status == 0 {
				resolver.Close()
			}
			origin := resolver.URL + "/115/newurl?pickcode=test&force=0"
			rec, output := runSTRMRedirectTest(t, origin, "Yamby/2.1.0.8")
			want := resolver.URL + "/115/newurl?force=1&pickcode=test"
			if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != want {
				t.Fatalf("fallback: status=%d Location=%q, want 307 and %q", rec.Code, rec.Header().Get("Location"), want)
			}
			if cdnRequests.Load() != 0 {
				t.Fatalf("CDN requests = %d, want 0", cdnRequests.Load())
			}
			if !strings.Contains(output, "QMediaSync 115 取链失败，回退原始链接") || !strings.Contains(output, fmt.Sprintf("接口状态=%d", tt.wantStatus)) {
				t.Fatalf("missing truthful fallback log: %s", output)
			}
			if strings.Contains(output, "获取最终重定向链接成功") || strings.Contains(output, "http://") || strings.Contains(output, "https://") {
				t.Fatalf("unexpected success or repeated long URL in failure log: %s", output)
			}
			if strings.Contains(output, "private-user") || strings.Contains(output, "private-pass") {
				t.Fatalf("invalid Location credentials escaped into logs: %s", output)
			}
		})
	}
}

func TestGetFinalRedirectLinkClosesQMSResponseBody(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusOK} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			closed := make(chan struct{})
			release := make(chan struct{})
			resolver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "1024")
				w.Header().Set("Location", "https://cdn.invalid/movie.mkv")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "unfinished body")
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					close(closed)
				case <-release:
				}
			}))
			defer resolver.Close()
			defer close(release)
			session := newTestSession(t)
			session.getFinalRedirectLink(context.Background(), resolver.URL+"/115/newurl?pickcode=test", make(http.Header), "")
			select {
			case <-closed:
			case <-time.After(3 * time.Second):
				t.Fatal("resolver body was not closed")
			}
		})
	}
}

func TestRedirectCacheExpiresAt(t *testing.T) {
	now := time.Unix(1800000000, 0)
	for _, tt := range []struct {
		name string
		url  string
		qms  bool
		want time.Time
	}{
		{name: "签名剩余六分钟", url: "https://cdn.invalid/file?t=1800000360", qms: true, want: now.Add(time.Minute)},
		{name: "十分钟上限", url: "https://cdn.invalid/file?t=1800003600", qms: true, want: now.Add(10 * time.Minute)},
		{name: "恰好进入安全窗口", url: "https://cdn.invalid/file?t=1800000300", qms: true},
		{name: "签名已过期", url: "https://cdn.invalid/file?t=1799999999", qms: true},
		{name: "缺少期限", url: "https://cdn.invalid/file", qms: true},
		{name: "空期限", url: "https://cdn.invalid/file?t=", qms: true},
		{name: "错误期限", url: "https://cdn.invalid/file?t=invalid", qms: true},
		{name: "负数期限", url: "https://cdn.invalid/file?t=-1", qms: true},
		{name: "期限溢出", url: "https://cdn.invalid/file?t=9223372036854775808", qms: true},
		{name: "重复期限", url: "https://cdn.invalid/file?t=1800000360&t=1800003600", qms: true},
		{name: "损坏查询参数", url: "https://cdn.invalid/file?t=1800000360&x=%zz", qms: true},
		{name: "识别第三方返回的115域名", url: "https://cdn.115cdn.net/file?t=1800000360", want: now.Add(time.Minute)},
		{name: "115根域名无期限", url: "https://115cdn.net/file"},
		{name: "其他服务保留原上限", url: "https://cdn.invalid/file?t=invalid", want: now.Add(10 * time.Minute)},
		{name: "相似域名不是115", url: "https://evil115cdn.net/file?t=1800000360", want: now.Add(10 * time.Minute)},
		{name: "非HTTP地址", url: "ftp://cdn.invalid/file?t=1800000360", qms: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := redirectCacheExpiresAt(tt.url, tt.qms, now); !got.Equal(tt.want) {
				t.Fatalf("缓存截止时间 = %v，期望 %v", got, tt.want)
			}
		})
	}
}

// 缓存联调经过实际 STRM 解析器与缓存中间件，CDN 只记录是否被意外跟随访问。
func TestRedirect2OpenlistLinkCacheSeparatesUA(t *testing.T) {
	var cdnRequests, resolverRequests atomic.Int32
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnRequests.Add(1)
	}))
	defer cdn.Close()
	expires := time.Now().Add(6 * time.Minute).Unix()
	linkForUA := func(ua string) string {
		return fmt.Sprintf("%s/movie.mkv?t=%d&f=1&c=2&ua=%s", cdn.URL, expires, url.QueryEscape(ua))
	}
	resolver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resolverRequests.Add(1)
		if r.Header.Get("Range") != "bytes=0-1023" || r.URL.Query().Get("force") != "1" {
			t.Errorf("取链请求被改写：Range=%q query=%q", r.Header.Get("Range"), r.URL.RawQuery)
		}
		w.Header().Set("Location", linkForUA(r.UserAgent()))
		w.WriteHeader(http.StatusFound)
	}))
	defer resolver.Close()
	router, _, session := newSTRMRedirectTestRouter(t, resolver.URL+"/115/newurl?pickcode=test", true)
	cacheID := t.TempDir()
	for i, ua := range []string{"Player/1.2", "Player/2.1", "Player/1.2", "Player/2.1"} {
		rec := serveCachedSTRMRedirect(t, router, cacheID, ua)
		if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != linkForUA(ua) {
			t.Fatalf("UA %s 取得了错误的跳转：status=%d Location=%q", ua, rec.Code, rec.Header().Get("Location"))
		}
		if got := rec.Result().Header.Get(cache.HeaderKeyExpired); got != "" {
			t.Fatalf("客户端响应不得泄露内部缓存头 %s=%q", cache.HeaderKeyExpired, got)
		}
		if i < 2 {
			cacheReq := httptest.NewRequest(http.MethodGet, "/Videos/movie/stream?MediaSourceId=ms&api_key=test&case="+url.QueryEscape(cacheID), nil)
			cacheReq.Header.Set("User-Agent", ua)
			cacheReq.Header.Set("Range", "bytes=0-1023")
			rc, ok := session.Cache.GetRequestCache(cacheReq)
			if !ok {
				t.Fatalf("UA %s 未写入响应缓存", ua)
			}
			deadline, err := strconv.ParseInt(rc.Header(cache.HeaderKeyExpired), 10, 64)
			if err != nil || deadline != time.Unix(expires, 0).Add(-5*time.Minute).UnixMilli() {
				t.Fatalf("六分钟签名没有传递一分钟缓存截止时间：%d，错误=%v", deadline, err)
			}
		}
	}
	if resolverRequests.Load() != 2 || cdnRequests.Load() != 0 {
		t.Fatalf("缓存命中或纯跳转异常：resolver=%d CDN=%d", resolverRequests.Load(), cdnRequests.Load())
	}
}

func TestRedirect2OpenlistLinkCacheExpiresBeforeSignature(t *testing.T) {
	var resolverRequests atomic.Int32
	expires := time.Now().Add(5*time.Minute + 3*time.Second).Unix()
	resolver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := resolverRequests.Add(1)
		w.Header().Set("Location", fmt.Sprintf("https://cdn.invalid/movie.mkv?t=%d&attempt=%d", expires, attempt))
		w.WriteHeader(http.StatusFound)
	}))
	defer resolver.Close()
	router, _, _ := newSTRMRedirectTestRouter(t, resolver.URL+"/115/url/movie.mkv?pickcode=test", true)
	cacheID := t.TempDir()
	first := serveCachedSTRMRedirect(t, router, cacheID, "ExpiryPlayer")
	second := serveCachedSTRMRedirect(t, router, cacheID, "ExpiryPlayer")
	if first.Code != http.StatusTemporaryRedirect || second.Header().Get("Location") != first.Header().Get("Location") || resolverRequests.Load() != 1 {
		t.Fatal("到期前应复用同一条签名链接")
	}
	deadline := time.Unix(expires, 0).Add(-5 * time.Minute)
	// 只等当前链接进入五分钟安全窗口，不依赖十秒一次的后台清理。
	time.Sleep(time.Until(deadline.Add(time.Millisecond)))
	third := serveCachedSTRMRedirect(t, router, cacheID, "ExpiryPlayer")
	if third.Code != http.StatusTemporaryRedirect || resolverRequests.Load() != 2 || third.Header().Get("Location") == first.Header().Get("Location") {
		t.Fatal("缓存到期后必须立即重新解析")
	}
	serveCachedSTRMRedirect(t, router, cacheID, "ExpiryPlayer")
	if resolverRequests.Load() != 3 {
		t.Fatal("重新解析得到的安全窗口内链接不能再次缓存")
	}
}

func TestRedirect2OpenlistLinkDoesNotCacheUnusableResolution(t *testing.T) {
	for _, tt := range []struct {
		name   string
		query  string
		status int
	}{
		{name: "无签名期限", status: http.StatusFound},
		{name: "无效签名期限", query: "t=invalid", status: http.StatusFound},
		{name: "已进入安全窗口", query: fmt.Sprintf("t=%d", time.Now().Add(4*time.Minute).Unix()), status: http.StatusFound},
		{name: "非跳转成功回退", query: "t=2000000000", status: http.StatusOK},
		{name: "取链失败回退", query: "t=2000000000", status: http.StatusForbidden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			resolver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "https://cdn.invalid/movie.mkv?"+tt.query)
				w.WriteHeader(tt.status)
			}))
			defer resolver.Close()
			router, _, _ := newSTRMRedirectTestRouter(t, resolver.URL+"/115/newurl?pickcode=test", true)
			cacheID := t.TempDir()
			for range 2 {
				rec := serveCachedSTRMRedirect(t, router, cacheID, "RetryPlayer")
				if rec.Code != http.StatusTemporaryRedirect {
					t.Fatalf("跳转状态 = %d", rec.Code)
				}
				if tt.status != http.StatusFound && rec.Header().Get("Location") != resolver.URL+"/115/newurl?force=1&pickcode=test" {
					t.Fatal("取链失败应回退同一个强制直链接口")
				}
			}
			if calls.Load() != 2 {
				t.Fatalf("没有可信有效期或取链失败仍被缓存：解析次数=%d", calls.Load())
			}
		})
	}
}

// 每轮测试使用独立的 cacheID，同一轮的请求复用该标识以验证缓存命中。
func serveCachedSTRMRedirect(t *testing.T, router *gin.Engine, cacheID, ua string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/Videos/movie/stream?MediaSourceId=ms&api_key=test&case="+url.QueryEscape(cacheID), nil)
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Range", "bytes=0-1023")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func newSTRMRedirectTestRouter(t *testing.T, source string, cached bool, handlers ...http.Handler) (*gin.Engine, *bytes.Buffer, *Session) {
	t.Helper()
	var output bytes.Buffer
	oldLogger, oldConfig, oldMode := helpers.AppLogger, config.C, gin.Mode()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&output, "", 0)}
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() {
		helpers.AppLogger, config.C = oldLogger, oldConfig
		gin.SetMode(oldMode)
	})
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"MediaSources": []any{map[string]any{
			"Id": "ms", "Path": source, "SupportsTranscoding": true, "TranscodingUrl": "/origin/transcode",
		}}})
	})
	if len(handlers) != 0 {
		handler = handlers[0]
	}
	origin := httptest.NewServer(handler)
	t.Cleanup(origin.Close)
	cacheConfig := &config.Cache{Enable: cached, Expired: "1h"}
	if err := cacheConfig.Init(); err != nil {
		t.Fatal(err)
	}
	config.C = &config.Config{Emby: &config.Emby{Host: origin.URL}, Cache: cacheConfig}
	session := newTestSession(t)
	router := gin.New()
	if cached {
		router.Use(cache.CacheableRouteMarker(), session.Cache.RequestCacher())
	}
	router.GET("/Videos/movie/stream", session.Redirect2OpenlistLink)
	return router, &output, session
}

func runSTRMRedirectTest(t *testing.T, source, ua string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	router, output, _ := newSTRMRedirectTestRouter(t, source, false)
	req := httptest.NewRequest(http.MethodGet, "/Videos/movie/stream?MediaSourceId=ms&api_key=test", nil)
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Range", "bytes=0-1023")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec, output.String()
}

func TestRedirect2TranscodeMalformedHost(t *testing.T) {
	router, output, session := newSTRMRedirectTestRouter(t, "", false)
	config.C.Emby.ProxyErrorStrategy = config.PeStrategyReject
	router.GET("/master.m3u8", session.Redirect2Transcode)
	request := httptest.NewRequest(http.MethodGet, "/master.m3u8?template_id=test&openlist_path=movie&api_key=secret", nil)
	request.Host = "[::1"
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError || response.Header().Get("Location") != "" {
		t.Fatalf("invalid Host response = %d, %q", response.Code, response.Header().Get("Location"))
	}
	if strings.Contains(output.String(), "api_key=secret") {
		t.Fatal("logged credentials")
	}
}

func TestSTRMPlaybackLogsSharedAndResponseCacheHits(t *testing.T) {
	prevCache, prevSize := db.Cache.SwapInstance(freecache.NewCache(1<<20), 1<<20)
	oldLevel := helpers.ConfiguredLogLevel()
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	t.Cleanup(func() {
		db.Cache.SwapInstance(prevCache, prevSize)
		helpers.SetGlobalLogLevel(oldLevel)
	})
	var calls atomic.Int32
	resolver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "video/mp4")
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer resolver.Close()
	const ua = "Cached Player"
	raw := resolver.URL + "/movie.mkv?k=signature"
	router, output, session := newSTRMRedirectTestRouter(t, raw, true)
	header := http.Header{"User-Agent": {ua}}
	if _, _, _, ok := session.getFinalRedirectLink(t.Context(), raw, header, ""); !ok || calls.Load() != 1 {
		t.Fatal("cache miss did not resolve the source once")
	}
	if strings.Contains(output.String(), "播放请求命中缓存") {
		t.Fatal("cache miss was logged as a cache hit")
	}
	cacheID := t.TempDir()
	output.Reset()
	first := serveCachedSTRMRedirect(t, router, cacheID, ua)
	if first.Code != http.StatusTemporaryRedirect || first.Header().Get("Location") != raw || calls.Load() != 1 {
		t.Fatal("shared cache hit did not reuse the resolved address")
	}
	if got := output.String(); strings.Count(got, "播放请求命中缓存") != 1 ||
		!strings.Contains(got, "入口=Emby，缓存=第三方直链") || !strings.Contains(got, "Emby STRM 跳转") {
		t.Fatalf("missing or duplicate shared-cache INFO: %s", got)
	}
	output.Reset()
	second := serveCachedSTRMRedirect(t, router, cacheID, ua)
	if second.Code != first.Code || second.Header().Get("Location") != raw || calls.Load() != 1 {
		t.Fatal("response cache did not replay the redirect")
	}
	if got := output.String(); strings.Count(got, "播放请求命中缓存") != 1 ||
		!strings.Contains(got, "入口=Emby，缓存=播放跳转") || strings.Contains(got, "Emby STRM 跳转") {
		t.Fatalf("outer hit entered the inner handler or omitted its INFO: %s", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	output.Reset()
	session.getFinalRedirectLink(ctx, raw, header, "/Videos/movie/stream")
	if strings.Contains(output.String(), "播放请求命中缓存") || calls.Load() != 1 {
		t.Fatal("canceled cache read emitted playback INFO or made a request")
	}
}

func TestSTRMCacheHitLogsOnlyMediaStreams(t *testing.T) {
	prevCache, prevSize := db.Cache.SwapInstance(freecache.NewCache(1<<20), 1<<20)
	oldLevel := helpers.ConfiguredLogLevel()
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	t.Cleanup(func() {
		db.Cache.SwapInstance(prevCache, prevSize)
		helpers.SetGlobalLogLevel(oldLevel)
	})
	var calls atomic.Int32
	resolver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "video/mp4")
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer resolver.Close()
	const ua = "Cached Player"
	raw := resolver.URL + "/movie.mkv?k=signature"
	router, output, _ := newSTRMRedirectTestRouter(t, raw, false)
	serve := func(path string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, path+"?MediaSourceId=ms&api_key=test", nil)
		request.Header.Set("User-Agent", ua)
		request.Header.Set("Range", "bytes=0-1023")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	first := serve("/Videos/movie/stream")
	if first.Code != http.StatusTemporaryRedirect || first.Header().Get("Location") != raw || calls.Load() != 1 {
		t.Fatal("cache miss did not resolve the source once")
	}
	if strings.Contains(output.String(), "播放请求命中缓存") {
		t.Fatal("cache miss was logged as a playback cache hit")
	}
	for _, test := range []struct {
		name, path string
		want       int
	}{
		{"video", "/Videos/movie/stream", 1},
		{"prefixed video", "/emby/Videos/movie/stream.mp4", 1},
		{"audio", "/emby/Audio/music/universal.mp3", 1},
		{"download", "/Items/123/Download", 0},
		{"prefixed download", "/Emby/Items/123/download", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.path != "/Videos/movie/stream" {
				session := newTestSession(t)
				router.GET(test.path, session.Redirect2OpenlistLink)
			}
			output.Reset()
			response := serve(test.path)
			if response.Code != http.StatusTemporaryRedirect || response.Header().Get("Location") != raw || calls.Load() != 1 {
				t.Fatal("cached address was not adopted without another resolver request")
			}
			if got := strings.Count(output.String(), "播放请求命中缓存"); got != test.want {
				t.Fatalf("playback cache-hit INFO count = %d, want %d: %s", got, test.want, output.String())
			}
		})
	}
}

type trackingBody struct {
	io.Reader
	closes atomic.Int32
}

func (b *trackingBody) Close() error {
	b.closes.Add(1)
	return nil
}

func TestGetRequestMediaSourceIdOversizedRestoresBody(t *testing.T) {
	payload := strings.Repeat("a", https.MaxExtractReqBodyBytes+512)
	body := &trackingBody{Reader: strings.NewReader(payload)}
	req := httptest.NewRequest(http.MethodPost, "/emby/Items/1/PlaybackInfo", body)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req

	if got := getRequestMediaSourceId(c); got != "" {
		t.Fatalf("oversized body MediaSourceId = %q, want empty", got)
	}
	if body.closes.Load() != 0 {
		t.Fatalf("oversized body original Closer closed early: %d", body.closes.Load())
	}
	restored, err := io.ReadAll(c.Request.Body)
	if err != nil || string(restored) != payload {
		t.Fatalf("restored body mismatch: len=%d want=%d err=%v", len(restored), len(payload), err)
	}
	_ = c.Request.Body.Close()
	if body.closes.Load() != 1 {
		t.Fatalf("closing restored body did not close original: %d", body.closes.Load())
	}

	smallReq := httptest.NewRequest(http.MethodPost, "/emby/Items/1/PlaybackInfo", strings.NewReader(`{"MediaSourceId":"small-id"}`))
	smallCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	smallCtx.Request = smallReq
	if got := getRequestMediaSourceId(smallCtx); got != "small-id" {
		t.Fatalf("small body MediaSourceId = %q, want small-id", got)
	}
	restoredSmall, err := io.ReadAll(smallCtx.Request.Body)
	if err != nil || string(restoredSmall) != `{"MediaSourceId":"small-id"}` {
		t.Fatalf("small body not preserved: %q err=%v", restoredSmall, err)
	}
}

func TestRedirect2OpenlistLinkSanitizesOutboundSTRMHeaders(t *testing.T) {
	const (
		ua     = "SanitizePlayer/1.0"
		rng    = "bytes=0-1023"
		cookie = "auth_token=qms-auth-secret; csrf_token=qms-csrf-secret; emby_session=emby-cookie"
	)
	sensitiveHeaders := map[string]string{
		"Cookie":               cookie,
		"X-API-Key":            "qms-api-key-secret",
		"X-CSRF-Token":         "qms-csrf-header",
		"X-Restore-Receipt":    "qms-restore-receipt",
		"Authorization":        "Bearer media-auth-secret",
		"Proxy-Authorization":  "Basic proxy-secret",
		"X-Emby-Token":         "emby-token-secret",
		"X-Emby-Authorization": `MediaBrowser Token="emby-header-token"`,
	}

	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "QMS filename route", path: "/115/url/video.mkv?pickcode=test"},
		{name: "QMS legacy route", path: "/115/newurl?pickcode=test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var resolverCalls atomic.Int32
			resolver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				resolverCalls.Add(1)
				if r.UserAgent() != ua || r.Header.Get("Range") != rng {
					t.Errorf("出站必需头丢失：UA=%q Range=%q", r.UserAgent(), r.Header.Get("Range"))
				}
				for name := range sensitiveHeaders {
					if vals := r.Header.Values(name); len(vals) != 0 {
						t.Errorf("出站 STRM 取链泄露敏感头 %s=%v", name, vals)
					}
				}
				w.Header().Set("Location", "https://cdn.115cdn.net/movie.mkv?t=2000000000")
				w.WriteHeader(http.StatusFound)
			}))
			defer resolver.Close()

			router, _, session := newSTRMRedirectTestRouter(t, resolver.URL+tc.path, false)
			req := httptest.NewRequest(http.MethodGet, "/Videos/movie/stream?MediaSourceId=ms&api_key=test", nil)
			req.Header.Set("User-Agent", ua)
			req.Header.Set("Range", rng)
			for k, v := range sensitiveHeaders {
				req.Header.Set(k, v)
			}

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "https://cdn.115cdn.net/movie.mkv?t=2000000000" {
				t.Fatalf("STRM 重定向响应异常：status=%d Location=%q", rec.Code, rec.Header().Get("Location"))
			}
			// 验证入站请求头未被修改
			for k, want := range sensitiveHeaders {
				if got := req.Header.Get(k); got != want {
					t.Errorf("入站请求头 %s 被意外修改：got=%q want=%q", k, got, want)
				}
			}

			// 直接调用 getFinalRedirectLink 时同样必须脱敏且不修改入参 header
			directHeader := req.Header.Clone()
			finalLink, status, _, ok := session.getFinalRedirectLink(t.Context(), resolver.URL+tc.path, directHeader, "/Videos/movie/stream")
			if !ok || status != http.StatusFound || finalLink != "https://cdn.115cdn.net/movie.mkv?t=2000000000" {
				t.Fatalf("直接调用 getFinalRedirectLink 结果异常：ok=%v status=%d link=%q", ok, status, finalLink)
			}
			for k, want := range sensitiveHeaders {
				if got := directHeader.Get(k); got != want {
					t.Errorf("直接调用修改了传入 header %s：got=%q want=%q", k, got, want)
				}
			}
			if resolverCalls.Load() != 2 {
				t.Fatalf("resolver 调用次数 = %d，期望 2", resolverCalls.Load())
			}
		})
	}
}

func TestRedirect2OpenlistLinkResolvesLocalQMSInProcessWithoutLoopback(t *testing.T) {
	now := time.Now()
	t.Cleanup(configruntime.Reset)
	snap := configruntime.DefaultAppSettingsSnapshot()
	snap.StrmDefaults.StrmBaseURL = "http://127.0.0.1:12333"
	configruntime.Publish(snap)

	var resolve115Calls, resolveOLCalls, resolveBDCalls atomic.Int32
	directSvc := playback.NewDirectLinkService(playback.DirectLinkOptions{
		DisableSharedCache: true,
		Settings:           func() playback.DirectLinkSettings { return playback.DirectLinkSettings{} },
		AccountLoader: func(_ context.Context, req playback.DirectLinkRequest) (*models.Account, error) {
			switch req.SourceType {
			case models.SourceType115:
				return &models.Account{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceType115, UserId: "u115"}, nil
			case models.SourceTypeOpenList:
				return &models.Account{BaseModel: models.BaseModel{ID: 2}, SourceType: models.SourceTypeOpenList, UserId: "uol"}, nil
			case models.SourceTypeBaiduPan:
				return &models.Account{BaseModel: models.BaseModel{ID: 3}, SourceType: models.SourceTypeBaiduPan, UserId: "ubd", Token: "bd-secret"}, nil
			default:
				return nil, playback.ErrDirectLinkAccountNotFound
			}
		},
		Resolve115: func(_ context.Context, _ *models.Account, pickCode, ua string) (string, error) {
			resolve115Calls.Add(1)
			return fmt.Sprintf("https://cdn.115cdn.net/%s.mkv?t=%d&ua=%s", pickCode, now.Add(time.Hour).Unix(), url.QueryEscape(ua)), nil
		},
		ResolveOpenList: func(_ context.Context, _ *models.Account, remotePath string) (string, error) {
			resolveOLCalls.Add(1)
			return "https://openlist.example/d" + remotePath, nil
		},
		ResolveBaiduPan: func(_ context.Context, _ *models.Account, fsID string) (string, error) {
			resolveBDCalls.Add(1)
			return "https://d.pcs.baidu.com/file/" + fsID, nil
		},
	})

	oldConfig, oldMode := config.C, gin.Mode()
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() {
		config.C = oldConfig
		gin.SetMode(oldMode)
	})

	runCase := func(t *testing.T, strmSource string) *httptest.ResponseRecorder {
		t.Helper()
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"MediaSources": []any{map[string]any{
				"Id": "ms", "Path": strmSource,
			}}})
		}))
		t.Cleanup(origin.Close)
		cacheConfig := &config.Cache{Enable: false, Expired: "1h"}
		_ = cacheConfig.Init()
		config.C = &config.Config{Emby: &config.Emby{Host: origin.URL}, Cache: cacheConfig}

		client := https.NewClient(https.ClientOptions{})
		t.Cleanup(client.CloseIdleConnections)
		store := cache.NewStore(time.Hour)
		session := NewSession(SessionOptions{
			Origin:     origin.URL,
			Client:     client,
			Cache:      store.NewScope(),
			DirectLink: directSvc,
		})
		t.Cleanup(func() {
			session.Close()
			_ = store.Stop(context.Background())
		})

		router := gin.New()
		router.GET("/Videos/movie/stream", session.Redirect2OpenlistLink)
		req := httptest.NewRequest(http.MethodGet, "/Videos/movie/stream?MediaSourceId=ms&api_key=test", nil)
		req.Header.Set("User-Agent", "EmbyInProcess/1.0")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. 115 走进程内 DirectLinkService（无需监听 127.0.0.1:12333）
	rec115 := runCase(t, "http://127.0.0.1:12333/115/url/demo.mkv?pickcode=pc1&userid=u115&force=0")
	if rec115.Code != http.StatusTemporaryRedirect || !strings.HasPrefix(rec115.Header().Get("Location"), "https://cdn.115cdn.net/pc1.mkv?") ||
		!strings.Contains(rec115.Header().Get("Location"), "EmbyInProcess") {
		t.Fatalf("Emby 302 115 进程内取链异常：status=%d loc=%q", rec115.Code, rec115.Header().Get("Location"))
	}

	// 2. OpenList 走进程内 DirectLinkService
	recOL := runCase(t, "http://127.0.0.1:12333/openlist/url?account_id=2&path=%2Ffilm%2Fdemo.mkv")
	if recOL.Code != http.StatusTemporaryRedirect || recOL.Header().Get("Location") != "https://openlist.example/d/film/demo.mkv" {
		t.Fatalf("Emby 302 OpenList 进程内取链异常：status=%d loc=%q", recOL.Code, recOL.Header().Get("Location"))
	}

	// 3. 百度网盘标记需要本地代理，平滑回落 /original（零 HTTP 回环）
	recBD := runCase(t, "http://127.0.0.1:12333/baidupan/url/demo.mkv?pickcode=654321&userid=ubd")
	if recBD.Code != http.StatusTemporaryRedirect || !strings.HasPrefix(recBD.Header().Get("Location"), "/Videos/movie/original?") {
		t.Fatalf("Emby 302 百度网盘代理回源异常：status=%d loc=%q", recBD.Code, recBD.Header().Get("Location"))
	}

	if resolve115Calls.Load() != 1 || resolveOLCalls.Load() != 1 || resolveBDCalls.Load() != 1 {
		t.Fatalf("进程内解析计数异常：115=%d ol=%d bd=%d", resolve115Calls.Load(), resolveOLCalls.Load(), resolveBDCalls.Load())
	}
}

func TestRedirect2OpenlistLinkSyncPathCustomSubpathResolvesInProcessWithoutLoopback(t *testing.T) {
	now := time.Now()
	t.Cleanup(configruntime.Reset)
	// 全局 StrmBaseURL 与同步目录自定义子路径 StrmBaseUrl 域名和路径完全不同。
	snap := configruntime.DefaultAppSettingsSnapshot()
	snap.StrmDefaults.StrmBaseURL = "http://192.168.1.10:12333"
	configruntime.Publish(snap)

	var resolve115Calls, resolveOLCalls, resolveBDCalls atomic.Int32
	directSvc := playback.NewDirectLinkService(playback.DirectLinkOptions{
		DisableSharedCache: true,
		Settings:           func() playback.DirectLinkSettings { return playback.DirectLinkSettings{} },
		AccountLoader: func(_ context.Context, req playback.DirectLinkRequest) (*models.Account, error) {
			switch req.SourceType {
			case models.SourceType115:
				return &models.Account{BaseModel: models.BaseModel{ID: 11}, SourceType: models.SourceType115, UserId: "u115"}, nil
			case models.SourceTypeOpenList:
				return &models.Account{BaseModel: models.BaseModel{ID: 12}, SourceType: models.SourceTypeOpenList, UserId: "uol"}, nil
			case models.SourceTypeBaiduPan:
				return &models.Account{BaseModel: models.BaseModel{ID: 13}, SourceType: models.SourceTypeBaiduPan, UserId: "ubd", Token: "bd-secret"}, nil
			default:
				return nil, playback.ErrDirectLinkAccountNotFound
			}
		},
		Resolve115: func(_ context.Context, _ *models.Account, pickCode, ua string) (string, error) {
			resolve115Calls.Add(1)
			return fmt.Sprintf("https://cdn.115cdn.net/%s.mkv?t=%d&ua=%s", pickCode, now.Add(time.Hour).Unix(), url.QueryEscape(ua)), nil
		},
		ResolveOpenList: func(_ context.Context, _ *models.Account, remotePath string) (string, error) {
			resolveOLCalls.Add(1)
			return "https://openlist.example/d" + remotePath, nil
		},
		ResolveBaiduPan: func(_ context.Context, _ *models.Account, fsID string) (string, error) {
			resolveBDCalls.Add(1)
			return "https://d.pcs.baidu.com/file/" + fsID, nil
		},
	})

	oldConfig, oldMode := config.C, gin.Mode()
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() {
		config.C = oldConfig
		gin.SetMode(oldMode)
	})

	var loopbackHits atomic.Int32
	trustedFn := func(u *url.URL) ([]string, bool) {
		if u != nil && strings.EqualFold(u.Hostname(), "nas.example.com") && u.Scheme == "https" {
			return []string{"/qms"}, true
		}
		return playback.ConfiguredQMSOriginPrefixes(u)
	}

	runCase := func(t *testing.T, strmSource string) *httptest.ResponseRecorder {
		t.Helper()
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"MediaSources": []any{map[string]any{
				"Id": "ms", "Path": strmSource,
			}}})
		}))
		t.Cleanup(origin.Close)

		cacheConfig := &config.Cache{Enable: false, Expired: "1h"}
		_ = cacheConfig.Init()
		config.C = &config.Config{Emby: &config.Emby{Host: origin.URL}, Cache: cacheConfig}

		baseTransport := http.DefaultTransport
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if strings.EqualFold(req.URL.Hostname(), "nas.example.com") {
					loopbackHits.Add(1)
					return nil, fmt.Errorf("unexpected HTTP loopback to %s", req.URL.String())
				}
				return baseTransport.RoundTrip(req)
			}),
		}
		store := cache.NewStore(time.Hour)
		session := NewSession(SessionOptions{
			Origin:                origin.URL,
			Client:                client,
			Cache:                 store.NewScope(),
			DirectLink:            directSvc,
			TrustedInternalOrigin: trustedFn,
		})
		t.Cleanup(func() {
			session.Close()
			_ = store.Stop(context.Background())
		})

		// 同时验证默认预加载装配能识别自定义子路径前缀。
		preloadURL := "https://nas.example.com/qms/115/url/demo.mkv?pickcode=pc-sub&userid=u115&force=0"
		if acc := session.preload.options.Account(preloadURL); acc.Provider != string(models.SourceType115) || acc.UserID != "u115" {
			t.Fatalf("预加载账号提示未保留子路径前缀：%+v", acc)
		}
		if id, run, ok := session.preload.options.Resolve(preloadURL, "EmbySubpath/1.0", true); !ok || id == "" || run == nil {
			t.Fatalf("预加载解析器未保留子路径前缀：ok=%v id=%q", ok, id)
		}

		router := gin.New()
		router.GET("/Videos/movie/stream", session.Redirect2OpenlistLink)
		req := httptest.NewRequest(http.MethodGet, "/Videos/movie/stream?MediaSourceId=ms&api_key=test", nil)
		req.Header.Set("User-Agent", "EmbySubpath/1.0")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	rec115 := runCase(t, "https://nas.example.com/qms/115/url/demo.mkv?pickcode=pc-sub&userid=u115&force=0")
	if rec115.Code != http.StatusTemporaryRedirect || !strings.HasPrefix(rec115.Header().Get("Location"), "https://cdn.115cdn.net/pc-sub.mkv?") {
		t.Fatalf("自定义子路径 115 进程内取链失败：status=%d loc=%q", rec115.Code, rec115.Header().Get("Location"))
	}

	recOL := runCase(t, "https://nas.example.com/qms/openlist/url?account_id=12&path=%2Ffilm%2Fsub.mkv")
	if recOL.Code != http.StatusTemporaryRedirect || recOL.Header().Get("Location") != "https://openlist.example/d/film/sub.mkv" {
		t.Fatalf("自定义子路径 OpenList 进程内取链失败：status=%d loc=%q", recOL.Code, recOL.Header().Get("Location"))
	}

	recBD := runCase(t, "https://nas.example.com/qms/baidupan/url/demo.mkv?pickcode=778899&userid=ubd")
	if recBD.Code != http.StatusTemporaryRedirect || !strings.HasPrefix(recBD.Header().Get("Location"), "/Videos/movie/original?") {
		t.Fatalf("自定义子路径百度网盘代理回源失败：status=%d loc=%q", recBD.Code, recBD.Header().Get("Location"))
	}

	if loopbackHits.Load() != 0 {
		t.Fatalf("自定义子路径 SyncPath StrmBaseUrl 仍触发了 %d 次 HTTP 自回环", loopbackHits.Load())
	}
	if resolve115Calls.Load() != 1 || resolveOLCalls.Load() != 1 || resolveBDCalls.Load() != 1 {
		t.Fatalf("进程内解析计数异常：115=%d ol=%d bd=%d", resolve115Calls.Load(), resolveOLCalls.Load(), resolveBDCalls.Load())
	}
}

func TestGetFinalRedirectLinkRedactsSignedQueryAndUserinfo(t *testing.T) {
	oldAppLogger := helpers.AppLogger
	oldLogLevel := helpers.ConfiguredLogLevel()
	t.Cleanup(func() {
		helpers.AppLogger = oldAppLogger
		helpers.SetGlobalLogLevel(oldLogLevel)
	})
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	var logBuf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}

	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer cdn.Close()

	finalSigned := cdn.URL + "/video/clip.mkv?sign=final-sign-secret&auth_key=final-auth-secret&X-Amz-Signature=final-amz-secret"
	resolver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Location", finalSigned)
		w.WriteHeader(http.StatusFound)
	}))
	defer resolver.Close()

	parsedResolver, err := url.Parse(resolver.URL)
	if err != nil {
		t.Fatal(err)
	}
	originSigned := resolver.URL + "/ok?sign=origin-sign-secret&auth_key=origin-auth-secret"
	failWithCreds := fmt.Sprintf("http://bob:fail-pass-secret@%s/fail?sign=fail-sign-secret&X-Amz-Signature=fail-amz-secret", parsedResolver.Host)

	session := &Session{Client: resolver.Client()}
	gotURL, _, _, resolved := session.getFinalRedirectLink(t.Context(), originSigned, http.Header{"User-Agent": {"TestUA/1.0"}}, "/Videos/1/stream")
	if !resolved || gotURL != finalSigned {
		t.Fatalf("getFinalRedirectLink success mismatch: resolved=%v got=%q", resolved, gotURL)
	}
	_, _, _, failedResolved := session.getFinalRedirectLink(t.Context(), failWithCreds, http.Header{"User-Agent": {"TestUA/1.0"}}, "/Videos/1/stream")
	if failedResolved {
		t.Fatal("expected failure on invalid/failing origin")
	}

	logged := logBuf.String()
	if !strings.Contains(logged, "获取最终重定向链接成功") {
		t.Fatalf("缺少期望的成功日志前缀：%s", logged)
	}
	if !strings.Contains(logged, "获取最终重定向链接失败") {
		t.Fatalf("缺少期望的失败日志前缀：%s", logged)
	}
	for _, secret := range []string{
		"origin-sign-secret", "origin-auth-secret",
		"final-sign-secret", "final-auth-secret", "final-amz-secret",
		"fail-pass-secret", "fail-sign-secret", "fail-amz-secret",
	} {
		if strings.Contains(logged, secret) {
			t.Fatalf("日志泄露了签名参数或凭据 %q：%s", secret, logged)
		}
	}
}

func TestRedirect2OpenlistLinkCaseInsensitiveStreamAndFallbackProxy(t *testing.T) {
	var playbackInfoHits atomic.Int32
	var originOriginalHits atomic.Int32
	origin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Items/123/PlaybackInfo", "/emby/Items/123/PlaybackInfo":
			playbackInfoHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaSources": []any{map[string]any{"Id": "ms", "Path": "/media/local.mkv"}},
			})
		case "/emby/Videos/123/original":
			originOriginalHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "origin-stream-data")
		default:
			http.NotFound(w, r)
		}
	})
	_, _, session := newSTRMRedirectTestRouter(t, "/media/local.mkv", false, origin)

	router := gin.New()
	router.GET("/emby/Videos/123/Stream", session.Redirect2OpenlistLink)
	router.GET("/emby/Videos/123/Universal.mkv", session.Redirect2OpenlistLink)
	router.GET("/emby/Videos/123/original", session.Redirect2OpenlistLink)

	t.Run("pascal_case_Stream_rewrites_to_original_preserving_query", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/emby/Videos/123/Stream?MediaSourceId=ms&Static=true&api_key=test", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusTemporaryRedirect {
			t.Fatalf("status = %d, want 307", rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "/emby/Videos/123/original?MediaSourceId=ms&Static=true&api_key=test" {
			t.Fatalf("Location = %q, want case-insensitive rewrite to original", got)
		}
	})

	t.Run("pascal_case_Universal_with_ext_rewrites_to_original", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/emby/Videos/123/Universal.mkv?MediaSourceId=ms&api_key=test", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusTemporaryRedirect {
			t.Fatalf("status = %d, want 307", rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "/emby/Videos/123/original.mkv?MediaSourceId=ms&api_key=test" {
			t.Fatalf("Location = %q, want rewrite to original.mkv", got)
		}
	})

	t.Run("unchanged_path_proxies_origin_instead_of_307_loop", func(t *testing.T) {
		beforePlayback := playbackInfoHits.Load()
		req := httptest.NewRequest(http.MethodGet, "/emby/Videos/123/original?MediaSourceId=ms&stream=1&api_key=test", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != "origin-stream-data" {
			t.Fatalf("未变化的路径应直接回源避免 307 死循环：status=%d loc=%q body=%q", rec.Code, rec.Header().Get("Location"), rec.Body.String())
		}
		if playbackInfoHits.Load() <= beforePlayback {
			t.Fatal("测试用例未经过 PlaybackInfo 本地媒体回源分支")
		}
		if originOriginalHits.Load() != 1 {
			t.Fatalf("期望回源 1 次，实际 %d 次", originOriginalHits.Load())
		}
	})
}

func TestRedirect2OpenlistLinkProxy115WarnLogRedactsTicketAndURL(t *testing.T) {
	const (
		proxyTicket = "proxy-ticket-secret-111"
		cdnSign     = "proxy-sign-secret-222"
		cdnAuth     = "proxy-auth-secret-333"
		cdnAmz      = "proxy-amz-secret-444"
		proxyPass   = "proxy-pass-secret-555"
	)
	resolver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := fmt.Sprintf(
			"http://alice:%s@qms.local:12333/proxy-115?baidupan=1&ticket=%s&url=%s",
			proxyPass,
			proxyTicket,
			url.QueryEscape(fmt.Sprintf("https://cdn.example/f.mkv?sign=%s&auth_key=%s&X-Amz-Signature=%s", cdnSign, cdnAuth, cdnAmz)),
		)
		w.Header().Set("Location", target)
		w.WriteHeader(http.StatusFound)
	}))
	defer resolver.Close()

	strmURL := fmt.Sprintf("%s/115/newurl?pickcode=test&sign=%s", resolver.URL, cdnSign)
	router, _, _ := newSTRMRedirectTestRouter(t, strmURL, false)

	oldAppLogger := helpers.AppLogger
	oldLogLevel := helpers.ConfiguredLogLevel()
	t.Cleanup(func() {
		helpers.AppLogger = oldAppLogger
		helpers.SetGlobalLogLevel(oldLogLevel)
	})
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	var logBuf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/Videos/movie/stream?MediaSourceId=ms&api_key=test", nil)
	router.ServeHTTP(rec, req)

	logged := logBuf.String()
	if !strings.Contains(logged, "http://qms.local:12333/proxy-115") {
		t.Fatalf("期望 WARN 日志保留去敏后的 /proxy-115 路径，实际：%s", logged)
	}
	for _, secret := range []string{
		proxyTicket, cdnSign, cdnAuth, cdnAmz, proxyPass,
		"ticket=", "url=", "sign=", "auth_key=", "X-Amz-Signature=",
	} {
		if strings.Contains(logged, secret) {
			t.Fatalf("proxy-115 WARN 日志泄露了敏感参数 %q：%s", secret, logged)
		}
	}
}
