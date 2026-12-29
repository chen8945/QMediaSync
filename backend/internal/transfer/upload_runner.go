package transfer

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/clients"
	"qmediasync/internal/cloud/openlist"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/syncscope"
)

var (
	markPendingFinalizeMaxAttempts = 3
	markPendingFinalizeRetryDelay  = 100 * time.Millisecond
)

type uploadTaskExecutionResult struct {
	finalizeAttempted bool
	finalizeErr       error
	rapidWaitDeferred bool
}

// ExecuteUploadTask 执行单条持久化上传任务，覆盖待收尾恢复、多云盘上传执行与上传后 STRM 收尾。
func ExecuteUploadTask(ctx context.Context, task *models.DbUploadTask) {
	_ = executeUploadTaskWithRapidWait(ctx, task, nil)
}

func executeUploadTask(ctx context.Context, task *models.DbUploadTask) uploadTaskExecutionResult {
	return executeUploadTaskWithRapidWait(ctx, task, nil)
}

func executeUploadTaskWithRapidWait(ctx context.Context, task *models.DbUploadTask, scheduler rapidWaitScheduler) uploadTaskExecutionResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil || task == nil {
		return uploadTaskExecutionResult{}
	}
	settings := configsettings.GetThreadSettingsSnapshot()
	task.SetUploadSettings(&settings)
	if task.Status == models.UploadStatusRemoteCompletedPendingFinalize {
		err := FinalizeRemoteCompletedUploadWithClaim(ctx, task)
		if err != nil {
			helpers.AppLogger.Warnf("[上传] 远端完成任务收尾失败：task_id=%d，原因=%q，错误类型=%T", task.ID, helpers.SafeLogError(err), err)
		}
		return uploadTaskExecutionResult{finalizeAttempted: true, finalizeErr: err}
	}
	if task.Status != models.UploadStatusPending {
		return uploadTaskExecutionResult{}
	}
	claimed, err := task.ClaimPendingUpload(ctx)
	if err != nil {
		helpers.AppLogger.Warnf("[上传] 获取待上传任务失败：task_id=%d err=%v", task.ID, err)
		return uploadTaskExecutionResult{}
	}
	if !claimed {
		return uploadTaskExecutionResult{}
	}
	defer func() {
		if ctx.Err() != nil {
			task.RevertCancelledUploadTask()
		}
	}()
	if !helpers.PathExists(task.LocalFullPath) {
		task.Fail(fmt.Errorf("本地文件 %s 不存在", task.LocalFullPath))
		return uploadTaskExecutionResult{}
	}
	if err := task.ValidateDirectoryMonitorSourceFingerprint(); err != nil {
		task.CancelWithError(err)
		return uploadTaskExecutionResult{}
	}
	switch task.SourceType {
	case models.SourceType115:
		ok, deferred := upload115FileWithScheduler(ctx, task, scheduler)
		if deferred {
			return uploadTaskExecutionResult{rapidWaitDeferred: true}
		}
		if scheduler != nil {
			scheduler.clearRapidWaitCooldown(task.ID)
		}
		if !ok {
			return uploadTaskExecutionResult{}
		}
	case models.SourceTypeOpenList:
		if !UploadOpenListFile(ctx, task) {
			return uploadTaskExecutionResult{}
		}
	case models.SourceTypeLocal:
		if !UploadLocalFile(task) {
			return uploadTaskExecutionResult{}
		}
	case models.SourceTypeBaiduPan:
		if !UploadBaiduPanFile(ctx, task) {
			return uploadTaskExecutionResult{}
		}
	default:
		task.Fail(fmt.Errorf("未知的上传来源类型 %s", task.SourceType))
		return uploadTaskExecutionResult{}
	}
	if err := markRemoteCompletedPendingFinalizeWithRetry(ctx, task); err != nil {
		if errors.Is(err, models.ErrUploadTaskStateChanged) {
			helpers.AppLogger.Debugf("[上传] 任务在收尾前已被取消或状态变更，跳过标记完成：task_id=%d", task.ID)
			return uploadTaskExecutionResult{}
		}
		if ctx.Err() == nil {
			task.Fail(fmt.Errorf("持久化远端完成待收尾状态失败：%w", err))
		}
		return uploadTaskExecutionResult{}
	}
	err = FinalizeRemoteCompletedUploadWithClaim(ctx, task)
	if err != nil {
		helpers.AppLogger.Warnf("[上传] 远端完成任务收尾失败：task_id=%d，原因=%q，错误类型=%T", task.ID, helpers.SafeLogError(err), err)
	}
	return uploadTaskExecutionResult{finalizeAttempted: true, finalizeErr: err}
}

