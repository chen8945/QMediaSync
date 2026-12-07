package requests

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"qmediasync/internal/configruntime"
	"qmediasync/internal/db"
	"qmediasync/internal/github"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

// UpdateLogSettingRequest 更新日志设置请求。
type UpdateLogSettingRequest struct {
	Level      string `form:"level" json:"level"`
	MaxSizeMB  *int   `form:"maxSizeMB" json:"maxSizeMB"`
	MaxBackups *int   `form:"maxBackups" json:"maxBackups"`
	MaxAgeDays *int   `form:"maxAgeDays" json:"maxAgeDays"`
}

// Validate 校验日志设置请求。
func (r UpdateLogSettingRequest) Validate() error {
	if _, ok := helpers.ParseLogLevel(r.Level); !ok {
		return validation.New("level", "必须是 debug、info、warn 或 error")
	}
	if r.MaxSizeMB != nil {
		if err := validation.RangeInt("maxSizeMB", *r.MaxSizeMB, 1, 1024); err != nil {
			return err
		}
	}
	if r.MaxBackups != nil {
		if err := validation.RangeInt("maxBackups", *r.MaxBackups, 1, 100); err != nil {
			return err
		}
	}
	if r.MaxAgeDays == nil {
		return nil
	}
	if err := validation.RangeInt("maxAgeDays", *r.MaxAgeDays, 1, 365); err != nil {
		return err
	}
	return nil
}

// GetCronNextTimeRequest 获取 Cron 下次执行时间请求。
type GetCronNextTimeRequest struct {
	Cron string `form:"cron" json:"cron"`
}

// Validate 校验 Cron 下次执行时间请求。
func (r GetCronNextTimeRequest) Validate() error {
	return validation.Cron("cron", r.Cron, false)
}

// NormalizedCron 返回规范化后的 Cron 表达式。
func (r GetCronNextTimeRequest) NormalizedCron() string {
	return strings.TrimSpace(r.Cron)
}

// ValidateCronRequest 验证 Cron 表达式请求。
type ValidateCronRequest struct {
	CronExpression string `json:"cron_expression"`
}

// Validate 校验 Cron 表达式请求。
func (r ValidateCronRequest) Validate() error {
	return validation.Cron("cron_expression", r.CronExpression, false)
}

// NormalizedCronExpression 返回规范化后的 Cron 表达式。
func (r ValidateCronRequest) NormalizedCronExpression() string {
	return strings.TrimSpace(r.CronExpression)
}

// UpdateThreadsRequest 更新线程与网盘传输策略配置请求。
type UpdateThreadsRequest struct {
	DownloadThreads                int    `form:"download_threads" json:"download_threads"`
	UploadThreads                  *int   `form:"upload_threads" json:"upload_threads"`
	FileDetailThreads              int    `form:"file_detail_threads" json:"file_detail_threads"`
	OpenlistQPS                    int    `form:"openlist_qps" json:"openlist_qps"`
	OpenlistRetry                  int    `form:"openlist_retry" json:"openlist_retry"`
	OpenlistRetryDelay             int    `form:"openlist_retry_delay" json:"openlist_retry_delay"`
	BaiduPanApiQPS                 *int   `form:"baidupan_api_qps" json:"baidupan_api_qps"`
	FileListPageSize               int    `form:"file_list_page_size" json:"file_list_page_size"`
	UploadRapidWaitEnabled         *int   `form:"upload_rapid_wait_enabled" json:"upload_rapid_wait_enabled"`
	UploadRapidWaitTimeoutSeconds  *int   `form:"upload_rapid_wait_timeout_seconds" json:"upload_rapid_wait_timeout_seconds"`
	UploadRapidWaitIntervalSeconds *int   `form:"upload_rapid_wait_interval_seconds" json:"upload_rapid_wait_interval_seconds"`
	UploadRapidWaitMinSize         *int64 `form:"upload_rapid_wait_min_size" json:"upload_rapid_wait_min_size"`
	UploadRapidWaitForceSize       *int64 `form:"upload_rapid_wait_force_size" json:"upload_rapid_wait_force_size"`
	UploadRapidWaitSkipUpload      *int   `form:"upload_rapid_wait_skip_upload" json:"upload_rapid_wait_skip_upload"`
	URLValidityCheckEnabled        *int   `form:"url_validity_check_enabled" json:"url_validity_check_enabled"`
	URLValidityCheckTimeoutSeconds *int   `form:"url_validity_check_timeout_seconds" json:"url_validity_check_timeout_seconds"`
}

