package browser

import (
	"slices"
	"testing"

	"qmediasync/internal/models"
)

func TestSortOptionsAndValidation(t *testing.T) {
	opts, err := SortOptionsFor(models.SourceType115, "files")
	if err != nil {
		t.Fatalf("SortOptionsFor(115, files) error = %v", err)
	}
	if !opts.FoldersFirst || opts.Default.FoldersFirst == nil || !*opts.Default.FoldersFirst || opts.Default.SortBy != "name" || !slices.Contains(opts.Fields, "default") {
		t.Fatalf("115 文件能力异常：%+v", opts)
	}

	dirOpts, err := SortOptionsFor(models.SourceType115, "directories")
	if err != nil {
		t.Fatalf("SortOptionsFor(115, directories) error = %v", err)
	}
	if dirOpts.FoldersFirst || slices.Contains(dirOpts.Fields, "size") || slices.Contains(dirOpts.Fields, "type") {
		t.Fatalf("目录能力不应含文件专属字段：%+v", dirOpts)
	}

	if _, err := SortOptionsFor(models.SourceTypeLocal, "files"); err == nil {
		t.Fatal("本地来源不应支持 files 排序能力")
	}
	if _, err := SortOptionsFor(models.SourceType115, "invalid"); err == nil {
		t.Fatal("非法 scope 必须被拒绝")
	}

	falseVal := false
	for _, tc := range []struct {
		name   string
		source models.SourceType
		scope  string
		sortBy string
		order  string
		first  *bool
	}{
		{name: "OpenList不支持名称排序", source: models.SourceTypeOpenList, scope: "files", sortBy: "name"},
		{name: "115跟随网盘不能降序", source: models.SourceType115, scope: "files", sortBy: "default", order: "desc"},
		{name: "115跟随网盘不能指定置顶", source: models.SourceType115, scope: "files", sortBy: "default", first: &falseVal},
		{name: "百度不支持文件夹置顶", source: models.SourceTypeBaiduPan, scope: "files", sortBy: "name", first: &falseVal},
		{name: "目录指定方向必须指定字段", source: models.SourceType115, scope: "directories", order: "asc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateSort(tc.source, tc.scope, tc.sortBy, tc.order, tc.first); err == nil {
				t.Fatalf("非法排序组合未被拒绝：%+v", tc)
			}
		})
	}
}
