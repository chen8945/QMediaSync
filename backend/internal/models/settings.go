package models

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/logging"
	"qmediasync/internal/providers/tmdb"
	"qmediasync/internal/validation"
)

const (
	DefaultUploadThreads                     = 1
	MaxUploadThreads                         = 10
	MinBaiduPanApiQPS                        = 1
	MaxBaiduPanApiQPS                        = 10
	DefaultBaiduPanApiQPS                    = 3
	DefaultUploadRapidWaitIntervalSeconds    = 60
	DefaultUploadRapidWaitMaxIntervalSeconds = 900
	DefaultUploadRapidWaitTimeoutSeconds     = 1800
	DefaultUploadRapidWaitMaxAttempts        = 5
	DefaultURLValidityCheckEnabled           = 1
	DefaultURLValidityCheckTimeoutSeconds    = 3
	MaxURLValidityCheckTimeoutSeconds        = 9
	DEFAULT_LOCAL_MAX_THREADS                = 5
	DefaultUpdateCheckCron                   = "0 5 * * *"
)

var defaultTrustedProxyCIDRs = []string{
	"127.0.0.1/8",
	"::1/128",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"fc00::/7",
}

type SettingThreads struct {
	DownloadThreads           int `form:"download_threads" json:"download_threads" binding:"required" gorm:"column:download_qps;default:1"`                                          // 下载 QPS
	UploadThreads             int `form:"upload_threads" json:"upload_threads" gorm:"default:1"`                                                                                     // 同时上传任务数
	FileDetailThreads         int `form:"file_detail_threads" json:"file_detail_threads" binding:"required" gorm:"column:v115_api_qps;default:3"`                                    // 115 接口 QPS
	OpenlistQPS               int `form:"openlist_qps" json:"openlist_qps" binding:"required" gorm:"default:3"`                                                                      // OpenList QPS
	OpenlistRetry             int `form:"openlist_retry" json:"openlist_retry" binding:"required" gorm:"default:1"`                                                                  // OpenList 重试次数
	OpenlistRetryDelaySeconds int `form:"openlist_retry_delay_seconds" json:"openlist_retry_delay_seconds" binding:"required" gorm:"column:openlist_retry_delay_seconds;default:60"` // OpenList 重试间隔，单位：秒
	FileListPageSize          int `form:"file_list_page_size" json:"file_list_page_size" gorm:"default:1150"`                                                                        // 115 文件列表每页查询数量，范围 100-1150
}

type SettingStrm struct {
	LocalProxy          int      `form:"local_proxy" json:"local_proxy" gorm:"column:local_proxy_enabled;default:0"`          // 是否使用本地代理，0 表示不使用，1 表示使用
	StrmBaseUrl         string   `form:"strm_base_url" json:"strm_base_url"`                                                  // STRM 的基础 URL，用于生成网盘的流媒体播放地址
	Cron                string   `form:"cron" json:"cron" gorm:"column:cron_expression"`                                      // 定时任务表达式
	MinVideoSizeBytes   int64    `form:"min_video_size_bytes" json:"min_video_size_bytes" gorm:"column:min_video_size_bytes"` // 最小视频大小，单位字节
	VideoExt            string   `json:"-" gorm:"column:video_exts_json"`                                                     // 视频文件扩展名，JSON 格式
	VideoExtArr         []string `json:"video_ext_arr" gorm:"-"`                                                              // 视频文件扩展名数组，不参与数据库操作，仅供前端使用
	MetaExt             string   `json:"-" gorm:"column:meta_exts_json"`                                                      // 元数据文件扩展名，JSON 格式
	MetaExtArr          []string `form:"meta_ext_arr" json:"meta_ext_arr" gorm:"-"`                                           // 元数据文件扩展名数组，不参与数据库操作，仅供前端使用
	ExcludeName         string   `json:"-" gorm:"column:exclude_names_json"`                                                  // 排除的文件名，JSON 格式
	ExcludeNameArr      []string `form:"exclude_name_arr" json:"exclude_name_arr" gorm:"-"`                                   // 排除的文件名数组，不参与数据库操作，仅供前端使用
	ExcludeNameRegex    string   `json:"-" gorm:"column:exclude_name_regexes_json;default:'[]'"`                              // 排除名称的正则表达式，JSON 格式
	ExcludeNameRegexArr []string `form:"exclude_name_regex_arr" json:"exclude_name_regex_arr" gorm:"-"`                       // 排除名称的正则表达式数组，保留原文
	UploadMeta          int      `form:"upload_meta" json:"upload_meta" gorm:"column:missing_meta_upload_mode;default:0"`     // 是否上传元数据，0 表示保留，1 表示上传，2 表示删除
	DownloadMeta        int      `form:"download_meta" json:"download_meta" gorm:"column:download_meta_enabled;default:0"`    // 是否下载元数据，0 表示不下载，1 表示下载
	DeleteDir           int      `form:"delete_dir" json:"delete_dir" gorm:"column:prune_empty_dirs_enabled;default:1"`       // 是否删除空目录，0 表示不删除，1 表示删除
	AddPath             int      `form:"add_path" json:"add_path" gorm:"column:strm_url_path_mode;default:3"`                 // STRM 链接路径模式，1 表示添加完整路径，2 表示只添加文件名，3 表示不添加路径
	CheckMetaMtime      int      `form:"check_meta_mtime" json:"check_meta_mtime" gorm:"default:0"`                           // 是否检查元数据文件修改时间，0 表示不检查，1 表示检查
}