// Validate 校验线程与网盘传输策略配置请求。
func (r UpdateThreadsRequest) Validate() error {
	if err := validation.RangeInt("download_threads", r.DownloadThreads, 1, 10); err != nil {
		return err
	}
	if r.UploadThreads != nil {
		if err := validation.RangeInt("upload_threads", *r.UploadThreads, 1, models.MaxUploadThreads); err != nil {
			return err
		}
	}
	if err := validation.RangeInt("file_detail_threads", r.FileDetailThreads, 2, 10); err != nil {
		return err
	}
	if err := validation.RangeInt("openlist_qps", r.OpenlistQPS, 2, 10); err != nil {
		return err
	}
	if err := validation.RangeInt("openlist_retry", r.OpenlistRetry, 1, 10); err != nil {
		return err
	}
	if err := validation.RangeInt("openlist_retry_delay", r.OpenlistRetryDelay, 30, 3600); err != nil {
		return err
	}
	if r.BaiduPanApiQPS != nil {
		if err := validation.RangeInt("baidupan_api_qps", *r.BaiduPanApiQPS, models.MinBaiduPanApiQPS, models.MaxBaiduPanApiQPS); err != nil {
			return err
		}
	}
	if err := validation.RangeInt("file_list_page_size", r.FileListPageSize, 100, 1150); err != nil {
		return err
	}
	if r.UploadRapidWaitEnabled != nil {
		if err := validation.OneOfInt("upload_rapid_wait_enabled", *r.UploadRapidWaitEnabled, []int{0, 1}); err != nil {
			return err
		}
	}
	if r.UploadRapidWaitTimeoutSeconds != nil {
		if err := validation.RangeInt("upload_rapid_wait_timeout_seconds", *r.UploadRapidWaitTimeoutSeconds, 0, 86400); err != nil {
			return err
		}
	}
	if r.UploadRapidWaitIntervalSeconds != nil {
		if err := validation.RangeInt("upload_rapid_wait_interval_seconds", *r.UploadRapidWaitIntervalSeconds, 1, 3600); err != nil {
			return err
		}
	}
	if r.UploadRapidWaitMinSize != nil {
		if err := validation.RangeInt64("upload_rapid_wait_min_size", *r.UploadRapidWaitMinSize, 0, 9223372036854775807); err != nil {
			return err
		}
	}
	if r.UploadRapidWaitForceSize != nil {
		if err := validation.RangeInt64("upload_rapid_wait_force_size", *r.UploadRapidWaitForceSize, 0, 9223372036854775807); err != nil {
			return err
		}
	}
	if r.UploadRapidWaitSkipUpload != nil {
		if err := validation.OneOfInt("upload_rapid_wait_skip_upload", *r.UploadRapidWaitSkipUpload, []int{0, 1}); err != nil {
			return err
		}
	}
	if r.URLValidityCheckEnabled != nil {
		if err := validation.OneOfInt("url_validity_check_enabled", *r.URLValidityCheckEnabled, []int{0, 1}); err != nil {
			return err
		}
	}
	if r.URLValidityCheckTimeoutSeconds != nil {
		if err := validation.RangeInt(
			"url_validity_check_timeout_seconds",
			*r.URLValidityCheckTimeoutSeconds,
			1,
			models.MaxURLValidityCheckTimeoutSeconds,
		); err != nil {
			return err
		}
	}
	return nil
}

