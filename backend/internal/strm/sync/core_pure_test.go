package syncstrm

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestStrmPathResolverPreserves115SpacesAndMapsAllSources(t *testing.T) {
	// 1. 115 路径与文件名严格保留首尾空格。
	full115 := "/剧集/ 带空格目录 / 示例 电影 .mkv"
	dir, name := SplitRemotePath(models.SourceType115, full115)
	if dir != "/剧集/ 带空格目录 " || name != " 示例 电影 .mkv" {
		t.Fatalf("SplitRemotePath(115) = (%q, %q)，期望保留前后空格", dir, name)
	}
	if !RemotePathWithinForSource(models.SourceType115, dir, "/剧集") {
		t.Fatalf("期望 %q 位于 /剧集 下", dir)
	}
	joined := JoinRemotePath(models.SourceType115, dir, name)
	if joined != full115 {
		t.Fatalf("JoinRemotePath(115) = %q，期望 %q", joined, full115)
	}

	// 2. add_path 模式 1 / 2 / 3 / 未知值(0)。
	if got := StrmQueryPathValue(1, full115, name); got != full115 {
		t.Fatalf("add_path=1 got %q want %q", got, full115)
	}
	if got := StrmQueryPathValue(2, full115, name); got != name {
		t.Fatalf("add_path=2 got %q want %q", got, name)
	}
	if got := StrmQueryPathValue(3, full115, name); got != "" {
		t.Fatalf("add_path=3 got %q want empty", got)
	}
	if got := StrmQueryPathValue(0, full115, name); got != "" {
		t.Fatalf("add_path=0 got %q want empty", got)
	}

	// 3. 本地目标路径计算（视频转 .strm，字幕/元数据保持原扩展名）。
	targetRoot := t.TempDir()
	r115 := NewStrmPathResolver(models.SourceType115, "/media", targetRoot, nil)
	strmPath, _ := r115.ResolveLocalPath("/media/Show", "ep01.mkv", true, nil, "")
	if !strings.HasSuffix(strmPath, "/media/Show/ep01.strm") {
		t.Fatalf("ResolveLocalPath video = %q", strmPath)
	}
	subPath, _ := r115.ResolveSubtitleOrMetaPath("/media/Show", "ep01.ass", nil, "")
	if !strings.HasSuffix(subPath, "/media/Show/ep01.ass") {
		t.Fatalf("ResolveSubtitleOrMetaPath = %q", subPath)
	}

	// 4. local 来源使用相对路径计算。
	localSrc := t.TempDir()
	rLocal := NewStrmPathResolver(models.SourceTypeLocal, localSrc, targetRoot, nil)
	localStrm, _ := rLocal.ResolveLocalPath(filepath.Join(localSrc, "Movies"), "demo.mp4", true, nil, "")
	wantLocal := filepath.ToSlash(filepath.Join(targetRoot, "Movies", "demo.strm"))
	if localStrm != wantLocal {
		t.Fatalf("ResolveLocalPath(local) = %q want %q", localStrm, wantLocal)
	}

	// 5. 越界路径拒绝。
	outside := filepath.Join(filepath.Dir(targetRoot), "escape.strm")
	if err := EnsureLocalPathWithinRoot(targetRoot, outside); err == nil {
		t.Fatalf("越界路径 %q 应被拒绝", outside)
	}
}

func TestFilterEvaluatorRules(t *testing.T) {
	cfg := SyncStrmConfig{
		MinVideoSizeBytes:  10 * 1024 * 1024, // 10 MiB
		EnableDownloadMeta: 1,
		VideoExt:           []string{".mkv", ".mp4"},
		MetaExt:            []string{".nfo", ".srt"},
		ExcludeNames:       []string{"sample", "trailer.mkv"},
		ExcludeNameRegexes: []string{`(?i)^preview_.*\.mkv$`},
	}
	eval, err := NewFilterEvaluator(cfg, models.SourceType115, "/media", nil)
	if err != nil {
		t.Fatalf("NewFilterEvaluator failed: %v", err)
	}

	cases := []struct {
		name    string
		file    *SyncFileCache
		allowed bool
		isVideo bool
		isMeta  bool
	}{
		{
			name:    "合格视频",
			file:    &SyncFileCache{SourceType: models.SourceType115, Path: "/media/Movies", FileName: "Movie.MKV", FileSize: 20 * 1024 * 1024},
			allowed: true, isVideo: true,
		},
		{
			name:    "小于最小体积的视频拒绝",
			file:    &SyncFileCache{SourceType: models.SourceType115, Path: "/media/Movies", FileName: "short.mkv", FileSize: 5 * 1024 * 1024},
			allowed: false, isVideo: true,
		},
		{
			name:    "精确排除文件名",
			file:    &SyncFileCache{SourceType: models.SourceType115, Path: "/media/Movies", FileName: "Trailer.mkv", FileSize: 20 * 1024 * 1024},
			allowed: false,
		},
		{
			name:    "精确排除父目录",
			file:    &SyncFileCache{SourceType: models.SourceType115, Path: "/media/Sample", FileName: "movie.mkv", FileSize: 20 * 1024 * 1024},
			allowed: false,
		},
		{
			name:    "正则排除文件名",
			file:    &SyncFileCache{SourceType: models.SourceType115, Path: "/media/Movies", FileName: "PREVIEW_01.mkv", FileSize: 20 * 1024 * 1024},
			allowed: false,
		},
		{
			name:    "合法元数据",
			file:    &SyncFileCache{SourceType: models.SourceType115, Path: "/media/Movies", FileName: "movie.nfo", FileSize: 1024},
			allowed: true, isMeta: true,
		},
		{
			name:    "未知扩展名拒绝",
			file:    &SyncFileCache{SourceType: models.SourceType115, Path: "/media/Movies", FileName: "readme.txt", FileSize: 1024},
			allowed: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := eval.EvaluateFile(tc.file)
			if d.Allowed != tc.allowed || d.IsVideo != tc.isVideo || d.IsMeta != tc.isMeta {
				t.Fatalf("decision=%+v want allowed=%v isVideo=%v isMeta=%v", d, tc.allowed, tc.isVideo, tc.isMeta)
			}
		})
	}

	// 非法正则应返回错误。
	badCfg := SyncStrmConfig{ExcludeNameRegexes: []string{"[unclosed"}}
	if _, err := NewFilterEvaluator(badCfg, models.SourceType115, "/media", nil); err == nil {
		t.Fatal("非法正则应返回错误")
	}
}

