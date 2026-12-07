package cloudkit

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxRetryAfterSeconds = int64(math.MaxInt64 / int64(time.Second))

// UpstreamError 统一描述上游 HTTP 或业务错误，便于重试和限流决策读取状态码、业务码与退避时间。
type UpstreamError interface {
	error
	HTTPStatusCode() int
	UpstreamCode() int
	IsRateLimited() bool
	RetryAfterDuration() time.Duration
}

// HTTPStatusError 表示上游返回非 2xx HTTP 状态码，并实现 UpstreamError。
// Error() 仅输出状态码与状态文本，避免把可能含凭据的响应正文写入普通日志。
type HTTPStatusError struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	RetryAfter time.Duration
}

// Error 返回不包含响应正文的 HTTP 状态错误描述。
func (e *HTTPStatusError) Error() string {
	if e == nil {
		return ""
	}
	if text := http.StatusText(e.StatusCode); text != "" {
		return fmt.Sprintf("HTTP 请求失败：%d %s", e.StatusCode, text)
	}
	return fmt.Sprintf("HTTP 请求失败：%d", e.StatusCode)
}

// HTTPStatusCode 返回上游响应的 HTTP 状态码。
func (e *HTTPStatusError) HTTPStatusCode() int {
	if e == nil {
		return 0
	}
	return e.StatusCode
}

// UpstreamCode 返回上游业务错误码；纯 HTTP 状态错误固定返回 0。
func (e *HTTPStatusError) UpstreamCode() int {
	return 0
}

// IsRateLimited 判断是否为 HTTP 429 限流响应。
func (e *HTTPStatusError) IsRateLimited() bool {
	return e != nil && e.StatusCode == http.StatusTooManyRequests
}

// RetryAfterDuration 返回响应头解析得到的退避等待时间。
func (e *HTTPStatusError) RetryAfterDuration() time.Duration {
	if e == nil {
		return 0
	}
	return e.RetryAfter
}

// ParseRetryAfter 解析 HTTP Retry-After 响应头，支持整数秒（带溢出保护）和 HTTP-date。
// 无法解析、非正数、已过期或超出 time.Duration 表示范围的值均返回 0。
func ParseRetryAfter(header string, now time.Time) time.Duration {
	value := strings.TrimSpace(header)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds > 0 && seconds <= maxRetryAfterSeconds {
			return time.Duration(seconds) * time.Second
		}
		return 0
	}
	if deadline, err := http.ParseTime(value); err == nil {
		if now.IsZero() {
			now = time.Now()
		}
		if deadline.After(now) {
			if d := deadline.Sub(now); d > 0 && d < math.MaxInt64 {
				return d
			}
		}
	}
	return 0
}

// WithDispatchGrace 为已进入执行阶段的请求提供有界取消宽限。
// 父 ctx 取消或超时后，返回的子上下文在 grace 时长内仍保持活跃，让已发往上游的请求有机会收完响应；
// 若 grace <= 0，直接返回原 ctx（nil 时退回 context.Background()）和空取消函数。
// 调用方必须在请求结束后通过 defer 调用返回的 CancelFunc 释放监听与定时器。
func WithDispatchGrace(ctx context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if grace <= 0 {
		return ctx, func() {}
	}
	detachedCtx, cancelDetached := context.WithCancel(context.WithoutCancel(ctx))
	var (
		mu       sync.Mutex
		finished bool
		timer    *time.Timer
	)
	stopAfter := context.AfterFunc(ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		if finished {
			return
		}
		timer = time.AfterFunc(grace, cancelDetached)
	})
	return detachedCtx, func() {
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
	}
}
