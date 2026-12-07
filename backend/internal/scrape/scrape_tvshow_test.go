package scrape

import (
	"testing"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func setupTvshowSQLTestDB(t *testing.T) *tvShowScrapeImpl {
	t.Helper()
	setupTemporarySyncRecordTestDB(t)
	if err := db.Db.AutoMigrate(&models.ScrapeMediaFile{}); err != nil {
		t.Fatal(err)
	}
	return &tvShowScrapeImpl{}
}

func TestTvshowAndSeasonBatchUpdatesScopeAndStatus(t *testing.T) {
	impl := setupTvshowSQLTestDB(t)

	targetS1E1 := &models.ScrapeMediaFile{
		ScrapePathId: 1,
		TvshowPath:   "/media/ShowA",
		TvshowPathId: "",
		BatchNo:      "b1",
		SeasonNumber: 1,
		Name:         "ShowA",
		Status:       models.ScrapeMediaStatusScraping,
	}
	targetS1E2 := &models.ScrapeMediaFile{
		ScrapePathId: 1,
		TvshowPath:   "/media/ShowA",
		TvshowPathId: "",
		BatchNo:      "b1",
		SeasonNumber: 1,
		Name:         "ShowA",
		Status:       models.ScrapeMediaStatusScraping,
	}
	targetS2E1 := &models.ScrapeMediaFile{
		ScrapePathId: 1,
		TvshowPath:   "/media/ShowA",
		TvshowPathId: "",
		BatchNo:      "b1",
		SeasonNumber: 2,
		Name:         "ShowA",
		Status:       models.ScrapeMediaStatusScraping,
	}
	otherShow := &models.ScrapeMediaFile{
		ScrapePathId: 1,
		TvshowPath:   "/media/ShowB",
		TvshowPathId: "",
		BatchNo:      "b1",
		SeasonNumber: 1,
		Name:         "ShowB",
		Status:       models.ScrapeMediaStatusScraping,
	}
	otherScrapePath := &models.ScrapeMediaFile{
		ScrapePathId: 2,
		TvshowPath:   "/media/ShowA",
		TvshowPathId: "",
		BatchNo:      "b1",
		SeasonNumber: 1,
		Name:         "ShowA-OtherPath",
		Status:       models.ScrapeMediaStatusScraping,
	}

	for _, rec := range []*models.ScrapeMediaFile{targetS1E1, targetS1E2, targetS2E1, otherShow, otherScrapePath} {
		if err := db.Db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	// UpdateNewPathIdToAllEpisode 按 tvshow_path 和 scrape_path_id 更新
	targetS1E1.NewPathId = "new-dir-1"
	if err := impl.UpdateNewPathIdToAllEpisode(targetS1E1); err != nil {
		t.Fatalf("UpdateNewPathIdToAllEpisode failed: %v", err)
	}
	var gotS1E2, gotOtherShow, gotOtherPath models.ScrapeMediaFile
	_ = db.Db.First(&gotS1E2, targetS1E2.ID).Error
	_ = db.Db.First(&gotOtherShow, otherShow.ID).Error
	_ = db.Db.First(&gotOtherPath, otherScrapePath.ID).Error
	if gotS1E2.NewPathId != "new-dir-1" {
		t.Fatalf("同剧集 NewPathId 未更新: %+v", gotS1E2)
	}
	if gotOtherShow.NewPathId != "" || gotOtherPath.NewPathId != "" {
		t.Fatalf("无关剧集或目录 NewPathId 不应被更新: otherShow=%q otherPath=%q", gotOtherShow.NewPathId, gotOtherPath.NewPathId)
	}

	// ScrapeFailedAllEpisodeBySeason 仅标记该季为 ScrapeFailed
	if err := impl.ScrapeFailedAllEpisodeBySeason(targetS1E1, "season scrape err"); err != nil {
		t.Fatalf("ScrapeFailedAllEpisodeBySeason failed: %v", err)
	}
	var gotS2E1 models.ScrapeMediaFile
	_ = db.Db.First(&gotS1E2, targetS1E2.ID).Error
	_ = db.Db.First(&gotS2E1, targetS2E1.ID).Error
	_ = db.Db.First(&gotOtherShow, otherShow.ID).Error
	_ = db.Db.First(&gotOtherPath, otherScrapePath.ID).Error
	if gotS1E2.Status != models.ScrapeMediaStatusScrapeFailed || gotS1E2.FailedReason != "season scrape err" {
		t.Fatalf("同季集状态应为 ScrapeFailed: %+v", gotS1E2)
	}
	if gotS2E1.Status != models.ScrapeMediaStatusScraping {
		t.Fatalf("不同季不应受影响: %+v", gotS2E1)
	}
	if gotOtherShow.Status != models.ScrapeMediaStatusScraping || gotOtherPath.Status != models.ScrapeMediaStatusScraping {
		t.Fatalf("其他剧集或目录不应受影响: otherShow=%s otherPath=%s", gotOtherShow.Status, gotOtherPath.Status)
	}

	// RenamedFailedAllEdpisodeBySeason 标记该季为 RenameFailed（而非 ScrapeFailed）
	impl.RenamedFailedAllEdpisodeBySeason(targetS1E1, "season rename err")
	_ = db.Db.First(&gotS1E2, targetS1E2.ID).Error
	_ = db.Db.First(&gotS2E1, targetS2E1.ID).Error
	if gotS1E2.Status != models.ScrapeMediaStatusRenameFailed || gotS1E2.FailedReason != "season rename err" {
		t.Fatalf("同季集状态应为 RenameFailed，实际: %+v", gotS1E2)
	}
	if gotS2E1.Status != models.ScrapeMediaStatusScraping {
		t.Fatalf("不同季不应受影响: %+v", gotS2E1)
	}

	// ScrapeFailedAllEdpisode 标记整部剧所有季为 ScrapeFailed，且隔离 scrape_path_id 与 tvshow_path
	if err := impl.ScrapeFailedAllEdpisode(targetS1E1, "show scrape err"); err != nil {
		t.Fatalf("ScrapeFailedAllEdpisode failed: %v", err)
	}
	_ = db.Db.First(&gotS1E2, targetS1E2.ID).Error
	_ = db.Db.First(&gotS2E1, targetS2E1.ID).Error
	_ = db.Db.First(&gotOtherShow, otherShow.ID).Error
	_ = db.Db.First(&gotOtherPath, otherScrapePath.ID).Error
	if gotS1E2.Status != models.ScrapeMediaStatusScrapeFailed || gotS2E1.Status != models.ScrapeMediaStatusScrapeFailed {
		t.Fatalf("整部剧集状态应为 ScrapeFailed: s1e2=%s s2e1=%s", gotS1E2.Status, gotS2E1.Status)
	}
	if gotOtherShow.Status != models.ScrapeMediaStatusScraping || gotOtherPath.Status != models.ScrapeMediaStatusScraping {
		t.Fatalf("其他剧集或目录不应受影响: otherShow=%s otherPath=%s", gotOtherShow.Status, gotOtherPath.Status)
	}

	// RenamedFailedAllEdpisode 标记整部剧所有季为 RenameFailed，且隔离 scrape_path_id 与 tvshow_path
	if err := impl.RenamedFailedAllEdpisode(targetS1E1, "show rename err"); err != nil {
		t.Fatalf("RenamedFailedAllEdpisode failed: %v", err)
	}
	_ = db.Db.First(&gotS1E2, targetS1E2.ID).Error
	_ = db.Db.First(&gotS2E1, targetS2E1.ID).Error
	_ = db.Db.First(&gotOtherShow, otherShow.ID).Error
	_ = db.Db.First(&gotOtherPath, otherScrapePath.ID).Error
	if gotS1E2.Status != models.ScrapeMediaStatusRenameFailed || gotS2E1.Status != models.ScrapeMediaStatusRenameFailed {
		t.Fatalf("整部剧集状态应为 RenameFailed: s1e2=%s s2e1=%s", gotS1E2.Status, gotS2E1.Status)
	}
	if gotOtherShow.Status != models.ScrapeMediaStatusScraping || gotOtherPath.Status != models.ScrapeMediaStatusScraping {
		t.Fatalf("其他剧集或目录不应受影响: otherShow=%s otherPath=%s", gotOtherShow.Status, gotOtherPath.Status)
	}
}
