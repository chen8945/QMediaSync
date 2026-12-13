package backup

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestRestoreFnosProxyCompatibility(t *testing.T) {
	testRestoreFnosProxyCompatibility(t, setupBackupTest)
}

func TestFnosProxyBackupExtraColumns(t *testing.T) {
	testFnosProxyBackupExtraColumns(t, setupBackupTest)
}

func testFnosProxyBackupExtraColumns(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()
	conn := setup(t)
	seedSchemaCompatibilityDatabase(t, conn)
	models.AllTables = []any{&models.FnosProxyConfig{}, &models.Migrator{}}
	if err := conn.AutoMigrate(&models.FnosProxyConfig{}); err != nil {
		t.Fatal(err)
	}
	localRoot := t.TempDir()
	pathMappingsJSON := fmt.Sprintf(`[{"fnos_root":"/fnos","local_root":%q}]`, localRoot)

	// 验证携带历史退休列排除项的 v74 fnos_proxy_config 归档能无损恢复到 v75 fnos_proxy_configs。
	dir, manifest := writeHistoricalV74LogicalDir(t, conn, 74, map[string][]map[string]any{
		"fnos_proxy_config": {{
			"id": int64(1), "enabled": true, "fnos_url": "http://fnos.invalid:8005",
			"path_mappings_json": pathMappingsJSON,
		}},
	})
	for _, name := range []string{"listen_port", "https_enabled", "https_port"} {
		if !slices.ContainsFunc(manifest.Excluded, func(item logicalExclusion) bool {
			return item.Name == "fnos_proxy_config" && item.Column == name
		}) {
			t.Fatalf("missing v74 exclusion for obsolete column %s", name)
		}
		for _, table := range manifest.Tables {
			if table.Name == "fnos_proxy_config" && slices.ContainsFunc(table.Columns, func(column logicalColumn) bool { return column.Name == name }) {
				t.Fatalf("obsolete column exported as business data: %s", name)
			}
		}
	}
	archive := filepath.Join(t.TempDir(), "extra-columns.zip")
	if err := helpers.ZipDir(dir, archive); err != nil {
		t.Fatal(err)
	}
	if err := Restore(archive); err != nil {
		t.Fatal(err)
	}
	if conn.Dialector.Name() == "postgres" {
		// 恢复后正式进程要求重启；新连接避免继续使用旧表结构的查询计划。
		pool, err := conn.DB()
		if err != nil {
			t.Fatal(err)
		}
		pool.SetMaxIdleConns(0)
		pool.SetMaxIdleConns(1)
	}
	config, err := models.ReadFnosProxyConfig(context.Background())
	if err != nil || !config.Enabled || config.FnosURL != "http://fnos.invalid:8005" || len(config.PathMappings) != 1 {
		t.Fatalf("backup lost active configuration: %+v %v", config, err)
	}
	// v75 实时表不允许存在任何未注册列。
	if err := conn.Exec("ALTER TABLE fnos_proxy_configs ADD COLUMN unknown_test_column INTEGER").Error; err != nil {
		t.Fatal(err)
	}
	if err := writeLogicalBackup(conn, t.TempDir(), nil); err == nil {
		t.Fatal("unknown columns must still be rejected")
	}
}

func TestFnosProxyHistoricalExclusionsStayStrict(t *testing.T) {
	for _, version := range []int{67, 68} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			conn := setupBackupTest(t)
			seedSchemaCompatibilityDatabase(t, conn)
			models.AllTables = append(models.AllTables, &models.FnosProxyConfig{})
			if err := conn.AutoMigrate(&models.FnosProxyConfig{}); err != nil {
				t.Fatal(err)
			}
			dir := fnosCompatibilityBackupDirectory(t, conn, version)
			manifest, err := prepareLogicalBackup(dir, conn)
			if err != nil {
				t.Fatal(err)
			}
			manifest.Excluded = append(manifest.Excluded, logicalExclusion{
				Name: "fnos_proxy_config", Column: "listen_port", Reason: "retired column is no longer used by the application",
			})
			writeCompatibilityManifest(t, dir, manifest)
			if _, err := prepareLogicalBackup(dir, conn); !errors.Is(err, ErrArchiveInvalid) {
				t.Fatalf("historical schema must not accept exclusions from a future table: %v", err)
			}
		})
	}
}

