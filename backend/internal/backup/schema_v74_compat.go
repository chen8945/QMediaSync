package backup

import (
	"fmt"
	"slices"
	"time"

	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
)

// logicalModelNamer 允许冻结的旧版本影子模型覆盖清单中的逻辑模型名和旧 JSON 文件名。
type logicalModelNamer interface {
	LogicalModelName() string
}

// legacyV74DropTableNames 列出 v75 中已更名或合并的 19 张旧表（不包含 backup_record / backup_records）。
// 恢复前若目标库残留这些旧表名则安全清理；backup_records 永不删除，backup_record 仅在 backup_records 已存在时清理。
var legacyV74DropTableNames = []string{
	"account",
	"backup_config",
	"fnos_proxy_config",
	"db_download_tasks",
	"db_upload_tasks",
	"emby_config",
	"jellyfin_config",
	"emby_media_items",
	"emby_media_sync_files",
	"emby_libraries",
	"emby_library_sync_paths",
	"emby_library_refresh_tasks",
	"emby_index_states",
	"emby_item_states",
	"emby_item_evidences",
	"emby_webhook_records",
	"emby_webhook_targets",
	"emby_observed_evidence_indices",
	"emby_item_memberships",
}

// retiredV74LogicalColumns 是 v74（及 v67–v73）逻辑备份清单中声明的 5 张表历史退休列。
// v75 物理删除了全部退休列，仅旧版本逻辑归档预检时按此规则比对 manifest.Excluded。
func retiredV74LogicalColumns(table string) []string {
	switch table {
	case "emby_media_items":
		return []string{"emby_data"}
	case "backup_config":
		return []string{"maintenance_mode", "maintenance_mode_time"}
	case "settings":
		return []string{"bai_du_pan_qps", "bai_du_pan_qpm", "bai_du_pan_qph", "bai_du_pan_qpt"}
	case "sync_paths":
		return []string{"baidu_sync_method"}
	case "fnos_proxy_config":
		return []string{"listen_port", "https_enabled", "https_port"}
	default:
		return nil
	}
}

// legacyV74RestoreEntry 描述一个冻结的 v74 逻辑模型及其旧版 v1 无清单 JSON 文件名（不含 .json）。
type legacyV74RestoreEntry struct {
	modelName string
	model     any
}

