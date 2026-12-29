package models

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/realtime"
)

func TestUploadFailureLogsAndStoredTaskErrorAreSanitized(t *testing.T) {
	const oldToken, currentToken = "saved-upload-token", "actual-upload-token"
	for _, tt := range []struct {
		name, level string
		cause       error
	}{
		{name: "failed", level: "[ERROR]", cause: fmt.Errorf("目标目录不存在，upstream echo %s %s", oldToken, currentToken)},
		{name: "cancelled", level: "[DEBUG]", cause: fmt.Errorf("上传已取消，upstream echo %s：%w", currentToken, context.Canceled)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setupQueueStatusTestDB(t)
			oldLogger, oldLevel := helpers.AppLogger, helpers.ConfiguredLogLevel()
			t.Cleanup(func() {
				helpers.AppLogger = oldLogger
				helpers.SetGlobalLogLevel(oldLevel)
			})
			var output bytes.Buffer
			helpers.AppLogger = &helpers.QLogger{Logger: log.New(&output, "", 0)}
			helpers.SetGlobalLogLevel(helpers.LogLevelDebug)
			task := &DbUploadTask{AccountId: 7, FileName: "movie.nfo", Status: UploadStatusUploading, Account: &Account{Token: oldToken}}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			cause := helpers.WithLogSecrets(tt.cause, currentToken)
			task.Fail(fmt.Errorf("上传结果：%w", cause))
			var saved DbUploadTask
			if err := db.Db.First(&saved, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if saved.Status != UploadStatusFailed || task.Error != saved.Error || saved.EndTime == 0 {
				t.Fatalf("任务失败状态异常: status=%v error=%q end=%d", saved.Status, saved.Error, saved.EndTime)
			}
			if !strings.Contains(saved.Error, "上传结果") || strings.Contains(saved.Error, oldToken) || strings.Contains(saved.Error, currentToken) {
				t.Fatalf("持久化任务错误未脱敏或丢失上下文: %q", saved.Error)
			}
			if tt.name == "failed" && !strings.Contains(saved.Error, "目标目录不存在") {
				t.Fatalf("持久化任务错误缺少业务原因: %q", saved.Error)
			}
			got := output.String()
			if !strings.Contains(got, tt.level) || !strings.Contains(got, "movie.nfo") || !strings.Contains(got, "上传结果") || strings.Contains(got, oldToken) || strings.Contains(got, currentToken) {
				t.Fatalf("任务结论缺少上下文或泄露实际凭据: %s", got)
			}
			if tt.name == "failed" && !strings.Contains(got, "目标目录不存在") {
				t.Fatalf("任务日志缺少具体业务原因: %s", got)
			}
		})
	}
}

func TestUploadTaskTargetedUpdatesNeverOverwriteSourceCleanupStateAndSanitizeErrors(t *testing.T) {
	const accountToken = "acct-secret-token-xyz"
	const urlSecret = "signed-url-secret-123"
	const wantCleanupErr = "目录上传规则已变更，取消源文件清理"
	const wantDeletedAt int64 = 1700000123456

	cases := []struct {
		name              string
		wantStatus        UploadStatus
		checkRemoteFields bool
		checkSanitizedErr bool
		run               func(task *DbUploadTask) error
	}{
		{
			name:              "complete",
			wantStatus:        UploadStatusCompleted,
			checkRemoteFields: true,
			run:               func(task *DbUploadTask) error { return task.complete() },
		},
		{
			name:              "MarkRemoteCompletedPendingFinalize",
			wantStatus:        UploadStatusRemoteCompletedPendingFinalize,
			checkRemoteFields: true,
			run:               func(task *DbUploadTask) error { return task.MarkRemoteCompletedPendingFinalize() },
		},
		{
			name:              "Fail",
			wantStatus:        UploadStatusFailed,
			checkSanitizedErr: true,
			run: func(task *DbUploadTask) error {
				task.Fail(fmt.Errorf("upload failed %s https://cdn.example.com/u?token=%s&Signature=sig999", accountToken, urlSecret))
				return nil
			},
		},
		{
			name:       "Cancel",
			wantStatus: UploadStatusCancelled,
			run: func(task *DbUploadTask) error {
				task.Cancel()
				return nil
			},
		},
		{
			name:              "cancelWithError",
			wantStatus:        UploadStatusCancelled,
			checkSanitizedErr: true,
			run: func(task *DbUploadTask) error {
				task.cancelWithError(fmt.Errorf("cancelled %s https://cdn.example.com/c?access_token=%s", accountToken, urlSecret))
				return nil
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupQueueStatusTestDB(t)
			stale := &DbUploadTask{
				Source:              UploadSourceDirectoryMonitor,
				AccountId:           11,
				SourceType:          SourceType115,
				LocalFullPath:       "/watch/movie.mkv",
				RemoteFullPath:      "/remote/initial/movie.mkv",
				RemotePathId:        "parent-old",
				FileName:            "movie.mkv",
				Status:              UploadStatusUploading,
				SourceCleanupStatus: UploadSourceCleanupStatusPending,
				Account:             &Account{Token: accountToken},
			}
			if err := db.Db.Create(stale).Error; err != nil {
				t.Fatal(err)
			}

			// Simulate concurrent rule mutation cancelling cleanup in DB while worker holds stale struct.
			if err := db.Db.Model(&DbUploadTask{}).Where("id = ?", stale.ID).Updates(map[string]any{
				"source_cleanup_status": UploadSourceCleanupStatusNone,
				"source_cleanup_error":  wantCleanupErr,
				"source_deleted_at":     wantDeletedAt,
			}).Error; err != nil {
				t.Fatal(err)
			}

			// Mutate execution/remote fields in memory on the stale task.
			stale.UploadResult = UploadResultMultipartUploaded
			stale.ResumeState = UploadResumeStateResumedSession
			stale.UploadedBytes = 4096
			stale.RemoteFileId = "rf-100"
			stale.RemotePickCode = "pc-200"
			stale.RemoteSha1 = "sha1-abc"
			stale.RemoteMd5 = "md5-def"
			stale.RemoteFullPath = "/remote/final/movie.mkv"
			stale.RemotePathId = "parent-new"
			stale.ReplacedRemoteFileId = "rf-old"
			stale.FileSize = 4096
			stale.FileName = "movie-renamed.mkv"
			stale.LocalMtime = 1700000001000
			stale.LocalMtimeNs = 1700000001000000123
			stale.RapidWaitAttempts = 3
			stale.RapidWaitUntil = 1700000009000

			if err := tc.run(stale); err != nil {
				t.Fatalf("%s returned error: %v", tc.name, err)
			}

			var reloaded DbUploadTask
			if err := db.Db.First(&reloaded, stale.ID).Error; err != nil {
				t.Fatal(err)
			}
			if reloaded.Status != tc.wantStatus {
				t.Fatalf("status = %v, want %v", reloaded.Status, tc.wantStatus)
			}
			if reloaded.SourceCleanupStatus != UploadSourceCleanupStatusNone {
				t.Fatalf("source_cleanup_status = %q, want %q (stale save revived cleanup!)", reloaded.SourceCleanupStatus, UploadSourceCleanupStatusNone)
			}
			if reloaded.SourceCleanupError != wantCleanupErr {
				t.Fatalf("source_cleanup_error = %q, want %q", reloaded.SourceCleanupError, wantCleanupErr)
			}
			if reloaded.SourceDeletedAt != wantDeletedAt {
				t.Fatalf("source_deleted_at = %d, want %d", reloaded.SourceDeletedAt, wantDeletedAt)
			}
			if tc.checkRemoteFields {
				if reloaded.UploadResult != UploadResultMultipartUploaded ||
					reloaded.ResumeState != UploadResumeStateResumedSession ||
					reloaded.UploadedBytes != 4096 ||
					reloaded.RemoteFileId != "rf-100" ||
					reloaded.RemotePickCode != "pc-200" ||
					reloaded.RemoteSha1 != "sha1-abc" ||
					reloaded.RemoteMd5 != "md5-def" ||
					reloaded.RemoteFullPath != "/remote/final/movie.mkv" ||
					reloaded.RemotePathId != "parent-new" ||
					reloaded.ReplacedRemoteFileId != "rf-old" ||
					reloaded.FileSize != 4096 ||
					reloaded.FileName != "movie-renamed.mkv" ||
					reloaded.LocalMtime != 1700000001000 ||
					reloaded.LocalMtimeNs != 1700000001000000123 ||
					reloaded.RapidWaitAttempts != 3 ||
					reloaded.RapidWaitUntil != 1700000009000 {
					t.Fatalf("remote/execution fields were not fully persisted: %+v", reloaded)
				}
			}
			if tc.checkSanitizedErr {
				if strings.Contains(reloaded.Error, accountToken) || strings.Contains(reloaded.Error, urlSecret) || strings.Contains(reloaded.Error, "sig999") {
					t.Fatalf("persisted error leaked secrets/URL params: %q", reloaded.Error)
				}
				if stale.Error != reloaded.Error {
					t.Fatalf("in-memory error %q != persisted error %q", stale.Error, reloaded.Error)
				}
			}
		})
	}

	t.Run("revertRemoteCompletedFinalizing_sanitizes_error", func(t *testing.T) {
		setupQueueStatusTestDB(t)
		task := &DbUploadTask{
			Source:     UploadSourceDirectoryMonitor,
			AccountId:  11,
			SourceType: SourceType115,
			Status:     UploadStatusRemoteCompletedFinalizing,
			Account:    &Account{Token: accountToken},
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		err := task.revertRemoteCompletedFinalizing(fmt.Errorf("finalize failed %s https://api.example.com/x?token=%s", accountToken, urlSecret))
		if err != nil {
			t.Fatal(err)
		}
		var reloaded DbUploadTask
		if err := db.Db.First(&reloaded, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if strings.Contains(reloaded.Error, accountToken) || strings.Contains(reloaded.Error, urlSecret) {
			t.Fatalf("revertRemoteCompletedFinalizing leaked secrets: %q", reloaded.Error)
		}
		if task.Error != reloaded.Error {
			t.Fatalf("in-memory error %q != persisted error %q", task.Error, reloaded.Error)
		}
	})
}

func TestAddUploadTaskFromSyncFileKeepsOnlyStableParentID(t *testing.T) {
	tests := []struct {
		name       string
		sourceType SourceType
		parentID   string
		want       string
	}{
		{
			name:       "115 保留父目录 ID",
			sourceType: SourceType115,
			parentID:   "115-parent-id",
			want:       "115-parent-id",
		},
		{
			name:       "OpenList 路径型父目录不写入 ID 字段",
			sourceType: SourceTypeOpenList,
			parentID:   "/remote/openlist",
			want:       "",
		},
		{
			name:       "百度路径型父目录不写入 ID 字段",
			sourceType: SourceTypeBaiduPan,
			parentID:   "/remote/baidu",
			want:       "",
		},
		{
			name:       "本地目标路径不写入 ID 字段",
			sourceType: SourceTypeLocal,
			parentID:   "/remote/local",
			want:       "",
		},
	}

	for index, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupQueueStatusTestDB(t)
			file := &SyncFile{
				BaseModel:     BaseModel{ID: uint(index + 1)},
				SourceType:    tt.sourceType,
				ParentId:      tt.parentID,
				RemoteDirPath: "/remote/target",
				FileName:      "movie.mkv",
			}
			if err := AddUploadTaskFromSyncFile(file); err != nil {
				t.Fatalf("创建上传任务失败: %v", err)
			}

			var task DbUploadTask
			if err := db.Db.Where("sync_file_id = ?", file.ID).First(&task).Error; err != nil {
				t.Fatalf("读取上传任务失败: %v", err)
			}
			if task.RemotePathId != tt.want {
				t.Fatalf("remote_path_id = %q，期望 %q", task.RemotePathId, tt.want)
			}
		})
	}
}

