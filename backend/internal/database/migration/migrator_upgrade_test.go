package migration

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

// V74BaseModel 对应 v74 持久化模型中秒级自动时间戳（避免误嵌入已切换为 autoCreateTime:milli 的 models.BaseModel）。
type V74BaseModel struct {
	ID        uint  `json:"id" gorm:"primarykey"`
	CreatedAt int64 `json:"created_at" gorm:"autoCreateTime"`
	UpdatedAt int64 `json:"updated_at" gorm:"autoUpdateTime"`
}

// v74 测试影子结构体：严格与 ae179769 真实 v74 持久化模型 1:1 对齐（并在其真实历史所属表上保留
// retiredV74LogicalColumns 中的历史退休列，供 SQLite 与 PostgreSQL 共同验证升级与物理清理）。

type v74Migrator struct {
	V74BaseModel

	VersionCode int `json:"version_code"`
}

func (v74Migrator) TableName() string { return "migrator" }

type v74User struct {
	V74BaseModel

	SingletonKey           uint8  `gorm:"uniqueIndex;not null;default:1" json:"-"`
	Username               string `gorm:"unique;not null" json:"username"`
	Password               string `gorm:"not null" json:"-"`
	TwoFactorEnabled       bool   `gorm:"default:false" json:"two_factor_enabled"`
	TwoFactorSecret        string `gorm:"type:text" json:"-"`
	TwoFactorPendingSecret string `gorm:"type:text" json:"-"`
}

func (v74User) TableName() string { return "users" }

