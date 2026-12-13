package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"qmediasync/internal/cloud/clients"
	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/mediautil"
	"qmediasync/internal/models"
)

func failDownloadTaskIfNotCancelled(ctx context.Context, task *models.DbDownloadTask, err error) {
	if task == nil || (ctx != nil && ctx.Err() != nil) {
		return
	}
	task.Fail(err)
}

// ExecuteDownloadTask 执行单条下载任务；仅在关闭取消时中止在途网络并将任务安全还原为待下载。
func ExecuteDownloadTask(ctx context.Context, task *models.DbDownloadTask) {
	if task == nil {
		return
	}
	defer func() {
		if ctx.Err() != nil {
			task.RevertCancelledDownloadTask()
		}
	}()
	if ctx.Err() != nil {
		return
	}
	if task.IsMediaLibraryDownload() {
		task.DownloadMediaLibraryInfoContext(ctx)
		return
	}
	if FinishPublishedMetadata(task) {
		return
	}
	if task.ReplaceBaseline == "" && helpers.PathExists(task.LocalFullPath) {
		task.Complete()
		helpers.AppLogger.Debugf("文件已存在，无需下载：%s", task.LocalFullPath)
		return
	}
	switch task.Source {
	case models.DownloadSourceStrm:
		account := task.GetAccountContext(ctx)
		if account == nil {
			failDownloadTaskIfNotCancelled(ctx, task, fmt.Errorf("账户不存在，无法下载文件 %s", task.LocalFullPath))
			return
		}
		switch account.SourceType {
		case models.SourceType115:
			Download115File(ctx, task)
		case models.SourceTypeOpenList:
			DownloadOpenListFile(ctx, task)
		case models.SourceTypeBaiduPan:
			DownloadBaiduPanFile(ctx, task)
		default:
			failDownloadTaskIfNotCancelled(ctx, task, fmt.Errorf("不支持的下载来源类型：%s", account.SourceType))
		}
	case models.DownloadSourceLocalFile:
		DownloadLocalFile(task)
	default:
		failDownloadTaskIfNotCancelled(ctx, task, fmt.Errorf("不支持的下载任务来源：%s", task.Source))
	}
}

// DownloadLocalFile 执行本地元数据文件安全复制与发布校验。
func DownloadLocalFile(task *models.DbDownloadTask) {
	if task == nil {
		return
	}
	err := mediautil.CopyMetadataFile(task.LocalSourcePath, task.LocalFullPath, task.ReplaceBaseline, task.Size, task.MTime, task.SavePublishedMetadataHash)
	if err != nil {
		helpers.AppLogger.Warnf("[下载] 复制文件失败：%s", err.Error())
		task.Fail(err)
		return
	}
	task.Complete()
}

// Download115File 执行 115 元数据文件下载并校验远端内容一致性。
func Download115File(ctx context.Context, task *models.DbDownloadTask) {
	if task == nil {
		return
	}
	account := task.GetAccountContext(ctx)
	if account == nil {
		failDownloadTaskIfNotCancelled(ctx, task, fmt.Errorf("账户不存在，无法下载文件 %s", task.LocalFullPath))
		return
	}
	if task.ReplaceBaseline == "" && helpers.PathExists(task.LocalFullPath) {
		helpers.AppLogger.Debugf("[下载] 文件已存在，无需下载：%s", task.LocalFullPath)
		task.Complete()
		return
	}
	v115Client := clients.Get115Client(account)
	result := v115Client.GetDownloadUrlResult(ctx, task.RemotePickCode, cloudtypes.DefaultUserAgent, false)
	if ctx != nil && ctx.Err() != nil {
		return
	}
	if result == nil || result.URL == "" {
		helpers.AppLogger.Warnf("[下载] 获取下载链接失败：%s", task.RemotePickCode)
		failDownloadTaskIfNotCancelled(ctx, task, fmt.Errorf("获取 %s => %s 的下载链接失败", task.RemotePickCode, task.FileName))
		return
	}
	updates := map[string]any{}
	if result.PickCode != "" {
		task.RemotePickCode = result.PickCode
		updates["remote_pick_code"] = task.RemotePickCode
	}
	if result.Sha1 != "" {
		if task.RemoteSha1 != "" && !strings.EqualFold(task.RemoteSha1, result.Sha1) {
			failDownloadTaskIfNotCancelled(ctx, task, errors.New("115 文件内容在排队后发生变化"))
			return
		}
		task.RemoteSha1 = result.Sha1
		updates["remote_sha1"] = task.RemoteSha1
	}
	if len(updates) > 0 {
		if err := task.UpdateDownloadRemoteIdentity(updates); err != nil {
			helpers.AppLogger.Warnf("[下载] 保存 115 远端身份信息失败：%s", err.Error())
		}
	}
	downloadErr := DownloadMetadataContext(ctx, task, result.URL, cloudtypes.DefaultUserAgent)
	if downloadErr != nil {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		safeMsg := helpers.SafeLogError(downloadErr, result.URL, account.Token, account.RefreshToken)
		helpers.AppLogger.Warnf("[下载] 下载文件失败：%s", safeMsg)
		task.Fail(errors.New(safeMsg))
		return
	}
	task.Complete()
}

