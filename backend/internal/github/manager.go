package github

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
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
)

var (
	githubReleaseProbeURL       = "https://api.github.com/repos/chen8945/QMediaSync/releases"
	errConfigChangedDuringProbe = errors.New("github config changed during probe")
)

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

// TestConnection 测试指定方式的连接是否可用
func (m *Manager) TestConnection(connType ConnectionType, proxyURL string) bool {
	client := &http.Client{
		Timeout: m.testTimeout,
	}

	// 根据类型配置代理
	var transport *http.Transport
	if connType == ConnectionTypeProxy && proxyURL != "" {
		proxy, err := url.Parse(proxyURL)
		if err != nil {
			// 不能直接打印 err：url.Error 会回显整个原始地址，代理地址常带用户名密码
			logPrintf("代理 URL 解析失败：%v", validation.ProxyParseError(err))
			return false
		}
		transport = &http.Transport{
			Proxy: http.ProxyURL(proxy),
		}
	} else if connType == ConnectionTypeGitHubProxy && proxyURL != "" {
		// GitHub 代理 URL 模式：将请求发送到代理服务器
		proxy, err := url.Parse(proxyURL)
		if err != nil {
			logPrintf("GitHub 代理 URL 解析失败：%v", validation.ProxyParseError(err))
			return false
		}
		transport = &http.Transport{
			Proxy: http.ProxyURL(proxy),
		}
	}

	if transport != nil {
		client.Transport = transport
		defer transport.CloseIdleConnections()
	}

	resp, err := client.Get(githubReleaseProbeURL)
	if err != nil {
		return false
	}
	defer resp.Body.Close()

	return resp.StatusCode == 200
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
	// 使用内置的 GitHub 加速节点
	if m.TestConnection(ConnectionTypeGitHubProxy, GithubProxyURL) {
		proxy, err := url.Parse(GithubProxyURL)
		if err == nil {
			access := &GitHubAccess{
				Type: ConnectionTypeGitHubProxy,
				Client: &http.Client{
					Timeout:   30 * time.Second,
					Transport: &http.Transport{Proxy: http.ProxyURL(proxy)},
				},
				ProxyURL:   GithubProxyURL,
				LastTested: time.Now(),
				Cached:     false,
			}
			logPrintf("GitHub 连接方式：GitHub 代理 URL（%s）", GithubProxyURL)
			return access, nil
		}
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
