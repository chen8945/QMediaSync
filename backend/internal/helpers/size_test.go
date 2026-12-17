package helpers

import (
	"math"
	"testing"
)

func TestFormatBytes(t *testing.T) {
	tests := []struct {
		name  string
		bytes int64
		want  string
	}{
		{name: "zero", bytes: 0, want: "0 B"},
		{name: "negative", bytes: -1, want: "-1 B"},
		{name: "negative_over_kb", bytes: -2048, want: "-2048 B"},
		{name: "min_int64_safe", bytes: math.MinInt64, want: "-9223372036854775808 B"},
		{name: "bytes", bytes: 512, want: "512 B"},
		{name: "max_bytes", bytes: 1023, want: "1023 B"},
		{name: "exact_kb", bytes: 1024, want: "1 KB"},
		{name: "non_dyadic_two_decimals_kb", bytes: 1167, want: "1.14 KB"},
		{name: "fractional_kb_trimmed", bytes: 1536, want: "1.5 KB"},
		{name: "two_decimals_kb", bytes: 1024 + 256, want: "1.25 KB"},
		{name: "below_promotion_threshold", bytes: 1024*1024 - 6, want: "1023.99 KB"},
		{name: "at_promotion_threshold", bytes: 1024*1024 - 5, want: "1 MB"},
		{name: "rounding_promotes_to_mb", bytes: 1024*1024 - 1, want: "1 MB"},
		{name: "default_cache_20mb", bytes: 20 * 1024 * 1024, want: "20 MB"},
		{name: "archive_512mb", bytes: 512 * 1024 * 1024, want: "512 MB"},
		{name: "exact_gb", bytes: 1024 * 1024 * 1024, want: "1 GB"},
		{name: "exact_tb", bytes: 1024 * 1024 * 1024 * 1024, want: "1 TB"},
		{name: "exact_pb", bytes: 1024 * 1024 * 1024 * 1024 * 1024, want: "1 PB"},
		{name: "max_int64_safe", bytes: math.MaxInt64, want: "8192 PB"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatBytes(tc.bytes); got != tc.want {
				t.Fatalf("FormatBytes(%d) = %q, want %q", tc.bytes, got, tc.want)
			}
		})
	}
}

func TestFormatBytesExceed(t *testing.T) {
	tests := []struct {
		name   string
		actual int64
		limit  int64
		want   string
	}{
		{name: "distinct_mb", actual: 25 * 1024 * 1024, limit: 16 * 1024 * 1024, want: "25 MB > 16 MB"},
		{name: "distinct_bytes", actual: 513, limit: 512, want: "513 B > 512 B"},
		{name: "rounding_equal_adds_byte_diff", actual: 16*1024*1024 + 128, limit: 16 * 1024 * 1024, want: "16 MB + 128 B > 16 MB"},
		{name: "rounding_equal_adds_kb_diff", actual: 16*1024*1024 + 4096, limit: 16 * 1024 * 1024, want: "16 MB + 4 KB > 16 MB"},
		{name: "rounding_equal_adds_mb_diff_gb", actual: 5*1024*1024*1024 + 1024*1024, limit: 5 * 1024 * 1024 * 1024, want: "5 GB + 1 MB > 5 GB"},
		{name: "rounding_equal_near_kb_limit", actual: 4*1024 + 1, limit: 4 * 1024, want: "4 KB + 1 B > 4 KB"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatBytesExceed(tc.actual, tc.limit); got != tc.want {
				t.Fatalf("FormatBytesExceed(%d, %d) = %q, want %q", tc.actual, tc.limit, got, tc.want)
			}
		})
	}
}

func TestFormatBytesBelow(t *testing.T) {
	tests := []struct {
		name   string
		actual int64
		limit  int64
		want   string
	}{
		{name: "常规 MB 低于下限", actual: 80 * 1024 * 1024, limit: 100 * 1024 * 1024, want: "80 MB < 100 MB"},
		{name: "字节级低于下限", actual: 511, limit: 512, want: "511 B < 512 B"},
		{name: "MB 舍入同值补 KB 差值", actual: 100*1024*1024 - 1024, limit: 100 * 1024 * 1024, want: "100 MB - 1 KB < 100 MB"},
		{name: "GB 舍入同值补 MB 差值", actual: 2*1024*1024*1024 - 1024*1024, limit: 2 * 1024 * 1024 * 1024, want: "2 GB - 1 MB < 2 GB"},
		{name: "跨单位进位边界同值补字节差值", actual: 1024*1024 - 1, limit: 1024 * 1024, want: "1 MB - 1 B < 1 MB"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatBytesBelow(tc.actual, tc.limit); got != tc.want {
				t.Fatalf("FormatBytesBelow(%d, %d) = %q, want %q", tc.actual, tc.limit, got, tc.want)
			}
		})
	}
}
