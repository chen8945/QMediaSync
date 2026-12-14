package baidupan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/helpers"
)

// failingRefreshTransport 让刷新请求始终返回网络错误，并统计尝试次数
type failingRefreshTransport struct {
	networkErr error
	requests   atomic.Int32
}

func (t *failingRefreshTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests.Add(1)
	return nil, t.networkErr
}

func setupRefreshRelayTest(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	oldKey := helpers.OAuthRelayEncryptionKey
	oldAuthServer := authServerURL
	oldCount, oldDelay, oldGrace := refreshRetryCount, refreshRetryDelay, refreshDispatchGrace
	refreshRetryCount, refreshRetryDelay = 5, time.Millisecond
	t.Cleanup(func() {
		helpers.OAuthRelayEncryptionKey = oldKey
		authServerURL = oldAuthServer
		refreshRetryCount, refreshRetryDelay, refreshDispatchGrace = oldCount, oldDelay, oldGrace
	})
	helpers.OAuthRelayEncryptionKey = "test-relay-key"
	if handler != nil {
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		authServerURL = server.URL
	} else {
		authServerURL = "http://refresh.test.invalid"
	}
}

func TestIsRefreshTokenDead(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "无错误", err: nil, want: false},
		{name: "网络错误", err: fmt.Errorf(`Get "http://relay/baidupan/oauth-url": dial tcp: lookup relay: server misbehaving`), want: false},
		{name: "响应格式异常", err: fmt.Errorf("百度刷新访问凭证响应格式异常：<html>"), want: false},
		{name: "invalid_client", err: &OAuthError{Code: "invalid_client"}, want: false},
		{name: "invalid_request", err: &OAuthError{Code: "invalid_request"}, want: false},
		{name: "invalid_grant", err: &OAuthError{Code: "invalid_grant", Description: "Refresh Token invalid"}, want: true},
		{name: "expired_token", err: &OAuthError{Code: "expired_token"}, want: true},
		{name: "包装后的失效错误", err: fmt.Errorf("刷新失败: %w", &OAuthError{Code: "invalid_grant"}), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsRefreshTokenDead(tt.err); got != tt.want {
				t.Fatalf("IsRefreshTokenDead() = %v，期望 %v", got, tt.want)
			}
		})
	}
}

func TestRefreshTokenReturnsRelayCredentials(t *testing.T) {
	setupRefreshRelayTest(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("action"); got != "refresh" {
			t.Errorf("刷新请求 action 参数 = %q，期望 refresh", got)
		}
		if r.URL.Query().Get("state") == "" {
			t.Error("刷新请求应携带非空 state 参数")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"new-access-token","refresh_token":"new-refresh-token","expires_in":2592000}`))
	})

	resp, err := RefreshToken(1, "old-refresh-token")
	if err != nil {
		t.Fatalf("刷新成功不应返回错误: %v", err)
	}
	if resp.AccessToken != "new-access-token" || resp.RefreshToken != "new-refresh-token" || resp.ExpiresIn != 2592000 {
		t.Fatalf("刷新结果字段异常：%+v", resp)
	}
}

func TestRefreshTokenDefaultAuthServerAndTrailingSlash(t *testing.T) {
	if got := resolvedAuthServerURL(); got != helpers.DefaultAuthServer {
		t.Fatalf("默认 resolvedAuthServerURL() = %q，期望 %q", got, helpers.DefaultAuthServer)
	}
	oldHelperAuthServer := helpers.AuthServer
	t.Cleanup(func() {
		helpers.AuthServer = oldHelperAuthServer
	})
	helpers.AuthServer = "https://custom-relay.example.com/"
	if got := resolvedAuthServerURL(); got != "https://custom-relay.example.com/" {
		t.Fatalf("动态覆盖 helpers.AuthServer 未生效: got=%q", got)
	}
	helpers.AuthServer = "   "
	if got := resolvedAuthServerURL(); got != helpers.DefaultAuthServer {
		t.Fatalf("空白 helpers.AuthServer 应回退默认值: got=%q", got)
	}

	setupRefreshRelayTest(t, nil)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/baidupan/oauth-url" {
			t.Errorf("刷新路径 = %q，期望 /baidupan/oauth-url", r.URL.Path)
		}
		if got := r.URL.Query().Get("action"); got != "refresh" {
			t.Errorf("刷新请求 action 参数 = %q，期望 refresh", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"trimmed-access","refresh_token":"trimmed-refresh","expires_in":3600}`))
	}))
	t.Cleanup(server.Close)
	authServerURL = server.URL + "/"

	resp, err := RefreshToken(1, "old-refresh-token")
	if err != nil {
		t.Fatalf("带尾部斜杠的中转地址刷新失败: %v", err)
	}
	if resp.AccessToken != "trimmed-access" || resp.RefreshToken != "trimmed-refresh" || resp.ExpiresIn != 3600 {
		t.Fatalf("刷新响应字段异常：%+v", resp)
	}
}

