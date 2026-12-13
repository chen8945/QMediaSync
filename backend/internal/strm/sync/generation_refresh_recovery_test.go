package syncstrm

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func TestLegacyStrmParentRefreshFinalizes(t *testing.T) {
	account, sp := setupStrmGenerationServiceTestDB(t)
	testLegacyStrmParentRefreshFinalizes(t, account, sp)
}

func TestStrmRefreshHistoricalTypeBoundary(t *testing.T) {
	for _, kind := range []models.MediaServerType{"", models.MediaServerJellyfin, "invalid"} {
		data, err := json.Marshal([]models.EmbyRefreshTarget{{MediaServerType: kind, TargetType: models.EmbyRefreshTargetTypeLibrary}})
		if err != nil {
			t.Fatal(err)
		}
		task := &models.StrmGenerationTask{RefreshTargetsStr: string(data)}
		got := task.GetRefreshTargets()
		want := kind
		if kind == "" {
			want = models.MediaServerEmby
		}
		if len(got) != 1 || got[0].MediaServerType != want || task.RefreshTargetsStr != string(data) {
			t.Fatalf("historical type rewritten: kind=%q got=%+v raw=%s", kind, got, task.RefreshTargetsStr)
		}
	}
}

func TestStrmRefreshMetadataNoopDoesNotRequireOnlineServer(t *testing.T) {
	for _, state := range []string{"no match", "local exists", "active download", "new metadata"} {
		t.Run(state, func(t *testing.T) {
			account, sp := setupStrmGenerationServiceTestDB(t)
			service := newTestGenerationService(t, sp, account)
			build := service.buildSyncer
			service.buildSyncer = func(path *models.SyncPath, a *models.Account, config *SyncStrmConfig) (*SyncStrm, error) {
				syncer, err := build(path, a, config)
				if err != nil {
					return nil, err
				}
				if state != "no match" {
					syncer.SyncDriver = &fakeDirectoryScanDriver{filesByID: map[string][]*SyncFileCache{
						"root": {{FileId: "nfo-1", ParentId: "root", FileName: "movie.nfo", Path: "/remote", PickCode: "nfo-pick", SourceType: models.SourceType115}},
					}}
				}
				return syncer, nil
			}
			service.compareStrm = func(*SyncStrm, *SyncFileCache) int { return 1 }
			service.processStrmFile = func(*SyncStrm, *SyncFileCache) error { t.Fatal("unchanged STRM was rewritten"); return nil }
			unavailable := errors.New("media server offline")
			service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) { return nil, unavailable }
			service.requestEmbyRefreshTargets = func(uint, []models.EmbyRefreshTarget) error {
				t.Fatal("no new metadata should submit refresh")
				return nil
			}
			if state == "local exists" {
				p := filepath.Join(sp.LocalPath, "remote", "movie.nfo")
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("existing metadata"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if state == "active download" {
				if err := db.Db.Create(&models.DbDownloadTask{Source: models.DownloadSourceStrm, SourceType: models.SourceType115, AccountId: account.ID, SyncPathId: sp.ID, RemoteFileId: "nfo-1", Status: models.DownloadStatusPending}).Error; err != nil {
					t.Fatal(err)
				}
			}
			result, err := service.Generate(t.Context(), StrmGenerationInput{Task: &models.StrmGenerationTask{
				Source: models.StrmGenerationSourceWebhook, TaskType: models.StrmGenerationTaskTypeFile, SyncPathId: sp.ID, AccountId: account.ID,
				FileId: "video-1", ParentId: "root", Path: "/remote", FileName: "movie.mkv", PickCode: "video-pick", FileSize: 1024, Sha1: "sha", Mtime: 1, RefreshEmby: true, DownloadMeta: true,
			}})
			if state == "new metadata" {
				if !errors.Is(err, unavailable) {
					t.Fatalf("new metadata must keep refresh recoverable: result=%+v err=%v", result, err)
				}
			} else if err != nil || result == nil || result.NewMeta != 0 || result.Changed {
				t.Fatalf("metadata noop blocked by offline server: result=%+v err=%v", result, err)
			}
			var downloads, metadata int64
			if err := db.Db.Model(&models.DbDownloadTask{}).Count(&downloads).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Model(&models.SyncFile{}).Where("is_meta = ?", true).Count(&metadata).Error; err != nil {
				t.Fatal(err)
			}
			wantDownloads := int64(0)
			if state == "active download" {
				wantDownloads = 1
			}
			if downloads != wantDownloads || metadata != 0 {
				t.Fatalf("created metadata despite unresolved refresh: downloads=%d metadata=%d", downloads, metadata)
			}
		})
	}
}

func TestStrmRefreshFailurePreservesPersistenceErrorsAndNewerState(t *testing.T) {
	for _, fault := range []string{"save failure", "state changed", "cancelled submission"} {
		t.Run(fault, func(t *testing.T) {
			account, sp := setupStrmGenerationServiceTestDB(t)
			task, service, source := standaloneFinalizationFixture(t, account, sp)
			task.Source, task.RefreshEmby = models.StrmGenerationSourceWebhook, true
			if err := db.Db.Save(task).Error; err != nil {
				t.Fatal(err)
			}
			service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) {
				return []models.EmbyRefreshTarget{{MediaServerType: models.MediaServerEmby, ServerID: "original-server", TargetType: models.EmbyRefreshTargetTypeLibrary}}, nil
			}
			submitErr, saveErr := errors.New("refresh unavailable"), errors.New("cannot persist refresh")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			service.requestEmbyRefreshTargets = func(uint, []models.EmbyRefreshTarget) error {
				if fault == "state changed" {
					if err := db.Db.Model(task).Update("status", models.StrmGenerationStatusCancelled).Error; err != nil {
						t.Fatal(err)
					}
				}
				if fault == "cancelled submission" {
					cancel()
					return context.Canceled
				}
				return submitErr
			}
			if fault == "save failure" {
				if err := db.Db.Callback().Update().Before("gorm:update").Register("refresh:save-failure", func(tx *gorm.DB) {
					if updates, ok := tx.Statement.Dest.(map[string]any); ok && updates["refresh_targets_json"] != nil {
						tx.AddError(saveErr)
					}
				}); err != nil {
					t.Fatal(err)
				}
			}
			_, err := ProcessPendingStrmGenerationTasks(ctx, service, 1)
			if fault == "cancelled submission" {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancellation lost: %v", err)
				}
			} else if !errors.Is(err, submitErr) {
				t.Fatalf("submission failure lost: %v", err)
			}
			if fault == "save failure" && !errors.Is(err, saveErr) {
				t.Fatalf("save failure lost: %v", err)
			}
			if err := db.Db.First(task, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			want := models.StrmGenerationStatusRunning
			if fault == "state changed" {
				want = models.StrmGenerationStatusCancelled
			}
			if fault == "cancelled submission" {
				want = models.StrmGenerationStatusFinalizing
			}
			if task.Status != want {
				t.Fatalf("status=%s want=%s", task.Status, want)
			}
			if _, err := os.Stat(source); err != nil {
				t.Fatalf("source cleaned after failure: %v", err)
			}
		})
	}
}

