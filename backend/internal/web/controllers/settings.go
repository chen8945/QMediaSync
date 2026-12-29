package controllers

import (
	"errors"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"

	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/medialibrary/emby"
	"qmediasync/internal/models"
	synccron "qmediasync/internal/scheduler/cron"
	directoryupload "qmediasync/internal/strm/upload"
	"qmediasync/internal/transfer"
	"qmediasync/internal/updater/github"
	"qmediasync/internal/validation"
	"qmediasync/internal/web/requests"
)

// LogSettingResponse 日志设置响应。
type LogSettingResponse struct {
	Level        string   `json:"level"`
	Levels       []string `json:"levels"`
	MaxSizeBytes int64    `json:"max_size_bytes"`
	MaxBackups   int      `json:"max_backups"`
	MaxAgeDays   int      `json:"max_age_days"`
}

func logSettingResponse(logConfig helpers.ConfigLog) LogSettingResponse {
	return LogSettingResponse{
		Level:        logConfig.Level,
		Levels:       helpers.LogLevelNames(),
		MaxSizeBytes: logConfig.MaxSizeBytes,
		MaxBackups:   logConfig.MaxBackups,
		MaxAgeDays:   logConfig.MaxAgeDays,
	}
}

// GetLogSetting 获取日志设置。
func GetLogSetting(c *gin.Context) {
	if snap := configruntime.Current(); snap.Generation > 0 {
		httpapi.Success(c, http.StatusOK, LogSettingResponse{
			Level:        snap.LogPolicy.Level,
			Levels:       helpers.LogLevelNames(),
			MaxSizeBytes: snap.LogPolicy.MaxSizeBytes,
			MaxBackups:   snap.LogPolicy.MaxBackups,
			MaxAgeDays:   snap.LogPolicy.MaxAgeDays,
		}, "获取日志设置成功")
		return
	}
	httpapi.Success(c, http.StatusOK, logSettingResponse(helpers.LogConfigSnapshot()), "获取日志设置成功")
}

// UpdateLogSetting 更新日志设置。
func UpdateLogSetting(c *gin.Context) {
	var req requests.UpdateLogSettingRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	level, _ := helpers.ParseLogLevel(req.Level)
	saved, err := configsettings.UpdateLogSettingPatchInDB(c.Request.Context(), helpers.LogSettingPatch{
		Level:        level,
		MaxSizeBytes: req.MaxSizeBytes,
		MaxBackups:   req.MaxBackups,
		MaxAgeDays:   req.MaxAgeDays,
	})
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "保存日志设置失败", Cause: err})
		return
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("安全审计：日志设置已更新，level=%s max_size_bytes=%d max_backups=%d max_age_days=%d ip=%s", saved.Level, saved.MaxSizeBytes, saved.MaxBackups, saved.MaxAgeDays, httpapi.ClientIP(c))
	}

	httpapi.Success(c, http.StatusOK, logSettingResponse(saved), "日志设置已更新")
}

// ParseEmby 手动解析 Emby 媒体信息。
func ParseEmby(c *gin.Context) { parseMediaLibrary(c, models.MediaServerEmby) }

// ParseJellyfin 手动解析 Jellyfin 媒体信息。
func ParseJellyfin(c *gin.Context) { parseMediaLibrary(c, models.MediaServerJellyfin) }
func parseMediaLibrary(c *gin.Context, kind models.MediaServerType) {
	if err := emby.StartParseMediaLibraryInfo(kind); err != nil {
		if errors.Is(err, emby.ErrMediaLibraryUnavailable) {
			httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "MEDIA_LIBRARY_UNAVAILABLE", Message: "请先启用并配置媒体库，或等待正在运行的任务完成", Cause: err})
		} else {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "启动媒体信息提取失败", Cause: err})
		}
		return
	}
	httpapi.Success(c, http.StatusAccepted, gin.H{"status": "submitted"}, "媒体信息提取任务已开始")
}

// GetCronNextTime 获取 Cron 表达式的下次执行时间。
func GetCronNextTime(c *gin.Context) {
	var req requests.GetCronNextTimeRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	times := helpers.GetNextTimeByCronStr(req.NormalizedCron(), 5)
	if times == nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "仅支持 5 位 cron 表达式或 robfig 描述符", Data: nil})
		return
	}
	var timeStrs []string
	for _, t := range times {
		timeStrs = append(timeStrs, t.Format("2006-01-02 15:04:05"))
	}
	httpapi.Success(c, http.StatusOK, timeStrs, "获取下次执行时间成功")
}