// DownloadOpenListFile 执行 OpenList 元数据文件下载。
func DownloadOpenListFile(ctx context.Context, task *models.DbDownloadTask) {
	if task == nil {
		return
	}
	account := task.GetAccountContext(ctx)
	if account == nil {
		failDownloadTaskIfNotCancelled(ctx, task, fmt.Errorf("账户不存在，无法下载文件 %s", task.LocalFullPath))
		return
	}
	if task.RemoteDownloadUrl == "" {
		failDownloadTaskIfNotCancelled(ctx, task, errors.New("OpenList 下载地址为空"))
		return
	}
	downloadErr := DownloadMetadataContext(ctx, task, task.RemoteDownloadUrl, cloudtypes.DefaultUserAgent)
	if downloadErr != nil {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		safeMsg := helpers.SafeLogError(downloadErr, task.RemoteDownloadUrl, account.Token, account.Password, account.Username)
		helpers.AppLogger.Warnf("[下载] 下载文件失败：%s", safeMsg)
		task.Fail(errors.New(safeMsg))
		return
	}
	task.Complete()
}

// DownloadBaiduPanFile 执行百度网盘元数据文件下载并对敏感凭据进行脱敏记录。
func DownloadBaiduPanFile(ctx context.Context, task *models.DbDownloadTask) {
	if task == nil {
		return
	}
	account := task.GetAccountContext(ctx)
	if account == nil {
		failDownloadTaskIfNotCancelled(ctx, task, fmt.Errorf("账户不存在，无法下载文件 %s", task.LocalFullPath))
		return
	}
	client := clients.GetBaiDuPanClient(account)
	if client == nil {
		failDownloadTaskIfNotCancelled(ctx, task, fmt.Errorf("百度网盘客户端不存在，无法下载文件 %s", task.LocalFullPath))
		return
	}
	fileDetail, err := client.GetFileDetail(ctx, task.RemoteFileId, 1)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		safeMsg := helpers.SafeLogError(err, account.Token, account.RefreshToken)
		helpers.AppLogger.Warnf("[下载] 获取文件详情失败：%s", safeMsg)
		task.Fail(errors.New(safeMsg))
		return
	}
	if fileDetail == nil || fileDetail.Dlink == "" {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		err := errors.New("百度网盘返回的下载链接为空")
		helpers.AppLogger.Warnf("[下载] %s", err.Error())
		task.Fail(err)
		return
	}
	sep := "?"
	if strings.Contains(fileDetail.Dlink, "?") {
		sep = "&"
	}
	downloadURL := fileDetail.Dlink + sep + "access_token=" + url.QueryEscape(account.Token)
	helpers.AppLogger.Debugf("[下载] 开始下载百度网盘文件：%s", task.LocalFullPath)
	downloadErr := DownloadMetadataContext(ctx, task, downloadURL, "pan.baidu.com")
	if downloadErr != nil {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		safeMsg := helpers.SafeLogError(downloadErr, account.Token, account.RefreshToken, fileDetail.Dlink, downloadURL)
		helpers.AppLogger.Warnf("[下载] 下载文件失败：%s", safeMsg)
		task.Fail(errors.New(safeMsg))
		return
	}
	task.Complete()
}

// DownloadMetadataContext 执行带哈希校验和原子落盘的元数据下载。
func DownloadMetadataContext(ctx context.Context, task *models.DbDownloadTask, rawURL, ua string) error {
	if task == nil {
		return errors.New("下载任务为空")
	}
	contentMD5 := task.RemoteMd5
	if task.SourceType == models.SourceTypeBaiduPan {
		// 百度列表的 md5 是云端哈希，保留兼容字段但不用于内容校验；旧队列同样适用。
		contentMD5 = ""
	}
	maxBytes := helpers.MaxDownloadFileBytes
	if task.Size >= 0 {
		maxBytes = task.Size
	}
	return helpers.DownloadFileStreamWithLimitContext(ctx, rawURL, ua, maxBytes, func(reader io.Reader) error {
		return mediautil.WriteMetadataFile(task.LocalFullPath, task.ReplaceBaseline, task.Size, task.RemoteSha1, contentMD5, task.MTime, func(w io.Writer) error {
			_, err := io.Copy(w, reader)
			return err
		}, task.SavePublishedMetadataHash)
	})
}

// FinishPublishedMetadata 在元数据已校验发布但任务状态落库中断时核对本地指纹并补完完成状态。
func FinishPublishedMetadata(task *models.DbDownloadTask) bool {
	if task == nil || task.PublishedSHA256 == "" {
		return false
	}
	fingerprint, err := mediautil.MetadataFingerprint(task.LocalFullPath)
	if err != nil {
		return false
	}
	parts := strings.Split(fingerprint, ":")
	if len(parts) != 3 || parts[2] != task.PublishedSHA256 {
		return false
	}
	if task.Size >= 0 && parts[0] != fmt.Sprint(task.Size) {
		return false
	}
	if task.MTime > 0 && parts[1] != fmt.Sprint(time.UnixMilli(task.MTime).UnixNano()) {
		return false
	}
	task.Complete()
	return true
}
