package models

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/baidupan"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/openlist"
	"qmediasync/internal/realtime"

	"gorm.io/gorm"
)

// UploadStatus 上传状态
type UploadStatus int

const (
	UploadStatusPending                        UploadStatus = iota // 等待中
	UploadStatusUploading                                          // 上传中
	UploadStatusCompleted                                          // 已完成
	UploadStatusFailed                                             // 失败
	UploadStatusCancelled                                          // 已取消
	UploadStatusRemoteCompletedPendingFinalize UploadStatus = 5    // 远端已完成，等待本地收尾
	UploadStatusRemoteCompletedFinalizing      UploadStatus = 6    // 远端已完成，正在本地收尾
	UploadStatusAll                                         = -1   // 所有状态
)

type UploadSource string

const (
	UploadSourceStrm             UploadSource = "strm_sync"
	UploadSourceScrape           UploadSource = "scrape_organize"
	UploadSourceDirectoryMonitor UploadSource = "directory_monitor"
)

// UploadResult 是上传任务的最终结果类型。
type UploadResult string

const (
	UploadResultUnknown               UploadResult = "unknown"
	UploadResultRapidUpload           UploadResult = "rapid_upload"
	UploadResultMultipartUploaded     UploadResult = "multipart_uploaded"
	UploadResultRemoteExists          UploadResult = "remote_exists"
	UploadResultSkippedAfterRapidWait UploadResult = "skipped_after_rapid_wait"
)

// UploadSourceCleanupStatus 是目录监控上传后的源文件清理状态。
type UploadSourceCleanupStatus string

const (
	UploadSourceCleanupStatusNone      UploadSourceCleanupStatus = "none"
	UploadSourceCleanupStatusPending   UploadSourceCleanupStatus = "pending"
	UploadSourceCleanupStatusCompleted UploadSourceCleanupStatus = "completed"
	UploadSourceCleanupStatusFailed    UploadSourceCleanupStatus = "failed"
)

const (
	uploadProgressBroadcastInterval        = time.Second
	uploadProgressBroadcastThrottleTTL     = 30 * time.Minute
	uploadProgressBroadcastCleanupInterval = 5 * time.Minute
)

type DbUploadTask struct {
	BaseModel
	Source                UploadSource              `json:"source"` // 上传来源存储值，展示文案由前端映射
	AccountId             uint                      `json:"account_id"`
	SyncFileId            uint                      `json:"sync_file_id"`                                                                    // 同步文件 ID
	ScrapeMediaFileId     uint                      `json:"scrape_media_file_id"`                                                            // 刮削文件 ID
	SyncPathId            uint                      `json:"sync_path_id" gorm:"index"`                                                       // 同步目录 ID
	DirectoryUploadRuleId *uint                     `json:"directory_upload_rule_id,omitempty" gorm:"column:directory_upload_rule_id;index"` // 所属目录监控规则 ID（独立/绑定均记录）
	SourceType            SourceType                `json:"source_type"`                                                                     // 任务来源类型
	LocalFullPath         string                    `json:"local_full_path" gorm:"index:idx_local_full_path"`                                // 本地完整文件路径，包含文件名
	RelativePath          string                    `json:"relative_path" gorm:"type:text;size:1024"`                                        // 目录监控源文件相对路径
	SourceFingerprint     string                    `json:"source_fingerprint" gorm:"size:128;index"`                                        // 目录监控源文件签名
	RemoteFileId          string                    `json:"remote_file_id" gorm:"index:idx_remote_file_id"`                                  // 上传完成后远端返回的稳定文件 ID
	RemoteFullPath        string                    `json:"remote_full_path" gorm:"index:idx_remote_full_path"`                              // 创建任务时确定的远端完整目标路径
	RemotePathId          string                    `json:"remote_path_id" gorm:"column:remote_parent_id"`                                   // 远端父目录 ID，仅来源实际提供时填写
	RemotePickCode        string                    `json:"remote_pick_code" gorm:"size:128"`                                                // 115 上传完成后返回的 PickCode
	RemoteSha1            string                    `json:"remote_sha1"`                                                                     // 远端明确返回的 SHA1
	RemoteMd5             string                    `json:"remote_md5"`                                                                      // 远端明确返回的 MD5
	ReplacedRemoteFileId  string                    `json:"replaced_remote_file_id" gorm:"size:128"`                                         // 覆盖上传成功删除的旧远端文件 ID
	FileName              string                    `json:"file_name"`                                                                       // 要上传的文件名
	Status                UploadStatus              `json:"status" gorm:"index:idx_status_new"`                                              // 任务状态
	FileSize              int64                     `json:"file_size"`                                                                       // 文件大小
	LocalMtime            int64                     `json:"local_mtime" gorm:"default:0"`                                                    // 本地源文件修改时间，用于源文件清理前校验
	LocalMtimeNs          int64                     `json:"local_mtime_ns" gorm:"default:0"`                                                 // 本地源文件纳秒级修改时间
	UploadedBytes         int64                     `json:"uploaded_bytes" gorm:"default:0"`                                                 // 已上传字节数
	UploadResult          UploadResult              `json:"upload_result" gorm:"size:32;default:unknown"`                                    // 上传结果
	ResumeState           UploadResumeState         `json:"resume_state" gorm:"size:32;default:none"`                                        // 断点续传状态
	RapidWaitAttempts     int                       `json:"rapid_wait_attempts" gorm:"default:0"`                                            // 秒传等待已尝试次数
	RapidWaitUntil        int64                     `json:"rapid_wait_until" gorm:"default:0"`                                               // 秒传等待截止时间
	Error                 string                    `json:"error" gorm:"column:error_message"`                                               // 错误信息
	StartTime             int64                     `json:"start_time" gorm:"column:started_at"`                                             // 开始时间
	EndTime               int64                     `json:"end_time" gorm:"column:ended_at"`                                                 // 结束时间
	RetryCount            int                       `json:"retry_count" gorm:"default:0"`                                                    // 已重试次数
	LastRetryTime         int64                     `json:"last_retry_time" gorm:"column:last_retried_at;default:0"`                         // 最近重试时间
	SourceCleanupStatus   UploadSourceCleanupStatus `json:"source_cleanup_status" gorm:"size:32;default:none"`                               // 源文件清理状态
	SourceCleanupError    string                    `json:"source_cleanup_error" gorm:"type:text"`                                           // 源文件清理错误
	SourceDeletedAt       int64                     `json:"source_deleted_at" gorm:"default:0"`                                              // 源文件删除时间
	IsSeasonOrTvshowFile  bool                      `json:"is_season_or_tvshow_file"`                                                        // 是否是剧集或电视剧文件
	SyncFile              *SyncFile                 `json:"-" gorm:"-"`                                                                      // 同步文件
	ScrapeMediaFile       *ScrapeMediaFile          `json:"-" gorm:"-"`                                                                      // 刮削文件
	Account               *Account                  `json:"-" gorm:"-"`                                                                      // 账户
	UploadPhase           string                    `json:"upload_phase" gorm:"-"`                                                           // 上传阶段，仅用于队列展示
	UploadSpeedBytes      int64                     `json:"upload_speed_bytes" gorm:"-"`                                                     // 上传速度，仅用于队列展示
	ProgressPercent       float64                   `json:"progress_percent" gorm:"-"`                                                       // 上传进度，仅用于队列展示
	TotalParts            int                       `json:"total_parts" gorm:"-"`                                                            // 总分片数，仅用于队列展示
	UploadedParts         int                       `json:"uploaded_parts" gorm:"-"`                                                         // 已上传分片数，仅用于队列展示
	uploadSettings        *SettingThreadAndRapidWait
	baiduUploadMtime      int64 // 本轮百度创建文件响应确认的远端修改时间，仅供即时 STRM 收尾
}