func TestRefreshTokenKeepsOldRefreshTokenWhenRelayOmitsIt(t *testing.T) {
	setupRefreshRelayTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"new-access-token","expires_in":2592000}`))
	})

	resp, err := RefreshToken(1, "old-refresh-token")
	if err != nil {
		t.Fatalf("刷新成功不应返回错误: %v", err)
	}
	if resp.RefreshToken != "old-refresh-token" {
		t.Fatalf("中转未返回新 refresh_token 时应沿用旧值，实际：%q", resp.RefreshToken)
	}
}

func TestRefreshTokenOAuthErrorDoesNotRetry(t *testing.T) {
	var requests atomic.Int32
	setupRefreshRelayTest(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"Refresh Token invalid"}`))
	})

	_, err := RefreshToken(1, "old-refresh-token")
	if err == nil {
		t.Fatal("OAuth 错误应返回错误")
	}
	if !IsRefreshTokenDead(err) {
		t.Fatalf("invalid_grant 应判定为刷新令牌失效，实际错误：%v", err)
	}
	if oauthErr, ok := errors.AsType[*OAuthError](err); !ok || oauthErr.Description != "Refresh Token invalid" {
		t.Fatalf("应返回携带原始描述的 OAuthError，实际：%v", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("OAuth 错误不应重试，实际请求 %d 次", got)
	}
}

func TestRefreshTokenNetworkErrorRetries(t *testing.T) {
	setupRefreshRelayTest(t, nil)
	oldClient := refreshTokenHTTPClient
	transport := &failingRefreshTransport{
		networkErr: fmt.Errorf(`Get "http://refresh.test.invalid/baidupan/oauth-url": dial tcp: lookup refresh.test.invalid: server misbehaving`),
	}
	refreshTokenHTTPClient = &http.Client{Timeout: 5 * time.Second, Transport: transport}
	t.Cleanup(func() {
		refreshTokenHTTPClient = oldClient
	})

	_, err := RefreshToken(1, "old-refresh-token")
	if err == nil {
		t.Fatal("网络错误应返回错误")
	}
	if IsRefreshTokenDead(err) {
		t.Fatal("网络错误不应判定为刷新令牌失效")
	}
	if got := transport.requests.Load(); got != int32(refreshRetryCount+1) {
		t.Fatalf("期望请求内重试共 %d 次，实际 %d 次", refreshRetryCount+1, got)
	}
}

func TestRefreshTokenNonJSONResponseRetries(t *testing.T) {
	var requests atomic.Int32
	setupRefreshRelayTest(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body>502 Bad Gateway</body></html>")
	})

	_, err := RefreshToken(1, "old-refresh-token")
	if err == nil {
		t.Fatal("非 JSON 响应应返回错误")
	}
	if IsRefreshTokenDead(err) {
		t.Fatal("响应格式异常不应判定为刷新令牌失效")
	}
	if got := requests.Load(); got != int32(refreshRetryCount+1) {
		t.Fatalf("响应格式异常应请求内重试共 %d 次，实际 %d 次", refreshRetryCount+1, got)
	}
}

