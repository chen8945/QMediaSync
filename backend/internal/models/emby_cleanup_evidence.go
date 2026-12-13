package models

// EmbyCleanupPolicy 在收件时冻结删除范围和执行方式；只接受版本 2。
type EmbyCleanupPolicy struct {
	Version int `json:"version"`
}

// CurrentEmbyCleanupPolicy 仅用于新收件，授权可信媒体目录内容和共同文件批次。
func CurrentEmbyCleanupPolicy() EmbyCleanupPolicy { return EmbyCleanupPolicy{Version: 2} }

// AllowsJointBatch 表示视频和专属旁车可以一起提交，部分成功仍须逐项恢复。
func (p EmbyCleanupPolicy) AllowsJointBatch() bool { return p.Version == 2 }

// AllowsDirectoryContent 表示未知内容可随已证明归属的媒体目录删除。
func (p EmbyCleanupPolicy) AllowsDirectoryContent() bool { return p.Version == 2 }

// EmbyDirectoryAncestor 保留真实云端父子链；Path 是该目录本身的路径。
type EmbyDirectoryAncestor struct {
	Name     string `json:"file_name,omitempty"` // 仅原始组件无法用平面路径表达时保留。
	FileID   string `json:"file_id"`
	ParentID string `json:"parent_id"`
	Path     string `json:"path"`
}

// EmbyDirectoryScope 是删除前观察到的媒体目录角色及对象身份，不是目录名推断。
// Root.Path 是父路径，Root.FileName 是目录名；目录 mtime 不作为不可变代际。
type EmbyDirectoryScope struct {
	Root         EmbyFrozenFile          `json:"root"`
	MediaType    string                  `json:"media_type"`
	ItemID       string                  `json:"item_id"`
	LocalPath    string                  `json:"local_path"`
	EvidenceKind string                  `json:"evidence_kind"`
	SeasonNumber *int                    `json:"season_number,omitempty"`
	Ancestors    []EmbyDirectoryAncestor `json:"ancestors"`
}

// EmbyScopedFile 保存独立位于媒体根之外的明确元数据，例如剧根的本季海报。
type EmbyScopedFile struct {
	File              EmbyFrozenFile `json:"file"`
	ScopeType         string         `json:"scope_type"`
	ScopeItemID       string         `json:"scope_item_id"`
	ScopeDirectoryKey string         `json:"scope_directory_key"`
}

// EmbyMetadataEnvelope 在 sidecars_json 中保存版本化的元数据证据。
type EmbyMetadataEnvelope struct {
	Version          int                  `json:"version"`
	ExclusiveFiles   []EmbyFrozenFile     `json:"exclusive_files"`
	ScopedFiles      []EmbyScopedFile     `json:"scoped_files"`
	DirectoryScopes  []EmbyDirectoryScope `json:"directory_scopes"`
	MediaDirectories []EmbyMediaDirectory `json:"media_directories,omitempty"`
}

// EmbyMediaDirectory 记录由原生祖先或受管文件证据确认的媒体目录角色，尚未取得云端删除能力。
type EmbyMediaDirectory struct {
	ItemID       string `json:"item_id"`
	MediaType    string `json:"media_type"`
	LocalPath    string `json:"local_path"`
	SeasonNumber *int   `json:"season_number,omitempty"`
	EvidenceKind string `json:"evidence_kind,omitempty"`
}

// EmbyDirectoryScopeKey 对目录角色和固定对象去重，不按目录 mtime 或未知子项取键。
func EmbyDirectoryScopeKey(scope EmbyDirectoryScope) string {
	file := scope.Root
	return embyDigest([]any{file.SourceType, file.AccountID, file.AccountIdentity, file.SyncPathID, file.FileID, file.ParentID, file.Path, file.FileName, scope.MediaType, scope.ItemID})
}
