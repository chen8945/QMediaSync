package models

import (
	"context"
	"errors"
	"strings"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
)

// ErrMediaLibraryDownloadDisabled 表示媒体信息提取开关处于关闭状态。
var ErrMediaLibraryDownloadDisabled = errors.New("媒体信息提取已关闭")

var errMediaLibraryDownloadDisabled = ErrMediaLibraryDownloadDisabled

func (task *DbDownloadTask) isMediaLibraryDownload() bool {
	return task.Source == DownloadSourceEmbyMedia || task.Source == DownloadSourceJellyfinMedia ||
		task.SourceType == SourceTypeEmbyMedia || task.SourceType == SourceTypeJellyfinMedia
}

// MediaLibraryDownloadKind 校验并解析媒体信息提取下载任务对应的媒体服务器类型。
func MediaLibraryDownloadKind(task *DbDownloadTask) (MediaServerType, error) {
	return mediaLibraryDownloadKind(task)
}

func mediaLibraryDownloadKind(task *DbDownloadTask) (MediaServerType, error) {
	switch {
	case task.Source == DownloadSourceEmbyMedia && task.SourceType == SourceTypeEmbyMedia:
		return MediaServerEmby, nil
	case task.Source == DownloadSourceJellyfinMedia && task.SourceType == SourceTypeJellyfinMedia:
		return MediaServerJellyfin, nil
	default:
		return "", errors.New("媒体提取任务来源不一致")
	}
}

// ReadMediaLibraryConfigTx 在指定数据库会话中读取媒体服务器配置。
func ReadMediaLibraryConfigTx(tx *gorm.DB, kind MediaServerType) (*MediaServerConfig, error) {
	return readMediaLibraryConfigTx(tx, kind)
}

func runnableDownloadTaskQuery(query *gorm.DB) *gorm.DB {
	var enabled []DownloadSource
	for _, kind := range []MediaServerType{MediaServerEmby, MediaServerJellyfin} {
		config, err := readMediaLibraryConfigTx(db.Db.WithContext(query.Statement.Context), kind)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			query.AddError(err)
			return query
		}
		if config.Enabled && config.ServerURL != "" && config.APIKey != "" {
			enabled = append(enabled, DownloadSource(kind+"_media"))
		}
	}
	return query.Where("COALESCE(source, '') NOT IN ? OR source IN ?", []DownloadSource{DownloadSourceEmbyMedia, DownloadSourceJellyfinMedia}, enabled)
}

// AddDownloadTaskFromMediaLibrary 保存可证明的原服务器身份，执行时再核验本端当前连接。
func AddDownloadTaskFromMediaLibrary(config *MediaServerConfig, serverID, itemID, itemName string) error {
	return AddDownloadTaskFromMediaLibraryContext(context.Background(), config, serverID, itemID, itemName)
}

// AddDownloadTaskFromMediaLibraryContext 支持取消上下文地创建媒体信息提取下载任务。
func AddDownloadTaskFromMediaLibraryContext(ctx context.Context, config *MediaServerConfig, serverID, itemID, itemName string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if config == nil {
		return errors.New("媒体库配置不存在")
	}
	if err := config.MediaServerType.Validate(); err != nil {
		return err
	}
	if !config.Enabled {
		return errMediaLibraryDownloadDisabled
	}
	if strings.TrimSpace(serverID) == "" || strings.TrimSpace(itemID) == "" {
		return errors.New("媒体提取任务缺少服务器或条目身份")
	}
	var current struct {
		Enabled   bool   `gorm:"column:enabled"`
		ServerURL string `gorm:"column:server_url"`
		APIKey    string `gorm:"column:api_key"`
	}
	if err := db.Db.WithContext(ctx).Model(&MediaServerConfig{}).
		Select("enabled, server_url, api_key").
		Where("media_server_type = ?", config.MediaServerType).
		Take(&current).Error; err != nil {
		return err
	}
	if !current.Enabled {
		return errMediaLibraryDownloadDisabled
	}
	if current.ServerURL != config.ServerURL || current.APIKey != config.APIKey {
		return errors.New("媒体库连接在提取扫描期间发生变化")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	task := &DbDownloadTask{
		Source: DownloadSource(config.MediaServerType + "_media"), SourceType: SourceType(config.MediaServerType + "_media"),
		MediaServerID: serverID, MediaServerItemId: itemID, FileName: itemName, Status: DownloadStatusPending,
	}
	if existing := findActiveDownloadTaskByDeduplicationKeys(task); existing != nil {
		return activeDownloadTaskExistsError(existing)
	}
	if err := createDownloadTaskWithDB(db.Db.WithContext(ctx), task); err != nil {
		return err
	}
	publishDownloadQueueChanged(task, "created")
	signalGlobalDownloadQueue()
	return nil
}

func validateLegacyMediaDownload(task *DbDownloadTask, config *MediaServerConfig) error {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.ValidateLegacyMediaDownload != nil {
		return hooks.ValidateLegacyMediaDownload(task, config)
	}
	return errors.New("旧提取任务没有可证明的原服务器身份")
}

// DownloadMediaLibraryInfo 只有响应包含适用的主要媒体流时才完成任务。
func (task *DbDownloadTask) DownloadMediaLibraryInfo() {
	task.downloadMediaLibraryInfo(context.Background())
}

func (task *DbDownloadTask) downloadMediaLibraryInfo(parent context.Context) {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.DownloadMediaLibraryInfo != nil {
		hooks.DownloadMediaLibraryInfo(parent, task)
		return
	}
	task.Fail(errors.New("媒体信息提取执行器尚未初始化"))
}

// KeepMediaLibraryDownloadPending 在媒体库关闭期间将任务保持待办，避免消耗重试次数。
func (task *DbDownloadTask) KeepMediaLibraryDownloadPending() {
	task.keepMediaLibraryDownloadPending()
}

func (task *DbDownloadTask) keepMediaLibraryDownloadPending() {
	// 关闭期间保留待办，重新启用后领取，不消耗失败重试。
	task.Status = DownloadStatusPending
	task.StartTime = 0
	if err := db.Db.Model(task).Updates(map[string]any{"status": DownloadStatusPending, "started_at": 0}).Error; err != nil {
		helpers.AppLogger.Errorf("保留媒体提取待办失败：%v", err)
		return
	}
	publishDownloadQueueChanged(task, "status_changed")
}
