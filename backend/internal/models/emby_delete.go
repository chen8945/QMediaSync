package models

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/helpers"
)

// EmbyRemoteFile 是完整目录清单中的文件；Path 是目录，不能包含 FileName。
type EmbyRemoteFile struct {
	FileID           string `json:"file_id"`
	ParentID         string `json:"parent_id"`
	FileName         string `json:"file_name"`
	Path             string `json:"path"`
	PickCode         string `json:"pick_code"`
	SHA1             string `json:"sha1"`
	OpenlistObjectID string `json:"openlist_object_id"`
	OpenlistSHA1     string `json:"openlist_sha1"`
	OpenlistMD5      string `json:"openlist_md5"`
	FileSize         int64  `json:"file_size"`
	MTime            int64  `json:"mtime"`
	FileCreatedAt    int64  `json:"file_created_at"`
	IsDir            bool   `json:"is_dir"`
}

// EmbyDeletionOwner 保存接收时的不可变快照以及只属于此快照的当前关联。
type EmbyDeletionOwner struct {
	Item     EmbyMediaItem       `json:"item"`
	Evidence EmbyItemEvidence    `json:"evidence"`
	Files    []EmbyFrozenFile    `json:"files"`
	Links    []EmbyMediaSyncFile `json:"links"`
}

// MigrateEmbyDeletionSchema 补齐媒体服务器索引、身份及持久删除结构，不从旧媒体行生成可信证据。
func MigrateEmbyDeletionSchema(tx *gorm.DB) error {
	return tx.AutoMigrate(
		&EmbyMediaItem{},
		&EmbyMediaSyncFile{},
		&EmbyIndexState{},
		&EmbyItemState{},
		&EmbyItemEvidence{},
		&EmbyWebhookRecord{},
		&EmbyWebhookTarget{},
		&EmbyObservedEvidenceIndex{},
		&EmbyItemMembership{},
	)
}

// EmbyDeletionInput 必须在收件事务中冻结，不能在重试时重新按路径建立身份。
type EmbyDeletionInput struct {
	MediaServerType MediaServerType      `json:"-"`
	CleanupPolicy   EmbyCleanupPolicy    `json:"cleanup_policy,omitzero"`
	DirectoryScopes []EmbyDirectoryScope `json:"directory_scopes,omitempty"`
	ScopedFiles     []EmbyScopedFile     `json:"scoped_files,omitempty"`
	ServerID        string               `json:"server_id"`
	ServerConfigKey string               `json:"server_config_key"`
	ItemID          string               `json:"item_id"`
	ItemType        string               `json:"item_type"`
	Authorized      bool                 `json:"authorized"`
	Owners          []EmbyDeletionOwner  `json:"owners"`
	Sidecars        []EmbyFrozenFile     `json:"sidecars,omitempty"`
	DirectoryVideos []EmbyFrozenFile     `json:"directory_videos,omitempty"`
	CandidateKeys   []string             `json:"candidate_keys,omitempty"`
	Issues          []string             `json:"issues,omitempty"`
}

type EmbyDeletionOwnerRef struct {
	ItemID     string `json:"item_id"`
	SnapshotID uint   `json:"snapshot_id"`
	Generation int64  `json:"generation"`
}

// EmbyDeletionTarget 固定物理目标及其视频使用者，完成部分删除后也不能缩小使用者清单。
type EmbyDeletionTarget struct {
	SourceBindings  []EmbyDeletionSupplement `json:"source_bindings,omitempty"`
	ScopedMetadata  []EmbyFrozenFile         `json:"-"`
	Directory       *EmbyDirectoryScope      `json:"directory,omitempty"`
	CoveredKeys     []string                 `json:"covered_keys,omitempty"`
	CoveredBy       string                   `json:"covered_by,omitempty"`
	Key             string                   `json:"key"`
	Kind            string                   `json:"kind"`
	File            EmbyFrozenFile           `json:"file"`
	Owners          []EmbyDeletionOwnerRef   `json:"owners"`
	DirectoryVideos []EmbyRemoteFile         `json:"directory_videos,omitempty"`
	Reason          string                   `json:"reason,omitempty"`
}

