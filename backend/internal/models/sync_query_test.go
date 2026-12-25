package models

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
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
	}
	task.SetScanResult(&realtime.SyncScanResult{
		SucceededFiles: 12,
		FailedFiles:    10000,
		SkippedFiles:   3,
		Failures:       failures,
		CleanupStatus:  "partial",
	})
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}

	// 零失败任务仅写入 scan_summary_json，scan_failures_json 必须保持 SQL NULL。
	zeroFailTask := &Sync{
		Status:     SyncStatusCompleted,
		LocalPath:  "/local/clean",
		RemotePath: "/remote/clean",
		Total:      5,
	}
	zeroFailTask.SetScanResult(&realtime.SyncScanResult{
		SucceededFiles: 5,
		FailedFiles:    0,
		SkippedFiles:   0,
		Failures:       []realtime.SyncScanFailure{},
		CleanupStatus:  "completed",
	})
	if zeroFailTask.ScanFailures != nil {
		t.Fatalf("零失败任务不应填充 ScanFailures：%+v", zeroFailTask.ScanFailures)
	}
	if err := db.Db.Create(zeroFailTask).Error; err != nil {
		t.Fatal(err)
	}
	var zeroFailRaw sql.NullString
	if err := db.Db.Raw("SELECT scan_failures_json FROM syncs WHERE id = ?", zeroFailTask.ID).Row().Scan(&zeroFailRaw); err != nil || zeroFailRaw.Valid {
		t.Fatalf("零失败任务 scan_failures_json 应为 SQL NULL：%+v err=%v", zeroFailRaw, err)
	}
	zeroPage, zeroCount, zeroRecorded, err := GetSyncFailurePage(t.Context(), zeroFailTask.ID, 0, 100)
	if err != nil || !zeroRecorded || zeroCount != 0 || len(zeroPage) != 0 {
		t.Fatalf("零失败任务失败分页异常：page=%+v count=%d recorded=%v err=%v", zeroPage, zeroCount, zeroRecorded, err)
	}

	// 历史未记录任务两列均为 NULL，recorded=false。
	unrecordedTask := &Sync{Status: SyncStatusCompleted}
	if err := db.Db.Create(unrecordedTask).Error; err != nil {
		t.Fatal(err)
	}
	unrecPage, unrecCount, unrecRecorded, err := GetSyncFailurePage(t.Context(), unrecordedTask.ID, 0, 100)
	if err != nil || unrecRecorded || unrecCount != 0 || len(unrecPage) != 0 {
		t.Fatalf("未记录任务失败分页异常：page=%+v count=%d recorded=%v err=%v", unrecPage, unrecCount, unrecRecorded, err)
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
	if err != nil || state.ScanFailures != nil || state.ScanSummary == nil || state.ScanSummary.FailedFiles != 10000 || state.Status != task.Status {
		t.Fatalf("state=%+v err=%v", state, err)
	}

	views, total, err := GetSyncRecordViews(t.Context(), 1, 50)
	if err != nil || total != 3 || len(views) != 3 {
		t.Fatalf("views=%+v total=%d err=%v", views, total, err)
	}
	// 按 id DESC 排序，views[2] 为第一条带失败明细的任务。
	viewTask := views[2]
	if viewTask.ScanFailures != nil {
		t.Fatalf("列表投影不应加载 scan_failures_json：%+v", viewTask.ScanFailures)
	}
	if viewTask.ScanSummary == nil || viewTask.ScanSummary.FailedFiles != 10000 || viewTask.ScanSummary.CleanupStatus != "partial" {
		t.Fatalf("列表投影应包含热列 scan_summary_json：%+v", viewTask.ScanSummary)
	}
	if viewTask.ID != task.ID || viewTask.LocalPath != task.LocalPath || viewTask.RemotePath != task.RemotePath || viewTask.Total != task.Total {
		t.Fatalf("列表投影缺少轻量字段：%+v", viewTask)
	}
	if len(listSelectSQLs) == 0 {
		t.Fatal("未捕获到列表查询 SQL")
	}
	for _, sqlText := range listSelectSQLs {
		lowerSQL := strings.ToLower(sqlText)
		if strings.Contains(lowerSQL, "scan_failures_json") {
			t.Fatalf("列表查询 SQL 不应包含 scan_failures_json 列：%s", sqlText)
		}
		if !strings.Contains(lowerSQL, "scan_summary_json") {
			t.Fatalf("列表查询 SQL 应保留热列 scan_summary_json：%s", sqlText)
		}
	}

	body, err := json.Marshal(views)
	if err != nil || strings.Contains(string(body), "failures") || !strings.Contains(string(body), `"scan_result"`) || !strings.Contains(string(body), `"failed_files":10000`) {
		t.Fatalf("列表 JSON 契约异常: %s err=%v", body, err)
	}

	// 单条完整查询必须返回热列摘要与冷列失败明细。
	full, err := GetSyncByID(task.ID)
	if err != nil || full.ScanSummary == nil || full.ScanSummary.FailedFiles != 10000 || len(full.ScanFailureSlice()) != 10001 {
		t.Fatalf("GetSyncByID 未返回完整扫描结果：full=%+v err=%v", full, err)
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

	// 即使冷列 scan_failures_json 损坏为非法 JSON，列表、首屏状态与单条摘要查询均不受影响，仅失败明细分页报错。
	if err := db.Db.Model(&Sync{}).Where("id = ?", task.ID).Update("scan_failures_json", "invalid JSON").Error; err != nil {
		t.Fatal(err)
	}
	if stateAfter, err := GetSyncTaskState(t.Context(), task.ID); err != nil || stateAfter.ScanSummary == nil || stateAfter.ScanFailures != nil {
		t.Fatalf("状态查询不应依赖冷列 scan_failures_json：state=%+v err=%v", stateAfter, err)
	}
	if gotViews, gotTotal, err := GetSyncRecordViews(t.Context(), 1, 50); err != nil || gotTotal != 3 || len(gotViews) != 3 || gotViews[2].ScanSummary == nil {
		t.Fatalf("列表查询不应读取冷列 scan_failures_json：views=%+v total=%d err=%v", gotViews, gotTotal, err)
	}
	if gotSummary, err := GetSyncScanSummary(t.Context(), task.ID); err != nil || gotSummary == nil || gotSummary.FailedFiles != 10000 {
		t.Fatalf("摘要查询不应读取冷列 scan_failures_json：summary=%+v err=%v", gotSummary, err)
	}
	if _, _, _, err := GetSyncFailurePage(t.Context(), task.ID, 0, 10); err == nil {
		t.Fatal("损坏的 scan_failures_json 必须报错")
	}

	// 热列 scan_summary_json 损坏时，单条摘要查询必须报错。
	if err := db.Db.Model(&Sync{}).Where("id = ?", task.ID).Update("scan_summary_json", "invalid JSON").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := GetSyncScanSummary(t.Context(), task.ID); err == nil {
		t.Fatal("损坏的 scan_summary_json 必须报错")
	}
}

func TestSyncSplitLegacyScanResultJSON(t *testing.T) {
	strPtr := func(s string) *string { return &s }

	t.Run("nil_blank_and_json_null", func(t *testing.T) {
		for _, raw := range []*string{nil, strPtr(""), strPtr("   \n\t "), strPtr("null")} {
			summary, failures, err := SplitLegacySyncScanResultJSON(raw)
			if err != nil || summary != nil || failures != nil {
				t.Fatalf("raw=%v -> summary=%v failures=%v err=%v, want nil, nil, nil", raw, summary, failures, err)
			}
		}
	})

	t.Run("empty_object_and_zero_failures", func(t *testing.T) {
		for _, raw := range []string{
			`{}`,
			`{"succeeded_files":8,"failed_files":0,"skipped_files":2,"failures":[],"cleanup_status":"completed","cleanup_reason":""}`,
		} {
			summary, failures, err := SplitLegacySyncScanResultJSON(strPtr(raw))
			if err != nil || summary == nil || failures != nil {
				t.Fatalf("raw=%s -> summary=%v failures=%v err=%v", raw, summary, failures, err)
			}
			var decoded realtime.SyncScanSummary
			if err := json.Unmarshal([]byte(*summary), &decoded); err != nil {
				t.Fatalf("summary JSON 无效：%v (%s)", err, *summary)
			}
		}
	})

	t.Run("with_failures", func(t *testing.T) {
		orig := realtime.SyncScanResult{
			SucceededFiles: 10,
			FailedFiles:    1,
			SkippedFiles:   2,
			Failures: []realtime.SyncScanFailure{
				{Kind: "file", Path: "/movies/a.mkv", FileID: "fid-1", Reason: `write "failed"`},
			},
			CleanupStatus: "partial",
			CleanupReason: "部分失败",
		}
		rawBytes, err := json.Marshal(orig)
		if err != nil {
			t.Fatal(err)
		}
		raw := string(rawBytes)
		summary, failures, err := SplitLegacySyncScanResultJSON(&raw)
		if err != nil || summary == nil || failures == nil {
			t.Fatalf("summary=%v failures=%v err=%v", summary, failures, err)
		}
		var gotSummary realtime.SyncScanSummary
		if err := json.Unmarshal([]byte(*summary), &gotSummary); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(&gotSummary, orig.Summary()) {
			t.Fatalf("summary mismatch: got=%+v want=%+v", gotSummary, *orig.Summary())
		}
		var gotFailures []realtime.SyncScanFailure
		if err := json.Unmarshal([]byte(*failures), &gotFailures); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(gotFailures, orig.Failures) {
			t.Fatalf("failures mismatch: got=%+v want=%+v", gotFailures, orig.Failures)
		}
	})

	t.Run("invalid_json", func(t *testing.T) {
		for _, raw := range []string{`{broken`, `[]`, `"text"`, `123`} {
			if _, _, err := SplitLegacySyncScanResultJSON(strPtr(raw)); err == nil {
				t.Fatalf("非法 JSON %q 应返回错误", raw)
			}
		}
	})
}

func TestGetSyncFailurePageTreatsJSONNullAsUnrecorded(t *testing.T) {
	setupSyncDeleteTestDB(t)

	for _, tc := range []struct {
		name         string
		summaryRaw   any
		failuresRaw  any
		wantRecorded bool
	}{
		{name: "summary_json_null_failures_sql_null", summaryRaw: "null", failuresRaw: nil, wantRecorded: false},
		{name: "summary_padded_null_failures_json_null", summaryRaw: "  null \n", failuresRaw: "null", wantRecorded: false},
		{name: "summary_sql_null_failures_json_null", summaryRaw: nil, failuresRaw: "null", wantRecorded: false},
		{name: "summary_present_failures_json_null", summaryRaw: `{"succeeded_files":3}`, failuresRaw: "null", wantRecorded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &Sync{Status: SyncStatusCompleted}
			if err := db.Db.Create(rec).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Model(&Sync{}).Where("id = ?", rec.ID).Updates(map[string]any{
				"scan_summary_json":  tc.summaryRaw,
				"scan_failures_json": tc.failuresRaw,
			}).Error; err != nil {
				t.Fatal(err)
			}

			summary, err := GetSyncScanSummary(t.Context(), rec.ID)
			if err != nil {
				t.Fatalf("GetSyncScanSummary error = %v", err)
			}
			if (summary != nil) != tc.wantRecorded {
				t.Fatalf("GetSyncScanSummary = %+v，与 recorded=%v 不一致", summary, tc.wantRecorded)
			}

			page, total, recorded, err := GetSyncFailurePage(t.Context(), rec.ID, 0, 100)
			if err != nil || recorded != tc.wantRecorded || total != 0 || len(page) != 0 {
				t.Fatalf("GetSyncFailurePage = (page=%+v total=%d recorded=%v err=%v)，期望 recorded=%v",
					page, total, recorded, err, tc.wantRecorded)
			}
		})
	}
}
