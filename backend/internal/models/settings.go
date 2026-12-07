package models

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/notificationmanager"
)

var V115Login bool

const (
	DefaultUploadThreads                  = 1
	MaxUploadThreads                      = 10
	MinBaiduPanApiQPS                     = 1
	MaxBaiduPanApiQPS                     = 10
	DefaultBaiduPanApiQPS                 = 3
	DefaultURLValidityCheckEnabled        = 1
	DefaultURLValidityCheckTimeoutSeconds = 3
	MaxURLValidityCheckTimeoutSeconds     = 9
)

type SettingThreads struct {
	DownloadThreads    int `form:"download_threads" json:"download_threads" binding:"required" gorm:"column:download_qps;default:1"`       // 下载 QPS
	UploadThreads      int `form:"upload_threads" json:"upload_threads" gorm:"default:1"`                                                  // 同时上传任务数
	FileDetailThreads  int `form:"file_detail_threads" json:"file_detail_threads" binding:"required" gorm:"column:v115_api_qps;default:3"` // 115 接口 QPS
	OpenlistQPS        int `form:"openlist_qps" json:"openlist_qps" binding:"required" gorm:"default:3"`                                   // OpenList QPS
	OpenlistRetry      int `form:"openlist_retry" json:"openlist_retry" binding:"required" gorm:"default:1"`                               // OpenList 重试次数
	OpenlistRetryDelay int `form:"openlist_retry_delay" json:"openlist_retry_delay" binding:"required" gorm:"default:60"`                  // OpenList 重试间隔，单位：秒
	FileListPageSize   int `form:"file_list_page_size" json:"file_list_page_size" gorm:"default:1150"`                                     // 115 文件列表每页查询数量，范围 100-1150
}

type SettingStrm struct {
	LocalProxy          int      `form:"local_proxy" json:"local_proxy" gorm:"column:local_proxy_enabled;default:0"`       // 是否使用本地代理，0 表示不使用，1 表示使用
	StrmBaseUrl         string   `form:"strm_base_url" json:"strm_base_url"`                                               // STRM 的基础 URL，用于生成网盘的流媒体播放地址
	Cron                string   `form:"cron" json:"cron" gorm:"column:cron_expression"`                                   // 定时任务表达式
	MinVideoSize        int64    `form:"min_video_size" json:"min_video_size" gorm:"column:min_video_size_mb"`             // 最小视频大小，单位 MB
	VideoExt            string   `json:"-" gorm:"column:video_exts_json"`                                                  // 视频文件扩展名，JSON 格式
	VideoExtArr         []string `json:"video_ext_arr" gorm:"-"`                                                           // 视频文件扩展名数组，不参与数据库操作，仅供前端使用
	MetaExt             string   `json:"-" gorm:"column:meta_exts_json"`                                                   // 元数据文件扩展名，JSON 格式
	MetaExtArr          []string `form:"meta_ext_arr" json:"meta_ext_arr" gorm:"-"`                                        // 元数据文件扩展名数组，不参与数据库操作，仅供前端使用
	ExcludeName         string   `json:"-" gorm:"column:exclude_names_json"`                                               // 排除的文件名，JSON 格式
	ExcludeNameArr      []string `form:"exclude_name_arr" json:"exclude_name_arr" gorm:"-"`                                // 排除的文件名数组，不参与数据库操作，仅供前端使用
	ExcludeNameRegex    string   `json:"-" gorm:"column:exclude_name_regexes_json;default:'[]'"`                           // 排除名称的正则表达式，JSON 格式
	ExcludeNameRegexArr []string `form:"exclude_name_regex_arr" json:"exclude_name_regex_arr" gorm:"-"`                    // 排除名称的正则表达式数组，保留原文
	UploadMeta          int      `form:"upload_meta" json:"upload_meta" gorm:"column:missing_meta_upload_mode;default:0"`  // 是否上传元数据，0 表示保留，1 表示上传，2 表示删除
	DownloadMeta        int      `form:"download_meta" json:"download_meta" gorm:"column:download_meta_enabled;default:0"` // 是否下载元数据，0 表示不下载，1 表示下载
	DeleteDir           int      `form:"delete_dir" json:"delete_dir" gorm:"column:prune_empty_dirs_enabled;default:1"`    // 是否删除空目录，0 表示不删除，1 表示删除
	AddPath             int      `form:"add_path" json:"add_path" gorm:"column:strm_url_path_mode;default:3"`              // STRM 链接路径模式，1 表示添加完整路径，2 表示只添加文件名，3 表示不添加路径
	CheckMetaMtime      int      `form:"check_meta_mtime" json:"check_meta_mtime" gorm:"default:0"`                        // 是否检查元数据文件修改时间，0 表示不检查，1 表示检查
}

