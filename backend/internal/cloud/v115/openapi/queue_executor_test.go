package v115open

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"

	"golang.org/x/time/rate"
)

func TestQueueExecutorStopDrainsBufferedRequests(t *testing.T) {
	ensureOpenAPITestLoggers()

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var first sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first.Do(func() {
			close(firstStarted)
			<-releaseFirst
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":true,"code":0,"data":{}}`))
	}))
	t.Cleanup(server.Close)

	executor := NewQueueExecutor(100, 6000, 60000)
	executor.workerCount = 1
	executor.Start()
	t.Cleanup(executor.Stop)

	client, err := cloudkit.NewClient(cloudkit.DefaultClientConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	const requestCount = 50
	responseChans := make([]chan *RequestResponse, 0, requestCount)
	for range requestCount {
		req := newOpenAPIRequest(http.MethodGet)
		respChan := make(chan *RequestResponse, 1)
		responseChans = append(responseChans, respChan)
		executor.EnqueueRequest(&QueuedRequest{
			URL:             server.URL,
			Method:          http.MethodGet,
			Client:          client,
			Request:         req,
			BypassRateLimit: true,
			ResponseChan:    respChan,
			CreatedAt:       time.Now(),
			Ctx:             context.Background(),
		})
	}

	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("第一个请求未开始处理")
	}

	stopDone := make(chan struct{})
	go func() {
		executor.Stop()
		close(stopDone)
	}()

	close(releaseFirst)

	select {
	case <-stopDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Stop() 未等待队列请求处理完成")
	}

	for i, respChan := range responseChans {
		select {
		case resp := <-respChan:
			if resp == nil {
				t.Fatalf("请求 %d 响应为空", i)
			}
			if resp.Error != nil {
				t.Fatalf("请求 %d 返回错误: %v", i, resp.Error)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatalf("请求 %d 未收到响应，Stop() 丢弃了已入队请求", i)
		}
	}
}

func TestQueueExecutorStopRejectsNewRequestsWhileQueueSendBlocked(t *testing.T) {
	ensureOpenAPITestLoggers()

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var first sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first.Do(func() {
			close(firstStarted)
			<-releaseFirst
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":true,"code":0,"data":{}}`))
	}))
	t.Cleanup(server.Close)

	executor := NewQueueExecutor(100, 6000, 60000)
	executor.workerCount = 1
	executor.Start()
	t.Cleanup(executor.Stop)

	client, err := cloudkit.NewClient(cloudkit.DefaultClientConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	enqueue := func() chan *RequestResponse {
		req := newOpenAPIRequest(http.MethodGet)
		respChan := make(chan *RequestResponse, 1)
		executor.EnqueueRequest(&QueuedRequest{
			URL:             server.URL,
			Method:          http.MethodGet,
			Client:          client,
			Request:         req,
			BypassRateLimit: true,
			ResponseChan:    respChan,
			CreatedAt:       time.Now(),
			Ctx:             context.Background(),
		})
		return respChan
	}

	enqueue()
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("第一个请求未开始处理")
	}

	for range 100 {
		enqueue()
	}

	blockedEnqueueDone := make(chan struct{})
	go func() {
		enqueue()
		close(blockedEnqueueDone)
	}()

	select {
	case <-blockedEnqueueDone:
		t.Fatal("额外入队请求未被满队列阻塞")
	case <-time.After(100 * time.Millisecond):
	}

	stopDone := make(chan struct{})
	go func() {
		executor.Stop()
		close(stopDone)
	}()

	stoppedStateVisible := make(chan struct{})
	go func() {
		for {
			executor.RLock()
			stopped := !executor.running && executor.requestQueue == nil
			executor.RUnlock()
			if stopped {
				close(stoppedStateVisible)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	select {
	case <-stoppedStateVisible:
	case <-time.After(500 * time.Millisecond):
		close(releaseFirst)
		<-stopDone
		t.Fatal("Stop() 未能在排空旧队列前切换执行器状态")
	}

	rejectedRespChan := make(chan *RequestResponse, 1)
	enqueueReturned := make(chan struct{})
	go func() {
		req := newOpenAPIRequest(http.MethodGet)
		executor.EnqueueRequest(&QueuedRequest{
			URL:             server.URL,
			Method:          http.MethodGet,
			Client:          client,
			Request:         req,
			BypassRateLimit: true,
			ResponseChan:    rejectedRespChan,
			CreatedAt:       time.Now(),
			Ctx:             context.Background(),
		})
		close(enqueueReturned)
	}()

	select {
	case <-enqueueReturned:
	case <-time.After(500 * time.Millisecond):
		close(releaseFirst)
		<-stopDone
		t.Fatal("Stop() 排空旧队列时，新入队请求被执行器锁阻塞")
	}

	select {
	case resp := <-rejectedRespChan:
		if resp == nil || resp.Error == nil {
			close(releaseFirst)
			<-stopDone
			t.Fatalf("新入队请求应返回未启动错误，实际响应: %#v", resp)
		}
	case <-time.After(500 * time.Millisecond):
		close(releaseFirst)
		<-stopDone
		t.Fatal("新入队请求未收到未启动错误")
	}

	close(releaseFirst)

	select {
	case <-stopDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Stop() 未在释放阻塞请求后完成")
	}
}

func TestQueueExecutorFullQueueCanCancelEnqueue(t *testing.T) {
	ensureOpenAPITestLoggers()
	executor := NewQueueExecutor(100, 6000, 60000)
	// 不启动 worker，使有限缓冲稳定处于满载，单独验证入队等待的取消边界。
	executor.running = true
	executor.requestQueue = make(chan *QueuedRequest, 1)
	executor.requestQueue <- &QueuedRequest{}
	t.Cleanup(executor.Stop)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	response := make(chan *RequestResponse, 1)
	done := make(chan struct{})
	go func() {
		executor.EnqueueRequest(&QueuedRequest{Ctx: ctx, ResponseChan: response})
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("满队列入队没有响应取消")
	}
	if result := <-response; result == nil || !errors.Is(result.Error, context.Canceled) {
		t.Fatalf("入队取消返回错误不正确：%#v", result)
	}
	if len(executor.requestQueue) != 1 {
		t.Fatal("取消请求仍进入了队列")
	}
}

func TestPlaybackQueueReportsWaitAndHTTPDuration(t *testing.T) {
	ensureOpenAPITestLoggers()
	var logs bytes.Buffer
	originalOutput, originalLevel := helpers.V115Log.Writer(), helpers.ConfiguredLogLevel()
	helpers.V115Log.SetOutput(&logs)
	helpers.SetGlobalLogLevel(helpers.LogLevelDebug)
	t.Cleanup(func() {
		helpers.V115Log.SetOutput(originalOutput)
		helpers.SetGlobalLogLevel(originalLevel)
	})
	synctest.Test(t, func(t *testing.T) {
		executor := NewQueueExecutor(1, 60, 6000)
		if !executor.qpsLimiter.Allow() {
			t.Fatal("无法耗尽初始 QPS 配额")
		}
		client := NewPlaybackClient(7, "app", "token", "refresh")
		setPlaybackTestTransport(t, client, playbackTransportFunc(func(req *http.Request) (*http.Response, error) {
			time.Sleep(20 * time.Millisecond)
			return playbackTestResponse(req, 200, `{"state":true,"data":[]}`), nil
		}))
		ctx := WithPlaybackOperation(t.Context(), "qms-timing")
		response := make(chan *RequestResponse, 1)
		executor.handleRequest(&QueuedRequest{
			URL:          OPEN_BASE_URL + "/open/ufile/files?token=must-not-log",
			Method:       http.MethodGet,
			Client:       client.client,
			Request:      newOpenAPIRequest(http.MethodGet).setContext(ctx),
			Playback:     true,
			AccountID:    7,
			ResponseChan: response,
			CreatedAt:    time.Now(),
			Ctx:          ctx,
		})
		if result := <-response; result.Error != nil {
			t.Fatal(result.Error)
		}
	})
	for _, field := range []string{"queue_wait_ms=1000", "http_ms=20", "account_id=7", `operation="qms-timing"`, "phase=/open/ufile/files", "outcome=ok"} {
		if !strings.Contains(logs.String(), field) {
			t.Errorf("播放排队与 HTTP 分段日志缺少 %s：%s", field, logs.String())
		}
	}
	if strings.Contains(logs.String(), "must-not-log") {
		t.Fatal("播放日志包含请求查询参数")
	}
}

func TestPlaybackQueueCanCancelEachRateLimitWait(t *testing.T) {
	ensureOpenAPITestLoggers()
	for _, limiterName := range []string{"QPS", "QPM", "QPH"} {
		t.Run(limiterName, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				executor := NewQueueExecutor(1, 1, 1)
				limiter := executor.qpsLimiter
				switch limiterName {
				case "QPM":
					limiter = executor.qpmLimiter
				case "QPH":
					limiter = executor.qphLimiter
				}
				if !limiter.Allow() {
					t.Fatal("无法耗尽初始配额")
				}
				client := NewPlaybackClient(1, "app", "token", "refresh")
				transport := newCaptureOpenAPITransport(`{"state":true,"data":[]}`)
				setPlaybackTestTransport(t, client, transport)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				response := make(chan *RequestResponse, 1)
				go executor.handleRequest(&QueuedRequest{
					URL:          OPEN_BASE_URL + "/open/ufile/copy",
					Method:       http.MethodPost,
					Client:       client.client,
					Request:      newOpenAPIRequest(http.MethodPost).setContext(ctx),
					Playback:     true,
					ResponseChan: response,
					CreatedAt:    time.Now(),
					Ctx:          ctx,
				})
				synctest.Wait()
				cancel()
				synctest.Wait()
				result := <-response
				if !errors.Is(result.Error, context.Canceled) || len(transport.requests) != 0 {
					t.Fatalf("配额等待取消后仍请求 HTTP 或丢失取消原因：%v", result.Error)
				}
				if _, open := <-response; open {
					t.Fatal("取消返回后响应通道未关闭")
				}
			})
		})
	}
}

