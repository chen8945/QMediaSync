package directoryops

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"gorm.io/gorm"

	"qmediasync/internal/models"
	syncconfig "qmediasync/internal/strm/config"
)

// DeleteSyncPathPayload 是 sync_delete 目录操作的可选载荷。
// DirectoryUploadAction 支持 "detach"（默认，解绑转独立）与 "delete"（一并删除）。
type DeleteSyncPathPayload struct {
	ID                    uint   `json:"id,omitempty"`
	DirectoryUploadAction string `json:"directory_upload_action,omitempty"`
}

func (service *Service) executeSyncSave(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
	return service.executeSyncSaveWithMode(ctx, operation, false)
}

func (service *Service) executeSyncSaveWithMode(ctx context.Context, operation *models.DirectoryOperation, immediate bool) (Result, error) {
	if operation.Committed {
		return service.resumeCommitted(ctx, operation, models.ApplySyncCron, models.ApplyDirectoryUpload)
	}
	var command syncconfig.SaveSyncPathCommand
	if err := json.Unmarshal([]byte(operation.Payload), &command); err != nil {
		return Result{}, err
	}
	message := "同步目录已保存"
	configService := syncconfig.NewService(syncconfig.ServiceOptions{
		DB:                   service.database,
		CreateLocalDirectory: func(path string) error { return os.MkdirAll(path, 0o777) },
		Committed: func(tx *gorm.DB, saved *syncconfig.SaveSyncPathResult) error {
			if err := operation.Checkpoint(tx, Result{Data: saved, Message: message}); err != nil {
				return err
			}
			return models.EnqueueDirectoryApplications(tx, saved.ApplyServices...)
		},
	})
	save := configService.Save
	if immediate {
		save = configService.SaveImmediately
	}
	saved, err := save(ctx, command)
	if errors.Is(err, syncconfig.ErrScopeRequired) {
		return Result{}, ErrDeferred
	}
	if err != nil {
		result := Result{Message: "保存同步目录失败", ErrorCode: "DATABASE_SAVE_FAILED"}
		if failure, ok := errors.AsType[*syncconfig.SaveError](err); ok {
			result.Message, result.ErrorCode, result.FieldErrors = failure.Message, failure.Code, failure.FieldErrors
		}
		return result, err
	}
	return Result{Data: saved, Message: message, Warnings: saved.Warnings}, nil
}

func (service *Service) executeSyncDelete(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
	if operation.Committed {
		result, err := service.resumeCommitted(ctx, operation, models.ApplySyncCron, models.ApplyDirectoryUpload)
		if err == nil {
			models.NotifyStrmOriginsChanged()
		}
		return result, err
	}
	var payload DeleteSyncPathPayload
	if raw := strings.TrimSpace(operation.Payload); raw != "" && raw != "null" {
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return Result{Message: "删除同步目录参数无效", ErrorCode: "INVALID_REQUEST"}, err
		}
	}
	action, err := models.ParseDirectoryUploadDeleteAction(payload.DirectoryUploadAction)
	if err != nil {
		return Result{Message: err.Error(), ErrorCode: "INVALID_REQUEST"}, err
	}

	result := Result{Message: "同步目录已删除"}
	if err := models.DeleteSyncPathWithDirectoryUploadActionWithDB(ctx, service.database, operation.TargetID, action, func(tx *gorm.DB) error {
		if err := operation.Checkpoint(tx, result); err != nil {
			return err
		}
		return models.EnqueueDirectoryApplications(tx, models.ApplySyncCron, models.ApplyDirectoryUpload)
	}); err != nil {
		code := "INTERNAL_ERROR"
		if errors.Is(err, gorm.ErrRecordNotFound) {
			code = "SYNC_PATH_NOT_FOUND"
		}
		return Result{Message: "删除同步目录失败", ErrorCode: code}, err
	}
	models.NotifyStrmOriginsChanged()

	return result, nil
}
