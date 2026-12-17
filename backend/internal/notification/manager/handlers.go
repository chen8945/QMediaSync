package notificationmanager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"qmediasync/internal/helpers"
	"qmediasync/internal/notification"
)

const (
	maxNotificationResponseBodyBytes = 8 << 20 // 8 MiB
	maxNotificationLogSnippetBytes   = 4096    // 4 KiB
	notificationHTTPTimeout          = 15 * time.Second
)

func readBoundedNotificationResponse(body io.Reader) ([]byte, error) {
	if body == nil {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(body, maxNotificationResponseBodyBytes+1))
	if err != nil {
		return data, err
	}
	if len(data) > maxNotificationResponseBodyBytes {
		return data[:maxNotificationResponseBodyBytes], fmt.Errorf("响应体超过 %s 限制", helpers.FormatBytes(maxNotificationResponseBodyBytes))
	}
	return data, nil
}

func truncateNotificationSnippet(data []byte) string {
	if len(data) <= maxNotificationLogSnippetBytes {
		return string(data)
	}
	s := string(data[:maxNotificationLogSnippetBytes])
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "...(truncated)"
}

type notificationHTTPClientState struct {
	mu        sync.Mutex
	proxyURL  string
	client    *http.Client
	transport *http.Transport
	initErr   error
}

func (s *notificationHTTPClientState) configure(proxyURL string, checkRedirect func(*http.Request, []*http.Request) error) error {
	proxyURL = strings.TrimSpace(proxyURL)
	transport, initErr := helpers.GetProxyTransport(proxyURL)

	s.mu.Lock()
	oldTransport := s.transport
	s.proxyURL = proxyURL
	s.initErr = initErr
	if initErr != nil {
		s.client = nil
		s.transport = nil
	} else {
		client := &http.Client{
			Timeout:       notificationHTTPTimeout,
			CheckRedirect: checkRedirect,
			Transport:     transport,
		}
		s.client = client
		s.transport = transport
	}
	s.mu.Unlock()

	if oldTransport != nil && oldTransport != transport {
		oldTransport.CloseIdleConnections()
	}
	return initErr
}

func (s *notificationHTTPClientState) logSecrets() []string {
	s.mu.Lock()
	proxyURL := s.proxyURL
	s.mu.Unlock()
	if proxyURL == "" {
		return nil
	}
	secrets := []string{proxyURL}
	if parsed, err := url.Parse(proxyURL); err == nil && parsed != nil && parsed.User != nil {
		if user := parsed.User.Username(); user != "" {
			secrets = append(secrets, user)
		}
		if pass, ok := parsed.User.Password(); ok && pass != "" {
			secrets = append(secrets, pass)
		}
	}
	return secrets
}

func sanitizeNotificationRequestError(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	return helpers.SafeLogError(helpers.URLRequestErrorForLog(err), secrets...)
}

type channelLogSecretsProvider interface {
	logSecrets() []string
}

func handlerLogSecrets(handler ChannelHandler) []string {
	if provider, ok := handler.(channelLogSecretsProvider); ok {
		return provider.logSecrets()
	}
	return nil
}

func (s *notificationHTTPClientState) getClient(checkRedirect func(*http.Request, []*http.Request) error) (*http.Client, error) {
	s.mu.Lock()
	if s.initErr != nil {
		err := s.initErr
		s.mu.Unlock()
		return nil, err
	}
	if s.client != nil {
		client := s.client
		s.mu.Unlock()
		return client, nil
	}
	proxyURL := s.proxyURL
	s.mu.Unlock()

	if err := s.configure(proxyURL, checkRedirect); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client, s.initErr
}

func (s *notificationHTTPClientState) closeIdleConnections() {
	s.mu.Lock()
	transport := s.transport
	s.mu.Unlock()
	if transport != nil {
		transport.CloseIdleConnections()
	}
}

// ChannelHandler 通知渠道处理器接口
type ChannelHandler interface {
	Send(ctx context.Context, notification *notification.Notification) error
	GetChannelType() string
	IsHealthy() bool
}

// BackgroundHandler 如果渠道需要后台运行（如监听消息），则实现此接口
type BackgroundHandler interface {
	Start(ctx context.Context)
	Stop()
	Wait(context.Context) error
	Finished() bool
}

