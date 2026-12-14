package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGetManager(t *testing.T) {
	previous := defaultManager
	defaultManager = nil
	t.Cleanup(func() { defaultManager = previous })

	manager := GetManager()
	if manager == nil {
		t.Fatal("GetManager 应返回非 nil 的管理器")
	}

	// 再次调用应返回同一个实例
	manager2 := GetManager()
	if manager != manager2 {
		t.Error("GetManager 应返回单例")
	}
}

func TestManager_TestConnection_InvalidProxyURL(t *testing.T) {
	manager := &Manager{
		testTimeout: 3 * time.Second,
	}

	// 测试无效的代理 URL
	got := manager.TestConnection(ConnectionTypeProxy, "://invalid-url")
	if got {
		t.Error("无效 URL 应返回 false")
	}
}

type idleCloseTransport struct {
	closed int
}

func (tr *idleCloseTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected HTTP request")
}

func (tr *idleCloseTransport) CloseIdleConnections() {
	tr.closed++
}

func TestManagerRetiresPrivateConnections(t *testing.T) {
	for _, action := range []string{"clear", "update", "expired", "cached"} {
		for _, shared := range []bool{false, true} {
			name := action + "/private"
			if shared {
				name = action + "/shared"
			}
			t.Run(name, func(t *testing.T) {
				transport := &idleCloseTransport{}
				client := &http.Client{Transport: transport}
				if shared {
					previous := http.DefaultTransport
					http.DefaultTransport = transport
					t.Cleanup(func() { http.DefaultTransport = previous })
					client.Transport = nil
				}
				manager := &Manager{
					current:    &GitHubAccess{Client: client, LastTested: time.Now().Add(-time.Hour)},
					cacheValid: time.Minute,
					httpProxy:  "://invalid-url",
				}
				switch action {
				case "clear":
					manager.ClearCache()
				case "update":
					previous := defaultManager
					defaultManager = manager
					t.Cleanup(func() { defaultManager = previous })
					UpdateConfig("://new-invalid-url")
					if manager.httpProxy != "://new-invalid-url" {
						t.Fatal("proxy configuration was not updated")
					}
				case "expired":
					if _, err := manager.GetBestConnection(); err == nil {
						t.Fatal("invalid proxy must fail without making a network request")
					}
				case "cached":
					manager.current.LastTested = time.Now()
					if _, err := manager.GetBestConnection(); err != nil {
						t.Fatal(err)
					}
				}
				wantClosed := 1
				if shared || action == "cached" {
					wantClosed = 0
				}
				if transport.closed != wantClosed {
					t.Fatalf("CloseIdleConnections calls = %d, want %d", transport.closed, wantClosed)
				}
				cached, err := manager.GetClientWithCache()
				if action == "expired" || action == "cached" {
					if err != nil || cached != client {
						t.Fatalf("cached client changed: client = %p, error = %v", cached, err)
					}
				} else if err == nil {
					t.Fatal("cleared cache still returned a client")
				}
			})
		}
	}
}

func TestManagerProbeOutsideLockDoesNotBlockUpdateConfigAndCacheCopyRaceFree(t *testing.T) {
	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	var startOnce sync.Once
	var probeCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probeCalls.Add(1)
		startOnce.Do(func() { close(probeStarted) })
		<-releaseProbe
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	previousURL := githubReleaseProbeURL
	previousDefault := defaultManager
	githubReleaseProbeURL = server.URL
	t.Cleanup(func() {
		githubReleaseProbeURL = previousURL
		defaultManager = previousDefault
	})

	manager := &Manager{
		testTimeout: 3 * time.Second,
		cacheValid:  time.Minute,
	}
	defaultManager = manager

	firstErr := make(chan error, 1)
	go func() {
		_, err := manager.GetBestConnection()
		firstErr <- err
	}()

	select {
	case <-probeStarted:
	case <-time.After(time.Second):
		t.Fatal("探测请求未发出")
	}

	// 探测阻塞期间，UpdateConfig 必须立即获取锁更新配置并使旧探测代次失效。
	updated := make(chan struct{})
	go func() {
		UpdateConfig("http://127.0.0.1:1")
		close(updated)
	}()

	select {
	case <-updated:
	case <-time.After(300 * time.Millisecond):
		close(releaseProbe)
		t.Fatal("UpdateConfig 被持锁的 HTTP 探测阻塞")
	}

	close(releaseProbe)
	if err := <-firstErr; err == nil {
		t.Fatal("配置切换为不可用代理后，重测应返回代理不可用错误而非缓存旧直连")
	}
	if _, err := manager.GetClientWithCache(); err == nil {
		t.Fatal("配置更新期间的旧探测结果不应污染缓存")
	}

	// 验证并发 GetBestConnection 与 UpdateConfig 在 -race 下无数据竞争。
	UpdateConfig("")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 10 {
				access, err := manager.GetBestConnection()
				if err == nil && access != nil {
					_ = access.Cached
					_ = access.Type
				}
			}
		})
	}
	wg.Go(func() {
		for range 5 {
			UpdateConfig("")
			time.Sleep(time.Millisecond)
		}
	})
	wg.Wait()
	if probeCalls.Load() == 0 {
		t.Fatal("预期至少执行一次本地探测")
	}
}

type githubRoundTripFunc func(*http.Request) (*http.Response, error)

