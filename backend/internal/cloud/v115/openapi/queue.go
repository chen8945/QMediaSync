package v115open

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"qmediasync/internal/cloudkit"
)

const (
	queuedRequestPending int32 = iota
	queuedRequestDispatched
	queuedRequestCanceled
)

const defaultRecentRequestLogSize = 128

// QueuedRequest 队列中的请求
type QueuedRequest struct {
	DeletionDetail bool // 删除核验详情请求。
	// 请求的 URL
	URL string
	// HTTP 方法（GET/POST）
	Method string
	// 执行 HTTP 请求所使用的 cloudkit 客户端
	Client *cloudkit.Client
	// 无状态请求模板（每次尝试独立构造 *http.Request）
	Request *openAPIRequest
	// 是否绕过速率限制（播放请求等）
	BypassRateLimit bool
	// 播放编排请求遇到限流立即返回，并省略响应体日志。
	Playback bool
	// 本地账号 ID，用于按账号隔离限流冷却与关联日志，不包含凭据。
	AccountID uint
	// 响应数据接收通道
	ResponseChan chan *RequestResponse
	// 创建时间
	CreatedAt time.Time
	// 上下文
	Ctx context.Context
	// 排队结束后、发送 HTTP 前核验；不能在回调中等待同一队列请求。
	BeforeSend func() error
	// 已派发到 HTTP 执行阶段后收到调用方取消时，继续等待响应完成的有界宽限。
	DispatchGraceTimeout time.Duration
	// 请求局部凭据副本，仅供诊断；入队后不再修改。
	logSecrets []string
	// 协调调用方取消与执行器派发，避免请求在即将发送 HTTP 前后丢失已轮换的凭据。
	dispatchState atomic.Int32
}

func (r *QueuedRequest) claimDispatch() bool {
	return r.dispatchState.CompareAndSwap(queuedRequestPending, queuedRequestDispatched)
}

func (r *QueuedRequest) cancelBeforeDispatch() bool {
	return r.dispatchState.CompareAndSwap(queuedRequestPending, queuedRequestCanceled)
}

// RequestResponse 请求响应
type RequestResponse struct {
	Response  *cloudkit.Response
	RespData  *RespBaseBool[json.RawMessage]
	RespBytes []byte
	Error     error
	// 响应耗时（毫秒）
	Duration int64
	// 是否是限流响应
	IsThrottled bool
}

type statsTimeBucket struct {
	slot          int64
	count         int64
	throttled     int64
	totalDuration int64
}

// RequestStats 请求统计数据，采用固定容量环形缓冲与轻量时间桶计数，避免长驻进程内存增长。
type RequestStats struct {
	sync.RWMutex
	// 请求计数
	TotalRequests int64 // 总请求数
	// 限流相关
	ThrottledCount      int64         // 限流次数
	ThrottledStartTime  time.Time     // 最后一次限流开始时间
	ThrottledWaitTime   time.Duration // 本次限流等待时间
	LastThrottleTime    time.Time     // 最后一次触发限流的时间
	ThrottleRecoverTime time.Time     // 限流恢复时间
	// 最近详细请求日志环形缓冲（默认 128 条）
	MaxRecords  int
	recent      []RequestLogEntry
	recentHead  int
	recentCount int
	// 轻量时间桶环形计数器（100ms / 1s / 1m），固定内存精确统计 QPS/QPM/QPH 与窗口均值
	decisecBuckets [10]statsTimeBucket
	secBuckets     [60]statsTimeBucket
	minBuckets     [60]statsTimeBucket
}

// RequestLogEntry 请求日志条目
type RequestLogEntry struct {
	Timestamp   time.Time // 请求时间
	Duration    int64     // 响应时间（毫秒）
	IsThrottled bool      // 是否限流
	URL         string    // 请求 URL
	Method      string    // 请求方法
}

// NewRequestStats 创建新的请求统计（默认保留最近 128 条详细记录）。
func NewRequestStats(maxRecords int) *RequestStats {
	if maxRecords <= 0 {
		maxRecords = defaultRecentRequestLogSize
	}
	return &RequestStats{
		MaxRecords: maxRecords,
		recent:     make([]RequestLogEntry, maxRecords),
	}
}

func recordStatsBucket(buckets []statsTimeBucket, slot int64, duration int64, isThrottled bool) {
	idx := int(slot % int64(len(buckets)))
	if idx < 0 {
		idx += len(buckets)
	}
	b := &buckets[idx]
	if b.slot > slot {
		return
	}
	if b.slot != slot {
		*b = statsTimeBucket{slot: slot}
	}
	b.count++
	b.totalDuration += duration
	if isThrottled {
		b.throttled++
	}
}

func sumStatsBuckets(buckets []statsTimeBucket, cutoffSlot, nowSlot int64) (count, throttled, totalDuration int64) {
	for i := range buckets {
		b := &buckets[i]
		if b.slot > cutoffSlot && b.slot <= nowSlot {
			count += b.count
			throttled += b.throttled
			totalDuration += b.totalDuration
		}
	}
	return count, throttled, totalDuration
}

