package models

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
)

func isPostgresDB(conn *gorm.DB) bool {
	return conn != nil && conn.Dialector != nil && conn.Dialector.Name() == "postgres"
}

// RequestStat 请求统计记录
type RequestStat struct {
	BaseModel
	RequestTime int64  `json:"request_time" gorm:"column:requested_at;index"` // 请求时间戳（Unix 毫秒）
	URL         string `json:"url" gorm:"type:text"`
	Method      string `json:"method" gorm:"type:varchar(10)"`
	Duration    int64  `json:"duration" gorm:"column:duration_ms"` // 响应时间（毫秒）
	IsThrottled bool   `json:"is_throttled"`                       // 是否限流
	AccountID   uint   `json:"account_id" gorm:"index;default:0"`
}

func (RequestStat) TableName() string {
	return "request_stats"
}

// CreateRequestStat 创建请求统计记录
func CreateRequestStat(stat *RequestStat) error {
	return db.Db.Save(stat).Error
}

// GetRequestStatsByDateRange 获取指定时间范围 [startMs, endMs) 内的请求统计
func GetRequestStatsByDateRange(startMs, endMs int64) ([]RequestStat, error) {
	var stats []RequestStat
	err := db.Db.Where("requested_at >= ? AND requested_at < ?", startMs, endMs).
		Order("requested_at ASC, id ASC").
		Find(&stats).Error
	return stats, err
}

// GetRequestStatsCount 获取指定时间范围 [startMs, endMs) 内的请求总数
func GetRequestStatsCount(ctx context.Context, startMs, endMs int64) (int64, error) {
	var count int64
	err := db.Db.WithContext(ctx).Model(&RequestStat{}).
		Where("requested_at >= ? AND requested_at < ?", startMs, endMs).
		Count(&count).Error
	return count, err
}

// GetThrottledRequestsCount 获取指定时间范围 [startMs, endMs) 内的限流请求数
func GetThrottledRequestsCount(ctx context.Context, startMs, endMs int64) (int64, error) {
	var count int64
	err := db.Db.WithContext(ctx).Model(&RequestStat{}).
		Where("requested_at >= ? AND requested_at < ? AND is_throttled = ?", startMs, endMs, true).
		Count(&count).Error
	return count, err
}

// RequestStatsWindow 115 请求窗口统计
type RequestStatsWindow struct {
	TotalRequests     int64   `json:"total_requests"`
	QPSCount          int64   `json:"qps_count"`
	QPMCount          int64   `json:"qpm_count"`
	QPHCount          int64   `json:"qph_count"`
	ThrottledCount    int64   `json:"throttled_count"`
	AvgResponseTimeMS float64 `json:"avg_response_time_ms"`
	LastThrottleTime  int64   `json:"last_throttle_time"` // 留存窗口内最近限流时间（UTC Unix 毫秒，无记录为 0）
}

// requestStatThrottleLookbackMs 表示查询最近限流时间的最小回看窗口（7 天，毫秒）。
const requestStatThrottleLookbackMs int64 = 7 * 24 * 60 * 60 * 1000

