package emby

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
)

func authorizeMediaLibraryDownload(ctx context.Context, task *models.DbDownloadTask) (*models.MediaServerConfig, *embyclientrestgo.Client, string, error) {
	kind, err := models.MediaLibraryDownloadKind(task)
	if err != nil {
		return nil, nil, "", err
	}
	config, err := models.ReadMediaLibraryConfigTx(db.Db.WithContext(ctx), kind)
	if err != nil {
		return nil, nil, "", err
	}
	if !config.Enabled {
		return nil, nil, "", models.ErrMediaLibraryDownloadDisabled
	}
	if config.ServerURL == "" || config.APIKey == "" || task.MediaServerItemId == "" {
		return nil, nil, "", errors.New("媒体提取任务或连接不完整")
	}
	client := NewClient(config)
	if task.MediaServerID != "" {
		serverID, err := client.GetServerID(ctx)
		if err != nil {
			return nil, nil, "", err
		}
		if serverID != task.MediaServerID {
			return nil, nil, "", errors.New("媒体服务器已变更，不能执行旧提取任务")
		}
	} else if err := ValidateLegacyMediaDownload(task, config); err != nil {
		return nil, nil, "", err
	}
	users, err := client.GetUsersWithAllLibrariesAccessContext(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	for _, user := range users {
		if !user.Policy.EnableMediaPlayback {
			continue
		}
		return config, client, user.ID, nil
	}
	return nil, nil, "", errors.New("没有可访问全部媒体库且允许播放的提取用户")
}

// ValidateLegacyMediaDownload 核验旧版无 ServerID 的媒体提取任务地址与当前配置完全匹配。
func ValidateLegacyMediaDownload(task *models.DbDownloadTask, config *models.MediaServerConfig) error {
	if config.MediaServerType != models.MediaServerEmby {
		return errors.New("旧提取任务没有可证明的原服务器身份")
	}
	address, err := url.Parse(task.RemoteDownloadUrl)
	if err != nil {
		return errors.New("旧媒体提取地址无效")
	}
	base, err := url.Parse(strings.TrimRight(config.ServerURL, "/"))
	if err != nil || address.User != nil || address.Fragment != "" || address.Scheme != base.Scheme || address.Host != base.Host ||
		address.Path != base.Path+"/emby/Items/"+task.MediaServerItemId+"/PlaybackInfo" || address.Query().Get("api_key") != config.APIKey {
		return errors.New("旧提取任务无法核对原连接，不能替换地址或凭据")
	}
	return nil
}

// ExecuteMediaLibraryDownload 执行单条媒体服务器信息提取任务，仅在响应包含主要媒体流时标记完成。
func ExecuteMediaLibraryDownload(parent context.Context, task *models.DbDownloadTask) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	config, client, userID, err := authorizeMediaLibraryDownload(ctx, task)
	if errors.Is(err, models.ErrMediaLibraryDownloadDisabled) {
		task.KeepMediaLibraryDownloadPending()
		return
	}
	if err == nil {
		var item *embyclientrestgo.BaseItemDtoV2
		item, err = client.GetItemDetailByUserContext(ctx, task.MediaServerItemId, userID)
		if err == nil {
			var current struct {
				Enabled   bool   `gorm:"column:enabled"`
				ServerURL string `gorm:"column:server_url"`
				APIKey    string `gorm:"column:api_key"`
			}
			readErr := db.Db.WithContext(ctx).Model(&models.MediaServerConfig{}).
				Select("enabled, server_url, api_key").
				Where("media_server_type = ?", config.MediaServerType).
				Take(&current).Error
			if readErr != nil {
				err = readErr
			} else if !current.Enabled {
				task.KeepMediaLibraryDownloadPending()
				return
			} else if current.ServerURL != config.ServerURL || current.APIKey != config.APIKey {
				err = errors.New("媒体库连接在提取期间发生变化")
			} else {
				task.Downloading()
				err = client.CheckPlaybackInfoContext(ctx, *item, userID)
			}
		}
	}
	if err != nil {
		task.Fail(err)
		return
	}
	task.Complete()
	product := "Emby"
	if config.MediaServerType == models.MediaServerJellyfin {
		product = "Jellyfin"
	}
	helpers.AppLogger.Debugf("%s 媒体信息提取完成：%s", product, task.FileName)
}
