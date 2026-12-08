package controllers

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/medialibrary/emby"
	"qmediasync/internal/models"
	synccron "qmediasync/internal/scheduler/cron"
	"qmediasync/internal/validation"
	"qmediasync/internal/web/requests"
)

type MediaLibraryConfigController struct {
	apply func(context.Context, *models.MediaServerConfig) error
}

// NewMediaLibraryConfigController 注入已提交 Emby 配置的本地应用。
func NewMediaLibraryConfigController(apply func(context.Context, *models.MediaServerConfig) error) *MediaLibraryConfigController {
	return &MediaLibraryConfigController{apply: apply}
}

func (controller *MediaLibraryConfigController) UpdateEmby(c *gin.Context) {
	controller.update(c, models.MediaServerEmby)
}

func (controller *MediaLibraryConfigController) UpdateJellyfin(c *gin.Context) {
	controller.update(c, models.MediaServerJellyfin)
}

// GetEmbyConfig 获取 Emby 配置。
func GetEmbyConfig(c *gin.Context) { getMediaLibraryConfig(c, models.MediaServerEmby) }

// GetJellyfinConfig 获取独立 Jellyfin 配置。
func GetJellyfinConfig(c *gin.Context) { getMediaLibraryConfig(c, models.MediaServerJellyfin) }

func getMediaLibraryConfig(c *gin.Context, kind models.MediaServerType) {
	c.Header("Cache-Control", "no-store, private")
	config, err := models.ReadMediaLibraryConfigSnapshot(kind)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		httpapi.Success(c, http.StatusOK, gin.H{"exists": false}, "获取媒体库配置成功")
		return
	}
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "获取媒体库配置失败", Cause: err})
		return
	}
	dto, err := mediaLibraryConfigResponse(kind, config)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "解析媒体库配置失败", Cause: err})
		return
	}
	httpapi.Success(c, http.StatusOK, gin.H{"exists": true, "config": dto}, "获取媒体库配置成功")
}

// UpdateEmbyConfig 更新 Emby 配置。
func UpdateEmbyConfig(c *gin.Context) { (&MediaLibraryConfigController{}).UpdateEmby(c) }

// UpdateJellyfinConfig 保存独立 Jellyfin 配置并报告应用结果。
func UpdateJellyfinConfig(c *gin.Context) { (&MediaLibraryConfigController{}).UpdateJellyfin(c) }

type mediaLibraryConfigCommonDTO struct {
	models.BaseModel
	Enabled                  bool                     `json:"enabled"`
	EnableMediaNotification  int                      `json:"enable_media_notification"`
	EnableDeleteNetdisk      int                      `json:"enable_delete_netdisk"`
	EnableRefreshLibrary     int                      `json:"enable_refresh_library"`
	EnableExtractMediaInfo   int                      `json:"enable_extract_media_info"`
	EnableAuth               int                      `json:"enable_auth"`
	SyncEnabled              int                      `json:"sync_enabled"`
	SyncCron                 string                   `json:"sync_cron"`
	SelectedLibraries        string                   `json:"selected_libraries"`
	SyncAllLibraries         int                      `json:"sync_all_libraries"`
	EnableDailyFirstFullSync int                      `json:"enable_daily_first_full_sync"`
	EnablePlaybackOverview   int                      `json:"enable_playback_overview"`
	EnablePlaybackProgress   int                      `json:"enable_playback_progress"`
	LastSyncTime             int64                    `json:"last_sync_time"`
	LastFullSyncAt           int64                    `json:"last_full_sync_at"`
	LastIncrementalSyncAt    int64                    `json:"last_incremental_sync_at"`
	LastSavedCursorAt        int64                    `json:"last_saved_cursor_at"`
	LastProcessedCount       int64                    `json:"last_processed_count"`
	LastSuccessSyncMode      string                   `json:"last_success_sync_mode"`
	LastError                string                   `json:"last_error"`
	IsRunning                bool                     `json:"is_running"`
	SyncMode                 string                   `json:"sync_mode"`
	StartedAt                int64                    `json:"started_at"`
	PathMappings             []models.EmbyPathMapping `json:"path_mappings"`
}

type embyConfigResponseDTO struct {
	mediaLibraryConfigCommonDTO
	EmbyURL      string                   `json:"emby_url"`
	EmbyAPIKey   string                   `json:"emby_api_key"`
	ProxyOptions models.EmbyProxyOptions  `json:"proxy_options"`
	CustomAssets []models.CustomAssetItem `json:"custom_assets"`
}

type jellyfinConfigResponseDTO struct {
	mediaLibraryConfigCommonDTO
	JellyfinURL    string `json:"jellyfin_url"`
	JellyfinAPIKey string `json:"jellyfin_api_key"`
}

func boolToIntFlag(v bool) int {
	if v {
		return 1
	}
	return 0
}

func optionalIntFlagToBoolPtr(v *int) *bool {
	if v == nil {
		return nil
	}
	b := *v == 1
	return &b
}

