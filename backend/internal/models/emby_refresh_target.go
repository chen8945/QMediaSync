package models

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
)

// EmbyRefreshTargetType 是 Emby 刷新目标类型。
type EmbyRefreshTargetType string

const (
	EmbyRefreshTargetTypeLibrary EmbyRefreshTargetType = EmbyLibraryRefreshTargetTypeLibrary
	EmbyRefreshTargetTypeItem    EmbyRefreshTargetType = EmbyLibraryRefreshTargetTypeItem
)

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

// ResolveEmbyRefreshTarget 解析 SyncFile 对应的 Emby 刷新目标（委托 internal/emby 执行）。
func ResolveEmbyRefreshTarget(syncFile *SyncFile) (EmbyRefreshTarget, error) {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.ResolveEmbyRefreshTarget != nil {
		return hooks.ResolveEmbyRefreshTarget(syncFile)
	}
	return EmbyRefreshTarget{MediaServerType: MediaServerEmby, TargetType: EmbyRefreshTargetTypeLibrary}, nil
}

// ResolveMediaLibraryRefreshTarget 解析指定媒体服务器端的刷新目标（委托 internal/emby 执行）。
func ResolveMediaLibraryRefreshTarget(kind MediaServerType, syncFile *SyncFile) (EmbyRefreshTarget, error) {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.ResolveMediaLibraryRefreshTarget != nil {
		return hooks.ResolveMediaLibraryRefreshTarget(kind, syncFile)
	}
	return EmbyRefreshTarget{MediaServerType: kind, TargetType: EmbyRefreshTargetTypeLibrary}, nil
}

// ResolveMediaLibraryRefreshTargets 为每个已启用端解析并冻结刷新目标（委托 internal/emby 执行）。
func ResolveMediaLibraryRefreshTargets(syncFile *SyncFile) ([]EmbyRefreshTarget, error) {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.ResolveMediaLibraryRefreshTargets != nil {
		return hooks.ResolveMediaLibraryRefreshTargets(syncFile)
	}
	return nil, nil
}

// ResolveMediaLibraryRefreshTargetsByLocalPath 按本地 STRM/目录路径为指定媒体服务器解析未绑定刷新目标。
func ResolveMediaLibraryRefreshTargetsByLocalPath(kind MediaServerType, localPath string) ([]EmbyRefreshTarget, error) {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.ResolveMediaLibraryRefreshTargetsByLocalPath != nil {
		return hooks.ResolveMediaLibraryRefreshTargetsByLocalPath(kind, localPath)
	}
	return nil, nil
}

// ResolveMediaLibraryRefreshTargetsByLocalPaths 按本地 STRM/目录路径列表为所有已启用端解析未绑定刷新目标。
func ResolveMediaLibraryRefreshTargetsByLocalPaths(localPaths []string) ([]EmbyRefreshTarget, error) {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.ResolveMediaLibraryRefreshTargetsByLocalPaths != nil {
		return hooks.ResolveMediaLibraryRefreshTargetsByLocalPaths(localPaths)
	}
	return nil, nil
}

func resolveEmbyTargetLibraryRemote(target EmbyRefreshTarget, configs ...*MediaServerConfig) EmbyLibraryResolution {
	return resolveEmbyTargetLibraryRemoteContext(context.Background(), target, configs...)
}

func resolveEmbyTargetLibraryRemoteContext(ctx context.Context, target EmbyRefreshTarget, configs ...*MediaServerConfig) EmbyLibraryResolution {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.ResolveTargetLibraryRemoteContext != nil {
		return hooks.ResolveTargetLibraryRemoteContext(ctx, target, configs...)
	}
	return EmbyLibraryResolution{}
}

// NormalizeEmbyRefreshTargets 规范化并去重刷新目标切片。
func NormalizeEmbyRefreshTargets(targets []EmbyRefreshTarget) []EmbyRefreshTarget {
	return normalizeEmbyRefreshTargets(targets)
}