func TestStrmContentBuilderAllFourSourcesAndWriterAtomic(t *testing.T) {
	// 1. 115（保留文件名和目录前后空格，空格编码为 %20，path 放末尾）
	file115 := &SyncFileCache{
		SourceType: models.SourceType115,
		Path:       "/media/ 带空格目录 ",
		FileName:   " 带空格视频 .mkv",
		PickCode:   "pc115",
		MTime:      1700000100_000,
		IsVideo:    true,
	}
	b115 := NewStrmContentBuilder(models.SourceType115, "http://qms.local:12333", 1, &models.Account{UserId: "u115", SourceType: models.SourceType115})
	u115, err := b115.Build(file115)
	if err != nil {
		t.Fatalf("115 Build failed: %v", err)
	}
	parsed115, err := url.Parse(u115)
	if err != nil {
		t.Fatalf("parse 115 url: %v", err)
	}
	if parsed115.Path != "/115/url/video.mkv" {
		t.Fatalf("115 url path = %q", parsed115.Path)
	}
	if strings.Contains(parsed115.RawQuery, "+") {
		t.Fatalf("115 query must use %%20 instead of +: %s", parsed115.RawQuery)
	}
	if gotPath := parsed115.Query().Get("path"); gotPath != "/media/ 带空格目录 / 带空格视频 .mkv" {
		t.Fatalf("115 path query did not preserve spaces: %q", gotPath)
	}

	// 2. BaiduPan
	fileBaidu := &SyncFileCache{
		SourceType: models.SourceTypeBaiduPan,
		Path:       "/movies",
		FileName:   "film.mp4",
		PickCode:   "998877",
		IsVideo:    true,
	}
	bBaidu := NewStrmContentBuilder(models.SourceTypeBaiduPan, "http://qms.local:12333", 2, &models.Account{UserId: "ubaidu", SourceType: models.SourceTypeBaiduPan})
	uBaidu, err := bBaidu.Build(fileBaidu)
	if err != nil {
		t.Fatalf("baidu Build failed: %v", err)
	}
	if !strings.HasPrefix(uBaidu, "http://qms.local:12333/baidupan/url/video.mp4?pickcode=998877&userid=ubaidu&path=film.mp4") {
		t.Fatalf("baidu strm url = %q", uBaidu)
	}

	// 3. OpenList（回退 Account.BaseUrl）
	fileOL := &SyncFileCache{
		SourceType:   models.SourceTypeOpenList,
		ParentId:     "/share/anime",
		FileName:     "ep 01.mkv",
		OpenlistSign: "sig-xyz",
		IsVideo:      true,
	}
	bOL := NewStrmContentBuilder(models.SourceTypeOpenList, "", 3, &models.Account{BaseUrl: "http://ol.local:5244/", SourceType: models.SourceTypeOpenList})
	uOL, err := bOL.Build(fileOL)
	if err != nil {
		t.Fatalf("openlist Build failed: %v", err)
	}
	if uOL != "http://ol.local:5244/d/share/anime/ep%2001.mkv?sign=sig-xyz" {
		t.Fatalf("openlist strm url = %q", uOL)
	}

	// 4. Local
	fileLocal := &SyncFileCache{
		SourceType: models.SourceTypeLocal,
		ParentId:   "/mnt/media",
		FileName:   "local.mkv",
		IsVideo:    true,
	}
	bLocal := NewStrmContentBuilder(models.SourceTypeLocal, "", 3, nil)
	uLocal, err := bLocal.Build(fileLocal)
	if err != nil {
		t.Fatalf("local Build failed: %v", err)
	}
	wantLocal := "/mnt/media/local.mkv"
	if runtime.GOOS == "windows" {
		wantLocal = `\mnt\media\local.mkv`
	}
	if uLocal != wantLocal {
		t.Fatalf("local strm content = %q want %q", uLocal, wantLocal)
	}

	// 5. StrmWriter 原子写入 + mtime + 无残留临时文件 + CompareExisting 一致。
	outDir := filepath.Join(t.TempDir(), "nested", "strm")
	target := filepath.Join(outDir, "movie.strm")
	writer := NewStrmWriter()
	if err := writer.WriteAtomic(target, u115, file115.MTime); err != nil {
		t.Fatalf("WriteAtomic failed: %v", err)
	}
	raw, err := os.ReadFile(target)
	if err != nil || string(raw) != u115 {
		t.Fatalf("read written strm = %q err=%v", string(raw), err)
	}
	info, err := os.Stat(target)
	if err != nil || info.ModTime().UTC().UnixMilli() != file115.MTime {
		t.Fatalf("mtime mismatch: got=%v want=%d err=%v", info, file115.MTime, err)
	}
	entries, err := os.ReadDir(outDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("目录中不应残留临时文件: entries=%v err=%v", entries, err)
	}
	if unchanged, reason := b115.CompareExisting(target, file115); !unchanged {
		t.Fatalf("刚写入的 STRM CompareExisting 应一致，reason=%q", reason)
	}
}

