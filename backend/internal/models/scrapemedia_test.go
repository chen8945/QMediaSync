package models

import (
	"io"
	"log"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
)

func setupScrapeMediaModelTestDB(t *testing.T) {
	t.Helper()
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	oldDB, oldLogger := db.Db, helpers.AppLogger
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		db.Db = oldDB
		helpers.AppLogger = oldLogger
	})
	if err := conn.AutoMigrate(&ScrapeMediaFile{}, &Media{}, &MediaSeason{}, &MediaEpisode{}); err != nil {
		t.Fatal(err)
	}
}

func TestScrapeMediaFileScannedSetsScannedStatus(t *testing.T) {
	setupScrapeMediaModelTestDB(t)

	sm := &ScrapeMediaFile{
		ScrapePathId: 1,
		Name:         "测试影片",
		Status:       ScrapeMediaStatusScrapeFailed,
		FailedReason: "temporary error",
	}
	if err := db.Db.Create(sm).Error; err != nil {
		t.Fatal(err)
	}

	sm.Scanned()
	if sm.Status != ScrapeMediaStatusScanned {
		t.Fatalf("sm.Status = %q, want %q", sm.Status, ScrapeMediaStatusScanned)
	}

	var saved ScrapeMediaFile
	if err := db.Db.First(&saved, sm.ID).Error; err != nil {
		t.Fatal(err)
	}
	if saved.Status != ScrapeMediaStatusScanned || saved.FailedReason != "" {
		t.Fatalf("saved = {Status:%q FailedReason:%q}, want Status=%q and empty FailedReason", saved.Status, saved.FailedReason, ScrapeMediaStatusScanned)
	}
}

