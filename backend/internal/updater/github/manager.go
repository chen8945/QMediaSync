package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"qmediasync/internal/validation"
)

// ConnectionType 连接类型枚举
type ConnectionType string

const (
	ConnectionTypeDirect      ConnectionType = "direct"       // 直连
	ConnectionTypeProxy       ConnectionType = "proxy"        // 用户代理
	ConnectionTypeGitHubProxy ConnectionType = "github_proxy" // GitHub 代理 URL（含自定义镜像与内置加速节点）
	ConnectionTypeFailed      ConnectionType = "failed"       // 连接失败
)

// ChannelMode 表示当前生效的 GitHub 下载/更新通道模式。
type ChannelMode string

const (
	ChannelModeCustomMirror  ChannelMode = "custom_mirror"  // Tier 1：用户自定义 GitHub 镜像
	ChannelModeProxy         ChannelMode = "proxy"          // Tier 2：用户出站代理
	ChannelModeDirect        ChannelMode = "direct"         // Tier 3：直连 GitHub
	ChannelModeBuiltinMirror ChannelMode = "builtin_mirror" // Tier 4：内置加速节点
)

// ChannelStatus 描述当前生效的 GitHub 访问通道状态，用于前端展示与诊断。
type ChannelStatus struct {
	Mode            ChannelMode `json:"mode"`
	Label           string      `json:"label"`
	MirrorURL       string      `json:"mirror_url"`
	ProxyConfigured bool        `json:"proxy_configured"`
}

// GitHubAccess GitHub 访问配置
type GitHubAccess struct {
	Type           ConnectionType // 当前使用的连接类型
	Client         *http.Client   // HTTP 客户端
	ProxyURL       string         // 代理或镜像展示地址，已脱敏（不含凭据和查询参数）；实际拨号用 Client 内的 Transport
	IsCustomMirror bool           // Type 为 ConnectionTypeGitHubProxy 时标记是否为用户自定义镜像
	LastTested     time.Time      // 上次测试时间
	Cached         bool           // 是否为缓存结果
	mirrorURL      string         // 规范化后的实际镜像地址（供内部重写使用）
}

// RewriteURL 在当前连接为镜像通道时使用生效镜像重写官方 GitHub URL；直连或代理模式原样返回。
func (a *GitHubAccess) RewriteURL(targetURL string) (string, error) {
	if a == nil {
		return "", errors.New("GitHub 连接信息为空")
	}
	if a.Type != ConnectionTypeGitHubProxy {
		return targetURL, nil
	}
	mirror := a.mirrorURL
	if mirror == "" {
		mirror = a.ProxyURL
	}
	if mirror == "" {
		mirror = defaultGithubMirrorURL
	}
	return RewriteMirrorURL(mirror, targetURL)
}

// logPrintf / warnPrintf 本包的日志出口。
// 默认走 stdlib log，因为 helpers/net.go 已经导入本包，直接引用 helpers.AppLogger 会形成 import 循环。
// 调用方（helpers 初始化 QLogger 后）可通过 SetLogPrintf / SetWarnPrintf 注入 QLogger。
var (
	logMu      sync.RWMutex
	logPrintf  = log.Printf
	warnPrintf func(format string, args ...any)
)

// SetLogPrintf 注入信息日志输出函数，用于把本包日志接入 QLogger。传 nil 时恢复 stdlib log。
func SetLogPrintf(printf func(format string, args ...any)) {
	logMu.Lock()
	defer logMu.Unlock()
	if printf == nil {
		logPrintf = log.Printf
		return
	}
	logPrintf = printf
}

// SetWarnPrintf 注入告警日志输出函数，用于把本包 WARN 日志接入 QLogger。传 nil 时回退到 logPrintf。
func SetWarnPrintf(printf func(format string, args ...any)) {
	logMu.Lock()
	defer logMu.Unlock()
	warnPrintf = printf
}

func emitInfo(format string, args ...any) {
	logMu.RLock()
	fn := logPrintf
	logMu.RUnlock()
	if fn != nil {
		fn(format, args...)
	}
}

func emitWarn(format string, args ...any) {
	logMu.RLock()
	wfn := warnPrintf
	ifn := logPrintf
	logMu.RUnlock()
	if wfn != nil {
		wfn(format, args...)
		return
	}
	if ifn != nil {
		ifn("[WARN] "+format, args...)
	}
}

// Manager GitHub 访问管理器
type Manager struct {
	sync.RWMutex
	current         *GitHubAccess // Release API / 默认通道缓存
	downloadCurrent *GitHubAccess // 资产下载通道缓存（严格执行 4 级优先级）
	testTimeout     time.Duration // 单次探测超时时间
	cacheValid      time.Duration // 缓存有效期
	httpProxy       string        // 出站代理地址
	customMirrorURL string        // 用户自定义 GitHub 镜像地址
	configGen       uint64        // 配置与清理代次，防止慢探测覆盖更新后的配置
	probeGroup      singleflight.Group
}

const (
	// GithubProxyURL 内置 GitHub 代理 URL（系统加速节点）
	GithubProxyURL = "https://gh.llkk.cc"

	mirrorURLPlaceholder = "{url}"
	defaultTestTimeout   = 3 * time.Second
	defaultCacheValid    = 10 * time.Minute
	probeUserAgent       = "QMediaSync-updater"
)

