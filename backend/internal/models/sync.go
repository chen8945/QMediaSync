package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/realtime"

	"gorm.io/gorm"
)

type SyncStatus int

const (
	SyncStatusPending    SyncStatus = iota // 待处理
	SyncStatusInProgress                   // 进行中
	SyncStatusCompleted                    // 已完成
	SyncStatusFailed                       // 失败
	SyncStatusPartial                      // 部分完成
	SyncStatusIncomplete                   // 扫描不完整
	SyncStatusCancelled                    // 已取消
)

var SyncStatusText map[SyncStatus]string = map[SyncStatus]string{
	SyncStatusPending:    "待处理",
	SyncStatusInProgress: "进行中",
	SyncStatusCompleted:  "已完成",
	SyncStatusFailed:     "失败",
	SyncStatusPartial:    "部分完成",
	SyncStatusIncomplete: "扫描不完整",
	SyncStatusCancelled:  "已取消",
}

// ErrSyncRecordNotFound 与 ErrSyncRecordNotDeletable 区分记录缺失和运行状态冲突。
var (
	ErrSyncRecordNotFound     = errors.New("同步记录不存在")
	ErrSyncRecordNotDeletable = errors.New("同步记录未完成，不能删除")
)

// ErrSyncLedgerRecordDeleted 表示后台状态写入时已确认历史记录被删除。
var ErrSyncLedgerRecordDeleted = errors.New("同步文件记录更新对应的同步历史已删除")

type SyncSubStatus int

const (
	SyncSubStatusNone                 SyncSubStatus = iota // 无子状态
	SyncSubStatusProcessNetFileList                        // 正在处理网盘文件
	SyncSubStatusProcessLocalFileList                      // 正在处理本地文件列表
)

var SyncSubStatusText map[SyncSubStatus]string = map[SyncSubStatus]string{
	SyncSubStatusNone:                 "无子状态",
	SyncSubStatusProcessNetFileList:   "正在处理网盘文件",
	SyncSubStatusProcessLocalFileList: "正在处理本地文件列表",
}

// SyncTiming 记录同步任务各阶段的高精度运行起点，不持久化到数据库。
type SyncTiming struct {
	StartedAt          time.Time
	NetFileStartedAt   time.Time
	LocalFileStartedAt time.Time
}

func firstSyncTiming(timings []*SyncTiming) *SyncTiming {
	if len(timings) > 0 {
		return timings[0]
	}
	return nil
}

// 同步任务
type Sync struct {
	BaseModel
	LedgerStatus      *realtime.SyncLedgerStatus  `json:"ledger_status"`
	LedgerFinishedAt  *int64                      `json:"ledger_finished_at"`
	LedgerError       string                      `json:"ledger_error"`
	ScanSummary       *realtime.SyncScanSummary   `json:"scan_result" gorm:"column:scan_summary_json;serializer:json;type:text"`
	ScanFailures      *[]realtime.SyncScanFailure `json:"-"           gorm:"column:scan_failures_json;serializer:json;type:text"`
	SyncPathId        uint                        `json:"sync_path_id"`
	Status            SyncStatus                  `json:"status"`
	SubStatus         SyncSubStatus               `json:"sub_status"`  // 子状态，记录当前同步的子任务状态
	FileOffset        int                         `json:"file_offset"` // 文件偏移量，用于继续任务时的定位
	Total             int                         `json:"total" gorm:"column:total_files"`
	FinishAt          int64                       `json:"finish_at" gorm:"column:finished_at"`
	NewStrm           int                         `json:"new_strm" gorm:"column:new_strm_count"`
	NewMeta           int                         `json:"new_meta" gorm:"column:new_meta_count"`
	NewUpload         int                         `json:"new_upload" gorm:"column:new_upload_count;default:0"`       // 新增上传的文件数量
	NetFileStartAt    int64                       `json:"net_file_start_at" gorm:"column:remote_scan_started_at"`    // 开始处理网盘文件时间
	NetFileFinishAt   int64                       `json:"net_file_finish_at" gorm:"column:remote_scan_finished_at"`  // 处理网盘文件完成时间
	LocalFileStartAt  int64                       `json:"local_file_start_at" gorm:"column:local_diff_started_at"`   // 开始处理本地文件列表时间
	LocalFileFinishAt int64                       `json:"local_file_finish_at" gorm:"column:local_diff_finished_at"` // 处理本地文件列表完成时间
	LocalPath         string                      `json:"local_path"`                                                // 本地同步路径
	RemotePath        string                      `json:"remote_path"`                                               // 远程同步路径
	BaseCid           string                      `json:"base_cid" gorm:"column:remote_root_id"`                     // 基础根目录 ID，用于标识同步的根目录
	FailReason        string                      `json:"fail_reason" gorm:"column:failure_reason"`                  // 失败原因
	IsFullSync        bool                        `json:"is_full_sync"`                                              // 是否全量同步

	NetFileDurationMs    *int64 `json:"net_file_duration_ms"`
	LocalFileDurationMs  *int64 `json:"local_file_duration_ms"`
	GenerationDurationMs *int64 `json:"generation_duration_ms"`
	TotalDurationMs      *int64 `json:"total_duration_ms"`
}

