package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

var (
	ErrEmbyRemoteFileAbsent   = errors.New("远端已确认不存在原文件")
	ErrEmbyDeleteUnverified   = models.ErrEmbyDeleteUnverified
	ErrEmbyDeleteUnsupported  = errors.New("该来源不支持媒体服务器联动删除")
	ErrEmbyDeleteDisabled     = errors.New("媒体服务器联动删除未获授权")
	ErrEmbyDeletionReappeared = errors.New("该文件此前已确认删除，同一位置又出现同名文件；为防误删已保留，等待再次核验")
)

// EmbyDeleteProvider 只处理单个冻结文件，List 必须返回完整新鲜目录清单。
// Delete 必须在最后一次远端读取后调用非 nil guard，再发送一次不自动重放的删除请求。
type EmbyDeleteProvider interface {
	Stat(context.Context, models.EmbyFrozenFile) (models.EmbyRemoteFile, error)
	List(context.Context, models.EmbyFrozenFile) ([]models.EmbyRemoteFile, error)
	Delete(context.Context, models.EmbyFrozenFile, func() error) (bool, error)
}

type EmbyDeleteProviderFactory func(models.EmbyFrozenFile) (EmbyDeleteProvider, error)

// EmbyDeletionVerifier 由事件处理层在实际执行前核验服务器、原条目/STRM 和存活使用者。
// nil 不授权删除；返回 nil 才表示这些独立证据均已通过。
type EmbyDeletionVerifier func(context.Context, models.EmbyDeletionInput, models.EmbyDeletionTarget) error

// CaptureEmbyDeletionTx 与收件和 RegisterEmbyDeletionTx 使用同一事务；这里只冻结证据，不调用远端。
func CaptureEmbyDeletionTx(tx *gorm.DB, kind models.MediaServerType, serverID, itemID, itemType string) (models.EmbyDeletionInput, error) {
	return captureEmbyDeletionTx(tx, kind, serverID, itemID, itemType, nil)
}

func validateEmbyDeletionItemIdentity(itemID, itemType string) error {
	if _, err := models.ParseEmbySnapshotItemID(itemID); err != nil {
		return err
	}
	switch itemType {
	case "Movie", "Episode", "Video", "Season", "Series":
		return nil
	default:
		return ErrEmbyDeleteUnsupported
	}
}

func captureEmbyDeletionTx(tx *gorm.DB, kind models.MediaServerType, serverID, itemID, itemType string, excluded map[string]bool) (models.EmbyDeletionInput, error) {
	input := models.EmbyDeletionInput{MediaServerType: kind, ServerID: serverID, ItemID: itemID, ItemType: itemType, CleanupPolicy: models.CurrentEmbyCleanupPolicy()}
	if err := validateEmbyDeletionItemIdentity(itemID, itemType); err != nil {
		return input, err
	}
	state, err := models.LockEmbyIndexStateTx(tx, kind)
	if err != nil {
		return input, err
	}
	config, err := models.ReadMediaLibraryConfigTx(tx, kind)
	if err != nil {
		return input, err
	}
	return captureEmbyDeletionLockedTx(tx, state, config, kind, serverID, itemID, itemType, excluded)
}

func captureEmbyDeletionLockedTx(tx *gorm.DB, state *models.EmbyIndexState, config *models.MediaServerConfig, kind models.MediaServerType, serverID, itemID, itemType string, excluded map[string]bool) (models.EmbyDeletionInput, error) {
	input := models.EmbyDeletionInput{MediaServerType: kind, ServerID: serverID, ItemID: itemID, ItemType: itemType, CleanupPolicy: models.CurrentEmbyCleanupPolicy()}
	if err := validateEmbyDeletionItemIdentity(itemID, itemType); err != nil {
		return input, err
	}
	input.ServerConfigKey = models.EmbyServerConfigIdentity(config)
	input.Authorized = config.Enabled && config.SyncEnabled && config.DeleteNetdiskEnabled
	if serverID == "" || state == nil || serverID != state.ServerID || state.ServerConfigKey != input.ServerConfigKey {
		return input, ErrEmbyIdentityAmbiguous
	}
	// 当前索引可能已由完整扫描清理；保留的 state→evidence 仍是唯一可用的历史身份。
	evidence, err := models.LoadEmbyScopeEvidenceTx(tx, kind, serverID, input.ServerConfigKey, itemID, itemType, excluded)
	if err != nil {
		return input, err
	}
	owners := make([]models.EmbyDeletionOwner, 0, len(evidence))
	selected := map[string]bool{}
	for _, entry := range evidence {
		// 同次收件已确认移出的条目不能由旧状态重新选入，也不带入其旁车或目录证据。
		if excluded[entry.ItemID] {
			continue
		}
		owner := models.EmbyDeletionOwner{Evidence: entry}
		if err := json.Unmarshal([]byte(entry.ItemJSON), &owner.Item); err != nil {
			return input, fmt.Errorf("解析媒体历史条目失败，ItemId %s: %w", entry.ItemID, err)
		}
		if err := json.Unmarshal([]byte(entry.FilesJSON), &owner.Files); err != nil {
			return input, fmt.Errorf("解析媒体历史文件 %s: %w", entry.ItemID, err)
		}
		owner.Item.MediaServerType = kind
		owner.Item.SnapshotID = entry.ID
		match := owner.Item.ItemId == itemID && owner.Item.Type == itemType
		if itemType == "Season" {
			match = owner.Item.SeasonId == itemID && (owner.Item.Type == "Episode" || owner.Item.Type == "Video")
		}
		if itemType == "Series" {
			match = owner.Item.SeriesId == itemID && (owner.Item.Type == "Episode" || owner.Item.Type == "Video")
		}
		if match {
			selected[owner.Item.ItemId] = true
		}
		owners = append(owners, owner)
	}
	for _, owner := range owners {
		if owner.Item.Type == "Video" && owner.Item.PartOfItemID != "" &&
			(itemType == "Movie" && selected[itemID] && owner.Item.PartOfItemID == itemID || (itemType == "Season" || itemType == "Series") && selected[owner.Item.PartOfItemID]) {
			selected[owner.Item.ItemId] = true
		}
	}
	type ownerLinkKey struct {
		itemID     string
		snapshotID uint
	}
	linksByOwner := map[ownerLinkKey][]models.EmbyMediaSyncFile{}
	selectedIDs := make([]string, 0, len(selected))
	for _, owner := range owners {
		if selected[owner.Item.ItemId] {
			selectedIDs = append(selectedIDs, owner.Item.ItemId)
		}
	}
	if len(selectedIDs) > 0 {
		for batch := range slices.Chunk(selectedIDs, 500) {
			var allLinks []models.EmbyMediaSyncFile
			if err := tx.Where("media_server_type = ? AND item_id IN ?", kind, batch).Order("id").Find(&allLinks).Error; err != nil {
				return input, err
			}
			for _, link := range allLinks {
				link.PickCode = models.SanitizeEmbyEvidencePath(link.PickCode)
				key := ownerLinkKey{itemID: link.EmbyItemId, snapshotID: link.SnapshotID}
				linksByOwner[key] = append(linksByOwner[key], link)
			}
		}
	}
	for _, owner := range owners {
		if !selected[owner.Item.ItemId] {
			continue
		}
		owner.Links = linksByOwner[ownerLinkKey{itemID: owner.Item.ItemId, snapshotID: owner.Evidence.ID}]
		input.Owners = append(input.Owners, owner)
		metadata, err := DecodeEmbyMetadata(owner.Evidence.SidecarsJSON)
		if err != nil {
			return input, err
		}
		for _, scoped := range metadata.ScopedFiles {
			if scoped.ScopeType == itemType && scoped.ScopeItemID == itemID || itemType == "Series" && scoped.ScopeType == "Season" && owner.Item.SeriesId == itemID && owner.Item.SeasonId == scoped.ScopeItemID {
				if !slices.Contains(input.ScopedFiles, scoped) {
					input.ScopedFiles = append(input.ScopedFiles, scoped)
				}
			}
		}
		for _, sidecar := range metadata.ExclusiveFiles {
			if !slices.Contains(input.Sidecars, sidecar) {
				input.Sidecars = append(input.Sidecars, sidecar)
			}
		}
	}
	if len(input.Owners) == 0 {
		input.Issues = append(input.Issues, "no_confirmed_item_evidence")
	}
	// 事务内已持有 EmbyIndexState 排他锁，冻结同目录兄弟视频时复用本地读缓存以消除重复查根与账号。
	if err := captureEmbyDeletionDirectoryVideosTx(tx, config, &input); err != nil {
		return input, err
	}
	input.DirectoryScopes, err = CaptureEmbyDirectoryScopesTx(tx, input)
	if err != nil {
		return input, err
	}
	return input, nil
}