// MeoWChannelHandler MeoW 渠道处理器
type MeoWChannelHandler struct {
	config     *notification.MeoWChannelConfig
	httpClient notificationHTTPClientState
}

func NewMeoWChannelHandler(config *notification.MeoWChannelConfig) *MeoWChannelHandler {
	value := *config
	if value.Endpoint == "" {
		value.Endpoint = "http://api.chuckfang.com"
	}
	h := &MeoWChannelHandler{
		config: &value,
	}
	_ = h.httpClient.configure("", nil)
	return h
}

func newMeoWChannelHandlerWithProxy(config *notification.MeoWChannelConfig, proxyURL string) (*MeoWChannelHandler, error) {
	h := NewMeoWChannelHandler(config)
	if err := h.SetProxyURL(proxyURL); err != nil {
		return nil, err
	}
	return h, nil
}

// SetProxyURL 为 MeoW 渠道配置出站代理。
func (h *MeoWChannelHandler) SetProxyURL(proxyURL string) error {
	return h.httpClient.configure(proxyURL, nil)
}

func (h *MeoWChannelHandler) CloseIdleConnections() {
	h.httpClient.closeIdleConnections()
}

func (h *MeoWChannelHandler) GetChannelType() string {
	return "meow"
}

func (h *MeoWChannelHandler) IsHealthy() bool {
	if h.config.Nickname == "" {
		return false
	}
	return true
}

func (h *MeoWChannelHandler) logSecrets() []string {
	secrets := h.httpClient.logSecrets()
	if h.config != nil && h.config.Nickname != "" {
		secrets = append(secrets, h.config.Nickname)
		if escaped := url.PathEscape(h.config.Nickname); escaped != h.config.Nickname {
			secrets = append(secrets, escaped)
		}
	}
	return secrets
}

func (h *MeoWChannelHandler) Send(ctx context.Context, notification *notification.Notification) error {
	endpoint := fmt.Sprintf("%s/%s", strings.TrimRight(h.config.Endpoint, "/"), url.PathEscape(h.config.Nickname))
	secrets := h.logSecrets()

	payload := map[string]any{
		"title": notification.Title,
		"msg":   notification.Content,
	}

	if notification.Image != "" {
		payload["url"] = notification.Image
	}

	msgType := "text"
	if _, hasHtml := notification.Metadata["html"]; hasHtml {
		msgType = "html"
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("MeoW 消息编码失败：%v", err)
	}

	queryParams := url.Values{}
	queryParams.Set("msgType", msgType)

	client, err := h.httpClient.getClient(nil)
	if err != nil {
		return fmt.Errorf("MeoW 代理配置错误：%s", sanitizeNotificationRequestError(err, secrets...))
	}

	fullURL := endpoint
	if len(queryParams) > 0 {
		fullURL = endpoint + "?" + queryParams.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, "POST", fullURL, bytes.NewBuffer(jsonData))
	if err != nil {
		return fmt.Errorf("MeoW 创建请求失败：%s", sanitizeNotificationRequestError(err, secrets...))
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("MeoW 发送请求失败：%s", sanitizeNotificationRequestError(err, secrets...))
	}
	defer resp.Body.Close()

	body, readErr := readBoundedNotificationResponse(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("MeoW 返回错误：status=%d，body=%s", resp.StatusCode, helpers.SafeLogText(truncateNotificationSnippet(body), secrets...))
	}
	if readErr != nil {
		return fmt.Errorf("MeoW 读取响应失败：%s", helpers.SafeLogError(readErr, secrets...))
	}

	var result map[string]any
	_ = json.Unmarshal(body, &result)

	if status, ok := result["status"].(float64); ok && int(status) != 200 {
		return fmt.Errorf("MeoW 响应错误：%s", helpers.SafeLogText(fmt.Sprint(result), secrets...))
	}

	return nil
}

// BarkChannelHandler Bark 渠道处理器
type BarkChannelHandler struct {
	config     *notification.BarkChannelConfig
	httpClient notificationHTTPClientState
}

func NewBarkChannelHandler(config *notification.BarkChannelConfig) *BarkChannelHandler {
	value := *config
	if value.ServerURL == "" {
		value.ServerURL = "https://api.day.app"
	}
	h := &BarkChannelHandler{
		config: &value,
	}
	_ = h.httpClient.configure("", nil)
	return h
}