func (DbUploadTask) TableName() string {
	return "upload_tasks"
}

// String 返回状态的字符串表示
func (s UploadStatus) String() string {
	switch s {
	case UploadStatusPending:
		return "pending"
	case UploadStatusUploading:
		return "uploading"
	case UploadStatusCompleted:
		return "completed"
	case UploadStatusFailed:
		return "failed"
	case UploadStatusCancelled:
		return "cancelled"
	case UploadStatusRemoteCompletedPendingFinalize:
		return "remote_completed_pending_finalize"
	case UploadStatusRemoteCompletedFinalizing:
		return "remote_completed_finalizing"
	default:
		return "unknown"
	}
}

func activeUploadTaskStatuses() []UploadStatus {
	return []UploadStatus{
		UploadStatusPending,
		UploadStatusUploading,
		UploadStatusRemoteCompletedPendingFinalize,
		UploadStatusRemoteCompletedFinalizing,
	}
}

func terminalUploadTaskStatuses() []UploadStatus {
	return []UploadStatus{
		UploadStatusCompleted,
		UploadStatusFailed,
		UploadStatusCancelled,
	}
}

func cleanupUploadSessionForTask(conn *gorm.DB, uploadTaskID uint) {
	if conn == nil || uploadTaskID == 0 || !conn.Migrator().HasTable(&UploadSession{}) {
		return
	}
	if err := conn.Where("upload_task_id = ?", uploadTaskID).Delete(&UploadSession{}).Error; err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("[上传] 清理上传会话失败：task_id=%d err=%v", uploadTaskID, err)
	}
}

var errActiveUploadTaskExists = errors.New("存在相同目标的活跃上传任务")

func activeUploadTaskExistsError(task *DbUploadTask) error {
	if task == nil {
		return errActiveUploadTaskExists
	}
	switch task.Status {
	case UploadStatusPending:
		return errors.New("任务已存在，状态为待上传")
	case UploadStatusUploading:
		return errors.New("任务已存在，状态为上传中")
	case UploadStatusRemoteCompletedPendingFinalize:
		return errors.New("任务已存在，状态为远端已完成待收尾")
	case UploadStatusRemoteCompletedFinalizing:
		return errors.New("任务已存在，状态为远端已完成收尾中")
	default:
		return errActiveUploadTaskExists
	}
}

func isActiveUploadTaskUniqueConstraintError(err error) bool {
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "idx_upload_tasks_active_target") ||
		strings.Contains(message, activeUploadTaskUniqueIndexName) ||
		strings.Contains(message, "unique constraint failed: upload_tasks.source, upload_tasks.source_type, upload_tasks.account_id, upload_tasks.remote_full_path") ||
		strings.Contains(message, "unique constraint failed: db_upload_tasks.source, db_upload_tasks.source_type, db_upload_tasks.account_id, db_upload_tasks.remote_full_path")
}

// CanRetry 判断上传任务是否还能重试
func (task *DbUploadTask) CanRetry(maxRetry int) bool {
	return task != nil && task.Status == UploadStatusFailed && task.RetryCount < maxRetry
}

var uploadQueueProgressBroadcast = struct {
	sync.Mutex
	lastAt      map[uint]time.Time
	lastCleanup time.Time
}{
	lastAt: make(map[uint]time.Time),
}

func publishUploadQueueChanged(task *DbUploadTask, reason string) {
	payload := realtime.QueueChangedPayload{Reason: reason}
	if task != nil {
		if reason == "progress" && shouldThrottleUploadProgressBroadcast(task.ID) {
			return
		}
		task.applyUploadQueueDisplayFields(nil)
		payload.TaskID = task.ID
		payload.Status = int(task.Status)
		payload.Source = string(task.Source)
		payload.UploadedBytes = task.UploadedBytes
		payload.FileSize = task.FileSize
		payload.ProgressPercent = task.ProgressPercent
		payload.UploadSpeedBytes = task.UploadSpeedBytes
		payload.UploadPhase = task.UploadPhase
		payload.UploadResult = string(task.UploadResult)
		payload.ResumeState = string(task.ResumeState)
		payload.RapidWaitUntil = task.RapidWaitUntil
		payload.TotalParts = task.TotalParts
		payload.UploadedParts = task.UploadedParts
		if task.Source == UploadSourceDirectoryMonitor {
			payload.SourceCleanupStatus = string(task.SourceCleanupStatus)
			cleanupError := task.SourceCleanupError
			payload.SourceCleanupError = &cleanupError
			payload.SourceDeletedAt = task.SourceDeletedAt
		}
	}
	if reason == "progress" {
		realtime.TryBroadcastEvent(realtime.EventUploadQueueChanged, payload)
		return
	}
	realtime.BroadcastQueueChanged(realtime.EventUploadQueueChanged, payload)
}

func shouldThrottleUploadProgressBroadcast(taskID uint) bool {
	if taskID == 0 {
		return false
	}
	now := time.Now()
	uploadQueueProgressBroadcast.Lock()
	defer uploadQueueProgressBroadcast.Unlock()
	pruneUploadProgressThrottleLocked(now)
	lastAt := uploadQueueProgressBroadcast.lastAt[taskID]
	if !lastAt.IsZero() && now.Sub(lastAt) < uploadProgressBroadcastInterval {
		return true
	}
	uploadQueueProgressBroadcast.lastAt[taskID] = now
	return false
}

