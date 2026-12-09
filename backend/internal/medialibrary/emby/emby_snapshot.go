package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

var (
	ErrEmbySnapshotStale     = models.ErrEmbySnapshotStale
	ErrEmbyItemDeleted       = models.ErrEmbyItemDeleted
	ErrEmbyIdentityAmbiguous = models.ErrEmbyIdentityAmbiguous
)

type EmbyItemSnapshot struct {
	Item                   models.EmbyMediaItem
	Sources                []models.EmbySnapshotSource
	LibraryName            string
	MembersComplete        bool
	VersionMembershipKnown bool
	MediaDirectories       []models.EmbyMediaDirectory
	DirectoryScopes        []models.EmbyDirectoryScope
	cleanupFiles           []models.EmbyFrozenFile
	pathConfig             *models.MediaServerConfig
	frozenSources          []models.EmbySnapshotSource
	evidenceItem           *models.EmbyMediaItem
	preparedSTRMReferences map[int]EmbyPreparedSTRMReference
}

// SetPreparedSTRMReferences 设置本次快照准备阶段探测到的受管 STRM 引用结果。
func (s *EmbyItemSnapshot) SetPreparedSTRMReferences(refs map[int]EmbyPreparedSTRMReference) {
	s.preparedSTRMReferences = refs
}

// SetFrozenSources 设置本次快照准备阶段已冻结的媒体来源列表。
func (s *EmbyItemSnapshot) SetFrozenSources(sources []models.EmbySnapshotSource) {
	s.frozenSources = sources
}

type EmbyIndexToken struct {
	MediaServerType models.MediaServerType
	ServerID        string
	ConfigKey       string
	ServerConfigKey string
	Revision        int64
	// EvidenceHighWatermark 阻止早期观察采用远端读取开始后才提交的条目状态。
	EvidenceHighWatermark uint
}

// ReadEmbyConfigSnapshot 读取独立配置值，不改写供旧调用方使用的全局缓存。
func ReadEmbyConfigSnapshot() (*models.MediaServerConfig, error) {
	return models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
}

// BeginEmbyIndexRead 必须在读取条目或第一页之前调用；服务器 ID 必须来自实际服务。
func BeginEmbyIndexRead(serverID string, config *models.MediaServerConfig) (token EmbyIndexToken, err error) {
	return BeginEmbyIndexReadContext(context.Background(), serverID, config)
}

// BeginEmbyIndexReadContext 支持取消上下文地冻结索引读取版本。
func BeginEmbyIndexReadContext(ctx context.Context, serverID string, config *models.MediaServerConfig) (token EmbyIndexToken, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if config == nil {
		return token, ErrEmbyIdentityAmbiguous
	}
	if err := config.MediaServerType.Validate(); err != nil {
		return token, err
	}
	token.MediaServerType = config.MediaServerType
	if err := ctx.Err(); err != nil {
		return token, err
	}
	if strings.TrimSpace(serverID) == "" {
		return token, ErrEmbyIdentityAmbiguous
	}
	resetCursor := false
	err = db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		state, err := models.LockEmbyIndexStateTx(tx, config.MediaServerType)
		if err != nil {
			return err
		}
		if err := checkEmbyConfig(tx, config.MediaServerType, models.EmbyConfigIdentity(config)); err != nil {
			return err
		}
		key := models.EmbyConfigIdentity(config)
		if state.ServerID != serverID || state.ConfigKey != key {
			resetCursor = state.ServerID != ""
			if resetCursor {
				if err := tx.Model(&models.MediaServerConfig{}).Where("id = ? AND media_server_type = ?", config.ID, config.MediaServerType).Updates(map[string]any{"last_saved_cursor_at": 0, "last_full_sync_at": 0, "last_incremental_sync_at": 0, "last_synced_at": 0, "last_success_sync_mode": ""}).Error; err != nil {
					return err
				}
			}
			state.ServerID, state.ConfigKey, state.Revision = serverID, key, state.Revision+1
			state.ServerConfigKey = models.EmbyServerConfigIdentity(config)
			if err := tx.Save(state).Error; err != nil {
				return err
			}
		}
		var evidenceID uint
		if err := tx.Model(&models.EmbyItemEvidence{}).Select("COALESCE(MAX(id), 0)").Scan(&evidenceID).Error; err != nil {
			return err
		}
		token = EmbyIndexToken{MediaServerType: config.MediaServerType, ServerID: serverID, ConfigKey: key, ServerConfigKey: state.ServerConfigKey, Revision: state.Revision, EvidenceHighWatermark: evidenceID}
		return nil
	})
	if err != nil {
		return EmbyIndexToken{MediaServerType: config.MediaServerType}, err
	}
	if err == nil && resetCursor {
		config.LastSavedCursorAt, config.LastFullSyncAt, config.LastIncrementalSyncAt, config.LastSyncedAt = 0, 0, 0, 0
		config.LastSuccessSyncMode = ""
	}
	return token, err
}

func checkEmbyConfig(tx *gorm.DB, kind models.MediaServerType, key string) error {
	_, err := checkEmbyConfigLoaded(tx, kind, key)
	return err
}

