package openlist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
)

// 通过真实客户端和本地 HTTP 替身覆盖缓存创建、配置快照及 Token 刷新竞态。
func setupConcurrentClientTest(t *testing.T) {
	t.Helper()
	oldAppLog, oldOpenListLog := helpers.AppLogger, helpers.OpenListLog
	logger := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.AppLogger, helpers.OpenListLog = logger, logger
	oldClients := cachedClients
	cachedClients = cloudkit.NewAccountCache[*Client]()
	defaultConfigMu.RLock()
	oldProxy, oldQPS, oldRetries, oldDelay := defaultProxyURL, defaultQPS, defaultMaxRetries, defaultRetryDelay
	defaultConfigMu.RUnlock()
	SetRateLimitConfig(0, DEFAULT_MAX_RETRIES, DEFAULT_RETRY_DELAY)
	t.Cleanup(func() {
		cachedClients.ForEach(func(_ uint, client *Client) {
			_ = client.Close()
		})
		cachedClients = oldClients
		defaultConfigMu.Lock()
		defaultProxyURL, defaultQPS, defaultMaxRetries, defaultRetryDelay = oldProxy, oldQPS, oldRetries, oldDelay
		defaultConfigMu.Unlock()
		helpers.AppLogger, helpers.OpenListLog = oldAppLog, oldOpenListLog
	})
}

func TestNewClientConcurrentCache(t *testing.T) {
	for _, tc := range []struct {
		name        string
		sameAccount bool
	}{
		{name: "同账号复用客户端", sameAccount: true},
		{name: "不同账号独立客户端"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupConcurrentClientTest(t)
			clients := make([]*Client, 16)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range clients {
				wg.Go(func() {
					<-start
					accountID := uint(i + 1)
					if tc.sameAccount {
						accountID = 1
					}
					clients[i] = NewClient(accountID, "http://openlist.invalid", "user", "password", "token")
				})
			}
			close(start)
			wg.Wait()
			for i, client := range clients {
				accountID := uint(i + 1)
				if tc.sameAccount {
					accountID = 1
				}
				if client.AccountId != accountID {
					t.Errorf("客户端账号 = %d，期望 %d", client.AccountId, accountID)
				}
				if got := NewClient(accountID, "http://openlist.invalid", "user", "password", "token"); got != client {
					t.Errorf("账号 %d 未复用首次返回的客户端", accountID)
				}
			}
		})
	}
}