func pruneUploadProgressThrottleLocked(now time.Time) {
	if !uploadQueueProgressBroadcast.lastCleanup.IsZero() &&
		now.Sub(uploadQueueProgressBroadcast.lastCleanup) < uploadProgressBroadcastCleanupInterval {
		return
	}
	cutoff := now.Add(-uploadProgressBroadcastThrottleTTL)
	for taskID, lastAt := range uploadQueueProgressBroadcast.lastAt {
		if lastAt.Before(cutoff) {
			delete(uploadQueueProgressBroadcast.lastAt, taskID)
		}
	}
	uploadQueueProgressBroadcast.lastCleanup = now
}

func clearUploadProgressThrottle(taskID uint) {
	if taskID == 0 {
		return
	}
	uploadQueueProgressBroadcast.Lock()
	delete(uploadQueueProgressBroadcast.lastAt, taskID)
	uploadQueueProgressBroadcast.Unlock()
}

func clearAllUploadProgressThrottle() {
	uploadQueueProgressBroadcast.Lock()
	uploadQueueProgressBroadcast.lastAt = make(map[uint]time.Time)
	uploadQueueProgressBroadcast.lastCleanup = time.Time{}
	uploadQueueProgressBroadcast.Unlock()
}

// PrepareUploadRetry 将上传失败任务重新放回等待中
func (task *DbUploadTask) PrepareUploadRetry(maxRetry int) {
	if !task.CanRetry(maxRetry) {
		return
	}
	task.Status = UploadStatusPending
	task.Error = ""
	task.RetryCount++
	task.LastRetryTime = time.Now().Unix()
}

func (task *DbUploadTask) Complete() {
	if err := task.complete(); err != nil {
		helpers.AppLogger.Warnf("[上传] 标记为已完成失败：%s", err.Error())
	}
}

func (task *DbUploadTask) complete() error {
	// 标记为已完成
	task.Status = UploadStatusCompleted
	task.EndTime = time.Now().Unix()
	err := db.Db.Save(task).Error
	if err != nil {
		return err
	}
	cleanupUploadSessionForTask(db.Db, task.ID)
	clearUploadProgressThrottle(task.ID)
	publishUploadQueueChanged(task, "status_changed")
	return nil
}

func (task *DbUploadTask) MarkRemoteCompletedPendingFinalize() error {
	if task == nil {
		return errors.New("上传任务为空")
	}
	task.Status = UploadStatusRemoteCompletedPendingFinalize
	task.EndTime = time.Now().Unix()
	if err := db.Db.Save(task).Error; err != nil {
		helpers.AppLogger.Warnf("[上传] 持久化远端完成待收尾状态失败：%s", err.Error())
		return err
	}
	publishUploadQueueChanged(task, "status_changed")
	return nil
}

func (task *DbUploadTask) claimRemoteCompletedFinalize(ctx context.Context) (bool, error) {
	if task == nil {
		return false, errors.New("上传任务为空")
	}
	result := db.Db.WithContext(ctx).Model(&DbUploadTask{}).
		Where("id = ? AND status = ?", task.ID, UploadStatusRemoteCompletedPendingFinalize).
		Updates(map[string]any{
			"status":        UploadStatusRemoteCompletedFinalizing,
			"error_message": "",
		})
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected == 0 {
		return false, nil
	}
	task.Status = UploadStatusRemoteCompletedFinalizing
	task.Error = ""
	publishUploadQueueChanged(task, "status_changed")
	return true, nil
}

func (task *DbUploadTask) revertRemoteCompletedFinalizing(err error) error {
	if task == nil {
		return errors.New("上传任务为空")
	}
	updateData := map[string]any{
		"status": UploadStatusRemoteCompletedPendingFinalize,
	}
	if err != nil {
		updateData["error_message"] = err.Error()
	}
	result := db.Db.Model(&DbUploadTask{}).
		Where("id = ? AND status = ?", task.ID, UploadStatusRemoteCompletedFinalizing).
		Updates(updateData)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return nil
	}
	task.Status = UploadStatusRemoteCompletedPendingFinalize
	if err != nil {
		task.Error = err.Error()
	}
	publishUploadQueueChanged(task, "status_changed")
	return nil
}

func (task *DbUploadTask) Fail(err error) {
	var secrets []string
	if task.Account != nil {
		secrets = []string{task.Account.Token, task.Account.RefreshToken, task.Account.Password}
	}
	logf := helpers.AppLogger.Errorf
	result := "失败"
	if errors.Is(err, context.Canceled) {
		logf = helpers.AppLogger.Debugf
		result = "已取消"
	}
	logf("[上传] 本次上传%s：task_id=%d，账号=%d，文件=%q，原因=%q，错误类型=%T", result, task.ID, task.AccountId, task.FileName, helpers.SafeLogError(err, secrets...), err)
	// 标记为失败
	task.Status = UploadStatusFailed
	task.EndTime = time.Now().Unix()
	task.Error = err.Error()
	err = db.Db.Save(task).Error
	if err != nil {
		helpers.AppLogger.Warnf("[上传] 标记为失败失败：%s", err.Error())
		return
	}
	clearUploadProgressThrottle(task.ID)
	publishUploadQueueChanged(task, "status_changed")
}

func (task *DbUploadTask) Cancel() {
	// 标记为已取消
	task.Status = UploadStatusCancelled
	task.EndTime = time.Now().Unix()
	err := db.Db.Save(task).Error
	if err != nil {
		helpers.AppLogger.Warnf("[上传] 标记为已取消失败：%s", err.Error())
		return
	}
	cleanupUploadSessionForTask(db.Db, task.ID)
	clearUploadProgressThrottle(task.ID)
	publishUploadQueueChanged(task, "status_changed")
}

func (task *DbUploadTask) cancelWithError(err error) {
	if err == nil {
		task.Cancel()
		return
	}
	task.Status = UploadStatusCancelled
	task.EndTime = time.Now().Unix()
	task.Error = err.Error()
	if saveErr := db.Db.Save(task).Error; saveErr != nil {
		helpers.AppLogger.Warnf("[上传] 标记为已取消失败：%s", saveErr.Error())
		return
	}
	cleanupUploadSessionForTask(db.Db, task.ID)
	clearUploadProgressThrottle(task.ID)
	publishUploadQueueChanged(task, "status_changed")
}

