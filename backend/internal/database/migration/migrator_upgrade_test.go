package migration

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
)

// v74 测试影子结构体：严格与 ae179769 真实 v74 持久化模型 1:1 对齐（并在其真实历史所属表上保留
// retiredV74LogicalColumns 中的历史退休列，供 SQLite 与 PostgreSQL 共同验证升级与物理清理）。

type v74Migrator struct {
	models.BaseModel

	VersionCode int `json:"version_code"`
}

func (v74Migrator) TableName() string { return "migrator" }

type v74User struct {
	models.BaseModel

	SingletonKey           uint8  `gorm:"uniqueIndex;not null;default:1" json:"-"`
	Username               string `gorm:"unique;not null" json:"username"`
	Password               string `gorm:"not null" json:"-"`
	TwoFactorEnabled       bool   `gorm:"default:false" json:"two_factor_enabled"`
	TwoFactorSecret        string `gorm:"type:text" json:"-"`
	TwoFactorPendingSecret string `gorm:"type:text" json:"-"`
}

func (v74User) TableName() string { return "users" }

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

func (v74ApiKey) TableName() string { return "api_keys" }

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

func (v74Account) TableName() string { return "account" }

type v74BackupConfig struct {
	models.BaseModel

	BackupEnabled   int    `json:"backup_enabled" gorm:"default:0"`
	BackupCron      string `json:"backup_cron"`
	BackupPath      string `json:"backup_path"`
	BackupRetention int    `json:"backup_retention" gorm:"default:7"`
	BackupMaxCount  int    `json:"backup_max_count" gorm:"default:10"`
	BackupCompress  int    `json:"backup_compress" gorm:"default:1"`
	// 历史退休列（v67–v73 升级遗留，v75 必须物理移除）
	MaintenanceMode     int   `gorm:"column:maintenance_mode;default:0"`
	MaintenanceModeTime int64 `gorm:"column:maintenance_mode_time;default:0"`
}

func (v74BackupConfig) TableName() string { return "backup_config" }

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

func (v74BackupRecord) TableName() string { return "backup_record" }

type v74FnosProxyConfig struct {
	models.BaseModel

	Enabled          bool   `gorm:"not null;default:false" json:"enabled"`
	FnosURL          string `gorm:"type:text;not null;default:''" json:"fnos_url"`
	PathMappingsJSON string `gorm:"type:text;not null;default:'[]'" json:"-"`
	// 历史退休列（v67–v73 升级遗留，v75 必须物理移除）
	ListenPort   int  `gorm:"column:listen_port;default:0"`
	HttpsEnabled bool `gorm:"column:https_enabled;default:false"`
	HttpsPort    int  `gorm:"column:https_port;default:0"`
}

func (v74FnosProxyConfig) TableName() string { return "fnos_proxy_config" }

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
	// 历史退休列（v67–v73 升级遗留，v75 必须物理移除）
	BaiDuPanQPS int `gorm:"column:bai_du_pan_qps"`
	BaiDuPanQPM int `gorm:"column:bai_du_pan_qpm"`
	BaiDuPanQPH int `gorm:"column:bai_du_pan_qph"`
	BaiDuPanQPT int `gorm:"column:bai_du_pan_qpt"`
}

func (v74Settings) TableName() string { return "settings" }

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

func (v74Sync) TableName() string { return "syncs" }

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
	// 历史退休列（v67–v73 升级遗留，v75 必须物理移除）
	BaiduSyncMethod int `gorm:"column:baidu_sync_method"`
}

func (v74SyncPath) TableName() string { return "sync_paths" }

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

func (v74SyncFile) TableName() string { return "sync_files" }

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

func (v74DirectoryUploadRule) TableName() string { return "directory_upload_rules" }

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

func (v74DbDownloadTask) TableName() string { return "db_download_tasks" }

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

func (v74DbUploadTask) TableName() string { return "db_upload_tasks" }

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

func (v74StrmGenerationTask) TableName() string { return "strm_generation_tasks" }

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

func (v74EmbyConfig) TableName() string { return "emby_config" }

type v74JellyfinConfig struct {
	models.BaseModel

	Enabled                  bool                     `json:"enabled" gorm:"default:false"`
	JellyfinUrl              string                   `json:"jellyfin_url" gorm:"column:jellyfin_url;type:text"`
	JellyfinApiKey           string                   `json:"jellyfin_api_key" gorm:"column:jellyfin_api_key;type:text"`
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

func (v74JellyfinConfig) TableName() string { return "jellyfin_config" }

type v74EmbyLibrary struct {
	models.BaseModel

	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;index"`
	Name            string                 `json:"name"`
	LibraryId       string                 `json:"library_id"`
	SyncPathId      uint                   `json:"sync_path_id"`
}

func (v74EmbyLibrary) TableName() string { return "emby_libraries" }

type v74EmbyLibrarySyncPath struct {
	models.BaseModel

	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;uniqueIndex:idx_lib_sync_path,priority:0"`
	LibraryId       string                 `json:"library_id" gorm:"uniqueIndex:idx_lib_sync_path,priority:1"`
	SyncPathId      uint                   `json:"sync_path_id" gorm:"uniqueIndex:idx_lib_sync_path,priority:2"`
	LibraryName     string                 `json:"library_name"`
}

func (v74EmbyLibrarySyncPath) TableName() string { return "emby_library_sync_paths" }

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
	// 历史退休列（v67–v73 升级遗留，v75 必须物理移除）
	EmbyData string `gorm:"column:emby_data;type:text"`
}

func (v74EmbyMediaItem) TableName() string { return "emby_media_items" }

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

func (v74EmbyMediaSyncFile) TableName() string { return "emby_media_sync_files" }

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

func (v74EmbyLibraryRefreshTask) TableName() string { return "emby_library_refresh_tasks" }

type v74EmbyIndexState struct {
	models.BaseModel

	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;uniqueIndex:idx_media_index_type"`
	ServerID        string                 `json:"server_id"`
	ConfigKey       string                 `json:"config_key"`
	ServerConfigKey string                 `json:"server_config_key"`
	Revision        int64                  `json:"revision"`
}

func (v74EmbyIndexState) TableName() string { return "emby_index_states" }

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

func (v74EmbyItemState) TableName() string { return "emby_item_states" }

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

func (v74EmbyItemEvidence) TableName() string { return "emby_item_evidences" }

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

func (v74EmbyWebhookRecord) TableName() string { return "emby_webhook_records" }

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

func (v74EmbyWebhookTarget) TableName() string { return "emby_webhook_targets" }

type v74EmbyObservedEvidenceIndex struct {
	models.BaseModel

	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;index:idx_emby_observed_item,priority:0;index:idx_emby_observed_part,priority:0;index:idx_emby_observed_season,priority:0;index:idx_emby_observed_series,priority:0"`
	RecordID        uint                   `json:"record_id" gorm:"uniqueIndex:idx_emby_observed_ref,priority:1"`
	RefIndex        int                    `json:"ref_index" gorm:"uniqueIndex:idx_emby_observed_ref,priority:2"`
	EvidenceID      uint                   `json:"evidence_id"`
	ServerID        string                 `json:"server_id" gorm:"index:idx_emby_observed_item,priority:1;index:idx_emby_observed_part,priority:1;index:idx_emby_observed_season,priority:1;index:idx_emby_observed_series,priority:1"`
	ServerConfigKey string                 `json:"server_config_key" gorm:"index:idx_emby_observed_item,priority:2;index:idx_emby_observed_part,priority:2;index:idx_emby_observed_season,priority:2;index:idx_emby_observed_series,priority:2"`
	ItemID          string                 `json:"item_id" gorm:"index:idx_emby_observed_item,priority:3"`
	PartOfItemID    string                 `json:"part_of_item_id" gorm:"index:idx_emby_observed_part,priority:3"`
	SeasonID        string                 `json:"season_id" gorm:"index:idx_emby_observed_season,priority:3"`
	SeriesID        string                 `json:"series_id" gorm:"index:idx_emby_observed_series,priority:3"`
}

func (v74EmbyObservedEvidenceIndex) TableName() string { return "emby_observed_evidence_indices" }

type v74EmbyItemMembership struct {
	models.BaseModel

	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;uniqueIndex:idx_emby_membership_item,priority:0;index:idx_emby_membership_part,priority:0;index:idx_emby_membership_season,priority:0;index:idx_emby_membership_series,priority:0"`
	ServerID        string                 `json:"server_id" gorm:"uniqueIndex:idx_emby_membership_item,priority:1;index:idx_emby_membership_part,priority:1;index:idx_emby_membership_season,priority:1;index:idx_emby_membership_series,priority:1"`
	ItemID          string                 `json:"item_id" gorm:"uniqueIndex:idx_emby_membership_item,priority:2"`
	ServerConfigKey string                 `json:"server_config_key" gorm:"index:idx_emby_membership_part,priority:2;index:idx_emby_membership_season,priority:2;index:idx_emby_membership_series,priority:2"`
	SnapshotID      uint                   `json:"snapshot_id"`
	ItemType        string                 `json:"item_type"`
	PartOfItemID    string                 `json:"part_of_item_id" gorm:"index:idx_emby_membership_part,priority:3"`
	SeasonID        string                 `json:"season_id" gorm:"index:idx_emby_membership_season,priority:3"`
	SeriesID        string                 `json:"series_id" gorm:"index:idx_emby_membership_series,priority:3"`
}

func (v74EmbyItemMembership) TableName() string { return "emby_item_memberships" }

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

func (v74ScrapeSettings) TableName() string { return "scrape_settings" }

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

func (v74ScrapePath) TableName() string { return "scrape_paths" }

type v74MovieCategory struct {
	models.BaseModel

	Name     string `json:"name"`
	GenreIds string `json:"-"`
	Language string `json:"-"`
}

func (v74MovieCategory) TableName() string { return "movie_categories" }

type v74TvShowCategory struct {
	models.BaseModel

	Name      string `json:"name"`
	GenreIds  string `json:"-"`
	Countries string `json:"-"`
}

func (v74TvShowCategory) TableName() string { return "tv_show_categories" }

type v74ScrapePathCategory struct {
	models.BaseModel

	ScrapePathId uint   `json:"scrape_path_id"`
	CategoryId   uint   `json:"category_id"`
	FileId       string `json:"file_id"`
}

func (v74ScrapePathCategory) TableName() string { return "scrape_path_categories" }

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

func (v74ScrapeMediaFile) TableName() string { return "scrape_media_files" }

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

func (v74Media) TableName() string { return "media" }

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

func (v74MediaEpisode) TableName() string { return "media_episodes" }

type v74ScrapeStrmPath struct {
	models.BaseModel

	ScrapePathID uint `json:"scrape_path_id" gorm:"uniqueIndex:scrape_path_id_strm_path_id"`
	StrmPathID   uint `json:"strm_path_id" gorm:"uniqueIndex:scrape_path_id_strm_path_id"`
}

func (v74ScrapeStrmPath) TableName() string { return "scrape_strm_paths" }

type v74RequestStat struct {
	models.BaseModel

	RequestTime int64  `json:"request_time" gorm:"index"`
	URL         string `json:"url" gorm:"type:text"`
	Method      string `json:"method" gorm:"type:varchar(10)"`
	Duration    int64  `json:"duration"`
	IsThrottled bool   `json:"is_throttled"`
	AccountID   uint   `json:"account_id" gorm:"index;default:0"`
}

func (v74RequestStat) TableName() string { return "request_stats" }

