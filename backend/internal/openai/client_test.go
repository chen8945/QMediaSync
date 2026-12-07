package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"qmediasync/internal/helpers"
)

func TestChatCompletionFailureRetainsMessageWithoutPrintingBody(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previousStdout := os.Stdout
	os.Stdout = writer
	t.Cleanup(func() {
		os.Stdout = previousStdout
		writer.Close()
		reader.Close()
	})
	for _, test := range []struct {
		name, body, message string
		status              int
	}{
		{"nested-string-code", `{"error":{"message":"quota detail","code":"insufficient_quota"},"private":"body-private"}`, "quota detail", http.StatusTooManyRequests},
		{"nested-null-code", `{"error":{"message":"provider detail","code":null}}`, "provider detail", http.StatusUnauthorized},
		{"nested-number-code", `{"error":{"message":"nested detail","code":123},"message":"legacy detail"}`, "nested detail", http.StatusBadRequest},
		{"legacy-message", `{"message":"legacy detail","code":123}`, "legacy detail", http.StatusBadRequest},
		{"unknown-json", `{"private":"body-private"}`, "", http.StatusBadGateway},
		{"malformed-json", `{"private":"body-private"`, "", http.StatusBadGateway},
		{"empty-body", "", "", http.StatusServiceUnavailable},
		{"blank-message", `{"error":{"message":"  "}}`, "", http.StatusBadGateway},
		{"invalid-error-shape", `{"error":"body-private"}`, "", http.StatusBadGateway},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.status)
				io.WriteString(w, test.body)
			}))
			defer server.Close()
			client := NewClient("key", server.URL, "model", 5)
			defer client.Close()
			result, err := client.CreateChatCompletion(context.Background(), []Message{{Role: "user", Content: "fixture"}}, nil)
			if result != nil || err == nil || strings.TrimSpace(err.Error()) == "" {
				t.Fatalf("failed completion returned no usable error: %+v %v", result, err)
			}
			if test.message != "" {
				if err.Error() != test.message {
					t.Fatalf("provider message lost: %v", err)
				}
			} else if !strings.Contains(err.Error(), http.StatusText(test.status)) && !strings.Contains(err.Error(), fmt.Sprint(test.status)) {
				t.Fatalf("fallback lost HTTP status: %v", err)
			}
			if strings.Contains(err.Error(), "body-private") {
				t.Fatal("error retained the complete provider body")
			}
		})
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = previousStdout
	printed, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(printed) != 0 {
		t.Fatal("client printed provider failures outside the safe diagnostic boundary")
	}
}