var (
	githubReleaseProbeURL       = "https://api.github.com/repos/chen8945/QMediaSync/releases"
	githubDownloadProbeURL      = "https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt"
	defaultGithubMirrorURL      = GithubProxyURL
	mirrorTestTimeout           = 5 * time.Second
	errConfigChangedDuringProbe = errors.New("github config changed during probe")
)

var allowedOfficialGitHubHosts = map[string]struct{}{
	"github.com":                           {},
	"api.github.com":                       {},
	"objects.githubusercontent.com":        {},
	"release-assets.githubusercontent.com": {},
}

var defaultManager *Manager

func normalizeCustomMirrorConfig(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if normalized, err := NormalizeMirrorURL(trimmed); err == nil {
		return normalized
	}
	// 保留非空非法配置，确保 Tier 1 探测显式报错而不会静默退化到直连或内置镜像。
	return trimmed
}

func newManager(httpProxy, customMirrorURL string) *Manager {
	return &Manager{
		testTimeout:     defaultTestTimeout,
		cacheValid:      defaultCacheValid,
		httpProxy:       strings.TrimSpace(httpProxy),
		customMirrorURL: normalizeCustomMirrorConfig(customMirrorURL),
	}
}

// InitManager 初始化 GitHub 访问管理器（不配置自定义镜像，保持旧调用兼容）。
func InitManager(httpProxy string) {
	InitManagerWithMirror(httpProxy, "")
}

// InitManagerWithMirror 使用出站代理与自定义 GitHub 镜像地址初始化 GitHub 访问管理器。
func InitManagerWithMirror(httpProxy, customMirrorURL string) {
	defaultManager = newManager(httpProxy, customMirrorURL)
}

// UpdateConfig 更新管理器的出站代理配置（自定义镜像置空，保持旧调用兼容）。
func UpdateConfig(httpProxy string) {
	UpdateNetworkConfig(httpProxy, "")
}

// UpdateNetworkConfig 同时更新管理器的出站代理与自定义 GitHub 镜像配置，并清空连接缓存。
func UpdateNetworkConfig(httpProxy, customMirrorURL string) {
	if defaultManager == nil {
		InitManagerWithMirror(httpProxy, customMirrorURL)
		return
	}
	defaultManager.UpdateNetworkConfig(httpProxy, customMirrorURL)
}

// UpdateNetworkConfig 更新当前管理器实例的出站代理与自定义 GitHub 镜像配置，并清空全部通道缓存。
func (m *Manager) UpdateNetworkConfig(httpProxy, customMirrorURL string) {
	if m == nil {
		return
	}
	m.Lock()
	defer m.Unlock()

	m.httpProxy = strings.TrimSpace(httpProxy)
	m.customMirrorURL = normalizeCustomMirrorConfig(customMirrorURL)
	m.configGen++

	m.closeIdleConnectionsLocked()
	m.current = nil
	m.downloadCurrent = nil
	emitInfo("GitHub 管理器网络配置已更新，连接缓存已清除")
}

// GetManager 获取管理器实例
func GetManager() *Manager {
	if defaultManager == nil {
		// 使用空字符串初始化，后续可以通过 UpdateConfig / UpdateNetworkConfig 更新
		InitManager("")
	}
	return defaultManager
}

// HTTPProxy 返回当前配置给管理器的出站代理地址。
func (m *Manager) HTTPProxy() string {
	if m == nil {
		return ""
	}
	m.RLock()
	defer m.RUnlock()
	return m.httpProxy
}

// CurrentHTTPProxy 返回当前全局管理器持有的出站代理地址；未初始化时返回空字符串。
func CurrentHTTPProxy() string {
	if defaultManager == nil {
		return ""
	}
	return defaultManager.HTTPProxy()
}

// CustomMirrorURL 返回当前配置给管理器的自定义 GitHub 镜像地址。
func (m *Manager) CustomMirrorURL() string {
	if m == nil {
		return ""
	}
	m.RLock()
	defer m.RUnlock()
	return m.customMirrorURL
}

// CurrentCustomMirrorURL 返回当前全局管理器持有的自定义 GitHub 镜像地址；未初始化时返回空字符串。
func CurrentCustomMirrorURL() string {
	if defaultManager == nil {
		return ""
	}
	return defaultManager.CustomMirrorURL()
}

// ActiveChannelStatus 返回当前生效的 GitHub 下载/更新通道状态（不触发网络探测，不暴露敏感凭据）。
func (m *Manager) ActiveChannelStatus() ChannelStatus {
	if m == nil {
		return ChannelStatus{
			Mode:  ChannelModeDirect,
			Label: "直连 GitHub",
		}
	}

	m.RLock()
	httpProxy := strings.TrimSpace(m.httpProxy)
	customMirror := strings.TrimSpace(m.customMirrorURL)
	var (
		activeType     ConnectionType
		activeProxyURL string
	)
	if m.downloadCurrent != nil {
		activeType = m.downloadCurrent.Type
		activeProxyURL = m.downloadCurrent.ProxyURL
	} else if m.current != nil {
		activeType = m.current.Type
		activeProxyURL = m.current.ProxyURL
	}
	m.RUnlock()

	proxyConfigured := httpProxy != ""
	if customMirror != "" {
		return ChannelStatus{
			Mode:            ChannelModeCustomMirror,
			Label:           "使用自定义镜像",
			MirrorURL:       sanitizeMirrorURLForDisplay(customMirror),
			ProxyConfigured: proxyConfigured,
		}
	}
	if proxyConfigured {
		return ChannelStatus{
			Mode:            ChannelModeProxy,
			Label:           "使用系统代理",
			MirrorURL:       "",
			ProxyConfigured: true,
		}
	}
	if activeType == ConnectionTypeGitHubProxy {
		mirrorURL := sanitizeMirrorURLForDisplay(activeProxyURL)
		if mirrorURL == "" {
			mirrorURL = sanitizeMirrorURLForDisplay(defaultGithubMirrorURL)
		}
		return ChannelStatus{
			Mode:            ChannelModeBuiltinMirror,
			Label:           "内置加速节点",
			MirrorURL:       mirrorURL,
			ProxyConfigured: false,
		}
	}
	return ChannelStatus{
		Mode:            ChannelModeDirect,
		Label:           "直连 GitHub",
		MirrorURL:       "",
		ProxyConfigured: false,
	}
}