func TestQueueExecutorUnsentRepliesPreserveCause(t *testing.T) {
	ensureOpenAPITestLoggers()
	for _, playback := range []bool{false, true} {
		t.Run(fmt.Sprint(playback), func(t *testing.T) {
			cause := errors.New("queue wait failed")
			response := make(chan *RequestResponse, 1)
			request := &QueuedRequest{Ctx: t.Context(), Playback: playback, ResponseChan: response}
			replyRequestError(request, cause)
			result := <-response
			if !errors.Is(result.Error, cause) || errors.Is(result.Error, ErrPlaybackRequestNotSent) != playback ||
				(!playback && result.Error != cause) || result.IsThrottled {
				t.Errorf("发送前回复未保留原因或改变了普通请求：%v", result.Error)
			}

			executor := NewQueueExecutor(1, 1, 1)
			request.ResponseChan = make(chan *RequestResponse, 1)
			executor.EnqueueRequest(request)
			result = <-request.ResponseChan
			if result.Error == nil || errors.Is(result.Error, ErrPlaybackRequestNotSent) != playback ||
				!strings.Contains(result.Error.Error(), "队列执行器未启动") || result.IsThrottled {
				t.Errorf("未启动队列的错误分类不符：%v", result.Error)
			}
		})
	}
}

func TestQueueExecutorNonPlaybackReadFailurePreservesAuthorizationStatus(t *testing.T) {
	ensureOpenAPITestLoggers()
	for _, status := range []int{401, 429} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			logs, global := captureOpenAPIRequestLogs(t)
			const token = "partial-response-access-sentinel"
			const partialBody = "provider-partial-result " + token
			client := NewPlaybackClient(1, "app", "token", "refresh")
			setPlaybackTestTransport(t, client, playbackTransportFunc(func(req *http.Request) (*http.Response, error) {
				response := playbackTestResponse(req, status, "")
				response.Body = io.NopCloser(io.MultiReader(strings.NewReader(partialBody), iotest.ErrReader(io.ErrUnexpectedEOF)))
				return response, nil
			}))
			executor := NewQueueExecutor(1, 1, 1)
			_, _, raw, err := executor.executeRequest(&QueuedRequest{
				URL:        OPEN_BASE_URL + "/open/ufile/copy",
				Method:     http.MethodPost,
				Client:     client.client,
				Ctx:        t.Context(),
				logSecrets: []string{token},
				Request:    newOpenAPIRequest(http.MethodPost).setContext(t.Context()),
			})
			global.Stop()
			if status == http.StatusUnauthorized {
				if apiErr, ok := errors.AsType[*OpenAPIError](err); !ok || apiErr.HTTPStatus != status {
					t.Errorf("明确授权失败被读取错误掩盖：%v", err)
				}
				if strings.Contains(logs.String(), "provider-partial-result") || !strings.Contains(logs.String(), "未读取") {
					t.Errorf("401 提前返回的未读取契约被改变: %s", logs.String())
				}
			} else if err != io.ErrUnexpectedEOF {
				t.Errorf("普通请求的读取错误被改变：%v", err)
			} else if !strings.Contains(logs.String(), "provider-partial-result") || !strings.Contains(logs.String(), "部分") {
				t.Errorf("读取失败没有可用部分正文: %s", logs.String())
			}
			if raw != nil || strings.Contains(logs.String(), token) {
				t.Errorf("部分正文日志改变了返回字节或泄露凭据: raw=%q logs=%s", raw, logs.String())
			}
		})
	}
}