func testLegacyStrmParentRefreshFinalizes(t *testing.T, account *models.Account, sp *models.SyncPath) {
	t.Helper()
	parent, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{Source: models.StrmGenerationSourceWebhook, TaskType: models.StrmGenerationTaskTypeBatchFiles, SyncPathId: sp.ID, AccountId: account.ID, RefreshEmby: true, TotalItems: 1, AcceptedItems: 1, ChangedItems: 1, Status: models.StrmGenerationStatusCompleted, RefreshTargetsStr: `[{"TargetType":"library","SyncPathID":1}]`})
	if err != nil {
		t.Fatal(err)
	}
	child, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{Source: models.StrmGenerationSourceWebhook, TaskType: models.StrmGenerationTaskTypeFile, ParentTaskId: parent.ID, SyncPathId: sp.ID, AccountId: account.ID, Status: models.StrmGenerationStatusFinalizing, FileId: "legacy-file", FileName: "legacy.mkv"})
	if err != nil {
		t.Fatal(err)
	}
	service := newTestGenerationService(t, sp, account)
	if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 1); n != 1 || err != nil {
		t.Fatalf("legacy finalization with refresh disabled: n=%d err=%v", n, err)
	}
	if err := db.Db.First(child, child.ID).Error; err != nil {
		t.Fatal(err)
	}
	if child.Status != models.StrmGenerationStatusCompleted {
		t.Fatalf("legacy child: %+v", child)
	}
}

