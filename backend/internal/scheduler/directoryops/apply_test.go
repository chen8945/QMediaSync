package directoryops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/models"
	syncconfig "qmediasync/internal/strm/config"
)

func receiveSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("后台工作未推进")
	}
}

func TestImmediateSaveSurvivesRequestCancellation(t *testing.T) {
	for _, phase := range []string{"after acceptance", "during save"} {
		t.Run(phase, func(t *testing.T) {
			database := operationTestDB(t)
			path := &models.SyncPath{BaseCid: "cancel", SourceType: models.SourceTypeLocal}
			if err := database.Create(path).Error; err != nil {
				t.Fatal(err)
			}
			service := &Service{}
			if err := service.Start(database, map[string]Handler{
				"sync_toggle":        service.executeDirectoryToggle,
				models.ApplySyncCron: func(context.Context, *models.DirectoryOperation) (Result, error) { return Result{}, nil },
			}); err != nil {
				t.Fatal(err)
			}
			defer stopOperationService(t, service)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if phase == "after acceptance" {
				if err := database.Callback().Create().After("gorm:commit_or_rollback_transaction").Register("fixture:cancel-accepted-request", func(tx *gorm.DB) {
					if operation, ok := tx.Statement.Dest.(*models.DirectoryOperation); ok && operation.Kind == "sync_toggle" {
						cancel()
					}
				}); err != nil {
					t.Fatal(err)
				}
				defer database.Callback().Create().Remove("fixture:cancel-accepted-request")
			}
			operation, err := service.SubmitOrSave(ctx, "sync_toggle", "sync:1", path.ID, "cancel", nil, func(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
				cancel()
				return service.TrySave(ctx, operation)
			})
			if err != nil {
				t.Fatal(err)
			}
			if operation.Status != "completed" {
				t.Fatalf("浏览器取消使已受理保存失败：%+v", operation)
			}
			replay, err := service.SubmitOrSave(t.Context(), "sync_toggle", "sync:1", path.ID, "cancel", nil, service.TrySave)
			if err != nil || replay.ID != operation.ID {
				t.Fatalf("取消后的重试未复用原操作：%+v %v", replay, err)
			}
			var saved models.SyncPath
			if err := database.First(&saved, path.ID).Error; err != nil || !saved.EnableCron {
				t.Fatalf("已受理开关未保存或被重复切换：%+v %v", saved, err)
			}
		})
	}
}

func TestStopDuringImmediateSaveKeepsPendingForRestart(t *testing.T) {
	database := operationTestDB(t)
	path := &models.SyncPath{BaseCid: "stop-immediate", SourceType: models.SourceTypeLocal}
	if err := database.Create(path).Error; err != nil {
		t.Fatal(err)
	}
	service := &Service{}
	handlers := map[string]Handler{
		"sync_toggle":        service.executeDirectoryToggle,
		models.ApplySyncCron: func(context.Context, *models.DirectoryOperation) (Result, error) { return Result{}, nil },
	}
	if err := service.Start(database, handlers); err != nil {
		t.Fatal(err)
	}
	defer stopOperationService(t, service)
	entered, finished := make(chan struct{}), make(chan struct{})
	var operation *models.DirectoryOperation
	var submitErr error
	go func() {
		defer close(finished)
		operation, submitErr = service.SubmitOrSave(t.Context(), "sync_toggle", "sync:1", path.ID, "stop-immediate", nil, func(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
			close(entered)
			<-ctx.Done()
			return service.TrySave(ctx, operation)
		})
	}()
	receiveSignal(t, entered)
	stopOperationService(t, service)
	receiveSignal(t, finished)
	if submitErr != nil || operation.Status != "pending" {
		t.Fatalf("停止服务后未保留立即保存：%+v %v", operation, submitErr)
	}
	if err := service.Start(database, handlers); err != nil {
		t.Fatal(err)
	}
	awaitOperation(t, database, operation.ID, "completed")
	var saved models.SyncPath
	if err := database.First(&saved, path.ID).Error; err != nil || !saved.EnableCron {
		t.Fatalf("重启后未完成已受理开关：%+v %v", saved, err)
	}
}

