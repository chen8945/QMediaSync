package transfer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/openlist"
)

// ExecuteUploadTask 执行单条持久化上传任务，覆盖待收尾恢复、多云盘上传执行与上传后 STRM 收尾。
func ExecuteUploadTask(ctx context.Context, task *models.DbUploadTask) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil || task == nil {
		return
	}
	settings := models.GetThreadSettingsSnapshot()
	task.SetUploadSettings(&settings)
	if task.Status == models.UploadStatusRemoteCompletedPendingFinalize {
		if err := FinalizeRemoteCompletedUploadWithClaim(ctx, task); err != nil {
			helpers.AppLogger.Warnf("[上传] 远端完成任务收尾失败：task_id=%d，原因=%q，错误类型=%T", task.ID, helpers.SafeLogError(err), err)
		}
		return
	}
	if task.Status != models.UploadStatusPending {
		return
	}
	claimed, err := task.ClaimPendingUpload(ctx)
	if err != nil {
		helpers.AppLogger.Warnf("[上传] 获取待上传任务失败：task_id=%d err=%v", task.ID, err)
		return
	}
	if !claimed {
		return
	}
	defer func() {
		if ctx.Err() != nil {
			task.RevertCancelledUploadTask()
		}
	}()
	if !helpers.PathExists(task.LocalFullPath) {
		task.Fail(fmt.Errorf("本地文件 %s 不存在", task.LocalFullPath))
		return
	}
	if err := task.ValidateDirectoryMonitorSourceFingerprint(); err != nil {
		task.CancelWithError(err)
		return
	}
	switch task.SourceType {
	case models.SourceType115:
		if !Upload115File(ctx, task) {
			return
		}
	case models.SourceTypeOpenList:
		if !UploadOpenListFile(ctx, task) {
			return
		}
	case models.SourceTypeLocal:
		if !UploadLocalFile(task) {
			return
		}
	case models.SourceTypeBaiduPan:
		if !UploadBaiduPanFile(ctx, task) {
			return
		}
	default:
		task.Fail(fmt.Errorf("未知的上传来源类型 %s", task.SourceType))
		return
	}
	if err := task.MarkRemoteCompletedPendingFinalize(); err != nil {
		return
	}
	if err := FinalizeRemoteCompletedUploadWithClaim(ctx, task); err != nil {
		helpers.AppLogger.Warnf("[上传] 远端完成任务收尾失败：task_id=%d，原因=%q，错误类型=%T", task.ID, helpers.SafeLogError(err), err)
	}
}

// Upload115File 执行 115 网盘上传并在 STRM 来源下同步本地修改时间。
func Upload115File(ctx context.Context, task *models.DbUploadTask) bool {
	if task == nil {
		return false
	}
	account := task.GetAccountContext(ctx)
	if account == nil {
		task.Fail(fmt.Errorf("账户 %d 不存在", task.AccountId))
		return false
	}
	client := account.Get115Client()
	if client == nil {
		task.Fail(fmt.Errorf("账户 %s 115 客户端不存在", account.Name))
		return false
	}
	result, err := models.RunUpload115Runner(ctx, task, client)
	if err != nil {
		task.Fail(fmt.Errorf("调用 115 上传 API 失败：%w", err))
		return false
	}
	task.ApplyUpload115TaskResult(result)
	if task.Source == models.UploadSourceStrm {
		if result.CompletedMtime > 0 {
			mtime := time.Unix(result.CompletedMtime, 0)
			if err = os.Chtimes(task.LocalFullPath, mtime, mtime); err != nil {
				task.Fail(fmt.Errorf("更新本地文件 %s 修改时间失败：%v", task.LocalFullPath, err))
				return false
			}
		}
	}
	return true
}