func (task *DbUploadTask) claimPendingUpload(ctx context.Context) (bool, error) {
	startTime := time.Now().Unix()
	result := db.Db.WithContext(ctx).Model(&DbUploadTask{}).
		Where("id = ? AND status = ?", task.ID, UploadStatusPending).
		Updates(map[string]any{
			"status":     UploadStatusUploading,
			"started_at": startTime,
		})
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected == 0 {
		return false, nil
	}
	task.Status = UploadStatusUploading
	task.StartTime = startTime
	publishUploadQueueChanged(task, "status_changed")
	return true, nil
}

func (task *DbUploadTask) GetAccount() *Account {
	return task.getAccount(context.Background())
}

func (task *DbUploadTask) getAccount(ctx context.Context) *Account {
	if task.Account != nil {
		return task.Account
	}
	// 通过 AccountId 查询账户，然后判断是什么来源
	account, err := getAccountByIDWithDB(db.Db.WithContext(ctx), task.AccountId)
	if err != nil {
		task.Fail(err)
		return nil
	}
	task.Account = account
	return account
}

// 执行上传
func (task *DbUploadTask) Upload() { task.UploadContext(context.Background()) }

// UploadContext 只由最终关闭取消，暂停期间已接受的上传继续。
func (task *DbUploadTask) UploadContext(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	if task == nil {
		return
	}
	settings := GetThreadSettingsSnapshot()
	task.uploadSettings = &settings
	if task.Status == UploadStatusRemoteCompletedPendingFinalize {
		if err := task.finalizeRemoteCompletedUploadWithClaim(ctx); err != nil {
			helpers.AppLogger.Warnf("[上传] 远端完成任务收尾失败：task_id=%d，原因=%q，错误类型=%T", task.ID, helpers.SafeLogError(err), err)
		}
		return
	}
	if task.Status != UploadStatusPending {
		return
	}
	claimed, err := task.claimPendingUpload(ctx)
	if err != nil {
		helpers.AppLogger.Warnf("[上传] 获取待上传任务失败：task_id=%d err=%v", task.ID, err)
		return
	}
	if !claimed {
		return
	}
	defer func() {
		if ctx.Err() == nil || (task.Status != UploadStatusUploading && task.Status != UploadStatusFailed) {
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
	}()
	if !helpers.PathExists(task.LocalFullPath) {
		task.Fail(fmt.Errorf("本地文件 %s 不存在", task.LocalFullPath))
		return
	}
	if err := task.validateDirectoryMonitorSourceFingerprint(); err != nil {
		task.cancelWithError(err)
		return
	}
	switch task.SourceType {
	case SourceType115:
		if !task.Upload115File(ctx) {
			return
		}
	case SourceTypeOpenList:
		if !task.UploadOpenListFile(ctx) {
			return
		}
	case SourceTypeLocal:
		if !task.UploadLocalFile() {
			return
		}
	case SourceTypeBaiduPan:
		if !task.UploadBaiduPanFile(ctx) {
			return
		}
	default:
		task.Fail(fmt.Errorf("未知的上传来源类型 %s", task.SourceType))
		return
	}
	if err := task.MarkRemoteCompletedPendingFinalize(); err != nil {
		return
	}
	if err := task.finalizeRemoteCompletedUploadWithClaim(ctx); err != nil {
		helpers.AppLogger.Warnf("[上传] 远端完成任务收尾失败：task_id=%d，原因=%q，错误类型=%T", task.ID, helpers.SafeLogError(err), err)
	}
}

func (task *DbUploadTask) finalizeRemoteCompletedUploadWithClaim(ctx context.Context) error {
	claimed, err := task.claimRemoteCompletedFinalize(ctx)
	if err != nil {
		return fmt.Errorf("抢占待收尾任务失败：%w", err)
	}
	if !claimed {
		return nil
	}
	if err := task.finalizeRemoteCompletedUpload(ctx); err != nil {
		if revertErr := task.revertRemoteCompletedFinalizing(err); revertErr != nil {
			return errors.Join(err, fmt.Errorf("恢复待收尾状态失败：%w", revertErr))
		}
		return err
	}
	return nil
}

func (task *DbUploadTask) finalizeRemoteCompletedUpload(ctx context.Context) error {
	if err := task.markDirectoryUploadProcessedAfterUploadComplete(); err != nil {
		return fmt.Errorf("标记目录监控源文件上传完成失败：%w", err)
	}
	if err := task.enqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(ctx); err != nil {
		return fmt.Errorf("创建 STRM 生成任务失败：%w", err)
	}
	// 如果是刮削类型，需要进行后续通知
	if task.Source == UploadSourceScrape {
		// 通知刮削整理完成
		scrapeMediaFile := GetScrapeMediaFileById(task.ScrapeMediaFileId)
		if scrapeMediaFile == nil {
			helpers.AppLogger.Errorf("刮削文件 %d 不存在", task.ScrapeMediaFileId)
		} else {
			scrapeMediaFile.RemoveTmpFiles(task)
		}
	}
	if err := task.complete(); err != nil {
		return fmt.Errorf("标记上传任务完成失败：%w", err)
	}
	return nil
}

func (task *DbUploadTask) validateDirectoryMonitorSourceFingerprint() error {
	if task == nil || task.Source != UploadSourceDirectoryMonitor {
		return nil
	}
	if strings.TrimSpace(task.SourceFingerprint) == "" {
		return errors.New("目录监控上传任务缺少源文件 fingerprint")
	}
	info, err := os.Stat(task.LocalFullPath)
	if err != nil {
		return fmt.Errorf("读取目录监控源文件信息失败：%w", err)
	}
	current := BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	if current != task.SourceFingerprint {
		return fmt.Errorf("目录监控源文件 fingerprint 不匹配：task=%s current=%s", task.SourceFingerprint, current)
	}
	if err := task.validateDirectoryMonitorRealPathBoundary(); err != nil {
		return err
	}
	return nil
}

func (task *DbUploadTask) validateDirectoryMonitorRealPathBoundary() error {
	rule, err := task.findDirectoryMonitorRuleForValidation()
	if err != nil {
		return err
	}
	if rule == nil {
		return nil
	}
	if err := ensureLocalPathWithinRoot(rule.MonitorPath, task.LocalFullPath); err != nil {
		return err
	}
	realRoot, err := filepath.EvalSymlinks(rule.MonitorPath)
	if err != nil {
		return fmt.Errorf("解析目录监控真实路径失败：%w", err)
	}
	realTarget, err := filepath.EvalSymlinks(task.LocalFullPath)
	if err != nil {
		return fmt.Errorf("解析目录监控源文件真实路径失败：%w", err)
	}
	if err := ensureLocalPathWithinRoot(realRoot, realTarget); err != nil {
		return fmt.Errorf("目录监控源文件真实路径越界：%s", realTarget)
	}
	return nil
}

func (task *DbUploadTask) findDirectoryMonitorRuleForValidation() (*DirectoryUploadRule, error) {
	if task.DirectoryUploadRuleId != nil && *task.DirectoryUploadRuleId > 0 {
		rule, err := GetDirectoryUploadRuleById(*task.DirectoryUploadRuleId)
		if err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, fmt.Errorf("读取目录监控规则失败：%w", err)
			}
		} else {
			return rule, nil
		}
	}
	var record DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&record).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
	} else if record.RuleId > 0 {
		rule, err := GetDirectoryUploadRuleById(record.RuleId)
		if err != nil {
			return nil, fmt.Errorf("读取目录监控规则失败：%w", err)
		}
		return rule, nil
	}

	if task.SyncPathId == 0 || task.AccountId == 0 {
		return nil, nil
	}
	if !db.Db.Migrator().HasTable(&DirectoryUploadRule{}) {
		return nil, nil
	}
	var rules []*DirectoryUploadRule
	if err := db.Db.Where("sync_path_id = ? AND account_id = ?", task.SyncPathId, task.AccountId).Find(&rules).Error; err != nil {
		return nil, err
	}
	var selected *DirectoryUploadRule
	selectedLen := -1
	for _, rule := range rules {
		if rule == nil {
			continue
		}
		if err := ensureLocalPathWithinRoot(rule.MonitorPath, task.LocalFullPath); err != nil {
			continue
		}
		cleanLen := len(filepath.Clean(rule.MonitorPath))
		if cleanLen > selectedLen {
			selected = rule
			selectedLen = cleanLen
		}
	}
	return selected, nil
}

