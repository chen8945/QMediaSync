package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

// embyProtectedOwnersError 只来自明确的新 ID/共享来源证据。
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
	embyDeletionVerificationWindow = 60 * time.Second
)

type embyDeletionVerificationKey struct{}

// embyDeletionVerificationState 只存在于一次持续持有 syncscope 的执行中，
// 复用本轮媒体服务器连接、定向缺失核验与空父容器核验结果，避免重复拉取与阻塞队列。
type embyDeletionVerificationState struct {
	mu                  sync.Mutex
	now                 func() time.Time
	completedAt         time.Time
	stamp               embyDeletionVerificationStamp
	itemID              string
	loaded              bool
	client              *embyclientrestgo.Client
	serverIDVerified    bool
	verifiedAbsentIDs   map[string]bool
	checkedEmptyParents map[string]bool
	sourceReads         map[embySourceLocationKey]*embySourceLocationRead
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
func newEmbyDeletionVerificationContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, embyDeletionVerificationKey{}, &embyDeletionVerificationState{
		now:                 time.Now,
		verifiedAbsentIDs:   map[string]bool{},
		checkedEmptyParents: map[string]bool{},
	})
}

func invalidateEmbyDeletionVerification(ctx context.Context) {
	if cache, ok := ctx.Value(embyDeletionVerificationKey{}).(*embyDeletionVerificationState); ok {
		cache.mu.Lock()
		cache.loaded = false
		cache.serverIDVerified = false
		clear(cache.verifiedAbsentIDs)
		clear(cache.checkedEmptyParents)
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

func embyDeletionVerificationStillCurrent(ctx context.Context, input models.EmbyDeletionInput) error {
	cache, _ := ctx.Value(embyDeletionVerificationKey{}).(*embyDeletionVerificationState)
	if cache == nil {
		return ctx.Err()
	}
	if !input.CleanupPolicy.AllowsJointBatch() {
		return ErrEmbyDeleteUnsupported
	}
	// 锁外读取数据库水位与配置快照，避免持 cache.mu 阻塞并发失效或查库。
	stamp, err := readEmbyDeletionVerificationStamp(ctx, input)
	if err != nil {
		cache.mu.Lock()
		cache.loaded = false
		cache.mu.Unlock()
		return err
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if !cache.loaded || cache.itemID != input.ItemID || cache.stamp != stamp || cache.now().Sub(cache.completedAt) >= embyDeletionVerificationWindow {
		cache.loaded = false
		return models.ErrEmbySnapshotStale
	}
	return ctx.Err()
}

func (s *embyDeletionVerificationState) ensureSession(ctx context.Context, input models.EmbyDeletionInput, config *models.MediaServerConfig) (*embyclientrestgo.Client, embyDeletionVerificationStamp, error) {
	stamp, err := readEmbyDeletionVerificationStamp(ctx, input)
	if err != nil {
		invalidateEmbyDeletionVerification(ctx)
		return nil, stamp, err
	}
	s.mu.Lock()
	now := s.now()
	fresh := s.serverIDVerified && s.itemID == input.ItemID && s.stamp == stamp && !s.completedAt.IsZero() && now.Sub(s.completedAt) < embyDeletionVerificationWindow
	if !fresh {
		s.loaded = false
		s.serverIDVerified = false
		s.client = nil
		clear(s.verifiedAbsentIDs)
		clear(s.checkedEmptyParents)
	}
	client := s.client
	verified := s.serverIDVerified
	s.mu.Unlock()

	if client == nil {
		client = NewClient(config)
	}
	if !verified {
		serverID, err := client.GetServerID(ctx)
		if err != nil {
			invalidateEmbyDeletionVerification(ctx)
			return nil, stamp, err
		}
		if serverID != input.ServerID {
			invalidateEmbyDeletionVerification(ctx)
			return nil, stamp, models.ErrEmbySnapshotStale
		}
		s.mu.Lock()
		s.client = client
		s.serverIDVerified = true
		s.stamp = stamp
		s.itemID = input.ItemID
		s.completedAt = s.now()
		s.mu.Unlock()
	}
	return client, stamp, nil
}

func (s *embyDeletionVerificationState) markVerified(itemID string, stamp embyDeletionVerificationStamp) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.serverIDVerified && s.itemID == itemID && s.stamp == stamp {
		s.loaded = true
	}
}

func (s *embyDeletionVerificationState) missingIDs(ids []string) []string {
	if s == nil {
		return ids
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var missing []string
	for _, id := range ids {
		if !s.verifiedAbsentIDs[id] {
			missing = append(missing, id)
		}
	}
	return missing
}

func (s *embyDeletionVerificationState) markAbsentIDs(ids []string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.verifiedAbsentIDs == nil {
		s.verifiedAbsentIDs = map[string]bool{}
	}
	for _, id := range ids {
		s.verifiedAbsentIDs[id] = true
	}
}

func (s *embyDeletionVerificationState) isParentCheckedEmpty(parentID string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkedEmptyParents[parentID]
}

func (s *embyDeletionVerificationState) markParentCheckedEmpty(parentID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.checkedEmptyParents == nil {
		s.checkedEmptyParents = map[string]bool{}
	}
	s.checkedEmptyParents[parentID] = true
}

// verifyEmbyDeletion 采用「本地索引 + 本地 STRM 残余 + 媒体服务器定向核验」替代全库拉取；
// 在发送前守卫（BeforeSend）阶段仅做纯本地时效、状态与微秒级本地 STRM 复核，绝不在网盘队列协程内发 HTTP 请求。
func verifyEmbyDeletion(ctx context.Context, input models.EmbyDeletionInput, target models.EmbyDeletionTarget) error {
	if IsEmbyDeletionFinalGuard(ctx) {
		if !input.CleanupPolicy.AllowsJointBatch() {
			return ErrEmbyDeleteUnsupported
		}
		if _, ok := ctx.Value(embyDeletionVerificationKey{}).(*embyDeletionVerificationState); !ok {
			return models.ErrEmbySnapshotStale
		}
		if err := embyDeletionVerificationStillCurrent(ctx, input); err != nil {
			return err
		}
		// 纯本地零 HTTP 复核：防止在队列等待窗口内原 STRM 或同目录本地媒体文件重现。
		matchedOwners := 0
		for _, owner := range input.Owners {
			if !slices.ContainsFunc(target.Owners, func(ref models.EmbyDeletionOwnerRef) bool {
				return ref.ItemID == owner.Item.ItemId && ref.SnapshotID == owner.Evidence.ID && ref.Generation == owner.Evidence.Generation
			}) {
				continue
			}
			matchedOwners++
			files, err := embyOwnerVerificationFiles(owner, target)
			if err != nil {
				return err
			}
			for _, file := range files {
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
		if matchedOwners == 0 {
			return models.ErrEmbyDeleteUnverified
		}
		if target.Directory != nil {
			if !input.CleanupPolicy.AllowsDirectoryContent() {
				return models.ErrEmbyDeleteUnverified
			}
			scope := *target.Directory
			if scope.Root.LocalRoot != "" && scope.LocalPath != "" {
				if err := embyLocalDirectoryNoRemainingMedia(scope.Root.LocalRoot, scope.LocalPath, scope.Root.Reference.AutoSyncPathID != 0); err != nil {
					return err
				}
			}
		}
		return ctx.Err()
	}
	config, err := models.ReadMediaLibraryConfigSnapshot(input.MediaServerType)
	if err != nil {
		invalidateEmbyDeletionVerification(ctx)
		return err
	}
	if !config.Enabled || input.ServerID == "" || input.ServerConfigKey != models.EmbyServerConfigIdentity(config) {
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

	cache, _ := ctx.Value(embyDeletionVerificationKey{}).(*embyDeletionVerificationState)
	var client *embyclientrestgo.Client
	var sessionStamp embyDeletionVerificationStamp
	if cache != nil && input.CleanupPolicy.AllowsJointBatch() {
		client, sessionStamp, err = cache.ensureSession(ctx, input, config)
		if err != nil {
			return err
		}
	} else {
		client = NewClient(config)
		serverID, err := client.GetServerID(ctx)
		if err != nil {
			return err
		}
		if serverID != input.ServerID {
			return models.ErrEmbySnapshotStale
		}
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

	toQuery := queryIDs
	if cache != nil && len(partMains) == 0 {
		toQuery = cache.missingIDs(queryIDs)
	}
	var existing []embyclientrestgo.BaseItemDtoV2
	if len(toQuery) > 0 {
		for chunk := range slices.Chunk(toQuery, 100) {
			chunkItems, queryErr := client.GetDeletionVerificationItems(ctx, strings.Join(chunk, ","))
			if queryErr != nil {
				invalidateEmbyDeletionVerification(ctx)
				return queryErr
			}
			existing = append(existing, chunkItems...)
		}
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
	// Jellyfin 删除主项后可能残留孤儿附加分段 Video；确认主项消失、原路径匹配且本地 STRM 不存在后放行。
	// 仍存活的孤儿分段 ID 不写入 verifiedAbsentIDs，避免后续同轮次误判其已消失。
	orphanPartIDs := map[string]bool{}
	for _, owner := range owners {
		mainID := partMains[owner.Item.ItemId]
		if mainID == "" || !slices.Contains(surviving, owner.Item.ItemId) ||
			slices.ContainsFunc(existing, func(item embyclientrestgo.BaseItemDtoV2) bool { return item.Id == mainID }) ||
			!slices.ContainsFunc(existing, func(item embyclientrestgo.BaseItemDtoV2) bool {
				return item.Id == owner.Item.ItemId && item.Type == "Video" && item.Path == owner.Item.Path && strings.EqualFold(filepath.Ext(item.Path), ".strm")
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
		orphanPartIDs[owner.Item.ItemId] = true
		surviving = slices.DeleteFunc(surviving, func(id string) bool { return id == owner.Item.ItemId })
	}
	if len(surviving) > 0 {
		invalidateEmbyDeletionVerification(ctx)
		return &embySurvivingItemsError{IDs: surviving}
	}
	if len(orphanPartIDs) == 0 {
		cache.markAbsentIDs(toQuery)
	} else {
		absentIDs := make([]string, 0, len(toQuery))
		for _, id := range toQuery {
			if !orphanPartIDs[id] {
				absentIDs = append(absentIDs, id)
			}
		}
		cache.markAbsentIDs(absentIDs)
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

	// 检查历史来源 JSON 完整性，防止损坏证据放行删除。
	for _, owner := range owners {
		if owner.Evidence.SourcesJSON != "" {
			var historical []models.EmbySnapshotSource
			if err := json.Unmarshal([]byte(owner.Evidence.SourcesJSON), &historical); err != nil {
				return err
			}
		}
	}

	// 检查本地索引中是否有其他存活条目共享同一物理文件或路径，替代全库拉取。
	protected, err := findEmbyLocalProtectedOwners(ctx, input, owners, filesByOwner, client, cache)
	if err != nil {
		return err
	}
	if len(protected) > 0 {
		return &embyProtectedOwnersError{IDs: protected}
	}

	// 季级元数据（如 season01-poster.jpg）检查：确认本地索引及远端媒体服务器本季均无存活成员。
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
					if !slices.Contains(seasons, scoped.ScopeItemID) {
						seasons = append(seasons, scoped.ScopeItemID)
					}
				}
			}
			if len(seasons) == 0 {
				return models.ErrEmbyDeleteUnverified
			}
			hasLiveSeason, err := hasLiveEmbySeasonItems(ctx, input, owners, seasons, client, cache)
			if err != nil {
				return err
			}
			if hasLiveSeason {
				protectedKeys = append(protectedKeys, EmbyDeletionFileKey(file))
			}
		}
		if len(protectedKeys) > 0 {
			return &EmbyDeletionTargetConflict{Keys: protectedKeys, Err: errors.New("媒体服务器本季仍有存活成员，保留季级元数据")}
		}
	}

	// 整目录目标定向核验：本地 STRM 残余检查（<1ms）+ Emby/Jellyfin 父容器实时定向子项检查（1 次 HTTP）。
	if target.Directory != nil {
		if !input.CleanupPolicy.AllowsDirectoryContent() {
			return models.ErrEmbyDeleteUnverified
		}
		if err := verifyEmbyDirectoryTargeted(ctx, input, *target.Directory, client, cache); err != nil {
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

	if cache != nil && input.CleanupPolicy.AllowsJointBatch() {
		cache.markVerified(input.ItemID, sessionStamp)
	}
	return embyDeletionVerificationStillCurrent(ctx, input)
}

// findEmbyLocalProtectedOwners 通过本地媒体库索引检查是否存在除本次删除成员外的其他存活条目
// 仍引用相同的本地路径、SyncFile 或物理网盘文件。
func findEmbyLocalProtectedOwners(
	ctx context.Context,
	input models.EmbyDeletionInput,
	owners []models.EmbyDeletionOwner,
	filesByOwner map[string][]models.EmbyFrozenFile,
	client *embyclientrestgo.Client,
	cache *embyDeletionVerificationState,
) ([]string, error) {
	if len(owners) == 0 {
		return nil, nil
	}
	if db.Db == nil {
		return nil, models.ErrEmbyDeleteUnverified
	}
	conn := db.Db.WithContext(ctx)
	ownerIDSet := make(map[string]bool, len(owners))
	inputOwnerIDSet := make(map[string]bool, len(input.Owners))
	for _, o := range input.Owners {
		inputOwnerIDSet[o.Item.ItemId] = true
	}
	// isPeerAlsoDeleted 检查同通知内其他待删成员是否已在媒体服务器消失，避免同季/同剧共享外部 STRM 互相阻断。
	peerStatus := map[string]bool{}
	isPeerAlsoDeleted := func(otherID string) (bool, error) {
		if ownerIDSet[otherID] {
			return true, nil
		}
		if !inputOwnerIDSet[otherID] {
			return false, nil
		}
		if absent, known := peerStatus[otherID]; known {
			return absent, nil
		}
		if cache != nil && len(cache.missingIDs([]string{otherID})) == 0 {
			peerStatus[otherID] = true
			return true, nil
		}
		if client == nil {
			return false, nil
		}
		items, err := client.GetDeletionVerificationItems(ctx, otherID)
		if err != nil {
			return false, err
		}
		absent := !slices.ContainsFunc(items, func(item embyclientrestgo.BaseItemDtoV2) bool { return item.Id == otherID })
		peerStatus[otherID] = absent
		if absent {
			cache.markAbsentIDs([]string{otherID})
		}
		return absent, nil
	}

	ownerPaths := make([]string, 0, len(owners))
	ownerByPath := make(map[string][]string, len(owners))
	syncFileOwners := make(map[uint][]string)
	syncFileIDs := make([]uint, 0, len(owners))
	pickCodeOwners := make(map[string][]string)
	pickCodes := make([]string, 0, len(owners))
	sourcePathOwners := make(map[string][]string)
	sourcePaths := make([]string, 0, len(owners))
	openListSuffixOwners := make(map[string][]string)
	openListSuffixes := make([]string, 0)
	addPickCode := func(code, ownerID string) {
		if code == "" {
			return
		}
		if _, seen := pickCodeOwners[code]; !seen {
			pickCodes = append(pickCodes, code)
		}
		if !slices.Contains(pickCodeOwners[code], ownerID) {
			pickCodeOwners[code] = append(pickCodeOwners[code], ownerID)
		}
	}
	addSourcePath := func(sp, ownerID string) {
		if sp == "" || sp == "/" || sp == "." {
			return
		}
		if _, seen := sourcePathOwners[sp]; !seen {
			sourcePaths = append(sourcePaths, sp)
		}
		if !slices.Contains(sourcePathOwners[sp], ownerID) {
			sourcePathOwners[sp] = append(sourcePathOwners[sp], ownerID)
		}
	}

	for _, owner := range owners {
		ownerIDSet[owner.Item.ItemId] = true
		if owner.Item.Path != "" {
			if _, seen := ownerByPath[owner.Item.Path]; !seen {
				ownerPaths = append(ownerPaths, owner.Item.Path)
			}
			ownerByPath[owner.Item.Path] = append(ownerByPath[owner.Item.Path], owner.Item.ItemId)
		}
		for _, file := range filesByOwner[owner.Item.ItemId] {
			if file.SyncFileID != 0 {
				if _, seen := syncFileOwners[file.SyncFileID]; !seen {
					syncFileIDs = append(syncFileIDs, file.SyncFileID)
				}
				syncFileOwners[file.SyncFileID] = append(syncFileOwners[file.SyncFileID], owner.Item.ItemId)
			}
			addPickCode(file.PickCode, owner.Item.ItemId)
			// 百度网盘索引 PickCode 存储 fs_id，历史冻结文件 PickCode 为空时补用物理 ID。
			if file.SourceType == models.SourceTypeBaiduPan {
				addPickCode(embyFrozenPhysicalID(file), owner.Item.ItemId)
			}
			if sp := embyFrozenFileSourcePath(file); sp != "" && sp != "/" && sp != "." {
				addSourcePath(sp, owner.Item.ItemId)
				if trimmed := strings.TrimPrefix(sp, "/"); trimmed != sp && trimmed != "" {
					addSourcePath(trimmed, owner.Item.ItemId)
				}
				if file.SourceType == models.SourceTypeOpenList {
					for _, suffix := range embyOpenListSourceSuffixes(sp) {
						if _, seen := openListSuffixOwners[suffix]; !seen {
							openListSuffixes = append(openListSuffixes, suffix)
						}
						if !slices.Contains(openListSuffixOwners[suffix], owner.Item.ItemId) {
							openListSuffixOwners[suffix] = append(openListSuffixOwners[suffix], owner.Item.ItemId)
						}
					}
				}
			}
		}
	}

	protectedSet := map[string]bool{}
	var protected []string
	markProtected := func(ids []string) {
		for _, id := range ids {
			if !protectedSet[id] {
				protectedSet[id] = true
				protected = append(protected, id)
			}
		}
	}

	// 1. 同一 Emby/Jellyfin 路径是否被其他存活条目使用
	for chunk := range slices.Chunk(ownerPaths, 200) {
		var liveItems []models.EmbyMediaItem
		if err := conn.Select("item_id", "path").
			Where("media_server_type = ? AND server_id = ? AND path IN ?", input.MediaServerType, input.ServerID, chunk).
			Find(&liveItems).Error; err != nil {
			return nil, err
		}
		for _, live := range liveItems {
			absent, err := isPeerAlsoDeleted(live.ItemId)
			if err != nil {
				return nil, err
			}
			if !absent {
				markProtected(ownerByPath[live.Path])
			}
		}
	}

	// 2. 同一 SyncFileID 是否仍被其他存活条目关联
	for chunk := range slices.Chunk(syncFileIDs, 200) {
		var links []models.EmbyMediaSyncFile
		if err := conn.Table("media_server_item_sync_files AS r").
			Select("r.item_id", "r.sync_file_id").
			Joins("JOIN media_server_items AS i ON i.media_server_type = r.media_server_type AND i.item_id = r.item_id AND i.server_id = ?", input.ServerID).
			Where("r.media_server_type = ? AND r.sync_file_id IN ?", input.MediaServerType, chunk).
			Find(&links).Error; err != nil {
			return nil, err
		}
		for _, link := range links {
			absent, err := isPeerAlsoDeleted(link.EmbyItemId)
			if err != nil {
				return nil, err
			}
			if !absent {
				markProtected(syncFileOwners[link.SyncFileId])
			}
		}
	}

	// 3. 同一 PickCode 是否被同账号/未知账号的其他存活条目使用（覆盖外部 STRM 或跨同步目录重复引用）
	resolvedSources := map[models.EmbySnapshotSource]models.EmbySnapshotSource{}
	for chunk := range slices.Chunk(pickCodes, 200) {
		var liveItems []models.EmbyMediaItem
		if err := conn.Select("item_id", "pick_code", "media_source_path").
			Where("media_server_type = ? AND server_id = ? AND pick_code IN ?", input.MediaServerType, input.ServerID, chunk).
			Find(&liveItems).Error; err != nil {
			return nil, err
		}
		for _, live := range liveItems {
			absent, err := isPeerAlsoDeleted(live.ItemId)
			if err != nil {
				return nil, err
			}
			if absent {
				continue
			}
			liveSource := models.EmbySnapshotSource{Path: live.MediaSourcePath, PickCode: live.PickCode}
			for _, ownerID := range pickCodeOwners[live.PickCode] {
				if protectedSet[ownerID] {
					continue
				}
				for _, file := range filesByOwner[ownerID] {
					if file.PickCode != live.PickCode && !(file.SourceType == models.SourceTypeBaiduPan && embyFrozenPhysicalID(file) == live.PickCode) {
						continue
					}
					different, err := embyLiveSourceDifferentAccount(ctx, liveSource, file.SourceType, file.AccountID, file.AccountIdentity, resolvedSources)
					if err != nil {
						return nil, err
					}
					if !different {
						markProtected([]string{ownerID})
						break
					}
				}
			}
		}
	}

	// 4. 同一云端/本地物理来源路径是否仍被其他存活条目引用（含无前导斜杠兼容及 OpenList /d/ URL 后缀匹配）
	for chunk := range slices.Chunk(sourcePaths, 200) {
		var liveItems []models.EmbyMediaItem
		if err := conn.Select("item_id", "pick_code", "media_source_path").
			Where("media_server_type = ? AND server_id = ? AND media_source_path IN ?", input.MediaServerType, input.ServerID, chunk).
			Find(&liveItems).Error; err != nil {
			return nil, err
		}
		for _, live := range liveItems {
			absent, err := isPeerAlsoDeleted(live.ItemId)
			if err != nil {
				return nil, err
			}
			if absent {
				continue
			}
			liveSource := models.EmbySnapshotSource{Path: live.MediaSourcePath, PickCode: live.PickCode}
			for _, ownerID := range sourcePathOwners[live.MediaSourcePath] {
				if protectedSet[ownerID] {
					continue
				}
				for _, file := range filesByOwner[ownerID] {
					sp := embyFrozenFileSourcePath(file)
					if sp != live.MediaSourcePath && strings.TrimPrefix(sp, "/") != live.MediaSourcePath {
						continue
					}
					different, err := embyLiveSourceDifferentAccount(ctx, liveSource, file.SourceType, file.AccountID, file.AccountIdentity, resolvedSources)
					if err != nil {
						return nil, err
					}
					if !different {
						markProtected([]string{ownerID})
						break
					}
				}
			}
		}
	}

	if len(openListSuffixes) > 0 {
		escape := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
		for _, suffix := range openListSuffixes {
			escaped := escape.Replace(suffix)
			var liveItems []models.EmbyMediaItem
			if err := conn.Select("item_id", "pick_code", "media_source_path").
				Where("media_server_type = ? AND server_id = ? AND (media_source_path LIKE ? ESCAPE '!' OR media_source_path LIKE ? ESCAPE '!')",
					input.MediaServerType, input.ServerID, "%"+escaped, "%"+escaped+"?%").
				Find(&liveItems).Error; err != nil {
				return nil, err
			}
			for _, live := range liveItems {
				absent, err := isPeerAlsoDeleted(live.ItemId)
				if err != nil {
					return nil, err
				}
				if absent {
					continue
				}
				liveSource := models.EmbySnapshotSource{Path: live.MediaSourcePath, PickCode: live.PickCode}
				for _, ownerID := range openListSuffixOwners[suffix] {
					if protectedSet[ownerID] {
						continue
					}
					for _, file := range filesByOwner[ownerID] {
						if file.SourceType != models.SourceTypeOpenList {
							continue
						}
						different, err := embyLiveSourceDifferentAccount(ctx, liveSource, file.SourceType, file.AccountID, file.AccountIdentity, resolvedSources)
						if err != nil {
							return nil, err
						}
						if !different {
							markProtected([]string{ownerID})
							break
						}
					}
				}
			}
		}
	}

	return protected, nil
}

func hasLiveEmbySeasonItems(
	ctx context.Context,
	input models.EmbyDeletionInput,
	owners []models.EmbyDeletionOwner,
	seasons []string,
	client *embyclientrestgo.Client,
	cache *embyDeletionVerificationState,
) (bool, error) {
	ownerIDSet := make(map[string]bool, len(owners))
	for _, owner := range owners {
		ownerIDSet[owner.Item.ItemId] = true
	}
	if db.Db != nil {
		var liveItems []models.EmbyMediaItem
		if err := db.Db.WithContext(ctx).Select("item_id").
			Where("media_server_type = ? AND server_id = ? AND season_id IN ?", input.MediaServerType, input.ServerID, seasons).
			Find(&liveItems).Error; err != nil {
			return false, err
		}
		for _, item := range liveItems {
			if !ownerIDSet[item.ItemId] {
				return true, nil
			}
		}
	}
	for _, seasonID := range seasons {
		if cache.isParentCheckedEmpty(seasonID) {
			continue
		}
		hasChildren, err := client.HasChildItemsForDeletion(ctx, seasonID)
		if err != nil {
			return false, err
		}
		if hasChildren {
			return true, nil
		}
		cache.markParentCheckedEmpty(seasonID)
	}
	return false, nil
}

// verifyEmbyDirectoryTargeted 对待删媒体目录执行两道极速防线（0 次网盘列举、0 次 Emby 全库拉取）：
// 1. 本地 STRM 目录残余检查（<1ms）：确认挂载根可读，且待删本地目录内不再有任何残余 .strm 或视频文件（拦截未入库新集/另一版本/混放季）；
// 2. 媒体服务器实时定向检查（1 次 HTTP）：Season/Series 确认父容器下已无存活子项。
func verifyEmbyDirectoryTargeted(
	ctx context.Context,
	input models.EmbyDeletionInput,
	scope models.EmbyDirectoryScope,
	client *embyclientrestgo.Client,
	cache *embyDeletionVerificationState,
) error {
	if !filepath.IsAbs(scope.LocalPath) || scope.Root.AccountID == 0 || scope.Root.SourceType == "" {
		return models.ErrEmbyIdentityAmbiguous
	}
	if err := embyLocalDirectoryNoRemainingMedia(scope.Root.LocalRoot, scope.LocalPath, scope.Root.Reference.AutoSyncPathID != 0); err != nil {
		return err
	}
	if scope.MediaType == "Season" || scope.MediaType == "Series" {
		if !cache.isParentCheckedEmpty(scope.ItemID) {
			hasChildren, err := client.HasChildItemsForDeletion(ctx, scope.ItemID)
			if err != nil {
				return err
			}
			if hasChildren {
				return errors.New("媒体服务器该剧/季下仍有存活条目，降级为按文件删除")
			}
			cache.markParentCheckedEmpty(scope.ItemID)
		}
	}
	return ctx.Err()
}

// embyLocalDirectoryNoRemainingMedia 校验本地挂载根仍可访问，且目标本地媒体目录已不存在或内部不再包含任何 .strm/视频文件。
// 这样即使 Emby 刚新增了尚未同步进本地数据库的新集、多版本或混放季，只要本地 .strm 还在就能毫秒级拦截整目录删除。
func embyLocalDirectoryNoRemainingMedia(root, targetDir string, automatic bool) error {
	if !filepath.IsAbs(root) || !filepath.IsAbs(targetDir) {
		return models.ErrEmbyDeleteUnverified
	}
	rel, err := filepath.Rel(root, targetDir)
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

	current := "."
	var targetInfo os.FileInfo
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := access.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			latest, statErr := statRoot(root)
			if statErr != nil || !latest.IsDir() || !os.SameFile(rootInfo, latest) {
				return errors.New("原 STRM 挂载根已变化")
			}
			return nil
		}
		if err != nil {
			return errors.New("本地媒体目录无法核验")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("本地媒体目录路径存在符号链接，禁止整目录删除")
		}
		targetInfo = info
	}
	if targetInfo == nil || !targetInfo.IsDir() {
		return errors.New("本地媒体目录不是有效目录，降级为按文件删除")
	}

	var foundRemaining error
	walkErr := fs.WalkDir(access.FS(), filepath.ToSlash(rel), func(entryPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			foundRemaining = errors.New("本地媒体目录内存在符号链接，降级为按文件删除")
			return fs.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		if embyVideoName(d.Name()) {
			foundRemaining = errors.New("本地媒体目录内仍存在未删除的 STRM 或视频文件，降级为按文件删除")
			return fs.SkipAll
		}
		return nil
	})
	if foundRemaining != nil {
		return foundRemaining
	}
	if walkErr != nil {
		return errors.New("本地媒体目录遍历核验失败")
	}
	latest, err := statRoot(root)
	if err != nil || !latest.IsDir() || !os.SameFile(rootInfo, latest) {
		return errors.New("原 STRM 挂载根已变化")
	}
	return nil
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

func embyOpenListSourceSuffixes(cloudPath string) []string {
	rel := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(cloudPath)), "/")
	if rel == "" || rel == "." {
		return nil
	}
	raw := "/d/" + rel
	segments := strings.Split(rel, "/")
	for i, seg := range segments {
		segments[i] = url.PathEscape(seg)
	}
	escaped := "/d/" + strings.Join(segments, "/")
	if escaped == raw {
		return []string{raw}
	}
	return []string{raw, escaped}
}
