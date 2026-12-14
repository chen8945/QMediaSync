package backup

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/database/migration"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestRestoreEmbySyncSchemaCompatibility(t *testing.T) {
	testRestoreEmbySyncSchemaCompatibility(t, setupBackupTest)
}

func testRestoreEmbySyncSchemaCompatibility(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()
	for _, format := range []string{"logical67", "legacy67", "legacy66"} {
		for _, failIndex := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/index_failure_%t", format, failIndex), func(t *testing.T) {
				conn := setup(t)
				config, root := seedSchemaCompatibilityDatabase(t, conn)
				var archive string
				if format == "logical67" {
					dir, _ := schema67BackupDirectory(t, conn)
					archive = filepath.Join(t.TempDir(), "schema67.zip")
					if err := helpers.ZipDir(dir, archive); err != nil {
						t.Fatal(err)
					}
				} else {
					version := 67
					if format == "legacy66" {
						version = 66
					}
					archive = writeBackupArchive(t, map[string]string{
						"Migrator.json":   fmt.Sprintf("{\"id\":1,\"version_code\":%d}\n", version),
						"EmbyConfig.json": "{\"id\":1,\"emby_url\":\"http://source.invalid\",\"last_sync_time\":0}\n",
						"SyncFile.json":   "{\"id\":12,\"sync_path_id\":7,\"file_id\":\"video\",\"path\":\"/media\"}\n",
					}, zip.Deflate)
				}
				if err := conn.Model(&models.MediaServerConfig{}).Where("id = ?", config.ID).UpdateColumn("server_url", "http://target.invalid").Error; err != nil {
					t.Fatal(err)
				}
				indexErr := errors.New("schema compatibility index failure")
				if failIndex {
					if err := conn.Callback().Raw().Before("gorm:raw").Register("test:schema_compatibility_index", func(tx *gorm.DB) {
						if strings.Contains(tx.Statement.SQL.String(), "CREATE INDEX IF NOT EXISTS idx_sync_files_sibling_path") {
							tx.AddError(indexErr)
						}
					}); err != nil {
						t.Fatal(err)
					}
				}
				err := Restore(archive)
				var restored models.MediaServerConfig
				if readErr := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&restored).Error; readErr != nil {
					t.Fatal(readErr)
				}
				var roots []models.SyncRootEvidence
				if readErr := conn.Find(&roots).Error; readErr != nil {
					t.Fatal(readErr)
				}
				var version models.Migrator
				if readErr := conn.First(&version).Error; readErr != nil || version.SchemaVersion != models.MaxVersionCode {
					t.Fatalf("restored schema version: %+v, %v", version, readErr)
				}
				if failIndex {
					if !errors.Is(err, indexErr) || GetRunningResult().RestoreOutcome != "rolled_back" {
						t.Fatalf("expected confirmed rollback: %v, %+v", err, GetRunningResult())
					}
					if restored.ServerURL != "http://target.invalid" || restored.PathMappingsJSON != config.PathMappingsJSON || !reflect.DeepEqual(roots, []models.SyncRootEvidence{root}) {
						t.Fatal("failed adaptation changed target configuration or root authority")
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					if restored.ServerURL != config.ServerURL || restored.PathMappingsJSON != "[]" || restored.LastSyncedAt != 0 || len(roots) != 0 {
						t.Fatalf("old backup did not restore explicit empty defaults: %+v, roots=%d", restored, len(roots))
					}
					root.ID = 0
					if err := conn.Create(&root).Error; err != nil {
						t.Fatal(err)
					}
					root.ID = 0
					if err := conn.Create(&root).Error; err == nil {
						t.Fatal("restored root evidence table lost the unique sync-path index")
					}
				}
				if !conn.Migrator().HasIndex(&models.SyncFile{}, "idx_sync_files_sibling_path") ||
					!conn.Migrator().HasIndex(&models.SyncRootEvidence{}, "idx_sync_root_evidences_sync_path_id") {
					t.Fatal("required indexes were not rebuilt or preserved by rollback")
				}
			})
		}
	}
}

