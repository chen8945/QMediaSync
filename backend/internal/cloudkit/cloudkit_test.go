package cloudkit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"qmediasync/internal/logging"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

type trackingReadCloser struct {
	io.Reader
	closed atomic.Bool
	onRead func()
}

func (t *trackingReadCloser) Read(p []byte) (int, error) {
	if t.onRead != nil {
		t.onRead()
	}
	return t.Reader.Read(p)
}

func (t *trackingReadCloser) Close() error {
	t.closed.Store(true)
	return nil
}

func TestWithRetriesZeroStrictlyPerformsOneAttempt(t *testing.T) {
	cases := []struct {
		name string
		opts *RequestOptions
	}{
		{name: "WithRetries(0)", opts: WithRetries(0).WithRetryDelay(time.Millisecond)},
		{name: "DefaultRequestOptions().WithRetries(0)", opts: DefaultRequestOptions().WithRetries(0).WithRetryDelay(time.Millisecond)},
		{name: "Explicit MaxRetries pointer 0", opts: &RequestOptions{MaxRetries: Retries(0), RetryDelay: time.Millisecond}},
		{name: "Zero RequestOptions", opts: &RequestOptions{}},
		{name: "Nil RequestOptions", opts: nil},
	}

	for _, tc := range cases {
		t.Run(tc.name+" HTTP 500", func(t *testing.T) {
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, "boom")
			}))
			t.Cleanup(server.Close)

			client, err := NewClient(ClientConfig{BaseURL: server.URL})
			if err != nil {
				t.Fatalf("NewClient failed: %v", err)
			}
			defer client.Close()

			resp, err := client.Do(t.Context(), RequestSpec{Method: http.MethodGet, Path: "/fail"}, tc.opts)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if resp.StatusCode != http.StatusInternalServerError {
				t.Fatalf("status=%d, want 500", resp.StatusCode)
			}
			if got := attempts.Load(); got != 1 {
				t.Fatalf("attempts=%d, want strictly 1", got)
			}
		})

		t.Run(tc.name+" transport error", func(t *testing.T) {
			var attempts atomic.Int32
			client, err := NewClient(ClientConfig{
				BaseURL: "https://example.invalid",
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					attempts.Add(1)
					return nil, errors.New("temporary dial error")
				}),
			})
			if err != nil {
				t.Fatalf("NewClient failed: %v", err)
			}
			defer client.Close()

			_, err = client.Do(t.Context(), RequestSpec{Method: http.MethodGet, Path: "/err"}, tc.opts)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if got := attempts.Load(); got != 1 {
				t.Fatalf("attempts=%d, want strictly 1", got)
			}
		})
	}
}

