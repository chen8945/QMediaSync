package models

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/baidupan"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
)

func TestUploadFailureLogsKeepSafeReasonAndOriginalTaskError(t *testing.T) {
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
			if saved.Status != UploadStatusFailed || saved.Error != "上传结果："+tt.cause.Error() || task.Error != saved.Error || saved.EndTime == 0 {
				t.Fatalf("日志处理改变任务失败结果: status=%v error=%q end=%d", saved.Status, saved.Error, saved.EndTime)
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

func TestApplyBaiduUploadResponseOnlyUsesAvailableRemoteFields(t *testing.T) {
	fsID := int64(123456)
	md5 := "remote-md5"
	mtime := int32(1_700_000_000)
	task := &DbUploadTask{}
	gotMtime, hasMtime := task.applyBaiduUploadResponse(&baidupan.UploadResult{
		FsId:  &fsID,
		Md5:   &md5,
		Mtime: &mtime,
	})
	if task.RemoteFileId != "123456" || task.RemoteMd5 != "remote-md5" || !hasMtime || gotMtime != int64(mtime) {
		t.Fatalf("百度上传响应写入结果 = task=%+v mtime=%d hasMtime=%t", task, gotMtime, hasMtime)
	}

	zeroMtime := int32(0)
	zeroFsID := int64(654321)
	zeroMD5 := "zero-mtime-md5"
	task = &DbUploadTask{}
	gotMtime, hasMtime = task.applyBaiduUploadResponse(&baidupan.UploadResult{
		FsId:  &zeroFsID,
		Md5:   &zeroMD5,
		Mtime: &zeroMtime,
	})
	if task.RemoteFileId != "654321" || task.RemoteMd5 != "zero-mtime-md5" || hasMtime || gotMtime != 0 {
		t.Fatalf("零值修改时间响应 = task=%+v mtime=%d hasMtime=%t", task, gotMtime, hasMtime)
	}

	task = &DbUploadTask{RemoteFileId: "known-id", RemoteMd5: "known-md5"}
	gotMtime, hasMtime = task.applyBaiduUploadResponse(&baidupan.UploadResult{})
	if task.RemoteFileId != "known-id" || task.RemoteMd5 != "known-md5" || hasMtime || gotMtime != 0 {
		t.Fatalf("缺少可选字段时不应覆盖已有身份或伪造修改时间: task=%+v mtime=%d hasMtime=%t", task, gotMtime, hasMtime)
	}

	gotMtime, hasMtime = task.applyBaiduUploadResponse(nil)
	if hasMtime || gotMtime != 0 {
		t.Fatalf("空响应不应提供修改时间: mtime=%d hasMtime=%t", gotMtime, hasMtime)
	}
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
				ID:         uint(index + 1),
				SourceType: tt.sourceType,
				ParentId:   tt.parentID,
				Path:       "/remote/target",
				FileName:   "movie.mkv",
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
		file := &SyncFile{SyncPathId: 1, SourceType: SourceType115, ParentId: "parent-id", Path: parent, FileName: name,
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
				SourceType: SourceTypeBaiduPan,
				FileId:     "/remote/baidu/movie.mkv",
				PickCode:   "baidu-old-fs-id",
			},
			wantOldID: "baidu-old-fs-id",
		},
		{
			name: "OpenList 使用对象 ID 作为旧文件 ID",
			file: SyncFile{
				SourceType:       SourceTypeOpenList,
				FileId:           "/remote/openlist/movie.mkv",
				OpenlistObjectId: "openlist-old-object-id",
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
			file.Path = "/remote/target"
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
			ID:         id,
			SourceType: sourceType,
			AccountId:  accountID,
			SyncPathId: syncPathID,
			Path:       "/remote/target",
			FileName:   "movie.mkv",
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
	if err := ensureActiveUploadTaskUniqueIndex(db.Db); err != nil {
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
	if err := ensureActiveUploadTaskUniqueIndex(db.Db); err != nil {
		t.Fatal(err)
	}
	for _, file := range []*SyncFile{
		{ID: 1, SourceType: SourceType115, AccountId: 1, ParentId: "1", Path: "/Media", FileName: "A/B.nfo"},
		{ID: 2, SourceType: SourceType115, AccountId: 1, ParentId: "2", Path: "/Media/A", FileName: "B.nfo"},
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
	duplicate := &SyncFile{ID: 3, SourceType: SourceType115, AccountId: 1, ParentId: "1", Path: "/RenamedMedia", FileName: "A/B.nfo"}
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
	if err := ensureActiveUploadTaskUniqueIndex(db.Db); err != nil {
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

	now := time.Now().Unix()
	seed := []*DbUploadTask{
		{
			CreatedAt:      now - 8*24*3600,
			Source:         UploadSourceStrm,
			SourceType:     SourceType115,
			AccountId:      1,
			RemoteFullPath: "/remote/old-pending.mkv",
			Status:         UploadStatusPending,
		},
		{
			CreatedAt:      now - 6*24*3600,
			Source:         UploadSourceStrm,
			SourceType:     SourceType115,
			AccountId:      1,
			RemoteFullPath: "/remote/recent-pending.mkv",
			Status:         UploadStatusPending,
		},
		{
			CreatedAt:      now - 8*24*3600,
			Source:         UploadSourceStrm,
			SourceType:     SourceType115,
			AccountId:      1,
			RemoteFullPath: "/remote/old-completed.mkv",
			Status:         UploadStatusCompleted,
		},
	}
	for _, task := range seed {
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建测试上传任务失败: %v", err)
		}
	}

	if err := ClearExpireUploadTasks(); err != nil {
		t.Fatalf("清理过期上传任务失败: %v", err)
	}

	var remaining []DbUploadTask
	if err := db.Db.Order("id").Find(&remaining).Error; err != nil {
		t.Fatalf("查询剩余上传任务失败: %v", err)
	}
	if len(remaining) != 1 || remaining[0].RemoteFullPath != "/remote/recent-pending.mkv" {
		t.Fatalf("清理后剩余上传任务 = %+v，期望仅保留 7 天内的任务", remaining)
	}
}