func TestClientConcurrentConfigurationRequests(t *testing.T) {
	setupConcurrentClientTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		config := strings.Split(r.URL.Path, "/")[1]
		if got := r.Header.Get("Authorization"); got != "token-"+config {
			t.Errorf("请求路径 %s 与 Token %q 不属于同一配置", r.URL.Path, got)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"id":1,"username":"user","task":{"id":"uploaded"}}}`)
	}))
	defer server.Close()
	file := filepath.Join(t.TempDir(), "upload.txt")
	if err := os.WriteFile(file, []byte("upload"), 0600); err != nil {
		t.Fatal(err)
	}
	client := NewClient(1, server.URL+"/one/", "", "", "token-one")
	stop := make(chan struct{})
	var updates sync.WaitGroup
	updates.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			config := []string{"one", "two"}[i%2]
			NewClient(1, server.URL+"/"+config+"/", "", "", "token-"+config)
			runtime.Gosched()
		}
	})
	var requests sync.WaitGroup
	for range 4 {
		requests.Go(func() {
			for i := range 20 {
				var err error
				if i%2 == 0 {
					_, err = client.GetUserInfo("")
				} else {
					_, err = client.UploadContext(t.Context(), file, "/upload.txt")
				}
				if err != nil {
					t.Errorf("并发配置更新时请求失败：%v", err)
					return
				}
			}
		})
	}
	requests.Wait()
	close(stop)
	updates.Wait()
}

func TestClientConcurrentTokenRefresh(t *testing.T) {
	setupConcurrentClientTest(t)
	SetTokenSaveCallback(nil)
	t.Cleanup(func() { SetTokenSaveCallback(nil) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/auth/login" {
			var credentials struct {
				Username string `json:"username"`
				Password string `json:"password"`
			}
			if err := json.NewDecoder(r.Body).Decode(&credentials); err != nil {
				t.Errorf("解析登录请求失败：%v", err)
			}
			if credentials.Username != credentials.Password {
				t.Errorf("登录用户名和密码来自不同配置：%+v", credentials)
			}
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"token":"shared-token"}}`)
			return
		}
		if r.Header.Get("Authorization") != "shared-token" {
			_, _ = io.WriteString(w, `{"code":401,"message":"expired","data":null}`)
			return
		}
		_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"id":1,"username":"user"}}`)
	}))
	defer server.Close()
	client := NewClient(1, server.URL, "user", "user", "expired-token")
	var callbacks atomic.Int64
	SetTokenSaveCallback(func(data TokenSaveEvent) error {
		if data.AccountID != uint(1) || data.Token != "shared-token" {
			t.Error("刷新事件账号或 Token 不正确")
		}
		// 同步订阅者可以重新获取客户端，不能被调用方持有的缓存锁或状态锁阻塞。
		if got := NewClient(1, server.URL, "callback", "callback", "shared-token"); got != client {
			t.Error("Token 回调未复用客户端")
		}
		callbacks.Add(1)
		return nil
	})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 200 {
			credentials := []string{"first", "second"}[i%2]
			NewClient(1, server.URL, credentials, credentials, "expired-token")
			client.SetAuthToken("shared-token")
			if token := client.GetAuthToken(); token != "shared-token" {
				t.Errorf("访问凭证 = %q，期望刷新后的 Token", token)
			}
			runtime.Gosched()
		}
	})
	for range 4 {
		wg.Go(func() {
			for i := range 10 {
				var err error
				if i%2 == 0 {
					_, err = client.GetToken()
				} else {
					_, err = client.GetUserInfo("")
				}
				if err != nil {
					t.Errorf("并发刷新 Token 失败：%v", err)
					return
				}
			}
		})
	}
	wg.Wait()
	// 配置持续变化时允许丢弃旧登录事件；配置稳定后仍应保存并支持回调重入。
	if _, err := client.GetToken(); err != nil {
		t.Fatalf("稳定配置刷新失败：%v", err)
	}
	if callbacks.Load() == 0 {
		t.Fatal("稳定配置未触发 Token 保存回调")
	}
}

func TestClientTokenRefreshIsolatesBaseURLs(t *testing.T) {
	setupConcurrentClientTest(t)
	SetTokenSaveCallback(nil)
	t.Cleanup(func() { SetTokenSaveCallback(nil) })
	loginA, loginB, releaseA := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseA) })
	var loginsA, loginsB, requestsB atomic.Int64
	var requests sync.WaitGroup
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/a/api/auth/login":
			if loginsA.Add(1) == 1 {
				close(loginA)
			}
			<-releaseA
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"token":"refreshed-a"}}`)
		case "/b/api/auth/login":
			if loginsB.Add(1) == 1 {
				close(loginB)
			}
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"token":"refreshed-b"}}`)
		case "/a/api/me", "/b/api/me":
			endpoint := strings.Split(r.URL.Path, "/")[1]
			token := r.Header.Get("Authorization")
			if endpoint == "b" {
				requestsB.Add(1)
			}
			if token != "expired-"+endpoint && token != "refreshed-"+endpoint {
				t.Errorf("地址 %s 收到了其他地址的 Token %q", endpoint, token)
			}
			if token != "refreshed-"+endpoint {
				_, _ = io.WriteString(w, `{"code":401,"message":"expired","data":null}`)
				return
			}
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"id":1,"username":"user"}}`)
		default:
			t.Errorf("意外请求：%s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer func() {
		release()
		requests.Wait()
		server.Close()
	}()
	client := NewClient(1, server.URL+"/a/", "user", "password", "expired-a")
	errors := make(chan error, 2)
	requests.Go(func() { _, err := client.GetUserInfo(""); errors <- err })
	select {
	case <-loginA:
	case <-time.After(2 * time.Second):
		t.Fatal("地址 A 未开始刷新 Token")
	}
	NewClient(1, server.URL+"/b/", "user", "password", "expired-b")
	requests.Go(func() { _, err := client.GetUserInfo(""); errors <- err })
	// B 必须能在 A 的登录仍受阻时独立刷新，不能等待或复用 A 的 Token。
	select {
	case <-loginB:
	case <-time.After(2 * time.Second):
		t.Error("地址 B 的登录被地址 A 的刷新阻塞")
	}
	release()
	requests.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Errorf("刷新后请求失败：%v", err)
		}
	}
	if loginsA.Load() != 1 || loginsB.Load() != 1 || requestsB.Load() != 2 {
		t.Errorf("登录次数 A=%d，B=%d，B 用户信息请求次数=%d，期望 1、1、2", loginsA.Load(), loginsB.Load(), requestsB.Load())
	}
}