func checkEmbyConfigLoaded(tx *gorm.DB, kind models.MediaServerType, key string) (*models.MediaServerConfig, error) {
	config, err := models.ReadMediaLibraryConfigTx(tx.Clauses(clause.Locking{Strength: "SHARE"}), kind)
	if err != nil {
		return nil, err
	}
	if !config.Enabled || !config.SyncEnabled || models.EmbyConfigIdentity(config) != key {
		return nil, ErrEmbySnapshotStale
	}
	return config, nil
}

func checkEmbyToken(tx *gorm.DB, token EmbyIndexToken) error {
	state, err := models.LockEmbyIndexStateTx(tx, token.MediaServerType)
	if err != nil {
		return err
	}
	_, err = checkEmbyTokenWithState(tx, state, token)
	return err
}

func checkEmbyTokenWithState(tx *gorm.DB, state *models.EmbyIndexState, token EmbyIndexToken) (*models.MediaServerConfig, error) {
	if state == nil || state.ServerID != token.ServerID || state.ConfigKey != token.ConfigKey || state.ServerConfigKey != token.ServerConfigKey || state.Revision != token.Revision {
		return nil, ErrEmbySnapshotStale
	}
	return checkEmbyConfigLoaded(tx, token.MediaServerType, token.ConfigKey)
}

// RegisterEmbyDeletionTx 在收件事务内登记删除屏障；调用方必须同时保存事件且禁止网络调用。
func RegisterEmbyDeletionTx(tx *gorm.DB, kind models.MediaServerType, serverID string, itemIDs []string) (int64, error) {
	state, err := models.LockEmbyIndexStateTx(tx, kind)
	if err != nil {
		return 0, err
	}
	return registerEmbyDeletionLockedTx(tx, state, kind, serverID, itemIDs)
}

func registerEmbyDeletionLockedTx(tx *gorm.DB, state *models.EmbyIndexState, kind models.MediaServerType, serverID string, itemIDs []string) (int64, error) {
	if serverID == "" || state == nil || serverID != state.ServerID {
		return 0, ErrEmbyIdentityAmbiguous
	}
	seen := make(map[string]struct{}, len(itemIDs))
	records := make([]models.EmbyItemState, 0, len(itemIDs))
	nextRevision := state.Revision + 1
	for _, id := range itemIDs {
		if _, err := models.ParseMediaLibraryItemID(kind, id); err != nil {
			return 0, err
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		records = append(records, models.EmbyItemState{MediaServerType: kind, ServerID: serverID, ItemID: id, Deleted: true, Revision: nextRevision})
	}
	state.Revision = nextRevision
	if err := tx.Save(state).Error; err != nil {
		return 0, err
	}
	if len(records) > 0 {
		onConflict := clause.OnConflict{
			Columns:   []clause.Column{{Name: "media_server_type"}, {Name: "server_id"}, {Name: "item_id"}},
			DoUpdates: clause.Assignments(map[string]any{"deleted": true, "revision": state.Revision}),
		}
		if err := tx.Clauses(onConflict).CreateInBatches(&records, 100).Error; err != nil {
			return 0, err
		}
	}
	return state.Revision, nil
}

// AdmitEmbyItemGenerationTx 只允许核验后的调用方释放对应屏障；每次释放仍递增全局版本。
// expectedRevision 防止旧任务释放较新删除；存活原对象可复用代际，新身份由下一快照递增。
func AdmitEmbyItemGenerationTx(tx *gorm.DB, kind models.MediaServerType, serverID, itemID string, expectedRevision int64) error {
	state, err := models.LockEmbyIndexStateTx(tx, kind)
	if err != nil {
		return err
	}
	return admitEmbyItemGenerationLockedTx(tx, state, kind, serverID, itemID, expectedRevision, true)
}

func admitEmbyItemGenerationLockedTx(tx *gorm.DB, state *models.EmbyIndexState, kind models.MediaServerType, serverID, itemID string, expectedRevision int64, advanceRevision bool) error {
	if state == nil || state.ServerID != serverID {
		return ErrEmbySnapshotStale
	}
	result := tx.Model(&models.EmbyItemState{}).Where("media_server_type = ? AND server_id = ? AND item_id = ? AND revision = ? AND deleted = ?", kind, serverID, itemID, expectedRevision, true).Update("deleted", false)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrEmbySnapshotStale
	}
	if !advanceRevision {
		return nil
	}
	return tx.Model(state).UpdateColumn("revision", gorm.Expr("revision + 1")).Error
}

// ApplyEmbySnapshots 原子保存主项、版本和分段，所有依赖错误均回滚关联替换。
func ApplyEmbySnapshots(token EmbyIndexToken, snapshots []EmbyItemSnapshot) error {
	return ApplyEmbySnapshotsContext(context.Background(), token, snapshots)
}

// ApplyEmbySnapshotsContext 允许并行执行器取消等待连接或锁，并收齐真实提交结果。
func ApplyEmbySnapshotsContext(ctx context.Context, token EmbyIndexToken, snapshots []EmbyItemSnapshot) error {
	return ApplyEmbySnapshotGroupsContext(ctx, token, [][]EmbyItemSnapshot{snapshots}, false)
}

