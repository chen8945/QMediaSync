package settings

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
	notificationmanager "qmediasync/internal/notification/manager"
	"qmediasync/internal/updater/github"
)

type settingsLogBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (buffer *settingsLogBuffer) Write(value []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.Buffer.Write(value)
}

func (buffer *settingsLogBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.Buffer.String()
}

func setupHttpProxyTest(t *testing.T) (*models.Settings, *settingsLogBuffer) {
	t.Helper()
	return setupHttpProxyTestDatabase(t, ":memory:")
}

func setupHttpProxyTestDatabase(t *testing.T, dsn string) (*models.Settings, *settingsLogBuffer) {
	t.Helper()
	oldDB, oldSettings, oldSnapshot := db.Db, SettingsGlobal, committedSettings.Load()
	oldLogger, oldTMDBLogger := helpers.AppLogger, helpers.TMDBLog
	oldManager := notificationmanager.GlobalEnhancedNotificationManager
	oldThreadHook := threadSettingsApply.Load()
	var buf settingsLogBuffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&buf, "", 0)}
	helpers.TMDBLog = helpers.AppLogger
	testDB, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	db.Db = testDB
	if err := testDB.AutoMigrate(&models.Settings{}, &models.ScrapeSettings{}); err != nil {
		t.Fatal(err)
	}
	row := &models.Settings{
		HttpProxy: "http://old.proxy.local:8080",
		SettingThreads: models.SettingThreads{
			DownloadThreads:   1,
			UploadThreads:     1,
			FileDetailThreads: 2,
		},
	}
	if err := testDB.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	if err := testDB.Create(&models.ScrapeSettings{TmdbEnableProxy: true, TmdbApiKey: "api-key"}).Error; err != nil {
		t.Fatal(err)
	}
	notificationmanager.GlobalEnhancedNotificationManager = nil
	SettingsGlobal = nil
	LoadSettings()
	LoadScrapeSettings()
	github.GetManager()
	if err := StartSettingsRuntime(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := StopSettingsRuntime(context.Background()); err != nil {
			t.Error(err)
		}
		if current := notificationmanager.GlobalEnhancedNotificationManager; current != nil && current != oldManager {
			current.StopAll()
		}
		_ = baidupan.SetHTTPProxy("")
		_ = openlist.SetHTTPProxy("")
		openlist.SetRateLimitConfig(0, openlist.DEFAULT_MAX_RETRIES, openlist.DEFAULT_RETRY_DELAY)
		github.UpdateNetworkConfig("", "")
		threadSettingsApply.Store(oldThreadHook)
		db.Db, SettingsGlobal = oldDB, oldSettings
		committedSettings.Store(oldSnapshot)
		helpers.AppLogger, helpers.TMDBLog = oldLogger, oldTMDBLogger
		notificationmanager.GlobalEnhancedNotificationManager = oldManager
		_ = sqlDB.Close()
	})
	return row, &buf
}