func newBarkChannelHandlerWithProxy(config *notification.BarkChannelConfig, proxyURL string) (*BarkChannelHandler, error) {
	h := NewBarkChannelHandler(config)
	if err := h.SetProxyURL(proxyURL); err != nil {
		return nil, err
	}
	return h, nil
}

// SetProxyURL 为 Bark 渠道配置出站代理。
func (h *BarkChannelHandler) SetProxyURL(proxyURL string) error {
	return h.httpClient.configure(proxyURL, nil)
}

func (h *BarkChannelHandler) CloseIdleConnections() {
	h.httpClient.closeIdleConnections()
}

func (h *BarkChannelHandler) GetChannelType() string {
	return "bark"
}

func (h *BarkChannelHandler) IsHealthy() bool {
	if h.config.DeviceKey == "" {
		return false
	}
	return true
}

func (h *BarkChannelHandler) logSecrets() []string {
	secrets := h.httpClient.logSecrets()
	if h.config != nil && h.config.DeviceKey != "" {
		secrets = append(secrets, h.config.DeviceKey)
	}
	return secrets
}

func (h *BarkChannelHandler) Send(ctx context.Context, notification *notification.Notification) error {
	endpoint := fmt.Sprintf("%s/push", strings.TrimRight(h.config.ServerURL, "/"))
	secrets := h.logSecrets()

	payload := map[string]any{
		"device_key": h.config.DeviceKey,
		"title":      notification.Title,
		"body":       notification.Content,
		"sound":      h.config.Sound,
		"group":      string(notification.Type),
	}

	if h.config.Icon != "" {
		payload["icon"] = h.config.Icon
	}

	if notification.Image != "" {
		payload["url"] = notification.Image
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("Bark 消息编码失败：%v", err)
	}

	client, err := h.httpClient.getClient(nil)
	if err != nil {
		return fmt.Errorf("Bark 代理配置错误：%s", sanitizeNotificationRequestError(err, secrets...))
	}

	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewBuffer(jsonData))
	if err != nil {
		return fmt.Errorf("Bark 创建请求失败：%s", sanitizeNotificationRequestError(err, secrets...))
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("Bark 发送请求失败：%s", sanitizeNotificationRequestError(err, secrets...))
	}
	defer resp.Body.Close()

	body, readErr := readBoundedNotificationResponse(resp.Body)

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("Bark 返回错误：status=%d，body=%s", resp.StatusCode, helpers.SafeLogText(truncateNotificationSnippet(body), secrets...))
	}
	if readErr != nil {
		return fmt.Errorf("Bark 读取响应失败：%s", helpers.SafeLogError(readErr, secrets...))
	}

	return nil
}

// ServerChanChannelHandler Server酱渠道处理器
type ServerChanChannelHandler struct {
	config     *notification.ServerChanChannelConfig
	httpClient notificationHTTPClientState
}

func NewServerChanChannelHandler(config *notification.ServerChanChannelConfig) *ServerChanChannelHandler {
	value := *config
	if value.Endpoint == "" {
		value.Endpoint = "https://sc.ftqq.com"
	}
	h := &ServerChanChannelHandler{
		config: &value,
	}
	_ = h.httpClient.configure("", nil)
	return h
}

func newServerChanChannelHandlerWithProxy(config *notification.ServerChanChannelConfig, proxyURL string) (*ServerChanChannelHandler, error) {
	h := NewServerChanChannelHandler(config)
	if err := h.SetProxyURL(proxyURL); err != nil {
		return nil, err
	}
	return h, nil
}

// SetProxyURL 为 Server酱渠道配置出站代理。
func (h *ServerChanChannelHandler) SetProxyURL(proxyURL string) error {
	return h.httpClient.configure(proxyURL, nil)
}

func (h *ServerChanChannelHandler) CloseIdleConnections() {
	h.httpClient.closeIdleConnections()
}

func (h *ServerChanChannelHandler) GetChannelType() string {
	return "serverchan"
}

func (h *ServerChanChannelHandler) IsHealthy() bool {
	if h.config.SCKEY == "" {
		return false
	}
	return true
}

