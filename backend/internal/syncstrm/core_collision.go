package syncstrm

import (
	"path/filepath"
	"runtime"
	"sort"
	"sync"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type refCountedPathLock struct {
	mu   sync.Mutex
	refs int
}

// NormalizedPathLockTable 按归一化目标路径提供引用计数细粒度互斥锁，
// 解锁后引用计数归零即自动释放，零内存泄漏且无固定槽位跨路径伪冲突。
type NormalizedPathLockTable struct {
	mu              sync.Mutex
	entries         map[string]*refCountedPathLock
	caseInsensitive bool
}

// NewNormalizedPathLockTable 创建归一化路径细粒度锁表。
func NewNormalizedPathLockTable() *NormalizedPathLockTable {
	return &NormalizedPathLockTable{
		entries:         make(map[string]*refCountedPathLock),
		caseInsensitive: runtime.GOOS == "windows",
	}
}

func (t *NormalizedPathLockTable) normalizeKey(target string) string {
	if target == "" {
		return ""
	}
	cleaned := filepath.ToSlash(filepath.Clean(target))
	if t.caseInsensitive {
		return helpers.WindowsPathKey(cleaned)
	}
	return cleaned
}

// Lock 获取指定归一化目标路径的互斥锁，并返回幂等的解锁函数。
func (t *NormalizedPathLockTable) Lock(targetPath string) func() {
	key := t.normalizeKey(targetPath)
	t.mu.Lock()
	entry, ok := t.entries[key]
	if !ok {
		entry = &refCountedPathLock{}
		t.entries[key] = entry
	}
	entry.refs++
	t.mu.Unlock()

	entry.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			entry.mu.Unlock()
			t.mu.Lock()
			entry.refs--
			if entry.refs <= 0 && t.entries[key] == entry {
				delete(t.entries, key)
			}
			t.mu.Unlock()
		})
	}
}

// ActiveCount 返回当前仍被持有或等待中的路径锁条目数。
func (t *NormalizedPathLockTable) ActiveCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// TryLock 尝试无阻塞加锁，仅在成功时返回解锁函数和 true。
func (t *NormalizedPathLockTable) TryLock(targetPath string) (func(), bool) {
	key := t.normalizeKey(targetPath)
	t.mu.Lock()
	entry, ok := t.entries[key]
	if !ok {
		entry = &refCountedPathLock{}
		t.entries[key] = entry
	}
	entry.refs++
	t.mu.Unlock()

	if !entry.mu.TryLock() {
		t.mu.Lock()
		entry.refs--
		if entry.refs <= 0 && t.entries[key] == entry {
			delete(t.entries, key)
		}
		t.mu.Unlock()
		return nil, false
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			entry.mu.Unlock()
			t.mu.Lock()
			entry.refs--
			if entry.refs <= 0 && t.entries[key] == entry {
				delete(t.entries, key)
			}
			t.mu.Unlock()
		})
	}, true
}

var defaultStrmTargetLockTable = NewNormalizedPathLockTable()

// CollisionOption 配置 CollisionResolver 的归一化选项。
type CollisionOption func(*CollisionResolver)

// WithCaseInsensitiveCollision 控制目标路径归一化是否使用大小写折叠（Windows 风格）。
func WithCaseInsensitiveCollision(enabled bool) CollisionOption {
	return func(r *CollisionResolver) {
		r.caseInsensitive = enabled
		r.locks = &NormalizedPathLockTable{
			entries:         make(map[string]*refCountedPathLock),
			caseInsensitive: enabled,
		}
	}
}

// CollisionResolution 描述单次新增/更新后的归一化目标路径归属裁决结果。
type CollisionResolution struct {
	TargetKey       string
	RefCount        int
	Owner           *SyncFileCache
	HasNameConflict bool
	IsOwner         bool
}

// CollisionDeleteResult 描述删除一个文件后其归一化目标路径的剩余引用与继任 owner。
type CollisionDeleteResult struct {
	TargetKey       string
	Removed         bool
	RemainingCount  int
	NewOwner        *SyncFileCache
	HasNameConflict bool
}

type collisionBucket struct {
	members         map[string]*SyncFileCache
	owner           *SyncFileCache
	hasNameConflict bool
}

