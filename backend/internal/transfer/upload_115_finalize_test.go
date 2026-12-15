package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"

	"gorm.io/gorm"
)

func TestUpload115CallbackKeepsResultAndSafeFailureReason(t *testing.T) {
	for _, success := range []bool{false, true} {
		t.Run(fmt.Sprintf("success=%t", success), func(t *testing.T) {
			setupUpload115ProcessedTestDB(t)
			oldUpload, oldLogger, oldLevel := upload115MultipartWithResult, helpers.V115Log, helpers.ConfiguredLogLevel()
			t.Cleanup(func() {
				upload115MultipartWithResult, helpers.V115Log = oldUpload, oldLogger
				helpers.SetGlobalLogLevel(oldLevel)
			})
			var output bytes.Buffer
			helpers.V115Log = &helpers.QLogger{Logger: log.New(&output, "", 0)}
			helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
			message := ""
			if !success {
				message = "目标目录不存在 access_token=callback-fixture-token"
			}
			callback := map[string]any{"state": success, "message": message, "data": map[string]any{
				"file_id": "completed-file", "pick_code": "completed-pick", "parent_id": "parent", "sha1": "remote-sha1", "size": 512, "mtime": 123,
			}}
			calls := 0
			upload115MultipartWithResult = func(_ context.Context, _ *v115open.OpenClient, input v115open.UploadMultipartInput) (v115open.OSSMultipartUploadResult, error) {
				calls++
				if input.Bucket != "bucket" || input.Object != "object" || input.Callback != "callback-input" {
					t.Fatalf("日志改变了上传输入: %+v", input)
				}
				return v115open.OSSMultipartUploadResult{CallbackResult: callback, UploadId: "upload-id", PartSize: 256, TotalParts: 2, UploadedParts: 2, UploadedBytes: 512}, nil
			}
			task := &models.DbUploadTask{FileName: "movie.mkv", FileSize: 512, Status: models.UploadStatusUploading}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			session := &models.UploadSession{UploadTaskId: task.ID, Bucket: "bucket", Object: "object", Callback: "callback-input"}
			if err := session.Save(); err != nil {
				t.Fatal(err)
			}
			result, err := (Open115UploadRunner{}).UploadMultipart(t.Context(), task, nil, session, Upload115LocalFileInfo{FileSize: 512})
			saved, readErr := models.GetUploadSessionByUploadTaskId(task.ID)
			if readErr != nil || calls != 1 || callback["message"] != message || saved.UploadId != "upload-id" || saved.UploadedBytes != 512 {
				t.Fatalf("callback处理改变输入或上传状态: session=%+v err=%v calls=%d", saved, readErr, calls)
			}
			if success {
				if err != nil || result.CompletedRemoteFileId != "completed-file" || result.CompletedSha1 != "remote-sha1" || saved.Status != models.UploadSessionStatusCompleted || saved.CompletedMtime != 123_000 {
					t.Fatalf("成功 callback 结果被改变: result=%+v session=%+v err=%v", result, saved, err)
				}
			} else {
				wantSafeErr := helpers.SafeLogError(err)
				if err == nil || saved.Status != models.UploadSessionStatusFailed || saved.CompleteCallbackError != wantSafeErr || !strings.Contains(saved.CompleteCallbackError, "目标目录不存在") || strings.Contains(saved.CompleteCallbackError, "callback-fixture-token") || !strings.Contains(err.Error(), message) {
					t.Fatalf("失败 callback 结果丢失或未脱敏: session=%+v err=%v", saved, err)
				}
				if got := output.String(); !strings.Contains(got, "目标目录不存在") || !strings.Contains(got, "upload-id") || strings.Contains(got, "callback-fixture-token") {
					t.Fatalf("callback日志缺少可读原因或泄露凭据: %s", got)
				}
			}
		})
	}
}

func setupUpload115ProcessedTestDB(t *testing.T) {
	t.Helper()
	oldDB, oldLogger := db.Db, helpers.AppLogger
	if helpers.AppLogger == nil {
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	}
	testDB := db.InitSqlite3(filepath.Join(t.TempDir(), "upload.db"))
	if err := testDB.Exec("PRAGMA synchronous = OFF").Error; err != nil {
		t.Fatalf("设置测试 SQLite synchronous 失败: %v", err)
	}
	if err := testDB.Exec("PRAGMA temp_store = MEMORY").Error; err != nil {
		t.Fatalf("设置测试 SQLite temp_store 失败: %v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("读取测试数据库连接失败: %v", err)
	}
	// 生产 SQLite 固定单连接；用测试 deadline 将嵌套连接死锁转为可诊断失败。
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	db.Db = testDB.WithContext(ctx)
	t.Cleanup(func() {
		cancel()
		_ = sqlDB.Close()
		db.Db, helpers.AppLogger = oldDB, oldLogger
	})
	if got := sqlDB.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("SQLite 最大连接数 = %d，期望生产配置 1", got)
	}
	if err := db.Db.AutoMigrate(&models.DbUploadTask{}, &models.UploadSession{}, &models.DirectoryUploadProcessedFile{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
}

func TestApplyUpload115TaskResultOnlyPersistsRemoteSHA1(t *testing.T) {
	task := &models.DbUploadTask{}
	ApplyUpload115TaskResult(task, Upload115TaskResult{
		CompletedRemoteFileId: "remote-file",
		CompletedPickCode:     "remote-pick",
		CompletedSha1:         "local-checkpoint-sha1",
	})
	if task.RemoteSha1 != "" {
		t.Fatalf("不应将内部 checkpoint SHA1 写入任务公开字段，got %q", task.RemoteSha1)
	}

	ApplyUpload115TaskResult(task, Upload115TaskResult{
		CompletedRemoteFileId: "remote-file",
		CompletedPickCode:     "remote-pick",
		CompletedSha1:         "local-checkpoint-sha1",
		RemoteSha1:            "remote-sha1",
	})
	if task.RemoteFileId != "remote-file" || task.RemotePickCode != "remote-pick" || task.RemoteSha1 != "remote-sha1" {
		t.Fatalf("上传完成身份 = %+v", task)
	}
}

func TestEnqueueHistoricalStrmUploadResolvesPathWithoutBackfillingTask(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&models.Account{}, &models.StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移账号和 STRM 任务表失败: %v", err)
	}
	account := &models.Account{SourceType: models.SourceType115}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	sqlDB, err := db.Db.DB()
	if err != nil {
		t.Fatal(err)
	}
	oldResolver := get115FileDetailByCid
	detailCalls := 0
	get115FileDetailByCid = func(_ context.Context, _ *v115open.OpenClient, fileID string) (*v115open.FileDetail, error) {
		detailCalls++
		if fileID != "completed-file-id" {
			t.Fatalf("查询文件 ID = %s，期望 completed-file-id", fileID)
		}
		if got := sqlDB.Stats().InUse; got != 0 {
			t.Fatalf("查询远端详情时占用 %d 个连接，期望在事务外准备信息", got)
		}
		return &v115open.FileDetail{FileId: fileID, FileName: "movie.mkv", Path: "/remote/show/movie.mkv"}, nil
	}
	t.Cleanup(func() {
		get115FileDetailByCid = oldResolver
	})

	task := &models.DbUploadTask{
		Source:         models.UploadSourceStrm,
		SourceType:     models.SourceType115,
		SyncPathId:     1,
		AccountId:      account.ID,
		RemoteFileId:   "completed-file-id",
		RemotePickCode: "completed-pick-code",
		FileName:       "movie.mkv",
		UploadResult:   models.UploadResultMultipartUploaded,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	if err := db.Db.Create(&models.UploadSession{
		UploadTaskId:      task.ID,
		CompletedParentId: "completed-parent",
		CompletedSize:     2048,
		CompletedSha1:     "checkpoint-sha1",
		CompletedMtime:    123456,
	}).Error; err != nil {
		t.Fatalf("创建上传会话失败: %v", err)
	}

	if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err != nil {
		t.Fatalf("历史 STRM 上传创建后处理任务失败: %v", err)
	}
	var strmTask models.StrmGenerationTask
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&strmTask).Error; err != nil {
		t.Fatalf("读取 STRM 任务失败: %v", err)
	}
	if strmTask.Path != "/remote/show" || detailCalls != 1 {
		t.Fatalf("STRM 任务 = %+v，期望使用远端详情目录", strmTask)
	}
	if strmTask.ParentId != "completed-parent" || strmTask.FileSize != 2048 ||
		strmTask.Sha1 != "checkpoint-sha1" || strmTask.Mtime != 123456 {
		t.Fatalf("STRM 任务 = %+v，期望保留上传会话恢复信息", strmTask)
	}
	var gotTask models.DbUploadTask
	if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if task.RemoteFullPath != "" || task.RemoteSha1 != "" || gotTask.RemoteFullPath != "" || gotTask.RemoteSha1 != "" {
		t.Fatalf("STRM 恢复信息不应回写上传任务路径或 SHA1，got %+v", gotTask)
	}
}

func TestEnqueueHistoricalStrmUploadFailsWithoutCreatingInvalidPathTask(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&models.StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移 STRM 任务表失败: %v", err)
	}
	oldResolver := get115FileDetailByCid
	get115FileDetailByCid = func(context.Context, *v115open.OpenClient, string) (*v115open.FileDetail, error) {
		return nil, errors.New("remote detail unavailable")
	}
	t.Cleanup(func() {
		get115FileDetailByCid = oldResolver
	})

	task := &models.DbUploadTask{
		Source:       models.UploadSourceStrm,
		SourceType:   models.SourceType115,
		SyncPathId:   1,
		AccountId:    1,
		RemoteFileId: "completed-file-id",
		FileName:     "movie.mkv",
		UploadResult: models.UploadResultMultipartUploaded,
		Account:      &models.Account{ID: 1, SourceType: models.SourceType115},
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}

	if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err == nil {
		t.Fatal("远端详情查询失败时应拒绝创建 STRM 任务")
	}
	var count int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&count).Error; err != nil {
		t.Fatalf("统计 STRM 任务失败: %v", err)
	}
	if count != 0 {
		t.Fatalf("不应创建使用空路径或文件 ID 路径的 STRM 任务，got %d", count)
	}
}

