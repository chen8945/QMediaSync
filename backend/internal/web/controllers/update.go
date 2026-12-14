package controllers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/updater"
	"qmediasync/internal/validation"
	"qmediasync/internal/web/requests"
)

func currentUpdateService() *updater.Service {
	if updater.DefaultService == nil {
		return updater.NewService(updater.ServiceOptions{})
	}
	return updater.DefaultService
}

// UpdateSettingsResponse 返回自动检查更新与自动更新配置及运行环境支持状态。
type UpdateSettingsResponse struct {
	AutoCheckUpdate       bool   `json:"auto_check_update"`
	AutoUpdate            bool   `json:"auto_update"`
	UpdateCheckCron       string `json:"update_check_cron"`
	OnlineUpdateSupported bool   `json:"online_update_supported"`
	IsPrereleaseCurrent   bool   `json:"is_prerelease_current"`
	AutoUpdateEligible    bool   `json:"auto_update_eligible"`
}

func buildUpdateSettingsResponse(svc *updater.Service, state configsettings.UpdateSettingsState) UpdateSettingsResponse {
	summary := svc.StatusSummary(state.AutoCheckUpdate)
	onlineSupported := summary.OnlineUpdateSupported
	autoUpdate := state.AutoCheckUpdate && state.AutoUpdate && onlineSupported
	return UpdateSettingsResponse{
		AutoCheckUpdate:       state.AutoCheckUpdate,
		AutoUpdate:            autoUpdate,
		UpdateCheckCron:       state.UpdateCheckCron,
		OnlineUpdateSupported: onlineSupported,
		IsPrereleaseCurrent:   summary.IsPrereleaseCurrent,
		AutoUpdateEligible:    onlineSupported && !summary.IsPrereleaseCurrent,
	}
}

// GetUpdateStatus 返回轻量版本状态摘要，并在开启自动检查且超过补查间隔时异步单飞补查。
func GetUpdateStatus(c *gin.Context) {
	svc := currentUpdateService()
	settingsState := configsettings.GetUpdateSettingsState()
	summary := svc.GetStatusAndMaybeCheck(settingsState.AutoCheckUpdate)
	httpapi.Success(c, http.StatusOK, summary, "获取更新状态成功")
}

// GetUpdateSettings 获取自动检查与自动更新策略配置。
func GetUpdateSettings(c *gin.Context) {
	svc := currentUpdateService()
	state := configsettings.GetUpdateSettingsState()
	httpapi.Success(c, http.StatusOK, buildUpdateSettingsResponse(svc, state), "获取更新设置成功")
}

// UpdateUpdateSettings 保存自动检查与自动更新策略配置，并热更新定时计划。
func UpdateUpdateSettings(c *gin.Context) {
	var req requests.UpdateUpdateSettingsRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	svc := currentUpdateService()
	currentState := configsettings.GetUpdateSettingsState()
	effectiveAutoCheck := currentState.AutoCheckUpdate
	if req.AutoCheckUpdate != nil {
		effectiveAutoCheck = *req.AutoCheckUpdate
	}
	effectiveAutoUpdate := currentState.AutoUpdate
	if req.AutoUpdate != nil {
		effectiveAutoUpdate = *req.AutoUpdate
	}
	if !effectiveAutoCheck {
		effectiveAutoUpdate = false
	}
	if req.AutoUpdate != nil && *req.AutoUpdate && effectiveAutoUpdate {
		if err := svc.CanOnlineUpdate(); err != nil {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(validation.New("auto_update", err.Error())))
			return
		}
	}

	saved, err := configsettings.SaveUpdateSettings(c.Request.Context(), req.ToUpdate())
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "保存更新设置失败", Cause: err})
		return
	}

	var warnings []string
	if err := synccron.UpdateAutoUpdateCron(); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("更新设置已保存，但自动检查定时任务应用失败：%v", err)
		}
		warnings = append(warnings, "更新设置已保存，但自动检查定时任务未更新，请重新保存重试")
	}
	latest := configsettings.GetUpdateSettingsState()
	svc.NotifyStatusChanged(latest.AutoCheckUpdate)
	if latest.AutoCheckUpdate {
		svc.MaybeTriggerBackgroundCheck(true)
	}
	httpapi.Success(c, http.StatusOK, buildUpdateSettingsResponse(svc, saved), "更新设置已保存", warnings...)
}

// GetLastRelease 获取最新版本列表。
func GetLastRelease(c *gin.Context) {
	releases, err := currentUpdateService().GetLastReleases(c.Request.Context(), c.Query("channel"), c.Query("force") == "1")
	if err != nil {
		writeUpdateError(c, err, "获取最新版本失败，请稍后重试")
		return
	}
	httpapi.Success(c, http.StatusOK, releases, "获取最新版本成功")
}

// GetUpdateChannel 获取当前生效的 GitHub 更新下载通道状态。
func GetUpdateChannel(c *gin.Context) {
	httpapi.Success(c, http.StatusOK, currentUpdateService().ActiveChannelStatus(), "获取更新通道状态成功")
}

// UpdateToVersion 启动在线更新到指定版本。
func UpdateToVersion(c *gin.Context) {
	svc := currentUpdateService()
	if err := svc.PreflightOnlineUpdate(); err != nil {
		writeUpdateError(c, err, "启动更新失败")
		return
	}
	var req requests.UpdateVersionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	progress, err := svc.StartUpdate(c.Request.Context(), req.Version, req.Channel)
	if err != nil {
		writeUpdateError(c, err, "启动更新失败")
		return
	}
	httpapi.Success(c, http.StatusAccepted, progress, "更新开始")
}

// UpdateProgress 获取当前更新进度快照。
func UpdateProgress(c *gin.Context) {
	progress := currentUpdateService().Progress()
	httpapi.Success(c, http.StatusOK, &progress, "更新进度")
}

// CancelUpdate 取消正在下载或校验中的更新任务。
func CancelUpdate(c *gin.Context) {
	progress, err := currentUpdateService().CancelUpdate()
	if err != nil {
		writeUpdateError(c, err, "取消更新失败")
		return
	}
	httpapi.Success(c, http.StatusOK, progress, "更新已取消")
}

func writeUpdateError(c *gin.Context, err error, fallbackMessage string) {
	if _, ok := errors.AsType[validation.Error](err); ok {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if opErr, ok := errors.AsType[*updater.OperationError](err); ok {
		status := opErr.HTTPStatus
		if status == 0 {
			status = http.StatusInternalServerError
		}
		httpapi.Failure(c, status, httpapi.Error{
			Code:    opErr.Code,
			Message: opErr.Message,
			Cause:   opErr.Cause,
		})
		return
	}
	httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
		Code:    "INTERNAL_ERROR",
		Message: fallbackMessage,
		Cause:   err,
	})
}
