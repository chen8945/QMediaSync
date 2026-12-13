package models

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
)

func TestAddDownloadTaskFromSyncFileSeparatesRemoteIdentity(t *testing.T) {
	tests := []struct {
		name  string
		file  SyncFile
		check func(*testing.T, DbDownloadTask)
	}{
		{
			name: "115 使用文件 ID、PickCode 与 SHA1",
			file: SyncFile{
				BaseModel:     BaseModel{ID: 1},
				SourceType:    SourceType115,
				FileId:        "115-file-id",
				V115PickCode:  "115-pick-code",
				ContentSHA1:   "115-sha1",
				RemoteDirPath: "/remote/115",
				FileName:      "movie.mkv",
				SyncPath:      &SyncPath{},
				LocalFilePath: "/library/movie.mkv",
			},
			check: func(t *testing.T, task DbDownloadTask) {
				t.Helper()
				if task.RemoteFileId != "115-file-id" || task.RemotePickCode != "115-pick-code" || task.RemoteSha1 != "115-sha1" || task.RemoteFullPath != "/remote/115/movie.mkv" {
					t.Fatalf("115 下载任务 = %+v", task)
				}
			},
		},
		{
			name: "百度使用 fs_id 与 MD5",
			file: SyncFile{
				BaseModel:      BaseModel{ID: 2},
				SourceType:     SourceTypeBaiduPan,
				FileId:         "/remote/baidu/movie.mkv",
				RemoteObjectId: "baidu-fs-id",
				ContentMD5:     "baidu-md5",
				RemoteDirPath:  "/remote/baidu",
				FileName:       "movie.mkv",
				SyncPath:       &SyncPath{},
				LocalFilePath:  "/library/movie.mkv",
			},
			check: func(t *testing.T, task DbDownloadTask) {
				t.Helper()
				if task.RemoteFileId != "baidu-fs-id" || task.RemotePickCode != "" || task.RemoteSha1 != "" || task.RemoteMd5 != "baidu-md5" {
					t.Fatalf("百度下载任务 = %+v", task)
				}
			},
		},
		{
			name: "OpenList 将直链隐藏并使用可选对象 ID 与哈希",
			file: SyncFile{
				BaseModel:      BaseModel{ID: 3},
				SourceType:     SourceTypeOpenList,
				FileId:         "/remote/openlist/movie.mkv",
				V115PickCode:   "https://openlist.example/d/remote/openlist/movie.mkv?sign=secret",
				RemoteObjectId: "openlist-object-id",
				ContentSHA1:    "openlist-sha1",
				ContentMD5:     "openlist-md5",
				RemoteDirPath:  "/remote/openlist",
				FileName:       "movie.mkv",
				SyncPath:       &SyncPath{},
				LocalFilePath:  "/library/movie.mkv",
			},
			check: func(t *testing.T, task DbDownloadTask) {
				t.Helper()
				if task.RemoteFileId != "openlist-object-id" || task.RemotePickCode != "" || task.RemoteSha1 != "openlist-sha1" || task.RemoteMd5 != "openlist-md5" || task.RemoteDownloadUrl == "" {
					t.Fatalf("OpenList 下载任务 = %+v", task)
				}
				serialized, err := json.Marshal(task)
				if err != nil {
					t.Fatalf("序列化 OpenList 下载任务失败: %v", err)
				}
				for _, hiddenField := range []string{"remote_download_url", "media_server_item_id", "local_source_path"} {
					if strings.Contains(string(serialized), hiddenField) {
						t.Fatalf("下载任务 JSON 不应包含 %s: %s", hiddenField, serialized)
					}
				}
			},
		},
		{
			name: "本地复制只使用隐藏源路径",
			file: SyncFile{
				BaseModel:     BaseModel{ID: 4},
				SourceType:    SourceTypeLocal,
				FileId:        "/source/movie.mkv",
				RemoteDirPath: "/source",
				FileName:      "movie.mkv",
				SyncPath:      &SyncPath{},
				LocalFilePath: "/library/movie.mkv",
			},
			check: func(t *testing.T, task DbDownloadTask) {
				t.Helper()
				if task.RemoteFileId != "" || task.RemotePath != "" || task.RemoteFullPath != "" || task.RemotePickCode != "" || task.LocalSourcePath != "/source/movie.mkv" {
					t.Fatalf("本地下载任务 = %+v", task)
				}
			},
		},
		{
			name: "不支持来源不伪造 115 PickCode 或 SHA1",
			file: SyncFile{
				BaseModel:     BaseModel{ID: 5},
				SourceType:    SourceType("unknown"),
				FileId:        "unknown-file-id",
				V115PickCode:  "not-a-115-pick-code",
				ContentSHA1:   "unverified-hash",
				RemoteDirPath: "/remote/unknown",
				FileName:      "movie.mkv",
				SyncPath:      &SyncPath{},
				LocalFilePath: "/library/movie.mkv",
			},
			check: func(t *testing.T, task DbDownloadTask) {
				t.Helper()
				if task.RemoteFileId != "unknown-file-id" || task.RemotePickCode != "" || task.RemoteSha1 != "" || task.RemoteMd5 != "" {
					t.Fatalf("不支持来源下载任务不应写入 115 身份或哈希字段: %+v", task)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupQueueStatusTestDB(t)
			file := tt.file
			if err := AddDownloadTaskFromSyncFile(&file); err != nil {
				t.Fatalf("创建下载任务失败: %v", err)
			}
			var task DbDownloadTask
			if err := db.Db.Where("sync_file_id = ?", file.ID).First(&task).Error; err != nil {
				t.Fatalf("读取下载任务失败: %v", err)
			}
			tt.check(t, task)
		})
	}
}

func TestDownloadTasksWithoutStableIDDeduplicateByHiddenLocator(t *testing.T) {
	setupQueueStatusTestDB(t)
	openListFile := &SyncFile{
		BaseModel:     BaseModel{ID: 1},
		SourceType:    SourceTypeOpenList,
		FileId:        "/remote/movie.mkv",
		V115PickCode:  "https://openlist.example/d/remote/movie.mkv?sign=secret",
		RemoteDirPath: "/remote",
		FileName:      "movie.mkv",
		SyncPath:      &SyncPath{},
		LocalFilePath: "/library/movie.mkv",
	}
	if err := AddDownloadTaskFromSyncFile(openListFile); err != nil {
		t.Fatalf("创建 OpenList 下载任务失败: %v", err)
	}
	if err := AddDownloadTaskFromSyncFile(openListFile); err == nil {
		t.Fatal("相同 OpenList 下载直链应被去重")
	}

}

func TestAddDownloadTaskFromSyncFileDeduplicatesWithinRemoteScope(t *testing.T) {
	setupQueueStatusTestDB(t)

	newFile := func(id uint, sourceType SourceType, accountID, syncPathID uint, localPath string) *SyncFile {
		file := &SyncFile{
			BaseModel:     BaseModel{ID: id},
			SourceType:    sourceType,
			AccountId:     accountID,
			SyncPathId:    syncPathID,
			FileId:        "shared-file-id",
			RemoteDirPath: "/remote",
			FileName:      "movie.nfo",
			LocalFilePath: localPath,
			SyncPath:      &SyncPath{},
		}
		if sourceType == SourceTypeBaiduPan {
			file.FileId = "/remote/movie.nfo"
			file.RemoteObjectId = "shared-file-id"
		}
		return file
	}

	if err := AddDownloadTaskFromSyncFile(newFile(1, SourceType115, 1, 10, "/library-a/movie.nfo")); err != nil {
		t.Fatalf("创建基准下载任务失败: %v", err)
	}

	tests := []struct {
		name    string
		file    *SyncFile
		wantErr bool
	}{
		{
			name: "不同来源类型不冲突",
			file: newFile(2, SourceTypeBaiduPan, 1, 10, "/library-a/movie.nfo"),
		},
		{
			name: "不同账号不冲突",
			file: newFile(3, SourceType115, 2, 10, "/library-b/movie.nfo"),
		},
		{
			name: "不同同步目录不冲突",
			file: newFile(4, SourceType115, 1, 11, "/library-c/movie.nfo"),
		},
		{
			name:    "同一远端范围拒绝重复任务",
			file:    newFile(5, SourceType115, 1, 10, "/library-a/movie.nfo"),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := AddDownloadTaskFromSyncFile(tt.file)
			if (err != nil) != tt.wantErr {
				t.Fatalf("创建下载任务错误 = %v，wantErr = %t", err, tt.wantErr)
			}
		})
	}

	if err := db.Db.Model(&DbDownloadTask{}).Where("sync_file_id = ?", 1).Update("status", DownloadStatusCompleted).Error; err != nil {
		t.Fatalf("完成基准下载任务失败: %v", err)
	}
	if err := AddDownloadTaskFromSyncFile(newFile(9, SourceType115, 1, 10, "/library-a/movie.nfo")); err != nil {
		t.Fatalf("历史完成任务不应阻止重新入队: %v", err)
	}
	if err := AddDownloadTaskFromSyncFile(newFile(10, SourceType115, 1, 10, "/library-a/movie.nfo")); err == nil {
		t.Fatal("活跃下载任务不应被历史完成任务掩盖")
	}

	if err := AddDownloadTaskFromSyncFile(newFile(6, SourceType115, 1, 0, "/temporary-a/movie.nfo")); err != nil {
		t.Fatalf("创建零同步目录基准任务失败: %v", err)
	}
	if err := AddDownloadTaskFromSyncFile(newFile(7, SourceType115, 1, 0, "/temporary-b/movie.nfo")); err != nil {
		t.Fatalf("不同本地目标的零同步目录任务不应冲突: %v", err)
	}
	if err := AddDownloadTaskFromSyncFile(newFile(8, SourceType115, 1, 0, "/temporary-a/movie.nfo")); err == nil {
		t.Fatal("相同本地目标的零同步目录任务应去重")
	}
}

