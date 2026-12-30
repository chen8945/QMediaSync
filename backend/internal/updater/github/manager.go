package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/validation"
)

// ConnectionType 表示 GitHub 访问通道类型。
type ConnectionType string

const (
	ConnectionTypeDirect      ConnectionType = "direct"       // 直连
	ConnectionTypeProxy       ConnectionType = "proxy"        // 用户出站代理
	ConnectionTypeGitHubProxy ConnectionType = "github_proxy" // GitHub 镜像（含自定义镜像与内置加速节点）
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

// GitHubAccess 描述获取到的 GitHub HTTP 访问客户端与通道元信息。
type GitHubAccess struct {
	Type           ConnectionType // 当前使用的连接类型
	Client         *http.Client   // HTTP 客户端
	ProxyURL       string         // 代理或镜像展示地址，已脱敏（不含凭据和查询参数）
	IsCustomMirror bool           // Type 为 ConnectionTypeGitHubProxy 时标记是否为用户自定义镜像
	LastTested     time.Time      // 客户端获取时间
	Cached         bool           // 是否命中近期兜底偏好记忆
}

// 供上层编排识别并向前端透传安全脱敏文案的哨兵错误。
var (
	ErrCustomMirrorUnavailable = errors.New("自定义 GitHub 镜像不可用")
	ErrProxyUnavailable        = errors.New("用户配置的出站代理不可用")
)

const (
	// GithubProxyURL 内置 GitHub 代理 URL（系统加速节点）。
	GithubProxyURL = "https://gh-proxy.968899.xyz"

	mirrorURLPlaceholder       = "{url}"
	defaultCacheValid          = 10 * time.Minute
	defaultClientTimeout       = 30 * time.Second
	defaultDirectFallbackLimit = 10 * time.Second // 存在兜底候选时，直连阶段（含重定向至收到响应头）的独立预算
	probeUserAgent             = "QMediaSync-updater"
)

var (
	githubDownloadProbeURL = "https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt"
	defaultGithubMirrorURL = GithubProxyURL
	mirrorTestTimeout      = 5 * time.Second
)

var allowedOfficialGitHubHosts = map[string]struct{}{
	"github.com":                           {},
	"api.github.com":                       {},
	"raw.githubusercontent.com":            {},
	"objects.githubusercontent.com":        {},
	"release-assets.githubusercontent.com": {},
}

func emitInfo(format string, args ...any) {
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof(format, args...)
	}
}

func emitWarn(format string, args ...any) {
	if helpers.AppLogger != nil {
		helpers.AppLogger.Warnf(format, args...)
	}
}

type fallbackRoute uint8

const (
	fallbackDirect fallbackRoute = iota
	fallbackCustomMirror
	fallbackBuiltinMirror
)

type routePreference struct {
	route     fallbackRoute
	expiresAt int64 // UnixNano
}

type channelSnapshot struct {
	httpProxy      string
	redactedProxy  string
	proxyErr       error
	proxyTransport *http.Transport

	rawCustomMirror  string
	customMirror     string
	customMirrorDisp string
	customMirrorErr  error
	customMirrorRT   *mirrorRoundTripper

	directRT          *directRoundTripper // 短建连/响应头超时，供带兜底的直连通道快速切流
	mirrorBaseRT      *directRoundTripper // 标准超时，供自定义镜像与内置加速节点复用
	builtinMirrorRaw  string
	builtinMirrorDisp string
	builtinMirrorRT   *mirrorRoundTripper

	// 10 分钟兜底偏好（随快照一起替换，热更新配置时天然清零且无并发竞争）。
	apiPref      atomic.Pointer[routePreference]
	downloadPref atomic.Pointer[routePreference]
}

