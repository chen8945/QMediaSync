package https

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"qmediasync/internal/proxy/emby302/util/bytess"
)

const MaxExtractReqBodyBytes = 8 << 20 // 8 MiB

type restoredReqBody struct {
	io.Reader
	io.Closer
}

// ExtractReqBody 克隆并提取请求体, 返回一个新的可被读取的流
// 当请求体超过 MaxExtractReqBodyBytes 时跳过提取并将已读前缀与原始流无损拼接返回
func ExtractReqBody(r io.ReadCloser) ([]byte, io.ReadCloser, error) {
	if r == nil {
		return nil, nil, nil
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(r, MaxExtractReqBodyBytes+1))
	if err != nil {
		_ = r.Close()
		return nil, nil, err
	}
	if len(bodyBytes) > MaxExtractReqBodyBytes {
		return nil, restoredReqBody{
			Reader: io.MultiReader(bytes.NewReader(bodyBytes), r),
			Closer: r,
		}, nil
	}

	_ = r.Close()
	newBody := io.NopCloser(bytes.NewBuffer(bodyBytes))
	return bodyBytes, newBody, nil
}

// ClientRequestHost 获取客户端请求的 Host
func ClientRequestHost(r *http.Request) string {
	if r == nil {
		return ""
	}

	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}

	return fmt.Sprintf("%s://%s", scheme, r.Host)
}

// ClientRequestUrl 获取客户端请求的完整地址
func ClientRequestUrl(r *http.Request) string {
	if r == nil {
		return ""
	}
	return fmt.Sprintf("%s%s", ClientRequestHost(r), r.URL.String())
}

// IsErrorStatus 判断一个请求响应是否是错误响应
//
// 判断标准是响应码以 4xx 5xx 开头
func IsErrorStatus(code int) bool {
	str := strconv.Itoa(code)
	return strings.HasPrefix(str, "4") || strings.HasPrefix(str, "5")
}

func isReservedCookieName(name string) bool {
	return name == "auth_token" || name == "csrf_token"
}

func isReservedOutboundHeader(key string) bool {
	return strings.EqualFold(key, "Cookie") ||
		strings.EqualFold(key, "X-API-Key") ||
		strings.EqualFold(key, "X-CSRF-Token") ||
		strings.EqualFold(key, "X-Restore-Receipt")
}

func isReservedSetCookie(raw string) bool {
	if cookie, err := http.ParseSetCookie(raw); err == nil {
		return isReservedCookieName(cookie.Name)
	}
	name, _, ok := strings.Cut(raw, "=")
	return ok && isReservedCookieName(strings.TrimSpace(name))
}

// SanitizeOutboundHeader 克隆请求头并移除 QMS 保留头与会话 Cookie，不修改原请求头。
func SanitizeOutboundHeader(src http.Header) http.Header {
	if src == nil {
		return make(http.Header)
	}
	dst := src.Clone()
	StripReservedOutboundHeaders(dst)
	return dst
}

// StripReservedOutboundHeaders 原地清理已克隆出站请求头中的 QMS 保留头与会话 Cookie。
func StripReservedOutboundHeaders(h http.Header) {
	if h == nil {
		return
	}
	var cookieValues []string
	for key, values := range h {
		if strings.EqualFold(key, "Cookie") {
			cookieValues = append(cookieValues, values...)
			delete(h, key)
			continue
		}
		if isReservedOutboundHeader(key) {
			delete(h, key)
		}
	}
	if len(cookieValues) > 0 {
		req := &http.Request{Header: http.Header{"Cookie": cookieValues}}
		target := &http.Request{Header: h}
		for _, cookie := range req.Cookies() {
			if !isReservedCookieName(cookie.Name) {
				target.AddCookie(cookie)
			}
		}
	}
}

// StripReservedSetCookies 从响应头中移除 QMS 保留会话 Cookie 的 Set-Cookie 指令。
func StripReservedSetCookies(h http.Header) {
	if h == nil {
		return
	}
	var kept []string
	found := false
	for key, values := range h {
		if !strings.EqualFold(key, "Set-Cookie") {
			continue
		}
		found = true
		for _, raw := range values {
			if !isReservedSetCookie(raw) {
				kept = append(kept, raw)
			}
		}
		delete(h, key)
	}
	if found && len(kept) > 0 {
		h["Set-Cookie"] = kept
	}
}

// CloneHeader 将 HTTP 头部克隆到 Web 响应头中，并剥离 QMS 保留的 Set-Cookie。
func CloneHeader(dst http.ResponseWriter, src http.Header) {
	if dst == nil || src == nil {
		return
	}
	setCookieCleared := false
	for key, values := range src {
		if strings.EqualFold(key, "Set-Cookie") {
			if !setCookieCleared {
				dst.Header().Del("Set-Cookie")
				setCookieCleared = true
			}
			for _, value := range values {
				if !isReservedSetCookie(value) {
					dst.Header().Add("Set-Cookie", value)
				}
			}
			continue
		}
		dst.Header().Del(key)
		for _, value := range values {
			dst.Header().Add(key, value)
		}
	}
}

// ProxyRequest 代理请求, 返回远程响应
func ProxyRequest(r *http.Request, remote string, clients ...*http.Client) (*http.Response, error) {
	if r == nil || remote == "" {
		return nil, errors.New("参数为空")
	}

	// 1 解析远程地址
	rawUrl := remote + r.RequestURI
	_, err := url.Parse(rawUrl)
	if err != nil {
		return nil, fmt.Errorf("解析远程地址失败: %v", err)
	}

	// 2 发送请求（基于脱敏克隆头，不修改原始请求头）
	request := Request(r.Method, rawUrl)
	if len(clients) > 0 {
		request.Client(clients[0])
	}
	return request.
		Header(SanitizeOutboundHeader(r.Header)).
		Body(r.Body).
		Context(r.Context()).
		Do()
}

// ProxyPass 代理转发请求
func ProxyPass(r *http.Request, w http.ResponseWriter, remote string, clients ...*http.Client) error {
	if r == nil || remote == "" {
		return errors.New("参数为空")
	}

	// 1 代理请求
	resp, err := ProxyRequest(r, remote, clients...)
	if err != nil {
		return fmt.Errorf("代理请求失败: %w", err)
	}
	defer resp.Body.Close()

	// 2 回写响应头
	CloneHeader(w, resp.Header)
	w.WriteHeader(resp.StatusCode)

	// 3 回写响应体
	buf := bytess.CommonFixedBuffer()
	defer buf.PutBack()
	_, err = io.CopyBuffer(w, resp.Body, buf.Bytes())
	return err
}