func TestEnqueuePathBasedStrmUploadAllowsPathOnlyCompletion(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&models.StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移 STRM 任务表失败: %v", err)
	}

	for _, sourceType := range []models.SourceType{models.SourceTypeBaiduPan, models.SourceTypeOpenList} {
		t.Run(string(sourceType), func(t *testing.T) {
			task := &models.DbUploadTask{
				Source:         models.UploadSourceStrm,
				SourceType:     sourceType,
				SyncPathId:     1,
				AccountId:      1,
				RemoteFullPath: "/remote/show/movie.mkv",
				FileName:       "movie.mkv",
				UploadResult:   models.UploadResultMultipartUploaded,
			}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatalf("创建路径型上传任务失败: %v", err)
			}

			if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err != nil {
				t.Fatalf("路径型完成任务创建 STRM 后处理失败: %v", err)
			}
			var strmTask models.StrmGenerationTask
			if err := db.Db.Where("upload_task_id = ?", task.ID).First(&strmTask).Error; err != nil {
				t.Fatalf("缺少稳定 ID 但有完整路径时仍应创建 STRM 后处理任务: %v", err)
			}
			if strmTask.FileId != "" || strmTask.Path != "/remote/show" {
				t.Fatalf("路径型 STRM 任务 = %+v，期望保留空稳定 ID 和远端父路径", strmTask)
			}
		})
	}
}

func TestEnqueueBaiduStrmUploadUsesImmediateUploadMetadata(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&models.StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移 STRM 任务表失败: %v", err)
	}

	task := &models.DbUploadTask{
		Source:         models.UploadSourceStrm,
		SourceType:     models.SourceTypeBaiduPan,
		SyncPathId:     1,
		AccountId:      1,
		RemoteFileId:   "baidu-new-fs-id",
		RemoteFullPath: "/remote/show/movie.mkv",
		FileName:       "movie.mkv",
		FileSize:       2048,
		UploadResult:   models.UploadResultMultipartUploaded,
	}
	task.SetBaiduUploadMtime(234567)
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建百度上传任务失败: %v", err)
	}

	if err := task.EnqueueStrmGenerationAfterUpload(); err != nil {
		t.Fatalf("百度上传创建 STRM 后处理失败: %v", err)
	}
	var strmTask models.StrmGenerationTask
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&strmTask).Error; err != nil {
		t.Fatalf("百度上传缺少 STRM 后处理任务: %v", err)
	}
	if strmTask.FileId != "baidu-new-fs-id" ||
		strmTask.PickCode != "baidu-new-fs-id" ||
		strmTask.ParentId != "/remote/show" ||
		strmTask.Path != "/remote/show" ||
		strmTask.Mtime != 234567 {
		t.Fatalf("百度 STRM 任务 = %+v，期望使用上传响应 fs_id、mtime 和完整路径", strmTask)
	}
	if task.RemotePickCode != "" || task.RemotePathId != "" {
		t.Fatalf("百度公开上传字段不应复用内部 STRM 定位值: %+v", task)
	}
}

func TestEnqueueHistoricalPathBasedStrmUploadUsesSyncFilePath(t *testing.T) {
	for _, sourceType := range []models.SourceType{models.SourceTypeBaiduPan, models.SourceTypeOpenList} {
		t.Run(string(sourceType), func(t *testing.T) {
			setupUpload115ProcessedTestDB(t)
			if err := db.Db.AutoMigrate(&models.SyncFile{}, &models.StrmGenerationTask{}); err != nil {
				t.Fatalf("迁移 SyncFile 和 STRM 任务表失败: %v", err)
			}

			syncFile := &models.SyncFile{
				SyncPathId:    1,
				AccountId:     1,
				SourceType:    sourceType,
				FileId:        "stable-file-id",
				ParentId:      "stable-parent-id",
				RemoteDirPath: "/remote/show",
				FileName:      "movie.mkv",
				FileSize:      2048,
			}
			if err := db.Db.Create(syncFile).Error; err != nil {
				t.Fatalf("创建关联 SyncFile 失败: %v", err)
			}

			task := &models.DbUploadTask{
				Source:       models.UploadSourceStrm,
				SourceType:   sourceType,
				SyncFileId:   syncFile.ID,
				UploadResult: models.UploadResultMultipartUploaded,
			}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatalf("创建历史路径型上传任务失败: %v", err)
			}

			if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err != nil {
				t.Fatalf("历史路径型任务使用关联 SyncFile 路径创建 STRM 失败: %v", err)
			}
			var strmTask models.StrmGenerationTask
			if err := db.Db.Where("upload_task_id = ?", task.ID).First(&strmTask).Error; err != nil {
				t.Fatalf("历史路径型任务有关联 SyncFile 路径时仍应创建 STRM 后处理: %v", err)
			}
			if strmTask.Path != "/remote/show" || strmTask.FileName != "movie.mkv" {
				t.Fatalf("STRM 任务路径 = %+v，期望使用关联 SyncFile 路径", strmTask)
			}
		})
	}
}

func TestUpload115CompletionMarksDirectoryMonitorProcessedUploaded(t *testing.T) {
	tests := []struct {
		name   string
		result Upload115TaskResult
	}{
		{
			name: "秒传完成标记 uploaded",
			result: Upload115TaskResult{
				UploadResult:          models.UploadResultRapidUpload,
				UploadedBytes:         1024,
				CompletedRemoteFileId: "file-rapid",
				CompletedPickCode:     "pick-rapid",
			},
		},
		{
			name: "分片完成标记 uploaded",
			result: Upload115TaskResult{
				UploadResult:          models.UploadResultMultipartUploaded,
				UploadedBytes:         2048,
				CompletedRemoteFileId: "file-multipart",
				CompletedPickCode:     "pick-multipart",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupUpload115ProcessedTestDB(t)
			if err := db.Db.AutoMigrate(&models.StrmGenerationTask{}); err != nil {
				t.Fatalf("迁移 STRM 任务表失败: %v", err)
			}
			localPath := t.TempDir() + "/movie.mkv"
			if err := os.WriteFile(localPath, []byte("movie"), 0o644); err != nil {
				t.Fatalf("创建本地测试文件失败: %v", err)
			}
			info, err := os.Stat(localPath)
			if err != nil {
				t.Fatalf("读取本地测试文件失败: %v", err)
			}
			fingerprint := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
			task := &models.DbUploadTask{
				Source:            models.UploadSourceDirectoryMonitor,
				SourceType:        models.SourceType115,
				SyncPathId:        1,
				AccountId:         1,
				LocalFullPath:     localPath,
				RemoteFullPath:    "/remote/movie.mkv",
				RemotePathId:      "parent-1",
				FileName:          "movie.mkv",
				SourceFingerprint: fingerprint,
				Status:            models.UploadStatusPending,
				Account:           &models.Account{ID: 1, SourceType: models.SourceType115, Name: "115"},
			}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatalf("创建上传任务失败: %v", err)
			}
			record := &models.DirectoryUploadProcessedFile{
				SourceKey:         "source-key-uploaded",
				SourceFingerprint: task.SourceFingerprint,
				Result:            models.DirectoryUploadProcessedResultQueued,
				UploadTaskId:      task.ID,
				ProcessedAt:       time.Unix(100, 0).UTC().UnixMilli(),
				LastSeenAt:        time.Unix(100, 0).UTC().UnixMilli(),
			}
			if err := db.Db.Create(record).Error; err != nil {
				t.Fatalf("创建 processed 记录失败: %v", err)
			}
			SetUpload115RunnerForTesting(t, fakeUpload115Runner{result: tt.result})

			task.Upload()

			var got models.DirectoryUploadProcessedFile
			if err := db.Db.Where("upload_task_id = ?", task.ID).First(&got).Error; err != nil {
				t.Fatalf("读取 processed 记录失败: %v", err)
			}
			if got.Result != models.DirectoryUploadProcessedResultUploaded || got.ProcessedAt <= record.ProcessedAt || got.LastSeenAt <= record.LastSeenAt {
				t.Fatalf("processed 记录 = %+v，期望 STRM 入队成功后标记 uploaded 并更新时间", got)
			}
			var strmTask models.StrmGenerationTask
			if err := db.Db.Where("upload_task_id = ?", task.ID).First(&strmTask).Error; err != nil {
				t.Fatalf("读取 STRM 任务失败: %v", err)
			}
			if strmTask.Status != models.StrmGenerationStatusPending || strmTask.FileId == "" {
				t.Fatalf("STRM 任务 = %+v，期望入队待处理", strmTask)
			}
			var gotTask models.DbUploadTask
			if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
				t.Fatalf("读取上传任务失败: %v", err)
			}
			if gotTask.Status != models.UploadStatusCompleted {
				t.Fatalf("上传任务状态 = %s，期望 completed，错误：%s", gotTask.Status.String(), gotTask.Error)
			}
		})
	}
}