func TestCreateDownloadTaskWithDBRejectsActiveDuplicateAtInsert(t *testing.T) {
	setupQueueStatusTestDB(t)
	if err := createActiveDownloadTaskUniqueIndexForTest(db.Db); err != nil {
		t.Fatalf("创建活跃下载任务唯一索引失败: %v", err)
	}

	first := &DbDownloadTask{
		Source:       DownloadSourceStrm,
		SourceType:   SourceType115,
		AccountId:    1,
		SyncPathId:   10,
		RemoteFileId: "115-file-id",
		Status:       DownloadStatusPending,
	}
	if err := createDownloadTaskWithDB(db.Db, first); err != nil {
		t.Fatalf("创建基准下载任务失败: %v", err)
	}

	duplicate := &DbDownloadTask{
		Source:       DownloadSourceStrm,
		SourceType:   SourceType115,
		AccountId:    1,
		SyncPathId:   10,
		RemoteFileId: "115-file-id",
		Status:       DownloadStatusPending,
	}
	if err := createDownloadTaskWithDB(db.Db, duplicate); !errors.Is(err, ErrActiveDownloadTaskExists) {
		t.Fatalf("活跃下载目标冲突错误 = %v，期望 ErrActiveDownloadTaskExists", err)
	}

	if err := createDownloadTaskWithDB(db.Db, &DbDownloadTask{
		Source:       DownloadSourceStrm,
		SourceType:   SourceType115,
		AccountId:    1,
		SyncPathId:   10,
		RemoteFileId: "115-file-id",
		Status:       DownloadStatusCompleted,
	}); err != nil {
		t.Fatalf("已完成任务应不受活跃唯一约束影响: %v", err)
	}
}

