package models

import (
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
)

func setupDirectoryUploadProcessedFileTestDB(t *testing.T) {
	t.Helper()
	oldDB, oldLogger := db.Db, helpers.AppLogger
	if helpers.AppLogger == nil {
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	}
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDb.DB()
	if err != nil {
		t.Fatalf("读取测试数据库连接失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	db.Db = testDb
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db, helpers.AppLogger = oldDB, oldLogger
	})
	if err := db.Db.AutoMigrate(&DirectoryUploadProcessedFile{}, &DbUploadTask{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
}

func TestBuildDirectoryUploadSourceFingerprintUsesNanosecondMtime(t *testing.T) {
	got := BuildDirectoryUploadSourceFingerprint(1024, 123456789)
	expected := "v1:1024:123456789"
	if got != expected {
		t.Fatalf("BuildDirectoryUploadSourceFingerprint() = %q，期望 %q", got, expected)
	}
}

func TestBuildDirectoryUploadSourceFingerprintKeepsVersionOneLayout(t *testing.T) {
	got := BuildDirectoryUploadSourceFingerprint(2048, 987654321)
	parts := strings.Split(got, ":")
	if len(parts) != 3 {
		t.Fatalf("source fingerprint = %q，期望只包含 version、size、mtime_ns 三段", got)
	}
	if parts[0] != "v1" || parts[1] != "2048" || parts[2] != "987654321" {
		t.Fatalf("source fingerprint = %q，期望格式为 v1:size:mtime_ns", got)
	}
}

func TestBuildDirectoryUploadSourceKeyNormalizesRelativePath(t *testing.T) {
	left := BuildDirectoryUploadSourceKey("scope", "Season 01\\Episode.mkv")
	right := BuildDirectoryUploadSourceKey("scope", "Season 01/Episode.mkv")
	if left == "" {
		t.Fatal("BuildDirectoryUploadSourceKey() 不应返回空 key")
	}
	if left != right {
		t.Fatalf("反斜杠和斜杠相对路径生成的 key 不一致：left=%q right=%q", left, right)
	}
}

func TestBuildDirectoryUploadSourceKeyPreservesFilenameSpaces(t *testing.T) {
	tests := []struct {
		name  string
		left  string
		right string
	}{
		{
			name:  "保留文件名前导空格",
			left:  " movie.mkv",
			right: "movie.mkv",
		},
		{
			name:  "保留文件名尾随空格",
			left:  "movie.mkv ",
			right: "movie.mkv",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			left := BuildDirectoryUploadSourceKey("scope", tt.left)
			right := BuildDirectoryUploadSourceKey("scope", tt.right)
			if left == right {
				t.Fatalf("不同空格语义的相对路径生成了相同 key：left_path=%q right_path=%q key=%q", tt.left, tt.right, left)
			}
		})
	}
}

func TestIsDirectoryUploadProcessedTerminal(t *testing.T) {
	tests := []struct {
		name     string
		result   DirectoryUploadProcessedResult
		expected bool
	}{
		{name: "queued 不是终态", result: DirectoryUploadProcessedResultQueued, expected: false},
		{name: "uploaded 是终态", result: DirectoryUploadProcessedResultUploaded, expected: true},
		{name: "remote_exists 是终态", result: DirectoryUploadProcessedResultRemoteExists, expected: true},
		{name: "skipped_existing 是终态", result: DirectoryUploadProcessedResultSkippedExisting, expected: true},
		{name: "failed 不是终态", result: DirectoryUploadProcessedResultFailed, expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsDirectoryUploadProcessedTerminal(tt.result)
			if got != tt.expected {
				t.Fatalf("IsDirectoryUploadProcessedTerminal(%q) = %v，期望 %v", tt.result, got, tt.expected)
			}
		})
	}
}

func TestDirectoryUploadProcessedFileUpsertAndFind(t *testing.T) {
	setupDirectoryUploadProcessedFileTestDB(t)

	record := &DirectoryUploadProcessedFile{
		RuleId:            1,
		SyncPathId:        2,
		AccountId:         3,
		ScopeHash:         "scope-1",
		SourceKey:         "source-key-1",
		RelativePath:      "movie.mkv",
		LocalFullPath:     "/watch/movie.mkv",
		SourceFingerprint: "v1:5:100",
		FileSize:          5,
		LocalMtimeNs:      100,
		Result:            DirectoryUploadProcessedResultQueued,
		UploadTaskId:      10,
		ProcessedAt:       1000,
		LastSeenAt:        1000,
	}
	if err := UpsertDirectoryUploadProcessedFile(record); err != nil {
		t.Fatalf("首次 upsert processed 记录失败: %v", err)
	}

	updated := *record
	updated.FileSize = 8
	updated.LocalMtimeNs = 200
	updated.SourceFingerprint = "v1:8:200"
	updated.Result = DirectoryUploadProcessedResultUploaded
	updated.UploadTaskId = 11
	updated.ProcessedAt = 2000
	updated.LastSeenAt = 2000
	if err := UpsertDirectoryUploadProcessedFile(&updated); err != nil {
		t.Fatalf("更新 upsert processed 记录失败: %v", err)
	}

	got, err := FindDirectoryUploadProcessedBySourceKey("source-key-1")
	if err != nil {
		t.Fatalf("按 source_key 查询 processed 记录失败: %v", err)
	}
	if got.FileSize != 8 ||
		got.LocalMtimeNs != 200 ||
		got.SourceFingerprint != "v1:8:200" ||
		got.Result != DirectoryUploadProcessedResultUploaded ||
		got.UploadTaskId != 11 ||
		got.LastSeenAt != 2000 {
		t.Fatalf("upsert 后记录 = %+v，期望更新后的字段", got)
	}

	if err := UpsertDirectoryUploadProcessedFile(&DirectoryUploadProcessedFile{}); err == nil {
		t.Fatal("source_key 为空时 upsert 应返回错误")
	}
}

