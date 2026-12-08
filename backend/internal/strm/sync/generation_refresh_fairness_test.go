package syncstrm

import (
	"context"
	"errors"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func TestStrmRefreshSubmissionProgressCancellationAndSaveFailure(t *testing.T) {
	for _, fault := range []string{"cancel", "database", "stale", "cancelled task"} {
		t.Run(fault, func(t *testing.T) {
			account, sp := setupStrmGenerationServiceTestDB(t)
			task, service, _ := standaloneFinalizationFixture(t, account, sp)
			task.Status = models.StrmGenerationStatusFinalizing
			targets := []models.EmbyRefreshTarget{
				{MediaServerType: models.MediaServerEmby, ServerID: "original-emby", TargetType: models.EmbyRefreshTargetTypeLibrary},
				{MediaServerType: models.MediaServerJellyfin, ServerID: "original-jellyfin", TargetType: models.EmbyRefreshTargetTypeLibrary},
			}
			task.SetRefreshTargets(targets)
			if err := db.Db.Save(task).Error; err != nil {
				t.Fatal(err)
			}
			if fault == "stale" {
				newer := *task
				newer.SetRefreshTargets(targets[1:])
				if err := db.Db.Model(task).Update("refresh_targets_json", newer.RefreshTargetsStr).Error; err != nil {
					t.Fatal(err)
				}
				// 模拟仍持有旧快照的收尾请求，不能覆盖更新后的进度。
				task.SetRefreshTargets(targets)
			}
			if fault == "cancelled task" {
				if err := db.Db.Model(&models.StrmGenerationTask{}).Where("id = ?", task.ID).Update("status", models.StrmGenerationStatusCancelled).Error; err != nil {
					t.Fatal(err)
				}
			}
			saveErr, peerErr := errors.New("cannot save progress"), errors.New("peer offline")
			if fault == "database" {
				const callback = "test:refresh_progress_failure"
				if err := db.Db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
					if values, ok := tx.Statement.Dest.(map[string]any); ok && tx.Statement.Table == "strm_generation_tasks" && values["refresh_targets_json"] != nil {
						tx.AddError(saveErr)
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Db.Callback().Update().Remove(callback) })
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := map[models.MediaServerType]int{}
			service.requestEmbyRefreshTargets = func(_ uint, selected []models.EmbyRefreshTarget) error {
				kind := selected[0].MediaServerType
				calls[kind]++
				if kind == models.MediaServerEmby {
					if fault == "cancel" {
						cancel()
					}
					return nil
				}
				return peerErr
			}
			err := service.submitPendingRefresh(ctx, task)
			if err == nil || (fault == "cancel" && !errors.Is(err, context.Canceled)) || (fault == "database" && (!errors.Is(err, saveErr) || !errors.Is(err, peerErr))) {
				t.Fatalf("lost submission/persistence error: %v", err)
			}
			var saved models.StrmGenerationTask
			if err := db.Db.First(&saved, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			want := 1
			if fault == "database" || fault == "cancelled task" {
				want = 2
			}
			if saved.RefreshSubmitted || len(saved.GetRefreshTargets()) != want {
				t.Fatalf("failed save/cancellation lost pending work: %+v", saved)
			}
			if fault == "cancelled task" && saved.Status != models.StrmGenerationStatusCancelled {
				t.Fatal("progress update revived cancelled task")
			}
			if fault == "cancel" {
				if calls[models.MediaServerJellyfin] != 0 {
					t.Fatal("submitted another endpoint after cancellation")
				}
				service.requestEmbyRefreshTargets = func(_ uint, selected []models.EmbyRefreshTarget) error {
					if selected[0].MediaServerType != models.MediaServerJellyfin {
						t.Fatal("resubmitted successful endpoint after reload")
					}
					return nil
				}
				if err := service.submitPendingRefresh(t.Context(), &saved); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestStrmRefreshSubmissionProgressWithLegacyNullTargets(t *testing.T) {
	_, sp := setupStrmGenerationServiceTestDB(t)
	task := &models.StrmGenerationTask{SyncPathId: sp.ID, Status: models.StrmGenerationStatusCompleted}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(task).Update("refresh_targets_json", nil).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := task.SaveRefreshSubmissionProgress(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(task, task.ID).Error; err != nil || !task.RefreshSubmitted {
		t.Fatalf("legacy null targets did not finalize: %+v err=%v", task, err)
	}
}
