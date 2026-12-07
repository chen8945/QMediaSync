package github

import (
	"errors"
	"fmt"
	"log"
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
	ConnectionTypeGitHubProxy ConnectionType = "github_proxy" // GitHub 代理 URL
	ConnectionTypeFailed      ConnectionType = "failed"       // 连接失败
)

// GitHubAccess GitHub 访问配置
type GitHubAccess struct {
	Type       ConnectionType // 当前使用的连接类型
	Client     *http.Client   // HTTP 客户端
	ProxyURL   string         // 代理 URL，已遮蔽用户名和密码，仅供展示与排查；实际拨号用 Client 内的 Transport
	LastTested time.Time      // 上次测试时间
	Cached     bool           // 是否为缓存结果
}

// logPrintf 本包的日志出口。
// 默认走 stdlib log，因为 helpers/net.go 已经导入本包，直接引用 helpers.AppLogger 会形成 import 循环。
// 调用方（helpers 初始化 QLogger 后）可通过 SetLogPrintf 注入 AppLogger.Infof，使本包日志并入 QLogger。
var logPrintf = log.Printf

// SetLogPrintf 注入日志输出函数，用于把本包日志接入 QLogger。传 nil 时恢复 stdlib log。
func SetLogPrintf(printf func(format string, args ...any)) {
	if printf == nil {
		logPrintf = log.Printf
		return
	}
	logPrintf = printf
}

// Manager GitHub 访问管理器
type Manager struct {
	sync.RWMutex
	current     *GitHubAccess
	testTimeout time.Duration // 测试超时时间
	cacheValid  time.Duration // 缓存有效期
	httpProxy   string        // HTTP 代理
	configGen   uint64        // 配置与清理代次，防止慢探测覆盖更新后的配置
	probeGroup  singleflight.Group
}

const (
	// GithubProxyURL 内置 GitHub 代理 URL（系统加速节点）
	GithubProxyURL = "https://gh.llkk.cc"

	mirrorURLPlaceholder = "{url}"
)

var (
	githubReleaseProbeURL       = "https://api.github.com/repos/chen8945/QMediaSync/releases"
	defaultGithubMirrorURL      = GithubProxyURL
	errConfigChangedDuringProbe = errors.New("github config changed during probe")
)

var allowedOfficialGitHubHosts = map[string]struct{}{
	"github.com":                           {},
	"api.github.com":                       {},
	"objects.githubusercontent.com":        {},
	"release-assets.githubusercontent.com": {},
}

var defaultManager *Manager

// InitManager 初始化 GitHub 访问管理器
// httpProxy - HTTP 代理地址
func InitManager(httpProxy string) {
	defaultManager = &Manager{
		testTimeout: 3 * time.Second,  // 3 秒测试超时
		cacheValid:  10 * time.Minute, // 缓存 10 分钟
		httpProxy:   httpProxy,
	}
}

// UpdateConfig 更新管理器的代理配置
func UpdateConfig(httpProxy string) {
	if defaultManager == nil {
		InitManager(httpProxy)
		return
	}
	defaultManager.Lock()
	defer defaultManager.Unlock()

	defaultManager.httpProxy = httpProxy
	defaultManager.configGen++

	// 清除缓存，以便使用新配置
	defaultManager.closeIdleConnectionsLocked()
	defaultManager.current = nil
	logPrintf("GitHub 管理器配置已更新，缓存已清除")
}

