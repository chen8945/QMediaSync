package models

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	syncscope "qmediasync/internal/strm/scope"
	v115open "qmediasync/internal/v115/openapi"

	"gorm.io/gorm"
)

const (
	uploadPhasePending            = "pending"
	uploadPhaseCheckingRemote     = "checking_remote"
	uploadPhaseRapidWaiting       = "rapid_waiting"
	uploadPhaseMultipartUploading = "multipart_uploading"
	uploadPhaseCompleting         = "completing"
	uploadPhaseCompleted          = "completed"
	uploadPhaseRapidUploaded      = "rapid_uploaded"
	uploadPhaseRemoteExists       = "remote_exists"
	uploadPhaseSkipped            = "skipped"
	uploadPhaseFailed             = "failed"
	uploadPhaseCancelled          = "cancelled"
)

type upload115Runner interface {
	Upload(context.Context, *DbUploadTask, *v115open.OpenClient) (upload115TaskResult, error)
}

type open115UploadRunner struct{}

type testingCleanup interface {
	Cleanup(func())
}

var currentUpload115Runner upload115Runner = open115UploadRunner{}

var get115FileDetailByCid = func(ctx context.Context, client *v115open.OpenClient, fileID string) (*v115open.FileDetail, error) {
	if client == nil {
		return nil, errors.New("115 客户端为空")
	}
	return client.GetFsDetailByCid(ctx, fileID)
}

var upload115MultipartWithResult = func(ctx context.Context, client *v115open.OpenClient, input v115open.UploadMultipartInput) (v115open.OSSMultipartUploadResult, error) {
	if client == nil {
		return v115open.OSSMultipartUploadResult{}, errors.New("115 客户端为空")
	}
	return client.UploadMultipartWithResult(ctx, input)
}

func setUpload115RunnerForTesting(t testingCleanup, runner upload115Runner) {
	oldRunner := currentUpload115Runner
	currentUpload115Runner = runner
	t.Cleanup(func() {
		currentUpload115Runner = oldRunner
	})
}

type upload115LocalFileInfo struct {
	FileName       string
	FileSize       int64
	LocalMtime     int64
	LocalSignature string
	FileSha1       string
	Preid          string
}

type upload115TaskResult struct {
	UploadResult          UploadResult
	ResumeState           UploadResumeState
	UploadedBytes         int64
	TotalParts            int
	UploadedParts         int
	CompletedRemoteFileId string
	CompletedPickCode     string
	CompletedParentId     string
	CompletedSha1         string
	RemoteSha1            string
	CompletedSize         int64
	CompletedMtime        int64
}

func (runner open115UploadRunner) Upload(ctx context.Context, task *DbUploadTask, client *v115open.OpenClient) (upload115TaskResult, error) {
	if task == nil {
		return upload115TaskResult{}, errors.New("上传任务为空")
	}
	if client == nil {
		return upload115TaskResult{}, errors.New("115 客户端为空")
	}
	settings := GetThreadSettingsSnapshot()
	if task.uploadSettings != nil {
		settings = *task.uploadSettings
	}
	policy := uploadRapidWaitPolicy(settings)
	info, err := buildUpload115LocalFileInfo(task.LocalFullPath, task.FileName)
	if err != nil {
		return upload115TaskResult{}, err
	}
	task.FileName = info.FileName
	task.FileSize = info.FileSize
	task.LocalMtime = info.LocalMtime
	task.publish115UploadPhase(nil, uploadPhaseCheckingRemote)

	if result, ok := runner.findExistingRemoteFile(ctx, task, client, info); ok {
		return result, nil
	}

	parentDetail, err := client.GetFsDetailByCid(ctx, task.RemotePathId)
	if err != nil {
		return upload115TaskResult{}, fmt.Errorf("115 检查父目录 %s 失败：%w", task.RemotePathId, err)
	}
	if parentDetail.FileId == "" {
		return upload115TaskResult{}, fmt.Errorf("115 检查父目录 %s 失败：返回空文件 ID", task.RemotePathId)
	}

	session, err := task.prepare115UploadSession(info)
	if err != nil {
		return upload115TaskResult{}, err
	}

	if session.ResumeState == UploadResumeStateResumedSession && session.UploadId != "" && session.PickCode != "" {
		resumeResult, resumeErr := client.UploadResume(ctx, session.PickCode, info.FileSize, task.RemotePathId, info.FileSha1)
		if errors.Is(resumeErr, context.Canceled) || errors.Is(resumeErr, context.DeadlineExceeded) {
			return upload115TaskResult{}, resumeErr
		}
		if resumeErr == nil {
			apply115ResumeResultToSession(session, resumeResult)
			if err := session.Save(); err != nil {
				return upload115TaskResult{}, fmt.Errorf("保存 115 续传调度信息失败：%w", err)
			}
			return runner.uploadMultipart(ctx, task, client, session, info)
		}
		helpers.V115Log.Warnf("115 续传调度失败，将重新初始化上传任务 %d：错误类型=%T", task.ID, resumeErr)
		task.mark115SessionRestarted(session, resumeErr)
	}

	return runner.uploadByInit(ctx, task, client, session, info, policy)
}

func (runner open115UploadRunner) findExistingRemoteFile(
	ctx context.Context,
	task *DbUploadTask,
	client *v115open.OpenClient,
	info upload115LocalFileInfo,
) (upload115TaskResult, bool) {
	if strings.TrimSpace(task.RemoteFullPath) == "" {
		return upload115TaskResult{}, false
	}
	detail, err := client.GetFsDetailByPath(ctx, task.RemoteFullPath)
	if err != nil || detail == nil || detail.FileId == "" {
		return upload115TaskResult{}, false
	}
	if detail.FileName != info.FileName || task.RemotePathId != "" &&
		(len(detail.Paths) == 0 || detail.Paths[len(detail.Paths)-1].FileId != task.RemotePathId) {
		return upload115TaskResult{}, false
	}
	sameSHA1 := strings.EqualFold(detail.Sha1, info.FileSha1)
	sameSize := detail.FileSizeByte == info.FileSize
	if !sameSHA1 || !sameSize {
		return upload115TaskResult{}, false
	}
	mtime := detail.ModifiedAt()
	return upload115TaskResult{
		UploadResult:          UploadResultRemoteExists,
		ResumeState:           UploadResumeStateNone,
		UploadedBytes:         info.FileSize,
		CompletedRemoteFileId: detail.FileId,
		CompletedPickCode:     detail.PickCode,
		CompletedParentId:     task.RemotePathId,
		CompletedSha1:         detail.Sha1,
		RemoteSha1:            detail.Sha1,
		CompletedSize:         detail.FileSizeByte,
		CompletedMtime:        mtime,
	}, true
}