func (h *ServerChanChannelHandler) logSecrets() []string {
	secrets := h.httpClient.logSecrets()
	if h.config != nil && h.config.SCKEY != "" {
		secrets = append(secrets, h.config.SCKEY)
		if escaped := url.PathEscape(h.config.SCKEY); escaped != h.config.SCKEY {
			secrets = append(secrets, escaped)
		}
	}
	return secrets
}

func (h *ServerChanChannelHandler) Send(ctx context.Context, notification *notification.Notification) error {
	endpoint := fmt.Sprintf("%s/%s.send", strings.TrimRight(h.config.Endpoint, "/"), url.PathEscape(h.config.SCKEY))
	secrets := h.logSecrets()

	payload := map[string]string{
		"text": notification.Title,
		"desp": notification.Content,
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("Server酱消息编码失败：%v", err)
	}

	client, err := h.httpClient.getClient(nil)
	if err != nil {
		return fmt.Errorf("Server酱代理配置错误：%s", sanitizeNotificationRequestError(err, secrets...))
	}

	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewBuffer(jsonData))
	if err != nil {
		return fmt.Errorf("Server酱创建请求失败：%s", sanitizeNotificationRequestError(err, secrets...))
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("Server酱发送请求失败：%s", sanitizeNotificationRequestError(err, secrets...))
	}
	defer resp.Body.Close()

	body, readErr := readBoundedNotificationResponse(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Server酱返回错误：status=%d，body=%s", resp.StatusCode, helpers.SafeLogText(truncateNotificationSnippet(body), secrets...))
	}
	if readErr != nil {
		return fmt.Errorf("Server酱读取响应失败：%s", helpers.SafeLogError(readErr, secrets...))
	}

	var result map[string]any
	_ = json.Unmarshal(body, &result)

	if code, ok := result["code"].(float64); ok && int(code) != 0 {
		return fmt.Errorf("Server酱响应错误：%s", helpers.SafeLogText(fmt.Sprint(result), secrets...))
	}

	return nil
}

// CustomWebhookChannelHandler 自定义 Webhook 渠道处理器
type CustomWebhookChannelHandler struct {
	config     *notification.CustomWebhookChannelConfig
	httpClient notificationHTTPClientState
}

func NewCustomWebhookChannelHandler(config *notification.CustomWebhookChannelConfig) *CustomWebhookChannelHandler {
	h := &CustomWebhookChannelHandler{config: config}
	_ = h.httpClient.configure("", h.redirectChecker())
	return h
}

func newCustomWebhookChannelHandlerWithProxy(config *notification.CustomWebhookChannelConfig, proxyURL string) (*CustomWebhookChannelHandler, error) {
	h := NewCustomWebhookChannelHandler(config)
	if err := h.SetProxyURL(proxyURL); err != nil {
		return nil, err
	}
	return h, nil
}

// SetProxyURL 为自定义 Webhook 渠道配置出站代理。
func (h *CustomWebhookChannelHandler) SetProxyURL(proxyURL string) error {
	return h.httpClient.configure(proxyURL, h.redirectChecker())
}

func (h *CustomWebhookChannelHandler) CloseIdleConnections() {
	h.httpClient.closeIdleConnections()
}

func isSameRedirectHost(origin, target *url.URL) bool {
	if origin == nil || target == nil {
		return false
	}
	if !strings.EqualFold(origin.Scheme, target.Scheme) {
		return false
	}
	if !strings.EqualFold(origin.Hostname(), target.Hostname()) {
		return false
	}
	return effectiveRedirectPort(origin) == effectiveRedirectPort(target)
}

func effectiveRedirectPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}

func (h *CustomWebhookChannelHandler) sensitiveAuthHeaderNames() []string {
	seen := make(map[string]struct{})
	var names []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		lower := strings.ToLower(name)
		if _, ok := seen[lower]; ok {
			return
		}
		seen[lower] = struct{}{}
		names = append(names, name)
	}
	add("Authorization")
	add("Proxy-Authorization")
	add("Cookie")
	if h.config != nil {
		add(h.config.AuthHeaderKey)
		if strings.TrimSpace(h.config.Headers) != "" {
			var m map[string]string
			if err := json.Unmarshal([]byte(h.config.Headers), &m); err == nil {
				for k := range m {
					add(k)
				}
			}
		}
	}
	return names
}