func markRemoteCompletedPendingFinalizeWithRetry(ctx context.Context, task *models.DbUploadTask) error {
	attempts := max(markPendingFinalizeMaxAttempts, 1)
	var err error
	for attempt := 1; attempt <= attempts; attempt++ {
		err = task.MarkRemoteCompletedPendingFinalize()
		if err == nil || errors.Is(err, models.ErrUploadTaskStateChanged) {
			return err
		}
		if attempt == attempts {
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		delay := markPendingFinalizeRetryDelay * time.Duration(attempt)
		if delay <= 0 {
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return err
}

func failUploadTaskIfNotCancelled(ctx context.Context, task *models.DbUploadTask, err error) {
	if task == nil || (ctx != nil && ctx.Err() != nil) {
		return
	}
	task.Fail(err)
}

// Upload115File 执行 115 网盘上传并在 STRM 来源下同步本地修改时间。
func Upload115File(ctx context.Context, task *models.DbUploadTask) bool {
	ok, _ := upload115FileWithScheduler(ctx, task, nil)
	return ok
}

func upload115FileWithScheduler(ctx context.Context, task *models.DbUploadTask, scheduler rapidWaitScheduler) (bool, bool) {
	if task == nil {
		return false, false
	}
	account := task.GetAccountContext(ctx)
	if account == nil {
		failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("账户 %d 不存在", task.AccountId))
		return false, false
	}
	client := clients.Get115Client(account)
	if client == nil {
		failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("账户 %s 115 客户端不存在", account.Name))
		return false, false
	}
	var (
		result Upload115TaskResult
		err    error
	)
	if scheduler != nil {
		if openRunner, ok := currentUpload115Runner.(Open115UploadRunner); ok {
			result, err = openRunner.uploadWithScheduler(ctx, task, client, scheduler)
		} else {
			result, err = currentUpload115Runner.Upload(ctx, task, client)
		}
	} else {
		result, err = currentUpload115Runner.Upload(ctx, task, client)
	}
	if err != nil {
		failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("调用 115 上传 API 失败：%w", err))
		return false, false
	}
	if result.RapidWaitDeferred {
		return false, true
	}
	ApplyUpload115TaskResult(task, result)
	if task.Source == models.UploadSourceStrm {
		if result.CompletedMtime > 0 {
			mtime := time.UnixMilli(result.CompletedMtime)
			if err = os.Chtimes(task.LocalFullPath, mtime, mtime); err != nil {
				failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("更新本地文件 %s 修改时间失败：%v", task.LocalFullPath, err))
				return false, false
			}
		}
	}
	return true, false
}