func hasPathTraversal(rawPath string) bool {
	if rawPath == "" {
		return false
	}
	normalized := strings.ReplaceAll(rawPath, "\\", "/")
	for segment := range strings.SplitSeq(normalized, "/") {
		if segment == ".." || strings.EqualFold(segment, "%2e%2e") {
			return true
		}
		if decoded, err := url.PathUnescape(segment); err == nil {
			if decoded == ".." || strings.Contains(decoded, "/..") || strings.Contains(decoded, "../") || strings.Contains(decoded, "\\") {
				return true
			}
		}
	}
	return false
}

// NormalizeMirrorURL 规范化并校验 URL 前缀型 GitHub 镜像地址。
// 支持基础路径形式（如 https://mirror.example.com 或 https://mirror.example.com/）与 {url} 模板占位符，
// 拒绝凭据、非 HTTP(S) 协议、片段以及路径穿越。
func NormalizeMirrorURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("GitHub 镜像地址不能为空")
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", errors.New("GitHub 镜像地址不能包含空白字符")
	}
	if strings.Contains(trimmed, "\\") {
		return "", errors.New("GitHub 镜像地址不能包含反斜杠")
	}
	if strings.Contains(trimmed, "#") {
		return "", errors.New("GitHub 镜像地址不能包含片段标识")
	}

	placeholderCount := strings.Count(trimmed, mirrorURLPlaceholder)
	if placeholderCount > 1 {
		return "", errors.New("GitHub 镜像地址只能包含一个 {url} 占位符")
	}
	withoutPlaceholder := strings.ReplaceAll(trimmed, mirrorURLPlaceholder, "")
	if strings.ContainsAny(withoutPlaceholder, "{}") {
		return "", errors.New("GitHub 镜像地址包含无效的占位符")
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("GitHub 镜像地址格式无效：%w", validation.ProxyParseError(err))
	}
	if parsed.Opaque != "" {
		return "", errors.New("GitHub 镜像地址格式无效")
	}
	if parsed.User != nil {
		return "", errors.New("GitHub 镜像地址不能包含用户名或密码")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", errors.New("GitHub 镜像地址只支持 http 或 https 协议")
	}
	if parsed.Host == "" || parsed.Hostname() == "" || strings.ContainsAny(parsed.Host, "{}") {
		return "", errors.New("GitHub 镜像地址缺少有效主机名")
	}
	if err := validation.PortInRange("mirror_url", parsed); err != nil {
		return "", errors.New("GitHub 镜像地址端口必须在 1-65535 之间")
	}
	if hasPathTraversal(parsed.Path) || hasPathTraversal(parsed.EscapedPath()) {
		return "", errors.New("GitHub 镜像地址不能包含路径穿越")
	}

	schemeHost := strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host)
	if placeholderCount == 1 {
		sample := strings.Replace(trimmed, mirrorURLPlaceholder, "https://github.com/test/repo", 1)
		sampleParsed, sampleErr := url.Parse(sample)
		if sampleErr != nil || sampleParsed.User != nil || sampleParsed.Host == "" {
			return "", errors.New("GitHub 镜像模板格式无效")
		}
		if !strings.EqualFold(sampleParsed.Scheme, parsed.Scheme) || !strings.EqualFold(sampleParsed.Host, parsed.Host) {
			return "", errors.New("GitHub 镜像模板中的 {url} 位置无效")
		}
		if hasPathTraversal(sampleParsed.Path) || hasPathTraversal(sampleParsed.EscapedPath()) {
			return "", errors.New("GitHub 镜像模板不能包含路径穿越")
		}
		schemeEnd := strings.Index(trimmed, "://") + 3
		restStart := schemeEnd + len(parsed.Host)
		rest := ""
		if restStart <= len(trimmed) {
			rest = trimmed[restStart:]
		}
		return schemeHost + rest, nil
	}

	if parsed.RawQuery != "" {
		return "", errors.New("不带 {url} 占位符的 GitHub 镜像地址不能包含查询参数")
	}
	cleanPath := strings.TrimRight(parsed.EscapedPath(), "/")
	return schemeHost + cleanPath, nil
}

// SanitizeMirrorURLForDisplay 返回去除了凭据、查询参数与片段的展示用镜像地址。
func SanitizeMirrorURLForDisplay(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if normalized, err := NormalizeMirrorURL(trimmed); err == nil {
		if parsed, parseErr := url.Parse(normalized); parseErr == nil && parsed.RawQuery != "" {
			return strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host) + parsed.EscapedPath()
		}
		return normalized
	}
	if parsed, err := url.Parse(trimmed); err == nil && parsed.Opaque == "" && parsed.Host != "" {
		return strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host) + parsed.EscapedPath()
	}
	stripped := trimmed
	if idx := strings.IndexAny(stripped, "?#"); idx >= 0 {
		stripped = stripped[:idx]
	}
	return validation.RedactProxyURL(stripped)
}

