package v115open

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/helpers"

	"golang.org/x/time/rate"
	"resty.dev/v3"
)

// RequestStatSaver 请求统计保存回调函数类型
type RequestStatSaver func(requestTime int64, url, method string, duration int64, isThrottled bool)

// QueueExecutor 请求队列执行器，负责管理所有 API 请求的队列和执行
type QueueExecutor struct {
	sync.RWMutex
	// 生命周期锁只串行化 Start/Stop，避免复用 WaitGroup 时与新一代 worker 交叉。
	lifecycleMu sync.Mutex
	// 请求队列通道，缓冲 100
	requestQueue chan *QueuedRequest
	// 绕过速率限制的快速通道，避免播放等请求被普通限流或配额等待阻塞。
	bypassQueue chan *QueuedRequest
	// Worker 数量
	workerCount int
	// 是否正在运行
	running bool
	// Worker 等待组
	workerWG sync.WaitGroup
	// 入队等待组，跟踪已取得队列快照但可能阻塞在发送上的请求。
	enqueueWG sync.WaitGroup
	// 速率限制器（支持 QPS/QPM/QPH）
	qpsLimiter *rate.Limiter // 每秒请求数限制
	qpmLimiter *rate.Limiter // 每分钟请求数限制
	qphLimiter *rate.Limiter // 每小时请求数限制
	// 全局限流管理器
	throttleManager *ThrottleManager
	// 统计数据
	stats *RequestStats
	// QPS 配置
	qpsConfig int
	qpmConfig int
	qphConfig int
	// 请求统计保存回调函数
	statSaver RequestStatSaver
}

// 全局队列执行器实例
var globalExecutor *QueueExecutor
var executorOnce sync.Once

// GetGlobalExecutor 获取全局队列执行器实例（单例）
func GetGlobalExecutor() *QueueExecutor {
	executorOnce.Do(func() {
		// 默认 QPS=10，QPM=500，QPH=10000
		globalExecutor = NewQueueExecutor(3, 200, 12000)
		globalExecutor.Start()
	})
	return globalExecutor
}

// SetGlobalExecutorConfig 设置全局执行器的速率限制配置
func SetGlobalExecutorConfig(qps, qpm, qph int) {
	executor := GetGlobalExecutor()
	executor.SetRateLimitConfig(qps, qpm, qph)
}

// SetGlobalExecutorStatSaver 设置全局执行器的统计保存回调函数
func SetGlobalExecutorStatSaver(saver RequestStatSaver) {
	executor := GetGlobalExecutor()
	executor.SetStatSaver(saver)
}

// NewQueueExecutor 创建新的队列执行器
func NewQueueExecutor(qps, qpm, qph int) *QueueExecutor {
	// 计算 Worker 数量：max(qps, 5) + 3
	workerCount := max(qps, 5)
	workerCount += 3

	executor := &QueueExecutor{
		requestQueue:    make(chan *QueuedRequest, 100), // 缓冲 100
		bypassQueue:     make(chan *QueuedRequest, 100),
		workerCount:     workerCount,
		throttleManager: NewThrottleManager(),
		stats:           NewRequestStats(10000),
		qpsConfig:       qps,
		qpmConfig:       qpm,
		qphConfig:       qph,
	}

	// 创建速率限制器
	// qps：每秒请求数
	executor.qpsLimiter = rate.NewLimiter(rate.Limit(qps), qps)
	// qpm：每分钟请求数
	executor.qpmLimiter = rate.NewLimiter(rate.Every(time.Minute/time.Duration(qpm)), qpm)
	// qph：每小时请求数
	executor.qphLimiter = rate.NewLimiter(rate.Every(time.Hour/time.Duration(qph)), qph)

	return executor
}