// UploadBaiduPanFile 执行百度网盘流式分片上传并保存远端身份与修改时间。
func UploadBaiduPanFile(ctx context.Context, task *models.DbUploadTask) bool {
	if task == nil {
		return false
	}
	account := task.GetAccountContext(ctx)
	if account == nil {
		failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("账户 %d 不存在", task.AccountId))
		return false
	}
	client := clients.GetBaiDuPanClient(account)
	if client == nil {
		failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("账户 %s 百度网盘客户端不存在", account.Name))
		return false
	}
	task.SetBaiduUploadMtime(0)
	resp, err := client.Upload(ctx, task.LocalFullPath, task.RemoteFullPath)
	if err != nil {
		failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("百度网盘上传文件 %s 失败：%s", task.FileName, helpers.SafeLogError(err, account.Token, account.RefreshToken)))
		return false
	}
	if resp == nil {
		failUploadTaskIfNotCancelled(ctx, task, errors.New("百度网盘上传返回空响应"))
		return false
	}
	if err := verifyBaiduUploadResultPath(task.RemoteFullPath, resp.Path); err != nil {
		failUploadTaskIfNotCancelled(ctx, task, err)
		return false
	}
	mtime, hasUsableMtime := ApplyBaiduUploadResponse(task, resp)
	task.UploadResult = models.UploadResultMultipartUploaded
	task.UploadedBytes = resolveUploadedBytes(task, resp.Size)
	if task.FileSize <= 0 && task.UploadedBytes > 0 {
		task.FileSize = task.UploadedBytes
	}
	if err := db.Db.Model(task).Updates(map[string]any{
		"remote_file_id": task.RemoteFileId,
		"remote_md5":     task.RemoteMd5,
		"upload_result":  task.UploadResult,
		"uploaded_bytes": task.UploadedBytes,
		"file_size":      task.FileSize,
	}).Error; err != nil {
		helpers.AppLogger.Warnf("[上传] 保存百度远端身份信息失败：%s", err.Error())
	}
	if task.Source == models.UploadSourceStrm && hasUsableMtime && mtime > 0 {
		t := time.UnixMilli(mtime)
		if err = os.Chtimes(task.LocalFullPath, t, t); err != nil {
			failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("更新本地文件 %s 修改时间失败：%v", task.LocalFullPath, err))
			return false
		}
	}
	if hasUsableMtime {
		// 不持久化：收尾重试或进程重启时按完整路径补详情，避免把旧本地 mtime 当作远端值。
		task.SetBaiduUploadMtime(mtime)
	}
	return true
}

// ApplyBaiduUploadResponse 只保存百度创建文件响应明确返回的远端身份与正数修改时间（转换为 Unix 毫秒）。
// 响应字段均为可选值；缺失或零值时间保留已有身份，但不尝试同步本地修改时间。
func ApplyBaiduUploadResponse(task *models.DbUploadTask, response *baidupan.UploadResult) (mtime int64, hasUsableMtime bool) {
	if task == nil || response == nil {
		return 0, false
	}
	if response.FsId != nil {
		task.RemoteFileId = fmt.Sprint(*response.FsId)
	}
	if response.Md5 != nil {
		task.RemoteMd5 = *response.Md5
	}
	if response.Mtime == nil || *response.Mtime <= 0 {
		return 0, false
	}
	mtimeMs, ok := helpers.SafeMultiplyInt64(*response.Mtime, 1000)
	if !ok {
		return 0, false
	}
	return mtimeMs, true
}

func verifyBaiduUploadResultPath(expectedRemotePath string, actualRemotePath *string) error {
	if actualRemotePath == nil || strings.TrimSpace(*actualRemotePath) == "" {
		return nil
	}
	expected := normalizeBaiduUploadComparePath(expectedRemotePath)
	actual := normalizeBaiduUploadComparePath(*actualRemotePath)
	if expected != "" && actual != expected {
		return fmt.Errorf("百度网盘远端目标路径发生冲突并被自动重命名为 %q（预期 %q），拒绝标记完成", actual, expected)
	}
	return nil
}

func normalizeBaiduUploadComparePath(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	slashed := strings.ReplaceAll(raw, "\\", "/")
	for strings.Contains(slashed, "//") {
		slashed = strings.ReplaceAll(slashed, "//", "/")
	}
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	if len(slashed) > 1 {
		slashed = strings.TrimRight(slashed, "/")
	}
	return slashed
}

