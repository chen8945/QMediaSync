package requests

import (
	"encoding/json"
	"slices"
	"strings"

	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

const defaultDirectoryUploadProcessedCacheTTLSeconds = 600

// ListDirectoryUploadsRequest 是 GET /api/directory-uploads 的筛选参数。
type ListDirectoryUploadsRequest struct {
	SyncPathID *uint  `form:"sync_path_id"`
	AccountID  *uint  `form:"account_id"`
	SourceType string `form:"source_type"`
	Enabled    *bool  `form:"enabled"`
	Unbound    *bool  `form:"unbound"`
}

// Validate 校验目录监控列表筛选参数。
func (r *ListDirectoryUploadsRequest) Validate() error {
	if r.SyncPathID != nil {
		if *r.SyncPathID == 0 {
			return validation.New("sync_path_id", "必须是正整数")
		}
		if err := validation.PositiveID("sync_path_id", *r.SyncPathID); err != nil {
			return err
		}
	}
	if r.AccountID != nil {
		if *r.AccountID == 0 {
			return validation.New("account_id", "必须是正整数")
		}
		if err := validation.PositiveID("account_id", *r.AccountID); err != nil {
			return err
		}
	}
	if r.SyncPathID != nil && r.Unbound != nil && *r.Unbound {
		return validation.New("unbound", "不能同时筛选 sync_path_id 与 unbound=true")
	}
	r.SourceType = strings.ToLower(strings.TrimSpace(r.SourceType))
	if r.SourceType != "" {
		switch models.SourceType(r.SourceType) {
		case models.SourceType115, models.SourceTypeBaiduPan, models.SourceTypeOpenList:
		default:
			return validation.New("source_type", "source_type 仅支持 115、baidupan 或 openlist")
		}
	}
	return nil
}

// ToFilter 转换为模型层查询过滤条件。
func (r *ListDirectoryUploadsRequest) ToFilter() *models.DirectoryUploadRuleFilter {
	return &models.DirectoryUploadRuleFilter{
		SyncPathID: r.SyncPathID,
		Unbound:    r.Unbound,
		Enabled:    r.Enabled,
		AccountID:  r.AccountID,
		SourceType: models.SourceType(r.SourceType),
	}
}

// SaveDirectoryUploadRequest 是创建/更新目录监控规则请求体（POST /api/directory-uploads、PUT /api/directory-uploads/:id）。
type SaveDirectoryUploadRequest struct {
	SyncPathID               *uint                               `json:"sync_path_id"`
	AccountID                uint                                `json:"account_id"`
	Name                     string                              `json:"name"`
	SourceType               models.SourceType                   `json:"source_type"`
	Enabled                  *bool                               `json:"enabled"`
	MonitorPath              string                              `json:"monitor_path"`
	RemoteRootPath           string                              `json:"remote_root_path"`
	RemoteRootID             string                              `json:"remote_root_id"`
	Recursive                *bool                               `json:"recursive"`
	UploadMetadata           *bool                               `json:"upload_metadata"`
	WatchMode                models.DirectoryUploadWatchMode     `json:"watch_mode"`
	StartupScanEnabled       *bool                               `json:"startup_scan_enabled"`
	ProcessedCacheTTLSeconds int                                 `json:"processed_cache_ttl_seconds"`
	DeleteSourceAfterSuccess *bool                               `json:"delete_source_after_success"`
	IgnorePatterns           []string                            `json:"ignore_patterns"`
	OverwriteMode            models.DirectoryUploadOverwriteMode `json:"overwrite_mode"`
	StrmEnabled              *bool                               `json:"strm_enabled"`
	LocalStrmPath            string                              `json:"local_strm_path"`
	CustomStrmConfig         *bool                               `json:"custom_strm_config"`
	StrmBaseURL              string                              `json:"strm_base_url"`
	StrmUrlPathMode          *int                                `json:"strm_url_path_mode"`
	VideoExtsJSON            string                              `json:"video_exts_json"`
	MetaExtsJSON             string                              `json:"meta_exts_json"`
	ExcludeNamesJSON         string                              `json:"exclude_names_json"`
	ExcludeNameRegexesJSON   string                              `json:"exclude_name_regexes_json"`
	VideoExts                []string                            `json:"video_exts"`
	MetaExts                 []string                            `json:"meta_exts"`
	ExcludeNames             []string                            `json:"exclude_names"`
	ExcludeNameRegexes       []string                            `json:"exclude_name_regexes"`
	MinVideoSizeBytes        *int64                              `json:"min_video_size_bytes"`
	RefreshMediaServers      *bool                               `json:"refresh_media_servers"`
}

// Validate 校验目录监控规则创建/更新请求体。
func (r *SaveDirectoryUploadRequest) Validate() error {
	if r.SyncPathID != nil {
		if *r.SyncPathID == 0 {
			return validation.New("sync_path_id", "绑定同步目录 ID 必须是正整数，独立规则请置空或省略")
		}
		if err := validation.PositiveID("sync_path_id", *r.SyncPathID); err != nil {
			return err
		}
	}
	if err := validation.OptionalID("account_id", r.AccountID); err != nil {
		return err
	}
	if strings.TrimSpace(r.MonitorPath) == "" {
		return validation.New("monitor_path", "监控目录不能为空")
	}
	if strings.TrimSpace(r.RemoteRootPath) == "" {
		return validation.New("remote_root_path", "远端上传根目录不能为空")
	}
	if r.SourceType != "" {
		switch r.SourceType {
		case models.SourceType115, models.SourceTypeBaiduPan, models.SourceTypeOpenList:
		default:
			return validation.New("source_type", "source_type 仅支持 115、baidupan 或 openlist")
		}
	}
	if r.WatchMode != "" {
		switch r.WatchMode {
		case models.DirectoryUploadWatchModeAuto, models.DirectoryUploadWatchModeFSNotify, models.DirectoryUploadWatchModePolling:
		default:
			return validation.New("watch_mode", "watch_mode 仅支持 auto、fsnotify 或 polling")
		}
	}
	if r.OverwriteMode != "" {
		switch r.OverwriteMode {
		case models.DirectoryUploadOverwriteSkipSame, models.DirectoryUploadOverwriteFailConflict, models.DirectoryUploadOverwriteReplaceConflict:
		default:
			return validation.New("overwrite_mode", "overwrite_mode 仅支持 skip_same、fail_conflict 或 replace_conflict")
		}
	}
	if r.ProcessedCacheTTLSeconds < 0 {
		return validation.New("processed_cache_ttl_seconds", "不能为负数")
	}
	if err := validation.HTTPURL("strm_base_url", r.StrmBaseURL, true); err != nil {
		return err
	}
	if r.StrmUrlPathMode != nil {
		if err := validation.OneOfInt("strm_url_path_mode", *r.StrmUrlPathMode, []int{-1, 1, 2, 3}); err != nil {
			return err
		}
	}
	if r.MinVideoSizeBytes != nil && *r.MinVideoSizeBytes < 0 {
		r.MinVideoSizeBytes = nil
	}
	if len(r.VideoExts) > 0 {
		if err := validation.ExtList("video_exts", r.VideoExts, true); err != nil {
			return err
		}
	}
	if len(r.MetaExts) > 0 {
		if err := validation.ExtList("meta_exts", r.MetaExts, true); err != nil {
			return err
		}
	}
	if len(r.ExcludeNameRegexes) > 0 {
		if err := validation.RegexList("exclude_name_regexes", r.ExcludeNameRegexes); err != nil {
			return err
		}
	}
	if err := validateOptionalJSONStringArray("video_exts_json", r.VideoExtsJSON); err != nil {
		return err
	}
	if err := validateOptionalJSONStringArray("meta_exts_json", r.MetaExtsJSON); err != nil {
		return err
	}
	if err := validateOptionalJSONStringArray("exclude_names_json", r.ExcludeNamesJSON); err != nil {
		return err
	}
	if err := validateOptionalJSONStringArray("exclude_name_regexes_json", r.ExcludeNameRegexesJSON); err != nil {
		return err
	}
	return nil
}

// ToModel 将请求 DTO 转换为 DirectoryUploadRule 实体，应用合理默认值并保留显式布尔配置。
func (r *SaveDirectoryUploadRequest) ToModel(existing *models.DirectoryUploadRule) *models.DirectoryUploadRule {
	rule := &models.DirectoryUploadRule{
		Enabled:             true,
		Recursive:           true,
		StartupScanEnabled:  true,
		StrmEnabled:         true,
		StrmUrlPathMode:     -1,
		RefreshMediaServers: true,
	}
	if existing != nil {
		*rule = *existing
	}

	if r.SyncPathID != nil {
		rule.SyncPathId = models.UintPtr(*r.SyncPathID)
	} else {
		rule.SyncPathId = nil
	}
	rule.AccountId = r.AccountID
	rule.Name = strings.TrimSpace(r.Name)
	rule.SourceType = r.SourceType
	if r.Enabled != nil {
		rule.Enabled = *r.Enabled
	}
	rule.MonitorPath = strings.TrimSpace(r.MonitorPath)
	rule.RemoteRootPath = r.RemoteRootPath
	rule.RemoteRootId = strings.TrimSpace(r.RemoteRootID)
	if r.Recursive != nil {
		rule.Recursive = *r.Recursive
	}
	if r.UploadMetadata != nil {
		rule.UploadMetadata = *r.UploadMetadata
	}
	if r.WatchMode != "" {
		rule.WatchMode = r.WatchMode
	}
	if r.StartupScanEnabled != nil {
		rule.StartupScanEnabled = *r.StartupScanEnabled
	}
	if r.ProcessedCacheTTLSeconds > 0 {
		rule.ProcessedCacheTTLSeconds = r.ProcessedCacheTTLSeconds
	} else {
		rule.ProcessedCacheTTLSeconds = defaultDirectoryUploadProcessedCacheTTLSeconds
	}
	if r.DeleteSourceAfterSuccess != nil {
		rule.DeleteSourceAfterSuccess = *r.DeleteSourceAfterSuccess
	}
	if r.IgnorePatterns != nil {
		rule.IgnorePatterns = slices.Clone(r.IgnorePatterns)
	} else if existing == nil {
		rule.IgnorePatterns = []string{}
	}
	if r.OverwriteMode != "" {
		rule.OverwriteMode = r.OverwriteMode
	}
	if r.StrmEnabled != nil {
		rule.StrmEnabled = *r.StrmEnabled
	}
	rule.LocalStrmPath = strings.TrimSpace(r.LocalStrmPath)
	if r.CustomStrmConfig != nil {
		rule.CustomStrmConfig = *r.CustomStrmConfig
	}
	rule.StrmBaseURL = strings.TrimSpace(r.StrmBaseURL)
	if r.StrmUrlPathMode != nil {
		rule.StrmUrlPathMode = *r.StrmUrlPathMode
	}
	rule.VideoExtsJSON = encodeOptionalJSONArray(r.VideoExtsJSON, r.VideoExts)
	rule.MetaExtsJSON = encodeOptionalJSONArray(r.MetaExtsJSON, r.MetaExts)
	rule.ExcludeNamesJSON = encodeOptionalJSONArray(r.ExcludeNamesJSON, r.ExcludeNames)
	rule.ExcludeNameRegexesJSON = encodeOptionalJSONArray(r.ExcludeNameRegexesJSON, r.ExcludeNameRegexes)
	if r.MinVideoSizeBytes != nil && *r.MinVideoSizeBytes >= 0 {
		sizeBytes := *r.MinVideoSizeBytes
		rule.MinVideoSizeBytes = &sizeBytes
	} else {
		rule.MinVideoSizeBytes = nil
	}
	if r.RefreshMediaServers != nil {
		rule.RefreshMediaServers = *r.RefreshMediaServers
	}
	return rule
}

// BindDirectoryUploadRequest 是 POST /api/directory-uploads/:id/bind 的请求体。
type BindDirectoryUploadRequest struct {
	SyncPathID uint `json:"sync_path_id"`
}

// Validate 校验绑定目标同步目录 ID。
func (r *BindDirectoryUploadRequest) Validate() error {
	if r.SyncPathID == 0 {
		return validation.New("sync_path_id", "sync_path_id 必须是正整数")
	}
	return validation.PositiveID("sync_path_id", r.SyncPathID)
}

// SetDirectoryUploadEnabledRequest 是 POST /api/directory-uploads/:id/enabled 的请求体。
type SetDirectoryUploadEnabledRequest struct {
	Enabled *bool `json:"enabled"`
}

// Validate 校验启停状态字段必须显式提供。
func (r *SetDirectoryUploadEnabledRequest) Validate() error {
	if r.Enabled == nil {
		return validation.New("enabled", "enabled 不能为空")
	}
	return nil
}

func validateOptionalJSONStringArray(field, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var parsed []string
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return validation.New(field, "必须是合法的 JSON 字符串数组")
	}
	switch field {
	case "video_exts_json", "meta_exts_json":
		if err := validation.ExtList(field, parsed, true); err != nil {
			return err
		}
	case "exclude_name_regexes_json":
		if err := validation.RegexList(field, parsed); err != nil {
			return err
		}
	}
	return nil
}

func encodeOptionalJSONArray(rawJSON string, items []string) string {
	if trimmed := strings.TrimSpace(rawJSON); trimmed != "" {
		return trimmed
	}
	if len(items) > 0 {
		encoded, err := json.Marshal(items)
		if err == nil {
			return string(encoded)
		}
	}
	return ""
}
