package cleanup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
)

func setupCleanupTestDB(t *testing.T, onDisk bool) (*gorm.DB, *CleanupService) {
	t.Helper()
	origDB := db.Db
	origLogger := helpers.AppLogger
	origConfigDir := helpers.ConfigDir
	origGlobalConfig := helpers.GlobalConfig
	t.Cleanup(func() {
		db.Db = origDB
		helpers.AppLogger = origLogger
		helpers.ConfigDir = origConfigDir
		helpers.GlobalConfig = origGlobalConfig
	})

	helpers.ConfigDir = t.TempDir()
	helpers.GlobalConfig = *helpers.MakeDefaultConfig()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	var conn *gorm.DB
	if onDisk {
		dbFile := filepath.Join(t.TempDir(), "cleanup.db")
		conn = db.InitSqlite3(dbFile)
		sqlDB, err := conn.DB()
		if err != nil {
			t.Fatalf("获取 SQLite 连接失败: %v", err)
		}
		t.Cleanup(func() { _ = sqlDB.Close() })
	} else {
		pool, err := db.OpenMaintenanceSQL(sqlite.DriverName, sqlite.NormalizeDSN(":memory:"))
		if err != nil {
			t.Fatalf("打开测试维护连接池失败: %v", err)
		}
		pool.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = pool.Close() })
		conn, err = gorm.Open(sqlite.Dialector{Conn: pool}, &gorm.Config{SkipDefaultTransaction: true})
		if err != nil {
			t.Fatalf("打开测试数据库失败: %v", err)
		}
	}

	if err := conn.AutoMigrate(
		&models.SyncPath{},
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
		&models.ScrapePath{},
		&models.ScrapeMediaFile{},
		&models.Media{},
		&models.MediaSeason{},
		&models.MediaEpisode{},
		&models.BackupRecord{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}

	db.Db = conn
	svc := NewCleanupService(func() *gorm.DB { return conn })
	return conn, svc
}

func assertCount(t *testing.T, conn *gorm.DB, model any, where string, args []any, want int64, desc string) {
	t.Helper()
	var got int64
	q := conn.Model(model)
	if where != "" {
		q = q.Where(where, args...)
	}
	if err := q.Count(&got).Error; err != nil {
		t.Fatalf("统计 %s 失败: %v", desc, err)
	}
	if got != want {
		t.Fatalf("%s 计数 = %d，期望 %d", desc, got, want)
	}
}

