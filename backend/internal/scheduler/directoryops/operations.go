package directoryops

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	synccron "qmediasync/internal/scheduler/cron"
	scrapeconfig "qmediasync/internal/scrape/config"
	directoryupload "qmediasync/internal/strm/upload"
)

// StartDefault 恢复业务操作和三个独立的配置应用服务。
func (service *Service) StartDefault(database *gorm.DB) error {
	return service.Start(database, map[string]Handler{
		"sync_save": service.executeSyncSave, "sync_delete": service.executeSyncDelete,
		"directory_scan": service.executeDirectoryScan, "scrape_save": service.executeScrapeSave,
		"sync_toggle": service.executeDirectoryToggle, "scrape_toggle": service.executeDirectoryToggle,
		"scrape_delete": service.executeScrapeDelete,
		models.ApplySyncCron: func(context.Context, *models.DirectoryOperation) (Result, error) {
			return Result{}, synccron.InitSyncCronWithError()
		},
		models.ApplyScrapeCron: func(context.Context, *models.DirectoryOperation) (Result, error) {
			return Result{}, synccron.InitScrapeCronWithError()
		},
		models.ApplyDirectoryUpload: func(context.Context, *models.DirectoryOperation) (Result, error) {
			return Result{}, directoryupload.ReloadDirectoryUploadServiceWithError()
		},
	})
}

// TrySave 执行已确认无需等待的业务；实际执行复用后台入口。
func (service *Service) TrySave(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
	switch operation.Kind {
	case "sync_toggle", "scrape_toggle":
		return service.executeDirectoryToggle(ctx, operation)
	case "sync_save":
		return service.executeSyncSaveWithMode(ctx, operation, true)
	case "scrape_save":
		var command scrapeconfig.SaveCommand
		if err := json.Unmarshal([]byte(operation.Payload), &command); err != nil {
			return Result{}, err
		}
		if command.SourceType != models.SourceType115 {
			return service.executeScrapeSave(ctx, operation)
		}
	}
	return Result{}, ErrDeferred
}

// 旧版本已提交的操作只登记基于当前数据库的应用，不重放保存时路径。
func (service *Service) resumeCommitted(ctx context.Context, operation *models.DirectoryOperation, kinds ...string) (Result, error) {
	result, err := checkpointResult(operation)
	if err != nil {
		return result, err
	}
	for {
		err = service.database.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return models.EnqueueDirectoryApplications(tx, kinds...)
		})
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		helpers.AppLogger.Warnf("恢复目录操作 %d 的配置应用失败，将重试：%s", operation.ID, helpers.SafeLogError(err))
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	if err == nil && operation.Kind == "sync_save" {
		var saved struct {
			Data struct {
				OriginsChanged bool `json:"origins_changed"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(operation.ResultJSON), &saved); err != nil {
			return result, err
		}
		if saved.Data.OriginsChanged {
			models.NotifyStrmOriginsChanged()
		}
	}
	return result, err
}

func checkpointResult(operation *models.DirectoryOperation) (Result, error) {
	var result Result
	err := json.Unmarshal([]byte(operation.ResultJSON), &result)
	return result, err
}

func (service *Service) executeDirectoryToggle(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
	result := Result{Message: "定时开关已更新"}
	kind := models.ApplyScrapeCron
	if operation.Kind == "sync_toggle" {
		kind = models.ApplySyncCron
	}
	if operation.Committed {
		return service.resumeCommitted(ctx, operation, kind)
	}
	var requested struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.Unmarshal([]byte(operation.Payload), &requested); err != nil {
		return result, err
	}
	if err := service.database.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var model any
		var enabled bool
		if operation.Kind == "sync_toggle" {
			var path models.SyncPath
			if err := tx.First(&path, operation.TargetID).Error; err != nil {
				return err
			}
			model, enabled = &path, !path.EnableCron
		} else {
			var path models.ScrapePath
			if err := tx.First(&path, operation.TargetID).Error; err != nil {
				return err
			}
			model, enabled = &path, !path.EnableCron
		}
		if requested.Enabled != nil {
			enabled = *requested.Enabled
		}
		if err := tx.Model(model).Update("cron_enabled", enabled).Error; err != nil {
			return err
		}
		if operation.Kind == "sync_toggle" {
			result.Message = "定时同步已关闭"
			if enabled {
				result.Message = "定时同步已开启"
			}
		} else {
			result.Message = "定时刮削状态已切换"
		}
		if err := operation.Checkpoint(tx, result); err != nil {
			return err
		}
		return models.EnqueueDirectoryApplications(tx, kind)
	}); err != nil {
		return Result{Message: "更新定时开关失败", ErrorCode: "INTERNAL_ERROR"}, err
	}
	return result, nil
}
