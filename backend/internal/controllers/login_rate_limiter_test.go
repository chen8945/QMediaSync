package controllers

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/helpers"
)

func TestLoginRateLimiterLocksByIPAndUsername(t *testing.T) {
	limiter := NewLoginRateLimiter(3, time.Minute, time.Minute)
	ip := "127.0.0.1"
	username := "admin"

	for i := range 3 {
		if allowed, _ := limiter.Allow(ip, username); !allowed {
			t.Fatalf("第 %d 次失败前不应被锁定", i+1)
		}
		limiter.RecordFailure(ip, username, "password_mismatch")
	}
	if allowed, wait := limiter.Allow(ip, username); allowed || wait <= 0 {
		t.Fatalf("达到阈值后应被锁定，allowed=%v wait=%v", allowed, wait)
	}

	if allowed, _ := limiter.Allow(ip, "other"); !allowed {
		t.Fatalf("不同用户名不应共享锁定")
	}
	if allowed, _ := limiter.Allow("127.0.0.2", username); !allowed {
		t.Fatalf("不同 IP 不应共享锁定")
	}

	limiter.Reset(ip, username)
	if allowed, _ := limiter.Allow(ip, username); !allowed {
		t.Fatalf("Reset 后应允许登录")
	}
}

func TestLoginRateLimiterFailureLogUsesReadableChineseFields(t *testing.T) {
	var logBuf bytes.Buffer
	originalLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	t.Cleanup(func() {
		helpers.AppLogger = originalLogger
	})

	limiter := NewLoginRateLimiter(2, time.Minute, time.Minute)
	limiter.RecordFailure("127.0.0.1", "admin", "password_or_user_invalid")

	logText := logBuf.String()
	if !strings.Contains(logText, "reason=用户名或密码错误") {
		t.Fatalf("登录失败日志原因应使用中文，实际日志：%s", logText)
	}
	if !strings.Contains(logText, "locked_until=未锁定") {
		t.Fatalf("未锁定时 locked_until 应显示为未锁定，实际日志：%s", logText)
	}
	if strings.Contains(logText, "0001-01-01T00:00:00Z") {
		t.Fatalf("未锁定时不应输出零值时间，实际日志：%s", logText)
	}
}

type rateLimiterLockCheckingWriter struct {
	t       *testing.T
	limiter *LoginRateLimiter
}

func (w rateLimiterLockCheckingWriter) Write(p []byte) (int, error) {
	if !w.limiter.mu.TryLock() {
		w.t.Error("登录限流写日志时仍持有互斥锁")
	} else {
		w.limiter.mu.Unlock()
	}
	return len(p), nil
}

func TestLoginRateLimiterLogsOutsideLockAndBoundsEntries(t *testing.T) {
	limiter := NewLoginRateLimiter(3, time.Minute, time.Minute)
	limiter.maxEntries = 4

	originalLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.MultiWriter(io.Discard, rateLimiterLockCheckingWriter{t: t, limiter: limiter}), "", 0)}
	t.Cleanup(func() {
		helpers.AppLogger = originalLogger
	})

	for i := range 10 {
		ip := fmt.Sprintf("10.0.0.%d", i)
		user := fmt.Sprintf("user-%d", i)
		limiter.RecordFailure(ip, user, "password_or_user_invalid")
	}
	limiter.mu.Lock()
	entryCount := len(limiter.entries)
	userEntryCount := len(limiter.userEntries)
	limiter.mu.Unlock()
	if entryCount > 4 || userEntryCount > 4 {
		t.Fatalf("限流条目未受容量上限控制：entries=%d userEntries=%d", entryCount, userEntryCount)
	}
}

func TestLoginRateLimiterUsernameCrossIPFallbackBlocksDistributedBruteForce(t *testing.T) {
	originalLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		helpers.AppLogger = originalLogger
	})

	limiter := NewLoginRateLimiter(3, time.Minute, time.Minute)
	// max(3*4, 20) == 20
	for i := range 20 {
		ip := fmt.Sprintf("192.0.2.%d", i+1)
		if allowed, _ := limiter.Allow(ip, "admin"); !allowed {
			t.Fatalf("第 %d 个不同 IP 在达到跨 IP 阈值前不应被锁定", i+1)
		}
		limiter.RecordFailure(ip, "admin", "password_or_user_invalid")
	}
	if allowed, wait := limiter.Allow("198.51.100.99", "admin"); allowed || wait <= 0 {
		t.Fatalf("达到跨 IP 用户名阈值后新 IP 应被锁定，allowed=%v wait=%v", allowed, wait)
	}
	if allowed, _ := limiter.Allow("198.51.100.99", "other-user"); !allowed {
		t.Fatalf("不同用户名不应受分布式锁定影响")
	}
}