func captureEmbyDeletionDirectoryVideosTx(tx *gorm.DB, config *models.MediaServerConfig, input *models.EmbyDeletionInput) error {
	freezeTx := tx.Set(embyApplyCacheKey, newEmbyReadCache(config)).Session(&gorm.Session{})
	dirs := map[string]bool{}
	for _, owner := range input.Owners {
		for _, file := range owner.Files {
			key := models.EmbyDigest([]any{file.SourceType, file.AccountID, file.Path})
			if dirs[key] {
				continue
			}
			dirs[key] = true
			var siblings []models.SyncFile
			if err := tx.Where("source_type = ? AND account_id = ? AND remote_dir_path = ? AND is_video = ?", file.SourceType, file.AccountID, file.Path, true).Find(&siblings).Error; err != nil {
				return err
			}
			for _, sibling := range siblings {
				frozen, err := freezeEmbyFile(freezeTx, sibling, "", sibling.LocalFilePath)
				if err != nil {
					return err
				}
				input.DirectoryVideos = append(input.DirectoryVideos, frozen)
			}
		}
	}
	return nil
}

// EmbyDeletionFileKey 将同账号、同物理代际去重，不依赖重复同步目录的账本行号。
func EmbyDeletionFileKey(file models.EmbyFrozenFile) string {
	return models.EmbyDeletionFileKey(file)
}

// EmbyDeletionTargetKey 区分目录操作与原物理文件代际。
func EmbyDeletionTargetKey(target models.EmbyDeletionTarget) string {
	return models.EmbyDeletionTargetKey(target)
}

func embyOwnerRef(owner models.EmbyDeletionOwner) models.EmbyDeletionOwnerRef {
	return models.EmbyDeletionOwnerRef{ItemID: owner.Item.ItemId, SnapshotID: owner.Evidence.ID, Generation: owner.Evidence.Generation}
}

// BuildEmbyDeletionPlan 只补充已确认视频的专属旁车；调用方必须在执行前持久保存整个计划。
func BuildEmbyDeletionPlan(ctx context.Context, input models.EmbyDeletionInput, factory EmbyDeleteProviderFactory, verify ...EmbyDeletionVerifier) (models.EmbyDeletionPlan, error) {
	return BuildEmbyDeletionPlanWithSupplements(ctx, input, nil, factory, verify...)
}

// BuildEmbyDeletionPlanWithSupplements 将删除期补查与原收件输入分别保存，重试直接使用已保存计划。
func BuildEmbyDeletionPlanWithSupplements(ctx context.Context, input models.EmbyDeletionInput, supplements []models.EmbyDeletionSupplement, factory EmbyDeleteProviderFactory, verify ...EmbyDeletionVerifier) (models.EmbyDeletionPlan, error) {
	return buildEmbyDeletionPlan(ctx, input, supplements, nil, factory, verify...)
}

func buildEmbyDeletionPlan(ctx context.Context, input models.EmbyDeletionInput, supplements []models.EmbyDeletionSupplement, extraIssues []string, factory EmbyDeleteProviderFactory, verify ...EmbyDeletionVerifier) (models.EmbyDeletionPlan, error) {
	plan := models.EmbyDeletionPlan{Input: input, Supplements: slices.Clone(supplements), Issues: slices.Clone(input.Issues)}
	if !input.CleanupPolicy.AllowsJointBatch() {
		return plan, ErrEmbyDeleteUnsupported
	}
	if err := ValidateEmbyDeletionInputMetadata(input); err != nil {
		return plan, err
	}
	if factory == nil {
		factory = NewEmbyDeleteProvider
	}
	byKey := map[string]int{}
	for _, owner := range input.Owners {
		for _, file := range owner.Files {
			key := EmbyDeletionFileKey(file)
			if index, ok := byKey[key]; ok {
				if !slices.Contains(plan.Targets[index].Owners, embyOwnerRef(owner)) {
					plan.Targets[index].Owners = append(plan.Targets[index].Owners, embyOwnerRef(owner))
				}
				continue
			}
			byKey[key] = len(plan.Targets)
			plan.Targets = append(plan.Targets, models.EmbyDeletionTarget{Key: key, Kind: "video", File: file, Owners: []models.EmbyDeletionOwnerRef{embyOwnerRef(owner)}, Reason: file.Reason})
		}
	}
	if err := addEmbyDeletionSupplements(ctx, &plan); err != nil {
		return plan, err
	}
	if len(extraIssues) > 0 {
		plan.Issues = append(plan.Issues, extraIssues...)
	}
	for _, owner := range input.Owners {
		if !slices.ContainsFunc(plan.Targets, func(target models.EmbyDeletionTarget) bool {
			return slices.Contains(target.Owners, embyOwnerRef(owner))
		}) {
			plan.Issues = append(plan.Issues, "no_confirmed_files:"+owner.Item.ItemId)
		}
	}
	AddEmbyScopedMetadataTargets(&plan)
	if input.CleanupPolicy.AllowsDirectoryContent() {
		if err := AddEmbyDirectoryTargets(ctx, &plan, factory, verify...); err != nil {
			return plan, err
		}
	}
	if err := addEmbyDeletionSidecarTargets(ctx, input, &plan, byKey, factory); err != nil {
		return plan, err
	}
	return plan, nil
}