func (runner open115UploadRunner) uploadByInit(
	ctx context.Context,
	task *DbUploadTask,
	client *v115open.OpenClient,
	session *UploadSession,
	info upload115LocalFileInfo,
	policy v115open.RapidUploadWaitPolicy,
) (upload115TaskResult, error) {
	request := v115open.UploadInitRequest{
		FileName:     info.FileName,
		FileSize:     info.FileSize,
		ParentFileId: task.RemotePathId,
		FileSha1:     info.FileSha1,
		Preid:        info.Preid,
		TopUpload:    "0",
	}
	initResult, err := client.UploadInit(ctx, request)
	if err != nil {
		return upload115TaskResult{}, fmt.Errorf("上传初始化失败：%w", err)
	}
	if initResult.Status == v115open.UploadInitStatusNeedSign {
		signVal, err := v115open.SignValueForRange(task.LocalFullPath, initResult.SignCheck)
		if err != nil {
			return upload115TaskResult{}, initResult.WithLogSecrets(err)
		}
		request.SignKey = initResult.SignKey
		request.SignVal = signVal
		session.SignKey = initResult.SignKey
		session.SignValSha1 = signVal
		initResult, err = client.UploadInit(ctx, request)
		if err != nil {
			return upload115TaskResult{}, fmt.Errorf("上传二次认证失败：%w", err)
		}
	}
	apply115InitResultToSession(session, initResult)
	if err := session.Save(); err != nil {
		return upload115TaskResult{}, fmt.Errorf("保存 115 初始化调度信息失败：%w", err)
	}

	if initResult.Status == v115open.UploadInitStatusNeedUpload && policy.Enabled {
		session.Status = UploadSessionStatusRapidWaiting
		session.RapidWaitUntil = time.Now().Add(policy.Timeout).Unix()
		if err := session.Save(); err != nil {
			return upload115TaskResult{}, fmt.Errorf("保存秒传等待状态失败：%w", err)
		}
		task.publish115UploadPhase(session, uploadPhaseRapidWaiting)
		outcome, err := v115open.WaitForRapidUpload(ctx, initResult, policy, info.FileSize, func(ctx context.Context) (*v115open.UploadInitResult, error) {
			return client.UploadInit(ctx, request)
		}, nil)
		if err != nil {
			return upload115TaskResult{}, err
		}
		session.RapidWaitAttempts += outcome.Attempts
		task.RapidWaitAttempts = session.RapidWaitAttempts
		initResult = outcome.Result
		apply115InitResultToSession(session, initResult)
		if err := session.Save(); err != nil {
			return upload115TaskResult{}, fmt.Errorf("保存秒传等待结果失败：%w", err)
		}
		if outcome.TimedOut && outcome.SkipUpload {
			return upload115TaskResult{
				UploadResult: UploadResultSkippedAfterRapidWait,
				ResumeState:  session.ResumeState,
			}, nil
		}
	}

	switch initResult.Status {
	case v115open.UploadInitStatusRapidUploaded:
		complete, err := build115RapidUploadCompleteResult(ctx, client, task, info, initResult)
		if err != nil {
			return upload115TaskResult{}, err
		}
		if err := session.MarkCompleted(complete); err != nil {
			return upload115TaskResult{}, fmt.Errorf("保存秒传完成状态失败：%w", err)
		}
		return upload115TaskResult{
			UploadResult:          UploadResultRapidUpload,
			ResumeState:           session.ResumeState,
			UploadedBytes:         info.FileSize,
			CompletedRemoteFileId: complete.FileId,
			CompletedPickCode:     complete.PickCode,
			CompletedParentId:     complete.ParentId,
			CompletedSha1:         complete.Sha1,
			RemoteSha1:            complete.RemoteSha1,
			CompletedSize:         complete.Size,
			CompletedMtime:        complete.Mtime,
		}, nil
	case v115open.UploadInitStatusNeedUpload:
		return runner.uploadMultipart(ctx, task, client, session, info)
	case v115open.UploadInitStatusSignFailed:
		return upload115TaskResult{}, errors.New("签名验证后失败")
	case v115open.UploadInitStatusSignRejected:
		return upload115TaskResult{}, errors.New("签名认证失败")
	default:
		return upload115TaskResult{}, fmt.Errorf("未知的 115 上传初始化状态：%d", initResult.Status)
	}
}

func build115RapidUploadCompleteResult(
	ctx context.Context,
	client *v115open.OpenClient,
	task *DbUploadTask,
	info upload115LocalFileInfo,
	initResult *v115open.UploadInitResult,
) (UploadSessionCompleteResult, error) {
	if initResult == nil || strings.TrimSpace(initResult.FileId) == "" {
		return UploadSessionCompleteResult{}, errors.New("115 秒传成功但返回空文件 ID")
	}
	fallback := fallback115RapidUploadCompleteResult(task, info, initResult)
	detail, err := get115FileDetailByCid(ctx, client, initResult.FileId)
	if err != nil {
		if !rapidUploadRequiresRemoteDetail(task) {
			helpers.V115Log.Warnf("查询秒传文件详情失败，使用 init 返回兜底：file_id=%s, 错误类型=%T", initResult.FileId, err)
			return fallback, nil
		}
		return UploadSessionCompleteResult{}, fmt.Errorf("查询秒传文件详情失败：%w", err)
	}
	if detail == nil || strings.TrimSpace(detail.FileId) == "" {
		if !rapidUploadRequiresRemoteDetail(task) {
			helpers.V115Log.Warnf("查询秒传文件详情返回空文件 ID，使用 init 返回兜底：file_id=%s", initResult.FileId)
			return fallback, nil
		}
		return UploadSessionCompleteResult{}, errors.New("查询秒传文件详情失败：返回空文件 ID")
	}
	pickCode := strings.TrimSpace(detail.PickCode)
	if pickCode == "" {
		pickCode = fallback.PickCode
	}
	remoteSha1 := strings.TrimSpace(detail.Sha1)
	sha1 := remoteSha1
	if sha1 == "" {
		sha1 = fallback.Sha1
	}
	size := detail.FileSizeByte
	if size == 0 {
		size = fallback.Size
	}
	mtime := detail.ModifiedAt()
	return UploadSessionCompleteResult{
		FileId:     strings.TrimSpace(detail.FileId),
		PickCode:   pickCode,
		ParentId:   fallback.ParentId,
		Sha1:       sha1,
		RemoteSha1: remoteSha1,
		Size:       size,
		Mtime:      mtime,
	}, nil
}

func fallback115RapidUploadCompleteResult(task *DbUploadTask, info upload115LocalFileInfo, initResult *v115open.UploadInitResult) UploadSessionCompleteResult {
	parentID := ""
	if task != nil {
		parentID = task.RemotePathId
	}
	result := UploadSessionCompleteResult{
		ParentId: parentID,
		Sha1:     info.FileSha1,
		Size:     info.FileSize,
	}
	if initResult != nil {
		result.FileId = strings.TrimSpace(initResult.FileId)
		result.PickCode = strings.TrimSpace(initResult.PickCode)
	}
	return result
}

func rapidUploadRequiresRemoteDetail(task *DbUploadTask) bool {
	return task != nil && task.Source == UploadSourceStrm
}