// ValidateCron 验证 Cron 表达式并返回描述。
func ValidateCron(c *gin.Context) {
	var req requests.ValidateCronRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	// 解析 Cron 表达式为可读描述
	scrapePath := &models.ScrapePath{}
	description := scrapePath.ParseCronDescription(req.NormalizedCronExpression())

	httpapi.Success(c, http.StatusOK, map[string]string{
		"description": description,
	}, "Cron 表达式有效")
}

// GetStrmDefaults 获取 STRM 生成默认规则（可被单个同步目录覆盖）。
func GetStrmDefaults(c *gin.Context) {
	strm, _, _ := configsettings.StrmConfigSnapshot()
	httpapi.Success(c, http.StatusOK, strm.ToMap(false, true), "获取 STRM 默认规则成功")
}

// UpdateStrmDefaults 更新 STRM 生成默认规则，不影响全局播放与加速开关。
func UpdateStrmDefaults(c *gin.Context) {
	var req requests.UpdateStrmDefaultsRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	saved, err := configsettings.SaveStrmDefaults(c.Request.Context(), req.ToModel(), req.LocalProxy)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "更新 STRM 默认规则失败", Cause: err})
		return
	}
	var warnings []string
	if err := synccron.UpdateStrmCron(); err != nil {
		helpers.AppLogger.Warnf("STRM 默认规则已保存，但全局定时同步更新失败：%v", err)
		warnings = append(warnings, "STRM 默认规则已保存，但全局定时同步未更新，请重新保存重试")
	}
	if err := directoryupload.NotifyGlobalExtensionsChanged(); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("STRM 默认规则已保存，但刷新目录监控扩展名失败：%v", err)
		}
		warnings = append(warnings, "STRM 默认规则已保存，但目录监控扩展名刷新失败，请稍后重试")
	}
	httpapi.Success(c, http.StatusOK, saved.ToMap(false, true), "STRM 默认规则已更新", warnings...)
}

// GetPlaybackSettings 获取全局 STRM 播放与加速设置（含 115 播放链接有效性检查）。
func GetPlaybackSettings(c *gin.Context) {
	httpapi.Success(c, http.StatusOK, configsettings.GetPlaybackSettingsState(), "获取播放设置成功")
}

// UpdatePlaybackSettings 更新全局 STRM 播放与加速设置，保存后即时热生效。
func UpdatePlaybackSettings(c *gin.Context) {
	var req requests.UpdatePlaybackSettingsRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	saved, err := configsettings.SavePlaybackSettings(c.Request.Context(), req.ToUpdate())
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "更新播放设置失败", Cause: err})
		return
	}
	httpapi.Success(c, http.StatusOK, saved, "播放设置已更新")
}

// TransferProvidersResponse 网盘与传输策略响应。
type TransferProvidersResponse struct {
	DownloadThreads                   int   `json:"download_threads"`
	UploadThreads                     int   `json:"upload_threads"`
	FileDetailThreads                 int   `json:"file_detail_threads"`
	OpenlistQPS                       int   `json:"openlist_qps"`
	OpenlistRetry                     int   `json:"openlist_retry"`
	OpenlistRetryDelaySeconds         int   `json:"openlist_retry_delay_seconds"`
	BaiduPanApiQPS                    int   `json:"baidupan_api_qps"`
	FileListPageSize                  int   `json:"file_list_page_size"`
	UploadRapidWaitEnabled            int   `json:"upload_rapid_wait_enabled"`
	UploadRapidWaitTimeoutSeconds     int   `json:"upload_rapid_wait_timeout_seconds"`
	UploadRapidWaitIntervalSeconds    int   `json:"upload_rapid_wait_interval_seconds"`
	UploadRapidWaitMaxIntervalSeconds int   `json:"upload_rapid_wait_max_interval_seconds"`
	UploadRapidWaitMaxAttempts        int   `json:"upload_rapid_wait_max_attempts"`
	UploadRapidWaitMinSize            int64 `json:"upload_rapid_wait_min_size"`
	UploadRapidWaitForceSize          int64 `json:"upload_rapid_wait_force_size"`
	UploadRapidWaitSkipUpload         int   `json:"upload_rapid_wait_skip_upload"`
}

