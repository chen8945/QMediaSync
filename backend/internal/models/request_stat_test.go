package models

import (
	"math"
	"testing"
	"time"
	_ "time/tzdata"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
)

func setupRequestStatTestDB(t *testing.T) {
	t.Helper()
	oldDB := db.Db
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDB
	t.Cleanup(func() {
		if sqlDB, err := testDB.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.Db = oldDB
	})

	if err := db.Db.AutoMigrate(&RequestStat{}); err != nil {
		t.Fatalf("创建请求统计表失败: %v", err)
	}
}

func assertFloatNear(t *testing.T, label string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Fatalf("%s = %.9f，期望 %.9f (误差容忍 %.1e)", label, got, want, tol)
	}
}

func TestGetRequestStatsWindowAggregatesByTimeRange(t *testing.T) {
	setupRequestStatTestDB(t)

	nowMs := int64(1_800_000_000_000)
	stats := []RequestStat{
		{RequestTime: nowMs - 500, Duration: 100, IsThrottled: false},
		{RequestTime: nowMs - 30_000, Duration: 200, IsThrottled: true},
		{RequestTime: nowMs - 120_000, Duration: 300, IsThrottled: false},
		{RequestTime: nowMs - 3_700_000, Duration: 400, IsThrottled: true},
	}
	if err := db.Db.Create(&stats).Error; err != nil {
		t.Fatalf("创建请求统计失败: %v", err)
	}

	got, err := GetRequestStatsWindow(nowMs, 3600)
	if err != nil {
		t.Fatalf("GetRequestStatsWindow() error = %v", err)
	}

	if got.TotalRequests != 3 {
		t.Fatalf("TotalRequests = %d，期望 3", got.TotalRequests)
	}
	if got.QPSCount != 1 {
		t.Fatalf("QPSCount = %d，期望 1", got.QPSCount)
	}
	if got.QPMCount != 2 {
		t.Fatalf("QPMCount = %d，期望 2", got.QPMCount)
	}
	if got.QPHCount != 3 {
		t.Fatalf("QPHCount = %d，期望 3", got.QPHCount)
	}
	if got.ThrottledCount != 1 {
		t.Fatalf("ThrottledCount = %d，期望 1", got.ThrottledCount)
	}
	assertFloatNear(t, "AvgResponseTimeMS", got.AvgResponseTimeMS, 200.0, 1e-9)
}

func TestGetRequestStatsWindowHalfOpenQPSAndFloatAvg(t *testing.T) {
	setupRequestStatTestDB(t)

	nowMs := int64(1_800_000_000_000)
	// 覆盖 QPS 半开区间 [nowMs-1000, nowMs) 精确边界：
	// - nowMs-1001：不在 QPS 内（落入 QPM/QPH/Total）
	// - nowMs-1000：精确左闭，命中 QPS
	// - nowMs-1：命中 QPS
	// - nowMs：精确右开，不命中任何窗口（消除旧闭区间 <= now 导致的 2x 虚高）
	// - nowMs+1：未来时刻，不命中任何窗口
	stats := []RequestStat{
		{RequestTime: nowMs - 1001, Duration: 10, IsThrottled: false},
		{RequestTime: nowMs - 1000, Duration: 11, IsThrottled: true},
		{RequestTime: nowMs - 1, Duration: 11, IsThrottled: false},
		{RequestTime: nowMs, Duration: 999, IsThrottled: true},
		{RequestTime: nowMs + 1, Duration: 999, IsThrottled: true},
	}
	if err := db.Db.Create(&stats).Error; err != nil {
		t.Fatalf("创建边界请求统计失败: %v", err)
	}

	got, err := GetRequestStatsWindow(nowMs, 60)
	if err != nil {
		t.Fatalf("GetRequestStatsWindow() error = %v", err)
	}
	if got.QPSCount != 2 {
		t.Fatalf("QPSCount = %d，期望 2（仅命中 nowMs-1000 与 nowMs-1）", got.QPSCount)
	}
	if got.QPMCount != 3 || got.QPHCount != 3 || got.TotalRequests != 3 {
		t.Fatalf("窗口统计 = %+v，期望 QPM=3 QPH=3 Total=3（排除 nowMs 与 nowMs+1）", got)
	}
	if got.ThrottledCount != 1 {
		t.Fatalf("ThrottledCount = %d，期望 1", got.ThrottledCount)
	}
	// (10 + 11 + 11) / 3 = 10.666666666...，验证 float64 小数毫秒不被截断为 int64(10)。
	assertFloatNear(t, "AvgResponseTimeMS", got.AvgResponseTimeMS, 32.0/3.0, 1e-9)
}

