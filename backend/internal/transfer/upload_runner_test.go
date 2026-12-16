package transfer

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestApplyBaiduUploadResponseOnlyUsesAvailableRemoteFields(t *testing.T) {
	fsID := int64(123456)
	md5 := "remote-md5"
	mtime := int64(1_700_000_000)
	task := &models.DbUploadTask{}
	gotMtime, hasMtime := ApplyBaiduUploadResponse(task, &baidupan.UploadResult{
		FsId:  &fsID,
		Md5:   &md5,
		Mtime: &mtime,
	})
	if task.RemoteFileId != "123456" || task.RemoteMd5 != "remote-md5" || !hasMtime || gotMtime != mtime*1000 {
		t.Fatalf("百度上传响应写入结果 = task=%+v mtime=%d hasMtime=%t", task, gotMtime, hasMtime)
	}

	zeroMtime := int64(0)
	zeroFsID := int64(654321)
	zeroMD5 := "zero-mtime-md5"
	task = &models.DbUploadTask{}
	gotMtime, hasMtime = ApplyBaiduUploadResponse(task, &baidupan.UploadResult{
		FsId:  &zeroFsID,
		Md5:   &zeroMD5,
		Mtime: &zeroMtime,
	})
	if task.RemoteFileId != "654321" || task.RemoteMd5 != "zero-mtime-md5" || hasMtime || gotMtime != 0 {
		t.Fatalf("零值修改时间响应 = task=%+v mtime=%d hasMtime=%t", task, gotMtime, hasMtime)
	}

	postY2038Mtime := int64(4_500_000_000)
	task = &models.DbUploadTask{}
	gotMtime, hasMtime = ApplyBaiduUploadResponse(task, &baidupan.UploadResult{
		FsId:  &fsID,
		Md5:   &md5,
		Mtime: &postY2038Mtime,
	})
	if !hasMtime || gotMtime != postY2038Mtime*1000 {
		t.Fatalf("超过 Y2038 秒时间戳响应 = mtime=%d hasMtime=%t，期望 %d", gotMtime, hasMtime, postY2038Mtime*1000)
	}

	task = &models.DbUploadTask{RemoteFileId: "known-id", RemoteMd5: "known-md5"}
	gotMtime, hasMtime = ApplyBaiduUploadResponse(task, &baidupan.UploadResult{})
	if task.RemoteFileId != "known-id" || task.RemoteMd5 != "known-md5" || hasMtime || gotMtime != 0 {
		t.Fatalf("缺少可选字段时不应覆盖已有身份或伪造修改时间: task=%+v mtime=%d hasMtime=%t", task, gotMtime, hasMtime)
	}

	gotMtime, hasMtime = ApplyBaiduUploadResponse(task, nil)
	if hasMtime || gotMtime != 0 {
		t.Fatalf("空响应不应提供修改时间: mtime=%d hasMtime=%t", gotMtime, hasMtime)
	}
}