// SyncPathStrm 与 SettingStrm 拥有完全一致的字段布局与 JSON Tag，
// 仅在 sync_paths 表将三项支持 -1 继承的列命名为 *_mode。
type SyncPathStrm struct {
	LocalProxy          int      `form:"local_proxy" json:"local_proxy" gorm:"column:local_proxy_mode;default:-1"`         // 是否使用本地代理，-1 表示使用 STRM 设置，0 表示不使用，1 表示使用
	StrmBaseUrl         string   `form:"strm_base_url" json:"strm_base_url"`                                               // STRM 的基础 URL，用于生成网盘的流媒体播放地址
	Cron                string   `form:"cron" json:"cron" gorm:"column:cron_expression"`                                   // 定时任务表达式
	MinVideoSize        int64    `form:"min_video_size" json:"min_video_size" gorm:"column:min_video_size_mb;default:-1"`  // 最小视频大小，单位 MB，-1 表示使用 STRM 设置
	VideoExt            string   `json:"-" gorm:"column:video_exts_json"`                                                  // 视频文件扩展名，JSON 格式
	VideoExtArr         []string `json:"video_ext_arr" gorm:"-"`                                                           // 视频文件扩展名数组，不参与数据库操作，仅供前端使用
	MetaExt             string   `json:"-" gorm:"column:meta_exts_json"`                                                   // 元数据文件扩展名，JSON 格式
	MetaExtArr          []string `form:"meta_ext_arr" json:"meta_ext_arr" gorm:"-"`                                        // 元数据文件扩展名数组，不参与数据库操作，仅供前端使用
	ExcludeName         string   `json:"-" gorm:"column:exclude_names_json"`                                               // 排除的文件名，JSON 格式
	ExcludeNameArr      []string `form:"exclude_name_arr" json:"exclude_name_arr" gorm:"-"`                                // 排除的文件名数组，不参与数据库操作，仅供前端使用
	ExcludeNameRegex    string   `json:"-" gorm:"column:exclude_name_regexes_json;default:'[]'"`                           // 排除名称的正则表达式，JSON 格式
	ExcludeNameRegexArr []string `form:"exclude_name_regex_arr" json:"exclude_name_regex_arr" gorm:"-"`                    // 排除名称的正则表达式数组，保留原文
	UploadMeta          int      `form:"upload_meta" json:"upload_meta" gorm:"column:missing_meta_upload_mode;default:-1"` // 是否上传元数据，-1 表示使用 STRM 设置，0 表示保留，1 表示上传，2 表示删除
	DownloadMeta        int      `form:"download_meta" json:"download_meta" gorm:"column:download_meta_mode;default:-1"`   // 是否下载元数据，-1 表示使用 STRM 设置，0 表示不下载，1 表示下载
	DeleteDir           int      `form:"delete_dir" json:"delete_dir" gorm:"column:prune_empty_dirs_mode;default:-1"`      // 是否删除空目录，-1 表示使用 STRM 设置，0 表示不删除，1 表示删除
	AddPath             int      `form:"add_path" json:"add_path" gorm:"column:strm_url_path_mode;default:-1"`             // STRM 链接路径模式，-1 表示使用 STRM 设置，1 表示添加完整路径，2 表示只添加文件名，3 表示不添加路径
	CheckMetaMtime      int      `form:"check_meta_mtime" json:"check_meta_mtime" gorm:"default:-1"`                       // 是否检查元数据文件修改时间，-1 表示使用 STRM 设置，0 表示不检查，1 表示检查
}

func (s SyncPathStrm) ToMap(isDb bool, isSetting bool) map[string]any {
	return SettingStrm(s).ToMap(isDb, isSetting)
}

