package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/emby302"
	"qmediasync/internal/proxy/emby302/constant"
	embyservice "qmediasync/internal/proxy/emby302/service/emby"
	embyhttps "qmediasync/internal/proxy/emby302/util/https"
	embyweb "qmediasync/internal/proxy/emby302/web"
	embycache "qmediasync/internal/proxy/emby302/web/cache"
	proxyhttp "qmediasync/internal/proxy/http"
	"qmediasync/internal/updater/github"
	"qmediasync/internal/web/controllers"
)

func generateStage3ATestCertPEM(t *testing.T, commonName string, serial int64) ([]byte, []byte) {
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
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("编码测试私钥失败: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM
}

func writeStage3ACertPair(t *testing.T, certFile, keyFile string, certPEM, keyPEM []byte, modTime time.Time) {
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

func TestMainHTTPSServerCertReloaderLiveSwapWithoutSNIAndCorruptFallback(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")

	baseTime := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	cert1PEM, key1PEM := generateStage3ATestCertPEM(t, "qms-main-v1", 1001)
	writeStage3ACertPair(t, certFile, keyFile, cert1PEM, key1PEM, baseTime)

	var warnCount atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "pong")
	})
	srv, err := newMainHTTPSServer(
		"127.0.0.1:0",
		handler,
		certFile,
		keyFile,
		proxyhttp.WithCheckInterval(15*time.Millisecond),
		proxyhttp.WithWarnHandler(func(error) {
			warnCount.Add(1)
		}),
	)
	if err != nil {
		t.Fatalf("newMainHTTPSServer 失败: %v", err)
	}
	if srv.TLSConfig == nil || len(srv.TLSConfig.Certificates) != 0 || srv.TLSConfig.GetCertificate == nil || srv.TLSConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("主站 HTTPS TLSConfig 不符合热重载要求: %+v", srv.TLSConfig)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	serveDone := make(chan error, 1)
	go func() {
		// 显式传空路径，与 StartHttpsServer 保持一致，避免标准库填充静态 Certificates 绕过无 SNI 热重载。
		serveDone <- srv.ServeTLS(ln, "", "")
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		<-serveDone
	})

	fetchPeerCert := func(t *testing.T) *x509.Certificate {
		t.Helper()
		transport := &http.Transport{
			DisableKeepAlives: true,
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true,
				ServerName:         "",
			},
		}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
		resp, err := client.Get("https://" + ln.Addr().String() + "/ping")
		if err != nil {
			t.Fatalf("无 SNI HTTPS 请求失败: %v", err)
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil || resp.StatusCode != http.StatusOK || string(body) != "pong" {
			t.Fatalf("HTTPS 响应异常: status=%d body=%q err=%v", resp.StatusCode, body, readErr)
		}
		if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
			t.Fatal("HTTPS 响应缺少对端证书")
		}
		return resp.TLS.PeerCertificates[0]
	}

	peer1 := fetchPeerCert(t)
	if peer1.Subject.CommonName != "qms-main-v1" || peer1.SerialNumber.Int64() != 1001 {
		t.Fatalf("首次握手证书不匹配: CN=%q serial=%d", peer1.Subject.CommonName, peer1.SerialNumber.Int64())
	}

	// 热替换为第二份证书（推进 mtime 并跨过检查间隔）。
	cert2PEM, key2PEM := generateStage3ATestCertPEM(t, "qms-main-v2", 2002)
	writeStage3ACertPair(t, certFile, keyFile, cert2PEM, key2PEM, baseTime.Add(2*time.Second))
	time.Sleep(30 * time.Millisecond)

	peer2 := fetchPeerCert(t)
	if peer2.Subject.CommonName != "qms-main-v2" || peer2.SerialNumber.Int64() != 2002 {
		t.Fatalf("无 SNI 证书热重载未生效: CN=%q serial=%d", peer2.Subject.CommonName, peer2.SerialNumber.Int64())
	}

	// 写入损坏证书文件：应保持提供 v2 有效证书且触发告警，不中断服务。
	writeStage3ACertPair(t, certFile, keyFile, []byte("not-a-valid-pem"), []byte("not-a-valid-key"), baseTime.Add(4*time.Second))
	time.Sleep(30 * time.Millisecond)

	peer3 := fetchPeerCert(t)
	if peer3.Subject.CommonName != "qms-main-v2" || peer3.SerialNumber.Int64() != 2002 {
		t.Fatalf("损坏证书覆盖后应保留旧有效证书: CN=%q serial=%d", peer3.Subject.CommonName, peer3.SerialNumber.Int64())
	}
	if warnCount.Load() < 1 {
		t.Fatal("损坏证书热重载失败后未触发告警回调")
	}
}