func (f githubRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestNormalizeAndRewriteMirrorURL(t *testing.T) {
	t.Run("规范化合法镜像地址", func(t *testing.T) {
		tests := []struct {
			raw  string
			want string
		}{
			{raw: "  https://gh.llkk.cc  ", want: "https://gh.llkk.cc"},
			{raw: "https://mirror.example.com/", want: "https://mirror.example.com"},
			{raw: "HTTP://Mirror.Example.com/gh/", want: "http://mirror.example.com/gh"},
			{raw: "https://mirror.example.com/{url}", want: "https://mirror.example.com/{url}"},
			{raw: "https://mirror.example.com/proxy?url={url}", want: "https://mirror.example.com/proxy?url={url}"},
		}
		for _, tc := range tests {
			got, err := NormalizeMirrorURL(tc.raw)
			if err != nil {
				t.Fatalf("NormalizeMirrorURL(%q) 意外失败：%v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("NormalizeMirrorURL(%q) = %q, 期望 %q", tc.raw, got, tc.want)
			}
		}
	})

	t.Run("拒绝非法镜像地址", func(t *testing.T) {
		invalid := []string{
			"",
			"   ",
			"ftp://mirror.example.com",
			"socks5://mirror.example.com:1080",
			"https://user:secret@mirror.example.com",
			"https://mirror.example.com/../evil",
			"https://mirror.example.com/a/%2e%2e/b",
			`https://mirror.example.com\evil`,
			"https://mirror.example.com/#frag",
			"https://mirror.example.com/?url=no-placeholder",
			"https://mirror.example.com/{url}/{url}",
			"https://mirror.example.com/{other}",
			"https://{url}/prefix",
			"https://mirror.example.com:99999",
		}
		for _, raw := range invalid {
			if _, err := NormalizeMirrorURL(raw); err == nil {
				t.Fatalf("NormalizeMirrorURL(%q) 应当失败", raw)
			}
		}
	})

	t.Run("重写官方 GitHub URL 并拒绝非官方目标", func(t *testing.T) {
		officialTargets := []string{
			"https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/QMediaSync_linux_x86_64.tar.gz",
			"https://api.github.com/repos/chen8945/QMediaSync/releases",
			"https://objects.githubusercontent.com/github-production-release-asset-123/file.tar.gz",
			"https://release-assets.githubusercontent.com/github-production-release-asset-123/file.tar.gz",
		}
		for _, target := range officialTargets {
			got, err := RewriteMirrorURL("https://mirror.example.com/", target)
			if err != nil {
				t.Fatalf("RewriteMirrorURL(%q) 失败：%v", target, err)
			}
			want := "https://mirror.example.com/" + target
			if got != want {
				t.Fatalf("RewriteMirrorURL(%q) = %q, 期望 %q", target, got, want)
			}

			gotTemplate, err := RewriteMirrorURL("https://mirror.example.com/fetch?url={url}", target)
			if err != nil {
				t.Fatalf("RewriteMirrorURL 模板(%q) 失败：%v", target, err)
			}
			parsed, err := url.Parse(gotTemplate)
			if err != nil {
				t.Fatalf("解析重写模板结果失败：%v", err)
			}
			if parsed.Query().Get("url") != target {
				t.Fatalf("模板查询参数 url = %q, 期望 %q", parsed.Query().Get("url"), target)
			}
		}

		rejectedTargets := []string{
			"",
			"http://github.com/chen8945/QMediaSync/releases",
			"https://evil.com/chen8945/QMediaSync/releases",
			"https://evil.github.com/chen8945/QMediaSync/releases",
			"https://github.com:444/chen8945/QMediaSync/releases",
			"https://user:pass@github.com/chen8945/QMediaSync/releases",
			"https://github.com/chen8945/QMediaSync/releases/../secret",
		}
		for _, target := range rejectedTargets {
			if _, err := RewriteMirrorURL("https://mirror.example.com", target); err == nil {
				t.Fatalf("RewriteMirrorURL 应当拒绝非官方或危险目标 %q", target)
			}
		}
	})
}

func TestManagerGitHubProxyUsesURLPrefixWithoutHTTPConnect(t *testing.T) {
	var connectSeen atomic.Bool
	var seenPaths []string
	var mu sync.Mutex

	mirrorServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			connectSeen.Store(true)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		mu.Lock()
		seenPaths = append(seenPaths, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/https://api.github.com/repos/chen8945/QMediaSync/releases"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"tag_name":"v1.0.0"}]`)
		case strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/asset.tar.gz"):
			// 镜像返回指向官方 CDN 的重定向，mirrorRoundTripper 应继续经镜像转发而非泄露直连或放行任意主机。
			http.Redirect(w, r, "https://objects.githubusercontent.com/release/asset.tar.gz", http.StatusFound)
		case strings.HasSuffix(r.URL.Path, "/https://objects.githubusercontent.com/release/asset.tar.gz"):
			_, _ = io.WriteString(w, "ok-asset")
		case strings.HasSuffix(r.URL.Path, "/https://github.com/evil-redirect"):
			http.Redirect(w, r, "https://evil.example.com/malware", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(mirrorServer.Close)

	oldMirror := defaultGithubMirrorURL
	oldDefaultTransport := http.DefaultTransport
	defaultGithubMirrorURL = mirrorServer.URL
	t.Cleanup(func() {
		defaultGithubMirrorURL = oldMirror
		http.DefaultTransport = oldDefaultTransport
	})

	// 模拟直连 api.github.com 失败，但直连镜像地址（如 127.0.0.1）可正常访问。
	http.DefaultTransport = githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "api.github.com" {
			return nil, errors.New("direct github blocked")
		}
		return oldDefaultTransport.RoundTrip(req)
	})

	manager := &Manager{
		testTimeout: 2 * time.Second,
		cacheValid:  time.Minute,
	}

	if !manager.TestConnection(ConnectionTypeGitHubProxy, mirrorServer.URL) {
		t.Fatal("URL 前缀镜像探测应成功")
	}

	access, err := manager.GetBestConnection()
	if err != nil {
		t.Fatalf("GetBestConnection() 失败：%v", err)
	}
	if access.Type != ConnectionTypeGitHubProxy {
		t.Fatalf("连接类型 = %s，期望 %s", access.Type, ConnectionTypeGitHubProxy)
	}
	if access.ProxyURL != mirrorServer.URL {
		t.Fatalf("ProxyURL = %q，期望 %q", access.ProxyURL, mirrorServer.URL)
	}
	if connectSeen.Load() {
		t.Fatal("URL 前缀镜像不得使用 HTTP CONNECT 正向代理")
	}

	// 验证接入的 Client 可以正常访问 GitHub API 和经重定向的官方资产，同时阻止非官方重定向。
	resp, err := access.Client.Get("https://api.github.com/repos/chen8945/QMediaSync/releases")
	if err != nil {
		t.Fatalf("经镜像 Client 请求 releases 失败：%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "v1.0.0") {
		t.Fatalf("releases 响应异常：status=%d body=%q", resp.StatusCode, body)
	}

	assetResp, err := access.Client.Get("https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/asset.tar.gz")
	if err != nil {
		t.Fatalf("经镜像 Client 请求资产失败：%v", err)
	}
	assetBody, _ := io.ReadAll(assetResp.Body)
	assetResp.Body.Close()
	if string(assetBody) != "ok-asset" {
		t.Fatalf("资产响应 = %q，期望 ok-asset", assetBody)
	}

	if _, err := access.Client.Get("https://github.com/evil-redirect"); err == nil {
		t.Fatal("镜像重定向到非官方域名应当被拒绝")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenPaths) == 0 {
		t.Fatal("镜像服务器未收到任何前缀请求")
	}
}

func TestCurrentHTTPProxy(t *testing.T) {
	oldDefault := defaultManager
	t.Cleanup(func() { defaultManager = oldDefault })

	defaultManager = nil
	if got := CurrentHTTPProxy(); got != "" {
		t.Fatalf("未初始化时 CurrentHTTPProxy() = %q，期望空字符串", got)
	}
	InitManager("socks5://127.0.0.1:1080")
	if got := CurrentHTTPProxy(); got != "socks5://127.0.0.1:1080" {
		t.Fatalf("CurrentHTTPProxy() = %q", got)
	}
}

func TestInitManagerWithMirrorAndUpdateNetworkConfig(t *testing.T) {
	oldDefault := defaultManager
	t.Cleanup(func() { defaultManager = oldDefault })

	defaultManager = nil
	if got := CurrentCustomMirrorURL(); got != "" {
		t.Fatalf("未初始化时 CurrentCustomMirrorURL() = %q，期望空字符串", got)
	}

	InitManagerWithMirror(" http://127.0.0.1:7890 ", " https://Mirror.Example.com/gh/ ")
	if got := CurrentHTTPProxy(); got != "http://127.0.0.1:7890" {
		t.Fatalf("CurrentHTTPProxy() = %q", got)
	}
	if got := CurrentCustomMirrorURL(); got != "https://mirror.example.com/gh" {
		t.Fatalf("CurrentCustomMirrorURL() = %q, want normalized", got)
	}

	apiTransport := &idleCloseTransport{}
	dlTransport := &idleCloseTransport{}
	defaultManager.current = &GitHubAccess{
		Type:       ConnectionTypeDirect,
		Client:     &http.Client{Transport: apiTransport},
		LastTested: time.Now(),
	}
	defaultManager.downloadCurrent = &GitHubAccess{
		Type:           ConnectionTypeGitHubProxy,
		IsCustomMirror: true,
		Client:         &http.Client{Transport: dlTransport},
		LastTested:     time.Now(),
	}

	UpdateNetworkConfig("", "https://other.example.com/{url}")
	if apiTransport.closed != 1 || dlTransport.closed != 1 {
		t.Fatalf("UpdateNetworkConfig 应同时回收 API 与下载通道私有空闲连接：api=%d dl=%d", apiTransport.closed, dlTransport.closed)
	}
	if defaultManager.current != nil || defaultManager.downloadCurrent != nil {
		t.Fatal("UpdateNetworkConfig 应清除 API 与下载缓存")
	}
	if got := CurrentCustomMirrorURL(); got != "https://other.example.com/{url}" {
		t.Fatalf("CurrentCustomMirrorURL() = %q", got)
	}

	// 旧接口 UpdateConfig 保持兼容并将自定义镜像置空。
	UpdateConfig("http://127.0.0.1:8080")
	if got := CurrentHTTPProxy(); got != "http://127.0.0.1:8080" {
		t.Fatalf("UpdateConfig 后 CurrentHTTPProxy() = %q", got)
	}
	if got := CurrentCustomMirrorURL(); got != "" {
		t.Fatalf("UpdateConfig 后 CurrentCustomMirrorURL() = %q，期望为空", got)
	}
}

func TestFourTierPriorityAndSplitAPIvsDownloadProbing(t *testing.T) {
	t.Run("Tier1_仅支持资产下载的自定义镜像与直连API分离探测", func(t *testing.T) {
		var customAPIHits, customDownloadHits, builtinHits, directDownloadHits atomic.Int32

		customMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "api.github.com") {
				customAPIHits.Add(1)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			customDownloadHits.Add(1)
			switch {
			case strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt"):
				w.WriteHeader(http.StatusOK)
			case strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz"):
				http.Redirect(w, r, "https://objects.githubusercontent.com/assets/pkg.tar.gz", http.StatusFound)
			case strings.HasSuffix(r.URL.Path, "/https://objects.githubusercontent.com/assets/pkg.tar.gz"):
				_, _ = io.WriteString(w, "mirror-binary")
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer customMirror.Close()

		builtinMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			builtinHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer builtinMirror.Close()

		oldMirror := defaultGithubMirrorURL
		oldTransport := http.DefaultTransport
		defaultGithubMirrorURL = builtinMirror.URL
		t.Cleanup(func() {
			defaultGithubMirrorURL = oldMirror
			http.DefaultTransport = oldTransport
		})

		http.DefaultTransport = githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Host {
			case "api.github.com":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`[{"tag_name":"v1.0.0"}]`)),
					Request:    req,
				}, nil
			case "github.com":
				directDownloadHits.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("direct-should-not-win")),
					Request:    req,
				}, nil
			default:
				return oldTransport.RoundTrip(req)
			}
		})

		m := newManager("", customMirror.URL+"/")
		apiAccess, err := m.GetAPIAccess(t.Context())
		if err != nil {
			t.Fatalf("GetAPIAccess 失败：%v", err)
		}
		if apiAccess.Type != ConnectionTypeDirect {
			t.Fatalf("GetAPIAccess.Type = %s，期望 %s", apiAccess.Type, ConnectionTypeDirect)
		}

		dlAccess, err := m.GetDownloadAccess(t.Context())
		if err != nil {
			t.Fatalf("GetDownloadAccess 失败：%v", err)
		}
		if dlAccess.Type != ConnectionTypeGitHubProxy || !dlAccess.IsCustomMirror {
			t.Fatalf("GetDownloadAccess = %+v，期望自定义镜像", dlAccess)
		}
		if dlAccess.ProxyURL != customMirror.URL {
			t.Fatalf("GetDownloadAccess.ProxyURL = %q，期望 %q", dlAccess.ProxyURL, customMirror.URL)
		}
		if directDownloadHits.Load() != 0 || builtinHits.Load() != 0 {
			t.Fatalf("Tier 1 自定义镜像生效时不应回退直连或内置镜像：direct=%d builtin=%d", directDownloadHits.Load(), builtinHits.Load())
		}

		// 验证下载客户端经自定义镜像跟进官方 CDN 重定向。
		resp, err := dlAccess.Client.Get("https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz")
		if err != nil {
			t.Fatalf("通过自定义镜像下载资产失败：%v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(body) != "mirror-binary" {
			t.Fatalf("下载内容 = %q，期望 mirror-binary", body)
		}
		if customAPIHits.Load() != 0 {
			t.Fatalf("直连 api.github.com 成功时不应请求自定义镜像 API，实际 %d 次", customAPIHits.Load())
		}
		if customDownloadHits.Load() < 3 {
			t.Fatalf("自定义镜像下载命中次数过少：%d", customDownloadHits.Load())
		}

		status := m.ActiveChannelStatus()
		if status.Mode != ChannelModeCustomMirror || status.Label != "使用自定义镜像" || status.MirrorURL != customMirror.URL || status.ProxyConfigured {
			t.Fatalf("ActiveChannelStatus() = %+v", status)
		}
	})

	t.Run("Tier1_自定义镜像不可用或无效时显式报错且绝不静默回退", func(t *testing.T) {
		var directHits, builtinHits atomic.Int32

		brokenMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer brokenMirror.Close()

		builtinMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			builtinHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer builtinMirror.Close()

		oldMirror := defaultGithubMirrorURL
		oldTransport := http.DefaultTransport
		defaultGithubMirrorURL = builtinMirror.URL
		var warnBuf strings.Builder
		var warnMu sync.Mutex
		SetWarnPrintf(func(format string, args ...any) {
			warnMu.Lock()
			defer warnMu.Unlock()
			fmt.Fprintf(&warnBuf, format+"\n", args...)
		})
		t.Cleanup(func() {
			defaultGithubMirrorURL = oldMirror
			http.DefaultTransport = oldTransport
			SetWarnPrintf(nil)
		})

		http.DefaultTransport = githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "github.com" {
				directHits.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok")), Request: req}, nil
			}
			return oldTransport.RoundTrip(req)
		})

		m := newManager("", brokenMirror.URL)
		if _, err := m.GetDownloadClient(t.Context()); err == nil || !strings.Contains(err.Error(), "自定义 GitHub 镜像") {
			t.Fatalf("不可用自定义镜像应返回明确错误，实际：%v", err)
		}
		if directHits.Load() != 0 || builtinHits.Load() != 0 {
			t.Fatalf("自定义镜像失败不得静默回退直连或内置镜像：direct=%d builtin=%d", directHits.Load(), builtinHits.Load())
		}
		warnMu.Lock()
		logged := warnBuf.String()
		warnMu.Unlock()
		if !strings.Contains(logged, "自定义 GitHub 镜像不可用") {
			t.Fatalf("预期记录 WARN 日志，实际：%q", logged)
		}

		// 非法含凭据自定义镜像必须直接报错且不泄露密码、不回退。
		mInvalid := newManager("", "https://alice:supersecret@mirror.example.com")
		_, err := mInvalid.GetDownloadClient(t.Context())
		if err == nil {
			t.Fatal("非法自定义镜像应返回错误")
		}
		if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "alice") {
			t.Fatalf("非法镜像错误泄露凭据：%q", err.Error())
		}
		if directHits.Load() != 0 || builtinHits.Load() != 0 {
			t.Fatalf("非法自定义镜像不得静默回退：direct=%d builtin=%d", directHits.Load(), builtinHits.Load())
		}
	})

	t.Run("Tier1_自定义镜像优先级高于Tier2出站代理", func(t *testing.T) {
		customMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt") {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer customMirror.Close()

		// 故意配置一个不可达代理验证下载通道按 Tier 1 走自定义镜像而非 Tier 2 代理。
		m := newManager("http://127.0.0.1:1", customMirror.URL)
		dlAccess, err := m.GetDownloadAccess(t.Context())
		if err != nil {
			t.Fatalf("同时配置自定义镜像与代理时，下载通道应按 Tier 1 走自定义镜像：%v", err)
		}
		if dlAccess.Type != ConnectionTypeGitHubProxy || !dlAccess.IsCustomMirror {
			t.Fatalf("dlAccess = %+v，期望自定义镜像", dlAccess)
		}
		status := m.ActiveChannelStatus()
		if status.Mode != ChannelModeCustomMirror || !status.ProxyConfigured {
			t.Fatalf("ActiveChannelStatus() = %+v，期望 custom_mirror 且 proxy_configured=true", status)
		}
	})

	t.Run("API直连失败时按自定义镜像支持情况降级至内置加速节点", func(t *testing.T) {
		var builtinAPIHits atomic.Int32
		downloadOnlyMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "api.github.com") {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer downloadOnlyMirror.Close()

		apiCapableMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer apiCapableMirror.Close()

		builtinMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			builtinAPIHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer builtinMirror.Close()

		oldMirror := defaultGithubMirrorURL
		oldTransport := http.DefaultTransport
		defaultGithubMirrorURL = builtinMirror.URL
		t.Cleanup(func() {
			defaultGithubMirrorURL = oldMirror
			http.DefaultTransport = oldTransport
		})

		http.DefaultTransport = githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "api.github.com" {
				return nil, errors.New("api blocked")
			}
			return oldTransport.RoundTrip(req)
		})

		// 自定义镜像支持 API 时，API 通道直接使用自定义镜像而不访问内置节点。
		m1 := newManager("", apiCapableMirror.URL)
		a1, err := m1.GetAPIAccess(t.Context())
		if err != nil || a1.Type != ConnectionTypeGitHubProxy || !a1.IsCustomMirror {
			t.Fatalf("支持 API 的自定义镜像应命中 API 通道：access=%+v err=%v", a1, err)
		}
		if builtinAPIHits.Load() != 0 {
			t.Fatalf("支持 API 的自定义镜像不应触发内置节点回退，命中 %d 次", builtinAPIHits.Load())
		}

		// 仅支持下载的自定义镜像拒绝 API 时，API 通道回退至内置节点，下载通道仍走自定义镜像。
		m2 := newManager("", downloadOnlyMirror.URL)
		a2, err := m2.GetAPIAccess(t.Context())
		if err != nil || a2.Type != ConnectionTypeGitHubProxy || a2.IsCustomMirror {
			t.Fatalf("仅支持下载的镜像在直连 API 失败时应允许元数据回退内置节点：access=%+v err=%v", a2, err)
		}
		dl2, err := m2.GetDownloadAccess(t.Context())
		if err != nil || dl2.Type != ConnectionTypeGitHubProxy || !dl2.IsCustomMirror {
			t.Fatalf("下载通道必须仍走自定义镜像：access=%+v err=%v", dl2, err)
		}
	})

	t.Run("Tier2_出站代理生效及不可达时绝不绕过代理", func(t *testing.T) {
		var proxyHits atomic.Int32
		proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxyHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer proxyServer.Close()

		oldAPIProbe := githubReleaseProbeURL
		oldDLProbe := githubDownloadProbeURL
		githubReleaseProbeURL = "http://api.github.test/releases"
		githubDownloadProbeURL = "http://github.test/releases/latest/download/checksums.txt"
		t.Cleanup(func() {
			githubReleaseProbeURL = oldAPIProbe
			githubDownloadProbeURL = oldDLProbe
		})

		m := newManager(proxyServer.URL, "")
		apiAccess, err := m.GetAPIAccess(t.Context())
		if err != nil || apiAccess.Type != ConnectionTypeProxy {
			t.Fatalf("GetAPIAccess via proxy failed: access=%+v err=%v", apiAccess, err)
		}
		dlAccess, err := m.GetDownloadAccess(t.Context())
		if err != nil || dlAccess.Type != ConnectionTypeProxy {
			t.Fatalf("GetDownloadAccess via proxy failed: access=%+v err=%v", dlAccess, err)
		}
		if proxyHits.Load() < 2 {
			t.Fatalf("预期 API 与下载探测均经过代理，实际命中 %d 次", proxyHits.Load())
		}
		status := m.ActiveChannelStatus()
		if status.Mode != ChannelModeProxy || status.Label != "使用系统代理" || status.MirrorURL != "" || !status.ProxyConfigured {
			t.Fatalf("ActiveChannelStatus() = %+v", status)
		}

		// 不可达代理必须直接报错（脱敏）且绝不回退直连或内置镜像。
		var directHits, builtinHits atomic.Int32
		builtinMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			builtinHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer builtinMirror.Close()
		oldMirror := defaultGithubMirrorURL
		oldTransport := http.DefaultTransport
		defaultGithubMirrorURL = builtinMirror.URL
		t.Cleanup(func() {
			defaultGithubMirrorURL = oldMirror
			http.DefaultTransport = oldTransport
		})
		http.DefaultTransport = githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			directHits.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok")), Request: req}, nil
		})

		mBad := &Manager{
			testTimeout: 200 * time.Millisecond,
			cacheValid:  time.Minute,
			httpProxy:   "http://alice:topsecret@127.0.0.1:1",
		}
		if _, err := mBad.GetDownloadClient(t.Context()); err == nil || strings.Contains(err.Error(), "topsecret") || !strings.Contains(err.Error(), "xxxxx") {
			t.Fatalf("代理不可达时应返回脱敏错误，实际：%v", err)
		}
		if _, err := mBad.GetAPIClient(t.Context()); err == nil || strings.Contains(err.Error(), "topsecret") || !strings.Contains(err.Error(), "xxxxx") {
			t.Fatalf("API 代理不可达时应返回脱敏错误，实际：%v", err)
		}
		if directHits.Load() != 0 || builtinHits.Load() != 0 {
			t.Fatalf("代理不可达不得回退直连或内置镜像：direct=%d builtin=%d", directHits.Load(), builtinHits.Load())
		}
	})

	t.Run("Tier3_直连成功时不触发内置镜像", func(t *testing.T) {
		var builtinHits atomic.Int32
		builtinMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			builtinHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer builtinMirror.Close()

		oldMirror := defaultGithubMirrorURL
		oldTransport := http.DefaultTransport
		defaultGithubMirrorURL = builtinMirror.URL
		t.Cleanup(func() {
			defaultGithubMirrorURL = oldMirror
			http.DefaultTransport = oldTransport
		})
		http.DefaultTransport = githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "api.github.com" || req.URL.Host == "github.com" {
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("[]")), Request: req}, nil
			}
			return oldTransport.RoundTrip(req)
		})

		m := newManager("", "")
		apiAccess, err := m.GetAPIAccess(t.Context())
		if err != nil || apiAccess.Type != ConnectionTypeDirect {
			t.Fatalf("GetAPIAccess = (%+v, %v), want direct", apiAccess, err)
		}
		dlAccess, err := m.GetDownloadAccess(t.Context())
		if err != nil || dlAccess.Type != ConnectionTypeDirect {
			t.Fatalf("GetDownloadAccess = (%+v, %v), want direct", dlAccess, err)
		}
		if builtinHits.Load() != 0 {
			t.Fatalf("直连成功不应请求内置镜像，实际 %d 次", builtinHits.Load())
		}
		status := m.ActiveChannelStatus()
		if status.Mode != ChannelModeDirect || status.Label != "直连 GitHub" || status.MirrorURL != "" || status.ProxyConfigured {
			t.Fatalf("ActiveChannelStatus() = %+v", status)
		}
	})

	t.Run("Tier4_仅当自定义镜像与代理均为空且直连失败时回退内置镜像", func(t *testing.T) {
		builtinMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt") ||
				strings.HasSuffix(r.URL.Path, "/https://api.github.com/repos/chen8945/QMediaSync/releases") {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer builtinMirror.Close()

		oldMirror := defaultGithubMirrorURL
		oldTransport := http.DefaultTransport
		defaultGithubMirrorURL = builtinMirror.URL
		t.Cleanup(func() {
			defaultGithubMirrorURL = oldMirror
			http.DefaultTransport = oldTransport
		})
		http.DefaultTransport = githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "api.github.com" || req.URL.Host == "github.com" {
				return nil, errors.New("direct blocked")
			}
			return oldTransport.RoundTrip(req)
		})

		m := newManager("", "")
		dlAccess, err := m.GetDownloadAccess(t.Context())
		if err != nil {
			t.Fatalf("GetDownloadAccess 应回退内置镜像：%v", err)
		}
		if dlAccess.Type != ConnectionTypeGitHubProxy || dlAccess.IsCustomMirror || dlAccess.ProxyURL != builtinMirror.URL {
			t.Fatalf("dlAccess = %+v，期望内置镜像", dlAccess)
		}
		status := m.ActiveChannelStatus()
		if status.Mode != ChannelModeBuiltinMirror || status.Label != "内置加速节点" || status.MirrorURL != builtinMirror.URL || status.ProxyConfigured {
			t.Fatalf("ActiveChannelStatus() = %+v", status)
		}
	})
}

