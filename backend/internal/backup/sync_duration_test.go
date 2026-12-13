package backup

import (
	"archive/zip"
	"path/filepath"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestSyncDurationBackupCompatibility(t *testing.T) {
	testSyncDurationBackupCompatibility(t, setupBackupTest)
}

func testSyncDurationBackupCompatibility(t *testing.T, setup func(*testing.T) *gorm.DB) {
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