func TestOrdinaryStrmRefreshRecoveryPreservesUploadSource(t *testing.T) {
	for _, sourceType := range []models.StrmGenerationSource{models.StrmGenerationSourceUploadCompleted, models.StrmGenerationSourceRemoteExists} {
		t.Run(string(sourceType), func(t *testing.T) {
			account, sp := setupStrmGenerationServiceTestDB(t)
			task, service, source := standaloneFinalizationFixture(t, account, sp)
			if err := db.Db.Model(task).Update("source", sourceType).Error; err != nil {
				t.Fatal(err)
			}
			builds, writes, submissions := 0, 0, 0
			build, write := service.buildSyncer, service.processStrmFile
			service.buildSyncer = func(path *models.SyncPath, account *models.Account, config *SyncStrmConfig) (*SyncStrm, error) {
				builds++
				return build(path, account, config)
			}
			service.processStrmFile = func(syncer *SyncStrm, file *SyncFileCache) error {
				writes++
				return write(syncer, file)
			}
			service.resolveRefreshTargets = func(*models.SyncFile) ([]models.EmbyRefreshTarget, error) {
				return []models.EmbyRefreshTarget{{MediaServerType: models.MediaServerEmby, ServerID: "original-server", TargetType: models.EmbyRefreshTargetTypeLibrary}}, nil
			}
			submitErr := errors.New("refresh unavailable")
			service.requestEmbyRefreshTargets = func(_ uint, targets []models.EmbyRefreshTarget) error {
				submissions++
				if len(targets) != 1 || targets[0].ServerID != "original-server" {
					t.Fatalf("original refresh target lost: %+v", targets)
				}
				if _, err := os.Stat(source); err != nil {
					t.Fatalf("source cleaned before successful submission: %v", err)
				}
				if submissions == 1 {
					return submitErr
				}
				return nil
			}
			if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 1); n != 1 || !errors.Is(err, submitErr) {
				t.Fatalf("initial failure: n=%d err=%v", n, err)
			}
			if err := db.Db.First(task, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if task.Status != models.StrmGenerationStatusFinalizing || len(task.GetRefreshTargets()) != 1 {
				t.Fatalf("refresh retry not persisted: %+v", task)
			}
			if _, err := os.Stat(source); err != nil {
				t.Fatalf("source cleaned after failed submission: %v", err)
			}
			if err := db.Db.Model(task).Update("last_retried_at", time.Now().UTC().UnixMilli()-6*1000).Error; err != nil {
				t.Fatal(err)
			}
			if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 1); n != 1 || err != nil {
				t.Fatalf("refresh recovery: n=%d err=%v", n, err)
			}
			if err := db.Db.First(task, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if builds != 1 || writes != 1 || submissions != 2 || task.Status != models.StrmGenerationStatusCompleted {
				t.Fatalf("recovery repeated generation or lost completion: builds=%d writes=%d submissions=%d task=%+v", builds, writes, submissions, task)
			}
			if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("source cleanup after recovery missing: %v", err)
			}
		})
	}
}
