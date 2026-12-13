package playback

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/clients"
	v115open "qmediasync/internal/cloud/v115/openapi"
	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

const (
	defaultDirectLinkCacheCapacity = 1024
	defaultValidityGraceWindow     = 5 * time.Second
	defaultValidityGraceCapacity   = 1024
	baiduMaxCacheTTL               = 27000 * time.Second
	openListDefaultCacheTTL        = 60 * time.Second
	openListSignedMaxCacheTTL      = 2 * time.Minute
	baiduPanPlaybackUA             = "pan.baidu.com"
)

var (
	ErrDirectLinkInvalidRequest        = errors.New("直链解析参数无效")
	ErrDirectLinkAccountNotFound       = errors.New("网盘账号不存在")
	ErrDirectLinkFileNotFound          = errors.New("网盘文件索引不存在")
	ErrDirectLinkAccountSourceMismatch = errors.New("网盘账号来源类型不匹配")
	ErrDirectLinkEmptyResult           = errors.New("网盘返回的直链为空或已过期")
	ErrDirectLinkMultiPlaybackCopy     = errors.New("115 多端播放副本取链失败")
	ErrDirectLinkLocalFileLookup       = errors.New("网盘本地文件索引查询失败")
	errDirectLinkLeaderCanceled        = fmt.Errorf("共享直链解析请求已取消：%w", context.Canceled)
)

// DirectLinkSettings 描述影响直链模式选择与缓存校验的实时播放设置快照。
type DirectLinkSettings struct {
	LocalProxy              int
	MultiPlaybackEnabled    bool
	URLValidityCheckEnabled bool
	URLValidityCheckTimeout time.Duration
}

// DirectLinkRequest 描述一次进程内网盘或本地直链解析请求。
type DirectLinkRequest struct {
	SourceType       models.SourceType
	AccountID        uint
	UserID           string
	FileKey          string
	UserAgent        string
	ForceDirect      bool
	OriginURL        string
	SkipCache        bool
	RespectRateLimit bool
}

// ResolvedLink 表示 DirectLinkService 解析得到的统一结构化直链结果。
type ResolvedLink struct {
	URL        string
	Headers    map[string]string
	UserAgent  string
	SourceType models.SourceType
	AccountID  uint
	Mode       string
	NeedsProxy bool
	ExpiresAt  time.Time
	FromCache  bool
}

// DirectLinkOptions 控制 DirectLinkService 的缓存容量、传输层与可替换依赖（便于测试注入）。
type DirectLinkOptions struct {
	CacheCapacity       int
	ValidityGraceWindow time.Duration
	Manager             *Manager
	Preloader           *Preloader
	Transport           http.RoundTripper
	Now                 func() time.Time
	Settings            func() DirectLinkSettings
	AccountLoader       func(ctx context.Context, req DirectLinkRequest) (*models.Account, error)
	Resolve115          func(ctx context.Context, account *models.Account, pickCode, ua string) (string, error)
	Copy115             func(ctx context.Context, account *models.Account, pickCode, ua string) (string, error)
	ResolveBaiduPan     func(ctx context.Context, account *models.Account, fsID string) (string, error)
	ResolveOpenList     func(ctx context.Context, account *models.Account, remotePath string) (string, error)
	CheckURLValidity    func(ctx context.Context, rawURL, ua string, timeout time.Duration) bool
	DisableSharedCache  bool
}

type cachedDirectLink struct {
	link       ResolvedLink
	accountID  uint
	sharedKey  string
	expiresAt  time.Time
	lastUsedAt time.Time
}

type validityGraceEntry struct {
	url       string
	validAt   time.Time
	expiresAt time.Time
}

type directLinkFlight struct {
	done chan struct{}
	link ResolvedLink
	err  error
}

// DirectLinkService 统一承接全站 115 / 百度网盘 / OpenList / 本地直链的进程内解析、
// 同键防惊群合并、有界缓存与按账号精准失效，消除控制器与反代之间的 HTTP 自回环。
type DirectLinkService struct {
	opts      DirectLinkOptions
	manager   *Manager
	preloader *Preloader
	transport http.RoundTripper

	mu              sync.Mutex
	inFlight        map[string]*directLinkFlight
	entries         map[string]cachedDirectLink
	accountKeys     map[uint]map[string]struct{}
	accountGen      map[uint]uint64
	clearGen        uint64
	validity        map[string]validityGraceEntry
	preloadInFlight map[string]chan struct{}
}

var defaultDirectLinkTransport = &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	MaxIdleConns:          32,
	MaxIdleConnsPerHost:   8,
	IdleConnTimeout:       30 * time.Second,
	TLSHandshakeTimeout:   5 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
}

// DefaultDirectLinkService 是进程级共享直链解析服务单例。
var DefaultDirectLinkService = NewDirectLinkService(DirectLinkOptions{})

// NewDirectLinkService 创建独立的直链解析服务实例。
func NewDirectLinkService(opts DirectLinkOptions) *DirectLinkService {
	if opts.CacheCapacity <= 0 {
		opts.CacheCapacity = defaultDirectLinkCacheCapacity
	}
	if opts.ValidityGraceWindow <= 0 {
		opts.ValidityGraceWindow = defaultValidityGraceWindow
	}
	transport := opts.Transport
	if transport == nil {
		transport = defaultDirectLinkTransport
	}
	return &DirectLinkService{
		opts:            opts,
		manager:         opts.Manager,
		preloader:       opts.Preloader,
		transport:       transport,
		inFlight:        make(map[string]*directLinkFlight),
		entries:         make(map[string]cachedDirectLink),
		accountKeys:     make(map[uint]map[string]struct{}),
		accountGen:      make(map[uint]uint64),
		validity:        make(map[string]validityGraceEntry),
		preloadInFlight: make(map[string]chan struct{}),
	}
}

func (s *DirectLinkService) activeManager() *Manager {
	if s != nil && s.manager != nil {
		return s.manager
	}
	return DefaultManager
}

func (s *DirectLinkService) activePreloader() *Preloader {
	if s != nil && s.preloader != nil {
		return s.preloader
	}
	return DefaultPreloader
}

func (s *DirectLinkService) waitInFlightPreload(ctx context.Context, cacheKey string) error {
	s.mu.Lock()
	ch := s.preloadInFlight[cacheKey]
	s.mu.Unlock()
	if ch == nil {
		return nil
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *DirectLinkService) now() time.Time {
	if s.opts.Now != nil {
		return s.opts.Now()
	}
	return time.Now()
}

func (s *DirectLinkService) settings() DirectLinkSettings {
	if s.opts.Settings != nil {
		cfg := s.opts.Settings()
		cfg.URLValidityCheckTimeout = clampURLValidityTimeout(cfg.URLValidityCheckTimeout)
		return cfg
	}
	return defaultDirectLinkSettings()
}

func defaultDirectLinkSettings() DirectLinkSettings {
	if snap := configruntime.Current(); snap.Generation > 0 {
		timeout := time.Duration(snap.Playback.URLValidityCheckTimeoutSeconds) * time.Second
		return DirectLinkSettings{
			LocalProxy:              snap.StrmDefaults.LocalProxy,
			MultiPlaybackEnabled:    snap.Playback.MultiPlaybackEnabled,
			URLValidityCheckEnabled: snap.Playback.URLValidityCheckEnabled,
			URLValidityCheckTimeout: clampURLValidityTimeout(timeout),
		}
	}
	state := configsettings.GetPlaybackSettingsState()
	return DirectLinkSettings{
		LocalProxy:              state.LocalProxy,
		MultiPlaybackEnabled:    state.MultiPlaybackEnabled == 1,
		URLValidityCheckEnabled: state.URLValidityCheckEnabled == 1,
		URLValidityCheckTimeout: clampURLValidityTimeout(time.Duration(state.URLValidityCheckTimeoutSeconds) * time.Second),
	}
}

func clampURLValidityTimeout(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		return time.Duration(models.DefaultURLValidityCheckTimeoutSeconds) * time.Second
	}
	maxWait := time.Duration(models.MaxURLValidityCheckTimeoutSeconds) * time.Second
	if timeout > maxWait {
		return maxWait
	}
	return timeout
}

