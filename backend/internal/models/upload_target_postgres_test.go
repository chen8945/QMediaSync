//go:build integration

package models

import (
	"testing"

	"gorm.io/gorm"
)

func Test115UploadTargetIdentityPostgres(t *testing.T) {
	conn, _ := setupEmbySnapshotPostgres(t)
	if err := conn.AutoMigrate(&DbUploadTask{}); err != nil {
		t.Fatal(err)
	}
	test115UploadTargetIdentity(t)
}

func Test115UploadTargetMigrationPostgres(t *testing.T) {
	conn, schema := setupEmbySnapshotPostgres(t)
	test115UploadTargetMigration(t, conn, func() *gorm.DB {
		return reopenEmbyWebhookPostgres(t, conn, schema)
	})
}