func (s SyncPathStrm) EncodeArr() *SyncPathStrm {
	encoded := SettingStrm(s).EncodeArr()
	if encoded == nil {
		return nil
	}
	converted := SyncPathStrm(*encoded)
	return &converted
}

func (s SyncPathStrm) DecodeArr(isSetting bool) *SyncPathStrm {
	decoded := SettingStrm(s).DecodeArr(isSetting)
	if decoded == nil {
		return nil
	}
	converted := SyncPathStrm(*decoded)
	return &converted
}

type SettingUploadRapidWait struct {
	UploadRapidWaitEnabled         int   `form:"upload_rapid_wait_enabled" json:"upload_rapid_wait_enabled" gorm:"default:0"`                    // 是否启用秒传等待
	UploadRapidWaitTimeoutSeconds  int   `form:"upload_rapid_wait_timeout_seconds" json:"upload_rapid_wait_timeout_seconds" gorm:"default:0"`    // 秒传等待最大时长，单位秒
	UploadRapidWaitIntervalSeconds int   `form:"upload_rapid_wait_interval_seconds" json:"upload_rapid_wait_interval_seconds" gorm:"default:60"` // 秒传等待重试间隔，单位秒
	UploadRapidWaitMinSize         int64 `form:"upload_rapid_wait_min_size" json:"upload_rapid_wait_min_size" gorm:"default:0"`                  // 启用秒传等待的最小文件大小
	UploadRapidWaitForceSize       int64 `form:"upload_rapid_wait_force_size" json:"upload_rapid_wait_force_size" gorm:"default:0"`              // 强制等待到超时的文件大小阈值
	UploadRapidWaitSkipUpload      int   `form:"upload_rapid_wait_skip_upload" json:"upload_rapid_wait_skip_upload" gorm:"default:0"`            // 等待超时后是否跳过真实上传
}

type SettingURLValidityCheck struct {
	URLValidityCheckEnabled        int `form:"url_validity_check_enabled" json:"url_validity_check_enabled" gorm:"default:1"`                 // 是否启用 115 直链缓存有效性检查
	URLValidityCheckTimeoutSeconds int `form:"url_validity_check_timeout_seconds" json:"url_validity_check_timeout_seconds" gorm:"default:3"` // 115 直链缓存有效性检查总超时，单位秒
}

type SettingThreadAndRapidWait struct {
	SettingThreads
	SettingUploadRapidWait
	SettingURLValidityCheck
	BaiduPanApiQPS int `form:"baidupan_api_qps" json:"baidupan_api_qps"` // 百度网盘接口 QPS
}

type Settings struct {
	BaseModel
	SettingThreads
	SettingStrm
	SettingUploadRapidWait
	SettingURLValidityCheck
	MultiPlaybackEnabled int    `json:"multi_playback_enabled" gorm:"default:0"`                           // 是否启用 115 多端直链播放，仅作用于全局设置
	StrmPreloadEnabled   int    `json:"strm_preload_enabled" gorm:"default:0"`                             // 是否提前准备 STRM 播放链接，仅作用于全局设置
	HttpProxy            string `json:"http_proxy" gorm:"column:outbound_proxy_url;type:text"`             // 出站代理地址，支持 http、https、socks5 和 socks5h
	BaiduPanApiQPS       int    `json:"baidupan_api_qps" gorm:"column:baidupan_api_qps;default:3"`         // 百度网盘接口 QPS
	GithubMirrorURL      string `json:"github_mirror_url" gorm:"column:github_mirror_url;type:text"`       // 用户自定义 GitHub 更新加速镜像地址
	LogLevel             string `json:"log_level" gorm:"column:log_level;default:'info'"`                  // 运行期日志等级
	LogMaxSizeMB         int    `json:"log_max_size_mb" gorm:"column:log_max_size_mb;default:10"`          // 单个日志文件上限（MB）
	LogMaxBackups        int    `json:"log_max_backups" gorm:"column:log_max_backups;default:15"`          // 日志保留历史份数
	LogMaxAgeDays        int    `json:"log_max_age_days" gorm:"column:log_max_age_days;default:7"`         // 日志保留天数
	TrustedOriginsJSON   string `json:"trusted_origins_json" gorm:"column:trusted_origins_json;type:text"` // 受信任来源列表 JSON
	TrustedProxiesJSON   string `json:"trusted_proxies_json" gorm:"column:trusted_proxies_json;type:text"` // 受信任代理网段列表 JSON
	AuthServer           string `json:"auth_server" gorm:"column:auth_server;type:text"`                   // 旧 OAuth 授权中转地址
	NewAuthServer        string `json:"new_auth_server" gorm:"column:new_auth_server;type:text"`           // 新 OAuth 授权中转地址
	BaiduPanAppID        string `json:"baidupan_app_id" gorm:"column:baidupan_app_id;type:text"`           // 百度网盘应用 ID
	CacheSizeBytes       int    `json:"cache_size_bytes" gorm:"column:cache_size_bytes;default:20971520"`  // 内存缓存大小（字节，默认 20 MiB）
}