func TestQueueExecutorRejectsHTTPFailureDespiteSuccessBody(t *testing.T) {
	ensureOpenAPITestLoggers()
	for _, tc := range []struct{ name, body string }{
		{name: "success body", body: `{"state":true,"code":0}`},
		{name: "not found body", body: `{"state":false,"code":430004}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(500)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			c, err := cloudkit.NewClient(cloudkit.DefaultClientConfig())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			request := newOpenAPIRequest(http.MethodPost).setContext(t.Context())
			_, _, _, err = (&QueueExecutor{}).executeRequest(&QueuedRequest{URL: server.URL, Client: c, Request: request})
			apiErr, ok := errors.AsType[*OpenAPIError](err)
			if !ok || apiErr.HTTPStatus != 500 || IsAlreadyDeleted(err) {
				t.Fatalf("HTTP failure misclassified: %v", err)
			}
		})
	}
}

func TestBypassRateLimitDoesNotStarveBehindBlockedNormalWorkers(t *testing.T) {
	ensureOpenAPITestLoggers()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"state":true,"code":0,"data":{}}`)
	}))
	t.Cleanup(server.Close)

	executor := NewQueueExecutor(100, 1, 6000)
	executor.workerCount = 2
	// 耗尽唯一配额，使普通 worker 阻塞在 qpmLimiter.Wait 上。
	if !executor.qpmLimiter.Allow() {
		t.Fatal("无法耗尽测试 QPM 配额")
	}
	executor.Start()
	t.Cleanup(executor.Stop)

	blockedCtx, cancelBlocked := context.WithCancel(t.Context())
	defer cancelBlocked()

	ckClient, err := cloudkit.NewClient(cloudkit.DefaultClientConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ckClient.Close() })

	// 占满全部普通 worker（以及额外排队项）
	for range 4 {
		req := newOpenAPIRequest(http.MethodGet).setContext(blockedCtx)
		respChan := make(chan *RequestResponse, 1)
		executor.EnqueueRequest(&QueuedRequest{
			URL:          server.URL,
			Method:       http.MethodGet,
			Client:       ckClient,
			Request:      req,
			ResponseChan: respChan,
			CreatedAt:    time.Now(),
			Ctx:          blockedCtx,
		})
	}
	// 让普通 worker 先领取任务并进入限速等待
	time.Sleep(30 * time.Millisecond)

	// 播放 / BypassRateLimit 请求必须走独立快速通道，在普通 worker 全被阻塞时仍立即成功。
	playbackCtx, cancelPlayback := context.WithTimeout(t.Context(), time.Second)
	defer cancelPlayback()
	pbReq := newOpenAPIRequest(http.MethodGet).setContext(playbackCtx)
	pbRespChan := make(chan *RequestResponse, 1)
	executor.EnqueueRequest(&QueuedRequest{
		URL:             server.URL,
		Method:          http.MethodGet,
		Client:          ckClient,
		Request:         pbReq,
		BypassRateLimit: true,
		Playback:        true,
		ResponseChan:    pbRespChan,
		CreatedAt:       time.Now(),
		Ctx:             playbackCtx,
	})

	select {
	case resp := <-pbRespChan:
		if resp == nil || resp.Error != nil {
			t.Fatalf("BypassRateLimit 请求被普通队列阻塞或失败：%#v", resp)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("BypassRateLimit 请求在普通 worker 阻塞时发生饿死")
	}
}

func TestQueueExecutorBoundedBurstsAndAtomicReserveNoTokenWaste(t *testing.T) {
	ensureOpenAPITestLoggers()

	executor := NewQueueExecutor(3, 180, 10800)
	if got := executor.qpsLimiter.Burst(); got != 3 {
		t.Fatalf("QPS burst = %d，期望 3", got)
	}
	if got := executor.qpmLimiter.Burst(); got != 15 {
		t.Fatalf("QPM burst = %d，期望 15 (min(180, 3*5))", got)
	}
	if got := executor.qphLimiter.Burst(); got != 45 {
		t.Fatalf("QPH burst = %d，期望 45 (min(10800, 3*15))", got)
	}

	executor.SetRateLimitConfig(10, 20, 50)
	if got := executor.qpsLimiter.Burst(); got != 10 {
		t.Fatalf("更新后 QPS burst = %d，期望 10", got)
	}
	if got := executor.qpmLimiter.Burst(); got != 20 {
		t.Fatalf("更新后 QPM burst = %d，期望 20 (min(20, 10*5))", got)
	}
	if got := executor.qphLimiter.Burst(); got != 50 {
		t.Fatalf("更新后 QPH burst = %d，期望 50 (min(50, 10*15))", got)
	}

	// QPS/QPM 各有 1 个可用令牌，QPH 已被耗尽且需等待 1 小时；
	// 在超时或取消返回 QPH 错误时，必须撤销 QPS/QPM 预留，不能白白消耗前序令牌桶。
	t.Run("deadline_exceeded_preserves_earlier_tokens", func(t *testing.T) {
		q := NewQueueExecutor(1, 1, 1)
		q.qpsLimiter = rate.NewLimiter(rate.Every(time.Hour), 1)
		q.qpmLimiter = rate.NewLimiter(rate.Every(time.Hour), 1)
		q.qphLimiter = rate.NewLimiter(rate.Every(time.Hour), 1)
		if !q.qphLimiter.Allow() {
			t.Fatal("无法耗尽 QPH 令牌")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		err := q.waitRateLimiters(ctx)
		if err == nil || !strings.Contains(err.Error(), "QPH 限制错误") {
			t.Fatalf("期望返回 QPH 限制错误，实际为 %v", err)
		}
		if !q.qpsLimiter.Allow() {
			t.Fatal("QPH 失败后前序 QPS 令牌被错误消耗")
		}
		if !q.qpmLimiter.Allow() {
			t.Fatal("QPH 失败后前序 QPM 令牌被错误消耗")
		}
	})

	t.Run("cancel_during_wait_preserves_earlier_tokens", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			q := NewQueueExecutor(1, 1, 1)
			q.qpsLimiter = rate.NewLimiter(rate.Every(time.Hour), 1)
			q.qpmLimiter = rate.NewLimiter(rate.Every(time.Hour), 1)
			q.qphLimiter = rate.NewLimiter(rate.Every(time.Hour), 1)
			if !q.qphLimiter.Allow() {
				t.Fatal("无法耗尽 QPH 令牌")
			}
			ctx, cancel := context.WithCancel(t.Context())
			errCh := make(chan error, 1)
			go func() {
				errCh <- q.waitRateLimiters(ctx)
			}()
			synctest.Wait()
			cancel()
			synctest.Wait()
			err := <-errCh
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("期望 context.Canceled，实际为 %v", err)
			}
			if !q.qpsLimiter.Allow() {
				t.Fatal("等待 QPH 被取消后前序 QPS 令牌被错误消耗")
			}
			if !q.qpmLimiter.Allow() {
				t.Fatal("等待 QPH 被取消后前序 QPM 令牌被错误消耗")
			}
		})
	})
}

