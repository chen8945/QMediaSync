package emby

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
)

func TestEmbyLibraryCatalogUpsertAndUpdateLocations(t *testing.T) {
	conn, err := gorm.Open(sqlite.Open(fastTestSQLiteDSN(filepath.Join(t.TempDir(), "catalog.db"))), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	oldDB := db.Db
	db.Db = conn
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = oldDB
	})
	if err := db.Db.AutoMigrate(&models.EmbyLibrary{}); err != nil {
		t.Fatal(err)
	}
	// 带 Locations 插入并更新。
	if err := UpsertEmbyLibrariesContext(context.Background(), models.MediaServerEmby, []embyclientrestgo.EmbyLibrary{
		{ID: "lib-1", Name: "Movies", Locations: []string{"/media/movies/", "/media/movies2"}},
	}); err != nil {
		t.Fatal(err)
	}
	// Locations == nil 时保留已有 locations_json 不被清空。
	if err := UpsertEmbyLibrariesContext(context.Background(), models.MediaServerEmby, []embyclientrestgo.EmbyLibrary{
		{ID: "lib-1", Name: "Movies Renamed"},
	}); err != nil {
		t.Fatal(err)
	}
	var stored models.EmbyLibrary
	if err := db.Db.Where("media_server_type = ? AND library_id = ?", models.MediaServerEmby, "lib-1").First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Name != "Movies Renamed" || !reflect.DeepEqual(stored.GetLocations(), []string{"/media/movies", "/media/movies2"}) {
		t.Fatalf("stored library = %+v, want preserved locations", stored)
	}
	// 显式空切片应清空 locations_json 为 []。
	if err := UpsertEmbyLibrariesContext(context.Background(), models.MediaServerEmby, []embyclientrestgo.EmbyLibrary{
		{ID: "lib-1", Name: "Movies Renamed", Locations: []string{}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Where("media_server_type = ? AND library_id = ?", models.MediaServerEmby, "lib-1").First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.LocationsJSON != "[]" {
		t.Fatalf("explicit empty locations = %q, want []", stored.LocationsJSON)
	}
	// UpdateEmbyLibraryLocationsContext 使用 VirtualFolderDto 更新。
	if err := UpdateEmbyLibraryLocationsContext(context.Background(), models.MediaServerEmby, []embyclientrestgo.VirtualFolderDto{
		{ItemId: "lib-1", Name: "Movies", Locations: []string{"/media/updated/"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Where("media_server_type = ? AND library_id = ?", models.MediaServerEmby, "lib-1").First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored.GetLocations(), []string{"/media/updated"}) {
		t.Fatalf("updated locations = %v, want [/media/updated]", stored.GetLocations())
	}
}