func (t SettingThreads) ToMap() map[string]any {
	return map[string]any{
		"download_qps":         t.DownloadThreads,
		"upload_threads":       t.UploadThreads,
		"v115_api_qps":         t.FileDetailThreads,
		"openlist_qps":         t.OpenlistQPS,
		"openlist_retry":       t.OpenlistRetry,
		"openlist_retry_delay": t.OpenlistRetryDelay,
		"file_list_page_size":  t.FileListPageSize,
	}
}

func (s SettingStrm) ToMap(isDb bool, isSetting bool) map[string]any {
	cronVal := s.Cron
	if cronVal == "" && isSetting {
		cronVal = helpers.DefaultStrmCron
	}
	strmBaseURL := strings.TrimSuffix(s.StrmBaseUrl, "/")
	if isDb {
		dataMap := map[string]any{
			"cron_expression":           cronVal,
			"min_video_size_mb":         s.MinVideoSize,
			"missing_meta_upload_mode":  s.UploadMeta,
			"strm_base_url":             strmBaseURL,
			"strm_url_path_mode":        s.AddPath,
			"check_meta_mtime":          s.CheckMetaMtime,
			"exclude_names_json":        s.ExcludeName,
			"exclude_name_regexes_json": s.ExcludeNameRegex,
			"meta_exts_json":            s.MetaExt,
			"video_exts_json":           s.VideoExt,
		}
		if isSetting {
			dataMap["local_proxy_enabled"] = s.LocalProxy
			dataMap["download_meta_enabled"] = s.DownloadMeta
			dataMap["prune_empty_dirs_enabled"] = s.DeleteDir
		} else {
			dataMap["local_proxy_mode"] = s.LocalProxy
			dataMap["download_meta_mode"] = s.DownloadMeta
			dataMap["prune_empty_dirs_mode"] = s.DeleteDir
		}
		return dataMap
	}

	dataMap := map[string]any{
		"cron":             cronVal,
		"min_video_size":   s.MinVideoSize,
		"delete_dir":       s.DeleteDir,
		"upload_meta":      s.UploadMeta,
		"download_meta":    s.DownloadMeta,
		"strm_base_url":    strmBaseURL,
		"add_path":         s.AddPath,
		"check_meta_mtime": s.CheckMetaMtime,
		"local_proxy":      s.LocalProxy,
	}
	if s.MetaExt != "" {
		dataMap["meta_ext_arr"] = s.MetaExtArr
	} else if isSetting {
		dataMap["meta_ext_arr"] = slices.Clone(helpers.DefaultStrmMetaExts)
	}
	if s.VideoExt != "" {
		dataMap["video_ext_arr"] = s.VideoExtArr
	} else if isSetting {
		dataMap["video_ext_arr"] = slices.Clone(helpers.DefaultStrmVideoExts)
	}
	if s.ExcludeName != "" {
		dataMap["exclude_name_arr"] = s.ExcludeNameArr
	} else {
		dataMap["exclude_name_arr"] = []string{}
	}
	if len(s.ExcludeNameRegexArr) > 0 {
		dataMap["exclude_name_regex_arr"] = s.ExcludeNameRegexArr
	} else {
		dataMap["exclude_name_regex_arr"] = []string{}
	}
	return dataMap
}