func addEmbyDeletionSidecarTargets(ctx context.Context, input models.EmbyDeletionInput, plan *models.EmbyDeletionPlan, byKey map[string]int, factory EmbyDeleteProviderFactory) error {
	// 已获目录授权的成员无需再逐层列出旁车。文件模式仍核对完整同级清单。
	type directory struct {
		file    models.EmbyFrozenFile
		targets []int
	}
	dirs := map[string]*directory{}
	for i, target := range plan.Targets {
		if target.Kind != "video" || target.CoveredBy != "" || target.Reason != "" {
			continue
		}
		key := models.EmbyDigest([]any{target.File.SourceType, target.File.AccountID, target.File.Path})
		if dirs[key] == nil {
			dirs[key] = &directory{file: target.File}
		}
		dirs[key].targets = append(dirs[key].targets, i)
	}
	keys := make([]string, 0, len(dirs))
	for key := range dirs {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		dir := dirs[key]
		if err := ctx.Err(); err != nil {
			return err
		}
		provider, err := factory(dir.file)
		if err != nil {
			plan.Issues = append(plan.Issues, "sidecar_inventory_unavailable:"+key)
			continue
		}
		listing, err := provider.List(ctx, dir.file)
		if err != nil || !embyValidListing(dir.file.Path, listing) {
			plan.Issues = append(plan.Issues, "sidecar_inventory_unavailable:"+key)
			continue
		}
		videos := embyDirectoryVideos(listing)
		for _, file := range input.DirectoryVideos {
			if file.SourceType == dir.file.SourceType && file.AccountID == dir.file.AccountID && models.EmbyRemoteDirectoriesMatch(file.SourceType, file.Path, dir.file.Path) {
				videos = embyMergeVideos(videos, []models.EmbyRemoteFile{embyRemoteFromFrozen(file)})
			}
		}
		// 原视频可能已被插件移除；冻结的视频仍必须参与旁车归属判断。
		for _, index := range dir.targets {
			videos = embyMergeVideos(videos, []models.EmbyRemoteFile{embyRemoteFromFrozen(plan.Targets[index].File)})
		}
		for _, remote := range listing {
			if remote.IsDir || !embyKnownSidecar(remote.FileName) {
				continue
			}
			refs, exclusive := embySidecarOwners(remote.FileName, videos, embyDirectoryTargets(*plan, dir.file))
			if !exclusive {
				continue
			}
			// 优先复用已冻结的历史旁车身份；若历史记录已明确标 Reason 禁止删除则尊重阻断，禁止跌落选项 B。
			// 若目录内存在未入账或已更新的专属旁车，在具备可核验物理身份的前提下按同目录归属一并清理。
			matched := false
			blocked := false
			for _, frozen := range input.Sidecars {
				if frozen.SourceType != dir.file.SourceType || frozen.AccountID != dir.file.AccountID || !models.EmbyRemoteDirectoriesMatch(frozen.SourceType, frozen.Path, dir.file.Path) || frozen.FileName != remote.FileName {
					continue
				}
				if frozen.Reason != "" {
					blocked = true
					break
				}
				if !embyRemoteMatches(frozen, remote) {
					continue
				}
				fileKey := EmbyDeletionFileKey(frozen)
				if _, exists := byKey[fileKey]; exists {
					matched = true
					break
				}
				matched = true
				byKey[fileKey] = len(plan.Targets)
				plan.Targets = append(plan.Targets, models.EmbyDeletionTarget{Key: fileKey, Kind: "sidecar", File: frozen, Owners: refs, DirectoryVideos: videos})
				break
			}
			if matched || blocked {
				continue
			}
			if unindexed, ok := embyUnindexedSidecarFrozenFile(dir.file, remote); ok {
				fileKey := EmbyDeletionFileKey(unindexed)
				if _, exists := byKey[fileKey]; !exists {
					byKey[fileKey] = len(plan.Targets)
					plan.Targets = append(plan.Targets, models.EmbyDeletionTarget{Key: fileKey, Kind: "sidecar", File: unindexed, Owners: refs, DirectoryVideos: videos})
				}
				continue
			}
			if helpers.AppLogger != nil {
				helpers.AppLogger.Debugf("%s 跳过无法核验物理身份的旁车文件 %q（保留不删）", input.MediaServerType.DisplayName(), remote.FileName)
			}
		}
	}
	return nil
}

// ConfirmEmbyDeletionPlanInventory 在首次清单失败时，仅按已冻结的原对象 ID 确认缺失。
// 全部已知候选确认完成后才返回可保存的计划；调用方必须将计划与缺失结果原子保存。
func ConfirmEmbyDeletionPlanInventory(ctx context.Context, plan models.EmbyDeletionPlan, factory EmbyDeleteProviderFactory, verify EmbyDeletionVerifier) (models.EmbyDeletionPlan, []models.EmbyDeletionResult, error) {
	resolved := plan
	resolved.Targets, resolved.Issues = slices.Clone(plan.Targets), slices.Clone(plan.Issues)
	var results []models.EmbyDeletionResult
	for _, issue := range plan.Issues {
		if !strings.HasPrefix(issue, "sidecar_inventory_unavailable:") {
			continue
		}
		if !plan.Input.CleanupPolicy.AllowsJointBatch() || factory == nil || verify == nil {
			return plan, nil, ErrEmbyDeleteUnverified
		}
		inDirectory := func(file models.EmbyFrozenFile) bool {
			return issue == "sidecar_inventory_unavailable:"+models.EmbyDigest([]any{file.SourceType, file.AccountID, file.Path})
		}
		// 历史旁车是候选超集。这里只补齐缺失确认对象，不从它们推导删除权限。
		for _, file := range plan.Input.Sidecars {
			if !inDirectory(file) || slices.ContainsFunc(resolved.Targets, func(target models.EmbyDeletionTarget) bool { return target.Key == EmbyDeletionFileKey(file) }) {
				continue
			}
			target := models.EmbyDeletionTarget{Key: EmbyDeletionFileKey(file), Kind: "sidecar", File: file, Reason: file.Reason}
			for _, owner := range plan.Input.Owners {
				metadata, err := DecodeEmbyMetadata(owner.Evidence.SidecarsJSON)
				if err != nil {
					return plan, nil, err
				}
				if slices.Contains(metadata.ExclusiveFiles, file) {
					target.Owners = append(target.Owners, embyOwnerRef(owner))
				}
			}
			resolved.Targets = append(resolved.Targets, target)
		}
		var targets []models.EmbyDeletionTarget
		for _, target := range resolved.Targets {
			if target.Kind != "directory" && inDirectory(target.File) {
				targets = append(targets, target)
			}
		}
		if len(targets) == 0 {
			return plan, nil, ErrEmbyDeleteUnverified
		}
		for _, target := range targets {
			// OpenList 无法脱离原父目录清单定位原对象，路径缺失不是稳定 ID 缺失。
			if target.File.SourceType != models.SourceType115 && target.File.SourceType != models.SourceTypeBaiduPan || embyFrozenPhysicalID(target.File) == "" || target.Reason != "" || target.File.Reason != "" {
				return plan, nil, ErrEmbyDeleteUnverified
			}
			if err := validateEmbyDeletionTarget(ctx, resolved, target); err != nil {
				return plan, nil, err
			}
		}
		if err := validateEmbyDeletionBarrier(ctx, plan.Input, targets); err != nil {
			return plan, nil, err
		}
		if err := verify(ctx, plan.Input, embyDeletionBatchTarget(targets)); err != nil {
			return plan, nil, err
		}
		for _, target := range targets {
			if err := ctx.Err(); err != nil {
				return plan, nil, err
			}
			provider, err := factory(target.File)
			if err != nil {
				return plan, nil, err
			}
			remote, err := provider.Stat(ctx, target.File)
			if !errors.Is(err, ErrEmbyRemoteFileAbsent) {
				if err != nil {
					return plan, nil, err
				}
				if !embyRemoteMatches(target.File, remote) {
					return plan, nil, fmt.Errorf("%w: 原目录不可列举且已知文件身份或位置变化", ErrEmbyDeleteUnverified)
				}
				return plan, nil, fmt.Errorf("%w: NFO/字幕/图片等配套文件的清单暂时无法确认，且原文件仍存在", ErrEmbyDeleteUnverified)
			}
			results = append(results, models.EmbyDeletionResult{Key: target.Key, Outcome: models.EmbyDeletionAlreadyAbsent})
		}
		for _, target := range targets {
			if err := validateEmbyDeletionTarget(ctx, resolved, target); err != nil {
				return plan, nil, err
			}
		}
		if err := validateEmbyDeletionBarrier(ctx, plan.Input, targets); err != nil {
			return plan, nil, err
		}
		resolved.Issues = slices.DeleteFunc(resolved.Issues, func(remaining string) bool { return remaining == issue })
	}
	return resolved, results, nil
}