// DirectLinkCacheLabel 返回面向日志的直链缓存类型标签。
func DirectLinkCacheLabel(sourceType models.SourceType) string {
	switch sourceType {
	case models.SourceType115:
		return "115 直链"
	case models.SourceTypeBaiduPan:
		return "百度网盘直链"
	case models.SourceTypeOpenList:
		return "OpenList 直链"
	default:
		return "第三方直链"
	}
}

// ParseInternalDirectLinkURL 解析 QMediaSync 自有 STRM 取链地址（不含外部前缀）。
func ParseInternalDirectLinkURL(rawURL string) (DirectLinkRequest, bool) {
	return ParseInternalDirectLinkURLWithPrefixes(rawURL, nil)
}

// ParseInternalDirectLinkURLWithPrefixes 解析可能携带子路径前缀的 QMediaSync 自有取链地址。
func ParseInternalDirectLinkURLWithPrefixes(rawURL string, prefixes []string) (DirectLinkRequest, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.User != nil || u.Opaque != "" || u.Fragment != "" ||
		(u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https") || u.RawPath != "" {
		return DirectLinkRequest{}, false
	}
	if path.Clean(u.Path) != u.Path || strings.ContainsAny(u.Path, "\\\x00") {
		return DirectLinkRequest{}, false
	}
	endpoint := u.Path
	if !isDirectLinkEndpointPath(endpoint) {
		matchedEndpoint := ""
		longestPrefix := -1
		for _, rawPrefix := range prefixes {
			prefix := strings.TrimRight(strings.TrimSpace(rawPrefix), "/")
			if prefix == "" {
				continue
			}
			if candidate, matched := strings.CutPrefix(u.Path, prefix); matched && len(prefix) > longestPrefix && isDirectLinkEndpointPath(candidate) {
				matchedEndpoint = candidate
				longestPrefix = len(prefix)
			}
		}
		if matchedEndpoint == "" {
			return DirectLinkRequest{}, false
		}
		endpoint = matchedEndpoint
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return DirectLinkRequest{}, false
	}
	for _, values := range query {
		if len(values) != 1 {
			return DirectLinkRequest{}, false
		}
	}
	if endpoint == "/openlist/url" {
		accountID, err := strconv.ParseUint(query.Get("account_id"), 10, 32)
		if err != nil {
			return DirectLinkRequest{}, false
		}
		req := OpenListFileURLRequest{AccountID: uint(accountID), Path: query.Get("path")}
		if req.Validate() != nil {
			return DirectLinkRequest{}, false
		}
		return DirectLinkRequest{
			SourceType: models.SourceTypeOpenList,
			AccountID:  req.AccountID,
			FileKey:    req.Path,
			OriginURL:  rawURL,
		}, true
	}
	var sourceType models.SourceType
	switch {
	case endpoint == "/115/newurl", strings.HasPrefix(endpoint, "/115/url/") && len(endpoint) > len("/115/url/"):
		sourceType = models.SourceType115
	case strings.HasPrefix(endpoint, "/baidupan/url/") && len(endpoint) > len("/baidupan/url/"):
		sourceType = models.SourceTypeBaiduPan
	default:
		return DirectLinkRequest{}, false
	}
	force := 0
	if rawForce := query.Get("force"); rawForce != "" {
		force, err = strconv.Atoi(rawForce)
		if err != nil {
			return DirectLinkRequest{}, false
		}
	}
	remoteReq := RemoteFileURLRequest{
		PickCode: query.Get("pickcode"),
		UserID:   query.Get("userid"),
		Force:    force,
	}
	if remoteReq.Validate() != nil || len(remoteReq.PickCode) > 256 || len(remoteReq.UserID) > 256 {
		return DirectLinkRequest{}, false
	}
	return DirectLinkRequest{
		SourceType:  sourceType,
		UserID:      remoteReq.UserID,
		FileKey:     remoteReq.PickCode,
		ForceDirect: remoteReq.Force == 1,
		OriginURL:   rawURL,
	}, true
}

func isDirectLinkEndpointPath(endpoint string) bool {
	return endpoint == "/openlist/url" ||
		endpoint == "/115/newurl" ||
		(strings.HasPrefix(endpoint, "/115/url/") && len(endpoint) > len("/115/url/")) ||
		(strings.HasPrefix(endpoint, "/baidupan/url/") && len(endpoint) > len("/baidupan/url/"))
}

// IsConfiguredQMSOrigin 判断给定 URL 的 origin 是否匹配当前运行态配置的全局 StrmBaseURL。
func IsConfiguredQMSOrigin(target *url.URL) bool {
	_, matched := ConfiguredQMSOriginPrefixes(target)
	return matched
}

// ConfiguredQMSOriginPrefixes 返回当前已配置全局 StrmBaseURL 匹配 target origin 时的路径前缀列表。
func ConfiguredQMSOriginPrefixes(target *url.URL) ([]string, bool) {
	if target == nil {
		return nil, false
	}
	targetOrigin := canonicalOriginKey(target)
	if targetOrigin == "" {
		return nil, false
	}
	var baseURLs []string
	if snap := configruntime.Current(); snap.Generation > 0 {
		if strings.TrimSpace(snap.StrmDefaults.StrmBaseURL) != "" {
			baseURLs = append(baseURLs, snap.StrmDefaults.StrmBaseURL)
		}
	} else if pb := configsettings.GetPlaybackSettingsSnapshot(); strings.TrimSpace(pb.StrmBaseURL) != "" {
		baseURLs = append(baseURLs, pb.StrmBaseURL)
	}
	var prefixes []string
	matched := false
	for _, rawBase := range baseURLs {
		parsed, err := url.Parse(strings.TrimSpace(rawBase))
		if err != nil || parsed.Opaque != "" || parsed.Fragment != "" || parsed.RawQuery != "" || parsed.RawPath != "" {
			continue
		}
		if canonicalOriginKey(parsed) != targetOrigin {
			continue
		}
		matched = true
		prefix := strings.TrimRight(parsed.Path, "/")
		if prefix != "" && path.Clean(prefix) == prefix && !strings.ContainsAny(prefix, "\\\x00") {
			prefixes = append(prefixes, prefix)
		}
	}
	return prefixes, matched
}

func canonicalOriginKey(u *url.URL) string {
	if u == nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	} else {
		port = strings.TrimLeft(port, "0")
		if port == "" {
			port = "0"
		}
	}
	return strings.ToLower(u.Scheme) + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

func directLink115Mode(forceDirect bool, localProxy int) string {
	if !forceDirect && localProxy == 1 {
		return ModeProxy
	}
	return ModeDirect
}

func directLink115EffectiveUA(forceDirect bool, localProxy int, requestUA string) string {
	if directLink115Mode(forceDirect, localProxy) == ModeProxy {
		return v115open.DEFAULTUA
	}
	return requestUA
}

func shared115CacheKey(pickCode, mode, effectiveUA string) string {
	return fmt.Sprintf("115url:%s, mode=%s, ua=%s", pickCode, mode, effectiveUA)
}

func sharedBaiduCacheKey(fsID, ua string) string {
	return fmt.Sprintf("baidupanurl:%s, ua=%s", fsID, ua)
}

func directLinkPreloadIdentity(provider, cacheKey string) string {
	value, _ := json.Marshal([]string{provider, cacheKey})
	return fmt.Sprintf("%x", sha256.Sum256(value))
}