// SyncPathStrm 与 SettingStrm 拥有完全一致的字段布局与 JSON Tag，
// 仅在 sync_paths 表将三项支持 -1 继承的列命名为 *_mode。
type SyncPathStrm struct {
	LocalProxy          int      `form:"local_proxy" json:"local_proxy" gorm:"column:local_proxy_mode;default:-1"`                       // 是否使用本地代理，-1 表示使用 STRM 设置，0 表示不使用，1 表示使用
	StrmBaseUrl         string   `form:"strm_base_url" json:"strm_base_url"`                                                             // STRM 的基础 URL，用于生成网盘的流媒体播放地址
	Cron                string   `form:"cron" json:"cron" gorm:"column:cron_expression"`                                                 // 定时任务表达式
	MinVideoSizeBytes   int64    `form:"min_video_size_bytes" json:"min_video_size_bytes" gorm:"column:min_video_size_bytes;default:-1"` // 最小视频大小，单位字节，-1 表示继承全局 STRM 设置
	VideoExt            string   `json:"-" gorm:"column:video_exts_json"`                                                                // 视频文件扩展名，JSON 格式
	VideoExtArr         []string `json:"video_ext_arr" gorm:"-"`                                                                         // 视频文件扩展名数组，不参与数据库操作，仅供前端使用
	MetaExt             string   `json:"-" gorm:"column:meta_exts_json"`                                                                 // 元数据文件扩展名，JSON 格式
	MetaExtArr          []string `form:"meta_ext_arr" json:"meta_ext_arr" gorm:"-"`                                                      // 元数据文件扩展名数组，不参与数据库操作，仅供前端使用
	ExcludeName         string   `json:"-" gorm:"column:exclude_names_json"`                                                             // 排除的文件名，JSON 格式
	ExcludeNameArr      []string `form:"exclude_name_arr" json:"exclude_name_arr" gorm:"-"`                                              // 排除的文件名数组，不参与数据库操作，仅供前端使用
	ExcludeNameRegex    string   `json:"-" gorm:"column:exclude_name_regexes_json;default:'[]'"`                                         // 排除名称的正则表达式，JSON 格式
	ExcludeNameRegexArr []string `form:"exclude_name_regex_arr" json:"exclude_name_regex_arr" gorm:"-"`                                  // 排除名称的正则表达式数组，保留原文
	UploadMeta          int      `form:"upload_meta" json:"upload_meta" gorm:"column:missing_meta_upload_mode;default:-1"`               // 是否上传元数据，-1 表示使用 STRM 设置，0 表示保留，1 表示上传，2 表示删除
	DownloadMeta        int      `form:"download_meta" json:"download_meta" gorm:"column:download_meta_mode;default:-1"`                 // 是否下载元数据，-1 表示使用 STRM 设置，0 表示不下载，1 表示下载
	DeleteDir           int      `form:"delete_dir" json:"delete_dir" gorm:"column:prune_empty_dirs_mode;default:-1"`                    // 是否删除空目录，-1 表示使用 STRM 设置，0 表示不删除，1 表示删除
	AddPath             int      `form:"add_path" json:"add_path" gorm:"column:strm_url_path_mode;default:-1"`                           // STRM 链接路径模式，-1 表示使用 STRM 设置，1 表示添加完整路径，2 表示只添加文件名，3 表示不添加路径
	CheckMetaMtime      int      `form:"check_meta_mtime" json:"check_meta_mtime" gorm:"default:-1"`                                     // 是否检查元数据文件修改时间，-1 表示使用 STRM 设置，0 表示不检查，1 表示检查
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
	UploadRapidWaitEnabled            int   `form:"upload_rapid_wait_enabled" json:"upload_rapid_wait_enabled" gorm:"default:0"`                             // 是否启用秒传等待
	UploadRapidWaitTimeoutSeconds     int   `form:"upload_rapid_wait_timeout_seconds" json:"upload_rapid_wait_timeout_seconds" gorm:"default:1800"`          // 秒传等待最大时长，单位秒（0 表示不限时长）
	UploadRapidWaitIntervalSeconds    int   `form:"upload_rapid_wait_interval_seconds" json:"upload_rapid_wait_interval_seconds" gorm:"default:60"`          // 秒传等待初始重试间隔，单位秒
	UploadRapidWaitMaxIntervalSeconds int   `form:"upload_rapid_wait_max_interval_seconds" json:"upload_rapid_wait_max_interval_seconds" gorm:"default:900"` // 秒传等待最大重试间隔，单位秒（0 或等于初始间隔表示固定间隔）
	UploadRapidWaitMaxAttempts        int   `form:"upload_rapid_wait_max_attempts" json:"upload_rapid_wait_max_attempts" gorm:"default:5"`                   // 秒传等待最大尝试次数（0 表示不限次数）
	UploadRapidWaitMinSize            int64 `form:"upload_rapid_wait_min_size" json:"upload_rapid_wait_min_size" gorm:"default:0"`                           // 启用秒传等待的最小文件大小
	UploadRapidWaitForceSize          int64 `form:"upload_rapid_wait_force_size" json:"upload_rapid_wait_force_size" gorm:"default:0"`                       // 强制进入秒传等待的文件大小阈值
	UploadRapidWaitSkipUpload         int   `form:"upload_rapid_wait_skip_upload" json:"upload_rapid_wait_skip_upload" gorm:"default:0"`                     // 等待结束后是否跳过真实上传
}

