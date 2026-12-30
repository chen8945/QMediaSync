package github

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/helpers"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestNormalizeAndRewriteMirrorURL(t *testing.T) {
	validCases := []struct {
		raw            string
		wantNormalized string
		target         string
		wantRewritten  string
	}{
		{
			raw:            "https://mirror.example.com/",
			wantNormalized: "https://mirror.example.com",
			target:         "https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz",
			wantRewritten:  "https://mirror.example.com/https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz",
		},
		{
			raw:            "HTTPS://MIRROR.EXAMPLE.COM/prefix///",
			wantNormalized: "https://mirror.example.com/prefix",
			target:         "https://objects.githubusercontent.com/assets/pkg.tar.gz",
			wantRewritten:  "https://mirror.example.com/prefix/https://objects.githubusercontent.com/assets/pkg.tar.gz",
		},
		{
			raw:            "https://mirror.example.com/proxy/{url}",
			wantNormalized: "https://mirror.example.com/proxy/{url}",
			target:         "https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/checksums.txt",
			wantRewritten:  "https://mirror.example.com/proxy/https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/checksums.txt",
		},
		{
			raw:            "https://mirror.example.com/fetch?url={url}",
			wantNormalized: "https://mirror.example.com/fetch?url={url}",
			target:         "https://release-assets.githubusercontent.com/files/pkg.zip",
			wantRewritten:  "https://mirror.example.com/fetch?url=" + url.QueryEscape("https://release-assets.githubusercontent.com/files/pkg.zip"),
		},
		{
			raw:            "https://gh-proxy.968899.xyz/",
			wantNormalized: "https://gh-proxy.968899.xyz",
			target:         "https://raw.githubusercontent.com/chen8945/QMediaSync/announcements/desc.json",
			wantRewritten:  "https://gh-proxy.968899.xyz/https://raw.githubusercontent.com/chen8945/QMediaSync/announcements/desc.json",
		},
	}

	for _, tc := range validCases {
		gotNorm, err := NormalizeMirrorURL(tc.raw)
		if err != nil {
			t.Fatalf("NormalizeMirrorURL(%q) 失败：%v", tc.raw, err)
		}
		if gotNorm != tc.wantNormalized {
			t.Fatalf("NormalizeMirrorURL(%q) = %q，期望 %q", tc.raw, gotNorm, tc.wantNormalized)
		}
		gotRewritten, err := RewriteMirrorURL(gotNorm, tc.target)
		if err != nil {
			t.Fatalf("RewriteMirrorURL(%q, %q) 失败：%v", gotNorm, tc.target, err)
		}
		if gotRewritten != tc.wantRewritten {
			t.Fatalf("RewriteMirrorURL(%q, %q) = %q，期望 %q", gotNorm, tc.target, gotRewritten, tc.wantRewritten)
		}
	}

	invalidMirrors := []string{
		"",
		"   ",
		"ftp://mirror.example.com",
		"socks5://mirror.example.com",
		"https://user:pass@mirror.example.com",
		"https://mirror.example.com/a/../b",
		"https://mirror.example.com/%2e%2e/secret",
		"https://mirror.example.com#frag",
		"https://mirror.example.com?token=1",
		"https://mirror.example.com/{url}/{url}",
		"https://{url}/prefix",
		"https://mirror.example.com:70000",
	}
	for _, raw := range invalidMirrors {
		if _, err := NormalizeMirrorURL(raw); err == nil {
			t.Errorf("NormalizeMirrorURL(%q) 应拒绝非法镜像地址", raw)
		}
	}

	invalidTargets := []string{
		"",
		"http://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz",
		"https://evil.example.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz",
		"https://github.com/../etc/passwd",
		"https://user:pass@github.com/chen8945/QMediaSync",
	}
	for _, target := range invalidTargets {
		if _, err := RewriteMirrorURL("https://mirror.example.com", target); err == nil {
			t.Errorf("RewriteMirrorURL(mirror, %q) 应拒绝非官方目标地址", target)
		}
	}
}