func TestApplicationsCoverSnapshotAndKeepOtherServicesMoving(t *testing.T) {
	testApplicationsCoverSnapshot(t, operationTestDB(t))
}

func testApplicationsCoverSnapshot(t *testing.T, database *gorm.DB) {
	t.Helper()
	if err := models.EnqueueDirectoryApplications(database, models.ApplyDirectoryUpload, models.ApplyDirectoryUpload); err != nil {
		t.Fatal(err)
	}
	var initial []models.DirectoryOperation
	database.Order("id ASC").Find(&initial)
	entered, release, next := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var rounds atomic.Int32
	service := &Service{}
	if err := service.Start(database, map[string]Handler{
		models.ApplyDirectoryUpload: func(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
			if rounds.Add(1) == 1 {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return Result{}, ctx.Err()
				}
			} else {
				close(next)
			}
			return Result{}, nil
		},
		models.ApplySyncCron: func(context.Context, *models.DirectoryOperation) (Result, error) { return Result{}, nil },
	}); err != nil {
		t.Fatal(err)
	}
	defer stopOperationService(t, service)
	receiveSignal(t, entered)
	later, err := service.Submit(t.Context(), models.ApplyDirectoryUpload, models.ApplyDirectoryUpload, 1, "later", nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := service.Submit(t.Context(), models.ApplySyncCron, models.ApplySyncCron, 1, "other", nil)
	if err != nil {
		t.Fatal(err)
	}
	awaitOperation(t, database, other.ID, "completed")
	close(release)
	for _, operation := range initial {
		awaitOperation(t, database, operation.ID, "completed")
	}
	receiveSignal(t, next)
	awaitOperation(t, database, later.ID, "completed")
}

func TestApplicationsRetryAndRestartWithoutReplayingWrites(t *testing.T) {
	database := operationTestDB(t)
	service := &Service{}
	entered := make(chan struct{})
	if err := service.Start(database, map[string]Handler{models.ApplySyncCron: func(context.Context, *models.DirectoryOperation) (Result, error) {
		close(entered)
		return Result{}, errors.New("fixture: apply failed")
	}}); err != nil {
		t.Fatal(err)
	}
	operation, err := service.Submit(t.Context(), models.ApplySyncCron, models.ApplySyncCron, 1, "retry", nil)
	if err != nil {
		t.Fatal(err)
	}
	receiveSignal(t, entered)
	stopOperationService(t, service)
	awaitOperation(t, database, operation.ID, "pending")
	var failed atomic.Bool
	resumed := make(chan struct{})
	if err := service.Start(database, map[string]Handler{models.ApplySyncCron: func(context.Context, *models.DirectoryOperation) (Result, error) {
		if failed.CompareAndSwap(false, true) {
			return Result{}, errors.New("fixture: retry once")
		}
		close(resumed)
		return Result{}, nil
	}}); err != nil {
		t.Fatal(err)
	}
	defer stopOperationService(t, service)
	receiveSignal(t, resumed)
	awaitOperation(t, database, operation.ID, "completed")
}

