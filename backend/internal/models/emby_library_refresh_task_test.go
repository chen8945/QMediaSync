package models

import (
	"errors"
	"reflect"
	"slices"
	"sync/atomic"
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
	if isPostgresDB(db.Db) {
		t.Fatal("SQLite 连接不应判定为 PostgreSQL")
	}
	if err := withEmbyRefreshTaskMutationTx(nil, func(*gorm.DB) error { return nil }); err == nil {
		t.Fatal("conn 为空时 withEmbyRefreshTaskMutationTx 应返回错误")
	}
	if err := withEmbyRefreshTaskMutationTx(db.Db, nil); err != nil {
		t.Fatalf("fn 为 nil 时应直接返回 nil，实际 = %v", err)
	}

	// 验证事务提交与错误回滚语义。
	sentinel := errors.New("abort refresh tx")
	if err := withEmbyRefreshTaskMutationTx(db.Db, func(tx *gorm.DB) error {
		task := newPendingEmbyLibraryRefreshTask("lib-rollback", "回滚测试", []uint{1}, helpers.NowUnixMilli())
		if err := tx.Create(task).Error; err != nil {
			return err
		}
		return sentinel
	}); !errors.Is(err, sentinel) {
		t.Fatalf("错误返回 = %v，期望 %v", err, sentinel)
	}
	var count int64
	if err := db.Db.Model(&EmbyLibraryRefreshTask{}).Where("task_key = ?", "library:lib-rollback").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("事务失败后应完整回滚，剩余 count = %d", count)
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

func TestPublishDownloadTaskStatusChangedEnqueuesOnceSynchronouslyWithEndTime(t *testing.T) {
	setupQueueStatusTestDB(t)
	var calls atomic.Int32
	var gotSyncPathID, gotSyncFileID uint
	var gotEventAt int64
	prevHooks := SwapEmbyOrchestrationHooks(&EmbyOrchestrationHooks{
		EnqueueRefreshDownloadTaskChanged: func(syncPathID, syncFileID uint, eventAt int64) {
			calls.Add(1)
			gotSyncPathID, gotSyncFileID, gotEventAt = syncPathID, syncFileID, eventAt
		},
	})
	t.Cleanup(func() { SwapEmbyOrchestrationHooks(prevHooks) })

	// 1. 携带 EndTime 时同步透传精确完成时间且仅调用一次。
	const wantEndTime = int64(1_800_000_123_456)
	publishDownloadTaskStatusChanged(&DbDownloadTask{
		SyncPathId: 10,
		SyncFileId: 99,
		Status:     DownloadStatusCompleted,
		EndTime:    wantEndTime,
	})
	if calls.Load() != 1 || gotSyncPathID != 10 || gotSyncFileID != 99 || gotEventAt != wantEndTime {
		t.Fatalf("同步入队结果 = (calls=%d, sp=%d, sf=%d, at=%d)，期望 (1, 10, 99, %d)", calls.Load(), gotSyncPathID, gotSyncFileID, gotEventAt, wantEndTime)
	}

	// 2. EndTime <= 0 时回退当前时间；Complete() 持久化后同样同步单次入队。
	beforeFallback := helpers.NowUnixMilli()
	publishDownloadTaskStatusChanged(&DbDownloadTask{
		SyncPathId: 11,
		SyncFileId: 100,
		Status:     DownloadStatusFailed,
		EndTime:    0,
	})
	if calls.Load() != 2 || gotSyncPathID != 11 || gotSyncFileID != 100 || gotEventAt < beforeFallback {
		t.Fatalf("EndTime=0 回退入队结果 = (calls=%d, sp=%d, sf=%d, at=%d)，期望 at >= %d", calls.Load(), gotSyncPathID, gotSyncFileID, gotEventAt, beforeFallback)
	}

	task := &DbDownloadTask{SyncPathId: 12, SyncFileId: 101, Status: DownloadStatusDownloading}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建下载任务失败: %v", err)
	}
	task.Complete()
	if calls.Load() != 3 || gotSyncPathID != 12 || gotSyncFileID != 101 || gotEventAt != task.EndTime || task.EndTime <= 0 {
		t.Fatalf("Complete 入队结果 = (calls=%d, sp=%d, sf=%d, at=%d, end=%d)", calls.Load(), gotSyncPathID, gotSyncFileID, gotEventAt, task.EndTime)
	}
}