func TestFourTierPriorityAndFallback(t *testing.T) {
	t.Run("Tier1_自定义镜像零预探测下载且跟进官方CDN重定向", func(t *testing.T) {
		var customHits, directDownloadHits, builtinHits atomic.Int32
		customMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			customHits.Add(1)
			switch {
			case strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz"):
				http.Redirect(w, r, "https://objects.githubusercontent.com/assets/pkg.tar.gz", http.StatusFound)
			case strings.HasSuffix(r.URL.Path, "/https://objects.githubusercontent.com/assets/pkg.tar.gz"):
				_, _ = io.WriteString(w, "mirror-binary")
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer customMirror.Close()

		oldMirror := defaultGithubMirrorURL
		oldTransport := http.DefaultTransport
		t.Cleanup(func() {
			defaultGithubMirrorURL = oldMirror
			http.DefaultTransport = oldTransport
		})
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Host {
			case "github.com":
				directDownloadHits.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("direct")), Request: req}, nil
			case "gh-proxy.968899.xyz":
				builtinHits.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("builtin")), Request: req}, nil
			default:
				return oldTransport.RoundTrip(req)
			}
		})

		m := newManager("", customMirror.URL+"/")
		dlAccess, err := m.GetDownloadAccess(t.Context())
		if err != nil {
			t.Fatalf("GetDownloadAccess 失败：%v", err)
		}
		if customHits.Load() != 0 {
			t.Fatalf("确定性 Tier 1 通道不应发预探测请求，实际命中 %d 次", customHits.Load())
		}
		if dlAccess.Type != ConnectionTypeGitHubProxy || !dlAccess.IsCustomMirror || dlAccess.ProxyURL != customMirror.URL {
			t.Fatalf("dlAccess = %+v", dlAccess)
		}

		resp, err := dlAccess.Client.Get("https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz")
		if err != nil {
			t.Fatalf("通过自定义镜像下载失败：%v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(body) != "mirror-binary" {
			t.Fatalf("body = %q，期望 mirror-binary", body)
		}
		if directDownloadHits.Load() != 0 || builtinHits.Load() != 0 {
			t.Fatalf("Tier 1 不应访问直连或内置节点：direct=%d builtin=%d", directDownloadHits.Load(), builtinHits.Load())
		}
	})

	t.Run("Tier1_非法或不可达自定义镜像显式报错且绝不静默回退", func(t *testing.T) {
		var directHits, builtinHits atomic.Int32
		oldTransport := http.DefaultTransport
		oldLogger := helpers.AppLogger
		var logBuf bytes.Buffer
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
		t.Cleanup(func() {
			http.DefaultTransport = oldTransport
			helpers.AppLogger = oldLogger
		})
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "github.com" {
				directHits.Add(1)
			}
			if req.URL.Host == "gh-proxy.968899.xyz" {
				builtinHits.Add(1)
			}
			return nil, errors.New("unreachable mirror")
		})

		// 1. 非法含凭据镜像地址在获取客户端时即刻拒绝，不泄露凭据。
		mInvalid := newManager("", "https://alice:supersecret@mirror.example.com")
		_, err := mInvalid.GetDownloadAccess(t.Context())
		if !errors.Is(err, ErrCustomMirrorUnavailable) {
			t.Fatalf("非法镜像应返回 ErrCustomMirrorUnavailable，实际：%v", err)
		}
		if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "alice") {
			t.Fatalf("错误泄露了凭据：%q", err.Error())
		}

		// 2. 格式合法但网络不可达的自定义镜像在真实请求时包装 ErrCustomMirrorUnavailable，绝不回退。
		mDown := newManager("", "https://down-mirror.example.com")
		dlClient, err := mDown.GetDownloadClient(t.Context())
		if err != nil {
			t.Fatalf("GetDownloadClient 失败：%v", err)
		}
		_, err = dlClient.Get("https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz")
		if !errors.Is(err, ErrCustomMirrorUnavailable) {
			t.Fatalf("不可达自定义镜像请求应返回 ErrCustomMirrorUnavailable，实际：%v", err)
		}
		if directHits.Load() != 0 || builtinHits.Load() != 0 {
			t.Fatalf("自定义镜像失败不得回退直连或内置节点：direct=%d builtin=%d", directHits.Load(), builtinHits.Load())
		}
		if !strings.Contains(logBuf.String(), "自定义 GitHub 镜像不可用") {
			t.Fatalf("预期记录 WARN 日志，实际：%q", logBuf.String())
		}
	})

	t.Run("同时配置自定义镜像与出站代理时_下载走Tier1镜像_API走Tier2代理", func(t *testing.T) {
		var mirrorHits, proxyHits atomic.Int32
		customMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mirrorHits.Add(1)
			_, _ = io.WriteString(w, "from-mirror")
		}))
		defer customMirror.Close()

		proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxyHits.Add(1)
			_, _ = io.WriteString(w, "[]")
		}))
		defer proxyServer.Close()

		m := newManager(proxyServer.URL, customMirror.URL)
		dlClient, err := m.GetDownloadClient(t.Context())
		if err != nil {
			t.Fatalf("GetDownloadClient 失败：%v", err)
		}
		resp, err := dlClient.Get("https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz")
		if err != nil {
			t.Fatalf("下载失败：%v", err)
		}
		resp.Body.Close()
		if mirrorHits.Load() != 1 || proxyHits.Load() != 0 {
			t.Fatalf("下载应只走自定义镜像：mirror=%d proxy=%d", mirrorHits.Load(), proxyHits.Load())
		}

		apiClient, err := m.GetAPIClient(t.Context())
		if err != nil {
			t.Fatalf("GetAPIClient 失败：%v", err)
		}
		apiResp, err := apiClient.Get("http://api.github.test/repos/chen8945/QMediaSync/releases")
		if err != nil {
			t.Fatalf("API 请求失败：%v", err)
		}
		apiResp.Body.Close()
		if proxyHits.Load() != 1 {
			t.Fatalf("API 应走系统代理：proxy=%d", proxyHits.Load())
		}

		status := m.ActiveChannelStatus()
		if status.Mode != ChannelModeCustomMirror || !status.ProxyConfigured {
			t.Fatalf("ActiveChannelStatus() = %+v", status)
		}
	})

	t.Run("API无代理时按直连_自定义镜像_内置节点按需回退并缓存偏好", func(t *testing.T) {
		var downloadOnlyHits, apiCapableHits, builtinHits, directHits atomic.Int32

		downloadOnlyMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			downloadOnlyHits.Add(1)
			w.WriteHeader(http.StatusForbidden)
		}))
		defer downloadOnlyMirror.Close()

		apiCapableMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			apiCapableHits.Add(1)
			_, _ = io.WriteString(w, "[]")
		}))
		defer apiCapableMirror.Close()

		builtinMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			builtinHits.Add(1)
			_, _ = io.WriteString(w, "[]")
		}))
		defer builtinMirror.Close()

		oldMirror := defaultGithubMirrorURL
		oldTransport := http.DefaultTransport
		defaultGithubMirrorURL = builtinMirror.URL
		t.Cleanup(func() {
			defaultGithubMirrorURL = oldMirror
			http.DefaultTransport = oldTransport
		})
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "api.github.com" {
				directHits.Add(1)
				return nil, errors.New("api blocked")
			}
			return oldTransport.RoundTrip(req)
		})

		// 1. 支持 API 的自定义镜像在直连失败后胜出，不触达内置节点，且后续请求直接命中偏好不再撞直连。
		m1 := newManager("", apiCapableMirror.URL)
		c1, _ := m1.GetAPIClient(t.Context())
		resp, err := c1.Get("https://api.github.com/repos/chen8945/QMediaSync/releases")
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("支持 API 的自定义镜像应成功：resp=%v err=%v", resp, err)
		}
		resp.Body.Close()
		if builtinHits.Load() != 0 || apiCapableHits.Load() != 1 || directHits.Load() != 1 {
			t.Fatalf("计数异常：direct=%d apiCapable=%d builtin=%d", directHits.Load(), apiCapableHits.Load(), builtinHits.Load())
		}

		c1Again, _ := m1.GetAPIClient(t.Context())
		resp2, err := c1Again.Get("https://api.github.com/repos/chen8945/QMediaSync/releases")
		if err != nil || resp2.StatusCode != http.StatusOK {
			t.Fatalf("缓存命中自定义镜像应成功：resp=%v err=%v", resp2, err)
		}
		resp2.Body.Close()
		if directHits.Load() != 1 || apiCapableHits.Load() != 2 {
			t.Fatalf("命中偏好后不应再次尝试已失败的直连：direct=%d apiCapable=%d", directHits.Load(), apiCapableHits.Load())
		}

		// 2. 仅支持下载的自定义镜像返回 403 时，API 自动回退内置节点。
		m2 := newManager("", downloadOnlyMirror.URL)
		c2, _ := m2.GetAPIClient(t.Context())
		resp3, err := c2.Get("https://api.github.com/repos/chen8945/QMediaSync/releases")
		if err != nil || resp3.StatusCode != http.StatusOK {
			t.Fatalf("仅下载镜像拒 API 时应回退内置节点：resp=%v err=%v", resp3, err)
		}
		resp3.Body.Close()
		if downloadOnlyHits.Load() != 1 || builtinHits.Load() != 1 {
			t.Fatalf("期望尝试自定义镜像后回退内置节点：downloadOnly=%d builtin=%d", downloadOnlyHits.Load(), builtinHits.Load())
		}
	})

	t.Run("Tier2_不可达出站代理绝不回退且脱敏报错", func(t *testing.T) {
		var directHits, builtinHits atomic.Int32
		oldTransport := http.DefaultTransport
		oldLogger := helpers.AppLogger
		var logBuf bytes.Buffer
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
		t.Cleanup(func() {
			http.DefaultTransport = oldTransport
			helpers.AppLogger = oldLogger
		})
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "github.com" {
				directHits.Add(1)
			}
			if req.URL.Host == "gh-proxy.968899.xyz" {
				builtinHits.Add(1)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok")), Request: req}, nil
		})

		// 1. 合法代理构造的 Access.ProxyURL 必须脱敏；不可达时绝不回退且错误脱敏。
		m := newManager("http://alice:topsecret@127.0.0.1:1", "")
		dlAccess, err := m.GetDownloadAccess(t.Context())
		if err != nil {
			t.Fatalf("GetDownloadAccess 失败：%v", err)
		}
		if dlAccess.ProxyURL != "http://xxxxx:xxxxx@127.0.0.1:1" || strings.Contains(dlAccess.ProxyURL, "topsecret") {
			t.Fatalf("ProxyURL 未正确脱敏：%q", dlAccess.ProxyURL)
		}
		_, err = dlAccess.Client.Get("https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz")
		if !errors.Is(err, ErrProxyUnavailable) {
			t.Fatalf("代理不可达应返回 ErrProxyUnavailable，实际：%v", err)
		}
		if strings.Contains(err.Error(), "topsecret") || strings.Contains(err.Error(), "alice") || !strings.Contains(err.Error(), "xxxxx") {
			t.Fatalf("错误未正确脱敏：%q", err.Error())
		}
		if directHits.Load() != 0 || builtinHits.Load() != 0 {
			t.Fatalf("代理不可达不得回退直连或内置节点：direct=%d builtin=%d", directHits.Load(), builtinHits.Load())
		}

		// 2. 非法代理地址报错与 WARN 日志均不得泄露原始密码。
		mInvalid := newManager("http://user:topsecret@[::1:1080", "")
		_, err = mInvalid.GetDownloadAccess(t.Context())
		if !errors.Is(err, ErrProxyUnavailable) {
			t.Fatalf("无效代理应返回 ErrProxyUnavailable，实际：%v", err)
		}
		if strings.Contains(err.Error(), "topsecret") || strings.Contains(logBuf.String(), "topsecret") {
			t.Fatalf("错误或日志泄露了代理密码：err=%q log=%q", err.Error(), logBuf.String())
		}
	})

	t.Run("Tier3_Tier4_无配置时直连失败回退内置节点并在同会话锁定通道", func(t *testing.T) {
		var directHits, builtinHits atomic.Int32
		builtinMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			builtinHits.Add(1)
			_, _ = io.WriteString(w, "builtin-data")
		}))
		defer builtinMirror.Close()

		oldMirror := defaultGithubMirrorURL
		oldTransport := http.DefaultTransport
		defaultGithubMirrorURL = builtinMirror.URL
		t.Cleanup(func() {
			defaultGithubMirrorURL = oldMirror
			http.DefaultTransport = oldTransport
		})
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "github.com" {
				directHits.Add(1)
				return nil, errors.New("direct blocked")
			}
			return oldTransport.RoundTrip(req)
		})

		m := newManager("", "")
		dlClient, err := m.GetDownloadClient(t.Context())
		if err != nil {
			t.Fatalf("GetDownloadClient 失败：%v", err)
		}

		// 第一次下载触发直连失败 -> 回退内置节点并锁定会话。
		r1, err := dlClient.Get("https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz")
		if err != nil {
			t.Fatalf("下载发布包失败：%v", err)
		}
		r1.Body.Close()

		// 同会话后续下载 checksums.txt 必须直接走已锁定的内置节点，不再尝试直连。
		r2, err := dlClient.Get("https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/checksums.txt")
		if err != nil {
			t.Fatalf("下载校验文件失败：%v", err)
		}
		r2.Body.Close()

		if directHits.Load() != 1 || builtinHits.Load() != 2 {
			t.Fatalf("期望首次失败后会话锁定内置节点：direct=%d builtin=%d", directHits.Load(), builtinHits.Load())
		}
		status := m.ActiveChannelStatus()
		if status.Mode != ChannelModeBuiltinMirror || status.MirrorURL != builtinMirror.URL {
			t.Fatalf("ActiveChannelStatus() = %+v", status)
		}
	})
}