func TestRouterPermissionTieringUpdateChannelAndRemovedRateLimit(t *testing.T) {
	oldDB := db.Db
	oldSettings := configsettings.SettingsGlobal
	oldLogger := helpers.AppLogger
	oldConfig := helpers.GlobalConfig
	t.Cleanup(func() {
		db.Db = oldDB
		configsettings.SettingsGlobal = oldSettings
		helpers.AppLogger = oldLogger
		helpers.GlobalConfig = oldConfig
		configruntime.Reset()
		github.InitManagerWithMirror("", "")
	})

	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.GlobalConfig = helpers.Config{JwtSecret: "stage3a-router-tiering-secret"}
	configruntime.Reset()
	github.InitManagerWithMirror("", "")

	database := db.InitSqlite3(filepath.Join(t.TempDir(), "router-tiering.db"))
	sqlDB, err := database.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	db.Db = database

	if err := database.AutoMigrate(
		&models.User{},
		&models.UserSession{},
		&models.ApiKey{},
		&models.Account{},
		&models.Settings{},
		&models.MediaServerConfig{},
		&models.FnosProxyConfig{},
		&models.NotificationChannel{},
		&models.SyncPath{},
		&models.BackupRecord{},
		&models.BackupConfig{},
	); err != nil {
		t.Fatal(err)
	}

	configsettings.SettingsGlobal = &models.Settings{
		SettingStrm: models.SettingStrm{Cron: "0 * * * *", StrmBaseUrl: "http://qms.local:12333"},
	}
	if err := database.Create(configsettings.SettingsGlobal).Error; err != nil {
		t.Fatal(err)
	}
	configsettings.PublishSettingsSnapshot(*configsettings.SettingsGlobal)

	passwordHash, err := bcrypt.GenerateFromPassword([]byte("AdminPass123!"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	user := &models.User{Username: "admin", Password: string(passwordHash)}
	if err := database.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	session, csrfToken, err := models.CreateUserSession(models.CreateUserSessionInput{
		UserID:    user.ID,
		Username:  user.Username,
		UserAgent: "stage3a-test",
		IPAddress: "127.0.0.1",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	jwtToken, err := controllers.SignSessionJWT(controllers.SessionClaimsInput{
		UserID:    user.ID,
		Username:  user.Username,
		SessionID: session.SessionID,
		TokenID:   session.TokenID,
		ExpiresAt: session.ExpiresAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, rawAPIKey, err := models.CreateAPIKey(user.ID, "stage3a-automation")
	if err != nil {
		t.Fatal(err)
	}

	router := testMainRouter(t)
	testApp := &App{}
	testApp.startFnosProxy(router)
	t.Cleanup(func() {
		if testApp.fnosProxy != nil {
			_ = testApp.fnosProxy.Stop(context.Background())
		}
	})

	doAPIKey := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", rawAPIKey)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	doSession := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Host = "localhost:12333"
		req.Header.Set("Origin", "http://localhost:12333")
		req.Header.Set("X-CSRF-Token", csrfToken)
		req.AddCookie(&http.Cookie{Name: "auth_token", Value: jwtToken})
		req.AddCookie(&http.Cookie{Name: "csrf_token", Value: csrfToken})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. 已下线的 POST /api/115/queue/rate-limit 必须返回 404 RESOURCE_NOT_FOUND。
	t.Run("removed POST /api/115/queue/rate-limit returns 404", func(t *testing.T) {
		rec := doAPIKey(http.MethodPost, "/api/115/queue/rate-limit")
		body := readHTTPResponse[any](t, rec)
		if rec.Code != http.StatusNotFound || body.ErrorCode != "RESOURCE_NOT_FOUND" {
			t.Fatalf("已移除接口应返回 404 RESOURCE_NOT_FOUND: %d %s", rec.Code, rec.Body)
		}
	})

	// 2. 全部会话专属高危路由（含高敏凭据读取与通知渠道管理）拒绝 API Key，返回 403 FORBIDDEN。
	sessionOnlyRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/logout"},
		{http.MethodPost, "/api/user/change"},
		{http.MethodGet, "/api/user/two-factor/status"},
		{http.MethodPost, "/api/user/two-factor/setup"},
		{http.MethodPost, "/api/user/two-factor/enable"},
		{http.MethodPost, "/api/user/two-factor/disable"},
		{http.MethodGet, "/api/user/sessions"},
		{http.MethodDelete, "/api/user/sessions/nonexistent"},
		{http.MethodPost, "/api/user/sessions/revoke-others"},
		{http.MethodGet, "/api/api-keys"},
		{http.MethodPost, "/api/api-keys"},
		{http.MethodPut, "/api/api-keys/1/status"},
		{http.MethodDelete, "/api/api-keys/1"},
		{http.MethodGet, "/api/setting/access-security"},
		{http.MethodPost, "/api/setting/access-security"},
		{http.MethodGet, "/api/setting/emby-config"},
		{http.MethodPost, "/api/setting/emby-config"},
		{http.MethodGet, "/api/setting/jellyfin-config"},
		{http.MethodPost, "/api/setting/jellyfin-config"},
		{http.MethodPost, "/api/setting/fnos-proxy"},
		{http.MethodGet, "/api/setting/network"},
		{http.MethodPost, "/api/setting/network"},
		{http.MethodPost, "/api/setting/network/test"},
		{http.MethodPost, "/api/setting/log"},
		{http.MethodPost, "/api/auth/115-qrcode-open"},
		{http.MethodPost, "/api/auth/115-qrcode-status"},
		{http.MethodGet, "/api/115/oauth-url"},
		{http.MethodPost, "/api/115/oauth-confirm"},
		{http.MethodGet, "/api/115/oauth-status"},
		{http.MethodGet, "/api/baidupan/oauth-url"},
		{http.MethodPost, "/api/baidupan/oauth-confirm"},
		{http.MethodPost, "/api/account/add"},
		{http.MethodPost, "/api/account/authorization/prepare"},
		{http.MethodPost, "/api/account/authorization/cancel"},
		{http.MethodPost, "/api/account/update"},
		{http.MethodPost, "/api/account/delete"},
		{http.MethodPost, "/api/account/openlist"},
		{http.MethodPost, "/api/setting/notification/channels/telegram"},
		{http.MethodGet, "/api/setting/notification/channels/telegram/1"},
		{http.MethodPut, "/api/setting/notification/channels/telegram"},
		{http.MethodPost, "/api/setting/notification/channels/meow"},
		{http.MethodGet, "/api/setting/notification/channels/meow/1"},
		{http.MethodPut, "/api/setting/notification/channels/meow"},
		{http.MethodPost, "/api/setting/notification/channels/bark"},
		{http.MethodGet, "/api/setting/notification/channels/bark/1"},
		{http.MethodPut, "/api/setting/notification/channels/bark"},
		{http.MethodPost, "/api/setting/notification/channels/serverchan"},
		{http.MethodGet, "/api/setting/notification/channels/serverchan/1"},
		{http.MethodPut, "/api/setting/notification/channels/serverchan"},
		{http.MethodPost, "/api/setting/notification/channels/webhook"},
		{http.MethodGet, "/api/setting/notification/channels/webhook/1"},
		{http.MethodPut, "/api/setting/notification/channels/webhook"},
		{http.MethodPost, "/api/setting/notification/channels/status"},
		{http.MethodDelete, "/api/setting/notification/channels/1"},
		{http.MethodPost, "/api/setting/notification/channels/test"},
		{http.MethodGet, "/api/scrape/tmdb"},
		{http.MethodPost, "/api/scrape/tmdb"},
		{http.MethodPost, "/api/scrape/tmdb-test"},
		{http.MethodGet, "/api/scrape/ai-settings"},
		{http.MethodPost, "/api/scrape/ai-settings"},
		{http.MethodPost, "/api/scrape/ai-test"},
		{http.MethodPost, "/api/database/delete-all-table"},
		{http.MethodPost, "/api/database/cleanup"},
		{http.MethodPost, "/api/database/repair"},
		{http.MethodGet, "/api/backup/list"},
		{http.MethodGet, "/api/backup/files"},
		{http.MethodGet, "/api/backup/records/1"},
		{http.MethodPost, "/api/backup/create"},
		{http.MethodDelete, "/api/backup/records/1"},
		{http.MethodPost, "/api/backup/restore"},
		{http.MethodPost, "/api/backup/upload-restore"},
		{http.MethodGet, "/api/backup/download/1"},
		{http.MethodGet, "/api/backup/config"},
		{http.MethodPut, "/api/backup/config"},
		{http.MethodGet, "/api/backup/status"},
		{http.MethodGet, "/api/update/last"},
		{http.MethodGet, "/api/update/channel"},
		{http.MethodGet, "/api/update/status"},
		{http.MethodGet, "/api/setting/update"},
		{http.MethodPost, "/api/setting/update"},
		{http.MethodPost, "/api/update/to-version"},
		{http.MethodGet, "/api/update/progress"},
		{http.MethodPost, "/api/update/cancel"},
	}
	if len(sessionOnlyRoutes) != 83 {
		t.Fatalf("sessionOnlyRoutes 计数 = %d，期望 83", len(sessionOnlyRoutes))
	}
	for _, tc := range sessionOnlyRoutes {
		t.Run("api-key forbidden on "+tc.method+" "+tc.path, func(t *testing.T) {
			rec := doAPIKey(tc.method, tc.path)
			body := readHTTPResponse[any](t, rec)
			if rec.Code != http.StatusForbidden || body.ErrorCode != controllers.ErrorCodeForbidden {
				t.Fatalf("API Key 访问高危路由 %s %s 未返回 403 FORBIDDEN: %d %s", tc.method, tc.path, rec.Code, rec.Body)
			}
		})
	}

	// 3. 浏览器会话可正常访问会话专属接口，包括 GET /api/update/channel。
	t.Run("browser session accesses session-only endpoints including update channel", func(t *testing.T) {
		channelRec := doSession(http.MethodGet, "/api/update/channel")
		channelBody := readHTTPResponse[github.ChannelStatus](t, channelRec)
		if channelRec.Code != http.StatusOK || channelBody.Data.Mode == "" || channelBody.Data.Label == "" {
			t.Fatalf("GET /api/update/channel 失败: %d %s", channelRec.Code, channelRec.Body)
		}
		for _, path := range []string{
			"/api/setting/access-security",
			"/api/setting/emby-config",
			"/api/setting/jellyfin-config",
			"/api/setting/network",
			"/api/scrape/tmdb",
			"/api/scrape/ai-settings",
			"/api/api-keys",
			"/api/user/sessions",
		} {
			rec := doSession(http.MethodGet, path)
			if rec.Code != http.StatusOK {
				t.Fatalf("浏览器会话访问 %s 失败: %d %s", path, rec.Code, rec.Body)
			}
		}
	})

	// 4. 普通业务与只读接口继续对 API Key 畅通。
	apiKeyAllowedReadRoutes := []string{
		"/api/user/info",
		"/api/account/list",
		"/api/115/appids",
		"/api/setting/strm-defaults",
		"/api/setting/playback",
		"/api/setting/transfer-providers",
		"/api/setting/fnos-proxy",
		"/api/setting/notification/channels",
		"/api/sync/path-list",
	}
	for _, path := range apiKeyAllowedReadRoutes {
		t.Run("api-key allowed on GET "+path, func(t *testing.T) {
			rec := doAPIKey(http.MethodGet, path)
			if rec.Code != http.StatusOK {
				t.Fatalf("API Key 访问常规接口 %s 失败: %d %s", path, rec.Code, rec.Body)
			}
		})
	}
	t.Run("api-key remains allowed on POST /api/sync/manual", func(t *testing.T) {
		rec := doAPIKey(http.MethodPost, "/api/sync/manual")
		if rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden {
			t.Fatalf("API Key 访问 POST /api/sync/manual 不应被鉴权拦截: %d %s", rec.Code, rec.Body)
		}
	})
}

func TestAllAppRoutersDisableGinTrustedProxies(t *testing.T) {
	configruntime.Reset()
	t.Cleanup(configruntime.Reset)

	checkEngine := func(t *testing.T, name string, r *gin.Engine) {
		t.Helper()
		r.GET("/__probe_client_ip", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{
				"gin_ip":     c.ClientIP(),
				"httpapi_ip": httpapi.ClientIP(c),
			})
		})
		req := httptest.NewRequest(http.MethodGet, "/__probe_client_ip", nil)
		req.RemoteAddr = "203.0.113.5:54321"
		req.Header.Set("X-Forwarded-For", "127.0.0.1")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var out struct {
			GinIP     string `json:"gin_ip"`
			HTTPAPIIP string `json:"httpapi_ip"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s 解析响应失败: %v (%s)", name, err, rec.Body)
		}
		if out.GinIP != "203.0.113.5" || out.HTTPAPIIP != "203.0.113.5" {
			t.Fatalf("%s 未禁用 Gin 可信代理: gin_ip=%q httpapi_ip=%q", name, out.GinIP, out.HTTPAPIIP)
		}
	}

	mainRouter := testMainRouter(t)
	checkEngine(t, "main router", mainRouter)

	setupRouter := newConfigRouter(fstest.MapFS{"assets/db_config.html": {Data: []byte("<html></html>")}}, func() (bool, error) { return false, nil }, func() {})
	checkEngine(t, "setup router", setupRouter)

	// 验证 fnosPlaybackHandler 将 /proxy-115 实际路由到内部 videoProxy Gin 引擎，同时保持非 /proxy-115 请求透传。
	fallbackCalled := false
	fnosHandler := fnosPlaybackHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackCalled = true
		w.WriteHeader(http.StatusNoContent)
	}))
	proxyReq := httptest.NewRequest(http.MethodGet, "/proxy-115", nil)
	proxyReq.RemoteAddr = "203.0.113.5:54321"
	proxyReq.Header.Set("X-Forwarded-For", "127.0.0.1")
	proxyRec := httptest.NewRecorder()
	fnosHandler.ServeHTTP(proxyRec, proxyReq)
	if fallbackCalled || proxyRec.Code != http.StatusBadRequest {
		t.Fatalf("fnosPlaybackHandler 未将 /proxy-115 路由至 videoProxy Gin 引擎: fallbackCalled=%v status=%d body=%s", fallbackCalled, proxyRec.Code, proxyRec.Body)
	}

	req := httptest.NewRequest(http.MethodGet, "/other", nil)
	rec := httptest.NewRecorder()
	fnosHandler.ServeHTTP(rec, req)
	if !fallbackCalled || rec.Code != http.StatusNoContent {
		t.Fatalf("fnosPlaybackHandler 未透传非 /proxy-115 请求: called=%v status=%d", fallbackCalled, rec.Code)
	}

	// 验证 emby302/web.NewRouter 同样禁用 Gin 默认可信代理。
	embyClient := embyhttps.NewClient(embyhttps.ClientOptions{})
	embyCacheStore := embycache.NewStore(time.Hour)
	embySession := embyservice.NewSession(embyservice.SessionOptions{
		Origin: "http://invalid.test",
		Client: embyClient,
		Cache:  embyCacheStore.NewScope(),
	})
	t.Cleanup(func() {
		embySession.Close()
		_ = embyCacheStore.Stop(context.Background())
		embyClient.CloseIdleConnections()
	})
	var embyGinIP, embyHTTPAPIIP string
	embyRouter := embyweb.NewRouter(embySession, func(c *gin.Context) {
		embyGinIP = c.ClientIP()
		embyHTTPAPIIP = httpapi.ClientIP(c)
		c.AbortWithStatus(http.StatusNoContent)
	}, nil, false)
	embyReq := httptest.NewRequest(http.MethodGet, "/__probe_client_ip", nil)
	embyReq.RemoteAddr = "203.0.113.5:54321"
	embyReq.Header.Set("X-Forwarded-For", "127.0.0.1")
	embyRec := httptest.NewRecorder()
	embyRouter.ServeHTTP(embyRec, embyReq)
	if embyRec.Code != http.StatusNoContent || embyGinIP != "203.0.113.5" || embyHTTPAPIIP != "203.0.113.5" {
		t.Fatalf("emby302 router 未禁用 Gin 可信代理: status=%d gin_ip=%q httpapi_ip=%q", embyRec.Code, embyGinIP, embyHTTPAPIIP)
	}
}

func TestEmbyProxyHotApplyProxyOptionsAndCustomAssets(t *testing.T) {
	oldResources := build.Resources
	oldConfigDir := helpers.ConfigDir
	oldLogger := helpers.AppLogger
	t.Cleanup(func() {
		build.Resources = oldResources
		helpers.ConfigDir = oldConfigDir
		helpers.AppLogger = oldLogger
	})

	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.ConfigDir = t.TempDir()
	build.Resources = fstest.MapFS{
		"assets/emby302.yaml": {Data: []byte("emby:\n  host: http://unused\ncache:\n  enable: false\n")},
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/System/Ping" {
			_, _ = io.WriteString(w, "Emby Server")
			return
		}
		if r.URL.Path == "/web/index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<html><head></head><body><h1>Emby</h1></body></html>")
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxyAddr := ln.Addr().String()

	initialOpts := models.DefaultEmbyProxyOptions()
	initialOpts.ImagesOriginal = true
	initialOpts.ImagesQuality = 85
	initialOpts.CacheEnable = false
	initialOptsJSON, err := json.Marshal(initialOpts)
	if err != nil {
		t.Fatal(err)
	}
	v1AssetsJSON, err := json.Marshal([]models.CustomAssetItem{
		{Name: "banner.js", Kind: models.CustomAssetKindInline, Content: "console.log('stage3a-v1');", Enabled: true, AssetType: models.CustomAssetTypeJS},
		{Name: "theme.css", Kind: models.CustomAssetKindInline, Content: "body{--stage3a:v1;}", Enabled: true, AssetType: models.CustomAssetTypeCSS},
	})
	if err != nil {
		t.Fatal(err)
	}
	stored := &models.MediaServerConfig{
		MediaServerType:  models.MediaServerEmby,
		Enabled:          true,
		ServerURL:        upstream.URL,
		APIKey:           "emby-test-key",
		ProxyOptionsJSON: string(initialOptsJSON),
		CustomAssetsJSON: string(v1AssetsJSON),
	}

	testApp := &App{}
	opts, err := testApp.emby302OptionsWith(stored)
	if err != nil {
		t.Fatalf("emby302OptionsWith 失败: %v", err)
	}
	opts.HTTPAddress = proxyAddr
	opts.HTTPSAddress = ""
	opts.Listen = func(network, address string) (net.Listener, error) {
		return ln, nil
	}
	testApp.embyProxy = emby302.NewService(opts)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = testApp.embyProxy.Stop(ctx)
	})

	if err := testApp.applyEmby302(context.Background(), stored); err != nil {
		t.Fatalf("首次 applyEmby302 失败: %v", err)
	}

	getText := func(path string) string {
		t.Helper()
		resp, err := http.Get("http://" + proxyAddr + path)
		if err != nil {
			t.Fatalf("GET %s 失败: %v", path, err)
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s 响应异常: status=%d err=%v body=%s", path, resp.StatusCode, readErr, body)
		}
		return string(body)
	}

	if jsBody := getText(constant.Route_CustomJs); !strings.Contains(jsBody, "stage3a-v1") {
		t.Fatalf("首次加载 /ge2o/custom.js 未包含 v1 脚本: %s", jsBody)
	}
	if cssBody := getText(constant.Route_CustomCss); !strings.Contains(cssBody, "--stage3a:v1") {
		t.Fatalf("首次加载 /ge2o/custom.css 未包含 v1 样式: %s", cssBody)
	}

	// 热更新 ProxyOptions 与 CustomAssets（不重启监听器）。
	v2Opts := initialOpts
	v2Opts.ImagesQuality = 70
	v2Opts.ImagesOriginal = false
	v2OptsJSON, err := json.Marshal(v2Opts)
	if err != nil {
		t.Fatal(err)
	}
	v2AssetsJSON, err := json.Marshal([]models.CustomAssetItem{
		{Name: "banner.js", Kind: models.CustomAssetKindInline, Content: "console.log('stage3a-v2');", Enabled: true, AssetType: models.CustomAssetTypeJS},
	})
	if err != nil {
		t.Fatal(err)
	}
	updated := *stored
	updated.ProxyOptionsJSON = string(v2OptsJSON)
	updated.CustomAssetsJSON = string(v2AssetsJSON)
	if err := testApp.applyEmby302(context.Background(), &updated); err != nil {
		t.Fatalf("热更新 applyEmby302 失败: %v", err)
	}

	jsV2 := getText(constant.Route_CustomJs)
	if !strings.Contains(jsV2, "stage3a-v2") || strings.Contains(jsV2, "stage3a-v1") {
		t.Fatalf("热更新后 /ge2o/custom.js 未切换到 v2: %s", jsV2)
	}
	if cssV2 := getText(constant.Route_CustomCss); strings.Contains(cssV2, "--stage3a:v1") {
		t.Fatalf("热更新移除 CSS 后仍返回旧样式: %s", cssV2)
	}

	// 清空 CustomAssets 后热生效。
	cleared := updated
	cleared.CustomAssetsJSON = "[]"
	if err := testApp.applyEmby302(context.Background(), &cleared); err != nil {
		t.Fatalf("清空 CustomAssets 后 applyEmby302 失败: %v", err)
	}
	if jsCleared := getText(constant.Route_CustomJs); strings.Contains(jsCleared, "stage3a-v2") {
		t.Fatalf("清空 CustomAssets 后仍返回旧脚本: %s", jsCleared)
	}
}
