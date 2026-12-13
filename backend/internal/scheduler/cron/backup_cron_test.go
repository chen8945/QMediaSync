package synccron

import (
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/robfig/cron/v3"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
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

func TestBackupCronRunsSynchronouslyUnderGlobalCronStopAndGuardsMaintenance(t *testing.T) {
	previous, previousBackup, previousEntry, previousExpression := GlobalCron, backupCronPlan, backupCronEntry, backupCronExpression
	plan := cron.New()
	GlobalCron = plan
	t.Cleanup(func() {
		SetBackupCronCallback(nil)
		<-plan.Stop().Done()
		GlobalCron, backupCronPlan, backupCronEntry, backupCronExpression = previous, previousBackup, previousEntry, previousExpression
	})

	started := make(chan struct{})
	release := make(chan struct{})
	SetBackupCronCallback(func() {
		close(started)
		<-release
	})
	if err := updateBackupCronLocked(&models.BackupConfig{BackupEnabled: 1, BackupCron: "@every 1s"}); err != nil {
		t.Fatal(err)
	}
	plan.Start()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("定时备份回调未触发")
	}

	stopCtx := plan.Stop()
	select {
	case <-stopCtx.Done():
		t.Fatal("GlobalCron.Stop() 在同步备份回调退出前提前返回")
	case <-time.After(80 * time.Millisecond):
	}
	close(release)
	select {
	case <-stopCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("释放回调后 GlobalCron.Stop() 未完成")
	}

	// panic 必须被 recover 吸收而不崩溃。
	SetBackupCronCallback(func() { panic("boom") })
	dispatchBackupCronCallback()

	// 维护期间 UpdateBackupCron 必须直接拒绝。
	previousDB := db.Db
	handle := db.InitSqlite3(filepath.Join(t.TempDir(), "backup-cron-maint.db"))
	sqlDB, err := handle.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Db = previousDB
		_ = sqlDB.Close()
	})
	db.Db = handle
	if err := handle.AutoMigrate(&models.BackupConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := handle.Create(&models.BackupConfig{BackupEnabled: 1, BackupCron: "@every 1h"}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := db.BeginMaintenance(t.Context(), handle); err != nil {
		t.Fatal(err)
	}
	if err := UpdateBackupCron(); err == nil {
		t.Fatal("数据库维护期间 UpdateBackupCron 应返回错误")
	}
}