// ToUpdate 保留可选字段的省略信息，交由模型写入拥有者合并最新配置。
func (r UpdateThreadsRequest) ToUpdate() models.ThreadSettingsUpdate {
	return models.ThreadSettingsUpdate{
		SettingThreads: models.SettingThreads{
			DownloadThreads: r.DownloadThreads, FileDetailThreads: r.FileDetailThreads,
			OpenlistQPS: r.OpenlistQPS, OpenlistRetry: r.OpenlistRetry, OpenlistRetryDelay: r.OpenlistRetryDelay, FileListPageSize: r.FileListPageSize,
		},
		UploadConcurrency:              r.UploadThreads,
		BaiduPanApiQPS:                 r.BaiduPanApiQPS,
		UploadRapidWaitEnabled:         r.UploadRapidWaitEnabled,
		UploadRapidWaitTimeoutSeconds:  r.UploadRapidWaitTimeoutSeconds,
		UploadRapidWaitIntervalSeconds: r.UploadRapidWaitIntervalSeconds,
		UploadRapidWaitMinSize:         r.UploadRapidWaitMinSize,
		UploadRapidWaitForceSize:       r.UploadRapidWaitForceSize,
		UploadRapidWaitSkipUpload:      r.UploadRapidWaitSkipUpload,
		URLValidityCheckEnabled:        r.URLValidityCheckEnabled,
		URLValidityCheckTimeoutSeconds: r.URLValidityCheckTimeoutSeconds,
	}
}

// UpdateStrmConfigRequest 更新 STRM 配置请求。
type UpdateStrmConfigRequest struct {
	MultiPlaybackEnabled int      `form:"multi_playback_enabled" json:"multi_playback_enabled"`
	StrmPreloadEnabled   *int     `form:"strm_preload_enabled" json:"strm_preload_enabled"`
	LocalProxy           int      `form:"local_proxy" json:"local_proxy"`
	StrmBaseURL          string   `form:"strm_base_url" json:"strm_base_url"`
	Cron                 string   `form:"cron" json:"cron"`
	MinVideoSize         int64    `form:"min_video_size" json:"min_video_size"`
	VideoExtArr          []string `json:"video_ext_arr"`
	MetaExtArr           []string `form:"meta_ext_arr" json:"meta_ext_arr"`
	ExcludeNameArr       []string `form:"exclude_name_arr" json:"exclude_name_arr"`
	ExcludeNameRegexArr  []string `form:"exclude_name_regex_arr" json:"exclude_name_regex_arr"`
	UploadMeta           int      `form:"upload_meta" json:"upload_meta"`
	DownloadMeta         int      `form:"download_meta" json:"download_meta"`
	DeleteDir            int      `form:"delete_dir" json:"delete_dir"`
	AddPath              int      `form:"add_path" json:"add_path"`
	CheckMetaMtime       int      `form:"check_meta_mtime" json:"check_meta_mtime"`
}

// Validate 校验 STRM 配置请求。
func (r UpdateStrmConfigRequest) Validate() error {
	if err := validation.HTTPURL("strm_base_url", r.StrmBaseURL, false); err != nil {
		return err
	}
	if err := validation.Cron("cron", r.Cron, false); err != nil {
		return err
	}
	if err := validation.RangeInt64("min_video_size", r.MinVideoSize, 0, 9223372036854775807); err != nil {
		return err
	}
	if err := validation.ExtList("video_ext_arr", r.VideoExtArr, true); err != nil {
		return err
	}
	if err := validation.ExtList("meta_ext_arr", r.MetaExtArr, true); err != nil {
		return err
	}
	if err := validation.RegexList("exclude_name_regex_arr", r.ExcludeNameRegexArr); err != nil {
		return err
	}
	if err := validation.OneOfInt("local_proxy", r.LocalProxy, []int{0, 1}); err != nil {
		return err
	}
	if err := validation.OneOfInt("multi_playback_enabled", r.MultiPlaybackEnabled, []int{0, 1}); err != nil {
		return err
	}
	if r.StrmPreloadEnabled != nil {
		if err := validation.OneOfInt("strm_preload_enabled", *r.StrmPreloadEnabled, []int{0, 1}); err != nil {
			return err
		}
	}
	if err := validation.OneOfInt("upload_meta", r.UploadMeta, []int{0, 1, 2}); err != nil {
		return err
	}
	if err := validation.OneOfInt("download_meta", r.DownloadMeta, []int{0, 1}); err != nil {
		return err
	}
	if err := validation.OneOfInt("delete_dir", r.DeleteDir, []int{0, 1}); err != nil {
		return err
	}
	if err := validation.OneOfInt("add_path", r.AddPath, []int{1, 2, 3}); err != nil {
		return err
	}
	return validation.OneOfInt("check_meta_mtime", r.CheckMetaMtime, []int{0, 1})
}