func (runner open115UploadRunner) uploadMultipart(
	ctx context.Context,
	task *DbUploadTask,
	client *v115open.OpenClient,
	session *UploadSession,
	info upload115LocalFileInfo,
) (upload115TaskResult, error) {
	session.Status = UploadSessionStatusMultipart
	if err := session.Save(); err != nil {
		return upload115TaskResult{}, fmt.Errorf("保存 multipart 状态失败：%w", err)
	}
	task.publish115UploadPhase(session, uploadPhaseMultipartUploading)

	ossResult, err := upload115MultipartWithResult(ctx, client, v115open.UploadMultipartInput{
		ParentID:    session.ParentFileId,
		Bucket:      session.Bucket,
		Object:      session.Object,
		Callback:    session.Callback,
		CallbackVar: session.CallbackVar,
		FilePath:    task.LocalFullPath,
		FileSize:    info.FileSize,
		UploadId:    session.UploadId,
		PartSize:    session.PartSize,
		OnProgress: func(progress v115open.OSSMultipartProgress) {
			task.save115UploadProgress(session, progress)
		},
	})
	if err != nil &&
		isOSSCheckpointInvalidError(err) &&
		session.ResumeState == UploadResumeStateResumedSession &&
		strings.TrimSpace(session.UploadId) != "" {
		helpers.V115Log.Warnf("OSS multipart checkpoint 失效，清空 upload_id 后重新开始上传任务 %d：错误类型=%T", task.ID, err)
		task.mark115SessionRestarted(session, err)
		task.publish115UploadPhase(session, uploadPhaseMultipartUploading)
		ossResult, err = upload115MultipartWithResult(ctx, client, v115open.UploadMultipartInput{
			ParentID:    session.ParentFileId,
			Bucket:      session.Bucket,
			Object:      session.Object,
			Callback:    session.Callback,
			CallbackVar: session.CallbackVar,
			FilePath:    task.LocalFullPath,
			FileSize:    info.FileSize,
			OnProgress: func(progress v115open.OSSMultipartProgress) {
				task.save115UploadProgress(session, progress)
			},
		})
	}
	if err != nil {
		session.Status = UploadSessionStatusFailed
		session.LastError = err.Error()
		_ = session.Save()
		return upload115TaskResult{}, err
	}

	session.Status = UploadSessionStatusCompleting
	session.UploadId = ossResult.UploadId
	session.PartSize = ossResult.PartSize
	session.TotalParts = ossResult.TotalParts
	session.UploadedBytes = ossResult.UploadedBytes
	session.UploadedParts = ossResult.UploadedParts
	if err := session.Save(); err != nil {
		return upload115TaskResult{}, fmt.Errorf("保存 multipart 完成前状态失败：%w", err)
	}
	task.publish115UploadPhase(session, uploadPhaseCompleting)

	completeResult, err := v115open.ParseCompleteCallbackResult(ossResult.CallbackResult)
	if err != nil {
		err = ossResult.WithLogSecrets(err)
		helpers.V115Log.Errorf("115 callback 业务校验失败：task_id=%d，bucket=%s，object_id=%s，upload_id=%s，uploaded_parts=%d，total_parts=%d，uploaded_bytes=%d，原因=%q，错误类型=%T",
			task.ID,
			session.Bucket,
			session.Object,
			ossResult.UploadId,
			ossResult.UploadedParts,
			ossResult.TotalParts,
			ossResult.UploadedBytes,
			helpers.SafeLogError(err),
			err,
		)
		_ = session.MarkCompleteCallbackFailed(err)
		return upload115TaskResult{}, err
	}
	if err := session.MarkCompleted(UploadSessionCompleteResult{
		FileId:     completeResult.FileId,
		PickCode:   completeResult.PickCode,
		ParentId:   completeResult.ParentId,
		Sha1:       completeResult.Sha1,
		RemoteSha1: completeResult.Sha1,
		Size:       completeResult.Size,
		Mtime:      completeResult.Mtime,
	}); err != nil {
		return upload115TaskResult{}, fmt.Errorf("保存上传完成状态失败：%w", err)
	}
	return upload115TaskResult{
		UploadResult:          UploadResultMultipartUploaded,
		ResumeState:           session.ResumeState,
		UploadedBytes:         ossResult.UploadedBytes,
		TotalParts:            ossResult.TotalParts,
		UploadedParts:         ossResult.UploadedParts,
		CompletedRemoteFileId: completeResult.FileId,
		CompletedPickCode:     completeResult.PickCode,
		CompletedParentId:     completeResult.ParentId,
		CompletedSha1:         completeResult.Sha1,
		RemoteSha1:            completeResult.Sha1,
		CompletedSize:         completeResult.Size,
		CompletedMtime:        completeResult.Mtime,
	}, nil
}

func isOSSCheckpointInvalidError(err error) bool {
	if err == nil {
		return false
	}
	if ossServiceError, ok := errors.AsType[interface {
		error
		ErrorCode() string
	}](err); ok {
		switch ossServiceError.ErrorCode() {
		case "NoSuchUpload", "InvalidUploadId":
			return true
		}
	}
	return false
}

func buildUpload115LocalFileInfo(filePath string, preferredFileName string) (upload115LocalFileInfo, error) {
	fileInfo, err := os.Stat(filePath)
	if err != nil {
		return upload115LocalFileInfo{}, fmt.Errorf("获取文件信息失败：%w", err)
	}
	fileName := preferredFileName
	if strings.TrimSpace(fileName) == "" {
		fileName = fileInfo.Name()
	}
	fileSha1, err := helpers.FileSHA1(filePath)
	if err != nil {
		return upload115LocalFileInfo{}, fmt.Errorf("计算文件 SHA1 失败：%w", err)
	}
	preid, err := helpers.FileSHA1Partial(filePath, 0, 128*1024-1)
	if err != nil {
		return upload115LocalFileInfo{}, fmt.Errorf("计算文件前 128 KiB SHA1 失败：%w", err)
	}
	localMtime := fileInfo.ModTime().Unix()
	localSignature := fmt.Sprintf("%d:%d:%s:%s", fileInfo.Size(), localMtime, fileSha1, preid)
	return upload115LocalFileInfo{
		FileName:       fileName,
		FileSize:       fileInfo.Size(),
		LocalMtime:     localMtime,
		LocalSignature: localSignature,
		FileSha1:       fileSha1,
		Preid:          preid,
	}, nil
}