func TestActiveChannelStatusTTLExpiryAndSanitization(t *testing.T) {
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	m := newManager("", "")
	m.now = func() time.Time { return now }
	m.cacheValid = 10 * time.Minute

	// 1. 含查询令牌的自定义镜像展示时必须剥离敏感查询参数。
	m.UpdateNetworkConfig("", "https://mirror.example.com/fetch?token=secret123&url={url}")
	st := m.ActiveChannelStatus()
	if st.Mode != ChannelModeCustomMirror || st.MirrorURL != "https://mirror.example.com/fetch" || strings.Contains(st.MirrorURL, "secret123") {
		t.Fatalf("ActiveChannelStatus(custom) = %+v", st)
	}

	// 2. 清空配置后，仅 API 偏好切入内置节点不得影响“当前下载通道”展示；仅当下载偏好切入后才显示 builtin_mirror，并在 10 分钟后复位为 direct。
	m.UpdateNetworkConfig("", "")
	m.snapshot().apiPref.Store(&routePreference{
		route:     fallbackBuiltinMirror,
		expiresAt: now.Add(10 * time.Minute).UnixNano(),
	})
	if st := m.ActiveChannelStatus(); st.Mode != ChannelModeDirect {
		t.Fatalf("仅 API 偏好命中内置节点时，下载通道应保持 direct，实际：%+v", st)
	}
	m.snapshot().downloadPref.Store(&routePreference{
		route:     fallbackBuiltinMirror,
		expiresAt: now.Add(10 * time.Minute).UnixNano(),
	})
	if st := m.ActiveChannelStatus(); st.Mode != ChannelModeBuiltinMirror {
		t.Fatalf("有效期内应显示 builtin_mirror，实际：%+v", st)
	}

	now = now.Add(10*time.Minute + time.Second)
	if st := m.ActiveChannelStatus(); st.Mode != ChannelModeDirect || st.MirrorURL != "" {
		t.Fatalf("超过 10 分钟 TTL 后应复位为 direct，实际：%+v", st)
	}
}

