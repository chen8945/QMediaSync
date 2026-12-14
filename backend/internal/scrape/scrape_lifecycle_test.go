package scrape

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/providers/tmdb"
)

type cancelIdentify struct {
	ctx     context.Context
	entered chan struct{}
}

func TestCompletedScrapeCancelsOwnedContext(t *testing.T) {
	setupRenameTemplateTestDB(t)
	root := t.TempDir()
	path := &models.ScrapePath{
		SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie,
		SourcePath: root, SourcePathId: root, DestPath: root, DestPathId: root,
		ScrapeType: models.ScrapeTypeOnlyRename, MaxThreads: 1,
	}
	if err := db.Db.Create(path).Error; err != nil {
		t.Fatal(err)
	}
	scraper := NewScrape(path)
	defer scraper.ctxCancel()
	if !scraper.Start() {
		t.Fatal("empty local scrape should finish successfully")
	}
	select {
	case <-scraper.ctx.Done():
	default:
		t.Fatal("successful scrape retained its scanner cancellation waiter")
	}
}

func TestRollbackDoesNotMarkScrapePathRunningOrLeakContext(t *testing.T) {
	setupRenameTemplateTestDB(t)
	root := t.TempDir()
	path := &models.ScrapePath{
		SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie,
		SourcePath: root, SourcePathId: root, DestPath: root, DestPathId: root,
		ScrapeType: models.ScrapeTypeOnlyRename, MaxThreads: 1,
	}
	if err := db.Db.Create(path).Error; err != nil {
		t.Fatal(err)
	}
	file := &models.ScrapeMediaFile{
		ScrapePathId: path.ID, MediaType: models.MediaTypeOther,
		Status: models.ScrapeMediaStatusRollbacking,
	}
	if err := db.Db.Create(file).Error; err != nil {
		t.Fatal(err)
	}

	scraper := NewScrape(path)
	if err := scraper.Rollback(file); err != nil {
		t.Fatalf("Rollback() error = %v", err)
	}
	var refreshed models.ScrapePath
	if err := db.Db.First(&refreshed, path.ID).Error; err != nil {
		t.Fatal(err)
	}
	if refreshed.IsScraping || scraper.IsRunning() {
		t.Fatalf("Rollback() left scrape path running: db=%v mem=%v", refreshed.IsScraping, scraper.IsRunning())
	}
	select {
	case <-scraper.ctx.Done():
	default:
		t.Fatal("Rollback() leaked child context without calling ctxCancel")
	}
}

func TestMovieReleaseDateFailureAndCancellation(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			setupRenameTemplateTestDB(t)
			oldLogger := helpers.TMDBLog
			helpers.TMDBLog = helpers.AppLogger
			defer func() { helpers.TMDBLog = oldLogger }()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/release_dates"):
					if canceled {
						cancel()
						<-r.Context().Done()
						return
					}
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":"unavailable"}`))
				case strings.HasSuffix(r.URL.Path, "/credits"), strings.HasSuffix(r.URL.Path, "/images"):
					_, _ = w.Write([]byte(`{}`))
				default:
					_, _ = w.Write([]byte(`{"id":1,"title":"Captured movie","release_date":"2024-01-01"}`))
				}
			}))
			defer server.Close()
			client, err := tmdb.NewClient("key", "", server.URL, "en-US", "")
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			impl := &movieScrapeImpl{ScrapeBase: ScrapeBase{ctx: ctx, tmdbClient: client}}
			file := &models.ScrapeMediaFile{MediaType: models.MediaTypeMovie, TmdbId: 1}
			err = impl.ScrapeMovieMedia(file)
			if canceled {
				if !errors.Is(err, context.Canceled) || file.Media != nil {
					t.Fatalf("canceled metadata stage continued: %v, %+v", err, file.Media)
				}
			} else if err != nil || file.Media == nil || file.Media.Name != "Captured movie" {
				t.Fatalf("optional release-date failure discarded metadata: %v, %+v", err, file.Media)
			}
		})
	}
}

func (i cancelIdentify) Identify(*models.ScrapeMediaFile) error {
	close(i.entered)
	<-i.ctx.Done()
	return i.ctx.Err()
}

