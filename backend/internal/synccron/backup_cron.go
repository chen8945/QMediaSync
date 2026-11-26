package synccron

import (
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"

	"github.com/robfig/cron/v3"
)

var backupCronPlan *cron.Cron
var backupCronEntry cron.EntryID
var backupCronExpression string

// UpdateBackupCron 仅更新自动备份计划，保留其他任务及未变化计划的下次执行时间。
func UpdateBackupCron() error {
	globalCronMu.Lock()
	defer globalCronMu.Unlock()
	var config models.BackupConfig
	if err := db.Db.First(&config).Error; err != nil {
		return err
	}
	return updateBackupCronLocked(&config)
}

func updateBackupCronLocked(config *models.BackupConfig) error {
	if GlobalCron == nil {
		return nil
	}
	if backupCronPlan != GlobalCron {
		backupCronPlan, backupCronEntry, backupCronExpression = GlobalCron, 0, ""
	}
	expression := ""
	if config.BackupEnabled != 0 {
		expression = config.BackupCron
	}
	if expression == backupCronExpression {
		return nil
	}
	var entry cron.EntryID
	if expression != "" {
		var err error
		entry, err = GlobalCron.AddFunc(expression, func() {
			helpers.AppLogger.Info("开始执行定时自动备份")
			helpers.Publish(helpers.BackupCronEevent, nil)
		})
		if err != nil {
			return err
		}
	}
	GlobalCron.Remove(backupCronEntry)
	backupCronEntry, backupCronExpression = entry, expression
	return nil
}