func TestTestMirrorConnection(t *testing.T) {
	oldDefault := defaultManager
	t.Cleanup(func() { defaultManager = oldDefault })

	// 预先初始化全局管理器并写入缓存，验证 TestMirrorConnection 绝不修改全局状态。
	InitManagerWithMirror("http://127.0.0.1:7890", "https://active.example.com")
	sentinelAPI := &GitHubAccess{Type: ConnectionTypeProxy, ProxyURL: "http://127.0.0.1:7890", LastTested: time.Now()}
	sentinelDL := &GitHubAccess{Type: ConnectionTypeGitHubProxy, IsCustomMirror: true, ProxyURL: "https://active.example.com", LastTested: time.Now()}
	defaultManager.current = sentinelAPI
	defaultManager.downloadCurrent = sentinelDL
	initialGen := defaultManager.configGen
	initialStatus := defaultManager.ActiveChannelStatus()

	prefixMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt") {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer prefixMirror.Close()

	rangeOnlyMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Method == http.MethodGet && r.Header.Get("Range") == "bytes=0-0" {
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "a")
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer rangeOnlyMirror.Close()

	templateMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fetch" && r.URL.Query().Get("url") == githubDownloadProbeURL {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer templateMirror.Close()

	var proxiedCount atomic.Int32
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxiedCount.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer proxyServer.Close()

	unreachableMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer unreachableMirror.Close()

	if latency, err := TestMirrorConnection(t.Context(), prefixMirror.URL+"/", ""); err != nil || latency < 0 {
		t.Fatalf("前缀镜像测试失败：latency=%v err=%v", latency, err)
	}
	if latency, err := TestMirrorConnection(t.Context(), rangeOnlyMirror.URL, ""); err != nil || latency < 0 {
		t.Fatalf("拒绝 HEAD 后回退 Range GET 应成功：latency=%v err=%v", latency, err)
	}
	if latency, err := TestMirrorConnection(t.Context(), templateMirror.URL+"/fetch?url={url}", ""); err != nil || latency < 0 {
		t.Fatalf("模板镜像测试失败：latency=%v err=%v", latency, err)
	}
	if latency, err := TestMirrorConnection(t.Context(), prefixMirror.URL, proxyServer.URL); err != nil || latency < 0 || proxiedCount.Load() == 0 {
		t.Fatalf("经代理测试镜像失败：latency=%v err=%v proxied=%d", latency, err, proxiedCount.Load())
	}

	if _, err := TestMirrorConnection(t.Context(), unreachableMirror.URL, ""); err == nil {
		t.Fatal("返回 403 的镜像测试应失败")
	}
	if _, err := TestMirrorConnection(t.Context(), "https://user:secret@mirror.example.com", ""); err == nil {
		t.Fatal("包含凭据的镜像测试应失败")
	}
	if _, err := TestMirrorConnection(t.Context(), prefixMirror.URL, "socks4://user:topsecret@127.0.0.1:1080"); err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Fatalf("非法代理应返回脱敏错误，实际：%v", err)
	}

	// 验证 TestMirrorConnection 未改变 defaultManager 的配置与缓存。
	if defaultManager.httpProxy != "http://127.0.0.1:7890" ||
		defaultManager.customMirrorURL != "https://active.example.com" ||
		defaultManager.configGen != initialGen ||
		defaultManager.current != sentinelAPI ||
		defaultManager.downloadCurrent != sentinelDL ||
		defaultManager.ActiveChannelStatus() != initialStatus {
		t.Fatal("TestMirrorConnection 不得修改全局管理器状态或缓存")
	}
}

