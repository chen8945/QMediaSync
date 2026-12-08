package httpapi

import (
	"net"
	"net/netip"
	"strings"

	"github.com/gin-gonic/gin"

	configruntime "qmediasync/internal/config/runtime"
)

// ClientIP 按受信任代理配置解析真实客户端 IP；仅在直连对端命中受信任代理时才解析转发头。
func ClientIP(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	peer, ok := parseRemoteAddr(c.Request.RemoteAddr)
	if !ok {
		return ""
	}
	sec := configruntime.CurrentAccessSecurity()
	if !sec.IsTrustedProxy(peer) {
		return peer.String()
	}

	var xffEntries []string
	hasXFF := false
	for _, headerVal := range c.Request.Header.Values("X-Forwarded-For") {
		if strings.TrimSpace(headerVal) == "" {
			continue
		}
		hasXFF = true
		xffEntries = append(xffEntries, strings.Split(headerVal, ",")...)
	}
	if hasXFF {
		var lastValid netip.Addr
		for i := len(xffEntries) - 1; i >= 0; i-- {
			addr, valid := parseForwardedIP(xffEntries[i])
			if !valid {
				if lastValid.IsValid() {
					return lastValid.String()
				}
				return peer.String()
			}
			lastValid = addr
			if !sec.IsTrustedProxy(addr) {
				return addr.String()
			}
		}
		if lastValid.IsValid() {
			return lastValid.String()
		}
		return peer.String()
	}

	if rawRealIP := strings.TrimSpace(c.Request.Header.Get("X-Real-IP")); rawRealIP != "" {
		if addr, valid := parseForwardedIP(rawRealIP); valid {
			return addr.String()
		}
	}
	return peer.String()
}

// RequestScheme 返回当前请求的外部协议（"http" 或 "https"）；仅在直连对端命中受信任代理时才采信 X-Forwarded-Proto。
func RequestScheme(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return "http"
	}
	if c.Request.TLS != nil {
		return "https"
	}
	peer, ok := parseRemoteAddr(c.Request.RemoteAddr)
	if !ok || !configruntime.CurrentAccessSecurity().IsTrustedProxy(peer) {
		return "http"
	}
	for _, headerVal := range c.Request.Header.Values("X-Forwarded-Proto") {
		for part := range strings.SplitSeq(headerVal, ",") {
			proto := strings.ToLower(strings.TrimSpace(part))
			if proto == "" {
				continue
			}
			if proto == "https" || proto == "http" {
				return proto
			}
			return "http"
		}
	}
	return "http"
}

// IsHTTPS 判断当前请求是否经由直接 TLS 或受信任代理的 HTTPS 入口到达。
func IsHTTPS(c *gin.Context) bool {
	return RequestScheme(c) == "https"
}

func parseRemoteAddr(remoteAddr string) (netip.Addr, bool) {
	raw := strings.TrimSpace(remoteAddr)
	if raw == "" {
		return netip.Addr{}, false
	}
	if ap, err := netip.ParseAddrPort(raw); err == nil {
		return ap.Addr().Unmap(), true
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		if addr, err := netip.ParseAddr(strings.TrimSpace(host)); err == nil {
			return addr.Unmap(), true
		}
	}
	if addr, err := netip.ParseAddr(raw); err == nil {
		return addr.Unmap(), true
	}
	return netip.Addr{}, false
}

func parseForwardedIP(raw string) (netip.Addr, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(trimmed)
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}
