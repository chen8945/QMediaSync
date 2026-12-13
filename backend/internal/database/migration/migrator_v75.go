package migration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	"gorm.io/gorm"

	"qmediasync/internal/helpers"
	"qmediasync/internal/logging"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
)

const v75MigrationBatchSize = 500

// v74ToV75TableRenames 列出 74 -> 75 迁移中全部 18 张 1:1 重命名表。
var v74ToV75TableRenames = [][2]string{
	{"account", "accounts"},
	{"backup_config", "backup_configs"},
	{"backup_record", "backup_records"},
	{"fnos_proxy_config", "fnos_proxy_configs"},
	{"db_download_tasks", "download_tasks"},
	{"db_upload_tasks", "upload_tasks"},
	{"emby_media_items", "media_server_items"},
	{"emby_media_sync_files", "media_server_item_sync_files"},
	{"emby_libraries", "media_server_libraries"},
	{"emby_library_sync_paths", "media_server_library_sync_paths"},
	{"emby_library_refresh_tasks", "media_server_refresh_tasks"},
	{"emby_index_states", "media_server_index_states"},
	{"emby_item_states", "media_server_item_states"},
	{"emby_item_evidences", "media_server_item_evidences"},
	{"emby_webhook_records", "media_server_webhook_records"},
	{"emby_webhook_targets", "media_server_webhook_targets"},
	{"emby_observed_evidence_indices", "media_server_observed_evidence_indices"},
	{"emby_item_memberships", "media_server_item_memberships"},
}

func legacyV74BusinessTableNames() []string {
	names := make([]string, 0, len(v74ToV75TableRenames)+2)
	for _, pair := range v74ToV75TableRenames {
		names = append(names, pair[0])
	}
	names = append(names, "emby_config", "jellyfin_config")
	return names
}

type v75PreTxInputs struct {
	legacyCfg        helpers.LegacyClassAConfig
	customAssets     []models.CustomAssetItem
	settingsDefaults v75SettingsBackfill
}

type v75SettingsBackfill struct {
	BaiduPanApiQPS     int
	GithubMirrorURL    string
	LogLevel           string
	LogMaxSizeMB       int
	LogMaxBackups      int
	LogMaxAgeDays      int
	TrustedOriginsJSON string
	TrustedProxiesJSON string
}

type v74DeprecatedSettingsRescue struct {
	NeedTelegramRescue bool
	TelegramBotToken   string
	TelegramChatID     string
	TelegramProxyURL   string

	NeedMeoWRescue bool
	MeoWName       string

	HasEmbyRescue bool
	EmbyURL       string
	EmbyAPIKey    string
	EmbyCron      string
}

type v74SyncPathInfo struct {
	ID                     uint
	SourceType             models.SourceType
	LocalPath              string
	RemotePath             string
	DirectoryUploadEnabled bool
}

type v74RuleInfo struct {
	ID             uint
	SyncPathID     *uint
	MonitorPath    string
	RemoteRootPath string
}

type mediaServerKeyRewrite struct {
	Kind               models.MediaServerType
	OldServerConfigKey string
	NewServerConfigKey string
	OldConfigKey       string
	NewConfigKey       string
}

type v75Phase1State struct {
	rescue              v74DeprecatedSettingsRescue
	syncPaths           map[uint]v74SyncPathInfo
	processedRuleByTask map[uint]uint
	rulesBySyncPath     map[uint][]v74RuleInfo
	ruleByID            map[uint]v74RuleInfo
}

func logMigrationWarn(format string, args ...any) {
	if helpers.AppLogger != nil && helpers.AppLogger.Logger != nil {
		helpers.AppLogger.Warnf(format, args...)
	}
}

func logMigrationInfo(format string, args ...any) {
	if helpers.AppLogger != nil && helpers.AppLogger.Logger != nil {
		helpers.AppLogger.Infof(format, args...)
	}
}

// migrateV74ToV75 在单个数据库事务内将 v74 库原子升级到 v75（SQLite / PostgreSQL 双引擎等价）。
func migrateV74ToV75(dbConn *gorm.DB) error {
	if dbConn == nil {
		return errors.New("数据库连接为空")
	}

	inputs := inspectLegacyDiskInputsForV75()

	err := dbConn.Transaction(func(tx *gorm.DB) error {
		switch tx.Dialector.Name() {
		case "sqlite":
			return migrateV74ToV75SQLite(tx, inputs)
		case "postgres":
			return migrateV74ToV75Postgres(tx, inputs)
		default:
			return fmt.Errorf("不支持的数据库类型：%s", tx.Dialector.Name())
		}
	})
	if err != nil {
		return fmt.Errorf("数据库 v74 -> v75 升级失败（已完整回滚）：%w", err)
	}

	// 仅在数据库事务成功提交后，将磁盘上的 config.yaml 收敛为 0600 极简引导配置；失败仅记 WARN。
	minimizeBootstrapConfigAfterV75Migration()
	runSQLiteOptimizeBestEffort(dbConn)
	return nil
}

func inspectLegacyDiskInputsForV75() v75PreTxInputs {
	legacyCfg := helpers.GetLegacyClassAConfig()
	if !legacyCfg.HasAny() && helpers.ConfigDir != "" {
		cfgPath := helpers.ExistingConfigFilePath()
		if cfgPath != "" && helpers.PathExists(cfgPath) {
			if parsed, err := helpers.ParseLegacyClassAConfigFromFile(cfgPath); err == nil {
				legacyCfg = parsed
			} else {
				logMigrationWarn("读取旧配置文件中的业务配置失败，将使用默认配置：%v", err)
			}
		}
	}

	defaults := models.DefaultV75Settings()
	backfill := v75SettingsBackfill{
		BaiduPanApiQPS:     defaults.BaiduPanApiQPS,
		GithubMirrorURL:    "",
		LogLevel:           defaults.LogLevel,
		LogMaxSizeMB:       defaults.LogMaxSizeMB,
		LogMaxBackups:      defaults.LogMaxBackups,
		LogMaxAgeDays:      defaults.LogMaxAgeDays,
		TrustedOriginsJSON: defaults.TrustedOriginsJSON,
		TrustedProxiesJSON: defaults.TrustedProxiesJSON,
	}

	if legacyCfg.HasLogLevel {
		backfill.LogLevel = helpers.NormalizeLogLevel(legacyCfg.LogLevel)
	}
	logPolicy := logging.Settings{
		MaxSizeMB:  defaults.LogMaxSizeMB,
		MaxBackups: defaults.LogMaxBackups,
		MaxAgeDays: defaults.LogMaxAgeDays,
	}
	if legacyCfg.HasMaxSizeMB {
		logPolicy.MaxSizeMB = legacyCfg.LogMaxSizeMB
	}
	if legacyCfg.HasMaxBackups {
		logPolicy.MaxBackups = legacyCfg.LogMaxBackups
	}
	if legacyCfg.HasMaxAgeDays {
		logPolicy.MaxAgeDays = legacyCfg.LogMaxAgeDays
	}
	logPolicy = logging.Normalize(logPolicy)
	backfill.LogMaxSizeMB = logPolicy.MaxSizeMB
	backfill.LogMaxBackups = logPolicy.MaxBackups
	backfill.LogMaxAgeDays = logPolicy.MaxAgeDays

	if legacyCfg.HasTrustedOrigins {
		origins := legacyCfg.TrustedOrigins
		if origins == nil {
			origins = []string{}
		}
		if encoded, err := json.Marshal(origins); err == nil {
			backfill.TrustedOriginsJSON = string(encoded)
		}
	}

	assets := scanLegacyCustomAssetsFromDisk()
	return v75PreTxInputs{
		legacyCfg:        legacyCfg,
		customAssets:     assets,
		settingsDefaults: backfill,
	}
}

func scanLegacyCustomAssetsFromDisk() []models.CustomAssetItem {
	specs := []struct {
		subdir    string
		ext       string
		assetType string
	}{
		{subdir: "custom-js", ext: ".js", assetType: models.CustomAssetTypeJS},
		{subdir: "custom-css", ext: ".css", assetType: models.CustomAssetTypeCSS},
	}

	var items []models.CustomAssetItem
	totalBytes := 0
	for _, spec := range specs {
		dir := resolveLegacyCustomAssetDir(spec.subdir, spec.ext)
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !os.IsNotExist(err) {
				logMigrationWarn("读取自定义资源目录 %s 失败：%v", dir, err)
			}
			continue
		}
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			if strings.EqualFold(filepath.Ext(entry.Name()), spec.ext) {
				names = append(names, entry.Name())
			}
		}
		slices.Sort(names)
		for _, name := range names {
			fullPath := filepath.Join(dir, name)
			rawBytes, readErr := os.ReadFile(fullPath)
			if readErr != nil {
				logMigrationWarn("读取自定义资源文件 %s 失败，已跳过：%v", fullPath, readErr)
				continue
			}
			content := string(rawBytes)
			trimmed := strings.TrimSpace(content)
			if trimmed == "" {
				continue
			}
			kind, normalizedContent := classifyLegacyCustomAsset(content)
			item := models.CustomAssetItem{
				Name:      name,
				Kind:      kind,
				Content:   normalizedContent,
				Enabled:   true,
				AssetType: spec.assetType,
			}
			if err := models.ValidateCustomAssetItem(item); err != nil {
				logMigrationWarn("自定义资源文件 %s 未通过校验，已跳过并保留原文件：%v", fullPath, err)
				continue
			}
			if len(items) >= models.MaxCustomAssetCount {
				logMigrationWarn("自定义资源数量超过上限（%d 项），已跳过文件 %s 并保留原文件", models.MaxCustomAssetCount, fullPath)
				continue
			}
			if totalBytes+len(item.Content) > models.MaxCustomAssetTotalBytes {
				logMigrationWarn("自定义资源总大小超过上限（%d MiB），已跳过文件 %s 并保留原文件", models.MaxCustomAssetTotalBytes/(1024*1024), fullPath)
				continue
			}
			totalBytes += len(item.Content)
			items = append(items, item)
		}
	}
	return items
}

func resolveLegacyCustomAssetDir(subdir, ext string) string {
	hasMatchingFiles := func(dir string) bool {
		if dir == "" {
			return false
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return false
		}
		for _, entry := range entries {
			if !entry.IsDir() && strings.EqualFold(filepath.Ext(entry.Name()), ext) {
				return true
			}
		}
		return false
	}

	if helpers.ConfigDir != "" {
		primary := filepath.Join(helpers.ConfigDir, subdir)
		if hasMatchingFiles(primary) {
			return primary
		}
	}
	if helpers.RootDir != "" {
		rootConfig := filepath.Join(helpers.RootDir, "config")
		if helpers.ConfigDir == "" || filepath.Clean(helpers.ConfigDir) != filepath.Clean(rootConfig) {
			fallback := filepath.Join(rootConfig, subdir)
			if hasMatchingFiles(fallback) {
				return fallback
			}
		}
	}
	return ""
}

