package models

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/testfs"
	v115open "qmediasync/internal/v115/openapi"

	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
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
			task := &DbUploadTask{FileName: "movie.mkv", FileSize: 512, Status: UploadStatusUploading}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			session := &UploadSession{UploadTaskId: task.ID, Bucket: "bucket", Object: "object", Callback: "callback-input"}
			if err := session.Save(); err != nil {
				t.Fatal(err)
			}
			result, err := (open115UploadRunner{}).uploadMultipart(t.Context(), task, nil, session, upload115LocalFileInfo{FileSize: 512})
			saved, readErr := GetUploadSessionByUploadTaskId(task.ID)
			if readErr != nil || calls != 1 || callback["message"] != message || saved.UploadId != "upload-id" || saved.UploadedBytes != 512 {
				t.Fatalf("callback处理改变输入或上传状态: session=%+v err=%v calls=%d", saved, readErr, calls)
			}
			if success {
				if err != nil || result.CompletedRemoteFileId != "completed-file" || result.CompletedSha1 != "remote-sha1" || saved.Status != UploadSessionStatusCompleted || saved.CompletedMtime != 123 {
					t.Fatalf("成功 callback 结果被改变: result=%+v session=%+v err=%v", result, saved, err)
				}
			} else {
				if err == nil || saved.Status != UploadSessionStatusFailed || saved.CompleteCallbackError != err.Error() || !strings.Contains(err.Error(), message) {
					t.Fatalf("失败 callback 结果丢失: session=%+v err=%v", saved, err)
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
	if err := db.Db.AutoMigrate(&DbUploadTask{}, &UploadSession{}, &DirectoryUploadProcessedFile{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
}

func TestUpload115RemoteExistsRequiresTargetIdentity(t *testing.T) {
	for _, tt := range []struct {
		name, fileName, parentID, remoteName, remoteParent string
		wantExists                                         bool
	}{
		{"ordinary", "movie.nfo", "1", "movie.nfo", "1", true},
		{"literal_slash", "A/B.nfo", "1", "A/B.nfo", "1", true},
		{"literal_backslash", `A\B.nfo`, "1", `A\B.nfo`, "1", true},
		{"nested_file_at_same_path", "A/B.nfo", "1", "B.nfo", "2", false},
		{"same_name_other_parent", "movie.nfo", "1", "movie.nfo", "2", false},
		{"other_name_same_parent", "A/B.nfo", "1", "B.nfo", "1", false},
		{"missing_parent_identity", "movie.nfo", "1", "movie.nfo", "", false},
		{"root", "movie.nfo", "0", "movie.nfo", "0", true},
		{"legacy_path_only", "movie.nfo", "", "movie.nfo", "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setupUpload115ProcessedTestDB(t)
			oldLogger := helpers.V115Log
			helpers.V115Log = helpers.AppLogger
			t.Cleanup(func() { helpers.V115Log = oldLogger })
			local := filepath.Join(t.TempDir(), helpers.Local115Name(tt.fileName))
			if err := os.WriteFile(local, []byte("same metadata"), 0o600); err != nil {
				t.Fatal(err)
			}
			info, err := buildUpload115LocalFileInfo(local, tt.fileName)
			if err != nil {
				t.Fatal(err)
			}
			parentPath := "/Media"
			if tt.parentID == "0" {
				parentPath = "/"
			}
			task := &DbUploadTask{Source: UploadSourceStrm, SourceType: SourceType115, AccountId: 1,
				FileName: tt.fileName, LocalFullPath: local, RemotePathId: tt.parentID,
				RemoteFullPath: helpers.Join115RemotePath(parentPath, tt.fileName), Status: UploadStatusPending}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}
			detail := v115open.FileDetail{FileId: "existing-file", FileName: tt.remoteName,
				PickCode: "existing-pick", Sha1: info.FileSha1, FileSizeByte: info.FileSize, Utime: "123", FileCategory: v115open.TypeFile}
			if tt.remoteParent != "" {
				detail.Paths = []v115open.FileDetailPath{{FileId: "0"}}
				if tt.remoteParent != "0" {
					detail.Paths = append(detail.Paths, v115open.FileDetailPath{FileId: "1", Name: "Media"})
					if tt.remoteParent == "2" {
						detail.Paths = append(detail.Paths, v115open.FileDetailPath{FileId: "2", Name: "A"})
					}
				}
			}
			calls := 0
			client := v115open.NewClient(1, "", "test-token", "")
			client.SetTransport(upload115HTTPTransport(func(request *http.Request) (*http.Response, error) {
				calls++
				if err := request.ParseForm(); err != nil {
					return nil, err
				}
				var response any
				switch {
				case request.URL.Path == "/open/folder/get_info" && request.Method == http.MethodPost:
					if request.Form.Get("path") != strings.ReplaceAll(task.RemoteFullPath, "\\", "/") {
						return nil, fmt.Errorf("路径查询不符合 SDK 的路径表示：%q", request.Form.Get("path"))
					}
					response = map[string]any{"state": true, "code": 0, "data": detail}
				case request.URL.Path == "/open/folder/get_info" && request.Form.Get("file_id") == tt.parentID:
					response = map[string]any{"state": true, "code": 0, "data": v115open.FileDetail{FileId: tt.parentID}}
				case request.URL.Path == "/open/upload/init":
					if request.Form.Get("file_name") != tt.fileName || request.Form.Get("target") != "U_1_"+tt.parentID {
						return nil, fmt.Errorf("实际上传目标被改写：%v", request.Form)
					}
					response = map[string]any{"state": true, "code": 0, "data": map[string]any{
						"status": v115open.UploadInitStatusRapidUploaded, "file_id": "uploaded-file", "pick_code": "uploaded-pick"}}
				case request.URL.Path == "/open/folder/get_info" && request.Form.Get("file_id") == "uploaded-file":
					completed := detail
					completed.FileId, completed.FileName, completed.PickCode = "uploaded-file", tt.fileName, "uploaded-pick"
					completed.Paths = []v115open.FileDetailPath{{FileId: "0"}, {FileId: tt.parentID, Name: "Media"}}
					response = map[string]any{"state": true, "code": 0, "data": completed}
				default:
					return nil, fmt.Errorf("不应增加网盘请求：%s %s", request.Method, request.URL.Path)
				}
				body, err := json.Marshal(response)
				if err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
			}))
			result, err := (open115UploadRunner{}).Upload(t.Context(), task, client)
			if err != nil {
				t.Fatal(err)
			}
			wantResult, wantID, wantCalls := UploadResultRapidUpload, "uploaded-file", 4
			if tt.wantExists {
				wantResult, wantID, wantCalls = UploadResultRemoteExists, "existing-file", 1
			}
			if result.UploadResult != wantResult || result.CompletedRemoteFileId != wantID || result.CompletedParentId != tt.parentID || calls != wantCalls {
				t.Fatalf("上传身份或请求数错误：result=%+v calls=%d，期望 %s/%s/%d", result, calls, wantResult, wantID, wantCalls)
			}
		})
	}
}

func TestIsOSSCheckpointInvalidError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "无错误"},
		{name: "错误文本不能代替错误码", err: errors.New("NoSuchUpload")},
		{name: "空错误码", err: &oss.ServiceError{}},
		{name: "上传不存在", err: &oss.ServiceError{Code: "NoSuchUpload"}, want: true},
		{name: "上传 ID 无效", err: &oss.ServiceError{Code: "InvalidUploadId"}, want: true},
		{name: "其他错误码", err: &oss.ServiceError{Code: "AccessDenied"}},
		{name: "包装错误", err: fmt.Errorf("upload: %w", &oss.ServiceError{Code: "NoSuchUpload"}), want: true},
		{name: "组合错误", err: errors.Join(errors.New("other"), &oss.ServiceError{Code: "InvalidUploadId"}), want: true},
		{name: "首个匹配错误优先", err: errors.Join(&oss.ServiceError{Code: "AccessDenied"}, &oss.ServiceError{Code: "NoSuchUpload"})},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := isOSSCheckpointInvalidError(tt.err); got != tt.want {
				t.Fatalf("isOSSCheckpointInvalidError(%v) = %v，期望 %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestBuild115RapidUploadCompleteResultFillsRemoteMtime(t *testing.T) {
	oldResolver := get115FileDetailByCid
	get115FileDetailByCid = func(_ context.Context, _ *v115open.OpenClient, fileID string) (*v115open.FileDetail, error) {
		if fileID != "file-rapid" {
			t.Fatalf("查询文件 ID = %s，期望 file-rapid", fileID)
		}
		return &v115open.FileDetail{
			FileId:       "file-rapid",
			PickCode:     "pick-detail",
			Sha1:         "sha1-detail",
			FileSizeByte: 2048,
			Ptime:        "123456",
		}, nil
	}
	t.Cleanup(func() {
		get115FileDetailByCid = oldResolver
	})

	got, err := build115RapidUploadCompleteResult(
		context.Background(),
		nil,
		&DbUploadTask{RemotePathId: "parent-1"},
		upload115LocalFileInfo{FileSha1: "sha1-local", FileSize: 1024},
		&v115open.UploadInitResult{Status: v115open.UploadInitStatusRapidUploaded, FileId: "file-rapid", PickCode: "pick-init"},
	)
	if err != nil {
		t.Fatalf("构造秒传完成结果失败: %v", err)
	}
	if got.FileId != "file-rapid" ||
		got.PickCode != "pick-detail" ||
		got.ParentId != "parent-1" ||
		got.Sha1 != "sha1-detail" ||
		got.RemoteSha1 != "sha1-detail" ||
		got.Size != 2048 ||
		got.Mtime != 123456 {
		t.Fatalf("秒传完成结果 = %+v，期望补齐远端详情和 mtime", got)
	}
}

func TestBuild115RapidUploadCompleteResultFallsBackForDirectoryMonitor(t *testing.T) {
	oldResolver := get115FileDetailByCid
	get115FileDetailByCid = func(context.Context, *v115open.OpenClient, string) (*v115open.FileDetail, error) {
		return nil, errors.New("temporary detail error")
	}
	t.Cleanup(func() {
		get115FileDetailByCid = oldResolver
	})

	got, err := build115RapidUploadCompleteResult(
		context.Background(),
		nil,
		&DbUploadTask{Source: UploadSourceDirectoryMonitor, RemotePathId: "parent-1"},
		upload115LocalFileInfo{FileSha1: "sha1-local", FileSize: 1024},
		&v115open.UploadInitResult{Status: v115open.UploadInitStatusRapidUploaded, FileId: "file-rapid", PickCode: "pick-init"},
	)
	if err != nil {
		t.Fatalf("目录监控秒传详情查询失败时应使用 init 返回兜底: %v", err)
	}
	if got.FileId != "file-rapid" ||
		got.PickCode != "pick-init" ||
		got.ParentId != "parent-1" ||
		got.Sha1 != "sha1-local" ||
		got.RemoteSha1 != "" ||
		got.Size != 1024 ||
		got.Mtime != 0 {
		t.Fatalf("兜底秒传完成结果 = %+v", got)
	}
}

func TestApplyUpload115TaskResultOnlyPersistsRemoteSHA1(t *testing.T) {
	task := &DbUploadTask{}
	task.applyUpload115TaskResult(upload115TaskResult{
		CompletedRemoteFileId: "remote-file",
		CompletedPickCode:     "remote-pick",
		CompletedSha1:         "local-checkpoint-sha1",
	})
	if task.RemoteSha1 != "" {
		t.Fatalf("不应将内部 checkpoint SHA1 写入任务公开字段，got %q", task.RemoteSha1)
	}

	task.applyUpload115TaskResult(upload115TaskResult{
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
	if err := db.Db.AutoMigrate(&Account{}, &StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移账号和 STRM 任务表失败: %v", err)
	}
	account := &Account{SourceType: SourceType115}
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

	task := &DbUploadTask{
		Source:         UploadSourceStrm,
		SourceType:     SourceType115,
		SyncPathId:     1,
		AccountId:      account.ID,
		RemoteFileId:   "completed-file-id",
		RemotePickCode: "completed-pick-code",
		FileName:       "movie.mkv",
		UploadResult:   UploadResultMultipartUploaded,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	if err := db.Db.Create(&UploadSession{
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
	var strmTask StrmGenerationTask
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
	var gotTask DbUploadTask
	if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if task.RemoteFullPath != "" || task.RemoteSha1 != "" || gotTask.RemoteFullPath != "" || gotTask.RemoteSha1 != "" {
		t.Fatalf("STRM 恢复信息不应回写上传任务路径或 SHA1，got %+v", gotTask)
	}
}

func TestEnqueueHistoricalStrmUploadFailsWithoutCreatingInvalidPathTask(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移 STRM 任务表失败: %v", err)
	}
	oldResolver := get115FileDetailByCid
	get115FileDetailByCid = func(context.Context, *v115open.OpenClient, string) (*v115open.FileDetail, error) {
		return nil, errors.New("remote detail unavailable")
	}
	t.Cleanup(func() {
		get115FileDetailByCid = oldResolver
	})

	task := &DbUploadTask{
		Source:       UploadSourceStrm,
		SourceType:   SourceType115,
		SyncPathId:   1,
		AccountId:    1,
		RemoteFileId: "completed-file-id",
		FileName:     "movie.mkv",
		UploadResult: UploadResultMultipartUploaded,
		Account:      &Account{ID: 1, SourceType: SourceType115},
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}

	if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err == nil {
		t.Fatal("远端详情查询失败时应拒绝创建 STRM 任务")
	}
	var count int64
	if err := db.Db.Model(&StrmGenerationTask{}).Count(&count).Error; err != nil {
		t.Fatalf("统计 STRM 任务失败: %v", err)
	}
	if count != 0 {
		t.Fatalf("不应创建使用空路径或文件 ID 路径的 STRM 任务，got %d", count)
	}
}

func TestEnqueuePathBasedStrmUploadAllowsPathOnlyCompletion(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移 STRM 任务表失败: %v", err)
	}

	for _, sourceType := range []SourceType{SourceTypeBaiduPan, SourceTypeOpenList} {
		t.Run(string(sourceType), func(t *testing.T) {
			task := &DbUploadTask{
				Source:         UploadSourceStrm,
				SourceType:     sourceType,
				SyncPathId:     1,
				AccountId:      1,
				RemoteFullPath: "/remote/show/movie.mkv",
				FileName:       "movie.mkv",
				UploadResult:   UploadResultMultipartUploaded,
			}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatalf("创建路径型上传任务失败: %v", err)
			}

			if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err != nil {
				t.Fatalf("路径型完成任务创建 STRM 后处理失败: %v", err)
			}
			var strmTask StrmGenerationTask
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
	if err := db.Db.AutoMigrate(&StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移 STRM 任务表失败: %v", err)
	}

	task := &DbUploadTask{
		Source:           UploadSourceStrm,
		SourceType:       SourceTypeBaiduPan,
		SyncPathId:       1,
		AccountId:        1,
		RemoteFileId:     "baidu-new-fs-id",
		RemoteFullPath:   "/remote/show/movie.mkv",
		FileName:         "movie.mkv",
		FileSize:         2048,
		UploadResult:     UploadResultMultipartUploaded,
		baiduUploadMtime: 234567,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建百度上传任务失败: %v", err)
	}

	if err := task.EnqueueStrmGenerationAfterUpload(); err != nil {
		t.Fatalf("百度上传创建 STRM 后处理失败: %v", err)
	}
	var strmTask StrmGenerationTask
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
	for _, sourceType := range []SourceType{SourceTypeBaiduPan, SourceTypeOpenList} {
		t.Run(string(sourceType), func(t *testing.T) {
			setupUpload115ProcessedTestDB(t)
			if err := db.Db.AutoMigrate(&SyncFile{}, &StrmGenerationTask{}); err != nil {
				t.Fatalf("迁移 SyncFile 和 STRM 任务表失败: %v", err)
			}

			syncFile := &SyncFile{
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

			task := &DbUploadTask{
				Source:       UploadSourceStrm,
				SourceType:   sourceType,
				SyncFileId:   syncFile.ID,
				UploadResult: UploadResultMultipartUploaded,
			}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatalf("创建历史路径型上传任务失败: %v", err)
			}

			if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err != nil {
				t.Fatalf("历史路径型任务使用关联 SyncFile 路径创建 STRM 失败: %v", err)
			}
			var strmTask StrmGenerationTask
			if err := db.Db.Where("upload_task_id = ?", task.ID).First(&strmTask).Error; err != nil {
				t.Fatalf("历史路径型任务有关联 SyncFile 路径时仍应创建 STRM 后处理: %v", err)
			}
			if strmTask.Path != "/remote/show" || strmTask.FileName != "movie.mkv" {
				t.Fatalf("STRM 任务路径 = %+v，期望使用关联 SyncFile 路径", strmTask)
			}
		})
	}
}

func TestBuild115RapidUploadCompleteResultRequiresDetailForStrmSync(t *testing.T) {
	oldResolver := get115FileDetailByCid
	get115FileDetailByCid = func(context.Context, *v115open.OpenClient, string) (*v115open.FileDetail, error) {
		return nil, errors.New("temporary detail error")
	}
	t.Cleanup(func() {
		get115FileDetailByCid = oldResolver
	})

	_, err := build115RapidUploadCompleteResult(
		context.Background(),
		nil,
		&DbUploadTask{Source: UploadSourceStrm, RemotePathId: "parent-1"},
		upload115LocalFileInfo{FileSha1: "sha1-local", FileSize: 1024},
		&v115open.UploadInitResult{Status: v115open.UploadInitStatusRapidUploaded, FileId: "file-rapid", PickCode: "pick-init"},
	)
	if err == nil {
		t.Fatal("STRM 同步秒传详情查询失败时应返回错误，避免本地 mtime 不同步")
	}
}

func TestUpload115CompletionMarksDirectoryMonitorProcessedUploaded(t *testing.T) {
	tests := []struct {
		name   string
		result upload115TaskResult
	}{
		{
			name: "秒传完成标记 uploaded",
			result: upload115TaskResult{
				UploadResult:          UploadResultRapidUpload,
				UploadedBytes:         1024,
				CompletedRemoteFileId: "file-rapid",
				CompletedPickCode:     "pick-rapid",
			},
		},
		{
			name: "分片完成标记 uploaded",
			result: upload115TaskResult{
				UploadResult:          UploadResultMultipartUploaded,
				UploadedBytes:         2048,
				CompletedRemoteFileId: "file-multipart",
				CompletedPickCode:     "pick-multipart",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupUpload115ProcessedTestDB(t)
			if err := db.Db.AutoMigrate(&StrmGenerationTask{}); err != nil {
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
			fingerprint := BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
			task := &DbUploadTask{
				Source:            UploadSourceDirectoryMonitor,
				SourceType:        SourceType115,
				SyncPathId:        1,
				AccountId:         1,
				LocalFullPath:     localPath,
				RemoteFullPath:    "/remote/movie.mkv",
				RemotePathId:      "parent-1",
				FileName:          "movie.mkv",
				SourceFingerprint: fingerprint,
				Status:            UploadStatusPending,
				Account:           &Account{ID: 1, SourceType: SourceType115, Name: "115"},
			}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatalf("创建上传任务失败: %v", err)
			}
			record := &DirectoryUploadProcessedFile{
				SourceKey:         "source-key-uploaded",
				SourceFingerprint: task.SourceFingerprint,
				Result:            DirectoryUploadProcessedResultQueued,
				UploadTaskId:      task.ID,
				ProcessedAt:       time.Unix(100, 0).Unix(),
				LastSeenAt:        time.Unix(100, 0).Unix(),
			}
			if err := db.Db.Create(record).Error; err != nil {
				t.Fatalf("创建 processed 记录失败: %v", err)
			}
			setUpload115RunnerForTesting(t, fakeUpload115Runner{result: tt.result})

			task.Upload()

			var got DirectoryUploadProcessedFile
			if err := db.Db.Where("upload_task_id = ?", task.ID).First(&got).Error; err != nil {
				t.Fatalf("读取 processed 记录失败: %v", err)
			}
			if got.Result != DirectoryUploadProcessedResultUploaded || got.ProcessedAt <= record.ProcessedAt || got.LastSeenAt <= record.LastSeenAt {
				t.Fatalf("processed 记录 = %+v，期望 STRM 入队成功后标记 uploaded 并更新时间", got)
			}
			var strmTask StrmGenerationTask
			if err := db.Db.Where("upload_task_id = ?", task.ID).First(&strmTask).Error; err != nil {
				t.Fatalf("读取 STRM 任务失败: %v", err)
			}
			if strmTask.Status != StrmGenerationStatusPending || strmTask.FileId == "" {
				t.Fatalf("STRM 任务 = %+v，期望入队待处理", strmTask)
			}
			var gotTask DbUploadTask
			if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
				t.Fatalf("读取上传任务失败: %v", err)
			}
			if gotTask.Status != UploadStatusCompleted {
				t.Fatalf("上传任务状态 = %s，期望 completed，错误：%s", gotTask.Status.String(), gotTask.Error)
			}
		})
	}
}

func TestUpload115CompletionDoesNotAdvanceDirectoryLedgerWhenFinalizePersistFails(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&StrmGenerationTask{}); err != nil {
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
	task := &DbUploadTask{
		Source:            UploadSourceDirectoryMonitor,
		SourceType:        SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		LocalFullPath:     localPath,
		RemoteFullPath:    "/remote/movie.mkv",
		RemotePathId:      "parent-1",
		FileName:          "movie.mkv",
		SourceFingerprint: BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano()),
		Status:            UploadStatusPending,
		Account:           &Account{ID: 1, SourceType: SourceType115, Name: "115"},
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	if err := db.Db.Create(&DirectoryUploadProcessedFile{
		SourceKey:         "source-key-finalize-persist-failed",
		SourceFingerprint: task.SourceFingerprint,
		Result:            DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
		ProcessedAt:       time.Unix(100, 0).Unix(),
		LastSeenAt:        time.Unix(100, 0).Unix(),
	}).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}
	setUpload115RunnerForTesting(t, fakeUpload115Runner{result: upload115TaskResult{
		UploadResult:          UploadResultMultipartUploaded,
		UploadedBytes:         info.Size(),
		CompletedRemoteFileId: "file-finalize-failed",
		CompletedPickCode:     "pick-finalize-failed",
		CompletedParentId:     "parent-1",
		CompletedSize:         info.Size(),
	}})
	callbackName := "qms:test_fail_pending_finalize"
	if err := db.Db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Schema != nil && tx.Statement.Schema.Name == "DbUploadTask" {
			if status, ok := tx.Statement.Dest.(*DbUploadTask); ok && status.Status == UploadStatusRemoteCompletedPendingFinalize {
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

	var gotRecord DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&gotRecord).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if gotRecord.Result != DirectoryUploadProcessedResultQueued {
		t.Fatalf("processed result = %s，期望完成状态持久化失败时仍保持 queued", gotRecord.Result)
	}
	var strmCount int64
	if err := db.Db.Model(&StrmGenerationTask{}).Where("upload_task_id = ?", task.ID).Count(&strmCount).Error; err != nil {
		t.Fatalf("统计 STRM 任务失败: %v", err)
	}
	if strmCount != 0 {
		t.Fatalf("STRM 任务数量 = %d，期望完成状态未持久化时不入队", strmCount)
	}
	var gotTask DbUploadTask
	if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if gotTask.Status == UploadStatusCompleted {
		t.Fatalf("上传任务状态 = %s，期望完成状态持久化失败时不标记 completed", gotTask.Status.String())
	}
}

func TestUpload115CompletionMarksDirectoryMonitorProcessedPendingStrmBeforeEnqueue(t *testing.T) {
	tests := []struct {
		name       string
		result     UploadResult
		wantResult DirectoryUploadProcessedResult
	}{
		{name: "上传完成等待 STRM", result: UploadResultMultipartUploaded, wantResult: DirectoryUploadProcessedResultUploadedPendingStrm},
		{name: "远端已存在等待 STRM", result: UploadResultRemoteExists, wantResult: DirectoryUploadProcessedResultRemoteExistsPendingStrm},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupUpload115ProcessedTestDB(t)
			task := &DbUploadTask{
				Source:            UploadSourceDirectoryMonitor,
				SourceFingerprint: "v1:1024:100",
				Status:            UploadStatusCompleted,
				UploadResult:      tt.result,
			}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatalf("创建上传任务失败: %v", err)
			}
			record := &DirectoryUploadProcessedFile{
				SourceKey:         "source-key-" + tt.name,
				SourceFingerprint: task.SourceFingerprint,
				Result:            DirectoryUploadProcessedResultQueued,
				UploadTaskId:      task.ID,
				ProcessedAt:       time.Unix(100, 0).Unix(),
				LastSeenAt:        time.Unix(100, 0).Unix(),
			}
			if err := db.Db.Create(record).Error; err != nil {
				t.Fatalf("创建 processed 记录失败: %v", err)
			}

			if err := task.markDirectoryUploadProcessedAfterUploadComplete(); err != nil {
				t.Fatalf("标记上传完成等待 STRM 失败: %v", err)
			}

			var got DirectoryUploadProcessedFile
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
	task := &DbUploadTask{
		Source:            UploadSourceDirectoryMonitor,
		SourceType:        SourceType115,
		LocalFullPath:     "/watch/movie.mkv",
		SourceFingerprint: "v1:1024:100",
		Status:            UploadStatusUploading,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	record := &DirectoryUploadProcessedFile{
		SourceKey:         "source-key-skipped",
		SourceFingerprint: task.SourceFingerprint,
		Result:            DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
		ProcessedAt:       time.Unix(100, 0).Unix(),
		LastSeenAt:        time.Unix(100, 0).Unix(),
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	task.applyUpload115TaskResult(upload115TaskResult{
		UploadResult: UploadResultSkippedAfterRapidWait,
	})
	task.Complete()
	if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err != nil {
		t.Fatalf("skipped_after_rapid_wait 应跳过 STRM 入队: %v", err)
	}
	if err := task.markDirectoryUploadProcessedAfterStrm(); err != nil {
		t.Fatalf("skipped_after_rapid_wait 标记 processed 失败: %v", err)
	}

	var got DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&got).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if got.Result != DirectoryUploadProcessedResultQueued {
		t.Fatalf("processed result = %s，期望 skipped_after_rapid_wait 不标记为 uploaded", got.Result)
	}
}

func TestUpload115StrmEnqueueFailureDoesNotMarkDirectoryMonitorProcessedFailed(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	task := &DbUploadTask{
		Source:            UploadSourceDirectoryMonitor,
		SourceType:        SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		LocalFullPath:     "/watch/movie.mkv",
		RemoteFullPath:    "/remote/movie.mkv",
		RemotePathId:      "parent-1",
		FileName:          "movie.mkv",
		FileSize:          1024,
		SourceFingerprint: "v1:1024:100",
		Status:            UploadStatusUploading,
		UploadResult:      UploadResultRapidUpload,
		RemoteFileId:      "file-rapid",
		RemotePickCode:    "pick-rapid",
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	record := &DirectoryUploadProcessedFile{
		SourceKey:         "source-key-strm-failed",
		SourceFingerprint: task.SourceFingerprint,
		Result:            DirectoryUploadProcessedResultUploadedPendingStrm,
		UploadTaskId:      task.ID,
		ProcessedAt:       time.Unix(100, 0).Unix(),
		LastSeenAt:        time.Unix(100, 0).Unix(),
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed()
	if err == nil {
		t.Fatal("STRM 表缺失时入队应失败")
	}

	var got DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&got).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if got.Result != DirectoryUploadProcessedResultStrmEnqueueFailed {
		t.Fatalf("processed result = %s，期望 STRM 入队失败标记为 strm_enqueue_failed", got.Result)
	}
}

func TestUpload115StrmEnqueueRollsBackWhenDirectoryLedgerUpdateFails(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&StrmGenerationTask{}); err != nil {
		t.Fatal(err)
	}
	task := &DbUploadTask{
		Source:            UploadSourceDirectoryMonitor,
		SourceType:        SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		RemoteFullPath:    "/remote/movie.mkv",
		FileName:          "movie.mkv",
		SourceFingerprint: "v1:1024:100",
		Status:            UploadStatusCompleted,
		UploadResult:      UploadResultMultipartUploaded,
		RemoteFileId:      "completed-file-id",
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(&DirectoryUploadProcessedFile{
		SourceKey:         "source-key-ledger-failure",
		SourceFingerprint: task.SourceFingerprint,
		Result:            DirectoryUploadProcessedResultUploadedPendingStrm,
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
		if !ok || updates["result"] != DirectoryUploadProcessedResultUploaded {
			return
		}
		if err := tx.Session(&gorm.Session{NewDB: true}).Model(&StrmGenerationTask{}).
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
	if err := db.Db.Model(&StrmGenerationTask{}).Where("upload_task_id = ?", task.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("账本失败后 STRM 任务数 = %d，期望插入回滚", count)
	}
	var record DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&record).Error; err != nil {
		t.Fatal(err)
	}
	if record.Result != DirectoryUploadProcessedResultStrmEnqueueFailed {
		t.Fatalf("账本状态 = %s，期望 strm_enqueue_failed", record.Result)
	}

	failLedger = false
	if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err != nil {
		t.Fatalf("账本故障恢复后重试 STRM 入队失败: %v", err)
	}
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&record).Error; err != nil {
		t.Fatal(err)
	}
	if record.Result != DirectoryUploadProcessedResultUploaded {
		t.Fatalf("重试后账本状态 = %s，期望 uploaded", record.Result)
	}
	if err := db.Db.Model(&StrmGenerationTask{}).Where("upload_task_id = ?", task.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("重试后 STRM 任务数 = %d，期望 1", count)
	}
}

func TestUpload115StrmEnqueueUsesUploadTaskScopedShortRequestHash(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移 STRM 任务表失败: %v", err)
	}

	oldUploadTask := &DbUploadTask{
		Source:        UploadSourceDirectoryMonitor,
		SourceType:    SourceType115,
		SyncPathId:    1,
		AccountId:     1,
		LocalFullPath: "/watch/old/movie.mkv",
		Status:        UploadStatusCompleted,
	}
	if err := db.Db.Create(oldUploadTask).Error; err != nil {
		t.Fatalf("创建旧上传任务失败: %v", err)
	}
	task := &DbUploadTask{
		Source:            UploadSourceDirectoryMonitor,
		SourceType:        SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		LocalFullPath:     "/watch/movie.mkv",
		RemoteFullPath:    "/remote/movie.mkv",
		RemotePathId:      "parent-1",
		FileName:          "movie.mkv",
		FileSize:          1024,
		SourceFingerprint: "v1:1024:100",
		Status:            UploadStatusCompleted,
		UploadResult:      UploadResultMultipartUploaded,
		RemoteFileId:      "file-reuse",
		RemotePickCode:    "pick-reuse",
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建当前上传任务失败: %v", err)
	}
	requestHash := BuildStrmRequestHash(
		string(StrmGenerationSourceUploadCompleted),
		"1",
		fmt.Sprint(oldUploadTask.ID),
		"file-reuse",
		"pick-reuse",
	)
	reusedTask := &StrmGenerationTask{
		Source:       StrmGenerationSourceUploadCompleted,
		TaskType:     StrmGenerationTaskTypeFile,
		UploadTaskId: oldUploadTask.ID,
		SyncPathId:   1,
		AccountId:    1,
		FileId:       "file-reuse",
		PickCode:     "pick-reuse",
		Status:       StrmGenerationStatusPending,
		RequestHash:  requestHash,
	}
	if err := db.Db.Create(reusedTask).Error; err != nil {
		t.Fatalf("创建可复用 STRM 任务失败: %v", err)
	}
	record := &DirectoryUploadProcessedFile{
		SourceKey:         "source-key-strm-reuse",
		SourceFingerprint: task.SourceFingerprint,
		Result:            DirectoryUploadProcessedResultUploadedPendingStrm,
		UploadTaskId:      task.ID,
		ProcessedAt:       time.Unix(100, 0).Unix(),
		LastSeenAt:        time.Unix(100, 0).Unix(),
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	for range 2 {
		if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err != nil {
			t.Fatalf("创建 STRM 任务并标记 processed 失败: %v", err)
		}
	}

	var got DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&got).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if got.Result != DirectoryUploadProcessedResultUploaded {
		t.Fatalf("processed result = %s，期望 uploaded", got.Result)
	}
	var total int64
	if err := db.Db.Model(&StrmGenerationTask{}).Where("file_id = ? AND pick_code = ?", "file-reuse", "pick-reuse").Count(&total).Error; err != nil {
		t.Fatalf("统计 STRM 任务失败: %v", err)
	}
	if total != 2 {
		t.Fatalf("同一远端文件 STRM 任务数量 = %d，期望不同 upload_task_id 各自有任务", total)
	}
	var newTask StrmGenerationTask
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
	task := &DbUploadTask{
		Source:            UploadSourceDirectoryMonitor,
		SourceType:        SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		LocalFullPath:     localPath,
		RemoteFullPath:    "/remote/movie.mkv",
		RemotePathId:      "parent-1",
		FileName:          "movie.mkv",
		FileSize:          1024,
		SourceFingerprint: BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano()),
		Status:            UploadStatusPending,
		Account:           &Account{ID: 1, SourceType: SourceType115, Name: "115"},
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	record := &DirectoryUploadProcessedFile{
		SourceKey:         "source-key-remote-exists-strm-failed",
		SourceFingerprint: task.SourceFingerprint,
		Result:            DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
		ProcessedAt:       time.Unix(100, 0).Unix(),
		LastSeenAt:        time.Unix(100, 0).Unix(),
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}
	setUpload115RunnerForTesting(t, fakeUpload115Runner{result: upload115TaskResult{
		UploadResult:          UploadResultRemoteExists,
		UploadedBytes:         1024,
		CompletedRemoteFileId: "file-remote-exists",
		CompletedPickCode:     "pick-remote-exists",
	}})

	task.Upload()

	var got DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&got).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if got.Result != DirectoryUploadProcessedResultStrmEnqueueFailed {
		t.Fatalf("processed result = %s，期望远端已存在 STRM 入队失败标记为 strm_enqueue_failed", got.Result)
	}
	var gotTask DbUploadTask
	if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if gotTask.Status != UploadStatusRemoteCompletedPendingFinalize || gotTask.UploadResult != UploadResultRemoteExists {
		t.Fatalf("上传任务 = %+v，期望 remote_exists 保持待收尾以便队列重试", gotTask)
	}
}

func TestUpload115MissingCompletedRemoteInfoMarksDirectoryMonitorProcessedStrmEnqueueFailed(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	task := &DbUploadTask{
		Source:            UploadSourceDirectoryMonitor,
		SourceType:        SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		LocalFullPath:     "/watch/movie.mkv",
		RemoteFullPath:    "/remote/movie.mkv",
		RemotePathId:      "parent-1",
		FileName:          "movie.mkv",
		FileSize:          1024,
		SourceFingerprint: "v1:1024:100",
		Status:            UploadStatusCompleted,
		UploadResult:      UploadResultRapidUpload,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	record := &DirectoryUploadProcessedFile{
		SourceKey:         "source-key-missing-completed-remote",
		SourceFingerprint: task.SourceFingerprint,
		Result:            DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
		ProcessedAt:       time.Unix(100, 0).Unix(),
		LastSeenAt:        time.Unix(100, 0).Unix(),
	}
	if err := db.Db.Create(record).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	if err := task.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err == nil {
		t.Fatal("缺少远端完成信息时应返回错误")
	}

	var got DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&got).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if got.Result != DirectoryUploadProcessedResultStrmEnqueueFailed {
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
	task := &DbUploadTask{
		Source:            UploadSourceDirectoryMonitor,
		SourceType:        SourceType115,
		LocalFullPath:     filePath,
		SourceFingerprint: BuildDirectoryUploadSourceFingerprint(999, 1),
		Status:            UploadStatusPending,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}

	task.Upload()

	var got DbUploadTask
	if err := db.Db.First(&got, task.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if got.Status != UploadStatusCancelled || got.Error == "" {
		t.Fatalf("过期目录监控任务 = %+v，期望取消并记录错误", got)
	}
}

func TestUploadSkipsDirectoryMonitorSymlinkChangedOutsideBeforeUpload(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&DirectoryUploadRule{}); err != nil {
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
	fingerprint := BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	rule := &DirectoryUploadRule{
		SyncPathId:   UintPtr(1),
		AccountId:    1,
		MonitorPath:  monitorPath,
		RemoteRootId: "root",
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatalf("创建目录上传规则失败: %v", err)
	}
	task := &DbUploadTask{
		Source:            UploadSourceDirectoryMonitor,
		SourceType:        SourceType115,
		SyncPathId:        1,
		AccountId:         1,
		LocalFullPath:     linkPath,
		RelativePath:      "movie.mkv",
		SourceFingerprint: fingerprint,
		RemoteFullPath:    "/remote/movie.mkv",
		RemotePathId:      "parent-1",
		FileName:          "movie.mkv",
		Status:            UploadStatusPending,
		Account:           &Account{ID: 1, SourceType: SourceType115, Name: "115"},
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	if err := db.Db.Create(&DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SourceKey:         "source-key-symlink",
		LocalFullPath:     linkPath,
		RelativePath:      "movie.mkv",
		SourceFingerprint: fingerprint,
		Result:            DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
	}).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}
	runner := &recordingUpload115Runner{result: upload115TaskResult{
		UploadResult:          UploadResultMultipartUploaded,
		CompletedRemoteFileId: "file-symlink",
		CompletedPickCode:     "pick-symlink",
	}}
	setUpload115RunnerForTesting(t, runner)
	if err := os.Remove(linkPath); err != nil {
		t.Fatalf("删除原 symlink 失败: %v", err)
	}
	testfs.Symlink(t, outsideTarget, linkPath)

	task.Upload()

	if runner.called {
		t.Fatal("symlink 目标切换到监控目录外时不应执行远端上传")
	}
	var got DbUploadTask
	if err := db.Db.First(&got, task.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if got.Status != UploadStatusCancelled || !strings.Contains(got.Error, "真实路径") {
		t.Fatalf("越界 symlink 上传任务 = %+v，期望取消并记录真实路径错误", got)
	}
}

type recordingUpload115Runner struct {
	result upload115TaskResult
	err    error
	called bool
}

func (runner *recordingUpload115Runner) Upload(_ context.Context, _ *DbUploadTask, _ *v115open.OpenClient) (upload115TaskResult, error) {
	runner.called = true
	return runner.result, runner.err
}

func TestUpload115PureUploadDeletesSourceWithoutStrmTask(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&Account{}, &DirectoryUploadRule{}, &StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	account := &Account{Name: "115-pure", SourceType: SourceType115}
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

	rule := &DirectoryUploadRule{
		AccountId:                account.ID,
		SourceType:               SourceType115,
		Enabled:                  true,
		MonitorPath:              watchRoot,
		RemoteRootPath:           "/remote/pure",
		RemoteRootId:             "cid-pure",
		Recursive:                true,
		StrmEnabled:              false,
		DeleteSourceAfterSuccess: true,
		RefreshMediaServers:      false,
	}
	if err := CreateDirectoryUploadRule(rule); err != nil {
		t.Fatalf("创建纯上传规则失败: %v", err)
	}

	rel := "Show/Season 01/ep01.mkv"
	scopeHash := BuildDirectoryUploadScopeHash(rule)
	fingerprint := BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	task := &DbUploadTask{
		Source:                UploadSourceDirectoryMonitor,
		AccountId:             account.ID,
		SyncPathId:            0,
		DirectoryUploadRuleId: UintPtr(rule.ID),
		SourceType:            SourceType115,
		LocalFullPath:         sourceFile,
		RelativePath:          rel,
		SourceFingerprint:     fingerprint,
		RemoteFullPath:        "/remote/pure/" + rel,
		RemotePathId:          "cid-s01",
		FileName:              "ep01.mkv",
		FileSize:              info.Size(),
		LocalMtime:            info.ModTime().Unix(),
		LocalMtimeNs:          info.ModTime().UnixNano(),
		Status:                UploadStatusPending,
		SourceCleanupStatus:   UploadSourceCleanupStatusPending,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	processed := &DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        0,
		AccountId:         account.ID,
		ScopeHash:         scopeHash,
		SourceKey:         BuildDirectoryUploadSourceKey(scopeHash, rel),
		RelativePath:      rel,
		LocalFullPath:     sourceFile,
		SourceFingerprint: fingerprint,
		FileSize:          info.Size(),
		LocalMtimeNs:      info.ModTime().UnixNano(),
		Result:            DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
	}
	if err := db.Db.Create(processed).Error; err != nil {
		t.Fatal(err)
	}

	runner := &recordingUpload115Runner{result: upload115TaskResult{
		UploadResult:          UploadResultMultipartUploaded,
		CompletedRemoteFileId: "file-pure-1",
		CompletedPickCode:     "pick-pure-1",
		CompletedSha1:         "sha1-pure-1",
		CompletedSize:         info.Size(),
		CompletedMtime:        info.ModTime().Unix(),
		UploadedBytes:         info.Size(),
	}}
	setUpload115RunnerForTesting(t, runner)

	task.Upload()

	if !runner.called {
		t.Fatal("预期执行远端上传 runner")
	}
	// 1. 纯上传模式：0 StrmGenerationTask 入队。
	var strmCount int64
	if err := db.Db.Model(&StrmGenerationTask{}).Count(&strmCount).Error; err != nil {
		t.Fatal(err)
	}
	if strmCount != 0 {
		t.Fatalf("纯上传模式不应入队 StrmGenerationTask，实际数量=%d", strmCount)
	}

	// 2. processed 记录直接置为终态 uploaded（非 uploaded_pending_strm）。
	var gotProcessed DirectoryUploadProcessedFile
	if err := db.Db.First(&gotProcessed, processed.ID).Error; err != nil {
		t.Fatal(err)
	}
	if gotProcessed.Result != DirectoryUploadProcessedResultUploaded {
		t.Fatalf("纯上传完成后 processed.result=%s，期望 %s", gotProcessed.Result, DirectoryUploadProcessedResultUploaded)
	}

	// 3. 本地源文件与空父目录已删除，监控根目录完好保留，且 task.complete() 后 cleanup_status 保持 completed。
	if _, err := os.Stat(sourceFile); !os.IsNotExist(err) {
		t.Fatalf("纯上传完成后源文件应已删除，stat err=%v", err)
	}
	if _, err := os.Stat(nestedDir); !os.IsNotExist(err) {
		t.Fatalf("空父目录应已清理，stat err=%v", err)
	}
	if _, err := os.Stat(watchRoot); err != nil {
		t.Fatalf("监控根目录必须保留，stat err=%v", err)
	}
	var gotTask DbUploadTask
	if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if gotTask.Status != UploadStatusCompleted || gotTask.SourceCleanupStatus != UploadSourceCleanupStatusCompleted {
		t.Fatalf("上传任务状态异常：status=%s cleanup=%s err=%q", gotTask.Status.String(), gotTask.SourceCleanupStatus, gotTask.SourceCleanupError)
	}
}

func TestUpload115UnboundStrmEnqueuesTaskWithZeroSyncPathID(t *testing.T) {
	setupUpload115ProcessedTestDB(t)
	if err := db.Db.AutoMigrate(&Account{}, &DirectoryUploadRule{}, &StrmGenerationTask{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	account := &Account{Name: "115-unbound", SourceType: SourceType115}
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

	rule := &DirectoryUploadRule{
		AccountId:           account.ID,
		SourceType:          SourceType115,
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
	if err := CreateDirectoryUploadRule(rule); err != nil {
		t.Fatalf("创建未绑定 STRM 规则失败: %v", err)
	}

	scopeHash := BuildDirectoryUploadScopeHash(rule)
	fingerprint := BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	task := &DbUploadTask{
		Source:                UploadSourceDirectoryMonitor,
		AccountId:             account.ID,
		SyncPathId:            0,
		DirectoryUploadRuleId: UintPtr(rule.ID),
		SourceType:            SourceType115,
		LocalFullPath:         sourceFile,
		RelativePath:          "movie.mkv",
		SourceFingerprint:     fingerprint,
		RemoteFullPath:        "/remote/unbound/movie.mkv",
		RemotePathId:          "cid-unbound",
		FileName:              "movie.mkv",
		FileSize:              info.Size(),
		LocalMtime:            info.ModTime().Unix(),
		LocalMtimeNs:          info.ModTime().UnixNano(),
		Status:                UploadStatusPending,
		SourceCleanupStatus:   UploadSourceCleanupStatusNone,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	processed := &DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        0,
		AccountId:         account.ID,
		ScopeHash:         scopeHash,
		SourceKey:         BuildDirectoryUploadSourceKey(scopeHash, "movie.mkv"),
		RelativePath:      "movie.mkv",
		LocalFullPath:     sourceFile,
		SourceFingerprint: fingerprint,
		FileSize:          info.Size(),
		LocalMtimeNs:      info.ModTime().UnixNano(),
		Result:            DirectoryUploadProcessedResultQueued,
		UploadTaskId:      task.ID,
	}
	if err := db.Db.Create(processed).Error; err != nil {
		t.Fatal(err)
	}

	runner := &recordingUpload115Runner{result: upload115TaskResult{
		UploadResult:          UploadResultMultipartUploaded,
		CompletedRemoteFileId: "file-ub-1",
		CompletedPickCode:     "pick-ub-1",
		CompletedSha1:         "sha1-ub-1",
		CompletedSize:         info.Size(),
		CompletedMtime:        info.ModTime().Unix(),
		UploadedBytes:         info.Size(),
	}}
	setUpload115RunnerForTesting(t, runner)

	var notified bool
	SetStrmGenerationEnqueueHook(func() { notified = true })
	t.Cleanup(func() { SetStrmGenerationEnqueueHook(nil) })

	task.Upload()

	var strmTasks []StrmGenerationTask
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
	var gotProcessed DirectoryUploadProcessedFile
	if err := db.Db.First(&gotProcessed, processed.ID).Error; err != nil {
		t.Fatal(err)
	}
	if gotProcessed.Result != DirectoryUploadProcessedResultUploaded {
		t.Fatalf("STRM 入队后 processed.result=%s，期望 %s", gotProcessed.Result, DirectoryUploadProcessedResultUploaded)
	}
}

func TestRemoveEmptyParentDirsWithinRootHandlesCaseInsensitiveRoot(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "Show", "Season01")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}

	rootForCheck := root
	if runtime.GOOS == "windows" {
		if strings.ToLower(root) == root {
			rootForCheck = strings.ToUpper(root)
		} else {
			rootForCheck = strings.ToLower(root)
		}
	}

	if err := removeEmptyParentDirsWithinRoot(nested, rootForCheck); err != nil {
		t.Fatalf("removeEmptyParentDirsWithinRoot 失败: %v", err)
	}
	if _, err := os.Stat(nested); !os.IsNotExist(err) {
		t.Fatalf("空子目录应已删除，stat err=%v", err)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("根目录必须保留，stat err=%v", err)
	}
	if err := removeEmptyParentDirsWithinRoot(root, rootForCheck); err != nil {
		t.Fatalf("从根目录调用 removeEmptyParentDirsWithinRoot 应直接返回 nil，实际: %v", err)
	}
}
