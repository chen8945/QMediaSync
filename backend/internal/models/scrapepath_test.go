package models

import (
	"context"
	"io"
	"log"
	"strings"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
)

func TestScrapePathSaveStrmPathDeduplicatesIDs(t *testing.T) {
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	oldDB := db.Db
	db.Db = conn
	t.Cleanup(func() { db.Db = oldDB })

	if err := conn.AutoMigrate(&ScrapePath{}, &ScrapeStrmPath{}); err != nil {
		t.Fatal(err)
	}
	sp := &ScrapePath{BaseModel: BaseModel{ID: 1}, SourceType: SourceTypeLocal, SourcePath: "/media"}
	if err := conn.Create(sp).Error; err != nil {
		t.Fatal(err)
	}

	if err := sp.SaveStrmPath([]uint{2, 2, 3}); err != nil {
		t.Fatalf("SaveStrmPath with duplicates failed: %v", err)
	}
	var links []ScrapeStrmPath
	if err := conn.Where("scrape_path_id = ?", sp.ID).Order("sync_path_id ASC").Find(&links).Error; err != nil {
		t.Fatal(err)
	}
	if len(links) != 2 || links[0].StrmPathID != 2 || links[1].StrmPathID != 3 {
		t.Fatalf("unexpected links: %+v", links)
	}

	if err := sp.SaveStrmPath(nil); err != nil {
		t.Fatalf("SaveStrmPath clear failed: %v", err)
	}
	var count int64
	if err := conn.Model(&ScrapeStrmPath{}).Where("scrape_path_id = ?", sp.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("expected 0 links after clear, got count=%d err=%v", count, err)
	}
}