func TestDoConstructsFreshRequestPerRetryWithoutQueryAccumulation(t *testing.T) {
	var attempts atomic.Int32
	var seenQueries []string
	var seenBodies []string
	var seenAuth []string
	var seenReqPtrs []*http.Request
	var bodiesClosed []*trackingReadCloser

	client, err := NewClient(ClientConfig{
		BaseURL:   "https://api.example.invalid/v3/",
		UserAgent: "cloudkit-test/1.0",
		DefaultHeaders: map[string]string{
			"X-Default": "yes",
		},
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			n := attempts.Add(1)
			seenReqPtrs = append(seenReqPtrs, r)
			seenQueries = append(seenQueries, r.URL.RawQuery)
			seenAuth = append(seenAuth, r.Header.Get("Authorization"))

			reqBody, readErr := io.ReadAll(r.Body)
			if readErr != nil {
				return nil, readErr
			}
			seenBodies = append(seenBodies, string(reqBody))

			var rc *trackingReadCloser
			if n < 3 {
				rc = &trackingReadCloser{Reader: strings.NewReader(`{"ok":false}`)}
				bodiesClosed = append(bodiesClosed, rc)
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     http.Header{"X-Attempt": {fmt.Sprintf("%d", n)}},
					Body:       rc,
					Request:    r,
				}, nil
			}
			rc = &trackingReadCloser{Reader: strings.NewReader(`{"ok":true}`)}
			bodiesClosed = append(bodiesClosed, rc)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"X-Attempt": {fmt.Sprintf("%d", n)}},
				Body:       rc,
				Request:    r,
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	defer client.Close()

	specQuery := url.Values{
		"page": {"1"},
		"tag":  {"a", "b"},
	}
	specHeaders := http.Header{
		"Authorization": {"Bearer secret-token"},
	}

	opts := WithRetries(2).WithRetryDelay(2 * time.Millisecond)
	resp, err := client.Do(t.Context(), RequestSpec{
		Method:  http.MethodPost,
		Path:    "/search?existing=0&page=stale",
		Query:   specQuery,
		Headers: specHeaders,
		Body:    []byte(`{"hello":"world"}`),
	}, opts)
	if err != nil {
		t.Fatalf("Do failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(resp.Body) != `{"ok":true}` {
		t.Fatalf("unexpected response: status=%d body=%q", resp.StatusCode, resp.Body)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts=%d, want 3", got)
	}

	if seenReqPtrs[0] == seenReqPtrs[1] || seenReqPtrs[1] == seenReqPtrs[2] {
		t.Fatal("expected distinct *http.Request instance per attempt")
	}
	wantQuery := "existing=0&page=1&tag=a&tag=b"
	for i, q := range seenQueries {
		if q != wantQuery {
			t.Fatalf("attempt %d query=%q, want %q", i, q, wantQuery)
		}
	}
	for i, body := range seenBodies {
		if body != `{"hello":"world"}` {
			t.Fatalf("attempt %d body=%q, want replayable JSON payload", i, body)
		}
	}
	for i, auth := range seenAuth {
		if auth != "Bearer secret-token" {
			t.Fatalf("attempt %d Authorization=%q", i, auth)
		}
	}
	for i, rc := range bodiesClosed {
		if !rc.closed.Load() {
			t.Fatalf("attempt %d response body was not closed", i)
		}
	}
	if got := specQuery.Encode(); got != "page=1&tag=a&tag=b" {
		t.Fatalf("caller spec.Query mutated: %q", got)
	}
	if len(specHeaders) != 1 || specHeaders.Get("Authorization") != "Bearer secret-token" {
		t.Fatalf("caller spec.Headers mutated: %#v", specHeaders)
	}
}

func TestDoNonReplayableReaderDisablesRetriesAndGetBodyRetries(t *testing.T) {
	t.Run("single-shot BodyReader disables retries", func(t *testing.T) {
		var attempts atomic.Int32
		client, err := NewClient(ClientConfig{
			BaseURL: "https://example.invalid",
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				attempts.Add(1)
				_, _ = io.ReadAll(r.Body)
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Body:       io.NopCloser(strings.NewReader("err")),
					Request:    r,
				}, nil
			}),
		})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		defer client.Close()

		resp, err := client.Do(t.Context(), RequestSpec{
			Method:     http.MethodPost,
			Path:       "/upload",
			BodyReader: strings.NewReader("stream-payload"),
		}, WithRetries(3).WithRetryDelay(time.Millisecond))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("status=%d, want 500", resp.StatusCode)
		}
		if got := attempts.Load(); got != 1 {
			t.Fatalf("non-replayable stream must not retry: attempts=%d", got)
		}
	})

	t.Run("replayable GetBody retries cleanly", func(t *testing.T) {
		var attempts atomic.Int32
		var bodies []string
		client, err := NewClient(ClientConfig{
			BaseURL: "https://example.invalid",
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				n := attempts.Add(1)
				b, _ := io.ReadAll(r.Body)
				bodies = append(bodies, string(b))
				status := http.StatusBadGateway
				if n == 2 {
					status = http.StatusOK
				}
				return &http.Response{
					StatusCode: status,
					Body:       io.NopCloser(strings.NewReader("ok")),
					Request:    r,
				}, nil
			}),
		})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		defer client.Close()

		resp, err := client.Do(t.Context(), RequestSpec{
			Method: http.MethodPut,
			Path:   "/upload",
			GetBody: func() (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("reopened-stream")), nil
			},
		}, WithRetries(2).WithRetryDelay(time.Millisecond))
		if err != nil {
			t.Fatalf("Do failed: %v", err)
		}
		if resp.StatusCode != http.StatusOK || attempts.Load() != 2 {
			t.Fatalf("status=%d attempts=%d, want 200 and 2", resp.StatusCode, attempts.Load())
		}
		if len(bodies) != 2 || bodies[0] != "reopened-stream" || bodies[1] != "reopened-stream" {
			t.Fatalf("unexpected bodies across retries: %#v", bodies)
		}
	})
}

