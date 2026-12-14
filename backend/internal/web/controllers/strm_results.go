package controllers

import (
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	syncstrm "qmediasync/internal/strm/sync"
	"qmediasync/internal/web/requests"
)

// ListStrmTasks 分页查询 STRM 任务列表（GET /api/strm/tasks），默认只列顶层任务。
func ListStrmTasks(c *gin.Context) {
	var req requests.StrmResultsRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	result, err := syncstrm.ListStrmTasks(c.Request.Context(), syncstrm.StrmTaskListQuery{
		Page:                  req.Page,
		PageSize:              req.PageSize,
		ID:                    req.ID,
		ParentTaskID:          req.ParentTaskID,
		UploadTaskID:          req.UploadTaskID,
		SyncPathID:            req.SyncPathID,
		DirectoryUploadRuleID: req.DirectoryUploadRuleID,
		RequestID:             req.RequestID,
		Status:                models.StrmGenerationStatus(req.Status),
		Source:                models.StrmGenerationSource(req.Source),
		TaskType:              models.StrmGenerationTaskType(req.TaskType),
		SourceType:            models.SourceType(req.SourceType),
	})
	if err != nil {
		writeStrmWebhookError(c, err, "读取 STRM 任务列表失败")
		return
	}
	httpapi.Success(c, http.StatusOK, result, "")
}

// GetStrmTaskDetail 查询单条 STRM 任务详情（GET /api/strm/tasks/:id），支持 ?include_children=true 与 ?request_id=...。
func GetStrmTaskDetail(c *gin.Context) {
	var req requests.StrmTaskDetailRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	rawID := strings.TrimSpace(c.Param("id"))
	parsedID, err := strconv.ParseUint(rawID, 10, strconv.IntSize)
	if err != nil || parsedID > math.MaxInt64 {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{
			Code:        "INVALID_REQUEST",
			Message:     "请求参数错误",
			Cause:       err,
			FieldErrors: []httpapi.FieldError{{Field: "id", Message: "必须是非负整数"}},
		})
		return
	}
	if parsedID == 0 && req.RequestID == "" {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{
			Code:        "INVALID_REQUEST",
			Message:     "请求参数错误",
			FieldErrors: []httpapi.FieldError{{Field: "id", Message: "任务 ID 或 request_id 至少需要提供一个"}},
		})
		return
	}

	detail, err := syncstrm.GetStrmTaskDetail(c.Request.Context(), uint(parsedID), syncstrm.StrmTaskDetailOptions{
		IncludeChildren: req.IncludeChildren,
		RequestID:       req.RequestID,
	})
	if err != nil {
		writeStrmWebhookError(c, err, "读取 STRM 任务详情失败")
		return
	}
	httpapi.Success(c, http.StatusOK, detail, "")
}

// CancelStrmTask 取消待执行或运行中的 STRM 任务（POST /api/strm/tasks/:id/cancel）。
func CancelStrmTask(c *gin.Context) {
	taskID, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	result, err := syncstrm.CancelStrmTask(c.Request.Context(), taskID)
	if err != nil {
		writeStrmWebhookError(c, err, "取消 STRM 任务失败")
		return
	}
	httpapi.Success(c, http.StatusOK, result, "STRM 任务已取消")
}