func TestCreateDownloadTaskWithDBUsesSourceSpecificDeduplicationLocator(t *testing.T) {
	tests := []struct {
		name  string
		task  DbDownloadTask
		other DbDownloadTask
	}{
		{
			name: "OpenList 无对象 ID 使用隐藏直链",
			task: DbDownloadTask{
				Source:            DownloadSourceStrm,
				SourceType:        SourceTypeOpenList,
				AccountId:         1,
				SyncPathId:        10,
				RemoteDownloadUrl: "https://openlist.example/d/meta.nfo?sign=secret",
				Status:            DownloadStatusPending,
			},
			other: DbDownloadTask{
				Source:            DownloadSourceStrm,
				SourceType:        SourceTypeOpenList,
				AccountId:         1,
				SyncPathId:        10,
				RemoteDownloadUrl: "https://openlist.example/d/meta.nfo?sign=secret",
				Status:            DownloadStatusPending,
			},
		},
		{
			name: "本地复制使用隐藏源路径",
			task: DbDownloadTask{
				Source:          DownloadSourceLocalFile,
				SourceType:      SourceTypeLocal,
				AccountId:       1,
				SyncPathId:      10,
				LocalSourcePath: "/source/meta.nfo",
				Status:          DownloadStatusPending,
			},
			other: DbDownloadTask{
				Source:          DownloadSourceLocalFile,
				SourceType:      SourceTypeLocal,
				AccountId:       1,
				SyncPathId:      10,
				LocalSourcePath: "/source/meta.nfo",
				Status:          DownloadStatusPending,
			},
		},
		{
			name: "Emby 使用隐藏提取地址",
			task: DbDownloadTask{
				Source:            DownloadSourceEmbyMedia,
				SourceType:        SourceTypeEmbyMedia,
				RemoteDownloadUrl: "https://emby.example/extract",
				Status:            DownloadStatusPending,
			},
			other: DbDownloadTask{
				Source:            DownloadSourceEmbyMedia,
				SourceType:        SourceTypeEmbyMedia,
				RemoteDownloadUrl: "https://emby.example/extract",
				Status:            DownloadStatusPending,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupQueueStatusTestDB(t)
			if err := createActiveDownloadTaskUniqueIndexForTest(db.Db); err != nil {
				t.Fatalf("创建活跃下载任务唯一索引失败: %v", err)
			}
			if err := createDownloadTaskWithDB(db.Db, &tt.task); err != nil {
				t.Fatalf("创建基准下载任务失败: %v", err)
			}
			if err := createDownloadTaskWithDB(db.Db, &tt.other); !errors.Is(err, ErrActiveDownloadTaskExists) {
				t.Fatalf("活跃下载目标冲突错误 = %v，期望 ErrActiveDownloadTaskExists", err)
			}
		})
	}
}