func TestDoMaxResponseBytes(t *testing.T) {
	var attempts atomic.Int32
	var tracker *trackingReadCloser
	client, err := NewClient(ClientConfig{
		BaseURL:          "https://example.invalid",
		MaxResponseBytes: 10,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			attempts.Add(1)
			payload := strings.Repeat("a", 10)
			if r.URL.Path == "/too-big" {
				payload = strings.Repeat("b", 11)
			}
			tracker = &trackingReadCloser{Reader: strings.NewReader(payload)}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       tracker,
				Request:    r,
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	defer client.Close()

	resp, err := client.Do(t.Context(), RequestSpec{Path: "/exact"}, nil)
	if err != nil {
		t.Fatalf("exact boundary failed: %v", err)
	}
	if len(resp.Body) != 10 {
		t.Fatalf("len=%d, want 10", len(resp.Body))
	}

	_, err = client.Do(t.Context(), RequestSpec{Path: "/too-big"}, WithRetries(3).WithRetryDelay(time.Millisecond))
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("expected ErrResponseTooLarge, got %v", err)
	}
	if !tracker.closed.Load() {
		t.Fatal("oversized response body was not closed")
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("oversized response must not retry: total attempts=%d, want 2", got)
	}

	// 单次请求允许放宽限制。
	resp, err = client.Do(t.Context(), RequestSpec{Path: "/too-big"}, DefaultRequestOptions().WithMaxResponseBytes(16))
	if err != nil {
		t.Fatalf("per-request override failed: %v", err)
	}
	if len(resp.Body) != 11 {
		t.Fatalf("len=%d, want 11", len(resp.Body))
	}
}

func TestDoContextCancelDuringBackoffAndBeforeSend(t *testing.T) {
	t.Run("cancels promptly during retry backoff", func(t *testing.T) {
		var attempts atomic.Int32
		client, err := NewClient(ClientConfig{
			BaseURL: "https://example.invalid",
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				attempts.Add(1)
				return nil, errors.New("network error")
			}),
		})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		defer client.Close()

		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(25*time.Millisecond, cancel)

		start := time.Now()
		_, err = client.Do(ctx, RequestSpec{Path: "/retry"}, WithRetries(3).WithRetryDelay(5*time.Second))
		elapsed := time.Since(start)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("backoff did not honor ctx cancellation: elapsed=%v", elapsed)
		}
		if got := attempts.Load(); got != 1 {
			t.Fatalf("attempts=%d, want 1", got)
		}
	})

	t.Run("BeforeSend runs per attempt and aborts on error", func(t *testing.T) {
		var beforeCalls, httpCalls atomic.Int32
		client, err := NewClient(ClientConfig{
			BaseURL: "https://example.invalid",
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				httpCalls.Add(1)
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			}),
		})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		defer client.Close()

		sentinel := errors.New("rate limit exceeded")
		opts := WithRetries(2).WithRetryDelay(time.Millisecond).WithBeforeSend(func() error {
			if beforeCalls.Add(1) == 2 {
				return sentinel
			}
			return nil
		})
		_, err = client.Do(t.Context(), RequestSpec{Path: "/test"}, opts)
		if !errors.Is(err, sentinel) {
			t.Fatalf("expected sentinel error, got %v", err)
		}
		if beforeCalls.Load() != 2 || httpCalls.Load() != 1 {
			t.Fatalf("beforeCalls=%d httpCalls=%d, want 2 and 1", beforeCalls.Load(), httpCalls.Load())
		}
	})
}

