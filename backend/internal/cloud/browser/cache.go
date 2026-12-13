package browser

import (
	"container/list"
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	v115open "qmediasync/internal/cloud/v115/openapi"
)

// CacheKey 唯一标识一次网盘浏览批次缓存条目。
type CacheKey struct {
	SourceType   string
	AccountID    uint
	Path         string
	SortBy       string
	SortOrder    string
	FoldersFirst bool
	Filter       string
	BatchStart   int
	BatchSize    int
}

type cacheViewKey struct {
	SourceType   string
	AccountID    uint
	Path         string
	SortBy       string
	SortOrder    string
	FoldersFirst bool
	Filter       string
}

type cachePathKey struct {
	SourceType string
	AccountID  uint
	Path       string
}

// Batch 表示单个上游分页批次的缓存载荷。
type Batch struct {
	// 115 保留原始批次及祖先链，两个浏览入口共享；仅文件响应投影 FileItem。
	Raw115      *v115open.FileListResp
	Directories []DirEntry
	Items       []*FileItem
	Total       int64
	TotalExact  bool
	HasMore     bool
	CachedAt    int64
	ExpiresAt   int64
}

type batchEntry struct {
	batch Batch
	elem  *list.Element
}

type generationEntry struct {
	generation uint64
	updatedAt  time.Time
}

// BatchCache 提供带绝对 TTL、O(1) LRU 淘汰、代次失效保护与 singleflight 合并的网盘浏览批缓存。
type BatchCache struct {
	flight         singleflight.Group
	mu             sync.Mutex
	maxItems       int
	maxMetaEntries int
	ttl            time.Duration
	minGeneration  uint64
	items          map[CacheKey]batchEntry
	views          map[cacheViewKey]generationEntry
	paths          map[cachePathKey]generationEntry
	trees          map[cachePathKey]generationEntry
	order          *list.List
}

var defaultCache atomic.Pointer[BatchCache]

func init() {
	defaultCache.Store(NewBatchCache(200, 180*time.Second))
}

// DefaultCache 返回进程内共享的网盘浏览批缓存实例。
func DefaultCache() *BatchCache {
	if cache := defaultCache.Load(); cache != nil {
		return cache
	}
	created := NewBatchCache(200, 180*time.Second)
	if defaultCache.CompareAndSwap(nil, created) {
		return created
	}
	return defaultCache.Load()
}

// SwapDefaultCache 替换全局批缓存并返回旧实例，供测试隔离缓存状态使用。
func SwapDefaultCache(cache *BatchCache) *BatchCache {
	if cache == nil {
		cache = NewBatchCache(200, 180*time.Second)
	}
	return defaultCache.Swap(cache)
}

// ResetCache 清空全局批缓存中的全部条目、代次与排序队列。
func ResetCache() {
	DefaultCache().Reset()
}

// 共享读取允许其他等待者继续使用；所有等待者离开后最多再运行一个有界批次。
const batchFetchTimeout = 60 * time.Second

// NewBatchCache 创建一个受容量上限与绝对 TTL 约束的网盘浏览批缓存。
func NewBatchCache(maxItems int, ttl time.Duration) *BatchCache {
	if maxItems < 1 {
		maxItems = 1
	}
	return &BatchCache{
		maxItems:       maxItems,
		maxMetaEntries: max(maxItems*4, 1024),
		ttl:            ttl,
		items:          make(map[CacheKey]batchEntry),
		views:          make(map[cacheViewKey]generationEntry),
		paths:          make(map[cachePathKey]generationEntry),
		trees:          make(map[cachePathKey]generationEntry),
		order:          list.New(),
	}
}

func (c *BatchCache) getOrFetch(
	ctx context.Context,
	key CacheKey,
	refresh bool,
	fetch func(context.Context) (Batch, error),
) (Batch, bool, error) {
	if err := ctx.Err(); err != nil {
		return Batch{}, false, err
	}
	generation := c.Generation(key)
	if !refresh {
		if batch, ok := c.Get(key, time.Now()); ok {
			return batch, true, nil
		}
	}
	load := func(fetchCtx context.Context) (Batch, error) {
		batch, err := fetch(fetchCtx)
		if err != nil {
			return Batch{}, err
		}
		if err := fetchCtx.Err(); err != nil {
			return Batch{}, err
		}
		now := time.Now()
		batch.CachedAt, batch.ExpiresAt = now.UTC().UnixMilli(), now.Add(c.ttl).UTC().UnixMilli()
		c.setIfGeneration(key, batch, now, generation, refresh)
		return batch, nil
	}
	if refresh {
		batch, err := load(ctx)
		return batch, false, err
	}
	result := c.flight.DoChan(fmt.Sprintf("%s/%d", singleflightKey(key), generation), func() (any, error) {
		if batch, ok := c.Get(key, time.Now()); ok {
			return batch, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), batchFetchTimeout)
		defer cancel()
		return load(fetchCtx)
	})
	select {
	case <-ctx.Done():
		return Batch{}, false, ctx.Err()
	case result := <-result:
		if err := ctx.Err(); err != nil {
			return Batch{}, false, err
		}
		if result.Err != nil {
			return Batch{}, false, result.Err
		}
		return result.Val.(Batch), false, nil
	}
}

