package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"qmediasync/internal/db"
)

var (
	ErrEmbySnapshotStale     = errors.New("媒体服务器索引读取版本已失效")
	ErrEmbyItemDeleted       = errors.New("媒体条目等待删除核验")
	ErrEmbyIdentityAmbiguous = errors.New("媒体物理来源身份不明确")
)

// EmbyIndexState 保存单服务器索引接收水位；SQL 写锁同时协调同步提交和删除登记。
type EmbyIndexState struct {
	BaseModel
	MediaServerType MediaServerType `json:"-" gorm:"not null;default:emby;uniqueIndex:idx_media_index_type"`
	ServerID        string          `json:"server_id"`
	ConfigKey       string          `json:"config_key"`
	ServerConfigKey string          `json:"server_config_key"`
	Revision        int64           `json:"revision"`
}

func (*EmbyIndexState) TableName() string {
	return "media_server_index_states"
}

// EmbyItemState 的代际不依赖普通 UpdatedAt；清理当前索引不会删除此记录。
type EmbyItemState struct {
	BaseModel
	MediaServerType MediaServerType `json:"-" gorm:"not null;default:emby;uniqueIndex:idx_emby_item_state,priority:0"`
	ServerID        string          `json:"server_id" gorm:"uniqueIndex:idx_emby_item_state,priority:1"`
	ItemID          string          `json:"item_id" gorm:"uniqueIndex:idx_emby_item_state,priority:2"`
	Generation      int64           `json:"generation"`
	SnapshotID      uint            `json:"snapshot_id" gorm:"column:evidence_id;index"`
	IdentityKey     string          `json:"identity_key"`
	Deleted         bool            `json:"deleted"`
	Revision        int64           `json:"revision"`
}

func (*EmbyItemState) TableName() string {
	return "media_server_item_states"
}

// EmbyItemEvidence 保存不可变身份与成员证据，不能随全量索引清理删除。
type EmbyItemEvidence struct {
	BaseModel
	MediaServerType MediaServerType `json:"-" gorm:"not null;default:emby;index:idx_emby_evidence_item,priority:0"`
	ServerID        string          `json:"server_id" gorm:"index:idx_emby_evidence_item,priority:1"`
	ConfigKey       string          `json:"config_key"`
	ServerConfigKey string          `json:"server_config_key"`
	ItemID          string          `json:"item_id" gorm:"index:idx_emby_evidence_item,priority:2"`
	Generation      int64           `json:"generation"`
	IdentityKey     string          `json:"identity_key"`
	EvidenceKey     string          `json:"evidence_key"`
	ItemJSON        string          `json:"item_json" gorm:"type:text"`
	SourcesJSON     string          `json:"sources_json" gorm:"type:text"`
	FilesJSON       string          `json:"files_json" gorm:"type:text"`
	SidecarsJSON    string          `json:"sidecars_json" gorm:"type:text"`
}

func (*EmbyItemEvidence) TableName() string {
	return "media_server_item_evidences"
}

// EmbyFrozenFile 是不含凭据的物理文件证据。Reason 非空的证据不能直接用于删除。
type EmbyFrozenFile struct {
	SyncFileID       uint              `json:"sync_file_id"`
	SyncPathID       uint              `json:"sync_path_id"`
	SourceType       SourceType        `json:"source_type"`
	AccountID        uint              `json:"account_id"`
	AccountIdentity  string            `json:"account_identity"`
	LocalRoot        string            `json:"local_root"`
	RemoteRoot       string            `json:"remote_root"`
	RootFileID       string            `json:"root_file_id"`
	FileID           string            `json:"file_id"`
	ParentID         string            `json:"parent_id"`
	FileName         string            `json:"file_name"`
	Path             string            `json:"path"`
	LocalFilePath    string            `json:"local_file_path"`
	PickCode         string            `json:"pick_code"`
	SHA1             string            `json:"sha1"`
	FileSize         int64             `json:"file_size"`
	MTime            int64             `json:"mtime"`
	FileCreatedAt    int64             `json:"file_created_at"`
	SourceID         string            `json:"source_id"`
	OpenlistObjectID string            `json:"openlist_object_id"`
	OpenlistSHA1     string            `json:"openlist_sha1"`
	OpenlistMD5      string            `json:"openlist_md5"`
	Reason           string            `json:"reason,omitempty"`
	Reference        EmbySTRMReference `json:"reference,omitzero"`
	ExternalSource   bool              `json:"external_source,omitempty"`
}

// EmbySnapshotSource 保留物理媒体源身份和播放路径，不混用 Item.Path。
type EmbySnapshotSource struct {
	ID              string            `json:"id"`
	ItemID          string            `json:"item_id"`
	Path            string            `json:"path"`
	PickCode        string            `json:"pick_code"`
	SourceType      SourceType        `json:"source_type,omitempty"`
	AccountID       uint              `json:"account_id,omitempty"`
	AccountIdentity string            `json:"account_identity,omitempty"`
	ObjectKind      string            `json:"object_kind,omitempty"`
	ObjectID        string            `json:"object_id,omitempty"`
	SyncFileID      uint              `json:"sync_file_id,omitempty"`
	Reference       EmbySTRMReference `json:"reference,omitzero"`
}