func (task *DbUploadTask) prepare115UploadSession(info upload115LocalFileInfo) (*UploadSession, error) {
	if task == nil {
		return nil, errors.New("上传任务为空")
	}
	signature := UploadSessionLocalSignature{
		FileSize:       info.FileSize,
		LocalMtime:     info.LocalMtime,
		FileSha1:       info.FileSha1,
		LocalSignature: info.LocalSignature,
	}
	session, err := GetUploadSessionByUploadTaskId(task.ID)
	if err == nil {
		if validateErr := session.ValidateLocalFile(signature); validateErr != nil {
			helpers.V115Log.Warnf("本地文件签名变化，废弃 115 上传 checkpoint 并重新初始化：task_id=%d, reason=%v", task.ID, validateErr)
			if err := task.restart115SessionForChangedLocalFile(session, info, validateErr); err != nil {
				return nil, err
			}
			return session, nil
		}
		if session.ResumeState == UploadResumeStateSessionExpiredRestarted &&
			session.Status == UploadSessionStatusInit &&
			strings.TrimSpace(session.UploadId) == "" {
			task.ResumeState = UploadResumeStateSessionExpiredRestarted
			task.UploadedBytes = 0
			task.RapidWaitAttempts = session.RapidWaitAttempts
			task.RapidWaitUntil = session.RapidWaitUntil
			_ = db.Db.Model(task).Updates(map[string]any{
				"resume_state":        task.ResumeState,
				"uploaded_bytes":      task.UploadedBytes,
				"rapid_wait_attempts": task.RapidWaitAttempts,
				"rapid_wait_until":    task.RapidWaitUntil,
			}).Error
			return session, nil
		}
		session.ResumeState = UploadResumeStateResumedSession
		session.LastResumeAt = time.Now().Unix()
		if err := session.Save(); err != nil {
			return nil, fmt.Errorf("保存续传会话状态失败：%w", err)
		}
		task.ResumeState = session.ResumeState
		task.UploadedBytes = session.UploadedBytes
		task.RapidWaitAttempts = session.RapidWaitAttempts
		task.RapidWaitUntil = session.RapidWaitUntil
		_ = db.Db.Model(task).Updates(map[string]any{
			"resume_state":        task.ResumeState,
			"uploaded_bytes":      task.UploadedBytes,
			"rapid_wait_attempts": task.RapidWaitAttempts,
			"rapid_wait_until":    task.RapidWaitUntil,
		}).Error
		return session, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	session = &UploadSession{
		UploadTaskId:   task.ID,
		AccountId:      task.AccountId,
		LocalFullPath:  task.LocalFullPath,
		FileName:       info.FileName,
		FileSize:       info.FileSize,
		LocalMtime:     info.LocalMtime,
		LocalSignature: info.LocalSignature,
		FileSha1:       info.FileSha1,
		Preid:          info.Preid,
		ParentFileId:   task.RemotePathId,
		Target:         fmt.Sprintf("U_1_%s", task.RemotePathId),
		Status:         UploadSessionStatusInit,
		ResumeState:    UploadResumeStateNewSession,
		LastInitAt:     time.Now().Unix(),
	}
	if err := session.Save(); err != nil {
		return nil, fmt.Errorf("保存新上传会话失败：%w", err)
	}
	task.ResumeState = session.ResumeState
	task.UploadedBytes = 0
	_ = db.Db.Model(task).Updates(map[string]any{
		"resume_state":   task.ResumeState,
		"uploaded_bytes": task.UploadedBytes,
		"file_size":      info.FileSize,
		"file_name":      info.FileName,
	}).Error
	return session, nil
}

func (task *DbUploadTask) restart115SessionForChangedLocalFile(session *UploadSession, info upload115LocalFileInfo, cause error) error {
	if task == nil || session == nil {
		return errors.New("上传任务或会话为空")
	}

	now := time.Now().Unix()
	session.AccountId = task.AccountId
	session.LocalFullPath = task.LocalFullPath
	session.FileName = info.FileName
	session.FileSize = info.FileSize
	session.LocalMtime = info.LocalMtime
	session.LocalSignature = info.LocalSignature
	session.FileSha1 = info.FileSha1
	session.Preid = info.Preid
	session.ParentFileId = task.RemotePathId
	session.Target = fmt.Sprintf("U_1_%s", task.RemotePathId)
	session.FileId = ""
	session.PickCode = ""
	session.SignKey = ""
	session.SignRangeStart = 0
	session.SignRangeEnd = 0
	session.SignValSha1 = ""
	session.LastInitAt = now
	session.LastResumeAt = 0
	session.Callback = ""
	session.CallbackVar = ""
	session.Bucket = ""
	session.Object = ""
	session.Endpoint = ""
	session.Region = ""
	session.UploadId = ""
	session.PartSize = 0
	session.TotalParts = 0
	session.UploadedBytes = 0
	session.UploadedParts = 0
	session.LastPartNumber = 0
	session.LastPartEtag = ""
	session.Status = UploadSessionStatusInit
	session.ResumeState = UploadResumeStateSessionExpiredRestarted
	session.RapidWaitUntil = 0
	session.RapidWaitAttempts = 0
	session.RetryCount = 0
	session.LastError = fmt.Sprintf("本地文件已变化，已废弃旧断点续传 checkpoint：%v", cause)
	session.LastProgressAt = 0
	session.UploadStartedAt = 0
	session.CompletedAt = 0
	session.CompleteCallbackState = ""
	session.CompleteCallbackError = ""
	session.CompletedFileId = ""
	session.CompletedPickCode = ""
	session.CompletedParentId = ""
	session.CompletedSha1 = ""
	session.CompletedSize = 0
	session.CompletedMtime = 0
	if err := session.Save(); err != nil {
		return fmt.Errorf("重建上传会话失败：%w", err)
	}

	task.FileName = info.FileName
	task.FileSize = info.FileSize
	task.LocalMtime = info.LocalMtime
	task.ResumeState = UploadResumeStateSessionExpiredRestarted
	task.UploadedBytes = 0
	task.RapidWaitAttempts = 0
	task.RapidWaitUntil = 0
	if err := db.Db.Model(task).Updates(map[string]any{
		"file_name":           task.FileName,
		"file_size":           task.FileSize,
		"local_mtime":         task.LocalMtime,
		"resume_state":        task.ResumeState,
		"uploaded_bytes":      task.UploadedBytes,
		"rapid_wait_attempts": task.RapidWaitAttempts,
		"rapid_wait_until":    task.RapidWaitUntil,
	}).Error; err != nil {
		return fmt.Errorf("保存重建上传会话任务状态失败：%w", err)
	}
	return nil
}

func apply115InitResultToSession(session *UploadSession, result *v115open.UploadInitResult) {
	if session == nil || result == nil {
		return
	}
	session.PickCode = result.PickCode
	session.FileId = result.FileId
	session.Target = result.Target
	session.Bucket = result.Bucket
	session.Object = result.Object
	session.SignKey = result.SignKey
	session.Callback = result.Callback.Callback
	session.CallbackVar = result.Callback.CallbackVar
	session.LastInitAt = time.Now().Unix()
}

func apply115ResumeResultToSession(session *UploadSession, result *v115open.UploadResumeResult) {
	if session == nil || result == nil {
		return
	}
	session.PickCode = result.PickCode
	session.Target = result.Target
	session.Bucket = result.Bucket
	session.Object = result.Object
	session.Callback = result.Callback.Callback
	session.CallbackVar = result.Callback.CallbackVar
	session.LastResumeAt = time.Now().Unix()
}

func (task *DbUploadTask) mark115SessionRestarted(session *UploadSession, cause error) {
	if session == nil {
		return
	}
	session.ResumeState = UploadResumeStateSessionExpiredRestarted
	session.Status = UploadSessionStatusInit
	session.UploadId = ""
	session.PartSize = 0
	session.TotalParts = 0
	session.UploadedBytes = 0
	session.UploadedParts = 0
	session.LastPartNumber = 0
	session.LastPartEtag = ""
	session.LastProgressAt = 0
	session.LastError = cause.Error()
	if err := session.Save(); err != nil {
		helpers.AppLogger.Warnf("[上传] 保存重新初始化 session 状态失败：%s", err.Error())
	}
	task.ResumeState = UploadResumeStateSessionExpiredRestarted
	task.UploadedBytes = 0
	if err := db.Db.Model(task).Updates(map[string]any{
		"resume_state":   task.ResumeState,
		"uploaded_bytes": task.UploadedBytes,
	}).Error; err != nil {
		helpers.AppLogger.Warnf("[上传] 保存重新初始化任务状态失败：%s", err.Error())
	}
}

func (task *DbUploadTask) save115UploadProgress(session *UploadSession, progress v115open.OSSMultipartProgress) {
	if task == nil || session == nil {
		return
	}
	now := time.Now().Unix()
	oldBytes := session.UploadedBytes
	oldAt := session.LastProgressAt
	session.UploadId = progress.UploadId
	session.PartSize = progress.PartSize
	session.TotalParts = progress.TotalParts
	session.UploadedBytes = progress.UploadedBytes
	session.UploadedParts = progress.UploadedParts
	session.LastPartNumber = progress.LastPartNumber
	session.LastPartEtag = progress.LastPartEtag
	session.LastProgressAt = now
	session.Status = UploadSessionStatusMultipart
	if err := session.Save(); err != nil {
		helpers.AppLogger.Warnf("[上传] 保存 115 上传进度失败：%s", err.Error())
		return
	}

	var speed int64
	if oldAt > 0 && now > oldAt && progress.UploadedBytes > oldBytes {
		speed = (progress.UploadedBytes - oldBytes) / (now - oldAt)
	}
	task.UploadedBytes = progress.UploadedBytes
	task.ResumeState = session.ResumeState
	task.UploadSpeedBytes = speed
	task.UploadPhase = uploadPhaseMultipartUploading
	task.TotalParts = progress.TotalParts
	task.UploadedParts = progress.UploadedParts
	task.RapidWaitAttempts = session.RapidWaitAttempts
	task.RapidWaitUntil = session.RapidWaitUntil
	if err := db.Db.Model(task).Updates(map[string]any{
		"uploaded_bytes":      task.UploadedBytes,
		"resume_state":        task.ResumeState,
		"rapid_wait_attempts": task.RapidWaitAttempts,
		"rapid_wait_until":    task.RapidWaitUntil,
	}).Error; err != nil {
		helpers.AppLogger.Warnf("[上传] 保存上传任务进度失败：%s", err.Error())
	}
	publishUploadQueueChanged(task, "progress")
}

func (task *DbUploadTask) publish115UploadPhase(session *UploadSession, phase string) {
	if task == nil {
		return
	}
	task.UploadPhase = phase
	if session != nil {
		task.ResumeState = session.ResumeState
		task.UploadedBytes = session.UploadedBytes
		task.RapidWaitAttempts = session.RapidWaitAttempts
		task.RapidWaitUntil = session.RapidWaitUntil
		task.TotalParts = session.TotalParts
		task.UploadedParts = session.UploadedParts
	}
	_ = db.Db.Model(task).Updates(map[string]any{
		"resume_state":        task.ResumeState,
		"uploaded_bytes":      task.UploadedBytes,
		"rapid_wait_attempts": task.RapidWaitAttempts,
		"rapid_wait_until":    task.RapidWaitUntil,
		"file_size":           task.FileSize,
		"file_name":           task.FileName,
	}).Error
	publishUploadQueueChanged(task, "progress")
}

func (task *DbUploadTask) applyUpload115TaskResult(result upload115TaskResult) {
	if task == nil {
		return
	}
	if result.UploadResult == "" {
		result.UploadResult = UploadResultUnknown
	}
	task.UploadResult = result.UploadResult
	if result.ResumeState != "" {
		task.ResumeState = result.ResumeState
	}
	if result.UploadedBytes > 0 {
		task.UploadedBytes = result.UploadedBytes
	}
	task.TotalParts = result.TotalParts
	task.UploadedParts = result.UploadedParts
	task.RemoteFileId = result.CompletedRemoteFileId
	task.RemotePickCode = result.CompletedPickCode
	task.RemoteSha1 = result.RemoteSha1
	if result.CompletedSize > 0 {
		task.FileSize = result.CompletedSize
	}
	task.applyUploadQueueDisplayFields(nil)
}

type directoryUploadPureUploadCleanupHookBox struct {
	fn func(task *DbUploadTask, rule *DirectoryUploadRule) error
}

var directoryUploadPureUploadCleanupHook atomic.Pointer[directoryUploadPureUploadCleanupHookBox]

// SetDirectoryUploadPureUploadCleanupHook 注册纯上传模式（strm_enabled=false）完成后的源文件清理钩子。
func SetDirectoryUploadPureUploadCleanupHook(fn func(task *DbUploadTask, rule *DirectoryUploadRule) error) {
	if fn == nil {
		directoryUploadPureUploadCleanupHook.Store(nil)
		return
	}
	directoryUploadPureUploadCleanupHook.Store(&directoryUploadPureUploadCleanupHookBox{fn: fn})
}

func (task *DbUploadTask) resolveDirectoryUploadRule(ctx context.Context) (*DirectoryUploadRule, error) {
	if task == nil || task.Source != UploadSourceDirectoryMonitor || db.Db == nil {
		return nil, nil
	}
	conn := db.Db.WithContext(ctx)
	if !conn.Migrator().HasTable(&DirectoryUploadRule{}) {
		return nil, nil
	}
	if task.DirectoryUploadRuleId != nil && *task.DirectoryUploadRuleId > 0 {
		var rule DirectoryUploadRule
		if err := conn.First(&rule, *task.DirectoryUploadRuleId).Error; err == nil {
			rule.LoadIgnorePatterns()
			return &rule, nil
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
	}
	if task.ID > 0 && conn.Migrator().HasTable(&DirectoryUploadProcessedFile{}) {
		var record DirectoryUploadProcessedFile
		if err := conn.Select("rule_id").Where("upload_task_id = ?", task.ID).First(&record).Error; err == nil && record.RuleId > 0 {
			var rule DirectoryUploadRule
			if err := conn.First(&rule, record.RuleId).Error; err == nil {
				rule.LoadIgnorePatterns()
				return &rule, nil
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, err
			}
		} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
	}
	return nil, nil
}

func (task *DbUploadTask) markDirectoryUploadProcessedAfterStrm() error {
	return task.markDirectoryUploadProcessedAfterStrmWithDB(db.Db)
}

func (task *DbUploadTask) markDirectoryUploadProcessedAfterUploadComplete() error {
	if task == nil || task.Source != UploadSourceDirectoryMonitor {
		return nil
	}
	if strings.TrimSpace(task.SourceFingerprint) == "" {
		return nil
	}
	rule, err := task.resolveDirectoryUploadRule(context.Background())
	if err != nil {
		return err
	}
	if rule != nil && !rule.StrmEnabled {
		result, ok := directoryUploadProcessedResultForUploadResult(task.UploadResult)
		if !ok {
			return nil
		}
		return MarkDirectoryUploadProcessedUploaded(task.ID, result)
	}
	result, ok := directoryUploadProcessedPendingStrmResultForUploadResult(task.UploadResult)
	if !ok {
		return nil
	}
	return MarkDirectoryUploadProcessedUploaded(task.ID, result)
}

func (task *DbUploadTask) markDirectoryUploadProcessedAfterStrmWithDB(tx *gorm.DB) error {
	if task == nil || task.Source != UploadSourceDirectoryMonitor {
		return nil
	}
	if strings.TrimSpace(task.SourceFingerprint) == "" {
		return nil
	}
	result, ok := directoryUploadProcessedResultForUploadResult(task.UploadResult)
	if !ok {
		return nil
	}
	var record DirectoryUploadProcessedFile
	if err := tx.Where("upload_task_id = ?", task.ID).First(&record).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if IsDirectoryUploadProcessedTerminal(record.Result) {
		return nil
	}
	return MarkDirectoryUploadProcessedUploadedWithDB(tx, task.ID, result)
}

func directoryUploadProcessedResultForUploadResult(result UploadResult) (DirectoryUploadProcessedResult, bool) {
	switch result {
	case UploadResultRapidUpload, UploadResultMultipartUploaded:
		return DirectoryUploadProcessedResultUploaded, true
	case UploadResultRemoteExists:
		return DirectoryUploadProcessedResultRemoteExists, true
	default:
		return "", false
	}
}

func directoryUploadProcessedPendingStrmResultForUploadResult(result UploadResult) (DirectoryUploadProcessedResult, bool) {
	switch result {
	case UploadResultRapidUpload, UploadResultMultipartUploaded:
		return DirectoryUploadProcessedResultUploadedPendingStrm, true
	case UploadResultRemoteExists:
		return DirectoryUploadProcessedResultRemoteExistsPendingStrm, true
	default:
		return "", false
	}
}

func hydrateUploadTaskQueueFields(tasks []*DbUploadTask) {
	if len(tasks) == 0 {
		return
	}
	taskIDs := make([]uint, 0, len(tasks))
	for _, task := range tasks {
		if task != nil {
			taskIDs = append(taskIDs, task.ID)
		}
	}
	if len(taskIDs) == 0 {
		return
	}
	var sessions []UploadSession
	if err := db.Db.Where("upload_task_id IN ?", taskIDs).
		Order("upload_task_id ASC, id DESC").
		Find(&sessions).Error; err != nil {
		helpers.AppLogger.Warnf("[上传] 查询上传会话展示字段失败：%s", err.Error())
	}
	sessionByTaskID := make(map[uint]*UploadSession, len(sessions))
	for i := range sessions {
		session := &sessions[i]
		if _, ok := sessionByTaskID[session.UploadTaskId]; !ok {
			sessionByTaskID[session.UploadTaskId] = session
		}
	}
	for _, task := range tasks {
		if task == nil {
			continue
		}
		task.applyUploadQueueDisplayFields(sessionByTaskID[task.ID])
	}
}

func (task *DbUploadTask) applyUploadQueueDisplayFields(session *UploadSession) {
	if task == nil {
		return
	}
	if session != nil {
		if session.UploadedBytes > task.UploadedBytes {
			task.UploadedBytes = session.UploadedBytes
		}
		if session.TotalParts > 0 {
			task.TotalParts = session.TotalParts
		}
		if session.UploadedParts > 0 {
			task.UploadedParts = session.UploadedParts
		}
		if session.ResumeState != "" {
			task.ResumeState = session.ResumeState
		}
		if task.RapidWaitAttempts == 0 {
			task.RapidWaitAttempts = session.RapidWaitAttempts
		}
		if task.RapidWaitUntil == 0 {
			task.RapidWaitUntil = session.RapidWaitUntil
		}
		if task.UploadPhase == "" {
			task.UploadPhase = uploadPhaseFromSession(session)
		}
	}
	if task.UploadPhase == "" {
		task.UploadPhase = uploadPhaseFromTask(task)
	}
	if task.FileSize > 0 && task.UploadedBytes > 0 {
		percent := float64(task.UploadedBytes) / float64(task.FileSize) * 100
		if percent > 100 {
			percent = 100
		}
		task.ProgressPercent = math.Round(percent*100) / 100
	}
}

func uploadPhaseFromSession(session *UploadSession) string {
	if session == nil {
		return ""
	}
	switch session.Status {
	case UploadSessionStatusRapidWaiting:
		return uploadPhaseRapidWaiting
	case UploadSessionStatusMultipart:
		return uploadPhaseMultipartUploading
	case UploadSessionStatusCompleting:
		return uploadPhaseCompleting
	case UploadSessionStatusCompleted:
		return uploadPhaseCompleted
	case UploadSessionStatusFailed:
		return uploadPhaseFailed
	case UploadSessionStatusAborted:
		return uploadPhaseFailed
	default:
		return ""
	}
}

func uploadPhaseFromTask(task *DbUploadTask) string {
	if task == nil {
		return ""
	}
	switch task.Status {
	case UploadStatusPending:
		return uploadPhasePending
	case UploadStatusUploading:
		return "uploading"
	case UploadStatusRemoteCompletedPendingFinalize:
		return "remote_completed_pending_finalize"
	case UploadStatusRemoteCompletedFinalizing:
		return "remote_completed_finalizing"
	case UploadStatusCompleted:
		switch task.UploadResult {
		case UploadResultRapidUpload:
			return uploadPhaseRapidUploaded
		case UploadResultRemoteExists:
			return uploadPhaseRemoteExists
		case UploadResultSkippedAfterRapidWait:
			return uploadPhaseSkipped
		default:
			return uploadPhaseCompleted
		}
	case UploadStatusFailed:
		return uploadPhaseFailed
	case UploadStatusCancelled:
		return uploadPhaseCancelled
	default:
		return ""
	}
}

func uploadRapidWaitPolicy(settings SettingThreadAndRapidWait) v115open.RapidUploadWaitPolicy {
	intervalSeconds := settings.UploadRapidWaitIntervalSeconds
	if intervalSeconds <= 0 {
		intervalSeconds = 60
	}
	return v115open.RapidUploadWaitPolicy{
		Enabled:  settings.UploadRapidWaitEnabled == 1,
		Timeout:  time.Duration(settings.UploadRapidWaitTimeoutSeconds) * time.Second,
		Interval: time.Duration(intervalSeconds) * time.Second,
		MinSize:  settings.UploadRapidWaitMinSize, ForceSize: settings.UploadRapidWaitForceSize,
		SkipUpload: settings.UploadRapidWaitSkipUpload == 1,
	}
}

// EnqueueStrmGenerationAfterUpload 根据上传完成结果创建 STRM 生成任务。
func (task *DbUploadTask) EnqueueStrmGenerationAfterUpload() error {
	return task.enqueueStrmGenerationAfterUpload(context.Background())
}

// EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed 创建 STRM 任务并更新目录监控处理账本。
func (task *DbUploadTask) EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed() error {
	return task.enqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(context.Background())
}

func (task *DbUploadTask) enqueueStrmGenerationAfterUpload(ctx context.Context) error {
	strmTask, release, err := task.prepareStrmGenerationAfterUploadWithScope(ctx)
	if release != nil {
		defer release()
	}
	if err != nil || strmTask == nil {
		return err
	}
	_, err = EnqueueStrmGenerationTask(strmTask)
	return err
}

func (task *DbUploadTask) enqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(ctx context.Context) error {
	if task != nil && task.Source == UploadSourceDirectoryMonitor && task.UploadResult != UploadResultSkippedAfterRapidWait {
		rule, ruleErr := task.resolveDirectoryUploadRule(ctx)
		if ruleErr != nil {
			if markErr := task.markDirectoryUploadProcessedStrmEnqueueFailed(); markErr != nil {
				return errors.Join(ruleErr, markErr)
			}
			return ruleErr
		}
		if rule != nil && !rule.StrmEnabled {
			if err := task.markDirectoryUploadProcessedAfterStrmWithDB(db.Db.WithContext(ctx)); err != nil {
				return err
			}
			if rule.DeleteSourceAfterSuccess && task.SourceCleanupStatus == UploadSourceCleanupStatusPending {
				if err := runDirectoryUploadPureUploadCleanup(task, rule); err != nil && helpers.AppLogger != nil {
					helpers.AppLogger.Warnf("[目录上传] 纯上传完成后清理源文件未完成：task_id=%d rule_id=%d err=%v", task.ID, rule.ID, err)
				}
			}
			return nil
		}
	}

	strmTask, release, err := task.prepareStrmGenerationAfterUploadWithScope(ctx)
	if release != nil {
		defer release()
	}
	reused := false
	if err == nil && strmTask != nil {
		err = db.Db.Transaction(func(tx *gorm.DB) error {
			var enqueueErr error
			if _, reused, enqueueErr = EnqueueStrmGenerationTaskWithStatus(tx, strmTask); enqueueErr != nil {
				return enqueueErr
			}
			return task.markDirectoryUploadProcessedAfterStrmWithDB(tx)
		})
	}
	if err != nil {
		if markErr := task.markDirectoryUploadProcessedStrmEnqueueFailed(); markErr != nil {
			return errors.Join(err, markErr)
		}
		return err
	}
	if strmTask != nil && !reused {
		NotifyStrmGenerationEnqueued()
	}
	return nil
}

func runDirectoryUploadPureUploadCleanup(task *DbUploadTask, rule *DirectoryUploadRule) error {
	if box := directoryUploadPureUploadCleanupHook.Load(); box != nil && box.fn != nil {
		return box.fn(task, rule)
	}
	return cleanupPureUploadSourceFallback(task, rule)
}

func cleanupPureUploadSourceFallback(task *DbUploadTask, rule *DirectoryUploadRule) error {
	if task == nil || rule == nil || !rule.DeleteSourceAfterSuccess {
		return nil
	}
	if task.Source != UploadSourceDirectoryMonitor || task.SourceCleanupStatus != UploadSourceCleanupStatusPending {
		return nil
	}
	switch task.UploadResult {
	case UploadResultRapidUpload, UploadResultMultipartUploaded, UploadResultRemoteExists:
		if task.RemoteFileId == "" && task.RemotePickCode == "" {
			return nil
		}
	default:
		return nil
	}
	persistCleanup := func(status UploadSourceCleanupStatus, cleanupErr string, deletedAt int64) error {
		task.SourceCleanupStatus = status
		task.SourceCleanupError = cleanupErr
		task.SourceDeletedAt = deletedAt
		if db.Db != nil && task.ID > 0 {
			if err := db.Db.Model(&DbUploadTask{}).Where("id = ?", task.ID).Updates(map[string]any{
				"source_cleanup_status": status,
				"source_cleanup_error":  cleanupErr,
				"source_deleted_at":     deletedAt,
			}).Error; err != nil {
				return err
			}
		}
		PublishUploadTaskChanged(task, "source_cleanup_changed")
		return nil
	}
	if err := ensureCleanupLocalPathWithinRoot(rule.MonitorPath, task.LocalFullPath); err != nil {
		_ = persistCleanup(UploadSourceCleanupStatusFailed, err.Error(), 0)
		return err
	}
	info, err := os.Stat(task.LocalFullPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			_ = persistCleanup(UploadSourceCleanupStatusFailed, err.Error(), 0)
			return err
		}
	} else {
		expected := strings.TrimSpace(task.SourceFingerprint)
		if expected == "" {
			fpErr := errors.New("上传任务缺少源文件 fingerprint，跳过删除")
			_ = persistCleanup(UploadSourceCleanupStatusFailed, fpErr.Error(), 0)
			return fpErr
		}
		current := BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
		if current != expected {
			fpErr := fmt.Errorf("源文件已变化，跳过删除：fingerprint 不匹配 task=%s current=%s", expected, current)
			_ = persistCleanup(UploadSourceCleanupStatusFailed, fpErr.Error(), 0)
			return fpErr
		}
		if err := os.Remove(task.LocalFullPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			_ = persistCleanup(UploadSourceCleanupStatusPending, fmt.Errorf("删除源文件失败：%w", err).Error(), 0)
			return err
		}
	}
	if err := removeEmptyParentDirsWithinRoot(filepath.Dir(task.LocalFullPath), rule.MonitorPath); err != nil {
		_ = persistCleanup(UploadSourceCleanupStatusPending, err.Error(), 0)
		return err
	}
	return persistCleanup(UploadSourceCleanupStatusCompleted, "", time.Now().Unix())
}

func isSameCleanupRootPath(a string, b string) bool {
	a = filepath.Clean(a)
	b = filepath.Clean(b)
	if a == b {
		return true
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return false
}

func relativeCleanupLocalPath(rootPath string, targetPath string) (string, error) {
	rootClean := filepath.Clean(rootPath)
	targetClean := filepath.Clean(targetPath)
	if runtime.GOOS == "windows" {
		return filepath.Rel(strings.ToLower(rootClean), strings.ToLower(targetClean))
	}
	return filepath.Rel(rootClean, targetClean)
}

func ensureCleanupLocalPathWithinRoot(rootPath string, targetPath string) error {
	rel, err := relativeCleanupLocalPath(rootPath, targetPath)
	if err != nil {
		return fmt.Errorf("计算目录监控路径边界失败：%w", err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("目录监控源文件路径越界：%s", filepath.Clean(targetPath))
	}
	return nil
}

func removeEmptyParentDirsWithinRoot(startDir string, rootPath string) error {
	rootPath = filepath.Clean(rootPath)
	dir := filepath.Clean(startDir)
	for {
		if isSameCleanupRootPath(dir, rootPath) {
			return nil
		}
		rel, err := relativeCleanupLocalPath(rootPath, dir)
		if err != nil {
			return fmt.Errorf("计算目录监控路径边界失败：%w", err)
		}
		if rel == "." {
			return nil
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return fmt.Errorf("目录监控源文件路径越界：%s", dir)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				parent := filepath.Dir(dir)
				if isSameCleanupRootPath(parent, dir) {
					return nil
				}
				dir = parent
				continue
			}
			return fmt.Errorf("读取待清理目录失败：%w", err)
		}
		if len(entries) > 0 {
			return nil
		}
		if err := os.Remove(dir); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				parent := filepath.Dir(dir)
				if isSameCleanupRootPath(parent, dir) {
					return nil
				}
				dir = parent
				continue
			}
			return fmt.Errorf("删除空目录失败：%w", err)
		}
		parent := filepath.Dir(dir)
		if isSameCleanupRootPath(parent, dir) {
			return nil
		}
		dir = parent
	}
}

