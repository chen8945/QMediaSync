package models

import (
	"context"
	"slices"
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
				if len(got) != 2 || got[0].ID != 2 || got[1].ID != 1 {
					t.Fatalf("一个异常目录不应丢弃其他目录：%+v", got)
				}
				if !slices.Equal(got[1].VideoExtList, []string{".mkv"}) || !slices.Equal(got[1].DeleteKeyword, []string{"sample"}) {
					t.Fatalf("有效目录仍须完成解码：%+v", got[1])
				}
			}
		})
	}
}

func TestScrapePathMinVideoSizeMBColumnAndThreshold(t *testing.T) {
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
	if !conn.Migrator().HasColumn(&ScrapePath{}, "min_video_size_mb") {
		t.Fatal("scrape_paths 缺少 min_video_size_mb 列")
	}
	if conn.Migrator().HasColumn(&ScrapePath{}, "min_video_size_bytes") {
		t.Fatal("scrape_paths 不应再包含旧列名 min_video_size_bytes")
	}

	sp := &ScrapePath{
		SourceType:       SourceTypeLocal,
		MediaType:        MediaTypeMovie,
		SourcePath:       "/media/src",
		DestPath:         "/media/dst",
		ScrapeType:       ScrapeTypeOnly,
		RenameType:       RenameTypeMove,
		VideoExtList:     []string{".mkv"},
		MinVideoFileSize: 100,
	}
	if err := sp.SaveWithDB(conn); err != nil {
		t.Fatal(err)
	}
	sp.MinVideoFileSize = 250
	if err := sp.SaveWithDB(conn); err != nil {
		t.Fatal(err)
	}

	var rawMB int64
	if err := conn.Raw("SELECT min_video_size_mb FROM scrape_paths WHERE id = ?", sp.ID).Scan(&rawMB).Error; err != nil {
		t.Fatal(err)
	}
	if rawMB != 250 {
		t.Fatalf("min_video_size_mb = %d, want 250", rawMB)
	}
	var reloaded ScrapePath
	if err := conn.First(&reloaded, sp.ID).Error; err != nil {
		t.Fatal(err)
	}
	reloaded.VideoExtList = []string{".mkv"}
	if reloaded.MinVideoFileSize != 250 {
		t.Fatalf("reloaded MinVideoFileSize = %d, want 250", reloaded.MinVideoFileSize)
	}
	if reloaded.CheckFileIsAllowed("movie.mkv", 250*1024*1024-1) {
		t.Fatal("小于 250 MiB 的视频文件应被拦截")
	}
	if !reloaded.CheckFileIsAllowed("movie.mkv", 250*1024*1024) {
		t.Fatal("达到 250 MiB 的视频文件应允许通过")
	}
}
