package controllers

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/playback"
)

func activeDirectLinkService() *playback.DirectLinkService {
	return playback.DefaultDirectLinkService
}

func directLinkErrorSecrets(ctx context.Context, req playback.DirectLinkRequest) []string {
	if db.Db == nil {
		return nil
	}
	var account *models.Account
	switch {
	case req.AccountID > 0:
		acc, err := models.ReadAccount(ctx, req.AccountID)
		if err == nil {
			account = acc
		}
	case strings.TrimSpace(req.UserID) != "":
		var acc models.Account
		if err := db.Db.WithContext(ctx).Where("provider_user_id = ?", req.UserID).First(&acc).Error; err == nil {
			account = &acc
		}
	}
	if account == nil {
		return nil
	}
	secrets := make([]string, 0, 3)
	for _, value := range []string{account.Token, account.RefreshToken, account.Password} {
		if value != "" {
			secrets = append(secrets, value)
		}
	}
	return secrets
}

func writeDirectLinkResolveError(c *gin.Context, req playback.DirectLinkRequest, err error, upstreamMessage string) {
	secrets := directLinkErrorSecrets(c.Request.Context(), req)
	switch {
	case errors.Is(err, playback.ErrDirectLinkInvalidRequest):
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{
			Code:    "INVALID_REQUEST",
			Message: "参数错误",
			Cause:   err,
			Secrets: secrets,
		})
	case errors.Is(err, playback.ErrDirectLinkAccountSourceMismatch):
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{
			Code:    "INVALID_REQUEST",
			Message: "网盘账号来源类型不匹配",
			Cause:   err,
			Secrets: secrets,
		})
	case errors.Is(err, playback.ErrDirectLinkAccountNotFound):
		writeAccountLookupError(c, gorm.ErrRecordNotFound)
	case errors.Is(err, playback.ErrDirectLinkLocalFileLookup):
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			writeCloudUpstreamError(c, err, upstreamMessage, secrets...)
			return
		}
		status, code, message := http.StatusInternalServerError, "INTERNAL_ERROR", "查询 115 原文件失败"
		if errors.Is(err, playback.ErrDirectLinkFileNotFound) || errors.Is(err, gorm.ErrRecordNotFound) {
			status, code, message = http.StatusNotFound, "RESOURCE_NOT_FOUND", "原文件不存在"
		}
		httpapi.Failure(c, status, httpapi.Error{
			Code:    code,
			Message: message,
			Cause:   err,
			Secrets: secrets,
		})
	case errors.Is(err, playback.ErrDirectLinkFileNotFound):
		writeCloudFileLookupError(c, gorm.ErrRecordNotFound)
	case errors.Is(err, playback.ErrDirectLinkEmptyResult):
		httpapi.Failure(c, http.StatusBadGateway, httpapi.Error{
			Code:    "UPSTREAM_RESPONSE_INVALID",
			Message: upstreamMessage,
			Cause:   err,
			Secrets: secrets,
		})
	default:
		writeCloudUpstreamError(c, err, upstreamMessage, secrets...)
	}
}
