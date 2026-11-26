// Package directoryops 管理保存、删除和扫描目录的持久待办，等待仍由原业务入口负责。
package directoryops

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Result 是已完成操作的可公开结果；失败和部分扫描结果同样保留。
type Result struct {
	Data        any      `json:"data"`
	Message     string   `json:"message"`
	Warnings    []string `json:"warnings,omitempty"`
	ErrorCode   string   `json:"error_code,omitempty"`
	FieldErrors any      `json:"field_errors,omitempty"`
}

// Handler 执行一项已校验格式的目录操作，并返回可公开的结果。
type Handler func(context.Context, *models.DirectoryOperation) (Result, error)

// Service 在同一目录内按提交顺序执行，不同目录可以各自等待和处理。
type Service struct {
	mu       sync.Mutex
	database *gorm.DB
	handlers map[string]Handler
	active   map[string]bool
	ctx      context.Context
	cancel   context.CancelFunc
	wake     chan struct{}
	done     chan struct{}
	workers  sync.WaitGroup
}

var Default = &Service{}

// Start 恢复上次中断的操作，在 HTTP 服务开放前调用。
func (service *Service) Start(database *gorm.DB, handlers map[string]Handler) error {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.cancel != nil {
		return nil
	}
	if err := database.Model(&models.DirectoryOperation{}).Where("status = ?", "running").Update("status", "pending").Error; err != nil {
		return err
	}
	service.database, service.handlers = database, handlers
	service.ctx, service.cancel = context.WithCancel(context.Background())
	service.active = make(map[string]bool)
	service.wake, service.done = make(chan struct{}, 1), make(chan struct{})
	go service.run()
	return nil
}

// Submit 先持久化待办，再通知后台；同一幂等键返回原操作。
func (service *Service) Submit(ctx context.Context, kind, resource string, target uint, key string, payload any) (*models.DirectoryOperation, error) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.cancel == nil || service.ctx.Err() != nil {
		return nil, fmt.Errorf("目录操作服务尚未准备就绪")
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if key == "" {
		key = rand.Text()
	}
	hash := sha256.Sum256([]byte(kind + ":" + key))
	if target == 0 {
		resource += ":" + hex.EncodeToString(hash[:])
	}
	operation := &models.DirectoryOperation{Kind: kind, ResourceKey: resource, TargetID: target,
		KeyHash: hex.EncodeToString(hash[:]), Status: "pending", Payload: string(encoded)}
	if err := service.database.WithContext(ctx).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key_hash"}}, DoNothing: true}).Create(operation).Error; err != nil {
		return nil, err
	}
	if err := service.database.WithContext(ctx).Where("key_hash = ?", operation.KeyHash).First(operation).Error; err != nil {
		return nil, err
	}
	service.notify()
	publishOperation(operation.ID, operation.Status)
	return operation, nil
}

func (service *Service) notify() {
	select {
	case service.wake <- struct{}{}:
	default:
	}
}

func (service *Service) run() {
	defer close(service.done)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	service.cleanup()
	lastCleanup := time.Now()
	for {
		service.dispatch()
		select {
		case <-service.ctx.Done():
			service.workers.Wait()
			return
		case <-service.wake:
		case <-ticker.C:
			if time.Since(lastCleanup) >= time.Hour {
				service.cleanup()
				lastCleanup = time.Now()
			}
		}
	}
}

func (service *Service) cleanup() {
	if err := service.database.WithContext(service.ctx).Where("status IN ? AND updated_at < ?", []string{"completed", "failed"}, time.Now().Add(-7*24*time.Hour).Unix()).Delete(&models.DirectoryOperation{}).Error; err != nil && service.ctx.Err() == nil {
		helpers.AppLogger.Warnf("清理目录操作记录失败：%v", err)
	}
}