// GetRequestStatsWindow 获取指定时刻（Unix 毫秒）之前的半开区间请求窗口统计。
func GetRequestStatsWindow(nowMs int64, timeWindowSeconds int) (RequestStatsWindow, error) {
	if timeWindowSeconds <= 0 {
		timeWindowSeconds = 3600
	}

	windowStart := nowMs - int64(timeWindowSeconds)*1000
	scanStart := min(windowStart, nowMs-3_600_000)
	stats := RequestStatsWindow{}

	avgExpr := "AVG(CASE WHEN requested_at >= ? THEN duration_ms END) AS avg_duration"
	if isPostgresDB(db.Db) {
		avgExpr = "CAST(AVG(CASE WHEN requested_at >= ? THEN duration_ms END) AS DOUBLE PRECISION) AS avg_duration"
	}
	aggQuery := `
		SELECT
			COALESCE(SUM(CASE WHEN requested_at >= ? THEN 1 ELSE 0 END), 0) AS total_requests,
			COALESCE(SUM(CASE WHEN requested_at >= ? THEN 1 ELSE 0 END), 0) AS qps_count,
			COALESCE(SUM(CASE WHEN requested_at >= ? THEN 1 ELSE 0 END), 0) AS qpm_count,
			COALESCE(SUM(CASE WHEN requested_at >= ? THEN 1 ELSE 0 END), 0) AS qph_count,
			COALESCE(SUM(CASE WHEN requested_at >= ? AND is_throttled THEN 1 ELSE 0 END), 0) AS throttled_count,
			` + avgExpr + `
		FROM request_stats
		WHERE requested_at >= ? AND requested_at < ?
	`
	var agg struct {
		TotalRequests  int64           `gorm:"column:total_requests"`
		QPSCount       int64           `gorm:"column:qps_count"`
		QPMCount       int64           `gorm:"column:qpm_count"`
		QPHCount       int64           `gorm:"column:qph_count"`
		ThrottledCount int64           `gorm:"column:throttled_count"`
		AvgDuration    sql.NullFloat64 `gorm:"column:avg_duration"`
	}
	if err := db.Db.Raw(
		aggQuery,
		windowStart,
		nowMs-1000,
		nowMs-60_000,
		nowMs-3_600_000,
		windowStart,
		windowStart,
		scanStart,
		nowMs,
	).Scan(&agg).Error; err != nil {
		return stats, err
	}
	stats.TotalRequests = agg.TotalRequests
	stats.QPSCount = agg.QPSCount
	stats.QPMCount = agg.QPMCount
	stats.QPHCount = agg.QPHCount
	stats.ThrottledCount = agg.ThrottledCount
	if agg.AvgDuration.Valid {
		stats.AvgResponseTimeMS = agg.AvgDuration.Float64
	}

	var lastThrottleResult struct {
		LastThrottleTime sql.NullInt64 `gorm:"column:last_throttle_time"`
	}
	throttleLookbackStart := min(windowStart, nowMs-requestStatThrottleLookbackMs)
	if err := db.Db.Model(&RequestStat{}).
		Select("MAX(requested_at) AS last_throttle_time").
		Where("requested_at >= ? AND requested_at < ? AND is_throttled = ?", throttleLookbackStart, nowMs, true).
		Scan(&lastThrottleResult).Error; err != nil {
		return stats, err
	}
	if lastThrottleResult.LastThrottleTime.Valid && lastThrottleResult.LastThrottleTime.Int64 > 0 {
		stats.LastThrottleTime = lastThrottleResult.LastThrottleTime.Int64
	}

	return stats, nil
}

type hourlyRequestStatRow struct {
	HourTS            int64           `gorm:"column:hour_ts"`
	TotalRequests     int64           `gorm:"column:total_requests"`
	ThrottledRequests int64           `gorm:"column:throttled_requests"`
	AvgDuration       sql.NullFloat64 `gorm:"column:avg_duration"`
}

// GetHourlyRequestStats 获取指定时间范围 [startMs, endMs) 内按小时分组的请求统计
func GetHourlyRequestStats(ctx context.Context, startMs, endMs int64) ([]map[string]any, error) {
	var rows []hourlyRequestStatRow

	var query string
	if isPostgresDB(db.Db) {
		query = `
			SELECT
				((requested_at / 3600000) * 3600000) AS hour_ts,
				COUNT(*) AS total_requests,
				COALESCE(SUM(CASE WHEN is_throttled THEN 1 ELSE 0 END), 0) AS throttled_requests,
				CAST(AVG(duration_ms) AS DOUBLE PRECISION) AS avg_duration
			FROM request_stats
			WHERE requested_at >= ? AND requested_at < ?
			GROUP BY ((requested_at / 3600000) * 3600000)
			ORDER BY hour_ts ASC
		`
	} else {
		query = `
			SELECT
				(CAST(requested_at / 3600000 AS INTEGER) * 3600000) AS hour_ts,
				COUNT(*) AS total_requests,
				COALESCE(SUM(CASE WHEN is_throttled THEN 1 ELSE 0 END), 0) AS throttled_requests,
				AVG(duration_ms) AS avg_duration
			FROM request_stats
			WHERE requested_at >= ? AND requested_at < ?
			GROUP BY (CAST(requested_at / 3600000 AS INTEGER) * 3600000)
			ORDER BY hour_ts ASC
		`
	}

	if err := db.Db.WithContext(ctx).Raw(query, startMs, endMs).Scan(&rows).Error; err != nil {
		return nil, err
	}

	results := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		avgDuration := 0.0
		if row.AvgDuration.Valid {
			avgDuration = row.AvgDuration.Float64
		}
		results = append(results, map[string]any{
			"hour_ts":            row.HourTS,
			"total_requests":     row.TotalRequests,
			"throttled_requests": row.ThrottledRequests,
			"avg_duration":       avgDuration,
		})
	}

	return results, nil
}