func (task *DbUploadTask) markDirectoryUploadProcessedStrmEnqueueFailed() error {
	if task == nil || task.Source != UploadSourceDirectoryMonitor {
		return nil
	}
	if strings.TrimSpace(task.SourceFingerprint) == "" {
		return nil
	}
	if _, ok := directoryUploadProcessedPendingStrmResultForUploadResult(task.UploadResult); !ok {
		return nil
	}
	return MarkDirectoryUploadProcessedStrmEnqueueFailed(task.ID)
}

// prepareStrmGenerationAfterUploadWithScope 保护旧文件信息，直到后续任务入队完成。
func (task *DbUploadTask) prepareStrmGenerationAfterUploadWithScope(ctx context.Context) (*StrmGenerationTask, func(), error) {
	if db.Db == nil {
		return nil, nil, errors.New("数据库连接为空")
	}
	if task == nil || (task.Source != UploadSourceDirectoryMonitor && task.Source != UploadSourceStrm) ||
		task.UploadResult == UploadResultSkippedAfterRapidWait || !task.hasStrmGenerationCompletionLocator() {
		result, err := task.prepareStrmGenerationAfterUpload(ctx)
		return result, nil, err
	}
	// 等待范围仍有30秒上限，最终关闭可以提前取消。
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		scopes, err := task.uploadStrmScopes(ctx)
		if err != nil {
			return nil, nil, err
		}
		release, err := syncscope.Acquire(ctx, scopes...)
		if err != nil {
			return nil, nil, err
		}
		current, err := task.uploadStrmScopes(ctx)
		if err != nil {
			release()
			return nil, nil, err
		}
		if !slices.Equal(scopes, current) {
			release()
			continue
		}
		result, err := task.prepareStrmGenerationAfterUpload(ctx)
		return result, release, err
	}
}