func TestUpload115CompletionDoesNotAdvanceDirectoryLedgerWhenFinalizePersistFails(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&models.StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移 STRM 任务表失败: %v", err)
	}
	localPath := filepath.Join(t.TempDir(), "movie.mkv")
	if err := os.WriteFile(localPath, []byte("movie"), 0o644); err != nil {
		t.Fatalf("创建本地测试文件失败: %v", err)
	}
	info, err := os.Stat(localPath)
	if err != nil {
		t.Fatalf("读取本地测试文件失败: %v", err)
	}
	task := &models.DbUploadTask{
		Source:            models.UploadSourceDirectoryMonitor,
		SourceType:        models.SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		LocalFullPath:     localPath,
		RemoteFullPath:    "/remote/movie.mkv",
		RemotePathId:      "parent-1",
		FileName:          "movie.mkv",
		SourceFingerprint: models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano()),
		Status:            models.UploadStatusPending,
		Account:           &models.Account{ID: 1, SourceType: models.SourceType115, Name: "115"},
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	if err := db.Db.Create(&models.DirectoryUploadProcessedFile{
		SourceKey:         "source-key-finalize-persist-failed",
		SourceFingerprint: task.SourceFingerprint,
		Result:            models.DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
		ProcessedAt:       time.Unix(100, 0).UTC().UnixMilli(),
		LastSeenAt:        time.Unix(100, 0).UTC().UnixMilli(),
	}).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}
	SetUpload115RunnerForTesting(t, fakeUpload115Runner{result: Upload115TaskResult{
		UploadResult:          models.UploadResultMultipartUploaded,
		UploadedBytes:         info.Size(),
		CompletedRemoteFileId: "file-finalize-failed",
		CompletedPickCode:     "pick-finalize-failed",
		CompletedParentId:     "parent-1",
		CompletedSize:         info.Size(),
	}})
	callbackName := "qms:test_fail_pending_finalize"
	if err := db.Db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement == nil || tx.Statement.Table != "upload_tasks" {
			return
		}
		switch dest := tx.Statement.Dest.(type) {
		case *models.DbUploadTask:
			if dest.Status == models.UploadStatusRemoteCompletedPendingFinalize {
				tx.AddError(errors.New("inject finalize persist failure"))
			}
		case map[string]any:
			if st, ok := dest["status"]; ok && st == models.UploadStatusRemoteCompletedPendingFinalize {
				tx.AddError(errors.New("inject finalize persist failure"))
			}
		}
	}); err != nil {
		t.Fatalf("注册测试 callback 失败: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Db.Callback().Update().Remove(callbackName)
	})

	task.Upload()

	var gotRecord models.DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&gotRecord).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if gotRecord.Result != models.DirectoryUploadProcessedResultQueued {
		t.Fatalf("processed result = %s，期望完成状态持久化失败时仍保持 queued", gotRecord.Result)
	}
	var strmCount int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("upload_task_id = ?", task.ID).Count(&strmCount).Error; err != nil {
		t.Fatalf("统计 STRM 任务失败: %v", err)
	}
	if strmCount != 0 {
		t.Fatalf("STRM 任务数量 = %d，期望完成状态未持久化时不入队", strmCount)
	}
	var gotTask models.DbUploadTask
	if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if gotTask.Status == models.UploadStatusCompleted {
		t.Fatalf("上传任务状态 = %s，期望完成状态持久化失败时不标记 completed", gotTask.Status.String())
	}
}

func TestUpload115CompletionMarksDirectoryMonitorProcessedPendingStrmBeforeEnqueue(t *testing.T) {
	tests := []struct {
		name       string
		result     models.UploadResult
		wantResult models.DirectoryUploadProcessedResult
	}{
		{name: "上传完成等待 STRM", result: models.UploadResultMultipartUploaded, wantResult: models.DirectoryUploadProcessedResultUploadedPendingStrm},
		{name: "远端已存在等待 STRM", result: models.UploadResultRemoteExists, wantResult: models.DirectoryUploadProcessedResultRemoteExistsPendingStrm},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupUpload115ProcessedTestDB(t)
			task := &models.DbUploadTask{
				Source:            models.UploadSourceDirectoryMonitor,
				SourceFingerprint: "v1:1024:100",
				Status:            models.UploadStatusCompleted,
				UploadResult:      tt.result,
			}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatalf("创建上传任务失败: %v", err)
			}
			record := &models.DirectoryUploadProcessedFile{
				SourceKey:         "source-key-" + tt.name,
				SourceFingerprint: task.SourceFingerprint,
				Result:            models.DirectoryUploadProcessedResultQueued,
				UploadTaskId:      task.ID,
				ProcessedAt:       time.Unix(100, 0).UTC().UnixMilli(),
				LastSeenAt:        time.Unix(100, 0).UTC().UnixMilli(),
			}
			if err := db.Db.Create(record).Error; err != nil {
				t.Fatalf("创建 processed 记录失败: %v", err)
			}

			if err := MarkDirectoryUploadProcessedAfterUploadComplete(task); err != nil {
				t.Fatalf("标记上传完成等待 STRM 失败: %v", err)
			}

			var got models.DirectoryUploadProcessedFile
			if err := db.Db.Where("upload_task_id = ?", task.ID).First(&got).Error; err != nil {
				t.Fatalf("读取 processed 记录失败: %v", err)
			}
			if got.Result != tt.wantResult {
				t.Fatalf("processed result = %s，期望 %s", got.Result, tt.wantResult)
			}
		})
	}
}

func TestUpload115SkippedAfterRapidWaitDoesNotMarkDirectoryMonitorProcessedUploaded(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	task := &models.DbUploadTask{
		Source:            models.UploadSourceDirectoryMonitor,
		SourceType:        models.SourceType115,
		LocalFullPath:     "/watch/movie.mkv",
		SourceFingerprint: "v1:1024:100",
		Status:            models.UploadStatusUploading,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	record := &models.DirectoryUploadProcessedFile{
		SourceKey:         "source-key-skipped",
		SourceFingerprint: task.SourceFingerprint,
		Result:            models.DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
		ProcessedAt:       time.Unix(100, 0).UTC().UnixMilli(),
		LastSeenAt:        time.Unix(100, 0).UTC().UnixMilli(),
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	ApplyUpload115TaskResult(task, Upload115TaskResult{
		UploadResult: models.UploadResultSkippedAfterRapidWait,
	})
	task.Complete()
	if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err != nil {
		t.Fatalf("skipped_after_rapid_wait 应跳过 STRM 入队: %v", err)
	}
	if err := MarkDirectoryUploadProcessedAfterStrmWithDB(db.Db, task); err != nil {
		t.Fatalf("skipped_after_rapid_wait 标记 processed 失败: %v", err)
	}

	var got models.DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&got).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if got.Result != models.DirectoryUploadProcessedResultQueued {
		t.Fatalf("processed result = %s，期望 skipped_after_rapid_wait 不标记为 uploaded", got.Result)
	}
}

func TestUpload115StrmEnqueueFailureDoesNotMarkDirectoryMonitorProcessedFailed(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	task := &models.DbUploadTask{
		Source:            models.UploadSourceDirectoryMonitor,
		SourceType:        models.SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		LocalFullPath:     "/watch/movie.mkv",
		RemoteFullPath:    "/remote/movie.mkv",
		RemotePathId:      "parent-1",
		FileName:          "movie.mkv",
		FileSize:          1024,
		SourceFingerprint: "v1:1024:100",
		Status:            models.UploadStatusUploading,
		UploadResult:      models.UploadResultRapidUpload,
		RemoteFileId:      "file-rapid",
		RemotePickCode:    "pick-rapid",
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	record := &models.DirectoryUploadProcessedFile{
		SourceKey:         "source-key-strm-failed",
		SourceFingerprint: task.SourceFingerprint,
		Result:            models.DirectoryUploadProcessedResultUploadedPendingStrm,
		UploadTaskId:      task.ID,
		ProcessedAt:       time.Unix(100, 0).UTC().UnixMilli(),
		LastSeenAt:        time.Unix(100, 0).UTC().UnixMilli(),
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed()
	if err == nil {
		t.Fatal("STRM 表缺失时入队应失败")
	}

	var got models.DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&got).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if got.Result != models.DirectoryUploadProcessedResultStrmEnqueueFailed {
		t.Fatalf("processed result = %s，期望 STRM 入队失败标记为 strm_enqueue_failed", got.Result)
	}
}

func TestUpload115StrmEnqueueRollsBackWhenDirectoryLedgerUpdateFails(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&models.StrmGenerationTask{}); err != nil {
		t.Fatal(err)
	}
	task := &models.DbUploadTask{
		Source:            models.UploadSourceDirectoryMonitor,
		SourceType:        models.SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		RemoteFullPath:    "/remote/movie.mkv",
		FileName:          "movie.mkv",
		SourceFingerprint: "v1:1024:100",
		Status:            models.UploadStatusCompleted,
		UploadResult:      models.UploadResultMultipartUploaded,
		RemoteFileId:      "completed-file-id",
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(&models.DirectoryUploadProcessedFile{
		SourceKey:         "source-key-ledger-failure",
		SourceFingerprint: task.SourceFingerprint,
		Result:            models.DirectoryUploadProcessedResultUploadedPendingStrm,
		UploadTaskId:      task.ID,
	}).Error; err != nil {
		t.Fatal(err)
	}
	ledgerErr := errors.New("inject directory ledger update failure")
	failLedger := true
	var insertedInTransaction int64
	callbackName := "qms:test_fail_strm_directory_ledger"
	if err := db.Db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if !failLedger || tx.Statement.Schema == nil || tx.Statement.Schema.Name != "DirectoryUploadProcessedFile" {
			return
		}
		updates, ok := tx.Statement.Dest.(map[string]any)
		if !ok || updates["result"] != models.DirectoryUploadProcessedResultUploaded {
			return
		}
		if err := tx.Session(&gorm.Session{NewDB: true}).Model(&models.StrmGenerationTask{}).
			Where("upload_task_id = ?", task.ID).Count(&insertedInTransaction).Error; err != nil {
			tx.AddError(err)
			return
		}
		tx.AddError(ledgerErr)
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Update().Remove(callbackName) })

	if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); !errors.Is(err, ledgerErr) {
		t.Fatalf("账本更新失败应返回原错误，got %v", err)
	}
	if insertedInTransaction != 1 {
		t.Fatalf("账本写入前事务内 STRM 任务数 = %d，期望 1", insertedInTransaction)
	}
	var count int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("upload_task_id = ?", task.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("账本失败后 STRM 任务数 = %d，期望插入回滚", count)
	}
	var record models.DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&record).Error; err != nil {
		t.Fatal(err)
	}
	if record.Result != models.DirectoryUploadProcessedResultStrmEnqueueFailed {
		t.Fatalf("账本状态 = %s，期望 strm_enqueue_failed", record.Result)
	}

	failLedger = false
	if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err != nil {
		t.Fatalf("账本故障恢复后重试 STRM 入队失败: %v", err)
	}
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&record).Error; err != nil {
		t.Fatal(err)
	}
	if record.Result != models.DirectoryUploadProcessedResultUploaded {
		t.Fatalf("重试后账本状态 = %s，期望 uploaded", record.Result)
	}
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("upload_task_id = ?", task.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("重试后 STRM 任务数 = %d，期望 1", count)
	}
}

