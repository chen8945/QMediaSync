package browser

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	v115open "qmediasync/internal/cloud/v115/openapi"
)

func TestBatchCacheHitAndExpire(t *testing.T) {
	cache := NewBatchCache(2, time.Second)
	key := CacheKey{
		SourceType: "115",
		AccountID:  1,
		Path:       "0",
		SortBy:     "name",
		SortOrder:  "asc",
		BatchStart: 0,
		BatchSize:  1000,
	}
	cache.Set(key, Batch{Items: []*FileItem{{Id: "1", Name: "a"}}}, time.Now())
	if batch, ok := cache.Get(key, time.Now()); !ok || len(batch.Items) != 1 {
		t.Fatalf("cache hit = (%+v,%v), want one item hit", batch, ok)
	}
	if _, ok := cache.Get(key, time.Now().Add(2*time.Second)); ok {
		t.Fatal("expired batch still hit")
	}
}

func TestBatchCacheInvalidateView(t *testing.T) {
	cache := NewBatchCache(10, time.Minute)
	now := time.Now()
	base := CacheKey{SourceType: "115", AccountID: 1, Path: "0", BatchStart: 0, BatchSize: 1000}
	nameAsc := base
	nameAsc.SortBy = "name"
	nameAsc.SortOrder = "asc"
	timeDesc := base
	timeDesc.SortBy = "time"
	timeDesc.SortOrder = "desc"
	cache.Set(nameAsc, Batch{}, now)
	cache.Set(timeDesc, Batch{}, now)
	cache.InvalidateView("115", 1, "0", "name", "asc", "", false)
	if _, ok := cache.Get(nameAsc, now); ok {
		t.Fatal("name asc view still exists")
	}
	if _, ok := cache.Get(timeDesc, now); !ok {
		t.Fatal("time desc view should remain")
	}
}

func TestBatchCacheInvalidatePath(t *testing.T) {
	cache := NewBatchCache(10, time.Minute)
	now := time.Now()
	nameAsc := CacheKey{SourceType: "115", AccountID: 1, Path: "0", SortBy: "name", SortOrder: "asc", BatchStart: 0, BatchSize: 1000}
	timeDesc := CacheKey{SourceType: "115", AccountID: 1, Path: "0", SortBy: "time", SortOrder: "desc", BatchStart: 0, BatchSize: 1000}
	nameGeneration := cache.Generation(nameAsc)
	timeGeneration := cache.Generation(timeDesc)
	cache.Set(nameAsc, Batch{}, now)
	cache.Set(timeDesc, Batch{}, now)
	cache.InvalidatePath("115", 1, "0")
	if cache.Len() != 0 {
		t.Fatalf("Len = %d, want 0", cache.Len())
	}
	if cache.Generation(nameAsc) <= nameGeneration {
		t.Fatal("name asc view generation 未随路径失效推进")
	}
	if cache.Generation(timeDesc) <= timeGeneration {
		t.Fatal("time desc view generation 未随路径失效推进")
	}
	if ok := cache.SetIfGeneration(nameAsc, Batch{Items: []*FileItem{{Id: "old"}}}, now, nameGeneration); ok {
		t.Fatal("路径失效前开始的旧请求不应重新写入缓存")
	}
}