type EmbyDeletionPlan struct {
	Supplements []EmbyDeletionSupplement `json:"supplements,omitempty"`
	Input       EmbyDeletionInput        `json:"input"`
	Targets     []EmbyDeletionTarget     `json:"targets"`
	Issues      []string                 `json:"issues,omitempty"`
}

type EmbyDeletionOutcome string

const (
	EmbyDeletionDeleted       EmbyDeletionOutcome = "deleted"
	EmbyDeletionAlreadyAbsent EmbyDeletionOutcome = "already_absent"
	EmbyDeletionUnresolved    EmbyDeletionOutcome = "unresolved"
	EmbyDeletionFailed        EmbyDeletionOutcome = "failed"
)

type EmbyDeletionResult struct {
	Key     string              `json:"key"`
	Outcome EmbyDeletionOutcome `json:"outcome"`
	Reason  string              `json:"reason,omitempty"`
}

// EmbyDeletionSupplement 保存本次删除实际取得的身份，不改写删除前的来源或文件证据。
// ReadAt 是远端读取开始时间；持久化和重试不能为旧读取刷新时间。
type EmbyDeletionSupplement struct {
	Owner  EmbyDeletionOwnerRef `json:"owner"`
	Source EmbySnapshotSource   `json:"source"`
	File   EmbyFrozenFile       `json:"file"`
	ReadAt time.Time            `json:"read_at"`
}

// BindMediaServerType 恢复已验证父记录的归属，不修改冻结 JSON 或历史摘要。
func (input *EmbyDeletionInput) BindMediaServerType(kind MediaServerType) error {
	if err := kind.Validate(); err != nil {
		return err
	}
	input.MediaServerType = kind
	for i := range input.Owners {
		owner := &input.Owners[i]
		owner.Item.MediaServerType = kind
		owner.Evidence.MediaServerType = kind
		for j := range owner.Links {
			owner.Links[j].MediaServerType = kind
		}
	}
	return nil
}

// EmbyDeletionFileKey 将同账号、同物理代际去重，不依赖重复同步目录的账本行号。
func EmbyDeletionFileKey(file EmbyFrozenFile) string {
	return embyDigest([]any{
		file.SourceType, file.AccountID, file.AccountIdentity, file.FileID, file.PickCode, file.Path, file.FileName,
		file.SHA1, file.OpenlistObjectID, file.OpenlistSHA1, file.OpenlistMD5, file.FileSize, file.MTime,
	})
}

// EmbyDeletionTargetKey 区分目录操作与原物理文件代际。
func EmbyDeletionTargetKey(target EmbyDeletionTarget) string {
	if target.Kind == "directory" && target.Directory != nil {
		return "directory:" + EmbyDirectoryScopeKey(*target.Directory)
	}
	return EmbyDeletionFileKey(target.File)
}

// EmbyV74UpgradeContext 保存 v74→v75 毫秒精度升级所需的旧→新身份与证据摘要映射（纯值类型），
// 供数据库在线迁移（migrator_v75）与旧备份恢复兼容（schema_compatibility）共同复用。
type EmbyV74UpgradeContext struct {
	AccountIdentities  map[string]string
	AutoRootIdentities map[string]string
	IdentityKeys       map[string]string
	FileKeys           map[string]string
	ScopeKeys          map[string]string
	TargetKeys         map[string]string
}

// NewEmbyV74UpgradeContext 创建 v74→v75 Emby 冻结证据与摘要升级上下文。
func NewEmbyV74UpgradeContext() *EmbyV74UpgradeContext {
	return &EmbyV74UpgradeContext{
		AccountIdentities:  make(map[string]string),
		AutoRootIdentities: make(map[string]string),
		IdentityKeys:       make(map[string]string),
		FileKeys:           make(map[string]string),
		ScopeKeys:          make(map[string]string),
		TargetKeys:         make(map[string]string),
	}
}