// CollisionResolver 是引用计数的归一化目标路径冲突裁决器：
// 1) 在文件新增、更新（含移动/改名）、删除时维护同一归一化目标路径下的全部兄弟候选与引用计数；
// 2) 删除当前 owner 时不会丢弃其他兄弟变体，自动重新选举继任 owner 并在冲突消除时恢复可用状态；
// 3) 内置按归一化目标路径的引用计数细粒度写锁。
type CollisionResolver struct {
	mu              sync.RWMutex
	caseInsensitive bool
	byFileID        map[string]string
	buckets         map[string]*collisionBucket
	locks           *NormalizedPathLockTable
}

// NewCollisionResolver 创建引用计数归一化路径冲突裁决器。
func NewCollisionResolver(opts ...CollisionOption) *CollisionResolver {
	r := &CollisionResolver{
		caseInsensitive: runtime.GOOS == "windows",
		byFileID:        make(map[string]string),
		buckets:         make(map[string]*collisionBucket),
		locks:           defaultStrmTargetLockTable,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	return r
}

// NormalizeKey 将本地目标路径转换为规范化冲突键（Windows/大小写不敏感模式下统一折叠）。
func (r *CollisionResolver) NormalizeKey(targetPath string) string {
	if targetPath == "" {
		return ""
	}
	cleaned := filepath.ToSlash(filepath.Clean(targetPath))
	if r != nil && r.caseInsensitive {
		return helpers.WindowsPathKey(cleaned)
	}
	return cleaned
}

// LockTarget 获取归一化目标路径的引用计数互斥锁。
func (r *CollisionResolver) LockTarget(targetPath string) func() {
	if r == nil || r.locks == nil {
		return defaultStrmTargetLockTable.Lock(targetPath)
	}
	return r.locks.Lock(targetPath)
}

// Add 添加或覆盖登记一个视频文件，并更新其归一化目标路径的引用计数与 owner。
func (r *CollisionResolver) Add(file *SyncFileCache) CollisionResolution {
	_, _, res := r.Update(file)
	return res
}

// Update 新增或更新文件映射（支持移动/改名时从旧归一化桶安全迁移并重选旧桶继任 owner）。
func (r *CollisionResolver) Update(file *SyncFileCache) (oldKey string, oldOwner *SyncFileCache, current CollisionResolution) {
	if r == nil || file == nil || file.LocalFilePath == "" {
		return "", nil, CollisionResolution{}
	}
	fileID := file.GetFileId()
	if fileID == "" {
		fileID = file.GetFullRemotePath()
	}
	newKey := r.NormalizeKey(file.LocalFilePath)

	r.mu.Lock()
	defer r.mu.Unlock()

	if prevKey, existed := r.byFileID[fileID]; existed && prevKey != newKey {
		oldKey = prevKey
		if prevBucket := r.buckets[prevKey]; prevBucket != nil {
			delete(prevBucket.members, fileID)
			if len(prevBucket.members) == 0 {
				delete(r.buckets, prevKey)
			} else {
				recomputeCollisionBucket(prevBucket)
				oldOwner = prevBucket.owner
			}
		}
	}

	bucket := r.buckets[newKey]
	if bucket == nil {
		bucket = &collisionBucket{members: make(map[string]*SyncFileCache, 1)}
		r.buckets[newKey] = bucket
	}
	bucket.members[fileID] = file
	r.byFileID[fileID] = newKey
	recomputeCollisionBucket(bucket)

	return oldKey, oldOwner, CollisionResolution{
		TargetKey:       newKey,
		RefCount:        len(bucket.members),
		Owner:           bucket.owner,
		HasNameConflict: bucket.hasNameConflict,
		IsOwner:         bucket.owner == file,
	}
}

// Delete 移除指定 fileID，递减归一化目标路径引用计数；若仍有兄弟候选则自动重选继任 owner。
func (r *CollisionResolver) Delete(fileID string) CollisionDeleteResult {
	if r == nil || fileID == "" {
		return CollisionDeleteResult{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	key, exists := r.byFileID[fileID]
	if !exists {
		return CollisionDeleteResult{}
	}
	delete(r.byFileID, fileID)
	bucket := r.buckets[key]
	if bucket == nil {
		return CollisionDeleteResult{TargetKey: key, Removed: true}
	}
	delete(bucket.members, fileID)
	if len(bucket.members) == 0 {
		delete(r.buckets, key)
		return CollisionDeleteResult{TargetKey: key, Removed: true, RemainingCount: 0}
	}
	recomputeCollisionBucket(bucket)
	return CollisionDeleteResult{
		TargetKey:       key,
		Removed:         true,
		RemainingCount:  len(bucket.members),
		NewOwner:        bucket.owner,
		HasNameConflict: bucket.hasNameConflict,
	}
}

// Owner 返回目标路径当前胜出的 owner、是否存在不可裁决的名称冲突，以及该目标是否有登记项。
func (r *CollisionResolver) Owner(targetPath string) (owner *SyncFileCache, hasConflict bool, exists bool) {
	if r == nil {
		return nil, false, false
	}
	key := r.NormalizeKey(targetPath)
	r.mu.RLock()
	defer r.mu.RUnlock()
	bucket, ok := r.buckets[key]
	if !ok {
		return nil, false, false
	}
	return bucket.owner, bucket.hasNameConflict, true
}

// RefCount 返回共享同一归一化目标路径的活跃候选数。
func (r *CollisionResolver) RefCount(targetPath string) int {
	if r == nil {
		return 0
	}
	key := r.NormalizeKey(targetPath)
	r.mu.RLock()
	defer r.mu.RUnlock()
	bucket := r.buckets[key]
	if bucket == nil {
		return 0
	}
	return len(bucket.members)
}

// Members 返回共享同一归一化目标路径的全部活跃候选（按 fileID 稳定排序）。
func (r *CollisionResolver) Members(targetPath string) []*SyncFileCache {
	if r == nil {
		return nil
	}
	key := r.NormalizeKey(targetPath)
	r.mu.RLock()
	defer r.mu.RUnlock()
	bucket := r.buckets[key]
	if bucket == nil || len(bucket.members) == 0 {
		return nil
	}
	out := make([]*SyncFileCache, 0, len(bucket.members))
	for _, member := range bucket.members {
		out = append(out, member)
	}
	sort.Slice(out, func(i, j int) bool {
		return collisionCandidateKey(out[i]) < collisionCandidateKey(out[j])
	})
	return out
}

// AllOwners 返回所有归一化目标路径到胜出 owner 的映射（存在 115 名称转换冲突时对应值为 nil）。
func (r *CollisionResolver) AllOwners() map[string]*SyncFileCache {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	owners := make(map[string]*SyncFileCache, len(r.buckets))
	for key, bucket := range r.buckets {
		if bucket.hasNameConflict {
			owners[key] = nil
		} else {
			owners[key] = bucket.owner
		}
	}
	return owners
}

func recomputeCollisionBucket(bucket *collisionBucket) {
	bucket.owner = nil
	bucket.hasNameConflict = false
	if len(bucket.members) == 0 {
		return
	}
	members := make([]*SyncFileCache, 0, len(bucket.members))
	for _, m := range bucket.members {
		members = append(members, m)
	}
	// 检查是否存在 115 转换后撞名的不同原名冲突。
	for i := range members {
		for j := i + 1; j < len(members); j++ {
			a, b := members[i], members[j]
			if (a.mapped115 || b.mapped115) && !same115VideoName(a, b) {
				bucket.hasNameConflict = true
				bucket.owner = nil
				return
			}
		}
	}
	var winner *SyncFileCache
	for _, candidate := range members {
		if winner == nil || isNewerStrmCandidate(candidate, winner) {
			winner = candidate
		}
	}
	bucket.owner = winner
}

func collisionCandidateKey(file *SyncFileCache) string {
	if file == nil {
		return ""
	}
	if id := file.GetFileId(); id != "" {
		return id
	}
	return file.GetFullRemotePath()
}

func isNewerStrmCandidate(candidate, current *SyncFileCache) bool {
	if candidate.MTime != current.MTime {
		return candidate.MTime > current.MTime
	}
	return collisionCandidateKey(candidate) > collisionCandidateKey(current)
}

// Resolve115StrmOwners 使用 CollisionResolver 为一批 115 视频文件批量选举目标 owner。
func Resolve115StrmOwners(files []*SyncFileCache) map[string]*SyncFileCache {
	resolver := NewCollisionResolver()
	for _, file := range files {
		if file == nil || file.SourceType != models.SourceType115 || !file.IsVideo || file.LocalFilePath == "" {
			continue
		}
		resolver.Add(file)
	}
	return resolver.AllOwners()
}