// ToModel 转换为 STRM 配置模型。
func (r UpdateStrmConfigRequest) ToModel() models.SettingStrm {
	return models.SettingStrm{
		LocalProxy:          r.LocalProxy,
		StrmBaseUrl:         r.StrmBaseURL,
		Cron:                r.Cron,
		MinVideoSize:        r.MinVideoSize,
		VideoExtArr:         r.VideoExtArr,
		MetaExtArr:          r.MetaExtArr,
		ExcludeNameArr:      r.ExcludeNameArr,
		ExcludeNameRegexArr: r.ExcludeNameRegexArr,
		UploadMeta:          r.UploadMeta,
		DownloadMeta:        r.DownloadMeta,
		DeleteDir:           r.DeleteDir,
		AddPath:             r.AddPath,
		CheckMetaMtime:      r.CheckMetaMtime,
	}
}

// UpdateStrmDefaultsRequest 更新 STRM 生成默认规则请求。
type UpdateStrmDefaultsRequest struct {
	LocalProxy          *int     `form:"local_proxy" json:"local_proxy"`
	StrmBaseURL         string   `form:"strm_base_url" json:"strm_base_url"`
	Cron                string   `form:"cron" json:"cron"`
	MinVideoSize        int64    `form:"min_video_size" json:"min_video_size"`
	VideoExtArr         []string `json:"video_ext_arr"`
	MetaExtArr          []string `form:"meta_ext_arr" json:"meta_ext_arr"`
	ExcludeNameArr      []string `form:"exclude_name_arr" json:"exclude_name_arr"`
	ExcludeNameRegexArr []string `form:"exclude_name_regex_arr" json:"exclude_name_regex_arr"`
	UploadMeta          int      `form:"upload_meta" json:"upload_meta"`
	DownloadMeta        int      `form:"download_meta" json:"download_meta"`
	DeleteDir           int      `form:"delete_dir" json:"delete_dir"`
	AddPath             int      `form:"add_path" json:"add_path"`
	CheckMetaMtime      int      `form:"check_meta_mtime" json:"check_meta_mtime"`
}

// Validate 校验 STRM 生成默认规则请求。
func (r UpdateStrmDefaultsRequest) Validate() error {
	if err := validation.HTTPURL("strm_base_url", r.StrmBaseURL, false); err != nil {
		return err
	}
	if err := validation.Cron("cron", r.Cron, false); err != nil {
		return err
	}
	if err := validation.RangeInt64("min_video_size", r.MinVideoSize, 0, 9223372036854775807); err != nil {
		return err
	}
	if err := validation.ExtList("video_ext_arr", r.VideoExtArr, true); err != nil {
		return err
	}
	if err := validation.ExtList("meta_ext_arr", r.MetaExtArr, true); err != nil {
		return err
	}
	if err := validation.RegexList("exclude_name_regex_arr", r.ExcludeNameRegexArr); err != nil {
		return err
	}
	if r.LocalProxy != nil {
		if err := validation.OneOfInt("local_proxy", *r.LocalProxy, []int{0, 1}); err != nil {
			return err
		}
	}
	if err := validation.OneOfInt("upload_meta", r.UploadMeta, []int{0, 1, 2}); err != nil {
		return err
	}
	if err := validation.OneOfInt("download_meta", r.DownloadMeta, []int{0, 1}); err != nil {
		return err
	}
	if err := validation.OneOfInt("delete_dir", r.DeleteDir, []int{0, 1}); err != nil {
		return err
	}
	if err := validation.OneOfInt("add_path", r.AddPath, []int{1, 2, 3}); err != nil {
		return err
	}
	return validation.OneOfInt("check_meta_mtime", r.CheckMetaMtime, []int{0, 1})
}

