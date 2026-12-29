package scrape

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestMain(m *testing.M) {
	RegisterHooks()
	configsettings.RegisterModelHooks()
	os.Exit(m.Run())
}

func TestReScrapeScopesByScrapePathAndGuardsEmptyTvshowPathId(t *testing.T) {
	setupRenameTemplateTestDB(t)
	if err := db.Db.AutoMigrate(&models.ScrapeSettings{}, &models.MediaSeason{}, &models.MediaEpisode{}); err != nil {
		t.Fatal(err)
	}
	oldTMDBLog := helpers.TMDBLog
	helpers.TMDBLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.TMDBLog = oldTMDBLog })

	tmdbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":1396,"name":"绝命毒师","first_air_date":"2008-01-20"}`)
	}))
	defer tmdbServer.Close()

	previousSettings := configsettings.GetScrapeSettingsSnapshot()
	if err := db.Db.Create(&models.ScrapeSettings{TmdbUrl: tmdbServer.URL, TmdbApiKey: "test-api-key"}).Error; err != nil {
		t.Fatal(err)
	}
	if configsettings.LoadScrapeSettings() == nil {
		t.Fatal("load scrape settings failed")
	}
	t.Cleanup(func() {
		_ = db.Db.Where("1 = 1").Delete(&models.ScrapeSettings{}).Error
		prev := previousSettings
		prev.ID = 0
		_ = db.Db.Create(&prev).Error
		configsettings.LoadScrapeSettings()
	})

	t.Run("带TvshowPathId时按scrape_path_id隔离", func(t *testing.T) {
		targetEp := &models.ScrapeMediaFile{
			ScrapePathId: 1,
			MediaType:    models.MediaTypeTvShow,
			BatchNo:      "batch-1",
			TvshowPathId: "tv-100",
			TvshowPath:   "/shows/ShowA",
			Name:         "OldName",
			Status:       models.ScrapeMediaStatusScrapeFailed,
		}
		siblingEp := &models.ScrapeMediaFile{
			ScrapePathId: 1,
			MediaType:    models.MediaTypeTvShow,
			BatchNo:      "batch-1",
			TvshowPathId: "tv-100",
			TvshowPath:   "/shows/ShowA",
			Name:         "OldName",
			Status:       models.ScrapeMediaStatusScrapeFailed,
		}
		otherPathEp := &models.ScrapeMediaFile{
			ScrapePathId: 2,
			MediaType:    models.MediaTypeTvShow,
			BatchNo:      "batch-1",
			TvshowPathId: "tv-100",
			TvshowPath:   "/shows/ShowA",
			Name:         "OtherPathShow",
			Status:       models.ScrapeMediaStatusScrapeFailed,
		}
		for _, rec := range []*models.ScrapeMediaFile{targetEp, siblingEp, otherPathEp} {
			if err := db.Db.Create(rec).Error; err != nil {
				t.Fatal(err)
			}
		}

		// 同时验证通过 models.ScrapeMediaFile.ReScrape 兼容钩子委托至 internal/scrape 执行。
		if err := targetEp.ReScrape(context.Background(), "绝命毒师", 2008, 1396, 0, 0); err != nil {
			t.Fatalf("ReScrape failed: %v", err)
		}

		var gotSibling, gotOther models.ScrapeMediaFile
		if err := db.Db.First(&gotSibling, siblingEp.ID).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.First(&gotOther, otherPathEp.ID).Error; err != nil {
			t.Fatal(err)
		}
		if gotSibling.Status != models.ScrapeMediaStatusScanned || gotSibling.TmdbId != 1396 {
			t.Fatalf("同目录同剧集应被重置: %+v", gotSibling)
		}
		if gotOther.Status != models.ScrapeMediaStatusScrapeFailed || gotOther.Name != "OtherPathShow" {
			t.Fatalf("不同 scrape_path_id 的剧集不应被更新: %+v", gotOther)
		}
	})

	t.Run("TvshowPathId为空时不更新无关行", func(t *testing.T) {
		targetEp := &models.ScrapeMediaFile{
			ScrapePathId: 10,
			MediaType:    models.MediaTypeTvShow,
			BatchNo:      "batch-empty",
			TvshowPathId: "",
			TvshowPath:   "",
			Name:         "TargetShow",
			Status:       models.ScrapeMediaStatusScrapeFailed,
		}
		unrelatedEp := &models.ScrapeMediaFile{
			ScrapePathId: 10,
			MediaType:    models.MediaTypeTvShow,
			BatchNo:      "batch-empty",
			TvshowPathId: "",
			TvshowPath:   "",
			Name:         "UnrelatedShow",
			Status:       models.ScrapeMediaStatusScrapeFailed,
		}
		otherTvPathEp := &models.ScrapeMediaFile{
			ScrapePathId: 10,
			MediaType:    models.MediaTypeTvShow,
			BatchNo:      "batch-empty",
			TvshowPathId: "",
			TvshowPath:   "/shows/Other",
			Name:         "OtherTvPathShow",
			Status:       models.ScrapeMediaStatusScrapeFailed,
		}
		for _, rec := range []*models.ScrapeMediaFile{targetEp, unrelatedEp, otherTvPathEp} {
			if err := db.Db.Create(rec).Error; err != nil {
				t.Fatal(err)
			}
		}

		if err := ReScrapeMediaFile(context.Background(), targetEp, "绝命毒师", 2008, 1396, 0, 0); err != nil {
			t.Fatalf("ReScrapeMediaFile failed: %v", err)
		}

		var gotTarget, gotUnrelated, gotOtherPath models.ScrapeMediaFile
		if err := db.Db.First(&gotTarget, targetEp.ID).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.First(&gotUnrelated, unrelatedEp.ID).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.First(&gotOtherPath, otherTvPathEp.ID).Error; err != nil {
			t.Fatal(err)
		}
		if gotTarget.Status != models.ScrapeMediaStatusScanned || gotTarget.TmdbId != 1396 {
			t.Fatalf("目标行本身应被更新: %+v", gotTarget)
		}
		if gotUnrelated.Status != models.ScrapeMediaStatusScrapeFailed || gotUnrelated.Name != "UnrelatedShow" {
			t.Fatalf("TvshowPathId 为空时不应更新无关行: %+v", gotUnrelated)
		}
		if gotOtherPath.Status != models.ScrapeMediaStatusScrapeFailed || gotOtherPath.Name != "OtherTvPathShow" {
			t.Fatalf("不同 TvshowPath 的行不应被更新: %+v", gotOtherPath)
		}
	})
}