func mediaLibraryConfigResponse(kind models.MediaServerType, config *models.MediaServerConfig) (any, error) {
	mappings := config.PathMappings
	if mappings == nil {
		mappings = []models.EmbyPathMapping{}
	}
	common := mediaLibraryConfigCommonDTO{
		BaseModel:                config.BaseModel,
		Enabled:                  config.Enabled,
		EnableMediaNotification:  boolToIntFlag(config.MediaNotificationEnabled),
		EnableDeleteNetdisk:      boolToIntFlag(config.DeleteNetdiskEnabled),
		EnableRefreshLibrary:     boolToIntFlag(config.RefreshLibraryEnabled),
		EnableExtractMediaInfo:   boolToIntFlag(config.ExtractMediaInfoEnabled),
		EnableAuth:               boolToIntFlag(config.WebhookAuthEnabled),
		SyncEnabled:              boolToIntFlag(config.SyncEnabled),
		SyncCron:                 config.SyncCron,
		SelectedLibraries:        config.SelectedLibraries,
		SyncAllLibraries:         boolToIntFlag(config.SyncAllLibraries),
		EnableDailyFirstFullSync: boolToIntFlag(config.DailyFirstFullSyncEnabled),
		EnablePlaybackOverview:   boolToIntFlag(config.PlaybackOverviewEnabled),
		EnablePlaybackProgress:   boolToIntFlag(config.PlaybackProgressEnabled),
		LastSyncTime:             config.LastSyncedAt,
		LastFullSyncAt:           config.LastFullSyncAt,
		LastIncrementalSyncAt:    config.LastIncrementalSyncAt,
		LastSavedCursorAt:        config.LastSavedCursorAt,
		LastProcessedCount:       config.LastProcessedCount,
		LastSuccessSyncMode:      config.LastSuccessSyncMode,
		LastError:                config.LastError,
		IsRunning:                config.IsRunning,
		SyncMode:                 config.SyncMode,
		StartedAt:                config.StartedAt,
		PathMappings:             mappings,
	}
	if kind == models.MediaServerJellyfin {
		return &jellyfinConfigResponseDTO{
			mediaLibraryConfigCommonDTO: common,
			JellyfinURL:                 config.ServerURL,
			JellyfinAPIKey:              config.APIKey,
		}, nil
	}
	proxyOptions, err := config.GetProxyOptions()
	if err != nil {
		return nil, err
	}
	customAssets, err := config.GetCustomAssets()
	if err != nil {
		return nil, err
	}
	if customAssets == nil {
		customAssets = []models.CustomAssetItem{}
	}
	return &embyConfigResponseDTO{
		mediaLibraryConfigCommonDTO: common,
		EmbyURL:                     config.ServerURL,
		EmbyAPIKey:                  config.APIKey,
		ProxyOptions:                proxyOptions,
		CustomAssets:                customAssets,
	}, nil
}

func (controller *MediaLibraryConfigController) update(c *gin.Context, kind models.MediaServerType) {
	var req requests.UpdateEmbyConfigRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	if kind == models.MediaServerJellyfin {
		if err := validation.HTTPURL("jellyfin_url", req.JellyfinURL, true); err != nil {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
			return
		}
		req.EmbyURL, req.EmbyAPIKey = req.JellyfinURL, req.JellyfinAPIKey
	}
	if err := req.Validate(); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		return
	}
	var pathMappings []models.EmbyPathMapping
	if req.PathMappings != nil {
		var err error
		pathMappings, err = req.NormalizedPathMappings()
		if err != nil {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(validation.New("path_mappings", err.Error())))
			return
		}
	}

	change := configsettings.MediaLibrarySettingsChange{
		Values: models.MediaServerConfig{
			MediaServerType:         kind,
			ServerURL:               req.EmbyURL,
			APIKey:                  req.EmbyAPIKey,
			DeleteNetdiskEnabled:    req.EnableDeleteNetdisk == 1,
			RefreshLibraryEnabled:   req.EnableRefreshLibrary == 1,
			ExtractMediaInfoEnabled: req.EnableExtractMediaInfo == 1,
			WebhookAuthEnabled:      req.EnableAuth == 1,
			SyncEnabled:             req.SyncEnabled == 1,
			SyncCron:                req.SyncCron,
			SelectedLibraries:       req.SelectedLibraries,
			SyncAllLibraries:        req.SyncAllLibraries == 1,
			PlaybackOverviewEnabled: req.EnablePlaybackOverview == 1,
			PlaybackProgressEnabled: req.EnablePlaybackProgress == 1,
		},
		Enabled:                   req.Enabled,
		MediaNotificationEnabled:  optionalIntFlagToBoolPtr(req.EnableMediaNotification),
		DailyFirstFullSyncEnabled: optionalIntFlagToBoolPtr(req.EnableDailyFirstFullSync),
	}
	if kind == models.MediaServerEmby {
		if req.ProxyOptions != nil {
			change.ProxyOptionsPatch = req.ProxyOptions
		}
		if req.CustomAssets != nil {
			encoded, err := req.MarshaledCustomAssets()
			if err != nil {
				httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(validation.New("custom_assets", err.Error())))
				return
			}
			change.CustomAssetsJSON = encoded
		}
	}
	var validate func() error
	if req.PathMappings != nil {
		change.PathMappings = &pathMappings
		validate = func() error { return validateEmbyPathMappingSyncPaths(c.Request.Context(), pathMappings) }
	}
	warnings, err := configsettings.SaveMediaLibrarySettings(c.Request.Context(), kind, change, validate, controller.applyCommitted)
	if err != nil {
		if _, ok := errors.AsType[validation.Error](err); ok {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
		} else {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "保存媒体库配置失败", Cause: err, Secrets: []string{req.EmbyAPIKey}})
		}
		return
	}
	httpapi.Success(c, http.StatusOK, gin.H{"restart_required": false}, "配置已保存", warnings...)
}