// RegisterAccount 记录单个账号在 v74（秒）→v75（毫秒）下的 account_identity 映射。
func (c *EmbyV74UpgradeContext) RegisterAccount(oldAccount, newAccount Account) {
	if c == nil {
		return
	}
	oldID := EmbyAccountIdentity(oldAccount)
	newID := EmbyAccountIdentity(newAccount)
	if oldID == "" || newID == "" || oldID == newID {
		return
	}
	if c.AccountIdentities == nil {
		c.AccountIdentities = make(map[string]string)
	}
	c.AccountIdentities[oldID] = newID
}

// RegisterSyncPath 记录单个同步目录在 v74→v75 下的 auto_root_identity 映射。
func (c *EmbyV74UpgradeContext) RegisterSyncPath(oldRoot, newRoot SyncPath, oldAccountIdentity, newAccountIdentity string) {
	if c == nil {
		return
	}
	oldAuto := EmbyAutoRootIdentity(oldRoot, oldAccountIdentity)
	newAuto := EmbyAutoRootIdentity(newRoot, newAccountIdentity)
	if oldAuto == "" || newAuto == "" || oldAuto == newAuto {
		return
	}
	if c.AutoRootIdentities == nil {
		c.AutoRootIdentities = make(map[string]string)
	}
	c.AutoRootIdentities[oldAuto] = newAuto
}

// MapAccountIdentity 将旧版账号身份映射为毫秒版摘要；未命中时保持原值。
func (c *EmbyV74UpgradeContext) MapAccountIdentity(value string) string {
	if c == nil || value == "" {
		return value
	}
	if next, ok := c.AccountIdentities[value]; ok && next != "" {
		return next
	}
	return value
}

// MapAutoRootIdentity 将旧版自动根身份映射为毫秒版摘要；未命中时保持原值。
func (c *EmbyV74UpgradeContext) MapAutoRootIdentity(value string) string {
	if c == nil || value == "" {
		return value
	}
	if next, ok := c.AutoRootIdentities[value]; ok && next != "" {
		return next
	}
	return value
}

// MapIdentityKey 将旧版条目物理来源身份摘要映射为新值；未命中时保持原值。
func (c *EmbyV74UpgradeContext) MapIdentityKey(value string) string {
	if c == nil || value == "" {
		return value
	}
	if next, ok := c.IdentityKeys[value]; ok && next != "" {
		return next
	}
	return value
}

// MapFileKey 将旧版删除文件键映射为新值；未命中时保持原值。
func (c *EmbyV74UpgradeContext) MapFileKey(value string) string {
	if c == nil || value == "" {
		return value
	}
	if next, ok := c.FileKeys[value]; ok && next != "" {
		return next
	}
	return value
}

// MapScopeKey 将旧版目录作用域键映射为新值；未命中时保持原值。
func (c *EmbyV74UpgradeContext) MapScopeKey(value string) string {
	if c == nil || value == "" {
		return value
	}
	if next, ok := c.ScopeKeys[value]; ok && next != "" {
		return next
	}
	return value
}

// MapTargetKey 将旧版删除目标键（文件或 directory:<scope>）映射为新值；未命中时保持原值。
func (c *EmbyV74UpgradeContext) MapTargetKey(value string) string {
	if c == nil || value == "" {
		return value
	}
	if next, ok := c.TargetKeys[value]; ok && next != "" {
		return next
	}
	if next, ok := c.FileKeys[value]; ok && next != "" {
		return next
	}
	if scopeKey, ok := strings.CutPrefix(value, "directory:"); ok {
		if next, ok := c.ScopeKeys[scopeKey]; ok && next != "" {
			return "directory:" + next
		}
	}
	return value
}

func (c *EmbyV74UpgradeContext) recordIdentityKey(oldKey, newKey string) {
	if c == nil || oldKey == "" || newKey == "" || oldKey == newKey {
		return
	}
	if c.IdentityKeys == nil {
		c.IdentityKeys = make(map[string]string)
	}
	c.IdentityKeys[oldKey] = newKey
}

func (c *EmbyV74UpgradeContext) recordFileKey(oldKey, newKey string) {
	if c == nil || oldKey == "" || newKey == "" || oldKey == newKey {
		return
	}
	if c.FileKeys == nil {
		c.FileKeys = make(map[string]string)
	}
	c.FileKeys[oldKey] = newKey
	c.recordTargetKey(oldKey, newKey)
}

