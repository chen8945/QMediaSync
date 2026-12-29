package configruntime

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"qmediasync/internal/helpers"
	"qmediasync/internal/logging"
)

var defaultTrustedProxyCIDRs = []string{
	"127.0.0.1/8",
	"::1/128",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"fc00::/7",
}

// DefaultUpdateCheckCron 定义自动检查更新的默认定时计划（排在 03:00 自动备份与 04:00 数据库维护之后）。
const DefaultUpdateCheckCron = "0 5 * * *"

// DefaultTrustedProxyCIDRs 定义默认受信任的反向代理网段（回环与私网地址）。
var DefaultTrustedProxyCIDRs = slices.Clone(defaultTrustedProxyCIDRs)

// AccessSecuritySnapshot 表示访问来源与受信任反向代理配置的不可变快照。
type AccessSecuritySnapshot struct {
	TrustedOrigins       []string
	TrustedProxyCIDRs    []string
	trustedProxyPrefixes []netip.Prefix
}

// ParseTrustedProxyCIDRs 解析 CIDR 或单 IP 字符串为规范化网段前缀列表。
func ParseTrustedProxyCIDRs(cidrs []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(cidrs))
	for _, entry := range cidrs {
		raw := strings.TrimSpace(entry)
		if raw == "" {
			return nil, fmt.Errorf("受信任代理配置项不能为空")
		}
		if strings.Contains(raw, "/") {
			prefix, err := netip.ParsePrefix(raw)
			if err != nil {
				return nil, fmt.Errorf("解析受信任代理 CIDR %q 失败：%w", raw, err)
			}
			prefix = prefix.Masked()
			if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
				prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96).Masked()
			}
			prefixes = append(prefixes, prefix)
			continue
		}
		addr, err := netip.ParseAddr(raw)
		if err != nil {
			return nil, fmt.Errorf("解析受信任代理 IP %q 失败：%w", raw, err)
		}
		if addr.Zone() != "" {
			return nil, fmt.Errorf("受信任代理 IP %q 不支持携带接口区域", raw)
		}
		normalized := addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(normalized, normalized.BitLen()))
	}
	return prefixes, nil
}

// NewAccessSecuritySnapshot 构建并预解析受信任代理前缀的访问安全快照。
func NewAccessSecuritySnapshot(trustedOrigins, trustedProxyCIDRs []string) (AccessSecuritySnapshot, error) {
	prefixes, err := ParseTrustedProxyCIDRs(trustedProxyCIDRs)
	if err != nil {
		return AccessSecuritySnapshot{}, err
	}
	return AccessSecuritySnapshot{
		TrustedOrigins:       slices.Clip(slices.Clone(trustedOrigins)),
		TrustedProxyCIDRs:    slices.Clip(slices.Clone(trustedProxyCIDRs)),
		trustedProxyPrefixes: slices.Clip(prefixes),
	}, nil
}

// DefaultAccessSecuritySnapshot 返回包含默认回环与私网代理网段的访问安全快照。
func DefaultAccessSecuritySnapshot() AccessSecuritySnapshot {
	snapshot, err := NewAccessSecuritySnapshot(nil, defaultTrustedProxyCIDRs)
	if err != nil {
		panic(fmt.Sprintf("内置默认受信任代理配置无效：%v", err))
	}
	return snapshot
}

// IsTrustedProxy 判断远端地址（经 Unmap 归一化 IPv4-mapped IPv6 后）是否属于受信任代理。
func (s AccessSecuritySnapshot) IsTrustedProxy(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	normalized := addr.Unmap()
	prefixes := s.trustedProxyPrefixes
	if prefixes == nil && len(s.TrustedProxyCIDRs) > 0 {
		prefixes = parseValidTrustedProxyCIDRs(s.TrustedProxyCIDRs)
	}
	for _, prefix := range prefixes {
		if prefix.Contains(normalized) {
			return true
		}
	}
	return false
}