func sanitizeMirrorURLForDisplay(raw string) string {
	return SanitizeMirrorURLForDisplay(raw)
}

func sanitizeTransportError(err error) error {
	if err == nil {
		return nil
	}
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return fmt.Errorf("%s 请求失败：%w", urlErr.Op, urlErr.Err)
	}
	return err
}

func parseValidatedProxy(rawProxy string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawProxy)
	if err := validation.ProxyURL("http_proxy", trimmed, false); err != nil {
		return nil, err
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, validation.ProxyParseError(err)
	}
	return parsed, nil
}

// ValidateOfficialGitHubURL 严格校验 target 是否为官方 GitHub HTTPS URL。
func ValidateOfficialGitHubURL(target string) (*url.URL, error) {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return nil, errors.New("目标 GitHub URL 不能为空")
	}
	if strings.ContainsAny(trimmed, " \t\r\n\\#") {
		return nil, errors.New("目标 GitHub URL 包含非法字符")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("目标 GitHub URL 解析失败：%w", validation.ProxyParseError(err))
	}
	if parsed.Opaque != "" || parsed.User != nil {
		return nil, errors.New("目标 GitHub URL 不允许包含凭据")
	}
	if parsed.Scheme != "https" {
		return nil, errors.New("目标 GitHub URL 必须使用 https")
	}
	host := strings.ToLower(parsed.Host)
	if _, ok := allowedOfficialGitHubHosts[host]; !ok {
		return nil, fmt.Errorf("目标地址 %q 不在官方 GitHub 白名单内", parsed.Host)
	}
	if hasPathTraversal(parsed.Path) || hasPathTraversal(parsed.EscapedPath()) {
		return nil, errors.New("目标 GitHub URL 不能包含路径穿越")
	}
	return parsed, nil
}

// RewriteMirrorURL 在校验 target 属于官方 GitHub 域名后，使用 URL 前缀镜像或 {url} 模板重写地址。
func RewriteMirrorURL(mirror, target string) (string, error) {
	normalizedMirror, err := NormalizeMirrorURL(mirror)
	if err != nil {
		return "", err
	}
	targetParsed, err := ValidateOfficialGitHubURL(target)
	if err != nil {
		return "", err
	}
	canonicalTarget := targetParsed.String()
	if strings.Contains(normalizedMirror, mirrorURLPlaceholder) {
		mirrorParsed, parseErr := url.Parse(normalizedMirror)
		if parseErr == nil && strings.Contains(mirrorParsed.RawQuery, mirrorURLPlaceholder) {
			return strings.Replace(normalizedMirror, mirrorURLPlaceholder, url.QueryEscape(canonicalTarget), 1), nil
		}
		return strings.Replace(normalizedMirror, mirrorURLPlaceholder, canonicalTarget, 1), nil
	}
	return normalizedMirror + "/" + canonicalTarget, nil
}

type mirrorRoundTripper struct {
	mirrorURL    string
	mirrorScheme string
	mirrorHost   string
	base         http.RoundTripper
}