func TestNonPlaybackRateLimitSignalsAndRetryAfter(t *testing.T) {
	ensureOpenAPITestLoggers()

	cases := []struct {
		name           string
		status         int
		retryAfterHdr  string
		body           string
		wantCode       int
		wantHTTPStatus int
		wantRetryAfter time.Duration
	}{
		{
			name:           "HTTP 429 JSON with Retry-After seconds",
			status:         http.StatusTooManyRequests,
			retryAfterHdr:  "180",
			body:           `{"state":false,"code":0,"message":"too many"}`,
			wantHTTPStatus: http.StatusTooManyRequests,
			wantRetryAfter: 180 * time.Second,
		},
		{
			name:           "HTTP 429 plain text with Retry-After seconds",
			status:         http.StatusTooManyRequests,
			retryAfterHdr:  "95",
			body:           "Too Many Requests",
			wantHTTPStatus: http.StatusTooManyRequests,
			wantRetryAfter: 95 * time.Second,
		},
		{
			name:           "code 770004 REQUEST_MAX_LIMIT_CODE",
			status:         http.StatusOK,
			retryAfterHdr:  "150",
			body:           `{"state":false,"code":770004,"message":"访问频率过高"}`,
			wantCode:       REQUEST_MAX_LIMIT_CODE,
			wantRetryAfter: 150 * time.Second,
		},
		{
			name:     "errno 770004 REQUEST_MAX_LIMIT_CODE",
			status:   http.StatusOK,
			body:     `{"state":false,"errno":770004,"error":"访问频率过高"}`,
			wantCode: REQUEST_MAX_LIMIT_CODE,
		},
		{
			name:     "code 406 REQUEST_RATE_LIMIT_CODE",
			status:   http.StatusOK,
			body:     `{"state":false,"code":406,"message":"已达到当前访问上限"}`,
			wantCode: REQUEST_RATE_LIMIT_CODE,
		},
		{
			name:     "errno 406 REQUEST_RATE_LIMIT_CODE",
			status:   http.StatusOK,
			body:     `{"state":false,"errno":406,"error":"quota exceeded"}`,
			wantCode: REQUEST_RATE_LIMIT_CODE,
		},
		{
			name:     "code 40140117 REFRESH_TOO_FREQUENT",
			status:   http.StatusOK,
			body:     `{"state":false,"code":40140117,"message":"刷新太频繁"}`,
			wantCode: REFRESH_TOO_FREQUENT,
		},
		{
			name:     "code 590075",
			status:   http.StatusOK,
			body:     `{"state":false,"code":590075,"message":"操作过于频繁"}`,
			wantCode: 590075,
		},
		{
			name:     "errno 590075",
			status:   http.StatusOK,
			body:     `{"state":false,"errno":590075,"error":"操作过于频繁"}`,
			wantCode: 590075,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			executor := NewQueueExecutor(100, 6000, 360000)
			client := NewClient(31, "app", "token", "refresh")
			t.Cleanup(func() { _ = client.client.Close() })
			client.SetTransport(playbackTransportFunc(func(req *http.Request) (*http.Response, error) {
				resp := playbackTestResponse(req, tc.status, tc.body)
				if tc.retryAfterHdr != "" {
					resp.Header.Set("Retry-After", tc.retryAfterHdr)
				}
				return resp, nil
			}))

			respChan := make(chan *RequestResponse, 1)
			executor.handleRequest(&QueuedRequest{
				AccountID:       31,
				URL:             OPEN_BASE_URL + "/open/ufile/files",
				Method:          http.MethodGet,
				Client:          client.client,
				Request:         newOpenAPIRequest(http.MethodGet).setAuthToken("token"),
				BypassRateLimit: true,
				ResponseChan:    respChan,
				CreatedAt:       time.Now(),
				Ctx:             t.Context(),
			})

			result := <-respChan
			if result == nil || !result.IsThrottled {
				t.Fatalf("限流响应未标记 IsThrottled=true：%+v", result)
			}
			apiErr, ok := errors.AsType[*OpenAPIError](result.Error)
			if !ok {
				t.Fatalf("非播放限流必须返回 *OpenAPIError，实际为 %T (%v)", result.Error, result.Error)
			}
			if !IsRateLimited(result.Error) {
				t.Fatalf("IsRateLimited(err) = false，err=%+v", apiErr)
			}
			if apiErr.Code != tc.wantCode || apiErr.HTTPStatus != tc.wantHTTPStatus {
				t.Fatalf("OpenAPIError = {Code:%d HTTPStatus:%d}，期望 {Code:%d HTTPStatus:%d}",
					apiErr.Code, apiErr.HTTPStatus, tc.wantCode, tc.wantHTTPStatus)
			}
			if tc.wantRetryAfter > 0 && apiErr.RetryAfter != tc.wantRetryAfter {
				t.Fatalf("RetryAfter = %v，期望 %v", apiErr.RetryAfter, tc.wantRetryAfter)
			}
			if !executor.throttleManager.IsThrottledForAccount(31) {
				t.Fatal("账号 31 未进入冷却状态")
			}
			if executor.throttleManager.IsThrottledForAccount(32) {
				t.Fatal("账号 31 限流污染了账号 32")
			}
			if tc.wantRetryAfter > time.Minute {
				st := executor.GetThrottleStatusForAccount(31)
				if st.WaitTime != tc.wantRetryAfter {
					t.Fatalf("冷却时长 = %v，期望遵循更长的 Retry-After %v", st.WaitTime, tc.wantRetryAfter)
				}
			}
		})
	}
}