func ensureLocalPathWithinRoot(rootPath string, targetPath string) error {
	rootPath = filepath.Clean(rootPath)
	targetPath = filepath.Clean(targetPath)
	rel, err := filepath.Rel(rootPath, targetPath)
	if err != nil {
		return fmt.Errorf("计算目录监控路径边界失败：%w", err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("目录监控源文件路径越界：%s", targetPath)
	}
	return nil
}

func (task *DbUploadTask) Upload115File(ctx context.Context) bool {
	// 检查账户是否存在
	account := task.getAccount(ctx)
	if account == nil {
		task.Fail(fmt.Errorf("账户 %d 不存在", task.AccountId))
		return false
	}
	// 上传文件
	client := account.Get115Client()
	if client == nil {
		task.Fail(fmt.Errorf("账户 %s 115 客户端不存在", account.Name))
		return false
	}
	result, err := currentUpload115Runner.Upload(ctx, task, client)
	if err != nil {
		task.Fail(fmt.Errorf("调用 115 上传 API 失败：%w", err))
		return false
	}
	task.applyUpload115TaskResult(result)
	if task.Source == UploadSourceStrm {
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

// 百度网盘上传文件
func (task *DbUploadTask) UploadBaiduPanFile(ctx context.Context) bool {
	// 检查账户是否存在
	account := task.getAccount(ctx)
	if account == nil {
		task.Fail(fmt.Errorf("账户 %d 不存在", task.AccountId))
		return false
	}
	// 上传文件
	client := account.GetBaiDuPanClient()
	if client == nil {
		task.Fail(fmt.Errorf("账户 %s 百度网盘客户端不存在", account.Name))
		return false
	}
	task.baiduUploadMtime = 0
	// 调用上传方法
	resp, err := client.Upload(ctx, task.LocalFullPath, task.RemoteFullPath)
	if err != nil {
		task.Fail(fmt.Errorf("百度网盘上传文件 %s 失败：%w", task.FileName, err))
		return false
	}
	if resp == nil {
		task.Fail(errors.New("百度网盘上传返回空响应"))
		return false
	}
	mtime, hasUsableMtime := task.applyBaiduUploadResponse(resp)
	if err := db.Db.Model(task).Updates(map[string]any{
		"remote_file_id": task.RemoteFileId,
		"remote_md5":     task.RemoteMd5,
	}).Error; err != nil {
		helpers.AppLogger.Warnf("[上传] 保存百度远端身份信息失败：%s", err.Error())
	}
	if task.Source == UploadSourceStrm && hasUsableMtime && mtime > 0 {
		t := time.Unix(mtime, 0)
		// 更新本地文件的修改时间
		err = os.Chtimes(task.LocalFullPath, t, t)
		if err != nil {
			task.Fail(fmt.Errorf("更新本地文件 %s 修改时间失败：%v", task.LocalFullPath, err))
			return false
		}
	}
	if hasUsableMtime {
		// 不持久化：收尾重试或进程重启时按完整路径补详情，避免把旧本地 mtime 当作远端值。
		task.baiduUploadMtime = mtime
	}
	return true
}

// applyBaiduUploadResponse 只保存百度创建文件响应明确返回的远端身份与正数修改时间。
// 响应字段均为可选值；缺失或零值时间保留已有身份，但不尝试同步本地修改时间。
func (task *DbUploadTask) applyBaiduUploadResponse(response *baidupan.UploadResult) (mtime int64, hasUsableMtime bool) {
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
	return int64(*response.Mtime), true
}

func (task *DbUploadTask) UploadOpenListFile(ctx context.Context) bool {
	// 检查账户是否存在
	account := task.getAccount(ctx)
	if account == nil {
		task.Fail(fmt.Errorf("账户 %d 不存在", task.AccountId))
		return false
	}
	// 上传文件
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
	if task.Source == UploadSourceStrm {
		// 查询文件详情
		detail, err := client.UploadFileDetailContext(ctx, task.RemoteFullPath)
		if err != nil {
			task.Fail(fmt.Errorf("OpenList 查询文件详情 %s 失败：%w", task.RemoteFullPath, err))
			return false
		}
		sha1, md5 := openlist.KnownHashes(detail.HashInfoMap)
		task.RemoteFileId = detail.ID
		task.RemoteSha1 = sha1
		task.RemoteMd5 = md5
		// 将 ISO 8601 格式的日期字符串转换为时间戳
		t, err := time.Parse(time.RFC3339, detail.Modified)
		if err != nil {
			helpers.AppLogger.Warnf("解析时间格式失败：%v, 时间字符串：%s", err, detail.Modified)
			return true
		}
		// 更新本地文件的修改时间
		err = os.Chtimes(task.LocalFullPath, t, t)
		if err != nil {
			task.Fail(fmt.Errorf("更新本地文件 %s 修改时间失败：%v", task.LocalFullPath, err))
			return false
		}
	}
	return true
}

func (task *DbUploadTask) UploadLocalFile() bool {
	err := helpers.CopyFile(task.LocalFullPath, task.RemoteFullPath)
	if err != nil {
		task.Fail(fmt.Errorf("本地文件 %s 复制到 %s 失败：%v", task.LocalFullPath, task.RemoteFullPath, err))
		return false
	}
	return true
}

// CheckCanUploadByLocalPath 检查本地路径是否没有同来源的活跃上传任务。
func CheckCanUploadByLocalPath(ctx context.Context, source UploadSource, localPath string) (bool, error) {
	var task struct{ ID uint }
	result := db.Db.WithContext(ctx).Model(&DbUploadTask{}).Select("id").
		Where("source = ? AND local_full_path = ? AND status IN ?", source, localPath, activeUploadTaskStatuses()).
		Limit(1).Find(&task)
	if result.Error != nil {
		return false, fmt.Errorf("检查本地路径上传任务失败：source=%s, local_path=%s: %w", source, localPath, result.Error)
	}
	return result.RowsAffected == 0, nil
}

const uploadTaskTargetSQL = `CASE WHEN source_type = '115' AND remote_parent_id IS NOT NULL AND remote_parent_id <> '' AND file_name IS NOT NULL AND file_name <> ''
	THEN 'id:' || remote_parent_id || '/' || file_name ELSE 'path:' || remote_full_path END`

const activeUploadTaskPredicateSQL = `remote_full_path IS NOT NULL AND remote_full_path <> '' AND status IN (0, 1, 5, 6)`

func (task *DbUploadTask) targetKey() string {
	if task.SourceType == SourceType115 && task.RemotePathId != "" && task.FileName != "" {
		return "id:" + task.RemotePathId + "/" + task.FileName
	}
	return "path:" + task.RemoteFullPath
}

// CheckUploadTaskExist 在同一来源和账号内按真实目标去重；115 优先使用已有父目录 ID 与原名。
func CheckUploadTaskExist(target *DbUploadTask) *DbUploadTask {
	var task *DbUploadTask
	query := db.Db.Model(&DbUploadTask{}).
		Where("source = ? AND source_type = ? AND account_id = ? AND "+uploadTaskTargetSQL+" = ?",
			target.Source, target.SourceType, target.AccountId, target.targetKey())
	if target.RemoteFullPath != "" {
		query = query.Where(activeUploadTaskPredicateSQL)
	} else {
		query = query.Where("status IN ?", activeUploadTaskStatuses())
	}
	err := query.First(&task).Error
	if err != nil {
		return nil
	}
	return task
}

// uploadRemoteParentID 只保留当前来源可确认的稳定父目录 ID。
// OpenList、百度和本地流程中的 ParentId 是路径型执行定位，不能写入 remote_path_id。
func uploadRemoteParentID(sourceType SourceType, parentID string) string {
	if sourceType != SourceType115 {
		return ""
	}
	return parentID
}

// replacedRemoteFileIDFromSyncFile 仅返回可审计的稳定旧文件 ID。
// SyncFile.FileId 在百度和 OpenList 中仍承担路径定位语义，不能直接写入上传任务。
func replacedRemoteFileIDFromSyncFile(file *SyncFile) string {
	if file == nil {
		return ""
	}
	switch file.SourceType {
	case SourceType115:
		if file.FileId != "" {
			return file.FileId
		}
		return file.RemoteObjectId
	case SourceTypeBaiduPan:
		return file.RemoteObjectId
	case SourceTypeOpenList:
		return file.RemoteObjectId
	default:
		return ""
	}
}

// AddDirectoryMonitorUploadTask 添加目录监控产生的上传任务。
func AddDirectoryMonitorUploadTask(task *DbUploadTask) error {
	if err := SaveDirectoryMonitorUploadTaskWithDB(db.Db, task); err != nil {
		return err
	}
	PublishUploadTaskCreated(task)
	return nil
}

// SaveDirectoryMonitorUploadTaskWithDB 在指定事务中保存目录监控上传任务。
func SaveDirectoryMonitorUploadTaskWithDB(tx *gorm.DB, task *DbUploadTask) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	if task == nil {
		return errors.New("上传任务为空")
	}
	task.Source = UploadSourceDirectoryMonitor
	if task.Status == 0 {
		task.Status = UploadStatusPending
	}
	if task.UploadResult == "" {
		task.UploadResult = UploadResultUnknown
	}
	if task.SourceCleanupStatus == "" {
		task.SourceCleanupStatus = UploadSourceCleanupStatusNone
	}
	return createUploadTaskWithDB(tx, task)
}

// createUploadTaskWithDB 创建上传任务，并将数据库层的活跃目标唯一约束转换为业务错误。
func createUploadTaskWithDB(tx *gorm.DB, task *DbUploadTask) error {
	if err := tx.Create(task).Error; err != nil {
		if isActiveUploadTaskUniqueConstraintError(err) {
			return errActiveUploadTaskExists
		}
		return err
	}
	return nil
}

// PublishUploadTaskCreated 发布上传任务创建事件。
func PublishUploadTaskCreated(task *DbUploadTask) {
	publishUploadQueueChanged(task, "created")
	signalGlobalUploadQueue()
}

// PublishUploadTaskChanged 发布上传任务局部变更事件。
func PublishUploadTaskChanged(task *DbUploadTask, reason string) {
	if strings.TrimSpace(reason) == "" {
		reason = "updated"
	}
	publishUploadQueueChanged(task, reason)
	signalGlobalUploadQueue()
}

// 添加 STRM 同步产生的上传任务
func AddUploadTaskFromSyncFile(file *SyncFile) error {
	remoteFullPath := remoteFullPath(file.RemoteDirPath, file.FileName)
	if file.SourceType == SourceType115 && file.RemoteDirPath != "" && file.FileName != "" {
		remoteFullPath = helpers.Join115RemotePath(file.RemoteDirPath, file.FileName)
	}
	// if file.SyncPath == nil {
	// 	file.SyncPath = GetSyncPathById(file.SyncPathId)
	// }
	// 插入新纪录
	task := &DbUploadTask{
		AccountId:      file.AccountId,
		SourceType:     file.SourceType,
		SyncFileId:     file.ID,
		SyncPathId:     file.SyncPathId,
		RemoteFullPath: remoteFullPath,
		FileName:       file.FileName,
		RemotePathId:   uploadRemoteParentID(file.SourceType, file.ParentId),
		LocalFullPath:  file.LocalFilePath,
		Source:         UploadSourceStrm,
		Status:         UploadStatusPending,
		FileSize:       file.FileSize,
	}
	if existing := CheckUploadTaskExist(task); existing != nil {
		return activeUploadTaskExistsError(existing)
	}
	if replacedRemoteFileID := replacedRemoteFileIDFromSyncFile(file); replacedRemoteFileID != "" {
		// 只有覆盖已有 SyncFile 的流程才会传入已存在的远端文件 ID；新上传任务不复用它。
		task.ReplacedRemoteFileId = replacedRemoteFileID
	}
	err := createUploadTaskWithDB(db.Db, task)
	if err != nil {
		if errors.Is(err, errActiveUploadTaskExists) {
			return activeUploadTaskExistsError(CheckUploadTaskExist(task))
		}
		helpers.AppLogger.Errorf("添加上传任务 %s => %s 失败：%s", file.LocalFilePath, remoteFullPath, err.Error())
		return err
	}
	helpers.AppLogger.Infof("添加上传任务 %s => %s 成功", file.LocalFilePath, remoteFullPath)
	publishUploadQueueChanged(task, "created")
	signalGlobalUploadQueue()
	return nil
}

// 添加刮削整理产生的上传任务
func AddUploadTaskFromMediaFile(mediaFile *ScrapeMediaFile, scrapePath *ScrapePath, fileName, localFullPath, remoteFullPath, remotePathId string, isSeasonOrTvshowFile bool) error {
	stat, err := os.Stat(localFullPath)
	if err != nil {
		helpers.AppLogger.Errorf("要上传的文件 %s 无法获取到文件信息，错误：%vs", localFullPath, err.Error())
		return err
	}
	size := stat.Size()
	// 插入新纪录
	task := &DbUploadTask{
		AccountId:            scrapePath.AccountId,
		ScrapeMediaFileId:    mediaFile.ID,
		SourceType:           scrapePath.SourceType,
		RemoteFullPath:       remoteFullPath,
		FileName:             fileName,
		RemotePathId:         uploadRemoteParentID(scrapePath.SourceType, remotePathId),
		LocalFullPath:        localFullPath,
		Source:               UploadSourceScrape,
		Status:               UploadStatusPending,
		FileSize:             size,
		IsSeasonOrTvshowFile: isSeasonOrTvshowFile,
	}
	if existing := CheckUploadTaskExist(task); existing != nil {
		return activeUploadTaskExistsError(existing)
	}
	derr := createUploadTaskWithDB(db.Db, task)
	if errors.Is(derr, errActiveUploadTaskExists) {
		return activeUploadTaskExistsError(CheckUploadTaskExist(task))
	}
	if derr == nil {
		publishUploadQueueChanged(task, "created")
		signalGlobalUploadQueue()
	}
	return derr
}

func GetPendingUploadTasks(limit int, excludedIDs ...uint) []*DbUploadTask {
	var tasks []*DbUploadTask
	query := db.Db.Model(&DbUploadTask{}).
		Where("status IN ?", []UploadStatus{UploadStatusPending, UploadStatusRemoteCompletedPendingFinalize})
	if len(excludedIDs) > 0 {
		query = query.Where("id NOT IN ?", excludedIDs)
	}
	if err := query.Limit(limit).Order("id ASC").Find(&tasks).Error; err != nil {
		helpers.AppLogger.Errorf("查询待上传任务失败：%v", err)
		return nil
	}
	return tasks
}

func GetUploadingCount(ctx context.Context) (int64, error) {
	var count int64
	err := db.Db.WithContext(ctx).Model(&DbUploadTask{}).
		Where("status IN ?", []UploadStatus{UploadStatusUploading, UploadStatusRemoteCompletedFinalizing}).
		Count(&count).Error
	return count, err
}

// 查询上传队列任务列表
func GetUploadTaskList(ctx context.Context, status UploadStatus, page, pageSize int) ([]*DbUploadTask, int64, error) {
	var tasks []*DbUploadTask
	var total int64
	tx := db.Db.WithContext(ctx).Model(&DbUploadTask{})
	if status >= 0 {
		tx.Where("status = ?", status)
	}
	err := tx.Count(&total).
		Limit(pageSize).
		Offset((page - 1) * pageSize).
		Order("id DESC").
		Find(&tasks).Error
	if err != nil {
		return nil, 0, err
	}
	hydrateUploadTaskQueueFields(tasks)
	return tasks, total, nil
}

func ClearPendingUploadTasks() error {
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		if tx.Migrator().HasTable(&UploadSession{}) {
			if err := tx.Where("upload_task_id IN (?)", tx.Model(&DbUploadTask{}).Select("id").Where("status = ?", UploadStatusPending)).
				Delete(&UploadSession{}).Error; err != nil {
				return err
			}
		}
		return tx.Model(&DbUploadTask{}).
			Where("status = ?", UploadStatusPending).
			Delete(&DbUploadTask{}).Error
	})
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("清除待上传任务失败：%v", err)
		}
		return err
	}
	clearAllUploadProgressThrottle()
	publishUploadQueueChanged(nil, "clear_pending")
	return nil
}

