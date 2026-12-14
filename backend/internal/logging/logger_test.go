package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func useTestLogLevel(t *testing.T, level LogLevel) {
	t.Helper()
	oldLevel := ConfiguredLogLevel()
	SetGlobalLogLevel(level)
	t.Cleanup(func() {
		SetGlobalLogLevel(oldLevel)
	})
}

func TestRedactSensitiveLog(t *testing.T) {
	input := strings.Join([]string{
		"GET /videos/1/stream?api_key=emby-secret&Static=true",
		"X-Emby-Token=emby-token",
		"Authorization: Bearer auth-secret",
		"X-Emby-Authorization: MediaBrowser Token=\"full-auth-secret\"",
		"X-API-Key: qms-secret",
		"password=db-secret",
		"access_token=access-secret",
		"refresh_token=refresh-secret",
		"AccessKeySecret=aliyun-secret",
		"SecurityToken=security-secret",
		"proxy=http://user:pass@proxy.local:8080",
		"plain_proxy=http://proxy.local:8080",
	}, " ")

	got := RedactSensitiveLog(input)
	secrets := []string{
		"emby-secret",
		"emby-token",
		"auth-secret",
		"full-auth-secret",
		"qms-secret",
		"db-secret",
		"access-secret",
		"refresh-secret",
		"aliyun-secret",
		"security-secret",
		"user:pass",
	}
	for _, secret := range secrets {
		if strings.Contains(got, secret) {
			t.Fatalf("脱敏结果仍包含敏感值 %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "******") {
		t.Fatalf("脱敏结果缺少占位符: %s", got)
	}
	if !strings.Contains(got, "proxy=http://******@proxy.local:8080") {
		t.Fatalf("带凭据代理地址应脱敏 userinfo: %s", got)
	}
	if !strings.Contains(got, "plain_proxy=http://proxy.local:8080") {
		t.Fatalf("无凭据代理地址不应被脱敏: %s", got)
	}
}

func TestRedactSensitiveLogPreservesNonSensitiveHeaders(t *testing.T) {
	input := "Authorization=Bearer auth-secret; X-Emby-Token=emby-token; Cookie=session-secret; User-Agent=QMediaSync/1.0"

	got := RedactSensitiveLog(input)
	for _, secret := range []string{"auth-secret", "emby-token", "session-secret"} {
		if strings.Contains(got, secret) {
			t.Fatalf("脱敏结果仍包含敏感值 %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "User-Agent=QMediaSync/1.0") {
		t.Fatalf("脱敏结果应保留非敏感请求头: %s", got)
	}
}

func TestRedactSensitiveLogRedactsKnownSecretEcho(t *testing.T) {
	got := RedactSensitiveLog(`Post "https://example.test/secret-key.send": invalid key secret-key`, "", "secret-key")
	if strings.Contains(got, "secret-key") || !strings.Contains(got, "example.test/") || !strings.Contains(got, "invalid key") {
		t.Fatalf("应清理已知密钥并保留诊断原因：%s", got)
	}
}

func TestRedactSensitiveLogPrefilter(t *testing.T) {
	for _, key := range []string{"api_key", "apikey", "x-api-key", "authorization", "x-emby-authorization", "password", "token", "access_token", "refresh_token", "x-emby-token", "AccessKeySecret", "AccessKeySecrett", "SecurityToken", "Cookie", "Set-Cookie"} {
		t.Run(key, func(t *testing.T) {
			key = strings.ToUpper(key)
			for _, input := range []string{key + "=private-value", fmt.Sprintf(`{"%s":"private-value"}`, key)} {
				want := strings.ReplaceAll(input, "private-value", SensitiveLogMask)
				if got := RedactSensitiveLog(input); got != want {
					t.Fatalf("脱敏结果 = %q，期望 %q", got, want)
				}
			}
		})
	}
	for _, tc := range []struct {
		name, input, secret, want string
	}{
		{"普通中文日志", "本地文件 /media/动漫/S01E01.strm 已存在\n文件数=123", "", "本地文件 /media/动漫/S01E01.strm 已存在\n文件数=123"},
		{"路径包含关键词", "/media/tokenizer/Season 01/cookie.strm", "", "/media/tokenizer/Season 01/cookie.strm"},
		{"长 s 大小写折叠", `{"paſſword":"private-value"}`, "", `{"paſſword":"******"}`},
		{"Kelvin 大小写折叠", "CooKie=session-private", "", "CooKie=******"},
		{"无字段名的秘密回显", "上游返回 private-value", "private-value", "上游返回 ******"},
		{"JSON 中无字段名的秘密回显", `{"message":"private-value","n":1,"n":2}`, "private-value", `{"message":"******","n":1,"n":2}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var secrets []string
			if tc.secret != "" {
				secrets = []string{tc.secret}
			}
			if got := RedactSensitiveLog(tc.input, secrets...); got != tc.want {
				t.Fatalf("脱敏结果 = %q，期望 %q", got, tc.want)
			}
		})
	}
}

func TestRedactSensitiveLogPreservesCredentialShapeAndBusinessKeys(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		secret string
		want   string
	}{
		{
			name:  "empty and null credentials",
			input: `{"token":"","access_token":null,"AccessKeySecret":"","SecurityToken":null} token=null password='' Authorization=""`,
			want:  `{"token":"","access_token":null,"AccessKeySecret":"","SecurityToken":null} token=null password='' Authorization=""`,
		},
		{
			name:   "short numeric password",
			input:  `{"password":"7","user_id":7,"data":[7,17]}`,
			secret: "7",
			want:   `{"password":"******","user_id":7,"data":[7,17]}`,
		},
		{
			name:   "numeric password matches business number",
			input:  `{"password":"123456","user_id":123456,"data":[123456],"enabled":false}`,
			secret: "123456",
			want:   `{"password":"******","user_id":123456,"data":[123456],"enabled":false}`,
		},
		{
			name:   "short password matches business key",
			input:  `{"password":"data","data":null,"token":"present"}`,
			secret: "data",
			want:   `{"password":"******","data":null,"token":"******"}`,
		},
		{
			name:   "long password matches JSON key",
			input:  `{"password":"password","opaque_password_field":"echo password"}`,
			secret: "password",
			want:   `{"password":"******","opaque_password_field":"echo ******"}`,
		},
		{
			name:   "quote inside short password",
			input:  `{"password":"a'b","data":"中文"}`,
			secret: "a'b",
			want:   `{"password":"******","data":"中文"}`,
		},
		{
			name:   "password ending in backslash",
			input:  `{"password":"normalpass\\","data":null,"path":"a\\b","counter":9007199254740993}`,
			secret: `normalpass\`,
			want:   `{"password":"******","data":null,"path":"a\\b","counter":9007199254740993}`,
		},
		{
			name:   "backslash password echoed in business text",
			input:  `{"message":"upstream echo normalpass\\","data":null,"path":"a\\b"}`,
			secret: `normalpass\`,
			want:   `{"message":"upstream echo ******","data":null,"path":"a\\b"}`,
		},
		{
			name:   "credential cannot start inside backslash escape",
			input:  `{"message":"\\\normalpass","data":null}`,
			secret: `\normalpass`,
			want:   `{"message":"\\\normalpass","data":null}`,
		},
		{
			name:   "credential cannot start inside unicode escape",
			input:  `{"message":"\u003cpass","data":null}`,
			secret: `u003cpass`,
			want:   `{"message":"\u003cpass","data":null}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RedactSensitiveLog(tt.input, tt.secret); got != tt.want {
				t.Fatalf("redaction changed field shape or retained credentials: got %s, want %s", got, tt.want)
			}
		})
	}
}

func TestSensitiveDebugTextPreservesCompleteBusinessResponse(t *testing.T) {
	t.Setenv(UnsafeSensitiveLogEnv, "")
	useTestLogLevel(t, LogLevelDebug)
	const accessSecret = "opaque-access-sentinel"
	const refreshSecret = "opaque-refresh-sentinel"
	const escapedSecret = "opaque\"refresh<sentinel>"
	escapedJSON, err := json.Marshal(escapedSecret)
	if err != nil {
		t.Fatal(err)
	}
	tail := strings.Repeat("中文", 10000) + "响应尾部"
	raw := fmt.Sprintf(`{"token":"login-sentinel","AccessKeySecrett":"sts-compat-sentinel","AccessKeySecret":"sts-secret-sentinel","SecurityToken":"sts-token-sentinel","password":"p","access_token":"","refresh_token":null,"user_id":7,"unknown_counter":9007199254740993,"message":"upstream echo %s %s","escaped_echo":%s,"non_html_echo":"upstream echo opaque\"refresh<sentinel>","raw_url":"https://user:pass@cdn.example.test/movie.mkv?t=1800000000&u=7&c=0&f=1&sign=file-signature","tail":%q}`, accessSecret, refreshSecret, escapedJSON, tail)
	var buf bytes.Buffer
	logger := &QLogger{Logger: log.New(&buf, "", 0)}
	logger.SensitiveDebugText("OpenList 响应", raw, accessSecret, refreshSecret, escapedSecret)
	got := buf.String()
	if strings.Count(got, "\n") != 1 || strings.Count(got, "[DEBUG]") != 1 {
		t.Fatal("response should be one complete DEBUG record")
	}
	quoted := strings.TrimSuffix(strings.TrimPrefix(got, "[DEBUG] OpenList 响应="), "\n")
	text, err := strconv.Unquote(quoted)
	if err != nil {
		t.Fatalf("response was not safely quoted: %v", err)
	}
	if !json.Valid([]byte(text)) {
		t.Fatal("redaction broke JSON response structure")
	}
	for _, secret := range []string{accessSecret, refreshSecret, escapedSecret, string(escapedJSON[1 : len(escapedJSON)-1]), `opaque\"refresh<sentinel>`, "login-sentinel", "sts-compat-sentinel", "sts-secret-sentinel", "sts-token-sentinel", "user:pass"} {
		if strings.Contains(text, secret) {
			t.Fatalf("credential %q remains in default DEBUG output", secret)
		}
	}
	for _, want := range []string{`"password":"******"`, `"access_token":""`, `"refresh_token":null`, `"user_id":7`, `"unknown_counter":9007199254740993`, `"non_html_echo":"upstream echo ******"`, "upstream echo", "https://******@cdn.example.test/movie.mkv?t=1800000000&u=7&c=0&f=1&sign=file-signature", tail} {
		if !strings.Contains(text, want) {
			t.Fatalf("business response lost %q", want)
		}
	}
	buf.Reset()
	logger.SensitiveDebugText("response", "中文\n第二行\"quoted\"")
	if strings.Count(buf.String(), "\n") != 1 || !strings.Contains(buf.String(), `\n`) || !strings.Contains(buf.String(), `\"quoted\"`) {
		t.Fatal("text response must retain quoted newline and quote characters on one log line")
	}
}

func TestSensitiveDebugTextLevelAndUnsafeBoundary(t *testing.T) {
	for _, unsafe := range []string{"", "1"} {
		t.Run("unsafe="+unsafe, func(t *testing.T) {
			t.Setenv(UnsafeSensitiveLogEnv, unsafe)
			useTestLogLevel(t, LogLevelInfo)
			var buf bytes.Buffer
			logger := &QLogger{Logger: log.New(&buf, "", 0)}
			logger.SensitiveDebugText("response", `{"token":"debug-secret","user_id":7}`)
			if buf.Len() != 0 {
				t.Fatal("INFO should not expand DEBUG response")
			}
			SetGlobalLogLevel(LogLevelDebug)
			logger.SensitiveDebugText("response", `{"token":"debug-secret","user_id":7}`)
			if strings.Contains(buf.String(), "debug-secret") != (unsafe == "1") {
				t.Fatal("unsafe should control only sensitive DEBUG credential output")
			}
			buf.Reset()
			logger.Infof("token=%s", "info-secret")
			logger.Errorf("原因=%q", SafeLogText("upstream echo error-secret", "error-secret"))
			if strings.Contains(buf.String(), "info-secret") || strings.Contains(buf.String(), "error-secret") {
				t.Fatal("unsafe must not disable normal INFO/ERROR redaction")
			}
		})
	}
}

func TestLogSecretsPreserveErrorChainAndAccumulateRequestCredentials(t *testing.T) {
	const access = "request-access-sentinel"
	const sts = "request-sts-sentinel"
	const outer = "saved-token-sentinel"
	cause := &os.PathError{Op: "read", Path: "callback.json", Err: errors.New("upstream echo " + access + " " + sts + " " + outer)}
	secrets := []string{access}
	wrapped := WithLogSecrets(cause, secrets...)
	secrets[0] = "later-replaced-value"
	wrapped = WithLogSecrets(fmt.Errorf("upload failed: %w", wrapped), sts)
	if wrapped.Error() != "upload failed: "+cause.Error() || !errors.Is(wrapped, cause) {
		t.Fatal("log metadata must preserve the original error text and chain")
	}
	if matched, ok := errors.AsType[*os.PathError](wrapped); !ok || matched != cause {
		t.Fatal("log metadata must retain original typed error inspection")
	}
	joined := errors.Join(wrapped, WithLogSecrets(errors.New("second branch request-refresh-sentinel"), "request-refresh-sentinel"))
	got := SafeLogError(joined, outer)
	for _, secret := range []string{access, sts, outer, "request-refresh-sentinel"} {
		if strings.Contains(got, secret) {
			t.Fatalf("request credential %q remained in final error", secret)
		}
	}
	if !strings.Contains(got, "upload failed") || !strings.Contains(got, "upstream echo") || !strings.Contains(got, "second branch") {
		t.Fatal("final error must retain its useful causes")
	}
	if WithLogSecrets(nil, access) != nil || SafeLogError(nil, access) != "" {
		t.Fatal("log metadata must preserve a nil error")
	}
}

func TestRotationWriterReportsRejectedRecordWithoutDumpingBody(t *testing.T) {
	useTestLogLevel(t, LogLevelInfo)
	oldSettings := Snapshot()
	Publish(Settings{MaxSizeBytes: MinMaxSizeBytes})
	t.Cleanup(func() { Publish(oldSettings) })
	stderrFile, err := os.CreateTemp(t.TempDir(), "stderr-*")
	if err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	os.Stderr = stderrFile
	t.Cleanup(func() {
		os.Stderr = oldStderr
		stderrFile.Close()
	})
	path := filepath.Join(t.TempDir(), "rotation.log")
	writer := &fileWriter{path: path}
	t.Cleanup(func() { writer.Close() })
	const marker = "opaque-record-sentinel"
	message := strings.Repeat("x", 1024*1024) + marker
	n, writeErr := writer.Write([]byte(message))
	if n != 0 || writeErr == nil {
		t.Fatalf("rotation write must preserve original rejection: n=%d err=%v", n, writeErr)
	}
	logger := &QLogger{Logger: log.New(writer, "", 0)}
	if err := logger.Logger.Output(2, message); err == nil {
		t.Fatal("log.Output must retain the writer error")
	}
	logger.Infof("%s", message)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("oversized body must not be reported as saved: %v", err)
	}
	stderr, err := os.ReadFile(stderrFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	got := string(stderr)
	for _, want := range []string{strconv.Quote(path), "bytes=", "max_bytes=1048576", "cause="} {
		if !strings.Contains(got, want) {
			t.Fatalf("write-failure warning lacks %q", want)
		}
	}
	if strings.Contains(got, marker) || strings.Contains(got, strings.Repeat("x", 100)) {
		t.Fatal("write-failure warning must not dump the rejected record")
	}
}

func TestQLoggerRedactsSensitiveLogsByDefault(t *testing.T) {
	useTestLogLevel(t, LogLevelInfo)

	var buf bytes.Buffer
	logger := &QLogger{Logger: log.New(&buf, "", 0)}

	logger.Infof("请求 URI: /videos/1/stream?api_key=%s", "emby-secret")

	got := buf.String()
	if strings.Contains(got, "emby-secret") {
		t.Fatalf("普通日志不应输出敏感值: %s", got)
	}
	if !strings.Contains(got, "******") {
		t.Fatalf("普通日志应输出脱敏占位符: %s", got)
	}
	for _, raw := range []string{
		"password=credential-sentinel\ngoroutine 7 [running]:\nhandler frame",
		"password=\"credential-sentinel\"\ngoroutine 7 [running]:\nhandler frame",
		"token=credential-sentinel\nnext diagnostic line",
		"password=credential-sentinel",
	} {
		buf.Reset()
		cause := errors.New(raw)
		safe := SafeLogError(cause)
		logger.Errorf("cause=%q，错误类型=%T，次数=%d", safe, cause, 7)
		want := fmt.Sprintf("[ERROR] cause=%q，错误类型=%T，次数=%d\n", safe, cause, 7)
		if got := buf.String(); got != want || strings.Contains(got, "credential-sentinel") {
			t.Fatalf("quoted safe cause lost content or format suffix: got %q, want %q", got, want)
		}
	}
	buf.Reset()
	logger.Infof("token=%s", "******opaque-token")
	if strings.Contains(buf.String(), "opaque-token") {
		t.Fatal("a six-star credential prefix must not bypass normal redaction")
	}
	t.Run("safe quoted cause does not hide following credential", func(t *testing.T) {
		buf.Reset()
		logger.Errorf("cause=%q，token=%s", SafeLogText("password=real-secret"), "other-secret")
		if strings.Contains(buf.String(), "real-secret") || strings.Contains(buf.String(), "other-secret") {
			t.Fatalf("a quoted masked value must not bypass later credentials: %q", buf.String())
		}
	})
	t.Run("literal escape in raw credential is not a quote boundary", func(t *testing.T) {
		buf.Reset()
		logger.Infof("token=%s", `******\nopaque-token`)
		if strings.Contains(buf.String(), "opaque-token") {
			t.Fatalf("an unquoted six-star credential must still be redacted: %q", buf.String())
		}
	})
}

func TestRedactSensitiveLogPostgresPasswordWithAmpersand(t *testing.T) {
	input := "连接数据库：host=postgres port=5432 user=postgres password=secret&a#PMTeXv#@rNg8q&d dbname=qmediasync sslmode=disable"

	got := RedactSensitiveLog(input)

	if strings.Contains(got, "secret") || strings.Contains(got, "a#PMTeXv") || strings.Contains(got, "@rNg8q") {
		t.Fatalf("PostgreSQL 密码未完整脱敏: %s", got)
	}
	if !strings.Contains(got, "password=****** dbname=qmediasync") {
		t.Fatalf("PostgreSQL 密码应脱敏为六个星号并保留后续字段: %s", got)
	}
}

func TestQLoggerSensitiveDebugfRequiresExplicitOptIn(t *testing.T) {
	tests := []struct {
		name       string
		envValue   string
		wantSecret bool
	}{
		{name: "默认关闭时脱敏", wantSecret: false},
		{name: "显式开启时保留完整值", envValue: "1", wantSecret: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("QMS_UNSAFE_SENSITIVE_LOG", tt.envValue)
			useTestLogLevel(t, LogLevelDebug)

			var buf bytes.Buffer
			logger := &QLogger{Logger: log.New(&buf, "", 0)}

			logger.SensitiveDebugf("Authorization: Bearer %s", "auth-secret")

			got := buf.String()
			if strings.Contains(got, "auth-secret") != tt.wantSecret {
				t.Fatalf("SensitiveDebugf 输出 = %q，wantSecret %v", got, tt.wantSecret)
			}
		})
	}
}

func TestQLoggerFiltersByLogLevel(t *testing.T) {
	tests := []struct {
		name      string
		level     LogLevel
		want      []string
		doNotWant []string
	}{
		{
			name:      "info 默认写入 info warn error",
			level:     LogLevelInfo,
			want:      []string{"[INFO] info message", "[WARN] warn message", "[ERROR] error message"},
			doNotWant: []string{"[DEBUG] debug message"},
		},
		{
			name:      "debug 写入全部等级",
			level:     LogLevelDebug,
			want:      []string{"[DEBUG] debug message", "[INFO] info message", "[WARN] warn message", "[ERROR] error message"},
			doNotWant: []string{},
		},
		{
			name:      "warn 只写入 warn error",
			level:     LogLevelWarn,
			want:      []string{"[WARN] warn message", "[ERROR] error message"},
			doNotWant: []string{"[DEBUG] debug message", "[INFO] info message"},
		},
		{
			name:      "error 只写入 error",
			level:     LogLevelError,
			want:      []string{"[ERROR] error message"},
			doNotWant: []string{"[DEBUG] debug message", "[INFO] info message", "[WARN] warn message"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useTestLogLevel(t, tt.level)

			var buf bytes.Buffer
			logger := &QLogger{Logger: log.New(&buf, "", 0)}

			logger.Debug("debug message")
			logger.Info("info message")
			logger.Warn("warn message")
			logger.Error("error message")

			got := buf.String()
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Fatalf("日志输出缺少 %q: %s", want, got)
				}
			}
			for _, doNotWant := range tt.doNotWant {
				if strings.Contains(got, doNotWant) {
					t.Fatalf("日志输出不应包含 %q: %s", doNotWant, got)
				}
			}
		})
	}
}

