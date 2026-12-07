package tmdb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/time/rate"

	"qmediasync/internal/helpers"
)

func TestClientsKeepCapturedConfigurationAndClosePrivatePool(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	closed := make(chan struct{}, 2)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.Query().Get("api_key")+":"+r.URL.Query().Get("language")+":"+r.RemoteAddr)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1,"title":"movie"}`))
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	server.Start()
	defer server.Close()
	first, err := NewClient("saved", "", server.URL, "zh-CN", "")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	draft, err := NewClient("draft", "", server.URL, "en-US", "")
	if err != nil {
		t.Fatal(err)
	}
	defer draft.Close()
	for _, operation := range []struct {
		client   *Client
		language string
	}{{first, "zh-CN"}, {draft, "en-US"}, {first, "zh-CN"}} {
		if _, err := operation.client.GetMovieDetail(context.Background(), 1, operation.language); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	if len(requests) != 3 || requests[0] != requests[2] || requests[0] == requests[1] {
		t.Errorf("captured configuration / connection reuse: %v", requests)
	}
	mu.Unlock()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("private idle connection remained open")
	}
	if _, err := draft.GetMovieDetail(context.Background(), 1, "en-US"); err != nil {
		t.Fatalf("closing another scope affected draft: %v", err)
	}
}

func TestClientsShareRequestQuota(t *testing.T) {
	old := requestLimiter
	requestLimiter = rate.NewLimiter(rate.Every(time.Hour), 1)
	defer func() { requestLimiter = old }()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1}`))
	}))
	defer server.Close()
	first, err := NewClient("first", "", server.URL, "zh-CN", "")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := NewClient("second", "", server.URL, "zh-CN", "")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err := first.GetMovieDetail(context.Background(), 1, "zh-CN"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = second.GetMovieDetail(ctx, 1, "zh-CN")
	if err == nil {
		t.Fatal("a new client reset the shared quota")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("quota retry ignored cancellation: %v", err)
	}
}

func TestAccessTokenBearerHeaderDefaultLanguageAndSecretsRedacted(t *testing.T) {
	const secretToken = "tmdb-bearer-secret-token"
	const secretKey = "tmdb-fallback-api-key"

	var logs bytes.Buffer
	oldLogger := helpers.TMDBLog
	helpers.TMDBLog = &helpers.QLogger{Logger: log.New(&logs, "", 0)}
	t.Cleanup(func() { helpers.TMDBLog = oldLogger })

	type seen struct {
		auth   string
		apiKey string
		lang   string
		ua     string
	}
	var got seen
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = seen{
			auth:   r.Header.Get("Authorization"),
			apiKey: r.URL.Query().Get("api_key"),
			lang:   r.URL.Query().Get("language"),
			ua:     r.Header.Get("User-Agent"),
		}
		if r.URL.Path == "/3/movie/401" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("denied " + secretToken + " " + secretKey))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":10,"title":"Matrix"}`))
	}))
	defer server.Close()

	bearerClient, err := NewClient(secretKey, secretToken, server.URL, "zh-CN", "")
	if err != nil {
		t.Fatal(err)
	}
	defer bearerClient.Close()

	detail, err := bearerClient.GetMovieDetail(context.Background(), 10, "")
	if err != nil {
		t.Fatalf("GetMovieDetail failed: %v", err)
	}
	if detail.Title != "Matrix" {
		t.Fatalf("unexpected detail: %+v", detail)
	}
	if got.auth != "Bearer "+secretToken || got.apiKey != "" || got.lang != "zh-CN" || got.ua != defaultUserAgent {
		t.Fatalf("unexpected bearer request attributes: %+v", got)
	}

	if _, err := bearerClient.GetMovieDetail(context.Background(), 401, ""); err == nil {
		t.Fatal("expected 401 error")
	}
	if strings.Contains(logs.String(), secretToken) || strings.Contains(logs.String(), secretKey) {
		t.Fatalf("TMDB logs leaked credentials: %s", logs.String())
	}

	keyClient, err := NewClient(secretKey, "", server.URL, "ja-JP", "")
	if err != nil {
		t.Fatal(err)
	}
	defer keyClient.Close()

	if _, err := keyClient.GetMovieDetail(context.Background(), 10, ""); err != nil {
		t.Fatalf("apiKey fallback failed: %v", err)
	}
	if got.auth != "" || got.apiKey != secretKey || got.lang != "ja-JP" {
		t.Fatalf("unexpected apiKey fallback request attributes: %+v", got)
	}
}