// ClearExpiredUploadTasksWithDB 删除指定截止时间之前的终态上传任务（跳过待清理源文件、待补发 STRM 与存在活跃 STRM 任务保护的记录），级联删除其上传会话并清理孤儿上传会话。
func ClearExpiredUploadTasksWithDB(conn *gorm.DB, cutoff int64) (tasksDeleted int64, sessionsDeleted int64, err error) {
	if conn == nil {
		return 0, 0, errors.New("数据库连接为空")
	}
	statuses := terminalUploadTaskStatuses()
	awaitingStrmResults := []DirectoryUploadProcessedResult{
		DirectoryUploadProcessedResultUploadedPendingStrm,
		DirectoryUploadProcessedResultRemoteExistsPendingStrm,
		DirectoryUploadProcessedResultStrmEnqueueFailed,
	}
	terminalStrmStatuses := []StrmGenerationStatus{
		StrmGenerationStatusCompleted,
		StrmGenerationStatusSkipped,
		StrmGenerationStatusFailed,
		StrmGenerationStatusCancelled,
	}
	err = conn.Transaction(func(tx *gorm.DB) error {
		hasSessions := tx.Migrator().HasTable(&UploadSession{})
		hasProcessed := tx.Migrator().HasTable(&DirectoryUploadProcessedFile{})
		hasStrmTasks := tx.Migrator().HasTable(&StrmGenerationTask{})

		applyEligibility := func(q *gorm.DB) *gorm.DB {
			q = q.Where("status IN ?", statuses).
				Where("(CASE WHEN ended_at > 0 THEN ended_at ELSE created_at END) < ?", cutoff).
				Where("COALESCE(source_cleanup_status, '') <> ?", UploadSourceCleanupStatusPending)
			if hasProcessed {
				q = q.Where(
					"NOT EXISTS (SELECT 1 FROM directory_upload_processed_files p WHERE p.upload_task_id = upload_tasks.id AND p.result IN ?)",
					awaitingStrmResults,
				)
			}
			if hasStrmTasks {
				q = q.Where(
					"NOT EXISTS (SELECT 1 FROM strm_generation_tasks s WHERE s.upload_task_id = upload_tasks.id AND s.status NOT IN ?)",
					terminalStrmStatuses,
				)
			}
			return q
		}

		var txSessionsDeleted int64
		if hasSessions {
			res := tx.Where(
				"upload_task_id IN (?)",
				applyEligibility(tx.Model(&DbUploadTask{}).Select("id")),
			).Delete(&UploadSession{})
			if res.Error != nil {
				return res.Error
			}
			txSessionsDeleted += res.RowsAffected
		}

		taskRes := applyEligibility(tx.Model(&DbUploadTask{})).Delete(&DbUploadTask{})
		if taskRes.Error != nil {
			return taskRes.Error
		}

		if hasSessions {
			orphanRes := tx.Where("NOT EXISTS (SELECT 1 FROM upload_tasks t WHERE t.id = upload_sessions.upload_task_id)").
				Delete(&UploadSession{})
			if orphanRes.Error != nil {
				return orphanRes.Error
			}
			txSessionsDeleted += orphanRes.RowsAffected
		}
		tasksDeleted = taskRes.RowsAffected
		sessionsDeleted = txSessionsDeleted
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return tasksDeleted, sessionsDeleted, nil
}

func ClearExpireUploadTasks() error {
	_, _, err := ClearExpiredUploadTasksWithDB(db.Db, time.Now().AddDate(0, 0, -7).Unix())
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("清除 7 天前的终态上传任务失败：%v", err)
		}
		return err
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("已清除 7 天前的终态上传任务及相关上传会话")
	}
	clearAllUploadProgressThrottle()
	return nil
}