func baiduCacheTTL(tokenExpiresAt int64, now time.Time) time.Duration {
	ttl := baiduMaxCacheTTL
	if tokenExpiresAt > 0 {
		remaining := time.UnixMilli(tokenExpiresAt).Sub(now) - 5*time.Minute
		if remaining < 30*time.Second {
			remaining = 30 * time.Second
		}
		if remaining < ttl {
			ttl = remaining
		}
	}
	return ttl
}

func openListLinkExpiresAt(rawURL string, now time.Time) time.Time {
	u, err := url.Parse(rawURL)
	if err != nil {
		return now.Add(openListDefaultCacheTTL)
	}
	host := strings.ToLower(u.Hostname())
	if host == "115cdn.net" || strings.HasSuffix(host, ".115cdn.net") || u.Query().Get("t") != "" {
		signed := URLExpiresAt(rawURL, now)
		if !signed.After(now) {
			return time.Time{}
		}
		return minTime(now.Add(openListSignedMaxCacheTTL), signed)
	}
	return now.Add(openListDefaultCacheTTL)
}

// Resolve 进程内解析本地或云盘直链，支持 singleflight 去重、有界缓存、115 有效性检查与多端播放隔离。
func (s *DirectLinkService) Resolve(ctx context.Context, req DirectLinkRequest) (ResolvedLink, error) {
	if s == nil {
		return ResolvedLink{}, ErrDirectLinkInvalidRequest
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ResolvedLink{}, err
	}
	if strings.TrimSpace(req.FileKey) == "" {
		return ResolvedLink{}, fmt.Errorf("%w：缺少文件标识", ErrDirectLinkInvalidRequest)
	}
	if req.SourceType == models.SourceTypeLocal {
		return ResolvedLink{
			URL:        req.FileKey,
			SourceType: models.SourceTypeLocal,
			Mode:       ModeDirect,
		}, nil
	}
	switch req.SourceType {
	case models.SourceType115, models.SourceTypeBaiduPan, models.SourceTypeOpenList:
	default:
		return ResolvedLink{}, fmt.Errorf("%w：不支持的来源类型 %q", ErrDirectLinkInvalidRequest, req.SourceType)
	}

	account, err := s.loadAccount(ctx, req)
	if err != nil {
		return ResolvedLink{}, err
	}
	if account == nil || account.ID == 0 {
		return ResolvedLink{}, ErrDirectLinkAccountNotFound
	}
	if account.SourceType != req.SourceType {
		return ResolvedLink{}, wrapDirectLinkSecrets(fmt.Errorf("%w：期望 %s，实际 %s", ErrDirectLinkAccountSourceMismatch, req.SourceType, account.SourceType), account)
	}

	settings := s.settings()
	mode, effectiveUA, uaBucket, sharedKey := s.deriveResolutionPlan(req, settings)
	cacheKey := fmt.Sprintf("%s|%d|%s|%s", req.SourceType, account.ID, req.FileKey, uaBucket)
	flightKey := cacheKey
	if req.SkipCache {
		flightKey = "refresh|" + cacheKey
	}

	if preloader := s.activePreloader(); preloader != nil && sharedKey != "" {
		preloader.Takeover(directLinkPreloadIdentity(string(req.SourceType), sharedKey))
	}
	if !req.SkipCache {
		if err := s.waitInFlightPreload(ctx, cacheKey); err != nil {
			return ResolvedLink{}, wrapDirectLinkSecrets(err, account)
		}
	}

	// 快速命中路径：缓存有效且无需 HEAD 检查（或在宽限期内）直接无阻塞返回。
	if !req.SkipCache {
		if link, needsCheck, ok := s.fastCacheLookup(cacheKey, sharedKey, req, account, mode, effectiveUA, settings); ok && !needsCheck {
			return link, nil
		}
	}

	for {
		if err := ctx.Err(); err != nil {
			return ResolvedLink{}, wrapDirectLinkSecrets(err, account)
		}
		s.mu.Lock()
		if existing := s.inFlight[flightKey]; existing != nil {
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return ResolvedLink{}, wrapDirectLinkSecrets(ctx.Err(), account)
			case <-existing.done:
				if existing.err != nil {
					if errors.Is(existing.err, errDirectLinkLeaderCanceled) && ctx.Err() == nil {
						continue
					}
					return ResolvedLink{}, wrapDirectLinkSecrets(existing.err, account)
				}
				return cloneResolvedLink(existing.link), nil
			}
		}
		flight := &directLinkFlight{done: make(chan struct{})}
		if s.inFlight == nil {
			s.inFlight = make(map[string]*directLinkFlight)
		}
		s.inFlight[flightKey] = flight
		s.mu.Unlock()

		// 主执行方在当前协程同步完成解析与清理，彻底避免取消后残留游离后台协程或 panic 死锁。
		link, err := s.runFlight(ctx, flightKey, flight, req, account, settings, cacheKey, sharedKey, mode, effectiveUA)

		if err != nil {
			if errors.Is(err, errDirectLinkLeaderCanceled) && ctx.Err() != nil {
				return ResolvedLink{}, wrapDirectLinkSecrets(ctx.Err(), account)
			}
			return ResolvedLink{}, err
		}
		return cloneResolvedLink(link), nil
	}
}

func (s *DirectLinkService) runFlight(
	ctx context.Context,
	flightKey string,
	flight *directLinkFlight,
	req DirectLinkRequest,
	account *models.Account,
	settings DirectLinkSettings,
	cacheKey, sharedKey, mode, effectiveUA string,
) (ResolvedLink, error) {
	completed := false
	defer func() {
		if !completed {
			flight.err = errors.New("直链解析内部异常")
		}
		s.mu.Lock()
		if s.inFlight[flightKey] == flight {
			delete(s.inFlight, flightKey)
		}
		s.mu.Unlock()
		close(flight.done)
	}()

	link, err := s.resolveInFlight(ctx, req, account, settings, cacheKey, sharedKey, mode, effectiveUA)
	if err != nil {
		err = wrapDirectLinkSecrets(err, account)
	}
	flight.link = link
	flight.err = err
	completed = true
	return link, err
}

func wrapDirectLinkSecrets(err error, account *models.Account) error {
	if err == nil || account == nil {
		return err
	}
	secrets := make([]string, 0, 3)
	for _, value := range []string{account.Token, account.RefreshToken, account.Password} {
		if value != "" {
			secrets = append(secrets, value)
		}
	}
	if len(secrets) == 0 {
		return err
	}
	return helpers.WithLogSecrets(err, secrets...)
}

func (s *DirectLinkService) deriveResolutionPlan(req DirectLinkRequest, settings DirectLinkSettings) (mode, effectiveUA, uaBucket, sharedKey string) {
	switch req.SourceType {
	case models.SourceType115:
		mode = directLink115Mode(req.ForceDirect, settings.LocalProxy)
		effectiveUA = directLink115EffectiveUA(req.ForceDirect, settings.LocalProxy, req.UserAgent)
		uaBucket = mode + ":" + effectiveUA
		sharedKey = shared115CacheKey(req.FileKey, mode, effectiveUA)
	case models.SourceTypeBaiduPan:
		mode = ModeProxy
		effectiveUA = baiduPanPlaybackUA
		uaBucket = ModeProxy
		sharedKey = sharedBaiduCacheKey(req.FileKey, req.UserAgent)
	case models.SourceTypeOpenList:
		mode = ModeDirect
		effectiveUA = req.UserAgent
		uaBucket = ModeDirect
	}
	return mode, effectiveUA, uaBucket, sharedKey
}