type quarterHourRequestStatRow struct {
	BucketTS          int64 `gorm:"column:bucket_ts"`
	TotalRequests     int64 `gorm:"column:total_requests"`
	ThrottledRequests int64 `gorm:"column:throttled_requests"`
	SumDuration       int64 `gorm:"column:sum_duration"`
}

// GetDailyRequestStats 获取指定时间范围 [startMs, endMs) 内按自然日分组的请求统计。
// 可选传入业务时区 loc（默认 time.Local），在 SQL 侧按 15 分钟桶聚合后于 Go 侧归并自然日，精准支持任意时区与 DST 切换日。
func GetDailyRequestStats(ctx context.Context, startMs, endMs int64, loc ...*time.Location) ([]map[string]any, error) {
	tz := time.Local
	if len(loc) > 0 && loc[0] != nil {
		tz = loc[0]
	}

	var rows []quarterHourRequestStatRow
	var query string
	if isPostgresDB(db.Db) {
		query = `
			SELECT
				((requested_at / 900000) * 900000) AS bucket_ts,
				COUNT(*) AS total_requests,
				COALESCE(SUM(CASE WHEN is_throttled THEN 1 ELSE 0 END), 0) AS throttled_requests,
				CAST(COALESCE(SUM(duration_ms), 0) AS BIGINT) AS sum_duration
			FROM request_stats
			WHERE requested_at >= ? AND requested_at < ?
			GROUP BY ((requested_at / 900000) * 900000)
			ORDER BY bucket_ts ASC
		`
	} else {
		query = `
			SELECT
				(CAST(requested_at / 900000 AS INTEGER) * 900000) AS bucket_ts,
				COUNT(*) AS total_requests,
				COALESCE(SUM(CASE WHEN is_throttled THEN 1 ELSE 0 END), 0) AS throttled_requests,
				COALESCE(SUM(duration_ms), 0) AS sum_duration
			FROM request_stats
			WHERE requested_at >= ? AND requested_at < ?
			GROUP BY (CAST(requested_at / 900000 AS INTEGER) * 900000)
			ORDER BY bucket_ts ASC
		`
	}

	if err := db.Db.WithContext(ctx).Raw(query, startMs, endMs).Scan(&rows).Error; err != nil {
		return nil, err
	}

	type dailyAggregate struct {
		totalRequests     int64
		throttledRequests int64
		sumDuration       int64
	}
	dailyMap := make(map[string]*dailyAggregate)
	for _, row := range rows {
		dateKey := time.UnixMilli(row.BucketTS).In(tz).Format("2006-01-02")
		agg := dailyMap[dateKey]
		if agg == nil {
			agg = &dailyAggregate{}
			dailyMap[dateKey] = agg
		}
		agg.totalRequests += row.TotalRequests
		agg.throttledRequests += row.ThrottledRequests
		agg.sumDuration += row.SumDuration
	}

	dates := make([]string, 0, len(dailyMap))
	for dateKey := range dailyMap {
		dates = append(dates, dateKey)
	}
	slices.Sort(dates)

	results := make([]map[string]any, 0, len(dates))
	for _, dateKey := range dates {
		agg := dailyMap[dateKey]
		avgDuration := 0.0
		if agg.totalRequests > 0 {
			avgDuration = float64(agg.sumDuration) / float64(agg.totalRequests)
		}
		results = append(results, map[string]any{
			"date":               dateKey,
			"total_requests":     agg.totalRequests,
			"throttled_requests": agg.throttledRequests,
			"avg_duration":       avgDuration,
		})
	}

	return results, nil
}

func CleanOldRequestStats(days int) error {
	cutoffTime := time.Now().AddDate(0, 0, -days).UTC().UnixMilli()
	return db.Db.Where("requested_at < ?", cutoffTime).Delete(&RequestStat{}).Error
}

// CleanOldRequestStatsByHours 清理指定小时之前的请求统计记录
func CleanOldRequestStatsByHours(hours int) error {
	cutoffTime := time.Now().Add(-time.Duration(hours) * time.Hour).UTC().UnixMilli()
	result := db.Db.Where("requested_at < ?", cutoffTime).Delete(&RequestStat{})
	return result.Error
}