func TestQLoggerDefaultsLogLevelToInfo(t *testing.T) {
	useTestLogLevel(t, LogLevelInfo)

	var buf bytes.Buffer
	logger := &QLogger{Logger: log.New(&buf, "", 0)}

	logger.Debug("debug message")
	logger.Info("info message")

	got := buf.String()
	if strings.Contains(got, "[DEBUG] debug message") {
		t.Fatalf("默认日志等级不应写入 Debug: %s", got)
	}
	if !strings.Contains(got, "[INFO] info message") {
		t.Fatalf("默认日志等级应写入 Info: %s", got)
	}
}

func TestSetGlobalLogLevelAffectsExistingNonGlobalLoggers(t *testing.T) {
	useTestLogLevel(t, LogLevelInfo)

	var buf bytes.Buffer
	logger := &QLogger{Logger: log.New(&buf, "", 0)}

	SetGlobalLogLevel(LogLevelError)
	logger.Info("info message")
	logger.Error("error message")

	got := buf.String()
	if strings.Contains(got, "[INFO] info message") {
		t.Fatalf("全局等级切到 Error 后，已创建的任务 logger 不应继续写入 Info: %s", got)
	}
	if !strings.Contains(got, "[ERROR] error message") {
		t.Fatalf("全局等级切到 Error 后，任务 logger 仍应写入 Error: %s", got)
	}
}