func TestBatchCacheInvalidatePathTree(t *testing.T) {
	cache := NewBatchCache(10, time.Minute)
	now := time.Now()
	parent := CacheKey{SourceType: "openlist", AccountID: 1, Path: "/", SortBy: "default", SortOrder: "asc", Filter: "none", BatchStart: 0, BatchSize: 500}
	target := CacheKey{SourceType: "openlist", AccountID: 1, Path: "/Movies", SortBy: "default", SortOrder: "asc", Filter: "none", BatchStart: 0, BatchSize: 500}
	child := CacheKey{SourceType: "openlist", AccountID: 1, Path: "/Movies/Season 1", SortBy: "default", SortOrder: "asc", Filter: "none", BatchStart: 0, BatchSize: 500}
	sibling := CacheKey{SourceType: "openlist", AccountID: 1, Path: "/Movies2", SortBy: "default", SortOrder: "asc", Filter: "none", BatchStart: 0, BatchSize: 500}
	targetGeneration := cache.Generation(target)
	childGeneration := cache.Generation(child)

	cache.Set(parent, Batch{}, now)
	cache.Set(target, Batch{}, now)
	cache.Set(child, Batch{}, now)
	cache.Set(sibling, Batch{}, now)

	cache.InvalidatePathTree("openlist", 1, "/Movies")
	if _, ok := cache.Get(target, now); ok {
		t.Fatal("被删目录缓存仍存在")
	}
	if _, ok := cache.Get(child, now); ok {
		t.Fatal("被删目录子路径缓存仍存在")
	}
	if _, ok := cache.Get(parent, now); !ok {
		t.Fatal("父目录缓存不应由路径树失效清理")
	}
	if _, ok := cache.Get(sibling, now); !ok {
		t.Fatal("相似前缀兄弟目录缓存不应被清理")
	}
	if cache.Generation(target) <= targetGeneration {
		t.Fatal("被删目录 generation 未推进")
	}
	if cache.Generation(child) <= childGeneration {
		t.Fatal("子路径 generation 未推进")
	}
}

func TestBatchCacheInvalidateViewAdvancesGeneration(t *testing.T) {
	cache := NewBatchCache(10, time.Minute)
	key := CacheKey{
		SourceType: "openlist",
		AccountID:  1,
		Path:       "/",
		SortBy:     "default",
		SortOrder:  "asc",
		Filter:     "none",
		BatchStart: 0,
		BatchSize:  500,
	}

	before := cache.Generation(key)
	cache.InvalidateView(key.SourceType, key.AccountID, key.Path, key.SortBy, key.SortOrder, key.Filter, key.FoldersFirst)
	after := cache.Generation(key)
	if after <= before {
		t.Fatalf("generation 未推进：before=%d after=%d", before, after)
	}
}

func TestBatchCacheSetIfGenerationPreventsStaleWriteAfterRefresh(t *testing.T) {
	cache := NewBatchCache(10, time.Minute)
	now := time.Now()
	key := CacheKey{
		SourceType: "openlist",
		AccountID:  1,
		Path:       "/",
		SortBy:     "default",
		SortOrder:  "asc",
		Filter:     "none",
		BatchStart: 0,
		BatchSize:  500,
	}

	ordinaryGeneration := cache.Generation(key)
	cache.InvalidateView(key.SourceType, key.AccountID, key.Path, key.SortBy, key.SortOrder, key.Filter, key.FoldersFirst)
	refreshGeneration := cache.Generation(key)

	if ok := cache.SetIfGeneration(key, Batch{Items: []*FileItem{{Id: "old", Name: "old"}}}, now, ordinaryGeneration); ok {
		t.Fatal("刷新后旧 generation 的普通请求不应写入缓存")
	}
	if ok := cache.SetIfGeneration(key, Batch{Items: []*FileItem{{Id: "new", Name: "new"}}}, now, refreshGeneration); !ok {
		t.Fatal("当前 generation 的刷新请求应写入缓存")
	}

	batch, ok := cache.Get(key, now)
	if !ok {
		t.Fatal("刷新结果未写入缓存")
	}
	if len(batch.Items) != 1 || batch.Items[0].Id != "new" {
		t.Fatalf("缓存结果 = %+v，期望保留刷新结果", batch.Items)
	}
}

func TestBatchCacheSeparatesFolderGroupingAndFollowMode(t *testing.T) {
	cache := NewBatchCache(10, time.Minute)
	now := time.Now()
	first := CacheKey{SourceType: "115", AccountID: 1, Path: "0", SortBy: "name", SortOrder: "asc", FoldersFirst: true}
	mixed := first
	mixed.FoldersFirst = false
	follow := mixed
	follow.SortBy = "default"
	for i, key := range []CacheKey{first, mixed, follow} {
		cache.Set(key, Batch{Total: int64(i + 1)}, now)
	}
	for i, key := range []CacheKey{first, mixed, follow} {
		batch, ok := cache.Get(key, now)
		if !ok || batch.Total != int64(i+1) {
			t.Fatalf("缓存相互覆盖：%+v", key)
		}
	}
	if singleflightKey(first) == singleflightKey(mixed) || singleflightKey(mixed) == singleflightKey(follow) {
		t.Fatal("不同排序不能合并请求")
	}
	generation := cache.Generation(first)
	cache.InvalidateView(first.SourceType, first.AccountID, first.Path, first.SortBy, first.SortOrder, first.Filter, true)
	if cache.SetIfGeneration(first, Batch{}, now, generation) {
		t.Fatal("刷新后旧置顶请求不能回写")
	}
	if _, ok := cache.Get(mixed, now); !ok {
		t.Fatal("刷新置顶视图不应覆盖混排")
	}
	cache.InvalidatePath(first.SourceType, first.AccountID, first.Path)
	if cache.Len() != 0 {
		t.Fatal("目录变更必须失效所有排序视图")
	}
}

