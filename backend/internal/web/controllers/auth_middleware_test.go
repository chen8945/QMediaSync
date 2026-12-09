package controllers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func TestAPIKeyLastUsedThrottleCoalescesConcurrentRequests(t *testing.T) {
	resetAPIKeyLastUsedThrottleForTest()
	t.Cleanup(resetAPIKeyLastUsedThrottleForTest)

	r, user, _, _ := setupAuthSecurityTest(t)

	var currentNano atomic.Int64
	baseTime := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	currentNano.Store(baseTime.UnixNano())
	defaultAPIKeyLastUsedThrottle.mu.Lock()
	defaultAPIKeyLastUsedThrottle.now = func() time.Time {
		return time.Unix(0, currentNano.Load())
	}
	defaultAPIKeyLastUsedThrottle.mu.Unlock()

	var bgTasks atomic.Int32
	setAuthBackgroundTaskRunnerForTest(t, func(fn func()) {
		bgTasks.Add(1)
		fn()
	})

	var dbUpdates atomic.Int32
	const cbName = "test:count_api_key_last_used_updates"
	if err := db.Db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement.Table == "api_keys" {
			dbUpdates.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Update().Remove(cbName) })

	apiKey1, rawKey1, err := models.CreateAPIKey(user.ID, "burst-key-1")
	if err != nil {
		t.Fatalf("创建 API Key 1 失败: %v", err)
	}
	apiKey2, rawKey2, err := models.CreateAPIKey(user.ID, "burst-key-2")
	if err != nil {
		t.Fatalf("创建 API Key 2 失败: %v", err)
	}

	// 高并发 100 次请求同一 API Key，仅首次触发 1 次后台更新与 DB UPDATE。
	const concurrency = 100
	start := make(chan struct{})
	var wg sync.WaitGroup
	var statusFailures atomic.Int32
	for range concurrency {
		wg.Go(func() {
			<-start
			req := httptest.NewRequest(http.MethodPost, "/protected", nil)
			req.Header.Set(apiKeyHeaderName, rawKey1)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				statusFailures.Add(1)
			}
		})
	}
	close(start)
	wg.Wait()

	if failed := statusFailures.Load(); failed != 0 {
		t.Fatalf("并发 API Key 请求存在 %d 次失败", failed)
	}
	if got := bgTasks.Load(); got != 1 {
		t.Fatalf("100 次并发请求同一 API Key 触发后台任务 %d 次，期望 1 次", got)
	}
	if got := dbUpdates.Load(); got != 1 {
		t.Fatalf("100 次并发请求同一 API Key 触发 DB UPDATE %d 次，期望 1 次", got)
	}
	var updated1 models.ApiKey
	if err := db.Db.First(&updated1, apiKey1.ID).Error; err != nil {
		t.Fatalf("读取 API Key 1 失败: %v", err)
	}
	if updated1.LastUsedAt == 0 {
		t.Fatal("首次使用 API Key 后 last_used_at 应立即更新")
	}

	// 29 秒内仍在 30s 窗口中，不重复写库。
	currentNano.Store(baseTime.Add(29 * time.Second).UnixNano())
	req := httptest.NewRequest(http.MethodPost, "/protected", nil)
	req.Header.Set(apiKeyHeaderName, rawKey1)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("窗口内重复请求 HTTP = %d, want 200", w.Code)
	}
	if got := dbUpdates.Load(); got != 1 {
		t.Fatalf("30s 窗口内不应再次触发 DB UPDATE，实际=%d", got)
	}

	// 超过 30s 窗口后再次请求，应正常触发第 2 次更新。
	currentNano.Store(baseTime.Add(apiKeyLastUsedThrottleWindow).UnixNano())
	req = httptest.NewRequest(http.MethodPost, "/protected", nil)
	req.Header.Set(apiKeyHeaderName, rawKey1)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("过窗请求 HTTP = %d, want 200", w.Code)
	}
	if got := bgTasks.Load(); got != 2 || dbUpdates.Load() != 2 {
		t.Fatalf("超过 30s 窗口后应再次更新：bgTasks=%d dbUpdates=%d", bgTasks.Load(), dbUpdates.Load())
	}

	// 另一把不同 API Key 首次使用应独立立即更新，不受第一把 Key 节流影响。
	req = httptest.NewRequest(http.MethodPost, "/protected", nil)
	req.Header.Set(apiKeyHeaderName, rawKey2)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("第二把 API Key 请求 HTTP = %d, want 200", w.Code)
	}
	if got := bgTasks.Load(); got != 3 || dbUpdates.Load() != 3 {
		t.Fatalf("不同 API Key 应独立更新：bgTasks=%d dbUpdates=%d", bgTasks.Load(), dbUpdates.Load())
	}
	var updated2 models.ApiKey
	if err := db.Db.First(&updated2, apiKey2.ID).Error; err != nil {
		t.Fatalf("读取 API Key 2 失败: %v", err)
	}
	if updated2.LastUsedAt == 0 {
		t.Fatal("第二把 API Key 首次使用后 last_used_at 应立即更新")
	}
}

func TestAPIKeyLastUsedThrottleBoundsMemoryAndZeroAllocHotPath(t *testing.T) {
	throttle := newAPIKeyLastUsedThrottle(30 * time.Second)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	throttle.now = func() time.Time { return now }

	if !throttle.allow(1, "hash-1") {
		t.Fatal("首次调用应放行")
	}
	allocs := testing.AllocsPerRun(200, func() {
		if throttle.allow(1, "hash-1") {
			t.Fatal("窗口内重复调用不应放行")
		}
	})
	if allocs != 0 {
		t.Fatalf("节流命中热路径期望 0 allocs，实际 %.2f", allocs)
	}

	// 模拟时钟回拨不应导致长期锁死更新。
	now = now.Add(-5 * time.Minute)
	if !throttle.allow(1, "hash-1") {
		t.Fatal("时钟回拨后应允许刷新时间基准并放行")
	}

	// 超过容量上限时清理陈旧或超限条目，防止 map 无界增长。
	for i := range apiKeyLastUsedThrottleMaxEntries + 50 {
		id := uint(i + 10)
		throttle.allow(id, fmt.Sprintf("hash-%d", id))
	}
	throttle.mu.RLock()
	size := len(throttle.entries)
	throttle.mu.RUnlock()
	if size > apiKeyLastUsedThrottleMaxEntries {
		t.Fatalf("节流器条目数 %d 超出上限 %d", size, apiKeyLastUsedThrottleMaxEntries)
	}

	// 测试重置辅助清空全部状态。
	resetAPIKeyLastUsedThrottleForTest()
	defaultAPIKeyLastUsedThrottle.allow(99, "hash-99")
	resetAPIKeyLastUsedThrottleForTest()
	defaultAPIKeyLastUsedThrottle.mu.RLock()
	defaultSize := len(defaultAPIKeyLastUsedThrottle.entries)
	defaultAPIKeyLastUsedThrottle.mu.RUnlock()
	if defaultSize != 0 {
		t.Fatalf("resetAPIKeyLastUsedThrottleForTest 未清空条目：size=%d", defaultSize)
	}
}
