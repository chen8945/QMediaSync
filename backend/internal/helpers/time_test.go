package helpers

import (
	"math"
	"testing"
	"time"
)

func TestParseRFC3339UnixMilli(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		want    int64
		wantErr bool
	}{
		{
			name:  "UTC 整秒时间",
			value: "2026-06-28T13:31:43Z",
			want:  time.Date(2026, 6, 28, 13, 31, 43, 0, time.UTC).UnixMilli(),
		},
		{
			name:  "UTC 毫秒时间",
			value: "2026-06-28T13:31:43.456Z",
			want:  time.Date(2026, 6, 28, 13, 31, 43, 456_000_000, time.UTC).UnixMilli(),
		},
		{
			name:  "带时区偏移毫秒时间",
			value: "2026-06-28T21:31:43.789+08:00",
			want:  time.Date(2026, 6, 28, 13, 31, 43, 789_000_000, time.UTC).UnixMilli(),
		},
		{
			name:    "非法 RFC3339",
			value:   "2026-06-28 13:31:43",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseRFC3339UnixMilli(tt.value)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseRFC3339UnixMilli(%q) error = nil, want error", tt.value)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRFC3339UnixMilli(%q) error = %v", tt.value, err)
			}
			if got != tt.want {
				t.Fatalf("ParseRFC3339UnixMilli(%q) = %d, want %d", tt.value, got, tt.want)
			}
		})
	}
}

func TestUnixMilliToTime(t *testing.T) {
	timestamp := time.Date(2026, 6, 28, 13, 31, 43, 456_000_000, time.UTC).UnixMilli()

	got := UnixMilliToTime(timestamp)
	if got.Location() != time.UTC {
		t.Fatalf("UnixMilliToTime(%d) location = %v, want UTC", timestamp, got.Location())
	}
	if got.Format(time.RFC3339Nano) != "2026-06-28T13:31:43.456Z" {
		t.Fatalf("UnixMilliToTime(%d) = %s, want 2026-06-28T13:31:43.456Z", timestamp, got.Format(time.RFC3339Nano))
	}
}

func TestNowUnixMilli(t *testing.T) {
	before := time.Now().UTC().UnixMilli()
	got := NowUnixMilli()
	after := time.Now().UTC().UnixMilli()

	if got < before || got > after {
		t.Fatalf("NowUnixMilli() = %d, want between %d and %d", got, before, after)
	}
}