type EmbyItemSnapshot struct {
	Item                   EmbyMediaItem
	Sources                []EmbySnapshotSource
	LibraryName            string
	MembersComplete        bool
	VersionMembershipKnown bool
	MediaDirectories       []EmbyMediaDirectory
	DirectoryScopes        []EmbyDirectoryScope
	cleanupFiles           []EmbyFrozenFile
	pathConfig             *MediaServerConfig
	frozenSources          []EmbySnapshotSource
	evidenceItem           *EmbyMediaItem
	preparedSTRMReferences map[int]EmbyPreparedSTRMReference
}

// SetPreparedSTRMReferences 设置本次快照准备阶段探测到的受管 STRM 引用结果。
func (s *EmbyItemSnapshot) SetPreparedSTRMReferences(refs map[int]EmbyPreparedSTRMReference) {
	s.preparedSTRMReferences = refs
}

// SetFrozenSources 设置本次快照准备阶段已冻结的媒体来源列表。
func (s *EmbyItemSnapshot) SetFrozenSources(sources []EmbySnapshotSource) {
	s.frozenSources = sources
}

type EmbyIndexToken struct {
	MediaServerType MediaServerType
	ServerID        string
	ConfigKey       string
	ServerConfigKey string
	Revision        int64
	// EvidenceHighWatermark 阻止早期观察采用远端读取开始后才提交的条目状态。
	EvidenceHighWatermark uint
}

// EmbyServerConfigIdentity 独立标识服务连接，不含同步选库，不能把同步范围当作删除白名单。
func EmbyServerConfigIdentity(config *MediaServerConfig) string {
	if config == nil {
		return ""
	}
	return embyDigest([]any{config.ID, strings.TrimRight(config.ServerURL, "/"), config.APIKey})
}

// MediaServerConfigIdentity 是 EmbyServerConfigIdentity 的语义别名。
func MediaServerConfigIdentity(config *MediaServerConfig) string {
	return EmbyServerConfigIdentity(config)
}

// EmbyConfigIdentity 绑定配置行、服务地址与服务授权；不保存明文凭据。
func EmbyConfigIdentity(config *MediaServerConfig) string {
	if config == nil {
		return ""
	}
	return computeEmbyConfigIdentity(
		EmbyServerConfigIdentity(config),
		boolToInt(config.SyncEnabled),
		boolToInt(config.SyncAllLibraries),
		config.SelectedLibraries,
		config.PathMappings,
	)
}

// LegacyV74EmbyServerConfigIdentity 按 v74 规则计算旧服务连接身份摘要，供 74→75 迁移与旧备份恢复重算键。
func LegacyV74EmbyServerConfigIdentity(id uint, url, apiKey string) string {
	return embyDigest([]any{id, strings.TrimRight(url, "/"), apiKey})
}

// LegacyV74EmbyConfigIdentity 按 v74 规则计算旧配置范围身份摘要，供 74→75 迁移与旧备份恢复重算键。
func LegacyV74EmbyConfigIdentity(id uint, url, apiKey string, syncEnabled, syncAllLibraries int, selectedLibraries string, pathMappings []EmbyPathMapping) string {
	return computeEmbyConfigIdentity(LegacyV74EmbyServerConfigIdentity(id, url, apiKey), syncEnabled, syncAllLibraries, selectedLibraries, pathMappings)
}

func computeEmbyConfigIdentity(serverConfigKey string, syncEnabled, syncAllLibraries int, selectedLibraries string, pathMappings []EmbyPathMapping) string {
	selected := ""
	if syncAllLibraries == 0 {
		libraries := []string{}
		if selectedLibraries != "" {
			if err := json.Unmarshal([]byte(selectedLibraries), &libraries); err != nil {
				selected = selectedLibraries
			}
		}
		if selected == "" {
			slices.Sort(libraries)
			selected = embyJSON(slices.Compact(libraries))
		}
	}
	values := []any{serverConfigKey, syncEnabled, syncAllLibraries, selected}
	if len(pathMappings) != 0 {
		mappings, err := NormalizeEmbyPathMappings(pathMappings)
		if err != nil {
			return embyDigest(append(values, pathMappings))
		}
		slices.SortFunc(mappings, func(a, b EmbyPathMapping) int { return strings.Compare(a.EmbyRoot, b.EmbyRoot) })
		values = append(values, mappings)
	}
	return embyDigest(values)
}

