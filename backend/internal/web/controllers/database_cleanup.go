package controllers

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/database/cleanup"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/web/requests"
)

// databaseCleanupRunner 允许测试替换底层清理执行器，生产环境默认调用共享单飞单例。
var databaseCleanupRunner = func(ctx context.Context, opts cleanup.CleanupOptions) (cleanup.CleanupResult, error) {
	return cleanup.DefaultCleanupService.Run(ctx, opts)
}

// CleanupDatabase 执行用户勾选的数据库历史清理与可选空间整理。
func CleanupDatabase(c *gin.Context) {
	var req requests.DatabaseCleanupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	result, err := databaseCleanupRunner(c.Request.Context(), cleanup.CleanupOptions{
		CleanSyncAndTransfer:    req.CleanSyncAndTransfer,
		CleanMediaServerHistory: req.CleanMediaServerHistory,
		CleanSessionsAndTemp:    req.CleanSessionsAndTemp,
		CleanScrapeRecords:      req.CleanScrapeRecords,
		CleanFailedBackups:      req.CleanFailedBackups,
		CompactDatabase:         req.CompactDatabase,
	})
	if err != nil {
		if errors.Is(err, cleanup.ErrCleanupInProgress) {
			httpapi.Failure(c, http.StatusConflict, httpapi.Error{
				Code:    "CLEANUP_IN_PROGRESS",
				Message: "数据库清理或维护正在进行中，请稍后再试",
				Cause:   err,
			})
			return
		}
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
			Code:    "INTERNAL_ERROR",
			Message: "清理数据库失败，请查看服务日志",
			Cause:   err,
		})
		return
	}

	httpapi.Success(c, http.StatusOK, result, result.Summary)
}