// SetRateLimitConfig 设置速率限制配置
func (qe *QueueExecutor) SetRateLimitConfig(qps, qpm, qph int) {
	qe.Lock()

	qe.qpsConfig = qps
	qe.qpmConfig = qpm
	qe.qphConfig = qph

	// 更新限制器
	qe.qpsLimiter = rate.NewLimiter(rate.Limit(qps), qps)
	qe.qpmLimiter = rate.NewLimiter(rate.Every(time.Minute/time.Duration(qpm)), qpm)
	qe.qphLimiter = rate.NewLimiter(rate.Every(time.Hour/time.Duration(qph)), qph)

	// 重新计算 Worker 数量
	newWorkerCount := max(qps, 5)
	newWorkerCount += 3

	needRestart := newWorkerCount != qe.workerCount && qe.running
	oldWorkerCount := qe.workerCount

	qe.Unlock() // 在可能调用 Stop/Start 之前释放锁，避免死锁

	if needRestart {
		// 如果 Worker 数量改变且正在运行，需要重启
		helpers.V115Log.Warnf("速率限制配置已更改，将重启执行器以应用新的 Worker 数量：%d -> %d", oldWorkerCount, newWorkerCount)
		qe.lifecycleMu.Lock()
		qe.stopLocked()
		qe.Lock()
		qe.workerCount = newWorkerCount
		qe.Unlock()
		qe.startLocked()
		qe.lifecycleMu.Unlock()
	}
}

// SetStatSaver 设置统计保存回调函数
func (qe *QueueExecutor) SetStatSaver(saver RequestStatSaver) {
	qe.Lock()
	defer qe.Unlock()
	qe.statSaver = saver
}

// Start 启动队列执行器
func (qe *QueueExecutor) Start() {
	qe.lifecycleMu.Lock()
	defer qe.lifecycleMu.Unlock()
	qe.startLocked()
}

func (qe *QueueExecutor) startLocked() {
	qe.Lock()
	if qe.running {
		qe.Unlock()
		return
	}
	qe.running = true
	// 检查 requestQueue 和 bypassQueue 通道是否已关闭，若已关闭则重新创建
	if qe.requestQueue == nil {
		qe.requestQueue = make(chan *QueuedRequest, 100)
	}
	if qe.bypassQueue == nil {
		qe.bypassQueue = make(chan *QueuedRequest, 100)
	}
	queue := qe.requestQueue
	bypassQueue := qe.bypassQueue
	workerCount := qe.workerCount
	bypassWorkerCount := min(max(workerCount, 1), 4)
	qpsConfig := qe.qpsConfig
	qpmConfig := qe.qpmConfig
	qphConfig := qe.qphConfig

	helpers.V115Log.Infof("启动 115 开放平台队列执行器，Worker 数量：%d（快速通道：%d），QPS：%d，QPM：%d，QPH：%d",
		workerCount, bypassWorkerCount, qpsConfig, qpmConfig, qphConfig)

	// 启动 Worker
	for i := range workerCount {
		qe.workerWG.Add(1)
		go qe.worker(i, queue)
	}
	// 启动独立快速通道 Worker，防止播放等高优先级请求在普通队列中饿死。
	for i := range bypassWorkerCount {
		qe.workerWG.Add(1)
		go qe.worker(workerCount+i, bypassQueue)
	}
	qe.Unlock()
}

// Stop 停止队列执行器
func (qe *QueueExecutor) Stop() {
	qe.lifecycleMu.Lock()
	defer qe.lifecycleMu.Unlock()
	qe.stopLocked()
}

func (qe *QueueExecutor) stopLocked() {
	qe.Lock()
	if !qe.running {
		qe.Unlock()
		return
	}
	qe.running = false
	requestQueue := qe.requestQueue
	bypassQueue := qe.bypassQueue
	qe.requestQueue = nil
	qe.bypassQueue = nil

	helpers.V115Log.Infof("停止 115 开放平台队列执行器")
	qe.Unlock()

	// 等待已取得队列快照的入队者完成发送后再关闭队列通道，worker 会排空已入队请求后退出。
	if requestQueue != nil || bypassQueue != nil {
		qe.enqueueWG.Wait()
		if requestQueue != nil {
			close(requestQueue)
		}
		if bypassQueue != nil {
			close(bypassQueue)
		}
	}
	qe.workerWG.Wait()
}

// worker Worker 协程，处理队列中的请求
func (qe *QueueExecutor) worker(id int, requestQueue <-chan *QueuedRequest) {
	defer qe.workerWG.Done()
	for req := range requestQueue {
		// 处理请求
		qe.handleRequest(req)
	}
	helpers.V115Log.Debugf("Worker %d 已停止", id)
}

