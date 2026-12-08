package emby

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/models"
	"qmediasync/internal/proxy/emby302/constant"
)

func TestProxyCustomJsWaitsForEmby(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("需要 Node.js 执行自定义脚本行为测试")
	}

	assets := NewCustomAssetsStore(t.Context(), []models.CustomAssetItem{
		{
			Name:      "first.js",
			Kind:      models.CustomAssetKindInline,
			Content:   `events.push("first"); throw new Error("expected script failure");`,
			Enabled:   true,
			AssetType: models.CustomAssetTypeJS,
		},
		{
			Name: "second.js",
			Kind: models.CustomAssetKindInline,
			Content: `"use strict";
var ApiClient = "local";
events.push(this === undefined ? "second" : "wrong scope");`,
			Enabled:   true,
			AssetType: models.CustomAssetTypeJS,
		},
		{
			Name:      "disabled.js",
			Kind:      models.CustomAssetKindInline,
			Content:   `events.push("disabled-must-not-run");`,
			Enabled:   false,
			AssetType: models.CustomAssetTypeJS,
		},
	})
	session := &Session{assets: assets}

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/custom.js", nil)
	session.ProxyCustomJs(ctx)

	const checkScript = `
const assert = require('node:assert/strict');
const source = require('node:fs').readFileSync(0, 'utf8');
const vm = require('node:vm');
const state = process.argv[1];
const timers = [];
const events = [];
const errors = [];
const sandbox = {
  events,
  console: { error: (...args) => errors.push(args) },
  setTimeout(callback, delay) {
    assert.equal(delay, 100);
    timers.push(callback);
  }
};
if (state !== 'undefined') sandbox.ApiClient = state === 'null' ? null : {};
vm.runInNewContext(source, sandbox, { timeout: 1000 });
if (state !== 'ready') {
  assert.deepEqual(events, [], 'scripts must wait for ApiClient');
  assert.equal(errors.length, 0);
  assert.equal(timers.length, 2);
  timers.splice(0).forEach(callback => callback());
  assert.deepEqual(events, [], 'polling must keep waiting while ApiClient is unavailable');
  assert.equal(timers.length, 2);
  sandbox.ApiClient = {};
  timers.splice(0).forEach(callback => callback());
}
assert.deepEqual(events, ['first', 'second'], 'each script must execute once in its own scope');
assert.equal(errors.length, 1, 'one script failure must not prevent another script');
assert.equal(errors[0][1].message, 'expected script failure');
assert.equal(timers.length, 0, 'ready scripts must stop polling');
`
	for _, state := range []string{"undefined", "null", "ready"} {
		t.Run(state, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(
				ctx,
				node,
				"-e",
				checkScript,
				state,
			)
			cmd.Stdin = strings.NewReader(recorder.Body.String())
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("自定义脚本行为验证失败: %v\n%s", err, output)
			}
		})
	}
}