func TestFormatUnixMilliLogTime(t *testing.T) {
	tests := []struct {
		name  string
		value int64
		want  string
	}{
		{
			name:  "有效毫秒时间戳",
			value: time.Date(2026, 6, 28, 13, 31, 43, 789_000_000, time.Local).UnixMilli(),
			want:  "2026-06-28 13:31:43",
		},
		{
			name:  "零值时间戳",
			value: 0,
			want:  "未设置",
		},
		{
			name:  "负值时间戳",
			value: -1000,
			want:  "未设置",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FormatUnixMilliLogTime(tt.value); got != tt.want {
				t.Fatalf("FormatUnixMilliLogTime(%d) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}

func TestFormatDuration(t *testing.T) {
	tests := []struct {
		name string
		d    time.Duration
		want string
	}{
		{name: "负数按零处理", d: -500 * time.Millisecond, want: "0 毫秒"},
		{name: "零耗时", d: 0, want: "0 毫秒"},
		{name: "正值不足 1 毫秒", d: 500 * time.Microsecond, want: "<1 毫秒"},
		{name: "亚秒 1 毫秒", d: time.Millisecond, want: "1 毫秒"},
		{name: "亚秒 450 毫秒", d: 450 * time.Millisecond, want: "450 毫秒"},
		{name: "亚秒四舍五入边界内", d: 999*time.Millisecond + 400*time.Microsecond, want: "999 毫秒"},
		{name: "亚秒四舍五入进位到秒", d: 999*time.Millisecond + 600*time.Microsecond, want: "1 秒"},
		{name: "整秒下界", d: time.Second, want: "1 秒"},
		{name: "非整秒去尾零", d: 1500 * time.Millisecond, want: "1.5 秒"},
		{name: "非整秒保留两位小数", d: 1234 * time.Millisecond, want: "1.23 秒"},
		{name: "非整秒四舍五入", d: 1235 * time.Millisecond, want: "1.24 秒"},
		{name: "秒上界不进位", d: 59994 * time.Millisecond, want: "59.99 秒"},
		{name: "秒上界进位到分钟", d: 59995 * time.Millisecond, want: "1 分钟"},
		{name: "整分钟使用分钟", d: time.Minute, want: "1 分钟"},
		{name: "十五分钟", d: 15 * time.Minute, want: "15 分钟"},
		{name: "分钟带秒忽略亚秒", d: 61999 * time.Millisecond, want: "1 分 1 秒"},
		{name: "分钟上界", d: 3599999 * time.Millisecond, want: "59 分 59 秒"},
		{name: "整小时省略零段", d: time.Hour, want: "1 小时"},
		{name: "小时带分省略零秒", d: time.Hour + 5*time.Minute, want: "1 小时 5 分"},
		{name: "整天省略零段", d: 24 * time.Hour, want: "1 天"},
		{name: "超过 24 小时进位到天", d: 25*time.Hour + time.Minute + time.Second + 500*time.Millisecond, want: "1 天 1 小时 1 分 1 秒"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FormatDuration(tt.d); got != tt.want {
				t.Fatalf("FormatDuration(%v) = %q, want %q", tt.d, got, tt.want)
			}
		})
	}
}

func TestFormatDurationMs(t *testing.T) {
	tests := []struct {
		name string
		ms   int64
		want string
	}{
		{name: "负数与零按零毫秒处理", ms: -500, want: "0 毫秒"},
		{name: "常规毫秒透传 FormatDuration", ms: 1500, want: "1.5 秒"},
		{name: "超出 time.Duration 范围时安全防溢出", ms: 10_000_000_000_000, want: "115740 天 17 小时 46 分 40 秒"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FormatDurationMs(tt.ms); got != tt.want {
				t.Fatalf("FormatDurationMs(%d) = %q, want %q", tt.ms, got, tt.want)
			}
		})
	}
}

func TestSameSecondUnixMilli(t *testing.T) {
	tests := []struct {
		name string
		a, b int64
		want bool
	}{
		{name: "同一正秒起止毫秒", a: 1_700_000_000_000, b: 1_700_000_000_999, want: true},
		{name: "常规亚秒与整秒同秒", a: 1_700_000_000_456, b: 1_700_000_000_000, want: true},
		{name: "跨正秒边界", a: 1_700_000_000_999, b: 1_700_000_001_000, want: false},
		{name: "零点同秒", a: 0, b: 999, want: true},
		{name: "零点跨秒", a: 0, b: 1000, want: false},
		{name: "负一毫秒与零点不同秒", a: -1, b: 0, want: false},
		{name: "负秒同秒范围", a: -1000, b: -1, want: true},
		{name: "负秒跨秒边界", a: -1001, b: -1000, want: false},
		{name: "MinInt64 同秒范围", a: math.MinInt64, b: math.MinInt64 + 807, want: true},
		{name: "MinInt64 跨秒边界", a: math.MinInt64, b: math.MinInt64 + 808, want: false},
		{name: "MaxInt64 同秒范围", a: math.MaxInt64, b: math.MaxInt64 - 807, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SameSecondUnixMilli(tt.a, tt.b); got != tt.want {
				t.Fatalf("SameSecondUnixMilli(%d, %d) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
		})
	}

	t.Run("与 time.UnixMilli().Unix() 边界等价", func(t *testing.T) {
		boundaries := []int64{
			math.MinInt64,
			math.MinInt64 + 807,
			math.MinInt64 + 808,
			-1001,
			-1000,
			-999,
			-1,
			0,
			1,
			999,
			1000,
			1001,
			1_700_000_000_456,
			math.MaxInt64 - 807,
			math.MaxInt64,
		}
		for _, v := range boundaries {
			got := floorDiv1000(v)
			want := time.UnixMilli(v).Unix()
			if got != want {
				t.Fatalf("floorDiv1000(%d) = %d, want time.UnixMilli(%d).Unix() = %d", v, got, v, want)
			}
		}
		for _, a := range boundaries {
			for _, b := range boundaries {
				got := SameSecondUnixMilli(a, b)
				want := time.UnixMilli(a).Unix() == time.UnixMilli(b).Unix()
				if got != want {
					t.Fatalf("SameSecondUnixMilli(%d, %d) = %v, want %v", a, b, got, want)
				}
			}
		}
	})
}

func TestSafeMultiplyInt64(t *testing.T) {
	const mib = int64(1024 * 1024)
	const sec = int64(1000)
	maxMiB := math.MaxInt64 / mib
	minMiB := math.MinInt64 / mib
	maxSec := math.MaxInt64 / sec
	minSec := math.MinInt64 / sec

	tests := []struct {
		name   string
		value  int64
		factor int64
		want   int64
		wantOK bool
	}{
		{name: "乘数为零拒绝", value: 10, factor: 0, want: 0, wantOK: false},
		{name: "负乘数拒绝", value: 10, factor: -1, want: 0, wantOK: false},
		{name: "MinInt64 乘以 -1 拒绝", value: math.MinInt64, factor: -1, want: 0, wantOK: false},
		{name: "零值正常相乘", value: 0, factor: 1000, want: 0, wantOK: true},
		{name: "正常 MiB 转字节", value: 100, factor: mib, want: 100 * mib, wantOK: true},
		{name: "负值安全相乘", value: -5, factor: 1000, want: -5000, wantOK: true},
		{name: "MiB 正上界精确安全", value: maxMiB, factor: mib, want: maxMiB * mib, wantOK: true},
		{name: "MiB 正上界加一溢出", value: maxMiB + 1, factor: mib, want: 0, wantOK: false},
		{name: "MiB 负下界精确等于 MinInt64", value: minMiB, factor: mib, want: math.MinInt64, wantOK: true},
		{name: "MiB 负下界减一溢出", value: minMiB - 1, factor: mib, want: 0, wantOK: false},
		{name: "毫秒正上界精确安全", value: maxSec, factor: 1000, want: maxSec * 1000, wantOK: true},
		{name: "毫秒正上界加一溢出", value: maxSec + 1, factor: 1000, want: 0, wantOK: false},
		{name: "毫秒负下界精确安全", value: minSec, factor: 1000, want: minSec * 1000, wantOK: true},
		{name: "毫秒负下界减一溢出", value: minSec - 1, factor: 1000, want: 0, wantOK: false},
		{name: "乘数为 1 覆盖极值", value: math.MinInt64, factor: 1, want: math.MinInt64, wantOK: true},
		{name: "乘数为 1 覆盖正极值", value: math.MaxInt64, factor: 1, want: math.MaxInt64, wantOK: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := SafeMultiplyInt64(tt.value, tt.factor)
			if ok != tt.wantOK || got != tt.want {
				t.Fatalf("SafeMultiplyInt64(%d, %d) = (%d, %v), want (%d, %v)", tt.value, tt.factor, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestUnixSecondsToMillis(t *testing.T) {
	const maxSafeSec = math.MaxInt64 / 1000
	const minSafeSec = math.MinInt64 / 1000

	tests := []struct {
		name string
		sec  int64
		want int64
	}{
		{name: "零值返回零", sec: 0, want: 0},
		{name: "常规正秒时间戳", sec: 1_700_000_800, want: 1_700_000_800_000},
		{name: "常规负秒时间戳", sec: -5, want: -5000},
		{name: "正上界精确转换", sec: maxSafeSec, want: maxSafeSec * 1000},
		{name: "正上界加一溢出回退零", sec: maxSafeSec + 1, want: 0},
		{name: "最大 int64 溢出回退零", sec: math.MaxInt64, want: 0},
		{name: "负下界精确转换", sec: minSafeSec, want: minSafeSec * 1000},
		{name: "负下界减一溢出回退零", sec: minSafeSec - 1, want: 0},
		{name: "最小 int64 溢出回退零", sec: math.MinInt64, want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := UnixSecondsToMillis(tt.sec); got != tt.want {
				t.Fatalf("UnixSecondsToMillis(%d) = %d, want %d", tt.sec, got, tt.want)
			}
		})
	}
}

func TestParseLegacyUTC8Time(t *testing.T) {
	origLocal := time.Local
	t.Cleanup(func() { time.Local = origLocal })

	for _, loc := range []*time.Location{
		time.UTC,
		time.FixedZone("EST", -5*3600),
		time.FixedZone("EDT", -4*3600),
	} {
		time.Local = loc
		// v74 无偏移时间串按历史固定 UTC+8 解释，不随目标进程 time.Local 偏移。
		gotNaive, ok := ParseLegacyUTC8Time("2026-01-10 12:00:00")
		if !ok {
			t.Fatalf("loc=%v 解析无偏移旧时间失败", loc)
		}
		wantNaive := time.Date(2026, 1, 10, 4, 0, 0, 0, time.UTC)
		if !gotNaive.Equal(wantNaive) {
			t.Fatalf("loc=%v 无偏移时间 = %s，期望 %s", loc, gotNaive.UTC().Format(time.RFC3339), wantNaive.Format(time.RFC3339))
		}

		// 带显式时区偏移的格式按原偏移解析。
		gotExplicit, ok := ParseLegacyUTC8Time("2026-01-10T12:00:00Z")
		if !ok {
			t.Fatalf("loc=%v 解析带偏移时间失败", loc)
		}
		wantExplicit := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
		if !gotExplicit.Equal(wantExplicit) {
			t.Fatalf("loc=%v 带偏移时间 = %s，期望 %s", loc, gotExplicit.UTC().Format(time.RFC3339), wantExplicit.Format(time.RFC3339))
		}
	}
}