// ToModel 转换为 STRM 生成默认规则模型。
func (r UpdateStrmDefaultsRequest) ToModel() models.SettingStrm {
	localProxy := 0
	if r.LocalProxy != nil {
		localProxy = *r.LocalProxy
	}
	return models.SettingStrm{
		LocalProxy:          localProxy,
		StrmBaseUrl:         r.StrmBaseURL,
		Cron:                r.Cron,
		MinVideoSize:        r.MinVideoSize,
		VideoExtArr:         r.VideoExtArr,
		MetaExtArr:          r.MetaExtArr,
		ExcludeNameArr:      r.ExcludeNameArr,
		ExcludeNameRegexArr: r.ExcludeNameRegexArr,
		UploadMeta:          r.UploadMeta,
		DownloadMeta:        r.DownloadMeta,
		DeleteDir:           r.DeleteDir,
		AddPath:             r.AddPath,
		CheckMetaMtime:      r.CheckMetaMtime,
	}
}

// UpdatePlaybackSettingsRequest 更新全局播放与加速设置请求。
type UpdatePlaybackSettingsRequest struct {
	LocalProxy                     *int `form:"local_proxy" json:"local_proxy"`
	MultiPlaybackEnabled           *int `form:"multi_playback_enabled" json:"multi_playback_enabled"`
	StrmPreloadEnabled             *int `form:"strm_preload_enabled" json:"strm_preload_enabled"`
	URLValidityCheckEnabled        *int `form:"url_validity_check_enabled" json:"url_validity_check_enabled"`
	URLValidityCheckTimeoutSeconds *int `form:"url_validity_check_timeout_seconds" json:"url_validity_check_timeout_seconds"`
}

// Validate 校验全局播放与加速设置请求。
func (r UpdatePlaybackSettingsRequest) Validate() error {
	if r.LocalProxy != nil {
		if err := validation.OneOfInt("local_proxy", *r.LocalProxy, []int{0, 1}); err != nil {
			return err
		}
	}
	if r.MultiPlaybackEnabled != nil {
		if err := validation.OneOfInt("multi_playback_enabled", *r.MultiPlaybackEnabled, []int{0, 1}); err != nil {
			return err
		}
	}
	if r.StrmPreloadEnabled != nil {
		if err := validation.OneOfInt("strm_preload_enabled", *r.StrmPreloadEnabled, []int{0, 1}); err != nil {
			return err
		}
	}
	if r.URLValidityCheckEnabled != nil {
		if err := validation.OneOfInt("url_validity_check_enabled", *r.URLValidityCheckEnabled, []int{0, 1}); err != nil {
			return err
		}
	}
	if r.URLValidityCheckTimeoutSeconds != nil {
		if err := validation.RangeInt(
			"url_validity_check_timeout_seconds",
			*r.URLValidityCheckTimeoutSeconds,
			1,
			models.MaxURLValidityCheckTimeoutSeconds,
		); err != nil {
			return err
		}
	}
	return nil
}

// ToUpdate 转换为播放与加速设置更新补丁。
func (r UpdatePlaybackSettingsRequest) ToUpdate() models.PlaybackSettingsUpdate {
	return models.PlaybackSettingsUpdate{
		LocalProxy:                     r.LocalProxy,
		MultiPlaybackEnabled:           r.MultiPlaybackEnabled,
		StrmPreloadEnabled:             r.StrmPreloadEnabled,
		URLValidityCheckEnabled:        r.URLValidityCheckEnabled,
		URLValidityCheckTimeoutSeconds: r.URLValidityCheckTimeoutSeconds,
	}
}

// UpdateAccessSecurityRequest 更新访问来源与受信任反向代理设置请求。
type UpdateAccessSecurityRequest struct {
	TrustedOrigins *[]string `json:"trusted_origins"`
	TrustedProxies *[]string `json:"trusted_proxies"`
}

