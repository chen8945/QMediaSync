package emby302

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"qmediasync/internal/models"
	"qmediasync/internal/proxy/emby302/config"
	"qmediasync/internal/proxy/emby302/service/emby"
	"qmediasync/internal/proxy/emby302/service/m3u8"
	"qmediasync/internal/proxy/emby302/util/https"
	"qmediasync/internal/proxy/emby302/util/logs"
	"qmediasync/internal/proxy/emby302/web"
	"qmediasync/internal/proxy/emby302/web/cache"
	proxyhttp "qmediasync/internal/proxy/http"
	"qmediasync/internal/proxy/playback"

	"github.com/gin-gonic/gin"
)

// Configuration 描述 Emby 302 单次热应用所需的完整运行配置。
type Configuration struct {
	Enabled      bool
	URL, APIKey  string
	ProxyOptions models.EmbyProxyOptions
	CustomAssets []models.CustomAssetItem
}

// Normalize 规范化连接地址、代理运行参数，并复制自定义资源切片避免调用方并发修改。
func (c Configuration) Normalize() Configuration {
	c.URL = strings.TrimRight(strings.TrimSpace(c.URL), "/")
	c.APIKey = strings.TrimSpace(c.APIKey)
	c.Enabled = c.Enabled && c.URL != "" && c.APIKey != ""
	c.ProxyOptions = models.NormalizeEmbyProxyOptions(c.ProxyOptions)
	if len(c.CustomAssets) == 0 {
		c.CustomAssets = nil
	} else {
		cloned := make([]models.CustomAssetItem, len(c.CustomAssets))
		for i, item := range c.CustomAssets {
			item.Name = strings.TrimSpace(item.Name)
			item.Kind = strings.TrimSpace(item.Kind)
			item.AssetType = strings.TrimSpace(item.AssetType)
			if item.Kind == models.CustomAssetKindURL {
				item.Content = strings.TrimSpace(item.Content)
			}
			cloned[i] = item
		}
		c.CustomAssets = cloned
	}
	return c
}

// Equal 比较两份配置在运行语义上是否一致；显式逐项对比切片字段。
func (c Configuration) Equal(other Configuration) bool {
	return c.Enabled == other.Enabled &&
		c.URL == other.URL &&
		c.APIKey == other.APIKey &&
		c.ProxyOptions == other.ProxyOptions &&
		slices.Equal(c.CustomAssets, other.CustomAssets)
}

// Options 注入启动只读监听配置和应用拥有的边界。
type Options struct {
	Listen                    func(string, string) (net.Listener, error)
	HTTPAddress, HTTPSAddress string
	CertificateFile, KeyFile  string
	ClientOptions             https.ClientOptions
	Guard                     func(string, string, http.RoundTripper) gin.HandlerFunc
	RuntimeAcquire            func() (func(), bool)
	Preload                   emby.PreloadOptions
	DirectLink                *playback.DirectLinkService
	TrustedInternalOrigin     func(*url.URL) ([]string, bool)
}

type clientHolder struct {
	insecure  bool
	client    *http.Client
	playlists *m3u8.Store
	refs      int
}

func newClientHolder(insecure bool) *clientHolder {
	client := https.NewClient(https.ClientOptions{InsecureSkipVerify: insecure})
	return &clientHolder{
		insecure:  insecure,
		client:    client,
		playlists: m3u8.NewStore(client),
	}
}

func (h *clientHolder) shutdown(ctx context.Context) error {
	if h == nil {
		return nil
	}
	err := h.playlists.Stop(ctx)
	h.client.CloseIdleConnections()
	return err
}

type sessionEntry struct {
	config             Configuration
	holder             *clientHolder
	session            *emby.Session
	router             http.Handler
	refs               int
	retiring, cleaning bool
}

type listener struct {
	address string
	server  *http.Server
	socket  net.Listener
}