func setupScrapePathModelTestDB(t *testing.T, modelsToMigrate ...any) *gorm.DB {
	t.Helper()
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	oldDB, oldLogger := db.Db, helpers.AppLogger
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = oldDB
		helpers.AppLogger = oldLogger
	})
	if err := conn.AutoMigrate(modelsToMigrate...); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestDeleteCategoryScopesScrapePathCategoryByMediaType(t *testing.T) {
	conn := setupScrapePathModelTestDB(t, &ScrapePath{}, &MovieCategory{}, &TvShowCategory{}, &ScrapePathCategory{})

	moviePath := &ScrapePath{BaseModel: BaseModel{ID: 10}, MediaType: MediaTypeMovie, SourceType: SourceTypeLocal, SourcePath: "/movies"}
	tvPath := &ScrapePath{BaseModel: BaseModel{ID: 20}, MediaType: MediaTypeTvShow, SourceType: SourceTypeLocal, SourcePath: "/tv"}
	otherPath := &ScrapePath{BaseModel: BaseModel{ID: 30}, MediaType: MediaTypeOther, SourceType: SourceTypeLocal, SourcePath: "/other"}
	if err := conn.Create([]*ScrapePath{moviePath, tvPath, otherPath}).Error; err != nil {
		t.Fatal(err)
	}

	movieCat := &MovieCategory{BaseModel: BaseModel{ID: 1}, Name: "华语电影"}
	tvCat := &TvShowCategory{BaseModel: BaseModel{ID: 1}, Name: "国产剧"}
	if err := conn.Create(movieCat).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(tvCat).Error; err != nil {
		t.Fatal(err)
	}

	movieLink := &ScrapePathCategory{ScrapePathId: moviePath.ID, CategoryId: 1, FileId: "movie-cat-dir"}
	tvLink := &ScrapePathCategory{ScrapePathId: tvPath.ID, CategoryId: 1, FileId: "tv-cat-dir"}
	otherLink := &ScrapePathCategory{ScrapePathId: otherPath.ID, CategoryId: 1, FileId: "other-cat-dir"}
	if err := conn.Create([]*ScrapePathCategory{movieLink, tvLink, otherLink}).Error; err != nil {
		t.Fatal(err)
	}

	if err := DeleteMovieCategory(1); err != nil {
		t.Fatalf("DeleteMovieCategory(1) error = %v", err)
	}
	var remaining []ScrapePathCategory
	if err := conn.Order("scrape_path_id ASC").Find(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 2 || remaining[0].ScrapePathId != tvPath.ID || remaining[1].ScrapePathId != otherPath.ID {
		t.Fatalf("DeleteMovieCategory(1) wiped non-movie ScrapePathCategory rows: %+v", remaining)
	}

	// 重新插入一个电影关联后再删除同 ID 剧集分类，验证反向隔离。
	movieLink2 := &ScrapePathCategory{ScrapePathId: moviePath.ID, CategoryId: 1, FileId: "movie-cat-dir-2"}
	if err := conn.Create(movieLink2).Error; err != nil {
		t.Fatal(err)
	}
	if err := DeleteTvshowCategory(1); err != nil {
		t.Fatalf("DeleteTvshowCategory(1) error = %v", err)
	}
	remaining = nil
	if err := conn.Order("scrape_path_id ASC").Find(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 2 || remaining[0].ScrapePathId != moviePath.ID || remaining[1].ScrapePathId != otherPath.ID {
		t.Fatalf("DeleteTvshowCategory(1) wiped non-tv ScrapePathCategory rows: %+v", remaining)
	}
}

func TestScrapePathGetSyncPathByPathContextNormalizationAndLongestPrefix(t *testing.T) {
	conn := setupScrapePathModelTestDB(t, &ScrapePath{}, &SyncPath{}, &ScrapeStrmPath{})

	sp := &ScrapePath{BaseModel: BaseModel{ID: 1}, MediaType: MediaTypeTvShow, SourceType: SourceTypeLocal, SourcePath: "/media"}
	if err := conn.Create(sp).Error; err != nil {
		t.Fatal(err)
	}

	// 故意按由浅到深顺序绑定，验证选择最长前缀而非首个命中，并验证同长度按 scrape_strm_paths.id 决胜。
	syncRoot := &SyncPath{BaseModel: BaseModel{ID: 101}, SourceType: SourceTypeOpenList, BaseCid: "cid-root", RemotePath: "."}
	syncMedia := &SyncPath{BaseModel: BaseModel{ID: 102}, SourceType: SourceTypeOpenList, BaseCid: "cid-media", RemotePath: "media/"}
	syncTV := &SyncPath{BaseModel: BaseModel{ID: 103}, SourceType: SourceTypeOpenList, BaseCid: "cid-tv", RemotePath: "media/tv"}
	syncTVDup := &SyncPath{BaseModel: BaseModel{ID: 104}, SourceType: SourceTypeOpenList, BaseCid: "cid-tv-dup", RemotePath: "/media/tv/"}
	syncTVAnime := &SyncPath{BaseModel: BaseModel{ID: 105}, SourceType: SourceTypeOpenList, BaseCid: "cid-tv-anime", RemotePath: "/media/tv/anime"}
	syncWin := &SyncPath{BaseModel: BaseModel{ID: 106}, SourceType: SourceTypeLocal, BaseCid: "cid-win", RemotePath: `D:\Media\Movies`}
	for _, s := range []*SyncPath{syncRoot, syncMedia, syncTV, syncTVDup, syncTVAnime, syncWin} {
		if err := conn.Create(s).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []uint{syncRoot.ID, syncMedia.ID, syncTV.ID, syncTVDup.ID, syncTVAnime.ID, syncWin.ID} {
		if err := conn.Create(&ScrapeStrmPath{ScrapePathID: sp.ID, StrmPathID: id}).Error; err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name   string
		path   string
		wantID uint
	}{
		{name: "sibling_tv2_does_not_match_tv", path: "/media/tv2/Show/S01E01.mkv", wantID: syncMedia.ID},
		{name: "exact_tv_dir_ties_by_link_id", path: "/media/tv", wantID: syncTV.ID},
		{name: "child_of_tv_ties_by_link_id", path: "media/tv/Show/S01E01.mkv", wantID: syncTV.ID},
		{name: "nested_longest_prefix_wins", path: "/media/tv/anime/Ep01.mkv", wantID: syncTVAnime.ID},
		{name: "root_fallback_matches_other_top_level", path: "/other/film.mkv", wantID: syncRoot.ID},
		{name: "windows_backslash_local_path_matches", path: `D:\Media\Movies\Inception\Inception.mkv`, wantID: syncWin.ID},
		{name: "windows_slash_local_path_matches", path: "D:/Media/Movies/Inception/Inception.mkv", wantID: syncWin.ID},
		{name: "windows_sibling_path_does_not_match", path: `D:\Media\Movies2\Other\Other.mkv`, wantID: syncRoot.ID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sp.GetSyncPathByPathContext(t.Context(), tc.path)
			if err != nil {
				t.Fatalf("GetSyncPathByPathContext(%q) error = %v", tc.path, err)
			}
			if got == nil || got.ID != tc.wantID {
				var gotID uint
				if got != nil {
					gotID = got.ID
				}
				t.Fatalf("GetSyncPathByPathContext(%q) = %d, want %d", tc.path, gotID, tc.wantID)
			}
		})
	}

	// 当不绑定根 "/" 时，兄弟路径 /media/tv2 不应误匹配 /media/tv，应返回 nil。
	spNoRoot := &ScrapePath{BaseModel: BaseModel{ID: 2}, MediaType: MediaTypeTvShow, SourceType: SourceTypeOpenList, SourcePath: "/media/tv"}
	if err := conn.Create(spNoRoot).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&ScrapeStrmPath{ScrapePathID: spNoRoot.ID, StrmPathID: syncTV.ID}).Error; err != nil {
		t.Fatal(err)
	}
	got, err := spNoRoot.GetSyncPathByPathContext(t.Context(), "/media/tv2/Show/S01E01.mkv")
	if err != nil {
		t.Fatalf("GetSyncPathByPathContext(sibling without root) error = %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil for sibling /media/tv2 when only /media/tv is linked, got %+v", got)
	}
}

func TestScrapePathSaveStrmPathChunksLargeBatches(t *testing.T) {
	conn := setupScrapePathModelTestDB(t, &ScrapePath{}, &ScrapeStrmPath{})

	sp := &ScrapePath{BaseModel: BaseModel{ID: 1}, SourceType: SourceTypeLocal, SourcePath: "/media"}
	if err := conn.Create(sp).Error; err != nil {
		t.Fatal(err)
	}

	// 9,000 条记录（4 列/行 = 36,000 参数）超过 SQLite 32,766 单语句上限，必须分批写入成功。
	const total = 9000
	ids := make([]uint, total)
	for i := range total {
		ids[i] = uint(i + 1)
	}
	if err := sp.SaveStrmPath(ids); err != nil {
		t.Fatalf("SaveStrmPath(%d IDs) failed: %v", total, err)
	}
	var count int64
	if err := conn.Model(&ScrapeStrmPath{}).Where("scrape_path_id = ?", sp.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != total {
		t.Fatalf("persisted link count = %d, want %d", count, total)
	}
}

func TestReadCategoriesOrderByIDAsc(t *testing.T) {
	conn := setupScrapePathModelTestDB(t, &MovieCategory{}, &TvShowCategory{})
	for _, cat := range []*MovieCategory{
		{BaseModel: BaseModel{ID: 30}, Name: "movie-30"},
		{BaseModel: BaseModel{ID: 10}, Name: "movie-10"},
		{BaseModel: BaseModel{ID: 20}, Name: "movie-20"},
	} {
		if err := conn.Create(cat).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Model(&MovieCategory{}).Where("id = ?", 10).Update("name", "movie-10-updated").Error; err != nil {
		t.Fatal(err)
	}
	for _, cat := range []*TvShowCategory{
		{BaseModel: BaseModel{ID: 30}, Name: "tv-30"},
		{BaseModel: BaseModel{ID: 10}, Name: "tv-10"},
		{BaseModel: BaseModel{ID: 20}, Name: "tv-20"},
	} {
		if err := conn.Create(cat).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Model(&TvShowCategory{}).Where("id = ?", 10).Update("name", "tv-10-updated").Error; err != nil {
		t.Fatal(err)
	}

	var movieOrderAsc, tvOrderAsc bool
	const cb = "test:category_order_asc"
	if err := conn.Callback().Query().After("gorm:query").Register(cb, func(tx *gorm.DB) {
		sql := strings.ToLower(tx.Statement.SQL.String())
		if !strings.Contains(sql, "order by id asc") {
			return
		}
		switch tx.Statement.Table {
		case "movie_categories":
			movieOrderAsc = true
		case "tv_show_categories":
			tvOrderAsc = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Callback().Query().Remove(cb) })

	movies, err := ReadMovieCategories(context.Background())
	if err != nil {
		t.Fatalf("ReadMovieCategories error = %v", err)
	}
	if len(movies) != 3 || movies[0].ID != 10 || movies[1].ID != 20 || movies[2].ID != 30 {
		t.Fatalf("电影分类列表未按 id ASC 返回：%+v", movies)
	}
	if !movieOrderAsc {
		t.Fatal("ReadMovieCategories 未生成 ORDER BY id ASC 子句")
	}

	tvs, err := ReadTVShowCategories(context.Background())
	if err != nil {
		t.Fatalf("ReadTVShowCategories error = %v", err)
	}
	if len(tvs) != 3 || tvs[0].ID != 10 || tvs[1].ID != 20 || tvs[2].ID != 30 {
		t.Fatalf("剧集分类列表未按 id ASC 返回：%+v", tvs)
	}
	if !tvOrderAsc {
		t.Fatal("ReadTVShowCategories 未生成 ORDER BY id ASC 子句")
	}
}
