package browser

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"qmediasync/internal/models"
)

func TestSourceCapability(t *testing.T) {
	tests := []struct {
		name       string
		sourceType models.SourceType
		sortBy     string
		wantBatch  int
		wantErr    bool
	}{
		{name: "115 支持类型排序", sourceType: models.SourceType115, sortBy: "type", wantBatch: 1000},
		{name: "百度不支持类型排序", sourceType: models.SourceTypeBaiduPan, sortBy: "type", wantErr: true},
		{name: "OpenList 默认顺序", sourceType: models.SourceTypeOpenList, sortBy: "default", wantBatch: 500},
		{name: "OpenList 第一版不支持 name 排序", sourceType: models.SourceTypeOpenList, sortBy: "name", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			capability, err := GetSourceCapability(tt.sourceType, tt.sortBy, "asc")
			if (err != nil) != tt.wantErr {
				t.Fatalf("GetSourceCapability() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && capability.BatchSize != tt.wantBatch {
				t.Fatalf("BatchSize = %d, want %d", capability.BatchSize, tt.wantBatch)
			}
		})
	}
}

func TestComputeBatchRanges(t *testing.T) {
	ranges := ComputeBatchRanges(3, 200, 500)
	if len(ranges) != 2 {
		t.Fatalf("ranges len = %d, want 2", len(ranges))
	}
	if ranges[0].Start != 0 || ranges[1].Start != 500 {
		t.Fatalf("ranges = %+v, want starts 0 and 500", ranges)
	}
}

func TestBuildBaiduSyntheticTotal(t *testing.T) {
	total, hasMore := BuildBaiduSyntheticTotal(0, 1000, 1000)
	if total != 1001 || !hasMore {
		t.Fatalf("full batch total=%d hasMore=%v, want 1001 true", total, hasMore)
	}
	total, hasMore = BuildBaiduSyntheticTotal(1000, 30, 1000)
	if total != 1030 || hasMore {
		t.Fatalf("partial batch total=%d hasMore=%v, want 1030 false", total, hasMore)
	}
}

func TestSliceFileItems(t *testing.T) {
	items := make([]*FileItem, 0, 1000)
	for i := 1000; i < 2000; i++ {
		items = append(items, &FileItem{Id: fmt.Sprintf("%d", i), Name: fmt.Sprintf("item-%d", i)})
	}
	got := SliceFileItems(items, 1000, 7, 200)
	if len(got) != 200 {
		t.Fatalf("len = %d, want 200", len(got))
	}
	if got[0].Id != "1200" || got[199].Id != "1399" {
		t.Fatalf("range = %s..%s, want 1200..1399", got[0].Id, got[199].Id)
	}
}

func TestBuildFileListResult(t *testing.T) {
	tests := []struct {
		name         string
		items        []*FileItem
		total        int64
		page         int
		pageSize     int
		wantTotal    int64
		wantPage     int
		wantPageSize int
	}{
		{
			name: "保留服务端返回的目录总数",
			items: []*FileItem{
				{Id: "1", Name: "电影.mkv", IsDirectory: false, Size: 1024, ModifiedAt: 100},
			},
			total:        305,
			page:         2,
			pageSize:     100,
			wantTotal:    305,
			wantPage:     2,
			wantPageSize: 100,
		},
		{
			name: "服务端没有总数时使用已加载条数兜底",
			items: []*FileItem{
				{Id: "1", Name: "a.mkv"},
				{Id: "2", Name: "b.mkv"},
			},
			total:        0,
			page:         1,
			pageSize:     100,
			wantTotal:    2,
			wantPage:     1,
			wantPageSize: 100,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := BuildFileListResult(FileListResultOptions{
				List:     tt.items,
				Total:    tt.total,
				Page:     tt.page,
				PageSize: tt.pageSize,
			})

			if len(response.List) != len(tt.items) {
				t.Fatalf("list 数量 = %d，期望 %d", len(response.List), len(tt.items))
			}
			if response.Total != tt.wantTotal {
				t.Fatalf("total = %d，期望 %d", response.Total, tt.wantTotal)
			}
			if response.Page != tt.wantPage {
				t.Fatalf("page = %d，期望 %d", response.Page, tt.wantPage)
			}
			if response.PageSize != tt.wantPageSize {
				t.Fatalf("page_size = %d，期望 %d", response.PageSize, tt.wantPageSize)
			}
		})
	}
}

