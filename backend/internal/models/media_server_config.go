package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"gorm.io/gorm"

	"qmediasync/internal/validation"
)

const (
	// CustomAssetKindInline 表示内联脚本或样式代码。
	CustomAssetKindInline = "inline"
	// CustomAssetKindURL 表示外部脚本或样式链接。
	CustomAssetKindURL = "url"

	// CustomAssetTypeJS 表示 JavaScript 资源。
	CustomAssetTypeJS = "js"
	// CustomAssetTypeCSS 表示 CSS 样式资源。
	CustomAssetTypeCSS = "css"

	// MaxCustomAssetCount 表示允许保存的自定义资源最大条目数。
	MaxCustomAssetCount = 64
	// MaxCustomAssetNameLength 表示单个自定义资源名称最大长度（字符数）。
	MaxCustomAssetNameLength = 128
	// MaxCustomAssetItemBytes 表示单个自定义资源内容最大字节数（512 KiB）。
	MaxCustomAssetItemBytes = 512 * 1024
	// MaxCustomAssetTotalBytes 表示全部自定义资源内容总大小上限（2 MiB）。
	MaxCustomAssetTotalBytes = 2 * 1024 * 1024
	// MaxProxyCacheDays 表示 Emby 302 缓存过期时间允许的最大天数（365 天）。
	MaxProxyCacheDays = 365
)

// EmbyProxyOptions 表示持久化在 media_server_configs.proxy_options_json 中的 Emby 302 运行参数。
type EmbyProxyOptions struct {
	InsecureSkipVerify bool   `json:"insecure_skip_verify"`
	ImagesOriginal     bool   `json:"images_original"`
	ImagesQuality      int    `json:"images_quality"`
	DownloadStrategy   string `json:"download_strategy"`
	ProxyErrorStrategy string `json:"proxy_error_strategy"`
	ResortRandomItems  bool   `json:"resort_random_items"`
	CacheEnable        bool   `json:"cache_enable"`
	CacheExpired       string `json:"cache_expired"`
	LocalMediaRoot     string `json:"local_media_root"`
}

// EmbyProxyOptionsPatch 表示 Emby 302 运行参数的部分更新补丁；nil 字段表示保留现有持久化值。
type EmbyProxyOptionsPatch struct {
	InsecureSkipVerify *bool   `json:"insecure_skip_verify"`
	ImagesOriginal     *bool   `json:"images_original"`
	ImagesQuality      *int    `json:"images_quality"`
	DownloadStrategy   *string `json:"download_strategy"`
	ProxyErrorStrategy *string `json:"proxy_error_strategy"`
	ResortRandomItems  *bool   `json:"resort_random_items"`
	CacheEnable        *bool   `json:"cache_enable"`
	CacheExpired       *string `json:"cache_expired"`
	LocalMediaRoot     *string `json:"local_media_root"`
}

// Validate 校验补丁中显式提供的 Emby 302 运行参数字段。
func (p *EmbyProxyOptionsPatch) Validate() error {
	if p == nil {
		return nil
	}
	if p.ImagesQuality != nil {
		if *p.ImagesQuality < 1 || *p.ImagesQuality > 100 {
			return fmt.Errorf("图片质量必须在 1 到 100 之间：%d", *p.ImagesQuality)
		}
	}
	if p.DownloadStrategy != nil {
		switch strings.TrimSpace(*p.DownloadStrategy) {
		case "direct", "origin", "403":
		default:
			return fmt.Errorf("不支持的下载策略：%q", *p.DownloadStrategy)
		}
	}
	if p.ProxyErrorStrategy != nil {
		switch strings.TrimSpace(*p.ProxyErrorStrategy) {
		case "origin", "reject":
		default:
			return fmt.Errorf("不支持的代理异常处理策略：%q", *p.ProxyErrorStrategy)
		}
	}
	if p.CacheExpired != nil {
		if !isValidProxyCacheDuration(strings.TrimSpace(*p.CacheExpired)) {
			return fmt.Errorf("无效的缓存过期时间：%q，仅支持正整数加 s/m/h/d 单位", *p.CacheExpired)
		}
	}
	return nil
}