// Get 在绝对 TTL 内读取缓存条目，过期条目会在读取时立即清理。
func (c *BatchCache) Get(key CacheKey, now time.Time) (Batch, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.items[key]
	if !ok {
		return Batch{}, false
	}
	if entry.batch.ExpiresAt > 0 && now.UTC().UnixMilli() >= entry.batch.ExpiresAt {
		c.deleteLocked(key)
		return Batch{}, false
	}
	if entry.elem != nil && c.order != nil {
		c.order.MoveToBack(entry.elem)
	}
	return entry.batch, true
}

// Set 直接写入或更新批缓存条目，并按 LRU 顺序维护容量上限。
func (c *BatchCache) Set(key CacheKey, batch Batch, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.setLocked(key, batch, now)
}

// SetIfGeneration 仅在目标键代次未变化时写入缓存，防止旧请求覆盖刷新或变更后的视图。
func (c *BatchCache) SetIfGeneration(key CacheKey, batch Batch, now time.Time, generation uint64) bool {
	return c.setIfGeneration(key, batch, now, generation, true)
}

func (c *BatchCache) setIfGeneration(key CacheKey, batch Batch, now time.Time, generation uint64, overwrite bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.generationLocked(key) != generation {
		return false
	}
	// 普通请求可能在刷新期间开始，完成较晚时不能覆盖已刷新的同一批次。
	if current, exists := c.items[key]; !overwrite && exists && (current.batch.ExpiresAt <= 0 || now.UTC().UnixMilli() < current.batch.ExpiresAt) {
		return false
	}
	c.setLocked(key, batch, now)
	return true
}

// Generation 返回键当前的单调失效代次。
func (c *BatchCache) Generation(key CacheKey) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.generationLocked(key)
}

// Reset 清空缓存条目、代次元数据与 LRU 顺序链表。
func (c *BatchCache) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	c.items = make(map[CacheKey]batchEntry)
	c.views = make(map[cacheViewKey]generationEntry)
	c.paths = make(map[cachePathKey]generationEntry)
	c.trees = make(map[cachePathKey]generationEntry)
	c.minGeneration = 0
	if c.order != nil {
		c.order.Init()
	}
}

func (c *BatchCache) setLocked(key CacheKey, batch Batch, now time.Time) {
	if c.order == nil {
		c.order = list.New()
	}
	batch.CachedAt = now.UTC().UnixMilli()
	batch.ExpiresAt = now.Add(c.ttl).UTC().UnixMilli()
	if entry, exists := c.items[key]; exists {
		entry.batch = batch
		if entry.elem != nil {
			c.order.MoveToBack(entry.elem)
		} else {
			entry.elem = c.order.PushBack(key)
		}
		c.items[key] = entry
	} else {
		elem := c.order.PushBack(key)
		c.items[key] = batchEntry{batch: batch, elem: elem}
	}
	for len(c.items) > c.maxItems && c.order.Len() > 0 {
		front := c.order.Front()
		c.deleteLocked(front.Value.(CacheKey))
	}
}

func bumpGenerationEntry[K comparable](m map[K]generationEntry, key K, now time.Time) {
	entry := m[key]
	entry.generation++
	entry.updatedAt = now
	m[key] = entry
}

func pruneGenerationEntries[K comparable](m map[K]generationEntry, now time.Time, ttl time.Duration, maxEntries int, minGen *uint64) {
	if ttl > 0 {
		for k, entry := range m {
			if now.Sub(entry.updatedAt) > ttl {
				*minGen += entry.generation
				delete(m, k)
			}
		}
	}
	if maxEntries < 1 {
		maxEntries = 1
	}
	for len(m) > maxEntries {
		var oldestKey K
		var oldestEntry generationEntry
		first := true
		for k, entry := range m {
			if first || entry.updatedAt.Before(oldestEntry.updatedAt) {
				oldestKey = k
				oldestEntry = entry
				first = false
			}
		}
		if first {
			break
		}
		*minGen += oldestEntry.generation
		delete(m, oldestKey)
	}
}

func (c *BatchCache) pruneGenerationsLocked(now time.Time) {
	pruneGenerationEntries(c.views, now, c.ttl, c.maxMetaEntries, &c.minGeneration)
	pruneGenerationEntries(c.paths, now, c.ttl, c.maxMetaEntries, &c.minGeneration)
	pruneGenerationEntries(c.trees, now, c.ttl, c.maxMetaEntries, &c.minGeneration)
}

