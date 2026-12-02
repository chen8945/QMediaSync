package models

import (
	"os"
	"testing"

	"qmediasync/internal/db"
)

func TestOrphanSyncLogRetriesBlockedDeletion(t *testing.T) {
	setupSyncDeleteTestDB(t)
	seedOrphanSyncLogs(t)
	path := SyncLogFullPath(101)
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := DeleteSyncRecordById(101); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Db.Model(&Sync{}).Where("id = ?", 101).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("record not deleted: %d %v", count, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("fixture did not block deletion", err)
	}
	reader.Close()
	ClearExpiredSyncRecords(7)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("orphan not retried: %v", err)
	}
}