func TestBuildFileListResultMeta(t *testing.T) {
	resp := BuildFileListResult(FileListResultOptions{
		List:       []*FileItem{{Id: "1"}},
		Total:      1001,
		TotalExact: false,
		HasMore:    true,
		Page:       1,
		PageSize:   50,
		SortBy:     "name",
		SortOrder:  "asc",
		Cache:      CacheMeta{Status: CacheMiss, BatchStart: 0, BatchSize: 1000},
	})
	if resp.TotalExact || !resp.HasMore || resp.Cache.Status != CacheMiss {
		t.Fatalf("response meta = %+v", resp)
	}
}

func TestBuildOpenListRemoveTarget(t *testing.T) {
	tests := []struct {
		name      string
		parentID  string
		fileID    string
		wantDir   string
		wantNames []string
		wantErr   bool
	}{
		{name: "使用当前目录和完整文件路径", parentID: "/Movies", fileID: "/Movies/A.mkv", wantDir: "/Movies", wantNames: []string{"A.mkv"}},
		{name: "根目录删除", parentID: "/", fileID: "/A.mkv", wantDir: "/", wantNames: []string{"A.mkv"}},
		{name: "父目录为空时从文件路径推导", parentID: "", fileID: "/Movies/A.mkv", wantDir: "/Movies", wantNames: []string{"A.mkv"}},
		{name: "拒绝根路径删除", parentID: "/", fileID: "/", wantErr: true},
		{name: "拒绝父目录不匹配", parentID: "/Movies", fileID: "/Other/A.mkv", wantErr: true},
		{name: "保留文件和父目录末尾空格", parentID: "/Movies ", fileID: "/Movies /A.mkv ", wantDir: "/Movies ", wantNames: []string{"A.mkv "}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, names, err := BuildOpenListRemoveTarget(tt.parentID, tt.fileID)
			if (err != nil) != tt.wantErr {
				t.Fatalf("BuildOpenListRemoveTarget() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if dir != tt.wantDir {
				t.Fatalf("dir = %s, want %s", dir, tt.wantDir)
			}
			if len(names) != len(tt.wantNames) || names[0] != tt.wantNames[0] {
				t.Fatalf("names = %+v, want %+v", names, tt.wantNames)
			}
		})
	}
}

func TestSplitOpenListFileIDs(t *testing.T) {
	dir, names, err := SplitOpenListFileIDs("/Movies", []string{"/Movies/A.mkv", "/Movies/B"})
	if err != nil {
		t.Fatalf("SplitOpenListFileIDs() error = %v", err)
	}
	if dir != "/Movies" || len(names) != 2 || names[0] != "A.mkv" || names[1] != "B" {
		t.Fatalf("dir = %s, names = %+v", dir, names)
	}

	dir, names, err = SplitOpenListFileIDs("", []string{"/Movies/A.mkv", "/Movies/B.mkv"})
	if err != nil {
		t.Fatalf("SplitOpenListFileIDs() error = %v", err)
	}
	if dir != "/Movies" || len(names) != 2 || names[0] != "A.mkv" || names[1] != "B.mkv" {
		t.Fatalf("dir = %s, names = %+v", dir, names)
	}

	if _, _, err := SplitOpenListFileIDs("/", []string{"/"}); err == nil {
		t.Fatal("SplitOpenListFileIDs() error = nil, want error for root path")
	}
	if _, _, err := SplitOpenListFileIDs("", []string{"/Movies/A.mkv", "/Other/B.mkv"}); err == nil {
		t.Fatal("跨目录批量操作必须在提交前被拒绝")
	}
}