func TestActiveChannelStatusSanitizationAndConcurrentRaceFree(t *testing.T) {
	mirrorServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mirrorServer.Close()

	oldMirror := defaultGithubMirrorURL
	oldTransport := http.DefaultTransport
	defaultGithubMirrorURL = mirrorServer.URL
	t.Cleanup(func() {
		defaultGithubMirrorURL = oldMirror
		http.DefaultTransport = oldTransport
	})
	http.DefaultTransport = githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "api.github.com" || req.URL.Host == "github.com" {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("[]")), Request: req}, nil
		}
		return oldTransport.RoundTrip(req)
	})

	// 带查询参数令牌的 {url} 镜像模板在 ActiveChannelStatus 中不得泄露 token。
	m := newManager("http://alice:topsecret@127.0.0.1:7890", "https://mirror.example.com/proxy?token=supersecret&url={url}")
	status := m.ActiveChannelStatus()
	if status.Mode != ChannelModeCustomMirror || status.MirrorURL != "https://mirror.example.com/proxy" || !status.ProxyConfigured {
		t.Fatalf("ActiveChannelStatus() = %+v", status)
	}
	if strings.Contains(status.MirrorURL, "supersecret") || strings.Contains(status.MirrorURL, "topsecret") {
		t.Fatalf("ActiveChannelStatus() 泄露了敏感参数：%q", status.MirrorURL)
	}

	m.UpdateNetworkConfig("http://alice:topsecret@127.0.0.1:7890", "")
	proxyStatus := m.ActiveChannelStatus()
	if proxyStatus.Mode != ChannelModeProxy || proxyStatus.MirrorURL != "" || !proxyStatus.ProxyConfigured {
		t.Fatalf("proxy ActiveChannelStatus() = %+v", proxyStatus)
	}

	// 非法镜像 URL（含未允许的查询参数、凭据或片段）在 ActiveChannelStatus 和 GetDownloadClient 报错中均不得泄露敏感信息。
	for _, tc := range []struct {
		name      string
		rawMirror string
		wantURL   string
		forbidden []string
	}{
		{
			name:      "无占位符带查询令牌",
			rawMirror: "https://mirror.example.com/dl?token=secret123",
			wantURL:   "https://mirror.example.com/dl",
			forbidden: []string{"secret123", "token="},
		},
		{
			name:      "同时带凭据查询令牌和片段",
			rawMirror: "https://alice:pw@mirror.example.com/dl?token=secret123#frag",
			wantURL:   "https://mirror.example.com/dl",
			forbidden: []string{"secret123", "alice", "pw", "#frag", "frag"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badMgr := newManager("", tc.rawMirror)
			st := badMgr.ActiveChannelStatus()
			if st.Mode != ChannelModeCustomMirror || st.MirrorURL != tc.wantURL {
				t.Fatalf("ActiveChannelStatus() = %+v，期望 MirrorURL=%q", st, tc.wantURL)
			}
			_, dlErr := badMgr.GetDownloadClient(t.Context())
			if dlErr == nil {
				t.Fatalf("非法镜像 %q 的 GetDownloadClient() 应当失败", tc.rawMirror)
			}
			for _, secret := range tc.forbidden {
				if strings.Contains(st.MirrorURL, secret) {
					t.Fatalf("ActiveChannelStatus().MirrorURL 泄露 %q：%q", secret, st.MirrorURL)
				}
				if strings.Contains(dlErr.Error(), secret) {
					t.Fatalf("GetDownloadClient() 错误泄露 %q：%q", secret, dlErr.Error())
				}
			}
		})
	}

	// 并发读写配置、状态、API 客户端、下载客户端与镜像探测，确保 -race 下无数据竞争。
	m.UpdateNetworkConfig("", mirrorServer.URL)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 15 {
				_, _ = m.GetAPIClient(t.Context())
				_, _ = m.GetDownloadClient(t.Context())
				st := m.ActiveChannelStatus()
				_ = st.Mode
				_ = st.MirrorURL
			}
		})
	}
	wg.Go(func() {
		for i := range 10 {
			if i%2 == 0 {
				m.UpdateNetworkConfig("", mirrorServer.URL)
			} else {
				m.UpdateNetworkConfig("", "")
			}
			m.ClearCache()
			_, _ = TestMirrorConnection(t.Context(), mirrorServer.URL, "")
		}
	})
	wg.Wait()
}