func TestDoTimeoutAndSecretsRedaction(t *testing.T) {
	t.Run("per-request timeout overrides longer and shorter client timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(80 * time.Millisecond):
				_, _ = io.WriteString(w, `{"ok":true}`)
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(server.Close)

		// 客户端默认仅 20ms，单次请求通过 opts.Timeout=300ms 放宽后应成功。
		client, err := NewClient(ClientConfig{
			BaseURL: server.URL,
			Timeout: 20 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		defer client.Close()

		resp, err := client.Do(t.Context(), RequestSpec{Path: "/slow"}, DefaultRequestOptions().WithTimeout(300*time.Millisecond))
		if err != nil {
			t.Fatalf("longer per-request timeout should succeed: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status=%d, want 200", resp.StatusCode)
		}

		// 单次请求收紧为 15ms 应超时失败。
		client.SetTimeout(2 * time.Second)
		_, err = client.Do(t.Context(), RequestSpec{Path: "/slow"}, DefaultRequestOptions().WithTimeout(15*time.Millisecond))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded, got %v", err)
		}
	})

	t.Run("LogSecrets attached to returned error", func(t *testing.T) {
		secret := "super-secret-token-value"
		client, err := NewClient(ClientConfig{
			BaseURL: "https://example.invalid",
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("upstream rejected token %s", secret)
			}),
		})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		defer client.Close()

		_, err = client.Do(t.Context(), RequestSpec{Path: "/auth"}, DefaultRequestOptions().WithLogSecrets(secret))
		if err == nil {
			t.Fatal("expected error")
		}
		safe := logging.SafeLogError(err)
		if strings.Contains(safe, secret) {
			t.Fatalf("SafeLogError leaked secret: %q", safe)
		}
	})
}

func TestDoJSONAndUpstreamError(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			if got := r.Header.Get("Content-Type"); got != "application/json" {
				t.Fatalf("Content-Type=%q, want application/json", got)
			}
			body, _ := io.ReadAll(r.Body)
			if !bytes.Contains(body, []byte(`"ping"`)) {
				t.Fatalf("unexpected request body: %s", body)
			}
			_, _ = io.WriteString(w, `{"name":"qms"}`)
		case "/rate-limited":
			w.Header().Set("Retry-After", "45")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":"secret-token-echo"}`)
		case "/empty":
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(server.Close)

	client, err := NewClient(ClientConfig{BaseURL: server.URL})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	defer client.Close()

	got, resp, err := DoJSON[payload](t.Context(), client, RequestSpec{
		Method:   http.MethodPost,
		Path:     "/ok",
		JSONBody: map[string]string{"action": "ping"},
	}, nil)
	if err != nil {
		t.Fatalf("DoJSON failed: %v", err)
	}
	if got.Name != "qms" || resp.StatusCode != http.StatusOK {
		t.Fatalf("got=%+v status=%d", got, resp.StatusCode)
	}

	_, resp, err = DoJSON[payload](t.Context(), client, RequestSpec{Path: "/rate-limited"}, nil)
	if err == nil {
		t.Fatal("expected error for 429")
	}
	upErr, ok := errors.AsType[UpstreamError](err)
	if !ok {
		t.Fatalf("expected UpstreamError, got %T (%v)", err, err)
	}
	if upErr.HTTPStatusCode() != http.StatusTooManyRequests || !upErr.IsRateLimited() || upErr.RetryAfterDuration() != 45*time.Second {
		t.Fatalf("unexpected UpstreamError metadata: status=%d rateLimited=%v retryAfter=%v",
			upErr.HTTPStatusCode(), upErr.IsRateLimited(), upErr.RetryAfterDuration())
	}
	if strings.Contains(err.Error(), "secret-token-echo") {
		t.Fatalf("HTTPStatusError.Error leaked response body: %q", err.Error())
	}
	if resp == nil || !bytes.Contains(resp.Body, []byte("secret-token-echo")) {
		t.Fatalf("expected raw response body preserved on Response")
	}

	_, _, err = DoJSON[payload](t.Context(), client, RequestSpec{Path: "/empty"}, nil)
	if !errors.Is(err, ErrEmptyResponseBody) {
		t.Fatalf("expected ErrEmptyResponseBody, got %v", err)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		name   string
		header string
		want   time.Duration
	}{
		{name: "positive seconds", header: "120", want: 120 * time.Second},
		{name: "trimmed seconds", header: "  30 ", want: 30 * time.Second},
		{name: "zero seconds", header: "0", want: 0},
		{name: "negative seconds", header: "-5", want: 0},
		{name: "duration overflow int64 max", header: "9223372036854775807", want: 0},
		{name: "duration overflow boundary", header: "9223372037", want: 0},
		{name: "parseint range overflow", header: "99999999999999999999999", want: 0},
		{name: "future http date", header: now.Add(90 * time.Second).UTC().Format(http.TimeFormat), want: 90 * time.Second},
		{name: "past http date", header: now.Add(-10 * time.Second).UTC().Format(http.TimeFormat), want: 0},
		{name: "equal http date", header: now.UTC().Format(http.TimeFormat), want: 0},
		{name: "saturated http date", header: "Fri, 01 Jan 2400 00:00:00 GMT", want: 0},
		{name: "empty", header: "", want: 0},
		{name: "invalid", header: "not-a-date", want: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseRetryAfter(tc.header, now); got != tc.want {
				t.Fatalf("ParseRetryAfter(%q) = %v, want %v", tc.header, got, tc.want)
			}
		})
	}
}

