package helpers

import (
	"strings"
	"sync"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

const (
	totpPeriodSeconds = 30
	totpReplayWindow  = 90 * time.Second
)

type totpReplayKey struct {
	userKey string
	step    int64
}

var (
	totpReplayMu    sync.Mutex
	totpReplayCache = make(map[totpReplayKey]time.Time)
)

// GenerateTOTPSecret 生成 TOTP 密钥和 otpauth URL
func GenerateTOTPSecret(issuer string, accountName string) (string, string, error) {
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      issuer,
		AccountName: accountName,
		Period:      totpPeriodSeconds,
		SecretSize:  20,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		return "", "", err
	}
	return key.Secret(), key.URL(), nil
}

// ValidateTOTPCode 校验 TOTP 动态验证码（无状态兼容入口）。
func ValidateTOTPCode(secret string, code string) bool {
	if secret == "" || code == "" {
		return false
	}
	return totp.Validate(code, secret)
}

// ConsumeTOTPCode 校验并在 90 秒窗口内单次消费 TOTP 动态验证码，阻止同一时间步验证码被重放。
// 保留 30 秒 ±1 时间步时钟偏移容错，并在写入时清理已过期缓存条目。
func ConsumeTOTPCode(userKey, secret, code string, now time.Time) bool {
	userKey = strings.TrimSpace(userKey)
	if userKey == "" || secret == "" || code == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()

	matchedStep, ok := matchTOTPStep(secret, code, now)
	if !ok {
		return false
	}

	totpReplayMu.Lock()
	defer totpReplayMu.Unlock()

	for key, expiresAt := range totpReplayCache {
		if !now.Before(expiresAt) {
			delete(totpReplayCache, key)
		}
	}

	cacheKey := totpReplayKey{userKey: userKey, step: matchedStep}
	if expiresAt, exists := totpReplayCache[cacheKey]; exists && now.Before(expiresAt) {
		return false
	}
	totpReplayCache[cacheKey] = now.Add(totpReplayWindow)
	return true
}

func matchTOTPStep(secret, code string, now time.Time) (int64, bool) {
	baseStep := now.Unix() / totpPeriodSeconds
	opts := totp.ValidateOpts{
		Period:    totpPeriodSeconds,
		Skew:      0,
		Digits:    otp.DigitsSix,
		Algorithm: otp.AlgorithmSHA1,
	}
	for _, delta := range []int64{0, -1, 1} {
		step := baseStep + delta
		if step < 0 {
			continue
		}
		stepTime := time.Unix(step*totpPeriodSeconds, 0).UTC()
		valid, err := totp.ValidateCustom(code, secret, stepTime, opts)
		if err == nil && valid {
			return step, true
		}
	}
	return 0, false
}

// ResetTOTPReplayCacheForTest 清空进程内 TOTP 重放缓存，供测试隔离使用。
func ResetTOTPReplayCacheForTest() {
	totpReplayMu.Lock()
	defer totpReplayMu.Unlock()
	clear(totpReplayCache)
}

// GenerateTOTPCodeForTest 仅供测试生成指定时间的 TOTP 验证码
func GenerateTOTPCodeForTest(secret string, now time.Time) (string, error) {
	return totp.GenerateCode(secret, now)
}
