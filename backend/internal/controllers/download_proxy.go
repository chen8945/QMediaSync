package controllers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/requests"
	v115open "qmediasync/internal/v115/openapi"
	"qmediasync/internal/validation"
)

const maxProxy115Tickets = 4096

type proxy115TicketEntry struct {
	target    string
	baidupan  bool
	expiresAt time.Time
}

var (
	originalDefaultTransport = http.DefaultTransport
	proxy115SharedTransport  = newProxy115SharedTransport()
	proxyTicketMu            sync.Mutex
	proxyTickets             = make(map[string]proxy115TicketEntry)
)

func newProxy115SharedTransport() *http.Transport {
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		cloned := base.Clone()
		cloned.ResponseHeaderTimeout = 60 * time.Second
		return cloned
	}
	return &http.Transport{
		ResponseHeaderTimeout: 60 * time.Second,
	}
}

func proxy115Transport() http.RoundTripper {
	// 单测通过替换 http.DefaultTransport 注入 Mock 时保持兼容，其余情况使用带首包超时的共享 Transport。
	if http.DefaultTransport != originalDefaultTransport {
		return http.DefaultTransport
	}
	return proxy115SharedTransport
}

func issueProxy115Ticket(target string, baidupan bool, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	ticket := hex.EncodeToString(raw)
	now := time.Now()
	expiresAt := now.Add(ttl)

	proxyTicketMu.Lock()
	defer proxyTicketMu.Unlock()
	if len(proxyTickets) >= maxProxy115Tickets {
		for k, v := range proxyTickets {
			if now.After(v.expiresAt) {
				delete(proxyTickets, k)
			}
		}
		for len(proxyTickets) >= maxProxy115Tickets {
			var oldestKey string
			var oldestExp time.Time
			for k, v := range proxyTickets {
				if oldestKey == "" || v.expiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = v.expiresAt
				}
			}
			if oldestKey == "" {
				break
			}
			delete(proxyTickets, oldestKey)
		}
	}
	proxyTickets[ticket] = proxy115TicketEntry{
		target:    target,
		baidupan:  baidupan,
		expiresAt: expiresAt,
	}
	return ticket, nil
}

func resolveProxy115Ticket(ticket string) (proxy115TicketEntry, bool) {
	now := time.Now()
	proxyTicketMu.Lock()
	defer proxyTicketMu.Unlock()
	entry, ok := proxyTickets[ticket]
	if !ok {
		return proxy115TicketEntry{}, false
	}
	if now.After(entry.expiresAt) {
		delete(proxyTickets, ticket)
		return proxy115TicketEntry{}, false
	}
	return entry, true
}

func isProxy115SkippedHeader(name string) bool {
	switch strings.ToLower(name) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailer", "transfer-encoding", "upgrade",
		"set-cookie", "set-cookie2":
		return true
	default:
		return false
	}
}