func (s *DirectLinkService) fastCacheLookup(
	cacheKey, sharedKey string,
	req DirectLinkRequest,
	account *models.Account,
	mode, effectiveUA string,
	settings DirectLinkSettings,
) (ResolvedLink, bool, bool) {
	now := s.now()
	if cached, ok := s.getCached(cacheKey, now); ok {
		if req.SourceType == models.SourceType115 && settings.URLValidityCheckEnabled && !s.isRecentlyValidated(cacheKey, cached.URL, now) {
			return cached, true, true
		}
		cached.FromCache = true
		return cached, false, true
	}
	if !s.opts.DisableSharedCache && sharedKey != "" && db.Cache.Available() {
		startAccountGen, startClearGen := s.snapshotGeneration(account.ID)
		if raw := string(db.Cache.Get(sharedKey)); raw != "" {
			link := s.buildSharedCachedLink(req.SourceType, account, raw, mode, effectiveUA, now)
			if link.URL != "" && (link.ExpiresAt.IsZero() || link.ExpiresAt.After(now)) {
				if req.SourceType == models.SourceType115 && settings.URLValidityCheckEnabled && !s.isRecentlyValidated(cacheKey, link.URL, now) {
					return link, true, true
				}
				if !s.putCachedMemoryOnlyIfCurrent(cacheKey, sharedKey, account.ID, link, startAccountGen, startClearGen) {
					return ResolvedLink{}, false, false
				}
				link.FromCache = true
				return link, false, true
			}
		}
	}
	return ResolvedLink{}, false, false
}

func (s *DirectLinkService) resolveInFlight(
	ctx context.Context,
	req DirectLinkRequest,
	account *models.Account,
	settings DirectLinkSettings,
	cacheKey, sharedKey, mode, effectiveUA string,
) (ResolvedLink, error) {
	if err := ctx.Err(); err != nil {
		return ResolvedLink{}, errDirectLinkLeaderCanceled
	}
	startAccountGen, startClearGen := s.snapshotGeneration(account.ID)

	if !req.SkipCache {
		if cached, needsCheck, ok := s.fastCacheLookup(cacheKey, sharedKey, req, account, mode, effectiveUA, settings); ok {
			if !needsCheck {
				return cached, nil
			}
			valid := s.CheckURLValidity(ctx, cached.URL, effectiveUA, settings.URLValidityCheckTimeout)
			if ctx.Err() != nil {
				return ResolvedLink{}, errDirectLinkLeaderCanceled
			}
			if valid {
				s.markValidatedIfCurrent(cacheKey, cached.URL, account.ID, startAccountGen, startClearGen, s.now())
				s.putCachedIfCurrent(cacheKey, sharedKey, account.ID, cached, startAccountGen, startClearGen)
				cached.FromCache = true
				return cached, nil
			}
			s.evictKey(cacheKey, sharedKey, account.ID)
		}
	}

	var (
		link ResolvedLink
		err  error
	)
	switch req.SourceType {
	case models.SourceType115:
		link, err = s.resolve115Upstream(ctx, req, account, settings, mode, effectiveUA)
	case models.SourceTypeBaiduPan:
		link, err = s.resolveBaiduPanUpstream(ctx, req, account)
	case models.SourceTypeOpenList:
		link, err = s.resolveOpenListUpstream(ctx, req, account)
	default:
		return ResolvedLink{}, ErrDirectLinkInvalidRequest
	}
	if ctx.Err() != nil {
		return ResolvedLink{}, errDirectLinkLeaderCanceled
	}
	if err != nil {
		return ResolvedLink{}, err
	}

	if !link.ExpiresAt.IsZero() && link.ExpiresAt.After(s.now()) {
		s.putCachedIfCurrent(cacheKey, sharedKey, account.ID, link, startAccountGen, startClearGen)
	}
	return link, nil
}

func (s *DirectLinkService) resolve115Upstream(
	ctx context.Context,
	req DirectLinkRequest,
	account *models.Account,
	settings DirectLinkSettings,
	mode, effectiveUA string,
) (ResolvedLink, error) {
	sourceKey := SourceKey{AccountID: account.ID, UserID: account.UserId, PickCode: req.FileKey}
	slot := Slot{Mode: mode, UA: effectiveUA}
	hasOther := false
	var slotExpiresAt time.Time
	manager := s.activeManager()
	if manager != nil {
		hasOther = manager.Begin(sourceKey, slot, s.now())
		defer func() { manager.Finish(sourceKey, slot, slotExpiresAt) }()
	}

	var (
		rawURL string
		kind   = "原文件"
		err    error
	)
	if settings.MultiPlaybackEnabled && mode == ModeDirect && hasOther {
		kind = "副本"
		copyCtx, cancel := context.WithTimeout(ctx, CopyTimeout)
		rawURL, err = s.copy115(copyCtx, account, req.FileKey, effectiveUA)
		if err == nil {
			err = copyCtx.Err()
		}
		cancel()
		if ctx.Err() != nil {
			return ResolvedLink{}, ctx.Err()
		}
		if err != nil {
			return ResolvedLink{}, fmt.Errorf("%w：账号=%d，PickCode=%s，UA=%q：%w",
				ErrDirectLinkMultiPlaybackCopy, account.ID, req.FileKey, effectiveUA, err)
		}
	} else {
		rawURL, err = s.resolve115(ctx, account, req.FileKey, effectiveUA, !req.RespectRateLimit)
		if err != nil {
			return ResolvedLink{}, err
		}
	}

	now := s.now()
	deadline := URLExpiresAt(rawURL, now)
	if rawURL == "" || deadline.Unix() <= now.Unix() {
		return ResolvedLink{}, fmt.Errorf("%w（%s）", ErrDirectLinkEmptyResult, kind)
	}
	slotExpiresAt = time.Unix(deadline.Unix(), 0)
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof(
			"115 取链成功：文件=%q，账号=%d，PickCode=%s，来源=%s，模式=%s，UA=%q，原始链接=%s，最终链接=%s",
			helpers.URLFileName(rawURL), account.ID, req.FileKey, kind, mode, effectiveUA,
			validation.RedactProxyURL(req.OriginURL), validation.RedactProxyURL(rawURL),
		)
	}
	headers := map[string]string{}
	if effectiveUA != "" {
		headers["User-Agent"] = effectiveUA
	}
	return ResolvedLink{
		URL:        rawURL,
		Headers:    headers,
		UserAgent:  effectiveUA,
		SourceType: models.SourceType115,
		AccountID:  account.ID,
		Mode:       mode,
		NeedsProxy: mode == ModeProxy,
		ExpiresAt:  slotExpiresAt,
		FromCache:  false,
	}, nil
}

func (s *DirectLinkService) resolveBaiduPanUpstream(
	ctx context.Context,
	req DirectLinkRequest,
	account *models.Account,
) (ResolvedLink, error) {
	dlink, err := s.resolveBaiduPan(ctx, account, req.FileKey)
	if err != nil {
		return ResolvedLink{}, err
	}
	if strings.TrimSpace(dlink) == "" {
		return ResolvedLink{}, ErrDirectLinkEmptyResult
	}
	finalURL := dlink
	if !strings.Contains(finalURL, "access_token=") && account.Token != "" {
		sep := "?"
		if strings.Contains(finalURL, "?") {
			sep = "&"
		}
		finalURL = finalURL + sep + "access_token=" + url.QueryEscape(account.Token)
	}
	now := s.now()
	ttl := baiduCacheTTL(account.TokenExpiriesTime, now)
	expiresAt := now.Add(ttl)
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("从接口中查询到百度网盘下载链接：账号=%d，fs_id=%s", account.ID, req.FileKey)
	}
	return ResolvedLink{
		URL:        finalURL,
		Headers:    map[string]string{"User-Agent": baiduPanPlaybackUA},
		UserAgent:  baiduPanPlaybackUA,
		SourceType: models.SourceTypeBaiduPan,
		AccountID:  account.ID,
		Mode:       ModeProxy,
		NeedsProxy: true,
		ExpiresAt:  expiresAt,
		FromCache:  false,
	}, nil
}