func (s SettingUploadRapidWait) ToMap() map[string]any {
	return map[string]any{
		"upload_rapid_wait_enabled":          s.UploadRapidWaitEnabled,
		"upload_rapid_wait_timeout_seconds":  s.UploadRapidWaitTimeoutSeconds,
		"upload_rapid_wait_interval_seconds": s.UploadRapidWaitIntervalSeconds,
		"upload_rapid_wait_min_size":         s.UploadRapidWaitMinSize,
		"upload_rapid_wait_force_size":       s.UploadRapidWaitForceSize,
		"upload_rapid_wait_skip_upload":      s.UploadRapidWaitSkipUpload,
	}
}

func (s SettingURLValidityCheck) ToMap() map[string]any {
	return map[string]any{
		"url_validity_check_enabled":         s.URLValidityCheckEnabled,
		"url_validity_check_timeout_seconds": s.URLValidityCheckTimeoutSeconds,
	}
}

func (s SettingThreadAndRapidWait) ToMap() map[string]any {
	dataMap := s.SettingThreads.ToMap()
	maps.Copy(dataMap, s.SettingUploadRapidWait.ToMap())
	maps.Copy(dataMap, s.SettingURLValidityCheck.ToMap())
	baiduQPS := s.BaiduPanApiQPS
	if baiduQPS <= 0 {
		baiduQPS = DefaultBaiduPanApiQPS
	}
	dataMap["baidupan_api_qps"] = baiduQPS
	return dataMap
}

func (s SettingStrm) EncodeArr() *SettingStrm {
	// 克隆切片后再原地转小写，避免多个并发调用方或快照共享底层数组引发数据竞争。
	if s.MetaExtArr != nil {
		s.MetaExtArr = slices.Clone(s.MetaExtArr)
		for i, v := range s.MetaExtArr {
			s.MetaExtArr[i] = strings.ToLower(v)
		}
	}
	if s.VideoExtArr != nil {
		s.VideoExtArr = slices.Clone(s.VideoExtArr)
		for i, v := range s.VideoExtArr {
			s.VideoExtArr[i] = strings.ToLower(v)
		}
	}
	if s.ExcludeNameArr != nil {
		s.ExcludeNameArr = slices.Clone(s.ExcludeNameArr)
		for i, v := range s.ExcludeNameArr {
			s.ExcludeNameArr[i] = strings.ToLower(v)
		}
	}
	metaExtStr, err := json.Marshal(s.MetaExtArr)
	if err != nil {
		helpers.AppLogger.Errorf("将元数据扩展名转换为 JSON 字符串失败：%v", err)
		return nil
	}
	videoExtStr, err := json.Marshal(s.VideoExtArr)
	if err != nil {
		helpers.AppLogger.Errorf("将视频扩展名转换为 JSON 字符串失败：%v", err)
		return nil
	}
	// 排除的名字
	excludeNameStr, err := json.Marshal(s.ExcludeNameArr)
	if err != nil {
		helpers.AppLogger.Errorf("将排除的名字转换为 JSON 字符串失败：%v", err)
		return nil
	}
	if s.ExcludeNameRegexArr == nil {
		s.ExcludeNameRegexArr = []string{}
	} else {
		s.ExcludeNameRegexArr = slices.Clone(s.ExcludeNameRegexArr)
	}
	excludeNameRegexStr, err := json.Marshal(s.ExcludeNameRegexArr)
	if err != nil {
		helpers.AppLogger.Errorf("将排除名称正则转换为 JSON 字符串失败：%v", err)
		return nil
	}
	s.ExcludeName = string(excludeNameStr)
	s.ExcludeNameRegex = string(excludeNameRegexStr)
	s.VideoExt = string(videoExtStr)
	s.MetaExt = string(metaExtStr)
	return &s
}

