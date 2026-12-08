package fanart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
)

func captureFanartAppLogger(t *testing.T, level helpers.LogLevel) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	oldLogger := helpers.AppLogger
	oldLevel := helpers.ConfiguredLogLevel()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&buf, "", 0)}
	helpers.SetGlobalLogLevel(level)
	t.Cleanup(func() {
		helpers.AppLogger = oldLogger
		helpers.SetGlobalLogLevel(oldLevel)
	})
	return &buf
}

func TestGetMovieAndShowImagesSuccessAndSecretFreeLogging(t *testing.T) {
	const secretKey = "fanart-super-secret-key"
	logs := captureFanartAppLogger(t, helpers.LogLevelDebug)

	var gotMovieAuth, gotShowAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/movies/603":
			gotMovieAuth = r.URL.Query().Get("api_key")
			_, _ = w.Write([]byte(`{"name":"The Matrix","tmdb_id":"603","hdmovielogo":[{"id":"1","url":"https://img.example/logo.png","lang":"en","likes":"5"}]}`))
		case "/tv/121361":
			gotShowAuth = r.URL.Query().Get("api_key")
			_, _ = w.Write([]byte(`{"name":"Game of Thrones","thetvdb_id":"121361","tvposter":[{"id":"2","url":"https://img.example/poster.jpg","lang":"en","likes":"10","season":"all"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewClient(secretKey, "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.SetBaseURL(server.URL)

	movie, err := client.GetMovieImages(context.Background(), 603)
	if err != nil {
		t.Fatalf("GetMovieImages failed: %v", err)
	}
	if movie.Name != "The Matrix" || len(movie.HDMovieLogo) != 1 || gotMovieAuth != secretKey {
		t.Fatalf("unexpected movie response or key: %+v key=%q", movie, gotMovieAuth)
	}

	show, err := client.GetShowImages(context.Background(), "121361")
	if err != nil {
		t.Fatalf("GetShowImages failed: %v", err)
	}
	if show.Name != "Game of Thrones" || len(show.TVPoster) != 1 || gotShowAuth != secretKey {
		t.Fatalf("unexpected show response or key: %+v key=%q", show, gotShowAuth)
	}

	logged := logs.String()
	if !strings.Contains(logged, "[DEBUG]") {
		t.Fatalf("expected DEBUG start logs, got: %s", logged)
	}
	if strings.Contains(logged, secretKey) {
		t.Fatalf("API key leaked into logs: %s", logged)
	}
}

func TestFanartErrorStatusAndSecretRedaction(t *testing.T) {
	const secretKey = "fanart-error-secret"

	for _, tc := range []struct {
		name      string
		status    int
		body      string
		wantLevel string
	}{
		{name: "not-found", status: http.StatusNotFound, body: `{"status":"error","api_key":"` + secretKey + `"}`, wantLevel: "[WARN]"},
		{name: "server-error", status: http.StatusBadGateway, body: `upstream failure ` + secretKey, wantLevel: "[ERROR]"},
		{name: "rate-limited", status: http.StatusTooManyRequests, body: `rate limit ` + secretKey, wantLevel: "[ERROR]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureFanartAppLogger(t, helpers.LogLevelDebug)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			client, err := NewClient(secretKey, "")
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			client.SetBaseURL(server.URL)

			_, err = client.GetMovieImages(context.Background(), 999)
			if err == nil {
				t.Fatal("expected error on non-2xx status")
			}
			statusErr, ok := errors.AsType[*cloudkit.HTTPStatusError](err)
			if !ok || statusErr.StatusCode != tc.status {
				t.Fatalf("expected *cloudkit.HTTPStatusError(%d), got %v", tc.status, err)
			}
			if strings.Contains(err.Error(), secretKey) || strings.Contains(helpers.SafeLogError(err), secretKey) {
				t.Fatalf("error leaked secret: %v", err)
			}

			logged := logs.String()
			if !strings.Contains(logged, "[DEBUG]") || !strings.Contains(logged, tc.wantLevel) {
				t.Fatalf("expected DEBUG and %s logs, got: %s", tc.wantLevel, logged)
			}
			if strings.Contains(logged, secretKey) {
				t.Fatalf("logs leaked API key: %s", logged)
			}
		})
	}
}

func TestFanartInvalidProxyRejectedAndNilLoggerSafe(t *testing.T) {
	oldLogger := helpers.AppLogger
	helpers.AppLogger = nil
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	if _, err := NewClient("key", "://invalid-proxy"); err == nil {
		t.Fatal("expected invalid proxy URL to fail")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client, err := NewClient("key", "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.SetBaseURL(server.URL)

	if _, err := client.GetShowImages(context.Background(), "42"); err == nil {
		t.Fatal("expected HTTP 500 error")
	}
}

func TestFanartCacheSingleflightAndEviction(t *testing.T) {
	var hits atomic.Int32
	gate := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/movies/100" {
			<-gate
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"name":"Movie %s","tmdb_id":"100"}`, r.URL.Path)
	}))
	defer server.Close()

	client, err := NewClient("key", "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.SetBaseURL(server.URL)

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := client.GetMovieImages(context.Background(), 100)
			if err != nil {
				errs <- err
				return
			}
			if res == nil || res.TmdbID != "100" {
				errs <- fmt.Errorf("unexpected response: %+v", res)
			}
		}()
	}

	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected singleflight to coalesce concurrent calls into 1 HTTP hit, got %d", hits.Load())
	}

	if _, err := client.GetMovieImages(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected cached second call not to hit upstream, got %d", hits.Load())
	}

	cache := newResponseCache(time.Minute, 512)
	now := time.Now()
	for i := range 600 {
		cache.set(fmt.Sprintf("k-%d", i), []byte(`{}`), now.Add(time.Duration(i)*time.Millisecond))
	}
	if len(cache.entries) > 512 {
		t.Fatalf("cache exceeded max entries: %d", len(cache.entries))
	}
}