type handlerTransport http.HandlerFunc

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	recorder := httptest.NewRecorder()
	h(recorder, r)
	return recorder.Result(), nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestClientAuthenticationRetryBudget(t *testing.T) {
	setupConcurrentClientTest(t)
	SetTokenSaveCallback(nil)
	t.Cleanup(func() { SetTokenSaveCallback(nil) })
	networkErr := errors.New("connection interrupted")
	for _, tc := range []struct {
		name         string
		maxRetries   int
		codes        []int // 0 表示传输失败，其余为 OpenList 业务码。
		transportErr error
		wantRequests int
		wantLogins   int
		wantErr      error
	}{
		{name: "网络错误耗尽普通预算", maxRetries: 2, codes: []int{0, 0, 0, 200}, wantRequests: 3, wantErr: networkErr},
		{name: "超时耗尽普通预算", maxRetries: 1, codes: []int{0, 0, 200}, transportErr: context.DeadlineExceeded, wantRequests: 2, wantErr: context.DeadlineExceeded},
		{name: "服务端 500 业务错误沿用普通预算", maxRetries: 1, codes: []int{500, 200}, wantRequests: 2},
		{name: "400 明确业务错误短路不重试", maxRetries: 2, codes: []int{400, 200}, wantRequests: 1, wantErr: errors.New("request failed")},
		{name: "认证前网络错误占用普通预算", maxRetries: 1, codes: []int{0, 401, 200}, wantRequests: 3, wantLogins: 1},
		{name: "认证后网络错误仍可普通重试", maxRetries: 1, codes: []int{401, 0, 200}, wantRequests: 3, wantLogins: 1},
		{name: "认证前后共用普通预算", maxRetries: 1, codes: []int{0, 401, 0, 200}, wantRequests: 3, wantLogins: 1, wantErr: networkErr},
		{name: "零普通预算仍可认证恢复", codes: []int{401, 200}, wantRequests: 2, wantLogins: 1},
		{name: "认证重发网络失败不再额外发送", codes: []int{401, 0, 200}, wantRequests: 2, wantLogins: 1, wantErr: networkErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests, logins int
			client := NewClient(1, "http://openlist.invalid", "user", "password", "old-token")
			client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/api/me" {
					requests++
					if requests > len(tc.codes) {
						t.Errorf("发生额外的用户信息请求：%d", requests)
						return nil, networkErr
					}
					if tc.codes[requests-1] == 0 {
						if tc.transportErr != nil {
							return nil, tc.transportErr
						}
						return nil, networkErr
					}
				}
				return handlerTransport(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/api/auth/login":
						logins++
						_, _ = io.WriteString(w, `{"code":200,"data":{"token":"new-token"}}`)
					case "/api/me":
						_, _ = fmt.Fprintf(w, `{"code":%d,"message":"request failed","data":{"id":17}}`, tc.codes[requests-1])
					default:
						t.Errorf("意外请求：%s", r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
					}
				}).RoundTrip(r)
			}))
			var result RespWrapper
			req := &openlistRequest{method: http.MethodGet, result: &result}
			_, err := client.doRequest("/api/me", req, &RequestConfig{MaxRetries: tc.maxRetries, Timeout: time.Second})
			if tc.wantErr != nil {
				if err == nil || (!errors.Is(err, tc.wantErr) && err.Error() != tc.wantErr.Error()) {
					t.Errorf("请求错误 = %v，期望 %v", err, tc.wantErr)
				}
			} else if err != nil {
				t.Errorf("请求错误 = %v，期望 nil", err)
			}
			if requests != tc.wantRequests || logins != tc.wantLogins {
				t.Errorf("用户信息请求 %d 次，登录 %d 次，期望 %d、%d", requests, logins, tc.wantRequests, tc.wantLogins)
			}
			if tc.wantErr == nil && (result.Code != http.StatusOK || result.Data.ID != 17) {
				t.Errorf("成功响应未返回到调用方：%+v", result)
			}
		})
	}
}

