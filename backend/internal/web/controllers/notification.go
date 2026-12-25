package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
	notificationconfig "qmediasync/internal/notification/config"
	notificationmanager "qmediasync/internal/notification/manager"
	"qmediasync/internal/scheduler/telegram"
	"qmediasync/internal/validation"
	"qmediasync/internal/web/requests"
)

type notificationChannelResponse struct {
	ID          uint   `json:"id"`
	ChannelType string `json:"channel_type"`
	ChannelName string `json:"channel_name"`
	Description string `json:"description"`
	IsEnabled   bool   `json:"is_enabled"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

func toNotificationChannelResponse(channel models.NotificationChannel) notificationChannelResponse {
	return notificationChannelResponse{
		ID:          channel.ID,
		ChannelType: channel.ChannelType,
		ChannelName: channel.ChannelName,
		Description: channel.Description,
		IsEnabled:   channel.IsEnabled,
		CreatedAt:   channel.CreatedAt,
		UpdatedAt:   channel.UpdatedAt,
	}
}

func toNotificationChannelResponses(channels []models.NotificationChannel) []notificationChannelResponse {
	responses := make([]notificationChannelResponse, 0, len(channels))
	for _, channel := range channels {
		responses = append(responses, toNotificationChannelResponse(channel))
	}
	return responses
}

// GetNotificationChannels 获取所有通知渠道。
func GetNotificationChannels(c *gin.Context) {
	var channels []models.NotificationChannel
	if err := db.Db.WithContext(c.Request.Context()).Order("id ASC").Find(&channels).Error; err != nil {
		writeNotificationError(c, err, "获取通知渠道失败")
		return
	}
	httpapi.Success(c, http.StatusOK, toNotificationChannelResponses(channels), "获取成功")
}

func parseNotificationChannelID(c *gin.Context) (uint, bool) {
	idReq, err := requests.ParsePositiveIDRequest(c.Param("id"))
	if err != nil {
		writeNotificationError(c, err, "参数错误")
		return 0, false
	}
	return idReq.ID, true
}

func saveNotificationChannel[Req any](
	c *gin.Context,
	create bool,
	channelType string,
	save func(context.Context, Req) (notificationconfig.Result, error),
) {
	var req Req
	if !bindNotificationJSON(c, &req) {
		return
	}
	result, err := save(c.Request.Context(), req)
	if err != nil {
		errMessage := "更新渠道失败"
		if create {
			errMessage = "创建渠道失败"
		}
		writeNotificationError(c, err, errMessage)
		return
	}
	status := http.StatusOK
	message := "更新成功"
	if create {
		status = http.StatusCreated
		message = "创建成功"
		c.Header("Location", fmt.Sprintf("/api/setting/notification/channels/%s/%d", channelType, result.Channel.ID))
	}
	httpapi.Success(c, status, toNotificationChannelResponse(result.Channel), message, result.Warnings...)
}

func getNotificationChannel[Cfg any](
	c *gin.Context,
	channelType string,
	project func(Cfg) any,
) {
	c.Header("Cache-Control", "no-store, private")
	channelID, ok := parseNotificationChannelID(c)
	if !ok {
		return
	}
	var channel models.NotificationChannel
	if err := db.Db.WithContext(c.Request.Context()).First(&channel, channelID).Error; err != nil {
		writeNotificationLookupError(c, err, false)
		return
	}
	if channel.ChannelType != channelType {
		writeNotificationError(c, notificationconfig.ErrChannelTypeMismatch, "渠道类型不匹配")
		return
	}
	var cfg Cfg
	if err := db.Db.WithContext(c.Request.Context()).Where("channel_id = ?", channel.ID).First(&cfg).Error; err != nil {
		writeNotificationLookupError(c, err, true)
		return
	}
	var configData any = cfg
	if project != nil {
		configData = project(cfg)
	}
	httpapi.Success(c, http.StatusOK, gin.H{
		"channel": toNotificationChannelResponse(channel),
		"config":  configData,
	}, "获取成功")
}

// CreateTelegramChannel 创建 Telegram 渠道。
func CreateTelegramChannel(c *gin.Context) {
	saveNotificationChannel(c, true, "telegram", func(ctx context.Context, r requests.CreateTelegramChannelRequest) (notificationconfig.Result, error) {
		edit, cfg := r.Input()
		return notificationconfig.CreateTelegram(ctx, edit, cfg)
	})
}

// CreateMeoWChannel 创建 MeoW 渠道。
func CreateMeoWChannel(c *gin.Context) {
	saveNotificationChannel(c, true, "meow", func(ctx context.Context, r requests.CreateMeoWChannelRequest) (notificationconfig.Result, error) {
		edit, cfg := r.Input()
		return notificationconfig.CreateMeoW(ctx, edit, cfg)
	})
}

// CreateBarkChannel 创建 Bark 渠道。
func CreateBarkChannel(c *gin.Context) {
	saveNotificationChannel(c, true, "bark", func(ctx context.Context, r requests.CreateBarkChannelRequest) (notificationconfig.Result, error) {
		edit, cfg := r.Input()
		return notificationconfig.CreateBark(ctx, edit, cfg)
	})
}

// CreateServerChanChannel 创建 Server 酱渠道。
func CreateServerChanChannel(c *gin.Context) {
	saveNotificationChannel(c, true, "serverchan", func(ctx context.Context, r requests.CreateServerChanChannelRequest) (notificationconfig.Result, error) {
		edit, cfg := r.Input()
		return notificationconfig.CreateServerChan(ctx, edit, cfg)
	})
}

// CreateCustomWebhookChannel 创建自定义 Webhook 渠道。
func CreateCustomWebhookChannel(c *gin.Context) {
	saveNotificationChannel(c, true, "webhook", func(ctx context.Context, r requests.CustomWebhookChannelRequest) (notificationconfig.Result, error) {
		return notificationconfig.CreateWebhook(ctx, r.Input())
	})
}

// UpdateCustomWebhookChannel 更新自定义 Webhook 渠道配置。
func UpdateCustomWebhookChannel(c *gin.Context) {
	saveNotificationChannel(c, false, "webhook", func(ctx context.Context, r requests.CustomWebhookChannelRequest) (notificationconfig.Result, error) {
		return notificationconfig.UpdateWebhook(ctx, r.Input())
	})
}

// UpdateTelegramChannel 更新 Telegram 渠道配置。
func UpdateTelegramChannel(c *gin.Context) {
	saveNotificationChannel(c, false, "telegram", func(ctx context.Context, r requests.UpdateTelegramChannelRequest) (notificationconfig.Result, error) {
		edit, cfg := r.Input()
		return notificationconfig.UpdateTelegram(ctx, edit, cfg)
	})
}

// UpdateMeoWChannel 更新 MeoW 渠道配置。
func UpdateMeoWChannel(c *gin.Context) {
	saveNotificationChannel(c, false, "meow", func(ctx context.Context, r requests.UpdateMeoWChannelRequest) (notificationconfig.Result, error) {
		edit, cfg := r.Input()
		return notificationconfig.UpdateMeoW(ctx, edit, cfg)
	})
}

// UpdateBarkChannel 更新 Bark 渠道配置。
func UpdateBarkChannel(c *gin.Context) {
	saveNotificationChannel(c, false, "bark", func(ctx context.Context, r requests.UpdateBarkChannelRequest) (notificationconfig.Result, error) {
		edit, cfg := r.Input()
		return notificationconfig.UpdateBark(ctx, edit, cfg)
	})
}

// UpdateServerChanChannel 更新 Server 酱渠道配置。
func UpdateServerChanChannel(c *gin.Context) {
	saveNotificationChannel(c, false, "serverchan", func(ctx context.Context, r requests.UpdateServerChanChannelRequest) (notificationconfig.Result, error) {
		edit, cfg := r.Input()
		return notificationconfig.UpdateServerChan(ctx, edit, cfg)
	})
}

// UpdateChannelStatus 启用/禁用渠道。
func UpdateChannelStatus(c *gin.Context) {
	var req requests.UpdateNotificationChannelStatusRequest
	if !bindNotificationJSON(c, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		writeNotificationError(c, err, "更新失败")
		return
	}
	result, err := notificationconfig.SetEnabled(c.Request.Context(), req.ChannelID, req.IsEnabled)
	if err != nil {
		writeNotificationError(c, err, "更新失败")
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "更新成功", result.Warnings...)
}

// GetTelegramChannel 查询单个 Telegram 渠道配置。
func GetTelegramChannel(c *gin.Context) {
	getNotificationChannel(c, "telegram", func(cfg models.TelegramChannelConfig) any {
		// ProxyURL 由迁移从 settings.HttpProxy 复制而来，可能带凭据，与 GetNetworkSettings 用同一个脱敏函数。
		cfg.ProxyURL = validation.RedactProxyURL(cfg.ProxyURL)
		return cfg
	})
}

// GetMeoWChannel 查询单个 MeoW 渠道配置。
func GetMeoWChannel(c *gin.Context) {
	getNotificationChannel[models.MeoWChannelConfig](c, "meow", nil)
}

// GetBarkChannel 查询单个 Bark 渠道配置。
func GetBarkChannel(c *gin.Context) {
	getNotificationChannel[models.BarkChannelConfig](c, "bark", nil)
}

// GetServerChanChannel 查询单个 Server 酱渠道配置。
func GetServerChanChannel(c *gin.Context) {
	getNotificationChannel[models.ServerChanChannelConfig](c, "serverchan", nil)
}

// GetCustomWebhookChannel 查询单个 Webhook 渠道配置。
func GetCustomWebhookChannel(c *gin.Context) {
	getNotificationChannel(c, "webhook", projectWebhookChannelConfig)
}

func projectWebhookChannelConfig(cfg models.CustomWebhookChannelConfig) any {
	// 解析 headers JSON 字符串为对象。
	var headers map[string]string
	if cfg.Headers != "" {
		if err := json.Unmarshal([]byte(cfg.Headers), &headers); err != nil {
			headers = nil
		}
	}
	return gin.H{
		"id":              cfg.ID,
		"channel_id":      cfg.ChannelID,
		"endpoint":        cfg.Endpoint,
		"method":          cfg.Method,
		"template":        cfg.Template,
		"format":          cfg.Format,
		"query_param":     cfg.QueryParam,
		"auth_type":       cfg.AuthType,
		"auth_token":      cfg.AuthToken,
		"auth_user":       cfg.AuthUser,
		"auth_pass":       cfg.AuthPass,
		"auth_header_key": cfg.AuthHeaderKey,
		"auth_query_key":  cfg.AuthQueryKey,
		"headers":         headers,
		"created_at":      cfg.CreatedAt,
		"updated_at":      cfg.UpdatedAt,
	}
}

// DeleteChannel 删除渠道。
func DeleteChannel(c *gin.Context) {
	channelID, ok := parseNotificationChannelID(c)
	if !ok {
		return
	}
	result, err := notificationconfig.Delete(c.Request.Context(), channelID)
	if err != nil {
		writeNotificationError(c, err, "删除失败")
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "删除成功", result.Warnings...)
}

// GetNotificationRules 获取通知规则。
func GetNotificationRules(c *gin.Context) {
	query := db.Db.WithContext(c.Request.Context())
	if rawChannelID := strings.TrimSpace(c.Query("channel_id")); rawChannelID != "" {
		idReq, err := requests.ParsePositiveIDRequest(rawChannelID)
		if err != nil {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{
				Code:        "INVALID_REQUEST",
				Message:     "无效的渠道 ID",
				Cause:       err,
				FieldErrors: []httpapi.FieldError{{Field: "channel_id", Message: "必须是正整数"}},
			})
			return
		}
		query = query.Where("channel_id = ?", idReq.ID)
	}
	rules := make([]models.NotificationRule, 0)
	if err := query.Order("id ASC").Find(&rules).Error; err != nil {
		writeNotificationError(c, err, "获取规则失败")
		return
	}
	httpapi.Success(c, http.StatusOK, rules, "获取成功")
}

// UpdateNotificationRule 更新通知规则。
func UpdateNotificationRule(c *gin.Context) {
	var req requests.UpdateNotificationRuleRequest
	if !bindNotificationJSON(c, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		writeNotificationError(c, err, "更新规则失败")
		return
	}
	input := notification.NotificationRule{
		ChannelID: req.ChannelID,
		EventType: req.EventType,
		IsEnabled: req.IsEnabled,
	}
	result, err := notificationconfig.UpdateRule(c.Request.Context(), input)
	if err != nil {
		writeNotificationError(c, err, "更新规则失败")
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "更新成功", result.Warnings...)
}

type proxyConfigurableTestHandler interface {
	notificationmanager.ChannelHandler
	SetProxyURL(string) error
	CloseIdleConnections()
}

type notificationTestTarget struct {
	handler              notificationmanager.ChannelHandler
	secrets              []string
	closeIdleConnections func()
	initErr              error
}

func loadNotificationTestTarget[Cfg any](
	ctx context.Context,
	channelID uint,
	build func(*Cfg) notificationTestTarget,
) (notificationTestTarget, error) {
	var cfg Cfg
	if err := db.Db.WithContext(ctx).Where("channel_id = ?", channelID).First(&cfg).Error; err != nil {
		return notificationTestTarget{}, err
	}
	return build(&cfg), nil
}

func newProxiedNotificationTestTarget(handler proxyConfigurableTestHandler, secrets []string) notificationTestTarget {
	proxyURL := configsettings.GetHTTPProxy()
	if proxyURL != "" {
		secrets = append(secrets, proxyURL)
	}
	if err := handler.SetProxyURL(proxyURL); err != nil {
		handler.CloseIdleConnections()
		return notificationTestTarget{secrets: secrets, initErr: err}
	}
	return notificationTestTarget{
		handler:              handler,
		secrets:              secrets,
		closeIdleConnections: handler.CloseIdleConnections,
	}
}

var notificationTestLoaders = map[string]func(context.Context, uint) (notificationTestTarget, error){
	"telegram": func(ctx context.Context, channelID uint) (notificationTestTarget, error) {
		return loadNotificationTestTarget(ctx, channelID, func(cfg *models.TelegramChannelConfig) notificationTestTarget {
			proxyURL := configsettings.GetHTTPProxy()
			secrets := []string{cfg.BotToken}
			if proxyURL != "" {
				secrets = append(secrets, proxyURL)
			}
			return notificationTestTarget{
				handler: telegramTestSender{config: *cfg, proxy: proxyURL},
				secrets: secrets,
			}
		})
	},
	"meow": func(ctx context.Context, channelID uint) (notificationTestTarget, error) {
		return loadNotificationTestTarget(ctx, channelID, func(cfg *models.MeoWChannelConfig) notificationTestTarget {
			return newProxiedNotificationTestTarget(notificationmanager.NewMeoWChannelHandler(cfg), []string{cfg.Nickname})
		})
	},
	"bark": func(ctx context.Context, channelID uint) (notificationTestTarget, error) {
		return loadNotificationTestTarget(ctx, channelID, func(cfg *models.BarkChannelConfig) notificationTestTarget {
			return newProxiedNotificationTestTarget(notificationmanager.NewBarkChannelHandler(cfg), []string{cfg.DeviceKey})
		})
	},
	"serverchan": func(ctx context.Context, channelID uint) (notificationTestTarget, error) {
		return loadNotificationTestTarget(ctx, channelID, func(cfg *models.ServerChanChannelConfig) notificationTestTarget {
			return newProxiedNotificationTestTarget(notificationmanager.NewServerChanChannelHandler(cfg), []string{cfg.SCKEY})
		})
	},
	"webhook": func(ctx context.Context, channelID uint) (notificationTestTarget, error) {
		return loadNotificationTestTarget(ctx, channelID, func(cfg *models.CustomWebhookChannelConfig) notificationTestTarget {
			return newProxiedNotificationTestTarget(notificationmanager.NewCustomWebhookChannelHandler(cfg), []string{cfg.AuthToken, cfg.AuthPass})
		})
	},
}

// TestChannelConnection 测试渠道连接。
func TestChannelConnection(c *gin.Context) {
	var req requests.TestNotificationChannelRequest
	if !bindNotificationJSON(c, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}

	var channel models.NotificationChannel
	if err := db.Db.WithContext(c.Request.Context()).Where("id = ?", req.ChannelID).First(&channel).Error; err != nil {
		writeNotificationLookupError(c, err, false)
		return
	}

	loader, ok := notificationTestLoaders[channel.ChannelType]
	if !ok {
		writeNotificationError(c, notificationconfig.ErrChannelTypeMismatch, "未知的渠道类型")
		return
	}
	target, err := loader(c.Request.Context(), req.ChannelID)
	if err != nil {
		writeNotificationLookupError(c, err, true)
		return
	}
	if target.closeIdleConnections != nil {
		defer target.closeIdleConnections()
	}
	if target.initErr != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
			Code:    "NOTIFICATION_TEST_FAILED",
			Message: "通知渠道测试失败，请检查配置或稍后重试",
			Cause:   target.initErr,
			Secrets: target.secrets,
		})
		return
	}

	testNotif := &notification.Notification{
		Type:      notification.SystemAlert,
		Title:     "通知渠道测试",
		Content:   "这是一条测试消息",
		Timestamp: time.Now(),
		Priority:  notification.NormalPriority,
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()

	if err := target.handler.Send(ctx, testNotif); err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
			Code:    "NOTIFICATION_TEST_FAILED",
			Message: "通知渠道测试失败，请检查配置或稍后重试",
			Cause:   err,
			Secrets: target.secrets,
		})
		return
	}

	httpapi.Success(c, http.StatusOK, nil, "测试成功")
}

func bindNotificationJSON(c *gin.Context, request any) bool {
	if err := c.ShouldBindJSON(request); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return false
	}
	return true
}

func writeNotificationLookupError(c *gin.Context, err error, config bool) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if config {
			err = notificationconfig.ErrConfigNotFound
		} else {
			err = notificationconfig.ErrChannelNotFound
		}
	}
	writeNotificationError(c, err, "读取通知配置失败")
}

func writeNotificationError(c *gin.Context, err error, message string) {
	status := http.StatusInternalServerError
	failure := httpapi.Error{Code: "INTERNAL_ERROR", Message: message, Cause: err}
	if _, ok := errors.AsType[validation.Error](err); ok {
		status = http.StatusBadRequest
		failure = httpapi.InvalidRequest(err)
	} else if errors.Is(err, notificationconfig.ErrChannelNotFound) {
		status = http.StatusNotFound
		failure.Code = "NOTIFICATION_CHANNEL_NOT_FOUND"
		failure.Message = "渠道不存在"
	} else if errors.Is(err, notificationconfig.ErrConfigNotFound) {
		status = http.StatusNotFound
		failure.Code = "NOTIFICATION_CONFIG_NOT_FOUND"
		failure.Message = "配置不存在"
	} else if errors.Is(err, notificationconfig.ErrChannelTypeMismatch) {
		status = http.StatusBadRequest
		failure.Code = "NOTIFICATION_CHANNEL_TYPE_MISMATCH"
		failure.Message = "渠道类型不匹配"
	} else if errors.Is(err, gorm.ErrRecordNotFound) {
		status = http.StatusNotFound
		failure.Code = "RESOURCE_NOT_FOUND"
		failure.Message = "通知渠道或配置不存在"
	}
	httpapi.Failure(c, status, failure)
}

// 测试发送不登记授权或启动后台。
type telegramTestSender struct {
	config models.TelegramChannelConfig
	proxy  string
}

func (h telegramTestSender) Send(ctx context.Context, n *models.Notification) error {
	return telegram.TestNotification(ctx, &h.config, h.proxy, n)
}
func (telegramTestSender) GetChannelType() string { return "telegram" }
func (telegramTestSender) IsHealthy() bool        { return true }
