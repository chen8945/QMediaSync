package directoryops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func operationTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	connection, err := database.DB()
	if err != nil {
		t.Fatal(err)
	}
	connection.SetMaxOpenConns(1)
	t.Cleanup(func() { connection.Close() })
	if err := database.AutoMigrate(&models.DirectoryOperation{}, &models.SyncPath{}); err != nil {
		t.Fatal(err)
	}
	previous := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = previous })
	return database
}

func awaitOperation(t *testing.T, database *gorm.DB, id uint, status string) models.DirectoryOperation {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var operation models.DirectoryOperation
		if err := database.First(&operation, id).Error; err != nil {
			t.Fatal(err)
		}
		if operation.Status == status {
			return operation
		}
		if time.Now().After(deadline) {
			t.Fatalf("操作 %d 状态为 %s，期望 %s", id, operation.Status, status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func stopOperationService(t *testing.T, service *Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := service.Stop(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestOperationsPersistAcceptanceAndSerializeOnlySameDirectory(t *testing.T) {
	database := operationTestDB(t)
	service := &Service{}
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	handlers := map[string]Handler{"save": func(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
		if operation.Payload == `"first"` {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return Result{}, ctx.Err()
			}
		}
		calls.Add(1)
		return Result{Message: "fixture: finished"}, nil
	}}
	if err := service.Start(database, handlers); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopOperationService(t, service) })
	request, cancel := context.WithCancel(t.Context())
	first, err := service.Submit(request, "save", "sync:1", 1, "original", "first")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("已提交操作未开始")
	}
	duplicate, err := service.Submit(t.Context(), "save", "sync:1", 1, "original", "first")
	if err != nil || duplicate.ID != first.ID {
		t.Fatalf("幂等请求创建了新操作：%v", err)
	}
	second, err := service.Submit(t.Context(), "save", "sync:1", 1, "second", "second")
	if err != nil {
		t.Fatal(err)
	}
	other, err := service.Submit(t.Context(), "save", "sync:2", 2, "other", "other")
	if err != nil {
		t.Fatal(err)
	}
	awaitOperation(t, database, other.ID, "completed")
	var queued models.DirectoryOperation
	if err := database.First(&queued, second.ID).Error; err != nil || queued.Status != "pending" {
		t.Fatal("同一目录的后续保存越过了正在等待的操作")
	}
	if calls.Load() != 1 {
		t.Fatal("不同目录应继续执行，同一目录应等待")
	}
	close(release)
	awaitOperation(t, database, first.ID, "completed")
	awaitOperation(t, database, second.ID, "completed")
	if calls.Load() != 3 {
		t.Fatalf("执行次数异常：%d", calls.Load())
	}
}

func TestOperationsRestartResumesCommittedResultWithoutRepeatingWrite(t *testing.T) {
	database := operationTestDB(t)
	entered := make(chan struct{})
	first := &Service{}
	if err := first.Start(database, map[string]Handler{"save": func(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
		result := Result{Message: "fixture: saved"}
		err := database.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&models.SyncPath{BaseCid: "only-once"}).Error; err != nil {
				return err
			}
			return operation.Checkpoint(tx, result)
		})
		if err != nil {
			return result, err
		}
		close(entered)
		<-ctx.Done()
		return result, ctx.Err()
	}}); err != nil {
		t.Fatal(err)
	}
	operation, err := first.Submit(t.Context(), "save", "sync:1", 1, "restart", nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("业务写入未完成")
	}
	stopOperationService(t, first)
	second := &Service{}
	if err := second.Start(database, map[string]Handler{"save": func(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
		if !operation.Committed {
			t.Error("重启丢失了已提交检查点")
		}
		var result Result
		err := json.Unmarshal([]byte(operation.ResultJSON), &result)
		return result, err
	}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopOperationService(t, second) })
	finished := awaitOperation(t, database, operation.ID, "completed")
	var count int64
	if err := database.Model(&models.SyncPath{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("恢复重复写入：%d %v", count, err)
	}
	var result Result
	if err := json.Unmarshal([]byte(finished.ResultJSON), &result); err != nil || result.Message != "fixture: saved" {
		t.Fatal("恢复丢失业务结果")
	}
}