func testRestoreFnosProxyCompatibility(t *testing.T, setup func(*testing.T) *gorm.DB) {
	t.Helper()
	for _, format := range []string{"logical69", "logical69_disabled", "logical68", "logical67", "legacy68", "legacy67", "legacy66"} {
		for _, fail := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/rollback_%t", format, fail), func(t *testing.T) {
				conn := setup(t)
				seedSchemaCompatibilityDatabase(t, conn)
				models.AllTables = append(models.AllTables, &models.FnosProxyConfig{})
				if err := conn.AutoMigrate(&models.FnosProxyConfig{}); err != nil {
					t.Fatal(err)
				}
				source := models.FnosProxyConfig{
					Enabled: true, FnosURL: "http://source.invalid:8005",
					PathMappings: []models.FnosPathMapping{{FnosRoot: "/fnos", LocalRoot: t.TempDir()}},
				}
				if format == "logical69_disabled" {
					source = models.FnosProxyConfig{PathMappings: []models.FnosPathMapping{}}
				}
				if err := models.SaveFnosProxyConfig(context.Background(), source); err != nil {
					t.Fatal(err)
				}
				var archive string
				if strings.HasPrefix(format, "logical") {
					version := 69
					if format == "logical68" {
						version = 68
					} else if format == "logical67" {
						version = 67
					}
					dir := fnosCompatibilityBackupDirectory(t, conn, version)
					archive = filepath.Join(t.TempDir(), "fnos.zip")
					if err := helpers.ZipDir(dir, archive); err != nil {
						t.Fatal(err)
					}
				} else {
					archive = writeBackupArchive(t, map[string]string{
						"Migrator.json": fmt.Sprintf("{\"id\":1,\"version_code\":%s}\n", strings.TrimPrefix(format, "legacy")),
					}, zip.Deflate)
				}
				target := source
				target.FnosURL = "http://target.invalid:8005"
				target.Enabled = true
				if err := models.SaveFnosProxyConfig(context.Background(), target); err != nil {
					t.Fatal(err)
				}
				injected := errors.New("injected restore table creation failure")
				if fail {
					if err := conn.Callback().Raw().Before("gorm:raw").Register("test:fnos_restore_index", func(tx *gorm.DB) {
						if strings.Contains(tx.Statement.SQL.String(), "CREATE TABLE") && strings.Contains(tx.Statement.SQL.String(), "fnos_proxy_configs") {
							tx.AddError(injected)
						}
					}); err != nil {
						t.Fatal(err)
					}
				}
				err := Restore(archive)
				if fail {
					if !errors.Is(err, injected) || GetRunningResult().RestoreOutcome != "rolled_back" {
						t.Fatalf("restore must roll back: %v %+v", err, GetRunningResult())
					}
				} else if err != nil {
					t.Fatal(err)
				}
				got, readErr := models.ReadFnosProxyConfig(context.Background())
				if readErr != nil {
					t.Fatal(readErr)
				}
				if fail {
					if got.FnosURL != target.FnosURL || !got.Enabled {
						t.Fatalf("failed restore lost target config: %+v", got)
					}
				} else if strings.HasPrefix(format, "logical69") {
					if got.FnosURL != source.FnosURL || got.Enabled != source.Enabled || !reflect.DeepEqual(got.PathMappings, source.PathMappings) {
						t.Fatalf("current backup lost configuration or hidden JSON: %+v", got)
					}
				} else if got.ID != 0 || got.Enabled || len(got.PathMappings) != 0 {
					t.Fatalf("old backup retained target FNOS config: %+v", got)
				}
				var version models.Migrator
				if err := conn.First(&version).Error; err != nil || version.SchemaVersion != models.MaxVersionCode {
					t.Fatalf("version mismatch: %+v %v", version, err)
				}
			})
		}
	}
}

// fnosCompatibilityBackupDirectory 构造对应历史版本的真实逻辑备份目录。
func fnosCompatibilityBackupDirectory(t *testing.T, conn *gorm.DB, version int) string {
	t.Helper()
	if version == models.MaxVersionCode {
		dir := t.TempDir()
		if err := writeLogicalBackup(conn, dir, nil); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	rows := map[string][]map[string]any{
		"emby_config": {{
			"id": int64(1), "emby_url": "http://source.invalid", "last_sync_time": int64(0),
			"sync_cron": "0 * * * *", "sync_mode": models.EmbySyncModeIdle, "selected_libraries": "[]",
			"sync_all_libraries": int64(1), "enable_auth": int64(1), "enable_daily_first_full_sync": int64(1),
			"path_mappings_json": `[{"emby_root":"/emby","local_root":"/strm","sync_path_id":7}]`,
		}},
		"sync_files": {{
			"id": int64(12), "sync_path_id": int64(7), "file_id": "video", "path": "/media",
		}},
	}
	if version >= 68 {
		rows["sync_root_evidences"] = []map[string]any{{
			"id": int64(11), "sync_path_id": int64(7), "source_type": string(models.SourceType115),
			"account_id": int64(3), "account_identity": "account-3", "root_file_id": "42", "root_path": "/media",
			"ancestors_json": `[{"file_id":"0","path":"/"},{"file_id":"42","parent_id":"0","path":"/media"}]`,
			"observed_at":    int64(100), "invalidated_at": int64(110),
		}}
	}
	if version >= 69 {
		var stored models.FnosProxyConfig
		if err := conn.First(&stored).Error; err == nil {
			rows["fnos_proxy_config"] = []map[string]any{{
				"id": int64(stored.ID), "created_at": stored.CreatedAt / 1000, "updated_at": stored.UpdatedAt / 1000,
				"enabled": stored.Enabled, "fnos_url": stored.FnosURL, "path_mappings_json": stored.PathMappingsJSON,
			}}
		}
	}
	dir, _ := writeHistoricalV74LogicalDir(t, conn, version, rows)
	return dir
}
