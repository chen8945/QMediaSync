package controllers

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/playback"
	"qmediasync/internal/requests"
)

// GetOpenListFileUrl 获取 OpenList 文件直链并 302 重定向，底层统一经 playback.DirectLinkService 解析与缓存。
func GetOpenListFileUrl(c *gin.Context) {
	var req requests.OpenListFileURLRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "参数错误", Cause: err})
		return
	}
	if err := req.Validate(); err != nil {
		writeAccountValidationError(c, err)
		return
	}
	directReq := playback.DirectLinkRequest{
		SourceType: models.SourceTypeOpenList,
		AccountID:  req.AccountID,
		FileKey:    req.Path,
		UserAgent:  c.Request.UserAgent(),
	}
	link, err := activeDirectLinkService().Resolve(c.Request.Context(), directReq)
	if err != nil {
		writeDirectLinkResolveError(c, directReq, err, "获取文件详情失败")
		return
	}
	c.Redirect(http.StatusFound, link.URL)
}