func TestQLoggerSensitiveDebugfRespectsLogLevelFilter(t *testing.T) {
	t.Setenv("QMS_UNSAFE_SENSITIVE_LOG", "1")
	useTestLogLevel(t, LogLevelInfo)

	var buf bytes.Buffer
	logger := &QLogger{Logger: log.New(&buf, "", 0)}
	logger.SetLevel(LogLevelInfo)

	logger.SensitiveDebugf("Authorization: Bearer %s", "auth-secret")

	if got := buf.String(); got != "" {
		t.Fatalf("Info 等级不应写入 SensitiveDebugf: %s", got)
	}

	logger.SetLevel(LogLevelDebug)
	logger.SensitiveDebugf("Authorization: Bearer %s", "auth-secret")

	if got := buf.String(); !strings.Contains(got, "auth-secret") {
		t.Fatalf("Debug 等级应写入 SensitiveDebugf: %s", got)
	}
}

func TestQLoggerPanicfAlwaysOutputs(t *testing.T) {
	useTestLogLevel(t, LogLevelError)

	var buf bytes.Buffer
	logger := &QLogger{Logger: log.New(&buf, "", 0)}

	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("Panicf 未触发 panic")
			}
		}()
		logger.Panicf("panic message")
	}()

	if got := buf.String(); !strings.Contains(got, "[PANIC] panic message") {
		t.Fatalf("Panicf 应忽略日志等级并输出: %s", got)
	}
}

