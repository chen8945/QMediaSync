package v115open

import (
	"context"
	"sync"
	"time"

	"qmediasync/internal/helpers"
)

const maxThrottleRetryAfter = 10 * time.Minute

// throttleBackoffMultipliers 定义相对基础冷却时长（默认 1m）的指数退避档位：1m -> 2m -> 5m -> 10m。
var throttleBackoffMultipliers = [...]time.Duration{1, 2, 5, 10}

type accountThrottleState struct {
	startTime    time.Time
	duration     time.Duration
	until        time.Time
	backoffLevel int
	active       bool
}

func (s *accountThrottleState) remaining(now time.Time) time.Duration {
	if s == nil || !s.active || !now.Before(s.until) {
		return 0
	}
	return s.until.Sub(now)
}

func (s *accountThrottleState) status(now time.Time) ThrottleStatus {
	rem := s.remaining(now)
	if rem <= 0 {
		return ThrottleStatus{}
	}
	return ThrottleStatus{
		IsThrottled:   true,
		WaitTime:      s.duration,
		ElapsedTime:   max(now.Sub(s.startTime), 0),
		RemainingTime: rem,
	}
}

// ThrottleManager 限流冷却管理器，支持按账号隔离的指数退避冷却与上游 Retry-After 优先。
type ThrottleManager struct {
	sync.RWMutex
	// 基础冷却时长（默认 1 分钟），测试可覆写以加速验证。
	throttleDuration time.Duration
	// 全局冷却状态（accountID == 0 或测试全局限流时使用，影响全部账号）。
	globalState *accountThrottleState
	// 按账号隔离的冷却状态与指数退避档位。
	accounts map[uint]*accountThrottleState
	// 清除限流状态时关闭并重建，用于即时唤醒阻塞等待中的请求。
	clearCh chan struct{}
}

// NewThrottleManager 创建新的限流管理器。
func NewThrottleManager() *ThrottleManager {
	return &ThrottleManager{
		throttleDuration: 1 * time.Minute,
		accounts:         make(map[uint]*accountThrottleState),
		clearCh:          make(chan struct{}),
	}
}

func (tm *ThrottleManager) baseDurationLocked() time.Duration {
	if tm.throttleDuration <= 0 {
		return time.Minute
	}
	return tm.throttleDuration
}

func backoffCooldownDuration(base time.Duration, level int) time.Duration {
	if level < 0 {
		level = 0
	}
	if level >= len(throttleBackoffMultipliers) {
		level = len(throttleBackoffMultipliers) - 1
	}
	return base * throttleBackoffMultipliers[level]
}

// IsThrottled 检查全局或任一账号是否处于限流冷却状态。
func (tm *ThrottleManager) IsThrottled() bool {
	tm.RLock()
	defer tm.RUnlock()

	now := time.Now()
	if tm.globalState.remaining(now) > 0 {
		return true
	}
	for _, st := range tm.accounts {
		if st.remaining(now) > 0 {
			return true
		}
	}
	return false
}

// IsThrottledForAccount 检查指定账号（或全局）是否处于限流冷却状态。
func (tm *ThrottleManager) IsThrottledForAccount(accountID uint) bool {
	tm.RLock()
	defer tm.RUnlock()

	now := time.Now()
	if tm.globalState.remaining(now) > 0 {
		return true
	}
	if accountID == 0 {
		return false
	}
	return tm.accounts[accountID].remaining(now) > 0
}

// MarkThrottled 标记全局限流状态（兼容现有测试与调用方）。
func (tm *ThrottleManager) MarkThrottled(stats *RequestStats) {
	tm.markThrottledForAccount(0, 0, stats, false)
}

func (tm *ThrottleManager) markThrottled(stats *RequestStats, quiet bool) {
	tm.markThrottledForAccount(0, 0, stats, quiet)
}