func TestCancellationStopsFallbackImmediately(t *testing.T) {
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

	ctx, cancel := context.WithCancel(t.Context())
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		cancel()
		return nil, context.Canceled
	})

	m := newManager("", "")
	client, err := m.GetAPIClient(t.Context())
	if err != nil {
		t.Fatalf("GetAPIClient 失败：%v", err)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/chen8945/QMediaSync/releases", nil)
	if _, err := client.Do(req); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应返回 context.Canceled，实际：%v", err)
	}
	if builtinHits.Load() != 0 {
		t.Fatalf("调用方已取消时绝不应继续尝试兜底节点，builtinHits=%d", builtinHits.Load())
	}
}

func TestConcurrentUpdateNetworkConfigAndReadsRaceFree(t *testing.T) {
	m := newManager("", "")
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 40 {
				switch (id + j) % 3 {
				case 0:
					m.UpdateNetworkConfig("", "")
				case 1:
					m.UpdateNetworkConfig("http://user:secret@127.0.0.1:7890", "")
				case 2:
					m.UpdateNetworkConfig("", "https://mirror.example.com/proxy?token=abc&url={url}")
				}
			}
		}(i)
	}
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 60 {
				st := m.ActiveChannelStatus()
				if strings.Contains(st.MirrorURL, "secret") || strings.Contains(st.MirrorURL, "token=") {
					t.Errorf("并发读取泄露敏感信息：%+v", st)
				}
				_, _ = m.GetAPIAccess(t.Context())
				_, _ = m.GetDownloadAccess(t.Context())
				_ = m.HTTPProxy()
				_ = m.CustomMirrorURL()
			}
		}()
	}
	wg.Wait()
}

