package mediautil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/logging"
)

func TestFFprobeHelperProcess(t *testing.T) {
	if os.Getenv("QMS_FFPROBE_TEST_HELPER") != "1" {
		return
	}
	mode := os.Getenv("QMS_FFPROBE_TEST_MODE")
	switch mode {
	case "ok":
		_, _ = fmt.Fprintln(os.Stderr, "non-fatal warning from ffprobe")
		_, _ = fmt.Fprint(os.Stdout, `{"streams":[{"index":0,"codec_name":"hevc","codec_type":"video","width":1920,"height":1080}],"format":{"filename":"movie.mkv","duration":"120.5"}}`)
		os.Exit(0)
	case "fail_secret":
		_, _ = fmt.Fprintln(os.Stderr, "https://user:topsecret@cdn.115cdn.net/movie.mkv?k=sign-secret-999&access_token=bd-secret-888: 403 Forbidden")
		os.Exit(1)
	case "sleep":
		time.Sleep(5 * time.Second)
		os.Exit(0)
	case "spawn_grandchild_sleep":
		child := exec.Command(os.Args[0], "-test.run=^TestFFprobeHelperProcess$")
		child.Env = append(os.Environ(), "QMS_FFPROBE_TEST_HELPER=1", "QMS_FFPROBE_TEST_MODE=sleep")
		// 显式继承标准输出与标准错误，模拟 Windows Scoop shim 等包装器派生孙进程持有管道写端。
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		_ = child.Wait()
		os.Exit(0)
	case "bad_json":
		_, _ = fmt.Fprint(os.Stdout, `{not-valid-json`)
		os.Exit(0)
	default:
		os.Exit(2)
	}
}

func mockFFprobeCommand(t *testing.T, mode string, captured *[]string, capturedDeadline *bool) {
	t.Helper()
	prev := ffprobeCommandContext
	t.Cleanup(func() { ffprobeCommandContext = prev })
	ffprobeCommandContext = func(ctx context.Context, _ string, args ...string) *exec.Cmd {
		if captured != nil {
			*captured = slices.Clone(args)
		}
		if capturedDeadline != nil {
			_, ok := ctx.Deadline()
			*capturedDeadline = ok
		}
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFFprobeHelperProcess$")
		cmd.Env = append(os.Environ(), "QMS_FFPROBE_TEST_HELPER=1", "QMS_FFPROBE_TEST_MODE="+mode)
		return cmd
	}
}

func TestBuildFFprobeArgsUserAgentAndHeaderSanitization(t *testing.T) {
	t.Run("HTTP直链注入UA与清洗CRLF头部", func(t *testing.T) {
		args, _ := buildFFprobeArgs("https://cdn.115cdn.net/movie.mkv?k=abc&t=123", FFprobeOptions{
			UserAgent: "QMediaSync/1.0\r\nX-Injected: evil\x00",
			Headers: map[string]string{
				"Referer":      "https://pan.example.com/\r\nCookie: stolen=1",
				"X-Custom":     "value-1\nEvil: injected",
				"Bad Key":      "ignored",
				"Bad:Key":      "ignored",
				"User-Agent":   "ShouldNotDuplicate",
				"Accept-Range": "bytes",
			},
		})

		uaIdx := slices.Index(args, "-user_agent")
		if uaIdx < 0 || uaIdx+1 >= len(args) {
			t.Fatalf("未生成 -user_agent 参数：%v", args)
		}
		if args[uaIdx+1] != "QMediaSync/1.0X-Injected: evil" {
			t.Fatalf("UserAgent 未剥离 CR/LF/NUL：%q", args[uaIdx+1])
		}

		headersIdx := slices.Index(args, "-headers")
		if headersIdx < 0 || headersIdx+1 >= len(args) {
			t.Fatalf("未生成 -headers 参数：%v", args)
		}
		wantHeaders := "Accept-Range: bytes\r\nReferer: https://pan.example.com/Cookie: stolen=1\r\nX-Custom: value-1Evil: injected\r\n"
		if args[headersIdx+1] != wantHeaders {
			t.Fatalf("-headers = %q，期望 %q", args[headersIdx+1], wantHeaders)
		}
		if len(args) < 2 || args[len(args)-2] != "-i" || args[len(args)-1] != "https://cdn.115cdn.net/movie.mkv?k=abc&t=123" {
			t.Fatalf("末尾未使用 -i 参数分隔：%v", args)
		}
	})

	t.Run("本地路径不附带HTTP协议参数且使用-i分隔", func(t *testing.T) {
		args, _ := buildFFprobeArgs("-leading-dash-movie.mkv", FFprobeOptions{
			UserAgent: "Player/1.0",
			Headers:   map[string]string{"Referer": "https://example.com"},
		})
		if slices.Contains(args, "-user_agent") || slices.Contains(args, "-headers") {
			t.Fatalf("本地路径不应携带 HTTP 参数：%v", args)
		}
		if len(args) < 2 || args[len(args)-2] != "-i" || args[len(args)-1] != "-leading-dash-movie.mkv" {
			t.Fatalf("本地路径未使用 -i 参数分隔：%v", args)
		}
	})

	t.Run("未显式提供UserAgent时从Headers提升", func(t *testing.T) {
		args, _ := buildFFprobeArgs("http://cdn.example/movie.mkv", FFprobeOptions{
			Headers: map[string]string{"user-agent": "pan.baidu.com"},
		})
		uaIdx := slices.Index(args, "-user_agent")
		if uaIdx < 0 || args[uaIdx+1] != "pan.baidu.com" {
			t.Fatalf("未从 Headers 提升 User-Agent：%v", args)
		}
		if slices.Contains(args, "-headers") {
			t.Fatalf("仅含 User-Agent 时不应生成空 -headers：%v", args)
		}
	})
}