func Test115UploadPreservesNameBoundariesForGeneration(t *testing.T) {
	for _, specialDirectory := range []bool{false, true} {
		setupQueueStatusTestDB(t)
		parent, localParent := "/Media", "/target/Media"
		if specialDirectory {
			parent, localParent = "/Media/FE-094/FC2", "/target/Media/FE-094／FC2"
		}
		name := "A/../B.nfo"
		file := &SyncFile{SyncPathId: 1, SourceType: SourceType115, ParentId: "parent-id", RemoteDirPath: parent, FileName: name,
			LocalFilePath: localParent + "/" + helpers.Local115Name(name), FileSize: 16}
		if err := AddUploadTaskFromSyncFile(file); err != nil {
			t.Fatal(err)
		}
		var task DbUploadTask
		if err := db.Db.Last(&task).Error; err != nil {
			t.Fatal(err)
		}
		if task.FileName != name || task.RemotePathId != "parent-id" || task.RemoteFullPath != parent+"/"+name {
			t.Fatalf("上传原名或组件边界丢失：%+v", task)
		}
		task.RemoteFileId, task.RemotePickCode = "uploaded-id", "uploaded-pick"
		generation, err := task.prepareStrmGenerationAfterUpload(t.Context())
		if err != nil || generation == nil {
			t.Fatalf("收尾任务失败：%+v %v", generation, err)
		}
		wantParent := parent
		if specialDirectory {
			wantParent = ""
		}
		if generation.FileName != name || generation.ParentId != "parent-id" || generation.Path != wantParent {
			t.Fatalf("收尾定位错误或非必要补查：%+v", generation)
		}
	}
}

func TestAddUploadTaskFromSyncFileKeepsOnlyStableReplacedFileID(t *testing.T) {
	tests := []struct {
		name       string
		file       SyncFile
		wantOldID  string
		wantFileID string
	}{
		{
			name: "115 使用文件 ID 作为旧文件 ID",
			file: SyncFile{
				SourceType: SourceType115,
				FileId:     "115-old-file-id",
			},
			wantOldID: "115-old-file-id",
		},
		{
			name: "百度使用 fs_id 作为旧文件 ID",
			file: SyncFile{
				SourceType:     SourceTypeBaiduPan,
				FileId:         "/remote/baidu/movie.mkv",
				RemoteObjectId: "baidu-old-fs-id",
			},
			wantOldID: "baidu-old-fs-id",
		},
		{
			name: "OpenList 使用对象 ID 作为旧文件 ID",
			file: SyncFile{
				SourceType:     SourceTypeOpenList,
				FileId:         "/remote/openlist/movie.mkv",
				RemoteObjectId: "openlist-old-object-id",
			},
			wantOldID: "openlist-old-object-id",
		},
		{
			name: "本地路径不冒充旧文件 ID",
			file: SyncFile{
				SourceType: SourceTypeLocal,
				FileId:     "/remote/local/movie.mkv",
			},
			wantOldID: "",
		},
	}

	for index, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupQueueStatusTestDB(t)
			file := tt.file
			file.BaseModel.ID = uint(index + 1)
			file.RemoteDirPath = "/remote/target"
			file.FileName = "movie.mkv"
			if err := AddUploadTaskFromSyncFile(&file); err != nil {
				t.Fatalf("创建上传任务失败: %v", err)
			}

			var task DbUploadTask
			if err := db.Db.Where("sync_file_id = ?", file.ID).First(&task).Error; err != nil {
				t.Fatalf("读取上传任务失败: %v", err)
			}
			if task.ReplacedRemoteFileId != tt.wantOldID {
				t.Fatalf("replaced_remote_file_id = %q，期望 %q", task.ReplacedRemoteFileId, tt.wantOldID)
			}
			if task.RemoteFileId != tt.wantFileID {
				t.Fatalf("remote_file_id = %q，期望 %q", task.RemoteFileId, tt.wantFileID)
			}
		})
	}
}

func TestAddUploadTaskFromSyncFileDeduplicatesActiveTasksWithinStorageScope(t *testing.T) {
	setupQueueStatusTestDB(t)

	newFile := func(id uint, sourceType SourceType, accountID, syncPathID uint) *SyncFile {
		return &SyncFile{
			BaseModel:     BaseModel{ID: id},
			SourceType:    sourceType,
			AccountId:     accountID,
			SyncPathId:    syncPathID,
			RemoteDirPath: "/remote/target",
			FileName:      "movie.mkv",
		}
	}

	if err := AddUploadTaskFromSyncFile(newFile(1, SourceType115, 1, 1)); err != nil {
		t.Fatalf("创建基准上传任务失败: %v", err)
	}
	for _, file := range []*SyncFile{
		newFile(2, SourceTypeBaiduPan, 1, 1),
		newFile(3, SourceType115, 2, 1),
	} {
		if err := AddUploadTaskFromSyncFile(file); err != nil {
			t.Fatalf("不同存储范围不应互相去重: %v", err)
		}
	}

	if err := AddUploadTaskFromSyncFile(newFile(4, SourceType115, 1, 2)); err == nil {
		t.Fatal("同一实际远端目标不应因同步目录不同而重复入队")
	}

	if err := db.Db.Model(&DbUploadTask{}).Where("sync_file_id = ?", 1).Update("status", UploadStatusCompleted).Error; err != nil {
		t.Fatalf("完成基准上传任务失败: %v", err)
	}
	if err := AddUploadTaskFromSyncFile(newFile(5, SourceType115, 1, 2)); err != nil {
		t.Fatalf("历史完成任务不应阻止重新入队: %v", err)
	}
	if err := AddUploadTaskFromSyncFile(newFile(6, SourceType115, 1, 3)); err == nil {
		t.Fatal("活跃上传任务不应被历史完成任务掩盖")
	}
}