func (tm *ThrottleManager) markThrottledForAccount(accountID uint, retryAfter time.Duration, stats *RequestStats, quiet bool) {
	tm.Lock()
	now := time.Now()

	var st *accountThrottleState
	if accountID == 0 {
		if tm.globalState == nil {
			tm.globalState = &accountThrottleState{}
		}
		st = tm.globalState
	} else {
		if tm.accounts == nil {
			tm.accounts = make(map[uint]*accountThrottleState)
		}
		st = tm.accounts[accountID]
		if st == nil {
			st = &accountThrottleState{}
			tm.accounts[accountID] = st
		}
	}

	if retryAfter > maxThrottleRetryAfter {
		retryAfter = maxThrottleRetryAfter
	}

	// 已处于当前冷却窗口内时，不重复升级退避档位；但若上游给出更长的 Retry-After，则顺延冷却终点。
	if st.remaining(now) > 0 {
		if retryAfter > 0 {
			newUntil := now.Add(retryAfter)
			if newUntil.After(st.until) {
				st.until = newUntil
				st.duration = st.until.Sub(st.startTime)
			}
		}
		tm.Unlock()
		return
	}

	step := backoffCooldownDuration(tm.baseDurationLocked(), st.backoffLevel)
	if retryAfter > step {
		step = retryAfter
	}

	st.active = true
	st.startTime = now
	st.duration = step
	st.until = now.Add(step)
	if st.backoffLevel < len(throttleBackoffMultipliers)-1 {
		st.backoffLevel++
	}
	tm.Unlock()

	if !quiet && helpers.V115Log != nil {
		if accountID == 0 {
			helpers.V115Log.Warnf("检测到限流，将在 %s后恢复", helpers.FormatDuration(step))
		} else {
			helpers.V115Log.Warnf("检测到账号 %d 限流，将在 %s后恢复", accountID, helpers.FormatDuration(step))
		}
	}

	if stats != nil {
		stats.RecordThrottle(now, step)
	}
}

// RecordSuccessForAccount 在指定账号请求成功后重置其指数退避档位。
func (tm *ThrottleManager) RecordSuccessForAccount(accountID uint) {
	tm.Lock()
	defer tm.Unlock()

	now := time.Now()
	if accountID == 0 {
		if tm.globalState != nil && tm.globalState.remaining(now) <= 0 {
			tm.globalState.backoffLevel = 0
			tm.globalState.active = false
		}
		return
	}
	st := tm.accounts[accountID]
	if st == nil {
		return
	}
	st.backoffLevel = 0
	if st.remaining(now) <= 0 {
		delete(tm.accounts, accountID)
	}
}

// WaitThrottleRecovery 等待所有处于限流冷却中的状态恢复，若当前无限流则立即返回。
func (tm *ThrottleManager) WaitThrottleRecovery(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		tm.RLock()
		now := time.Now()
		maxRem := tm.globalState.remaining(now)
		for _, st := range tm.accounts {
			if rem := st.remaining(now); rem > maxRem {
				maxRem = rem
			}
		}
		clearCh := tm.clearCh
		tm.RUnlock()

		if maxRem <= 0 {
			return
		}
		timer := time.NewTimer(maxRem)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-clearCh:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// WaitThrottleRecoveryForAccount 等待指定账号（及全局）限流恢复，其他账号互不阻塞。
func (tm *ThrottleManager) WaitThrottleRecoveryForAccount(ctx context.Context, accountID uint) {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		tm.RLock()
		now := time.Now()
		maxRem := tm.globalState.remaining(now)
		if accountID != 0 {
			if rem := tm.accounts[accountID].remaining(now); rem > maxRem {
				maxRem = rem
			}
		}
		clearCh := tm.clearCh
		tm.RUnlock()

		if maxRem <= 0 {
			return
		}
		timer := time.NewTimer(maxRem)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-clearCh:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// GetThrottleStatus 获取聚合限流状态详情（全局与全部账号中剩余冷却最长的状态）。
func (tm *ThrottleManager) GetThrottleStatus() ThrottleStatus {
	tm.RLock()
	defer tm.RUnlock()

	now := time.Now()
	best := tm.globalState.status(now)
	for _, st := range tm.accounts {
		candidate := st.status(now)
		if candidate.IsThrottled && candidate.RemainingTime > best.RemainingTime {
			best = candidate
		}
	}
	return best
}

// GetThrottleStatusForAccount 获取指定账号（含全局）的限流状态详情。
func (tm *ThrottleManager) GetThrottleStatusForAccount(accountID uint) ThrottleStatus {
	tm.RLock()
	defer tm.RUnlock()

	now := time.Now()
	best := tm.globalState.status(now)
	if accountID != 0 {
		candidate := tm.accounts[accountID].status(now)
		if candidate.IsThrottled && candidate.RemainingTime > best.RemainingTime {
			best = candidate
		}
	}
	return best
}

// ClearThrottled 清除全部限流冷却与退避状态（主要用于测试）。
func (tm *ThrottleManager) ClearThrottled() {
	tm.Lock()
	tm.globalState = nil
	clear(tm.accounts)
	if tm.clearCh != nil {
		close(tm.clearCh)
	}
	tm.clearCh = make(chan struct{})
	tm.Unlock()
}

// ThrottleStatus 限流状态详情
type ThrottleStatus struct {
	IsThrottled   bool          // 是否处于限流状态
	WaitTime      time.Duration // 本次限流总等待时长
	ElapsedTime   time.Duration // 已经限流的时长
	RemainingTime time.Duration // 剩余限流时长
}
