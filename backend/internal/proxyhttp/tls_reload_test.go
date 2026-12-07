package proxyhttp

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func generateTestCertPEM(t *testing.T, commonName string, serial int64) ([]byte, []byte, *x509.Certificate) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成测试私钥失败: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("生成测试证书失败: %v", err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("解析测试证书失败: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("编码测试私钥失败: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM, parsed
}

func writeCertPair(t *testing.T, certFile, keyFile string, certPEM, keyPEM []byte, modTime time.Time) {
	t.Helper()
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatalf("写入证书文件失败: %v", err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatalf("写入私钥文件失败: %v", err)
	}
	if !modTime.IsZero() {
		if err := os.Chtimes(certFile, modTime, modTime); err != nil {
			t.Fatalf("设置证书修改时间失败: %v", err)
		}
		if err := os.Chtimes(keyFile, modTime, modTime); err != nil {
			t.Fatalf("设置私钥修改时间失败: %v", err)
		}
	}
}

func dialNoSNI(t *testing.T, addr string) *x509.Certificate {
	t.Helper()
	// 显式 ServerName: "" 连接裸 IP 127.0.0.1，模拟无 SNI 的局域网客户端。
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", addr, &tls.Config{
		InsecureSkipVerify: true,
		ServerName:         "",
	})
	if err != nil {
		t.Fatalf("无 SNI TLS 握手失败: %v", err)
	}
	defer conn.Close()
	state := conn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		t.Fatal("服务端未返回证书")
	}
	return state.PeerCertificates[0]
}

func startRawTLSServer(t *testing.T, tlsCfg *tls.Config) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			rawConn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				tlsConn := tls.Server(rawConn, tlsCfg)
				defer tlsConn.Close()
				_ = tlsConn.SetDeadline(time.Now().Add(3 * time.Second))
				_ = tlsConn.Handshake()
			})
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
	return ln.Addr().String()
}

