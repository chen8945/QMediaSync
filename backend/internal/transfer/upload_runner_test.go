package transfer

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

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
				_, _ = w.Write([]byte(`{"code":200,"data":{"task":{"id":"ol-task"}}}`))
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