func (controller *MediaLibraryConfigController) applyCommitted(ctx context.Context, config *models.MediaServerConfig) []string {
	warnings := []string{}
	if config.MediaServerType == models.MediaServerEmby && controller.apply != nil {
		if err := controller.apply(ctx, config); err != nil {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Warnf("应用 Emby 302 配置失败：%s", helpers.RedactSensitiveLog(err.Error(), config.APIKey))
			}
			warnings = append(warnings, "配置已保存，Emby 302 尚未应用，请重新保存重试")
		}
	}
	if err := synccron.UpdateMediaLibraryCron(config.MediaServerType); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("应用媒体库定时同步失败：%s", helpers.RedactSensitiveLog(err.Error(), config.APIKey))
		}
		warnings = append(warnings, "配置已保存，定时同步尚未生效，请重新保存重试")
	}
	if err := emby.WakeMediaLibraryWebhookWorker(config.MediaServerType); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("唤醒媒体库通知后台处理失败：%s", helpers.RedactSensitiveLog(err.Error(), config.APIKey))
		}
		warnings = append(warnings, "配置已保存，通知后台处理尚未唤醒，请重新保存重试")
	}
	emby.TriggerRefreshCheck()
	models.TriggerMediaLibraryDownloadCheck()
	return warnings
}

func validateEmbyPathMappingSyncPaths(ctx context.Context, mappings []models.EmbyPathMapping) error {
	ids := make([]uint, 0, len(mappings))
	for _, mapping := range mappings {
		if mapping.SyncPathID != 0 {
			ids = append(ids, mapping.SyncPathID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var syncPaths []models.SyncPath
	if err := db.Db.WithContext(ctx).Where("id IN ?", ids).Find(&syncPaths).Error; err != nil {
		return fmt.Errorf("读取路径映射的同步目录失败：%w", err)
	}
	byID := make(map[uint]models.SyncPath, len(syncPaths))
	for _, syncPath := range syncPaths {
		byID[syncPath.ID] = syncPath
	}
	accountIDs := make([]uint, 0, len(syncPaths))
	for i, mapping := range mappings {
		if mapping.SyncPathID == 0 {
			continue
		}
		syncPath, exists := byID[mapping.SyncPathID]
		if !exists {
			return validation.New("path_mappings", fmt.Sprintf("第 %d 行选择的同步目录不存在", i+1))
		}
		switch syncPath.SourceType {
		case models.SourceType115, models.SourceTypeBaiduPan, models.SourceTypeOpenList:
		default:
			return validation.New("path_mappings", fmt.Sprintf("第 %d 行同步目录的来源不支持联动删除", i+1))
		}
		accountIDs = append(accountIDs, syncPath.AccountId)
	}
	var accounts []models.Account
	if err := db.Db.WithContext(ctx).Select("id, source_type, provider_user_id, base_url, username, created_at").
		Where("id IN ?", accountIDs).Find(&accounts).Error; err != nil {
		return fmt.Errorf("读取路径映射的网盘账号失败：%w", err)
	}
	accountsByID := make(map[uint]models.Account, len(accounts))
	for _, account := range accounts {
		accountsByID[account.ID] = account
	}
	for i, mapping := range mappings {
		if mapping.SyncPathID == 0 {
			continue
		}
		syncPath := byID[mapping.SyncPathID]
		account, exists := accountsByID[syncPath.AccountId]
		if !exists {
			return validation.New("path_mappings", fmt.Sprintf("第 %d 行同步目录的网盘账号不存在", i+1))
		}
		if account.SourceType != syncPath.SourceType {
			return validation.New("path_mappings", fmt.Sprintf("第 %d 行同步目录与网盘账号的来源不一致", i+1))
		}
		if models.EmbyAccountIdentity(account) == "" {
			return validation.New("path_mappings", fmt.Sprintf("第 %d 行同步目录的网盘账号身份不完整，请先更新账号授权", i+1))
		}
	}
	return nil
}