func (c *EmbyV74UpgradeContext) recordScopeKey(oldKey, newKey string) {
	if c == nil || oldKey == "" || newKey == "" || oldKey == newKey {
		return
	}
	if c.ScopeKeys == nil {
		c.ScopeKeys = make(map[string]string)
	}
	c.ScopeKeys[oldKey] = newKey
	c.recordTargetKey("directory:"+oldKey, "directory:"+newKey)
}

func (c *EmbyV74UpgradeContext) recordTargetKey(oldKey, newKey string) {
	if c == nil || oldKey == "" || newKey == "" || oldKey == newKey {
		return
	}
	if c.TargetKeys == nil {
		c.TargetKeys = make(map[string]string)
	}
	c.TargetKeys[oldKey] = newKey
}

func scaleV74UnixSecToMilli(sec int64) (int64, bool, error) {
	if sec == 0 {
		return 0, false, nil
	}
	ms, ok := helpers.SafeMultiplyInt64(sec, 1000)
	if !ok {
		return 0, false, fmt.Errorf("Emby 历史证据时间戳秒转毫秒溢出：%d", sec)
	}
	return ms, ms != sec, nil
}

func scaleV74Int64Ptr(value *int64) (bool, error) {
	ms, changed, err := scaleV74UnixSecToMilli(*value)
	if err != nil {
		return false, err
	}
	if changed {
		*value = ms
	}
	return changed, nil
}

func upgradeV74EmbyMediaItem(item *EmbyMediaItem) (bool, error) {
	changed := false
	for _, ptr := range []*int64{&item.CreatedAt, &item.UpdatedAt, &item.DateCreatedTime, &item.DateModifiedTime, &item.LastSeenAt} {
		c, err := scaleV74Int64Ptr(ptr)
		if err != nil {
			return false, err
		}
		if c {
			changed = true
		}
	}
	return changed, nil
}

func upgradeV74EmbyRemoteFile(file *EmbyRemoteFile) (bool, error) {
	changed := false
	for _, ptr := range []*int64{&file.MTime, &file.FileCreatedAt} {
		c, err := scaleV74Int64Ptr(ptr)
		if err != nil {
			return false, err
		}
		if c {
			changed = true
		}
	}
	return changed, nil
}

func (c *EmbyV74UpgradeContext) upgradeFrozenFile(file *EmbyFrozenFile) (bool, error) {
	oldKey := EmbyDeletionFileKey(*file)
	changed := false
	if next := c.MapAccountIdentity(file.AccountIdentity); next != file.AccountIdentity {
		file.AccountIdentity = next
		changed = true
	}
	if next := c.MapAutoRootIdentity(file.Reference.AutoRootIdentity); next != file.Reference.AutoRootIdentity {
		file.Reference.AutoRootIdentity = next
		changed = true
	}
	for _, ptr := range []*int64{&file.MTime, &file.FileCreatedAt} {
		cScaled, err := scaleV74Int64Ptr(ptr)
		if err != nil {
			return false, err
		}
		if cScaled {
			changed = true
		}
	}
	if changed {
		if newKey := EmbyDeletionFileKey(*file); newKey != oldKey {
			c.recordFileKey(oldKey, newKey)
		}
	}
	return changed, nil
}

func (c *EmbyV74UpgradeContext) upgradeSnapshotSource(source *EmbySnapshotSource) bool {
	changed := false
	if next := c.MapAccountIdentity(source.AccountIdentity); next != source.AccountIdentity {
		source.AccountIdentity = next
		changed = true
	}
	if next := c.MapAutoRootIdentity(source.Reference.AutoRootIdentity); next != source.Reference.AutoRootIdentity {
		source.Reference.AutoRootIdentity = next
		changed = true
	}
	return changed
}