func TestGetHourlyRequestStatsMillisAndFloatAvg(t *testing.T) {
	setupRequestStatTestDB(t)

	hour0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC).UnixMilli()
	hour1 := hour0 + 3_600_000
	endMs := hour1 + 3_600_000

	stats := []RequestStat{
		{RequestTime: hour0 - 1, Duration: 500, IsThrottled: true}, // 左界外
		{RequestTime: hour0, Duration: 10, IsThrottled: false},
		{RequestTime: hour0 + 3_599_999, Duration: 11, IsThrottled: true},
		{RequestTime: hour1 + 123, Duration: 1, IsThrottled: false},
		{RequestTime: hour1 + 456, Duration: 2, IsThrottled: false},
		{RequestTime: hour1 + 789, Duration: 2, IsThrottled: false},
		{RequestTime: endMs, Duration: 900, IsThrottled: true}, // 右界外（半开区间）
	}
	if err := db.Db.Create(&stats).Error; err != nil {
		t.Fatalf("创建小时统计测试数据失败: %v", err)
	}

	rows, err := GetHourlyRequestStats(t.Context(), hour0, endMs)
	if err != nil {
		t.Fatalf("GetHourlyRequestStats() error = %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("len(rows) = %d，期望 2: %+v", len(rows), rows)
	}

	if rows[0]["hour_ts"] != hour0 || rows[0]["total_requests"] != int64(2) || rows[0]["throttled_requests"] != int64(1) {
		t.Fatalf("hour0 统计异常: %+v", rows[0])
	}
	avg0, ok := rows[0]["avg_duration"].(float64)
	if !ok {
		t.Fatalf("hour0 avg_duration 类型 = %T，期望 float64", rows[0]["avg_duration"])
	}
	assertFloatNear(t, "hour0 avg_duration", avg0, 10.5, 1e-9)

	if rows[1]["hour_ts"] != hour1 || rows[1]["total_requests"] != int64(3) || rows[1]["throttled_requests"] != int64(0) {
		t.Fatalf("hour1 统计异常: %+v", rows[1])
	}
	avg1, ok := rows[1]["avg_duration"].(float64)
	if !ok {
		t.Fatalf("hour1 avg_duration 类型 = %T，期望 float64", rows[1]["avg_duration"])
	}
	assertFloatNear(t, "hour1 avg_duration", avg1, 5.0/3.0, 1e-9)
}