// UploadOpenListFile 执行 OpenList 流式上传并补齐 STRM 元数据详情。
func UploadOpenListFile(ctx context.Context, task *models.DbUploadTask) bool {
	if task == nil {
		return false
	}
	account := task.GetAccountContext(ctx)
	if account == nil {
		failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("账户 %d 不存在", task.AccountId))
		return false
	}
	client := clients.GetOpenListClient(account)
	if client == nil {
		failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("账户 %s OpenList 客户端不存在", account.Name))
		return false
	}
	taskID := strings.TrimSpace(task.RemoteTaskId)
	var detail *openlist.FileDetail
	if taskID == "" {
		captureLocalFileSnapshotBeforeOpenListUpload(task)
		uploadRes, err := client.UploadContext(ctx, task.LocalFullPath, task.RemoteFullPath)
		if err != nil {
			failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("OpenList 上传文件 %s 失败：%s", task.FileName, helpers.SafeLogError(err, account.Token, account.Password, account.Username)))
			return false
		}
		if uploadRes == nil || strings.TrimSpace(uploadRes.ID) == "" {
			failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("OpenList 上传文件 %s 失败：%v", task.FileName, openlist.ErrUploadTaskIDMissing))
			return false
		}
		taskID = strings.TrimSpace(uploadRes.ID)
		succeeded, taskErr := openlist.IsUploadTaskSucceeded(uploadRes)
		if taskErr != nil {
			failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("OpenList 上传任务 %s 失败：%s", task.FileName, helpers.SafeLogError(taskErr, account.Token, account.Password, account.Username)))
			return false
		}
		task.RemoteTaskId = taskID
		if !succeeded || task.Source == models.UploadSourceStrm {
			// PUT 已在远端创建异步任务，使用独立短超时持久化 taskID 及源文件快照，避免紧随其后的取消丢失任务身份或误覆写新文件时间戳。
			if err := persistUploadRemoteTaskSnapshot(task); err != nil {
				task.RemoteTaskId = ""
				failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("保存 OpenList 上传任务 ID %s 失败：%w", taskID, err))
				return false
			}
		}
		if !succeeded {
			if _, err := client.WaitUploadTaskContext(ctx, taskID); err != nil {
				handleOpenListWaitFailure(ctx, task, account, err)
				return false
			}
		}
	} else {
		if _, err := client.WaitUploadTaskContext(ctx, taskID); err != nil {
			handleOpenListWaitFailure(ctx, task, account, err)
			return false
		}
		// 续等或继承历史任务 ID 时，OpenList 可能返回已完成旧任务的 state=2，即使目标远端文件已被删除、移动或替换。
		// 标记成功（及后续删源）前必须复核远端目标文件实际存在且大小/可用哈希一致，避免误删唯一本地副本。
		verifiedDetail, err := verifyResumedOpenListUploadRemoteFile(ctx, client, task)
		if err != nil {
			handleOpenListResumedVerifyFailure(ctx, task, account, err)
			return false
		}
		detail = verifiedDetail
	}
	var remoteSize *int64
	if detail == nil && task.Source == models.UploadSourceStrm {
		fetched, err := client.UploadFileDetailContext(ctx, task.RemoteFullPath)
		if err != nil {
			failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("OpenList 查询文件详情 %s 失败：%s", task.RemoteFullPath, helpers.SafeLogError(err, account.Token, account.Password, account.Username)))
			return false
		}
		detail = fetched
	}
	if detail != nil {
		sha1Hex, md5Hex := openlist.KnownHashes(detail.HashInfoMap)
		task.RemoteFileId = detail.ID
		task.RemoteSha1 = sha1Hex
		task.RemoteMd5 = md5Hex
		if detail.Size > 0 {
			size := detail.Size
			remoteSize = &size
		}
		if task.Source == models.UploadSourceStrm {
			t, err := time.Parse(time.RFC3339, detail.Modified)
			if err != nil {
				helpers.AppLogger.Warnf("解析时间格式失败：%v, 时间字符串：%s", err, detail.Modified)
			} else if shouldSyncLocalMtimeAfterOpenListUpload(task) {
				if err = os.Chtimes(task.LocalFullPath, t, t); err != nil {
					failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("更新本地文件 %s 修改时间失败：%v", task.LocalFullPath, err))
					return false
				}
			}
		}
	}
	task.UploadResult = models.UploadResultMultipartUploaded
	task.UploadedBytes = resolveUploadedBytes(task, remoteSize)
	if task.FileSize <= 0 && task.UploadedBytes > 0 {
		task.FileSize = task.UploadedBytes
	}
	if err := db.Db.Model(task).Updates(map[string]any{
		"remote_file_id": task.RemoteFileId,
		"remote_task_id": task.RemoteTaskId,
		"remote_sha1":    task.RemoteSha1,
		"remote_md5":     task.RemoteMd5,
		"upload_result":  task.UploadResult,
		"uploaded_bytes": task.UploadedBytes,
		"file_size":      task.FileSize,
	}).Error; err != nil {
		helpers.AppLogger.Warnf("[上传] 保存 OpenList 上传结果失败：%s", err.Error())
	}
	return true
}