func TestCleanupServiceSyncAndTransfer(t *testing.T) {
	conn, svc := setupCleanupTestDB(t, false)
	now := time.Unix(1_800_000_000, 0)
	svc.nowFn = func() time.Time { return now }

	old35d := now.AddDate(0, 0, -35).UTC().UnixMilli()
	old20d := now.AddDate(0, 0, -20).UTC().UnixMilli()
	old10d := now.AddDate(0, 0, -10).UTC().UnixMilli()
	recent2d := now.AddDate(0, 0, -2).UTC().UnixMilli()

	runningLedger := realtime.SyncLedgerRunning
	doneLedger := realtime.SyncLedgerCompleted

	// Syncs: >7d 终态删除；非终态、活跃账本及 7 天内终态保留。
	oldSyncDone := &models.Sync{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, Status: models.SyncStatusCompleted, LedgerStatus: &doneLedger}
	oldSyncCancelled := &models.Sync{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, Status: models.SyncStatusCancelled}
	oldSyncActiveLedger := &models.Sync{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, Status: models.SyncStatusCompleted, LedgerStatus: &runningLedger}
	oldSyncPending := &models.Sync{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, Status: models.SyncStatusPending}
	recentSyncDone := &models.Sync{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, Status: models.SyncStatusCompleted}
	for _, s := range []*models.Sync{oldSyncDone, oldSyncCancelled, oldSyncActiveLedger, oldSyncPending, recentSyncDone} {
		if err := conn.Create(s).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Download tasks: >7d 终态（含 cancelled）按 ended_at 优先删除；非终态、7 天内结束或创建保留。
	oldDlCancelled := &models.DbDownloadTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, EndTime: old10d, Status: models.DownloadStatusCancelled}
	oldDlRecentEnd := &models.DbDownloadTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: recent2d}, EndTime: recent2d, Status: models.DownloadStatusCompleted}
	oldDlDownloading := &models.DbDownloadTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, Status: models.DownloadStatusDownloading}
	recentDlFailed := &models.DbDownloadTask{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, Status: models.DownloadStatusFailed}
	for _, task := range []*models.DbDownloadTask{oldDlCancelled, oldDlRecentEnd, oldDlDownloading, recentDlFailed} {
		if err := conn.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Upload tasks & sessions: >7d 终态 + 级联会话 + 孤儿会话删除；
	// 活跃任务、最近结束任务、待删源、待补发 STRM 与活跃 STRM 关联任务及其会话全部保留。
	oldUpFailed := &models.DbUploadTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, EndTime: old10d, Status: models.UploadStatusFailed, RemoteFullPath: "/old-failed"}
	oldUpCancelled := &models.DbUploadTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, EndTime: old10d, Status: models.UploadStatusCancelled, RemoteFullPath: "/old-cancelled"}
	oldUpActive := &models.DbUploadTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, Status: models.UploadStatusUploading, RemoteFullPath: "/old-uploading"}
	oldUpRecentEnd := &models.DbUploadTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: recent2d}, EndTime: recent2d, Status: models.UploadStatusCompleted, RemoteFullPath: "/old-recent-end"}
	oldUpPendingCleanup := &models.DbUploadTask{
		BaseModel:           models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d},
		EndTime:             old10d,
		Status:              models.UploadStatusCompleted,
		SourceCleanupStatus: models.UploadSourceCleanupStatusPending,
		RemoteFullPath:      "/old-pending-cleanup",
	}
	oldUpAwaitingStrm := &models.DbUploadTask{
		BaseModel:           models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d},
		EndTime:             old10d,
		Status:              models.UploadStatusCompleted,
		SourceCleanupStatus: models.UploadSourceCleanupStatusNone,
		RemoteFullPath:      "/old-awaiting-strm",
	}
	oldUpActiveStrm := &models.DbUploadTask{
		BaseModel:           models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d},
		EndTime:             old10d,
		Status:              models.UploadStatusCompleted,
		SourceCleanupStatus: models.UploadSourceCleanupStatusCompleted,
		RemoteFullPath:      "/old-active-strm",
	}
	for _, task := range []*models.DbUploadTask{
		oldUpFailed,
		oldUpCancelled,
		oldUpActive,
		oldUpRecentEnd,
		oldUpPendingCleanup,
		oldUpAwaitingStrm,
		oldUpActiveStrm,
	} {
		if err := conn.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}
	activeUploadSession := &models.UploadSession{UploadTaskId: oldUpActive.ID, Status: models.UploadSessionStatusMultipart}
	protectedCleanupSession := &models.UploadSession{UploadTaskId: oldUpPendingCleanup.ID, Status: models.UploadSessionStatusCompleted}
	expiredUploadSession := &models.UploadSession{UploadTaskId: oldUpFailed.ID, Status: models.UploadSessionStatusFailed}
	orphanUploadSession := &models.UploadSession{UploadTaskId: 88888, Status: models.UploadSessionStatusCompleted}
	for _, sess := range []*models.UploadSession{activeUploadSession, protectedCleanupSession, expiredUploadSession, orphanUploadSession} {
		if err := conn.Create(sess).Error; err != nil {
			t.Fatal(err)
		}
	}

	// STRM generation tasks: >14d 终态且无活跃父子依赖、无待处理目录监控记录及待删源依赖才可删。
	oldStrmEligible := &models.StrmGenerationTask{BaseModel: models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d}, Status: models.StrmGenerationStatusCompleted}
	oldStrmSkipped := &models.StrmGenerationTask{BaseModel: models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d}, Status: models.StrmGenerationStatusSkipped}
	oldStrmParentWithActiveChild := &models.StrmGenerationTask{BaseModel: models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d}, Status: models.StrmGenerationStatusFailed}
	activeParent := &models.StrmGenerationTask{BaseModel: models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d}, Status: models.StrmGenerationStatusWaitingChildren}
	oldStrmPendingProcessed := &models.StrmGenerationTask{BaseModel: models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d}, Status: models.StrmGenerationStatusCompleted, UploadTaskId: 777}
	oldStrmPendingSourceCleanup := &models.StrmGenerationTask{BaseModel: models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d}, Status: models.StrmGenerationStatusCompleted, UploadTaskId: oldUpPendingCleanup.ID}
	activeStrmForOldUpload := &models.StrmGenerationTask{BaseModel: models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d}, Status: models.StrmGenerationStatusRunning, UploadTaskId: oldUpActiveStrm.ID}
	recentStrmDone := &models.StrmGenerationTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, Status: models.StrmGenerationStatusCompleted}
	for _, task := range []*models.StrmGenerationTask{
		oldStrmEligible,
		oldStrmSkipped,
		oldStrmParentWithActiveChild,
		activeParent,
		oldStrmPendingProcessed,
		oldStrmPendingSourceCleanup,
		activeStrmForOldUpload,
		recentStrmDone,
	} {
		if err := conn.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}
	activeChildOfOldParent := &models.StrmGenerationTask{
		BaseModel:    models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d},
		ParentTaskId: oldStrmParentWithActiveChild.ID,
		Status:       models.StrmGenerationStatusRunning,
	}
	oldChildOfActiveParent := &models.StrmGenerationTask{
		BaseModel:    models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d},
		ParentTaskId: activeParent.ID,
		Status:       models.StrmGenerationStatusCompleted,
	}
	for _, task := range []*models.StrmGenerationTask{activeChildOfOldParent, oldChildOfActiveParent} {
		if err := conn.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}

	// STRM webhook requests: >14d 且不关联任何活跃 STRM 任务可删；关联活跃任务或 14 天内保留。
	oldWebhookDeletedTask := &models.StrmWebhookRequest{
		BaseModel:       models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d},
		RequestId:       "req-old-deleted-task",
		IdempotencyHash: "idem-old-deleted-task",
		Scope:           "file",
		ContentHash:     "ch-old-deleted",
	}
	oldWebhookDeletedTask.SetTaskIDs([]uint{oldStrmEligible.ID})

	oldWebhookTerminalTask := &models.StrmWebhookRequest{
		BaseModel:       models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d},
		RequestId:       "req-old-terminal-task",
		IdempotencyHash: "idem-old-terminal-task",
		Scope:           "file",
		ContentHash:     "ch-old-terminal",
	}
	oldWebhookTerminalTask.SetTaskIDs([]uint{recentStrmDone.ID})

	oldWebhookEmptyTasks := &models.StrmWebhookRequest{
		BaseModel:   models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d},
		RequestId:   "req-old-empty",
		Scope:       "batch",
		ContentHash: "ch-old-empty",
		TaskIdsJson: "[]",
	}

	oldWebhookActiveParent := &models.StrmWebhookRequest{
		BaseModel:       models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d},
		RequestId:       "req-old-active-parent",
		IdempotencyHash: "idem-old-active-parent",
		Scope:           "batch",
		ContentHash:     "ch-old-active-parent",
		ParentTaskId:    activeParent.ID,
	}
	oldWebhookActiveParent.SetTaskIDs([]uint{oldChildOfActiveParent.ID})

	oldWebhookActiveTaskID := &models.StrmWebhookRequest{
		BaseModel:       models.BaseModel{CreatedAt: old20d, UpdatedAt: old20d},
		RequestId:       "req-old-active-child",
		IdempotencyHash: "idem-old-active-child",
		Scope:           "batch",
		ContentHash:     "ch-old-active-child",
	}
	oldWebhookActiveTaskID.SetTaskIDs([]uint{oldStrmEligible.ID, activeChildOfOldParent.ID})

	recentWebhookTerminal := &models.StrmWebhookRequest{
		BaseModel:       models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d},
		RequestId:       "req-recent-terminal",
		IdempotencyHash: "idem-recent-terminal",
		Scope:           "file",
		ContentHash:     "ch-recent-terminal",
	}
	recentWebhookTerminal.SetTaskIDs([]uint{oldStrmEligible.ID})

	for _, rec := range []*models.StrmWebhookRequest{
		oldWebhookDeletedTask,
		oldWebhookTerminalTask,
		oldWebhookEmptyTasks,
		oldWebhookActiveParent,
		oldWebhookActiveTaskID,
		recentWebhookTerminal,
	} {
		if err := conn.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	// DirectoryUploadProcessedFile: 绑定到待删源/待补发 STRM 上传任务的记录保留，陈旧无活跃任务的 pending_replace 删除。
	pendingProcessedPin := &models.DirectoryUploadProcessedFile{
		SourceKey:    "pin-strm",
		Result:       models.DirectoryUploadProcessedResultUploadedPendingStrm,
		UploadTaskId: oldUpPendingCleanup.ID,
		ProcessedAt:  old20d,
		LastSeenAt:   old20d,
	}
	awaitingStrmPin := &models.DirectoryUploadProcessedFile{
		SourceKey:    "pin-awaiting-strm",
		Result:       models.DirectoryUploadProcessedResultRemoteExistsPendingStrm,
		UploadTaskId: oldUpAwaitingStrm.ID,
		ProcessedAt:  old20d,
		LastSeenAt:   old20d,
	}
	// 再插一条关联 777 的 pending_replace（未过期，用于钉住 oldStrmPendingProcessed）。
	freshPendingReplace := &models.DirectoryUploadProcessedFile{
		SourceKey:    "fresh-pending-replace",
		Result:       models.DirectoryUploadProcessedResultPendingReplace,
		UploadTaskId: 777,
		ProcessedAt:  recent2d,
		LastSeenAt:   recent2d,
	}
	stalePendingReplace := &models.DirectoryUploadProcessedFile{
		SourceKey:    "stale-pending-replace",
		Result:       models.DirectoryUploadProcessedResultPendingReplace,
		UploadTaskId: 0,
		ProcessedAt:  old35d,
		LastSeenAt:   old35d,
	}
	for _, rec := range []*models.DirectoryUploadProcessedFile{pendingProcessedPin, awaitingStrmPin, freshPendingReplace, stalePendingReplace} {
		if err := conn.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	res, err := svc.Run(t.Context(), CleanupOptions{CleanSyncAndTransfer: true})
	if err != nil {
		t.Fatalf("CleanupService.Run 失败: %v", err)
	}
	// 期望清理：2 syncs + 1 dl + 2 uploads + 2 upload_sessions + 2 strm_tasks + 3 strm_webhook_requests + 1 processed = 13
	if res.SyncAndTransfer != 13 || res.TotalDeleted != 13 {
		t.Fatalf("清理计数 = %+v，期望 SyncAndTransfer=13 TotalDeleted=13", res)
	}

	assertCount(t, conn, &models.Sync{}, "id IN ?", []any{[]uint{oldSyncDone.ID, oldSyncCancelled.ID}}, 0, "过期终态 syncs")
	assertCount(t, conn, &models.Sync{}, "id IN ?", []any{[]uint{oldSyncActiveLedger.ID, oldSyncPending.ID, recentSyncDone.ID}}, 3, "受保护 syncs")

	assertCount(t, conn, &models.DbDownloadTask{}, "id = ?", []any{oldDlCancelled.ID}, 0, "过期已取消下载任务")
	assertCount(t, conn, &models.DbDownloadTask{}, "id IN ?", []any{[]uint{oldDlRecentEnd.ID, oldDlDownloading.ID, recentDlFailed.ID}}, 3, "受保护下载任务")

	assertCount(t, conn, &models.DbUploadTask{}, "id IN ?", []any{[]uint{oldUpFailed.ID, oldUpCancelled.ID}}, 0, "过期终态上传任务")
	assertCount(t, conn, &models.DbUploadTask{}, "id IN ?", []any{[]uint{
		oldUpActive.ID,
		oldUpRecentEnd.ID,
		oldUpPendingCleanup.ID,
		oldUpAwaitingStrm.ID,
		oldUpActiveStrm.ID,
	}}, 5, "受保护上传任务")
	assertCount(t, conn, &models.UploadSession{}, "", nil, 2, "仅保留受保护上传任务会话")
	assertCount(t, conn, &models.UploadSession{}, "id IN ?", []any{[]uint{activeUploadSession.ID, protectedCleanupSession.ID}}, 2, "受保护上传会话")

	assertCount(t, conn, &models.StrmGenerationTask{}, "id IN ?", []any{[]uint{oldStrmEligible.ID, oldStrmSkipped.ID}}, 0, "可清理终态 STRM 任务")
	assertCount(t, conn, &models.StrmGenerationTask{}, "id IN ?", []any{[]uint{
		oldStrmParentWithActiveChild.ID,
		activeChildOfOldParent.ID,
		activeParent.ID,
		oldChildOfActiveParent.ID,
		oldStrmPendingProcessed.ID,
		oldStrmPendingSourceCleanup.ID,
		activeStrmForOldUpload.ID,
		recentStrmDone.ID,
	}}, 8, "受父子/待处理/待删源依赖保护的 STRM 任务")

	assertCount(t, conn, &models.StrmWebhookRequest{}, "id IN ?", []any{[]uint{
		oldWebhookDeletedTask.ID,
		oldWebhookTerminalTask.ID,
		oldWebhookEmptyTasks.ID,
	}}, 0, "可清理过期终态 STRM Webhook 请求记录")
	assertCount(t, conn, &models.StrmWebhookRequest{}, "id IN ?", []any{[]uint{
		oldWebhookActiveParent.ID,
		oldWebhookActiveTaskID.ID,
		recentWebhookTerminal.ID,
	}}, 3, "受活跃任务或留存期保护的 STRM Webhook 请求记录")

	assertCount(t, conn, &models.DirectoryUploadProcessedFile{}, "source_key = ?", []any{"stale-pending-replace"}, 0, "陈旧 pending_replace")
	assertCount(t, conn, &models.DirectoryUploadProcessedFile{}, "source_key IN ?", []any{[]string{"pin-strm", "pin-awaiting-strm", "fresh-pending-replace"}}, 3, "受保护 processed 记录")
}

func TestCleanupServiceMediaServerHistoryReferenceSafety(t *testing.T) {
	conn, svc := setupCleanupTestDB(t, false)
	now := time.Unix(1_800_000_000, 0)
	svc.nowFn = func() time.Time { return now }

	old40d := now.AddDate(0, 0, -40).UTC().UnixMilli()
	old10d := now.AddDate(0, 0, -10).UTC().UnixMilli()
	recent2d := now.AddDate(0, 0, -2).UTC().UnixMilli()

	// Evidences
	evActiveState := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "1"}
	evSupersededOld := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "1"}
	evSupersededRecent := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "1"}
	evObservedRef := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "2"}
	evWebhookInputRef := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "3"}
	evWebhookTargetRef := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "4"}
	evPurgedTombstone := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "5"}
	for _, ev := range []*models.EmbyItemEvidence{
		evActiveState, evSupersededOld, evSupersededRecent, evObservedRef, evWebhookInputRef, evWebhookTargetRef, evPurgedTombstone,
	} {
		if err := conn.Create(ev).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Webhook records: >30d done/unresolved 删除并级联 targets + observed_indices；活跃及 <30d 保留。
	oldWebhookDone := &models.EmbyWebhookRecord{
		BaseModel:       models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d},
		MediaServerType: models.MediaServerEmby,
		ServerID:        "srv-1",
		ItemID:          "5",
		Status:          models.EmbyWebhookDone,
	}
	oldWebhookUnresolved := &models.EmbyWebhookRecord{
		BaseModel:       models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d},
		MediaServerType: models.MediaServerEmby,
		ServerID:        "srv-1",
		ItemID:          "99",
		Status:          models.EmbyWebhookUnresolved,
	}
	oldWebhookPending := &models.EmbyWebhookRecord{
		BaseModel:       models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d},
		MediaServerType: models.MediaServerEmby,
		ServerID:        "srv-1",
		ItemID:          "2",
		Status:          models.EmbyWebhookPending,
	}
	inputBytes, _ := json.Marshal(models.EmbyDeletionInput{
		ServerID: "srv-1",
		ItemID:   "3",
		Owners: []models.EmbyDeletionOwner{{
			Item:     models.EmbyMediaItem{ItemId: "3", SnapshotID: evWebhookInputRef.ID},
			Evidence: models.EmbyItemEvidence{BaseModel: models.BaseModel{ID: evWebhookInputRef.ID}, ItemID: "3"},
		}},
	})
	recentWebhookDone := &models.EmbyWebhookRecord{
		BaseModel:       models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d},
		MediaServerType: models.MediaServerEmby,
		ServerID:        "srv-1",
		ItemID:          "3",
		Status:          models.EmbyWebhookDone,
		InputJSON:       string(inputBytes),
	}
	for _, rec := range []*models.EmbyWebhookRecord{oldWebhookDone, oldWebhookUnresolved, oldWebhookPending, recentWebhookDone} {
		if err := conn.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Webhook targets & observed indices
	oldTarget := &models.EmbyWebhookTarget{RecordID: oldWebhookDone.ID, TargetKey: "old-key", ServerID: "srv-1"}
	targetPayload, _ := json.Marshal(models.EmbyDeletionTarget{
		Key: "keep-key",
		Owners: []models.EmbyDeletionOwnerRef{{
			ItemID:     "4",
			SnapshotID: evWebhookTargetRef.ID,
		}},
	})
	keptTarget := &models.EmbyWebhookTarget{RecordID: recentWebhookDone.ID, TargetKey: "keep-key", ServerID: "srv-1", TargetJSON: string(targetPayload)}
	if err := conn.Create(oldTarget).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(keptTarget).Error; err != nil {
		t.Fatal(err)
	}
	oldObsIdx := &models.EmbyObservedEvidenceIndex{MediaServerType: models.MediaServerEmby, RecordID: oldWebhookDone.ID, RefIndex: 0, EvidenceID: evPurgedTombstone.ID, ServerID: "srv-1", ItemID: "5"}
	keptObsIdx := &models.EmbyObservedEvidenceIndex{MediaServerType: models.MediaServerEmby, RecordID: oldWebhookPending.ID, RefIndex: 0, EvidenceID: evObservedRef.ID, ServerID: "srv-1", ItemID: "2"}
	if err := conn.Create(oldObsIdx).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(keptObsIdx).Error; err != nil {
		t.Fatal(err)
	}

	// Refresh tasks: >7d 终态 item:* 删除；活跃 item:*、最近 item:* 和 library:* 保留。
	oldItemDone := &models.EmbyLibraryRefreshTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", TaskKey: "item:10", TargetType: models.EmbyLibraryRefreshTargetTypeItem, Status: models.EmbyLibraryRefreshStatusCompleted}
	oldItemCancelled := &models.EmbyLibraryRefreshTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", TaskKey: "item:11", TargetType: models.EmbyLibraryRefreshTargetTypeItem, Status: models.EmbyLibraryRefreshStatusCancelled}
	oldItemPending := &models.EmbyLibraryRefreshTask{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", TaskKey: "item:12", TargetType: models.EmbyLibraryRefreshTargetTypeItem, Status: models.EmbyLibraryRefreshStatusPending}
	recentItemDone := &models.EmbyLibraryRefreshTask{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", TaskKey: "item:13", TargetType: models.EmbyLibraryRefreshTargetTypeItem, Status: models.EmbyLibraryRefreshStatusCompleted}
	oldLibraryDone := &models.EmbyLibraryRefreshTask{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", TaskKey: "library:lib-1", TargetType: models.EmbyLibraryRefreshTargetTypeLibrary, Status: models.EmbyLibraryRefreshStatusCompleted}
	for _, task := range []*models.EmbyLibraryRefreshTask{oldItemDone, oldItemCancelled, oldItemPending, recentItemDone, oldLibraryDone} {
		if err := conn.Create(task).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Item states & memberships
	activeState := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "1", SnapshotID: evActiveState.ID, Deleted: false}
	purgedTombstone := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "5", SnapshotID: evPurgedTombstone.ID, Deleted: true}
	pinnedTombstone := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "4", SnapshotID: evWebhookTargetRef.ID, Deleted: true}
	recentTombstone := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "6", Deleted: true}
	for _, st := range []*models.EmbyItemState{activeState, purgedTombstone, pinnedTombstone, recentTombstone} {
		if err := conn.Create(st).Error; err != nil {
			t.Fatal(err)
		}
	}
	activeMembership := &models.EmbyItemMembership{MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "1", SnapshotID: evActiveState.ID}
	purgedMembership := &models.EmbyItemMembership{MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "5", SnapshotID: evPurgedTombstone.ID}
	if err := conn.Create(activeMembership).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(purgedMembership).Error; err != nil {
		t.Fatal(err)
	}

	res, err := svc.Run(t.Context(), CleanupOptions{CleanMediaServerHistory: true})
	if err != nil {
		t.Fatalf("CleanupService.Run 失败: %v", err)
	}
	if res.MediaServerHistory == 0 || res.TotalDeleted != res.MediaServerHistory {
		t.Fatalf("清理计数异常: %+v", res)
	}

	// Webhook records / targets / observed indices
	assertCount(t, conn, &models.EmbyWebhookRecord{}, "id IN ?", []any{[]uint{oldWebhookDone.ID, oldWebhookUnresolved.ID}}, 0, "过期终态 webhook")
	assertCount(t, conn, &models.EmbyWebhookRecord{}, "id IN ?", []any{[]uint{oldWebhookPending.ID, recentWebhookDone.ID}}, 2, "受保护 webhook")
	assertCount(t, conn, &models.EmbyWebhookTarget{}, "id = ?", []any{oldTarget.ID}, 0, "级联删除 webhook_target")
	assertCount(t, conn, &models.EmbyWebhookTarget{}, "id = ?", []any{keptTarget.ID}, 1, "保留 webhook_target")
	assertCount(t, conn, &models.EmbyObservedEvidenceIndex{}, "id = ?", []any{oldObsIdx.ID}, 0, "级联删除 observed_index")
	assertCount(t, conn, &models.EmbyObservedEvidenceIndex{}, "id = ?", []any{keptObsIdx.ID}, 1, "保留 observed_index")

	// Refresh tasks
	assertCount(t, conn, &models.EmbyLibraryRefreshTask{}, "id IN ?", []any{[]uint{oldItemDone.ID, oldItemCancelled.ID}}, 0, "过期终态 item 刷新任务")
	assertCount(t, conn, &models.EmbyLibraryRefreshTask{}, "id IN ?", []any{[]uint{oldItemPending.ID, recentItemDone.ID, oldLibraryDone.ID}}, 3, "受保护刷新任务")

	// Tombstones & memberships
	assertCount(t, conn, &models.EmbyItemState{}, "id = ?", []any{purgedTombstone.ID}, 0, "可清理墓碑")
	assertCount(t, conn, &models.EmbyItemMembership{}, "id = ?", []any{purgedMembership.ID}, 0, "级联清理墓碑 membership")
	assertCount(t, conn, &models.EmbyItemState{}, "id IN ?", []any{[]uint{activeState.ID, pinnedTombstone.ID, recentTombstone.ID}}, 3, "受保护条目状态")
	assertCount(t, conn, &models.EmbyItemMembership{}, "id = ?", []any{activeMembership.ID}, 1, "保留活跃 membership")

	// Evidences: 未引用且超 7 天的淘汰旧快照与已清墓碑旧快照应删除；全部被引用或 7 天内快照必须保留。
	assertCount(t, conn, &models.EmbyItemEvidence{}, "id IN ?", []any{[]uint{evSupersededOld.ID, evPurgedTombstone.ID}}, 0, "无引用超 7 天证据")
	assertCount(t, conn, &models.EmbyItemEvidence{}, "id IN ?", []any{[]uint{
		evActiveState.ID,
		evSupersededRecent.ID,
		evObservedRef.ID,
		evWebhookInputRef.ID,
		evWebhookTargetRef.ID,
	}}, 5, "受引用或 7 天内窗口保护的证据")
}