func embyValidListing(directory string, listing []models.EmbyRemoteFile) bool {
	seen := map[string]bool{}
	for _, file := range listing {
		if file.Path != directory || !embySafeName(file.FileName) || seen[file.FileName] {
			return false
		}
		seen[file.FileName] = true
	}
	return true
}

func embySafeName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\\x00")
}

func embyRemoteFromFrozen(file models.EmbyFrozenFile) models.EmbyRemoteFile {
	pickCode := file.PickCode
	if file.SourceType == models.SourceTypeBaiduPan {
		pickCode = ""
	}
	return models.EmbyRemoteFile{FileID: embyFrozenPhysicalID(file), ParentID: file.ParentID, FileName: file.FileName, Path: file.Path, PickCode: pickCode, SHA1: file.SHA1, OpenlistObjectID: file.OpenlistObjectID, OpenlistSHA1: file.OpenlistSHA1, OpenlistMD5: file.OpenlistMD5, FileSize: file.FileSize, MTime: file.MTime}
}

func embyDirectoryVideos(files []models.EmbyRemoteFile) []models.EmbyRemoteFile {
	var videos []models.EmbyRemoteFile
	for _, file := range files {
		// 未知后缀也作为潜在使用者参与判断，避免漏识别的视频借用相同 stem。
		if !file.IsDir && (embyVideoName(file.FileName) || !embyKnownSidecar(file.FileName)) {
			videos = append(videos, file)
		}
	}
	return videos
}

func embyDirectoryTargets(plan models.EmbyDeletionPlan, file models.EmbyFrozenFile) []models.EmbyDeletionTarget {
	var targets []models.EmbyDeletionTarget
	for _, target := range plan.Targets {
		if target.File.SourceType == file.SourceType && target.File.AccountID == file.AccountID && models.EmbyRemoteDirectoriesMatch(file.SourceType, target.File.Path, file.Path) {
			targets = append(targets, target)
		}
	}
	return targets
}

func embyVideoName(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".mkv", ".mp4", ".avi", ".mov", ".wmv", ".m4v", ".ts", ".m2ts", ".mts", ".mpg", ".mpeg", ".vob", ".iso", ".strm", ".rmvb", ".flv", ".webm", ".3gp", ".asf":
		return true
	}
	return false
}

func embyKnownSidecar(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".nfo", ".srt", ".ass", ".ssa", ".sub", ".idx", ".vtt", ".sup", ".jpg", ".jpeg", ".png", ".webp", ".tbn":
		return true
	}
	return false
}

func embySidecarMatches(name, videoName string) bool {
	if embySharedSidecarName(name) {
		return false
	}
	stem := strings.TrimSuffix(videoName, path.Ext(videoName))
	ext := strings.ToLower(path.Ext(name))
	base := strings.TrimSuffix(name, path.Ext(name))
	if base == stem {
		return embyKnownSidecar(name)
	}
	switch ext {
	case ".jpg", ".jpeg", ".png", ".webp", ".tbn":
		for _, suffix := range []string{"-poster", "-fanart", "-thumb", "-banner", "-landscape", "-clearlogo", "-clearart", "-disc"} {
			if base == stem+suffix {
				return true
			}
		}
	case ".srt", ".ass", ".ssa", ".sub", ".idx", ".vtt", ".sup":
		// 点边界前缀即宽松候选，不再限定标签；归属由 embySidecarOwnerVideos 按最长视频 stem 收敛。
		return len(base) > len(stem)+1 && strings.HasPrefix(base, stem+".")
	}
	return false
}

func embySharedSidecarName(name string) bool {
	base := strings.ToLower(strings.TrimSuffix(name, path.Ext(name)))
	if strings.EqualFold(name, "tvshow.nfo") || strings.EqualFold(name, "season.nfo") {
		return true
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".tbn":
		switch base {
		case "poster", "folder", "fanart", "banner", "landscape", "thumb", "clearlogo", "clearart", "logo", "backdrop", "disc":
			return true
		}
		if strings.HasPrefix(base, "season") {
			return true
		}
	}
	return false
}

func embyMergeVideos(left, right []models.EmbyRemoteFile) []models.EmbyRemoteFile {
	result := slices.Clone(left)
	for _, file := range right {
		if !slices.ContainsFunc(result, func(existing models.EmbyRemoteFile) bool { return existing == file }) {
			result = append(result, file)
		}
	}
	return result
}

// embySidecarOwnerVideos 在宽松候选中取最长视频 stem 作为归属；并列最长全部保留，避免同 stem 不同容器漏判使用者。
func embySidecarOwnerVideos(name string, videos []models.EmbyRemoteFile) []models.EmbyRemoteFile {
	var owners []models.EmbyRemoteFile
	longest := -1
	for _, video := range videos {
		if !embySidecarMatches(name, video.FileName) {
			continue
		}
		stemLength := len(strings.TrimSuffix(video.FileName, path.Ext(video.FileName)))
		switch {
		case stemLength > longest:
			owners, longest = []models.EmbyRemoteFile{video}, stemLength
		case stemLength == longest:
			owners = append(owners, video)
		}
	}
	return owners
}

func embySidecarOwners(name string, videos []models.EmbyRemoteFile, targets []models.EmbyDeletionTarget) ([]models.EmbyDeletionOwnerRef, bool) {
	var refs []models.EmbyDeletionOwnerRef
	for _, video := range embySidecarOwnerVideos(name, videos) {
		found := false
		for _, target := range targets {
			if target.Kind == "video" && target.Reason == "" && embyRemoteMatches(target.File, video) {
				found = true
				for _, ref := range target.Owners {
					if !slices.Contains(refs, ref) {
						refs = append(refs, ref)
					}
				}
			}
		}
		if !found {
			return nil, false
		}
	}
	return refs, len(refs) > 0
}

func embyRemoteMatches(file models.EmbyFrozenFile, remote models.EmbyRemoteFile) bool {
	if remote.IsDir || !models.EmbyRemoteDirectoriesMatch(file.SourceType, remote.Path, file.Path) || remote.FileName != file.FileName || remote.FileID == "" || remote.FileID != embyFrozenPhysicalID(file) || remote.FileSize != file.FileSize {
		return false
	}
	if file.ParentID != "" && remote.ParentID != file.ParentID {
		return false
	}
	if file.SourceType != models.SourceTypeBaiduPan && file.SourceType != models.SourceTypeOpenList && file.PickCode != "" && remote.PickCode != file.PickCode {
		return false
	}
	if file.OpenlistObjectID != "" && file.OpenlistObjectID != remote.OpenlistObjectID {
		return false
	}
	known := false
	for _, pair := range [][2]string{{file.SHA1, remote.SHA1}, {file.OpenlistSHA1, remote.OpenlistSHA1}, {file.OpenlistMD5, remote.OpenlistMD5}} {
		if pair[0] != "" {
			if !strings.EqualFold(pair[0], pair[1]) {
				return false
			}
			known = true
		}
	}
	if file.MTime != 0 {
		if remote.MTime == 0 || !helpers.SameSecondUnixMilli(file.MTime, remote.MTime) {
			return false
		}
		known = true
	}
	return known
}

type embyDeletionValidateCacheKey struct{}

// embyDeletionValidateCache 仅在单次同步校验循环内复用配置、owner 证据、根路径、账本与物理文件使用者，
// 绝不跨越任何网络请求或发送守卫边界。
type embyDeletionValidateCache struct {
	configChecked    bool
	config           *models.MediaServerConfig
	configErr        error
	owners           map[models.EmbyDeletionOwnerRef]error
	rootsBySource    map[embyDirectoryAccount][]models.SyncPath
	applyCache       *embyApplyCache
	syncFilesLoaded  bool
	syncFilesByID    map[uint]models.SyncFile
	usersLoaded      bool
	usersByTargetKey map[string][]models.EmbyMediaItem
}

func withEmbyDeletionValidateCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, embyDeletionValidateCacheKey{}, &embyDeletionValidateCache{
		owners:        map[models.EmbyDeletionOwnerRef]error{},
		rootsBySource: map[embyDirectoryAccount][]models.SyncPath{},
	})
}

type embyPhysicalUserRow struct {
	models.EmbyMediaItem `gorm:"embedded"`
	SyncFileFileID       string `gorm:"column:sync_file_file_id"`
	SyncRemoteObjectID   string `gorm:"column:sync_remote_object_id"`
	SyncRemoteDirPath    string `gorm:"column:sync_remote_dir_path"`
	SyncFileName         string `gorm:"column:sync_file_name"`
}

// preloadEmbyDeletionValidateCache 将同批次 N 次单目标 SyncFile 查询与 N 次物理使用者 3 表 JOIN 合并为至多 2 次批量 SQL，
// 降低 BeforeSend 守卫在 115 队列执行协程中的数据库往返耗时。
func preloadEmbyDeletionValidateCache(ctx context.Context, plan models.EmbyDeletionPlan, targets []models.EmbyDeletionTarget) error {
	vcache, _ := ctx.Value(embyDeletionValidateCacheKey{}).(*embyDeletionValidateCache)
	if vcache == nil || len(targets) <= 1 || db.Db == nil {
		return nil
	}
	conn := db.Db.WithContext(ctx)
	syncIDs := make([]uint, 0, len(targets))
	seenSyncID := map[uint]bool{}
	for _, t := range targets {
		if !t.File.ExternalSource && t.File.SyncFileID != 0 && !seenSyncID[t.File.SyncFileID] {
			seenSyncID[t.File.SyncFileID] = true
			syncIDs = append(syncIDs, t.File.SyncFileID)
		}
	}
	if len(syncIDs) > 0 {
		vcache.syncFilesByID = make(map[uint]models.SyncFile, len(syncIDs))
		for chunk := range slices.Chunk(syncIDs, 500) {
			var rows []models.SyncFile
			if err := conn.Where("id IN ?", chunk).Find(&rows).Error; err != nil {
				return err
			}
			for _, row := range rows {
				vcache.syncFilesByID[row.ID] = row
			}
		}
		vcache.syncFilesLoaded = true
	}

	first := targets[0].File
	sameAccount := true
	for _, t := range targets[1:] {
		if t.File.SourceType != first.SourceType || t.File.AccountID != first.AccountID {
			sameAccount = false
			break
		}
	}
	if !sameAccount {
		return nil
	}
	vcache.usersByTargetKey = make(map[string][]models.EmbyMediaItem, len(targets))
	for chunk := range slices.Chunk(targets, 200) {
		fileIDs := make([]string, 0, len(chunk))
		seenFileID := map[string]bool{}
		remoteObjIDs := make([]string, 0, len(chunk))
		seenObjID := map[string]bool{}
		dirPaths := make([]string, 0, 4)
		seenDir := map[string]bool{}
		fileNames := make([]string, 0, len(chunk))
		seenName := map[string]bool{}
		addDir := func(d string) {
			if !seenDir[d] {
				seenDir[d] = true
				dirPaths = append(dirPaths, d)
			}
		}
		for _, t := range chunk {
			if t.File.FileID != "" && !seenFileID[t.File.FileID] {
				seenFileID[t.File.FileID] = true
				fileIDs = append(fileIDs, t.File.FileID)
			}
			if phys := embyFrozenPhysicalID(t.File); phys != "" && !seenObjID[phys] {
				seenObjID[phys] = true
				remoteObjIDs = append(remoteObjIDs, phys)
			}
			if t.File.Path != "" {
				addDir(t.File.Path)
				addDir(strings.TrimPrefix(t.File.Path, "/"))
			}
			if t.File.FileName != "" && !seenName[t.File.FileName] {
				seenName[t.File.FileName] = true
				fileNames = append(fileNames, t.File.FileName)
			}
		}
		var conds []string
		var args []any
		if len(fileIDs) > 0 {
			conds = append(conds, "f.file_id IN ?")
			args = append(args, fileIDs)
		}
		if len(remoteObjIDs) > 0 {
			conds = append(conds, "(f.remote_object_id <> '' AND f.remote_object_id IN ?)")
			args = append(args, remoteObjIDs)
		}
		if len(dirPaths) > 0 && len(fileNames) > 0 {
			conds = append(conds, "(f.remote_dir_path IN ? AND f.file_name IN ?)")
			args = append(args, dirPaths, fileNames)
		}
		if len(conds) == 0 {
			continue
		}
		var rows []embyPhysicalUserRow
		query := conn.Table("media_server_items AS i").
			Select("i.*, f.file_id AS sync_file_file_id, f.remote_object_id AS sync_remote_object_id, f.remote_dir_path AS sync_remote_dir_path, f.file_name AS sync_file_name").
			Joins("JOIN media_server_item_sync_files AS r ON r.item_id = i.item_id AND r.media_server_type = i.media_server_type").
			Where("i.media_server_type = ?", plan.Input.MediaServerType).
			Joins("JOIN sync_files AS f ON f.id = r.sync_file_id").
			Where("f.source_type = ? AND f.account_id = ?", first.SourceType, first.AccountID).
			Where("("+strings.Join(conds, " OR ")+")", args...)
		if err := query.Scan(&rows).Error; err != nil {
			return err
		}
		for _, t := range chunk {
			phys := embyFrozenPhysicalID(t.File)
			trimmedDir := strings.TrimPrefix(t.File.Path, "/")
			var matched []models.EmbyMediaItem
			for _, row := range rows {
				if (t.File.FileID != "" && row.SyncFileFileID == t.File.FileID) ||
					(phys != "" && row.SyncRemoteObjectID == phys) ||
					(t.File.FileName != "" && row.SyncFileName == t.File.FileName && (row.SyncRemoteDirPath == t.File.Path || strings.TrimPrefix(row.SyncRemoteDirPath, "/") == trimmedDir)) {
					matched = append(matched, row.EmbyMediaItem)
				}
			}
			vcache.usersByTargetKey[t.Key] = matched
		}
	}
	vcache.usersLoaded = true
	return nil
}

