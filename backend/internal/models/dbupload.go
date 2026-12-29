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

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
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
	RemoteTaskId          string                    `json:"remote_task_id" gorm:"column:remote_task_id;type:text;not null;default:''"`       // 远端异步上传任务 ID（如 OpenList tid），用于暂停/重启后直接续等避免重复上传
	RemoteFullPath        string                    `json:"remote_full_path" gorm:"index:idx_remote_full_path"`                              // 创建任务时确定的远端完整目标路径
	RemotePathId          string                    `json:"remote_path_id" gorm:"column:remote_parent_id"`                                   // 远端父目录 ID，仅来源实际提供时填写
	RemotePickCode        string                    `json:"remote_pick_code" gorm:"size:128"`                                                // 115 上传完成后返回的 PickCode
	RemoteSha1            string                    `json:"remote_sha1"`                                                                     // 远端明确返回的 SHA1
	RemoteMd5             string                    `json:"remote_md5"`                                                                      // 远端明确返回的 MD5
	ReplacedRemoteFileId  string                    `json:"replaced_remote_file_id" gorm:"size:128"`                                         // 覆盖上传成功删除的旧远端文件 ID
	FileName              string                    `json:"file_name"`                                                                       // 要上传的文件名
	Status                UploadStatus              `json:"status" gorm:"index:idx_status_new"`                                              // 任务状态
	FileSize              int64                     `json:"file_size"`                                                                       // 文件大小
	LocalMtime            int64                     `json:"local_mtime" gorm:"default:0"`                                                    // 本地源文件修改时间（Unix 毫秒），用于源文件清理前校验
	LocalMtimeNs          int64                     `json:"-" gorm:"default:0"`                                                              // 本地源文件纳秒级修改时间
	UploadedBytes         int64                     `json:"uploaded_bytes" gorm:"default:0"`                                                 // 已上传字节数
	UploadResult          UploadResult              `json:"upload_result" gorm:"size:32;default:unknown"`                                    // 上传结果
	ResumeState           UploadResumeState         `json:"resume_state" gorm:"size:32;default:none"`                                        // 断点续传状态
	RapidWaitAttempts     int                       `json:"rapid_wait_attempts" gorm:"default:0"`                                            // 秒传等待已尝试次数
	RapidWaitUntil        int64                     `json:"rapid_wait_until" gorm:"default:0"`                                               // 秒传等待截止时间（Unix 毫秒）
	Error                 string                    `json:"error" gorm:"column:error_message"`                                               // 错误信息
	StartTime             int64                     `json:"start_time" gorm:"column:started_at"`                                             // 开始时间（Unix 毫秒）
	EndTime               int64                     `json:"end_time" gorm:"column:ended_at"`                                                 // 结束时间（Unix 毫秒）
	RetryCount            int                       `json:"retry_count" gorm:"default:0"`                                                    // 已重试次数
	LastRetryTime         int64                     `json:"last_retry_time" gorm:"column:last_retried_at;default:0"`                         // 最近重试时间（Unix 毫秒）
	SourceCleanupStatus   UploadSourceCleanupStatus `json:"source_cleanup_status" gorm:"size:32;default:none"`                               // 源文件清理状态
	SourceCleanupError    string                    `json:"source_cleanup_error" gorm:"type:text"`                                           // 源文件清理错误
	SourceDeletedAt       int64                     `json:"source_deleted_at" gorm:"default:0"`                                              // 源文件删除时间（Unix 毫秒）
	IsSeasonOrTvshowFile  bool                      `json:"is_season_or_tvshow_file"`                                                        // 是否是剧集或电视剧文件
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

// ActiveUploadTaskStatuses 返回视为活跃（参与去重约束）的上传任务状态列表。
func ActiveUploadTaskStatuses() []UploadStatus {
	return activeUploadTaskStatuses()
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
		rapidWaitAttempts := task.RapidWaitAttempts
		rapidWaitUntil := task.RapidWaitUntil
		payload.RapidWaitAttempts = &rapidWaitAttempts
		payload.RapidWaitUntil = &rapidWaitUntil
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
	task.LastRetryTime = helpers.NowUnixMilli()
}

func (task *DbUploadTask) accountSecrets() []string {
	if task == nil || task.Account == nil {
		return nil
	}
	return []string{task.Account.Token, task.Account.RefreshToken, task.Account.Password}
}