func TestNewCertReloaderInitialLoadErrors(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")

	if _, err := NewCertReloader(certFile, keyFile); err == nil {
		t.Fatal("缺失证书文件时应立即返回错误")
	}

	if err := os.WriteFile(certFile, []byte("corrupted pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, []byte("corrupted key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCertReloader(certFile, keyFile); err == nil {
		t.Fatal("损坏证书文件时应立即返回错误")
	}
}

func TestCertReloaderLiveSwapWithoutSNIAndCorruptFallback(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")

	baseTime := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	cert1PEM, key1PEM, _ := generateTestCertPEM(t, "qms-cert-v1", 101)
	writeCertPair(t, certFile, keyFile, cert1PEM, key1PEM, baseTime)

	var warnCount atomic.Int32
	reloader, err := NewCertReloader(
		certFile,
		keyFile,
		WithCheckInterval(15*time.Millisecond),
		WithWarnHandler(func(error) {
			warnCount.Add(1)
		}),
	)
	if err != nil {
		t.Fatalf("NewCertReloader 失败: %v", err)
	}

	tlsCfg := reloader.TLSConfig()
	if len(tlsCfg.Certificates) != 0 {
		t.Fatalf("TLSConfig.Certificates 必须为空以防无 SNI 客户端绕过 GetCertificate，实际长度=%d", len(tlsCfg.Certificates))
	}
	if tlsCfg.MinVersion != tls.VersionTLS12 {
		t.Fatalf("MinVersion = %d, want TLS 1.2", tlsCfg.MinVersion)
	}

	addr := startRawTLSServer(t, tlsCfg)

	// 1. 首次无 SNI 握手拿到 v1 证书。
	got := dialNoSNI(t, addr)
	if got.Subject.CommonName != "qms-cert-v1" || got.SerialNumber.Int64() != 101 {
		t.Fatalf("初始证书不匹配: CN=%q serial=%d", got.Subject.CommonName, got.SerialNumber.Int64())
	}

	// 2. 模拟续签中途写坏 / 半写证书：必须保持 v1 有效证书并触发告警回调。
	if err := os.WriteFile(certFile, cert1PEM[:len(cert1PEM)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	corruptTime := baseTime.Add(time.Minute)
	if err := os.Chtimes(certFile, corruptTime, corruptTime); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)

	got = dialNoSNI(t, addr)
	if got.Subject.CommonName != "qms-cert-v1" || got.SerialNumber.Int64() != 101 {
		t.Fatalf("损坏 PEM 后应保留旧有效证书: CN=%q serial=%d", got.Subject.CommonName, got.SerialNumber.Int64())
	}
	if warnCount.Load() == 0 {
		t.Fatal("损坏 PEM 未触发告警回调")
	}

	// 3. 续签写入完整 v2 证书与私钥：节流窗口到期后无 SNI 连接直接拿到 v2 证书。
	cert2PEM, key2PEM, _ := generateTestCertPEM(t, "qms-cert-v2-renewed", 202)
	writeCertPair(t, certFile, keyFile, cert2PEM, key2PEM, baseTime.Add(2*time.Minute))
	time.Sleep(30 * time.Millisecond)

	got = dialNoSNI(t, addr)
	if got.Subject.CommonName != "qms-cert-v2-renewed" || got.SerialNumber.Int64() != 202 {
		t.Fatalf("续签后未切换至新证书: CN=%q serial=%d", got.Subject.CommonName, got.SerialNumber.Int64())
	}
}

func TestCertReloaderConcurrentHandshakesRace(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")

	baseTime := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	cert1PEM, key1PEM, _ := generateTestCertPEM(t, "concurrent-v1", 1)
	cert2PEM, key2PEM, _ := generateTestCertPEM(t, "concurrent-v2", 2)
	writeCertPair(t, certFile, keyFile, cert1PEM, key1PEM, baseTime)

	reloader, err := NewCertReloader(
		certFile,
		keyFile,
		WithCheckInterval(5*time.Millisecond),
		WithWarnHandler(func(error) {}),
	)
	if err != nil {
		t.Fatalf("NewCertReloader 失败: %v", err)
	}
	addr := startRawTLSServer(t, reloader.TLSConfig())

	var wg sync.WaitGroup
	// 并发写入续签与半写状态，同时多协程持续握手。
	wg.Go(func() {
		for i := range 6 {
			mt := baseTime.Add(time.Duration(i+1) * time.Minute)
			switch i % 3 {
			case 0:
				_ = os.WriteFile(certFile, []byte("half-written"), 0o600)
				_ = os.Chtimes(certFile, mt, mt)
			case 1:
				writeCertPair(t, certFile, keyFile, cert2PEM, key2PEM, mt)
			case 2:
				writeCertPair(t, certFile, keyFile, cert1PEM, key1PEM, mt)
			}
			time.Sleep(10 * time.Millisecond)
		}
		writeCertPair(t, certFile, keyFile, cert2PEM, key2PEM, baseTime.Add(10*time.Minute))
	})

	for range 8 {
		wg.Go(func() {
			for range 10 {
				cert := dialNoSNI(t, addr)
				if cert.Subject.CommonName != "concurrent-v1" && cert.Subject.CommonName != "concurrent-v2" {
					t.Errorf("收到未知证书: %q", cert.Subject.CommonName)
				}
			}
		})
	}
	wg.Wait()

	time.Sleep(20 * time.Millisecond)
	finalCert := dialNoSNI(t, addr)
	if finalCert.Subject.CommonName != "concurrent-v2" {
		t.Fatalf("最终证书应切换为 concurrent-v2，实际=%q", finalCert.Subject.CommonName)
	}
}

func TestCertReloaderUsesMonotonicClockForThrottle(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")

	baseTime := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	cert1PEM, key1PEM, _ := generateTestCertPEM(t, "mono-v1", 1)
	cert2PEM, key2PEM, _ := generateTestCertPEM(t, "mono-v2", 2)
	writeCertPair(t, certFile, keyFile, cert1PEM, key1PEM, baseTime)

	reloader, err := NewCertReloader(certFile, keyFile, WithCheckInterval(40*time.Millisecond))
	if err != nil {
		t.Fatalf("NewCertReloader 失败: %v", err)
	}
	if reloader.startTime.IsZero() {
		t.Fatal("startTime 必须锚定初始单调时间")
	}
	if got := reloader.lastCheckNano.Load(); got != 0 {
		t.Fatalf("初始 lastCheckNano 应为相对单调偏移 0，实际=%d", got)
	}

	// 立即更新磁盘证书，在节流窗口内应继续返回旧证书且不更新 lastCheckNano。
	writeCertPair(t, certFile, keyFile, cert2PEM, key2PEM, baseTime.Add(time.Minute))
	cert, err := reloader.GetCertificate(nil)
	if err != nil {
		t.Fatalf("GetCertificate 失败: %v", err)
	}
	parsed, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Subject.CommonName != "mono-v1" {
		t.Fatalf("节流窗口内不应触发重载: got CN=%q", parsed.Subject.CommonName)
	}

	// 等待单调时间超过 checkInterval 后触发重载，lastCheckNano 保持为相对偏移而非 Unix 纪元时间戳。
	time.Sleep(50 * time.Millisecond)
	cert, err = reloader.GetCertificate(nil)
	if err != nil {
		t.Fatalf("节流窗口后 GetCertificate 失败: %v", err)
	}
	parsed, err = x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Subject.CommonName != "mono-v2" {
		t.Fatalf("节流窗口后应切换为 mono-v2: got CN=%q", parsed.Subject.CommonName)
	}
	if last := reloader.lastCheckNano.Load(); last <= 0 || last > int64(time.Minute) {
		t.Fatalf("lastCheckNano 应记录相对 startTime 的单调纳秒数，实际=%d", last)
	}
}