func TestCanceledScrapeDrainsPendingWorkBeforeReturning(t *testing.T) {
	for _, mediaType := range []models.MediaType{models.MediaTypeMovie, models.MediaTypeTvShow} {
		t.Run(string(mediaType), func(t *testing.T) {
			setupRenameTemplateTestDB(t)
			path := &models.ScrapePath{MediaType: mediaType, SourceType: models.SourceTypeLocal, MaxThreads: 1}
			if err := db.Db.Create(path).Error; err != nil {
				t.Fatal(err)
			}
			for index := range 5 {
				file := &models.ScrapeMediaFile{ScrapePathId: path.ID, MediaType: mediaType, Status: models.ScrapeMediaStatusScanned, TvshowPathId: fmt.Sprintf("show-%d", index), VideoFilename: fmt.Sprintf("video-%d.mkv", index)}
				if err := db.Db.Create(file).Error; err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			entered := make(chan struct{})
			var impl scrapeImpl
			if mediaType == models.MediaTypeMovie {
				movie, err := NewMovieScrapeImpl(path, &CategoryState{}, ctx, nil, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				movie.identifyImpl = cancelIdentify{ctx, entered}
				impl = movie
			} else {
				show, err := NewTvShowScrapeImpl(path, &CategoryState{}, ctx, nil, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				show.identifyImpl = cancelIdentify{ctx, entered}
				impl = show
			}
			defer impl.Close()
			result := make(chan error, 1)
			go func() { result <- impl.Start() }()
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("scrape did not begin")
			}
			cancel()
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled scrape: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("cancelled queue retained pending work or workers")
			}
		})
	}
}

func TestScrapeConcurrentStartAndStopNoRace(t *testing.T) {
	t.Run("concurrent_start_and_stop_leaves_not_scraping", func(t *testing.T) {
		setupRenameTemplateTestDB(t)
		sqlDB, err := db.Db.DB()
		if err != nil {
			t.Fatal(err)
		}
		sqlDB.SetMaxOpenConns(1)

		root := t.TempDir()
		path := &models.ScrapePath{
			SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie,
			SourcePath: root, SourcePathId: root, DestPath: root, DestPathId: root,
			ScrapeType: models.ScrapeTypeOnlyRename, MaxThreads: 1,
		}
		if err := db.Db.Create(path).Error; err != nil {
			t.Fatal(err)
		}

		for range 15 {
			scraper := NewScrape(path)
			ready := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(3)
			go func() {
				defer wg.Done()
				<-ready
				scraper.Start()
			}()
			go func() {
				defer wg.Done()
				<-ready
				scraper.Stop()
			}()
			go func() {
				defer wg.Done()
				<-ready
				_ = scraper.IsRunning()
			}()
			close(ready)
			wg.Wait()

			var refreshed models.ScrapePath
			if err := db.Db.First(&refreshed, path.ID).Error; err != nil {
				t.Fatal(err)
			}
			if refreshed.IsScraping || scraper.IsRunning() || path.IsScraping {
				t.Fatalf("并发 Start/Stop 后状态应收敛为未刮削：db=%v mem=%v field=%v", refreshed.IsScraping, scraper.IsRunning(), path.IsScraping)
			}
		}
	})

	t.Run("stop_before_start_clears_db_and_prevents_start", func(t *testing.T) {
		setupRenameTemplateTestDB(t)
		root := t.TempDir()
		path := &models.ScrapePath{
			SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie,
			SourcePath: root, SourcePathId: root, DestPath: root, DestPathId: root,
			ScrapeType: models.ScrapeTypeOnlyRename, MaxThreads: 1, IsScraping: true,
		}
		if err := db.Db.Create(path).Error; err != nil {
			t.Fatal(err)
		}

		scraper := NewScrape(path)
		scraper.Stop()

		var refreshed models.ScrapePath
		if err := db.Db.First(&refreshed, path.ID).Error; err != nil {
			t.Fatal(err)
		}
		if refreshed.IsScraping || scraper.IsRunning() || path.IsScraping {
			t.Fatalf("Stop 后应立即置为未刮削：db=%v mem=%v field=%v", refreshed.IsScraping, scraper.IsRunning(), path.IsScraping)
		}
		if scraper.Start() {
			t.Fatal("已 Stop 的 Scrape 不应再成功启动")
		}
		if err := db.Db.First(&refreshed, path.ID).Error; err != nil {
			t.Fatal(err)
		}
		if refreshed.IsScraping || scraper.IsRunning() || path.IsScraping {
			t.Fatalf("Stop 后再次 Start 不应把状态写回刮削中：db=%v mem=%v field=%v", refreshed.IsScraping, scraper.IsRunning(), path.IsScraping)
		}
	})
}

func TestInitOpenClientRejectsMismatchedAccountSourceType(t *testing.T) {
	setupRenameTemplateTestDB(t)
	if sqlDB, err := db.Db.DB(); err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	if err := db.Db.AutoMigrate(&models.Account{}); err != nil {
		t.Fatalf("迁移账号表失败: %v", err)
	}

	cases := []struct {
		name        string
		accountType models.SourceType
		pathType    models.SourceType
	}{
		{name: "115_path_with_baidupan_account", accountType: models.SourceTypeBaiduPan, pathType: models.SourceType115},
		{name: "baidupan_path_with_115_account", accountType: models.SourceType115, pathType: models.SourceTypeBaiduPan},
		{name: "openlist_path_with_115_account", accountType: models.SourceType115, pathType: models.SourceTypeOpenList},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			account := &models.Account{
				Name:       tc.name,
				SourceType: tc.accountType,
				Token:      "secret-token-" + tc.name,
			}
			if err := db.Db.Create(account).Error; err != nil {
				t.Fatalf("创建测试账号失败: %v", err)
			}
			sp := &models.ScrapePath{
				AccountId:  account.ID,
				SourceType: tc.pathType,
				SourcePath: "/source",
			}
			scraper := NewScrape(sp)
			defer scraper.ctxCancel()

			err := scraper.initOpenClient()
			if err == nil {
				t.Fatalf("initOpenClient() succeeded for mismatched account=%s path=%s, want error", tc.accountType, tc.pathType)
			}
			if scraper.V115Client != nil || scraper.OpenlistClient != nil || scraper.BaiduPanClient != nil {
				t.Fatalf("initOpenClient() initialized client despite mismatch: 115=%v openlist=%v baidupan=%v",
					scraper.V115Client != nil, scraper.OpenlistClient != nil, scraper.BaiduPanClient != nil)
			}
		})
	}
}
