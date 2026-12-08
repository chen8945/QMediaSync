//go:build integration

package models

import (
	"testing"

	"qmediasync/internal/db"
)

func TestDownloadQueueRetriesAndClaimsPostgres(t *testing.T) {
	setupEmbySnapshotPostgres(t)
	if err := db.Db.AutoMigrate(&DbDownloadTask{}, &MediaServerConfig{}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
		cfg := saveMediaDownloadConfig(t, kind, "http://media.invalid", "key")
		if err := AddDownloadTaskFromMediaLibrary(cfg, "shared-server", mediaDownloadTestItem, "movie"); err != nil {
			t.Fatal(err)
		}
	}
	pending := GetPendingDownloadTasks(10)
	if len(pending) != 2 {
		t.Fatalf("待下载任务数 = %d，期望 2", len(pending))
	}
	for _, task := range pending {
		if !ClaimPendingDownloadTask(t.Context(), task) {
			t.Fatalf("首次抢占下载任务 %d 失败", task.ID)
		}
		if ClaimPendingDownloadTask(t.Context(), task) {
			t.Fatalf("重复抢占下载任务 %d 不应成功", task.ID)
		}
	}
}