// UploadBaiduPanFile 执行百度网盘流式分片上传并保存远端身份与修改时间。
func UploadBaiduPanFile(ctx context.Context, task *models.DbUploadTask) bool {
	if task == nil {
		return false
	}
	account := task.GetAccountContext(ctx)
	if account == nil {
		task.Fail(fmt.Errorf("账户 %d 不存在", task.AccountId))
		return false
	}
	client := account.GetBaiDuPanClient()
	if client == nil {
		task.Fail(fmt.Errorf("账户 %s 百度网盘客户端不存在", account.Name))
		return false
	}
	task.SetBaiduUploadMtime(0)
	resp, err := client.Upload(ctx, task.LocalFullPath, task.RemoteFullPath)
	if err != nil {
		task.Fail(fmt.Errorf("百度网盘上传文件 %s 失败：%w", task.FileName, err))
		return false
	}
	if resp == nil {
		task.Fail(errors.New("百度网盘上传返回空响应"))
		return false
	}
	mtime, hasUsableMtime := task.ApplyBaiduUploadResponse(resp)
	if err := db.Db.Model(task).Updates(map[string]any{
		"remote_file_id": task.RemoteFileId,
		"remote_md5":     task.RemoteMd5,
	}).Error; err != nil {
		helpers.AppLogger.Warnf("[上传] 保存百度远端身份信息失败：%s", err.Error())
	}
	if task.Source == models.UploadSourceStrm && hasUsableMtime && mtime > 0 {
		t := time.Unix(mtime, 0)
		if err = os.Chtimes(task.LocalFullPath, t, t); err != nil {
			task.Fail(fmt.Errorf("更新本地文件 %s 修改时间失败：%v", task.LocalFullPath, err))
			return false
		}
	}
	if hasUsableMtime {
		// 不持久化：收尾重试或进程重启时按完整路径补详情，避免把旧本地 mtime 当作远端值。
		task.SetBaiduUploadMtime(mtime)
	}
	return true
}

// UploadOpenListFile 执行 OpenList 流式上传并补齐 STRM 元数据详情。
func UploadOpenListFile(ctx context.Context, task *models.DbUploadTask) bool {
	if task == nil {
		return false
	}
	account := task.GetAccountContext(ctx)
	if account == nil {
		task.Fail(fmt.Errorf("账户 %d 不存在", task.AccountId))
		return false
	}
	client := account.GetOpenListClient()
	if client == nil {
		task.Fail(fmt.Errorf("账户 %s OpenList 客户端不存在", account.Name))
		return false
	}
	_, err := client.UploadContext(ctx, task.LocalFullPath, task.RemoteFullPath)
	if err != nil {
		task.Fail(fmt.Errorf("OpenList 上传文件 %s 失败：%w", task.FileName, err))
		return false
	}
	if task.Source == models.UploadSourceStrm {
		detail, err := client.UploadFileDetailContext(ctx, task.RemoteFullPath)
		if err != nil {
			task.Fail(fmt.Errorf("OpenList 查询文件详情 %s 失败：%w", task.RemoteFullPath, err))
			return false
		}
		sha1, md5 := openlist.KnownHashes(detail.HashInfoMap)
		task.RemoteFileId = detail.ID
		task.RemoteSha1 = sha1
		task.RemoteMd5 = md5
		t, err := time.Parse(time.RFC3339, detail.Modified)
		if err != nil {
			helpers.AppLogger.Warnf("解析时间格式失败：%v, 时间字符串：%s", err, detail.Modified)
			return true
		}
		if err = os.Chtimes(task.LocalFullPath, t, t); err != nil {
			task.Fail(fmt.Errorf("更新本地文件 %s 修改时间失败：%v", task.LocalFullPath, err))
			return false
		}
	}
	return true
}

// UploadLocalFile 执行本地文件系统复制上传。
func UploadLocalFile(task *models.DbUploadTask) bool {
	if task == nil {
		return false
	}
	err := helpers.CopyFile(task.LocalFullPath, task.RemoteFullPath)
	if err != nil {
		task.Fail(fmt.Errorf("本地文件 %s 复制到 %s 失败：%v", task.LocalFullPath, task.RemoteFullPath, err))
		return false
	}
	return true
}