// SyncLogRelativePath 返回前端日志接口使用的同步任务日志相对路径。
func SyncLogRelativePath(syncID uint) string {
	return filepath.ToSlash(filepath.Join(helpers.SyncLogRelativeDir(), helpers.SyncLogFileName(syncID)))
}

// SyncLogFullPath 返回同步任务日志完整路径。
func SyncLogFullPath(syncID uint) string {
	return filepath.Join(helpers.ConfigDir, helpers.SyncLogDir(), helpers.SyncLogFileName(syncID))
}

// LegacySyncLogFullPath 返回历史同步任务日志完整路径。
func LegacySyncLogFullPath(syncID uint) string {
	return filepath.Join(helpers.ConfigDir, "logs", helpers.LegacySyncLogRelativeDir(), helpers.SyncLogFileName(syncID))
}

// LegacySyncLogRelativePath 返回历史同步任务日志相对路径。
func LegacySyncLogRelativePath(syncID uint) string {
	return filepath.ToSlash(filepath.Join(helpers.LegacySyncLogRelativeDir(), helpers.SyncLogFileName(syncID)))
}

// ExistingSyncLogPath 返回当前日志路径；当前路径不存在时兼容读取历史 logs/libs 路径。
func ExistingSyncLogPath(syncID uint) (string, string) {
	logFile := SyncLogFullPath(syncID)
	if _, err := os.Stat(logFile); err == nil {
		return logFile, SyncLogRelativePath(syncID)
	}
	legacyLogFile := LegacySyncLogFullPath(syncID)
	if _, err := os.Stat(legacyLogFile); err == nil {
		return legacyLogFile, LegacySyncLogRelativePath(syncID)
	}
	return logFile, SyncLogRelativePath(syncID)
}

// ExistingSyncLogFullPath 返回实际存在的同步任务日志完整路径。
func ExistingSyncLogFullPath(syncID uint) string {
	fullPath, _ := ExistingSyncLogPath(syncID)
	return fullPath
}

// ExistingSyncLogRelativePath 返回实际存在的同步任务日志相对路径。
func ExistingSyncLogRelativePath(syncID uint) string {
	_, relativePath := ExistingSyncLogPath(syncID)
	return relativePath
}

// SetScanResult 将扫描结果拆分为热列摘要与冷列失败明细；仅存在失败项时写入非空切片，零失败存 nil（SQL NULL）。
func (s *Sync) SetScanResult(result *realtime.SyncScanResult) {
	if s == nil {
		return
	}
	if result == nil {
		s.ScanSummary = nil
		s.ScanFailures = nil
		return
	}
	s.ScanSummary = result.Summary()
	if len(result.Failures) > 0 {
		failures := slices.Clone(result.Failures)
		s.ScanFailures = &failures
	} else {
		s.ScanFailures = nil
	}
}

// ScanFailureSlice 返回只读失败明细切片视图，未记录或零失败时返回 nil。
func (s *Sync) ScanFailureSlice() []realtime.SyncScanFailure {
	if s == nil || s.ScanFailures == nil {
		return nil
	}
	return *s.ScanFailures
}

// SplitLegacySyncScanResultJSON 将 v74 及之前单列 scan_result JSON 拆分为热列摘要与冷列失败明细。
// 空值/空白/JSON null 均返回 nil, nil, nil；零失败任务仅返回 summaryJSON，failuresJSON 为 nil（落库 SQL NULL）。
func SplitLegacySyncScanResultJSON(raw *string) (summaryJSON *string, failuresJSON *string, err error) {
	if raw == nil {
		return nil, nil, nil
	}
	trimmed := strings.TrimSpace(*raw)
	if trimmed == "" {
		return nil, nil, nil
	}
	var parsed *realtime.SyncScanResult
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil, nil, fmt.Errorf("解析旧扫描结果 JSON 失败：%w", err)
	}
	if parsed == nil {
		return nil, nil, nil
	}
	summaryBytes, err := json.Marshal(parsed.Summary())
	if err != nil {
		return nil, nil, fmt.Errorf("编码扫描摘要 JSON 失败：%w", err)
	}
	summaryText := string(summaryBytes)
	summaryJSON = &summaryText
	if len(parsed.Failures) > 0 {
		failuresBytes, err := json.Marshal(parsed.Failures)
		if err != nil {
			return nil, nil, fmt.Errorf("编码扫描失败明细 JSON 失败：%w", err)
		}
		failuresText := string(failuresBytes)
		failuresJSON = &failuresText
	}
	return summaryJSON, failuresJSON, nil
}