// handleRequest 处理单个请求
func (qe *QueueExecutor) handleRequest(req *QueuedRequest) {
	startTime := time.Now()
	if err := req.Ctx.Err(); err != nil {
		replyRequestError(req, err)
		return
	}

	// 检查限流状态
	if qe.throttleManager.IsThrottled() {
		if req.Playback {
			replyRequestError(req, NewOpenAPIError(REQUEST_MAX_LIMIT_CODE, "115 接口正在限流"))
			return
		}
		helpers.V115Log.Debugf("系统处于限流状态，等待恢复")
		qe.throttleManager.WaitThrottleRecovery(req.Ctx)
	}
	if err := req.Ctx.Err(); err != nil {
		replyRequestError(req, err)
		return
	}

	// 如果不绕过速率限制，则检查三层限制
	if !req.BypassRateLimit {
		// SetRateLimitConfig 会替换限速器指针。先在读锁内取得快照，避免热更新时
		// worker 与配置写入发生数据竞争；当前请求继续使用快照，后续请求读取新配置。
		qe.RLock()
		qpsLimiter := qe.qpsLimiter
		qpmLimiter := qe.qpmLimiter
		qphLimiter := qe.qphLimiter
		qe.RUnlock()

		// 等待 QPS 限制
		if err := qpsLimiter.Wait(req.Ctx); err != nil {
			replyRequestError(req, fmt.Errorf("QPS 限制错误：%w", err))
			return
		}

		// 等待 QPM 限制
		if err := qpmLimiter.Wait(req.Ctx); err != nil {
			replyRequestError(req, fmt.Errorf("QPM 限制错误：%w", err))
			return
		}

		// 等待 QPH 限制
		if err := qphLimiter.Wait(req.Ctx); err != nil {
			replyRequestError(req, fmt.Errorf("QPH 限制错误：%w", err))
			return
		}
	}
	if err := req.Ctx.Err(); err != nil {
		replyRequestError(req, err)
		return
	}

	if req.BeforeSend != nil {
		if err := req.BeforeSend(); err != nil {
			replyRequestError(req, err)
			return
		}
		if err := req.Ctx.Err(); err != nil {
			replyRequestError(req, err)
			return
		}
	}

	// 发送请求
	if req.Playback && qe.throttleManager.IsThrottled() {
		replyRequestError(req, NewOpenAPIError(REQUEST_MAX_LIMIT_CODE, "115 接口正在限流"))
		return
	}
	if !req.claimDispatch() {
		replyRequestError(req, context.Canceled)
		return
	}
	if err := req.Ctx.Err(); err != nil {
		replyRequestError(req, err)
		return
	}
	httpStart := time.Now()
	response, respData, respBytes, err := qe.executeRequest(req)
	if req.Playback && response != nil {
		if apiErr, ok := errors.AsType[*OpenAPIError](err); ok {
			apiErr.RetryAfter = playbackRetryAfter(response.Header().Get("Retry-After"), time.Now())
		}
	}
	if req.Playback {
		logPlaybackRequest(req, httpStart.Sub(req.CreatedAt), time.Since(httpStart), response, respData, err)
	}

	duration := time.Since(startTime).Milliseconds()

	// 检查是否是限流响应
	isThrottled := false
	if respData != nil && respData.Code == REQUEST_MAX_LIMIT_CODE {
		isThrottled = true
		qe.throttleManager.markThrottled(qe.stats, isPreloadOperation(req.Ctx))
	}
	if req.Playback && IsRateLimited(err) {
		isThrottled = true
		qe.throttleManager.markThrottled(qe.stats, isPreloadOperation(req.Ctx))
	}

	// 记录请求
	qe.stats.RecordRequest(RequestLogEntry{
		Timestamp:   time.Now(),
		Duration:    duration,
		IsThrottled: isThrottled,
		URL:         req.URL,
		Method:      req.Method,
	})

	// 非阻塞提交请求统计（如果设置了回调函数）。生产回调应使用有界队列，
	// 不能让单个请求启动独立 goroutine 或阻塞当前 115 请求 worker。
	qe.RLock()
	statSaver := qe.statSaver
	qe.RUnlock()
	if statSaver != nil {
		statSaver(time.Now().Unix(), req.URL, req.Method, duration, isThrottled)
	}

	// 发送响应
	respChan := req.ResponseChan
	select {
	case respChan <- &RequestResponse{
		Response:    response,
		RespData:    respData,
		RespBytes:   respBytes,
		Error:       err,
		Duration:    duration,
		IsThrottled: isThrottled,
	}:
	default:
		if !isPreloadOperation(req.Ctx) {
			helpers.V115Log.Warnf("响应通道已关闭或已满，丢弃响应：%s %s", req.Method, req.URL)
		}
	}

	// 关闭响应通道
	close(respChan)
}