func (h *CustomWebhookChannelHandler) redirectChecker() func(*http.Request, []*http.Request) error {
	authHeaders := h.sensitiveAuthHeaderNames()
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if len(via) > 0 && !isSameRedirectHost(via[0].URL, req.URL) {
			for _, name := range authHeaders {
				req.Header.Del(name)
			}
		}
		return nil
	}
}

func (h *CustomWebhookChannelHandler) GetChannelType() string {
	return "webhook"
}

func (h *CustomWebhookChannelHandler) IsHealthy() bool {
	if h == nil || h.config == nil {
		return false
	}
	if strings.TrimSpace(h.config.Endpoint) == "" {
		return false
	}
	method := strings.ToUpper(strings.TrimSpace(h.config.Method))
	if method != "GET" && method != "POST" {
		return false
	}
	if strings.TrimSpace(h.config.Template) == "" {
		return false
	}
	if method == "POST" && strings.TrimSpace(h.config.Format) == "" {
		return false
	}
	return true
}

func (h *CustomWebhookChannelHandler) Send(ctx context.Context, n *notification.Notification) error {
	if !h.IsHealthy() {
		return fmt.Errorf("Webhook 渠道配置不完整")
	}
	method := strings.ToUpper(strings.TrimSpace(h.config.Method))
	switch method {
	case "POST":
		return h.sendPOST(ctx, n)
	case "GET":
		return h.sendGET(ctx, n)
	default:
		return fmt.Errorf("不支持的 HTTP 方法：%s", method)
	}
}

func (h *CustomWebhookChannelHandler) logSecrets() []string {
	secrets := h.httpClient.logSecrets()
	if h.config == nil {
		return secrets
	}
	if h.config.AuthToken != "" {
		secrets = append(secrets, h.config.AuthToken)
		if escaped := url.QueryEscape(h.config.AuthToken); escaped != h.config.AuthToken {
			secrets = append(secrets, escaped)
		}
	}
	if h.config.AuthPass != "" {
		secrets = append(secrets, h.config.AuthPass)
	}
	if h.config.AuthUser != "" {
		secrets = append(secrets, h.config.AuthUser)
	}
	if strings.TrimSpace(h.config.Headers) != "" {
		var m map[string]string
		if err := json.Unmarshal([]byte(h.config.Headers), &m); err == nil {
			for _, v := range m {
				if v != "" {
					secrets = append(secrets, v)
				}
			}
		}
	}
	return secrets
}

func (h *CustomWebhookChannelHandler) sendPOST(ctx context.Context, n *notification.Notification) error {
	secrets := h.logSecrets()
	bodyStr, contentType, err := h.renderTemplate(n)
	if err != nil {
		return fmt.Errorf("模板渲染失败：%v", err)
	}

	if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("[Webhook] 请求体：%s", bodyStr)
	}

	// 处理 query 鉴权（在 URL 上追加）
	endpoint := h.config.Endpoint
	if strings.ToLower(strings.TrimSpace(h.config.AuthType)) == "query" && strings.TrimSpace(h.config.AuthQueryKey) != "" {
		u, err := url.Parse(endpoint)
		if err != nil {
			return fmt.Errorf("解析 Endpoint 失败：%s", sanitizeNotificationRequestError(err, secrets...))
		}
		q := u.Query()
		q.Set(h.config.AuthQueryKey, h.config.AuthToken)
		u.RawQuery = q.Encode()
		endpoint = u.String()
	}

	client, err := h.httpClient.getClient(h.redirectChecker())
	if err != nil {
		return fmt.Errorf("Webhook 代理配置错误：%s", sanitizeNotificationRequestError(err, secrets...))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewBufferString(bodyStr))
	if err != nil {
		return fmt.Errorf("创建 POST 请求失败：%s", sanitizeNotificationRequestError(err, secrets...))
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	// 设置鉴权与额外头
	h.applyAuthAndHeaders(req)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("POST 发送失败：%s", sanitizeNotificationRequestError(err, secrets...))
	}
	defer resp.Body.Close()

	respBody, readErr := readBoundedNotificationResponse(resp.Body)
	snippet := helpers.SafeLogText(truncateNotificationSnippet(respBody), secrets...)

	if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("[Webhook] 响应：status=%d，body=%s", resp.StatusCode, snippet)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("POST 返回状态异常：status=%d，body=%s", resp.StatusCode, snippet)
	}
	if readErr != nil {
		return fmt.Errorf("POST 读取响应失败：%s", helpers.SafeLogError(readErr, secrets...))
	}
	return nil
}