func TestDirectAndMirrorIgnoreEnvProxyAndKeepBoundedTimeouts(t *testing.T) {
	var envProxyHits atomic.Int32
	envProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		envProxyHits.Add(1)
		w.WriteHeader(http.StatusTeapot)
	}))
	defer envProxy.Close()

	t.Setenv("HTTP_PROXY", envProxy.URL)
	t.Setenv("HTTPS_PROXY", envProxy.URL)
	t.Setenv("NO_PROXY", "")

	noEnvTr := newNoEnvProxyTransport()
	if noEnvTr.Proxy != nil {
		t.Fatal("newNoEnvProxyTransport 必须显式设置 Proxy: nil 以隔离环境变量代理")
	}
	if noEnvTr.DialContext == nil || noEnvTr.TLSHandshakeTimeout != 10*time.Second || noEnvTr.ResponseHeaderTimeout != 30*time.Second || noEnvTr.IdleConnTimeout != 90*time.Second || noEnvTr.MaxIdleConns != 100 {
		t.Fatalf("newNoEnvProxyTransport 超时配置异常：%+v", noEnvTr)
	}

	proxyURL, _ := url.Parse("http://127.0.0.1:7890")
	proxyTr := newProxyTransport(proxyURL)
	if proxyTr.Proxy == nil || proxyTr.TLSHandshakeTimeout != 10*time.Second || proxyTr.ResponseHeaderTimeout != 30*time.Second {
		t.Fatalf("newProxyTransport 超时配置异常：%+v", proxyTr)
	}

	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mirror.Close()

	m := newManager("", mirror.URL)
	dlClient, err := m.GetDownloadClient(t.Context())
	if err != nil {
		t.Fatalf("GetDownloadClient 失败：%v", err)
	}
	resp, err := dlClient.Get("https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("自定义镜像直连请求失败：resp=%v err=%v", resp, err)
	}
	resp.Body.Close()
	if envProxyHits.Load() != 0 {
		t.Fatalf("直连/镜像通道绝不应受环境变量代理劫持，envProxyHits=%d", envProxyHits.Load())
	}
}

