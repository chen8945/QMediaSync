package models

import (
	"context"
	"io"
	"log"
	"reflect"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
)

func setupEmbyMediaTestDB(t *testing.T) {
	t.Helper()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb
	if err := db.Db.AutoMigrate(&EmbyMediaItem{}, &EmbyMediaSyncFile{}); err != nil {
		t.Fatalf("迁移 Emby 媒体表失败: %v", err)
	}
}

func TestCleanupStaleEmbyMediaItemsByLibrarySyncRun只清理当前库旧批次(t *testing.T) {
	setupEmbyMediaTestDB(t)

	items := []EmbyMediaItem{
		{ItemId: "101", ItemIdInt: 101, LibraryId: "lib-a", LastSeenSyncRun: "run-old", LastSeenAt: 10},
		{ItemId: "102", ItemIdInt: 102, LibraryId: "lib-a", LastSeenSyncRun: "run-new", LastSeenAt: 20},
		{ItemId: "201", ItemIdInt: 201, LibraryId: "lib-b", LastSeenSyncRun: "run-old", LastSeenAt: 10},
	}
	for i := range items {
		if err := db.Db.Create(&items[i]).Error; err != nil {
			t.Fatalf("创建 EmbyMediaItem 失败: %v", err)
		}
	}
	relations := []EmbyMediaSyncFile{
		{EmbyItemId: "101", SyncFileId: 1, PickCode: "pick-101"},
		{EmbyItemId: "102", SyncFileId: 2, PickCode: "pick-102"},
		{EmbyItemId: "201", SyncFileId: 3, PickCode: "pick-201"},
	}
	if err := db.Db.Create(&relations).Error; err != nil {
		t.Fatalf("创建 EmbyMediaSyncFile 失败: %v", err)
	}

	if err := CleanupStaleEmbyMediaItemsByLibrarySyncRun(MediaServerEmby, "lib-a", "run-new"); err != nil {
		t.Fatalf("CleanupStaleEmbyMediaItemsByLibrarySyncRun() error = %v", err)
	}

	var remainingItems []EmbyMediaItem
	if err := db.Db.Order("item_id").Find(&remainingItems).Error; err != nil {
		t.Fatalf("查询剩余 EmbyMediaItem 失败: %v", err)
	}
	gotItems := make([]string, 0, len(remainingItems))
	for _, item := range remainingItems {
		gotItems = append(gotItems, item.ItemId)
	}
	if len(gotItems) != 2 || gotItems[0] != "102" || gotItems[1] != "201" {
		t.Fatalf("remaining item ids = %v, want [102 201]", gotItems)
	}

	var remainingRelations []EmbyMediaSyncFile
	if err := db.Db.Order("item_id").Find(&remainingRelations).Error; err != nil {
		t.Fatalf("查询剩余 EmbyMediaSyncFile 失败: %v", err)
	}
	gotRelations := make([]string, 0, len(remainingRelations))
	for _, relation := range remainingRelations {
		gotRelations = append(gotRelations, relation.EmbyItemId)
	}
	if len(gotRelations) != 2 || gotRelations[0] != "102" || gotRelations[1] != "201" {
		t.Fatalf("remaining relation emby_item_ids = %v, want [102 201]", gotRelations)
	}
}