// ResolveLegacyV74RapidWaitSettings 将 v74 settings 行中的秒传等待字段归一化为 v75 默认语义。
// 新增两列默认补 900s / 5 次；若旧行初始间隔已大于 900s，最大间隔回落为 0 维持原固定间隔；
// 未开启秒传等待且旧超时为 0 时补 1800s；已开启且旧超时为 0 时将最大次数置 0 以保持原「不等待」语义。
func ResolveLegacyV74RapidWaitSettings(enabled, intervalSeconds, timeoutSeconds int) (resolvedTimeout, maxInterval, maxAttempts int) {
	resolvedTimeout = timeoutSeconds
	if enabled == 0 && timeoutSeconds == 0 {
		resolvedTimeout = DefaultUploadRapidWaitTimeoutSeconds
	}
	maxInterval = DefaultUploadRapidWaitMaxIntervalSeconds
	if intervalSeconds > maxInterval {
		maxInterval = 0
	}
	maxAttempts = DefaultUploadRapidWaitMaxAttempts
	if enabled != 0 && timeoutSeconds == 0 {
		maxAttempts = 0
	}
	return resolvedTimeout, maxInterval, maxAttempts
}

// ValidateRapidWaitIntervalBounds 校验秒传等待最大间隔与初始间隔的跨字段约束。
func ValidateRapidWaitIntervalBounds(intervalSeconds, maxIntervalSeconds int) error {
	if maxIntervalSeconds > 0 && maxIntervalSeconds < intervalSeconds {
		return validation.New("upload_rapid_wait_max_interval_seconds", "不能小于初始等待间隔")
	}
	return nil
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
	MultiPlaybackEnabled int    `json:"multi_playback_enabled" gorm:"default:0"`                                                  // 是否启用 115 多端直链播放，仅作用于全局设置
	StrmPreloadEnabled   int    `json:"strm_preload_enabled" gorm:"default:0"`                                                    // 是否提前准备 STRM 播放链接，仅作用于全局设置
	HttpProxy            string `json:"http_proxy" gorm:"column:outbound_proxy_url;type:text"`                                    // 出站代理地址，支持 http、https、socks5 和 socks5h
	BaiduPanApiQPS       int    `json:"baidupan_api_qps" gorm:"column:baidupan_api_qps;default:3"`                                // 百度网盘接口 QPS
	GithubMirrorURL      string `json:"github_mirror_url" gorm:"column:github_mirror_url;type:text"`                              // 用户自定义 GitHub 更新加速镜像地址
	LogLevel             string `json:"log_level" gorm:"column:log_level;default:'info'"`                                         // 运行期日志等级
	LogMaxSizeBytes      int64  `json:"log_max_size_bytes" gorm:"column:log_max_size_bytes;default:10485760"`                     // 单个日志文件上限（字节）
	LogMaxBackups        int    `json:"log_max_backups" gorm:"column:log_max_backups;default:15"`                                 // 日志保留历史份数
	LogMaxAgeDays        int    `json:"log_max_age_days" gorm:"column:log_max_age_days;default:7"`                                // 日志保留天数
	TrustedOriginsJSON   string `json:"trusted_origins_json" gorm:"column:trusted_origins_json;type:text"`                        // 受信任来源列表 JSON
	TrustedProxiesJSON   string `json:"trusted_proxies_json" gorm:"column:trusted_proxies_json;type:text"`                        // 受信任代理网段列表 JSON
	AutoCheckUpdate      bool   `json:"auto_check_update" gorm:"column:auto_check_update;not null;default:true"`                  // 是否开启自动检查版本更新
	AutoUpdate           bool   `json:"auto_update" gorm:"column:auto_update;not null;default:false"`                             // 是否开启自动下载安装更新
	UpdateCheckCron      string `json:"update_check_cron" gorm:"column:update_check_cron;type:text;not null;default:'0 5 * * *'"` // 自动检查更新 Cron 表达式
}