func TestGetFFprobeJSONWithUserAgentSuccessAndDefaultDeadline(t *testing.T) {
	var args []string
	var hasDeadline bool
	mockFFprobeCommand(t, "ok", &args, &hasDeadline)

	var logBuf bytes.Buffer
	oldLogger := customLogger.Load()
	SetLogger(&logging.QLogger{Logger: log.New(&logBuf, "", 0)})
	t.Cleanup(func() { SetLogger(oldLogger) })

	target := "https://cdn.115cdn.net/movie.mkv?k=secret-sign-value&t=1999999999"
	res, err := GetFFprobeJSONWithUserAgent(context.Background(), target, "QMS-Direct-UA/2.0")
	if err != nil {
		t.Fatalf("GetFFprobeJSONWithUserAgent 失败：%v", err)
	}
	if !hasDeadline {
		t.Fatal("未设置默认超时截止时间")
	}
	if len(res.Streams) != 1 || res.Streams[0].CodecName != "hevc" || res.Format.Duration != "120.5" {
		t.Fatalf("解析结果不符合预期：%+v", res)
	}
	if !slices.Contains(args, "-user_agent") || !slices.Contains(args, "QMS-Direct-UA/2.0") {
		t.Fatalf("未直接传递 -user_agent：%v", args)
	}
	if strings.Contains(logBuf.String(), "secret-sign-value") {
		t.Fatalf("日志泄露了签名查询参数：%s", logBuf.String())
	}
}

func TestGetFFprobeJSONContextRedactsTokensOnFailure(t *testing.T) {
	mockFFprobeCommand(t, "fail_secret", nil, nil)

	var logBuf bytes.Buffer
	oldLogger := customLogger.Load()
	SetLogger(&logging.QLogger{Logger: log.New(&logBuf, "", 0)})
	t.Cleanup(func() { SetLogger(oldLogger) })

	target := "https://user:topsecret@cdn.115cdn.net/movie.mkv?k=sign-secret-999&access_token=bd-secret-888"
	_, err := GetFFprobeJSONContext(context.Background(), target, FFprobeOptions{
		UserAgent: "QMS/1.0",
		Headers:   map[string]string{"Authorization": "Bearer auth-secret-777"},
	})
	if err == nil {
		t.Fatal("期望返回错误")
	}
	combined := err.Error() + "\n" + logBuf.String()
	for _, secret := range []string{"topsecret", "sign-secret-999", "bd-secret-888", "auth-secret-777"} {
		if strings.Contains(combined, secret) {
			t.Fatalf("错误或日志泄露了敏感凭据 %q：%s", secret, combined)
		}
	}
}

func TestGetFFprobeJSONContextTimeout(t *testing.T) {
	mockFFprobeCommand(t, "sleep", nil, nil)
	oldLogger := customLogger.Load()
	SetLogger(nil)
	t.Cleanup(func() { SetLogger(oldLogger) })

	_, err := GetFFprobeJSONContext(context.Background(), "https://cdn.example/slow.mkv?k=secret", FFprobeOptions{
		UserAgent: "QMS/1.0",
		Timeout:   150 * time.Millisecond,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("超时错误应保留 context.DeadlineExceeded，实际=%v", err)
	}
}

func TestGetFFprobeJSONContextTimeoutDoesNotHangWithGrandchildHoldingPipes(t *testing.T) {
	mockFFprobeCommand(t, "spawn_grandchild_sleep", nil, nil)
	oldLogger := customLogger.Load()
	SetLogger(nil)
	t.Cleanup(func() { SetLogger(oldLogger) })

	start := time.Now()
	_, err := GetFFprobeJSONContext(context.Background(), "/media/slow.mkv", FFprobeOptions{
		Timeout: 250 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("孙进程持有管道超时应返回 context.DeadlineExceeded，实际=%v", err)
	}
	if elapsed >= 4*time.Second {
		t.Fatalf("超时后疑似卡在管道等待或未回收孙进程：elapsed=%s", elapsed)
	}
}

func TestGetFFprobeJsonLegacyWrapperForwards(t *testing.T) {
	mockFFprobeCommand(t, "ok", nil, nil)
	oldLogger := customLogger.Load()
	SetLogger(nil)
	t.Cleanup(func() { SetLogger(oldLogger) })

	res, err := GetFFprobeJson("/media/sample.mkv")
	if err != nil {
		t.Fatalf("兼容入口 GetFFprobeJson 失败：%v", err)
	}
	if res == nil || len(res.Streams) != 1 || res.Streams[0].Width != 1920 {
		t.Fatalf("兼容入口解析异常：%+v", res)
	}
}