func TestThrottleManagerPerAccountIsolationAndExponentialBackoff(t *testing.T) {
	ensureOpenAPITestLoggers()

	synctest.Test(t, func(t *testing.T) {
		executor := NewQueueExecutor(100, 6000, 360000)

		var acct1Code atomic.Int32
		acct1Code.Store(REQUEST_MAX_LIMIT_CODE)
		var acct1RetryAfter atomic.Value
		acct1RetryAfter.Store("")

		client1 := NewClient(101, "app", "token-1", "refresh-1")
		t.Cleanup(func() { _ = client1.client.Close() })
		client1.SetTransport(playbackTransportFunc(func(req *http.Request) (*http.Response, error) {
			code := acct1Code.Load()
			if code == 0 {
				return playbackTestResponse(req, http.StatusOK, `{"state":true,"code":0,"data":{}}`), nil
			}
			resp := playbackTestResponse(req, http.StatusOK, fmt.Sprintf(`{"state":false,"code":%d,"message":"limit"}`, code))
			if hdr, _ := acct1RetryAfter.Load().(string); hdr != "" {
				resp.Header.Set("Retry-After", hdr)
			}
			return resp, nil
		}))

		client2 := NewClient(202, "app", "token-2", "refresh-2")
		t.Cleanup(func() { _ = client2.client.Close() })
		client2.SetTransport(playbackTransportFunc(func(req *http.Request) (*http.Response, error) {
			return playbackTestResponse(req, http.StatusOK, `{"state":true,"code":0,"data":{}}`), nil
		}))

		runOnce := func(c *OpenClient) *RequestResponse {
			respChan := make(chan *RequestResponse, 1)
			executor.handleRequest(&QueuedRequest{
				AccountID:       c.AccountId,
				URL:             OPEN_BASE_URL + "/open/user/info",
				Method:          http.MethodGet,
				Client:          c.client,
				Request:         newOpenAPIRequest(http.MethodGet).setAuthToken("t"),
				BypassRateLimit: true,
				ResponseChan:    respChan,
				CreatedAt:       time.Now(),
				Ctx:             t.Context(),
			})
			return <-respChan
		}

		// 验证账号 101 连续限流触发指数退避：1m -> 2m -> 5m -> 10m -> 10m
		wantSteps := []time.Duration{1 * time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 10 * time.Minute}
		for i, wantWait := range wantSteps {
			res := runOnce(client1)
			if !res.IsThrottled || !IsRateLimited(res.Error) {
				t.Fatalf("第 %d 次期望限流响应，实际 %+v", i+1, res)
			}
			st := executor.GetThrottleStatusForAccount(101)
			if !st.IsThrottled || st.WaitTime != wantWait {
				t.Fatalf("第 %d 次退避时长 = %v，期望 %v", i+1, st.WaitTime, wantWait)
			}
			// 账号 202 在账号 101 冷却期间不受任何阻塞，立即成功返回
			res2 := runOnce(client2)
			if res2.Error != nil || res2.IsThrottled {
				t.Fatalf("账号 202 不应被账号 101 限流阻塞或影响：%+v", res2)
			}
			// 推进虚拟时钟越过当前冷却窗口
			time.Sleep(wantWait + time.Second)
		}

		// 成功请求必须重置账号 101 的退避档位
		acct1Code.Store(0)
		okRes := runOnce(client1)
		if okRes.Error != nil || okRes.IsThrottled {
			t.Fatalf("账号 101 恢复后请求失败：%+v", okRes)
		}

		// 再次限流且上游提供比 1m 更长的 Retry-After（3m）应优先生效
		acct1Code.Store(590075)
		acct1RetryAfter.Store("180")
		resAfterReset := runOnce(client1)
		if !resAfterReset.IsThrottled {
			t.Fatalf("期望限流：%+v", resAfterReset)
		}
		st := executor.GetThrottleStatusForAccount(101)
		if st.WaitTime != 3*time.Minute {
			t.Fatalf("重置后带 Retry-After=180 冷却时长 = %v，期望 3m", st.WaitTime)
		}
		time.Sleep(3*time.Minute + time.Second)

		// 重置后再测一次不含 Retry-After，验证确实回到 1m 起点
		acct1Code.Store(0)
		acct1RetryAfter.Store("")
		_ = runOnce(client1)
		acct1Code.Store(406)
		_ = runOnce(client1)
		if got := executor.GetThrottleStatusForAccount(101).WaitTime; got != time.Minute {
			t.Fatalf("成功请求重置退避后首次冷却 = %v，期望 1m", got)
		}
	})
}

