package updater

import (
	"strings"

	"github.com/hashicorp/go-version"
)

type parsedSemver struct {
	ver          *version.Version
	segments     []int
	isPrerelease bool
}

func normalizeVersionString(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "v") || strings.HasPrefix(trimmed, "V") {
		return trimmed[1:]
	}
	return trimmed
}

func parseVersionInfo(raw string) (parsedSemver, bool) {
	normalized := normalizeVersionString(raw)
	if normalized == "" {
		return parsedSemver{}, false
	}
	parsed, err := version.NewVersion(normalized)
	if err != nil || parsed == nil {
		return parsedSemver{}, false
	}
	segs := parsed.Segments()
	if len(segs) == 0 {
		return parsedSemver{}, false
	}
	return parsedSemver{
		ver:          parsed,
		segments:     segs,
		isPrerelease: parsed.Prerelease() != "",
	}, true
}

func compareSegmentSlices(a, b []int) int {
	maxLen := max(len(a), len(b))
	for i := range maxLen {
		var va, vb int
		if i < len(a) {
			va = a[i]
		}
		if i < len(b) {
			vb = b[i]
		}
		if va < vb {
			return -1
		}
		if va > vb {
			return 1
		}
	}
	return 0
}

// IsPrereleaseVersion 判断版本号是否包含预发布标识（如 0.15.21-beta.20261207010815.g7730964）。
func IsPrereleaseVersion(raw string) bool {
	info, ok := parseVersionInfo(raw)
	return ok && info.isPrerelease
}

// CompareCoreVersion 比较两个版本号的基础数字段（忽略 v 前缀、预发布后缀与构建元数据）。
func CompareCoreVersion(a, b string) (int, bool) {
	infoA, okA := parseVersionInfo(a)
	infoB, okB := parseVersionInfo(b)
	if !okA || !okB {
		return 0, false
	}
	return compareSegmentSlices(infoA.segments, infoB.segments), true
}

// IsUpgradeAvailable 判断目标版本是否为严格高于当前基础版本的正式可升级版本。
// 遵循项目 Beta 语义：同基线的测试版（如 0.15.21-beta.xxx 面对 v0.15.21）不提示更新，防止误报或降级。
func IsUpgradeAvailable(currentRaw, targetRaw string) bool {
	currentInfo, okCur := parseVersionInfo(currentRaw)
	targetInfo, okTarget := parseVersionInfo(targetRaw)
	if !okCur || !okTarget || targetInfo.isPrerelease {
		return false
	}
	return compareSegmentSlices(targetInfo.segments, currentInfo.segments) > 0
}

// IsSameExactVersion 判断两个版本号在归一化可选 v 前缀后是否为同一构建版本（区分测试版与正式版）。
func IsSameExactVersion(currentRaw, targetRaw string) bool {
	curTrimmed := normalizeVersionString(currentRaw)
	targetTrimmed := normalizeVersionString(targetRaw)
	if curTrimmed == "" || targetTrimmed == "" {
		return false
	}
	curInfo, okCur := parseVersionInfo(currentRaw)
	targetInfo, okTarget := parseVersionInfo(targetRaw)
	if okCur && okTarget {
		return curInfo.ver.Equal(targetInfo.ver)
	}
	return curTrimmed == targetTrimmed
}