func TestCreateUploadTaskWithDBRejectsActiveDuplicateAtInsert(t *testing.T) {
	setupQueueStatusTestDB(t)
	if err := createActiveUploadTaskUniqueIndexForTest(db.Db); err != nil {
		t.Fatalf("创建活跃上传任务唯一索引失败: %v", err)
	}

	first := &DbUploadTask{
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/target/movie.mkv",
		Status:         UploadStatusPending,
	}
	if err := createUploadTaskWithDB(db.Db, first); err != nil {
		t.Fatalf("创建基准上传任务失败: %v", err)
	}

	duplicate := &DbUploadTask{
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/target/movie.mkv",
		Status:         UploadStatusPending,
	}
	if err := createUploadTaskWithDB(db.Db, duplicate); !errors.Is(err, errActiveUploadTaskExists) {
		t.Fatalf("活跃目标冲突错误 = %v，期望 errActiveUploadTaskExists", err)
	}

	if err := createUploadTaskWithDB(db.Db, &DbUploadTask{
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/target/movie.mkv",
		Status:         UploadStatusCompleted,
	}); err != nil {
		t.Fatalf("已完成任务应不受活跃唯一约束影响: %v", err)
	}
}

func Test115UploadTargetIdentity(t *testing.T) {
	setupQueueStatusTestDB(t)
	test115UploadTargetIdentity(t)
}

func test115UploadTargetIdentity(t *testing.T) {
	t.Helper()
	if err := createActiveUploadTaskUniqueIndexForTest(db.Db); err != nil {
		t.Fatal(err)
	}
	for _, file := range []*SyncFile{
		{BaseModel: BaseModel{ID: 1}, SourceType: SourceType115, AccountId: 1, ParentId: "1", RemoteDirPath: "/Media", FileName: "A/B.nfo"},
		{BaseModel: BaseModel{ID: 2}, SourceType: SourceType115, AccountId: 1, ParentId: "2", RemoteDirPath: "/Media/A", FileName: "B.nfo"},
	} {
		if err := AddUploadTaskFromSyncFile(file); err != nil {
			t.Fatalf("不同真实目标不应因拼平路径相同而拒绝：%v", err)
		}
	}
	var tasks []DbUploadTask
	if err := db.Db.Order("id").Find(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 || tasks[0].RemoteFullPath != tasks[1].RemoteFullPath {
		t.Fatalf("测试未覆盖拼平路径相同的两个上传目标：%+v", tasks)
	}
	duplicate := &SyncFile{BaseModel: BaseModel{ID: 3}, SourceType: SourceType115, AccountId: 1, ParentId: "1", RemoteDirPath: "/RenamedMedia", FileName: "A/B.nfo"}
	if err := AddUploadTaskFromSyncFile(duplicate); err == nil {
		t.Fatalf("同一父 ID 和原名不应因展示路径变化重复入队：%v", err)
	}
	if err := createUploadTaskWithDB(db.Db, &DbUploadTask{
		Source: UploadSourceStrm, SourceType: SourceType115, AccountId: 1,
		RemotePathId: "1", FileName: "A/B.nfo", RemoteFullPath: "/RenamedMedia/A/B.nfo", Status: UploadStatusPending,
	}); !errors.Is(err, errActiveUploadTaskExists) {
		t.Fatalf("唯一索引没有保护真实目标：%v", err)
	}
	failed := &DbUploadTask{Source: UploadSourceStrm, SourceType: SourceType115, AccountId: 1, RemotePathId: "1", FileName: "A/B.nfo",
		RemoteFullPath: "/RenamedMedia/A/B.nfo", Status: UploadStatusFailed, Error: "保留失败原因"}
	independent := &DbUploadTask{Source: UploadSourceStrm, SourceType: SourceType115, AccountId: 1, RemotePathId: "3", FileName: "B.nfo",
		RemoteFullPath: tasks[0].RemoteFullPath, Status: UploadStatusFailed, Error: "应重试"}
	if err := db.Db.Create([]*DbUploadTask{failed, independent}).Error; err != nil {
		t.Fatal(err)
	}
	if err := RetryFailedUploadTasks(3); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(failed, failed.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(independent, independent.ID).Error; err != nil {
		t.Fatal(err)
	}
	if failed.Status != UploadStatusFailed || failed.RetryCount != 0 || failed.Error != "保留失败原因" ||
		independent.Status != UploadStatusPending || independent.RetryCount != 1 || independent.Error != "" {
		t.Fatalf("重试没有按真实目标区分：failed=%+v independent=%+v", failed, independent)
	}
}

func TestRetryFailedUploadTasksSkipsTaskWithActiveTarget(t *testing.T) {
	setupQueueStatusTestDB(t)
	if err := createActiveUploadTaskUniqueIndexForTest(db.Db); err != nil {
		t.Fatalf("创建活跃上传任务唯一索引失败: %v", err)
	}

	failed := &DbUploadTask{
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/target/movie.mkv",
		Status:         UploadStatusFailed,
		Error:          "保留失败原因",
	}
	active := &DbUploadTask{
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/target/movie.mkv",
		Status:         UploadStatusPending,
	}
	unrelated := &DbUploadTask{
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/target/other.mkv",
		Status:         UploadStatusFailed,
		Error:          "应重试",
	}
	if err := db.Db.Create([]*DbUploadTask{failed, active, unrelated}).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}

	if err := RetryFailedUploadTasks(3); err != nil {
		t.Fatalf("重试失败上传任务失败: %v", err)
	}

	var gotFailed, gotUnrelated DbUploadTask
	if err := db.Db.First(&gotFailed, failed.ID).Error; err != nil {
		t.Fatalf("读取被跳过的失败任务失败: %v", err)
	}
	if gotFailed.Status != UploadStatusFailed || gotFailed.RetryCount != 0 || gotFailed.Error != "保留失败原因" {
		t.Fatalf("存在同目标活跃任务时失败记录不应被重试: %+v", gotFailed)
	}
	if err := db.Db.First(&gotUnrelated, unrelated.ID).Error; err != nil {
		t.Fatalf("读取无冲突失败任务失败: %v", err)
	}
	if gotUnrelated.Status != UploadStatusPending || gotUnrelated.RetryCount != 1 || gotUnrelated.Error != "" {
		t.Fatalf("无冲突失败任务应被重试: %+v", gotUnrelated)
	}
}

func TestClearExpireUploadTasksDeletesTasksOlderThanSevenDays(t *testing.T) {
	setupQueueStatusTestDB(t)

	now := helpers.NowUnixMilli()
	oldPending := &DbUploadTask{
		BaseModel:      BaseModel{CreatedAt: now - 8*24*3600*1000},
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/old-pending.mkv",
		Status:         UploadStatusPending,
	}
	oldUploading := &DbUploadTask{
		BaseModel:      BaseModel{CreatedAt: now - 8*24*3600*1000},
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/old-uploading.mkv",
		Status:         UploadStatusUploading,
	}
	oldPendingFinalize := &DbUploadTask{
		BaseModel:      BaseModel{CreatedAt: now - 8*24*3600*1000},
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/old-pending-finalize.mkv",
		Status:         UploadStatusRemoteCompletedPendingFinalize,
	}
	recentCompleted := &DbUploadTask{
		BaseModel:      BaseModel{CreatedAt: now - 6*24*3600*1000},
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/recent-completed.mkv",
		Status:         UploadStatusCompleted,
	}
	oldCompleted := &DbUploadTask{
		BaseModel:      BaseModel{CreatedAt: now - 8*24*3600*1000},
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/old-completed.mkv",
		Status:         UploadStatusCompleted,
	}
	oldFailed := &DbUploadTask{
		BaseModel:      BaseModel{CreatedAt: now - 8*24*3600*1000},
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/old-failed.mkv",
		Status:         UploadStatusFailed,
	}
	oldCancelled := &DbUploadTask{
		BaseModel:      BaseModel{CreatedAt: now - 8*24*3600*1000},
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/old-cancelled.mkv",
		Status:         UploadStatusCancelled,
	}
	for _, task := range []*DbUploadTask{
		oldPending,
		oldUploading,
		oldPendingFinalize,
		recentCompleted,
		oldCompleted,
		oldFailed,
		oldCancelled,
	} {
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建测试上传任务失败: %v", err)
		}
	}

	activeSession := &UploadSession{UploadTaskId: oldUploading.ID, Status: UploadSessionStatusMultipart}
	expiredTaskSession := &UploadSession{UploadTaskId: oldFailed.ID, Status: UploadSessionStatusFailed}
	orphanSession := &UploadSession{UploadTaskId: 99999, Status: UploadSessionStatusCompleted}
	for _, session := range []*UploadSession{activeSession, expiredTaskSession, orphanSession} {
		if err := db.Db.Create(session).Error; err != nil {
			t.Fatalf("创建上传会话失败: %v", err)
		}
	}

	if err := ClearExpireUploadTasks(); err != nil {
		t.Fatalf("清理过期上传任务失败: %v", err)
	}

	var remaining []DbUploadTask
	if err := db.Db.Order("id").Find(&remaining).Error; err != nil {
		t.Fatalf("查询剩余上传任务失败: %v", err)
	}
	remainingIDs := make(map[uint]bool, len(remaining))
	for _, task := range remaining {
		remainingIDs[task.ID] = true
	}
	for _, kept := range []*DbUploadTask{oldPending, oldUploading, oldPendingFinalize, recentCompleted} {
		if !remainingIDs[kept.ID] {
			t.Fatalf("期望保留上传任务 ID=%d (%s)，实际被误删", kept.ID, kept.RemoteFullPath)
		}
	}
	for _, deleted := range []*DbUploadTask{oldCompleted, oldFailed, oldCancelled} {
		if remainingIDs[deleted.ID] {
			t.Fatalf("期望清理过期终态上传任务 ID=%d (%s)，实际仍存在", deleted.ID, deleted.RemoteFullPath)
		}
	}

	var sessions []UploadSession
	if err := db.Db.Order("id").Find(&sessions).Error; err != nil {
		t.Fatalf("查询剩余上传会话失败: %v", err)
	}
	if len(sessions) != 1 || sessions[0].ID != activeSession.ID {
		t.Fatalf("清理后剩余上传会话 = %+v，期望仅保留活跃任务会话 ID=%d", sessions, activeSession.ID)
	}
}

