package v115open

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"qmediasync/internal/helpers"

	"resty.dev/v3"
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

	client := resty.New()
	const requestCount = 50
	responseChans := make([]chan *RequestResponse, 0, requestCount)
	for range requestCount {
		req := client.R()
		req.Method = http.MethodGet
		respChan := make(chan *RequestResponse, 1)
		responseChans = append(responseChans, respChan)
		executor.EnqueueRequest(&QueuedRequest{
			URL:             server.URL,
			Method:          http.MethodGet,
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

	client := resty.New()
	enqueue := func() chan *RequestResponse {
		req := client.R()
		req.Method = http.MethodGet
		respChan := make(chan *RequestResponse, 1)
		executor.EnqueueRequest(&QueuedRequest{
			URL:             server.URL,
			Method:          http.MethodGet,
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
		req := client.R()
		req.Method = http.MethodGet
		executor.EnqueueRequest(&QueuedRequest{
			URL:             server.URL,
			Method:          http.MethodGet,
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
			Request:      client.client.R().SetMethod(http.MethodGet).SetContext(ctx).SetResponseDoNotParse(true),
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
					Request:      client.client.R().SetMethod(http.MethodPost).SetContext(ctx),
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
				Ctx:        t.Context(),
				logSecrets: []string{token},
				Request: client.client.R().SetMethod(http.MethodPost).SetContext(t.Context()).
					SetResponseDoNotParse(true),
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
			c := resty.New()
			defer c.Close()
			request := c.R().SetContext(t.Context()).SetMethod(http.MethodPost).SetResponseDoNotParse(true)
			_, _, _, err := (&QueueExecutor{}).executeRequest(&QueuedRequest{URL: server.URL, Request: request})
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

	restyClient := resty.New()
	t.Cleanup(func() { _ = restyClient.Close() })

	// 占满全部普通 worker（以及额外排队项）
	for range 4 {
		req := restyClient.R().SetContext(blockedCtx)
		req.Method = http.MethodGet
		respChan := make(chan *RequestResponse, 1)
		executor.EnqueueRequest(&QueuedRequest{
			URL:          server.URL,
			Method:       http.MethodGet,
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
	pbReq := restyClient.R().SetContext(playbackCtx)
	pbReq.Method = http.MethodGet
	pbRespChan := make(chan *RequestResponse, 1)
	executor.EnqueueRequest(&QueuedRequest{
		URL:             server.URL,
		Method:          http.MethodGet,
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