func (task *DbUploadTask) uploadStrmScopes(ctx context.Context) ([]syncscope.Scope, error) {
	scope := syncscope.Scope{
		SyncPathID: task.SyncPathId, SourceType: string(task.SourceType), AccountID: task.AccountId,
		RemotePath: remoteParentPathForStrmTask(task.RemoteFullPath, task.FileName),
	}
	scope.WholeAccount = scope.RemotePath == ""
	scope.Global = task.SourceType == "" || (task.SyncPathId == 0 && task.AccountId == 0)
	scopes := []syncscope.Scope{scope}
	if task.SyncFileId == 0 {
		return scopes, nil
	}
	var file SyncFile
	if err := db.Db.WithContext(ctx).First(&file, task.SyncFileId).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return scopes, nil
		}
		return nil, err
	}
	scopes = append(scopes, syncscope.Scope{
		SyncPathID: file.SyncPathId, SourceType: string(file.SourceType), AccountID: file.AccountId,
		RemotePath: file.RemoteDirPath, LocalPath: file.LocalFilePath,
		Global: file.SourceType == "" || file.RemoteDirPath == "" || file.LocalFilePath == "",
	})
	return scopes, nil
}

// prepareStrmGenerationAfterUpload 在事务外读取恢复信息和远端详情，避免占用 SQLite 唯一连接。
func (task *DbUploadTask) prepareStrmGenerationAfterUpload(ctx context.Context) (*StrmGenerationTask, error) {
	if db.Db == nil {
		return nil, errors.New("数据库连接为空")
	}
	if task == nil {
		return nil, nil
	}
	if task.Source != UploadSourceDirectoryMonitor && task.Source != UploadSourceStrm {
		return nil, nil
	}
	if task.UploadResult == UploadResultSkippedAfterRapidWait {
		return nil, nil
	}
	if !task.hasStrmGenerationCompletionLocator() {
		if task.Source == UploadSourceDirectoryMonitor {
			if _, ok := directoryUploadProcessedPendingStrmResultForUploadResult(task.UploadResult); ok {
				return nil, errors.New("目录监控上传任务缺少远端完成信息")
			}
		}
		return nil, nil
	}

	var rule *DirectoryUploadRule
	if task.Source == UploadSourceDirectoryMonitor {
		var ruleErr error
		rule, ruleErr = task.resolveDirectoryUploadRule(ctx)
		if ruleErr != nil {
			return nil, ruleErr
		}
		if rule != nil && !rule.StrmEnabled {
			return nil, nil
		}
	}

	syncPathID := task.SyncPathId
	ruleIDPtr := task.DirectoryUploadRuleId
	if rule != nil {
		if (ruleIDPtr == nil || *ruleIDPtr == 0) && rule.ID > 0 {
			ruleIDPtr = UintPtr(rule.ID)
		}
		if syncPathID == 0 && rule.SyncPathIDValue() > 0 {
			syncPathID = rule.SyncPathIDValue()
		}
	}
	accountID := task.AccountId
	if accountID == 0 && rule != nil && rule.AccountId > 0 {
		accountID = rule.AccountId
	}
	parentID := task.RemotePathId
	fileName := task.FileName
	remotePath := remoteParentPathForStrmTask(task.RemoteFullPath, fileName)
	fileSize := task.FileSize
	sha1 := task.RemoteSha1
	strmPickCode := task.RemotePickCode
	var mtime int64
	if session, err := getUploadSessionByUploadTaskIDWithDB(db.Db.WithContext(ctx), task.ID); err == nil && session != nil {
		if parentID == "" {
			parentID = session.CompletedParentId
		}
		if fileSize == 0 {
			fileSize = session.CompletedSize
		}
		if sha1 == "" {
			// 仅作为 STRM 收尾的内部恢复信息；队列公开字段不会从该 checkpoint 回填。
			sha1 = session.CompletedSha1
		}
		mtime = session.CompletedMtime
	}
	if task.SyncFileId > 0 {
		var syncFile SyncFile
		if err := db.Db.WithContext(ctx).Where("id = ?", task.SyncFileId).First(&syncFile).Error; err == nil {
			if syncPathID == 0 {
				syncPathID = syncFile.SyncPathId
			}
			if accountID == 0 {
				accountID = syncFile.AccountId
			}
			if parentID == "" {
				parentID = syncFile.ParentId
			}
			if remotePath == "" {
				remotePath = syncFile.RemoteDirPath
			}
			if fileName == "" {
				fileName = syncFile.FileName
			}
			if fileSize == 0 {
				fileSize = syncFile.FileSize
			}
			if sha1 == "" {
				sha1 = syncFile.ContentSHA1
			}
			if mtime == 0 {
				mtime = syncFile.ModifiedAt
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if remotePath == "" {
		var err error
		remotePath, err = task.resolveHistoricalStrmRemotePath(ctx)
		if err != nil {
			return nil, err
		}
	}
	if task.hasBaiduImmediateStrmMetadata(remotePath, fileName, fileSize) {
		// 百度播放接口沿用 pickcode 参数名接收 fs_id。该值只属于内部 STRM
		// 任务，不能写回上传队列的 remote_pick_code（后者严格只表示 115 PickCode）。
		parentID = remotePath
		strmPickCode = task.RemoteFileId
		mtime = task.baiduUploadMtime
	}
	if syncPathID == 0 {
		if task.Source == UploadSourceDirectoryMonitor {
			if ruleIDPtr == nil || *ruleIDPtr == 0 {
				return nil, errors.New("目录监控上传任务缺少同步目录或监控规则 ID")
			}
		} else {
			return nil, nil
		}
	}

	source := StrmGenerationSourceUploadCompleted
	if task.UploadResult == UploadResultRemoteExists {
		source = StrmGenerationSourceRemoteExists
	}
	if task.SourceType == SourceType115 && task.Source == UploadSourceStrm && strings.ContainsAny(task.LocalFullPath, "／＼") &&
		!strings.HasSuffix(filepath.ToSlash(task.LocalFullPath), filepath.ToSlash(filepath.Join(remotePath, helpers.Local115Name(fileName)))) {
		// 旧上传记录只有拼平路径，不能据此反推字面分隔符的目录边界。
		remotePath = ""
	}
	scopeField := fmt.Sprint(syncPathID)
	if syncPathID == 0 && ruleIDPtr != nil && *ruleIDPtr > 0 {
		scopeField = fmt.Sprintf("rule:%d", *ruleIDPtr)
	}
	requestHash := BuildStrmRequestHash(
		string(source),
		scopeField,
		fmt.Sprint(task.ID),
		task.RemoteFileId,
		strmPickCode,
	)
	refreshMediaServers := false
	if rule != nil {
		refreshMediaServers = rule.RefreshMediaServers
	}
	return &StrmGenerationTask{
		Source:                source,
		TaskType:              StrmGenerationTaskTypeFile,
		UploadTaskId:          task.ID,
		SyncPathId:            syncPathID,
		DirectoryUploadRuleId: ruleIDPtr,
		AccountId:             accountID,
		RefreshEmby:           refreshMediaServers,
		FileId:                task.RemoteFileId,
		ParentId:              parentID,
		PickCode:              strmPickCode,
		Path:                  remotePath,
		FileName:              fileName,
		FileSize:              fileSize,
		Sha1:                  sha1,
		Mtime:                 mtime,
		RequestHash:           requestHash,
	}, nil
}

func (task *DbUploadTask) hasBaiduImmediateStrmMetadata(remotePath string, fileName string, fileSize int64) bool {
	if task == nil || task.SourceType != SourceTypeBaiduPan || task.baiduUploadMtime <= 0 {
		return false
	}
	return strings.TrimSpace(task.RemoteFileId) != "" &&
		strings.TrimSpace(remotePath) != "" &&
		strings.TrimSpace(fileName) != "" &&
		fileSize > 0
}

func (task *DbUploadTask) hasStrmGenerationCompletionLocator() bool {
	if task == nil {
		return false
	}
	switch task.SourceType {
	case SourceTypeBaiduPan, SourceTypeOpenList:
		return strings.TrimSpace(task.RemoteFullPath) != "" ||
			(task.Source == UploadSourceStrm && task.SyncFileId > 0)
	default:
		return strings.TrimSpace(task.RemoteFileId) != "" || strings.TrimSpace(task.RemotePickCode) != ""
	}
}

// resolveHistoricalStrmRemotePath 只为缺少完整路径的历史 115 STRM 上传按新完成文件 ID 查询一次详情。
// 查询结果仅用于构造 STRM 任务，不能反写历史上传任务的展示路径。
func (task *DbUploadTask) resolveHistoricalStrmRemotePath(ctx context.Context) (string, error) {
	if task == nil || task.Source != UploadSourceStrm || task.SourceType != SourceType115 {
		return "", errors.New("上传任务缺少远端完整路径")
	}
	if strings.TrimSpace(task.RemoteFileId) == "" {
		return "", errors.New("历史 STRM 上传任务缺少新远端文件 ID，无法确定远端路径")
	}

	account := task.Account
	if account == nil {
		var err error
		account, err = getAccountByIDWithDB(db.Db.WithContext(ctx), task.AccountId)
		if err != nil {
			return "", fmt.Errorf("查询历史 STRM 上传账户失败：%w", err)
		}
		task.Account = account
	}
	detail, err := get115FileDetailByCid(ctx, account.Get115Client(), task.RemoteFileId)
	if err != nil {
		return "", fmt.Errorf("查询历史 STRM 上传远端文件详情失败：%w", err)
	}
	if detail == nil {
		return "", errors.New("查询历史 STRM 上传远端文件详情失败：返回空数据")
	}

	fileName := task.FileName
	if fileName == "" {
		fileName = detail.FileName
	}
	for _, candidate := range []string{detail.Path, detail.GetFullPath()} {
		if remotePath := remoteParentPathForStrmTask(candidate, fileName); remotePath != "" {
			return remotePath, nil
		}
	}
	return "", errors.New("查询历史 STRM 上传远端文件详情失败：缺少可用目录路径")
}

func remoteParentPathForStrmTask(remoteFilePath string, fileName string) string {
	if strings.ContainsAny(fileName, "/\\") && strings.HasSuffix(remoteFilePath, "/"+fileName) {
		parent := strings.TrimSuffix(remoteFilePath, "/"+fileName)
		if parent == "" && strings.HasPrefix(remoteFilePath, "/") {
			return "/"
		}
		return parent
	}
	remoteFilePath = strings.TrimSpace(remoteFilePath)
	fileName = strings.TrimSpace(fileName)
	if remoteFilePath == "" || fileName == "" {
		return remoteFilePath
	}
	cleaned := path.Clean(remoteFilePath)
	if path.Base(cleaned) != fileName {
		return remoteFilePath
	}
	parent := path.Dir(cleaned)
	if parent == "." {
		return ""
	}
	return parent
}
