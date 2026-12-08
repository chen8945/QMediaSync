package directoryops

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func setupSyncDeleteTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	database := operationTestDB(t)
	if err := database.AutoMigrate(
		&models.SyncFile{},
		&models.EmbyLibrarySyncPath{},
		&models.EmbyMediaSyncFile{},
		&models.DirectoryUploadRule{},
		&models.DirectoryUploadProcessedFile{},
		&models.DbUploadTask{},
	); err != nil {
		t.Fatalf("迁移同步删除测试表失败: %v", err)
	}
	oldDB := db.Db
	db.Db = database
	t.Cleanup(func() { db.Db = oldDB })
	return database
}

func seedBoundSyncPathAndRule(t *testing.T, database *gorm.DB) (*models.SyncPath, *models.DirectoryUploadRule, *models.DirectoryUploadProcessedFile) {
	t.Helper()
	syncPath := &models.SyncPath{
		AccountId:  4,
		SourceType: models.SourceType115,
		LocalPath:  filepath.Join(t.TempDir(), "strm-out"),
		RemotePath: "/remote",
		BaseCid:    "cid-root",
		SyncPathStrm: models.SyncPathStrm{
			StrmBaseUrl: "http://127.0.0.1:12333",
			VideoExt:    `[".mkv",".mp4"]`,
		},
	}
	if err := database.Create(syncPath).Error; err != nil {
		t.Fatal(err)
	}
	rule := &models.DirectoryUploadRule{
		SyncPathId:          models.UintPtr(syncPath.ID),
		AccountId:           syncPath.AccountId,
		SourceType:          models.SourceType115,
		Enabled:             true,
		MonitorPath:         filepath.Join(t.TempDir(), "watch"),
		RemoteRootPath:      "/remote/uploads",
		RemoteRootId:        "cid-uploads",
		Recursive:           true,
		StrmEnabled:         true,
		RefreshMediaServers: true,
	}
	if err := models.CreateDirectoryUploadRuleWithDB(database, rule); err != nil {
		t.Fatal(err)
	}
	scope := models.BuildDirectoryUploadScopeHash(rule)
	processed := &models.DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        syncPath.ID,
		AccountId:         rule.AccountId,
		ScopeHash:         scope,
		SourceKey:         models.BuildDirectoryUploadSourceKey(scope, "episode.mkv"),
		RelativePath:      "episode.mkv",
		SourceFingerprint: "v1:1024:1700000000",
		Result:            models.DirectoryUploadProcessedResultUploaded,
	}
	if err := database.Create(processed).Error; err != nil {
		t.Fatal(err)
	}
	return syncPath, rule, processed
}

