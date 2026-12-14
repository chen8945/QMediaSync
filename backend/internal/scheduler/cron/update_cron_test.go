package synccron

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/robfig/cron/v3"

	"qmediasync/internal/db"
)

func TestUpdateAutoUpdateCronLifecycleAndMaintenanceGuard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		previous, previousPlan, previousEntry, previousExpr := GlobalCron, updateCronPlan, updateCronEntry, updateCronExpression
		plan := cron.New()
		GlobalCron = plan
		t.Cleanup(func() {
			<-plan.Stop().Done()
			GlobalCron, updateCronPlan, updateCronEntry, updateCronExpression = previous, previousPlan, previousEntry, previousExpr
		})

		unrelated, err := plan.AddFunc("@daily", func() {})
		if err != nil {
			t.Fatal(err)
		}
		if err := updateAutoUpdateCronLocked(true, "@every 1h"); err != nil {
			t.Fatal(err)
		}
		plan.Start()
		synctest.Wait()

		entry := plan.Entry(updateCronEntry)
		if entry.ID == 0 {
			t.Fatal("开启自动检查更新后未注册 cron 任务")
		}
		time.Sleep(20 * time.Minute)
		// 表达式未变化时不得推迟下一次执行时间
		if err := updateAutoUpdateCronLocked(true, "  @every 1h "); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got := plan.Entry(entry.ID); !got.Next.Equal(entry.Next) {
			t.Fatalf("未变更定时表达式不应推迟执行：%v => %v", entry.Next, got.Next)
		}

		// 修改表达式时替换旧任务
		if err := updateAutoUpdateCronLocked(true, "@every 30m"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if updateCronEntry == entry.ID || plan.Entry(entry.ID).ID != 0 {
			t.Fatal("更新 Cron 表达式后应移除旧任务并创建新任务")
		}

		// 关闭自动检查仅移除更新检查任务，不影响无关任务
		if err := updateAutoUpdateCronLocked(false, "@every 30m"); err != nil {
			t.Fatal(err)
		}
		if len(plan.Entries()) != 1 || plan.Entry(unrelated).ID != unrelated {
			t.Fatalf("关闭自动检查不应影响其他定时任务，当前 entries=%d", len(plan.Entries()))
		}
	})

	t.Run("回调触发与panic吸收及维护期拦截", func(t *testing.T) {
		previous, previousPlan, previousEntry, previousExpr := GlobalCron, updateCronPlan, updateCronEntry, updateCronExpression
		plan := cron.New()
		GlobalCron = plan
		t.Cleanup(func() {
			SetUpdateCronCallback(nil)
			<-plan.Stop().Done()
			GlobalCron, updateCronPlan, updateCronEntry, updateCronExpression = previous, previousPlan, previousEntry, previousExpr
		})

		called := make(chan struct{})
		SetUpdateCronCallback(func(ctx context.Context) {
			if ctx != nil {
				close(called)
			}
		})
		if err := updateAutoUpdateCronLocked(true, "@every 1s"); err != nil {
			t.Fatal(err)
		}
		plan.Start()
		select {
		case <-called:
		case <-time.After(3 * time.Second):
			t.Fatal("定时检查更新回调未触发")
		}

		// panic 必须被 recover 吸收而不使调度器崩溃
		SetUpdateCronCallback(func(context.Context) { panic("boom") })
		dispatchUpdateCronCallback(t.Context())

		previousDB := db.Db
		handle := db.InitSqlite3(filepath.Join(t.TempDir(), "update-cron-maint.db"))
		sqlDB, err := handle.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			db.Db = previousDB
			_ = sqlDB.Close()
		})
		db.Db = handle
		if _, err := db.BeginMaintenance(t.Context(), handle); err != nil {
			t.Fatal(err)
		}
		if err := UpdateAutoUpdateCron(); err == nil {
			t.Fatal("数据库维护期间 UpdateAutoUpdateCron 应返回错误")
		}
	})
}
