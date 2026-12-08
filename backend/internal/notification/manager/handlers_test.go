package notificationmanager

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/notification"
)

func TestResultSnapshotsPreserveOtherChannelPayloads(t *testing.T) {
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })
	type request struct {
		body  map[string]any
		query string
	}
	received := make(chan request, 2)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		received <- request{body: body, query: r.URL.RawQuery}
		io.WriteString(w, `{"status":200,"code":0}`)
	}))
	defer remote.Close()
	for _, test := range []struct {
		name    string
		handler ChannelHandler
	}{
		{"MeoW", NewMeoWChannelHandler(&notification.MeoWChannelConfig{Endpoint: remote.URL, Nickname: "test"})},
		{"Bark", NewBarkChannelHandler(&notification.BarkChannelConfig{ServerURL: remote.URL, DeviceKey: "test"})},
		{"ServerChan", NewServerChanChannelHandler(&notification.ServerChanChannelConfig{Endpoint: remote.URL, SCKEY: "test"})},
		{"Webhook", NewCustomWebhookChannelHandler(&notification.CustomWebhookChannelConfig{Endpoint: remote.URL, Method: "POST", Format: "json", Template: `{"title":"{{title}}","content":"{{content}}","image":"{{image}}","timestamp":"{{timestamp}}"}`})},
	} {
		t.Run(test.name, func(t *testing.T) {
			n := &notification.Notification{Type: notification.ScrapeFinished, Title: "原始标题", Content: "原始正文", Image: "https://example.invalid/poster.jpg", Timestamp: time.Unix(123, 0), Metadata: map[string]any{"html": true}}
			if err := test.handler.Send(t.Context(), n); err != nil {
				t.Fatal(err)
			}
			before := <-received
			n.ScrapeResult = &notification.ScrapeResult{Name: "新名称", Year: 2026}
			n.BatchResult = &notification.BatchResult{Succeeded: 9}
			if err := test.handler.Send(t.Context(), n); err != nil {
				t.Fatal(err)
			}
			after := <-received
			if !reflect.DeepEqual(before, after) {
				t.Fatal("原有通知内容、图片、HTML 或 Webhook 变量改变", before, after)
			}
		})
	}
}

func TestNotificationHandlersCapResponseBodyAndTruncateSnippet(t *testing.T) {
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	oversized := bytes.Repeat([]byte("A"), maxNotificationResponseBodyBytes+1024)
	largeErrBody := strings.Repeat("Z", 8192)

	t.Run("oversized_200_rejected", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(oversized)
		}))
		defer server.Close()

		for _, tc := range []struct {
			name    string
			handler ChannelHandler
		}{
			{"MeoW", NewMeoWChannelHandler(&notification.MeoWChannelConfig{Endpoint: server.URL, Nickname: "nick"})},
			{"Bark", NewBarkChannelHandler(&notification.BarkChannelConfig{ServerURL: server.URL, DeviceKey: "dev"})},
			{"ServerChan", NewServerChanChannelHandler(&notification.ServerChanChannelConfig{Endpoint: server.URL, SCKEY: "key"})},
			{"WebhookPOST", NewCustomWebhookChannelHandler(&notification.CustomWebhookChannelConfig{Endpoint: server.URL, Method: "POST", Format: "text", Template: "{{title}}"})},
			{"WebhookGET", NewCustomWebhookChannelHandler(&notification.CustomWebhookChannelConfig{Endpoint: server.URL, Method: "GET", Format: "text", Template: "{{title}}"})},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := tc.handler.Send(t.Context(), &notification.Notification{Title: "t", Content: "c"})
				if err == nil || !strings.Contains(err.Error(), "字节限制") {
					t.Fatalf("超过 8 MiB 响应应报错并停止读取，实际：%v", err)
				}
			})
		}
	})

	t.Run("error_snippet_truncated_to_4k", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, largeErrBody)
		}))
		defer server.Close()

		for _, tc := range []struct {
			name    string
			handler ChannelHandler
		}{
			{"MeoW", NewMeoWChannelHandler(&notification.MeoWChannelConfig{Endpoint: server.URL, Nickname: "nick"})},
			{"Bark", NewBarkChannelHandler(&notification.BarkChannelConfig{ServerURL: server.URL, DeviceKey: "dev"})},
			{"ServerChan", NewServerChanChannelHandler(&notification.ServerChanChannelConfig{Endpoint: server.URL, SCKEY: "key"})},
			{"WebhookPOST", NewCustomWebhookChannelHandler(&notification.CustomWebhookChannelConfig{Endpoint: server.URL, Method: "POST", Format: "text", Template: "{{title}}"})},
			{"WebhookGET", NewCustomWebhookChannelHandler(&notification.CustomWebhookChannelConfig{Endpoint: server.URL, Method: "GET", Format: "text", Template: "{{title}}"})},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := tc.handler.Send(t.Context(), &notification.Notification{Title: "t", Content: "c"})
				if err == nil {
					t.Fatal("502 状态码应返回错误")
				}
				if !strings.Contains(err.Error(), "...(truncated)") || len(err.Error()) > maxNotificationLogSnippetBytes+256 {
					t.Fatalf("错误片段未按 4 KiB 截断：len=%d err=%s", len(err.Error()), err.Error()[:min(200, len(err.Error()))])
				}
			})
		}
	})
}

