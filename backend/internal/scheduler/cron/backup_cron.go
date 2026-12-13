package synccron

import (
	"errors"
	"sync/atomic"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"

	"github.com/robfig/cron/v3"
)

// BackupCronHandler 在自动备份定时计划触发时执行。
type BackupCronHandler func()

type backupCronHandlerBox struct {
	fn BackupCronHandler
}

var backupCronHandler atomic.Pointer[backupCronHandlerBox]

// SetBackupCronCallback 注册定时自动备份触发回调；传 nil 清除回调。
func SetBackupCronCallback(fn BackupCronHandler) {
	if fn == nil {
		backupCronHandler.Store(nil)
		return
	}
	backupCronHandler.Store(&backupCronHandlerBox{fn: fn})
}

func dispatchBackupCronCallback() {
	box := backupCronHandler.Load()
	if box == nil || box.fn == nil {
		return
	}
	fn := box.fn
	defer func() {
		if r := recover(); r != nil && helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("定时备份回调执行时发生 panic：%v", r)
		}
	}()
	fn()
}

var backupCronPlan *cron.Cron
var backupCronEntry cron.EntryID
var backupCronExpression string

// UpdateBackupCron 仅更新自动备份计划，保留其他任务及未变化计划的下次执行时间。
func UpdateBackupCron() error {
	if db.IsMaintenance(db.Db) {
		return errors.New("数据库维护期间无法应用自动备份定时任务")
	}
	var config models.BackupConfig
	if err := db.Db.First(&config).Error; err != nil {
		return err
	}
	globalCronMu.Lock()
	defer globalCronMu.Unlock()
	if db.IsMaintenance(db.Db) {
		return errors.New("数据库维护期间无法应用自动备份定时任务")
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
			if helpers.AppLogger != nil {
				helpers.AppLogger.Info("开始执行定时自动备份")
			}
			dispatchBackupCronCallback()
		})
		if err != nil {
			return err
		}
	}
	GlobalCron.Remove(backupCronEntry)
	backupCronEntry, backupCronExpression = entry, expression
	return nil
}