// GetManager 获取管理器实例
func GetManager() *Manager {
	if defaultManager == nil {
		// 使用空字符串初始化，后续可以通过 UpdateConfig 更新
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

func newMirrorRoundTripper(normalizedMirror string, base http.RoundTripper) *mirrorRoundTripper {
	parsed, _ := url.Parse(normalizedMirror)
	scheme, host := "", ""
	if parsed != nil {
		scheme = strings.ToLower(parsed.Scheme)
		host = strings.ToLower(parsed.Host)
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
	return http.DefaultTransport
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

// TestConnection 测试指定方式的连接是否可用
func (m *Manager) TestConnection(connType ConnectionType, proxyURL string) bool {
	client := &http.Client{
		Timeout: m.testTimeout,
	}

	switch connType {
	case ConnectionTypeDirect:
		// 直连探测直接使用默认传输，不配置代理或镜像前缀。
	case ConnectionTypeProxy:
		if proxyURL == "" {
			return false
		}
		proxy, err := url.Parse(proxyURL)
		if err != nil {
			// 不能直接打印 err：url.Error 会回显整个原始地址，代理地址常带用户名密码
			logPrintf("代理 URL 解析失败：%v", validation.ProxyParseError(err))
			return false
		}
		transport := &http.Transport{
			Proxy: http.ProxyURL(proxy),
		}
		client.Transport = transport
		defer transport.CloseIdleConnections()
	case ConnectionTypeGitHubProxy:
		if proxyURL == "" {
			return false
		}
		mirror, err := NormalizeMirrorURL(proxyURL)
		if err != nil {
			logPrintf("GitHub 镜像 URL 无效：%v", err)
			return false
		}
		if _, err := RewriteMirrorURL(mirror, githubReleaseProbeURL); err != nil {
			logPrintf("GitHub 镜像探测 URL 重写失败：%v", err)
			return false
		}
		client.Transport = newMirrorRoundTripper(mirror, nil)
	default:
		return false
	}

	resp, err := client.Get(githubReleaseProbeURL)
	if err != nil {
		return false
	}
	defer resp.Body.Close()

	return resp.StatusCode == http.StatusOK
}

// GetBestConnection 获取最佳连接方式（带缓存）
func (m *Manager) GetBestConnection() (*GitHubAccess, error) {
	const maxConfigRetries = 3
	for attempt := range maxConfigRetries {
		m.RLock()
		// 在读锁内复制值并标记 Cached，避免解锁后读写 m.current 与 UpdateConfig 产生数据竞争。
		if m.current != nil && time.Since(m.current.LastTested) < m.cacheValid {
			cached := *m.current
			m.RUnlock()
			cached.Cached = true
			logPrintf("使用缓存的 GitHub 连接：%s", cached.Type)
			return &cached, nil
		}
		httpProxy := m.httpProxy
		gen := m.configGen
		m.RUnlock()

		result, err, _ := m.probeGroup.Do(fmt.Sprintf("%d:%s", gen, httpProxy), func() (any, error) {
			m.Lock()
			if m.current != nil && time.Since(m.current.LastTested) < m.cacheValid {
				cached := *m.current
				m.Unlock()
				cached.Cached = true
				return cached, nil
			}
			currentProxy := m.httpProxy
			currentGen := m.configGen
			// 回收过期私有池的空闲连接；探测失败时仍保留缓存对象供调用方回退。
			m.closeIdleConnectionsLocked()
			m.Unlock()

			// 网络探测在锁外执行，避免 3 秒级串行探测长时间阻塞 UpdateConfig 或其他调用方。
			access, probeErr := m.probeBestConnection(currentProxy)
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
			m.current = access
			res := *access
			m.Unlock()
			return res, nil
		})
		if errors.Is(err, errConfigChangedDuringProbe) {
			continue
		}
		if err != nil {
			return nil, err
		}
		access := result.(GitHubAccess)
		return &access, nil
	}
	return nil, fmt.Errorf("无法连接到 GitHub，请检查网络或代理设置")
}

func (m *Manager) probeBestConnection(httpProxy string) (*GitHubAccess, error) {
	// 1. 测试用户代理（优先使用用户代理，因为直连可能无法下载安装包）
	if httpProxy != "" {
		if m.TestConnection(ConnectionTypeProxy, httpProxy) {
			proxy, err := url.Parse(httpProxy)
			if err == nil {
				access := &GitHubAccess{
					Type: ConnectionTypeProxy,
					Client: &http.Client{
						Timeout:   30 * time.Second,
						Transport: &http.Transport{Proxy: http.ProxyURL(proxy)},
					},
					// 只保留脱敏地址：该字段会被展示和写日志，拨号由上面的 Transport 承担
					ProxyURL:   validation.RedactParsedProxyURL(proxy),
					LastTested: time.Now(),
					Cached:     false,
				}
				logPrintf("GitHub 连接方式：用户代理")
				return access, nil
			}
		}
		// 如果用户配置了代理但代理不可用，直接返回错误
		// 参考原始 TestGitHub 逻辑：如果 proxy != ""，返回 failed
		// 该错误会被上层写进日志（helpers.TestGithub），必须使用脱敏地址
		return nil, fmt.Errorf("用户配置的代理不可用：%s", validation.RedactProxyURL(httpProxy))
	}

	// 2. 测试直连
	if m.TestConnection(ConnectionTypeDirect, "") {
		access := &GitHubAccess{
			Type:       ConnectionTypeDirect,
			Client:     &http.Client{Timeout: 30 * time.Second}, // 使用较长超时
			LastTested: time.Now(),
			Cached:     false,
		}
		logPrintf("GitHub 连接方式：直连")
		return access, nil
	}

	// 3. 测试 GitHub 代理 URL（仅在用户未配置代理时）
	// 使用内置 URL 前缀镜像节点直连请求重写后的地址，不能当成 HTTP CONNECT 代理。
	if mirror, err := NormalizeMirrorURL(defaultGithubMirrorURL); err == nil && m.TestConnection(ConnectionTypeGitHubProxy, mirror) {
		access := &GitHubAccess{
			Type: ConnectionTypeGitHubProxy,
			Client: &http.Client{
				Timeout:   30 * time.Second,
				Transport: newMirrorRoundTripper(mirror, nil),
			},
			ProxyURL:   mirror,
			LastTested: time.Now(),
			Cached:     false,
		}
		logPrintf("GitHub 连接方式：GitHub 代理 URL（%s）", mirror)
		return access, nil
	}

	// 4. 全部失败
	return nil, fmt.Errorf("无法连接到 GitHub，请检查网络或代理设置")
}

// GetClient 获取配置好的 HTTP 客户端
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

// ClearCache 清除缓存，下次调用会重新测试
func (m *Manager) ClearCache() {
	m.Lock()
	defer m.Unlock()
	m.configGen++
	m.closeIdleConnectionsLocked()
	m.current = nil
	logPrintf("GitHub 连接缓存已清除")
}

// closeIdleConnectionsLocked 在持有写锁时回收私有连接池，不关闭共享默认池或活动请求。
func (m *Manager) closeIdleConnectionsLocked() {
	closeAccessIdleConnections(m.current)
}

func closeAccessIdleConnections(access *GitHubAccess) {
	if access != nil && access.Client != nil && access.Client.Transport != nil {
		access.Client.CloseIdleConnections()
	}
}
