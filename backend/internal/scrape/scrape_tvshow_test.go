package scrape

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
	notificationmanager "qmediasync/internal/notification/manager"
	"qmediasync/internal/scrape/rename"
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

// 回归验证 §4.5 Bug #2：tvShowScrapeImpl.Rollback 完整恢复多季多集文件/字幕与目录，并安全清理 DB 记录。
func TestTvShowRollbackRestoresMultiSeasonEpisodesAndCleansDB(t *testing.T) {
	t.Run("Move模式多季多集顺序回滚", func(t *testing.T) {
		setupRenameTemplateTestDB(t)
		if err := db.Db.AutoMigrate(&models.MediaSeason{}, &models.MediaEpisode{}); err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		srcRoot := filepath.Join(root, "source")
		destRoot := filepath.Join(root, "dest")
		oldShowSrc := filepath.Join(srcRoot, "OldShow")
		oldS1Src := filepath.Join(oldShowSrc, "Season 1")
		oldS2Src := filepath.Join(oldShowSrc, "Season 2")
		destShow := filepath.Join(destRoot, "新剧集 (2024)")
		destS1 := filepath.Join(destShow, "Season 1")
		destS2 := filepath.Join(destShow, "Season 2")
		for _, dir := range []string{srcRoot, destS1, destS2} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		// 模拟已整理到目标位置的视频和外挂字幕文件
		s1e1Video := filepath.Join(destS1, "新剧集 - S01E01.mkv")
		s1e1Sub := filepath.Join(destS1, "新剧集 - S01E01.srt")
		s1e2Video := filepath.Join(destS1, "新剧集 - S01E02.mkv")
		s2e1Video := filepath.Join(destS2, "新剧集 - S02E01.mkv")
		for path, content := range map[string]string{
			s1e1Video: "video-s1e1",
			s1e1Sub:   "sub-s1e1",
			s1e2Video: "video-s1e2",
			s2e1Video: "video-s2e1",
		} {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		media := &models.Media{
			ScrapePathId: 1, MediaType: models.MediaTypeTvShow,
			Name: "新剧集", Year: 2024, TmdbId: 9527,
			Path: destShow, PathId: destShow, Status: models.MediaStatusRenamed,
		}
		if err := db.Db.Create(media).Error; err != nil {
			t.Fatal(err)
		}
		season1 := &models.MediaSeason{MediaId: media.ID, ScrapePathId: 1, SeasonNumber: 1, Path: destS1, PathId: destS1, Status: models.MediaStatusRenamed}
		season2 := &models.MediaSeason{MediaId: media.ID, ScrapePathId: 1, SeasonNumber: 2, Path: destS2, PathId: destS2, Status: models.MediaStatusRenamed}
		if err := db.Db.Create([]*models.MediaSeason{season1, season2}).Error; err != nil {
			t.Fatal(err)
		}
		ep1 := &models.MediaEpisode{
			MediaId: media.ID, MediaSeasonId: season1.ID, ScrapePathId: 1,
			SeasonNumber: 1, EpisodeNumber: 1,
			VideoFileId:      s1e1Video,
			VideoFileName:    "新剧集 - S01E01.mkv",
			SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{{FileName: "新剧集 - S01E01.srt", FileId: s1e1Sub, PickCode: s1e1Sub}}),
			Status:           models.MediaStatusRenamed,
		}
		ep2 := &models.MediaEpisode{
			MediaId: media.ID, MediaSeasonId: season1.ID, ScrapePathId: 1,
			SeasonNumber: 1, EpisodeNumber: 2,
			VideoFileId: s1e2Video, VideoFileName: "新剧集 - S01E02.mkv",
			Status: models.MediaStatusRenamed,
		}
		ep3 := &models.MediaEpisode{
			MediaId: media.ID, MediaSeasonId: season2.ID, ScrapePathId: 1,
			SeasonNumber: 2, EpisodeNumber: 1,
			VideoFileId: s2e1Video, VideoFileName: "新剧集 - S02E01.mkv",
			Status: models.MediaStatusRenamed,
		}
		if err := db.Db.Create([]*models.MediaEpisode{ep1, ep2, ep3}).Error; err != nil {
			t.Fatal(err)
		}

		makeFile := func(season *models.MediaSeason, ep *models.MediaEpisode, oldSeasonDir, videoName string) *models.ScrapeMediaFile {
			return &models.ScrapeMediaFile{
				ScrapePathId: 1, MediaType: models.MediaTypeTvShow, SourceType: models.SourceTypeLocal,
				ScrapeType: models.ScrapeTypeScrapeAndRename, RenameType: models.RenameTypeMove,
				SourcePath: srcRoot, SourcePathId: srcRoot, DestPath: destRoot, DestPathId: destRoot,
				MediaId: media.ID, MediaSeasonId: season.ID, MediaEpisodeId: ep.ID,
				Name: "正确剧名", Year: 2024, TmdbId: 9527, BatchNo: "b1",
				SeasonNumber: ep.SeasonNumber, EpisodeNumber: ep.EpisodeNumber,
				TvshowPath: oldShowSrc, TvshowPathId: oldShowSrc,
				Path: oldSeasonDir, PathId: oldSeasonDir,
				NewPathName: "新剧集 (2024)", NewSeasonPathName: fmt.Sprintf("Season %d", ep.SeasonNumber),
				VideoFilename: videoName, VideoExt: ".mkv",
				Status: models.ScrapeMediaStatusRollbacking,
			}
		}
		f1 := makeFile(season1, ep1, oldS1Src, "old-s01e01.mkv")
		f2 := makeFile(season1, ep2, oldS1Src, "old-s01e02.mkv")
		f3 := makeFile(season2, ep3, oldS2Src, "old-s02e01.mkv")
		if err := db.Db.Create([]*models.ScrapeMediaFile{f1, f2, f3}).Error; err != nil {
			t.Fatal(err)
		}

		sp := &models.ScrapePath{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow}
		impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{
			scrapePath: sp,
			ctx:        t.Context(),
			renameImpl: rename.NewRenameLocal(t.Context(), sp),
		}}

		// 模拟 synccron 批量先查出 f1/f2/f3 后逐条调用 Rollback（f2/f3 内存持有旧 TvshowPath/Path）。
		if err := impl.Rollback(f1); err != nil {
			t.Fatalf("回滚 S01E01 失败：%v", err)
		}
		// S01E02 尚未回滚，目标 Season 1 目录和剧目录不得提前删除！
		if !helpers.PathExists(s1e2Video) {
			t.Fatalf("回滚 S01E01 时不应提前删除 S01E02 目标视频：%s", s1e2Video)
		}
		if err := impl.Rollback(f2); err != nil {
			t.Fatalf("回滚 S01E02 失败：%v", err)
		}
		// Season 1 全部集回滚完成后应删除目标 Season 1，但保留 Season 2 和剧目录。
		if helpers.PathExists(destS1) {
			t.Fatalf("Season 1 全部回滚后应删除目标季目录：%s", destS1)
		}
		if !helpers.PathExists(s2e1Video) {
			t.Fatalf("Season 2 目标视频不应被提前删除：%s", s2e1Video)
		}
		if err := impl.Rollback(f3); err != nil {
			t.Fatalf("回滚 S02E01 失败：%v", err)
		}
		if helpers.PathExists(destShow) {
			t.Fatalf("整部剧全部回滚后应删除目标电视剧目录：%s", destShow)
		}

		// 验证视频和字幕均恢复到带新剧名+TMDB ID 的源目录树。
		rolledShowDir := filepath.Join(srcRoot, "正确剧名 (2024) {tmdbid-9527}")
		for wantPath, wantContent := range map[string]string{
			filepath.Join(rolledShowDir, "Season 1", "正确剧名 - S01E01.mkv"): "video-s1e1",
			filepath.Join(rolledShowDir, "Season 1", "正确剧名 - S01E01.srt"): "sub-s1e1",
			filepath.Join(rolledShowDir, "Season 1", "正确剧名 - S01E02.mkv"): "video-s1e2",
			filepath.Join(rolledShowDir, "Season 2", "正确剧名 - S02E01.mkv"): "video-s2e1",
		} {
			got, err := os.ReadFile(wantPath)
			if err != nil || string(got) != wantContent {
				t.Fatalf("回滚后文件 %s 内容不符：got=%q want=%q err=%v", wantPath, got, wantContent, err)
			}
		}

		// 验证 4 张表记录全部清理干净。
		for _, tbl := range []struct {
			name  string
			model any
		}{
			{"scrape_media_files", &models.ScrapeMediaFile{}},
			{"media_episodes", &models.MediaEpisode{}},
			{"media_seasons", &models.MediaSeason{}},
			{"media", &models.Media{}},
		} {
			var cnt int64
			if err := db.Db.Model(tbl.model).Count(&cnt).Error; err != nil || cnt != 0 {
				t.Fatalf("回滚完成后 %s 表残留 %d 条记录，err=%v", tbl.name, cnt, err)
			}
		}
	})

	t.Run("OnlyScrape模式删除已上传元数据并保留原视频", func(t *testing.T) {
		setupRenameTemplateTestDB(t)
		if err := db.Db.AutoMigrate(&models.MediaSeason{}, &models.MediaEpisode{}); err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		showDir := filepath.Join(root, "ShowOnly")
		seasonDir := filepath.Join(showDir, "Season 1")
		if err := os.MkdirAll(seasonDir, 0o755); err != nil {
			t.Fatal(err)
		}
		videoPath := filepath.Join(seasonDir, "ep01.mkv")
		tvNfo := filepath.Join(showDir, "tvshow.nfo")
		seasonPoster := filepath.Join(showDir, "season01-poster.jpg")
		seasonNfo := filepath.Join(seasonDir, "season.nfo")
		epNfo := filepath.Join(seasonDir, "ep01.nfo")
		epPoster := filepath.Join(seasonDir, "ep01.jpg")
		for _, p := range []string{videoPath, tvNfo, seasonPoster, seasonNfo, epNfo, epPoster} {
			if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		media := &models.Media{ScrapePathId: 1, MediaType: models.MediaTypeTvShow, Name: "ShowOnly", Status: models.MediaStatusRenamed}
		_ = db.Db.Create(media).Error
		season := &models.MediaSeason{MediaId: media.ID, SeasonNumber: 1, Status: models.MediaStatusRenamed}
		_ = db.Db.Create(season).Error
		ep := &models.MediaEpisode{MediaId: media.ID, MediaSeasonId: season.ID, SeasonNumber: 1, EpisodeNumber: 1, Status: models.MediaStatusRenamed}
		_ = db.Db.Create(ep).Error
		file := &models.ScrapeMediaFile{
			ScrapePathId: 1, MediaType: models.MediaTypeTvShow, SourceType: models.SourceTypeLocal,
			ScrapeType: models.ScrapeTypeOnly, RenameType: models.RenameTypeSame,
			SourcePath: root, SourcePathId: root, DestPath: root, DestPathId: root,
			MediaId: media.ID, MediaSeasonId: season.ID, MediaEpisodeId: ep.ID,
			Name: "ShowOnly", Year: 2024, TmdbId: 12, BatchNo: "b-only",
			SeasonNumber: 1, EpisodeNumber: 1,
			TvshowPath: showDir, TvshowPathId: showDir,
			Path: seasonDir, PathId: seasonDir,
			VideoFilename: "ep01.mkv", VideoExt: ".mkv", NewVideoBaseName: "ep01",
			Status: models.ScrapeMediaStatusRollbacking,
		}
		_ = db.Db.Create(file).Error
		sp := &models.ScrapePath{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow}
		impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{
			scrapePath: sp, ctx: t.Context(), renameImpl: rename.NewRenameLocal(t.Context(), sp),
		}}

		if err := impl.Rollback(file); err != nil {
			t.Fatalf("OnlyScrape Rollback failed: %v", err)
		}
		for _, deleted := range []string{tvNfo, seasonPoster, seasonNfo, epNfo, epPoster} {
			if helpers.PathExists(deleted) {
				t.Fatalf("仅刮削回滚应删除元数据文件：%s", deleted)
			}
		}
		if !helpers.PathExists(videoPath) {
			t.Fatalf("仅刮削回滚不得删除原视频文件：%s", videoPath)
		}
	})

	t.Run("缺少关联记录时返回明确错误不panic", func(t *testing.T) {
		setupRenameTemplateTestDB(t)
		sp := &models.ScrapePath{SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeTvShow}
		impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{
			scrapePath: sp, ctx: t.Context(), renameImpl: rename.NewRenameLocal(t.Context(), sp),
		}}
		if err := impl.Rollback(nil); err == nil {
			t.Fatal("nil mediaFile 应返回错误")
		}
		if err := impl.Rollback(&models.ScrapeMediaFile{Name: "MissingMedia"}); err == nil {
			t.Fatal("缺失 Media 关联时应返回错误")
		}
	})
}

