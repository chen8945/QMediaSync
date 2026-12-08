package controllers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/httpapi"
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