func (s *DirectLinkService) resolveOpenListUpstream(
	ctx context.Context,
	req DirectLinkRequest,
	account *models.Account,
) (ResolvedLink, error) {
	rawURL, err := s.resolveOpenList(ctx, account, req.FileKey)
	if err != nil {
		return ResolvedLink{}, err
	}
	if !ValidExternalURL(rawURL) {
		return ResolvedLink{}, ErrDirectLinkEmptyResult
	}
	now := s.now()
	expiresAt := openListLinkExpiresAt(rawURL, now)
	headers := map[string]string{}
	if req.UserAgent != "" {
		headers["User-Agent"] = req.UserAgent
	}
	return ResolvedLink{
		URL:        rawURL,
		Headers:    headers,
		UserAgent:  req.UserAgent,
		SourceType: models.SourceTypeOpenList,
		AccountID:  account.ID,
		Mode:       ModeDirect,
		NeedsProxy: false,
		ExpiresAt:  expiresAt,
		FromCache:  false,
	}, nil
}

func (s *DirectLinkService) buildSharedCachedLink(
	sourceType models.SourceType,
	account *models.Account,
	rawURL, mode, effectiveUA string,
	now time.Time,
) ResolvedLink {
	switch sourceType {
	case models.SourceType115:
		deadline := URLExpiresAt(rawURL, now)
		if deadline.Unix() <= now.Unix() {
			return ResolvedLink{}
		}
		headers := map[string]string{}
		if effectiveUA != "" {
			headers["User-Agent"] = effectiveUA
		}
		return ResolvedLink{
			URL:        rawURL,
			Headers:    headers,
			UserAgent:  effectiveUA,
			SourceType: models.SourceType115,
			AccountID:  account.ID,
			Mode:       mode,
			NeedsProxy: mode == ModeProxy,
			ExpiresAt:  time.Unix(deadline.Unix(), 0),
			FromCache:  true,
		}
	case models.SourceTypeBaiduPan:
		parsed, err := url.Parse(rawURL)
		if err != nil || account == nil || account.Token == "" {
			return ResolvedLink{}
		}
		query, err := url.ParseQuery(parsed.RawQuery)
		if err != nil || len(query["access_token"]) != 1 || query.Get("access_token") != account.Token {
			return ResolvedLink{}
		}
		ttl := baiduCacheTTL(account.TokenExpiriesTime, now)
		return ResolvedLink{
			URL:        rawURL,
			Headers:    map[string]string{"User-Agent": baiduPanPlaybackUA},
			UserAgent:  baiduPanPlaybackUA,
			SourceType: models.SourceTypeBaiduPan,
			AccountID:  account.ID,
			Mode:       ModeProxy,
			NeedsProxy: true,
			ExpiresAt:  now.Add(ttl),
			FromCache:  true,
		}
	default:
		return ResolvedLink{}
	}
}

// ResolveExternal 解析第三方外部 HTTP(S) STRM 链接并返回统一的 ResolvedLink 结构。
func (s *DirectLinkService) ResolveExternal(ctx context.Context, rawURL string, headers http.Header, transport http.RoundTripper) (ResolvedLink, error) {
	if transport == nil {
		transport = s.transport
	}
	ua := ""
	if headers != nil {
		ua = headers.Get("User-Agent")
	}
	if cached, ok := CachedExternalLink(rawURL, ua); ok {
		if preloader := s.activePreloader(); preloader != nil {
			preloader.Takeover(ExternalLinkIdentity(rawURL, ua))
		}
		hdrs := map[string]string{}
		if ua != "" {
			hdrs["User-Agent"] = ua
		}
		return ResolvedLink{
			URL:       cached.URL,
			Headers:   hdrs,
			UserAgent: ua,
			Mode:      ModeDirect,
			ExpiresAt: cached.ExpiresAt,
			FromCache: true,
		}, nil
	}
	ext, err := ResolveExternalLink(ctx, rawURL, headers, transport)
	if err != nil {
		return ResolvedLink{}, err
	}
	hdrs := map[string]string{}
	if ua != "" {
		hdrs["User-Agent"] = ua
	}
	return ResolvedLink{
		URL:       ext.URL,
		Headers:   hdrs,
		UserAgent: ua,
		Mode:      ModeDirect,
		ExpiresAt: ext.ExpiresAt,
		FromCache: false,
	}, nil
}

// PreloadAccount 从已授权的内部 STRM 地址提取预加载账号提示，不执行 I/O。
func (s *DirectLinkService) PreloadAccount(rawURL string) PreloadAccount {
	return s.PreloadAccountWithPrefixes(rawURL, nil)
}

// PreloadAccountWithPrefixes 从可能携带子路径前缀的已授权内部 STRM 地址提取预加载账号提示，不执行 I/O。
func (s *DirectLinkService) PreloadAccountWithPrefixes(rawURL string, prefixes []string) PreloadAccount {
	req, ok := ParseInternalDirectLinkURLWithPrefixes(rawURL, prefixes)
	if !ok || strings.TrimSpace(req.UserID) == "" {
		return PreloadAccount{}
	}
	if req.SourceType != models.SourceType115 && req.SourceType != models.SourceTypeBaiduPan {
		return PreloadAccount{}
	}
	return PreloadAccount{Provider: string(req.SourceType), UserID: req.UserID}
}

// NewPreload 为内部 115 / 百度网盘 STRM 地址构造有界预加载执行器，复用 DirectLinkService 的缓存与失效语义。
func (s *DirectLinkService) NewPreload(rawURL, ua string, forceDirect bool) (string, func(context.Context, *PreloadTask) PreloadResult, bool) {
	return s.NewPreloadWithPrefixes(rawURL, nil, ua, forceDirect)
}

// NewPreloadWithPrefixes 为可能携带子路径前缀的内部 115 / 百度网盘 STRM 地址构造有界预加载执行器，复用 DirectLinkService 的缓存与失效语义。
func (s *DirectLinkService) NewPreloadWithPrefixes(rawURL string, prefixes []string, ua string, forceDirect bool) (string, func(context.Context, *PreloadTask) PreloadResult, bool) {
	if s == nil {
		return "", nil, false
	}
	req, ok := ParseInternalDirectLinkURLWithPrefixes(rawURL, prefixes)
	if !ok || (req.SourceType != models.SourceType115 && req.SourceType != models.SourceTypeBaiduPan) {
		return "", nil, false
	}
	if len(ua) > 4096 || strings.ContainsAny(ua, "\r\n\x00") {
		return "", nil, false
	}
	if forceDirect {
		req.ForceDirect = true
	}
	req.UserAgent = ua
	settings := s.settings()
	generation := configsettings.GetPlaybackSettingsSnapshot().Generation
	mode, effectiveUA, uaBucket, sharedKey := s.deriveResolutionPlan(req, settings)
	if req.SourceType == models.SourceType115 && mode == ModeDirect && strings.TrimSpace(effectiveUA) == "" {
		return "", nil, false
	}
	identity := directLinkPreloadIdentity(string(req.SourceType), sharedKey)

	var (
		preparedAccount *models.Account
		preparedKey     string
	)
	run := func(ctx context.Context, task *PreloadTask) PreloadResult {
		if !task.Valid() || ctx.Err() != nil {
			return PreloadResult{Outcome: PreloadSkipped, Reason: "canceled"}
		}
		if generation > 0 && configsettings.GetPlaybackSettingsSnapshot().Generation != generation {
			return PreloadResult{Outcome: PreloadSkipped, Reason: "canceled"}
		}
		if preparedAccount == nil {
			if !task.BindSource(PreloadAccount{Provider: string(req.SourceType), UserID: req.UserID}, identity) {
				return PreloadResult{Outcome: PreloadSkipped, Reason: "source_unavailable"}
			}
			account, err := s.loadAccount(ctx, req)
			if err != nil || account == nil || account.SourceType != req.SourceType {
				return PreloadResult{Outcome: PreloadSkipped, Reason: "account_lookup_failed"}
			}
			if account.Token == "" || account.TokenFailedReason != "" || account.UserId == "" ||
				(account.TokenExpiriesTime > 0 && account.TokenExpiriesTime <= s.now().UnixMilli()) {
				return PreloadResult{Outcome: PreloadSkipped, Reason: "account_unavailable"}
			}
			bound := PreloadAccount{Provider: string(req.SourceType), AccountID: account.ID, UserID: account.UserId}
			if !task.BindSource(bound, identity) {
				return PreloadResult{Outcome: PreloadSkipped, Reason: "source_unavailable"}
			}
			preparedAccount = account
			preparedKey = fmt.Sprintf("%s|%d|%s|%s", req.SourceType, account.ID, req.FileKey, uaBucket)
		}
		return s.warmPreload(ctx, task, req, preparedAccount, preparedKey, sharedKey, identity, mode, effectiveUA)
	}
	return identity, run, true
}