func (s SettingStrm) DecodeArr(isSetting bool) *SettingStrm {
	if s.MetaExt != "" {
		var metaExtArr []string
		if err := json.Unmarshal([]byte(s.MetaExt), &metaExtArr); err != nil {
			helpers.AppLogger.Errorf("将元数据扩展名转换为数组失败：%v", err)
			return nil
		}
		s.MetaExtArr = metaExtArr
	} else if s.MetaExtArr != nil {
		s.MetaExtArr = slices.Clone(s.MetaExtArr)
	}
	if len(s.MetaExtArr) == 0 && isSetting {
		s.MetaExtArr = slices.Clone(helpers.DefaultStrmMetaExts)
	}
	if s.VideoExt != "" {
		var videoExtArr []string
		if err := json.Unmarshal([]byte(s.VideoExt), &videoExtArr); err != nil {
			helpers.AppLogger.Errorf("将视频扩展名转换为数组失败：%v", err)
			return nil
		}
		s.VideoExtArr = videoExtArr
	} else if s.VideoExtArr != nil {
		s.VideoExtArr = slices.Clone(s.VideoExtArr)
	}
	if len(s.VideoExtArr) == 0 && isSetting {
		s.VideoExtArr = slices.Clone(helpers.DefaultStrmVideoExts)
	}
	if s.ExcludeName != "" {
		var excludeNameArr []string
		if err := json.Unmarshal([]byte(s.ExcludeName), &excludeNameArr); err != nil {
			helpers.AppLogger.Errorf("将排除的名字转换为数组失败：%v", err)
			return nil
		}
		s.ExcludeNameArr = excludeNameArr
	} else if s.ExcludeNameArr != nil {
		s.ExcludeNameArr = slices.Clone(s.ExcludeNameArr)
	}
	if len(s.ExcludeNameArr) == 0 {
		s.ExcludeNameArr = []string{}
	}
	if s.ExcludeNameRegex != "" {
		var excludeNameRegexArr []string
		if err := json.Unmarshal([]byte(s.ExcludeNameRegex), &excludeNameRegexArr); err != nil {
			helpers.AppLogger.Errorf("将排除名称正则转换为数组失败：%v", err)
			return nil
		}
		s.ExcludeNameRegexArr = excludeNameRegexArr
	} else if s.ExcludeNameRegexArr != nil {
		s.ExcludeNameRegexArr = slices.Clone(s.ExcludeNameRegexArr)
	}
	if len(s.ExcludeNameRegexArr) == 0 {
		s.ExcludeNameRegexArr = []string{}
	}
	if s.Cron == "" && isSetting {
		s.Cron = helpers.DefaultStrmCron
	}
	return &s
}

var SettingsGlobal = &Settings{}

// PlaybackSettingsSnapshot 保存同一次发布的播放模式和预加载代际。
type PlaybackSettingsSnapshot struct {
	LocalProxy           int
	MultiPlaybackEnabled bool
	PreloadEnabled       bool
	StrmBaseURL          string
	Generation           uint64
}

type playbackSettingsChangeHook struct {
	changed func(PlaybackSettingsSnapshot)
}

var playbackSettings atomic.Pointer[PlaybackSettingsSnapshot]
var playbackSettingsHook atomic.Pointer[playbackSettingsChangeHook]

// GetPlaybackSettingsSnapshot 返回不可变播放配置；首次加载前默认关闭预加载。
func GetPlaybackSettingsSnapshot() PlaybackSettingsSnapshot {
	if current := playbackSettings.Load(); current != nil {
		return *current
	}
	return PlaybackSettingsSnapshot{}
}

// SetPlaybackSettingsChangeHook 注册成功发布后的通知，回调在设置写锁外同步执行。
// 并发保存的通知可能交错，接收方应按 Generation 或最新快照处理。
func SetPlaybackSettingsChangeHook(changed func(PlaybackSettingsSnapshot)) {
	if changed == nil {
		playbackSettingsHook.Store(nil)
		return
	}
	playbackSettingsHook.Store(&playbackSettingsChangeHook{changed: changed})
}

func publishPlaybackSettingsLocked(settings *Settings) *PlaybackSettingsSnapshot {
	previous := playbackSettings.Load()
	next := PlaybackSettingsSnapshot{
		LocalProxy: settings.LocalProxy, MultiPlaybackEnabled: settings.MultiPlaybackEnabled == 1,
		PreloadEnabled: settings.StrmPreloadEnabled == 1, StrmBaseURL: settings.StrmBaseUrl, Generation: 1,
	}
	if previous != nil {
		if previous.LocalProxy == next.LocalProxy &&
			previous.MultiPlaybackEnabled == next.MultiPlaybackEnabled && previous.PreloadEnabled == next.PreloadEnabled &&
			previous.StrmBaseURL == next.StrmBaseURL {
			return nil
		}
		next.Generation = previous.Generation + 1
	}
	playbackSettings.Store(&next)
	return &next
}