// DefaultV75Settings 返回 v75 全新安装与 74->75 迁移等价的默认全局设置。
func DefaultV75Settings() Settings {
	trustedProxiesBytes, _ := json.Marshal(defaultTrustedProxyCIDRs)
	strm := SettingStrm{
		LocalProxy:          0,
		StrmBaseUrl:         "",
		Cron:                helpers.DefaultStrmCron,
		MinVideoSizeBytes:   helpers.DefaultStrmMinVideoSizeBytes,
		VideoExtArr:         slices.Clone(helpers.DefaultStrmVideoExts),
		MetaExtArr:          slices.Clone(helpers.DefaultStrmMetaExts),
		ExcludeNameArr:      []string{},
		ExcludeNameRegexArr: []string{},
		UploadMeta:          0,
		DownloadMeta:        0,
		DeleteDir:           1,
		AddPath:             3,
		CheckMetaMtime:      0,
	}
	if encoded := strm.EncodeArr(); encoded != nil {
		strm = *encoded
	}
	return Settings{
		SettingThreads: SettingThreads{
			DownloadThreads:           1,
			UploadThreads:             DefaultUploadThreads,
			FileDetailThreads:         3,
			OpenlistQPS:               3,
			OpenlistRetry:             1,
			OpenlistRetryDelaySeconds: 60,
			FileListPageSize:          1150,
		},
		SettingStrm: strm,
		SettingUploadRapidWait: SettingUploadRapidWait{
			UploadRapidWaitTimeoutSeconds:     DefaultUploadRapidWaitTimeoutSeconds,
			UploadRapidWaitIntervalSeconds:    DefaultUploadRapidWaitIntervalSeconds,
			UploadRapidWaitMaxIntervalSeconds: DefaultUploadRapidWaitMaxIntervalSeconds,
			UploadRapidWaitMaxAttempts:        DefaultUploadRapidWaitMaxAttempts,
		},
		SettingURLValidityCheck: SettingURLValidityCheck{
			URLValidityCheckEnabled:        DefaultURLValidityCheckEnabled,
			URLValidityCheckTimeoutSeconds: DefaultURLValidityCheckTimeoutSeconds,
		},
		BaiduPanApiQPS:     DefaultBaiduPanApiQPS,
		LogLevel:           helpers.LogLevelInfo.String(),
		LogMaxSizeBytes:    logging.DefaultMaxSizeBytes,
		LogMaxBackups:      logging.DefaultMaxBackups,
		LogMaxAgeDays:      logging.DefaultMaxAgeDays,
		TrustedOriginsJSON: "[]",
		TrustedProxiesJSON: string(trustedProxiesBytes),
		AutoCheckUpdate:    true,
		AutoUpdate:         false,
		UpdateCheckCron:    DefaultUpdateCheckCron,
	}
}