func TestCustomAssetsStoreInlineNeverFetchesURLAndEnforcesSizeLimit(t *testing.T) {
	var hits atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/ok.js":
			_, _ = io.WriteString(w, "window.remoteOK = true;")
		case "/ok.css":
			_, _ = io.WriteString(w, "body { color: green; }")
		case "/too-big.js":
			_, _ = w.Write([]byte(strings.Repeat("a", int(maxRemoteCustomAssetBytes)+64)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()

	// inline 即使内容看起来像 URL，也绝不允许发起任何 HTTP 请求。
	store := NewCustomAssetsStore(t.Context(), []models.CustomAssetItem{
		{
			Name:      "inline-looks-like-url.js",
			Kind:      models.CustomAssetKindInline,
			Content:   remote.URL + "/ok.js",
			Enabled:   true,
			AssetType: models.CustomAssetTypeJS,
		},
		{
			Name:      "disabled-url.css",
			Kind:      models.CustomAssetKindURL,
			Content:   remote.URL + "/ok.css",
			Enabled:   false,
			AssetType: models.CustomAssetTypeCSS,
		},
	})

	hasJS, hasCSS := store.HasEnabled()
	if !hasJS || hasCSS {
		t.Fatalf("HasEnabled() = (%v, %v), want (true, false)", hasJS, hasCSS)
	}
	jsList, cssList := store.Resolve(t.Context(), remote.Client())
	if hits.Load() != 0 {
		t.Fatalf("inline 资源和禁用资源不得发起 HTTP 请求，实际请求次数=%d", hits.Load())
	}
	if len(jsList) != 1 || jsList[0] != remote.URL+"/ok.js" || len(cssList) != 0 {
		t.Fatalf("Resolve 结果异常: js=%v css=%v", jsList, cssList)
	}

	// 更新为 URL 资源并验证限额拦截超限响应。
	store.Update([]models.CustomAssetItem{
		{
			Name:      "remote-ok.js",
			Kind:      models.CustomAssetKindURL,
			Content:   remote.URL + "/ok.js",
			Enabled:   true,
			AssetType: models.CustomAssetTypeJS,
		},
		{
			Name:      "remote-big.js",
			Kind:      models.CustomAssetKindURL,
			Content:   remote.URL + "/too-big.js",
			Enabled:   true,
			AssetType: models.CustomAssetTypeJS,
		},
		{
			Name:      "remote-ok.css",
			Kind:      models.CustomAssetKindURL,
			Content:   remote.URL + "/ok.css",
			Enabled:   true,
			AssetType: models.CustomAssetTypeCSS,
		},
	})
	jsList, cssList = store.Resolve(t.Context(), remote.Client())
	if len(jsList) != 1 || jsList[0] != "window.remoteOK = true;" {
		t.Fatalf("超限远程 JS 应被拒绝且不影响正常项: js=%v", jsList)
	}
	if len(cssList) != 1 || cssList[0] != "body { color: green; }" {
		t.Fatalf("远程 CSS 解析异常: css=%v", cssList)
	}
}

func TestCustomAssetsStoreConcurrentUpdateAndIndexHtmlInjection(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><body>hello</body></html>")
	}))
	defer origin.Close()

	store := NewCustomAssetsStore(t.Context(), nil)
	session := &Session{Origin: origin.URL, Client: origin.Client(), assets: store}

	fetchIndex := func() string {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/web/index.html", nil)
		c.Request.RequestURI = "/web/index.html"
		session.ProxyIndexHtml(c)
		if rec.Code != http.StatusOK {
			t.Fatalf("index.html status=%d", rec.Code)
		}
		return rec.Body.String()
	}

	// 空快照不注入脚本和样式标签。
	html := fetchIndex()
	if strings.Contains(html, constant.Route_CustomJs) || strings.Contains(html, constant.Route_CustomCss) {
		t.Fatalf("无启用资源时不应注入标签: %s", html)
	}

	// 并发更新与读取无竞态。
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 40 {
			store.Update([]models.CustomAssetItem{
				{Name: "s.js", Kind: models.CustomAssetKindInline, Content: "console.log(1);", Enabled: i%2 == 0, AssetType: models.CustomAssetTypeJS},
				{Name: "s.css", Kind: models.CustomAssetKindInline, Content: "body{}", Enabled: i%2 == 1, AssetType: models.CustomAssetTypeCSS},
			})
		}
	})
	for range 4 {
		wg.Go(func() {
			for range 40 {
				_, _ = store.HasEnabled()
				_, _ = store.Resolve(t.Context(), origin.Client())
			}
		})
	}
	wg.Wait()

	// 仅启用 CSS 时只注入 custom.css。
	store.Update([]models.CustomAssetItem{
		{Name: "a.css", Kind: models.CustomAssetKindInline, Content: "body{margin:0}", Enabled: true, AssetType: models.CustomAssetTypeCSS},
	})
	html = fetchIndex()
	if strings.Contains(html, constant.Route_CustomJs) || !strings.Contains(html, constant.Route_CustomCss) {
		t.Fatalf("仅启用 CSS 时注入标签异常: %s", html)
	}
}

