package controllers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/helpers"
	"qmediasync/internal/medialibrary/emby"
	"qmediasync/internal/models"
	"qmediasync/internal/web/requests"
)

type EmbyEvent = requests.EmbyWebhookRequest

func webhookNotificationEventFromRequest(event EmbyEvent) emby.WebhookNotificationEvent {
	return emby.WebhookNotificationEvent{
		Event:    event.Event,
		Date:     event.Date,
		ServerID: event.Server.ID,
		Item: emby.WebhookNotificationItem{
			ID:                event.Item.ID,
			Type:              event.Item.Type,
			Name:              event.Item.Name,
			SeriesName:        event.Item.SeriesName,
			SeriesID:          event.Item.SeriesId,
			SeasonID:          event.Item.SeasonId,
			ParentIndexNumber: event.Item.ParentIndexNumber,
			IndexNumber:       event.Item.IndexNumber,
		},
	}
}

// Webhook 持久接收 Emby 条目事件；成功只表示保存，后台核验后执行。
func Webhook(ctx *gin.Context) { mediaLibraryWebhook(ctx, models.MediaServerEmby) }

// JellyfinWebhook 接收官方插件标准 JSON，缺失删除路径不补造历史证据。
func JellyfinWebhook(ctx *gin.Context) { mediaLibraryWebhook(ctx, models.MediaServerJellyfin) }

func mediaLibraryWebhook(ctx *gin.Context, kind models.MediaServerType) {
	receivedAt := time.Now()
	config, err := models.ReadMediaLibraryConfigSnapshot(kind)
	if err != nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"message": "Webhook 配置读取失败"})
		return
	}
	if config.WebhookAuthEnabled {
		apiKey := apiKeyFromRequest(ctx)
		if apiKey == "" {
			ctx.JSON(http.StatusUnauthorized, gin.H{"message": "缺少 API Key"})
			return
		}
		if _, err := models.ValidateAPIKey(apiKey); err != nil {
			ctx.JSON(http.StatusUnauthorized, gin.H{"message": "API Key 无效"})
			return
		}
	}
	if ctx.Request.Body == nil {
		ctx.Request.Body = http.NoBody
	}
	body, err := io.ReadAll(http.MaxBytesReader(ctx.Writer, ctx.Request.Body, requests.EmbyWebhookMaxBytes))
	if err != nil {
		status := http.StatusBadRequest
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			status = http.StatusRequestEntityTooLarge
		}
		ctx.JSON(status, gin.H{"message": "Webhook 请求体读取失败"})
		return
	}
	var event EmbyEvent
	var envelope models.EmbyWebhookEnvelope
	var playback models.EmbyPlaybackWebhook
	managed := false
	if kind == models.MediaServerJellyfin {
		request, parseErr := requests.ParseJellyfinWebhook(body)
		err = parseErr
		event, envelope, playback, managed = request.NotificationEvent(), request.ToEnvelope(), request.Playback(), request.Managed()
	} else {
		event, err = requests.ParseEmbyWebhook(body)
		envelope, managed = event.ToEnvelope(), event.Managed()
		if err == nil && strings.HasPrefix(event.Event, "playback.") {
			err = json.Unmarshal(body, &playback)
		}
	}
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if config.ServerURL == "" || config.APIKey == "" {
		if managed {
			ctx.JSON(http.StatusServiceUnavailable, gin.H{"message": "Webhook 配置不完整"})
		} else {
			ctx.JSON(http.StatusOK, gin.H{"message": "webhook"})
		}
		return
	}
	if !config.Enabled {
		ctx.JSON(http.StatusOK, gin.H{"message": "webhook"})
		return
	}
	notificationEvent := webhookNotificationEventFromRequest(event)
	if managed {
		record, err := emby.ReceiveWebhook(ctx.Request.Context(), envelope)
		if err != nil {
			helpers.AppLogger.Warnf("媒体通知保存失败，本次通知不会被处理：%v", err)
			ctx.JSON(http.StatusServiceUnavailable, gin.H{"message": "Webhook 保存失败"})
			return
		}
		notificationEvent = emby.EnrichNotificationEventWithHistory(notificationEvent, record)
		// 同步 Emby 条目到本地与两端联动删除均由持久 worker 核验执行。
	}
	if notificationEvent.Event != "" && (config.MediaNotificationEnabled || notificationEvent.Event == "library.new" && config.ExtractMediaInfoEnabled) {
		emby.QueueMediaWebhookNotification(config, notificationEvent, envelope, playback, receivedAt)
	}
	ctx.JSON(http.StatusOK, gin.H{"message": "webhook"})
}