func (s *DirectLinkService) warmPreload(
	ctx context.Context,
	task *PreloadTask,
	req DirectLinkRequest,
	account *models.Account,
	cacheKey, sharedKey, identity, mode, effectiveUA string,
) PreloadResult {
	skipped := PreloadResult{Outcome: PreloadSkipped, Reason: "canceled"}
	if ctx.Err() != nil || !task.Valid() {
		return skipped
	}
	if !s.opts.DisableSharedCache && !db.Cache.Available() {
		return PreloadResult{Outcome: PreloadSkipped, Reason: "cache_unavailable"}
	}
	now := s.now()
	if account.TokenExpiriesTime > 0 && account.TokenExpiriesTime <= now.UnixMilli() {
		return PreloadResult{Outcome: PreloadSkipped, Reason: "account_unavailable"}
	}
	if _, ok := s.getCached(cacheKey, now); ok {
		return PreloadResult{Outcome: PreloadCached}
	}
	if !s.opts.DisableSharedCache && sharedKey != "" && db.Cache.Available() {
		if raw := string(db.Cache.Get(sharedKey)); raw != "" {
			if cachedLink := s.buildSharedCachedLink(req.SourceType, account, raw, mode, effectiveUA, now); cachedLink.URL != "" {
				return PreloadResult{Outcome: PreloadCached}
			}
		}
	}

	s.mu.Lock()
	if s.preloadInFlight == nil {
		s.preloadInFlight = make(map[string]chan struct{})
	}
	if _, busy := s.preloadInFlight[cacheKey]; busy {
		s.mu.Unlock()
		return PreloadResult{Outcome: PreloadSkipped, Reason: "source_busy"}
	}
	preloadDone := make(chan struct{})
	s.preloadInFlight[cacheKey] = preloadDone
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.preloadInFlight[cacheKey] == preloadDone {
			delete(s.preloadInFlight, cacheKey)
		}
		s.mu.Unlock()
		close(preloadDone)
	}()

	is115 := req.SourceType == models.SourceType115
	sourceKey := SourceKey{AccountID: account.ID, UserID: account.UserId, PickCode: req.FileKey}
	slot := Slot{Mode: mode, UA: effectiveUA}
	finished := false
	manager := s.activeManager()
	if is115 && manager != nil {
		other := manager.Begin(sourceKey, slot, now)
		defer func() {
			if !finished {
				manager.Finish(sourceKey, slot, time.Time{})
			}
		}()
		if other {
			return PreloadResult{Outcome: PreloadSkipped, Reason: "source_busy"}
		}
	}

	preloadAccount := PreloadAccount{Provider: string(account.SourceType), AccountID: account.ID, UserID: account.UserId}
	if !task.BeginSignature(preloadAccount, identity) || ctx.Err() != nil {
		return PreloadResult{Outcome: PreloadSkipped, Reason: "signature_unavailable"}
	}

	startAccountGen, startClearGen := s.snapshotGeneration(account.ID)
	var (
		rawURL string
		err    error
	)
	if is115 {
		if s.opts.Resolve115 != nil {
			rawURL, err = s.opts.Resolve115(v115open.WithPreloadOperation(ctx), account, req.FileKey, effectiveUA)
		} else {
			client := v115open.NewPlaybackClient(account.ID, account.AppId, account.Token, "")
			var res *v115open.DownloadUrlResult
			res, err = client.GetDownloadURLWithError(v115open.WithPreloadOperation(ctx), req.FileKey, effectiveUA, false)
			if res != nil {
				rawURL = res.URL
			}
		}
	} else {
		if s.opts.ResolveBaiduPan != nil {
			rawURL, err = s.opts.ResolveBaiduPan(ctx, account, req.FileKey)
			if err == nil && rawURL != "" && !strings.Contains(rawURL, "access_token=") && account.Token != "" {
				sep := "?"
				if strings.Contains(rawURL, "?") {
					sep = "&"
				}
				rawURL = rawURL + sep + "access_token=" + url.QueryEscape(account.Token)
			}
		} else {
			client := baidupan.NewBaiDuPanClientWithToken(account.Token)
			rawURL, err = client.GetPreloadDownloadURL(ctx, req.FileKey)
		}
	}
	if ctx.Err() != nil || !task.Valid() {
		return skipped
	}
	if err != nil {
		return classifyProviderPreloadError(err)
	}
	if validation.DownloadProxyURL("url", rawURL) != nil {
		return PreloadResult{Outcome: PreloadFailed, Reason: "invalid_link"}
	}
	parsed, parseErr := url.Parse(rawURL)
	if parseErr != nil || parsed.User != nil || parsed.Fragment != "" {
		return PreloadResult{Outcome: PreloadFailed, Reason: "invalid_link"}
	}

	now = s.now()
	deadline := now.Add(baiduCacheTTL(account.TokenExpiriesTime, now))
	if is115 {
		deadline = URLExpiresAt(rawURL, now)
	}
	link := ResolvedLink{
		URL:        rawURL,
		Headers:    map[string]string{"User-Agent": effectiveUA},
		UserAgent:  effectiveUA,
		SourceType: req.SourceType,
		AccountID:  account.ID,
		Mode:       mode,
		NeedsProxy: mode == ModeProxy,
		ExpiresAt:  time.Unix(deadline.Unix(), 0),
	}

	failure := skipped
	if !task.Publish(func() bool {
		failure = PreloadResult{Outcome: PreloadFailed, Reason: "cache_write_failed"}
		now := s.now()
		if deadline.Sub(now) < time.Second {
			failure.Reason = "cache_expired"
			return false
		}
		s.mu.Lock()
		if s.accountGen[account.ID] != startAccountGen || s.clearGen != startClearGen {
			s.mu.Unlock()
			failure = skipped
			return false
		}
		if !s.opts.DisableSharedCache {
			ttl := int(deadline.Unix() - now.Unix())
			if err := db.Cache.Set(sharedKey, []byte(rawURL), ttl); err != nil {
				s.mu.Unlock()
				if errors.Is(err, db.ErrCacheUnavailable) {
					failure.Reason = "cache_unavailable"
				}
				return false
			}
		}
		s.putCachedEntryLocked(cacheKey, sharedKey, account.ID, link, now)
		s.mu.Unlock()
		if is115 && manager != nil {
			manager.Finish(sourceKey, slot, time.Unix(deadline.Unix(), 0))
			finished = true
		}
		return true
	}) {
		return failure
	}
	return PreloadResult{Outcome: PreloadPublished}
}

