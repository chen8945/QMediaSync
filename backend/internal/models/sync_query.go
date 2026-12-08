package models

import (
	"context"
	"encoding/json"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/realtime"
)

// SyncTaskView 用于列表展示，ScanResult 在列表投影中保持为空，详细扫描摘要和失败明细由单条详情接口按需加载。
type SyncTaskView struct {
	Sync
	ScanResult *realtime.SyncScanSummary `json:"scan_result" gorm:"-"`
}

// syncListFallbackColumns 当 GORM Schema 未解析时显式投影的轻量列，严格排除重型 scan_result 文本列。
var syncListFallbackColumns = []string{
	"id",
	"created_at",
	"updated_at",
	"ledger_status",
	"ledger_finished_at",
	"ledger_error",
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
		if col == "scan_result" {
			continue
		}
		cols = append(cols, col)
	}
	return cols
}

// GetSyncTaskState 不加载结果 JSON，供详情首屏、状态流和降级轮询使用。
func GetSyncTaskState(ctx context.Context, id uint) (*Sync, error) {
	var task Sync
	if err := db.Db.WithContext(ctx).Omit("scan_result").First(&task, id).Error; err != nil {
		return nil, err
	}
	return &task, nil
}

// GetSyncScanSummary 只构造单条记录的扫描摘要；详情页按需读取 scan_result。
func GetSyncScanSummary(ctx context.Context, id uint) (*realtime.SyncScanSummary, error) {
	var row struct{ ScanResult *string }
	if err := db.Db.WithContext(ctx).Model(&Sync{}).Select("scan_result").First(&row, id).Error; err != nil {
		return nil, err
	}
	return decodeSyncSummary(row.ScanResult)
}

func decodeSyncSummary(raw *string) (*realtime.SyncScanSummary, error) {
	if raw == nil || *raw == "" {
		return nil, nil
	}
	var result *realtime.SyncScanSummary
	err := json.Unmarshal([]byte(*raw), &result)
	return result, err
}

// GetSyncRecordViews 分页读取同步记录列表，仅投影轻量列并排除 scan_result，避免翻页读取和反序列化大文本字段。
func GetSyncRecordViews(ctx context.Context, page, pageSize int) ([]SyncTaskView, int64, error) {
	var total int64
	query := db.Db.WithContext(ctx).Model(&Sync{})
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var records []Sync
	if err := query.Select(syncListSelectColumns(query)).Offset((page - 1) * pageSize).Limit(pageSize).Order("id DESC").Find(&records).Error; err != nil {
		return nil, 0, err
	}
	views := make([]SyncTaskView, 0, len(records))
	for _, record := range records {
		views = append(views, SyncTaskView{Sync: record})
	}
	return views, total, nil
}

// GetSyncFailurePage 只向客户端返回一页；单条详情按需读取并分页裁剪。
func GetSyncFailurePage(ctx context.Context, id uint, offset, limit int) ([]realtime.SyncScanFailure, int, bool, error) {
	var task Sync
	if err := db.Db.WithContext(ctx).Select("id", "scan_result").First(&task, id).Error; err != nil {
		return nil, 0, false, err
	}
	if task.ScanResult == nil {
		return []realtime.SyncScanFailure{}, 0, false, nil
	}
	total := len(task.ScanResult.Failures)
	start := min(offset, total)
	if start == total {
		return []realtime.SyncScanFailure{}, total, true, nil
	}
	return task.ScanResult.Failures[start:min(start+limit, total)], total, true, nil
}
