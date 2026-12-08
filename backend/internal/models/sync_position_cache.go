package models

import (
	"container/list"
	"context"
	"errors"
	"sync"

	"gorm.io/gorm"
)

const maxSyncPositionCacheEntries = 256

type syncPositionWaiter struct {
	count   int
	changed chan struct{}
}

type syncPositionEntry struct {
	syncPathID  uint
	globalEpoch uint64
	pathVersion uint64
	files       []SyncFile
}

type syncPositionConfigCache struct {
	order  *list.List
	byPath map[uint]*list.Element
}

func newSyncPositionConfigCache() *syncPositionConfigCache {
	return &syncPositionConfigCache{
		order:  list.New(),
		byPath: make(map[uint]*list.Element),
	}
}

func (c *syncPositionConfigCache) get(id uint) (*syncPositionEntry, bool) {
	if c == nil {
		return nil, false
	}
	elem, ok := c.byPath[id]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(elem)
	return elem.Value.(*syncPositionEntry), true
}

func (c *syncPositionConfigCache) put(entry *syncPositionEntry) {
	if c == nil || entry == nil {
		return
	}
	if elem, ok := c.byPath[entry.syncPathID]; ok {
		elem.Value = entry
		c.order.MoveToFront(elem)
		return
	}
	for c.order.Len() >= maxSyncPositionCacheEntries {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		evicted := c.order.Remove(oldest).(*syncPositionEntry)
		delete(c.byPath, evicted.syncPathID)
	}
	elem := c.order.PushFront(entry)
	c.byPath[entry.syncPathID] = elem
}

func (c *syncPositionConfigCache) delete(id uint) {
	if c == nil {
		return
	}
	elem, ok := c.byPath[id]
	if !ok {
		return
	}
	c.order.Remove(elem)
	delete(c.byPath, id)
}

var syncPositions = struct {
	sync.Mutex
	version      uint64
	globalEpoch  uint64
	writers      int
	changed      chan struct{}
	pathVersions map[uint]uint64
	pathWriters  map[uint]*syncPositionWaiter
	entries      map[*gorm.Config]*syncPositionConfigCache
}{
	pathVersions: make(map[uint]uint64),
	pathWriters:  make(map[uint]*syncPositionWaiter),
	entries:      make(map[*gorm.Config]*syncPositionConfigCache),
}

// BeginSyncPositionMutation 在全局位置写入前失效全部缓存，返回的结束函数必须在事务退出后、释放范围前调用。
// 即使事务部分提交或返回错误，也不能发布写入期间建立的快照。
func BeginSyncPositionMutation() func() {
	syncPositions.Lock()
	syncPositions.version++
	syncPositions.globalEpoch++
	if syncPositions.writers == 0 {
		syncPositions.changed = make(chan struct{})
	}
	syncPositions.writers++
	syncPositions.entries = make(map[*gorm.Config]*syncPositionConfigCache)
	syncPositions.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			syncPositions.Lock()
			syncPositions.version++
			syncPositions.globalEpoch++
			syncPositions.writers--
			if syncPositions.writers == 0 {
				close(syncPositions.changed)
				syncPositions.changed = nil
			}
			syncPositions.Unlock()
		})
	}
}

// BeginSyncPositionPathMutation 仅在指定 syncPathID 写入期间失效并阻塞对应路径快照，不影响其他同步目录缓存。
func BeginSyncPositionPathMutation(syncPathIDs ...uint) func() {
	unique := make([]uint, 0, len(syncPathIDs))
	for _, id := range syncPathIDs {
		if id == 0 {
			continue
		}
		seen := false
		for _, prev := range unique {
			if prev == id {
				seen = true
				break
			}
		}
		if !seen {
			unique = append(unique, id)
		}
	}
	if len(unique) == 0 {
		return func() {}
	}
	syncPositions.Lock()
	syncPositions.version++
	for _, id := range unique {
		syncPositions.pathVersions[id]++
		waiter := syncPositions.pathWriters[id]
		if waiter == nil {
			waiter = &syncPositionWaiter{changed: make(chan struct{})}
			syncPositions.pathWriters[id] = waiter
		}
		waiter.count++
		for _, cache := range syncPositions.entries {
			cache.delete(id)
		}
	}
	syncPositions.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			syncPositions.Lock()
			syncPositions.version++
			for _, id := range unique {
				syncPositions.pathVersions[id]++
				waiter := syncPositions.pathWriters[id]
				if waiter == nil {
					continue
				}
				waiter.count--
				if waiter.count == 0 {
					close(waiter.changed)
					delete(syncPositions.pathWriters, id)
				}
			}
			syncPositions.Unlock()
		})
	}
}