func newChannelSnapshot(httpProxy, customMirrorURL string) *channelSnapshot {
	snap := &channelSnapshot{
		httpProxy:       strings.TrimSpace(httpProxy),
		rawCustomMirror: strings.TrimSpace(customMirrorURL),
		directRT:        &directRoundTripper{base: newFallbackDirectTransport()},
		mirrorBaseRT:    &directRoundTripper{base: newNoEnvProxyTransport()},
	}

	if snap.httpProxy != "" {
		parsed, err := parseValidatedProxy(snap.httpProxy)
		if err != nil {
			snap.proxyErr = err
			snap.redactedProxy = validation.RedactProxyURL(snap.httpProxy)
		} else {
			snap.redactedProxy = validation.RedactParsedProxyURL(parsed)
			snap.proxyTransport = newProxyTransport(parsed)
		}
	}

	if snap.rawCustomMirror != "" {
		normalized, err := NormalizeMirrorURL(snap.rawCustomMirror)
		if err != nil {
			snap.customMirrorErr = err
			snap.customMirrorDisp = SanitizeMirrorURLForDisplay(snap.rawCustomMirror)
		} else {
			snap.customMirror = normalized
			snap.customMirrorDisp = SanitizeMirrorURLForDisplay(normalized)
			snap.customMirrorRT = newMirrorRoundTripper(normalized, snap.mirrorBaseRT)
		}
	}

	if normalized, err := NormalizeMirrorURL(defaultGithubMirrorURL); err == nil {
		snap.builtinMirrorRaw = defaultGithubMirrorURL
		snap.builtinMirrorDisp = SanitizeMirrorURLForDisplay(normalized)
		snap.builtinMirrorRT = newMirrorRoundTripper(normalized, snap.mirrorBaseRT)
	}

	return snap
}

func (s *channelSnapshot) closeIdleConnections() {
	if s == nil {
		return
	}
	if s.proxyTransport != nil {
		s.proxyTransport.CloseIdleConnections()
	}
	if s.directRT != nil {
		s.directRT.CloseIdleConnections()
	}
	if s.mirrorBaseRT != nil {
		s.mirrorBaseRT.CloseIdleConnections()
	}
}

func (s *channelSnapshot) builtinRoundTripper() (*mirrorRoundTripper, string) {
	if defaultGithubMirrorURL == s.builtinMirrorRaw && s.builtinMirrorRT != nil {
		return s.builtinMirrorRT, s.builtinMirrorDisp
	}
	normalized, err := NormalizeMirrorURL(defaultGithubMirrorURL)
	if err != nil {
		return nil, ""
	}
	return newMirrorRoundTripper(normalized, s.mirrorBaseRT), SanitizeMirrorURLForDisplay(normalized)
}

func readActivePref(slot *atomic.Pointer[routePreference], now time.Time) (fallbackRoute, bool) {
	if slot == nil {
		return fallbackDirect, false
	}
	pref := slot.Load()
	if pref == nil || now.UnixNano() >= pref.expiresAt {
		return fallbackDirect, false
	}
	return pref.route, true
}

// Manager 负责管理 GitHub 访问通道配置快照、脱敏校验与按需兜底。
type Manager struct {
	cacheValid          time.Duration
	directFallbackLimit time.Duration
	now                 func() time.Time
	state               atomic.Pointer[channelSnapshot]
}

var defaultManager = newManager("", "")

func newManager(httpProxy, customMirrorURL string) *Manager {
	m := &Manager{
		cacheValid:          defaultCacheValid,
		directFallbackLimit: defaultDirectFallbackLimit,
		now:                 time.Now,
	}
	m.state.Store(newChannelSnapshot(httpProxy, customMirrorURL))
	return m
}

func (m *Manager) effectiveDirectFallbackLimit() time.Duration {
	if m != nil && m.directFallbackLimit > 0 {
		return m.directFallbackLimit
	}
	return defaultDirectFallbackLimit
}

func (m *Manager) currentTime() time.Time {
	if m != nil && m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *Manager) snapshot() *channelSnapshot {
	if m == nil {
		return defaultManager.state.Load()
	}
	if snap := m.state.Load(); snap != nil {
		return snap
	}
	fresh := newChannelSnapshot("", "")
	if m.state.CompareAndSwap(nil, fresh) {
		return fresh
	}
	fresh.closeIdleConnections()
	return m.state.Load()
}

// GetManager 返回全局固定的 GitHub 访问管理器实例。
func GetManager() *Manager {
	return defaultManager
}

// InitManagerWithMirror 使用出站代理与自定义 GitHub 镜像地址初始化全局管理器配置。
func InitManagerWithMirror(httpProxy, customMirrorURL string) {
	defaultManager.UpdateNetworkConfig(httpProxy, customMirrorURL)
}

// UpdateNetworkConfig 更新全局管理器的出站代理与自定义 GitHub 镜像配置，并清空通道偏好缓存。
func UpdateNetworkConfig(httpProxy, customMirrorURL string) {
	defaultManager.UpdateNetworkConfig(httpProxy, customMirrorURL)
}