func TestCleanupServiceSessionsScrapeAndBackups(t *testing.T) {
	conn, svc := setupCleanupTestDB(t, false)
	now := time.Unix(1_800_000_000, 0)
	svc.nowFn = func() time.Time { return now }

	old40d := now.AddDate(0, 0, -40).UTC().UnixMilli()
	old10d := now.AddDate(0, 0, -10).UTC().UnixMilli()
	recent2d := now.AddDate(0, 0, -2).UTC().UnixMilli()
	future2d := now.AddDate(0, 0, 2).UTC().UnixMilli()

	// Sessions & temp
	expiredSession := &models.UserSession{SessionID: "s-expired", TokenID: "t-1", UserID: 1, Username: "u", CSRFTokenHash: "h", ExpiresAt: old10d}
	revokedSession := &models.UserSession{SessionID: "s-revoked", TokenID: "t-2", UserID: 1, Username: "u", CSRFTokenHash: "h", ExpiresAt: future2d, RevokedAt: old10d}
	recentRevoked := &models.UserSession{SessionID: "s-recent-revoked", TokenID: "t-3", UserID: 1, Username: "u", CSRFTokenHash: "h", ExpiresAt: future2d, RevokedAt: recent2d}
	activeSession := &models.UserSession{SessionID: "s-active", TokenID: "t-4", UserID: 1, Username: "u", CSRFTokenHash: "h", ExpiresAt: future2d}
	for _, s := range []*models.UserSession{expiredSession, revokedSession, recentRevoked, activeSession} {
		if err := conn.Create(s).Error; err != nil {
			t.Fatal(err)
		}
	}
	oldIdem := &models.SyncPathIdempotencyRecord{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, KeyHash: "idem-old", Status: "completed"}
	recentIdem := &models.SyncPathIdempotencyRecord{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, KeyHash: "idem-recent", Status: "completed"}
	if err := conn.Create(oldIdem).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(recentIdem).Error; err != nil {
		t.Fatal(err)
	}
	oldOpDone := &models.DirectoryOperation{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, KeyHash: "op-done", Status: "completed"}
	oldOpFailed := &models.DirectoryOperation{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, KeyHash: "op-failed", Status: "failed"}
	oldOpRunning := &models.DirectoryOperation{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, KeyHash: "op-running", Status: "running"}
	oldOpPending := &models.DirectoryOperation{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, KeyHash: "op-pending", Status: "pending"}
	recentOpDone := &models.DirectoryOperation{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, KeyHash: "op-recent", Status: "completed"}
	for _, op := range []*models.DirectoryOperation{oldOpDone, oldOpFailed, oldOpRunning, oldOpPending, recentOpDone} {
		if err := conn.Create(op).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Scrape records: 仅 renamed / ignore >30d 删除，保护 30 天回滚窗口及 failed / pending。
	sharedMedia := &models.Media{Name: "Shared TV", MediaType: models.MediaTypeTvShow}
	orphanMedia := &models.Media{Name: "Old Movie", MediaType: models.MediaTypeMovie}
	if err := conn.Create(sharedMedia).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(orphanMedia).Error; err != nil {
		t.Fatal(err)
	}
	sharedSeason := &models.MediaSeason{MediaId: sharedMedia.ID, SeasonNumber: 1}
	if err := conn.Create(sharedSeason).Error; err != nil {
		t.Fatal(err)
	}
	oldEp := &models.MediaEpisode{MediaId: sharedMedia.ID, MediaSeasonId: sharedSeason.ID, SeasonNumber: 1, EpisodeNumber: 1}
	keptEp := &models.MediaEpisode{MediaId: sharedMedia.ID, MediaSeasonId: sharedSeason.ID, SeasonNumber: 1, EpisodeNumber: 2}
	if err := conn.Create(oldEp).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(keptEp).Error; err != nil {
		t.Fatal(err)
	}

	oldRenamed := &models.ScrapeMediaFile{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaId: sharedMedia.ID, MediaSeasonId: sharedSeason.ID, MediaEpisodeId: oldEp.ID, Status: models.ScrapeMediaStatusRenamed, RenameTime: old40d}
	oldIgnore := &models.ScrapeMediaFile{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaId: orphanMedia.ID, Status: models.ScrapeMediaStatusIgnore}
	recentRenamedRollback := &models.ScrapeMediaFile{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaId: sharedMedia.ID, MediaSeasonId: sharedSeason.ID, MediaEpisodeId: keptEp.ID, Status: models.ScrapeMediaStatusRenamed, RenameTime: old10d}
	oldScrapeFailed := &models.ScrapeMediaFile{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, Status: models.ScrapeMediaStatusScrapeFailed}
	oldPendingReview := &models.ScrapeMediaFile{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, Status: models.ScrapeMediaStatusScraped}
	for _, f := range []*models.ScrapeMediaFile{oldRenamed, oldIgnore, recentRenamedRollback, oldScrapeFailed, oldPendingReview} {
		if err := conn.Create(f).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Backup records: 仅 failed / cancelled / unconfirmed >30d 删除，绝不删 completed 或磁盘文件！
	diskDir := t.TempDir()
	failedDiskFile := filepath.Join(diskDir, "failed-backup.zip")
	completedDiskFile := filepath.Join(diskDir, "completed-backup.zip")
	if err := os.WriteFile(failedDiskFile, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(completedDiskFile, []byte("valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldBackupFailed := &models.BackupRecord{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, Status: models.BackupStatusFailed, FilePath: failedDiskFile}
	oldBackupCancelled := &models.BackupRecord{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, Status: models.BackupStatusCancelled}
	oldBackupUnconfirmed := &models.BackupRecord{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, Status: models.BackupStatusUnconfirmed}
	oldBackupCompleted := &models.BackupRecord{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, Status: models.BackupStatusCompleted, FilePath: completedDiskFile}
	recentBackupFailed := &models.BackupRecord{BaseModel: models.BaseModel{CreatedAt: old10d, UpdatedAt: old10d}, Status: models.BackupStatusFailed}
	for _, b := range []*models.BackupRecord{oldBackupFailed, oldBackupCancelled, oldBackupUnconfirmed, oldBackupCompleted, recentBackupFailed} {
		if err := conn.Create(b).Error; err != nil {
			t.Fatal(err)
		}
	}

	res, err := svc.Run(t.Context(), CleanupOptions{
		CleanSessionsAndTemp: true,
		CleanScrapeRecords:   true,
		CleanFailedBackups:   true,
	})
	if err != nil {
		t.Fatalf("CleanupService.Run 失败: %v", err)
	}
	// SessionsAndTemp: 2 sessions + 1 idem + 2 dirOps = 5
	// ScrapeRecords: 2 scrape_media_files + 1 oldEp + 1 orphanMedia = 4
	// FailedBackups: 3 backup_records
	if res.SessionsAndTemp != 5 || res.ScrapeRecords != 4 || res.FailedBackups != 3 || res.TotalDeleted != 12 {
		t.Fatalf("清理计数不符预期: %+v", res)
	}

	assertCount(t, conn, &models.UserSession{}, "session_id IN ?", []any{[]string{"s-recent-revoked", "s-active"}}, 2, "受保护会话")
	assertCount(t, conn, &models.SyncPathIdempotencyRecord{}, "", nil, 1, "保留 7 天内幂等记录")
	assertCount(t, conn, &models.DirectoryOperation{}, "status IN ?", []any{[]string{"running", "pending"}}, 2, "保留非终态目录操作")
	assertCount(t, conn, &models.DirectoryOperation{}, "id = ?", []any{recentOpDone.ID}, 1, "保留 7 天内目录操作")

	assertCount(t, conn, &models.ScrapeMediaFile{}, "id IN ?", []any{[]uint{recentRenamedRollback.ID, oldScrapeFailed.ID, oldPendingReview.ID}}, 3, "受保护刮削记录")
	assertCount(t, conn, &models.Media{}, "id = ?", []any{sharedMedia.ID}, 1, "共享 TV Media 保留")
	assertCount(t, conn, &models.MediaSeason{}, "id = ?", []any{sharedSeason.ID}, 1, "共享 MediaSeason 保留")
	assertCount(t, conn, &models.MediaEpisode{}, "id = ?", []any{keptEp.ID}, 1, "保留集保留")
	assertCount(t, conn, &models.MediaEpisode{}, "id = ?", []any{oldEp.ID}, 0, "无引用集已清理")
	assertCount(t, conn, &models.Media{}, "id = ?", []any{orphanMedia.ID}, 0, "无引用电影 Media 已清理")

	assertCount(t, conn, &models.BackupRecord{}, "id IN ?", []any{[]uint{oldBackupCompleted.ID, recentBackupFailed.ID}}, 2, "受保护备份记录")
	if _, err := os.Stat(failedDiskFile); err != nil {
		t.Fatalf("清理失败备份记录绝不能删除磁盘文件 %s: %v", failedDiskFile, err)
	}
	if _, err := os.Stat(completedDiskFile); err != nil {
		t.Fatalf("正常备份文件 %s 不应被触碰: %v", completedDiskFile, err)
	}
}

func TestCleanupServiceConcurrentSingleFlightAndMaintenanceGate(t *testing.T) {
	conn, svc := setupCleanupTestDB(t, false)

	started := make(chan struct{})
	release := make(chan struct{})
	svc.beforeRunHook = func(ctx context.Context) {
		close(started)
		<-release
	}

	firstDone := make(chan error, 1)
	go func() {
		_, err := svc.Run(t.Context(), CleanupOptions{CleanSessionsAndTemp: true})
		firstDone <- err
	}()

	<-started
	_, err := svc.Run(t.Context(), CleanupOptions{CleanSessionsAndTemp: true})
	if !errors.Is(err, ErrCleanupInProgress) {
		t.Fatalf("并发清理应返回 ErrCleanupInProgress，实际 = %v", err)
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatalf("首个清理任务应成功完成: %v", err)
	}

	// 恢复维护门禁激活时，AcquireOperation 应映射为 ErrCleanupInProgress。
	svc.beforeRunHook = nil
	if _, err := db.BeginMaintenance(t.Context(), conn); err != nil {
		t.Fatalf("进入维护模式失败: %v", err)
	}
	_, err = svc.Run(t.Context(), CleanupOptions{CleanSessionsAndTemp: true})
	if !errors.Is(err, ErrCleanupInProgress) {
		t.Fatalf("恢复维护期间应返回 ErrCleanupInProgress，实际 = %v", err)
	}
}

func TestCleanupServiceSQLiteCompactOutsideTxAndRunScheduled(t *testing.T) {
	conn, svc := setupCleanupTestDB(t, true)
	now := time.Unix(1_800_000_000, 0)
	svc.nowFn = func() time.Time { return now }

	old40d := now.AddDate(0, 0, -40).UTC().UnixMilli()
	if err := conn.Create(&models.BackupRecord{
		BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d},
		Status:    models.BackupStatusFailed,
	}).Error; err != nil {
		t.Fatal(err)
	}

	// RunScheduled 执行分类 1-5 + 轻量 SQLite 维护，不执行 VACUUM（Compacted == false）。
	schedRes, err := svc.RunScheduled(t.Context())
	if err != nil {
		t.Fatalf("RunScheduled 失败: %v", err)
	}
	if schedRes.FailedBackups != 1 || schedRes.Compacted {
		t.Fatalf("RunScheduled 结果 = %+v，期望 FailedBackups=1 Compacted=false", schedRes)
	}

	// CompactDatabase=true 在事务外安全执行 WAL checkpoint + PRAGMA optimize + VACUUM。
	compactRes, err := svc.Run(t.Context(), CleanupOptions{CompactDatabase: true})
	if err != nil {
		t.Fatalf("CompactDatabase (SQLite VACUUM) 失败: %v", err)
	}
	if !compactRes.Compacted {
		t.Fatalf("CompactDatabase 结果 = %+v，期望 Compacted=true", compactRes)
	}
	if db.IsMaintenance(conn) {
		t.Fatal("清理服务绝不能开启全库恢复维护锁（BeginMaintenance）")
	}
}

func TestCleanupServiceUserFriendlyInfoLogAndSummary(t *testing.T) {
	_, svc := setupCleanupTestDB(t, false)

	var logBuf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	prevLevel := helpers.ConfiguredLogLevel()
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	t.Cleanup(func() { helpers.SetGlobalLogLevel(prevLevel) })

	res, err := svc.Run(t.Context(), CleanupOptions{CleanSessionsAndTemp: true})
	if err != nil {
		t.Fatalf("Run 失败: %v", err)
	}

	forbiddenTokens := []string{
		"syncs", "download_tasks", "upload_tasks", "upload_sessions",
		"strm_generation_tasks", "directory_upload_processed_files",
		"media_server_", "user_sessions", "directory_operations",
		"scrape_media_files", "backup_records", "VACUUM", "ANALYZE",
		"PRAGMA", "AcquireOperation", "BeginMaintenance", "CleanupService",
	}
	combined := res.Summary + "\n" + logBuf.String()
	for _, token := range forbiddenTokens {
		if strings.Contains(combined, token) {
			t.Fatalf("INFO 日志或摘要不得暴露内部术语 %q，实际输出：%s", token, combined)
		}
	}

	if got := formatCleanupSummary(1248, false); got != "清理完成，共清理 1,248 条无用历史记录" {
		t.Fatalf("formatCleanupSummary(1248, false) = %q", got)
	}
	if got := formatCleanupSummary(0, false); got != "清理完成，当前没有需要清理的历史记录" {
		t.Fatalf("formatCleanupSummary(0, false) = %q", got)
	}
}

func TestCleanupServiceScrapeFreshMetadataAndRecentIgnoreProtection(t *testing.T) {
	conn, svc := setupCleanupTestDB(t, false)
	now := time.Unix(1_800_000_000, 0)
	svc.nowFn = func() time.Time { return now }

	old40d := now.AddDate(0, 0, -40).UTC().UnixMilli()
	recent2d := now.AddDate(0, 0, -2).UTC().UnixMilli()

	// (a) 并发刮削协程刚插入、尚未被 ScrapeMediaFile.Save 关联的新元数据（<30d）：绝不能被孤儿兜底清理。
	freshMedia := &models.Media{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, Name: "Fresh TV", MediaType: models.MediaTypeTvShow}
	if err := conn.Create(freshMedia).Error; err != nil {
		t.Fatal(err)
	}
	freshSeason := &models.MediaSeason{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, MediaId: freshMedia.ID, SeasonNumber: 1}
	if err := conn.Create(freshSeason).Error; err != nil {
		t.Fatal(err)
	}
	freshEp := &models.MediaEpisode{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, MediaId: freshMedia.ID, MediaSeasonId: freshSeason.ID, SeasonNumber: 1, EpisodeNumber: 1}
	if err := conn.Create(freshEp).Error; err != nil {
		t.Fatal(err)
	}

	// 超过 30 天的历史孤儿元数据应被兜底清理。
	staleOrphanMedia := &models.Media{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, Name: "Stale Orphan TV", MediaType: models.MediaTypeTvShow}
	if err := conn.Create(staleOrphanMedia).Error; err != nil {
		t.Fatal(err)
	}
	staleOrphanSeason := &models.MediaSeason{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaId: staleOrphanMedia.ID, SeasonNumber: 1}
	if err := conn.Create(staleOrphanSeason).Error; err != nil {
		t.Fatal(err)
	}
	staleOrphanEp := &models.MediaEpisode{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaId: staleOrphanMedia.ID, MediaSeasonId: staleOrphanSeason.ID, SeasonNumber: 1, EpisodeNumber: 1}
	if err := conn.Create(staleOrphanEp).Error; err != nil {
		t.Fatal(err)
	}

	// (b) 40 天前重命名/失败、但 2 天前才被用户标记为 ignore 的记录：renamed_at 仅作用于 status=renamed，应按 updated_at 保留。
	recentIgnoredMedia := &models.Media{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, Name: "Recently Ignored Movie", MediaType: models.MediaTypeMovie}
	if err := conn.Create(recentIgnoredMedia).Error; err != nil {
		t.Fatal(err)
	}
	recentIgnoredFile := &models.ScrapeMediaFile{
		BaseModel:  models.BaseModel{CreatedAt: old40d, UpdatedAt: recent2d},
		MediaId:    recentIgnoredMedia.ID,
		Status:     models.ScrapeMediaStatusIgnore,
		RenameTime: old40d,
	}
	if err := conn.Create(recentIgnoredFile).Error; err != nil {
		t.Fatal(err)
	}

	// (c) 已过期的 renamed 文件即使其关联 Media/Season/Episode 更新时间较新，也应在同事务内由 DeleteUnreferencedScrapeMetadataTx 立即回收。
	linkedExpiredMedia := &models.Media{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, Name: "Linked Expired TV", MediaType: models.MediaTypeTvShow}
	if err := conn.Create(linkedExpiredMedia).Error; err != nil {
		t.Fatal(err)
	}
	linkedExpiredSeason := &models.MediaSeason{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, MediaId: linkedExpiredMedia.ID, SeasonNumber: 1}
	if err := conn.Create(linkedExpiredSeason).Error; err != nil {
		t.Fatal(err)
	}
	linkedExpiredEp := &models.MediaEpisode{BaseModel: models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d}, MediaId: linkedExpiredMedia.ID, MediaSeasonId: linkedExpiredSeason.ID, SeasonNumber: 1, EpisodeNumber: 1}
	if err := conn.Create(linkedExpiredEp).Error; err != nil {
		t.Fatal(err)
	}
	expiredRenamedFile := &models.ScrapeMediaFile{
		BaseModel:      models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d},
		MediaId:        linkedExpiredMedia.ID,
		MediaSeasonId:  linkedExpiredSeason.ID,
		MediaEpisodeId: linkedExpiredEp.ID,
		Status:         models.ScrapeMediaStatusRenamed,
		RenameTime:     old40d,
	}
	if err := conn.Create(expiredRenamedFile).Error; err != nil {
		t.Fatal(err)
	}

	res, err := svc.Run(t.Context(), CleanupOptions{CleanScrapeRecords: true})
	if err != nil {
		t.Fatalf("CleanScrapeRecords 失败: %v", err)
	}
	// 期望删除：1 expiredRenamedFile + 3 linkedExpired(media/season/ep) + 3 staleOrphan(media/season/ep) = 7
	if res.ScrapeRecords != 7 || res.TotalDeleted != 7 {
		t.Fatalf("刮削清理计数 = %+v，期望 ScrapeRecords=7", res)
	}

	assertCount(t, conn, &models.Media{}, "id = ?", []any{freshMedia.ID}, 1, "未关联的新 Media 保留")
	assertCount(t, conn, &models.MediaSeason{}, "id = ?", []any{freshSeason.ID}, 1, "未关联的新 MediaSeason 保留")
	assertCount(t, conn, &models.MediaEpisode{}, "id = ?", []any{freshEp.ID}, 1, "未关联的新 MediaEpisode 保留")

	assertCount(t, conn, &models.ScrapeMediaFile{}, "id = ?", []any{recentIgnoredFile.ID}, 1, "近期标记忽略的旧重命名记录保留")
	assertCount(t, conn, &models.Media{}, "id = ?", []any{recentIgnoredMedia.ID}, 1, "近期忽略记录关联的 Media 保留")

	assertCount(t, conn, &models.ScrapeMediaFile{}, "id = ?", []any{expiredRenamedFile.ID}, 0, "过期已重命名文件已删")
	assertCount(t, conn, &models.Media{}, "id IN ?", []any{[]uint{linkedExpiredMedia.ID, staleOrphanMedia.ID}}, 0, "同事务回收与超期孤儿 Media 已删")
	assertCount(t, conn, &models.MediaSeason{}, "id IN ?", []any{[]uint{linkedExpiredSeason.ID, staleOrphanSeason.ID}}, 0, "同事务回收与超期孤儿 MediaSeason 已删")
	assertCount(t, conn, &models.MediaEpisode{}, "id IN ?", []any{[]uint{linkedExpiredEp.ID, staleOrphanEp.ID}}, 0, "同事务回收与超期孤儿 MediaEpisode 已删")
}

func TestCleanupServiceMediaServerPlanSupplementsAndSourceBindingsProtection(t *testing.T) {
	conn, svc := setupCleanupTestDB(t, false)
	now := time.Unix(1_800_000_000, 0)
	svc.nowFn = func() time.Time { return now }

	old40d := now.AddDate(0, 0, -40).UTC().UnixMilli()
	recent2d := now.AddDate(0, 0, -2).UTC().UnixMilli()

	evPlanSup := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "101"}
	evPlanBinding := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "102"}
	evTargetBinding := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "103"}
	evUnreferenced := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "104"}
	for _, ev := range []*models.EmbyItemEvidence{evPlanSup, evPlanBinding, evTargetBinding, evUnreferenced} {
		if err := conn.Create(ev).Error; err != nil {
			t.Fatal(err)
		}
	}

	planPayload, err := json.Marshal(models.EmbyDeletionPlan{
		Supplements: []models.EmbyDeletionSupplement{{
			Owner: models.EmbyDeletionOwnerRef{ItemID: "101", SnapshotID: evPlanSup.ID},
		}},
		Targets: []models.EmbyDeletionTarget{{
			Key: "plan-target",
			SourceBindings: []models.EmbyDeletionSupplement{{
				Owner: models.EmbyDeletionOwnerRef{ItemID: "102", SnapshotID: evPlanBinding.ID},
			}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	retainedRec := &models.EmbyWebhookRecord{
		BaseModel:       models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d},
		MediaServerType: models.MediaServerEmby,
		ServerID:        "srv-1",
		ItemID:          "100",
		Status:          models.EmbyWebhookDone,
		PlanJSON:        string(planPayload),
	}
	if err := conn.Create(retainedRec).Error; err != nil {
		t.Fatal(err)
	}

	targetPayload, err := json.Marshal(models.EmbyDeletionTarget{
		Key: "target-binding-key",
		SourceBindings: []models.EmbyDeletionSupplement{{
			Owner: models.EmbyDeletionOwnerRef{ItemID: "103", SnapshotID: evTargetBinding.ID},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	retainedTarget := &models.EmbyWebhookTarget{
		BaseModel:  models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d},
		RecordID:   retainedRec.ID,
		TargetKey:  "target-binding-key",
		ServerID:   "srv-1",
		TargetJSON: string(targetPayload),
	}
	if err := conn.Create(retainedTarget).Error; err != nil {
		t.Fatal(err)
	}

	tombPlanSup := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "101", SnapshotID: evPlanSup.ID, Deleted: true}
	tombPlanBinding := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "102", SnapshotID: evPlanBinding.ID, Deleted: true}
	tombTargetBinding := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "103", SnapshotID: evTargetBinding.ID, Deleted: true}
	tombUnreferenced := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "104", SnapshotID: evUnreferenced.ID, Deleted: true}
	for _, st := range []*models.EmbyItemState{tombPlanSup, tombPlanBinding, tombTargetBinding, tombUnreferenced} {
		if err := conn.Create(st).Error; err != nil {
			t.Fatal(err)
		}
	}

	res, err := svc.Run(t.Context(), CleanupOptions{CleanMediaServerHistory: true})
	if err != nil {
		t.Fatalf("CleanMediaServerHistory 失败: %v", err)
	}
	if res.MediaServerHistory != 2 || res.TotalDeleted != 2 {
		t.Fatalf("清理计数 = %+v，期望仅清理 1 条无引用墓碑 + 1 条无引用证据", res)
	}

	assertCount(t, conn, &models.EmbyItemState{}, "id IN ?", []any{[]uint{tombPlanSup.ID, tombPlanBinding.ID, tombTargetBinding.ID}}, 3, "受 plan.Supplements 与 SourceBindings 保护的墓碑")
	assertCount(t, conn, &models.EmbyItemState{}, "id = ?", []any{tombUnreferenced.ID}, 0, "无引用墓碑已删")
	assertCount(t, conn, &models.EmbyItemEvidence{}, "id IN ?", []any{[]uint{evPlanSup.ID, evPlanBinding.ID, evTargetBinding.ID}}, 3, "受 plan.Supplements 与 SourceBindings 保护的证据")
	assertCount(t, conn, &models.EmbyItemEvidence{}, "id = ?", []any{evUnreferenced.ID}, 0, "无引用证据已删")
}

func TestCleanupServiceMediaServerHighWaterStaleRefDetection(t *testing.T) {
	t.Run("refresh_once_protects_newly_referenced_rows", func(t *testing.T) {
		conn, svc := setupCleanupTestDB(t, false)
		now := time.Unix(1_800_000_000, 0)
		svc.nowFn = func() time.Time { return now }

		old40d := now.AddDate(0, 0, -40).UTC().UnixMilli()
		recent2d := now.AddDate(0, 0, -2).UTC().UnixMilli()

		evTombProtected := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "201"}
		evTombDeleted := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "202"}
		evProtectedOnTarget := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "203"}
		evDeleted := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "204"}
		for _, ev := range []*models.EmbyItemEvidence{evTombProtected, evTombDeleted, evProtectedOnTarget, evDeleted} {
			if err := conn.Create(ev).Error; err != nil {
				t.Fatal(err)
			}
		}

		tombProtected := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "201", SnapshotID: evTombProtected.ID, Deleted: true}
		tombDeleted := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "202", SnapshotID: evTombDeleted.ID, Deleted: true}
		for _, st := range []*models.EmbyItemState{tombProtected, tombDeleted} {
			if err := conn.Create(st).Error; err != nil {
				t.Fatal(err)
			}
		}

		tombHookCalls := 0
		evHookCalls := 0
		var injectedRecordID uint
		svc.beforeMediaServerDeleteTxHook = func(_ context.Context, stage string, c *gorm.DB) {
			switch stage {
			case "tombstones":
				tombHookCalls++
				if tombHookCalls == 1 {
					planBytes, _ := json.Marshal(models.EmbyDeletionPlan{
						Supplements: []models.EmbyDeletionSupplement{{
							Owner: models.EmbyDeletionOwnerRef{ItemID: "201", SnapshotID: evTombProtected.ID},
						}},
					})
					rec := &models.EmbyWebhookRecord{
						BaseModel:       models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d},
						MediaServerType: models.MediaServerEmby,
						ServerID:        "srv-1",
						ItemID:          "999",
						Status:          models.EmbyWebhookPending,
						PlanJSON:        string(planBytes),
					}
					if err := c.Create(rec).Error; err != nil {
						t.Errorf("模拟并发写入 WebhookRecord 失败: %v", err)
					}
					injectedRecordID = rec.ID
				}
			case "evidences":
				evHookCalls++
				if evHookCalls == 1 {
					targetBytes, _ := json.Marshal(models.EmbyDeletionTarget{
						Key: "concurrent-target",
						SourceBindings: []models.EmbyDeletionSupplement{{
							Owner: models.EmbyDeletionOwnerRef{ItemID: "203", SnapshotID: evProtectedOnTarget.ID},
						}},
					})
					target := &models.EmbyWebhookTarget{
						BaseModel:  models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d},
						RecordID:   injectedRecordID,
						TargetKey:  "concurrent-target",
						ServerID:   "srv-1",
						TargetJSON: string(targetBytes),
					}
					if err := c.Create(target).Error; err != nil {
						t.Errorf("模拟并发写入 WebhookTarget 失败: %v", err)
					}
				}
			}
		}

		res, err := svc.Run(t.Context(), CleanupOptions{CleanMediaServerHistory: true})
		if err != nil {
			t.Fatalf("CleanMediaServerHistory 失败: %v", err)
		}
		if tombHookCalls != 2 || evHookCalls != 2 {
			t.Fatalf("期望 tombstones 和 evidences 各触发 1 次过期检测并重试 1 次，实际 tomb=%d ev=%d", tombHookCalls, evHookCalls)
		}
		// 期望删除：tombDeleted + evTombDeleted + evDeleted = 3
		if res.MediaServerHistory != 3 {
			t.Fatalf("清理计数 = %+v，期望 MediaServerHistory=3", res)
		}
		assertCount(t, conn, &models.EmbyItemState{}, "id = ?", []any{tombProtected.ID}, 1, "并发新引用墓碑应被重试刷新后保护")
		assertCount(t, conn, &models.EmbyItemState{}, "id = ?", []any{tombDeleted.ID}, 0, "无引用墓碑应正常清理")
		assertCount(t, conn, &models.EmbyItemEvidence{}, "id IN ?", []any{[]uint{evTombProtected.ID, evProtectedOnTarget.ID}}, 2, "并发新引用证据应被保护")
		assertCount(t, conn, &models.EmbyItemEvidence{}, "id IN ?", []any{[]uint{evTombDeleted.ID, evDeleted.ID}}, 0, "无引用证据应正常清理")
	})

	t.Run("persistent_churn_skips_batch_safely_after_bounded_retry", func(t *testing.T) {
		conn, svc := setupCleanupTestDB(t, false)
		now := time.Unix(1_800_000_000, 0)
		svc.nowFn = func() time.Time { return now }

		old40d := now.AddDate(0, 0, -40).UTC().UnixMilli()
		recent2d := now.AddDate(0, 0, -2).UTC().UnixMilli()

		ev := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "301"}
		if err := conn.Create(ev).Error; err != nil {
			t.Fatal(err)
		}
		tomb := &models.EmbyItemState{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "301", SnapshotID: ev.ID, Deleted: true}
		if err := conn.Create(tomb).Error; err != nil {
			t.Fatal(err)
		}
		evOnly := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "302"}
		if err := conn.Create(evOnly).Error; err != nil {
			t.Fatal(err)
		}

		tombCalls := 0
		evCalls := 0
		svc.beforeMediaServerDeleteTxHook = func(_ context.Context, stage string, c *gorm.DB) {
			if stage == "tombstones" {
				tombCalls++
			} else if stage == "evidences" {
				evCalls++
			}
			rec := &models.EmbyWebhookRecord{
				BaseModel:       models.BaseModel{CreatedAt: recent2d, UpdatedAt: recent2d},
				MediaServerType: models.MediaServerEmby,
				ServerID:        "srv-1",
				ItemID:          "other",
				Status:          models.EmbyWebhookPending,
			}
			if err := c.Create(rec).Error; err != nil {
				t.Errorf("模拟持续并发写入 WebhookRecord 失败: %v", err)
			}
		}

		res, err := svc.Run(t.Context(), CleanupOptions{CleanMediaServerHistory: true})
		if err != nil {
			t.Fatalf("持续并发变动时应安全跳过批次而非报错，实际 err=%v", err)
		}
		if res.MediaServerHistory != 0 || tombCalls != 2 || evCalls != 2 {
			t.Fatalf("持续变动结果 = %+v tombCalls=%d evCalls=%d，期望删除 0 且每阶段最多尝试 2 次", res, tombCalls, evCalls)
		}
		assertCount(t, conn, &models.EmbyItemState{}, "id = ?", []any{tomb.ID}, 1, "跳过批次后墓碑保留")
		assertCount(t, conn, &models.EmbyItemEvidence{}, "id IN ?", []any{[]uint{ev.ID, evOnly.ID}}, 2, "跳过批次后证据保留")
	})

	t.Run("同毫秒原地更新Webhook记录引用快照应触发重扫保护不误删", func(t *testing.T) {
		conn, svc := setupCleanupTestDB(t, false)
		now := time.Unix(1_800_000_000, 0).UTC()
		svc.nowFn = func() time.Time { return now }
		old40d := now.AddDate(0, 0, -40).UnixMilli()
		sameMs := now.UnixMilli()

		ev := &models.EmbyItemEvidence{BaseModel: models.BaseModel{CreatedAt: old40d, UpdatedAt: old40d}, MediaServerType: models.MediaServerEmby, ServerID: "srv-1", ItemID: "401"}
		if err := conn.Create(ev).Error; err != nil {
			t.Fatal(err)
		}
		rec := &models.EmbyWebhookRecord{
			BaseModel:       models.BaseModel{CreatedAt: sameMs, UpdatedAt: sameMs},
			MediaServerType: models.MediaServerEmby,
			ServerID:        "srv-1",
			ItemID:          "401",
			Status:          models.EmbyWebhookPending,
			ObservationJSON: "[]",
		}
		if err := conn.Create(rec).Error; err != nil {
			t.Fatal(err)
		}

		updatedOnce := false
		svc.beforeMediaServerDeleteTxHook = func(_ context.Context, stage string, c *gorm.DB) {
			if stage != "evidences" || updatedOnce {
				return
			}
			updatedOnce = true
			// 在相同 updated_at 毫秒内原地更新 observation_json 写入对 ev.ID 的引用（无新行插入、updated_at 不增）。
			obs := fmt.Sprintf(`[{"evidence_id":%d,"expected_state_id":0,"expected_snapshot_id":%d}]`, ev.ID, ev.ID)
			if err := c.Model(&models.EmbyWebhookRecord{}).
				Where("id = ?", rec.ID).
				UpdateColumn("observation_json", obs).Error; err != nil {
				t.Errorf("模拟同毫秒原地更新 observation_json 失败: %v", err)
			}
		}

		res, err := svc.Run(t.Context(), CleanupOptions{CleanMediaServerHistory: true})
		if err != nil {
			t.Fatalf("清理执行失败: %v", err)
		}
		if !updatedOnce {
			t.Fatal("未触发同毫秒原地更新钩子")
		}
		if res.MediaServerHistory != 0 {
			t.Fatalf("同毫秒原地新增引用后不应删除证据快照，deleted=%d", res.MediaServerHistory)
		}
		assertCount(t, conn, &models.EmbyItemEvidence{}, "id = ?", []any{ev.ID}, 1, "同毫秒新引用的证据快照必须保留")
	})
}

func TestCleanupServiceNilReceiverGuard(t *testing.T) {
	var svc *CleanupService
	if _, err := svc.Run(t.Context(), CleanupOptions{CleanSessionsAndTemp: true}); err == nil {
		t.Fatal("nil CleanupService.Run 应返回错误")
	}
	if _, err := svc.RunScheduled(t.Context()); err == nil {
		t.Fatal("nil CleanupService.RunScheduled 应返回错误")
	}
}