func TestGetBestConnectionFallbackMirrorRewrite(t *testing.T) {
	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		http.DefaultTransport = oldTransport
		InitManager("")
	})

	InitManager("")
	http.DefaultTransport = githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "api.github.com" {
			return nil, errors.New("direct blocked")
		}
		if req.URL.Host == "gh.llkk.cc" && strings.HasPrefix(req.URL.Path, "/https://api.github.com/") {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("[]")), Request: req}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	})

	access, err := GetManager().GetBestConnection()
	if err != nil {
		t.Fatalf("GetBestConnection() 失败：%v", err)
	}
	if access.Type != ConnectionTypeGitHubProxy {
		t.Fatalf("connType = %s, want %s", access.Type, ConnectionTypeGitHubProxy)
	}
	mirrorURL := access.ProxyURL
	if mirrorURL == "" {
		mirrorURL = GithubProxyURL
	}
	official := "https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/QMediaSync_linux_x86_64.tar.gz"
	rewritten, err := RewriteMirrorURL(mirrorURL, official)
	if err != nil {
		t.Fatalf("RewriteMirrorURL(official) 失败：%v", err)
	}
	if want := "https://gh.llkk.cc/" + official; rewritten != want {
		t.Fatalf("rewritten = %q, want %q", rewritten, want)
	}
	// 非官方 URL 不得被镜像重写。
	if _, err := RewriteMirrorURL(mirrorURL, "https://evil.example.com/payload.tar.gz"); err == nil {
		t.Fatal("非官方 URL 应当拒绝镜像重写")
	}
}