func TestExecuteSyncDeleteDirectoryUploadAction(t *testing.T) {
	t.Run("默认空载荷走detach并触发目录监控重载", func(t *testing.T) {
		database := setupSyncDeleteTestDB(t)
		syncPath, rule, processed := seedBoundSyncPathAndRule(t, database)

		var reloadCalls atomic.Int32
		reloaded := make(chan struct{}, 2)
		service := &Service{}
		if err := service.Start(database, map[string]Handler{
			"sync_delete":        service.executeSyncDelete,
			models.ApplySyncCron: func(context.Context, *models.DirectoryOperation) (Result, error) { return Result{}, nil },
			models.ApplyDirectoryUpload: func(context.Context, *models.DirectoryOperation) (Result, error) {
				reloadCalls.Add(1)
				reloaded <- struct{}{}
				return Result{}, nil
			},
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopOperationService(t, service) })

		op, err := service.Submit(context.Background(), "sync_delete", "sync:default", syncPath.ID, "delete-default", nil)
		if err != nil {
			t.Fatal(err)
		}
		awaitOperation(t, database, op.ID, "completed")
		select {
		case <-reloaded:
		case <-time.After(3 * time.Second):
			t.Fatal("删除同步目录后未触发 ApplyDirectoryUpload")
		}

		var gotRule models.DirectoryUploadRule
		if err := database.First(&gotRule, rule.ID).Error; err != nil {
			t.Fatalf("默认 detach 下规则应保留: %v", err)
		}
		if gotRule.SyncPathId != nil || gotRule.LocalStrmPath != syncPath.LocalPath {
			t.Fatalf("默认 detach 未解绑或未保留快照：sync_path_id=%v local_strm_path=%q", gotRule.SyncPathId, gotRule.LocalStrmPath)
		}
		var gotProcessed models.DirectoryUploadProcessedFile
		if err := database.First(&gotProcessed, processed.ID).Error; err != nil {
			t.Fatalf("默认 detach 下 processed 记录应保留: %v", err)
		}
		if reloadCalls.Load() < 1 {
			t.Fatalf("ApplyDirectoryUpload 应至少执行一次，got=%d", reloadCalls.Load())
		}
	})

	t.Run("显式detach解绑并保留规则与已处理记录", func(t *testing.T) {
		database := setupSyncDeleteTestDB(t)
		syncPath, rule, processed := seedBoundSyncPathAndRule(t, database)

		reloaded := make(chan struct{}, 2)
		service := &Service{}
		if err := service.Start(database, map[string]Handler{
			"sync_delete":        service.executeSyncDelete,
			models.ApplySyncCron: func(context.Context, *models.DirectoryOperation) (Result, error) { return Result{}, nil },
			models.ApplyDirectoryUpload: func(context.Context, *models.DirectoryOperation) (Result, error) {
				reloaded <- struct{}{}
				return Result{}, nil
			},
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopOperationService(t, service) })

		op, err := service.Submit(context.Background(), "sync_delete", "sync:detach", syncPath.ID, "delete-detach", DeleteSyncPathPayload{
			ID:                    syncPath.ID,
			DirectoryUploadAction: string(models.DirectoryUploadDeleteActionDetach),
		})
		if err != nil {
			t.Fatal(err)
		}
		awaitOperation(t, database, op.ID, "completed")
		select {
		case <-reloaded:
		case <-time.After(3 * time.Second):
			t.Fatal("detach 后未触发 ApplyDirectoryUpload")
		}

		var gotRule models.DirectoryUploadRule
		if err := database.First(&gotRule, rule.ID).Error; err != nil {
			t.Fatalf("detach 后规则应保留: %v", err)
		}
		if gotRule.SyncPathId != nil || gotRule.StrmBaseURL != syncPath.StrmBaseUrl {
			t.Fatalf("detach 后规则状态异常：sync_path_id=%v base=%q", gotRule.SyncPathId, gotRule.StrmBaseURL)
		}
		var gotProcessed models.DirectoryUploadProcessedFile
		if err := database.First(&gotProcessed, processed.ID).Error; err != nil {
			t.Fatalf("detach 后 processed 记录应保留: %v", err)
		}
	})

	t.Run("显式delete级联删除规则与已处理记录", func(t *testing.T) {
		database := setupSyncDeleteTestDB(t)
		syncPath, rule, processed := seedBoundSyncPathAndRule(t, database)

		reloaded := make(chan struct{}, 2)
		service := &Service{}
		if err := service.Start(database, map[string]Handler{
			"sync_delete":        service.executeSyncDelete,
			models.ApplySyncCron: func(context.Context, *models.DirectoryOperation) (Result, error) { return Result{}, nil },
			models.ApplyDirectoryUpload: func(context.Context, *models.DirectoryOperation) (Result, error) {
				reloaded <- struct{}{}
				return Result{}, nil
			},
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopOperationService(t, service) })

		op, err := service.Submit(context.Background(), "sync_delete", "sync:delete", syncPath.ID, "delete-cascade", DeleteSyncPathPayload{
			ID:                    syncPath.ID,
			DirectoryUploadAction: string(models.DirectoryUploadDeleteActionDelete),
		})
		if err != nil {
			t.Fatal(err)
		}
		awaitOperation(t, database, op.ID, "completed")
		select {
		case <-reloaded:
		case <-time.After(3 * time.Second):
			t.Fatal("delete 后未触发 ApplyDirectoryUpload")
		}

		var gotRule models.DirectoryUploadRule
		if err := database.First(&gotRule, rule.ID).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("delete 模式应删除关联规则，err=%v", err)
		}
		var gotProcessed models.DirectoryUploadProcessedFile
		if err := database.First(&gotProcessed, processed.ID).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("delete 模式应级联删除 processed 记录，err=%v", err)
		}
	})

	t.Run("非法directory_upload_action返回INVALID_REQUEST且不删除数据", func(t *testing.T) {
		database := setupSyncDeleteTestDB(t)
		syncPath, rule, _ := seedBoundSyncPathAndRule(t, database)

		service := &Service{}
		if err := service.Start(database, map[string]Handler{
			"sync_delete":               service.executeSyncDelete,
			models.ApplySyncCron:        func(context.Context, *models.DirectoryOperation) (Result, error) { return Result{}, nil },
			models.ApplyDirectoryUpload: func(context.Context, *models.DirectoryOperation) (Result, error) { return Result{}, nil },
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopOperationService(t, service) })

		op, err := service.Submit(context.Background(), "sync_delete", "sync:invalid", syncPath.ID, "delete-invalid", DeleteSyncPathPayload{
			ID:                    syncPath.ID,
			DirectoryUploadAction: "invalid-action",
		})
		if err != nil {
			t.Fatal(err)
		}
		failed := awaitOperation(t, database, op.ID, "failed")
		var res Result
		if err := json.Unmarshal([]byte(failed.ResultJSON), &res); err != nil {
			t.Fatalf("解析失败结果失败: %v (raw=%q)", err, failed.ResultJSON)
		}
		if res.ErrorCode != "INVALID_REQUEST" {
			t.Fatalf("非法动作错误码=%q，期望 INVALID_REQUEST", res.ErrorCode)
		}
		var gotSP models.SyncPath
		if err := database.First(&gotSP, syncPath.ID).Error; err != nil {
			t.Fatalf("非法动作不应删除同步目录: %v", err)
		}
		var gotRule models.DirectoryUploadRule
		if err := database.First(&gotRule, rule.ID).Error; err != nil {
			t.Fatalf("非法动作不应删除规则: %v", err)
		}
	})
}
