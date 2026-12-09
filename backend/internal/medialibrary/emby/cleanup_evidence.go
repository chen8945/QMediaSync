package emby

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/helpers"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
)

type embyAncestorObservation struct {
	Raw         []embyclientrestgo.AncestorDto
	Directories []models.EmbyMediaDirectory
	At          time.Time
	Failed      bool
}

// embyAncestorCache 仅在本轮同步共享真实祖先观察；同键合并读取，不串行化不同目录。
type embyAncestorCache struct {
	mu           sync.Mutex
	observations map[string]embyAncestorObservation
	pending      map[string]chan struct{}
}

func (c *embyAncestorCache) get(ctx context.Context, key string, load func(context.Context) (embyAncestorObservation, error)) (embyAncestorObservation, error) {
	for {
		if err := ctx.Err(); err != nil {
			return embyAncestorObservation{}, err
		}
		c.mu.Lock()
		if observation, ok := c.observations[key]; ok && time.Since(observation.At) < 30*time.Second {
			c.mu.Unlock()
			return observation, nil
		}
		if ready := c.pending[key]; ready != nil {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return embyAncestorObservation{}, ctx.Err()
			case <-ready:
				continue
			}
		}
		if c.pending == nil {
			c.pending = map[string]chan struct{}{}
		}
		ready := make(chan struct{})
		c.pending[key] = ready
		c.mu.Unlock()

		observation, err := load(ctx)
		c.mu.Lock()
		if ctx.Err() != nil {
			observation, err = embyAncestorObservation{}, ctx.Err()
		}
		if err == nil {
			if c.observations == nil {
				c.observations = map[string]embyAncestorObservation{}
			}
			c.observations[key] = observation
		}
		delete(c.pending, key)
		close(ready)
		c.mu.Unlock()
		return observation, err
	}
}

// embyCleanupEvidenceCollector 属于单次同步，不向删除存活核验引入祖先／网盘请求。
type embyCleanupEvidenceCollector struct {
	ancestors *embyAncestorCache
	local     EmbyDirectoryEvidenceCollector
}

