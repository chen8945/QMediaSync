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

func setupCascadeCleanupTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	originalDB := db.Db
	originalLogger := helpers.AppLogger
	t.Cleanup(func() {
		db.Db = originalDB
		helpers.AppLogger = originalLogger
	})

	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatalf("获取底层连接失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := conn.AutoMigrate(
		&ScrapePath{},
		&ScrapePathCategory{},
		&ScrapeStrmPath{},
		&SyncPathScrapePath{},
		&ScrapeMediaFile{},
		&Media{},
		&MediaSeason{},
		&MediaEpisode{},
		&SyncPath{},
		&SyncFile{},
		&SyncRootEvidence{},
		&SyncPathIdempotencyRecord{},
		&DirectoryUploadRule{},
		&DirectoryUploadProcessedFile{},
		&DbUploadTask{},
		&EmbyLibrarySyncPath{},
		&EmbyMediaSyncFile{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	db.Db = conn
	return conn
}

func TestClearFailedScrapeRecordsEmptySliceAndNoMatchSafe(t *testing.T) {
	conn := setupCascadeCleanupTestDB(t)

	// 无任何失败记录时传入空切片不得触发 WHERE id IN () 错误。
	if err := ClearFailedScrapeRecords(nil); err != nil {
		t.Fatalf("空库调用 ClearFailedScrapeRecords(nil) 失败: %v", err)
	}
	if err := ClearFailedScrapeRecords([]uint{}); err != nil {
		t.Fatalf("空库调用 ClearFailedScrapeRecords([]) 失败: %v", err)
	}
	// 指定不存在的 ID 时同样安全短路。
	if err := ClearFailedScrapeRecords([]uint{9999}); err != nil {
		t.Fatalf("调用 ClearFailedScrapeRecords([9999]) 失败: %v", err)
	}
	var count int64
	if err := conn.Model(&ScrapeMediaFile{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("空库计数异常: count=%d err=%v", count, err)
	}
}

func TestClearFailedScrapeRecordsPreservesSharedTVMetadata(t *testing.T) {
	conn := setupCascadeCleanupTestDB(t)

	tvMedia := &Media{ScrapePathId: 1, MediaType: MediaTypeTvShow, Name: "Shared Show", TmdbId: 1001}
	if err := conn.Create(tvMedia).Error; err != nil {
		t.Fatal(err)
	}
	season1 := &MediaSeason{ScrapePathId: 1, MediaId: tvMedia.ID, SeasonNumber: 1}
	season2 := &MediaSeason{ScrapePathId: 1, MediaId: tvMedia.ID, SeasonNumber: 2}
	if err := conn.Create(season1).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(season2).Error; err != nil {
		t.Fatal(err)
	}
	ep1 := &MediaEpisode{ScrapePathId: 1, MediaId: tvMedia.ID, MediaSeasonId: season1.ID, SeasonNumber: 1, EpisodeNumber: 1}
	ep2 := &MediaEpisode{ScrapePathId: 1, MediaId: tvMedia.ID, MediaSeasonId: season1.ID, SeasonNumber: 1, EpisodeNumber: 2}
	ep3 := &MediaEpisode{ScrapePathId: 1, MediaId: tvMedia.ID, MediaSeasonId: season2.ID, SeasonNumber: 2, EpisodeNumber: 1}
	for _, ep := range []*MediaEpisode{ep1, ep2, ep3} {
		if err := conn.Create(ep).Error; err != nil {
			t.Fatal(err)
		}
	}

	soloMovie := &Media{ScrapePathId: 1, MediaType: MediaTypeMovie, Name: "Failed Movie", TmdbId: 2002}
	if err := conn.Create(soloMovie).Error; err != nil {
		t.Fatal(err)
	}

	// 同季另一集成功、另一季唯一一集失败、以及独立失败电影。
	failedEp1 := &ScrapeMediaFile{
		ScrapePathId:   1,
		MediaType:      MediaTypeTvShow,
		MediaId:        tvMedia.ID,
		MediaSeasonId:  season1.ID,
		MediaEpisodeId: ep1.ID,
		Status:         ScrapeMediaStatusScrapeFailed,
	}
	succeededEp2 := &ScrapeMediaFile{
		ScrapePathId:   1,
		MediaType:      MediaTypeTvShow,
		MediaId:        tvMedia.ID,
		MediaSeasonId:  season1.ID,
		MediaEpisodeId: ep2.ID,
		Status:         ScrapeMediaStatusRenamed,
	}
	failedEp3 := &ScrapeMediaFile{
		ScrapePathId:   1,
		MediaType:      MediaTypeTvShow,
		MediaId:        tvMedia.ID,
		MediaSeasonId:  season2.ID,
		MediaEpisodeId: ep3.ID,
		Status:         ScrapeMediaStatusScrapeFailed,
	}
	failedMovie := &ScrapeMediaFile{
		ScrapePathId: 1,
		MediaType:    MediaTypeMovie,
		MediaId:      soloMovie.ID,
		Status:       ScrapeMediaStatusScrapeFailed,
	}
	for _, file := range []*ScrapeMediaFile{failedEp1, succeededEp2, failedEp3, failedMovie} {
		if err := conn.Create(file).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := ClearFailedScrapeRecords(nil); err != nil {
		t.Fatalf("ClearFailedScrapeRecords 失败: %v", err)
	}

	// 成功集及其共享的 Media、Season1、Ep2 必须完整保留。
	var count int64
	if err := conn.Model(&ScrapeMediaFile{}).Where("id = ?", succeededEp2.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("成功刮削记录应保留: count=%d err=%v", count, err)
	}
	if err := conn.Model(&Media{}).Where("id = ?", tvMedia.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("被其他集共享的 Media 不应被删除: count=%d err=%v", count, err)
	}
	if err := conn.Model(&MediaSeason{}).Where("id = ?", season1.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("仍被成功集引用的 MediaSeason 不应被删除: count=%d err=%v", count, err)
	}
	if err := conn.Model(&MediaEpisode{}).Where("id = ?", ep2.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("成功集对应的 MediaEpisode 不应被删除: count=%d err=%v", count, err)
	}

	// 不再被引用的 Ep1、Ep3、Season2、独立电影 Media 应被清理。
	if err := conn.Model(&MediaEpisode{}).Where("id IN ?", []uint{ep1.ID, ep3.ID}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("无引用的 MediaEpisode 应被清理: count=%d err=%v", count, err)
	}
	if err := conn.Model(&MediaSeason{}).Where("id = ?", season2.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("无引用的 Season2 应被清理: count=%d err=%v", count, err)
	}
	if err := conn.Model(&Media{}).Where("id = ?", soloMovie.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("无引用的独立电影 Media 应被清理: count=%d err=%v", count, err)
	}
}

func TestDeleteScrapePathWithDBCascadesAllStatusesAndPreservesSharedMetadata(t *testing.T) {
	conn := setupCascadeCleanupTestDB(t)

	deletedPath := &ScrapePath{SourceType: SourceTypeLocal, MediaType: MediaTypeTvShow, SourcePath: "/src/deleted"}
	keptPath := &ScrapePath{SourceType: SourceTypeLocal, MediaType: MediaTypeTvShow, SourcePath: "/src/kept"}
	if err := conn.Create(deletedPath).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(keptPath).Error; err != nil {
		t.Fatal(err)
	}

	// 关联表数据：deletedPath 的应被删除，keptPath 的应保留。
	if err := conn.Create(&ScrapePathCategory{ScrapePathId: deletedPath.ID, CategoryId: 1, FileId: "/cat/1"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&ScrapePathCategory{ScrapePathId: keptPath.ID, CategoryId: 1, FileId: "/cat/2"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&ScrapeStrmPath{ScrapePathID: deletedPath.ID, StrmPathID: 10}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&ScrapeStrmPath{ScrapePathID: keptPath.ID, StrmPathID: 10}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&SyncPathScrapePath{SyncPathId: 10, ScrapePathId: deletedPath.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&SyncPathScrapePath{SyncPathId: 10, ScrapePathId: keptPath.ID}).Error; err != nil {
		t.Fatal(err)
	}

	exclusiveMedia := &Media{ScrapePathId: deletedPath.ID, MediaType: MediaTypeTvShow, Name: "Exclusive Show"}
	sharedMedia := &Media{ScrapePathId: deletedPath.ID, MediaType: MediaTypeTvShow, Name: "Cross Path Shared Show"}
	if err := conn.Create(exclusiveMedia).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(sharedMedia).Error; err != nil {
		t.Fatal(err)
	}
	exclusiveSeason := &MediaSeason{ScrapePathId: deletedPath.ID, MediaId: exclusiveMedia.ID, SeasonNumber: 1}
	sharedSeason := &MediaSeason{ScrapePathId: deletedPath.ID, MediaId: sharedMedia.ID, SeasonNumber: 1}
	if err := conn.Create(exclusiveSeason).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(sharedSeason).Error; err != nil {
		t.Fatal(err)
	}
	exclusiveEp := &MediaEpisode{ScrapePathId: deletedPath.ID, MediaId: exclusiveMedia.ID, MediaSeasonId: exclusiveSeason.ID, SeasonNumber: 1, EpisodeNumber: 1}
	sharedEp := &MediaEpisode{ScrapePathId: deletedPath.ID, MediaId: sharedMedia.ID, MediaSeasonId: sharedSeason.ID, SeasonNumber: 1, EpisodeNumber: 1}
	if err := conn.Create(exclusiveEp).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(sharedEp).Error; err != nil {
		t.Fatal(err)
	}

	// deletedPath 覆盖全部常见状态（含 renamed/rename_failed/ignore/renaming/rollbacking）。
	for _, status := range []ScrapeMediaStatus{
		ScrapeMediaStatusScanned,
		ScrapeMediaStatusScrapeFailed,
		ScrapeMediaStatusRenamed,
		ScrapeMediaStatusRenameFailed,
		ScrapeMediaStatusIgnore,
		ScrapeMediaStatusRenaming,
		ScrapeMediaStatusRollbacking,
	} {
		if err := conn.Create(&ScrapeMediaFile{
			ScrapePathId:   deletedPath.ID,
			MediaType:      MediaTypeTvShow,
			MediaId:        exclusiveMedia.ID,
			MediaSeasonId:  exclusiveSeason.ID,
			MediaEpisodeId: exclusiveEp.ID,
			Status:         status,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	// deletedPath 与 keptPath 共同引用 sharedMedia/sharedSeason/sharedEp。
	if err := conn.Create(&ScrapeMediaFile{
		ScrapePathId:   deletedPath.ID,
		MediaType:      MediaTypeTvShow,
		MediaId:        sharedMedia.ID,
		MediaSeasonId:  sharedSeason.ID,
		MediaEpisodeId: sharedEp.ID,
		Status:         ScrapeMediaStatusRenamed,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&ScrapeMediaFile{
		ScrapePathId:   keptPath.ID,
		MediaType:      MediaTypeTvShow,
		MediaId:        sharedMedia.ID,
		MediaSeasonId:  sharedSeason.ID,
		MediaEpisodeId: sharedEp.ID,
		Status:         ScrapeMediaStatusRenamed,
	}).Error; err != nil {
		t.Fatal(err)
	}

	if err := DeleteScrapePathWithDB(conn, deletedPath.ID); err != nil {
		t.Fatalf("DeleteScrapePathWithDB 失败: %v", err)
	}

	var count int64
	if err := conn.Model(&ScrapeMediaFile{}).Where("scrape_path_id = ?", deletedPath.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("已删刮削目录下所有状态 ScrapeMediaFile 均应级联删除: count=%d err=%v", count, err)
	}
	if err := conn.Model(&ScrapePathCategory{}).Where("scrape_path_id = ?", deletedPath.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("ScrapePathCategory 应级联删除: count=%d err=%v", count, err)
	}
	if err := conn.Model(&ScrapeStrmPath{}).Where("scrape_path_id = ?", deletedPath.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("ScrapeStrmPath 应级联删除: count=%d err=%v", count, err)
	}
	if err := conn.Model(&SyncPathScrapePath{}).Where("scrape_path_id = ?", deletedPath.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("SyncPathScrapePath 应级联删除: count=%d err=%v", count, err)
	}
	if err := conn.Model(&Media{}).Where("id = ?", exclusiveMedia.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("独占 Media 应被清理: count=%d err=%v", count, err)
	}
	if err := conn.Model(&MediaSeason{}).Where("id = ?", exclusiveSeason.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("独占 MediaSeason 应被清理: count=%d err=%v", count, err)
	}
	if err := conn.Model(&MediaEpisode{}).Where("id = ?", exclusiveEp.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("独占 MediaEpisode 应被清理: count=%d err=%v", count, err)
	}

	// keptPath 及其共享元数据必须完好保留。
	if err := conn.Model(&ScrapeStrmPath{}).Where("scrape_path_id = ?", keptPath.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("其他刮削目录 ScrapeStrmPath 不应受影响: count=%d err=%v", count, err)
	}
	if err := conn.Model(&SyncPathScrapePath{}).Where("scrape_path_id = ?", keptPath.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("其他刮削目录 SyncPathScrapePath 不应受影响: count=%d err=%v", count, err)
	}
	if err := conn.Model(&Media{}).Where("id = ?", sharedMedia.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("仍被其他刮削目录引用的 Media 必须保留: count=%d err=%v", count, err)
	}
	if err := conn.Model(&MediaSeason{}).Where("id = ?", sharedSeason.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("仍被其他刮削目录引用的 MediaSeason 必须保留: count=%d err=%v", count, err)
	}
	if err := conn.Model(&MediaEpisode{}).Where("id = ?", sharedEp.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("仍被其他刮削目录引用的 MediaEpisode 必须保留: count=%d err=%v", count, err)
	}
}

func TestDeleteSyncPathWithCommitCascadesAllRelations(t *testing.T) {
	conn := setupCascadeCleanupTestDB(t)

	deletedSP := &SyncPath{
		SourceType: SourceType115,
		AccountId:  1,
		BaseCid:    "cid-delete",
		LocalPath:  t.TempDir(),
		RemotePath: "/remote/delete",
	}
	keptSP := &SyncPath{
		SourceType: SourceType115,
		AccountId:  1,
		BaseCid:    "cid-keep",
		LocalPath:  t.TempDir(),
		RemotePath: "/remote/keep",
	}
	if err := conn.Create(deletedSP).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(keptSP).Error; err != nil {
		t.Fatal(err)
	}

	for _, sp := range []*SyncPath{deletedSP, keptSP} {
		if err := conn.Create(&SyncRootEvidence{
			SyncPathID:      sp.ID,
			SourceType:      SourceType115,
			AccountID:       1,
			AccountIdentity: "acct-1",
			RootFileID:      sp.BaseCid,
			RootPath:        sp.RemotePath,
			AncestorsJSON:   "[]",
			ObservedAt:      100,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&SyncPathScrapePath{SyncPathId: sp.ID, ScrapePathId: 5}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&ScrapeStrmPath{ScrapePathID: 5, StrmPathID: sp.ID}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&SyncPathIdempotencyRecord{KeyHash: "hash-" + sp.BaseCid, SyncPathId: sp.ID, Status: "completed"}).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := DeleteSyncPathWithCommit(t.Context(), deletedSP.ID, nil); err != nil {
		t.Fatalf("DeleteSyncPathWithCommit 失败: %v", err)
	}

	for _, check := range []struct {
		name  string
		model any
	}{
		{"SyncRootEvidence", &SyncRootEvidence{}},
		{"SyncPathScrapePath", &SyncPathScrapePath{}},
		{"ScrapeStrmPath", &ScrapeStrmPath{}},
		{"SyncPathIdempotencyRecord", &SyncPathIdempotencyRecord{}},
	} {
		var deletedCount, keptCount int64
		if err := conn.Model(check.model).Where("sync_path_id = ?", deletedSP.ID).Count(&deletedCount).Error; err != nil || deletedCount != 0 {
			t.Fatalf("%s 未级联删除: deletedCount=%d err=%v", check.name, deletedCount, err)
		}
		if err := conn.Model(check.model).Where("sync_path_id = ?", keptSP.ID).Count(&keptCount).Error; err != nil || keptCount != 1 {
			t.Fatalf("%s 误删了其他同步目录记录: keptCount=%d err=%v", check.name, keptCount, err)
		}
	}
}

func TestDeleteSyncPathWithCommitCancelsPendingDirectoryUploadCleanup(t *testing.T) {
	conn := setupCascadeCleanupTestDB(t)

	deletedSP := &SyncPath{
		SourceType: SourceType115,
		AccountId:  1,
		BaseCid:    "cid-delete-cleanup",
		LocalPath:  t.TempDir(),
		RemotePath: "/remote/delete-cleanup",
	}
	keptSP := &SyncPath{
		SourceType: SourceType115,
		AccountId:  1,
		BaseCid:    "cid-keep-cleanup",
		LocalPath:  t.TempDir(),
		RemotePath: "/remote/keep-cleanup",
	}
	if err := conn.Create(deletedSP).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(keptSP).Error; err != nil {
		t.Fatal(err)
	}

	deletedRule := &DirectoryUploadRule{
		SyncPathId:               UintPtr(deletedSP.ID),
		AccountId:                1,
		SourceType:               SourceType115,
		MonitorPath:              t.TempDir(),
		RemoteRootPath:           "/remote/delete-cleanup",
		DeleteSourceAfterSuccess: true,
	}
	keptRule := &DirectoryUploadRule{
		SyncPathId:               UintPtr(keptSP.ID),
		AccountId:                1,
		SourceType:               SourceType115,
		MonitorPath:              t.TempDir(),
		RemoteRootPath:           "/remote/keep-cleanup",
		DeleteSourceAfterSuccess: true,
	}
	if err := conn.Create(deletedRule).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(keptRule).Error; err != nil {
		t.Fatal(err)
	}

	deletedTask := &DbUploadTask{
		Source:                UploadSourceDirectoryMonitor,
		Status:                UploadStatusCompleted,
		DirectoryUploadRuleId: UintPtr(deletedRule.ID),
		SourceCleanupStatus:   UploadSourceCleanupStatusPending,
	}
	keptTask := &DbUploadTask{
		Source:                UploadSourceDirectoryMonitor,
		Status:                UploadStatusCompleted,
		DirectoryUploadRuleId: UintPtr(keptRule.ID),
		SourceCleanupStatus:   UploadSourceCleanupStatusPending,
	}
	if err := conn.Create(deletedTask).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(keptTask).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&DirectoryUploadProcessedFile{
		RuleId:       deletedRule.ID,
		SyncPathId:   deletedSP.ID,
		SourceKey:    "src-deleted",
		UploadTaskId: deletedTask.ID,
	}).Error; err != nil {
		t.Fatal(err)
	}

	if err := DeleteSyncPathWithCommit(t.Context(), deletedSP.ID, nil); err != nil {
		t.Fatalf("DeleteSyncPathWithCommit 失败: %v", err)
	}

	var updatedDeletedTask DbUploadTask
	if err := conn.First(&updatedDeletedTask, deletedTask.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updatedDeletedTask.SourceCleanupStatus != UploadSourceCleanupStatusNone || updatedDeletedTask.SourceCleanupError == "" {
		t.Fatalf("级联删除未取消待清理源文件意图: status=%s err=%q", updatedDeletedTask.SourceCleanupStatus, updatedDeletedTask.SourceCleanupError)
	}

	var updatedKeptTask DbUploadTask
	if err := conn.First(&updatedKeptTask, keptTask.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updatedKeptTask.SourceCleanupStatus != UploadSourceCleanupStatusPending {
		t.Fatalf("不应影响其他同步目录的待清理任务: status=%s", updatedKeptTask.SourceCleanupStatus)
	}

	var ruleCount, processedCount int64
	if err := conn.Model(&DirectoryUploadRule{}).Where("id = ?", deletedRule.ID).Count(&ruleCount).Error; err != nil || ruleCount != 0 {
		t.Fatalf("关联目录监控规则未删除: count=%d err=%v", ruleCount, err)
	}
	if err := conn.Model(&DirectoryUploadProcessedFile{}).Where("rule_id = ?", deletedRule.ID).Count(&processedCount).Error; err != nil || processedCount != 0 {
		t.Fatalf("关联目录监控已处理账本未删除: count=%d err=%v", processedCount, err)
	}
}