func TestApplicationsBackOffOnDatabaseFailure(t *testing.T) {
	for _, phase := range []string{"query", "claim"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				database := operationTestDB(t)
				operation := models.DirectoryOperation{Kind: models.ApplySyncCron, ResourceKey: models.ApplySyncCron, KeyHash: "database-retry", Status: "pending", Committed: true}
				if err := database.Create(&operation).Error; err != nil {
					t.Fatal(err)
				}
				var unavailable atomic.Bool
				unavailable.Store(true)
				var attempts atomic.Int32
				callbacks := database.Callback().Query()
				before := "gorm:query"
				if phase == "claim" {
					callbacks = database.Callback().Update()
					before = "gorm:update"
				}
				const callbackName = "fixture:reject-application-database-access"
				if err := callbacks.Before(before).Register(callbackName, func(tx *gorm.DB) {
					if phase == "query" {
						if _, ok := tx.Statement.Dest.(*[]uint); !ok {
							return
						}
					} else if values, ok := tx.Statement.Dest.(map[string]any); !ok || values["status"] != "running" {
						return
					}
					if unavailable.Load() {
						if attempts.Add(1) > 1 {
							// 让缺少退避的实现也能退出测试，不在夹具中无限空转。
							<-tx.Statement.Context.Done()
						}
						tx.AddError(errors.New("fixture: database temporarily unavailable"))
					}
				}); err != nil {
					t.Fatal(err)
				}
				defer callbacks.Remove(callbackName)
				service := &Service{}
				if err := service.Start(database, map[string]Handler{
					models.ApplySyncCron: func(context.Context, *models.DirectoryOperation) (Result, error) { return Result{}, nil },
				}); err != nil {
					t.Fatal(err)
				}
				defer stopOperationService(t, service)
				synctest.Wait()
				time.Sleep(time.Second)
				synctest.Wait()
				if attempts.Load() != 1 {
					t.Fatalf("数据库失败后未退避：尝试次数=%d", attempts.Load())
				}
				unavailable.Store(false)
				time.Sleep(2 * time.Second)
				synctest.Wait()
				if err := database.First(&operation, operation.ID).Error; err != nil || operation.Status != "completed" {
					t.Fatalf("数据库恢复后未继续应用：status=%s err=%v", operation.Status, err)
				}
				attempts.Store(0)
				unavailable.Store(true)
				if _, err := service.Submit(t.Context(), models.ApplySyncCron, models.ApplySyncCron, 1, "stop-backoff", nil); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				stoppedAt := time.Now()
				stopOperationService(t, service)
				if !time.Now().Equal(stoppedAt) {
					t.Fatal("停止服务仍在等待退避计时器")
				}
			})
		})
	}
}

func TestImmediateAdmissionPreservesUncommittedOrderAndSkipsCommittedWork(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprint(committed), func(t *testing.T) {
			database := operationTestDB(t)
			entered, release := make(chan struct{}), make(chan struct{})
			service := &Service{}
			save := func(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
				result := Result{Message: "fixture: saved"}
				if committed {
					if err := operation.Checkpoint(database, result); err != nil {
						return result, err
					}
				}
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return Result{}, ctx.Err()
				}
				return result, nil
			}
			immediate := func(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
				result := Result{Message: "fixture: toggled"}
				return result, database.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return operation.Checkpoint(tx, result) })
			}
			if err := service.Start(database, map[string]Handler{"save": save, "toggle": immediate}); err != nil {
				t.Fatal(err)
			}
			defer stopOperationService(t, service)
			first, err := service.Submit(t.Context(), "save", "sync:1", 1, "first", nil)
			if err != nil {
				t.Fatal(err)
			}
			receiveSignal(t, entered)
			second, err := service.SubmitOrSave(t.Context(), "toggle", "sync:1", 1, "second", nil, immediate)
			if err != nil {
				t.Fatal(err)
			}
			want := "pending"
			if committed {
				want = "completed"
			}
			if second.Status != want {
				t.Fatalf("后续操作状态 %s，期望 %s", second.Status, want)
			}
			other, err := service.SubmitOrSave(t.Context(), "toggle", "sync:2", 2, "other", nil, immediate)
			if err != nil || other.Status != "completed" {
				t.Fatalf("无关目录被阻塞：%v %+v", err, other)
			}
			close(release)
			awaitOperation(t, database, first.ID, "completed")
			awaitOperation(t, database, second.ID, "completed")
			replay, err := service.SubmitOrSave(t.Context(), "toggle", "sync:1", 1, "second", nil, func(context.Context, *models.DirectoryOperation) (Result, error) {
				t.Error("幂等重放不应重复切换")
				return Result{}, nil
			})
			if err != nil || replay.ID != second.ID {
				t.Fatalf("重放失败：%v", err)
			}
		})
	}
}