func embyAncestorCacheKey(item models.EmbyMediaItem) string {
	return strings.Join([]string{item.ParentId, item.SeriesId, item.SeasonId, path.Dir(strings.ReplaceAll(item.Path, `\`, "/"))}, "\x00")
}

func (c *embyCleanupEvidenceCollector) observeAncestors(
	ctx context.Context,
	client *embyclientrestgo.Client,
	itemID string,
	item models.EmbyMediaItem,
	useCache bool,
) (embyAncestorObservation, error) {
	if c.ancestors == nil {
		c.ancestors = &embyAncestorCache{}
	}
	load := func(ctx context.Context) (embyAncestorObservation, error) {
		fetched, err := client.GetItemAncestorsContext(ctx, itemID)
		if ctx.Err() != nil {
			return embyAncestorObservation{}, ctx.Err()
		}
		if err != nil {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Debugf("媒体条目 %s 读取媒体目录归属失败，本轮不做目录级清理", item.ItemId)
			}
			return embyAncestorObservation{At: time.Now(), Failed: true}, nil
		}
		return embyAncestorObservation{Raw: fetched, Directories: embyAncestorDirectories(item, fetched), At: time.Now()}, nil
	}
	if !useCache {
		return load(ctx)
	}
	return c.ancestors.get(ctx, embyAncestorCacheKey(item), load)
}

// resolveItemLibrary 在单次 Webhook 批处理中复用虚拟目录列表与同父目录祖先缓存解析所属媒体库，
// 避免每条 Webhook 重复请求 /Library/VirtualFolders 与 /Items/{id}/Ancestors。
func (c *embyCleanupEvidenceCollector) resolveItemLibrary(
	ctx context.Context,
	client *embyclientrestgo.Client,
	rootID string,
	item models.EmbyMediaItem,
	virtualFolders []embyclientrestgo.VirtualFolderDto,
) (string, string, error) {
	if len(virtualFolders) == 0 {
		return resolveEmbyItemLibraryContext(ctx, client, rootID)
	}
	var ancestors []embyclientrestgo.AncestorDto
	if rootID == item.ItemId && item.ParentId != "" && (item.SeriesId != "" || item.SeasonId != "" || item.Type == "Movie") {
		observation, err := c.observeAncestors(ctx, client, rootID, item, true)
		if err != nil {
			return "", "", err
		}
		if observation.Failed || len(observation.Raw) == 0 {
			return resolveEmbyItemLibraryContext(ctx, client, rootID)
		}
		ancestors = observation.Raw
	} else {
		fetched, err := client.GetItemAncestorsContext(ctx, rootID)
		if err != nil {
			return "", "", err
		}
		if len(fetched) == 0 {
			return resolveEmbyItemLibraryContext(ctx, client, rootID)
		}
		ancestors = fetched
	}
	ancestorPaths := make(map[string]struct{}, len(ancestors))
	for _, ancestor := range ancestors {
		if ancestor.Path != "" {
			ancestorPaths[ancestor.Path] = struct{}{}
		}
	}
	var libraries []embyclientrestgo.VirtualFolderDto
	for _, vf := range virtualFolders {
		for _, location := range vf.Locations {
			if _, ok := ancestorPaths[location]; ok {
				libraries = append(libraries, vf)
				break
			}
		}
	}
	return selectEmbyItemLibrary(rootID, libraries)
}

func (c *embyCleanupEvidenceCollector) enrich(ctx context.Context, client *embyclientrestgo.Client, snapshots []EmbyItemSnapshot) error {
	for i := range snapshots {
		if err := ctx.Err(); err != nil {
			return err
		}
		snapshot := &snapshots[i]
		var ancestors []models.EmbyMediaDirectory
		if snapshot.Item.SeriesId != "" || snapshot.Item.SeasonId != "" || snapshot.Item.Type == "Movie" && snapshot.Item.ParentId != "" {
			observation, err := c.observeAncestors(ctx, client, snapshot.Item.ItemId, snapshot.Item, snapshot.Item.ParentId != "")
			if err != nil {
				return err
			}
			// 祖先失败时仍准备实际 STRM 引用；空目录观察不会产生目录清理权限。
			ancestors = embySnapshotDirectories(snapshot.Item, observation.Directories)
		}
		if err := c.local.Enrich(ctx, snapshot.Item.MediaServerType, snapshot, ancestors); err != nil {
			// 本地读取失败必须保留整组旧快照，不能当成缺资料提交空目录能力。
			return fmt.Errorf("读取媒体条目 %s 的本地目录资料失败：%w", snapshot.Item.ItemId, err)
		}
	}
	return nil
}

// embyAncestorDirectories 从真实祖先响应提取媒体目录角色。
// 电影只接受条目自身的父文件夹：ID 等于 ParentId 且 Path 等于条目文件所在目录。
func embyAncestorDirectories(item models.EmbyMediaItem, observed []embyclientrestgo.AncestorDto) []models.EmbyMediaDirectory {
	var directories []models.EmbyMediaDirectory
	for _, ancestor := range observed {
		if !ancestor.IsFolder {
			continue
		}
		relative, valid := (models.EmbyPathMapping{EmbyRoot: ancestor.Path}).RelativePath(item.Path)
		// 保留本机合法文件名中的换行；显式挂载映射继续使用其更严格的路径规则。
		if !valid && filepath.IsAbs(ancestor.Path) && filepath.Clean(ancestor.Path) == ancestor.Path && filepath.IsAbs(item.Path) && filepath.Clean(item.Path) == item.Path {
			localRelative, err := filepath.Rel(ancestor.Path, item.Path)
			if err == nil && filepath.IsLocal(localRelative) {
				relative, valid = filepath.ToSlash(localRelative), true
			}
		}
		if !valid || relative == "." {
			continue
		}
		if ancestor.Type == "Season" && ancestor.ID == item.SeasonId || ancestor.Type == "Series" && ancestor.ID == item.SeriesId {
			directories = append(directories, models.EmbyMediaDirectory{ItemID: ancestor.ID, MediaType: ancestor.Type, LocalPath: ancestor.Path, SeasonNumber: ancestor.IndexNumber})
			continue
		}
		if item.Type == "Movie" && item.ParentId != "" && ancestor.ID == item.ParentId && path.Dir(relative) == "." {
			directories = append(directories, models.EmbyMediaDirectory{MediaType: "Movie", LocalPath: ancestor.Path})
		}
	}
	return directories
}

// embySnapshotDirectories 为单个条目绑定目录角色身份。观察缓存只保存角色与路径，
// 电影 ItemID 属于条目自身，不能与同父目录其他版本共享缓存值，克隆后再写入。
func embySnapshotDirectories(item models.EmbyMediaItem, observed []models.EmbyMediaDirectory) []models.EmbyMediaDirectory {
	directories := make([]models.EmbyMediaDirectory, 0, len(observed))
	for _, directory := range observed {
		if directory.MediaType == "Movie" {
			directory.ItemID = item.ItemId
		}
		directories = append(directories, directory)
	}
	return directories
}

// enrichEmbyCleanupEvidence 用于单次早期观察，快照保存仍检查原读取 token。
func enrichEmbyCleanupEvidence(ctx context.Context, client *embyclientrestgo.Client, snapshots []EmbyItemSnapshot) error {
	var collector embyCleanupEvidenceCollector
	return collector.enrich(ctx, client, snapshots)
}
