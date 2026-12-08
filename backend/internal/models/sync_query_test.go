package models

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/realtime"
)

func TestSyncDisplayQueriesKeepDetailsOutOfSummary(t *testing.T) {
	setupSyncDeleteTestDB(t)
	failures := make([]realtime.SyncScanFailure, 10001)
	for i := range failures {
		failures[i] = realtime.SyncScanFailure{Kind: "file", Path: fmt.Sprintf("/%d.mkv", i), Reason: "write failed"}
	}
	failures[10000].Kind = "directory"
	task := &Sync{
		Status:     SyncStatusIncomplete,
		LocalPath:  "/local/media",
		RemotePath: "/remote/media",
		Total:      10001,
		ScanResult: &realtime.SyncScanResult{
			SucceededFiles: 12,
			FailedFiles:    10000,
			SkippedFiles:   3,
			Failures:       failures,
			CleanupStatus:  "partial",
		},
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}

	var listSelectSQLs []string
	const cbName = "inspect_sync_list_projection"
	if err := db.Db.Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "syncs" {
			sqlText := tx.Statement.SQL.String()
			if strings.Contains(strings.ToUpper(sqlText), "ORDER BY") {
				listSelectSQLs = append(listSelectSQLs, sqlText)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(cbName) })

	state, err := GetSyncTaskState(t.Context(), task.ID)
	if err != nil || state.ScanResult != nil || state.Status != task.Status {
		t.Fatalf("state=%+v err=%v", state, err)
	}

	views, total, err := GetSyncRecordViews(t.Context(), 1, 50)
	if err != nil || total != 1 || len(views) != 1 {
		t.Fatalf("views=%+v total=%d err=%v", views, total, err)
	}
	if views[0].Sync.ScanResult != nil || views[0].ScanResult != nil {
		t.Fatalf("列表投影不应加载 scan_result：sync=%+v view=%+v", views[0].Sync.ScanResult, views[0].ScanResult)
	}
	if views[0].ID != task.ID || views[0].LocalPath != task.LocalPath || views[0].RemotePath != task.RemotePath || views[0].Total != task.Total {
		t.Fatalf("列表投影缺少轻量字段：%+v", views[0])
	}
	if len(listSelectSQLs) == 0 {
		t.Fatal("未捕获到列表查询 SQL")
	}
	for _, sqlText := range listSelectSQLs {
		if strings.Contains(strings.ToLower(sqlText), "scan_result") {
			t.Fatalf("列表查询 SQL 不应包含 scan_result 列：%s", sqlText)
		}
	}

	body, err := json.Marshal(views)
	if err != nil || strings.Contains(string(body), "failures") {
		t.Fatalf("summary contains detail: %s err=%v", body, err)
	}

	// 单条详情查询必须仍完整返回 scan_result、摘要与失败明细。
	full, err := GetSyncByID(task.ID)
	if err != nil || full.ScanResult == nil || full.ScanResult.FailedFiles != 10000 || len(full.ScanResult.Failures) != 10001 {
		t.Fatalf("GetSyncByID 未返回完整 scan_result：full=%+v err=%v", full, err)
	}
	summary, err := GetSyncScanSummary(t.Context(), task.ID)
	if err != nil || summary == nil || summary.CleanupStatus != "partial" || summary.FailedFiles != 10000 {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	page, count, recorded, err := GetSyncFailurePage(t.Context(), task.ID, 10000, 100)
	if err != nil || !recorded || count != 10001 || len(page) != 1 || page[0].Kind != "directory" {
		t.Fatalf("page=%+v count=%d recorded=%v err=%v", page, count, recorded, err)
	}
	page, _, _, err = GetSyncFailurePage(t.Context(), task.ID, 20000, 100)
	if err != nil || len(page) != 0 {
		t.Fatalf("past end: %v %v", page, err)
	}

	// 即使 scan_result 损坏为非法 JSON，不读取该列的列表和状态查询也必须正常返回，仅单条摘要查询报错。
	if err := db.Db.Model(&Sync{}).Where("id = ?", task.ID).Update("scan_result", "invalid JSON").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := GetSyncTaskState(t.Context(), task.ID); err != nil {
		t.Fatalf("basic information depends on JSON: %v", err)
	}
	if gotViews, gotTotal, err := GetSyncRecordViews(t.Context(), 1, 50); err != nil || gotTotal != 1 || len(gotViews) != 1 || gotViews[0].ScanResult != nil {
		t.Fatalf("列表查询不应读取或解析 scan_result：views=%+v total=%d err=%v", gotViews, gotTotal, err)
	}
	if _, err := GetSyncScanSummary(t.Context(), task.ID); err == nil {
		t.Fatal("invalid result must report an error")
	}
}

func TestSyncQueryListProjectionExcludesScanResult(t *testing.T) {
	setupSyncDeleteTestDB(t)
	first := &Sync{
		Status:     SyncStatusCompleted,
		LocalPath:  "/local/a",
		RemotePath: "/remote/a",
		Total:      3,
		ScanResult: &realtime.SyncScanResult{
			SucceededFiles: 3,
			CleanupStatus:  "completed",
		},
	}
	second := &Sync{
		Status:     SyncStatusIncomplete,
		LocalPath:  "/local/b",
		RemotePath: "/remote/b",
		Total:      5,
		ScanResult: &realtime.SyncScanResult{
			SucceededFiles: 2,
			FailedFiles:    3,
			Failures:       []realtime.SyncScanFailure{{Kind: "file", Path: "/remote/b/1.mkv", Reason: "io error"}},
			CleanupStatus:  "partial",
		},
	}
	if err := db.Db.Create(first).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(second).Error; err != nil {
		t.Fatal(err)
	}

	var capturedSQL []string
	const cbName = "inspect_sync_query_list_projection"
	if err := db.Db.Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "syncs" {
			sqlText := tx.Statement.SQL.String()
			if strings.Contains(strings.ToUpper(sqlText), "ORDER BY") {
				capturedSQL = append(capturedSQL, sqlText)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(cbName) })

	views, total, err := GetSyncRecordViews(t.Context(), 1, 10)
	if err != nil {
		t.Fatalf("GetSyncRecordViews error: %v", err)
	}
	if total != 2 || len(views) != 2 {
		t.Fatalf("expected 2 sync views, got total=%d len=%d", total, len(views))
	}
	if len(capturedSQL) == 0 {
		t.Fatal("expected list SQL query to be captured")
	}
	for _, sqlText := range capturedSQL {
		if strings.Contains(strings.ToLower(sqlText), "scan_result") {
			t.Fatalf("list query must not project scan_result: %s", sqlText)
		}
	}
	for _, view := range views {
		if view.Sync.ScanResult != nil || view.ScanResult != nil {
			t.Fatalf("list view %d unexpectedly loaded scan_result", view.ID)
		}
	}

	detail, err := GetSyncByID(second.ID)
	if err != nil {
		t.Fatalf("GetSyncByID error: %v", err)
	}
	if detail.ScanResult == nil || detail.ScanResult.FailedFiles != 3 || len(detail.ScanResult.Failures) != 1 {
		t.Fatalf("detail query must still return full scan_result, got %+v", detail.ScanResult)
	}
}