func TestBatchCacheAbsoluteTTL180Seconds(t *testing.T) {
	if DefaultCache().ttl != 180*time.Second {
		t.Fatalf("浏览缓存 TTL = %s，期望 180s", DefaultCache().ttl)
	}
	cache := NewBatchCache(2, DefaultCache().ttl)
	key := CacheKey{SourceType: "115", AccountID: 1, Path: "0"}
	now := time.Unix(1000, 0)
	cache.Set(key, Batch{}, now)
	if batch, ok := cache.Get(key, now.Add(179*time.Second)); !ok || batch.ExpiresAt != 1180_000 {
		t.Fatalf("180 秒内应命中且不续期：%+v %t", batch, ok)
	}
	if _, ok := cache.Get(key, now.Add(180*time.Second)); ok {
		t.Fatal("命中不应延长绝对过期时间")
	}
}

func TestSharedFetchCancellationDoesNotCancelOtherWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := NewBatchCache(2, 180*time.Second)
		key := CacheKey{SourceType: "115", AccountID: 1, Path: "0"}
		firstCtx, cancelFirst := context.WithCancel(t.Context())
		defer cancelFirst()
		release := make(chan struct{})
		calls := 0
		var fetchCtx context.Context
		fetch := func(ctx context.Context) (Batch, error) {
			calls++
			fetchCtx = ctx
			select {
			case <-ctx.Done():
				return Batch{}, ctx.Err()
			case <-release:
				return Batch{Total: 7}, nil
			}
		}
		first := make(chan error, 1)
		go func() { _, _, err := cache.getOrFetch(firstCtx, key, false, fetch); first <- err }()
		synctest.Wait()
		second := make(chan error, 1)
		go func() {
			batch, _, err := cache.getOrFetch(t.Context(), key, false, fetch)
			if err == nil && batch.Total != 7 {
				err = fmt.Errorf("共享结果错误：%+v", batch)
			}
			second <- err
		}()
		synctest.Wait()
		cancelFirst()
		synctest.Wait()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Fatalf("取消等待者应立即退出：%v", err)
		}
		if fetchCtx.Err() != nil {
			t.Fatal("首个等待者取消了共享上游请求")
		}
		close(release)
		if err := <-second; err != nil {
			t.Fatal(err)
		}
		if calls != 1 {
			t.Fatalf("相同批次请求数 = %d，期望 1", calls)
		}
		batch, hit, err := cache.getOrFetch(t.Context(), key, false, fetch)
		if err != nil || !hit || batch.ExpiresAt-batch.CachedAt != 180_000 || calls != 1 {
			t.Fatalf("共享结果应写入 180 秒缓存：%+v %t %v 请求数=%d", batch, hit, err, calls)
		}
	})
}

func TestSharedFetchHasBoundedLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := NewBatchCache(1, time.Minute)
		key := CacheKey{SourceType: "openlist", AccountID: 1, Path: "/"}
		started := time.Now()
		_, _, err := cache.getOrFetch(t.Context(), key, false, func(ctx context.Context) (Batch, error) {
			<-ctx.Done()
			return Batch{}, ctx.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) != batchFetchTimeout || cache.Len() != 0 {
			t.Fatalf("共享请求超时必须退出且不缓存：%v，耗时 %s", err, time.Since(started))
		}
	})
}

