package models

import (
	"context"
	"errors"
	"math"
	"sync/atomic"

	"gorm.io/gorm"

	"qmediasync/internal/baidupan"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	v115open "qmediasync/internal/v115/openapi"
)

const (
	UploadPhasePending            = "pending"
	UploadPhaseCheckingRemote     = "checking_remote"
	UploadPhaseRapidWaiting       = "rapid_waiting"
	UploadPhaseMultipartUploading = "multipart_uploading"
	UploadPhaseCompleting         = "completing"
	UploadPhaseCompleted          = "completed"
	UploadPhaseRapidUploaded      = "rapid_uploaded"
	UploadPhaseRemoteExists       = "remote_exists"
	UploadPhaseSkipped            = "skipped"
	UploadPhaseFailed             = "failed"
	UploadPhaseCancelled          = "cancelled"
)

const (
	uploadPhasePending            = UploadPhasePending
	uploadPhaseCheckingRemote     = UploadPhaseCheckingRemote
	uploadPhaseRapidWaiting       = UploadPhaseRapidWaiting
	uploadPhaseMultipartUploading = UploadPhaseMultipartUploading
	uploadPhaseCompleting         = UploadPhaseCompleting
	uploadPhaseCompleted          = UploadPhaseCompleted
	uploadPhaseRapidUploaded      = UploadPhaseRapidUploaded
	uploadPhaseRemoteExists       = UploadPhaseRemoteExists
	uploadPhaseSkipped            = UploadPhaseSkipped
	uploadPhaseFailed             = UploadPhaseFailed
	uploadPhaseCancelled          = UploadPhaseCancelled
)

// Upload115LocalFileInfo 保存 115 上传前计算好的本地文件摘要与签名信息。
type Upload115LocalFileInfo struct {
	FileName       string
	FileSize       int64
	LocalMtime     int64
	LocalSignature string
	FileSha1       string
	Preid          string
}