func ClearUploadSuccessAndFailed() error {
	statuses := []UploadStatus{UploadStatusCompleted, UploadStatusFailed}
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		if tx.Migrator().HasTable(&UploadSession{}) {
			if err := tx.Where("upload_task_id IN (?)", tx.Model(&DbUploadTask{}).Select("id").Where("status IN ?", statuses)).
				Delete(&UploadSession{}).Error; err != nil {
				return err
			}
		}
		return tx.Model(&DbUploadTask{}).
			Where("status IN ?", statuses).
			Delete(&DbUploadTask{}).Error
	})
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("清除上传成功和失败任务失败：%v", err)
		}
		return err
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("清除上传成功和失败任务成功")
	}
	clearAllUploadProgressThrottle()
	publishUploadQueueChanged(nil, "clear_success_failed")
	return nil
}

func UpdateUploadingToPending() error {
	if err := db.Db.Model(&DbUploadTask{}).
		Where("status = ?", UploadStatusUploading).
		Update("status", UploadStatusPending).Error; err != nil {
		helpers.AppLogger.Errorf("更新上传中的任务为待上传失败：%v", err)
		return err
	}
	if err := db.Db.Model(&DbUploadTask{}).
		Where("status = ?", UploadStatusRemoteCompletedFinalizing).
		Update("status", UploadStatusRemoteCompletedPendingFinalize).Error; err != nil {
		helpers.AppLogger.Errorf("更新收尾中的上传任务为待收尾失败：%v", err)
		return err
	}
	helpers.AppLogger.Infof("更新上传中的任务为待上传成功")
	return nil
}