func TestSharedFetchDoesNotJoinPreInvalidationRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := NewBatchCache(2, time.Minute)
		key := CacheKey{SourceType: "115", AccountID: 1, Path: "0"}
		release := make(chan struct{})
		oldDone := make(chan error, 1)
		go func() {
			_, _, err := cache.getOrFetch(t.Context(), key, false, func(context.Context) (Batch, error) {
				<-release
				return Batch{Total: 1}, nil
			})
			oldDone <- err
		}()
		synctest.Wait()
		cache.InvalidatePath("115", 1, "0")
		batch, _, err := cache.getOrFetch(t.Context(), key, false, func(context.Context) (Batch, error) {
			return Batch{Total: 2}, nil
		})
		if err != nil || batch.Total != 2 {
			t.Fatalf("失效后的请求不能加入旧 flight：%+v %v", batch, err)
		}
		close(release)
		if err := <-oldDone; err != nil {
			t.Fatal(err)
		}
		if got, ok := cache.Get(key, time.Now()); !ok || got.Total != 2 {
			t.Fatalf("旧请求不能覆盖失效后的缓存：%+v %t", got, ok)
		}
	})
}

func TestBatchCacheInvalidates115AncestorMetadata(t *testing.T) {
	cache := NewBatchCache(10, time.Minute)
	now := time.Now()
	child := CacheKey{SourceType: "115", AccountID: 1, Path: "30"}
	sibling, foreign := child, child
	sibling.Path, foreign.AccountID = "40", 2
	raw := &v115open.FileListResp{Path: []v115open.FileParentPath{{FileId: "0"}, {FileId: "10"}, {FileId: "30"}}, PathStr: "old/child"}
	cache.Set(child, Batch{Raw115: raw}, now)
	cache.Set(sibling, Batch{}, now)
	cache.Set(foreign, Batch{Raw115: raw}, now)
	inflight := child
	inflight.Path = "50"
	generation := cache.Generation(inflight)
	cache.InvalidatePathTree("115", 1, "10")
	if _, ok := cache.Get(child, now); ok {
		t.Fatal("重命名或移动祖先后不能保留旧完整路径")
	}
	for _, key := range []CacheKey{sibling, foreign} {
		if _, ok := cache.Get(key, now); !ok {
			t.Fatalf("不相关缓存被清理：%+v", key)
		}
	}
	if cache.SetIfGeneration(inflight, Batch{Raw115: raw}, now, generation) {
		t.Fatal("尚未返回祖先链的旧请求不能回填")
	}
}

func TestSharedFetchCannotOverwriteConcurrentRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := NewBatchCache(2, time.Minute)
		key := CacheKey{SourceType: "openlist", AccountID: 1, Path: "/parent"}
		cache.InvalidatePath(key.SourceType, key.AccountID, key.Path)
		release := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, _, err := cache.getOrFetch(t.Context(), key, false, func(context.Context) (Batch, error) {
				<-release
				return Batch{Total: 1}, nil
			})
			done <- err
		}()
		synctest.Wait()
		if _, _, err := cache.getOrFetch(t.Context(), key, true, func(context.Context) (Batch, error) {
			return Batch{Total: 2}, nil
		}); err != nil {
			t.Fatal(err)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if batch, ok := cache.Get(key, time.Now()); !ok || batch.Total != 2 {
			t.Fatalf("同代次的普通请求不能覆盖刷新批次：%+v %t", batch, ok)
		}
	})
}