// ApplyTo 将非空补丁字段合并到基础运行参数之上，保留省略字段并规范化结果。
func (p *EmbyProxyOptionsPatch) ApplyTo(base EmbyProxyOptions) EmbyProxyOptions {
	merged := NormalizeEmbyProxyOptions(base)
	if p == nil {
		return merged
	}
	if p.InsecureSkipVerify != nil {
		merged.InsecureSkipVerify = *p.InsecureSkipVerify
	}
	if p.ImagesOriginal != nil {
		merged.ImagesOriginal = *p.ImagesOriginal
	}
	if p.ImagesQuality != nil {
		merged.ImagesQuality = *p.ImagesQuality
	}
	if p.DownloadStrategy != nil {
		merged.DownloadStrategy = *p.DownloadStrategy
	}
	if p.ProxyErrorStrategy != nil {
		merged.ProxyErrorStrategy = *p.ProxyErrorStrategy
	}
	if p.ResortRandomItems != nil {
		merged.ResortRandomItems = *p.ResortRandomItems
	}
	if p.CacheEnable != nil {
		merged.CacheEnable = *p.CacheEnable
	}
	if p.CacheExpired != nil {
		merged.CacheExpired = *p.CacheExpired
	}
	if p.LocalMediaRoot != nil {
		merged.LocalMediaRoot = *p.LocalMediaRoot
	}
	return NormalizeEmbyProxyOptions(merged)
}

// CustomAssetItem 表示持久化在 media_server_configs.custom_assets_json 中的 Emby 302 自定义脚本或样式项。
type CustomAssetItem struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Content   string `json:"content"`
	Enabled   bool   `json:"enabled"`
	AssetType string `json:"asset_type"`
}

// DefaultEmbyProxyOptions 返回 Emby 302 代理运行参数的默认配置。
func DefaultEmbyProxyOptions() EmbyProxyOptions {
	return EmbyProxyOptions{
		InsecureSkipVerify: false,
		ImagesOriginal:     false,
		ImagesQuality:      100,
		DownloadStrategy:   "direct",
		ProxyErrorStrategy: "origin",
		ResortRandomItems:  true,
		CacheEnable:        false,
		CacheExpired:       "1d",
		LocalMediaRoot:     "/",
	}
}

// NormalizeEmbyProxyOptions 为空值字段补齐默认值并清理首尾空白。
func NormalizeEmbyProxyOptions(opts EmbyProxyOptions) EmbyProxyOptions {
	defaults := DefaultEmbyProxyOptions()
	if opts.ImagesQuality == 0 {
		opts.ImagesQuality = defaults.ImagesQuality
	}
	opts.DownloadStrategy = strings.TrimSpace(opts.DownloadStrategy)
	if opts.DownloadStrategy == "" {
		opts.DownloadStrategy = defaults.DownloadStrategy
	}
	opts.ProxyErrorStrategy = strings.TrimSpace(opts.ProxyErrorStrategy)
	if opts.ProxyErrorStrategy == "" {
		opts.ProxyErrorStrategy = defaults.ProxyErrorStrategy
	}
	opts.CacheExpired = strings.TrimSpace(opts.CacheExpired)
	if opts.CacheExpired == "" {
		opts.CacheExpired = defaults.CacheExpired
	}
	opts.LocalMediaRoot = strings.TrimSpace(opts.LocalMediaRoot)
	if opts.LocalMediaRoot == "" {
		opts.LocalMediaRoot = defaults.LocalMediaRoot
	}
	return opts
}

// ValidateEmbyProxyOptions 校验 Emby 302 代理运行参数的合法性。
func ValidateEmbyProxyOptions(opts EmbyProxyOptions) error {
	if opts.ImagesQuality < 1 || opts.ImagesQuality > 100 {
		return fmt.Errorf("图片质量必须在 1 到 100 之间：%d", opts.ImagesQuality)
	}
	switch opts.DownloadStrategy {
	case "direct", "origin", "403":
	default:
		return fmt.Errorf("不支持的下载策略：%q", opts.DownloadStrategy)
	}
	switch opts.ProxyErrorStrategy {
	case "origin", "reject":
	default:
		return fmt.Errorf("不支持的代理异常处理策略：%q", opts.ProxyErrorStrategy)
	}
	if !isValidProxyCacheDuration(opts.CacheExpired) {
		return fmt.Errorf("无效的缓存过期时间：%q，仅支持正整数加 s/m/h/d 单位", opts.CacheExpired)
	}
	return nil
}

