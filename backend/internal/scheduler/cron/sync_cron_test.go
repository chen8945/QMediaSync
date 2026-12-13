package synccron

import (
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/models"
)

func setupSyncCronTest(t *testing.T) *models.SyncPath {
	t.Helper()
	previousDB, previousPlan, previousEntries := db.Db, SyncCron, syncCronState.entries
	handle, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	connection, err := handle.DB()
	if err != nil {
		t.Fatal(err)
	}
	connection.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if SyncCron != nil {
			<-SyncCron.Stop().Done()
		}
		db.Db, SyncCron, syncCronState.entries = previousDB, previousPlan, previousEntries
		connection.Close()
	})
	db.Db, SyncCron, syncCronState.entries = handle, nil, nil
	if err := handle.AutoMigrate(&models.SyncPath{}); err != nil {
		t.Fatal(err)
	}
	row := &models.SyncPath{SourceType: models.SourceType115, AccountId: 1, EnableCron: true,
		BaseCid: "fixture", SyncPathStrm: models.SyncPathStrm{Cron: "@every 1h"}}
	if err := handle.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func TestSyncCronFailedReloadKeepsScheduleAndCanRecover(t *testing.T) {
	row := setupSyncCronTest(t)
	if err := InitSyncCronWithError(); err != nil {
		t.Fatal(err)
	}
	plan, entry := SyncCron, SyncCron.Entries()[0]
	failure := errors.New("fixture: read failed")
	if err := db.Db.Callback().Query().Before("gorm:query").Register("sync-cron:read-failure", func(tx *gorm.DB) {
		tx.AddError(failure)
	}); err != nil {
		t.Fatal(err)
	}
	err := InitSyncCronWithError()
	db.Db.Callback().Query().Remove("sync-cron:read-failure")
	if !errors.Is(err, failure) || SyncCron != plan || SyncCron.Entry(entry.ID).ID != entry.ID {
		t.Fatalf("读取失败应保留原计划并返回原因：%v", err)
	}
	if err := db.Db.Model(row).Update("cron_expression", "invalid").Error; err != nil {
		t.Fatal(err)
	}
	if err := InitSyncCronWithError(); err == nil || SyncCron.Entry(entry.ID).ID != entry.ID {
		t.Fatal("无效计划不应替换原定时任务")
	}
	if err := db.Db.Model(row).Updates(map[string]any{"cron_expression": "@every 2h", "cron_enabled": false}).Error; err != nil {
		t.Fatal(err)
	}
	if err := InitSyncCronWithError(); err != nil || len(SyncCron.Entries()) != 0 {
		t.Fatalf("修复配置后应正常应用关闭状态：%v", err)
	}
	if err := db.Db.Model(row).Update("cron_enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	if err := InitSyncCronWithError(); err != nil || len(SyncCron.Entries()) != 1 {
		t.Fatalf("重新开启后应恢复定时任务：%v", err)
	}
}

func TestSyncCronUnchangedScheduleKeepsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		row := setupSyncCronTest(t)
		if err := InitSyncCronWithError(); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		entry := SyncCron.Entries()[0]
		time.Sleep(30 * time.Minute)
		if err := db.Db.Model(row).Update("local_path", "/changed").Error; err != nil {
			t.Fatal(err)
		}
		if err := InitSyncCronWithError(); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got := SyncCron.Entry(entry.ID); !got.Next.Equal(entry.Next) {
			t.Fatalf("不相关设置变化推迟了下次同步：%v => %v", entry.Next, got.Next)
		}
	})
}

func TestStopSyncCronAndMaintenanceGuard(t *testing.T) {
	setupSyncCronTest(t)
	if err := InitSyncCronWithError(); err != nil {
		t.Fatal(err)
	}
	if SyncCron == nil || len(SyncCron.Entries()) != 1 {
		t.Fatal("初始化后应存在 1 条同步定时任务")
	}

	stopCtx := StopSyncCron()
	select {
	case <-stopCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("StopSyncCron 未在超时前退出")
	}
	if SyncCron != nil {
		t.Fatal("StopSyncCron 后 SyncCron 应清空")
	}

	// 再次调用 StopSyncCron 应安全幂等并立即返回已完成 context。
	select {
	case <-StopSyncCron().Done():
	default:
		t.Fatal("空计划 StopSyncCron 应立即返回已完成 context")
	}

	// 维护期间 InitSyncCronWithError 必须拒绝且不得复活 SyncCron。
	maintDB := db.InitSqlite3(filepath.Join(t.TempDir(), "sync-cron-maint.db"))
	sqlDB, err := maintDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	prevDB := db.Db
	t.Cleanup(func() {
		db.Db = prevDB
		_ = sqlDB.Close()
	})
	db.Db = maintDB
	if _, err := db.BeginMaintenance(t.Context(), maintDB); err != nil {
		t.Fatal(err)
	}
	if err := InitSyncCronWithError(); err == nil {
		t.Fatal("数据库维护期间 InitSyncCronWithError 应返回错误")
	}
	if SyncCron != nil {
		t.Fatal("数据库维护期间不得复活 SyncCron")
	}
}