// ApplyEmbySnapshotGroupsContext 在有界事务内提交多个独立物理组，组内成员完整性分别判断。
func ApplyEmbySnapshotGroupsContext(ctx context.Context, token EmbyIndexToken, groups [][]EmbyItemSnapshot, forceExclusive bool) error {
	if len(groups) > 4 {
		return errors.New("媒体服务器批事务最多提交四个物理组")
	}
	exclusive := forceExclusive
	var snapshots []EmbyItemSnapshot
	for _, group := range groups {
		if len(group) != 1 {
			exclusive = true
		}
		for _, snapshot := range group {
			if snapshot.Item.PartOfItemID != "" || snapshot.Item.VersionOfItemID != "" {
				exclusive = true
			}
		}
		snapshots = append(snapshots, group...)
	}
	apply := func(exclusive bool) error {
		return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			config, err := lockEmbyApplyGuard(tx, token, exclusive)
			if err != nil {
				return err
			}
			if err := lockEmbyApplyItems(tx, token.MediaServerType, snapshots); err != nil {
				return err
			}
			cache := newEmbyApplyCache(config)
			tx = tx.Set(embyApplyCacheKey, cache).Session(&gorm.Session{})
			if err := loadEmbyApplyItems(tx, token, snapshots, cache); err != nil {
				return err
			}
			if tx.Dialector.Name() == "postgres" && !exclusive {
				for _, item := range cache.media {
					if item.PartOfItemID != "" || item.VersionOfItemID != "" {
						return errEmbyApplyNeedsExclusive
					}
				}
			}
			if err := loadEmbyApplySources(tx, snapshots, cache); err != nil {
				return err
			}
			applied := make([]EmbyItemSnapshot, 0, len(snapshots))
			for _, group := range groups {
				if err := applyEmbySnapshotGroupTx(tx, token, group, cache); err != nil {
					return err
				}
				applied = append(applied, group...)
			}
			for _, validate := range cache.validations {
				if err := validate(); err != nil {
					return err
				}
			}
			return saveEmbyApplyLibraryRelations(tx, applied, cache)
		})
	}
	err := apply(exclusive)
	if errors.Is(err, errEmbyApplyNeedsExclusive) {
		return apply(true)
	}
	return err
}

