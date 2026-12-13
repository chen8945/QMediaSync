package models

import (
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
)

var (
	ErrEmbySnapshotStale     = errors.New("媒体服务器索引读取版本已失效")
	ErrEmbyItemDeleted       = errors.New("媒体条目等待删除核验")
	ErrEmbyIdentityAmbiguous = errors.New("媒体物理来源身份不明确")
	ErrEmbyDeleteUnverified  = errors.New("媒体服务器删除等待身份或原条目核验")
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

// EmbySTRMReference 冻结 Emby 实际引用；不替代 QMS 管理路径。
// SyncPathID 表示已绑定文件或用户声明的结构归属；AutoSyncPathID 只证明本地定位根。
type EmbySTRMReference struct {
	EmbyPath         string `json:"emby_path"`
	EmbyRoot         string `json:"emby_root,omitempty"`
	LocalPath        string `json:"local_path,omitempty"`
	LocalRoot        string `json:"local_root,omitempty"`
	SyncPathID       uint   `json:"sync_path_id,omitempty"`
	AutoSyncPathID   uint   `json:"auto_sync_path_id,omitempty"`
	AutoRootIdentity string `json:"auto_root_identity,omitempty"`
	Reason           string `json:"reason,omitempty"`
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

// LockEmbyIndexStateTx 在事务内取得并锁定媒体服务器索引状态行。
func LockEmbyIndexStateTx(tx *gorm.DB, kind MediaServerType) (*EmbyIndexState, error) {
	return lockEmbyIndexState(tx, kind)
}

func lockEmbyIndexState(tx *gorm.DB, kind MediaServerType) (*EmbyIndexState, error) {
	if err := kind.Validate(); err != nil {
		return nil, err
	}
	selectState := func() (*EmbyIndexState, error) {
		var state EmbyIndexState
		query := tx
		if tx.Dialector.Name() == "postgres" {
			// PostgreSQL 用行级排他锁序列化索引水位写路径，避免无效 UPDATE +0 产生 WAL 与 MVCC 死元组膨胀。
			// SQLite 全仓固定单连接池（SetMaxOpenConns(1)），事务本身已天然串行。
			query = query.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := query.Where("media_server_type = ?", kind).Take(&state).Error; err != nil {
			return nil, err
		}
		return &state, nil
	}
	state, err := selectState()
	if err == nil {
		return state, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&EmbyIndexState{MediaServerType: kind}).Error; err != nil {
		return nil, err
	}
	return selectState()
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

// EmbyAutoRootIdentity 计算自动推导 STRM 引用所使用的同步根身份摘要。
func EmbyAutoRootIdentity(root SyncPath, accountIdentity string) string {
	if root.ID == 0 || accountIdentity == "" {
		return ""
	}
	return embyDigest([]any{
		root.ID, root.CreatedAt, root.SourceType, root.AccountId, accountIdentity,
		root.GetFullLocalPath(), root.RemotePath, root.BaseCid,
	})
}

// EmbySnapshotIdentityKey 计算媒体条目的物理来源身份摘要，用于判断代际变化。
func EmbySnapshotIdentityKey(item EmbyMediaItem, files []EmbyFrozenFile, sources []EmbySnapshotSource) string {
	identity := []any{item.ItemId, item.Path, item.DateCreated, files}
	unbound := []EmbySnapshotSource{}
	for _, source := range sources {
		if source.SyncFileID == 0 {
			source.Path, source.PickCode = sanitizeEmbyEvidencePath(source.Path), sanitizeEmbyEvidencePath(source.PickCode)
			unbound = append(unbound, source)
		}
	}
	if len(unbound) != 0 {
		slices.SortFunc(unbound, func(a, b EmbySnapshotSource) int {
			return strings.Compare(embyJSON(a), embyJSON(b))
		})
		identity = append(identity, unbound)
	}
	return embyDigest(identity)
}

// EmbyEvidenceKey 计算不可变证据行的内容摘要键。
func EmbyEvidenceKey(configKey, itemJSON, sourcesJSON, filesJSON, sidecarsJSON string) string {
	return embyDigest([]string{configKey, itemJSON, sourcesJSON, filesJSON, sidecarsJSON})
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

// EmbyPathWithin 判断本地路径是否位于指定根路径之下。
func EmbyPathWithin(root, target string) bool {
	return embyPathWithin(root, target)
}

// EmbyRemoteDirectory 规范化并校验远端目录路径。
func EmbyRemoteDirectory(directory string) (string, bool) {
	return embyRemoteDirectory(directory)
}

// EmbyRemoteDirectoriesMatch 判断两个远端目录在目标来源语义下是否表示同一目录。
func EmbyRemoteDirectoriesMatch(source SourceType, left, right string) bool {
	return embyRemoteDirectoriesMatch(source, left, right)
}

// EmbyRemotePathWithin 判断远端路径是否位于指定远端根路径之下。
func EmbyRemotePathWithin(source SourceType, root, remote string) bool {
	return embyRemotePathWithin(source, root, remote)
}

// ParseEmbyItemID 解析传统 Emby 正整数条目 ID。
func ParseEmbyItemID(id string) (int64, error) {
	return parseEmbyItemID(id)
}

// ParseEmbySnapshotItemID 接受原数字 ID 和 Jellyfin GUID，保持两端物理身份规则一致。
func ParseEmbySnapshotItemID(id string) (int64, error) {
	return parseEmbySnapshotItemID(id)
}

// ParseMediaLibraryItemID 按媒体服务器类型校验并解析条目 ID。
func ParseMediaLibraryItemID(kind MediaServerType, id string) (int64, error) {
	return parseMediaLibraryItemID(kind, id)
}

// EmbyJSON 将结构序列化为紧凑 JSON 字符串。
func EmbyJSON(value any) string {
	return embyJSON(value)
}

// EmbyDigest 计算规范化结构数据的稳定摘要。
func EmbyDigest(value any) string {
	return embyDigest(value)
}

// SanitizeEmbyEvidencePath 去除历史证据中的 URL 凭据。
func SanitizeEmbyEvidencePath(value string) string {
	return sanitizeEmbyEvidencePath(value)
}

// RedactEmbySnapshotError 去除错误消息中的 URL 凭据。
func RedactEmbySnapshotError(message string) string {
	return redactEmbySnapshotError(message)
}

var embyErrorURLPattern = regexp.MustCompile(`(?i)https?://[^\s"<>]+`)

func redactEmbySnapshotError(message string) string {
	return embyErrorURLPattern.ReplaceAllStringFunc(message, func(value string) string {
		return sanitizeEmbyEvidencePath(value)
	})
}

// SyncFileLookupKey 返回 SyncFile 在媒体服务器关联和历史证据中的兼容查找键：
// 115 使用 v115_pick_code，百度网盘使用 remote_object_id (fs_id)，其他来源为空。
func SyncFileLookupKey(file SyncFile) string {
	return syncFileLookupKey(file)
}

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

// SyncFileFrozenHashes 将 v75 SyncFile 拆位后的对象 ID 与哈希映射回 EmbyFrozenFile 兼容字段。
func SyncFileFrozenHashes(file SyncFile) (sha1, openlistObjectID, openlistSHA1, openlistMD5 string) {
	return syncFileFrozenHashes(file)
}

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

// EmbyFrozenMatchesLedger 判断冻结文件证据与当前账本行是否具有一致的逻辑位置与内容摘要。
func EmbyFrozenMatchesLedger(file EmbyFrozenFile, row SyncFile) bool {
	return embyFrozenMatchesLedger(file, row)
}

func embyFrozenMatchesLedger(file EmbyFrozenFile, row SyncFile) bool {
	sha1, openlistObjectID, openlistSHA1, openlistMD5 := syncFileFrozenHashes(row)
	return file.Reason == "" && row.ID != 0 && file.SyncFileID == row.ID && file.FileCreatedAt == row.CreatedAt && file.SyncPathID == row.SyncPathId && file.AccountID == row.AccountId && file.SourceType == row.SourceType && file.FileID == row.FileId && file.ParentID == row.ParentId && file.FileName == row.FileName && file.Path == row.RemoteDirPath && sameSyncFileLocalPath(file.LocalFilePath, row.LocalFilePath) && file.PickCode == sanitizeEmbyEvidencePath(syncFileLookupKey(row)) && file.SHA1 == sha1 && file.OpenlistObjectID == openlistObjectID && file.OpenlistSHA1 == openlistSHA1 && file.OpenlistMD5 == openlistMD5 && file.FileSize == row.FileSize && file.MTime == row.ModifiedAt
}

// UpsertEmbyMediaItemTx 在事务内按 (media_server_type, item_id) 写入或更新媒体条目基础字段。
func UpsertEmbyMediaItemTx(tx *gorm.DB, item *EmbyMediaItem) error {
	return upsertEmbyMediaItem(tx, item)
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

func parseMediaLibraryItemID(kind MediaServerType, id string) (int64, error) {
	if err := kind.Validate(); err != nil {
		return 0, err
	}
	return parseEmbySnapshotItemID(id)
}