type concurrentSourceRemover struct {
	renameImpl
	calls atomic.Int32
}

func (r *concurrentSourceRemover) RemoveMediaSourcePath(*models.ScrapeMediaFile, *models.ScrapePath) error {
	r.calls.Add(1)
	return nil
}

// 回归验证 §4.5 Bug #7：多集并发调用 FinishEpisode 时，整剧完成通知与源目录删除均严格执行且仅执行一次，无竞态。
func TestFinishEpisodeConcurrencyGuardSingleFinalize(t *testing.T) {
	setupTemporarySyncRecordTestDB(t)
	sqlDB, err := db.Db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := db.Db.AutoMigrate(
		&models.ScrapeMediaFile{},
		&notification.NotificationChannel{},
		&notification.NotificationRule{},
		&notification.TelegramChannelConfig{},
	); err != nil {
		t.Fatal(err)
	}

	channel := notification.NotificationChannel{ChannelType: "telegram", IsEnabled: true}
	if err := db.Db.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{
		&notification.TelegramChannelConfig{ChannelID: channel.ID},
		&notification.NotificationRule{ChannelID: channel.ID, EventType: string(notification.ScrapeFinished), IsEnabled: true},
	} {
		if err := db.Db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	recorder := &scrapeNotificationRecorder{}
	manager := notificationmanager.NewEnhancedNotificationManager(db.Db, nil, notificationmanager.ChannelFactory{
		Telegram: func(*notification.TelegramChannelConfig, string) (notificationmanager.ChannelHandler, error) {
			return recorder, nil
		},
	})
	if err := manager.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	oldManager := notificationmanager.GlobalEnhancedNotificationManager
	notificationmanager.GlobalEnhancedNotificationManager = manager
	t.Cleanup(func() {
		_ = manager.StopAllContext(context.Background())
		notificationmanager.GlobalEnhancedNotificationManager = oldManager
	})

	const episodeCount = 12
	episodes := make([]*models.ScrapeMediaFile, 0, episodeCount)
	for i := range episodeCount {
		seasonNo := 1
		epNo := i + 1
		if i >= 6 {
			seasonNo = 2
			epNo = i - 5
		}
		ep := &models.ScrapeMediaFile{
			ScrapePathId:  1,
			MediaType:     models.MediaTypeTvShow,
			SourceType:    models.SourceTypeLocal,
			ScrapeType:    models.ScrapeTypeScrapeAndRename,
			RenameType:    models.RenameTypeMove,
			MediaId:       77,
			TmdbId:        7700,
			BatchNo:       "concurrent-batch",
			Name:          "并发剧集",
			CategoryName:  "欧美剧",
			Resolution:    "1080p",
			SeasonNumber:  seasonNo,
			EpisodeNumber: epNo,
			Status:        models.ScrapeMediaStatusRenaming,
			Media:         &models.Media{Year: 2025, PosterPath: "https://example.invalid/p.jpg"},
		}
		if err := db.Db.Create(ep).Error; err != nil {
			t.Fatal(err)
		}
		episodes = append(episodes, ep)
	}

	remover := &concurrentSourceRemover{}
	impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{
		scrapePath: &models.ScrapePath{BaseModel: models.BaseModel{ID: 1}},
		renameImpl: remover,
	}}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, ep := range episodes {
		wg.Go(func() {
			<-start
			impl.FinishEpisode(ep)
		})
	}
	close(start)
	wg.Wait()

	if err := manager.StopAllContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	notices := recorder.snapshot()
	if len(notices) != 1 {
		t.Fatalf("并发 FinishEpisode 应且仅应发送 1 次完成通知，实际 %d 次", len(notices))
	}
	if notices[0].ScrapeResult == nil || notices[0].ScrapeResult.Episodes != "S01E01-06, S02E01-06" {
		t.Fatalf("季集汇总不符或未按季排序：%+v", notices[0].ScrapeResult)
	}
	if got := remover.calls.Load(); got != 1 {
		t.Fatalf("并发 FinishEpisode 应且仅应调用 1 次 RemoveMediaSourcePath，实际 %d 次", got)
	}
}