func validateEmbyDeletionTarget(ctx context.Context, plan models.EmbyDeletionPlan, target models.EmbyDeletionTarget) error {
	conn := db.Db.WithContext(ctx)
	vcache, _ := ctx.Value(embyDeletionValidateCacheKey{}).(*embyDeletionValidateCache)
	var config *models.MediaServerConfig
	var err error
	if vcache != nil && vcache.configChecked {
		config, err = vcache.config, vcache.configErr
	} else {
		config, err = validateEmbyDeletionContext(conn, plan.Input)
		if vcache != nil {
			vcache.configChecked, vcache.config, vcache.configErr = true, config, err
			if err == nil {
				vcache.applyCache = newEmbyReadCache(config)
			}
		}
	}
	if err != nil {
		return err
	}
	if target.Key != EmbyDeletionFileKey(target.File) || len(target.Owners) == 0 {
		return ErrEmbyIdentityAmbiguous
	}
	if err := validateEmbyTargetSourceBindings(conn, config, plan, target); err != nil {
		return err
	}
	if err := validateEmbyDeletionTargetOwners(ctx, conn, vcache, plan, target); err != nil {
		return err
	}
	file := target.File
	switch file.SourceType {
	case models.SourceType115, models.SourceTypeBaiduPan:
	case models.SourceTypeOpenList:
		if file.OpenlistObjectID == "" && file.OpenlistSHA1 == "" && file.OpenlistMD5 == "" {
			return fmt.Errorf("%w: OpenList 缺少对象或哈希身份", ErrEmbyDeleteUnverified)
		}
	default:
		return ErrEmbyDeleteUnsupported
	}
	if !file.ExternalSource {
		if err := validateEmbyManagedDeletionSyncFile(conn, vcache, config, target); err != nil {
			return err
		}
	}
	directory, validDirectory := models.EmbyRemoteDirectory(file.Path)
	if !embySafeName(file.FileName) || !validDirectory || !file.ExternalSource && (!filepath.IsAbs(file.LocalFilePath) || !models.EmbyRemotePathWithin(file.SourceType, file.RemoteRoot, path.Join(directory, file.FileName)) || !models.EmbyPathWithin(file.LocalRoot, file.LocalFilePath)) {
		return ErrEmbyIdentityAmbiguous
	}
	var roots []models.SyncPath
	rootKey := embyDirectoryAccount{Source: file.SourceType, ID: file.AccountID}
	if vcache != nil {
		if cachedRoots, ok := vcache.rootsBySource[rootKey]; ok {
			roots = cachedRoots
		} else {
			if err := conn.Where("source_type = ? AND account_id = ?", file.SourceType, file.AccountID).Find(&roots).Error; err != nil {
				return err
			}
			vcache.rootsBySource[rootKey] = roots
		}
	} else if err := conn.Where("source_type = ? AND account_id = ?", file.SourceType, file.AccountID).Find(&roots).Error; err != nil {
		return err
	}
	full := path.Join(directory, file.FileName)
	for _, root := range roots {
		remoteRoot := root.RemotePath
		if remoteRoot == "" {
			remoteRoot = "/"
		}
		if _, valid := models.EmbyRemoteDirectory(remoteRoot); !valid {
			return ErrEmbyIdentityAmbiguous
		}
		if models.EmbyRemotePathWithin(file.SourceType, full, remoteRoot) || models.EmbyPathWithin(file.LocalFilePath, root.GetFullLocalPath()) || file.FileID == root.BaseCid {
			return fmt.Errorf("%w: 目标是同步目录的根目录或其上级目录，禁止删除", ErrEmbyDeleteUnverified)
		}
	}
	// 从物理文件查所有当前使用者，覆盖重叠同步目录、其他版本/季和共享目标（优先复用同批预加载结果）。
	var users []models.EmbyMediaItem
	if vcache != nil && vcache.usersLoaded {
		if preloaded, ok := vcache.usersByTargetKey[target.Key]; ok {
			users = preloaded
		}
	}
	if vcache == nil || !vcache.usersLoaded {
		phys := embyFrozenPhysicalID(file)
		trimmedDir := strings.TrimPrefix(file.Path, "/")
		if err := conn.Table("media_server_items AS i").Select("DISTINCT i.*").
			Joins("JOIN media_server_item_sync_files AS r ON r.item_id = i.item_id AND r.media_server_type = i.media_server_type").
			Where("i.media_server_type = ?", plan.Input.MediaServerType).
			Joins("JOIN sync_files AS f ON f.id = r.sync_file_id").
			Where("f.source_type = ? AND f.account_id = ? AND (f.file_id = ? OR (f.remote_object_id <> '' AND f.remote_object_id = ?) OR ((f.remote_dir_path = ? OR f.remote_dir_path = ?) AND f.file_name = ?))",
				file.SourceType, file.AccountID, file.FileID, phys, file.Path, trimmedDir, file.FileName).
			Find(&users).Error; err != nil {
			return err
		}
	}
	for _, user := range users {
		if user.ServerId != plan.Input.ServerID || !slices.Contains(target.Owners, models.EmbyDeletionOwnerRef{ItemID: user.ItemId, SnapshotID: user.SnapshotID, Generation: user.Generation}) {
			return fmt.Errorf("%w: 文件仍被其他媒体条目使用", ErrEmbyDeleteUnverified)
		}
	}
	return nil
}

func validateEmbyDeletionTargetOwners(ctx context.Context, conn *gorm.DB, vcache *embyDeletionValidateCache, plan models.EmbyDeletionPlan, target models.EmbyDeletionTarget) error {
	physicalEvidenceFound := false
	sidecarEvidenceFound := false
	for _, ref := range target.Owners {
		found := false
		for _, owner := range plan.Input.Owners {
			if embyOwnerRef(owner) != ref {
				continue
			}
			found = true
			if vcache != nil {
				if cachedErr, ok := vcache.owners[ref]; ok {
					if cachedErr != nil {
						return cachedErr
					}
				} else {
					ownerErr := validateEmbyDeletionOwnerEvidence(conn, plan.Input, owner, false)
					vcache.owners[ref] = ownerErr
					if ownerErr != nil {
						return ownerErr
					}
				}
			} else if err := validateEmbyDeletionOwnerEvidence(conn, plan.Input, owner, false); err != nil {
				return err
			}
			metadata, err := DecodeEmbyMetadata(owner.Evidence.SidecarsJSON)
			if err != nil {
				return err
			}
			bound := slices.ContainsFunc(target.SourceBindings, func(binding models.EmbyDeletionSupplement) bool { return binding.Owner == ref })
			if target.Kind == "video" && !bound && !slices.ContainsFunc(owner.Files, func(file models.EmbyFrozenFile) bool { return EmbyDeletionFileKey(file) == target.Key }) {
				return ErrEmbyIdentityAmbiguous
			}
			if target.Kind == "sidecar" && slices.Contains(metadata.ExclusiveFiles, target.File) {
				sidecarEvidenceFound = true
			}
			if slices.Contains(owner.Files, target.File) || bound && target.File.ExternalSource {
				physicalEvidenceFound = true
			}
		}
		if !found {
			return ErrEmbyIdentityAmbiguous
		}
	}
	switch target.Kind {
	case "sidecar":
		if target.File.ExternalSource {
			if target.File.SyncFileID != 0 || target.File.SyncPathID != 0 || !embyKnownSidecar(target.File.FileName) || embySharedSidecarName(target.File.FileName) {
				return ErrEmbyIdentityAmbiguous
			}
			sameParent := slices.ContainsFunc(plan.Targets, func(member models.EmbyDeletionTarget) bool {
				return member.Kind == "video" && member.Reason == "" && embySameBatchParent(member.File, target.File) &&
					embySidecarMatches(target.File.FileName, member.File.FileName) &&
					slices.ContainsFunc(member.Owners, func(ref models.EmbyDeletionOwnerRef) bool { return slices.Contains(target.Owners, ref) })
			})
			if !sameParent {
				return ErrEmbyIdentityAmbiguous
			}
		} else if !sidecarEvidenceFound || !slices.Contains(plan.Input.Sidecars, target.File) {
			return ErrEmbyIdentityAmbiguous
		}
	case "scoped_metadata":
		return validateEmbyScopedDeletionTarget(ctx, plan, target)
	case "video":
		if !physicalEvidenceFound {
			return ErrEmbyDeleteUnsupported
		}
	default:
		return ErrEmbyDeleteUnsupported
	}
	return nil
}