func TestFanartConcurrentSetBaseURLTimeoutAndRequestsRace(t *testing.T) {
	serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"A"}`))
	}))
	defer serverA.Close()
	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"B"}`))
	}))
	defer serverB.Close()

	client, err := NewClient("key", "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.SetBaseURL(serverA.URL)

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				client.SetBaseURL(serverA.URL)
				client.SetTimeout(5 * time.Second)
			} else {
				client.SetBaseURL(serverB.URL)
				client.SetTimeout(10 * time.Second)
			}
			_, _ = client.GetMovieImages(context.Background(), int64(idx+1))
			_, _ = client.GetShowImages(context.Background(), fmt.Sprintf("%d", idx+1))
		}(i)
	}
	wg.Wait()
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestFanartSingleflightLeaderCancellationDoesNotPoisonWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var hits atomic.Int32
		entered := make(chan struct{})
		release := make(chan struct{})
		var reqCtxCanceled atomic.Bool

		client, err := NewClient("sf-key", "")
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		client.SetBaseURL("https://fanart.invalid")
		client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if hits.Add(1) == 1 {
				close(entered)
			}
			select {
			case <-release:
				reqCtxCanceled.Store(r.Context().Err() != nil)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"name":"Resilient","tmdb_id":"777"}`)),
					Request:    r,
				}, nil
			case <-r.Context().Done():
				reqCtxCanceled.Store(true)
				return nil, r.Context().Err()
			}
		}))

		leaderCtx, cancelLeader := context.WithCancel(t.Context())
		defer cancelLeader()
		leaderErrCh := make(chan error, 1)
		go func() {
			_, err := client.GetMovieImages(leaderCtx, 777)
			leaderErrCh <- err
		}()

		<-entered

		type waiterResult struct {
			res *MovieImagesResponse
			err error
		}
		waiterCh := make(chan waiterResult, 1)
		go func() {
			res, err := client.GetMovieImages(t.Context(), 777)
			waiterCh <- waiterResult{res: res, err: err}
		}()
		synctest.Wait()

		cancelLeader()
		synctest.Wait()

		if err := <-leaderErrCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled leader got %v, want context.Canceled", err)
		}

		close(release)
		waiterRes := <-waiterCh
		if waiterRes.err != nil {
			t.Fatalf("coalesced waiter failed after leader cancellation: %v", waiterRes.err)
		}
		if waiterRes.res == nil || waiterRes.res.TmdbID != "777" || waiterRes.res.Name != "Resilient" {
			t.Fatalf("unexpected waiter result: %+v", waiterRes.res)
		}
		if reqCtxCanceled.Load() {
			t.Fatal("upstream flight context was cancelled by leader")
		}
		if hits.Load() != 1 {
			t.Fatalf("expected 1 coalesced HTTP hit, got %d", hits.Load())
		}
	})
}

func TestFanartSingleflightDetachedLoggerMutationHasNoRace(t *testing.T) {
	oldLogger := helpers.AppLogger
	oldLevel := helpers.ConfiguredLogLevel()
	helpers.SetGlobalLogLevel(helpers.LogLevelDebug)
	t.Cleanup(func() {
		helpers.AppLogger = oldLogger
		helpers.SetGlobalLogLevel(oldLevel)
	})

	synctest.Test(t, func(t *testing.T) {
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

		entered := make(chan struct{})
		release := make(chan struct{})

		client, err := NewClient("sf-key", "")
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		client.SetBaseURL("https://fanart.invalid")
		client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			close(entered)
			<-release
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":"upstream"}`)),
				Request:    r,
			}, nil
		}))

		leaderCtx, cancelLeader := context.WithCancel(t.Context())
		defer cancelLeader()
		leaderErrCh := make(chan error, 1)
		go func() {
			_, err := client.GetMovieImages(leaderCtx, 888)
			leaderErrCh <- err
		}()

		<-entered

		waiterDone := make(chan error, 1)
		go func() {
			_, err := client.GetMovieImages(t.Context(), 888)
			waiterDone <- err
		}()
		synctest.Wait()

		cancelLeader()
		if err := <-leaderErrCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled leader got %v, want context.Canceled", err)
		}

		// 释放单飞请求后立即并发改写全局 AppLogger，确保已脱离调用方的 singleflight 协程
		// 只使用调用时捕获的 logger（触发 Debugf、SensitiveDebugText、Errorf 均无竞争）。
		close(release)
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
		helpers.AppLogger = nil

		if err := <-waiterDone; err == nil {
			t.Fatal("expected waiter to receive HTTP 502 error")
		}
	})
}