func TestCustomAssetsStoreBoundedTimeoutOnSlowAndStalledRemote(t *testing.T) {
	for _, mode := range []string{"stalled-headers", "slow-body"} {
		t.Run(mode, func(t *testing.T) {
			canceled := make(chan struct{}, 1)
			abort := make(chan struct{})
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "slow-body" {
					w.Header().Set("Content-Type", "application/javascript")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, "console.log('partial');")
					if flusher, ok := w.(http.Flusher); ok {
						flusher.Flush()
					}
				}
				select {
				case <-r.Context().Done():
					select {
					case canceled <- struct{}{}:
					default:
					}
				case <-abort:
				}
			}))
			defer func() {
				close(abort)
				remote.Close()
			}()

			store := NewCustomAssetsStore(t.Context(), []models.CustomAssetItem{
				{
					Name:      "slow.js",
					Kind:      models.CustomAssetKindURL,
					Content:   remote.URL + "/slow.js",
					Enabled:   true,
					AssetType: models.CustomAssetTypeJS,
				},
			})
			store.fetchTimeout = 100 * time.Millisecond

			start := time.Now()
			jsList := store.ResolveJS(t.Context(), remote.Client())
			elapsed := time.Since(start)
			if len(jsList) != 0 {
				t.Fatalf("超时远程资源不应返回内容: %v", jsList)
			}
			if elapsed > 2*time.Second {
				t.Fatalf("远程抓取未在受限超时内结束: elapsed=%v", elapsed)
			}
			select {
			case <-canceled:
			case <-time.After(2 * time.Second):
				t.Fatal("超时后未取消远端请求")
			}
		})
	}
}

