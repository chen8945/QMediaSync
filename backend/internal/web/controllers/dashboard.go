package controllers

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/httpapi"
	"qmediasync/internal/web/dashboard"
)

// GetDashboardSummary 返回首页只读聚合总览。
func GetDashboardSummary(c *gin.Context) {
	summary := dashboard.BuildSummary(c.Request.Context())
	httpapi.Success(c, http.StatusOK, summary, "")
}
