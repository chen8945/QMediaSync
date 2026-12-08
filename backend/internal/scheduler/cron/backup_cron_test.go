package synccron

import (
	"testing"
	"testing/synctest"
	"time"

	"qmediasync/internal/models"

	"github.com/robfig/cron/v3"
)

func TestBackupCronUnchangedScheduleKeepsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		previous, previousBackup, previousEntry, previousExpression := GlobalCron, backupCronPlan, backupCronEntry, backupCronExpression
		plan := cron.New()
		GlobalCron = plan
		t.Cleanup(func() {
			<-plan.Stop().Done()
			GlobalCron, backupCronPlan, backupCronEntry, backupCronExpression = previous, previousBackup, previousEntry, previousExpression
		})
		unrelated, err := plan.AddFunc("@daily", func() {})
		if err != nil {
			t.Fatal(err)
		}
		config := &models.BackupConfig{BackupEnabled: 1, BackupCron: "@every 1h"}
		if err := updateBackupCronLocked(config); err != nil {
			t.Fatal(err)
		}
		plan.Start()
		synctest.Wait()
		entry := plan.Entry(backupCronEntry)
		time.Sleep(30 * time.Minute)
		config.BackupMaxCount++
		if err := updateBackupCronLocked(config); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got := plan.Entry(entry.ID); !got.Next.Equal(entry.Next) {
			t.Fatalf("修改备份保留数量不应推迟定时备份：%v => %v", entry.Next, got.Next)
		}
		config.BackupEnabled = 0
		if err := updateBackupCronLocked(config); err != nil || len(plan.Entries()) != 1 || plan.Entry(unrelated).ID != unrelated {
			t.Fatalf("关闭备份不应影响其他任务：%v", err)
		}
	})
}