// Service 持有稳定监听器；网页配置或代理参数改变时热发布完整新会话。
type Service struct {
	options             Options
	certReloaderOptions []proxyhttp.CertReloaderOption
	mu                  sync.Mutex
	current             *sessionEntry
	entries             map[*sessionEntry]struct{}
	listeners           map[string]*listener
	closing             bool
	preparing           int
	serving             int
	revision            uint64
	done                chan struct{}
	drained             bool
	ctx                 context.Context
	cancel              context.CancelFunc
	connections         proxyhttp.Connections
	client              atomic.Pointer[http.Client]
	activeHolder        *clientHolder
	holders             map[*clientHolder]struct{}
	responses           *cache.Store
}

func NewService(options Options) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	holder := newClientHolder(options.ClientOptions.InsecureSkipVerify)
	holder.refs = 1 // 由 Service.activeHolder 持有引用
	defaultExpiry := 24 * time.Hour
	if config.C != nil && config.C.Cache != nil && config.C.Cache.ExpiredDuration() > 0 {
		defaultExpiry = config.C.Cache.ExpiredDuration()
	}
	s := &Service{
		options:      options,
		entries:      make(map[*sessionEntry]struct{}),
		listeners:    make(map[string]*listener),
		holders:      map[*clientHolder]struct{}{holder: {}},
		activeHolder: holder,
		done:         make(chan struct{}),
		ctx:          ctx,
		cancel:       cancel,
		responses:    cache.NewStore(defaultExpiry),
	}
	s.client.Store(holder.client)
	return s
}

func (s *Service) Transport() http.RoundTripper {
	if client := s.client.Load(); client != nil {
		return client.Transport
	}
	return nil
}

// Apply 在调用方有序提交后完成本地发布，不等待旧流也不探测上游。
func (s *Service) Apply(ctx context.Context, wanted Configuration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	wanted = wanted.Normalize()
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return errors.New("Emby 302 已停止")
	}
	s.preparing++
	s.revision++
	revision := s.revision
	missing := make([]string, 0, 2)
	for _, addr := range []string{s.options.HTTPAddress, s.options.HTTPSAddress} {
		if addr != "" && s.listeners[addr] == nil {
			missing = append(missing, addr)
		}
	}
	same := s.current != nil && s.current.config.Equal(wanted) && len(missing) == 0
	baseHolder := s.activeHolder
	needNewHolder := baseHolder == nil || baseHolder.insecure != wanted.ProxyOptions.InsecureSkipVerify
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.preparing--; s.finishLocked(); s.mu.Unlock() }()
	if same {
		return nil
	}
	var prepared []*listener
	if wanted.Enabled {
		for _, address := range missing {
			bound, err := s.bind(address)
			if err != nil {
				for _, v := range prepared {
					_ = v.socket.Close()
				}
				return err
			}
			prepared = append(prepared, bound)
		}
	}
	var nextHolder *clientHolder
	if needNewHolder {
		nextHolder = newClientHolder(wanted.ProxyOptions.InsecureSkipVerify)
	}
	useHolder := baseHolder
	if nextHolder != nil {
		useHolder = nextHolder
	}
	var next *sessionEntry
	if wanted.Enabled {
		next = &sessionEntry{config: wanted, holder: useHolder}
		preload := s.options.Preload
		preload.Instance = "emby302:" + rand.Text()
		proxyOptions := wanted.ProxyOptions
		next.session = emby.NewSession(emby.SessionOptions{
			Origin:                wanted.URL,
			Client:                useHolder.client,
			Assets:                emby.NewCustomAssetsStore(s.ctx, wanted.CustomAssets),
			Cache:                 s.responses.NewScope(),
			ProxyOptions:          &proxyOptions,
			Preload:               preload,
			DirectLink:            s.options.DirectLink,
			TrustedInternalOrigin: s.options.TrustedInternalOrigin,
			RunAuxiliary:          func(work func(context.Context)) bool { return s.runAuxiliary(next, work) },
		})
		var guard gin.HandlerFunc
		if s.options.Guard != nil {
			guard = s.options.Guard(wanted.URL, wanted.APIKey, useHolder.client.Transport)
		}
		next.router = web.NewRouter(next.session, guard, useHolder.playlists, wanted.ProxyOptions.CacheEnable)
	}
	var retiredHolder *clientHolder
	s.mu.Lock()
	if s.closing || s.revision != revision {
		s.mu.Unlock()
		for _, v := range prepared {
			_ = v.socket.Close()
		}
		if next != nil {
			next.session.Close()
		}
		if nextHolder != nil {
			stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = nextHolder.shutdown(stopCtx)
			cancel()
		}
		return errors.New("Emby 302 应用已被后续状态替代")
	}
	if expiry, err := config.ParseCacheDuration(wanted.ProxyOptions.CacheExpired); err == nil && expiry > 0 {
		s.responses.SetDefaultExpiry(expiry)
	}
	if nextHolder != nil {
		nextHolder.refs = 1 // 由 Service.activeHolder 持有引用
		s.holders[nextHolder] = struct{}{}
		prevHolder := s.activeHolder
		s.activeHolder = nextHolder
		s.client.Store(nextHolder.client)
		if prevHolder != nil {
			prevHolder.refs--
			if prevHolder.refs == 0 {
				delete(s.holders, prevHolder)
				retiredHolder = prevHolder
			}
		}
	}
	old := s.current
	s.current = next
	if next != nil {
		next.holder.refs++
		s.entries[next] = struct{}{}
	}
	if old != nil {
		old.retiring = true
		old.session.Deactivate()
	}
	for _, v := range prepared {
		s.listeners[v.address] = v
		s.serving++
	}
	s.mu.Unlock()
	for _, v := range prepared {
		go s.serve(v)
	}
	if retiredHolder != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = retiredHolder.shutdown(stopCtx)
		cancel()
	}
	if old != nil {
		old.session.Retire()
		s.cleanup(old)
	}
	return nil
}

