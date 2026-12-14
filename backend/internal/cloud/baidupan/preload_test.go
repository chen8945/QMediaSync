package baidupan

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type preloadTransportFunc func(*http.Request) (*http.Response, error)

func (f preloadTransportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPreloadDownloadURLBoundedSingleRequest(t *testing.T) {
	for _, tc := range []struct {
		name, body, location, encoding string
		status                         int
		wantOK, transient, risk, auth  bool
		code                           int
	}{
		{name: "valid", body: `{"errno":0,"list":[{"fs_id":123,"dlink":"https://d.pcs.baidu.com/file?key=a%2Bb"}]}`, wantOK: true},
		{name: "empty", body: `{"errno":0,"list":[{"fs_id":123,"dlink":""}]}`},
		{name: "relative", body: `{"errno":0,"list":[{"fs_id":123,"dlink":"/file"}]}`},
		{name: "unknown-domain", body: `{"errno":0,"list":[{"fs_id":123,"dlink":"https://media.invalid/file"}]}`},
		{name: "115-domain", body: `{"errno":0,"list":[{"fs_id":123,"dlink":"https://a.115cdn.net/file"}]}`},
		{name: "userinfo", body: `{"errno":0,"list":[{"fs_id":123,"dlink":"https://secret@d.pcs.baidu.com/file"}]}`},
		{name: "fragment", body: `{"errno":0,"list":[{"fs_id":123,"dlink":"https://d.pcs.baidu.com/file#part"}]}`},
		{name: "wrong-file", body: `{"errno":0,"list":[{"fs_id":124,"dlink":"https://d.pcs.baidu.com/file"}]}`},
		{name: "missing-file-id", body: `{"errno":0,"list":[{"dlink":"https://d.pcs.baidu.com/file"}]}`},
		{name: "zero-file-id", body: `{"errno":0,"list":[{"fs_id":0,"dlink":"https://d.pcs.baidu.com/file"}]}`},
		{name: "directory", body: `{"errno":0,"list":[{"fs_id":123,"isdir":1,"dlink":"https://d.pcs.baidu.com/file"}]}`},
		{name: "missing-state", body: `{"list":[{"dlink":"https://d.pcs.baidu.com/file"}]}`},
		{name: "invalid-tail", body: `{"errno":0,"list":[{"dlink":"https://d.pcs.baidu.com/file"}]}garbage`},
		{name: "empty-list", body: `{"errno":0,"list":[]}`},
		{name: "html", body: `<html>do-not-log-secret</html>`},
		{name: "gzip", body: `{"errno":0,"list":[{"dlink":"https://d.pcs.baidu.com/file"}]}`, encoding: "gzip"},
		{name: "large", body: `{"errno":0,"padding":"` + strings.Repeat("x", 65536) + `","list":[{"dlink":"https://d.pcs.baidu.com/file"}]}`},
		{name: "redirect", status: 302, location: "https://d.pcs.baidu.com/media", body: `{}`},
		{name: "temporary", status: 503, body: `{}`, transient: true},
		{name: "unknown-business-first", status: 503, body: `{"errno":991122}`, code: 991122},
		{name: "risk", status: 429, body: `{}`, risk: true},
		{name: "risk-business", body: `{"errno":31034}`, risk: true, code: 31034},
		{name: "auth", body: `{"errno":-6}`, auth: true, code: -6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			client := NewBaiDuPanClientWithToken("token&private")
			mockTransport := preloadTransportFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/rest/2.0/xpan/multimedia" ||
					r.URL.Query().Get("method") != "filemetas" || r.URL.Query().Get("fsids") != "[123]" ||
					r.URL.Query().Get("dlink") != "1" || r.URL.Query().Get("access_token") != "token&private" ||
					r.UserAgent() != defaultUserAgent || r.Header.Get("Accept-Encoding") != "identity" || r.Header.Get("Cookie") != "" {
					t.Error("后台未沿用安全文件元数据请求")
				}
				status := tc.status
				if status == 0 {
					status = 200
				}
				return &http.Response{StatusCode: status, Header: http.Header{
					"Content-Type": {"application/json"}, "Location": {tc.location}, "Content-Encoding": {tc.encoding}, "Retry-After": {"1800"},
				}, Body: io.NopCloser(strings.NewReader(tc.body)), Request: r}, nil
			})
			client.SetTransport(mockTransport)
			beforeHTTP := client.ensureHTTPClient().HTTPClient()
			result, err := client.GetPreloadDownloadURL(t.Context(), "123")
			if tc.wantOK {
				parsed, parseErr := url.Parse(result)
				if err != nil || parseErr != nil || parsed.Query().Get("access_token") != "token&private" || !strings.Contains(result, "key=a%2Bb") {
					t.Fatalf("有效签名未完整保留：%v", err)
				}
			} else {
				failure, ok := errors.AsType[*PreloadDownloadError](err)
				if !ok || result != "" || failure.Code != tc.code || failure.Transient != tc.transient || failure.Risk != tc.risk || failure.Unauthorized != tc.auth || failure.RetryAfter != 30*time.Minute {
					t.Fatalf("分类不符：%+v", failure)
				}
				if strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "http") {
					t.Fatal("错误泄漏了外部文字")
				}
			}
			afterHTTP := client.ensureHTTPClient().HTTPClient()
			if calls.Load() != 1 || afterHTTP != beforeHTTP || afterHTTP.CheckRedirect != nil {
				t.Fatal("出现隐式重试、跟随跳转或共享配置修改")
			}
		})
	}
}