func parseValidTrustedProxyCIDRs(cidrs []string) []netip.Prefix {
	if cidrs == nil {
		return nil
	}
	if prefixes, err := ParseTrustedProxyCIDRs(cidrs); err == nil {
		return prefixes
	}
	prefixes := make([]netip.Prefix, 0, len(cidrs))
	for _, entry := range cidrs {
		if parsed, err := ParseTrustedProxyCIDRs([]string{entry}); err == nil {
			prefixes = append(prefixes, parsed...)
		}
	}
	return prefixes
}

// LogPolicySnapshot 表示运行期日志等级与轮转策略的不可变快照。
type LogPolicySnapshot struct {
	Level        string
	MaxSizeBytes int64
	MaxBackups   int
	MaxAgeDays   int
}

// StrmDefaultsSnapshot 表示 STRM 默认扩展名、调度周期及过滤基线的不可变快照。
type StrmDefaultsSnapshot struct {
	Cron              string
	MinVideoSizeBytes int64
	VideoExts         []string
	MetaExts          []string
	StrmBaseURL       string
	LocalProxy        int
	UploadMeta        int
	DownloadMeta      int
	DeleteDir         int
	AddPath           int
	CheckMetaMtime    int
	ExcludeNames      []string
	ExcludeNameRegex  []string
}

// PlaybackSnapshot 表示播放代理与直链校验参数的不可变快照。
type PlaybackSnapshot struct {
	Emby302InsecureSkipVerify      bool
	Emby302ImagesOriginal          bool
	MultiPlaybackEnabled           bool
	StrmPreloadEnabled             bool
	URLValidityCheckEnabled        bool
	URLValidityCheckTimeoutSeconds int
}

// TransferSnapshot 表示上传下载并发与秒传等待策略的不可变快照。
type TransferSnapshot struct {
	DownloadThreads                   int
	UploadThreads                     int
	FileDetailThreads                 int
	OpenlistQPS                       int
	OpenlistRetry                     int
	OpenlistRetryDelaySeconds         int
	BaiduPanAPIQPS                    int
	FileListPageSize                  int
	UploadRapidWaitEnabled            bool
	UploadRapidWaitTimeoutSeconds     int
	UploadRapidWaitIntervalSeconds    int
	UploadRapidWaitMaxIntervalSeconds int
	UploadRapidWaitMaxAttempts        int
	UploadRapidWaitMinSize            int64
	UploadRapidWaitForceSize          int64
	UploadRapidWaitSkipUpload         bool
}

// AdvancedSnapshot 表示外部网络地址的不可变快照。
type AdvancedSnapshot struct {
	OutboundProxyURL string
	GitHubMirrorURL  string
}

// UpdatePolicySnapshot 表示自动检查更新与自动更新策略的不可变快照。
type UpdatePolicySnapshot struct {
	AutoCheckUpdate bool
	AutoUpdate      bool
	UpdateCheckCron string
}

// AppSettingsSnapshot 表示进程内统一的不可变应用设置快照。
type AppSettingsSnapshot struct {
	Generation     uint64
	AccessSecurity AccessSecuritySnapshot
	LogPolicy      LogPolicySnapshot
	StrmDefaults   StrmDefaultsSnapshot
	Playback       PlaybackSnapshot
	Transfer       TransferSnapshot
	Advanced       AdvancedSnapshot
	UpdatePolicy   UpdatePolicySnapshot
}

// BatchConfigSnapshot 表示长任务进入执行边界时捕获的只读值快照。
type BatchConfigSnapshot struct {
	Generation   uint64
	StrmDefaults StrmDefaultsSnapshot
	Playback     PlaybackSnapshot
	Transfer     TransferSnapshot
	Advanced     AdvancedSnapshot
}

// Batch 从当前应用设置快照构造长任务隔离的值快照。
func (s AppSettingsSnapshot) Batch() BatchConfigSnapshot {
	return BatchConfigSnapshot{
		Generation:   s.Generation,
		StrmDefaults: cloneStrmDefaultsSnapshot(s.StrmDefaults),
		Playback:     s.Playback,
		Transfer:     s.Transfer,
		Advanced:     s.Advanced,
	}
}

