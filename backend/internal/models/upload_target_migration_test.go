package models

import (
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
)

func Test115UploadTargetMigrationSQLite(t *testing.T) {
	reopen := setupFreshInitializationSQLite(t)
	test115UploadTargetMigration(t, db.Db, reopen)
}

func test115UploadTargetMigration(t *testing.T, conn *gorm.DB, reopen func() *gorm.DB) {
	t.Helper()
	if err := Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := conn.Migrator().DropIndex(&DbUploadTask{}, activeUploadTaskUniqueIndexName); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(`CREATE UNIQUE INDEX idx_db_upload_tasks_active_target
		ON db_upload_tasks (source, source_type, account_id, remote_full_path)
		WHERE remote_full_path IS NOT NULL AND remote_full_path <> '' AND status IN (0, 1, 5, 6)`).Error; err != nil {
		t.Fatal(err)
	}
	for model, column := range map[any]string{&SyncPath{}: "RootPathsStr", &StrmGenerationTask{}: "RemotePathsStr"} {
		if err := conn.Migrator().DropColumn(model, column); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Model(&Migrator{}).Where("id = ?", 1).UpdateColumn("version_code", 72).Error; err != nil {
		t.Fatal(err)
	}
	pending := &DbUploadTask{Source: UploadSourceStrm, SourceType: SourceType115, AccountId: 1, RemotePathId: "1", FileName: "A/B.nfo",
		RemoteFullPath: "/Media/A/B.nfo", Status: UploadStatusPending}
	uploading := &DbUploadTask{Source: UploadSourceStrm, SourceType: SourceType115, AccountId: 1, RemotePathId: "1", FileName: "A/B.nfo",
		RemoteFullPath: "/RenamedMedia/A/B.nfo", Status: UploadStatusUploading}
	if err := conn.Create([]*DbUploadTask{pending, uploading}).Error; err != nil {
		t.Fatal(err)
	}
	remove, reached, _ := failFreshInitialization(t, conn, freshInitializationFailure{name: "upload_target_version", operation: "update", model: &Migrator{}})
	if err := Migrate(); err == nil || !*reached {
		t.Fatalf("版本写入故障未传播：reached=%t err=%v", *reached, err)
	}
	remove()
	assertEmbyMigrationVersion(t, conn, 72)
	if err := conn.First(pending, pending.ID).Error; err != nil || pending.Status != UploadStatusPending {
		t.Fatalf("迁移失败没有回滚任务去重：%+v %v", pending, err)
	}
	conn = reopen()
	for range 2 {
		if err := Migrate(); err != nil {
			t.Fatal(err)
		}
	}
	assertEmbyMigrationVersion(t, conn, MaxVersionCode)
	if err := conn.First(pending, pending.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.First(uploading, uploading.ID).Error; err != nil {
		t.Fatal(err)
	}
	if pending.Status != UploadStatusCancelled || uploading.Status != UploadStatusUploading || uploading.RemoteFullPath != "/RenamedMedia/A/B.nfo" {
		t.Fatalf("迁移未按真实目标保留进度最高任务：pending=%+v uploading=%+v", pending, uploading)
	}
	if !conn.Migrator().HasColumn(&SyncPath{}, "RootPathsStr") || !conn.Migrator().HasColumn(&StrmGenerationTask{}, "RemotePathsStr") {
		t.Fatal("迁移未恢复原始组件列")
	}
	if err := createUploadTaskWithDB(conn, &DbUploadTask{Source: UploadSourceStrm, SourceType: SourceType115, AccountId: 1, RemotePathId: "2", FileName: "B.nfo",
		RemoteFullPath: uploading.RemoteFullPath, Status: UploadStatusPending}); err != nil {
		t.Fatalf("升级后仍按拼平路径误拒绝独立任务：%v", err)
	}
}