func TestGetMovieAndTvImagesLanguageFallbackAndNoDuplicateParams(t *testing.T) {
	const apiKey = "img-test-key"

	type reqRecord struct {
		path      string
		languages []string
		apiKeys   []string
	}
	var mu sync.Mutex
	var calls []reqRecord

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, reqRecord{
			path:      r.URL.Path,
			languages: append([]string(nil), r.URL.Query()["language"]...),
			apiKeys:   append([]string(nil), r.URL.Query()["api_key"]...),
		})
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		lang := r.URL.Query().Get("language")
		switch r.URL.Path {
		case "/3/movie/10/images":
			if lang == "zh-CN" {
				_, _ = w.Write([]byte(`{"id":10,"posters":[],"backdrops":[],"logos":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":10,"posters":[{"file_path":"/en-movie.jpg","iso_639_1":"en"}]}`))
		case "/3/tv/20/images":
			if lang == "zh-CN" {
				_, _ = w.Write([]byte(`{"id":20,"posters":[],"backdrops":[],"logos":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":20,"posters":[{"file_path":"/en-tv.jpg","iso_639_1":"en"}]}`))
		case "/3/movie/11/images":
			if lang == "en-US" {
				_, _ = w.Write([]byte(`{"id":11,"posters":[],"backdrops":[],"logos":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":11,"posters":[{"file_path":"/zh-movie.jpg","iso_639_1":"zh"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewClient(apiKey, "", server.URL, "zh-CN", "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	movieImgs, err := client.GetMovieImages(context.Background(), 10, "")
	if err != nil {
		t.Fatalf("GetMovieImages failed: %v", err)
	}
	if len(movieImgs.Posters) != 1 || movieImgs.Posters[0].FilePath != "/en-movie.jpg" {
		t.Fatalf("unexpected movie fallback images: %+v", movieImgs)
	}

	tvImgs, err := client.GetTvImages(context.Background(), 20, "zh-CN")
	if err != nil {
		t.Fatalf("GetTvImages failed: %v", err)
	}
	if len(tvImgs.Posters) != 1 || tvImgs.Posters[0].FilePath != "/en-tv.jpg" {
		t.Fatalf("unexpected tv fallback images: %+v", tvImgs)
	}

	movieEnFallback, err := client.GetMovieImages(context.Background(), 11, "en-US")
	if err != nil {
		t.Fatalf("GetMovieImages en-US->zh-CN fallback failed: %v", err)
	}
	if len(movieEnFallback.Posters) != 1 || movieEnFallback.Posters[0].FilePath != "/zh-movie.jpg" {
		t.Fatalf("unexpected en-US->zh-CN fallback images: %+v", movieEnFallback)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 6 {
		t.Fatalf("expected 6 upstream calls, got %d: %+v", len(calls), calls)
	}
	want := []struct {
		path string
		lang string
	}{
		{"/3/movie/10/images", "zh-CN"},
		{"/3/movie/10/images", "en-US"},
		{"/3/tv/20/images", "zh-CN"},
		{"/3/tv/20/images", "en-US"},
		{"/3/movie/11/images", "en-US"},
		{"/3/movie/11/images", "zh-CN"},
	}
	for i, w := range want {
		if calls[i].path != w.path || len(calls[i].languages) != 1 || calls[i].languages[0] != w.lang {
			t.Fatalf("call[%d] = %+v, want path=%s lang=%s", i, calls[i], w.path, w.lang)
		}
		if len(calls[i].apiKeys) != 1 || calls[i].apiKeys[0] != apiKey {
			t.Fatalf("call[%d] duplicated or missing api_key: %+v", i, calls[i].apiKeys)
		}
	}
}

func TestDoRequest429RetryAfter5xxRetryAnd4xxShortCircuit(t *testing.T) {
	t.Run("429-honors-retry-after", func(t *testing.T) {
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if attempts.Add(1) == 1 {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer server.Close()

		client, err := NewClient("k", "", server.URL, "zh-CN", "")
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		start := time.Now()
		resp, err := client.doRequest(context.Background(), http.MethodGet, "/test", nil, &RequestConfig{
			MaxRetries: 1,
			RetryDelay: 10 * time.Millisecond,
			Timeout:    5 * time.Second,
		})
		elapsed := time.Since(start)
		if err != nil || !resp.IsSuccess() {
			t.Fatalf("expected 429 retry to succeed, resp=%+v err=%v", resp, err)
		}
		if attempts.Load() != 2 || elapsed < 900*time.Millisecond {
			t.Fatalf("expected 2 attempts with ~1s Retry-After, attempts=%d elapsed=%v", attempts.Load(), elapsed)
		}
	})

	t.Run("5xx-retries-and-4xx-short-circuits", func(t *testing.T) {
		var attempts503, attempts404 atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/3/retry503":
				if attempts503.Add(1) <= 2 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte(`{"ok":true}`))
			case "/3/fail404":
				attempts404.Add(1)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		client, err := NewClient("k", "", server.URL, "zh-CN", "")
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		cfg := &RequestConfig{MaxRetries: 2, RetryDelay: 10 * time.Millisecond, Timeout: 5 * time.Second}
		resp, err := client.doRequest(context.Background(), http.MethodGet, "/retry503", nil, cfg)
		if err != nil || !resp.IsSuccess() || attempts503.Load() != 3 {
			t.Fatalf("expected 503 to recover after 3 attempts, resp=%+v err=%v attempts=%d", resp, err, attempts503.Load())
		}

		resp404, err := client.doRequest(context.Background(), http.MethodGet, "/fail404", nil, cfg)
		if err != nil || resp404.StatusCode != http.StatusNotFound || attempts404.Load() != 1 {
			t.Fatalf("expected 404 to short-circuit in 1 attempt, resp=%+v err=%v attempts=%d", resp404, err, attempts404.Load())
		}
	})
}

func TestSingleflightAndTTLCacheDeduplication(t *testing.T) {
	if requestLimiter.Limit() != rate.Limit(3.5) || requestLimiter.Burst() != 20 {
		t.Fatalf("unexpected default requestLimiter: limit=%v burst=%d", requestLimiter.Limit(), requestLimiter.Burst())
	}

	var tvHits, seasonHits, movieHits atomic.Int32
	gate := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/tv/100":
			tvHits.Add(1)
			<-gate
			_, _ = w.Write([]byte(`{"id":100,"name":"Show"}`))
		case "/3/tv/100/season/1":
			seasonHits.Add(1)
			_, _ = w.Write([]byte(`{"id":101,"season_number":1,"name":"S1"}`))
		case "/3/movie/200":
			movieHits.Add(1)
			_, _ = w.Write([]byte(`{"id":200,"title":"Movie"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewClient("cache-key", "", server.URL, "zh-CN", "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tv, err := client.GetTvDetail(context.Background(), 100, "")
			if err != nil || tv.Name != "Show" {
				errs <- fmt.Errorf("GetTvDetail: %+v %v", tv, err)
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
	if tvHits.Load() != 1 {
		t.Fatalf("expected singleflight to coalesce GetTvDetail to 1 hit, got %d", tvHits.Load())
	}

	if _, err := client.GetTvDetail(context.Background(), 100, "zh-CN"); err != nil {
		t.Fatal(err)
	}
	if tvHits.Load() != 1 {
		t.Fatalf("expected TTL cache hit for GetTvDetail, got %d hits", tvHits.Load())
	}

	if _, err := client.GetTvSeasonDetail(context.Background(), 100, 1, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetTvSeasonDetail(context.Background(), 100, 1, "zh-CN"); err != nil {
		t.Fatal(err)
	}
	if seasonHits.Load() != 1 {
		t.Fatalf("expected TTL cache hit for GetTvSeasonDetail, got %d hits", seasonHits.Load())
	}

	if _, err := client.GetMovieDetail(context.Background(), 200, "zh-CN"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetMovieDetail(context.Background(), 200, "zh-CN"); err != nil {
		t.Fatal(err)
	}
	if movieHits.Load() != 2 {
		t.Fatalf("expected sequential GetMovieDetail not to cache across sequential calls, got %d hits", movieHits.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestTMDBSingleflightLeaderCancellationDoesNotPoisonWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var hits atomic.Int32
		entered := make(chan struct{})
		release := make(chan struct{})
		var reqCtxErr atomic.Value

		client, err := NewClient("sf-key", "", "https://tmdb.invalid", "zh-CN", "")
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		client.rateLimiter = nil
		client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if hits.Add(1) == 1 {
				close(entered)
			}
			select {
			case <-release:
				reqCtxErr.Store(r.Context().Err() != nil)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"id":777,"name":"Resilient"}`)),
					Request:    r,
				}, nil
			case <-r.Context().Done():
				reqCtxErr.Store(true)
				return nil, r.Context().Err()
			}
		}))

		leaderCtx, cancelLeader := context.WithCancel(t.Context())
		defer cancelLeader()
		leaderErrCh := make(chan error, 1)
		go func() {
			_, err := client.GetTvDetail(leaderCtx, 777, "zh-CN")
			leaderErrCh <- err
		}()

		<-entered

		type waiterResult struct {
			tv  *TvDetail
			err error
		}
		waiterCh := make(chan waiterResult, 1)
		go func() {
			tv, err := client.GetTvDetail(t.Context(), 777, "zh-CN")
			waiterCh <- waiterResult{tv: tv, err: err}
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
		if waiterRes.tv == nil || waiterRes.tv.ID != 777 || waiterRes.tv.Name != "Resilient" {
			t.Fatalf("unexpected waiter result: %+v", waiterRes.tv)
		}
		if canceled, _ := reqCtxErr.Load().(bool); canceled {
			t.Fatal("upstream flight context was cancelled by leader")
		}
		if hits.Load() != 1 {
			t.Fatalf("expected 1 coalesced HTTP hit, got %d", hits.Load())
		}
	})
}

func TestTMDBRetryAfterCappedAt60Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		client, err := NewClient("k", "", "https://tmdb.invalid", "zh-CN", "")
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		client.rateLimiter = nil
		client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if attempts.Add(1) == 1 {
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": {"86400"}},
					Body:       io.NopCloser(strings.NewReader(`{}`)),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
				Request:    r,
			}, nil
		}))

		start := time.Now()
		resp, err := client.doRequest(t.Context(), http.MethodGet, "/test", nil, &RequestConfig{
			MaxRetries: 1,
			RetryDelay: 10 * time.Millisecond,
			Timeout:    5 * time.Second,
		})
		elapsed := time.Since(start)
		if err != nil || !resp.IsSuccess() {
			t.Fatalf("expected 429 retry to succeed, resp=%+v err=%v", resp, err)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts=%d, want 2", attempts.Load())
		}
		if elapsed != 60*time.Second {
			t.Fatalf("Retry-After delay = %v, want capped 60s", elapsed)
		}
	})
}

func TestTMDBSingleflightDetachedLoggerMutationHasNoRaceAndNilLoggerSafe(t *testing.T) {
	oldLogger := helpers.TMDBLog
	t.Cleanup(func() { helpers.TMDBLog = oldLogger })

	synctest.Test(t, func(t *testing.T) {
		helpers.TMDBLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

		entered := make(chan struct{})
		release := make(chan struct{})
		var attempts atomic.Int32

		client, err := NewClient("sf-key", "", "https://tmdb.invalid", "zh-CN", "")
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		client.rateLimiter = nil
		client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if attempts.Add(1) == 1 {
				close(entered)
				<-release
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"status_message":"busy"}`)),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"status_message":"denied"}`)),
				Request:    r,
			}, nil
		}))

		leaderCtx, cancelLeader := context.WithCancel(t.Context())
		defer cancelLeader()
		leaderErrCh := make(chan error, 1)
		go func() {
			_, err := client.GetMovieDetail(leaderCtx, 888, "zh-CN")
			leaderErrCh <- err
		}()

		<-entered

		waiterDone := make(chan error, 1)
		go func() {
			_, err := client.GetMovieDetail(t.Context(), 888, "zh-CN")
			waiterDone <- err
		}()
		synctest.Wait()

		cancelLeader()
		if err := <-leaderErrCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled leader got %v, want context.Canceled", err)
		}

		// 释放单飞请求后立即并发改写全局 TMDBLog，确保已脱离调用方的 singleflight 协程
		// 只使用调用时捕获的 logger（触发 Infof、Warnf、Errorf 均无竞争）。
		close(release)
		helpers.TMDBLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
		helpers.TMDBLog = nil

		if err := <-waiterDone; err == nil {
			t.Fatal("expected waiter to receive 401 error after 503 retry")
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}

		if _, err := client.GetMovieDetail(t.Context(), 889, "zh-CN"); err == nil {
			t.Fatal("expected 401 error with nil TMDBLog")
		}
	})
}