func classifyLegacyCustomAsset(content string) (kind string, normalized string) {
	trimmed := strings.TrimSpace(content)
	if !strings.ContainsAny(trimmed, "\r\n") {
		if parsed, err := url.Parse(trimmed); err == nil &&
			(strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https")) &&
			parsed.Host != "" {
			return models.CustomAssetKindURL, trimmed
		}
	}
	return models.CustomAssetKindInline, content
}

func minimizeBootstrapConfigAfterV75Migration() {
	if helpers.ConfigDir == "" {
		return
	}
	configPath := helpers.ExistingConfigFilePath()
	if configPath == "" || !helpers.PathExists(configPath) {
		return
	}
	cfg := helpers.GlobalConfig
	if err := cfg.Db.Validate(); err != nil {
		data, readErr := os.ReadFile(configPath)
		if readErr != nil {
			logMigrationWarn("读取配置文件用于收敛引导配置失败：%v", readErr)
			return
		}
		var loaded helpers.Config
		if yamlErr := yaml.Unmarshal(data, &loaded); yamlErr != nil {
			logMigrationWarn("解析配置文件用于收敛引导配置失败：%v", yamlErr)
			return
		}
		cfg = loaded
	}
	if err := helpers.SaveConfig(&cfg); err != nil {
		logMigrationWarn("迁移后收敛写入引导配置文件失败（不影响数据库升级）：%v", err)
	}
}

func runSQLiteOptimizeBestEffort(conn *gorm.DB) {
	if conn == nil || conn.Dialector.Name() != "sqlite" {
		return
	}
	if err := conn.Exec("PRAGMA optimize=0x10002").Error; err != nil {
		logMigrationWarn("执行 SQLite PRAGMA optimize 失败：%v", err)
	}
}

// runV75Phase1PreClean 在表重命名/重建前完成账号重名校验、废弃设置兜底采集、通知规则去重、孤儿清理与目录监控快照采集。
func runV75Phase1PreClean(tx *gorm.DB) (v75Phase1State, error) {
	state := v75Phase1State{
		syncPaths:           make(map[uint]v74SyncPathInfo),
		processedRuleByTask: make(map[uint]uint),
		rulesBySyncPath:     make(map[uint][]v74RuleInfo),
		ruleByID:            make(map[uint]v74RuleInfo),
	}

	// 1. 提前校验旧 account 表是否存在非空重复 name / user_id，避免后段建唯一索引才报错。
	if tx.Migrator().HasTable("account") {
		for _, col := range []string{"name", "user_id"} {
			if !tx.Migrator().HasColumn("account", col) {
				continue
			}
			dups, err := findDuplicateAccountValues(tx, "account", col)
			if err != nil {
				return state, fmt.Errorf("检查旧账号表 account.%s 重复值失败：%w", col, err)
			}
			if len(dups) > 0 {
				return state, fmt.Errorf("账号表 account.%s 存在重复非空值 %q，请先合并或删除重复账号后重试升级", col, strings.Join(dups, "、"))
			}
		}
	}

	// 2. 采集 settings 表中可能尚未迁出的废弃通知/Emby 字段。
	rescue, err := inspectV74DeprecatedSettings(tx)
	if err != nil {
		return state, err
	}
	state.rescue = rescue

	// 3. 去重 notification_rules(channel_id, event_type)，按最新 updated_at（同时间保留最大 id）留一条。
	if err := deduplicateV74NotificationRules(tx); err != nil {
		return state, err
	}

	// 4. 清理历史孤儿记录。
	if err := cleanupV74Orphans(tx); err != nil {
		return state, err
	}

	// 5. 采集 sync_paths 与目录监控规则/已处理记录映射，供规则解耦与 upload_tasks.directory_upload_rule_id 回填使用。
	if err := collectV74DirectoryUploadContext(tx, &state); err != nil {
		return state, err
	}

	return state, nil
}

func inspectV74DeprecatedSettings(tx *gorm.DB) (v74DeprecatedSettingsRescue, error) {
	var rescue v74DeprecatedSettingsRescue
	if !tx.Migrator().HasTable("settings") {
		return rescue, nil
	}

	cols := []string{"id"}
	optionalCols := []string{
		"use_telegram", "telegram_bot_token", "telegram_chat_id",
		"meo_w_name", "meow_name", "http_proxy",
		"emby_url", "emby_api_key", "cron",
	}
	hasCol := make(map[string]bool, len(optionalCols))
	for _, col := range optionalCols {
		if tx.Migrator().HasColumn("settings", col) {
			hasCol[col] = true
			cols = append(cols, col)
		}
	}
	if len(cols) == 1 {
		return rescue, nil
	}

	var rows []map[string]any
	if err := tx.Raw("SELECT " + strings.Join(cols, ", ") + " FROM settings ORDER BY id ASC LIMIT 1").Scan(&rows).Error; err != nil {
		return rescue, fmt.Errorf("检查旧设置表废弃字段失败：%w", err)
	}
	if len(rows) == 0 {
		return rescue, nil
	}
	row := rows[0]

	var channelCount int64
	if tx.Migrator().HasTable("notification_channels") {
		if err := tx.Table("notification_channels").Count(&channelCount).Error; err != nil {
			return rescue, fmt.Errorf("检查通知渠道记录数失败：%w", err)
		}
	}
	if channelCount == 0 {
		useTelegram := toInt64(row["use_telegram"])
		botToken := strings.TrimSpace(toString(row["telegram_bot_token"]))
		if useTelegram == 1 && botToken != "" {
			rescue.NeedTelegramRescue = true
			rescue.TelegramBotToken = botToken
			rescue.TelegramChatID = strings.TrimSpace(toString(row["telegram_chat_id"]))
			rescue.TelegramProxyURL = strings.TrimSpace(toString(row["http_proxy"]))
		}
		meowName := strings.TrimSpace(toString(row["meo_w_name"]))
		if meowName == "" {
			meowName = strings.TrimSpace(toString(row["meow_name"]))
		}
		if meowName != "" {
			rescue.NeedMeoWRescue = true
			rescue.MeoWName = meowName
		}
	}

	var embyConfigCount int64
	if tx.Migrator().HasTable("emby_config") {
		if err := tx.Table("emby_config").Count(&embyConfigCount).Error; err != nil {
			return rescue, fmt.Errorf("检查旧 Emby 配置记录数失败：%w", err)
		}
	}
	if embyConfigCount == 0 {
		embyURL := strings.TrimSpace(toString(row["emby_url"]))
		embyAPIKey := strings.TrimSpace(toString(row["emby_api_key"]))
		if embyURL != "" || embyAPIKey != "" {
			rescue.HasEmbyRescue = true
			rescue.EmbyURL = embyURL
			rescue.EmbyAPIKey = embyAPIKey
			rescue.EmbyCron = strings.TrimSpace(toString(row["cron"]))
		}
	}

	return rescue, nil
}

func deduplicateV74NotificationRules(tx *gorm.DB) error {
	if !tx.Migrator().HasTable("notification_rules") {
		return nil
	}
	var rows []map[string]any
	if err := tx.Raw("SELECT id, channel_id, event_type, updated_at FROM notification_rules ORDER BY id ASC").Scan(&rows).Error; err != nil {
		return fmt.Errorf("读取通知规则用于去重失败：%w", err)
	}
	type ruleKey struct {
		channelID uint
		eventType string
	}
	type keptRule struct {
		id            uint
		updatedAtNano int64
	}
	kept := make(map[ruleKey]keptRule, len(rows))
	var duplicateIDs []uint
	for _, row := range rows {
		id := toUint(row["id"])
		key := ruleKey{
			channelID: toUint(row["channel_id"]),
			eventType: toString(row["event_type"]),
		}
		updatedAtNano := parseLegacyTimestampToUnixNano(row["updated_at"])
		prev, exists := kept[key]
		if !exists {
			kept[key] = keptRule{id: id, updatedAtNano: updatedAtNano}
			continue
		}
		if updatedAtNano > prev.updatedAtNano || (updatedAtNano == prev.updatedAtNano && id > prev.id) {
			duplicateIDs = append(duplicateIDs, prev.id)
			kept[key] = keptRule{id: id, updatedAtNano: updatedAtNano}
		} else {
			duplicateIDs = append(duplicateIDs, id)
		}
	}
	if len(duplicateIDs) == 0 {
		return nil
	}
	for batch := range slices.Chunk(duplicateIDs, v75MigrationBatchSize) {
		if err := tx.Exec("DELETE FROM notification_rules WHERE id IN ?", batch).Error; err != nil {
			return fmt.Errorf("清理重复通知规则失败：%w", err)
		}
	}
	logMigrationWarn("迁移通知规则时发现并清理 %d 条重复记录（按最近更新时间保留最新规则）", len(duplicateIDs))
	return nil
}

func cleanupV74Orphans(tx *gorm.DB) error {
	// 1. 孤儿 upload_sessions（无对应 db_upload_tasks.id）
	if tx.Migrator().HasTable("upload_sessions") && tx.Migrator().HasTable("db_upload_tasks") {
		if err := tx.Exec("DELETE FROM upload_sessions WHERE NOT EXISTS (SELECT 1 FROM db_upload_tasks t WHERE t.id = upload_sessions.upload_task_id)").Error; err != nil {
			return fmt.Errorf("清理孤儿上传会话失败：%w", err)
		}
	}
	// 2. 孤儿 scrape_media_files（无对应 scrape_paths.id）及无引用 media_episodes / media_seasons / media
	if tx.Migrator().HasTable("scrape_media_files") && tx.Migrator().HasTable("scrape_paths") {
		if err := tx.Exec("DELETE FROM scrape_media_files WHERE NOT EXISTS (SELECT 1 FROM scrape_paths p WHERE p.id = scrape_media_files.scrape_path_id)").Error; err != nil {
			return fmt.Errorf("清理孤儿刮削记录失败：%w", err)
		}
	}
	if tx.Migrator().HasTable("media_episodes") && tx.Migrator().HasTable("scrape_media_files") {
		if err := tx.Exec("DELETE FROM media_episodes WHERE NOT EXISTS (SELECT 1 FROM scrape_media_files f WHERE f.media_episode_id = media_episodes.id)").Error; err != nil {
			return fmt.Errorf("清理无引用剧集分集记录失败：%w", err)
		}
	}
	if tx.Migrator().HasTable("media_seasons") && tx.Migrator().HasTable("scrape_media_files") {
		query := "DELETE FROM media_seasons WHERE NOT EXISTS (SELECT 1 FROM scrape_media_files f WHERE f.media_season_id = media_seasons.id)"
		if tx.Migrator().HasTable("media_episodes") {
			query += " AND NOT EXISTS (SELECT 1 FROM media_episodes e WHERE e.media_season_id = media_seasons.id)"
		}
		if err := tx.Exec(query).Error; err != nil {
			return fmt.Errorf("清理无引用剧集季记录失败：%w", err)
		}
	}
	if tx.Migrator().HasTable("media") && tx.Migrator().HasTable("scrape_media_files") {
		query := "DELETE FROM media WHERE NOT EXISTS (SELECT 1 FROM scrape_media_files f WHERE f.media_id = media.id)"
		if tx.Migrator().HasTable("media_seasons") {
			query += " AND NOT EXISTS (SELECT 1 FROM media_seasons s WHERE s.media_id = media.id)"
		}
		if tx.Migrator().HasTable("media_episodes") {
			query += " AND NOT EXISTS (SELECT 1 FROM media_episodes e WHERE e.media_id = media.id)"
		}
		if err := tx.Exec(query).Error; err != nil {
			return fmt.Errorf("清理无引用媒体记录失败：%w", err)
		}
	}
	// 3. 孤儿 sync_root_evidences / sync_path_scrape_paths / scrape_strm_paths
	if tx.Migrator().HasTable("sync_root_evidences") && tx.Migrator().HasTable("sync_paths") {
		if err := tx.Exec("DELETE FROM sync_root_evidences WHERE NOT EXISTS (SELECT 1 FROM sync_paths p WHERE p.id = sync_root_evidences.sync_path_id)").Error; err != nil {
			return fmt.Errorf("清理孤儿同步根目录资料失败：%w", err)
		}
	}
	if tx.Migrator().HasTable("sync_path_scrape_paths") {
		if tx.Migrator().HasTable("sync_paths") {
			if err := tx.Exec("DELETE FROM sync_path_scrape_paths WHERE NOT EXISTS (SELECT 1 FROM sync_paths p WHERE p.id = sync_path_scrape_paths.sync_path_id)").Error; err != nil {
				return fmt.Errorf("清理孤儿同步目录刮削关联失败：%w", err)
			}
		}
		if tx.Migrator().HasTable("scrape_paths") {
			if err := tx.Exec("DELETE FROM sync_path_scrape_paths WHERE NOT EXISTS (SELECT 1 FROM scrape_paths s WHERE s.id = sync_path_scrape_paths.scrape_path_id)").Error; err != nil {
				return fmt.Errorf("清理孤儿刮削目录同步关联失败：%w", err)
			}
		}
	}
	if tx.Migrator().HasTable("scrape_strm_paths") {
		syncCol := "strm_path_id"
		if !tx.Migrator().HasColumn("scrape_strm_paths", syncCol) && tx.Migrator().HasColumn("scrape_strm_paths", "sync_path_id") {
			syncCol = "sync_path_id"
		}
		if tx.Migrator().HasTable("sync_paths") {
			if err := tx.Exec("DELETE FROM scrape_strm_paths WHERE NOT EXISTS (SELECT 1 FROM sync_paths p WHERE p.id = scrape_strm_paths." + syncCol + ")").Error; err != nil {
				return fmt.Errorf("清理孤儿刮削 STRM 目录关联失败：%w", err)
			}
		}
		if tx.Migrator().HasTable("scrape_paths") {
			if err := tx.Exec("DELETE FROM scrape_strm_paths WHERE NOT EXISTS (SELECT 1 FROM scrape_paths s WHERE s.id = scrape_strm_paths.scrape_path_id)").Error; err != nil {
				return fmt.Errorf("清理孤儿刮削 STRM 目录关联失败：%w", err)
			}
		}
	}
	return nil
}

func collectV74DirectoryUploadContext(tx *gorm.DB, state *v75Phase1State) error {
	if tx.Migrator().HasTable("sync_paths") {
		selectCols := "id, source_type, local_path, remote_path"
		hasDirEnabled := tx.Migrator().HasColumn("sync_paths", "directory_upload_enabled")
		if hasDirEnabled {
			selectCols += ", directory_upload_enabled"
		}
		var rows []map[string]any
		if err := tx.Raw("SELECT " + selectCols + " FROM sync_paths").Scan(&rows).Error; err != nil {
			return fmt.Errorf("读取同步目录配置用于目录监控解耦失败：%w", err)
		}
		for _, row := range rows {
			id := toUint(row["id"])
			enabled := true
			if hasDirEnabled {
				enabled = toBool(row["directory_upload_enabled"])
			}
			state.syncPaths[id] = v74SyncPathInfo{
				ID:                     id,
				SourceType:             models.SourceType(toString(row["source_type"])),
				LocalPath:              toString(row["local_path"]),
				RemotePath:             toString(row["remote_path"]),
				DirectoryUploadEnabled: enabled,
			}
		}
	}

	if tx.Migrator().HasTable("directory_upload_rules") {
		var rows []map[string]any
		if err := tx.Raw("SELECT id, sync_path_id, monitor_path, remote_root_path FROM directory_upload_rules ORDER BY id ASC").Scan(&rows).Error; err != nil {
			return fmt.Errorf("读取目录监控规则快照失败：%w", err)
		}
		for _, row := range rows {
			id := toUint(row["id"])
			var spPtr *uint
			if spID := toUint(row["sync_path_id"]); spID > 0 {
				spPtr = models.UintPtr(spID)
			}
			info := v74RuleInfo{
				ID:             id,
				SyncPathID:     spPtr,
				MonitorPath:    toString(row["monitor_path"]),
				RemoteRootPath: toString(row["remote_root_path"]),
			}
			state.ruleByID[id] = info
			if spPtr != nil {
				state.rulesBySyncPath[*spPtr] = append(state.rulesBySyncPath[*spPtr], info)
			}
		}
	}

	if tx.Migrator().HasTable("directory_upload_processed_files") {
		var rows []map[string]any
		if err := tx.Raw("SELECT rule_id, upload_task_id FROM directory_upload_processed_files WHERE upload_task_id > 0 AND rule_id > 0 ORDER BY id ASC").Scan(&rows).Error; err != nil {
			return fmt.Errorf("读取目录监控已处理记录失败：%w", err)
		}
		for _, row := range rows {
			taskID := toUint(row["upload_task_id"])
			ruleID := toUint(row["rule_id"])
			if taskID > 0 && ruleID > 0 {
				if _, ok := state.ruleByID[ruleID]; ok {
					state.processedRuleByTask[taskID] = ruleID
				}
			}
		}
	}

	return nil
}

func (s *v75Phase1State) resolveUploadTaskRuleID(taskID uint, source string, syncPathID uint, localFullPath, remoteFullPath string) *uint {
	if ruleID, ok := s.processedRuleByTask[taskID]; ok && ruleID > 0 {
		return models.UintPtr(ruleID)
	}
	if source != string(models.UploadSourceDirectoryMonitor) || syncPathID == 0 {
		return nil
	}
	candidates := s.rulesBySyncPath[syncPathID]
	if len(candidates) == 0 {
		return nil
	}
	if len(candidates) == 1 {
		return models.UintPtr(candidates[0].ID)
	}
	normLocal := models.CleanLocalPathForDirectoryUploadCompare(localFullPath)
	normRemote := models.CleanRemotePath(remoteFullPath)
	var bestID uint
	bestScore := -1
	for _, cand := range candidates {
		score := -1
		if normLocal != "" {
			candLocal := models.CleanLocalPathForDirectoryUploadCompare(cand.MonitorPath)
			if candLocal != "" && (normLocal == candLocal || models.IsLocalPathWithinDirectoryUploadMonitor(normLocal, candLocal)) {
				score = 10000 + len(candLocal)
			}
		}
		if score < 0 && normRemote != "" {
			candRemote := models.CleanRemotePath(cand.RemoteRootPath)
			if candRemote != "" && models.IsRemotePathWithin(normRemote, candRemote) {
				score = len(candRemote)
			}
		}
		if score > bestScore {
			bestScore = score
			bestID = cand.ID
		}
	}
	if bestID > 0 {
		return models.UintPtr(bestID)
	}
	return nil
}

func deriveDirectoryUploadRuleName(ruleID uint, monitorPath string, parent *v74SyncPathInfo) string {
	cleanPathBase := func(raw string) string {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return ""
		}
		normalized := strings.TrimRight(strings.ReplaceAll(trimmed, "\\", "/"), "/")
		if normalized == "" {
			return ""
		}
		base := pathpkg.Base(normalized)
		if base == "" || base == "." || base == "/" {
			return ""
		}
		return base
	}
	if base := cleanPathBase(monitorPath); base != "" {
		return base
	}
	if parent != nil {
		if base := cleanPathBase(parent.RemotePath); base != "" {
			return base
		}
		if base := cleanPathBase(parent.LocalPath); base != "" {
			return base
		}
	}
	return fmt.Sprintf("监控规则-%d", ruleID)
}

