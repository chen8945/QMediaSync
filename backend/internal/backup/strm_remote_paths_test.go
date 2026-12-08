package backup

import (
	"archive/zip"
	"testing"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/models"
)

func TestStrmRemotePathsBackupCompatibility(t *testing.T) {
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