// SyncTaskEventPayload 生成同步任务结构化事件数据。
func (s *Sync) SyncTaskEventPayload() realtime.SyncTaskEventPayload {
	return realtime.SyncTaskEventPayload{
		LedgerStatus:      s.LedgerStatus,
		LedgerFinishedAt:  s.LedgerFinishedAt,
		LedgerError:       s.LedgerError,
		ScanResult:        s.ScanSummary,
		SyncID:            s.ID,
		SyncPathID:        s.SyncPathId,
		Status:            int(s.Status),
		SubStatus:         int(s.SubStatus),
		Total:             s.Total,
		NewStrm:           s.NewStrm,
		NewMeta:           s.NewMeta,
		NewUpload:         s.NewUpload,
		FinishAt:          s.FinishAt,
		NetFileStartAt:    s.NetFileStartAt,
		NetFileFinishAt:   s.NetFileFinishAt,
		LocalFileStartAt:  s.LocalFileStartAt,
		LocalFileFinishAt: s.LocalFileFinishAt,
		LogPath:           SyncLogRelativePath(s.ID),
		CreatedAt:         s.CreatedAt,
		UpdatedAt:         s.UpdatedAt,
		LocalPath:         s.LocalPath,
		RemotePath:        s.RemotePath,
		FailReason:        s.FailReason,

		NetFileDurationMs:    s.NetFileDurationMs,
		LocalFileDurationMs:  s.LocalFileDurationMs,
		GenerationDurationMs: s.GenerationDurationMs,
		TotalDurationMs:      s.TotalDurationMs,
	}
}

func (s *Sync) broadcastSyncTaskEvent(eventType string) {
	if s == nil || s.ID == 0 {
		return
	}
	realtime.BroadcastSyncTaskEvent(eventType, s.SyncTaskEventPayload())
}

// Complete 持久化生成完成结果，保留直接调用方的兼容入口。
func (s *Sync) Complete(ctx context.Context, sourceType SourceType) error {
	return s.FinishGeneration(ctx, sourceType, SyncStatusCompleted, "", false)
}

// FinishGeneration 将前台结果和成功水位原子提交，再发布事件及原条件通知。
func (s *Sync) FinishGeneration(ctx context.Context, sourceType SourceType, status SyncStatus, reason string, advanceWatermark bool) error {
	if err := s.SaveGeneration(ctx, status, reason, advanceWatermark); err != nil {
		return err
	}
	s.NotifyGeneration(ctx, sourceType)
	return nil
}

