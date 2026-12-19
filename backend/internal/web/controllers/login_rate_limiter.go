package controllers

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
)

const (
	loginFailureLimit          = 5
	loginFailureWindow         = 15 * time.Minute
	loginLockDuration          = 15 * time.Minute
	maxLoginRateLimitEntries   = 4096
	minLoginUsernameFallback   = 20
	loginUsernameFallbackScale = 4
)

type loginRateLimitEntry struct {
	Count       int
	FirstSeen   time.Time
	LastSeen    time.Time
	LockedUntil time.Time
	LastReason  string
}

type LoginRateLimiter struct {
	mu           sync.Mutex
	limit        int
	window       time.Duration
	lockDuration time.Duration
	maxEntries   int
	entries      map[string]*loginRateLimitEntry
	userEntries  map[string]*loginRateLimitEntry
}

func NewLoginRateLimiter(limit int, window time.Duration, lockDuration time.Duration) *LoginRateLimiter {
	return &LoginRateLimiter{
		limit:        limit,
		window:       window,
		lockDuration: lockDuration,
		maxEntries:   maxLoginRateLimitEntries,
		entries:      make(map[string]*loginRateLimitEntry),
		userEntries:  make(map[string]*loginRateLimitEntry),
	}
}

var defaultLoginRateLimiter = NewLoginRateLimiter(loginFailureLimit, loginFailureWindow, loginLockDuration)

func loginRateLimitKey(ip string, username string) string {
	return strings.TrimSpace(ip) + "\x00" + strings.ToLower(strings.TrimSpace(username))
}

func loginUsernameRateLimitKey(username string) string {
	return strings.ToLower(strings.TrimSpace(username))
}

func (l *LoginRateLimiter) usernameFallbackLimit() int {
	return max(l.limit*loginUsernameFallbackScale, minLoginUsernameFallback)
}

func isLoginEntryActivelyLocked(entry *loginRateLimitEntry, now time.Time) bool {
	return entry != nil && !entry.LockedUntil.IsZero() && now.Before(entry.LockedUntil)
}

func isLoginEntryExpired(entry *loginRateLimitEntry, now time.Time, window time.Duration) bool {
	if entry == nil {
		return true
	}
	if isLoginEntryActivelyLocked(entry, now) {
		return false
	}
	return now.Sub(entry.FirstSeen) > window
}

func evictLoginEntryMapLocked(m map[string]*loginRateLimitEntry, now time.Time, window time.Duration, maxEntries int) {
	if maxEntries <= 0 {
		maxEntries = maxLoginRateLimitEntries
	}
	if len(m) >= maxEntries {
		for k, entry := range m {
			if isLoginEntryExpired(entry, now, window) {
				delete(m, k)
			}
		}
	}
	for len(m) >= maxEntries {
		var victimKey string
		var oldestSeen time.Time
		foundUnlocked := false

		var lockedVictimKey string
		var earliestUnlock time.Time
		foundLocked := false

		for k, entry := range m {
			if !isLoginEntryActivelyLocked(entry, now) {
				var seen time.Time
				if entry != nil {
					seen = entry.LastSeen
					if seen.IsZero() {
						seen = entry.FirstSeen
					}
				}
				if !foundUnlocked || seen.Before(oldestSeen) {
					victimKey = k
					oldestSeen = seen
					foundUnlocked = true
				}
				continue
			}
			if !foundLocked || entry.LockedUntil.Before(earliestUnlock) {
				lockedVictimKey = k
				earliestUnlock = entry.LockedUntil
				foundLocked = true
			}
		}
		if foundUnlocked {
			delete(m, victimKey)
			continue
		}
		if foundLocked {
			delete(m, lockedVictimKey)
			continue
		}
		break
	}
}

func loginFailureReasonText(reason string) string {
	switch reason {
	case "password_or_user_invalid":
		return "用户名或密码错误"
	case "totp_invalid":
		return "动态验证码错误"
	default:
		if strings.TrimSpace(reason) == "" {
			return "未知原因"
		}
		return reason
	}
}