// DefaultAppSettingsSnapshot 返回内置默认配置快照。
func DefaultAppSettingsSnapshot() AppSettingsSnapshot {
	return AppSettingsSnapshot{
		AccessSecurity: DefaultAccessSecuritySnapshot(),
		LogPolicy: LogPolicySnapshot{
			Level:        logging.LogLevelInfo.String(),
			MaxSizeBytes: logging.DefaultMaxSizeBytes,
			MaxBackups:   logging.DefaultMaxBackups,
			MaxAgeDays:   logging.DefaultMaxAgeDays,
		},
		StrmDefaults: StrmDefaultsSnapshot{
			Cron:              "30 * * * *",
			MinVideoSizeBytes: helpers.DefaultStrmMinVideoSizeBytes,
			VideoExts:         slices.Clip([]string{".mp4", ".mkv", ".avi", ".mov", ".wmv", ".flv", ".webm", ".m4v", ".3gp", ".ts"}),
			MetaExts:          slices.Clip([]string{".jpg", ".jpeg", ".png", ".webp", ".nfo", ".srt", ".ass", ".svg", ".sup", ".lrc"}),
			DeleteDir:         1,
			AddPath:           3,
		},
		Playback: PlaybackSnapshot{
			URLValidityCheckEnabled:        true,
			URLValidityCheckTimeoutSeconds: 3,
		},
		Transfer: TransferSnapshot{
			DownloadThreads:                   1,
			UploadThreads:                     1,
			FileDetailThreads:                 3,
			OpenlistQPS:                       3,
			OpenlistRetry:                     1,
			OpenlistRetryDelaySeconds:         60,
			BaiduPanAPIQPS:                    3,
			FileListPageSize:                  1150,
			UploadRapidWaitTimeoutSeconds:     1800,
			UploadRapidWaitIntervalSeconds:    60,
			UploadRapidWaitMaxIntervalSeconds: 900,
			UploadRapidWaitMaxAttempts:        5,
		},
		Advanced: AdvancedSnapshot{},
		UpdatePolicy: UpdatePolicySnapshot{
			AutoCheckUpdate: true,
			AutoUpdate:      false,
			UpdateCheckCron: DefaultUpdateCheckCron,
		},
	}
}

func cloneStrmDefaultsSnapshot(in StrmDefaultsSnapshot) StrmDefaultsSnapshot {
	out := in
	out.VideoExts = slices.Clip(slices.Clone(in.VideoExts))
	out.MetaExts = slices.Clip(slices.Clone(in.MetaExts))
	out.ExcludeNames = slices.Clip(slices.Clone(in.ExcludeNames))
	out.ExcludeNameRegex = slices.Clip(slices.Clone(in.ExcludeNameRegex))
	return out
}

func cloneAccessSecuritySnapshot(in AccessSecuritySnapshot) AccessSecuritySnapshot {
	out := AccessSecuritySnapshot{
		TrustedOrigins:    slices.Clip(slices.Clone(in.TrustedOrigins)),
		TrustedProxyCIDRs: slices.Clip(slices.Clone(in.TrustedProxyCIDRs)),
	}
	if in.trustedProxyPrefixes != nil {
		out.trustedProxyPrefixes = slices.Clip(slices.Clone(in.trustedProxyPrefixes))
	} else if len(out.TrustedProxyCIDRs) > 0 {
		out.trustedProxyPrefixes = slices.Clip(parseValidTrustedProxyCIDRs(out.TrustedProxyCIDRs))
	}
	return out
}

func cloneAccessSecuritySnapshotForPublish(in AccessSecuritySnapshot) AccessSecuritySnapshot {
	out := AccessSecuritySnapshot{
		TrustedOrigins:    slices.Clip(slices.Clone(in.TrustedOrigins)),
		TrustedProxyCIDRs: slices.Clip(slices.Clone(in.TrustedProxyCIDRs)),
	}
	if len(out.TrustedProxyCIDRs) == 0 {
		out.trustedProxyPrefixes = []netip.Prefix{}
	} else {
		out.trustedProxyPrefixes = slices.Clip(parseValidTrustedProxyCIDRs(out.TrustedProxyCIDRs))
	}
	return out
}