func TestUpload115StrmEnqueueUsesUploadTaskScopedShortRequestHash(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&models.StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移 STRM 任务表失败: %v", err)
	}

	oldUploadTask := &models.DbUploadTask{
		Source:        models.UploadSourceDirectoryMonitor,
		SourceType:    models.SourceType115,
		SyncPathId:    1,
		AccountId:     1,
		LocalFullPath: "/watch/old/movie.mkv",
		Status:        models.UploadStatusCompleted,
	}
	if err := db.Db.Create(oldUploadTask).Error; err != nil {
		t.Fatalf("创建旧上传任务失败: %v", err)
	}
	task := &models.DbUploadTask{
		Source:            models.UploadSourceDirectoryMonitor,
		SourceType:        models.SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		LocalFullPath:     "/watch/movie.mkv",
		RemoteFullPath:    "/remote/movie.mkv",
		RemotePathId:      "parent-1",
		FileName:          "movie.mkv",
		FileSize:          1024,
		SourceFingerprint: "v1:1024:100",
		Status:            models.UploadStatusCompleted,
		UploadResult:      models.UploadResultMultipartUploaded,
		RemoteFileId:      "file-reuse",
		RemotePickCode:    "pick-reuse",
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建当前上传任务失败: %v", err)
	}
	requestHash := models.BuildStrmRequestHash(
		string(models.StrmGenerationSourceUploadCompleted),
		"1",
		fmt.Sprint(oldUploadTask.ID),
		"file-reuse",
		"pick-reuse",
	)
	reusedTask := &models.StrmGenerationTask{
		Source:       models.StrmGenerationSourceUploadCompleted,
		TaskType:     models.StrmGenerationTaskTypeFile,
		UploadTaskId: oldUploadTask.ID,
		SyncPathId:   1,
		AccountId:    1,
		FileId:       "file-reuse",
		PickCode:     "pick-reuse",
		Status:       models.StrmGenerationStatusPending,
		RequestHash:  requestHash,
	}
	if err := db.Db.Create(reusedTask).Error; err != nil {
		t.Fatalf("创建可复用 STRM 任务失败: %v", err)
	}
	record := &models.DirectoryUploadProcessedFile{
		SourceKey:         "source-key-strm-reuse",
		SourceFingerprint: task.SourceFingerprint,
		Result:            models.DirectoryUploadProcessedResultUploadedPendingStrm,
		UploadTaskId:      task.ID,
		ProcessedAt:       time.Unix(100, 0).UTC().UnixMilli(),
		LastSeenAt:        time.Unix(100, 0).UTC().UnixMilli(),
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	for range 2 {
		if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err != nil {
			t.Fatalf("创建 STRM 任务并标记 processed 失败: %v", err)
		}
	}

	var got models.DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&got).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if got.Result != models.DirectoryUploadProcessedResultUploaded {
		t.Fatalf("processed result = %s，期望 uploaded", got.Result)
	}
	var total int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("file_id = ? AND pick_code = ?", "file-reuse", "pick-reuse").Count(&total).Error; err != nil {
		t.Fatalf("统计 STRM 任务失败: %v", err)
	}
	if total != 2 {
		t.Fatalf("同一远端文件 STRM 任务数量 = %d，期望不同 upload_task_id 各自有任务", total)
	}
	var newTask models.StrmGenerationTask
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&newTask).Error; err != nil {
		t.Fatalf("读取当前上传 STRM 任务失败: %v", err)
	}
	if len(newTask.RequestHash) > 255 || !strings.HasPrefix(newTask.RequestHash, "upload_completed:v2:") {
		t.Fatalf("request_hash = %s，期望 upload_completed v2 短哈希", newTask.RequestHash)
	}
	if newTask.RequestHash == reusedTask.RequestHash {
		t.Fatalf("当前上传任务 request_hash = %s，不应复用旧上传任务哈希 %s", newTask.RequestHash, reusedTask.RequestHash)
	}
}

func TestUpload115StrmEnqueueFailureMarksRemoteExistsProcessedFailed(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	localPath := t.TempDir() + "/movie.mkv"
	if err := os.WriteFile(localPath, []byte("movie"), 0o644); err != nil {
		t.Fatalf("创建本地测试文件失败: %v", err)
	}
	info, err := os.Stat(localPath)
	if err != nil {
		t.Fatalf("读取本地测试文件失败: %v", err)
	}
	task := &models.DbUploadTask{
		Source:            models.UploadSourceDirectoryMonitor,
		SourceType:        models.SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		LocalFullPath:     localPath,
		RemoteFullPath:    "/remote/movie.mkv",
		RemotePathId:      "parent-1",
		FileName:          "movie.mkv",
		FileSize:          1024,
		SourceFingerprint: models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano()),
		Status:            models.UploadStatusPending,
		Account:           &models.Account{ID: 1, SourceType: models.SourceType115, Name: "115"},
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	record := &models.DirectoryUploadProcessedFile{
		SourceKey:         "source-key-remote-exists-strm-failed",
		SourceFingerprint: task.SourceFingerprint,
		Result:            models.DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
		ProcessedAt:       time.Unix(100, 0).UTC().UnixMilli(),
		LastSeenAt:        time.Unix(100, 0).UTC().UnixMilli(),
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}
	SetUpload115RunnerForTesting(t, fakeUpload115Runner{result: Upload115TaskResult{
		UploadResult:          models.UploadResultRemoteExists,
		UploadedBytes:         1024,
		CompletedRemoteFileId: "file-remote-exists",
		CompletedPickCode:     "pick-remote-exists",
	}})

	task.Upload()

	var got models.DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&got).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if got.Result != models.DirectoryUploadProcessedResultStrmEnqueueFailed {
		t.Fatalf("processed result = %s，期望远端已存在 STRM 入队失败标记为 strm_enqueue_failed", got.Result)
	}
	var gotTask models.DbUploadTask
	if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if gotTask.Status != models.UploadStatusRemoteCompletedPendingFinalize || gotTask.UploadResult != models.UploadResultRemoteExists {
		t.Fatalf("上传任务 = %+v，期望 remote_exists 保持待收尾以便队列重试", gotTask)
	}
}