func TestCollisionResolverRefCountAddUpdateDeleteAndCaseFolding(t *testing.T) {
	resolver := NewCollisionResolver(WithCaseInsensitiveCollision(true))

	older := &SyncFileCache{
		FileId:        "id-1",
		ParentId:      "dir-1",
		FileName:      "Movie.mkv",
		LocalFilePath: "/strm/Movie.strm",
		MTime:         100,
		SourceType:    models.SourceType115,
		IsVideo:       true,
	}
	newer := &SyncFileCache{
		FileId:        "id-2",
		ParentId:      "dir-1",
		FileName:      "movie.mp4",
		LocalFilePath: "/strm/movie.strm",
		MTime:         200,
		SourceType:    models.SourceType115,
		IsVideo:       true,
	}

	res1 := resolver.Add(older)
	if res1.RefCount != 1 || !res1.IsOwner || res1.Owner.FileId != "id-1" {
		t.Fatalf("add older: %+v", res1)
	}
	res2 := resolver.Add(newer)
	if res2.RefCount != 2 || !res2.IsOwner || res2.Owner.FileId != "id-2" {
		t.Fatalf("add newer case-equivalent sibling: %+v", res2)
	}
	if resolver.RefCount("/strm/MOVIE.STRM") != 2 {
		t.Fatalf("refcount = %d want 2", resolver.RefCount("/strm/MOVIE.STRM"))
	}

	// 删除当前 owner（newer），绝不能丢弃兄弟变体 older，应自动重选 older 为继任 owner！
	delRes := resolver.Delete("id-2")
	if !delRes.Removed || delRes.RemainingCount != 1 || delRes.NewOwner == nil || delRes.NewOwner.FileId != "id-1" {
		t.Fatalf("delete newer did not promote sibling older: %+v", delRes)
	}
	owner, conflict, exists := resolver.Owner("/strm/movie.strm")
	if !exists || conflict || owner == nil || owner.FileId != "id-1" {
		t.Fatalf("after delete owner=%+v conflict=%v exists=%v", owner, conflict, exists)
	}

	// 重新添加 newer 后将其移动到新路径：旧桶应回退给 older，新桶独立存在。
	resolver.Add(newer)
	movedNewer := *newer
	movedNewer.LocalFilePath = "/strm/moved.strm"
	oldKey, oldOwner, cur := resolver.Update(&movedNewer)
	if oldKey == "" || oldOwner == nil || oldOwner.FileId != "id-1" {
		t.Fatalf("move did not promote old bucket sibling: oldKey=%q oldOwner=%+v", oldKey, oldOwner)
	}
	if cur.RefCount != 1 || !cur.IsOwner || resolver.RefCount("/strm/Movie.strm") != 1 {
		t.Fatalf("move new bucket state invalid: cur=%+v oldRef=%d", cur, resolver.RefCount("/strm/Movie.strm"))
	}

	// 115 名称映射冲突：加入映射撞名文件导致 HasNameConflict=true，删除后恢复无冲突！
	mappedConflict := &SyncFileCache{
		FileId:        "id-3",
		ParentId:      "dir-1",
		FileName:      "A/Movie.mkv",
		LocalFilePath: "/strm/Movie.strm",
		MTime:         300,
		SourceType:    models.SourceType115,
		IsVideo:       true,
		mapped115:     true,
	}
	resConflict := resolver.Add(mappedConflict)
	if !resConflict.HasNameConflict || resConflict.Owner != nil || resConflict.RefCount != 2 {
		t.Fatalf("mapped conflict expected nil owner + conflict: %+v", resConflict)
	}
	afterDelConflict := resolver.Delete("id-3")
	if afterDelConflict.HasNameConflict || afterDelConflict.RemainingCount != 1 || afterDelConflict.NewOwner == nil || afterDelConflict.NewOwner.FileId != "id-1" {
		t.Fatalf("deleting mapped conflict should unblock sibling: %+v", afterDelConflict)
	}
}

func TestNormalizedPathLockTableConcurrencyAndNoLeak(t *testing.T) {
	table := &NormalizedPathLockTable{
		entries:         make(map[string]*refCountedPathLock),
		caseInsensitive: true,
	}
	var wg sync.WaitGroup
	sharedCounter := 0
	for i := range 16 {
		wg.Go(func() {
			path := "/media/Show/Episode.strm"
			if i%2 == 1 {
				path = "/media/show/episode.strm"
			}
			for range 50 {
				unlock := table.Lock(path)
				sharedCounter++
				unlock()
				unlock() // 幂等解锁检查
			}
		})
	}
	wg.Wait()
	if sharedCounter != 16*50 {
		t.Fatalf("sharedCounter = %d want %d", sharedCounter, 16*50)
	}
	if got := table.ActiveCount(); got != 0 {
		t.Fatalf("锁表释放后应回收全部条目，ActiveCount=%d", got)
	}
}