func cloneAppSettingsSnapshot(in AppSettingsSnapshot) AppSettingsSnapshot {
	out := in
	out.AccessSecurity = cloneAccessSecuritySnapshot(in.AccessSecurity)
	out.StrmDefaults = cloneStrmDefaultsSnapshot(in.StrmDefaults)
	return out
}

// defaultAppSettingsSnapshot 预构造只读默认快照，避免零值 Store 或空指针每次读取重新解析默认 CIDR。
var defaultAppSettingsSnapshot = DefaultAppSettingsSnapshot()

// Store 维护无锁读取、串行发布的不可变配置快照。
type Store struct {
	publishMu sync.Mutex
	snapshot  atomic.Pointer[AppSettingsSnapshot]
}

// NewStore 创建已装载默认快照的 Store。
func NewStore() *Store {
	s := &Store{}
	def := defaultAppSettingsSnapshot
	s.snapshot.Store(&def)
	return s
}

func (s *Store) loadOrDefault() AppSettingsSnapshot {
	if s == nil {
		return defaultAppSettingsSnapshot
	}
	if ptr := s.snapshot.Load(); ptr != nil {
		return *ptr
	}
	return defaultAppSettingsSnapshot
}

// Current 无锁返回当前生效的只读完整设置快照。
// 发布时已冻结切片容量，调用方不得原地修改返回快照中的切片元素。
func (s *Store) Current() AppSettingsSnapshot {
	return s.loadOrDefault()
}

// CaptureBatch 无锁捕获当前设置的任务批次只读快照。
func (s *Store) CaptureBatch() BatchConfigSnapshot {
	return s.loadOrDefault().Batch()
}

// CurrentAccessSecurity 无锁返回当前访问来源与代理信任配置的只读快照。
// 调用方不得原地修改返回快照中的切片元素。
func (s *Store) CurrentAccessSecurity() AccessSecuritySnapshot {
	return s.loadOrDefault().AccessSecurity
}

// Publish 串行发布下一代不可变设置快照，并单调递增 Generation。
func (s *Store) Publish(next AppSettingsSnapshot) AppSettingsSnapshot {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()

	var prevGen uint64
	if ptr := s.snapshot.Load(); ptr != nil {
		prevGen = ptr.Generation
	}
	published := next
	published.Generation = prevGen + 1
	published.AccessSecurity = cloneAccessSecuritySnapshotForPublish(next.AccessSecurity)
	published.StrmDefaults = cloneStrmDefaultsSnapshot(next.StrmDefaults)
	s.snapshot.Store(&published)
	return cloneAppSettingsSnapshot(published)
}

// Reset 将快照恢复为初始默认状态（Generation 归零），仅用于启动初始化或测试清理。
func (s *Store) Reset() {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()

	def := DefaultAppSettingsSnapshot()
	s.snapshot.Store(&def)
}

// DefaultStore 是进程级全局配置快照仓库。
var DefaultStore = NewStore()

// Current 无锁返回进程默认仓库的当前配置快照。
func Current() AppSettingsSnapshot {
	return DefaultStore.Current()
}

// CaptureBatch 无锁从进程默认仓库捕获长任务只读配置快照。
func CaptureBatch() BatchConfigSnapshot {
	return DefaultStore.CaptureBatch()
}

// CurrentAccessSecurity 无锁返回进程默认仓库的访问安全快照。
func CurrentAccessSecurity() AccessSecuritySnapshot {
	return DefaultStore.CurrentAccessSecurity()
}

// Publish 向进程默认仓库原子发布新配置快照。
func Publish(next AppSettingsSnapshot) AppSettingsSnapshot {
	return DefaultStore.Publish(next)
}

// Reset 将进程默认仓库重置为初始默认快照。
func Reset() {
	DefaultStore.Reset()
}