func TestOperationsStalePendingSnapshotDoesNotRepeatCommittedWrite(t *testing.T) {
	database := operationTestDB(t)
	operation := models.DirectoryOperation{Kind: "save", ResourceKey: "sync:1", TargetID: 1,
		KeyHash: "stale-pending", Status: "pending"}
	if err := database.Create(&operation).Error; err != nil {
		t.Fatal(err)
	}
	service := &Service{}
	var writes atomic.Int32
	if err := service.Start(database, map[string]Handler{"save": func(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
		result := Result{Message: "fixture: saved"}
		if operation.Committed {
			return result, nil
		}
		writes.Add(1)
		return result, database.Transaction(func(tx *gorm.DB) error { return operation.Checkpoint(tx, result) })
	}}); err != nil {
		t.Fatal(err)
	}
	defer stopOperationService(t, service)
	awaitOperation(t, database, operation.ID, "completed")
	// 模拟调度查询取得、但执行时已经过期的待办快照。
	service.workers.Add(1)
	service.execute(operation)
	if got := writes.Load(); got != 1 {
		t.Fatalf("已提交操作被重复写入：%d 次", got)
	}
	var finished models.DirectoryOperation
	if err := database.First(&finished, operation.ID).Error; err != nil || finished.Status != "completed" || !finished.Committed {
		t.Fatalf("过期快照改变了已完成结果：%+v %v", finished, err)
	}
}

func TestOperationPanicKeepsSecretsOutOfResultAndLogs(t *testing.T) {
	const secret = "fixture-private-token"
	for _, test := range []struct {
		name  string
		cause any
	}{
		{name: "error chain", cause: helpers.WithLogSecrets(errors.New("remote "+secret), secret)},
		{name: "configuration", cause: map[string]string{"token": secret}},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := operationTestDB(t)
			var captured bytes.Buffer
			helpers.AppLogger = &helpers.QLogger{Logger: log.New(&captured, "", 0)}
			service := &Service{}
			if err := service.Start(database, map[string]Handler{"panic": func(context.Context, *models.DirectoryOperation) (Result, error) { panic(test.cause) }}); err != nil {
				t.Fatal(err)
			}
			defer stopOperationService(t, service)
			operation, err := service.Submit(t.Context(), "panic", "sync:1", 1, "panic", nil)
			if err != nil {
				t.Fatal(err)
			}
			finished := awaitOperation(t, database, operation.ID, "failed")
			stopOperationService(t, service)
			if strings.Contains(captured.String(), secret) || strings.Contains(finished.ResultJSON, secret) {
				t.Fatal("后台异常不应展开凭据或配置")
			}
		})
	}
}

func TestWaitResultGuardsUninitializedService(t *testing.T) {
	service := &Service{}
	err := service.WaitResult(t.Context(), &models.DirectoryOperation{ID: 1, Status: "pending"})
	if err == nil {
		t.Fatal("未初始化的服务调用 WaitResult 应返回错误而非 panic")
	}
}

func TestExecuteWritesFallbackFailureJSONWhenMarshalFails(t *testing.T) {
	database := operationTestDB(t)
	service := &Service{}
	if err := service.Start(database, map[string]Handler{
		"bad_json": func(context.Context, *models.DirectoryOperation) (Result, error) {
			return Result{Data: make(chan int), Message: "ok"}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	defer stopOperationService(t, service)

	operation, err := service.Submit(t.Context(), "bad_json", "sync:1", 1, "bad-json", nil)
	if err != nil {
		t.Fatal(err)
	}
	finished := awaitOperation(t, database, operation.ID, "failed")
	var decoded Result
	if err := json.Unmarshal([]byte(finished.ResultJSON), &decoded); err != nil {
		t.Fatalf("兜底失败结果 JSON 应可解析：%v（raw=%s）", err, finished.ResultJSON)
	}
	if decoded.ErrorCode != "INTERNAL_ERROR" {
		t.Fatalf("兜底错误码 = %s，期望 INTERNAL_ERROR", decoded.ErrorCode)
	}
}

func TestExecuteDirectoryScanUsesServiceDatabaseContext(t *testing.T) {
	database := operationTestDB(t)
	if err := database.AutoMigrate(&models.DirectoryUploadRule{}); err != nil {
		t.Fatal(err)
	}
	service := &Service{database: database}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := service.executeDirectoryScan(ctx, &models.DirectoryOperation{TargetID: 1})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消上下文下扫描查库应返回 context.Canceled，实际=%v", err)
	}
}