func (s *Service) bind(address string) (*listener, error) {
	server := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second,
		BaseContext: func(net.Listener) context.Context { return s.ctx }}
	var tlsConfig *tls.Config
	if address == s.options.HTTPSAddress {
		reloaderOpts := append([]proxyhttp.CertReloaderOption{
			proxyhttp.WithWarnHandler(func(err error) {
				logs.Warn("Emby 302 TLS 证书热重载失败: %v", err)
			}),
		}, s.certReloaderOptions...)
		reloader, err := proxyhttp.NewCertReloader(s.options.CertificateFile, s.options.KeyFile, reloaderOpts...)
		if err != nil {
			return nil, errors.New("Emby 302 证书或私钥无法读取，请检查后再次保存")
		}
		tlsConfig = reloader.TLSConfig()
	}
	listen := s.options.Listen
	if listen == nil {
		listen = net.Listen
	}
	socket, err := listen("tcp", address)
	if err != nil {
		return nil, errors.New("Emby 302 端口无法监听，请检查端口占用后再次保存")
	}
	socket = s.connections.Wrap(socket)
	if tlsConfig != nil {
		server.TLSConfig = tlsConfig
		server.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){}
		socket = tls.NewListener(socket, server.TLSConfig)
	}
	return &listener{address: address, server: server, socket: socket}, nil
}

func (s *Service) serve(l *listener) {
	defer func() { s.mu.Lock(); s.serving--; s.finishLocked(); s.mu.Unlock() }()
	err := l.server.Serve(l.socket)
	s.mu.Lock()
	if s.listeners[l.address] == l {
		delete(s.listeners, l.address)
	}
	closing := s.closing
	s.finishLocked()
	s.mu.Unlock()
	_ = l.socket.Close()
	if !closing && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
		logs.Error("Emby 302 监听异常，请重新保存设置恢复监听")
	}
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	entry := s.current
	if s.closing || entry == nil {
		s.mu.Unlock()
		http.Error(w, "Emby 服务未启用或配置暂不可用", http.StatusServiceUnavailable)
		return
	}
	entry.refs++
	s.mu.Unlock()
	defer s.release(entry)
	ctx := r.Context()
	if s.options.RuntimeAcquire != nil {
		release, ok := s.options.RuntimeAcquire()
		if !ok {
			http.Error(w, "数据库恢复维护中，请重启应用后再试", http.StatusServiceUnavailable)
			return
		}
		release = sync.OnceFunc(release)
		defer release()
		ctx = emby.WithRuntimeRequestRelease(ctx, release)
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	defer cancel()
	entry.router.ServeHTTP(w, r.Clone(ctx))
}