func loginLockedUntilText(lockedUntil time.Time) string {
	if lockedUntil.IsZero() {
		return "未锁定"
	}
	return lockedUntil.Format(time.RFC3339)
}

func (l *LoginRateLimiter) Allow(ip string, username string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	key := loginRateLimitKey(ip, username)
	if entry, ok := l.entries[key]; ok {
		if !entry.LockedUntil.IsZero() && now.Before(entry.LockedUntil) {
			return false, time.Until(entry.LockedUntil).Round(time.Second)
		}
		if now.Sub(entry.FirstSeen) > l.window {
			delete(l.entries, key)
		}
	}

	if userKey := loginUsernameRateLimitKey(username); userKey != "" {
		if entry, ok := l.userEntries[userKey]; ok {
			if !entry.LockedUntil.IsZero() && now.Before(entry.LockedUntil) {
				return false, time.Until(entry.LockedUntil).Round(time.Second)
			}
			if now.Sub(entry.FirstSeen) > l.window {
				delete(l.userEntries, userKey)
			}
		}
	}
	return true, 0
}

func (l *LoginRateLimiter) RecordFailure(ip string, username string, reason string) {
	now := time.Now()
	key := loginRateLimitKey(ip, username)
	userKey := loginUsernameRateLimitKey(username)

	l.mu.Lock()
	if l.entries == nil {
		l.entries = make(map[string]*loginRateLimitEntry)
	}
	if l.userEntries == nil {
		l.userEntries = make(map[string]*loginRateLimitEntry)
	}
	entry, ok := l.entries[key]
	if !ok || isLoginEntryExpired(entry, now, l.window) {
		if !ok {
			evictLoginEntryMapLocked(l.entries, now, l.window, l.maxEntries)
		}
		entry = &loginRateLimitEntry{FirstSeen: now}
		l.entries[key] = entry
	}
	entry.Count++
	entry.LastSeen = now
	entry.LastReason = reason
	if entry.Count >= l.limit {
		entry.LockedUntil = now.Add(l.lockDuration)
	}
	failCount := entry.Count
	lockedUntil := entry.LockedUntil

	if userKey != "" {
		uEntry, uOK := l.userEntries[userKey]
		if !uOK || isLoginEntryExpired(uEntry, now, l.window) {
			if !uOK {
				evictLoginEntryMapLocked(l.userEntries, now, l.window, l.maxEntries)
			}
			uEntry = &loginRateLimitEntry{FirstSeen: now}
			l.userEntries[userKey] = uEntry
		}
		uEntry.Count++
		uEntry.LastSeen = now
		uEntry.LastReason = reason
		if uEntry.Count >= l.usernameFallbackLimit() {
			uEntry.LockedUntil = now.Add(l.lockDuration)
		}
		if uEntry.LockedUntil.After(lockedUntil) {
			lockedUntil = uEntry.LockedUntil
		}
	}
	l.mu.Unlock()

	if helpers.AppLogger != nil {
		helpers.AppLogger.Warnf(
			"登录失败：ip=%s username=%s reason=%s count=%d locked_until=%s",
			ip,
			username,
			loginFailureReasonText(reason),
			failCount,
			loginLockedUntilText(lockedUntil),
		)
	}
}

func (l *LoginRateLimiter) Reset(ip string, username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, loginRateLimitKey(ip, username))
	if userKey := loginUsernameRateLimitKey(username); userKey != "" {
		delete(l.userEntries, userKey)
	}
}

func writeLoginRateLimited(c *gin.Context, wait time.Duration) {
	seconds := max(1, int((wait+time.Second-1)/time.Second))
	c.Header("Retry-After", strconv.Itoa(seconds))
	c.Header("Cache-Control", "no-store, private")
	httpapi.Failure(c, http.StatusTooManyRequests, httpapi.Error{Code: "RATE_LIMITED", Message: fmt.Sprintf("请求过于频繁，请 %s后再试", helpers.FormatDuration(time.Duration(seconds)*time.Second))})
}