// SaveGeneration 只提交生成结果及成功水位，通知和日志生命周期由执行器拥有。
func (s *Sync) SaveGeneration(ctx context.Context, status SyncStatus, reason string, advanceWatermark bool, timings ...*SyncTiming) error {
	release, err := syncRecordEvents.acquire(ctx, s.ID)
	if err != nil {
		return err
	}
	defer release()
	if !status.IsTerminal() {
		return fmt.Errorf("无效的生成终态：%d", status)
	}
	completed := *s
	if completed.LedgerStatus == nil {
		ledgerStatus := realtime.SyncLedgerNotRequired
		completed.LedgerStatus = &ledgerStatus
	}
	if *completed.LedgerStatus != realtime.SyncLedgerNotRequired && *completed.LedgerStatus != realtime.SyncLedgerPending {
		return fmt.Errorf("无效的初始后台状态：%s", *completed.LedgerStatus)
	}
	completed.LedgerFinishedAt, completed.LedgerError = nil, ""
	reason = helpers.RedactSensitiveLog(reason)
	completed.Status, completed.FailReason = status, reason
	now := time.Now()
	completed.FinishAt = now.UTC().UnixMilli()
	completed.LocalFileFinishAt = completed.FinishAt
	if timing := firstSyncTiming(timings); timing != nil {
		completed.GenerationDurationMs = syncElapsedMs(timing.StartedAt, now)
		if !timing.LocalFileStartedAt.IsZero() {
			completed.LocalFileDurationMs = syncElapsedMs(timing.LocalFileStartedAt, now)
		} else if !timing.NetFileStartedAt.IsZero() {
			completed.NetFileFinishAt = completed.FinishAt
			completed.NetFileDurationMs = syncElapsedMs(timing.NetFileStartedAt, now)
		}
	}
	if *completed.LedgerStatus == realtime.SyncLedgerNotRequired {
		completed.TotalDurationMs = completed.GenerationDurationMs
	}
	err = db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&completed).Where("id = ? AND status IN (?, ?)", s.ID, SyncStatusPending, SyncStatusInProgress).
			Select("status", "failure_reason", "finished_at", "remote_scan_finished_at", "local_diff_finished_at", "net_file_duration_ms", "local_file_duration_ms", "generation_duration_ms", "total_duration_ms", "total_files", "new_strm_count", "new_meta_count", "new_upload_count", "is_full_sync", "scan_summary_json", "scan_failures_json", "ledger_status", "ledger_finished_at", "ledger_error", "updated_at").Updates(&completed)
		if err := syncUpdateError(result); err != nil {
			return err
		}
		if advanceWatermark && status == SyncStatusCompleted {
			changes := map[string]any{"last_sync_at": completed.FinishAt}
			if completed.IsFullSync {
				changes["is_full_sync"] = false
			}
			result = tx.Model(&SyncPath{}).Where("id = ?", s.SyncPathId).Updates(changes)
			if err := syncUpdateError(result); err != nil {
				return fmt.Errorf("保存同步成功水位失败：%w", err)
			}
		}
		return nil
	})
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("保存同步结果失败：%v", err)
		}
		return err
	}
	s.Status, s.FailReason, s.FinishAt, s.LocalFileFinishAt, s.UpdatedAt = completed.Status, completed.FailReason, completed.FinishAt, completed.LocalFileFinishAt, completed.UpdatedAt
	s.ScanSummary, s.ScanFailures = completed.ScanSummary, completed.ScanFailures
	s.LedgerStatus, s.LedgerFinishedAt, s.LedgerError = completed.LedgerStatus, completed.LedgerFinishedAt, completed.LedgerError
	s.NetFileFinishAt, s.NetFileDurationMs, s.LocalFileDurationMs = completed.NetFileFinishAt, completed.NetFileDurationMs, completed.LocalFileDurationMs
	s.GenerationDurationMs, s.TotalDurationMs = completed.GenerationDurationMs, completed.TotalDurationMs
	s.broadcastSyncTaskEvent(realtime.EventSyncTaskUpdated)
	return nil
}

// BuildGenerationNotification 按既有条件构造生成结果通知；不满足发送条件时返回 nil。
func (s *Sync) BuildGenerationNotification(sourceType SourceType) *Notification {
	if s == nil || !s.Status.IsTerminal() || s.FinishAt <= 0 {
		return nil
	}
	status, reason := s.Status, s.FailReason
	if status == SyncStatusCompleted {
		if s.NewUpload > 0 || s.NewMeta > 0 || s.NewStrm > 0 {
			return &Notification{Type: SyncFinished, Title: fmt.Sprintf("✅ %s %s STRM 生成完成", sourceType.String(), s.RemotePath), Content: fmt.Sprintf("📊 生成耗时：%s，生成 STRM：%s，下载：%s，上传：%s\n⏰ 时间：%s", s.GetDuration(), helpers.IntToString(s.NewStrm), helpers.IntToString(s.NewMeta), helpers.IntToString(s.NewUpload), time.Now().Format("2006-01-02 15:04:05")), Timestamp: time.Now(), Priority: NormalPriority}
		}
		return nil
	}
	return &Notification{Type: SyncError, Title: "❌ STRM 生成" + SyncStatusText[status], Content: fmt.Sprintf("🔍 %s\n⏰ 时间：%s", reason, time.Now().Format("2006-01-02 15:04:05")), Timestamp: time.Now(), Priority: HighPriority}
}

// NotifyGeneration 按既有条件通过已注册通知钩子发送已保存的生成结果，不等待或修改账本状态。
func (s *Sync) NotifyGeneration(ctx context.Context, sourceType SourceType) {
	notif := s.BuildGenerationNotification(sourceType)
	if notif == nil {
		return
	}
	if err := sendNotification(ctx, notif); err != nil {
		helpers.AppLogger.Errorf("发送同步结果通知失败：%v", err)
	}
}