func TestNotifyEmbyRefreshDownloadTasksChangedBySyncPathTimesMonotonic(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	var scheduleCalls atomic.Int32
	var triggerCalls atomic.Int32
	prevHooks := SwapEmbyOrchestrationHooks(&EmbyOrchestrationHooks{
		ScheduleNextRefreshCheck: func() { scheduleCalls.Add(1) },
		TriggerRefreshCheck:      func() { triggerCalls.Add(1) },
	})
	t.Cleanup(func() { SwapEmbyOrchestrationHooks(prevHooks) })

	const base = int64(1_800_000_000_000)
	if err := db.Db.Create([]*EmbyLibrarySyncPath{
		{LibraryId: "lib-a", LibraryName: "库 A", SyncPathId: 10},
		{LibraryId: "lib-a", LibraryName: "库 A", SyncPathId: 11},
	}).Error; err != nil {
		t.Fatalf("创建关联失败: %v", err)
	}

	taskA := newPendingEmbyLibraryRefreshTask("lib-a", "库 A", []uint{10}, base)
	taskA.LastCheckedAt = base + 5_000
	taskB := newPendingEmbyLibraryRefreshTask("lib-b", "库 B", []uint{20}, base+20_000)
	taskB.RefreshAfterAt = base + 30_000
	taskC := newPendingEmbyLibraryRefreshTask("lib-c", "库 C", []uint{30}, base)
	taskC.RefreshAfterAt = base + 50_000 // 防抖已更晚，仅允许推进 last_event_at
	if err := db.Db.Create([]*EmbyLibraryRefreshTask{taskA, taskB, taskC}).Error; err != nil {
		t.Fatalf("创建刷新任务失败: %v", err)
	}

	// 同库多目录取最大值（10: base+2s, 11: base+6s -> 取 base+6s）；
	// 20 的旧事件（base+5s）绝不回退 taskB（last_event_at=base+20s, refresh_after_at=base+30s）；
	// 30 的事件（base+4s）推进 taskC.last_event_at 到 base+4s，但不回退 taskC.refresh_after_at（base+50s）。
	if err := NotifyEmbyRefreshDownloadTasksChangedBySyncPathTimes(map[uint]int64{
		10: base + 2_000,
		11: base + 6_000,
		20: base + 5_000,
		30: base + 4_000,
	}); err != nil {
		t.Fatalf("按真实完成时间通知刷新任务失败: %v", err)
	}

	var gotA, gotB, gotC EmbyLibraryRefreshTask
	for _, pair := range []struct {
		id  uint
		dst *EmbyLibraryRefreshTask
	}{
		{taskA.ID, &gotA},
		{taskB.ID, &gotB},
		{taskC.ID, &gotC},
	} {
		if err := db.Db.First(pair.dst, pair.id).Error; err != nil {
			t.Fatal(err)
		}
	}
	if gotA.LastEventAt != base+6_000 || gotA.RefreshAfterAt != base+6_000+DefaultEmbyRefreshDebounceMs || gotA.LastCheckedAt != 0 {
		t.Fatalf("taskA = (last=%d, after=%d, checked=%d)，期望 (%d, %d, 0)",
			gotA.LastEventAt, gotA.RefreshAfterAt, gotA.LastCheckedAt,
			base+6_000, base+6_000+DefaultEmbyRefreshDebounceMs)
	}
	if gotB.LastEventAt != base+20_000 || gotB.RefreshAfterAt != base+30_000 {
		t.Fatalf("taskB 不应被旧事件回退: last=%d after=%d", gotB.LastEventAt, gotB.RefreshAfterAt)
	}
	if gotC.LastEventAt != base+4_000 || gotC.RefreshAfterAt != base+50_000 {
		t.Fatalf("taskC 应推进 last_event_at 且保留更晚的 refresh_after_at: last=%d after=%d", gotC.LastEventAt, gotC.RefreshAfterAt)
	}
	if scheduleCalls.Load() != 1 || triggerCalls.Load() != 0 {
		t.Fatalf("调度回调调用次数 = (schedule=%d, trigger=%d)，期望仅调用 1 次 ScheduleNextRefreshCheck", scheduleCalls.Load(), triggerCalls.Load())
	}

	// 再次用更早的事件通知不应触发任何调度。
	if err := NotifyEmbyRefreshDownloadTasksChangedBySyncPathTimes(map[uint]int64{
		10: base + 1_000,
	}); err != nil {
		t.Fatalf("旧事件通知失败: %v", err)
	}
	if scheduleCalls.Load() != 1 {
		t.Fatalf("无行推进时不应重复调度，schedule=%d", scheduleCalls.Load())
	}
}

