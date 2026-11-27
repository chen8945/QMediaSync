package directoryops

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"gorm.io/gorm"

	"qmediasync/internal/models"
	syncconfig "qmediasync/internal/strm/config"
)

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
	result := Result{Message: "同步目录已删除"}
	if err := models.DeleteSyncPathWithCommit(ctx, operation.TargetID, func(tx *gorm.DB) error {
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