func TestUpload115MissingCompletedRemoteInfoMarksDirectoryMonitorProcessedStrmEnqueueFailed(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	task := &models.DbUploadTask{
		Source:            models.UploadSourceDirectoryMonitor,
		SourceType:        models.SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		LocalFullPath:     "/watch/movie.mkv",
		RemoteFullPath:    "/remote/movie.mkv",
		RemotePathId:      "parent-1",
		FileName:          "movie.mkv",
		FileSize:          1024,
		SourceFingerprint: "v1:1024:100",
		Status:            models.UploadStatusCompleted,
		UploadResult:      models.UploadResultRapidUpload,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	record := &models.DirectoryUploadProcessedFile{
		SourceKey:         "source-key-missing-completed-remote",
		SourceFingerprint: task.SourceFingerprint,
		Result:            models.DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
		ProcessedAt:       time.Unix(100, 0).UTC().UnixMilli(),
		LastSeenAt:        time.Unix(100, 0).UTC().UnixMilli(),
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err == nil {
		t.Fatal("缺少远端完成信息时应返回错误")
	}

	var got models.DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&got).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if got.Result != models.DirectoryUploadProcessedResultStrmEnqueueFailed {
		t.Fatalf("processed result = %s，期望缺少远端完成信息时标记为 strm_enqueue_failed", got.Result)
	}
}

func TestUploadSkipsStaleDirectoryMonitorTaskBeforeUpload(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	filePath := t.TempDir() + "/movie.mkv"
	mtime := time.Unix(1000, 100)
	if err := os.WriteFile(filePath, []byte("movie"), 0o644); err != nil {
		t.Fatalf("创建本地测试文件失败: %v", err)
	}
	if err := os.Chtimes(filePath, mtime, mtime); err != nil {
		t.Fatalf("设置本地测试文件 mtime 失败: %v", err)
	}
	task := &models.DbUploadTask{
		Source:            models.UploadSourceDirectoryMonitor,
		SourceType:        models.SourceType115,
		LocalFullPath:     filePath,
		SourceFingerprint: models.BuildDirectoryUploadSourceFingerprint(999, 1),
		Status:            models.UploadStatusPending,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}

	task.Upload()

	var got models.DbUploadTask
	if err := db.Db.First(&got, task.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if got.Status != models.UploadStatusCancelled || got.Error == "" {
		t.Fatalf("过期目录监控任务 = %+v，期望取消并记录错误", got)
	}
}

func TestUploadSkipsDirectoryMonitorSymlinkChangedOutsideBeforeUpload(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&models.DirectoryUploadRule{}); err != nil {
		t.Fatalf("迁移目录上传规则表失败: %v", err)
	}
	monitorPath := t.TempDir()
	outsideDir := t.TempDir()
	insideTarget := filepath.Join(monitorPath, "inside-target.mkv")
	outsideTarget := filepath.Join(outsideDir, "outside-target.mkv")
	content := []byte("movie")
	if err := os.WriteFile(insideTarget, content, 0o644); err != nil {
		t.Fatalf("写入监控内目标失败: %v", err)
	}
	if err := os.WriteFile(outsideTarget, content, 0o644); err != nil {
		t.Fatalf("写入监控外目标失败: %v", err)
	}
	mtime := time.Unix(1000, 123)
	if err := os.Chtimes(insideTarget, mtime, mtime); err != nil {
		t.Fatalf("设置监控内目标 mtime 失败: %v", err)
	}
	if err := os.Chtimes(outsideTarget, mtime, mtime); err != nil {
		t.Fatalf("设置监控外目标 mtime 失败: %v", err)
	}
	linkPath := filepath.Join(monitorPath, "movie.mkv")
	testfs.Symlink(t, insideTarget, linkPath)
	info, err := os.Stat(linkPath)
	if err != nil {
		t.Fatalf("读取 symlink 指向文件失败: %v", err)
	}
	fingerprint := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	rule := &models.DirectoryUploadRule{
		SyncPathId:   models.UintPtr(1),
		AccountId:    1,
		MonitorPath:  monitorPath,
		RemoteRootId: "root",
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatalf("创建目录上传规则失败: %v", err)
	}
	task := &models.DbUploadTask{
		Source:            models.UploadSourceDirectoryMonitor,
		SourceType:        models.SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		LocalFullPath:     linkPath,
		RelativePath:      "movie.mkv",
		SourceFingerprint: fingerprint,
		RemoteFullPath:    "/remote/movie.mkv",
		RemotePathId:      "parent-1",
		FileName:          "movie.mkv",
		Status:            models.UploadStatusPending,
		Account:           &models.Account{ID: 1, SourceType: models.SourceType115, Name: "115"},
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	if err := db.Db.Create(&models.DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SourceKey:         "source-key-symlink",
		LocalFullPath:     linkPath,
		RelativePath:      "movie.mkv",
		SourceFingerprint: fingerprint,
		Result:            models.DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
	}).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}
	runner := &recordingUpload115Runner{result: Upload115TaskResult{
		UploadResult:          models.UploadResultMultipartUploaded,
		CompletedRemoteFileId: "file-symlink",
		CompletedPickCode:     "pick-symlink",
	}}
	SetUpload115RunnerForTesting(t, runner)
	if err := os.Remove(linkPath); err != nil {
		t.Fatalf("删除原 symlink 失败: %v", err)
	}
	testfs.Symlink(t, outsideTarget, linkPath)

	task.Upload()

	if runner.called {
		t.Fatal("symlink 目标切换到监控目录外时不应执行远端上传")
	}
	var got models.DbUploadTask
	if err := db.Db.First(&got, task.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if got.Status != models.UploadStatusCancelled || !strings.Contains(got.Error, "真实路径") {
		t.Fatalf("越界 symlink 上传任务 = %+v，期望取消并记录真实路径错误", got)
	}
}

type recordingUpload115Runner struct {
	result Upload115TaskResult
	err    error
	called bool
}

func (runner *recordingUpload115Runner) Upload(_ context.Context, _ *models.DbUploadTask, _ *v115open.OpenClient) (Upload115TaskResult, error) {
	runner.called = true
	return runner.result, runner.err
}

func TestUpload115PureUploadDeletesSourceWithoutStrmTask(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&models.Account{}, &models.DirectoryUploadRule{}, &models.StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	account := &models.Account{Name: "115-pure", SourceType: models.SourceType115}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}

	watchRoot := t.TempDir()
	nestedDir := filepath.Join(watchRoot, "Show", "Season 01")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sourceFile := filepath.Join(nestedDir, "ep01.mkv")
	if err := os.WriteFile(sourceFile, []byte("pure-upload-video"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(sourceFile)
	if err != nil {
		t.Fatal(err)
	}

	rule := &models.DirectoryUploadRule{
		AccountId:                account.ID,
		SourceType:               models.SourceType115,
		Enabled:                  true,
		MonitorPath:              watchRoot,
		RemoteRootPath:           "/remote/pure",
		RemoteRootId:             "cid-pure",
		Recursive:                true,
		StrmEnabled:              false,
		DeleteSourceAfterSuccess: true,
		RefreshMediaServers:      false,
	}
	if err := models.CreateDirectoryUploadRule(rule); err != nil {
		t.Fatalf("创建纯上传规则失败: %v", err)
	}

	rel := "Show/Season 01/ep01.mkv"
	scopeHash := models.BuildDirectoryUploadScopeHash(rule)
	fingerprint := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	task := &models.DbUploadTask{
		Source:                models.UploadSourceDirectoryMonitor,
		AccountId:             account.ID,
		SyncPathId:            0,
		DirectoryUploadRuleId: models.UintPtr(rule.ID),
		SourceType:            models.SourceType115,
		LocalFullPath:         sourceFile,
		RelativePath:          rel,
		SourceFingerprint:     fingerprint,
		RemoteFullPath:        "/remote/pure/" + rel,
		RemotePathId:          "cid-s01",
		FileName:              "ep01.mkv",
		FileSize:              info.Size(),
		LocalMtime:            info.ModTime().UTC().UnixMilli(),
		LocalMtimeNs:          info.ModTime().UnixNano(),
		Status:                models.UploadStatusPending,
		SourceCleanupStatus:   models.UploadSourceCleanupStatusPending,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	processed := &models.DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        0,
		AccountId:         account.ID,
		ScopeHash:         scopeHash,
		SourceKey:         models.BuildDirectoryUploadSourceKey(scopeHash, rel),
		RelativePath:      rel,
		LocalFullPath:     sourceFile,
		SourceFingerprint: fingerprint,
		FileSize:          info.Size(),
		LocalMtimeNs:      info.ModTime().UnixNano(),
		Result:            models.DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
	}
	if err := db.Db.Create(processed).Error; err != nil {
		t.Fatal(err)
	}

	runner := &recordingUpload115Runner{result: Upload115TaskResult{
		UploadResult:          models.UploadResultMultipartUploaded,
		CompletedRemoteFileId: "file-pure-1",
		CompletedPickCode:     "pick-pure-1",
		CompletedSha1:         "sha1-pure-1",
		CompletedSize:         info.Size(),
		CompletedMtime:        info.ModTime().UTC().UnixMilli(),
		UploadedBytes:         info.Size(),
	}}
	SetUpload115RunnerForTesting(t, runner)

	var hookTaskIDs []uint
	var statusAtHook models.UploadStatus
	models.SetDirectoryUploadPureUploadCleanupHook(func(uploadTaskID uint) error {
		hookTaskIDs = append(hookTaskIDs, uploadTaskID)
		var stored models.DbUploadTask
		if err := db.Db.First(&stored, uploadTaskID).Error; err != nil {
			return err
		}
		statusAtHook = stored.Status
		return db.Db.Model(&models.DbUploadTask{}).Where("id = ?", uploadTaskID).Updates(map[string]any{
			"source_cleanup_status": models.UploadSourceCleanupStatusCompleted,
			"source_cleanup_error":  "",
			"source_deleted_at":     helpers.NowUnixMilli(),
		}).Error
	})
	t.Cleanup(func() { models.SetDirectoryUploadPureUploadCleanupHook(nil) })

	task.Upload()

	if !runner.called {
		t.Fatal("预期执行远端上传 runner")
	}
	// 1. 纯上传模式：0 StrmGenerationTask 入队。
	var strmCount int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&strmCount).Error; err != nil {
		t.Fatal(err)
	}
	if strmCount != 0 {
		t.Fatalf("纯上传模式不应入队 StrmGenerationTask，实际数量=%d", strmCount)
	}

	// 2. processed 记录直接置为终态 uploaded（非 uploaded_pending_strm）。
	var gotProcessed models.DirectoryUploadProcessedFile
	if err := db.Db.First(&gotProcessed, processed.ID).Error; err != nil {
		t.Fatal(err)
	}
	if gotProcessed.Result != models.DirectoryUploadProcessedResultUploaded {
		t.Fatalf("纯上传完成后 processed.result=%s，期望 %s", gotProcessed.Result, models.DirectoryUploadProcessedResultUploaded)
	}

	// 3. 清理钩子必须在 task.CompleteUpload() 持久化 completed 之后才触发。
	if len(hookTaskIDs) != 1 || hookTaskIDs[0] != task.ID {
		t.Fatalf("纯上传清理钩子调用异常：calls=%v want=[%d]", hookTaskIDs, task.ID)
	}
	if statusAtHook != models.UploadStatusCompleted {
		t.Fatalf("纯上传清理钩子执行时数据库状态=%s，期望已持久化 completed", statusAtHook.String())
	}
	var gotTask models.DbUploadTask
	if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if gotTask.Status != models.UploadStatusCompleted || gotTask.SourceCleanupStatus != models.UploadSourceCleanupStatusCompleted {
		t.Fatalf("上传任务状态异常：status=%s cleanup=%s err=%q", gotTask.Status.String(), gotTask.SourceCleanupStatus, gotTask.SourceCleanupError)
	}
}

func TestFinalizePureUploadOrderingAndErrorBoundaries(t *testing.T) {
	newPureUploadFixture := func(t *testing.T, memCleanupStatus models.UploadSourceCleanupStatus) (*models.DbUploadTask, string) {
		t.Helper()
		setupUpload115ProcessedTestDB(t)
		if err := db.Db.AutoMigrate(&models.Account{}, &models.DirectoryUploadRule{}, &models.StrmGenerationTask{}); err != nil {
			t.Fatalf("迁移测试表失败: %v", err)
		}
		account := &models.Account{Name: "115-pure-order", SourceType: models.SourceType115}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		watchRoot := t.TempDir()
		sourceFile := filepath.Join(watchRoot, "ep01.mkv")
		if err := os.WriteFile(sourceFile, []byte("payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(sourceFile)
		if err != nil {
			t.Fatal(err)
		}
		rule := &models.DirectoryUploadRule{
			AccountId:                account.ID,
			SourceType:               models.SourceType115,
			Enabled:                  true,
			MonitorPath:              watchRoot,
			RemoteRootPath:           "/remote/pure",
			RemoteRootId:             "cid-pure",
			StrmEnabled:              false,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
		fp := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
		task := &models.DbUploadTask{
			Source:                models.UploadSourceDirectoryMonitor,
			AccountId:             account.ID,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			SourceType:            models.SourceType115,
			LocalFullPath:         sourceFile,
			RelativePath:          "ep01.mkv",
			SourceFingerprint:     fp,
			RemoteFullPath:        "/remote/pure/ep01.mkv",
			RemotePathId:          "cid-pure",
			RemoteFileId:          "fid-pure",
			RemotePickCode:        "pick-pure",
			FileName:              "ep01.mkv",
			FileSize:              info.Size(),
			LocalMtime:            info.ModTime().UTC().UnixMilli(),
			LocalMtimeNs:          info.ModTime().UnixNano(),
			Status:                models.UploadStatusRemoteCompletedPendingFinalize,
			UploadResult:          models.UploadResultMultipartUploaded,
			SourceCleanupStatus:   models.UploadSourceCleanupStatusPending,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		if memCleanupStatus != "" {
			task.SourceCleanupStatus = memCleanupStatus
		}
		return task, sourceFile
	}

	t.Run("db_complete_failure_never_invokes_cleanup_or_deletes_source", func(t *testing.T) {
		task, sourceFile := newPureUploadFixture(t, models.UploadSourceCleanupStatusPending)
		hookCalled := false
		models.SetDirectoryUploadPureUploadCleanupHook(func(uploadTaskID uint) error {
			hookCalled = true
			return os.Remove(sourceFile)
		})
		t.Cleanup(func() { models.SetDirectoryUploadPureUploadCleanupHook(nil) })

		const cbName = "test:fail_complete_upload"
		completeErr := errors.New("simulated complete upload db failure")
		if err := db.Db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement.Table != "upload_tasks" {
				return
			}
			if vals, ok := tx.Statement.Dest.(map[string]any); ok {
				if st, exists := vals["status"]; exists && st == models.UploadStatusCompleted {
					tx.AddError(completeErr)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Db.Callback().Update().Remove(cbName) })

		err := FinalizeRemoteCompletedUploadWithClaim(t.Context(), task)
		if !errors.Is(err, completeErr) {
			t.Fatalf("期望返回 CompleteUpload 失败错误，实际: %v", err)
		}
		if hookCalled {
			t.Fatal("CompleteUpload 持久化失败时绝不可调用源文件清理钩子")
		}
		if _, statErr := os.Stat(sourceFile); statErr != nil {
			t.Fatalf("CompleteUpload 失败后源文件必须完好保留，stat err=%v", statErr)
		}
		var stored models.DbUploadTask
		if err := db.Db.First(&stored, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != models.UploadStatusRemoteCompletedPendingFinalize {
			t.Fatalf("回退后状态=%s，期望 %s", stored.Status.String(), models.UploadStatusRemoteCompletedPendingFinalize.String())
		}
	})

	t.Run("cleanup_failure_never_rolls_back_completed_upload", func(t *testing.T) {
		task, sourceFile := newPureUploadFixture(t, models.UploadSourceCleanupStatusPending)
		var statusAtHook models.UploadStatus
		models.SetDirectoryUploadPureUploadCleanupHook(func(uploadTaskID uint) error {
			var stored models.DbUploadTask
			if err := db.Db.First(&stored, uploadTaskID).Error; err != nil {
				return err
			}
			statusAtHook = stored.Status
			return errors.New("simulated cleanup permission denied")
		})
		t.Cleanup(func() { models.SetDirectoryUploadPureUploadCleanupHook(nil) })

		if err := FinalizeRemoteCompletedUploadWithClaim(t.Context(), task); err != nil {
			t.Fatalf("清理钩子失败不得回滚或使已完成上传收尾报错：%v", err)
		}
		if statusAtHook != models.UploadStatusCompleted {
			t.Fatalf("清理钩子执行时任务状态=%s，期望 completed", statusAtHook.String())
		}
		var stored models.DbUploadTask
		if err := db.Db.First(&stored, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != models.UploadStatusCompleted {
			t.Fatalf("清理失败后上传任务应保持 completed，实际=%s", stored.Status.String())
		}
		if _, statErr := os.Stat(sourceFile); statErr != nil {
			t.Fatalf("模拟清理失败时源文件应仍存在：%v", statErr)
		}
	})

	t.Run("does_not_trust_stale_in_memory_source_cleanup_status", func(t *testing.T) {
		task, _ := newPureUploadFixture(t, models.UploadSourceCleanupStatusNone)
		var gotTaskID uint
		models.SetDirectoryUploadPureUploadCleanupHook(func(uploadTaskID uint) error {
			gotTaskID = uploadTaskID
			return nil
		})
		t.Cleanup(func() { models.SetDirectoryUploadPureUploadCleanupHook(nil) })

		if err := FinalizeRemoteCompletedUploadWithClaim(t.Context(), task); err != nil {
			t.Fatalf("收尾失败：%v", err)
		}
		if gotTaskID != task.ID {
			t.Fatalf("即使内存 task.SourceCleanupStatus 为陈旧值，仍应按 task.ID 交由钩子查库裁决：got=%d want=%d", gotTaskID, task.ID)
		}
	})
}

func TestUpload115UnboundStrmEnqueuesTaskWithZeroSyncPathID(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&models.Account{}, &models.DirectoryUploadRule{}, &models.StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	account := &models.Account{Name: "115-unbound", SourceType: models.SourceType115}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}

	watchRoot := t.TempDir()
	localStrm := t.TempDir()
	sourceFile := filepath.Join(watchRoot, "movie.mkv")
	if err := os.WriteFile(sourceFile, []byte("unbound-strm-video"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(sourceFile)
	if err != nil {
		t.Fatal(err)
	}

	rule := &models.DirectoryUploadRule{
		AccountId:           account.ID,
		SourceType:          models.SourceType115,
		Enabled:             true,
		MonitorPath:         watchRoot,
		RemoteRootPath:      "/remote/unbound",
		RemoteRootId:        "cid-unbound",
		Recursive:           true,
		StrmEnabled:         true,
		LocalStrmPath:       localStrm,
		StrmBaseURL:         "http://127.0.0.1:12333",
		RefreshMediaServers: true,
	}
	if err := models.CreateDirectoryUploadRule(rule); err != nil {
		t.Fatalf("创建未绑定 STRM 规则失败: %v", err)
	}

	scopeHash := models.BuildDirectoryUploadScopeHash(rule)
	fingerprint := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	task := &models.DbUploadTask{
		Source:                models.UploadSourceDirectoryMonitor,
		AccountId:             account.ID,
		SyncPathId:            0,
		DirectoryUploadRuleId: models.UintPtr(rule.ID),
		SourceType:            models.SourceType115,
		LocalFullPath:         sourceFile,
		RelativePath:          "movie.mkv",
		SourceFingerprint:     fingerprint,
		RemoteFullPath:        "/remote/unbound/movie.mkv",
		RemotePathId:          "cid-unbound",
		FileName:              "movie.mkv",
		FileSize:              info.Size(),
		LocalMtime:            info.ModTime().UTC().UnixMilli(),
		LocalMtimeNs:          info.ModTime().UnixNano(),
		Status:                models.UploadStatusPending,
		SourceCleanupStatus:   models.UploadSourceCleanupStatusNone,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	processed := &models.DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        0,
		AccountId:         account.ID,
		ScopeHash:         scopeHash,
		SourceKey:         models.BuildDirectoryUploadSourceKey(scopeHash, "movie.mkv"),
		RelativePath:      "movie.mkv",
		LocalFullPath:     sourceFile,
		SourceFingerprint: fingerprint,
		FileSize:          info.Size(),
		LocalMtimeNs:      info.ModTime().UnixNano(),
		Result:            models.DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
	}
	if err := db.Db.Create(processed).Error; err != nil {
		t.Fatal(err)
	}

	runner := &recordingUpload115Runner{result: Upload115TaskResult{
		UploadResult:          models.UploadResultMultipartUploaded,
		CompletedRemoteFileId: "file-ub-1",
		CompletedPickCode:     "pick-ub-1",
		CompletedSha1:         "sha1-ub-1",
		CompletedSize:         info.Size(),
		CompletedMtime:        info.ModTime().UTC().UnixMilli(),
		UploadedBytes:         info.Size(),
	}}
	SetUpload115RunnerForTesting(t, runner)

	var notified bool
	models.SetStrmGenerationEnqueueHook(func() { notified = true })
	t.Cleanup(func() { models.SetStrmGenerationEnqueueHook(nil) })

	task.Upload()

	var strmTasks []models.StrmGenerationTask
	if err := db.Db.Where("upload_task_id = ?", task.ID).Find(&strmTasks).Error; err != nil {
		t.Fatal(err)
	}
	if len(strmTasks) != 1 {
		t.Fatalf("未绑定 STRM 规则应入队 1 条 StrmGenerationTask，实际=%d", len(strmTasks))
	}
	st := strmTasks[0]
	if st.SyncPathId != 0 || st.DirectoryUploadRuleId == nil || *st.DirectoryUploadRuleId != rule.ID {
		t.Fatalf("STRM 任务归属异常：sync_path_id=%d rule_id=%v want_rule=%d", st.SyncPathId, st.DirectoryUploadRuleId, rule.ID)
	}
	if !st.RefreshEmby || !notified {
		t.Fatalf("STRM 任务刷新/唤醒状态异常：refresh_emby=%v notified=%v", st.RefreshEmby, notified)
	}
	var gotProcessed models.DirectoryUploadProcessedFile
	if err := db.Db.First(&gotProcessed, processed.ID).Error; err != nil {
		t.Fatal(err)
	}
	if gotProcessed.Result != models.DirectoryUploadProcessedResultUploaded {
		t.Fatalf("STRM 入队后 processed.result=%s，期望 %s", gotProcessed.Result, models.DirectoryUploadProcessedResultUploaded)
	}
}

func TestFinalizeStrmUploadDefersNotifyAndInvokesUnifiedCleanupAfterComplete(t *testing.T) {
	newStrmUploadFixture := func(t *testing.T) (*models.DbUploadTask, string) {
		t.Helper()
		setupUpload115ProcessedTestDB(t)
		if err := db.Db.AutoMigrate(&models.Account{}, &models.DirectoryUploadRule{}, &models.StrmGenerationTask{}); err != nil {
			t.Fatalf("迁移测试表失败: %v", err)
		}
		account := &models.Account{Name: "115-strm-race", SourceType: models.SourceType115}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		watchRoot := t.TempDir()
		localStrm := t.TempDir()
		sourceFile := filepath.Join(watchRoot, "ep01.mkv")
		if err := os.WriteFile(sourceFile, []byte("strm-race-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(sourceFile)
		if err != nil {
			t.Fatal(err)
		}
		rule := &models.DirectoryUploadRule{
			AccountId:                account.ID,
			SourceType:               models.SourceType115,
			Enabled:                  true,
			MonitorPath:              watchRoot,
			RemoteRootPath:           "/remote/strm",
			RemoteRootId:             "cid-strm",
			StrmEnabled:              true,
			LocalStrmPath:            localStrm,
			StrmBaseURL:              "http://127.0.0.1:12333",
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
		fp := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
		task := &models.DbUploadTask{
			Source:                models.UploadSourceDirectoryMonitor,
			AccountId:             account.ID,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			SourceType:            models.SourceType115,
			LocalFullPath:         sourceFile,
			RelativePath:          "ep01.mkv",
			SourceFingerprint:     fp,
			RemoteFullPath:        "/remote/strm/ep01.mkv",
			RemotePathId:          "cid-strm",
			RemoteFileId:          "fid-strm",
			RemotePickCode:        "pick-strm",
			FileName:              "ep01.mkv",
			FileSize:              info.Size(),
			LocalMtime:            info.ModTime().UTC().UnixMilli(),
			LocalMtimeNs:          info.ModTime().UnixNano(),
			Status:                models.UploadStatusRemoteCompletedPendingFinalize,
			UploadResult:          models.UploadResultMultipartUploaded,
			SourceCleanupStatus:   models.UploadSourceCleanupStatusPending,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		return task, sourceFile
	}

	t.Run("notify_fires_only_after_complete_upload_persists_completed", func(t *testing.T) {
		task, _ := newStrmUploadFixture(t)
		var notifyCalls int
		var statusAtNotify models.UploadStatus
		models.SetStrmGenerationEnqueueHook(func() {
			notifyCalls++
			var stored models.DbUploadTask
			if err := db.Db.First(&stored, task.ID).Error; err == nil {
				statusAtNotify = stored.Status
			}
		})
		t.Cleanup(func() { models.SetStrmGenerationEnqueueHook(nil) })

		var cleanupHookCalls int
		var statusAtCleanup models.UploadStatus
		models.SetDirectoryUploadPureUploadCleanupHook(func(uploadTaskID uint) error {
			cleanupHookCalls++
			var stored models.DbUploadTask
			if err := db.Db.First(&stored, uploadTaskID).Error; err != nil {
				return err
			}
			statusAtCleanup = stored.Status
			return nil
		})
		t.Cleanup(func() { models.SetDirectoryUploadPureUploadCleanupHook(nil) })

		if err := FinalizeRemoteCompletedUploadWithClaim(t.Context(), task); err != nil {
			t.Fatalf("收尾失败: %v", err)
		}
		if notifyCalls != 1 {
			t.Fatalf("STRM 唤醒回调次数 = %d，期望 1", notifyCalls)
		}
		if statusAtNotify != models.UploadStatusCompleted {
			t.Fatalf("STRM 唤醒时上传任务数据库状态 = %s，期望 completed（避免早醒竞态）", statusAtNotify.String())
		}
		if cleanupHookCalls != 1 || statusAtCleanup != models.UploadStatusCompleted {
			t.Fatalf("统一清理钩子应在 CompleteUpload 完成后触发：calls=%d status=%s", cleanupHookCalls, statusAtCleanup.String())
		}
	})

	t.Run("complete_upload_failure_defers_notify_and_retry_triggers_cleanup_when_strm_already_done", func(t *testing.T) {
		task, _ := newStrmUploadFixture(t)
		var notifyCalls int
		models.SetStrmGenerationEnqueueHook(func() { notifyCalls++ })
		t.Cleanup(func() { models.SetStrmGenerationEnqueueHook(nil) })

		var cleanupCalls []uint
		var statusAtCleanup models.UploadStatus
		models.SetDirectoryUploadPureUploadCleanupHook(func(uploadTaskID uint) error {
			cleanupCalls = append(cleanupCalls, uploadTaskID)
			var stored models.DbUploadTask
			if err := db.Db.First(&stored, uploadTaskID).Error; err != nil {
				return err
			}
			statusAtCleanup = stored.Status
			return nil
		})
		t.Cleanup(func() { models.SetDirectoryUploadPureUploadCleanupHook(nil) })

		const cbName = "test:fail_strm_complete_upload"
		completeErr := errors.New("simulated transient complete upload failure")
		if err := db.Db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement.Table != "upload_tasks" {
				return
			}
			if vals, ok := tx.Statement.Dest.(map[string]any); ok {
				if st, exists := vals["status"]; exists && st == models.UploadStatusCompleted {
					tx.AddError(completeErr)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Db.Callback().Update().Remove(cbName) })

		if err := FinalizeRemoteCompletedUploadWithClaim(t.Context(), task); !errors.Is(err, completeErr) {
			t.Fatalf("首次 CompleteUpload 失败期望返回模拟错误，实际: %v", err)
		}
		if notifyCalls != 0 {
			t.Fatalf("CompleteUpload 失败时不应触发 STRM 唤醒，实际次数=%d", notifyCalls)
		}
		if len(cleanupCalls) != 0 {
			t.Fatalf("CompleteUpload 失败时不应触发清理钩子，实际=%v", cleanupCalls)
		}

		// 模拟 STRM 任务已被其他轮询提前执行完成，此时恢复 DB 并重试收尾。
		if err := db.Db.Model(&models.StrmGenerationTask{}).
			Where("upload_task_id = ?", task.ID).
			Update("status", models.StrmGenerationStatusCompleted).Error; err != nil {
			t.Fatal(err)
		}
		_ = db.Db.Callback().Update().Remove(cbName)

		var retrying models.DbUploadTask
		if err := db.Db.First(&retrying, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if err := FinalizeRemoteCompletedUploadWithClaim(t.Context(), &retrying); err != nil {
			t.Fatalf("重试收尾失败: %v", err)
		}
		if len(cleanupCalls) != 1 || cleanupCalls[0] != task.ID || statusAtCleanup != models.UploadStatusCompleted {
			t.Fatalf("STRM 已提前完成时重试收尾应在 CompleteUpload 后触发统一清理钩子：calls=%v status=%s", cleanupCalls, statusAtCleanup.String())
		}
	})
}

func TestFinalizeRemoteCompletedUploadResolvesDirectoryRuleOnce(t *testing.T) {
	for _, strmEnabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("strm_enabled=%t", strmEnabled), func(t *testing.T) {
			setupUpload115ProcessedTestDB(t)
			if err := db.Db.AutoMigrate(&models.Account{}, &models.DirectoryUploadRule{}, &models.StrmGenerationTask{}); err != nil {
				t.Fatalf("迁移测试表失败: %v", err)
			}
			account := &models.Account{SourceType: models.SourceType115, Name: "rule-resolve-once"}
			if err := db.Db.Create(account).Error; err != nil {
				t.Fatal(err)
			}
			rule := &models.DirectoryUploadRule{
				Name:                     "single-resolve-rule",
				AccountId:                account.ID,
				SourceType:               models.SourceType115,
				Enabled:                  true,
				MonitorPath:              filepath.Join(t.TempDir(), "watch"),
				RemoteRootPath:           "/media",
				RemoteRootId:             "cid-root",
				StrmEnabled:              strmEnabled,
				LocalStrmPath:            filepath.Join(t.TempDir(), "strm"),
				RefreshMediaServers:      true,
				DeleteSourceAfterSuccess: false,
			}
			if err := models.CreateDirectoryUploadRule(rule); err != nil {
				t.Fatal(err)
			}
			task := &models.DbUploadTask{
				AccountId:             account.ID,
				DirectoryUploadRuleId: models.UintPtr(rule.ID),
				Source:                models.UploadSourceDirectoryMonitor,
				SourceType:            models.SourceType115,
				LocalFullPath:         filepath.Join(rule.MonitorPath, "movie.mkv"),
				RelativePath:          "movie.mkv",
				SourceFingerprint:     "v1:2048:999",
				RemoteFullPath:        "/media/movie.mkv",
				RemotePathId:          "cid-root",
				RemoteFileId:          "fid-movie",
				RemotePickCode:        "pc-movie",
				FileName:              "movie.mkv",
				FileSize:              2048,
				Status:                models.UploadStatusRemoteCompletedPendingFinalize,
				UploadResult:          models.UploadResultMultipartUploaded,
			}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			processed := &models.DirectoryUploadProcessedFile{
				RuleId:            rule.ID,
				SourceKey:         "key-movie",
				SourceFingerprint: task.SourceFingerprint,
				Result:            models.DirectoryUploadProcessedResultQueued,
				UploadTaskId:      task.ID,
				ProcessedAt:       time.Unix(100, 0).UTC().UnixMilli(),
				LastSeenAt:        time.Unix(100, 0).UTC().UnixMilli(),
			}
			if err := db.Db.Create(processed).Error; err != nil {
				t.Fatal(err)
			}

			var ruleQueries int
			var ruleCatalogQueries int
			countSQL := func(tx *gorm.DB) {
				if tx.Statement == nil {
					return
				}
				sqlText := strings.ToLower(tx.Statement.SQL.String())
				if strings.Contains(sqlText, "sqlite_master") || strings.Contains(sqlText, "sqlite_schema") || strings.Contains(sqlText, "information_schema") {
					for _, v := range tx.Statement.Vars {
						if s, ok := v.(string); ok && (s == "directory_upload_rules" || s == "directory_upload_processed_files") {
							ruleCatalogQueries++
						}
					}
				}
				if strings.Contains(sqlText, "directory_upload_rules") {
					ruleQueries++
				}
			}
			const queryCB = "test:count_rule_resolve_queries"
			const rowCB = "test:count_rule_resolve_rows"
			if err := db.Db.Callback().Query().After("gorm:query").Register(queryCB, countSQL); err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Callback().Row().After("gorm:row").Register(rowCB, countSQL); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = db.Db.Callback().Query().Remove(queryCB)
				_ = db.Db.Callback().Row().Remove(rowCB)
			})

			if err := FinalizeRemoteCompletedUploadWithClaim(t.Context(), task); err != nil {
				t.Fatalf("FinalizeRemoteCompletedUploadWithClaim 失败: %v", err)
			}
			if ruleQueries != 1 {
				t.Fatalf("FinalizeRemoteCompletedUpload 查询 directory_upload_rules 次数 = %d，期望 1", ruleQueries)
			}
			if ruleCatalogQueries != 0 {
				t.Fatalf("FinalizeRemoteCompletedUpload 触发规则/账本 HasTable 查询次数 = %d，期望 0", ruleCatalogQueries)
			}

			var gotTask models.DbUploadTask
			if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if gotTask.Status != models.UploadStatusCompleted {
				t.Fatalf("任务状态 = %s，期望 completed", gotTask.Status.String())
			}
			var gotProcessed models.DirectoryUploadProcessedFile
			if err := db.Db.Where("upload_task_id = ?", task.ID).First(&gotProcessed).Error; err != nil {
				t.Fatal(err)
			}
			if gotProcessed.Result != models.DirectoryUploadProcessedResultUploaded {
				t.Fatalf("processed 结果 = %s，期望 uploaded", gotProcessed.Result)
			}
			var strmCount int64
			if err := db.Db.Model(&models.StrmGenerationTask{}).Where("upload_task_id = ?", task.ID).Count(&strmCount).Error; err != nil {
				t.Fatal(err)
			}
			wantStrm := int64(0)
			if strmEnabled {
				wantStrm = 1
			}
			if strmCount != wantStrm {
				t.Fatalf("STRM 任务数 = %d，期望 %d", strmCount, wantStrm)
			}
		})
	}
}

func TestFinalizeRemoteCompletedUploadFailsClosedOnRuleQueryDBErrors(t *testing.T) {
	t.Run("simulated_db_error_on_rule_query_fails_closed", func(t *testing.T) {
		setupUpload115ProcessedTestDB(t)
		if err := db.Db.AutoMigrate(&models.Account{}, &models.DirectoryUploadRule{}, &models.StrmGenerationTask{}); err != nil {
			t.Fatal(err)
		}
		account := &models.Account{SourceType: models.SourceType115, Name: "fail-closed-rule"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		rule := &models.DirectoryUploadRule{
			Name:           "pure-upload-fail-closed",
			AccountId:      account.ID,
			SourceType:     models.SourceType115,
			Enabled:        true,
			MonitorPath:    filepath.Join(t.TempDir(), "watch"),
			RemoteRootPath: "/media",
			RemoteRootId:   "cid-root",
			StrmEnabled:    false,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
		task := &models.DbUploadTask{
			AccountId:             account.ID,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			Source:                models.UploadSourceDirectoryMonitor,
			SourceType:            models.SourceType115,
			LocalFullPath:         filepath.Join(rule.MonitorPath, "clip.mkv"),
			RelativePath:          "clip.mkv",
			SourceFingerprint:     "v1:512:123",
			RemoteFullPath:        "/media/clip.mkv",
			RemotePathId:          "cid-root",
			RemoteFileId:          "fid-clip",
			RemotePickCode:        "pc-clip",
			FileName:              "clip.mkv",
			FileSize:              512,
			Status:                models.UploadStatusRemoteCompletedPendingFinalize,
			UploadResult:          models.UploadResultMultipartUploaded,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		processed := &models.DirectoryUploadProcessedFile{
			RuleId:            rule.ID,
			SourceKey:         "key-clip-fail-closed",
			SourceFingerprint: task.SourceFingerprint,
			Result:            models.DirectoryUploadProcessedResultQueued,
			UploadTaskId:      task.ID,
			ProcessedAt:       time.Unix(100, 0).UTC().UnixMilli(),
			LastSeenAt:        time.Unix(100, 0).UTC().UnixMilli(),
		}
		if err := db.Db.Create(processed).Error; err != nil {
			t.Fatal(err)
		}

		injectedErr := errors.New("simulated database is locked on directory_upload_rules")
		const cbName = "test:inject_rule_query_db_error"
		if err := db.Db.Callback().Query().Before("gorm:query").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "directory_upload_rules" {
				tx.AddError(injectedErr)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(cbName) })

		if _, err := resolveDirectoryUploadRule(t.Context(), task); !errors.Is(err, injectedErr) {
			t.Fatalf("resolveDirectoryUploadRule 遇到真实 DB 错误应 fail-closed 返回错误，实际 err=%v", err)
		}
		if err := FinalizeRemoteCompletedUploadWithClaim(t.Context(), task); !errors.Is(err, injectedErr) {
			t.Fatalf("FinalizeRemoteCompletedUploadWithClaim 遇到规则查询 DB 错误应失败回退，实际 err=%v", err)
		}

		// 验证任务已回退到 status=5 等待重试，且账本未被误判为 pending_strm。
		var gotTask models.DbUploadTask
		if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if gotTask.Status != models.UploadStatusRemoteCompletedPendingFinalize {
			t.Fatalf("任务状态 = %s，期望回退为 remote_completed_pending_finalize", gotTask.Status.String())
		}
		var gotProcessed models.DirectoryUploadProcessedFile
		if err := db.Db.Where("upload_task_id = ?", task.ID).First(&gotProcessed).Error; err != nil {
			t.Fatal(err)
		}
		if gotProcessed.Result != models.DirectoryUploadProcessedResultQueued {
			t.Fatalf("processed 状态 = %s，期望保持 queued（不得误写为 pending_strm）", gotProcessed.Result)
		}
	})

	t.Run("simulated_db_error_on_processed_fallback_fails_closed", func(t *testing.T) {
		setupUpload115ProcessedTestDB(t)
		if err := db.Db.AutoMigrate(&models.DirectoryUploadRule{}); err != nil {
			t.Fatal(err)
		}
		task := &models.DbUploadTask{
			Source:            models.UploadSourceDirectoryMonitor,
			SourceType:        models.SourceType115,
			SourceFingerprint: "v1:100:1",
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}

		injectedErr := errors.New("simulated connection reset on directory_upload_processed_files")
		const cbName = "test:inject_processed_fallback_db_error"
		if err := db.Db.Callback().Query().Before("gorm:query").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "directory_upload_processed_files" {
				tx.AddError(injectedErr)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(cbName) })

		if _, err := resolveDirectoryUploadRule(t.Context(), task); !errors.Is(err, injectedErr) {
			t.Fatalf("processed 回退查询遇到真实 DB 错误应 fail-closed，实际 err=%v", err)
		}
	})

	t.Run("closed_db_fails_closed_instead_of_swallowing_via_has_table", func(t *testing.T) {
		setupUpload115ProcessedTestDB(t)
		if err := db.Db.AutoMigrate(&models.DirectoryUploadRule{}); err != nil {
			t.Fatal(err)
		}
		task := &models.DbUploadTask{
			Source:                models.UploadSourceDirectoryMonitor,
			DirectoryUploadRuleId: models.UintPtr(1),
		}
		sqlDB, err := db.Db.DB()
		if err != nil {
			t.Fatal(err)
		}
		if err := sqlDB.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := resolveDirectoryUploadRule(t.Context(), task); err == nil {
			t.Fatal("数据库已关闭时 resolveDirectoryUploadRule 必须返回错误，不得被 HasTable 吞掉为 (nil, nil)")
		}
	})

	t.Run("missing_rule_table_partial_db_returns_nil_cleanly", func(t *testing.T) {
		setupUpload115ProcessedTestDB(t)
		// setupUpload115ProcessedTestDB 仅迁移 DbUploadTask/UploadSession/DirectoryUploadProcessedFile，不包含 DirectoryUploadRule。
		task := &models.DbUploadTask{
			Source:                models.UploadSourceDirectoryMonitor,
			DirectoryUploadRuleId: models.UintPtr(99),
		}
		rule, err := resolveDirectoryUploadRule(t.Context(), task)
		if err != nil || rule != nil {
			t.Fatalf("部分测试库缺失 directory_upload_rules 表时应返回 (nil, nil)，实际 rule=%v err=%v", rule, err)
		}
	})
}