// UpdateNetworkConfig 原子替换当前管理器的网络配置快照，在锁外回收旧空闲连接并写日志。
func (m *Manager) UpdateNetworkConfig(httpProxy, customMirrorURL string) {
	if m == nil {
		return
	}
	next := newChannelSnapshot(httpProxy, customMirrorURL)
	old := m.state.Swap(next)
	old.closeIdleConnections()
	emitInfo("GitHub 管理器网络配置已更新，连接缓存已清除")
}

// HTTPProxy 返回当前配置给管理器的出站代理地址。
func (m *Manager) HTTPProxy() string {
	if m == nil {
		return ""
	}
	return m.snapshot().httpProxy
}

// CustomMirrorURL 返回当前配置给管理器的自定义 GitHub 镜像地址（合法地址已规范化）。
func (m *Manager) CustomMirrorURL() string {
	if m == nil {
		return ""
	}
	snap := m.snapshot()
	if snap.customMirror != "" {
		return snap.customMirror
	}
	return snap.rawCustomMirror
}

// ActiveChannelStatus 返回当前生效的 GitHub 下载通道状态（零锁、不触发网络请求、校验 10 分钟固定窗口）。
// 仅依据下载配置（Tier 1 自定义镜像 / Tier 2 出站代理）与近期下载偏好（Tier 3 直连 / Tier 4 内置节点）判定，不借用 API 通道偏好。
func (m *Manager) ActiveChannelStatus() ChannelStatus {
	if m == nil {
		return ChannelStatus{
			Mode:  ChannelModeDirect,
			Label: "直连 GitHub",
		}
	}

	snap := m.snapshot()
	proxyConfigured := snap.httpProxy != ""
	if snap.rawCustomMirror != "" {
		return ChannelStatus{
			Mode:            ChannelModeCustomMirror,
			Label:           "使用自定义镜像",
			MirrorURL:       snap.customMirrorDisp,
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

	now := m.currentTime()
	route, ok := readActivePref(&snap.downloadPref, now)
	if ok && route == fallbackBuiltinMirror {
		_, mirrorDisp := snap.builtinRoundTripper()
		if mirrorDisp == "" {
			mirrorDisp = SanitizeMirrorURLForDisplay(defaultGithubMirrorURL)
		}
		return ChannelStatus{
			Mode:            ChannelModeBuiltinMirror,
			Label:           "内置加速节点",
			MirrorURL:       mirrorDisp,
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

// GetAPIAccess 获取访问 GitHub Release 元数据 API（api.github.com）的客户端。
// 若配置了出站代理，严格使用代理（不可用不回退）；
// 否则按真实请求按需顺序回退：直连 -> 自定义镜像（若配置且有效）-> 内置加速节点，并缓存偏好 10 分钟。
func (m *Manager) GetAPIAccess(ctx context.Context) (*GitHubAccess, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	snap := m.snapshot()
	now := m.currentTime()
	if snap.httpProxy != "" {
		return buildStrictProxyAccess(snap, now)
	}

	candidates := make([]fallbackCandidate, 0, 3)
	candidates = append(candidates, fallbackCandidate{
		route: fallbackDirect,
		rt:    snap.directRT,
		label: "直连",
	})
	if snap.customMirrorRT != nil {
		candidates = append(candidates, fallbackCandidate{
			route:   fallbackCustomMirror,
			rt:      snap.customMirrorRT,
			label:   "自定义镜像",
			display: snap.customMirrorDisp,
		})
	}
	if builtinRT, builtinDisp := snap.builtinRoundTripper(); builtinRT != nil {
		candidates = append(candidates, fallbackCandidate{
			route:   fallbackBuiltinMirror,
			rt:      builtinRT,
			label:   "内置加速节点",
			display: builtinDisp,
		})
	}

	prefRoute, hasPref := readActivePref(&snap.apiPref, now)
	ordered := reorderCandidates(candidates, prefRoute, hasPref)
	rt := &fallbackRoundTripper{
		candidates:          ordered,
		prefSlot:            &snap.apiPref,
		cacheValid:          m.cacheValid,
		directFallbackLimit: m.effectiveDirectFallbackLimit(),
		now:                 m.currentTime,
		isAPI:               true,
	}

	return buildFallbackAccess(ordered[0], hasPref, now, rt), nil
}

// GetAPIClient 获取访问 GitHub Release 元数据 API（api.github.com）的 HTTP 客户端。
func (m *Manager) GetAPIClient(ctx context.Context) (*http.Client, error) {
	access, err := m.GetAPIAccess(ctx)
	if err != nil {
		return nil, err
	}
	return access.Client, nil
}

// GetDownloadAccess 获取下载 GitHub Release 资产的客户端（严格执行 4 级优先级）。
// Tier 1（自定义镜像）与 Tier 2（出站代理）零预探测直建常驻连接，不可用时显式报错且绝不静默回退；
// 仅在二者均为空时按真实请求首包前自动兜底（直连 -> 内置加速节点），并在单次下载/验签会话内锁定胜出通道。
func (m *Manager) GetDownloadAccess(ctx context.Context) (*GitHubAccess, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	snap := m.snapshot()
	now := m.currentTime()

	// Tier 1：用户自定义 GitHub 镜像（不可用绝不回退）。
	if snap.rawCustomMirror != "" {
		if snap.customMirrorErr != nil {
			emitWarn("自定义 GitHub 镜像地址无效（%s）：%v，已阻止回退直连或内置加速节点", snap.customMirrorDisp, snap.customMirrorErr)
			return nil, fmt.Errorf("%w（%s），请检查自定义 GitHub 镜像设置：%v", ErrCustomMirrorUnavailable, snap.customMirrorDisp, snap.customMirrorErr)
		}
		return &GitHubAccess{
			Type:           ConnectionTypeGitHubProxy,
			IsCustomMirror: true,
			ProxyURL:       snap.customMirrorDisp,
			Client: &http.Client{
				Timeout: defaultClientTimeout,
				Transport: &strictRoundTripper{
					base:     snap.customMirrorRT,
					sentinel: ErrCustomMirrorUnavailable,
					kind:     "自定义 GitHub 镜像",
					display:  snap.customMirrorDisp,
				},
			},
			LastTested: now,
		}, nil
	}

	// Tier 2：用户出站代理（不可用绝不绕过代理）。
	if snap.httpProxy != "" {
		return buildStrictProxyAccess(snap, now)
	}

	// Tier 3 & Tier 4：直连优先，首包前失败自动切换内置加速节点并在本次会话内锁定。
	candidates := make([]fallbackCandidate, 0, 2)
	candidates = append(candidates, fallbackCandidate{
		route: fallbackDirect,
		rt:    snap.directRT,
		label: "直连",
	})
	if builtinRT, builtinDisp := snap.builtinRoundTripper(); builtinRT != nil {
		candidates = append(candidates, fallbackCandidate{
			route:   fallbackBuiltinMirror,
			rt:      builtinRT,
			label:   "内置加速节点",
			display: builtinDisp,
		})
	}

	prefRoute, hasPref := readActivePref(&snap.downloadPref, now)
	ordered := reorderCandidates(candidates, prefRoute, hasPref)
	rt := &fallbackRoundTripper{
		candidates:          ordered,
		prefSlot:            &snap.downloadPref,
		cacheValid:          m.cacheValid,
		directFallbackLimit: m.effectiveDirectFallbackLimit(),
		now:                 m.currentTime,
		pinOnSuccess:        true,
	}

	return buildFallbackAccess(ordered[0], hasPref, now, rt), nil
}

// GetDownloadClient 获取下载 GitHub Release 资产（发布包、checksums.txt、checksums.txt.sig）的 HTTP 客户端。
func (m *Manager) GetDownloadClient(ctx context.Context) (*http.Client, error) {
	access, err := m.GetDownloadAccess(ctx)
	if err != nil {
		return nil, err
	}
	return access.Client, nil
}

func buildStrictProxyAccess(snap *channelSnapshot, now time.Time) (*GitHubAccess, error) {
	if snap.proxyErr != nil {
		emitWarn("用户配置的出站代理地址无效（%s）：%v，已阻止绕过代理直连", snap.redactedProxy, snap.proxyErr)
		return nil, fmt.Errorf("%w（%s）：%v", ErrProxyUnavailable, snap.redactedProxy, snap.proxyErr)
	}
	return &GitHubAccess{
		Type:     ConnectionTypeProxy,
		ProxyURL: snap.redactedProxy,
		Client: &http.Client{
			Timeout: defaultClientTimeout,
			Transport: &strictRoundTripper{
				base:     snap.proxyTransport,
				sentinel: ErrProxyUnavailable,
				kind:     "出站代理",
				display:  snap.redactedProxy,
			},
		},
		LastTested: now,
	}, nil
}

func buildFallbackAccess(primary fallbackCandidate, cached bool, now time.Time, rt http.RoundTripper) *GitHubAccess {
	access := &GitHubAccess{
		Type: ConnectionTypeDirect,
		Client: &http.Client{
			Timeout:   defaultClientTimeout,
			Transport: rt,
		},
		LastTested: now,
		Cached:     cached,
	}
	switch primary.route {
	case fallbackCustomMirror:
		access.Type = ConnectionTypeGitHubProxy
		access.IsCustomMirror = true
		access.ProxyURL = primary.display
	case fallbackBuiltinMirror:
		access.Type = ConnectionTypeGitHubProxy
		access.IsCustomMirror = false
		access.ProxyURL = primary.display
	}
	return access
}

type fallbackCandidate struct {
	route   fallbackRoute
	rt      http.RoundTripper
	label   string
	display string
}

func reorderCandidates(candidates []fallbackCandidate, preferred fallbackRoute, hasPref bool) []fallbackCandidate {
	if !hasPref || len(candidates) <= 1 || candidates[0].route == preferred {
		return candidates
	}
	for i := 1; i < len(candidates); i++ {
		if candidates[i].route == preferred {
			ordered := make([]fallbackCandidate, 0, len(candidates))
			ordered = append(ordered, candidates[i])
			ordered = append(ordered, candidates[:i]...)
			ordered = append(ordered, candidates[i+1:]...)
			return ordered
		}
	}
	return candidates
}

// strictRoundTripper 包装确定性通道（Tier 1 自定义镜像 / Tier 2 出站代理），
// 传输层失败时记录脱敏 WARN 并包装哨兵错误，绝不静默回退。
type strictRoundTripper struct {
	base     http.RoundTripper
	sentinel error
	kind     string
	display  string
}

func (rt *strictRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := rt.base.RoundTrip(req)
	if err == nil {
		return resp, nil
	}
	if req != nil && req.Context().Err() != nil {
		return nil, req.Context().Err()
	}
	safeErr := sanitizeTransportError(err)
	emitWarn("%s不可用（%s）：%v，已阻止静默回退", rt.kind, rt.display, safeErr)
	return nil, fmt.Errorf("%w（%s）：%w", rt.sentinel, rt.display, safeErr)
}

func (rt *strictRoundTripper) CloseIdleConnections() {
	if closer, ok := rt.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// cancelOnCloseReadCloser 在响应体关闭时释放按候选分配的响应头预算上下文，防止 context 泄漏。
type cancelOnCloseReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (r *cancelOnCloseReadCloser) Close() error {
	err := r.ReadCloser.Close()
	if r.cancel != nil {
		r.cancel()
	}
	return err
}

// fallbackRoundTripper 在无固定约束的通道上按候选顺序用真实请求按需兜底。
// 每个候选通道内部先走完完整重定向链拿到最终响应，再判定成败与锁定会话通道；
// 存在后续候选时为当前候选的首包获取保留独立预算，避免慢直连耗尽整体超时；调用方取消时立即中止。
type fallbackRoundTripper struct {
	candidates          []fallbackCandidate
	prefSlot            *atomic.Pointer[routePreference]
	cacheValid          time.Duration
	directFallbackLimit time.Duration
	now                 func() time.Time
	isAPI               bool
	pinOnSuccess        bool
	pinned              atomic.Uint32 // 0 表示未锁定；>0 时为 fallbackRoute + 1
}

func (rt *fallbackRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, errors.New("请求或 URL 为空")
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}

	candidates := rt.candidates
	if rt.pinOnSuccess {
		if pinned := rt.pinned.Load(); pinned > 0 {
			targetRoute := fallbackRoute(pinned - 1)
			for _, c := range candidates {
				if c.route == targetRoute {
					candidates = []fallbackCandidate{c}
					break
				}
			}
		}
	}

	canFallback := (req.Method == http.MethodGet || req.Method == http.MethodHead) &&
		(req.Body == nil || req.Body == http.NoBody)

	var lastErr error
	for idx, cand := range candidates {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}

		hasNext := canFallback && idx+1 < len(candidates)
		attemptCtx := req.Context()
		var (
			attemptCancel context.CancelFunc
			headerTimer   *time.Timer
			timerSettled  atomic.Bool
		)
		if hasNext && rt.directFallbackLimit > 0 {
			attemptCtx, attemptCancel = context.WithCancel(req.Context())
			headerTimer = time.AfterFunc(rt.directFallbackLimit, func() {
				if timerSettled.CompareAndSwap(false, true) {
					attemptCancel()
				}
			})
		}

		attemptReq := req.Clone(attemptCtx)
		attemptReq.RequestURI = ""

		// 每个候选独立走完允许的重定向链（共享底层常驻连接池），避免中间 302 提前锁死通道或被 API 镜像误判失败。
		attemptClient := &http.Client{Transport: cand.rt}
		resp, err := attemptClient.Do(attemptReq)

		var budgetHit bool
		if headerTimer != nil {
			headerTimer.Stop()
			// CAS 互斥保证定时器与主协程严格二选一：主协程胜出后定时器绝不再取消 attemptCtx。
			budgetHit = !timerSettled.CompareAndSwap(false, true)
		}
		if budgetHit {
			attemptCancel()
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			if req.Context().Err() != nil {
				return nil, req.Context().Err()
			}
			lastErr = context.DeadlineExceeded
			continue
		}

		if err != nil {
			if attemptCancel != nil {
				attemptCancel()
			}
			if req.Context().Err() != nil {
				return nil, req.Context().Err()
			}
			lastErr = sanitizeTransportError(err)
			if hasNext {
				continue
			}
			return nil, lastErr
		}

		if hasNext && shouldFallbackOnStatus(resp.StatusCode, rt.isAPI, cand.route) {
			// 失败候选放弃连接复用：先取消本次尝试再关闭响应体，避免上游 5xx 响应体停滞阻塞切流。
			if attemptCancel != nil {
				attemptCancel()
			}
			if resp.Body != nil {
				_ = resp.Body.Close()
			}
			if rt.isAPI && cand.route == fallbackCustomMirror {
				emitInfo("自定义 GitHub 镜像不支持 Release API 重写（%s），将尝试内置加速节点获取版本列表", cand.display)
			}
			continue
		}

		if attemptCancel != nil {
			if resp.Body != nil {
				resp.Body = &cancelOnCloseReadCloser{ReadCloser: resp.Body, cancel: attemptCancel}
			} else {
				attemptCancel()
			}
		}

		if (resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices) ||
			resp.StatusCode == http.StatusNotModified {
			if rt.pinOnSuccess {
				rt.pinned.CompareAndSwap(0, uint32(cand.route)+1)
			}
			rt.recordPreference(cand)
		}
		return resp, nil
	}

	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("无法连接到 GitHub，请检查网络或代理设置")
}

func (rt *fallbackRoundTripper) recordPreference(cand fallbackCandidate) {
	if rt.prefSlot == nil || rt.cacheValid <= 0 {
		return
	}
	now := time.Now()
	if rt.now != nil {
		now = rt.now()
	}
	if prev := rt.prefSlot.Load(); prev != nil && prev.route == cand.route && now.UnixNano() < prev.expiresAt {
		// 保留首次选中时的固定到期时间，不因连续命中而滑动续期，确保到期后自然重新尝试直连。
		return
	}
	prev := rt.prefSlot.Swap(&routePreference{
		route:     cand.route,
		expiresAt: now.Add(rt.cacheValid).UnixNano(),
	})
	if prev == nil || prev.route != cand.route {
		channel := "下载"
		if rt.isAPI {
			channel = "API"
		}
		if cand.display != "" {
			emitInfo("GitHub %s 连接方式：%s（%s）", channel, cand.label, cand.display)
		} else {
			emitInfo("GitHub %s 连接方式：%s", channel, cand.label)
		}
	}
}

func shouldFallbackOnStatus(status int, isAPI bool, route fallbackRoute) bool {
	if isAPI && route != fallbackDirect {
		return status != http.StatusOK
	}
	return status == http.StatusForbidden || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
}

func drainAndCloseBody(body io.ReadCloser, limit int64) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, limit))
	_ = body.Close()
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

func newNoEnvProxyTransport() *http.Transport {
	tr := newBaseHTTPTransport()
	tr.Proxy = nil
	return tr
}

// newFallbackDirectTransport 返回用于带兜底直连通道的私有传输层：
// 收紧建连、TLS 与响应头超时，避免慢直连在首包阶段耗尽 30 秒总预算；收到响应头后不限制大文件流读取。
func newFallbackDirectTransport() *http.Transport {
	tr := newNoEnvProxyTransport()
	tr.DialContext = (&net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	tr.TLSHandshakeTimeout = 5 * time.Second
	tr.ResponseHeaderTimeout = 8 * time.Second
	return tr
}

func newProxyTransport(proxy *url.URL) *http.Transport {
	tr := newBaseHTTPTransport()
	tr.Proxy = http.ProxyURL(proxy)
	return tr
}

// directRoundTripper 始终使用显式 Proxy: nil 的私有连接池，隔离进程环境代理；
// 仅当测试把 http.DefaultTransport 替换为自定义 RoundTripper 时自动透传给测试替身。
type directRoundTripper struct {
	base *http.Transport
}

func (rt *directRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if _, isStd := http.DefaultTransport.(*http.Transport); !isStd && http.DefaultTransport != nil {
		return http.DefaultTransport.RoundTrip(req)
	}
	return rt.base.RoundTrip(req)
}

func (rt *directRoundTripper) CloseIdleConnections() {
	if rt != nil && rt.base != nil {
		rt.base.CloseIdleConnections()
	}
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

func (rt *mirrorRoundTripper) CloseIdleConnections() {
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
		resp, rtErr := rt.base.RoundTrip(cloned)
		if rtErr == nil && resp != nil {
			resolveRelativeMirrorRedirect(resp, targetURL)
		}
		return resp, rtErr
	}
	// 镜像服务器自身返回的重定向目标若落在镜像同源下，直接透传而不二次拼接。
	if strings.EqualFold(req.URL.Scheme, rt.mirrorScheme) && strings.EqualFold(req.URL.Host, rt.mirrorHost) {
		cloned.Host = req.URL.Host
		resp, rtErr := rt.base.RoundTrip(cloned)
		if rtErr == nil && resp != nil {
			resolveRelativeMirrorRedirect(resp, cloned.URL)
		}
		return resp, rtErr
	}
	return nil, err
}

// resolveRelativeMirrorRedirect 将镜像返回的相对 Location 按镜像实际请求地址展开为绝对 URL，
// 防止 http.Client 按重写前的原始 GitHub URL 误解析相对路径而触发重定向循环。
func resolveRelativeMirrorRedirect(resp *http.Response, mirrorReqURL *url.URL) {
	if resp == nil || mirrorReqURL == nil || resp.StatusCode < http.StatusMultipleChoices || resp.StatusCode >= http.StatusBadRequest {
		return
	}
	loc := resp.Header.Get("Location")
	if loc == "" {
		return
	}
	locURL, err := url.Parse(loc)
	if err != nil || locURL.IsAbs() {
		return
	}
	resp.Header.Set("Location", mirrorReqURL.ResolveReference(locURL).String())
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
	drainAndCloseBody(headResp.Body, 1024)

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
	defer drainAndCloseBody(getResp.Body, 1024)
	if getResp.StatusCode == http.StatusOK || getResp.StatusCode == http.StatusPartialContent {
		return nil
	}
	return fmt.Errorf("HTTP 状态码：%d", getResp.StatusCode)
}

// TestMirrorConnection 校验并直连探测指定 GitHub 镜像地址的下载连通性与延迟，不修改当前管理器运行状态。
func TestMirrorConnection(ctx context.Context, rawMirrorURL string) (time.Duration, error) {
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

	directRT := &directRoundTripper{base: newNoEnvProxyTransport()}
	defer directRT.CloseIdleConnections()

	probeCtx, cancel := context.WithTimeout(ctx, mirrorTestTimeout)
	defer cancel()

	client := &http.Client{
		Transport: newMirrorRoundTripper(mirror, directRT),
	}

	start := time.Now()
	if err := probeDownloadWithClient(probeCtx, client, githubDownloadProbeURL); err != nil {
		return 0, fmt.Errorf("GitHub 镜像连接测试失败（%s）：%w", SanitizeMirrorURLForDisplay(mirror), err)
	}
	return time.Since(start), nil
}