func TestUpdateHttpProxyFailureKeepsCommittedSettings(t *testing.T) {
	row, _ := setupHttpProxyTest(t)
	if err := db.Db.Migrator().DropTable(&models.Settings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveHTTPProxy(context.Background(), "socks5://user:secret@10.0.0.5:1080", nil); err == nil {
		t.Fatal("数据库失败应拒绝保存")
	}
	if GetHTTPProxy() != row.HttpProxy {
		t.Fatal("保存失败改变了运行时代理")
	}
}

func TestUpdateHttpProxyAffectsNewRequestsAndPreservesCapturedClient(t *testing.T) {
	_, _ = setupHttpProxyTest(t)
	var firstCount, secondCount, directCount atomic.Int32
	server := func(counter *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			counter.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true}`))
		}))
	}
	first, second, target := server(&firstCount), server(&secondCount), server(&directCount)
	defer first.Close()
	defer second.Close()
	defer target.Close()
	ctx := context.Background()
	if _, err := SaveHTTPProxy(ctx, first.URL, nil); err != nil {
		t.Fatal(err)
	}
	config := GetScrapeSettingsSnapshot()
	config.TmdbUrl = target.URL
	if err := SaveTmdbSettings(ctx, config); err != nil {
		t.Fatal(err)
	}
	oldConfig := GetScrapeSettingsSnapshot()
	oldClient, err := NewTmdbClient(&oldConfig, GetHTTPProxy())
	if err != nil {
		t.Fatal(err)
	}
	defer oldClient.Close()
	if _, err := SaveHTTPProxy(ctx, second.URL, nil); err != nil {
		t.Fatal(err)
	}
	newConfig := GetScrapeSettingsSnapshot()
	newClient, err := NewTmdbClient(&newConfig, GetHTTPProxy())
	if err != nil {
		t.Fatal(err)
	}
	defer newClient.Close()
	if !oldClient.TestToken(ctx) || !newClient.TestToken(ctx) {
		t.Fatal("代理请求失败")
	}
	if firstCount.Load() != 1 || secondCount.Load() != 1 {
		t.Fatal("后续请求未按各自捕获的代理发送")
	}
	if _, err := SaveHTTPProxy(ctx, "", nil); err != nil {
		t.Fatal(err)
	}
	directConfig := GetScrapeSettingsSnapshot()
	directClient, err := NewTmdbClient(&directConfig, GetHTTPProxy())
	if err != nil {
		t.Fatal(err)
	}
	defer directClient.Close()
	if !directClient.TestToken(ctx) || !newClient.TestToken(ctx) {
		t.Fatal("清空代理后请求失败")
	}
	if directCount.Load() != 1 || secondCount.Load() != 2 {
		t.Fatal("清空代理未作用于新请求，或改写了在途客户端")
	}
}

func TestInitNotificationManagerProxyLogRedactsCredentials(t *testing.T) {
	_, buf := setupHttpProxyTest(t)
	if err := db.Db.AutoMigrate(&notification.NotificationChannel{}, &notification.NotificationRule{}, &notification.TelegramChannelConfig{}); err != nil {
		t.Fatal(err)
	}
	channel := notification.NotificationChannel{ChannelType: "telegram", ChannelName: "Telegram", IsEnabled: true}
	if err := db.Db.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(&notification.TelegramChannelConfig{ChannelID: channel.ID, BotToken: "bot-token", ChatID: "chat-id"}).Error; err != nil {
		t.Fatal(err)
	}
	notificationmanager.GlobalEnhancedNotificationManager = notificationmanager.NewEnhancedNotificationManager(db.Db, GetHTTPProxy, notificationmanager.ChannelFactory{Telegram: func(*notification.TelegramChannelConfig, string) (notificationmanager.ChannelHandler, error) {
		return notificationmanager.NewMeoWChannelHandler(&notification.MeoWChannelConfig{}), nil
	}})
	InitNotificationManager()
	if _, err := SaveHTTPProxy(context.Background(), "socks5://user:secret@10.0.0.5:1080", nil); err != nil {
		t.Fatal(err)
	}
	logged := buf.String()
	if strings.Contains(logged, "secret") || strings.Contains(logged, "user:") {
		t.Fatalf("日志泄露凭据：%s", logged)
	}
	if !strings.Contains(logged, "socks5://******@10.0.0.5:1080") {
		t.Fatalf("日志未使用脱敏地址：%s", logged)
	}
}

func TestSaveHTTPProxyExcludesCloudDrivesAndPropagatesToExternalServices(t *testing.T) {
	_, _ = setupHttpProxyTest(t)
	if err := db.Db.AutoMigrate(&notification.NotificationChannel{}, &notification.NotificationRule{}, &notification.TelegramChannelConfig{}); err != nil {
		t.Fatal(err)
	}
	channel := notification.NotificationChannel{ChannelType: "telegram", ChannelName: "Telegram", IsEnabled: true}
	if err := db.Db.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(&notification.TelegramChannelConfig{ChannelID: channel.ID, BotToken: "bot-token", ChatID: "chat-id"}).Error; err != nil {
		t.Fatal(err)
	}

	var proxyHits, baiduHits, openlistHits, tmdbDirectHits atomic.Int32
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer proxyServer.Close()

	baiduServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		baiduHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errno":0,"baidu_name":"bd-user","netdisk_name":"bd-user","uk":1001}`))
	}))
	defer baiduServer.Close()

	openlistServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openlistHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"message":"success","data":{"id":1,"username":"ol-user"}}`))
	}))
	defer openlistServer.Close()

	tmdbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tmdbDirectHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer tmdbServer.Close()

	var notifProxyMu sync.Mutex
	var notifProxyURL string
	notificationmanager.GlobalEnhancedNotificationManager = notificationmanager.NewEnhancedNotificationManager(
		db.Db,
		GetHTTPProxy,
		notificationmanager.ChannelFactory{
			Telegram: func(_ *notification.TelegramChannelConfig, proxyURL string) (notificationmanager.ChannelHandler, error) {
				notifProxyMu.Lock()
				notifProxyURL = proxyURL
				notifProxyMu.Unlock()
				return notificationmanager.NewMeoWChannelHandler(&notification.MeoWChannelConfig{}), nil
			},
		},
	)
	InitNotificationManager()

	const (
		baiduAccountID    uint = 900101
		openlistAccountID uint = 900102
	)
	t.Cleanup(func() {
		baidupan.EvictClient(baiduAccountID)
		openlist.EvictClient(openlistAccountID)
	})

	cachedBaidu := baidupan.GetCachedClient(baiduAccountID, "baidu-access-token")
	cachedBaidu.SetBaseURLs(baiduServer.URL, baiduServer.URL)
	cachedOpenList := openlist.NewClient(openlistAccountID, openlistServer.URL, "", "", "openlist-token")

	ctx := context.Background()
	warnings, err := SaveHTTPProxy(ctx, proxyServer.URL, nil)
	if err != nil {
		t.Fatalf("SaveHTTPProxy() error = %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("SaveHTTPProxy() unexpected warnings = %v", warnings)
	}

	// 1. BaiduPan 和 OpenList（含已缓存与新建客户端）均不绑定全局出站代理，保持直连。
	if _, err := cachedBaidu.GetUserInfo(ctx); err != nil {
		t.Fatalf("cached BaiduPan GetUserInfo failed: %v", err)
	}
	freshBaidu := baidupan.NewBaiDuPanClientWithToken("baidu-access-token")
	freshBaidu.SetBaseURLs(baiduServer.URL, baiduServer.URL)
	if _, err := freshBaidu.GetUserInfo(ctx); err != nil {
		t.Fatalf("fresh BaiduPan GetUserInfo failed: %v", err)
	}
	if _, err := cachedOpenList.GetUserInfo("openlist-token"); err != nil {
		t.Fatalf("cached OpenList GetUserInfo failed: %v", err)
	}
	freshOpenList := openlist.NewTemporaryClient(openlistServer.URL, "", "", "openlist-token")
	if _, err := freshOpenList.GetUserInfo("openlist-token"); err != nil {
		t.Fatalf("fresh OpenList GetUserInfo failed: %v", err)
	}
	if baiduHits.Load() != 2 || openlistHits.Load() != 2 || proxyHits.Load() != 0 {
		t.Fatalf("BaiduPan/OpenList 误走了出站代理: baiduHits=%d openlistHits=%d proxyHits=%d",
			baiduHits.Load(), openlistHits.Load(), proxyHits.Load())
	}

	// 2. GitHub、通知渠道、AI 和 TMDB 仍正常消费 outbound_proxy_url。
	if got := github.GetManager().HTTPProxy(); got != proxyServer.URL {
		t.Fatalf("github.GetManager().HTTPProxy() = %q, want %q", got, proxyServer.URL)
	}
	notifProxyMu.Lock()
	gotNotifProxy := notifProxyURL
	notifProxyMu.Unlock()
	if gotNotifProxy != proxyServer.URL {
		t.Fatalf("notification proxy = %q, want %q", gotNotifProxy, proxyServer.URL)
	}

	scrapeCfg := GetScrapeSettingsSnapshot()
	scrapeCfg.TmdbUrl = tmdbServer.URL
	scrapeCfg.TmdbEnableProxy = true
	scrapeCfg.AIEnableProxy = true
	if got := GetAIProxyURL(&scrapeCfg); got != proxyServer.URL {
		t.Fatalf("GetAIProxyURL(enabled) = %q, want %q", got, proxyServer.URL)
	}
	scrapeCfg.AIEnableProxy = false
	if got := GetAIProxyURL(&scrapeCfg); got != "" {
		t.Fatalf("GetAIProxyURL(disabled) = %q, want empty", got)
	}

	tmdbClient, err := NewTmdbClient(&scrapeCfg, GetHTTPProxy())
	if err != nil {
		t.Fatalf("NewTmdbClient() error = %v", err)
	}
	defer tmdbClient.Close()
	if !tmdbClient.TestToken(ctx) {
		t.Fatal("TMDB request through outbound proxy failed")
	}
	if proxyHits.Load() != 1 || tmdbDirectHits.Load() != 0 {
		t.Fatalf("TMDB 未走 outbound_proxy_url: proxyHits=%d tmdbDirectHits=%d",
			proxyHits.Load(), tmdbDirectHits.Load())
	}
}