func (service *Service) dispatch() {
	var cursor uint
	seen := make(map[string]bool)
	for service.ctx.Err() == nil {
		var batch []models.DirectoryOperation
		if err := service.database.WithContext(service.ctx).Where("status = ? AND id > ?", "pending", cursor).Order("id ASC").Limit(256).Find(&batch).Error; err != nil {
			if service.ctx.Err() == nil {
				helpers.AppLogger.Warnf("读取目录待办失败：%v", err)
			}
			return
		}
		for _, operation := range batch {
			cursor = operation.ID
			if seen[operation.ResourceKey] {
				continue
			}
			seen[operation.ResourceKey] = true
			service.mu.Lock()
			if !service.active[operation.ResourceKey] && service.ctx.Err() == nil {
				service.active[operation.ResourceKey] = true
				service.workers.Add(1)
				go service.execute(operation)
			}
			service.mu.Unlock()
		}
		if len(batch) < 256 {
			return
		}
	}
}

func (service *Service) execute(operation models.DirectoryOperation) {
	defer service.workers.Done()
	defer func() {
		service.mu.Lock()
		delete(service.active, operation.ResourceKey)
		service.mu.Unlock()
		service.notify()
	}()
	claimed := service.database.WithContext(service.ctx).Model(&operation).Where("status = ?", "pending").Update("status", "running")
	if err := claimed.Error; err != nil {
		if service.ctx.Err() == nil {
			helpers.AppLogger.Warnf("目录操作 %d 暂时无法开始，将继续重试：%v", operation.ID, err)
		}
		select {
		case <-service.ctx.Done():
		case <-time.After(2 * time.Second):
		}
		return
	}
	if claimed.RowsAffected == 0 {
		return
	}
	publishOperation(operation.ID, "running")
	result := Result{Message: "目录操作失败，请查看运行日志", ErrorCode: "INTERNAL_ERROR"}
	handler := service.handlers[operation.Kind]
	var err error
	if handler == nil {
		err = fmt.Errorf("未知目录操作：%s", operation.Kind)
	} else {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					switch cause := recovered.(type) {
					case error:
						err = fmt.Errorf("目录操作异常：%w", cause)
					case string:
						err = fmt.Errorf("目录操作异常：%s", cause)
					default:
						err = fmt.Errorf("目录操作异常，类型：%T", recovered)
					}
				}
			}()
			result, err = handler(service.ctx, &operation)
		}()
	}
	if service.ctx.Err() != nil {
		// 停止只撤销等待；已提交的检查点保留，启动后继续应用。
		service.database.Model(&operation).Update("status", "pending")
		return
	}
	status := "completed"
	if err != nil {
		status = "failed"
		if result.Message == "" {
			result.Message = "目录操作失败，请查看运行日志"
		}
		if result.ErrorCode == "" {
			result.ErrorCode = "INTERNAL_ERROR"
		}
		helpers.AppLogger.Warnf("目录操作 %d（%s）未完成：%s", operation.ID, operation.Kind, helpers.SafeLogError(err))
	}
	encoded, encodeErr := json.Marshal(result)
	if encodeErr != nil {
		helpers.AppLogger.Errorf("保存目录操作 %d 结果失败：%v", operation.ID, encodeErr)
		return
	}
	for {
		if err := service.database.Model(&operation).Updates(map[string]any{"status": status, "result_json": string(encoded)}).Error; err == nil {
			publishOperation(operation.ID, status)
			return
		} else {
			helpers.AppLogger.Errorf("保存目录操作 %d 结果失败，将继续重试：%v", operation.ID, err)
		}
		select {
		case <-service.ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

// Stop 停止接收并等待执行退出；未完成待办保留到下次启动。
func (service *Service) Stop(ctx context.Context) error {
	service.mu.Lock()
	cancel, done := service.cancel, service.done
	if cancel != nil {
		cancel()
	}
	service.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	service.mu.Lock()
	service.cancel, service.done = nil, nil
	service.mu.Unlock()
	return nil
}

func publishOperation(id uint, status string) {
	realtime.BroadcastEvent(realtime.EventDirectoryOperationChanged, map[string]any{"id": id, "status": status})
}