func TestUploadTaskFinishAndClearPathsCleanupUploadSessions(t *testing.T) {
	setupQueueStatusTestDB(t)

	completedTask := &DbUploadTask{Status: UploadStatusUploading}
	cancelledTask := &DbUploadTask{Status: UploadStatusUploading}
	pendingTask := &DbUploadTask{Status: UploadStatusPending}
	failedTask := &DbUploadTask{Status: UploadStatusFailed}
	for _, task := range []*DbUploadTask{completedTask, cancelledTask, pendingTask, failedTask} {
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建上传任务失败: %v", err)
		}
		if err := db.Db.Create(&UploadSession{UploadTaskId: task.ID, Status: UploadSessionStatusMultipart}).Error; err != nil {
			t.Fatalf("创建上传会话失败: %v", err)
		}
	}

	completedTask.Complete()
	cancelledTask.Cancel()
	var count int64
	if err := db.Db.Model(&UploadSession{}).Where("upload_task_id IN ?", []uint{completedTask.ID, cancelledTask.ID}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("完成或取消任务后应清理关联上传会话，剩余 count=%d", count)
	}

	if err := ClearPendingUploadTasks(); err != nil {
		t.Fatalf("ClearPendingUploadTasks 失败: %v", err)
	}
	if err := ClearUploadSuccessAndFailed(); err != nil {
		t.Fatalf("ClearUploadSuccessAndFailed 失败: %v", err)
	}
	if err := db.Db.Model(&UploadSession{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("清空待上传与成功/失败任务后不应残留上传会话，剩余 count=%d", count)
	}
}

func TestClearExpiredUploadTasksWithDBProtectsDependenciesAndRecentEndTime(t *testing.T) {
	setupQueueStatusTestDB(t)
	if err := db.Db.AutoMigrate(&DirectoryUploadProcessedFile{}, &StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移关联表失败: %v", err)
	}

	now := time.Unix(1_800_000_000, 0).UTC()
	cutoff := now.AddDate(0, 0, -7).UnixMilli()
	old10d := now.AddDate(0, 0, -10).UnixMilli()
	recent2d := now.AddDate(0, 0, -2).UnixMilli()

	// (a) 超过 7 天的已完成任务但仍在等待源文件清理：必须保留任务及其会话。
	pendingCleanupTask := &DbUploadTask{
		BaseModel:           BaseModel{CreatedAt: old10d, UpdatedAt: old10d},
		EndTime:             old10d,
		Status:              UploadStatusCompleted,
		SourceCleanupStatus: UploadSourceCleanupStatusPending,
		RemoteFullPath:      "/remote/pending-cleanup.mkv",
	}
	// (b1) 超过 7 天的已完成任务仍被待补发 STRM 的目录监控账本引用：必须保留。
	awaitingStrmTask := &DbUploadTask{
		BaseModel:           BaseModel{CreatedAt: old10d, UpdatedAt: old10d},
		EndTime:             old10d,
		Status:              UploadStatusCompleted,
		SourceCleanupStatus: UploadSourceCleanupStatusNone,
		RemoteFullPath:      "/remote/awaiting-strm.mkv",
	}
	// (b2) 超过 7 天的已完成任务仍关联活跃 STRM 生成任务：必须保留。
	activeStrmTask := &DbUploadTask{
		BaseModel:           BaseModel{CreatedAt: old10d, UpdatedAt: old10d},
		EndTime:             old10d,
		Status:              UploadStatusCompleted,
		SourceCleanupStatus: UploadSourceCleanupStatusCompleted,
		RemoteFullPath:      "/remote/active-strm.mkv",
	}
	// (c) 创建于 10 天前但 2 天前才完成：按 ended_at 保护，必须保留。
	recentEndedTask := &DbUploadTask{
		BaseModel:           BaseModel{CreatedAt: old10d, UpdatedAt: recent2d},
		EndTime:             recent2d,
		Status:              UploadStatusCompleted,
		SourceCleanupStatus: UploadSourceCleanupStatusCompleted,
		RemoteFullPath:      "/remote/recent-ended.mkv",
	}
	// (d) 超过 7 天、无待删源且仅关联终态 STRM/终态账本的已完成任务：可安全清理。
	eligibleTask := &DbUploadTask{
		BaseModel:           BaseModel{CreatedAt: old10d, UpdatedAt: old10d},
		EndTime:             old10d,
		Status:              UploadStatusCompleted,
		SourceCleanupStatus: UploadSourceCleanupStatusCompleted,
		RemoteFullPath:      "/remote/eligible.mkv",
	}
	for _, task := range []*DbUploadTask{pendingCleanupTask, awaitingStrmTask, activeStrmTask, recentEndedTask, eligibleTask} {
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建上传任务失败: %v", err)
		}
	}

	// 为每条任务都写入一个会话，再额外写入 1 条孤儿会话，验证会话删除与任务删除共用同一准入条件。
	sessionsByTask := make(map[uint]uint, 5)
	for _, task := range []*DbUploadTask{pendingCleanupTask, awaitingStrmTask, activeStrmTask, recentEndedTask, eligibleTask} {
		sess := &UploadSession{UploadTaskId: task.ID, Status: UploadSessionStatusMultipart}
		if err := db.Db.Create(sess).Error; err != nil {
			t.Fatalf("创建上传会话失败: %v", err)
		}
		sessionsByTask[task.ID] = sess.ID
	}
	orphanSession := &UploadSession{UploadTaskId: 999999, Status: UploadSessionStatusCompleted}
	if err := db.Db.Create(orphanSession).Error; err != nil {
		t.Fatalf("创建孤儿上传会话失败: %v", err)
	}

	// 目录监控账本：awaitingStrmTask 为 uploaded_pending_strm（应保护）；eligibleTask 为 uploaded（终态不保护）。
	for _, rec := range []*DirectoryUploadProcessedFile{
		{
			SourceKey:    "key-awaiting-strm",
			Result:       DirectoryUploadProcessedResultUploadedPendingStrm,
			UploadTaskId: awaitingStrmTask.ID,
			ProcessedAt:  old10d,
			LastSeenAt:   old10d,
		},
		{
			SourceKey:    "key-eligible-uploaded",
			Result:       DirectoryUploadProcessedResultUploaded,
			UploadTaskId: eligibleTask.ID,
			ProcessedAt:  old10d,
			LastSeenAt:   old10d,
		},
	} {
		if err := db.Db.Create(rec).Error; err != nil {
			t.Fatalf("创建目录监控账本失败: %v", err)
		}
	}

	// STRM 生成任务：activeStrmTask 关联 running（应保护）；eligibleTask 关联 completed（终态不保护）。
	for _, strmTask := range []*StrmGenerationTask{
		{
			BaseModel:    BaseModel{CreatedAt: old10d, UpdatedAt: old10d},
			UploadTaskId: activeStrmTask.ID,
			Status:       StrmGenerationStatusRunning,
		},
		{
			BaseModel:    BaseModel{CreatedAt: old10d, UpdatedAt: old10d},
			UploadTaskId: eligibleTask.ID,
			Status:       StrmGenerationStatusCompleted,
		},
	} {
		if err := db.Db.Create(strmTask).Error; err != nil {
			t.Fatalf("创建 STRM 生成任务失败: %v", err)
		}
	}

	tasksDeleted, sessionsDeleted, err := ClearExpiredUploadTasksWithDB(db.Db, cutoff)
	if err != nil {
		t.Fatalf("ClearExpiredUploadTasksWithDB 失败: %v", err)
	}
	if tasksDeleted != 1 || sessionsDeleted != 2 {
		t.Fatalf("清理数量 = tasks:%d sessions:%d，期望 tasks:1 sessions:2（1 级联 + 1 孤儿）", tasksDeleted, sessionsDeleted)
	}

	var remainingTasks []DbUploadTask
	if err := db.Db.Order("id ASC").Find(&remainingTasks).Error; err != nil {
		t.Fatal(err)
	}
	remainingTaskIDs := make(map[uint]bool, len(remainingTasks))
	for _, task := range remainingTasks {
		remainingTaskIDs[task.ID] = true
	}
	for _, kept := range []*DbUploadTask{pendingCleanupTask, awaitingStrmTask, activeStrmTask, recentEndedTask} {
		if !remainingTaskIDs[kept.ID] {
			t.Fatalf("受保护上传任务 %s (id=%d) 被误删", kept.RemoteFullPath, kept.ID)
		}
	}
	if remainingTaskIDs[eligibleTask.ID] {
		t.Fatalf("符合清理条件的上传任务 %s (id=%d) 未被删除", eligibleTask.RemoteFullPath, eligibleTask.ID)
	}

	var remainingSessions []UploadSession
	if err := db.Db.Order("id ASC").Find(&remainingSessions).Error; err != nil {
		t.Fatal(err)
	}
	remainingSessionIDs := make(map[uint]bool, len(remainingSessions))
	for _, sess := range remainingSessions {
		remainingSessionIDs[sess.ID] = true
	}
	for _, kept := range []*DbUploadTask{pendingCleanupTask, awaitingStrmTask, activeStrmTask, recentEndedTask} {
		if !remainingSessionIDs[sessionsByTask[kept.ID]] {
			t.Fatalf("受保护上传任务 %s 的会话被误删", kept.RemoteFullPath)
		}
	}
	if remainingSessionIDs[sessionsByTask[eligibleTask.ID]] || remainingSessionIDs[orphanSession.ID] {
		t.Fatalf("过期任务会话与孤儿会话应已清理，剩余=%+v", remainingSessions)
	}
}