// UpdateLedger 只推进尚在途的后台状态，以持久化的生成快照发布结果。
func (s *Sync) UpdateLedger(ctx context.Context, status realtime.SyncLedgerStatus, finishedAt *time.Time, reason string, timings ...*SyncTiming) error {
	release, err := syncRecordEvents.acquire(ctx, s.ID)
	if err != nil {
		return err
	}
	defer release()
	allowed := []realtime.SyncLedgerStatus{realtime.SyncLedgerPending, realtime.SyncLedgerRunning}
	switch status {
	case realtime.SyncLedgerRunning:
		if finishedAt != nil {
			return errors.New("同步文件记录仍在更新，不能记录结束时间")
		}
		allowed = allowed[:1]
	case realtime.SyncLedgerCompleted, realtime.SyncLedgerFailed:
		if finishedAt == nil || finishedAt.UnixMilli() <= 0 {
			return errors.New("同步文件记录更新结束时必须记录实际结束时间")
		}
	case realtime.SyncLedgerInterrupted:
		if finishedAt != nil && finishedAt.UnixMilli() <= 0 {
			return errors.New("同步文件记录更新结束时间必须为正值或未知")
		}
	default:
		return fmt.Errorf("无效的同步文件记录更新状态：%s", status)
	}
	if status == realtime.SyncLedgerRunning || status == realtime.SyncLedgerCompleted {
		reason = ""
	}
	updated := Sync{LedgerStatus: &status, LedgerError: helpers.RedactSensitiveLog(reason)}
	if finishedAt != nil {
		unixMs := finishedAt.UTC().UnixMilli()
		updated.LedgerFinishedAt = &unixMs
		if timing := firstSyncTiming(timings); timing != nil {
			updated.TotalDurationMs = syncElapsedMs(timing.StartedAt, *finishedAt)
		}
	}
	var persisted Sync
	err = db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&updated).Where("id = ? AND ledger_status IN ? AND status BETWEEN ? AND ?", s.ID, allowed, SyncStatusCompleted, SyncStatusCancelled).
			Select("ledger_status", "ledger_finished_at", "ledger_error", "total_duration_ms", "updated_at").Updates(&updated)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			var count int64
			if err := tx.Model(&Sync{}).Where("id = ?", s.ID).Count(&count).Error; err != nil {
				return err
			}
			if count == 0 {
				return ErrSyncLedgerRecordDeleted
			}
			return errors.New("同步文件记录更新状态已变更，不能继续更新状态")
		}
		return tx.Omit("scan_failures_json").First(&persisted, s.ID).Error
	})
	if err != nil {
		return err
	}
	s.LedgerStatus, s.LedgerFinishedAt, s.LedgerError, s.UpdatedAt = persisted.LedgerStatus, persisted.LedgerFinishedAt, persisted.LedgerError, persisted.UpdatedAt
	s.TotalDurationMs = persisted.TotalDurationMs
	persisted.broadcastSyncTaskEvent(realtime.EventSyncTaskUpdated)
	return nil
}

// InterruptRunningSyncLedgers 仅在服务启动时标记未知退出的旧账本，不推断时间或触发重扫。
func InterruptRunningSyncLedgers(ctx context.Context) error {
	return db.Db.WithContext(ctx).Model(&Sync{}).
		Where("ledger_status IN ?", []realtime.SyncLedgerStatus{realtime.SyncLedgerPending, realtime.SyncLedgerRunning}).
		Updates(map[string]any{
			"ledger_status":      realtime.SyncLedgerInterrupted,
			"ledger_finished_at": nil,
			"total_duration_ms":  nil,
			"ledger_error":       "服务中断，未记录同步文件记录更新的实际结束时间",
		}).Error
}

func (s *Sync) Failed(ctx context.Context, reason string) error {
	return s.FinishGeneration(ctx, "", SyncStatusFailed, reason, false)
}

// IsTerminal 判断前台生成结果是否已收敛。
func (status SyncStatus) IsTerminal() bool {
	return status >= SyncStatusCompleted && status <= SyncStatusCancelled
}

func (s *Sync) GetDuration() string {
	return helpers.FormatDurationMs(s.FinishAt - s.CreatedAt)
}

// syncElapsedMs 只使用本轮保留的计时起点，历史记录不能从整秒时间恢复精度。
func syncElapsedMs(start, finish time.Time) *int64 {
	if start.IsZero() {
		return nil
	}
	elapsed := finish.Sub(start).Milliseconds()
	return &elapsed
}

