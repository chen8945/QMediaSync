package emby

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
)

const (
	embyRemoteLibraryResolutionCacheTTL        = 30 * time.Second
	embyRemoteLibraryResolutionCacheMaxEntries = 1024
)

type embyRemoteLibraryResolutionCacheEntry struct {
	resolution models.EmbyLibraryResolution
	expiresAt  time.Time
}

type embyRemoteLibraryResolutionCall struct {
	done       chan struct{}
	resolution models.EmbyLibraryResolution
	canceled   bool
}

var embyRemoteLibraryResolutionCache = struct {
	sync.Mutex
	entries  map[string]embyRemoteLibraryResolutionCacheEntry
	inFlight map[string]*embyRemoteLibraryResolutionCall
}{
	entries:  make(map[string]embyRemoteLibraryResolutionCacheEntry),
	inFlight: make(map[string]*embyRemoteLibraryResolutionCall),
}

// ResolveEmbyRefreshTarget 解析 SyncFile 对应的 Emby 刷新目标。
func ResolveEmbyRefreshTarget(syncFile *models.SyncFile) (models.EmbyRefreshTarget, error) {
	return ResolveMediaLibraryRefreshTarget(models.MediaServerEmby, syncFile)
}

// ResolveMediaLibraryRefreshTarget 只解析所属端的当前条目和关联。
// 已绑定 SyncPathId > 0 沿用 Track 1（本地索引 -> 同季/同剧 -> 路径映射反查 -> 关联媒体库）；
// 未绑定 SyncPathId == 0 走 Track 2（路径映射反查 -> FindItemByPath -> locations_json 最长前缀 -> 安全跳过）。
func ResolveMediaLibraryRefreshTarget(kind models.MediaServerType, syncFile *models.SyncFile) (result models.EmbyRefreshTarget, resultErr error) {
	if err := kind.Validate(); err != nil {
		return models.EmbyRefreshTarget{MediaServerType: kind}, err
	}
	defer func() { result.MediaServerType = kind }()
	if syncFile == nil {
		return models.EmbyRefreshTarget{MediaServerType: kind, TargetType: models.EmbyRefreshTargetTypeLibrary}, nil
	}
	if syncFile.SyncPathId == 0 {
		localPath := strings.TrimSpace(syncFile.LocalFilePath)
		if localPath == "" {
			return models.EmbyRefreshTarget{MediaServerType: kind, TargetType: models.EmbyRefreshTargetTypeLibrary}, nil
		}
		config, err := models.ReadMediaLibraryConfigSnapshot(kind)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return models.EmbyRefreshTarget{MediaServerType: kind, TargetType: models.EmbyRefreshTargetTypeLibrary}, nil
		}
		if err != nil {
			return models.EmbyRefreshTarget{MediaServerType: kind}, err
		}
		if !config.Enabled || config.ServerURL == "" || config.APIKey == "" {
			return models.EmbyRefreshTarget{MediaServerType: kind, TargetType: models.EmbyRefreshTargetTypeLibrary}, nil
		}
		resolved, err := resolveUnboundRefreshTargetsForPath(kind, config, localPath)
		if err != nil {
			return models.EmbyRefreshTarget{MediaServerType: kind}, err
		}
		if len(resolved) == 0 {
			return models.EmbyRefreshTarget{MediaServerType: kind, TargetType: models.EmbyRefreshTargetTypeLibrary}, nil
		}
		if len(resolved) == 1 {
			return resolved[0], nil
		}
		return models.EmbyRefreshTarget{
			MediaServerType: kind,
			TargetType:      models.EmbyRefreshTargetTypeLibrary,
			LocalPath:       localPath,
		}, nil
	}

	withFallback := func(target models.EmbyRefreshTarget) models.EmbyRefreshTarget {
		target.MediaServerType = kind
		target.SyncPathID = syncFile.SyncPathId
		if target.LocalPath == "" && strings.TrimSpace(syncFile.LocalFilePath) != "" {
			target.LocalPath = strings.TrimSpace(syncFile.LocalFilePath)
		}
		resolution, err := models.ResolveEmbyTargetLibraryWithDB(db.Db, target, []uint{syncFile.SyncPathId})
		if err == nil && resolution.Resolved {
			target.FallbackLibraryId = resolution.LibraryID
			target.FallbackLibraryName = resolution.LibraryName
		}
		return target
	}

	if item, err := models.FindEmbyItemBySyncFile(syncFile, kind); err != nil {
		return models.EmbyRefreshTarget{MediaServerType: kind}, err
	} else if item != nil {
		return withFallback(models.TargetFromEmbyMediaItem(item)), nil
	}

	if target, ok, err := models.ResolveSiblingSeasonOrSeries(syncFile, kind); err != nil {
		return models.EmbyRefreshTarget{MediaServerType: kind}, err
	} else if ok {
		return resolveEmbyRefreshTargetWithSiblingFallback(target, syncFile.SyncPathId), nil
	}

	localPath := strings.TrimSpace(syncFile.LocalFilePath)
	var lookupPath string
	if localPath != "" {
		config, cfgErr := models.ReadMediaLibraryConfigSnapshot(kind)
		if cfgErr != nil && !errors.Is(cfgErr, gorm.ErrRecordNotFound) {
			helpers.AppLogger.Warnf("读取 %s 配置失败，将回退媒体库刷新：%v", kind.DisplayName(), cfgErr)
		} else if cfgErr == nil && config.Enabled && config.ServerURL != "" && config.APIKey != "" {
			var mapped *models.EmbyPathMapping
			lookupPath, mapped, _ = models.ResolveLookupPathForServer(config, localPath)
			if indexedItem, idxErr := models.FindEmbyMediaItemByPathWithDB(db.Db, kind, lookupPath); idxErr == nil && indexedItem != nil {
				return withFallback(models.TargetFromEmbyMediaItem(indexedItem)), nil
			}
			if item, err := findEmbyItemByMappedPath(config, lookupPath, mapped); err != nil {
				helpers.AppLogger.Warnf("按路径兜底查询 媒体条目失败，将回退媒体库刷新：%v", err)
			} else if item != nil {
				target := targetFromEmbyPathItem(item)
				target.MediaServerType = kind
				target.SyncPathID = syncFile.SyncPathId
				target.LocalPath = localPath
				localResolution, localErr := models.ResolveEmbyTargetLibraryWithDB(db.Db, target, []uint{syncFile.SyncPathId})
				if localErr == nil && localResolution.Resolved &&
					(localResolution.Source == models.EmbyLibraryResolutionSourceItem || localResolution.Source == models.EmbyLibraryResolutionSourceSiblingEpisode) {
					target.FallbackLibraryId = localResolution.LibraryID
					target.FallbackLibraryName = localResolution.LibraryName
					return target, nil
				}
				if resolution := ResolveTargetLibraryRemote(target, config); resolution.Resolved {
					target.FallbackLibraryId = resolution.LibraryID
					target.FallbackLibraryName = resolution.LibraryName
					return target, nil
				}
				if matchedLibs, matchErr := models.MatchEmbyLibrariesByPathWithDB(db.Db, kind, lookupPath); matchErr == nil && len(matchedLibs) == 1 {
					target.FallbackLibraryId = matchedLibs[0].LibraryId
					target.FallbackLibraryName = matchedLibs[0].Name
					return target, nil
				}
				if localErr == nil && localResolution.Resolved {
					target.FallbackLibraryId = localResolution.LibraryID
					target.FallbackLibraryName = localResolution.LibraryName
				}
				return target, nil
			}
		}
	}

	if lookupPath != "" {
		if matchedLibs, matchErr := models.MatchEmbyLibrariesByPathWithDB(db.Db, kind, lookupPath); matchErr == nil && len(matchedLibs) > 0 {
			target := models.EmbyRefreshTarget{
				MediaServerType: kind,
				TargetType:      models.EmbyRefreshTargetTypeLibrary,
				SyncPathID:      syncFile.SyncPathId,
				LocalPath:       localPath,
			}
			if len(matchedLibs) == 1 {
				target.FallbackLibraryId = matchedLibs[0].LibraryId
				target.FallbackLibraryName = matchedLibs[0].Name
			}
			return target, nil
		}
	}
	return withFallback(models.EmbyRefreshTarget{
		MediaServerType: kind,
		TargetType:      models.EmbyRefreshTargetTypeLibrary,
		LocalPath:       localPath,
	}), nil
}

