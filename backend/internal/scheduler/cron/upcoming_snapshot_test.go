package synccron

import (
	"testing"
	"time"

	"github.com/robfig/cron/v3"

	"qmediasync/internal/models"
)

func TestSnapshotUpcomingEntriesCollectsBusinessAndDailyMaintenanceOnly(t *testing.T) {
	globalCronMu.Lock()
	oldGlobal := GlobalCron
	oldStrmPlan, oldStrmEntry, oldStrmExpr := strmCronPlan, strmCronEntry, strmCronExpression
	oldBackupPlan, oldBackupEntry, oldBackupExpr := backupCronPlan, backupCronEntry, backupCronExpression
	oldUpdatePlan, oldUpdateEntry, oldUpdateExpr := updateCronPlan, updateCronEntry, updateCronExpression
	oldMediaEntries := mediaLibraryCronEntries
	oldMediaExprs := mediaLibraryCronExpressions
	oldSyncCleanup, oldDBMaint := syncCleanupCronEntry, dbMaintenanceCronEntry
	globalCronMu.Unlock()

	syncCronState.Lock()
	oldSyncPlan, oldSyncEntries := SyncCron, syncCronState.entries
	syncCronState.Unlock()

	scrapeCronState.Lock()
	oldScrapePlan, oldScrapeEntries := scrapeCronState.current, scrapeCronState.entries
	scrapeCronState.Unlock()

	t.Cleanup(func() {
		globalCronMu.Lock()
		if GlobalCron != nil && GlobalCron != oldGlobal {
			GlobalCron.Stop()
		}
		GlobalCron = oldGlobal
		strmCronPlan, strmCronEntry, strmCronExpression = oldStrmPlan, oldStrmEntry, oldStrmExpr
		backupCronPlan, backupCronEntry, backupCronExpression = oldBackupPlan, oldBackupEntry, oldBackupExpr
		updateCronPlan, updateCronEntry, updateCronExpression = oldUpdatePlan, oldUpdateEntry, oldUpdateExpr
		mediaLibraryCronEntries = oldMediaEntries
		mediaLibraryCronExpressions = oldMediaExprs
		syncCleanupCronEntry, dbMaintenanceCronEntry = oldSyncCleanup, oldDBMaint
		globalCronMu.Unlock()

		syncCronState.Lock()
		if SyncCron != nil && SyncCron != oldSyncPlan {
			SyncCron.Stop()
		}
		SyncCron, syncCronState.entries = oldSyncPlan, oldSyncEntries
		syncCronState.Unlock()

		scrapeCronState.Lock()
		if scrapeCronState.current != nil && scrapeCronState.current != oldScrapePlan {
			scrapeCronState.current.Stop()
		}
		scrapeCronState.current, scrapeCronState.entries = oldScrapePlan, oldScrapeEntries
		scrapeCronState.Unlock()
	})

	gPlan := cron.New()
	strmID, _ := gPlan.AddFunc("0 2 * * *", func() {})
	embyID, _ := gPlan.AddFunc("*/30 * * * *", func() {})
	backupID, _ := gPlan.AddFunc("0 3 * * *", func() {})
	updateID, _ := gPlan.AddFunc("0 5 * * *", func() {})
	cleanupID, _ := gPlan.AddFunc("0 0 * * *", func() {})
	dbMaintID, _ := gPlan.AddFunc("0 4 * * *", func() {})
	// 高频内部维护任务不挂入公开条目变量，不应出现在快照中
	_, _ = gPlan.AddFunc("*/2 * * * *", func() {})

	globalCronMu.Lock()
	GlobalCron = gPlan
	strmCronPlan, strmCronEntry, strmCronExpression = gPlan, strmID, "0 2 * * *"
	mediaLibraryCronEntries = map[models.MediaServerType]cron.EntryID{models.MediaServerEmby: embyID}
	mediaLibraryCronExpressions = map[models.MediaServerType]string{models.MediaServerEmby: "*/30 * * * *"}
	backupCronPlan, backupCronEntry, backupCronExpression = gPlan, backupID, "0 3 * * *"
	updateCronPlan, updateCronEntry, updateCronExpression = gPlan, updateID, "0 5 * * *"
	syncCleanupCronEntry = cleanupID
	dbMaintenanceCronEntry = dbMaintID
	globalCronMu.Unlock()

	syncSched, _ := cron.ParseStandard("15 1 * * *")
	sPlan := cron.New()
	sEntryID := sPlan.Schedule(syncSched, cron.FuncJob(func() {}))
	syncCronState.Lock()
	SyncCron = sPlan
	syncCronState.entries = map[uint]*syncCronEntry{
		11: {expression: "15 1 * * *", schedule: syncSched, entryID: sEntryID},
	}
	syncCronState.Unlock()

	scrapeSched, _ := cron.ParseStandard("45 6 * * *")
	scPlan := cron.New()
	scEntryID := scPlan.Schedule(scrapeSched, cron.FuncJob(func() {}))
	scrapeCronState.Lock()
	scrapeCronState.current = scPlan
	scrapeCronState.entries = map[uint]*scrapeCronEntry{
		22: {expression: "45 6 * * *", schedule: scrapeSched, entryID: scEntryID},
	}
	scrapeCronState.Unlock()

	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	got := SnapshotUpcomingEntries(now)
	if len(got) != 8 {
		t.Fatalf("SnapshotUpcomingEntries 数量 = %d，期望 8：%#v", len(got), got)
	}

	seen := make(map[UpcomingCronKind]UpcomingCronEntry, len(got))
	for _, entry := range got {
		if entry.NextRunAt.IsZero() || !entry.NextRunAt.After(now) {
			t.Fatalf("任务 %s NextRunAt 非法：%v", entry.Kind, entry.NextRunAt)
		}
		seen[entry.Kind] = entry
	}
	for _, wantKind := range []UpcomingCronKind{
		UpcomingKindStrmGlobal,
		UpcomingKindStrmPath,
		UpcomingKindScrapePath,
		UpcomingKindMediaLibrary,
		UpcomingKindBackup,
		UpcomingKindUpdate,
		UpcomingKindSyncCleanup,
		UpcomingKindDBMaintenance,
	} {
		if _, ok := seen[wantKind]; !ok {
			t.Fatalf("快照缺少任务类别 %s", wantKind)
		}
	}
	if seen[UpcomingKindStrmPath].TargetID != 11 || seen[UpcomingKindScrapePath].TargetID != 22 {
		t.Fatalf("路径 ID 异常：strm=%+v scrape=%+v", seen[UpcomingKindStrmPath], seen[UpcomingKindScrapePath])
	}

	// StopGlobalCron 停止全局调度器后，全局任务不得继续残留在快照中
	<-StopGlobalCron().Done()
	afterStop := SnapshotUpcomingEntries(now)
	if len(afterStop) != 2 {
		t.Fatalf("StopGlobalCron 后快照应仅剩同步与刮削目录共 2 项，实际 %d 项：%#v", len(afterStop), afterStop)
	}
}
