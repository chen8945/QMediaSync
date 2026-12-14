package models

import "gorm.io/gorm"

// Migrator 保存当前数据库结构版本号。
type Migrator struct {
	BaseModel
	SchemaVersion int `gorm:"column:schema_version" json:"schema_version"` // 数据库结构版本号
}

// MaxVersionCode 是当前程序支持的数据库结构版本号。
var MaxVersionCode = 75

// MinSupportedOnlineUpgradeVersion 是支持直接在线升级的最低旧数据库版本。
const MinSupportedOnlineUpgradeVersion = 74

const (
	ActiveDownloadTaskUniqueIndexName         = "idx_download_tasks_active_target"
	ActiveUploadTaskUniqueIndexName           = "idx_upload_tasks_active_target"
	UploadTaskPendingSourceCleanupIndexName   = "idx_upload_tasks_pending_source_cleanup"
	DirectoryUploadProcessedTaskRuleIndexName = "idx_dup_upload_task_rule"
	StrmGenerationActivePathNameIndexName     = "idx_strm_gen_active_path_name"
	AccountNameUniqueIndexName                = "idx_accounts_name"
	AccountUserIDUniqueIndexName              = "idx_accounts_provider_user_id"

	activeDownloadTaskUniqueIndexName = ActiveDownloadTaskUniqueIndexName
	activeUploadTaskUniqueIndexName   = ActiveUploadTaskUniqueIndexName
	accountNameUniqueIndexName        = AccountNameUniqueIndexName
	accountUserIDUniqueIndexName      = AccountUserIDUniqueIndexName
)

// AllTables 注册 v75 全量 54 张持久化表模型。
var AllTables = []any{
	Migrator{}, DirectoryOperation{},
	BackupConfig{}, BackupRecord{},
	ApiKey{}, UserSession{}, Settings{}, FnosProxyConfig{}, Sync{}, User{}, Account{},
	SyncPath{}, SyncFile{}, SyncRootEvidence{}, SyncPathScrapePath{}, DirectoryUploadRule{}, DirectoryUploadProcessedFile{}, SyncPathIdempotencyRecord{},
	ScrapeSettings{}, ScrapePath{}, MovieCategory{}, TvShowCategory{}, ScrapePathCategory{},
	ScrapeMediaFile{}, Media{}, MediaSeason{}, MediaEpisode{}, ScrapeStrmPath{},
	RequestStat{}, MediaServerConfig{}, EmbyMediaItem{}, EmbyMediaSyncFile{}, EmbyLibrary{}, EmbyLibrarySyncPath{}, EmbyLibraryRefreshTask{},
	EmbyIndexState{}, EmbyItemState{}, EmbyItemEvidence{}, EmbyWebhookRecord{}, EmbyWebhookTarget{}, EmbyObservedEvidenceIndex{}, EmbyItemMembership{},
	DbDownloadTask{}, DbUploadTask{}, UploadSession{}, StrmGenerationTask{}, StrmWebhookRequest{}, NotificationChannel{}, TelegramChannelConfig{}, MeoWChannelConfig{}, BarkChannelConfig{},
	ServerChanChannelConfig{}, CustomWebhookChannelConfig{}, NotificationRule{},
}

func (*Migrator) TableName() string {
	return "migrator"
}

// SyncFileLocalPathFoldSQL 与索引共用表达式，两库均与 Windows 内存比较共用文件名规则。
func SyncFileLocalPathFoldSQL(dbConn *gorm.DB) string {
	if dbConn.Dialector.Name() == "sqlite" {
		return "qms_windows_path_key_v2(local_file_path)"
	}
	return `qms_windows_path_key(local_file_path) COLLATE "C"`
}