func normalizeTrustedOriginEntry(field, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", validation.New(field, "来源地址不能为空")
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", validation.New(field, "来源地址不能包含空白字符")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Opaque != "" || parsed.Host == "" || parsed.Hostname() == "" {
		return "", validation.New(field, "必须是有效的 HTTP/HTTPS 来源地址")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", validation.New(field, "只支持 http 或 https 来源")
	}
	if parsed.User != nil {
		return "", validation.New(field, "来源地址不能包含用户名或密码")
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", validation.New(field, "来源地址不能包含路径")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", validation.New(field, "来源地址不能包含查询参数或片段")
	}
	if err := validation.PortInRange(field, parsed); err != nil {
		return "", err
	}
	hostname := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		return scheme + "://" + net.JoinHostPort(hostname, port), nil
	}
	if strings.Contains(hostname, ":") {
		hostname = "[" + hostname + "]"
	}
	return scheme + "://" + hostname, nil
}

// Validate 校验受信任来源与受信任代理列表；显式空数组 [] 合法（表示不信任任何来源/代理）。
func (r UpdateAccessSecurityRequest) Validate() error {
	if r.TrustedOrigins != nil {
		for i, origin := range *r.TrustedOrigins {
			if _, err := normalizeTrustedOriginEntry(fmt.Sprintf("trusted_origins[%d]", i), origin); err != nil {
				return err
			}
		}
	}
	if r.TrustedProxies != nil {
		for i, entry := range *r.TrustedProxies {
			if _, err := configruntime.ParseTrustedProxyCIDRs([]string{entry}); err != nil {
				return validation.New(fmt.Sprintf("trusted_proxies[%d]", i), err.Error())
			}
		}
	}
	return nil
}

// ToUpdate 返回规范化去重后的访问与代理安全补丁；省略字段保持 nil，显式 [] 保持为空切片。
func (r UpdateAccessSecurityRequest) ToUpdate() models.AccessSecuritySettingsUpdate {
	var update models.AccessSecuritySettingsUpdate
	if r.TrustedOrigins != nil {
		seen := make(map[string]struct{}, len(*r.TrustedOrigins))
		normalized := make([]string, 0, len(*r.TrustedOrigins))
		for _, origin := range *r.TrustedOrigins {
			item, err := normalizeTrustedOriginEntry("trusted_origins", origin)
			if err != nil {
				continue
			}
			if _, dup := seen[item]; dup {
				continue
			}
			seen[item] = struct{}{}
			normalized = append(normalized, item)
		}
		update.TrustedOrigins = &normalized
	}
	if r.TrustedProxies != nil {
		seen := make(map[string]struct{}, len(*r.TrustedProxies))
		normalized := make([]string, 0, len(*r.TrustedProxies))
		for _, entry := range *r.TrustedProxies {
			trimmed := strings.TrimSpace(entry)
			if trimmed == "" {
				continue
			}
			if _, dup := seen[trimmed]; dup {
				continue
			}
			seen[trimmed] = struct{}{}
			normalized = append(normalized, trimmed)
		}
		update.TrustedProxies = &normalized
	}
	return update
}

// UpdateNetworkSettingsRequest 更新系统出站代理与 GitHub 更新镜像设置请求。
type UpdateNetworkSettingsRequest struct {
	OutboundProxyURL         *string `form:"outbound_proxy_url" json:"outbound_proxy_url"`
	HTTPProxy                *string `form:"http_proxy" json:"http_proxy"`
	PreserveProxyCredentials *bool   `form:"preserve_proxy_credentials" json:"preserve_proxy_credentials"`
	GitHubMirrorURL          *string `form:"github_mirror_url" json:"github_mirror_url"`
}

func (r UpdateNetworkSettingsRequest) effectiveOutboundProxyField() (field string, value string, present bool) {
	if r.OutboundProxyURL != nil {
		return "outbound_proxy_url", strings.TrimSpace(*r.OutboundProxyURL), true
	}
	if r.HTTPProxy != nil {
		return "http_proxy", strings.TrimSpace(*r.HTTPProxy), true
	}
	return "", "", false
}

// Validate 校验网络代理与 GitHub 更新镜像设置请求。
func (r UpdateNetworkSettingsRequest) Validate() error {
	if field, proxyURL, ok := r.effectiveOutboundProxyField(); ok {
		if err := validation.ProxyURL(field, proxyURL, true); err != nil {
			return err
		}
	}
	if r.GitHubMirrorURL != nil {
		trimmed := strings.TrimSpace(*r.GitHubMirrorURL)
		if trimmed != "" {
			if _, err := github.NormalizeMirrorURL(trimmed); err != nil {
				return validation.New("github_mirror_url", err.Error())
			}
		}
	}
	return nil
}