func TestTestMirrorConnection(t *testing.T) {
	UpdateNetworkConfig("http://127.0.0.1:7890", "https://active.example.com")
	t.Cleanup(func() { UpdateNetworkConfig("", "") })
	initialStatus := GetManager().ActiveChannelStatus()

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

	unreachableMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer unreachableMirror.Close()

	if latency, err := TestMirrorConnection(t.Context(), prefixMirror.URL+"/"); err != nil || latency < 0 {
		t.Fatalf("前缀镜像测试失败：latency=%v err=%v", latency, err)
	}
	if latency, err := TestMirrorConnection(t.Context(), rangeOnlyMirror.URL); err != nil || latency < 0 {
		t.Fatalf("HEAD 405 回退 Range GET 应成功：latency=%v err=%v", latency, err)
	}
	if latency, err := TestMirrorConnection(t.Context(), templateMirror.URL+"/fetch?url={url}"); err != nil || latency < 0 {
		t.Fatalf("模板镜像测试失败：latency=%v err=%v", latency, err)
	}
	if _, err := TestMirrorConnection(t.Context(), unreachableMirror.URL); err == nil {
		t.Fatal("返回 403 的镜像测试应失败")
	}
	if _, err := TestMirrorConnection(t.Context(), "https://user:secret@mirror.example.com"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("含凭据镜像应报错且不泄露密码：%v", err)
	}

	if GetManager().ActiveChannelStatus() != initialStatus || GetManager().CustomMirrorURL() != "https://active.example.com" {
		t.Fatal("TestMirrorConnection 不得修改全局管理器状态")
	}
}

func TestDownloadRedirectSecondHopFailureFallsBackToBuiltinMirror(t *testing.T) {
	var directFirstHop, directSecondHop, builtinHits atomic.Int32
	builtinMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		builtinHits.Add(1)
		switch {
		case strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz"):
			http.Redirect(w, r, "https://release-assets.githubusercontent.com/files/pkg.tar.gz", http.StatusFound)
		case strings.HasSuffix(r.URL.Path, "/https://release-assets.githubusercontent.com/files/pkg.tar.gz"):
			_, _ = io.WriteString(w, "builtin-archive")
		case strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/checksums.txt"):
			_, _ = io.WriteString(w, "builtin-checksums")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer builtinMirror.Close()

	oldMirror := defaultGithubMirrorURL
	oldTransport := http.DefaultTransport
	defaultGithubMirrorURL = builtinMirror.URL
	t.Cleanup(func() {
		defaultGithubMirrorURL = oldMirror
		http.DefaultTransport = oldTransport
	})

	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Host {
		case "github.com":
			directFirstHop.Add(1)
			resp := &http.Response{
				StatusCode: http.StatusFound,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}
			resp.Header.Set("Location", "https://release-assets.githubusercontent.com/files/pkg.tar.gz")
			return resp, nil
		case "release-assets.githubusercontent.com":
			directSecondHop.Add(1)
			return nil, errors.New("cdn blocked")
		default:
			return oldTransport.RoundTrip(req)
		}
	})

	m := newManager("", "")
	dlClient, err := m.GetDownloadClient(t.Context())
	if err != nil {
		t.Fatalf("GetDownloadClient 失败：%v", err)
	}

	resp, err := dlClient.Get("https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz")
	if err != nil {
		t.Fatalf("第 2 跳 CDN 失败后应兜底至内置加速节点：%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "builtin-archive" {
		t.Fatalf("body = %q，期望 builtin-archive", body)
	}

	// 同会话后续请求应已锁定在内置加速节点，不再重新撞直连。
	resp2, err := dlClient.Get("https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/checksums.txt")
	if err != nil {
		t.Fatalf("校验文件下载失败：%v", err)
	}
	resp2.Body.Close()

	if directFirstHop.Load() != 1 || directSecondHop.Load() != 1 || builtinHits.Load() != 3 {
		t.Fatalf("期望直连第 2 跳失败后切内置节点并锁定：firstHop=%d secondHop=%d builtin=%d",
			directFirstHop.Load(), directSecondHop.Load(), builtinHits.Load())
	}
	if st := m.ActiveChannelStatus(); st.Mode != ChannelModeBuiltinMirror {
		t.Fatalf("ActiveChannelStatus() = %+v，期望 builtin_mirror", st)
	}
}