func TestWithDispatchGrace(t *testing.T) {
	t.Run("completes within grace after caller cancels", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(entered)
			select {
			case <-release:
				_, _ = io.WriteString(w, "committed")
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(server.Close)

		client, err := NewClient(ClientConfig{BaseURL: server.URL})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		defer client.Close()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		type res struct {
			resp *Response
			err  error
		}
		ch := make(chan res, 1)
		go func() {
			r, e := client.Do(ctx, RequestSpec{Path: "/commit"}, WithRetries(0).WithDispatchGrace(time.Second))
			ch <- res{resp: r, err: e}
		}()

		<-entered
		cancel()
		time.AfterFunc(20*time.Millisecond, func() { releaseOnce.Do(func() { close(release) }) })

		got := <-ch
		if got.err != nil {
			t.Fatalf("expected completion within grace window, got %v", got.err)
		}
		if string(got.resp.Body) != "committed" {
			t.Fatalf("body=%q, want committed", got.resp.Body)
		}
	})

	t.Run("aborts after grace expires when upstream hangs", func(t *testing.T) {
		entered := make(chan struct{})
		hang := make(chan struct{})
		var releaseOnce sync.Once
		t.Cleanup(func() { releaseOnce.Do(func() { close(hang) }) })

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			select {
			case <-r.Context().Done():
			case <-hang:
			}
		}))
		t.Cleanup(server.Close)

		client, err := NewClient(ClientConfig{BaseURL: server.URL})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		defer client.Close()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		errCh := make(chan error, 1)
		start := time.Now()
		go func() {
			_, e := client.Do(ctx, RequestSpec{Path: "/hang"}, WithRetries(2).WithDispatchGrace(35*time.Millisecond))
			errCh <- e
		}()

		<-entered
		cancel()

		gotErr := <-errCh
		elapsed := time.Since(start)
		if !errors.Is(gotErr, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", gotErr)
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("grace timeout took too long: %v", elapsed)
		}
	})
}