func (t SettingThreads) ToMap() map[string]any {
	return map[string]any{
		"download_qps":                 t.DownloadThreads,
		"upload_threads":               t.UploadThreads,
		"v115_api_qps":                 t.FileDetailThreads,
		"openlist_qps":                 t.OpenlistQPS,
		"openlist_retry":               t.OpenlistRetry,
		"openlist_retry_delay_seconds": t.OpenlistRetryDelaySeconds,
		"file_list_page_size":          t.FileListPageSize,
	}
}

// GetFileListPageSize 使用当前线程配置副本解析分页上限。
func (t SettingThreads) GetFileListPageSize() int {
	pageSize := t.FileListPageSize
	if pageSize < 100 || pageSize > 1150 {
		return 1150
	}
	return pageSize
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
			"min_video_size_bytes":      s.MinVideoSizeBytes,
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
		"cron":                 cronVal,
		"min_video_size_bytes": s.MinVideoSizeBytes,
		"delete_dir":           s.DeleteDir,
		"upload_meta":          s.UploadMeta,
		"download_meta":        s.DownloadMeta,
		"strm_base_url":        strmBaseURL,
		"add_path":             s.AddPath,
		"check_meta_mtime":     s.CheckMetaMtime,
		"local_proxy":          s.LocalProxy,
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
		"upload_rapid_wait_enabled":              s.UploadRapidWaitEnabled,
		"upload_rapid_wait_timeout_seconds":      s.UploadRapidWaitTimeoutSeconds,
		"upload_rapid_wait_interval_seconds":     s.UploadRapidWaitIntervalSeconds,
		"upload_rapid_wait_max_interval_seconds": s.UploadRapidWaitMaxIntervalSeconds,
		"upload_rapid_wait_max_attempts":         s.UploadRapidWaitMaxAttempts,
		"upload_rapid_wait_min_size":             s.UploadRapidWaitMinSize,
		"upload_rapid_wait_force_size":           s.UploadRapidWaitForceSize,
		"upload_rapid_wait_skip_upload":          s.UploadRapidWaitSkipUpload,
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

type AiAction string

const (
	AiActionOff     AiAction = "off"     // 关闭 AI 识别
	AiActionAssist  AiAction = "assist"  // 辅助识别，如果预设规则无法识别，则使用 AI 识别结果
	AiActionEnforce AiAction = "enforce" // 强制识别，仅使用 AI 识别结果
)

// ScrapeSettings 刮削基本设置。
type ScrapeSettings struct {
	BaseModel
	TmdbUrl           string   `json:"tmdb_url" form:"tmdb_url"`                                                           // TMDB API URL，如果不设置则使用默认值
	TmdbImageUrl      string   `json:"tmdb_image_url" form:"tmdb_image_url"`                                               // TMDB 图片 URL，如果不设置则使用默认值
	TmdbApiKey        string   `json:"tmdb_api_key" form:"tmdb_api_key" gorm:"column:tmdb_api_key"`                        // TMDB API Key，如果不设置则使用默认值
	TmdbAccessToken   string   `json:"tmdb_access_token" form:"tmdb_access_token"`                                         // TMDB Access Token，如果不设置则使用默认值
	TmdbLanguage      string   `json:"tmdb_language" form:"tmdb_language"`                                                 // TMDB 语言，默认值为"zh-CN"
	TmdbImageLanguage string   `json:"tmdb_image_language" form:"tmdb_image_language"`                                     // TMDB 图片语言，默认值为"en-US"
	TmdbEnableProxy   bool     `json:"tmdb_enable_proxy" form:"tmdb_enable_proxy"`                                         // 是否启用 TMDB 代理
	EnableAi          AiAction `json:"enable_ai" form:"enable_ai" gorm:"column:ai_mode;default:'assist'"`                  // 是否启用 AI 识别
	AIProtocol        string   `json:"ai_protocol" form:"ai_protocol" gorm:"column:ai_protocol;default:'openai_chat'"`     // AI 协议类型
	AIEnableProxy     bool     `json:"ai_enable_proxy" form:"ai_enable_proxy" gorm:"column:ai_enable_proxy;default:false"` // AI 请求是否使用系统代理
	AiBaseUrl         string   `json:"ai_base_url" form:"ai_base_url"`                                                     // AI 识别基础 URL
	AiApiKey          string   `json:"ai_api_key" form:"ai_api_key"`                                                       // AI 识别 API Key
	AiModelName       string   `json:"ai_model_name" form:"ai_model_name"`                                                 // AI 识别模型名称
	AiPrompt          string   `json:"ai_prompt" form:"ai_prompt"`                                                         // AI 识别提示词，如果留空则使用默认值
	AiTimeoutSeconds  int      `json:"ai_timeout_seconds" form:"ai_timeout_seconds" gorm:"column:ai_timeout_seconds"`      // AI 识别超时时间，单位秒
	FanartApiKey      string   `json:"fanart_api_key" form:"fanart_api_key"`                                               // Fanart.tv API Key，如果不设置则使用默认值
}

func (s *ScrapeSettings) GetTmdbApiKey() string {
	if s.TmdbApiKey == "" {
		return helpers.DEFAULT_TMDB_API_KEY
	}
	return s.TmdbApiKey
}

func (s *ScrapeSettings) GetTmdbAccessToken() string {
	if s.TmdbAccessToken == "" {
		return helpers.DEFAULT_TMDB_ACCESS_TOKEN
	}
	return s.TmdbAccessToken
}

func (s *ScrapeSettings) GetFanartApiKey() string {
	if s.FanartApiKey == "" {
		return helpers.DEFAULT_FANART_API_KEY
	}
	return s.FanartApiKey
}

func (s *ScrapeSettings) GetTmdbLanguage() string {
	if s.TmdbLanguage == "" {
		return tmdb.DEFAULT_TMDB_LANGUAGE
	}
	return s.TmdbLanguage
}

func (s *ScrapeSettings) GetTmdbImageLanguage() string {
	if s.TmdbImageLanguage == "" {
		return tmdb.DEFAULT_TMDB_IMAGE_LANGUAGE
	}
	return s.TmdbImageLanguage
}

func (s *ScrapeSettings) GetTmdbApiUrl() string {
	if s.TmdbUrl == "" {
		return tmdb.DEFAULT_TMDB_API_URL
	}
	return s.TmdbUrl
}

func (s *ScrapeSettings) GetTmdbImageUrl() string {
	if s.TmdbImageUrl == "" {
		return tmdb.DEFAULT_TMDB_IMAGE_URL
	}
	return s.TmdbImageUrl
}

// GetProxyUrl 返回生效的通用代理地址：代理开关开启时使用传入的全局出站代理，否则返回空（直连）。TMDB、Fanart 等刮削客户端共用。
func (s *ScrapeSettings) GetProxyUrl(httpProxy string) string {
	if s.TmdbEnableProxy {
		return httpProxy
	}
	return ""
}

// ImageURL 将本轮元数据的图片路径转换为当前配置地址。
func (s *ScrapeSettings) ImageURL(path string) string {
	return fmt.Sprintf("%s/t/p/original%s", s.GetTmdbImageUrl(), path)
}

// InitScrapeSetting 使用全局数据库连接初始化默认刮削设置与分类。
func InitScrapeSetting() {
	// 旧调用方保留分类保存失败后继续尝试其余分类的行为。
	if err := InitScrapeSettingWithDB(db.Db, false); err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Errorf("初始化刮削设置失败：%v", err)
	}
}

