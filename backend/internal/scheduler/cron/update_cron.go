package synccron

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/robfig/cron/v3"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
)

// UpdateCronHandler 在自动检查版本更新定时计划触发时执行。
type UpdateCronHandler func(ctx context.Context)

type updateCronHandlerBox struct {
	fn UpdateCronHandler
}

var updateCronHandler atomic.Pointer[updateCronHandlerBox]

// SetUpdateCronCallback 注册自动检查版本更新定时触发回调；传 nil 清除回调。
func SetUpdateCronCallback(fn UpdateCronHandler) {
	if fn == nil {
		updateCronHandler.Store(nil)
		return
	}
	updateCronHandler.Store(&updateCronHandlerBox{fn: fn})
}

func dispatchUpdateCronCallback(ctx context.Context) {
	box := updateCronHandler.Load()
	if box == nil || box.fn == nil {
		return
	}
	fn := box.fn
	defer func() {
		if r := recover(); r != nil && helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("定时检查版本更新回调执行时发生 panic：%v", r)
		}
	}()
	fn(ctx)
}

var (
	updateCronPlan       *cron.Cron
	updateCronEntry      cron.EntryID
	updateCronExpression string
)

// UpdateAutoUpdateCron 仅更新自动检查版本更新计划，保留其他任务及未变化计划的下次执行时间。
func UpdateAutoUpdateCron() error {
	if db.IsMaintenance(db.Db) {
		return errors.New("数据库维护期间无法应用自动检查更新定时任务")
	}
	globalCronMu.Lock()
	defer globalCronMu.Unlock()
	if db.IsMaintenance(db.Db) {
		return errors.New("数据库维护期间无法应用自动检查更新定时任务")
	}
	state := configsettings.GetUpdateSettingsState()
	return updateAutoUpdateCronLocked(state.AutoCheckUpdate, state.UpdateCheckCron)
}

func updateAutoUpdateCronLocked(autoCheck bool, rawExpression string) error {
	if GlobalCron == nil {
		return nil
	}
	if updateCronPlan != GlobalCron {
		updateCronPlan, updateCronEntry, updateCronExpression = GlobalCron, 0, ""
	}
	expression := ""
	if autoCheck {
		expression = strings.TrimSpace(rawExpression)
	}
	if expression == updateCronExpression && (expression == "" || GlobalCron.Entry(updateCronEntry).ID == updateCronEntry) {
		return nil
	}
	var entry cron.EntryID
	if expression != "" {
		cronCtx := ensureGlobalCronContextLocked()
		var err error
		entry, err = GlobalCron.AddFunc(expression, func() {
			dispatchUpdateCronCallback(cronCtx)
		})
		if err != nil {
			return err
		}
	}
	if updateCronEntry != 0 {
		GlobalCron.Remove(updateCronEntry)
	}
	updateCronEntry, updateCronExpression = entry, expression
	return nil
}