func TestClientConcurrentTokenRefreshDeduplicatesLogins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupConcurrentClientTest(t)
		SetTokenSaveCallback(nil)
		t.Cleanup(func() { SetTokenSaveCallback(nil) })
		const workerCount = 4
		var logins, unauthorized atomic.Int64
		gate := make(chan struct{})
		transport := handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/auth/login":
				logins.Add(1)
				<-gate
				_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"token":"shared-token"}}`)
			case "/api/me":
				if r.Header.Get("Authorization") != "shared-token" {
					unauthorized.Add(1)
					_, _ = io.WriteString(w, `{"code":401,"message":"expired","data":null}`)
					return
				}
				_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"id":1,"username":"user"}}`)
			default:
				t.Errorf("意外请求：%s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		})
		client := NewClient(1, "http://openlist.invalid", "user", "user", "expired-token")
		client.SetTransport(transport)
		var wg sync.WaitGroup
		for range workerCount {
			wg.Go(func() {
				if _, err := client.GetUserInfo(""); err != nil {
					t.Errorf("并发刷新后请求失败：%v", err)
				}
			})
		}
		// 内存 HTTP 替身让 Wait 确认所有请求都已停在刷新屏障，无需猜测调度时长。
		synctest.Wait()
		if got := unauthorized.Load(); got != workerCount {
			t.Errorf("首次 401 次数 = %d，期望 %d", got, workerCount)
		}
		close(gate)
		wg.Wait()
		if got := logins.Load(); got != 1 {
			t.Fatalf("登录请求次数 = %d，期望去重后 1 次", got)
		}
	})
}

func TestClientCancellationDuringSharedRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupConcurrentClientTest(t)
		SetTokenSaveCallback(nil)
		t.Cleanup(func() { SetTokenSaveCallback(nil) })
		gate := make(chan struct{})
		defer func() {
			select {
			case <-gate:
			default:
				close(gate)
			}
		}()
		var logins atomic.Int64
		client := NewClient(1, "http://openlist.invalid", "user", "user", "expired-token")
		client.SetTransport(handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/auth/login" {
				logins.Add(1)
				<-gate
				_, _ = io.WriteString(w, `{"code":200,"data":{"token":"shared-token"}}`)
			} else if r.Header.Get("Authorization") != "shared-token" {
				_, _ = io.WriteString(w, `{"code":401,"message":"expired"}`)
			} else {
				_, _ = io.WriteString(w, `{"code":200,"data":[]}`)
			}
		}))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		canceled, active := make(chan error, 1), make(chan error, 1)
		go func() { _, err := client.DirList(ctx, "/", false); canceled <- err }()
		go func() { _, err := client.DirList(t.Context(), "/", false); active <- err }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-canceled:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("取消错误=%v", err)
			}
		default:
			t.Fatal("取消的目录请求仍在等待共享登录")
		}
		close(gate)
		if err := <-active; err != nil {
			t.Fatalf("取消不应破坏另一目录请求：%v", err)
		}
		if logins.Load() != 1 {
			t.Fatalf("共享登录次数=%d，期望1", logins.Load())
		}
	})
}

func TestClientCancellationDuringRetryDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupConcurrentClientTest(t)
		var calls atomic.Int64
		client := NewClient(1, "http://openlist.invalid", "", "", "fixture-token")
		client.SetTransport(handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"code":500,"message":"unavailable"}`)
		}))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() { _, err := client.DirList(ctx, "/", false); result <- err }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("取消错误=%v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("取消后不应重试，请求次数=%d", calls.Load())
		}
	})
}

func TestGetCachedClientDoesNotOverwriteCredentials(t *testing.T) {
	setupConcurrentClientTest(t)

	first := GetCachedClient(42, "http://openlist.example/v1", "admin", "secret-1", "token-1")
	first.SetAuthToken("refreshed-token")

	// 缓存命中时使用旧快照调用 GetCachedClient 不能覆盖已更新的凭据或地址。
	reused := GetCachedClient(42, "http://stale.example/v0", "stale-user", "stale-pass", "stale-token")
	if reused != first {
		t.Fatal("GetCachedClient 命中缓存时未返回原实例")
	}
	snap := reused.snapshot()
	if snap.baseURL != "http://openlist.example/v1" || snap.username != "admin" || snap.password != "secret-1" || snap.accessToken != "refreshed-token" {
		t.Fatalf("GetCachedClient 意外覆盖了缓存凭据：%+v", snap)
	}

	// NewClient 仍保持显式更新语义，供账号更新配置使用。
	updated := NewClient(42, "http://openlist.example/v2", "admin2", "secret-2", "token-2")
	if updated != first {
		t.Fatal("NewClient 命中缓存时未复用实例")
	}
	snap = updated.snapshot()
	if snap.baseURL != "http://openlist.example/v2" || snap.username != "admin2" || snap.password != "secret-2" || snap.accessToken != "token-2" {
		t.Fatalf("NewClient 未更新缓存凭据：%+v", snap)
	}
}

func TestRateLimit429RetryAfterBackoffAndCancel(t *testing.T) {
	t.Run("http_429_respects_retry_after", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			setupConcurrentClientTest(t)
			var calls atomic.Int32
			client := NewClient(1, "http://openlist.invalid", "", "", "token")
			client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if calls.Add(1) == 1 {
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Header:     http.Header{"Retry-After": {"2"}, "Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"code":429,"message":"rate limited"}`)),
						Request:    r,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"code":200,"data":[]}`)),
					Request:    r,
				}, nil
			}))

			start := time.Now()
			if _, err := client.DirList(t.Context(), "/", false); err != nil {
				t.Fatalf("429 退避重试后应成功：%v", err)
			}
			elapsed := time.Since(start)
			if calls.Load() != 2 {
				t.Fatalf("请求次数 = %d，期望 2", calls.Load())
			}
			if elapsed < 2*time.Second {
				t.Fatalf("未等待 Retry-After=2s：elapsed=%v", elapsed)
			}
		})
	})

	t.Run("http_429_cancel_during_retry_after", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			setupConcurrentClientTest(t)
			client := NewClient(1, "http://openlist.invalid", "", "", "token")
			client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": {"60"}},
					Body:       io.NopCloser(strings.NewReader(`{}`)),
					Request:    r,
				}, nil
			}))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			errCh := make(chan error, 1)
			go func() {
				_, err := client.DirList(ctx, "/", false)
				errCh <- err
			}()
			synctest.Wait()
			cancel()
			synctest.Wait()
			if err := <-errCh; !errors.Is(err, context.Canceled) {
				t.Fatalf("429 退避等待取消应返回 context.Canceled，实际：%v", err)
			}
		})
	})

	t.Run("http_429_caps_retry_after_at_60s", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			setupConcurrentClientTest(t)
			var calls atomic.Int32
			client := NewClient(1, "http://openlist.invalid", "", "", "token")
			client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if calls.Add(1) == 1 {
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Header:     http.Header{"Retry-After": {"86400"}, "Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"code":429,"message":"rate limited"}`)),
						Request:    r,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"code":200,"data":[]}`)),
					Request:    r,
				}, nil
			}))

			start := time.Now()
			if _, err := client.DirList(t.Context(), "/", false); err != nil {
				t.Fatalf("429 退避重试后应成功：%v", err)
			}
			elapsed := time.Since(start)
			if calls.Load() != 2 {
				t.Fatalf("请求次数 = %d，期望 2", calls.Load())
			}
			if elapsed != 60*time.Second {
				t.Fatalf("Retry-After 等待 = %v，期望封顶 60s", elapsed)
			}
		})
	})
}

func TestBusinessErrorShortCircuitNoRetry(t *testing.T) {
	setupConcurrentClientTest(t)
	for _, tc := range []struct {
		name       string
		httpStatus int
		body       string
	}{
		{name: "JSON 400 业务错误", httpStatus: http.StatusOK, body: `{"code":400,"message":"bad request"}`},
		{name: "JSON 403 权限拒绝", httpStatus: http.StatusOK, body: `{"code":403,"message":"forbidden"}`},
		{name: "JSON 404 对象不存在", httpStatus: http.StatusOK, body: `{"code":404,"message":"object not found"}`},
		{name: "HTTP 400", httpStatus: http.StatusBadRequest, body: `{"code":400,"message":"bad request"}`},
		{name: "HTTP 403", httpStatus: http.StatusForbidden, body: `{"code":403,"message":"forbidden"}`},
		{name: "HTTP 404", httpStatus: http.StatusNotFound, body: `{"code":404,"message":"not found"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			client := NewTemporaryClient("http://openlist.invalid", "", "", "token")
			defer client.Close()
			client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{
					StatusCode: tc.httpStatus,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(tc.body)),
					Request:    r,
				}, nil
			}))
			if _, err := client.DirList(t.Context(), "/", false); err == nil {
				t.Fatal("明确业务/客户端错误应返回错误")
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("明确业务错误不应重试，实际请求 %d 次", got)
			}
		})
	}
}

func TestOpenListQPSRateLimitingAndHotUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setupConcurrentClientTest(t)
		client := NewClient(1, "http://openlist.invalid", "", "", "token")
		client.SetTransport(handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"code":200,"data":[]}`)
		}))

		// 热更新全局配置，验证已缓存客户端收到 QPS=2（burst=2）限流。
		SetRateLimitConfig(2, 1, 30)

		start := time.Now()
		for range 4 {
			if _, err := client.DirList(t.Context(), "/", false); err != nil {
				t.Fatalf("限流下请求失败：%v", err)
			}
		}
		// 前 2 次消耗突发令牌，后 2 次以 2 QPS 间隔 500ms -> 至少耗时 1s。
		if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
			t.Fatalf("openlist_qps 未生效：4 次请求仅耗时 %v", elapsed)
		}

		// 验证限流等待响应 context 取消。
		SetRateLimitConfig(1, 1, 30)
		if _, err := client.DirList(t.Context(), "/", false); err != nil {
			t.Fatalf("首次请求失败：%v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		errCh := make(chan error, 1)
		go func() {
			_, err := client.DirList(ctx, "/", false)
			errCh <- err
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if err := <-errCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("QPS 限流等待取消应返回 context.Canceled，实际：%v", err)
		}
	})
}

func TestSetHTTPProxyValidation(t *testing.T) {
	setupConcurrentClientTest(t)
	client := NewTemporaryClient("http://openlist.invalid", "", "", "token")
	defer client.Close()

	if err := client.SetHTTPProxy("ftp://invalid-proxy:21"); err == nil {
		t.Fatal("无效代理协议应返回错误且不得回退直连")
	}
	if err := client.SetHTTPProxy("http://127.0.0.1:8080"); err != nil {
		t.Fatalf("有效代理不应报错：%v", err)
	}
	if err := client.SetHTTPProxy(""); err != nil {
		t.Fatalf("清空代理恢复直连不应报错：%v", err)
	}
}

func TestSetHTTPProxyClosesIdleConnectionsOnOldTransport(t *testing.T) {
	setupConcurrentClientTest(t)

	directIdle := make(chan struct{}, 4)
	directClosed := make(chan struct{}, 4)
	directServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":200,"data":[]}`)
	}))
	directServer.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateIdle:
			select {
			case directIdle <- struct{}{}:
			default:
			}
		case http.StateClosed:
			select {
			case directClosed <- struct{}{}:
			default:
			}
		}
	}
	directServer.Start()
	defer directServer.Close()

	proxyIdle := make(chan struct{}, 4)
	proxyClosed := make(chan struct{}, 4)
	proxyServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":200,"data":[]}`)
	}))
	proxyServer.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateIdle:
			select {
			case proxyIdle <- struct{}{}:
			default:
			}
		case http.StateClosed:
			select {
			case proxyClosed <- struct{}{}:
			default:
			}
		}
	}
	proxyServer.Start()
	defer proxyServer.Close()

	client := NewTemporaryClient(directServer.URL, "", "", "token")
	defer client.Close()

	if _, err := client.DirList(t.Context(), "/", false); err != nil {
		t.Fatalf("直连请求失败：%v", err)
	}
	select {
	case <-directIdle:
	case <-time.After(time.Second):
		t.Fatal("直连连接未进入空闲池")
	}

	// 无效代理不得关闭或替换原有空闲连接。
	if err := client.SetHTTPProxy("://invalid-proxy"); err == nil {
		t.Fatal("无效代理应返回错误")
	}
	select {
	case <-directClosed:
		t.Fatal("无效代理错误不应关闭原空闲连接")
	case <-time.After(30 * time.Millisecond):
	}

	// 切换至代理后，原直连空闲连接应立即关闭。
	if err := client.SetHTTPProxy(proxyServer.URL); err != nil {
		t.Fatalf("切换至有效代理失败：%v", err)
	}
	select {
	case <-directClosed:
	case <-time.After(time.Second):
		t.Fatal("SetHTTPProxy 切换代理后未关闭旧直连空闲连接")
	}

	client.stateMu.Lock()
	client.BaseUrl = "http://openlist.invalid"
	client.stateMu.Unlock()
	if _, err := client.DirList(t.Context(), "/", false); err != nil {
		t.Fatalf("经代理请求失败：%v", err)
	}
	select {
	case <-proxyIdle:
	case <-time.After(time.Second):
		t.Fatal("代理连接未进入空闲池")
	}

	// 清空代理恢复直连后，旧代理空闲连接应立即关闭。
	if err := client.SetHTTPProxy(""); err != nil {
		t.Fatalf("清空代理失败：%v", err)
	}
	select {
	case <-proxyClosed:
	case <-time.After(time.Second):
		t.Fatal("SetHTTPProxy 清空代理后未关闭旧代理空闲连接")
	}
}

