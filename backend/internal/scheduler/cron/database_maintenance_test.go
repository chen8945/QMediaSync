package synccron

import (
	"context"
	"testing"

	"qmediasync/internal/database/cleanup"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func TestRunDailyDatabaseMaintenanceRunsCleanupAfterRepair(t *testing.T) {
	origCleanup := runScheduledDatabaseCleanup
	t.Cleanup(func() { runScheduledDatabaseCleanup = origCleanup })

	if err := db.Db.AutoMigrate(&models.Migrator{}); err != nil {
		t.Fatalf("迁移 migrator 表失败: %v", err)
	}
	if err := db.Db.Where("1 = 1").Delete(&models.Migrator{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(&models.Migrator{SchemaVersion: models.MaxVersionCode}).Error; err != nil {
		t.Fatal(err)
	}

	called := 0
	runScheduledDatabaseCleanup = func(ctx context.Context) (cleanup.CleanupResult, error) {
		called++
		return cleanup.CleanupResult{TotalDeleted: 3, Summary: "清理完成，共清理 3 条无用历史记录"}, nil
	}

	runDailyDatabaseMaintenance(t.Context())
	if called != 1 {
		t.Fatalf("每日数据库维护未触发定时清理：called=%d", called)
	}

	// 并发/维护冲突时静默跳过，不崩溃不重试死循环。
	runScheduledDatabaseCleanup = func(ctx context.Context) (cleanup.CleanupResult, error) {
		called++
		return cleanup.CleanupResult{}, cleanup.ErrCleanupInProgress
	}
	runDailyDatabaseMaintenance(t.Context())
	if called != 2 {
		t.Fatalf("冲突分支应执行一次并安全返回：called=%d", called)
	}

	// 已取消的上下文应立即短路。
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	runDailyDatabaseMaintenance(canceledCtx)
	if called != 2 {
		t.Fatalf("已取消上下文不应再次执行清理：called=%d", called)
	}

	// 数据库未初始化（db.Db == nil）时应安全跳过，不得 panic 也不触发清理。
	origDB := db.Db
	db.Db = nil
	t.Cleanup(func() { db.Db = origDB })
	runDailyDatabaseMaintenance(t.Context())
	if called != 2 {
		t.Fatalf("db.Db 为 nil 时不应触发清理：called=%d", called)
	}
}