// UpdateProgress 更新同步任务运行中计数。
func (s *Sync) UpdateProgress(ctx context.Context, total, newStrm, newMeta, newUpload int) error {
	release, err := syncRecordEvents.acquire(ctx, s.ID)
	if err != nil {
		return err
	}
	defer release()
	progress := Sync{
		Total:     total,
		NewStrm:   newStrm,
		NewMeta:   newMeta,
		NewUpload: newUpload,
	}
	result := db.Db.WithContext(ctx).Model(&progress).Where("id = ?", s.ID).
		Select("total_files", "new_strm_count", "new_meta_count", "new_upload_count", "updated_at").Updates(&progress)
	if err := syncUpdateError(result); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("更新同步进度失败：%v", err)
		}
		return err
	}
	s.Total, s.NewStrm, s.NewMeta, s.NewUpload = total, newStrm, newMeta, newUpload
	s.UpdatedAt = progress.UpdatedAt
	s.broadcastSyncTaskEvent(realtime.EventSyncTaskUpdated)
	return nil
}

// 修改同步任务的状态
func (s *Sync) UpdateStatus(ctx context.Context, status SyncStatus) error {
	release, err := syncRecordEvents.acquire(ctx, s.ID)
	if err != nil {
		return err
	}
	defer release()
	// 回写数据库
	updated := Sync{
		Status:            status,
		FailReason:        s.FailReason,
		FinishAt:          s.FinishAt,
		LocalFileFinishAt: s.LocalFileFinishAt,
		Total:             s.Total,
		NewStrm:           s.NewStrm,
		NewMeta:           s.NewMeta,
		NewUpload:         s.NewUpload,
	}
	result := db.Db.WithContext(ctx).Model(&updated).Where("id = ?", s.ID).
		Select("status", "failure_reason", "finished_at", "local_diff_finished_at", "total_files", "new_strm_count", "new_meta_count", "new_upload_count", "updated_at").Updates(&updated)
	if err := syncUpdateError(result); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("更新同步状态失败：%v", err)
		}
		return err
	}
	s.Status, s.UpdatedAt = status, updated.UpdatedAt
	s.broadcastSyncTaskEvent(realtime.EventSyncTaskUpdated)
	return nil
}

func (s *Sync) UpdateSubStatus(ctx context.Context, subStatus SyncSubStatus, timings ...*SyncTiming) error {
	release, err := syncRecordEvents.acquire(ctx, s.ID)
	if err != nil {
		return err
	}
	defer release()
	timing := firstSyncTiming(timings)
	s.SubStatus = subStatus
	now := time.Now()
	nowMs := now.UTC().UnixMilli()
	var updateSync Sync
	switch subStatus {
	case SyncSubStatusProcessNetFileList:
		s.NetFileStartAt = nowMs
		if timing != nil {
			timing.NetFileStartedAt = now
		}
		updateSync = Sync{
			SubStatus:      subStatus,
			NetFileStartAt: s.NetFileStartAt,
		}
	case SyncSubStatusProcessLocalFileList:
		s.NetFileFinishAt = nowMs
		s.LocalFileStartAt = s.NetFileFinishAt
		if timing != nil {
			timing.LocalFileStartedAt = now
			s.NetFileDurationMs = syncElapsedMs(timing.NetFileStartedAt, now)
		}
		updateSync = Sync{
			SubStatus:         subStatus,
			NetFileFinishAt:   s.NetFileFinishAt,
			LocalFileStartAt:  s.LocalFileStartAt,
			NetFileDurationMs: s.NetFileDurationMs,
		}
	}
	result := db.Db.WithContext(ctx).Model(&updateSync).Where("id = ?", s.ID).Updates(&updateSync)
	if err := syncUpdateError(result); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("更新同步子状态失败：%v", err)
		}
		return err
	}
	s.UpdatedAt = updateSync.UpdatedAt
	s.broadcastSyncTaskEvent(realtime.EventSyncTaskUpdated)
	return nil
}

func syncUpdateError(result *gorm.DB) error {
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrSyncRecordNotFound
	}
	return nil
}

// NewSyncLogger 为指定同步任务创建独立日志文件句柄，生命周期由执行器管理。
func NewSyncLogger(syncID uint) *helpers.QLogger {
	logDir := filepath.Join(helpers.ConfigDir, helpers.SyncLogDir())
	os.MkdirAll(logDir, 0755)
	logFileName := filepath.Join(helpers.SyncLogDir(), helpers.SyncLogFileName(syncID))
	logger := helpers.NewLogger(logFileName, true, false)
	logger.Debugf("创建同步日志文件：%s", logFileName)
	return logger
}

func GetSyncByID(id uint) (*Sync, error) {
	sync := &Sync{}
	if err := db.Db.First(sync, id).Error; err != nil {
		return nil, err
	}
	return sync, nil
}