// Upload115TaskResult 保存单次 115 上传执行完成后的远端结果与进度摘要。
type Upload115TaskResult struct {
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

type upload115LocalFileInfo = Upload115LocalFileInfo
type upload115TaskResult = Upload115TaskResult

type upload115Runner interface {
	Upload(context.Context, *DbUploadTask, *v115open.OpenClient) (Upload115TaskResult, error)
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

// Get115FileDetailByCid 查询 115 文件详情，保留测试替身入口供 internal/transfer 复用。
func Get115FileDetailByCid(ctx context.Context, client *v115open.OpenClient, fileID string) (*v115open.FileDetail, error) {
	return get115FileDetailByCid(ctx, client, fileID)
}

// Upload115MultipartWithResult 执行 115 OSS 分片上传，保留测试替身入口供 internal/transfer 复用。
func Upload115MultipartWithResult(ctx context.Context, client *v115open.OpenClient, input v115open.UploadMultipartInput) (v115open.OSSMultipartUploadResult, error) {
	return upload115MultipartWithResult(ctx, client, input)
}

func setUpload115RunnerForTesting(t testingCleanup, runner upload115Runner) {
	oldRunner := currentUpload115Runner
	currentUpload115Runner = runner
	t.Cleanup(func() {
		currentUpload115Runner = oldRunner
	})
}

func (runner open115UploadRunner) Upload(ctx context.Context, task *DbUploadTask, client *v115open.OpenClient) (Upload115TaskResult, error) {
	if hooks := getTransferHooks(); hooks != nil && hooks.ExecuteUpload115 != nil {
		return hooks.ExecuteUpload115(ctx, task, client)
	}
	return Upload115TaskResult{}, errors.New("115 上传执行器尚未初始化")
}

func (runner open115UploadRunner) uploadMultipart(
	ctx context.Context,
	task *DbUploadTask,
	client *v115open.OpenClient,
	session *UploadSession,
	info Upload115LocalFileInfo,
) (Upload115TaskResult, error) {
	if hooks := getTransferHooks(); hooks != nil && hooks.Upload115Multipart != nil {
		return hooks.Upload115Multipart(ctx, task, client, session, info)
	}
	return Upload115TaskResult{}, errors.New("115 分片上传执行器尚未初始化")
}

// ApplyUpload115TaskResult 将 115 上传执行结果回填到上传任务实体及展示字段。
func (task *DbUploadTask) ApplyUpload115TaskResult(result Upload115TaskResult) {
	task.applyUpload115TaskResult(result)
}

func (task *DbUploadTask) applyUpload115TaskResult(result Upload115TaskResult) {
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

// InvokeDirectoryUploadPureUploadCleanupHook 尝试调用已注册的纯上传源文件清理钩子。
func InvokeDirectoryUploadPureUploadCleanupHook(task *DbUploadTask, rule *DirectoryUploadRule) (handled bool, err error) {
	if box := directoryUploadPureUploadCleanupHook.Load(); box != nil && box.fn != nil {
		return true, box.fn(task, rule)
	}
	return false, nil
}

// HydrateUploadTaskQueueFields 为上传任务列表批量补齐会话进度和阶段展示字段。
func HydrateUploadTaskQueueFields(tasks []*DbUploadTask) {
	hydrateUploadTaskQueueFields(tasks)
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

// ApplyUploadQueueDisplayFields 根据上传任务及最新会话状态计算队列展示进度与阶段。
func (task *DbUploadTask) ApplyUploadQueueDisplayFields(session *UploadSession) {
	task.applyUploadQueueDisplayFields(session)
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
		return UploadPhaseRapidWaiting
	case UploadSessionStatusMultipart:
		return UploadPhaseMultipartUploading
	case UploadSessionStatusCompleting:
		return UploadPhaseCompleting
	case UploadSessionStatusCompleted:
		return UploadPhaseCompleted
	case UploadSessionStatusFailed:
		return UploadPhaseFailed
	case UploadSessionStatusAborted:
		return UploadPhaseFailed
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
		return UploadPhasePending
	case UploadStatusUploading:
		return "uploading"
	case UploadStatusRemoteCompletedPendingFinalize:
		return "remote_completed_pending_finalize"
	case UploadStatusRemoteCompletedFinalizing:
		return "remote_completed_finalizing"
	case UploadStatusCompleted:
		switch task.UploadResult {
		case UploadResultRapidUpload:
			return UploadPhaseRapidUploaded
		case UploadResultRemoteExists:
			return UploadPhaseRemoteExists
		case UploadResultSkippedAfterRapidWait:
			return UploadPhaseSkipped
		default:
			return UploadPhaseCompleted
		}
	case UploadStatusFailed:
		return UploadPhaseFailed
	case UploadStatusCancelled:
		return UploadPhaseCancelled
	default:
		return ""
	}
}

// EnqueueStrmGenerationAfterUpload 根据上传完成结果创建 STRM 生成任务（委托 internal/transfer 执行）。
func (task *DbUploadTask) EnqueueStrmGenerationAfterUpload() error {
	return task.enqueueStrmGenerationAfterUpload(context.Background())
}

// EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed 创建 STRM 任务并更新目录监控处理账本（委托 internal/transfer 执行）。
func (task *DbUploadTask) EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed() error {
	return task.enqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(context.Background())
}

func (task *DbUploadTask) enqueueStrmGenerationAfterUpload(ctx context.Context) error {
	if hooks := getTransferHooks(); hooks != nil && hooks.EnqueueStrmGenerationAfterUpload != nil {
		return hooks.EnqueueStrmGenerationAfterUpload(ctx, task)
	}
	return errors.New("上传后 STRM 生成执行器尚未初始化")
}

func (task *DbUploadTask) prepareStrmGenerationAfterUpload(ctx context.Context) (*StrmGenerationTask, error) {
	if hooks := getTransferHooks(); hooks != nil && hooks.PrepareStrmGenerationAfterUpload != nil {
		return hooks.PrepareStrmGenerationAfterUpload(ctx, task)
	}
	return nil, errors.New("上传后 STRM 生成执行器尚未初始化")
}

func (task *DbUploadTask) prepare115UploadSession(info Upload115LocalFileInfo) (*UploadSession, error) {
	if hooks := getTransferHooks(); hooks != nil && hooks.Prepare115UploadSession != nil {
		return hooks.Prepare115UploadSession(task, info)
	}
	return nil, errors.New("115 上传执行器尚未初始化")
}

func (task *DbUploadTask) enqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(ctx context.Context) error {
	if hooks := getTransferHooks(); hooks != nil && hooks.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed != nil {
		return hooks.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(ctx, task)
	}
	return errors.New("上传后 STRM 生成执行器尚未初始化")
}

func (task *DbUploadTask) markDirectoryUploadProcessedAfterUploadComplete() error {
	if hooks := getTransferHooks(); hooks != nil && hooks.MarkDirectoryUploadProcessedAfterUploadComplete != nil {
		return hooks.MarkDirectoryUploadProcessedAfterUploadComplete(task)
	}
	return nil
}

func (task *DbUploadTask) markDirectoryUploadProcessedAfterStrm() error {
	return task.markDirectoryUploadProcessedAfterStrmWithDB(db.Db)
}

func (task *DbUploadTask) markDirectoryUploadProcessedAfterStrmWithDB(tx *gorm.DB) error {
	if hooks := getTransferHooks(); hooks != nil && hooks.MarkDirectoryUploadProcessedAfterStrmWithDB != nil {
		return hooks.MarkDirectoryUploadProcessedAfterStrmWithDB(tx, task)
	}
	return nil
}

// 以下导出纯数据持久化原语供 internal/transfer 调用，避免重复实现 SQL 状态机。

// PublishUploadQueueChanged 广播上传队列变更事件。
func PublishUploadQueueChanged(task *DbUploadTask, reason string) {
	publishUploadQueueChanged(task, reason)
}

// ClaimPendingUpload 原子抢占一条待上传任务。
func (task *DbUploadTask) ClaimPendingUpload(ctx context.Context) (bool, error) {
	return task.claimPendingUpload(ctx)
}

// ClaimRemoteCompletedFinalize 原子抢占一条远端已完成待收尾的上传任务。
func (task *DbUploadTask) ClaimRemoteCompletedFinalize(ctx context.Context) (bool, error) {
	return task.claimRemoteCompletedFinalize(ctx)
}

// RevertRemoteCompletedFinalizing 将收尾失败的任务回退为待收尾状态。
func (task *DbUploadTask) RevertRemoteCompletedFinalizing(err error) error {
	return task.revertRemoteCompletedFinalizing(err)
}

// CompleteUpload 持久化上传任务完成状态、清理上传会话并广播队列事件。
func (task *DbUploadTask) CompleteUpload() error {
	return task.complete()
}

// CancelWithError 持久化取消状态及原因、清理上传会话并广播队列事件。
func (task *DbUploadTask) CancelWithError(err error) {
	task.cancelWithError(err)
}

// GetAccountContext 按任务 AccountId 加载并缓存账号实体，失败时标记任务失败。
func (task *DbUploadTask) GetAccountContext(ctx context.Context) *Account {
	return task.getAccount(ctx)
}

// ValidateDirectoryMonitorSourceFingerprint 校验目录监控源文件签名及真实路径边界。
func (task *DbUploadTask) ValidateDirectoryMonitorSourceFingerprint() error {
	return task.validateDirectoryMonitorSourceFingerprint()
}

// ApplyBaiduUploadResponse 回填百度网盘创建文件响应中的远端身份与修改时间。
func (task *DbUploadTask) ApplyBaiduUploadResponse(response *baidupan.UploadResult) (int64, bool) {
	return task.applyBaiduUploadResponse(response)
}

// BaiduUploadMtime 返回本轮百度上传确认的远端修改时间（仅供即时 STRM 收尾）。
func (task *DbUploadTask) BaiduUploadMtime() int64 {
	if task == nil {
		return 0
	}
	return task.baiduUploadMtime
}

// SetBaiduUploadMtime 设置本轮百度上传确认的远端修改时间。
func (task *DbUploadTask) SetBaiduUploadMtime(mtime int64) {
	if task == nil {
		return
	}
	task.baiduUploadMtime = mtime
}

// UploadSettings 返回任务关联的上传设置快照。
func (task *DbUploadTask) UploadSettings() *SettingThreadAndRapidWait {
	if task == nil {
		return nil
	}
	return task.uploadSettings
}

// SetUploadSettings 绑定任务本次执行使用的上传设置快照。
func (task *DbUploadTask) SetUploadSettings(settings *SettingThreadAndRapidWait) {
	if task == nil {
		return
	}
	task.uploadSettings = settings
}

// RevertCancelledUploadTask 在队列关闭取消时将上传中或失败任务还原为待上传状态并保留断点进度。
func (task *DbUploadTask) RevertCancelledUploadTask() {
	if task == nil || (task.Status != UploadStatusUploading && task.Status != UploadStatusFailed) {
		return
	}
	result := db.Db.Model(&DbUploadTask{}).
		Where("id = ? AND status IN ? AND started_at = ?", task.ID, []UploadStatus{UploadStatusUploading, UploadStatusFailed}, task.StartTime).
		Updates(map[string]any{"status": UploadStatusPending, "started_at": 0, "ended_at": 0, "error_message": ""})
	if result.Error != nil {
		helpers.AppLogger.Errorf("保留取消上传的待办失败：%v", result.Error)
		return
	}
	if result.RowsAffected != 0 {
		task.Status, task.StartTime, task.EndTime, task.Error = UploadStatusPending, 0, 0, ""
		publishUploadQueueChanged(task, "status_changed")
	}
}

// RetryFailedUploadTasksContext 在给定上下文内重试失败的上传任务。
func RetryFailedUploadTasksContext(ctx context.Context, maxRetry int) error {
	return retryFailedUploadTasks(ctx, maxRetry)
}

// CountPendingUploadTasks 统计待上传与待收尾任务总数。
func CountPendingUploadTasks(ctx context.Context) (int64, error) {
	var total int64
	statuses := []UploadStatus{UploadStatusPending, UploadStatusRemoteCompletedPendingFinalize}
	err := db.Db.WithContext(ctx).Model(&DbUploadTask{}).Where("status IN ?", statuses).Count(&total).Error
	return total, err
}

// FindPendingUploadTasks 按 ID 升序查询待上传与待收尾候选任务并补齐展示字段。
func FindPendingUploadTasks(ctx context.Context, limit int, excluded []uint) ([]*DbUploadTask, error) {
	var tasks []*DbUploadTask
	statuses := []UploadStatus{UploadStatusPending, UploadStatusRemoteCompletedPendingFinalize}
	query := db.Db.WithContext(ctx).Model(&DbUploadTask{}).Where("status IN ?", statuses)
	if len(excluded) > 0 {
		query = query.Where("id NOT IN ?", excluded)
	}
	if err := query.Order("id ASC").Limit(limit).Find(&tasks).Error; err != nil {
		return nil, err
	}
	hydrateUploadTaskQueueFields(tasks)
	return tasks, nil
}

// GetAccountByIDContext 在指定上下文中按账号 ID 读取账号记录。
func GetAccountByIDContext(ctx context.Context, accountID uint) (*Account, error) {
	return getAccountByIDWithDB(db.Db.WithContext(ctx), accountID)
}

// GetUploadSessionByUploadTaskIDContext 在指定上下文中按上传任务 ID 读取上传会话。
func GetUploadSessionByUploadTaskIDContext(ctx context.Context, taskID uint) (*UploadSession, error) {
	return getUploadSessionByUploadTaskIDWithDB(db.Db.WithContext(ctx), taskID)
}
