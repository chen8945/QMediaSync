//go:build integration

package cleanup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"io"
	"log"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"qmediasync/internal/db"
	dbconfig "qmediasync/internal/db/database"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func parseIntegrationPGConfig(t *testing.T, dsn string) dbconfig.Config {
	t.Helper()
	parsed, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("解析 QMS_TEST_POSTGRES_DSN 失败: %v", err)
	}
	sslMode := ""
	if u, uErr := url.Parse(dsn); uErr == nil {
		sslMode = strings.TrimSpace(u.Query().Get("sslmode"))
	}
	if sslMode == "" {
		if parsed.TLSConfig != nil {
			sslMode = "require"
		} else {
			sslMode = "disable"
		}
	}
	return dbconfig.Config{
		Host:         parsed.Host,
		Port:         int(parsed.Port),
		User:         parsed.User,
		Password:     parsed.Password,
		DBName:       parsed.Database,
		SSLMode:      sslMode,
		MaxOpenConns: 5,
		MaxIdleConns: 2,
	}
}

func TestCleanupServicePostgresAnalyzeIntegration(t *testing.T) {
	dsn := os.Getenv("QMS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires QMS_TEST_POSTGRES_DSN")
	}

	baseCfg := parseIntegrationPGConfig(t, dsn)
	suffix := strings.ToLower(rand.Text())
	if len(suffix) > 12 {
		suffix = suffix[:12]
	}
	testDBName := "qms_cleanup_" + suffix
	testCfg := baseCfg
	testCfg.DBName = testDBName

	prevLogger := helpers.AppLogger
	prevConfigDir := helpers.ConfigDir
	prevGlobalConfig := helpers.GlobalConfig
	helpers.ConfigDir = t.TempDir()
	helpers.GlobalConfig = *helpers.MakeDefaultConfig()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		helpers.AppLogger = prevLogger
		helpers.ConfigDir = prevConfigDir
		helpers.GlobalConfig = prevGlobalConfig
		adminCfg := baseCfg
		adminCfg.DBName = "postgres"
		admin, err := sql.Open("pgx", db.BuildPostgresDSN(adminCfg))
		if err != nil {
			return
		}
		defer admin.Close()
		quoted, qErr := dbconfig.QuotePostgresIdentifier(testDBName)
		if qErr != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+quoted+" WITH (FORCE)")
	})

	if err := db.CreatePostgresDatabase(&testCfg); err != nil {
		t.Fatalf("创建测试 PostgreSQL 数据库失败: %v", err)
	}

	pool, err := db.OpenMaintenanceSQL("pgx", db.BuildPostgresDSN(testCfg))
	if err != nil {
		t.Fatalf("打开 PostgreSQL 维护连接池失败: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })

	conn, err := gorm.Open(postgres.New(postgres.Config{DriverName: "pgx", Conn: pool}), &gorm.Config{
		SkipDefaultTransaction: true,
	})
	if err != nil {
		t.Fatalf("打开 PostgreSQL GORM 连接失败: %v", err)
	}

	if err := conn.AutoMigrate(
		&models.Sync{},
		&models.DbDownloadTask{},
		&models.DbUploadTask{},
		&models.UploadSession{},
		&models.StrmGenerationTask{},
		&models.StrmWebhookRequest{},
		&models.DirectoryUploadProcessedFile{},
		&models.EmbyWebhookRecord{},
		&models.EmbyWebhookTarget{},
		&models.EmbyObservedEvidenceIndex{},
		&models.EmbyLibraryRefreshTask{},
		&models.EmbyItemState{},
		&models.EmbyItemMembership{},
		&models.EmbyItemEvidence{},
		&models.EmbyMediaItem{},
		&models.EmbyMediaSyncFile{},
		&models.UserSession{},
		&models.SyncPathIdempotencyRecord{},
		&models.DirectoryOperation{},
		&models.ScrapeMediaFile{},
		&models.Media{},
		&models.MediaSeason{},
		&models.MediaEpisode{},
		&models.BackupRecord{},
	); err != nil {
		t.Fatalf("迁移 PostgreSQL 测试表失败: %v", err)
	}

	now := time.Unix(1_800_000_000, 0)
	old40d := now.AddDate(0, 0, -40).UTC().UnixMilli()
	old20d := now.AddDate(0, 0, -20).UTC().UnixMilli()
	old10d := now.AddDate(0, 0, -10).UTC().UnixMilli()
	recent2d := now.AddDate(0, 0, -2).UTC().UnixMilli()
	future2d := now.AddDate(0, 0, 2).UTC().UnixMilli()

	// 1. Sync & Transfer 分类：syncs / download_tasks / upload_tasks + upload_sessions / strm_generation_tasks / strm_webhook_requests / directory_upload_processed_files
	oldSyncDone := &models.Sync{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, Status: models.SyncStatusCompleted}
	recentSyncDone := &models.Sync{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, Status: models.SyncStatusCompleted}
	oldSyncPending := &models.Sync{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, Status: models.SyncStatusPending}
	for _, s := range []*models.Sync{oldSyncDone, recentSyncDone, oldSyncPending} {
		if err := conn.Create(s).Error; err != nil {
			t.Fatal(err)
		}
	}

	oldDlCancelled := &models.DbDownloadTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, EndTime: old10d, Status: models.DownloadStatusCancelled}
	oldDlRecentEnd := &models.DbDownloadTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: recent2d}, EndTime: recent2d, Status: models.DownloadStatusCompleted}
	oldDlActive := &models.DbDownloadTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, Status: models.DownloadStatusDownloading}
	for _, task := range []*models.DbDownloadTask{oldDlCancelled, oldDlRecentEnd, oldDlActive} {
		if err := conn.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}

	oldUpFailed := &models.DbUploadTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, EndTime: old10d, Status: models.UploadStatusFailed, RemoteFullPath: "/pg/old-failed"}
	oldUpPendingCleanup := &models.DbUploadTask{
		BaseModel:           models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d},
		EndTime:             old10d,
		Status:              models.UploadStatusCompleted,
		SourceCleanupStatus: models.UploadSourceCleanupStatusPending,
		RemoteFullPath:      "/pg/old-pending-cleanup",
	}
	oldUpActive := &models.DbUploadTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, Status: models.UploadStatusUploading, RemoteFullPath: "/pg/old-active"}
	for _, task := range []*models.DbUploadTask{oldUpFailed, oldUpPendingCleanup, oldUpActive} {
		if err := conn.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}
	expiredUploadSession := &models.UploadSession{UploadTaskId: oldUpFailed.ID, Status: models.UploadSessionStatusFailed}
	orphanUploadSession := &models.UploadSession{UploadTaskId: 999999, Status: models.UploadSessionStatusCompleted}
	protectedCleanupSession := &models.UploadSession{UploadTaskId: oldUpPendingCleanup.ID, Status: models.UploadSessionStatusCompleted}
	activeUploadSession := &models.UploadSession{UploadTaskId: oldUpActive.ID, Status: models.UploadSessionStatusMultipart}
	for _, sess := range []*models.UploadSession{expiredUploadSession, orphanUploadSession, protectedCleanupSession, activeUploadSession} {
		if err := conn.Create(sess).Error; err != nil {
			t.Fatal(err)
		}
	}

	oldStrmDone := &models.StrmGenerationTask{BaseModel: models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d}, Status: models.StrmGenerationStatusCompleted}
	oldStrmPendingCleanup := &models.StrmGenerationTask{BaseModel: models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d}, Status: models.StrmGenerationStatusCompleted, UploadTaskId: oldUpPendingCleanup.ID}
	oldStrmActive := &models.StrmGenerationTask{BaseModel: models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d}, Status: models.StrmGenerationStatusRunning}
	for _, strmTask := range []*models.StrmGenerationTask{oldStrmDone, oldStrmPendingCleanup, oldStrmActive} {
		if err := conn.Create(strmTask).Error; err != nil {
			t.Fatal(err)
		}
	}

	oldStrmWebhookDone := &models.StrmWebhookRequest{
		BaseModel:       models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d},
		RequestId:       "pg-req-old-done",
		IdempotencyHash: "pg-idem-old-done",
		Scope:           "file",
		ContentHash:     "pg-ch-old-done",
	}
	oldStrmWebhookDone.SetTaskIDs([]uint{oldStrmDone.ID})
	oldStrmWebhookActive := &models.StrmWebhookRequest{
		BaseModel:       models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d},
		RequestId:       "pg-req-old-active",
		IdempotencyHash: "pg-idem-old-active",
		Scope:           "file",
		ContentHash:     "pg-ch-old-active",
	}
	oldStrmWebhookActive.SetTaskIDs([]uint{oldStrmActive.ID})
	recentStrmWebhookDone := &models.StrmWebhookRequest{
		BaseModel:       models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d},
		RequestId:       "pg-req-recent",
		IdempotencyHash: "pg-idem-recent",
		Scope:           "file",
		ContentHash:     "pg-ch-recent",
	}
	recentStrmWebhookDone.SetTaskIDs([]uint{oldStrmDone.ID})
	for _, rec := range []*models.StrmWebhookRequest{oldStrmWebhookDone, oldStrmWebhookActive, recentStrmWebhookDone} {
		if err := conn.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	stalePendingReplace := &models.DirectoryUploadProcessedFile{
		SourceKey:   "pg-stale-pending-replace",
		Result:      models.DirectoryUploadProcessedResultPendingReplace,
		ProcessedAt: old40d,
		LastSeenAt:  old40d,
	}
	freshPendingReplace := &models.DirectoryUploadProcessedFile{
		SourceKey:   "pg-fresh-pending-replace",
		Result:      models.DirectoryUploadProcessedResultPendingReplace,
		ProcessedAt: recent2d,
		LastSeenAt:  recent2d,
	}
	awaitingStrmProcessed := &models.DirectoryUploadProcessedFile{
		SourceKey:    "pg-awaiting-strm",
		Result:       models.DirectoryUploadProcessedResultUploadedPendingStrm,
		UploadTaskId: oldUpPendingCleanup.ID,
		ProcessedAt:  old20d,
		LastSeenAt:   old20d,
	}
	for _, rec := range []*models.DirectoryUploadProcessedFile{stalePendingReplace, freshPendingReplace, awaitingStrmProcessed} {
		if err := conn.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 2. MediaServerHistory 分类：webhook_records / targets / observed_evidence_indices / refresh_tasks / item_states / item_memberships / item_evidences
	evActive := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "pg-srv", ItemID: "1"}
	evPurged := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "pg-srv", ItemID: "2"}
	evPlanSup := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "pg-srv", ItemID: "3"}
	evTargetBinding := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "pg-srv", ItemID: "4"}
	evSupersededOld := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, MediaServerType: models.MediaServerEmby, ServerID: "pg-srv", ItemID: "1"}
	for _, ev := range []*models.EmbyItemEvidence{evActive, evPurged, evPlanSup, evTargetBinding, evSupersededOld} {
		if err := conn.Create(ev).Error; err != nil {
			t.Fatal(err)
		}
	}

	planPayload, err := json.Marshal(models.EmbyDeletionPlan{
		Supplements: []models.EmbyDeletionSupplement{{
			Owner: models.EmbyDeletionOwnerRef{ItemID: "3", SnapshotID: evPlanSup.ID},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	oldWebhookDone := &models.EmbyWebhookRecord{
		BaseModel:       models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d},
		MediaServerType: models.MediaServerEmby,
		ServerID:        "pg-srv",
		ItemID:          "2",
		Status:          models.EmbyWebhookDone,
	}
	recentWebhookDone := &models.EmbyWebhookRecord{
		BaseModel:       models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d},
		MediaServerType: models.MediaServerEmby,
		ServerID:        "pg-srv",
		ItemID:          "3",
		Status:          models.EmbyWebhookDone,
		PlanJSON:        string(planPayload),
	}
	for _, rec := range []*models.EmbyWebhookRecord{oldWebhookDone, recentWebhookDone} {
		if err := conn.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	targetPayload, err := json.Marshal(models.EmbyDeletionTarget{
		Key: "pg-keep-key",
		SourceBindings: []models.EmbyDeletionSupplement{{
			Owner: models.EmbyDeletionOwnerRef{ItemID: "4", SnapshotID: evTargetBinding.ID},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	oldTarget := &models.EmbyWebhookTarget{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, RecordID: oldWebhookDone.ID, TargetKey: "pg-old-key", ServerID: "pg-srv"}
	keptTarget := &models.EmbyWebhookTarget{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, RecordID: recentWebhookDone.ID, TargetKey: "pg-keep-key", ServerID: "pg-srv", TargetJSON: string(targetPayload)}
	for _, target := range []*models.EmbyWebhookTarget{oldTarget, keptTarget} {
		if err := conn.Create(target).Error; err != nil {
			t.Fatal(err)
		}
	}

	oldObsIdx := &models.EmbyObservedEvidenceIndex{MediaServerType: models.MediaServerEmby, RecordID: oldWebhookDone.ID, RefIndex: 0, EvidenceID: evPurged.ID, ServerID: "pg-srv", ItemID: "2"}
	keptObsIdx := &models.EmbyObservedEvidenceIndex{MediaServerType: models.MediaServerEmby, RecordID: recentWebhookDone.ID, RefIndex: 0, EvidenceID: evActive.ID, ServerID: "pg-srv", ItemID: "1"}
	for _, obs := range []*models.EmbyObservedEvidenceIndex{oldObsIdx, keptObsIdx} {
		if err := conn.Create(obs).Error; err != nil {
			t.Fatal(err)
		}
	}

	oldItemRefresh := &models.EmbyLibraryRefreshTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, MediaServerType: models.MediaServerEmby, ServerID: "pg-srv", TaskKey: "item:20", TargetType: models.EmbyLibraryRefreshTargetTypeItem, Status: models.EmbyLibraryRefreshStatusCompleted}
	oldLibraryRefresh := &models.EmbyLibraryRefreshTask{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "pg-srv", TaskKey: "library:lib-1", TargetType: models.EmbyLibraryRefreshTargetTypeLibrary, Status: models.EmbyLibraryRefreshStatusCompleted}
	for _, task := range []*models.EmbyLibraryRefreshTask{oldItemRefresh, oldLibraryRefresh} {
		if err := conn.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}

	activeState := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "pg-srv", ItemID: "1", SnapshotID: evActive.ID, Deleted: false}
	purgedTombstone := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "pg-srv", ItemID: "2", SnapshotID: evPurged.ID, Deleted: true}
	pinnedTombstone := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "pg-srv", ItemID: "4", SnapshotID: evTargetBinding.ID, Deleted: true}
	for _, st := range []*models.EmbyItemState{activeState, purgedTombstone, pinnedTombstone} {
		if err := conn.Create(st).Error; err != nil {
			t.Fatal(err)
		}
	}

	activeMembership := &models.EmbyItemMembership{MediaServerType: models.MediaServerEmby, ServerID: "pg-srv", ItemID: "1", SnapshotID: evActive.ID}
	purgedMembership := &models.EmbyItemMembership{MediaServerType: models.MediaServerEmby, ServerID: "pg-srv", ItemID: "2", SnapshotID: evPurged.ID}
	for _, mem := range []*models.EmbyItemMembership{activeMembership, purgedMembership} {
		if err := conn.Create(mem).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 3. SessionsAndTemp 分类：user_sessions / sync_path_idempotency_records / directory_operations
	expiredSession := &models.UserSession{SessionID: "pg-expired", TokenID: "pg-tok-1", UserID: 1, Username: "u", CSRFTokenHash: "h", ExpiresAt: old40d}
	activeSession := &models.UserSession{SessionID: "pg-active", TokenID: "pg-tok-2", UserID: 1, Username: "u", CSRFTokenHash: "h", ExpiresAt: future2d}
	for _, sess := range []*models.UserSession{expiredSession, activeSession} {
		if err := conn.Create(sess).Error; err != nil {
			t.Fatal(err)
		}
	}
	oldIdem := &models.SyncPathIdempotencyRecord{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, KeyHash: "pg-idem-old", Status: "completed"}
	recentIdem := &models.SyncPathIdempotencyRecord{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, KeyHash: "pg-idem-recent", Status: "completed"}
	for _, idem := range []*models.SyncPathIdempotencyRecord{oldIdem, recentIdem} {
		if err := conn.Create(idem).Error; err != nil {
			t.Fatal(err)
		}
	}
	oldDirOp := &models.DirectoryOperation{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, KeyHash: "pg-op-done", Status: "completed"}
	runningDirOp := &models.DirectoryOperation{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, KeyHash: "pg-op-running", Status: "running"}
	for _, op := range []*models.DirectoryOperation{oldDirOp, runningDirOp} {
		if err := conn.Create(op).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 4. ScrapeRecords 分类：scrape_media_files + media / media_seasons / media_episodes
	oldMedia := &models.Media{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, Name: "PG Old TV", MediaType: models.MediaTypeTvShow}
	staleOrphanMedia := &models.Media{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, Name: "PG Stale Orphan", MediaType: models.MediaTypeTvShow}
	freshMedia := &models.Media{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, Name: "PG Fresh Unlinked", MediaType: models.MediaTypeTvShow}
	for _, m := range []*models.Media{oldMedia, staleOrphanMedia, freshMedia} {
		if err := conn.Create(m).Error; err != nil {
			t.Fatal(err)
		}
	}
	oldSeason := &models.MediaSeason{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaId: oldMedia.ID, SeasonNumber: 1}
	staleOrphanSeason := &models.MediaSeason{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaId: staleOrphanMedia.ID, SeasonNumber: 1}
	freshSeason := &models.MediaSeason{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, MediaId: freshMedia.ID, SeasonNumber: 1}
	for _, season := range []*models.MediaSeason{oldSeason, staleOrphanSeason, freshSeason} {
		if err := conn.Create(season).Error; err != nil {
			t.Fatal(err)
		}
	}
	oldEp := &models.MediaEpisode{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaId: oldMedia.ID, MediaSeasonId: oldSeason.ID, SeasonNumber: 1, EpisodeNumber: 1}
	staleOrphanEp := &models.MediaEpisode{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaId: staleOrphanMedia.ID, MediaSeasonId: staleOrphanSeason.ID, SeasonNumber: 1, EpisodeNumber: 1}
	freshEp := &models.MediaEpisode{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, MediaId: freshMedia.ID, MediaSeasonId: freshSeason.ID, SeasonNumber: 1, EpisodeNumber: 1}
	for _, ep := range []*models.MediaEpisode{oldEp, staleOrphanEp, freshEp} {
		if err := conn.Create(ep).Error; err != nil {
			t.Fatal(err)
		}
	}
	oldRenamedFile := &models.ScrapeMediaFile{
		BaseModel:      models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d},
		MediaId:        oldMedia.ID,
		MediaSeasonId:  oldSeason.ID,
		MediaEpisodeId: oldEp.ID,
		Status:         models.ScrapeMediaStatusRenamed,
		RenameTime:     old40d,
	}
	recentIgnoredFile := &models.ScrapeMediaFile{
		BaseModel:  models.BaseModel{CreatedAt: old40d, UpdatedAt: recent2d},
		Status:     models.ScrapeMediaStatusIgnore,
		RenameTime: old40d,
	}
	for _, f := range []*models.ScrapeMediaFile{oldRenamedFile, recentIgnoredFile} {
		if err := conn.Create(f).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 5. FailedBackups 分类：backup_records
	oldBackupFailed := &models.BackupRecord{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, Status: models.BackupStatusFailed}
	oldBackupCompleted := &models.BackupRecord{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, Status: models.BackupStatusCompleted}
	for _, b := range []*models.BackupRecord{oldBackupFailed, oldBackupCompleted} {
		if err := conn.Create(b).Error; err != nil {
			t.Fatal(err)
		}
	}

	svc := NewCleanupService(func() *gorm.DB { return conn })
	svc.nowFn = func() time.Time { return now }

	res, err := svc.Run(t.Context(), CleanupOptions{
		CleanSyncAndTransfer:    true,
		CleanMediaServerHistory: true,
		CleanSessionsAndTemp:    true,
		CleanScrapeRecords:      true,
		CleanFailedBackups:      true,
		CompactDatabase:         true,
	})
	if err != nil {
		t.Fatalf("PostgreSQL CleanupService.Run 失败: %v", err)
	}
	if !res.Compacted ||
		res.SyncAndTransfer != 8 ||
		res.MediaServerHistory != 8 ||
		res.SessionsAndTemp != 3 ||
		res.ScrapeRecords != 7 ||
		res.FailedBackups != 1 ||
		res.TotalDeleted != 27 {
		t.Fatalf("PostgreSQL 清理结果不符预期: %+v", res)
	}

	// 逐类验证过期行已删且受保护行完好
	assertCount(t, conn, &models.Sync{}, "id = ?", []any{oldSyncDone.ID}, 0, "PG 过期 sync")
	assertCount(t, conn, &models.Sync{}, "id IN ?", []any{[]uint{recentSyncDone.ID, oldSyncPending.ID}}, 2, "PG 受保护 sync")
	assertCount(t, conn, &models.DbDownloadTask{}, "id = ?", []any{oldDlCancelled.ID}, 0, "PG 过期下载任务")
	assertCount(t, conn, &models.DbDownloadTask{}, "id IN ?", []any{[]uint{oldDlRecentEnd.ID, oldDlActive.ID}}, 2, "PG 受保护下载任务")
	assertCount(t, conn, &models.DbUploadTask{}, "id = ?", []any{oldUpFailed.ID}, 0, "PG 过期上传任务")
	assertCount(t, conn, &models.DbUploadTask{}, "id IN ?", []any{[]uint{oldUpPendingCleanup.ID, oldUpActive.ID}}, 2, "PG 受保护上传任务")
	assertCount(t, conn, &models.UploadSession{}, "id IN ?", []any{[]uint{protectedCleanupSession.ID, activeUploadSession.ID}}, 2, "PG 受保护上传会话")
	assertCount(t, conn, &models.UploadSession{}, "", nil, 2, "PG 上传会话总数")
	assertCount(t, conn, &models.StrmGenerationTask{}, "id = ?", []any{oldStrmDone.ID}, 0, "PG 过期 STRM 任务")
	assertCount(t, conn, &models.StrmGenerationTask{}, "id IN ?", []any{[]uint{oldStrmPendingCleanup.ID, oldStrmActive.ID}}, 2, "PG 受保护 STRM 任务")
	assertCount(t, conn, &models.StrmWebhookRequest{}, "id = ?", []any{oldStrmWebhookDone.ID}, 0, "PG 过期 STRM Webhook 请求")
	assertCount(t, conn, &models.StrmWebhookRequest{}, "id IN ?", []any{[]uint{oldStrmWebhookActive.ID, recentStrmWebhookDone.ID}}, 2, "PG 受保护 STRM Webhook 请求")
	assertCount(t, conn, &models.DirectoryUploadProcessedFile{}, "source_key = ?", []any{"pg-stale-pending-replace"}, 0, "PG 陈旧 pending_replace")
	assertCount(t, conn, &models.DirectoryUploadProcessedFile{}, "source_key IN ?", []any{[]string{"pg-fresh-pending-replace", "pg-awaiting-strm"}}, 2, "PG 受保护 processed")

	assertCount(t, conn, &models.EmbyWebhookRecord{}, "id = ?", []any{oldWebhookDone.ID}, 0, "PG 过期 webhook")
	assertCount(t, conn, &models.EmbyWebhookRecord{}, "id = ?", []any{recentWebhookDone.ID}, 1, "PG 受保护 webhook")
	assertCount(t, conn, &models.EmbyWebhookTarget{}, "id = ?", []any{oldTarget.ID}, 0, "PG 级联删除 target")
	assertCount(t, conn, &models.EmbyWebhookTarget{}, "id = ?", []any{keptTarget.ID}, 1, "PG 受保护 target")
	assertCount(t, conn, &models.EmbyObservedEvidenceIndex{}, "id = ?", []any{oldObsIdx.ID}, 0, "PG 级联删除 observed index")
	assertCount(t, conn, &models.EmbyObservedEvidenceIndex{}, "id = ?", []any{keptObsIdx.ID}, 1, "PG 受保护 observed index")
	assertCount(t, conn, &models.EmbyLibraryRefreshTask{}, "id = ?", []any{oldItemRefresh.ID}, 0, "PG 过期 item 刷新任务")
	assertCount(t, conn, &models.EmbyLibraryRefreshTask{}, "id = ?", []any{oldLibraryRefresh.ID}, 1, "PG 受保护 library 刷新任务")
	assertCount(t, conn, &models.EmbyItemState{}, "id = ?", []any{purgedTombstone.ID}, 0, "PG 过期墓碑")
	assertCount(t, conn, &models.EmbyItemState{}, "id IN ?", []any{[]uint{activeState.ID, pinnedTombstone.ID}}, 2, "PG 受保护条目状态")
	assertCount(t, conn, &models.EmbyItemMembership{}, "id = ?", []any{purgedMembership.ID}, 0, "PG 级联删除 membership")
	assertCount(t, conn, &models.EmbyItemMembership{}, "id = ?", []any{activeMembership.ID}, 1, "PG 受保护 membership")
	assertCount(t, conn, &models.EmbyItemEvidence{}, "id IN ?", []any{[]uint{evPurged.ID, evSupersededOld.ID}}, 0, "PG 过期无引用证据")
	assertCount(t, conn, &models.EmbyItemEvidence{}, "id IN ?", []any{[]uint{evActive.ID, evPlanSup.ID, evTargetBinding.ID}}, 3, "PG 受保护证据")

	assertCount(t, conn, &models.UserSession{}, "session_id = ?", []any{"pg-active"}, 1, "PG 活跃会话")
	assertCount(t, conn, &models.UserSession{}, "", nil, 1, "PG 会话总数")
	assertCount(t, conn, &models.SyncPathIdempotencyRecord{}, "key_hash = ?", []any{"pg-idem-recent"}, 1, "PG 保留幂等记录")
	assertCount(t, conn, &models.SyncPathIdempotencyRecord{}, "", nil, 1, "PG 幂等记录总数")
	assertCount(t, conn, &models.DirectoryOperation{}, "key_hash = ?", []any{"pg-op-running"}, 1, "PG 保留运行中目录操作")
	assertCount(t, conn, &models.DirectoryOperation{}, "", nil, 1, "PG 目录操作总数")

	assertCount(t, conn, &models.ScrapeMediaFile{}, "id = ?", []any{oldRenamedFile.ID}, 0, "PG 过期刮削文件")
	assertCount(t, conn, &models.ScrapeMediaFile{}, "id = ?", []any{recentIgnoredFile.ID}, 1, "PG 近期忽略刮削文件")
	assertCount(t, conn, &models.Media{}, "id = ?", []any{freshMedia.ID}, 1, "PG 保留新未关联 Media")
	assertCount(t, conn, &models.Media{}, "", nil, 1, "PG Media 总数")
	assertCount(t, conn, &models.MediaSeason{}, "id = ?", []any{freshSeason.ID}, 1, "PG 保留新未关联 MediaSeason")
	assertCount(t, conn, &models.MediaSeason{}, "", nil, 1, "PG MediaSeason 总数")
	assertCount(t, conn, &models.MediaEpisode{}, "id = ?", []any{freshEp.ID}, 1, "PG 保留新未关联 MediaEpisode")
	assertCount(t, conn, &models.MediaEpisode{}, "", nil, 1, "PG MediaEpisode 总数")

	assertCount(t, conn, &models.BackupRecord{}, "id = ?", []any{oldBackupFailed.ID}, 0, "PG 过期失败备份记录")
	assertCount(t, conn, &models.BackupRecord{}, "id = ?", []any{oldBackupCompleted.ID}, 1, "PG 保留已完成备份记录")

	if db.IsMaintenance(conn) {
		t.Fatal("PostgreSQL 清理绝不能开启恢复维护模式")
	}
}
