package settings

import (
	"fmt"

	"qmediasync/internal/models"
)

// UpdateBackupConfig 在统一配置写锁下持久化备份配置并刷新运行时配置快照。
func UpdateBackupConfig(service *models.BackupService, config *models.BackupConfig) error {
	if service == nil {
		return fmt.Errorf("备份服务未初始化")
	}
	if config == nil {
		return fmt.Errorf("备份配置不能为空")
	}
	return withSettingsWriteLock(func() error {
		if err := service.SaveBackupConfig(config); err != nil {
			return err
		}
		publishCurrentConfigRuntimeSnapshotLocked()
		return nil
	})
}