func TestGetDailyRequestStatsAcrossDSTTransitions(t *testing.T) {
	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("加载 America/New_York 时区失败: %v", err)
	}

	t.Run("spring_forward_23h_day_and_weighted_avg", func(t *testing.T) {
		setupRequestStatTestDB(t)
		// 2026-03-08 America/New_York 夏令时春跳：02:00 EST -> 03:00 EDT，自然日仅 23 小时。
		// 2026-03-09 00:30 EDT 距 03-08 00:00 EST 仅 23.5h，朴素 +24h 分桶会误归入 2026-03-08。
		dayStart := time.Date(2026, 3, 7, 0, 0, 0, 0, nyLoc).UnixMilli()
		dayEnd := time.Date(2026, 3, 10, 0, 0, 0, 0, nyLoc).UnixMilli()

		// 在 2026-03-08 安排不均匀 15 分钟桶计数，验证按总耗时/总请求数加权均值的等价性（非桶均值再平均）：
		// 桶 A (00:05 EST): 3 条 * 10ms = 30ms
		// 桶 B (03:05 EDT): 1 条 * 50ms = 50ms
		// 桶 C (23:50 EDT): 1 条 * 15ms = 15ms
		// 加权均值 = (30 + 50 + 15) / 5 = 19.0ms；若错用桶均值再平均会得到 (10 + 50 + 15) / 3 = 25.0ms。
		stats := []RequestStat{
			{RequestTime: time.Date(2026, 3, 7, 23, 59, 59, 999_000_000, nyLoc).UnixMilli(), Duration: 100, IsThrottled: false},
			{RequestTime: time.Date(2026, 3, 8, 0, 0, 0, 0, nyLoc).UnixMilli(), Duration: 10, IsThrottled: false},
			{RequestTime: time.Date(2026, 3, 8, 0, 5, 0, 0, nyLoc).UnixMilli(), Duration: 10, IsThrottled: true},
			{RequestTime: time.Date(2026, 3, 8, 0, 10, 0, 0, nyLoc).UnixMilli(), Duration: 10, IsThrottled: false},
			{RequestTime: time.Date(2026, 3, 8, 3, 5, 0, 0, nyLoc).UnixMilli(), Duration: 50, IsThrottled: true},
			{RequestTime: time.Date(2026, 3, 8, 23, 59, 59, 999_000_000, nyLoc).UnixMilli(), Duration: 15, IsThrottled: false},
			{RequestTime: time.Date(2026, 3, 9, 0, 0, 0, 0, nyLoc).UnixMilli(), Duration: 21, IsThrottled: false},
			{RequestTime: time.Date(2026, 3, 9, 0, 30, 0, 0, nyLoc).UnixMilli(), Duration: 22, IsThrottled: true},
			{RequestTime: dayEnd, Duration: 999, IsThrottled: true}, // 右界外
		}
		if err := db.Db.Create(&stats).Error; err != nil {
			t.Fatalf("创建春跳 DST 请求统计失败: %v", err)
		}

		rows, err := GetDailyRequestStats(t.Context(), dayStart, dayEnd, nyLoc)
		if err != nil {
			t.Fatalf("GetDailyRequestStats() error = %v", err)
		}
		if len(rows) != 3 {
			t.Fatalf("len(rows) = %d，期望 3 天: %+v", len(rows), rows)
		}

		wantDays := []struct {
			date      string
			total     int64
			throttled int64
			avg       float64
		}{
			{date: "2026-03-07", total: 1, throttled: 0, avg: 100.0},
			{date: "2026-03-08", total: 5, throttled: 2, avg: 19.0},
			{date: "2026-03-09", total: 2, throttled: 1, avg: 21.5},
		}
		for i, want := range wantDays {
			got := rows[i]
			if got["date"] != want.date || got["total_requests"] != want.total || got["throttled_requests"] != want.throttled {
				t.Fatalf("rows[%d] = %+v，期望 date=%s total=%d throttled=%d", i, got, want.date, want.total, want.throttled)
			}
			avg, ok := got["avg_duration"].(float64)
			if !ok {
				t.Fatalf("rows[%d] avg_duration 类型 = %T，期望 float64", i, got["avg_duration"])
			}
			assertFloatNear(t, want.date+" avg_duration", avg, want.avg, 1e-9)
		}
	})

	t.Run("fall_back_25h_day_keeps_25th_hour_in_same_day", func(t *testing.T) {
		setupRequestStatTestDB(t)
		// 2026-11-01 America/New_York 夏令时秋回：01:00–01:59 重复，自然日 25 小时。
		// 2026-11-01 23:30 EST 距 11-01 00:00 EDT 已过 24.5h，朴素 +24h 分桶会误归入 2026-11-02。
		dayStart := time.Date(2026, 11, 1, 0, 0, 0, 0, nyLoc).UnixMilli()
		dayEnd := time.Date(2026, 11, 3, 0, 0, 0, 0, nyLoc).UnixMilli()

		first0130 := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)  // 01:30 EDT (-0400)
		second0130 := time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC) // 01:30 EST (-0500)
		hour25 := time.Date(2026, 11, 2, 4, 30, 0, 0, time.UTC)     // 2026-11-01 23:30 EST (-0500)
		nextDay := time.Date(2026, 11, 2, 5, 0, 0, 0, time.UTC)     // 2026-11-02 00:00 EST (-0500)

		stats := []RequestStat{
			{RequestTime: dayStart, Duration: 10, IsThrottled: false},
			{RequestTime: first0130.UnixMilli(), Duration: 20, IsThrottled: true},
			{RequestTime: second0130.UnixMilli(), Duration: 30, IsThrottled: false},
			{RequestTime: hour25.UnixMilli(), Duration: 41, IsThrottled: true},
			{RequestTime: nextDay.UnixMilli(), Duration: 55, IsThrottled: false},
		}
		if err := db.Db.Create(&stats).Error; err != nil {
			t.Fatalf("创建秋回 DST 请求统计失败: %v", err)
		}

		rows, err := GetDailyRequestStats(t.Context(), dayStart, dayEnd, nyLoc)
		if err != nil {
			t.Fatalf("GetDailyRequestStats() error = %v", err)
		}
		if len(rows) != 2 {
			t.Fatalf("len(rows) = %d，期望 2 天: %+v", len(rows), rows)
		}
		if rows[0]["date"] != "2026-11-01" || rows[0]["total_requests"] != int64(4) || rows[0]["throttled_requests"] != int64(2) {
			t.Fatalf("2026-11-01 统计异常: %+v", rows[0])
		}
		assertFloatNear(t, "2026-11-01 avg_duration", rows[0]["avg_duration"].(float64), 101.0/4.0, 1e-9)

		if rows[1]["date"] != "2026-11-02" || rows[1]["total_requests"] != int64(1) || rows[1]["throttled_requests"] != int64(0) {
			t.Fatalf("2026-11-02 统计异常: %+v", rows[1])
		}
		assertFloatNear(t, "2026-11-02 avg_duration", rows[1]["avg_duration"].(float64), 55.0, 1e-9)
	})
}

