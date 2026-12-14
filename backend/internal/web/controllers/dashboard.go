package controllers

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/httpapi"
	"qmediasync/internal/web/dashboard"
)

// GetDashboardSummary 返回首页只读聚合总览，支持通过可选 sections 查询参数按子域按需聚合。
func GetDashboardSummary(c *gin.Context) {
	sections, err := dashboard.ParseSections(c.Query("sections"))
	if err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{
			Code:    "INVALID_REQUEST",
			Message: err.Error(),
			Cause:   err,
			FieldErrors: []httpapi.FieldError{
				{Field: "sections", Message: err.Error()},
			},
		})
		return
	}
	summary := dashboard.GetSummarySections(c.Request.Context(), sections)
	httpapi.Success(c, http.StatusOK, summary, "")
}