func classifyProviderPreloadError(err error) PreloadResult {
	result := PreloadResult{Outcome: PreloadFailed, Reason: "provider_failed", StatusSource: "网盘"}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		result.Outcome = PreloadSkipped
		result.Reason = "canceled"
		if errors.Is(err, context.DeadlineExceeded) {
			result.Reason = "timeout"
		}
		return result
	}
	if apiErr, ok := errors.AsType[*v115open.OpenAPIError](err); ok {
		result.HTTPStatus, result.BusinessCode, result.RetryAfter = apiErr.HTTPStatus, apiErr.Code, apiErr.RetryAfter
		switch {
		case v115open.IsRateLimited(err):
			result.Outcome = PreloadRisk
		case apiErr.HTTPStatus == http.StatusUnauthorized || apiErr.HTTPStatus == http.StatusForbidden ||
			apiErr.Code == v115open.ACCESS_TOKEN_AUTH_FAIL || apiErr.Code == v115open.ACCESS_AUTH_INVALID || apiErr.Code == v115open.ACCESS_TOKEN_EXPIRY_CODE:
			result.Outcome = PreloadUnauthorized
		case apiErr.Code == 0 && (apiErr.HTTPStatus == http.StatusBadGateway || apiErr.HTTPStatus == http.StatusServiceUnavailable || apiErr.HTTPStatus == http.StatusGatewayTimeout):
			result.Outcome = PreloadTransient
		}
		return result
	}
	if apiErr, ok := errors.AsType[*baidupan.PreloadDownloadError](err); ok {
		result.HTTPStatus, result.BusinessCode, result.RetryAfter = apiErr.HTTPStatus, apiErr.Code, apiErr.RetryAfter
		switch {
		case apiErr.Risk:
			result.Outcome = PreloadRisk
		case apiErr.Unauthorized:
			result.Outcome = PreloadUnauthorized
		case apiErr.Transient:
			result.Outcome = PreloadTransient
		}
		return result
	}
	if dns, ok := errors.AsType[*net.DNSError](err); ok && dns.IsNotFound {
		return result
	}
	if opErr, ok := errors.AsType[*net.OpError](err); ok {
		result.Outcome = PreloadTransient
		result.Reason = "connection_failed"
		if opErr.Timeout() {
			result.Reason = "timeout_provider"
		}
	}
	return result
}

// InvalidateAccount 清除指定账号的所有缓存直链与 HEAD 校验宽限记录，并阻止在途旧请求回填缓存。
func (s *DirectLinkService) InvalidateAccount(accountID uint) {
	if s == nil || accountID == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accountGen[accountID]++
	keys := s.accountKeys[accountID]
	delete(s.accountKeys, accountID)
	clearShared := !s.opts.DisableSharedCache && db.Cache.Available()
	for key := range keys {
		if entry, ok := s.entries[key]; ok {
			if clearShared && entry.sharedKey != "" {
				db.Cache.Delete(entry.sharedKey)
			}
			delete(s.entries, key)
		}
		delete(s.validity, key)
	}
}

// Clear 清空本服务维护的所有缓存直链与 HEAD 校验宽限记录。
func (s *DirectLinkService) Clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearGen++
	clearShared := !s.opts.DisableSharedCache && db.Cache.Available()
	for _, entry := range s.entries {
		if clearShared && entry.sharedKey != "" {
			db.Cache.Delete(entry.sharedKey)
		}
	}
	clear(s.entries)
	clear(s.accountKeys)
	clear(s.validity)
}

func (s *DirectLinkService) snapshotGeneration(accountID uint) (uint64, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accountGen[accountID], s.clearGen
}

func (s *DirectLinkService) getCached(cacheKey string, now time.Time) (ResolvedLink, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[cacheKey]
	if !ok {
		return ResolvedLink{}, false
	}
	if !entry.expiresAt.After(now) {
		s.deleteEntryLocked(cacheKey, entry.accountID, "")
		return ResolvedLink{}, false
	}
	entry.lastUsedAt = now
	s.entries[cacheKey] = entry
	return cloneResolvedLink(entry.link), true
}

func (s *DirectLinkService) putCachedIfCurrent(
	cacheKey, sharedKey string,
	accountID uint,
	link ResolvedLink,
	expectedAccountGen, expectedClearGen uint64,
) {
	now := s.now()
	if !link.ExpiresAt.After(now) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.accountGen[accountID] != expectedAccountGen || s.clearGen != expectedClearGen {
		return
	}
	s.putCachedEntryLocked(cacheKey, sharedKey, accountID, link, now)
	if !s.opts.DisableSharedCache && sharedKey != "" && db.Cache.Available() {
		ttl := int(link.ExpiresAt.Unix() - now.Unix())
		if ttl > 0 {
			_ = db.Cache.Set(sharedKey, []byte(link.URL), ttl)
		}
	}
}

func (s *DirectLinkService) putCachedMemoryOnlyIfCurrent(
	cacheKey, sharedKey string,
	accountID uint,
	link ResolvedLink,
	expectedAccountGen, expectedClearGen uint64,
) bool {
	now := s.now()
	if !link.ExpiresAt.After(now) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.accountGen[accountID] != expectedAccountGen || s.clearGen != expectedClearGen {
		return false
	}
	s.putCachedEntryLocked(cacheKey, sharedKey, accountID, link, now)
	return true
}

func (s *DirectLinkService) putCachedEntryLocked(
	cacheKey, sharedKey string,
	accountID uint,
	link ResolvedLink,
	now time.Time,
) {
	if existing, exists := s.entries[cacheKey]; exists {
		if existing.sharedKey != "" && existing.sharedKey != sharedKey && !s.opts.DisableSharedCache && db.Cache.Available() {
			db.Cache.Delete(existing.sharedKey)
		}
	} else if len(s.entries) >= s.opts.CacheCapacity {
		for k, entry := range s.entries {
			if !entry.expiresAt.After(now) {
				s.deleteEntryLocked(k, entry.accountID, sharedKey)
			}
		}
		for len(s.entries) >= s.opts.CacheCapacity {
			var oldestKey string
			var oldestAt time.Time
			var oldestAccount uint
			first := true
			for k, entry := range s.entries {
				if first || entry.lastUsedAt.Before(oldestAt) {
					oldestKey = k
					oldestAt = entry.lastUsedAt
					oldestAccount = entry.accountID
					first = false
				}
			}
			if first {
				break
			}
			s.deleteEntryLocked(oldestKey, oldestAccount, sharedKey)
		}
	}
	stored := cloneResolvedLink(link)
	stored.FromCache = false
	s.entries[cacheKey] = cachedDirectLink{
		link:       stored,
		accountID:  accountID,
		sharedKey:  sharedKey,
		expiresAt:  link.ExpiresAt,
		lastUsedAt: now,
	}
	if s.accountKeys[accountID] == nil {
		s.accountKeys[accountID] = make(map[string]struct{})
	}
	s.accountKeys[accountID][cacheKey] = struct{}{}
}

func (s *DirectLinkService) evictKey(cacheKey, sharedKey string, accountID uint) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteEntryLocked(cacheKey, accountID, "")
	delete(s.validity, cacheKey)
	if !s.opts.DisableSharedCache && sharedKey != "" && db.Cache.Available() {
		db.Cache.Delete(sharedKey)
	}
}

func (s *DirectLinkService) deleteEntryLocked(cacheKey string, accountID uint, keepSharedKey string) {
	if entry, ok := s.entries[cacheKey]; ok {
		if !s.opts.DisableSharedCache && entry.sharedKey != "" && entry.sharedKey != keepSharedKey && db.Cache.Available() {
			db.Cache.Delete(entry.sharedKey)
		}
		delete(s.entries, cacheKey)
	}
	if keys := s.accountKeys[accountID]; keys != nil {
		delete(keys, cacheKey)
		if len(keys) == 0 {
			delete(s.accountKeys, accountID)
		}
	}
}

