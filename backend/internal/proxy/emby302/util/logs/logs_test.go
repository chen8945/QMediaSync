package logs

import (
	"bytes"
	"log"
	"strings"
	"sync"
	"testing"

	"qmediasync/internal/helpers"
	"qmediasync/internal/proxy/emby302/util/logs/colors"
)

func TestTipAndProgressLogViaQLoggerAndRedactHeaders(t *testing.T) {
	oldAppLogger := helpers.AppLogger
	oldLogLevel := helpers.ConfiguredLogLevel()
	t.Cleanup(func() {
		helpers.AppLogger = oldAppLogger
		helpers.SetGlobalLogLevel(oldLogLevel)
	})

	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	var output bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&output, "", 0)}

	headers := "Authorization=Bearer auth-secret; X-Emby-Token=emby-token; Cookie=session-secret; User-Agent=QMediaSync/1.0"
	Tip("参与 cache key 计算的请求头: %s", headers)
	Progress("辅助 Progress 进度记录发送成功: %s", headers)

	got := output.String()
	for _, secret := range []string{"auth-secret", "emby-token", "session-secret"} {
		if strings.Contains(got, secret) {
			t.Fatalf("日志仍包含敏感值 %q: %s", secret, got)
		}
	}
	for _, want := range []string{
		"[INFO] 参与 cache key 计算的请求头:",
		"[INFO] 辅助 Progress 进度记录发送成功:",
		"User-Agent=QMediaSync/1.0",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("日志缺少 %q: %s", want, got)
		}
	}
	for _, unwanted := range []string{"[SUCCESS]", "[PROGRESS]", "\x1b["} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("日志不应包含 %q: %q", unwanted, got)
		}
	}
}

func TestLogsNoOpWhenAppLoggerNil(t *testing.T) {
	oldAppLogger := helpers.AppLogger
	helpers.AppLogger = nil
	t.Cleanup(func() { helpers.AppLogger = oldAppLogger })

	Info("info %s", "a")
	Success("success %s", "b")
	Warn("warn %s", "c")
	Debug("debug %s", "d")
	SensitiveDebug("sensitive %s", "e")
	Error("error %s", "f")
	Tip("tip %s", "g")
	Progress("progress %s", "h")
}

type testColorEnabler bool

func (e testColorEnabler) EnableColor() bool { return bool(e) }

func TestColorsConcurrentSetEnablerAndWrapColor(t *testing.T) {
	t.Cleanup(func() { colors.SetEnabler(nil) })

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 200 {
				colors.SetEnabler(testColorEnabler((i+j)%2 == 0))
				_ = colors.WrapColor(colors.Blue, "msg")
				_ = colors.ToGreen("msg")
				_ = colors.ToRed("msg")
			}
		})
	}
	wg.Wait()
}
