package helpers

import (
	"math"
	"strconv"
)

const bytesPerKB = 1024

var byteSizeUnits = [...]string{"B", "KB", "MB", "GB", "TB", "PB"}

// FormatBytes 将字节数按 1024 进制格式化为人类可读单位（B / KB / MB / GB / TB / PB）。
// 最多保留 2 位小数并自动去除无意义尾零；负数安全回退为带符号字节数。
func FormatBytes(bytes int64) string {
	if bytes < bytesPerKB {
		return strconv.FormatInt(bytes, 10) + " B"
	}

	unitIndex := 0
	value := float64(bytes)
	for value >= bytesPerKB && unitIndex < len(byteSizeUnits)-1 {
		value /= bytesPerKB
		unitIndex++
	}

	rounded := math.Round(value*100) / 100
	if rounded >= bytesPerKB && unitIndex < len(byteSizeUnits)-1 {
		rounded = 1
		unitIndex++
	}

	return strconv.FormatFloat(rounded, 'f', -1, 64) + " " + byteSizeUnits[unitIndex]
}

// FormatBytesExceed 格式化“实际大小 > 上限”的比较文本。
// 常规情况返回 "<actual> > <limit>"；当实际值超过上限但四舍五入后与上限展示相同时，
// 自动补充超出差值（"<limit> + <diff> > <limit>"），避免出现“16 MB > 16 MB”。
func FormatBytesExceed(actual, limit int64) string {
	actualStr := FormatBytes(actual)
	limitStr := FormatBytes(limit)
	if actual > limit && actualStr == limitStr {
		return limitStr + " + " + FormatBytes(actual-limit) + " > " + limitStr
	}
	return actualStr + " > " + limitStr
}

// FormatBytesBelow 格式化“实际大小 < 下限”的比较文本。
// 常规情况返回 "<actual> < <limit>"；当实际值小于下限但四舍五入后与下限展示相同时，
// 自动补充差值（"<limit> - <diff> < <limit>"），避免出现“100 MB < 100 MB”。
func FormatBytesBelow(actual, limit int64) string {
	actualStr := FormatBytes(actual)
	limitStr := FormatBytes(limit)
	if actual < limit && actualStr == limitStr {
		return limitStr + " - " + FormatBytes(limit-actual) + " < " + limitStr
	}
	return actualStr + " < " + limitStr
}