// 7 张 v74 notification_* 影子模型：created_at / updated_at 为 time.Time（SQLite DATETIME / PG TIMESTAMPTZ）。
type v74NotificationChannel struct {
	ID          uint   `json:"id" gorm:"primaryKey"`
	ChannelType string `json:"channel_type" gorm:"index:idx_channel_type"`
	ChannelName string `json:"channel_name"`
	Description string `json:"description"`
	IsEnabled   bool   `json:"is_enabled" gorm:"default:true"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (v74NotificationChannel) TableName() string { return "notification_channels" }

type v74TelegramChannelConfig struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"uniqueIndex:idx_telegram_channel"`
	BotToken  string `json:"bot_token"`
	ChatID    string `json:"chat_id"`
	ProxyURL  string `json:"proxy_url"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (v74TelegramChannelConfig) TableName() string { return "telegram_channel_configs" }

type v74MeoWChannelConfig struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"uniqueIndex:idx_meow_channel"`
	Nickname  string `json:"nickname"`
	Endpoint  string `json:"endpoint" gorm:"default:http://api.chuckfang.com"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (v74MeoWChannelConfig) TableName() string { return "meo_w_channel_configs" }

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

func (v74BarkChannelConfig) TableName() string { return "bark_channel_configs" }

type v74ServerChanChannelConfig struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"uniqueIndex:idx_serverchan_channel"`
	SCKEY     string `json:"sc_key"`
	Endpoint  string `json:"endpoint" gorm:"default:https://sc.ftqq.com"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (v74ServerChanChannelConfig) TableName() string { return "server_chan_channel_configs" }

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

func (v74CustomWebhookChannelConfig) TableName() string { return "custom_webhook_channel_configs" }

type v74NotificationRule struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"index"`
	EventType string `json:"event_type" gorm:"index"`
	IsEnabled bool   `json:"is_enabled" gorm:"default:true"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (v74NotificationRule) TableName() string { return "notification_rules" }

// allV74ShadowTables 返回完整 54 张 v74 表模型（46 张影子表 + 8 张结构未变表）。
func allV74ShadowTables() []any {
	return []any{
		&v74Migrator{}, &models.DirectoryOperation{},
		&v74BackupConfig{}, &v74BackupRecord{},
		&v74User{}, &v74ApiKey{}, &models.UserSession{}, &v74Settings{}, &v74FnosProxyConfig{}, &v74Sync{}, &v74Account{},
		&v74SyncPath{}, &v74SyncFile{}, &models.SyncRootEvidence{}, &models.SyncPathScrapePath{}, &v74DirectoryUploadRule{}, &models.DirectoryUploadProcessedFile{}, &models.SyncPathIdempotencyRecord{},
		&v74ScrapeSettings{}, &v74ScrapePath{}, &v74MovieCategory{}, &v74TvShowCategory{}, &v74ScrapePathCategory{},
		&v74ScrapeMediaFile{}, &v74Media{}, &models.MediaSeason{}, &v74MediaEpisode{}, &v74ScrapeStrmPath{},
		&v74RequestStat{}, &v74EmbyConfig{}, &v74JellyfinConfig{}, &v74EmbyMediaItem{}, &v74EmbyMediaSyncFile{}, &v74EmbyLibrary{}, &v74EmbyLibrarySyncPath{}, &v74EmbyLibraryRefreshTask{},
		&v74EmbyIndexState{}, &v74EmbyItemState{}, &v74EmbyItemEvidence{}, &v74EmbyWebhookRecord{}, &v74EmbyWebhookTarget{}, &v74EmbyObservedEvidenceIndex{}, &v74EmbyItemMembership{},
		&v74DbDownloadTask{}, &v74DbUploadTask{}, &models.UploadSession{}, &v74StrmGenerationTask{},
		&v74NotificationChannel{}, &v74TelegramChannelConfig{}, &v74MeoWChannelConfig{}, &v74BarkChannelConfig{},
		&v74ServerChanChannelConfig{}, &v74CustomWebhookChannelConfig{}, &v74NotificationRule{},
	}
}

func createCompleteV74Schema(t *testing.T, conn *gorm.DB) {
	t.Helper()
	tables := allV74ShadowTables()
	if len(tables) != 54 {
		t.Fatalf("v74 影子表数量 = %d，期望 54", len(tables))
	}
	if err := conn.AutoMigrate(tables...); err != nil {
		t.Fatalf("构建完整 54 表 v74 结构失败：%v", err)
	}
	if err := conn.Create(&v74Migrator{VersionCode: 74}).Error; err != nil {
		t.Fatalf("写入 v74 migrator 失败：%v", err)
	}
}

func setupIsolatedUpgradeEnv(t *testing.T) (string, string) {
	t.Helper()
	prevConfigDir := helpers.ConfigDir
	prevRootDir := helpers.RootDir
	prevGlobalCfg := helpers.GlobalConfig
	prevLogger := helpers.AppLogger
	prevDB := db.Db

	rootDir := t.TempDir()
	configDir := filepath.Join(rootDir, "config")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	helpers.RootDir = rootDir
	helpers.ConfigDir = configDir
	helpers.GlobalConfig = helpers.Config{}
	helpers.ResetLegacyClassAConfig()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	t.Cleanup(func() {
		helpers.ConfigDir = prevConfigDir
		helpers.RootDir = prevRootDir
		helpers.GlobalConfig = prevGlobalCfg
		helpers.ResetLegacyClassAConfig()
		helpers.AppLogger = prevLogger
		db.Db = prevDB
	})
	return rootDir, configDir
}

func openUpgradeSQLiteDB(t *testing.T, path string) *gorm.DB {
	t.Helper()
	conn, err := gorm.Open(sqlite.Open(path+"?_pragma=foreign_keys(1)"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("打开测试 SQLite 失败：%v", err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return conn
}

type v74UpgradeExpectedKeys struct {
	embyOldServerKey     string
	embyOldConfigKey     string
	jellyfinOldServerKey string
	jellyfinOldConfigKey string
	embyNewServerKey     string
	embyNewConfigKey     string
	jellyfinNewServerKey string
	jellyfinNewConfigKey string
	notifUnixTime        int64
	scrapeLastUnix       int64
	scrapeNextUnix       int64
}

func seedFullV74UpgradeFixture(t *testing.T, conn *gorm.DB) v74UpgradeExpectedKeys {
	t.Helper()
	createCompleteV74Schema(t, conn)

	// 1. 用户与 API Key（测试 SQLite 外键重建顺序）
	user := v74User{BaseModel: models.BaseModel{ID: 1}, SingletonKey: 1, Username: "admin", Password: "hashed-password"}
	if err := conn.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	apiKey := v74ApiKey{BaseModel: models.BaseModel{ID: 1}, UserID: 1, Name: "cli", KeyHash: "hash-1", KeyPrefix: "qms-1111", IsActive: true}
	if err := conn.Create(&apiKey).Error; err != nil {
		t.Fatal(err)
	}

	// 2. 4 个网盘账号（115 / baidupan / openlist / local）
	accounts := []v74Account{
		{BaseModel: models.BaseModel{ID: 1}, Name: "115-main", SourceType: models.SourceType115, AppId: "app-115", AppIdName: "Custom115", Token: "tok-115", RefreshToken: "ref-115", TokenExpiriesTime: 1800000000, UserId: "uid-115", Username: "u115", TokenFailedReason: "none"},
		{BaseModel: models.BaseModel{ID: 2}, Name: "baidu-main", SourceType: models.SourceTypeBaiduPan, Token: "tok-bd", UserId: "uid-bd", Username: "ubd"},
		{BaseModel: models.BaseModel{ID: 3}, Name: "openlist-main", SourceType: models.SourceTypeOpenList, Token: "tok-ol", UserId: "uid-ol", Username: "uol", Password: "pw", BaseUrl: "https://ol.example"},
		{BaseModel: models.BaseModel{ID: 4}, Name: "local-main", SourceType: models.SourceTypeLocal, UserId: "uid-local"},
	}
	if err := conn.Create(&accounts).Error; err != nil {
		t.Fatal(err)
	}

	// 3. Settings（包含 min_video_size=104857600 需修复为 100，以及历史残留列）
	settingsRow := v74Settings{
		BaseModel:          models.BaseModel{ID: 1},
		DownloadThreads:    4,
		UploadThreads:      2,
		FileDetailThreads:  3,
		OpenlistQPS:        5,
		OpenlistRetry:      2,
		OpenlistRetryDelay: 30,
		FileListPageSize:   1000,
		LocalProxy:         1,
		StrmBaseUrl:        "http://127.0.0.1:12333",
		Cron:               "0 4 * * *",
		MinVideoSize:       104857600, // 历史错误字节值，迁移后必须修为 100 MB
		VideoExt:           `[".mkv",".mp4"]`,
		MetaExt:            `[".nfo",".jpg"]`,
		ExcludeName:        `["sample"]`,
		ExcludeNameRegex:   `["^\\."]`,
		UploadMeta:         1,
		DownloadMeta:       1,
		DeleteDir:          1,
		AddPath:            3,
		CheckMetaMtime:     1,
		HttpProxy:          "http://127.0.0.1:7890",
		BaiDuPanQPS:        9,
		BaiDuPanQPM:        100,
		BaiDuPanQPH:        1000,
		BaiDuPanQPT:        10000,
	}
	if err := conn.Create(&settingsRow).Error; err != nil {
		t.Fatal(err)
	}

	// 4. Backup / FnosProxy / RequestStat / ScrapeSettings
	if err := conn.Create(&v74BackupConfig{BaseModel: models.BaseModel{ID: 1}, BackupEnabled: 1, BackupCron: "0 2 * * *", BackupPath: "/old", BackupRetention: 14, BackupMaxCount: 20, BackupCompress: 1, MaintenanceMode: 1, MaintenanceModeTime: 1700000099}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74BackupRecord{BaseModel: models.BaseModel{ID: 1}, TaskID: 9, Status: "completed", FilePath: "/b.zip", BackupDuration: 18, IsCompressed: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74FnosProxyConfig{BaseModel: models.BaseModel{ID: 1}, Enabled: true, FnosURL: "http://fnos.local", PathMappingsJSON: "[]", ListenPort: 5666, HttpsEnabled: true, HttpsPort: 5667}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74RequestStat{BaseModel: models.BaseModel{ID: 1}, RequestTime: 1700000100, URL: "/api/test", Method: "GET", Duration: 55, IsThrottled: true, AccountID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74ScrapeSettings{BaseModel: models.BaseModel{ID: 1}, TmdbAccessToken: "tmdb-tok", TmdbLanguage: "zh-CN", EnableAi: models.AiActionAssist, AiTimeout: 45, FanartApiKey: "fanart-key"}).Error; err != nil {
		t.Fatal(err)
	}

	// 5. SyncPath + Sync + SyncFile（4-provider Gate A Lock B3）+ DirectoryUploadRule + Upload/Download/Strm Tasks + Orphans
	sp1 := v74SyncPath{BaseModel: models.BaseModel{ID: 1}, BaseCid: "cid-1", LocalPath: "/strm/sp1", RemotePath: "/movies", SourceType: models.SourceType115, AccountId: 1, EnableCron: true, DirectoryUploadEnabled: true, VideoExt: `[".mkv"]`, MetaExt: `[".nfo"]`, ExcludeName: `[]`, ExcludeNameRegex: `[]`, BaiduSyncMethod: 2}
	sp2 := v74SyncPath{BaseModel: models.BaseModel{ID: 2}, BaseCid: "cid-2", LocalPath: "/strm/sp2", RemotePath: "/tv", SourceType: models.SourceTypeBaiduPan, AccountId: 2, EnableCron: false, DirectoryUploadEnabled: false, VideoExt: `[".mp4"]`, MetaExt: `[".jpg"]`, ExcludeName: `[]`, ExcludeNameRegex: `[]`}
	if err := conn.Create(&[]v74SyncPath{sp1, sp2}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74Sync{BaseModel: models.BaseModel{ID: 1}, SyncPathId: 1, Total: 42, FinishAt: 1700000500, NewStrm: 10, NewMeta: 5, NewUpload: 2, NetFileStartAt: 100, NetFileFinishAt: 200, LocalFileStartAt: 200, LocalFileFinishAt: 300, BaseCid: "cid-1", FailReason: "none"}).Error; err != nil {
		t.Fatal(err)
	}

	syncFiles := []v74SyncFile{
		{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceType115, AccountId: 1, SyncPathId: 1, FileId: "115-fid", ParentId: "115-pid", FileName: "m115.mkv", FileSize: 1000, PickCode: "115-pick", Sha1: "115-sha1", MTime: 1700000001, Path: "/movies/115", LocalFilePath: "/strm/sp1/m115.strm", IsVideo: true},
		{BaseModel: models.BaseModel{ID: 2}, SourceType: models.SourceTypeBaiduPan, AccountId: 2, SyncPathId: 2, FileId: "/tv/bd.mkv", ParentId: "/tv", FileName: "bd.mkv", FileSize: 2000, PickCode: "99887766", Sha1: "bd-md5-hash", MTime: 1700000002, Path: "/tv", LocalFilePath: "/strm/sp2/bd.strm", IsVideo: true},
		{BaseModel: models.BaseModel{ID: 3}, SourceType: models.SourceTypeOpenList, AccountId: 3, SyncPathId: 1, FileId: "/ol/movie.mkv", ParentId: "/ol", FileName: "ol.mkv", FileSize: 3000, PickCode: "https://ol.example/d/ol/movie.mkv?sign=legacy", Sha1: "ignored-sha", OpenlistObjectId: "ol-obj-1", OpenlistSHA1: "ol-sha1-1", OpenlistMD5: "ol-md5-1", OpenlistSign: "sign-1", MTime: 1700000003, Path: "/ol", LocalFilePath: "/strm/sp1/ol.strm", IsVideo: true},
		{BaseModel: models.BaseModel{ID: 4}, SourceType: models.SourceTypeLocal, AccountId: 4, SyncPathId: 1, FileId: "/local/vid.mkv", ParentId: "/local", FileName: "vid.mkv", FileSize: 4000, PickCode: "/local/vid.mkv", Sha1: "local-sha", MTime: 1700000004, Path: "/local", LocalFilePath: "/strm/sp1/vid.strm", IsVideo: true},
	}
	if err := conn.Create(&syncFiles).Error; err != nil {
		t.Fatal(err)
	}

	rules := []v74DirectoryUploadRule{
		{BaseModel: models.BaseModel{ID: 1}, SyncPathId: 1, AccountId: 1, Enabled: true, MonitorPath: "/watch/movies", RemoteRootPath: "/movies/uploads", RemoteRootId: "up-1", IgnorePatternsStr: `["*.tmp"]`},
		{BaseModel: models.BaseModel{ID: 2}, SyncPathId: 2, AccountId: 2, Enabled: true, MonitorPath: "/watch/tv", RemoteRootPath: "/tv/uploads", RemoteRootId: "up-2"},
		{BaseModel: models.BaseModel{ID: 3}, SyncPathId: 0, AccountId: 1, Enabled: true, MonitorPath: "/watch/standalone", RemoteRootPath: "/standalone", RemoteRootId: "up-3"},
	}
	if err := conn.Create(&rules).Error; err != nil {
		t.Fatal(err)
	}
	uploadTasks := []v74DbUploadTask{
		{BaseModel: models.BaseModel{ID: 1}, AccountId: 1, SyncPathId: 1, SourceType: models.SourceType115, Source: models.UploadSourceDirectoryMonitor, LocalFullPath: "/watch/movies/a.mkv", RemoteFullPath: "/movies/uploads/a.mkv", RemotePathId: "up-1", FileName: "a.mkv", Status: models.UploadStatusCompleted, StartTime: 10, EndTime: 20, Error: "err-u1", LastRetryTime: 15},
		{BaseModel: models.BaseModel{ID: 2}, AccountId: 1, SyncPathId: 1, SourceType: models.SourceType115, Source: models.UploadSourceDirectoryMonitor, LocalFullPath: "/watch/movies/b.mkv", RemoteFullPath: "/movies/uploads/b.mkv", RemotePathId: "up-1", FileName: "b.mkv", Status: models.UploadStatusPending},
	}
	if err := conn.Create(&uploadTasks).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&models.DirectoryUploadProcessedFile{BaseModel: models.BaseModel{ID: 1}, RuleId: 1, SyncPathId: 1, AccountId: 1, ScopeHash: "s1", SourceKey: "k1", UploadTaskId: 1}).Error; err != nil {
		t.Fatal(err)
	}
	// UploadSession：1 条有效（task 1），1 条孤儿（task 999）
	if err := conn.Create(&[]models.UploadSession{
		{BaseModel: models.BaseModel{ID: 1}, UploadTaskId: 1, UploadId: "valid-sess"},
		{BaseModel: models.BaseModel{ID: 2}, UploadTaskId: 999, UploadId: "orphan-sess"},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74DbDownloadTask{BaseModel: models.BaseModel{ID: 1}, AccountId: 1, SyncPathId: 1, SourceType: models.SourceTypeEmbyMedia, Source: models.DownloadSourceEmbyMedia, EmbyItemId: "item-101", MediaServerID: "srv-emby", Size: 512, StartTime: 100, EndTime: 110, Error: "dl-err", LastRetryTime: 105, Status: models.DownloadStatusFailed}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74StrmGenerationTask{BaseModel: models.BaseModel{ID: 1}, Source: models.StrmGenerationSourceUploadCompleted, UploadTaskId: 1, SyncPathId: 1, AccountId: 1, FileName: "a.mkv", RefreshEmby: true, RemotePathsStr: `["/movies"]`, RefreshTargetsStr: `[{"item_id":"101"}]`, LastRetryTime: 222}).Error; err != nil {
		t.Fatal(err)
	}

	// 6. ScrapePath / Categories / ScrapeMediaFile / Media / MediaSeason / MediaEpisode + Orphans
	lastRunTime := time.Date(2026, 6, 1, 10, 30, 0, 0, time.UTC)
	nextRunTime := time.Date(2026, 6, 2, 10, 30, 0, 0, time.UTC)
	scrapePaths := []v74ScrapePath{
		{BaseModel: models.BaseModel{ID: 1}, AccountId: 1, SourceType: models.SourceType115, MediaType: models.MediaTypeMovie, DeletedKeyword: `["ads"]`, VideoExt: `[".mkv"]`, MinVideoFileSize: 1024, EnableCategory: true, EnableAi: models.AiActionAssist, EnableFanartTv: true, EnableCron: true, CronEnabled: 0, LastCronRun: lastRunTime.Format(time.RFC3339), NextCronRun: nextRunTime.Format(time.RFC3339)},
		{BaseModel: models.BaseModel{ID: 2}, AccountId: 1, SourceType: models.SourceType115, MediaType: models.MediaTypeTvShow, EnableCron: false, CronEnabled: 1, LastCronRun: "", NextCronRun: ""},
		{BaseModel: models.BaseModel{ID: 3}, AccountId: 1, SourceType: models.SourceType115, MediaType: models.MediaTypeMovie, EnableCron: false, CronEnabled: 1, LastCronRun: "", NextCronRun: ""},
	}
	if err := conn.Create(&scrapePaths).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec("UPDATE scrape_paths SET enable_cron = NULL WHERE id = 3").Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74MovieCategory{BaseModel: models.BaseModel{ID: 1}, Name: "动作", GenreIds: `[28]`, Language: `["zh"]`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74TvShowCategory{BaseModel: models.BaseModel{ID: 1}, Name: "国产剧", GenreIds: `[18]`, Countries: `["CN"]`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74ScrapePathCategory{BaseModel: models.BaseModel{ID: 1}, ScrapePathId: 1, CategoryId: 1, FileId: "cat-dir-1"}).Error; err != nil {
		t.Fatal(err)
	}
	// 有效 & 孤儿 Media / MediaSeason / MediaEpisode / ScrapeMediaFile / SyncRootEvidence / SyncPathScrapePath / ScrapeStrmPath
	if err := conn.Create(&[]v74Media{
		{BaseModel: models.BaseModel{ID: 1}, ScrapePathId: 1, MediaType: models.MediaTypeMovie, Name: "ValidMovie", OriginalCountryJson: `["US"]`, Num: "ABC-001", VideoOpenListSign: "s-valid", SubtitleFileJson: `[]`},
		{BaseModel: models.BaseModel{ID: 2}, ScrapePathId: 999, MediaType: models.MediaTypeTvShow, Name: "OrphanShow"},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]models.MediaSeason{
		{BaseModel: models.BaseModel{ID: 1}, MediaId: 1, SeasonNumber: 1},
		{BaseModel: models.BaseModel{ID: 2}, MediaId: 2, SeasonNumber: 1},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74MediaEpisode{
		{BaseModel: models.BaseModel{ID: 1}, MediaId: 1, MediaSeasonId: 1, EpisodeNumber: 1, VideoOpenListSign: "ep-s", SubtitleFileJson: `["a.srt"]`},
		{BaseModel: models.BaseModel{ID: 2}, MediaId: 2, MediaSeasonId: 2, EpisodeNumber: 1},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74ScrapeMediaFile{
		{BaseModel: models.BaseModel{ID: 1}, ScrapePathId: 1, MediaId: 1, MediaSeasonId: 1, MediaEpisodeId: 1, SubtitleFileJson: `["a.srt"]`, EnableCategory: true, VideoFilename: "valid.mkv", FailedReason: "", ScanTime: 11, ScrapeTime: 22, RenameTime: 33, ReScrapeTime: 44, IsReScrape: true, TvIsRename: true, SeasonIsRename: true},
		{BaseModel: models.BaseModel{ID: 2}, ScrapePathId: 999, MediaId: 2, MediaSeasonId: 2, MediaEpisodeId: 2, VideoFilename: "orphan.mkv"},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]models.SyncRootEvidence{
		{BaseModel: models.BaseModel{ID: 1}, SyncPathID: 1, SourceType: models.SourceType115, AccountID: 1, RootFileID: "cid-1"},
		{BaseModel: models.BaseModel{ID: 2}, SyncPathID: 999, SourceType: models.SourceType115, AccountID: 1, RootFileID: "cid-orphan"},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]models.SyncPathScrapePath{
		{BaseModel: models.BaseModel{ID: 1}, SyncPathId: 1, ScrapePathId: 1},
		{BaseModel: models.BaseModel{ID: 2}, SyncPathId: 999, ScrapePathId: 1},
		{BaseModel: models.BaseModel{ID: 3}, SyncPathId: 1, ScrapePathId: 999},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74ScrapeStrmPath{
		{BaseModel: models.BaseModel{ID: 1}, ScrapePathID: 1, StrmPathID: 1},
		{BaseModel: models.BaseModel{ID: 2}, ScrapePathID: 999, StrmPathID: 1},
		{BaseModel: models.BaseModel{ID: 3}, ScrapePathID: 1, StrmPathID: 999},
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 7. Emby + Jellyfin 配置及 Gate A Lock B2 全部 6 张表（Jellyfin 旧 id=1，合并后 id=2，必触发键重写！）
	embyMappings := []models.EmbyPathMapping{{EmbyRoot: "/emby", LocalRoot: "/strm/sp1"}}
	jfMappings := []models.EmbyPathMapping{{EmbyRoot: "/jf", LocalRoot: "/strm/sp2"}}
	embyRow := v74EmbyConfig{
		BaseModel:                models.BaseModel{ID: 1, CreatedAt: 100, UpdatedAt: 200},
		Enabled:                  true,
		EmbyUrl:                  "http://emby.local:8096",
		EmbyApiKey:               "emby-secret-key",
		SyncEnabled:              1,
		SyncAllLibraries:         1,
		EnableDeleteNetdisk:      1,
		EnableRefreshLibrary:     1,
		EnableMediaNotification:  1,
		EnableExtractMediaInfo:   1,
		EnableAuth:               1,
		EnableDailyFirstFullSync: 1,
		EnablePlaybackOverview:   1,
		EnablePlaybackProgress:   1,
		LastSyncTime:             1700001000,
		SyncCron:                 "*/30 * * * *",
		SelectedLibraries:        `["lib-emby"]`,
		PathMappingsJSON:         embyJSON(embyMappings),
	}
	jfRow := v74JellyfinConfig{
		BaseModel:            models.BaseModel{ID: 1, CreatedAt: 150, UpdatedAt: 250},
		Enabled:              true,
		JellyfinUrl:          "http://jellyfin.local:8096",
		JellyfinApiKey:       "jf-secret-key",
		SyncEnabled:          1,
		SyncAllLibraries:     0,
		EnableDeleteNetdisk:  1,
		EnableRefreshLibrary: 1,
		LastSyncTime:         1700002000,
		SyncCron:             "0 * * * *",
		SelectedLibraries:    `["lib-jf"]`,
		PathMappingsJSON:     embyJSON(jfMappings),
	}
	if err := conn.Create(&embyRow).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&jfRow).Error; err != nil {
		t.Fatal(err)
	}
	// v74 jellyfin_config.sync_all_libraries 带有 gorm:"default:1"，显式写回 0 覆盖默认插入值。
	if err := conn.Table("jellyfin_config").Where("id = ?", jfRow.ID).Update("sync_all_libraries", 0).Error; err != nil {
		t.Fatal(err)
	}

	embyOldServerKey := models.LegacyV74EmbyServerConfigIdentity(1, embyRow.EmbyUrl, embyRow.EmbyApiKey)
	embyOldConfigKey := models.LegacyV74EmbyConfigIdentity(1, embyRow.EmbyUrl, embyRow.EmbyApiKey, 1, 1, embyRow.SelectedLibraries, embyMappings)
	jfOldServerKey := models.LegacyV74EmbyServerConfigIdentity(1, jfRow.JellyfinUrl, jfRow.JellyfinApiKey)
	jfOldConfigKey := models.LegacyV74EmbyConfigIdentity(1, jfRow.JellyfinUrl, jfRow.JellyfinApiKey, 1, 0, jfRow.SelectedLibraries, jfMappings)

	embyNewServerKey := models.LegacyV74EmbyServerConfigIdentity(1, embyRow.EmbyUrl, embyRow.EmbyApiKey)
	embyNewConfigKey := models.LegacyV74EmbyConfigIdentity(1, embyRow.EmbyUrl, embyRow.EmbyApiKey, 1, 1, embyRow.SelectedLibraries, embyMappings)
	jfNewServerKey := models.LegacyV74EmbyServerConfigIdentity(2, jfRow.JellyfinUrl, jfRow.JellyfinApiKey)
	jfNewConfigKey := models.LegacyV74EmbyConfigIdentity(2, jfRow.JellyfinUrl, jfRow.JellyfinApiKey, 1, 0, jfRow.SelectedLibraries, jfMappings)

	if jfOldServerKey == jfNewServerKey || jfOldConfigKey == jfNewConfigKey {
		t.Fatal("测试前置断言失败：Jellyfin ID 1 -> 2 必须产生不同配置键")
	}

	if err := conn.Create(&[]v74EmbyLibrary{
		{BaseModel: models.BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, LibraryId: "lib-emby", Name: "Emby电影"},
		{BaseModel: models.BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, LibraryId: "lib-jf", Name: "JF剧集"},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74EmbyLibrarySyncPath{BaseModel: models.BaseModel{ID: 1}, MediaServerType: models.MediaServerJellyfin, LibraryId: "lib-jf", SyncPathId: 2, LibraryName: "JF剧集"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74EmbyMediaItem{BaseModel: models.BaseModel{ID: 1}, MediaServerType: models.MediaServerJellyfin, ItemId: "jf-item-1", ServerId: "srv-jf", Name: "Show", Type: "Movie", LibraryId: "lib-jf", DateCreatedTime: 1700000111, DateModifiedTime: 1700000222, SnapshotID: 2, Generation: 1, EmbyData: `{"legacy":"junk"}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74EmbyMediaSyncFile{BaseModel: models.BaseModel{ID: 1}, MediaServerType: models.MediaServerJellyfin, SyncPathId: 2, EmbyItemId: "jf-item-1", SyncFileId: 2, SnapshotID: 2}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74EmbyLibraryRefreshTask{BaseModel: models.BaseModel{ID: 1}, MediaServerType: models.MediaServerJellyfin, ServerID: "srv-jf", TaskKey: "lib:lib-jf", TargetType: "library", LibraryId: "lib-jf", LibraryName: "JF剧集", ItemIdsStr: `["jf-item-1"]`, SyncPathIdsStr: `[2]`, Status: models.EmbyLibraryRefreshStatusPending}).Error; err != nil {
		t.Fatal(err)
	}

	// Gate A Lock B2 的全部 6 张表数据（Emby + Jellyfin 并存，验证 Emby 不被误改、Jellyfin 全部重写）
	if err := conn.Create(&[]v74EmbyIndexState{
		{BaseModel: models.BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, ServerID: "srv-emby", ServerConfigKey: embyOldServerKey, ConfigKey: embyOldConfigKey, Revision: 3},
		{BaseModel: models.BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, ServerID: "srv-jf", ServerConfigKey: jfOldServerKey, ConfigKey: jfOldConfigKey, Revision: 5},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74EmbyItemState{
		{BaseModel: models.BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, ServerID: "srv-emby", ItemID: "emby-item-1", Generation: 1, SnapshotID: 1, Revision: 3},
		{BaseModel: models.BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, ServerID: "srv-jf", ItemID: "jf-item-1", Generation: 1, SnapshotID: 2, Revision: 5},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74EmbyItemEvidence{
		{BaseModel: models.BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, ServerID: "srv-emby", ServerConfigKey: embyOldServerKey, ConfigKey: embyOldConfigKey, ItemID: "emby-item-1", Generation: 1, IdentityKey: "idk-e", EvidenceKey: "evk-e", ItemJSON: `{"item_id":"emby-item-1"}`, FilesJSON: `[]`, SidecarsJSON: `{}`},
		{BaseModel: models.BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, ServerID: "srv-jf", ServerConfigKey: jfOldServerKey, ConfigKey: jfOldConfigKey, ItemID: "jf-item-1", Generation: 1, IdentityKey: "idk-j", EvidenceKey: "evk-j", ItemJSON: `{"item_id":"jf-item-1"}`, FilesJSON: `[]`, SidecarsJSON: `{}`},
	}).Error; err != nil {
		t.Fatal(err)
	}

	// Webhook 记录含 64 位整数（9007199254740993 超出 float64 精确整数范围）与嵌套 owners[].evidence 配置键
	jfInputJSON := `{"media_server_type":"jellyfin","server_id":"srv-jf","server_config_key":"` + jfOldServerKey + `","config_key":"` + jfOldConfigKey + `","precision_id":9007199254740993,"owners":[{"evidence":{"id":2,"server_id":"srv-jf","server_config_key":"` + jfOldServerKey + `","config_key":"` + jfOldConfigKey + `","item_id":"jf-item-1","generation":1,"identity_key":"idk-j","evidence_key":"evk-j","item_json":"{\"item_id\":\"jf-item-1\"}","files_json":"[]","sidecars_json":"{}"}}]}`
	jfPlanJSON := `{"input":{"server_config_key":"` + jfOldServerKey + `","owners":[{"evidence":{"server_config_key":"` + jfOldServerKey + `","config_key":"` + jfOldConfigKey + `"}}]}}`
	embyInputJSON := `{"media_server_type":"emby","server_id":"srv-emby","server_config_key":"` + embyOldServerKey + `","owners":[{"evidence":{"id":1,"server_config_key":"` + embyOldServerKey + `","config_key":"` + embyOldConfigKey + `"}}]}`

	if err := conn.Create(&[]v74EmbyWebhookRecord{
		{BaseModel: models.BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, Event: "library.deleted", ServerID: "srv-emby", ServerConfigKey: embyOldServerKey, ItemID: "emby-item-1", Status: models.EmbyWebhookDone, InputJSON: embyInputJSON},
		{BaseModel: models.BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, Event: "library.deleted", ServerID: "srv-jf", ServerConfigKey: jfOldServerKey, ItemID: "jf-item-1", Status: models.EmbyWebhookPending, InputJSON: jfInputJSON, PlanJSON: jfPlanJSON},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74EmbyWebhookTarget{
		{BaseModel: models.BaseModel{ID: 1}, RecordID: 1, ServerID: "srv-emby", ServerConfigKey: embyOldServerKey, TargetKey: "tk-emby", Outcome: models.EmbyDeletionDeleted},
		{BaseModel: models.BaseModel{ID: 2}, RecordID: 2, ServerID: "srv-jf", ServerConfigKey: jfOldServerKey, TargetKey: "tk-jf", Outcome: models.EmbyDeletionUnresolved},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74EmbyObservedEvidenceIndex{
		{BaseModel: models.BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, RecordID: 1, RefIndex: 0, EvidenceID: 1, ServerID: "srv-emby", ServerConfigKey: embyOldServerKey, ItemID: "emby-item-1"},
		{BaseModel: models.BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, RecordID: 2, RefIndex: 0, EvidenceID: 2, ServerID: "srv-jf", ServerConfigKey: jfOldServerKey, ItemID: "jf-item-1"},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74EmbyItemMembership{
		{BaseModel: models.BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, ServerID: "srv-emby", ServerConfigKey: embyOldServerKey, ItemID: "emby-item-1", SnapshotID: 1, ItemType: "Movie"},
		{BaseModel: models.BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, ServerID: "srv-jf", ServerConfigKey: jfOldServerKey, ItemID: "jf-item-1", SnapshotID: 2, ItemType: "Movie"},
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 8. 全部 7 张 notification_* 表（非零时间 + 零值时间 + ServerChan sckey + 重复 notification_rules 去重）
	notifTime := time.Date(2026, 5, 20, 8, 0, 0, 0, time.UTC)
	notifLater := notifTime.Add(2 * time.Hour)
	zeroTime := time.Time{}

	if err := conn.Create(&[]v74NotificationChannel{
		{ID: 1, ChannelType: "telegram", ChannelName: "TG", IsEnabled: true, CreatedAt: notifTime, UpdatedAt: notifLater},
		{ID: 2, ChannelType: "meow", ChannelName: "MeoW", IsEnabled: true, CreatedAt: notifTime, UpdatedAt: zeroTime},
		{ID: 3, ChannelType: "bark", ChannelName: "Bark", IsEnabled: true, CreatedAt: notifTime, UpdatedAt: notifTime},
		{ID: 4, ChannelType: "serverchan", ChannelName: "SC", IsEnabled: true, CreatedAt: notifTime, UpdatedAt: notifTime},
		{ID: 5, ChannelType: "custom_webhook", ChannelName: "WH", IsEnabled: true, CreatedAt: notifTime, UpdatedAt: notifTime},
	}).Error; err != nil {
		t.Fatal(err)
	}
	// 绕过 GORM autoUpdateTime，显式写入历史零值时间戳与 NULL，覆盖两种零值归零路径
	if err := conn.Exec("UPDATE notification_channels SET updated_at = ? WHERE id = 2", time.Time{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec("UPDATE notification_channels SET updated_at = NULL WHERE id = 3").Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74TelegramChannelConfig{ID: 1, ChannelID: 1, BotToken: "tg-tok", ChatID: "12345", CreatedAt: notifTime, UpdatedAt: notifTime}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74MeoWChannelConfig{ID: 1, ChannelID: 2, Nickname: "cat", CreatedAt: notifTime, UpdatedAt: notifTime}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74BarkChannelConfig{ID: 1, ChannelID: 3, DeviceKey: "bark-key", CreatedAt: notifTime, UpdatedAt: notifTime}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74ServerChanChannelConfig{ID: 1, ChannelID: 4, SCKEY: "SCT-SECRET-KEY", Endpoint: "https://sctapi.ftqq.com", CreatedAt: notifTime, UpdatedAt: notifTime}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74CustomWebhookChannelConfig{ID: 1, ChannelID: 5, Endpoint: "https://hook.example", Method: "POST", CreatedAt: notifTime, UpdatedAt: notifTime}).Error; err != nil {
		t.Fatal(err)
	}
	// 重复规则：
	// (1, "strm_sync_finish"): id=1 updated=notifTime, id=2 updated=notifLater -> 保留 id=2
	// (1, "media_scraped"):    id=3 updated=notifTime, id=4 updated=notifTime  -> 同 updated_at 按最大 id 保留 id=4
	if err := conn.Create(&[]v74NotificationRule{
		{ID: 1, ChannelID: 1, EventType: "strm_sync_finish", IsEnabled: false, CreatedAt: notifTime, UpdatedAt: notifTime},
		{ID: 2, ChannelID: 1, EventType: "strm_sync_finish", IsEnabled: true, CreatedAt: notifTime, UpdatedAt: notifLater},
		{ID: 3, ChannelID: 1, EventType: "media_scraped", IsEnabled: false, CreatedAt: notifTime, UpdatedAt: notifTime},
		{ID: 4, ChannelID: 1, EventType: "media_scraped", IsEnabled: true, CreatedAt: notifTime, UpdatedAt: notifTime},
	}).Error; err != nil {
		t.Fatal(err)
	}

	return v74UpgradeExpectedKeys{
		embyOldServerKey:     embyOldServerKey,
		embyOldConfigKey:     embyOldConfigKey,
		jellyfinOldServerKey: jfOldServerKey,
		jellyfinOldConfigKey: jfOldConfigKey,
		embyNewServerKey:     embyNewServerKey,
		embyNewConfigKey:     embyNewConfigKey,
		jellyfinNewServerKey: jfNewServerKey,
		jellyfinNewConfigKey: jfNewConfigKey,
		notifUnixTime:        notifTime.Unix(),
		scrapeLastUnix:       lastRunTime.Unix(),
		scrapeNextUnix:       nextRunTime.Unix(),
	}
}

func assertV74ToV75FullLossless(t *testing.T, conn *gorm.DB, expected v74UpgradeExpectedKeys) {
	t.Helper()

	// 1. migrator.schema_version == 75
	rec, err := readMigrationRecord(conn)
	if err != nil || rec.SchemaVersion != models.MaxVersionCode {
		t.Fatalf("升级后 migrator = %+v, err = %v，期望 schema_version=75", rec, err)
	}
	if conn.Migrator().HasColumn("migrator", "version_code") {
		t.Fatal("migrator.version_code 未被物理移除")
	}

	// 2. 全部 18 张旧表名 + emby_config / jellyfin_config 均已不存在
	for _, oldName := range legacyV74BusinessTableNames() {
		if conn.Migrator().HasTable(oldName) {
			t.Fatalf("旧表 %s 在升级后仍然存在", oldName)
		}
	}

	// 3. users & api_keys
	var user models.User
	if err := conn.First(&user, 1).Error; err != nil || user.Password != "hashed-password" {
		t.Fatalf("users 迁移异常：%+v err=%v", user, err)
	}
	var key models.ApiKey
	if err := conn.First(&key, 1).Error; err != nil || !key.IsActive || key.UserID != 1 {
		t.Fatalf("api_keys 迁移异常：%+v err=%v", key, err)
	}

	// 4. accounts
	var acc1 models.Account
	if err := conn.First(&acc1, 1).Error; err != nil || acc1.UserId != "uid-115" || acc1.Token != "tok-115" || acc1.AppIdName != "Custom115" || acc1.TokenExpiriesTime != 1800000000 || acc1.TokenFailedReason != "none" {
		t.Fatalf("accounts 迁移异常：%+v err=%v", acc1, err)
	}

	// 5. settings：min_video_size=104857600 修复为 100，Class A 配置导入，废弃列已物理删除
	var st models.Settings
	if err := conn.First(&st, 1).Error; err != nil {
		t.Fatalf("读取 settings 失败：%v", err)
	}
	if st.MinVideoSize != 100 || st.DownloadThreads != 4 || st.FileDetailThreads != 3 || st.HttpProxy != "http://127.0.0.1:7890" || st.Cron != "0 4 * * *" {
		t.Fatalf("settings 字段迁移异常：%+v", st)
	}
	if st.LogLevel != "debug" || st.LogMaxSizeMB != 25 || st.LogMaxBackups != 9 || st.LogMaxAgeDays != 14 {
		t.Fatalf("settings 日志 Class A 导入异常：level=%q size=%d backups=%d age=%d", st.LogLevel, st.LogMaxSizeMB, st.LogMaxBackups, st.LogMaxAgeDays)
	}
	if !strings.Contains(st.TrustedOriginsJSON, "https://ui.example") {
		t.Fatalf("settings trusted_origins_json = %q，期望包含 https://ui.example", st.TrustedOriginsJSON)
	}
	for _, droppedCol := range []string{
		"use_telegram", "telegram_bot_token", "telegram_chat_id", "meo_w_name", "emby_url", "emby_api_key",
		"bai_du_pan_qps", "bai_du_pan_qpm", "bai_du_pan_qph", "bai_du_pan_qpt",
		"download_threads", "file_detail_threads", "http_proxy", "cron", "min_video_size",
		"auth_server", "new_auth_server", "baidupan_app_id", "cache_size_bytes",
	} {
		if conn.Migrator().HasColumn("settings", droppedCol) {
			t.Fatalf("settings 废弃/旧列 %s 未被物理移除", droppedCol)
		}
	}

	// 6. backup_configs / backup_records / fnos_proxy_configs / request_stats 及各表真实历史退休列物理删除校验
	var bc models.BackupConfig
	if err := conn.First(&bc, 1).Error; err != nil || bc.BackupEnabled != 1 || bc.BackupCron != "0 2 * * *" || bc.BackupRetention != 14 || bc.BackupMaxCount != 20 {
		t.Fatalf("backup_configs 迁移异常：%+v err=%v", bc, err)
	}
	if loadedBC := models.GetOrCreateBackupConfig(); loadedBC == nil || loadedBC.ID != 1 || loadedBC.BackupCompress != 1 {
		t.Fatalf("GetOrCreateBackupConfig() 应对已有记录归一化 BackupCompress=1：%+v", loadedBC)
	}
	for _, droppedCol := range []string{"maintenance_mode", "maintenance_mode_time", "backup_path", "backup_compress"} {
		if conn.Migrator().HasColumn("backup_configs", droppedCol) {
			t.Fatalf("backup_configs 历史退休列 %s 未被物理移除", droppedCol)
		}
	}
	var br models.BackupRecord
	if err := conn.First(&br, 1).Error; err != nil || br.BackupDuration != 18 || !br.IsCompressed {
		t.Fatalf("backup_records 迁移异常：%+v err=%v", br, err)
	}
	var fnos models.FnosProxyConfig
	if err := conn.First(&fnos, 1).Error; err != nil || !fnos.Enabled || fnos.FnosURL != "http://fnos.local" {
		t.Fatalf("fnos_proxy_configs 迁移异常：%+v err=%v", fnos, err)
	}
	for _, droppedCol := range []string{"listen_port", "https_enabled", "https_port"} {
		if conn.Migrator().HasColumn("fnos_proxy_configs", droppedCol) {
			t.Fatalf("fnos_proxy_configs 历史退休列 %s 未被物理移除", droppedCol)
		}
	}
	for _, droppedCol := range []string{"baidu_sync_method", "directory_upload_enabled"} {
		if conn.Migrator().HasColumn("sync_paths", droppedCol) {
			t.Fatalf("sync_paths 历史退休列 %s 未被物理移除", droppedCol)
		}
	}
	if conn.Migrator().HasColumn("media_server_items", "emby_data") {
		t.Fatal("media_server_items 历史退休列 emby_data 未被物理移除")
	}
	if conn.Migrator().HasColumn("scrape_paths", "enable_cron") {
		t.Fatal("scrape_paths 历史退休列 enable_cron 未被物理移除")
	}
	if !conn.Migrator().HasColumn("scrape_paths", "min_video_size_mb") {
		t.Fatal("scrape_paths 缺少 min_video_size_mb 列")
	}
	if conn.Migrator().HasColumn("scrape_paths", "min_video_size_bytes") {
		t.Fatal("scrape_paths 不应残留 min_video_size_bytes 列")
	}
	var rs models.RequestStat
	if err := conn.First(&rs, 1).Error; err != nil || rs.RequestTime != 1700000100 || rs.Duration != 55 || rs.AccountID != 1 {
		t.Fatalf("request_stats 迁移异常：%+v err=%v", rs, err)
	}

	// 7. Gate A Lock B3：4-provider sync_files 精确去复用
	var sf115, sfBD, sfOL, sfLocal models.SyncFile
	if err := conn.First(&sf115, 1).Error; err != nil ||
		sf115.FileId != "115-fid" || sf115.RemoteObjectId != "115-fid" || sf115.V115PickCode != "115-pick" ||
		sf115.ContentSHA1 != "115-sha1" || sf115.ContentMD5 != "" || sf115.ModifiedAt != 1700000001 || sf115.RemoteDirPath != "/movies/115" {
		t.Fatalf("115 sync_files 迁移异常：%+v err=%v", sf115, err)
	}
	if err := conn.First(&sfBD, 2).Error; err != nil ||
		sfBD.FileId != "/tv/bd.mkv" || sfBD.RemoteObjectId != "99887766" || sfBD.V115PickCode != "" ||
		sfBD.ContentSHA1 != "" || sfBD.ContentMD5 != "bd-md5-hash" || sfBD.ModifiedAt != 1700000002 || sfBD.RemoteDirPath != "/tv" {
		t.Fatalf("baidupan sync_files 迁移异常：%+v err=%v", sfBD, err)
	}
	if err := conn.First(&sfOL, 3).Error; err != nil ||
		sfOL.FileId != "/ol/movie.mkv" || sfOL.RemoteObjectId != "ol-obj-1" || sfOL.V115PickCode != "" ||
		sfOL.ContentSHA1 != "ol-sha1-1" || sfOL.ContentMD5 != "ol-md5-1" || sfOL.ModifiedAt != 1700000003 || sfOL.RemoteDirPath != "/ol" {
		t.Fatalf("openlist sync_files 迁移异常：%+v err=%v", sfOL, err)
	}
	if err := conn.First(&sfLocal, 4).Error; err != nil ||
		sfLocal.FileId != "/local/vid.mkv" || sfLocal.RemoteObjectId != "" || sfLocal.V115PickCode != "" ||
		sfLocal.ContentSHA1 != "" || sfLocal.ContentMD5 != "" || sfLocal.ModifiedAt != 1700000004 || sfLocal.RemoteDirPath != "/local" {
		t.Fatalf("local sync_files 迁移异常：%+v err=%v", sfLocal, err)
	}

	// 8. directory_upload_rules 解耦与 upload_tasks / strm_generation_tasks 回填
	var r1, r2, r3 models.DirectoryUploadRule
	if err := conn.First(&r1, 1).Error; err != nil || !r1.Enabled || r1.SyncPathIDValue() != 1 || r1.SourceType != models.SourceType115 || !r1.StrmEnabled || !r1.RefreshMediaServers || r1.Name == "" {
		t.Fatalf("rule 1 解耦异常：%+v err=%v", r1, err)
	}
	if err := conn.First(&r2, 2).Error; err != nil || r2.Enabled || r2.SyncPathIDValue() != 2 || r2.SourceType != models.SourceTypeBaiduPan {
		t.Fatalf("rule 2（父 sync_path directory_upload_enabled=false）应被置为 enabled=false：%+v err=%v", r2, err)
	}
	if err := conn.First(&r3, 3).Error; err != nil || r3.SyncPathId != nil || r3.SourceType != models.SourceType115 || !r3.Enabled || r3.Name != "standalone" {
		t.Fatalf("rule 3（sync_path_id=0）应归一化为 NULL：%+v err=%v", r3, err)
	}
	var ut1, ut2 models.DbUploadTask
	if err := conn.First(&ut1, 1).Error; err != nil || ut1.DirectoryUploadRuleId == nil || *ut1.DirectoryUploadRuleId != 1 || ut1.RemotePathId != "up-1" || ut1.Error != "err-u1" {
		t.Fatalf("upload_tasks 1 回填异常：%+v err=%v", ut1, err)
	}
	if err := conn.First(&ut2, 2).Error; err != nil || ut2.DirectoryUploadRuleId == nil || *ut2.DirectoryUploadRuleId != 1 {
		t.Fatalf("upload_tasks 2 按单规则回填异常：%+v err=%v", ut2, err)
	}
	var dt1 models.DbDownloadTask
	if err := conn.First(&dt1, 1).Error; err != nil || dt1.MediaServerItemId != "item-101" || dt1.Size != 512 || dt1.Error != "dl-err" || dt1.LastRetryTime != 105 {
		t.Fatalf("download_tasks 迁移异常：%+v err=%v", dt1, err)
	}
	var sgt models.StrmGenerationTask
	if err := conn.First(&sgt, 1).Error; err != nil || !sgt.RefreshEmby || sgt.LastRetryTime != 222 || sgt.DirectoryUploadRuleId == nil || *sgt.DirectoryUploadRuleId != 1 {
		t.Fatalf("strm_generation_tasks 迁移异常：%+v err=%v", sgt, err)
	}
	if !conn.Migrator().HasColumn(&models.StrmGenerationTask{}, "local_target_dir") || sgt.LocalTargetDir != "" {
		t.Fatalf("strm_generation_tasks.local_target_dir 迁移异常：hasColumn=%v value=%q", conn.Migrator().HasColumn(&models.StrmGenerationTask{}, "local_target_dir"), sgt.LocalTargetDir)
	}

	// 9. scrape_settings / scrape_paths / orphans 清理
	var scSettings models.ScrapeSettings
	if err := conn.First(&scSettings, 1).Error; err != nil || scSettings.AIProtocol != "openai_chat" || scSettings.AIEnableProxy || scSettings.AiTimeout != 45 || scSettings.TmdbAccessToken != "tmdb-tok" || scSettings.FanartApiKey != "fanart-key" {
		t.Fatalf("scrape_settings 迁移异常：%+v err=%v", scSettings, err)
	}
	var scp1, scp2, scp3 models.ScrapePath
	if err := conn.First(&scp1, 1).Error; err != nil || !scp1.EnableCron || scp1.MinVideoFileSize != 1024 || scp1.LastCronRunAt != expected.scrapeLastUnix || scp1.NextCronRunAt != expected.scrapeNextUnix || scp1.DeletedKeyword != `["ads"]` || scp1.VideoExt != `[".mkv"]` {
		t.Fatalf("scrape_paths 1 迁移异常：enableCron=%v minMB=%d last=%d next=%d del=%q ext=%q err=%v", scp1.EnableCron, scp1.MinVideoFileSize, scp1.LastCronRunAt, scp1.NextCronRunAt, scp1.DeletedKeyword, scp1.VideoExt, err)
	}
	if err := conn.First(&scp2, 2).Error; err != nil || scp2.EnableCron || scp2.LastCronRunAt != 0 || scp2.NextCronRunAt != 0 {
		t.Fatalf("scrape_paths 2（enable_cron=0, cron_enabled=1）应保留关闭状态：enableCron=%v last=%d next=%d err=%v", scp2.EnableCron, scp2.LastCronRunAt, scp2.NextCronRunAt, err)
	}
	if err := conn.First(&scp3, 3).Error; err != nil || !scp3.EnableCron || scp3.LastCronRunAt != 0 || scp3.NextCronRunAt != 0 {
		t.Fatalf("scrape_paths 3（enable_cron=NULL, cron_enabled=1）应回退开启：enableCron=%v last=%d next=%d err=%v", scp3.EnableCron, scp3.LastCronRunAt, scp3.NextCronRunAt, err)
	}
	for _, check := range []struct {
		name  string
		model any
		want  int64
	}{
		{"upload_sessions", &models.UploadSession{}, 1},
		{"scrape_media_files", &models.ScrapeMediaFile{}, 1},
		{"media", &models.Media{}, 1},
		{"media_seasons", &models.MediaSeason{}, 1},
		{"media_episodes", &models.MediaEpisode{}, 1},
		{"sync_root_evidences", &models.SyncRootEvidence{}, 1},
		{"sync_path_scrape_paths", &models.SyncPathScrapePath{}, 1},
		{"scrape_strm_paths", &models.ScrapeStrmPath{}, 1},
	} {
		var count int64
		if err := conn.Model(check.model).Count(&count).Error; err != nil || count != check.want {
			t.Fatalf("孤儿清理后 %s 行数 = %d (err=%v)，期望 %d", check.name, count, err, check.want)
		}
	}

	// 10. media_server_configs 合并 + Emby 302 选项/自定义资产 + Gate A Lock B2 6 表键重写
	var embyCfg, jfCfg models.MediaServerConfig
	if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; err != nil {
		t.Fatalf("读取合并后的 Emby 配置失败：%v", err)
	}
	if err := conn.Where("media_server_type = ?", models.MediaServerJellyfin).First(&jfCfg).Error; err != nil {
		t.Fatalf("读取合并后的 Jellyfin 配置失败：%v", err)
	}
	if embyCfg.ID != 1 || jfCfg.ID != 2 || !embyCfg.Enabled || !embyCfg.SyncEnabled || !embyCfg.DeleteNetdiskEnabled || !embyCfg.WebhookAuthEnabled || embyCfg.LastSyncedAt != 1700001000 {
		t.Fatalf("Emby MediaServerConfig 字段异常：%+v", embyCfg)
	}
	if !jfCfg.Enabled || !jfCfg.SyncEnabled || jfCfg.SyncAllLibraries || !jfCfg.DeleteNetdiskEnabled || jfCfg.LastSyncedAt != 1700002000 {
		t.Fatalf("Jellyfin MediaServerConfig 字段异常：%+v", jfCfg)
	}
	if models.EmbyServerConfigIdentity(&jfCfg) != expected.jellyfinNewServerKey || models.EmbyConfigIdentity(&jfCfg) != expected.jellyfinNewConfigKey {
		t.Fatalf("Jellyfin 新身份键不匹配：server=%s config=%s", models.EmbyServerConfigIdentity(&jfCfg), models.EmbyConfigIdentity(&jfCfg))
	}
	proxyOpts, err := embyCfg.GetProxyOptions()
	if err != nil || !proxyOpts.ImagesOriginal || !proxyOpts.InsecureSkipVerify {
		t.Fatalf("Emby proxy_options_json 导入异常：%+v err=%v", proxyOpts, err)
	}
	customAssets, err := embyCfg.GetCustomAssets()
	if err != nil || len(customAssets) != 4 {
		t.Fatalf("Emby custom_assets_json 导入异常：%+v err=%v", customAssets, err)
	}
	assetKinds := map[string]string{}
	for _, item := range customAssets {
		assetKinds[item.Name] = item.Kind + ":" + item.AssetType
	}
	if assetKinds["01-cdn.js"] != "url:js" || assetKinds["02-inline.js"] != "inline:js" || assetKinds["01-theme.css"] != "inline:css" || assetKinds["02-remote.css"] != "url:css" {
		t.Fatalf("自定义资产 URL/inline 分类异常：%v", assetKinds)
	}

	// media_server_libraries.locations_json == '[]'
	var lib models.EmbyLibrary
	if err := conn.First(&lib, 1).Error; err != nil || lib.LocationsJSON != "[]" {
		t.Fatalf("media_server_libraries.locations_json 异常：%+v err=%v", lib, err)
	}

	// Gate A Lock B2：验证全部 6 张表的 Jellyfin 键已完全重写，且 Emby 键完好无损
	var idxEmby, idxJF models.EmbyIndexState
	if err := conn.First(&idxEmby, 1).Error; err != nil || idxEmby.ServerConfigKey != expected.embyNewServerKey || idxEmby.ConfigKey != expected.embyNewConfigKey {
		t.Fatalf("media_server_index_states Emby 异常：%+v err=%v", idxEmby, err)
	}
	if err := conn.First(&idxJF, 2).Error; err != nil || idxJF.ServerConfigKey != expected.jellyfinNewServerKey || idxJF.ConfigKey != expected.jellyfinNewConfigKey {
		t.Fatalf("media_server_index_states Jellyfin 键未重写：%+v err=%v", idxJF, err)
	}
	var evEmby, evJF models.EmbyItemEvidence
	if err := conn.First(&evEmby, 1).Error; err != nil || evEmby.ServerConfigKey != expected.embyNewServerKey || evEmby.ConfigKey != expected.embyNewConfigKey {
		t.Fatalf("media_server_item_evidences Emby 异常：%+v err=%v", evEmby, err)
	}
	if err := conn.First(&evJF, 2).Error; err != nil || evJF.ServerConfigKey != expected.jellyfinNewServerKey || evJF.ConfigKey != expected.jellyfinNewConfigKey {
		t.Fatalf("media_server_item_evidences Jellyfin 键未重写：%+v err=%v", evJF, err)
	}
	var recEmby, recJF models.EmbyWebhookRecord
	if err := conn.First(&recEmby, 1).Error; err != nil || recEmby.ServerConfigKey != expected.embyNewServerKey {
		t.Fatalf("media_server_webhook_records Emby 异常：%+v err=%v", recEmby, err)
	}
	if err := conn.First(&recJF, 2).Error; err != nil || recJF.ServerConfigKey != expected.jellyfinNewServerKey {
		t.Fatalf("media_server_webhook_records Jellyfin 列未重写：%+v err=%v", recJF, err)
	}
	if strings.Contains(recJF.InputJSON, expected.jellyfinOldServerKey) || strings.Contains(recJF.InputJSON, expected.jellyfinOldConfigKey) {
		t.Fatalf("media_server_webhook_records.input_json 仍残留旧键：%s", recJF.InputJSON)
	}
	if !strings.Contains(recJF.InputJSON, expected.jellyfinNewServerKey) || !strings.Contains(recJF.InputJSON, expected.jellyfinNewConfigKey) {
		t.Fatalf("media_server_webhook_records.input_json 缺少新键：%s", recJF.InputJSON)
	}
	if !strings.Contains(recJF.InputJSON, "9007199254740993") {
		t.Fatalf("media_server_webhook_records.input_json 64 位整数精度丢失：%s", recJF.InputJSON)
	}
	if strings.Contains(recJF.PlanJSON, expected.jellyfinOldServerKey) || strings.Contains(recJF.PlanJSON, expected.jellyfinOldConfigKey) {
		t.Fatalf("media_server_webhook_records.plan_json 仍残留旧键：%s", recJF.PlanJSON)
	}
	// 校验冻结证据与表内证据结构体一致（sameEmbyFrozenEvidence 等价性）
	var parsedInput struct {
		Owners []struct {
			Evidence models.EmbyItemEvidence `json:"evidence"`
		} `json:"owners"`
	}
	if err := json.Unmarshal([]byte(recJF.InputJSON), &parsedInput); err != nil || len(parsedInput.Owners) != 1 {
		t.Fatalf("解析重写后的 input_json 失败：%v raw=%s", err, recJF.InputJSON)
	}
	frozenEv := parsedInput.Owners[0].Evidence
	if frozenEv.ServerConfigKey != evJF.ServerConfigKey || frozenEv.ConfigKey != evJF.ConfigKey || frozenEv.EvidenceKey != evJF.EvidenceKey {
		t.Fatalf("重写后 webhook input_json 冻结证据与表记录不一致：frozen=%+v db=%+v", frozenEv, evJF)
	}

	var tgtEmby, tgtJF models.EmbyWebhookTarget
	if err := conn.First(&tgtEmby, 1).Error; err != nil || tgtEmby.ServerConfigKey != expected.embyNewServerKey || tgtEmby.RecordID != 1 {
		t.Fatalf("media_server_webhook_targets Emby 异常：%+v err=%v", tgtEmby, err)
	}
	if err := conn.First(&tgtJF, 2).Error; err != nil || tgtJF.ServerConfigKey != expected.jellyfinNewServerKey || tgtJF.RecordID != 2 {
		t.Fatalf("media_server_webhook_targets Jellyfin 键未重写：%+v err=%v", tgtJF, err)
	}
	var obsEmby, obsJF models.EmbyObservedEvidenceIndex
	if err := conn.First(&obsEmby, 1).Error; err != nil || obsEmby.ServerConfigKey != expected.embyNewServerKey {
		t.Fatalf("media_server_observed_evidence_indices Emby 异常：%+v err=%v", obsEmby, err)
	}
	if err := conn.First(&obsJF, 2).Error; err != nil || obsJF.ServerConfigKey != expected.jellyfinNewServerKey {
		t.Fatalf("media_server_observed_evidence_indices Jellyfin 键未重写：%+v err=%v", obsJF, err)
	}
	var memEmby, memJF models.EmbyItemMembership
	if err := conn.First(&memEmby, 1).Error; err != nil || memEmby.ServerConfigKey != expected.embyNewServerKey || memEmby.SnapshotID != 1 {
		t.Fatalf("media_server_item_memberships Emby 异常：%+v err=%v", memEmby, err)
	}
	if err := conn.First(&memJF, 2).Error; err != nil || memJF.ServerConfigKey != expected.jellyfinNewServerKey || memJF.SnapshotID != 2 {
		t.Fatalf("media_server_item_memberships Jellyfin 键未重写：%+v err=%v", memJF, err)
	}

	// 11. 全部 7 张 notification_* 表（int64 Unix 秒、零值/NULL 归零、sckey -> sc_key、重复规则去重）
	var ch1, ch2, ch3 models.NotificationChannel
	if err := conn.First(&ch1, 1).Error; err != nil || ch1.CreatedAt != expected.notifUnixTime || ch1.UpdatedAt != expected.notifUnixTime+7200 {
		t.Fatalf("notification_channels 1 时间转换异常：%+v err=%v", ch1, err)
	}
	if err := conn.First(&ch2, 2).Error; err != nil || ch2.CreatedAt != expected.notifUnixTime || ch2.UpdatedAt != 0 {
		t.Fatalf("notification_channels 2 零值时间未归一化为 0：%+v err=%v", ch2, err)
	}
	if err := conn.First(&ch3, 3).Error; err != nil || ch3.CreatedAt != expected.notifUnixTime || ch3.UpdatedAt != 0 {
		t.Fatalf("notification_channels 3 NULL 时间未归一化为 0：%+v err=%v", ch3, err)
	}
	var scCfg models.ServerChanChannelConfig
	if err := conn.First(&scCfg, 1).Error; err != nil || scCfg.SCKEY != "SCT-SECRET-KEY" || scCfg.CreatedAt != expected.notifUnixTime {
		t.Fatalf("server_chan_channel_configs 迁移异常：%+v err=%v", scCfg, err)
	}
	var rules []models.NotificationRule
	if err := conn.Order("id ASC").Find(&rules).Error; err != nil || len(rules) != 2 {
		t.Fatalf("notification_rules 去重后应保留 2 条，实际 %d (err=%v): %+v", len(rules), err, rules)
	}
	if rules[0].ID != 2 || !rules[0].IsEnabled || rules[1].ID != 4 || !rules[1].IsEnabled {
		t.Fatalf("notification_rules 去重保留策略不符（最新 updated_at，同时间取最大 id）：%+v", rules)
	}
}

func TestMigratorV74ToV75FullLosslessSQLite(t *testing.T) {
	_, configDir := setupIsolatedUpgradeEnv(t)

	// 写入包含旧 Class A 字段的 config.yaml（测试迁移读取 + 提交后收敛为极简引导配置）
	legacyYAML := `httpHost: ":12333"
db:
  engine: sqlite
  sqliteFile: "data.db"
jwtSecret: "test-jwt-secret"
log:
  level: debug
  maxSizeMB: 25
  maxBackups: 9
  maxAgeDays: 14
  app: app.log
cacheSize: 67108864
trustedOrigins:
  - "https://ui.example"
authServer: "https://auth.custom"
newAuthServer: "https://newauth.custom"
baiDuPanAppId: "custom-bd-app"
emby302:
  images_original: true
  insecure_skip_verify: true
`
	cfgPath := filepath.Join(configDir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(legacyYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	// 写入 custom-js / custom-css 磁盘文件（URL + inline），并验证升级后磁盘文件不被删除
	jsDir := filepath.Join(configDir, "custom-js")
	cssDir := filepath.Join(configDir, "custom-css")
	if err := os.MkdirAll(jsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cssDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jsURLFile := filepath.Join(jsDir, "01-cdn.js")
	jsInlineFile := filepath.Join(jsDir, "02-inline.js")
	cssInlineFile := filepath.Join(cssDir, "01-theme.css")
	cssURLFile := filepath.Join(cssDir, "02-remote.css")
	for filePath, body := range map[string]string{
		jsURLFile:     "  https://cdn.example/plugin.js  \n",
		jsInlineFile:  "console.log('hello');\n",
		cssInlineFile: "body { background: #111; }\n",
		cssURLFile:    "http://cdn.example/theme.css",
	} {
		if err := os.WriteFile(filePath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "v74_full.db"))
	db.Db = conn
	expected := seedFullV74UpgradeFixture(t, conn)

	if err := Migrate(); err != nil {
		t.Fatalf("v74 -> v75 SQLite 升级失败：%v", err)
	}

	assertV74ToV75FullLossless(t, conn, expected)

	// 验证磁盘 custom-js / custom-css 文件未被删除
	for _, filePath := range []string{jsURLFile, jsInlineFile, cssInlineFile, cssURLFile} {
		if !helpers.PathExists(filePath) {
			t.Fatalf("迁移不应删除原磁盘自定义资源文件：%s", filePath)
		}
	}

	// 验证提交后 config.yaml 已收敛为极简引导配置（不再包含 Class A 字段）
	rewritten, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("读取收敛后 config.yaml 失败：%v", err)
	}
	rewrittenText := string(rewritten)
	for _, strippedKey := range []string{"cacheSize", "trustedOrigins", "emby302", "authServer", "newAuthServer", "baiDuPanAppId", "maxSizeMB", "maxBackups", "maxAgeDays"} {
		if strings.Contains(rewrittenText, strippedKey) {
			t.Fatalf("收敛后 config.yaml 不应再保留 A 类字段 %s：\n%s", strippedKey, rewrittenText)
		}
	}
	if !strings.Contains(rewrittenText, "sqliteFile") || !strings.Contains(rewrittenText, "test-jwt-secret") {
		t.Fatalf("收敛后 config.yaml 丢失核心引导配置：\n%s", rewrittenText)
	}

	// 再次执行 Migrate()（v75 幂等检查）必须直接成功
	if err := Migrate(); err != nil {
		t.Fatalf("升级后重复调用 Migrate() 失败：%v", err)
	}

	// 验证序列水位正常：新插入记录不会发生主键冲突
	newAcc := models.Account{Name: "post-upgrade-acc", SourceType: models.SourceType115, UserId: "post-uid-115"}
	if err := conn.Create(&newAcc).Error; err != nil || newAcc.ID <= 3 {
		t.Fatalf("升级后插入新账号失败或主键序列未同步：acc=%+v err=%v", newAcc, err)
	}
	newCh := models.NotificationChannel{ChannelType: "bark", ChannelName: "post-bark", IsEnabled: true}
	if err := conn.Create(&newCh).Error; err != nil || newCh.ID <= 5 {
		t.Fatalf("升级后插入新通知渠道失败或主键序列未同步：ch=%+v err=%v", newCh, err)
	}
}

func collectSQLiteSchemaSnapshot(t *testing.T, conn *gorm.DB) (tables []string, colsByTable map[string][]string) {
	t.Helper()
	if err := conn.Raw(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name ASC`).Scan(&tables).Error; err != nil {
		t.Fatalf("读取 SQLite 表清单失败：%v", err)
	}
	colsByTable = make(map[string][]string, len(tables))
	for _, tbl := range tables {
		var rows []struct {
			Name string `gorm:"column:name"`
		}
		if err := conn.Raw("PRAGMA table_info(" + tbl + ")").Scan(&rows).Error; err != nil {
			t.Fatalf("读取 SQLite 表 %s 列信息失败：%v", tbl, err)
		}
		cols := make([]string, 0, len(rows))
		for _, r := range rows {
			cols = append(cols, r.Name)
		}
		slices.Sort(cols)
		colsByTable[tbl] = cols
	}
	return tables, colsByTable
}

func assertV75KeyIndexesSQLite(t *testing.T, conn *gorm.DB) {
	t.Helper()
	requiredIndexes := []string{models.AccountNameUniqueIndexName, models.AccountUserIDUniqueIndexName, models.ActiveDownloadTaskUniqueIndexName, models.ActiveUploadTaskUniqueIndexName, syncFileSiblingPathIndexName,
		syncFileDirectoryNameIndexName,
		syncFileDirectoryPickCodeIndexName,
		syncFileDirectoryRemoteObjectIndexName,
		"idx_notification_rules_channel_event",
		"idx_media_server_configs_type",
	}
	var existing []string
	if err := conn.Raw(`SELECT name FROM sqlite_master WHERE type = 'index' AND name NOT LIKE 'sqlite_%'`).Scan(&existing).Error; err != nil {
		t.Fatalf("读取 SQLite 索引失败：%v", err)
	}
	for _, want := range requiredIndexes {
		if !slices.Contains(existing, want) {
			t.Fatalf("缺少必需的 v75 索引 %s，当前索引：%v", want, existing)
		}
	}
	for _, idxName := range existing {
		if strings.Contains(idxName, "__v75") {
			t.Fatalf("升级后不应残留临时索引 %s", idxName)
		}
	}
	for _, legacyIdx := range []string{
		"idx_account_name",
		"idx_account_user_id",
		"idx_db_download_tasks_active_target",
		"idx_db_upload_tasks_active_target",
		"idx_strm_generation_request_hash",
	} {
		if slices.Contains(existing, legacyIdx) {
			t.Fatalf("升级后不应残留旧版索引 %s", legacyIdx)
		}
	}
	// 验证 idx_sync_files_directory_name 为 2 列 (sync_path_id, file_name)
	var dirNameCols []string
	if err := conn.Raw(`SELECT name FROM pragma_index_info(?) ORDER BY seqno`, syncFileDirectoryNameIndexName).Scan(&dirNameCols).Error; err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(dirNameCols, []string{"sync_path_id", "file_name"}) {
		t.Fatalf("%s 列 = %v，期望 [sync_path_id file_name]", syncFileDirectoryNameIndexName, dirNameCols)
	}
}

func TestMigratorV74ToV75SchemaAndDefaultEquivalenceSQLite(t *testing.T) {
	setupIsolatedUpgradeEnv(t)

	// 1. 全新 InitDB() 库
	freshConn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "fresh.db"))
	db.Db = freshConn
	if err := Migrate(); err != nil {
		t.Fatalf("全新 v75 InitDB 失败：%v", err)
	}
	freshTables, freshCols := collectSQLiteSchemaSnapshot(t, freshConn)
	if len(freshTables) != 53 {
		t.Fatalf("全新 v75 表数量 = %d，期望 53；表列表：%v", len(freshTables), freshTables)
	}
	assertV75KeyIndexesSQLite(t, freshConn)

	// 2. 完整 54 表 v74 库升级到 v75
	upgradedConn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "upgraded.db"))
	db.Db = upgradedConn
	createCompleteV74Schema(t, upgradedConn)
	if err := upgradedConn.Create(&v74Settings{BaseModel: models.BaseModel{ID: 1}}).Error; err != nil {
		t.Fatal(err)
	}
	if err := upgradedConn.Create(&v74ScrapeSettings{BaseModel: models.BaseModel{ID: 1}}).Error; err != nil {
		t.Fatal(err)
	}
	if err := Migrate(); err != nil {
		t.Fatalf("v74 -> v75 升级失败：%v", err)
	}
	upgradedTables, upgradedCols := collectSQLiteSchemaSnapshot(t, upgradedConn)
	assertV75KeyIndexesSQLite(t, upgradedConn)

	// 3. 逐表逐列对比
	if !slices.Equal(freshTables, upgradedTables) {
		t.Fatalf("表集合不等价：\nInitDB (%d): %v\nv74->v75 (%d): %v", len(freshTables), freshTables, len(upgradedTables), upgradedTables)
	}
	for _, tbl := range freshTables {
		if !slices.Equal(freshCols[tbl], upgradedCols[tbl]) {
			t.Fatalf("表 %s 列集合不等价：\nInitDB:   %v\nv74->v75: %v", tbl, freshCols[tbl], upgradedCols[tbl])
		}
	}

	// 4. 默认 Settings 与 ScrapeSettings 关键新增默认值等价
	var freshSettings, upgradedSettings models.Settings
	if err := freshConn.First(&freshSettings).Error; err != nil {
		t.Fatal(err)
	}
	if err := upgradedConn.First(&upgradedSettings).Error; err != nil {
		t.Fatal(err)
	}
	if freshSettings.LogLevel != upgradedSettings.LogLevel ||
		freshSettings.LogMaxSizeMB != upgradedSettings.LogMaxSizeMB ||
		freshSettings.LogMaxBackups != upgradedSettings.LogMaxBackups ||
		freshSettings.LogMaxAgeDays != upgradedSettings.LogMaxAgeDays ||
		freshSettings.BaiduPanApiQPS != upgradedSettings.BaiduPanApiQPS ||
		freshSettings.TrustedProxiesJSON != upgradedSettings.TrustedProxiesJSON {
		t.Fatalf("Settings 新增默认值不等价：\nfresh:    %+v\nupgraded: %+v", freshSettings, upgradedSettings)
	}

	var freshScrape, upgradedScrape models.ScrapeSettings
	if err := freshConn.First(&freshScrape).Error; err != nil {
		t.Fatal(err)
	}
	if err := upgradedConn.First(&upgradedScrape).Error; err != nil {
		t.Fatal(err)
	}
	if freshScrape.AIProtocol != "openai_chat" || upgradedScrape.AIProtocol != "openai_chat" || freshScrape.AIEnableProxy || upgradedScrape.AIEnableProxy {
		t.Fatalf("ScrapeSettings 默认值不等价：fresh=%+v upgraded=%+v", freshScrape, upgradedScrape)
	}
}

func TestMigratorV74ToV75DeprecatedSettingsRescueSQLite(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "rescue.db"))
	db.Db = conn
	createCompleteV74Schema(t, conn)

	// notification_channels 与 emby_config 均为空，settings 中存在废弃配置
	if err := conn.Create(&v74Settings{
		BaseModel:        models.BaseModel{ID: 1},
		UseTelegram:      1,
		TelegramBotToken: "rescued-tg-token",
		TelegramChatId:   "998877",
		HttpProxy:        "http://proxy.local:8080",
		MeoWName:         "rescued-meow",
		EmbyUrl:          "http://rescued-emby.local:8096",
		EmbyApiKey:       "rescued-emby-key",
		Cron:             "0 5 * * *",
	}).Error; err != nil {
		t.Fatal(err)
	}

	if err := Migrate(); err != nil {
		t.Fatalf("废弃设置兜底迁移失败：%v", err)
	}

	var channels []models.NotificationChannel
	if err := conn.Order("id ASC").Find(&channels).Error; err != nil || len(channels) != 2 {
		t.Fatalf("兜底迁移通知渠道数量 = %d (err=%v)，期望 2（Telegram + MeoW）", len(channels), err)
	}
	var tg models.TelegramChannelConfig
	if err := conn.First(&tg).Error; err != nil || tg.BotToken != "rescued-tg-token" || tg.ChatID != "998877" || tg.ProxyURL != "http://proxy.local:8080" {
		t.Fatalf("兜底 Telegram 配置异常：%+v err=%v", tg, err)
	}
	var meow models.MeoWChannelConfig
	if err := conn.First(&meow).Error; err != nil || meow.Nickname != "rescued-meow" {
		t.Fatalf("兜底 MeoW 配置异常：%+v err=%v", meow, err)
	}
	var embyCfg models.MediaServerConfig
	if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; err != nil {
		t.Fatalf("兜底 Emby 配置缺失：%v", err)
	}
	if embyCfg.ServerURL != "http://rescued-emby.local:8096" || embyCfg.APIKey != "rescued-emby-key" || embyCfg.Enabled {
		t.Fatalf("兜底 Emby 配置异常：%+v", embyCfg)
	}
	for _, col := range []string{"use_telegram", "telegram_bot_token", "telegram_chat_id", "meo_w_name", "emby_url", "emby_api_key"} {
		if conn.Migrator().HasColumn("settings", col) {
			t.Fatalf("废弃列 %s 应在兜底迁移后物理移除", col)
		}
	}
}

func TestMigratorV74ToV75EmptyEmbyConfigAndCacheClampingSQLite(t *testing.T) {
	t.Run("empty_emby_without_custom_assets_inserts_zero_rows", func(t *testing.T) {
		setupIsolatedUpgradeEnv(t)
		conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "empty_no_custom.db"))
		db.Db = conn
		createCompleteV74Schema(t, conn)
		if err := conn.Create(&v74Settings{BaseModel: models.BaseModel{ID: 1}}).Error; err != nil {
			t.Fatal(err)
		}
		if err := Migrate(); err != nil {
			t.Fatalf("升级失败：%v", err)
		}
		var count int64
		if err := conn.Model(&models.MediaServerConfig{}).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("空 emby_config 且无自定义资产/选项时不应插入空行：count=%d err=%v", count, err)
		}
	})

	t.Run("empty_emby_with_fallback_root_config_assets_inserts_disabled_row", func(t *testing.T) {
		rootDir, _ := setupIsolatedUpgradeEnv(t)
		// 将 ConfigDir 指向非 RootDir/config 目录，测试 RootDir/config/custom-js 回退
		customConfigDir := filepath.Join(rootDir, "alt-config")
		if err := os.MkdirAll(customConfigDir, 0o755); err != nil {
			t.Fatal(err)
		}
		helpers.ConfigDir = customConfigDir

		fallbackJSDir := filepath.Join(rootDir, "config", "custom-js")
		if err := os.MkdirAll(fallbackJSDir, 0o755); err != nil {
			t.Fatal(err)
		}
		fallbackJSFile := filepath.Join(fallbackJSDir, "fallback.js")
		if err := os.WriteFile(fallbackJSFile, []byte("https://example.com/fallback.js"), 0o600); err != nil {
			t.Fatal(err)
		}

		conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "empty_with_fallback.db"))
		db.Db = conn
		createCompleteV74Schema(t, conn)
		if err := conn.Create(&v74Settings{BaseModel: models.BaseModel{ID: 1}}).Error; err != nil {
			t.Fatal(err)
		}
		if err := Migrate(); err != nil {
			t.Fatalf("升级失败：%v", err)
		}
		var embyCfg models.MediaServerConfig
		if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; err != nil {
			t.Fatalf("期望插入携带自定义资产的禁用 emby 行：%v", err)
		}
		if embyCfg.Enabled {
			t.Fatal("回退新建的 emby 行必须保持 enabled=false")
		}
		assets, err := embyCfg.GetCustomAssets()
		if err != nil || len(assets) != 1 || assets[0].Kind != models.CustomAssetKindURL || assets[0].Name != "fallback.js" {
			t.Fatalf("回退资产解析异常：%+v err=%v", assets, err)
		}
		if !helpers.PathExists(fallbackJSFile) {
			t.Fatal("回退磁盘文件不得被删除")
		}
	})

	t.Run("legacy_cache_size_stripped_without_db_column", func(t *testing.T) {
		_, configDir := setupIsolatedUpgradeEnv(t)
		cfgPath := filepath.Join(configDir, "config.yaml")
		cfgYAML := "db:\n  engine: sqlite\n  sqliteFile: data.db\ncacheSize: 67108864\n"
		if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := helpers.LoadExistingConfig(); err != nil {
			t.Fatal(err)
		}
		conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "legacy-cache.db"))
		db.Db = conn
		createCompleteV74Schema(t, conn)
		if err := conn.Create(&v74Settings{BaseModel: models.BaseModel{ID: 1}}).Error; err != nil {
			t.Fatal(err)
		}
		if err := Migrate(); err != nil {
			t.Fatalf("升级失败：%v", err)
		}
		if conn.Migrator().HasColumn("settings", "cache_size_bytes") {
			t.Fatal("settings 表不应存在已移除的 cache_size_bytes 列")
		}
		convergedBytes, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(convergedBytes), "cacheSize:") {
			t.Fatalf("升级后 config.yaml 应剥离旧 cacheSize 字段：\n%s", string(convergedBytes))
		}
	})
}

func testV74ToV75RollbackAtomicity(t *testing.T, conn *gorm.DB) {
	t.Helper()
	db.Db = conn
	createCompleteV74Schema(t, conn)
	if err := conn.Create(&v74Account{BaseModel: models.BaseModel{ID: 1}, Name: "keep-me", SourceType: models.SourceType115, UserId: "u-keep", Token: "t-keep"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74Settings{BaseModel: models.BaseModel{ID: 1}, MinVideoSize: 104857600}).Error; err != nil {
		t.Fatal(err)
	}

	injectedErr := errors.New("injected mid-tx v75 migration failure")
	const cbName = "test:fail_v75_mid_tx"
	if err := conn.Callback().Raw().Before("gorm:raw").Register(cbName, func(tx *gorm.DB) {
		sqlText := tx.Statement.SQL.String()
		if strings.Contains(sqlText, "migrator__v75") || strings.Contains(sqlText, "SET schema_version =") {
			_ = tx.AddError(injectedErr)
		}
	}); err != nil {
		t.Fatal(err)
	}
	// SQLite/PG 均在更新 migrator 时拦截（兼容 Exec 路径）
	if err := conn.Callback().Update().Before("gorm:update").Register(cbName+"_upd", func(tx *gorm.DB) {
		if tx.Statement.Table == "migrator" {
			_ = tx.AddError(injectedErr)
		}
	}); err != nil {
		t.Fatal(err)
	}
	removeCallbacks := func() {
		_ = conn.Callback().Raw().Remove(cbName)
		_ = conn.Callback().Update().Remove(cbName + "_upd")
	}
	t.Cleanup(removeCallbacks)

	err := Migrate()
	if err == nil || !errors.Is(err, injectedErr) {
		t.Fatalf("预期注入故障导致迁移失败并回滚，实际 err = %v", err)
	}

	// 验证数据库完整停留在 v74（旧表名、version_code=74、旧数据毫发无损，无残留 __v75 表）
	rec, readErr := readMigrationRecord(conn)
	if readErr != nil || rec.SchemaVersion != 74 {
		t.Fatalf("回滚后 migrator 应仍为 v74：%+v err=%v", rec, readErr)
	}
	if !conn.Migrator().HasTable("account") || conn.Migrator().HasTable("accounts") {
		t.Fatalf("回滚后表名状态异常：has(account)=%v has(accounts)=%v", conn.Migrator().HasTable("account"), conn.Migrator().HasTable("accounts"))
	}
	if conn.Migrator().HasTable("migrator__v75") {
		t.Fatal("回滚后不应残留临时表 migrator__v75")
	}
	var oldAccName string
	if err := conn.Raw("SELECT name FROM account WHERE id = 1").Scan(&oldAccName).Error; err != nil || oldAccName != "keep-me" {
		t.Fatalf("回滚后旧数据受损：name=%q err=%v", oldAccName, err)
	}

	// 移除注入故障后重试 Migrate() 必须成功升级到 v75
	removeCallbacks()
	if err := Migrate(); err != nil {
		t.Fatalf("移除故障后重试升级失败：%v", err)
	}
	rec, readErr = readMigrationRecord(conn)
	if readErr != nil || rec.SchemaVersion != models.MaxVersionCode {
		t.Fatalf("重试升级后版本异常：%+v err=%v", rec, readErr)
	}
	var migratedAcc models.Account
	if err := conn.First(&migratedAcc, 1).Error; err != nil || migratedAcc.Name != "keep-me" || migratedAcc.UserId != "u-keep" {
		t.Fatalf("重试升级后账号数据异常：%+v err=%v", migratedAcc, err)
	}
}

func TestMigratorV74ToV75RollbackAtomicitySQLite(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "rollback.db"))
	testV74ToV75RollbackAtomicity(t, conn)
}

func testOnlineUpgradeFloorAndNewerVersion(t *testing.T, newConn func(t *testing.T, suffix string) *gorm.DB) {
	t.Helper()

	for _, oldVersion := range []int{67, 73} {
		t.Run("reject_old_v"+string(rune('0'+oldVersion/10))+string(rune('0'+oldVersion%10)), func(t *testing.T) {
			conn := newConn(t, "old")
			db.Db = conn
			if err := conn.AutoMigrate(&v74Migrator{}, &v74Account{}); err != nil {
				t.Fatal(err)
			}
			if err := conn.Create(&v74Migrator{VersionCode: oldVersion}).Error; err != nil {
				t.Fatal(err)
			}
			err := Migrate()
			if err == nil {
				t.Fatalf("v%d 低于 v74 在线升级下限，必须拒绝升级", oldVersion)
			}
			if !strings.Contains(err.Error(), "过旧，不支持直接在线升级至 v75") || !strings.Contains(err.Error(), "v67–v74") {
				t.Fatalf("错误提示不符合 Gate A Lock B1 要求：%v", err)
			}
			rec, readErr := readMigrationRecord(conn)
			if readErr != nil || rec.SchemaVersion != oldVersion {
				t.Fatalf("拒绝升级后不应修改版本号：%+v err=%v", rec, readErr)
			}
		})
	}

	t.Run("reject_newer_v76", func(t *testing.T) {
		conn := newConn(t, "newer")
		db.Db = conn
		if err := conn.AutoMigrate(&models.Migrator{}); err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&models.Migrator{SchemaVersion: 76}).Error; err != nil {
			t.Fatal(err)
		}
		err := Migrate()
		if err == nil {
			t.Fatal("v76 高于当前程序支持的 v75，必须拒绝启动")
		}
		if !strings.Contains(err.Error(), "76") && !strings.Contains(err.Error(), "不在支持范围") {
			t.Fatalf("高版本错误提示不清晰：%v", err)
		}
	})
}

func TestMigratorOnlineUpgradeFloorAndNewerVersionSQLite(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	testOnlineUpgradeFloorAndNewerVersion(t, func(t *testing.T, suffix string) *gorm.DB {
		return openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "floor_"+suffix+".db"))
	})
}

func TestMigratorRestoreSchemaCreatesAll53TablesAndV75IndexesSQLite(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "restore.db"))
	if err := CreateRestoreSchema(conn, models.AllTables); err != nil {
		t.Fatalf("CreateRestoreSchema 失败：%v", err)
	}
	if err := EnsureRestoreIndexes(conn, models.AllTables); err != nil {
		t.Fatalf("EnsureRestoreIndexes 失败：%v", err)
	}
	tables, _ := collectSQLiteSchemaSnapshot(t, conn)
	if len(tables) != 53 {
		t.Fatalf("CreateRestoreSchema 表数量 = %d，期望 53；表清单：%v", len(tables), tables)
	}
	assertV75KeyIndexesSQLite(t, conn)
}

func TestMigratorV74ToV75FailedMigratePreservesLegacyConfigWithDefaultJWTSecretSQLite(t *testing.T) {
	for _, tc := range []struct {
		name    string
		jwtLine string
	}{
		{name: "empty_jwt_secret", jwtLine: ""},
		{name: "default_jwt_secret", jwtLine: "jwtSecret: \"" + helpers.DefaultJWTSecret + "\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, configDir := setupIsolatedUpgradeEnv(t)

			legacyYAML := "httpHost: \":12333\"\n" +
				"db:\n" +
				"  engine: sqlite\n" +
				"  sqliteFile: \"v74_fail.db\"\n" +
				tc.jwtLine +
				"log:\n" +
				"  level: debug\n" +
				"  maxSizeMB: 30\n" +
				"  maxBackups: 8\n" +
				"  maxAgeDays: 12\n" +
				"  app: logs/app.log\n" +
				"cacheSize: 67108864\n" +
				"trustedOrigins:\n" +
				"  - \"https://retry.example\"\n" +
				"authServer: \"https://auth.retry.example\"\n" +
				"newAuthServer: \"https://newauth.retry.example\"\n" +
				"baiDuPanAppId: \"RetryBDApp\"\n" +
				"emby302:\n" +
				"  images_original: true\n" +
				"  insecure_skip_verify: true\n"

			cfgPath := filepath.Join(configDir, helpers.ConfigFileName)
			if err := os.WriteFile(cfgPath, []byte(legacyYAML), 0o600); err != nil {
				t.Fatal(err)
			}

			// 模拟启动流程第一步：InitConfig() 仅在内存中补齐 JWT 密钥，不得覆盖磁盘旧 config.yaml。
			if err := helpers.InitConfig(); err != nil {
				t.Fatalf("InitConfig() 失败：%v", err)
			}
			hydratedSecret := helpers.GlobalConfig.JwtSecret
			if hydratedSecret == "" || hydratedSecret == helpers.DefaultJWTSecret || len(hydratedSecret) < 43 {
				t.Fatalf("InitConfig() 未在内存中补齐强随机 JWT 密钥：%q", hydratedSecret)
			}
			diskAfterInit, err := os.ReadFile(cfgPath)
			if err != nil || string(diskAfterInit) != legacyYAML {
				t.Fatalf("InitConfig() 在迁移前篡改了磁盘 config.yaml：\n%s", string(diskAfterInit))
			}

			conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "v74_fail.db"))
			db.Db = conn
			createCompleteV74Schema(t, conn)
			if err := conn.Create(&v74Settings{BaseModel: models.BaseModel{ID: 1}}).Error; err != nil {
				t.Fatal(err)
			}

			injectedErr := errors.New("injected v75 failure before commit")
			const cbName = "test:fail_v75_preserve_yaml"
			if err := conn.Callback().Raw().Before("gorm:raw").Register(cbName, func(tx *gorm.DB) {
				if strings.Contains(tx.Statement.SQL.String(), "migrator__v75") {
					_ = tx.AddError(injectedErr)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Callback().Raw().Remove(cbName) })

			if err := Migrate(); err == nil || !errors.Is(err, injectedErr) {
				t.Fatalf("期望 Migrate() 触发注入失败，实际 err=%v", err)
			}
			// 失败后磁盘 config.yaml 必须保持原样，所有 A 类配置字段完整保留供重试。
			diskAfterFail, err := os.ReadFile(cfgPath)
			if err != nil || string(diskAfterFail) != legacyYAML {
				t.Fatalf("失败的 Migrate() 改写了磁盘 config.yaml：\n%s", string(diskAfterFail))
			}

			// 移除故障后重新初始化配置并重试升级（模拟进程重启重试），验证 A 类配置完整入库且最终收敛。
			_ = conn.Callback().Raw().Remove(cbName)
			helpers.GlobalConfig = helpers.Config{}
			helpers.ResetLegacyClassAConfig()
			if err := helpers.InitConfig(); err != nil {
				t.Fatalf("重试启动 InitConfig() 失败：%v", err)
			}
			retrySecret := helpers.GlobalConfig.JwtSecret
			if err := Migrate(); err != nil {
				t.Fatalf("重试 Migrate() 失败：%v", err)
			}
			if err := helpers.EnsureJWTSecret(); err != nil {
				t.Fatalf("EnsureJWTSecret() 失败：%v", err)
			}

			var st models.Settings
			if err := conn.First(&st, 1).Error; err != nil {
				t.Fatal(err)
			}
			if st.LogLevel != "debug" || st.LogMaxSizeMB != 30 || st.LogMaxBackups != 8 || st.LogMaxAgeDays != 12 ||
				!strings.Contains(st.TrustedOriginsJSON, "https://retry.example") {
				t.Fatalf("重试升级后 A 类配置未完整入库：%+v", st)
			}
			var embyCfg models.MediaServerConfig
			if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; err != nil {
				t.Fatalf("重试升级后 Emby 302 代理选项未入库：%v", err)
			}
			proxyOpts, err := embyCfg.GetProxyOptions()
			if err != nil || !proxyOpts.ImagesOriginal || !proxyOpts.InsecureSkipVerify {
				t.Fatalf("重试升级后 Emby 302 选项异常：%+v err=%v", proxyOpts, err)
			}

			convergedBytes, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			convergedText := string(convergedBytes)
			for _, stripped := range []string{"cacheSize:", "trustedOrigins:", "emby302:", "authServer:", "newAuthServer:", "baiDuPanAppId:", "maxSizeMB:", "maxBackups:", "maxAgeDays:"} {
				if strings.Contains(convergedText, stripped) {
					t.Fatalf("重试升级成功后 config.yaml 不应保留 A 类字段 %s：\n%s", stripped, convergedText)
				}
			}
			if !strings.Contains(convergedText, "jwtSecret: "+retrySecret) {
				t.Fatalf("重试升级成功后 config.yaml 未持久化自动生成的强随机 jwtSecret：\n%s", convergedText)
			}
		})
	}
}

func TestMigratorV74ToV75LegacyConfigYmlImportAndConvergeSQLite(t *testing.T) {
	_, configDir := setupIsolatedUpgradeEnv(t)

	legacyYML := `httpHost: ":12333"
db:
  engine: sqlite
  sqliteFile: "legacy_yml.db"
log:
  level: warn
  maxSizeMB: 22
  maxBackups: 7
  maxAgeDays: 10
  app: logs/app.log
cacheSize: 33554432
trustedOrigins:
  - "https://yml.example"
authServer: "https://auth.yml.example"
newAuthServer: "https://newauth.yml.example"
baiDuPanAppId: "YmlBDApp"
emby302:
  images_original: true
  insecure_skip_verify: false
`
	ymlPath := filepath.Join(configDir, "config.yml")
	yamlPath := filepath.Join(configDir, helpers.ConfigFileName)
	if err := os.WriteFile(ymlPath, []byte(legacyYML), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := helpers.InitConfig(); err != nil {
		t.Fatalf("加载旧 config.yml 失败：%v", err)
	}
	generatedSecret := helpers.GlobalConfig.JwtSecret
	if generatedSecret == "" || generatedSecret == helpers.DefaultJWTSecret || len(generatedSecret) < 43 {
		t.Fatalf("InitConfig() 未从旧 config.yml 补齐内存 JWT 密钥：%q", generatedSecret)
	}
	if helpers.PathExists(yamlPath) {
		t.Fatal("InitConfig() 不应在数据库升级前创建 config.yaml")
	}

	conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "legacy_yml.db"))
	db.Db = conn
	createCompleteV74Schema(t, conn)
	if err := conn.Create(&v74Settings{BaseModel: models.BaseModel{ID: 1}}).Error; err != nil {
		t.Fatal(err)
	}

	if err := Migrate(); err != nil {
		t.Fatalf("旧 config.yml 场景 v74 -> v75 升级失败：%v", err)
	}
	if err := helpers.EnsureJWTSecret(); err != nil {
		t.Fatalf("EnsureJWTSecret() 失败：%v", err)
	}

	var st models.Settings
	if err := conn.First(&st, 1).Error; err != nil {
		t.Fatal(err)
	}
	if st.LogLevel != "warn" || st.LogMaxSizeMB != 22 || st.LogMaxBackups != 7 || st.LogMaxAgeDays != 10 ||
		!strings.Contains(st.TrustedOriginsJSON, "https://yml.example") {
		t.Fatalf("旧 config.yml 中的 A 类配置未正确导入数据库：%+v", st)
	}
	var embyCfg models.MediaServerConfig
	if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; err != nil {
		t.Fatalf("旧 config.yml 中的 Emby 302 配置未导入数据库：%v", err)
	}
	proxyOpts, err := embyCfg.GetProxyOptions()
	if err != nil || !proxyOpts.ImagesOriginal || proxyOpts.InsecureSkipVerify {
		t.Fatalf("旧 config.yml Emby 302 选项异常：%+v err=%v", proxyOpts, err)
	}

	// 升级提交后应收敛写入规范引导文件 config.yaml，且后续优先命中 config.yaml。
	if !helpers.PathExists(yamlPath) {
		t.Fatal("旧 config.yml 升级提交后未收敛生成 config.yaml")
	}
	if got := helpers.ExistingConfigFilePath(); got != yamlPath {
		t.Fatalf("收敛后 ExistingConfigFilePath() = %q，期望 %q", got, yamlPath)
	}
	converged, err := os.ReadFile(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	convergedText := string(converged)
	for _, stripped := range []string{"cacheSize:", "trustedOrigins:", "emby302:", "authServer:", "newAuthServer:", "baiDuPanAppId:", "maxSizeMB:", "maxBackups:", "maxAgeDays:"} {
		if strings.Contains(convergedText, stripped) {
			t.Fatalf("收敛后的 config.yaml 不应保留 A 类字段 %s：\n%s", stripped, convergedText)
		}
	}
	if !strings.Contains(convergedText, "sqliteFile: legacy_yml.db") || !strings.Contains(convergedText, "jwtSecret: "+generatedSecret) {
		t.Fatalf("收敛后的 config.yaml 缺少引导数据库配置或自动生成的 jwtSecret：\n%s", convergedText)
	}
}

func TestMigratorV74ToV75NotificationRuleDedupSubSecondPrecision(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "notif_dedup_subsec.db"))
	db.Db = conn
	createCompleteV74Schema(t, conn)
	if err := conn.Create(&v74Settings{BaseModel: models.BaseModel{ID: 1}}).Error; err != nil {
		t.Fatal(err)
	}

	baseTime := time.Date(2026, 5, 20, 8, 0, 5, 0, time.UTC)
	if err := conn.Create(&v74NotificationChannel{
		ID:          1,
		ChannelType: "telegram",
		ChannelName: "TG",
		IsEnabled:   true,
		CreatedAt:   baseTime,
		UpdatedAt:   baseTime,
	}).Error; err != nil {
		t.Fatal(err)
	}

	t900 := baseTime.Add(900 * time.Millisecond).Format(time.RFC3339Nano)
	t100 := baseTime.Add(100 * time.Millisecond).Format(time.RFC3339Nano)
	t500 := baseTime.Add(500*time.Millisecond + 123*time.Nanosecond).Format(time.RFC3339Nano)
	createdStr := baseTime.Format(time.RFC3339Nano)

	for _, row := range []struct {
		id        uint
		eventType string
		isEnabled bool
		updatedAt string
	}{
		{id: 1, eventType: "strm_sync_finish", isEnabled: false, updatedAt: t900},
		{id: 2, eventType: "strm_sync_finish", isEnabled: true, updatedAt: t100},
		{id: 3, eventType: "media_scraped", isEnabled: false, updatedAt: t500},
		{id: 4, eventType: "media_scraped", isEnabled: true, updatedAt: t500},
	} {
		if err := conn.Exec(
			"INSERT INTO notification_rules (id, channel_id, event_type, is_enabled, created_at, updated_at) VALUES (?, 1, ?, ?, ?, ?)",
			row.id, row.eventType, row.isEnabled, createdStr, row.updatedAt,
		).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := Migrate(); err != nil {
		t.Fatalf("v74 -> v75 升级失败：%v", err)
	}

	var rules []models.NotificationRule
	if err := conn.Order("id ASC").Find(&rules).Error; err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 {
		t.Fatalf("去重后应保留 2 条规则，实际 %d：%+v", len(rules), rules)
	}
	wantSec := baseTime.Unix()
	if rules[0].ID != 1 || rules[0].EventType != "strm_sync_finish" || rules[0].IsEnabled || rules[0].UpdatedAt != wantSec {
		t.Fatalf("同秒内 .900 应胜过 .100 保留 id=1 并转为 Unix 秒落库，实际：%+v (wantSec=%d)", rules[0], wantSec)
	}
	if rules[1].ID != 4 || rules[1].EventType != "media_scraped" || !rules[1].IsEnabled || rules[1].UpdatedAt != wantSec {
		t.Fatalf("纳秒完全相同时应保留最大 id=4 并转为 Unix 秒落库，实际：%+v (wantSec=%d)", rules[1], wantSec)
	}
}

func TestMigratorV74ToV75CustomAssetsOversizedSkippedWithWarn(t *testing.T) {
	_, configDir := setupIsolatedUpgradeEnv(t)
	logName := "migration_warn.log"
	logPath := filepath.Join(configDir, logName)
	origLogger := helpers.AppLogger
	testLogger := helpers.NewLogger(logName, false, false)
	helpers.AppLogger = testLogger
	t.Cleanup(func() {
		helpers.AppLogger = origLogger
		if testLogger != nil {
			testLogger.Close()
		}
	})

	jsDir := filepath.Join(configDir, "custom-js")
	cssDir := filepath.Join(configDir, "custom-css")
	if err := os.MkdirAll(jsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cssDir, 0o755); err != nil {
		t.Fatal(err)
	}

	oversizeJS := filepath.Join(jsDir, "01-oversize.js")
	oversizeBody := strings.Repeat("a", models.MaxCustomAssetItemBytes+1)
	if err := os.WriteFile(oversizeJS, []byte(oversizeBody), 0o600); err != nil {
		t.Fatal(err)
	}

	chunkBody := strings.Repeat("b", 500*1024)
	for _, name := range []string{"02-ok-1.js", "03-ok-2.js", "04-ok-3.js", "05-ok-4.js"} {
		if err := os.WriteFile(filepath.Join(jsDir, name), []byte(chunkBody), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	exceedTotalJS := filepath.Join(jsDir, "06-exceed-total.js")
	exceedTotalBody := strings.Repeat("c", 100*1024)
	if err := os.WriteFile(exceedTotalJS, []byte(exceedTotalBody), 0o600); err != nil {
		t.Fatal(err)
	}

	smallCSS := filepath.Join(cssDir, "01-small.css")
	if err := os.WriteFile(smallCSS, []byte("body { color: #333; }"), 0o600); err != nil {
		t.Fatal(err)
	}

	conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "custom_assets_limit.db"))
	db.Db = conn
	createCompleteV74Schema(t, conn)
	if err := conn.Create(&v74Settings{BaseModel: models.BaseModel{ID: 1}}).Error; err != nil {
		t.Fatal(err)
	}

	if err := Migrate(); err != nil {
		t.Fatalf("custom-js/custom-css 超限时应跳过并告警，不得阻断 v74 -> v75 升级：%v", err)
	}

	var embyCfg models.MediaServerConfig
	if err := conn.Where("media_server_type = ?", models.MediaServerEmby).First(&embyCfg).Error; err != nil {
		t.Fatalf("读取 Emby 配置失败：%v", err)
	}
	assets, err := embyCfg.GetCustomAssets()
	if err != nil {
		t.Fatalf("解析迁移后的 custom_assets_json 失败：%v", err)
	}
	var gotNames []string
	for _, item := range assets {
		gotNames = append(gotNames, item.Name)
	}
	wantNames := []string{"02-ok-1.js", "03-ok-2.js", "04-ok-3.js", "05-ok-4.js", "01-small.css"}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("合规自定义资源迁移列表不符：got=%v want=%v", gotNames, wantNames)
	}

	for _, path := range []string{oversizeJS, exceedTotalJS, smallCSS} {
		if !helpers.PathExists(path) {
			t.Fatalf("升级后原磁盘文件应保留，但已缺失：%s", path)
		}
	}
	if got, err := os.ReadFile(oversizeJS); err != nil || len(got) != len(oversizeBody) {
		t.Fatalf("单条超限磁盘文件内容异常：len=%d err=%v", len(got), err)
	}
	if got, err := os.ReadFile(exceedTotalJS); err != nil || len(got) != len(exceedTotalBody) {
		t.Fatalf("累计超限磁盘文件内容异常：len=%d err=%v", len(got), err)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("读取迁移告警日志失败：%v", err)
	}
	logText := string(logBytes)
	if !strings.Contains(logText, "01-oversize.js") || !strings.Contains(logText, "06-exceed-total.js") {
		t.Fatalf("迁移告警日志应记录被跳过的超限文件，实际日志：\n%s", logText)
	}
}

func TestV75MigrationScrapePathCronEnabledPrecedence(t *testing.T) {
	t.Run("explicit_false_and_null_fallback", func(t *testing.T) {
		setupIsolatedUpgradeEnv(t)
		conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "cron-precedence.db"))
		db.Db = conn
		if err := conn.AutoMigrate(&v74Migrator{}, &v74ScrapePath{}); err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&v74Migrator{VersionCode: 74}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&[]v74ScrapePath{
			{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie, MinVideoFileSize: 512, EnableCron: false, CronEnabled: 1},
			{BaseModel: models.BaseModel{ID: 2}, SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie, MinVideoFileSize: 256, EnableCron: true, CronEnabled: 0},
			{BaseModel: models.BaseModel{ID: 3}, SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie, EnableCron: false, CronEnabled: 1},
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Exec("UPDATE scrape_paths SET enable_cron = NULL WHERE id = 3").Error; err != nil {
			t.Fatal(err)
		}
		if err := Migrate(); err != nil {
			t.Fatalf("v74 -> v75 迁移失败：%v", err)
		}
		var got []models.ScrapePath
		if err := conn.Order("id ASC").Find(&got).Error; err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 {
			t.Fatalf("scrape_paths 行数 = %d，期望 3", len(got))
		}
		if got[0].EnableCron || got[0].MinVideoFileSize != 512 {
			t.Fatalf("row 1 (enable_cron=0, cron_enabled=1) 迁移异常：enableCron=%v minMB=%d", got[0].EnableCron, got[0].MinVideoFileSize)
		}
		if !got[1].EnableCron || got[1].MinVideoFileSize != 256 {
			t.Fatalf("row 2 (enable_cron=1, cron_enabled=0) 迁移异常：enableCron=%v minMB=%d", got[1].EnableCron, got[1].MinVideoFileSize)
		}
		if !got[2].EnableCron {
			t.Fatalf("row 3 (enable_cron=NULL, cron_enabled=1) 应回退为 true，实际 %v", got[2].EnableCron)
		}
	})

	t.Run("missing_enable_cron_column_falls_back_to_cron_enabled", func(t *testing.T) {
		setupIsolatedUpgradeEnv(t)
		conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "cron-missing-col.db"))
		db.Db = conn
		if err := conn.AutoMigrate(&v74Migrator{}); err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&v74Migrator{VersionCode: 74}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Exec(`CREATE TABLE scrape_paths (
			id integer PRIMARY KEY,
			created_at integer,
			updated_at integer,
			source_type text,
			media_type text,
			min_video_file_size integer,
			cron_enabled integer
		)`).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Exec(`INSERT INTO scrape_paths (id, created_at, updated_at, source_type, media_type, min_video_file_size, cron_enabled) VALUES (1, 1, 1, 'local', 'movie', 128, 1), (2, 1, 1, 'local', 'movie', 64, 0)`).Error; err != nil {
			t.Fatal(err)
		}
		if err := Migrate(); err != nil {
			t.Fatalf("缺失 enable_cron 列迁移失败：%v", err)
		}
		var got []models.ScrapePath
		if err := conn.Order("id ASC").Find(&got).Error; err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || !got[0].EnableCron || got[0].MinVideoFileSize != 128 || got[1].EnableCron || got[1].MinVideoFileSize != 64 {
			t.Fatalf("缺失 enable_cron 列回退异常：%+v", got)
		}
	})
}