func (c *EmbyV74UpgradeContext) upgradeDirectoryScope(scope *EmbyDirectoryScope) (bool, error) {
	oldKey := EmbyDirectoryScopeKey(*scope)
	changed, err := c.upgradeFrozenFile(&scope.Root)
	if err != nil {
		return false, err
	}
	if changed {
		if newKey := EmbyDirectoryScopeKey(*scope); newKey != oldKey {
			c.recordScopeKey(oldKey, newKey)
		}
	}
	return changed, nil
}

func (c *EmbyV74UpgradeContext) upgradeMetadataEnvelope(meta *EmbyMetadataEnvelope) (bool, error) {
	changed := false
	for i := range meta.DirectoryScopes {
		cScope, err := c.upgradeDirectoryScope(&meta.DirectoryScopes[i])
		if err != nil {
			return false, err
		}
		if cScope {
			changed = true
		}
	}
	for i := range meta.ExclusiveFiles {
		cFile, err := c.upgradeFrozenFile(&meta.ExclusiveFiles[i])
		if err != nil {
			return false, err
		}
		if cFile {
			changed = true
		}
	}
	for i := range meta.ScopedFiles {
		cFile, err := c.upgradeFrozenFile(&meta.ScopedFiles[i].File)
		if err != nil {
			return false, err
		}
		if cFile {
			changed = true
		}
		if next := c.MapScopeKey(meta.ScopedFiles[i].ScopeDirectoryKey); next != meta.ScopedFiles[i].ScopeDirectoryKey {
			meta.ScopedFiles[i].ScopeDirectoryKey = next
			changed = true
		}
	}
	return changed, nil
}

// UpgradeItemEvidencePayload 升级单条 EmbyItemEvidence 的 JSON 载荷与摘要键（不修改外层 BaseModel 列时间戳）。
// 若 evidence_key/identity_key 为真实加密摘要则同步重算；合成测试占位值保持原样。
func (c *EmbyV74UpgradeContext) UpgradeItemEvidencePayload(ev *EmbyItemEvidence, oldConfigKey string) (bool, error) {
	if ev == nil {
		return false, nil
	}
	origItemJSON := ev.ItemJSON
	origSourcesJSON := ev.SourcesJSON
	origFilesJSON := ev.FilesJSON
	origSidecarsJSON := ev.SidecarsJSON

	var (
		item            EmbyMediaItem
		oldItem         EmbyMediaItem
		itemChanged     bool
		files           []EmbyFrozenFile
		oldFiles        []EmbyFrozenFile
		filesChanged    bool
		sources         []EmbySnapshotSource
		oldSources      []EmbySnapshotSource
		sourcesChanged  bool
		sidecarsChanged bool
	)

	if strings.TrimSpace(origItemJSON) != "" {
		if err := json.Unmarshal([]byte(origItemJSON), &item); err != nil {
			return false, fmt.Errorf("解析历史媒体条目证据 item_json 失败：%w", err)
		}
		oldItem = item
		var err error
		itemChanged, err = upgradeV74EmbyMediaItem(&item)
		if err != nil {
			return false, err
		}
		if itemChanged {
			ev.ItemJSON = embyJSON(item)
		}
	}

	if strings.TrimSpace(origFilesJSON) != "" {
		if err := json.Unmarshal([]byte(origFilesJSON), &files); err != nil {
			return false, fmt.Errorf("解析历史冻结文件证据 files_json 失败：%w", err)
		}
		oldFiles = slices.Clone(files)
		for i := range files {
			fChanged, err := c.upgradeFrozenFile(&files[i])
			if err != nil {
				return false, err
			}
			if fChanged {
				filesChanged = true
			}
		}
		if filesChanged {
			ev.FilesJSON = embyJSON(files)
		}
	}

	if strings.TrimSpace(origSourcesJSON) != "" {
		if err := json.Unmarshal([]byte(origSourcesJSON), &sources); err != nil {
			return false, fmt.Errorf("解析历史媒体来源证据 sources_json 失败：%w", err)
		}
		oldSources = slices.Clone(sources)
		for i := range sources {
			if c.upgradeSnapshotSource(&sources[i]) {
				sourcesChanged = true
			}
		}
		if sourcesChanged {
			ev.SourcesJSON = embyJSON(sources)
		}
	}

	if trimmedSidecars := strings.TrimSpace(origSidecarsJSON); strings.HasPrefix(trimmedSidecars, "{") {
		var meta EmbyMetadataEnvelope
		if err := json.Unmarshal([]byte(trimmedSidecars), &meta); err != nil {
			return false, fmt.Errorf("解析历史旁车元数据证据 sidecars_json 失败：%w", err)
		}
		if meta.Version == 2 {
			var err error
			sidecarsChanged, err = c.upgradeMetadataEnvelope(&meta)
			if err != nil {
				return false, err
			}
			if sidecarsChanged {
				ev.SidecarsJSON = embyJSON(meta)
			}
		}
	}

	identityChanged := false
	if ev.IdentityKey != "" {
		if strings.TrimSpace(origItemJSON) != "" && ev.IdentityKey == EmbySnapshotIdentityKey(oldItem, oldFiles, oldSources) {
			if newIdentity := EmbySnapshotIdentityKey(item, files, sources); newIdentity != ev.IdentityKey {
				c.recordIdentityKey(ev.IdentityKey, newIdentity)
				ev.IdentityKey = newIdentity
				identityChanged = true
			}
		} else if mapped := c.MapIdentityKey(ev.IdentityKey); mapped != ev.IdentityKey {
			ev.IdentityKey = mapped
			identityChanged = true
		}
	}

	evidenceKeyChanged := false
	if ev.EvidenceKey != "" {
		matchesCurrentConfig := ev.EvidenceKey == EmbyEvidenceKey(ev.ConfigKey, origItemJSON, origSourcesJSON, origFilesJSON, origSidecarsJSON)
		matchesOldConfig := oldConfigKey != "" && oldConfigKey != ev.ConfigKey &&
			ev.EvidenceKey == EmbyEvidenceKey(oldConfigKey, origItemJSON, origSourcesJSON, origFilesJSON, origSidecarsJSON)
		if matchesCurrentConfig || matchesOldConfig {
			if newEvidenceKey := EmbyEvidenceKey(ev.ConfigKey, ev.ItemJSON, ev.SourcesJSON, ev.FilesJSON, ev.SidecarsJSON); newEvidenceKey != ev.EvidenceKey {
				ev.EvidenceKey = newEvidenceKey
				evidenceKeyChanged = true
			}
		}
	}

	return itemChanged || filesChanged || sourcesChanged || sidecarsChanged || identityChanged || evidenceKeyChanged, nil
}