func RetryFailedUploadTasks(maxRetry int) error {
	return retryFailedUploadTasks(context.Background(), maxRetry)
}

func retryFailedUploadTasks(ctx context.Context, maxRetry int) error {
	var failedTasks []DbUploadTask
	if err := db.Db.WithContext(ctx).Model(&DbUploadTask{}).
		Select("id, source, source_type, account_id, remote_full_path, remote_parent_id, file_name").
		Where("status = ? AND retry_count < ?", UploadStatusFailed, maxRetry).
		Find(&failedTasks).Error; err != nil {
		helpers.AppLogger.Errorf("查询待重试上传任务失败：%v", err)
		return err
	}

	updateData := map[string]any{
		"status":          UploadStatusPending,
		"error_message":   "",
		"retry_count":     gorm.Expr("retry_count + 1"),
		"last_retried_at": time.Now().Unix(),
	}
	retried, skipped := 0, 0
	for _, task := range failedTasks {
		query := db.Db.WithContext(ctx).Model(&DbUploadTask{}).
			Where("id = ? AND status = ? AND retry_count < ?", task.ID, UploadStatusFailed, maxRetry)
		if task.RemoteFullPath != "" {
			query = query.Where(`NOT EXISTS (
				SELECT 1 FROM upload_tasks
				WHERE source = ? AND source_type = ? AND account_id = ? AND `+uploadTaskTargetSQL+` = ? AND `+activeUploadTaskPredicateSQL+`
			)`, task.Source, task.SourceType, task.AccountId, task.targetKey())
		}
		result := query.Updates(updateData)
		if result.Error != nil {
			if isActiveUploadTaskUniqueConstraintError(result.Error) {
				skipped++
				continue
			}
			helpers.AppLogger.Errorf("重试失败的上传任务 %d 失败：%v", task.ID, result.Error)
			return result.Error
		}
		if result.RowsAffected == 0 {
			skipped++
			continue
		}
		retried++
	}
	helpers.AppLogger.Infof("重试失败的上传任务完成：成功 %d 个，因活跃同目标或状态变化跳过 %d 个", retried, skipped)
	publishUploadQueueChanged(nil, "retry_failed")
	if retried > 0 {
		signalGlobalUploadQueue()
	}
	return nil
}

func GetUnFinishUploadTaskCountByScrapeMediaId(scrapeMediaFileId uint) int64 {
	var count int64
	db.Db.Model(&DbUploadTask{}).
		Where("scrape_media_file_id = ? AND status IN ?", scrapeMediaFileId, activeUploadTaskStatuses()).
		Count(&count)
	return count
}