func (h *CustomWebhookChannelHandler) sendGET(ctx context.Context, n *notification.Notification) error {
	secrets := h.logSecrets()
	bodyStr, _, err := h.renderTemplate(n)
	if err != nil {
		return fmt.Errorf("模板渲染失败：%v", err)
	}

	if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("[Webhook] 请求体：%s", bodyStr)
	}

	u, err := url.Parse(h.config.Endpoint)
	if err != nil {
		return fmt.Errorf("解析 Endpoint 失败：%s", sanitizeNotificationRequestError(err, secrets...))
	}
	q := u.Query()
	param := strings.TrimSpace(h.config.QueryParam)
	if param == "" {
		param = "q"
	}
	q.Set(param, bodyStr)
	// 处理 query 鉴权（追加另一个参数）
	if strings.ToLower(strings.TrimSpace(h.config.AuthType)) == "query" && strings.TrimSpace(h.config.AuthQueryKey) != "" {
		q.Set(h.config.AuthQueryKey, h.config.AuthToken)
	}
	u.RawQuery = q.Encode()

	client, err := h.httpClient.getClient(h.redirectChecker())
	if err != nil {
		return fmt.Errorf("Webhook 代理配置错误：%s", sanitizeNotificationRequestError(err, secrets...))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("创建 GET 请求失败：%s", sanitizeNotificationRequestError(err, secrets...))
	}

	// 设置鉴权与额外头
	h.applyAuthAndHeaders(req)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("GET 发送失败：%s", sanitizeNotificationRequestError(err, secrets...))
	}
	defer resp.Body.Close()

	respBody, readErr := readBoundedNotificationResponse(resp.Body)
	snippet := helpers.SafeLogText(truncateNotificationSnippet(respBody), secrets...)

	if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("[Webhook] 响应：status=%d，body=%s", resp.StatusCode, snippet)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("GET 返回状态异常：status=%d，body=%s", resp.StatusCode, snippet)
	}
	if readErr != nil {
		return fmt.Errorf("GET 读取响应失败：%s", helpers.SafeLogError(readErr, secrets...))
	}
	return nil
}

func (h *CustomWebhookChannelHandler) renderTemplate(n *notification.Notification) (string, string, error) {
	format := strings.ToLower(strings.TrimSpace(h.config.Format))
	tpl := h.config.Template

	// 准备变量（处理空值和特殊字符）
	vars := map[string]string{
		"title":     sanitizeValue(n.Title, 256),
		"content":   sanitizeValue(n.Content, 4096),
		"timestamp": n.Timestamp.Format("2006-01-02 15:04:05"),
		"image":     n.Image,
	}

	switch format {
	case "json":
		// 智能处理 JSON 模板
		return renderJSONTemplate(tpl, vars), "application/json", nil

	case "form":
		// 对值进行 URL 编码
		encode := url.QueryEscape
		tpl = strings.ReplaceAll(tpl, "{{title}}", encode(vars["title"]))
		tpl = strings.ReplaceAll(tpl, "{{content}}", encode(vars["content"]))
		tpl = strings.ReplaceAll(tpl, "{{timestamp}}", encode(vars["timestamp"]))
		tpl = strings.ReplaceAll(tpl, "{{image}}", encode(vars["image"]))
		return tpl, "application/x-www-form-urlencoded", nil

	case "text", "":
		tpl = strings.ReplaceAll(tpl, "{{title}}", vars["title"])
		tpl = strings.ReplaceAll(tpl, "{{content}}", vars["content"])
		tpl = strings.ReplaceAll(tpl, "{{timestamp}}", vars["timestamp"])
		tpl = strings.ReplaceAll(tpl, "{{image}}", vars["image"])
		return tpl, "text/plain; charset=utf-8", nil

	default:
		return "", "", fmt.Errorf("不支持的模板格式：%s", format)
	}
}

