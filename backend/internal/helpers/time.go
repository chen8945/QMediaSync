package helpers

import (
	"fmt"
	"math"
	"strings"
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

// FormatDuration 将耗时格式化为人类可读的中文时长描述。
// 规则：<= 0 返回 "0 毫秒"；正值不足 1 毫秒返回 "<1 毫秒"；1 毫秒至不足 1 秒按四舍五入输出毫秒；
// 1 秒至不足 1 分钟最多保留 2 位小数并去除无意义尾零（进位满 60 秒转分钟）；
// 满 1 分钟按整秒拆分为 天 / 小时 / 分 / 秒，省略为 0 的段（单独整分钟输出 "N 分钟"）。
func FormatDuration(d time.Duration) string {
	if d <= 0 {
		return "0 毫秒"
	}
	if d < time.Millisecond {
		return "<1 毫秒"
	}
	if d < time.Second {
		ms := (d + time.Millisecond/2) / time.Millisecond
		if ms < 1000 {
			return fmt.Sprintf("%d 毫秒", ms)
		}
		return "1 秒"
	}
	if d < time.Minute {
		centis := (d + 5*time.Millisecond) / (10 * time.Millisecond)
		if centis >= 6000 {
			return "1 分钟"
		}
		whole := centis / 100
		frac := centis % 100
		if frac == 0 {
			return fmt.Sprintf("%d 秒", whole)
		}
		if frac%10 == 0 {
			return fmt.Sprintf("%d.%d 秒", whole, frac/10)
		}
		return fmt.Sprintf("%d.%02d 秒", whole, frac)
	}
	return formatWholeSeconds(int64(d / time.Second))
}

// FormatDurationMs 将毫秒耗时格式化为人类可读的中文时长描述。
func FormatDurationMs(ms int64) string {
	if ms <= 0 {
		return "0 毫秒"
	}
	if ms <= math.MaxInt64/int64(time.Millisecond) {
		return FormatDuration(time.Duration(ms) * time.Millisecond)
	}
	return formatWholeSeconds(ms / 1000)
}

func formatWholeSeconds(totalSeconds int64) string {
	if totalSeconds <= 0 {
		return "0 秒"
	}
	days := totalSeconds / 86400
	hours := (totalSeconds % 86400) / 3600
	minutes := (totalSeconds % 3600) / 60
	seconds := totalSeconds % 60

	if days == 0 && hours == 0 && minutes > 0 && seconds == 0 {
		return fmt.Sprintf("%d 分钟", minutes)
	}

	parts := make([]string, 0, 4)
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%d 天", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%d 小时", hours))
	}
	if minutes > 0 {
		parts = append(parts, fmt.Sprintf("%d 分", minutes))
	}
	if seconds > 0 {
		parts = append(parts, fmt.Sprintf("%d 秒", seconds))
	}
	return strings.Join(parts, " ")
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

// legacyV74Location 是 v74 及更早版本运行期固定使用的 UTC+8 时区。
var legacyV74Location = time.FixedZone("CST", 8*3600)

// ParseLegacyUTC8Time 解析 v74 历史时间字符串：带显式时区偏移的格式按原偏移解析，
// 无时区偏移的格式固定按 v74 运行期时区（UTC+8）解析，避免跨时区迁移或归档恢复时发生时刻偏移。
func ParseLegacyUTC8Time(s string) (time.Time, bool) {
	tzLayouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999-0700",
		"2006-01-02 15:04:05-0700",
		"2006-01-02 15:04:05.999999999 +0000 UTC",
		"2006-01-02 15:04:05 +0000 UTC",
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02 15:04:05 -0700 MST",
	}
	for _, layout := range tzLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			if t.IsZero() || t.Year() <= 1 || t.Unix() < 0 {
				return time.Time{}, false
			}
			return t, true
		}
	}
	localLayouts := []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range localLayouts {
		if t, err := time.ParseInLocation(layout, s, legacyV74Location); err == nil {
			if t.IsZero() || t.Year() <= 1 || t.Unix() < 0 {
				return time.Time{}, false
			}
			return t, true
		}
	}
	return time.Time{}, false
}