// RecordRequest 记录一个请求（固定内存写入，不触发切片扩容或底层数组泄漏）。
func (s *RequestStats) RecordRequest(entry RequestLogEntry) {
	s.Lock()
	defer s.Unlock()

	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now()
	}

	s.TotalRequests++

	// 写入固定容量环形缓冲
	if len(s.recent) > 0 {
		s.recent[s.recentHead] = entry
		s.recentHead = (s.recentHead + 1) % len(s.recent)
		if s.recentCount < len(s.recent) {
			s.recentCount++
		}
	}

	// 写入轻量时间桶
	ts := entry.Timestamp
	recordStatsBucket(s.decisecBuckets[:], ts.UnixMilli()/100, entry.Duration, entry.IsThrottled)
	recordStatsBucket(s.secBuckets[:], ts.Unix(), entry.Duration, entry.IsThrottled)
	recordStatsBucket(s.minBuckets[:], ts.Unix()/60, entry.Duration, entry.IsThrottled)

	// 记录限流统计
	if entry.IsThrottled {
		s.ThrottledCount++
		s.LastThrottleTime = entry.Timestamp
	}
}

// RecentEntries 返回按时间顺序排列的最近详细请求日志副本（最多 MaxRecords 条）。
func (s *RequestStats) RecentEntries() []RequestLogEntry {
	s.RLock()
	defer s.RUnlock()

	if s.recentCount == 0 || len(s.recent) == 0 {
		return nil
	}
	out := make([]RequestLogEntry, s.recentCount)
	start := 0
	if s.recentCount == len(s.recent) {
		start = s.recentHead
	}
	for i := range s.recentCount {
		out[i] = s.recent[(start+i)%len(s.recent)]
	}
	return out
}

// RecordThrottle 记录限流事件
func (s *RequestStats) RecordThrottle(startTime time.Time, waitTime time.Duration) {
	s.Lock()
	defer s.Unlock()

	s.ThrottledStartTime = startTime
	s.ThrottledWaitTime = waitTime
	s.ThrottleRecoverTime = time.Now()
}

// GetStats 获取统计数据
func (s *RequestStats) GetStats(duration time.Duration) *StatsSnapshot {
	s.RLock()
	defer s.RUnlock()

	now := time.Now()
	nowDecisec := now.UnixMilli() / 100
	nowSec := now.Unix()
	nowMin := nowSec / 60

	qpsCount, _, _ := sumStatsBuckets(s.decisecBuckets[:], nowDecisec-int64(len(s.decisecBuckets)), nowDecisec)
	qpmCount, _, _ := sumStatsBuckets(s.secBuckets[:], nowSec-int64(len(s.secBuckets)), nowSec)
	qphCount, _, _ := sumStatsBuckets(s.minBuckets[:], nowMin-int64(len(s.minBuckets)), nowMin)

	var (
		windowCount     int64
		throttledCount  int64
		totalDuration   int64
		avgResponseTime int64
	)

	switch {
	case duration <= 0:
	case duration <= time.Second:
		slots := min(max(int64((duration+99*time.Millisecond)/(100*time.Millisecond)), 1), int64(len(s.decisecBuckets)))
		windowCount, throttledCount, totalDuration = sumStatsBuckets(s.decisecBuckets[:], nowDecisec-slots, nowDecisec)
	case duration <= time.Minute:
		slots := min(max(int64((duration+time.Second-1)/time.Second), 1), int64(len(s.secBuckets)))
		windowCount, throttledCount, totalDuration = sumStatsBuckets(s.secBuckets[:], nowSec-slots, nowSec)
	default:
		slots := min(max(int64((duration+time.Minute-1)/time.Minute), 1), int64(len(s.minBuckets)))
		windowCount, throttledCount, totalDuration = sumStatsBuckets(s.minBuckets[:], nowMin-slots, nowMin)
	}

	if windowCount > 0 {
		avgResponseTime = totalDuration / windowCount
	}

	var lastThrottleTime *time.Time
	if !s.LastThrottleTime.IsZero() {
		ts := s.LastThrottleTime
		lastThrottleTime = &ts
	}
	recoverTime := s.ThrottleRecoverTime

	return &StatsSnapshot{
		TotalRequests:       s.TotalRequests,
		QPSCount:            qpsCount,
		QPMCount:            qpmCount,
		QPHCount:            qphCount,
		ThrottledCount:      throttledCount,
		AvgResponseTime:     avgResponseTime,
		LastThrottleTime:    lastThrottleTime,
		ThrottledWaitTime:   s.ThrottledWaitTime,
		ThrottleRecoverTime: &recoverTime,
	}
}

// StatsSnapshot 统计数据快照
type StatsSnapshot struct {
	TotalRequests       int64         // 总请求数
	QPSCount            int64         // 最近 1 秒请求数
	QPMCount            int64         // 最近 1 分钟请求数
	QPHCount            int64         // 最近 1 小时请求数
	ThrottledCount      int64         // 限流总次数
	AvgResponseTime     int64         // 平均响应时间（毫秒）
	LastThrottleTime    *time.Time    // 最后一次限流时间
	ThrottledWaitTime   time.Duration // 本次限流等待时间
	ThrottleRecoverTime *time.Time    // 限流恢复时间
}