func TestDirectAndMirrorIgnoreEnvProxy(t *testing.T) {
	var envProxyHits atomic.Int32
	envProxyTrap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		envProxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer envProxyTrap.Close()

	t.Setenv("HTTP_PROXY", envProxyTrap.URL)
	t.Setenv("HTTPS_PROXY", envProxyTrap.URL)
	t.Setenv("http_proxy", envProxyTrap.URL)
	t.Setenv("https_proxy", envProxyTrap.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	originServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/releases":
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `[{"tag_name":"v1.0.0"}]`)
		case r.URL.Path == "/checksums.txt",
			strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt"),
			strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/checksums.txt"):
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, "deadbeef  QMediaSync_linux_x86_64.tar.gz\n")
			}
		case r.URL.Path == "/QMediaSync_linux_x86_64.tar.gz",
			strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/QMediaSync_linux_x86_64.tar.gz"):
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "pkg-payload")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer originServer.Close()

	var appProxyHits atomic.Int32
	appProxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		appProxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, "via-app-proxy")
		}
	}))
	defer appProxyServer.Close()

	oldDefaultTransport := http.DefaultTransport
	oldReleaseProbe := githubReleaseProbeURL
	oldDownloadProbe := githubDownloadProbeURL
	t.Cleanup(func() {
		http.DefaultTransport = oldDefaultTransport
		githubReleaseProbeURL = oldReleaseProbe
		githubDownloadProbeURL = oldDownloadProbe
	})

	baseTransport, ok := oldDefaultTransport.(*http.Transport)
	if !ok || baseTransport == nil {
		t.Fatalf("http.DefaultTransport 类型异常：%T", oldDefaultTransport)
	}
	// 保留 http.ProxyFromEnvironment，使用非环回域名路由到本地 httptest.Server；
	// 若实现遗漏 Proxy: nil，请求会命中 envProxyTrap 导致用例失败。
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	testDefaultTransport := baseTransport.Clone()
	testDefaultTransport.Proxy = http.ProxyFromEnvironment
	testDefaultTransport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch addr {
		case "github-direct.example.test:80", "mirror.example.test:80":
			return dialer.DialContext(ctx, network, originServer.Listener.Addr().String())
		default:
			return dialer.DialContext(ctx, network, addr)
		}
	}
	http.DefaultTransport = testDefaultTransport

	t.Run("direct probe and download bypass env proxy", func(t *testing.T) {
		githubReleaseProbeURL = "http://github-direct.example.test/releases"
		githubDownloadProbeURL = "http://github-direct.example.test/checksums.txt"

		m := newManager("", "")
		m.testTimeout = 2 * time.Second
		t.Cleanup(m.ClearCache)

		apiAccess, err := m.GetAPIAccess(t.Context())
		if err != nil {
			t.Fatalf("直连 API 探测失败：%v", err)
		}
		if apiAccess.Type != ConnectionTypeDirect {
			t.Fatalf("API 连接类型 = %s，期望 %s", apiAccess.Type, ConnectionTypeDirect)
		}
		apiTransport, ok := apiAccess.Client.Transport.(*http.Transport)
		if !ok || apiTransport == nil || apiTransport.Proxy != nil {
			t.Fatalf("直连 API 客户端必须使用 Proxy=nil 的 *http.Transport，实际：%T", apiAccess.Client.Transport)
		}

		dlAccess, err := m.GetDownloadAccess(t.Context())
		if err != nil {
			t.Fatalf("直连下载探测失败：%v", err)
		}
		if dlAccess.Type != ConnectionTypeDirect {
			t.Fatalf("下载连接类型 = %s，期望 %s", dlAccess.Type, ConnectionTypeDirect)
		}
		dlTransport, ok := dlAccess.Client.Transport.(*http.Transport)
		if !ok || dlTransport == nil || dlTransport.Proxy != nil {
			t.Fatalf("直连下载客户端必须使用 Proxy=nil 的 *http.Transport，实际：%T", dlAccess.Client.Transport)
		}

		for _, target := range []struct {
			url  string
			want string
		}{
			{"http://github-direct.example.test/QMediaSync_linux_x86_64.tar.gz", "pkg-payload"},
			{"http://github-direct.example.test/checksums.txt", "deadbeef"},
		} {
			resp, err := dlAccess.Client.Get(target.url)
			if err != nil {
				t.Fatalf("直连下载 %s 失败：%v", target.url, err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), target.want) {
				t.Fatalf("直连下载 %s 响应异常：status=%d body=%q", target.url, resp.StatusCode, string(body))
			}
		}
	})

	t.Run("mirror probe and download bypass env proxy", func(t *testing.T) {
		githubDownloadProbeURL = oldDownloadProbe

		if _, err := TestMirrorConnection(t.Context(), "http://mirror.example.test", ""); err != nil {
			t.Fatalf("无应用代理的镜像连通性测试应绕过环境代理：%v", err)
		}

		m := newManager("", "http://mirror.example.test")
		m.testTimeout = 2 * time.Second
		t.Cleanup(m.ClearCache)

		dlAccess, err := m.GetDownloadAccess(t.Context())
		if err != nil {
			t.Fatalf("自定义镜像下载探测失败：%v", err)
		}
		if dlAccess.Type != ConnectionTypeGitHubProxy {
			t.Fatalf("下载连接类型 = %s，期望 %s", dlAccess.Type, ConnectionTypeGitHubProxy)
		}
		mirrorRT, ok := dlAccess.Client.Transport.(*mirrorRoundTripper)
		if !ok || mirrorRT == nil {
			t.Fatalf("镜像下载客户端 Transport 应为 *mirrorRoundTripper，实际：%T", dlAccess.Client.Transport)
		}
		baseTr, ok := mirrorRT.base.(*http.Transport)
		if !ok || baseTr == nil || baseTr.Proxy != nil {
			t.Fatalf("未配应用代理的镜像底层传输必须为 Proxy=nil 的 *http.Transport，实际：%T", mirrorRT.base)
		}

		for _, target := range []struct {
			url  string
			want string
		}{
			{"https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/QMediaSync_linux_x86_64.tar.gz", "pkg-payload"},
			{"https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/checksums.txt", "deadbeef"},
		} {
			resp, err := dlAccess.Client.Get(target.url)
			if err != nil {
				t.Fatalf("镜像下载 %s 失败：%v", target.url, err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), target.want) {
				t.Fatalf("镜像下载 %s 响应异常：status=%d body=%q", target.url, resp.StatusCode, string(body))
			}
		}
	})

	t.Run("explicit app proxy still takes effect", func(t *testing.T) {
		githubDownloadProbeURL = oldDownloadProbe
		before := appProxyHits.Load()
		if _, err := TestMirrorConnection(t.Context(), "http://mirror.example.test", appProxyServer.URL); err != nil {
			t.Fatalf("显式配置应用代理测试镜像失败：%v", err)
		}
		if appProxyHits.Load() <= before {
			t.Fatal("TestMirrorConnection 显式传入应用代理时未命中应用代理")
		}

		githubDownloadProbeURL = "http://github-direct.example.test/checksums.txt"
		m := newManager(appProxyServer.URL, "")
		m.testTimeout = 2 * time.Second
		t.Cleanup(m.ClearCache)

		before = appProxyHits.Load()
		dlAccess, err := m.GetDownloadAccess(t.Context())
		if err != nil {
			t.Fatalf("显式应用代理下载探测失败：%v", err)
		}
		if dlAccess.Type != ConnectionTypeProxy {
			t.Fatalf("下载连接类型 = %s，期望 %s", dlAccess.Type, ConnectionTypeProxy)
		}
		resp, err := dlAccess.Client.Get("http://github-direct.example.test/QMediaSync_linux_x86_64.tar.gz")
		if err != nil {
			t.Fatalf("经应用代理下载失败：%v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != "via-app-proxy" || appProxyHits.Load() <= before {
			t.Fatalf("应用代理下载异常：status=%d body=%q hits=%d", resp.StatusCode, string(body), appProxyHits.Load())
		}
	})

	if hits := envProxyHits.Load(); hits != 0 {
		t.Fatalf("直连/镜像/应用代理测试均不得命中进程环境代理，实际命中 %d 次", hits)
	}
}