// InitScrapeSettingWithDB 在指定数据库连接或事务中写入默认刮削设置及默认电影/电视剧分类。
func InitScrapeSettingWithDB(conn *gorm.DB, stopOnError bool) error {
	var count int64
	if err := conn.Model(&ScrapeSettings{}).Count(&count).Error; err != nil && stopOnError {
		return err
	}
	if count > 0 {
		if !stopOnError && helpers.AppLogger != nil {
			helpers.AppLogger.Debug("刮削设置已存在，跳过初始化")
		}
		return nil
	}

	scrapeSettings := ScrapeSettings{
		TmdbApiKey:      "",
		TmdbAccessToken: "",
		TmdbUrl:         "",
		TmdbImageUrl:    "",
		TmdbLanguage:    tmdb.DEFAULT_TMDB_LANGUAGE,
		TmdbEnableProxy: true,
		EnableAi:        AiActionAssist,
		AIProtocol:      "openai_chat",
		AIEnableProxy:   false,
	}
	if err := conn.Save(&scrapeSettings).Error; err != nil && stopOnError {
		return err
	}
	if !stopOnError && helpers.AppLogger != nil {
		helpers.AppLogger.Info("已默认添加刮削设置")
	}

	movieCategories := []MovieCategory{
		{Name: "外语电影", GenreIds: "[]", Language: "[]"},
		{Name: "华语电影", GenreIds: "[]", Language: `["zh", "cn", "bo","za"]`},
		{Name: "动画电影", GenreIds: "[16]", Language: ""},
	}
	for i := range movieCategories {
		if err := conn.Save(&movieCategories[i]).Error; err != nil {
			if stopOnError {
				return err
			}
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("添加%s分类失败：%v", movieCategories[i].Name, err)
			}
		} else if !stopOnError && helpers.AppLogger != nil {
			helpers.AppLogger.Infof("已默认添加%s分类", movieCategories[i].Name)
		}
	}

	tvCategories := []TvShowCategory{
		{Name: "其他剧", GenreIds: "", Countries: ""},
		{Name: "国产剧", GenreIds: "", Countries: `["CN","TW", "HK", "MO"]`},
		{Name: "欧美剧", GenreIds: "", Countries: `["US","GB", "DE", "FR", "ES", "IT", "PT", "RU", "UA"]`},
		{Name: "日韩泰剧", GenreIds: "", Countries: `["JP","KR", "KP", "TH", "IN", "SG"]`},
		{Name: "国漫", GenreIds: "[16]", Countries: `["CN","TW", "HK","MO"]`},
		{Name: "日番", GenreIds: "[16]", Countries: `["JP"]`},
		{Name: "综艺", GenreIds: "[10764, 10767]", Countries: ""},
		{Name: "纪录片", GenreIds: "[99]", Countries: ""},
	}
	for i := range tvCategories {
		if err := conn.Save(&tvCategories[i]).Error; err != nil {
			if stopOnError {
				return err
			}
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("添加%s分类失败：%v", tvCategories[i].Name, err)
			}
		} else if !stopOnError && helpers.AppLogger != nil {
			helpers.AppLogger.Infof("已默认添加%s分类", tvCategories[i].Name)
		}
	}
	return nil
}