func TestPublishUploadQueueChangedIncludesSourceDeletedAt(t *testing.T) {
	events, unsubscribe := realtime.GlobalEventHub.Subscribe(1)
	defer unsubscribe()

	publishUploadQueueChanged(&DbUploadTask{
		ID:                  7,
		Source:              UploadSourceDirectoryMonitor,
		SourceCleanupStatus: UploadSourceCleanupStatusCompleted,
		SourceDeletedAt:     1_700_000_000,
	}, "source_cleanup_changed")

	event := <-events
	payload, ok := event.Data.(realtime.QueueChangedPayload)
	if !ok {
		t.Fatalf("事件 payload 类型 = %T，期望 QueueChangedPayload", event.Data)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("序列化队列更新 payload 失败：%v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("解析队列更新 payload 失败：%v", err)
	}
	if got, ok := fields["source_deleted_at"].(float64); !ok || got != 1_700_000_000 {
		t.Fatalf("source_deleted_at = %#v，期望 1700000000", fields["source_deleted_at"])
	}
	if got, ok := fields["rapid_wait_attempts"].(float64); !ok || got != 0 {
		t.Fatalf("rapid_wait_attempts 应显式序列化为 0 以清零前端残留：%#v", fields["rapid_wait_attempts"])
	}
	if got, ok := fields["rapid_wait_until"].(float64); !ok || got != 0 {
		t.Fatalf("rapid_wait_until 应显式序列化为 0 以清零前端残留：%#v", fields["rapid_wait_until"])
	}
}

func TestResolveLegacyV74RapidWaitSettings(t *testing.T) {
	tests := []struct {
		name            string
		enabled         int
		interval        int
		timeout         int
		wantTimeout     int
		wantMaxInterval int
		wantMaxAttempts int
	}{
		{name: "未开启且原超时为 0 补全套默认", enabled: 0, interval: 60, timeout: 0, wantTimeout: 1800, wantMaxInterval: 900, wantMaxAttempts: 5},
		{name: "已开启且原超时为 0 保持双 0 不等待语义", enabled: 1, interval: 60, timeout: 0, wantTimeout: 0, wantMaxInterval: 900, wantMaxAttempts: 0},
		{name: "自定义超时保留原值", enabled: 0, interval: 60, timeout: 600, wantTimeout: 600, wantMaxInterval: 900, wantMaxAttempts: 5},
		{name: "旧初始间隔大于 900 时最大间隔回落为 0 保持固定间隔", enabled: 1, interval: 1200, timeout: 3600, wantTimeout: 3600, wantMaxInterval: 0, wantMaxAttempts: 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotTimeout, gotMaxInterval, gotMaxAttempts := ResolveLegacyV74RapidWaitSettings(tt.enabled, tt.interval, tt.timeout)
			if gotTimeout != tt.wantTimeout || gotMaxInterval != tt.wantMaxInterval || gotMaxAttempts != tt.wantMaxAttempts {
				t.Fatalf("ResolveLegacyV74RapidWaitSettings(%d,%d,%d) = (%d,%d,%d)，期望 (%d,%d,%d)",
					tt.enabled, tt.interval, tt.timeout,
					gotTimeout, gotMaxInterval, gotMaxAttempts,
					tt.wantTimeout, tt.wantMaxInterval, tt.wantMaxAttempts,
				)
			}
		})
	}
}

