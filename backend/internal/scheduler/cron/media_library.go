package synccron

import (
	"context"
	"errors"
	"time"

	"github.com/robfig/cron/v3"
	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/medialibrary/emby"
	"qmediasync/internal/models"
)

func selectScheduledEmbySyncMode(config *models.MediaServerConfig, now time.Time) string {
	if config == nil || !config.DailyFirstFullSyncEnabled {
		return models.EmbySyncModeIncremental
	}
	if config.LastFullSyncAt <= 0 {
		return models.EmbySyncModeFull
	}

	loc := now.Location()
	lastFullSyncAt := time.UnixMilli(config.LastFullSyncAt).In(loc)
	now = now.In(loc)
	nowYear, nowMonth, nowDay := now.Date()
	lastYear, lastMonth, lastDay := lastFullSyncAt.Date()
	if nowYear == lastYear && nowMonth == lastMonth && nowDay == lastDay {
		return models.EmbySyncModeIncremental
	}
	return models.EmbySyncModeFull
}

var performScheduledMediaLibrarySync = func(ctx context.Context, kind models.MediaServerType, mode string) (int, error) {
	if mode == models.EmbySyncModeFull {
		return emby.PerformMediaLibrarySyncContext(ctx, kind)
	}
	return emby.PerformMediaLibraryIncrementalSyncContext(ctx, kind)
}

var mediaLibraryCronEntries = make(map[models.MediaServerType]cron.EntryID)
var mediaLibraryCronExpressions = make(map[models.MediaServerType]string)

// UpdateMediaLibraryCron 只替换所属端的 Cron，重复保存也能重试应用。
func UpdateMediaLibraryCron(kind models.MediaServerType) error {
	if err := kind.Validate(); err != nil {
		return err
	}
	if db.IsMaintenance(db.Db) {
		return errors.New("数据库维护期间无法应用定时同步")
	}
	config, err := models.ReadMediaLibraryConfigSnapshot(kind)
	globalCronMu.Lock()
	defer globalCronMu.Unlock()
	if db.IsMaintenance(db.Db) {
		return errors.New("数据库维护期间无法应用定时同步")
	}
	return updateMediaLibraryCronLocked(kind, config, err)
}

func updateMediaLibraryCronLocked(kind models.MediaServerType, config *models.MediaServerConfig, readErr error) error {
	if errors.Is(readErr, gorm.ErrRecordNotFound) {
		if GlobalCron != nil {
			GlobalCron.Remove(mediaLibraryCronEntries[kind])
		}
		delete(mediaLibraryCronEntries, kind)
		delete(mediaLibraryCronExpressions, kind)
		return nil
	}
	if readErr != nil {
		return readErr
	}
	enabled := config.Enabled && config.SyncEnabled && config.ServerURL != "" && config.APIKey != ""
	if enabled {
		if _, err := cron.ParseStandard(config.SyncCron); err != nil {
			return err
		}
	}
	if GlobalCron == nil {
		return nil
	}
	if entry, ok := mediaLibraryCronEntries[kind]; ok {
		GlobalCron.Remove(entry)
		delete(mediaLibraryCronEntries, kind)
		delete(mediaLibraryCronExpressions, kind)
	}
	if !enabled {
		return nil
	}
	jobCtx := ensureGlobalCronContextLocked()
	entry, err := GlobalCron.AddFunc(config.SyncCron, func() {
		if jobCtx.Err() != nil {
			return
		}
		config, err := models.ReadMediaLibraryConfigSnapshot(kind)
		if err != nil || db.IsMaintenance(db.Db) || !config.Enabled || !config.SyncEnabled || config.ServerURL == "" || config.APIKey == "" {
			return
		}
		if jobCtx.Err() != nil {
			return
		}
		_, err = performScheduledMediaLibrarySync(jobCtx, kind, selectScheduledEmbySyncMode(config, time.Now()))
		if err != nil && helpers.AppLogger != nil {
			if jobCtx.Err() != nil || errors.Is(err, context.Canceled) {
				helpers.AppLogger.Infof("%s 定时同步已取消：%v", kind.DisplayName(), err)
			} else {
				helpers.AppLogger.Warnf("%s 定时同步失败：%v", kind.DisplayName(), err)
			}
		}
	})
	if err == nil {
		mediaLibraryCronEntries[kind] = entry
		mediaLibraryCronExpressions[kind] = config.SyncCron
	}
	return err
}