func TestMarkDirectoryUploadProcessedUploaded(t *testing.T) {
	setupDirectoryUploadProcessedFileTestDB(t)

	record := &DirectoryUploadProcessedFile{
		SourceKey:            "source-key-mark",
		SourceFingerprint:    "v1:5:100",
		Result:               DirectoryUploadProcessedResultQueued,
		UploadTaskId:         23,
		ReplacedRemoteFileId: "stale-replaced-id",
		ProcessedAt:          100,
		LastSeenAt:           100,
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	if err := MarkDirectoryUploadProcessedUploaded(23, DirectoryUploadProcessedResultUploaded); err != nil {
		t.Fatalf("标记 processed 上传完成失败: %v", err)
	}

	var got DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", 23).First(&got).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if got.Result != DirectoryUploadProcessedResultUploaded || got.ReplacedRemoteFileId != "" || got.ProcessedAt == 100 || got.LastSeenAt == 100 {
		t.Fatalf("processed 记录 = %+v，期望 result 和时间已更新且清空 replaced_remote_file_id", got)
	}
}

func TestCleanupDirectoryUploadProcessedFilesKeepsExistingSuccessfulSource(t *testing.T) {
	setupDirectoryUploadProcessedFileTestDB(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	filePath := filepath.Join(t.TempDir(), "movie.mkv")
	if err := os.WriteFile(filePath, []byte("movie"), 0o644); err != nil {
		t.Fatalf("写入测试文件失败: %v", err)
	}

	record := &DirectoryUploadProcessedFile{
		SourceKey:         "source-key-existing",
		LocalFullPath:     filePath,
		SourceFingerprint: "v1:5:100",
		Result:            DirectoryUploadProcessedResultUploaded,
		ProcessedAt:       now.Add(-48 * time.Hour).UnixMilli(),
		LastSeenAt:        now.Add(-48 * time.Hour).UnixMilli(),
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	deleted, err := CleanupDirectoryUploadProcessedFiles(now, 24*time.Hour)
	if err != nil {
		t.Fatalf("清理 processed 记录失败: %v", err)
	}
	if deleted != 0 {
		t.Fatalf("删除数量 = %d，期望保留仍存在的成功源文件", deleted)
	}

	var total int64
	if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Count(&total).Error; err != nil {
		t.Fatalf("统计 processed 记录失败: %v", err)
	}
	if total != 1 {
		t.Fatalf("processed 记录数 = %d，期望 1", total)
	}
}

func TestCleanupDirectoryUploadProcessedFilesDeletesMissingExpiredSource(t *testing.T) {
	setupDirectoryUploadProcessedFileTestDB(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	filePath := filepath.Join(t.TempDir(), "missing.mkv")

	record := &DirectoryUploadProcessedFile{
		SourceKey:         "source-key-missing",
		LocalFullPath:     filePath,
		SourceFingerprint: "v1:5:100",
		Result:            DirectoryUploadProcessedResultRemoteExists,
		ProcessedAt:       now.Add(-48 * time.Hour).UnixMilli(),
		LastSeenAt:        now.Add(-48 * time.Hour).UnixMilli(),
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	deleted, err := CleanupDirectoryUploadProcessedFiles(now, 24*time.Hour)
	if err != nil {
		t.Fatalf("清理 processed 记录失败: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("删除数量 = %d，期望删除长期未见且源文件缺失的成功记录", deleted)
	}
}

func TestCleanupDirectoryUploadProcessedFilesDeletesExpiredFailedRecord(t *testing.T) {
	setupDirectoryUploadProcessedFileTestDB(t)
	now := time.Unix(1_700_000_000, 0).UTC()

	record := &DirectoryUploadProcessedFile{
		SourceKey:         "source-key-failed",
		LocalFullPath:     filepath.Join(t.TempDir(), "movie.mkv"),
		SourceFingerprint: "v1:5:100",
		Result:            DirectoryUploadProcessedResultFailed,
		ProcessedAt:       now.Add(-48 * time.Hour).UnixMilli(),
		LastSeenAt:        now.Add(-48 * time.Hour).UnixMilli(),
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	deleted, err := CleanupDirectoryUploadProcessedFiles(now, 24*time.Hour)
	if err != nil {
		t.Fatalf("清理 processed 记录失败: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("删除数量 = %d，期望删除过期 failed 记录", deleted)
	}
}

func TestCleanupDirectoryUploadProcessedFilesDeletesQueuedWithoutActiveTaskBeforeTTL(t *testing.T) {
	tests := []struct {
		name        string
		task        *DbUploadTask
		wantDeleted int64
	}{
		{name: "关联任务不存在", wantDeleted: 1},
		{name: "关联任务失败", task: &DbUploadTask{Status: UploadStatusFailed}, wantDeleted: 1},
		{name: "关联任务已取消", task: &DbUploadTask{Status: UploadStatusCancelled}, wantDeleted: 1},
		{name: "关联任务已完成", task: &DbUploadTask{Status: UploadStatusCompleted}, wantDeleted: 1},
		{name: "关联任务等待中", task: &DbUploadTask{Status: UploadStatusPending}, wantDeleted: 0},
		{name: "关联任务上传中", task: &DbUploadTask{Status: UploadStatusUploading}, wantDeleted: 0},
		{name: "关联任务待收尾", task: &DbUploadTask{Status: UploadStatusRemoteCompletedPendingFinalize}, wantDeleted: 0},
		{name: "关联任务收尾中", task: &DbUploadTask{Status: UploadStatusRemoteCompletedFinalizing}, wantDeleted: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadProcessedFileTestDB(t)
			now := time.Unix(1_000, 0)
			var taskID uint = 99
			if tt.task != nil {
				if err := db.Db.Create(tt.task).Error; err != nil {
					t.Fatalf("创建上传任务失败: %v", err)
				}
				taskID = tt.task.ID
			}
			record := &DirectoryUploadProcessedFile{
				SourceKey:         "source-key-queued",
				SourceFingerprint: "v1:5:100",
				Result:            DirectoryUploadProcessedResultQueued,
				UploadTaskId:      taskID,
				ProcessedAt:       now.UTC().UnixMilli(),
				LastSeenAt:        now.UTC().UnixMilli(),
			}
			if err := db.Db.Create(record).Error; err != nil {
				t.Fatalf("创建 processed 记录失败: %v", err)
			}

			deleted, err := CleanupDirectoryUploadProcessedFiles(now, 24*time.Hour)
			if err != nil {
				t.Fatalf("清理 processed 记录失败: %v", err)
			}
			if deleted != tt.wantDeleted {
				t.Fatalf("删除数量 = %d，期望 %d", deleted, tt.wantDeleted)
			}
		})
	}
}

func TestCleanupDirectoryUploadProcessedFilesDeletesAwaitingStrmWithMissingUploadTask(t *testing.T) {
	tests := []struct {
		name        string
		result      DirectoryUploadProcessedResult
		task        *DbUploadTask
		uploadID    uint
		wantDeleted int64
	}{
		{
			name:        "上传完成等待 STRM 但任务不存在",
			result:      DirectoryUploadProcessedResultUploadedPendingStrm,
			uploadID:    99,
			wantDeleted: 1,
		},
		{
			name:        "远端已存在等待 STRM 但任务不存在",
			result:      DirectoryUploadProcessedResultRemoteExistsPendingStrm,
			uploadID:    99,
			wantDeleted: 1,
		},
		{
			name:        "STRM 入队失败但任务不存在",
			result:      DirectoryUploadProcessedResultStrmEnqueueFailed,
			uploadID:    99,
			wantDeleted: 1,
		},
		{
			name:        "STRM 入队失败且完成任务仍存在",
			result:      DirectoryUploadProcessedResultStrmEnqueueFailed,
			task:        &DbUploadTask{Status: UploadStatusCompleted},
			wantDeleted: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadProcessedFileTestDB(t)
			now := time.Unix(1_000, 0)
			uploadTaskID := tt.uploadID
			if tt.task != nil {
				if err := db.Db.Create(tt.task).Error; err != nil {
					t.Fatalf("创建上传任务失败: %v", err)
				}
				uploadTaskID = tt.task.ID
			}
			record := &DirectoryUploadProcessedFile{
				SourceKey:         "source-key-awaiting-strm",
				SourceFingerprint: "v1:5:100",
				Result:            tt.result,
				UploadTaskId:      uploadTaskID,
				ProcessedAt:       now.UTC().UnixMilli(),
				LastSeenAt:        now.UTC().UnixMilli(),
			}
			if err := db.Db.Create(record).Error; err != nil {
				t.Fatalf("创建 processed 记录失败: %v", err)
			}

			deleted, err := CleanupDirectoryUploadProcessedFiles(now, 24*time.Hour)
			if err != nil {
				t.Fatalf("清理 processed 记录失败: %v", err)
			}
			if deleted != tt.wantDeleted {
				t.Fatalf("删除数量 = %d，期望 %d", deleted, tt.wantDeleted)
			}
			var total int64
			if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Count(&total).Error; err != nil {
				t.Fatalf("统计 processed 记录失败: %v", err)
			}
			if total != 1-tt.wantDeleted {
				t.Fatalf("processed 记录数 = %d，期望 %d", total, 1-tt.wantDeleted)
			}
		})
	}
}

func TestCleanupDirectoryUploadProcessedFilesContinuesAfterActiveQueuedBatch(t *testing.T) {
	setupDirectoryUploadProcessedFileTestDB(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	expiredAt := now.Add(-48 * time.Hour).UnixMilli()

	for i := range 500 {
		status := UploadStatusPending
		if i%2 == 1 {
			status = UploadStatusUploading
		}
		task := &DbUploadTask{Status: status}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建第 %d 个 active 上传任务失败: %v", i, err)
		}
		record := &DirectoryUploadProcessedFile{
			SourceKey:         "source-key-active-" + time.Unix(int64(i), 0).Format("150405"),
			SourceFingerprint: "v1:5:100",
			Result:            DirectoryUploadProcessedResultQueued,
			UploadTaskId:      task.ID,
			ProcessedAt:       expiredAt,
			LastSeenAt:        expiredAt,
		}
		if err := db.Db.Create(record).Error; err != nil {
			t.Fatalf("创建第 %d 个 active queued processed 记录失败: %v", i, err)
		}
	}
	deletable := &DirectoryUploadProcessedFile{
		SourceKey:         "source-key-deletable-501",
		SourceFingerprint: "v1:5:100",
		Result:            DirectoryUploadProcessedResultQueued,
		ProcessedAt:       expiredAt,
		LastSeenAt:        expiredAt,
	}
	if err := db.Db.Create(deletable).Error; err != nil {
		t.Fatalf("创建第 501 个可删除 queued processed 记录失败: %v", err)
	}

	deleted, err := CleanupDirectoryUploadProcessedFiles(now, 24*time.Hour)
	if err != nil {
		t.Fatalf("清理 processed 记录失败: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("删除数量 = %d，期望跳过前 500 条 active queued 后继续删除第 501 条", deleted)
	}
	var total int64
	if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Count(&total).Error; err != nil {
		t.Fatalf("统计 processed 记录失败: %v", err)
	}
	if total != 500 {
		t.Fatalf("processed 记录数 = %d，期望保留 500 条 active queued", total)
	}
	var deletedRecord DirectoryUploadProcessedFile
	err = db.Db.Where("source_key = ?", "source-key-deletable-501").First(&deletedRecord).Error
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("第 501 条 queued 查询错误 = %v，期望已删除", err)
	}
}

func TestFindDirectoryUploadProcessedBySourceKeyReturnsRecordNotFound(t *testing.T) {
	setupDirectoryUploadProcessedFileTestDB(t)

	_, err := FindDirectoryUploadProcessedBySourceKey("missing-key")
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("查询缺失 source_key 错误 = %v，期望 gorm.ErrRecordNotFound", err)
	}
}

func TestFindDirectoryUploadProcessedBySourceKeyRejectsEmptyKey(t *testing.T) {
	setupDirectoryUploadProcessedFileTestDB(t)

	for _, sourceKey := range []string{"", "   "} {
		t.Run("source_key 为空白", func(t *testing.T) {
			_, err := FindDirectoryUploadProcessedBySourceKey(sourceKey)
			if err == nil {
				t.Fatal("source_key 为空白时查询应返回错误")
			}
			if errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("source_key 为空白错误 = %v，期望参数校验错误而不是查库未命中", err)
			}
		})
	}
}

func TestCleanupDirectoryUploadProcessedFilesPendingReplace(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	staleAt := now.Add(-48 * time.Hour).UnixMilli()
	freshAt := now.Add(-2 * time.Hour).UnixMilli()

	tests := []struct {
		name        string
		lastSeenAt  int64
		localPath   string
		task        *DbUploadTask
		uploadID    uint
		wantDeleted int64
	}{
		{
			name:        "陈旧待替换且无关联上传任务",
			lastSeenAt:  staleAt,
			localPath:   "/watch/orphan.mkv",
			wantDeleted: 1,
		},
		{
			name:        "陈旧待替换但关联上传任务已缺失",
			lastSeenAt:  staleAt,
			localPath:   "/watch/missing-task.mkv",
			uploadID:    999,
			wantDeleted: 1,
		},
		{
			name:        "陈旧待替换但关联上传任务已终态完成",
			lastSeenAt:  staleAt,
			localPath:   "/watch/completed.mkv",
			task:        &DbUploadTask{Source: UploadSourceDirectoryMonitor, LocalFullPath: "/watch/completed.mkv", Status: UploadStatusCompleted},
			wantDeleted: 1,
		},
		{
			name:        "陈旧待替换但关联上传任务已终态取消",
			lastSeenAt:  staleAt,
			localPath:   "/watch/cancelled.mkv",
			task:        &DbUploadTask{Source: UploadSourceDirectoryMonitor, LocalFullPath: "/watch/cancelled.mkv", Status: UploadStatusCancelled},
			wantDeleted: 1,
		},
		{
			name:        "陈旧待替换但关联上传任务仍活跃",
			lastSeenAt:  staleAt,
			localPath:   "/watch/active-by-id.mkv",
			task:        &DbUploadTask{Source: UploadSourceDirectoryMonitor, LocalFullPath: "/watch/active-by-id.mkv", Status: UploadStatusUploading},
			wantDeleted: 0,
		},
		{
			name:        "陈旧待替换虽无 upload_task_id 但同路径存在活跃上传任务",
			lastSeenAt:  staleAt,
			localPath:   "/watch/active-by-path.mkv",
			task:        &DbUploadTask{Source: UploadSourceDirectoryMonitor, LocalFullPath: "/watch/active-by-path.mkv", Status: UploadStatusPending},
			uploadID:    0,
			wantDeleted: 0,
		},
		{
			name:        "未过期的待替换记录保留",
			lastSeenAt:  freshAt,
			localPath:   "/watch/fresh.mkv",
			wantDeleted: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadProcessedFileTestDB(t)
			uploadTaskID := tt.uploadID
			if tt.task != nil {
				if err := db.Db.Create(tt.task).Error; err != nil {
					t.Fatalf("创建上传任务失败: %v", err)
				}
				if tt.name != "陈旧待替换虽无 upload_task_id 但同路径存在活跃上传任务" {
					uploadTaskID = tt.task.ID
				}
			}
			record := &DirectoryUploadProcessedFile{
				SourceKey:         "source-key-pending-replace",
				LocalFullPath:     tt.localPath,
				SourceFingerprint: "v1:10:100",
				Result:            DirectoryUploadProcessedResultPendingReplace,
				UploadTaskId:      uploadTaskID,
				ProcessedAt:       tt.lastSeenAt,
				LastSeenAt:        tt.lastSeenAt,
			}
			if err := db.Db.Create(record).Error; err != nil {
				t.Fatalf("创建 pending_replace 记录失败: %v", err)
			}

			deleted, err := CleanupDirectoryUploadProcessedFiles(now, 24*time.Hour)
			if err != nil {
				t.Fatalf("CleanupDirectoryUploadProcessedFiles 失败: %v", err)
			}
			if deleted != tt.wantDeleted {
				t.Fatalf("删除数量 = %d，期望 %d", deleted, tt.wantDeleted)
			}
		})
	}
}

func TestDeleteDirectoryUploadProcessedPendingReplaceIDsGuardsConcurrentUpsert(t *testing.T) {
	setupDirectoryUploadProcessedFileTestDB(t)

	now := time.Unix(1_700_000_000, 0).UTC()
	cutoff := now.Add(-24 * time.Hour).UnixMilli()
	staleAt := now.Add(-48 * time.Hour).UnixMilli()
	freshAt := now.Add(-1 * time.Hour).UnixMilli()

	stillStale := &DirectoryUploadProcessedFile{
		SourceKey:     "pending-replace-still-stale",
		LocalFullPath: "/watch/still-stale.mkv",
		Result:        DirectoryUploadProcessedResultPendingReplace,
		ProcessedAt:   staleAt,
		LastSeenAt:    staleAt,
	}
	transitionedToQueued := &DirectoryUploadProcessedFile{
		SourceKey:     "pending-replace-to-queued",
		LocalFullPath: "/watch/to-queued.mkv",
		Result:        DirectoryUploadProcessedResultPendingReplace,
		ProcessedAt:   staleAt,
		LastSeenAt:    staleAt,
	}
	refreshedLastSeen := &DirectoryUploadProcessedFile{
		SourceKey:     "pending-replace-refreshed",
		LocalFullPath: "/watch/refreshed.mkv",
		Result:        DirectoryUploadProcessedResultPendingReplace,
		ProcessedAt:   staleAt,
		LastSeenAt:    staleAt,
	}
	for _, rec := range []*DirectoryUploadProcessedFile{stillStale, transitionedToQueued, refreshedLastSeen} {
		if err := db.Db.Create(rec).Error; err != nil {
			t.Fatalf("创建测试记录失败: %v", err)
		}
	}

	// 模拟 Find 与 Delete 之间发生的并发 OnConflict(source_key) 原地更新。
	queuedUpsert := *transitionedToQueued
	queuedUpsert.ID = 0
	queuedUpsert.Result = DirectoryUploadProcessedResultQueued
	queuedUpsert.UploadTaskId = 42
	if err := UpsertDirectoryUploadProcessedFileWithDB(db.Db, &queuedUpsert); err != nil {
		t.Fatalf("原地更新为 queued 失败: %v", err)
	}

	refreshedUpsert := *refreshedLastSeen
	refreshedUpsert.ID = 0
	refreshedUpsert.LastSeenAt = freshAt
	if err := UpsertDirectoryUploadProcessedFileWithDB(db.Db, &refreshedUpsert); err != nil {
		t.Fatalf("原地刷新 last_seen_at 失败: %v", err)
	}

	deleted, err := deleteDirectoryUploadProcessedPendingReplaceIDs(
		db.Db,
		[]uint{stillStale.ID, transitionedToQueued.ID, refreshedLastSeen.ID},
		cutoff,
	)
	if err != nil {
		t.Fatalf("deleteDirectoryUploadProcessedPendingReplaceIDs 失败: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("删除数量 = %d，期望仅删除仍为陈旧 pending_replace 的 1 条", deleted)
	}

	var remaining []DirectoryUploadProcessedFile
	if err := db.Db.Order("id ASC").Find(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 2 ||
		remaining[0].SourceKey != transitionedToQueued.SourceKey ||
		remaining[1].SourceKey != refreshedLastSeen.SourceKey {
		t.Fatalf("并发更新后的记录应全部保留，实际剩余=%+v", remaining)
	}
}

func TestBuildDirectoryUploadScopeHashV2OmitsSyncPathID(t *testing.T) {
	boundA := &DirectoryUploadRule{
		BaseModel:      BaseModel{ID: 7},
		SyncPathId:     UintPtr(10),
		AccountId:      3,
		MonitorPath:    "/watch/media",
		RemoteRootPath: "/cloud/media",
		RemoteRootId:   "cid-root",
	}
	unbound := *boundA
	unbound.SyncPathId = nil
	reboundB := *boundA
	reboundB.SyncPathId = UintPtr(99)

	hashA := BuildDirectoryUploadScopeHash(boundA)
	hashUnbound := BuildDirectoryUploadScopeHash(&unbound)
	hashB := BuildDirectoryUploadScopeHash(&reboundB)
	if hashA == "" || hashA != hashUnbound || hashA != hashB {
		t.Fatalf("v2 scope_hash 应忽略 sync_path_id：boundA=%q unbound=%q reboundB=%q", hashA, hashUnbound, hashB)
	}

	hashV1A := BuildDirectoryUploadScopeHashV1(boundA, 10)
	hashV1B := BuildDirectoryUploadScopeHashV1(&reboundB, 99)
	if hashV1A == hashA || hashV1A == hashV1B {
		t.Fatalf("v1 scope_hash 应包含 sync_path_id 且区别于 v2：v2=%q v1A=%q v1B=%q", hashA, hashV1A, hashV1B)
	}

	differentRemote := *boundA
	differentRemote.RemoteRootPath = "/cloud/other"
	if BuildDirectoryUploadScopeHash(&differentRemote) == hashA {
		t.Fatal("修改 remote_root_path 后 v2 scope_hash 应变化")
	}
	differentMonitor := *boundA
	differentMonitor.MonitorPath = "/watch/other"
	if BuildDirectoryUploadScopeHash(&differentMonitor) == hashA {
		t.Fatal("修改 monitor_path 后 v2 scope_hash 应变化")
	}
	differentRule := *boundA
	differentRule.ID = 8
	if BuildDirectoryUploadScopeHash(&differentRule) == hashA {
		t.Fatal("修改 rule_id 后 v2 scope_hash 应变化")
	}
}

func TestFindDirectoryUploadProcessedForRuleV1BackwardLookupAndBackfill(t *testing.T) {
	tests := []struct {
		name           string
		lookupSyncPath *uint
	}{
		{name: "保持原绑定查找并回填v2", lookupSyncPath: UintPtr(10)},
		{name: "解绑为nil后仍命中v1并回填v2", lookupSyncPath: nil},
		{name: "换绑新同步目录后仍命中v1并回填v2", lookupSyncPath: UintPtr(25)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadProcessedFileTestDB(t)
			origRule := &DirectoryUploadRule{
				BaseModel:      BaseModel{ID: 12},
				SyncPathId:     UintPtr(10),
				AccountId:      5,
				MonitorPath:    "/watch/tv",
				RemoteRootPath: "/remote/tv",
				RemoteRootId:   "cid-tv",
			}
			rel := "Season 01/Episode 01.mkv"
			v1Scope := BuildDirectoryUploadScopeHashV1(origRule, 10)
			v1Key := BuildDirectoryUploadSourceKey(v1Scope, rel)
			legacy := &DirectoryUploadProcessedFile{
				RuleId:            origRule.ID,
				SyncPathId:        10,
				AccountId:         origRule.AccountId,
				ScopeHash:         v1Scope,
				SourceKey:         v1Key,
				RelativePath:      rel,
				LocalFullPath:     "/watch/tv/" + rel,
				SourceFingerprint: "v1:4096:1700000000",
				Result:            DirectoryUploadProcessedResultUploaded,
				UploadTaskId:      88,
			}
			if err := db.Db.Create(legacy).Error; err != nil {
				t.Fatalf("写入历史 v1 记录失败: %v", err)
			}

			lookupRule := *origRule
			lookupRule.SyncPathId = tt.lookupSyncPath
			found, err := FindDirectoryUploadProcessedForRule(&lookupRule, rel)
			if err != nil {
				t.Fatalf("FindDirectoryUploadProcessedForRule 失败: %v", err)
			}
			// Find* 必须保持纯只读，不能隐式改写数据库记录。
			if found.ID != legacy.ID || found.ScopeHash != v1Scope || found.SourceKey != v1Key {
				t.Fatalf("只读查找不应隐式修改 v1 键：got=(id=%d scope=%q key=%q) want=(id=%d scope=%q key=%q)",
					found.ID, found.ScopeHash, found.SourceKey, legacy.ID, v1Scope, v1Key)
			}
			var beforeBackfill DirectoryUploadProcessedFile
			if err := db.Db.First(&beforeBackfill, legacy.ID).Error; err != nil {
				t.Fatalf("读取只读查找后的记录失败: %v", err)
			}
			if beforeBackfill.ScopeHash != v1Scope || beforeBackfill.SourceKey != v1Key {
				t.Fatalf("FindDirectoryUploadProcessedForRule 不应隐式执行 UPDATE：got=(%q,%q) want=(%q,%q)",
					beforeBackfill.ScopeHash, beforeBackfill.SourceKey, v1Scope, v1Key)
			}

			// 显式调用 BackfillDirectoryUploadProcessedToV2 完成安全回填。
			v2Scope := BuildDirectoryUploadScopeHash(&lookupRule)
			v2Key := BuildDirectoryUploadSourceKey(v2Scope, rel)
			migrated, err := BackfillDirectoryUploadProcessedToV2(db.Db, found, v2Scope, v2Key)
			if err != nil {
				t.Fatalf("BackfillDirectoryUploadProcessedToV2 失败: %v", err)
			}
			if migrated.ID != legacy.ID || migrated.ScopeHash != v2Scope || migrated.SourceKey != v2Key {
				t.Fatalf("显式回填结果异常：got=(id=%d scope=%q key=%q) want=(id=%d scope=%q key=%q)",
					migrated.ID, migrated.ScopeHash, migrated.SourceKey, legacy.ID, v2Scope, v2Key)
			}

			var persisted DirectoryUploadProcessedFile
			if err := db.Db.First(&persisted, legacy.ID).Error; err != nil {
				t.Fatalf("读取回填记录失败: %v", err)
			}
			if persisted.ScopeHash != v2Scope || persisted.SourceKey != v2Key {
				t.Fatalf("数据库中记录未回填为 v2：got=(%q,%q) want=(%q,%q)",
					persisted.ScopeHash, persisted.SourceKey, v2Scope, v2Key)
			}
		})
	}
}

func TestBackfillDirectoryUploadProcessedToV2InsideTransactionHandlesConflictWithoutPoisoningTx(t *testing.T) {
	setupDirectoryUploadProcessedFileTestDB(t)

	rule := &DirectoryUploadRule{
		BaseModel:      BaseModel{ID: 21},
		SyncPathId:     UintPtr(10),
		AccountId:      5,
		MonitorPath:    "/watch/tx",
		RemoteRootPath: "/remote/tx",
		RemoteRootId:   "cid-tx",
	}
	rel := "movie.mkv"
	v1Scope := BuildDirectoryUploadScopeHashV1(rule, 10)
	v1Key := BuildDirectoryUploadSourceKey(v1Scope, rel)
	v2Scope := BuildDirectoryUploadScopeHash(rule)
	v2Key := BuildDirectoryUploadSourceKey(v2Scope, rel)

	legacy := &DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        10,
		AccountId:         rule.AccountId,
		ScopeHash:         v1Scope,
		SourceKey:         v1Key,
		RelativePath:      rel,
		SourceFingerprint: "v1:100:200",
		Result:            DirectoryUploadProcessedResultUploaded,
		UploadTaskId:      101,
	}
	existingV2 := &DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        10,
		AccountId:         rule.AccountId,
		ScopeHash:         v2Scope,
		SourceKey:         v2Key,
		RelativePath:      rel,
		SourceFingerprint: "v1:100:200",
		Result:            DirectoryUploadProcessedResultUploaded,
		UploadTaskId:      202,
	}
	if err := db.Db.Create(legacy).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(existingV2).Error; err != nil {
		t.Fatal(err)
	}

	// 在活跃事务内触发唯一索引冲突：通过 SavePoint/RollbackTo 隔离失败语句，确保后续查询/写入仍可执行（无 PG 25P02 事务毒化）。
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		got, err := BackfillDirectoryUploadProcessedToV2(tx, legacy, v2Scope, v2Key)
		if err != nil {
			return err
		}
		if got.ID != existingV2.ID || got.SourceKey != v2Key {
			t.Fatalf("唯一冲突后应返回权威 v2 记录：got=(id=%d key=%q) want=(id=%d key=%q)",
				got.ID, got.SourceKey, existingV2.ID, v2Key)
		}
		// 事务必须保持健康状态，后续读写均可正常提交。
		probe := &DirectoryUploadProcessedFile{
			RuleId:            rule.ID,
			AccountId:         rule.AccountId,
			ScopeHash:         v2Scope,
			SourceKey:         "post-conflict-tx-healthy-probe",
			RelativePath:      "probe.mkv",
			SourceFingerprint: "v1:1:1",
			Result:            DirectoryUploadProcessedResultUploaded,
		}
		return tx.Create(probe).Error
	}); err != nil {
		t.Fatalf("事务内冲突回填失败或毒化了外层事务: %v", err)
	}

	if _, err := FindDirectoryUploadProcessedBySourceKey("post-conflict-tx-healthy-probe"); err != nil {
		t.Fatalf("冲突恢复后同一事务的后续写入应已提交: %v", err)
	}
}

