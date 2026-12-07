package proxyhttp

import (
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultCertCheckInterval 是证书文件状态检查的默认最小节流间隔。
const DefaultCertCheckInterval = 5 * time.Second

type certReloaderOptions struct {
	checkInterval    time.Duration
	checkIntervalSet bool
	onWarn           func(error)
}

// CertReloaderOption 配置 CertReloader 的行为参数。
type CertReloaderOption func(*certReloaderOptions)

// WithCheckInterval 设置证书状态检查的最小节流间隔；传入 0 表示每次握手都检查。
func WithCheckInterval(interval time.Duration) CertReloaderOption {
	return func(o *certReloaderOptions) {
		if interval < 0 {
			return
		}
		o.checkInterval = interval
		o.checkIntervalSet = true
	}
}

// WithWarnHandler 设置证书热重载失败时的告警回调；失败时仍会保留旧证书继续服务。
func WithWarnHandler(fn func(error)) CertReloaderOption {
	return func(o *certReloaderOptions) {
		o.onWarn = fn
	}
}

type certFileMeta struct {
	modTimeNano int64
	size        int64
}

// CertReloader 按需热重载磁盘上的 TLS 证书与私钥对，并在更新异常时保留上一份有效证书。
type CertReloader struct {
	certFile      string
	keyFile       string
	checkInterval time.Duration
	onWarn        func(error)
	startTime     time.Time

	cert          atomic.Pointer[tls.Certificate]
	lastCheckNano atomic.Int64

	mu       sync.Mutex
	certMeta certFileMeta
	keyMeta  certFileMeta
}

// NewCertReloader 立即加载并校验初始 TLS 证书与私钥；文件缺失或无效时立刻返回错误。
func NewCertReloader(certFile, keyFile string, opts ...CertReloaderOption) (*CertReloader, error) {
	cfg := certReloaderOptions{
		checkInterval: DefaultCertCheckInterval,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if !cfg.checkIntervalSet {
		cfg.checkInterval = DefaultCertCheckInterval
	}

	certMeta, err := statCertFileMeta(certFile)
	if err != nil {
		return nil, fmt.Errorf("读取证书文件信息失败: %w", err)
	}
	keyMeta, err := statCertFileMeta(keyFile)
	if err != nil {
		return nil, fmt.Errorf("读取私钥文件信息失败: %w", err)
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}

	reloader := &CertReloader{
		certFile:      certFile,
		keyFile:       keyFile,
		checkInterval: cfg.checkInterval,
		onWarn:        cfg.onWarn,
		startTime:     time.Now(),
		certMeta:      certMeta,
		keyMeta:       keyMeta,
	}
	reloader.cert.Store(&cert)
	reloader.lastCheckNano.Store(0)
	return reloader, nil
}

// GetCertificate 为 TLS 握手提供当前有效证书，并在节流窗口到期后检测磁盘文件变化热切换。
func (r *CertReloader) GetCertificate(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if r == nil {
		return nil, errors.New("TLS 证书重载器未初始化")
	}
	if r.checkInterval > 0 {
		now := time.Since(r.startTime).Nanoseconds()
		last := r.lastCheckNano.Load()
		if now-last < r.checkInterval.Nanoseconds() || !r.lastCheckNano.CompareAndSwap(last, now) {
			return r.loadedCert()
		}
	}
	r.maybeReload()
	return r.loadedCert()
}

// TLSConfig 返回启用最小 TLS 1.2 与动态证书回调的配置；Certificates 保持 nil 以避免无 SNI 客户端绕过 GetCertificate。
func (r *CertReloader) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: r.GetCertificate,
	}
}

func (r *CertReloader) loadedCert() (*tls.Certificate, error) {
	cert := r.cert.Load()
	if cert == nil {
		return nil, errors.New("TLS 证书尚未加载")
	}
	return cert, nil
}

func (r *CertReloader) maybeReload() {
	var warnErr error
	r.mu.Lock()
	certMeta, err := statCertFileMeta(r.certFile)
	if err != nil {
		warnErr = fmt.Errorf("检查 TLS 证书文件状态失败，将继续使用旧证书: %w", err)
	} else {
		keyMeta, err := statCertFileMeta(r.keyFile)
		if err != nil {
			warnErr = fmt.Errorf("检查 TLS 私钥文件状态失败，将继续使用旧证书: %w", err)
		} else if certMeta != r.certMeta || keyMeta != r.keyMeta {
			cert, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
			if err != nil {
				warnErr = fmt.Errorf("热重载 TLS 证书失败，将继续使用旧证书: %w", err)
			} else {
				r.cert.Store(&cert)
				r.certMeta = certMeta
				r.keyMeta = keyMeta
			}
		}
	}
	r.mu.Unlock()

	if warnErr != nil && r.onWarn != nil {
		r.onWarn(warnErr)
	}
}

func statCertFileMeta(path string) (certFileMeta, error) {
	info, err := os.Stat(path)
	if err != nil {
		return certFileMeta{}, err
	}
	return certFileMeta{
		modTimeNano: info.ModTime().UnixNano(),
		size:        info.Size(),
	}, nil
}