// 获取最后一个同步任务
func GetLastSyncTask() *Sync {
	var sync Sync
	if err := db.Db.Order("id desc").First(&sync).Error; err != nil {
		helpers.AppLogger.Errorf("获取最后一个同步任务失败：%v", err)
		return nil
	}
	return &sync
}

func FailAllRunningSyncTasks() {

	// 查找所有运行中的同步任务
	var runningSyncs []Sync
	if err := db.Db.Where("status IN (?, ?)", SyncStatusPending, SyncStatusInProgress).Find(&runningSyncs).Error; err != nil {
		helpers.AppLogger.Errorf("查询运行中的同步任务失败：%v", err)
		return
	}

	if len(runningSyncs) == 0 {
		return
	}

	helpers.AppLogger.Infof("发现 %d 个运行中的同步任务，将设置为失败状态", len(runningSyncs))

	// 批量更新状态为失败
	if err := db.Db.Model(&Sync{}).Where("status IN (?, ?)", SyncStatusPending, SyncStatusInProgress).Updates(map[string]any{
		"status": SyncStatusFailed,
	}).Error; err != nil {
		helpers.AppLogger.Errorf("批量更新运行中的同步任务状态失败：%v", err)
		return
	}
	syncPathIDs := make([]uint, 0, len(runningSyncs))
	for _, record := range runningSyncs {
		syncPathIDs = append(syncPathIDs, record.SyncPathId)
	}
	// 保留既有前台遗留任务的启动恢复语义。
	if err := db.Db.Model(&SyncPath{}).Where("id IN ?", syncPathIDs).Update("is_full_sync", false).Error; err != nil {
		helpers.AppLogger.Errorf("批量更新同步路径状态失败：%v", err)
		return
	}
	helpers.AppLogger.Infof("成功将 %d 个运行中的同步任务设置为失败状态", len(runningSyncs))
}

// 删除已完成或失败的同步记录和相关文件
func DeleteSyncRecordById(id uint) error {
	return deleteSyncRecordById(id, true)
}

// 删除临时同步记录和相关文件
func DeleteTemporarySyncRecordById(id uint) error {
	return deleteSyncRecordById(id, false)
}

func deleteSyncRecordById(id uint, requireFinished bool) error {
	return deleteSyncRecordByIdWithDB(context.Background(), db.Db, id, requireFinished)
}

func deleteSyncRecordByIdWithDB(ctx context.Context, conn *gorm.DB, id uint, requireFinished bool) error {
	if conn == nil {
		return errors.New("数据库连接为空")
	}
	release, err := syncRecordEvents.acquire(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	existing := &Sync{}
	if err := conn.WithContext(ctx).Omit("scan_failures_json").First(existing, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("%w：%d", ErrSyncRecordNotFound, id)
		}
		return fmt.Errorf("查询同步记录失败：%w", err)
	}
	if requireFinished && !canDeleteSyncRecord(existing.Status) {
		return fmt.Errorf("%w：%s", ErrSyncRecordNotDeletable, syncStatusText(existing.Status))
	}
	if err := conn.WithContext(ctx).Delete(&Sync{}, id).Error; err != nil {
		return fmt.Errorf("删除同步记录失败：%w", err)
	}

	payload := existing.SyncTaskEventPayload()
	payload.Deleted = true
	realtime.BroadcastSyncTaskEvent(realtime.EventSyncTaskDeleted, payload)

	// 删除相关的日志和同步结果文件
	removeSyncLogFile(SyncLogFullPath(id))
	removeSyncLogFile(LegacySyncLogFullPath(id))
	if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("删除同步记录成功：%d", id)
	}
	return nil
}

func canDeleteSyncRecord(status SyncStatus) bool {
	return status.IsTerminal()
}

func terminalSyncStatuses() []SyncStatus {
	return []SyncStatus{
		SyncStatusCompleted,
		SyncStatusFailed,
		SyncStatusPartial,
		SyncStatusIncomplete,
		SyncStatusCancelled,
	}
}

func syncStatusText(status SyncStatus) string {
	if text, ok := SyncStatusText[status]; ok {
		return text
	}
	return fmt.Sprintf("未知状态(%d)", status)
}

func removeSyncLogFile(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("删除同步日志文件失败：%s，%v", path, err)
		}
	}
}