// UpgradeObservationJSON 升级 media_server_webhook_records.observation_json 中的 expected_identity_key。
func (c *EmbyV74UpgradeContext) UpgradeObservationJSON(raw string) (string, bool, error) {
	if strings.TrimSpace(raw) == "" {
		return raw, false, nil
	}
	var refs []EmbyObservedRef
	if err := json.Unmarshal([]byte(raw), &refs); err != nil {
		return raw, false, fmt.Errorf("解析历史观察引用 observation_json 失败：%w", err)
	}
	changed := false
	for i := range refs {
		if next := c.MapIdentityKey(refs[i].IdentityKey); next != refs[i].IdentityKey {
			refs[i].IdentityKey = next
			changed = true
		}
	}
	if !changed {
		return raw, false, nil
	}
	return embyJSON(refs), true, nil
}

func (c *EmbyV74UpgradeContext) upgradeDeletionSupplement(supp *EmbyDeletionSupplement) (bool, error) {
	changed := c.upgradeSnapshotSource(&supp.Source)
	fileChanged, err := c.upgradeFrozenFile(&supp.File)
	if err != nil {
		return false, err
	}
	return changed || fileChanged, nil
}

func (c *EmbyV74UpgradeContext) upgradeDeletionInput(input *EmbyDeletionInput, oldConfigKey string) (bool, error) {
	changed := false
	for i := range input.Owners {
		owner := &input.Owners[i]
		itemChanged, err := upgradeV74EmbyMediaItem(&owner.Item)
		if err != nil {
			return false, err
		}
		if itemChanged {
			changed = true
		}
		for _, ptr := range []*int64{&owner.Evidence.CreatedAt, &owner.Evidence.UpdatedAt} {
			cScaled, err := scaleV74Int64Ptr(ptr)
			if err != nil {
				return false, err
			}
			if cScaled {
				changed = true
			}
		}
		evChanged, err := c.UpgradeItemEvidencePayload(&owner.Evidence, oldConfigKey)
		if err != nil {
			return false, err
		}
		if evChanged {
			changed = true
		}
		for j := range owner.Files {
			fChanged, err := c.upgradeFrozenFile(&owner.Files[j])
			if err != nil {
				return false, err
			}
			if fChanged {
				changed = true
			}
		}
		for j := range owner.Links {
			for _, ptr := range []*int64{&owner.Links[j].CreatedAt, &owner.Links[j].UpdatedAt} {
				cScaled, err := scaleV74Int64Ptr(ptr)
				if err != nil {
					return false, err
				}
				if cScaled {
					changed = true
				}
			}
		}
	}
	for i := range input.DirectoryScopes {
		sChanged, err := c.upgradeDirectoryScope(&input.DirectoryScopes[i])
		if err != nil {
			return false, err
		}
		if sChanged {
			changed = true
		}
	}
	for i := range input.Sidecars {
		fChanged, err := c.upgradeFrozenFile(&input.Sidecars[i])
		if err != nil {
			return false, err
		}
		if fChanged {
			changed = true
		}
	}
	for i := range input.DirectoryVideos {
		fChanged, err := c.upgradeFrozenFile(&input.DirectoryVideos[i])
		if err != nil {
			return false, err
		}
		if fChanged {
			changed = true
		}
	}
	for i := range input.ScopedFiles {
		fChanged, err := c.upgradeFrozenFile(&input.ScopedFiles[i].File)
		if err != nil {
			return false, err
		}
		if fChanged {
			changed = true
		}
		if next := c.MapScopeKey(input.ScopedFiles[i].ScopeDirectoryKey); next != input.ScopedFiles[i].ScopeDirectoryKey {
			input.ScopedFiles[i].ScopeDirectoryKey = next
			changed = true
		}
	}
	for i := range input.CandidateKeys {
		if next := c.MapFileKey(input.CandidateKeys[i]); next != input.CandidateKeys[i] {
			input.CandidateKeys[i] = next
			changed = true
		}
	}
	return changed, nil
}