func TestUploadTaskCleanupsDeleteParentBeforeOrphanSessionsAndKeepActiveCheckpoints(t *testing.T) {
	t.Run("ClearPendingUploadTasks先删父表并保留并发领取活跃断点", func(t *testing.T) {
		setupQueueStatusTestDB(t)
		pendingToDelete := &DbUploadTask{AccountId: 1, FileName: "pending-delete.mkv", Status: UploadStatusPending}
		claimedConcurrently := &DbUploadTask{AccountId: 1, FileName: "pending-claimed.mkv", Status: UploadStatusPending}
		alreadyUploading := &DbUploadTask{AccountId: 1, FileName: "uploading.mkv", Status: UploadStatusUploading}
		for _, task := range []*DbUploadTask{pendingToDelete, claimedConcurrently, alreadyUploading} {
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Create(&UploadSession{
				UploadTaskId: task.ID,
				AccountId:    task.AccountId,
				UploadId:     fmt.Sprintf("oss-%d", task.ID),
				Status:       UploadSessionStatusMultipart,
			}).Error; err != nil {
				t.Fatal(err)
			}
		}
		orphan := &UploadSession{UploadTaskId: 99999, AccountId: 1, UploadId: "oss-orphan", Status: UploadSessionStatusMultipart}
		if err := db.Db.Create(orphan).Error; err != nil {
			t.Fatal(err)
		}

		var deleteOrder []string
		simulated := false
		const cbName = "test:d6_clear_pending_order"
		if err := db.Db.Callback().Delete().Before("gorm:delete").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Schema == nil {
				return
			}
			table := tx.Statement.Schema.Table
			deleteOrder = append(deleteOrder, table)
			if table == (DbUploadTask{}).TableName() && !simulated {
				simulated = true
				if err := tx.Session(&gorm.Session{NewDB: true}).Model(&DbUploadTask{}).
					Where("id = ?", claimedConcurrently.ID).
					Update("status", UploadStatusUploading).Error; err != nil {
					tx.AddError(err)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = db.Db.Callback().Delete().Remove(cbName)
		})

		if err := ClearPendingUploadTasks(); err != nil {
			t.Fatalf("ClearPendingUploadTasks 失败：%v", err)
		}
		wantOrder := []string{(DbUploadTask{}).TableName(), "upload_sessions"}
		if !slices.Equal(deleteOrder, wantOrder) {
			t.Fatalf("删除顺序 = %v，期望先删父表再删无主会话 %v", deleteOrder, wantOrder)
		}

		var remainingTasks []DbUploadTask
		if err := db.Db.Order("id ASC").Find(&remainingTasks).Error; err != nil {
			t.Fatal(err)
		}
		var gotTaskIDs []uint
		for _, task := range remainingTasks {
			gotTaskIDs = append(gotTaskIDs, task.ID)
		}
		if !slices.Equal(gotTaskIDs, []uint{claimedConcurrently.ID, alreadyUploading.ID}) {
			t.Fatalf("剩余任务 = %v，期望保留并发领取与活跃任务 [%d %d]", gotTaskIDs, claimedConcurrently.ID, alreadyUploading.ID)
		}

		var remainingSessions []UploadSession
		if err := db.Db.Order("upload_task_id ASC").Find(&remainingSessions).Error; err != nil {
			t.Fatal(err)
		}
		var gotSessionTaskIDs []uint
		for _, sess := range remainingSessions {
			gotSessionTaskIDs = append(gotSessionTaskIDs, sess.UploadTaskId)
		}
		if !slices.Equal(gotSessionTaskIDs, []uint{claimedConcurrently.ID, alreadyUploading.ID}) {
			t.Fatalf("剩余会话所属任务 = %v，期望完整保留活跃断点 [%d %d]", gotSessionTaskIDs, claimedConcurrently.ID, alreadyUploading.ID)
		}
	})

	t.Run("ClearUploadSuccessAndFailed先删父表并保留并发重试活跃断点", func(t *testing.T) {
		setupQueueStatusTestDB(t)
		completedTask := &DbUploadTask{AccountId: 1, FileName: "done.mkv", Status: UploadStatusCompleted}
		retriedFailedTask := &DbUploadTask{AccountId: 1, FileName: "retried.mkv", Status: UploadStatusFailed}
		uploadingTask := &DbUploadTask{AccountId: 1, FileName: "active.mkv", Status: UploadStatusUploading}
		for _, task := range []*DbUploadTask{completedTask, retriedFailedTask, uploadingTask} {
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Create(&UploadSession{
				UploadTaskId: task.ID,
				AccountId:    task.AccountId,
				UploadId:     fmt.Sprintf("oss-%d", task.ID),
				Status:       UploadSessionStatusMultipart,
			}).Error; err != nil {
				t.Fatal(err)
			}
		}

		var deleteOrder []string
		simulated := false
		const cbName = "test:d6_clear_success_failed_order"
		if err := db.Db.Callback().Delete().Before("gorm:delete").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Schema == nil {
				return
			}
			table := tx.Statement.Schema.Table
			deleteOrder = append(deleteOrder, table)
			if table == (DbUploadTask{}).TableName() && !simulated {
				simulated = true
				if err := tx.Session(&gorm.Session{NewDB: true}).Model(&DbUploadTask{}).
					Where("id = ?", retriedFailedTask.ID).
					Update("status", UploadStatusUploading).Error; err != nil {
					tx.AddError(err)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = db.Db.Callback().Delete().Remove(cbName)
		})

		if err := ClearUploadSuccessAndFailed(); err != nil {
			t.Fatalf("ClearUploadSuccessAndFailed 失败：%v", err)
		}
		wantOrder := []string{(DbUploadTask{}).TableName(), "upload_sessions"}
		if !slices.Equal(deleteOrder, wantOrder) {
			t.Fatalf("删除顺序 = %v，期望 %v", deleteOrder, wantOrder)
		}

		var remainingSessions []UploadSession
		if err := db.Db.Order("upload_task_id ASC").Find(&remainingSessions).Error; err != nil {
			t.Fatal(err)
		}
		var gotSessionTaskIDs []uint
		for _, sess := range remainingSessions {
			gotSessionTaskIDs = append(gotSessionTaskIDs, sess.UploadTaskId)
		}
		if !slices.Equal(gotSessionTaskIDs, []uint{retriedFailedTask.ID, uploadingTask.ID}) {
			t.Fatalf("剩余会话所属任务 = %v，期望保留并发重试与活跃断点 [%d %d]", gotSessionTaskIDs, retriedFailedTask.ID, uploadingTask.ID)
		}
	})

	t.Run("ClearExpiredUploadTasksWithDB先删父表再清无主会话", func(t *testing.T) {
		setupQueueStatusTestDB(t)
		cutoff := helpers.NowUnixMilli()
		oldEnded := cutoff - 3600*1000
		expiredTask := &DbUploadTask{AccountId: 1, FileName: "expired.mkv", Status: UploadStatusCompleted, EndTime: oldEnded}
		retriedExpired := &DbUploadTask{AccountId: 1, FileName: "expired-retried.mkv", Status: UploadStatusFailed, EndTime: oldEnded}
		for _, task := range []*DbUploadTask{expiredTask, retriedExpired} {
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Create(&UploadSession{
				UploadTaskId: task.ID,
				AccountId:    task.AccountId,
				UploadId:     fmt.Sprintf("oss-%d", task.ID),
				Status:       UploadSessionStatusMultipart,
			}).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Db.Create(&UploadSession{UploadTaskId: 88888, AccountId: 1, UploadId: "oss-orphan", Status: UploadSessionStatusMultipart}).Error; err != nil {
			t.Fatal(err)
		}

		var deleteOrder []string
		simulated := false
		const cbName = "test:d6_clear_expired_order"
		if err := db.Db.Callback().Delete().Before("gorm:delete").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Schema == nil {
				return
			}
			table := tx.Statement.Schema.Table
			deleteOrder = append(deleteOrder, table)
			if table == (DbUploadTask{}).TableName() && !simulated {
				simulated = true
				if err := tx.Session(&gorm.Session{NewDB: true}).Model(&DbUploadTask{}).
					Where("id = ?", retriedExpired.ID).
					Update("status", UploadStatusUploading).Error; err != nil {
					tx.AddError(err)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = db.Db.Callback().Delete().Remove(cbName)
		})

		tasksDeleted, sessionsDeleted, err := ClearExpiredUploadTasksWithDB(db.Db, cutoff)
		if err != nil {
			t.Fatalf("ClearExpiredUploadTasksWithDB 失败：%v", err)
		}
		wantOrder := []string{(DbUploadTask{}).TableName(), "upload_sessions"}
		if !slices.Equal(deleteOrder, wantOrder) {
			t.Fatalf("删除顺序 = %v，期望 %v", deleteOrder, wantOrder)
		}
		if tasksDeleted != 1 || sessionsDeleted != 2 {
			t.Fatalf("删除统计 = (tasks=%d, sessions=%d)，期望 (1, 2)", tasksDeleted, sessionsDeleted)
		}
		var remainingSessions []UploadSession
		if err := db.Db.Find(&remainingSessions).Error; err != nil {
			t.Fatal(err)
		}
		if len(remainingSessions) != 1 || remainingSessions[0].UploadTaskId != retriedExpired.ID {
			t.Fatalf("剩余会话 = %+v，期望仅保留并发重试活跃任务 %d 的断点", remainingSessions, retriedExpired.ID)
		}
	})
}

func TestDbUploadTaskJSONOmitsLocalMtimeNs(t *testing.T) {
	task := DbUploadTask{
		FileName:     "movie.mkv",
		FileSize:     5_368_709_120,
		LocalMtime:   1_700_000_000_123,
		LocalMtimeNs: 1_700_000_000_123_456_789, // 超出 JS MAX_SAFE_INTEGER，严禁序列化到 JSON
	}
	raw, err := json.Marshal(task)
	if err != nil {
		t.Fatalf("序列化 DbUploadTask 失败: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("反序列化 DbUploadTask JSON 失败: %v", err)
	}
	if _, leaked := decoded["local_mtime_ns"]; leaked {
		t.Fatalf("DbUploadTask JSON 严禁暴露 local_mtime_ns: %s", string(raw))
	}
	gotMtime, ok := decoded["local_mtime"].(float64)
	if !ok || int64(gotMtime) != task.LocalMtime {
		t.Fatalf("DbUploadTask JSON local_mtime = %v，期望 %d", decoded["local_mtime"], task.LocalMtime)
	}
	gotSize, ok := decoded["file_size"].(float64)
	if !ok || int64(gotSize) != task.FileSize {
		t.Fatalf("DbUploadTask JSON file_size = %v，期望 %d", decoded["file_size"], task.FileSize)
	}
}

func TestUploadTaskStatusGuardsAndManualClearProtection(t *testing.T) {
	t.Run("cancelled_task_cannot_be_resurrected_and_clears_pending_cleanup", func(t *testing.T) {
		setupQueueStatusTestDB(t)
		task := &DbUploadTask{
			Source:              UploadSourceDirectoryMonitor,
			AccountId:           21,
			SourceType:          SourceType115,
			LocalFullPath:       "/watch/cancelled.mkv",
			RemoteFullPath:      "/remote/cancelled.mkv",
			RemotePathId:        "p-21",
			FileName:            "cancelled.mkv",
			Status:              UploadStatusUploading,
			SourceCleanupStatus: UploadSourceCleanupStatusPending,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}

		// 并发取消应将 source_cleanup_status 从 pending 收敛为 none。
		cancelCopy := *task
		cancelCopy.cancelWithError(errors.New("源文件已变动"))

		var afterCancel DbUploadTask
		if err := db.Db.First(&afterCancel, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if afterCancel.Status != UploadStatusCancelled || afterCancel.SourceCleanupStatus != UploadSourceCleanupStatusNone {
			t.Fatalf("取消后状态异常: status=%s cleanup=%s", afterCancel.Status.String(), afterCancel.SourceCleanupStatus)
		}

		// 在途 worker 持旧对象调用 MarkRemoteCompletedPendingFinalize / complete / Fail 均不得复活已取消任务。
		if err := task.MarkRemoteCompletedPendingFinalize(); !errors.Is(err, ErrUploadTaskStateChanged) {
			t.Fatalf("已取消任务 MarkRemoteCompletedPendingFinalize err = %v，期望 ErrUploadTaskStateChanged", err)
		}
		if err := task.complete(); !errors.Is(err, ErrUploadTaskStateChanged) {
			t.Fatalf("已取消任务 complete err = %v，期望 ErrUploadTaskStateChanged", err)
		}
		task.Fail(errors.New("late worker error"))

		var final DbUploadTask
		if err := db.Db.First(&final, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if final.Status != UploadStatusCancelled {
			t.Fatalf("已取消任务被意外覆盖为 %s", final.Status.String())
		}
	})

	t.Run("ClearUploadSuccessAndFailed_protects_pending_cleanup_and_active_strm_but_removes_non_cleanup_terminals", func(t *testing.T) {
		setupQueueStatusTestDB(t)
		if err := db.Db.AutoMigrate(&DirectoryUploadProcessedFile{}, &StrmGenerationTask{}, &UploadSession{}); err != nil {
			t.Fatal(err)
		}

		// 1. 已完成且待删源（有效上传）-> 必须保留
		protectedCleanup := &DbUploadTask{
			Source:              UploadSourceDirectoryMonitor,
			SourceType:          SourceType115,
			AccountId:           1,
			LocalFullPath:       "/watch/keep-cleanup.mkv",
			RemoteFullPath:      "/remote/keep-cleanup.mkv",
			FileName:            "keep-cleanup.mkv",
			Status:              UploadStatusCompleted,
			UploadResult:        UploadResultMultipartUploaded,
			SourceCleanupStatus: UploadSourceCleanupStatusPending,
		}
		// 2. 已完成但关联活跃 STRM 任务 -> 必须保留
		protectedStrm := &DbUploadTask{
			Source:              UploadSourceDirectoryMonitor,
			SourceType:          SourceType115,
			AccountId:           1,
			LocalFullPath:       "/watch/keep-strm.mkv",
			RemoteFullPath:      "/remote/keep-strm.mkv",
			FileName:            "keep-strm.mkv",
			Status:              UploadStatusCompleted,
			UploadResult:        UploadResultMultipartUploaded,
			SourceCleanupStatus: UploadSourceCleanupStatusNone,
		}
		// 3. 失败任务（即使遗留 pending）-> 永不删源，允许清除并级联删会话
		removableFailed := &DbUploadTask{
			Source:              UploadSourceDirectoryMonitor,
			SourceType:          SourceType115,
			AccountId:           1,
			LocalFullPath:       "/watch/remove-failed.mkv",
			RemoteFullPath:      "/remote/remove-failed.mkv",
			FileName:            "remove-failed.mkv",
			Status:              UploadStatusFailed,
			SourceCleanupStatus: UploadSourceCleanupStatusPending,
		}
		// 4. 秒传跳过任务（即使遗留 pending）-> 永不删源，允许清除
		removableSkipped := &DbUploadTask{
			Source:              UploadSourceDirectoryMonitor,
			SourceType:          SourceType115,
			AccountId:           1,
			LocalFullPath:       "/watch/remove-skipped.mkv",
			RemoteFullPath:      "/remote/remove-skipped.mkv",
			FileName:            "remove-skipped.mkv",
			Status:              UploadStatusCompleted,
			UploadResult:        UploadResultSkippedAfterRapidWait,
			SourceCleanupStatus: UploadSourceCleanupStatusPending,
		}
		for _, item := range []*DbUploadTask{protectedCleanup, protectedStrm, removableFailed, removableSkipped} {
			if err := db.Db.Create(item).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Db.Create(&StrmGenerationTask{
			UploadTaskId: protectedStrm.ID,
			TaskType:     StrmGenerationTaskTypeFile,
			Status:       StrmGenerationStatusPending,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Create(&UploadSession{
			UploadTaskId: removableFailed.ID,
			AccountId:    1,
			Status:       UploadSessionStatusFailed,
		}).Error; err != nil {
			t.Fatal(err)
		}

		if err := ClearUploadSuccessAndFailed(); err != nil {
			t.Fatalf("ClearUploadSuccessAndFailed 失败: %v", err)
		}

		var remaining []DbUploadTask
		if err := db.Db.Order("id ASC").Find(&remaining).Error; err != nil {
			t.Fatal(err)
		}
		gotIDs := make([]uint, 0, len(remaining))
		for _, r := range remaining {
			gotIDs = append(gotIDs, r.ID)
		}
		wantIDs := []uint{protectedCleanup.ID, protectedStrm.ID}
		if !slices.Equal(gotIDs, wantIDs) {
			t.Fatalf("手动清空后剩余上传任务 ID = %v，期望仅保留受保护任务 %v", gotIDs, wantIDs)
		}
		var sessionCount int64
		if err := db.Db.Model(&UploadSession{}).Where("upload_task_id = ?", removableFailed.ID).Count(&sessionCount).Error; err != nil {
			t.Fatal(err)
		}
		if sessionCount != 0 {
			t.Fatalf("已清除失败任务的上传会话未级联回收，count=%d", sessionCount)
		}
	})

	t.Run("completed_task_cannot_be_cancelled_and_zero_cutoff_deletes_nothing_and_latest_completed_strm_keeps_pending", func(t *testing.T) {
		setupQueueStatusTestDB(t)
		if err := db.Db.AutoMigrate(&DirectoryUploadProcessedFile{}, &StrmGenerationTask{}, &UploadSession{}); err != nil {
			t.Fatal(err)
		}
		done := &DbUploadTask{
			Source:              UploadSourceDirectoryMonitor,
			SourceType:          SourceType115,
			AccountId:           1,
			LocalFullPath:       "/watch/done.mkv",
			RemoteFullPath:      "/remote/done.mkv",
			FileName:            "done.mkv",
			Status:              UploadStatusCompleted,
			UploadResult:        UploadResultMultipartUploaded,
			SourceCleanupStatus: UploadSourceCleanupStatusPending,
		}
		if err := db.Db.Create(done).Error; err != nil {
			t.Fatal(err)
		}
		// 已完成任务不可被 Cancel 回写为 cancelled，且 cutoff=0 不应误删历史记录。
		doneCopy := *done
		doneCopy.Cancel()
		var reloadedDone DbUploadTask
		if err := db.Db.First(&reloadedDone, done.ID).Error; err != nil {
			t.Fatal(err)
		}
		if reloadedDone.Status != UploadStatusCompleted || reloadedDone.SourceCleanupStatus != UploadSourceCleanupStatusPending {
			t.Fatalf("已完成任务被 Cancel 意外修改: status=%s cleanup=%s", reloadedDone.Status.String(), reloadedDone.SourceCleanupStatus)
		}
		if deleted, _, err := ClearExpiredUploadTasksWithDB(db.Db, 0); err != nil || deleted != 0 {
			t.Fatalf("cutoff=0 不应删除任何记录: deleted=%d err=%v", deleted, err)
		}

		// 旧 STRM 任务 #1 被取消，但最新 STRM 文件任务 #2 已 completed -> 必须保留 pending 供清理流程收尾。
		oldStrm := &StrmGenerationTask{
			UploadTaskId: done.ID,
			TaskType:     StrmGenerationTaskTypeFile,
			Status:       StrmGenerationStatusPending,
		}
		newStrm := &StrmGenerationTask{
			UploadTaskId: done.ID,
			TaskType:     StrmGenerationTaskTypeFile,
			Status:       StrmGenerationStatusCompleted,
		}
		if err := db.Db.Create(oldStrm).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Create(newStrm).Error; err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := CancelStrmGenerationTask(t.Context(), oldStrm.ID); err != nil {
			t.Fatalf("取消旧 STRM 任务失败: %v", err)
		}
		if err := db.Db.First(&reloadedDone, done.ID).Error; err != nil {
			t.Fatal(err)
		}
		if reloadedDone.SourceCleanupStatus != UploadSourceCleanupStatusPending {
			t.Fatalf("最新 STRM 任务已 completed 时取消旧任务误清了 pending: %s", reloadedDone.SourceCleanupStatus)
		}
	})
}

func TestGetUploadTaskListPrioritizesProcessingInAllView(t *testing.T) {
	setupQueueStatusTestDB(t)

	statuses := []UploadStatus{
		UploadStatusPending,                        // 0
		UploadStatusUploading,                      // 1 (进行中)
		UploadStatusCompleted,                      // 2
		UploadStatusRemoteCompletedFinalizing,      // 3 (进行中)
		UploadStatusFailed,                         // 4
		UploadStatusRemoteCompletedPendingFinalize, // 5
		UploadStatusUploading,                      // 6 (进行中)
		UploadStatusCancelled,                      // 7
		UploadStatusRemoteCompletedFinalizing,      // 8 (进行中)
		UploadStatusPending,                        // 9
	}
	createdIDs := make([]uint, 0, len(statuses))
	for _, st := range statuses {
		task := &DbUploadTask{Status: st}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建上传任务失败: %v", err)
		}
		createdIDs = append(createdIDs, task.ID)
	}

	collectIDs := func(tasks []*DbUploadTask) []uint {
		ids := make([]uint, 0, len(tasks))
		for _, task := range tasks {
			ids = append(ids, task.ID)
		}
		return ids
	}

	// 「全部」视图（status < 0）：上传中(1)与远端完成收尾中(6)合并置顶并按 id DESC，其余按 id DESC。
	allTasks, total, err := GetUploadTaskList(t.Context(), UploadStatusAll, 1, 20)
	if err != nil {
		t.Fatalf("查询全部上传队列失败: %v", err)
	}
	wantAll := []uint{
		createdIDs[8], createdIDs[6], createdIDs[3], createdIDs[1], // processing (1, 6): id DESC
		createdIDs[9], createdIDs[7], createdIDs[5], createdIDs[4], createdIDs[2], createdIDs[0], // others: id DESC
	}
	if total != int64(len(statuses)) || !slices.Equal(collectIDs(allTasks), wantAll) {
		t.Fatalf("全部视图排序 = %v (total=%d)，期望 %v", collectIDs(allTasks), total, wantAll)
	}

	// 分页在置顶排序下保持连续。
	page1, _, err := GetUploadTaskList(t.Context(), UploadStatusAll, 1, 5)
	if err != nil {
		t.Fatalf("查询全部上传队列第 1 页失败: %v", err)
	}
	page2, _, err := GetUploadTaskList(t.Context(), UploadStatusAll, 2, 5)
	if err != nil {
		t.Fatalf("查询全部上传队列第 2 页失败: %v", err)
	}
	if !slices.Equal(collectIDs(page1), wantAll[:5]) || !slices.Equal(collectIDs(page2), wantAll[5:]) {
		t.Fatalf("分页排序异常: page1=%v page2=%v，期望 %v / %v", collectIDs(page1), collectIDs(page2), wantAll[:5], wantAll[5:])
	}

	// 单状态筛选（status >= 0）仍按 id DESC。
	for _, tc := range []struct {
		status UploadStatus
		want   []uint
	}{
		{status: UploadStatusPending, want: []uint{createdIDs[9], createdIDs[0]}},
		{status: UploadStatusUploading, want: []uint{createdIDs[6], createdIDs[1]}},
		{status: UploadStatusRemoteCompletedFinalizing, want: []uint{createdIDs[8], createdIDs[3]}},
		{status: UploadStatusRemoteCompletedPendingFinalize, want: []uint{createdIDs[5]}},
	} {
		got, gotTotal, err := GetUploadTaskList(t.Context(), tc.status, 1, 20)
		if err != nil {
			t.Fatalf("单状态查询(%d)失败: %v", tc.status, err)
		}
		if gotTotal != int64(len(tc.want)) || !slices.Equal(collectIDs(got), tc.want) {
			t.Fatalf("单状态(%d)排序 = %v (total=%d)，期望 %v", tc.status, collectIDs(got), gotTotal, tc.want)
		}
	}
}

func TestGetUploadTaskListAllViewPaginationBoundaries(t *testing.T) {
	collectIDs := func(tasks []*DbUploadTask) []uint {
		ids := make([]uint, 0, len(tasks))
		for _, task := range tasks {
			ids = append(ids, task.ID)
		}
		return ids
	}

	t.Run("empty_table", func(t *testing.T) {
		setupQueueStatusTestDB(t)
		got, total, err := GetUploadTaskList(t.Context(), UploadStatusAll, 1, 10)
		if err != nil || total != 0 || got == nil || len(got) != 0 {
			t.Fatalf("空表查询异常: got=%#v total=%d err=%v", got, total, err)
		}
	})

	t.Run("no_active_tasks", func(t *testing.T) {
		setupQueueStatusTestDB(t)
		var ids []uint
		for _, st := range []UploadStatus{
			UploadStatusPending,
			UploadStatusCompleted,
			UploadStatusFailed,
			UploadStatusRemoteCompletedPendingFinalize,
		} {
			task := &DbUploadTask{Status: st}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			ids = append(ids, task.ID)
		}
		want := []uint{ids[3], ids[2], ids[1], ids[0]}
		p1, t1, err := GetUploadTaskList(t.Context(), UploadStatusAll, 1, 2)
		if err != nil || t1 != 4 || !slices.Equal(collectIDs(p1), want[:2]) {
			t.Fatalf("无活跃第 1 页 = %v (total=%d err=%v)，期望 %v", collectIDs(p1), t1, err, want[:2])
		}
		p2, t2, err := GetUploadTaskList(t.Context(), UploadStatusAll, 2, 2)
		if err != nil || t2 != 4 || !slices.Equal(collectIDs(p2), want[2:]) {
			t.Fatalf("无活跃第 2 页 = %v (total=%d err=%v)，期望 %v", collectIDs(p2), t2, err, want[2:])
		}
	})

	t.Run("active_spans_pages_mixed_and_following_pages", func(t *testing.T) {
		setupQueueStatusTestDB(t)
		// 5 条进行中（上传中 + 收尾中混合）+ 3 条非活跃，pageSize=3：
		// p1: 3 进行中；p2: 2 进行中 + 1 非活跃（混页）；p3: 2 非活跃（offset >= activeTotal）；p4: 空页。
		statuses := []UploadStatus{
			UploadStatusPending,                        // 0
			UploadStatusUploading,                      // 1
			UploadStatusRemoteCompletedFinalizing,      // 2
			UploadStatusCompleted,                      // 3
			UploadStatusUploading,                      // 4
			UploadStatusRemoteCompletedFinalizing,      // 5
			UploadStatusRemoteCompletedPendingFinalize, // 6
			UploadStatusUploading,                      // 7
		}
		var ids []uint
		for _, st := range statuses {
			task := &DbUploadTask{Status: st}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			ids = append(ids, task.ID)
		}
		wantAll := []uint{ids[7], ids[5], ids[4], ids[2], ids[1], ids[6], ids[3], ids[0]}

		var combined []uint
		for page := 1; page <= 4; page++ {
			got, total, err := GetUploadTaskList(t.Context(), UploadStatusAll, page, 3)
			if err != nil || total != int64(len(statuses)) {
				t.Fatalf("第 %d 页查询失败: total=%d err=%v", page, total, err)
			}
			gotIDs := collectIDs(got)
			start := min((page-1)*3, len(wantAll))
			end := min(start+3, len(wantAll))
			if !slices.Equal(gotIDs, wantAll[start:end]) {
				t.Fatalf("第 %d 页 = %v，期望 %v", page, gotIDs, wantAll[start:end])
			}
			combined = append(combined, gotIDs...)
		}
		if !slices.Equal(combined, wantAll) {
			t.Fatalf("分页拼合结果 = %v，期望 %v", combined, wantAll)
		}
	})

	t.Run("overflow_past_end_short_circuit_and_non_positive_params", func(t *testing.T) {
		setupQueueStatusTestDB(t)
		var ids []uint
		for _, st := range []UploadStatus{UploadStatusPending, UploadStatusUploading, UploadStatusCompleted} {
			task := &DbUploadTask{Status: st}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			ids = append(ids, task.ID)
		}

		var queryCount int
		const cbName = "test:upload_list_query_count"
		if err := db.Db.Callback().Query().After("gorm:query").Register(cbName, func(*gorm.DB) {
			queryCount++
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = db.Db.Callback().Query().Remove(cbName)
		})

		// 超大页码乘法溢出与超尾页：在全部视图与单状态视图均只执行 1 次 COUNT 并短路返回空切片。
		for _, tc := range []struct {
			name     string
			status   UploadStatus
			page     int
			pageSize int
			wantTot  int64
		}{
			{name: "all_overflow", status: UploadStatusAll, page: math.MaxInt, pageSize: 20, wantTot: 3},
			{name: "all_past_end", status: UploadStatusAll, page: 100, pageSize: 10, wantTot: 3},
			{name: "all_zero_page_size", status: UploadStatusAll, page: 1, pageSize: 0, wantTot: 3},
			{name: "all_neg_page_size", status: UploadStatusAll, page: 1, pageSize: -5, wantTot: 3},
			{name: "single_overflow", status: UploadStatusPending, page: math.MaxInt, pageSize: 20, wantTot: 1},
			{name: "single_past_end", status: UploadStatusPending, page: 2, pageSize: 10, wantTot: 1},
		} {
			queryCount = 0
			got, total, err := GetUploadTaskList(t.Context(), tc.status, tc.page, tc.pageSize)
			if err != nil || total != tc.wantTot || got == nil || len(got) != 0 {
				t.Fatalf("%s: got=%#v total=%d err=%v，期望空切片且 total=%d", tc.name, got, total, err, tc.wantTot)
			}
			if queryCount != 1 {
				t.Fatalf("%s: 执行了 %d 条查询，期望短路仅执行 1 条 COUNT", tc.name, queryCount)
			}
		}

		// 非正页码（0 / 负数 / MinInt）与超大 pageSize 归一到第 1 页且有界预分配不溢出。
		wantAll := []uint{ids[1], ids[2], ids[0]}
		for _, tc := range []struct {
			page     int
			pageSize int
		}{
			{page: 0, pageSize: 10},
			{page: -3, pageSize: 10},
			{page: math.MinInt, pageSize: 10},
			{page: 1, pageSize: math.MaxInt},
		} {
			got, total, err := GetUploadTaskList(t.Context(), UploadStatusAll, tc.page, tc.pageSize)
			if err != nil || total != 3 || !slices.Equal(collectIDs(got), wantAll) {
				t.Fatalf("page=%d pageSize=%d 结果=%v (total=%d err=%v)，期望 %v", tc.page, tc.pageSize, collectIDs(got), total, err, wantAll)
			}
		}
	})
}