func TestCreateOrUpdateEmbyMediaItem写入LastSeen字段且不触发清理(t *testing.T) {
	setupEmbyMediaTestDB(t)

	if err := db.Db.Create(&EmbyMediaItem{ItemId: "101", ItemIdInt: 101, LibraryId: "lib-a", LastSeenSyncRun: "run-old", LastSeenAt: 10}).Error; err != nil {
		t.Fatalf("创建旧 EmbyMediaItem 失败: %v", err)
	}
	if err := db.Db.Create(&EmbyMediaItem{ItemId: "102", ItemIdInt: 102, LibraryId: "lib-a", LastSeenSyncRun: "run-old", LastSeenAt: 10}).Error; err != nil {
		t.Fatalf("创建同库其他 EmbyMediaItem 失败: %v", err)
	}

	err := CreateOrUpdateEmbyMediaItem(MediaServerEmby, &EmbyMediaItem{
		ItemId:            "101",
		ItemIdInt:         101,
		LibraryId:         "lib-a",
		Name:              "updated",
		LastSeenSyncRun:   "run-new",
		LastSeenAt:        20,
		DateCreatedTime:   20,
		DateModifiedTime:  20,
		ParentIndexNumber: 1,
	})
	if err != nil {
		t.Fatalf("CreateOrUpdateEmbyMediaItem() error = %v", err)
	}

	var updated EmbyMediaItem
	if err := db.Db.Where("item_id = ?", "101").First(&updated).Error; err != nil {
		t.Fatalf("查询更新后 EmbyMediaItem 失败: %v", err)
	}
	if updated.LastSeenSyncRun != "run-new" || updated.LastSeenAt != 20 {
		t.Fatalf("last seen fields = %q/%d, want run-new/20", updated.LastSeenSyncRun, updated.LastSeenAt)
	}

	var total int64
	if err := db.Db.Model(&EmbyMediaItem{}).Count(&total).Error; err != nil {
		t.Fatalf("统计 EmbyMediaItem 失败: %v", err)
	}
	if total != 2 {
		t.Fatalf("total items = %d, want 2", total)
	}
}

func TestDeleteLocalEmbyItemByID删除Item和关联(t *testing.T) {
	setupEmbyMediaTestDB(t)

	if err := db.Db.Create(&EmbyMediaItem{ItemId: "101", ItemIdInt: 101, LibraryId: "lib-a"}).Error; err != nil {
		t.Fatalf("创建 EmbyMediaItem 失败: %v", err)
	}
	if err := db.Db.Create(&EmbyMediaSyncFile{EmbyItemId: "101", SyncFileId: 1}).Error; err != nil {
		t.Fatalf("创建 EmbyMediaSyncFile 失败: %v", err)
	}

	if err := DeleteLocalEmbyItemByID(MediaServerEmby, "101"); err != nil {
		t.Fatalf("DeleteLocalEmbyItemByID() error = %v", err)
	}

	var itemCount int64
	if err := db.Db.Model(&EmbyMediaItem{}).Count(&itemCount).Error; err != nil {
		t.Fatalf("统计 EmbyMediaItem 失败: %v", err)
	}
	var relationCount int64
	if err := db.Db.Model(&EmbyMediaSyncFile{}).Count(&relationCount).Error; err != nil {
		t.Fatalf("统计 EmbyMediaSyncFile 失败: %v", err)
	}
	if itemCount != 0 || relationCount != 0 {
		t.Fatalf("itemCount=%d relationCount=%d, want 0/0", itemCount, relationCount)
	}
}

func TestDeleteLocalEmbyItemsBySeasonID删除季内条目和关联(t *testing.T) {
	setupEmbyMediaTestDB(t)

	items := []EmbyMediaItem{
		{ItemId: "101", ItemIdInt: 101, SeasonId: "season-a", SeriesId: "series-a"},
		{ItemId: "102", ItemIdInt: 102, SeasonId: "season-a", SeriesId: "series-a"},
		{ItemId: "201", ItemIdInt: 201, SeasonId: "season-b", SeriesId: "series-a"},
	}
	for i := range items {
		if err := db.Db.Create(&items[i]).Error; err != nil {
			t.Fatalf("创建 EmbyMediaItem 失败: %v", err)
		}
	}
	if err := db.Db.Create(&[]EmbyMediaSyncFile{{EmbyItemId: "101"}, {EmbyItemId: "102"}, {EmbyItemId: "201"}}).Error; err != nil {
		t.Fatalf("创建 EmbyMediaSyncFile 失败: %v", err)
	}

	if err := DeleteLocalEmbyItemsBySeasonID(MediaServerEmby, "season-a"); err != nil {
		t.Fatalf("DeleteLocalEmbyItemsBySeasonID() error = %v", err)
	}

	var remainingItems []EmbyMediaItem
	if err := db.Db.Find(&remainingItems).Error; err != nil {
		t.Fatalf("查询剩余 EmbyMediaItem 失败: %v", err)
	}
	if len(remainingItems) != 1 || remainingItems[0].ItemId != "201" {
		t.Fatalf("remainingItems = %+v, want only 201", remainingItems)
	}
	var remainingRelations []EmbyMediaSyncFile
	if err := db.Db.Find(&remainingRelations).Error; err != nil {
		t.Fatalf("查询剩余 EmbyMediaSyncFile 失败: %v", err)
	}
	if len(remainingRelations) != 1 || remainingRelations[0].EmbyItemId != "201" {
		t.Fatalf("remainingRelations = %+v, want only 201", remainingRelations)
	}
}