// executionUpdateFields 返回上传执行与远端结果列集合，绝不覆盖 source_cleanup_* 清理状态列。
func (task *DbUploadTask) executionUpdateFields() map[string]any {
	return map[string]any{
		"status":                  task.Status,
		"ended_at":                task.EndTime,
		"upload_result":           task.UploadResult,
		"resume_state":            task.ResumeState,
		"uploaded_bytes":          task.UploadedBytes,
		"remote_file_id":          task.RemoteFileId,
		"remote_task_id":          task.RemoteTaskId,
		"remote_pick_code":        task.RemotePickCode,
		"remote_sha1":             task.RemoteSha1,
		"remote_md5":              task.RemoteMd5,
		"remote_full_path":        task.RemoteFullPath,
		"remote_parent_id":        task.RemotePathId,
		"replaced_remote_file_id": task.ReplacedRemoteFileId,
		"file_size":               task.FileSize,
		"file_name":               task.FileName,
		"local_mtime":             task.LocalMtime,
		"local_mtime_ns":          task.LocalMtimeNs,
		"rapid_wait_attempts":     task.RapidWaitAttempts,
		"rapid_wait_until":        task.RapidWaitUntil,
		"error_message":           task.Error,
	}
}

func (task *DbUploadTask) Complete() {
	if err := task.complete(); err != nil {
		helpers.AppLogger.Warnf("[上传] 标记为已完成失败：%s", err.Error())
	}
}

var ErrUploadTaskStateChanged = errors.New("上传任务已被取消或状态已变更")

func (task *DbUploadTask) complete() error {
	if task == nil || task.ID == 0 {
		return errors.New("上传任务为空")
	}
	// 仅允许仍在执行或收尾中的活跃任务转为已完成，防止已取消任务复活并触发删源。
	endTime := helpers.NowUnixMilli()
	fields := task.executionUpdateFields()
	fields["status"] = UploadStatusCompleted
	fields["ended_at"] = endTime
	result := db.Db.Model(&DbUploadTask{}).
		Where("id = ? AND status IN ?", task.ID, []UploadStatus{
			UploadStatusUploading,
			UploadStatusRemoteCompletedPendingFinalize,
			UploadStatusRemoteCompletedFinalizing,
		}).
		Updates(fields)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrUploadTaskStateChanged
	}
	task.Status = UploadStatusCompleted
	task.EndTime = endTime
	task.UploadPhase = ""
	cleanupUploadSessionForTask(db.Db, task.ID)
	clearUploadProgressThrottle(task.ID)
	publishUploadQueueChanged(task, "status_changed")
	return nil
}

func (task *DbUploadTask) MarkRemoteCompletedPendingFinalize() error {
	if task == nil || task.ID == 0 {
		return errors.New("上传任务为空")
	}
	endTime := helpers.NowUnixMilli()
	fields := task.executionUpdateFields()
	fields["status"] = UploadStatusRemoteCompletedPendingFinalize
	fields["ended_at"] = endTime
	result := db.Db.Model(&DbUploadTask{}).
		Where("id = ? AND status = ?", task.ID, UploadStatusUploading).
		Updates(fields)
	if result.Error != nil {
		helpers.AppLogger.Warnf("[上传] 持久化远端完成待收尾状态失败：%s", result.Error.Error())
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrUploadTaskStateChanged
	}
	task.Status = UploadStatusRemoteCompletedPendingFinalize
	task.EndTime = endTime
	task.UploadPhase = ""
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
	task.UploadPhase = ""
	publishUploadQueueChanged(task, "status_changed")
	return true, nil
}

func (task *DbUploadTask) revertRemoteCompletedFinalizing(err error) error {
	if task == nil {
		return errors.New("上传任务为空")
	}
	safeErr := ""
	updateData := map[string]any{
		"status": UploadStatusRemoteCompletedPendingFinalize,
	}
	if err != nil {
		safeErr = helpers.SafeLogError(err, task.accountSecrets()...)
		updateData["error_message"] = safeErr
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
		task.Error = safeErr
	}
	task.UploadPhase = ""
	publishUploadQueueChanged(task, "status_changed")
	return nil
}

func (task *DbUploadTask) Fail(err error) {
	if task == nil {
		return
	}
	safeErr := helpers.SafeLogError(err, task.accountSecrets()...)
	logf := helpers.AppLogger.Errorf
	result := "失败"
	if errors.Is(err, context.Canceled) {
		logf = helpers.AppLogger.Debugf
		result = "已取消"
	}
	logf("[上传] 本次上传%s：task_id=%d，账号=%d，文件=%q，原因=%q，错误类型=%T", result, task.ID, task.AccountId, task.FileName, safeErr, err)
	// 标记为失败（仅允许未终态任务转换，避免覆盖并发取消或已完成任务）。
	endTime := helpers.NowUnixMilli()
	fields := task.executionUpdateFields()
	fields["status"] = UploadStatusFailed
	fields["ended_at"] = endTime
	fields["error_message"] = safeErr
	res := db.Db.Model(&DbUploadTask{}).
		Where("id = ? AND status IN ?", task.ID, activeUploadTaskStatuses()).
		Updates(fields)
	if res.Error != nil {
		helpers.AppLogger.Warnf("[上传] 标记为失败失败：%s", res.Error.Error())
		return
	}
	if res.RowsAffected == 0 {
		return
	}
	task.Status = UploadStatusFailed
	task.EndTime = endTime
	task.Error = safeErr
	task.UploadPhase = ""
	clearUploadProgressThrottle(task.ID)
	publishUploadQueueChanged(task, "status_changed")
}