func newBaseHTTPTransport() *http.Transport {
	if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
		cloned := dt.Clone()
		if cloned.DialContext == nil {
			cloned.DialContext = (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext
		}
		if cloned.TLSHandshakeTimeout <= 0 {
			cloned.TLSHandshakeTimeout = 10 * time.Second
		}
		if cloned.ResponseHeaderTimeout <= 0 {
			cloned.ResponseHeaderTimeout = 30 * time.Second
		}
		if cloned.IdleConnTimeout <= 0 {
			cloned.IdleConnTimeout = 90 * time.Second
		}
		if cloned.MaxIdleConns <= 0 {
			cloned.MaxIdleConns = 100
		}
		return cloned
	}
	return &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// newNoEnvProxyTransport 从 http.DefaultTransport 克隆独立的 *http.Transport 并显式禁用进程环境代理。
func newNoEnvProxyTransport() *http.Transport {
	tr := newBaseHTTPTransport()
	tr.Proxy = nil
	return tr
}

// newProxyTransport 从 http.DefaultTransport 克隆独立的 *http.Transport 并绑定出站代理与完整超时边界。
func newProxyTransport(proxy *url.URL) *http.Transport {
	tr := newBaseHTTPTransport()
	tr.Proxy = http.ProxyURL(proxy)
	return tr
}

// newNoEnvProxyRoundTripper 返回显式禁用进程环境代理的直连传输层；
// 当测试将 http.DefaultTransport 替换为自定义 RoundTripper 时沿用该替身以保留单测拦截能力。
func newNoEnvProxyRoundTripper() http.RoundTripper {
	if _, ok := http.DefaultTransport.(*http.Transport); ok {
		return newNoEnvProxyTransport()
	}
	if http.DefaultTransport != nil {
		return http.DefaultTransport
	}
	return newNoEnvProxyTransport()
}

func newMirrorRoundTripper(normalizedMirror string, base http.RoundTripper) *mirrorRoundTripper {
	parsed, _ := url.Parse(normalizedMirror)
	scheme, host := "", ""
	if parsed != nil {
		scheme = strings.ToLower(parsed.Scheme)
		host = strings.ToLower(parsed.Host)
	}
	if base == nil {
		base = newNoEnvProxyRoundTripper()
	}
	return &mirrorRoundTripper{
		mirrorURL:    normalizedMirror,
		mirrorScheme: scheme,
		mirrorHost:   host,
		base:         base,
	}
}

func (rt *mirrorRoundTripper) transport() http.RoundTripper {
	if rt.base != nil {
		return rt.base
	}
	return newNoEnvProxyRoundTripper()
}

func (rt *mirrorRoundTripper) CloseIdleConnections() {
	if rt.base == nil {
		return
	}
	if closer, ok := rt.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (rt *mirrorRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, errors.New("请求或 URL 为空")
	}
	cloned := req.Clone(req.Context())
	rewritten, err := RewriteMirrorURL(rt.mirrorURL, req.URL.String())
	if err == nil {
		targetURL, parseErr := url.Parse(rewritten)
		if parseErr != nil {
			return nil, parseErr
		}
		cloned.URL = targetURL
		cloned.Host = targetURL.Host
		return rt.transport().RoundTrip(cloned)
	}
	// 镜像服务器自身返回的重定向目标若落在镜像同源下，直接透传而不二次拼接。
	if strings.EqualFold(req.URL.Scheme, rt.mirrorScheme) && strings.EqualFold(req.URL.Host, rt.mirrorHost) {
		cloned.Host = req.URL.Host
		return rt.transport().RoundTrip(cloned)
	}
	return nil, err
}

func (m *Manager) effectiveTestTimeout() time.Duration {
	if m != nil && m.testTimeout > 0 {
		return m.testTimeout
	}
	return defaultTestTimeout
}

func probeAPIWithClient(ctx context.Context, client *http.Client, probeURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return sanitizeTransportError(err)
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("User-Agent", probeUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return sanitizeTransportError(err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP 状态码：%d", resp.StatusCode)
	}
	return nil
}

func probeDownloadWithClient(ctx context.Context, client *http.Client, probeURL string) error {
	headReq, err := http.NewRequestWithContext(ctx, http.MethodHead, probeURL, nil)
	if err != nil {
		return sanitizeTransportError(err)
	}
	headReq.Header.Set("User-Agent", probeUserAgent)

	headResp, err := client.Do(headReq)
	if err != nil {
		return sanitizeTransportError(err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(headResp.Body, 1024))
	_ = headResp.Body.Close()

	if headResp.StatusCode >= http.StatusOK && headResp.StatusCode < http.StatusMultipleChoices {
		return nil
	}
	if headResp.StatusCode != http.StatusMethodNotAllowed && headResp.StatusCode != http.StatusNotImplemented {
		return fmt.Errorf("HTTP 状态码：%d", headResp.StatusCode)
	}

	// 部分 gh-proxy 节点拒绝 HEAD 请求，改用 Range GET 探测首字节。
	getReq, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return sanitizeTransportError(err)
	}
	getReq.Header.Set("User-Agent", probeUserAgent)
	getReq.Header.Set("Range", "bytes=0-0")

	getResp, err := client.Do(getReq)
	if err != nil {
		return sanitizeTransportError(err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(getResp.Body, 1024))
		_ = getResp.Body.Close()
	}()
	if getResp.StatusCode == http.StatusOK || getResp.StatusCode == http.StatusPartialContent {
		return nil
	}
	return fmt.Errorf("HTTP 状态码：%d", getResp.StatusCode)
}

// TestMirrorConnection 校验并探测指定 GitHub 镜像地址的下载连通性与延迟，不修改当前管理器运行状态。
func TestMirrorConnection(ctx context.Context, rawMirrorURL, httpProxy string) (time.Duration, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	mirror, err := NormalizeMirrorURL(rawMirrorURL)
	if err != nil {
		return 0, err
	}
	if _, err := RewriteMirrorURL(mirror, githubDownloadProbeURL); err != nil {
		return 0, err
	}

	var baseRoundTripper http.RoundTripper
	if trimmedProxy := strings.TrimSpace(httpProxy); trimmedProxy != "" {
		parsedProxy, proxyErr := parseValidatedProxy(trimmedProxy)
		if proxyErr != nil {
			return 0, fmt.Errorf("出站代理地址无效（%s）：%w", validation.RedactProxyURL(trimmedProxy), proxyErr)
		}
		baseTransport := newProxyTransport(parsedProxy)
		defer baseTransport.CloseIdleConnections()
		baseRoundTripper = baseTransport
	}

	probeCtx, cancel := context.WithTimeout(ctx, mirrorTestTimeout)
	defer cancel()

	mirrorRT := newMirrorRoundTripper(mirror, baseRoundTripper)
	defer mirrorRT.CloseIdleConnections()

	client := &http.Client{
		Transport: mirrorRT,
	}

	start := time.Now()
	if err := probeDownloadWithClient(probeCtx, client, githubDownloadProbeURL); err != nil {
		return 0, fmt.Errorf("GitHub 镜像连接测试失败（%s）：%w", sanitizeMirrorURLForDisplay(mirror), err)
	}
	return time.Since(start), nil
}

// TestConnection 测试指定方式访问 GitHub Release API 是否可用。
func (m *Manager) TestConnection(connType ConnectionType, proxyURL string) bool {
	return m.probeTarget(connType, proxyURL, githubReleaseProbeURL, false) == nil
}

func (m *Manager) probeTarget(connType ConnectionType, proxyURL, probeURL string, isDownload bool) error {
	timeout := m.effectiveTestTimeout()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	client := &http.Client{
		Timeout: timeout,
	}

	switch connType {
	case ConnectionTypeDirect:
		// 直连探测显式禁用进程环境代理，避免受 HTTP_PROXY/HTTPS_PROXY 干扰。
		transport := newNoEnvProxyRoundTripper()
		client.Transport = transport
		if closer, ok := transport.(interface{ CloseIdleConnections() }); ok {
			defer closer.CloseIdleConnections()
		}
	case ConnectionTypeProxy:
		if strings.TrimSpace(proxyURL) == "" {
			return errors.New("代理地址为空")
		}
		proxy, err := parseValidatedProxy(proxyURL)
		if err != nil {
			// 不能直接打印原地址：代理地址常带用户名密码。
			emitInfo("代理 URL 解析失败：%v", err)
			return err
		}
		transport := newProxyTransport(proxy)
		client.Transport = transport
		defer transport.CloseIdleConnections()
	case ConnectionTypeGitHubProxy:
		if strings.TrimSpace(proxyURL) == "" {
			return errors.New("GitHub 镜像地址为空")
		}
		mirror, err := NormalizeMirrorURL(proxyURL)
		if err != nil {
			emitInfo("GitHub 镜像 URL 无效：%v", err)
			return err
		}
		if _, err := RewriteMirrorURL(mirror, probeURL); err != nil {
			emitInfo("GitHub 镜像探测 URL 重写失败：%v", err)
			return err
		}
		mirrorRT := newMirrorRoundTripper(mirror, nil)
		client.Transport = mirrorRT
		defer mirrorRT.CloseIdleConnections()
	default:
		return fmt.Errorf("不支持的连接类型：%s", connType)
	}

	if isDownload {
		return probeDownloadWithClient(ctx, client, probeURL)
	}
	return probeAPIWithClient(ctx, client, probeURL)
}

func (m *Manager) getOrProbeChannel(ctx context.Context, isDownload bool) (*GitHubAccess, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	channelName := "api"
	if isDownload {
		channelName = "download"
	}

	const maxConfigRetries = 3
	for attempt := range maxConfigRetries {
		m.RLock()
		slot := m.current
		if isDownload {
			slot = m.downloadCurrent
		}
		// 在读锁内复制值并标记 Cached，避免解锁后读写缓存指针与 UpdateNetworkConfig 产生数据竞争。
		if slot != nil && m.cacheValid > 0 && time.Since(slot.LastTested) < m.cacheValid {
			cached := *slot
			m.RUnlock()
			cached.Cached = true
			emitInfo("使用缓存的 GitHub %s 连接：%s", channelName, cached.Type)
			return &cached, nil
		}
		httpProxy := m.httpProxy
		customMirror := m.customMirrorURL
		gen := m.configGen
		m.RUnlock()

		sfKey := fmt.Sprintf("%s:%d:%s:%s", channelName, gen, httpProxy, customMirror)
		ch := m.probeGroup.DoChan(sfKey, func() (any, error) {
			m.Lock()
			slot := m.current
			if isDownload {
				slot = m.downloadCurrent
			}
			if slot != nil && m.cacheValid > 0 && time.Since(slot.LastTested) < m.cacheValid {
				cached := *slot
				m.Unlock()
				cached.Cached = true
				return cached, nil
			}
			currentProxy := m.httpProxy
			currentMirror := m.customMirrorURL
			currentGen := m.configGen
			// 回收过期私有池的空闲连接；探测失败时仍保留缓存对象供调用方回退。
			closeAccessIdleConnections(slot)
			m.Unlock()

			// 网络探测在锁外执行，避免 3 秒级串行探测长时间阻塞配置更新或其他调用方。
			var (
				access   *GitHubAccess
				probeErr error
			)
			if isDownload {
				access, probeErr = m.probeDownloadConnection(currentProxy, currentMirror)
			} else {
				access, probeErr = m.probeAPIConnection(currentProxy, currentMirror)
			}
			if probeErr != nil {
				return nil, probeErr
			}

			m.Lock()
			if m.configGen != currentGen {
				m.Unlock()
				if attempt+1 < maxConfigRetries {
					closeAccessIdleConnections(access)
					return nil, errConfigChangedDuringProbe
				}
				return *access, nil
			}
			if isDownload {
				m.downloadCurrent = access
			} else {
				m.current = access
			}
			res := *access
			m.Unlock()
			return res, nil
		})

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case res := <-ch:
			if errors.Is(res.Err, errConfigChangedDuringProbe) {
				continue
			}
			if res.Err != nil {
				return nil, res.Err
			}
			access := res.Val.(GitHubAccess)
			return &access, nil
		}
	}
	return nil, fmt.Errorf("无法连接到 GitHub，请检查网络或代理设置")
}

// GetAPIAccess 获取访问 GitHub Release 元数据 API（api.github.com）的最佳连接（带缓存）。
func (m *Manager) GetAPIAccess(ctx context.Context) (*GitHubAccess, error) {
	return m.getOrProbeChannel(ctx, false)
}

// GetAPIClient 获取访问 GitHub Release 元数据 API（api.github.com）的 HTTP 客户端。
func (m *Manager) GetAPIClient(ctx context.Context) (*http.Client, error) {
	access, err := m.GetAPIAccess(ctx)
	if err != nil {
		return nil, err
	}
	return access.Client, nil
}

// GetDownloadAccess 获取下载 GitHub Release 资产的最佳连接（严格按 4 级优先级探测并带缓存）。
func (m *Manager) GetDownloadAccess(ctx context.Context) (*GitHubAccess, error) {
	return m.getOrProbeChannel(ctx, true)
}

// GetDownloadClient 获取下载 GitHub Release 资产（发布包、checksums.txt、checksums.txt.sig）的 HTTP 客户端。
func (m *Manager) GetDownloadClient(ctx context.Context) (*http.Client, error) {
	access, err := m.GetDownloadAccess(ctx)
	if err != nil {
		return nil, err
	}
	return access.Client, nil
}

// GetBestConnection 获取最佳连接方式（带缓存，兼容旧调用方）。
func (m *Manager) GetBestConnection() (*GitHubAccess, error) {
	return m.GetAPIAccess(context.Background())
}

// probeAPIConnection 探测 Release 元数据（api.github.com）通道：
// 若配置了出站代理，严格使用代理（不可用时报错，绝不绕过代理）；
// 否则优先直连 api.github.com（避免仅支持资产下载的 gh-proxy 镜像阻塞版本检查），
// 直连失败后若自定义镜像支持 API 重写则尝试自定义镜像，最后回退到内置加速节点。
func (m *Manager) probeAPIConnection(httpProxy, customMirrorURL string) (*GitHubAccess, error) {
	if httpProxy != "" {
		if err := m.probeTarget(ConnectionTypeProxy, httpProxy, githubReleaseProbeURL, false); err == nil {
			proxy, parseErr := parseValidatedProxy(httpProxy)
			if parseErr == nil {
				access := &GitHubAccess{
					Type: ConnectionTypeProxy,
					Client: &http.Client{
						Timeout:   30 * time.Second,
						Transport: newProxyTransport(proxy),
					},
					// 只保留脱敏地址：该字段会被展示和写日志，拨号由上面的 Transport 承担
					ProxyURL:   validation.RedactParsedProxyURL(proxy),
					LastTested: time.Now(),
					Cached:     false,
				}
				emitInfo("GitHub API 连接方式：用户代理")
				return access, nil
			}
		}
		// 如果用户配置了代理但代理不可用，直接返回错误且使用脱敏地址。
		return nil, fmt.Errorf("用户配置的代理不可用：%s", validation.RedactProxyURL(httpProxy))
	}

	// 未配置代理时优先直连 api.github.com。
	if err := m.probeTarget(ConnectionTypeDirect, "", githubReleaseProbeURL, false); err == nil {
		access := &GitHubAccess{
			Type: ConnectionTypeDirect,
			Client: &http.Client{
				Timeout:   30 * time.Second,
				Transport: newNoEnvProxyRoundTripper(),
			},
			LastTested: time.Now(),
			Cached:     false,
		}
		emitInfo("GitHub API 连接方式：直连")
		return access, nil
	}

	// 直连 api.github.com 失败时，若用户配置了支持 API 重写的自定义镜像则优先尝试。
	if customMirrorURL != "" {
		if mirror, err := NormalizeMirrorURL(customMirrorURL); err == nil {
			if probeErr := m.probeTarget(ConnectionTypeGitHubProxy, mirror, githubReleaseProbeURL, false); probeErr == nil {
				access := &GitHubAccess{
					Type:           ConnectionTypeGitHubProxy,
					IsCustomMirror: true,
					Client: &http.Client{
						Timeout:   30 * time.Second,
						Transport: newMirrorRoundTripper(mirror, nil),
					},
					ProxyURL:   sanitizeMirrorURLForDisplay(mirror),
					mirrorURL:  mirror,
					LastTested: time.Now(),
					Cached:     false,
				}
				emitInfo("GitHub API 连接方式：自定义镜像（%s）", access.ProxyURL)
				return access, nil
			}
			emitInfo("自定义 GitHub 镜像不支持 Release API 重写（%s），将尝试内置加速节点获取版本列表", sanitizeMirrorURLForDisplay(mirror))
		}
	}

	// 最后回退到内置加速节点（仅在未配置用户代理且直连失败时）。
	if mirror, err := NormalizeMirrorURL(defaultGithubMirrorURL); err == nil {
		if probeErr := m.probeTarget(ConnectionTypeGitHubProxy, mirror, githubReleaseProbeURL, false); probeErr == nil {
			access := &GitHubAccess{
				Type:           ConnectionTypeGitHubProxy,
				IsCustomMirror: false,
				Client: &http.Client{
					Timeout:   30 * time.Second,
					Transport: newMirrorRoundTripper(mirror, nil),
				},
				ProxyURL:   sanitizeMirrorURLForDisplay(mirror),
				mirrorURL:  mirror,
				LastTested: time.Now(),
				Cached:     false,
			}
			emitInfo("GitHub API 连接方式：GitHub 代理 URL（%s）", access.ProxyURL)
			return access, nil
		}
	}

	return nil, fmt.Errorf("无法连接到 GitHub，请检查网络或代理设置")
}

// probeDownloadConnection 严格按 4 级优先级探测 GitHub 资产下载通道：
// Tier 1：用户自定义 GitHub 镜像（不可用时 WARN 并显式报错，绝不静默回退）；
// Tier 2：用户出站代理（不可用时显式报错，绝不绕过代理）；
// Tier 3：直连 GitHub；
// Tier 4：内置加速节点（仅在自定义镜像与出站代理均为空且直连失败时作为最后兜底）。
func (m *Manager) probeDownloadConnection(httpProxy, customMirrorURL string) (*GitHubAccess, error) {
	// Tier 1：用户显式配置了自定义 GitHub 镜像。
	if customMirrorURL != "" {
		mirror, err := NormalizeMirrorURL(customMirrorURL)
		if err != nil {
			display := sanitizeMirrorURLForDisplay(customMirrorURL)
			emitWarn("自定义 GitHub 镜像地址无效（%s）：%v，已阻止回退直连或内置加速节点", display, err)
			return nil, fmt.Errorf("自定义 GitHub 镜像地址无效（%s），请检查自定义 GitHub 镜像设置：%w", display, err)
		}
		if probeErr := m.probeTarget(ConnectionTypeGitHubProxy, mirror, githubDownloadProbeURL, true); probeErr != nil {
			display := sanitizeMirrorURLForDisplay(mirror)
			emitWarn("自定义 GitHub 镜像不可用（%s）：%v，已阻止静默回退，请检查自定义 GitHub 镜像地址设置", display, probeErr)
			return nil, fmt.Errorf("自定义 GitHub 镜像不可用（%s），请检查自定义 GitHub 镜像地址设置：%w", display, probeErr)
		}
		access := &GitHubAccess{
			Type:           ConnectionTypeGitHubProxy,
			IsCustomMirror: true,
			Client: &http.Client{
				Timeout:   30 * time.Second,
				Transport: newMirrorRoundTripper(mirror, nil),
			},
			ProxyURL:   sanitizeMirrorURLForDisplay(mirror),
			mirrorURL:  mirror,
			LastTested: time.Now(),
			Cached:     false,
		}
		emitInfo("GitHub 下载连接方式：自定义镜像（%s）", access.ProxyURL)
		return access, nil
	}

	// Tier 2：未配置自定义镜像但配置了用户出站代理。
	if httpProxy != "" {
		if err := m.probeTarget(ConnectionTypeProxy, httpProxy, githubDownloadProbeURL, true); err == nil {
			proxy, parseErr := parseValidatedProxy(httpProxy)
			if parseErr == nil {
				access := &GitHubAccess{
					Type: ConnectionTypeProxy,
					Client: &http.Client{
						Timeout:   30 * time.Second,
						Transport: newProxyTransport(proxy),
					},
					ProxyURL:   validation.RedactParsedProxyURL(proxy),
					LastTested: time.Now(),
					Cached:     false,
				}
				emitInfo("GitHub 下载连接方式：用户代理")
				return access, nil
			}
		}
		redacted := validation.RedactProxyURL(httpProxy)
		emitWarn("用户配置的出站代理无法访问 GitHub 下载节点（%s），已阻止绕过代理直连", redacted)
		return nil, fmt.Errorf("用户配置的代理不可用：%s", redacted)
	}

	// Tier 3：直连 GitHub。
	if err := m.probeTarget(ConnectionTypeDirect, "", githubDownloadProbeURL, true); err == nil {
		access := &GitHubAccess{
			Type: ConnectionTypeDirect,
			Client: &http.Client{
				Timeout:   30 * time.Second,
				Transport: newNoEnvProxyRoundTripper(),
			},
			LastTested: time.Now(),
			Cached:     false,
		}
		emitInfo("GitHub 下载连接方式：直连")
		return access, nil
	}

	// Tier 4：内置加速节点（仅在自定义镜像与代理均未配置且直连失败时兜底）。
	if mirror, err := NormalizeMirrorURL(defaultGithubMirrorURL); err == nil {
		if probeErr := m.probeTarget(ConnectionTypeGitHubProxy, mirror, githubDownloadProbeURL, true); probeErr == nil {
			access := &GitHubAccess{
				Type:           ConnectionTypeGitHubProxy,
				IsCustomMirror: false,
				Client: &http.Client{
					Timeout:   30 * time.Second,
					Transport: newMirrorRoundTripper(mirror, nil),
				},
				ProxyURL:   sanitizeMirrorURLForDisplay(mirror),
				mirrorURL:  mirror,
				LastTested: time.Now(),
				Cached:     false,
			}
			emitInfo("GitHub 下载连接方式：内置加速节点（%s）", access.ProxyURL)
			return access, nil
		}
	}

	return nil, fmt.Errorf("无法连接到 GitHub，请检查网络或代理设置")
}

// GetClient 获取配置好的 HTTP 客户端（兼容旧调用方）。
func (m *Manager) GetClient() (*http.Client, error) {
	access, err := m.GetBestConnection()
	if err != nil {
		return nil, err
	}
	return access.Client, nil
}

// GetClientWithCache 强制使用缓存的连接（不测试）
func (m *Manager) GetClientWithCache() (*http.Client, error) {
	m.RLock()
	defer m.RUnlock()

	if m.current == nil {
		return nil, fmt.Errorf("没有可用的 GitHub 连接")
	}

	return m.current.Client, nil
}

// ClearCache 清除全部通道缓存，下次调用会重新测试
func (m *Manager) ClearCache() {
	m.Lock()
	defer m.Unlock()
	m.configGen++
	m.closeIdleConnectionsLocked()
	m.current = nil
	m.downloadCurrent = nil
	emitInfo("GitHub 连接缓存已清除")
}

// closeIdleConnectionsLocked 在持有写锁时回收私有连接池，不关闭共享默认池或活动请求。
func (m *Manager) closeIdleConnectionsLocked() {
	closeAccessIdleConnections(m.current)
	closeAccessIdleConnections(m.downloadCurrent)
}

func closeAccessIdleConnections(access *GitHubAccess) {
	if access != nil && access.Client != nil && access.Client.Transport != nil {
		access.Client.CloseIdleConnections()
	}
}