func TestCustomWebhookStripsAuthHeadersOnCrossHostRedirect(t *testing.T) {
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	var targetHeaders http.Header
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer foreign.Close()

	var sameHostHeaders http.Header
	var origin *httptest.Server
	origin = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/same" {
			sameHostHeaders = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/to-same" {
			http.Redirect(w, r, origin.URL+"/same", http.StatusFound)
			return
		}
		http.Redirect(w, r, foreign.URL+"/landing", http.StatusFound)
	}))
	defer origin.Close()

	for _, authType := range []string{"bearer", "header"} {
		t.Run(authType, func(t *testing.T) {
			cfg := &notification.CustomWebhookChannelConfig{
				Endpoint:      origin.URL + "/to-foreign",
				Method:        "GET",
				Format:        "text",
				Template:      "{{title}}",
				AuthType:      authType,
				AuthToken:     "secret-token",
				AuthHeaderKey: "X-Custom-Auth",
				Headers:       `{"Cookie":"sid=secret","X-Extra-Secret":"extra-val"}`,
			}
			h := NewCustomWebhookChannelHandler(cfg)
			if err := h.Send(t.Context(), &notification.Notification{Title: "hi"}); err != nil {
				t.Fatalf("跨主机重定向 Send 失败：%v", err)
			}
			for _, stripped := range []string{"Authorization", "Cookie", "X-Custom-Auth", "X-Extra-Secret"} {
				if got := targetHeaders.Get(stripped); got != "" {
					t.Fatalf("跨主机重定向泄露了敏感请求头 %s=%q", stripped, got)
				}
			}

			// 同主机重定向应保留鉴权头。
			cfgSame := *cfg
			cfgSame.Endpoint = origin.URL + "/to-same"
			hSame := NewCustomWebhookChannelHandler(&cfgSame)
			if err := hSame.Send(t.Context(), &notification.Notification{Title: "hi"}); err != nil {
				t.Fatalf("同主机重定向 Send 失败：%v", err)
			}
			if sameHostHeaders.Get("X-Extra-Secret") != "extra-val" || sameHostHeaders.Get("Cookie") != "sid=secret" {
				t.Fatalf("同主机重定向不应丢失配置头：%v", sameHostHeaders)
			}
		})
	}
}

func TestMeoWAndServerChanEscapePathSegments(t *testing.T) {
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	var capturedRawPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedRawPath = r.URL.EscapedPath()
		_, _ = io.WriteString(w, `{"status":200,"code":0}`)
	}))
	defer server.Close()

	meow := NewMeoWChannelHandler(&notification.MeoWChannelConfig{
		Endpoint: server.URL + "/",
		Nickname: "alice/bob?admin=1#frag",
	})
	if err := meow.Send(t.Context(), &notification.Notification{Title: "t", Content: "c"}); err != nil {
		t.Fatalf("MeoW Send 失败：%v", err)
	}
	if capturedRawPath != "/alice%2Fbob%3Fadmin=1%23frag" {
		t.Fatalf("MeoW 路径未正确转义：%q", capturedRawPath)
	}

	sc := NewServerChanChannelHandler(&notification.ServerChanChannelConfig{
		Endpoint: server.URL + "/",
		SCKEY:    "key/with?special#chars",
	})
	if err := sc.Send(t.Context(), &notification.Notification{Title: "t", Content: "c"}); err != nil {
		t.Fatalf("ServerChan Send 失败：%v", err)
	}
	if capturedRawPath != "/key%2Fwith%3Fspecial%23chars.send" {
		t.Fatalf("ServerChan SCKEY 未正确转义：%q", capturedRawPath)
	}
}

