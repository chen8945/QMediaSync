package synccron

import (
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"qmediasync/internal/models"
)

// UpcomingCronKind 标识首页「即将运行」卡片聚合的定时任务类别。
type UpcomingCronKind string

const (
	UpcomingKindStrmGlobal    UpcomingCronKind = "strm_global"
	UpcomingKindStrmPath      UpcomingCronKind = "strm_path"
	UpcomingKindScrapePath    UpcomingCronKind = "scrape_path"
	UpcomingKindMediaLibrary  UpcomingCronKind = "media_library"
	UpcomingKindBackup        UpcomingCronKind = "backup"
	UpcomingKindUpdate        UpcomingCronKind = "update"
	UpcomingKindSyncCleanup   UpcomingCronKind = "sync_cleanup"
	UpcomingKindDBMaintenance UpcomingCronKind = "db_maintenance"
)

// UpcomingCronEntry 描述调度器中当前生效的单条定时任务下次触发快照（只读、无锁、不访问数据库）。
type UpcomingCronEntry struct {
	Kind        UpcomingCronKind
	TargetID    uint
	MediaServer models.MediaServerType
	Expression  string
	NextRunAt   time.Time
}

func resolveCronEntryNext(plan *cron.Cron, entryID cron.EntryID, fallbackSchedule cron.Schedule, now time.Time) time.Time {
	if plan != nil && entryID != 0 {
		entry := plan.Entry(entryID)
		if entry.ID == entryID {
			if !entry.Next.IsZero() {
				return entry.Next
			}
			if entry.Schedule != nil {
				return entry.Schedule.Next(now)
			}
		}
	}
	if fallbackSchedule != nil {
		return fallbackSchedule.Next(now)
	}
	return time.Time{}
}

// SnapshotUpcomingEntries 分别在各调度器短锁内采样已注册的业务定时任务及低频每日维护任务，
// 绝不交叉持锁或在锁内查库。
func SnapshotUpcomingEntries(now time.Time) []UpcomingCronEntry {
	if now.IsZero() {
		now = time.Now()
	}

	var result []UpcomingCronEntry

	// 1. GlobalCron（全局 STRM、媒体库、自动备份、自动检查更新、每日 0 点日志清理、每日 4 点数据库维护）
	globalCronMu.Lock()
	plan := GlobalCron
	if plan != nil {
		if strmCronPlan == plan && strmCronEntry != 0 && strings.TrimSpace(strmCronExpression) != "" {
			if next := resolveCronEntryNext(plan, strmCronEntry, nil, now); !next.IsZero() {
				result = append(result, UpcomingCronEntry{
					Kind:       UpcomingKindStrmGlobal,
					Expression: strings.TrimSpace(strmCronExpression),
					NextRunAt:  next,
				})
			}
		}
		for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
			entryID, ok := mediaLibraryCronEntries[kind]
			if !ok || entryID == 0 {
				continue
			}
			if next := resolveCronEntryNext(plan, entryID, nil, now); !next.IsZero() {
				result = append(result, UpcomingCronEntry{
					Kind:        UpcomingKindMediaLibrary,
					MediaServer: kind,
					Expression:  strings.TrimSpace(mediaLibraryCronExpressions[kind]),
					NextRunAt:   next,
				})
			}
		}
		if backupCronPlan == plan && backupCronEntry != 0 && strings.TrimSpace(backupCronExpression) != "" {
			if next := resolveCronEntryNext(plan, backupCronEntry, nil, now); !next.IsZero() {
				result = append(result, UpcomingCronEntry{
					Kind:       UpcomingKindBackup,
					Expression: strings.TrimSpace(backupCronExpression),
					NextRunAt:  next,
				})
			}
		}
		if updateCronPlan == plan && updateCronEntry != 0 && strings.TrimSpace(updateCronExpression) != "" {
			if next := resolveCronEntryNext(plan, updateCronEntry, nil, now); !next.IsZero() {
				result = append(result, UpcomingCronEntry{
					Kind:       UpcomingKindUpdate,
					Expression: strings.TrimSpace(updateCronExpression),
					NextRunAt:  next,
				})
			}
		}
		if syncCleanupCronEntry != 0 {
			if next := resolveCronEntryNext(plan, syncCleanupCronEntry, nil, now); !next.IsZero() {
				result = append(result, UpcomingCronEntry{
					Kind:       UpcomingKindSyncCleanup,
					Expression: "0 0 * * *",
					NextRunAt:  next,
				})
			}
		}
		if dbMaintenanceCronEntry != 0 {
			if next := resolveCronEntryNext(plan, dbMaintenanceCronEntry, nil, now); !next.IsZero() {
				result = append(result, UpcomingCronEntry{
					Kind:       UpcomingKindDBMaintenance,
					Expression: "0 4 * * *",
					NextRunAt:  next,
				})
			}
		}
	}
	globalCronMu.Unlock()

	// 2. SyncCron（各同步目录自定义定时）
	type pathSnapshot struct {
		id         uint
		expression string
		entryID    cron.EntryID
		schedule   cron.Schedule
	}
	syncCronState.Lock()
	syncPlan := SyncCron
	syncItems := make([]pathSnapshot, 0, len(syncCronState.entries))
	for id, item := range syncCronState.entries {
		if item == nil {
			continue
		}
		syncItems = append(syncItems, pathSnapshot{
			id:         id,
			expression: strings.TrimSpace(item.expression),
			entryID:    item.entryID,
			schedule:   item.schedule,
		})
	}
	syncCronState.Unlock()

	for _, item := range syncItems {
		if next := resolveCronEntryNext(syncPlan, item.entryID, item.schedule, now); !next.IsZero() {
			result = append(result, UpcomingCronEntry{
				Kind:       UpcomingKindStrmPath,
				TargetID:   item.id,
				Expression: item.expression,
				NextRunAt:  next,
			})
		}
	}

	// 3. ScrapeCron（各刮削目录定时）
	scrapeCronState.Lock()
	scrapePlan := scrapeCronState.current
	scrapeItems := make([]pathSnapshot, 0, len(scrapeCronState.entries))
	for id, item := range scrapeCronState.entries {
		if item == nil {
			continue
		}
		scrapeItems = append(scrapeItems, pathSnapshot{
			id:         id,
			expression: strings.TrimSpace(item.expression),
			entryID:    item.entryID,
			schedule:   item.schedule,
		})
	}
	scrapeCronState.Unlock()

	for _, item := range scrapeItems {
		if next := resolveCronEntryNext(scrapePlan, item.entryID, item.schedule, now); !next.IsZero() {
			result = append(result, UpcomingCronEntry{
				Kind:       UpcomingKindScrapePath,
				TargetID:   item.id,
				Expression: item.expression,
				NextRunAt:  next,
			})
		}
	}

	return result
}
