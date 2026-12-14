package scrape

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestDownloadScrapeImagesRuntime(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("img-bytes"))
	}))
	defer server.Close()

	dir := t.TempDir()
	existingPath := filepath.Join(dir, "existing.jpg")
	if err := os.WriteFile(existingPath, []byte("keep-existing"), 0o600); err != nil {
		t.Fatal(err)
	}

	base := &ScrapeBase{
		ctx:      t.Context(),
		settings: models.ScrapeSettings{TmdbImageUrl: server.URL + "/base"},
	}
	base.DownloadImages(dir, "test-ua", map[string]string{
		"poster.jpg":   server.URL + "/poster.jpg",
		"existing.jpg": server.URL + "/should-skip.jpg",
		"empty.jpg":    "",
		"baseonly.jpg": server.URL + "/base",
	})

	if hits.Load() != 1 {
		t.Fatalf("期望仅发起 1 次图片下载，实际 %d 次", hits.Load())
	}
	gotPoster, err := os.ReadFile(filepath.Join(dir, "poster.jpg"))
	if err != nil || string(gotPoster) != "img-bytes" {
		t.Fatalf("下载的海报内容不符：got=%q err=%v", gotPoster, err)
	}
	gotExisting, err := os.ReadFile(existingPath)
	if err != nil || string(gotExisting) != "keep-existing" {
		t.Fatalf("已存在图片不应被覆盖：got=%q err=%v", gotExisting, err)
	}

	// 已取消的上下文不应发起新下载。
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	downloadScrapeImages(canceledCtx, "", dir, "test-ua", "", map[string]string{
		"after-cancel.jpg": server.URL + "/after-cancel.jpg",
	})
	if hits.Load() != 1 {
		t.Fatalf("上下文取消后不应继续下载图片，实际请求 %d 次", hits.Load())
	}
}

func TestDownloadImagesHonorsTmdbEnableProxy(t *testing.T) {
	origDB, origLogger, origSettings := db.Db, helpers.AppLogger, configsettings.SettingsGlobal
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		configsettings.ResetRuntimeSettingsState()
		db.Db, helpers.AppLogger, configsettings.SettingsGlobal = origDB, origLogger, origSettings
		_ = sqlDB.Close()
	})
	if err := testDB.AutoMigrate(&models.Settings{}, &models.ScrapeSettings{}); err != nil {
		t.Fatal(err)
	}
	db.Db = testDB
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	var originHits atomic.Int32
	originServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("origin-img"))
	}))
	defer originServer.Close()

	var proxyHits atomic.Int32
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("proxied-img"))
	}))
	defer proxyServer.Close()

	if err := testDB.Create(&models.Settings{HttpProxy: proxyServer.URL}).Error; err != nil {
		t.Fatal(err)
	}
	if err := testDB.Create(&models.ScrapeSettings{
		TmdbEnableProxy: false,
		TmdbUrl:         originServer.URL,
		TmdbImageUrl:    originServer.URL,
	}).Error; err != nil {
		t.Fatal(err)
	}
	configsettings.SettingsGlobal = nil
	configsettings.LoadSettings()
	configsettings.LoadScrapeSettings()

	t.Run("newScrapeBase_and_DownloadImages_bypass_proxy_when_disabled", func(t *testing.T) {
		base, err := newScrapeBase(&models.ScrapePath{MediaType: models.MediaTypeOther}, nil, t.Context(), nil, nil, nil)
		if err != nil {
			t.Fatalf("newScrapeBase failed: %v", err)
		}
		defer func() { _ = base.Close() }()
		if base.httpProxy != "" {
			t.Fatalf("tmdb_enable_proxy=false 时 base.httpProxy 应为空，实际=%q", base.httpProxy)
		}
		dir := t.TempDir()
		base.DownloadImages(dir, "test-ua", map[string]string{
			"poster.jpg": originServer.URL + "/poster.jpg",
		})
		if proxyHits.Load() != 0 {
			t.Fatalf("tmdb_enable_proxy=false 时不应命中全局出站代理，实际命中 %d 次", proxyHits.Load())
		}
		if originHits.Load() != 1 {
			t.Fatalf("期望直连源站 1 次，实际 %d 次", originHits.Load())
		}
		got, err := os.ReadFile(filepath.Join(dir, "poster.jpg"))
		if err != nil || string(got) != "origin-img" {
			t.Fatalf("直连下载内容不符：got=%q err=%v", got, err)
		}
	})

	t.Run("nil_ScrapeBase_respects_tmdb_enable_proxy_false", func(t *testing.T) {
		originHits.Store(0)
		proxyHits.Store(0)
		dir := t.TempDir()
		var nilBase *ScrapeBase
		nilBase.DownloadImages(dir, "test-ua", map[string]string{
			"poster.jpg": originServer.URL + "/poster.jpg",
		})
		if proxyHits.Load() != 0 || originHits.Load() != 1 {
			t.Fatalf("nil ScrapeBase 在 tmdb_enable_proxy=false 时应直连：proxyHits=%d originHits=%d", proxyHits.Load(), originHits.Load())
		}
	})

	if err := testDB.Model(&models.ScrapeSettings{}).Where("1 = 1").Update("tmdb_enable_proxy", true).Error; err != nil {
		t.Fatal(err)
	}
	configsettings.LoadScrapeSettings()

	t.Run("newScrapeBase_and_DownloadImages_use_proxy_when_enabled", func(t *testing.T) {
		originHits.Store(0)
		proxyHits.Store(0)
		base, err := newScrapeBase(&models.ScrapePath{MediaType: models.MediaTypeOther}, nil, t.Context(), nil, nil, nil)
		if err != nil {
			t.Fatalf("newScrapeBase failed: %v", err)
		}
		defer func() { _ = base.Close() }()
		if base.httpProxy != proxyServer.URL {
			t.Fatalf("tmdb_enable_proxy=true 时 base.httpProxy = %q, want %q", base.httpProxy, proxyServer.URL)
		}
		dir := t.TempDir()
		base.DownloadImages(dir, "test-ua", map[string]string{
			"poster.jpg": "http://image.tmdb.example/poster.jpg",
		})
		if proxyHits.Load() != 1 {
			t.Fatalf("tmdb_enable_proxy=true 时应命中代理 1 次，实际 %d 次", proxyHits.Load())
		}
		got, err := os.ReadFile(filepath.Join(dir, "poster.jpg"))
		if err != nil || string(got) != "proxied-img" {
			t.Fatalf("代理下载内容不符：got=%q err=%v", got, err)
		}
	})

	t.Run("nil_ScrapeBase_respects_tmdb_enable_proxy_true", func(t *testing.T) {
		proxyHits.Store(0)
		dir := t.TempDir()
		var nilBase *ScrapeBase
		nilBase.DownloadImages(dir, "test-ua", map[string]string{
			"poster.jpg": "http://image.tmdb.example/poster.jpg",
		})
		if proxyHits.Load() != 1 {
			t.Fatalf("nil ScrapeBase 在 tmdb_enable_proxy=true 时应命中代理 1 次，实际 %d 次", proxyHits.Load())
		}
	})
}