func TestLoginRateLimiterEvictionPreservesActivelyLockedEntries(t *testing.T) {
	originalLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		helpers.AppLogger = originalLogger
	})

	t.Run("随机未锁定用户名洪泛不能驱逐已锁定的单IP与跨IP条目", func(t *testing.T) {
		limiter := NewLoginRateLimiter(2, 15*time.Minute, 15*time.Minute)
		limiter.maxEntries = 4

		// 1. 先在 l.entries 中锁定 (192.0.2.1, admin)
		for range 2 {
			limiter.RecordFailure("192.0.2.1", "admin", "password_or_user_invalid")
		}
		if allowed, wait := limiter.Allow("192.0.2.1", "admin"); allowed || wait <= 0 {
			t.Fatalf("admin 在单 IP 达到阈值后应处于锁定状态：allowed=%v wait=%v", allowed, wait)
		}

		// 2. 继续用不同 IP 触发 admin 的跨 IP 用户名锁定 (l.userEntries["admin"])
		for i := range 18 {
			limiter.RecordFailure(fmt.Sprintf("192.0.2.%d", i+2), "admin", "password_or_user_invalid")
		}
		if allowed, wait := limiter.Allow("198.51.100.88", "admin"); allowed || wait <= 0 {
			t.Fatalf("admin 达到跨 IP 阈值后应在 userEntries 中处于锁定状态：allowed=%v wait=%v", allowed, wait)
		}

		// 3. 洪泛远超 maxEntries 的随机未锁定用户名（每次只失败 1 次，不会锁定）
		for i := range 32 {
			limiter.RecordFailure(fmt.Sprintf("203.0.113.%d", i+1), fmt.Sprintf("flood-user-%d", i), "password_or_user_invalid")
		}

		// 验证单 IP 锁定与跨 IP 用户名锁定都未被驱逐，且表大小仍受 maxEntries 限制
		limiter.mu.Lock()
		entryCount := len(limiter.entries)
		userEntryCount := len(limiter.userEntries)
		_, hasIPEntry := limiter.entries[loginRateLimitKey("192.0.2.1", "admin")]
		_, hasUserEntry := limiter.userEntries[loginUsernameRateLimitKey("admin")]
		limiter.mu.Unlock()

		if entryCount > limiter.maxEntries || userEntryCount > limiter.maxEntries {
			t.Fatalf("容量上限未生效：entries=%d userEntries=%d max=%d", entryCount, userEntryCount, limiter.maxEntries)
		}
		if !hasIPEntry {
			t.Fatal("已锁定的 IP+用户名条目被随机未锁定用户名洪泛驱逐")
		}
		if !hasUserEntry {
			t.Fatal("已锁定的跨 IP 用户名条目被随机未锁定用户名洪泛驱逐")
		}
		if allowed, wait := limiter.Allow("192.0.2.1", "admin"); allowed || wait <= 0 {
			t.Fatalf("洪泛后 admin 单 IP 仍应保持锁定：allowed=%v wait=%v", allowed, wait)
		}
		if allowed, wait := limiter.Allow("198.51.100.88", "admin"); allowed || wait <= 0 {
			t.Fatalf("洪泛后 admin 跨 IP 仍应保持锁定：allowed=%v wait=%v", allowed, wait)
		}
	})

	t.Run("全部条目均处于活跃锁定时优先驱逐最早解锁的条目", func(t *testing.T) {
		now := time.Now()
		m := map[string]*loginRateLimitEntry{
			"later":    {Count: 5, FirstSeen: now.Add(-5 * time.Minute), LastSeen: now.Add(-4 * time.Minute), LockedUntil: now.Add(10 * time.Minute)},
			"earliest": {Count: 5, FirstSeen: now.Add(-1 * time.Minute), LastSeen: now, LockedUntil: now.Add(2 * time.Minute)},
			"middle":   {Count: 5, FirstSeen: now.Add(-3 * time.Minute), LastSeen: now.Add(-2 * time.Minute), LockedUntil: now.Add(5 * time.Minute)},
		}
		evictLoginEntryMapLocked(m, now, 15*time.Minute, 3)
		if len(m) != 2 {
			t.Fatalf("驱逐后条目数 = %d，期望 2", len(m))
		}
		if _, exists := m["earliest"]; exists {
			t.Fatal("全部锁定时应优先驱逐最早解锁的条目 earliest")
		}
		if _, okLater := m["later"]; !okLater {
			t.Fatal("剩余较晚解锁条目 later 不应被驱逐")
		}
		if _, okMiddle := m["middle"]; !okMiddle {
			t.Fatal("剩余较晚解锁条目 middle 不应被驱逐")
		}
	})
}