func TestDirectoryMonitorUploadBaiduAndOpenListFillResultAndFinalize(t *testing.T) {
	t.Run("baidupan_pure_upload_fills_result_and_cleans_source", func(t *testing.T) {
		oldHTTPClient, oldBaiduLog := http.DefaultClient, helpers.BaiduPanLog
		t.Cleanup(func() {
			http.DefaultClient, helpers.BaiduPanLog = oldHTTPClient, oldBaiduLog
		})
		setupTransferTestDB(t)
		helpers.BaiduPanLog = helpers.AppLogger

		http.DefaultClient = &http.Client{Transport: baiduUploadTransport(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("method") {
			case "precreate":
				_, _ = io.WriteString(w, `{"errno":0,"uploadid":"baidu-up-1","block_list":[0]}`)
			case "upload":
				_, _ = io.WriteString(w, `{"errno":0,"md5":"chunk-md5"}`)
			case "create":
				_, _ = io.WriteString(w, `{"errno":0,"fs_id":778899,"mtime":1700000000,"size":17}`)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		})}

		account := &models.Account{
			BaseModel:  models.BaseModel{ID: uint(2_500_000 + baiduQueueAccountID.Add(1))},
			SourceType: models.SourceTypeBaiduPan,
			Name:       "baidu-dir-monitor",
			Token:      "baidu-token",
		}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}

		watchRoot := t.TempDir()
		srcFile := filepath.Join(watchRoot, "movie.mkv")
		payload := []byte("baidu-pure-upload")
		if err := os.WriteFile(srcFile, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(srcFile)
		if err != nil {
			t.Fatal(err)
		}
		rule := &models.DirectoryUploadRule{
			AccountId:                account.ID,
			SourceType:               models.SourceTypeBaiduPan,
			Enabled:                  true,
			MonitorPath:              watchRoot,
			RemoteRootPath:           "/apps/pure",
			Recursive:                true,
			StrmEnabled:              false,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
		scopeHash := models.BuildDirectoryUploadScopeHash(rule)
		fp := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
		task := &models.DbUploadTask{
			Source:                models.UploadSourceDirectoryMonitor,
			AccountId:             account.ID,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			SourceType:            models.SourceTypeBaiduPan,
			LocalFullPath:         srcFile,
			RelativePath:          "movie.mkv",
			SourceFingerprint:     fp,
			RemoteFullPath:        "/apps/pure/movie.mkv",
			FileName:              "movie.mkv",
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
			AccountId:         account.ID,
			ScopeHash:         scopeHash,
			SourceKey:         models.BuildDirectoryUploadSourceKey(scopeHash, "movie.mkv"),
			RelativePath:      "movie.mkv",
			LocalFullPath:     srcFile,
			SourceFingerprint: fp,
			FileSize:          info.Size(),
			LocalMtimeNs:      info.ModTime().UnixNano(),
			Result:            models.DirectoryUploadProcessedResultQueued,
			UploadTaskId:      task.ID,
		}
		if err := db.Db.Create(processed).Error; err != nil {
			t.Fatal(err)
		}

		var hookCalled []uint
		var statusAtHook models.UploadStatus
		models.SetDirectoryUploadPureUploadCleanupHook(func(uploadTaskID uint) error {
			hookCalled = append(hookCalled, uploadTaskID)
			var stored models.DbUploadTask
			if err := db.Db.First(&stored, uploadTaskID).Error; err != nil {
				return err
			}
			statusAtHook = stored.Status
			return nil
		})
		t.Cleanup(func() { models.SetDirectoryUploadPureUploadCleanupHook(nil) })

		ExecuteUploadTask(t.Context(), task)

		var gotTask models.DbUploadTask
		if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if gotTask.Status != models.UploadStatusCompleted ||
			gotTask.UploadResult != models.UploadResultMultipartUploaded ||
			gotTask.UploadedBytes != info.Size() {
			t.Fatalf("百度目录监控上传终态异常: %+v", gotTask)
		}
		var gotProcessed models.DirectoryUploadProcessedFile
		if err := db.Db.First(&gotProcessed, processed.ID).Error; err != nil {
			t.Fatal(err)
		}
		if gotProcessed.Result != models.DirectoryUploadProcessedResultUploaded {
			t.Fatalf("百度账本状态 = %s，期望 uploaded", gotProcessed.Result)
		}
		if len(hookCalled) != 1 || hookCalled[0] != task.ID || statusAtHook != models.UploadStatusCompleted {
			t.Fatalf("百度纯上传完成后应在持久化 completed 后调用清理钩子：calls=%v status=%s", hookCalled, statusAtHook.String())
		}
	})

	t.Run("openlist_pure_upload_without_file_id_fills_result_and_cleans_source", func(t *testing.T) {
		oldOpenListLog := helpers.OpenListLog
		t.Cleanup(func() { helpers.OpenListLog = oldOpenListLog })
		setupTransferTestDB(t)
		helpers.OpenListLog = helpers.AppLogger

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/fs/put" {
				_, _ = io.Copy(io.Discard, r.Body)
				_, _ = w.Write([]byte(`{"code":200,"data":{"task":{"id":"ol-task","state":2,"status":"succeeded"}}}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(server.Close)

		account := &models.Account{
			BaseModel:  models.BaseModel{ID: uint(1_500_000 + openListQueueAccountID.Add(1))},
			SourceType: models.SourceTypeOpenList,
			Name:       "openlist-dir-monitor",
			BaseUrl:    server.URL,
			Token:      "ol-token",
		}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}

		watchRoot := t.TempDir()
		srcFile := filepath.Join(watchRoot, "ep01.mkv")
		payload := []byte("openlist-pure-upload-bytes")
		if err := os.WriteFile(srcFile, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(srcFile)
		if err != nil {
			t.Fatal(err)
		}
		rule := &models.DirectoryUploadRule{
			AccountId:                account.ID,
			SourceType:               models.SourceTypeOpenList,
			Enabled:                  true,
			MonitorPath:              watchRoot,
			RemoteRootPath:           "/alist/pure",
			Recursive:                true,
			StrmEnabled:              false,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
		scopeHash := models.BuildDirectoryUploadScopeHash(rule)
		fp := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
		task := &models.DbUploadTask{
			Source:                models.UploadSourceDirectoryMonitor,
			AccountId:             account.ID,
			DirectoryUploadRuleId: models.UintPtr(rule.ID),
			SourceType:            models.SourceTypeOpenList,
			LocalFullPath:         srcFile,
			RelativePath:          "ep01.mkv",
			SourceFingerprint:     fp,
			RemoteFullPath:        "/alist/pure/ep01.mkv",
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
			AccountId:         account.ID,
			ScopeHash:         scopeHash,
			SourceKey:         models.BuildDirectoryUploadSourceKey(scopeHash, "ep01.mkv"),
			RelativePath:      "ep01.mkv",
			LocalFullPath:     srcFile,
			SourceFingerprint: fp,
			FileSize:          info.Size(),
			LocalMtimeNs:      info.ModTime().UnixNano(),
			Result:            models.DirectoryUploadProcessedResultQueued,
			UploadTaskId:      task.ID,
		}
		if err := db.Db.Create(processed).Error; err != nil {
			t.Fatal(err)
		}

		var hookCalled []uint
		var statusAtHook models.UploadStatus
		models.SetDirectoryUploadPureUploadCleanupHook(func(uploadTaskID uint) error {
			hookCalled = append(hookCalled, uploadTaskID)
			var stored models.DbUploadTask
			if err := db.Db.First(&stored, uploadTaskID).Error; err != nil {
				return err
			}
			statusAtHook = stored.Status
			return nil
		})
		t.Cleanup(func() { models.SetDirectoryUploadPureUploadCleanupHook(nil) })

		ExecuteUploadTask(t.Context(), task)

		var gotTask models.DbUploadTask
		if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if gotTask.Status != models.UploadStatusCompleted ||
			gotTask.UploadResult != models.UploadResultMultipartUploaded ||
			gotTask.UploadedBytes != info.Size() {
			t.Fatalf("OpenList 目录监控上传终态异常: %+v", gotTask)
		}
		var gotProcessed models.DirectoryUploadProcessedFile
		if err := db.Db.First(&gotProcessed, processed.ID).Error; err != nil {
			t.Fatal(err)
		}
		if gotProcessed.Result != models.DirectoryUploadProcessedResultUploaded {
			t.Fatalf("OpenList 账本状态 = %s，期望 uploaded", gotProcessed.Result)
		}
		if len(hookCalled) != 1 || hookCalled[0] != task.ID || statusAtHook != models.UploadStatusCompleted {
			t.Fatalf("OpenList 纯上传完成后应在持久化 completed 后调用清理钩子：calls=%v status=%s", hookCalled, statusAtHook.String())
		}
	})
}

func TestExecuteUploadTaskMarkRemoteCompletedPendingFinalizeFailure(t *testing.T) {
	setupFixture := func(t *testing.T) *models.DbUploadTask {
		t.Helper()
		setupTransferTestDB(t)
		account := &models.Account{Name: "115-pending-finalize-err", SourceType: models.SourceType115}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		srcFile := filepath.Join(t.TempDir(), "movie.mkv")
		if err := os.WriteFile(srcFile, []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(srcFile)
		if err != nil {
			t.Fatal(err)
		}
		task := &models.DbUploadTask{
			Source:         models.UploadSourceStrm,
			AccountId:      account.ID,
			SyncPathId:     1,
			SourceType:     models.SourceType115,
			LocalFullPath:  srcFile,
			RemoteFullPath: "/remote/movie.mkv",
			FileName:       "movie.mkv",
			FileSize:       info.Size(),
			Status:         models.UploadStatusPending,
		}
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatal(err)
		}
		SetUpload115RunnerForTesting(t, staticUpload115Runner{result: Upload115TaskResult{
			UploadResult:          models.UploadResultMultipartUploaded,
			CompletedRemoteFileId: "file-pf-1",
			CompletedPickCode:     "pick-pf-1",
			CompletedSize:         info.Size(),
			UploadedBytes:         info.Size(),
		}})
		return task
	}

	t.Run("mark_failure_preserves_in_memory_status_and_end_time", func(t *testing.T) {
		task := setupFixture(t)
		task.Status = models.UploadStatusUploading
		task.EndTime = 0
		if err := db.Db.Model(&models.DbUploadTask{}).Where("id = ?", task.ID).Update("status", models.UploadStatusUploading).Error; err != nil {
			t.Fatal(err)
		}
		const cbName = "test:fail_mark_pending_finalize_direct"
		injectedErr := errors.New("simulated sqlite busy")
		if err := db.Db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement.Table != "upload_tasks" {
				return
			}
			if vals, ok := tx.Statement.Dest.(map[string]any); ok {
				if st, exists := vals["status"]; exists && st == models.UploadStatusRemoteCompletedPendingFinalize {
					tx.AddError(injectedErr)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Db.Callback().Update().Remove(cbName) })

		err := task.MarkRemoteCompletedPendingFinalize()
		if !errors.Is(err, injectedErr) {
			t.Fatalf("MarkRemoteCompletedPendingFinalize() err = %v，期望 %v", err, injectedErr)
		}
		if task.Status != models.UploadStatusUploading {
			t.Fatalf("DB 写入失败后内存 task.Status = %s，期望保持 uploading", task.Status.String())
		}
		if task.EndTime != 0 {
			t.Fatalf("DB 写入失败后内存 task.EndTime = %d，期望保持 0", task.EndTime)
		}
	})

	t.Run("transient_db_failure_retries_and_completes", func(t *testing.T) {
		task := setupFixture(t)
		oldDelay := markPendingFinalizeRetryDelay
		markPendingFinalizeRetryDelay = time.Millisecond
		t.Cleanup(func() { markPendingFinalizeRetryDelay = oldDelay })

		var attempts atomic.Int32
		const cbName = "test:fail_mark_pending_finalize_once"
		if err := db.Db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement.Table != "upload_tasks" {
				return
			}
			if vals, ok := tx.Statement.Dest.(map[string]any); ok {
				if st, exists := vals["status"]; exists && st == models.UploadStatusRemoteCompletedPendingFinalize {
					if attempts.Add(1) == 1 {
						tx.AddError(errors.New("transient sqlite busy"))
					}
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Db.Callback().Update().Remove(cbName) })

		ExecuteUploadTask(t.Context(), task)

		if attempts.Load() != 2 {
			t.Fatalf("待收尾持久化尝试次数 = %d，期望重试至第 2 次成功", attempts.Load())
		}
		var stored models.DbUploadTask
		if err := db.Db.First(&stored, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != models.UploadStatusCompleted {
			t.Fatalf("短暂失败重试后数据库状态 = %s，期望 completed", stored.Status.String())
		}
		uploadingCount, err := models.GetUploadingCount(t.Context())
		if err != nil || uploadingCount != 0 {
			t.Fatalf("uploadingCount=%d err=%v，期望 0", uploadingCount, err)
		}
	})

	t.Run("persistent_db_failure_marks_task_failed_instead_of_wedging_uploading", func(t *testing.T) {
		task := setupFixture(t)
		oldDelay := markPendingFinalizeRetryDelay
		markPendingFinalizeRetryDelay = time.Millisecond
		t.Cleanup(func() { markPendingFinalizeRetryDelay = oldDelay })

		var attempts atomic.Int32
		const cbName = "test:fail_mark_pending_finalize_always"
		if err := db.Db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement.Table != "upload_tasks" {
				return
			}
			if vals, ok := tx.Statement.Dest.(map[string]any); ok {
				if st, exists := vals["status"]; exists && st == models.UploadStatusRemoteCompletedPendingFinalize {
					attempts.Add(1)
					tx.AddError(errors.New("persistent pending finalize error"))
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Db.Callback().Update().Remove(cbName) })

		ExecuteUploadTask(t.Context(), task)

		if attempts.Load() < 2 {
			t.Fatalf("持续失败应至少重试，实际尝试=%d", attempts.Load())
		}
		var stored models.DbUploadTask
		if err := db.Db.First(&stored, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != models.UploadStatusFailed {
			t.Fatalf("持续失败后数据库状态 = %s，期望 failed（绝不可滞留 uploading）", stored.Status.String())
		}
		uploadingCount, err := models.GetUploadingCount(t.Context())
		if err != nil || uploadingCount != 0 {
			t.Fatalf("uploadingCount=%d err=%v，期望 0", uploadingCount, err)
		}
	})

	t.Run("cancelled_ctx_during_retry_reverts_to_pending", func(t *testing.T) {
		task := setupFixture(t)
		oldDelay := markPendingFinalizeRetryDelay
		markPendingFinalizeRetryDelay = 5 * time.Second
		t.Cleanup(func() { markPendingFinalizeRetryDelay = oldDelay })

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		const cbName = "test:fail_mark_pending_finalize_and_cancel"
		if err := db.Db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement.Table != "upload_tasks" {
				return
			}
			if vals, ok := tx.Statement.Dest.(map[string]any); ok {
				if st, exists := vals["status"]; exists && st == models.UploadStatusRemoteCompletedPendingFinalize {
					cancel()
					tx.AddError(errors.New("db busy during shutdown"))
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Db.Callback().Update().Remove(cbName) })

		started := time.Now()
		ExecuteUploadTask(ctx, task)
		if elapsed := time.Since(started); elapsed >= time.Second {
			t.Fatalf("取消上下文后不应等待退避休眠：%v", elapsed)
		}
		var stored models.DbUploadTask
		if err := db.Db.First(&stored, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != models.UploadStatusPending {
			t.Fatalf("关闭取消后数据库状态 = %s，期望回退为 pending", stored.Status.String())
		}
	})
}

func TestUploadLocalFileRejectsSymlinkEscapeOutsideSyncRoot(t *testing.T) {
	setupTransferTestDB(t)
	if err := db.Db.AutoMigrate(&models.SyncPath{}); err != nil {
		t.Fatal(err)
	}

	sourceRoot := t.TempDir()
	outsideDir := t.TempDir()
	targetRoot := t.TempDir()

	linkDir := filepath.Join(sourceRoot, "LinkedShow")
	if runtime.GOOS == "windows" {
		cmd := exec.Command("cmd", "/C", "mklink", "/J", linkDir, outsideDir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("当前 Windows 环境无法创建目录联接：%v (%s)", err, string(out))
		}
	} else {
		if err := os.Symlink(outsideDir, linkDir); err != nil {
			t.Fatal(err)
		}
	}

	syncPath := &models.SyncPath{
		SourceType: models.SourceTypeLocal,
		RemotePath: sourceRoot,
		LocalPath:  targetRoot,
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatal(err)
	}

	localFile := filepath.Join(targetRoot, "ep01.nfo")
	if err := os.WriteFile(localFile, []byte("new-nfo"), 0o644); err != nil {
		t.Fatal(err)
	}
	task := &models.DbUploadTask{
		Source:         models.UploadSourceStrm,
		SyncPathId:     syncPath.ID,
		SourceType:     models.SourceTypeLocal,
		LocalFullPath:  localFile,
		RemoteFullPath: filepath.Join(linkDir, "ep01.nfo"),
		FileName:       "ep01.nfo",
		Status:         models.UploadStatusUploading,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}

	if UploadLocalFile(task) {
		t.Fatal("UploadLocalFile 经目录软链写往 SyncPath.RemotePath 之外时必须失败")
	}
	if _, err := os.Stat(filepath.Join(outsideDir, "ep01.nfo")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("源根目录外不应被写入 ep01.nfo：err=%v", err)
	}
}