func (s *Service) runAuxiliary(entry *sessionEntry, work func(context.Context)) bool {
	var releaseRuntime func()
	if s.options.RuntimeAcquire != nil {
		var admitted bool
		releaseRuntime, admitted = s.options.RuntimeAcquire()
		if !admitted {
			return false
		}
	}
	s.mu.Lock()
	if s.closing || entry.refs == 0 {
		s.mu.Unlock()
		if releaseRuntime != nil {
			releaseRuntime()
		}
		return false
	}
	entry.refs++
	s.mu.Unlock()
	go func() {
		defer s.release(entry)
		if releaseRuntime != nil {
			defer releaseRuntime()
		}
		ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
		defer cancel()
		work(ctx)
	}()
	return true
}

func (s *Service) release(entry *sessionEntry) {
	s.mu.Lock()
	entry.refs--
	s.mu.Unlock()
	s.cleanup(entry)
}

func (s *Service) cleanup(entry *sessionEntry) {
	s.mu.Lock()
	if !entry.retiring || entry.refs != 0 || entry.cleaning {
		s.mu.Unlock()
		return
	}
	entry.cleaning = true
	s.mu.Unlock()
	entry.session.Close()
	var retiredHolder *clientHolder
	s.mu.Lock()
	if entry.holder != nil {
		entry.holder.refs--
		if entry.holder.refs == 0 && !s.closing {
			delete(s.holders, entry.holder)
			retiredHolder = entry.holder
		}
	}
	if retiredHolder == nil {
		delete(s.entries, entry)
		s.finishLocked()
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = retiredHolder.shutdown(stopCtx)
	cancel()

	s.mu.Lock()
	delete(s.entries, entry)
	s.finishLocked()
	s.mu.Unlock()
}

func (s *Service) finishLocked() {
	if s.closing && !s.drained && s.preparing == 0 && s.serving == 0 && len(s.entries) == 0 && len(s.listeners) == 0 {
		s.drained = true
		close(s.done)
	}
}

// Stop 永久撤销准入并等候真正请求、辅助工作与模块后台退出。
func (s *Service) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.closing = true
	s.current = nil
	if s.activeHolder != nil {
		s.activeHolder.refs--
		s.activeHolder = nil
	}
	entries := make([]*sessionEntry, 0, len(s.entries))
	for entry := range s.entries {
		entry.retiring = true
		entry.session.Deactivate()
		entries = append(entries, entry)
	}
	listeners := make([]*listener, 0, len(s.listeners))
	for _, v := range s.listeners {
		listeners = append(listeners, v)
	}
	holders := make([]*clientHolder, 0, len(s.holders))
	for h := range s.holders {
		holders = append(holders, h)
	}
	s.finishLocked()
	s.mu.Unlock()
	s.cancel()
	for _, entry := range entries {
		entry.session.Retire()
		s.cleanup(entry)
	}
	for _, v := range listeners {
		_ = v.socket.Close()
		_ = v.server.Close()
	}
	s.connections.Close()
	var errs []error
	if err := s.responses.Stop(ctx); err != nil {
		errs = append(errs, err)
	}
	for _, h := range holders {
		if err := h.playlists.Stop(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	select {
	case <-s.done:
	case <-ctx.Done():
		errs = append(errs, ctx.Err())
		return errors.Join(errs...)
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for _, h := range holders {
		h.client.CloseIdleConnections()
	}
	return nil
}