func TestBackfillDirectoryUploadProcessedToV2PropagatesNonConflictError(t *testing.T) {
	setupDirectoryUploadProcessedFileTestDB(t)

	legacy := &DirectoryUploadProcessedFile{
		RuleId:       30,
		AccountId:    5,
		ScopeHash:    "v1-scope",
		SourceKey:    "v1-key-non-conflict",
		RelativePath: "ep01.mkv",
		Result:       DirectoryUploadProcessedResultUploaded,
	}
	if err := db.Db.Create(legacy).Error; err != nil {
		t.Fatal(err)
	}

	injectedErr := errors.New("simulated disk io error")
	const cbName = "qms:test_backfill_non_conflict_err"
	if err := db.Db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "directory_upload_processed_files" {
			tx.AddError(injectedErr)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Db.Callback().Update().Remove(cbName)
	})

	_, err := BackfillDirectoryUploadProcessedToV2(db.Db, legacy, "v2-scope", "v2-key-non-conflict")
	if !errors.Is(err, injectedErr) {
		t.Fatalf("非冲突数据库错误不应被吞掉：got=%v want=%v", err, injectedErr)
	}
}

func TestBackfillDirectoryUploadProcessedToV2ConcurrentSQLiteRace(t *testing.T) {
	for _, tc := range []struct {
		name           string
		lookupSyncPath *uint
	}{
		{name: "同绑定并发回填", lookupSyncPath: UintPtr(12)},
		{name: "解绑后并发回填", lookupSyncPath: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldDB := db.Db
			testDB := db.InitSqlite3(filepath.Join(t.TempDir(), "backfill-race.db"))
			sqlDB, err := testDB.DB()
			if err != nil {
				t.Fatal(err)
			}
			db.Db = testDB
			t.Cleanup(func() {
				_ = sqlDB.Close()
				db.Db = oldDB
			})
			if err := db.Db.AutoMigrate(&DirectoryUploadProcessedFile{}); err != nil {
				t.Fatal(err)
			}

			origRule := &DirectoryUploadRule{
				BaseModel:      BaseModel{ID: 44},
				SyncPathId:     UintPtr(12),
				AccountId:      8,
				MonitorPath:    "/watch/concurrent",
				RemoteRootPath: "/remote/concurrent",
				RemoteRootId:   "cid-concurrent",
			}
			rel := "Season 01/ep01.mkv"
			v1Scope := BuildDirectoryUploadScopeHashV1(origRule, 12)
			v1Key := BuildDirectoryUploadSourceKey(v1Scope, rel)
			lookupRule := *origRule
			lookupRule.SyncPathId = tc.lookupSyncPath
			v2Scope := BuildDirectoryUploadScopeHash(&lookupRule)
			v2Key := BuildDirectoryUploadSourceKey(v2Scope, rel)

			legacy := &DirectoryUploadProcessedFile{
				RuleId:            origRule.ID,
				SyncPathId:        12,
				AccountId:         origRule.AccountId,
				ScopeHash:         v1Scope,
				SourceKey:         v1Key,
				RelativePath:      rel,
				SourceFingerprint: "v1:512:999",
				Result:            DirectoryUploadProcessedResultUploaded,
				UploadTaskId:      77,
			}
			if err := db.Db.Create(legacy).Error; err != nil {
				t.Fatal(err)
			}

			const workers = 12
			start := make(chan struct{})
			errCh := make(chan error, workers)
			var wg sync.WaitGroup
			for range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					rec, err := FindDirectoryUploadProcessedForRule(&lookupRule, rel)
					if err != nil {
						errCh <- err
						return
					}
					migrated, err := BackfillDirectoryUploadProcessedToV2(db.Db, rec, v2Scope, v2Key)
					if err != nil {
						errCh <- err
						return
					}
					if migrated.SourceKey != v2Key || migrated.ScopeHash != v2Scope {
						errCh <- errors.New("并发回填返回了非 v2 记录")
						return
					}
					errCh <- nil
				}()
			}
			close(start)
			wg.Wait()
			close(errCh)

			for err := range errCh {
				if err != nil {
					t.Fatalf("SQLite 并发 v1->v2 查找回填失败: %v", err)
				}
			}
			var count int64
			if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("source_key = ?", v2Key).Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if count != 1 {
				t.Fatalf("v2 记录数量 = %d，期望 1", count)
			}
		})
	}
}