func TestCustomAPIMirrorRedirectSucceedsWithoutFalseFallback(t *testing.T) {
	var customRedirectHits, customFinalHits, builtinHits atomic.Int32
	customMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/releases" {
			customFinalHits.Add(1)
			_, _ = io.WriteString(w, `[{"tag_name":"v2.0.0"}]`)
			return
		}
		customRedirectHits.Add(1)
		http.Redirect(w, r, "/v2/releases", http.StatusFound)
	}))
	defer customMirror.Close()

	builtinMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		builtinHits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer builtinMirror.Close()

	oldMirror := defaultGithubMirrorURL
	oldTransport := http.DefaultTransport
	defaultGithubMirrorURL = builtinMirror.URL
	t.Cleanup(func() {
		defaultGithubMirrorURL = oldMirror
		http.DefaultTransport = oldTransport
	})
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "api.github.com" {
			return nil, errors.New("direct api blocked")
		}
		return oldTransport.RoundTrip(req)
	})

	m := newManager("", customMirror.URL)
	apiClient, err := m.GetAPIClient(t.Context())
	if err != nil {
		t.Fatalf("GetAPIClient 失败：%v", err)
	}
	resp, err := apiClient.Get("https://api.github.com/repos/chen8945/QMediaSync/releases")
	if err != nil {
		t.Fatalf("自定义 API 镜像正常 302 重定向不应被误判失败：%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "v2.0.0") {
		t.Fatalf("响应异常：status=%d body=%q", resp.StatusCode, body)
	}
	if customRedirectHits.Load() != 1 || customFinalHits.Load() != 1 || builtinHits.Load() != 0 {
		t.Fatalf("计数异常：redirect=%d final=%d builtin=%d", customRedirectHits.Load(), customFinalHits.Load(), builtinHits.Load())
	}
}