type v74ApiKey struct {
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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

type v74DirectoryUploadProcessedFile struct {
	V74BaseModel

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

type v74DbDownloadTask struct {
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;index"`
	Name            string                 `json:"name"`
	LibraryId       string                 `json:"library_id"`
	SyncPathId      uint                   `json:"sync_path_id"`
}

func (v74EmbyLibrary) TableName() string { return "emby_libraries" }

type v74EmbyLibrarySyncPath struct {
	V74BaseModel

	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;uniqueIndex:idx_lib_sync_path,priority:0"`
	LibraryId       string                 `json:"library_id" gorm:"uniqueIndex:idx_lib_sync_path,priority:1"`
	SyncPathId      uint                   `json:"sync_path_id" gorm:"uniqueIndex:idx_lib_sync_path,priority:2"`
	LibraryName     string                 `json:"library_name"`
}

func (v74EmbyLibrarySyncPath) TableName() string { return "emby_library_sync_paths" }

type v74EmbyMediaItem struct {
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

	MediaServerType models.MediaServerType `json:"-" gorm:"not null;default:emby;uniqueIndex:idx_media_index_type"`
	ServerID        string                 `json:"server_id"`
	ConfigKey       string                 `json:"config_key"`
	ServerConfigKey string                 `json:"server_config_key"`
	Revision        int64                  `json:"revision"`
}

func (v74EmbyIndexState) TableName() string { return "emby_index_states" }

type v74EmbyItemState struct {
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

	Name     string `json:"name"`
	GenreIds string `json:"-"`
	Language string `json:"-"`
}

func (v74MovieCategory) TableName() string { return "movie_categories" }

type v74TvShowCategory struct {
	V74BaseModel

	Name      string `json:"name"`
	GenreIds  string `json:"-"`
	Countries string `json:"-"`
}

func (v74TvShowCategory) TableName() string { return "tv_show_categories" }

type v74ScrapePathCategory struct {
	V74BaseModel

	ScrapePathId uint   `json:"scrape_path_id"`
	CategoryId   uint   `json:"category_id"`
	FileId       string `json:"file_id"`
}

func (v74ScrapePathCategory) TableName() string { return "scrape_path_categories" }

type v74ScrapeMediaFile struct {
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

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
	V74BaseModel

	ScrapePathID uint `json:"scrape_path_id" gorm:"uniqueIndex:scrape_path_id_strm_path_id"`
	StrmPathID   uint `json:"strm_path_id" gorm:"uniqueIndex:scrape_path_id_strm_path_id"`
}

func (v74ScrapeStrmPath) TableName() string { return "scrape_strm_paths" }

type v74RequestStat struct {
	V74BaseModel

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

// allV74ShadowTables 返回完整 54 张 v74 表模型（47 张影子表 + 7 张结构未变表）。
func allV74ShadowTables() []any {
	return []any{
		&v74Migrator{}, &models.DirectoryOperation{},
		&v74BackupConfig{}, &v74BackupRecord{},
		&v74User{}, &v74ApiKey{}, &models.UserSession{}, &v74Settings{}, &v74FnosProxyConfig{}, &v74Sync{}, &v74Account{},
		&v74SyncPath{}, &v74SyncFile{}, &models.SyncRootEvidence{}, &models.SyncPathScrapePath{}, &v74DirectoryUploadRule{}, &v74DirectoryUploadProcessedFile{}, &models.SyncPathIdempotencyRecord{},
		&v74ScrapeSettings{}, &v74ScrapePath{}, &v74MovieCategory{}, &v74TvShowCategory{}, &v74ScrapePathCategory{},
		&v74ScrapeMediaFile{}, &v74Media{}, &models.MediaSeason{}, &v74MediaEpisode{}, &v74ScrapeStrmPath{},
		&v74RequestStat{}, &v74EmbyConfig{}, &v74JellyfinConfig{}, &v74EmbyMediaItem{}, &v74EmbyMediaSyncFile{}, &v74EmbyLibrary{}, &v74EmbyLibrarySyncPath{}, &v74EmbyLibraryRefreshTask{},
		&v74EmbyIndexState{}, &v74EmbyItemState{}, &v74EmbyItemEvidence{}, &v74EmbyWebhookRecord{}, &v74EmbyWebhookTarget{}, &v74EmbyObservedEvidenceIndex{}, &v74EmbyItemMembership{},
		&v74DbDownloadTask{}, &v74DbUploadTask{}, &models.UploadSession{}, &v74StrmGenerationTask{},
		&v74NotificationChannel{}, &v74TelegramChannelConfig{}, &v74MeoWChannelConfig{}, &v74BarkChannelConfig{},
		&v74ServerChanChannelConfig{}, &v74CustomWebhookChannelConfig{}, &v74NotificationRule{},
	}
}

var (
	v74SQLiteSchemaDDLOnce sync.Once
	v74SQLiteSchemaDDL     []string
	v74SQLiteSchemaDDLErr  error
)

func loadV74SQLiteSchemaDDL() ([]string, error) {
	v74SQLiteSchemaDDLOnce.Do(func() {
		tables := allV74ShadowTables()
		if len(tables) != 54 {
			v74SQLiteSchemaDDLErr = fmt.Errorf("v74 影子表数量 = %d，期望 54", len(tables))
			return
		}
		memConn, err := gorm.Open(sqlite.Open(":memory:?_pragma=foreign_keys(1)"), &gorm.Config{
			Logger: logger.Default.LogMode(logger.Silent),
		})
		if err != nil {
			v74SQLiteSchemaDDLErr = err
			return
		}
		if sqlDB, err := memConn.DB(); err == nil {
			defer func() { _ = sqlDB.Close() }()
		}
		if err := memConn.AutoMigrate(tables...); err != nil {
			v74SQLiteSchemaDDLErr = err
			return
		}
		var statements []string
		if err := memConn.Raw(`
			SELECT sql FROM sqlite_master
			WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%'
			ORDER BY CASE type WHEN 'table' THEN 0 WHEN 'index' THEN 1 ELSE 2 END, rowid
		`).Scan(&statements).Error; err != nil {
			v74SQLiteSchemaDDLErr = err
			return
		}
		v74SQLiteSchemaDDL = statements
	})
	return v74SQLiteSchemaDDL, v74SQLiteSchemaDDLErr
}

func createCompleteV74Schema(t *testing.T, conn *gorm.DB) {
	t.Helper()
	if conn.Dialector.Name() == "sqlite" {
		statements, err := loadV74SQLiteSchemaDDL()
		if err != nil {
			t.Fatalf("构建完整 54 表 v74 SQLite 模板失败：%v", err)
		}
		if err := conn.Transaction(func(tx *gorm.DB) error {
			for _, stmt := range statements {
				if err := tx.Exec(stmt).Error; err != nil {
					return fmt.Errorf("%w: %s", err, stmt)
				}
			}
			return tx.Create(&v74Migrator{VersionCode: 74}).Error
		}); err != nil {
			t.Fatalf("重放完整 54 表 v74 SQLite 结构失败：%v", err)
		}
		return
	}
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
	return openUpgradeSQLiteDBWithDSN(t, path+"?_pragma=foreign_keys(1)&_pragma=synchronous(OFF)&_pragma=journal_mode(MEMORY)&_pragma=temp_store(MEMORY)")
}

func openDurableUpgradeSQLiteDB(t *testing.T, path string) *gorm.DB {
	t.Helper()
	return openUpgradeSQLiteDBWithDSN(t, path+"?_pragma=foreign_keys(1)")
}

func openUpgradeSQLiteDBWithDSN(t *testing.T, dsn string) *gorm.DB {
	t.Helper()
	conn, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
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
	notifUnixMilli       int64
	scrapeLastUnixMilli  int64
	scrapeNextUnixMilli  int64
}

func seedFullV74UpgradeFixture(t *testing.T, conn *gorm.DB) v74UpgradeExpectedKeys {
	t.Helper()
	createCompleteV74Schema(t, conn)

	const v74Sec int64 = 1700000000

	// 1. 用户与 API Key（测试 SQLite 外键重建顺序）
	user := v74User{V74BaseModel: V74BaseModel{ID: 1}, SingletonKey: 1, Username: "admin", Password: "hashed-password"}
	if err := conn.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	apiKey := v74ApiKey{V74BaseModel: V74BaseModel{ID: 1}, UserID: 1, Name: "cli", KeyHash: "hash-1", KeyPrefix: "qms-1111", IsActive: true}
	if err := conn.Create(&apiKey).Error; err != nil {
		t.Fatal(err)
	}

	// 2. 4 个网盘账号（115 / baidupan / openlist / local）
	accounts := []v74Account{
		{V74BaseModel: V74BaseModel{ID: 1}, Name: "115-main", SourceType: models.SourceType115, AppId: "app-115", AppIdName: "Custom115", Token: "tok-115", RefreshToken: "ref-115", TokenExpiriesTime: 1800000000, UserId: "uid-115", Username: "u115", TokenFailedReason: "none"},
		{V74BaseModel: V74BaseModel{ID: 2}, Name: "baidu-main", SourceType: models.SourceTypeBaiduPan, Token: "tok-bd", UserId: "uid-bd", Username: "ubd"},
		{V74BaseModel: V74BaseModel{ID: 3}, Name: "openlist-main", SourceType: models.SourceTypeOpenList, Token: "tok-ol", UserId: "uid-ol", Username: "uol", Password: "pw", BaseUrl: "https://ol.example"},
		{V74BaseModel: V74BaseModel{ID: 4}, Name: "local-main", SourceType: models.SourceTypeLocal, UserId: "uid-local"},
	}
	if err := conn.Create(&accounts).Error; err != nil {
		t.Fatal(err)
	}

	// 3. Settings（包含 min_video_size=104857600 需保留字节值，以及历史残留列）
	settingsRow := v74Settings{
		V74BaseModel:       V74BaseModel{ID: 1},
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
		MinVideoSize:       104857600, // 历史字节值，v75 统一字节单位后必须原样保留为 104857600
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
	if err := conn.Create(&v74BackupConfig{V74BaseModel: V74BaseModel{ID: 1}, BackupEnabled: 1, BackupCron: "0 2 * * *", BackupPath: "/old", BackupRetention: 14, BackupMaxCount: 20, BackupCompress: 1, MaintenanceMode: 1, MaintenanceModeTime: 1700000099}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74BackupRecord{V74BaseModel: V74BaseModel{ID: 1}, TaskID: 9, Status: "completed", FilePath: "/b.zip", DatabaseSize: 4096, BackupDuration: 18, CompressionRatio: 0.5, IsCompressed: 1, CompletedAt: 1700000200}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74FnosProxyConfig{V74BaseModel: V74BaseModel{ID: 1}, Enabled: true, FnosURL: "http://fnos.local", PathMappingsJSON: "[]", ListenPort: 5666, HttpsEnabled: true, HttpsPort: 5667}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74RequestStat{V74BaseModel: V74BaseModel{ID: 1}, RequestTime: 1700000100, URL: "/api/test", Method: "GET", Duration: 55, IsThrottled: true, AccountID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74ScrapeSettings{V74BaseModel: V74BaseModel{ID: 1}, TmdbAccessToken: "tmdb-tok", TmdbLanguage: "zh-CN", EnableAi: models.AiActionAssist, AiTimeout: 45, FanartApiKey: "fanart-key"}).Error; err != nil {
		t.Fatal(err)
	}

	// 5. SyncPath + Sync + SyncFile（4-provider Gate A Lock B3）+ DirectoryUploadRule + Upload/Download/Strm Tasks + Orphans
	sp1 := v74SyncPath{V74BaseModel: V74BaseModel{ID: 1}, BaseCid: "cid-1", LocalPath: "/strm/sp1", RemotePath: "/movies", SourceType: models.SourceType115, AccountId: 1, EnableCron: true, DirectoryUploadEnabled: true, MinVideoSize: -1, VideoExt: `[".mkv"]`, MetaExt: `[".nfo"]`, ExcludeName: `[]`, ExcludeNameRegex: `[]`, BaiduSyncMethod: 2}
	sp2 := v74SyncPath{V74BaseModel: V74BaseModel{ID: 2}, BaseCid: "cid-2", LocalPath: "/strm/sp2", RemotePath: "/tv", SourceType: models.SourceTypeBaiduPan, AccountId: 2, EnableCron: false, DirectoryUploadEnabled: false, MinVideoSize: 50, VideoExt: `[".mp4"]`, MetaExt: `[".jpg"]`, ExcludeName: `[]`, ExcludeNameRegex: `[]`}
	if err := conn.Create(&[]v74SyncPath{sp1, sp2}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74Sync{
		{
			V74BaseModel:      V74BaseModel{ID: 1},
			SyncPathId:        1,
			Status:            models.SyncStatusPartial,
			Total:             42,
			FinishAt:          1700000500,
			NewStrm:           10,
			NewMeta:           5,
			NewUpload:         2,
			NetFileStartAt:    100,
			NetFileFinishAt:   200,
			LocalFileStartAt:  200,
			LocalFileFinishAt: 300,
			BaseCid:           "cid-1",
			FailReason:        "partial",
			ScanResult: &realtime.SyncScanResult{
				SucceededFiles: 30,
				FailedFiles:    2,
				SkippedFiles:   1,
				Failures: []realtime.SyncScanFailure{
					{Kind: "file", Path: "/movies/bad.mkv", FileID: "f-bad", Reason: "write failed"},
					{Kind: "directory", Path: "/movies/broken", Reason: "timeout"},
				},
				CleanupStatus: "partial",
				CleanupReason: "部分失败",
			},
		},
		{
			V74BaseModel: V74BaseModel{ID: 2},
			SyncPathId:   1,
			Status:       models.SyncStatusCompleted,
			Total:        12,
			FinishAt:     1700000600,
			BaseCid:      "cid-1",
			ScanResult: &realtime.SyncScanResult{
				SucceededFiles: 12,
				FailedFiles:    0,
				SkippedFiles:   0,
				Failures:       []realtime.SyncScanFailure{},
				CleanupStatus:  "completed",
			},
		},
		{
			V74BaseModel: V74BaseModel{ID: 3},
			SyncPathId:   1,
			Status:       models.SyncStatusCompleted,
			Total:        0,
			FinishAt:     1700000700,
			BaseCid:      "cid-1",
			ScanResult:   nil,
		},
	}).Error; err != nil {
		t.Fatal(err)
	}

	syncFiles := []v74SyncFile{
		{V74BaseModel: V74BaseModel{ID: 1}, SourceType: models.SourceType115, AccountId: 1, SyncPathId: 1, FileId: "115-fid", ParentId: "115-pid", FileName: "m115.mkv", FileSize: 1000, PickCode: "115-pick", Sha1: "115-sha1", MTime: 1700000001, Path: "/movies/115", LocalFilePath: "/strm/sp1/m115.strm", IsVideo: true},
		{V74BaseModel: V74BaseModel{ID: 2}, SourceType: models.SourceTypeBaiduPan, AccountId: 2, SyncPathId: 2, FileId: "/tv/bd.mkv", ParentId: "/tv", FileName: "bd.mkv", FileSize: 2000, PickCode: "99887766", Sha1: "bd-md5-hash", MTime: 1700000002, Path: "/tv", LocalFilePath: "/strm/sp2/bd.strm", IsVideo: true},
		{V74BaseModel: V74BaseModel{ID: 3}, SourceType: models.SourceTypeOpenList, AccountId: 3, SyncPathId: 1, FileId: "/ol/movie.mkv", ParentId: "/ol", FileName: "ol.mkv", FileSize: 3000, PickCode: "https://ol.example/d/ol/movie.mkv?sign=legacy", Sha1: "ignored-sha", OpenlistObjectId: "ol-obj-1", OpenlistSHA1: "ol-sha1-1", OpenlistMD5: "ol-md5-1", OpenlistSign: "sign-1", MTime: 1700000003, Path: "/ol", LocalFilePath: "/strm/sp1/ol.strm", IsVideo: true},
		{V74BaseModel: V74BaseModel{ID: 4}, SourceType: models.SourceTypeLocal, AccountId: 4, SyncPathId: 1, FileId: "/local/vid.mkv", ParentId: "/local", FileName: "vid.mkv", FileSize: 4000, PickCode: "/local/vid.mkv", Sha1: "local-sha", MTime: 1700000004, Path: "/local", LocalFilePath: "/strm/sp1/vid.strm", IsVideo: true},
	}
	if err := conn.Create(&syncFiles).Error; err != nil {
		t.Fatal(err)
	}

	rules := []v74DirectoryUploadRule{
		{V74BaseModel: V74BaseModel{ID: 1}, SyncPathId: 1, AccountId: 1, Enabled: true, MonitorPath: "/watch/movies", RemoteRootPath: "/movies/uploads", RemoteRootId: "up-1", IgnorePatternsStr: `["*.tmp"]`},
		{V74BaseModel: V74BaseModel{ID: 2}, SyncPathId: 2, AccountId: 2, Enabled: true, MonitorPath: "/watch/tv", RemoteRootPath: "/tv/uploads", RemoteRootId: "up-2"},
		{V74BaseModel: V74BaseModel{ID: 3}, SyncPathId: 0, AccountId: 1, Enabled: true, MonitorPath: "/watch/standalone", RemoteRootPath: "/standalone", RemoteRootId: "up-3"},
	}
	if err := conn.Create(&rules).Error; err != nil {
		t.Fatal(err)
	}
	uploadTasks := []v74DbUploadTask{
		{V74BaseModel: V74BaseModel{ID: 1}, AccountId: 1, SyncPathId: 1, SourceType: models.SourceType115, Source: models.UploadSourceDirectoryMonitor, LocalFullPath: "/watch/movies/a.mkv", RemoteFullPath: "/movies/uploads/a.mkv", RemotePathId: "up-1", FileName: "a.mkv", Status: models.UploadStatusCompleted, StartTime: 10, EndTime: 20, Error: "err-u1", LastRetryTime: 15},
		{V74BaseModel: V74BaseModel{ID: 2}, AccountId: 1, SyncPathId: 1, SourceType: models.SourceType115, Source: models.UploadSourceDirectoryMonitor, LocalFullPath: "/watch/movies/b.mkv", RemoteFullPath: "/movies/uploads/b.mkv", RemotePathId: "up-1", FileName: "b.mkv", Status: models.UploadStatusPending},
	}
	if err := conn.Create(&uploadTasks).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74DirectoryUploadProcessedFile{V74BaseModel: V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec}, RuleId: 1, SyncPathId: 1, AccountId: 1, ScopeHash: "s1", SourceKey: "k1", UploadTaskId: 1}).Error; err != nil {
		t.Fatal(err)
	}
	// UploadSession：1 条有效（task 1），1 条孤儿（task 999）
	if err := conn.Create(&[]models.UploadSession{
		{BaseModel: models.BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec}, UploadTaskId: 1, UploadId: "valid-sess"},
		{BaseModel: models.BaseModel{ID: 2, CreatedAt: v74Sec, UpdatedAt: v74Sec}, UploadTaskId: 999, UploadId: "orphan-sess"},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74DbDownloadTask{V74BaseModel: V74BaseModel{ID: 1}, AccountId: 1, SyncPathId: 1, SourceType: models.SourceTypeEmbyMedia, Source: models.DownloadSourceEmbyMedia, EmbyItemId: "item-101", MediaServerID: "srv-emby", Size: 512, StartTime: 100, EndTime: 110, Error: "dl-err", LastRetryTime: 105, Status: models.DownloadStatusFailed}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74StrmGenerationTask{V74BaseModel: V74BaseModel{ID: 1}, Source: models.StrmGenerationSourceUploadCompleted, UploadTaskId: 1, SyncPathId: 1, AccountId: 1, FileName: "a.mkv", RefreshEmby: true, RemotePathsStr: `["/movies"]`, RefreshTargetsStr: `[{"item_id":"101"}]`, LastRetryTime: 222}).Error; err != nil {
		t.Fatal(err)
	}

	// 6. ScrapePath / Categories / ScrapeMediaFile / Media / MediaSeason / MediaEpisode + Orphans
	lastRunTime := time.Date(2026, 6, 1, 10, 30, 0, 0, time.UTC)
	nextRunTime := time.Date(2026, 6, 2, 10, 30, 0, 0, time.UTC)
	scrapePaths := []v74ScrapePath{
		{V74BaseModel: V74BaseModel{ID: 1}, AccountId: 1, SourceType: models.SourceType115, MediaType: models.MediaTypeMovie, DeletedKeyword: `["ads"]`, VideoExt: `[".mkv"]`, MinVideoFileSize: 1024, EnableCategory: true, EnableAi: models.AiActionAssist, EnableFanartTv: true, EnableCron: true, CronEnabled: 0, LastCronRun: lastRunTime.Format(time.RFC3339), NextCronRun: nextRunTime.Format(time.RFC3339)},
		{V74BaseModel: V74BaseModel{ID: 2}, AccountId: 1, SourceType: models.SourceType115, MediaType: models.MediaTypeTvShow, EnableCron: false, CronEnabled: 1, LastCronRun: "", NextCronRun: ""},
		{V74BaseModel: V74BaseModel{ID: 3}, AccountId: 1, SourceType: models.SourceType115, MediaType: models.MediaTypeMovie, EnableCron: false, CronEnabled: 1, LastCronRun: "", NextCronRun: ""},
	}
	if err := conn.Create(&scrapePaths).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec("UPDATE scrape_paths SET enable_cron = NULL WHERE id = 3").Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74MovieCategory{V74BaseModel: V74BaseModel{ID: 1}, Name: "动作", GenreIds: `[28]`, Language: `["zh"]`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74TvShowCategory{V74BaseModel: V74BaseModel{ID: 1}, Name: "国产剧", GenreIds: `[18]`, Countries: `["CN"]`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74ScrapePathCategory{V74BaseModel: V74BaseModel{ID: 1}, ScrapePathId: 1, CategoryId: 1, FileId: "cat-dir-1"}).Error; err != nil {
		t.Fatal(err)
	}
	// 有效 & 孤儿 Media / MediaSeason / MediaEpisode / ScrapeMediaFile / SyncRootEvidence / SyncPathScrapePath / ScrapeStrmPath
	if err := conn.Create(&[]v74Media{
		{V74BaseModel: V74BaseModel{ID: 1}, ScrapePathId: 1, MediaType: models.MediaTypeMovie, Name: "ValidMovie", Runtime: 128, OriginalCountryJson: `["US"]`, Num: "ABC-001", VideoOpenListSign: "s-valid", SubtitleFileJson: `[]`},
		{V74BaseModel: V74BaseModel{ID: 2}, ScrapePathId: 999, MediaType: models.MediaTypeTvShow, Name: "OrphanShow"},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]models.MediaSeason{
		{BaseModel: models.BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec}, MediaId: 1, SeasonNumber: 1},
		{BaseModel: models.BaseModel{ID: 2, CreatedAt: v74Sec, UpdatedAt: v74Sec}, MediaId: 2, SeasonNumber: 1},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74MediaEpisode{
		{V74BaseModel: V74BaseModel{ID: 1}, MediaId: 1, MediaSeasonId: 1, EpisodeNumber: 1, VideoOpenListSign: "ep-s", SubtitleFileJson: `["a.srt"]`},
		{V74BaseModel: V74BaseModel{ID: 2}, MediaId: 2, MediaSeasonId: 2, EpisodeNumber: 1},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74ScrapeMediaFile{
		{V74BaseModel: V74BaseModel{ID: 1}, ScrapePathId: 1, MediaId: 1, MediaSeasonId: 1, MediaEpisodeId: 1, SubtitleFileJson: `["a.srt"]`, EnableCategory: true, VideoFilename: "valid.mkv", FailedReason: "", ScanTime: 11, ScrapeTime: 22, RenameTime: 33, ReScrapeTime: 44, IsReScrape: true, TvIsRename: true, SeasonIsRename: true},
		{V74BaseModel: V74BaseModel{ID: 2}, ScrapePathId: 999, MediaId: 2, MediaSeasonId: 2, MediaEpisodeId: 2, VideoFilename: "orphan.mkv"},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]models.SyncRootEvidence{
		{BaseModel: models.BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec}, SyncPathID: 1, SourceType: models.SourceType115, AccountID: 1, RootFileID: "cid-1"},
		{BaseModel: models.BaseModel{ID: 2, CreatedAt: v74Sec, UpdatedAt: v74Sec}, SyncPathID: 999, SourceType: models.SourceType115, AccountID: 1, RootFileID: "cid-orphan"},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]models.SyncPathScrapePath{
		{BaseModel: models.BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec}, SyncPathId: 1, ScrapePathId: 1},
		{BaseModel: models.BaseModel{ID: 2, CreatedAt: v74Sec, UpdatedAt: v74Sec}, SyncPathId: 999, ScrapePathId: 1},
		{BaseModel: models.BaseModel{ID: 3, CreatedAt: v74Sec, UpdatedAt: v74Sec}, SyncPathId: 1, ScrapePathId: 999},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74ScrapeStrmPath{
		{V74BaseModel: V74BaseModel{ID: 1}, ScrapePathID: 1, StrmPathID: 1},
		{V74BaseModel: V74BaseModel{ID: 2}, ScrapePathID: 999, StrmPathID: 1},
		{V74BaseModel: V74BaseModel{ID: 3}, ScrapePathID: 1, StrmPathID: 999},
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 7. Emby + Jellyfin 配置及 Gate A Lock B2 全部 6 张表（Jellyfin 旧 id=1，合并后 id=2，必触发键重写！）
	embyMappings := []models.EmbyPathMapping{{EmbyRoot: "/emby", LocalRoot: "/strm/sp1"}}
	jfMappings := []models.EmbyPathMapping{{EmbyRoot: "/jf", LocalRoot: "/strm/sp2"}}
	embyRow := v74EmbyConfig{
		V74BaseModel:             V74BaseModel{ID: 1, CreatedAt: 100, UpdatedAt: 200},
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
		V74BaseModel:         V74BaseModel{ID: 1, CreatedAt: 150, UpdatedAt: 250},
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
		{V74BaseModel: V74BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, LibraryId: "lib-emby", Name: "Emby电影"},
		{V74BaseModel: V74BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, LibraryId: "lib-jf", Name: "JF剧集"},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74EmbyLibrarySyncPath{V74BaseModel: V74BaseModel{ID: 1}, MediaServerType: models.MediaServerJellyfin, LibraryId: "lib-jf", SyncPathId: 2, LibraryName: "JF剧集"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74EmbyMediaItem{V74BaseModel: V74BaseModel{ID: 1}, MediaServerType: models.MediaServerJellyfin, ItemId: "jf-item-1", ServerId: "srv-jf", Name: "Show", Type: "Movie", LibraryId: "lib-jf", DateCreatedTime: 1700000111, DateModifiedTime: 1700000222, SnapshotID: 2, Generation: 1, EmbyData: `{"legacy":"junk"}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74EmbyMediaSyncFile{V74BaseModel: V74BaseModel{ID: 1}, MediaServerType: models.MediaServerJellyfin, SyncPathId: 2, EmbyItemId: "jf-item-1", SyncFileId: 2, SnapshotID: 2}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74EmbyLibraryRefreshTask{V74BaseModel: V74BaseModel{ID: 1}, MediaServerType: models.MediaServerJellyfin, ServerID: "srv-jf", TaskKey: "lib:lib-jf", TargetType: "library", LibraryId: "lib-jf", LibraryName: "JF剧集", ItemIdsStr: `["jf-item-1"]`, SyncPathIdsStr: `[2]`, Status: models.EmbyLibraryRefreshStatusPending}).Error; err != nil {
		t.Fatal(err)
	}

	// Gate A Lock B2 的全部 6 张表数据（Emby + Jellyfin 并存，验证 Emby 不被误改、Jellyfin 全部重写）
	if err := conn.Create(&[]v74EmbyIndexState{
		{V74BaseModel: V74BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, ServerID: "srv-emby", ServerConfigKey: embyOldServerKey, ConfigKey: embyOldConfigKey, Revision: 3},
		{V74BaseModel: V74BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, ServerID: "srv-jf", ServerConfigKey: jfOldServerKey, ConfigKey: jfOldConfigKey, Revision: 5},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74EmbyItemState{
		{V74BaseModel: V74BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, ServerID: "srv-emby", ItemID: "emby-item-1", Generation: 1, SnapshotID: 1, Revision: 3},
		{V74BaseModel: V74BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, ServerID: "srv-jf", ItemID: "jf-item-1", Generation: 1, SnapshotID: 2, Revision: 5},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74EmbyItemEvidence{
		{V74BaseModel: V74BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, ServerID: "srv-emby", ServerConfigKey: embyOldServerKey, ConfigKey: embyOldConfigKey, ItemID: "emby-item-1", Generation: 1, IdentityKey: "idk-e", EvidenceKey: "evk-e", ItemJSON: `{"item_id":"emby-item-1"}`, FilesJSON: `[]`, SidecarsJSON: `{}`},
		{V74BaseModel: V74BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, ServerID: "srv-jf", ServerConfigKey: jfOldServerKey, ConfigKey: jfOldConfigKey, ItemID: "jf-item-1", Generation: 1, IdentityKey: "idk-j", EvidenceKey: "evk-j", ItemJSON: `{"item_id":"jf-item-1"}`, FilesJSON: `[]`, SidecarsJSON: `{}`},
	}).Error; err != nil {
		t.Fatal(err)
	}

	// Webhook 记录含 64 位整数（9007199254740993 超出 float64 精确整数范围）与嵌套 owners[].evidence 配置键
	jfInputJSON := `{"media_server_type":"jellyfin","server_id":"srv-jf","server_config_key":"` + jfOldServerKey + `","config_key":"` + jfOldConfigKey + `","precision_id":9007199254740993,"owners":[{"evidence":{"id":2,"server_id":"srv-jf","server_config_key":"` + jfOldServerKey + `","config_key":"` + jfOldConfigKey + `","item_id":"jf-item-1","generation":1,"identity_key":"idk-j","evidence_key":"evk-j","item_json":"{\"item_id\":\"jf-item-1\"}","files_json":"[]","sidecars_json":"{}"}}]}`
	jfPlanJSON := `{"input":{"server_config_key":"` + jfOldServerKey + `","owners":[{"evidence":{"server_config_key":"` + jfOldServerKey + `","config_key":"` + jfOldConfigKey + `"}}]}}`
	embyInputJSON := `{"media_server_type":"emby","server_id":"srv-emby","server_config_key":"` + embyOldServerKey + `","owners":[{"evidence":{"id":1,"server_config_key":"` + embyOldServerKey + `","config_key":"` + embyOldConfigKey + `"}}]}`

	if err := conn.Create(&[]v74EmbyWebhookRecord{
		{V74BaseModel: V74BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, Event: "library.deleted", ServerID: "srv-emby", ServerConfigKey: embyOldServerKey, ItemID: "emby-item-1", Status: models.EmbyWebhookDone, InputJSON: embyInputJSON},
		{V74BaseModel: V74BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, Event: "library.deleted", ServerID: "srv-jf", ServerConfigKey: jfOldServerKey, ItemID: "jf-item-1", Status: models.EmbyWebhookPending, InputJSON: jfInputJSON, PlanJSON: jfPlanJSON},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74EmbyWebhookTarget{
		{V74BaseModel: V74BaseModel{ID: 1}, RecordID: 1, ServerID: "srv-emby", ServerConfigKey: embyOldServerKey, TargetKey: "tk-emby", Outcome: models.EmbyDeletionDeleted},
		{V74BaseModel: V74BaseModel{ID: 2}, RecordID: 2, ServerID: "srv-jf", ServerConfigKey: jfOldServerKey, TargetKey: "tk-jf", Outcome: models.EmbyDeletionUnresolved},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74EmbyObservedEvidenceIndex{
		{V74BaseModel: V74BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, RecordID: 1, RefIndex: 0, EvidenceID: 1, ServerID: "srv-emby", ServerConfigKey: embyOldServerKey, ItemID: "emby-item-1"},
		{V74BaseModel: V74BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, RecordID: 2, RefIndex: 0, EvidenceID: 2, ServerID: "srv-jf", ServerConfigKey: jfOldServerKey, ItemID: "jf-item-1"},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74EmbyItemMembership{
		{V74BaseModel: V74BaseModel{ID: 1}, MediaServerType: models.MediaServerEmby, ServerID: "srv-emby", ServerConfigKey: embyOldServerKey, ItemID: "emby-item-1", SnapshotID: 1, ItemType: "Movie"},
		{V74BaseModel: V74BaseModel{ID: 2}, MediaServerType: models.MediaServerJellyfin, ServerID: "srv-jf", ServerConfigKey: jfOldServerKey, ItemID: "jf-item-1", SnapshotID: 2, ItemType: "Movie"},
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
		notifUnixMilli:       notifTime.UnixMilli(),
		scrapeLastUnixMilli:  lastRunTime.UnixMilli(),
		scrapeNextUnixMilli:  nextRunTime.UnixMilli(),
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
	if err := conn.First(&acc1, 1).Error; err != nil || acc1.UserId != "uid-115" || acc1.Token != "tok-115" || acc1.AppIdName != "Custom115" || acc1.TokenExpiriesTime != 1800000000000 || acc1.TokenFailedReason != "none" {
		t.Fatalf("accounts 迁移异常：%+v err=%v", acc1, err)
	}

	// 5. settings：min_video_size=104857600 原样保留字节值，Class A 配置导入，废弃列已物理删除
	var st models.Settings
	if err := conn.First(&st, 1).Error; err != nil {
		t.Fatalf("读取 settings 失败：%v", err)
	}
	if st.MinVideoSizeBytes != 104857600 || st.OpenlistRetryDelaySeconds != 30 || st.DownloadThreads != 4 || st.FileDetailThreads != 3 || st.HttpProxy != "http://127.0.0.1:7890" || st.Cron != "0 4 * * *" {
		t.Fatalf("settings 字段迁移异常：%+v", st)
	}
	if st.LogLevel != "debug" || st.LogMaxSizeBytes != 25*1024*1024 || st.LogMaxBackups != 9 || st.LogMaxAgeDays != 14 {
		t.Fatalf("settings 日志 Class A 导入异常：level=%q sizeBytes=%d backups=%d age=%d", st.LogLevel, st.LogMaxSizeBytes, st.LogMaxBackups, st.LogMaxAgeDays)
	}
	if !strings.Contains(st.TrustedOriginsJSON, "https://ui.example") {
		t.Fatalf("settings trusted_origins_json = %q，期望包含 https://ui.example", st.TrustedOriginsJSON)
	}
	for _, droppedCol := range []string{
		"use_telegram", "telegram_bot_token", "telegram_chat_id", "meo_w_name", "emby_url", "emby_api_key",
		"bai_du_pan_qps", "bai_du_pan_qpm", "bai_du_pan_qph", "bai_du_pan_qpt",
		"download_threads", "file_detail_threads", "http_proxy", "cron", "min_video_size",
		"log_max_size_mb", "openlist_retry_delay",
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
	if err := conn.First(&br, 1).Error; err != nil || br.DurationMs != 18000 || br.CompletedAt != 1700000200000 {
		t.Fatalf("backup_records 迁移异常：%+v err=%v", br, err)
	}
	for _, droppedCol := range []string{"task_id", "is_compressed", "compressed", "database_size", "compression_ratio", "backup_duration"} {
		if conn.Migrator().HasColumn("backup_records", droppedCol) {
			t.Fatalf("backup_records 死列/旧列 %s 未被物理移除", droppedCol)
		}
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
	for _, droppedCol := range []string{"baidu_sync_method", "directory_upload_enabled", "min_video_size"} {
		if conn.Migrator().HasColumn("sync_paths", droppedCol) {
			t.Fatalf("sync_paths 历史退休列 %s 未被物理移除", droppedCol)
		}
	}
	var sp1Row, sp2Row models.SyncPath
	if err := conn.First(&sp1Row, 1).Error; err != nil || sp1Row.MinVideoSizeBytes != -1 {
		t.Fatalf("sync_paths 1 min_video_size_bytes 应保留 -1：%+v err=%v", sp1Row, err)
	}
	if err := conn.First(&sp2Row, 2).Error; err != nil || sp2Row.MinVideoSizeBytes != 50*1024*1024 {
		t.Fatalf("sync_paths 2 min_video_size_bytes 应换算为 50 MiB 字节：%+v err=%v", sp2Row, err)
	}
	if conn.Migrator().HasColumn("syncs", "scan_result") {
		t.Fatal("syncs 旧列 scan_result 未被物理移除")
	}
	if !conn.Migrator().HasColumn("syncs", "scan_summary_json") || !conn.Migrator().HasColumn("syncs", "scan_failures_json") {
		t.Fatal("syncs 缺少拆列后的 scan_summary_json / scan_failures_json 列")
	}
	var sync1, sync2, sync3 models.Sync
	if err := conn.First(&sync1, 1).Error; err != nil ||
		sync1.Total != 42 || sync1.FinishAt != 1700000500000 || sync1.BaseCid != "cid-1" || sync1.FailReason != "partial" ||
		sync1.ScanSummary == nil || sync1.ScanSummary.SucceededFiles != 30 || sync1.ScanSummary.FailedFiles != 2 || sync1.ScanSummary.SkippedFiles != 1 ||
		sync1.ScanSummary.CleanupStatus != "partial" || sync1.ScanSummary.CleanupReason != "部分失败" ||
		len(sync1.ScanFailureSlice()) != 2 || sync1.ScanFailureSlice()[0].Path != "/movies/bad.mkv" || sync1.ScanFailureSlice()[1].Kind != "directory" {
		t.Fatalf("syncs #1 拆列迁移异常：%+v err=%v", sync1, err)
	}
	if err := conn.First(&sync2, 2).Error; err != nil ||
		sync2.ScanSummary == nil || sync2.ScanSummary.SucceededFiles != 12 || sync2.ScanSummary.FailedFiles != 0 || sync2.ScanSummary.CleanupStatus != "completed" ||
		sync2.ScanFailures != nil {
		t.Fatalf("syncs #2 零失败拆列迁移异常：%+v err=%v", sync2, err)
	}
	var rawSync2Failures sql.NullString
	if err := conn.Raw("SELECT scan_failures_json FROM syncs WHERE id = 2").Row().Scan(&rawSync2Failures); err != nil || rawSync2Failures.Valid {
		t.Fatalf("syncs #2 零失败任务 scan_failures_json 应为 SQL NULL：%+v err=%v", rawSync2Failures, err)
	}
	if err := conn.First(&sync3, 3).Error; err != nil || sync3.ScanSummary != nil || sync3.ScanFailures != nil {
		t.Fatalf("syncs #3 NULL 记录拆列迁移异常：%+v err=%v", sync3, err)
	}
	var rawSync3Summary, rawSync3Failures sql.NullString
	if err := conn.Raw("SELECT scan_summary_json, scan_failures_json FROM syncs WHERE id = 3").Row().Scan(&rawSync3Summary, &rawSync3Failures); err != nil || rawSync3Summary.Valid || rawSync3Failures.Valid {
		t.Fatalf("syncs #3 两列均应保持 SQL NULL：summary=%+v failures=%+v err=%v", rawSync3Summary, rawSync3Failures, err)
	}
	if conn.Migrator().HasColumn("media_server_items", "emby_data") {
		t.Fatal("media_server_items 历史退休列 emby_data 未被物理移除")
	}
	if conn.Migrator().HasColumn("scrape_paths", "enable_cron") {
		t.Fatal("scrape_paths 历史退休列 enable_cron 未被物理移除")
	}
	if !conn.Migrator().HasColumn("scrape_paths", "min_video_size_bytes") {
		t.Fatal("scrape_paths 缺少 min_video_size_bytes 列")
	}
	for _, droppedCol := range []string{"min_video_size_mb", "min_video_file_size"} {
		if conn.Migrator().HasColumn("scrape_paths", droppedCol) {
			t.Fatalf("scrape_paths 不应残留 %s 列", droppedCol)
		}
	}
	var rs models.RequestStat
	if err := conn.First(&rs, 1).Error; err != nil || rs.RequestTime != 1700000100000 || rs.Duration != 55 || rs.AccountID != 1 {
		t.Fatalf("request_stats 迁移异常：%+v err=%v", rs, err)
	}

	// 7. Gate A Lock B3：4-provider sync_files 精确去复用
	var sf115, sfBD, sfOL, sfLocal models.SyncFile
	if err := conn.First(&sf115, 1).Error; err != nil ||
		sf115.FileId != "115-fid" || sf115.RemoteObjectId != "115-fid" || sf115.V115PickCode != "115-pick" ||
		sf115.ContentSHA1 != "115-sha1" || sf115.ContentMD5 != "" || sf115.ModifiedAt != 1700000001000 || sf115.RemoteDirPath != "/movies/115" {
		t.Fatalf("115 sync_files 迁移异常：%+v err=%v", sf115, err)
	}
	if err := conn.First(&sfBD, 2).Error; err != nil ||
		sfBD.FileId != "/tv/bd.mkv" || sfBD.RemoteObjectId != "99887766" || sfBD.V115PickCode != "" ||
		sfBD.ContentSHA1 != "" || sfBD.ContentMD5 != "bd-md5-hash" || sfBD.ModifiedAt != 1700000002000 || sfBD.RemoteDirPath != "/tv" {
		t.Fatalf("baidupan sync_files 迁移异常：%+v err=%v", sfBD, err)
	}
	if err := conn.First(&sfOL, 3).Error; err != nil ||
		sfOL.FileId != "/ol/movie.mkv" || sfOL.RemoteObjectId != "ol-obj-1" || sfOL.V115PickCode != "" ||
		sfOL.ContentSHA1 != "ol-sha1-1" || sfOL.ContentMD5 != "ol-md5-1" || sfOL.ModifiedAt != 1700000003000 || sfOL.RemoteDirPath != "/ol" {
		t.Fatalf("openlist sync_files 迁移异常：%+v err=%v", sfOL, err)
	}
	if err := conn.First(&sfLocal, 4).Error; err != nil ||
		sfLocal.FileId != "/local/vid.mkv" || sfLocal.RemoteObjectId != "" || sfLocal.V115PickCode != "" ||
		sfLocal.ContentSHA1 != "" || sfLocal.ContentMD5 != "" || sfLocal.ModifiedAt != 1700000004000 || sfLocal.RemoteDirPath != "/local" {
		t.Fatalf("local sync_files 迁移异常：%+v err=%v", sfLocal, err)
	}

	// 8. directory_upload_rules 解耦与 upload_tasks / strm_generation_tasks 回填
	for _, droppedCol := range []string{"stability_seconds", "stability_check_interval_seconds", "stability_required_count", "rescan_interval_seconds", "min_video_size_mb"} {
		if conn.Migrator().HasColumn("directory_upload_rules", droppedCol) {
			t.Fatalf("directory_upload_rules 死列/旧列 %s 未被物理移除", droppedCol)
		}
	}
	var r1, r2, r3 models.DirectoryUploadRule
	if err := conn.First(&r1, 1).Error; err != nil || !r1.Enabled || r1.SyncPathIDValue() != 1 || r1.SourceType != models.SourceType115 || !r1.StrmEnabled || !r1.RefreshMediaServers || r1.Name == "" || r1.MinVideoSizeBytes != nil {
		t.Fatalf("rule 1 解耦异常：%+v err=%v", r1, err)
	}
	if err := conn.First(&r2, 2).Error; err != nil || r2.Enabled || r2.SyncPathIDValue() != 2 || r2.SourceType != models.SourceTypeBaiduPan {
		t.Fatalf("rule 2（父 sync_path directory_upload_enabled=false）应被置为 enabled=false：%+v err=%v", r2, err)
	}
	if err := conn.First(&r3, 3).Error; err != nil || r3.SyncPathId != nil || r3.SourceType != models.SourceType115 || !r3.Enabled || r3.Name != "standalone" {
		t.Fatalf("rule 3（sync_path_id=0）应归一化为 NULL：%+v err=%v", r3, err)
	}
	var ut1, ut2 models.DbUploadTask
	if err := conn.First(&ut1, 1).Error; err != nil || ut1.DirectoryUploadRuleId == nil || *ut1.DirectoryUploadRuleId != 1 || ut1.RemotePathId != "up-1" || ut1.RemoteTaskId != "" || ut1.Error != "err-u1" || ut1.StartTime != 10000 || ut1.EndTime != 20000 || ut1.LastRetryTime != 15000 {
		t.Fatalf("upload_tasks 1 回填异常：%+v err=%v", ut1, err)
	}
	if !conn.Migrator().HasColumn(&models.DbUploadTask{}, "remote_task_id") {
		t.Fatal("upload_tasks 升级后缺少 remote_task_id 列")
	}
	var dp models.DirectoryUploadProcessedFile
	if err := conn.First(&dp, 1).Error; err != nil || !conn.Migrator().HasColumn(&models.DirectoryUploadProcessedFile{}, "replaced_remote_file_id") || dp.ReplacedRemoteFileId != "" {
		t.Fatalf("directory_upload_processed_files.replaced_remote_file_id 升级异常：%+v err=%v", dp, err)
	}
	if err := conn.First(&ut2, 2).Error; err != nil || ut2.DirectoryUploadRuleId == nil || *ut2.DirectoryUploadRuleId != 1 {
		t.Fatalf("upload_tasks 2 按单规则回填异常：%+v err=%v", ut2, err)
	}
	var dt1 models.DbDownloadTask
	if err := conn.First(&dt1, 1).Error; err != nil || dt1.MediaServerItemId != "item-101" || dt1.Size != 512 || dt1.Error != "dl-err" || dt1.StartTime != 100000 || dt1.EndTime != 110000 || dt1.LastRetryTime != 105000 {
		t.Fatalf("download_tasks 迁移异常：%+v err=%v", dt1, err)
	}
	var sgt models.StrmGenerationTask
	if err := conn.First(&sgt, 1).Error; err != nil || !sgt.RefreshEmby || sgt.LastRetryTime != 222000 || sgt.DirectoryUploadRuleId == nil || *sgt.DirectoryUploadRuleId != 1 {
		t.Fatalf("strm_generation_tasks 迁移异常：%+v err=%v", sgt, err)
	}
	if !conn.Migrator().HasColumn(&models.StrmGenerationTask{}, "local_target_dir") || sgt.LocalTargetDir != "" {
		t.Fatalf("strm_generation_tasks.local_target_dir 迁移异常：hasColumn=%v value=%q", conn.Migrator().HasColumn(&models.StrmGenerationTask{}, "local_target_dir"), sgt.LocalTargetDir)
	}

	// 9. scrape_settings / scrape_paths / media / orphans 清理
	var scSettings models.ScrapeSettings
	if err := conn.First(&scSettings, 1).Error; err != nil || scSettings.AIProtocol != "openai_chat" || scSettings.AIEnableProxy || scSettings.AiTimeoutSeconds != 45 || scSettings.TmdbAccessToken != "tmdb-tok" || scSettings.FanartApiKey != "fanart-key" {
		t.Fatalf("scrape_settings 迁移异常：%+v err=%v", scSettings, err)
	}
	var scp1, scp2, scp3 models.ScrapePath
	if err := conn.First(&scp1, 1).Error; err != nil || !scp1.EnableCron || scp1.MinVideoSizeBytes != 1024*1024*1024 || scp1.LastCronRunAt != expected.scrapeLastUnixMilli || scp1.NextCronRunAt != expected.scrapeNextUnixMilli || scp1.DeletedKeyword != `["ads"]` || scp1.VideoExt != `[".mkv"]` {
		t.Fatalf("scrape_paths 1 迁移异常：enableCron=%v minBytes=%d last=%d next=%d del=%q ext=%q err=%v", scp1.EnableCron, scp1.MinVideoSizeBytes, scp1.LastCronRunAt, scp1.NextCronRunAt, scp1.DeletedKeyword, scp1.VideoExt, err)
	}
	var mediaRow models.Media
	if err := conn.First(&mediaRow, 1).Error; err != nil || mediaRow.RuntimeMinutes != 128 {
		t.Fatalf("media.runtime_minutes 迁移异常：%+v err=%v", mediaRow, err)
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
	if embyCfg.ID != 1 || jfCfg.ID != 2 || !embyCfg.Enabled || !embyCfg.SyncEnabled || !embyCfg.DeleteNetdiskEnabled || !embyCfg.WebhookAuthEnabled || embyCfg.CreatedAt != 100000 || embyCfg.UpdatedAt != 200000 || embyCfg.LastSyncedAt != 1700001000000 {
		t.Fatalf("Emby MediaServerConfig 字段异常：%+v", embyCfg)
	}
	if !jfCfg.Enabled || !jfCfg.SyncEnabled || jfCfg.SyncAllLibraries || !jfCfg.DeleteNetdiskEnabled || jfCfg.CreatedAt != 150000 || jfCfg.UpdatedAt != 250000 || jfCfg.LastSyncedAt != 1700002000000 {
		t.Fatalf("Jellyfin MediaServerConfig 字段异常：%+v", jfCfg)
	}
	if models.EmbyServerConfigIdentity(&jfCfg) != expected.jellyfinNewServerKey || models.EmbyConfigIdentity(&jfCfg) != expected.jellyfinNewConfigKey {
		t.Fatalf("Jellyfin 新身份键不匹配：server=%s config=%s", models.EmbyServerConfigIdentity(&jfCfg), models.EmbyConfigIdentity(&jfCfg))
	}
	proxyOpts, err := embyCfg.GetProxyOptions()
	if err != nil || !proxyOpts.ImagesOriginal || !proxyOpts.InsecureSkipVerify {
		t.Fatalf("Emby proxy_options_json 导入异常：%+v err=%v", proxyOpts, err)
	}
	if strings.Contains(embyCfg.ProxyOptionsJSON, "local_media_root") || strings.Contains(jfCfg.ProxyOptionsJSON, "local_media_root") {
		t.Fatalf("media_server_configs.proxy_options_json 不应包含已移除的 local_media_root：emby=%s jf=%s", embyCfg.ProxyOptionsJSON, jfCfg.ProxyOptionsJSON)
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

	// 11. 全部 7 张 notification_* 表（int64 Unix 毫秒、零值/NULL 归零、sckey -> sc_key、重复规则去重）
	var ch1, ch2, ch3 models.NotificationChannel
	if err := conn.First(&ch1, 1).Error; err != nil || ch1.CreatedAt != expected.notifUnixMilli || ch1.UpdatedAt != expected.notifUnixMilli+7200*1000 {
		t.Fatalf("notification_channels 1 时间转换异常：%+v err=%v", ch1, err)
	}
	if err := conn.First(&ch2, 2).Error; err != nil || ch2.CreatedAt != expected.notifUnixMilli || ch2.UpdatedAt != 0 {
		t.Fatalf("notification_channels 2 零值时间未归一化为 0：%+v err=%v", ch2, err)
	}
	if err := conn.First(&ch3, 3).Error; err != nil || ch3.CreatedAt != expected.notifUnixMilli || ch3.UpdatedAt != 0 {
		t.Fatalf("notification_channels 3 NULL 时间未归一化为 0：%+v err=%v", ch3, err)
	}
	var scCfg models.ServerChanChannelConfig
	if err := conn.First(&scCfg, 1).Error; err != nil || scCfg.SCKEY != "SCT-SECRET-KEY" || scCfg.CreatedAt != expected.notifUnixMilli {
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
	requiredIndexes := []string{models.AccountNameUniqueIndexName, models.AccountUserIDUniqueIndexName, models.ActiveDownloadTaskUniqueIndexName, models.ActiveUploadTaskUniqueIndexName, uploadTaskPendingSourceCleanupIndexName, directoryUploadProcessedTaskRuleIndexName, strmGenerationQueueIndexName, strmGenerationActivePathNameIndexName, syncFileSiblingPathIndexName,
		syncFileDirectoryNameIndexName,
		syncFileDirectoryPickCodeIndexName,
		syncFileDirectoryRemoteObjectIndexName,
		"idx_strm_webhook_requests_idem_hash",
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
	if len(freshTables) != 54 {
		t.Fatalf("全新 v75 表数量 = %d，期望 54；表列表：%v", len(freshTables), freshTables)
	}
	assertV75KeyIndexesSQLite(t, freshConn)

	// 2. 完整 54 表 v74 库升级到 v75
	upgradedConn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "upgraded.db"))
	db.Db = upgradedConn
	createCompleteV74Schema(t, upgradedConn)
	if err := upgradedConn.Create(&v74Settings{V74BaseModel: V74BaseModel{ID: 1}}).Error; err != nil {
		t.Fatal(err)
	}
	if err := upgradedConn.Create(&v74ScrapeSettings{V74BaseModel: V74BaseModel{ID: 1}}).Error; err != nil {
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
		freshSettings.LogMaxSizeBytes != upgradedSettings.LogMaxSizeBytes ||
		freshSettings.LogMaxBackups != upgradedSettings.LogMaxBackups ||
		freshSettings.LogMaxAgeDays != upgradedSettings.LogMaxAgeDays ||
		freshSettings.BaiduPanApiQPS != upgradedSettings.BaiduPanApiQPS ||
		freshSettings.UploadRapidWaitTimeoutSeconds != upgradedSettings.UploadRapidWaitTimeoutSeconds ||
		freshSettings.UploadRapidWaitIntervalSeconds != upgradedSettings.UploadRapidWaitIntervalSeconds ||
		freshSettings.UploadRapidWaitMaxIntervalSeconds != upgradedSettings.UploadRapidWaitMaxIntervalSeconds ||
		freshSettings.UploadRapidWaitMaxAttempts != upgradedSettings.UploadRapidWaitMaxAttempts ||
		freshSettings.TrustedProxiesJSON != upgradedSettings.TrustedProxiesJSON ||
		freshSettings.AutoCheckUpdate != upgradedSettings.AutoCheckUpdate ||
		freshSettings.AutoUpdate != upgradedSettings.AutoUpdate ||
		freshSettings.UpdateCheckCron != upgradedSettings.UpdateCheckCron {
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
		V74BaseModel:     V74BaseModel{ID: 1},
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
		if err := conn.Create(&v74Settings{V74BaseModel: V74BaseModel{ID: 1}}).Error; err != nil {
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
		if err := conn.Create(&v74Settings{V74BaseModel: V74BaseModel{ID: 1}}).Error; err != nil {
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
		if err := conn.Create(&v74Settings{V74BaseModel: V74BaseModel{ID: 1}}).Error; err != nil {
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
	if err := conn.Create(&v74Account{V74BaseModel: V74BaseModel{ID: 1}, Name: "keep-me", SourceType: models.SourceType115, UserId: "u-keep", Token: "t-keep"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74Settings{V74BaseModel: V74BaseModel{ID: 1}, MinVideoSize: 104857600}).Error; err != nil {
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
	conn := openDurableUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "rollback.db"))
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

func TestMigratorRestoreSchemaCreatesAll54TablesAndV75IndexesSQLite(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "restore.db"))
	if err := CreateRestoreSchema(conn, models.AllTables); err != nil {
		t.Fatalf("CreateRestoreSchema 失败：%v", err)
	}
	if err := EnsureRestoreIndexes(conn, models.AllTables); err != nil {
		t.Fatalf("EnsureRestoreIndexes 失败：%v", err)
	}
	tables, _ := collectSQLiteSchemaSnapshot(t, conn)
	if len(tables) != 54 {
		t.Fatalf("CreateRestoreSchema 表数量 = %d，期望 54；表清单：%v", len(tables), tables)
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
			if err := conn.Create(&v74Settings{V74BaseModel: V74BaseModel{ID: 1}}).Error; err != nil {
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
			if st.LogLevel != "debug" || st.LogMaxSizeBytes != 30*1024*1024 || st.LogMaxBackups != 8 || st.LogMaxAgeDays != 12 ||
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
	if err := conn.Create(&v74Settings{V74BaseModel: V74BaseModel{ID: 1}}).Error; err != nil {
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
	if st.LogLevel != "warn" || st.LogMaxSizeBytes != 22*1024*1024 || st.LogMaxBackups != 7 || st.LogMaxAgeDays != 10 ||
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
	if err := conn.Create(&v74Settings{V74BaseModel: V74BaseModel{ID: 1}}).Error; err != nil {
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
	wantCreatedMs := baseTime.UnixMilli()
	wantRule1Ms := baseTime.Add(900 * time.Millisecond).UnixMilli()
	wantRule4Ms := baseTime.Add(500 * time.Millisecond).UnixMilli()
	if rules[0].ID != 1 || rules[0].EventType != "strm_sync_finish" || rules[0].IsEnabled || rules[0].CreatedAt != wantCreatedMs || rules[0].UpdatedAt != wantRule1Ms {
		t.Fatalf("同秒内 .900 应胜过 .100 保留 id=1 并转为 Unix 毫秒落库，实际：%+v (wantUpdatedMs=%d)", rules[0], wantRule1Ms)
	}
	if rules[1].ID != 4 || rules[1].EventType != "media_scraped" || !rules[1].IsEnabled || rules[1].CreatedAt != wantCreatedMs || rules[1].UpdatedAt != wantRule4Ms {
		t.Fatalf("纳秒完全相同时应保留最大 id=4 并转为 Unix 毫秒落库，实际：%+v (wantUpdatedMs=%d)", rules[1], wantRule4Ms)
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
	if err := conn.Create(&v74Settings{V74BaseModel: V74BaseModel{ID: 1}}).Error; err != nil {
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
			{V74BaseModel: V74BaseModel{ID: 1}, SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie, MinVideoFileSize: 512, EnableCron: false, CronEnabled: 1},
			{V74BaseModel: V74BaseModel{ID: 2}, SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie, MinVideoFileSize: 256, EnableCron: true, CronEnabled: 0},
			{V74BaseModel: V74BaseModel{ID: 3}, SourceType: models.SourceTypeLocal, MediaType: models.MediaTypeMovie, EnableCron: false, CronEnabled: 1},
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
		if got[0].EnableCron || got[0].MinVideoSizeBytes != 512*1024*1024 {
			t.Fatalf("row 1 (enable_cron=0, cron_enabled=1) 迁移异常：enableCron=%v minBytes=%d", got[0].EnableCron, got[0].MinVideoSizeBytes)
		}
		if !got[1].EnableCron || got[1].MinVideoSizeBytes != 256*1024*1024 {
			t.Fatalf("row 2 (enable_cron=1, cron_enabled=0) 迁移异常：enableCron=%v minBytes=%d", got[1].EnableCron, got[1].MinVideoSizeBytes)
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
		if len(got) != 2 || !got[0].EnableCron || got[0].MinVideoSizeBytes != 128*1024*1024 || got[1].EnableCron || got[1].MinVideoSizeBytes != 64*1024*1024 {
			t.Fatalf("缺失 enable_cron 列回退异常：%+v", got)
		}
	})
}

func testV74ToV75UnitsSizesDeadColsAndSignatures(t *testing.T, newConn func(t *testing.T, suffix string) *gorm.DB) {
	t.Helper()

	t.Run("full_units_sizes_dead_cols_and_local_signature", func(t *testing.T) {
		_, configDir := setupIsolatedUpgradeEnv(t)
		legacyYAML := "httpHost: \":12333\"\nlog:\n  level: info\n  maxSizeMB: 32\n  maxBackups: 5\n  maxAgeDays: 10\n"
		if err := os.WriteFile(filepath.Join(configDir, helpers.ConfigFileName), []byte(legacyYAML), 0o600); err != nil {
			t.Fatal(err)
		}

		conn := newConn(t, "units_full")
		db.Db = conn
		createCompleteV74Schema(t, conn)

		// 在 directory_upload_rules 补充旧版可选 min_video_size_mb 列以覆盖 NULL / -1 / 正值 / 0 转换与物理删除。
		if err := conn.Exec("ALTER TABLE directory_upload_rules ADD COLUMN min_video_size_mb BIGINT").Error; err != nil {
			t.Fatal(err)
		}

		const v74Sec int64 = 1700000100
		if err := conn.Create(&v74Account{
			V74BaseModel:      V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec + 1},
			Name:              "acc-units",
			SourceType:        models.SourceType115,
			UserId:            "uid-units",
			TokenExpiriesTime: 1800000123,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&v74Settings{
			V74BaseModel:       V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec + 1},
			OpenlistRetryDelay: 45,
			MinVideoSize:       104857600, // 历史字节值原样保留
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&v74BackupRecord{
			V74BaseModel:     V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec + 1},
			TaskID:           7,
			Status:           "completed",
			FilePath:         "/unit.zip",
			DatabaseSize:     8192,
			BackupDuration:   23,
			CompressionRatio: 0.42,
			IsCompressed:     1,
			CompletedAt:      1700000950,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&v74RequestStat{
			V74BaseModel: V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec + 1},
			RequestTime:  1700000900,
			URL:          "/api/units",
			Method:       "POST",
			Duration:     88, // 原本即为毫秒，绝不可放大
			AccountID:    1,
		}).Error; err != nil {
			t.Fatal(err)
		}

		if err := conn.Create(&[]v74SyncPath{
			{V74BaseModel: V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec}, BaseCid: "cid-u1", LocalPath: "/strm/u1", RemotePath: "/u1", SourceType: models.SourceType115, AccountId: 1, MinVideoSize: -1, LastSyncAt: 1700000501, DirectoryUploadEnabled: true},
			{V74BaseModel: V74BaseModel{ID: 2, CreatedAt: v74Sec, UpdatedAt: v74Sec}, BaseCid: "cid-u2", LocalPath: "/strm/u2", RemotePath: "/u2", SourceType: models.SourceType115, AccountId: 1, MinVideoSize: 128, LastSyncAt: 1700000502, DirectoryUploadEnabled: true},
			{V74BaseModel: V74BaseModel{ID: 3, CreatedAt: v74Sec, UpdatedAt: v74Sec}, BaseCid: "cid-u3", LocalPath: "/strm/u3", RemotePath: "/u3", SourceType: models.SourceType115, AccountId: 1, MinVideoSize: 0, DirectoryUploadEnabled: true},
		}).Error; err != nil {
			t.Fatal(err)
		}

		// syncs：row 1 ledger_finished_at=NULL 保留，row 2 非空 * 1000；*_duration_ms 不放大。
		ledgerDoneSec := int64(1700000777)
		netDur, localDur, genDur, totalDur := int64(550), int64(320), int64(180), int64(1050)
		if err := conn.Create(&[]v74Sync{
			{
				V74BaseModel: V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec},
				SyncPathId:   1, FinishAt: 1700000700, LedgerFinishedAt: nil,
				NetFileDurationMs: &netDur, LocalFileDurationMs: &localDur, GenerationDurationMs: &genDur, TotalDurationMs: &totalDur,
			},
			{
				V74BaseModel: V74BaseModel{ID: 2, CreatedAt: v74Sec, UpdatedAt: v74Sec},
				SyncPathId:   1, FinishAt: 1700000750, LedgerFinishedAt: &ledgerDoneSec,
				NetFileDurationMs: &netDur, LocalFileDurationMs: &localDur, GenerationDurationMs: &genDur, TotalDurationMs: &totalDur,
			},
		}).Error; err != nil {
			t.Fatal(err)
		}

		// directory_upload_rules：NULL / -1 -> NULL，64 -> 64 MiB，0 -> 0；4 个死列物理删除。
		if err := conn.Create(&[]v74DirectoryUploadRule{
			{V74BaseModel: V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec}, SyncPathId: 1, AccountId: 1, Enabled: true, MonitorPath: "/watch/r1", RemoteRootPath: "/u1/r1", StabilitySeconds: 15, StabilityCheckIntervalSeconds: 2, StabilityRequiredCount: 3, RescanIntervalSeconds: 30},
			{V74BaseModel: V74BaseModel{ID: 2, CreatedAt: v74Sec, UpdatedAt: v74Sec}, SyncPathId: 1, AccountId: 1, Enabled: true, MonitorPath: "/watch/r2", RemoteRootPath: "/u1/r2"},
			{V74BaseModel: V74BaseModel{ID: 3, CreatedAt: v74Sec, UpdatedAt: v74Sec}, SyncPathId: 1, AccountId: 1, Enabled: true, MonitorPath: "/watch/r3", RemoteRootPath: "/u1/r3"},
			{V74BaseModel: V74BaseModel{ID: 4, CreatedAt: v74Sec, UpdatedAt: v74Sec}, SyncPathId: 1, AccountId: 1, Enabled: true, MonitorPath: "/watch/r4", RemoteRootPath: "/u1/r4"},
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Exec("UPDATE directory_upload_rules SET min_video_size_mb = NULL WHERE id = 1").Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Exec("UPDATE directory_upload_rules SET min_video_size_mb = -1 WHERE id = 2").Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Exec("UPDATE directory_upload_rules SET min_video_size_mb = 64 WHERE id = 3").Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Exec("UPDATE directory_upload_rules SET min_video_size_mb = 0 WHERE id = 4").Error; err != nil {
			t.Fatal(err)
		}

		// upload_tasks：local_mtime_ns 纳秒指纹不被放大；其余秒级时间 * 1000。
		const mtimeNs int64 = 1700000800987654321
		if err := conn.Create(&v74DbUploadTask{
			V74BaseModel:    V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec},
			AccountId:       1,
			SyncPathId:      1,
			SourceType:      models.SourceType115,
			Source:          models.UploadSourceDirectoryMonitor,
			LocalFullPath:   "/watch/r1/a.mkv",
			RemoteFullPath:  "/u1/r1/a.mkv",
			FileName:        "a.mkv",
			Status:          models.UploadStatusUploading,
			LocalMtime:      1700000800,
			LocalMtimeNs:    mtimeNs,
			RapidWaitUntil:  1700000810,
			StartTime:       1700000820,
			EndTime:         1700000830,
			LastRetryTime:   1700000840,
			SourceDeletedAt: 1700000850,
		}).Error; err != nil {
			t.Fatal(err)
		}

		// upload_sessions：local_signature 中的旧秒级 local_mtime 同步升级为毫秒。
		if err := conn.Create(&models.UploadSession{
			BaseModel:       models.BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec},
			UploadTaskId:    1,
			AccountId:       1,
			FileSize:        4096,
			LocalMtime:      1700000800,
			FileSha1:        "sha1hex",
			Preid:           "pre123",
			LocalSignature:  "4096:1700000800:sha1hex:pre123",
			UploadId:        "sess-sig-1",
			LastInitAt:      1700000801,
			LastResumeAt:    1700000802,
			RapidWaitUntil:  1700000803,
			LastProgressAt:  1700000804,
			UploadStartedAt: 1700000805,
			CompletedAt:     1700000806,
			CompletedMtime:  1700000807,
		}).Error; err != nil {
			t.Fatal(err)
		}

		// scrape_paths & media：min_video_file_size 换算字节，runtime 保持分钟不放大。
		if err := conn.Create(&[]v74ScrapePath{
			{V74BaseModel: V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec}, AccountId: 1, SourceType: models.SourceType115, MediaType: models.MediaTypeMovie, MinVideoFileSize: 200},
			{V74BaseModel: V74BaseModel{ID: 2, CreatedAt: v74Sec, UpdatedAt: v74Sec}, AccountId: 1, SourceType: models.SourceType115, MediaType: models.MediaTypeMovie, MinVideoFileSize: 0},
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&v74Media{
			V74BaseModel: V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec},
			ScrapePathId: 1,
			MediaType:    models.MediaTypeMovie,
			Name:         "RuntimeMovie",
			Runtime:      142,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&v74ScrapeMediaFile{
			V74BaseModel:  V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec},
			ScrapePathId:  1,
			MediaId:       1,
			VideoFilename: "runtime.mkv",
			ScanTime:      1700000601,
			ScrapeTime:    1700000602,
			RenameTime:    1700000603,
			ReScrapeTime:  1700000604,
		}).Error; err != nil {
			t.Fatal(err)
		}

		// notification_*：同时覆盖 RFC3339（含亚秒毫秒）与整数秒转换路径。
		notifRFC3339 := time.Date(2026, 5, 20, 8, 0, 5, 345*int(time.Millisecond), time.UTC)
		if err := conn.Create(&[]v74NotificationChannel{
			{ID: 1, ChannelType: "telegram", ChannelName: "RFC3339", IsEnabled: true, CreatedAt: notifRFC3339, UpdatedAt: notifRFC3339.Add(500 * time.Millisecond)},
			{ID: 2, ChannelType: "meow", ChannelName: "IntSec", IsEnabled: true, CreatedAt: notifRFC3339, UpdatedAt: notifRFC3339},
		}).Error; err != nil {
			t.Fatal(err)
		}
		if conn.Dialector.Name() == "postgres" {
			if err := conn.Exec(`DROP TABLE meo_w_channel_configs`).Error; err != nil {
				t.Fatal(err)
			}
			if err := conn.Exec(`CREATE TABLE meo_w_channel_configs (
				id BIGSERIAL PRIMARY KEY,
				channel_id BIGINT,
				nickname TEXT,
				endpoint TEXT DEFAULT 'http://api.chuckfang.com',
				created_at BIGINT,
				updated_at BIGINT
			)`).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := conn.Exec(
			"INSERT INTO meo_w_channel_configs (id, channel_id, nickname, endpoint, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
			1, 2, "int-sec-meow", "http://api.chuckfang.com", int64(1700000123), int64(1700000456),
		).Error; err != nil {
			t.Fatal(err)
		}

		if err := Migrate(); err != nil {
			t.Fatalf("v74 -> v75 升级失败：%v", err)
		}

		// 1. 断言 syncs.ledger_finished_at NULL 保留与非空 * 1000，且 *_duration_ms 不放大。
		var sync1, sync2 models.Sync
		if err := conn.First(&sync1, 1).Error; err != nil {
			t.Fatal(err)
		}
		var rawNullLedger sql.NullInt64
		if err := conn.Raw("SELECT ledger_finished_at FROM syncs WHERE id = 1").Row().Scan(&rawNullLedger); err != nil || rawNullLedger.Valid {
			t.Fatalf("syncs #1 ledger_finished_at 应保持 SQL NULL：%+v err=%v", rawNullLedger, err)
		}
		if sync1.LedgerFinishedAt != nil || sync1.FinishAt != 1700000700000 ||
			sync1.NetFileDurationMs == nil || *sync1.NetFileDurationMs != netDur ||
			sync1.LocalFileDurationMs == nil || *sync1.LocalFileDurationMs != localDur ||
			sync1.GenerationDurationMs == nil || *sync1.GenerationDurationMs != genDur ||
			sync1.TotalDurationMs == nil || *sync1.TotalDurationMs != totalDur {
			t.Fatalf("syncs #1 升级异常：%+v", sync1)
		}
		if err := conn.First(&sync2, 2).Error; err != nil {
			t.Fatal(err)
		}
		if sync2.LedgerFinishedAt == nil || *sync2.LedgerFinishedAt != ledgerDoneSec*1000 || sync2.FinishAt != 1700000750000 {
			t.Fatalf("syncs #2 ledger_finished_at 未升级为毫秒：%+v", sync2)
		}

		// 2. 断言 upload_tasks.local_mtime_ns 不放大，且同秒亚秒毫秒精确恢复，其余时间戳 * 1000。
		var ut models.DbUploadTask
		if err := conn.First(&ut, 1).Error; err != nil {
			t.Fatal(err)
		}
		if ut.LocalMtime != 1700000800987 || ut.LocalMtimeNs != mtimeNs ||
			ut.RapidWaitUntil != 1700000810000 || ut.StartTime != 1700000820000 ||
			ut.EndTime != 1700000830000 || ut.LastRetryTime != 1700000840000 || ut.SourceDeletedAt != 1700000850000 {
			t.Fatalf("upload_tasks 时间戳/纳秒指纹升级异常：%+v", ut)
		}

		// 3. 断言 upload_sessions.local_signature 与同秒亚秒毫秒列同步升级。
		var sess models.UploadSession
		if err := conn.First(&sess, 1).Error; err != nil {
			t.Fatal(err)
		}
		wantSig := "4096:1700000800987:sha1hex:pre123"
		if sess.LocalSignature != wantSig || sess.LocalMtime != 1700000800987 ||
			sess.LastInitAt != 1700000801000 || sess.LastResumeAt != 1700000802000 ||
			sess.RapidWaitUntil != 1700000803000 || sess.LastProgressAt != 1700000804000 ||
			sess.UploadStartedAt != 1700000805000 || sess.CompletedAt != 1700000806000 || sess.CompletedMtime != 1700000807000 {
			t.Fatalf("upload_sessions 签名或毫秒时间戳升级异常：%+v", sess)
		}

		// 4. 断言 request_stats / backup_records / media。
		var rs models.RequestStat
		if err := conn.First(&rs, 1).Error; err != nil || rs.RequestTime != 1700000900000 || rs.Duration != 88 {
			t.Fatalf("request_stats 升级异常：%+v err=%v", rs, err)
		}
		var br models.BackupRecord
		if err := conn.First(&br, 1).Error; err != nil || br.DurationMs != 23000 || br.CompletedAt != 1700000950000 {
			t.Fatalf("backup_records 升级异常：%+v err=%v", br, err)
		}
		var mediaRow models.Media
		if err := conn.First(&mediaRow, 1).Error; err != nil || mediaRow.RuntimeMinutes != 142 {
			t.Fatalf("media.runtime_minutes 升级异常：%+v err=%v", mediaRow, err)
		}

		// 5. 断言 notification_* RFC3339 与整数秒转换。
		var ch models.NotificationChannel
		if err := conn.First(&ch, 1).Error; err != nil || ch.CreatedAt != notifRFC3339.UnixMilli() || ch.UpdatedAt != notifRFC3339.Add(500*time.Millisecond).UnixMilli() {
			t.Fatalf("notification_channels RFC3339 转毫秒异常：%+v err=%v", ch, err)
		}
		var meow models.MeoWChannelConfig
		if err := conn.First(&meow, 1).Error; err != nil || meow.CreatedAt != 1700000123000 || meow.UpdatedAt != 1700000456000 {
			t.Fatalf("meo_w_channel_configs 整数秒转毫秒异常：%+v err=%v", meow, err)
		}

		// 6. 断言 5 处大小阈值与 8 个死列物理删除。
		var st models.Settings
		if err := conn.First(&st, 1).Error; err != nil || st.MinVideoSizeBytes != 104857600 || st.LogMaxSizeBytes != 32*1024*1024 || st.OpenlistRetryDelaySeconds != 45 {
			t.Fatalf("settings 阈值升级异常：%+v err=%v", st, err)
		}
		var sps []models.SyncPath
		if err := conn.Order("id ASC").Find(&sps).Error; err != nil || len(sps) != 3 ||
			sps[0].MinVideoSizeBytes != -1 || sps[1].MinVideoSizeBytes != 128*1024*1024 || sps[2].MinVideoSizeBytes != 0 {
			t.Fatalf("sync_paths 阈值升级异常：%+v err=%v", sps, err)
		}
		var rules []models.DirectoryUploadRule
		if err := conn.Order("id ASC").Find(&rules).Error; err != nil || len(rules) != 4 ||
			rules[0].MinVideoSizeBytes != nil || rules[1].MinVideoSizeBytes != nil ||
			rules[2].MinVideoSizeBytes == nil || *rules[2].MinVideoSizeBytes != 64*1024*1024 ||
			rules[3].MinVideoSizeBytes == nil || *rules[3].MinVideoSizeBytes != 0 {
			t.Fatalf("directory_upload_rules 阈值升级异常：%+v err=%v", rules, err)
		}
		for _, nullRuleID := range []uint{1, 2} {
			var raw sql.NullInt64
			if err := conn.Raw("SELECT min_video_size_bytes FROM directory_upload_rules WHERE id = ?", nullRuleID).Row().Scan(&raw); err != nil || raw.Valid {
				t.Fatalf("directory_upload_rules #%d min_video_size_bytes 应为 SQL NULL：%+v err=%v", nullRuleID, raw, err)
			}
		}
		var scPaths []models.ScrapePath
		if err := conn.Order("id ASC").Find(&scPaths).Error; err != nil || len(scPaths) != 2 ||
			scPaths[0].MinVideoSizeBytes != 200*1024*1024 || scPaths[1].MinVideoSizeBytes != 0 {
			t.Fatalf("scrape_paths 阈值升级异常：%+v err=%v", scPaths, err)
		}
		for _, col := range []string{"task_id", "is_compressed", "compressed", "database_size", "compression_ratio"} {
			if conn.Migrator().HasColumn("backup_records", col) {
				t.Fatalf("backup_records 死列 %s 未被物理移除", col)
			}
		}
		for _, col := range []string{"stability_seconds", "stability_check_interval_seconds", "stability_required_count", "rescan_interval_seconds", "min_video_size_mb"} {
			if conn.Migrator().HasColumn("directory_upload_rules", col) {
				t.Fatalf("directory_upload_rules 死列/旧列 %s 未被物理移除", col)
			}
		}
	})

	t.Run("settings_positive_mib_converts_to_bytes", func(t *testing.T) {
		setupIsolatedUpgradeEnv(t)
		conn := newConn(t, "units_settings_mib")
		db.Db = conn
		createCompleteV74Schema(t, conn)
		if err := conn.Create(&v74Settings{V74BaseModel: V74BaseModel{ID: 1}, MinVideoSize: 75}).Error; err != nil {
			t.Fatal(err)
		}
		if err := Migrate(); err != nil {
			t.Fatalf("升级失败：%v", err)
		}
		var st models.Settings
		if err := conn.First(&st, 1).Error; err != nil || st.MinVideoSizeBytes != 75*1024*1024 {
			t.Fatalf("settings.min_video_size=75 MiB 应转为 78643200 字节：%+v err=%v", st, err)
		}
	})
}

func TestMigratorV74ToV75UnitsSizesDeadColsAndSignaturesSQLite(t *testing.T) {
	testV74ToV75UnitsSizesDeadColsAndSignatures(t, func(t *testing.T, suffix string) *gorm.DB {
		return openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "v75_"+suffix+".db"))
	})
}

func testV74ToV75OverflowRollbackAtomicity(t *testing.T, newConn func(t *testing.T, suffix string) *gorm.DB) {
	t.Helper()

	const (
		anchorCreatedSec int64 = 1700000111
		posOverflowSec   int64 = 9223372036854776
		negOverflowSec   int64 = -9223372036854776
		overflowMiB      int64 = 8796093022208
	)

	cases := []struct {
		name string
		seed func(t *testing.T, conn *gorm.DB)
	}{
		{
			name: "timestamp_positive_overflow",
			seed: func(t *testing.T, conn *gorm.DB) {
				if err := conn.Create(&v74SyncFile{
					V74BaseModel: V74BaseModel{ID: 1, CreatedAt: anchorCreatedSec, UpdatedAt: anchorCreatedSec},
					SourceType:   models.SourceType115,
					AccountId:    1,
					SyncPathId:   1,
					FileId:       "overflow-pos",
					MTime:        posOverflowSec,
				}).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "timestamp_negative_overflow",
			seed: func(t *testing.T, conn *gorm.DB) {
				if err := conn.Create(&v74Sync{
					V74BaseModel: V74BaseModel{ID: 1, CreatedAt: anchorCreatedSec, UpdatedAt: anchorCreatedSec},
					SyncPathId:   1,
					FinishAt:     negOverflowSec,
				}).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "settings_size_overflow",
			seed: func(t *testing.T, conn *gorm.DB) {
				if err := conn.Exec("UPDATE settings SET min_video_size = ? WHERE id = 1", overflowMiB).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "sync_paths_size_overflow",
			seed: func(t *testing.T, conn *gorm.DB) {
				if err := conn.Create(&v74SyncPath{
					V74BaseModel: V74BaseModel{ID: 1, CreatedAt: anchorCreatedSec, UpdatedAt: anchorCreatedSec},
					BaseCid:      "cid-overflow",
					SourceType:   models.SourceType115,
					AccountId:    1,
					MinVideoSize: overflowMiB,
				}).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "scrape_paths_size_overflow",
			seed: func(t *testing.T, conn *gorm.DB) {
				if err := conn.Create(&v74ScrapePath{
					V74BaseModel:     V74BaseModel{ID: 1, CreatedAt: anchorCreatedSec, UpdatedAt: anchorCreatedSec},
					AccountId:        1,
					SourceType:       models.SourceType115,
					MediaType:        models.MediaTypeMovie,
					MinVideoFileSize: overflowMiB,
				}).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "directory_upload_rules_size_overflow",
			seed: func(t *testing.T, conn *gorm.DB) {
				if err := conn.Exec("ALTER TABLE directory_upload_rules ADD COLUMN min_video_size_mb BIGINT").Error; err != nil {
					t.Fatal(err)
				}
				if err := conn.Create(&v74DirectoryUploadRule{
					V74BaseModel: V74BaseModel{ID: 1, CreatedAt: anchorCreatedSec, UpdatedAt: anchorCreatedSec},
					AccountId:    1,
					MonitorPath:  "/watch/overflow",
				}).Error; err != nil {
					t.Fatal(err)
				}
				if err := conn.Exec("UPDATE directory_upload_rules SET min_video_size_mb = ? WHERE id = 1", overflowMiB).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupIsolatedUpgradeEnv(t)
			conn := newConn(t, "ovf_"+tc.name)
			db.Db = conn
			createCompleteV74Schema(t, conn)
			if err := conn.Create(&v74Account{
				V74BaseModel: V74BaseModel{ID: 1, CreatedAt: anchorCreatedSec, UpdatedAt: anchorCreatedSec},
				Name:         "anchor-acc",
				SourceType:   models.SourceType115,
				UserId:       "anchor-uid",
			}).Error; err != nil {
				t.Fatal(err)
			}
			if err := conn.Create(&v74Settings{
				V74BaseModel: V74BaseModel{ID: 1, CreatedAt: anchorCreatedSec, UpdatedAt: anchorCreatedSec},
				MinVideoSize: 104857600,
			}).Error; err != nil {
				t.Fatal(err)
			}
			tc.seed(t, conn)

			err := Migrate()
			if err == nil {
				t.Fatalf("场景 %s 应触发溢出校验错误并回滚", tc.name)
			}

			rec, readErr := readMigrationRecord(conn)
			if readErr != nil || rec.SchemaVersion != 74 {
				t.Fatalf("溢出回滚后 migrator 应保持 74：%+v err=%v", rec, readErr)
			}
			if !conn.Migrator().HasTable("account") || conn.Migrator().HasTable("accounts") {
				t.Fatalf("溢出回滚后表名状态异常：has(account)=%v has(accounts)=%v", conn.Migrator().HasTable("account"), conn.Migrator().HasTable("accounts"))
			}
			var anchor struct {
				Name      string `gorm:"column:name"`
				CreatedAt int64  `gorm:"column:created_at"`
			}
			if err := conn.Raw("SELECT name, created_at FROM account WHERE id = 1").Scan(&anchor).Error; err != nil || anchor.Name != "anchor-acc" || anchor.CreatedAt != anchorCreatedSec {
				t.Fatalf("溢出回滚后旧表数据受损：%+v err=%v", anchor, err)
			}
		})
	}
}

func TestMigratorV74ToV75OverflowRollbackAtomicitySQLite(t *testing.T) {
	testV74ToV75OverflowRollbackAtomicity(t, func(t *testing.T, suffix string) *gorm.DB {
		return openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), suffix+".db"))
	})
}

func testV74ToV75EmbyFrozenEvidenceAndIdentityClosure(t *testing.T, conn *gorm.DB) {
	t.Helper()
	db.Db = conn
	createCompleteV74Schema(t, conn)

	const (
		accCreatedSec    int64 = 1700000100
		accUpdatedSec    int64 = 1700000101
		rootCreatedSec   int64 = 1700000200
		rootUpdatedSec   int64 = 1700000201
		rootEvCreatedSec int64 = 1700000250
		rootEvObsSec     int64 = 1700000260
		videoCreatedSec  int64 = 1700000300
		videoMtimeSec    int64 = 1700000310
		nfoCreatedSec    int64 = 1700000320
		nfoMtimeSec      int64 = 1700000330
		posterCreatedSec int64 = 1700000340
		posterMtimeSec   int64 = 1700000350
		dirCreatedSec    int64 = 1700000290
		dirMtimeSec      int64 = 1700000295
		itemCreatedSec   int64 = 1700000400
		evCreatedSec     int64 = 1700000410
		evUpdatedSec     int64 = 1700000411
		linkCreatedSec   int64 = 1700000420
		linkUpdatedSec   int64 = 1700000421
		bigIntPrecision  int64 = 9007199254740993
	)

	if err := conn.Create(&v74Settings{V74BaseModel: V74BaseModel{ID: 1, CreatedAt: accCreatedSec, UpdatedAt: accUpdatedSec}}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&v74Account{
		V74BaseModel: V74BaseModel{ID: 1, CreatedAt: accCreatedSec, UpdatedAt: accUpdatedSec},
		Name:         "115-emby",
		SourceType:   models.SourceType115,
		UserId:       "uid-115-emby",
		Token:        "tok-emby",
	}).Error; err != nil {
		t.Fatal(err)
	}
	oldAcc := models.Account{
		BaseModel:  models.BaseModel{ID: 1, CreatedAt: accCreatedSec, UpdatedAt: accUpdatedSec},
		SourceType: models.SourceType115,
		UserId:     "uid-115-emby",
	}
	oldAccIdentity := models.EmbyAccountIdentity(oldAcc)

	// 带歧义分隔符的 115 root_paths_str，确保迁移必须调用 SyncPath.AfterFind 还原 RootLocalPath。
	rootParts := []cloudtypes.PathSegment{
		{FileId: "0", Name: "根目录"},
		{FileId: "cid-ambig", Name: "4K/Movies"},
	}
	oldRoot := models.SyncPath{
		BaseModel:  models.BaseModel{ID: 1, CreatedAt: rootCreatedSec, UpdatedAt: rootUpdatedSec},
		SourceType: models.SourceType115,
		AccountId:  1,
		BaseCid:    "cid-ambig",
		LocalPath:  "/strm/root1",
		RemotePath: models.Raw115RootPath(rootParts),
	}
	if err := oldRoot.Set115RootPaths(rootParts); err != nil {
		t.Fatal(err)
	}
	if oldRoot.RootPathsStr == "" || oldRoot.RootLocalPath == "" {
		t.Fatalf("测试前置失败：115 歧义目录未生成 root_paths_str/RootLocalPath：%+v", oldRoot)
	}
	if oldRoot.GetFullLocalPath() == filepath.Join(oldRoot.LocalPath, helpers.Local115Path(oldRoot.RemotePath)) {
		t.Fatal("测试前置失败：歧义 115 根路径应与默认路径不同以验证 AfterFind 生效")
	}
	oldAutoRootIdentity := models.EmbyAutoRootIdentity(oldRoot, oldAccIdentity)

	if err := conn.Create(&v74SyncPath{
		V74BaseModel: V74BaseModel{ID: 1, CreatedAt: rootCreatedSec, UpdatedAt: rootUpdatedSec},
		SourceType:   models.SourceType115,
		AccountId:    1,
		BaseCid:      oldRoot.BaseCid,
		LocalPath:    oldRoot.LocalPath,
		RemotePath:   oldRoot.RemotePath,
		RootPathsStr: oldRoot.RootPathsStr,
	}).Error; err != nil {
		t.Fatal(err)
	}

	fullLocalRoot := oldRoot.GetFullLocalPath()
	videoLocalPath := filepath.Join(fullLocalRoot, "Feature", "movie.strm")
	nfoLocalPath := filepath.Join(fullLocalRoot, "Feature", "movie.nfo")
	posterLocalPath := filepath.Join(fullLocalRoot, "Feature", "poster.jpg")
	dirLocalPath := filepath.Join(fullLocalRoot, "Feature")
	remoteFeatureDir := oldRoot.RemotePath + "/Feature"

	if err := conn.Create(&[]v74SyncFile{
		{
			V74BaseModel:  V74BaseModel{ID: 1, CreatedAt: videoCreatedSec, UpdatedAt: videoCreatedSec},
			SourceType:    models.SourceType115,
			AccountId:     1,
			SyncPathId:    1,
			FileId:        "fid-video",
			ParentId:      "fid-feature-dir",
			FileName:      "movie.mkv",
			FileSize:      bigIntPrecision,
			PickCode:      "pc-video",
			Sha1:          "sha1-video",
			MTime:         videoMtimeSec,
			Path:          remoteFeatureDir,
			LocalFilePath: videoLocalPath,
			IsVideo:       true,
		},
		{
			V74BaseModel:  V74BaseModel{ID: 2, CreatedAt: nfoCreatedSec, UpdatedAt: nfoCreatedSec},
			SourceType:    models.SourceType115,
			AccountId:     1,
			SyncPathId:    1,
			FileId:        "fid-nfo",
			ParentId:      "fid-feature-dir",
			FileName:      "movie.nfo",
			FileSize:      2048,
			PickCode:      "pc-nfo",
			Sha1:          "sha1-nfo",
			MTime:         nfoMtimeSec,
			Path:          remoteFeatureDir,
			LocalFilePath: nfoLocalPath,
			IsMeta:        true,
		},
		{
			V74BaseModel:  V74BaseModel{ID: 3, CreatedAt: posterCreatedSec, UpdatedAt: posterCreatedSec},
			SourceType:    models.SourceType115,
			AccountId:     1,
			SyncPathId:    1,
			FileId:        "fid-poster",
			ParentId:      "fid-feature-dir",
			FileName:      "poster.jpg",
			FileSize:      4096,
			PickCode:      "pc-poster",
			Sha1:          "sha1-poster",
			MTime:         posterMtimeSec,
			Path:          remoteFeatureDir,
			LocalFilePath: posterLocalPath,
			IsMeta:        true,
		},
	}).Error; err != nil {
		t.Fatal(err)
	}

	if err := conn.Create(&models.SyncRootEvidence{
		BaseModel:       models.BaseModel{ID: 1, CreatedAt: rootEvCreatedSec, UpdatedAt: rootEvCreatedSec},
		SyncPathID:      1,
		SourceType:      models.SourceType115,
		AccountID:       1,
		AccountIdentity: oldAccIdentity,
		RootFileID:      oldRoot.BaseCid,
		RootPath:        oldRoot.RemotePath,
		AncestorsJSON:   "[]",
		ObservedAt:      rootEvObsSec,
	}).Error; err != nil {
		t.Fatal(err)
	}

	// Emby + Jellyfin 双端配置（Jellyfin 旧 id=1 合并后重编号为 id=2）。
	embyMappings := []models.EmbyPathMapping{{EmbyRoot: "/emby", LocalRoot: fullLocalRoot, SyncPathID: 1}}
	jfMappings := []models.EmbyPathMapping{{EmbyRoot: "/jf", LocalRoot: fullLocalRoot, SyncPathID: 1}}
	embyCfgRow := v74EmbyConfig{
		V74BaseModel:      V74BaseModel{ID: 1, CreatedAt: 100, UpdatedAt: 101},
		Enabled:           true,
		EmbyUrl:           "http://emby.closure.invalid:8096",
		EmbyApiKey:        "emby-closure-key",
		SyncEnabled:       1,
		SyncAllLibraries:  1,
		SelectedLibraries: "[]",
		PathMappingsJSON:  embyJSON(embyMappings),
	}
	jfCfgRow := v74JellyfinConfig{
		V74BaseModel:      V74BaseModel{ID: 1, CreatedAt: 110, UpdatedAt: 111},
		Enabled:           true,
		JellyfinUrl:       "http://jf.closure.invalid:8096",
		JellyfinApiKey:    "jf-closure-key",
		SyncEnabled:       1,
		SyncAllLibraries:  0,
		SelectedLibraries: `["lib-jf"]`,
		PathMappingsJSON:  embyJSON(jfMappings),
	}
	if err := conn.Create(&embyCfgRow).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&jfCfgRow).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Table("jellyfin_config").Where("id = ?", jfCfgRow.ID).Update("sync_all_libraries", 0).Error; err != nil {
		t.Fatal(err)
	}

	oldEmbyServerKey := models.LegacyV74EmbyServerConfigIdentity(1, embyCfgRow.EmbyUrl, embyCfgRow.EmbyApiKey)
	oldEmbyConfigKey := models.LegacyV74EmbyConfigIdentity(1, embyCfgRow.EmbyUrl, embyCfgRow.EmbyApiKey, 1, 1, embyCfgRow.SelectedLibraries, embyMappings)
	oldJFServerKey := models.LegacyV74EmbyServerConfigIdentity(1, jfCfgRow.JellyfinUrl, jfCfgRow.JellyfinApiKey)
	oldJFConfigKey := models.LegacyV74EmbyConfigIdentity(1, jfCfgRow.JellyfinUrl, jfCfgRow.JellyfinApiKey, 1, 0, jfCfgRow.SelectedLibraries, jfMappings)

	type serverSeed struct {
		kind             models.MediaServerType
		serverID         string
		oldServerKey     string
		oldConfigKey     string
		itemID           string
		embyPath         string
		evID             uint
		stateID          uint
		recordID         uint
		fileTargetID     uint
		dirTargetID      uint
		oldIdentityKey   string
		oldEvidenceKey   string
		oldFileTargetKey string
		oldDirTargetKey  string
	}

	seeds := []serverSeed{
		{
			kind:         models.MediaServerEmby,
			serverID:     "srv-emby-closure",
			oldServerKey: oldEmbyServerKey,
			oldConfigKey: oldEmbyConfigKey,
			itemID:       "1001",
			embyPath:     "/emby/Feature/movie.strm",
			evID:         10,
			stateID:      10,
			recordID:     10,
			fileTargetID: 101,
			dirTargetID:  102,
		},
		{
			kind:         models.MediaServerJellyfin,
			serverID:     "srv-jf-closure",
			oldServerKey: oldJFServerKey,
			oldConfigKey: oldJFConfigKey,
			itemID:       "11111111222233334444555566667777",
			embyPath:     "/jf/Feature/movie.strm",
			evID:         20,
			stateID:      20,
			recordID:     20,
			fileTargetID: 201,
			dirTargetID:  202,
		},
	}

	for i := range seeds {
		s := &seeds[i]
		ref := models.EmbySTRMReference{
			EmbyPath:         s.embyPath,
			LocalPath:        videoLocalPath,
			LocalRoot:        fullLocalRoot,
			SyncPathID:       1,
			AutoSyncPathID:   1,
			AutoRootIdentity: oldAutoRootIdentity,
		}
		videoFrozen := models.EmbyFrozenFile{
			SyncFileID:      1,
			SyncPathID:      1,
			SourceType:      models.SourceType115,
			AccountID:       1,
			AccountIdentity: oldAccIdentity,
			LocalRoot:       fullLocalRoot,
			RemoteRoot:      oldRoot.RemotePath,
			RootFileID:      oldRoot.BaseCid,
			FileID:          "fid-video",
			ParentID:        "fid-feature-dir",
			FileName:        "movie.mkv",
			Path:            remoteFeatureDir,
			LocalFilePath:   videoLocalPath,
			PickCode:        "pc-video",
			SHA1:            "sha1-video",
			FileSize:        bigIntPrecision,
			MTime:           videoMtimeSec,
			FileCreatedAt:   videoCreatedSec,
			SourceID:        "src-1",
			Reference:       ref,
		}
		nfoFrozen := models.EmbyFrozenFile{
			SyncFileID:      2,
			SyncPathID:      1,
			SourceType:      models.SourceType115,
			AccountID:       1,
			AccountIdentity: oldAccIdentity,
			LocalRoot:       fullLocalRoot,
			RemoteRoot:      oldRoot.RemotePath,
			RootFileID:      oldRoot.BaseCid,
			FileID:          "fid-nfo",
			ParentID:        "fid-feature-dir",
			FileName:        "movie.nfo",
			Path:            remoteFeatureDir,
			LocalFilePath:   nfoLocalPath,
			PickCode:        "pc-nfo",
			SHA1:            "sha1-nfo",
			FileSize:        2048,
			MTime:           nfoMtimeSec,
			FileCreatedAt:   nfoCreatedSec,
		}
		posterFrozen := models.EmbyFrozenFile{
			SyncFileID:      3,
			SyncPathID:      1,
			SourceType:      models.SourceType115,
			AccountID:       1,
			AccountIdentity: oldAccIdentity,
			LocalRoot:       fullLocalRoot,
			RemoteRoot:      oldRoot.RemotePath,
			RootFileID:      oldRoot.BaseCid,
			FileID:          "fid-poster",
			ParentID:        "fid-feature-dir",
			FileName:        "poster.jpg",
			Path:            remoteFeatureDir,
			LocalFilePath:   posterLocalPath,
			PickCode:        "pc-poster",
			SHA1:            "sha1-poster",
			FileSize:        4096,
			MTime:           posterMtimeSec,
			FileCreatedAt:   posterCreatedSec,
		}
		dirFrozen := models.EmbyFrozenFile{
			SyncPathID:      1,
			SourceType:      models.SourceType115,
			AccountID:       1,
			AccountIdentity: oldAccIdentity,
			LocalRoot:       fullLocalRoot,
			RemoteRoot:      oldRoot.RemotePath,
			RootFileID:      oldRoot.BaseCid,
			FileID:          "fid-feature-dir",
			ParentID:        oldRoot.BaseCid,
			FileName:        "Feature",
			Path:            oldRoot.RemotePath,
			LocalFilePath:   dirLocalPath,
			MTime:           dirMtimeSec,
			FileCreatedAt:   dirCreatedSec,
		}
		scope := models.EmbyDirectoryScope{
			Root:         dirFrozen,
			MediaType:    "Movie",
			ItemID:       s.itemID,
			LocalPath:    dirLocalPath,
			EvidenceKind: "qms_scrape_output",
		}
		oldScopeKey := models.EmbyDirectoryScopeKey(scope)
		meta := models.EmbyMetadataEnvelope{
			Version:         2,
			DirectoryScopes: []models.EmbyDirectoryScope{scope},
			ExclusiveFiles:  []models.EmbyFrozenFile{nfoFrozen},
			ScopedFiles:     []models.EmbyScopedFile{{File: posterFrozen, ScopeDirectoryKey: oldScopeKey}},
		}
		sources := []models.EmbySnapshotSource{{
			ID:              "src-1",
			ItemID:          s.itemID,
			Path:            s.embyPath,
			PickCode:        "pc-video",
			SourceType:      models.SourceType115,
			AccountID:       1,
			AccountIdentity: oldAccIdentity,
			ObjectKind:      "file_id",
			ObjectID:        "fid-video",
			SyncFileID:      1,
			Reference:       ref,
		}}
		item := models.EmbyMediaItem{
			BaseModel:        models.BaseModel{ID: s.evID, CreatedAt: itemCreatedSec, UpdatedAt: itemCreatedSec + 1},
			ItemId:           s.itemID,
			ItemIdInt:        bigIntPrecision,
			ServerId:         s.serverID,
			Name:             "Closure Movie",
			Type:             "Movie",
			Path:             s.embyPath,
			DateCreated:      "2026-05-01T00:00:00Z",
			DateCreatedTime:  itemCreatedSec + 2,
			DateModifiedTime: itemCreatedSec + 3,
			LastSeenAt:       itemCreatedSec + 4,
			SnapshotID:       s.evID,
			Generation:       bigIntPrecision,
		}
		itemJSON := models.EmbyJSON(item)
		sourcesJSON := models.EmbyJSON(sources)
		filesJSON := models.EmbyJSON([]models.EmbyFrozenFile{videoFrozen})
		sidecarsJSON := models.EmbyJSON(meta)

		s.oldIdentityKey = models.EmbySnapshotIdentityKey(item, []models.EmbyFrozenFile{videoFrozen}, sources)
		s.oldEvidenceKey = models.EmbyEvidenceKey(s.oldConfigKey, itemJSON, sourcesJSON, filesJSON, sidecarsJSON)

		if err := conn.Create(&v74EmbyItemEvidence{
			V74BaseModel:    V74BaseModel{ID: s.evID, CreatedAt: evCreatedSec, UpdatedAt: evUpdatedSec},
			MediaServerType: s.kind,
			ServerID:        s.serverID,
			ConfigKey:       s.oldConfigKey,
			ServerConfigKey: s.oldServerKey,
			ItemID:          s.itemID,
			Generation:      bigIntPrecision,
			IdentityKey:     s.oldIdentityKey,
			EvidenceKey:     s.oldEvidenceKey,
			ItemJSON:        itemJSON,
			SourcesJSON:     sourcesJSON,
			FilesJSON:       filesJSON,
			SidecarsJSON:    sidecarsJSON,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&v74EmbyItemState{
			V74BaseModel:    V74BaseModel{ID: s.stateID, CreatedAt: evCreatedSec, UpdatedAt: evUpdatedSec},
			MediaServerType: s.kind,
			ServerID:        s.serverID,
			ItemID:          s.itemID,
			Generation:      bigIntPrecision,
			SnapshotID:      s.evID,
			IdentityKey:     s.oldIdentityKey,
			Revision:        5,
		}).Error; err != nil {
			t.Fatal(err)
		}

		frozenEv := models.EmbyItemEvidence{
			BaseModel:       models.BaseModel{ID: s.evID, CreatedAt: evCreatedSec, UpdatedAt: evUpdatedSec},
			ServerID:        s.serverID,
			ConfigKey:       s.oldConfigKey,
			ServerConfigKey: s.oldServerKey,
			ItemID:          s.itemID,
			Generation:      bigIntPrecision,
			IdentityKey:     s.oldIdentityKey,
			EvidenceKey:     s.oldEvidenceKey,
			ItemJSON:        itemJSON,
			SourcesJSON:     sourcesJSON,
			FilesJSON:       filesJSON,
			SidecarsJSON:    sidecarsJSON,
		}
		ownerRef := models.EmbyDeletionOwnerRef{ItemID: s.itemID, SnapshotID: s.evID, Generation: bigIntPrecision}
		oldVideoKey := models.EmbyDeletionFileKey(videoFrozen)
		oldDirKey := "directory:" + oldScopeKey
		s.oldFileTargetKey = oldVideoKey
		s.oldDirTargetKey = oldDirKey

		input := models.EmbyDeletionInput{
			ServerID:        s.serverID,
			ServerConfigKey: s.oldServerKey,
			ItemID:          s.itemID,
			ItemType:        "Movie",
			Authorized:      true,
			Owners: []models.EmbyDeletionOwner{{
				Item:     item,
				Evidence: frozenEv,
				Files:    []models.EmbyFrozenFile{videoFrozen},
				Links: []models.EmbyMediaSyncFile{{
					BaseModel:  models.BaseModel{ID: s.evID, CreatedAt: linkCreatedSec, UpdatedAt: linkUpdatedSec},
					SyncPathId: 1,
					EmbyItemId: s.itemID,
					SyncFileId: 1,
					SnapshotID: s.evID,
					SourceID:   "src-1",
				}},
			}},
			DirectoryScopes: []models.EmbyDirectoryScope{scope},
			Sidecars:        []models.EmbyFrozenFile{nfoFrozen},
			ScopedFiles:     []models.EmbyScopedFile{{File: posterFrozen, ScopeDirectoryKey: oldScopeKey}},
			CandidateKeys:   []string{oldVideoKey},
		}
		// 故意将 fileTarget（引用 covered_by）排在 dirTarget（定义 directory:<scope>）之前，验证两遍扫描重写。
		fileTarget := models.EmbyDeletionTarget{
			Key:       oldVideoKey,
			Kind:      "video",
			File:      videoFrozen,
			Owners:    []models.EmbyDeletionOwnerRef{ownerRef},
			CoveredBy: oldDirKey,
		}
		dirTarget := models.EmbyDeletionTarget{
			Key:         oldDirKey,
			Kind:        "directory",
			File:        dirFrozen,
			Directory:   &scope,
			Owners:      []models.EmbyDeletionOwnerRef{ownerRef},
			CoveredKeys: []string{oldVideoKey},
		}
		plan := models.EmbyDeletionPlan{
			Input: input,
			Supplements: []models.EmbyDeletionSupplement{{
				Owner:  ownerRef,
				Source: sources[0],
				File:   videoFrozen,
				ReadAt: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
			}},
			Targets: []models.EmbyDeletionTarget{fileTarget, dirTarget},
		}
		obsJSON := models.EmbyJSON([]models.EmbyObservedRef{{
			EvidenceID:    s.evID,
			IdentityKey:   s.oldIdentityKey,
			StateRevision: 5,
		}})

		if err := conn.Create(&v74EmbyWebhookRecord{
			V74BaseModel:    V74BaseModel{ID: s.recordID, CreatedAt: evCreatedSec, UpdatedAt: evUpdatedSec},
			MediaServerType: s.kind,
			Event:           "library.deleted",
			ServerID:        s.serverID,
			ServerConfigKey: s.oldServerKey,
			ItemID:          s.itemID,
			ItemType:        "Movie",
			Authorized:      true,
			InputJSON:       models.EmbyJSON(input),
			PlanJSON:        models.EmbyJSON(plan),
			ObservationJSON: obsJSON,
			Status:          models.EmbyWebhookPending,
			ObservedAt:      evCreatedSec + 5,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&[]v74EmbyWebhookTarget{
			{
				V74BaseModel:    V74BaseModel{ID: s.fileTargetID, CreatedAt: evCreatedSec, UpdatedAt: evUpdatedSec},
				RecordID:        s.recordID,
				TargetKey:       oldVideoKey,
				ServerID:        s.serverID,
				ServerConfigKey: s.oldServerKey,
				TargetJSON:      models.EmbyJSON(fileTarget),
				Outcome:         models.EmbyDeletionUnresolved,
			},
			{
				V74BaseModel:    V74BaseModel{ID: s.dirTargetID, CreatedAt: evCreatedSec, UpdatedAt: evUpdatedSec},
				RecordID:        s.recordID,
				TargetKey:       oldDirKey,
				ServerID:        s.serverID,
				ServerConfigKey: s.oldServerKey,
				TargetJSON:      models.EmbyJSON(dirTarget),
				Outcome:         models.EmbyDeletionUnresolved,
			},
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 额外写入一条仅触发 config key JSON 重写的 Jellyfin 记录，验证无关 64 位大整数精度 9007199254740993 完整保留。
	rawBigIntInput := fmt.Sprintf(`{"server_id":"srv-jf-closure","server_config_key":%q,"config_key":%q,"unrelated_int64":%d}`, oldJFServerKey, oldJFConfigKey, bigIntPrecision)
	if err := conn.Create(&v74EmbyWebhookRecord{
		V74BaseModel:    V74BaseModel{ID: 30, CreatedAt: evCreatedSec, UpdatedAt: evUpdatedSec},
		MediaServerType: models.MediaServerJellyfin,
		Event:           "library.deleted",
		ServerID:        "srv-jf-closure",
		ServerConfigKey: oldJFServerKey,
		ItemID:          "jf-precision-only",
		Status:          models.EmbyWebhookDone,
		InputJSON:       rawBigIntInput,
	}).Error; err != nil {
		t.Fatal(err)
	}

	if err := Migrate(); err != nil {
		t.Fatalf("Emby 冻结证据与身份升级失败：%v", err)
	}

	// 校验 accounts / sync_paths / sync_root_evidences 新摘要。
	var newAcc models.Account
	if err := conn.First(&newAcc, 1).Error; err != nil || newAcc.CreatedAt != accCreatedSec*1000 {
		t.Fatalf("accounts 升级异常：%+v err=%v", newAcc, err)
	}
	newAccIdentity := models.EmbyAccountIdentity(newAcc)
	if newAccIdentity == oldAccIdentity {
		t.Fatal("accounts.created_at 升级为毫秒后 account_identity 必须变化")
	}

	var newRoot models.SyncPath
	if err := conn.First(&newRoot, 1).Error; err != nil || newRoot.CreatedAt != rootCreatedSec*1000 {
		t.Fatalf("sync_paths 升级异常：%+v err=%v", newRoot, err)
	}
	newAutoRootIdentity := models.EmbyAutoRootIdentity(newRoot, newAccIdentity)
	if newAutoRootIdentity == oldAutoRootIdentity {
		t.Fatal("sync_paths.created_at 升级为毫秒后 auto_root_identity 必须变化")
	}

	var newRootEv models.SyncRootEvidence
	if err := conn.First(&newRootEv, 1).Error; err != nil || newRootEv.AccountIdentity != newAccIdentity || newRootEv.ObservedAt != rootEvObsSec*1000 {
		t.Fatalf("sync_root_evidences.account_identity 未同步升级：got=%+v wantAccID=%s err=%v", newRootEv, newAccIdentity, err)
	}

	var sf1, sf2, sf3 models.SyncFile
	if err := conn.First(&sf1, 1).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.First(&sf2, 2).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.First(&sf3, 3).Error; err != nil {
		t.Fatal(err)
	}

	// 逐端核验 Emby 与 Jellyfin（后者合并重编号 id 1 -> 2）。
	sameFrozenEvidence := func(current, frozen models.EmbyItemEvidence, kind models.MediaServerType) bool {
		if kind.Validate() != nil || current.MediaServerType != kind {
			return false
		}
		frozen.MediaServerType = kind
		return current == frozen
	}

	for _, s := range seeds {
		var cfg models.MediaServerConfig
		if err := conn.Where("media_server_type = ?", s.kind).First(&cfg).Error; err != nil {
			t.Fatalf("读取 %s MediaServerConfig 失败：%v", s.kind, err)
		}
		wantServerKey := models.EmbyServerConfigIdentity(&cfg)
		wantConfigKey := models.EmbyConfigIdentity(&cfg)

		var ev models.EmbyItemEvidence
		if err := conn.First(&ev, s.evID).Error; err != nil {
			t.Fatal(err)
		}
		if ev.CreatedAt != evCreatedSec*1000 || ev.UpdatedAt != evUpdatedSec*1000 ||
			ev.ServerConfigKey != wantServerKey || ev.ConfigKey != wantConfigKey {
			t.Fatalf("%s evidence 外层列异常：%+v", s.kind, ev)
		}

		var evItem models.EmbyMediaItem
		if err := json.Unmarshal([]byte(ev.ItemJSON), &evItem); err != nil {
			t.Fatal(err)
		}
		if evItem.ItemIdInt != bigIntPrecision || evItem.Generation != bigIntPrecision ||
			evItem.CreatedAt != itemCreatedSec*1000 || evItem.DateCreatedTime != (itemCreatedSec+2)*1000 || evItem.LastSeenAt != (itemCreatedSec+4)*1000 {
			t.Fatalf("%s evidence item_json 升级或大整数精度异常：%+v", s.kind, evItem)
		}

		var evSources []models.EmbySnapshotSource
		if err := json.Unmarshal([]byte(ev.SourcesJSON), &evSources); err != nil || len(evSources) != 1 {
			t.Fatalf("%s evidence sources_json 解析异常：%v raw=%s", s.kind, err, ev.SourcesJSON)
		}
		if evSources[0].AccountIdentity != newAccIdentity || evSources[0].Reference.AutoRootIdentity != newAutoRootIdentity {
			t.Fatalf("%s evidence sources_json 身份未升级：%+v", s.kind, evSources[0])
		}

		var evFiles []models.EmbyFrozenFile
		if err := json.Unmarshal([]byte(ev.FilesJSON), &evFiles); err != nil || len(evFiles) != 1 {
			t.Fatalf("%s evidence files_json 解析异常：%v raw=%s", s.kind, err, ev.FilesJSON)
		}
		if evFiles[0].FileSize != bigIntPrecision || evFiles[0].AccountIdentity != newAccIdentity || evFiles[0].Reference.AutoRootIdentity != newAutoRootIdentity {
			t.Fatalf("%s evidence files_json 升级异常：%+v", s.kind, evFiles[0])
		}
		if !models.EmbyFrozenMatchesLedger(evFiles[0], sf1) {
			t.Fatalf("%s 升级后主视频冻结证据与 sync_files 账本不匹配：\nfrozen=%+v\nledger=%+v", s.kind, evFiles[0], sf1)
		}

		var evMeta models.EmbyMetadataEnvelope
		if err := json.Unmarshal([]byte(ev.SidecarsJSON), &evMeta); err != nil || evMeta.Version != 2 ||
			len(evMeta.DirectoryScopes) != 1 || len(evMeta.ExclusiveFiles) != 1 || len(evMeta.ScopedFiles) != 1 {
			t.Fatalf("%s evidence sidecars_json v2 解析异常：%v raw=%s", s.kind, err, ev.SidecarsJSON)
		}
		newScopeKey := models.EmbyDirectoryScopeKey(evMeta.DirectoryScopes[0])
		if evMeta.DirectoryScopes[0].Root.AccountIdentity != newAccIdentity ||
			evMeta.DirectoryScopes[0].Root.FileCreatedAt != dirCreatedSec*1000 ||
			evMeta.DirectoryScopes[0].Root.MTime != dirMtimeSec*1000 ||
			!models.EmbyFrozenMatchesLedger(evMeta.ExclusiveFiles[0], sf2) ||
			!models.EmbyFrozenMatchesLedger(evMeta.ScopedFiles[0].File, sf3) ||
			evMeta.ScopedFiles[0].ScopeDirectoryKey != newScopeKey {
			t.Fatalf("%s sidecars_json v2 升级或账本核验失败：%+v", s.kind, evMeta)
		}

		wantIdentityKey := models.EmbySnapshotIdentityKey(evItem, evFiles, evSources)
		wantEvidenceKey := models.EmbyEvidenceKey(ev.ConfigKey, ev.ItemJSON, ev.SourcesJSON, ev.FilesJSON, ev.SidecarsJSON)
		if ev.IdentityKey == s.oldIdentityKey || ev.IdentityKey != wantIdentityKey {
			t.Fatalf("%s evidence.identity_key 未重算正确：got=%s want=%s old=%s", s.kind, ev.IdentityKey, wantIdentityKey, s.oldIdentityKey)
		}
		if ev.EvidenceKey == s.oldEvidenceKey || ev.EvidenceKey != wantEvidenceKey {
			t.Fatalf("%s evidence.evidence_key 未重算正确：got=%s want=%s old=%s", s.kind, ev.EvidenceKey, wantEvidenceKey, s.oldEvidenceKey)
		}

		var state models.EmbyItemState
		if err := conn.First(&state, s.stateID).Error; err != nil || state.IdentityKey != wantIdentityKey {
			t.Fatalf("%s media_server_item_states.identity_key 未同步：got=%+v want=%s err=%v", s.kind, state, wantIdentityKey, err)
		}

		var rec models.EmbyWebhookRecord
		if err := conn.First(&rec, s.recordID).Error; err != nil || rec.ServerConfigKey != wantServerKey || rec.ObservedAt != (evCreatedSec+5)*1000 {
			t.Fatalf("%s media_server_webhook_records 升级异常：%+v err=%v", s.kind, rec, err)
		}
		var obsRefs []models.EmbyObservedRef
		if err := json.Unmarshal([]byte(rec.ObservationJSON), &obsRefs); err != nil || len(obsRefs) != 1 || obsRefs[0].IdentityKey != wantIdentityKey {
			t.Fatalf("%s observation_json expected_identity_key 未同步：%+v err=%v", s.kind, obsRefs, err)
		}

		var gotInput models.EmbyDeletionInput
		if err := json.Unmarshal([]byte(rec.InputJSON), &gotInput); err != nil {
			t.Fatal(err)
		}
		if err := gotInput.BindMediaServerType(s.kind); err != nil {
			t.Fatal(err)
		}
		if len(gotInput.Owners) != 1 || !sameFrozenEvidence(ev, gotInput.Owners[0].Evidence, s.kind) {
			t.Fatalf("%s input_json 冻结证据与表内证据不满足 sameEmbyFrozenEvidence：\ndb=%+v\nfrozen=%+v", s.kind, ev, gotInput.Owners[0].Evidence)
		}
		wantVideoTargetKey := models.EmbyDeletionFileKey(evFiles[0])
		wantDirTargetKey := "directory:" + newScopeKey
		if !models.EmbyFrozenMatchesLedger(gotInput.Owners[0].Files[0], sf1) ||
			gotInput.Owners[0].Links[0].CreatedAt != linkCreatedSec*1000 ||
			len(gotInput.CandidateKeys) != 1 || gotInput.CandidateKeys[0] != wantVideoTargetKey {
			t.Fatalf("%s input_json 内部字段/candidate_keys 未同步：%+v", s.kind, gotInput)
		}

		var gotPlan models.EmbyDeletionPlan
		if err := json.Unmarshal([]byte(rec.PlanJSON), &gotPlan); err != nil {
			t.Fatal(err)
		}
		if err := gotPlan.Input.BindMediaServerType(s.kind); err != nil {
			t.Fatal(err)
		}
		if len(gotPlan.Input.Owners) != 1 || !sameFrozenEvidence(ev, gotPlan.Input.Owners[0].Evidence, s.kind) {
			t.Fatalf("%s plan_json 冻结证据与表内证据不满足 sameEmbyFrozenEvidence", s.kind)
		}
		if len(gotPlan.Supplements) != 1 || !models.EmbyFrozenMatchesLedger(gotPlan.Supplements[0].File, sf1) ||
			gotPlan.Supplements[0].Source.AccountIdentity != newAccIdentity {
			t.Fatalf("%s plan_json supplements 未同步：%+v", s.kind, gotPlan.Supplements)
		}
		if len(gotPlan.Targets) != 2 ||
			gotPlan.Targets[0].Key != wantVideoTargetKey || gotPlan.Targets[0].CoveredBy != wantDirTargetKey ||
			gotPlan.Targets[1].Key != wantDirTargetKey || len(gotPlan.Targets[1].CoveredKeys) != 1 || gotPlan.Targets[1].CoveredKeys[0] != wantVideoTargetKey {
			t.Fatalf("%s plan_json targets covered_keys/covered_by 未同步：%+v", s.kind, gotPlan.Targets)
		}

		var dbFileTgt, dbDirTgt models.EmbyWebhookTarget
		if err := conn.First(&dbFileTgt, s.fileTargetID).Error; err != nil || dbFileTgt.TargetKey != wantVideoTargetKey || dbFileTgt.ServerConfigKey != wantServerKey {
			t.Fatalf("%s webhook_targets 文件目标未同步：%+v err=%v", s.kind, dbFileTgt, err)
		}
		if err := conn.First(&dbDirTgt, s.dirTargetID).Error; err != nil || dbDirTgt.TargetKey != wantDirTargetKey || dbDirTgt.ServerConfigKey != wantServerKey {
			t.Fatalf("%s webhook_targets 目录目标未同步：%+v err=%v", s.kind, dbDirTgt, err)
		}
		var parsedFileTgt, parsedDirTgt models.EmbyDeletionTarget
		if err := json.Unmarshal([]byte(dbFileTgt.TargetJSON), &parsedFileTgt); err != nil ||
			parsedFileTgt.Key != wantVideoTargetKey || parsedFileTgt.CoveredBy != wantDirTargetKey || !models.EmbyFrozenMatchesLedger(parsedFileTgt.File, sf1) {
			t.Fatalf("%s webhook_targets 文件 target_json 异常：%+v err=%v", s.kind, parsedFileTgt, err)
		}
		if err := json.Unmarshal([]byte(dbDirTgt.TargetJSON), &parsedDirTgt); err != nil ||
			parsedDirTgt.Key != wantDirTargetKey || len(parsedDirTgt.CoveredKeys) != 1 || parsedDirTgt.CoveredKeys[0] != wantVideoTargetKey {
			t.Fatalf("%s webhook_targets 目录 target_json 异常：%+v err=%v", s.kind, parsedDirTgt, err)
		}
	}

	var precisionRec models.EmbyWebhookRecord
	if err := conn.First(&precisionRec, 30).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(precisionRec.InputJSON, fmt.Sprint(bigIntPrecision)) || strings.Contains(precisionRec.InputJSON, oldJFServerKey) {
		t.Fatalf("无关 64 位整数精度在配置键重写中丢失或未重写：%s", precisionRec.InputJSON)
	}
}

func TestMigratorV74ToV75EmbyFrozenEvidenceAndIdentityClosureSQLite(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "emby_closure.db"))
	testV74ToV75EmbyFrozenEvidenceAndIdentityClosure(t, conn)
}

func testV74ToV75UploadSubsecondMtimeRecovery(t *testing.T, conn *gorm.DB) {
	t.Helper()
	db.Db = conn
	createCompleteV74Schema(t, conn)

	const (
		v74Sec          int64 = 1700000100
		baseMtimeSec    int64 = 1700000800
		subsecMtimeNs   int64 = 1700000800456789000
		wantExactMs     int64 = 1700000800456
		diffSecMtimeNs  int64 = 1700000801456789000
		metaPayloadSize int64 = 1024
	)

	// 创建真实临时元数据文件并写入带亚秒的修改时间，验证升级后的 task.LocalMtime 与文件系统 UnixMilli() 精确一致。
	metaPath := filepath.Join(t.TempDir(), "movie.nfo")
	if err := os.WriteFile(metaPath, []byte(strings.Repeat("m", int(metaPayloadSize))), 0o600); err != nil {
		t.Fatalf("写入临时元数据文件失败：%v", err)
	}
	targetTime := time.Unix(0, subsecMtimeNs).UTC()
	if err := os.Chtimes(metaPath, targetTime, targetTime); err != nil {
		t.Fatalf("设置临时元数据文件亚秒 mtime 失败：%v", err)
	}
	metaInfo, err := os.Stat(metaPath)
	if err != nil {
		t.Fatalf("读取临时元数据文件信息失败：%v", err)
	}
	if metaInfo.ModTime().UTC().UnixMilli() != wantExactMs {
		t.Fatalf("临时元数据文件实际毫秒 mtime = %d，期望 %d", metaInfo.ModTime().UTC().UnixMilli(), wantExactMs)
	}
	sourceFingerprint := models.BuildDirectoryUploadSourceFingerprint(metaInfo.Size(), metaInfo.ModTime().UnixNano())

	if err := conn.Create(&v74Account{
		V74BaseModel: V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec},
		Name:         "acc-subsec",
		SourceType:   models.SourceType115,
		UserId:       "uid-subsec",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]v74DbUploadTask{
		{
			V74BaseModel:      V74BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec},
			AccountId:         1,
			SourceType:        models.SourceType115,
			Source:            models.UploadSourceDirectoryMonitor,
			LocalFullPath:     metaPath,
			RemoteFullPath:    "/media/movie.nfo",
			FileName:          "movie.nfo",
			Status:            models.UploadStatusCompleted,
			FileSize:          metaPayloadSize,
			LocalMtime:        baseMtimeSec,
			LocalMtimeNs:      subsecMtimeNs,
			SourceFingerprint: sourceFingerprint,
		},
		{
			V74BaseModel:   V74BaseModel{ID: 2, CreatedAt: v74Sec, UpdatedAt: v74Sec},
			AccountId:      1,
			SourceType:     models.SourceType115,
			Source:         models.UploadSourceDirectoryMonitor,
			LocalFullPath:  "/watch/zero_sess.mkv",
			RemoteFullPath: "/media/zero_sess.mkv",
			FileName:       "zero_sess.mkv",
			Status:         models.UploadStatusUploading,
			FileSize:       metaPayloadSize,
			LocalMtime:     baseMtimeSec,
			LocalMtimeNs:   subsecMtimeNs,
		},
		{
			V74BaseModel:   V74BaseModel{ID: 3, CreatedAt: v74Sec, UpdatedAt: v74Sec},
			AccountId:      1,
			SourceType:     models.SourceType115,
			Source:         models.UploadSourceDirectoryMonitor,
			LocalFullPath:  "/watch/diff_sec.mkv",
			RemoteFullPath: "/media/diff_sec.mkv",
			FileName:       "diff_sec.mkv",
			Status:         models.UploadStatusUploading,
			FileSize:       metaPayloadSize,
			LocalMtime:     baseMtimeSec,
			LocalMtimeNs:   diffSecMtimeNs,
		},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&[]models.UploadSession{
		{
			BaseModel:      models.BaseModel{ID: 1, CreatedAt: v74Sec, UpdatedAt: v74Sec},
			UploadTaskId:   1,
			AccountId:      1,
			FileSize:       metaPayloadSize,
			LocalMtime:     baseMtimeSec,
			FileSha1:       "aabbcc112233",
			Preid:          "pre456",
			LocalSignature: "1024:1700000800:aabbcc112233:pre456",
			UploadId:       "up-subsec-1",
		},
		{
			BaseModel:      models.BaseModel{ID: 2, CreatedAt: v74Sec, UpdatedAt: v74Sec},
			UploadTaskId:   2,
			AccountId:      1,
			FileSize:       metaPayloadSize,
			LocalMtime:     0,
			FileSha1:       "zero1122",
			Preid:          "pre0",
			LocalSignature: "1024:1700000800:zero1122:pre0",
			UploadId:       "up-zero-2",
		},
		{
			BaseModel:      models.BaseModel{ID: 3, CreatedAt: v74Sec, UpdatedAt: v74Sec},
			UploadTaskId:   3,
			AccountId:      1,
			FileSize:       metaPayloadSize,
			LocalMtime:     baseMtimeSec,
			FileSha1:       "diff1122",
			Preid:          "prediff",
			LocalSignature: "1024:1700000800:diff1122:prediff",
			UploadId:       "up-diff-3",
		},
	}).Error; err != nil {
		t.Fatal(err)
	}

	if err := Migrate(); err != nil {
		t.Fatalf("v74 -> v75 升级失败：%v", err)
	}

	// 1. 同秒 local_mtime_ns 精确恢复至 upload_tasks.local_mtime，并与真实文件 info.ModTime().UTC().UnixMilli() 精确一致。
	var task1 models.DbUploadTask
	if err := conn.First(&task1, 1).Error; err != nil {
		t.Fatal(err)
	}
	if task1.LocalMtime != wantExactMs || task1.LocalMtimeNs != subsecMtimeNs || task1.SourceFingerprint != sourceFingerprint {
		t.Fatalf("upload_tasks #1 亚秒恢复异常：%+v，期望 LocalMtime=%d LocalMtimeNs=%d", task1, wantExactMs, subsecMtimeNs)
	}
	if task1.LocalMtime != metaInfo.ModTime().UTC().UnixMilli() {
		t.Fatalf("upload_tasks #1 LocalMtime=%d 与真实文件 ModTime().UTC().UnixMilli()=%d 不一致", task1.LocalMtime, metaInfo.ModTime().UTC().UnixMilli())
	}

	// 2. 关联 upload_sessions 同秒精确恢复 local_mtime 与 local_signature。
	var sess1 models.UploadSession
	if err := conn.First(&sess1, 1).Error; err != nil {
		t.Fatal(err)
	}
	wantSess1Sig := "1024:1700000800456:aabbcc112233:pre456"
	if sess1.LocalMtime != wantExactMs || sess1.LocalSignature != wantSess1Sig {
		t.Fatalf("upload_sessions #1 亚秒恢复异常：%+v，期望 LocalMtime=%d LocalSignature=%q", sess1, wantExactMs, wantSess1Sig)
	}

	// 3. local_mtime == 0 的 upload_sessions 边界记录原样保留，不得改写 local_signature。
	var sess2 models.UploadSession
	if err := conn.First(&sess2, 2).Error; err != nil {
		t.Fatal(err)
	}
	if sess2.LocalMtime != 0 || sess2.LocalSignature != "1024:1700000800:zero1122:pre0" {
		t.Fatalf("upload_sessions #2 local_mtime=0 边界签名被错误改写：%+v", sess2)
	}

	// 4. 跨秒不一致的 local_mtime_ns 不得误改 upload_tasks / upload_sessions。
	var task3 models.DbUploadTask
	if err := conn.First(&task3, 3).Error; err != nil {
		t.Fatal(err)
	}
	if task3.LocalMtime != baseMtimeSec*1000 || task3.LocalMtimeNs != diffSecMtimeNs {
		t.Fatalf("upload_tasks #3 跨秒 local_mtime_ns 不应覆盖整秒放大值：%+v", task3)
	}
	var sess3 models.UploadSession
	if err := conn.First(&sess3, 3).Error; err != nil {
		t.Fatal(err)
	}
	if sess3.LocalMtime != baseMtimeSec*1000 || sess3.LocalSignature != "1024:1700000800000:diff1122:prediff" {
		t.Fatalf("upload_sessions #3 跨秒不应误改：%+v", sess3)
	}
}

func TestMigratorV74ToV75UploadSubsecondMtimeRecoverySQLite(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	conn := openUpgradeSQLiteDB(t, filepath.Join(t.TempDir(), "upload_subsec_recovery.db"))
	testV74ToV75UploadSubsecondMtimeRecovery(t, conn)
}

func TestMigratorV74ToV75DoesNotLeakSecretsToGormLoggerSQLite(t *testing.T) {
	setupIsolatedUpgradeEnv(t)
	dbPath := filepath.Join(t.TempDir(), "v74_secret_log_guard.db")

	seedConn := openUpgradeSQLiteDB(t, dbPath)
	seedFullV74UpgradeFixture(t, seedConn)

	const (
		userPwdHash     = "$2a$12$v75MigUserHashSentinel0000000000000000000000000000000"
		user2FASecret   = "v75-mig-2fa-secret-sentinel-111"
		user2FAPending  = "v75-mig-2fa-pending-sentinel-222"
		accToken        = "v75-mig-account-access-token-sentinel-333"
		accRefreshToken = "v75-mig-account-refresh-token-sentinel-444"
		accPassword     = "v75-mig-account-password-sentinel-555"
		proxySecret     = "http://miguser:migpass-sentinel-666@127.0.0.1:7890"
		tmdbKey         = "v75-mig-tmdb-api-key-sentinel-777"
		tmdbToken       = "v75-mig-tmdb-access-token-sentinel-888"
		aiKey           = "v75-mig-ai-api-key-sentinel-999"
		fanartKey       = "v75-mig-fanart-api-key-sentinel-aaa"
		embyAPIKey      = "v75-mig-emby-api-key-sentinel-bbb"
		jellyfinAPIKey  = "v75-mig-jellyfin-api-key-sentinel-ccc"
		tgBotToken      = "v75-mig-tg-bot-token-sentinel-ddd"
		barkDeviceKey   = "v75-mig-bark-device-key-sentinel-eee"
		scKey           = "v75-mig-serverchan-sckey-sentinel-fff"
		whAuthToken     = "v75-mig-webhook-auth-token-sentinel-ggg"
		whAuthPass      = "v75-mig-webhook-auth-pass-sentinel-hhh"
		whHeaderSecret  = "v75-mig-webhook-header-sentinel-iii"
		whQuerySecret   = "v75-mig-webhook-query-sentinel-jjj"
	)

	// 向既有 v74 种子表写入唯一哨兵密钥，覆盖全部含敏感字段的表。
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{"UPDATE users SET password = ?, two_factor_secret = ?, two_factor_pending_secret = ? WHERE id = 1", []any{userPwdHash, user2FASecret, user2FAPending}},
		{"UPDATE account SET token = ?, refresh_token = ? WHERE id = 1", []any{accToken, accRefreshToken}},
		{"UPDATE account SET password = ? WHERE id = 3", []any{accPassword}},
		{"UPDATE settings SET http_proxy = ? WHERE id = 1", []any{proxySecret}},
		{"UPDATE scrape_settings SET tmdb_api_key = ?, tmdb_access_token = ?, ai_api_key = ?, fanart_api_key = ? WHERE id = 1", []any{tmdbKey, tmdbToken, aiKey, fanartKey}},
		{"UPDATE emby_config SET emby_api_key = ? WHERE id = 1", []any{embyAPIKey}},
		{"UPDATE jellyfin_config SET jellyfin_api_key = ? WHERE id = 1", []any{jellyfinAPIKey}},
		{"UPDATE telegram_channel_configs SET bot_token = ? WHERE id = 1", []any{tgBotToken}},
		{"UPDATE bark_channel_configs SET device_key = ? WHERE id = 1", []any{barkDeviceKey}},
		{"UPDATE server_chan_channel_configs SET sckey = ? WHERE id = 1", []any{scKey}},
		{"UPDATE custom_webhook_channel_configs SET auth_token = ?, auth_pass = ?, headers = ?, query_param = ? WHERE id = 1", []any{whAuthToken, whAuthPass, `{"Authorization":"` + whHeaderSecret + `"}`, whQuerySecret}},
	} {
		if err := seedConn.Exec(stmt.query, stmt.args...).Error; err != nil {
			t.Fatalf("seed secret (%s) failed: %v", stmt.query, err)
		}
	}

	seedSQLDB, err := seedConn.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := seedSQLDB.Close(); err != nil {
		t.Fatal(err)
	}

	var sqlLog bytes.Buffer
	activeLogger := logger.New(log.New(&sqlLog, "", 0), logger.Config{
		SlowThreshold:             time.Nanosecond,
		LogLevel:                  logger.Warn,
		IgnoreRecordNotFoundError: true,
		ParameterizedQueries:      false,
		Colorful:                  false,
	})
	conn, err := gorm.Open(sqlite.Open(dbPath+"?_pragma=foreign_keys(1)&_pragma=synchronous(OFF)&_pragma=journal_mode(MEMORY)&_pragma=temp_store(MEMORY)"), &gorm.Config{
		Logger: activeLogger,
	})
	if err != nil {
		t.Fatalf("open active-logger sqlite failed: %v", err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	sqlLog.Reset()
	if err := migrateV74ToV75(conn); err != nil {
		t.Fatalf("migrateV74ToV75 failed: %v", err)
	}

	capturedSQL := sqlLog.String()
	for _, secret := range []string{
		userPwdHash, user2FASecret, user2FAPending,
		accToken, accRefreshToken, accPassword,
		proxySecret, tmdbKey, tmdbToken, aiKey, fanartKey,
		embyAPIKey, jellyfinAPIKey,
		tgBotToken, barkDeviceKey, scKey,
		whAuthToken, whAuthPass, whHeaderSecret, whQuerySecret,
	} {
		if strings.Contains(capturedSQL, secret) {
			t.Fatalf("v74->v75 migration leaked secret %q to GORM SQL logger:\n%s", secret, capturedSQL)
		}
	}
}
