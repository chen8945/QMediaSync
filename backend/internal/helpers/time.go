package helpers

import (
	"fmt"
	"math"
	"time"
)

// NowUnixMilli 返回当前 UTC Unix 毫秒时间戳。
func NowUnixMilli() int64 {
	return time.Now().UTC().UnixMilli()
}

// ParseRFC3339UnixMilli 将 RFC3339 时间字符串转换为 UTC Unix 毫秒时间戳。
func ParseRFC3339UnixMilli(value string) (int64, error) {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return 0, err
	}
	return t.UTC().UnixMilli(), nil
}

// UnixMilliToTime 将 Unix 毫秒时间戳转换为 UTC time.Time。
func UnixMilliToTime(value int64) time.Time {
	return time.UnixMilli(value).UTC()
}

// FormatTimestampMs 将 Unix 毫秒时间戳格式化为本地展示时间。
func FormatTimestampMs(tsMs int64) string {
	return time.UnixMilli(tsMs).Format("2006-01-02 15:04:05")
}

// FormatUnixMilliLogTime 将 Unix 毫秒时间戳格式化为日志展示时间。
func FormatUnixMilliLogTime(tsMs int64) string {
	if tsMs <= 0 {
		return "未设置"
	}
	return FormatTimestampMs(tsMs)
}

// FormatDurationMs 将毫秒耗时格式化为人类可读的中文时长描述。
func FormatDurationMs(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	if ms < 1000 {
		return fmt.Sprintf("%d 毫秒", ms)
	}
	if ms < 60_000 {
		if ms%1000 == 0 {
			return fmt.Sprintf("%d 秒", ms/1000)
		}
		return fmt.Sprintf("%.2f 秒", float64(ms)/1000)
	}
	if ms < 3_600_000 {
		return fmt.Sprintf("%d 分 %d 秒", ms/60_000, (ms%60_000)/1000)
	}
	return fmt.Sprintf("%d 小时 %d 分 %d 秒", ms/3_600_000, (ms%3_600_000)/60_000, (ms%60_000)/1000)
}

func floorDiv1000(v int64) int64 {
	q := v / 1000
	if v < 0 && v%1000 != 0 {
		return q - 1
	}
	return q
}

// SameSecondUnixMilli 按整秒对齐比较两个 Unix 毫秒时间戳是否落入同一整秒（向下取整，与 time.UnixMilli(v).Unix() 语义一致）。
func SameSecondUnixMilli(a, b int64) bool {
	return floorDiv1000(a) == floorDiv1000(b)
}

// SafeMultiplyInt64 在乘法前校验上下界以避免 int64 静默溢出；仅接受正乘数 factor > 0。
func SafeMultiplyInt64(value, factor int64) (int64, bool) {
	if factor <= 0 {
		return 0, false
	}
	if value > math.MaxInt64/factor || value < math.MinInt64/factor {
		return 0, false
	}
	return value * factor, true
}

// UnixSecondsToMillis 将 Unix 秒时间戳安全转换为 Unix 毫秒；零值或溢出统一返回 0。
func UnixSecondsToMillis(sec int64) int64 {
	if sec == 0 {
		return 0
	}
	ms, ok := SafeMultiplyInt64(sec, 1000)
	if !ok {
		return 0
	}
	return ms
}
