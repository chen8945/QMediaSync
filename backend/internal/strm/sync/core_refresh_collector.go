package syncstrm

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"sync"

	"qmediasync/internal/models"
)

// RefreshTargetGroup 表示单个同步目录（含未绑定 syncPathID == 0）待提交的媒体库刷新目标集合。
type RefreshTargetGroup struct {
	SyncPathID uint
	LocalPaths []string
	Targets    []models.EmbyRefreshTarget
}

// RefreshCollectorOption 配置 RefreshCollector 的解析器与提交器（便于测试与流水线注入）。
type RefreshCollectorOption func(*RefreshCollector)

// WithRefreshTargetResolver 注入媒体库刷新目标解析函数。
func WithRefreshTargetResolver(fn func(*models.SyncFile) ([]models.EmbyRefreshTarget, error)) RefreshCollectorOption {
	return func(c *RefreshCollector) {
		if fn != nil {
			c.resolveTargets = fn
		}
	}
}

// WithRefreshTargetSubmitter 注入媒体库刷新目标提交函数。
func WithRefreshTargetSubmitter(fn func(uint, []models.EmbyRefreshTarget) error) RefreshCollectorOption {
	return func(c *RefreshCollector) {
		if fn != nil {
			c.submitTargets = fn
		}
	}
}

type refreshGroupBucket struct {
	localPathSeen map[string]struct{}
	localPaths    []string
	targetSeen    map[string]struct{}
	targets       []models.EmbyRefreshTarget
}

// RefreshCollector 统一收集并去重 (syncPathID, localStrmPaths) 与已解析的媒体库刷新目标，
// 同时支持绑定同步目录 (syncPathID > 0) 与未绑定模式 (syncPathID == 0 + 本地 STRM 路径)。
type RefreshCollector struct {
	mu             sync.Mutex
	groups         map[uint]*refreshGroupBucket
	resolveTargets func(*models.SyncFile) ([]models.EmbyRefreshTarget, error)
	submitTargets  func(uint, []models.EmbyRefreshTarget) error
}

// NewRefreshCollector 创建媒体库刷新目标收集器。
func NewRefreshCollector(opts ...RefreshCollectorOption) *RefreshCollector {
	c := &RefreshCollector{
		groups:         make(map[uint]*refreshGroupBucket),
		resolveTargets: models.ResolveMediaLibraryRefreshTargets,
		submitTargets:  models.RequestMediaLibraryRefreshTargets,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *RefreshCollector) ensureBucketLocked(syncPathID uint) *refreshGroupBucket {
	b := c.groups[syncPathID]
	if b == nil {
		b = &refreshGroupBucket{
			localPathSeen: make(map[string]struct{}),
			targetSeen:    make(map[string]struct{}),
		}
		c.groups[syncPathID] = b
	}
	return b
}

func refreshTargetDedupKey(t models.EmbyRefreshTarget) string {
	key := string(t.MediaServerType) + "|" + t.ServerID + "|" + string(t.TargetType) + "|" + t.ItemID + "|" + t.FallbackLibraryId
	if t.ItemID == "" && t.FallbackLibraryId == "" && t.LocalPath != "" {
		key += "|" + strmTargetKey(filepath.ToSlash(filepath.Clean(t.LocalPath)))
	}
	return key
}

// AddTarget 登记一个 (syncPathID, localStrmPath) 以及可选的已解析媒体库刷新目标（支持 syncPathID == 0）。
func (c *RefreshCollector) AddTarget(syncPathID uint, localStrmPath string, targets ...models.EmbyRefreshTarget) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.ensureBucketLocked(syncPathID)
	clean := ""
	if localStrmPath != "" {
		clean = filepath.ToSlash(filepath.Clean(localStrmPath))
		key := strmTargetKey(clean)
		if _, exists := b.localPathSeen[key]; !exists {
			b.localPathSeen[key] = struct{}{}
			b.localPaths = append(b.localPaths, clean)
		}
	}
	for _, target := range targets {
		if target.LocalPath == "" && clean != "" {
			target.LocalPath = clean
		}
		key := refreshTargetDedupKey(target)
		if _, exists := b.targetSeen[key]; !exists {
			b.targetSeen[key] = struct{}{}
			b.targets = append(b.targets, target)
		}
	}
}

// RecordSyncFile 解析并收集一个 SyncFile（可为绑定 syncPathID > 0 或未绑定内存态 syncPathID == 0）的刷新目标。
func (c *RefreshCollector) RecordSyncFile(syncFile *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
	if c == nil || syncFile == nil {
		return nil, nil
	}
	targets, err := c.resolveTargets(syncFile)
	c.AddTarget(syncFile.SyncPathId, syncFile.LocalFilePath, targets...)
	return targets, err
}