// ReadEmbyConfigSnapshot 读取独立配置值，不改写供旧调用方使用的全局缓存。
func ReadEmbyConfigSnapshot() (*MediaServerConfig, error) {
	return ReadMediaLibraryConfigSnapshot(MediaServerEmby)
}

// BeginEmbyIndexRead 必须在读取条目或第一页之前调用；服务器 ID 必须来自实际服务。
func BeginEmbyIndexRead(serverID string, config *MediaServerConfig) (token EmbyIndexToken, err error) {
	return BeginEmbyIndexReadContext(context.Background(), serverID, config)
}

// BeginEmbyIndexReadContext 支持取消上下文地冻结索引读取版本。
func BeginEmbyIndexReadContext(ctx context.Context, serverID string, config *MediaServerConfig) (token EmbyIndexToken, err error) {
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
		state, err := lockEmbyIndexState(tx, config.MediaServerType)
		if err != nil {
			return err
		}
		if err := checkEmbyConfig(tx, config.MediaServerType, EmbyConfigIdentity(config)); err != nil {
			return err
		}
		key := EmbyConfigIdentity(config)
		if state.ServerID != serverID || state.ConfigKey != key {
			resetCursor = state.ServerID != ""
			if resetCursor {
				if err := tx.Model(&MediaServerConfig{}).Where("id = ? AND media_server_type = ?", config.ID, config.MediaServerType).Updates(map[string]any{"last_saved_cursor_at": 0, "last_full_sync_at": 0, "last_incremental_sync_at": 0, "last_synced_at": 0, "last_success_sync_mode": ""}).Error; err != nil {
					return err
				}
			}
			state.ServerID, state.ConfigKey, state.Revision = serverID, key, state.Revision+1
			state.ServerConfigKey = EmbyServerConfigIdentity(config)
			if err := tx.Save(state).Error; err != nil {
				return err
			}
		}
		var evidenceID uint
		if err := tx.Model(&EmbyItemEvidence{}).Select("COALESCE(MAX(id), 0)").Scan(&evidenceID).Error; err != nil {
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

func lockEmbyIndexState(tx *gorm.DB, kind MediaServerType) (*EmbyIndexState, error) {
	if err := kind.Validate(); err != nil {
		return nil, err
	}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&EmbyIndexState{MediaServerType: kind}).Error; err != nil {
		return nil, err
	}
	// UPDATE 在 PostgreSQL 取得行锁，在 SQLite 取得写锁；不得先读后无条件写。
	if err := tx.Model(&EmbyIndexState{}).Where("media_server_type = ?", kind).UpdateColumn("revision", gorm.Expr("revision + 0")).Error; err != nil {
		return nil, err
	}
	var state EmbyIndexState
	if err := tx.Where("media_server_type = ?", kind).First(&state).Error; err != nil {
		return nil, err
	}
	return &state, nil
}

// LockEmbySourceMutationTx 让来源写事务先取得屏障，避免与快照按相反顺序锁定目录和文件。
func LockEmbySourceMutationTx(tx *gorm.DB) error {
	if tx.Dialector.Name() != "postgres" {
		return nil
	}
	for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
		if _, err := lockEmbyIndexState(tx, kind); err != nil {
			return err
		}
	}
	return nil
}

func checkEmbyConfig(tx *gorm.DB, kind MediaServerType, key string) error {
	config, err := readMediaLibraryConfigTx(tx.Clauses(clause.Locking{Strength: "SHARE"}), kind)
	if err != nil {
		return err
	}
	if !config.Enabled || !config.SyncEnabled || EmbyConfigIdentity(config) != key {
		return ErrEmbySnapshotStale
	}
	return nil
}

func checkEmbyToken(tx *gorm.DB, token EmbyIndexToken) error {
	state, err := lockEmbyIndexState(tx, token.MediaServerType)
	if err != nil {
		return err
	}
	if state.ServerID != token.ServerID || state.ConfigKey != token.ConfigKey || state.ServerConfigKey != token.ServerConfigKey || state.Revision != token.Revision {
		return ErrEmbySnapshotStale
	}
	return checkEmbyConfig(tx, token.MediaServerType, token.ConfigKey)
}

// RegisterEmbyDeletionTx 在收件事务内登记删除屏障；调用方必须同时保存事件且禁止网络调用。
func RegisterEmbyDeletionTx(tx *gorm.DB, kind MediaServerType, serverID string, itemIDs []string) (int64, error) {
	state, err := lockEmbyIndexState(tx, kind)
	if err != nil {
		return 0, err
	}
	if serverID == "" || serverID != state.ServerID {
		return 0, ErrEmbyIdentityAmbiguous
	}
	state.Revision++
	if err := tx.Save(state).Error; err != nil {
		return 0, err
	}
	for _, id := range itemIDs {
		if _, err := parseMediaLibraryItemID(kind, id); err != nil {
			return 0, err
		}
		record := EmbyItemState{MediaServerType: kind, ServerID: serverID, ItemID: id, Deleted: true, Revision: state.Revision}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "media_server_type"}, {Name: "server_id"}, {Name: "item_id"}}, DoUpdates: clause.Assignments(map[string]any{"deleted": true, "revision": state.Revision})}).Create(&record).Error; err != nil {
			return 0, err
		}
	}
	return state.Revision, nil
}

