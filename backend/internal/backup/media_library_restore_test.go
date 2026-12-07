package backup

import (
	"archive/zip"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestMediaLibraryRestoreSQLite(t *testing.T) {
	testMediaLibraryRestore(t, setupBackupTest)
}

func testMediaLibraryRestore(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()
	for _, format := range []string{"logical67", "logical68", "logical69", "logical70", "logical71", "legacy66", "legacy67", "legacy68", "legacy69", "legacy70", "legacy71"} {
		for _, rollback := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/rollback_%t", format, rollback), func(t *testing.T) {
				conn := setup(t)
				models.AllTables = []any{&models.MediaServerConfig{}, &models.Migrator{}}
				if err := conn.AutoMigrate(models.AllTables...); err != nil {
					t.Fatal(err)
				}
				for i, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
					if err := conn.Table("media_server_configs").Create(map[string]any{
						"id": i + 1, "media_server_type": string(kind), "enabled": true,
						"media_notification_enabled": true, "sync_enabled": false,
						"server_url": "http://target.invalid", "selected_libraries": "[]", "path_mappings_json": "[]",
					}).Error; err != nil {
						t.Fatal(err)
					}
				}
				version := 0
				if _, err := fmt.Sscanf(strings.TrimPrefix(strings.TrimPrefix(format, "logical"), "legacy"), "%d", &version); err != nil {
					t.Fatal(err)
				}
				archive := ""
				if strings.HasPrefix(format, "logical") {
					dir := mediaLibraryRestoreDirectory(t, conn, version)
					archive = filepath.Join(t.TempDir(), "media-library.zip")
					if err := helpers.ZipDir(dir, archive); err != nil {
						t.Fatal(err)
					}
				} else {
					fields := `{"id":1,"emby_url":"http://source.invalid","sync_enabled":0,"enable_media_notification":0`
					files := map[string]string{"Migrator.json": fmt.Sprintf("{\"id\":1,\"version_code\":%d}\n", version)}
					if version == 71 {
						fields += `,"enabled":false`
						files["JellyfinConfig.json"] = "{\"id\":1,\"enabled\":false,\"sync_enabled\":0,\"enable_media_notification\":0,\"jellyfin_url\":\"http://source.invalid\"}\n"
					}
					files["EmbyConfig.json"] = fields + "}\n"
					archive = writeBackupArchive(t, files, zip.Deflate)
				}
				failure := errors.New("media-library restore failure")
				if rollback {
					if err := conn.Callback().Create().Before("gorm:create").Register("test:media_library_restore", func(tx *gorm.DB) {
						if tx.Statement.Table == "media_server_configs" {
							tx.AddError(failure)
						}
					}); err != nil {
						t.Fatal(err)
					}
				}
				err := Restore(archive)
				var embyCfg, jellyfinCfg models.MediaServerConfig
				if readErr := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; readErr != nil {
					t.Fatal(readErr)
				}
				if readErr := conn.Where("media_server_type = ?", models.MediaServerJellyfin).First(&jellyfinCfg).Error; readErr != nil {
					t.Fatal(readErr)
				}
				if rollback {
					if !errors.Is(err, failure) || GetRunningResult().RestoreOutcome != "rolled_back" ||
						!embyCfg.Enabled || !jellyfinCfg.Enabled || embyCfg.ServerURL != "http://target.invalid" || jellyfinCfg.ServerURL != "http://target.invalid" {
						t.Fatalf("restore did not roll back both configurations: %+v %+v %v", embyCfg, jellyfinCfg, err)
					}
				} else {
					wantEnabled := version < 71
					wantNotification := version < 71
					if err != nil || embyCfg.Enabled != wantEnabled || embyCfg.MediaNotificationEnabled != wantNotification ||
						embyCfg.SyncEnabled || embyCfg.ServerURL != "http://source.invalid" || jellyfinCfg.Enabled || jellyfinCfg.MediaNotificationEnabled || jellyfinCfg.SyncEnabled {
						t.Fatalf("restore changed switch semantics: %+v %+v %v", embyCfg, jellyfinCfg, err)
					}
					if version < 71 && jellyfinCfg.ServerURL != "" || version == 71 && jellyfinCfg.ServerURL != "http://source.invalid" {
						t.Fatalf("Jellyfin inherited target or legacy connection: %+v", jellyfinCfg)
					}
				}
			})
		}
	}
	for _, mediaOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("unselected configurations/media_%t", mediaOnly), func(t *testing.T) {
			conn := setup(t)
			models.AllTables = []any{&models.MediaServerConfig{}, &models.Migrator{}, &models.EmbyMediaItem{}}
			if err := conn.AutoMigrate(models.AllTables...); err != nil {
				t.Fatal(err)
			}
			if err := conn.Model(&models.MediaServerConfig{}).Create(map[string]any{
				"id": 1, "media_server_type": string(models.MediaServerJellyfin), "enabled": true,
				"server_url": "http://target.invalid", "selected_libraries": "[]", "path_mappings_json": "[]",
			}).Error; err != nil {
				t.Fatal(err)
			}
			files := map[string]string{"Migrator.json": "{\"id\":1,\"version_code\":70}\n"}
			if mediaOnly {
				files["EmbyMediaItem.json"] = "{\"id\":1,\"item_id\":\"101\",\"item_id_int\":101}\n"
			}
			archive := writeBackupArchive(t, files, zip.Deflate)
			if err := Restore(archive); err != nil {
				t.Fatal(err)
			}
			var jellyfin models.MediaServerConfig
			if err := conn.Where("media_server_type = ?", models.MediaServerJellyfin).First(&jellyfin).Error; err != nil || !jellyfin.Enabled || jellyfin.ServerURL != "http://target.invalid" {
				t.Fatalf("partial restore changed unselected configuration: %+v %v", jellyfin, err)
			}
			if mediaOnly {
				var item models.EmbyMediaItem
				if err := conn.First(&item).Error; err != nil || item.MediaServerType != models.MediaServerEmby {
					t.Fatalf("old partial media did not inherit Emby: %+v %v", item, err)
				}
			}
		})
	}
}

// mediaLibraryRestoreDirectory 构造历史版本媒体库配置归档，覆盖 v67..v71。
func mediaLibraryRestoreDirectory(t *testing.T, conn *gorm.DB, version int) string {
	t.Helper()
	rows := map[string][]map[string]any{
		"emby_config": {{
			"id": int64(1), "enabled": false, "emby_url": "http://source.invalid",
			"sync_enabled": int64(0), "enable_media_notification": int64(0),
			"sync_cron": "0 * * * *", "sync_mode": models.EmbySyncModeIdle,
			"selected_libraries": "[]", "path_mappings_json": "[]",
			"sync_all_libraries": int64(1), "enable_auth": int64(1), "enable_daily_first_full_sync": int64(1),
		}},
	}
	if version >= 71 {
		rows["jellyfin_config"] = []map[string]any{{
			"id": int64(1), "enabled": false, "jellyfin_url": "http://source.invalid",
			"sync_enabled": int64(0), "enable_media_notification": int64(0),
			"sync_cron": "0 * * * *", "sync_mode": models.EmbySyncModeIdle,
			"selected_libraries": "[]", "path_mappings_json": "[]",
			"sync_all_libraries": int64(1), "enable_auth": int64(1), "enable_daily_first_full_sync": int64(1),
		}}
	}
	dir, _ := writeHistoricalV74LogicalDir(t, conn, version, rows)
	return dir
}