func TestBuildBaiduTransferItems(t *testing.T) {
	spaced, err := BuildBaiduTransferItems([]string{"/source/A.mkv "}, "/dest ")
	if err != nil {
		t.Fatalf("BuildBaiduTransferItems spaced error = %v", err)
	}
	if spaced[0].Path != "/source/A.mkv " || spaced[0].NewName != "A.mkv " || spaced[0].Dest != "/dest " {
		t.Fatalf("路径空白被修改：%+v", spaced[0])
	}
	items, err := BuildBaiduTransferItems([]string{"/source/A.mkv", "source/B.mkv", `source\sub\Good, Bad.mkv`, "/ "}, `dest\dir`)
	if err != nil {
		t.Fatalf("BuildBaiduTransferItems valid error = %v", err)
	}
	if len(items) != 4 {
		t.Fatalf("len = %d, want 4", len(items))
	}
	if items[0].Path != "/source/A.mkv" || items[0].Dest != "/dest/dir" || items[0].NewName != "A.mkv" {
		t.Fatalf("items[0] = %+v", items[0])
	}
	if items[1].Path != "/source/B.mkv" || items[1].Dest != "/dest/dir" || items[1].NewName != "B.mkv" {
		t.Fatalf("items[1] = %+v", items[1])
	}
	if items[2].Path != "/source/sub/Good, Bad.mkv" || items[2].Dest != "/dest/dir" || items[2].NewName != "Good, Bad.mkv" {
		t.Fatalf("items[2] = %+v", items[2])
	}
	if items[3].Path != "/ " || items[3].Dest != "/dest/dir" || items[3].NewName != " " {
		t.Fatalf("items[3] = %+v", items[3])
	}

	root, err := BuildBaiduTransferItems([]string{"/A.mkv"}, "/")
	if err != nil {
		t.Fatalf("BuildBaiduTransferItems root dest error = %v", err)
	}
	if len(root) != 1 || root[0].Dest != "/" {
		t.Fatalf("root dest = %+v", root)
	}

	for _, bad := range []struct {
		name string
		ids  []string
		dest string
	}{
		{name: "empty_file_ids", ids: nil, dest: "/dest"},
		{name: "blank_source", ids: []string{"   "}, dest: "/dest"},
		{name: "root_source", ids: []string{"/"}, dest: "/dest"},
		{name: "dot_segment", ids: []string{"/source/./A.mkv"}, dest: "/dest"},
		{name: "dotdot_segment", ids: []string{"/source/../A.mkv"}, dest: "/dest"},
		{name: "backslash_dotdot", ids: []string{`source\..\A.mkv`}, dest: "/dest"},
		{name: "blank_dest", ids: []string{"/source/A.mkv"}, dest: "   "},
		{name: "dest_dotdot", ids: []string{"/source/A.mkv"}, dest: "/dest/../escape"},
	} {
		t.Run("reject_"+bad.name, func(t *testing.T) {
			if got, err := BuildBaiduTransferItems(bad.ids, bad.dest); err == nil {
				t.Fatalf("BuildBaiduTransferItems(%v, %q) = %+v, want error", bad.ids, bad.dest, got)
			}
		})
	}
}

func TestCheck115FileOperationResult(t *testing.T) {
	upstreamErr := errors.New("115 错误码 1001")
	for _, tc := range []struct {
		name string
		ok   bool
		err  error
	}{
		{name: "成功", ok: true},
		{name: "失败标记但无错误"},
		{name: "上游错误", err: upstreamErr},
		{name: "成功标记伴随错误", ok: true, err: upstreamErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Check115FileOperationResult(tc.ok, tc.err)
			if tc.err != nil {
				if !errors.Is(got, tc.err) {
					t.Fatalf("错误 = %v，期望保留 %v", got, tc.err)
				}
			} else if (got == nil) != tc.ok {
				t.Fatalf("ok=%v 时错误 = %v", tc.ok, got)
			}
		})
	}
}

func TestJoinOpenListPath(t *testing.T) {
	tests := []struct {
		name   string
		parent string
		child  string
		want   string
	}{
		{name: "根目录子项不生成双斜杠", parent: "/", child: "Movies", want: "/Movies"},
		{name: "空父路径按根目录处理", parent: "", child: "Movies", want: "/Movies"},
		{name: "子目录拼接", parent: "/Media", child: "Movies", want: "/Media/Movies"},
		{name: "清理父路径末尾斜杠", parent: "/Media/", child: "Movies", want: "/Media/Movies"},
		{name: "保留父目录和文件名空格", parent: "/Media ", child: " Movies ", want: "/Media / Movies "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := JoinOpenListPath(tt.parent, tt.child)
			if got != tt.want {
				t.Fatalf("JoinOpenListPath(%q, %q) = %q，期望 %q", tt.parent, tt.child, got, tt.want)
			}
		})
	}
}

