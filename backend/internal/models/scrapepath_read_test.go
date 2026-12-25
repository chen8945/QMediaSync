package models

import (
	"context"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
)

func TestScrapePathReadsKeepOtherPathsAfterDecodeFailure(t *testing.T) {
	for _, field := range []string{"video_exts_json", "delete_keywords_json"} {
		t.Run(field, func(t *testing.T) {
			conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			oldDB, oldLogger := db.Db, helpers.AppLogger
			db.Db, helpers.AppLogger = conn, nil
			t.Cleanup(func() { db.Db, helpers.AppLogger = oldDB, oldLogger })
			if err := conn.AutoMigrate(&ScrapePath{}); err != nil {
				t.Fatal(err)
			}
			paths := []*ScrapePath{
				{BaseModel: BaseModel{ID: 1}, VideoExt: `[".mkv"]`, DeletedKeyword: `["sample"]`},
				{BaseModel: BaseModel{ID: 2}, VideoExt: `[".mp4"]`, DeletedKeyword: `["preview"]`},
			}
			if err := conn.Create(paths).Error; err != nil {
				t.Fatal(err)
			}
			if err := conn.Model(&ScrapePath{}).Where("id = ?", 2).UpdateColumn(field, "{invalid").Error; err != nil {
				t.Fatal(err)
			}
			strict, err := ReadScrapePaths(context.Background(), "")
			if err == nil {
				t.Fatal("存储解码失败必须返回错误")
			}
			for _, got := range [][]*ScrapePath{strict, GetScrapePathes("")} {
				if len(got) != 2 || got[0].ID != 1 || got[1].ID != 2 {
					t.Fatalf("一个异常目录不应丢弃其他目录：%+v", got)
				}
				if !slices.Equal(got[0].VideoExtList, []string{".mkv"}) || !slices.Equal(got[0].DeleteKeyword, []string{"sample"}) {
					t.Fatalf("有效目录仍须完成解码：%+v", got[0])
				}
			}
		})
	}
}

func TestScrapePathMinVideoSizeBytesColumnAndThreshold(t *testing.T) {
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	oldDB, oldLogger := db.Db, helpers.AppLogger
	db.Db, helpers.AppLogger = conn, nil
	t.Cleanup(func() { db.Db, helpers.AppLogger = oldDB, oldLogger })

	if err := conn.AutoMigrate(&ScrapePath{}); err != nil {
		t.Fatal(err)
	}
	if !conn.Migrator().HasColumn(&ScrapePath{}, "min_video_size_bytes") {
		t.Fatal("scrape_paths 缺少 min_video_size_bytes 列")
	}
	if conn.Migrator().HasColumn(&ScrapePath{}, "min_video_size_mb") {
		t.Fatal("scrape_paths 不应再包含旧列名 min_video_size_mb")
	}

	const thresholdBytes = int64(250) * 1024 * 1024
	sp := &ScrapePath{
		SourceType:        SourceTypeLocal,
		MediaType:         MediaTypeMovie,
		SourcePath:        "/media/src",
		DestPath:          "/media/dst",
		ScrapeType:        ScrapeTypeOnly,
		RenameType:        RenameTypeMove,
		VideoExtList:      []string{".mkv"},
		MinVideoSizeBytes: 100 * 1024 * 1024,
	}
	if err := sp.SaveWithDB(conn); err != nil {
		t.Fatal(err)
	}
	sp.MinVideoSizeBytes = thresholdBytes
	if err := sp.SaveWithDB(conn); err != nil {
		t.Fatal(err)
	}

	var rawBytes int64
	if err := conn.Raw("SELECT min_video_size_bytes FROM scrape_paths WHERE id = ?", sp.ID).Scan(&rawBytes).Error; err != nil {
		t.Fatal(err)
	}
	if rawBytes != thresholdBytes {
		t.Fatalf("min_video_size_bytes = %d, want %d", rawBytes, thresholdBytes)
	}
	var reloaded ScrapePath
	if err := conn.First(&reloaded, sp.ID).Error; err != nil {
		t.Fatal(err)
	}
	reloaded.VideoExtList = []string{".mkv"}
	if reloaded.MinVideoSizeBytes != thresholdBytes {
		t.Fatalf("reloaded MinVideoSizeBytes = %d, want %d", reloaded.MinVideoSizeBytes, thresholdBytes)
	}
	if reloaded.CheckFileIsAllowed("movie.mkv", thresholdBytes-1) {
		t.Fatal("小于 250 MiB 的视频文件应被拦截")
	}
	if !reloaded.CheckFileIsAllowed("movie.mkv", thresholdBytes) {
		t.Fatal("达到 250 MiB 的视频文件应允许通过")
	}
}

func TestReadScrapePathsOrdersByIDAsc(t *testing.T) {
	conn := setupScrapePathModelTestDB(t, &ScrapePath{})
	for _, sp := range []*ScrapePath{
		{BaseModel: BaseModel{ID: 30}, SourcePath: "/30"},
		{BaseModel: BaseModel{ID: 10}, SourcePath: "/10"},
		{BaseModel: BaseModel{ID: 20}, SourcePath: "/20"},
	} {
		if err := conn.Create(sp).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Model(&ScrapePath{}).Where("id = ?", 10).Update("source_path", "/10-updated").Error; err != nil {
		t.Fatal(err)
	}

	var sawOrderAsc bool
	const cb = "test:scrape_path_order_asc"
	if err := conn.Callback().Query().After("gorm:query").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "scrape_paths" && strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "order by id asc") {
			sawOrderAsc = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Callback().Query().Remove(cb) })

	got, err := ReadScrapePaths(context.Background(), "")
	if err != nil {
		t.Fatalf("ReadScrapePaths error = %v", err)
	}
	if len(got) != 3 || got[0].ID != 10 || got[1].ID != 20 || got[2].ID != 30 {
		t.Fatalf("刮削目录列表未按 id ASC 返回：%+v", got)
	}
	if !sawOrderAsc {
		t.Fatal("ReadScrapePaths 未生成 ORDER BY id ASC 子句")
	}
}