func TestDeleteLocalEmbyItemsBySeriesID删除剧内条目和关联(t *testing.T) {
	setupEmbyMediaTestDB(t)

	items := []EmbyMediaItem{
		{ItemId: "101", ItemIdInt: 101, SeasonId: "season-a", SeriesId: "series-a"},
		{ItemId: "102", ItemIdInt: 102, SeasonId: "season-b", SeriesId: "series-a"},
		{ItemId: "201", ItemIdInt: 201, SeasonId: "season-c", SeriesId: "series-b"},
	}
	for i := range items {
		if err := db.Db.Create(&items[i]).Error; err != nil {
			t.Fatalf("创建 EmbyMediaItem 失败: %v", err)
		}
	}
	if err := db.Db.Create(&[]EmbyMediaSyncFile{{EmbyItemId: "101"}, {EmbyItemId: "102"}, {EmbyItemId: "201"}}).Error; err != nil {
		t.Fatalf("创建 EmbyMediaSyncFile 失败: %v", err)
	}

	if err := DeleteLocalEmbyItemsBySeriesID(MediaServerEmby, "series-a"); err != nil {
		t.Fatalf("DeleteLocalEmbyItemsBySeriesID() error = %v", err)
	}

	var remainingItems []EmbyMediaItem
	if err := db.Db.Find(&remainingItems).Error; err != nil {
		t.Fatalf("查询剩余 EmbyMediaItem 失败: %v", err)
	}
	if len(remainingItems) != 1 || remainingItems[0].ItemId != "201" {
		t.Fatalf("remainingItems = %+v, want only 201", remainingItems)
	}
	var remainingRelations []EmbyMediaSyncFile
	if err := db.Db.Find(&remainingRelations).Error; err != nil {
		t.Fatalf("查询剩余 EmbyMediaSyncFile 失败: %v", err)
	}
	if len(remainingRelations) != 1 || remainingRelations[0].EmbyItemId != "201" {
		t.Fatalf("remainingRelations = %+v, want only 201", remainingRelations)
	}
}

func TestEmbyMediaQueriesIsolateServices(t *testing.T) {
	for _, cleanup := range []struct {
		name string
		run  func(MediaServerType) error
	}{
		{"stale batch", func(kind MediaServerType) error {
			return CleanupStaleEmbyMediaItemsByLibrarySyncRun(kind, "lib", "new")
		}},
		{"unselected library", func(kind MediaServerType) error { return CleanupUnselectedEmbyLibraryData(kind, []string{"keep"}) }},
		{"all libraries", CleanupAllEmbyLibraryData},
	} {
		t.Run(cleanup.name, func(t *testing.T) {
			setupEmbyMediaTestDB(t)
			if err := db.Db.AutoMigrate(&EmbyLibrary{}, &EmbyLibrarySyncPath{}); err != nil {
				t.Fatal(err)
			}
			for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
				if err := UpsertEmbyLibraries(kind, []embyclientrestgo.EmbyLibrary{{ID: "lib", Name: string(kind)}}); err != nil {
					t.Fatal(err)
				}
				if err := CreateOrUpdateEmbyMediaItem(kind, &EmbyMediaItem{ItemId: "101", ServerId: "same-server", LibraryId: "lib", Name: string(kind), LastSeenSyncRun: "old"}); err != nil {
					t.Fatal(err)
				}
				if err := CreateOrUpdateEmbyLibrarySyncPath(kind, "lib", 1, string(kind)); err != nil {
					t.Fatal(err)
				}
				if err := CreateEmbyMediaSyncFile(kind, "101", 1, "same-code", 1); err != nil {
					t.Fatal(err)
				}
				count, err := GetEmbyMediaItemsCount(kind)
				if err != nil || count != 1 {
					t.Fatalf("%s item count=%d err=%v", kind, count, err)
				}
			}
			// Both types use the same IDs; updating one must preserve the other's projection.
			if err := UpsertEmbyLibraries(MediaServerEmby, []embyclientrestgo.EmbyLibrary{{ID: "lib", Name: "updated"}}); err != nil {
				t.Fatal(err)
			}
			libs, err := GetAllEmbyLibraries(MediaServerJellyfin)
			if err != nil || len(libs) != 1 || libs[0].Name != "jellyfin" {
				t.Fatalf("other service libraries=%+v err=%v", libs, err)
			}
			for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
				mappings, err := GetEmbyLibraryIdsBySyncPathId(kind, 1)
				if err != nil || mappings["lib"] != string(kind) {
					t.Fatalf("%s mapping=%v err=%v", kind, mappings, err)
				}
			}
			if err := cleanup.run(MediaServerEmby); err != nil {
				t.Fatal(err)
			}
			var items []EmbyMediaItem
			if err := db.Db.Find(&items).Error; err != nil || len(items) != 1 || items[0].MediaServerType != MediaServerJellyfin || items[0].Name != "jellyfin" {
				t.Fatalf("remaining items=%+v err=%v", items, err)
			}
			var links []EmbyMediaSyncFile
			if err := db.Db.Find(&links).Error; err != nil || len(links) != 1 || links[0].MediaServerType != MediaServerJellyfin {
				t.Fatalf("remaining links=%+v err=%v", links, err)
			}
		})
	}
}

