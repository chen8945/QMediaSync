package v115open

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"

	"golang.org/x/time/rate"
)

// RequestStatSaver 请求统计保存回调函数类型；requestTime 为 UTC Unix 毫秒，duration 为毫秒耗时。
type RequestStatSaver func(requestTime int64, url, method string, duration int64, isThrottled bool)

type rateLimitWaiter struct {
	ready chan struct{}
}

// QueueExecutor 请求队列执行器，负责管理所有 API 请求的队列、限速、按账号冷却和动态 worker 伸缩。
type QueueExecutor struct {
	sync.RWMutex
	// 生命周期锁只串行化 Start/Stop，避免复用 WaitGroup 时与新一代 worker 交叉。
	lifecycleMu sync.Mutex
	// 限流等待 FIFO 闸门：仅允许队首单协程原子预留/等待三层令牌桶，
	// 消除多协程并发 ReserveN + CancelAt 乱序回滚导致的惊群重抢与令牌浪费。
	rateLimitMu      sync.Mutex
	rateLimitBusy    bool
	rateLimitQueue   []*rateLimitWaiter
	rateConfigNotify chan struct{}
	// 请求队列通道，缓冲 100
	requestQueue chan *QueuedRequest
	// 绕过速率限制的快速通道，避免播放等请求被普通限流或配额等待阻塞。
	bypassQueue chan *QueuedRequest
	// 目标普通 Worker 数量
	workerCount int
	// 当前活跃普通 Worker 数量（由 SetRateLimitConfig 动态增减，不阻塞在途请求）
	activeWorkers int
	// 当前活跃快速通道 Worker 数量
	activeBypassWorkers int
	// 自增 Worker 编号，仅用于调试日志
	nextWorkerID int
	// 缩容通知通道：下调 workerCount 时关闭并替换，唤醒空闲普通 worker 优雅退出
	retireNotify chan struct{}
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
	// 限流冷却管理器（支持按账号隔离指数退避）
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

// fallbackCloudClient 在直接调用 executeRequest 且未显式指定 Client 时提供安全兜底。
var (
	fallbackClientOnce sync.Once
	fallbackClient     *cloudkit.Client
)

func defaultFallbackCloudClient() *cloudkit.Client {
	fallbackClientOnce.Do(func() {
		fallbackClient = newOpenCloudClient(nil)
	})
	return fallbackClient
}

// GetGlobalExecutor 获取全局队列执行器实例（单例）
func GetGlobalExecutor() *QueueExecutor {
	executorOnce.Do(func() {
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

func newRateLimiters(qps, qpm, qph int) (*rate.Limiter, *rate.Limiter, *rate.Limiter) {
	qps = max(1, qps)
	qpm = max(1, qpm)
	qph = max(1, qph)

	qpsBurst := max(1, qps)
	qpmBurst := max(1, min(qpm, qps*5))
	qphBurst := max(1, min(qph, qps*15))

	qpsLimiter := rate.NewLimiter(rate.Limit(qps), qpsBurst)
	qpmLimiter := rate.NewLimiter(rate.Limit(float64(qpm)/60.0), qpmBurst)
	qphLimiter := rate.NewLimiter(rate.Limit(float64(qph)/3600.0), qphBurst)
	return qpsLimiter, qpmLimiter, qphLimiter
}

// NewQueueExecutor 创建新的队列执行器
func NewQueueExecutor(qps, qpm, qph int) *QueueExecutor {
	qps = max(1, qps)
	qpm = max(1, qpm)
	qph = max(1, qph)

	// 计算 Worker 数量：max(qps, 5) + 3
	workerCount := max(qps, 5) + 3
	qpsLimiter, qpmLimiter, qphLimiter := newRateLimiters(qps, qpm, qph)

	return &QueueExecutor{
		requestQueue:     make(chan *QueuedRequest, 100),
		bypassQueue:      make(chan *QueuedRequest, 100),
		workerCount:      workerCount,
		retireNotify:     make(chan struct{}),
		rateConfigNotify: make(chan struct{}),
		throttleManager:  NewThrottleManager(),
		stats:            NewRequestStats(defaultRecentRequestLogSize),
		qpsConfig:        qps,
		qpmConfig:        qpm,
		qphConfig:        qph,
		qpsLimiter:       qpsLimiter,
		qpmLimiter:       qpmLimiter,
		qphLimiter:       qphLimiter,
	}
}

// SetRateLimitConfig 动态更新速率限制与目标 Worker 数量，绝不停止执行器或阻塞在途 HTTP 请求。
func (qe *QueueExecutor) SetRateLimitConfig(qps, qpm, qph int) {
	qps = max(1, qps)
	qpm = max(1, qpm)
	qph = max(1, qph)

	qpsLimiter, qpmLimiter, qphLimiter := newRateLimiters(qps, qpm, qph)
	newWorkerCount := max(qps, 5) + 3

	qe.Lock()
	oldWorkerCount := qe.workerCount
	qe.qpsConfig = qps
	qe.qpmConfig = qpm
	qe.qphConfig = qph
	qe.qpsLimiter = qpsLimiter
	qe.qpmLimiter = qpmLimiter
	qe.qphLimiter = qphLimiter
	if qe.rateConfigNotify != nil {
		close(qe.rateConfigNotify)
	}
	qe.rateConfigNotify = make(chan struct{})
	qe.workerCount = newWorkerCount

	if qe.running && qe.requestQueue != nil {
		if qe.activeWorkers < newWorkerCount {
			toSpawn := newWorkerCount - qe.activeWorkers
			queue := qe.requestQueue
			for range toSpawn {
				qe.nextWorkerID++
				id := qe.nextWorkerID
				qe.activeWorkers++
				qe.workerWG.Add(1)
				go qe.normalWorker(id, queue)
			}
		} else if qe.activeWorkers > newWorkerCount {
			if qe.retireNotify != nil {
				close(qe.retireNotify)
			}
			qe.retireNotify = make(chan struct{})
		}
		if qe.bypassQueue != nil {
			targetBypass := min(max(newWorkerCount, 1), 4)
			if qe.activeBypassWorkers < targetBypass {
				toSpawn := targetBypass - qe.activeBypassWorkers
				bypassQueue := qe.bypassQueue
				for range toSpawn {
					qe.nextWorkerID++
					id := qe.nextWorkerID
					qe.activeBypassWorkers++
					qe.workerWG.Add(1)
					go qe.bypassWorker(id, bypassQueue)
				}
			}
		}
	}
	qe.Unlock()

	if oldWorkerCount != newWorkerCount && helpers.V115Log != nil {
		helpers.V115Log.Infof("速率限制配置已动态更新，目标 Worker 数量：%d -> %d（QPS=%d，QPM=%d，QPH=%d）",
			oldWorkerCount, newWorkerCount, qps, qpm, qph)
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
	if qe.requestQueue == nil {
		qe.requestQueue = make(chan *QueuedRequest, 100)
	}
	if qe.bypassQueue == nil {
		qe.bypassQueue = make(chan *QueuedRequest, 100)
	}
	if qe.retireNotify == nil {
		qe.retireNotify = make(chan struct{})
	}
	queue := qe.requestQueue
	bypassQueue := qe.bypassQueue
	workerCount := max(qe.workerCount, 1)
	bypassWorkerCount := min(workerCount, 4)
	qpsConfig := qe.qpsConfig
	qpmConfig := qe.qpmConfig
	qphConfig := qe.qphConfig

	if helpers.V115Log != nil {
		helpers.V115Log.Infof("启动 115 开放平台队列执行器，Worker 数量：%d（快速通道：%d），QPS：%d，QPM：%d，QPH：%d",
			workerCount, bypassWorkerCount, qpsConfig, qpmConfig, qphConfig)
	}

	qe.activeWorkers = 0
	qe.activeBypassWorkers = 0
	for range workerCount {
		qe.nextWorkerID++
		id := qe.nextWorkerID
		qe.activeWorkers++
		qe.workerWG.Add(1)
		go qe.normalWorker(id, queue)
	}
	// 启动独立快速通道 Worker，防止播放等高优先级请求在普通队列中饿死。
	for range bypassWorkerCount {
		qe.nextWorkerID++
		id := qe.nextWorkerID
		qe.activeBypassWorkers++
		qe.workerWG.Add(1)
		go qe.bypassWorker(id, bypassQueue)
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

	if helpers.V115Log != nil {
		helpers.V115Log.Infof("停止 115 开放平台队列执行器")
	}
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

	qe.Lock()
	qe.activeWorkers = 0
	qe.activeBypassWorkers = 0
	qe.Unlock()
}

func (qe *QueueExecutor) checkRetireOrNotify() (bool, <-chan struct{}) {
	qe.Lock()
	defer qe.Unlock()
	// 仅在运行中且当前活跃 worker 多于目标值时收缩退出；停止排空期间保持现有 worker 完成排空。
	if qe.running && qe.activeWorkers > qe.workerCount {
		qe.activeWorkers--
		return true, nil
	}
	return false, qe.retireNotify
}

// normalWorker 普通队列 Worker 协程，支持热缩容与优雅排空退出。
func (qe *QueueExecutor) normalWorker(id int, requestQueue <-chan *QueuedRequest) {
	defer qe.workerWG.Done()
	for {
		shouldRetire, retireNotify := qe.checkRetireOrNotify()
		if shouldRetire {
			if helpers.V115Log != nil {
				helpers.V115Log.Debugf("Worker %d 按新配置收缩退出", id)
			}
			return
		}

		select {
		case req, ok := <-requestQueue:
			if !ok {
				if helpers.V115Log != nil {
					helpers.V115Log.Debugf("Worker %d 已停止", id)
				}
				return
			}
			qe.handleRequest(req)
		case <-retireNotify:
		}
	}
}

// bypassWorker 快速通道 Worker 协程，排空 bypassQueue 后退出。
func (qe *QueueExecutor) bypassWorker(id int, bypassQueue <-chan *QueuedRequest) {
	defer qe.workerWG.Done()
	for req := range bypassQueue {
		qe.handleRequest(req)
	}
	if helpers.V115Log != nil {
		helpers.V115Log.Debugf("快速通道 Worker %d 已停止", id)
	}
}

func cancelReservations(reservations []*rate.Reservation, now time.Time) {
	for _, r := range reservations {
		if r != nil {
			r.CancelAt(now)
		}
	}
}

func (qe *QueueExecutor) acquireRateLimitTurn(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	qe.rateLimitMu.Lock()
	if !qe.rateLimitBusy {
		qe.rateLimitBusy = true
		qe.rateLimitMu.Unlock()
		return qe.releaseRateLimitTurn, nil
	}
	waiter := &rateLimitWaiter{ready: make(chan struct{})}
	qe.rateLimitQueue = append(qe.rateLimitQueue, waiter)
	qe.rateLimitMu.Unlock()

	select {
	case <-waiter.ready:
		return qe.releaseRateLimitTurn, nil
	case <-ctx.Done():
		qe.rateLimitMu.Lock()
		select {
		case <-waiter.ready:
			// 已在加锁前完成接棒，立即把轮次交接给下一位，防止队列饿死。
			qe.rateLimitMu.Unlock()
			qe.releaseRateLimitTurn()
			return nil, ctx.Err()
		default:
			if idx := slices.Index(qe.rateLimitQueue, waiter); idx >= 0 {
				copy(qe.rateLimitQueue[idx:], qe.rateLimitQueue[idx+1:])
				qe.rateLimitQueue[len(qe.rateLimitQueue)-1] = nil
				qe.rateLimitQueue = qe.rateLimitQueue[:len(qe.rateLimitQueue)-1]
			}
			if len(qe.rateLimitQueue) == 0 && cap(qe.rateLimitQueue) > 64 {
				qe.rateLimitQueue = nil
			}
			qe.rateLimitMu.Unlock()
			return nil, ctx.Err()
		}
	}
}

func (qe *QueueExecutor) releaseRateLimitTurn() {
	qe.rateLimitMu.Lock()
	if len(qe.rateLimitQueue) > 0 {
		next := qe.rateLimitQueue[0]
		copy(qe.rateLimitQueue, qe.rateLimitQueue[1:])
		qe.rateLimitQueue[len(qe.rateLimitQueue)-1] = nil
		qe.rateLimitQueue = qe.rateLimitQueue[:len(qe.rateLimitQueue)-1]
		if len(qe.rateLimitQueue) == 0 && cap(qe.rateLimitQueue) > 64 {
			qe.rateLimitQueue = nil
		}
		close(next.ready)
		qe.rateLimitMu.Unlock()
		return
	}
	qe.rateLimitBusy = false
	qe.rateLimitMu.Unlock()
}

// waitRateLimiters 通过 FIFO 单队首闸门 + ReserveN 原子检查三层限制器（QPS/QPM/QPH）。
// 仅队首协程调用 ReserveN/CancelAt，避免高并发下乱序取消导致的令牌蒸发与惊群重抢；
// 若任一限制器需等待、超出上下文截止时间或上下文取消，立即无损归还本次预留的全部令牌。
func (qe *QueueExecutor) waitRateLimiters(ctx context.Context) error {
	releaseTurn, err := qe.acquireRateLimitTurn(ctx)
	if err != nil {
		return err
	}
	defer releaseTurn()

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		qe.RLock()
		limiters := [3]struct {
			name    string
			limiter *rate.Limiter
		}{
			{name: "QPS", limiter: qe.qpsLimiter},
			{name: "QPM", limiter: qe.qpmLimiter},
			{name: "QPH", limiter: qe.qphLimiter},
		}
		configNotify := qe.rateConfigNotify
		qe.RUnlock()

		now := time.Now()
		deadline, hasDeadline := ctx.Deadline()

		var (
			reservations [3]*rate.Reservation
			maxDelay     time.Duration
			blockingName string
		)

		for i, item := range limiters {
			if item.limiter == nil {
				continue
			}
			r := item.limiter.ReserveN(now, 1)
			if !r.OK() {
				cancelReservations(reservations[:i], now)
				return fmt.Errorf("%s 限制错误：无法预留令牌", item.name)
			}
			reservations[i] = r
			delay := r.DelayFrom(now)
			if hasDeadline && delay > deadline.Sub(now) {
				cancelReservations(reservations[:i+1], now)
				return fmt.Errorf("%s 限制错误：rate: Wait(n=1) would exceed context deadline", item.name)
			}
			if delay > maxDelay {
				maxDelay = delay
				blockingName = item.name
			}
		}

		if maxDelay <= 0 {
			return nil
		}

		// 队首单协程取消全部预留（无并发插入预约，CancelAt 100% 精确归还），等待精确窗口或配置热更新后重试。
		cancelReservations(reservations[:], now)

		timer := time.NewTimer(maxDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%s 限制错误：%w", blockingName, ctx.Err())
		case <-configNotify:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func throttledPlaybackError(tm *ThrottleManager, accountID uint) *OpenAPIError {
	err := NewOpenAPIError(REQUEST_MAX_LIMIT_CODE, "115 接口正在限流")
	if tm != nil {
		status := tm.GetThrottleStatusForAccount(accountID)
		err.RetryAfter = status.RemainingTime
	}
	return err
}

// handleRequest 处理单个请求
func (qe *QueueExecutor) handleRequest(req *QueuedRequest) {
	startTime := time.Now()
	if err := req.Ctx.Err(); err != nil {
		replyRequestError(req, err)
		return
	}

	// 检查按账号隔离的限流状态（全局限流对全部账号生效）
	if qe.throttleManager.IsThrottledForAccount(req.AccountID) {
		if req.Playback {
			replyRequestError(req, throttledPlaybackError(qe.throttleManager, req.AccountID))
			return
		}
		helpers.V115Log.Debugf("账号 %d 处于限流冷却状态，等待恢复", req.AccountID)
		qe.throttleManager.WaitThrottleRecoveryForAccount(req.Ctx, req.AccountID)
	}
	if err := req.Ctx.Err(); err != nil {
		replyRequestError(req, err)
		return
	}

	// 如果不绕过速率限制，则原子等待三层限制器（QPS/QPM/QPH）
	if !req.BypassRateLimit {
		if err := qe.waitRateLimiters(req.Ctx); err != nil {
			replyRequestError(req, err)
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

	// 发送请求前再次检查播放限流状态
	if req.Playback && qe.throttleManager.IsThrottledForAccount(req.AccountID) {
		replyRequestError(req, throttledPlaybackError(qe.throttleManager, req.AccountID))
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
	if req.Playback {
		logPlaybackRequest(req, httpStart.Sub(req.CreatedAt), time.Since(httpStart), response, respData, err)
	}

	duration := time.Since(startTime).Milliseconds()

	// 统一在播放与非播放路径检测全部限流信号（HTTP 429 与业务码 770004/406/40140117/590075）
	isThrottled := IsRateLimited(err) || rateLimitCodeFromResp(respData) != 0
	if isThrottled {
		var retryAfter time.Duration
		if apiErr, ok := errors.AsType[*OpenAPIError](err); ok {
			retryAfter = apiErr.RetryAfter
		}
		qe.throttleManager.markThrottledForAccount(req.AccountID, retryAfter, qe.stats, isPreloadOperation(req.Ctx))
	} else if err == nil && (respData == nil || (respData.Code == 0 && respData.Errno == 0)) {
		qe.throttleManager.RecordSuccessForAccount(req.AccountID)
	}

	// 记录请求统计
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
		statSaver(helpers.NowUnixMilli(), req.URL, req.Method, duration, isThrottled)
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

func buildOpenAPIHTTPRequest(ctx context.Context, method, rawURL string, req *openAPIRequest) (*http.Request, error) {
	targetURL := rawURL
	var (
		bodyReader  io.Reader
		contentType string
	)
	if req != nil {
		if len(req.spec.Query) > 0 {
			parsed, err := url.Parse(rawURL)
			if err != nil {
				return nil, fmt.Errorf("解析 115 请求 URL 失败：%w", err)
			}
			q := parsed.Query()
			for k, vals := range req.spec.Query {
				q.Del(k)
				for _, v := range vals {
					q.Add(k, v)
				}
			}
			parsed.RawQuery = q.Encode()
			targetURL = parsed.String()
		}

		switch {
		case req.spec.FormBody != nil:
			encoded := req.spec.FormBody.Encode()
			bodyReader = strings.NewReader(encoded)
			contentType = "application/x-www-form-urlencoded"
		case req.spec.JSONBody != nil:
			encoded, err := json.Marshal(req.spec.JSONBody)
			if err != nil {
				return nil, fmt.Errorf("编码 115 JSON 请求体失败：%w", err)
			}
			bodyReader = bytes.NewReader(encoded)
			contentType = "application/json"
		case req.spec.Body != nil:
			bodyReader = bytes.NewReader(req.spec.Body)
			contentType = req.spec.ContentType
		case req.spec.GetBody != nil:
			rc, err := req.spec.GetBody()
			if err != nil {
				return nil, fmt.Errorf("构造 115 请求体流失败：%w", err)
			}
			bodyReader = rc
			contentType = req.spec.ContentType
		case req.spec.BodyReader != nil:
			bodyReader = req.spec.BodyReader
			contentType = req.spec.ContentType
		}
		if req.spec.ContentType != "" {
			contentType = req.spec.ContentType
		}
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("创建 115 HTTP 请求失败：%w", err)
	}
	if contentType != "" {
		httpReq.Header.Set("Content-Type", contentType)
	}
	if req != nil {
		if req.spec.GetBody != nil {
			httpReq.GetBody = req.spec.GetBody
		}
		if req.spec.ContentLength > 0 {
			httpReq.ContentLength = req.spec.ContentLength
		}
		for k, vals := range req.spec.Headers {
			httpReq.Header.Del(k)
			for _, v := range vals {
				httpReq.Header.Add(k, v)
			}
		}
		if req.authToken != "" && httpReq.Header.Get("Authorization") == "" {
			httpReq.Header.Set("Authorization", "Bearer "+req.authToken)
		}
	}
	if httpReq.Header.Get("User-Agent") == "" {
		httpReq.Header.Set("User-Agent", DEFAULTUA)
	}
	return httpReq, nil
}

// executeRequest 执行单次 HTTP 请求
func (qe *QueueExecutor) executeRequest(req *QueuedRequest) (*cloudkit.Response, *RespBaseBool[json.RawMessage], []byte, error) {
	// 调用方取消等待后，实际请求可能仍在执行；直到 HTTP 结束才恢复复用。
	defer beginRequestDirectoryWrite(req.AccountID, req.URL, req.Request)()
	logQueuedRequestInput(req)

	method := req.Method
	if method == "" && req.Request != nil {
		method = req.Request.spec.Method
	}
	if method == "" {
		method = http.MethodGet
	}
	switch method {
	case http.MethodGet, http.MethodPost:
	default:
		return nil, nil, nil, fmt.Errorf("不支持的 HTTP 方法：%s", method)
	}

	reqCtx := req.Ctx
	if reqCtx == nil && req.Request != nil {
		reqCtx = req.Request.ctx
	}
	if reqCtx == nil {
		reqCtx = context.Background()
	}

	attemptCtx := reqCtx
	cancelGrace := func() {}
	if req.DispatchGraceTimeout > 0 {
		attemptCtx, cancelGrace = cloudkit.WithDispatchGrace(reqCtx, req.DispatchGraceTimeout)
	}
	defer cancelGrace()

	var timeout time.Duration
	if req.Request != nil {
		timeout = req.Request.timeout
	}
	cancelTimeout := func() {}
	if timeout > 0 {
		attemptCtx, cancelTimeout = context.WithTimeout(attemptCtx, timeout)
	}
	defer cancelTimeout()

	httpReq, err := buildOpenAPIHTTPRequest(attemptCtx, method, req.URL, req.Request)
	if err != nil {
		return nil, nil, nil, err
	}

	client := req.Client
	if client == nil {
		client = defaultFallbackCloudClient()
	}
	httpClient := *client.HTTPClient()
	// 超时已统一注入 attemptCtx，覆盖头读取与 Body 读取全过程，避免被客户端默认 Timeout 截断更长的单次请求。
	httpClient.Timeout = 0

	httpResp, err := httpClient.Do(httpReq)
	if err != nil {
		if httpResp != nil && httpResp.Body != nil {
			_ = httpResp.Body.Close()
		}
		return nil, nil, nil, err
	}
	defer httpResp.Body.Close()

	ckResp := &cloudkit.Response{
		StatusCode: httpResp.StatusCode,
		Header:     httpResp.Header.Clone(),
		Request:    httpReq,
	}
	retryAfter := cloudkit.ParseRetryAfter(httpResp.Header.Get("Retry-After"), time.Now())

	maxBytes := cloudkit.DefaultMaxResponseBytes
	if req.Request != nil && req.Request.maxResponseBytes > 0 {
		maxBytes = req.Request.maxResponseBytes
	}

	if isPreloadOperation(reqCtx) && (httpResp.StatusCode < http.StatusOK || httpResp.StatusCode >= http.StatusMultipleChoices) {
		// 保留业务拒绝码，禁止把 API 重定向响应当成一次签名成功。
		resBytes, _ := io.ReadAll(io.LimitReader(httpResp.Body, maxBytes))
		ckResp.Body = resBytes
		data := &RespBaseBool[json.RawMessage]{}
		_ = json.Unmarshal(resBytes, data)
		apiErr := playbackResponseError(httpResp.StatusCode, data)
		apiErr.RetryAfter = retryAfter
		return ckResp, data, nil, apiErr
	}
	if !req.Playback && httpResp.StatusCode == http.StatusUnauthorized {
		logQueuedResponseUnread(req, httpResp.StatusCode)
		return ckResp, nil, nil, &OpenAPIError{HTTPStatus: http.StatusUnauthorized, Message: "115 账号授权失败"}
	}

	limit := maxBytes + 1
	resBytes, ioErr := io.ReadAll(io.LimitReader(httpResp.Body, limit))
	if queuedRequestDetailsEnabled(req) {
		if ioErr != nil {
			logQueuedRequestText(req, "响应（部分，读取失败）", string(resBytes))
		} else {
			logQueuedRequestText(req, "响应", string(resBytes))
		}
	}
	if ioErr != nil {
		// 响应体损坏不能抹掉已收到的明确 HTTP 拒绝状态。
		if status := httpResp.StatusCode; req.Playback && status >= http.StatusBadRequest &&
			status < http.StatusInternalServerError && status != http.StatusRequestTimeout {
			apiErr := playbackResponseError(status, nil)
			apiErr.RetryAfter = retryAfter
			return ckResp, nil, nil, apiErr
		}
		return ckResp, nil, nil, ioErr
	}
	if int64(len(resBytes)) > maxBytes {
		return ckResp, nil, nil, fmt.Errorf("%w（限制 %s）", cloudkit.ErrResponseTooLarge, helpers.FormatBytes(maxBytes))
	}
	ckResp.Body = resBytes

	resp := &RespBaseBool[json.RawMessage]{}
	bodyErr := json.Unmarshal(resBytes, resp)
	if bodyErr != nil {
		// 兼容 state 为数字的响应
		respBase := &RespBase[json.RawMessage]{}
		if err := json.Unmarshal(resBytes, respBase); err != nil {
			if req.Playback && httpResp.StatusCode >= http.StatusBadRequest {
				apiErr := playbackResponseError(httpResp.StatusCode, nil)
				apiErr.RetryAfter = retryAfter
				return ckResp, nil, resBytes, apiErr
			}
			if !req.Playback && (httpResp.StatusCode < http.StatusOK || httpResp.StatusCode >= http.StatusMultipleChoices) {
				msg := "115 HTTP 请求未成功"
				if httpResp.StatusCode == http.StatusTooManyRequests {
					msg = "访问频率过高"
				}
				return ckResp, nil, resBytes, &OpenAPIError{
					HTTPStatus: httpResp.StatusCode,
					Message:    msg,
					RetryAfter: retryAfter,
				}
			}
			return ckResp, resp, resBytes, bodyErr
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
	if !req.Playback && (httpResp.StatusCode < http.StatusOK || httpResp.StatusCode >= http.StatusMultipleChoices) {
		code := rateLimitCodeFromResp(resp)
		if code == 0 {
			code = resp.Code
			if code == 0 {
				code = resp.Errno
			}
		}
		msg := "115 HTTP 请求未成功"
		if httpResp.StatusCode == http.StatusTooManyRequests {
			msg = "访问频率过高"
		}
		return ckResp, resp, resBytes, &OpenAPIError{
			Code:       code,
			HTTPStatus: httpResp.StatusCode,
			Message:    msg,
			RetryAfter: retryAfter,
		}
	}
	if req.Playback {
		if httpResp.StatusCode >= http.StatusBadRequest || !resp.State || resp.Code != 0 || resp.Errno != 0 {
			apiErr := playbackResponseError(httpResp.StatusCode, resp)
			apiErr.RetryAfter = retryAfter
			return ckResp, resp, resBytes, apiErr
		}
		return ckResp, resp, resBytes, nil
	}

	fields := parseResponseLogFields(resBytes)
	deletionAbsent := req.DeletionDetail && IsAlreadyDeleted(deletionDetailAbsenceError(resBytes,
		NewOpenAPIResponseError(resp.Code, resp.Errno, resp.Message, resp.Error, "115 文件详情未成功")))
	if deletionAbsent {
		fileID := ""
		if req.Request != nil {
			fileID = req.Request.spec.Query.Get("file_id")
		}
		helpers.V115Log.Infof("115 删除核验：确认目标已不存在，账号=%d，file_id=%.128q", req.AccountID, fileID)
	} else {
		state := strings.TrimSpace(string(fields.State))
		if state == "" || state == "null" {
			state = "unknown"
		}
		helpers.V115Log.Infof("队列执行 %s %s，账号=%d，HTTP=%d，state=%s，code=%v，errno=%v",
			method, requestLogEndpoint(req.URL), req.AccountID, httpResp.StatusCode, state, logResponseCode(fields.Code), logResponseCode(fields.Errno))
	}

	// 统一识别全部限流业务码（无论位于 Code 还是 Errno），返回可分类的 *OpenAPIError 并携带 Retry-After
	if rlCode := rateLimitCodeFromResp(resp); rlCode != 0 {
		helpers.V115Log.Warnf("检测到限流响应，账号=%d，错误码=%d", req.AccountID, rlCode)
		msg := resp.Message
		if msg == "" {
			msg = resp.Error
		}
		if msg == "" {
			msg = "访问频率过高"
		}
		return ckResp, resp, resBytes, &OpenAPIError{
			Code:       rlCode,
			Message:    msg,
			RetryAfter: retryAfter,
		}
	}

	// 检查错误码
	authCode := resp.Code
	if authCode == 0 {
		authCode = resp.Errno
	}
	switch authCode {
	case ACCESS_TOKEN_AUTH_FAIL, ACCESS_AUTH_INVALID, ACCESS_TOKEN_EXPIRY_CODE:
		helpers.V115Log.Warn("访问凭证已过期")
		return ckResp, resp, resBytes, NewOpenAPIError(authCode, "访问凭证（Token）过期")
	case REFRESH_TOKEN_INVALID:
		helpers.V115Log.Error("访问凭证无效，请重新登录")
		return ckResp, resp, resBytes, NewOpenAPIError(authCode, "访问凭证（Token）过期")
	}

	if isExplicitFalseState(fields.State) || resp.Code != 0 || resp.Errno != 0 {
		return ckResp, resp, resBytes, openAPIResponseError(resp.Code, resp.Errno, resp.Message, resp.Error, "115 开放平台请求失败")
	}

	return ckResp, resp, resBytes, nil
}

func logQueuedRequestInput(req *QueuedRequest) {
	if !queuedRequestDetailsEnabled(req) || req.Request == nil {
		return
	}
	query := req.Request.spec.Query.Encode()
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
	method := req.Method
	if method == "" {
		method = req.Request.spec.Method
	}
	if method == http.MethodGet {
		return
	}
	if len(req.Request.spec.FormBody) != 0 {
		logQueuedRequestText(req, "请求表单（编码）", req.Request.spec.FormBody.Encode())
		return
	}
	if req.Request.spec.JSONBody != nil {
		data, err := json.Marshal(req.Request.spec.JSONBody)
		if err != nil {
			helpers.V115Log.Debugf("115 %s %s，账号=%d，请求体 JSON 表示生成失败，原因=%q",
				method, requestLogEndpoint(req.URL), req.AccountID, helpers.SafeLogText(err.Error(), req.logSecrets...))
			return
		}
		logQueuedRequestText(req, "请求体（JSON 表示）", string(data))
		return
	}
	if req.Request.spec.Body != nil {
		logQueuedRequestText(req, "请求体", string(req.Request.spec.Body))
		return
	}
	if req.Request.spec.BodyReader != nil || req.Request.spec.GetBody != nil {
		helpers.V115Log.Debugf("115 %s %s，账号=%d，请求体未读取（流）", method, requestLogEndpoint(req.URL), req.AccountID)
	}
}

func queuedRequestDetailsEnabled(req *QueuedRequest) bool {
	return req != nil && !req.Playback && !req.DeletionDetail && !isPreloadOperation(req.Ctx) && helpers.ConfiguredLogLevel() == helpers.LogLevelDebug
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
	if req.Playback && qe.throttleManager.IsThrottledForAccount(req.AccountID) {
		qe.Unlock()
		replyRequestError(req, throttledPlaybackError(qe.throttleManager, req.AccountID))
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
	if qe == nil {
		return &StatsSnapshot{}
	}
	qe.RLock()
	stats := qe.stats
	qe.RUnlock()
	if stats == nil {
		return &StatsSnapshot{}
	}
	return stats.GetStats(duration)
}

// GetQPSLimit 返回当前配置的每秒请求上限（QPS）。
func (qe *QueueExecutor) GetQPSLimit() int {
	if qe == nil {
		return 1
	}
	qe.RLock()
	qps := qe.qpsConfig
	qe.RUnlock()
	return max(1, qps)
}

// GetThrottleStatus 获取限流状态
func (qe *QueueExecutor) GetThrottleStatus() ThrottleStatus {
	return qe.throttleManager.GetThrottleStatus()
}

// GetThrottleStatusForAccount 获取指定账号的限流状态
func (qe *QueueExecutor) GetThrottleStatusForAccount(accountID uint) ThrottleStatus {
	return qe.throttleManager.GetThrottleStatusForAccount(accountID)
}

// SetThrottledForTesting 手动设置限流状态（仅用于测试）
func (qe *QueueExecutor) SetThrottledForTesting(throttled bool) {
	if throttled {
		qe.throttleManager.MarkThrottled(qe.stats)
	} else {
		qe.throttleManager.ClearThrottled()
	}
}