func notifyPlaybackSettingsChanged(snapshot *PlaybackSettingsSnapshot) {
	if snapshot != nil {
		if hook := playbackSettingsHook.Load(); hook != nil {
			hook.changed(*snapshot)
		}
	}
}

// ResetRuntimeSettingsState 在写锁保护下清空运行期设置缓存，原地重置 SettingsGlobal 避免指针替换引发数据竞争。
func ResetRuntimeSettingsState() {
	_ = withSettingsWriteLock(func() error {
		if SettingsGlobal != nil {
			*SettingsGlobal = Settings{}
		}
		committedSettings.Store(nil)
		playbackSettings.Store(nil)
		V115Login = false
		return nil
	})
}

// GetPlaybackSettings 返回同一次发布的本地代理和多端播放配置。
func GetPlaybackSettings() (localProxy int, multiPlaybackEnabled bool) {
	current := GetPlaybackSettingsSnapshot()
	return current.LocalProxy, current.MultiPlaybackEnabled
}

// StrmSnapshot 返回独立的 STRM 设置副本，供解锁后的响应编码与配置比较使用。
func (settings *Settings) StrmSnapshot() (SettingStrm, int) {
	strm, multiPlaybackEnabled, _ := settings.StrmConfigSnapshot()
	return strm, multiPlaybackEnabled
}

// StrmConfigSnapshot 返回独立的 STRM 配置及两个全局开关。
func (settings *Settings) StrmConfigSnapshot() (SettingStrm, int, int) {
	settingsWriteMu.RLock()
	defer settingsWriteMu.RUnlock()
	strm := settings.SettingStrm
	strm.VideoExtArr = slices.Clone(strm.VideoExtArr)
	strm.MetaExtArr = slices.Clone(strm.MetaExtArr)
	strm.ExcludeNameArr = slices.Clone(strm.ExcludeNameArr)
	strm.ExcludeNameRegexArr = slices.Clone(strm.ExcludeNameRegexArr)
	return strm, settings.MultiPlaybackEnabled, settings.StrmPreloadEnabled
}

func (settings *Settings) ThreadAndRapidWait() SettingThreadAndRapidWait {
	baiduQPS := settings.BaiduPanApiQPS
	if baiduQPS <= 0 {
		baiduQPS = DefaultBaiduPanApiQPS
	}
	return SettingThreadAndRapidWait{
		SettingThreads:          settings.SettingThreads,
		SettingUploadRapidWait:  settings.SettingUploadRapidWait,
		SettingURLValidityCheck: settings.SettingURLValidityCheck,
		BaiduPanApiQPS:          baiduQPS,
	}
}

func (settings *Settings) UpdateStrm(req SettingStrm, multiPlaybackEnabled int, preloadEnabled ...*int) bool {
	if req.VideoExtArr == nil {
		req.VideoExtArr = []string{}
	}
	if req.MetaExtArr == nil {
		req.MetaExtArr = []string{}
	}
	strm := req.EncodeArr()
	if strm == nil {
		helpers.AppLogger.Errorf("编码 STRM 设置失败")
		return false
	}
	strm = strm.DecodeArr(true)
	if strm == nil {
		helpers.AppLogger.Errorf("解码 STRM 设置失败")
		return false
	}
	var snapshot *PlaybackSettingsSnapshot
	var previousPreload, nextPreload int
	_, err := runWithSettingsAdmission(context.Background(), func(admitCtx context.Context) ([]string, error) {
		writeErr := withSettingsWriteLock(func() error {
			// 使用副本，避免 GORM 在写库失败时改写运行时设置。
			updated := *settings
			updated.SettingStrm = *strm
			updated.MultiPlaybackEnabled = multiPlaybackEnabled
			if len(preloadEnabled) > 0 && preloadEnabled[0] != nil {
				updated.StrmPreloadEnabled = *preloadEnabled[0]
			}

			updateData := strm.ToMap(true, true)
			updateData["multi_playback_enabled"] = multiPlaybackEnabled
			updateData["strm_preload_enabled"] = updated.StrmPreloadEnabled
			if err := db.Db.WithContext(admitCtx).Model(&updated).Where("id = ?", settings.ID).Updates(updateData).Error; err != nil {
				return err
			}
			settings.SettingStrm = updated.SettingStrm
			settings.MultiPlaybackEnabled = updated.MultiPlaybackEnabled
			previousPreload = settings.StrmPreloadEnabled
			settings.StrmPreloadEnabled = updated.StrmPreloadEnabled
			nextPreload = updated.StrmPreloadEnabled
			settings.UpdatedAt = updated.UpdatedAt
			snapshot = publishPlaybackSettingsLocked(settings)
			PublishSettingsSnapshot(*settings)
			return nil
		})
		return nil, writeErr
	})
	if err != nil {
		helpers.AppLogger.Errorf("更新 STRM 设置失败：%v", err)
		return false
	}
	notifyPlaybackSettingsChanged(snapshot)
	if previousPreload != nextPreload {
		if nextPreload == 1 {
			helpers.AppLogger.Infof("STRM 预加载已开启")
		} else {
			helpers.AppLogger.Infof("STRM 预加载已关闭")
		}
	}
	return true
}

