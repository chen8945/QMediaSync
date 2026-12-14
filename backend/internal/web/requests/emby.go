package requests

import (
	"bytes"
	"encoding/json"
	"fmt"

	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

type boolOrIntFlag int

func (f *boolOrIntFlag) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = 0
		return nil
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err == nil {
		if b {
			*f = 1
		} else {
			*f = 0
		}
		return nil
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err != nil {
		return err
	}
	*f = boolOrIntFlag(n)
	return nil
}

type boolOrIntBool bool

func (f *boolOrIntBool) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = false
		return nil
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err == nil {
		*f = boolOrIntBool(b)
		return nil
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err != nil {
		return err
	}
	switch n {
	case 0:
		*f = false
	case 1:
		*f = true
	default:
		return fmt.Errorf("enabled 必须是布尔值或 0/1")
	}
	return nil
}

// UpdateEmbyConfigRequest 更新媒体库配置请求（Phase 2 兼容 0/1 数值与 bool 开关）。
type UpdateEmbyConfigRequest struct {
	Enabled                  *bool                         `json:"enabled"`
	EnableMediaNotification  *int                          `json:"enable_media_notification"`
	EmbyURL                  string                        `json:"emby_url"`
	EmbyAPIKey               string                        `json:"emby_api_key"`
	JellyfinURL              string                        `json:"jellyfin_url"`
	JellyfinAPIKey           string                        `json:"jellyfin_api_key"`
	EnableDeleteNetdisk      int                           `json:"enable_delete_netdisk"`
	EnableRefreshLibrary     int                           `json:"enable_refresh_library"`
	EnableExtractMediaInfo   int                           `json:"enable_extract_media_info"`
	EnableAuth               int                           `json:"enable_auth"`
	SyncEnabled              int                           `json:"sync_enabled"`
	SyncCron                 string                        `json:"sync_cron"`
	SelectedLibraries        string                        `json:"selected_libraries"`
	SyncAllLibraries         int                           `json:"sync_all_libraries"`
	EnableDailyFirstFullSync *int                          `json:"enable_daily_first_full_sync"`
	EnablePlaybackOverview   int                           `json:"enable_playback_overview"`
	EnablePlaybackProgress   int                           `json:"enable_playback_progress"`
	PathMappings             *[]models.EmbyPathMapping     `json:"path_mappings"`
	ProxyOptions             *models.EmbyProxyOptionsPatch `json:"proxy_options"`
	CustomAssets             *[]models.CustomAssetItem     `json:"custom_assets"`
}

// UnmarshalJSON 兼容 0/1 整数和 bool 类型的开关字段，并保留可选聚合字段的省略语义。
func (r *UpdateEmbyConfigRequest) UnmarshalJSON(data []byte) error {
	var raw struct {
		Enabled                  *boolOrIntBool            `json:"enabled"`
		EnableMediaNotification  *boolOrIntFlag            `json:"enable_media_notification"`
		EmbyURL                  string                    `json:"emby_url"`
		EmbyAPIKey               string                    `json:"emby_api_key"`
		JellyfinURL              string                    `json:"jellyfin_url"`
		JellyfinAPIKey           string                    `json:"jellyfin_api_key"`
		EnableDeleteNetdisk      boolOrIntFlag             `json:"enable_delete_netdisk"`
		EnableRefreshLibrary     boolOrIntFlag             `json:"enable_refresh_library"`
		EnableExtractMediaInfo   boolOrIntFlag             `json:"enable_extract_media_info"`
		EnableAuth               boolOrIntFlag             `json:"enable_auth"`
		SyncEnabled              boolOrIntFlag             `json:"sync_enabled"`
		SyncCron                 string                    `json:"sync_cron"`
		SelectedLibraries        string                    `json:"selected_libraries"`
		SyncAllLibraries         boolOrIntFlag             `json:"sync_all_libraries"`
		EnableDailyFirstFullSync *boolOrIntFlag            `json:"enable_daily_first_full_sync"`
		EnablePlaybackOverview   boolOrIntFlag             `json:"enable_playback_overview"`
		EnablePlaybackProgress   boolOrIntFlag             `json:"enable_playback_progress"`
		PathMappings             *[]models.EmbyPathMapping `json:"path_mappings"`
		ProxyOptions             json.RawMessage           `json:"proxy_options"`
		CustomAssets             *[]models.CustomAssetItem `json:"custom_assets"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*r = UpdateEmbyConfigRequest{
		EmbyURL:                raw.EmbyURL,
		EmbyAPIKey:             raw.EmbyAPIKey,
		JellyfinURL:            raw.JellyfinURL,
		JellyfinAPIKey:         raw.JellyfinAPIKey,
		EnableDeleteNetdisk:    int(raw.EnableDeleteNetdisk),
		EnableRefreshLibrary:   int(raw.EnableRefreshLibrary),
		EnableExtractMediaInfo: int(raw.EnableExtractMediaInfo),
		EnableAuth:             int(raw.EnableAuth),
		SyncEnabled:            int(raw.SyncEnabled),
		SyncCron:               raw.SyncCron,
		SelectedLibraries:      raw.SelectedLibraries,
		SyncAllLibraries:       int(raw.SyncAllLibraries),
		EnablePlaybackOverview: int(raw.EnablePlaybackOverview),
		EnablePlaybackProgress: int(raw.EnablePlaybackProgress),
		PathMappings:           raw.PathMappings,
		CustomAssets:           raw.CustomAssets,
	}
	if raw.Enabled != nil {
		v := bool(*raw.Enabled)
		r.Enabled = &v
	}
	if raw.EnableMediaNotification != nil {
		v := int(*raw.EnableMediaNotification)
		r.EnableMediaNotification = &v
	}
	if raw.EnableDailyFirstFullSync != nil {
		v := int(*raw.EnableDailyFirstFullSync)
		r.EnableDailyFirstFullSync = &v
	}
	if trimmed := bytes.TrimSpace(raw.ProxyOptions); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		var patch models.EmbyProxyOptionsPatch
		if err := json.Unmarshal(trimmed, &patch); err != nil {
			return err
		}
		r.ProxyOptions = &patch
	}
	return nil
}

// Validate 校验 Emby 配置请求。
func (r UpdateEmbyConfigRequest) Validate() error {
	if r.EnableMediaNotification != nil {
		if err := validation.OneOfInt("enable_media_notification", *r.EnableMediaNotification, []int{0, 1}); err != nil {
			return err
		}
	}
	if err := validation.HTTPURL("emby_url", r.EmbyURL, true); err != nil {
		return err
	}
	if err := validation.Cron("sync_cron", r.SyncCron, true); err != nil {
		return err
	}
	for field, value := range map[string]int{
		"enable_delete_netdisk":     r.EnableDeleteNetdisk,
		"enable_refresh_library":    r.EnableRefreshLibrary,
		"enable_extract_media_info": r.EnableExtractMediaInfo,
		"enable_auth":               r.EnableAuth,
		"sync_enabled":              r.SyncEnabled,
		"sync_all_libraries":        r.SyncAllLibraries,
		"enable_playback_overview":  r.EnablePlaybackOverview,
		"enable_playback_progress":  r.EnablePlaybackProgress,
	} {
		if err := validation.OneOfInt(field, value, []int{0, 1}); err != nil {
			return err
		}
	}
	if r.EnableDailyFirstFullSync != nil {
		if err := validation.OneOfInt("enable_daily_first_full_sync", *r.EnableDailyFirstFullSync, []int{0, 1}); err != nil {
			return err
		}
	}
	if r.SelectedLibraries != "" && !json.Valid([]byte(r.SelectedLibraries)) {
		return validation.New("selected_libraries", "必须是有效的 JSON 字符串")
	}
	if r.PathMappings != nil {
		for _, mapping := range *r.PathMappings {
			if err := validation.OptionalID("path_mappings", mapping.SyncPathID); err != nil {
				return err
			}
		}
		if _, err := r.NormalizedPathMappings(); err != nil {
			return validation.New("path_mappings", err.Error())
		}
	}
	if r.ProxyOptions != nil {
		if err := r.ProxyOptions.Validate(); err != nil {
			return validation.New("proxy_options", err.Error())
		}
	}
	if r.CustomAssets != nil {
		if err := models.ValidateCustomAssets(*r.CustomAssets); err != nil {
			return validation.New("custom_assets", err.Error())
		}
	}
	return nil
}

// NormalizedPathMappings 返回用于持久化的规范路径；省略字段仍返回 nil。
func (r UpdateEmbyConfigRequest) NormalizedPathMappings() ([]models.EmbyPathMapping, error) {
	if r.PathMappings == nil {
		return nil, nil
	}
	return models.NormalizeEmbyPathMappings(*r.PathMappings)
}

// MarshaledCustomAssets 返回用于持久化的 custom_assets JSON；省略字段返回 nil，显式 [] 返回 "[]"。
func (r UpdateEmbyConfigRequest) MarshaledCustomAssets() (*string, error) {
	if r.CustomAssets == nil {
		return nil, nil
	}
	encoded, err := models.MarshalCustomAssets(*r.CustomAssets)
	if err != nil {
		return nil, err
	}
	return &encoded, nil
}