func Proxy115(c *gin.Context) {
	var proxyReq requests.Proxy115Request
	if err := c.ShouldBindQuery(&proxyReq); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if proxyReq.Ticket != "" && proxyReq.URL != "" {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "不能同时提供 url 和 ticket 参数", FieldErrors: []httpapi.FieldError{{Field: "url", Message: "不能同时提供 url 和 ticket 参数"}}})
		return
	}
	if proxyReq.URL == "" && proxyReq.Ticket == "" {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "缺少 URL 参数", FieldErrors: []httpapi.FieldError{{Field: "url", Message: "缺少 URL 参数"}}})
		return
	}
	if err := proxyReq.Validate(); err != nil {
		msg := "只允许反代 115 或百度网盘下载链接"
		if proxyReq.Ticket != "" {
			msg = "代理票据格式无效"
		}
		httpapi.Failure(c, http.StatusForbidden, httpapi.Error{Code: ErrorCodeForbidden, Message: msg, Cause: err})
		return
	}
	target := proxyReq.URL
	if proxyReq.Ticket != "" {
		entry, ok := resolveProxy115Ticket(proxyReq.Ticket)
		if !ok {
			httpapi.Failure(c, http.StatusForbidden, httpapi.Error{Code: ErrorCodeForbidden, Message: "代理票据无效或已过期"})
			return
		}
		if err := validation.DownloadProxyURL("url", entry.target); err != nil {
			httpapi.Failure(c, http.StatusForbidden, httpapi.Error{Code: ErrorCodeForbidden, Message: "只允许反代 115 或百度网盘下载链接", Cause: err})
			return
		}
		target = entry.target
		if entry.baidupan && proxyReq.BaiduPan == "" {
			proxyReq.BaiduPan = "1"
		}
	}
	targetURL, _ := url.Parse(target) // 已通过下载域名白名单校验。
	helpers.AppLogger.Infof("反代网盘下载链接：host=%s", targetURL.Hostname())
	// 创建请求
	method := http.MethodGet
	if c.Request.Method == http.MethodHead {
		method = http.MethodHead
	}
	req, err := http.NewRequestWithContext(c.Request.Context(), method, target, nil)
	if err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "请求创建失败", Cause: err})
		return
	}
	// 仅转发 Range、Referer，避免将浏览器 Cookie 泄露给网盘。
	for k, v := range c.Request.Header {
		if k == "Range" || k == "Referer" {
			req.Header[k] = v
		}
	}
	if proxyReq.BaiduPan != "" {
		req.Header.Set("User-Agent", "pan.baidu.com")
	} else {
		req.Header.Set("User-Agent", v115open.DEFAULTUA)
	}
	// 发起请求，重定向后的 URL 仍需保持在网盘下载域名白名单内；流式传输不设整体 Timeout，依赖首包超时与请求上下文取消。
	client := &http.Client{
		Transport:     proxy115Transport(),
		CheckRedirect: validateProxy115Redirect,
	}
	resp, err := client.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		status, code := http.StatusBadGateway, "DOWNLOAD_PROXY_FAILED"
		if !errors.Is(err, context.Canceled) {
			// Do 返回的 url.Error 也实现 net.Error；先解开它，避免遮住底层超时。
			if timeout, ok := errors.AsType[net.Error](errors.Unwrap(err)); errors.Is(err, context.DeadlineExceeded) || ok && timeout.Timeout() {
				status, code = http.StatusGatewayTimeout, "UPSTREAM_TIMEOUT"
			}
		}
		httpapi.Failure(c, status, httpapi.Error{Code: code, Message: "反代请求失败", Cause: err})
		return
	}
	defer resp.Body.Close()
	// 剥离 Set-Cookie 与逐跳头，避免上游响应向 QMS 源注入 Cookie。
	for k, v := range resp.Header {
		if isProxy115SkippedHeader(k) {
			continue
		}
		for _, vv := range v {
			c.Writer.Header().Add(k, vv)
		}
	}
	c.Writer.Header().Set("X-Content-Type-Options", "nosniff")
	c.Writer.Header().Set("Content-Security-Policy", "sandbox")
	c.Status(resp.StatusCode)
	if method == http.MethodHead {
		return
	}
	// 复制响应内容
	if _, copyErr := io.Copy(c.Writer, resp.Body); copyErr != nil {
		if errors.Is(copyErr, context.Canceled) || c.Request.Context().Err() != nil {
			helpers.AppLogger.Debugf("反代网盘下载流传输已取消：host=%s，原因=%s", targetURL.Hostname(), helpers.SafeLogError(copyErr))
		} else {
			helpers.AppLogger.Warnf("反代网盘下载流传输失败：host=%s，原因=%s", targetURL.Hostname(), helpers.SafeLogError(copyErr))
		}
	}
}

func validateProxy115Redirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("重定向次数过多")
	}
	if err := validation.DownloadProxyURL("url", req.URL.String()); err != nil {
		return fmt.Errorf("拒绝重定向到非 115/百度网盘下载链接：%w", err)
	}
	return nil
}

func validateProxy115Target(target string) (bool, string) {
	parsedURL, err := url.Parse(target)
	if err != nil || parsedURL.Host == "" {
		return false, ""
	}
	host := strings.ToLower(strings.TrimSuffix(parsedURL.Hostname(), "."))
	if err := validation.DownloadProxyURL("url", target); err != nil {
		return false, host
	}
	return true, host
}