// embyUnindexedSidecarFrozenFile 从新鲜目录清单构造未入库专属旁车的冻结删除目标；
// 仅接受已具备目标网盘可靠物理身份（ID/哈希/时间戳）的文件，禁止凭纯路径盲删。
func embyUnindexedSidecarFrozenFile(dirFile models.EmbyFrozenFile, remote models.EmbyRemoteFile) (models.EmbyFrozenFile, bool) {
	if remote.IsDir || !embySafeName(remote.FileName) || !embyKnownSidecar(remote.FileName) || embySharedSidecarName(remote.FileName) {
		return models.EmbyFrozenFile{}, false
	}
	if remote.FileID == "" || remote.FileSize < 0 {
		return models.EmbyFrozenFile{}, false
	}
	if dirFile.SourceType == models.SourceType115 && dirFile.ParentID != "" && remote.ParentID != dirFile.ParentID {
		return models.EmbyFrozenFile{}, false
	}
	if dirFile.SourceType == models.SourceTypeOpenList && remote.OpenlistObjectID == "" && remote.OpenlistSHA1 == "" && remote.OpenlistMD5 == "" {
		return models.EmbyFrozenFile{}, false
	}
	file := models.EmbyFrozenFile{
		ExternalSource:   true,
		SourceType:       dirFile.SourceType,
		AccountID:        dirFile.AccountID,
		AccountIdentity:  dirFile.AccountIdentity,
		LocalRoot:        dirFile.LocalRoot,
		RemoteRoot:       dirFile.RemoteRoot,
		RootFileID:       dirFile.RootFileID,
		FileID:           remote.FileID,
		ParentID:         remote.ParentID,
		FileName:         remote.FileName,
		Path:             remote.Path,
		PickCode:         remote.PickCode,
		SHA1:             remote.SHA1,
		OpenlistObjectID: remote.OpenlistObjectID,
		OpenlistSHA1:     remote.OpenlistSHA1,
		OpenlistMD5:      remote.OpenlistMD5,
		FileSize:         remote.FileSize,
		MTime:            remote.MTime,
	}
	if file.SourceType == models.SourceTypeBaiduPan {
		file.PickCode = remote.FileID
		if file.ParentID == "" {
			file.ParentID = dirFile.ParentID
		}
	}
	if !embyRemoteMatches(file, remote) {
		return models.EmbyFrozenFile{}, false
	}
	return file, true
}

func validateEmbyManagedDeletionSyncFile(conn *gorm.DB, vcache *embyDeletionValidateCache, config *models.MediaServerConfig, target models.EmbyDeletionTarget) error {
	file := target.File
	if file.SyncFileID == 0 || file.SyncPathID == 0 {
		return ErrEmbyIdentityAmbiguous
	}
	var current models.SyncFile
	if vcache != nil && vcache.syncFilesLoaded {
		var ok bool
		current, ok = vcache.syncFilesByID[file.SyncFileID]
		if !ok {
			return gorm.ErrRecordNotFound
		}
	} else if err := conn.First(&current, file.SyncFileID).Error; err != nil {
		return err
	}
	if current.FileType == cloudtypes.TypeDir || target.Kind == "video" && !current.IsVideo || (target.Kind == "sidecar" || target.Kind == "scoped_metadata") && (!current.IsMeta || current.IsVideo) {
		return ErrEmbyIdentityAmbiguous
	}
	itemPath := file.LocalFilePath
	var referenceConfig *models.MediaServerConfig
	if file.Reference.EmbyPath != "" {
		if err := validateEmbySTRMReferenceTx(conn, config, file.Reference); err != nil {
			return err
		}
		itemPath = file.Reference.EmbyPath
		referenceConfig = config
	} else if target.Kind == "video" {
		currentReference := ResolveEmbySTRMReference(config, itemPath)
		if currentReference.LocalRoot != "" || currentReference.Reason != "" {
			return ErrEmbySnapshotStale
		}
	}
	freezeConn := conn
	if vcache != nil && vcache.applyCache != nil {
		freezeConn = conn.Set(embyApplyCacheKey, vcache.applyCache).Session(&gorm.Session{})
	}
	frozen, err := freezeEmbyFile(freezeConn, current, file.SourceID, itemPath, referenceConfig)
	if err != nil {
		return err
	}
	if !embyFrozenFileMatchesCurrent(frozen, file) || frozen.Reason != "" {
		return fmt.Errorf("%w: 当前记录、账号或同步目录已变化", ErrEmbyDeleteUnverified)
	}
	return nil
}

func embyFrozenFileMatchesCurrent(current, frozen models.EmbyFrozenFile) bool {
	if current == frozen {
		return true
	}
	// 兼容升级前已冻结的 OpenList 证据：旧版在 PickCode 中存过脱敏后的 /d/ 下载 URL，
	// v75 SyncFile 不再在 v115_pick_code 中存 OpenList URL，其余全部物理身份字段必须严格一致。
	if current.SourceType == models.SourceTypeOpenList && frozen.SourceType == models.SourceTypeOpenList &&
		current.PickCode == "" && strings.Contains(frozen.PickCode, "/d/") {
		adjusted := current
		adjusted.PickCode = frozen.PickCode
		return adjusted == frozen
	}
	return false
}

type embyLinkDeleteSpec struct {
	id         uint
	itemID     string
	snapshotID uint
	syncFileID uint
}

func deleteEmbyOwnerLinksBatchTx(tx *gorm.DB, kind models.MediaServerType, links []embyLinkDeleteSpec) error {
	for chunk := range slices.Chunk(links, 100) {
		ids := make([]uint, 0, len(chunk))
		predicates := make([]string, 0, len(chunk))
		args := make([]any, 0, len(chunk)*4)
		for _, l := range chunk {
			ids = append(ids, l.id)
			predicates = append(predicates, "(id = ? AND item_id = ? AND snapshot_id = ? AND sync_file_id = ?)")
			args = append(args, l.id, l.itemID, l.snapshotID, l.syncFileID)
		}
		if err := tx.Where("media_server_type = ? AND id IN ?", kind, ids).
			Where(strings.Join(predicates, " OR "), args...).
			Delete(&models.EmbyMediaSyncFile{}).Error; err != nil {
			return err
		}
	}
	return nil
}

func deleteEmbyMediaItemsBatchTx(tx *gorm.DB, kind models.MediaServerType, serverID string, refs []models.EmbyDeletionOwnerRef) error {
	for chunk := range slices.Chunk(refs, 100) {
		itemIDs := make([]string, 0, len(chunk))
		predicates := make([]string, 0, len(chunk))
		args := make([]any, 0, len(chunk)*3)
		for _, ref := range chunk {
			itemIDs = append(itemIDs, ref.ItemID)
			predicates = append(predicates, "(item_id = ? AND snapshot_id = ? AND generation = ?)")
			args = append(args, ref.ItemID, ref.SnapshotID, ref.Generation)
		}
		if err := tx.Where("media_server_type = ? AND server_id = ? AND item_id IN ?", kind, serverID, itemIDs).
			Where(strings.Join(predicates, " OR "), args...).
			Delete(&models.EmbyMediaItem{}).Error; err != nil {
			return err
		}
	}
	return nil
}

// FinalizeEmbyDeletionPlan 只清理已全部完成的原快照关联，保留其他使用者与不可变历史。
func FinalizeEmbyDeletionPlan(ctx context.Context, plan models.EmbyDeletionPlan, results []models.EmbyDeletionResult) error {
	return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		state, err := models.LockEmbyIndexStateTx(tx, plan.Input.MediaServerType)
		if err != nil {
			return err
		}
		return finalizeEmbyDeletionPlanLockedTx(tx, state, plan, results)
	})
}

