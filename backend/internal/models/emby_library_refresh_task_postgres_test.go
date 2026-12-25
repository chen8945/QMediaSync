//go:build integration

package models

import (
	"fmt"
	"sync"
	"testing"

	"qmediasync/internal/helpers"
)

func TestEmbyRefreshTaskConcurrentMutationsNoDeadlockPostgres(t *testing.T) {
	conn, _ := setupEmbySnapshotPostgres(t)
	if err := conn.AutoMigrate(
		&MediaServerConfig{},
		&EmbyIndexState{},
		&EmbyLibrary{},
		&EmbyLibrarySyncPath{},
		&EmbyLibraryRefreshTask{},
		&EmbyMediaItem{},
		&EmbyMediaSyncFile{},
		&SyncFile{},
	); err != nil {
		t.Fatal(err)
	}

	if err := conn.Create(&MediaServerConfig{
		MediaServerType:       MediaServerEmby,
		Enabled:               true,
		ServerURL:             "http://emby.example",
		APIKey:                "test-key",
		RefreshLibraryEnabled: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&EmbyIndexState{
		MediaServerType: MediaServerEmby,
		ServerID:        "srv-1",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&EmbyLibrary{
		MediaServerType: MediaServerEmby,
		LibraryId:       "lib-anime",
		Name:            "动漫",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&EmbyLibrarySyncPath{
		MediaServerType: MediaServerEmby,
		LibraryId:       "lib-anime",
		LibraryName:     "动漫",
		SyncPathId:      10,
	}).Error; err != nil {
		t.Fatal(err)
	}

	now := helpers.NowUnixMilli()
	// 预置 1 条过期 item 任务和 1 条 library 任务，制造与 reconcile / notify 并发冲突的典型窗口。
	expiredItem := NewPendingEmbyItemRefreshTask(EmbyRefreshTarget{
		MediaServerType:     MediaServerEmby,
		ServerID:            "srv-1",
		TargetType:          EmbyRefreshTargetTypeItem,
		ItemID:              "item-expired",
		ItemName:            "过期条目",
		FallbackLibraryId:   "lib-anime",
		FallbackLibraryName: "动漫",
	}, 10, now-DefaultEmbyRefreshMaxWaitMs-1000)
	expiredItem.DeadlineAt = now - 1000
	if err := conn.Create(expiredItem).Error; err != nil {
		t.Fatal(err)
	}
	libTask := NewPendingEmbyLibraryRefreshTask("lib-anime", "动漫", []uint{10}, now-20_000, EmbyRefreshTarget{
		MediaServerType: MediaServerEmby,
		ServerID:        "srv-1",
	})
	if err := conn.Create(libTask).Error; err != nil {
		t.Fatal(err)
	}

	const iterations = 15
	errCh := make(chan error, iterations*3)
	var wg sync.WaitGroup

	wg.Go(func() {
		for i := range iterations {
			target := EmbyRefreshTarget{
				MediaServerType:     MediaServerEmby,
				ServerID:            "srv-1",
				TargetType:          EmbyRefreshTargetTypeItem,
				ItemID:              fmt.Sprintf("item-%d", i),
				ItemName:            fmt.Sprintf("条目 %d", i),
				FallbackLibraryId:   "lib-anime",
				FallbackLibraryName: "动漫",
			}
			if err := UpsertEmbyItemRefreshTask(target, 10, now+int64(i)); err != nil {
				errCh <- fmt.Errorf("upsert item-%d: %w", i, err)
				return
			}
		}
	})
	wg.Go(func() {
		for i := range iterations {
			if err := ReconcilePendingEmbyRefreshTasks(now + int64(i)); err != nil {
				errCh <- fmt.Errorf("reconcile %d: %w", i, err)
				return
			}
		}
	})
	wg.Go(func() {
		for i := range iterations {
			eventAt := now + int64(i)*100
			if err := NotifyEmbyRefreshDownloadTasksChangedBySyncPathTimes(map[uint]int64{10: eventAt}); err != nil {
				errCh <- fmt.Errorf("notify %d: %w", i, err)
				return
			}
		}
	})

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("PostgreSQL 并发刷新任务写事务不应死锁或失败：%v", err)
	}

	var finalLib EmbyLibraryRefreshTask
	if err := conn.Where("task_key = ?", EmbyLibraryRefreshTaskKey("lib-anime")).First(&finalLib).Error; err != nil {
		t.Fatalf("查询收敛后的库级任务失败：%v", err)
	}
	if finalLib.Status != EmbyLibraryRefreshStatusPending {
		t.Fatalf("库级任务状态 = %s，期望 pending", finalLib.Status)
	}
	wantLastEvent := now + int64(iterations-1)*100
	if finalLib.LastEventAt < wantLastEvent {
		t.Fatalf("last_event_at = %d，期望 >= %d", finalLib.LastEventAt, wantLastEvent)
	}
	if finalLib.RefreshAfterAt < wantLastEvent+DefaultEmbyRefreshDebounceMs {
		t.Fatalf("refresh_after_at = %d，期望 >= %d", finalLib.RefreshAfterAt, wantLastEvent+DefaultEmbyRefreshDebounceMs)
	}
	var finalExpired EmbyLibraryRefreshTask
	if err := conn.First(&finalExpired, expiredItem.ID).Error; err != nil {
		t.Fatalf("查询过期条目任务失败：%v", err)
	}
	if finalExpired.Status != EmbyLibraryRefreshStatusCancelled {
		t.Fatalf("过期条目状态 = %s，期望 cancelled", finalExpired.Status)
	}
}