func resolveEmbyRefreshTargetWithSiblingFallback(target models.EmbyRefreshTarget, syncPathID uint) models.EmbyRefreshTarget {
	resolution, err := models.ResolveEmbyTargetLibraryWithDB(db.Db, target, []uint{syncPathID})
	if err == nil && resolution.Resolved {
		target.FallbackLibraryId = resolution.LibraryID
		target.FallbackLibraryName = resolution.LibraryName
		return target
	}
	if len(resolution.Candidates) > 1 {
		if remoteResolution := ResolveTargetLibraryRemote(target); remoteResolution.Resolved {
			target.FallbackLibraryId = remoteResolution.LibraryID
			target.FallbackLibraryName = remoteResolution.LibraryName
		}
	}
	return target
}

func findEmbyItemByMappedPath(config *models.MediaServerConfig, lookupPath string, mapping *models.EmbyPathMapping) (*embyclientrestgo.BaseItemDtoV2, error) {
	if config == nil || !config.Enabled || config.ServerURL == "" || config.APIKey == "" || strings.TrimSpace(lookupPath) == "" {
		return nil, nil
	}
	// Jellyfin 不支持 Emby 的 /Items?Path=... 查询，跳过远端路径查询，避免多余请求。
	if config.MediaServerType == models.MediaServerJellyfin {
		return nil, nil
	}
	client := NewClient(config)
	queryPath := func(path string) (*embyclientrestgo.BaseItemDtoV2, error) {
		item, err := client.FindItemByPath(path)
		if err != nil || item != nil {
			return item, err
		}
		if norm, windows, normErr := models.NormalizeEmbyMappingPath(path); normErr == nil && windows {
			backslash := strings.ReplaceAll(norm, "/", `\`)
			if backslash != path {
				return client.FindItemByPath(backslash)
			}
		}
		return nil, nil
	}
	item, err := queryPath(lookupPath)
	if err != nil || item != nil {
		return item, err
	}
	parentDir, ok := models.NormalizedMappingParentDir(lookupPath)
	if !ok {
		return nil, nil
	}
	if mapping != nil {
		rel, inside := mapping.RelativePath(parentDir)
		if !inside || rel == "." {
			return nil, nil
		}
	}
	if models.IsEmbyLibraryRootLocationWithDB(db.Db, config.MediaServerType, parentDir) {
		return nil, nil
	}
	parentItem, parentErr := queryPath(parentDir)
	if parentErr != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("按父目录查询 %s 媒体条目未命中，将回退媒体库路径前缀匹配：path=%s err=%v", config.MediaServerType.DisplayName(), parentDir, parentErr)
		}
		return nil, nil
	}
	return parentItem, nil
}

// resolveUnboundRefreshTargetsForPath 执行 Track 2 / Tier 3 解析流程：
// 1. 最长前缀反向路径映射 LocalRoot -> EmbyRoot；
// 2. 本地 media_server_items 路径查询 -> Emby 远端 FindItemByPath（文件及父目录）；
// 3. 未命中时按 media_server_libraries.locations_json 最长前缀匹配归属媒体库；
// 4. 全部未命中时安全跳过并记录清晰日志，绝不回退为全站盲刷。
func resolveUnboundRefreshTargetsForPath(kind models.MediaServerType, config *models.MediaServerConfig, localPath string) ([]models.EmbyRefreshTarget, error) {
	trimmed := strings.TrimSpace(localPath)
	if trimmed == "" || config == nil {
		return nil, nil
	}
	lookupPath, mapping, _ := models.ResolveLookupPathForServer(config, trimmed)

	if indexedItem, err := models.FindEmbyMediaItemByPathWithDB(db.Db, kind, lookupPath); err != nil {
		return nil, err
	} else if indexedItem != nil {
		target := models.TargetFromEmbyMediaItem(indexedItem)
		target.MediaServerType = kind
		target.LocalPath = trimmed
		if target.FallbackLibraryId != "" && target.FallbackLibraryName == "" {
			target.FallbackLibraryName = models.EmbyLibraryNameWithDB(db.Db, target.FallbackLibraryId, "", kind)
		}
		return []models.EmbyRefreshTarget{target}, nil
	}

	if item, err := findEmbyItemByMappedPath(config, lookupPath, mapping); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("按路径查询 %s 媒体条目失败，将尝试按媒体库路径前缀匹配：%v", kind.DisplayName(), err)
		}
	} else if item != nil {
		target := targetFromEmbyPathItem(item)
		target.MediaServerType = kind
		target.LocalPath = trimmed
		localResolution, localErr := models.ResolveEmbyTargetLibraryWithDB(db.Db, target, nil)
		if localErr == nil && localResolution.Resolved &&
			(localResolution.Source == models.EmbyLibraryResolutionSourceItem || localResolution.Source == models.EmbyLibraryResolutionSourceSiblingEpisode) {
			target.FallbackLibraryId = localResolution.LibraryID
			target.FallbackLibraryName = localResolution.LibraryName
			return []models.EmbyRefreshTarget{target}, nil
		}
		if resolution := ResolveTargetLibraryRemote(target, config); resolution.Resolved {
			target.FallbackLibraryId = resolution.LibraryID
			target.FallbackLibraryName = resolution.LibraryName
			return []models.EmbyRefreshTarget{target}, nil
		}
		if matchedLibs, matchErr := models.MatchEmbyLibrariesByPathWithDB(db.Db, kind, lookupPath); matchErr == nil && len(matchedLibs) == 1 {
			target.FallbackLibraryId = matchedLibs[0].LibraryId
			target.FallbackLibraryName = matchedLibs[0].Name
		}
		return []models.EmbyRefreshTarget{target}, nil
	}

	matchedLibs, err := models.MatchEmbyLibrariesByPathWithDB(db.Db, kind, lookupPath)
	if err != nil {
		return nil, err
	}
	if len(matchedLibs) > 0 {
		targets := make([]models.EmbyRefreshTarget, 0, len(matchedLibs))
		for _, lib := range matchedLibs {
			targets = append(targets, models.EmbyRefreshTarget{
				MediaServerType:     kind,
				TargetType:          models.EmbyRefreshTargetTypeLibrary,
				FallbackLibraryId:   lib.LibraryId,
				FallbackLibraryName: lib.Name,
				LocalPath:           trimmed,
			})
		}
		return targets, nil
	}

	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("%s 刷新已安全跳过：路径 %s 未匹配任何媒体库路径映射", kind.DisplayName(), trimmed)
	}
	return nil, nil
}

func targetFromEmbyPathItem(item *embyclientrestgo.BaseItemDtoV2) models.EmbyRefreshTarget {
	if item == nil {
		return models.EmbyRefreshTarget{TargetType: models.EmbyRefreshTargetTypeLibrary}
	}
	return models.EmbyRefreshTarget{
		TargetType: models.EmbyRefreshTargetTypeItem,
		ItemID:     item.Id,
		ItemName:   item.Name,
		ItemType:   item.Type,
		Recursive:  models.IsRecursiveEmbyRefreshType(item.Type),
	}
}

// ResolveTargetLibraryRemote 带 30s 缓存与同条目合并地查询远端条目归属媒体库。
func ResolveTargetLibraryRemote(target models.EmbyRefreshTarget, configs ...*models.MediaServerConfig) models.EmbyLibraryResolution {
	return ResolveTargetLibraryRemoteContext(context.Background(), target, configs...)
}

// ResolveTargetLibraryRemoteContext 支持取消上下文地查询远端条目归属媒体库。
func ResolveTargetLibraryRemoteContext(ctx context.Context, target models.EmbyRefreshTarget, configs ...*models.MediaServerConfig) models.EmbyLibraryResolution {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return models.EmbyLibraryResolution{}
	}
	var config *models.MediaServerConfig
	var err error
	if len(configs) > 0 {
		config = configs[0]
	} else {
		config, err = models.ReadMediaLibraryConfigSnapshot(models.EmbyRefreshTargetServerType(target))
	}
	if err != nil || config == nil || !config.Enabled || target.ItemID == "" || config.ServerURL == "" || config.APIKey == "" {
		return models.EmbyLibraryResolution{}
	}
	cacheKey := string(config.MediaServerType) + "\x00" + config.ServerURL + "\x00" + config.APIKey + "\x00" + target.ServerID + "\x00" + target.ItemID
	for {
		if ctx.Err() != nil {
			return models.EmbyLibraryResolution{}
		}
		now := time.Now()
		embyRemoteLibraryResolutionCache.Lock()
		if entry, ok := embyRemoteLibraryResolutionCache.entries[cacheKey]; ok {
			if now.Before(entry.expiresAt) {
				embyRemoteLibraryResolutionCache.Unlock()
				return entry.resolution
			}
			delete(embyRemoteLibraryResolutionCache.entries, cacheKey)
		}
		if call, ok := embyRemoteLibraryResolutionCache.inFlight[cacheKey]; ok {
			embyRemoteLibraryResolutionCache.Unlock()
			select {
			case <-ctx.Done():
				return models.EmbyLibraryResolution{}
			case <-call.done:
			}
			if call.canceled {
				continue
			}
			return call.resolution
		}
		call := &embyRemoteLibraryResolutionCall{done: make(chan struct{})}
		if embyRemoteLibraryResolutionCache.inFlight == nil {
			embyRemoteLibraryResolutionCache.inFlight = make(map[string]*embyRemoteLibraryResolutionCall)
		}
		embyRemoteLibraryResolutionCache.inFlight[cacheKey] = call
		embyRemoteLibraryResolutionCache.Unlock()

		resolution := resolveEmbyTargetLibraryRemoteUncachedContext(ctx, target, config)
		canceled := ctx.Err() != nil && !resolution.Resolved && len(resolution.Candidates) == 0

		embyRemoteLibraryResolutionCache.Lock()
		delete(embyRemoteLibraryResolutionCache.inFlight, cacheKey)
		call.resolution = resolution
		call.canceled = canceled
		if resolution.Resolved || len(resolution.Candidates) > 0 {
			storeEmbyRemoteLibraryResolutionLocked(cacheKey, resolution, time.Now())
		}
		close(call.done)
		embyRemoteLibraryResolutionCache.Unlock()
		return resolution
	}
}

func storeEmbyRemoteLibraryResolutionLocked(cacheKey string, resolution models.EmbyLibraryResolution, now time.Time) {
	if embyRemoteLibraryResolutionCache.entries == nil {
		embyRemoteLibraryResolutionCache.entries = make(map[string]embyRemoteLibraryResolutionCacheEntry)
	}
	if _, exists := embyRemoteLibraryResolutionCache.entries[cacheKey]; !exists && len(embyRemoteLibraryResolutionCache.entries) >= embyRemoteLibraryResolutionCacheMaxEntries {
		for key, entry := range embyRemoteLibraryResolutionCache.entries {
			if !now.Before(entry.expiresAt) {
				delete(embyRemoteLibraryResolutionCache.entries, key)
			}
		}
		for len(embyRemoteLibraryResolutionCache.entries) >= embyRemoteLibraryResolutionCacheMaxEntries {
			var oldestKey string
			var oldestExpiry time.Time
			hasOldest := false
			for key, entry := range embyRemoteLibraryResolutionCache.entries {
				if !hasOldest || entry.expiresAt.Before(oldestExpiry) {
					oldestKey = key
					oldestExpiry = entry.expiresAt
					hasOldest = true
				}
			}
			if !hasOldest {
				break
			}
			delete(embyRemoteLibraryResolutionCache.entries, oldestKey)
		}
	}
	embyRemoteLibraryResolutionCache.entries[cacheKey] = embyRemoteLibraryResolutionCacheEntry{
		resolution: resolution,
		expiresAt:  now.Add(embyRemoteLibraryResolutionCacheTTL),
	}
}

func resolveEmbyTargetLibraryRemoteUncachedContext(ctx context.Context, target models.EmbyRefreshTarget, configs ...*models.MediaServerConfig) models.EmbyLibraryResolution {
	if ctx == nil {
		ctx = context.Background()
	}
	var config *models.MediaServerConfig
	var err error
	if len(configs) > 0 {
		config = configs[0]
	} else {
		config, err = models.ReadMediaLibraryConfigSnapshot(models.EmbyRefreshTargetServerType(target))
	}
	if err != nil || config == nil || !config.Enabled {
		return models.EmbyLibraryResolution{}
	}
	client := NewClient(config)
	libraries, err := client.GetItemLibraryIDContext(ctx, target.ItemID)
	if err != nil {
		helpers.AppLogger.Warnf("远端解析 媒体条目 %s 所属媒体库失败：%v", target.ItemID, err)
		return models.EmbyLibraryResolution{}
	}
	ids := make([]string, 0, len(libraries))
	names := make(map[string]string, len(libraries))
	for _, library := range libraries {
		libraryID := library.ID
		if libraryID == "" {
			libraryID = library.ItemId
		}
		if libraryID == "" {
			continue
		}
		ids = append(ids, libraryID)
		names[libraryID] = library.Name
	}
	ids = models.MergeStringIds(ids, nil)
	if len(ids) != 1 {
		return models.EmbyLibraryResolution{Candidates: ids}
	}
	return models.ResolvedEmbyLibrary(ids[0], names[ids[0]], models.EmbyLibraryResolutionSourceAncestors, ids)
}

// ResolveMediaLibraryRefreshTargets 为每个已启用端记录真实目标身份，单端错误不跳过另一端。
func ResolveMediaLibraryRefreshTargets(syncFile *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
	if syncFile != nil && syncFile.SyncPathId == 0 {
		localPath := strings.TrimSpace(syncFile.LocalFilePath)
		if localPath == "" {
			return nil, nil
		}
		return ResolveMediaLibraryRefreshTargetsByLocalPaths([]string{localPath})
	}
	var targets []models.EmbyRefreshTarget
	var errs []error
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		config, err := models.ReadMediaLibraryConfigSnapshot(kind)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !config.Enabled || !config.RefreshLibraryEnabled || config.ServerURL == "" || config.APIKey == "" {
			continue
		}
		target, err := ResolveMediaLibraryRefreshTarget(kind, syncFile)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		frozen, err := freezeMediaLibraryRefreshTargetServerID(kind, config, target)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		targets = append(targets, frozen)
	}
	return targets, errors.Join(errs...)
}

// ResolveMediaLibraryRefreshTargetsByLocalPath 按本地 STRM/目录路径为指定媒体服务器解析未绑定刷新目标。
func ResolveMediaLibraryRefreshTargetsByLocalPath(kind models.MediaServerType, localPath string) ([]models.EmbyRefreshTarget, error) {
	if err := kind.Validate(); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(localPath)
	if trimmed == "" {
		return nil, nil
	}
	config, err := models.ReadMediaLibraryConfigSnapshot(kind)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !config.Enabled || !config.RefreshLibraryEnabled || config.ServerURL == "" || config.APIKey == "" {
		return nil, nil
	}
	resolved, err := resolveUnboundRefreshTargetsForPath(kind, config, trimmed)
	if err != nil || len(resolved) == 0 {
		return nil, err
	}
	serverID, err := resolveCurrentMediaLibraryServerID(kind, config)
	if err != nil {
		return nil, err
	}
	var frozenTargets []models.EmbyRefreshTarget
	var errs []error
	for _, target := range resolved {
		frozen, err := applyFrozenServerIDToRefreshTarget(kind, serverID, target)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		frozenTargets = append(frozenTargets, frozen)
	}
	return frozenTargets, errors.Join(errs...)
}

// ResolveMediaLibraryRefreshTargetsByLocalPaths 按本地 STRM/目录路径列表为所有已启用端解析未绑定刷新目标。
// 未匹配任何媒体库路径映射的路径会安全跳过，绝不回退全站盲刷。
func ResolveMediaLibraryRefreshTargetsByLocalPaths(localPaths []string) ([]models.EmbyRefreshTarget, error) {
	uniquePaths := make([]string, 0, len(localPaths))
	for _, raw := range localPaths {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || slices.Contains(uniquePaths, trimmed) {
			continue
		}
		uniquePaths = append(uniquePaths, trimmed)
	}
	if len(uniquePaths) == 0 {
		return nil, nil
	}
	var targets []models.EmbyRefreshTarget
	var errs []error
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		config, err := models.ReadMediaLibraryConfigSnapshot(kind)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !config.Enabled || !config.RefreshLibraryEnabled || config.ServerURL == "" || config.APIKey == "" {
			continue
		}
		var resolved []models.EmbyRefreshTarget
		for _, path := range uniquePaths {
			pathTargets, resolveErr := resolveUnboundRefreshTargetsForPath(kind, config, path)
			if resolveErr != nil {
				errs = append(errs, resolveErr)
				continue
			}
			resolved = append(resolved, pathTargets...)
		}
		if len(resolved) == 0 {
			continue
		}
		serverID, idErr := resolveCurrentMediaLibraryServerID(kind, config)
		if idErr != nil {
			errs = append(errs, idErr)
			continue
		}
		for _, target := range resolved {
			frozen, freezeErr := applyFrozenServerIDToRefreshTarget(kind, serverID, target)
			if freezeErr != nil {
				errs = append(errs, freezeErr)
				continue
			}
			targets = append(targets, frozen)
		}
	}
	return targets, errors.Join(errs...)
}

func resolveCurrentMediaLibraryServerID(kind models.MediaServerType, config *models.MediaServerConfig) (string, error) {
	// 同一连接可离线冻结原身份；入队校验本地归属，执行前核验远端。
	var state models.EmbyIndexState
	if err := db.Db.Where("media_server_type = ? AND server_config_key = ?", kind, models.EmbyServerConfigIdentity(config)).Limit(1).Find(&state).Error; err != nil {
		return "", err
	}
	if state.ServerID != "" {
		return state.ServerID, nil
	}
	return NewClient(config).GetServerID(context.Background())
}

func applyFrozenServerIDToRefreshTarget(kind models.MediaServerType, serverID string, target models.EmbyRefreshTarget) (models.EmbyRefreshTarget, error) {
	if target.ServerID != "" && target.ServerID != serverID {
		return models.EmbyRefreshTarget{}, errors.New("刷新目标所属服务器已变更")
	}
	target.MediaServerType = kind
	target.ServerID = serverID
	if err := models.ValidateEmbyRefreshIndexServer(db.Db, target); err != nil {
		return models.EmbyRefreshTarget{}, err
	}
	return target, nil
}

func freezeMediaLibraryRefreshTargetServerID(kind models.MediaServerType, config *models.MediaServerConfig, target models.EmbyRefreshTarget) (models.EmbyRefreshTarget, error) {
	serverID, err := resolveCurrentMediaLibraryServerID(kind, config)
	if err != nil {
		return models.EmbyRefreshTarget{}, err
	}
	return applyFrozenServerIDToRefreshTarget(kind, serverID, target)
}

// RequestEmbyLibraryRefreshBySyncPathId 按同步目录解析并提交 Emby 刷新任务。
func RequestEmbyLibraryRefreshBySyncPathId(syncPathId uint) error {
	if syncPathId == 0 {
		helpers.AppLogger.Debugf("临时同步路径不触发媒体库刷新")
		return nil
	}
	if !models.IsMediaLibraryRefreshEnabled(models.MediaServerEmby) {
		helpers.AppLogger.Debugf("Emby 未配置或未启用刷新媒体库，跳过提交刷新任务")
		return nil
	}

	var syncFiles []models.SyncFile
	if err := db.Db.Where("sync_path_id = ? AND (is_video = ? OR is_meta = ?)", syncPathId, true, true).
		Order("id ASC").
		Find(&syncFiles).Error; err != nil {
		return err
	}

	targets := make([]models.EmbyRefreshTarget, 0, len(syncFiles))
	for i := range syncFiles {
		target, err := ResolveEmbyRefreshTarget(&syncFiles[i])
		if err != nil {
			helpers.AppLogger.Warnf("解析同步目录 %d 的 Emby 刷新目标失败: sync_file_id=%d err=%v", syncPathId, syncFiles[i].ID, err)
			continue
		}
		targets = append(targets, target)
	}
	if len(targets) == 0 {
		// 没有可解析的条目时才退化为媒体库刷新，并由 RequestEmbyRefreshTargets 展开全部关联库。
		targets = append(targets, models.EmbyRefreshTarget{TargetType: models.EmbyRefreshTargetTypeLibrary})
	}
	return RequestEmbyRefreshTargets(syncPathId, targets)
}

// RequestEmbyRefreshTargets 批量提交已解析的 Emby 刷新目标。
func RequestEmbyRefreshTargets(syncPathId uint, targets []models.EmbyRefreshTarget) error {
	for i := range targets {
		if targets[i].MediaServerType == "" {
			targets[i].MediaServerType = models.MediaServerEmby
		}
	}
	return RequestMediaLibraryRefreshTargets(syncPathId, targets)
}

// RequestMediaLibraryRefreshTargets 提交各端目标；失败只影响该端。
// 当 syncPathID == 0（独立目录监控、未绑定 Webhook/刮削等）时，只要目标携带具体条目、具体媒体库或本地路径即可进入双轨解析并安全派发；
// 空目标或未匹配任何媒体库映射的路径会被安全跳过，绝不回退全站盲刷。
func RequestMediaLibraryRefreshTargets(syncPathID uint, targets []models.EmbyRefreshTarget) error {
	if syncPathID == 0 {
		hasActionable := false
		for _, target := range targets {
			if target.SyncPathID > 0 || target.HasActionableTarget() {
				hasActionable = true
				break
			}
		}
		if !hasActionable {
			return nil
		}
	}
	var errs []error
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		selected := make([]models.EmbyRefreshTarget, 0, len(targets))
		for _, target := range targets {
			if err := target.MediaServerType.Validate(); err != nil {
				return err
			}
			if target.MediaServerType == kind {
				selected = append(selected, target)
			}
		}
		if len(selected) == 0 {
			continue
		}
		if err := requestMediaLibraryRefreshTargets(kind, syncPathID, selected); err != nil {
			errs = append(errs, fmt.Errorf("%s 刷新提交失败：%w", kind.DisplayName(), err))
		}
	}
	return errors.Join(errs...)
}

// RequestMediaLibraryRefreshByLocalPaths 按未绑定本地 STRM/目录路径向所有已启用媒体服务器提交双轨刷新任务。
func RequestMediaLibraryRefreshByLocalPaths(localPaths []string) error {
	targets, resolveErr := ResolveMediaLibraryRefreshTargetsByLocalPaths(localPaths)
	if len(targets) == 0 {
		return resolveErr
	}
	return errors.Join(resolveErr, RequestMediaLibraryRefreshTargets(0, targets))
}

// RequestEmbyRefreshBySyncFile 根据 STRM 对应的 SyncFile 提交 Emby 刷新任务。
func RequestEmbyRefreshBySyncFile(syncFile *models.SyncFile) error {
	if syncFile == nil {
		return nil
	}
	target, err := ResolveEmbyRefreshTarget(syncFile)
	if err != nil {
		return err
	}
	return RequestEmbyRefreshTargets(syncFile.SyncPathId, []models.EmbyRefreshTarget{target})
}

// RequestMediaLibraryRefreshBySyncFile 从普通 STRM 后处理提交两端刷新。
func RequestMediaLibraryRefreshBySyncFile(syncFile *models.SyncFile) error {
	if syncFile == nil {
		return nil
	}
	targets, resolveErr := ResolveMediaLibraryRefreshTargets(syncFile)
	return errors.Join(resolveErr, RequestMediaLibraryRefreshTargets(syncFile.SyncPathId, targets))
}

func requestMediaLibraryRefreshTargets(kind models.MediaServerType, syncPathID uint, targets []models.EmbyRefreshTarget) error {
	if db.Db == nil || db.IsMaintenance(db.Db) {
		return nil
	}
	config, err := models.ReadMediaLibraryConfigSnapshot(kind)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !config.Enabled || config.ServerURL == "" || config.APIKey == "" || !config.RefreshLibraryEnabled {
		return nil
	}
	prepared, err := resolvePendingUnboundRefreshTargets(kind, config, syncPathID, targets)
	if err != nil {
		return err
	}
	if len(prepared) == 0 {
		return nil
	}
	serverID := ""
	for i := range prepared {
		if prepared[i].ServerID == "" {
			if serverID == "" {
				serverID, err = NewClient(config).GetServerID(context.Background())
				if err != nil {
					return err
				}
			}
			prepared[i].ServerID = serverID
		}
		if err := models.ValidateEmbyRefreshIndexServer(db.Db, prepared[i]); err != nil {
			return err
		}
	}
	targets = models.NormalizeEmbyRefreshTargets(expandEmbyRefreshLibraryTargetsWithConfig(syncPathID, prepared, kind, config))
	now := helpers.NowUnixMilli()
	upserted := false
	for _, target := range targets {
		effectiveSyncPathID := syncPathID
		if effectiveSyncPathID == 0 && target.SyncPathID > 0 {
			effectiveSyncPathID = target.SyncPathID
		}
		if target.TargetType == models.EmbyRefreshTargetTypeItem && target.ItemID != "" {
			err = models.UpsertEmbyItemRefreshTask(target, effectiveSyncPathID, now)
			upserted = true
		} else if target.FallbackLibraryId != "" {
			err = models.UpsertEmbyLibraryRefreshTask(target.FallbackLibraryId, target.FallbackLibraryName, effectiveSyncPathID, now, target)
			upserted = true
		} else {
			helpers.AppLogger.Warnf("跳过未定库的 %s 刷新目标（sync_path_id=%d, paths=%d），请检查媒体库同步状态与路径映射配置",
				kind.DisplayName(), effectiveSyncPathID, len(target.CollectedLocalPaths()))
		}
		if err != nil {
			return err
		}
	}
	if !upserted {
		return nil
	}
	if err := models.ReconcilePendingEmbyRefreshTasks(now); err != nil {
		return err
	}
	ScheduleNextRefreshCheck()
	TriggerRefreshCheck()
	return nil
}

func resolvePendingUnboundRefreshTargets(kind models.MediaServerType, config *models.MediaServerConfig, syncPathID uint, targets []models.EmbyRefreshTarget) ([]models.EmbyRefreshTarget, error) {
	if syncPathID > 0 {
		return targets, nil
	}
	prepared := make([]models.EmbyRefreshTarget, 0, len(targets))
	for _, target := range targets {
		if target.SyncPathID > 0 {
			prepared = append(prepared, target)
			continue
		}
		if target.TargetType == models.EmbyRefreshTargetTypeItem && strings.TrimSpace(target.ItemID) != "" {
			prepared = append(prepared, target)
			continue
		}
		if strings.TrimSpace(target.FallbackLibraryId) != "" {
			if target.TargetType == "" {
				target.TargetType = models.EmbyRefreshTargetTypeLibrary
			}
			prepared = append(prepared, target)
			continue
		}
		localPaths := target.CollectedLocalPaths()
		if len(localPaths) == 0 {
			continue
		}
		for _, localPath := range localPaths {
			resolved, err := resolveUnboundRefreshTargetsForPath(kind, config, localPath)
			if err != nil {
				return nil, err
			}
			for _, item := range resolved {
				if target.ServerID != "" {
					if item.ServerID != "" && item.ServerID != target.ServerID {
						return nil, errors.New("刷新目标所属服务器已变更")
					}
					item.ServerID = target.ServerID
				}
				prepared = append(prepared, item)
			}
		}
	}
	return prepared, nil
}

func expandEmbyRefreshLibraryTargetsWithConfig(syncPathId uint, targets []models.EmbyRefreshTarget, kind models.MediaServerType, config *models.MediaServerConfig) []models.EmbyRefreshTarget {
	var (
		allLibraries       []models.EmbyLibrary
		allLibrariesLoaded bool
	)
	loadAllLibraries := func() []models.EmbyLibrary {
		if allLibrariesLoaded {
			return allLibraries
		}
		allLibrariesLoaded = true
		if db.Db == nil || kind.Validate() != nil {
			return nil
		}
		var libs []models.EmbyLibrary
		if loadErr := db.Db.Where("media_server_type = ?", kind).Find(&libs).Error; loadErr != nil {
			helpers.AppLogger.Warnf("读取 %s 媒体库列表失败，将回退关联媒体库展开：%v", kind.DisplayName(), loadErr)
			return nil
		}
		allLibraries = libs
		return allLibraries
	}

	if syncPathId == 0 {
		expanded := make([]models.EmbyRefreshTarget, 0, len(targets))
		for _, target := range targets {
			if target.TargetType == "" {
				target.TargetType = models.EmbyRefreshTargetTypeLibrary
			}
			if target.TargetType == models.EmbyRefreshTargetTypeItem {
				if strings.TrimSpace(target.ItemID) != "" {
					expanded = append(expanded, target)
				}
				continue
			}
			if strings.TrimSpace(target.FallbackLibraryId) != "" {
				expanded = append(expanded, target)
				continue
			}
			for _, localPath := range target.CollectedLocalPaths() {
				lookupPath, _, _ := models.ResolveLookupPathForServer(config, localPath)
				matchedLibs := models.MatchEmbyLibrariesByPath(lookupPath, loadAllLibraries())
				for _, lib := range matchedLibs {
					expanded = append(expanded, models.EmbyRefreshTarget{
						MediaServerType:     models.EmbyRefreshTargetServerType(target),
						ServerID:            target.ServerID,
						TargetType:          models.EmbyRefreshTargetTypeLibrary,
						FallbackLibraryId:   lib.LibraryId,
						FallbackLibraryName: lib.Name,
						LocalPath:           localPath,
					})
				}
			}
		}
		return expanded
	}
	libraries, err := models.GetEmbyLibraryIdsBySyncPathId(kind, syncPathId)
	if err != nil {
		return targets
	}
	libraryIDs := make([]string, 0, len(libraries))
	for libraryID := range libraries {
		libraryIDs = append(libraryIDs, libraryID)
	}
	sort.Strings(libraryIDs)

	expanded := make([]models.EmbyRefreshTarget, 0, len(targets))
	appendBoundLibraries := func(target models.EmbyRefreshTarget) {
		for _, libraryID := range libraryIDs {
			expanded = append(expanded, models.EmbyRefreshTarget{
				MediaServerType:     models.EmbyRefreshTargetServerType(target),
				ServerID:            target.ServerID,
				TargetType:          models.EmbyRefreshTargetTypeLibrary,
				FallbackLibraryId:   libraryID,
				FallbackLibraryName: libraries[libraryID],
				SyncPathID:          syncPathId,
			})
		}
	}
	for _, target := range targets {
		if target.TargetType == "" {
			target.TargetType = models.EmbyRefreshTargetTypeLibrary
		}
		if target.TargetType != models.EmbyRefreshTargetTypeLibrary {
			expanded = append(expanded, target)
			continue
		}
		localPaths := target.CollectedLocalPaths()
		if len(localPaths) > 0 {
			matchedAny := false
			var unmatchedPaths []string
			for _, localPath := range localPaths {
				lookupPath, _, _ := models.ResolveLookupPathForServer(config, localPath)
				matchedLibs := models.MatchEmbyLibrariesByPath(lookupPath, loadAllLibraries())
				if len(matchedLibs) == 0 {
					unmatchedPaths = append(unmatchedPaths, localPath)
					continue
				}
				for _, lib := range matchedLibs {
					matchedAny = true
					expanded = append(expanded, models.EmbyRefreshTarget{
						MediaServerType:     models.EmbyRefreshTargetServerType(target),
						ServerID:            target.ServerID,
						TargetType:          models.EmbyRefreshTargetTypeLibrary,
						FallbackLibraryId:   lib.LibraryId,
						FallbackLibraryName: lib.Name,
						SyncPathID:          syncPathId,
						LocalPath:           localPath,
					})
				}
			}
			if len(unmatchedPaths) == 0 && matchedAny {
				continue
			}
			if len(libraryIDs) > 0 {
				appendBoundLibraries(target)
				continue
			}
			if !matchedAny {
				expanded = append(expanded, target)
			} else if len(unmatchedPaths) > 0 && helpers.AppLogger != nil {
				sample := strings.Join(unmatchedPaths[:min(len(unmatchedPaths), 3)], ", ")
				helpers.AppLogger.Warnf("跳过未命中 %s 媒体库的路径（sync_path_id=%d, unmatched=%d/%d, sample=%s），请检查媒体库关联与路径映射配置",
					kind.DisplayName(), syncPathId, len(unmatchedPaths), len(localPaths), sample)
			}
			continue
		}
		if len(libraryIDs) > 0 {
			appendBoundLibraries(target)
			continue
		}
		expanded = append(expanded, target)
	}
	return expanded
}
