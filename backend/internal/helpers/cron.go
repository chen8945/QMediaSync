package helpers

import (
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// NextCronRunUnixMilli 按本地时区计算标准 5 段 Cron 表达式相对于 now 的下一次触发时间（UTC Unix 毫秒）。
// 表达式为空或无效时返回 0。
func NextCronRunUnixMilli(cronStr string, now time.Time) int64 {
	expr := strings.TrimSpace(cronStr)
	if expr == "" {
		return 0
	}
	schedule, err := cron.ParseStandard(expr)
	if err != nil {
		return 0
	}
	next := schedule.Next(now)
	if next.IsZero() {
		return 0
	}
	return next.UTC().UnixMilli()
}

// 计算 Cron 表达式的下 count 次执行时间
func GetNextTimeByCronStr(cronStr string, count int) []time.Time {
	schedule, err := cron.ParseStandard(cronStr)
	if err != nil {
		return nil
	}
	var times []time.Time
	var preTime time.Time
	now := time.Now()
	for range count {
		if preTime.IsZero() {
			preTime = now
		}
		preTime = schedule.Next(preTime)
		times = append(times, preTime)
	}
	return times
}