func TestNormalizeCachePathUsesSingleRootKey(t *testing.T) {
	tests := []struct {
		name       string
		sourceType models.SourceType
		path       string
		want       string
	}{
		{name: "OpenList 空路径按根目录缓存", sourceType: models.SourceTypeOpenList, path: "", want: "/"},
		{name: "OpenList 根路径保持根目录缓存", sourceType: models.SourceTypeOpenList, path: "/", want: "/"},
		{name: "百度空路径按根目录缓存", sourceType: models.SourceTypeBaiduPan, path: "", want: "/"},
		{name: "百度根路径保持根目录缓存", sourceType: models.SourceTypeBaiduPan, path: "/", want: "/"},
		{name: "115 空路径仍按根 CID 缓存", sourceType: models.SourceType115, path: "", want: "0"},
		{name: "OpenList 缓存键保留空白", sourceType: models.SourceTypeOpenList, path: "/Movies ", want: "/Movies "},
		{name: "百度缓存键保留空白", sourceType: models.SourceTypeBaiduPan, path: "/Movies ", want: "/Movies "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizeCachePath(tt.sourceType, tt.path)
			if got != tt.want {
				t.Fatalf("NormalizeCachePath(%s, %q) = %q，期望 %q", tt.sourceType, tt.path, got, tt.want)
			}
		})
	}
}

func TestInvalidateDeletedPath(t *testing.T) {
	previousCache := SwapDefaultCache(NewBatchCache(10, time.Minute))
	t.Cleanup(func() {
		SwapDefaultCache(previousCache)
	})

	cache := DefaultCache()
	now := time.Now()
	parent := CacheKey{SourceType: string(models.SourceTypeOpenList), AccountID: 1, Path: "/", SortBy: "default", SortOrder: "asc", Filter: "none", BatchStart: 0, BatchSize: 500}
	target := CacheKey{SourceType: string(models.SourceTypeOpenList), AccountID: 1, Path: "/Movies", SortBy: "default", SortOrder: "asc", Filter: "none", BatchStart: 0, BatchSize: 500}
	child := CacheKey{SourceType: string(models.SourceTypeOpenList), AccountID: 1, Path: "/Movies/Season 1", SortBy: "default", SortOrder: "asc", Filter: "none", BatchStart: 0, BatchSize: 500}
	sibling := CacheKey{SourceType: string(models.SourceTypeOpenList), AccountID: 1, Path: "/Movies2", SortBy: "default", SortOrder: "asc", Filter: "none", BatchStart: 0, BatchSize: 500}

	cache.Set(parent, Batch{}, now)
	cache.Set(target, Batch{}, now)
	cache.Set(child, Batch{}, now)
	cache.Set(sibling, Batch{}, now)

	InvalidateDeletedPath(models.SourceTypeOpenList, 1, "/", "/Movies")
	if _, ok := cache.Get(parent, now); ok {
		t.Fatal("删除目录后父目录缓存应失效")
	}
	if _, ok := cache.Get(target, now); ok {
		t.Fatal("删除目录后被删目录缓存应失效")
	}
	if _, ok := cache.Get(child, now); ok {
		t.Fatal("删除目录后被删目录子路径缓存应失效")
	}
	if _, ok := cache.Get(sibling, now); !ok {
		t.Fatal("删除目录不应清理相似前缀兄弟目录")
	}
}

func TestBrowse115Options(t *testing.T) {
	first, mixed := true, false
	for _, tc := range []struct {
		name, field, direction, order, asc string
		first                              *bool
		custom                             int
	}{
		{name: "文件列表旧默认", order: "file_name", asc: "1", custom: 1},
		{name: "修改时间升序默认置顶", field: "time", direction: "asc", order: "user_utime", asc: "1", custom: 1},
		{name: "修改时间降序置顶", field: "time", direction: "desc", first: &first, order: "user_utime", asc: "0", custom: 1},
		{name: "大小降序混排", field: "size", direction: "desc", first: &mixed, order: "file_size", asc: "0", custom: 2},
		{name: "类型升序", field: "type", direction: "asc", order: "file_type", asc: "1", custom: 1},
		{name: "跟随网盘不发送字段方向", field: "default", custom: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options, err := browse115Options(tc.field, tc.direction, tc.first)
			if err != nil || options.Order != tc.order || options.Asc != tc.asc || options.CustomOrder == nil || *options.CustomOrder != tc.custom {
				t.Fatalf("选项 = %+v，错误 = %v", options, err)
			}
		})
	}
}