func TestPreloadDownloadURLNetworkAndCancellation(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		client := NewBaiDuPanClientWithToken("private")
		client.SetTransport(preloadTransportFunc(func(r *http.Request) (*http.Response, error) {
			if canceled {
				return nil, context.Canceled
			}
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("temporary-private")}
		}))
		ctx, cancel := context.WithCancel(t.Context())
		if canceled {
			cancel()
		}
		_, err := client.GetPreloadDownloadURL(ctx, "123")
		cancel()
		if canceled {
			if !errors.Is(err, context.Canceled) {
				t.Fatal("未保留取消")
			}
		} else if failure, ok := errors.AsType[*PreloadDownloadError](err); !ok || !failure.Transient {
			t.Fatal("未分类连接错误")
		}
	}
}

func TestNewPreloadClientSharesDirectPooledTransport(t *testing.T) {
	defaultConfigMu.RLock()
	previousProxy := defaultProxyURL
	defaultConfigMu.RUnlock()
	t.Cleanup(func() {
		_ = SetHTTPProxy(previousProxy)
	})
	if err := SetHTTPProxy(""); err != nil {
		t.Fatalf("SetHTTPProxy(\"\") error = %v", err)
	}

	c1 := NewPreloadClient("token-a")
	c2 := NewPreloadClient("token-b")

	if c1.getAccessToken() != "token-a" || c2.getAccessToken() != "token-b" {
		t.Fatalf("preload clients should retain isolated tokens: c1=%q c2=%q", c1.getAccessToken(), c2.getAccessToken())
	}

	hc1 := c1.ensureHTTPClient()
	hc2 := c2.ensureHTTPClient()
	if hc1 != hc2 {
		t.Fatal("NewPreloadClient should reuse the same shared cloudkit.Client")
	}

	fb1, ok1 := hc1.HTTPClient().Transport.(defaultFallbackRoundTripper)
	fb2, ok2 := hc2.HTTPClient().Transport.(defaultFallbackRoundTripper)
	if !ok1 || !ok2 {
		t.Fatalf("NewPreloadClient should wrap shared direct pool in defaultFallbackRoundTripper: tr1=%T tr2=%T", hc1.HTTPClient().Transport, hc2.HTTPClient().Transport)
	}
	tr1, ok1 := fb1.base.(*http.Transport)
	tr2, ok2 := fb2.base.(*http.Transport)
	if !ok1 || !ok2 || tr1 == nil || tr1 != tr2 {
		t.Fatalf("NewPreloadClient should share a single *http.Transport base: tr1=%T(%p) tr2=%T(%p)", fb1.base, tr1, fb2.base, tr2)
	}
	if tr1.Proxy != nil {
		t.Fatal("shared preload transport must set Proxy = nil (no env proxy)")
	}
	if err := c1.Close(); err != nil {
		t.Fatalf("Close() on preload client returned error: %v", err)
	}
	if got, ok := c2.ensureHTTPClient().HTTPClient().Transport.(defaultFallbackRoundTripper); !ok || got.base != tr1 {
		t.Fatal("Close() on one preload client must not affect shared transport")
	}

	// SetTransport 仅影响当前实例，不得污染共享预加载客户端。
	custom := preloadTransportFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("custom")
	})
	c1.SetTransport(custom)
	if got, ok := c2.ensureHTTPClient().HTTPClient().Transport.(defaultFallbackRoundTripper); !ok || got.base != tr1 {
		t.Fatal("SetTransport on a preload client must not mutate shared transport")
	}
}