func TestEmbyMediaQueriesRejectInvalidService(t *testing.T) {
	setupEmbyMediaTestDB(t)
	for _, kind := range []MediaServerType{"", "other"} {
		if _, err := GetEmbyMediaItemsCount(kind); err == nil {
			t.Fatalf("count accepted invalid type %q", kind)
		}
		if _, err := GetEmbyLibraryIdsBySyncPathId(kind, 1); err == nil {
			t.Fatalf("mapping query accepted invalid type %q", kind)
		}
		if err := CleanupAllEmbyLibraryData(kind); err == nil {
			t.Fatalf("cleanup accepted invalid type %q", kind)
		}
	}
}

func TestEmbyLibraryLocationsJSONHelpersAndUpsert(t *testing.T) {
	var nilLib *EmbyLibrary
	if got := nilLib.GetLocations(); len(got) != 0 {
		t.Fatalf("nil GetLocations() = %v, want empty", got)
	}
	for _, raw := range []string{"", "[]", "null", "{corrupt"} {
		lib := &EmbyLibrary{LocationsJSON: raw}
		if got := lib.GetLocations(); got == nil || len(got) != 0 {
			t.Fatalf("GetLocations(%q) = %#v, want empty non-nil slice", raw, got)
		}
	}

	lib := &EmbyLibrary{}
	lib.SetLocations([]string{"/media/movies/", " /media/movies ", "", "/media/movies2/"})
	if lib.LocationsJSON != `["/media/movies","/media/movies2"]` {
		t.Fatalf("LocationsJSON = %s, want normalized deduplicated JSON", lib.LocationsJSON)
	}
	if got := lib.GetLocations(); !reflect.DeepEqual(got, []string{"/media/movies", "/media/movies2"}) {
		t.Fatalf("GetLocations() = %v", got)
	}

	winLib := &EmbyLibrary{}
	winLib.SetLocations([]string{`D:\Media\Movies\`, `d:/media/movies`, `E:\Movies\`})
	if got := winLib.GetLocations(); !reflect.DeepEqual(got, []string{"D:/Media/Movies", "E:/Movies"}) {
		t.Fatalf("Windows GetLocations() = %v, want [D:/Media/Movies E:/Movies]", got)
	}

	setupEmbyMediaTestDB(t)
	if err := db.Db.AutoMigrate(&EmbyLibrary{}); err != nil {
		t.Fatal(err)
	}
	// 带 Locations 插入并更新。
	if err := UpsertEmbyLibrariesContext(context.Background(), MediaServerEmby, []embyclientrestgo.EmbyLibrary{
		{ID: "lib-1", Name: "Movies", Locations: []string{"/media/movies/", "/media/movies2"}},
	}); err != nil {
		t.Fatal(err)
	}
	// Locations == nil 时保留已有 locations_json 不被清空。
	if err := UpsertEmbyLibrariesContext(context.Background(), MediaServerEmby, []embyclientrestgo.EmbyLibrary{
		{ID: "lib-1", Name: "Movies Renamed"},
	}); err != nil {
		t.Fatal(err)
	}
	var stored EmbyLibrary
	if err := db.Db.Where("media_server_type = ? AND library_id = ?", MediaServerEmby, "lib-1").First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Name != "Movies Renamed" || !reflect.DeepEqual(stored.GetLocations(), []string{"/media/movies", "/media/movies2"}) {
		t.Fatalf("stored library = %+v, want preserved locations", stored)
	}
	// 显式空切片应清空 locations_json 为 []。
	if err := UpsertEmbyLibrariesContext(context.Background(), MediaServerEmby, []embyclientrestgo.EmbyLibrary{
		{ID: "lib-1", Name: "Movies Renamed", Locations: []string{}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Where("media_server_type = ? AND library_id = ?", MediaServerEmby, "lib-1").First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.LocationsJSON != "[]" {
		t.Fatalf("explicit empty locations = %q, want []", stored.LocationsJSON)
	}
	// UpdateEmbyLibraryLocationsContext 使用 VirtualFolderDto 更新。
	if err := UpdateEmbyLibraryLocationsContext(context.Background(), MediaServerEmby, []embyclientrestgo.VirtualFolderDto{
		{ItemId: "lib-1", Name: "Movies", Locations: []string{"/media/updated/"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Where("media_server_type = ? AND library_id = ?", MediaServerEmby, "lib-1").First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored.GetLocations(), []string{"/media/updated"}) {
		t.Fatalf("updated locations = %v, want [/media/updated]", stored.GetLocations())
	}
}

func TestMatchEmbyLibrariesByPathLongestPrefixAndBoundary(t *testing.T) {
	makeLib := func(id, name string, locs ...string) EmbyLibrary {
		lib := EmbyLibrary{LibraryId: id, Name: name}
		lib.SetLocations(locs)
		return lib
	}
	libraries := []EmbyLibrary{
		makeLib("lib-all", "All", "/media"),
		makeLib("lib-tv", "TV", "/media/tv"),
		makeLib("lib-tv-anime", "Anime", "/media/tv/anime"),
		makeLib("lib-win", "WinMovies", `D:\Media\Movies`),
		makeLib("lib-win-4k", "WinMovies4K", `D:\Media\Movies\4K`),
	}
	if got, ok := MatchEmbyLibraryByPath("/media/tv/anime/Show/E01.strm", libraries); !ok || got.LibraryId != "lib-tv-anime" {
		t.Fatalf("nested longest match = (%+v, %v), want lib-tv-anime", got, ok)
	}
	if got, ok := MatchEmbyLibraryByPath("/media/tv2/Show/E01.strm", libraries); !ok || got.LibraryId != "lib-all" {
		t.Fatalf("boundary fallback = (%+v, %v), want lib-all (not lib-tv)", got, ok)
	}
	if got := MatchEmbyLibrariesByPath("/media/tv2/Show/E01.strm", []EmbyLibrary{makeLib("lib-tv", "TV", "/media/tv")}); len(got) != 0 {
		t.Fatalf("boundary non-match = %+v, want empty", got)
	}
	if got, ok := MatchEmbyLibraryByPath(`d:/media/movies/4k/Dune/Dune.strm`, libraries); !ok || got.LibraryId != "lib-win-4k" {
		t.Fatalf("Windows longest match = (%+v, %v), want lib-win-4k", got, ok)
	}
	if got := MatchEmbyLibrariesByPath("/unmapped/video.strm", libraries); len(got) != 0 {
		t.Fatalf("unmapped match = %+v, want empty", got)
	}
	// 并列最长前缀返回全部并列库且单库辅助返回 false。
	tied := []EmbyLibrary{
		makeLib("lib-b", "B", "/media/shared"),
		makeLib("lib-a", "A", "/media/shared"),
	}
	gotTied := MatchEmbyLibrariesByPath("/media/shared/movie.strm", tied)
	if len(gotTied) != 2 || gotTied[0].LibraryId != "lib-a" || gotTied[1].LibraryId != "lib-b" {
		t.Fatalf("tied libraries = %+v, want [lib-a lib-b]", gotTied)
	}
	if _, ok := MatchEmbyLibraryByPath("/media/shared/movie.strm", tied); ok {
		t.Fatal("MatchEmbyLibraryByPath must return false on ambiguous tie")
	}
}
