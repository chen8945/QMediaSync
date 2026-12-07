package github

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestInitManager(t *testing.T) {
	// 重置默认管理器
	defaultManager = nil

	InitManager("http://proxy.example.com:8080")

	if defaultManager == nil {
		t.Error("InitManager 应创建非 nil 的管理器")
	}

	if defaultManager.testTimeout != 3*time.Second {
		t.Errorf("期望超时时间为 3 秒，实际为 %v", defaultManager.testTimeout)
	}

	if defaultManager.cacheValid != 10*time.Minute {
		t.Errorf("期望缓存有效期为 10 分钟，实际为 %v", defaultManager.cacheValid)
	}

	if defaultManager.httpProxy != "http://proxy.example.com:8080" {
		t.Errorf("期望 HTTP 代理为 http://proxy.example.com:8080，实际为 %v", defaultManager.httpProxy)
	}

	// 验证 GitHubProxyURL 常量
	if GithubProxyURL != "https://gh.llkk.cc" {
		t.Errorf("期望 GitHubProxyURL 为 https://gh.llkk.cc，实际为 %v", GithubProxyURL)
	}
}

func TestGetManager(t *testing.T) {
	// 重置默认管理器
	defaultManager = nil

	manager := GetManager()

	if manager == nil {
		t.Error("GetManager 应返回非 nil 的管理器")
	}

	// 再次调用应返回同一个实例
	manager2 := GetManager()
	if manager != manager2 {
		t.Error("GetManager 应返回单例")
	}
}

func TestManager_TestConnection(t *testing.T) {
	manager := &Manager{
		testTimeout: 3 * time.Second,
	}

	tests := []struct {
		name     string
		connType ConnectionType
		proxyURL string
	}{
		{
			name:     "测试直连",
			connType: ConnectionTypeDirect,
			proxyURL: "",
		},
		{
			name:     "测试无效代理",
			connType: ConnectionTypeProxy,
			proxyURL: "http://invalid-proxy:8080",
		},
		{
			name:     "测试无效 GitHub 代理",
			connType: ConnectionTypeGitHubProxy,
			proxyURL: "http://invalid-github-proxy:8080",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// 这里只验证不会 panic，结果可能因环境而异。
			got := manager.TestConnection(tt.connType, tt.proxyURL)
			t.Logf("连接测试结果: %v (连接类型: %s, 代理: %s)", got, tt.connType, tt.proxyURL)
		})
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

func TestManager_GetBestConnection(t *testing.T) {
	manager := &Manager{
		testTimeout: 3 * time.Second,
		cacheValid:  10 * time.Minute,
	}

	// 测试获取最佳连接
	access, err := manager.GetBestConnection()
	if err != nil {
		t.Logf("获取 GitHub 连接失败（可能网络不可达）: %v", err)
		return
	}

	if access == nil {
		t.Error("access 不应为 nil")
	}

	if access.Client == nil {
		t.Error("Client 不应为 nil")
	}

	if access.LastTested.IsZero() {
		t.Error("LastTested不应为零值")
	}

	// 验证缓存
	access2, err := manager.GetBestConnection()
	if err != nil {
		t.Error("第二次调用不应失败")
	}

	if access2.Type != access.Type {
		t.Errorf("缓存失败: 第一次 %s, 第二次 %s", access.Type, access2.Type)
	}

	// Cached 字段表示是否从缓存读取，第二次调用应该是 true。
	if !access2.Cached {
		t.Error("第二次调用应使用缓存（Cached 应为 true）")
	}
}

func TestManager_GetClient(t *testing.T) {
	manager := &Manager{
		testTimeout: 3 * time.Second,
		cacheValid:  10 * time.Minute,
	}

	client, err := manager.GetClient()
	if err != nil {
		t.Logf("获取 GitHub 客户端失败（可能网络不可达）: %v", err)
		return
	}

	if client == nil {
		t.Error("Client 不应为 nil")
	}

	if client.Timeout != 30*time.Second {
		t.Errorf("Client 超时应为 30 秒，实际为 %v", client.Timeout)
	}
}

func TestManager_GetClientWithCache_NoCache(t *testing.T) {
	manager := &Manager{
		testTimeout: 3 * time.Second,
		cacheValid:  10 * time.Minute,
	}

	// 没有缓存时调用
	_, err := manager.GetClientWithCache()
	if err == nil {
		t.Error("没有缓存时应返回错误")
	}
}

func TestManager_GetClientWithCache_WithCache(t *testing.T) {
	manager := &Manager{
		testTimeout: 3 * time.Second,
		cacheValid:  10 * time.Minute,
		current: &GitHubAccess{
			Type:   ConnectionTypeDirect,
			Client: &http.Client{Timeout: 30 * time.Second},
		},
	}

	client, err := manager.GetClientWithCache()
	if err != nil {
		t.Errorf("有缓存时不应返回错误: %v", err)
	}

	if client == nil {
		t.Error("Client 不应为 nil")
	}
}

func TestManager_ClearCache(t *testing.T) {
	manager := &Manager{
		testTimeout: 3 * time.Second,
		cacheValid:  10 * time.Minute,
	}

	// 设置缓存
	manager.current = &GitHubAccess{
		Type:       ConnectionTypeDirect,
		Client:     &http.Client{Timeout: 30 * time.Second},
		LastTested: time.Now(),
		Cached:     true,
	}

	// 清除缓存
	manager.ClearCache()

	if manager.current != nil {
		t.Error("缓存应被清除")
	}
}

func TestManager_ConnectionPriority(t *testing.T) {
	// 这个测试模拟有缓存的场景
	manager := &Manager{
		testTimeout: 3 * time.Second,
		cacheValid:  10 * time.Minute,
	}

	// 先设置一个代理缓存
	proxyURL := "http://proxy.example.com:8080"
	proxy, _ := url.Parse(proxyURL)

	manager.current = &GitHubAccess{
		Type: ConnectionTypeProxy,
		Client: &http.Client{
			Timeout:   30 * time.Second,
			Transport: &http.Transport{Proxy: http.ProxyURL(proxy)},
		},
		ProxyURL:   proxyURL,
		LastTested: time.Now(),
		Cached:     true,
	}

	// 应该立即返回缓存的代理连接
	access, err := manager.GetBestConnection()
	if err != nil {
		t.Errorf("应返回缓存的连接: %v", err)
	}

	if access.Type != ConnectionTypeProxy {
		t.Errorf("应返回代理连接，实际为%v", access.Type)
	}

	if !access.Cached {
		t.Error("应标记为缓存")
	}
}

func TestConnectionType_String(t *testing.T) {
	tests := []struct {
		name string
		ct   ConnectionType
		want string
	}{
		{
			name: "直连",
			ct:   ConnectionTypeDirect,
			want: "direct",
		},
		{
			name: "代理",
			ct:   ConnectionTypeProxy,
			want: "proxy",
		},
		{
			name: "GitHub 代理",
			ct:   ConnectionTypeGitHubProxy,
			want: "github_proxy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if string(tt.ct) != tt.want {
				t.Errorf("期望%q, 实际%q", tt.want, tt.ct)
			}
		})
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