func TestAccountCacheConcurrentOperations(t *testing.T) {
	type dummyClient struct {
		id    uint
		token atomic.Value
	}

	// 验证零值 AccountCache 也可直接安全使用。
	var cache AccountCache[*dummyClient]

	var createCalls atomic.Int32
	const goroutines = 24
	var wg sync.WaitGroup
	results := make([]*dummyClient, goroutines)

	for i := range goroutines {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = cache.GetOrCreate(101, func() *dummyClient {
				createCalls.Add(1)
				c := &dummyClient{id: 101}
				c.token.Store("initial-fresh-token")
				return c
			})
		}(i)
	}
	wg.Wait()

	if createCalls.Load() != 1 {
		t.Fatalf("createCalls=%d, want 1", createCalls.Load())
	}
	first := results[0]
	first.token.Store("rotated-token")
	for i, c := range results {
		if c != first {
			t.Fatalf("goroutine %d got different instance", i)
		}
	}

	// GetOrCreate 绝不能用调用方旧快照覆盖已有客户端的凭据。
	got := cache.GetOrCreate(101, func() *dummyClient {
		c := &dummyClient{id: 101}
		c.token.Store("stale-token")
		return c
	})
	if tok, _ := got.token.Load().(string); tok != "rotated-token" {
		t.Fatalf("GetOrCreate overwrote token: got %q, want rotated-token", tok)
	}

	// Upsert 在存在时更新，不存在时创建。
	cache.Upsert(101, func(c *dummyClient) {
		c.token.Store("upserted-token")
	}, func() *dummyClient {
		t.Fatal("Upsert should not create when key exists")
		return nil
	})
	if tok, _ := got.token.Load().(string); tok != "upserted-token" {
		t.Fatalf("token=%q, want upserted-token", tok)
	}

	replacement := &dummyClient{id: 101}
	prev, replaced := cache.Set(101, replacement)
	if !replaced || prev != first {
		t.Fatalf("Set returned prev=%v replaced=%v", prev, replaced)
	}

	// ForEach 快照迭代，回调内允许安全调用 Evict 不死锁。
	cache.GetOrCreate(202, func() *dummyClient { return &dummyClient{id: 202} })
	var visited []uint
	cache.ForEach(func(id uint, c *dummyClient) {
		visited = append(visited, id)
		if id == 202 {
			if evicted, ok := cache.Evict(202); !ok || evicted.id != 202 {
				t.Fatalf("Evict inside ForEach failed: ok=%v", ok)
			}
		}
	})
	if len(visited) != 2 || cache.Len() != 1 {
		t.Fatalf("visited=%v len=%d, want 2 visited and 1 remaining", visited, cache.Len())
	}
	if _, ok := cache.Get(202); ok {
		t.Fatal("evicted key 202 still present")
	}

	// 并发混合读写压测。
	for g := range 16 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for step := range 50 {
				id := uint((worker + step) % 5)
				switch step % 4 {
				case 0:
					cache.GetOrCreate(id, func() *dummyClient { return &dummyClient{id: id} })
				case 1:
					cache.Upsert(id, func(c *dummyClient) {
						c.token.Store(fmt.Sprintf("tok-%d-%d", worker, step))
					}, func() *dummyClient {
						return &dummyClient{id: id}
					})
				case 2:
					cache.ForEach(func(uint, *dummyClient) {})
				case 3:
					cache.Evict(id)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestClientTransportProxyAndConcurrency(t *testing.T) {
	t.Run("default transport pooled config", func(t *testing.T) {
		client, err := NewClient(ClientConfig{})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		defer client.Close()

		tr, ok := client.HTTPClient().Transport.(*http.Transport)
		if !ok || tr == nil {
			t.Fatalf("expected *http.Transport, got %T", client.HTTPClient().Transport)
		}
		if tr.ResponseHeaderTimeout != DefaultResponseHeaderTimeout {
			t.Fatalf("ResponseHeaderTimeout=%v, want %v", tr.ResponseHeaderTimeout, DefaultResponseHeaderTimeout)
		}
		if tr.IdleConnTimeout != DefaultIdleConnTimeout {
			t.Fatalf("IdleConnTimeout=%v, want %v", tr.IdleConnTimeout, DefaultIdleConnTimeout)
		}
		if tr.MaxIdleConnsPerHost != DefaultMaxIdleConnsPerHost {
			t.Fatalf("MaxIdleConnsPerHost=%d, want %d", tr.MaxIdleConnsPerHost, DefaultMaxIdleConnsPerHost)
		}
		if tr.Proxy != nil {
			t.Fatal("default direct transport must explicitly set Proxy to nil")
		}
	})

	t.Run("default transport ignores HTTP_PROXY environment variable", func(t *testing.T) {
		var envProxyHits atomic.Int32
		envProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			envProxyHits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		t.Cleanup(envProxy.Close)

		var targetHits atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits.Add(1)
			_, _ = io.WriteString(w, "direct-ok")
		}))
		t.Cleanup(target.Close)

		t.Setenv("HTTP_PROXY", envProxy.URL)
		t.Setenv("HTTPS_PROXY", envProxy.URL)
		t.Setenv("NO_PROXY", "")

		client, err := NewClient(ClientConfig{BaseURL: target.URL})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		defer client.Close()

		resp, err := client.Do(t.Context(), RequestSpec{Path: "/direct"}, nil)
		if err != nil {
			t.Fatalf("direct request should ignore env proxy, got err: %v", err)
		}
		if string(resp.Body) != "direct-ok" || targetHits.Load() != 1 || envProxyHits.Load() != 0 {
			t.Fatalf("body=%q targetHits=%d envProxyHits=%d", resp.Body, targetHits.Load(), envProxyHits.Load())
		}
	})

	t.Run("proxy transport configuration and fail-closed on invalid proxy", func(t *testing.T) {
		if _, err := NewClient(ClientConfig{ProxyURL: "socks4://127.0.0.1:1080"}); err == nil {
			t.Fatal("expected error for unsupported proxy scheme")
		}
		if _, err := NewClient(ClientConfig{ProxyURL: "socks5://127.0.0.1:99999"}); err == nil {
			t.Fatal("expected error for out-of-range proxy port")
		}

		var proxied atomic.Int32
		proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxied.Add(1)
			_, _ = io.WriteString(w, "via-proxy")
		}))
		t.Cleanup(proxyServer.Close)

		client, err := NewClient(ClientConfig{ProxyURL: proxyServer.URL})
		if err != nil {
			t.Fatalf("NewClient with valid proxy failed: %v", err)
		}
		defer client.Close()

		resp, err := client.Do(t.Context(), RequestSpec{Path: "http://upstream.invalid/ping"}, nil)
		if err != nil {
			t.Fatalf("proxied Do failed: %v", err)
		}
		if string(resp.Body) != "via-proxy" || proxied.Load() != 1 {
			t.Fatalf("body=%q proxied=%d", resp.Body, proxied.Load())
		}
	})

	t.Run("concurrent SetTransport SetBaseURL SetTimeout HTTPClient Close and Do", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "ok")
		}))
		t.Cleanup(server.Close)

		client, err := NewClient(ClientConfig{BaseURL: server.URL})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		defer client.Close()

		var wg sync.WaitGroup
		for i := range 16 {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for step := range 20 {
					switch step % 5 {
					case 0:
						_, _ = client.Do(t.Context(), RequestSpec{Path: "/ping"}, nil)
					case 1:
						client.SetTimeout(time.Duration(10+worker) * time.Second)
					case 2:
						client.SetBaseURL(server.URL)
					case 3:
						client.SetTransport(server.Client().Transport)
					case 4:
						_ = client.HTTPClient()
						client.CloseIdleConnections()
					}
				}
			}(i)
		}
		wg.Wait()

		if err := client.Close(); err != nil {
			t.Fatalf("Close failed: %v", err)
		}
	})
}