func TestNotificationHandlersUseConfiguredProxyAndRejectInvalidProxy(t *testing.T) {
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	var proxiedCount int
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxiedCount++
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"status":200,"code":0}`)
	}))
	defer proxyServer.Close()

	meow := NewMeoWChannelHandler(&notification.MeoWChannelConfig{Endpoint: "http://upstream.invalid", Nickname: "n"})
	if err := meow.SetProxyURL(proxyServer.URL); err != nil {
		t.Fatalf("设置有效代理失败：%v", err)
	}
	if err := meow.Send(t.Context(), &notification.Notification{Title: "t", Content: "c"}); err != nil {
		t.Fatalf("经由 HTTP 代理发送失败：%v", err)
	}
	if proxiedCount != 1 {
		t.Fatalf("代理未收到请求，proxiedCount=%d", proxiedCount)
	}

	bark := NewBarkChannelHandler(&notification.BarkChannelConfig{ServerURL: "http://upstream.invalid", DeviceKey: "k"})
	if err := bark.SetProxyURL(proxyServer.URL); err != nil {
		t.Fatalf("Bark 设置有效代理失败：%v", err)
	}
	if err := bark.Send(t.Context(), &notification.Notification{Title: "t", Content: "c"}); err != nil {
		t.Fatalf("Bark 经由 HTTP 代理发送失败：%v", err)
	}
	if proxiedCount != 2 {
		t.Fatalf("Bark 代理未收到请求，proxiedCount=%d", proxiedCount)
	}

	sc := NewServerChanChannelHandler(&notification.ServerChanChannelConfig{Endpoint: "http://upstream.invalid", SCKEY: "k"})
	if err := sc.SetProxyURL(proxyServer.URL); err != nil {
		t.Fatalf("ServerChan 设置有效代理失败：%v", err)
	}
	if err := sc.Send(t.Context(), &notification.Notification{Title: "t", Content: "c"}); err != nil {
		t.Fatalf("ServerChan 经由 HTTP 代理发送失败：%v", err)
	}
	if proxiedCount != 3 {
		t.Fatalf("ServerChan 代理未收到请求，proxiedCount=%d", proxiedCount)
	}

	webhook := NewCustomWebhookChannelHandler(&notification.CustomWebhookChannelConfig{
		Endpoint: "http://upstream.invalid/hook", Method: "POST", Format: "text", Template: "{{title}}",
	})
	if err := webhook.SetProxyURL(proxyServer.URL); err != nil {
		t.Fatalf("Webhook 设置有效代理失败：%v", err)
	}
	if err := webhook.Send(t.Context(), &notification.Notification{Title: "t", Content: "c"}); err != nil {
		t.Fatalf("Webhook 经由 HTTP 代理发送失败：%v", err)
	}
	if proxiedCount != 4 {
		t.Fatalf("Webhook 代理未收到请求，proxiedCount=%d", proxiedCount)
	}

	// 非法代理不得静默回退直连，必须返回错误。
	if err := webhook.SetProxyURL("://invalid-proxy"); err == nil {
		t.Fatal("非法代理地址应返回错误")
	}
	if err := webhook.Send(t.Context(), &notification.Notification{Title: "t", Content: "c"}); err == nil {
		t.Fatal("代理无效时 Send 不得回退直连")
	}
}

func TestCustomWebhookStripsAuthHeadersOnHTTPSDowngradeSameHostPort(t *testing.T) {
	cfg := &notification.CustomWebhookChannelConfig{
		Endpoint:      "https://example.invalid:8443/hook",
		Method:        "POST",
		Format:        "text",
		Template:      "{{title}}",
		AuthType:      "bearer",
		AuthToken:     "secret-token",
		AuthHeaderKey: "X-Custom-Auth",
		Headers:       `{"Cookie":"sid=secret","X-Extra-Secret":"extra-val"}`,
	}
	h := NewCustomWebhookChannelHandler(cfg)
	checkRedirect := h.redirectChecker()

	originReq, err := http.NewRequest(http.MethodPost, "https://example.invalid:8443/hook", nil)
	if err != nil {
		t.Fatal(err)
	}

	// 同主机同端口 HTTPS -> HTTP 降级必须剥离全部认证和自定义敏感头。
	downgradeReq, err := http.NewRequest(http.MethodGet, "http://example.invalid:8443/landing", nil)
	if err != nil {
		t.Fatal(err)
	}
	downgradeReq.Header.Set("Authorization", "Bearer secret-token")
	downgradeReq.Header.Set("Proxy-Authorization", "Basic c2VjcmV0")
	downgradeReq.Header.Set("Cookie", "sid=secret")
	downgradeReq.Header.Set("X-Custom-Auth", "secret-token")
	downgradeReq.Header.Set("X-Extra-Secret", "extra-val")
	downgradeReq.Header.Set("X-Public", "keep")

	if err := checkRedirect(downgradeReq, []*http.Request{originReq}); err != nil {
		t.Fatalf("redirectChecker 返回意外错误：%v", err)
	}
	for _, stripped := range []string{"Authorization", "Proxy-Authorization", "Cookie", "X-Custom-Auth", "X-Extra-Secret"} {
		if got := downgradeReq.Header.Get(stripped); got != "" {
			t.Fatalf("HTTPS -> HTTP 同主机同端口降级泄露了敏感请求头 %s=%q", stripped, got)
		}
	}
	if downgradeReq.Header.Get("X-Public") != "keep" {
		t.Fatalf("非敏感头不应被误删：%q", downgradeReq.Header.Get("X-Public"))
	}

	// 同协议同主机同端口（含大小写差异）重定向应保留鉴权头。
	sameOriginReq, err := http.NewRequest(http.MethodGet, "HTTPS://EXAMPLE.INVALID:8443/next", nil)
	if err != nil {
		t.Fatal(err)
	}
	sameOriginReq.Header.Set("Authorization", "Bearer secret-token")
	sameOriginReq.Header.Set("Cookie", "sid=secret")
	if err := checkRedirect(sameOriginReq, []*http.Request{originReq}); err != nil {
		t.Fatalf("同源重定向返回意外错误：%v", err)
	}
	if sameOriginReq.Header.Get("Authorization") != "Bearer secret-token" || sameOriginReq.Header.Get("Cookie") != "sid=secret" {
		t.Fatalf("同协议同主机同端口重定向不应剥离鉴权头：%v", sameOriginReq.Header)
	}
}