// executeRequest 执行 HTTP 请求
func (qe *QueueExecutor) executeRequest(req *QueuedRequest) (*resty.Response, *RespBaseBool[json.RawMessage], []byte, error) {
	// 调用方取消等待后，实际请求可能仍在执行；直到 HTTP 结束才恢复复用。
	defer beginRequestDirectoryWrite(req.AccountID, req.URL, req.Request)()
	defer applyDispatchGraceContext(req)()
	req.Request.SetResponseForceContentType("application/json")
	logQueuedRequestInput(req)

	var response *resty.Response
	var err error

	method := req.Method
	if method == "" {
		method = req.Request.Method
	}
	switch method {
	case "GET":
		response, err = req.Request.Get(req.URL)
	case "POST":
		response, err = req.Request.Post(req.URL)
	default:
		return nil, nil, nil, fmt.Errorf("不支持的 HTTP 方法：%s", method)
	}

	if err != nil {
		if response != nil && queuedRequestDetailsEnabled(req) {
			if response.IsRead {
				logQueuedRequestText(req, "响应（已取得部分）", string(response.Bytes()))
			} else {
				logQueuedResponseUnread(req, response.StatusCode())
			}
		}
		return response, nil, nil, err
	}

	// 解析响应
	defer response.Body.Close()
	if isPreloadOperation(req.Ctx) && (response.StatusCode() < http.StatusOK || response.StatusCode() >= http.StatusMultipleChoices) {
		// 保留业务拒绝码，禁止把 API 重定向响应当成一次签名成功。
		resBytes, _ := io.ReadAll(response.Body)
		data := &RespBaseBool[json.RawMessage]{}
		_ = json.Unmarshal(resBytes, data)
		return response, data, nil, playbackResponseError(response.StatusCode(), data)
	}
	if !req.Playback && response.StatusCode() == http.StatusUnauthorized {
		logQueuedResponseUnread(req, response.StatusCode())
		return response, nil, nil, &OpenAPIError{HTTPStatus: http.StatusUnauthorized, Message: "115 账号授权失败"}
	}

	resBytes, ioErr := io.ReadAll(response.Body)
	if queuedRequestDetailsEnabled(req) {
		if ioErr != nil {
			logQueuedRequestText(req, "响应（部分，读取失败）", string(resBytes))
		} else {
			logQueuedRequestText(req, "响应", string(resBytes))
		}
	}
	if ioErr != nil {
		// 响应体损坏不能抹掉已收到的明确 HTTP 拒绝状态。
		if status := response.StatusCode(); req.Playback && status >= http.StatusBadRequest &&
			status < http.StatusInternalServerError && status != http.StatusRequestTimeout {
			return response, nil, nil, playbackResponseError(status, nil)
		}
		return response, nil, nil, ioErr
	}

	resp := &RespBaseBool[json.RawMessage]{}
	bodyErr := json.Unmarshal(resBytes, resp)
	if bodyErr != nil {
		// 兼容 state 为数字的响应
		respBase := &RespBase[json.RawMessage]{}
		if err := json.Unmarshal(resBytes, respBase); err != nil {
			if req.Playback && response.StatusCode() >= http.StatusBadRequest {
				return response, nil, resBytes, playbackResponseError(response.StatusCode(), nil)
			}
			return response, resp, resBytes, bodyErr
		}
		resp = &RespBaseBool[json.RawMessage]{
			State:   respBase.State != 0,
			Code:    respBase.Code,
			Errno:   respBase.Errno,
			Message: respBase.Message,
			Error:   respBase.Error,
			Data:    respBase.Data,
		}
	}
	if !req.Playback && (response.StatusCode() < http.StatusOK || response.StatusCode() >= http.StatusMultipleChoices) {
		code := resp.Code
		if code == 0 {
			code = resp.Errno
		}
		return response, resp, resBytes, &OpenAPIError{Code: code, HTTPStatus: response.StatusCode(), Message: "115 HTTP 请求未成功"}
	}
	if req.Playback {
		if response.StatusCode() >= http.StatusBadRequest || !resp.State || resp.Code != 0 || resp.Errno != 0 {
			return response, resp, resBytes, playbackResponseError(response.StatusCode(), resp)
		}
		return response, resp, resBytes, nil
	}

	if req.DeletionDetail && IsAlreadyDeleted(deletionDetailAbsenceError(resBytes,
		NewOpenAPIResponseError(resp.Code, resp.Errno, resp.Message, resp.Error, "115 文件详情未成功"))) {
		helpers.V115Log.Infof("115 删除核验：确认目标已不存在，账号=%d，file_id=%.128q", req.AccountID, req.Request.QueryParams.Get("file_id"))
	} else {
		fields := parseResponseLogFields(resBytes)
		state := strings.TrimSpace(string(fields.State))
		if state == "" || state == "null" {
			state = "unknown"
		}
		helpers.V115Log.Infof("队列执行 %s %s，账号=%d，HTTP=%d，state=%s，code=%v，errno=%v",
			req.Request.Method, requestLogEndpoint(req.URL), req.AccountID, response.StatusCode(), state, logResponseCode(fields.Code), logResponseCode(fields.Errno))
	}

	// 检查错误码
	switch resp.Code {
	case ACCESS_TOKEN_AUTH_FAIL, ACCESS_AUTH_INVALID, ACCESS_TOKEN_EXPIRY_CODE:
		helpers.V115Log.Warn("访问凭证已过期")
		return response, resp, resBytes, NewOpenAPIError(resp.Code, "访问凭证（Token）过期")
	case REFRESH_TOKEN_INVALID:
		helpers.V115Log.Error("访问凭证无效，请重新登录")
		return response, resp, resBytes, NewOpenAPIError(resp.Code, "访问凭证（Token）过期")
	case REQUEST_MAX_LIMIT_CODE:
		helpers.V115Log.Warn("检测到限流响应")
		return response, resp, resBytes, fmt.Errorf("访问频率过高")
	}

	if resp.Code != 0 {
		return response, resp, resBytes, NewOpenAPIResponseError(resp.Code, resp.Errno, resp.Message, resp.Error, "115 开放平台请求失败")
	}

	return response, resp, resBytes, nil
}