func (c *EmbyV74UpgradeContext) upgradeDeletionTargetPrimary(target *EmbyDeletionTarget) (bool, error) {
	oldKey := EmbyDeletionTargetKey(*target)
	changed := false
	for i := range target.SourceBindings {
		sChanged, err := c.upgradeDeletionSupplement(&target.SourceBindings[i])
		if err != nil {
			return false, err
		}
		if sChanged {
			changed = true
		}
	}
	if target.Directory != nil {
		dChanged, err := c.upgradeDirectoryScope(target.Directory)
		if err != nil {
			return false, err
		}
		if dChanged {
			changed = true
		}
	}
	fChanged, err := c.upgradeFrozenFile(&target.File)
	if err != nil {
		return false, err
	}
	if fChanged {
		changed = true
	}
	for i := range target.DirectoryVideos {
		vChanged, err := upgradeV74EmbyRemoteFile(&target.DirectoryVideos[i])
		if err != nil {
			return false, err
		}
		if vChanged {
			changed = true
		}
	}
	if target.Key != "" {
		newKey := EmbyDeletionTargetKey(*target)
		if target.Key == oldKey && newKey != oldKey {
			c.recordTargetKey(oldKey, newKey)
			target.Key = newKey
			changed = true
		} else if mapped := c.MapTargetKey(target.Key); mapped != target.Key {
			target.Key = mapped
			changed = true
		}
	}
	return changed, nil
}

func (c *EmbyV74UpgradeContext) upgradeDeletionTargetLinks(target *EmbyDeletionTarget) bool {
	changed := false
	for i := range target.CoveredKeys {
		if next := c.MapTargetKey(target.CoveredKeys[i]); next != target.CoveredKeys[i] {
			target.CoveredKeys[i] = next
			changed = true
		}
	}
	if next := c.MapTargetKey(target.CoveredBy); next != target.CoveredBy {
		target.CoveredBy = next
		changed = true
	}
	return changed
}