// AdmitEmbyItemGenerationTx 只允许核验后的调用方释放对应屏障；每次释放仍递增全局版本。
// expectedRevision 防止旧任务释放较新删除；存活原对象可复用代际，新身份由下一快照递增。
func AdmitEmbyItemGenerationTx(tx *gorm.DB, kind MediaServerType, serverID, itemID string, expectedRevision int64) error {
	state, err := lockEmbyIndexState(tx, kind)
	if err != nil {
		return err
	}
	if state.ServerID != serverID {
		return ErrEmbySnapshotStale
	}
	result := tx.Model(&EmbyItemState{}).Where("media_server_type = ? AND server_id = ? AND item_id = ? AND revision = ? AND deleted = ?", kind, serverID, itemID, expectedRevision, true).Update("deleted", false)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrEmbySnapshotStale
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
func detachEmbyMembership(tx *gorm.DB, token EmbyIndexToken, member EmbyMediaItem, field string) error {
	previousSnapshotID := member.SnapshotID
	var state EmbyItemState
	if err := tx.Where("media_server_type = ? AND server_id = ? AND item_id = ?", token.MediaServerType, token.ServerID, member.ItemId).First(&state).Error; err != nil {
		return err
	}
	if state.Deleted {
		// 父项的完整当前响应只更新搜索索引中的成员边。未完成删除仍引用旧证据，
		// 不改其状态/快照/关联，也不把没有重新读取的成员当成存活对象准入。
		if state.SnapshotID != member.SnapshotID || state.Generation != member.Generation {
			return nil
		}
		if err := tx.Model(&EmbyMediaItem{}).Where("id = ? AND server_id = ? AND item_id = ? AND snapshot_id = ? AND generation = ?", member.ID, token.ServerID, member.ItemId, member.SnapshotID, member.Generation).Update(field, "").Error; err != nil {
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
	var evidence EmbyItemEvidence
	if err := tx.First(&evidence, member.SnapshotID).Error; err != nil {
		return err
	}
	if _, err := DecodeEmbyMetadata(evidence.SidecarsJSON); err != nil {
		return err
	}
	var frozenItem EmbyMediaItem
	if err := json.Unmarshal([]byte(evidence.ItemJSON), &frozenItem); err != nil {
		return err
	}
	if field == "part_of_item_id" {
		frozenItem.PartOfItemID = ""
	} else {
		frozenItem.VersionOfItemID = ""
	}
	evidence.ID = 0 // 保留原观察时间与 FilesJSON；这次没有重新读取 Emby 或网盘身份。
	evidence.ItemJSON = embyJSON(frozenItem)
	evidence.EvidenceKey = embyDigest([]string{evidence.ConfigKey, evidence.ItemJSON, evidence.SourcesJSON, evidence.FilesJSON, evidence.SidecarsJSON})
	if err := tx.Create(&evidence).Error; err != nil {
		return err
	}
	if err := tx.Model(&EmbyMediaItem{}).Where("id = ?", member.ID).Updates(map[string]any{field: "", "snapshot_id": evidence.ID}).Error; err != nil {
		return err
	}
	if err := tx.Model(&EmbyMediaSyncFile{}).Where("media_server_type = ? AND item_id = ? AND snapshot_id = ?", token.MediaServerType, member.ItemId, member.SnapshotID).Update("snapshot_id", evidence.ID).Error; err != nil {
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
	return saveEmbyItemMembershipTx(tx, state, evidence)
}

func applyEmbySnapshot(tx *gorm.DB, token EmbyIndexToken, snapshot *EmbyItemSnapshot) error {
	item := &snapshot.Item
	id, err := parseEmbySnapshotItemID(item.ItemId)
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

func buildEmbySnapshotEvidence(tx *gorm.DB, token EmbyIndexToken, snapshot *EmbyItemSnapshot, state *EmbyItemState) (EmbyItemEvidence, []EmbyFrozenFile, error) {
	item := &snapshot.Item
	cache := embyApplyCacheFrom(tx)
	var config *MediaServerConfig
	if cache != nil {
		config = cache.config
	} else {
		var err error
		config, err = readMediaLibraryConfigTx(tx, token.MediaServerType)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return EmbyItemEvidence{}, nil, err
		}
	}
	snapshot.pathConfig = config
	files, err := resolveEmbySnapshotFiles(tx, *snapshot)
	if err != nil {
		return EmbyItemEvidence{}, nil, err
	}
	if snapshot.cleanupFiles != nil && !slices.Equal(files, snapshot.cleanupFiles) &&
		(slices.ContainsFunc(files, hasEmbyAutoSTRMReference) || slices.ContainsFunc(snapshot.cleanupFiles, hasEmbyAutoSTRMReference)) {
		return EmbyItemEvidence{}, nil, ErrEmbySnapshotStale
	}
	safeSources, err := freezeEmbySnapshotSources(tx, *snapshot, files)
	if err != nil {
		return EmbyItemEvidence{}, nil, err
	}
	snapshot.frozenSources = safeSources
	identityKey := embySnapshotIdentity(*item, files, safeSources)
	if state.ID != 0 && state.IdentityKey == identityKey {
		var current EmbyMediaItem
		if cache != nil {
			current = cache.media[item.ItemId]
			if current.ServerId != token.ServerID {
				current = EmbyMediaItem{}
			}
		} else {
			err := tx.Where("media_server_type = ? AND item_id = ? AND server_id = ?", token.MediaServerType, item.ItemId, token.ServerID).First(&current).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return EmbyItemEvidence{}, nil, err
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
		*state = EmbyItemState{MediaServerType: token.MediaServerType, ServerID: token.ServerID, ItemID: item.ItemId}
	}
	if state.IdentityKey != identityKey {
		state.Generation++
	}
	item.Generation = state.Generation
	item.SnapshotID = 0
	stableItem := *item
	stableItem.BaseModel, stableItem.LastSeenSyncRun, stableItem.LastSeenAt = BaseModel{}, "", 0
	stableItem.Path = sanitizeEmbyEvidencePath(stableItem.Path)
	stableItem.MediaSourcePath = sanitizeEmbyEvidencePath(stableItem.MediaSourcePath)
	stableItem.PickCode = sanitizeEmbyEvidencePath(stableItem.PickCode)
	for i := range safeSources {
		safeSources[i].Path = sanitizeEmbyEvidencePath(safeSources[i].Path)
		safeSources[i].PickCode = sanitizeEmbyEvidencePath(safeSources[i].PickCode)
	}
	evidence := EmbyItemEvidence{
		MediaServerType: token.MediaServerType,
		ServerID:        token.ServerID,
		ConfigKey:       token.ConfigKey,
		ServerConfigKey: token.ServerConfigKey,
		ItemID:          item.ItemId,
		Generation:      state.Generation,
		IdentityKey:     identityKey,
		ItemJSON:        embyJSON(stableItem),
		SourcesJSON:     embyJSON(safeSources),
		FilesJSON:       embyJSON(files),
	}
	sidecars, err := freezeEmbySnapshotSidecars(tx, files)
	if err != nil {
		return EmbyItemEvidence{}, nil, err
	}
	metadata := EmbyMetadataEnvelope{Version: 2, ExclusiveFiles: sidecars, ScopedFiles: []EmbyScopedFile{}, DirectoryScopes: []EmbyDirectoryScope{}, MediaDirectories: append([]EmbyMediaDirectory(nil), snapshot.MediaDirectories...)}
	// 目录观察在 SQL 事务外完成；账本身份变化不能把旧读取绑定到新文件。
	if slices.Equal(files, snapshot.cleanupFiles) {
		scopes, err := ValidateEmbyDirectoryScopesTx(tx, files, snapshot.DirectoryScopes, *snapshot)
		if err != nil {
			return EmbyItemEvidence{}, nil, err
		}
		for _, scope := range scopes {
			if validEmbyDirectoryScope(scope) {
				metadata.DirectoryScopes = append(metadata.DirectoryScopes, scope)
			}
		}
	}
	metadata.ScopedFiles, err = freezeEmbyScopedMetadata(tx, *snapshot, metadata.DirectoryScopes)
	if err != nil {
		return EmbyItemEvidence{}, nil, err
	}
	evidence.SidecarsJSON = embyJSON(metadata)
	evidence.EvidenceKey = embyDigest([]string{evidence.ConfigKey, evidence.ItemJSON, evidence.SourcesJSON, evidence.FilesJSON, evidence.SidecarsJSON})
	if err := checkEmbyWebhookSize(evidence); err != nil {
		return EmbyItemEvidence{}, nil, err
	}
	snapshot.evidenceItem = nil
	if tx.Dialector.Name() == "sqlite" {
		// 成员投影复用编码前的同一份证据；持久证据仍按原 JSON 格式保存。
		snapshot.evidenceItem = &stableItem
	}
	return evidence, files, nil
}

func resolveEmbySnapshotFiles(tx *gorm.DB, snapshot EmbyItemSnapshot) ([]EmbyFrozenFile, error) {
	files := []EmbyFrozenFile{}
	seen := map[uint]bool{}
	config := snapshot.pathConfig
	loadReference := func() (EmbySTRMReference, error) {
		if config == nil {
			kind := snapshot.Item.MediaServerType
			if kind == "" {
				kind = MediaServerEmby
			}
			loaded, err := readMediaLibraryConfigTx(tx, kind)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return EmbySTRMReference{}, err
			}
			if loaded == nil {
				loaded = &MediaServerConfig{MediaServerType: kind}
			}
			config = loaded
		}
		return ResolveEmbySTRMReference(config, snapshot.Item.Path), nil
	}
	for _, source := range snapshot.Sources {
		if source.ItemID != "" && source.ItemID != snapshot.Item.ItemId {
			return nil, ErrEmbyIdentityAmbiguous
		}
		var candidates []SyncFile
		cache := embyApplyCacheFrom(tx)
		sourceType, userID, _, recognized := embySourceAccountHint(source)
		isOpenListURL := !recognized && strings.Contains(source.Path, "/d/")
		if isOpenListURL {
			// OpenList 的签名会变化且不再占用 v115_pick_code，已确定账号后复用稳定路径账本。
			resolved, err := resolveEmbySourceIdentity(tx, source)
			if err != nil {
				return nil, err
			}
			if resolved.SourceType == SourceTypeOpenList && resolved.AccountID != 0 && resolved.ObjectID != "" {
				query := tx.Model(&SyncFile{}).Where("source_type = ? AND account_id = ? AND file_id = ?", resolved.SourceType, resolved.AccountID, resolved.ObjectID)
				candidates, err = embyApplyFileCandidates(tx, "source:"+embyJSON(source), query.Order("id"))
				if err != nil {
					return nil, err
				}
			}
		} else if source.PickCode != "" {
			if cache != nil {
				cache.pickUses[source.PickCode]++
				candidates = append([]SyncFile(nil), cache.picks[source.PickCode]...)
				if recognized {
					candidates = slices.DeleteFunc(candidates, func(candidate SyncFile) bool {
						account := cache.accounts[candidate.AccountId]
						return candidate.SourceType != sourceType || account.SourceType != sourceType || account.UserId != userID
					})
				}
			} else {
				query := tx.Model(&SyncFile{})
				if recognized {
					// 明确的账号声明可以消除同码跨账号歧义；未知路由仍保留旧版唯一绑定。
					accounts := tx.Model(&Account{}).Select("id").Where("source_type = ? AND provider_user_id = ?", sourceType, userID)
					switch sourceType {
					case SourceTypeBaiduPan:
						query = query.Where("source_type = ? AND remote_object_id = ? AND account_id IN (?)", SourceTypeBaiduPan, source.PickCode, accounts)
					default:
						query = query.Where("source_type = ? AND v115_pick_code = ? AND account_id IN (?)", sourceType, source.PickCode, accounts)
					}
				} else {
					query = query.Where("(source_type = ? AND v115_pick_code = ?) OR (source_type = ? AND remote_object_id = ?)", SourceType115, source.PickCode, SourceTypeBaiduPan, source.PickCode)
				}
				var err error
				candidates, err = embyApplyFileCandidates(tx, "source:"+embyJSON(source), query.Order("id"))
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
			query := tx.Model(&SyncFile{}).Where("source_type = ? AND file_id = ?", resolved.SourceType, resolved.ObjectID)
			if resolved.AccountID != 0 {
				query = query.Where("account_id = ?", resolved.AccountID)
			}
			candidates, err = embyApplyFileCandidates(tx, "source:"+embyJSON(source), query.Order("id"))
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
				candidates = slices.DeleteFunc(candidates, func(candidate SyncFile) bool { return candidate.SyncPathId != reference.SyncPathID })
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
			exact := []SyncFile{}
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

// syncFileLookupKey 返回 SyncFile 在媒体服务器关联和历史证据中的兼容查找键：
// 115 使用 v115_pick_code，百度网盘使用 remote_object_id (fs_id)，其他来源为空。
func syncFileLookupKey(file SyncFile) string {
	switch file.SourceType {
	case SourceType115:
		return file.V115PickCode
	case SourceTypeBaiduPan:
		return file.RemoteObjectId
	default:
		return ""
	}
}

// syncFileFrozenHashes 将 v75 SyncFile 拆位后的对象 ID 与哈希映射回 EmbyFrozenFile 兼容字段。
func syncFileFrozenHashes(file SyncFile) (sha1, openlistObjectID, openlistSHA1, openlistMD5 string) {
	switch file.SourceType {
	case SourceTypeOpenList:
		return "", file.RemoteObjectId, file.ContentSHA1, file.ContentMD5
	case SourceTypeBaiduPan:
		hash := file.ContentMD5
		if hash == "" {
			hash = file.ContentSHA1
		}
		return hash, "", "", ""
	default:
		return file.ContentSHA1, "", "", ""
	}
}

func embyFrozenFileFromSyncFile(file SyncFile, accountIdentity, sourceID string) EmbyFrozenFile {
	sha1, openlistObjectID, openlistSHA1, openlistMD5 := syncFileFrozenHashes(file)
	return EmbyFrozenFile{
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
		PickCode:         sanitizeEmbyEvidencePath(syncFileLookupKey(file)),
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
func FreezeEmbyFile(tx *gorm.DB, file SyncFile, sourceID, itemPath string, configs ...*MediaServerConfig) (EmbyFrozenFile, error) {
	return freezeEmbyFile(tx, file, sourceID, itemPath, configs...)
}

func freezeEmbyFile(tx *gorm.DB, file SyncFile, sourceID, itemPath string, configs ...*MediaServerConfig) (EmbyFrozenFile, error) {
	frozen := embyFrozenFileFromSyncFile(file, "", sourceID)
	root, rootErr := loadEmbyApplyRoot(tx, file.SyncPathId)
	if err := rootErr; errors.Is(err, gorm.ErrRecordNotFound) {
		frozen.Reason = "missing_sync_root"
		return frozen, nil
	} else if err != nil {
		return frozen, err
	}
	frozen.LocalRoot, frozen.RemoteRoot, frozen.RootFileID = root.GetFullLocalPath(), root.RemotePath, root.BaseCid
	if root.AccountId != file.AccountId || root.SourceType != file.SourceType || !embyPathWithin(frozen.LocalRoot, file.LocalFilePath) || !embyRemotePathWithin(file.SourceType, root.RemotePath, file.RemoteDirPath) {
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
	frozen.AccountIdentity = EmbyAccountIdentity(account)
	if account.SourceType != file.SourceType || frozen.AccountIdentity == "" {
		frozen.Reason = "account_identity_unverified"
	}
	if file.FileId == "" {
		frozen.Reason = "missing_file_identity"
	}
	if file.ContentSHA1 == "" && file.ContentMD5 == "" && file.ModifiedAt == 0 {
		frozen.Reason = "missing_file_generation"
	}
	var config *MediaServerConfig
	if len(configs) != 0 {
		config = configs[0]
	}
	if itemPath != "" && (itemPath != file.LocalFilePath || config != nil) {
		if config == nil {
			loaded, err := readMediaLibraryConfigTx(tx, MediaServerEmby)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return frozen, err
			}
			if loaded == nil {
				loaded = &MediaServerConfig{MediaServerType: MediaServerEmby}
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

func hasEmbyAutoSTRMReference(file EmbyFrozenFile) bool {
	return file.Reference.AutoSyncPathID != 0
}

// EmbyAccountIdentity 固定账号主体；安全更换同主体授权不会改变身份。
func EmbyAccountIdentity(account Account) string {
	if account.SourceType == SourceTypeOpenList {
		if account.BaseUrl == "" || account.Username == "" {
			return ""
		}
		return embyDigest([]any{account.SourceType, strings.TrimRight(account.BaseUrl, "/"), account.Username, account.CreatedAt})
	}
	if account.UserId == "" {
		return ""
	}
	return embyDigest([]any{account.SourceType, account.UserId, account.CreatedAt})
}

func embyPathWithin(root, path string) bool {
	if root == "" || path == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// embyRemoteDirectory 只统一网盘根的表示，不清理含歧义的路径，也不改写持久身份。
// 同步配置以根相对路径保存，网盘详情可能带前导 /；配置中的 . 表示网盘根。
func embyRemoteDirectory(directory string) (string, bool) {
	if directory == "" || strings.ContainsAny(directory, "\\\x00") || path.Clean(directory) != directory || directory == ".." || strings.HasPrefix(directory, "../") {
		return "", false
	}
	if directory == "." || directory == "/" {
		return "/", true
	}
	return "/" + strings.TrimPrefix(directory, "/"), true
}

func embyRemoteDirectoriesMatch(source SourceType, left, right string) bool {
	switch source {
	case SourceType115, SourceTypeBaiduPan, SourceTypeOpenList:
		leftDirectory, leftValid := embyRemoteDirectory(left)
		rightDirectory, rightValid := embyRemoteDirectory(right)
		return leftValid && rightValid && leftDirectory == rightDirectory
	default:
		return left == right
	}
}

func embyRemotePathWithin(source SourceType, root, remote string) bool {
	switch source {
	case SourceType115, SourceTypeBaiduPan, SourceTypeOpenList:
		rootDirectory, rootValid := embyRemoteDirectory(root)
		remoteDirectory, remoteValid := embyRemoteDirectory(remote)
		return rootValid && remoteValid && (rootDirectory == "/" || remoteDirectory == rootDirectory || strings.HasPrefix(remoteDirectory, rootDirectory+"/"))
	default:
		return embyPathWithin(root, remote)
	}
}

func upsertEmbyMediaItem(tx *gorm.DB, item *EmbyMediaItem) error {
	var existing EmbyMediaItem
	if err := item.MediaServerType.Validate(); err != nil {
		return err
	}
	err := tx.Where("media_server_type = ? AND item_id = ?", item.MediaServerType, item.ItemId).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return tx.Create(item).Error
	}
	if err != nil {
		return err
	}
	item.ID, item.CreatedAt = existing.ID, existing.CreatedAt
	fields := []string{
		"item_id_int",
		"server_id",
		"name",
		"type",
		"parent_id",
		"series_id",
		"series_name",
		"season_id",
		"season_name",
		"library_id",
		"path",
		"pick_code",
		"media_source_path",
		"index_number",
		"parent_index_number",
		"production_year",
		"premiere_date",
		"date_created",
		"item_created_at",
		"date_modified",
		"item_modified_at",
		"is_folder",
		"last_seen_at",
		"part_count",
		"part_of_item_id",
		"version_of_item_id",
		"snapshot_id",
		"generation",
	}
	if item.LastSeenSyncRun != "" {
		fields = append(fields, "last_seen_sync_run")
	}
	return tx.Model(&existing).Select(fields).Updates(item).Error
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
		if err := tx.Model(&EmbyMediaItem{}).Where("media_server_type = ?", token.MediaServerType).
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
			items := tx.Model(&EmbyMediaItem{}).Select("item_id").Where("id IN ?", batch)
			if err := tx.Where("media_server_type = ? AND item_id IN (?)", token.MediaServerType, items).Delete(&EmbyMediaSyncFile{}).Error; err != nil {
				return err
			}
			if err := tx.Where("id IN ?", batch).Delete(&EmbyMediaItem{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func parseEmbyItemID(id string) (int64, error) {
	value, err := strconv.ParseInt(id, 10, 64)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("无效 Emby ItemId：%q", id)
	}
	return value, nil
}

// parseEmbySnapshotItemID 接受原数字 ID 和 Jellyfin GUID，保持两端物理身份规则一致。
func parseEmbySnapshotItemID(id string) (int64, error) {
	// UUID 也可能全为数字，不能先按十进制解析。
	if len(id) == 32 || len(id) == 36 {
		parsed, err := uuid.Parse(id)
		if err == nil && parsed != uuid.Nil {
			return 0, nil
		}
	}
	if value, err := parseEmbyItemID(id); err == nil {
		return value, nil
	}
	return 0, fmt.Errorf("无效媒体条目 ID：%q", id)
}

func embyJSON(value any) string { data, _ := json.Marshal(value); return string(data) }
func embyDigest(value any) string {
	sum := sha256.Sum256([]byte(embyJSON(value)))
	return hex.EncodeToString(sum[:])
}

// sanitizeEmbyEvidencePath 去除新增历史证据中的 URL 凭据，现有播放字段仍保持兼容。
func sanitizeEmbyEvidencePath(value string) string {
	u, err := url.Parse(value)
	if err != nil {
		if strings.HasPrefix(strings.ToLower(value), "http") {
			return "invalid-url:" + embyDigest(value)
		}
		return value
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return value
	}
	u.User = nil
	query := url.Values{}
	for _, key := range []string{"pickcode", "pick_code"} {
		if code := u.Query().Get(key); code != "" {
			query.Set(key, code)
		}
	}
	u.RawQuery = query.Encode()
	u.Fragment = ""
	return u.String()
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
		updates := map[string]any{"is_running": false, "sync_mode": EmbySyncModeIdle, "started_at": 0, "last_processed_count": processed, "last_error": ""}
		if runErr != nil {
			updates["last_error"] = redactEmbySnapshotError(runErr.Error())
		} else {
			updates["last_synced_at"] = finishedAt
			updates["last_success_sync_mode"] = mode
			switch mode {
			case EmbySyncModeFull:
				updates["last_full_sync_at"] = finishedAt
			case EmbySyncModeIncremental:
				updates["last_incremental_sync_at"] = finishedAt
			}
			if (mode == EmbySyncModeFull || mode == EmbySyncModeIncremental) && cursorAt > 0 {
				updates["last_saved_cursor_at"] = gorm.Expr("CASE WHEN COALESCE(last_saved_cursor_at, 0) < ? THEN ? ELSE last_saved_cursor_at END", cursorAt, cursorAt)
			}
		}
		return tx.Model(&MediaServerConfig{}).Where("media_server_type = ?", token.MediaServerType).Updates(updates).Error
	})
	return errors.Join(validationErr, err)
}

var embyErrorURLPattern = regexp.MustCompile(`(?i)https?://[^\s"<>]+`)

func redactEmbySnapshotError(message string) string {
	return embyErrorURLPattern.ReplaceAllStringFunc(message, func(value string) string {
		return sanitizeEmbyEvidencePath(value)
	})
}

func parseMediaLibraryItemID(kind MediaServerType, id string) (int64, error) {
	if err := kind.Validate(); err != nil {
		return 0, err
	}
	return parseEmbySnapshotItemID(id)
}
