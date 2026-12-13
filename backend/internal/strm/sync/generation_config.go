package syncstrm

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"gorm.io/gorm"

	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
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
	configsettings.LoadSettings()
	defaults, _ := configsettings.StrmSnapshot()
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
	return service.buildGenerationSyncerForTask(context.Background(), path, account, nil, configs)
}

func (service *StrmGenerationService) buildGenerationSyncerForTask(ctx context.Context, path *models.SyncPath, account *models.Account, task *models.StrmGenerationTask, configs generationConfigs) (*SyncStrm, error) {
	if configs == nil {
		var cfg *SyncStrmConfig
		if task != nil && task.SyncPathId > 0 && task.DirectoryUploadRuleId != nil && *task.DirectoryUploadRuleId > 0 {
			rule, err := loadBoundDirectoryUploadRule(ctx, *task.DirectoryUploadRuleId)
			if err != nil {
				return nil, err
			}
			if rule != nil {
				resolved := configFromBoundDirectoryUploadRule(path, rule, loadStrmDefaultsSnapshot())
				cfg = &resolved
			}
		}
		s, err := service.buildSyncer(path, account, cfg)
		if s != nil {
			s.set115RootContext(path)
		}
		return s, err
	}
	config, ok := configs[generationConfigKey{path.SourceType, path.AccountId, path.ID}]
	if !ok {
		return nil, errors.New("同步目录或账号已变化，请重试 STRM 任务")
	}
	if task != nil && task.SyncPathId > 0 && task.DirectoryUploadRuleId != nil && *task.DirectoryUploadRuleId > 0 {
		rule, err := loadBoundDirectoryUploadRule(ctx, *task.DirectoryUploadRuleId)
		if err != nil {
			return nil, err
		}
		if rule != nil {
			config = applyDirectoryUploadRuleOverrides(config, rule)
		}
	}
	s, err := service.buildSyncer(path, account, &config)
	if s != nil {
		s.set115RootContext(path)
	}
	return s, err
}

func loadBoundDirectoryUploadRule(ctx context.Context, ruleID uint) (*models.DirectoryUploadRule, error) {
	if ruleID == 0 || db.Db == nil {
		return nil, nil
	}
	var rule models.DirectoryUploadRule
	if err := db.Db.WithContext(ctx).First(&rule, ruleID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &rule, nil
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
			MinVideoSizeBytes:   defaults.MinVideoSizeBytes,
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
	configsettings.LoadSettings()
	defaults, _ := configsettings.StrmSnapshot()
	return defaults
}

func configFromGlobalDefaults(defaults models.SettingStrm) SyncStrmConfig {
	return SyncStrmConfig{
		EnableDownloadMeta:    int64(defaults.DownloadMeta),
		MinVideoSizeBytes:     defaults.MinVideoSizeBytes,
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
		if baseURL := strings.TrimSpace(rule.StrmBaseURL); baseURL != "" {
			cfg.StrmBaseUrl = baseURL
		}
		if rule.StrmUrlPathMode > 0 {
			cfg.StrmUrlNeedPath = rule.StrmUrlPathMode
		}
		if rule.MinVideoSizeBytes != nil && *rule.MinVideoSizeBytes >= 0 {
			cfg.MinVideoSizeBytes = *rule.MinVideoSizeBytes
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
		// 非自定义模式仍允许规则级显式覆盖直连地址、路径模式、最小体积和扩展名。
		if baseURL := strings.TrimSpace(rule.StrmBaseURL); baseURL != "" {
			cfg.StrmBaseUrl = baseURL
		}
		if rule.StrmUrlPathMode > 0 {
			cfg.StrmUrlNeedPath = rule.StrmUrlPathMode
		}
		if rule.MinVideoSizeBytes != nil && *rule.MinVideoSizeBytes >= 0 {
			cfg.MinVideoSizeBytes = *rule.MinVideoSizeBytes
		}
		if exts := parseJSONStringSlice(rule.VideoExtsJSON); len(exts) > 0 {
			cfg.VideoExt = exts
		}
		if exts := parseJSONStringSlice(rule.MetaExtsJSON); len(exts) > 0 {
			cfg.MetaExt = exts
		}
	}
	if rule.SourceType == models.SourceTypeOpenList {
		if baseURL := strings.TrimSpace(rule.StrmBaseURL); baseURL != "" {
			cfg.StrmBaseUrl = baseURL
		}
	}
	return cfg
}

// configFromBoundDirectoryUploadRule 为绑定同步目录的目录监控规则解析生效的 STRM 配置。
func configFromBoundDirectoryUploadRule(path *models.SyncPath, rule *models.DirectoryUploadRule, defaults models.SettingStrm) SyncStrmConfig {
	return applyDirectoryUploadRuleOverrides(configFromSyncPathDefaults(path, defaults), rule)
}

// applyDirectoryUploadRuleOverrides 将绑定目录监控规则的显式 STRM 覆盖项叠加到同步目录生效配置上。
func applyDirectoryUploadRuleOverrides(base SyncStrmConfig, rule *models.DirectoryUploadRule) SyncStrmConfig {
	cfg := cloneGenerationConfig(base)
	if rule == nil {
		return cfg
	}
	if rule.MinVideoSizeBytes != nil && *rule.MinVideoSizeBytes >= 0 {
		cfg.MinVideoSizeBytes = *rule.MinVideoSizeBytes
	}
	if rule.CustomStrmConfig {
		if baseURL := strings.TrimSpace(rule.StrmBaseURL); baseURL != "" {
			cfg.StrmBaseUrl = baseURL
		}
		if rule.StrmUrlPathMode > 0 {
			cfg.StrmUrlNeedPath = rule.StrmUrlPathMode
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
	}
	return cfg
}