// FindEmbyItemBySyncFile 按本地索引关系查找同步文件对应的媒体条目。
func FindEmbyItemBySyncFile(syncFile *SyncFile, kinds ...MediaServerType) (*EmbyMediaItem, error) {
	return findEmbyItemBySyncFile(syncFile, kinds...)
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

// ResolveSiblingSeasonOrSeries 根据同目录同级剧集反查所属季或剧集刷新目标。
func ResolveSiblingSeasonOrSeries(syncFile *SyncFile, kinds ...MediaServerType) (EmbyRefreshTarget, bool, error) {
	return resolveSiblingSeasonOrSeries(syncFile, kinds...)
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

// ResolveLookupPathForServer 将本地 STRM 路径按服务器路径映射转换为远端查询路径。
func ResolveLookupPathForServer(config *MediaServerConfig, localPath string) (string, *EmbyPathMapping, bool) {
	return resolveLookupPathForServer(config, localPath)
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

// FindEmbyMediaItemByPathWithDB 按媒体服务器路径在本地索引表中查找条目。
func FindEmbyMediaItemByPathWithDB(tx *gorm.DB, kind MediaServerType, lookupPath string) (*EmbyMediaItem, error) {
	return findEmbyMediaItemByPathWithDB(tx, kind, lookupPath)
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

// MatchEmbyLibrariesByPathWithDB 按 media_server_libraries.locations_json 最长前缀匹配归属媒体库。
func MatchEmbyLibrariesByPathWithDB(tx *gorm.DB, kind MediaServerType, candidatePath string) ([]EmbyLibrary, error) {
	return matchEmbyLibrariesByPathWithDB(tx, kind, candidatePath)
}

// IsEmbyLibraryRootLocationWithDB 判断给定路径是否恰好是某个媒体库的根目录。
func IsEmbyLibraryRootLocationWithDB(tx *gorm.DB, kind MediaServerType, candidatePath string) bool {
	return isEmbyLibraryRootLocationWithDB(tx, kind, candidatePath)
}

// NormalizedMappingParentDir 计算规范化路径的父目录。
func NormalizedMappingParentDir(value string) (string, bool) {
	return normalizedMappingParentDir(value)
}

// TargetFromEmbyMediaItem 将本地媒体条目记录转换为条目级刷新目标。
func TargetFromEmbyMediaItem(item *EmbyMediaItem) EmbyRefreshTarget {
	return targetFromEmbyMediaItem(item)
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

// IsRecursiveEmbyRefreshType 判断媒体条目类型是否需要递归刷新子项。
func IsRecursiveEmbyRefreshType(itemType string) bool {
	return isRecursiveEmbyRefreshType(itemType)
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

// ResolveEmbyTargetLibraryWithDB 基于本地索引与同步目录关联解析刷新目标的归属媒体库。
func ResolveEmbyTargetLibraryWithDB(tx *gorm.DB, target EmbyRefreshTarget, syncPathIDs []uint) (EmbyLibraryResolution, error) {
	return resolveEmbyTargetLibraryWithDB(tx, target, syncPathIDs)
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

// EmbyLibraryNameWithDB 从当前关联、全局关联或媒体库表补全媒体库名称。
func EmbyLibraryNameWithDB(tx *gorm.DB, libraryID string, knownName string, kinds ...MediaServerType) string {
	return embyLibraryNameWithDB(tx, libraryID, knownName, kinds...)
}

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

// ResolvedEmbyLibrary 构造已确认归属的媒体库解析结果。
func ResolvedEmbyLibrary(libraryID string, libraryName string, source EmbyLibraryResolutionSource, candidates []string) EmbyLibraryResolution {
	return resolvedEmbyLibrary(libraryID, libraryName, source, candidates)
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

// EmbyRefreshTargetServerType 返回刷新目标所属的媒体服务器类型（空值兼容回退为 Emby）。
func EmbyRefreshTargetServerType(target EmbyRefreshTarget) MediaServerType {
	return refreshTargetServerType(target)
}

func refreshTargetServerType(target EmbyRefreshTarget) MediaServerType {
	if target.MediaServerType == "" {
		return MediaServerEmby
	}
	return target.MediaServerType
}

// ValidateEmbyRefreshIndexServer 核对目标服务器身份与本端索引状态是否匹配。
// 库关联只有本端归属；索引属于另一实例时不能给刷新任务补上当前身份。
func ValidateEmbyRefreshIndexServer(tx *gorm.DB, target EmbyRefreshTarget) error {
	return validateEmbyRefreshIndexServer(tx, target)
}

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
