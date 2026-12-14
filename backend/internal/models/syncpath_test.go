package models

import (
	"slices"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
)

func TestSyncPathSaveScrapePathsDeduplicatesSkipsZeroAndPropagatesErrors(t *testing.T) {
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

	if err := conn.AutoMigrate(&SyncPath{}, &SyncPathScrapePath{}); err != nil {
		t.Fatal(err)
	}
	sp := &SyncPath{BaseModel: BaseModel{ID: 1}, BaseCid: "cid-1", SourceType: SourceTypeLocal, RemotePath: "/media"}
	if err := conn.Create(sp).Error; err != nil {
		t.Fatal(err)
	}

	if err := sp.SaveScrapePaths([]uint{0, 5, 2, 5, 0, 3, 2}); err != nil {
		t.Fatalf("SaveScrapePaths with duplicates and zero IDs failed: %v", err)
	}
	var links []SyncPathScrapePath
	if err := conn.Where("sync_path_id = ?", sp.ID).Order("id ASC").Find(&links).Error; err != nil {
		t.Fatal(err)
	}
	gotIDs := make([]uint, 0, len(links))
	for _, link := range links {
		gotIDs = append(gotIDs, link.ScrapePathId)
	}
	if !slices.Equal(gotIDs, []uint{5, 2, 3}) {
		t.Fatalf("unexpected scrape path IDs: got %v, want [5 2 3]", gotIDs)
	}

	if err := sp.SaveScrapePaths([]uint{0, 0}); err != nil {
		t.Fatalf("SaveScrapePaths with only zero IDs failed: %v", err)
	}
	var count int64
	if err := conn.Model(&SyncPathScrapePath{}).Where("sync_path_id = ?", sp.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("expected 0 links after zero-only save, got count=%d err=%v", count, err)
	}

	if err := sp.SaveScrapePaths([]uint{7}); err != nil {
		t.Fatalf("SaveScrapePaths re-insert failed: %v", err)
	}
	if err := sp.SaveScrapePaths(nil); err != nil {
		t.Fatalf("SaveScrapePaths clear failed: %v", err)
	}
	if err := conn.Model(&SyncPathScrapePath{}).Where("sync_path_id = ?", sp.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("expected 0 links after clear, got count=%d err=%v", count, err)
	}

	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if err := sp.SaveScrapePaths(nil); err == nil {
		t.Fatal("expected SaveScrapePaths on closed DB with empty slice to return error")
	}
}

func TestSyncPathSaveScrapePathsChunksLargeBatches(t *testing.T) {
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

	if err := conn.AutoMigrate(&SyncPath{}, &SyncPathScrapePath{}); err != nil {
		t.Fatal(err)
	}
	sp := &SyncPath{BaseModel: BaseModel{ID: 1}, BaseCid: "cid-batch", SourceType: SourceTypeLocal, RemotePath: "/media"}
	if err := conn.Create(sp).Error; err != nil {
		t.Fatal(err)
	}

	// 9,000 条记录（4 列/行 = 36,000 参数）超过 SQLite 32,766 单语句上限，必须分批写入成功。
	const total = 9000
	ids := make([]uint, total)
	for i := range total {
		ids[i] = uint(i + 1)
	}
	if err := sp.SaveScrapePaths(ids); err != nil {
		t.Fatalf("SaveScrapePaths(%d IDs) failed: %v", total, err)
	}
	var count int64
	if err := conn.Model(&SyncPathScrapePath{}).Where("sync_path_id = ?", sp.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != total {
		t.Fatalf("persisted link count = %d, want %d", count, total)
	}
}