type recordingRollbackRenamer struct {
	renameImpl
	moved   []models.MoveNewFileToSourceFile
	renamed [][2]string
}

func (r *recordingRollbackRenamer) MoveFiles(f models.MoveNewFileToSourceFile) error {
	r.moved = append(r.moved, f)
	return nil
}

func (r *recordingRollbackRenamer) Rename(fileID, newName string) error {
	r.renamed = append(r.renamed, [2]string{fileID, newName})
	return nil
}

func (r *recordingRollbackRenamer) InspectDir(string, string) (bool, bool, error) {
	return false, false, nil
}

func (r *recordingRollbackRenamer) DeleteDir(string, string) error {
	return nil
}

// 回归验证 B-m4：115 剧集单集回滚时 MoveNewFileToSourceFile.FileFullPath 必须拼接真实文件名，而不是数字 CID。
func TestRollbackEpisode115UsesActualFilenameForFileFullPath(t *testing.T) {
	setupRenameTemplateTestDB(t)
	if err := db.Db.AutoMigrate(&models.MediaSeason{}, &models.MediaEpisode{}); err != nil {
		t.Fatal(err)
	}

	targetDir := "/source/OldShow/Season 1"
	cases := []struct {
		name             string
		epVideoFileName  string
		newVideoBaseName string
		wantVideoFull    string
	}{
		{
			name:             "优先使用MediaEpisode.VideoFileName",
			epVideoFileName:  "新剧集 - S01E01.mkv",
			newVideoBaseName: "备用名 - S01E01",
			wantVideoFull:    targetDir + "/新剧集 - S01E01.mkv",
		},
		{
			name:             "回退至NewVideoBaseName加扩展名",
			epVideoFileName:  "",
			newVideoBaseName: "备用名 - S01E01",
			wantVideoFull:    targetDir + "/备用名 - S01E01.mkv",
		},
		{
			name:             "两者均为空时兜底destVideoID",
			epVideoFileName:  "",
			newVideoBaseName: "",
			wantVideoFull:    targetDir + "/115999001",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ep := &models.MediaEpisode{
				SeasonNumber:  1,
				EpisodeNumber: 1,
				VideoFileId:   "115999001",
				VideoFileName: tc.epVideoFileName,
				SubtitleFileJson: helpers.JsonString([]*models.MediaMetaFiles{
					{FileName: "新剧集 - S01E01.zh.srt", FileId: "115888001"},
				}),
			}
			if err := db.Db.Create(ep).Error; err != nil {
				t.Fatal(err)
			}
			mf := &models.ScrapeMediaFile{
				ScrapePathId:     1,
				MediaType:        models.MediaTypeTvShow,
				SourceType:       models.SourceType115,
				ScrapeType:       models.ScrapeTypeScrapeAndRename,
				RenameType:       models.RenameTypeMove,
				Name:             "正确剧名",
				Year:             2024,
				SeasonNumber:     1,
				EpisodeNumber:    1,
				TvshowPath:       "/source/OldShow",
				TvshowPathId:     "cid-show",
				Path:             targetDir,
				PathId:           "cid-season-1",
				VideoFilename:    "old-ep01.mkv",
				VideoExt:         ".mkv",
				NewVideoBaseName: tc.newVideoBaseName,
				MediaEpisodeId:   ep.ID,
				MediaEpisode:     ep,
			}
			if err := db.Db.Create(mf).Error; err != nil {
				t.Fatal(err)
			}

			recorder := &recordingRollbackRenamer{}
			impl := &tvShowScrapeImpl{ScrapeBase: ScrapeBase{
				scrapePath: &models.ScrapePath{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceType115},
				ctx:        t.Context(),
				renameImpl: recorder,
			}}
			if err := impl.RollbackEpisode(mf); err != nil {
				t.Fatalf("RollbackEpisode 失败：%v", err)
			}
			if len(recorder.moved) != 2 {
				t.Fatalf("期望移动 1 个字幕 + 1 个视频，实际 %d：%+v", len(recorder.moved), recorder.moved)
			}
			if wantSub := targetDir + "/新剧集 - S01E01.zh.srt"; recorder.moved[0].FileFullPath != wantSub {
				t.Fatalf("115 字幕回滚 FileFullPath = %q，期望 %q", recorder.moved[0].FileFullPath, wantSub)
			}
			if recorder.moved[1].FileId != "115999001" || recorder.moved[1].FileFullPath != tc.wantVideoFull {
				t.Fatalf("115 视频回滚 MoveFiles 参数异常：got=%+v wantFileFullPath=%q", recorder.moved[1], tc.wantVideoFull)
			}
		})
	}
}