func TestBatchCachePrunesMetadataWhilePreservingMonotonicGeneration(t *testing.T) {
	// Batch.ExpiresAt 以 Unix 毫秒存储，TTL 需不少于 1 秒以免同秒内截断为立即过期。
	cache := NewBatchCache(2, 5*time.Second)
	cache.maxMetaEntries = 3

	key := CacheKey{SourceType: "openlist", AccountID: 1, Path: "/target", SortBy: "name", SortOrder: "asc"}
	gen0 := cache.Generation(key)
	cache.InvalidatePath("openlist", 1, "/target")
	gen1 := cache.Generation(key)
	if gen1 <= gen0 {
		t.Fatalf("首次失效后 generation 未推进：%d <= %d", gen1, gen0)
	}

	// 插入足够多其他路径的失效条目触发超限裁剪，target 条目可能被淘汰，但 generation 绝不能回退。
	for i := range 10 {
		cache.InvalidatePath("openlist", 1, fmt.Sprintf("/other-%d", i))
		time.Sleep(time.Millisecond)
	}
	genAfterEvict := cache.Generation(key)
	if genAfterEvict < gen1 {
		t.Fatalf("元数据裁剪后 generation 回退：%d < %d", genAfterEvict, gen1)
	}
	if cache.SetIfGeneration(key, Batch{Total: 99}, time.Now(), gen0) {
		t.Fatal("元数据裁剪后旧 generation 不应被允许回填")
	}
	cache.mu.Lock()
	pathsLen := len(cache.paths)
	cache.mu.Unlock()
	if pathsLen > 3 {
		t.Fatalf("paths 缓存未受上限限制：%d", pathsLen)
	}

	// 验证 O(1) LRU 顺序淘汰：更新 k1 后插入 k3，应淘汰更早的 k2 而不是 k1。
	now := time.Now()
	k1 := CacheKey{SourceType: "115", AccountID: 1, Path: "1"}
	k2 := CacheKey{SourceType: "115", AccountID: 1, Path: "2"}
	k3 := CacheKey{SourceType: "115", AccountID: 1, Path: "3"}
	cache.Set(k1, Batch{Total: 1}, now)
	cache.Set(k2, Batch{Total: 2}, now)
	cache.Set(k1, Batch{Total: 10}, now)
	cache.Set(k3, Batch{Total: 3}, now)
	if _, ok := cache.Get(k2, now); ok {
		t.Fatal("更新 k1 后插入 k3 应淘汰 k2")
	}
	if b1, ok := cache.Get(k1, now); !ok || b1.Total != 10 {
		t.Fatalf("k1 应被保留并更新，实际：%v %+v", ok, b1)
	}
}

func TestBatchCacheResetClearsEntriesAndMetadata(t *testing.T) {
	cache := NewBatchCache(10, time.Minute)
	key := CacheKey{SourceType: "115", AccountID: 1, Path: "/"}
	cache.Set(key, Batch{Total: 1}, time.Now())
	cache.InvalidatePath("openlist", 1, "/Movies")
	cache.Reset()
	if cache.Len() != 0 || cache.Generation(key) != 0 {
		t.Fatalf("Reset 未清空条目或代次：len=%d gen=%d", cache.Len(), cache.Generation(key))
	}
	cache.mu.Lock()
	orderLen := cache.order.Len()
	metaCount := len(cache.views) + len(cache.paths) + len(cache.trees)
	cache.mu.Unlock()
	if orderLen != 0 || metaCount != 0 {
		t.Fatalf("Reset 未清空顺序链表或代次元数据：order=%d meta=%d", orderLen, metaCount)
	}
}

func TestBatchCacheGetPromotesTrueLRU(t *testing.T) {
	cache := NewBatchCache(2, time.Minute)
	now := time.Now()
	k1 := CacheKey{SourceType: "openlist", AccountID: 1, Path: "/1"}
	k2 := CacheKey{SourceType: "openlist", AccountID: 1, Path: "/2"}
	k3 := CacheKey{SourceType: "openlist", AccountID: 1, Path: "/3"}

	cache.Set(k1, Batch{Total: 1}, now)
	cache.Set(k2, Batch{Total: 2}, now)
	// 访问 k1 应将其提升为最近使用，随后插入 k3 必须淘汰 k2 而保留 k1。
	if _, ok := cache.Get(k1, now); !ok {
		t.Fatal("k1 应命中缓存")
	}
	cache.Set(k3, Batch{Total: 3}, now)
	if _, ok := cache.Get(k2, now); ok {
		t.Fatal("Get(k1) 提升 LRU 后插入 k3 应淘汰 k2")
	}
	if b1, ok := cache.Get(k1, now); !ok || b1.Total != 1 {
		t.Fatalf("k1 应被保留：ok=%v batch=%+v", ok, b1)
	}
}

func TestBatchCache115EmptyPathGenerationNoDoubleCount(t *testing.T) {
	cache := NewBatchCache(10, time.Minute)
	emptyKey := CacheKey{SourceType: "115", AccountID: 7, Path: ""}
	before := cache.Generation(emptyKey)
	cache.InvalidatePathTree("115", 7, "12345")
	after := cache.Generation(emptyKey)
	if delta := after - before; delta != 1 {
		t.Fatalf("115 空路径代次增量 = %d，期望 1（不应双计数）", delta)
	}
}
