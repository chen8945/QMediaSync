// Package directoryops 管理保存、删除和扫描目录的持久待办，等待仍由原业务入口负责。
package directoryops

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	mu         sync.Mutex
	database   *gorm.DB
	handlers   map[string]Handler
	active     map[string]bool
	ctx        context.Context
	cancel     context.CancelFunc
	wake       chan struct{}
	changed    chan struct{}
	done       chan struct{}
	workers    sync.WaitGroup
	admissions sync.WaitGroup
	gates      map[string]*admissionGate
}

var Default = &Service{}

// Start 恢复上次中断的操作，在 HTTP 服务开放前调用。
func (service *Service) Start(database *gorm.DB, handlers map[string]Handler) error {
	service.mu.Lock()
	if service.cancel != nil {
		service.mu.Unlock()
		return nil
	}
	service.ctx, service.cancel = context.WithCancel(context.Background())
	service.database = nil
	service.done = make(chan struct{})
	service.mu.Unlock()
	if err := database.Model(&models.DirectoryOperation{}).Where("status = ?", "running").Update("status", "pending").Error; err != nil {
		service.mu.Lock()
		close(service.done)
		service.cancel, service.done = nil, nil
		service.mu.Unlock()
		return err
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	service.database, service.handlers = database, handlers
	service.active = make(map[string]bool)
	service.wake = make(chan struct{}, 1)
	service.changed = make(chan struct{})
	service.gates = make(map[string]*admissionGate)
	go service.run()
	return nil
}

// Submit 先持久化待办，再通知后台；同一幂等键返回原操作。
func (service *Service) Submit(ctx context.Context, kind, resource string, target uint, key string, payload any) (*models.DirectoryOperation, error) {
	return service.submit(ctx, kind, resource, target, key, payload, nil)
}

// ErrDeferred 表示当前写入需转交后台协调，尚未执行业务提交。
var ErrDeferred = errors.New("目录写入需要后台协调")

// SubmitOrSave 在统一准入中尝试立即提交，较早未提交的业务仍按序等待。
func (service *Service) SubmitOrSave(ctx context.Context, kind, resource string, target uint, key string, payload any, immediate Handler) (*models.DirectoryOperation, error) {
	return service.submit(ctx, kind, resource, target, key, payload, immediate)
}

func (service *Service) submit(ctx context.Context, kind, resource string, target uint, key string, payload any, immediate Handler) (*models.DirectoryOperation, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if key == "" {
		key = rand.Text()
	}
	legacyHash := sha256.Sum256([]byte(kind + ":" + key))
	hash := legacyHash
	if target != 0 {
		hash = sha256.Sum256([]byte(kind + ":" + resource + ":" + key))
	}
	if target == 0 {
		resource += ":" + hex.EncodeToString(hash[:])
	}
	service.mu.Lock()
	if service.cancel == nil || service.ctx.Err() != nil || service.database == nil {
		service.mu.Unlock()
		return nil, fmt.Errorf("目录操作服务尚未准备就绪")
	}
	service.admissions.Add(1)
	service.mu.Unlock()
	defer service.admissions.Done()
	ctx, cancel := context.WithCancel(ctx)
	stopCancel := context.AfterFunc(service.ctx, cancel)
	defer func() { stopCancel(); cancel() }()
	release, err := service.acquireAdmission(ctx, resource)
	if err != nil {
		return nil, err
	}
	defer release()
	if target != 0 {
		var legacy models.DirectoryOperation
		found := service.database.WithContext(ctx).Where("key_hash = ? AND resource_key = ? AND target_id = ?", hex.EncodeToString(legacyHash[:]), resource, target).Limit(1).Find(&legacy)
		if found.Error != nil {
			return nil, found.Error
		}
		if found.RowsAffected > 0 {
			return &legacy, nil
		}
	}
	operation := &models.DirectoryOperation{Kind: kind, ResourceKey: resource, TargetID: target,
		KeyHash: hex.EncodeToString(hash[:]), Status: "pending", Payload: string(encoded)}
	created := service.database.WithContext(ctx).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key_hash"}}, DoNothing: true}).Create(operation)
	if created.Error != nil {
		return nil, created.Error
	}
	// 待办已受理，后续提交只随服务停止取消，不再绑定浏览器请求。
	ctx = service.ctx
	if err := service.database.WithContext(ctx).Where("key_hash = ?", operation.KeyHash).First(operation).Error; err != nil {
		return nil, err
	}
	if created.RowsAffected > 0 && immediate != nil {
		var earlier int64
		err = service.database.WithContext(ctx).Model(&models.DirectoryOperation{}).
			Where("resource_key = ? AND id < ? AND committed = ? AND status IN ? AND kind <> ?", resource, operation.ID, false, []string{"pending", "running"}, "directory_scan").Count(&earlier).Error
		if err == nil && earlier == 0 {
			result, saveErr := invokeHandler(ctx, immediate, operation)
			if !errors.Is(saveErr, ErrDeferred) && service.ctx.Err() == nil {
				status := "completed"
				if saveErr != nil {
					status = "failed"
					helpers.AppLogger.Warnf("目录操作 %d（%s）未完成：%s", operation.ID, operation.Kind, helpers.SafeLogError(saveErr))
				}
				encoded, encodeErr := json.Marshal(result)
				if encodeErr != nil {
					return nil, encodeErr
				}
				// 事务提交后即使请求已取消，也要保存可重放结果；检查点仍是恢复依据。
				if updateErr := service.database.Model(operation).Updates(map[string]any{"status": status, "result_json": string(encoded)}).Error; updateErr != nil {
					return nil, updateErr
				}
				operation.Status, operation.ResultJSON = status, string(encoded)
			}
		}
	}
	service.notify()
	publishOperation(operation.ID, operation.Status)
	return operation, err
}

func (service *Service) notify() {
	service.mu.Lock()
	wake := service.wake
	close(service.changed)
	service.changed = make(chan struct{})
	service.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

// WaitResult 供同步调用方等待业务结果；等待不持锁，也不反复轮询数据库。
func (service *Service) WaitResult(ctx context.Context, operation *models.DirectoryOperation) error {
	service.mu.Lock()
	runContext, database := service.ctx, service.database
	service.mu.Unlock()
	if runContext == nil || database == nil {
		return fmt.Errorf("目录操作服务尚未准备就绪")
	}
	ctx, cancel := context.WithCancel(ctx)
	stopCancel := context.AfterFunc(runContext, cancel)
	defer func() { stopCancel(); cancel() }()
	for operation.Status == "pending" || operation.Status == "running" {
		service.mu.Lock()
		changed := service.changed
		service.mu.Unlock()
		if err := database.WithContext(ctx).First(operation, operation.ID).Error; err != nil {
			return err
		}
		if operation.Status != "pending" && operation.Status != "running" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
	return nil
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
			service.admissions.Wait()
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
	if err := service.database.WithContext(service.ctx).Where("status IN ? AND updated_at < ?", []string{"completed", "failed"}, time.Now().Add(-7*24*time.Hour).UTC().UnixMilli()).Delete(&models.DirectoryOperation{}).Error; err != nil && service.ctx.Err() == nil {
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
	if isApplication(operation.Kind) {
		service.executeApplication(operation)
		return
	}
	release, gateErr := service.acquireAdmission(service.ctx, operation.ResourceKey)
	if gateErr != nil {
		return
	}
	claimed := service.database.WithContext(service.ctx).Model(&operation).Where("status = ?", "pending").Update("status", "running")
	release()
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
	if err := service.database.WithContext(service.ctx).First(&operation, operation.ID).Error; err != nil {
		service.database.Model(&models.DirectoryOperation{}).Where("id = ?", operation.ID).Update("status", "pending")
		return
	}
	publishOperation(operation.ID, "running")
	result, err := invokeHandler(service.ctx, service.handlers[operation.Kind], &operation)
	if service.ctx.Err() != nil {
		// 停止只撤销等待；已提交的检查点保留，启动后继续应用。
		service.database.Model(&operation).Update("status", "pending")
		return
	}
	status := "completed"
	if err != nil {
		status = "failed"
		helpers.AppLogger.Warnf("目录操作 %d（%s）未完成：%s", operation.ID, operation.Kind, helpers.SafeLogError(err))
	}
	encoded, encodeErr := json.Marshal(result)
	if encodeErr != nil {
		helpers.AppLogger.Errorf("保存目录操作 %d 结果失败：%v", operation.ID, encodeErr)
		status = "failed"
		encoded, _ = json.Marshal(Result{Message: "目录操作结果编码失败，请查看运行日志", ErrorCode: "INTERNAL_ERROR"})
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
	if service.done == done {
		service.cancel, service.done = nil, nil
	}
	service.mu.Unlock()
	return nil
}

func invokeHandler(ctx context.Context, handler Handler, operation *models.DirectoryOperation) (result Result, err error) {
	result = Result{Message: "目录操作失败，请查看运行日志", ErrorCode: "INTERNAL_ERROR"}
	if handler == nil {
		return result, fmt.Errorf("未知目录操作：%s", operation.Kind)
	}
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
		if err != nil {
			if result.Message == "" {
				result.Message = "目录操作失败，请查看运行日志"
			}
			if result.ErrorCode == "" {
				result.ErrorCode = "INTERNAL_ERROR"
			}
		}
	}()
	return handler(ctx, operation)
}

func publishOperation(id uint, status string) {
	realtime.BroadcastEvent(realtime.EventDirectoryOperationChanged, map[string]any{"id": id, "status": status})
}