func TestRefreshCollectorSupportsBoundAndUnboundTargets(t *testing.T) {
	type submittedCall struct {
		syncPathID uint
		targets    []models.EmbyRefreshTarget
	}
	var calls []submittedCall
	collector := NewRefreshCollector(
		WithRefreshTargetResolver(func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
			return []models.EmbyRefreshTarget{
				{
					MediaServerType:   models.MediaServerEmby,
					ServerID:          "srv-1",
					TargetType:        models.EmbyRefreshTargetTypeLibrary,
					SyncPathID:        sf.SyncPathId,
					FallbackLibraryId: "lib-1",
				},
			}, nil
		}),
		WithRefreshTargetSubmitter(func(syncPathID uint, targets []models.EmbyRefreshTarget) error {
			calls = append(calls, submittedCall{syncPathID: syncPathID, targets: targets})
			return nil
		}),
	)

	// 重复路径应去重；同时支持未绑定 syncPathID=0 和绑定 syncPathID=7。
	if _, err := collector.RecordUnboundLocalPath("/strm/unbound/a.strm", models.SourceType115, 1, "/remote", "a.mkv"); err != nil {
		t.Fatalf("RecordUnboundLocalPath failed: %v", err)
	}
	collector.AddTarget(0, "/strm/unbound/a.strm") // 重复去重
	collector.AddTarget(0, "/strm/unbound/b.strm")
	if _, err := collector.RecordSyncFile(&models.SyncFile{SyncPathId: 7, LocalFilePath: "/strm/bound/c.strm"}); err != nil {
		t.Fatalf("RecordSyncFile failed: %v", err)
	}

	if got := len(collector.LocalPathsForSyncPath(0)); got != 2 {
		t.Fatalf("unbound local paths = %d want 2", got)
	}
	if err := collector.Flush(context.Background()); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("submit calls = %d want 2 (syncPathID=0 and syncPathID=7)", len(calls))
	}
	if calls[0].syncPathID != 0 || calls[1].syncPathID != 7 {
		t.Fatalf("unexpected flush order/ids: %+v", calls)
	}
	if len(collector.Groups()) != 0 {
		t.Fatal("Flush 后收集器应已清空")
	}
}