// ToUpdate 转换为网络设置更新补丁。
func (r UpdateNetworkSettingsRequest) ToUpdate() models.NetworkSettingsUpdate {
	var update models.NetworkSettingsUpdate
	if _, proxyURL, ok := r.effectiveOutboundProxyField(); ok {
		update.OutboundProxyURL = &proxyURL
		update.PreserveCredentials = r.PreserveProxyCredentials
	}
	if r.GitHubMirrorURL != nil {
		trimmed := strings.TrimSpace(*r.GitHubMirrorURL)
		if trimmed != "" {
			if normalized, err := github.NormalizeMirrorURL(trimmed); err == nil {
				trimmed = normalized
			}
		}
		update.GitHubMirrorURL = &trimmed
	}
	return update
}

// TestNetworkSettingsRequest 测试系统出站代理或 GitHub 自定义镜像连通性请求（不修改已保存配置）。
type TestNetworkSettingsRequest struct {
	Target                   string `form:"target" json:"target"`
	OutboundProxyURL         string `form:"outbound_proxy_url" json:"outbound_proxy_url"`
	HTTPProxy                string `form:"http_proxy" json:"http_proxy"`
	PreserveProxyCredentials *bool  `form:"preserve_proxy_credentials" json:"preserve_proxy_credentials"`
	GitHubMirrorURL          string `form:"github_mirror_url" json:"github_mirror_url"`
	Detailed                 int    `form:"detailed" json:"detailed"`
}

// EffectiveOutboundProxyURL 返回规范化后的待测出站代理地址。
func (r TestNetworkSettingsRequest) EffectiveOutboundProxyURL() string {
	if trimmed := strings.TrimSpace(r.OutboundProxyURL); trimmed != "" {
		return trimmed
	}
	return strings.TrimSpace(r.HTTPProxy)
}

// EffectiveGitHubMirrorURL 返回规范化后的待测 GitHub 镜像地址。
func (r TestNetworkSettingsRequest) EffectiveGitHubMirrorURL() string {
	return strings.TrimSpace(r.GitHubMirrorURL)
}

// EffectiveTarget 返回解析后的测试目标："proxy"、"github_mirror" 或 "all"。
func (r TestNetworkSettingsRequest) EffectiveTarget() string {
	target := strings.TrimSpace(r.Target)
	if target != "" {
		return target
	}
	hasProxy := r.EffectiveOutboundProxyURL() != ""
	hasMirror := r.EffectiveGitHubMirrorURL() != ""
	switch {
	case hasProxy && hasMirror:
		return "all"
	case hasMirror:
		return "github_mirror"
	default:
		return "proxy"
	}
}

// Validate 校验网络连通性测试请求。
func (r TestNetworkSettingsRequest) Validate() error {
	if err := validation.OneOfInt("detailed", r.Detailed, []int{0, 1}); err != nil {
		return err
	}
	rawTarget := strings.TrimSpace(r.Target)
	if rawTarget != "" {
		if err := validation.OneOfString("target", rawTarget, []string{"proxy", "github_mirror", "all"}); err != nil {
			return err
		}
	}
	proxyURL := r.EffectiveOutboundProxyURL()
	mirrorURL := r.EffectiveGitHubMirrorURL()
	proxyField := "outbound_proxy_url"
	if strings.TrimSpace(r.OutboundProxyURL) == "" && strings.TrimSpace(r.HTTPProxy) != "" {
		proxyField = "http_proxy"
	}

	switch r.EffectiveTarget() {
	case "proxy":
		if err := validation.ProxyURL(proxyField, proxyURL, false); err != nil {
			return err
		}
	case "github_mirror":
		if mirrorURL == "" {
			return validation.New("github_mirror_url", "不能为空")
		}
		if _, err := github.NormalizeMirrorURL(mirrorURL); err != nil {
			return validation.New("github_mirror_url", err.Error())
		}
		if proxyURL != "" {
			if err := validation.ProxyURL(proxyField, proxyURL, true); err != nil {
				return err
			}
		}
	case "all":
		if proxyURL == "" && mirrorURL == "" {
			return validation.New("outbound_proxy_url", "请至少填写出站代理地址或 GitHub 更新镜像地址")
		}
		if proxyURL != "" {
			if err := validation.ProxyURL(proxyField, proxyURL, true); err != nil {
				return err
			}
		}
		if mirrorURL != "" {
			if _, err := github.NormalizeMirrorURL(mirrorURL); err != nil {
				return validation.New("github_mirror_url", err.Error())
			}
		}
	}
	return nil
}