// applyDispatchGraceContext 为已进入 HTTP 执行阶段的请求提供有界取消宽限。
// 调用方取消上下文后，按 DispatchGraceTimeout 启动一次性倒计时，让已发出的非幂等请求
// 有机会收完响应，同时避免远端挂死时拖延停机排空；返回的函数必须由调用方 defer 执行。
func applyDispatchGraceContext(req *QueuedRequest) func() {
	if req == nil || req.DispatchGraceTimeout <= 0 || req.Request == nil || req.Ctx == nil {
		return func() {}
	}
	origCtx := req.Request.Context()
	restoreCtx := origCtx
	if restoreCtx == nil {
		restoreCtx = req.Ctx
	}
	detachedCtx, cancelDetached := context.WithCancel(context.WithoutCancel(restoreCtx))
	var (
		mu       sync.Mutex
		finished bool
		timer    *time.Timer
	)
	stopAfter := context.AfterFunc(req.Ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		if finished {
			return
		}
		timer = time.AfterFunc(req.DispatchGraceTimeout, cancelDetached)
	})
	req.Request.SetContext(detachedCtx)
	return func() {
		stopAfter()
		mu.Lock()
		finished = true
		activeTimer := timer
		timer = nil
		mu.Unlock()
		if activeTimer != nil {
			activeTimer.Stop()
		}
		cancelDetached()
		req.Request.SetContext(restoreCtx)
	}
}