func isValidProxyCacheDuration(raw string) bool {
	if len(raw) < 2 {
		return false
	}
	unit := raw[len(raw)-1]
	var maxValue int
	switch unit {
	case 's':
		maxValue = MaxProxyCacheDays * 86400
	case 'm':
		maxValue = MaxProxyCacheDays * 1440
	case 'h':
		maxValue = MaxProxyCacheDays * 24
	case 'd':
		maxValue = MaxProxyCacheDays
	default:
		return false
	}
	value, err := strconv.Atoi(raw[:len(raw)-1])
	return err == nil && value > 0 && value <= maxValue
}

// ParseEmbyProxyOptions 解析 proxy_options_json；空字符串返回默认值，部分字段省略时沿用默认值。
func ParseEmbyProxyOptions(raw string) (EmbyProxyOptions, error) {
	opts := DefaultEmbyProxyOptions()
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return opts, nil
	}
	if err := json.Unmarshal([]byte(trimmed), &opts); err != nil {
		return EmbyProxyOptions{}, fmt.Errorf("解析 Emby 302 运行参数失败：%w", err)
	}
	opts = NormalizeEmbyProxyOptions(opts)
	if err := ValidateEmbyProxyOptions(opts); err != nil {
		return EmbyProxyOptions{}, err
	}
	return opts, nil
}

// MarshalEmbyProxyOptions 校验并序列化 Emby 302 运行参数为 JSON 字符串。
func MarshalEmbyProxyOptions(opts EmbyProxyOptions) (string, error) {
	opts = NormalizeEmbyProxyOptions(opts)
	if err := ValidateEmbyProxyOptions(opts); err != nil {
		return "", err
	}
	data, err := json.Marshal(opts)
	if err != nil {
		return "", fmt.Errorf("编码 Emby 302 运行参数失败：%w", err)
	}
	return string(data), nil
}

// ValidateCustomAssetItem 校验单个自定义脚本或样式资产项。
func ValidateCustomAssetItem(item CustomAssetItem) error {
	name := strings.TrimSpace(item.Name)
	if name == "" {
		return errors.New("自定义资源名称不能为空")
	}
	if len([]rune(name)) > MaxCustomAssetNameLength {
		return fmt.Errorf("自定义资源名称长度不能超过 %d 个字符", MaxCustomAssetNameLength)
	}
	kind := strings.TrimSpace(item.Kind)
	switch kind {
	case CustomAssetKindInline, CustomAssetKindURL:
	default:
		return fmt.Errorf("不支持的自定义资源类型：%q", item.Kind)
	}
	assetType := strings.TrimSpace(item.AssetType)
	switch assetType {
	case CustomAssetTypeJS, CustomAssetTypeCSS:
	default:
		return fmt.Errorf("不支持的自定义资源格式：%q", item.AssetType)
	}
	trimmedContent := strings.TrimSpace(item.Content)
	if trimmedContent == "" {
		return errors.New("自定义资源内容不能为空")
	}
	if len(item.Content) > MaxCustomAssetItemBytes {
		return fmt.Errorf("单个自定义资源内容不能超过 %d KiB", MaxCustomAssetItemBytes/1024)
	}
	if kind == CustomAssetKindURL {
		parsed, err := url.Parse(trimmedContent)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return errors.New("外部链接类型的自定义资源必须是有效的 http:// 或 https:// URL")
		}
		if err := validation.PortInRange("content", parsed); err != nil {
			return errors.New("外部链接端口必须在 1-65535 之间")
		}
	}
	return nil
}

// ValidateCustomAssets 校验自定义脚本与样式列表的数量、总大小及逐项合法性。
func ValidateCustomAssets(items []CustomAssetItem) error {
	if len(items) > MaxCustomAssetCount {
		return fmt.Errorf("自定义资源数量不能超过 %d 项", MaxCustomAssetCount)
	}
	totalBytes := 0
	for i, item := range items {
		if err := ValidateCustomAssetItem(item); err != nil {
			return fmt.Errorf("第 %d 项自定义资源无效：%w", i+1, err)
		}
		totalBytes += len(item.Content)
		if totalBytes > MaxCustomAssetTotalBytes {
			return fmt.Errorf("自定义资源总大小不能超过 %d MiB", MaxCustomAssetTotalBytes/(1024*1024))
		}
	}
	return nil
}