func (task *DbUploadTask) Cancel() {
	if task == nil || task.ID == 0 {
		return
	}
	// 仅允许未完成且未取消的任务转为已取消，避免覆盖已完成任务或 DB 失败污染内存状态。
	endTime := helpers.NowUnixMilli()
	res := db.Db.Model(&DbUploadTask{}).
		Where("id = ? AND status NOT IN ?", task.ID, []UploadStatus{UploadStatusCompleted, UploadStatusCancelled}).
		Updates(map[string]any{
			"status":                UploadStatusCancelled,
			"ended_at":              endTime,
			"source_cleanup_status": PendingSourceCleanupToNoneExpr(),
		})
	if res.Error != nil {
		helpers.AppLogger.Warnf("[上传] 标记为已取消失败：%s", res.Error.Error())
		return
	}
	if res.RowsAffected == 0 {
		return
	}
	task.Status = UploadStatusCancelled
	task.EndTime = endTime
	task.UploadPhase = ""
	if task.SourceCleanupStatus == UploadSourceCleanupStatusPending {
		task.SourceCleanupStatus = UploadSourceCleanupStatusNone
	}
	cleanupUploadSessionForTask(db.Db, task.ID)
	clearUploadProgressThrottle(task.ID)
	publishUploadQueueChanged(task, "status_changed")
}

func (task *DbUploadTask) cancelWithError(err error) {
	if task == nil || task.ID == 0 {
		return
	}
	if err == nil {
		task.Cancel()
		return
	}
	endTime := helpers.NowUnixMilli()
	safeErr := helpers.SafeLogError(err, task.accountSecrets()...)
	res := db.Db.Model(&DbUploadTask{}).
		Where("id = ? AND status NOT IN ?", task.ID, []UploadStatus{UploadStatusCompleted, UploadStatusCancelled}).
		Updates(map[string]any{
			"status":                UploadStatusCancelled,
			"ended_at":              endTime,
			"error_message":         safeErr,
			"source_cleanup_status": PendingSourceCleanupToNoneExpr(),
		})
	if res.Error != nil {
		helpers.AppLogger.Warnf("[上传] 标记为已取消失败：%s", res.Error.Error())
		return
	}
	if res.RowsAffected == 0 {
		return
	}
	task.Status = UploadStatusCancelled
	task.EndTime = endTime
	task.Error = safeErr
	task.UploadPhase = ""
	if task.SourceCleanupStatus == UploadSourceCleanupStatusPending {
		task.SourceCleanupStatus = UploadSourceCleanupStatusNone
	}
	cleanupUploadSessionForTask(db.Db, task.ID)
	clearUploadProgressThrottle(task.ID)
	publishUploadQueueChanged(task, "status_changed")
}

// PendingSourceCleanupToNoneExpr 仅将 source_cleanup_status='pending' 原地收敛为 'none'，保留其他清理终态。
func PendingSourceCleanupToNoneExpr() any {
	return gorm.Expr(
		"CASE WHEN COALESCE(source_cleanup_status, '') = ? THEN ? ELSE source_cleanup_status END",
		UploadSourceCleanupStatusPending,
		UploadSourceCleanupStatusNone,
	)
}

// DeleteUploadSessionForTaskWithDB 在指定事务中删除单个上传任务关联的分片会话。
func DeleteUploadSessionForTaskWithDB(tx *gorm.DB, uploadTaskID uint) error {
	if tx == nil || uploadTaskID == 0 {
		return nil
	}
	if !tx.Migrator().HasTable(&UploadSession{}) {
		return nil
	}
	return tx.Where("upload_task_id = ?", uploadTaskID).Delete(&UploadSession{}).Error
}

