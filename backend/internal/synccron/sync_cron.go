package synccron

import (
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
	apply   sync.Mutex
	entries map[uint]*syncCronEntry
}

// InitSyncCronWithError 先准备完整计划，读取或校验失败时保留现有定时任务。
func InitSyncCronWithError() error {
	syncCronState.apply.Lock()
	defer syncCronState.apply.Unlock()
	var paths []models.SyncPath
	if err := db.Db.Select("id, account_id, source_type, cron").
		Where("enable_cron = ? AND cron <> ?", true, "").Order("id ASC").Find(&paths).Error; err != nil {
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
	syncCronState.Lock()
	defer syncCronState.Unlock()
	if SyncCron == nil {
		SyncCron = cron.New()
		syncCronState.entries = nil
	}
	plan := SyncCron
	for id, entry := range entries {
		if old := syncCronState.entries[id]; old != nil && old.expression == entry.expression &&
			old.accountID == entry.accountID && old.sourceType == entry.sourceType {
			entries[id] = old
			continue
		}
		entry.entryID = plan.Schedule(entry.schedule, cron.FuncJob(func() {
			syncCronState.Lock()
			current := SyncCron == plan && syncCronState.entries[id] == entry
			syncCronState.Unlock()
			if !current {
				return
			}
			if err := AddNewSyncTask(&NewSyncTask{ID: id, AccountId: entry.accountID,
				SourceType: entry.sourceType, TaskType: SyncTaskTypeStrm}); err != nil {
				helpers.AppLogger.Errorf("定时同步目录 %d 未能加入队列：%v", id, err)
			}
		}))
		helpers.AppLogger.Infof("已设置同步目录 %d 的定时任务：%s", id, entry.expression)
	}
	for id, old := range syncCronState.entries {
		if entries[id] != old {
			plan.Remove(old.entryID)
		}
	}
	syncCronState.entries = entries
	plan.Start()
	return nil
}