// NormalizeCustomAssets 规范化自定义资源列表中的类型、名称与链接首尾空白。
func NormalizeCustomAssets(items []CustomAssetItem) []CustomAssetItem {
	if len(items) == 0 {
		return []CustomAssetItem{}
	}
	normalized := make([]CustomAssetItem, len(items))
	for i, item := range items {
		item.Name = strings.TrimSpace(item.Name)
		item.Kind = strings.TrimSpace(item.Kind)
		item.AssetType = strings.TrimSpace(item.AssetType)
		if item.Kind == CustomAssetKindURL {
			item.Content = strings.TrimSpace(item.Content)
		}
		normalized[i] = item
	}
	return normalized
}

// ParseCustomAssets 解析 custom_assets_json；空字符串返回空切片。
func ParseCustomAssets(raw string) ([]CustomAssetItem, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []CustomAssetItem{}, nil
	}
	var items []CustomAssetItem
	if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
		return nil, fmt.Errorf("解析 Emby 302 自定义资源失败：%w", err)
	}
	if items == nil {
		return []CustomAssetItem{}, nil
	}
	if err := ValidateCustomAssets(items); err != nil {
		return nil, err
	}
	return items, nil
}

// MarshalCustomAssets 校验并序列化自定义脚本与样式资产列表为 JSON 字符串。
func MarshalCustomAssets(items []CustomAssetItem) (string, error) {
	if len(items) == 0 {
		return "[]", nil
	}
	normalized := NormalizeCustomAssets(items)
	if err := ValidateCustomAssets(normalized); err != nil {
		return "", err
	}
	data, err := json.Marshal(normalized)
	if err != nil {
		return "", fmt.Errorf("编码 Emby 302 自定义资源失败：%w", err)
	}
	return string(data), nil
}

// ParseEmbyPathMappingsJSON 解码媒体库路径映射 JSON；空字符串返回空切片，损坏内容返回错误。
func ParseEmbyPathMappingsJSON(raw string) ([]EmbyPathMapping, error) {
	if raw == "" {
		return []EmbyPathMapping{}, nil
	}
	var mappings []EmbyPathMapping
	if err := json.Unmarshal([]byte(raw), &mappings); err != nil {
		return nil, fmt.Errorf("读取媒体库路径映射失败：%w", err)
	}
	if mappings == nil {
		return []EmbyPathMapping{}, nil
	}
	return mappings, nil
}

// MediaServerConfig 是 Emby 与 Jellyfin 共用的统一媒体服务器配置表（media_server_configs）。
type MediaServerConfig struct {
	BaseModel
	MediaServerType           MediaServerType   `json:"media_server_type" gorm:"column:media_server_type;size:16;uniqueIndex:idx_media_server_configs_type;not null"`
	ServerURL                 string            `json:"server_url" gorm:"column:server_url;type:text"`
	APIKey                    string            `json:"api_key" gorm:"column:api_key;type:text"`
	LastSyncedAt              int64             `json:"last_synced_at" gorm:"column:last_synced_at;default:0"`
	Enabled                   bool              `json:"enabled" gorm:"column:enabled;default:false"`
	SyncEnabled               bool              `json:"sync_enabled" gorm:"column:sync_enabled;default:false"`
	SyncAllLibraries          bool              `json:"sync_all_libraries" gorm:"column:sync_all_libraries;default:false"`
	DeleteNetdiskEnabled      bool              `json:"delete_netdisk_enabled" gorm:"column:delete_netdisk_enabled;default:false"`
	RefreshLibraryEnabled     bool              `json:"refresh_library_enabled" gorm:"column:refresh_library_enabled;default:false"`
	MediaNotificationEnabled  bool              `json:"media_notification_enabled" gorm:"column:media_notification_enabled;default:false"`
	ExtractMediaInfoEnabled   bool              `json:"extract_media_info_enabled" gorm:"column:extract_media_info_enabled;default:false"`
	WebhookAuthEnabled        bool              `json:"webhook_auth_enabled" gorm:"column:webhook_auth_enabled;default:false"`
	DailyFirstFullSyncEnabled bool              `json:"daily_first_full_sync_enabled" gorm:"column:daily_first_full_sync_enabled;default:false"`
	PlaybackOverviewEnabled   bool              `json:"playback_overview_enabled" gorm:"column:playback_overview_enabled;default:false"`
	PlaybackProgressEnabled   bool              `json:"playback_progress_enabled" gorm:"column:playback_progress_enabled;default:false"`
	SyncCron                  string            `json:"sync_cron" gorm:"column:sync_cron;type:text;default:'0 * * * *'"`
	LastFullSyncAt            int64             `json:"last_full_sync_at" gorm:"column:last_full_sync_at;index;default:0"`
	LastIncrementalSyncAt     int64             `json:"last_incremental_sync_at" gorm:"column:last_incremental_sync_at;index;default:0"`
	LastSavedCursorAt         int64             `json:"last_saved_cursor_at" gorm:"column:last_saved_cursor_at;index;default:0"`
	LastProcessedCount        int64             `json:"last_processed_count" gorm:"column:last_processed_count;default:0"`
	LastSuccessSyncMode       string            `json:"last_success_sync_mode" gorm:"column:last_success_sync_mode;size:32;default:''"`
	LastError                 string            `json:"last_error" gorm:"column:last_error;type:text"`
	IsRunning                 bool              `json:"is_running" gorm:"column:is_running;default:false"`
	SyncMode                  string            `json:"sync_mode" gorm:"column:sync_mode;size:32;index;default:'idle'"`
	StartedAt                 int64             `json:"started_at" gorm:"column:started_at;index;default:0"`
	SelectedLibraries         string            `json:"selected_libraries" gorm:"column:selected_libraries;type:text;default:'[]'"`
	PathMappings              []EmbyPathMapping `json:"path_mappings" gorm:"-"`
	PathMappingsJSON          string            `json:"-" gorm:"column:path_mappings_json;type:text;default:'[]'"`
	ProxyOptionsJSON          string            `json:"proxy_options_json" gorm:"column:proxy_options_json;type:text"`
	CustomAssetsJSON          string            `json:"custom_assets_json" gorm:"column:custom_assets_json;type:text"`
}

