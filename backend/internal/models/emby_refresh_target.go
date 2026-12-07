package models

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	embyclientrestgo "qmediasync/internal/medialibrary/client"

	"gorm.io/gorm"
)

// EmbyRefreshTargetType 是 Emby 刷新目标类型。
type EmbyRefreshTargetType string

const (
	EmbyRefreshTargetTypeLibrary EmbyRefreshTargetType = EmbyLibraryRefreshTargetTypeLibrary
	EmbyRefreshTargetTypeItem    EmbyRefreshTargetType = EmbyLibraryRefreshTargetTypeItem
)

const embyRemoteLibraryResolutionCacheTTL = 30 * time.Second

type embyRemoteLibraryResolutionCacheEntry struct {
	resolution EmbyLibraryResolution
	expiresAt  time.Time
}

var embyRemoteLibraryResolutionCache = struct {
	sync.Mutex
	entries  map[string]embyRemoteLibraryResolutionCacheEntry
	inFlight map[string]chan struct{}
}{
	entries:  make(map[string]embyRemoteLibraryResolutionCacheEntry),
	inFlight: make(map[string]chan struct{}),
}

// EmbyLibraryResolutionSource 表示媒体库归属证据来源。
type EmbyLibraryResolutionSource string

const (
	EmbyLibraryResolutionSourceItem           EmbyLibraryResolutionSource = "item"
	EmbyLibraryResolutionSourceSiblingEpisode EmbyLibraryResolutionSource = "sibling_episode"
	EmbyLibraryResolutionSourceAncestors      EmbyLibraryResolutionSource = "ancestors"
	EmbyLibraryResolutionSourceSyncPath       EmbyLibraryResolutionSource = "sync_path"
	EmbyLibraryResolutionSourceFallbackHint   EmbyLibraryResolutionSource = "fallback_hint"
)

// EmbyLibraryResolution 描述 媒体条目 的有效媒体库归属。
type EmbyLibraryResolution struct {
	LibraryID   string
	LibraryName string
	Source      EmbyLibraryResolutionSource
	Resolved    bool
	Candidates  []string
}

// EmbyRefreshTarget 描述一次 STRM 变更应刷新的 Emby 目标。
type EmbyRefreshTarget struct {
	MediaServerType     MediaServerType
	ServerID            string
	TargetType          EmbyRefreshTargetType
	ItemID              string
	ItemName            string
	ItemType            string
	Recursive           bool
	SyncPathID          uint
	FallbackLibraryId   string
	FallbackLibraryName string
	LocalPath           string   `json:"local_path,omitempty"`
	LocalPaths          []string `json:"local_paths,omitempty"`
}

// CollectedLocalPaths 返回刷新目标中去重后的非空本地 STRM/目录路径列表。
func (t EmbyRefreshTarget) CollectedLocalPaths() []string {
	var paths []string
	appendUnique := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || slices.Contains(paths, trimmed) {
			return
		}
		paths = append(paths, trimmed)
	}
	appendUnique(t.LocalPath)
	for _, p := range t.LocalPaths {
		appendUnique(p)
	}
	return paths
}

// HasActionableTarget 判断刷新目标是否携带明确的条目、媒体库或可解析本地路径。
func (t EmbyRefreshTarget) HasActionableTarget() bool {
	if t.TargetType == EmbyRefreshTargetTypeItem && strings.TrimSpace(t.ItemID) != "" {
		return true
	}
	if strings.TrimSpace(t.FallbackLibraryId) != "" {
		return true
	}
	return len(t.CollectedLocalPaths()) > 0
}

// ResolveEmbyRefreshTarget 解析 SyncFile 对应的 Emby 刷新目标。
func ResolveEmbyRefreshTarget(syncFile *SyncFile) (EmbyRefreshTarget, error) {
	return ResolveMediaLibraryRefreshTarget(MediaServerEmby, syncFile)
}

