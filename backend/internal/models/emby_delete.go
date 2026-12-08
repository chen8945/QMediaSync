package models

import (
	"time"

	"gorm.io/gorm"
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
