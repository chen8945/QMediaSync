package emby

import (
	"context"
	"strings"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
)

// UpsertEmbyLibraries 更新或创建媒体库记录。
func UpsertEmbyLibraries(kind models.MediaServerType, libs []embyclientrestgo.EmbyLibrary) error {
	return UpsertEmbyLibrariesContext(context.Background(), kind, libs)
}

// UpsertEmbyLibrariesContext 支持取消上下文地更新或创建媒体库记录。
// 当 lib.Locations 非 nil 时同步写入规范化的 locations_json；为 nil 时保留已有记录的 locations_json。
func UpsertEmbyLibrariesContext(ctx context.Context, kind models.MediaServerType, libs []embyclientrestgo.EmbyLibrary) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := kind.Validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	dbConn := db.Db.WithContext(ctx)
	for _, lib := range libs {
		if err := ctx.Err(); err != nil {
			return err
		}
		existing := &models.EmbyLibrary{}
		err := dbConn.Where("media_server_type = ?", kind).Where("library_id = ?", lib.ID).First(existing).Error
		switch {
		case err == nil:
			changed := false
			if existing.Name != lib.Name {
				existing.Name = lib.Name
				changed = true
			}
			if lib.Locations != nil {
				var target models.EmbyLibrary
				target.SetLocations(lib.Locations)
				if existing.LocationsJSON != target.LocationsJSON {
					existing.LocationsJSON = target.LocationsJSON
					changed = true
				}
			}
			if changed {
				if uerr := dbConn.Save(existing).Error; uerr != nil {
					return uerr
				}
			}
		case err == gorm.ErrRecordNotFound:
			rec := &models.EmbyLibrary{MediaServerType: kind, Name: lib.Name, LibraryId: lib.ID, LocationsJSON: "[]"}
			if lib.Locations != nil {
				rec.SetLocations(lib.Locations)
			}
			if cerr := dbConn.Save(rec).Error; cerr != nil {
				return cerr
			}
		default:
			return err
		}
	}
	return nil
}

// UpdateEmbyLibraryLocationsContext 使用 VirtualFolders 结果更新已有媒体库记录的 locations_json。
func UpdateEmbyLibraryLocationsContext(ctx context.Context, kind models.MediaServerType, folders []embyclientrestgo.VirtualFolderDto) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := kind.Validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(folders) == 0 {
		return nil
	}
	dbConn := db.Db.WithContext(ctx)
	var libraries []models.EmbyLibrary
	if err := dbConn.Where("media_server_type = ?", kind).Find(&libraries).Error; err != nil {
		return err
	}
	if len(libraries) == 0 {
		return nil
	}
	byItemID := make(map[string]embyclientrestgo.VirtualFolderDto, len(folders))
	byID := make(map[string]embyclientrestgo.VirtualFolderDto, len(folders))
	for _, folder := range folders {
		if id := strings.TrimSpace(folder.ItemId); id != "" {
			byItemID[id] = folder
		}
		if id := strings.TrimSpace(folder.ID); id != "" {
			byID[id] = folder
		}
	}
	for i := range libraries {
		if err := ctx.Err(); err != nil {
			return err
		}
		id := strings.TrimSpace(libraries[i].LibraryId)
		folder, ok := byItemID[id]
		if !ok {
			folder, ok = byID[id]
		}
		if !ok {
			continue
		}
		var target models.EmbyLibrary
		target.SetLocations(folder.Locations)
		if libraries[i].LocationsJSON != target.LocationsJSON {
			libraries[i].LocationsJSON = target.LocationsJSON
			if err := dbConn.Save(&libraries[i]).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