func seedSchemaCompatibilityDatabase(t *testing.T, conn *gorm.DB) (models.MediaServerConfig, models.SyncRootEvidence) {
	t.Helper()
	// 故意缩减模型清单，版本适配不能凭空增加未注册的业务模型。
	models.AllTables = []any{&models.MediaServerConfig{}, &models.SyncRootEvidence{}, &models.Migrator{}, &models.SyncFile{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	if err := migration.EnsureSyncFileLookupIndexes(conn); err != nil {
		t.Fatal(err)
	}
	if err := conn.Where("1 = 1").Delete(&models.Migrator{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.Migrator{BaseModel: models.BaseModel{ID: 1}, SchemaVersion: models.MaxVersionCode}).Error; err != nil {
		t.Fatal(err)
	}
	config := models.MediaServerConfig{BaseModel: models.BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, ServerURL: "http://source.invalid", PathMappingsJSON: `[{"emby_root":"/emby","local_root":"/strm","sync_path_id":7}]`}
	root := models.SyncRootEvidence{
		BaseModel: models.BaseModel{ID: 11}, SyncPathID: 7, SourceType: models.SourceType115,
		AccountID: 3, AccountIdentity: "account-3", RootFileID: "42", RootPath: "/media",
		AncestorsJSON: `[{"file_id":"0","path":"/"},{"file_id":"42","parent_id":"0","path":"/media"}]`,
		ObservedAt:    100, InvalidatedAt: 110,
	}
	for _, row := range []any{&config, &root, &models.SyncFile{BaseModel: models.BaseModel{ID: 12}, SyncPathId: 7, FileId: "video", RemoteDirPath: "/media"}} {
		if err := conn.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	return config, root
}

// schema67BackupDirectory 构造版本 67 的真实历史逻辑归档，验证严格清单校验与兼容恢复。
func schema67BackupDirectory(t *testing.T, conn *gorm.DB) (string, *logicalManifest) {
	t.Helper()
	return writeHistoricalV74LogicalDir(t, conn, 67, map[string][]map[string]any{
		"emby_config": {{
			"id": int64(1), "emby_url": "http://source.invalid", "last_sync_time": int64(0),
			"sync_cron": "0 * * * *", "sync_mode": models.EmbySyncModeIdle, "selected_libraries": "[]",
			"sync_all_libraries": int64(1), "enable_auth": int64(1), "enable_daily_first_full_sync": int64(1),
		}},
		"sync_files": {{
			"id": int64(12), "sync_path_id": int64(7), "file_id": "video", "path": "/media",
		}},
	})
}

func writeCompatibilityManifest(t *testing.T, dir string, manifest *logicalManifest) {
	t.Helper()
	content, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, logicalManifestFile), content, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareSchema67BackupRetainsStrictValidation(t *testing.T) {
	for _, scenario := range []string{"valid", "schema66", "schema68", "new_column", "missing_column", "extra_file", "missing_table", "checksum", "wrong_row_version"} {
		t.Run(scenario, func(t *testing.T) {
			conn := setupBackupTest(t)
			seedSchemaCompatibilityDatabase(t, conn)
			dir, manifest := schema67BackupDirectory(t, conn)
			config := &manifest.Tables[0]
			switch scenario {
			case "schema66":
				manifest.SchemaVersion = 66
			case "schema68":
				manifest.SchemaVersion = 68
			case "new_column":
				config.Columns = append(config.Columns, logicalColumn{Name: "path_mappings_json", Type: "text"})
			case "missing_column":
				config.Columns = config.Columns[1:]
			case "extra_file":
				if err := os.WriteFile(filepath.Join(dir, "tables", "SyncRootEvidence.json"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "missing_table":
				manifest.Tables = manifest.Tables[:len(manifest.Tables)-1]
			case "checksum":
				config.SHA256 = strings.Repeat("0", 64)
			case "wrong_row_version":
				for i := range manifest.Tables {
					table := &manifest.Tables[i]
					if table.Name != "migrator" {
						continue
					}
					content := []byte("{\"id\":1,\"created_at\":0,\"updated_at\":0,\"version_code\":68}\n")
					if err := os.WriteFile(filepath.Join(dir, table.File), content, 0600); err != nil {
						t.Fatal(err)
					}
					sum := sha256.Sum256(content)
					table.SHA256 = hex.EncodeToString(sum[:])
				}
			}
			writeCompatibilityManifest(t, dir, manifest)
			_, err := prepareRestorePlan(dir, conn)
			if scenario == "valid" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrArchiveInvalid) && !errors.Is(err, ErrArchiveUnsupported) {
				t.Fatalf("invalid adapted archive accepted: %v", err)
			}
		})
	}
}

func TestRestoreLegacyRootEvidenceDependencies(t *testing.T) {
	testRestoreLegacyRootEvidenceDependencies(t, setupBackupTest)
}

func testRestoreLegacyRootEvidenceDependencies(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()
	for _, replacement := range []struct {
		name string
		file string
		row  string
	}{
		{"account", "Account.json", `{"id":3,"source_type":"115","user_id":"restored-user"}`},
		{"sync_paths", "SyncPath.json", `{"id":7,"account_id":3,"source_type":"115","base_cid":"replacement-root"}`},
		{"sync_files", "SyncFile.json", `{"id":12,"sync_path_id":7,"file_id":"replacement-video"}`},
		{"unrelated", "backupTestItem.json", `{"ID":1,"Name":"restored"}`},
	} {
		for _, stage := range []string{"preflight", "after_maintenance"} {
			t.Run(replacement.name+"/"+stage, func(t *testing.T) {
				conn := setup(t)
				config, root := seedSchemaCompatibilityDatabase(t, conn)
				models.AllTables = append(models.AllTables, &models.Account{}, &models.SyncPath{}, &backupTestItem{})
				if err := conn.AutoMigrate(&models.Account{}, &models.SyncPath{}, &backupTestItem{}); err != nil {
					t.Fatal(err)
				}
				account := models.Account{BaseModel: models.BaseModel{ID: 3}, SourceType: models.SourceType115, UserId: "original-user"}
				path := models.SyncPath{BaseModel: models.BaseModel{ID: 7}, SourceType: account.SourceType, AccountId: account.ID, BaseCid: root.RootFileID, RemotePath: root.RootPath}
				for _, value := range []any{&account, &path, &backupTestItem{ID: 1, Name: "original"}} {
					if err := conn.Create(value).Error; err != nil {
						t.Fatal(err)
					}
				}
				if stage == "after_maintenance" {
					if err := conn.Migrator().DropTable(&models.SyncRootEvidence{}); err != nil {
						t.Fatal(err)
					}
				}
				entered := false
				beginRestoreMaintenance = func(context.Context) (*restoreMaintenance, error) {
					entered = true
					if stage == "after_maintenance" {
						if err := conn.AutoMigrate(&models.SyncRootEvidence{}); err != nil {
							return nil, err
						}
						if err := conn.Create(&root).Error; err != nil {
							return nil, err
						}
					}
					return &restoreMaintenance{database: conn}, nil
				}
				archive := writeBackupArchive(t, map[string]string{
					"Migrator.json":  "{\"id\":1,\"version_code\":74}\n",
					replacement.file: replacement.row + "\n",
				}, zip.Store)
				err := Restore(archive)
				if replacement.name == "unrelated" {
					var restored backupTestItem
					if err != nil || !entered {
						t.Fatalf("unrelated partial restore was rejected: %v", err)
					}
					if err := conn.First(&restored, 1).Error; err != nil || restored.Name != "restored" {
						t.Fatalf("unrelated row was not restored: %+v %v", restored, err)
					}
				} else {
					if !errors.Is(err, ErrArchiveUnsupported) || !strings.Contains(err.Error(), "sync_root_evidences") {
						t.Fatalf("missing root authority dependency was accepted: %v", err)
					}
					wantOutcome := "not_started"
					if stage == "after_maintenance" {
						wantOutcome = "rolled_back"
					}
					if entered != (stage == "after_maintenance") || GetRunningResult().RestoreOutcome != wantOutcome {
						t.Fatalf("dependency check ran at the wrong boundary: entered=%t result=%+v", entered, GetRunningResult())
					}
					var restoredAccount models.Account
					var restoredPath models.SyncPath
					var restoredFile models.SyncFile
					if err := conn.First(&restoredAccount, account.ID).Error; err != nil || !reflect.DeepEqual(restoredAccount, account) {
						t.Fatalf("rejected restore changed the account: %+v %v", restoredAccount, err)
					}
					if err := conn.First(&restoredPath, path.ID).Error; err != nil || !reflect.DeepEqual(restoredPath, path) {
						t.Fatalf("rejected restore changed the sync path: %+v %v", restoredPath, err)
					}
					if err := conn.First(&restoredFile, 12).Error; err != nil || restoredFile.FileId != "video" {
						t.Fatalf("rejected restore changed the ledger: %+v %v", restoredFile, err)
					}
				}
				var restoredRoot models.SyncRootEvidence
				var restoredConfig models.MediaServerConfig
				if err := conn.First(&restoredRoot, root.ID).Error; err != nil || !reflect.DeepEqual(restoredRoot, root) {
					t.Fatalf("partial restore changed root evidence: %+v %v", restoredRoot, err)
				}
				if err := conn.First(&restoredConfig, config.ID).Error; err != nil || restoredConfig.PathMappingsJSON != config.PathMappingsJSON {
					t.Fatalf("partial restore changed path mappings: %+v %v", restoredConfig, err)
				}
			})
		}
	}
}

func TestRestoreHistoricalFieldCompatibility(t *testing.T) {
	cases := []struct {
		name string
		run  func(*testing.T)
	}{
		{"preload_schema", func(t *testing.T) { runPreloadSchemaCompatibility(t, setupBackupTest) }},
		{"preload_unknown_shapes", runPreloadCompatibilityRejectsUnknownShapes},
		{"sync_duration", func(t *testing.T) { runSyncDurationBackupCompatibility(t, setupBackupTest) }},
		{"strm_remote_paths", runStrmRemotePathsBackupCompatibility},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.run)
	}
}

func seedMergedPreloadCompatibilityDatabase(t *testing.T, conn *gorm.DB) {
	t.Helper()
	models.AllTables = []any{&models.Settings{}, &models.Migrator{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	if err := conn.Where("1 = 1").Delete(&models.Migrator{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.Migrator{BaseModel: models.BaseModel{ID: 1}, SchemaVersion: models.MaxVersionCode}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.Settings{BaseModel: models.BaseModel{ID: 1}, StrmPreloadEnabled: 1, LocalProxy: 1, MultiPlaybackEnabled: 1, StrmBaseUrl: "http://source.invalid"}).Error; err != nil {
		t.Fatal(err)
	}
}

func mergedPreloadCompatibilityBackupDirectory(t *testing.T, conn *gorm.DB, version int) (string, *logicalManifest) {
	t.Helper()
	return writeHistoricalV74LogicalDir(t, conn, version, map[string][]map[string]any{
		"settings": {{
			"id":                     int64(1),
			"strm_preload_enabled":   int64(1),
			"local_proxy":            int64(1),
			"multi_playback_enabled": int64(1),
			"strm_base_url":          "http://source.invalid",
			"exclude_name_regex":     "[]",
		}},
	})
}

func runPreloadSchemaCompatibility(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()
	for _, format := range []string{"logical67", "logical68", "logical69", "logical70", "legacy66", "legacy67", "legacy68", "legacy69", "legacy70"} {
		for _, fail := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/rollback_%t", format, fail), func(t *testing.T) {
				conn := setup(t)
				seedMergedPreloadCompatibilityDatabase(t, conn)
				var version int
				if _, err := fmt.Sscanf(strings.TrimPrefix(strings.TrimPrefix(format, "logical"), "legacy"), "%d", &version); err != nil {
					t.Fatal(err)
				}
				want := 0
				if version == 70 {
					want = 1
				}
				var archive string
				if strings.HasPrefix(format, "logical") {
					dir, _ := mergedPreloadCompatibilityBackupDirectory(t, conn, version)
					archive = filepath.Join(t.TempDir(), "preload.zip")
					if err := helpers.ZipDir(dir, archive); err != nil {
						t.Fatal(err)
					}
				} else {
					field := ""
					if version == 70 {
						field = `,"strm_preload_enabled":1`
					}
					archive = writeBackupArchive(t, map[string]string{
						"Migrator.json": fmt.Sprintf("{\"id\":1,\"version_code\":%d}\n", version),
						"Settings.json": `{"id":1,"local_proxy":1,"multi_playback_enabled":1,"strm_base_url":"http://source.invalid"` + field + "}\n",
					}, zip.Deflate)
				}
				target := 1 - want
				if err := conn.Model(&models.Settings{}).Where("id = ?", 1).Updates(map[string]any{"strm_preload_enabled": target, "local_proxy_enabled": 0, "strm_base_url": "http://target.invalid"}).Error; err != nil {
					t.Fatal(err)
				}
				failure := errors.New("test preload restore failure")
				if fail {
					if err := conn.Callback().Create().Before("gorm:create").Register("test:preload_restore", func(tx *gorm.DB) {
						if tx.Statement.Table == "settings" {
							tx.AddError(failure)
						}
					}); err != nil {
						t.Fatal(err)
					}
				}
				err := Restore(archive)
				var stored models.Settings
				if readErr := conn.First(&stored).Error; readErr != nil {
					t.Fatal(readErr)
				}
				if fail {
					if !errors.Is(err, failure) || GetRunningResult().RestoreOutcome != "rolled_back" || stored.StrmPreloadEnabled != target || stored.StrmBaseUrl != "http://target.invalid" || stored.LocalProxy != 0 {
						t.Fatalf("失败恢复没有完整回滚：settings=%+v err=%v result=%+v", stored, err, GetRunningResult())
					}
				} else if err != nil || stored.StrmPreloadEnabled != want || stored.StrmBaseUrl != "http://source.invalid" || stored.LocalProxy != 1 || stored.MultiPlaybackEnabled != 1 {
					t.Fatalf("旧备份默认值 / 新备份往返不符：settings=%+v err=%v", stored, err)
				}
				var gotVersion models.Migrator
				if err := conn.First(&gotVersion).Error; err != nil || gotVersion.SchemaVersion != models.MaxVersionCode {
					t.Fatalf("恢复版本不符：%+v %v", gotVersion, err)
				}
			})
		}
	}
}

func runPreloadCompatibilityRejectsUnknownShapes(t *testing.T) {
	t.Helper()
	for _, scenario := range []string{"unknown_version", "future_column", "missing_old_column", "new_schema_old_shape"} {
		t.Run(scenario, func(t *testing.T) {
			conn := setupBackupTest(t)
			seedMergedPreloadCompatibilityDatabase(t, conn)
			dir, manifest := mergedPreloadCompatibilityBackupDirectory(t, conn, 69)
			switch scenario {
			case "unknown_version":
				manifest.SchemaVersion = models.MaxVersionCode + 1
			case "new_schema_old_shape":
				manifest.SchemaVersion = 70
			default:
				for i := range manifest.Tables {
					if manifest.Tables[i].Name == "settings" {
						if scenario == "future_column" {
							manifest.Tables[i].Columns = append(manifest.Tables[i].Columns, logicalColumn{Name: "strm_preload_enabled", Type: "integer", Bits: 64})
						} else {
							manifest.Tables[i].Columns = manifest.Tables[i].Columns[1:]
						}
					}
				}
			}
			writeCompatibilityManifest(t, dir, manifest)
			if _, err := prepareRestorePlan(dir, conn); !errors.Is(err, ErrArchiveInvalid) && !errors.Is(err, ErrArchiveUnsupported) {
				t.Fatalf("未知清单被接受：%v", err)
			}
		})
	}
}

func runSyncDurationBackupCompatibility(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()
	for _, format := range []string{"legacy71", "logical71", "logical72"} {
		t.Run(format, func(t *testing.T) {
			conn := setup(t)
			models.AllTables = []any{&models.Migrator{}, &models.Sync{}}
			if err := conn.AutoMigrate(models.AllTables...); err != nil {
				t.Fatal(err)
			}
			if err := conn.Where("1 = 1").Delete(&models.Migrator{}).Error; err != nil {
				t.Fatal(err)
			}
			if err := conn.Create(&models.Migrator{SchemaVersion: models.MaxVersionCode}).Error; err != nil {
				t.Fatal(err)
			}
			net, local, generation, total := int64(123), int64(0), int64(234), int64(345)
			if err := conn.Create(&models.Sync{BaseModel: models.BaseModel{ID: 1, CreatedAt: 100}, Status: models.SyncStatusCompleted, FinishAt: 101,
				NetFileDurationMs: &net, LocalFileDurationMs: &local, GenerationDurationMs: &generation, TotalDurationMs: &total}).Error; err != nil {
				t.Fatal(err)
			}
			var archive string
			if format == "legacy71" {
				archive = writeBackupArchive(t, map[string]string{
					"Migrator.json": "{\"id\":1,\"version_code\":71}\n",
					"Sync.json":     "{\"id\":1,\"created_at\":100,\"finish_at\":101,\"status\":2}\n",
				}, zip.Deflate)
			} else {
				var dir string
				if format == "logical71" {
					dir, _ = writeHistoricalV74LogicalDir(t, conn, 71, map[string][]map[string]any{
						"syncs": {{
							"id": int64(1), "created_at": int64(100), "finish_at": int64(101),
							"status":        int64(models.SyncStatusCompleted),
							"ledger_status": nil, "ledger_finished_at": nil, "scan_result": nil,
						}},
					})
				} else {
					dir = t.TempDir()
					if err := writeLogicalBackup(conn, dir, nil); err != nil {
						t.Fatal(err)
					}
				}
				archive = filepath.Join(t.TempDir(), "sync.zip")
				if err := helpers.ZipDir(dir, archive); err != nil {
					t.Fatal(err)
				}
			}
			if err := Restore(archive); err != nil {
				t.Fatal(err)
			}
			var got models.Sync
			if err := conn.First(&got, 1).Error; err != nil {
				t.Fatal(err)
			}
			wantCreatedAt, wantFinishAt := int64(100), int64(101)
			if format != "logical72" {
				wantCreatedAt, wantFinishAt = 100000, 101000
			}
			if got.CreatedAt != wantCreatedAt || got.FinishAt != wantFinishAt || got.Status != models.SyncStatusCompleted {
				t.Fatalf("恢复改写任务时间或结果：%+v", got)
			}
			if format == "logical72" {
				if got.NetFileDurationMs == nil || *got.NetFileDurationMs != 123 || got.LocalFileDurationMs == nil || *got.LocalFileDurationMs != 0 || got.GenerationDurationMs == nil || *got.GenerationDurationMs != 234 || got.TotalDurationMs == nil || *got.TotalDurationMs != 345 {
					t.Fatalf("备份丢失毫秒精度或零值：%+v", got)
				}
			} else if got.NetFileDurationMs != nil || got.LocalFileDurationMs != nil || got.GenerationDurationMs != nil || got.TotalDurationMs != nil {
				t.Fatalf("旧备份补造了毫秒精度：%+v", got)
			}
			var version models.Migrator
			if err := conn.First(&version).Error; err != nil || version.SchemaVersion != models.MaxVersionCode {
				t.Fatalf("恢复版本未更新：%+v %v", version, err)
			}
		})
	}
}

func runStrmRemotePathsBackupCompatibility(t *testing.T) {
	t.Helper()
	conn := setupBackupTest(t)
	models.AllTables = []any{&models.Migrator{}, &models.StrmGenerationTask{}, &models.SyncPath{}}
	if err := conn.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	archive := writeBackupArchive(t, map[string]string{
		"Migrator.json":           `{"id":1,"version_code":72}`,
		"StrmGenerationTask.json": `{"id":1,"file_id":"original","status":"pending"}`,
		"SyncPath.json":           `{"id":1,"source_type":"115","base_cid":"root","remote_path":"Media/Movies"}`,
	}, zip.Deflate)
	if err := Restore(archive); err != nil {
		t.Fatal(err)
	}
	var task models.StrmGenerationTask
	if err := conn.First(&task, 1).Error; err != nil || task.RemotePathsStr != "" {
		t.Fatalf("旧任务恢复失败：%+v %v", task, err)
	}
	var root models.SyncPath
	if err := conn.First(&root, 1).Error; err != nil || root.RootPathsStr != "" {
		t.Fatalf("旧根配置恢复失败：%+v %v", root, err)
	}
	parts := []cloudtypes.PathSegment{{FileId: "root", Name: "Media/Movies"}}
	if err := root.Set115RootPaths(parts); err != nil {
		t.Fatal(err)
	}
	if err := conn.Save(&root).Error; err != nil {
		t.Fatal(err)
	}
	const paths = `[{"file_id":"parent","name":"A/B"}]`
	if err := conn.Model(&task).UpdateColumn("remote_paths_json", paths).Error; err != nil {
		t.Fatal(err)
	}
	archive = logicalArchiveForRestore(t, conn)
	if err := Restore(archive); err != nil {
		t.Fatal(err)
	}
	if err := conn.First(&task, 1).Error; err != nil || task.RemotePathsStr != paths || task.FileId != "original" {
		t.Fatalf("新备份丢失原始组件：%+v %v", task, err)
	}
	if err := conn.First(&root, 1).Error; err != nil || !models.Same115RootNames(root.RootPathParts, parts) || root.RootLocalPath != "Media／Movies" {
		t.Fatalf("新备份丢失根组件：%+v %v", root, err)
	}
	var version models.Migrator
	if err := conn.First(&version).Error; err != nil || version.SchemaVersion != models.MaxVersionCode {
		t.Fatalf("恢复版本未推进：%+v %v", version, err)
	}
}

func TestSchemaCompatibilityStripsLegacyLocalMediaRoot(t *testing.T) {
	t.Run("logical v75 backup strips stale local_media_root", func(t *testing.T) {
		conn := setupBackupTest(t)
		models.AllTables = []any{&models.Migrator{}, &models.MediaServerConfig{}}
		if err := conn.AutoMigrate(models.AllTables...); err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&models.MediaServerConfig{
			BaseModel:         models.BaseModel{ID: 1},
			MediaServerType:   models.MediaServerEmby,
			ServerURL:         "http://emby.local:8096",
			APIKey:            "emby-key",
			SelectedLibraries: "[]",
			PathMappingsJSON:  "[]",
			ProxyOptionsJSON:  `{"insecure_skip_verify":true,"images_original":true,"images_quality":85,"download_strategy":"origin","proxy_error_strategy":"reject","resort_random_items":false,"cache_enable":true,"cache_expired":"12h","local_media_root":"/media"}`,
			CustomAssetsJSON:  "[]",
		}).Error; err != nil {
			t.Fatal(err)
		}

		archive := logicalArchiveForRestore(t, conn)
		if err := Restore(archive); err != nil {
			t.Fatalf("Restore() failed: %v", err)
		}

		var restored models.MediaServerConfig
		if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&restored).Error; err != nil {
			t.Fatal(err)
		}
		if strings.Contains(restored.ProxyOptionsJSON, "local_media_root") {
			t.Fatalf("restored proxy_options_json still contains local_media_root: %s", restored.ProxyOptionsJSON)
		}
		opts, err := restored.GetProxyOptions()
		if err != nil {
			t.Fatalf("GetProxyOptions() failed: %v", err)
		}
		want := models.EmbyProxyOptions{
			InsecureSkipVerify: true,
			ImagesOriginal:     true,
			ImagesQuality:      85,
			DownloadStrategy:   "origin",
			ProxyErrorStrategy: "reject",
			ResortRandomItems:  false,
			CacheEnable:        true,
			CacheExpired:       "12h",
		}
		if opts != want {
			t.Fatalf("restored proxy options = %+v, want %+v", opts, want)
		}
	})

	t.Run("v74 partial restore strips stale local_media_root on preserved row", func(t *testing.T) {
		conn := setupBackupTest(t)
		models.AllTables = []any{&models.Migrator{}, &models.MediaServerConfig{}}
		if err := conn.AutoMigrate(models.AllTables...); err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&models.MediaServerConfig{
			BaseModel:         models.BaseModel{ID: 1},
			MediaServerType:   models.MediaServerEmby,
			ServerURL:         "http://emby.target:8096",
			APIKey:            "target-key",
			SelectedLibraries: "[]",
			PathMappingsJSON:  "[]",
			ProxyOptionsJSON:  `{"images_quality":90,"cache_enable":true,"local_media_root":"/srv/media"}`,
			CustomAssetsJSON:  "[]",
		}).Error; err != nil {
			t.Fatal(err)
		}

		archive := writeBackupArchive(t, map[string]string{
			"Migrator.json":       "{\"id\":1,\"version_code\":74}\n",
			"JellyfinConfig.json": "{\"id\":1,\"enabled\":true,\"jellyfin_url\":\"http://jf.local:8096\",\"jellyfin_api_key\":\"jf-key\"}\n",
		}, zip.Deflate)
		if err := Restore(archive); err != nil {
			t.Fatalf("Restore() failed: %v", err)
		}

		var restoredEmby models.MediaServerConfig
		if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&restoredEmby).Error; err != nil {
			t.Fatal(err)
		}
		if strings.Contains(restoredEmby.ProxyOptionsJSON, "local_media_root") {
			t.Fatalf("preserved Emby proxy_options_json still contains local_media_root: %s", restoredEmby.ProxyOptionsJSON)
		}
		opts, err := restoredEmby.GetProxyOptions()
		if err != nil || opts.ImagesQuality != 90 || !opts.CacheEnable {
			t.Fatalf("preserved Emby proxy options mismatch: %+v err=%v", opts, err)
		}
	})
}
