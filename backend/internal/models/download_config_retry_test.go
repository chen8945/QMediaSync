package models

import (
	"errors"
	"slices"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
)

func TestDownloadRetryPropagatesConfigReadError(t *testing.T) {
	setupMediaDownloadTestDB(t)
	wantErr := errors.New("temporary configuration query failure")
	const callback = "test:retry_config_error_result"
	if err := db.Db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "media_server_configs" && slices.Contains(tx.Statement.Vars, any(MediaServerJellyfin)) {
			tx.AddError(wantErr)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Db.Callback().Query().Remove(callback) })
	if err := RetryFailedDownloadTasks(DefaultQueueRetryMax); !errors.Is(err, wantErr) {
		t.Fatalf("configuration query error was swallowed: %v", err)
	}
}

func TestDownloadRetryKeepsUnconfiguredAndDisabledSourcesPaused(t *testing.T) {
	for _, state := range []string{"missing", "disabled", "incomplete"} {
		t.Run(state, func(t *testing.T) {
			setupMediaDownloadTestDB(t)
			if state != "missing" {
				for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
					config := saveMediaDownloadConfig(t, kind, "http://media.invalid", "key")
					updates := map[string]any{"enabled": false}
					if state == "incomplete" {
						updates = map[string]any{"api_key": ""}
					}
					if err := db.Db.Table("media_server_configs").Where("id = ?", config.ID).Updates(updates).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
				task := DbDownloadTask{Source: DownloadSource(kind + "_media"), SourceType: SourceType(kind + "_media"), MediaServerID: "original", MediaServerItemId: mediaDownloadTestItem, Status: DownloadStatusFailed}
				if err := createDownloadTaskWithDB(db.Db, &task); err != nil {
					t.Fatal(err)
				}
			}
			ordinary := DbDownloadTask{Source: DownloadSourceLocalFile, SourceType: SourceTypeLocal, LocalSourcePath: "/synthetic/source", LocalFullPath: "/synthetic/target", Status: DownloadStatusFailed}
			if err := createDownloadTaskWithDB(db.Db, &ordinary); err != nil {
				t.Fatal(err)
			}
			if err := RetryFailedDownloadTasks(DefaultQueueRetryMax); err != nil {
				t.Fatalf("unconfigured or paused product blocked ordinary downloads: %v", err)
			}
			if pending := GetPendingDownloadTasks(10); len(pending) != 1 || pending[0].ID != ordinary.ID {
				t.Fatalf("unexpected runnable tasks: %+v", pending)
			}
			var paused []DbDownloadTask
			if err := db.Db.Where("source IN ?", []DownloadSource{DownloadSourceEmbyMedia, DownloadSourceJellyfinMedia}).Find(&paused).Error; err != nil {
				t.Fatal(err)
			}
			for _, task := range paused {
				if task.Status != DownloadStatusFailed || task.RetryCount != 0 {
					t.Fatalf("paused extraction consumed retry: %+v", task)
				}
			}
		})
	}
}