func TestClientsKeepKeyModelAndPrompt(t *testing.T) {
	type received struct {
		auth string
		body ChatCompletionRequest
	}
	requests := make(chan received, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body ChatCompletionRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests <- received{r.Header.Get("Authorization"), body}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"name\":\"movie\",\"year\":2024}"}}]}`))
	}))
	defer server.Close()
	saved := NewClient("saved", server.URL, "saved-model", 60)
	defer saved.Close()
	draft := NewClient("draft", server.URL, "draft-model", 5)
	defer draft.Close()
	for _, operation := range []struct {
		client     *Client
		key, model string
	}{{saved, "saved", "saved-model"}, {draft, "draft", "draft-model"}, {saved, "saved", "saved-model"}} {
		info, err := operation.client.TakeMoiveName(context.Background(), "movie.2024.mkv", "keep the original title")
		if err != nil || info.Name != "movie" || info.Year != 2024 {
			t.Fatalf("recognition: %+v %v", info, err)
		}
		got := <-requests
		if got.auth != "Bearer "+operation.key || got.body.Model != operation.model || len(got.body.Messages) != 1 || !strings.Contains(got.body.Messages[0].Content, "keep the original title") || !strings.Contains(got.body.Messages[0].Content, "movie.2024.mkv") {
			t.Fatalf("captured config/prompt: %+v", got)
		}
	}
}

func TestClientTimeoutAndCancellationReachHTTPRequest(t *testing.T) {
	started := make(chan struct{}, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		started <- struct{}{}
		<-r.Context().Done()
	}))
	defer server.Close()
	client := NewClient("key", server.URL, "model", 1)
	defer client.Close()
	result := make(chan error, 1)
	go func() { _, err := client.TakeMoiveName(context.Background(), "movie", "prompt"); result <- err }()
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("configured timeout: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("configured client timeout was replaced by request defaults")
	}
	ctx, cancel := context.WithCancel(context.Background())
	for len(started) > 0 {
		<-started
	}
	go func() { _, err := client.TakeMoiveName(ctx, "movie", "prompt"); result <- err }()
	<-started
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("request cancellation: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation kept retrying")
	}
}

func TestEmptyChoicesReturnsError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer server.Close()
	client := NewClient("key", server.URL, "model", 5)
	defer client.Close()
	if _, err := client.TakeMoiveName(context.Background(), "movie", "prompt"); err == nil {
		t.Fatal("empty choices succeeded")
	}
}

func TestOpenAIRetryOn429WithRetryAfterAnd5xxAndNoStdoutLeak(t *testing.T) {
	const secretKey = "sk-openai-secret-token"
	var logs bytes.Buffer
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logs, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previousStdout := os.Stdout
	os.Stdout = writer
	t.Cleanup(func() {
		os.Stdout = previousStdout
		writer.Close()
		reader.Close()
	})

	t.Run("429-respects-retry-after", func(t *testing.T) {
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if attempts.Add(1) == 1 {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limited private-raw-body"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
		}))
		defer server.Close()

		client := NewClient(secretKey, server.URL, "model", 5)
		defer client.Close()

		start := time.Now()
		resp, err := client.CreateChatCompletion(context.Background(), []Message{{Role: "user", Content: "hi"}}, &RequestConfig{
			Timeout:    5 * time.Second,
			MaxRetries: 1,
			RetryDelay: 10 * time.Millisecond,
		})
		elapsed := time.Since(start)
		if err != nil || len(resp.Choices) != 1 || resp.Choices[0].Message.Content != "ok" {
			t.Fatalf("expected 429 retry to succeed, got resp=%+v err=%v", resp, err)
		}
		if attempts.Load() != 2 {
			t.Fatalf("expected 2 attempts, got %d", attempts.Load())
		}
		if elapsed < 900*time.Millisecond {
			t.Fatalf("expected Retry-After delay (~1s), elapsed=%v", elapsed)
		}
	})

	t.Run("5xx-retries-and-logs-sanitized", func(t *testing.T) {
		logs.Reset()
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if attempts.Add(1) <= 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"raw-secret-provider-body ` + secretKey + `"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"recovered"}}]}`))
		}))
		defer server.Close()

		client := NewClient(secretKey, server.URL, "model", 5)
		defer client.Close()

		resp, err := client.CreateChatCompletion(context.Background(), []Message{{Role: "user", Content: "hi"}}, &RequestConfig{
			Timeout:    5 * time.Second,
			MaxRetries: 2,
			RetryDelay: 10 * time.Millisecond,
		})
		if err != nil || len(resp.Choices) != 1 || resp.Choices[0].Message.Content != "recovered" {
			t.Fatalf("expected 5xx retry to succeed, got resp=%+v err=%v", resp, err)
		}
		if attempts.Load() != 3 {
			t.Fatalf("expected 3 attempts, got %d", attempts.Load())
		}
		logged := logs.String()
		if !strings.Contains(logged, "[WARN]") {
			t.Fatalf("expected sanitized retry warning in AppLogger, got: %s", logged)
		}
		if strings.Contains(logged, secretKey) || strings.Contains(logged, "raw-secret-provider-body") {
			t.Fatalf("logs leaked secret or raw body: %s", logged)
		}
	})

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = previousStdout
	printed, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(printed) != 0 {
		t.Fatalf("expected 0 stdout bytes, got %q", string(printed))
	}
}

func TestOpenAINoRetryOn4xxClientErrors(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		t.Run(fmt.Sprintf("status-%d", status), func(t *testing.T) {
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":{"message":"client error"}}`))
			}))
			defer server.Close()

			client := NewClient("key", server.URL, "model", 5)
			defer client.Close()

			_, err := client.CreateChatCompletion(context.Background(), []Message{{Role: "user", Content: "hi"}}, &RequestConfig{
				Timeout:    5 * time.Second,
				MaxRetries: 3,
				RetryDelay: 10 * time.Millisecond,
			})
			if err == nil {
				t.Fatal("expected error for 4xx status")
			}
			if attempts.Load() != 1 {
				t.Fatalf("expected no retry for HTTP %d, got %d attempts", status, attempts.Load())
			}
		})
	}
}