func TestProxyAndNoEnvProxyTransportTimeouts(t *testing.T) {
	proxyURL, err := url.Parse("http://127.0.0.1:7890")
	if err != nil {
		t.Fatal(err)
	}
	assertTransportTimeouts := func(t *testing.T, tr *http.Transport, expectProxy bool) {
		t.Helper()
		if tr == nil {
			t.Fatal("transport 不应为 nil")
		}
		if tr.DialContext == nil {
			t.Fatal("DialContext 不应为 nil")
		}
		if tr.TLSHandshakeTimeout != 10*time.Second {
			t.Fatalf("TLSHandshakeTimeout = %v，期望 10s", tr.TLSHandshakeTimeout)
		}
		if tr.ResponseHeaderTimeout != 30*time.Second {
			t.Fatalf("ResponseHeaderTimeout = %v，期望 30s", tr.ResponseHeaderTimeout)
		}
		if tr.IdleConnTimeout != 90*time.Second {
			t.Fatalf("IdleConnTimeout = %v，期望 90s", tr.IdleConnTimeout)
		}
		if tr.MaxIdleConns != 100 {
			t.Fatalf("MaxIdleConns = %d，期望 100", tr.MaxIdleConns)
		}
		if expectProxy {
			if tr.Proxy == nil {
				t.Fatal("Proxy 不应为 nil")
			}
			req, _ := http.NewRequest(http.MethodGet, "https://github.com/example", nil)
			got, err := tr.Proxy(req)
			if err != nil || got == nil || got.String() != proxyURL.String() {
				t.Fatalf("Proxy(req) = (%v, %v)，期望 %s", got, err, proxyURL)
			}
		} else if tr.Proxy != nil {
			t.Fatal("newNoEnvProxyTransport 不应设置 Proxy")
		}
	}

	t.Run("default transport clone", func(t *testing.T) {
		assertTransportTimeouts(t, newProxyTransport(proxyURL), true)
		assertTransportTimeouts(t, newNoEnvProxyTransport(), false)
	})

	t.Run("fallback when DefaultTransport is custom RoundTripper", func(t *testing.T) {
		old := http.DefaultTransport
		http.DefaultTransport = githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, errors.New("stub")
		})
		t.Cleanup(func() { http.DefaultTransport = old })

		assertTransportTimeouts(t, newProxyTransport(proxyURL), true)
		assertTransportTimeouts(t, newNoEnvProxyTransport(), false)
	})

	t.Run("tier2 proxy access uses bounded transport", func(t *testing.T) {
		proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "[]")
		}))
		defer proxyServer.Close()

		oldReleaseProbe := githubReleaseProbeURL
		oldDownloadProbe := githubDownloadProbeURL
		githubReleaseProbeURL = "http://api-github.example.test/releases"
		githubDownloadProbeURL = "http://github-dl.example.test/checksums.txt"
		t.Cleanup(func() {
			githubReleaseProbeURL = oldReleaseProbe
			githubDownloadProbeURL = oldDownloadProbe
		})

		m := newManager(proxyServer.URL, "")
		m.testTimeout = 2 * time.Second
		t.Cleanup(m.ClearCache)

		apiAccess, err := m.GetAPIAccess(t.Context())
		if err != nil {
			t.Fatalf("GetAPIAccess failed: %v", err)
		}
		apiTr, ok := apiAccess.Client.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("API Transport 类型 = %T，期望 *http.Transport", apiAccess.Client.Transport)
		}
		if apiTr.DialContext == nil || apiTr.TLSHandshakeTimeout != 10*time.Second || apiTr.ResponseHeaderTimeout != 30*time.Second || apiTr.IdleConnTimeout != 90*time.Second || apiTr.MaxIdleConns != 100 || apiTr.Proxy == nil {
			t.Fatalf("API proxy transport 超时配置异常: %+v", apiTr)
		}

		dlAccess, err := m.GetDownloadAccess(t.Context())
		if err != nil {
			t.Fatalf("GetDownloadAccess failed: %v", err)
		}
		dlTr, ok := dlAccess.Client.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("Download Transport 类型 = %T，期望 *http.Transport", dlAccess.Client.Transport)
		}
		if dlTr.DialContext == nil || dlTr.TLSHandshakeTimeout != 10*time.Second || dlTr.ResponseHeaderTimeout != 30*time.Second || dlTr.IdleConnTimeout != 90*time.Second || dlTr.MaxIdleConns != 100 || dlTr.Proxy == nil {
			t.Fatalf("Download proxy transport 超时配置异常: %+v", dlTr)
		}
	})
}