func captureLocalFileSnapshotBeforeOpenListUpload(task *models.DbUploadTask) {
	if task == nil || task.LocalFullPath == "" {
		return
	}
	info, err := os.Stat(task.LocalFullPath)
	if err != nil || info.IsDir() {
		return
	}
	// STRM 元数据任务建单时未必携带纳秒指纹，在 PUT 提交前补齐快照，避免续等收尾时用旧远端时间覆盖本地新修改。
	if task.Source == models.UploadSourceStrm || task.LocalMtimeNs == 0 {
		task.FileSize = info.Size()
		task.LocalMtime = info.ModTime().UTC().UnixMilli()
		task.LocalMtimeNs = info.ModTime().UnixNano()
	}
}

func shouldSyncLocalMtimeAfterOpenListUpload(task *models.DbUploadTask) bool {
	if task == nil || task.LocalFullPath == "" {
		return false
	}
	if task.LocalMtimeNs == 0 {
		return true
	}
	info, err := os.Stat(task.LocalFullPath)
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("[上传] 检查本地文件 %s 状态失败，跳过回写远端修改时间：%v", task.LocalFullPath, err)
		}
		return false
	}
	if info.Size() != task.FileSize || info.ModTime().UnixNano() != task.LocalMtimeNs {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Infof("[上传] 本地文件 %s 在 OpenList 异步上传期间已变更，跳过回写远端修改时间以保留本地新版本", task.LocalFullPath)
		}
		return false
	}
	return true
}

func persistUploadRemoteTaskSnapshot(task *models.DbUploadTask) error {
	if task == nil || task.ID == 0 || db.Db == nil {
		return nil
	}
	saveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	fields := map[string]any{
		"remote_task_id": task.RemoteTaskId,
	}
	if task.LocalMtimeNs > 0 {
		fields["file_size"] = task.FileSize
		fields["local_mtime"] = task.LocalMtime
		fields["local_mtime_ns"] = task.LocalMtimeNs
	}
	return db.Db.WithContext(saveCtx).
		Model(&models.DbUploadTask{}).
		Where("id = ?", task.ID).
		Updates(fields).Error
}

func handleOpenListWaitFailure(ctx context.Context, task *models.DbUploadTask, account *models.Account, err error) {
	if ctx != nil && ctx.Err() != nil {
		// 暂停或停机取消时保留 remote_task_id，待恢复后直接续等而不重复 PUT。
		return
	}
	if errors.Is(err, openlist.ErrUploadTaskFailed) ||
		errors.Is(err, openlist.ErrUploadTaskNotFound) ||
		errors.Is(err, openlist.ErrUploadTaskStalled) ||
		errors.Is(err, openlist.ErrUploadTaskIDMismatch) {
		// 上游任务明确失败、不存在、长期停滞僵尸或 ID 错配时清空 remote_task_id，以便后续重试重新发起上传。
		task.RemoteTaskId = ""
	}
	failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("OpenList 等待上传任务完成 %s 失败：%s", task.FileName, helpers.SafeLogError(err, account.Token, account.Password, account.Username)))
}