func TestRedactSensitiveLogExtendedPatterns(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		want      string
		secrets   []string
		preserved []string
	}{
		{
			name:  "Cookie 和 Set-Cookie 整行多值脱敏",
			input: "Cookie: session=abc-123; csrftoken=xyz-789\nSet-Cookie: sid=secret-sid; Path=/; HttpOnly\r\nUser-Agent: QMediaSync/1.0",
			want:  "Cookie: ******\nSet-Cookie: ******\r\nUser-Agent: QMediaSync/1.0",
		},
		{
			name:  "Cookie= 仍在分号处停止",
			input: "Cookie=session-secret; X-CSRF-Token=csrf-secret; User-Agent=QMediaSync/1.0",
			want:  "Cookie=******; X-CSRF-Token=******; User-Agent=QMediaSync/1.0",
		},
		{
			name:    "auth_token csrf_token x-csrf-token 脱敏",
			input:   `auth_token=auth-v1 csrf_token="csrf-v2" {"x-csrf-token":"csrf-v3"} X-CSRF-Token: header-csrf`,
			secrets: []string{"auth-v1", "csrf-v2", "csrf-v3", "header-csrf"},
			want:    `auth_token=****** csrf_token="******" {"x-csrf-token":"******"} X-CSRF-Token: ******`,
		},
		{
			name:    "百分号编码敏感参数脱敏",
			input:   "url=https%3A%2F%2Femby.local%2Fstream%3Fapi_key%3Dmy%2Bsecret%26Static%3Dtrue&next=x%3Btoken%3A%20tok-1%3Bfoo=1&hdr=Authorization%3ABearer%20auth-pct%0AUser-Agent%3AQMS&trail=csrf_token%3Dcsrf-pct%0Ddone&ws=password%3Dpw-pct%20after&amp=auth_token%3Dtok-amp&semi=x-csrf-token%3Dxcsrf-semi;end",
			secrets: []string{"my%2Bsecret", "tok-1", "auth-pct", "csrf-pct", "pw-pct", "tok-amp", "xcsrf-semi"},
			want:    "url=https%3A%2F%2Femby.local%2Fstream%3Fapi_key%3D******%26Static%3Dtrue&next=x%3Btoken%3A%20******%3Bfoo=1&hdr=Authorization%3ABearer%20******%0AUser-Agent%3AQMS&trail=csrf_token%3D******%0Ddone&ws=password%3D******%20after&amp=auth_token%3D******&semi=x-csrf-token%3D******;end",
		},
		{
			name:    "百分号编码引号边界",
			input:   `redirect="https://proxy.test/?url=https%3A%2F%2Femby.test%3Fx-emby-token%3Demby-pct"`,
			secrets: []string{"emby-pct"},
			want:    `redirect="https://proxy.test/?url=https%3A%2F%2Femby.test%3Fx-emby-token%3D******"`,
		},
		{
			name:    "Telegram Bot Token 脱敏",
			input:   `Post "https://api.telegram.org/bot123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw/sendMessage": timeout bot987654321:ZZYyxWvUtSrQpOnMlKjIhGfEdCbA`,
			secrets: []string{"123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw", "987654321:ZZYyxWvUtSrQpOnMlKjIhGfEdCbA"},
			want:    `Post "https://api.telegram.org/******/sendMessage": timeout ******`,
		},
		{
			name:  "含 bot 普通路径不受影响",
			input: "/media/robot/Season 01/bot_1080p.mkv",
			want:  "/media/robot/Season 01/bot_1080p.mkv",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := RedactSensitiveLog(tt.input)
			for _, s := range tt.secrets {
				if strings.Contains(got, s) {
					t.Fatalf("脱敏结果仍包含敏感值 %q: %s", s, got)
				}
			}
			if got != tt.want {
				t.Fatalf("RedactSensitiveLog() =\n  %s\nwant:\n  %s", got, tt.want)
			}
		})
	}
}