// UpdateAdvancedSettingsRequest 更新高级系统参数请求（全部免重启热生效）。
type UpdateAdvancedSettingsRequest struct {
	CacheSizeBytes *int    `form:"cache_size_bytes" json:"cache_size_bytes"`
	CacheSizeMB    *int    `form:"cache_size_mb" json:"cache_size_mb"`
	AuthServer     *string `form:"auth_server" json:"auth_server"`
	NewAuthServer  *string `form:"new_auth_server" json:"new_auth_server"`
	BaiduPanAppID  *string `form:"baidupan_app_id" json:"baidupan_app_id"`
	LogLevel       *string `form:"log_level" json:"log_level"`
}

// EffectiveCacheSizeBytes 解析 cache_size_bytes 或 cache_size_mb 对应的字节数。
func (r UpdateAdvancedSettingsRequest) EffectiveCacheSizeBytes() *int {
	if r.CacheSizeBytes != nil {
		v := *r.CacheSizeBytes
		return &v
	}
	if r.CacheSizeMB != nil {
		v := *r.CacheSizeMB * 1024 * 1024
		return &v
	}
	return nil
}

// Validate 校验高级系统参数请求。
func (r UpdateAdvancedSettingsRequest) Validate() error {
	const (
		minCacheSizeMB = db.MinCacheSizeBytes / (1024 * 1024)
		maxCacheSizeMB = db.MaxCacheSizeBytes / (1024 * 1024)
	)
	if r.CacheSizeBytes != nil {
		if err := db.ValidateCacheSizeBytes(*r.CacheSizeBytes); err != nil {
			return validation.New("cache_size_bytes", err.Error())
		}
	}
	if r.CacheSizeMB != nil {
		if err := validation.RangeInt("cache_size_mb", *r.CacheSizeMB, minCacheSizeMB, maxCacheSizeMB); err != nil {
			return validation.New("cache_size_mb", db.ErrInvalidCacheSize.Error())
		}
	}
	if r.CacheSizeBytes != nil && r.CacheSizeMB != nil && *r.CacheSizeBytes != *r.CacheSizeMB*1024*1024 {
		return validation.New("cache_size_bytes", "cache_size_bytes 与 cache_size_mb 不一致")
	}
	if r.AuthServer != nil {
		if err := validation.HTTPURL("auth_server", *r.AuthServer, true); err != nil {
			return err
		}
	}
	if r.NewAuthServer != nil {
		if err := validation.HTTPURL("new_auth_server", *r.NewAuthServer, true); err != nil {
			return err
		}
	}
	if r.BaiduPanAppID != nil && strings.TrimSpace(*r.BaiduPanAppID) != "" {
		if err := validation.Length("baidupan_app_id", *r.BaiduPanAppID, 1, 128); err != nil {
			return err
		}
	}
	if r.LogLevel != nil {
		if _, ok := helpers.ParseLogLevel(*r.LogLevel); !ok {
			return validation.New("log_level", "必须是 debug、info、warn 或 error")
		}
	}
	return nil
}

// ToUpdate 转换为高级系统参数更新补丁。
func (r UpdateAdvancedSettingsRequest) ToUpdate() models.AdvancedSettingsUpdate {
	return models.AdvancedSettingsUpdate{
		CacheSizeBytes: r.EffectiveCacheSizeBytes(),
		AuthServer:     r.AuthServer,
		NewAuthServer:  r.NewAuthServer,
		BaiduPanAppID:  r.BaiduPanAppID,
		LogLevel:       r.LogLevel,
	}
}