func buildMergedMediaServerConfigs(tx *gorm.DB, inputs v75PreTxInputs, rescue v74DeprecatedSettingsRescue) ([]models.MediaServerConfig, []mediaServerKeyRewrite, error) {
	proxyOptionsJSON := ""
	if inputs.legacyCfg.HasEmby302CustomValues() {
		opts := models.DefaultEmbyProxyOptions()
		opts.ImagesOriginal = inputs.legacyCfg.Emby302ImagesOriginal
		opts.InsecureSkipVerify = inputs.legacyCfg.Emby302InsecureSkipVerify
		encoded, err := models.MarshalEmbyProxyOptions(opts)
		if err != nil {
			return nil, nil, fmt.Errorf("编码旧 Emby 302 代理选项失败：%w", err)
		}
		proxyOptionsJSON = encoded
	}
	customAssetsJSON := ""
	if len(inputs.customAssets) > 0 {
		encoded, err := models.MarshalCustomAssets(inputs.customAssets)
		if err != nil {
			return nil, nil, fmt.Errorf("编码旧 Emby 302 自定义脚本与样式失败：%w", err)
		}
		customAssetsJSON = encoded
	}

	var result []models.MediaServerConfig
	var rewrites []mediaServerKeyRewrite
	usedIDs := make(map[uint]bool)
	var maxID uint

	convertRow := func(kind models.MediaServerType, row map[string]any, urlCol, keyCol string) (models.MediaServerConfig, mediaServerKeyRewrite, bool, error) {
		oldID := toUint(row["id"])
		oldURL := toString(row[urlCol])
		oldKey := toString(row[keyCol])
		oldSyncEnabledInt := int(toInt64(row["sync_enabled"]))
		oldSyncAllInt := int(toInt64(row["sync_all_libraries"]))
		oldSelectedLibs := toString(row["selected_libraries"])
		oldPathMappingsJSON := toString(row["path_mappings_json"])
		if strings.TrimSpace(oldSelectedLibs) == "" {
			oldSelectedLibs = "[]"
		}
		if strings.TrimSpace(oldPathMappingsJSON) == "" {
			oldPathMappingsJSON = "[]"
		}
		mappings, err := models.ParseEmbyPathMappingsJSON(oldPathMappingsJSON)
		if err != nil {
			logMigrationWarn("解析旧 %s 路径映射失败，保留原 JSON：%v", kind, err)
			mappings = nil
		}

		newID := oldID
		if newID == 0 || usedIDs[newID] {
			newID = maxID + 1
		}
		usedIDs[newID] = true
		if newID > maxID {
			maxID = newID
		}

		syncCron := toString(row["sync_cron"])
		if syncCron == "" {
			syncCron = "0 * * * *"
		}
		syncMode := toString(row["sync_mode"])
		if syncMode == "" {
			syncMode = models.EmbySyncModeIdle
		}

		cfg := models.MediaServerConfig{
			BaseModel: models.BaseModel{
				ID:        newID,
				CreatedAt: toInt64(row["created_at"]),
				UpdatedAt: toInt64(row["updated_at"]),
			},
			MediaServerType:           kind,
			ServerURL:                 oldURL,
			APIKey:                    oldKey,
			LastSyncedAt:              toInt64(row["last_sync_time"]),
			Enabled:                   toBool(row["enabled"]),
			SyncEnabled:               toBool(row["sync_enabled"]),
			SyncAllLibraries:          toBool(row["sync_all_libraries"]),
			DeleteNetdiskEnabled:      toBool(row["enable_delete_netdisk"]),
			RefreshLibraryEnabled:     toBool(row["enable_refresh_library"]),
			MediaNotificationEnabled:  toBool(row["enable_media_notification"]),
			ExtractMediaInfoEnabled:   toBool(row["enable_extract_media_info"]),
			WebhookAuthEnabled:        toBool(row["enable_auth"]),
			DailyFirstFullSyncEnabled: toBool(row["enable_daily_first_full_sync"]),
			PlaybackOverviewEnabled:   toBool(row["enable_playback_overview"]),
			PlaybackProgressEnabled:   toBool(row["enable_playback_progress"]),
			SyncCron:                  syncCron,
			LastFullSyncAt:            toInt64(row["last_full_sync_at"]),
			LastIncrementalSyncAt:     toInt64(row["last_incremental_sync_at"]),
			LastSavedCursorAt:         toInt64(row["last_saved_cursor_at"]),
			LastProcessedCount:        toInt64(row["last_processed_count"]),
			LastSuccessSyncMode:       toString(row["last_success_sync_mode"]),
			LastError:                 toString(row["last_error"]),
			IsRunning:                 toBool(row["is_running"]),
			SyncMode:                  syncMode,
			StartedAt:                 toInt64(row["started_at"]),
			SelectedLibraries:         oldSelectedLibs,
			PathMappings:              mappings,
			PathMappingsJSON:          oldPathMappingsJSON,
		}
		if kind == models.MediaServerEmby {
			cfg.ProxyOptionsJSON = proxyOptionsJSON
			cfg.CustomAssetsJSON = customAssetsJSON
		}

		oldServerKey := models.LegacyV74EmbyServerConfigIdentity(oldID, oldURL, oldKey)
		oldConfigKey := models.LegacyV74EmbyConfigIdentity(oldID, oldURL, oldKey, oldSyncEnabledInt, oldSyncAllInt, oldSelectedLibs, mappings)
		newServerKey := models.EmbyServerConfigIdentity(&cfg)
		newConfigKey := models.EmbyConfigIdentity(&cfg)
		rw := mediaServerKeyRewrite{
			Kind:               kind,
			OldServerConfigKey: oldServerKey,
			NewServerConfigKey: newServerKey,
			OldConfigKey:       oldConfigKey,
			NewConfigKey:       newConfigKey,
		}
		changed := oldServerKey != newServerKey || oldConfigKey != newConfigKey
		return cfg, rw, changed, nil
	}

	embyInserted := false
	if tx.Migrator().HasTable("emby_config") {
		var rows []map[string]any
		if err := tx.Raw("SELECT * FROM emby_config ORDER BY id ASC").Scan(&rows).Error; err != nil {
			return nil, nil, fmt.Errorf("读取旧 emby_config 表失败：%w", err)
		}
		if len(rows) > 1 {
			logMigrationWarn("旧 emby_config 表存在 %d 条记录，迁移将仅保留首条记录", len(rows))
		}
		if len(rows) > 0 {
			cfg, rw, changed, err := convertRow(models.MediaServerEmby, rows[0], "emby_url", "emby_api_key")
			if err != nil {
				return nil, nil, err
			}
			result = append(result, cfg)
			if changed {
				rewrites = append(rewrites, rw)
			}
			embyInserted = true
		}
	}

	if !embyInserted && (rescue.HasEmbyRescue || proxyOptionsJSON != "" || customAssetsJSON != "") {
		newID := maxID + 1
		usedIDs[newID] = true
		maxID = newID
		now := helpers.NowUnix()
		syncCron := rescue.EmbyCron
		if syncCron == "" {
			syncCron = "0 * * * *"
		}
		result = append(result, models.MediaServerConfig{
			BaseModel:                 models.BaseModel{ID: newID, CreatedAt: now, UpdatedAt: now},
			MediaServerType:           models.MediaServerEmby,
			ServerURL:                 rescue.EmbyURL,
			APIKey:                    rescue.EmbyAPIKey,
			Enabled:                   false,
			SyncEnabled:               false,
			SyncAllLibraries:          true,
			WebhookAuthEnabled:        true,
			DailyFirstFullSyncEnabled: true,
			SyncCron:                  syncCron,
			SyncMode:                  models.EmbySyncModeIdle,
			SelectedLibraries:         "[]",
			PathMappingsJSON:          "[]",
			ProxyOptionsJSON:          proxyOptionsJSON,
			CustomAssetsJSON:          customAssetsJSON,
		})
	}

	if tx.Migrator().HasTable("jellyfin_config") {
		var rows []map[string]any
		if err := tx.Raw("SELECT * FROM jellyfin_config ORDER BY id ASC").Scan(&rows).Error; err != nil {
			return nil, nil, fmt.Errorf("读取旧 jellyfin_config 表失败：%w", err)
		}
		if len(rows) > 1 {
			logMigrationWarn("旧 jellyfin_config 表存在 %d 条记录，迁移将仅保留首条记录", len(rows))
		}
		if len(rows) > 0 {
			cfg, rw, changed, err := convertRow(models.MediaServerJellyfin, rows[0], "jellyfin_url", "jellyfin_api_key")
			if err != nil {
				return nil, nil, err
			}
			result = append(result, cfg)
			if changed {
				rewrites = append(rewrites, rw)
			}
		}
	}

	return result, rewrites, nil
}

func insertMediaServerConfigRows(tx *gorm.DB, tableName string, configs []models.MediaServerConfig) error {
	if len(configs) == 0 {
		return nil
	}
	cols := []string{
		"id", "created_at", "updated_at",
		"media_server_type", "server_url", "api_key", "last_synced_at",
		"enabled", "sync_enabled", "sync_all_libraries",
		"delete_netdisk_enabled", "refresh_library_enabled", "media_notification_enabled",
		"extract_media_info_enabled", "webhook_auth_enabled", "daily_first_full_sync_enabled",
		"playback_overview_enabled", "playback_progress_enabled",
		"sync_cron", "last_full_sync_at", "last_incremental_sync_at", "last_saved_cursor_at",
		"last_processed_count", "last_success_sync_mode", "last_error",
		"is_running", "sync_mode", "started_at",
		"selected_libraries", "path_mappings_json", "proxy_options_json", "custom_assets_json",
	}
	rows := make([][]any, 0, len(configs))
	for _, cfg := range configs {
		rows = append(rows, []any{
			cfg.ID, cfg.CreatedAt, cfg.UpdatedAt,
			string(cfg.MediaServerType), cfg.ServerURL, cfg.APIKey, cfg.LastSyncedAt,
			cfg.Enabled, cfg.SyncEnabled, cfg.SyncAllLibraries,
			cfg.DeleteNetdiskEnabled, cfg.RefreshLibraryEnabled, cfg.MediaNotificationEnabled,
			cfg.ExtractMediaInfoEnabled, cfg.WebhookAuthEnabled, cfg.DailyFirstFullSyncEnabled,
			cfg.PlaybackOverviewEnabled, cfg.PlaybackProgressEnabled,
			cfg.SyncCron, cfg.LastFullSyncAt, cfg.LastIncrementalSyncAt, cfg.LastSavedCursorAt,
			cfg.LastProcessedCount, cfg.LastSuccessSyncMode, cfg.LastError,
			cfg.IsRunning, cfg.SyncMode, cfg.StartedAt,
			cfg.SelectedLibraries, cfg.PathMappingsJSON, cfg.ProxyOptionsJSON, cfg.CustomAssetsJSON,
		})
	}
	return bulkInsertRows(tx, tableName, cols, rows)
}

// applyMediaServerKeyRewrites 执行 Gate A Lock B2 要求的 6 表（含 input_json/plan_json 内嵌字段）配置身份键重写。
func applyMediaServerKeyRewrites(tx *gorm.DB, rewrites []mediaServerKeyRewrite) error {
	if len(rewrites) == 0 {
		return nil
	}
	for _, rw := range rewrites {
		// 1. media_server_index_states
		if tx.Migrator().HasTable("media_server_index_states") {
			if rw.OldServerConfigKey != rw.NewServerConfigKey {
				if err := tx.Exec(
					"UPDATE media_server_index_states SET server_config_key = ? WHERE media_server_type = ? AND server_config_key = ?",
					rw.NewServerConfigKey, rw.Kind, rw.OldServerConfigKey,
				).Error; err != nil {
					return fmt.Errorf("重写 media_server_index_states.server_config_key 失败：%w", err)
				}
			}
			if rw.OldConfigKey != rw.NewConfigKey {
				if err := tx.Exec(
					"UPDATE media_server_index_states SET config_key = ? WHERE media_server_type = ? AND config_key = ?",
					rw.NewConfigKey, rw.Kind, rw.OldConfigKey,
				).Error; err != nil {
					return fmt.Errorf("重写 media_server_index_states.config_key 失败：%w", err)
				}
			}
		}

		// 2. media_server_item_evidences
		if tx.Migrator().HasTable("media_server_item_evidences") {
			if rw.OldServerConfigKey != rw.NewServerConfigKey {
				if err := tx.Exec(
					"UPDATE media_server_item_evidences SET server_config_key = ? WHERE media_server_type = ? AND server_config_key = ?",
					rw.NewServerConfigKey, rw.Kind, rw.OldServerConfigKey,
				).Error; err != nil {
					return fmt.Errorf("重写 media_server_item_evidences.server_config_key 失败：%w", err)
				}
			}
			if rw.OldConfigKey != rw.NewConfigKey {
				if err := tx.Exec(
					"UPDATE media_server_item_evidences SET config_key = ? WHERE media_server_type = ? AND config_key = ?",
					rw.NewConfigKey, rw.Kind, rw.OldConfigKey,
				).Error; err != nil {
					return fmt.Errorf("重写 media_server_item_evidences.config_key 失败：%w", err)
				}
			}
		}

		// 3. media_server_webhook_records（列 + input_json / plan_json 内嵌字段）
		if tx.Migrator().HasTable("media_server_webhook_records") {
			if rw.OldServerConfigKey != rw.NewServerConfigKey {
				if err := tx.Exec(
					"UPDATE media_server_webhook_records SET server_config_key = ? WHERE media_server_type = ? AND server_config_key = ?",
					rw.NewServerConfigKey, rw.Kind, rw.OldServerConfigKey,
				).Error; err != nil {
					return fmt.Errorf("重写 media_server_webhook_records.server_config_key 失败：%w", err)
				}
			}
			if err := rewriteWebhookRecordJSONKeys(tx, rw); err != nil {
				return err
			}
		}

		// 4. media_server_webhook_targets（按所属 webhook_record 的 media_server_type 精确匹配，同时兼容孤立目标行）
		if tx.Migrator().HasTable("media_server_webhook_targets") && rw.OldServerConfigKey != rw.NewServerConfigKey {
			if tx.Migrator().HasTable("media_server_webhook_records") {
				if err := tx.Exec(`
					UPDATE media_server_webhook_targets
					SET server_config_key = ?
					WHERE server_config_key = ?
					  AND (
					    webhook_record_id IN (SELECT id FROM media_server_webhook_records WHERE media_server_type = ?)
					    OR NOT EXISTS (SELECT 1 FROM media_server_webhook_records r WHERE r.id = media_server_webhook_targets.webhook_record_id)
					  )`,
					rw.NewServerConfigKey, rw.OldServerConfigKey, rw.Kind,
				).Error; err != nil {
					return fmt.Errorf("重写 media_server_webhook_targets.server_config_key 失败：%w", err)
				}
			} else {
				if err := tx.Exec(
					"UPDATE media_server_webhook_targets SET server_config_key = ? WHERE server_config_key = ?",
					rw.NewServerConfigKey, rw.OldServerConfigKey,
				).Error; err != nil {
					return fmt.Errorf("重写 media_server_webhook_targets.server_config_key 失败：%w", err)
				}
			}
		}

		// 5. media_server_observed_evidence_indices
		if tx.Migrator().HasTable("media_server_observed_evidence_indices") && rw.OldServerConfigKey != rw.NewServerConfigKey {
			if err := tx.Exec(
				"UPDATE media_server_observed_evidence_indices SET server_config_key = ? WHERE media_server_type = ? AND server_config_key = ?",
				rw.NewServerConfigKey, rw.Kind, rw.OldServerConfigKey,
			).Error; err != nil {
				return fmt.Errorf("重写 media_server_observed_evidence_indices.server_config_key 失败：%w", err)
			}
		}

		// 6. media_server_item_memberships
		if tx.Migrator().HasTable("media_server_item_memberships") && rw.OldServerConfigKey != rw.NewServerConfigKey {
			if err := tx.Exec(
				"UPDATE media_server_item_memberships SET server_config_key = ? WHERE media_server_type = ? AND server_config_key = ?",
				rw.NewServerConfigKey, rw.Kind, rw.OldServerConfigKey,
			).Error; err != nil {
				return fmt.Errorf("重写 media_server_item_memberships.server_config_key 失败：%w", err)
			}
		}
	}
	return nil
}

func rewriteWebhookRecordJSONKeys(tx *gorm.DB, rw mediaServerKeyRewrite) error {
	var lastID uint
	for {
		var rows []struct {
			ID        uint   `gorm:"column:id"`
			InputJSON string `gorm:"column:input_json"`
			PlanJSON  string `gorm:"column:plan_json"`
		}
		if err := tx.Table("media_server_webhook_records").
			Select("id, input_json, plan_json").
			Where("media_server_type = ? AND id > ?", rw.Kind, lastID).
			Order("id ASC").
			Limit(v75MigrationBatchSize).
			Find(&rows).Error; err != nil {
			return fmt.Errorf("读取 media_server_webhook_records JSON 失败：%w", err)
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			lastID = row.ID
			updates := make(map[string]any)
			if row.InputJSON != "" {
				if next, changed, err := rewriteJSONConfigKeys(row.InputJSON, rw); err == nil && changed {
					updates["input_json"] = next
				}
			}
			if row.PlanJSON != "" {
				if next, changed, err := rewriteJSONConfigKeys(row.PlanJSON, rw); err == nil && changed {
					updates["plan_json"] = next
				}
			}
			if len(updates) == 0 {
				continue
			}
			if err := tx.Table("media_server_webhook_records").Where("id = ?", row.ID).Updates(updates).Error; err != nil {
				return fmt.Errorf("更新 media_server_webhook_records #%d JSON 配置键失败：%w", row.ID, err)
			}
		}
		if len(rows) < v75MigrationBatchSize {
			break
		}
	}
	return nil
}

func rewriteJSONConfigKeys(raw string, rw mediaServerKeyRewrite) (string, bool, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return raw, false, err
	}
	changed := rewriteJSONValueConfigKeys(parsed, rw)
	if !changed {
		return raw, false, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(parsed); err != nil {
		return raw, false, err
	}
	return strings.TrimSuffix(buf.String(), "\n"), true, nil
}