func transferProvidersResponse(snap models.SettingThreadAndRapidWait) TransferProvidersResponse {
	baiduQPS := snap.BaiduPanApiQPS
	if baiduQPS <= 0 {
		baiduQPS = models.DefaultBaiduPanApiQPS
	}
	return TransferProvidersResponse{
		DownloadThreads:                   snap.DownloadThreads,
		UploadThreads:                     snap.UploadThreads,
		FileDetailThreads:                 snap.FileDetailThreads,
		OpenlistQPS:                       snap.OpenlistQPS,
		OpenlistRetry:                     snap.OpenlistRetry,
		OpenlistRetryDelaySeconds:         snap.OpenlistRetryDelaySeconds,
		BaiduPanApiQPS:                    baiduQPS,
		FileListPageSize:                  snap.GetFileListPageSize(),
		UploadRapidWaitEnabled:            snap.UploadRapidWaitEnabled,
		UploadRapidWaitTimeoutSeconds:     snap.UploadRapidWaitTimeoutSeconds,
		UploadRapidWaitIntervalSeconds:    snap.UploadRapidWaitIntervalSeconds,
		UploadRapidWaitMaxIntervalSeconds: snap.UploadRapidWaitMaxIntervalSeconds,
		UploadRapidWaitMaxAttempts:        snap.UploadRapidWaitMaxAttempts,
		UploadRapidWaitMinSize:            snap.UploadRapidWaitMinSize,
		UploadRapidWaitForceSize:          snap.UploadRapidWaitForceSize,
		UploadRapidWaitSkipUpload:         snap.UploadRapidWaitSkipUpload,
	}
}

// GetTransferProviders 获取网盘与传输策略配置。
func GetTransferProviders(c *gin.Context) {
	httpapi.Success(c, http.StatusOK, transferProvidersResponse(configsettings.GetThreadSettingsSnapshot()), "获取网盘与传输策略成功")
}

func isRapidWaitEffectivelyEnabled(snap models.SettingThreadAndRapidWait) bool {
	return snap.UploadRapidWaitEnabled == 1 &&
		(snap.UploadRapidWaitTimeoutSeconds > 0 || snap.UploadRapidWaitMaxAttempts > 0)
}

// UpdateTransferProviders 更新网盘与传输策略配置（包含 115、OpenList 与百度网盘独立 QPS）。
func UpdateTransferProviders(c *gin.Context) {
	var req requests.UpdateThreadsRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	before := configsettings.GetThreadSettingsSnapshot()
	warnings, err := configsettings.SaveThreadSettings(c.Request.Context(), req.ToUpdate())
	if err != nil {
		if _, ok := errors.AsType[validation.Error](err); ok {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
			return
		}
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "更新网盘与传输策略失败", Cause: err})
		return
	}
	after := configsettings.GetThreadSettingsSnapshot()
	if isRapidWaitEffectivelyEnabled(before) && !isRapidWaitEffectivelyEnabled(after) {
		transfer.WakeUploadRapidWaitTasks()
	}
	httpapi.Success(c, http.StatusOK, transferProvidersResponse(after), "网盘与传输策略已更新", warnings...)
}

// AccessSecuritySettingsResponse 访问与代理安全设置响应。
type AccessSecuritySettingsResponse struct {
	TrustedOrigins        []string `json:"trusted_origins"`
	TrustedProxies        []string `json:"trusted_proxies"`
	DefaultTrustedProxies []string `json:"default_trusted_proxies"`
}

func accessSecuritySettingsResponse(state configsettings.AccessSecuritySettingsState) AccessSecuritySettingsResponse {
	return AccessSecuritySettingsResponse{
		TrustedOrigins:        state.TrustedOrigins,
		TrustedProxies:        state.TrustedProxies,
		DefaultTrustedProxies: slices.Clone(configruntime.DefaultTrustedProxyCIDRs),
	}
}

