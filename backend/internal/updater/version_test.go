package updater

import "testing"

func TestVersionComparisonAndBetaUpgradeSemantics(t *testing.T) {
	t.Run("IsPrereleaseVersion", func(t *testing.T) {
		cases := []struct {
			version string
			want    bool
		}{
			{version: "0.15.21-beta.20261207010815.g7730964", want: true},
			{version: "v0.15.22-rc.1", want: true},
			{version: "v0.15.21", want: false},
			{version: "0.15.21", want: false},
			{version: "dev", want: false},
			{version: "", want: false},
		}
		for _, tc := range cases {
			if got := IsPrereleaseVersion(tc.version); got != tc.want {
				t.Errorf("IsPrereleaseVersion(%q) = %v, want %v", tc.version, got, tc.want)
			}
		}
	})

	t.Run("IsUpgradeAvailable", func(t *testing.T) {
		cases := []struct {
			name    string
			current string
			target  string
			want    bool
		}{
			{name: "同正式版不升级", current: "0.15.21", target: "v0.15.21", want: false},
			{name: "正式版正常小版本升级", current: "v0.15.21", target: "v0.15.22", want: true},
			{name: "同基线Beta面对正式版不误报也不降级", current: "0.15.21-beta.20261207010815.g7730964", target: "v0.15.21", want: false},
			{name: "Beta面对更高基线正式版提示升级", current: "0.15.21-beta.20261207010815.g7730964", target: "v0.15.22", want: true},
			{name: "超前Beta面对旧正式版不提示升级", current: "0.15.22-beta.1", target: "v0.15.21", want: false},
			{name: "两位数修订号按数字比较", current: "v0.15.9", target: "v0.15.10", want: true},
			{name: "旧正式版面对更低版本不降级", current: "v0.15.22", target: "v0.15.21", want: false},
			{name: "预发布目标不被视为可自动升级目标", current: "v0.15.21", target: "v0.15.22-beta.1", want: false},
			{name: "无法解析的当前版本不提示升级", current: "dev", target: "v0.15.22", want: false},
			{name: "目标版本为空不提示升级", current: "v0.15.21", target: "", want: false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := IsUpgradeAvailable(tc.current, tc.target); got != tc.want {
					t.Fatalf("IsUpgradeAvailable(%q, %q) = %v, want %v", tc.current, tc.target, got, tc.want)
				}
			})
		}
	})

	t.Run("CompareCoreVersion", func(t *testing.T) {
		if cmp, ok := CompareCoreVersion("v0.15.9", "0.15.10"); !ok || cmp >= 0 {
			t.Fatalf("CompareCoreVersion(v0.15.9, 0.15.10) = (%d, %v), want (<0, true)", cmp, ok)
		}
		if cmp, ok := CompareCoreVersion("0.15.21-beta.1", "v0.15.21"); !ok || cmp != 0 {
			t.Fatalf("CompareCoreVersion(0.15.21-beta.1, v0.15.21) = (%d, %v), want (0, true)", cmp, ok)
		}
		if _, ok := CompareCoreVersion("dev", "v0.15.21"); ok {
			t.Fatal("CompareCoreVersion(dev, v0.15.21) should fail parsing")
		}
	})

	t.Run("IsSameExactVersion", func(t *testing.T) {
		if !IsSameExactVersion("0.15.21", "v0.15.21") {
			t.Fatal("正式版归一化 v 前缀后应视为相同构建")
		}
		if IsSameExactVersion("0.15.21-beta.20261207010815.g7730964", "v0.15.21") {
			t.Fatal("同基线测试版与正式版在安装核验时不可视为相同构建")
		}
	})

	t.Run("filterAndSortReleasesWithPreRelease_过滤未勾选Prerelease的预发布Tag", func(t *testing.T) {
		u := NewGitHubUpdater("owner", "repo", "v0.15.21")
		filtered := u.filterAndSortReleasesWithPreRelease([]GitHubRelease{
			{TagName: "v0.16.0-beta.1", Prerelease: false, PublishedAt: "2026-12-15T02:00:00Z"},
			{TagName: "v0.15.22", Prerelease: false, PublishedAt: "2026-12-15T01:00:00Z"},
		}, 5, false)
		if len(filtered) != 1 || filtered[0].TagName != "v0.15.22" {
			t.Fatalf("稳定版过滤应剔除预发布 tag，实际：%+v", filtered)
		}
	})
}