// logicalTablesV74 按当前 models.AllTables 的注册顺序投影出冻结的 v74 逻辑表清单与排除项。
// 当测试缩减或扩展 models.AllTables（如加入测试表）时，自动保持一致投影。
func logicalTablesV74(database *gorm.DB) ([]logicalTable, []logicalExclusion, error) {
	var tables []logicalTable
	var excluded []logicalExclusion
	seen := make(map[string]bool)

	appendTable := func(model any) error {
		table, err := describeLogicalTable(database, model)
		if err != nil {
			return err
		}
		if seen[table.Name] {
			return fmt.Errorf("v74 备份表重复注册：%s", table.Name)
		}
		seen[table.Name] = true
		tables = append(tables, table)
		for _, column := range retiredV74LogicalColumns(table.Name) {
			if slices.ContainsFunc(table.Columns, func(current logicalColumn) bool { return current.Name == column }) {
				continue
			}
			excluded = append(excluded, logicalExclusion{
				Name:   table.Name,
				Column: column,
				Reason: "retired column is no longer used by the application",
			})
		}
		return nil
	}

	appendExcluded := func(name, reason string) error {
		if seen[name] {
			return fmt.Errorf("v74 排除表重复注册：%s", name)
		}
		seen[name] = true
		excluded = append(excluded, logicalExclusion{Name: name, Reason: reason})
		return nil
	}

	for _, model := range models.AllTables {
		switch model.(type) {
		case models.DirectoryOperation, *models.DirectoryOperation:
			if err := appendExcluded("directory_operations", "pending directory operations are local to the running instance"); err != nil {
				return nil, nil, err
			}
		case models.UserSession, *models.UserSession:
			if err := appendExcluded("user_sessions", "browser sessions are cleared on restore"); err != nil {
				return nil, nil, err
			}
		case models.EmbyObservedEvidenceIndex, *models.EmbyObservedEvidenceIndex:
			if err := appendExcluded("emby_observed_evidence_indices", "derived index is rebuilt on restore"); err != nil {
				return nil, nil, err
			}
		case models.EmbyItemMembership, *models.EmbyItemMembership:
			if err := appendExcluded("emby_item_memberships", "derived index is rebuilt on restore"); err != nil {
				return nil, nil, err
			}
		default:
			for _, v74Model := range projectV75ModelToV74Models(model) {
				if err := appendTable(v74Model); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	return tables, excluded, nil
}

// legacyV74RestoreEntries 为 v1 无清单旧 JSON 归档（v66–v74）返回按 models.AllTables 投影的冻结模型入口。
func legacyV74RestoreEntries() []legacyV74RestoreEntry {
	entries := make([]legacyV74RestoreEntry, 0, len(models.AllTables)+1)
	for _, model := range models.AllTables {
		if restoreRebuildsModel(model) {
			continue
		}
		for _, v74Model := range projectV75ModelToV74Models(model) {
			entries = append(entries, legacyV74RestoreEntry{
				modelName: logicalModelNameFor(v74Model),
				model:     v74Model,
			})
		}
	}
	return entries
}

// projectV75ModelToV74Models 将单个 v75 注册模型映射为一个或多个冻结的 v74 模型。
// 未纳入 v75 变更的测试模型（如 backupTestItem）原样透传。
func projectV75ModelToV74Models(model any) []any {
	switch model.(type) {
	case models.Migrator, *models.Migrator:
		return []any{&v74Migrator{}}
	case models.BackupConfig, *models.BackupConfig:
		return []any{&v74BackupConfig{}}
	case models.BackupRecord, *models.BackupRecord:
		return []any{&v74BackupRecord{}}
	case models.ApiKey, *models.ApiKey:
		return []any{&v74ApiKey{}}
	case models.Settings, *models.Settings:
		return []any{&v74Settings{}}
	case models.FnosProxyConfig, *models.FnosProxyConfig:
		return []any{&v74FnosProxyConfig{}}
	case models.Sync, *models.Sync:
		return []any{&v74Sync{}}
	case models.User, *models.User:
		return []any{&v74User{}}
	case models.Account, *models.Account:
		return []any{&v74Account{}}
	case models.SyncPath, *models.SyncPath:
		return []any{&v74SyncPath{}}
	case models.SyncFile, *models.SyncFile:
		return []any{&v74SyncFile{}}
	case models.DirectoryUploadRule, *models.DirectoryUploadRule:
		return []any{&v74DirectoryUploadRule{}}
	case models.DirectoryUploadProcessedFile, *models.DirectoryUploadProcessedFile:
		return []any{&v74DirectoryUploadProcessedFile{}}
	case models.ScrapeSettings, *models.ScrapeSettings:
		return []any{&v74ScrapeSettings{}}
	case models.ScrapePath, *models.ScrapePath:
		return []any{&v74ScrapePath{}}
	case models.MovieCategory, *models.MovieCategory:
		return []any{&v74MovieCategory{}}
	case models.TvShowCategory, *models.TvShowCategory:
		return []any{&v74TvShowCategory{}}
	case models.ScrapePathCategory, *models.ScrapePathCategory:
		return []any{&v74ScrapePathCategory{}}
	case models.ScrapeMediaFile, *models.ScrapeMediaFile:
		return []any{&v74ScrapeMediaFile{}}
	case models.Media, *models.Media:
		return []any{&v74Media{}}
	case models.MediaEpisode, *models.MediaEpisode:
		return []any{&v74MediaEpisode{}}
	case models.ScrapeStrmPath, *models.ScrapeStrmPath:
		return []any{&v74ScrapeStrmPath{}}
	case models.RequestStat, *models.RequestStat:
		return []any{&v74RequestStat{}}
	case models.MediaServerConfig, *models.MediaServerConfig:
		return []any{&v74EmbyConfig{}, &v74JellyfinConfig{}}
	case models.EmbyMediaItem, *models.EmbyMediaItem:
		return []any{&v74EmbyMediaItem{}}
	case models.EmbyMediaSyncFile, *models.EmbyMediaSyncFile:
		return []any{&v74EmbyMediaSyncFile{}}
	case models.EmbyLibrary, *models.EmbyLibrary:
		return []any{&v74EmbyLibrary{}}
	case models.EmbyLibrarySyncPath, *models.EmbyLibrarySyncPath:
		return []any{&v74EmbyLibrarySyncPath{}}
	case models.EmbyLibraryRefreshTask, *models.EmbyLibraryRefreshTask:
		return []any{&v74EmbyLibraryRefreshTask{}}
	case models.EmbyIndexState, *models.EmbyIndexState:
		return []any{&v74EmbyIndexState{}}
	case models.EmbyItemState, *models.EmbyItemState:
		return []any{&v74EmbyItemState{}}
	case models.EmbyItemEvidence, *models.EmbyItemEvidence:
		return []any{&v74EmbyItemEvidence{}}
	case models.EmbyWebhookRecord, *models.EmbyWebhookRecord:
		return []any{&v74EmbyWebhookRecord{}}
	case models.EmbyWebhookTarget, *models.EmbyWebhookTarget:
		return []any{&v74EmbyWebhookTarget{}}
	case models.DbDownloadTask, *models.DbDownloadTask:
		return []any{&v74DbDownloadTask{}}
	case models.DbUploadTask, *models.DbUploadTask:
		return []any{&v74DbUploadTask{}}
	case models.StrmGenerationTask, *models.StrmGenerationTask:
		return []any{&v74StrmGenerationTask{}}
	case models.StrmWebhookRequest, *models.StrmWebhookRequest:
		return nil
	case models.NotificationChannel, *models.NotificationChannel:
		return []any{&v74NotificationChannel{}}
	case models.TelegramChannelConfig, *models.TelegramChannelConfig:
		return []any{&v74TelegramChannelConfig{}}
	case models.MeoWChannelConfig, *models.MeoWChannelConfig:
		return []any{&v74MeoWChannelConfig{}}
	case models.BarkChannelConfig, *models.BarkChannelConfig:
		return []any{&v74BarkChannelConfig{}}
	case models.ServerChanChannelConfig, *models.ServerChanChannelConfig:
		return []any{&v74ServerChanChannelConfig{}}
	case models.CustomWebhookChannelConfig, *models.CustomWebhookChannelConfig:
		return []any{&v74CustomWebhookChannelConfig{}}
	case models.NotificationRule, *models.NotificationRule:
		return []any{&v74NotificationRule{}}
	default:
		return []any{model}
	}
}

func logicalModelNameFor(model any) string {
	if namer, ok := model.(logicalModelNamer); ok {
		return namer.LogicalModelName()
	}
	return helpers.GetStructName(model)
}

// ============================================================================
// 冻结的 v74 逻辑模型影子定义（字段顺序、类型、GORM/JSON Tag 与 ae179769 完全一致）
// ============================================================================

type v74Migrator struct {
	models.BaseModel
	VersionCode int `json:"version_code"`
}

func (v74Migrator) TableName() string        { return "migrator" }
func (v74Migrator) LogicalModelName() string { return "Migrator" }

type v74BackupConfig struct {
	models.BaseModel
	BackupEnabled   int    `json:"backup_enabled" gorm:"default:0"`
	BackupCron      string `json:"backup_cron"`
	BackupPath      string `json:"backup_path"`
	BackupRetention int    `json:"backup_retention" gorm:"default:7"`
	BackupMaxCount  int    `json:"backup_max_count" gorm:"default:10"`
	BackupCompress  int    `json:"backup_compress" gorm:"default:1"`
}

func (v74BackupConfig) TableName() string        { return "backup_config" }
func (v74BackupConfig) LogicalModelName() string { return "BackupConfig" }

type v74BackupRecord struct {
	models.BaseModel
	TaskID           uint    `json:"task_id"`
	Status           string  `json:"status"`
	FilePath         string  `json:"file_path"`
	FileSize         int64   `json:"file_size"`
	DatabaseSize     int64   `json:"database_size"`
	TableCount       int     `json:"table_count"`
	BackupDuration   int64   `json:"backup_duration"`
	BackupType       string  `json:"backup_type"`
	CreatedReason    string  `json:"created_reason"`
	FailureReason    string  `json:"failure_reason"`
	CompressionRatio float64 `json:"compression_ratio"`
	IsCompressed     int     `json:"is_compressed"`
	CompletedAt      int64   `json:"completed_at"`
}

func (v74BackupRecord) TableName() string        { return "backup_record" }
func (v74BackupRecord) LogicalModelName() string { return "BackupRecord" }

type v74User struct {
	models.BaseModel
	SingletonKey           uint8  `gorm:"uniqueIndex;not null;default:1" json:"-"`
	Username               string `gorm:"unique;not null" json:"username"`
	Password               string `gorm:"not null" json:"-"`
	TwoFactorEnabled       bool   `gorm:"default:false" json:"two_factor_enabled"`
	TwoFactorSecret        string `gorm:"type:text" json:"-"`
	TwoFactorPendingSecret string `gorm:"type:text" json:"-"`
}

func (v74User) TableName() string        { return "users" }
func (v74User) LogicalModelName() string { return "User" }

type v74ApiKey struct {
	models.BaseModel
	UserID     uint     `gorm:"index;not null" json:"user_id"`
	Name       string   `gorm:"not null" json:"name"`
	KeyHash    string   `gorm:"unique;not null;index" json:"-"`
	KeyPrefix  string   `gorm:"not null" json:"key_prefix"`
	LastUsedAt int64    `gorm:"default:0" json:"last_used_at"`
	IsActive   bool     `gorm:"default:true" json:"is_active"`
	User       *v74User `gorm:"foreignKey:UserID" json:"user,omitempty"`
}

func (v74ApiKey) TableName() string        { return "api_keys" }
func (v74ApiKey) LogicalModelName() string { return "ApiKey" }

type v74Account struct {
	models.BaseModel
	Name              string                    `json:"name" gorm:"uniqueIndex:idx_account_name,where:name <> ''"`
	SourceType        models.SourceType         `json:"source_type"`
	AppId             string                    `json:"app_id"`
	AppIdName         string                    `json:"app_id_name"`
	AuthSourceType    cloudtypes.AuthSourceType `json:"auth_source_type" gorm:"type:string;size:64"`
	AuthProvider      cloudtypes.AuthProvider   `json:"auth_provider" gorm:"type:string;size:64"`
	Token             string                    `json:"-" gorm:"type:text"`
	RefreshToken      string                    `json:"-" gorm:"type:text"`
	TokenExpiriesTime int64                     `json:"token_expiries_time"`
	UserId            string                    `json:"user_id" gorm:"uniqueIndex:idx_account_user_id,where:user_id <> ''"`
	Username          string                    `json:"username" gorm:"type:text"`
	Password          string                    `json:"-" gorm:"type:text"`
	BaseUrl           string                    `json:"base_url" gorm:"type:text"`
	TokenFailedReason string                    `json:"token_failed_reason" gorm:"type:text"`
}

func (v74Account) TableName() string        { return "account" }
func (v74Account) LogicalModelName() string { return "Account" }

type v74FnosProxyConfig struct {
	models.BaseModel
	Enabled          bool   `gorm:"not null;default:false" json:"enabled"`
	FnosURL          string `gorm:"type:text;not null;default:''" json:"fnos_url"`
	PathMappingsJSON string `gorm:"type:text;not null;default:'[]'" json:"-"`
}

func (v74FnosProxyConfig) TableName() string        { return "fnos_proxy_config" }
func (v74FnosProxyConfig) LogicalModelName() string { return "FnosProxyConfig" }

type v74Settings struct {
	models.BaseModel
	DownloadThreads                int    `json:"download_threads" gorm:"default:1"`
	UploadThreads                  int    `json:"upload_threads" gorm:"default:1"`
	FileDetailThreads              int    `json:"file_detail_threads" gorm:"default:1"`
	OpenlistQPS                    int    `json:"openlist_qps" gorm:"default:3"`
	OpenlistRetry                  int    `json:"openlist_retry" gorm:"default:1"`
	OpenlistRetryDelay             int    `json:"openlist_retry_delay" gorm:"default:60"`
	FileListPageSize               int    `json:"file_list_page_size" gorm:"default:1150"`
	LocalProxy                     int    `json:"local_proxy" gorm:"default:0"`
	StrmBaseUrl                    string `json:"strm_base_url"`
	Cron                           string `json:"cron"`
	MinVideoSize                   int64  `json:"min_video_size"`
	VideoExt                       string `json:"-"`
	MetaExt                        string `json:"-"`
	ExcludeName                    string `json:"-"`
	ExcludeNameRegex               string `json:"-" gorm:"default:'[]'"`
	UploadMeta                     int    `json:"upload_meta" gorm:"default:0"`
	DownloadMeta                   int    `json:"download_meta" gorm:"default:0"`
	DeleteDir                      int    `json:"delete_dir" gorm:"default: 1"`
	AddPath                        int    `json:"add_path" gorm:"default: 3"`
	CheckMetaMtime                 int    `json:"check_meta_mtime" gorm:"default:0"`
	UploadRapidWaitEnabled         int    `json:"upload_rapid_wait_enabled" gorm:"default:0"`
	UploadRapidWaitTimeoutSeconds  int    `json:"upload_rapid_wait_timeout_seconds" gorm:"default:0"`
	UploadRapidWaitIntervalSeconds int    `json:"upload_rapid_wait_interval_seconds" gorm:"default:60"`
	UploadRapidWaitMinSize         int64  `json:"upload_rapid_wait_min_size" gorm:"default:0"`
	UploadRapidWaitForceSize       int64  `json:"upload_rapid_wait_force_size" gorm:"default:0"`
	UploadRapidWaitSkipUpload      int    `json:"upload_rapid_wait_skip_upload" gorm:"default:0"`
	URLValidityCheckEnabled        int    `json:"url_validity_check_enabled" gorm:"default:1"`
	URLValidityCheckTimeoutSeconds int    `json:"url_validity_check_timeout_seconds" gorm:"default:3"`
	MultiPlaybackEnabled           int    `json:"multi_playback_enabled" gorm:"default:0"`
	StrmPreloadEnabled             int    `json:"strm_preload_enabled" gorm:"default:0"`
	UseTelegram                    int8   `json:"use_telegram"`
	TelegramBotToken               string `json:"telegram_bot_token"`
	TelegramChatId                 string `json:"telegram_chat_id"`
	MeoWName                       string `json:"meow_name"`
	EmbyUrl                        string `json:"emby_url"`
	EmbyApiKey                     string `json:"emby_api_key"`
	HttpProxy                      string `json:"http_proxy"`
}

func (v74Settings) TableName() string        { return "settings" }
func (v74Settings) LogicalModelName() string { return "Settings" }

type v74Sync struct {
	models.BaseModel
	LedgerStatus         *realtime.SyncLedgerStatus `json:"ledger_status"`
	LedgerFinishedAt     *int64                     `json:"ledger_finished_at"`
	LedgerError          string                     `json:"ledger_error"`
	ScanResult           *realtime.SyncScanResult   `json:"scan_result" gorm:"serializer:json;type:text"`
	SyncPathId           uint                       `json:"sync_path_id"`
	Status               models.SyncStatus          `json:"status"`
	SubStatus            models.SyncSubStatus       `json:"sub_status"`
	FileOffset           int                        `json:"file_offset"`
	Total                int                        `json:"total"`
	FinishAt             int64                      `json:"finish_at"`
	NewStrm              int                        `json:"new_strm"`
	NewMeta              int                        `json:"new_meta"`
	NewUpload            int                        `json:"new_upload" gorm:"default:0"`
	NetFileStartAt       int64                      `json:"net_file_start_at"`
	NetFileFinishAt      int64                      `json:"net_file_finish_at"`
	LocalFileStartAt     int64                      `json:"local_file_start_at"`
	LocalFileFinishAt    int64                      `json:"local_file_finish_at"`
	LocalPath            string                     `json:"local_path"`
	RemotePath           string                     `json:"remote_path"`
	BaseCid              string                     `json:"base_cid"`
	FailReason           string                     `json:"fail_reason"`
	IsFullSync           bool                       `json:"is_full_sync"`
	NetFileDurationMs    *int64                     `json:"net_file_duration_ms"`
	LocalFileDurationMs  *int64                     `json:"local_file_duration_ms"`
	GenerationDurationMs *int64                     `json:"generation_duration_ms"`
	TotalDurationMs      *int64                     `json:"total_duration_ms"`
}

func (v74Sync) TableName() string        { return "syncs" }
func (v74Sync) LogicalModelName() string { return "Sync" }

type v74SyncPath struct {
	models.BaseModel
	LocalProxy             int               `json:"local_proxy" gorm:"default:0"`
	StrmBaseUrl            string            `json:"strm_base_url"`
	Cron                   string            `json:"cron"`
	MinVideoSize           int64             `json:"min_video_size"`
	VideoExt               string            `json:"-"`
	MetaExt                string            `json:"-"`
	ExcludeName            string            `json:"-"`
	ExcludeNameRegex       string            `json:"-" gorm:"default:'[]'"`
	UploadMeta             int               `json:"upload_meta" gorm:"default:0"`
	DownloadMeta           int               `json:"download_meta" gorm:"default:0"`
	DeleteDir              int               `json:"delete_dir" gorm:"default: 1"`
	AddPath                int               `json:"add_path" gorm:"default: 3"`
	CheckMetaMtime         int               `json:"check_meta_mtime" gorm:"default:0"`
	CustomConfig           bool              `json:"custom_config"`
	BaseCid                string            `json:"base_cid" gorm:"unique"`
	LocalPath              string            `json:"local_path"`
	RemotePath             string            `json:"remote_path"`
	RootPathsStr           string            `json:"-" gorm:"type:text;default:''"`
	SourceType             models.SourceType `json:"source_type"`
	AccountId              uint              `json:"account_id"`
	EnableCron             bool              `json:"enable_cron"`
	DirectoryUploadEnabled bool              `json:"directory_upload_enabled" gorm:"default:false"`
	LastSyncAt             int64             `json:"last_sync_at"`
	IsFullSync             bool              `json:"is_full_sync"`
}

func (v74SyncPath) TableName() string        { return "sync_paths" }
func (v74SyncPath) LogicalModelName() string { return "SyncPath" }

type v74SyncFile struct {
	models.BaseModel
	SourceType       models.SourceType   `json:"source_type"`
	AccountId        uint                `json:"account_id"`
	SyncPathId       uint                `json:"sync_path_id" gorm:"index:sync_path_id"`
	FileId           string              `json:"file_id" gorm:"index:file_id"`
	ParentId         string              `json:"parent_id"`
	FileName         string              `json:"file_name"`
	FileSize         int64               `json:"file_size"`
	FileType         cloudtypes.FileType `json:"file_type"`
	PickCode         string              `json:"pick_code" gorm:"index:pick_code"`
	Sha1             string              `json:"sha1"`
	MTime            int64               `json:"mtime"`
	LocalFilePath    string              `json:"local_file_path" gorm:"index:local_file_path"`
	Path             string              `json:"path"`
	IsVideo          bool                `json:"is_video"`
	IsMeta           bool                `json:"is_meta"`
	OpenlistSign     string              `json:"openlist_sign"`
	OpenlistObjectId string              `json:"-"`
	OpenlistSHA1     string              `json:"-"`
	OpenlistMD5      string              `json:"-"`
	Uploaded         bool                `json:"uploaded"`
	ThumbUrl         string              `json:"thumb_url"`
	Processed        bool                `json:"processed"`
}

func (v74SyncFile) TableName() string        { return "sync_files" }
func (v74SyncFile) LogicalModelName() string { return "SyncFile" }

type v74DirectoryUploadRule struct {
	models.BaseModel
	SyncPathId                    uint                                `json:"sync_path_id" gorm:"index"`
	AccountId                     uint                                `json:"account_id" gorm:"index"`
	Enabled                       bool                                `json:"enabled" gorm:"default:true;index"`
	MonitorPath                   string                              `json:"monitor_path" gorm:"type:text;size:1024"`
	RemoteRootPath                string                              `json:"remote_root_path" gorm:"type:text;size:1024"`
	RemoteRootId                  string                              `json:"remote_root_id" gorm:"size:128"`
	Recursive                     bool                                `json:"recursive" gorm:"default:true"`
	UploadMetadata                bool                                `json:"upload_metadata" gorm:"default:false"`
	WatchMode                     models.DirectoryUploadWatchMode     `json:"watch_mode" gorm:"size:32;default:auto"`
	StabilitySeconds              int                                 `json:"stability_seconds" gorm:"default:15"`
	StabilityCheckIntervalSeconds int                                 `json:"stability_check_interval_seconds" gorm:"default:2"`
	StabilityRequiredCount        int                                 `json:"stability_required_count" gorm:"default:3"`
	RescanIntervalSeconds         int                                 `json:"rescan_interval_seconds" gorm:"default:30"`
	StartupScanEnabled            bool                                `json:"startup_scan_enabled" gorm:"default:true"`
	ProcessedCacheTTLSeconds      int                                 `json:"processed_cache_ttl_seconds" gorm:"default:600"`
	DeleteSourceAfterSuccess      bool                                `json:"delete_source_after_success" gorm:"default:false"`
	IgnorePatternsStr             string                              `json:"-" gorm:"type:text"`
	OverwriteMode                 models.DirectoryUploadOverwriteMode `json:"overwrite_mode" gorm:"size:32;default:skip_same"`
}

func (v74DirectoryUploadRule) TableName() string        { return "directory_upload_rules" }
func (v74DirectoryUploadRule) LogicalModelName() string { return "DirectoryUploadRule" }

type v74DirectoryUploadProcessedFile struct {
	models.BaseModel
	RuleId            uint                                  `json:"rule_id" gorm:"index"`
	SyncPathId        uint                                  `json:"sync_path_id" gorm:"index"`
	AccountId         uint                                  `json:"account_id" gorm:"index"`
	ScopeHash         string                                `json:"scope_hash" gorm:"size:64;index"`
	SourceKey         string                                `json:"source_key" gorm:"size:64;uniqueIndex"`
	RelativePath      string                                `json:"relative_path" gorm:"type:text;size:1024"`
	LocalFullPath     string                                `json:"local_full_path" gorm:"type:text;size:1024"`
	SourceFingerprint string                                `json:"source_fingerprint" gorm:"size:128;index"`
	FileSize          int64                                 `json:"file_size"`
	LocalMtimeNs      int64                                 `json:"local_mtime_ns" gorm:"default:0"`
	Result            models.DirectoryUploadProcessedResult `json:"result" gorm:"size:32;index"`
	UploadTaskId      uint                                  `json:"upload_task_id" gorm:"index"`
	ProcessedAt       int64                                 `json:"processed_at" gorm:"index"`
	LastSeenAt        int64                                 `json:"last_seen_at" gorm:"index"`
}

func (v74DirectoryUploadProcessedFile) TableName() string { return "directory_upload_processed_files" }
func (v74DirectoryUploadProcessedFile) LogicalModelName() string {
	return "DirectoryUploadProcessedFile"
}

type v74ScrapeSettings struct {
	models.BaseModel
	TmdbUrl           string          `json:"tmdb_url"`
	TmdbImageUrl      string          `json:"tmdb_image_url"`
	TmdbApiKey        string          `json:"api_key"`
	TmdbAccessToken   string          `json:"tmdb_access_token"`
	TmdbLanguage      string          `json:"tmdb_language"`
	TmdbImageLanguage string          `json:"tmdb_image_language"`
	TmdbEnableProxy   bool            `json:"tmdb_enable_proxy"`
	EnableAi          models.AiAction `json:"enable_ai"`
	AiBaseUrl         string          `json:"ai_base_url"`
	AiApiKey          string          `json:"ai_api_key"`
	AiModelName       string          `json:"ai_model_name"`
	AiPrompt          string          `json:"ai_prompt"`
	AiTimeout         int             `json:"ai_timeout"`
	FanartApiKey      string          `json:"fanart_api_key"`
}

func (v74ScrapeSettings) TableName() string        { return "scrape_settings" }
func (v74ScrapeSettings) LogicalModelName() string { return "ScrapeSettings" }

type v74ScrapePath struct {
	models.BaseModel
	AccountId             uint              `json:"account_id"`
	SourceType            models.SourceType `json:"source_type"`
	MediaType             models.MediaType  `json:"media_type"`
	SourcePath            string            `json:"source_path"`
	SourcePathId          string            `json:"source_path_id"`
	DestPath              string            `json:"dest_path"`
	DestPathId            string            `json:"dest_path_id"`
	ScrapeType            models.ScrapeType `json:"scrape_type"`
	RenameType            models.RenameType `json:"rename_type"`
	FolderNameTemplate    string            `json:"folder_name_template"`
	FileNameTemplate      string            `json:"file_name_template"`
	DeletedKeyword        string            `json:"-"`
	EnableCategory        bool              `json:"enable_category"`
	VideoExt              string            `json:"-"`
	MinVideoFileSize      int64             `json:"min_video_file_size"`
	ExcludeNoImageActor   bool              `json:"exclude_no_image_actor"`
	EnableAi              models.AiAction   `json:"enable_ai"`
	AiPrompt              string            `json:"ai_prompt"`
	ForceDeleteSourcePath bool              `json:"force_delete_source_path"`
	EnableCron            bool              `json:"enable_cron"`
	CronExpression        string            `json:"cron_expression"`
	CronDescription       string            `json:"cron_description"`
	LastCronRun           string            `json:"last_cron_run"`
	NextCronRun           string            `json:"next_cron_run"`
	CronEnabled           int               `json:"cron_enabled"`
	EnableFanartTv        bool              `json:"enable_fanart_tv"`
	IsScraping            bool              `json:"is_scraping"`
	MaxThreads            int               `json:"max_threads"`
}

func (v74ScrapePath) TableName() string        { return "scrape_paths" }
func (v74ScrapePath) LogicalModelName() string { return "ScrapePath" }

type v74MovieCategory struct {
	models.BaseModel
	Name     string `json:"name"`
	GenreIds string `json:"-"`
	Language string `json:"-"`
}

func (v74MovieCategory) TableName() string        { return "movie_categories" }
func (v74MovieCategory) LogicalModelName() string { return "MovieCategory" }

type v74TvShowCategory struct {
	models.BaseModel
	Name      string `json:"name"`
	GenreIds  string `json:"-"`
	Countries string `json:"-"`
}

func (v74TvShowCategory) TableName() string        { return "tv_show_categories" }
func (v74TvShowCategory) LogicalModelName() string { return "TvShowCategory" }

type v74ScrapePathCategory struct {
	models.BaseModel
	ScrapePathId uint   `json:"scrape_path_id"`
	CategoryId   uint   `json:"category_id"`
	FileId       string `json:"file_id"`
}

func (v74ScrapePathCategory) TableName() string        { return "scrape_path_categories" }
func (v74ScrapePathCategory) LogicalModelName() string { return "ScrapePathCategory" }

type v74ScrapeMediaFile struct {
	models.BaseModel
	NfoPath              string                   `json:"nfo_path"`
	NfoFileName          string                   `json:"nfo_file_name"`
	NfoFileId            string                   `json:"nfo_file_id"`
	NfoPickCode          string                   `json:"nfo_pick_code"`
	ImageFilesJson       string                   `json:"-"`
	SubtitleFileJson     string                   `json:"-"`
	ScrapePathId         uint                     `gorm:"index" json:"scrape_path_id"`
	MediaType            models.MediaType         `gorm:"index" json:"media_type"`
	SourceType           models.SourceType        `gorm:"index" json:"source_type"`
	ScrapeType           models.ScrapeType        `gorm:"index" json:"scrape_type"`
	RenameType           models.RenameType        `gorm:"index" json:"rename_type"`
	EnableCategory       bool                     `gorm:"index" json:"enable_category"`
	SourcePath           string                   `gorm:"index" json:"source_path"`
	SourcePathId         string                   `gorm:"index" json:"source_path_id"`
	DestPath             string                   `gorm:"index" json:"dest_path"`
	DestPathId           string                   `gorm:"index" json:"dest_path_id"`
	MediaId              uint                     `gorm:"index" json:"media_id"`
	MediaSeasonId        uint                     `gorm:"index" json:"media_season_id"`
	MediaEpisodeId       uint                     `gorm:"index" json:"media_episode_id"`
	Name                 string                   `json:"name"`
	Year                 int                      `json:"year"`
	TmdbId               int64                    `json:"tmdb_id"`
	SeasonNumber         int                      `json:"season_number"`
	EpisodeNumber        int                      `json:"episode_number"`
	Path                 string                   `json:"path"`
	PathId               string                   `json:"path_id"`
	TvshowPath           string                   `json:"tvshow_path"`
	TvshowPathId         string                   `json:"tvshow_path_id" gorm:"index:idx_batch_no_tvshow"`
	VideoFilename        string                   `json:"video_filename"`
	VideoFileId          string                   `json:"video_file_id"`
	VideoPickCode        string                   `json:"video_pick_code"`
	TvshowFilesJson      string                   `json:"-"`
	SeasonFilesJson      string                   `json:"-"`
	Resolution           string                   `json:"resolution"`
	ResolutionLevel      string                   `json:"resolution_level"`
	IsHDR                bool                     `json:"is_hdr"`
	VideoCodecJson       string                   `json:"-"`
	AudioCodecJson       string                   `json:"-"`
	SubtitleCodecJson    string                   `json:"-"`
	Status               models.ScrapeMediaStatus `json:"status"`
	FailedReason         string                   `json:"failed_reason"`
	ScanTime             int64                    `json:"scan_time"`
	ScrapeTime           int64                    `json:"scrape_time"`
	RenameTime           int64                    `json:"rename_time"`
	CategoryName         string                   `json:"category_name"`
	ScrapePathCategoryId uint                     `json:"scrape_path_category_id"`
	NewPathName          string                   `json:"new_path_name"`
	NewSeasonPathName    string                   `json:"new_season_path_name"`
	NewPathId            string                   `json:"new_path_id"`
	NewSeasonPathId      string                   `json:"new_season_path_id"`
	NewVideoBaseName     string                   `json:"new_video_base_name"`
	VideoExt             string                   `json:"video_ext"`
	ReScrapeTime         int64                    `json:"re_scrape_time"`
	IsReScrape           bool                     `json:"is_re_scrape"`
	BatchNo              string                   `json:"batch_no" gorm:"index:idx_batch_no_tvshow"`
	TvIsRename           bool                     `json:"tv_is_rename"`
	SeasonIsRename       bool                     `json:"season_is_rename"`
}

func (v74ScrapeMediaFile) TableName() string        { return "scrape_media_files" }
func (v74ScrapeMediaFile) LogicalModelName() string { return "ScrapeMediaFile" }

type v74Media struct {
	models.BaseModel
	ScrapePathId        uint               `json:"scrape_path_id" gorm:"index:scrapepathid"`
	TmdbId              int64              `json:"tmdb_id" gorm:"index:tmdbid"`
	ImdbId              string             `json:"imdb_id"`
	Name                string             `json:"name" gorm:"index:nameyear"`
	Year                int                `json:"year" gorm:"index:nameyear"`
	OriginalName        string             `json:"original_title"`
	MediaType           models.MediaType   `json:"media_type"`
	ReleaseDate         string             `json:"release_date"`
	ActorsJson          string             `json:"-" gorm:"type:text"`
	DirectorJson        string             `json:"-" gorm:"type:text"`
	Overview            string             `json:"overview"`
	Tagline             string             `json:"tagline"`
	PosterPath          string             `json:"poster_path"`
	BackdropPath        string             `json:"backdrop_path"`
	LogoPath            string             `json:"logo_path"`
	ThumbPath           string             `json:"thumb_path"`
	LandscapePath       string             `json:"landscape_path"`
	BannerPath          string             `json:"banner_path"`
	VoteAverage         float64            `json:"vote_average"`
	VoteCount           int64              `json:"vote_count"`
	OriginalLanguage    string             `json:"original_language"`
	OriginalCountryJson string             `json:"-"`
	GenresJson          string             `json:"-"`
	Runtime             int64              `json:"runtime"`
	LastAirDate         string             `json:"last_air_date"`
	NumberOfEpisodes    int                `json:"number_of_episodes"`
	NumberOfSeasons     int                `json:"number_of_seasons"`
	Num                 string             `json:"num"`
	MpaaRating          string             `json:"mpaa_rating"`
	Path                string             `json:"path"`
	PathId              string             `json:"path_id"`
	VideoFileName       string             `json:"video_file_name"`
	VideoFileId         string             `json:"video_file_id"`
	VideoPickCode       string             `json:"video_pick_code"`
	VideoOpenListSign   string             `json:"video_open_list_sign"`
	Status              models.MediaStatus `gorm:"index" json:"status"`
	SubtitleFileJson    string             `json:"-"`
}

func (v74Media) TableName() string        { return "media" }
func (v74Media) LogicalModelName() string { return "Media" }

type v74MediaEpisode struct {
	models.BaseModel
	ScrapePathId      uint               `json:"scrape_path_id"`
	MediaId           uint               `gorm:"index" json:"media_id"`
	MediaSeasonId     uint               `gorm:"index" json:"media_season_id"`
	EpisodeName       string             `json:"episode_name"`
	Overview          string             `json:"overview"`
	PosterPath        string             `json:"poster_path"`
	SeasonNumber      int                `gorm:"index" json:"season_number"`
	EpisodeNumber     int                `gorm:"index" json:"episode_number"`
	ReleaseDate       string             `json:"release_date"`
	VoteAverage       float64            `json:"vote_average"`
	VoteCount         int64              `json:"vote_count"`
	ActorsJson        string             `json:"-"`
	Year              int                `json:"year"`
	VideoFileName     string             `json:"video_file_name"`
	VideoFileId       string             `json:"video_file_id"`
	VideoPickCode     string             `json:"video_pick_code"`
	VideoOpenListSign string             `json:"video_open_list_sign"`
	Status            models.MediaStatus `gorm:"index" json:"status"`
	SubtitleFileJson  string             `json:"-"`
}

func (v74MediaEpisode) TableName() string        { return "media_episodes" }
func (v74MediaEpisode) LogicalModelName() string { return "MediaEpisode" }

type v74ScrapeStrmPath struct {
	models.BaseModel
	ScrapePathID uint `json:"scrape_path_id" gorm:"uniqueIndex:scrape_path_id_strm_path_id"`
	StrmPathID   uint `json:"strm_path_id" gorm:"uniqueIndex:scrape_path_id_strm_path_id"`
}

func (v74ScrapeStrmPath) TableName() string        { return "scrape_strm_paths" }
func (v74ScrapeStrmPath) LogicalModelName() string { return "ScrapeStrmPath" }

type v74RequestStat struct {
	models.BaseModel
	RequestTime int64  `json:"request_time" gorm:"index"`
	URL         string `json:"url" gorm:"type:text"`
	Method      string `json:"method" gorm:"type:varchar(10)"`
	Duration    int64  `json:"duration"`
	IsThrottled bool   `json:"is_throttled"`
	AccountID   uint   `json:"account_id" gorm:"index;default:0"`
}

func (v74RequestStat) TableName() string        { return "request_stats" }
func (v74RequestStat) LogicalModelName() string { return "RequestStat" }

type v74EmbyConfig struct {
	models.BaseModel
	Enabled                  bool                     `json:"enabled" gorm:"default:false"`
	EmbyUrl                  string                   `json:"emby_url" gorm:"type:text"`
	EmbyApiKey               string                   `json:"emby_api_key" gorm:"type:text"`
	EnableDeleteNetdisk      int                      `json:"enable_delete_netdisk" gorm:"default:0"`
	EnableRefreshLibrary     int                      `json:"enable_refresh_library" gorm:"default:0"`
	EnableMediaNotification  int                      `json:"enable_media_notification" gorm:"default:0"`
	EnableExtractMediaInfo   int                      `json:"enable_extract_media_info" gorm:"default:0"`
	EnableAuth               int                      `json:"enable_auth" gorm:"default:1"`
	SyncEnabled              int                      `json:"sync_enabled" gorm:"default:1"`
	SyncCron                 string                   `json:"sync_cron" gorm:"type:text;default:'0 * * * *'"`
	LastSyncTime             int64                    `json:"last_sync_time" gorm:"default:0"`
	LastFullSyncAt           int64                    `json:"last_full_sync_at" gorm:"index;default:0"`
	LastIncrementalSyncAt    int64                    `json:"last_incremental_sync_at" gorm:"index;default:0"`
	LastSavedCursorAt        int64                    `json:"last_saved_cursor_at" gorm:"index;default:0"`
	LastProcessedCount       int64                    `json:"last_processed_count" gorm:"default:0"`
	LastSuccessSyncMode      string                   `json:"last_success_sync_mode" gorm:"size:32;default:''"`
	LastError                string                   `json:"last_error" gorm:"type:text"`
	IsRunning                bool                     `json:"is_running" gorm:"default:false"`
	SyncMode                 string                   `json:"sync_mode" gorm:"size:32;index;default:'idle'"`
	StartedAt                int64                    `json:"started_at" gorm:"index;default:0"`
	SelectedLibraries        string                   `json:"selected_libraries" gorm:"type:text;default:'[]'"`
	SyncAllLibraries         int                      `json:"sync_all_libraries" gorm:"default:1"`
	EnableDailyFirstFullSync int                      `json:"enable_daily_first_full_sync" gorm:"default:1"`
	EnablePlaybackOverview   int                      `json:"enable_playback_overview" gorm:"default:0"`
	EnablePlaybackProgress   int                      `json:"enable_playback_progress" gorm:"default:0"`
	PathMappings             []models.EmbyPathMapping `json:"path_mappings" gorm:"-"`
	PathMappingsJSON         string                   `json:"-" gorm:"column:path_mappings_json;type:text;default:'[]'"`
}

func (v74EmbyConfig) TableName() string        { return "emby_config" }
func (v74EmbyConfig) LogicalModelName() string { return "EmbyConfig" }

type v74JellyfinConfig struct {
	models.BaseModel
	Enabled                  bool                     `json:"enabled" gorm:"default:false"`
	EmbyUrl                  string                   `json:"jellyfin_url" gorm:"column:jellyfin_url;type:text"`
	EmbyApiKey               string                   `json:"jellyfin_api_key" gorm:"column:jellyfin_api_key;type:text"`
	EnableDeleteNetdisk      int                      `json:"enable_delete_netdisk" gorm:"default:0"`
	EnableRefreshLibrary     int                      `json:"enable_refresh_library" gorm:"default:0"`
	EnableMediaNotification  int                      `json:"enable_media_notification" gorm:"default:0"`
	EnableExtractMediaInfo   int                      `json:"enable_extract_media_info" gorm:"default:0"`
	EnableAuth               int                      `json:"enable_auth" gorm:"default:1"`
	SyncEnabled              int                      `json:"sync_enabled" gorm:"default:1"`
	SyncCron                 string                   `json:"sync_cron" gorm:"type:text;default:'0 * * * *'"`
	LastSyncTime             int64                    `json:"last_sync_time" gorm:"default:0"`
	LastFullSyncAt           int64                    `json:"last_full_sync_at" gorm:"index;default:0"`
	LastIncrementalSyncAt    int64                    `json:"last_incremental_sync_at" gorm:"index;default:0"`
	LastSavedCursorAt        int64                    `json:"last_saved_cursor_at" gorm:"index;default:0"`
	LastProcessedCount       int64                    `json:"last_processed_count" gorm:"default:0"`
	LastSuccessSyncMode      string                   `json:"last_success_sync_mode" gorm:"size:32;default:''"`
	LastError                string                   `json:"last_error" gorm:"type:text"`
	IsRunning                bool                     `json:"is_running" gorm:"default:false"`
	SyncMode                 string                   `json:"sync_mode" gorm:"size:32;index;default:'idle'"`
	StartedAt                int64                    `json:"started_at" gorm:"index;default:0"`
	SelectedLibraries        string                   `json:"selected_libraries" gorm:"type:text;default:'[]'"`
	SyncAllLibraries         int                      `json:"sync_all_libraries" gorm:"default:1"`
	EnableDailyFirstFullSync int                      `json:"enable_daily_first_full_sync" gorm:"default:1"`
	EnablePlaybackOverview   int                      `json:"enable_playback_overview" gorm:"default:0"`
	EnablePlaybackProgress   int                      `json:"enable_playback_progress" gorm:"default:0"`
	PathMappings             []models.EmbyPathMapping `json:"path_mappings" gorm:"-"`
	PathMappingsJSON         string                   `json:"-" gorm:"column:path_mappings_json;type:text;default:'[]'"`
}

func (v74JellyfinConfig) TableName() string        { return "jellyfin_config" }
func (v74JellyfinConfig) LogicalModelName() string { return "JellyfinConfig" }

type v74EmbyMediaItem struct {
	models.BaseModel
	MediaServerType   models.MediaServerType `json:"-" gorm:"not null;default:emby;uniqueIndex:idx_emby_item_id,priority:0"`
	ItemId            string                 `json:"item_id" gorm:"uniqueIndex:idx_emby_item_id"`
	ItemIdInt         int64                  `json:"item_id_int" gorm:"index:idx_emby_item_id_int"`
	ServerId          string                 `json:"server_id" gorm:"index:idx_emby_server_id"`
	Name              string                 `json:"name"`
	Type              string                 `json:"type" gorm:"index:idx_emby_type"`
	ParentId          string                 `json:"parent_id" gorm:"index:idx_emby_parent_id"`
	SeriesId          string                 `json:"series_id" gorm:"index:idx_emby_series_id"`
	SeriesName        string                 `json:"series_name"`
	SeasonId          string                 `json:"season_id" gorm:"index:idx_emby_season_id"`
	SeasonName        string                 `json:"season_name"`
	LibraryId         string                 `json:"library_id" gorm:"index:idx_emby_library_id"`
	Path              string                 `json:"path"`
	PickCode          string                 `json:"pick_code" gorm:"index:idx_emby_pick_code"`
	MediaSourcePath   string                 `json:"media_source_path"`
	IndexNumber       int                    `json:"index_number"`
	ParentIndexNumber int                    `json:"parent_index_number"`
	ProductionYear    int                    `json:"production_year"`
	PremiereDate      string                 `json:"premiere_date"`
	DateCreated       string                 `json:"date_created"`
	DateCreatedTime   int64                  `json:"date_created_time" gorm:"index:idx_emby_date_created_time"`
	DateModified      string                 `json:"date_modified"`
	DateModifiedTime  int64                  `json:"date_modified_time"`
	IsFolder          bool                   `json:"is_folder"`
	LastSeenSyncRun   string                 `json:"last_seen_sync_run" gorm:"index;type:varchar(64)"`
	LastSeenAt        int64                  `json:"last_seen_at" gorm:"index"`
	PartCount         int                    `json:"part_count"`
	PartOfItemID      string                 `json:"part_of_item_id" gorm:"index"`
	VersionOfItemID   string                 `json:"version_of_item_id" gorm:"index"`
	SnapshotID        uint                   `json:"snapshot_id" gorm:"index"`
	Generation        int64                  `json:"generation"`
}

func (v74EmbyMediaItem) TableName() string        { return "emby_media_items" }
func (v74EmbyMediaItem) LogicalModelName() string { return "EmbyMediaItem" }

type v74EmbyMediaSyncFile struct {
	models.BaseModel
	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;index"`
	SyncPathId      uint                   `json:"sync_path_id" gorm:"index:idx_emby_sync_path_id"`
	EmbyItemId      string                 `json:"emby_item_id" gorm:"index:idx_emby_media_item_id"`
	SyncFileId      uint                   `json:"sync_file_id" gorm:"index:idx_emby_sync_file_id"`
	PickCode        string                 `json:"pick_code" gorm:"index:idx_emby_sf_pick_code"`
	SnapshotID      uint                   `json:"snapshot_id" gorm:"index"`
	SourceID        string                 `json:"source_id"`
}

func (v74EmbyMediaSyncFile) TableName() string        { return "emby_media_sync_files" }
func (v74EmbyMediaSyncFile) LogicalModelName() string { return "EmbyMediaSyncFile" }

type v74EmbyLibrary struct {
	models.BaseModel
	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;index"`
	Name            string                 `json:"name"`
	LibraryId       string                 `json:"library_id"`
	SyncPathId      uint                   `json:"sync_path_id"`
}

func (v74EmbyLibrary) TableName() string        { return "emby_libraries" }
func (v74EmbyLibrary) LogicalModelName() string { return "EmbyLibrary" }

type v74EmbyLibrarySyncPath struct {
	models.BaseModel
	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;uniqueIndex:idx_lib_sync_path,priority:0"`
	LibraryId       string                 `json:"library_id" gorm:"uniqueIndex:idx_lib_sync_path,priority:1"`
	SyncPathId      uint                   `json:"sync_path_id" gorm:"uniqueIndex:idx_lib_sync_path,priority:2"`
	LibraryName     string                 `json:"library_name"`
}

func (v74EmbyLibrarySyncPath) TableName() string        { return "emby_library_sync_paths" }
func (v74EmbyLibrarySyncPath) LogicalModelName() string { return "EmbyLibrarySyncPath" }

type v74EmbyLibraryRefreshTask struct {
	models.BaseModel
	MediaServerType     models.MediaServerType `json:"media_server_type" gorm:"type:varchar(16);default:emby;uniqueIndex:idx_emby_library_refresh_tasks_task_key,priority:1"`
	ServerID            string                 `json:"server_id" gorm:"type:varchar(128);not null;default:'';uniqueIndex:idx_emby_library_refresh_tasks_task_key,priority:2"`
	TaskKey             string                 `json:"task_key" gorm:"uniqueIndex:idx_emby_library_refresh_tasks_task_key,priority:3;type:varchar(160)"`
	LibraryId           string                 `json:"library_id" gorm:"index:idx_emby_library_refresh_tasks_library_id;type:varchar(128)"`
	LibraryName         string                 `json:"library_name" gorm:"type:text"`
	SyncPathIdsStr      string                 `json:"-" gorm:"type:text;default:'[]'"`
	TargetType          string                 `json:"target_type" gorm:"type:varchar(32);index;default:library"`
	ItemIdsStr          string                 `json:"-" gorm:"type:text;default:'[]'"`
	ItemRecursive       bool                   `json:"item_recursive" gorm:"default:false"`
	FallbackLibraryId   string                 `json:"fallback_library_id" gorm:"type:varchar(128);index"`
	FallbackLibraryName string                 `json:"fallback_library_name" gorm:"type:text"`
	Status              string                 `json:"status" gorm:"index;type:varchar(32)"`
	LastEventAt         int64                  `json:"last_event_at" gorm:"index"`
	RefreshAfterAt      int64                  `json:"refresh_after_at" gorm:"index"`
	DeadlineAt          int64                  `json:"deadline_at" gorm:"index"`
	LastCheckedAt       int64                  `json:"last_checked_at"`
	LastRefreshAt       int64                  `json:"last_refresh_at"`
	Error               string                 `json:"error" gorm:"type:text"`
}

func (v74EmbyLibraryRefreshTask) TableName() string        { return "emby_library_refresh_tasks" }
func (v74EmbyLibraryRefreshTask) LogicalModelName() string { return "EmbyLibraryRefreshTask" }

type v74EmbyIndexState struct {
	models.BaseModel
	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;uniqueIndex:idx_media_index_type"`
	ServerID        string                 `json:"server_id"`
	ConfigKey       string                 `json:"config_key"`
	ServerConfigKey string                 `json:"server_config_key"`
	Revision        int64                  `json:"revision"`
}

func (v74EmbyIndexState) TableName() string        { return "emby_index_states" }
func (v74EmbyIndexState) LogicalModelName() string { return "EmbyIndexState" }

type v74EmbyItemState struct {
	models.BaseModel
	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;uniqueIndex:idx_emby_item_state,priority:0"`
	ServerID        string                 `json:"server_id" gorm:"uniqueIndex:idx_emby_item_state,priority:1"`
	ItemID          string                 `json:"item_id" gorm:"uniqueIndex:idx_emby_item_state,priority:2"`
	Generation      int64                  `json:"generation"`
	SnapshotID      uint                   `json:"snapshot_id"`
	IdentityKey     string                 `json:"identity_key"`
	Deleted         bool                   `json:"deleted"`
	Revision        int64                  `json:"revision"`
}

func (v74EmbyItemState) TableName() string        { return "emby_item_states" }
func (v74EmbyItemState) LogicalModelName() string { return "EmbyItemState" }

type v74EmbyItemEvidence struct {
	models.BaseModel
	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;index:idx_emby_evidence_item,priority:0"`
	ServerID        string                 `json:"server_id" gorm:"index:idx_emby_evidence_item,priority:1"`
	ConfigKey       string                 `json:"config_key"`
	ServerConfigKey string                 `json:"server_config_key"`
	ItemID          string                 `json:"item_id" gorm:"index:idx_emby_evidence_item,priority:2"`
	Generation      int64                  `json:"generation"`
	IdentityKey     string                 `json:"identity_key"`
	EvidenceKey     string                 `json:"evidence_key"`
	ItemJSON        string                 `json:"item_json" gorm:"type:text"`
	SourcesJSON     string                 `json:"sources_json" gorm:"type:text"`
	FilesJSON       string                 `json:"files_json" gorm:"type:text"`
	SidecarsJSON    string                 `json:"sidecars_json" gorm:"type:text"`
}

func (v74EmbyItemEvidence) TableName() string        { return "emby_item_evidences" }
func (v74EmbyItemEvidence) LogicalModelName() string { return "EmbyItemEvidence" }

type v74EmbyWebhookRecord struct {
	MediaServerType models.MediaServerType `json:"media_server_type" gorm:"not null;default:emby;index:idx_emby_webhook_service_queue,priority:1"`
	models.BaseModel
	Event            string `json:"event"`
	ServerID         string `json:"server_id" gorm:"index:idx_emby_webhook_server,priority:1"`
	ServerConfigKey  string `json:"server_config_key" gorm:"index:idx_emby_webhook_server,priority:2"`
	ItemID           string `json:"item_id"`
	ItemType         string `json:"item_type"`
	Authorized       bool   `json:"authorized"`
	PayloadJSON      string `json:"payload_json" gorm:"type:text"`
	InputJSON        string `json:"input_json" gorm:"type:text"`
	PlanJSON         string `json:"plan_json" gorm:"type:text"`
	ObservationJSON  string `json:"observation_json" gorm:"type:text"`
	Status           string `json:"status" gorm:"index:idx_emby_webhook_queue,priority:1"`
	ClaimToken       string `json:"claim_token"`
	Reason           string `json:"reason" gorm:"type:text"`
	Attempts         int    `json:"attempts"`
	NextAttemptAt    int64  `json:"next_attempt_at" gorm:"index:idx_emby_webhook_queue,priority:2"`
	DeletionRevision int64  `json:"deletion_revision"`
	ObservedAt       int64  `json:"observed_at"`
}

func (v74EmbyWebhookRecord) TableName() string        { return "emby_webhook_records" }
func (v74EmbyWebhookRecord) LogicalModelName() string { return "EmbyWebhookRecord" }

type v74EmbyWebhookTarget struct {
	models.BaseModel
	RecordID        uint                       `json:"record_id" gorm:"uniqueIndex:idx_emby_webhook_target,priority:1"`
	TargetKey       string                     `json:"target_key" gorm:"uniqueIndex:idx_emby_webhook_target,priority:2;index:idx_emby_webhook_success,priority:3"`
	ServerID        string                     `json:"server_id" gorm:"index:idx_emby_webhook_success,priority:1"`
	ServerConfigKey string                     `json:"server_config_key" gorm:"index:idx_emby_webhook_success,priority:2"`
	TargetJSON      string                     `json:"target_json" gorm:"type:text"`
	Outcome         models.EmbyDeletionOutcome `json:"outcome"`
	Reason          string                     `json:"reason" gorm:"type:text"`
	Attempts        int                        `json:"attempts"`
}

func (v74EmbyWebhookTarget) TableName() string        { return "emby_webhook_targets" }
func (v74EmbyWebhookTarget) LogicalModelName() string { return "EmbyWebhookTarget" }

type v74DbDownloadTask struct {
	models.BaseModel
	AccountId         uint                  `json:"account_id"`
	SyncFileId        uint                  `json:"sync_file_id"`
	SyncPathId        uint                  `json:"sync_path_id" gorm:"index"`
	SourceType        models.SourceType     `json:"source_type"`
	RemoteFileId      string                `json:"remote_file_id" gorm:"index:idx_source"`
	FileName          string                `json:"file_name"`
	RemotePath        string                `json:"remote_path"`
	RemoteFullPath    string                `json:"remote_full_path"`
	RemotePickCode    string                `json:"remote_pick_code"`
	RemoteSha1        string                `json:"remote_sha1"`
	RemoteMd5         string                `json:"remote_md5"`
	RemoteDownloadUrl string                `json:"-"`
	EmbyItemId        string                `json:"-"`
	MediaServerID     string                `json:"-"`
	LocalSourcePath   string                `json:"-"`
	DedupScopeHash    string                `json:"-"`
	DedupLocatorHash  string                `json:"-"`
	ReplaceBaseline   string                `json:"-"`
	PublishedSHA256   string                `json:"-"`
	LocalFullPath     string                `json:"local_full_path"`
	Source            models.DownloadSource `json:"source" gorm:"index:idx_source"`
	Status            models.DownloadStatus `json:"status" gorm:"index:idx_status"`
	Size              int64                 `json:"size"`
	StartTime         int64                 `json:"start_time"`
	EndTime           int64                 `json:"end_time"`
	Error             string                `json:"error"`
	MTime             int64                 `json:"mtime"`
	RetryCount        int                   `json:"retry_count" gorm:"default:0"`
	LastRetryTime     int64                 `json:"last_retry_time" gorm:"default:0"`
}

func (v74DbDownloadTask) TableName() string        { return "db_download_tasks" }
func (v74DbDownloadTask) LogicalModelName() string { return "DbDownloadTask" }

type v74DbUploadTask struct {
	models.BaseModel
	Source               models.UploadSource              `json:"source"`
	AccountId            uint                             `json:"account_id"`
	SyncFileId           uint                             `json:"sync_file_id"`
	ScrapeMediaFileId    uint                             `json:"scrape_media_file_id"`
	SyncPathId           uint                             `json:"sync_path_id" gorm:"index"`
	SourceType           models.SourceType                `json:"source_type"`
	LocalFullPath        string                           `json:"local_full_path" gorm:"index:idx_local_full_path"`
	RelativePath         string                           `json:"relative_path" gorm:"type:text;size:1024"`
	SourceFingerprint    string                           `json:"source_fingerprint" gorm:"size:128;index"`
	RemoteFileId         string                           `json:"remote_file_id" gorm:"index:idx_remote_file_id"`
	RemoteFullPath       string                           `json:"remote_full_path" gorm:"index:idx_remote_full_path"`
	RemotePathId         string                           `json:"remote_path_id"`
	RemotePickCode       string                           `json:"remote_pick_code" gorm:"size:128"`
	RemoteSha1           string                           `json:"remote_sha1"`
	RemoteMd5            string                           `json:"remote_md5"`
	ReplacedRemoteFileId string                           `json:"replaced_remote_file_id" gorm:"size:128"`
	FileName             string                           `json:"file_name"`
	Status               models.UploadStatus              `json:"status" gorm:"index:idx_status_new"`
	FileSize             int64                            `json:"file_size"`
	LocalMtime           int64                            `json:"local_mtime" gorm:"default:0"`
	LocalMtimeNs         int64                            `json:"local_mtime_ns" gorm:"default:0"`
	UploadedBytes        int64                            `json:"uploaded_bytes" gorm:"default:0"`
	UploadResult         models.UploadResult              `json:"upload_result" gorm:"size:32;default:unknown"`
	ResumeState          models.UploadResumeState         `json:"resume_state" gorm:"size:32;default:none"`
	RapidWaitAttempts    int                              `json:"rapid_wait_attempts" gorm:"default:0"`
	RapidWaitUntil       int64                            `json:"rapid_wait_until" gorm:"default:0"`
	Error                string                           `json:"error"`
	StartTime            int64                            `json:"start_time"`
	EndTime              int64                            `json:"end_time"`
	RetryCount           int                              `json:"retry_count" gorm:"default:0"`
	LastRetryTime        int64                            `json:"last_retry_time" gorm:"default:0"`
	SourceCleanupStatus  models.UploadSourceCleanupStatus `json:"source_cleanup_status" gorm:"size:32;default:none"`
	SourceCleanupError   string                           `json:"source_cleanup_error" gorm:"type:text"`
	SourceDeletedAt      int64                            `json:"source_deleted_at" gorm:"default:0"`
	IsSeasonOrTvshowFile bool                             `json:"is_season_or_tvshow_file"`
}

func (v74DbUploadTask) TableName() string        { return "db_upload_tasks" }
func (v74DbUploadTask) LogicalModelName() string { return "DbUploadTask" }

type v74StrmGenerationTask struct {
	models.BaseModel
	Source            models.StrmGenerationSource   `json:"source" gorm:"size:32;index"`
	TaskType          models.StrmGenerationTaskType `json:"task_type" gorm:"size:32;index"`
	ParentTaskId      uint                          `json:"parent_task_id" gorm:"index"`
	UploadTaskId      uint                          `json:"upload_task_id" gorm:"index"`
	SyncPathId        uint                          `json:"sync_path_id" gorm:"index"`
	AccountId         uint                          `json:"account_id" gorm:"index"`
	DownloadMeta      bool                          `json:"download_meta" gorm:"default:false"`
	RefreshEmby       bool                          `json:"refresh_emby" gorm:"default:false"`
	FileId            string                        `json:"file_id" gorm:"size:128;index"`
	ParentId          string                        `json:"parent_id" gorm:"size:128"`
	PickCode          string                        `json:"pick_code" gorm:"size:128;index"`
	Path              string                        `json:"path" gorm:"type:text;size:1024"`
	RemotePathsStr    string                        `json:"-" gorm:"type:text;default:''"`
	FileName          string                        `json:"file_name" gorm:"size:512"`
	FileSize          int64                         `json:"file_size"`
	Sha1              string                        `json:"sha1" gorm:"size:64"`
	Mtime             int64                         `json:"mtime"`
	DirectoryId       string                        `json:"directory_id" gorm:"size:128;index"`
	DirectoryPath     string                        `json:"directory_path" gorm:"type:text;size:1024"`
	TotalItems        int                           `json:"total_items"`
	AcceptedItems     int                           `json:"accepted_items"`
	FailedItems       int                           `json:"failed_items"`
	SkippedItems      int                           `json:"skipped_items" gorm:"default:0"`
	SkipReason        string                        `json:"skip_reason" gorm:"type:text;default:''"`
	ChangedItems      int                           `json:"changed_items"`
	NewMetaItems      int                           `json:"new_meta_items"`
	RefreshTargetsStr string                        `json:"-" gorm:"type:text;default:'[]'"`
	RefreshSubmitted  bool                          `json:"refresh_submitted" gorm:"default:false"`
	Status            models.StrmGenerationStatus   `json:"status" gorm:"size:32;index"`
	RequestHash       string                        `json:"request_hash" gorm:"size:255;uniqueIndex:idx_strm_generation_request_hash,where:request_hash <> ''"`
	RetryCount        int                           `json:"retry_count" gorm:"default:0"`
	LastRetryTime     int64                         `json:"last_retry_time"`
	LastError         string                        `json:"last_error" gorm:"type:text"`
}

func (v74StrmGenerationTask) TableName() string        { return "strm_generation_tasks" }
func (v74StrmGenerationTask) LogicalModelName() string { return "StrmGenerationTask" }

type v74NotificationChannel struct {
	ID          uint   `json:"id" gorm:"primaryKey"`
	ChannelType string `json:"channel_type" gorm:"index:idx_channel_type"`
	ChannelName string `json:"channel_name"`
	Description string `json:"description"`
	IsEnabled   bool   `json:"is_enabled" gorm:"default:true"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (v74NotificationChannel) TableName() string        { return "notification_channels" }
func (v74NotificationChannel) LogicalModelName() string { return "NotificationChannel" }

type v74TelegramChannelConfig struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"uniqueIndex:idx_telegram_channel"`
	BotToken  string `json:"bot_token"`
	ChatID    string `json:"chat_id"`
	ProxyURL  string `json:"proxy_url"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (v74TelegramChannelConfig) TableName() string        { return "telegram_channel_configs" }
func (v74TelegramChannelConfig) LogicalModelName() string { return "TelegramChannelConfig" }

type v74MeoWChannelConfig struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"uniqueIndex:idx_meow_channel"`
	Nickname  string `json:"nickname"`
	Endpoint  string `json:"endpoint" gorm:"default:http://api.chuckfang.com"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (v74MeoWChannelConfig) TableName() string        { return "meo_w_channel_configs" }
func (v74MeoWChannelConfig) LogicalModelName() string { return "MeoWChannelConfig" }

type v74BarkChannelConfig struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"uniqueIndex:idx_bark_channel"`
	DeviceKey string `json:"device_key"`
	ServerURL string `json:"server_url" gorm:"default:https://api.day.app"`
	Sound     string `json:"sound" gorm:"default:alert"`
	Icon      string `json:"icon"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (v74BarkChannelConfig) TableName() string        { return "bark_channel_configs" }
func (v74BarkChannelConfig) LogicalModelName() string { return "BarkChannelConfig" }

type v74ServerChanChannelConfig struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"uniqueIndex:idx_serverchan_channel"`
	SCKEY     string `json:"sc_key"`
	Endpoint  string `json:"endpoint" gorm:"default:https://sc.ftqq.com"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (v74ServerChanChannelConfig) TableName() string        { return "server_chan_channel_configs" }
func (v74ServerChanChannelConfig) LogicalModelName() string { return "ServerChanChannelConfig" }

type v74CustomWebhookChannelConfig struct {
	ID            uint   `json:"id" gorm:"primaryKey"`
	ChannelID     uint   `json:"channel_id" gorm:"uniqueIndex:idx_custom_webhook_channel"`
	Endpoint      string `json:"endpoint"`
	Method        string `json:"method"`
	Template      string `json:"template"`
	Format        string `json:"format"`
	AuthType      string `json:"auth_type"`
	AuthToken     string `json:"auth_token"`
	AuthUser      string `json:"auth_user"`
	AuthPass      string `json:"auth_pass"`
	AuthHeaderKey string `json:"auth_header_key"`
	AuthQueryKey  string `json:"auth_query_key"`
	Headers       string `json:"headers" gorm:"type:text"`
	QueryParam    string `json:"query_param"`
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func (v74CustomWebhookChannelConfig) TableName() string        { return "custom_webhook_channel_configs" }
func (v74CustomWebhookChannelConfig) LogicalModelName() string { return "CustomWebhookChannelConfig" }

type v74NotificationRule struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"index"`
	EventType string `json:"event_type" gorm:"index"`
	IsEnabled bool   `json:"is_enabled" gorm:"default:true"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (v74NotificationRule) TableName() string        { return "notification_rules" }
func (v74NotificationRule) LogicalModelName() string { return "NotificationRule" }
