package syncstrm

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"qmediasync/internal/configruntime"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

type generationConfigKey struct {
	source     models.SourceType
	accountID  uint
	syncPathID uint
}

type generationConfigs map[generationConfigKey]SyncStrmConfig

// prepareGenerationConfigs 在第一项开始前准备所有目录，避免后半批读到刚修改的设置。
func prepareGenerationConfigs(ctx context.Context, tasks []*models.StrmGenerationTask) (generationConfigs, error) {
	ids := make([]uint, 0, len(tasks))
	for _, task := range tasks {
		if task.SyncPathId > 0 && task.Status != models.StrmGenerationStatusFinalizing && !slices.Contains(ids, task.SyncPathId) {
			ids = append(ids, task.SyncPathId)
		}
	}
	configs := make(generationConfigs, len(ids))
	if len(ids) == 0 {
		return configs, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	models.LoadSettings()
	defaults, _ := models.SettingsGlobal.StrmSnapshot()
	var paths []models.SyncPath
	if err := db.Db.WithContext(ctx).Where("id IN ?", ids).Find(&paths).Error; err != nil {
		return nil, err
	}
	for i := range paths {
		path := &paths[i]
		path.ParseVideoAndMetaExt()
		configs[generationConfigKey{path.SourceType, path.AccountId, path.ID}] = configFromSyncPathDefaults(path, defaults)
	}
	return configs, nil
}

func (service *StrmGenerationService) buildGenerationSyncer(path *models.SyncPath, account *models.Account, configs generationConfigs) (*SyncStrm, error) {
	if configs == nil {
		s, err := service.buildSyncer(path, account, nil)
		if s != nil {
			s.set115RootContext(path)
		}
		return s, err
	}
	config, ok := configs[generationConfigKey{path.SourceType, path.AccountId, path.ID}]
	if !ok {
		return nil, errors.New("同步目录或账号已变化，请重试 STRM 任务")
	}
	s, err := service.buildSyncer(path, account, &config)
	if s != nil {
		s.set115RootContext(path)
	}
	return s, err
}

func cloneGenerationConfig(config SyncStrmConfig) SyncStrmConfig {
	config.VideoExt = slices.Clone(config.VideoExt)
	config.MetaExt = slices.Clone(config.MetaExt)
	config.ExcludeNames = slices.Clone(config.ExcludeNames)
	config.ExcludeNameRegexes = slices.Clone(config.ExcludeNameRegexes)
	return config
}

// loadStrmDefaultsSnapshot 读取当前全局 STRM 默认设置快照。
func loadStrmDefaultsSnapshot() models.SettingStrm {
	snap := configruntime.Current()
	if snap.Generation > 0 {
		defaults := snap.StrmDefaults
		return models.SettingStrm{
			StrmBaseUrl:         defaults.StrmBaseURL,
			MinVideoSize:        defaults.MinVideoSizeMB,
			DownloadMeta:        defaults.DownloadMeta,
			UploadMeta:          defaults.UploadMeta,
			AddPath:             defaults.AddPath,
			DeleteDir:           defaults.DeleteDir,
			CheckMetaMtime:      defaults.CheckMetaMtime,
			VideoExtArr:         slices.Clone(defaults.VideoExts),
			MetaExtArr:          slices.Clone(defaults.MetaExts),
			ExcludeNameArr:      slices.Clone(defaults.ExcludeNames),
			ExcludeNameRegexArr: slices.Clone(defaults.ExcludeNameRegex),
		}
	}
	models.LoadSettings()
	defaults, _ := models.SettingsGlobal.StrmSnapshot()
	return defaults
}

func configFromGlobalDefaults(defaults models.SettingStrm) SyncStrmConfig {
	return SyncStrmConfig{
		EnableDownloadMeta:    int64(defaults.DownloadMeta),
		MinVideoSize:          defaults.MinVideoSize,
		VideoExt:              slices.Clone(defaults.VideoExtArr),
		MetaExt:               slices.Clone(defaults.MetaExtArr),
		ExcludeNames:          slices.Clone(defaults.ExcludeNameArr),
		ExcludeNameRegexes:    slices.Clone(defaults.ExcludeNameRegexArr),
		NetNotFoundFileAction: models.SyncTreeItemMetaAction(defaults.UploadMeta),
		StrmUrlNeedPath:       defaults.AddPath,
		DelEmptyLocalDir:      defaults.DeleteDir == 1,
		CheckMetaMtime:        defaults.CheckMetaMtime,
		StrmBaseUrl:           defaults.StrmBaseUrl,
	}
}

func parseJSONStringSlice(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		return nil
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil
	}
	return values
}

// configFromDirectoryUploadRule 为独立（未绑定）目录监控规则解析生效的 STRM 配置。
func configFromDirectoryUploadRule(rule *models.DirectoryUploadRule, defaults models.SettingStrm) SyncStrmConfig {
	cfg := configFromGlobalDefaults(defaults)
	if rule == nil {
		return cfg
	}
	if rule.CustomStrmConfig {
		if rule.StrmBaseURL != "" {
			cfg.StrmBaseUrl = rule.StrmBaseURL
		}
		if rule.StrmUrlPathMode > 0 {
			cfg.StrmUrlNeedPath = rule.StrmUrlPathMode
		}
		if rule.MinVideoSizeMB != nil && *rule.MinVideoSizeMB >= 0 {
			cfg.MinVideoSize = int64(*rule.MinVideoSizeMB)
		}
		if exts := parseJSONStringSlice(rule.VideoExtsJSON); len(exts) > 0 {
			cfg.VideoExt = exts
		}
		if exts := parseJSONStringSlice(rule.MetaExtsJSON); len(exts) > 0 {
			cfg.MetaExt = exts
		}
		if names := parseJSONStringSlice(rule.ExcludeNamesJSON); len(names) > 0 {
			cfg.ExcludeNames = names
		}
		if regexes := parseJSONStringSlice(rule.ExcludeNameRegexesJSON); len(regexes) > 0 {
			cfg.ExcludeNameRegexes = regexes
		}
	} else {
		// 非自定义模式仍允许规则级显式覆盖扩展名或直连地址。
		if rule.StrmBaseURL != "" {
			cfg.StrmBaseUrl = rule.StrmBaseURL
		}
		if exts := parseJSONStringSlice(rule.VideoExtsJSON); len(exts) > 0 {
			cfg.VideoExt = exts
		}
		if exts := parseJSONStringSlice(rule.MetaExtsJSON); len(exts) > 0 {
			cfg.MetaExt = exts
		}
	}
	if rule.SourceType == models.SourceTypeOpenList && rule.StrmBaseURL != "" {
		cfg.StrmBaseUrl = rule.StrmBaseURL
	}
	return cfg
}