func TestNewPreloadClientHonorsDefaultTransportAndSetHTTPProxy(t *testing.T) {
	defaultConfigMu.RLock()
	previousProxy := defaultProxyURL
	defaultConfigMu.RUnlock()
	t.Cleanup(func() {
		_ = SetHTTPProxy(previousProxy)
	})
	if err := SetHTTPProxy(""); err != nil {
		t.Fatalf("SetHTTPProxy(\"\") error = %v", err)
	}

	t.Run("honors_default_transport_override_when_direct", func(t *testing.T) {
		previousTransport := http.DefaultTransport
		var calls atomic.Int32
		http.DefaultTransport = preloadTransportFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"errno":0,"list":[{"fs_id":123,"dlink":"https://d.pcs.baidu.com/file?k=1"}]}`)),
				Request:    r,
			}, nil
		})
		t.Cleanup(func() { http.DefaultTransport = previousTransport })

		client := NewPreloadClient("tok-default-rt")
		got, err := client.GetPreloadDownloadURL(t.Context(), "123")
		if err != nil || !strings.Contains(got, "access_token=tok-default-rt") || calls.Load() != 1 {
			t.Fatalf("GetPreloadDownloadURL via http.DefaultTransport override = (%q, %v), calls=%d", got, err, calls.Load())
		}
	})

	t.Run("rebuilds_shared_client_on_SetHTTPProxy_and_restores_direct_pool", func(t *testing.T) {
		directClient := NewPreloadClient("tok-1").ensureHTTPClient()

		// 无效代理必须报错且不破坏现有共享直连客户端。
		if err := SetHTTPProxy("ftp://invalid-proxy:21"); err == nil {
			t.Fatal("SetHTTPProxy(invalid) = nil, want error")
		}
		if got := NewPreloadClient("tok-still-direct").ensureHTTPClient(); got != directClient {
			t.Fatal("failed SetHTTPProxy must not replace shared preload client")
		}

		// 切换到有效代理后，新预加载客户端应共享带代理的 *http.Transport。
		if err := SetHTTPProxy("http://127.0.0.1:8080"); err != nil {
			t.Fatalf("SetHTTPProxy(valid) error = %v", err)
		}
		p1 := NewPreloadClient("tok-p1").ensureHTTPClient()
		p2 := NewPreloadClient("tok-p2").ensureHTTPClient()
		if p1 == directClient || p1 != p2 {
			t.Fatal("SetHTTPProxy should swap shared preload client to a new shared proxy client")
		}
		proxyTr, ok := p1.HTTPClient().Transport.(*http.Transport)
		if !ok || proxyTr == nil || proxyTr.Proxy == nil {
			t.Fatalf("proxied preload transport = %T (Proxy=%v), want *http.Transport with non-nil Proxy", p1.HTTPClient().Transport, proxyTr)
		}

		// 清空代理后恢复 defaultFallbackRoundTripper 包裹的直连连接池（Proxy == nil）。
		if err := SetHTTPProxy(""); err != nil {
			t.Fatalf("SetHTTPProxy(\"\") error = %v", err)
		}
		d1 := NewPreloadClient("tok-d1").ensureHTTPClient()
		d2 := NewPreloadClient("tok-d2").ensureHTTPClient()
		if d1 == p1 || d1 != d2 {
			t.Fatal("clearing SetHTTPProxy should swap back to a shared direct preload client")
		}
		fb, ok := d1.HTTPClient().Transport.(defaultFallbackRoundTripper)
		if !ok {
			t.Fatalf("restored preload transport = %T, want defaultFallbackRoundTripper", d1.HTTPClient().Transport)
		}
		directTr, ok := fb.base.(*http.Transport)
		if !ok || directTr == nil || directTr.Proxy != nil {
			t.Fatalf("restored preload base transport = %T (Proxy=%v), want *http.Transport with Proxy == nil", fb.base, directTr)
		}
	})
}