func applyEmbySnapshotGroupTx(tx *gorm.DB, token EmbyIndexToken, snapshots []EmbyItemSnapshot, cache *embyApplyCache) error {
	expectedMembers := map[string]map[string]bool{}
	for _, snapshot := range snapshots {
		for field, parent := range map[string]string{"part_of_item_id": snapshot.Item.PartOfItemID, "version_of_item_id": snapshot.Item.VersionOfItemID} {
			key := field + "\x00" + parent
			if expectedMembers[key] == nil {
				expectedMembers[key] = map[string]bool{}
			}
			expectedMembers[key][snapshot.Item.ItemId] = true
		}
	}
	for i := range snapshots {
		if err := applyEmbySnapshot(tx, token, &snapshots[i]); err != nil {
			return err
		}
	}
	// 各物理组分别解除消失成员，共用缓存始终随本事务写入更新。
	memberIDs := make([]string, 0, len(cache.media))
	for id := range cache.media {
		memberIDs = append(memberIDs, id)
	}
	slices.Sort(memberIDs)
	for _, snapshot := range snapshots {
		if !snapshot.MembersComplete {
			continue
		}
		for _, field := range []string{"part_of_item_id", "version_of_item_id"} {
			for _, id := range memberIDs {
				member := cache.media[id]
				parent := member.PartOfItemID
				if field == "version_of_item_id" {
					parent = member.VersionOfItemID
				}
				if member.ServerId != token.ServerID || parent != snapshot.Item.ItemId || expectedMembers[field+"\x00"+snapshot.Item.ItemId][member.ItemId] {
					continue
				}
				if err := detachEmbyMembership(tx, token, member, field); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// detachEmbyMembership 只修改旧快照的成员边，不从当前账本制造一次新的远端观察。
func detachEmbyMembership(tx *gorm.DB, token EmbyIndexToken, member models.EmbyMediaItem, field string) error {
	previousSnapshotID := member.SnapshotID
	var state models.EmbyItemState
	if err := tx.Where("media_server_type = ? AND server_id = ? AND item_id = ?", token.MediaServerType, token.ServerID, member.ItemId).First(&state).Error; err != nil {
		return err
	}
	if state.Deleted {
		// 父项的完整当前响应只更新搜索索引中的成员边。未完成删除仍引用旧证据，
		// 不改其状态/快照/关联，也不把没有重新读取的成员当成存活对象准入。
		if state.SnapshotID != member.SnapshotID || state.Generation != member.Generation {
			return nil
		}
		if err := tx.Model(&models.EmbyMediaItem{}).Where("id = ? AND server_id = ? AND item_id = ? AND snapshot_id = ? AND generation = ?", member.ID, token.ServerID, member.ItemId, member.SnapshotID, member.Generation).Update(field, "").Error; err != nil {
			return err
		}
		if cache := embyApplyCacheFrom(tx); cache != nil {
			if field == "part_of_item_id" {
				member.PartOfItemID = ""
			} else {
				member.VersionOfItemID = ""
			}
			cache.media[member.ItemId] = member
		}
		return nil
	}
	var evidence models.EmbyItemEvidence
	if err := tx.First(&evidence, member.SnapshotID).Error; err != nil {
		return err
	}
	if _, err := DecodeEmbyMetadata(evidence.SidecarsJSON); err != nil {
		return err
	}
	var frozenItem models.EmbyMediaItem
	if err := json.Unmarshal([]byte(evidence.ItemJSON), &frozenItem); err != nil {
		return err
	}
	if field == "part_of_item_id" {
		frozenItem.PartOfItemID = ""
	} else {
		frozenItem.VersionOfItemID = ""
	}
	evidence.ID = 0 // 保留原观察时间与 FilesJSON；这次没有重新读取 Emby 或网盘身份。
	evidence.ItemJSON = models.EmbyJSON(frozenItem)
	evidence.EvidenceKey = models.EmbyDigest([]string{evidence.ConfigKey, evidence.ItemJSON, evidence.SourcesJSON, evidence.FilesJSON, evidence.SidecarsJSON})
	if err := tx.Create(&evidence).Error; err != nil {
		return err
	}
	if err := tx.Model(&models.EmbyMediaItem{}).Where("id = ?", member.ID).Updates(map[string]any{field: "", "snapshot_id": evidence.ID}).Error; err != nil {
		return err
	}
	if err := tx.Model(&models.EmbyMediaSyncFile{}).Where("media_server_type = ? AND item_id = ? AND snapshot_id = ?", token.MediaServerType, member.ItemId, member.SnapshotID).Update("snapshot_id", evidence.ID).Error; err != nil {
		return err
	}
	if err := tx.Model(&state).Updates(map[string]any{"evidence_id": evidence.ID, "revision": token.Revision}).Error; err != nil {
		return err
	}
	state.SnapshotID = evidence.ID
	if cache := embyApplyCacheFrom(tx); cache != nil {
		member.SnapshotID = evidence.ID
		if field == "part_of_item_id" {
			member.PartOfItemID = ""
		} else {
			member.VersionOfItemID = ""
		}
		cache.media[member.ItemId], cache.states[member.ItemId], cache.evidence[evidence.ID] = member, state, evidence
		delete(cache.memberships, member.ItemId)
		for i := range cache.links[member.ItemId] {
			if cache.links[member.ItemId][i].SnapshotID == previousSnapshotID {
				cache.links[member.ItemId][i].SnapshotID = evidence.ID
			}
		}
	}
	return models.SaveEmbyItemMembershipTx(tx, state, evidence)
}

func applyEmbySnapshot(tx *gorm.DB, token EmbyIndexToken, snapshot *EmbyItemSnapshot) error {
	item := &snapshot.Item
	id, err := models.ParseEmbySnapshotItemID(item.ItemId)
	if err != nil {
		return err
	}
	item.ItemIdInt, item.ServerId, item.MediaServerType = id, token.ServerID, token.MediaServerType
	cache := embyApplyCacheFrom(tx)
	state := cache.states[item.ItemId]
	previousState := state
	if state.Deleted {
		return fmt.Errorf("%w: %s", ErrEmbyItemDeleted, item.ItemId)
	}
	evidence, files, err := buildEmbySnapshotEvidence(tx, token, snapshot, &state)
	if err != nil {
		return err
	}
	previous := cache.evidence[state.SnapshotID]
	if previous.EvidenceKey == evidence.EvidenceKey {
		evidence.ID = previous.ID
	} else if err := tx.Create(&evidence).Error; err != nil {
		return err
	}
	item.SnapshotID = evidence.ID
	if err := applyEmbyProjection(tx, item, cache.media[item.ItemId]); err != nil {
		return err
	}
	cache.media[item.ItemId] = *item
	if err := replaceEmbyLinks(tx, item, files, cache); err != nil {
		return err
	}
	state.IdentityKey, state.SnapshotID, state.Revision = evidence.IdentityKey, evidence.ID, token.Revision
	if state.ID == 0 {
		if err := tx.Create(&state).Error; err != nil {
			return err
		}
	} else if previousState.Generation != state.Generation || previousState.SnapshotID != state.SnapshotID || previousState.IdentityKey != state.IdentityKey || previousState.Revision != state.Revision || previousState.Deleted != state.Deleted {
		if err := tx.Model(&state).Select("generation", "evidence_id", "identity_key", "revision", "deleted").Updates(&state).Error; err != nil {
			return err
		}
	}
	cache.states[item.ItemId], cache.evidence[evidence.ID] = state, evidence
	return saveEmbyApplyMembership(tx, state, evidence, snapshot.evidenceItem)
}

func buildEmbySnapshotEvidence(tx *gorm.DB, token EmbyIndexToken, snapshot *EmbyItemSnapshot, state *models.EmbyItemState) (models.EmbyItemEvidence, []models.EmbyFrozenFile, error) {
	item := &snapshot.Item
	cache := embyApplyCacheFrom(tx)
	var config *models.MediaServerConfig
	if cache != nil {
		config = cache.config
	} else {
		var err error
		config, err = models.ReadMediaLibraryConfigTx(tx, token.MediaServerType)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return models.EmbyItemEvidence{}, nil, err
		}
	}
	snapshot.pathConfig = config
	files, err := resolveEmbySnapshotFiles(tx, *snapshot)
	if err != nil {
		return models.EmbyItemEvidence{}, nil, err
	}
	if snapshot.cleanupFiles != nil && !slices.Equal(files, snapshot.cleanupFiles) &&
		(slices.ContainsFunc(files, hasEmbyAutoSTRMReference) || slices.ContainsFunc(snapshot.cleanupFiles, hasEmbyAutoSTRMReference)) {
		return models.EmbyItemEvidence{}, nil, ErrEmbySnapshotStale
	}
	safeSources, err := freezeEmbySnapshotSources(tx, *snapshot, files)
	if err != nil {
		return models.EmbyItemEvidence{}, nil, err
	}
	snapshot.frozenSources = safeSources
	identityKey := embySnapshotIdentity(*item, files, safeSources)
	if state.ID != 0 && state.IdentityKey == identityKey {
		var current models.EmbyMediaItem
		if cache != nil {
			current = cache.media[item.ItemId]
			if current.ServerId != token.ServerID {
				current = models.EmbyMediaItem{}
			}
		} else {
			err := tx.Where("media_server_type = ? AND item_id = ? AND server_id = ?", token.MediaServerType, item.ItemId, token.ServerID).First(&current).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return models.EmbyItemEvidence{}, nil, err
			}
		}
		if item.PartOfItemID == "" {
			item.PartOfItemID = current.PartOfItemID
		}
		if item.VersionOfItemID == "" && !snapshot.VersionMembershipKnown {
			item.VersionOfItemID = current.VersionOfItemID
		}
	}

	if state.ID == 0 {
		*state = models.EmbyItemState{MediaServerType: token.MediaServerType, ServerID: token.ServerID, ItemID: item.ItemId}
	}
	if state.IdentityKey != identityKey {
		state.Generation++
	}
	item.Generation = state.Generation
	item.SnapshotID = 0
	stableItem := *item
	stableItem.BaseModel, stableItem.LastSeenSyncRun, stableItem.LastSeenAt = models.BaseModel{}, "", 0
	stableItem.Path = models.SanitizeEmbyEvidencePath(stableItem.Path)
	stableItem.MediaSourcePath = models.SanitizeEmbyEvidencePath(stableItem.MediaSourcePath)
	stableItem.PickCode = models.SanitizeEmbyEvidencePath(stableItem.PickCode)
	for i := range safeSources {
		safeSources[i].Path = models.SanitizeEmbyEvidencePath(safeSources[i].Path)
		safeSources[i].PickCode = models.SanitizeEmbyEvidencePath(safeSources[i].PickCode)
	}
	evidence := models.EmbyItemEvidence{
		MediaServerType: token.MediaServerType,
		ServerID:        token.ServerID,
		ConfigKey:       token.ConfigKey,
		ServerConfigKey: token.ServerConfigKey,
		ItemID:          item.ItemId,
		Generation:      state.Generation,
		IdentityKey:     identityKey,
		ItemJSON:        models.EmbyJSON(stableItem),
		SourcesJSON:     models.EmbyJSON(safeSources),
		FilesJSON:       models.EmbyJSON(files),
	}
	sidecars, err := freezeEmbySnapshotSidecars(tx, files)
	if err != nil {
		return models.EmbyItemEvidence{}, nil, err
	}
	metadata := models.EmbyMetadataEnvelope{Version: 2, ExclusiveFiles: sidecars, ScopedFiles: []models.EmbyScopedFile{}, DirectoryScopes: []models.EmbyDirectoryScope{}, MediaDirectories: append([]models.EmbyMediaDirectory(nil), snapshot.MediaDirectories...)}
	// 目录观察在 SQL 事务外完成；账本身份变化不能把旧读取绑定到新文件。
	if slices.Equal(files, snapshot.cleanupFiles) {
		scopes, err := ValidateEmbyDirectoryScopesTx(tx, files, snapshot.DirectoryScopes, *snapshot)
		if err != nil {
			return models.EmbyItemEvidence{}, nil, err
		}
		for _, scope := range scopes {
			if validEmbyDirectoryScope(scope) {
				metadata.DirectoryScopes = append(metadata.DirectoryScopes, scope)
			}
		}
	}
	metadata.ScopedFiles, err = freezeEmbyScopedMetadata(tx, *snapshot, metadata.DirectoryScopes)
	if err != nil {
		return models.EmbyItemEvidence{}, nil, err
	}
	evidence.SidecarsJSON = models.EmbyJSON(metadata)
	evidence.EvidenceKey = models.EmbyDigest([]string{evidence.ConfigKey, evidence.ItemJSON, evidence.SourcesJSON, evidence.FilesJSON, evidence.SidecarsJSON})
	if err := checkEmbyWebhookSize(evidence); err != nil {
		return models.EmbyItemEvidence{}, nil, err
	}
	snapshot.evidenceItem = nil
	if tx.Dialector.Name() == "sqlite" {
		// 成员投影复用编码前的同一份证据；持久证据仍按原 JSON 格式保存。
		snapshot.evidenceItem = &stableItem
	}
	return evidence, files, nil
}

func resolveEmbySnapshotFiles(tx *gorm.DB, snapshot EmbyItemSnapshot) ([]models.EmbyFrozenFile, error) {
	files := []models.EmbyFrozenFile{}
	seen := map[uint]bool{}
	config := snapshot.pathConfig
	loadReference := func() (models.EmbySTRMReference, error) {
		if config == nil {
			kind := snapshot.Item.MediaServerType
			if kind == "" {
				kind = models.MediaServerEmby
			}
			loaded, err := models.ReadMediaLibraryConfigTx(tx, kind)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return models.EmbySTRMReference{}, err
			}
			if loaded == nil {
				loaded = &models.MediaServerConfig{MediaServerType: kind}
			}
			config = loaded
		}
		return ResolveEmbySTRMReference(config, snapshot.Item.Path), nil
	}
	for _, source := range snapshot.Sources {
		if source.ItemID != "" && source.ItemID != snapshot.Item.ItemId {
			return nil, ErrEmbyIdentityAmbiguous
		}
		var candidates []models.SyncFile
		cache := embyApplyCacheFrom(tx)
		sourceType, userID, _, recognized := embySourceAccountHint(source)
		isOpenListURL := !recognized && strings.Contains(source.Path, "/d/")
		if isOpenListURL {
			// OpenList 的签名会变化且不再占用 v115_pick_code，已确定账号后复用稳定路径账本。
			resolved, err := resolveEmbySourceIdentity(tx, source)
			if err != nil {
				return nil, err
			}
			if resolved.SourceType == models.SourceTypeOpenList && resolved.AccountID != 0 && resolved.ObjectID != "" {
				query := tx.Model(&models.SyncFile{}).Where("source_type = ? AND account_id = ? AND file_id = ?", resolved.SourceType, resolved.AccountID, resolved.ObjectID)
				candidates, err = embyApplyFileCandidates(tx, "source:"+models.EmbyJSON(source), query.Order("id"))
				if err != nil {
					return nil, err
				}
			}
		} else if source.PickCode != "" {
			var cached []models.SyncFile
			var loaded bool
			if cache != nil {
				cached, loaded = cache.picks[source.PickCode]
			}
			if loaded {
				cache.pickUses[source.PickCode]++
				candidates = append([]models.SyncFile(nil), cached...)
				if recognized {
					candidates = slices.DeleteFunc(candidates, func(candidate models.SyncFile) bool {
						account := cache.accounts[candidate.AccountId]
						return candidate.SourceType != sourceType || account.SourceType != sourceType || account.UserId != userID
					})
				}
			} else {
				query := tx.Model(&models.SyncFile{})
				if recognized {
					// 明确的账号声明可以消除同码跨账号歧义；未知路由仍保留旧版唯一绑定。
					accounts := tx.Model(&models.Account{}).Select("id").Where("source_type = ? AND provider_user_id = ?", sourceType, userID)
					switch sourceType {
					case models.SourceTypeBaiduPan:
						query = query.Where("source_type = ? AND remote_object_id = ? AND account_id IN (?)", models.SourceTypeBaiduPan, source.PickCode, accounts)
					default:
						query = query.Where("source_type = ? AND v115_pick_code = ? AND account_id IN (?)", sourceType, source.PickCode, accounts)
					}
				} else {
					query = query.Where("(source_type = ? AND v115_pick_code = ?) OR (source_type = ? AND remote_object_id = ?)", models.SourceType115, source.PickCode, models.SourceTypeBaiduPan, source.PickCode)
				}
				var err error
				candidates, err = embyApplyFileCandidates(tx, "source:"+models.EmbyJSON(source), query.Order("id"))
				if err != nil {
					return nil, err
				}
			}
		} else {
			resolved, err := resolveEmbySourceIdentity(tx, source)
			if err != nil {
				return nil, err
			}
			if resolved.ObjectKind != "local_path" && (resolved.ObjectKind != "openlist_path" || resolved.AccountID == 0) {
				continue
			}
			query := tx.Model(&models.SyncFile{}).Where("source_type = ? AND file_id = ?", resolved.SourceType, resolved.ObjectID)
			if resolved.AccountID != 0 {
				query = query.Where("account_id = ?", resolved.AccountID)
			}
			candidates, err = embyApplyFileCandidates(tx, "source:"+models.EmbyJSON(source), query.Order("id"))
			if err != nil {
				return nil, err
			}
		}
		if len(candidates) > 1 {
			reference, err := loadReference()
			if err != nil {
				return nil, err
			}
			if reference.SyncPathID != 0 {
				candidates = slices.DeleteFunc(candidates, func(candidate models.SyncFile) bool { return candidate.SyncPathId != reference.SyncPathID })
				if len(candidates) == 0 {
					return nil, ErrEmbyIdentityAmbiguous
				}
			}
		}
		if len(candidates) > 1 && snapshot.Item.Path != "" {
			reference, err := loadReference()
			if err != nil {
				return nil, err
			}
			exact := []models.SyncFile{}
			for _, candidate := range candidates {
				if embyLocalFilePathsMatch(candidate.LocalFilePath, snapshot.Item.Path) || reference.LocalPath != "" && embyLocalFilePathsMatch(candidate.LocalFilePath, reference.LocalPath) {
					exact = append(exact, candidate)
				}
			}
			candidates = exact
			if len(candidates) == 0 {
				return nil, ErrEmbyIdentityAmbiguous
			}
		}
		if len(candidates) > 1 {
			return nil, ErrEmbyIdentityAmbiguous
		}
		if len(candidates) == 0 {
			continue
		}
		file := candidates[0]
		if seen[file.ID] {
			continue
		}
		seen[file.ID] = true
		_, err := loadReference()
		if err != nil {
			return nil, err
		}
		frozen, err := freezeEmbyFile(tx, file, source.ID, snapshot.Item.Path, config)
		if err != nil {
			return nil, err
		}
		files = append(files, frozen)
	}
	return files, nil
}

// syncFileFrozenHashes 将 v75 SyncFile 拆位后的对象 ID 与哈希映射回 EmbyFrozenFile 兼容字段。
func syncFileFrozenHashes(file models.SyncFile) (sha1, openlistObjectID, openlistSHA1, openlistMD5 string) {
	switch file.SourceType {
	case models.SourceTypeOpenList:
		return "", file.RemoteObjectId, file.ContentSHA1, file.ContentMD5
	case models.SourceTypeBaiduPan:
		hash := file.ContentMD5
		if hash == "" {
			hash = file.ContentSHA1
		}
		return hash, "", "", ""
	default:
		return file.ContentSHA1, "", "", ""
	}
}

func embyFrozenFileFromSyncFile(file models.SyncFile, accountIdentity, sourceID string) models.EmbyFrozenFile {
	sha1, openlistObjectID, openlistSHA1, openlistMD5 := syncFileFrozenHashes(file)
	return models.EmbyFrozenFile{
		SyncFileID:       file.ID,
		SyncPathID:       file.SyncPathId,
		SourceType:       file.SourceType,
		AccountID:        file.AccountId,
		AccountIdentity:  accountIdentity,
		FileID:           file.FileId,
		ParentID:         file.ParentId,
		FileName:         file.FileName,
		Path:             file.RemoteDirPath,
		LocalFilePath:    file.LocalFilePath,
		PickCode:         models.SanitizeEmbyEvidencePath(models.SyncFileLookupKey(file)),
		OpenlistObjectID: openlistObjectID,
		OpenlistSHA1:     openlistSHA1,
		OpenlistMD5:      openlistMD5,
		SHA1:             sha1,
		FileSize:         file.FileSize,
		MTime:            file.ModifiedAt,
		FileCreatedAt:    file.CreatedAt,
		SourceID:         sourceID,
	}
}

// FreezeEmbyFile 结合同步根目录与账号主体冻结单个 SyncFile 的删除前证据。
func FreezeEmbyFile(tx *gorm.DB, file models.SyncFile, sourceID, itemPath string, configs ...*models.MediaServerConfig) (models.EmbyFrozenFile, error) {
	return freezeEmbyFile(tx, file, sourceID, itemPath, configs...)
}

func freezeEmbyFile(tx *gorm.DB, file models.SyncFile, sourceID, itemPath string, configs ...*models.MediaServerConfig) (models.EmbyFrozenFile, error) {
	frozen := embyFrozenFileFromSyncFile(file, "", sourceID)
	root, rootErr := loadEmbyApplyRoot(tx, file.SyncPathId)
	if err := rootErr; errors.Is(err, gorm.ErrRecordNotFound) {
		frozen.Reason = "missing_sync_root"
		return frozen, nil
	} else if err != nil {
		return frozen, err
	}
	frozen.LocalRoot, frozen.RemoteRoot, frozen.RootFileID = root.GetFullLocalPath(), root.RemotePath, root.BaseCid
	if root.AccountId != file.AccountId || root.SourceType != file.SourceType || !models.EmbyPathWithin(frozen.LocalRoot, file.LocalFilePath) || !models.EmbyRemotePathWithin(file.SourceType, root.RemotePath, file.RemoteDirPath) {
		frozen.Reason = "sync_scope_mismatch"
	}
	if itemPath == "" {
		frozen.Reason = "physical_path_unverified"
	}
	account, accountErr := loadEmbyApplyAccount(tx, file.AccountId)
	if err := accountErr; errors.Is(err, gorm.ErrRecordNotFound) {
		frozen.Reason = "missing_account"
		return frozen, nil
	} else if err != nil {
		return frozen, err
	}
	frozen.AccountIdentity = models.EmbyAccountIdentity(account)
	if account.SourceType != file.SourceType || frozen.AccountIdentity == "" {
		frozen.Reason = "account_identity_unverified"
	}
	if file.FileId == "" {
		frozen.Reason = "missing_file_identity"
	}
	if file.ContentSHA1 == "" && file.ContentMD5 == "" && file.ModifiedAt == 0 {
		frozen.Reason = "missing_file_generation"
	}
	var config *models.MediaServerConfig
	if len(configs) != 0 {
		config = configs[0]
	}
	if itemPath != "" && (itemPath != file.LocalFilePath || config != nil) {
		if config == nil {
			loaded, err := models.ReadMediaLibraryConfigTx(tx, models.MediaServerEmby)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return frozen, err
			}
			if loaded == nil {
				loaded = &models.MediaServerConfig{MediaServerType: models.MediaServerEmby}
			}
			config = loaded
		}
		reference := ResolveEmbySTRMReference(config, itemPath)
		if reference.LocalRoot == "" && reference.Reason == "" && itemPath != file.LocalFilePath && frozen.Reason == "" {
			reference = embyAutoSTRMReference(itemPath, file.LocalFilePath, root, frozen.AccountIdentity)
			if reference.AutoSyncPathID != 0 {
				reference.SyncPathID = root.ID
			}
		}
		// 相同路径且没有显式映射时保留旧格式，不制造无变化的新代际。
		if reference.LocalRoot != "" || reference.Reason != "" || itemPath != file.LocalFilePath {
			frozen.Reference = reference
		}
	}
	return frozen, nil
}