func TestDecodeScrapeMediaFilesDeduplicatesRelationQueries(t *testing.T) {
	setupScrapeMediaModelTestDB(t)

	media := &Media{Name: "测试剧集", GenresJson: `[{"id":18,"name":"剧情"}]`}
	if err := db.Db.Create(media).Error; err != nil {
		t.Fatal(err)
	}
	season := &MediaSeason{MediaId: media.ID, SeasonNumber: 1, SeasonName: "第 1 季"}
	if err := db.Db.Create(season).Error; err != nil {
		t.Fatal(err)
	}
	ep1 := &MediaEpisode{MediaId: media.ID, MediaSeasonId: season.ID, EpisodeNumber: 1, EpisodeName: "第 1 集", PosterPath: "/s1e1.jpg"}
	ep2 := &MediaEpisode{MediaId: media.ID, MediaSeasonId: season.ID, EpisodeNumber: 2, EpisodeName: "第 2 集", PosterPath: "/s1e2.jpg"}
	if err := db.Db.Create([]*MediaEpisode{ep1, ep2}).Error; err != nil {
		t.Fatal(err)
	}

	sm1 := &ScrapeMediaFile{
		ScrapePathId:    1,
		MediaType:       MediaTypeTvShow,
		MediaId:         media.ID,
		MediaSeasonId:   season.ID,
		MediaEpisodeId:  ep1.ID,
		Name:            "E01",
		TvshowFilesJson: `[{"file_name":"tvshow.nfo","path":"/shows/tvshow.nfo"}]`,
		SeasonFilesJson: `[{"file_name":"season.nfo","path":"/shows/Season 01/season.nfo"}]`,
	}
	sm2 := &ScrapeMediaFile{
		ScrapePathId:    1,
		MediaType:       MediaTypeTvShow,
		MediaId:         media.ID,
		MediaSeasonId:   season.ID,
		MediaEpisodeId:  ep2.ID,
		Name:            "E02",
		TvshowFilesJson: `[{"file_name":"tvshow.nfo","path":"/shows/tvshow.nfo"}]`,
		SeasonFilesJson: `[{"file_name":"season.nfo","path":"/shows/Season 01/season.nfo"}]`,
	}

	var mediaInArgsLen int
	if err := db.Db.Callback().Query().After("gorm:query").Register("inspect_scrape_relation_in", func(tx *gorm.DB) {
		if tx.Statement.Table == "media" && len(tx.Statement.Vars) > 0 {
			mediaInArgsLen = len(tx.Statement.Vars)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove("inspect_scrape_relation_in") })

	got, err := decodeScrapeMediaFiles(t.Context(), []*ScrapeMediaFile{sm1, sm2})
	if err != nil {
		t.Fatalf("decodeScrapeMediaFiles failed: %v", err)
	}
	if mediaInArgsLen != 1 {
		t.Fatalf("expected deduplicated MediaId IN list len=1, got %d", mediaInArgsLen)
	}
	if got[0].Media == nil || got[1].Media == nil || got[0].Media.ID != media.ID || got[1].Media.ID != media.ID {
		t.Fatalf("expected both files to share decoded media: %+v %+v", got[0].Media, got[1].Media)
	}
	if len(got[0].Media.Genres) != 1 || got[0].Media.Genres[0].Name != "剧情" {
		t.Fatalf("expected decoded Media.Genres, got %+v", got[0].Media.Genres)
	}
	if got[0].MediaSeason == nil || got[1].MediaSeason == nil || got[0].MediaSeason.ID != season.ID {
		t.Fatalf("expected decoded MediaSeason on both rows")
	}
	if got[0].MediaEpisode == nil || got[0].MediaEpisode.EpisodeNumber != 1 || got[1].MediaEpisode == nil || got[1].MediaEpisode.EpisodeNumber != 2 {
		t.Fatalf("expected distinct decoded MediaEpisode: ep1=%+v ep2=%+v", got[0].MediaEpisode, got[1].MediaEpisode)
	}
	if len(got[0].TvshowFiles) != 1 || len(got[0].SeasonFiles) != 1 {
		t.Fatalf("expected TvshowFiles/SeasonFiles decoded: %+v %+v", got[0].TvshowFiles, got[0].SeasonFiles)
	}
}

func TestScrapeMediaFileReScrapePersistenceHelpers(t *testing.T) {
	setupScrapeMediaModelTestDB(t)

	media := &Media{Name: "旧剧集"}
	if err := db.Db.Create(media).Error; err != nil {
		t.Fatal(err)
	}
	ep1 := &ScrapeMediaFile{
		ScrapePathId: 1,
		MediaType:    MediaTypeTvShow,
		MediaId:      media.ID,
		BatchNo:      "b1",
		TvshowPathId: "tv-1",
		Name:         "新剧集",
		Year:         2024,
		TmdbId:       100,
		Status:       ScrapeMediaStatusRenamed,
	}
	ep2 := &ScrapeMediaFile{
		ScrapePathId: 1,
		MediaType:    MediaTypeTvShow,
		MediaId:      media.ID,
		BatchNo:      "b1",
		TvshowPathId: "tv-1",
		Name:         "旧剧集",
		Year:         2020,
		TmdbId:       50,
		Status:       ScrapeMediaStatusRenamed,
	}
	otherPath := &ScrapeMediaFile{
		ScrapePathId: 2,
		MediaType:    MediaTypeTvShow,
		BatchNo:      "b1",
		TvshowPathId: "tv-1",
		Name:         "其他目录剧集",
		Status:       ScrapeMediaStatusRenamed,
	}
	for _, rec := range []*ScrapeMediaFile{ep1, ep2, otherPath} {
		if err := db.Db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := ep1.ApplyReScrapeRollback(); err != nil {
		t.Fatalf("ApplyReScrapeRollback failed: %v", err)
	}
	var gotEp2, gotOther ScrapeMediaFile
	_ = db.Db.First(&gotEp2, ep2.ID).Error
	_ = db.Db.First(&gotOther, otherPath.ID).Error
	if gotEp2.Status != ScrapeMediaStatusRollbacking || gotEp2.TmdbId != 100 {
		t.Fatalf("同目录同剧集应标记为回滚中: %+v", gotEp2)
	}
	if gotOther.Status != ScrapeMediaStatusRenamed || gotOther.Name != "其他目录剧集" {
		t.Fatalf("不同 scrape_path_id 的剧集不应被修改: %+v", gotOther)
	}
}