// UpgradeDeletionInputJSON 升级 media_server_webhook_records.input_json 中的冻结时间戳与摘要键。
// 若无任何需升级字段，原样返回 raw（不破坏测试夹具中的未知扩展字段）。
func (c *EmbyV74UpgradeContext) UpgradeDeletionInputJSON(raw string, oldConfigKey string) (string, bool, error) {
	if strings.TrimSpace(raw) == "" {
		return raw, false, nil
	}
	var input EmbyDeletionInput
	if err := json.Unmarshal([]byte(raw), &input); err != nil {
		return raw, false, fmt.Errorf("解析历史删除输入 input_json 失败：%w", err)
	}
	changed, err := c.upgradeDeletionInput(&input, oldConfigKey)
	if err != nil {
		return raw, false, err
	}
	if !changed {
		return raw, false, nil
	}
	return embyJSON(input), true, nil
}

// UpgradeDeletionPlanJSON 升级 media_server_webhook_records.plan_json 中的冻结输入、补查来源与目标键。
// 采用两遍目标扫描确保目录 target 与成员 target 无论声明顺序如何均同步更新 covered_keys / covered_by。
func (c *EmbyV74UpgradeContext) UpgradeDeletionPlanJSON(raw string, oldConfigKey string) (string, bool, error) {
	if strings.TrimSpace(raw) == "" {
		return raw, false, nil
	}
	var plan EmbyDeletionPlan
	if err := json.Unmarshal([]byte(raw), &plan); err != nil {
		return raw, false, fmt.Errorf("解析历史删除计划 plan_json 失败：%w", err)
	}
	changed, err := c.upgradeDeletionInput(&plan.Input, oldConfigKey)
	if err != nil {
		return raw, false, err
	}
	for i := range plan.Supplements {
		sChanged, err := c.upgradeDeletionSupplement(&plan.Supplements[i])
		if err != nil {
			return raw, false, err
		}
		if sChanged {
			changed = true
		}
	}
	for i := range plan.Targets {
		tChanged, err := c.upgradeDeletionTargetPrimary(&plan.Targets[i])
		if err != nil {
			return raw, false, err
		}
		if tChanged {
			changed = true
		}
	}
	for i := range plan.Targets {
		if c.upgradeDeletionTargetLinks(&plan.Targets[i]) {
			changed = true
		}
	}
	if !changed {
		return raw, false, nil
	}
	return embyJSON(plan), true, nil
}

// UpgradeWebhookTargetJSON 升级 media_server_webhook_targets.target_json 与 target_key。
func (c *EmbyV74UpgradeContext) UpgradeWebhookTargetJSON(raw string, currentTargetKey string) (string, string, bool, error) {
	if strings.TrimSpace(raw) == "" {
		nextKey := c.MapTargetKey(currentTargetKey)
		return raw, nextKey, nextKey != currentTargetKey, nil
	}
	var target EmbyDeletionTarget
	if err := json.Unmarshal([]byte(raw), &target); err != nil {
		return raw, currentTargetKey, false, fmt.Errorf("解析历史删除目标 target_json 失败：%w", err)
	}
	oldKey := EmbyDeletionTargetKey(target)
	changed1, err := c.upgradeDeletionTargetPrimary(&target)
	if err != nil {
		return raw, currentTargetKey, false, err
	}
	changed2 := c.upgradeDeletionTargetLinks(&target)
	targetChanged := changed1 || changed2

	nextKey := currentTargetKey
	if currentTargetKey != "" {
		newKey := EmbyDeletionTargetKey(target)
		if currentTargetKey == oldKey && newKey != oldKey {
			c.recordTargetKey(oldKey, newKey)
			nextKey = newKey
		} else if mapped := c.MapTargetKey(currentTargetKey); mapped != currentTargetKey {
			nextKey = mapped
		}
	}
	nextJSON := raw
	if targetChanged {
		nextJSON = embyJSON(target)
	}
	return nextJSON, nextKey, targetChanged || nextKey != currentTargetKey, nil
}