func TestGetRequestStatsWindowLastThrottleTimeAndRetention(t *testing.T) {
	t.Run("空表安全扫描返回零值", func(t *testing.T) {
		setupRequestStatTestDB(t)
		nowMs := int64(1_800_000_000_000)

		got, err := GetRequestStatsWindow(nowMs, 3600)
		if err != nil {
			t.Fatalf("GetRequestStatsWindow() error = %v", err)
		}
		if got.LastThrottleTime != 0 || got.TotalRequests != 0 {
			t.Fatalf("空表统计异常：%+v", got)
		}
	})

	t.Run("返回留存窗口内最近限流毫秒时间戳并排除未来时刻", func(t *testing.T) {
		setupRequestStatTestDB(t)
		nowMs := int64(1_800_000_000_000)
		threeHoursAgo := nowMs - 3*3_600_000
		stats := []RequestStat{
			{RequestTime: nowMs - 8*24*3_600_000, Duration: 50, IsThrottled: true}, // 超出 7 天留存回看窗口
			{RequestTime: threeHoursAgo, Duration: 80, IsThrottled: true},          // 位于 1h 窗外但在 7 天留存窗口内
			{RequestTime: nowMs - 10_000, Duration: 40, IsThrottled: false},        // 未限流
			{RequestTime: nowMs, Duration: 99, IsThrottled: true},                  // 右界外
		}
		if err := db.Db.Create(&stats).Error; err != nil {
			t.Fatalf("创建限流测试数据失败：%v", err)
		}

		got, err := GetRequestStatsWindow(nowMs, 3600)
		if err != nil {
			t.Fatalf("GetRequestStatsWindow() error = %v", err)
		}
		if got.ThrottledCount != 0 {
			t.Fatalf("1 小时窗口内 ThrottledCount = %d，期望 0", got.ThrottledCount)
		}
		if got.LastThrottleTime != threeHoursAgo {
			t.Fatalf("LastThrottleTime = %d，期望 %d", got.LastThrottleTime, threeHoursAgo)
		}
	})

	t.Run("按 7 天小时数清理仅删除超过 7 天的记录", func(t *testing.T) {
		setupRequestStatTestDB(t)
		now := time.Now().UTC()
		expiredMs := now.Add(-8 * 24 * time.Hour).UnixMilli()
		keepSixDaysMs := now.Add(-6 * 24 * time.Hour).UnixMilli()
		keepRecentMs := now.Add(-2 * time.Hour).UnixMilli()

		seed := []RequestStat{
			{RequestTime: expiredMs, Duration: 100},
			{RequestTime: keepSixDaysMs, Duration: 120},
			{RequestTime: keepRecentMs, Duration: 140},
		}
		if err := db.Db.Create(&seed).Error; err != nil {
			t.Fatalf("创建留存清理测试数据失败：%v", err)
		}

		if err := CleanOldRequestStatsByHours(7 * 24); err != nil {
			t.Fatalf("CleanOldRequestStatsByHours(168) error = %v", err)
		}

		var remaining []RequestStat
		if err := db.Db.Order("requested_at ASC").Find(&remaining).Error; err != nil {
			t.Fatalf("查询清理后记录失败：%v", err)
		}
		if len(remaining) != 2 || remaining[0].RequestTime != keepSixDaysMs || remaining[1].RequestTime != keepRecentMs {
			t.Fatalf("7 天留存清理结果异常：%+v", remaining)
		}
	})
}