// sanitizeValue 清理控制字符并按 UTF-8 字符数安全截断，避免切破多字节字符。
func sanitizeValue(value string, maxLen int) string {
	// 移除控制字符（保留换行、回车、制表符）
	value = strings.Map(func(r rune) rune {
		if r < 32 && r != '\n' && r != '\r' && r != '\t' {
			return -1
		}
		return r
	}, value)

	if maxLen <= 0 {
		return ""
	}
	if utf8.RuneCountInString(value) > maxLen {
		runes := []rune(value)
		if maxLen <= 3 {
			return string(runes[:maxLen])
		}
		return string(runes[:maxLen-3]) + "..."
	}

	return value
}

// renderJSONTemplate 渲染 JSON 模板（智能处理空值）
func renderJSONTemplate(template string, vars map[string]string) string {
	// 1. 对字符串进行 JSON 转义，避免破坏 JSON 结构
	escape := func(s string) string {
		b, _ := json.Marshal(s)
		if len(b) >= 2 {
			return string(b[1 : len(b)-1])
		}
		return s
	}

	// 2. 先进行变量替换
	result := template
	for key, value := range vars {
		result = strings.ReplaceAll(result, "{{"+key+"}}", escape(value))
	}

	// 3. 解析为 JSON 对象
	var jsonObj any
	if err := json.Unmarshal([]byte(result), &jsonObj); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("[Webhook] JSON 模板解析失败：%v，使用原始替换", err)
		}
		return result
	}

	// 4. 递归清理空值
	cleanedObj := cleanEmptyValues(jsonObj)

	// 5. 重新序列化
	cleanedBytes, err := json.Marshal(cleanedObj)
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("[Webhook] JSON 序列化失败：%v，使用原始替换", err)
		}
		return result
	}

	cleanedResult := string(cleanedBytes)
	if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("[Webhook] JSON 清理完成：原长度=%d，清理后长度=%d", len(result), len(cleanedResult))
	}

	return cleanedResult
}

// cleanEmptyValues 递归清理空值（Discord 特殊处理）
func cleanEmptyValues(obj any) any {
	switch v := obj.(type) {
	case map[string]any:
		result := make(map[string]any)
		for key, value := range v {
			cleaned := cleanEmptyValues(value)

			// Discord 特殊处理：如果 image.url 为空，移除整个 image 对象
			if key == "image" {
				if imgMap, ok := cleaned.(map[string]any); ok {
					if url, exists := imgMap["url"]; exists && url == "" {
						continue // 跳过空的 image 字段
					}
				}
			}

			// 跳过其他空值
			if cleaned == nil || cleaned == "" {
				continue
			}

			result[key] = cleaned
		}
		return result

	case []any:
		result := make([]any, 0)
		for _, value := range v {
			cleaned := cleanEmptyValues(value)
			if cleaned != nil && cleaned != "" {
				result = append(result, cleaned)
			}
		}
		return result

	default:
		return obj
	}
}

// applyAuthAndHeaders 根据配置设置请求鉴权与额外头
func (h *CustomWebhookChannelHandler) applyAuthAndHeaders(req *http.Request) {
	authType := strings.ToLower(strings.TrimSpace(h.config.AuthType))
	switch authType {
	case "bearer":
		if strings.TrimSpace(h.config.AuthToken) != "" {
			req.Header.Set("Authorization", "Bearer "+h.config.AuthToken)
		}
	case "basic":
		if h.config.AuthUser != "" || h.config.AuthPass != "" {
			req.SetBasicAuth(h.config.AuthUser, h.config.AuthPass)
		}
	case "header":
		if strings.TrimSpace(h.config.AuthHeaderKey) != "" && strings.TrimSpace(h.config.AuthToken) != "" {
			req.Header.Set(h.config.AuthHeaderKey, h.config.AuthToken)
		}
	case "query":
		// 已在构建 URL 处处理
	default:
		// none 或未设置，不处理
	}
	// 额外 headers（JSON 字符串对象）
	if strings.TrimSpace(h.config.Headers) != "" {
		var m map[string]string
		if err := json.Unmarshal([]byte(h.config.Headers), &m); err == nil {
			for k, v := range m {
				if strings.TrimSpace(k) != "" {
					req.Header.Set(k, v)
				}
			}
		}
	}
}