func TestRefreshTokenMissingCredentialFieldsRetries(t *testing.T) {
	var requests atomic.Int32
	setupRefreshRelayTest(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"expires_in":2592000}`))
	})

	_, err := RefreshToken(1, "old-refresh-token")
	if err == nil {
		t.Fatal("缺少凭据字段的响应应返回错误")
	}
	if IsRefreshTokenDead(err) {
		t.Fatal("缺少凭据字段不应判定为刷新令牌失效")
	}
	if got := requests.Load(); got != int32(refreshRetryCount+1) {
		t.Fatalf("缺少凭据字段应请求内重试共 %d 次，实际 %d 次", refreshRetryCount+1, got)
	}
}

func TestRefreshTokenContextCancelsWaitAndRequest(t *testing.T) {
	t.Run("cancel_before_dispatch", func(t *testing.T) {
		var requests atomic.Int32
		setupRefreshRelayTest(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"new-access-token","refresh_token":"new-refresh-token","expires_in":2592000}`))
		})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := RefreshTokenContext(ctx, 1, "old-refresh-token")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("派发前取消应返回 context.Canceled，实际：%v", err)
		}
		if got := requests.Load(); got != 0 {
			t.Fatalf("派发前取消不应发送 HTTP 请求，实际请求 %d 次", got)
		}
	})

	t.Run("cancel_during_retry_wait", func(t *testing.T) {
		setupRefreshRelayTest(t, nil)
		refreshRetryDelay = 5 * time.Second
		oldClient := refreshTokenHTTPClient
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var attempts atomic.Int32
		// 首轮失败后立即取消，确保不等待 5 秒重试延时。
		transport := &failingRefreshTransport{networkErr: errors.New("temporary network error")}
		refreshTokenHTTPClient = &http.Client{Timeout: 5 * time.Second, Transport: roundTripFuncTest(func(req *http.Request) (*http.Response, error) {
			if attempts.Add(1) == 1 {
				time.AfterFunc(10*time.Millisecond, cancel)
			}
			return transport.RoundTrip(req)
		})}
		t.Cleanup(func() { refreshTokenHTTPClient = oldClient })

		started := time.Now()
		_, err := RefreshTokenContext(ctx, 1, "old-refresh-token")
		if !errors.Is(err, context.Canceled) || time.Since(started) >= time.Second {
			t.Fatalf("取消重试等待失败：elapsed=%v err=%v", time.Since(started), err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("取消后不应继续重试：attempts=%d", attempts.Load())
		}
	})

	t.Run("dispatched_cancel_completes_within_grace_window", func(t *testing.T) {
		var requests atomic.Int32
		entered := make(chan struct{})
		allowBody := make(chan struct{})
		var enteredOnce sync.Once
		var releaseOnce sync.Once
		t.Cleanup(func() { releaseOnce.Do(func() { close(allowBody) }) })
		var serverSawCancel atomic.Bool

		setupRefreshRelayTest(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			enteredOnce.Do(func() { close(entered) })
			select {
			case <-allowBody:
			case <-r.Context().Done():
				serverSawCancel.Store(true)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"new-access-token","refresh_token":"new-refresh-token","expires_in":2592000}`))
		})
		refreshDispatchGrace = time.Second

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		type result struct {
			resp *RefreshResponse
			err  error
		}
		resCh := make(chan result, 1)
		go func() {
			resp, err := RefreshTokenContext(ctx, 1, "old-refresh-token")
			resCh <- result{resp: resp, err: err}
		}()

		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("刷新请求未到达本地测试服务端")
		}

		cancel()
		releaseTimer := time.AfterFunc(25*time.Millisecond, func() {
			releaseOnce.Do(func() { close(allowBody) })
		})
		defer releaseTimer.Stop()

		var res result
		select {
		case res = <-resCh:
		case <-time.After(2 * time.Second):
			t.Fatal("已派发百度刷新在宽限期内未返回")
		}
		if res.err != nil {
			t.Fatalf("已派发刷新收到取消后应在宽限内收完响应，实际错误：%v", res.err)
		}
		if serverSawCancel.Load() {
			t.Fatal("宽限期内底层 HTTP 请求不应被提前中断")
		}
		if res.resp == nil || res.resp.AccessToken != "new-access-token" || res.resp.RefreshToken != "new-refresh-token" || res.resp.ExpiresIn != 2592000 {
			t.Fatalf("返回的轮换凭据异常：%#v", res.resp)
		}
		if got := requests.Load(); got != 1 {
			t.Fatalf("期望仅发起 1 次 HTTP 请求，实际 %d 次", got)
		}
	})

	t.Run("dispatched_cancel_aborts_after_grace_timeout_when_server_hangs", func(t *testing.T) {
		var requests atomic.Int32
		entered := make(chan struct{})
		serverDone := make(chan struct{})
		serverRelease := make(chan struct{})
		var enteredOnce sync.Once
		var releaseOnce sync.Once

		setupRefreshRelayTest(t, nil)
		refreshDispatchGrace = 40 * time.Millisecond

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(serverDone)
			requests.Add(1)
			enteredOnce.Do(func() { close(entered) })
			select {
			case <-r.Context().Done():
			case <-serverRelease:
			}
		}))
		// LIFO：先释放挂死处理器，再关闭 httptest.Server，防止超时清理阻塞。
		defer server.Close()
		defer releaseOnce.Do(func() { close(serverRelease) })
		authServerURL = server.URL

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		type result struct {
			err     error
			elapsed time.Duration
		}
		resCh := make(chan result, 1)
		started := time.Now()
		go func() {
			_, err := RefreshTokenContext(ctx, 1, "old-refresh-token")
			resCh <- result{err: err, elapsed: time.Since(started)}
		}()

		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("刷新请求未到达本地测试服务端")
		}

		cancel()
		var res result
		select {
		case res = <-resCh:
		case <-time.After(2 * time.Second):
			t.Fatal("服务端挂死时百度刷新宽限超时未及时中止")
		}
		if !errors.Is(res.err, context.Canceled) {
			t.Fatalf("期望宽限超时后返回 context.Canceled，实际为 %v", res.err)
		}
		if res.elapsed >= 500*time.Millisecond {
			t.Fatalf("宽限超时耗时过长：elapsed=%v", res.elapsed)
		}
		select {
		case <-serverDone:
		case <-time.After(2 * time.Second):
			t.Fatal("宽限超时后服务端处理器未感知取消并退出")
		}
		if got := requests.Load(); got != 1 {
			t.Fatalf("取消后不应重试：requests=%d", got)
		}
	})
}

type roundTripFuncTest func(*http.Request) (*http.Response, error)

func (fn roundTripFuncTest) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestRefreshTokenDoesNotEchoBodyAndCapsOversizedResponse(t *testing.T) {
	t.Run("non_json_error_does_not_echo_raw_body", func(t *testing.T) {
		const secretBody = "secret-gateway-leak-token"
		setupRefreshRelayTest(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, secretBody)
		})
		refreshRetryCount = 0

		_, err := RefreshToken(1, "old-refresh-token")
		if err == nil {
			t.Fatal("非 JSON 响应应返回错误")
		}
		if strings.Contains(err.Error(), secretBody) {
			t.Fatalf("错误消息不应回显原始响应体：%q", err.Error())
		}
	})

	t.Run("oversized_response_rejected", func(t *testing.T) {
		oversized := strings.Repeat("x", int(maxOAuthRefreshResponseBytes)+32)
		setupRefreshRelayTest(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, oversized)
		})
		refreshRetryCount = 0

		_, err := RefreshToken(1, "old-refresh-token")
		if err == nil {
			t.Fatal("超过 1 MiB 上限的响应应返回错误")
		}
		if strings.Contains(err.Error(), "xxxx") {
			t.Fatalf("超限错误不应回显响应体：%q", err.Error())
		}
	})

	t.Run("refresh_client_default_transport_disables_env_proxy", func(t *testing.T) {
		tr, ok := refreshTokenHTTPClient.Transport.(*http.Transport)
		if !ok || tr == nil {
			t.Fatalf("expected *http.Transport, got %T", refreshTokenHTTPClient.Transport)
		}
		if tr.Proxy != nil {
			t.Fatal("refreshTokenHTTPClient transport must explicitly set Proxy to nil")
		}
	})
}

func TestRefreshTokenContextRedactsStateFromNetworkError(t *testing.T) {
	setupRefreshRelayTest(t, nil)
	refreshRetryCount = 0

	var capturedState string
	oldClient := refreshTokenHTTPClient
	refreshTokenHTTPClient = &http.Client{
		Timeout: 5 * time.Second,
		Transport: roundTripFuncTest(func(req *http.Request) (*http.Response, error) {
			capturedState = req.URL.Query().Get("state")
			return nil, errors.New("dial tcp: connection refused")
		}),
	}
	t.Cleanup(func() {
		refreshTokenHTTPClient = oldClient
	})

	const refreshTokenSecret = "BAIDU_REFRESH_SECRET_123456"
	_, err := RefreshTokenContext(t.Context(), 1, refreshTokenSecret)
	if err == nil {
		t.Fatal("RefreshTokenContext() returned nil, want network error")
	}
	if capturedState == "" {
		t.Fatal("expected request to carry encrypted state parameter")
	}

	// 1. 直接 err.Error()（经 URLRequestErrorForLog 剥离 *url.Error）不得包含 URL、action=refresh 或 state 密文。
	for _, needle := range []string{"state=", "action=refresh", capturedState, refreshTokenSecret} {
		if strings.Contains(err.Error(), needle) {
			t.Fatalf("RefreshTokenContext error leaked %q in %q", needle, err.Error())
		}
	}
	// 2. 经 SafeLogError（如 synccron.go 日志）同样不得泄露。
	logged := helpers.SafeLogError(err, "old-access-token", refreshTokenSecret)
	for _, needle := range []string{"state=", "action=refresh", capturedState, refreshTokenSecret} {
		if strings.Contains(logged, needle) {
			t.Fatalf("SafeLogError leaked %q in %q", needle, logged)
		}
	}

	// 3. 纵深防御：即使底层非 URL 错误文本内嵌 state 密文，WithLogSecrets 也能确保 SafeLogError 脱敏。
	refreshTokenHTTPClient = &http.Client{
		Timeout: 5 * time.Second,
		Transport: roundTripFuncTest(func(req *http.Request) (*http.Response, error) {
			capturedState = req.URL.Query().Get("state")
			return nil, fmt.Errorf("custom transport fault carrying %s", capturedState)
		}),
	}
	_, err2 := RefreshTokenContext(t.Context(), 1, refreshTokenSecret)
	if err2 == nil {
		t.Fatal("expected error from custom transport")
	}
	logged2 := helpers.SafeLogError(err2, "old-access-token", refreshTokenSecret)
	if strings.Contains(logged2, capturedState) {
		t.Fatalf("SafeLogError did not redact wrapped stateEncoded %q in %q", capturedState, logged2)
	}
}