func TestGetRequestStatsWindowSingleAggregateQueryAndCustomWindows(t *testing.T) {
	setupRequestStatTestDB(t)

	nowMs := int64(1_800_000_000_000)
	stats := []RequestStat{
		{RequestTime: nowMs - 500, Duration: 100, IsThrottled: false},       // 1s / 60s / 1h / 2h
		{RequestTime: nowMs - 30_000, Duration: 200, IsThrottled: true},     // 60s / 1h / 2h
		{RequestTime: nowMs - 1_800_000, Duration: 300, IsThrottled: true},  // 1h / 2h（在 60s 窗外）
		{RequestTime: nowMs - 5_400_000, Duration: 600, IsThrottled: true},  // 2h（在 1h 窗外）
		{RequestTime: nowMs - 10_000_000, Duration: 900, IsThrottled: true}, // 7d 回看内但在 2h 窗外
	}
	if err := db.Db.Create(&stats).Error; err != nil {
		t.Fatalf("创建请求统计失败: %v", err)
	}

	var sqlCount int
	const rawCB = "test:request_stats_window_count_raw"
	const queryCB = "test:request_stats_window_count_query"
	const rowCB = "test:request_stats_window_count_row"
	if err := db.Db.Callback().Raw().After("gorm:raw").Register(rawCB, func(tx *gorm.DB) {
		sqlCount++
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Callback().Query().After("gorm:query").Register(queryCB, func(tx *gorm.DB) {
		sqlCount++
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Callback().Row().After("gorm:row").Register(rowCB, func(tx *gorm.DB) {
		sqlCount++
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Db.Callback().Raw().Remove(rawCB)
		_ = db.Db.Callback().Query().Remove(queryCB)
		_ = db.Db.Callback().Row().Remove(rowCB)
	})

	// 1. 窗口小于 1h（60s）：Total/Throttled/Avg 仅覆盖 60s，QPH 仍覆盖完整 1h，总 SQL 数为 2 条。
	sqlCount = 0
	shortWin, err := GetRequestStatsWindow(nowMs, 60)
	if err != nil {
		t.Fatalf("GetRequestStatsWindow(60) error = %v", err)
	}
	if sqlCount != 2 {
		t.Fatalf("GetRequestStatsWindow(60) 执行了 %d 条 SQL，期望收敛为 2 条", sqlCount)
	}
	if shortWin.TotalRequests != 2 || shortWin.QPSCount != 1 || shortWin.QPMCount != 2 || shortWin.QPHCount != 3 || shortWin.ThrottledCount != 1 {
		t.Fatalf("60s 窗口统计异常: %+v", shortWin)
	}
	assertFloatNear(t, "60s AvgResponseTimeMS", shortWin.AvgResponseTimeMS, 150.0, 1e-9)
	if shortWin.LastThrottleTime != nowMs-30_000 {
		t.Fatalf("60s LastThrottleTime = %d，期望 %d", shortWin.LastThrottleTime, nowMs-30_000)
	}

	// 2. 窗口大于 1h（7200s）：Total/Throttled/Avg 覆盖 2h，QPH 仅覆盖 1h，总 SQL 数为 2 条。
	sqlCount = 0
	longWin, err := GetRequestStatsWindow(nowMs, 7200)
	if err != nil {
		t.Fatalf("GetRequestStatsWindow(7200) error = %v", err)
	}
	if sqlCount != 2 {
		t.Fatalf("GetRequestStatsWindow(7200) 执行了 %d 条 SQL，期望收敛为 2 条", sqlCount)
	}
	if longWin.TotalRequests != 4 || longWin.QPSCount != 1 || longWin.QPMCount != 2 || longWin.QPHCount != 3 || longWin.ThrottledCount != 3 {
		t.Fatalf("7200s 窗口统计异常: %+v", longWin)
	}
	assertFloatNear(t, "7200s AvgResponseTimeMS", longWin.AvgResponseTimeMS, 300.0, 1e-9)
}

func TestGetRequestStatsWindowShortWindowEmptyAvgWithNonEmptyScan(t *testing.T) {
	setupRequestStatTestDB(t)

	nowMs := int64(1_800_000_000_000)
	// [nowMs-3600s, nowMs-60s) 有记录，但 [nowMs-60s, nowMs) 无记录：
	// 验证非空扫描集下 AVG(CASE ...) 返回 SQL NULL 时安全归零，同时 QPHCount 仍统计完整 1h。
	olderThrottle := nowMs - 120_000
	stats := []RequestStat{
		{RequestTime: olderThrottle, Duration: 250, IsThrottled: true},
		{RequestTime: nowMs - 1_800_000, Duration: 350, IsThrottled: false},
	}
	if err := db.Db.Create(&stats).Error; err != nil {
		t.Fatalf("创建请求统计失败: %v", err)
	}

	got, err := GetRequestStatsWindow(nowMs, 60)
	if err != nil {
		t.Fatalf("GetRequestStatsWindow(60) error = %v", err)
	}
	if got.TotalRequests != 0 || got.QPSCount != 0 || got.QPMCount != 0 || got.ThrottledCount != 0 {
		t.Fatalf("60s 空短窗口统计异常: %+v", got)
	}
	if got.AvgResponseTimeMS != 0 {
		t.Fatalf("60s 空短窗口 AvgResponseTimeMS = %.6f，期望 0", got.AvgResponseTimeMS)
	}
	if got.QPHCount != 2 {
		t.Fatalf("QPHCount = %d，期望 2", got.QPHCount)
	}
	if got.LastThrottleTime != olderThrottle {
		t.Fatalf("LastThrottleTime = %d，期望 %d", got.LastThrottleTime, olderThrottle)
	}
}
