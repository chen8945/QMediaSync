package directoryops

import (
	"context"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func isApplication(kind string) bool {
	return kind == models.ApplySyncCron || kind == models.ApplyScrapeCron || kind == models.ApplyDirectoryUpload
}

// 覆盖集合在读取运行配置前固定；本轮开始后的保存留给下一轮。
func (service *Service) executeApplication(operation models.DirectoryOperation) {
	var err error
	defer func() {
		if err != nil && service.ctx.Err() == nil {
			helpers.AppLogger.Warnf("运行配置 %s 应用未完成，将重试：%s", operation.Kind, helpers.SafeLogError(err))
			select {
			case <-service.ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}()
	var ids []uint
	if err = service.database.WithContext(service.ctx).Model(&models.DirectoryOperation{}).
		Where("kind = ? AND status = ?", operation.Kind, "pending").Order("id ASC").Limit(256).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
		return
	}
	result := service.database.WithContext(service.ctx).Model(&models.DirectoryOperation{}).Where("id IN ? AND status = ?", ids, "pending").Update("status", "running")
	if err = result.Error; err != nil || result.RowsAffected == 0 {
		return
	}
	_, err = invokeHandler(service.ctx, service.handlers[operation.Kind], &operation)
	if err == nil && service.ctx.Err() == nil {
		if err = service.database.Model(&models.DirectoryOperation{}).Where("id IN ?", ids).Update("status", "completed").Error; err == nil {
			return
		}
	}
	// 应用失败始终保留待办，不进入业务失败终态或七天清理。
	for {
		err := service.database.WithContext(context.Background()).Model(&models.DirectoryOperation{}).Where("id IN ?", ids).Update("status", "pending").Error
		if err == nil || service.ctx.Err() != nil {
			return
		}
		helpers.AppLogger.Warnf("保存运行配置重试状态失败：%s", helpers.SafeLogError(err))
		select {
		case <-service.ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}