func logQueuedRequestInput(req *QueuedRequest) {
	if !queuedRequestDetailsEnabled(req) {
		return
	}
	query := req.Request.QueryParams.Encode()
	if endpoint, err := url.Parse(req.URL); err == nil && endpoint.RawQuery != "" {
		if query != "" {
			query = endpoint.RawQuery + "&" + query
		} else {
			query = endpoint.RawQuery
		}
	}
	if query != "" {
		logQueuedRequestText(req, "查询参数", query)
	}
	if req.Request.Method == http.MethodGet && !req.Request.IsMethodGetAllowPayload {
		return
	}
	if len(req.Request.FormData) != 0 {
		logQueuedRequestText(req, "请求表单（编码）", req.Request.FormData.Encode())
		return
	}
	var body string
	switch value := req.Request.Body.(type) {
	case nil:
		return
	case string:
		body = value
	case []byte:
		body = string(value)
	case io.Reader:
		helpers.V115Log.Debugf("115 %s %s，账号=%d，请求体未读取（流）", req.Method, requestLogEndpoint(req.URL), req.AccountID)
		return
	default:
		data, err := json.Marshal(value)
		if err != nil {
			helpers.V115Log.Debugf("115 %s %s，账号=%d，请求体 JSON 表示生成失败，原因=%q",
				req.Method, requestLogEndpoint(req.URL), req.AccountID, helpers.SafeLogText(err.Error(), req.logSecrets...))
			return
		}
		logQueuedRequestText(req, "请求体（JSON 表示）", string(data))
		return
	}
	logQueuedRequestText(req, "请求体", body)
}

func queuedRequestDetailsEnabled(req *QueuedRequest) bool {
	return !req.Playback && !req.DeletionDetail && !isPreloadOperation(req.Ctx) && helpers.ConfiguredLogLevel() == helpers.LogLevelDebug
}

func logQueuedRequestText(req *QueuedRequest, kind, text string) {
	if queuedRequestDetailsEnabled(req) {
		helpers.V115Log.SensitiveDebugText(fmt.Sprintf("115 %s %s，账号=%d，%s", req.Method, requestLogEndpoint(req.URL), req.AccountID, kind), text, req.logSecrets...)
	}
}

func logQueuedResponseUnread(req *QueuedRequest, status int) {
	if queuedRequestDetailsEnabled(req) {
		helpers.V115Log.Debugf("115 %s %s，账号=%d，HTTP=%d，响应正文未读取", req.Method, requestLogEndpoint(req.URL), req.AccountID, status)
	}
}

// replyRequestError 仅回复 HTTP 发出前的失败，播放编排可据此跳过远端结果核验。
func replyRequestError(req *QueuedRequest, err error) {
	var duration time.Duration
	if !req.CreatedAt.IsZero() {
		duration = time.Since(req.CreatedAt)
	}
	if req.Playback {
		err = fmt.Errorf("%w：%w", ErrPlaybackRequestNotSent, err)
		logPlaybackRequest(req, duration, 0, nil, nil, err)
	}
	select {
	case req.ResponseChan <- &RequestResponse{Error: err, Duration: duration.Milliseconds(), IsThrottled: IsRateLimited(err)}:
	default:
	}
	close(req.ResponseChan)
}

// EnqueueRequest 将请求加入队列，队列满时允许请求上下文取消等待。
func (qe *QueueExecutor) EnqueueRequest(req *QueuedRequest) {
	if req == nil {
		return
	}
	qe.Lock()
	targetQueue := qe.requestQueue
	if req.BypassRateLimit {
		targetQueue = qe.bypassQueue
	}
	if !qe.running || targetQueue == nil {
		qe.Unlock()
		if !isPreloadOperation(req.Ctx) {
			helpers.V115Log.Error("队列执行器未启动")
		}
		if req.ResponseChan != nil {
			replyRequestError(req, fmt.Errorf("队列执行器未启动"))
		}
		return
	}
	if req.Playback && qe.throttleManager.IsThrottled() {
		qe.Unlock()
		replyRequestError(req, NewOpenAPIError(REQUEST_MAX_LIMIT_CODE, "115 接口正在限流"))
		return
	}

	qe.enqueueWG.Add(1)
	qe.Unlock()
	defer qe.enqueueWG.Done()

	select {
	case targetQueue <- req:
	case <-req.Ctx.Done():
		replyRequestError(req, req.Ctx.Err())
	}
}

// GetStats 获取统计数据
func (qe *QueueExecutor) GetStats(duration time.Duration) *StatsSnapshot {
	return qe.stats.GetStats(duration)
}

// GetThrottleStatus 获取限流状态
func (qe *QueueExecutor) GetThrottleStatus() ThrottleStatus {
	return qe.throttleManager.GetThrottleStatus()
}

// SetThrottledForTesting 手动设置限流状态（仅用于测试）
func (qe *QueueExecutor) SetThrottledForTesting(throttled bool) {
	if throttled {
		qe.throttleManager.MarkThrottled(qe.stats)
	} else {
		qe.throttleManager.ClearThrottled()
	}
}
