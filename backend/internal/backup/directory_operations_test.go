package backup

import (
	"path/filepath"
	"slices"
	"testing"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestRestoreClearsLocalDirectoryOperations(t *testing.T) {
	connection := setupBackupTest(t)
	models.AllTables = []any{&models.Migrator{}, &backupTestItem{}, &models.DirectoryOperation{}}
	if err := connection.AutoMigrate(models.AllTables...); err != nil {
		t.Fatal(err)
	}
	operation := &models.DirectoryOperation{Kind: "sync_delete", ResourceKey: "sync:1", TargetID: 1, KeyHash: "fixture", Status: "pending", Payload: `{"id":1}`}
	if err := connection.Create(operation).Error; err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	if err := writeLogicalBackup(connection, directory, nil); err != nil {
		t.Fatal(err)
	}
	manifest, err := prepareLogicalBackup(directory, connection)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(manifest.Tables, func(table logicalTable) bool { return table.Name == "directory_operations" }) {
		t.Fatal("本机待办不应复制到备份")
	}
	archive := filepath.Join(t.TempDir(), "directory-operations.zip")
	if err := helpers.ZipDir(directory, archive); err != nil {
		t.Fatal(err)
	}
	if err := Restore(archive); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := connection.Model(&models.DirectoryOperation{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("恢复后仍有旧操作：%d %v", count, err)
	}
}
