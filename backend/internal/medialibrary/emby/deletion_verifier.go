package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/db"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
)

// embySurvivingItemsError 只包含经 API 实际读到的旧 ID，供匹配屏障安全释放。
type embySurvivingItemsError struct{ IDs []string }

func (e *embySurvivingItemsError) Error() string {
	return "原媒体条目仍存在，保留原索引及文件"
}

// embyProtectedOwnersError 只来自完整存活清单中明确的新 ID/共享来源证据。
// 它允许再次确认旧 ID 缺失后清旧关联，绝不表示网盘删除成功。
type embyProtectedOwnersError struct{ IDs []string }

func (e *embyProtectedOwnersError) Error() string {
	return "新媒体条目仍使用原文件，保留网盘并清理已失效的旧关联"
}

func verifyEmbyLocalDeletion(ctx context.Context, input models.EmbyDeletionInput, ownerIDs []string) error {
	config, err := models.ReadMediaLibraryConfigSnapshot(input.MediaServerType)
	if err != nil {
		return err
	}
	if !config.Enabled || input.ServerID == "" || input.ServerConfigKey != models.EmbyServerConfigIdentity(config) {
		return models.ErrEmbySnapshotStale
	}
	client := NewClient(config)
	serverID, err := client.GetServerID(ctx)
	if err != nil {
		return err
	}
	if serverID != input.ServerID {
		return models.ErrEmbySnapshotStale
	}
	ids := []string{input.ItemID}
	if len(ownerIDs) == 0 {
		return models.ErrEmbyDeleteUnverified
	}
	for _, id := range ownerIDs {
		if id != input.ItemID && !slices.ContainsFunc(input.Owners, func(owner models.EmbyDeletionOwner) bool { return owner.Item.ItemId == id }) {
			return models.ErrEmbyIdentityAmbiguous
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	items, err := client.GetDeletionVerificationItems(ctx, strings.Join(ids, ","))
	if err != nil {
		return err
	}
	var survivors []string
	for _, item := range items {
		if !slices.Contains(ids, item.Id) {
			return models.ErrEmbyIdentityAmbiguous
		}
		survivors = append(survivors, item.Id)
	}
	if len(survivors) > 0 {
		return &embySurvivingItemsError{IDs: survivors}
	}
	return ctx.Err()
}

const (
	embyDeletionVerificationWindow    = 30 * time.Second
	embyDeletionCollectionBudget      = 5 * time.Minute
	embyDirectorySourceLedgerPageSize = 500
)

type embyDirectoryLedgerEntry struct {
	ID             uint   `gorm:"column:id"`
	FileId         string `gorm:"column:file_id"`
	V115PickCode   string `gorm:"column:v115_pick_code"`
	RemoteObjectId string `gorm:"column:remote_object_id"`
	RemoteDirPath  string `gorm:"column:remote_dir_path"`
	FileName       string `gorm:"column:file_name"`
}

type embyDirectoryLedgerCache struct {
	entries     map[string][]embyDirectoryLedgerEntry
	queriedKeys map[string]struct{}
	complete    bool
}

type embyDeletionVerificationKey struct{}

// embyDeletionVerificationState 只存在于一次持续持有 syncscope 的执行中。
// 完整采集单独限时，完成后只短暂复用；分页扫描本身不是原子快照。
type embyDeletionVerificationState struct {
	mu          sync.Mutex
	now         func() time.Time
	completedAt time.Time
	stamp       embyDeletionVerificationStamp
	itemID      string
	loaded      bool
	snapshots   []EmbyItemSnapshot
	ledger      map[embyDirectoryAccount]*embyDirectoryLedgerCache
	sourceReads map[embySourceLocationKey]*embySourceLocationRead
}

type embyDirectoryAccount struct {
	Source models.SourceType
	ID     uint
}

type embyDeletionVerificationStamp struct {
	ServerID        string
	ServerConfigKey string
	ConfigKey       string
	Revision        int64
	EvidenceID      uint
	CurrentConfig   string
	DeletionEnabled bool
}

// newEmbyDeletionVerificationContext 必须在获得 scope 后创建；释放、重取或重领后丢弃。
// 原条目和原 STRM 等批前检查不缓存，旧 policy 也不使用此缓存。
func newEmbyDeletionVerificationContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, embyDeletionVerificationKey{}, &embyDeletionVerificationState{now: time.Now})
}

func invalidateEmbyDeletionVerification(ctx context.Context) {
	if cache, ok := ctx.Value(embyDeletionVerificationKey{}).(*embyDeletionVerificationState); ok {
		cache.mu.Lock()
		cache.loaded = false
		cache.mu.Unlock()
	}
}