func TestSetRateLimitConfigCrossingWorkerThresholdDoesNotBlockInFlightRequests(t *testing.T) {
	ensureOpenAPITestLoggers()

	// qps=5 -> 初始普通 workerCount = 8
	executor := NewQueueExecutor(5, 300, 18000)
	executor.Start()
	t.Cleanup(executor.Stop)

	const initialWorkers = 8
	allBlocked := make(chan struct{})
	releaseInFlight := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseInFlight) }) }
	t.Cleanup(release)

	var inFlightEntered atomic.Int32
	client, err := cloudkit.NewClient(cloudkit.ClientConfig{
		Transport: playbackTransportFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/slow" {
				if inFlightEntered.Add(1) == initialWorkers {
					close(allBlocked)
				}
				<-releaseInFlight
			}
			return playbackTestResponse(req, http.StatusOK, `{"state":true,"code":0,"data":{}}`), nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	// 用 8 个慢请求占满全部初始普通 worker
	slowChans := make([]chan *RequestResponse, 0, initialWorkers)
	for range initialWorkers {
		respChan := make(chan *RequestResponse, 1)
		slowChans = append(slowChans, respChan)
		executor.EnqueueRequest(&QueuedRequest{
			URL:             OPEN_BASE_URL + "/slow",
			Method:          http.MethodGet,
			Client:          client,
			Request:         newOpenAPIRequest(http.MethodGet),
			BypassRateLimit: false,
			ResponseChan:    respChan,
			CreatedAt:       time.Now(),
			Ctx:             t.Context(),
		})
	}

	// qps=5 初始 burst=5，前 5 个立即进入，再等一小会儿全部 8 个都进入慢请求
	select {
	case <-allBlocked:
	case <-time.After(3 * time.Second):
		t.Fatalf("8 个初始 worker 未全部进入在途慢请求，已进入=%d", inFlightEntered.Load())
	}

	// 跨越 qps=5 阈值：5 -> 10（workerCount 8 -> 13），必须立即返回，不得等待在途请求！
	configDone := make(chan time.Duration, 1)
	go func() {
		started := time.Now()
		executor.SetRateLimitConfig(10, 600, 36000)
		configDone <- time.Since(started)
	}()

	select {
	case elapsed := <-configDone:
		if elapsed > 200*time.Millisecond {
			t.Fatalf("SetRateLimitConfig(5 -> 10) 耗时过长（%v），疑似阻塞在途请求", elapsed)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("SetRateLimitConfig(5 -> 10) 被在途 HTTP 请求阻塞")
	}

	// 新扩容的 worker 应能在旧 8 个慢请求仍阻塞时立刻处理新请求
	fastChan := make(chan *RequestResponse, 1)
	executor.EnqueueRequest(&QueuedRequest{
		URL:          OPEN_BASE_URL + "/fast",
		Method:       http.MethodGet,
		Client:       client,
		Request:      newOpenAPIRequest(http.MethodGet),
		ResponseChan: fastChan,
		CreatedAt:    time.Now(),
		Ctx:          t.Context(),
	})
	select {
	case resp := <-fastChan:
		if resp == nil || resp.Error != nil {
			t.Fatalf("扩容后新请求应立即成功：%+v", resp)
		}
	case <-time.After(time.Second):
		t.Fatal("扩容后的新 worker 未能处理新请求")
	}

	// 缩容（10 -> 3，workerCount 13 -> 8）同样不得阻塞在途请求
	shrinkStart := time.Now()
	executor.SetRateLimitConfig(3, 180, 10800)
	if elapsed := time.Since(shrinkStart); elapsed > 200*time.Millisecond {
		t.Fatalf("SetRateLimitConfig(10 -> 3) 缩容耗时过长（%v）", elapsed)
	}

	// 释放全部在途慢请求，验证无丢失、无报错
	release()
	for i, ch := range slowChans {
		select {
		case resp := <-ch:
			if resp == nil || resp.Error != nil {
				t.Fatalf("在途慢请求 %d 失败：%+v", i, resp)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("在途慢请求 %d 未收到响应", i)
		}
	}
}

func TestRequestStatsBoundedMemoryAndAccurateCounters(t *testing.T) {
	stats := NewRequestStats(0)
	if stats.MaxRecords != defaultRecentRequestLogSize || cap(stats.recent) != defaultRecentRequestLogSize {
		t.Fatalf("默认环形缓冲容量 = %d/%d，期望 %d", stats.MaxRecords, cap(stats.recent), defaultRecentRequestLogSize)
	}

	now := time.Now()

	// 先插入较早的历史请求（40 分钟前与 30 秒前），再批量写入 5000 条当前请求
	stats.RecordRequest(RequestLogEntry{
		Timestamp:   now.Add(-40 * time.Minute),
		Duration:    100,
		IsThrottled: true,
		URL:         "/old-hour",
		Method:      http.MethodGet,
	})
	stats.RecordRequest(RequestLogEntry{
		Timestamp:   now.Add(-30 * time.Second),
		Duration:    200,
		IsThrottled: false,
		URL:         "/old-min",
		Method:      http.MethodGet,
	})

	const burstCount = 5000
	for i := range burstCount {
		stats.RecordRequest(RequestLogEntry{
			Timestamp:   now,
			Duration:    50,
			IsThrottled: i%100 == 0, // 50 条限流
			URL:         fmt.Sprintf("/req/%d", i),
			Method:      http.MethodPost,
		})
	}

	// 验证环形缓冲严格有界且无底层数组增长
	if cap(stats.recent) != defaultRecentRequestLogSize {
		t.Fatalf("recent 底层容量发生增长：%d != %d", cap(stats.recent), defaultRecentRequestLogSize)
	}
	recent := stats.RecentEntries()
	if len(recent) != defaultRecentRequestLogSize {
		t.Fatalf("最近日志条数 = %d，期望 %d", len(recent), defaultRecentRequestLogSize)
	}
	wantFirstRecent := fmt.Sprintf("/req/%d", burstCount-defaultRecentRequestLogSize)
	wantLastRecent := fmt.Sprintf("/req/%d", burstCount-1)
	if recent[0].URL != wantFirstRecent || recent[len(recent)-1].URL != wantLastRecent {
		t.Fatalf("环形缓冲首尾条目不符：first=%s last=%s，期望 %s .. %s",
			recent[0].URL, recent[len(recent)-1].URL, wantFirstRecent, wantLastRecent)
	}

	// 验证超过 128 条后时间桶计数器仍保持精确统计
	hourSnap := stats.GetStats(time.Hour)
	if hourSnap.TotalRequests != burstCount+2 {
		t.Fatalf("TotalRequests = %d，期望 %d", hourSnap.TotalRequests, burstCount+2)
	}
	if hourSnap.QPSCount != burstCount {
		t.Fatalf("QPSCount = %d，期望 %d", hourSnap.QPSCount, burstCount)
	}
	if hourSnap.QPMCount != burstCount+1 {
		t.Fatalf("QPMCount = %d，期望 %d", hourSnap.QPMCount, burstCount+1)
	}
	if hourSnap.QPHCount != burstCount+2 {
		t.Fatalf("QPHCount = %d，期望 %d", hourSnap.QPHCount, burstCount+2)
	}
	if hourSnap.ThrottledCount != 51 {
		t.Fatalf("1h ThrottledCount = %d，期望 51", hourSnap.ThrottledCount)
	}
	wantAvgHour := int64((100 + 200 + burstCount*50) / (burstCount + 2))
	if hourSnap.AvgResponseTime != wantAvgHour {
		t.Fatalf("1h AvgResponseTime = %d，期望 %d", hourSnap.AvgResponseTime, wantAvgHour)
	}

	minSnap := stats.GetStats(time.Minute)
	if minSnap.ThrottledCount != 50 {
		t.Fatalf("1m ThrottledCount = %d，期望 50", minSnap.ThrottledCount)
	}
}

func TestNonPlaybackNonJSONNon2xxShortCircuitAndUpstreamError(t *testing.T) {
	withUnlimitedOpenAPIRequests(t)

	t.Run("HTML_403_short_circuits_with_zero_retries", func(t *testing.T) {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<html><body>403 Forbidden WAF</body></html>`)
		}))
		defer server.Close()

		client := NewClient(301, "app", "token", "refresh")
		defer client.client.Close()

		_, _, err := client.doAuthRequest(
			t.Context(),
			server.URL+"/open/ufile/files",
			newOpenAPIRequest(http.MethodGet),
			&RequestConfig{BypassRateLimit: true, MaxRetries: 2, RetryDelay: time.Millisecond, Timeout: time.Second},
			nil,
		)
		apiErr, ok := errors.AsType[*OpenAPIError](err)
		if !ok || apiErr.HTTPStatus != http.StatusForbidden {
			t.Fatalf("HTML 403 期望 *OpenAPIError{HTTPStatus:403}，实际：%T (%v)", err, err)
		}
		upErr, ok := errors.AsType[cloudkit.UpstreamError](err)
		if !ok || upErr.HTTPStatusCode() != http.StatusForbidden || upErr.IsRateLimited() {
			t.Fatalf("HTML 403 UpstreamError 分类不符：%+v", upErr)
		}
		if calls.Load() != 1 {
			t.Fatalf("HTML 403 不应重试，实际请求 %d 次", calls.Load())
		}
	})

	t.Run("HTML_502_returns_OpenAPIError_implementing_UpstreamError", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `<html><body>502 Bad Gateway</body></html>`)
		}))
		defer server.Close()

		ckClient, err := cloudkit.NewClient(cloudkit.DefaultClientConfig())
		if err != nil {
			t.Fatal(err)
		}
		defer ckClient.Close()

		_, _, _, reqErr := (&QueueExecutor{}).executeRequest(&QueuedRequest{
			URL:     server.URL,
			Method:  http.MethodGet,
			Client:  ckClient,
			Ctx:     t.Context(),
			Request: newOpenAPIRequest(http.MethodGet).setContext(t.Context()),
		})
		apiErr, ok := errors.AsType[*OpenAPIError](reqErr)
		if !ok || apiErr.HTTPStatus != http.StatusBadGateway || apiErr.RetryAfter != 7*time.Second {
			t.Fatalf("HTML 502 期望 *OpenAPIError{HTTPStatus:502, RetryAfter:7s}，实际：%T (%v)", reqErr, reqErr)
		}
		upErr, ok := errors.AsType[cloudkit.UpstreamError](reqErr)
		if !ok || upErr.HTTPStatusCode() != http.StatusBadGateway || upErr.IsRateLimited() {
			t.Fatalf("HTML 502 UpstreamError 分类不符：%+v", upErr)
		}
		if !isRetryableOpenAPIError(reqErr) {
			t.Fatal("HTML 502 应保持可重试分类")
		}
	})
}

func TestThrottleManagerCapsAbsurdRetryAfterAt10Minutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tm := NewThrottleManager()
		// 首次冷却收到超长 Retry-After（24h），应封顶为 10 分钟。
		tm.markThrottledForAccount(401, 24*time.Hour, nil, true)
		st := tm.GetThrottleStatusForAccount(401)
		if !st.IsThrottled || st.WaitTime != 10*time.Minute || st.RemainingTime != 10*time.Minute {
			t.Fatalf("首次超长 Retry-After 冷却异常：%+v", st)
		}

		// 已处于冷却窗口内再次收到超长 Retry-After（48h），剩余冷却也必须封顶在 10 分钟内。
		tm.markThrottledForAccount(402, 0, nil, true)
		time.Sleep(10 * time.Second)
		tm.markThrottledForAccount(402, 48*time.Hour, nil, true)
		st2 := tm.GetThrottleStatusForAccount(402)
		if !st2.IsThrottled || st2.RemainingTime > 10*time.Minute || st2.RemainingTime != 10*time.Minute {
			t.Fatalf("顺延超长 Retry-After 冷却异常：%+v", st2)
		}
	})
}

func TestQueueExecutorDownscaleWorkersReliablyRetires(t *testing.T) {
	ensureOpenAPITestLoggers()

	executor := NewQueueExecutor(10, 600, 36000) // 13 workers
	executor.Start()
	defer executor.Stop()

	for range 20 {
		executor.SetRateLimitConfig(10, 600, 36000) // 13 workers
		executor.SetRateLimitConfig(1, 60, 3600)    // 8 workers
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		executor.RLock()
		active := executor.activeWorkers
		target := executor.workerCount
		executor.RUnlock()
		if active == target && target == 8 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	executor.RLock()
	active, target := executor.activeWorkers, executor.workerCount
	executor.RUnlock()
	t.Fatalf("缩容后活跃 worker 未收敛到目标值：active=%d target=%d", active, target)
}

func TestWaitRateLimitersSaturated32GoroutinesNoThunderingHerdOrTokenWaste(t *testing.T) {
	ensureOpenAPITestLoggers()

	t.Run("saturated_32_workers_full_quota_and_fair_tail", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const (
				qps           = 200
				workers       = 32
				reqsPerWorker = 15 // 总计 480 次稳态请求，在 200 QPS 下理论耗时正好 2.4s
				totalRequests = workers * reqsPerWorker
			)
			executor := NewQueueExecutor(qps, qps*60, qps*3600)
			// 先耗尽初始 QPS 突发桶，直接测试 32 协程稳态饱和限流。
			for range qps {
				if !executor.qpsLimiter.Allow() {
					t.Fatal("无法耗尽初始 QPS 突发桶")
				}
			}

			latencies := make([]time.Duration, totalRequests)
			var idx atomic.Int64
			start := time.Now()

			var wg sync.WaitGroup
			for range workers {
				wg.Go(func() {
					for range reqsPerWorker {
						reqStart := time.Now()
						if err := executor.waitRateLimiters(t.Context()); err != nil {
							t.Errorf("waitRateLimiters error: %v", err)
							return
						}
						slot := idx.Add(1) - 1
						latencies[slot] = time.Since(reqStart)
					}
				})
			}
			wg.Wait()
			elapsed := time.Since(start)

			effectiveQPS := float64(totalRequests) / elapsed.Seconds()
			if effectiveQPS < float64(qps)*0.95 {
				t.Fatalf("32 协程饱和扫描有效吞吐退化：effectiveQPS=%.1f，期望 >= %.1f（elapsed=%v）", effectiveQPS, float64(qps)*0.95, elapsed)
			}

			slices.Sort(latencies)
			p99 := latencies[int(float64(len(latencies))*0.99)]
			// 32 协程 FIFO 公平排队理论最大单次等待 = 32 / 200s = 160ms，绝不应出现惊群导致的秒级尾延迟。
			if p99 > 200*time.Millisecond {
				t.Fatalf("32 协程饱和扫描 P99 尾延迟过高（疑似惊群重抢）：p99=%v，max=%v", p99, latencies[len(latencies)-1])
			}
		})
	})

	t.Run("queued_waiter_cancellation_and_config_hot_reload", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			executor := NewQueueExecutor(1, 1, 1)
			executor.qpsLimiter = rate.NewLimiter(rate.Every(time.Hour), 1)
			executor.qpmLimiter = rate.NewLimiter(rate.Every(time.Hour), 1)
			executor.qphLimiter = rate.NewLimiter(rate.Every(time.Hour), 1)
			if !executor.qphLimiter.Allow() {
				t.Fatal("无法耗尽 QPH 令牌")
			}

			headCtx, cancelHead := context.WithCancel(t.Context())
			defer cancelHead()
			headErr := make(chan error, 1)
			go func() { headErr <- executor.waitRateLimiters(headCtx) }()
			synctest.Wait()

			// 队中等待者取消时必须立即退出，不阻塞且不破坏队列交接。
			queuedCtx, cancelQueued := context.WithCancel(t.Context())
			queuedErr := make(chan error, 1)
			go func() { queuedErr <- executor.waitRateLimiters(queuedCtx) }()
			synctest.Wait()

			thirdErr := make(chan error, 1)
			go func() { thirdErr <- executor.waitRateLimiters(t.Context()) }()
			synctest.Wait()

			cancelQueued()
			synctest.Wait()
			if err := <-queuedErr; !errors.Is(err, context.Canceled) {
				t.Fatalf("队中取消返回错误不符：%v", err)
			}

			// 取消队首等待者，确认前序 QPS/QPM 令牌零浪费，且第三位顺利接棒。
			cancelHead()
			synctest.Wait()
			if err := <-headErr; !errors.Is(err, context.Canceled) {
				t.Fatalf("队首取消返回错误不符：%v", err)
			}
			if !executor.qpsLimiter.Allow() || !executor.qpmLimiter.Allow() {
				t.Fatal("并发取消后前序 QPS/QPM 令牌被错误消耗")
			}

			// 热更新提高限流配置后，阻塞中的第三位必须立即被唤醒并成功获取令牌。
			executor.SetRateLimitConfig(10, 600, 36000)
			synctest.Wait()
			if err := <-thirdErr; err != nil {
				t.Fatalf("热更新提高配额后等待者未唤醒成功：%v", err)
			}
		})
	})
}

func TestQueueExecutorGetQPSLimitAndStats(t *testing.T) {
	var nilExec *QueueExecutor
	if got := nilExec.GetQPSLimit(); got != 1 {
		t.Fatalf("nil QueueExecutor.GetQPSLimit() = %d，期望 1", got)
	}
	if snap := nilExec.GetStats(time.Second); snap == nil || snap.QPSCount != 0 {
		t.Fatalf("nil QueueExecutor.GetStats() = %+v，期望非 nil 空快照", snap)
	}

	zeroExec := &QueueExecutor{}
	if got := zeroExec.GetQPSLimit(); got != 1 {
		t.Fatalf("零值 QueueExecutor.GetQPSLimit() = %d，期望 1", got)
	}
	if snap := zeroExec.GetStats(time.Second); snap == nil || snap.QPSCount != 0 {
		t.Fatalf("零值 QueueExecutor.GetStats() = %+v，期望非 nil 空快照", snap)
	}

	if got := NewQueueExecutor(0, 0, 0).GetQPSLimit(); got != 1 {
		t.Fatalf("NewQueueExecutor(0).GetQPSLimit() = %d，期望 1", got)
	}

	exec := NewQueueExecutor(5, 300, 18000)
	if got := exec.GetQPSLimit(); got != 5 {
		t.Fatalf("NewQueueExecutor(5).GetQPSLimit() = %d，期望 5", got)
	}

	// 并发读写配置与实时统计，配合 -race 验证短锁无数据竞争。
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 20 {
			qps := (i % 6) + 1
			exec.SetRateLimitConfig(qps, qps*60, qps*3600)
		}
	})
	wg.Go(func() {
		for range 40 {
			exec.stats.RecordRequest(RequestLogEntry{
				Timestamp: time.Now(),
				Duration:  10,
				URL:       "/open/user/info",
				Method:    http.MethodGet,
			})
			if limit := exec.GetQPSLimit(); limit < 1 {
				t.Errorf("并发读取到非法 qps_limit = %d", limit)
			}
			if snap := exec.GetStats(time.Second); snap == nil {
				t.Error("并发读取到 nil StatsSnapshot")
			}
		}
	})
	wg.Wait()

	exec.SetRateLimitConfig(8, 480, 28800)
	if got := exec.GetQPSLimit(); got != 8 {
		t.Fatalf("更新后 GetQPSLimit() = %d，期望 8", got)
	}
	if snap := exec.GetStats(time.Second); snap.TotalRequests != 40 || snap.QPSCount < 0 || snap.QPSCount > 40 {
		t.Fatalf("并发压力后统计异常: TotalRequests=%d QPSCount=%d，期望 TotalRequests=40 且 QPSCount in [0, 40]", snap.TotalRequests, snap.QPSCount)
	}

	// 精确 1s 窗口计数与并发压力解耦，在隔离虚拟时钟下紧邻写入 3 条记录断言 QPSCount == 3，消除 CI -race 真实壁钟抖动。
	t.Run("exact_qps_count", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			cleanExec := NewQueueExecutor(5, 300, 18000)
			for range 3 {
				cleanExec.stats.RecordRequest(RequestLogEntry{
					Timestamp: time.Now(),
					Duration:  10,
					URL:       "/open/user/info",
					Method:    http.MethodGet,
				})
			}
			if snap := cleanExec.GetStats(time.Second); snap.QPSCount != 3 || snap.TotalRequests != 3 {
				t.Fatalf("干净执行器 GetStats(1s) = (QPSCount=%d TotalRequests=%d)，期望 (3, 3)", snap.QPSCount, snap.TotalRequests)
			}
		})
	})
}