// ResolveMediaLibraryRefreshTarget 只解析所属端的当前条目和关联。
// 已绑定 SyncPathId > 0 沿用 Track 1（本地索引 -> 同季/同剧 -> 路径映射反查 -> 关联媒体库）；
// 未绑定 SyncPathId == 0 走 Track 2（路径映射反查 -> FindItemByPath -> locations_json 最长前缀 -> 安全跳过）。
func ResolveMediaLibraryRefreshTarget(kind MediaServerType, syncFile *SyncFile) (result EmbyRefreshTarget, resultErr error) {
	if err := kind.Validate(); err != nil {
		return EmbyRefreshTarget{MediaServerType: kind}, err
	}
	defer func() { result.MediaServerType = kind }()
	if syncFile == nil {
		return EmbyRefreshTarget{MediaServerType: kind, TargetType: EmbyRefreshTargetTypeLibrary}, nil
	}
	if syncFile.SyncPathId == 0 {
		localPath := strings.TrimSpace(syncFile.LocalFilePath)
		if localPath == "" {
			return EmbyRefreshTarget{MediaServerType: kind, TargetType: EmbyRefreshTargetTypeLibrary}, nil
		}
		config, err := ReadMediaLibraryConfigSnapshot(kind)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return EmbyRefreshTarget{MediaServerType: kind, TargetType: EmbyRefreshTargetTypeLibrary}, nil
		}
		if err != nil {
			return EmbyRefreshTarget{MediaServerType: kind}, err
		}
		if !config.Enabled || config.ServerURL == "" || config.APIKey == "" {
			return EmbyRefreshTarget{MediaServerType: kind, TargetType: EmbyRefreshTargetTypeLibrary}, nil
		}
		resolved, err := resolveUnboundRefreshTargetsForPath(kind, config, localPath)
		if err != nil {
			return EmbyRefreshTarget{MediaServerType: kind}, err
		}
		if len(resolved) == 0 {
			return EmbyRefreshTarget{MediaServerType: kind, TargetType: EmbyRefreshTargetTypeLibrary}, nil
		}
		if len(resolved) == 1 {
			return resolved[0], nil
		}
		return EmbyRefreshTarget{
			MediaServerType: kind,
			TargetType:      EmbyRefreshTargetTypeLibrary,
			LocalPath:       localPath,
		}, nil
	}

	withFallback := func(target EmbyRefreshTarget) EmbyRefreshTarget {
		target.MediaServerType = kind
		target.SyncPathID = syncFile.SyncPathId
		if target.LocalPath == "" && strings.TrimSpace(syncFile.LocalFilePath) != "" {
			target.LocalPath = strings.TrimSpace(syncFile.LocalFilePath)
		}
		resolution, err := resolveEmbyTargetLibraryWithDB(db.Db, target, []uint{syncFile.SyncPathId})
		if err == nil && resolution.Resolved {
			target.FallbackLibraryId = resolution.LibraryID
			target.FallbackLibraryName = resolution.LibraryName
		}
		return target
	}

	if item, err := findEmbyItemBySyncFile(syncFile, kind); err != nil {
		return EmbyRefreshTarget{MediaServerType: kind}, err
	} else if item != nil {
		return withFallback(targetFromEmbyMediaItem(item)), nil
	}

	if target, ok, err := resolveSiblingSeasonOrSeries(syncFile, kind); err != nil {
		return EmbyRefreshTarget{MediaServerType: kind}, err
	} else if ok {
		return resolveEmbyRefreshTargetWithSiblingFallback(target, syncFile.SyncPathId), nil
	}

	localPath := strings.TrimSpace(syncFile.LocalFilePath)
	var lookupPath string
	if localPath != "" {
		config, cfgErr := ReadMediaLibraryConfigSnapshot(kind)
		if cfgErr != nil && !errors.Is(cfgErr, gorm.ErrRecordNotFound) {
			helpers.AppLogger.Warnf("读取 %s 配置失败，将回退媒体库刷新：%v", kind.DisplayName(), cfgErr)
		} else if cfgErr == nil && config.Enabled && config.ServerURL != "" && config.APIKey != "" {
			var mapped *EmbyPathMapping
			lookupPath, mapped, _ = resolveLookupPathForServer(config, localPath)
			if indexedItem, idxErr := findEmbyMediaItemByPathWithDB(db.Db, kind, lookupPath); idxErr == nil && indexedItem != nil {
				return withFallback(targetFromEmbyMediaItem(indexedItem)), nil
			}
			if item, err := findEmbyItemByMappedPath(config, lookupPath, mapped); err != nil {
				helpers.AppLogger.Warnf("按路径兜底查询 媒体条目失败，将回退媒体库刷新：%v", err)
			} else if item != nil {
				target := targetFromEmbyPathItem(item)
				target.MediaServerType = kind
				target.SyncPathID = syncFile.SyncPathId
				target.LocalPath = localPath
				localResolution, localErr := resolveEmbyTargetLibraryWithDB(db.Db, target, []uint{syncFile.SyncPathId})
				if localErr == nil && localResolution.Resolved &&
					(localResolution.Source == EmbyLibraryResolutionSourceItem || localResolution.Source == EmbyLibraryResolutionSourceSiblingEpisode) {
					target.FallbackLibraryId = localResolution.LibraryID
					target.FallbackLibraryName = localResolution.LibraryName
					return target, nil
				}
				if resolution := resolveEmbyTargetLibraryRemote(target, config); resolution.Resolved {
					target.FallbackLibraryId = resolution.LibraryID
					target.FallbackLibraryName = resolution.LibraryName
					return target, nil
				}
				if matchedLibs, matchErr := matchEmbyLibrariesByPathWithDB(db.Db, kind, lookupPath); matchErr == nil && len(matchedLibs) == 1 {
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

	fallback := withFallback(EmbyRefreshTarget{
		MediaServerType: kind,
		TargetType:      EmbyRefreshTargetTypeLibrary,
		LocalPath:       localPath,
	})
	if fallback.FallbackLibraryId == "" && lookupPath != "" {
		if boundLibs, err := GetEmbyLibraryIdsBySyncPathId(kind, syncFile.SyncPathId); err == nil && len(boundLibs) == 0 {
			if matchedLibs, matchErr := matchEmbyLibrariesByPathWithDB(db.Db, kind, lookupPath); matchErr == nil && len(matchedLibs) == 1 {
				fallback.FallbackLibraryId = matchedLibs[0].LibraryId
				fallback.FallbackLibraryName = matchedLibs[0].Name
			}
		}
	}
	return fallback, nil
}

func findEmbyItemBySyncFile(syncFile *SyncFile, kinds ...MediaServerType) (*EmbyMediaItem, error) {
	kind := refreshServerType(kinds...)
	if syncFile == nil {
		return nil, nil
	}
	lookupKey := syncFileLookupKey(*syncFile)
	if syncFile.ID == 0 && lookupKey == "" {
		return nil, nil
	}
	var query *gorm.DB
	switch {
	case syncFile.ID > 0 && lookupKey != "":
		query = db.Db.Where("sync_file_id = ? OR pick_code = ?", syncFile.ID, lookupKey)
	case syncFile.ID > 0:
		query = db.Db.Where("sync_file_id = ?", syncFile.ID)
	default:
		query = db.Db.Where("pick_code = ?", lookupKey)
	}
	var relation EmbyMediaSyncFile
	err := query.Where("media_server_type = ?", kind).Order("id ASC").First(&relation).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return findEmbyMediaItemByRelation(relation, syncFile, kind)
}

func findEmbyMediaItemByRelation(relation EmbyMediaSyncFile, syncFile *SyncFile, kinds ...MediaServerType) (*EmbyMediaItem, error) {
	kind := refreshServerType(kinds...)
	var item EmbyMediaItem
	itemID := relation.EmbyItemId
	err := db.Db.Where("media_server_type = ? AND item_id = ?", kind, itemID).
		Order("id ASC").
		First(&item).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func resolveEmbyRefreshTargetWithSiblingFallback(target EmbyRefreshTarget, syncPathID uint) EmbyRefreshTarget {
	resolution, err := resolveEmbyTargetLibraryWithDB(db.Db, target, []uint{syncPathID})
	if err == nil && resolution.Resolved {
		target.FallbackLibraryId = resolution.LibraryID
		target.FallbackLibraryName = resolution.LibraryName
		return target
	}
	if len(resolution.Candidates) > 1 {
		if remoteResolution := resolveEmbyTargetLibraryRemote(target); remoteResolution.Resolved {
			target.FallbackLibraryId = remoteResolution.LibraryID
			target.FallbackLibraryName = remoteResolution.LibraryName
		}
	}
	return target
}

func resolveSiblingSeasonOrSeries(syncFile *SyncFile, kinds ...MediaServerType) (EmbyRefreshTarget, bool, error) {
	kind := refreshServerType(kinds...)
	if syncFile == nil || syncFile.RemoteDirPath == "" || syncFile.SyncPathId == 0 {
		return EmbyRefreshTarget{MediaServerType: kind}, false, nil
	}
	var siblings []SyncFile
	query := db.Db.Where("sync_path_id = ? AND remote_dir_path = ?", syncFile.SyncPathId, syncFile.RemoteDirPath)
	if syncFile.ID > 0 {
		query = query.Where("id <> ?", syncFile.ID)
	}
	if err := query.Order("id DESC").Limit(50).Find(&siblings).Error; err != nil {
		return EmbyRefreshTarget{MediaServerType: kind}, false, err
	}
	var seasonTargetWithoutLibrary EmbyRefreshTarget
	var seriesTargetWithoutLibrary EmbyRefreshTarget
	for _, sibling := range siblings {
		item, err := findEmbyItemBySyncFile(&sibling, kind)
		if err != nil {
			return EmbyRefreshTarget{MediaServerType: kind}, false, err
		}
		if item == nil || item.Type != "Episode" {
			continue
		}
		if item.SeasonId != "" {
			target := EmbyRefreshTarget{MediaServerType: kind,
				ServerID:   item.ServerId,
				TargetType: EmbyRefreshTargetTypeItem,
				ItemID:     item.SeasonId,
				ItemName:   item.SeasonName,
				ItemType:   "Season",
				Recursive:  true,
			}
			if item.LibraryId != "" {
				return target, true, nil
			}
			if seasonTargetWithoutLibrary.ItemID == "" {
				seasonTargetWithoutLibrary = target
			}
			continue
		}
		if item.SeriesId != "" {
			target := EmbyRefreshTarget{MediaServerType: kind,
				ServerID:   item.ServerId,
				TargetType: EmbyRefreshTargetTypeItem,
				ItemID:     item.SeriesId,
				ItemName:   item.SeriesName,
				ItemType:   "Series",
				Recursive:  true,
			}
			if item.LibraryId != "" {
				return target, true, nil
			}
			if seriesTargetWithoutLibrary.ItemID == "" {
				seriesTargetWithoutLibrary = target
			}
		}
	}
	if seasonTargetWithoutLibrary.ItemID != "" {
		return seasonTargetWithoutLibrary, true, nil
	}
	if seriesTargetWithoutLibrary.ItemID != "" {
		return seriesTargetWithoutLibrary, true, nil
	}
	return EmbyRefreshTarget{MediaServerType: kind}, false, nil
}

func resolveLookupPathForServer(config *MediaServerConfig, localPath string) (string, *EmbyPathMapping, bool) {
	trimmed := strings.TrimSpace(localPath)
	if trimmed == "" {
		return "", nil, false
	}
	if config != nil && len(config.PathMappings) > 0 {
		if remotePath, mapping, ok := MapLocalPathToRemote(trimmed, config.PathMappings); ok {
			return remotePath, mapping, true
		}
	}
	return trimmed, nil, false
}

func mediaPathQueryCandidates(lookupPath string) []string {
	trimmed := strings.TrimSpace(lookupPath)
	if trimmed == "" {
		return nil
	}
	candidates := []string{trimmed}
	if norm, windows, err := normalizeEmbyMappingPath(trimmed); err == nil {
		if norm != trimmed {
			candidates = append(candidates, norm)
		}
		if windows {
			backslash := strings.ReplaceAll(norm, "/", `\`)
			if !slices.Contains(candidates, backslash) {
				candidates = append(candidates, backslash)
			}
		}
	}
	return candidates
}

func findEmbyMediaItemByPathWithDB(tx *gorm.DB, kind MediaServerType, lookupPath string) (*EmbyMediaItem, error) {
	if tx == nil || kind.Validate() != nil {
		return nil, nil
	}
	candidates := mediaPathQueryCandidates(lookupPath)
	if len(candidates) == 0 {
		return nil, nil
	}
	var item EmbyMediaItem
	err := tx.Where("media_server_type = ? AND path IN ?", kind, candidates).Order("id ASC").First(&item).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func findEmbyItemByPath(syncFile *SyncFile, kinds ...MediaServerType) (*embyclientrestgo.BaseItemDtoV2, error) {
	kind := refreshServerType(kinds...)
	if syncFile == nil || strings.TrimSpace(syncFile.LocalFilePath) == "" {
		return nil, nil
	}
	config, err := ReadMediaLibraryConfigSnapshot(kind)
	if err != nil || !config.Enabled || config.ServerURL == "" || config.APIKey == "" {
		return nil, err
	}
	lookupPath, mapping, _ := resolveLookupPathForServer(config, syncFile.LocalFilePath)
	return findEmbyItemByMappedPath(config, lookupPath, mapping)
}

func findEmbyItemByMappedPath(config *MediaServerConfig, lookupPath string, mapping *EmbyPathMapping) (*embyclientrestgo.BaseItemDtoV2, error) {
	if config == nil || !config.Enabled || config.ServerURL == "" || config.APIKey == "" || strings.TrimSpace(lookupPath) == "" {
		return nil, nil
	}
	// Jellyfin 不支持 Emby 的 /Items?Path=... 查询，跳过远端路径查询，避免多余请求。
	if config.MediaServerType == MediaServerJellyfin {
		return nil, nil
	}
	client := config.Client()
	queryPath := func(path string) (*embyclientrestgo.BaseItemDtoV2, error) {
		item, err := client.FindItemByPath(path)
		if err != nil || item != nil {
			return item, err
		}
		if norm, windows, normErr := normalizeEmbyMappingPath(path); normErr == nil && windows {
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
	parentDir, ok := normalizedMappingParentDir(lookupPath)
	if !ok {
		return nil, nil
	}
	if mapping != nil {
		rel, inside := mapping.RelativePath(parentDir)
		if !inside || rel == "." {
			return nil, nil
		}
	}
	if isEmbyLibraryRootLocationWithDB(db.Db, config.MediaServerType, parentDir) {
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
func resolveUnboundRefreshTargetsForPath(kind MediaServerType, config *MediaServerConfig, localPath string) ([]EmbyRefreshTarget, error) {
	trimmed := strings.TrimSpace(localPath)
	if trimmed == "" || config == nil {
		return nil, nil
	}
	lookupPath, mapping, _ := resolveLookupPathForServer(config, trimmed)

	if indexedItem, err := findEmbyMediaItemByPathWithDB(db.Db, kind, lookupPath); err != nil {
		return nil, err
	} else if indexedItem != nil {
		target := targetFromEmbyMediaItem(indexedItem)
		target.MediaServerType = kind
		target.LocalPath = trimmed
		if target.FallbackLibraryId != "" && target.FallbackLibraryName == "" {
			target.FallbackLibraryName = embyLibraryNameWithDB(db.Db, target.FallbackLibraryId, "", kind)
		}
		return []EmbyRefreshTarget{target}, nil
	}

	if item, err := findEmbyItemByMappedPath(config, lookupPath, mapping); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("按路径查询 %s 媒体条目失败，将尝试按媒体库路径前缀匹配：%v", kind.DisplayName(), err)
		}
	} else if item != nil {
		target := targetFromEmbyPathItem(item)
		target.MediaServerType = kind
		target.LocalPath = trimmed
		localResolution, localErr := resolveEmbyTargetLibraryWithDB(db.Db, target, nil)
		if localErr == nil && localResolution.Resolved &&
			(localResolution.Source == EmbyLibraryResolutionSourceItem || localResolution.Source == EmbyLibraryResolutionSourceSiblingEpisode) {
			target.FallbackLibraryId = localResolution.LibraryID
			target.FallbackLibraryName = localResolution.LibraryName
			return []EmbyRefreshTarget{target}, nil
		}
		if resolution := resolveEmbyTargetLibraryRemote(target, config); resolution.Resolved {
			target.FallbackLibraryId = resolution.LibraryID
			target.FallbackLibraryName = resolution.LibraryName
			return []EmbyRefreshTarget{target}, nil
		}
		if matchedLibs, matchErr := matchEmbyLibrariesByPathWithDB(db.Db, kind, lookupPath); matchErr == nil && len(matchedLibs) == 1 {
			target.FallbackLibraryId = matchedLibs[0].LibraryId
			target.FallbackLibraryName = matchedLibs[0].Name
		}
		return []EmbyRefreshTarget{target}, nil
	}

	matchedLibs, err := matchEmbyLibrariesByPathWithDB(db.Db, kind, lookupPath)
	if err != nil {
		return nil, err
	}
	if len(matchedLibs) > 0 {
		targets := make([]EmbyRefreshTarget, 0, len(matchedLibs))
		for _, lib := range matchedLibs {
			targets = append(targets, EmbyRefreshTarget{
				MediaServerType:     kind,
				TargetType:          EmbyRefreshTargetTypeLibrary,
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

func targetFromEmbyMediaItem(item *EmbyMediaItem) EmbyRefreshTarget {
	if item == nil {
		return EmbyRefreshTarget{TargetType: EmbyRefreshTargetTypeLibrary}
	}
	itemID := item.ItemId
	if itemID == "" && item.ItemIdInt > 0 {
		itemID = fmt.Sprintf("%d", item.ItemIdInt)
	}
	target := EmbyRefreshTarget{
		MediaServerType: item.MediaServerType,
		ServerID:        item.ServerId,
		TargetType:      EmbyRefreshTargetTypeItem,
		ItemID:          itemID,
		ItemName:        item.Name,
		ItemType:        item.Type,
		Recursive:       isRecursiveEmbyRefreshType(item.Type),
	}
	if item.LibraryId != "" {
		target.FallbackLibraryId = item.LibraryId
	}
	return target
}

func targetFromEmbyPathItem(item *embyclientrestgo.BaseItemDtoV2) EmbyRefreshTarget {
	if item == nil {
		return EmbyRefreshTarget{TargetType: EmbyRefreshTargetTypeLibrary}
	}
	return EmbyRefreshTarget{
		TargetType: EmbyRefreshTargetTypeItem,
		ItemID:     item.Id,
		ItemName:   item.Name,
		ItemType:   item.Type,
		Recursive:  isRecursiveEmbyRefreshType(item.Type),
	}
}

func isRecursiveEmbyRefreshType(itemType string) bool {
	switch itemType {
	case "Season", "Series", "Folder":
		return true
	default:
		return false
	}
}

func firstEmbyLibraryForSyncPath(syncPathID uint, kinds ...MediaServerType) (string, string) {
	kind := refreshServerType(kinds...)
	return firstEmbyLibraryForSyncPathWithDB(db.Db, syncPathID, kind)
}

func firstEmbyLibraryForSyncPathWithDB(tx *gorm.DB, syncPathID uint, kinds ...MediaServerType) (string, string) {
	kind := refreshServerType(kinds...)
	if tx == nil || syncPathID == 0 {
		return "", ""
	}
	var relations []EmbyLibrarySyncPath
	if err := tx.Where("media_server_type = ?", kind).Where("sync_path_id = ?", syncPathID).Find(&relations).Error; err != nil {
		helpers.AppLogger.Errorf("查询同步目录 %d 关联 媒体库失败：%v", syncPathID, err)
		return "", ""
	}
	sort.Slice(relations, func(i, j int) bool {
		return relations[i].LibraryId < relations[j].LibraryId
	})
	for _, relation := range relations {
		if relation.LibraryId != "" {
			return relation.LibraryId, relation.LibraryName
		}
	}
	return "", ""
}

func resolveEmbyTargetLibraryWithDB(tx *gorm.DB, target EmbyRefreshTarget, syncPathIDs []uint) (EmbyLibraryResolution, error) {
	kind := refreshTargetServerType(target)
	if err := kind.Validate(); err != nil {
		return EmbyLibraryResolution{}, err
	}
	if tx == nil {
		return EmbyLibraryResolution{}, nil
	}
	if err := validateEmbyRefreshIndexServer(tx, target); err != nil {
		if errors.Is(err, ErrEmbySnapshotStale) {
			return EmbyLibraryResolution{}, nil
		}
		return EmbyLibraryResolution{}, err
	}
	candidates, names, err := embyLibrariesForSyncPathsWithDB(tx, syncPathIDs, kind)
	if err != nil {
		return EmbyLibraryResolution{}, err
	}
	resolved := EmbyLibraryResolution{Candidates: candidates}
	if target.TargetType != EmbyRefreshTargetTypeItem || target.ItemID == "" {
		return resolved, nil
	}

	if libraryIDs, err := embyItemLibraryIDsWithDB(tx, target.ItemID, kind, target.ServerID); err != nil {
		return resolved, err
	} else if len(libraryIDs) == 1 {
		return resolvedEmbyLibrary(libraryIDs[0], embyLibraryNameWithDB(tx, libraryIDs[0], names[libraryIDs[0]], kind), EmbyLibraryResolutionSourceItem, candidates), nil
	} else if len(libraryIDs) > 1 {
		resolved.Candidates = mergeStringIds(candidates, libraryIDs)
		return resolved, nil
	}

	if libraryIDs, err := siblingEpisodeLibraryIDsWithDB(tx, target); err != nil {
		return resolved, err
	} else if len(libraryIDs) == 1 {
		return resolvedEmbyLibrary(libraryIDs[0], embyLibraryNameWithDB(tx, libraryIDs[0], names[libraryIDs[0]], kind), EmbyLibraryResolutionSourceSiblingEpisode, candidates), nil
	} else if len(libraryIDs) > 1 {
		resolved.Candidates = mergeStringIds(candidates, libraryIDs)
		return resolved, nil
	}

	if len(candidates) == 1 {
		return resolvedEmbyLibrary(candidates[0], embyLibraryNameWithDB(tx, candidates[0], names[candidates[0]], kind), EmbyLibraryResolutionSourceSyncPath, candidates), nil
	}
	return resolved, nil
}

// embyLibraryNameWithDB 从当前关联、全局关联或媒体库表补全媒体库名称。
func embyLibraryNameWithDB(tx *gorm.DB, libraryID string, knownName string, kinds ...MediaServerType) string {
	kind := refreshServerType(kinds...)
	if knownName != "" || tx == nil || libraryID == "" {
		return knownName
	}

	var relation EmbyLibrarySyncPath
	if err := tx.Where("media_server_type = ?", kind).Where("library_id = ? AND library_name <> ''", libraryID).Order("id ASC").First(&relation).Error; err == nil {
		return relation.LibraryName
	}

	var library EmbyLibrary
	if err := tx.Where("media_server_type = ?", kind).Where("library_id = ? AND name <> ''", libraryID).Order("id ASC").First(&library).Error; err == nil {
		return library.Name
	}
	return ""
}

func embyItemLibraryIDsWithDB(tx *gorm.DB, itemID string, kind MediaServerType, serverID string) ([]string, error) {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return []string{}, nil
	}
	query := tx.Model(&EmbyMediaItem{}).Where("media_server_type = ?", kind).Where("item_id = ?", itemID)
	if serverID != "" {
		query = query.Where("server_id = ?", serverID)
	}
	var libraryIDs []string
	if err := query.Where("library_id <> ''").Distinct("library_id").Pluck("library_id", &libraryIDs).Error; err != nil {
		return nil, err
	}
	return mergeStringIds(libraryIDs, nil), nil
}

func siblingEpisodeLibraryIDsWithDB(tx *gorm.DB, target EmbyRefreshTarget) ([]string, error) {
	kind := refreshTargetServerType(target)
	query := tx.Model(&EmbyMediaItem{}).Where("media_server_type = ?", kind)
	if target.ServerID != "" {
		query = query.Where("server_id = ?", target.ServerID)
	}
	var column string
	switch target.ItemType {
	case "Season":
		column = "season_id"
	case "Series":
		column = "series_id"
	case "":
		var libraryIDs []string
		if err := query.
			Where("type = ? AND (season_id = ? OR series_id = ?) AND library_id <> ''", "Episode", target.ItemID, target.ItemID).
			Distinct("library_id").
			Pluck("library_id", &libraryIDs).Error; err != nil {
			return nil, err
		}
		return mergeStringIds(libraryIDs, nil), nil
	default:
		return []string{}, nil
	}
	var libraryIDs []string
	if err := query.
		Where("type = ? AND "+column+" = ? AND library_id <> ''", "Episode", target.ItemID).
		Distinct("library_id").
		Pluck("library_id", &libraryIDs).Error; err != nil {
		return nil, err
	}
	return mergeStringIds(libraryIDs, nil), nil
}

func embyLibrariesForSyncPathsWithDB(tx *gorm.DB, syncPathIDs []uint, kinds ...MediaServerType) ([]string, map[string]string, error) {
	kind := refreshServerType(kinds...)
	syncPathIDs = mergeSyncPathIds(syncPathIDs, nil)
	if len(syncPathIDs) == 0 {
		return []string{}, map[string]string{}, nil
	}
	var relations []EmbyLibrarySyncPath
	if err := tx.Where("media_server_type = ?", kind).Where("sync_path_id IN ?", syncPathIDs).Find(&relations).Error; err != nil {
		return nil, nil, err
	}
	names := make(map[string]string, len(relations))
	libraryIDs := make([]string, 0, len(relations))
	for _, relation := range relations {
		if relation.LibraryId == "" {
			continue
		}
		libraryIDs = append(libraryIDs, relation.LibraryId)
		if names[relation.LibraryId] == "" {
			names[relation.LibraryId] = relation.LibraryName
		}
	}
	return mergeStringIds(libraryIDs, nil), names, nil
}

func resolvedEmbyLibrary(libraryID string, libraryName string, source EmbyLibraryResolutionSource, candidates []string) EmbyLibraryResolution {
	return EmbyLibraryResolution{
		LibraryID:   libraryID,
		LibraryName: libraryName,
		Source:      source,
		Resolved:    libraryID != "",
		Candidates:  mergeStringIds(candidates, nil),
	}
}

func resolveEmbyTargetLibraryRemote(target EmbyRefreshTarget, configs ...*MediaServerConfig) EmbyLibraryResolution {
	return resolveEmbyTargetLibraryRemoteContext(context.Background(), target, configs...)
}

func resolveEmbyTargetLibraryRemoteContext(ctx context.Context, target EmbyRefreshTarget, configs ...*MediaServerConfig) EmbyLibraryResolution {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return EmbyLibraryResolution{}
	}
	var config *MediaServerConfig
	var err error
	if len(configs) > 0 {
		config = configs[0]
	} else {
		config, err = ReadMediaLibraryConfigSnapshot(refreshTargetServerType(target))
	}
	if err != nil || !config.Enabled || target.ItemID == "" || config.ServerURL == "" || config.APIKey == "" {
		return EmbyLibraryResolution{}
	}
	cacheKey := string(config.MediaServerType) + "\x00" + config.ServerURL + "\x00" + config.APIKey + "\x00" + target.ServerID + "\x00" + target.ItemID
	if resolution, ok := getCachedEmbyRemoteLibraryResolution(cacheKey); ok {
		return resolution
	}

	embyRemoteLibraryResolutionCache.Lock()
	if entry, ok := embyRemoteLibraryResolutionCache.entries[cacheKey]; ok && time.Now().Before(entry.expiresAt) {
		embyRemoteLibraryResolutionCache.Unlock()
		return entry.resolution
	}
	if done, ok := embyRemoteLibraryResolutionCache.inFlight[cacheKey]; ok {
		embyRemoteLibraryResolutionCache.Unlock()
		select {
		case <-ctx.Done():
			return EmbyLibraryResolution{}
		case <-done:
		}
		if resolution, ok := getCachedEmbyRemoteLibraryResolution(cacheKey); ok {
			return resolution
		}
		return EmbyLibraryResolution{}
	}
	done := make(chan struct{})
	embyRemoteLibraryResolutionCache.inFlight[cacheKey] = done
	embyRemoteLibraryResolutionCache.Unlock()

	resolution := resolveEmbyTargetLibraryRemoteUncachedContext(ctx, target, config)
	embyRemoteLibraryResolutionCache.Lock()
	delete(embyRemoteLibraryResolutionCache.inFlight, cacheKey)
	if resolution.Resolved || len(resolution.Candidates) > 0 {
		embyRemoteLibraryResolutionCache.entries[cacheKey] = embyRemoteLibraryResolutionCacheEntry{
			resolution: resolution,
			expiresAt:  time.Now().Add(embyRemoteLibraryResolutionCacheTTL),
		}
	}
	close(done)
	embyRemoteLibraryResolutionCache.Unlock()
	return resolution
}

func getCachedEmbyRemoteLibraryResolution(cacheKey string) (EmbyLibraryResolution, bool) {
	embyRemoteLibraryResolutionCache.Lock()
	defer embyRemoteLibraryResolutionCache.Unlock()
	entry, ok := embyRemoteLibraryResolutionCache.entries[cacheKey]
	if !ok || !time.Now().Before(entry.expiresAt) {
		if ok {
			delete(embyRemoteLibraryResolutionCache.entries, cacheKey)
		}
		return EmbyLibraryResolution{}, false
	}
	return entry.resolution, true
}

func resolveEmbyTargetLibraryRemoteUncached(target EmbyRefreshTarget, configs ...*MediaServerConfig) EmbyLibraryResolution {
	return resolveEmbyTargetLibraryRemoteUncachedContext(context.Background(), target, configs...)
}

func resolveEmbyTargetLibraryRemoteUncachedContext(ctx context.Context, target EmbyRefreshTarget, configs ...*MediaServerConfig) EmbyLibraryResolution {
	if ctx == nil {
		ctx = context.Background()
	}
	var config *MediaServerConfig
	var err error
	if len(configs) > 0 {
		config = configs[0]
	} else {
		config, err = ReadMediaLibraryConfigSnapshot(refreshTargetServerType(target))
	}
	if err != nil || !config.Enabled {
		return EmbyLibraryResolution{}
	}
	client := config.Client()
	libraries, err := client.GetItemLibraryIDContext(ctx, target.ItemID)
	if err != nil {
		helpers.AppLogger.Warnf("远端解析 媒体条目 %s 所属媒体库失败：%v", target.ItemID, err)
		return EmbyLibraryResolution{}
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
	ids = mergeStringIds(ids, nil)
	if len(ids) != 1 {
		return EmbyLibraryResolution{Candidates: ids}
	}
	return resolvedEmbyLibrary(ids[0], names[ids[0]], EmbyLibraryResolutionSourceAncestors, ids)
}

func containsString(values []string, target string) bool {
	return slices.Contains(values, target)
}

// refreshServerType 保留旧 Emby 私有调用的固定归属。
func refreshServerType(kinds ...MediaServerType) MediaServerType {
	if len(kinds) == 0 {
		return MediaServerEmby
	}
	return kinds[0]
}

func refreshTargetServerType(target EmbyRefreshTarget) MediaServerType {
	if target.MediaServerType == "" {
		return MediaServerEmby
	}
	return target.MediaServerType
}

// 库关联只有本端归属；索引属于另一实例时不能给刷新任务补上当前身份。
func validateEmbyRefreshIndexServer(tx *gorm.DB, target EmbyRefreshTarget) error {
	kind := refreshTargetServerType(target)
	if err := kind.Validate(); err != nil {
		return err
	}
	if target.ServerID == "" {
		return nil
	}
	var states []EmbyIndexState
	if err := tx.Select("server_id").Where("media_server_type = ?", kind).Limit(1).Find(&states).Error; err != nil {
		return err
	}
	if len(states) > 0 && states[0].ServerID != "" && states[0].ServerID != target.ServerID {
		return ErrEmbySnapshotStale
	}
	return nil
}

// ResolveMediaLibraryRefreshTargets 为每个已启用端记录真实目标身份，单端错误不跳过另一端。
func ResolveMediaLibraryRefreshTargets(syncFile *SyncFile) ([]EmbyRefreshTarget, error) {
	if syncFile != nil && syncFile.SyncPathId == 0 {
		localPath := strings.TrimSpace(syncFile.LocalFilePath)
		if localPath == "" {
			return nil, nil
		}
		return ResolveMediaLibraryRefreshTargetsByLocalPaths([]string{localPath})
	}
	var targets []EmbyRefreshTarget
	var errs []error
	for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
		config, err := ReadMediaLibraryConfigSnapshot(kind)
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
func ResolveMediaLibraryRefreshTargetsByLocalPath(kind MediaServerType, localPath string) ([]EmbyRefreshTarget, error) {
	if err := kind.Validate(); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(localPath)
	if trimmed == "" {
		return nil, nil
	}
	config, err := ReadMediaLibraryConfigSnapshot(kind)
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
	var frozenTargets []EmbyRefreshTarget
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
func ResolveMediaLibraryRefreshTargetsByLocalPaths(localPaths []string) ([]EmbyRefreshTarget, error) {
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
	var targets []EmbyRefreshTarget
	var errs []error
	for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
		config, err := ReadMediaLibraryConfigSnapshot(kind)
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
		var resolved []EmbyRefreshTarget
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

func resolveCurrentMediaLibraryServerID(kind MediaServerType, config *MediaServerConfig) (string, error) {
	// 同一连接可离线冻结原身份；入队校验本地归属，执行前核验远端。
	var state EmbyIndexState
	if err := db.Db.Where("media_server_type = ? AND server_config_key = ?", kind, EmbyServerConfigIdentity(config)).Limit(1).Find(&state).Error; err != nil {
		return "", err
	}
	if state.ServerID != "" {
		return state.ServerID, nil
	}
	return config.Client().GetServerID(context.Background())
}

func applyFrozenServerIDToRefreshTarget(kind MediaServerType, serverID string, target EmbyRefreshTarget) (EmbyRefreshTarget, error) {
	if target.ServerID != "" && target.ServerID != serverID {
		return EmbyRefreshTarget{}, errors.New("刷新目标所属服务器已变更")
	}
	target.MediaServerType = kind
	target.ServerID = serverID
	if err := validateEmbyRefreshIndexServer(db.Db, target); err != nil {
		return EmbyRefreshTarget{}, err
	}
	return target, nil
}

func freezeMediaLibraryRefreshTargetServerID(kind MediaServerType, config *MediaServerConfig, target EmbyRefreshTarget) (EmbyRefreshTarget, error) {
	serverID, err := resolveCurrentMediaLibraryServerID(kind, config)
	if err != nil {
		return EmbyRefreshTarget{}, err
	}
	return applyFrozenServerIDToRefreshTarget(kind, serverID, target)
}