// GetAccessSecuritySettings 获取受信任来源与受信任反向代理配置。
func GetAccessSecuritySettings(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	httpapi.Success(c, http.StatusOK, accessSecuritySettingsResponse(configsettings.GetAccessSecuritySettingsState()), "获取访问安全设置成功")
}

// UpdateAccessSecuritySettings 更新受信任来源与受信任反向代理配置，保存即通过原子快照热生效。
func UpdateAccessSecuritySettings(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	var req requests.UpdateAccessSecurityRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	saved, err := configsettings.SaveAccessSecuritySettings(c.Request.Context(), req.ToUpdate())
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "保存访问安全设置失败", Cause: err})
		return
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("安全审计：访问安全设置已更新，trusted_origins=%d trusted_proxies=%d ip=%s", len(saved.TrustedOrigins), len(saved.TrustedProxies), httpapi.ClientIP(c))
	}
	httpapi.Success(c, http.StatusOK, accessSecuritySettingsResponse(saved), "访问安全设置已更新")
}

// NetworkSettingsResponse 系统网络代理与 GitHub 更新镜像设置响应。
type NetworkSettingsResponse struct {
	OutboundProxyURL       string               `json:"outbound_proxy_url"`
	HTTPProxy              string               `json:"http_proxy"`
	CredentialsMasked      bool                 `json:"credentials_masked"`
	GitHubMirrorURL        string               `json:"github_mirror_url"`
	BuiltinGitHubMirrorURL string               `json:"builtin_github_mirror_url"`
	ActiveGitHubChannel    github.ChannelStatus `json:"active_github_channel"`
}

func currentNetworkSettingsResponse() NetworkSettingsResponse {
	storedProxy := configsettings.GetHTTPProxy()
	storedMirror := configsettings.GetGitHubMirrorURL()
	if snap := configruntime.Current(); snap.Generation > 0 {
		if storedProxy == "" {
			storedProxy = snap.Advanced.OutboundProxyURL
		}
		if storedMirror == "" {
			storedMirror = snap.Advanced.GitHubMirrorURL
		}
	}
	redacted := validation.RedactProxyURL(storedProxy)
	return NetworkSettingsResponse{
		OutboundProxyURL:       redacted,
		HTTPProxy:              redacted,
		CredentialsMasked:      redacted != storedProxy,
		GitHubMirrorURL:        storedMirror,
		BuiltinGitHubMirrorURL: github.GithubProxyURL,
		ActiveGitHubChannel:    github.GetManager().ActiveChannelStatus(),
	}
}

// GetNetworkSettings 获取系统出站代理与 GitHub 更新镜像配置。
func GetNetworkSettings(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	httpapi.Success(c, http.StatusOK, currentNetworkSettingsResponse(), "获取网络设置成功")
}

// UpdateNetworkSettings 更新系统出站代理与 GitHub 更新镜像配置，保存后立即热应用。
func UpdateNetworkSettings(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	var req requests.UpdateNetworkSettingsRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	update := req.ToUpdate()
	var secrets []string
	if update.OutboundProxyURL != nil && *update.OutboundProxyURL != "" {
		secrets = append(secrets, *update.OutboundProxyURL)
	}
	warnings, err := configsettings.SaveNetworkSettings(c.Request.Context(), update)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "更新网络设置失败", Cause: err, Secrets: secrets})
		return
	}
	resp := currentNetworkSettingsResponse()
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("安全审计：网络设置已更新，outbound_proxy=%q github_mirror=%q ip=%s", resp.OutboundProxyURL, github.SanitizeMirrorURLForDisplay(resp.GitHubMirrorURL), httpapi.ClientIP(c))
	}
	httpapi.Success(c, http.StatusOK, resp, "网络设置已更新", warnings...)
}

// NetworkProxyTestResult 出站代理连通性测试摘要。
type NetworkProxyTestResult struct {
	Success      bool                     `json:"success"`
	ProxyURL     string                   `json:"proxy_url"`
	ErrorMessage string                   `json:"error_message,omitempty"`
	Detailed     *helpers.ProxyTestResult `json:"detailed,omitempty"`
}

// NetworkMirrorTestResult GitHub 自定义镜像连通性测试摘要。
type NetworkMirrorTestResult struct {
	Success      bool   `json:"success"`
	MirrorURL    string `json:"mirror_url"`
	LatencyMS    int64  `json:"latency_ms"`
	ErrorMessage string `json:"error_message,omitempty"`
}