func TestOpenAIProxyAndConcurrentRaceSafety(t *testing.T) {
	if _, err := NewClientWithProxy("key", "", "model", 5, "://invalid-proxy"); err == nil {
		t.Fatal("expected invalid proxy URL to fail")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"name\":\"Test\",\"year\":2025}"}}]}`))
	}))
	defer server.Close()

	client, err := NewClientWithProxy("key", server.URL, "model", 5, "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info, err := client.TakeMoiveName(context.Background(), "Test.2025.mkv", "prompt")
			if err != nil {
				errs <- err
				return
			}
			if info.Name != "Test" || info.Year != 2025 {
				errs <- fmt.Errorf("unexpected info: %+v", info)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestSetMaxRetriesZeroStopsRetryOn429And502(t *testing.T) {
	var nilClient *Client
	nilClient.SetMaxRetries(0)

	for _, tc := range []struct {
		name       string
		status     int
		retryAfter string
		body       string
		retries    int
		useMovie   bool
	}{
		{
			name:       "429-single-attempt-chat-completion",
			status:     http.StatusTooManyRequests,
			retryAfter: "1",
			body:       `{"error":{"message":"rate limited"}}`,
			retries:    0,
		},
		{
			name:     "502-single-attempt-take-movie-name",
			status:   http.StatusBadGateway,
			body:     `{"error":{"message":"bad gateway"}}`,
			retries:  0,
			useMovie: true,
		},
		{
			name:     "502-negative-retries-clamped-to-zero",
			status:   http.StatusBadGateway,
			body:     `{"error":{"message":"bad gateway"}}`,
			retries:  -3,
			useMovie: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			client := NewClient("key", server.URL, "model", 5)
			defer client.Close()
			client.SetMaxRetries(tc.retries)

			start := time.Now()
			var err error
			if tc.useMovie {
				_, err = client.TakeMoiveName(context.Background(), "movie.2024.mkv", "prompt")
			} else {
				_, err = client.CreateChatCompletion(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil)
			}
			elapsed := time.Since(start)
			if err == nil {
				t.Fatalf("expected error for HTTP %d", tc.status)
			}
			if attempts.Load() != 1 {
				t.Fatalf("expected 1 attempt with SetMaxRetries(%d), got %d", tc.retries, attempts.Load())
			}
			if elapsed >= 500*time.Millisecond {
				t.Fatalf("expected fail-fast without retry backoff, elapsed=%v", elapsed)
			}
		})
	}

	t.Run("concurrent-SetMaxRetries-race-safety", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"name\":\"Test\",\"year\":2025}"}}]}`))
		}))
		defer server.Close()

		client := NewClient("key", server.URL, "model", 5)
		defer client.Close()

		var wg sync.WaitGroup
		errs := make(chan error, 16)
		for i := range 16 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				client.SetMaxRetries(idx%2 - 1)
				if _, err := client.TakeMoiveName(context.Background(), "Test.2025.mkv", "prompt"); err != nil {
					errs <- err
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
	})
}

func TestOpenAI429InsufficientQuotaDoesNotRetry(t *testing.T) {
	for _, tc := range []struct {
		name            string
		body            string
		expectAttempts  int32
		expectErrSubstr string
	}{
		{
			name:            "error-code-insufficient-quota",
			body:            `{"error":{"message":"You exceeded your current quota","code":"insufficient_quota"}}`,
			expectAttempts:  1,
			expectErrSubstr: "You exceeded your current quota",
		},
		{
			name:            "error-type-insufficient-quota-with-numeric-code",
			body:            `{"error":{"message":"Quota exhausted","code":429,"type":"insufficient_quota"}}`,
			expectAttempts:  1,
			expectErrSubstr: "Quota exhausted",
		},
		{
			name:            "transient-429-still-retries",
			body:            `{"error":{"message":"Too many requests","code":"rate_limit_exceeded"}}`,
			expectAttempts:  2,
			expectErrSubstr: "Too many requests",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				if tc.expectAttempts == 1 {
					w.Header().Set("Retry-After", "1")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			client := NewClient("key", server.URL, "model", 5)
			defer client.Close()

			start := time.Now()
			_, err := client.CreateChatCompletion(context.Background(), []Message{{Role: "user", Content: "hi"}}, &RequestConfig{
				Timeout:    5 * time.Second,
				MaxRetries: 1,
				RetryDelay: 10 * time.Millisecond,
			})
			elapsed := time.Since(start)
			if err == nil || !strings.Contains(err.Error(), tc.expectErrSubstr) {
				t.Fatalf("expected error containing %q, got %v", tc.expectErrSubstr, err)
			}
			if attempts.Load() != tc.expectAttempts {
				t.Fatalf("expected %d attempts, got %d", tc.expectAttempts, attempts.Load())
			}
			if tc.expectAttempts == 1 && elapsed >= 500*time.Millisecond {
				t.Fatalf("insufficient_quota slept on Retry-After instead of short-circuiting, elapsed=%v", elapsed)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestOpenAIRetryAfterCappedAt60Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		client := NewClient("key", "https://openai.invalid", "model", 5)
		defer client.Close()
		client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if attempts.Add(1) == 1 {
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": {"86400"}, "Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited"}}`)),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"ok"}}]}`)),
				Request:    r,
			}, nil
		}))

		start := time.Now()
		resp, err := client.CreateChatCompletion(t.Context(), []Message{{Role: "user", Content: "hi"}}, &RequestConfig{
			Timeout:    5 * time.Second,
			MaxRetries: 1,
			RetryDelay: 10 * time.Millisecond,
		})
		elapsed := time.Since(start)
		if err != nil || len(resp.Choices) != 1 || resp.Choices[0].Message.Content != "ok" {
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
