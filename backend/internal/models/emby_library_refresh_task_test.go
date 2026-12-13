package models

import (
	"errors"
	"reflect"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
)

func TestCreateEmbyLibraryRefreshTaskIfAbsentDoesNotAbortAfterDuplicate(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	created, err := createEmbyLibraryRefreshTaskIfAbsent(db.Db, &EmbyLibraryRefreshTask{TaskKey: "item:1", LibraryId: "lib-movie"})
	if err != nil {
		t.Fatalf("首次创建刷新任务失败: %v", err)
	}
	if !created {
		t.Fatal("首次创建应返回 created")
	}
	created, err = createEmbyLibraryRefreshTaskIfAbsent(db.Db, &EmbyLibraryRefreshTask{TaskKey: "item:1", LibraryId: "lib-movie"})
	if err != nil {
		t.Fatalf("重复创建刷新任务失败: %v", err)
	}
	if created {
		t.Fatal("重复创建不应新增刷新任务")
	}
	var total int64
	if err := db.Db.Model(&EmbyLibraryRefreshTask{}).Where("task_key = ?", "item:1").Count(&total).Error; err != nil {
		t.Fatalf("统计刷新任务失败: %v", err)
	}
	if total != 1 {
		t.Fatalf("刷新任务数量 = %d，期望 1", total)
	}
}

func TestMergeSyncPathIds(t *testing.T) {
	got := mergeSyncPathIds([]uint{3, 1, 3}, []uint{2, 1})
	want := []uint{1, 2, 3}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("合并后的 sync_path_id = %v，期望 %v", got, want)
	}
}

func TestCancelAbsorbedEmbyItemTasksRequiresAllItemsPending(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	pendingTask := newPendingEmbyItemRefreshTask(EmbyRefreshTarget{
		TargetType:        EmbyRefreshTargetTypeItem,
		ItemID:            "pending-item",
		FallbackLibraryId: "lib-movie",
	}, 10, now)
	completedTask := newPendingEmbyItemRefreshTask(EmbyRefreshTarget{
		TargetType:        EmbyRefreshTargetTypeItem,
		ItemID:            "completed-item",
		FallbackLibraryId: "lib-movie",
	}, 10, now)
	completedTask.Status = EmbyLibraryRefreshStatusCompleted
	if err := db.Db.Create([]*EmbyLibraryRefreshTask{pendingTask, completedTask}).Error; err != nil {
		t.Fatalf("创建 item 刷新任务失败: %v", err)
	}

	err := db.Db.Transaction(func(tx *gorm.DB) error {
		return cancelAbsorbedEmbyItemTasksWithDB(tx, []*EmbyLibraryRefreshTask{pendingTask, completedTask}, "lib-movie")
	})
	if !errors.Is(err, errEmbyRefreshTasksChanged) {
		t.Fatalf("取消数量不一致错误=%v，期望 errEmbyRefreshTasksChanged", err)
	}

	var updatedPending EmbyLibraryRefreshTask
	if err := db.Db.First(&updatedPending, pendingTask.ID).Error; err != nil {
		t.Fatalf("查询 pending item 失败: %v", err)
	}
	if updatedPending.Status != EmbyLibraryRefreshStatusPending {
		t.Fatalf("事务回滚后 pending item 状态=%s，期望 pending", updatedPending.Status)
	}
}

func TestFindActivePendingEmbyItemRefreshTasksExcludesHistoryAndUnresolved(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	now := helpers.NowUnixMilli()
	active := newPendingEmbyItemRefreshTask(EmbyRefreshTarget{
		TargetType:        EmbyRefreshTargetTypeItem,
		ItemID:            "active",
		FallbackLibraryId: "lib-movie",
	}, 10, now)
	unresolved := newPendingEmbyItemRefreshTask(EmbyRefreshTarget{
		TargetType: EmbyRefreshTargetTypeItem,
		ItemID:     "unresolved",
	}, 10, now)
	expired := newPendingEmbyItemRefreshTask(EmbyRefreshTarget{
		TargetType:        EmbyRefreshTargetTypeItem,
		ItemID:            "expired",
		FallbackLibraryId: "lib-movie",
	}, 10, now-100_000)
	expired.DeadlineAt = now - 1
	completed := newPendingEmbyItemRefreshTask(EmbyRefreshTarget{
		TargetType:        EmbyRefreshTargetTypeItem,
		ItemID:            "completed",
		FallbackLibraryId: "lib-movie",
	}, 10, now)
	completed.Status = EmbyLibraryRefreshStatusCompleted
	libraryTask := newPendingEmbyLibraryRefreshTask("lib-movie", "电影库", []uint{10}, now)
	if err := db.Db.Create([]*EmbyLibraryRefreshTask{active, unresolved, expired, completed, libraryTask}).Error; err != nil {
		t.Fatalf("创建刷新任务失败: %v", err)
	}

	tasks, err := findActivePendingEmbyItemRefreshTasksWithDB(db.Db, now, []string{"lib-movie"})
	if err != nil {
		t.Fatalf("查询有效 pending item 失败: %v", err)
	}
	if len(tasks) != 1 || tasks[0].TaskKey != active.TaskKey {
		t.Fatalf("有效 pending item=%+v，期望只有 %s", tasks, active.TaskKey)
	}
}

func TestEmbyRefreshTaskMutationUsesProcessLockForSQLite(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	if !shouldUseEmbyRefreshTaskProcessLock(db.Db) {
		t.Fatal("SQLite 应使用 Emby 刷新任务进程级写锁")
	}
}

func TestNextPendingEmbyLibraryRefreshCheckAtSameMillisecondDeterministic(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	const nowMs = int64(1_800_000_000_000)
	const dueAt = nowMs + 10_000
	t1 := newPendingEmbyLibraryRefreshTask("lib-a", "A", []uint{1}, nowMs)
	t1.RefreshAfterAt = dueAt
	t2 := newPendingEmbyLibraryRefreshTask("lib-b", "B", []uint{2}, nowMs)
	t2.RefreshAfterAt = dueAt
	if err := db.Db.Create([]*EmbyLibraryRefreshTask{t1, t2}).Error; err != nil {
		t.Fatalf("创建刷新任务失败: %v", err)
	}
	gotAt, found, err := NextPendingEmbyLibraryRefreshCheckAt(nowMs, []MediaServerType{MediaServerEmby})
	if err != nil || !found || gotAt != dueAt {
		t.Fatalf("NextPendingEmbyLibraryRefreshCheckAt = (%d, %v, %v)，期望 (%d, true, nil)", gotAt, found, err, dueAt)
	}
}