func TestDo429RespectsCappedRetryAfter(t *testing.T) {
	t.Run("uses Retry-After ahead of RetryDelay", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var attempts atomic.Int32
			var timestamps []time.Time
			client, err := NewClient(ClientConfig{
				BaseURL: "https://example.invalid",
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					timestamps = append(timestamps, time.Now())
					if attempts.Add(1) == 1 {
						return &http.Response{
							StatusCode: http.StatusTooManyRequests,
							Header:     http.Header{"Retry-After": {"5"}},
							Body:       io.NopCloser(strings.NewReader("rate limited")),
							Request:    r,
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader("ok")),
						Request:    r,
					}, nil
				}),
			})
			if err != nil {
				t.Fatalf("NewClient failed: %v", err)
			}
			defer client.Close()

			resp, err := client.Do(t.Context(), RequestSpec{Path: "/rl"}, WithRetries(1).WithRetryDelay(time.Second))
			if err != nil {
				t.Fatalf("Do failed: %v", err)
			}
			if resp.StatusCode != http.StatusOK || len(timestamps) != 2 {
				t.Fatalf("status=%d timestamps=%d", resp.StatusCode, len(timestamps))
			}
			if elapsed := timestamps[1].Sub(timestamps[0]); elapsed != 5*time.Second {
				t.Fatalf("429 Retry-After wait = %v, want 5s", elapsed)
			}
		})
	})

	t.Run("caps excessive Retry-After at DefaultMaxRetryAfter", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var attempts atomic.Int32
			var timestamps []time.Time
			client, err := NewClient(ClientConfig{
				BaseURL: "https://example.invalid",
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					timestamps = append(timestamps, time.Now())
					if attempts.Add(1) == 1 {
						return &http.Response{
							StatusCode: http.StatusTooManyRequests,
							Header:     http.Header{"Retry-After": {"3600"}},
							Body:       io.NopCloser(strings.NewReader("rate limited")),
							Request:    r,
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader("ok")),
						Request:    r,
					}, nil
				}),
			})
			if err != nil {
				t.Fatalf("NewClient failed: %v", err)
			}
			defer client.Close()

			resp, err := client.Do(t.Context(), RequestSpec{Path: "/rl-cap"}, WithRetries(1).WithRetryDelay(time.Second))
			if err != nil {
				t.Fatalf("Do failed: %v", err)
			}
			if resp.StatusCode != http.StatusOK || len(timestamps) != 2 {
				t.Fatalf("status=%d timestamps=%d", resp.StatusCode, len(timestamps))
			}
			if elapsed := timestamps[1].Sub(timestamps[0]); elapsed != DefaultMaxRetryAfter {
				t.Fatalf("capped 429 Retry-After wait = %v, want %v", elapsed, DefaultMaxRetryAfter)
			}
		})
	})

	t.Run("falls back to RetryDelay when Retry-After is absent", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var attempts atomic.Int32
			var timestamps []time.Time
			client, err := NewClient(ClientConfig{
				BaseURL: "https://example.invalid",
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					timestamps = append(timestamps, time.Now())
					if attempts.Add(1) == 1 {
						return &http.Response{
							StatusCode: http.StatusTooManyRequests,
							Header:     http.Header{},
							Body:       io.NopCloser(strings.NewReader("rate limited")),
							Request:    r,
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader("ok")),
						Request:    r,
					}, nil
				}),
			})
			if err != nil {
				t.Fatalf("NewClient failed: %v", err)
			}
			defer client.Close()

			resp, err := client.Do(t.Context(), RequestSpec{Path: "/rl-fallback"}, WithRetries(1).WithRetryDelay(3*time.Second))
			if err != nil {
				t.Fatalf("Do failed: %v", err)
			}
			if resp.StatusCode != http.StatusOK || len(timestamps) != 2 {
				t.Fatalf("status=%d timestamps=%d", resp.StatusCode, len(timestamps))
			}
			if elapsed := timestamps[1].Sub(timestamps[0]); elapsed != 3*time.Second {
				t.Fatalf("fallback 429 wait = %v, want 3s", elapsed)
			}
		})
	})
}