func TestRedactSensitiveLogURLUserinfoAndFastPath(t *testing.T) {
	t.Run("非 HTTP 与 HTTP URI 凭据脱敏", func(t *testing.T) {
		tests := []struct {
			name    string
			input   string
			want    string
			secrets []string
		}{
			{
				name:    "PostgreSQL DSN",
				input:   "连接数据库失败: postgres://admin:pg-secret@db.local:5432/qmediasync?sslmode=disable",
				want:    "连接数据库失败: postgres://******@db.local:5432/qmediasync?sslmode=disable",
				secrets: []string{"admin", "pg-secret"},
			},
			{
				name:    "PostgreSQL 全称协议",
				input:   "dsn=postgresql://dbuser:dbpass@10.0.0.2:5432/app",
				want:    "dsn=postgresql://******@10.0.0.2:5432/app",
				secrets: []string{"dbuser", "dbpass"},
			},
			{
				name:    "SOCKS5 代理",
				input:   "dial proxy socks5://proxyuser:proxypass@127.0.0.1:1080 failed",
				want:    "dial proxy socks5://******@127.0.0.1:1080 failed",
				secrets: []string{"proxyuser", "proxypass"},
			},
			{
				name:    "SOCKS5H 代理",
				input:   "proxy=socks5h://u1:p1@proxy.internal:1080",
				want:    "proxy=socks5h://******@proxy.internal:1080",
				secrets: []string{"u1:p1"},
			},
			{
				name:    "Redis 无用户名密码",
				input:   "redis://:redis-secret@127.0.0.1:6379/0",
				want:    "redis://******@127.0.0.1:6379/0",
				secrets: []string{"redis-secret"},
			},
			{
				name:    "HTTP 与 HTTPS 带 userinfo",
				input:   "from http://u1:p1@a.test:8080 to https://u2:p2@b.test/movie.mkv?sign=keep",
				want:    "from http://******@a.test:8080 to https://******@b.test/movie.mkv?sign=keep",
				secrets: []string{"u1:p1", "u2:p2"},
			},
			{
				name:    "复合 scheme 含加号",
				input:   "mongodb+srv://mongo-user:mongo-pass@cluster.example.net/media",
				want:    "mongodb+srv://******@cluster.example.net/media",
				secrets: []string{"mongo-user", "mongo-pass"},
			},
			{
				name:    "触发 Unicode 慢路径时仍脱敏 URI 凭据",
				input:   "paſſword=kv-secret dsn=postgres://slow-user:slow-pass@db.local:5432/qms",
				want:    "paſſword=****** dsn=postgres://******@db.local:5432/qms",
				secrets: []string{"kv-secret", "slow-user", "slow-pass"},
			},
			{
				name:    "PostgreSQL 密码含 @ 完整脱敏",
				input:   "连接数据库失败: postgres://user:p@ssword@db.local:5432/qms?sslmode=disable",
				want:    "连接数据库失败: postgres://******@db.local:5432/qms?sslmode=disable",
				secrets: []string{"user", "p@ssword", "ssword"},
			},
			{
				name:    "SOCKS5 密码含 @ 完整脱敏",
				input:   "dial proxy socks5://admin:sec@ret123@127.0.0.1:1080 failed",
				want:    "dial proxy socks5://******@127.0.0.1:1080 failed",
				secrets: []string{"admin", "sec@ret123", "ret123"},
			},
			{
				name:    "密码含多个 @ 且查询串含 @ 仅脱敏 userinfo",
				input:   "https://u:p@@ss@word@example.com/path?email=alice@example.com",
				want:    "https://******@example.com/path?email=alice@example.com",
				secrets: []string{"u:p", "ss@word"},
			},
			{
				name:    "无路径根 URL 凭据含 @ 且查询串含 @ 仅脱敏 userinfo",
				input:   "https://user:p@ss@example.com?email=alice@example.com",
				want:    "https://******@example.com?email=alice@example.com",
				secrets: []string{"user", "p@ss"},
			},
			{
				name:  "无路径根 URL 查询串含 @ 不误脱敏",
				input: "https://example.com?email=alice@example.com",
				want:  "https://example.com?email=alice@example.com",
			},
			{
				name:  "无路径根 URL 片段含 @ 不误脱敏",
				input: "https://example.com#section@1",
				want:  "https://example.com#section@1",
			},
			{
				name:  "路径中的 @ 不误脱敏",
				input: "https://example.com/@channel/video.mkv",
				want:  "https://example.com/@channel/video.mkv",
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got := RedactSensitiveLog(tt.input)
				for _, secret := range tt.secrets {
					if strings.Contains(got, secret) {
						t.Fatalf("脱敏结果仍包含凭据 %q: %s", secret, got)
					}
				}
				if got != tt.want {
					t.Fatalf("RedactSensitiveLog() = %q, want %q", got, tt.want)
				}
			})
		}
	})

	t.Run("通过 QLogger 与 SafeLogError 端到端脱敏非 HTTP URI", func(t *testing.T) {
		useTestLogLevel(t, LogLevelInfo)
		var buf bytes.Buffer
		logger := &QLogger{Logger: log.New(&buf, "", 0)}
		logger.Errorf("代理连接失败: %s", SafeLogError(errors.New("dial socks5://alice:s3cr3t@127.0.0.1:1080: refused")))
		got := buf.String()
		if strings.Contains(got, "alice") || strings.Contains(got, "s3cr3t") {
			t.Fatalf("日志输出仍包含明文凭据: %s", got)
		}
		if !strings.Contains(got, "socks5://******@127.0.0.1:1080") {
			t.Fatalf("日志输出未保留脱敏后 URI: %s", got)
		}
	})

	t.Run("不含凭据日志保持零正则快路径", func(t *testing.T) {
		fastPathInputs := []string{
			"本地文件 /media/动漫/S01E01.strm 同步完成",
			"仅含协议头 https://example.com/media/video.mkv 无 userinfo",
			"仅含数据库地址 postgres://db.local:5432/qmediasync 无 userinfo",
			"仅含邮箱地址 notify=ops@example.com 无协议头",
			"邮箱在协议头之前 ops@example.com visited https://example.com/status",
		}
		for _, input := range fastPathInputs {
			if hints := scanSensitiveLogHints(input); hints != 0 {
				t.Fatalf("快路径输入 %q 不应命中任何 hints，got=%b", input, hints)
			}
			if got := RedactSensitiveLog(input); got != input {
				t.Fatalf("快路径输入不应被修改: got=%q, want=%q", got, input)
			}
			if allocs := testing.AllocsPerRun(100, func() {
				_ = RedactSensitiveLog(input)
			}); allocs != 0 {
				t.Fatalf("快路径输入 %q 应保持零分配，got=%.2f allocs", input, allocs)
			}
		}
	})
}