func TestCustomAssetsIndependentJSCSSCacheCoalescingAndSecurityHeaders(t *testing.T) {
	var jsHits, cssHits atomic.Int32
	jsGate := make(chan struct{})
	jsEntered := make(chan struct{}, 4)

	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.js":
			jsHits.Add(1)
			select {
			case jsEntered <- struct{}{}:
			default:
			}
			<-jsGate
			_, _ = io.WriteString(w, "window.cachedJS = true;")
		case "/broken.css":
			cssHits.Add(1)
			http.Error(w, "upstream broken", http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()

	store := NewCustomAssetsStore(t.Context(), []models.CustomAssetItem{
		{
			Name:      "ok.js",
			Kind:      models.CustomAssetKindURL,
			Content:   remote.URL + "/ok.js",
			Enabled:   true,
			AssetType: models.CustomAssetTypeJS,
		},
		{
			Name:      "broken.css",
			Kind:      models.CustomAssetKindURL,
			Content:   remote.URL + "/broken.css",
			Enabled:   true,
			AssetType: models.CustomAssetTypeCSS,
		},
	})
	session := &Session{Client: remote.Client(), assets: store}

	// 并发请求 /ge2o/custom.js 应通过 singleflight 合并为单次远端拉取，且完全不受坏 CSS 影响。
	var wg sync.WaitGroup
	recorders := make([]*httptest.ResponseRecorder, 4)
	for i := range recorders {
		rec := httptest.NewRecorder()
		recorders[i] = rec
		wg.Go(func() {
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, constant.Route_CustomJs, nil)
			session.ProxyCustomJs(c)
		})
	}
	select {
	case <-jsEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("custom.js 远端抓取未启动")
	}
	time.Sleep(25 * time.Millisecond)
	close(jsGate)
	wg.Wait()

	for i, rec := range recorders {
		if rec.Code != http.StatusOK {
			t.Fatalf("并发 custom.js[%d] status=%d", i, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/javascript; charset=utf-8" {
			t.Fatalf("custom.js[%d] Content-Type = %q, want application/javascript; charset=utf-8", i, got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("custom.js[%d] X-Content-Type-Options = %q, want nosniff", i, got)
		}
		if !strings.Contains(rec.Body.String(), "window.cachedJS = true;") {
			t.Fatalf("custom.js[%d] body=%q", i, rec.Body.String())
		}
	}
	if jsHits.Load() != 1 {
		t.Fatalf("并发 custom.js 应合并为 1 次远端请求，实际=%d", jsHits.Load())
	}
	if cssHits.Load() != 0 {
		t.Fatalf("请求 custom.js 不应触发 CSS 拉取，实际=%d", cssHits.Load())
	}

	// 请求失败的 /ge2o/custom.css 应返回正确头，且绝不破坏已缓存的 /ge2o/custom.js。
	cssRec := httptest.NewRecorder()
	cssCtx, _ := gin.CreateTestContext(cssRec)
	cssCtx.Request = httptest.NewRequest(http.MethodGet, constant.Route_CustomCss, nil)
	session.ProxyCustomCss(cssCtx)
	if cssRec.Code != http.StatusOK {
		t.Fatalf("custom.css status=%d", cssRec.Code)
	}
	if got := cssRec.Header().Get("Content-Type"); got != "text/css; charset=utf-8" {
		t.Fatalf("custom.css Content-Type = %q, want text/css; charset=utf-8", got)
	}
	if got := cssRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("custom.css X-Content-Type-Options = %q, want nosniff", got)
	}
	if cssHits.Load() != 1 {
		t.Fatalf("custom.css 应请求远端 1 次，实际=%d", cssHits.Load())
	}

	// 再次请求 custom.js 与组合 Resolve：JS 保持命中缓存（总命中仍为 1），损坏 CSS 独立重试。
	jsRec2 := httptest.NewRecorder()
	jsCtx2, _ := gin.CreateTestContext(jsRec2)
	jsCtx2.Request = httptest.NewRequest(http.MethodGet, constant.Route_CustomJs, nil)
	session.ProxyCustomJs(jsCtx2)
	jsList, cssList := store.Resolve(t.Context(), remote.Client())
	if len(jsList) != 1 || jsList[0] != "window.cachedJS = true;" || len(cssList) != 0 {
		t.Fatalf("Resolve 结果异常: js=%v css=%v", jsList, cssList)
	}
	if jsHits.Load() != 1 {
		t.Fatalf("坏 CSS 不得导致 JS 缓存失效重拉，实际 JS 请求次数=%d", jsHits.Load())
	}
	if cssHits.Load() != 2 {
		t.Fatalf("坏 CSS 应允许独立重试，实际 CSS 请求次数=%d", cssHits.Load())
	}
}

func TestProxyIndexHtmlHandlesGzipAndConditionalCacheHeadersUnderRejectStrategy(t *testing.T) {
	t.Run("browser Accept-Encoding gzip receives decompressed injected HTML", func(t *testing.T) {
		var sawGzipAccept atomic.Bool
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("ETag", `"index-v1"`)
			w.Header().Set("Last-Modified", "Wed, 21 Oct 2015 07:28:00 GMT")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				sawGzipAccept.Store(true)
				w.Header().Set("Content-Encoding", "gzip")
				gz := gzip.NewWriter(w)
				_, _ = io.WriteString(gz, "<html><body><h1>Emby Gzip</h1></body></html>")
				_ = gz.Close()
				return
			}
			_, _ = io.WriteString(w, "<html><body><h1>Emby Plain</h1></body></html>")
		}))
		defer origin.Close()

		store := NewCustomAssetsStore(t.Context(), []models.CustomAssetItem{
			{Name: "a.js", Kind: models.CustomAssetKindInline, Content: "console.log(1);", Enabled: true, AssetType: models.CustomAssetTypeJS},
			{Name: "a.css", Kind: models.CustomAssetKindInline, Content: "body{}", Enabled: true, AssetType: models.CustomAssetTypeCSS},
		})
		opts := models.DefaultEmbyProxyOptions()
		opts.ProxyErrorStrategy = "reject"
		session := &Session{
			Origin:       origin.URL,
			Client:       origin.Client(),
			assets:       store,
			proxyOptions: &opts,
		}

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/web/index.html", nil)
		c.Request.RequestURI = "/web/index.html"
		c.Request.Header.Set("Accept-Encoding", "gzip")
		session.ProxyIndexHtml(c)

		if rec.Code != http.StatusOK {
			t.Fatalf("gzip index.html status=%d body=%q", rec.Code, rec.Body.String())
		}
		if !sawGzipAccept.Load() {
			t.Fatal("预期 http.Transport 自动向上游协商 gzip 并透明解压")
		}
		if got := c.Request.Header.Get("Accept-Encoding"); got != "gzip" {
			t.Fatalf("不得修改原始请求头 Accept-Encoding: got %q", got)
		}
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("返回给浏览器的 HTML 不应残留 Content-Encoding: %q", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", got)
		}
		if got := rec.Header().Get("ETag"); got != "" {
			t.Fatalf("不应残留 ETag: %q", got)
		}
		if got := rec.Header().Get("Last-Modified"); got != "" {
			t.Fatalf("不应残留 Last-Modified: %q", got)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "<h1>Emby Gzip</h1>") ||
			!strings.Contains(body, constant.Route_CustomJs) ||
			!strings.Contains(body, constant.Route_CustomCss) {
			t.Fatalf("gzip 响应未正确解压并注入自定义资源: %q", body)
		}
	})

	t.Run("browser conditional headers do not trigger 304 or 500 under reject strategy", func(t *testing.T) {
		var sawConditional atomic.Bool
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != "" {
				sawConditional.Store(true)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("ETag", `"index-etag-1"`)
			w.Header().Set("Last-Modified", "Wed, 21 Oct 2015 07:28:00 GMT")
			w.Header().Set("Cache-Control", "public, max-age=600")
			_, _ = io.WriteString(w, "<html><body><main>fresh</main></body></html>")
		}))
		defer origin.Close()

		store := NewCustomAssetsStore(t.Context(), []models.CustomAssetItem{
			{Name: "live.js", Kind: models.CustomAssetKindInline, Content: "window.live = 1;", Enabled: true, AssetType: models.CustomAssetTypeJS},
		})
		opts := models.DefaultEmbyProxyOptions()
		opts.ProxyErrorStrategy = "reject"
		session := &Session{
			Origin:       origin.URL,
			Client:       origin.Client(),
			assets:       store,
			proxyOptions: &opts,
		}

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/web/index.html", nil)
		c.Request.RequestURI = "/web/index.html"
		c.Request.Header.Set("If-None-Match", `"index-etag-1"`)
		c.Request.Header.Set("If-Modified-Since", "Wed, 21 Oct 2015 07:28:00 GMT")
		session.ProxyIndexHtml(c)

		if sawConditional.Load() {
			t.Fatal("上游不应收到 If-None-Match / If-Modified-Since")
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("条件缓存请求在 reject 策略下应返回 200，实际=%d body=%q", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", got)
		}
		if got := rec.Header().Get("ETag"); got != "" {
			t.Fatalf("ETag 应被移除，实际=%q", got)
		}
		if got := rec.Header().Get("Last-Modified"); got != "" {
			t.Fatalf("Last-Modified 应被移除，实际=%q", got)
		}
		if body := rec.Body.String(); !strings.Contains(body, "<main>fresh</main>") || !strings.Contains(body, constant.Route_CustomJs) {
			t.Fatalf("未返回含自定义脚本的新鲜 HTML: %q", body)
		}
	})
}