func TestSlowDirectHeaderTimeoutFallsBackBeforeOuterDeadline(t *testing.T) {
	var directHits, builtinHits atomic.Int32
	builtinMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		builtinHits.Add(1)
		_, _ = io.WriteString(w, `[{"tag_name":"v3.0.0"}]`)
	}))
	defer builtinMirror.Close()

	oldMirror := defaultGithubMirrorURL
	oldTransport := http.DefaultTransport
	defaultGithubMirrorURL = builtinMirror.URL
	t.Cleanup(func() {
		defaultGithubMirrorURL = oldMirror
		http.DefaultTransport = oldTransport
	})
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "api.github.com" {
			directHits.Add(1)
			// 模拟已建连但迟迟不吐响应头的慢直连，阻塞直到本候选预算上下文取消。
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		return oldTransport.RoundTrip(req)
	})

	m := newManager("", "")
	m.directFallbackLimit = 80 * time.Millisecond

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	apiClient, err := m.GetAPIClient(ctx)
	if err != nil {
		t.Fatalf("GetAPIClient 失败：%v", err)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/chen8945/QMediaSync/releases", nil)
	resp, err := apiClient.Do(req)
	if err != nil {
		t.Fatalf("慢直连超首包预算后应在整体超时前切至内置节点：%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "v3.0.0") || directHits.Load() != 1 || builtinHits.Load() != 1 {
		t.Fatalf("期望慢直连让出预算给内置节点：body=%q direct=%d builtin=%d", body, directHits.Load(), builtinHits.Load())
	}
}

func TestFallbackPreferenceFixedWindowDoesNotSlide(t *testing.T) {
	var directBlocked atomic.Bool
	directBlocked.Store(true)
	var directHits, builtinHits atomic.Int32

	builtinMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		builtinHits.Add(1)
		_, _ = io.WriteString(w, "[]")
	}))
	defer builtinMirror.Close()

	oldMirror := defaultGithubMirrorURL
	oldTransport := http.DefaultTransport
	defaultGithubMirrorURL = builtinMirror.URL
	t.Cleanup(func() {
		defaultGithubMirrorURL = oldMirror
		http.DefaultTransport = oldTransport
	})
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "api.github.com" {
			directHits.Add(1)
			if directBlocked.Load() {
				return nil, errors.New("direct blocked")
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("[]")), Request: req}, nil
		}
		return oldTransport.RoundTrip(req)
	})

	now := time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC)
	m := newManager("", "")
	m.now = func() time.Time { return now }
	m.cacheValid = 10 * time.Minute

	doReq := func() {
		c, err := m.GetAPIClient(t.Context())
		if err != nil {
			t.Fatalf("GetAPIClient 失败：%v", err)
		}
		resp, err := c.Get("https://api.github.com/repos/chen8945/QMediaSync/releases")
		if err != nil {
			t.Fatalf("API 请求失败：%v", err)
		}
		resp.Body.Close()
	}

	// t=0：直连失败切内置节点，记录到期时间为 t=10m。
	doReq()
	if directHits.Load() != 1 || builtinHits.Load() != 1 {
		t.Fatalf("t=0 计数异常：direct=%d builtin=%d", directHits.Load(), builtinHits.Load())
	}

	// t=9m：窗口内继续直接走内置节点，但不得把到期时间滑动顺延到 t=19m。
	now = now.Add(9 * time.Minute)
	doReq()
	if directHits.Load() != 1 || builtinHits.Load() != 2 {
		t.Fatalf("t=9m 应命中内置偏好：direct=%d builtin=%d", directHits.Load(), builtinHits.Load())
	}

	// t=10m+1s（距首次选中已满 10 分钟，仅距上次请求 1 分钟）：固定窗口到期，恢复尝试直连并成功切回直连。
	directBlocked.Store(false)
	now = now.Add(time.Minute + time.Second)
	doReq()
	if directHits.Load() != 2 || builtinHits.Load() != 2 {
		t.Fatalf("t=10m+1s 固定窗口到期应重新尝试直连：direct=%d builtin=%d", directHits.Load(), builtinHits.Load())
	}
	if st := m.ActiveChannelStatus(); st.Mode != ChannelModeDirect {
		t.Fatalf("恢复直连后 ActiveChannelStatus() = %+v，期望 direct", st)
	}
}

func TestErrorStatusWithStalledBodyFallsBackImmediately(t *testing.T) {
	var directHits, builtinHits atomic.Int32
	builtinMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		builtinHits.Add(1)
		_, _ = io.WriteString(w, "builtin-ok")
	}))
	defer builtinMirror.Close()

	oldMirror := defaultGithubMirrorURL
	oldTransport := http.DefaultTransport
	defaultGithubMirrorURL = builtinMirror.URL
	t.Cleanup(func() {
		defaultGithubMirrorURL = oldMirror
		http.DefaultTransport = oldTransport
	})

	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "github.com" {
			directHits.Add(1)
			// 返回 503 响应头但正文永不结束，验证切流不会因读取错误正文而卡死。
			pr, pw := io.Pipe()
			go func() {
				<-req.Context().Done()
				_ = pw.CloseWithError(req.Context().Err())
			}()
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Header:     make(http.Header),
				Body:       pr,
				Request:    req,
			}, nil
		}
		return oldTransport.RoundTrip(req)
	})

	m := newManager("", "")
	dlClient, err := m.GetDownloadClient(t.Context())
	if err != nil {
		t.Fatalf("GetDownloadClient 失败：%v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/pkg.tar.gz", nil)
	resp, err := dlClient.Do(req)
	if err != nil {
		t.Fatalf("503 正文停滞时应立即兜底至内置加速节点：%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "builtin-ok" || directHits.Load() != 1 || builtinHits.Load() != 1 {
		t.Fatalf("结果异常：body=%q direct=%d builtin=%d", body, directHits.Load(), builtinHits.Load())
	}
}