func TestCreateDownloadTaskWithDBSeparatesTemporaryLocalTargets(t *testing.T) {
	setupQueueStatusTestDB(t)
	if err := createActiveDownloadTaskUniqueIndexForTest(db.Db); err != nil {
		t.Fatalf("创建活跃下载任务唯一索引失败: %v", err)
	}

	newTask := func(localFullPath string) *DbDownloadTask {
		return &DbDownloadTask{
			Source:        DownloadSourceStrm,
			SourceType:    SourceType115,
			AccountId:     1,
			RemoteFileId:  "115-file-id",
			LocalFullPath: localFullPath,
			Status:        DownloadStatusPending,
		}
	}
	if err := createDownloadTaskWithDB(db.Db, newTask("/temporary-a/meta.nfo")); err != nil {
		t.Fatalf("创建临时下载任务失败: %v", err)
	}
	if err := createDownloadTaskWithDB(db.Db, newTask("/temporary-b/meta.nfo")); err != nil {
		t.Fatalf("不同本地目标的临时下载任务不应冲突: %v", err)
	}
	if err := createDownloadTaskWithDB(db.Db, newTask("/temporary-a/meta.nfo")); !errors.Is(err, ErrActiveDownloadTaskExists) {
		t.Fatalf("相同本地目标的临时下载任务冲突错误 = %v，期望 ErrActiveDownloadTaskExists", err)
	}
}

func TestCreateDownloadTaskWithDBAllowsTasksWithoutReliableLocator(t *testing.T) {
	setupQueueStatusTestDB(t)
	if err := createActiveDownloadTaskUniqueIndexForTest(db.Db); err != nil {
		t.Fatalf("创建活跃下载任务唯一索引失败: %v", err)
	}

	for range 2 {
		task := &DbDownloadTask{
			Source:     DownloadSourceStrm,
			SourceType: SourceType115,
			AccountId:  1,
			SyncPathId: 10,
			Status:     DownloadStatusPending,
		}
		if err := createDownloadTaskWithDB(db.Db, task); err != nil {
			t.Fatalf("定位不足的历史下载任务不应被误合并: %v", err)
		}
		if task.DedupScopeHash != "" || task.DedupLocatorHash != "" {
			t.Fatalf("定位不足的下载任务不应写入去重键: %+v", task)
		}
	}
}