// StrmDefaultsProvider 为 SyncPath 继承语义提供当前全局 STRM 默认规则，由上层 config/settings 注入。
type StrmDefaultsProvider func() SettingStrm

var strmDefaultsProvider atomic.Pointer[StrmDefaultsProvider]

// SetStrmDefaultsProvider 注册读取全局 STRM 默认规则的回调，保持 models 对 config/* 零导入。
func SetStrmDefaultsProvider(fn StrmDefaultsProvider) {
	if fn == nil {
		strmDefaultsProvider.Store(nil)
		return
	}
	strmDefaultsProvider.Store(&fn)
}

func currentStrmDefaultsForSyncPath() SettingStrm {
	if p := strmDefaultsProvider.Load(); p != nil && *p != nil {
		return (*p)()
	}
	return DefaultV75Settings().SettingStrm
}

// ScrapeSettingsProvider 为 ScrapePath 线程上限校验提供当前刮削设置只读快照，由上层 config/settings 注入。
type ScrapeSettingsProvider func() ScrapeSettings

var scrapeSettingsProvider atomic.Pointer[ScrapeSettingsProvider]

// SetScrapeSettingsProvider 注册读取当前刮削设置的回调，保持 models 对 config/* 零导入。
func SetScrapeSettingsProvider(fn ScrapeSettingsProvider) {
	if fn == nil {
		scrapeSettingsProvider.Store(nil)
		return
	}
	scrapeSettingsProvider.Store(&fn)
}

func currentScrapeSettingsForModel() ScrapeSettings {
	if p := scrapeSettingsProvider.Load(); p != nil && *p != nil {
		return (*p)()
	}
	return ScrapeSettings{}
}
