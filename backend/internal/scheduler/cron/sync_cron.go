package synccron

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"

	"github.com/robfig/cron/v3"
)

type syncCronEntry struct {
	expression string
	accountID  uint
	sourceType models.SourceType
	schedule   cron.Schedule
	entryID    cron.EntryID
}

var syncCronState struct {
	sync.Mutex
	apply    sync.Mutex
	entries  map[uint]*syncCronEntry
	revision uint64
}

// InitSyncCronWithError 先准备完整计划，读取或校验失败时保留现有定时任务。
func InitSyncCronWithError() error {
	if db.IsMaintenance(db.Db) {
		return errors.New("数据库维护期间无法应用同步目录定时任务")
	}
	syncCronState.Lock()
	syncCronState.revision++
	revision := syncCronState.revision
	syncCronState.Unlock()
	var paths []models.SyncPath
	if err := db.Db.Select("id, account_id, source_type, cron_expression").
		Where("cron_enabled = ? AND cron_expression <> ?", true, "").Order("id ASC").Find(&paths).Error; err != nil {
		return fmt.Errorf("读取同步目录定时设置失败：%w", err)
	}
	entries := make(map[uint]*syncCronEntry, len(paths))
	for _, path := range paths {
		schedule, err := cron.ParseStandard(path.Cron)
		if err != nil {
			return fmt.Errorf("同步目录 %d 的定时表达式无效：%w", path.ID, err)
		}
		entries[path.ID] = &syncCronEntry{expression: path.Cron, accountID: path.AccountId, sourceType: path.SourceType, schedule: schedule}
	}
	syncCronState.apply.Lock()
	defer syncCronState.apply.Unlock()
	syncCronState.Lock()
	if db.IsMaintenance(db.Db) {
		syncCronState.Unlock()
		return errors.New("数据库维护期间无法应用同步目录定时任务")
	}
	if revision != syncCronState.revision {
		syncCronState.Unlock()
		return fmt.Errorf("同步定时应用已被后续重载替代")
	}
	plan, previous := SyncCron, syncCronState.entries
	syncCronState.Unlock()
	if plan == nil {
		plan = cron.New()
		previous = nil
	}
	var added []cron.EntryID
	for id, entry := range entries {
		if old := previous[id]; old != nil && old.expression == entry.expression &&
			old.accountID == entry.accountID && old.sourceType == entry.sourceType {
			entries[id] = old
			continue
		}
		entry.entryID = plan.Schedule(entry.schedule, cron.FuncJob(func() {
			syncCronState.Lock()
			current := SyncCron == plan && syncCronState.entries[id] == entry
			syncCronState.Unlock()
			if !current || db.IsMaintenance(db.Db) {
				return
			}
			if err := AddNewSyncTask(&NewSyncTask{ID: id, AccountId: entry.accountID,
				SourceType: entry.sourceType, TaskType: SyncTaskTypeStrm}); err != nil {
				helpers.AppLogger.Errorf("定时同步目录 %d 未能加入队列：%v", id, err)
			}
		}))
		added = append(added, entry.entryID)
		helpers.AppLogger.Infof("已设置同步目录 %d 的定时任务：%s", id, entry.expression)
	}
	syncCronState.Lock()
	if db.IsMaintenance(db.Db) {
		syncCronState.Unlock()
		for _, id := range added {
			plan.Remove(id)
		}
		return errors.New("数据库维护期间无法应用同步目录定时任务")
	}
	if revision != syncCronState.revision {
		syncCronState.Unlock()
		for _, id := range added {
			plan.Remove(id)
		}
		return fmt.Errorf("同步定时应用已被后续重载替代")
	}
	SyncCron, syncCronState.entries = plan, entries
	syncCronState.Unlock()
	for id, old := range previous {
		if entries[id] != old {
			plan.Remove(old.entryID)
		}
	}
	plan.Start()
	return nil
}

// StopSyncCron 失效旧计划及准备中的候选；等待回调退出在调用方锁外完成。
func StopSyncCron() context.Context {
	syncCronState.apply.Lock()
	defer syncCronState.apply.Unlock()
	syncCronState.Lock()
	syncCronState.revision++
	old := SyncCron
	SyncCron = nil
	syncCronState.entries = nil
	syncCronState.Unlock()
	if old != nil {
		return old.Stop()
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}