var (
	errOpenListResumedRemoteFileMissing  = errors.New("远端目标文件不存在")
	errOpenListResumedRemoteFileMismatch = errors.New("远端目标文件与待上传源文件不一致")
)

func verifyResumedOpenListUploadRemoteFile(ctx context.Context, client *openlist.Client, task *models.DbUploadTask) (*openlist.FileDetail, error) {
	detail, err := client.UploadFileDetailContext(ctx, task.RemoteFullPath)
	if err != nil {
		return nil, err
	}
	if detail == nil || detail.Name == "" {
		return nil, fmt.Errorf("%w：%s", errOpenListResumedRemoteFileMissing, task.RemoteFullPath)
	}
	if detail.IsDir {
		return nil, fmt.Errorf("%w：远端目标为目录：%s", errOpenListResumedRemoteFileMismatch, task.RemoteFullPath)
	}
	expectedSize, hasExpectedSize := expectedOpenListUploadedFileSize(task)
	if hasExpectedSize && detail.Size != expectedSize {
		return nil, fmt.Errorf("%w：期望大小 %d 字节，远端实际 %d 字节", errOpenListResumedRemoteFileMismatch, expectedSize, detail.Size)
	}
	remoteSHA1, remoteMD5 := openlist.KnownHashes(detail.HashInfoMap)
	if (remoteSHA1 != "" || remoteMD5 != "") && canVerifyLocalHashForResumedOpenListUpload(task, expectedSize, hasExpectedSize) {
		localSHA1, localMD5, hashErr := computeLocalFileHashesContext(ctx, task.LocalFullPath, remoteSHA1 != "", remoteMD5 != "")
		if hashErr != nil {
			return nil, hashErr
		}
		if remoteSHA1 != "" && !strings.EqualFold(remoteSHA1, localSHA1) {
			return nil, fmt.Errorf("%w：远端 SHA1 与本地源文件不一致", errOpenListResumedRemoteFileMismatch)
		}
		if remoteMD5 != "" && !strings.EqualFold(remoteMD5, localMD5) {
			return nil, fmt.Errorf("%w：远端 MD5 与本地源文件不一致", errOpenListResumedRemoteFileMismatch)
		}
	}
	return detail, nil
}

func expectedOpenListUploadedFileSize(task *models.DbUploadTask) (int64, bool) {
	if task == nil {
		return 0, false
	}
	if task.FileSize > 0 || task.LocalMtimeNs > 0 {
		return task.FileSize, true
	}
	if task.LocalFullPath != "" {
		if info, err := os.Stat(task.LocalFullPath); err == nil && !info.IsDir() {
			return info.Size(), true
		}
	}
	return 0, false
}

func canVerifyLocalHashForResumedOpenListUpload(task *models.DbUploadTask, expectedSize int64, hasExpectedSize bool) bool {
	if task == nil || task.LocalFullPath == "" {
		return false
	}
	info, err := os.Stat(task.LocalFullPath)
	if err != nil || info.IsDir() {
		return false
	}
	if hasExpectedSize && info.Size() != expectedSize {
		return false
	}
	if task.LocalMtimeNs > 0 && info.ModTime().UnixNano() != task.LocalMtimeNs {
		return false
	}
	return true
}

