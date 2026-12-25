package models

import (
	"context"
	"encoding/json"
	"strings"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/realtime"
)

// SyncTaskView 是同步记录列表投影视图；直接携带热列 ScanSummary（序列化为 scan_result），绝不读取冷列 scan_failures_json。
type SyncTaskView = Sync

// syncListFallbackColumns 当 GORM Schema 未解析时显式投影的轻量列，保留热列 scan_summary_json，严格排除冷列 scan_failures_json。
var syncListFallbackColumns = []string{
	"id",
	"created_at",
	"updated_at",
	"ledger_status",
	"ledger_finished_at",
	"ledger_error",
	"scan_summary_json",
	"sync_path_id",
	"status",
	"sub_status",
	"file_offset",
	"total_files",
	"finished_at",
	"new_strm_count",
	"new_meta_count",
	"new_upload_count",
	"remote_scan_started_at",
	"remote_scan_finished_at",
	"local_diff_started_at",
	"local_diff_finished_at",
	"local_path",
	"remote_path",
	"remote_root_id",
	"failure_reason",
	"is_full_sync",
	"net_file_duration_ms",
	"local_file_duration_ms",
	"generation_duration_ms",
	"total_duration_ms",
}

func syncListSelectColumns(query *gorm.DB) []string {
	stmt := query.Session(&gorm.Session{})
	_ = stmt.Statement.Parse(&Sync{})
	if stmt.Statement.Schema == nil {
		cols := make([]string, len(syncListFallbackColumns))
		copy(cols, syncListFallbackColumns)
		return cols
	}
	cols := make([]string, 0, len(stmt.Statement.Schema.DBNames))
	for _, col := range stmt.Statement.Schema.DBNames {
		if col == "scan_failures_json" {
			continue
		}
		cols = append(cols, col)
	}
	return cols
}

// GetSyncTaskState 仅排除冷列 scan_failures_json，带出热列 ScanSummary，供详情首屏、状态流和降级轮询使用。
func GetSyncTaskState(ctx context.Context, id uint) (*Sync, error) {
	var task Sync
	if err := db.Db.WithContext(ctx).Omit("scan_failures_json").First(&task, id).Error; err != nil {
		return nil, err
	}
	return &task, nil
}

// GetSyncScanSummary 仅读取单条记录的热列扫描摘要，完全不触碰冷列 scan_failures_json。
func GetSyncScanSummary(ctx context.Context, id uint) (*realtime.SyncScanSummary, error) {
	var row struct {
		ScanSummaryJSON *string `gorm:"column:scan_summary_json"`
	}
	if err := db.Db.WithContext(ctx).Model(&Sync{}).Select("scan_summary_json").First(&row, id).Error; err != nil {
		return nil, err
	}
	return decodeSyncSummary(row.ScanSummaryJSON)
}

func hasNonNullJSON(raw *string) bool {
	if raw == nil {
		return false
	}
	trimmed := strings.TrimSpace(*raw)
	return trimmed != "" && trimmed != "null"
}

func decodeSyncSummary(raw *string) (*realtime.SyncScanSummary, error) {
	if !hasNonNullJSON(raw) {
		return nil, nil
	}
	var result *realtime.SyncScanSummary
	err := json.Unmarshal([]byte(*raw), &result)
	return result, err
}

// GetSyncRecordViews 分页读取同步记录列表，投影含热列 scan_summary_json 的轻量列并排除冷列 scan_failures_json。
func GetSyncRecordViews(ctx context.Context, page, pageSize int) ([]SyncTaskView, int64, error) {
	var total int64
	query := db.Db.WithContext(ctx).Model(&Sync{})
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var records []SyncTaskView
	if err := query.Select(syncListSelectColumns(query)).Offset((page - 1) * pageSize).Limit(pageSize).Order("id DESC").Find(&records).Error; err != nil {
		return nil, 0, err
	}
	return records, total, nil
}

// GetSyncFailurePage 只向客户端返回一页失败明细；零失败任务因 scan_failures_json 为 NULL 无需反序列化。
func GetSyncFailurePage(ctx context.Context, id uint, offset, limit int) ([]realtime.SyncScanFailure, int, bool, error) {
	var row struct {
		ID               uint    `gorm:"column:id"`
		ScanSummaryJSON  *string `gorm:"column:scan_summary_json"`
		ScanFailuresJSON *string `gorm:"column:scan_failures_json"`
	}
	if err := db.Db.WithContext(ctx).Model(&Sync{}).Select("id", "scan_summary_json", "scan_failures_json").First(&row, id).Error; err != nil {
		return nil, 0, false, err
	}
	hasSummary := hasNonNullJSON(row.ScanSummaryJSON)
	hasFailures := hasNonNullJSON(row.ScanFailuresJSON)
	recorded := hasSummary || hasFailures
	if !hasFailures {
		return []realtime.SyncScanFailure{}, 0, recorded, nil
	}
	var failures []realtime.SyncScanFailure
	if err := json.Unmarshal([]byte(*row.ScanFailuresJSON), &failures); err != nil {
		return nil, 0, recorded, err
	}
	if offset < 0 {
		offset = 0
	}
	if limit < 0 {
		limit = 0
	}
	total := len(failures)
	start := min(offset, total)
	if start == total {
		return []realtime.SyncScanFailure{}, total, true, nil
	}
	return failures[start : start+min(limit, total-start)], total, true, nil
}