func readEmbyDeletionVerificationStamp(ctx context.Context, input models.EmbyDeletionInput) (embyDeletionVerificationStamp, error) {
	var stamp embyDeletionVerificationStamp
	err := db.Db.WithContext(ctx).Model(&models.EmbyIndexState{}).
		Select("server_id, server_config_key, config_key, revision, (SELECT COALESCE(MAX(id), 0) FROM media_server_item_evidences WHERE media_server_type = ?) AS evidence_id", input.MediaServerType).
		Where("media_server_type = ?", input.MediaServerType).Take(&stamp).Error
	if err != nil {
		return stamp, err
	}
	config, err := models.ReadMediaLibraryConfigSnapshot(input.MediaServerType)
	if err != nil {
		return stamp, err
	}
	if stamp.ServerID != input.ServerID || stamp.ServerConfigKey != input.ServerConfigKey || models.EmbyServerConfigIdentity(config) != input.ServerConfigKey {
		return stamp, models.ErrEmbySnapshotStale
	}
	stamp.CurrentConfig = models.EmbyConfigIdentity(config)
	stamp.DeletionEnabled = config.DeleteNetdiskEnabled
	if !config.Enabled || !config.SyncEnabled || !config.DeleteNetdiskEnabled {
		return stamp, ErrEmbyDeleteDisabled
	}
	return stamp, nil
}