func hasEmbyAutoSTRMReference(file models.EmbyFrozenFile) bool {
	return file.Reference.AutoSyncPathID != 0
}

// CleanupEmbyLibrarySnapshot 清理当前索引但保留不可变证据；失败或删除交错禁止清理。
func CleanupEmbyLibrarySnapshot(token EmbyIndexToken, libraryID, syncRunID string) error {
	return CleanupEmbyLibrarySnapshotContext(context.Background(), token, libraryID, syncRunID)
}

// CleanupEmbyLibrarySnapshotContext 支持取消上下文地清理本轮未出现的媒体库索引。
func CleanupEmbyLibrarySnapshotContext(ctx context.Context, token EmbyIndexToken, libraryID, syncRunID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if libraryID == "" || syncRunID == "" {
		return errors.New("媒体服务器清理缺少媒体库或批次")
	}
	return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := checkEmbyToken(tx, token); err != nil {
			return err
		}
		var ids []uint
		if err := tx.Model(&models.EmbyMediaItem{}).Where("media_server_type = ?", token.MediaServerType).
			Where("library_id = ? AND (last_seen_sync_run IS NULL OR last_seen_sync_run != ?)", libraryID, syncRunID).
			Pluck("id", &ids).Error; err != nil {
			return err
		}
		// 本地主键固定本事务的清理范围，避免传入成批 GUID 或重新计算范围。
		batchSize := 1000
		if tx.Dialector.Name() == "postgres" {
			batchSize = 20000
		}
		for batch := range slices.Chunk(ids, batchSize) {
			items := tx.Model(&models.EmbyMediaItem{}).Select("item_id").Where("id IN ?", batch)
			if err := tx.Where("media_server_type = ? AND item_id IN (?)", token.MediaServerType, items).Delete(&models.EmbyMediaSyncFile{}).Error; err != nil {
				return err
			}
			if err := tx.Where("id IN ?", batch).Delete(&models.EmbyMediaItem{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// FinishEmbyIndexSyncRun 将成功水位和版本校验放入同一事务，空扫描也不能绕过屏障。
func FinishEmbyIndexSyncRun(token EmbyIndexToken, mode string, processed, finishedAt, cursorAt int64, runErr error) error {
	if err := token.MediaServerType.Validate(); err != nil {
		return err
	}
	var validationErr error
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		if runErr == nil {
			validationErr = checkEmbyToken(tx, token)
			if validationErr != nil {
				runErr = validationErr
			}
		}
		return finishEmbyIndexSyncRunLockedTx(tx, token.MediaServerType, mode, processed, finishedAt, cursorAt, runErr)
	})
	return errors.Join(validationErr, err)
}

func finishEmbyIndexSyncRunLockedTx(tx *gorm.DB, kind models.MediaServerType, mode string, processed, finishedAt, cursorAt int64, runErr error) error {
	updates := map[string]any{"is_running": false, "sync_mode": models.EmbySyncModeIdle, "started_at": 0, "last_processed_count": processed, "last_error": ""}
	if runErr != nil {
		updates["last_error"] = models.RedactEmbySnapshotError(runErr.Error())
	} else {
		updates["last_synced_at"] = finishedAt
		updates["last_success_sync_mode"] = mode
		switch mode {
		case models.EmbySyncModeFull:
			updates["last_full_sync_at"] = finishedAt
		case models.EmbySyncModeIncremental:
			updates["last_incremental_sync_at"] = finishedAt
		}
		if (mode == models.EmbySyncModeFull || mode == models.EmbySyncModeIncremental) && cursorAt > 0 {
			updates["last_saved_cursor_at"] = gorm.Expr("CASE WHEN COALESCE(last_saved_cursor_at, 0) < ? THEN ? ELSE last_saved_cursor_at END", cursorAt, cursorAt)
		}
	}
	return tx.Model(&models.MediaServerConfig{}).Where("media_server_type = ?", kind).Updates(updates).Error
}