func TestStorageDriverCapabilitySplitAndLocalDetail(t *testing.T) {
	var d115 StorageDriver = NewOpen115Driver(nil)
	var dBaidu StorageDriver = NewBaiduPanDriver(nil)
	var dOpenList StorageDriver = NewOpenListDriver(nil)
	var dLocal StorageDriver = NewLocalDriver()

	if _, ok := d115.(Flat115Scanner); !ok {
		t.Fatal("open115Driver 必须实现 Flat115Scanner")
	}
	if _, ok := d115.(IncrementalScanner); ok {
		t.Fatal("open115Driver 不应实现 IncrementalScanner")
	}
	if _, ok := dBaidu.(IncrementalScanner); !ok {
		t.Fatal("BaiduPanDriver 必须实现 IncrementalScanner")
	}
	if _, ok := dBaidu.(Flat115Scanner); ok {
		t.Fatal("BaiduPanDriver 不应实现 Flat115Scanner")
	}
	if _, ok := dOpenList.(Flat115Scanner); ok {
		t.Fatal("openListDriver 不应实现 Flat115Scanner")
	}
	if _, ok := dOpenList.(IncrementalScanner); ok {
		t.Fatal("openListDriver 不应实现 IncrementalScanner")
	}
	if _, ok := dLocal.(Flat115Scanner); ok {
		t.Fatal("localDriver 不应实现 Flat115Scanner")
	}
	if _, ok := dLocal.(IncrementalScanner); ok {
		t.Fatal("localDriver 不应实现 IncrementalScanner")
	}

	// 验证 localDriver.DetailByFileId 实际读取本地文件元数据。
	dir := t.TempDir()
	videoPath := filepath.Join(dir, "sample.mkv")
	if err := os.WriteFile(videoPath, []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	mtime := time.Unix(1700000200, 0)
	if err := os.Chtimes(videoPath, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	dLocal.SetSyncStrm(&SyncStrm{Config: SyncStrmConfig{VideoExt: []string{".mkv"}}})
	detail, err := dLocal.DetailByFileId(context.Background(), videoPath)
	if err != nil {
		t.Fatalf("localDriver.DetailByFileId failed: %v", err)
	}
	if detail.FileName != "sample.mkv" || detail.FileSize != 11 || detail.MTime != 1700000200_000 || !detail.IsVideo || detail.FileType != cloudtypes.TypeFile {
		t.Fatalf("unexpected local detail: %+v", detail)
	}
}

func TestCollisionResolverEmptyFileIDAndUncleanPathNormalization(t *testing.T) {
	resolver := NewCollisionResolver(WithCaseInsensitiveCollision(true))

	// m1: FileId 为空时按完整远端路径稳定裁决，IsOwner 比较指针而非空 FileId。
	first := &SyncFileCache{
		Path:          "/media/a",
		FileName:      "movie.mkv",
		LocalFilePath: "/strm//Show/./Movie.strm",
		MTime:         100_000,
		SourceType:    models.SourceType115,
		IsVideo:       true,
	}
	second := &SyncFileCache{
		Path:          "/media/b",
		FileName:      "movie.mp4",
		LocalFilePath: "/strm/Show/sub/../movie.strm",
		MTime:         100_000,
		SourceType:    models.SourceType115,
		IsVideo:       true,
	}
	res1 := resolver.Add(first)
	if !res1.IsOwner || res1.Owner != first {
		t.Fatalf("first add unexpected: %+v", res1)
	}
	res2 := resolver.Add(second)
	if res2.RefCount != 2 || !res2.IsOwner || res2.Owner != second {
		t.Fatalf("second add with empty FileId and unclean path should collide and win deterministically: %+v", res2)
	}
	// 重新更新较旧路径 first 时，IsOwner 必须为 false（不能因两个 FileId 均为空而误判为 true）。
	res1Again := resolver.Add(first)
	if res1Again.IsOwner || res1Again.Owner != second {
		t.Fatalf("loser with empty FileId must have IsOwner=false: %+v", res1Again)
	}

	// m2: NormalizedPathLockTable 对未清洗路径归一到同一锁键。
	table := &NormalizedPathLockTable{
		entries:         make(map[string]*refCountedPathLock),
		caseInsensitive: true,
	}
	unlock := table.Lock("/strm//Show/./Movie.strm")
	if _, acquired := table.TryLock("/strm/show/sub/../movie.strm"); acquired {
		t.Fatal("未清洗但等价的路径必须命中同一把互斥锁")
	}
	unlock()
	if table.ActiveCount() != 0 {
		t.Fatalf("解锁后应清空锁表，ActiveCount=%d", table.ActiveCount())
	}
}

func TestStrmPathResolver115BackslashRootMatchesNormalizedPaths(t *testing.T) {
	parts := []cloudtypes.PathSegment{
		{FileId: "0"},
		{FileId: "root-cid", Name: `Movies\2026`},
	}
	targetRoot := t.TempDir()
	resolver := NewStrmPathResolver(models.SourceType115, models.Raw115RootPath(parts), targetRoot, parts)

	cases := []struct {
		name   string
		remote string
		want   string
	}{
		{name: "raw_exact", remote: `Movies\2026`, want: "Movies＼2026"},
		{name: "raw_exact_leading_slash", remote: `/Movies\2026`, want: "Movies＼2026"},
		{name: "raw_child", remote: `Movies\2026/Season 1`, want: "Movies＼2026/Season 1"},
		{name: "raw_child_preserves_suffix_backslash", remote: `Movies\2026/Show\A`, want: "Movies＼2026/Show＼A"},
		{name: "normalized_exact_leading_slash", remote: "/Movies/2026", want: "Movies＼2026"},
		{name: "normalized_exact_relative", remote: "Movies/2026", want: "Movies＼2026"},
		{name: "normalized_exact_trailing_slash", remote: "/Movies/2026/", want: "Movies＼2026"},
		{name: "normalized_child", remote: "/Movies/2026/Season 1", want: "Movies＼2026/Season 1"},
		{name: "non_matching_sibling_child", remote: "/Movies/20260/a", want: helpers.Local115Path("/Movies/20260/a")},
		{name: "non_matching_sibling_exact", remote: "/Movies/20260", want: helpers.Local115Path("/Movies/20260")},
		{name: "parent_traversal_not_matched", remote: "/Movies/2026/..", want: helpers.Local115Path("/Movies/2026/..")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolver.Local115ParentForRemote(tc.remote); got != tc.want {
				t.Fatalf("Local115ParentForRemote(%q) = %q, want %q", tc.remote, got, tc.want)
			}
		})
	}

	gotLocal, mapped := resolver.ResolveLocalPath("/Movies/2026/Season 1", "ep01.mkv", true, nil, "")
	wantLocal := filepath.ToSlash(filepath.Join(targetRoot, "Movies＼2026", "Season 1", "ep01.strm"))
	if gotLocal != wantLocal || !mapped {
		t.Fatalf("ResolveLocalPath(normalized child) = (%q, %v), want (%q, true)", gotLocal, mapped, wantLocal)
	}

	multiParts := []cloudtypes.PathSegment{
		{FileId: "0"},
		{FileId: "ancestor", Name: "Top/Folder"},
		{FileId: "root-cid", Name: `Movies\2026`},
	}
	multiResolver := NewStrmPathResolver(models.SourceType115, models.Raw115RootPath(multiParts), targetRoot, multiParts)
	if got := multiResolver.Local115ParentForRemote("/Top/Folder/Movies/2026/Season 1"); got != "Top／Folder/Movies＼2026/Season 1" {
		t.Fatalf("multi-segment Local115ParentForRemote() = %q, want %q", got, "Top／Folder/Movies＼2026/Season 1")
	}
	if got := multiResolver.Local115ParentForRemote("/Top/Folder/Movies/20260/a"); got != helpers.Local115Path("/Top/Folder/Movies/20260/a") {
		t.Fatalf("multi-segment sibling Local115ParentForRemote() = %q, want %q", got, helpers.Local115Path("/Top/Folder/Movies/20260/a"))
	}
}

func TestFilterEvaluator115BackslashRootMatchesNormalizedPaths(t *testing.T) {
	parts := []cloudtypes.PathSegment{
		{FileId: "0"},
		{FileId: "root-cid", Name: `Movies\2026`},
	}
	rawRoot := models.Raw115RootPath(parts)

	splitRuleEval, err := NewFilterEvaluator(SyncStrmConfig{
		ExcludeNames: []string{"movies", "2026"},
	}, models.SourceType115, rawRoot, parts)
	if err != nil {
		t.Fatalf("NewFilterEvaluator failed: %v", err)
	}
	for _, tc := range []struct {
		remote string
		want   bool
	}{
		{remote: `Movies\2026`, want: false},
		{remote: `Movies\2026/Season 1`, want: false},
		{remote: "/Movies/2026", want: false},
		{remote: "/Movies/2026/Season 1", want: false},
		{remote: "/Movies/2026/2026", want: true},
		{remote: "/Movies/20260/a", want: true},
	} {
		if got := splitRuleEval.IsExcludedPath(tc.remote); got != tc.want {
			t.Errorf("splitRuleEval.IsExcludedPath(%q) = %v, want %v", tc.remote, got, tc.want)
		}
	}

	exactRootEval, err := NewFilterEvaluator(SyncStrmConfig{
		ExcludeNames: []string{`movies\2026`},
	}, models.SourceType115, rawRoot, parts)
	if err != nil {
		t.Fatalf("NewFilterEvaluator failed: %v", err)
	}
	for _, tc := range []struct {
		remote string
		want   bool
	}{
		{remote: `Movies\2026`, want: true},
		{remote: "/Movies/2026", want: true},
		{remote: "/Movies/2026/Season 1", want: true},
		{remote: "/Movies/20260/a", want: false},
	} {
		if got := exactRootEval.IsExcludedPath(tc.remote); got != tc.want {
			t.Errorf("exactRootEval.IsExcludedPath(%q) = %v, want %v", tc.remote, got, tc.want)
		}
	}

	childRuleEval, err := NewFilterEvaluator(SyncStrmConfig{
		ExcludeNames:       []string{"season 1"},
		ExcludeNameRegexes: []string{`^Hidden$`},
	}, models.SourceType115, rawRoot, parts)
	if err != nil {
		t.Fatalf("NewFilterEvaluator failed: %v", err)
	}
	for _, tc := range []struct {
		remote string
		want   bool
	}{
		{remote: "/Movies/2026", want: false},
		{remote: "/Movies/2026/Season 1", want: true},
		{remote: "/Movies/2026/Hidden", want: true},
		{remote: "/Movies/2026/Season 2", want: false},
	} {
		if got := childRuleEval.IsExcludedPath(tc.remote); got != tc.want {
			t.Errorf("childRuleEval.IsExcludedPath(%q) = %v, want %v", tc.remote, got, tc.want)
		}
	}

	backslashChildExactEval, err := NewFilterEvaluator(SyncStrmConfig{
		ExcludeNames: []string{`show\a`},
	}, models.SourceType115, rawRoot, parts)
	if err != nil {
		t.Fatalf("NewFilterEvaluator failed: %v", err)
	}
	for _, tc := range []struct {
		remote string
		want   bool
	}{
		{remote: `Movies\2026/Show\A`, want: true},
		{remote: `Movies\2026/Show\A/Season 1`, want: true},
		{remote: `Movies\2026/Show/A`, want: false},
	} {
		if got := backslashChildExactEval.IsExcludedPath(tc.remote); got != tc.want {
			t.Errorf("backslashChildExactEval.IsExcludedPath(%q) = %v, want %v", tc.remote, got, tc.want)
		}
	}

	backslashChildSplitEval, err := NewFilterEvaluator(SyncStrmConfig{
		ExcludeNames: []string{"show", "a"},
	}, models.SourceType115, rawRoot, parts)
	if err != nil {
		t.Fatalf("NewFilterEvaluator failed: %v", err)
	}
	for _, tc := range []struct {
		remote string
		want   bool
	}{
		{remote: `Movies\2026/Show\A`, want: false},
		{remote: `Movies\2026/Show\A/Season 1`, want: false},
		{remote: `Movies\2026/Show/B`, want: true},
		{remote: `Movies\2026/Other/A`, want: true},
	} {
		if got := backslashChildSplitEval.IsExcludedPath(tc.remote); got != tc.want {
			t.Errorf("backslashChildSplitEval.IsExcludedPath(%q) = %v, want %v", tc.remote, got, tc.want)
		}
	}
}

func TestCompareExistingOpenListSubpathIdempotencyAndExtensionSwap(t *testing.T) {
	targetRoot := t.TempDir()
	account := &models.Account{
		SourceType: models.SourceTypeOpenList,
		BaseUrl:    "https://openlist.local/alist/",
	}
	cfg := SyncStrmConfig{
		VideoExt: []string{".mkv", ".mp4"},
		MetaExt:  []string{".nfo"},
	}

	mkvFile := &SyncFileCache{
		SourceType:   models.SourceTypeOpenList,
		ParentId:     "/media/Movies",
		Path:         "/media/Movies",
		FileName:     "hero.mkv",
		FileSize:     4096,
		OpenlistSign: "secret-sign-old-111",
		MTime:        1700000100_000,
		IsVideo:      true,
	}
	builder := NewStrmContentBuilder(models.SourceTypeOpenList, "", 3, account)
	strmPath := NewStrmPathResolver(models.SourceTypeOpenList, "/media", targetRoot, nil).ResolveFileLocalPath(mkvFile)

	// 1. 不存在时返回固定缺失原因。
	if unchanged, reason := builder.CompareExisting(strmPath, mkvFile); unchanged || reason != "目标 STRM 文件不存在" {
		t.Fatalf("missing OpenList STRM CompareExisting = (%v, %q), want (false, 目标 STRM 文件不存在)", unchanged, reason)
	}

	// 2. 通过 GenerateDirect 首次写入反代子路径 OpenList STRM，第二次执行必须幂等（Changed=false，不抖动重写）。
	svc := NewStrmGenerationService()
	first, err := svc.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SourceType:     models.SourceTypeOpenList,
		Account:        account,
		RemoteRootPath: "/media",
		LocalRootPath:  targetRoot,
		Config:         &cfg,
		File:           mkvFile,
	})
	if err != nil || !first.Changed {
		t.Fatalf("first OpenList subpath GenerateDirect failed: res=%+v err=%v", first, err)
	}
	wantMKV := "https://openlist.local/alist/d/media/Movies/hero.mkv?sign=secret-sign-old-111"
	if first.StrmContent != wantMKV {
		t.Fatalf("first OpenList STRM content = %q, want %q", first.StrmContent, wantMKV)
	}
	if unchanged, reason := builder.CompareExisting(first.LocalStrmPath, mkvFile); !unchanged || reason != "" {
		t.Fatalf("OpenList subpath CompareExisting second pass should be unchanged: got (%v, %q)", unchanged, reason)
	}
	second, err := svc.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SourceType:     models.SourceTypeOpenList,
		Account:        account,
		RemoteRootPath: "/media",
		LocalRootPath:  targetRoot,
		Config:         &cfg,
		File:           mkvFile,
	})
	if err != nil || second.Changed {
		t.Fatalf("second OpenList subpath GenerateDirect must be idempotent (Changed=false): res=%+v err=%v", second, err)
	}

	// 3. 批量同步 ProcessStrmFile 路径对反代子路径同样保持幂等，不重复累加 NewStrm。
	syncer := &SyncStrm{
		Account:    account,
		SourcePath: "/media",
		TargetPath: targetRoot,
		Config:     cfg,
		Sync:       &models.Sync{},
	}
	syncerDriver := NewOpenListDriver(nil)
	syncerDriver.SetSyncStrm(syncer)
	syncer.SyncDriver = syncerDriver
	if err := syncer.ProcessStrmFile(mkvFile); err != nil {
		t.Fatalf("ProcessStrmFile idempotent pass failed: %v", err)
	}
	if syncer.NewStrm != 0 {
		t.Fatalf("OpenList subpath idempotent ProcessStrmFile should not rewrite: NewStrm=%d", syncer.NewStrm)
	}

	// 4. 仅 sign 变更时：CompareExisting 必须返回 false 且 reason 绝不泄露原始 sign= 参数。
	rotatedSignFile := *mkvFile
	rotatedSignFile.OpenlistSign = "secret-sign-rotated-222"
	unchanged, reason := builder.CompareExisting(first.LocalStrmPath, &rotatedSignFile)
	if unchanged || reason == "" {
		t.Fatalf("OpenList sign change must trigger rewrite: got (%v, %q)", unchanged, reason)
	}
	for _, secret := range []string{"sign=", "secret-sign-old-111", "secret-sign-rotated-222"} {
		if strings.Contains(reason, secret) {
			t.Fatalf("CompareExisting reason must redact sign secrets (%q): reason=%q", secret, reason)
		}
	}

	// 5. 同名扩展名替换 .mkv -> .mp4（即使 sign 相同）：CompareExisting 必须检测差异且不泄露 sign，重写后内容更新为 .mp4。
	mp4File := &SyncFileCache{
		SourceType:   models.SourceTypeOpenList,
		ParentId:     "/media/Movies",
		Path:         "/media/Movies",
		FileName:     "hero.mp4",
		FileSize:     8192,
		OpenlistSign: "secret-sign-old-111",
		MTime:        1700000200_000,
		IsVideo:      true,
	}
	unchanged, reason = builder.CompareExisting(first.LocalStrmPath, mp4File)
	if unchanged || reason == "" {
		t.Fatalf("OpenList .mkv -> .mp4 swap must trigger rewrite: got (%v, %q)", unchanged, reason)
	}
	for _, secret := range []string{"sign=", "secret-sign-old-111"} {
		if strings.Contains(reason, secret) {
			t.Fatalf("CompareExisting path mismatch reason must not leak sign (%q): reason=%q", secret, reason)
		}
	}
	swapped, err := svc.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SourceType:     models.SourceTypeOpenList,
		Account:        account,
		RemoteRootPath: "/media",
		LocalRootPath:  targetRoot,
		Config:         &cfg,
		File:           mp4File,
	})
	if err != nil || !swapped.Changed {
		t.Fatalf("OpenList .mkv -> .mp4 GenerateDirect should update STRM: res=%+v err=%v", swapped, err)
	}
	rawAfterSwap, err := os.ReadFile(swapped.LocalStrmPath)
	if err != nil {
		t.Fatalf("read swapped OpenList STRM failed: %v", err)
	}
	wantMP4 := "https://openlist.local/alist/d/media/Movies/hero.mp4?sign=secret-sign-old-111"
	if got := strings.TrimSpace(string(rawAfterSwap)); got != wantMP4 {
		t.Fatalf("swapped OpenList STRM content = %q, want %q", got, wantMP4)
	}
	if unchanged, reason := builder.CompareExisting(swapped.LocalStrmPath, mp4File); !unchanged || reason != "" {
		t.Fatalf("OpenList STRM after .mp4 rewrite should be unchanged: got (%v, %q)", unchanged, reason)
	}

	// 6. 缺少直连地址时 Build 失败，CompareExisting 返回 false 且给出安全原因。
	emptyBuilder := NewStrmContentBuilder(models.SourceTypeOpenList, "", 3, nil)
	if unchanged, reason := emptyBuilder.CompareExisting(swapped.LocalStrmPath, mp4File); unchanged || reason == "" {
		t.Fatalf("OpenList CompareExisting with empty baseURL should return false with reason: got (%v, %q)", unchanged, reason)
	}
}