// InvalidateView 失效同一路径下特定排序与过滤条件的视图缓存。
func (c *BatchCache) InvalidateView(sourceType string, accountID uint, path string, sortBy string, sortOrder string, filter string, foldersFirst bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	viewKey := cacheViewKey{
		SourceType:   sourceType,
		AccountID:    accountID,
		Path:         path,
		SortBy:       sortBy,
		SortOrder:    sortOrder,
		FoldersFirst: foldersFirst,
		Filter:       filter,
	}
	bumpGenerationEntry(c.views, viewKey, now)
	c.pruneGenerationsLocked(now)
	for key := range c.items {
		if key.SourceType == sourceType &&
			key.AccountID == accountID &&
			key.Path == path &&
			key.SortBy == sortBy &&
			key.SortOrder == sortOrder &&
			key.Filter == filter &&
			key.FoldersFirst == foldersFirst {
			c.deleteLocked(key)
		}
	}
}

// InvalidatePath 失效指定路径下的全部排序与过滤视图缓存。
func (c *BatchCache) InvalidatePath(sourceType string, accountID uint, path string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	bumpGenerationEntry(c.paths, cachePathKey{
		SourceType: sourceType,
		AccountID:  accountID,
		Path:       path,
	}, now)
	c.pruneGenerationsLocked(now)
	for key := range c.items {
		if key.SourceType == sourceType && key.AccountID == accountID && key.Path == path {
			c.deleteLocked(key)
		}
	}
}

// InvalidatePathTree 失效指定路径及其子树（含 115 祖先链引用）的全部缓存。
func (c *BatchCache) InvalidatePathTree(sourceType string, accountID uint, path string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	bumpGenerationEntry(c.trees, cachePathKey{
		SourceType: sourceType,
		AccountID:  accountID,
		Path:       path,
	}, now)
	if sourceType == "115" {
		// 数字 ID 不携带祖先信息，阻止尚未返回祖先链的旧请求回填。
		bumpGenerationEntry(c.paths, cachePathKey{SourceType: sourceType, AccountID: accountID}, now)
	}
	c.pruneGenerationsLocked(now)
	for key, entry := range c.items {
		if key.SourceType == sourceType &&
			key.AccountID == accountID &&
			(cachePathInTree(key.Path, path) || entry.batch.has115Ancestor(path)) {
			c.deleteLocked(key)
		}
	}
}

func (b Batch) has115Ancestor(id string) bool {
	if b.Raw115 != nil {
		for _, parent := range b.Raw115.Path {
			if parent.FileId.String() == id {
				return true
			}
		}
	}
	return false
}

// Len 返回当前已缓存的批次条目总数。
func (c *BatchCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.items)
}

func (c *BatchCache) deleteLocked(key CacheKey) {
	entry, ok := c.items[key]
	if !ok {
		return
	}
	if entry.elem != nil && c.order != nil {
		c.order.Remove(entry.elem)
	}
	delete(c.items, key)
}

func (c *BatchCache) generationLocked(key CacheKey) uint64 {
	generation := c.minGeneration + c.views[key.viewKey()].generation + c.paths[key.pathKey()].generation
	if key.SourceType == "115" && key.Path != "" {
		generation += c.paths[cachePathKey{SourceType: key.SourceType, AccountID: key.AccountID}].generation
	}
	for treeKey, treeEntry := range c.trees {
		if treeKey.SourceType == key.SourceType &&
			treeKey.AccountID == key.AccountID &&
			cachePathInTree(key.Path, treeKey.Path) {
			generation += treeEntry.generation
		}
	}
	return generation
}

func (k CacheKey) viewKey() cacheViewKey {
	return cacheViewKey{
		SourceType:   k.SourceType,
		AccountID:    k.AccountID,
		Path:         k.Path,
		SortBy:       k.SortBy,
		SortOrder:    k.SortOrder,
		FoldersFirst: k.FoldersFirst,
		Filter:       k.Filter,
	}
}

func (k CacheKey) pathKey() cachePathKey {
	return cachePathKey{
		SourceType: k.SourceType,
		AccountID:  k.AccountID,
		Path:       k.Path,
	}
}

func singleflightKey(key CacheKey) string {
	return fmt.Sprintf(
		"%s/%d/%s/%s/%s/%s/%t/%d/%d",
		key.SourceType,
		key.AccountID,
		key.Path,
		key.SortBy,
		key.SortOrder,
		key.Filter,
		key.FoldersFirst,
		key.BatchStart,
		key.BatchSize,
	)
}

func cachePathInTree(path string, root string) bool {
	if root == "/" {
		return path == "/" || strings.HasPrefix(path, "/")
	}
	return path == root || strings.HasPrefix(path, root+"/")
}