func TestFindDirectoryUploadProcessedForRuleDoesNotMatchChangedScopeV1(t *testing.T) {
	setupDirectoryUploadProcessedFileTestDB(t)
	origRule := &DirectoryUploadRule{
		BaseModel:      BaseModel{ID: 15},
		SyncPathId:     UintPtr(10),
		AccountId:      5,
		MonitorPath:    "/watch/tv",
		RemoteRootPath: "/remote/tv-old",
		RemoteRootId:   "cid-old",
	}
	rel := "movie.mkv"
	v1Scope := BuildDirectoryUploadScopeHashV1(origRule, 10)
	v1Key := BuildDirectoryUploadSourceKey(v1Scope, rel)
	if err := db.Db.Create(&DirectoryUploadProcessedFile{
		RuleId:            origRule.ID,
		SyncPathId:        10,
		AccountId:         origRule.AccountId,
		ScopeHash:         v1Scope,
		SourceKey:         v1Key,
		RelativePath:      rel,
		SourceFingerprint: "v1:100:200",
		Result:            DirectoryUploadProcessedResultUploaded,
	}).Error; err != nil {
		t.Fatal(err)
	}

	changedRule := *origRule
	changedRule.SyncPathId = nil
	changedRule.RemoteRootPath = "/remote/tv-new"
	_, err := FindDirectoryUploadProcessedForRule(&changedRule, rel)
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("修改远端目录后不应误命中旧 v1 记录：err=%v", err)
	}
}