// ClearPendingSourceCleanupForUploadTasksWithDB 在指定事务中为无活跃 STRM 任务的上传记录收敛 pending 删源状态。
func ClearPendingSourceCleanupForUploadTasksWithDB(tx *gorm.DB, uploadTaskIDs []uint) error {
	if tx == nil || len(uploadTaskIDs) == 0 {
		return nil
	}
	dedup := make([]uint, 0, len(uploadTaskIDs))
	seen := make(map[uint]struct{}, len(uploadTaskIDs))
	for _, id := range uploadTaskIDs {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		dedup = append(dedup, id)
	}
	if len(dedup) == 0 {
		return nil
	}
	hasStrmTasks := tx.Migrator().HasTable(&StrmGenerationTask{})
	terminalStrmStatuses := []StrmGenerationStatus{
		StrmGenerationStatusCompleted,
		StrmGenerationStatusSkipped,
		StrmGenerationStatusFailed,
		StrmGenerationStatusCancelled,
	}
	const batchSize = 500
	for start := 0; start < len(dedup); start += batchSize {
		end := min(start+batchSize, len(dedup))
		q := tx.Model(&DbUploadTask{}).
			Where("id IN ?", dedup[start:end]).
			Where(UploadTaskPendingSourceCleanupPredicateSQL)
		if hasStrmTasks {
			// 无活跃 STRM 任务且最新文件级 STRM 任务未处于 completed 时，才收敛 pending；
			// 若最新 STRM 任务已完成（仅旧任务被取消/跳过/退役），必须保留 pending 交由源文件清理流程收尾。
			q = q.Where(
				"NOT EXISTS (SELECT 1 FROM strm_generation_tasks s WHERE s.upload_task_id = upload_tasks.id AND s.status NOT IN ?)",
				terminalStrmStatuses,
			).Where(
				`NOT EXISTS (
					SELECT 1 FROM strm_generation_tasks latest
					WHERE latest.upload_task_id = upload_tasks.id
						AND latest.task_type = ?
						AND latest.status = ?
						AND latest.id = (
							SELECT MAX(s2.id) FROM strm_generation_tasks s2
							WHERE s2.upload_task_id = upload_tasks.id
								AND s2.task_type = ?
						)
				)`,
				StrmGenerationTaskTypeFile,
				StrmGenerationStatusCompleted,
				StrmGenerationTaskTypeFile,
			)
		}
		if err := q.Updates(map[string]any{
			"source_cleanup_status": UploadSourceCleanupStatusNone,
		}).Error; err != nil {
			return err
		}
	}
	return nil
}

// ClearPendingSourceCleanupForUploadTaskIfNoActiveStrm 在无活跃 STRM 任务时将单个上传任务的待删源状态收敛为 none。
func ClearPendingSourceCleanupForUploadTaskIfNoActiveStrm(uploadTaskID uint) error {
	if uploadTaskID == 0 || db.Db == nil {
		return nil
	}
	return ClearPendingSourceCleanupForUploadTasksWithDB(db.Db, []uint{uploadTaskID})
}

func (task *DbUploadTask) claimPendingUpload(ctx context.Context) (bool, error) {
	now := helpers.NowUnixMilli()
	effectiveStart := now
	if task.StartTime > 0 {
		effectiveStart = task.StartTime
	}
	result := db.Db.WithContext(ctx).Model(&DbUploadTask{}).
		Where("id = ? AND status = ?", task.ID, UploadStatusPending).
		Updates(map[string]any{
			"status":     UploadStatusUploading,
			"started_at": gorm.Expr("CASE WHEN started_at > 0 THEN started_at ELSE ? END", now),
		})
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected == 0 {
		return false, nil
	}
	task.Status = UploadStatusUploading
	task.StartTime = effectiveStart
	task.UploadPhase = ""
	publishUploadQueueChanged(task, "status_changed")
	return true, nil
}