func TestDirectTransportIgnoresEnvProxy(t *testing.T) {
	setupConcurrentClientTest(t)

	tr := newDirectPooledTransport()
	if tr.Proxy != nil {
		t.Fatal("default direct transport must explicitly set Proxy to nil")
	}

	var envProxyHits atomic.Int32
	envProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		envProxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(envProxy.Close)

	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":200,"data":[]}`)
	}))
	t.Cleanup(target.Close)

	t.Setenv("HTTP_PROXY", envProxy.URL)
	t.Setenv("HTTPS_PROXY", envProxy.URL)
	t.Setenv("NO_PROXY", "")

	client := NewTemporaryClient(target.URL, "", "", "token")
	defer client.Close()

	if _, err := client.DirList(t.Context(), "/", false); err != nil {
		t.Fatalf("direct request should ignore env proxy, got err: %v", err)
	}
	if targetHits.Load() != 1 || envProxyHits.Load() != 0 {
		t.Fatalf("targetHits=%d envProxyHits=%d, want 1 and 0", targetHits.Load(), envProxyHits.Load())
	}
}

type openlistIdleCloseTracker struct {
	closed atomic.Int32
}

func (tr *openlistIdleCloseTracker) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected round trip")
}

func (tr *openlistIdleCloseTracker) CloseIdleConnections() {
	tr.closed.Add(1)
}

func TestEvictClientRemovesCachedInstanceAndClosesIdleConnections(t *testing.T) {
	const accountID uint = 987653
	t.Cleanup(func() { EvictClient(accountID) })

	first := NewClient(accountID, "http://openlist.invalid", "u", "p", "tok-1")
	tracker := &openlistIdleCloseTracker{}
	first.SetTransport(tracker)

	EvictClient(accountID)
	if tracker.closed.Load() != 1 {
		t.Fatalf("EvictClient 应关闭空闲连接，实际调用次数 = %d", tracker.closed.Load())
	}
	if _, ok := cachedClients.Get(accountID); ok {
		t.Fatal("EvictClient 后缓存中不应仍存在该账号客户端")
	}

	second := GetCachedClient(accountID, "http://openlist.invalid", "u", "p", "tok-2")
	if second == first {
		t.Fatal("EvictClient 后再次获取应创建新客户端实例")
	}
}