// SyncPositionVersion 返回当前同步位置缓存版本号，供远端读取缓存核验失效。
func SyncPositionVersion() uint64 {
	return syncPositionVersion()
}

func syncPositionVersion() uint64 {
	syncPositions.Lock()
	defer syncPositions.Unlock()
	return syncPositions.version
}

func readSyncLogicalPositions(ctx context.Context, handle *gorm.DB, id uint, allFiles bool, fileID, pickCode string) ([]SyncFile, error) {
	for {
		syncPositions.Lock()
		var waitCh chan struct{}
		if syncPositions.writers > 0 {
			waitCh = syncPositions.changed
		} else if waiter := syncPositions.pathWriters[id]; waiter != nil && waiter.count > 0 {
			waitCh = waiter.changed
		}
		if waitCh != nil {
			syncPositions.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-waitCh:
				continue
			}
		}
		globalEpoch := syncPositions.globalEpoch
		pathVersion := syncPositions.pathVersions[id]
		entry, ok := syncPositions.entries[handle.Config].get(id)
		syncPositions.Unlock()
		if allFiles && ok && entry.globalEpoch == globalEpoch && entry.pathVersion == pathVersion {
			return entry.files, nil
		}
		query := handle.WithContext(ctx).Model(&SyncFile{}).Select("id", "source_type", "account_id", "remote_dir_path", "local_file_path").Where("sync_path_id = ?", id).Order("id")
		if !allFiles {
			switch {
			case fileID != "" && pickCode != "":
				query = query.Where("(file_id = ? OR v115_pick_code = ? OR remote_object_id = ?)", fileID, pickCode, pickCode)
			case fileID != "":
				query = query.Where("(file_id = ? OR remote_object_id = ?)", fileID, fileID)
			case pickCode != "":
				query = query.Where("(v115_pick_code = ? OR remote_object_id = ?)", pickCode, pickCode)
			default:
				return nil, nil
			}
		}
		query = query.Session(&gorm.Session{})
		var files []SyncFile
		var after uint
		for {
			var page []SyncFile
			if err := query.Where("id > ?", after).Limit(256).Find(&page).Error; err != nil {
				return nil, err
			}
			files = append(files, page...)
			if len(page) < 256 {
				break
			}
			after = page[len(page)-1].ID
		}
		syncPositions.Lock()
		pathWaiter := syncPositions.pathWriters[id]
		stable := syncPositions.globalEpoch == globalEpoch &&
			syncPositions.writers == 0 &&
			syncPositions.pathVersions[id] == pathVersion &&
			(pathWaiter == nil || pathWaiter.count == 0)
		if stable && allFiles {
			cache := syncPositions.entries[handle.Config]
			if cache == nil {
				cache = newSyncPositionConfigCache()
				syncPositions.entries[handle.Config] = cache
			}
			cache.put(&syncPositionEntry{
				syncPathID:  id,
				globalEpoch: globalEpoch,
				pathVersion: pathVersion,
				files:       files,
			})
		}
		syncPositions.Unlock()
		if stable {
			return files, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

// SameSyncFilePosition 只比较范围发现依赖的位置和归属，忽略内容、时间、签名与 Windows 普通分隔符差异。
func SameSyncFilePosition(a, b *SyncFile) bool {
	return a != nil && b != nil && a.SyncPathId == b.SyncPathId && a.SourceType == b.SourceType && a.AccountId == b.AccountId && a.RemoteDirPath == b.RemoteDirPath && sameSyncFileLocalPath(a.LocalFilePath, b.LocalFilePath)
}

// SaveSyncFilePosition 保存单文件或元数据记录，同时维护逻辑位置版本。
func SaveSyncFilePosition(handle *gorm.DB, file *SyncFile) error {
	var old SyncFile
	changed := file.ID == 0
	if !changed {
		err := handle.First(&old, file.ID).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		changed = err != nil
	}
	file.LocalFilePath = SyncFileLocalPathForWrite(file.LocalFilePath)
	changed = changed || !SameSyncFilePosition(&old, file)
	if changed {
		if file.SyncPathId != 0 || old.SyncPathId != 0 {
			finish := BeginSyncPositionPathMutation(file.SyncPathId, old.SyncPathId)
			defer finish()
		} else {
			finish := BeginSyncPositionMutation()
			defer finish()
		}
	}
	return handle.Save(file).Error
}