func (*MediaServerConfig) TableName() string {
	return "media_server_configs"
}

// AfterFind 解码路径映射并规范化同步模式；损坏配置不能被当作空配置覆盖。
func (c *MediaServerConfig) AfterFind(_ *gorm.DB) error {
	mappings, err := ParseEmbyPathMappingsJSON(c.PathMappingsJSON)
	if err != nil {
		return err
	}
	c.PathMappings = mappings
	NormalizeEmbySyncMode(c)
	return nil
}

// AfterSave 在媒体服务器配置保存或更新后使下载启用态缓存失效。
func (c *MediaServerConfig) AfterSave(_ *gorm.DB) error {
	InvalidateMediaLibraryDownloadEnabledCache()
	return nil
}

// AfterDelete 在媒体服务器配置删除后使下载启用态缓存失效。
func (c *MediaServerConfig) AfterDelete(_ *gorm.DB) error {
	InvalidateMediaLibraryDownloadEnabledCache()
	return nil
}

// Update 按当前媒体服务器类型更新部分字段。
func (c *MediaServerConfig) Update(updates map[string]any) error {
	return UpdateMediaLibraryConfig(c.MediaServerType, updates)
}

// GetProxyOptions 解析当前配置中的 Emby 302 运行参数。
func (c *MediaServerConfig) GetProxyOptions() (EmbyProxyOptions, error) {
	if c == nil {
		return DefaultEmbyProxyOptions(), nil
	}
	return ParseEmbyProxyOptions(c.ProxyOptionsJSON)
}

// SetProxyOptions 校验并写入 Emby 302 运行参数 JSON。
func (c *MediaServerConfig) SetProxyOptions(opts EmbyProxyOptions) error {
	encoded, err := MarshalEmbyProxyOptions(opts)
	if err != nil {
		return err
	}
	c.ProxyOptionsJSON = encoded
	return nil
}

// GetCustomAssets 解析当前配置中的自定义脚本与样式列表。
func (c *MediaServerConfig) GetCustomAssets() ([]CustomAssetItem, error) {
	if c == nil {
		return []CustomAssetItem{}, nil
	}
	return ParseCustomAssets(c.CustomAssetsJSON)
}

// SetCustomAssets 校验并写入自定义脚本与样式列表 JSON。
func (c *MediaServerConfig) SetCustomAssets(items []CustomAssetItem) error {
	encoded, err := MarshalCustomAssets(items)
	if err != nil {
		return err
	}
	c.CustomAssetsJSON = encoded
	return nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