func computeLocalFileHashesContext(ctx context.Context, localPath string, needSHA1 bool, needMD5 bool) (string, string, error) {
	file, err := os.Open(localPath)
	if err != nil {
		return "", "", fmt.Errorf("读取本地源文件校验哈希失败：%w", err)
	}
	defer file.Close()

	var sha1Hasher, md5Hasher hash.Hash
	writers := make([]io.Writer, 0, 2)
	if needSHA1 {
		sha1Hasher = sha1.New()
		writers = append(writers, sha1Hasher)
	}
	if needMD5 {
		md5Hasher = md5.New()
		writers = append(writers, md5Hasher)
	}
	dst := io.MultiWriter(writers...)
	buf := make([]byte, 256*1024)
	for {
		if ctx != nil && ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		n, readErr := file.Read(buf)
		if n > 0 {
			if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
				return "", "", writeErr
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return "", "", fmt.Errorf("读取本地源文件校验哈希失败：%w", readErr)
		}
	}
	var sha1Hex, md5Hex string
	if sha1Hasher != nil {
		sha1Hex = hex.EncodeToString(sha1Hasher.Sum(nil))
	}
	if md5Hasher != nil {
		md5Hex = hex.EncodeToString(md5Hasher.Sum(nil))
	}
	return sha1Hex, md5Hex, nil
}

func isOpenListRemoteObjectMissingError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errOpenListResumedRemoteFileMissing) {
		return true
	}
	apiErr, ok := errors.AsType[*openlist.APIStatusError](err)
	if !ok || apiErr == nil {
		return false
	}
	if apiErr.IsNotFound() {
		return true
	}
	if apiErr.BusinessCode == http.StatusInternalServerError || apiErr.HTTPStatus == http.StatusInternalServerError {
		msg := strings.ToLower(strings.TrimSpace(apiErr.Message))
		return msg == "not found" ||
			strings.Contains(msg, "object not found") ||
			strings.Contains(msg, "file not found") ||
			strings.Contains(msg, "path not found") ||
			strings.Contains(msg, "no such file")
	}
	return false
}

func handleOpenListResumedVerifyFailure(ctx context.Context, task *models.DbUploadTask, account *models.Account, err error) {
	if ctx != nil && ctx.Err() != nil {
		return
	}
	if isOpenListRemoteObjectMissingError(err) || errors.Is(err, errOpenListResumedRemoteFileMismatch) {
		// 历史任务对应远端文件已缺失或被替换，必须清空 remote_task_id 以便后续重试重新 PUT，严禁误判成功或删源。
		task.RemoteTaskId = ""
	}
	failUploadTaskIfNotCancelled(ctx, task, fmt.Errorf("OpenList 核实复用任务远端文件 %s 失败：%s", task.RemoteFullPath, helpers.SafeLogError(err, account.Token, account.Password, account.Username)))
}

func resolveUploadedBytes(task *models.DbUploadTask, remoteSize *int64) int64 {
	if remoteSize != nil && *remoteSize > 0 {
		return *remoteSize
	}
	if task != nil && task.FileSize > 0 {
		return task.FileSize
	}
	if task != nil && task.LocalFullPath != "" {
		if info, err := os.Stat(task.LocalFullPath); err == nil && info.Size() > 0 {
			return info.Size()
		}
	}
	return 0
}

// UploadLocalFile 执行本地文件系统复制上传。
func UploadLocalFile(task *models.DbUploadTask) bool {
	if task == nil {
		return false
	}
	if task.SyncPathId > 0 && db.Db != nil {
		syncPath := models.GetSyncPathById(task.SyncPathId)
		if syncPath == nil {
			task.Fail(fmt.Errorf("本地同步目录 %d 不存在，拒绝写入目标路径：%s", task.SyncPathId, task.RemoteFullPath))
			return false
		}
		if syncPath.RemotePath != "" {
			if err := syncscope.EnsureLocalPathWithinRoot(syncPath.RemotePath, task.RemoteFullPath); err != nil {
				task.Fail(fmt.Errorf("拒绝向同步源根目录外写入本地文件：%w", err))
				return false
			}
		}
	}
	err := helpers.CopyFile(task.LocalFullPath, task.RemoteFullPath)
	if err != nil {
		task.Fail(fmt.Errorf("本地文件 %s 复制到 %s 失败：%v", task.LocalFullPath, task.RemoteFullPath, err))
		return false
	}
	return true
}
