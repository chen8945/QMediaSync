//go:build integration

package models

import (
	"testing"

	"qmediasync/internal/helpers"
)

func TestOrphanSyncLogCleanupPostgres(t *testing.T) {
	conn, _ := setupEmbySnapshotPostgres(t)
	if err := conn.AutoMigrate(&Sync{}); err != nil {
		t.Fatal(err)
	}
	oldDir, oldConfig := helpers.ConfigDir, helpers.GlobalConfig
	defer func() { helpers.ConfigDir = oldDir; helpers.GlobalConfig = oldConfig }()
	helpers.ConfigDir = t.TempDir()
	helpers.GlobalConfig = *helpers.MakeDefaultConfig()
	seedOrphanSyncLogs(t)
	assertOrphanSyncCleanup(t)
}