func embyDeletionLiveSnapshots(ctx context.Context, input models.EmbyDeletionInput, client *embyclientrestgo.Client) ([]EmbyItemSnapshot, error) {
	cache, _ := ctx.Value(embyDeletionVerificationKey{}).(*embyDeletionVerificationState)
	if cache == nil || !input.CleanupPolicy.AllowsJointBatch() {
		if IsEmbyDeletionFinalGuard(ctx) {
			return nil, models.ErrEmbySnapshotStale
		}
		return loadEmbyDeletionLiveSnapshots(ctx, input.MediaServerType, client)
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	stamp, err := readEmbyDeletionVerificationStamp(ctx, input)
	if err != nil {
		cache.loaded = false
		return nil, err
	}
	if cache.loaded && cache.stamp == stamp && cache.itemID == input.ItemID && cache.now().Sub(cache.completedAt) < embyDeletionVerificationWindow {
		return cache.snapshots, nil
	}
	if IsEmbyDeletionFinalGuard(ctx) {
		cache.loaded = false
		return nil, models.ErrEmbySnapshotStale
	}
	cache.loaded = false
	cache.ledger = nil
	startedAt := cache.now()
	collectionCtx, cancel := context.WithTimeout(ctx, embyDeletionCollectionBudget)
	defer cancel()
	snapshots, err := loadEmbyDeletionLiveSnapshots(collectionCtx, input.MediaServerType, client)
	if err != nil {
		return nil, err
	}
	after, err := readEmbyDeletionVerificationStamp(collectionCtx, input)
	if err != nil {
		return nil, err
	}
	if after != stamp {
		return nil, models.ErrEmbySnapshotStale
	}
	if err := collectionCtx.Err(); err != nil {
		return nil, err
	}
	if cache.now().Sub(startedAt) >= embyDeletionCollectionBudget {
		return nil, context.DeadlineExceeded
	}
	cache.snapshots, cache.stamp, cache.completedAt, cache.itemID = snapshots, stamp, cache.now(), input.ItemID
	cache.loaded = true
	return snapshots, nil
}

func embyDeletionVerificationStillCurrent(ctx context.Context, input models.EmbyDeletionInput) error {
	cache, _ := ctx.Value(embyDeletionVerificationKey{}).(*embyDeletionVerificationState)
	if cache == nil || !input.CleanupPolicy.AllowsJointBatch() {
		return ctx.Err()
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	stamp, err := readEmbyDeletionVerificationStamp(ctx, input)
	if err != nil {
		cache.loaded = false
		return err
	}
	if !cache.loaded || cache.itemID != input.ItemID || cache.stamp != stamp || cache.now().Sub(cache.completedAt) >= embyDeletionVerificationWindow {
		cache.loaded = false
		return models.ErrEmbySnapshotStale
	}
	return ctx.Err()
}

func loadEmbyDeletionLiveSnapshots(ctx context.Context, kind models.MediaServerType, client *embyclientrestgo.Client) ([]EmbyItemSnapshot, error) {
	items, err := client.GetDeletionVerificationItems(ctx, "")
	if err != nil {
		return nil, err
	}
	var snapshots []EmbyItemSnapshot
	var sourceRecovery EmbyDirectoryEvidenceCollector
	for _, item := range items {
		if item.Type != "Movie" && item.Type != "Episode" && item.Type != "Video" {
			return nil, models.ErrEmbyIdentityAmbiguous
		}
		members, err := collectEmbySnapshots(ctx, client, item, "", "", "", 0)
		if err != nil {
			return nil, err
		}
		for i := range members {
			member := &members[i]
			member.Item.MediaServerType = kind
			unresolvedManaged, err := sourceRecovery.RecoverJellyfinSTRMSources(ctx, member)
			if err != nil {
				return nil, err
			}
			if unresolvedManaged {
				return nil, errors.New("Jellyfin 存活条目的受管 STRM 来源未能核验，无法排除共享文件")
			}
			if member.Item.Path == "" || len(member.Sources) == 0 {
				return nil, errors.New("媒体服务器存活条目缺少物理来源，无法排除共享文件")
			}
			for _, source := range member.Sources {
				if source.Path == "" {
					return nil, errors.New("媒体服务器存活来源缺少路径")
				}
			}
		}
		snapshots = append(snapshots, members...)
	}
	return snapshots, nil
}

// verifyEmbyDeletion 复用有界完整清单，但每次仍检查服务、原 ID 与原 STRM。
// 这里不修改索引，也不持有数据库事务；调用者已经获得 syncscope。
func verifyEmbyDeletion(ctx context.Context, input models.EmbyDeletionInput, target models.EmbyDeletionTarget) error {
	config, err := models.ReadMediaLibraryConfigSnapshot(input.MediaServerType)
	if err != nil {
		invalidateEmbyDeletionVerification(ctx)
		return err
	}
	if !config.Enabled || input.ServerID == "" || input.ServerConfigKey != models.EmbyServerConfigIdentity(config) {
		invalidateEmbyDeletionVerification(ctx)
		return models.ErrEmbySnapshotStale
	}
	client := NewClient(config)
	serverID, err := client.GetServerID(ctx)
	if err != nil {
		invalidateEmbyDeletionVerification(ctx)
		return err
	}
	if serverID != input.ServerID {
		invalidateEmbyDeletionVerification(ctx)
		return models.ErrEmbySnapshotStale
	}
	ids := []string{input.ItemID}
	var owners []models.EmbyDeletionOwner
	for _, owner := range input.Owners {
		if !slices.ContainsFunc(target.Owners, func(ref models.EmbyDeletionOwnerRef) bool {
			return ref.ItemID == owner.Item.ItemId && ref.SnapshotID == owner.Evidence.ID && ref.Generation == owner.Evidence.Generation
		}) {
			continue
		}
		owners = append(owners, owner)
		if !slices.Contains(ids, owner.Item.ItemId) {
			ids = append(ids, owner.Item.ItemId)
		}
	}
	if len(owners) == 0 {
		return models.ErrEmbyDeleteUnverified
	}
	queryIDs := slices.Clone(ids)
	partMains := map[string]string{}
	if input.MediaServerType == models.MediaServerJellyfin {
		for _, owner := range owners {
			if owner.Item.Type != "Video" || owner.Item.PartOfItemID == "" {
				continue
			}
			if !slices.ContainsFunc(input.Owners, func(main models.EmbyDeletionOwner) bool {
				return main.Item.ItemId == owner.Item.PartOfItemID && (main.Item.Type == "Movie" || main.Item.Type == "Episode")
			}) {
				continue
			}
			partMains[owner.Item.ItemId] = owner.Item.PartOfItemID
			if !slices.Contains(queryIDs, owner.Item.PartOfItemID) {
				queryIDs = append(queryIDs, owner.Item.PartOfItemID)
			}
		}
	}
	existing, err := client.GetDeletionVerificationItems(ctx, strings.Join(queryIDs, ","))
	if err != nil {
		invalidateEmbyDeletionVerification(ctx)
		return err
	}
	var surviving []string
	for _, item := range existing {
		if !slices.Contains(queryIDs, item.Id) {
			return models.ErrEmbyIdentityAmbiguous
		}
		if slices.Contains(ids, item.Id) {
			surviving = append(surviving, item.Id)
		}
	}
	var snapshots []EmbyItemSnapshot
	loadedSnapshots := false
	for _, owner := range owners {
		mainID := partMains[owner.Item.ItemId]
		if mainID == "" || !slices.Contains(surviving, owner.Item.ItemId) ||
			slices.ContainsFunc(existing, func(item embyclientrestgo.BaseItemDtoV2) bool { return item.Id == mainID }) ||
			!slices.ContainsFunc(existing, func(item embyclientrestgo.BaseItemDtoV2) bool {
				return item.Id == owner.Item.ItemId && item.Type == "Video" && item.Path == owner.Item.Path && strings.EqualFold(filepath.Ext(item.Path), ".strm")
			}) {
			continue
		}
		if !loadedSnapshots {
			snapshots, err = embyDeletionLiveSnapshots(ctx, input, client)
			if err != nil {
				return err
			}
			loadedSnapshots = true
		}
		if slices.ContainsFunc(snapshots, func(snapshot EmbyItemSnapshot) bool {
			return snapshot.Item.ItemId == owner.Item.ItemId || slices.ContainsFunc(snapshot.Sources, func(source models.EmbySnapshotSource) bool {
				return source.ItemID == owner.Item.ItemId || source.ID == owner.Item.ItemId
			})
		}) {
			continue
		}
		files, err := embyOwnerVerificationFiles(owner, target)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(files, func(file models.EmbyFrozenFile) bool { return file.SyncFileID == 0 }) {
			continue
		}
		for _, file := range files {
			if err := verifyEmbyFileReference(ctx, config, owner, file); err != nil {
				return err
			}
			root, original := file.LocalRoot, owner.Item.Path
			if file.Reference.EmbyPath != "" {
				root, original = file.Reference.LocalRoot, file.Reference.LocalPath
			}
			if err := embyOriginalPathAbsent(root, original, file.Reference.AutoSyncPathID != 0); err != nil {
				return err
			}
		}
		// Jellyfin 可保留已删主项的孤儿分段详情；既有共享来源及发送前核验仍须执行。
		surviving = slices.DeleteFunc(surviving, func(id string) bool { return id == owner.Item.ItemId })
	}
	if len(surviving) > 0 {
		invalidateEmbyDeletionVerification(ctx)
		return &embySurvivingItemsError{IDs: surviving}
	}
	filesByOwner := make(map[string][]models.EmbyFrozenFile, len(owners))
	for _, owner := range owners {
		files, err := embyOwnerVerificationFiles(owner, target)
		if err != nil {
			return err
		}
		for _, file := range files {
			if err := verifyEmbyFileReference(ctx, config, owner, file); err != nil {
				return err
			}
		}
		filesByOwner[owner.Item.ItemId] = files
	}
	if !loadedSnapshots {
		snapshots, err = embyDeletionLiveSnapshots(ctx, input, client)
		if err != nil {
			return err
		}
	}
	historicalByOwner := make([][]models.EmbySnapshotSource, len(owners))
	if len(snapshots) > 0 {
		for i, owner := range owners {
			if err := json.Unmarshal([]byte(owner.Evidence.SourcesJSON), &historicalByOwner[i]); err != nil {
				return err
			}
		}
	}
	var protected []string
	resolvedSources := map[models.EmbySnapshotSource]models.EmbySnapshotSource{}
	for _, snapshot := range snapshots {
		for ownerIndex, owner := range owners {
			if snapshot.Item.Path == owner.Item.Path || snapshot.Item.ItemId == owner.Item.ItemId {
				if !slices.Contains(protected, owner.Item.ItemId) {
					protected = append(protected, owner.Item.ItemId)
				}
			}
			for _, source := range snapshot.Sources {
				if source.Path == "" {
					return errors.New("媒体服务器存活来源缺少路径")
				}
				for _, file := range filesByOwner[owner.Item.ItemId] {
					if source.ID != "" && source.ID == file.SourceID ||
						sameEmbySource(source.PickCode, file.PickCode) ||
						sameEmbySource(source.Path, embyFrozenFileSourcePath(file)) {
						different, err := embyLiveSourceDifferentAccount(ctx, source, file.SourceType, file.AccountID, file.AccountIdentity, resolvedSources)
						if err != nil {
							return err
						}
						if different {
							continue
						}
						if !slices.Contains(protected, owner.Item.ItemId) {
							protected = append(protected, owner.Item.ItemId)
						}
					}
				}
				for _, old := range historicalByOwner[ownerIndex] {
					if sameEmbySource(source.Path, old.Path) {
						different, err := embyLiveSourceDifferentAccount(ctx, source, old.SourceType, old.AccountID, old.AccountIdentity, resolvedSources)
						if err != nil {
							return err
						}
						if different {
							continue
						}
						if !slices.Contains(protected, owner.Item.ItemId) {
							protected = append(protected, owner.Item.ItemId)
						}
					}
				}
			}
		}
	}
	if len(protected) > 0 {
		return &embyProtectedOwnersError{IDs: protected}
	}
	scopedFiles := target.ScopedMetadata
	if len(scopedFiles) == 0 && target.Kind == "scoped_metadata" {
		scopedFiles = []models.EmbyFrozenFile{target.File}
	}
	if len(scopedFiles) > 0 {
		if input.ItemType != "Season" && input.ItemType != "Series" || !input.CleanupPolicy.AllowsDirectoryContent() {
			return models.ErrEmbyDeleteUnverified
		}
		var protectedKeys []string
		for _, file := range scopedFiles {
			var seasons []string
			for _, scoped := range input.ScopedFiles {
				if scoped.File == file && scoped.ScopeType == "Season" && scoped.ScopeItemID != "" && (input.ItemType == "Series" || scoped.ScopeItemID == input.ItemID) {
					seasons = append(seasons, scoped.ScopeItemID)
				}
			}
			if len(seasons) == 0 {
				return models.ErrEmbyDeleteUnverified
			}
			if slices.ContainsFunc(snapshots, func(snapshot EmbyItemSnapshot) bool { return slices.Contains(seasons, snapshot.Item.SeasonId) }) {
				protectedKeys = append(protectedKeys, EmbyDeletionFileKey(file))
			}
		}
		if len(protectedKeys) > 0 {
			return &EmbyDeletionTargetConflict{Keys: protectedKeys, Err: errors.New("媒体服务器本季仍有存活成员，保留季级元数据")}
		}
	}
	if target.Directory != nil {
		if !input.CleanupPolicy.AllowsDirectoryContent() {
			return models.ErrEmbyDeleteUnverified
		}
		expectedDirectFiles := embyExpectedDirectDirectoryFiles(input, target)
		if err := verifyEmbyDirectoryLiveItems(ctx, *target.Directory, snapshots, expectedDirectFiles...); err != nil {
			return err
		}
	}
	for _, owner := range owners {
		for _, file := range filesByOwner[owner.Item.ItemId] {
			root, original := file.LocalRoot, owner.Item.Path
			if file.Reference.EmbyPath != "" {
				root, original = file.Reference.LocalRoot, file.Reference.LocalPath
			}
			if err := embyOriginalPathAbsent(root, original, file.Reference.AutoSyncPathID != 0); err != nil {
				invalidateEmbyDeletionVerification(ctx)
				return err
			}
		}
	}

	return embyDeletionVerificationStillCurrent(ctx, input)
}

func embyOwnerVerificationFiles(owner models.EmbyDeletionOwner, target models.EmbyDeletionTarget) ([]models.EmbyFrozenFile, error) {
	files := slices.Clone(owner.Files)
	var sources []models.EmbySnapshotSource
	for _, binding := range target.SourceBindings {
		if binding.Owner.ItemID != owner.Item.ItemId || binding.Owner.SnapshotID != owner.Evidence.ID || binding.Owner.Generation != owner.Evidence.Generation {
			continue
		}
		if sources == nil {
			if err := json.Unmarshal([]byte(owner.Evidence.SourcesJSON), &sources); err != nil {
				return nil, err
			}
		}
		if !slices.Contains(sources, binding.Source) || binding.File.Reference != binding.Source.Reference {
			return nil, models.ErrEmbyIdentityAmbiguous
		}
		files = append(files, binding.File)
	}
	if len(files) == 0 && target.Directory != nil {
		if err := json.Unmarshal([]byte(owner.Evidence.SourcesJSON), &sources); err != nil {
			return nil, err
		}
		for _, source := range sources {
			if source.Reference.EmbyPath == owner.Item.Path && source.Reference.LocalRoot != "" {
				files = append(files, embySourceFrozenFile(source))
			}
		}
	}
	if len(files) == 0 {
		return nil, models.ErrEmbyDeleteUnverified
	}
	return files, nil
}

func verifyEmbyFileReference(ctx context.Context, config *models.MediaServerConfig, owner models.EmbyDeletionOwner, file models.EmbyFrozenFile) error {
	if file.Reason != "" {
		return models.ErrEmbyIdentityAmbiguous
	}
	if file.Reference.EmbyPath == "" {
		if file.ExternalSource || owner.Item.Path != file.LocalFilePath {
			return models.ErrEmbyIdentityAmbiguous
		}
		currentReference := ResolveEmbySTRMReference(config, owner.Item.Path)
		if currentReference.LocalRoot != "" || currentReference.Reason != "" {
			return models.ErrEmbySnapshotStale
		}
		return nil
	}
	if owner.Item.Path != file.Reference.EmbyPath {
		return models.ErrEmbyIdentityAmbiguous
	}
	return ValidateEmbySTRMReference(ctx, config, file.Reference)
}

// 只有两边都可靠标识账号时才排除同码的其他账号；未知来源仍保持原保留规则。
func embyLiveSourceDifferentAccount(ctx context.Context, source models.EmbySnapshotSource, sourceType models.SourceType, accountID uint, identity string, cache map[models.EmbySnapshotSource]models.EmbySnapshotSource) (bool, error) {
	if sourceType == "" || accountID == 0 || identity == "" {
		return false, nil
	}
	resolved, found := cache[source]
	if !found {
		var err error
		resolved, err = ResolveEmbySnapshotSourceIdentity(ctx, source)
		if err != nil {
			return false, err
		}
		cache[source] = resolved
	}
	if resolved.AccountID == 0 || resolved.AccountIdentity == "" {
		return false, nil
	}
	return resolved.SourceType != sourceType || resolved.AccountID != accountID || resolved.AccountIdentity != identity, nil
}

func embyExpectedDirectDirectoryFiles(input models.EmbyDeletionInput, target models.EmbyDeletionTarget) []models.EmbyFrozenFile {
	if target.Directory == nil {
		return nil
	}
	scope := *target.Directory
	dirPath := embyDirectoryFullPath(scope)
	seen := make(map[string]struct{})
	var files []models.EmbyFrozenFile
	addIfDirect := func(file models.EmbyFrozenFile) {
		if file.Reason != "" || file.FileName == "" ||
			file.SourceType != scope.Root.SourceType || file.AccountID != scope.Root.AccountID || file.AccountIdentity != scope.Root.AccountIdentity {
			return
		}
		if !models.EmbyRemoteDirectoriesMatch(scope.Root.SourceType, file.Path, dirPath) {
			return
		}
		key := EmbyDeletionFileKey(file)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		files = append(files, file)
	}
	for _, owner := range input.Owners {
		if !slices.Contains(target.Owners, embyOwnerRef(owner)) {
			continue
		}
		for _, file := range owner.Files {
			addIfDirect(file)
		}
	}
	for _, binding := range target.SourceBindings {
		addIfDirect(binding.File)
	}
	return files
}

func embySameDirectFileName(sourceType models.SourceType, a, b string) bool {
	if sourceType == models.SourceTypeLocal {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// verifyEmbyDirectoryLiveItems 将直接子项身份与存活来源及预期受管文件交叉核验，
// 既防止账本旧路径漏掉外部移入，也防止同名受管文件已被替换时被整目录递归误删。
// 不递归子目录，不查询陌生文件详情；必要时只反查明确的存活来源。
func verifyEmbyDirectoryLiveItems(ctx context.Context, scope models.EmbyDirectoryScope, snapshots []EmbyItemSnapshot, expectedDirectFiles ...models.EmbyFrozenFile) error {
	if !filepath.IsAbs(scope.LocalPath) || scope.Root.AccountID == 0 || scope.Root.SourceType == "" {
		return models.ErrEmbyIdentityAmbiguous
	}
	embyDirectory := scope.LocalPath
	if scope.Root.Reference.EmbyPath != "" {
		relative, err := filepath.Rel(scope.Root.LocalRoot, scope.LocalPath)
		if err != nil || !filepath.IsLocal(relative) || scope.Root.Reference.EmbyRoot == "" {
			return models.ErrEmbyIdentityAmbiguous
		}
		embyDirectory = scope.Root.Reference.EmbyRoot
		if relative != "." {
			embyDirectory = strings.TrimRight(embyDirectory, `/\`) + "/" + filepath.ToSlash(relative)
		}
	}
	mediaDirectory := models.EmbyPathMapping{EmbyRoot: embyDirectory}
	if _, valid := mediaDirectory.RelativePath(embyDirectory); !valid {
		return models.ErrEmbyIdentityAmbiguous
	}
	children, err := ListEmbyDeletionDirectory(ctx, scope)
	if err != nil {
		return err
	}
	if len(expectedDirectFiles) > 0 {
		for _, child := range children {
			if child.IsDir {
				continue
			}
			hasSameNameExpected := false
			matchedExpected := false
			for _, expected := range expectedDirectFiles {
				if !embySameDirectFileName(scope.Root.SourceType, expected.FileName, child.FileName) {
					continue
				}
				hasSameNameExpected = true
				if embyRemoteMatches(expected, child) {
					matchedExpected = true
					break
				}
			}
			if hasSameNameExpected && !matchedExpected {
				return errors.New("媒体目录内同名受管文件身份已变更，禁止整目录删除")
			}
		}
	}
	physicalIDs, sourceCodes := map[string]bool{}, map[string]bool{}
	for _, child := range children {
		if child.IsDir {
			continue
		}
		if child.FileID != "" {
			physicalIDs[child.FileID] = true
		}
		code := child.PickCode
		if scope.Root.SourceType == models.SourceTypeBaiduPan {
			code = child.FileID
		}
		if code != "" {
			sourceCodes[canonicalEmbySource(code)] = true
		}
	}
	var files map[string][]embyDirectoryLedgerEntry
	loaded := false
	var sourceReads []embySourceLocationUse
	remoteRoot := path.Join("/", scope.Root.Path, scope.Root.FileName)
	for _, snapshot := range snapshots {
		if _, valid := (models.EmbyPathMapping{EmbyRoot: snapshot.Item.Path}).RelativePath(snapshot.Item.Path); !valid {
			return errors.New("媒体服务器存活条目的目录位置无法核验")
		}
		if _, inside := mediaDirectory.RelativePath(snapshot.Item.Path); inside {
			return errors.New("媒体服务器存活条目仍位于待删除媒体目录")
		}
		for _, source := range snapshot.Sources {
			_, localSource := (models.EmbyPathMapping{EmbyRoot: source.Path}).RelativePath(source.Path)
			if source.PickCode == "" && localSource {
				if snapshot.Item.MediaServerType == models.MediaServerJellyfin && strings.EqualFold(filepath.Ext(source.Path), ".strm") {
					return errors.New("媒体服务器存活来源的远端位置无法核验，保留媒体目录")
				}
				// 本地物理媒体源可以直接核对；远端命名空间不能用本地目录排除。
				_, inside := mediaDirectory.RelativePath(source.Path)
				if inside || embyVerificationPathWithin(remoteRoot, source.Path) {
					return errors.New("媒体服务器存活来源仍位于待删除媒体目录")
				}
				continue
			}
			if source.PickCode != "" && !loaded {
				var err error
				wanted := collectEmbyDirectoryWantedSourceKeys(scope.Root.SourceType, snapshots)
				files, err = embyDirectorySourceLedger(ctx, scope.Root, wanted)
				if err != nil {
					return err
				}
				loaded = true
			}
			matches := files[canonicalEmbySource(source.PickCode)]
			if len(matches) == 0 && scope.Root.SourceType == models.SourceTypeOpenList {
				if u, err := url.Parse(source.Path); err == nil {
					if _, remote, found := strings.Cut(u.Path, "/d/"); found && remote != "" {
						matches = files[canonicalEmbySource("/"+remote)]
					}
				}
			}
			for _, file := range matches {
				physicalID := file.FileId
				if scope.Root.SourceType == models.SourceTypeBaiduPan {
					// 百度账本 FileId 是历史路径，RemoteObjectId 才是稳定 fsid。
					physicalID = file.RemoteObjectId
				}
				if physicalID != "" && physicalIDs[physicalID] {
					return errors.New("媒体服务器存活来源仍使用待删除目录中的文件")
				}
				if file.RemoteDirPath == "" || file.FileName == "" {
					return errors.New("媒体服务器存活来源的记录位置不完整")
				}
				if embyVerificationPathWithin(remoteRoot, path.Join("/", file.RemoteDirPath, file.FileName)) {
					return errors.New("媒体服务器存活来源仍使用待删除目录中的文件")
				}
			}
			if sourceCodes[canonicalEmbySource(source.PickCode)] {
				// 直接子项已经提供稳定身份，无需再请求该存活来源的详情。
				return errors.New("媒体服务器存活来源仍使用待删除目录中的文件")
			}
			if len(matches) == 0 {
				read, err := embyDirectorySourceLocation(ctx, scope.Root, source)
				if err != nil {
					return errors.New("媒体服务器存活来源的远端位置无法核验，保留媒体目录")
				}
				if embyVerificationPathWithin(remoteRoot, read.path) {
					return errors.New("媒体服务器存活来源仍使用待删除目录中的文件")
				}
				sourceReads = append(sourceReads, embySourceLocationUse{read: read, source: source})
			}
		}
	}
	return verifyEmbySourceLocationReads(ctx, scope.Root, sourceReads)
}

func collectEmbyDirectoryWantedSourceKeys(sourceType models.SourceType, snapshots []EmbyItemSnapshot) map[string]struct{} {
	wanted := make(map[string]struct{})
	for _, snapshot := range snapshots {
		for _, source := range snapshot.Sources {
			if source.PickCode == "" {
				continue
			}
			wanted[canonicalEmbySource(source.PickCode)] = struct{}{}
			if sourceType == models.SourceTypeOpenList {
				if u, err := url.Parse(source.Path); err == nil {
					if _, remote, found := strings.Cut(u.Path, "/d/"); found && remote != "" {
						wanted[canonicalEmbySource("/"+remote)] = struct{}{}
					}
				}
			}
		}
	}
	return wanted
}

func embyDirectorySourceLedger(ctx context.Context, root models.EmbyFrozenFile, wanted map[string]struct{}) (map[string][]embyDirectoryLedgerEntry, error) {
	return embyDirectorySourceLedgerWithPageSize(ctx, root, wanted, embyDirectorySourceLedgerPageSize)
}

func embyDirectorySourceLedgerWithPageSize(
	ctx context.Context,
	root models.EmbyFrozenFile,
	wanted map[string]struct{},
	pageSize int,
) (map[string][]embyDirectoryLedgerEntry, error) {
	if pageSize <= 0 {
		pageSize = embyDirectorySourceLedgerPageSize
	}
	cache, _ := ctx.Value(embyDeletionVerificationKey{}).(*embyDeletionVerificationState)
	key := embyDirectoryAccount{Source: root.SourceType, ID: root.AccountID}
	var existing *embyDirectoryLedgerCache
	if cache != nil {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		if cached, ok := cache.ledger[key]; ok && cache.loaded && cached != nil {
			if cached.complete || (wanted != nil && embyLedgerCacheCoversKeys(cached.queriedKeys, wanted)) {
				return cached.entries, nil
			}
			existing = cached
		}
	}

	scanWanted := wanted
	if existing != nil && !existing.complete && scanWanted != nil {
		merged := make(map[string]struct{}, len(existing.queriedKeys)+len(scanWanted))
		for k := range existing.queriedKeys {
			merged[k] = struct{}{}
		}
		for k := range scanWanted {
			merged[k] = struct{}{}
		}
		scanWanted = merged
	}

	bySource := map[string][]embyDirectoryLedgerEntry{}
	var lastID uint
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var page []embyDirectoryLedgerEntry
		query := db.Db.WithContext(ctx).Model(&models.SyncFile{}).
			Where("source_type = ? AND account_id = ? AND id > ?", root.SourceType, root.AccountID, lastID)
		switch root.SourceType {
		case models.SourceType115:
			query = query.Select("id, file_id, v115_pick_code, remote_dir_path, file_name").Where("v115_pick_code <> ''")
		case models.SourceTypeBaiduPan:
			query = query.Select("id, file_id, remote_object_id, remote_dir_path, file_name").Where("remote_object_id <> ''")
		case models.SourceTypeOpenList:
			query = query.Select("id, file_id, remote_object_id, remote_dir_path, file_name").Where("file_id <> ''")
		default:
			query = query.Select("id, file_id, v115_pick_code, remote_object_id, remote_dir_path, file_name")
		}
		if err := query.Order("id ASC").Limit(pageSize).Find(&page).Error; err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
		for _, file := range page {
			var lookupKey string
			switch root.SourceType {
			case models.SourceType115:
				lookupKey = canonicalEmbySource(file.V115PickCode)
			case models.SourceTypeBaiduPan:
				lookupKey = canonicalEmbySource(file.RemoteObjectId)
			case models.SourceTypeOpenList:
				lookupKey = canonicalEmbySource(file.FileId)
			}
			if lookupKey == "" {
				continue
			}
			if scanWanted != nil {
				if _, needed := scanWanted[lookupKey]; !needed {
					continue
				}
			}
			bySource[lookupKey] = append(bySource[lookupKey], file)
		}
		lastID = page[len(page)-1].ID
		if len(page) < pageSize {
			break
		}
	}

	if cache != nil && cache.loaded {
		if cache.ledger == nil {
			cache.ledger = map[embyDirectoryAccount]*embyDirectoryLedgerCache{}
		}
		entry := &embyDirectoryLedgerCache{
			entries:  bySource,
			complete: scanWanted == nil,
		}
		if scanWanted != nil {
			entry.queriedKeys = make(map[string]struct{}, len(scanWanted))
			for k := range scanWanted {
				entry.queriedKeys[k] = struct{}{}
			}
		}
		cache.ledger[key] = entry
	}
	return bySource, nil
}

func embyLedgerCacheCoversKeys(cached, wanted map[string]struct{}) bool {
	for k := range wanted {
		if _, ok := cached[k]; !ok {
			return false
		}
	}
	return true
}

func embyVerificationPathWithin(root, candidate string) bool {
	relative, err := filepath.Rel(filepath.Clean(root), filepath.Clean(candidate))
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// embyOriginalPathAbsent 必须先证明挂载根仍可访问；挂载丢失不等于原文件删除。
func embyOriginalPathAbsent(root, original string, automatic bool) error {
	if !filepath.IsAbs(root) || !filepath.IsAbs(original) {
		return models.ErrEmbyDeleteUnverified
	}
	rel, err := filepath.Rel(root, original)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return models.ErrEmbyDeleteUnverified
	}
	statRoot := os.Stat
	if automatic {
		statRoot = os.Lstat
	}
	rootInfo, err := statRoot(root)
	if err != nil || !rootInfo.IsDir() {
		return errors.New("原 STRM 挂载根不可访问")
	}
	access, err := os.OpenRoot(root)
	if err != nil {
		return errors.New("原 STRM 挂载根不可访问")
	}
	defer access.Close()
	opened, err := access.Stat(".")
	if err != nil || !os.SameFile(rootInfo, opened) {
		return errors.New("原 STRM 挂载根已变化")
	}
	// Lstat 使断链也被视为仍有原件；中间符号链接不作为缺失证明。
	current := "."
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := access.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			latest, err := statRoot(root)
			if err != nil || !latest.IsDir() || !os.SameFile(rootInfo, latest) {
				return errors.New("原 STRM 挂载根已变化")
			}
			return nil
		}
		if err != nil {
			return errors.New("原 STRM 路径无法核验")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("原 STRM 路径仍存在符号链接")
		}
	}
	return fmt.Errorf("%w: 原 STRM 路径仍存在", models.ErrEmbyDeleteUnverified)
}

func embyFrozenFileSourcePath(file models.EmbyFrozenFile) string {
	switch file.SourceType {
	case models.SourceType115, models.SourceTypeBaiduPan, models.SourceTypeOpenList:
		return path.Join(file.Path, file.FileName)
	case models.SourceTypeLocal:
		return filepath.Join(file.Path, file.FileName)
	default:
		if strings.HasPrefix(file.Path, "/") {
			return path.Join(file.Path, file.FileName)
		}
		return filepath.Join(file.Path, file.FileName)
	}
}

func sameEmbySource(left, right string) bool {
	return left != "" && right != "" && canonicalEmbySource(left) == canonicalEmbySource(right)
}

func canonicalEmbySource(value string) string {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" {
		return value
	}
	u.User, u.Fragment = nil, ""
	query := url.Values{}
	for _, key := range []string{"pickcode", "pick_code"} {
		if code := u.Query().Get(key); code != "" {
			query.Set(key, code)
		}
	}
	u.RawQuery = query.Encode()
	return u.String()
}