func TestRetryFailedDownloadTasksSkipsTaskWithActiveTarget(t *testing.T) {
	setupMediaDownloadTestDB(t)
	if err := createActiveDownloadTaskUniqueIndexForTest(db.Db); err != nil {
		t.Fatalf("创建活跃下载任务唯一索引失败: %v", err)
	}

	failed := &DbDownloadTask{
		Source:       DownloadSourceStrm,
		SourceType:   SourceType115,
		AccountId:    1,
		SyncPathId:   10,
		RemoteFileId: "115-file-id",
		Status:       DownloadStatusFailed,
		Error:        "保留失败原因",
	}
	active := &DbDownloadTask{
		Source:       DownloadSourceStrm,
		SourceType:   SourceType115,
		AccountId:    1,
		SyncPathId:   10,
		RemoteFileId: "115-file-id",
		Status:       DownloadStatusPending,
	}
	unrelated := &DbDownloadTask{
		Source:       DownloadSourceStrm,
		SourceType:   SourceType115,
		AccountId:    1,
		SyncPathId:   10,
		RemoteFileId: "other-file-id",
		Status:       DownloadStatusFailed,
		Error:        "应重试",
	}
	for _, task := range []*DbDownloadTask{failed, active, unrelated} {
		if err := createDownloadTaskWithDB(db.Db, task); err != nil {
			t.Fatalf("创建下载任务失败: %v", err)
		}
	}

	if err := RetryFailedDownloadTasks(3); err != nil {
		t.Fatalf("重试失败下载任务失败: %v", err)
	}

	var gotFailed, gotUnrelated DbDownloadTask
	if err := db.Db.First(&gotFailed, failed.ID).Error; err != nil {
		t.Fatalf("读取被跳过的失败任务失败: %v", err)
	}
	if gotFailed.Status != DownloadStatusFailed || gotFailed.RetryCount != 0 || gotFailed.Error != "保留失败原因" {
		t.Fatalf("存在同目标活跃任务时失败记录不应被重试: %+v", gotFailed)
	}
	if err := db.Db.First(&gotUnrelated, unrelated.ID).Error; err != nil {
		t.Fatalf("读取无冲突失败任务失败: %v", err)
	}
	if gotUnrelated.Status != DownloadStatusPending || gotUnrelated.RetryCount != 1 || gotUnrelated.Error != "" {
		t.Fatalf("无冲突失败任务应被重试: %+v", gotUnrelated)
	}
}

func TestClearExpireDownloadTasksDeletesTasksOlderThanSevenDays(t *testing.T) {
	setupQueueStatusTestDB(t)

	now := helpers.NowUnixMilli()
	oldPending := &DbDownloadTask{BaseModel: BaseModel{CreatedAt: now - 8*24*3600*1000}, Status: DownloadStatusPending}
	oldDownloading := &DbDownloadTask{BaseModel: BaseModel{CreatedAt: now - 8*24*3600*1000}, Status: DownloadStatusDownloading}
	recentCompleted := &DbDownloadTask{BaseModel: BaseModel{CreatedAt: now - 6*24*3600*1000}, Status: DownloadStatusCompleted}
	oldCompleted := &DbDownloadTask{BaseModel: BaseModel{CreatedAt: now - 8*24*3600*1000}, Status: DownloadStatusCompleted}
	oldFailed := &DbDownloadTask{BaseModel: BaseModel{CreatedAt: now - 8*24*3600*1000}, Status: DownloadStatusFailed}
	oldCancelled := &DbDownloadTask{BaseModel: BaseModel{CreatedAt: now - 8*24*3600*1000}, Status: DownloadStatusCancelled}
	for _, task := range []*DbDownloadTask{
		oldPending,
		oldDownloading,
		recentCompleted,
		oldCompleted,
		oldFailed,
		oldCancelled,
	} {
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建测试下载任务失败: %v", err)
		}
	}

	if err := ClearExpireDownloadTasks(); err != nil {
		t.Fatalf("清理过期下载任务失败: %v", err)
	}

	var remaining []DbDownloadTask
	if err := db.Db.Order("id").Find(&remaining).Error; err != nil {
		t.Fatalf("查询剩余下载任务失败: %v", err)
	}
	remainingIDs := make(map[uint]bool, len(remaining))
	for _, task := range remaining {
		remainingIDs[task.ID] = true
	}
	for _, kept := range []*DbDownloadTask{oldPending, oldDownloading, recentCompleted} {
		if !remainingIDs[kept.ID] {
			t.Fatalf("期望保留下载任务 ID=%d (status=%d)，实际被误删", kept.ID, kept.Status)
		}
	}
	for _, deleted := range []*DbDownloadTask{oldCompleted, oldFailed, oldCancelled} {
		if remainingIDs[deleted.ID] {
			t.Fatalf("期望清理过期终态下载任务 ID=%d (status=%d)，实际仍存在", deleted.ID, deleted.Status)
		}
	}
	if len(remaining) != 3 {
		t.Fatalf("清理后剩余下载任务 = %+v，期望保留 3 条非终态或未过期任务", remaining)
	}
}