// ClearExpiredSyncRecordsWithDB 仅清理指定截止时间之前的终态同步记录及对应同步日志，绝不删除待处理或进行中的同步记录。
func ClearExpiredSyncRecordsWithDB(ctx context.Context, conn *gorm.DB, cutoff int64) (int64, error) {
	if conn == nil {
		return 0, errors.New("数据库连接为空")
	}
	var deleted int64
	var lastID uint
	activeLedgerStatuses := []realtime.SyncLedgerStatus{
		realtime.SyncLedgerPending,
		realtime.SyncLedgerRunning,
	}
	for {
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
		var expiredIDs []uint
		if err := conn.WithContext(ctx).Model(&Sync{}).
			Where("id > ? AND created_at < ? AND status IN ? AND (ledger_status IS NULL OR ledger_status NOT IN ?)",
				lastID, cutoff, terminalSyncStatuses(), activeLedgerStatuses).
			Order("id ASC").
			Limit(500).
			Pluck("id", &expiredIDs).Error; err != nil {
			return deleted, err
		}
		if len(expiredIDs) == 0 {
			break
		}
		for _, id := range expiredIDs {
			lastID = id
			if err := ctx.Err(); err != nil {
				return deleted, err
			}
			if err := deleteSyncRecordByIdWithDB(ctx, conn, id, true); err != nil {
				if errors.Is(err, ErrSyncRecordNotFound) || errors.Is(err, ErrSyncRecordNotDeletable) {
					continue
				}
				return deleted, err
			}
			deleted++
		}
		if len(expiredIDs) < 500 {
			break
		}
	}
	return deleted, nil
}

// 清除过期的终态同步记录和相关文件，默认保留最近 7 天的记录
func ClearExpiredSyncRecords(days int) {
	ClearExpiredSyncRecordsContext(context.Background(), days)
}

// ClearExpiredSyncRecordsContext 按上下文清理过期的终态同步记录和孤儿同步日志，支持停机与维护排空取消。
func ClearExpiredSyncRecordsContext(ctx context.Context, days int) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -days).UTC().UnixMilli()
	deleted, err := ClearExpiredSyncRecordsWithDB(ctx, db.Db, cutoff)
	if err != nil {
		if helpers.AppLogger != nil && !errors.Is(err, context.Canceled) {
			helpers.AppLogger.Errorf("清理过期的同步记录失败：%v", err)
		}
	} else if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("清理过期终态同步记录完成：deleted=%d", deleted)
	}
	if ctx.Err() != nil {
		return
	}
	if err := clearOrphanSyncLogs(ctx); err != nil {
		if helpers.AppLogger != nil && !errors.Is(err, context.Canceled) {
			helpers.AppLogger.Warnf("清理孤立同步日志失败：%s", helpers.SafeLogError(err))
		}
	}
}

func CreateSync(syncPathId uint, sourcePath, sourcePathId, targetPath string) *Sync {
	// 新建同步任务
	now := helpers.NowUnixMilli()
	sync := &Sync{
		BaseModel:  BaseModel{CreatedAt: now},
		SyncPathId: syncPathId,
		Status:     SyncStatusPending,
		SubStatus:  SyncSubStatusNone,
		FileOffset: 0,
		Total:      0,
		NewStrm:    0,
		NewMeta:    0,
		LocalPath:  targetPath,
		RemotePath: sourcePath,
		BaseCid:    sourcePathId,
		FailReason: "",
		IsFullSync: false,
	}
	if err := db.Db.Save(sync).Error; err != nil {
		helpers.AppLogger.Errorf("创建同步任务失败：%v", err)
		return nil
	}
	// 创建后按同一 ID 重新读取，避免并发清理后发布迟到的创建事件。
	release, err := syncRecordEvents.acquire(context.Background(), sync.ID)
	if err != nil {
		return sync
	}
	defer release()
	var persisted Sync
	if err := db.Db.Omit("scan_failures_json").First(&persisted, sync.ID).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			helpers.AppLogger.Errorf("读取新建同步任务失败：%v", err)
		}
		return sync
	}
	persisted.broadcastSyncTaskEvent(realtime.EventSyncTaskCreated)
	return sync
}

// GetTodaySuccessfulFullSyncByPathID 只接受服务器当地自然日内已完成的全量任务。
func GetTodaySuccessfulFullSyncByPathID(ctx context.Context, syncPathID, currentSyncID uint, now time.Time) (*Sync, error) {
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var record Sync
	err := db.Db.WithContext(ctx).Where("sync_path_id = ? AND id <> ? AND status = ? AND is_full_sync = ? AND finished_at >= ? AND finished_at < ?", syncPathID, currentSyncID, SyncStatusCompleted, true, start.UnixMilli(), start.AddDate(0, 0, 1).UnixMilli()).First(&record).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &record, nil
}