// NetworkTestResult 综合网络连通性测试结果。
type NetworkTestResult struct {
	Proxy        *NetworkProxyTestResult  `json:"proxy,omitempty"`
	GitHubMirror *NetworkMirrorTestResult `json:"github_mirror,omitempty"`
}

// TestNetworkSettings 测试系统出站代理和/或 GitHub 自定义镜像连通性，不修改已保存配置或连接缓存。
func TestNetworkSettings(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	var req requests.TestNetworkSettingsRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	target := req.EffectiveTarget()
	submittedProxy := req.EffectiveOutboundProxyURL()
	resolvedProxy := ""
	if submittedProxy != "" {
		resolvedProxy = configsettings.ResolveHTTPProxy(submittedProxy, configsettings.GetHTTPProxy(), req.PreserveProxyCredentials)
	}
	mirrorURL := req.EffectiveGitHubMirrorURL()
	if mirrorURL != "" {
		if normalized, err := github.NormalizeMirrorURL(mirrorURL); err == nil {
			mirrorURL = normalized
		}
	}

	result := NetworkTestResult{}
	var testErr error
	var secrets []string
	if resolvedProxy != "" {
		secrets = append(secrets, resolvedProxy)
	}

	testProxy := target == "proxy" || (target == "all" && resolvedProxy != "")
	testMirror := target == "github_mirror" || (target == "all" && mirrorURL != "")

	if testProxy {
		proxyResult := &NetworkProxyTestResult{
			ProxyURL: validation.RedactProxyURL(resolvedProxy),
		}
		if req.Detailed == 1 {
			detailed, err := helpers.TestHttpProxyAdvancedWithContext(c.Request.Context(), resolvedProxy)
			if detailed != nil {
				proxyResult.Detailed = detailed
				proxyResult.Success = detailed.Success
				if !detailed.Success {
					proxyResult.ErrorMessage = detailed.ErrorMessage
				}
			}
			if err != nil {
				proxyResult.Success = false
				if proxyResult.ErrorMessage == "" {
					proxyResult.ErrorMessage = "出站代理连接测试失败"
				}
				testErr = errors.Join(testErr, err)
			} else if !proxyResult.Success {
				testErr = errors.Join(testErr, errors.New(proxyResult.ErrorMessage))
			}
		} else {
			ok, err := helpers.TestHttpProxyWithContext(c.Request.Context(), resolvedProxy)
			proxyResult.Success = ok && err == nil
			if err != nil {
				proxyResult.ErrorMessage = "出站代理连接测试失败"
				testErr = errors.Join(testErr, err)
			} else if !ok {
				proxyResult.ErrorMessage = "出站代理连接测试失败"
				testErr = errors.Join(testErr, errors.New("出站代理连接测试失败"))
			}
		}
		result.Proxy = proxyResult
	}

	if testMirror {
		// 与运行期 Tier 1 资产下载通道保持一致，自定义 GitHub 镜像始终直连探测，不叠加出站代理。
		latency, err := github.TestMirrorConnection(c.Request.Context(), mirrorURL)
		mirrorResult := &NetworkMirrorTestResult{
			Success:   err == nil,
			MirrorURL: github.SanitizeMirrorURLForDisplay(mirrorURL),
			LatencyMS: latency.Milliseconds(),
		}
		if err != nil {
			mirrorResult.ErrorMessage = "GitHub 更新镜像连接测试失败"
			testErr = errors.Join(testErr, err)
		}
		result.GitHubMirror = mirrorResult
	}

	if testErr != nil {
		code, message := "NETWORK_TEST_FAILED", "网络连接测试失败"
		if testProxy && !testMirror {
			code, message = "PROXY_TEST_FAILED", "出站代理连接测试失败"
		} else if testMirror && !testProxy {
			code, message = "MIRROR_TEST_FAILED", "GitHub 更新镜像连接测试失败"
		}
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
			Code:    code,
			Message: message,
			Cause:   testErr,
			Secrets: secrets,
			Data:    result,
		})
		return
	}
	httpapi.Success(c, http.StatusOK, result, "网络连接测试成功")
}