func TestClearExpiredDownloadTasksWithDBPrefersEndedAtOverCreatedAt(t *testing.T) {
	setupQueueStatusTestDB(t)

	now := time.Unix(1_800_000_000, 0).UTC()
	cutoff := now.AddDate(0, 0, -7).UnixMilli()
	old10d := now.AddDate(0, 0, -10).UnixMilli()
	old8d := now.AddDate(0, 0, -8).UnixMilli()
	recent2d := now.AddDate(0, 0, -2).UnixMilli()

	// 创建于 10 天前但 2 天前才完成，应按 ended_at 保留。
	createdOldFinishedRecently := &DbDownloadTask{
		BaseModel: BaseModel{CreatedAt: old10d, UpdatedAt: recent2d},
		EndTime:   recent2d,
		Status:    DownloadStatusCompleted,
	}
	// 创建于 10 天前且 8 天前已结束，应删除。
	endedBeforeCutoff := &DbDownloadTask{
		BaseModel: BaseModel{CreatedAt: old10d, UpdatedAt: old8d},
		EndTime:   old8d,
		Status:    DownloadStatusFailed,
	}
	// ended_at 为 0 时回退使用 created_at，10 天前已过期应删除。
	fallbackCreatedOld := &DbDownloadTask{
		BaseModel: BaseModel{CreatedAt: old10d, UpdatedAt: old10d},
		EndTime:   0,
		Status:    DownloadStatusCancelled,
	}
	// 活跃任务绝不删除。
	oldActive := &DbDownloadTask{
		BaseModel: BaseModel{CreatedAt: old10d, UpdatedAt: old10d},
		Status:    DownloadStatusDownloading,
	}
	for _, task := range []*DbDownloadTask{createdOldFinishedRecently, endedBeforeCutoff, fallbackCreatedOld, oldActive} {
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建下载任务失败: %v", err)
		}
	}

	deleted, err := ClearExpiredDownloadTasksWithDB(db.Db, cutoff)
	if err != nil {
		t.Fatalf("ClearExpiredDownloadTasksWithDB 失败: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("删除数量 = %d，期望 2", deleted)
	}

	var remaining []DbDownloadTask
	if err := db.Db.Order("id ASC").Find(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 2 || remaining[0].ID != createdOldFinishedRecently.ID || remaining[1].ID != oldActive.ID {
		t.Fatalf("剩余下载任务 = %+v，期望仅保留最近结束与活跃任务", remaining)
	}
}

func TestDbDownloadTaskJSONUsesFileSizeWithoutLegacySize(t *testing.T) {
	task := DbDownloadTask{
		FileName: "movie.nfo",
		Size:     123456789,
		MTime:    1_700_000_000_123,
	}
	raw, err := json.Marshal(task)
	if err != nil {
		t.Fatalf("序列化 DbDownloadTask 失败: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("反序列化 DbDownloadTask JSON 失败: %v", err)
	}
	if _, hasLegacySize := decoded["size"]; hasLegacySize {
		t.Fatalf("DbDownloadTask JSON 不应包含旧字段 size: %s", string(raw))
	}
	gotSize, ok := decoded["file_size"].(float64)
	if !ok || int64(gotSize) != task.Size {
		t.Fatalf("DbDownloadTask JSON file_size = %v，期望 %d (raw=%s)", decoded["file_size"], task.Size, string(raw))
	}
}
