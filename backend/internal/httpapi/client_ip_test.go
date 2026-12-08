package httpapi

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	configruntime "qmediasync/internal/config/runtime"
)

func newTestGinContext(remoteAddr string, headers map[string][]string, withTLS bool) *gin.Context {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	req.RemoteAddr = remoteAddr
	if withTLS {
		req.TLS = &tls.ConnectionState{}
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	c.Request = req
	return c
}

func TestClientIPAndSchemeDefaultTrustedProxies(t *testing.T) {
	configruntime.Reset()
	t.Cleanup(configruntime.Reset)

	t.Run("nil 上下文和空 RemoteAddr 安全返回默认值", func(t *testing.T) {
		if got := ClientIP(nil); got != "" {
			t.Fatalf("ClientIP(nil) = %q, want empty", got)
		}
		if got := RequestScheme(nil); got != "http" {
			t.Fatalf("RequestScheme(nil) = %q, want http", got)
		}
		if IsHTTPS(nil) {
			t.Fatal("IsHTTPS(nil) = true, want false")
		}
		c := newTestGinContext("", map[string][]string{"X-Forwarded-For": {"203.0.113.1"}, "X-Forwarded-Proto": {"https"}}, false)
		if got := ClientIP(c); got != "" {
			t.Fatalf("空 RemoteAddr ClientIP = %q, want empty", got)
		}
		if got := RequestScheme(c); got != "http" {
			t.Fatalf("空 RemoteAddr RequestScheme = %q, want http", got)
		}
	})

	t.Run("直连公网客户端伪造转发头一律忽略", func(t *testing.T) {
		c := newTestGinContext("198.51.100.10:54321", map[string][]string{
			"X-Forwarded-For":   {"1.2.3.4, 203.0.113.9"},
			"X-Real-IP":         {"203.0.113.8"},
			"X-Forwarded-Proto": {"https"},
		}, false)
		if got := ClientIP(c); got != "198.51.100.10" {
			t.Fatalf("公网直连 ClientIP = %q, want 198.51.100.10", got)
		}
		if got := RequestScheme(c); got != "http" {
			t.Fatalf("公网直连伪造 X-Forwarded-Proto 应被忽略，got %q", got)
		}
		if IsHTTPS(c) {
			t.Fatal("公网直连伪造 X-Forwarded-Proto 不应判定为 HTTPS")
		}
	})

	t.Run("单跳受信任代理自右向左剥离并忽略客户端伪造前缀", func(t *testing.T) {
		c := newTestGinContext("127.0.0.1:43210", map[string][]string{
			"X-Forwarded-For":   {"1.1.1.1, 203.0.113.25"},
			"X-Real-IP":         {"203.0.113.99"},
			"X-Forwarded-Proto": {" Https , http "},
		}, false)
		if got := ClientIP(c); got != "203.0.113.25" {
			t.Fatalf("单跳代理 ClientIP = %q, want 203.0.113.25", got)
		}
		if got := RequestScheme(c); got != "https" {
			t.Fatalf("单跳受信任代理 RequestScheme = %q, want https", got)
		}
		if !IsHTTPS(c) {
			t.Fatal("单跳受信任代理 X-Forwarded-Proto=Https 应判定为 HTTPS")
		}
	})

	t.Run("多跳受信任代理剥离私网代理并返回首个非受信任客户端 IP", func(t *testing.T) {
		c := newTestGinContext("172.18.0.5:38210", map[string][]string{
			"X-Forwarded-For": {"198.51.100.1, 203.0.113.42", "10.0.0.8, 192.168.10.2"},
		}, false)
		if got := ClientIP(c); got != "203.0.113.42" {
			t.Fatalf("多跳代理 ClientIP = %q, want 203.0.113.42", got)
		}
	})

	t.Run("转发链全部为受信任代理时返回最左侧合法 IP", func(t *testing.T) {
		c := newTestGinContext("[::1]:54321", map[string][]string{
			"X-Forwarded-For": {"10.1.2.3, 192.168.1.10, fc00::1"},
		}, false)
		if got := ClientIP(c); got != "10.1.2.3" {
			t.Fatalf("全代理链 ClientIP = %q, want 10.1.2.3", got)
		}
	})

	t.Run("转发链存在非法项时在非法处停止并返回最后一个合法 IP 或对端 IP", func(t *testing.T) {
		cPartial := newTestGinContext("127.0.0.1:1234", map[string][]string{
			"X-Forwarded-For": {"bad-ip, 10.0.0.5"},
		}, false)
		if got := ClientIP(cPartial); got != "10.0.0.5" {
			t.Fatalf("部分非法转发链 ClientIP = %q, want 10.0.0.5", got)
		}

		cRightmostInvalid := newTestGinContext("127.0.0.1:1234", map[string][]string{
			"X-Forwarded-For": {"203.0.113.7, not-an-ip"},
			"X-Real-IP":       {"203.0.113.8"},
		}, false)
		if got := ClientIP(cRightmostInvalid); got != "127.0.0.1" {
			t.Fatalf("最右侧非法转发链 ClientIP = %q, want 127.0.0.1", got)
		}
	})

	t.Run("缺少 X-Forwarded-For 时回退检查 X-Real-IP 或对端 IP", func(t *testing.T) {
		cValid := newTestGinContext("10.0.0.2:8080", map[string][]string{
			"X-Real-IP": {"203.0.113.55"},
		}, false)
		if got := ClientIP(cValid); got != "203.0.113.55" {
			t.Fatalf("X-Real-IP ClientIP = %q, want 203.0.113.55", got)
		}

		cInvalid := newTestGinContext("10.0.0.2:8080", map[string][]string{
			"X-Real-IP": {"invalid-ip"},
		}, false)
		if got := ClientIP(cInvalid); got != "10.0.0.2" {
			t.Fatalf("非法 X-Real-IP 应回退对端 IP，got %q", got)
		}
	})

	t.Run("IPv4-mapped IPv6 地址正确归一化并参与受信任代理匹配", func(t *testing.T) {
		c := newTestGinContext("[::ffff:127.0.0.1]:54321", map[string][]string{
			"X-Forwarded-For":   {"::ffff:203.0.113.77, ::ffff:10.0.0.9"},
			"X-Forwarded-Proto": {"https"},
		}, false)
		if got := ClientIP(c); got != "203.0.113.77" {
			t.Fatalf("IPv4-mapped IPv6 ClientIP = %q, want 203.0.113.77", got)
		}
		if !IsHTTPS(c) {
			t.Fatal("IPv4-mapped IPv6 回环代理应命中受信任代理并采信 HTTPS")
		}
	})

	t.Run("直连 TLS 始终返回 https 而不依赖代理信任列表", func(t *testing.T) {
		c := newTestGinContext("198.51.100.10:443", map[string][]string{
			"X-Forwarded-Proto": {"http"},
		}, true)
		if got := RequestScheme(c); got != "https" || !IsHTTPS(c) {
			t.Fatalf("直连 TLS RequestScheme = %q, want https", got)
		}
	})

	t.Run("多值 X-Forwarded-Proto 头跳过前导空值并采信首个非空协议令牌", func(t *testing.T) {
		cMulti := newTestGinContext("127.0.0.1:43210", map[string][]string{
			"X-Forwarded-Proto": {"", "https"},
		}, false)
		if got := RequestScheme(cMulti); got != "https" || !IsHTTPS(cMulti) {
			t.Fatalf("多头 [\"\", \"https\"] RequestScheme = %q, want https", got)
		}

		cComma := newTestGinContext("127.0.0.1:43210", map[string][]string{
			"X-Forwarded-Proto": {"https, http"},
		}, false)
		if got := RequestScheme(cComma); got != "https" || !IsHTTPS(cComma) {
			t.Fatalf("单头 [\"https, http\"] RequestScheme = %q, want https", got)
		}

		cLeadingComma := newTestGinContext("127.0.0.1:43210", map[string][]string{
			"X-Forwarded-Proto": {" , ", "  http , https "},
		}, false)
		if got := RequestScheme(cLeadingComma); got != "http" || IsHTTPS(cLeadingComma) {
			t.Fatalf("多头 [\" , \", \"  http , https \"] RequestScheme = %q, want http", got)
		}

		cInvalidFirst := newTestGinContext("127.0.0.1:43210", map[string][]string{
			"X-Forwarded-Proto": {"ftp, https"},
		}, false)
		if got := RequestScheme(cInvalidFirst); got != "http" || IsHTTPS(cInvalidFirst) {
			t.Fatalf("首个非空令牌非法时应回退 http，got %q", got)
		}
	})
}

func TestClientIPAndSchemeHotPublishedTrustedProxies(t *testing.T) {
	configruntime.Reset()
	t.Cleanup(configruntime.Reset)

	t.Run("热发布自定义公网代理网段后立即生效", func(t *testing.T) {
		snap := configruntime.DefaultAppSettingsSnapshot()
		sec, err := configruntime.NewAccessSecuritySnapshot(nil, []string{"198.51.100.0/24"})
		if err != nil {
			t.Fatalf("构造 AccessSecuritySnapshot 失败: %v", err)
		}
		snap.AccessSecurity = sec
		configruntime.Publish(snap)

		// 自定义受信任代理被采信
		cTrusted := newTestGinContext("198.51.100.20:1234", map[string][]string{
			"X-Forwarded-For":   {"203.0.113.88"},
			"X-Forwarded-Proto": {"https"},
		}, false)
		if got := ClientIP(cTrusted); got != "203.0.113.88" {
			t.Fatalf("热发布自定义代理 ClientIP = %q, want 203.0.113.88", got)
		}
		if !IsHTTPS(cTrusted) {
			t.Fatal("热发布自定义代理应采信 X-Forwarded-Proto=https")
		}

		// 不在自定义列表中的 127.0.0.1 不再被信任
		cLoopback := newTestGinContext("127.0.0.1:1234", map[string][]string{
			"X-Forwarded-For":   {"203.0.113.88"},
			"X-Forwarded-Proto": {"https"},
		}, false)
		if got := ClientIP(cLoopback); got != "127.0.0.1" {
			t.Fatalf("未纳入自定义列表的回环地址不应采信 XFF，got %q", got)
		}
		if IsHTTPS(cLoopback) {
			t.Fatal("未纳入自定义列表的回环地址不应采信 X-Forwarded-Proto")
		}
	})

	t.Run("显式发布空受信任代理列表时拒绝信任任何代理", func(t *testing.T) {
		snap := configruntime.DefaultAppSettingsSnapshot()
		snap.AccessSecurity = configruntime.AccessSecuritySnapshot{
			TrustedProxyCIDRs: []string{},
		}
		configruntime.Publish(snap)

		c := newTestGinContext("127.0.0.1:1234", map[string][]string{
			"X-Forwarded-For":   {"203.0.113.66"},
			"X-Real-IP":         {"203.0.113.67"},
			"X-Forwarded-Proto": {"https"},
		}, false)
		if got := ClientIP(c); got != "127.0.0.1" {
			t.Fatalf("空受信任代理列表 ClientIP = %q, want 127.0.0.1", got)
		}
		if got := RequestScheme(c); got != "http" || IsHTTPS(c) {
			t.Fatalf("空受信任代理列表 RequestScheme = %q, want http", got)
		}
	})
}