func LoadSettings() {
	if isSettingsRuntimeStarted() {
		if _, err := submitSettingsCommand(context.Background(), settingsCommand{kind: settingsReload}); err != nil {
			helpers.AppLogger.Errorf("加载设置失败：%v", err)
		}
		return
	}
	loadSettings()
}

func loadSettings() {
	var snapshot *PlaybackSettingsSnapshot
	_ = withSettingsWriteLock(func() error {
		var loaded Settings
		if err := db.Db.Take(&loaded).Error; err != nil {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("load settings failed: %v", err)
			}
			return err
		}
		strm := loaded.SettingStrm.DecodeArr(true)
		if strm == nil {
			return nil
		}
		loaded.SettingStrm = *strm
		if loaded.MinVideoSize == 104857600 {
			loaded.MinVideoSize = 100
			if err := db.Db.Save(&loaded).Error; err != nil {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Errorf("更新旧版 STRM 大小设置失败：%v", err)
				}
				return err
			}
		}
		if SettingsGlobal == nil {
			SettingsGlobal = &Settings{}
		}
		*SettingsGlobal = loaded
		publishLoadedSettings(loaded)
		snapshot = publishPlaybackSettingsLocked(SettingsGlobal)
		PublishSettingsSnapshot(loaded)
		helpers.ApplyDBLogSettings(loaded.LogLevel, loaded.LogMaxSizeMB, loaded.LogMaxBackups, loaded.LogMaxAgeDays)
		return nil
	})
	notifyPlaybackSettingsChanged(snapshot)
}

func InitNotificationManager() {
	if notificationmanager.GlobalEnhancedNotificationManager == nil {
		return
	}

	if err := notificationmanager.GlobalEnhancedNotificationManager.LoadChannels(); err != nil {
		helpers.AppLogger.Warnf("加载通知渠道失败：%v", err)
	}
}

// GetFileListPageSize 获取 115 文件列表每页查询数量
// 如果配置不存在或不在范围内（100-1150），返回默认值 1150
func GetFileListPageSize() int {
	return GetThreadSettingsSnapshot().GetFileListPageSize()
}

// GetFileListPageSize 使用当前线程配置副本解析分页上限。
func (settings SettingThreads) GetFileListPageSize() int {
	pageSize := settings.FileListPageSize
	if pageSize < 100 || pageSize > 1150 {
		return 1150
	}
	return pageSize
}

// IsURLValidityCheckEnabled 返回 115 直链缓存有效性检查是否启用。
func IsURLValidityCheckEnabled() bool {
	return GetThreadSettingsSnapshot().URLValidityCheckEnabled == 1
}

// URLValidityCheckTimeout 返回 115 直链缓存有效性检查总超时。
func URLValidityCheckTimeout() time.Duration {
	timeoutSeconds := DefaultURLValidityCheckTimeoutSeconds
	current := GetThreadSettingsSnapshot()
	if current.URLValidityCheckTimeoutSeconds >= 1 {
		timeoutSeconds = min(current.URLValidityCheckTimeoutSeconds, MaxURLValidityCheckTimeoutSeconds)
	}
	return time.Duration(timeoutSeconds) * time.Second
}