func rewriteJSONValueConfigKeys(v any, rw mediaServerKeyRewrite) bool {
	changed := false
	switch node := v.(type) {
	case map[string]any:
		for key, val := range node {
			if strVal, ok := val.(string); ok {
				if key == "server_config_key" && rw.OldServerConfigKey != rw.NewServerConfigKey && strVal == rw.OldServerConfigKey {
					node[key] = rw.NewServerConfigKey
					changed = true
					continue
				}
				if key == "config_key" && rw.OldConfigKey != rw.NewConfigKey && strVal == rw.OldConfigKey {
					node[key] = rw.NewConfigKey
					changed = true
					continue
				}
			}
			if rewriteJSONValueConfigKeys(val, rw) {
				changed = true
			}
		}
	case []any:
		for _, item := range node {
			if rewriteJSONValueConfigKeys(item, rw) {
				changed = true
			}
		}
	}
	return changed
}

// applyRescuedDeprecatedNotifications 在 notification_* 已完成 v75 结构迁移后，将兜底采集到的旧 Telegram/MeoW 配置写入新表。
func applyRescuedDeprecatedNotifications(tx *gorm.DB, rescue v74DeprecatedSettingsRescue) error {
	if !rescue.NeedTelegramRescue && !rescue.NeedMeoWRescue {
		return nil
	}
	var channelCount int64
	if err := tx.Model(&models.NotificationChannel{}).Count(&channelCount).Error; err != nil {
		return fmt.Errorf("检查通知渠道数量失败：%w", err)
	}
	if channelCount > 0 {
		return nil
	}
	now := helpers.NowUnix()
	createRules := func(channelID uint) error {
		rules := make([]models.NotificationRule, 0, len(notification.AllNotificationTypes))
		for _, eventType := range notification.AllNotificationTypes {
			rules = append(rules, models.NotificationRule{
				ChannelID: channelID,
				EventType: string(eventType),
				IsEnabled: true,
				CreatedAt: now,
				UpdatedAt: now,
			})
		}
		return tx.Create(&rules).Error
	}

	if rescue.NeedTelegramRescue {
		ch := models.NotificationChannel{
			ChannelType: "telegram",
			ChannelName: "Telegram Bot",
			IsEnabled:   true,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := tx.Create(&ch).Error; err != nil {
			return fmt.Errorf("迁移旧 Telegram 通知渠道失败：%w", err)
		}
		cfg := models.TelegramChannelConfig{
			ChannelID: ch.ID,
			BotToken:  rescue.TelegramBotToken,
			ChatID:    rescue.TelegramChatID,
			ProxyURL:  rescue.TelegramProxyURL,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := tx.Create(&cfg).Error; err != nil {
			return fmt.Errorf("迁移旧 Telegram 通知配置失败：%w", err)
		}
		if err := createRules(ch.ID); err != nil {
			return fmt.Errorf("迁移旧 Telegram 默认通知规则失败：%w", err)
		}
		logMigrationInfo("已从旧 settings 废弃列兜底迁出 Telegram 通知配置")
	}

	if rescue.NeedMeoWRescue {
		ch := models.NotificationChannel{
			ChannelType: "meow",
			ChannelName: "MeoW",
			IsEnabled:   true,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := tx.Create(&ch).Error; err != nil {
			return fmt.Errorf("迁移旧 MeoW 通知渠道失败：%w", err)
		}
		cfg := models.MeoWChannelConfig{
			ChannelID: ch.ID,
			Nickname:  rescue.MeoWName,
			Endpoint:  "http://api.chuckfang.com",
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := tx.Create(&cfg).Error; err != nil {
			return fmt.Errorf("迁移旧 MeoW 通知配置失败：%w", err)
		}
		if err := createRules(ch.ID); err != nil {
			return fmt.Errorf("迁移旧 MeoW 默认通知规则失败：%w", err)
		}
		logMigrationInfo("已从旧 settings 废弃列兜底迁出 MeoW 通知配置")
	}
	return nil
}

// ============================================================================
// SQLite 单事务 74 -> 75 迁移路径
// ============================================================================

func migrateV74ToV75SQLite(tx *gorm.DB, inputs v75PreTxInputs) error {
	if err := tx.Exec("PRAGMA defer_foreign_keys = ON").Error; err != nil {
		return fmt.Errorf("开启 SQLite 延迟外键校验失败：%w", err)
	}

	// 记录迁移前的 sqlite_sequence 高水位。
	oldSequences, hasSQLiteSequence, err := readSQLiteSequences(tx)
	if err != nil {
		return err
	}

	phase1, err := runV75Phase1PreClean(tx)
	if err != nil {
		return err
	}

	// 1. 特殊处理 api_keys -> users 外键依赖顺序：先缓存 api_keys 并删旧表，再重建 users，随后重建 api_keys。
	var apiKeysExisted bool
	var apiKeyOldRows []map[string]any
	if tx.Migrator().HasTable("api_keys") {
		apiKeysExisted = true
		if err := tx.Raw("SELECT * FROM api_keys ORDER BY id ASC").Scan(&apiKeyOldRows).Error; err != nil {
			return fmt.Errorf("读取旧 api_keys 表失败：%w", err)
		}
		if err := tx.Exec("DROP TABLE api_keys").Error; err != nil {
			return fmt.Errorf("删除旧 api_keys 表失败：%w", err)
		}
	}

	if err := rebuildSQLiteTable(tx, "users", "users", &models.User{}, func(old map[string]any, dst map[string]any) error {
		dst["password_hash"] = toString(old["password"])
		if _, ok := dst["singleton_key"]; !ok || dst["singleton_key"] == nil {
			dst["singleton_key"] = int64(1)
		}
		return nil
	}); err != nil {
		return err
	}

	if apiKeysExisted {
		if err := rebuildSQLiteTableFromRows(tx, "api_keys", &models.ApiKey{}, apiKeyOldRows, func(old map[string]any, dst map[string]any) error {
			dst["enabled"] = toBool(old["is_active"])
			return nil
		}); err != nil {
			return err
		}
	}

	// 2. 合并 emby_config + jellyfin_config -> media_server_configs。
	mergedMediaConfigs, keyRewrites, err := buildMergedMediaServerConfigs(tx, inputs, phase1.rescue)
	if err != nil {
		return err
	}
	if err := tx.Exec("DROP TABLE IF EXISTS media_server_configs__v75").Error; err != nil {
		return err
	}
	if err := tx.Table("media_server_configs__v75").Migrator().CreateTable(&models.MediaServerConfig{}); err != nil {
		return fmt.Errorf("创建临时表 media_server_configs__v75 失败：%w", err)
	}
	if err := dropSQLiteTableIndexes(tx, "media_server_configs__v75"); err != nil {
		return err
	}
	if err := insertMediaServerConfigRows(tx, "media_server_configs__v75", mergedMediaConfigs); err != nil {
		return fmt.Errorf("写入临时表 media_server_configs__v75 失败：%w", err)
	}
	if err := verifyTableRowCount(tx, "media_server_configs__v75", int64(len(mergedMediaConfigs))); err != nil {
		return err
	}
	if err := tx.Exec("DROP TABLE IF EXISTS emby_config").Error; err != nil {
		return err
	}
	if err := tx.Exec("DROP TABLE IF EXISTS jellyfin_config").Error; err != nil {
		return err
	}
	if err := tx.Exec("DROP TABLE IF EXISTS media_server_configs").Error; err != nil {
		return err
	}
	if err := tx.Exec("ALTER TABLE media_server_configs__v75 RENAME TO media_server_configs").Error; err != nil {
		return fmt.Errorf("重命名 media_server_configs 失败：%w", err)
	}

	// 3. 按表重建所有重命名与结构变更表。
	if err := rebuildSQLiteTable(tx, "account", "accounts", &models.Account{}, func(old map[string]any, dst map[string]any) error {
		dst["custom_app_name"] = toString(old["app_id_name"])
		dst["access_token"] = toString(old["token"])
		dst["token_expires_at"] = toInt64(old["token_expiries_time"])
		dst["provider_user_id"] = toString(old["user_id"])
		dst["token_error"] = toString(old["token_failed_reason"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "backup_config", "backup_configs", &models.BackupConfig{}, func(old map[string]any, dst map[string]any) error {
		dst["enabled"] = toInt64(old["backup_enabled"])
		dst["cron_expression"] = toString(old["backup_cron"])
		dst["retention_days"] = toInt64(old["backup_retention"])
		dst["max_count"] = toInt64(old["backup_max_count"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "backup_record", "backup_records", &models.BackupRecord{}, func(old map[string]any, dst map[string]any) error {
		dst["duration_seconds"] = toInt64(old["backup_duration"])
		dst["compressed"] = toBool(old["is_compressed"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "fnos_proxy_config", "fnos_proxy_configs", &models.FnosProxyConfig{}, func(old map[string]any, dst map[string]any) error {
		if dst["path_mappings_json"] == nil || toString(dst["path_mappings_json"]) == "" {
			dst["path_mappings_json"] = "[]"
		}
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "settings", "settings", &models.Settings{}, func(old map[string]any, dst map[string]any) error {
		dst["download_qps"] = toInt64(old["download_threads"])
		dst["v115_api_qps"] = toInt64(old["file_detail_threads"])
		dst["outbound_proxy_url"] = toString(old["http_proxy"])
		dst["local_proxy_enabled"] = toInt64(old["local_proxy"])
		dst["cron_expression"] = toString(old["cron"])
		minVideoSize := toInt64(old["min_video_size"])
		if minVideoSize == 104857600 {
			minVideoSize = 100
		}
		dst["min_video_size_mb"] = minVideoSize
		dst["video_exts_json"] = toString(old["video_ext"])
		dst["meta_exts_json"] = toString(old["meta_ext"])
		dst["exclude_names_json"] = toString(old["exclude_name"])
		excludeRegex := toString(old["exclude_name_regex"])
		if excludeRegex == "" {
			excludeRegex = "[]"
		}
		dst["exclude_name_regexes_json"] = excludeRegex
		dst["missing_meta_upload_mode"] = toInt64(old["upload_meta"])
		dst["download_meta_enabled"] = toInt64(old["download_meta"])
		dst["prune_empty_dirs_enabled"] = toInt64(old["delete_dir"])
		dst["strm_url_path_mode"] = toInt64(old["add_path"])

		b := inputs.settingsDefaults
		dst["baidupan_api_qps"] = b.BaiduPanApiQPS
		dst["github_mirror_url"] = b.GithubMirrorURL
		dst["log_level"] = b.LogLevel
		dst["log_max_size_mb"] = b.LogMaxSizeMB
		dst["log_max_backups"] = b.LogMaxBackups
		dst["log_max_age_days"] = b.LogMaxAgeDays
		dst["trusted_origins_json"] = b.TrustedOriginsJSON
		dst["trusted_proxies_json"] = b.TrustedProxiesJSON
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "syncs", "syncs", &models.Sync{}, func(old map[string]any, dst map[string]any) error {
		dst["total_files"] = toInt64(old["total"])
		dst["finished_at"] = toInt64(old["finish_at"])
		dst["new_strm_count"] = toInt64(old["new_strm"])
		dst["new_meta_count"] = toInt64(old["new_meta"])
		dst["new_upload_count"] = toInt64(old["new_upload"])
		dst["remote_scan_started_at"] = toInt64(old["net_file_start_at"])
		dst["remote_scan_finished_at"] = toInt64(old["net_file_finish_at"])
		dst["local_diff_started_at"] = toInt64(old["local_file_start_at"])
		dst["local_diff_finished_at"] = toInt64(old["local_file_finish_at"])
		dst["remote_root_id"] = toString(old["base_cid"])
		dst["failure_reason"] = toString(old["fail_reason"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "sync_paths", "sync_paths", &models.SyncPath{}, func(old map[string]any, dst map[string]any) error {
		dst["remote_root_id"] = toString(old["base_cid"])
		dst["root_paths_json"] = toString(old["root_paths_str"])
		dst["cron_enabled"] = toBool(old["enable_cron"])
		dst["local_proxy_mode"] = toInt64(old["local_proxy"])
		dst["cron_expression"] = toString(old["cron"])
		dst["min_video_size_mb"] = toInt64(old["min_video_size"])
		dst["video_exts_json"] = toString(old["video_ext"])
		dst["meta_exts_json"] = toString(old["meta_ext"])
		dst["exclude_names_json"] = toString(old["exclude_name"])
		excludeRegex := toString(old["exclude_name_regex"])
		if excludeRegex == "" {
			excludeRegex = "[]"
		}
		dst["exclude_name_regexes_json"] = excludeRegex
		dst["missing_meta_upload_mode"] = toInt64(old["upload_meta"])
		dst["download_meta_mode"] = toInt64(old["download_meta"])
		dst["prune_empty_dirs_mode"] = toInt64(old["delete_dir"])
		dst["strm_url_path_mode"] = toInt64(old["add_path"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "sync_files", "sync_files", &models.SyncFile{}, func(old map[string]any, dst map[string]any) error {
		sourceType := models.SourceType(toString(old["source_type"]))
		fileID := toString(old["file_id"])
		oldPickCode := toString(old["pick_code"])
		oldSHA1 := toString(old["sha1"])
		oldOpenlistObjID := toString(old["openlist_object_id"])
		oldOpenlistSHA1 := toString(old["openlist_sha1"])
		oldOpenlistMD5 := toString(old["openlist_md5"])

		dst["modified_at"] = toInt64(old["m_time"])
		dst["remote_dir_path"] = toString(old["path"])
		switch sourceType {
		case models.SourceType115:
			dst["remote_object_id"] = fileID
			dst["v115_pick_code"] = oldPickCode
			dst["content_sha1"] = oldSHA1
			dst["content_md5"] = ""
		case models.SourceTypeBaiduPan:
			dst["remote_object_id"] = oldPickCode
			dst["v115_pick_code"] = ""
			dst["content_sha1"] = ""
			dst["content_md5"] = oldSHA1
		case models.SourceTypeOpenList:
			dst["remote_object_id"] = oldOpenlistObjID
			dst["v115_pick_code"] = ""
			dst["content_sha1"] = oldOpenlistSHA1
			dst["content_md5"] = oldOpenlistMD5
		default:
			dst["remote_object_id"] = ""
			dst["v115_pick_code"] = ""
			dst["content_sha1"] = ""
			dst["content_md5"] = ""
		}
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "directory_upload_rules", "directory_upload_rules", &models.DirectoryUploadRule{}, func(old map[string]any, dst map[string]any) error {
		ruleID := toUint(old["id"])
		spID := toUint(old["sync_path_id"])
		enabled := toBool(old["enabled"])
		var parent *v74SyncPathInfo
		sourceType := models.SourceType115
		if spID == 0 {
			dst["sync_path_id"] = nil
		} else {
			dst["sync_path_id"] = spID
			if info, ok := phase1.syncPaths[spID]; ok {
				parent = &info
				if !info.DirectoryUploadEnabled {
					enabled = false
				}
				if info.SourceType != "" {
					sourceType = info.SourceType
				}
			}
		}
		dst["enabled"] = enabled
		dst["name"] = deriveDirectoryUploadRuleName(ruleID, toString(old["monitor_path"]), parent)
		dst["source_type"] = string(sourceType)
		dst["ignore_patterns_json"] = toString(old["ignore_patterns_str"])
		dst["strm_enabled"] = true
		dst["local_strm_path"] = ""
		dst["custom_strm_config"] = false
		dst["strm_base_url"] = ""
		dst["strm_url_path_mode"] = int(-1)
		dst["video_exts_json"] = ""
		dst["meta_exts_json"] = ""
		dst["exclude_names_json"] = ""
		dst["exclude_name_regexes_json"] = "[]"
		dst["min_video_size_mb"] = nil
		dst["refresh_media_servers"] = true
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "scrape_settings", "scrape_settings", &models.ScrapeSettings{}, func(old map[string]any, dst map[string]any) error {
		aiMode := toString(old["enable_ai"])
		if aiMode == "" {
			aiMode = string(models.AiActionAssist)
		}
		dst["ai_mode"] = aiMode
		dst["ai_timeout_seconds"] = toInt64(old["ai_timeout"])
		dst["ai_protocol"] = "openai_chat"
		dst["ai_enable_proxy"] = false
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "scrape_paths", "scrape_paths", &models.ScrapePath{}, func(old map[string]any, dst map[string]any) error {
		dst["delete_keywords_json"] = toString(old["deleted_keyword"])
		dst["video_exts_json"] = toString(old["video_ext"])
		dst["min_video_size_mb"] = toInt64(old["min_video_file_size"])
		dst["category_enabled"] = toBool(old["enable_category"])
		dst["ai_mode"] = toString(old["enable_ai"])
		dst["fanart_tv_enabled"] = toBool(old["enable_fanart_tv"])
		dst["cron_enabled"] = resolveLegacyScrapePathCronEnabled(old)
		dst["last_cron_run_at"] = parseLegacyTimestampToUnix(old["last_cron_run"])
		dst["next_cron_run_at"] = parseLegacyTimestampToUnix(old["next_cron_run"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "movie_categories", "movie_categories", &models.MovieCategory{}, func(old map[string]any, dst map[string]any) error {
		dst["genre_ids_json"] = toString(old["genre_ids"])
		dst["languages_json"] = toString(old["language"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "tv_show_categories", "tv_show_categories", &models.TvShowCategory{}, func(old map[string]any, dst map[string]any) error {
		dst["genre_ids_json"] = toString(old["genre_ids"])
		dst["countries_json"] = toString(old["countries"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "scrape_path_categories", "scrape_path_categories", &models.ScrapePathCategory{}, func(old map[string]any, dst map[string]any) error {
		dst["dest_dir_id"] = toString(old["file_id"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "scrape_media_files", "scrape_media_files", &models.ScrapeMediaFile{}, func(old map[string]any, dst map[string]any) error {
		dst["subtitle_files_json"] = toString(old["subtitle_file_json"])
		dst["category_enabled"] = toBool(old["enable_category"])
		dst["video_file_name"] = toString(old["video_filename"])
		dst["failure_reason"] = toString(old["failed_reason"])
		dst["scanned_at"] = toInt64(old["scan_time"])
		dst["scraped_at"] = toInt64(old["scrape_time"])
		dst["renamed_at"] = toInt64(old["rename_time"])
		dst["re_scraped_at"] = toInt64(old["re_scrape_time"])
		dst["re_scrape_needed"] = toBool(old["is_re_scrape"])
		dst["tv_renamed"] = toBool(old["tv_is_rename"])
		dst["season_renamed"] = toBool(old["season_is_rename"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "media", "media", &models.Media{}, func(old map[string]any, dst map[string]any) error {
		dst["origin_countries_json"] = toString(old["original_country_json"])
		dst["catalog_code"] = toString(old["num"])
		dst["video_openlist_sign"] = toString(old["video_open_list_sign"])
		dst["subtitle_files_json"] = toString(old["subtitle_file_json"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "media_episodes", "media_episodes", &models.MediaEpisode{}, func(old map[string]any, dst map[string]any) error {
		dst["video_openlist_sign"] = toString(old["video_open_list_sign"])
		dst["subtitle_files_json"] = toString(old["subtitle_file_json"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "scrape_strm_paths", "scrape_strm_paths", &models.ScrapeStrmPath{}, func(old map[string]any, dst map[string]any) error {
		dst["sync_path_id"] = toUint(old["strm_path_id"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "request_stats", "request_stats", &models.RequestStat{}, func(old map[string]any, dst map[string]any) error {
		dst["requested_at"] = toInt64(old["request_time"])
		dst["duration_ms"] = toInt64(old["duration"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "emby_media_items", "media_server_items", &models.EmbyMediaItem{}, func(old map[string]any, dst map[string]any) error {
		if dst["media_server_type"] == nil || toString(dst["media_server_type"]) == "" {
			dst["media_server_type"] = string(models.MediaServerEmby)
		}
		dst["item_created_at"] = toInt64(old["date_created_time"])
		dst["item_modified_at"] = toInt64(old["date_modified_time"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "emby_media_sync_files", "media_server_item_sync_files", &models.EmbyMediaSyncFile{}, func(old map[string]any, dst map[string]any) error {
		if dst["media_server_type"] == nil || toString(dst["media_server_type"]) == "" {
			dst["media_server_type"] = string(models.MediaServerEmby)
		}
		dst["item_id"] = toString(old["emby_item_id"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "emby_libraries", "media_server_libraries", &models.EmbyLibrary{}, func(old map[string]any, dst map[string]any) error {
		if dst["media_server_type"] == nil || toString(dst["media_server_type"]) == "" {
			dst["media_server_type"] = string(models.MediaServerEmby)
		}
		dst["locations_json"] = "[]"
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "emby_library_sync_paths", "media_server_library_sync_paths", &models.EmbyLibrarySyncPath{}, func(old map[string]any, dst map[string]any) error {
		if dst["media_server_type"] == nil || toString(dst["media_server_type"]) == "" {
			dst["media_server_type"] = string(models.MediaServerEmby)
		}
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "emby_library_refresh_tasks", "media_server_refresh_tasks", &models.EmbyLibraryRefreshTask{}, func(old map[string]any, dst map[string]any) error {
		if dst["media_server_type"] == nil || toString(dst["media_server_type"]) == "" {
			dst["media_server_type"] = string(models.MediaServerEmby)
		}
		if dst["server_id"] == nil {
			dst["server_id"] = ""
		}
		dst["target_name"] = toString(old["library_name"])
		syncPathIDs := toString(old["sync_path_ids_str"])
		if syncPathIDs == "" {
			syncPathIDs = "[]"
		}
		dst["sync_path_ids_json"] = syncPathIDs
		itemIDs := toString(old["item_ids_str"])
		if itemIDs == "" {
			itemIDs = "[]"
		}
		dst["item_ids_json"] = itemIDs
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "emby_index_states", "media_server_index_states", &models.EmbyIndexState{}, func(old map[string]any, dst map[string]any) error {
		if dst["media_server_type"] == nil || toString(dst["media_server_type"]) == "" {
			dst["media_server_type"] = string(models.MediaServerEmby)
		}
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "emby_item_states", "media_server_item_states", &models.EmbyItemState{}, func(old map[string]any, dst map[string]any) error {
		if dst["media_server_type"] == nil || toString(dst["media_server_type"]) == "" {
			dst["media_server_type"] = string(models.MediaServerEmby)
		}
		dst["evidence_id"] = toUint(old["snapshot_id"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "emby_item_evidences", "media_server_item_evidences", &models.EmbyItemEvidence{}, func(old map[string]any, dst map[string]any) error {
		if dst["media_server_type"] == nil || toString(dst["media_server_type"]) == "" {
			dst["media_server_type"] = string(models.MediaServerEmby)
		}
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "emby_webhook_records", "media_server_webhook_records", &models.EmbyWebhookRecord{}, func(old map[string]any, dst map[string]any) error {
		if dst["media_server_type"] == nil || toString(dst["media_server_type"]) == "" {
			dst["media_server_type"] = string(models.MediaServerEmby)
		}
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "emby_webhook_targets", "media_server_webhook_targets", &models.EmbyWebhookTarget{}, func(old map[string]any, dst map[string]any) error {
		dst["webhook_record_id"] = toUint(old["record_id"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "emby_observed_evidence_indices", "media_server_observed_evidence_indices", &models.EmbyObservedEvidenceIndex{}, func(old map[string]any, dst map[string]any) error {
		if dst["media_server_type"] == nil || toString(dst["media_server_type"]) == "" {
			dst["media_server_type"] = string(models.MediaServerEmby)
		}
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "emby_item_memberships", "media_server_item_memberships", &models.EmbyItemMembership{}, func(old map[string]any, dst map[string]any) error {
		if dst["media_server_type"] == nil || toString(dst["media_server_type"]) == "" {
			dst["media_server_type"] = string(models.MediaServerEmby)
		}
		dst["evidence_id"] = toUint(old["snapshot_id"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "db_download_tasks", "download_tasks", &models.DbDownloadTask{}, func(old map[string]any, dst map[string]any) error {
		dst["media_server_item_id"] = toString(old["emby_item_id"])
		dst["file_size"] = toInt64(old["size"])
		dst["started_at"] = toInt64(old["start_time"])
		dst["ended_at"] = toInt64(old["end_time"])
		dst["error_message"] = toString(old["error"])
		dst["last_retried_at"] = toInt64(old["last_retry_time"])
		return nil
	}); err != nil {
		return err
	}

	uploadTaskRuleByID := make(map[uint]uint)
	if err := rebuildSQLiteTable(tx, "db_upload_tasks", "upload_tasks", &models.DbUploadTask{}, func(old map[string]any, dst map[string]any) error {
		taskID := toUint(old["id"])
		ruleIDPtr := phase1.resolveUploadTaskRuleID(
			taskID,
			toString(old["source"]),
			toUint(old["sync_path_id"]),
			toString(old["local_full_path"]),
			toString(old["remote_full_path"]),
		)
		if ruleIDPtr != nil {
			dst["directory_upload_rule_id"] = *ruleIDPtr
			uploadTaskRuleByID[taskID] = *ruleIDPtr
		} else {
			dst["directory_upload_rule_id"] = nil
		}
		dst["remote_parent_id"] = toString(old["remote_path_id"])
		dst["error_message"] = toString(old["error"])
		dst["started_at"] = toInt64(old["start_time"])
		dst["ended_at"] = toInt64(old["end_time"])
		dst["last_retried_at"] = toInt64(old["last_retry_time"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "strm_generation_tasks", "strm_generation_tasks", &models.StrmGenerationTask{}, func(old map[string]any, dst map[string]any) error {
		dst["local_target_dir"] = ""
		dst["refresh_media_servers"] = toBool(old["refresh_emby"])
		dst["remote_paths_json"] = toString(old["remote_paths_str"])
		refreshTargets := toString(old["refresh_targets_str"])
		if refreshTargets == "" {
			refreshTargets = "[]"
		}
		dst["refresh_targets_json"] = refreshTargets
		dst["last_retried_at"] = toInt64(old["last_retry_time"])
		dst["request_id"] = ""
		uploadTaskID := toUint(old["upload_task_id"])
		if ruleID, ok := uploadTaskRuleByID[uploadTaskID]; ok && ruleID > 0 {
			dst["directory_upload_rule_id"] = ruleID
		} else {
			dst["directory_upload_rule_id"] = nil
		}
		return nil
	}); err != nil {
		return err
	}

	// 4. 全部 7 张 notification_* 表（时间戳转 int64 Unix 秒，server_chan sckey -> sc_key）。
	notificationModels := []any{
		&models.NotificationChannel{},
		&models.TelegramChannelConfig{},
		&models.MeoWChannelConfig{},
		&models.BarkChannelConfig{},
		&models.ServerChanChannelConfig{},
		&models.CustomWebhookChannelConfig{},
		&models.NotificationRule{},
	}
	for _, model := range notificationModels {
		tableName, err := modelTableName(tx, model)
		if err != nil {
			return err
		}
		isServerChan := tableName == "server_chan_channel_configs"
		if err := rebuildSQLiteTable(tx, tableName, tableName, model, func(old map[string]any, dst map[string]any) error {
			dst["created_at"] = parseLegacyTimestampToUnix(old["created_at"])
			dst["updated_at"] = parseLegacyTimestampToUnix(old["updated_at"])
			if isServerChan {
				if val, exists := old["sckey"]; exists {
					dst["sc_key"] = toString(val)
				} else if val, exists := old["sc_key"]; exists {
					dst["sc_key"] = toString(val)
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}

	// 5. 执行 Gate A Lock B2 6 表配置键重写（含 webhook_records.input_json / plan_json）。
	if err := applyMediaServerKeyRewrites(tx, keyRewrites); err != nil {
		return err
	}

	// 6. 写入从 settings 废弃列兜底迁出的通知配置。
	if err := applyRescuedDeprecatedNotifications(tx, phase1.rescue); err != nil {
		return err
	}

	// 7. 重建 migrator 表并将 schema_version 推进至 75。
	now := helpers.NowUnix()
	if err := rebuildSQLiteTable(tx, "migrator", "migrator", &models.Migrator{}, func(old map[string]any, dst map[string]any) error {
		dst["schema_version"] = models.MaxVersionCode
		dst["updated_at"] = now
		return nil
	}); err != nil {
		return err
	}

	// 8. 补齐全部 53 张表定义与全部 v75 索引（含派生索引与 2 列 idx_sync_files_directory_name）。
	if err := tx.AutoMigrate(models.AllTables...); err != nil {
		return fmt.Errorf("补齐 v75 表结构与索引失败：%w", err)
	}
	if err := ensureV75RuntimeIndexes(tx); err != nil {
		return err
	}

	// 9. 刷新 sqlite_sequence 并校验外键完整性。
	if hasSQLiteSequence {
		if err := syncSQLiteSequencesAfterV75(tx, oldSequences); err != nil {
			return err
		}
	}
	var fkViolations []struct {
		Table  string `gorm:"column:table"`
		RowID  int64  `gorm:"column:rowid"`
		Parent string `gorm:"column:parent"`
		FKID   int    `gorm:"column:fkid"`
	}
	if err := tx.Raw("PRAGMA foreign_key_check").Scan(&fkViolations).Error; err != nil {
		return fmt.Errorf("校验 SQLite 外键完整性失败：%w", err)
	}
	if len(fkViolations) > 0 {
		return fmt.Errorf("迁移后存在 %d 条 SQLite 外键约束违例（首条：表 %s -> %s）",
			len(fkViolations), fkViolations[0].Table, fkViolations[0].Parent)
	}

	return nil
}

func rebuildSQLiteTable(tx *gorm.DB, oldTable, newTable string, model any, transform func(old, dst map[string]any) error) error {
	if !tx.Migrator().HasTable(oldTable) {
		return nil
	}
	var expectedCount int64
	if err := tx.Table(oldTable).Count(&expectedCount).Error; err != nil {
		return fmt.Errorf("统计旧表 %s 行数失败：%w", oldTable, err)
	}

	cols, err := modelDBColumns(tx, model)
	if err != nil {
		return err
	}
	tmpName := newTable + "__v75"
	if err := tx.Exec(`DROP TABLE IF EXISTS "` + tmpName + `"`).Error; err != nil {
		return err
	}
	if err := dropSQLiteTableIndexes(tx, oldTable); err != nil {
		return err
	}
	if err := tx.Table(tmpName).Migrator().CreateTable(model); err != nil {
		return fmt.Errorf("创建临时表 %s 失败：%w", tmpName, err)
	}
	if err := dropSQLiteTableIndexes(tx, tmpName); err != nil {
		return err
	}

	var lastRowID int64
	var insertedCount int64
	for {
		var batch []map[string]any
		query := fmt.Sprintf(`SELECT _rowid_ AS __qms_rowid__, * FROM "%s" WHERE _rowid_ > ? ORDER BY _rowid_ ASC LIMIT %d`, oldTable, v75MigrationBatchSize)
		if err := tx.Raw(query, lastRowID).Scan(&batch).Error; err != nil {
			return fmt.Errorf("分页读取旧表 %s 失败：%w", oldTable, err)
		}
		if len(batch) == 0 {
			break
		}
		valuesBatch := make([][]any, 0, len(batch))
		for _, oldRow := range batch {
			lastRowID = toInt64(oldRow["__qms_rowid__"])
			delete(oldRow, "__qms_rowid__")
			dst := copyMatchingColumns(oldRow, cols)
			if transform != nil {
				if err := transform(oldRow, dst); err != nil {
					return fmt.Errorf("转换表 %s -> %s 行数据失败：%w", oldTable, newTable, err)
				}
			}
			rowVals := make([]any, len(cols))
			for i, col := range cols {
				rowVals[i] = dst[col]
			}
			valuesBatch = append(valuesBatch, rowVals)
		}
		if err := bulkInsertRows(tx, tmpName, cols, valuesBatch); err != nil {
			return fmt.Errorf("批量写入临时表 %s 失败：%w", tmpName, err)
		}
		insertedCount += int64(len(valuesBatch))
		if len(batch) < v75MigrationBatchSize {
			break
		}
	}

	if insertedCount != expectedCount {
		return fmt.Errorf("表 %s -> %s 迁移写入行数不匹配：写入 %d，期望 %d", oldTable, newTable, insertedCount, expectedCount)
	}
	if err := verifyTableRowCount(tx, tmpName, expectedCount); err != nil {
		return err
	}
	if err := tx.Exec(`DROP TABLE "` + oldTable + `"`).Error; err != nil {
		return fmt.Errorf("删除旧表 %s 失败：%w", oldTable, err)
	}
	if err := tx.Exec(`ALTER TABLE "` + tmpName + `" RENAME TO "` + newTable + `"`).Error; err != nil {
		return fmt.Errorf("重命名表 %s -> %s 失败：%w", tmpName, newTable, err)
	}
	return nil
}

func rebuildSQLiteTableFromRows(tx *gorm.DB, newTable string, model any, oldRows []map[string]any, transform func(old, dst map[string]any) error) error {
	cols, err := modelDBColumns(tx, model)
	if err != nil {
		return err
	}
	tmpName := newTable + "__v75"
	if err := tx.Exec(`DROP TABLE IF EXISTS "` + tmpName + `"`).Error; err != nil {
		return err
	}
	if err := tx.Table(tmpName).Migrator().CreateTable(model); err != nil {
		return fmt.Errorf("创建临时表 %s 失败：%w", tmpName, err)
	}
	if err := dropSQLiteTableIndexes(tx, tmpName); err != nil {
		return err
	}
	valuesBatch := make([][]any, 0, len(oldRows))
	for _, oldRow := range oldRows {
		dst := copyMatchingColumns(oldRow, cols)
		if transform != nil {
			if err := transform(oldRow, dst); err != nil {
				return fmt.Errorf("转换表 %s 行数据失败：%w", newTable, err)
			}
		}
		rowVals := make([]any, len(cols))
		for i, col := range cols {
			rowVals[i] = dst[col]
		}
		valuesBatch = append(valuesBatch, rowVals)
	}
	if err := bulkInsertRows(tx, tmpName, cols, valuesBatch); err != nil {
		return fmt.Errorf("批量写入临时表 %s 失败：%w", tmpName, err)
	}
	if err := verifyTableRowCount(tx, tmpName, int64(len(oldRows))); err != nil {
		return err
	}
	if err := tx.Exec(`ALTER TABLE "` + tmpName + `" RENAME TO "` + newTable + `"`).Error; err != nil {
		return fmt.Errorf("重命名表 %s -> %s 失败：%w", tmpName, newTable, err)
	}
	return nil
}

func dropSQLiteTableIndexes(tx *gorm.DB, tableName string) error {
	var indexNames []string
	if err := tx.Raw(
		`SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND sql IS NOT NULL`,
		tableName,
	).Scan(&indexNames).Error; err != nil {
		return fmt.Errorf("查询 SQLite 表 %s 索引失败：%w", tableName, err)
	}
	for _, idxName := range indexNames {
		if err := tx.Exec(`DROP INDEX IF EXISTS "` + idxName + `"`).Error; err != nil {
			return fmt.Errorf("删除 SQLite 索引 %s 失败：%w", idxName, err)
		}
	}
	return nil
}

func readSQLiteSequences(tx *gorm.DB) (map[string]int64, bool, error) {
	if !tx.Migrator().HasTable("sqlite_sequence") {
		return nil, false, nil
	}
	var rows []struct {
		Name string `gorm:"column:name"`
		Seq  int64  `gorm:"column:seq"`
	}
	if err := tx.Raw("SELECT name, seq FROM sqlite_sequence").Scan(&rows).Error; err != nil {
		return nil, false, fmt.Errorf("读取 sqlite_sequence 失败：%w", err)
	}
	seqs := make(map[string]int64, len(rows))
	for _, row := range rows {
		seqs[row.Name] = row.Seq
	}
	return seqs, true, nil
}

func syncSQLiteSequencesAfterV75(tx *gorm.DB, oldSeqs map[string]int64) error {
	if !tx.Migrator().HasTable("sqlite_sequence") {
		return nil
	}
	oldNameByNew := make(map[string][]string, len(v74ToV75TableRenames)+1)
	for _, pair := range v74ToV75TableRenames {
		oldNameByNew[pair[1]] = append(oldNameByNew[pair[1]], pair[0])
	}
	oldNameByNew["media_server_configs"] = []string{"emby_config", "jellyfin_config"}

	// 清理已废弃旧表名与临时表名在 sqlite_sequence 中的残留条目。
	for _, legacyName := range legacyV74BusinessTableNames() {
		if err := tx.Exec("DELETE FROM sqlite_sequence WHERE name = ?", legacyName).Error; err != nil {
			return err
		}
	}
	if err := tx.Exec("DELETE FROM sqlite_sequence WHERE name LIKE '%__v75'").Error; err != nil {
		return err
	}

	for _, model := range models.AllTables {
		tableName, err := modelTableName(tx, model)
		if err != nil {
			return err
		}
		if !tx.Migrator().HasTable(tableName) {
			continue
		}
		var maxID int64
		if err := tx.Raw(`SELECT COALESCE(MAX(id), 0) FROM "` + tableName + `"`).Scan(&maxID).Error; err != nil {
			return fmt.Errorf("读取表 %s 最大主键失败：%w", tableName, err)
		}
		target := max(maxID, oldSeqs[tableName])
		for _, oldName := range oldNameByNew[tableName] {
			if oldSeqs[oldName] > target {
				target = oldSeqs[oldName]
			}
		}
		if target <= 0 {
			continue
		}
		var exists int64
		if err := tx.Raw("SELECT COUNT(*) FROM sqlite_sequence WHERE name = ?", tableName).Scan(&exists).Error; err != nil {
			return err
		}
		if exists > 0 {
			if err := tx.Exec("UPDATE sqlite_sequence SET seq = MAX(seq, ?) WHERE name = ?", target, tableName).Error; err != nil {
				return err
			}
		} else {
			if err := tx.Exec("INSERT INTO sqlite_sequence (name, seq) VALUES (?, ?)", tableName, target).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// ============================================================================
// PostgreSQL (>= 15) 单事务 74 -> 75 迁移路径
// ============================================================================

func migrateV74ToV75Postgres(tx *gorm.DB, inputs v75PreTxInputs) error {
	phase1, err := runV75Phase1PreClean(tx)
	if err != nil {
		return err
	}

	// Step 1: 18 张表 1:1 重命名。
	for _, pair := range v74ToV75TableRenames {
		oldName, newName := pair[0], pair[1]
		if tx.Migrator().HasTable(oldName) && !tx.Migrator().HasTable(newName) {
			if err := tx.Exec(fmt.Sprintf(`ALTER TABLE "%s" RENAME TO "%s"`, oldName, newName)).Error; err != nil {
				return fmt.Errorf("重命名表 %s -> %s 失败：%w", oldName, newName, err)
			}
		}
	}

	// Step 2: 合并 emby_config + jellyfin_config -> media_server_configs。
	mergedMediaConfigs, keyRewrites, err := buildMergedMediaServerConfigs(tx, inputs, phase1.rescue)
	if err != nil {
		return err
	}
	if !tx.Migrator().HasTable("media_server_configs") {
		if err := tx.Migrator().CreateTable(&models.MediaServerConfig{}); err != nil {
			return fmt.Errorf("创建表 media_server_configs 失败：%w", err)
		}
	}
	if err := insertMediaServerConfigRows(tx, "media_server_configs", mergedMediaConfigs); err != nil {
		return fmt.Errorf("写入表 media_server_configs 失败：%w", err)
	}
	if err := verifyTableRowCount(tx, "media_server_configs", int64(len(mergedMediaConfigs))); err != nil {
		return err
	}
	if err := tx.Exec("DROP TABLE IF EXISTS emby_config, jellyfin_config").Error; err != nil {
		return fmt.Errorf("删除旧 emby_config / jellyfin_config 表失败：%w", err)
	}

	// Step 3: 逐表执行列新增、数据清洗转换、列重命名与废弃列 DROP。
	if err := pgRenameColumnsIfExist(tx, "migrator", [][2]string{{"version_code", "schema_version"}}); err != nil {
		return err
	}

	if err := pgDropColumnsIfExist(tx, "backup_configs", "backup_path", "backup_compress", "maintenance_mode", "maintenance_mode_time"); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "backup_configs", [][2]string{
		{"backup_enabled", "enabled"},
		{"backup_cron", "cron_expression"},
		{"backup_retention", "retention_days"},
		{"backup_max_count", "max_count"},
	}); err != nil {
		return err
	}

	if tx.Migrator().HasTable("backup_records") {
		if err := pgRenameColumnsIfExist(tx, "backup_records", [][2]string{{"backup_duration", "duration_seconds"}}); err != nil {
			return err
		}
		if tx.Migrator().HasColumn("backup_records", "is_compressed") {
			if !tx.Migrator().HasColumn("backup_records", "compressed") {
				if err := tx.Exec(`ALTER TABLE backup_records ADD COLUMN compressed boolean DEFAULT false`).Error; err != nil {
					return err
				}
			}
			if err := tx.Exec(`UPDATE backup_records SET compressed = (COALESCE(is_compressed::text, '0') NOT IN ('', '0', 'false', 'f'))`).Error; err != nil {
				return err
			}
			if err := tx.Exec(`ALTER TABLE backup_records DROP COLUMN IF EXISTS is_compressed`).Error; err != nil {
				return err
			}
		}
	}

	if err := pgRenameColumnsIfExist(tx, "api_keys", [][2]string{{"is_active", "enabled"}}); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "users", [][2]string{{"password", "password_hash"}}); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "accounts", [][2]string{
		{"app_id_name", "custom_app_name"},
		{"token", "access_token"},
		{"token_expiries_time", "token_expires_at"},
		{"user_id", "provider_user_id"},
		{"token_failed_reason", "token_error"},
	}); err != nil {
		return err
	}
	if err := pgDropColumnsIfExist(tx, "fnos_proxy_configs", "listen_port", "https_enabled", "https_port"); err != nil {
		return err
	}

	// settings
	if tx.Migrator().HasTable("settings") {
		if err := pgDropColumnsIfExist(tx, "settings",
			"use_telegram", "telegram_bot_token", "telegram_chat_id", "meo_w_name", "meow_name",
			"emby_url", "emby_api_key",
			"bai_du_pan_qps", "bai_du_pan_qpm", "bai_du_pan_qph", "bai_du_pan_qpt",
		); err != nil {
			return err
		}
		if err := pgRenameColumnsIfExist(tx, "settings", [][2]string{
			{"download_threads", "download_qps"},
			{"file_detail_threads", "v115_api_qps"},
			{"http_proxy", "outbound_proxy_url"},
			{"local_proxy", "local_proxy_enabled"},
			{"cron", "cron_expression"},
			{"min_video_size", "min_video_size_mb"},
			{"video_ext", "video_exts_json"},
			{"meta_ext", "meta_exts_json"},
			{"exclude_name", "exclude_names_json"},
			{"exclude_name_regex", "exclude_name_regexes_json"},
			{"upload_meta", "missing_meta_upload_mode"},
			{"download_meta", "download_meta_enabled"},
			{"delete_dir", "prune_empty_dirs_enabled"},
			{"add_path", "strm_url_path_mode"},
		}); err != nil {
			return err
		}
		for _, field := range []string{
			"BaiduPanApiQPS", "GithubMirrorURL",
			"LogLevel", "LogMaxSizeMB", "LogMaxBackups", "LogMaxAgeDays",
			"TrustedOriginsJSON", "TrustedProxiesJSON",
		} {
			if !tx.Migrator().HasColumn(&models.Settings{}, field) {
				if err := tx.Migrator().AddColumn(&models.Settings{}, field); err != nil {
					return fmt.Errorf("添加 settings.%s 失败：%w", field, err)
				}
			}
		}
		if err := tx.Exec(`UPDATE settings SET min_video_size_mb = 100 WHERE min_video_size_mb = 104857600`).Error; err != nil {
			return err
		}
		if tx.Migrator().HasColumn("settings", "exclude_name_regexes_json") {
			if err := tx.Exec(`UPDATE settings SET exclude_name_regexes_json = '[]' WHERE exclude_name_regexes_json IS NULL OR exclude_name_regexes_json = ''`).Error; err != nil {
				return err
			}
		}
		b := inputs.settingsDefaults
		if err := tx.Table("settings").Where("1 = 1").Updates(map[string]any{
			"baidupan_api_qps":     b.BaiduPanApiQPS,
			"github_mirror_url":    b.GithubMirrorURL,
			"log_level":            b.LogLevel,
			"log_max_size_mb":      b.LogMaxSizeMB,
			"log_max_backups":      b.LogMaxBackups,
			"log_max_age_days":     b.LogMaxAgeDays,
			"trusted_origins_json": b.TrustedOriginsJSON,
			"trusted_proxies_json": b.TrustedProxiesJSON,
		}).Error; err != nil {
			return fmt.Errorf("回填 settings 新增配置列失败：%w", err)
		}
	}

	// syncs
	if err := pgRenameColumnsIfExist(tx, "syncs", [][2]string{
		{"total", "total_files"},
		{"finish_at", "finished_at"},
		{"new_strm", "new_strm_count"},
		{"new_meta", "new_meta_count"},
		{"new_upload", "new_upload_count"},
		{"net_file_start_at", "remote_scan_started_at"},
		{"net_file_finish_at", "remote_scan_finished_at"},
		{"local_file_start_at", "local_diff_started_at"},
		{"local_file_finish_at", "local_diff_finished_at"},
		{"base_cid", "remote_root_id"},
		{"fail_reason", "failure_reason"},
	}); err != nil {
		return err
	}

	// sync_paths
	if tx.Migrator().HasTable("sync_paths") {
		if err := pgDropColumnsIfExist(tx, "sync_paths", "baidu_sync_method", "directory_upload_enabled"); err != nil {
			return err
		}
		if err := tx.Exec(`ALTER TABLE sync_paths DROP CONSTRAINT IF EXISTS uni_sync_paths_base_cid`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`ALTER TABLE sync_paths DROP CONSTRAINT IF EXISTS sync_paths_base_cid_key`).Error; err != nil {
			return err
		}
		if err := pgRenameColumnsIfExist(tx, "sync_paths", [][2]string{
			{"base_cid", "remote_root_id"},
			{"root_paths_str", "root_paths_json"},
			{"enable_cron", "cron_enabled"},
			{"local_proxy", "local_proxy_mode"},
			{"cron", "cron_expression"},
			{"min_video_size", "min_video_size_mb"},
			{"video_ext", "video_exts_json"},
			{"meta_ext", "meta_exts_json"},
			{"exclude_name", "exclude_names_json"},
			{"exclude_name_regex", "exclude_name_regexes_json"},
			{"upload_meta", "missing_meta_upload_mode"},
			{"download_meta", "download_meta_mode"},
			{"delete_dir", "prune_empty_dirs_mode"},
			{"add_path", "strm_url_path_mode"},
		}); err != nil {
			return err
		}
		if tx.Migrator().HasColumn("sync_paths", "exclude_name_regexes_json") {
			if err := tx.Exec(`UPDATE sync_paths SET exclude_name_regexes_json = '[]' WHERE exclude_name_regexes_json IS NULL OR exclude_name_regexes_json = ''`).Error; err != nil {
				return err
			}
		}
	}

	// sync_files（Gate A Lock B3 四类网盘字段去过载）
	if tx.Migrator().HasTable("sync_files") {
		if err := pgRenameColumnsIfExist(tx, "sync_files", [][2]string{
			{"m_time", "modified_at"},
			{"path", "remote_dir_path"},
		}); err != nil {
			return err
		}
		for _, field := range []string{"V115PickCode", "RemoteObjectId", "ContentSHA1", "ContentMD5"} {
			if !tx.Migrator().HasColumn(&models.SyncFile{}, field) {
				if err := tx.Migrator().AddColumn(&models.SyncFile{}, field); err != nil {
					return fmt.Errorf("添加 sync_files.%s 失败：%w", field, err)
				}
			}
		}
		pickExpr := `''`
		if tx.Migrator().HasColumn("sync_files", "pick_code") {
			pickExpr = `COALESCE(pick_code, '')`
		}
		sha1Expr := `''`
		if tx.Migrator().HasColumn("sync_files", "sha1") {
			sha1Expr = `COALESCE(sha1, '')`
		}
		olObjExpr := `''`
		if tx.Migrator().HasColumn("sync_files", "openlist_object_id") {
			olObjExpr = `COALESCE(openlist_object_id, '')`
		}
		olSHA1Expr := `''`
		if tx.Migrator().HasColumn("sync_files", "openlist_sha1") {
			olSHA1Expr = `COALESCE(openlist_sha1, '')`
		}
		olMD5Expr := `''`
		if tx.Migrator().HasColumn("sync_files", "openlist_md5") {
			olMD5Expr = `COALESCE(openlist_md5, '')`
		}
		updateSQL := fmt.Sprintf(`
			UPDATE sync_files SET
				remote_object_id = CASE
					WHEN source_type = '115' THEN COALESCE(file_id, '')
					WHEN source_type = 'baidupan' THEN %s
					WHEN source_type = 'openlist' THEN %s
					ELSE ''
				END,
				v115_pick_code = CASE
					WHEN source_type = '115' THEN %s
					ELSE ''
				END,
				content_sha1 = CASE
					WHEN source_type = '115' THEN %s
					WHEN source_type = 'openlist' THEN %s
					ELSE ''
				END,
				content_md5 = CASE
					WHEN source_type = 'baidupan' THEN %s
					WHEN source_type = 'openlist' THEN %s
					ELSE ''
				END`,
			pickExpr, olObjExpr, pickExpr, sha1Expr, olSHA1Expr, sha1Expr, olMD5Expr,
		)
		if err := tx.Exec(updateSQL).Error; err != nil {
			return fmt.Errorf("转换 sync_files 四类来源去过载字段失败：%w", err)
		}
		if err := pgDropColumnsIfExist(tx, "sync_files", "pick_code", "sha1", "openlist_object_id", "openlist_sha1", "openlist_md5"); err != nil {
			return err
		}
	}

	// directory_upload_rules
	if tx.Migrator().HasTable("directory_upload_rules") {
		if err := tx.Exec(`ALTER TABLE directory_upload_rules ALTER COLUMN sync_path_id DROP NOT NULL`).Error; err != nil {
			return err
		}
		if err := pgRenameColumnsIfExist(tx, "directory_upload_rules", [][2]string{{"ignore_patterns_str", "ignore_patterns_json"}}); err != nil {
			return err
		}
		for _, field := range []string{
			"Name", "SourceType", "StrmEnabled", "LocalStrmPath", "CustomStrmConfig",
			"StrmBaseURL", "StrmUrlPathMode", "VideoExtsJSON", "MetaExtsJSON",
			"ExcludeNamesJSON", "ExcludeNameRegexesJSON", "MinVideoSizeMB", "RefreshMediaServers",
		} {
			if !tx.Migrator().HasColumn(&models.DirectoryUploadRule{}, field) {
				if err := tx.Migrator().AddColumn(&models.DirectoryUploadRule{}, field); err != nil {
					return fmt.Errorf("添加 directory_upload_rules.%s 失败：%w", field, err)
				}
			}
		}
		var rows []map[string]any
		if err := tx.Raw("SELECT id, sync_path_id, enabled, monitor_path FROM directory_upload_rules ORDER BY id ASC").Scan(&rows).Error; err != nil {
			return fmt.Errorf("读取目录监控规则进行解耦更新失败：%w", err)
		}
		for _, row := range rows {
			ruleID := toUint(row["id"])
			spID := toUint(row["sync_path_id"])
			enabled := toBool(row["enabled"])
			var parent *v74SyncPathInfo
			sourceType := models.SourceType115
			var syncPathVal any
			if spID == 0 {
				syncPathVal = nil
			} else {
				syncPathVal = spID
				if info, ok := phase1.syncPaths[spID]; ok {
					parent = &info
					if !info.DirectoryUploadEnabled {
						enabled = false
					}
					if info.SourceType != "" {
						sourceType = info.SourceType
					}
				}
			}
			if err := tx.Table("directory_upload_rules").Where("id = ?", ruleID).Updates(map[string]any{
				"sync_path_id":              syncPathVal,
				"enabled":                   enabled,
				"name":                      deriveDirectoryUploadRuleName(ruleID, toString(row["monitor_path"]), parent),
				"source_type":               string(sourceType),
				"strm_enabled":              true,
				"local_strm_path":           "",
				"custom_strm_config":        false,
				"strm_base_url":             "",
				"strm_url_path_mode":        -1,
				"video_exts_json":           "",
				"meta_exts_json":            "",
				"exclude_names_json":        "",
				"exclude_name_regexes_json": "[]",
				"min_video_size_mb":         nil,
				"refresh_media_servers":     true,
			}).Error; err != nil {
				return fmt.Errorf("更新目录监控规则 #%d 解耦字段失败：%w", ruleID, err)
			}
		}
	}

	// scrape_settings
	if tx.Migrator().HasTable("scrape_settings") {
		if err := pgRenameColumnsIfExist(tx, "scrape_settings", [][2]string{
			{"enable_ai", "ai_mode"},
			{"ai_timeout", "ai_timeout_seconds"},
		}); err != nil {
			return err
		}
		for _, field := range []string{"AIProtocol", "AIEnableProxy"} {
			if !tx.Migrator().HasColumn(&models.ScrapeSettings{}, field) {
				if err := tx.Migrator().AddColumn(&models.ScrapeSettings{}, field); err != nil {
					return err
				}
			}
		}
		if tx.Migrator().HasColumn("scrape_settings", "ai_mode") {
			if err := tx.Exec(`UPDATE scrape_settings SET ai_mode = ? WHERE ai_mode IS NULL OR ai_mode = ''`, string(models.AiActionAssist)).Error; err != nil {
				return err
			}
		}
		if err := tx.Table("scrape_settings").Where("1 = 1").Updates(map[string]any{
			"ai_protocol":     "openai_chat",
			"ai_enable_proxy": false,
		}).Error; err != nil {
			return err
		}
	}

	// scrape_paths
	if tx.Migrator().HasTable("scrape_paths") {
		if err := pgRenameColumnsIfExist(tx, "scrape_paths", [][2]string{
			{"deleted_keyword", "delete_keywords_json"},
			{"video_ext", "video_exts_json"},
			{"min_video_file_size", "min_video_size_mb"},
			{"enable_category", "category_enabled"},
			{"enable_ai", "ai_mode"},
			{"enable_fanart_tv", "fanart_tv_enabled"},
		}); err != nil {
			return err
		}
		if err := tx.Exec(`ALTER TABLE scrape_paths ADD COLUMN IF NOT EXISTS cron_enabled__v75 boolean DEFAULT false`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`ALTER TABLE scrape_paths ADD COLUMN IF NOT EXISTS last_cron_run_at bigint DEFAULT 0`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`ALTER TABLE scrape_paths ADD COLUMN IF NOT EXISTS next_cron_run_at bigint DEFAULT 0`).Error; err != nil {
			return err
		}
		selectCols := []string{"id"}
		for _, col := range []string{"enable_cron", "cron_enabled", "last_cron_run", "next_cron_run"} {
			if tx.Migrator().HasColumn("scrape_paths", col) {
				selectCols = append(selectCols, col)
			}
		}
		var rows []map[string]any
		if err := tx.Raw("SELECT " + strings.Join(selectCols, ", ") + " FROM scrape_paths ORDER BY id ASC").Scan(&rows).Error; err != nil {
			return fmt.Errorf("读取刮削目录定时任务字段失败：%w", err)
		}
		for _, row := range rows {
			id := toUint(row["id"])
			cronEnabled := resolveLegacyScrapePathCronEnabled(row)
			lastAt := parseLegacyTimestampToUnix(row["last_cron_run"])
			nextAt := parseLegacyTimestampToUnix(row["next_cron_run"])
			if err := tx.Table("scrape_paths").Where("id = ?", id).Updates(map[string]any{
				"cron_enabled__v75": cronEnabled,
				"last_cron_run_at":  lastAt,
				"next_cron_run_at":  nextAt,
			}).Error; err != nil {
				return fmt.Errorf("转换刮削目录 #%d 定时任务字段失败：%w", id, err)
			}
		}
		if err := pgDropColumnsIfExist(tx, "scrape_paths", "enable_cron", "cron_enabled", "last_cron_run", "next_cron_run"); err != nil {
			return err
		}
		if err := pgRenameColumnsIfExist(tx, "scrape_paths", [][2]string{{"cron_enabled__v75", "cron_enabled"}}); err != nil {
			return err
		}
		if err := tx.Exec(`ALTER TABLE scrape_paths ALTER COLUMN last_cron_run_at DROP DEFAULT, ALTER COLUMN next_cron_run_at DROP DEFAULT`).Error; err != nil {
			return err
		}
	}

	// movie_categories / tv_show_categories / scrape_path_categories / scrape_media_files / media / media_episodes / scrape_strm_paths / request_stats
	if err := pgRenameColumnsIfExist(tx, "movie_categories", [][2]string{
		{"genre_ids", "genre_ids_json"},
		{"language", "languages_json"},
	}); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "tv_show_categories", [][2]string{
		{"genre_ids", "genre_ids_json"},
		{"countries", "countries_json"},
	}); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "scrape_path_categories", [][2]string{{"file_id", "dest_dir_id"}}); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "scrape_media_files", [][2]string{
		{"subtitle_file_json", "subtitle_files_json"},
		{"enable_category", "category_enabled"},
		{"video_filename", "video_file_name"},
		{"failed_reason", "failure_reason"},
		{"scan_time", "scanned_at"},
		{"scrape_time", "scraped_at"},
		{"rename_time", "renamed_at"},
		{"re_scrape_time", "re_scraped_at"},
		{"is_re_scrape", "re_scrape_needed"},
		{"tv_is_rename", "tv_renamed"},
		{"season_is_rename", "season_renamed"},
	}); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "media", [][2]string{
		{"original_country_json", "origin_countries_json"},
		{"num", "catalog_code"},
		{"video_open_list_sign", "video_openlist_sign"},
		{"subtitle_file_json", "subtitle_files_json"},
	}); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "media_episodes", [][2]string{
		{"video_open_list_sign", "video_openlist_sign"},
		{"subtitle_file_json", "subtitle_files_json"},
	}); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "scrape_strm_paths", [][2]string{{"strm_path_id", "sync_path_id"}}); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "request_stats", [][2]string{
		{"request_time", "requested_at"},
		{"duration", "duration_ms"},
	}); err != nil {
		return err
	}

	// media_server_* 表
	if err := pgDropColumnsIfExist(tx, "media_server_items", "emby_data"); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "media_server_items", [][2]string{
		{"date_created_time", "item_created_at"},
		{"date_modified_time", "item_modified_at"},
	}); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "media_server_item_sync_files", [][2]string{{"emby_item_id", "item_id"}}); err != nil {
		return err
	}
	if tx.Migrator().HasTable("media_server_libraries") {
		if !tx.Migrator().HasColumn(&models.EmbyLibrary{}, "LocationsJSON") {
			if err := tx.Migrator().AddColumn(&models.EmbyLibrary{}, "LocationsJSON"); err != nil {
				return err
			}
		}
		if err := tx.Exec(`UPDATE media_server_libraries SET locations_json = '[]' WHERE locations_json IS NULL OR locations_json = ''`).Error; err != nil {
			return err
		}
	}
	if err := pgRenameColumnsIfExist(tx, "media_server_refresh_tasks", [][2]string{
		{"library_name", "target_name"},
		{"sync_path_ids_str", "sync_path_ids_json"},
		{"item_ids_str", "item_ids_json"},
	}); err != nil {
		return err
	}
	if tx.Migrator().HasTable("media_server_refresh_tasks") {
		if tx.Migrator().HasColumn("media_server_refresh_tasks", "sync_path_ids_json") {
			if err := tx.Exec(`UPDATE media_server_refresh_tasks SET sync_path_ids_json = '[]' WHERE sync_path_ids_json IS NULL OR sync_path_ids_json = ''`).Error; err != nil {
				return err
			}
		}
		if tx.Migrator().HasColumn("media_server_refresh_tasks", "item_ids_json") {
			if err := tx.Exec(`UPDATE media_server_refresh_tasks SET item_ids_json = '[]' WHERE item_ids_json IS NULL OR item_ids_json = ''`).Error; err != nil {
				return err
			}
		}
	}
	if err := pgRenameColumnsIfExist(tx, "media_server_item_states", [][2]string{{"snapshot_id", "evidence_id"}}); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "media_server_webhook_targets", [][2]string{{"record_id", "webhook_record_id"}}); err != nil {
		return err
	}
	if err := pgRenameColumnsIfExist(tx, "media_server_item_memberships", [][2]string{{"snapshot_id", "evidence_id"}}); err != nil {
		return err
	}

	// download_tasks / upload_tasks / strm_generation_tasks
	if err := pgRenameColumnsIfExist(tx, "download_tasks", [][2]string{
		{"emby_item_id", "media_server_item_id"},
		{"size", "file_size"},
		{"start_time", "started_at"},
		{"end_time", "ended_at"},
		{"error", "error_message"},
		{"last_retry_time", "last_retried_at"},
	}); err != nil {
		return err
	}

	uploadTaskRuleByID := make(map[uint]uint)
	if tx.Migrator().HasTable("upload_tasks") {
		if err := pgRenameColumnsIfExist(tx, "upload_tasks", [][2]string{
			{"remote_path_id", "remote_parent_id"},
			{"error", "error_message"},
			{"start_time", "started_at"},
			{"end_time", "ended_at"},
			{"last_retry_time", "last_retried_at"},
		}); err != nil {
			return err
		}
		if !tx.Migrator().HasColumn(&models.DbUploadTask{}, "DirectoryUploadRuleId") {
			if err := tx.Migrator().AddColumn(&models.DbUploadTask{}, "DirectoryUploadRuleId"); err != nil {
				return err
			}
		}
		var lastID uint
		for {
			var rows []struct {
				ID             uint   `gorm:"column:id"`
				Source         string `gorm:"column:source"`
				SyncPathID     uint   `gorm:"column:sync_path_id"`
				LocalFullPath  string `gorm:"column:local_full_path"`
				RemoteFullPath string `gorm:"column:remote_full_path"`
			}
			if err := tx.Table("upload_tasks").
				Select("id, source, sync_path_id, local_full_path, remote_full_path").
				Where("id > ?", lastID).
				Order("id ASC").
				Limit(v75MigrationBatchSize).
				Find(&rows).Error; err != nil {
				return err
			}
			if len(rows) == 0 {
				break
			}
			for _, row := range rows {
				lastID = row.ID
				if rulePtr := phase1.resolveUploadTaskRuleID(row.ID, row.Source, row.SyncPathID, row.LocalFullPath, row.RemoteFullPath); rulePtr != nil {
					uploadTaskRuleByID[row.ID] = *rulePtr
					if err := tx.Table("upload_tasks").Where("id = ?", row.ID).Update("directory_upload_rule_id", *rulePtr).Error; err != nil {
						return err
					}
				}
			}
			if len(rows) < v75MigrationBatchSize {
				break
			}
		}
	}

	if tx.Migrator().HasTable("strm_generation_tasks") {
		if err := pgRenameColumnsIfExist(tx, "strm_generation_tasks", [][2]string{
			{"refresh_emby", "refresh_media_servers"},
			{"remote_paths_str", "remote_paths_json"},
			{"refresh_targets_str", "refresh_targets_json"},
			{"last_retry_time", "last_retried_at"},
		}); err != nil {
			return err
		}
		if tx.Migrator().HasColumn("strm_generation_tasks", "refresh_targets_json") {
			if err := tx.Exec(`UPDATE strm_generation_tasks SET refresh_targets_json = '[]' WHERE refresh_targets_json IS NULL OR refresh_targets_json = ''`).Error; err != nil {
				return err
			}
		}
		for _, field := range []string{"DirectoryUploadRuleId", "RequestId", "LocalTargetDir"} {
			if !tx.Migrator().HasColumn(&models.StrmGenerationTask{}, field) {
				if err := tx.Migrator().AddColumn(&models.StrmGenerationTask{}, field); err != nil {
					return err
				}
			}
		}
		if len(uploadTaskRuleByID) > 0 {
			for taskID, ruleID := range uploadTaskRuleByID {
				if err := tx.Table("strm_generation_tasks").
					Where("upload_task_id = ? AND directory_upload_rule_id IS NULL", taskID).
					Update("directory_upload_rule_id", ruleID).Error; err != nil {
					return err
				}
			}
		}
	}

	// notification_* 全部 7 张表：sckey -> sc_key + created_at/updated_at -> bigint Unix 秒
	if err := pgRenameColumnsIfExist(tx, "server_chan_channel_configs", [][2]string{{"sckey", "sc_key"}}); err != nil {
		return err
	}
	for _, model := range []any{
		&models.NotificationChannel{},
		&models.TelegramChannelConfig{},
		&models.MeoWChannelConfig{},
		&models.BarkChannelConfig{},
		&models.ServerChanChannelConfig{},
		&models.CustomWebhookChannelConfig{},
		&models.NotificationRule{},
	} {
		tableName, err := modelTableName(tx, model)
		if err != nil {
			return err
		}
		if err := pgConvertTimestampColumnsToUnixInt64(tx, tableName); err != nil {
			return err
		}
	}

	// Step 4: 执行 Gate A Lock B2 6 表配置键重写（含 input_json/plan_json）。
	if err := applyMediaServerKeyRewrites(tx, keyRewrites); err != nil {
		return err
	}

	// Step 5: 写入从 settings 废弃列兜底迁出的通知配置。
	if err := applyRescuedDeprecatedNotifications(tx, phase1.rescue); err != nil {
		return err
	}

	// Step 6: 清理变更表上的旧非约束索引，按 v75 模型与派生索引规则重建全部索引，修复主键序列并推进版本至 75。
	if err := pgDropOldNonConstraintIndexes(tx); err != nil {
		return err
	}
	if err := tx.AutoMigrate(models.AllTables...); err != nil {
		return fmt.Errorf("补齐 PostgreSQL v75 表结构与索引失败：%w", err)
	}
	if err := ensureV75RuntimeIndexes(tx); err != nil {
		return err
	}
	if err := RepairSequencesTx(tx, models.AllTables); err != nil {
		return err
	}
	if err := tx.Table("migrator").Where("1 = 1").Updates(map[string]any{
		"schema_version": models.MaxVersionCode,
		"updated_at":     helpers.NowUnix(),
	}).Error; err != nil {
		return fmt.Errorf("更新 migrator.schema_version = %d 失败：%w", models.MaxVersionCode, err)
	}

	return nil
}

func pgRenameColumnsIfExist(tx *gorm.DB, tableName string, pairs [][2]string) error {
	if !tx.Migrator().HasTable(tableName) {
		return nil
	}
	for _, pair := range pairs {
		oldCol, newCol := pair[0], pair[1]
		if tx.Migrator().HasColumn(tableName, oldCol) && !tx.Migrator().HasColumn(tableName, newCol) {
			if err := tx.Exec(fmt.Sprintf(`ALTER TABLE "%s" RENAME COLUMN "%s" TO "%s"`, tableName, oldCol, newCol)).Error; err != nil {
				return fmt.Errorf("重命名列 %s.%s -> %s 失败：%w", tableName, oldCol, newCol, err)
			}
		}
	}
	return nil
}

func pgDropColumnsIfExist(tx *gorm.DB, tableName string, cols ...string) error {
	if !tx.Migrator().HasTable(tableName) {
		return nil
	}
	for _, col := range cols {
		if tx.Migrator().HasColumn(tableName, col) {
			if err := tx.Exec(fmt.Sprintf(`ALTER TABLE "%s" DROP COLUMN IF EXISTS "%s"`, tableName, col)).Error; err != nil {
				return fmt.Errorf("删除废弃列 %s.%s 失败：%w", tableName, col, err)
			}
		}
	}
	return nil
}

func pgConvertTimestampColumnsToUnixInt64(tx *gorm.DB, tableName string) error {
	if !tx.Migrator().HasTable(tableName) {
		return nil
	}
	if !tx.Migrator().HasColumn(tableName, "created_at") && !tx.Migrator().HasColumn(tableName, "updated_at") {
		return nil
	}
	// 检查是否已是 bigint（避免重复转换）。
	var colType string
	if err := tx.Raw(`
		SELECT format_type(a.atttypid, a.atttypmod)
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relname = ? AND a.attname = 'created_at' AND NOT a.attisdropped`,
		tableName,
	).Scan(&colType).Error; err != nil {
		return err
	}
	if strings.Contains(strings.ToLower(colType), "int") {
		return nil
	}

	if err := tx.Exec(fmt.Sprintf(`ALTER TABLE "%s" ADD COLUMN created_at__v75 bigint DEFAULT 0`, tableName)).Error; err != nil {
		return err
	}
	if err := tx.Exec(fmt.Sprintf(`ALTER TABLE "%s" ADD COLUMN updated_at__v75 bigint DEFAULT 0`, tableName)).Error; err != nil {
		return err
	}
	var lastID uint
	for {
		var rows []map[string]any
		query := fmt.Sprintf(`SELECT id, created_at, updated_at FROM "%s" WHERE id > ? ORDER BY id ASC LIMIT %d`, tableName, v75MigrationBatchSize)
		if err := tx.Raw(query, lastID).Scan(&rows).Error; err != nil {
			return fmt.Errorf("读取表 %s 时间戳列失败：%w", tableName, err)
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			id := toUint(row["id"])
			lastID = id
			createdUnix := parseLegacyTimestampToUnix(row["created_at"])
			updatedUnix := parseLegacyTimestampToUnix(row["updated_at"])
			if err := tx.Table(tableName).Where("id = ?", id).Updates(map[string]any{
				"created_at__v75": createdUnix,
				"updated_at__v75": updatedUnix,
			}).Error; err != nil {
				return fmt.Errorf("转换表 %s #%d 时间戳失败：%w", tableName, id, err)
			}
		}
		if len(rows) < v75MigrationBatchSize {
			break
		}
	}
	if err := tx.Exec(fmt.Sprintf(`ALTER TABLE "%s" DROP COLUMN IF EXISTS created_at, DROP COLUMN IF EXISTS updated_at`, tableName)).Error; err != nil {
		return err
	}
	if err := tx.Exec(fmt.Sprintf(`ALTER TABLE "%s" RENAME COLUMN created_at__v75 TO created_at`, tableName)).Error; err != nil {
		return err
	}
	if err := tx.Exec(fmt.Sprintf(`ALTER TABLE "%s" RENAME COLUMN updated_at__v75 TO updated_at`, tableName)).Error; err != nil {
		return err
	}
	if err := tx.Exec(fmt.Sprintf(`ALTER TABLE "%s" ALTER COLUMN created_at DROP DEFAULT, ALTER COLUMN updated_at DROP DEFAULT`, tableName)).Error; err != nil {
		return err
	}
	return nil
}

func pgDropOldNonConstraintIndexes(tx *gorm.DB) error {
	tableNames := make([]string, 0, len(models.AllTables))
	for _, m := range models.AllTables {
		tbl, err := modelTableName(tx, m)
		if err != nil {
			return err
		}
		if tbl != "" {
			tableNames = append(tableNames, tbl)
		}
	}
	if len(tableNames) == 0 {
		return nil
	}
	var indexNames []string
	if err := tx.Raw(`
		SELECT idx.relname
		FROM pg_index i
		JOIN pg_class idx ON idx.oid = i.indexrelid
		JOIN pg_class tbl ON tbl.oid = i.indrelid
		JOIN pg_namespace ns ON ns.oid = tbl.relnamespace
		WHERE ns.nspname = current_schema()
		  AND tbl.relname IN ?
		  AND NOT i.indisprimary
		  AND NOT EXISTS (SELECT 1 FROM pg_constraint c WHERE c.conindid = i.indexrelid)`, tableNames).Scan(&indexNames).Error; err != nil {
		return fmt.Errorf("查询 PostgreSQL 旧索引列表失败：%w", err)
	}
	for _, idxName := range indexNames {
		if err := tx.Exec(fmt.Sprintf(`DROP INDEX IF EXISTS "%s"`, idxName)).Error; err != nil {
			return fmt.Errorf("删除 PostgreSQL 旧索引 %s 失败：%w", idxName, err)
		}
	}
	return nil
}

// ============================================================================
// 通用迁移辅助函数
// ============================================================================

func modelTableName(tx *gorm.DB, model any) (string, error) {
	stmt := &gorm.Statement{DB: tx}
	if err := stmt.Parse(model); err != nil {
		return "", fmt.Errorf("解析模型表名失败：%w", err)
	}
	return stmt.Schema.Table, nil
}

func modelDBColumns(tx *gorm.DB, model any) ([]string, error) {
	stmt := &gorm.Statement{DB: tx}
	if err := stmt.Parse(model); err != nil {
		return nil, fmt.Errorf("解析模型列结构失败：%w", err)
	}
	cols := make([]string, 0, len(stmt.Schema.Fields))
	for _, field := range stmt.Schema.Fields {
		if field.DBName != "" {
			cols = append(cols, field.DBName)
		}
	}
	return cols, nil
}

func copyMatchingColumns(oldRow map[string]any, targetCols []string) map[string]any {
	dst := make(map[string]any, len(targetCols))
	for _, col := range targetCols {
		if val, ok := oldRow[col]; ok {
			dst[col] = val
		}
	}
	return dst
}

func bulkInsertRows(tx *gorm.DB, tableName string, cols []string, rows [][]any) error {
	if len(rows) == 0 || len(cols) == 0 {
		return nil
	}
	maxBatch := max(1, min(v75MigrationBatchSize, 30000/len(cols)))
	quotedCols := make([]string, len(cols))
	for i, c := range cols {
		quotedCols[i] = `"` + c + `"`
	}
	header := fmt.Sprintf(`INSERT INTO "%s" (%s) VALUES `, tableName, strings.Join(quotedCols, ", "))
	rowPlaceholder := "(" + strings.TrimSuffix(strings.Repeat("?,", len(cols)), ",") + ")"

	for start := 0; start < len(rows); start += maxBatch {
		end := min(start+maxBatch, len(rows))
		chunk := rows[start:end]
		var sb strings.Builder
		sb.Grow(len(header) + len(chunk)*(len(rowPlaceholder)+1))
		sb.WriteString(header)
		args := make([]any, 0, len(chunk)*len(cols))
		for i, r := range chunk {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(rowPlaceholder)
			args = append(args, r...)
		}
		if err := tx.Exec(sb.String(), args...).Error; err != nil {
			return err
		}
	}
	return nil
}

func verifyTableRowCount(tx *gorm.DB, tableName string, expected int64) error {
	var actual int64
	if err := tx.Table(tableName).Count(&actual).Error; err != nil {
		return fmt.Errorf("核对表 %s 行数失败：%w", tableName, err)
	}
	if actual != expected {
		return fmt.Errorf("表 %s 行数校验失败：实际 %d，期望 %d", tableName, actual, expected)
	}
	return nil
}

func toString(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return val
	case []byte:
		return string(val)
	default:
		return fmt.Sprint(val)
	}
}

func toInt64(v any) int64 {
	switch val := v.(type) {
	case nil:
		return 0
	case int64:
		return val
	case int:
		return int64(val)
	case int32:
		return int64(val)
	case int16:
		return int64(val)
	case int8:
		return int64(val)
	case uint64:
		return int64(val)
	case uint:
		return int64(val)
	case uint32:
		return int64(val)
	case uint16:
		return int64(val)
	case uint8:
		return int64(val)
	case float64:
		return int64(val)
	case float32:
		return int64(val)
	case bool:
		if val {
			return 1
		}
		return 0
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(val), 10, 64)
		return n
	case []byte:
		n, _ := strconv.ParseInt(strings.TrimSpace(string(val)), 10, 64)
		return n
	default:
		return 0
	}
}

func toUint(v any) uint {
	n := toInt64(v)
	if n < 0 {
		return 0
	}
	return uint(n)
}

func toBool(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case bool:
		return val
	case int64:
		return val != 0
	case int:
		return val != 0
	case int32:
		return val != 0
	case int16:
		return val != 0
	case int8:
		return val != 0
	case uint64:
		return val != 0
	case uint:
		return val != 0
	case float64:
		return val != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(val))
		return s == "1" || s == "true" || s == "t" || s == "yes"
	case []byte:
		s := strings.ToLower(strings.TrimSpace(string(val)))
		return s == "1" || s == "true" || s == "t" || s == "yes"
	default:
		return false
	}
}

func resolveLegacyScrapePathCronEnabled(row map[string]any) bool {
	if raw, ok := row["enable_cron"]; ok && raw != nil {
		return toBool(raw)
	}
	return toBool(row["cron_enabled"]) || toInt64(row["cron_enabled"]) != 0
}

func parseLegacyTimestampToUnix(v any) int64 {
	switch val := v.(type) {
	case nil:
		return 0
	case int64:
		return val
	case int:
		return int64(val)
	case uint64:
		return int64(val)
	case uint:
		return int64(val)
	case float64:
		return int64(val)
	case time.Time:
		if val.IsZero() || val.Year() <= 1 || val.Unix() < 0 {
			return 0
		}
		return val.Unix()
	case []byte:
		return parseLegacyTimestampStringToUnix(string(val))
	case string:
		return parseLegacyTimestampStringToUnix(val)
	default:
		return 0
	}
}

func legacyUnixSecondsToNano(sec int64) int64 {
	if sec <= 0 {
		return 0
	}
	if sec > math.MaxInt64/int64(time.Second) {
		return math.MaxInt64
	}
	return sec * int64(time.Second)
}

func parseLegacyTimestampToUnixNano(v any) int64 {
	switch val := v.(type) {
	case nil:
		return 0
	case int64:
		return legacyUnixSecondsToNano(val)
	case int:
		return legacyUnixSecondsToNano(int64(val))
	case uint64:
		if val > math.MaxInt64 {
			return math.MaxInt64
		}
		return legacyUnixSecondsToNano(int64(val))
	case uint:
		return legacyUnixSecondsToNano(int64(val))
	case float64:
		return legacyUnixSecondsToNano(int64(val))
	case time.Time:
		if val.IsZero() || val.Year() <= 1 || val.Unix() < 0 {
			return 0
		}
		return val.UnixNano()
	case []byte:
		return parseLegacyTimestampStringToUnixNano(string(val))
	case string:
		return parseLegacyTimestampStringToUnixNano(val)
	default:
		return 0
	}
}

func parseLegacyTimestampStringToUnixNano(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return legacyUnixSecondsToNano(n)
	}
	if t, ok := parseLegacyTimeLayout(s); ok {
		return t.UnixNano()
	}
	return 0
}

func parseLegacyTimestampStringToUnix(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	if t, ok := parseLegacyTimeLayout(s); ok {
		return t.Unix()
	}
	return 0
}

func parseLegacyTimeLayout(s string) (time.Time, bool) {
	// 带时区格式优先使用 time.Parse
	tzLayouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999-0700",
		"2006-01-02 15:04:05-0700",
		"2006-01-02 15:04:05.999999999 +0000 UTC",
		"2006-01-02 15:04:05 +0000 UTC",
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02 15:04:05 -0700 MST",
	}
	for _, layout := range tzLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			if t.IsZero() || t.Year() <= 1 || t.Unix() < 0 {
				return time.Time{}, false
			}
			return t, true
		}
	}
	// 无时区格式按本地时区解析（与历史 scrape_paths.Format("2006-01-02 15:04:05") 一致）
	localLayouts := []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range localLayouts {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			if t.IsZero() || t.Year() <= 1 || t.Unix() < 0 {
				return time.Time{}, false
			}
			return t, true
		}
	}
	return time.Time{}, false
}