func TestSlowAdmissionSQLDoesNotHoldSharedStateLock(t *testing.T) {
	database := operationTestDB(t)
	service := &Service{}
	if err := service.Start(database, map[string]Handler{"save": func(context.Context, *models.DirectoryOperation) (Result, error) { return Result{}, nil }}); err != nil {
		t.Fatal(err)
	}
	defer stopOperationService(t, service)
	entered, release := make(chan struct{}), make(chan struct{})
	if err := database.Callback().Create().Before("gorm:begin_transaction").Register("fixture:slow-admission", func(tx *gorm.DB) {
		if operation, ok := tx.Statement.Dest.(*models.DirectoryOperation); ok && operation.ResourceKey == "sync:1" {
			close(entered)
			select {
			case <-release:
			case <-tx.Statement.Context.Done():
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer database.Callback().Create().Remove("fixture:slow-admission")
	finished := make(chan error, 1)
	go func() { _, err := service.Submit(t.Context(), "save", "sync:1", 1, "slow", nil); finished <- err }()
	receiveSignal(t, entered)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	other, err := service.Submit(ctx, "save", "sync:2", 2, "other", nil)
	close(release)
	if err != nil {
		t.Fatalf("慢 SQL 阻塞无关目录准入：%v", err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	awaitOperation(t, database, other.ID, "completed")
}

func TestSyncSaveApplicationFailureRollsBackConfigAndCheckpoint(t *testing.T) {
	testSyncSaveApplicationRollback(t, operationTestDB(t))
}

func testSyncSaveApplicationRollback(t *testing.T, database *gorm.DB) {
	t.Helper()
	if err := database.AutoMigrate(&models.Account{}, &models.SyncFile{}, &models.DirectoryUploadRule{}, &models.DirectoryUploadProcessedFile{}, &models.SyncPathIdempotencyRecord{}); err != nil {
		t.Fatal(err)
	}
	path := &models.SyncPath{BaseCid: "fixture", SourceType: models.SourceTypeLocal, LocalPath: t.TempDir(), RemotePath: "media", EnableCron: false}
	if err := database.Create(path).Error; err != nil {
		t.Fatal(err)
	}
	service := &Service{}
	if err := service.StartDefault(database); err != nil {
		t.Fatal(err)
	}
	defer stopOperationService(t, service)
	if err := database.Callback().Create().Before("gorm:create").Register("fixture:reject-application", func(tx *gorm.DB) {
		if operation, ok := tx.Statement.Dest.(*models.DirectoryOperation); ok && isApplication(operation.Kind) {
			tx.AddError(errors.New("fixture: application insert failed"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer database.Callback().Create().Remove("fixture:reject-application")
	command := syncconfig.SaveSyncPathCommand{ID: path.ID, SyncPath: syncconfig.SyncPathInput{SourceType: path.SourceType, BaseCid: path.BaseCid, LocalPath: path.LocalPath, RemotePath: path.RemotePath, EnableCron: true}}
	operation, err := service.SubmitOrSave(t.Context(), "sync_save", fmt.Sprintf("sync:%d", path.ID), path.ID, "rollback", command, service.TrySave)
	if err != nil || operation.Status != "failed" {
		t.Fatalf("未报告原子保存失败：%v %+v", err, operation)
	}
	var saved models.SyncPath
	if err := database.First(&saved, path.ID).Error; err != nil || saved.EnableCron {
		t.Fatalf("待办失败后配置未回滚：%v", err)
	}
	var record models.DirectoryOperation
	if err := database.First(&record, operation.ID).Error; err != nil || record.Committed {
		t.Fatalf("回滚遗留检查点：%v", err)
	}
	var result Result
	if err := json.Unmarshal([]byte(record.ResultJSON), &result); err != nil || result.ErrorCode != "DATABASE_SAVE_FAILED" {
		t.Fatalf("错误结果丢失：%v %+v", err, result)
	}
}

func TestLegacyCommittedSaveRestoresCurrentApplicationsWithoutCreatingOldPath(t *testing.T) {
	database := operationTestDB(t)
	oldLocal := filepath.Join(t.TempDir(), "removed")
	result, err := json.Marshal(Result{Data: syncconfig.SaveSyncPathResult{SyncPath: &models.SyncPath{SourceType: models.SourceTypeLocal, BaseCid: "old", LocalPath: oldLocal, RemotePath: "old"}}})
	if err != nil {
		t.Fatal(err)
	}
	legacy := models.DirectoryOperation{Kind: "sync_save", ResourceKey: "sync:1", TargetID: 1, KeyHash: "legacy-committed", Status: "pending", Committed: true, ResultJSON: string(result)}
	if err := database.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	var failed atomic.Bool
	if err := database.Callback().Create().Before("gorm:create").Register("fixture:resume-once", func(tx *gorm.DB) {
		if operation, ok := tx.Statement.Dest.(*models.DirectoryOperation); ok && isApplication(operation.Kind) && failed.CompareAndSwap(false, true) {
			tx.AddError(errors.New("fixture: resume temporarily unavailable"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer database.Callback().Create().Remove("fixture:resume-once")
	service := &Service{}
	applied := make(chan struct{}, 2)
	apply := func(context.Context, *models.DirectoryOperation) (Result, error) {
		applied <- struct{}{}
		return Result{}, nil
	}
	if err := service.Start(database, map[string]Handler{"sync_save": service.executeSyncSave, models.ApplySyncCron: apply, models.ApplyDirectoryUpload: apply}); err != nil {
		t.Fatal(err)
	}
	defer stopOperationService(t, service)
	awaitOperation(t, database, legacy.ID, "completed")
	for range 2 {
		select {
		case <-applied:
		case <-time.After(5 * time.Second):
			t.Fatal("恢复没有登记服务应用")
		}
	}
	if _, err := os.Stat(oldLocal); !os.IsNotExist(err) {
		t.Fatalf("恢复不应重建旧路径：%v", err)
	}
	var count int64
	if err := database.Model(&models.SyncPath{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("恢复重放了业务保存：%d %v", count, err)
	}
}

func TestLegacyIdempotencyRecordAndDifferentTargets(t *testing.T) {
	database := operationTestDB(t)
	hash := sha256.Sum256([]byte("toggle:legacy-key"))
	old := models.DirectoryOperation{Kind: "toggle", ResourceKey: "sync:1", TargetID: 1, KeyHash: hex.EncodeToString(hash[:]), Status: "completed", Committed: true, ResultJSON: `{"message":"fixture: saved"}`}
	if err := database.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	service := &Service{}
	handler := func(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
		return Result{Message: "fixture: saved"}, nil
	}
	if err := service.Start(database, map[string]Handler{"toggle": handler}); err != nil {
		t.Fatal(err)
	}
	defer stopOperationService(t, service)
	replay, err := service.SubmitOrSave(t.Context(), "toggle", "sync:1", 1, "legacy-key", nil, func(context.Context, *models.DirectoryOperation) (Result, error) {
		t.Error("旧幂等记录被重复执行")
		return Result{}, nil
	})
	if err != nil || replay.ID != old.ID {
		t.Fatalf("未兼容旧摘要：%v", err)
	}
	other, err := service.SubmitOrSave(t.Context(), "toggle", "sync:2", 2, "legacy-key", nil, handler)
	if err != nil || other.ID == old.ID || other.Status != "completed" {
		t.Fatalf("其他目录错误地复用旧操作：%v %+v", err, other)
	}
}