func finalizeEmbyDeletionPlanLockedTx(tx *gorm.DB, state *models.EmbyIndexState, plan models.EmbyDeletionPlan, results []models.EmbyDeletionResult) error {
	completed := make(map[string]bool, len(results))
	for _, result := range results {
		completed[result.Key] = result.Outcome == models.EmbyDeletionDeleted || result.Outcome == models.EmbyDeletionAlreadyAbsent
	}
	if state == nil || state.ServerID != plan.Input.ServerID || state.ServerConfigKey != plan.Input.ServerConfigKey {
		return ErrEmbySnapshotStale
	}
	config, err := models.ReadMediaLibraryConfigTx(tx, plan.Input.MediaServerType)
	if err != nil {
		return err
	}
	if models.EmbyServerConfigIdentity(config) != plan.Input.ServerConfigKey {
		return ErrEmbySnapshotStale
	}
	eligible := make([]models.EmbyDeletionOwner, 0, len(plan.Input.Owners))
	eligibleItemIDs := make([]string, 0, len(plan.Input.Owners))
	for _, owner := range plan.Input.Owners {
		if embyOwnerHasPlanningIssue(plan, owner) {
			continue
		}
		ref, all, found := embyOwnerRef(owner), true, false
		for _, target := range plan.Targets {
			if !slices.Contains(target.Owners, ref) {
				continue
			}
			found = true
			if !completed[target.Key] {
				all = false
				break
			}
		}
		if !all || !found {
			continue
		}
		eligible = append(eligible, owner)
		eligibleItemIDs = append(eligibleItemIDs, ref.ItemID)
	}
	if len(eligible) == 0 {
		return nil
	}
	stateByItem, err := loadEmbyItemStatesByIDTx(tx, plan.Input.MediaServerType, plan.Input.ServerID, eligibleItemIDs)
	if err != nil {
		return err
	}
	active := make([]models.EmbyDeletionOwner, 0, len(eligible))
	for _, owner := range eligible {
		ref := embyOwnerRef(owner)
		current, ok := stateByItem[ref.ItemID]
		if !ok {
			return gorm.ErrRecordNotFound
		}
		if !current.Deleted || current.SnapshotID != ref.SnapshotID || current.Generation != ref.Generation {
			continue
		}
		active = append(active, owner)
	}
	return deleteEmbyOwnersBatchTx(tx, plan.Input.MediaServerType, plan.Input.ServerID, plan.Input.ServerConfigKey, active, stateByItem, true, true)
}

func deleteEmbyOwnersBatchTx(
	tx *gorm.DB,
	kind models.MediaServerType,
	serverID, serverConfigKey string,
	active []models.EmbyDeletionOwner,
	stateByItem map[string]models.EmbyItemState,
	checkIdentityKey bool,
	preserveStillLinked bool,
) error {
	if len(active) == 0 {
		return nil
	}
	evidenceIDs := make([]uint, 0, len(active))
	for _, owner := range active {
		evidenceIDs = append(evidenceIDs, owner.Evidence.ID)
	}
	evidenceByID := make(map[uint]models.EmbyItemEvidence, len(active))
	for chunk := range slices.Chunk(evidenceIDs, 500) {
		var rows []models.EmbyItemEvidence
		if err := tx.Where("id IN ?", chunk).Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			evidenceByID[row.ID] = row
		}
	}
	var linksToDelete []embyLinkDeleteSpec
	activeItemIDs := make([]string, 0, len(active))
	for _, owner := range active {
		evidence, ok := evidenceByID[owner.Evidence.ID]
		if !ok {
			return gorm.ErrRecordNotFound
		}
		if !sameEmbyFrozenEvidence(evidence, owner.Evidence, kind) || evidence.ServerID != serverID || evidence.ServerConfigKey != serverConfigKey ||
			(checkIdentityKey && stateByItem[owner.Item.ItemId].IdentityKey != evidence.IdentityKey) {
			return ErrEmbyIdentityAmbiguous
		}
		for _, link := range owner.Links {
			linksToDelete = append(linksToDelete, embyLinkDeleteSpec{
				id:         link.ID,
				itemID:     owner.Item.ItemId,
				snapshotID: owner.Evidence.ID,
				syncFileID: link.SyncFileId,
			})
		}
		activeItemIDs = append(activeItemIDs, owner.Item.ItemId)
	}
	if err := deleteEmbyOwnerLinksBatchTx(tx, kind, linksToDelete); err != nil {
		return err
	}
	stillLinked := map[string]bool{}
	if preserveStillLinked {
		for chunk := range slices.Chunk(activeItemIDs, 500) {
			var remainingItemIDs []string
			if err := tx.Model(&models.EmbyMediaSyncFile{}).Where("media_server_type = ? AND item_id IN ?", kind, chunk).Distinct("item_id").Pluck("item_id", &remainingItemIDs).Error; err != nil {
				return err
			}
			for _, id := range remainingItemIDs {
				stillLinked[id] = true
			}
		}
	}
	itemsToDelete := make([]models.EmbyDeletionOwnerRef, 0, len(active))
	for _, owner := range active {
		if !stillLinked[owner.Item.ItemId] {
			itemsToDelete = append(itemsToDelete, embyOwnerRef(owner))
		}
	}
	return deleteEmbyMediaItemsBatchTx(tx, kind, serverID, itemsToDelete)
}

// embyIsAdvisoryDeepIssue 标识仅来自 deep.delete 自由文本解析的格式提示。
// deep.delete 仅作辅助证据：当 QMS 已具备完整历史证据且全部目标执行成功时，
// 这些纯格式提示不得阻断索引清理、重复通知短路或把已完成通知误标为 unresolved。
// candidate_identity_conflict / candidate_history_invalid 在收件阶段即拒绝入队；
// conflicting_pickcode_candidates 仍阻断快速短路、本端索引自动清理与完成态收口（终态保留 unresolved）。
func embyIsAdvisoryDeepIssue(issue string) bool {
	switch issue {
	case "ambiguous_multiline_mount_paths",
		"unsupported_deep_description",
		"unsupported_mount_path",
		"invalid_source_query":
		return true
	default:
		return false
	}
}

func embyHasBlockingPlanIssue(issues []string) bool {
	for _, issue := range issues {
		if !embyIsAdvisoryDeepIssue(issue) {
			return true
		}
	}
	return false
}

func embyOwnerHasPlanningIssue(plan models.EmbyDeletionPlan, owner models.EmbyDeletionOwner) bool {
	for _, issue := range plan.Issues {
		if issue == "candidate_unresolved" || embyIsAdvisoryDeepIssue(issue) {
			continue
		}
		if strings.HasPrefix(issue, "no_confirmed_files:") || strings.HasPrefix(issue, "source_unresolved:") {
			if strings.HasSuffix(issue, ":"+owner.Item.ItemId) {
				return true
			}
			continue
		}
		if strings.HasPrefix(issue, "sidecar_inventory_unavailable:") ||
			strings.HasPrefix(issue, "sidecar_identity_changed:") ||
			strings.HasPrefix(issue, "sidecar_history_unconfirmed:") {
			_, directoryKey, _ := strings.Cut(issue, ":")
			files := slices.Clone(owner.Files)
			for _, supplement := range plan.Supplements {
				if supplement.Owner == embyOwnerRef(owner) {
					files = append(files, supplement.File)
				}
			}
			for _, file := range files {
				key := models.EmbyDigest([]any{file.SourceType, file.AccountID, file.Path})
				if directoryKey == key {
					return true
				}
			}
			continue
		}
		return true
	}
	return false
}

func sameEmbyFrozenEvidence(current, frozen models.EmbyItemEvidence, kind models.MediaServerType) bool {
	if kind.Validate() != nil || current.MediaServerType != kind {
		return false
	}
	frozen.MediaServerType = kind
	return current == frozen
}