func (s *DirectLinkService) isRecentlyValidated(cacheKey, cachedURL string, now time.Time) bool {
	if cacheKey == "" || cachedURL == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.validity[cacheKey]
	if !ok {
		return false
	}
	if entry.url != cachedURL || !now.Before(entry.expiresAt) {
		delete(s.validity, cacheKey)
		return false
	}
	return true
}

func (s *DirectLinkService) markValidatedIfCurrent(
	cacheKey, cachedURL string,
	accountID uint,
	expectedAccountGen, expectedClearGen uint64,
	now time.Time,
) {
	if cacheKey == "" || cachedURL == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.accountGen[accountID] != expectedAccountGen || s.clearGen != expectedClearGen {
		return
	}
	if len(s.validity) >= defaultValidityGraceCapacity {
		for k, entry := range s.validity {
			if !now.Before(entry.expiresAt) {
				delete(s.validity, k)
			}
		}
		for len(s.validity) >= defaultValidityGraceCapacity {
			var oldestKey string
			var oldestAt time.Time
			first := true
			for k, entry := range s.validity {
				if first || entry.validAt.Before(oldestAt) {
					oldestKey = k
					oldestAt = entry.validAt
					first = false
				}
			}
			if first {
				break
			}
			delete(s.validity, oldestKey)
		}
	}
	s.validity[cacheKey] = validityGraceEntry{
		url:       cachedURL,
		validAt:   now,
		expiresAt: now.Add(s.opts.ValidityGraceWindow),
	}
}

// CheckURLValidity 使用不跟随重定向的 HEAD 请求校验 115 缓存直链是否仍然有效。
func (s *DirectLinkService) CheckURLValidity(ctx context.Context, rawURL, ua string, timeout time.Duration) bool {
	if s.opts.CheckURLValidity != nil {
		return s.opts.CheckURLValidity(ctx, rawURL, ua, timeout)
	}
	timeout = clampURLValidityTimeout(timeout)
	fileName := helpers.URLFileName(rawURL)
	parsedURL, parseErr := url.Parse(strings.TrimSpace(rawURL))
	if parseErr != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") ||
		parsedURL.Host == "" || validation.PortInRange("url", parsedURL) != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("115 缓存直链 HEAD URL 无效：文件=%q，UA=%q", fileName, ua)
		}
		return false
	}
	client := &http.Client{
		Timeout:   timeout,
		Transport: s.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return false
	}
	if ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("检查 115 缓存直链有效性（HEAD）：文件=%q，UA=%q", fileName, ua)
	}
	resp, err := client.Do(req)
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("115 缓存直链 HEAD 请求失败：文件=%q，UA=%q，错误=%v", fileName, ua, helpers.URLRequestErrorForLog(err))
		}
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("115 缓存直链 HEAD 检查结果：文件=%q，UA=%q，状态码=%d", fileName, ua, resp.StatusCode)
	}
	return resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices
}

func (s *DirectLinkService) loadAccount(ctx context.Context, req DirectLinkRequest) (*models.Account, error) {
	if s.opts.AccountLoader != nil {
		return s.opts.AccountLoader(ctx, req)
	}
	if db.Db == nil {
		return nil, ErrDirectLinkAccountNotFound
	}
	if req.AccountID != 0 {
		account, err := models.ReadAccount(ctx, req.AccountID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, fmt.Errorf("%w：%w", ErrDirectLinkAccountNotFound, err)
			}
			return nil, err
		}
		return account, nil
	}
	if strings.TrimSpace(req.UserID) != "" {
		var account models.Account
		if err := db.Db.WithContext(ctx).Where("provider_user_id = ?", req.UserID).First(&account).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, fmt.Errorf("%w：%w", ErrDirectLinkAccountNotFound, err)
			}
			return nil, err
		}
		return &account, nil
	}
	var syncFile models.SyncFile
	var lookupErr error
	switch req.SourceType {
	case models.SourceType115:
		lookupErr = db.Db.WithContext(ctx).Where("source_type = ? AND v115_pick_code = ?", models.SourceType115, req.FileKey).First(&syncFile).Error
	case models.SourceTypeBaiduPan:
		lookupErr = db.Db.WithContext(ctx).Where("source_type = ? AND remote_object_id = ?", models.SourceTypeBaiduPan, req.FileKey).First(&syncFile).Error
	default:
		return nil, fmt.Errorf("%w：缺少账号 ID", ErrDirectLinkInvalidRequest)
	}
	if lookupErr != nil {
		if errors.Is(lookupErr, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w：%w", ErrDirectLinkFileNotFound, lookupErr)
		}
		return nil, lookupErr
	}
	account, err := models.ReadAccount(ctx, syncFile.AccountId)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w：%w", ErrDirectLinkAccountNotFound, err)
		}
		return nil, err
	}
	return account, nil
}

func (s *DirectLinkService) resolve115(ctx context.Context, account *models.Account, pickCode, ua string, bypassRateLimit bool) (string, error) {
	if s.opts.Resolve115 != nil {
		return s.opts.Resolve115(ctx, account, pickCode, ua)
	}
	client := clients.Get115Client(account)
	result, err := client.GetDownloadURLWithError(ctx, pickCode, ua, bypassRateLimit)
	if err != nil {
		return "", err
	}
	if result == nil {
		return "", ErrDirectLinkEmptyResult
	}
	return result.URL, nil
}

func (s *DirectLinkService) copy115(ctx context.Context, account *models.Account, pickCode, ua string) (string, error) {
	if s.opts.Copy115 != nil {
		return s.opts.Copy115(ctx, account, pickCode, ua)
	}
	if db.Db == nil {
		return "", ErrDirectLinkFileNotFound
	}
	var file models.SyncFile
	if err := db.Db.WithContext(ctx).
		Where("account_id = ? AND source_type = ? AND v115_pick_code = ?", account.ID, models.SourceType115, pickCode).
		First(&file).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", fmt.Errorf("%w：%w：%w", ErrDirectLinkLocalFileLookup, ErrDirectLinkFileNotFound, err)
		}
		return "", fmt.Errorf("%w：%w", ErrDirectLinkLocalFileLookup, err)
	}
	client := v115open.NewPlaybackClient(account.ID, account.AppId, account.Token, account.RefreshToken)
	return s.activeManager().CopyURL(ctx,
		SourceKey{AccountID: account.ID, UserID: account.UserId, PickCode: pickCode},
		File{ID: file.FileId, SHA1: file.ContentSHA1, Size: file.FileSize}, ua, client,
	)
}

func (s *DirectLinkService) resolveBaiduPan(ctx context.Context, account *models.Account, fsID string) (string, error) {
	if s.opts.ResolveBaiduPan != nil {
		return s.opts.ResolveBaiduPan(ctx, account, fsID)
	}
	client := clients.GetBaiDuPanClient(account)
	detail, err := client.GetFileDetail(ctx, fsID, 1)
	if err != nil {
		return "", err
	}
	if detail == nil || detail.Dlink == "" {
		return "", ErrDirectLinkEmptyResult
	}
	return detail.Dlink, nil
}

func (s *DirectLinkService) resolveOpenList(ctx context.Context, account *models.Account, remotePath string) (string, error) {
	if s.opts.ResolveOpenList != nil {
		return s.opts.ResolveOpenList(ctx, account, remotePath)
	}
	client := clients.GetOpenListClient(account)
	detail, err := client.FileDetailContext(ctx, remotePath)
	if err != nil {
		return "", err
	}
	if detail == nil || detail.RawURL == "" {
		return "", ErrDirectLinkEmptyResult
	}
	return detail.RawURL, nil
}

func cloneResolvedLink(in ResolvedLink) ResolvedLink {
	out := in
	if in.Headers != nil {
		out.Headers = maps.Clone(in.Headers)
	}
	return out
}
