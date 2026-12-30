package controllers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"qmediasync/internal/helpers"
	"qmediasync/internal/medialibrary/emby"
	"qmediasync/internal/models"
	"qmediasync/internal/web/requests"
)

type webhookRejectLogKey struct {
	kind   models.MediaServerType
	reason string
	ip     string
}

type webhookRejectLogEntry struct {
	lastLoggedAt time.Time
	suppressed   int
}

const (
	webhookRejectLogWindow     = time.Minute
	webhookRejectLogMaxEntries = 512
)

var webhookRejectLogger = struct {
	mu      sync.Mutex
	entries map[webhookRejectLogKey]webhookRejectLogEntry
}{
	entries: make(map[webhookRejectLogKey]webhookRejectLogEntry),
}

// logWebhookRejected 输出脱敏的 Webhook 拒绝/忽略提示，并对同来源高频失败做窗口聚合防止刷爆日志。
func logWebhookRejected(kind models.MediaServerType, reasonCode, clientIP, format string, args ...any) {
	if helpers.AppLogger == nil {
		return
	}
	now := time.Now()
	key := webhookRejectLogKey{kind: kind, reason: reasonCode, ip: clientIP}
	var suppressed int
	webhookRejectLogger.mu.Lock()
	entry, exists := webhookRejectLogger.entries[key]
	if exists && now.Sub(entry.lastLoggedAt) < webhookRejectLogWindow {
		entry.suppressed++
		webhookRejectLogger.entries[key] = entry
		webhookRejectLogger.mu.Unlock()
		return
	}
	if exists {
		suppressed = entry.suppressed
	}
	if len(webhookRejectLogger.entries) >= webhookRejectLogMaxEntries {
		for k, v := range webhookRejectLogger.entries {
			if now.Sub(v.lastLoggedAt) >= webhookRejectLogWindow {
				delete(webhookRejectLogger.entries, k)
			}
		}
		if len(webhookRejectLogger.entries) >= webhookRejectLogMaxEntries {
			clear(webhookRejectLogger.entries)
		}
	}
	webhookRejectLogger.entries[key] = webhookRejectLogEntry{lastLoggedAt: now}
	webhookRejectLogger.mu.Unlock()

	if suppressed > 0 {
		helpers.AppLogger.Warnf(format+"（此前静默窗口内已省略 %d 条同类提示）", append(args, suppressed)...)
		return
	}
	helpers.AppLogger.Warnf(format, args...)
}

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
	clientIP := ctx.ClientIP()
	serverLabel := kind.DisplayName()
	if config.WebhookAuthEnabled {
		apiKey := apiKeyFromRequest(ctx)
		if apiKey == "" {
			logWebhookRejected(kind, "missing_api_key", clientIP, "%s Webhook 鉴权失败（来源 IP=%s）：请求未携带 API Key，请检查通知地址中的 api_key 参数或 X-API-Key 请求头", serverLabel, clientIP)
			ctx.JSON(http.StatusUnauthorized, gin.H{"message": "缺少 API Key"})
			return
		}
		if _, err := models.ValidateAPIKey(apiKey); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				logWebhookRejected(kind, "invalid_api_key", clientIP, "%s Webhook 鉴权失败（来源 IP=%s）：API Key 无效或已停用，请核对媒体服务器通知链接中的密钥", serverLabel, clientIP)
			} else {
				logWebhookRejected(kind, "api_key_verify_error", clientIP, "%s Webhook 鉴权校验异常（来源 IP=%s）：%s", serverLabel, clientIP, models.RedactEmbySnapshotError(err.Error()))
			}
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
		logWebhookRejected(kind, "invalid_body", clientIP, "%s Webhook 请求体读取失败（来源 IP=%s，HTTP %d）", serverLabel, clientIP, status)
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
		logWebhookRejected(kind, "invalid_payload", clientIP, "%s Webhook 请求格式无效（来源 IP=%s）：%s", serverLabel, clientIP, models.RedactEmbySnapshotError(err.Error()))
		ctx.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if config.ServerURL == "" || config.APIKey == "" {
		logWebhookRejected(kind, "unconfigured", clientIP, "%s Webhook 已忽略（来源 IP=%s）：媒体服务器地址或 API Key 尚未配置完整", serverLabel, clientIP)
		if managed {
			ctx.JSON(http.StatusServiceUnavailable, gin.H{"message": "Webhook 配置不完整"})
		} else {
			ctx.JSON(http.StatusOK, gin.H{"message": "webhook"})
		}
		return
	}
	if !config.Enabled {
		logWebhookRejected(kind, "disabled", clientIP, "%s Webhook 已忽略（来源 IP=%s）：媒体服务器总开关未开启", serverLabel, clientIP)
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