// RecordUnboundLocalPath 仅使用内存态信息解析并收集未绑定 STRM (sync_path_id = 0) 的刷新目标，绝不写 sync_files。
func (c *RefreshCollector) RecordUnboundLocalPath(localStrmPath string, sourceType models.SourceType, accountID uint, remoteDirPath, fileName string) ([]models.EmbyRefreshTarget, error) {
	if c == nil || localStrmPath == "" {
		return nil, nil
	}
	ephemeral := &models.SyncFile{
		SyncPathId:    0,
		AccountId:     accountID,
		SourceType:    sourceType,
		RemoteDirPath: remoteDirPath,
		FileName:      fileName,
		LocalFilePath: filepath.ToSlash(filepath.Clean(localStrmPath)),
		IsVideo:       true,
	}
	return c.RecordSyncFile(ephemeral)
}

// Groups 返回按 SyncPathID 升序排列的去重刷新目标分组快照。
func (c *RefreshCollector) Groups() []RefreshTargetGroup {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshotLocked()
}

// Drain 取出并清空当前收集的全部刷新目标分组。
func (c *RefreshCollector) Drain() []RefreshTargetGroup {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	groups := c.snapshotLocked()
	c.groups = make(map[uint]*refreshGroupBucket)
	return groups
}

// TargetsForSyncPath 返回指定 syncPathID（含 0）已收集的媒体库刷新目标快照。
func (c *RefreshCollector) TargetsForSyncPath(syncPathID uint) []models.EmbyRefreshTarget {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.groups[syncPathID]
	if b == nil || len(b.targets) == 0 {
		return nil
	}
	return append([]models.EmbyRefreshTarget(nil), b.targets...)
}

// LocalPathsForSyncPath 返回指定 syncPathID（含 0）已收集的本地 STRM 路径快照。
func (c *RefreshCollector) LocalPathsForSyncPath(syncPathID uint) []string {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.groups[syncPathID]
	if b == nil || len(b.localPaths) == 0 {
		return nil
	}
	return append([]string(nil), b.localPaths...)
}

func (c *RefreshCollector) snapshotLocked() []RefreshTargetGroup {
	if len(c.groups) == 0 {
		return nil
	}
	ids := make([]uint, 0, len(c.groups))
	for id := range c.groups {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]RefreshTargetGroup, 0, len(ids))
	for _, id := range ids {
		b := c.groups[id]
		paths := append([]string(nil), b.localPaths...)
		sort.Strings(paths)
		targets := append([]models.EmbyRefreshTarget(nil), b.targets...)
		out = append(out, RefreshTargetGroup{
			SyncPathID: id,
			LocalPaths: paths,
			Targets:    targets,
		})
	}
	return out
}

// Flush 将已收集的全部刷新目标按组（支持 syncPathID > 0 与未绑定 syncPathID == 0）提交到媒体库刷新协调器。
func (c *RefreshCollector) Flush(ctx context.Context) error {
	if c == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	groups := c.Drain()
	var errs []error
	for _, group := range groups {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		targets := group.Targets
		if len(targets) == 0 && len(group.LocalPaths) > 0 && c.resolveTargets != nil {
			seen := make(map[string]struct{})
			for _, lp := range group.LocalPaths {
				resolved, err := c.resolveTargets(&models.SyncFile{
					SyncPathId:    group.SyncPathID,
					LocalFilePath: lp,
					IsVideo:       true,
				})
				if err != nil {
					errs = append(errs, err)
					continue
				}
				for _, target := range resolved {
					key := refreshTargetDedupKey(target)
					if _, exists := seen[key]; !exists {
						seen[key] = struct{}{}
						targets = append(targets, target)
					}
				}
			}
		}
		if len(targets) == 0 && group.SyncPathID > 0 && len(group.LocalPaths) > 0 {
			targets = []models.EmbyRefreshTarget{
				{MediaServerType: models.MediaServerEmby, TargetType: models.EmbyRefreshTargetTypeLibrary, SyncPathID: group.SyncPathID},
				{MediaServerType: models.MediaServerJellyfin, TargetType: models.EmbyRefreshTargetTypeLibrary, SyncPathID: group.SyncPathID},
			}
		}
		if len(targets) == 0 {
			continue
		}
		if err := c.submitTargets(group.SyncPathID, targets); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