func TestCompareExistingLocalIdempotencyAndExtensionSwap(t *testing.T) {
	sourceRoot := t.TempDir()
	targetRoot := t.TempDir()
	moviesDir := filepath.Join(sourceRoot, "Movies")
	account := &models.Account{SourceType: models.SourceTypeLocal}
	cfg := SyncStrmConfig{
		VideoExt: []string{".mkv", ".mp4"},
		MetaExt:  []string{".nfo"},
	}

	mkvFile := &SyncFileCache{
		SourceType: models.SourceTypeLocal,
		ParentId:   moviesDir,
		Path:       moviesDir,
		FileName:   "movie.mkv",
		FileSize:   4096,
		MTime:      1700000100_000,
		IsVideo:    true,
	}
	builder := NewStrmContentBuilder(models.SourceTypeLocal, "", 3, nil)
	svc := NewStrmGenerationService()

	// 1. 首次写入本地 .mkv STRM。
	first, err := svc.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SourceType:     models.SourceTypeLocal,
		Account:        account,
		RemoteRootPath: sourceRoot,
		LocalRootPath:  targetRoot,
		Config:         &cfg,
		File:           mkvFile,
	})
	if err != nil || !first.Changed {
		t.Fatalf("first local GenerateDirect failed: res=%+v err=%v", first, err)
	}
	wantMKV, err := builder.Build(mkvFile)
	if err != nil {
		t.Fatal(err)
	}
	if first.StrmContent != wantMKV {
		t.Fatalf("first local STRM content = %q, want %q", first.StrmContent, wantMKV)
	}

	// 2. 二次相同 .mkv 必须幂等（CompareExisting=true 且 GenerateDirect Changed=false）。
	if unchanged, reason := builder.CompareExisting(first.LocalStrmPath, mkvFile); !unchanged || reason != "" {
		t.Fatalf("local CompareExisting same file should be unchanged: got (%v, %q)", unchanged, reason)
	}
	second, err := svc.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SourceType:     models.SourceTypeLocal,
		Account:        account,
		RemoteRootPath: sourceRoot,
		LocalRootPath:  targetRoot,
		Config:         &cfg,
		File:           mkvFile,
	})
	if err != nil || second.Changed {
		t.Fatalf("second local GenerateDirect should be idempotent: res=%+v err=%v", second, err)
	}

	// 3. 替换为同名 .mp4：CompareExisting 必须返回 false，GenerateDirect 重写 movie.strm 指向 movie.mp4。
	mp4File := &SyncFileCache{
		SourceType: models.SourceTypeLocal,
		ParentId:   moviesDir,
		Path:       moviesDir,
		FileName:   "movie.mp4",
		FileSize:   8192,
		MTime:      1700000200_000,
		IsVideo:    true,
	}
	if unchanged, reason := builder.CompareExisting(first.LocalStrmPath, mp4File); unchanged || reason == "" {
		t.Fatalf("local .mkv -> .mp4 swap must not be skipped: got (%v, %q)", unchanged, reason)
	}
	swapped, err := svc.GenerateDirect(context.Background(), DirectStrmGenerationRequest{
		SourceType:     models.SourceTypeLocal,
		Account:        account,
		RemoteRootPath: sourceRoot,
		LocalRootPath:  targetRoot,
		Config:         &cfg,
		File:           mp4File,
	})
	if err != nil || !swapped.Changed {
		t.Fatalf("local .mkv -> .mp4 GenerateDirect must rewrite STRM: res=%+v err=%v", swapped, err)
	}
	wantMP4, err := builder.Build(mp4File)
	if err != nil {
		t.Fatal(err)
	}
	rawAfterSwap, err := os.ReadFile(swapped.LocalStrmPath)
	if err != nil {
		t.Fatalf("read swapped local STRM failed: %v", err)
	}
	if got := strings.TrimSpace(string(rawAfterSwap)); got != wantMP4 {
		t.Fatalf("swapped local STRM content = %q, want %q", got, wantMP4)
	}
	if unchanged, reason := builder.CompareExisting(swapped.LocalStrmPath, mp4File); !unchanged || reason != "" {
		t.Fatalf("local STRM after .mp4 rewrite should be unchanged: got (%v, %q)", unchanged, reason)
	}
}