func TestNotifyEmbyRefreshDownloadTasksChangedBySyncPathTimesLockOrderAndNormalization(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	const base = int64(1_800_000_000_000)

	// 故意先插入大排序位置（jellyfin）与 item（小 ID），再插入 library（大 ID 且 task_key 逆序），
	// 并构造空 media_server_type 记录验证 refreshServerType 归一化为 emby。
	if err := db.Db.Create([]*EmbyLibrarySyncPath{
		{MediaServerType: MediaServerEmby, LibraryId: "lib-a", LibraryName: "库 A", SyncPathId: 10},
		{MediaServerType: MediaServerEmby, LibraryId: "lib-b", LibraryName: "库 B", SyncPathId: 10},
		{MediaServerType: MediaServerJellyfin, LibraryId: "jf-lib", LibraryName: "JF 库", SyncPathId: 20},
	}).Error; err != nil {
		t.Fatalf("创建关联失败: %v", err)
	}
	// 显式写入空 media_server_type 关联以验证归一化回退为 emby。
	legacyRel := &EmbyLibrarySyncPath{MediaServerType: MediaServerEmby, LibraryId: "lib-legacy", LibraryName: "旧库", SyncPathId: 30}
	if err := db.Db.Create(legacyRel).Error; err != nil {
		t.Fatalf("创建旧关联失败: %v", err)
	}
	if err := db.Db.Model(&EmbyLibrarySyncPath{}).Where("id = ?", legacyRel.ID).Update("media_server_type", "").Error; err != nil {
		t.Fatalf("写入空 media_server_type 关联失败: %v", err)
	}

	jfItem := newPendingEmbyItemRefreshTask(EmbyRefreshTarget{
		MediaServerType:   MediaServerJellyfin,
		ServerID:          "srv-1",
		TargetType:        EmbyRefreshTargetTypeItem,
		ItemID:            "jf-item-1",
		FallbackLibraryId: "jf-lib",
	}, 20, base)
	embyItem1 := newPendingEmbyItemRefreshTask(EmbyRefreshTarget{
		MediaServerType:   MediaServerEmby,
		ServerID:          "srv-1",
		TargetType:        EmbyRefreshTargetTypeItem,
		ItemID:            "emby-item-1",
		FallbackLibraryId: "lib-a",
	}, 10, base)
	embyItem2 := newPendingEmbyItemRefreshTask(EmbyRefreshTarget{
		MediaServerType:   MediaServerEmby,
		ServerID:          "srv-1",
		TargetType:        EmbyRefreshTargetTypeItem,
		ItemID:            "emby-item-2",
		FallbackLibraryId: "lib-legacy",
	}, 0, base) // 仅依赖空 media_server_type 关联（library=lib-legacy）命中推进
	embyLibB := newPendingEmbyLibraryRefreshTask("lib-b", "库 B", []uint{10}, base, EmbyRefreshTarget{
		MediaServerType: MediaServerEmby,
		ServerID:        "srv-1",
	})
	embyLibA := newPendingEmbyLibraryRefreshTask("lib-a", "库 A", []uint{10}, base, EmbyRefreshTarget{
		MediaServerType: MediaServerEmby,
		ServerID:        "srv-1",
	})
	jfLib := newPendingEmbyLibraryRefreshTask("jf-lib", "JF 库", []uint{20}, base, EmbyRefreshTarget{
		MediaServerType: MediaServerJellyfin,
		ServerID:        "srv-1",
	})

	allTasks := []*EmbyLibraryRefreshTask{jfItem, embyItem1, embyItem2, embyLibB, embyLibA, jfLib}
	for _, task := range allTasks {
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建刷新任务失败: %v", err)
		}
	}
	if err := db.Db.Model(&EmbyLibraryRefreshTask{}).Where("id = ?", embyItem2.ID).Update("media_server_type", "").Error; err != nil {
		t.Fatalf("写入空 media_server_type 任务失败: %v", err)
	}

	knownIDs := make(map[uint]struct{}, len(allTasks))
	for _, task := range allTasks {
		knownIDs[task.ID] = struct{}{}
	}

	var updateOrder []uint
	var updateCalls int
	var selectAfterUpdate bool
	const queryCB = "test:emby_refresh_notify_no_select_after_update"
	const updateCB = "test:emby_refresh_notify_capture_update_order"
	if err := db.Db.Callback().Query().Before("gorm:query").Register(queryCB, func(tx *gorm.DB) {
		if len(updateOrder) > 0 {
			selectAfterUpdate = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Callback().Update().After("gorm:update").Register(updateCB, func(tx *gorm.DB) {
		if tx.Statement == nil || tx.Statement.Table != (&EmbyLibraryRefreshTask{}).TableName() {
			return
		}
		matched := false
		for _, v := range tx.Statement.Vars {
			if id, ok := v.(uint); ok {
				if _, exists := knownIDs[id]; exists {
					updateOrder = append(updateOrder, id)
					matched = true
				}
			}
		}
		if matched {
			updateCalls++
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Db.Callback().Query().Remove(queryCB)
		_ = db.Db.Callback().Update().Remove(updateCB)
	})

	eventAt := base + 5_000
	if err := NotifyEmbyRefreshDownloadTasksChangedBySyncPathTimes(map[uint]int64{
		10: eventAt,
		20: eventAt,
		30: eventAt,
	}); err != nil {
		t.Fatalf("NotifyEmbyRefreshDownloadTasksChangedBySyncPathTimes 失败: %v", err)
	}

	if selectAfterUpdate {
		t.Fatal("进入行锁 UPDATE 阶段后不应再穿插任何 SELECT 查询")
	}
	if updateCalls != 1 {
		t.Fatalf("同时间戳待刷新任务应归并为 1 条批量 UPDATE，实际执行 %d 次", updateCalls)
	}

	// 在事务级串行锁保护下，写阶段不再穿插 SELECT，按简洁的 id ASC 顺序批量更新。
	wantOrder := make([]uint, 0, len(allTasks))
	for _, task := range allTasks {
		wantOrder = append(wantOrder, task.ID)
	}
	slices.Sort(wantOrder)
	if !slices.Equal(updateOrder, wantOrder) {
		t.Fatalf("UPDATE 更新顺序 = %v，期望 id ASC %v", updateOrder, wantOrder)
	}

	wantRefreshAfter := eventAt + DefaultEmbyRefreshDebounceMs
	for _, task := range allTasks {
		var reloaded EmbyLibraryRefreshTask
		if err := db.Db.First(&reloaded, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if reloaded.LastEventAt != eventAt || reloaded.RefreshAfterAt != wantRefreshAfter {
			t.Fatalf("任务 #%d (%s) 更新结果异常: last=%d after=%d，期望 (%d, %d)",
				reloaded.ID, reloaded.TaskKey, reloaded.LastEventAt, reloaded.RefreshAfterAt, eventAt, wantRefreshAfter)
		}
	}
}