// ReturnToPendingForRapidWait 将进行中的 115 上传任务退回等待态以释放上传并发名额，保留秒传等待阶段与统计字段。
// 严格要求当前数据库状态仍为 UploadStatusUploading，绝不复活已取消或已变更状态的任务，也不覆写 source_cleanup_* 列。
func (task *DbUploadTask) ReturnToPendingForRapidWait(attempts int, waitUntil int64) (bool, error) {
	if task == nil || task.ID == 0 {
		return false, errors.New("上传任务为空")
	}
	result := db.Db.Model(&DbUploadTask{}).
		Where("id = ? AND status = ?", task.ID, UploadStatusUploading).
		Updates(map[string]any{
			"status":              UploadStatusPending,
			"rapid_wait_attempts": attempts,
			"rapid_wait_until":    waitUntil,
			"resume_state":        task.ResumeState,
			"uploaded_bytes":      task.UploadedBytes,
			"file_size":           task.FileSize,
			"file_name":           task.FileName,
		})
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected == 0 {
		return false, nil
	}
	task.Status = UploadStatusPending
	task.RapidWaitAttempts = attempts
	task.RapidWaitUntil = waitUntil
	task.UploadSpeedBytes = 0
	task.UploadPhase = UploadPhaseRapidWaiting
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

// UploadContext 只由最终关闭取消，暂停期间已接受的上传继续（委托 internal/transfer 执行）。
func (task *DbUploadTask) UploadContext(ctx context.Context) {
	if hooks := getTransferHooks(); hooks != nil && hooks.ExecuteUpload != nil {
		hooks.ExecuteUpload(ctx, task)
		return
	}
	if task != nil {
		task.Fail(errors.New("上传执行器尚未初始化"))
	}
}

func (task *DbUploadTask) finalizeRemoteCompletedUploadWithClaim(ctx context.Context) error {
	if hooks := getTransferHooks(); hooks != nil && hooks.FinalizeRemoteCompletedUploadWithClaim != nil {
		return hooks.FinalizeRemoteCompletedUploadWithClaim(ctx, task)
	}
	return errors.New("上传执行器尚未初始化")
}

func (task *DbUploadTask) finalizeRemoteCompletedUpload(ctx context.Context) error {
	if hooks := getTransferHooks(); hooks != nil && hooks.FinalizeRemoteCompletedUpload != nil {
		return hooks.FinalizeRemoteCompletedUpload(ctx, task)
	}
	return errors.New("上传执行器尚未初始化")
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

// Upload115File 执行 115 上传任务（委托 internal/transfer 执行）。
func (task *DbUploadTask) Upload115File(ctx context.Context) bool {
	if hooks := getTransferHooks(); hooks != nil && hooks.Upload115File != nil {
		return hooks.Upload115File(ctx, task)
	}
	if task != nil {
		task.Fail(errors.New("上传执行器尚未初始化"))
	}
	return false
}

// UploadBaiduPanFile 执行百度网盘上传任务（委托 internal/transfer 执行）。
func (task *DbUploadTask) UploadBaiduPanFile(ctx context.Context) bool {
	if hooks := getTransferHooks(); hooks != nil && hooks.UploadBaiduPanFile != nil {
		return hooks.UploadBaiduPanFile(ctx, task)
	}
	if task != nil {
		task.Fail(errors.New("上传执行器尚未初始化"))
	}
	return false
}

// UploadOpenListFile 执行 OpenList 上传任务（委托 internal/transfer 执行）。
func (task *DbUploadTask) UploadOpenListFile(ctx context.Context) bool {
	if hooks := getTransferHooks(); hooks != nil && hooks.UploadOpenListFile != nil {
		return hooks.UploadOpenListFile(ctx, task)
	}
	if task != nil {
		task.Fail(errors.New("上传执行器尚未初始化"))
	}
	return false
}

// UploadLocalFile 执行本地文件系统复制上传（委托 internal/transfer 执行）。
func (task *DbUploadTask) UploadLocalFile() bool {
	if hooks := getTransferHooks(); hooks != nil && hooks.UploadLocalFile != nil {
		return hooks.UploadLocalFile(task)
	}
	if task != nil {
		task.Fail(errors.New("上传执行器尚未初始化"))
	}
	return false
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

// UploadTaskTargetSQL 是活跃上传任务唯一索引与去重查询共用的目标键表达式。
const UploadTaskTargetSQL = `CASE WHEN source_type = '115' AND remote_parent_id IS NOT NULL AND remote_parent_id <> '' AND file_name IS NOT NULL AND file_name <> ''
	THEN 'id:' || remote_parent_id || '/' || file_name ELSE 'path:' || remote_full_path END`

// ActiveUploadTaskPredicateSQL 是活跃上传任务唯一索引与去重查询共用的过滤条件。
const ActiveUploadTaskPredicateSQL = `remote_full_path IS NOT NULL AND remote_full_path <> '' AND status IN (0, 1, 5, 6)`

// UploadTaskPendingSourceCleanupPredicateSQL 是待清理源文件部分索引与查询共用的固定谓词，
// 确保 SQLite 与 PostgreSQL 预备语句均可命中部分索引。
const UploadTaskPendingSourceCleanupPredicateSQL = `source_cleanup_status = 'pending'`

const (
	uploadTaskTargetSQL          = UploadTaskTargetSQL
	activeUploadTaskPredicateSQL = ActiveUploadTaskPredicateSQL
)

// TargetKey 返回上传任务的去重目标键。
func (task *DbUploadTask) TargetKey() string {
	return task.targetKey()
}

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

// FindActiveUploadTaskByRemoteTarget 跨来源（directory_monitor / strm_sync / scrape 等）检查同一账号下远端目标是否已有活跃上传任务。
// 遵循 fail-closed：DB 查询失败或上下文取消时必须返回错误，严禁在覆盖删除远端旧文件前静默视为无冲突。
func FindActiveUploadTaskByRemoteTarget(
	ctx context.Context,
	sourceType SourceType,
	accountID uint,
	remoteParentID string,
	fileName string,
	remoteFullPath string,
) (*DbUploadTask, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if db.Db == nil {
		return nil, errors.New("数据库连接为空")
	}
	probe := &DbUploadTask{
		SourceType:     sourceType,
		AccountId:      accountID,
		RemotePathId:   uploadRemoteParentID(sourceType, remoteParentID),
		FileName:       fileName,
		RemoteFullPath: remoteFullPath,
	}
	var task DbUploadTask
	query := db.Db.WithContext(ctx).Model(&DbUploadTask{}).
		Where("source_type = ? AND account_id = ? AND "+uploadTaskTargetSQL+" = ?",
			probe.SourceType, probe.AccountId, probe.targetKey())
	if probe.RemoteFullPath != "" {
		query = query.Where(activeUploadTaskPredicateSQL)
	} else {
		query = query.Where("status IN ?", activeUploadTaskStatuses())
	}
	if err := query.First(&task).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &task, nil
}

// FindActiveUploadTaskForSyncFile 跨来源检查同步元数据文件对应的远端目标是否已有活跃上传任务（fail-closed）。
func FindActiveUploadTaskForSyncFile(ctx context.Context, file *SyncFile) (*DbUploadTask, error) {
	if file == nil {
		return nil, nil
	}
	targetFullPath := remoteFullPath(file.RemoteDirPath, file.FileName)
	if file.SourceType == SourceType115 && file.RemoteDirPath != "" && file.FileName != "" {
		targetFullPath = helpers.Join115RemotePath(file.RemoteDirPath, file.FileName)
	}
	return FindActiveUploadTaskByRemoteTarget(ctx, file.SourceType, file.AccountId, file.ParentId, file.FileName, targetFullPath)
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
	helpers.AppLogger.Debugf("添加上传任务 %s => %s 成功", file.LocalFilePath, remoteFullPath)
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

// CountPendingUploadTasksExcluding 统计排除指定暂停作用域后的待上传与待收尾任务总数。
func CountPendingUploadTasksExcluding(ctx context.Context, exclusions TransferScopeExclusions) (int64, error) {
	var total int64
	statuses := []UploadStatus{UploadStatusPending, UploadStatusRemoteCompletedPendingFinalize}
	err := applyTransferScopeExclusions(
		db.Db.WithContext(ctx).Model(&DbUploadTask{}),
		exclusions,
	).Where("status IN ?", statuses).Count(&total).Error
	return total, err
}

// FindPendingUploadTasksExcluding 按 ID 升序查询排除指定暂停作用域后的待上传与待收尾候选任务并补齐展示字段。
func FindPendingUploadTasksExcluding(ctx context.Context, limit int, excluded []uint, exclusions TransferScopeExclusions) ([]*DbUploadTask, error) {
	var tasks []*DbUploadTask
	statuses := []UploadStatus{UploadStatusPending, UploadStatusRemoteCompletedPendingFinalize}
	query := applyTransferScopeExclusions(
		db.Db.WithContext(ctx).Model(&DbUploadTask{}),
		exclusions,
	).Where("status IN ?", statuses)
	if len(excluded) > 0 {
		query = query.Where("id NOT IN ?", excluded)
	}
	if err := query.Order("id ASC").Limit(limit).Find(&tasks).Error; err != nil {
		return nil, err
	}
	hydrateUploadTaskQueueFields(tasks)
	return tasks, nil
}

// FindPendingUploadTasksByStatusExcluding 按单一状态与游标 ID 升序查询待处理上传任务并补齐展示字段。
func FindPendingUploadTasksByStatusExcluding(status int, excludedIDs []uint, afterID uint, limit int) ([]*DbUploadTask, error) {
	return FindPendingUploadTasksByStatusWithScope(
		context.Background(),
		UploadStatus(status),
		excludedIDs,
		afterID,
		limit,
		TransferScopeExclusions{},
	)
}

// FindPendingUploadTasksByStatusWithScope 按单一状态、游标 ID 升序查询排除指定暂停作用域后的待处理上传任务并补齐展示字段。
func FindPendingUploadTasksByStatusWithScope(
	ctx context.Context,
	status UploadStatus,
	excludedIDs []uint,
	afterID uint,
	limit int,
	exclusions TransferScopeExclusions,
) ([]*DbUploadTask, error) {
	tasks, err := FindPendingUploadTasksByStatusRawWithScope(ctx, status, excludedIDs, afterID, limit, exclusions)
	if err != nil {
		return nil, err
	}
	hydrateUploadTaskQueueFields(tasks)
	return tasks, nil
}

// FindPendingUploadTasksByStatusRawWithScope 按单一状态、游标 ID 升序查询原始待处理上传任务（不水合 upload_sessions），
// 供队列超阈值分批过滤冷却集合时避免对丢弃任务重复查库，最终仅对选中任务执行一次 HydrateUploadTaskQueueFields。
func FindPendingUploadTasksByStatusRawWithScope(
	ctx context.Context,
	status UploadStatus,
	excludedIDs []uint,
	afterID uint,
	limit int,
	exclusions TransferScopeExclusions,
) ([]*DbUploadTask, error) {
	if limit <= 0 {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var tasks []*DbUploadTask
	query := applyTransferScopeExclusions(
		db.Db.WithContext(ctx).Model(&DbUploadTask{}),
		exclusions,
	).Where("status = ?", status)
	if afterID > 0 {
		query = query.Where("id > ?", afterID)
	}
	if len(excludedIDs) > 0 {
		query = query.Where("id NOT IN ?", excludedIDs)
	}
	if err := query.Order("id ASC").Limit(limit).Find(&tasks).Error; err != nil {
		return nil, err
	}
	return tasks, nil
}

func deleteOrphanUploadSessionsWithDB(tx *gorm.DB) (int64, error) {
	if tx == nil || !tx.Migrator().HasTable(&UploadSession{}) {
		return 0, nil
	}
	res := tx.Where("NOT EXISTS (SELECT 1 FROM upload_tasks t WHERE t.id = upload_sessions.upload_task_id)").
		Delete(&UploadSession{})
	return res.RowsAffected, res.Error
}

// 查询上传队列任务列表
func GetUploadTaskList(ctx context.Context, status UploadStatus, page, pageSize int) ([]*DbUploadTask, int64, error) {
	var (
		tasks []*DbUploadTask
		total int64
	)
	err := withConsistentReadTx(ctx, db.Db, func(tx *gorm.DB) error {
		if status >= 0 {
			if err := tx.Model(&DbUploadTask{}).
				Where("status = ?", status).
				Count(&total).Error; err != nil {
				return err
			}
			offset64, prealloc, ok := normalizeQueuePagination(page, pageSize, total)
			if !ok {
				tasks = []*DbUploadTask{}
				return nil
			}
			tasks = make([]*DbUploadTask, 0, prealloc)
			return tx.Model(&DbUploadTask{}).
				Where("status = ?", status).
				Order("id DESC").
				Limit(pageSize).
				Offset(int(offset64)).
				Find(&tasks).Error
		}

		if err := tx.Model(&DbUploadTask{}).Count(&total).Error; err != nil {
			return err
		}
		offset64, prealloc, ok := normalizeQueuePagination(page, pageSize, total)
		if !ok {
			tasks = []*DbUploadTask{}
			return nil
		}

		activeStatuses := []UploadStatus{UploadStatusUploading, UploadStatusRemoteCompletedFinalizing}
		var activeTotal int64
		if err := tx.Model(&DbUploadTask{}).
			Where("status IN ?", activeStatuses).
			Count(&activeTotal).Error; err != nil {
			return err
		}

		tasks = make([]*DbUploadTask, 0, prealloc)
		if offset64 < activeTotal {
			var activeTasks []*DbUploadTask
			if err := tx.Model(&DbUploadTask{}).
				Where("status IN ?", activeStatuses).
				Order("id DESC").
				Limit(pageSize).
				Offset(int(offset64)).
				Find(&activeTasks).Error; err != nil {
				return err
			}
			tasks = append(tasks, activeTasks...)
		}

		if len(tasks) < pageSize {
			need := pageSize - len(tasks)
			restOffset := int(max(int64(0), offset64-activeTotal))
			var restTasks []*DbUploadTask
			if err := tx.Model(&DbUploadTask{}).
				Where("status NOT IN ?", activeStatuses).
				Order("id DESC").
				Limit(need).
				Offset(restOffset).
				Find(&restTasks).Error; err != nil {
				return err
			}
			tasks = append(tasks, restTasks...)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	hydrateUploadTaskQueueFields(tasks)
	return tasks, total, nil
}

func ClearPendingUploadTasks() error {
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		// 保留已删除远端旧文件的覆盖补传任务（replaced_remote_file_id 非空），防止清空待上传导致远端缺失副本。
		if err := tx.Model(&DbUploadTask{}).
			Where("status = ? AND COALESCE(replaced_remote_file_id, '') = ''", UploadStatusPending).
			Delete(&DbUploadTask{}).Error; err != nil {
			return err
		}
		_, err := deleteOrphanUploadSessionsWithDB(tx)
		return err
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

func applyUploadTaskCleanupEligibility(tx *gorm.DB, statuses []UploadStatus, applyCutoff bool, cutoff int64) *gorm.DB {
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
	hasProcessed := tx.Migrator().HasTable(&DirectoryUploadProcessedFile{})
	hasStrmTasks := tx.Migrator().HasTable(&StrmGenerationTask{})

	// 仅已完成且确实发生上传/命中的待删源任务需要保护；失败、取消及秒传跳过任务永不删源，不阻塞留存或手动清理。
	q := tx.Model(&DbUploadTask{}).
		Where("status IN ?", statuses).
		Where(
			"NOT (status = ? AND COALESCE(upload_result, '') <> ? AND COALESCE(source_cleanup_status, '') = ?)",
			UploadStatusCompleted,
			UploadResultSkippedAfterRapidWait,
			UploadSourceCleanupStatusPending,
		)
	if applyCutoff {
		q = q.Where("(CASE WHEN ended_at > 0 THEN ended_at ELSE created_at END) < ?", cutoff)
	}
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

// ClearExpiredUploadTasksWithDB 删除指定截止时间之前的终态上传任务（跳过待清理源文件、待补发 STRM 与存在活跃 STRM 任务保护的记录），级联删除其上传会话并清理孤儿上传会话。
func ClearExpiredUploadTasksWithDB(conn *gorm.DB, cutoff int64) (tasksDeleted int64, sessionsDeleted int64, err error) {
	if conn == nil {
		return 0, 0, errors.New("数据库连接为空")
	}
	statuses := terminalUploadTaskStatuses()
	err = conn.Transaction(func(tx *gorm.DB) error {
		taskRes := applyUploadTaskCleanupEligibility(tx, statuses, true, cutoff).Delete(&DbUploadTask{})
		if taskRes.Error != nil {
			return taskRes.Error
		}

		orphanDeleted, err := deleteOrphanUploadSessionsWithDB(tx)
		if err != nil {
			return err
		}
		tasksDeleted = taskRes.RowsAffected
		sessionsDeleted = orphanDeleted
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return tasksDeleted, sessionsDeleted, nil
}

func ClearExpireUploadTasks() error {
	_, _, err := ClearExpiredUploadTasksWithDB(db.Db, time.Now().AddDate(0, 0, -7).UTC().UnixMilli())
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
		if err := applyUploadTaskCleanupEligibility(tx, statuses, false, 0).Delete(&DbUploadTask{}).Error; err != nil {
			return err
		}
		_, err := deleteOrphanUploadSessionsWithDB(tx)
		return err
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
	helpers.AppLogger.Debugf("更新上传中的任务为待上传成功")
	return nil
}

func RetryFailedUploadTasks(maxRetry int) error {
	return retryFailedUploadTasksExcluding(context.Background(), maxRetry, TransferScopeExclusions{})
}

// RetryFailedUploadTasksExcluding 在给定上下文内重试排除指定暂停作用域后的失败上传任务。
func RetryFailedUploadTasksExcluding(ctx context.Context, maxRetry int, exclusions TransferScopeExclusions) error {
	return retryFailedUploadTasksExcluding(ctx, maxRetry, exclusions)
}

func retryFailedUploadTasks(ctx context.Context, maxRetry int) error {
	return retryFailedUploadTasksExcluding(ctx, maxRetry, TransferScopeExclusions{})
}

func retryFailedUploadTasksExcluding(ctx context.Context, maxRetry int, exclusions TransferScopeExclusions) error {
	var failedTasks []DbUploadTask
	if err := applyTransferScopeExclusions(
		db.Db.WithContext(ctx).Model(&DbUploadTask{}),
		exclusions,
	).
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
		"last_retried_at": helpers.NowUnixMilli(),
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

func signalGlobalUploadQueue() {
	if hooks := getTransferHooks(); hooks != nil && hooks.SignalUploadQueue != nil {
		hooks.SignalUploadQueue()
	}
}

// UpdateGlobalUploadQueueConcurrency 更新上传上限。
func UpdateGlobalUploadQueueConcurrency(limit int) {
	if hooks := getTransferHooks(); hooks != nil && hooks.UpdateUploadConcurrency != nil {
		hooks.UpdateUploadConcurrency(limit)
	}
}

// GetGlobalUploadQueueConcurrency 返回上传上限。
func GetGlobalUploadQueueConcurrency() int {
	if hooks := getTransferHooks(); hooks != nil && hooks.HasDefaultUploadQueue != nil && hooks.HasDefaultUploadQueue() && hooks.GetUploadConcurrency != nil {
		return hooks.GetUploadConcurrency()
	}
	return 0
}
