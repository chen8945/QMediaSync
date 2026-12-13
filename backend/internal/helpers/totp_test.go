package helpers

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTOTPValidateCode(t *testing.T) {
	secret, otpURL, err := GenerateTOTPSecret("QMediaSync", "admin")
	if err != nil {
		t.Fatalf("生成 TOTP Secret 失败: %v", err)
	}
	if secret == "" {
		t.Fatal("secret 不应为空")
	}
	if otpURL == "" {
		t.Fatal("otpauth URL 不应为空")
	}

	code, err := GenerateTOTPCodeForTest(secret, time.Now())
	if err != nil {
		t.Fatalf("生成测试验证码失败: %v", err)
	}
	if !ValidateTOTPCode(secret, code) {
		t.Fatal("正确验证码应校验通过")
	}
	if ValidateTOTPCode(secret, "") {
		t.Fatal("空验证码不应校验通过")
	}
	if ValidateTOTPCode(secret, "000000") {
		t.Fatal("错误验证码不应校验通过")
	}
}

func TestConsumeTOTPCodeReplayProtection(t *testing.T) {
	ResetTOTPReplayCacheForTest()
	t.Cleanup(ResetTOTPReplayCacheForTest)

	secret, _, err := GenerateTOTPSecret("QMediaSync", "admin")
	if err != nil {
		t.Fatalf("生成 TOTP Secret 失败: %v", err)
	}

	baseTime := time.Unix(1_700_000_010, 0).UTC() // 落在固定 30s 时间步内
	codeStep0, err := GenerateTOTPCodeForTest(secret, baseTime)
	if err != nil {
		t.Fatalf("生成当前步验证码失败: %v", err)
	}
	codeStepNext, err := GenerateTOTPCodeForTest(secret, baseTime.Add(30*time.Second))
	if err != nil {
		t.Fatalf("生成下一步验证码失败: %v", err)
	}

	t.Run("valid_consume_once_and_reject_replay_within_90s", func(t *testing.T) {
		ResetTOTPReplayCacheForTest()

		if !ConsumeTOTPCode("user:1", secret, codeStep0, baseTime) {
			t.Fatal("首次消费合法验证码应当成功")
		}
		if ConsumeTOTPCode("user:1", secret, codeStep0, baseTime.Add(5*time.Second)) {
			t.Fatal("同一时间步内重放验证码应当被拒绝")
		}
		// 下一个 30s 窗口内该旧码仍在 ±1 skew 有效期内，仍必须被重放缓存拒绝。
		if ConsumeTOTPCode("user:1", secret, codeStep0, baseTime.Add(30*time.Second)) {
			t.Fatal("90 秒窗口内借助 ±1 skew 重放旧验证码应当被拒绝")
		}
	})

	t.Run("next_step_accepted_and_skew_preserved", func(t *testing.T) {
		ResetTOTPReplayCacheForTest()

		if !ConsumeTOTPCode("user:1", secret, codeStep0, baseTime) {
			t.Fatal("首次消费 step0 应当成功")
		}
		// 下一个时间步的新验证码在 ±1 skew 或进入新窗口后均可正常消费一次。
		if !ConsumeTOTPCode("user:1", secret, codeStepNext, baseTime.Add(30*time.Second)) {
			t.Fatal("下一时间步的新验证码应当被接受")
		}
		if ConsumeTOTPCode("user:1", secret, codeStepNext, baseTime.Add(35*time.Second)) {
			t.Fatal("下一时间步验证码二次重放应当被拒绝")
		}
	})

	t.Run("different_users_independent_and_invalid_rejected", func(t *testing.T) {
		ResetTOTPReplayCacheForTest()

		if ConsumeTOTPCode("", secret, codeStep0, baseTime) {
			t.Fatal("空 userKey 应当被拒绝")
		}
		if ConsumeTOTPCode("user:1", secret, "000000", baseTime) {
			t.Fatal("错误验证码应当被拒绝")
		}
		if !ConsumeTOTPCode("user:1", secret, codeStep0, baseTime) {
			t.Fatal("user:1 首次消费应当成功")
		}
		if !ConsumeTOTPCode("user:2", secret, codeStep0, baseTime) {
			t.Fatal("不同 userKey 应互不影响")
		}
	})

	t.Run("expired_entries_pruned_on_write", func(t *testing.T) {
		ResetTOTPReplayCacheForTest()

		if !ConsumeTOTPCode("user:old", secret, codeStep0, baseTime) {
			t.Fatal("消费旧记录应当成功")
		}
		laterTime := baseTime.Add(120 * time.Second)
		laterCode, err := GenerateTOTPCodeForTest(secret, laterTime)
		if err != nil {
			t.Fatal(err)
		}
		if !ConsumeTOTPCode("user:new", secret, laterCode, laterTime) {
			t.Fatal("120s 后消费新记录应当成功")
		}

		totpReplayMu.Lock()
		_, oldExists := totpReplayCache[totpReplayKey{userKey: "user:old", step: baseTime.Unix() / totpPeriodSeconds}]
		totpReplayMu.Unlock()
		if oldExists {
			t.Fatal("写入新记录时应清理已超过 90s 窗口的过期条目")
		}
	})

	t.Run("concurrent_consume_allows_exactly_one", func(t *testing.T) {
		ResetTOTPReplayCacheForTest()

		var accepted atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if ConsumeTOTPCode("user:race", secret, codeStep0, baseTime) {
					accepted.Add(1)
				}
			})
		}
		wg.Wait()
		if got := accepted.Load(); got != 1 {
			t.Fatalf("并发消费同一验证码通过次数 = %d，期望 1", got)
		}
	})
}
