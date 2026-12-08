package controllers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	syncstrm "qmediasync/internal/strm/sync"
	"qmediasync/internal/validation"
	"qmediasync/internal/web/requests"
)

// StrmWebhookFile 受理单文件 STRM Webhook（POST /api/strm/webhook/files）。
func StrmWebhookFile(c *gin.Context) {
	idempotencyKey, err := requests.ValidateIdempotencyKey(c.GetHeader("Idempotency-Key"))
	if err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	var req requests.StrmWebhookFileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	result, err := syncstrm.SubmitWebhookFile(c.Request.Context(), syncstrm.WebhookFileRequest{
		SyncPathID:            req.SyncPathID,
		DirectoryUploadRuleID: req.DirectoryUploadRuleID,
		SourceType:            req.SourceType,
		AccountID:             req.AccountID,
		DownloadMeta:          req.DownloadMeta,
		RefreshMediaServers:   req.RefreshMediaServers,
		IdempotencyKey:        idempotencyKey,
		WebhookFileItem: syncstrm.WebhookFileItem{
			Action:     req.Action,
			RemotePath: req.RemotePath,
			Path:       req.Path,
			FileName:   req.FileName,
			FileID:     req.FileID,
			PickCode:   req.PickCode,
			ParentID:   req.ParentID,
			FileSize:   req.FileSize,
			Sha1:       req.Sha1,
			Mtime:      req.Mtime,
			LocalPath:  req.LocalPath,
		},
	})
	if err != nil {
		writeStrmWebhookError(c, err, "提交 STRM 单文件任务失败")
		return
	}
	httpapi.Success(c, http.StatusAccepted, result, "STRM 任务已受理")
}

// StrmWebhookFileBatch 受理批量文件 STRM Webhook（POST /api/strm/webhook/files/batch）。
func StrmWebhookFileBatch(c *gin.Context) {
	idempotencyKey, err := requests.ValidateIdempotencyKey(c.GetHeader("Idempotency-Key"))
	if err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	var req requests.StrmWebhookFileBatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	items := make([]syncstrm.WebhookFileItem, len(req.Items))
	for i, item := range req.Items {
		items[i] = syncstrm.WebhookFileItem{
			Action:               item.Action,
			RemotePath:           item.RemotePath,
			Path:                 item.Path,
			FileName:             item.FileName,
			FileID:               item.FileID,
			PickCode:             item.PickCode,
			ParentID:             item.ParentID,
			FileSize:             item.FileSize,
			Sha1:                 item.Sha1,
			Mtime:                item.Mtime,
			LocalPath:            item.LocalPath,
			ItemDownloadMeta:     item.DownloadMeta,
			ItemRefreshMediaFlag: item.RefreshMediaServers,
		}
	}

	result, err := syncstrm.SubmitWebhookFileBatch(c.Request.Context(), syncstrm.WebhookFileBatchRequest{
		SyncPathID:          req.SyncPathID,
		SourceType:          req.SourceType,
		AccountID:           req.AccountID,
		Action:              req.Action,
		DownloadMeta:        req.DownloadMeta,
		RefreshMediaServers: req.RefreshMediaServers,
		LocalPath:           req.LocalPath,
		IdempotencyKey:      idempotencyKey,
		Items:               items,
	})
	if err != nil {
		writeStrmWebhookError(c, err, "提交 STRM 批量任务失败")
		return
	}
	httpapi.Success(c, http.StatusAccepted, result, "STRM 批量任务已受理")
}

// StrmWebhookDirectory 受理目录级 STRM Webhook（POST /api/strm/webhook/directories）。
func StrmWebhookDirectory(c *gin.Context) {
	idempotencyKey, err := requests.ValidateIdempotencyKey(c.GetHeader("Idempotency-Key"))
	if err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	var req requests.StrmWebhookDirectoryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	result, err := syncstrm.SubmitWebhookDirectory(c.Request.Context(), syncstrm.WebhookDirectoryRequest{
		SyncPathID:          req.SyncPathID,
		SourceType:          req.SourceType,
		AccountID:           req.AccountID,
		DirectoryID:         req.DirectoryID,
		DirectoryPath:       req.DirectoryPath,
		RemotePath:          req.RemotePath,
		DownloadMeta:        req.DownloadMeta,
		RefreshMediaServers: req.RefreshMediaServers,
		LocalPath:           req.LocalPath,
		IdempotencyKey:      idempotencyKey,
	})
	if err != nil {
		writeStrmWebhookError(c, err, "提交 STRM 目录任务失败")
		return
	}
	httpapi.Success(c, http.StatusAccepted, result, "STRM 目录任务已受理")
}

func writeStrmWebhookError(c *gin.Context, err error, fallbackMessage string) {
	if batchErr, ok := errors.AsType[*syncstrm.WebhookBatchAllRejectedError](err); ok {
		httpapi.Failure(c, http.StatusUnprocessableEntity, httpapi.Error{
			Code:    "STRM_BATCH_ALL_REJECTED",
			Message: batchErr.Error(),
			Cause:   err,
			Data:    batchErr.Result,
		})
		return
	}
	if _, ok := errors.AsType[validation.Error](err); ok {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if errors.Is(err, syncstrm.ErrStrmTaskNotFound) {
		httpapi.Failure(c, http.StatusNotFound, httpapi.Error{
			Code:    "STRM_TASK_NOT_FOUND",
			Message: "STRM 任务不存在",
			Cause:   err,
		})
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		httpapi.Failure(c, http.StatusNotFound, httpapi.Error{
			Code:    "RESOURCE_NOT_FOUND",
			Message: "目标同步目录或规则不存在",
			Cause:   err,
		})
		return
	}
	if errors.Is(err, syncstrm.ErrIdempotencyKeyConflict) {
		httpapi.Failure(c, http.StatusConflict, httpapi.Error{
			Code:    "IDEMPOTENCY_KEY_CONFLICT",
			Message: err.Error(),
			Cause:   err,
		})
		return
	}
	if errors.Is(err, models.ErrStrmGenerationTaskNotCancellable) {
		httpapi.Failure(c, http.StatusConflict, httpapi.Error{
			Code:    "STRM_TASK_NOT_CANCELLABLE",
			Message: "当前 STRM 任务已结束，无法取消",
			Cause:   err,
		})
		return
	}
	httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
		Code:    "INTERNAL_ERROR",
		Message: fallbackMessage,
		Cause:   err,
	})
}