func TestCleanupDirectoryUploadProcessedFilesGuardsConcurrentTransitions(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	oldTS := now.Add(-48 * time.Hour).UnixMilli()
	freshTS := now.UnixMilli()

	cases := []struct {
		name          string
		initialResult DirectoryUploadProcessedResult
		setupTask     func(t *testing.T) uint
		onSelect      func(tx *gorm.DB, recordID uint, initialTaskID uint) (uint, error)
		wantResult    DirectoryUploadProcessedResult
	}{
		{
			name:          "failed_concurrently_transitions_to_uploaded",
			initialResult: DirectoryUploadProcessedResultFailed,
			onSelect: func(conn *gorm.DB, recordID uint, _ uint) (uint, error) {
				return 0, conn.Model(&DirectoryUploadProcessedFile{}).Where("id = ?", recordID).Updates(map[string]any{
					"result":       DirectoryUploadProcessedResultUploaded,
					"processed_at": freshTS,
					"last_seen_at": freshTS,
				}).Error
			},
			wantResult: DirectoryUploadProcessedResultUploaded,
		},
		{
			name:          "queued_concurrently_transitions_to_remote_exists",
			initialResult: DirectoryUploadProcessedResultQueued,
			onSelect: func(conn *gorm.DB, recordID uint, _ uint) (uint, error) {
				return 0, conn.Model(&DirectoryUploadProcessedFile{}).Where("id = ?", recordID).Updates(map[string]any{
					"result":       DirectoryUploadProcessedResultRemoteExists,
					"processed_at": freshTS,
					"last_seen_at": freshTS,
				}).Error
			},
			wantResult: DirectoryUploadProcessedResultRemoteExists,
		},
		{
			name:          "queued_reclaimed_in_place_to_new_active_task",
			initialResult: DirectoryUploadProcessedResultQueued,
			setupTask: func(t *testing.T) uint {
				t.Helper()
				failedTask := &DbUploadTask{Status: UploadStatusFailed}
				if err := db.Db.Create(failedTask).Error; err != nil {
					t.Fatal(err)
				}
				return failedTask.ID
			},
			onSelect: func(conn *gorm.DB, recordID uint, _ uint) (uint, error) {
				newTask := &DbUploadTask{Status: UploadStatusPending}
				if err := conn.Create(newTask).Error; err != nil {
					return 0, err
				}
				err := conn.Model(&DirectoryUploadProcessedFile{}).Where("id = ?", recordID).Updates(map[string]any{
					"upload_task_id": newTask.ID,
					"processed_at":   freshTS,
					"last_seen_at":   freshTS,
				}).Error
				return newTask.ID, err
			},
			wantResult: DirectoryUploadProcessedResultQueued,
		},
		{
			name:          "queued_failed_task_concurrently_retried_to_pending",
			initialResult: DirectoryUploadProcessedResultQueued,
			setupTask: func(t *testing.T) uint {
				t.Helper()
				failedTask := &DbUploadTask{Status: UploadStatusFailed}
				if err := db.Db.Create(failedTask).Error; err != nil {
					t.Fatal(err)
				}
				return failedTask.ID
			},
			onSelect: func(conn *gorm.DB, _ uint, initialTaskID uint) (uint, error) {
				err := conn.Model(&DbUploadTask{}).Where("id = ?", initialTaskID).Update("status", UploadStatusPending).Error
				return initialTaskID, err
			},
			wantResult: DirectoryUploadProcessedResultQueued,
		},
		{
			name:          "awaiting_strm_concurrently_transitions_to_uploaded",
			initialResult: DirectoryUploadProcessedResultUploadedPendingStrm,
			onSelect: func(conn *gorm.DB, recordID uint, _ uint) (uint, error) {
				return 0, conn.Model(&DirectoryUploadProcessedFile{}).Where("id = ?", recordID).Updates(map[string]any{
					"result":       DirectoryUploadProcessedResultUploaded,
					"processed_at": freshTS,
					"last_seen_at": freshTS,
				}).Error
			},
			wantResult: DirectoryUploadProcessedResultUploaded,
		},
		{
			name:          "remote_exists_pending_strm_reclaimed_in_place_to_new_live_task",
			initialResult: DirectoryUploadProcessedResultRemoteExistsPendingStrm,
			setupTask: func(t *testing.T) uint {
				t.Helper()
				return 9999
			},
			onSelect: func(conn *gorm.DB, recordID uint, _ uint) (uint, error) {
				liveTask := &DbUploadTask{Status: UploadStatusCompleted}
				if err := conn.Create(liveTask).Error; err != nil {
					return 0, err
				}
				err := conn.Model(&DirectoryUploadProcessedFile{}).Where("id = ?", recordID).Updates(map[string]any{
					"upload_task_id": liveTask.ID,
					"processed_at":   freshTS,
					"last_seen_at":   freshTS,
				}).Error
				return liveTask.ID, err
			},
			wantResult: DirectoryUploadProcessedResultRemoteExistsPendingStrm,
		},
		{
			name:          "successful_concurrently_refreshes_last_seen_at",
			initialResult: DirectoryUploadProcessedResultUploaded,
			onSelect: func(conn *gorm.DB, recordID uint, _ uint) (uint, error) {
				return 0, conn.Model(&DirectoryUploadProcessedFile{}).Where("id = ?", recordID).Updates(map[string]any{
					"last_seen_at": freshTS,
				}).Error
			},
			wantResult: DirectoryUploadProcessedResultUploaded,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupDirectoryUploadProcessedFileTestDB(t)
			var initialTaskID uint
			if tc.setupTask != nil {
				initialTaskID = tc.setupTask(t)
			}
			record := &DirectoryUploadProcessedFile{
				SourceKey:         "toctou-" + tc.name,
				LocalFullPath:     filepath.Join(t.TempDir(), "missing.mkv"),
				SourceFingerprint: "v1:100:200",
				Result:            tc.initialResult,
				UploadTaskId:      initialTaskID,
				ProcessedAt:       oldTS,
				LastSeenAt:        oldTS,
			}
			if err := db.Db.Create(record).Error; err != nil {
				t.Fatal(err)
			}

			// Simulate a concurrent transition right before DELETE begins its transaction.
			const cbName = "test:simulate_concurrent_processed_transition"
			var injected bool
			var wantTaskID uint
			if err := db.Db.Callback().Delete().Before("gorm:begin_transaction").Register(cbName, func(tx *gorm.DB) {
				if injected {
					return
				}
				if _, ok := tx.Statement.Dest.(*DirectoryUploadProcessedFile); !ok {
					return
				}
				injected = true
				conn := db.Db.Session(&gorm.Session{NewDB: true})
				var err error
				wantTaskID, err = tc.onSelect(conn, record.ID, initialTaskID)
				if err != nil {
					tx.AddError(err)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Db.Callback().Delete().Remove(cbName) })

			deleted, err := CleanupDirectoryUploadProcessedFiles(now, 24*time.Hour)
			if err != nil {
				t.Fatalf("CleanupDirectoryUploadProcessedFiles failed: %v", err)
			}
			if !injected {
				t.Fatal("cleanup did not reach DELETE callback for test record")
			}
			if deleted != 0 {
				t.Fatalf("cleanup deleted %d rows, want 0 (concurrently transitioned record must survive)", deleted)
			}
			var surviving DirectoryUploadProcessedFile
			if err := db.Db.First(&surviving, record.ID).Error; err != nil {
				t.Fatalf("concurrently transitioned record was erroneously deleted: %v", err)
			}
			if surviving.Result != tc.wantResult {
				t.Fatalf("surviving.Result = %q, want %q", surviving.Result, tc.wantResult)
			}
			if surviving.UploadTaskId != wantTaskID {
				t.Fatalf("surviving.UploadTaskId = %d, want %d", surviving.UploadTaskId, wantTaskID)
			}
		})
	}
}
