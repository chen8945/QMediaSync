package migration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	"gorm.io/gorm/logger"

	"qmediasync/internal/helpers"
	"qmediasync/internal/logging"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
)

const (
	v75MigrationBatchSize = 500

	v75UnixSecToMilliFactor int64 = 1000
	v75MiBToBytesFactor     int64 = 1024 * 1024

	v75MaxSafeUnixSec int64 = math.MaxInt64 / v75UnixSecToMilliFactor // 9223372036854775
	v75MinSafeUnixSec int64 = math.MinInt64 / v75UnixSecToMilliFactor // -9223372036854775
	v75MaxSafeMiB     int64 = math.MaxInt64 / v75MiBToBytesFactor     // 8796093022207
)

type v75TimestampTableSpec struct {
	table   string
	columns []string
}

// v75UnixSecTimestampColumns 列出 v74 -> v75 迁移中需由 Unix 秒整数统一升级为 Unix 毫秒的全部 45 张表（142 列）。
// 其余 24 个绝对时间戳列分别由专用路径转为毫秒：
//   - 7 张 notification_* 表的 created_at / updated_at（14 列）：经 parseLegacyTimestampToUnixMilli / pgConvertTimestampColumnsToUnixMilli 转换；
//   - scrape_paths.{last_cron_run_at, next_cron_run_at}（2 列）：经 parseLegacyTimestampToUnixMilli 转换；
//   - media_server_configs 全部 7 个时间戳列（7 列）：在 buildMergedMediaServerConfigs 中直接转换或写入毫秒；
//   - migrator.updated_at（1 列）：升级收尾写入 helpers.NowUnixMilli()。
//
// 合计覆盖由 v74 升级转换的既有 53 张表全部 166 个绝对时间戳列（v75 新建空表 strm_webhook_requests 的 created_at / updated_at 直接以毫秒建表，全库共 54 张表 168 个绝对时间戳列）；纳秒指纹列（local_mtime_ns）、毫秒耗时列（*_duration_ms / duration_ms）与配置周期列（*_seconds / *_days / *_minutes）绝不放大。
var v75UnixSecTimestampColumns = []v75TimestampTableSpec{
	{table: "migrator", columns: []string{"created_at"}},
	{table: "directory_operations", columns: []string{"created_at", "updated_at"}},
	{table: "backup_configs", columns: []string{"created_at", "updated_at"}},
	{table: "backup_records", columns: []string{"created_at", "updated_at", "completed_at"}},
	{table: "api_keys", columns: []string{"created_at", "updated_at", "last_used_at"}},
	{table: "user_sessions", columns: []string{"created_at", "updated_at", "expires_at", "last_seen_at", "revoked_at"}},
	{table: "settings", columns: []string{"created_at", "updated_at"}},
	{table: "fnos_proxy_configs", columns: []string{"created_at", "updated_at"}},
	{table: "syncs", columns: []string{
		"created_at", "updated_at", "ledger_finished_at", "finished_at",
		"remote_scan_started_at", "remote_scan_finished_at", "local_diff_started_at", "local_diff_finished_at",
	}},
	{table: "users", columns: []string{"created_at", "updated_at"}},
	{table: "accounts", columns: []string{"created_at", "updated_at", "token_expires_at"}},
	{table: "sync_paths", columns: []string{"created_at", "updated_at", "last_sync_at"}},
	{table: "sync_files", columns: []string{"created_at", "updated_at", "modified_at"}},
	{table: "sync_root_evidences", columns: []string{"created_at", "updated_at", "observed_at", "invalidated_at"}},
	{table: "sync_path_scrape_paths", columns: []string{"created_at", "updated_at"}},
	{table: "directory_upload_rules", columns: []string{"created_at", "updated_at"}},
	{table: "directory_upload_processed_files", columns: []string{"created_at", "updated_at", "processed_at", "last_seen_at"}},
	{table: "sync_path_idempotency_records", columns: []string{"created_at", "updated_at"}},
	{table: "scrape_settings", columns: []string{"created_at", "updated_at"}},
	{table: "scrape_paths", columns: []string{"created_at", "updated_at"}},
	{table: "movie_categories", columns: []string{"created_at", "updated_at"}},
	{table: "tv_show_categories", columns: []string{"created_at", "updated_at"}},
	{table: "scrape_path_categories", columns: []string{"created_at", "updated_at"}},
	{table: "scrape_media_files", columns: []string{"created_at", "updated_at", "scanned_at", "scraped_at", "renamed_at", "re_scraped_at"}},
	{table: "media", columns: []string{"created_at", "updated_at"}},
	{table: "media_seasons", columns: []string{"created_at", "updated_at"}},
	{table: "media_episodes", columns: []string{"created_at", "updated_at"}},
	{table: "scrape_strm_paths", columns: []string{"created_at", "updated_at"}},
	{table: "request_stats", columns: []string{"created_at", "updated_at", "requested_at"}},
	{table: "media_server_items", columns: []string{"created_at", "updated_at", "item_created_at", "item_modified_at", "last_seen_at"}},
	{table: "media_server_item_sync_files", columns: []string{"created_at", "updated_at"}},
	{table: "media_server_libraries", columns: []string{"created_at", "updated_at"}},
	{table: "media_server_library_sync_paths", columns: []string{"created_at", "updated_at"}},
	{table: "media_server_refresh_tasks", columns: []string{
		"created_at", "updated_at", "last_event_at", "refresh_after_at", "deadline_at", "last_checked_at", "last_refresh_at",
	}},
	{table: "media_server_index_states", columns: []string{"created_at", "updated_at"}},
	{table: "media_server_item_states", columns: []string{"created_at", "updated_at"}},
	{table: "media_server_item_evidences", columns: []string{"created_at", "updated_at"}},
	{table: "media_server_webhook_records", columns: []string{"created_at", "updated_at", "next_attempt_at", "observed_at"}},
	{table: "media_server_webhook_targets", columns: []string{"created_at", "updated_at"}},
	{table: "media_server_observed_evidence_indices", columns: []string{"created_at", "updated_at"}},
	{table: "media_server_item_memberships", columns: []string{"created_at", "updated_at"}},
	{table: "download_tasks", columns: []string{"created_at", "updated_at", "started_at", "ended_at", "m_time", "last_retried_at"}},
	{table: "upload_tasks", columns: []string{
		"created_at", "updated_at", "local_mtime", "rapid_wait_until", "started_at", "ended_at", "last_retried_at", "source_deleted_at",
	}},
	{table: "upload_sessions", columns: []string{
		"created_at", "updated_at", "local_mtime", "last_init_at", "last_resume_at",
		"rapid_wait_until", "last_progress_at", "upload_started_at", "completed_at", "completed_mtime",
	}},
	{table: "strm_generation_tasks", columns: []string{"created_at", "updated_at", "mtime", "last_retried_at"}},
}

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
	LogMaxSizeBytes    int64
	LogMaxBackups      int
	LogMaxAgeDays      int
	TrustedOriginsJSON string
	TrustedProxiesJSON string
	AutoCheckUpdate    bool
	AutoUpdate         bool
	UpdateCheckCron    string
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

	err := dbConn.Session(&gorm.Session{Logger: logger.Discard}).Transaction(func(tx *gorm.DB) error {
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
		LogMaxSizeBytes:    defaults.LogMaxSizeBytes,
		LogMaxBackups:      defaults.LogMaxBackups,
		LogMaxAgeDays:      defaults.LogMaxAgeDays,
		TrustedOriginsJSON: defaults.TrustedOriginsJSON,
		TrustedProxiesJSON: defaults.TrustedProxiesJSON,
		AutoCheckUpdate:    defaults.AutoCheckUpdate,
		AutoUpdate:         defaults.AutoUpdate,
		UpdateCheckCron:    defaults.UpdateCheckCron,
	}

	if legacyCfg.HasLogLevel {
		backfill.LogLevel = helpers.NormalizeLogLevel(legacyCfg.LogLevel)
	}
	logPolicy := logging.Settings{
		MaxSizeBytes: defaults.LogMaxSizeBytes,
		MaxBackups:   defaults.LogMaxBackups,
		MaxAgeDays:   defaults.LogMaxAgeDays,
	}
	if legacyCfg.HasMaxSizeMB {
		if bytesVal, ok := helpers.SafeMultiplyInt64(int64(legacyCfg.LogMaxSizeMB), v75MiBToBytesFactor); ok {
			logPolicy.MaxSizeBytes = bytesVal
		} else {
			logPolicy.MaxSizeBytes = logging.DefaultMaxSizeBytes
		}
	}
	if legacyCfg.HasMaxBackups {
		logPolicy.MaxBackups = legacyCfg.LogMaxBackups
	}
	if legacyCfg.HasMaxAgeDays {
		logPolicy.MaxAgeDays = legacyCfg.LogMaxAgeDays
	}
	logPolicy = logging.Normalize(logPolicy)
	backfill.LogMaxSizeBytes = logPolicy.MaxSizeBytes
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
				logMigrationWarn("自定义资源总大小超过上限（%s），已跳过文件 %s 并保留原文件", helpers.FormatBytes(models.MaxCustomAssetTotalBytes), fullPath)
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
	rows, err := scanRawRowsToMaps(tx, "SELECT id, channel_id, event_type, updated_at FROM notification_rules ORDER BY id ASC")
	if err != nil {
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

	convertRow := func(kind models.MediaServerType, sourceTable string, row map[string]any, urlCol, keyCol string) (models.MediaServerConfig, mediaServerKeyRewrite, bool, error) {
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

		createdAtMs, err := scaleLegacyRawUnixSecToMilli(sourceTable, "created_at", row["created_at"])
		if err != nil {
			return models.MediaServerConfig{}, mediaServerKeyRewrite{}, false, err
		}
		updatedAtMs, err := scaleLegacyRawUnixSecToMilli(sourceTable, "updated_at", row["updated_at"])
		if err != nil {
			return models.MediaServerConfig{}, mediaServerKeyRewrite{}, false, err
		}
		lastSyncedAtMs, err := scaleLegacyRawUnixSecToMilli(sourceTable, "last_sync_time", row["last_sync_time"])
		if err != nil {
			return models.MediaServerConfig{}, mediaServerKeyRewrite{}, false, err
		}
		lastFullSyncAtMs, err := scaleLegacyRawUnixSecToMilli(sourceTable, "last_full_sync_at", row["last_full_sync_at"])
		if err != nil {
			return models.MediaServerConfig{}, mediaServerKeyRewrite{}, false, err
		}
		lastIncrementalSyncAtMs, err := scaleLegacyRawUnixSecToMilli(sourceTable, "last_incremental_sync_at", row["last_incremental_sync_at"])
		if err != nil {
			return models.MediaServerConfig{}, mediaServerKeyRewrite{}, false, err
		}
		lastSavedCursorAtMs, err := scaleLegacyRawUnixSecToMilli(sourceTable, "last_saved_cursor_at", row["last_saved_cursor_at"])
		if err != nil {
			return models.MediaServerConfig{}, mediaServerKeyRewrite{}, false, err
		}
		startedAtMs, err := scaleLegacyRawUnixSecToMilli(sourceTable, "started_at", row["started_at"])
		if err != nil {
			return models.MediaServerConfig{}, mediaServerKeyRewrite{}, false, err
		}

		cfg := models.MediaServerConfig{
			BaseModel: models.BaseModel{
				ID:        newID,
				CreatedAt: createdAtMs,
				UpdatedAt: updatedAtMs,
			},
			MediaServerType:           kind,
			ServerURL:                 oldURL,
			APIKey:                    oldKey,
			LastSyncedAt:              lastSyncedAtMs,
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
			LastFullSyncAt:            lastFullSyncAtMs,
			LastIncrementalSyncAt:     lastIncrementalSyncAtMs,
			LastSavedCursorAt:         lastSavedCursorAtMs,
			LastProcessedCount:        toInt64(row["last_processed_count"]),
			LastSuccessSyncMode:       toString(row["last_success_sync_mode"]),
			LastError:                 toString(row["last_error"]),
			IsRunning:                 toBool(row["is_running"]),
			SyncMode:                  syncMode,
			StartedAt:                 startedAtMs,
			SelectedLibraries:         oldSelectedLibs,
			PathMappings:              mappings,
			PathMappingsJSON:          oldPathMappingsJSON,
		}
		if kind == models.MediaServerEmby {
			embyProxyJSON := proxyOptionsJSON
			if embyProxyJSON == "" {
				if existingRaw := strings.TrimSpace(toString(row["proxy_options_json"])); existingRaw != "" {
					if parsed, parseErr := models.ParseEmbyProxyOptions(existingRaw); parseErr == nil {
						if normalized, marshalErr := models.MarshalEmbyProxyOptions(parsed); marshalErr == nil {
							embyProxyJSON = normalized
						}
					}
				}
			}
			cfg.ProxyOptionsJSON = embyProxyJSON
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
			cfg, rw, changed, err := convertRow(models.MediaServerEmby, "emby_config", rows[0], "emby_url", "emby_api_key")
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
		now := helpers.NowUnixMilli()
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
			cfg, rw, changed, err := convertRow(models.MediaServerJellyfin, "jellyfin_config", rows[0], "jellyfin_url", "jellyfin_api_key")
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
	now := helpers.NowUnixMilli()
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

// runV75SharedPostSchemaUpgrade 在 SQLite 重建与 PostgreSQL 原地 DDL 完成后执行双引擎完全等价的收尾数据升级。
func runV75SharedPostSchemaUpgrade(tx *gorm.DB, rescue v74DeprecatedSettingsRescue, keyRewrites []mediaServerKeyRewrite) error {
	// 1. 在表时间戳放大前同步更新 upload_sessions.local_signature 中的旧秒级 local_mtime。
	if err := upgradeV74UploadSessionLocalSignatures(tx); err != nil {
		return err
	}
	// 2. 将全部 45 张表的 142 个整数 Unix 秒时间戳列执行溢出前校验并统一升级为 Unix 毫秒。
	if err := scaleV74UnixSecTimestampsToMilli(tx); err != nil {
		return err
	}
	// 3. 从同秒的 upload_tasks.local_mtime_ns 精确恢复亚秒毫秒至 upload_tasks 及关联 upload_sessions（含 local_signature）。
	if err := recoverV74UploadSubsecondMtimeFromNS(tx); err != nil {
		return err
	}
	// 4. 执行 Gate A Lock B2 6 表配置键重写（含 webhook_records.input_json / plan_json）。
	if err := applyMediaServerKeyRewrites(tx, keyRewrites); err != nil {
		return err
	}
	// 5. 基于毫秒化后的 accounts / sync_paths 同步升级 Emby v74 冻结删除证据、身份摘要与 Webhook 载荷。
	if err := upgradeV74EmbyEvidencesAndIdentities(tx, keyRewrites); err != nil {
		return err
	}
	// 6. 写入从 settings 废弃列兜底迁出的通知配置（直接使用毫秒时间戳）。
	if err := applyRescuedDeprecatedNotifications(tx, rescue); err != nil {
		return err
	}
	// 7. 将 migrator 推进至 v75 并写入毫秒 updated_at。
	if tx.Migrator().HasTable("migrator") {
		if err := tx.Exec("UPDATE migrator SET schema_version = ?, updated_at = ?", models.MaxVersionCode, helpers.NowUnixMilli()).Error; err != nil {
			return fmt.Errorf("更新 migrator.schema_version = %d 失败：%w", models.MaxVersionCode, err)
		}
	}
	return nil
}

// upgradeV74UploadSessionLocalSignatures 将旧格式 "<fileSize>:<localMtimeSec>:<sha1>:<preid>" 的签名同步升级为毫秒。
func upgradeV74UploadSessionLocalSignatures(tx *gorm.DB) error {
	if !tx.Migrator().HasTable("upload_sessions") {
		return nil
	}
	for _, col := range []string{"file_size", "local_mtime", "local_signature", "file_sha1", "preid"} {
		if !tx.Migrator().HasColumn("upload_sessions", col) {
			return nil
		}
	}
	var lastID uint
	for {
		var rows []struct {
			ID             uint   `gorm:"column:id"`
			FileSize       int64  `gorm:"column:file_size"`
			LocalMtime     int64  `gorm:"column:local_mtime"`
			LocalSignature string `gorm:"column:local_signature"`
			FileSha1       string `gorm:"column:file_sha1"`
			Preid          string `gorm:"column:preid"`
		}
		if err := tx.Table("upload_sessions").
			Select("id, file_size, local_mtime, local_signature, file_sha1, preid").
			Where("id > ? AND local_signature <> ''", lastID).
			Order("id ASC").
			Limit(v75MigrationBatchSize).
			Find(&rows).Error; err != nil {
			return fmt.Errorf("读取 upload_sessions 本地签名失败：%w", err)
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			lastID = row.ID
			parts := strings.Split(row.LocalSignature, ":")
			if len(parts) != 4 {
				continue
			}
			if parts[0] != strconv.FormatInt(row.FileSize, 10) || parts[2] != row.FileSha1 || parts[3] != row.Preid {
				continue
			}
			sigSec, err := strconv.ParseInt(parts[1], 10, 64)
			if err != nil || sigSec <= 0 {
				continue
			}
			if row.LocalMtime <= 0 || row.LocalMtime != sigSec {
				continue
			}
			sigMs, err := scaleLegacyUnixSecToMilli("upload_sessions", "local_signature", sigSec)
			if err != nil {
				return err
			}
			nextSig := fmt.Sprintf("%d:%d:%s:%s", row.FileSize, sigMs, row.FileSha1, row.Preid)
			if err := tx.Exec("UPDATE upload_sessions SET local_signature = ? WHERE id = ?", nextSig, row.ID).Error; err != nil {
				return fmt.Errorf("更新 upload_sessions #%d local_signature 失败：%w", row.ID, err)
			}
		}
		if len(rows) < v75MigrationBatchSize {
			break
		}
	}
	return nil
}

// scaleV74UnixSecTimestampsToMilli 对全部 45 张表的 142 个整数 Unix 秒时间戳列执行溢出前校验并原子升级为毫秒。
func scaleV74UnixSecTimestampsToMilli(tx *gorm.DB) error {
	for _, spec := range v75UnixSecTimestampColumns {
		if err := scaleTableUnixSecColumnsToMilli(tx, spec.table, spec.columns); err != nil {
			return err
		}
	}
	return nil
}

// recoverV74UploadSubsecondMtimeFromNS 在时间戳放大后，从同秒的 upload_tasks.local_mtime_ns 精确恢复毫秒，
// 并同步修正关联 upload_sessions 的同秒 local_mtime 与 local_signature，防止元数据校验与断点续传失配。
func recoverV74UploadSubsecondMtimeFromNS(tx *gorm.DB) error {
	if !tx.Migrator().HasTable("upload_tasks") ||
		!tx.Migrator().HasColumn("upload_tasks", "local_mtime") ||
		!tx.Migrator().HasColumn("upload_tasks", "local_mtime_ns") {
		return nil
	}

	exactMsByTaskID := make(map[uint]int64)
	var lastID uint
	for {
		var rows []struct {
			ID           uint  `gorm:"column:id"`
			LocalMtime   int64 `gorm:"column:local_mtime"`
			LocalMtimeNs int64 `gorm:"column:local_mtime_ns"`
		}
		if err := tx.Table("upload_tasks").
			Select("id, local_mtime, local_mtime_ns").
			Where("id > ? AND local_mtime > 0 AND local_mtime_ns > 0", lastID).
			Order("id ASC").
			Limit(v75MigrationBatchSize).
			Find(&rows).Error; err != nil {
			return fmt.Errorf("读取 upload_tasks 纳秒修改时间失败：%w", err)
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			lastID = row.ID
			nsTime := time.Unix(0, row.LocalMtimeNs).UTC()
			if nsTime.Unix()*v75UnixSecToMilliFactor != row.LocalMtime {
				continue
			}
			exactMs := nsTime.UnixMilli()
			if exactMs == row.LocalMtime {
				continue
			}
			if err := tx.Exec("UPDATE upload_tasks SET local_mtime = ? WHERE id = ?", exactMs, row.ID).Error; err != nil {
				return fmt.Errorf("恢复 upload_tasks #%d 亚秒 local_mtime 失败：%w", row.ID, err)
			}
			exactMsByTaskID[row.ID] = exactMs
		}
		if len(rows) < v75MigrationBatchSize {
			break
		}
	}

	if len(exactMsByTaskID) == 0 || !tx.Migrator().HasTable("upload_sessions") {
		return nil
	}
	for _, col := range []string{"upload_task_id", "file_size", "local_mtime", "local_signature", "file_sha1", "preid"} {
		if !tx.Migrator().HasColumn("upload_sessions", col) {
			return nil
		}
	}

	taskIDs := slices.Sorted(maps.Keys(exactMsByTaskID))
	for batch := range slices.Chunk(taskIDs, v75MigrationBatchSize) {
		var sessions []struct {
			ID             uint   `gorm:"column:id"`
			UploadTaskID   uint   `gorm:"column:upload_task_id"`
			FileSize       int64  `gorm:"column:file_size"`
			LocalMtime     int64  `gorm:"column:local_mtime"`
			LocalSignature string `gorm:"column:local_signature"`
			FileSha1       string `gorm:"column:file_sha1"`
			Preid          string `gorm:"column:preid"`
		}
		if err := tx.Table("upload_sessions").
			Select("id, upload_task_id, file_size, local_mtime, local_signature, file_sha1, preid").
			Where("upload_task_id IN ? AND local_mtime > 0", batch).
			Order("id ASC").
			Find(&sessions).Error; err != nil {
			return fmt.Errorf("读取关联 upload_sessions 失败：%w", err)
		}
		for _, sess := range sessions {
			exactMs, ok := exactMsByTaskID[sess.UploadTaskID]
			if !ok || sess.LocalMtime <= 0 {
				continue
			}
			if sess.LocalMtime != (exactMs/v75UnixSecToMilliFactor)*v75UnixSecToMilliFactor || exactMs == sess.LocalMtime {
				continue
			}
			oldMilliSig := fmt.Sprintf("%d:%d:%s:%s", sess.FileSize, sess.LocalMtime, sess.FileSha1, sess.Preid)
			if sess.LocalSignature != "" && sess.LocalSignature == oldMilliSig {
				nextSig := fmt.Sprintf("%d:%d:%s:%s", sess.FileSize, exactMs, sess.FileSha1, sess.Preid)
				if err := tx.Exec(
					"UPDATE upload_sessions SET local_mtime = ?, local_signature = ? WHERE id = ?",
					exactMs, nextSig, sess.ID,
				).Error; err != nil {
					return fmt.Errorf("恢复 upload_sessions #%d 亚秒 local_mtime 与 local_signature 失败：%w", sess.ID, err)
				}
			} else {
				if err := tx.Exec(
					"UPDATE upload_sessions SET local_mtime = ? WHERE id = ?",
					exactMs, sess.ID,
				).Error; err != nil {
					return fmt.Errorf("恢复 upload_sessions #%d 亚秒 local_mtime 失败：%w", sess.ID, err)
				}
			}
		}
	}
	return nil
}

func scaleTableUnixSecColumnsToMilli(tx *gorm.DB, tableName string, columns []string) error {
	if !tx.Migrator().HasTable(tableName) {
		return nil
	}
	activeCols := make([]string, 0, len(columns))
	for _, col := range columns {
		if tx.Migrator().HasColumn(tableName, col) {
			activeCols = append(activeCols, col)
		}
	}
	if len(activeCols) == 0 {
		return nil
	}

	whereParts := make([]string, 0, len(activeCols))
	args := make([]any, 0, len(activeCols)*2)
	for _, col := range activeCols {
		whereParts = append(whereParts, fmt.Sprintf(`("%[1]s" IS NOT NULL AND ("%[1]s" > ? OR "%[1]s" < ?))`, col))
		args = append(args, v75MaxSafeUnixSec, v75MinSafeUnixSec)
	}
	var overflowCount int64
	checkSQL := fmt.Sprintf(`SELECT COUNT(*) FROM "%s" WHERE %s`, tableName, strings.Join(whereParts, " OR "))
	if err := tx.Raw(checkSQL, args...).Scan(&overflowCount).Error; err != nil {
		return fmt.Errorf("校验表 %s 时间戳溢出范围失败：%w", tableName, err)
	}
	if overflowCount > 0 {
		for _, col := range activeCols {
			var colOverflow int64
			colSQL := fmt.Sprintf(`SELECT COUNT(*) FROM "%s" WHERE "%[2]s" IS NOT NULL AND ("%[2]s" > ? OR "%[2]s" < ?)`, tableName, col)
			if err := tx.Raw(colSQL, v75MaxSafeUnixSec, v75MinSafeUnixSec).Scan(&colOverflow).Error; err != nil {
				return fmt.Errorf("校验表 %s.%s 时间戳溢出范围失败：%w", tableName, col, err)
			}
			if colOverflow > 0 {
				return fmt.Errorf("表 %s.%s 存在 %d 条超出 int64 毫秒安全范围（%d 至 %d 秒）的时间戳，已中止升级",
					tableName, col, colOverflow, v75MinSafeUnixSec, v75MaxSafeUnixSec)
			}
		}
		return fmt.Errorf("表 %s 存在 %d 条超出 int64 毫秒安全范围的时间戳，已中止升级", tableName, overflowCount)
	}

	setParts := make([]string, 0, len(activeCols))
	nonZeroParts := make([]string, 0, len(activeCols))
	for _, col := range activeCols {
		setParts = append(setParts, fmt.Sprintf(`"%[1]s" = CASE WHEN "%[1]s" IS NULL OR "%[1]s" = 0 THEN "%[1]s" ELSE "%[1]s" * 1000 END`, col))
		nonZeroParts = append(nonZeroParts, fmt.Sprintf(`("%[1]s" IS NOT NULL AND "%[1]s" <> 0)`, col))
	}
	updateSQL := fmt.Sprintf(`UPDATE "%s" SET %s WHERE %s`,
		tableName, strings.Join(setParts, ", "), strings.Join(nonZeroParts, " OR "))
	if err := tx.Exec(updateSQL).Error; err != nil {
		return fmt.Errorf("升级表 %s 时间戳列为毫秒失败：%w", tableName, err)
	}
	return nil
}

func scaleTableDurationSecColumnToMilli(tx *gorm.DB, tableName, colName string) error {
	if !tx.Migrator().HasTable(tableName) || !tx.Migrator().HasColumn(tableName, colName) {
		return nil
	}
	var overflowCount int64
	checkSQL := fmt.Sprintf(`SELECT COUNT(*) FROM "%s" WHERE "%[2]s" IS NOT NULL AND ("%[2]s" > ? OR "%[2]s" < ?)`, tableName, colName)
	if err := tx.Raw(checkSQL, v75MaxSafeUnixSec, v75MinSafeUnixSec).Scan(&overflowCount).Error; err != nil {
		return fmt.Errorf("校验表 %s.%s 耗时溢出范围失败：%w", tableName, colName, err)
	}
	if overflowCount > 0 {
		return fmt.Errorf("表 %s.%s 存在 %d 条超出 int64 毫秒安全范围（%d 至 %d 秒）的耗时记录，已中止升级",
			tableName, colName, overflowCount, v75MinSafeUnixSec, v75MaxSafeUnixSec)
	}
	updateSQL := fmt.Sprintf(`UPDATE "%s" SET "%[2]s" = "%[2]s" * 1000 WHERE "%[2]s" IS NOT NULL AND "%[2]s" <> 0`, tableName, colName)
	if err := tx.Exec(updateSQL).Error; err != nil {
		return fmt.Errorf("升级表 %s.%s 耗时列为毫秒失败：%w", tableName, colName, err)
	}
	return nil
}

// upgradeV74EmbyEvidencesAndIdentities 使用 models.EmbyV74UpgradeContext 同步升级冻结删除证据、身份摘要与 Webhook 载荷。
func upgradeV74EmbyEvidencesAndIdentities(tx *gorm.DB, keyRewrites []mediaServerKeyRewrite) error {
	ctx := models.NewEmbyV74UpgradeContext()

	oldConfigKeyByKind := make(map[models.MediaServerType]string, len(keyRewrites))
	for _, rw := range keyRewrites {
		if rw.OldConfigKey != "" && rw.OldConfigKey != rw.NewConfigKey {
			oldConfigKeyByKind[rw.Kind] = rw.OldConfigKey
		}
	}

	// 1. 注册全部账号的旧（秒）-> 新（毫秒）account_identity 映射。
	oldAccIdentityByID := make(map[uint]string)
	newAccIdentityByID := make(map[uint]string)
	if tx.Migrator().HasTable("accounts") {
		var accounts []models.Account
		if err := tx.Session(&gorm.Session{SkipHooks: true}).Order("id ASC").Find(&accounts).Error; err != nil {
			return fmt.Errorf("读取 accounts 构建 Emby 身份升级上下文失败：%w", err)
		}
		for _, newAcc := range accounts {
			oldAcc := newAcc
			oldAcc.CreatedAt = newAcc.CreatedAt / v75UnixSecToMilliFactor
			ctx.RegisterAccount(oldAcc, newAcc)
			oldAccIdentityByID[newAcc.ID] = models.EmbyAccountIdentity(oldAcc)
			newAccIdentityByID[newAcc.ID] = models.EmbyAccountIdentity(newAcc)
		}
	}

	// 2. 注册全部同步目录的旧 -> 新 auto_root_identity 映射（调用 AfterFind 还原 115 RootLocalPath）。
	if tx.Migrator().HasTable("sync_paths") {
		var syncPaths []models.SyncPath
		if err := tx.Session(&gorm.Session{SkipHooks: true}).Order("id ASC").Find(&syncPaths).Error; err != nil {
			return fmt.Errorf("读取 sync_paths 构建 Emby 根目录升级上下文失败：%w", err)
		}
		for i := range syncPaths {
			newRoot := syncPaths[i]
			if err := newRoot.AfterFind(nil); err != nil {
				logMigrationWarn("解析 sync_paths #%d 根目录组件失败，回退默认路径计算：%v", newRoot.ID, err)
			}
			oldRoot := newRoot
			oldRoot.CreatedAt = newRoot.CreatedAt / v75UnixSecToMilliFactor
			ctx.RegisterSyncPath(oldRoot, newRoot, oldAccIdentityByID[newRoot.AccountId], newAccIdentityByID[newRoot.AccountId])
		}
	}

	// 3. 更新 sync_root_evidences.account_identity。
	if tx.Migrator().HasTable("sync_root_evidences") {
		var lastID uint
		for {
			var rows []struct {
				ID              uint   `gorm:"column:id"`
				AccountIdentity string `gorm:"column:account_identity"`
			}
			if err := tx.Table("sync_root_evidences").
				Select("id, account_identity").
				Where("id > ?", lastID).
				Order("id ASC").
				Limit(v75MigrationBatchSize).
				Find(&rows).Error; err != nil {
				return fmt.Errorf("读取 sync_root_evidences 升级账号身份失败：%w", err)
			}
			if len(rows) == 0 {
				break
			}
			for _, row := range rows {
				lastID = row.ID
				next := ctx.MapAccountIdentity(row.AccountIdentity)
				if next == row.AccountIdentity {
					continue
				}
				if err := tx.Exec("UPDATE sync_root_evidences SET account_identity = ? WHERE id = ?", next, row.ID).Error; err != nil {
					return fmt.Errorf("更新 sync_root_evidences #%d account_identity 失败：%w", row.ID, err)
				}
			}
			if len(rows) < v75MigrationBatchSize {
				break
			}
		}
	}

	// 4. 升级 media_server_item_evidences（先执行以收集 IdentityKeys / FileKeys / ScopeKeys / TargetKeys）。
	if tx.Migrator().HasTable("media_server_item_evidences") {
		var lastID uint
		for {
			var rows []models.EmbyItemEvidence
			if err := tx.Session(&gorm.Session{SkipHooks: true}).
				Where("id > ?", lastID).
				Order("id ASC").
				Limit(v75MigrationBatchSize).
				Find(&rows).Error; err != nil {
				return fmt.Errorf("读取 media_server_item_evidences 升级冻结证据失败：%w", err)
			}
			if len(rows) == 0 {
				break
			}
			for i := range rows {
				ev := &rows[i]
				lastID = ev.ID
				changed, err := ctx.UpgradeItemEvidencePayload(ev, oldConfigKeyByKind[ev.MediaServerType])
				if err != nil {
					return fmt.Errorf("升级 media_server_item_evidences #%d 冻结证据失败：%w", ev.ID, err)
				}
				if !changed {
					continue
				}
				if err := tx.Exec(
					`UPDATE media_server_item_evidences
					 SET identity_key = ?, evidence_key = ?, item_json = ?, sources_json = ?, files_json = ?, sidecars_json = ?
					 WHERE id = ?`,
					ev.IdentityKey, ev.EvidenceKey, ev.ItemJSON, ev.SourcesJSON, ev.FilesJSON, ev.SidecarsJSON, ev.ID,
				).Error; err != nil {
					return fmt.Errorf("写回 media_server_item_evidences #%d 冻结证据失败：%w", ev.ID, err)
				}
			}
			if len(rows) < v75MigrationBatchSize {
				break
			}
		}
	}

	// 5. 更新 media_server_item_states.identity_key。
	if tx.Migrator().HasTable("media_server_item_states") {
		var lastID uint
		for {
			var rows []struct {
				ID          uint   `gorm:"column:id"`
				IdentityKey string `gorm:"column:identity_key"`
			}
			if err := tx.Table("media_server_item_states").
				Select("id, identity_key").
				Where("id > ?", lastID).
				Order("id ASC").
				Limit(v75MigrationBatchSize).
				Find(&rows).Error; err != nil {
				return fmt.Errorf("读取 media_server_item_states 升级身份键失败：%w", err)
			}
			if len(rows) == 0 {
				break
			}
			for _, row := range rows {
				lastID = row.ID
				next := ctx.MapIdentityKey(row.IdentityKey)
				if next == row.IdentityKey {
					continue
				}
				if err := tx.Exec("UPDATE media_server_item_states SET identity_key = ? WHERE id = ?", next, row.ID).Error; err != nil {
					return fmt.Errorf("更新 media_server_item_states #%d identity_key 失败：%w", row.ID, err)
				}
			}
			if len(rows) < v75MigrationBatchSize {
				break
			}
		}
	}

	// 6. 升级 media_server_webhook_records 的 input_json / plan_json / observation_json。
	if tx.Migrator().HasTable("media_server_webhook_records") {
		var lastID uint
		for {
			var rows []struct {
				ID              uint                   `gorm:"column:id"`
				MediaServerType models.MediaServerType `gorm:"column:media_server_type"`
				ObservationJSON string                 `gorm:"column:observation_json"`
				InputJSON       string                 `gorm:"column:input_json"`
				PlanJSON        string                 `gorm:"column:plan_json"`
			}
			if err := tx.Table("media_server_webhook_records").
				Select("id, media_server_type, observation_json, input_json, plan_json").
				Where("id > ?", lastID).
				Order("id ASC").
				Limit(v75MigrationBatchSize).
				Find(&rows).Error; err != nil {
				return fmt.Errorf("读取 media_server_webhook_records 升级冻结载荷失败：%w", err)
			}
			if len(rows) == 0 {
				break
			}
			for _, row := range rows {
				lastID = row.ID
				oldCfgKey := oldConfigKeyByKind[row.MediaServerType]
				updates := make(map[string]any, 3)

				if nextInput, changed, err := ctx.UpgradeDeletionInputJSON(row.InputJSON, oldCfgKey); err != nil {
					return fmt.Errorf("升级 media_server_webhook_records #%d input_json 失败：%w", row.ID, err)
				} else if changed {
					updates["input_json"] = nextInput
				}
				if nextPlan, changed, err := ctx.UpgradeDeletionPlanJSON(row.PlanJSON, oldCfgKey); err != nil {
					return fmt.Errorf("升级 media_server_webhook_records #%d plan_json 失败：%w", row.ID, err)
				} else if changed {
					updates["plan_json"] = nextPlan
				}
				if nextObs, changed, err := ctx.UpgradeObservationJSON(row.ObservationJSON); err != nil {
					return fmt.Errorf("升级 media_server_webhook_records #%d observation_json 失败：%w", row.ID, err)
				} else if changed {
					updates["observation_json"] = nextObs
				}
				if len(updates) == 0 {
					continue
				}
				if err := tx.Table("media_server_webhook_records").Where("id = ?", row.ID).Updates(updates).Error; err != nil {
					return fmt.Errorf("写回 media_server_webhook_records #%d 冻结载荷失败：%w", row.ID, err)
				}
			}
			if len(rows) < v75MigrationBatchSize {
				break
			}
		}
	}

	// 7. 升级 media_server_webhook_targets 的 target_key 与 target_json。
	if tx.Migrator().HasTable("media_server_webhook_targets") {
		var lastID uint
		for {
			var rows []struct {
				ID         uint   `gorm:"column:id"`
				TargetKey  string `gorm:"column:target_key"`
				TargetJSON string `gorm:"column:target_json"`
			}
			if err := tx.Table("media_server_webhook_targets").
				Select("id, target_key, target_json").
				Where("id > ?", lastID).
				Order("id ASC").
				Limit(v75MigrationBatchSize).
				Find(&rows).Error; err != nil {
				return fmt.Errorf("读取 media_server_webhook_targets 升级目标载荷失败：%w", err)
			}
			if len(rows) == 0 {
				break
			}
			for _, row := range rows {
				lastID = row.ID
				nextJSON, nextKey, changed, err := ctx.UpgradeWebhookTargetJSON(row.TargetJSON, row.TargetKey)
				if err != nil {
					return fmt.Errorf("升级 media_server_webhook_targets #%d 目标载荷失败：%w", row.ID, err)
				}
				if !changed {
					continue
				}
				if err := tx.Exec(
					"UPDATE media_server_webhook_targets SET target_key = ?, target_json = ? WHERE id = ?",
					nextKey, nextJSON, row.ID,
				).Error; err != nil {
					return fmt.Errorf("写回 media_server_webhook_targets #%d 目标载荷失败：%w", row.ID, err)
				}
			}
			if len(rows) < v75MigrationBatchSize {
				break
			}
		}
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
		tokenExpiresAt, err := toStrictInt64("account", "token_expiries_time", old["token_expiries_time"])
		if err != nil {
			return err
		}
		dst["custom_app_name"] = toString(old["app_id_name"])
		dst["access_token"] = toString(old["token"])
		dst["token_expires_at"] = tokenExpiresAt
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
		rawDuration, _ := firstExistingValue(old, "backup_duration", "duration_seconds")
		durationMs, err := scaleLegacyDurationSecToMilli("backup_record", "backup_duration", rawDuration)
		if err != nil {
			return err
		}
		dst["duration_ms"] = durationMs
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
		if rawDelay, ok := firstExistingValue(old, "openlist_retry_delay", "openlist_retry_delay_seconds"); ok {
			dst["openlist_retry_delay_seconds"] = toInt64(rawDelay)
		} else {
			dst["openlist_retry_delay_seconds"] = int64(60)
		}
		dst["outbound_proxy_url"] = toString(old["http_proxy"])
		dst["local_proxy_enabled"] = toInt64(old["local_proxy"])
		dst["cron_expression"] = toString(old["cron"])
		rawMinVideo, _ := firstExistingValue(old, "min_video_size", "min_video_size_mb")
		minVideoBytes, err := convertLegacySettingsMinVideoSizeToBytes(rawMinVideo)
		if err != nil {
			return err
		}
		dst["min_video_size_bytes"] = minVideoBytes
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
		dst["log_max_size_bytes"] = resolveLegacyLogMaxSizeBytes(old, inputs)
		dst["log_max_backups"] = b.LogMaxBackups
		dst["log_max_age_days"] = b.LogMaxAgeDays
		dst["trusted_origins_json"] = b.TrustedOriginsJSON
		dst["trusted_proxies_json"] = b.TrustedProxiesJSON
		dst["auto_check_update"] = b.AutoCheckUpdate
		dst["auto_update"] = b.AutoUpdate
		dst["update_check_cron"] = b.UpdateCheckCron
		resolvedTimeout, maxInterval, maxAttempts := models.ResolveLegacyV74RapidWaitSettings(
			int(toInt64(old["upload_rapid_wait_enabled"])),
			int(toInt64(old["upload_rapid_wait_interval_seconds"])),
			int(toInt64(old["upload_rapid_wait_timeout_seconds"])),
		)
		dst["upload_rapid_wait_timeout_seconds"] = int64(resolvedTimeout)
		dst["upload_rapid_wait_max_interval_seconds"] = int64(maxInterval)
		dst["upload_rapid_wait_max_attempts"] = int64(maxAttempts)
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "syncs", "syncs", &models.Sync{}, func(old map[string]any, dst map[string]any) error {
		finishedAt, err := toStrictInt64("syncs", "finish_at", old["finish_at"])
		if err != nil {
			return err
		}
		remoteScanStartedAt, err := toStrictInt64("syncs", "net_file_start_at", old["net_file_start_at"])
		if err != nil {
			return err
		}
		remoteScanFinishedAt, err := toStrictInt64("syncs", "net_file_finish_at", old["net_file_finish_at"])
		if err != nil {
			return err
		}
		localDiffStartedAt, err := toStrictInt64("syncs", "local_file_start_at", old["local_file_start_at"])
		if err != nil {
			return err
		}
		localDiffFinishedAt, err := toStrictInt64("syncs", "local_file_finish_at", old["local_file_finish_at"])
		if err != nil {
			return err
		}
		dst["total_files"] = toInt64(old["total"])
		dst["finished_at"] = finishedAt
		dst["new_strm_count"] = toInt64(old["new_strm"])
		dst["new_meta_count"] = toInt64(old["new_meta"])
		dst["new_upload_count"] = toInt64(old["new_upload"])
		dst["remote_scan_started_at"] = remoteScanStartedAt
		dst["remote_scan_finished_at"] = remoteScanFinishedAt
		dst["local_diff_started_at"] = localDiffStartedAt
		dst["local_diff_finished_at"] = localDiffFinishedAt
		dst["remote_root_id"] = toString(old["base_cid"])
		dst["failure_reason"] = toString(old["fail_reason"])
		rawScanResult, err := nullableRawString(old["scan_result"])
		if err != nil {
			return fmt.Errorf("读取 syncs #%d scan_result 失败：%w", toUint(old["id"]), err)
		}
		summaryJSON, failuresJSON, err := models.SplitLegacySyncScanResultJSON(rawScanResult)
		if err != nil {
			return fmt.Errorf("拆分 syncs #%d scan_result 失败：%w", toUint(old["id"]), err)
		}
		if summaryJSON != nil {
			dst["scan_summary_json"] = *summaryJSON
		} else {
			dst["scan_summary_json"] = nil
		}
		if failuresJSON != nil {
			dst["scan_failures_json"] = *failuresJSON
		} else {
			dst["scan_failures_json"] = nil
		}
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
		rawMinVideo, _ := firstExistingValue(old, "min_video_size", "min_video_size_mb")
		minVideoBytes, err := convertLegacySyncPathMinVideoSizeToBytes(rawMinVideo)
		if err != nil {
			return err
		}
		dst["min_video_size_bytes"] = minVideoBytes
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
		modifiedAt, err := toStrictInt64("sync_files", "m_time", old["m_time"])
		if err != nil {
			return err
		}

		dst["modified_at"] = modifiedAt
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
		var minVideoBytes any
		if rawMinVideo, exists := old["min_video_size_mb"]; exists && rawMinVideo != nil {
			converted, err := convertLegacyNullableMiBToBytes("directory_upload_rules", "min_video_size_mb", rawMinVideo)
			if err != nil {
				return err
			}
			minVideoBytes = converted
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
		dst["min_video_size_bytes"] = minVideoBytes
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
		rawMinVideo, _ := firstExistingValue(old, "min_video_file_size", "min_video_size_mb")
		minVideoBytes, err := convertLegacyNonNegativeMiBToBytes("scrape_paths", "min_video_file_size", rawMinVideo)
		if err != nil {
			return err
		}
		lastCronRunAt, err := parseLegacyTimestampToUnixMilli("scrape_paths", "last_cron_run", old["last_cron_run"])
		if err != nil {
			return err
		}
		nextCronRunAt, err := parseLegacyTimestampToUnixMilli("scrape_paths", "next_cron_run", old["next_cron_run"])
		if err != nil {
			return err
		}
		dst["delete_keywords_json"] = toString(old["deleted_keyword"])
		dst["video_exts_json"] = toString(old["video_ext"])
		dst["min_video_size_bytes"] = minVideoBytes
		dst["category_enabled"] = toBool(old["enable_category"])
		dst["ai_mode"] = toString(old["enable_ai"])
		dst["fanart_tv_enabled"] = toBool(old["enable_fanart_tv"])
		dst["cron_enabled"] = resolveLegacyScrapePathCronEnabled(old)
		dst["last_cron_run_at"] = lastCronRunAt
		dst["next_cron_run_at"] = nextCronRunAt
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
		scannedAt, err := toStrictInt64("scrape_media_files", "scan_time", old["scan_time"])
		if err != nil {
			return err
		}
		scrapedAt, err := toStrictInt64("scrape_media_files", "scrape_time", old["scrape_time"])
		if err != nil {
			return err
		}
		renamedAt, err := toStrictInt64("scrape_media_files", "rename_time", old["rename_time"])
		if err != nil {
			return err
		}
		reScrapedAt, err := toStrictInt64("scrape_media_files", "re_scrape_time", old["re_scrape_time"])
		if err != nil {
			return err
		}
		dst["subtitle_files_json"] = toString(old["subtitle_file_json"])
		dst["category_enabled"] = toBool(old["enable_category"])
		dst["video_file_name"] = toString(old["video_filename"])
		dst["failure_reason"] = toString(old["failed_reason"])
		dst["scanned_at"] = scannedAt
		dst["scraped_at"] = scrapedAt
		dst["renamed_at"] = renamedAt
		dst["re_scraped_at"] = reScrapedAt
		dst["re_scrape_needed"] = toBool(old["is_re_scrape"])
		dst["tv_renamed"] = toBool(old["tv_is_rename"])
		dst["season_renamed"] = toBool(old["season_is_rename"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "media", "media", &models.Media{}, func(old map[string]any, dst map[string]any) error {
		dst["origin_countries_json"] = toString(old["original_country_json"])
		if rawRuntime, ok := firstExistingValue(old, "runtime", "runtime_minutes"); ok {
			dst["runtime_minutes"] = toInt64(rawRuntime)
		}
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
		requestedAt, err := toStrictInt64("request_stats", "request_time", old["request_time"])
		if err != nil {
			return err
		}
		dst["requested_at"] = requestedAt
		dst["duration_ms"] = toInt64(old["duration"])
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "emby_media_items", "media_server_items", &models.EmbyMediaItem{}, func(old map[string]any, dst map[string]any) error {
		if dst["media_server_type"] == nil || toString(dst["media_server_type"]) == "" {
			dst["media_server_type"] = string(models.MediaServerEmby)
		}
		itemCreatedAt, err := toStrictInt64("emby_media_items", "date_created_time", old["date_created_time"])
		if err != nil {
			return err
		}
		itemModifiedAt, err := toStrictInt64("emby_media_items", "date_modified_time", old["date_modified_time"])
		if err != nil {
			return err
		}
		dst["item_created_at"] = itemCreatedAt
		dst["item_modified_at"] = itemModifiedAt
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
		startedAt, err := toStrictInt64("db_download_tasks", "start_time", old["start_time"])
		if err != nil {
			return err
		}
		endedAt, err := toStrictInt64("db_download_tasks", "end_time", old["end_time"])
		if err != nil {
			return err
		}
		lastRetriedAt, err := toStrictInt64("db_download_tasks", "last_retry_time", old["last_retry_time"])
		if err != nil {
			return err
		}
		dst["media_server_item_id"] = toString(old["emby_item_id"])
		dst["file_size"] = toInt64(old["size"])
		dst["started_at"] = startedAt
		dst["ended_at"] = endedAt
		dst["error_message"] = toString(old["error"])
		dst["last_retried_at"] = lastRetriedAt
		return nil
	}); err != nil {
		return err
	}

	uploadTaskRuleByID := make(map[uint]uint)
	if err := rebuildSQLiteTable(tx, "db_upload_tasks", "upload_tasks", &models.DbUploadTask{}, func(old map[string]any, dst map[string]any) error {
		startedAt, err := toStrictInt64("db_upload_tasks", "start_time", old["start_time"])
		if err != nil {
			return err
		}
		endedAt, err := toStrictInt64("db_upload_tasks", "end_time", old["end_time"])
		if err != nil {
			return err
		}
		lastRetriedAt, err := toStrictInt64("db_upload_tasks", "last_retry_time", old["last_retry_time"])
		if err != nil {
			return err
		}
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
		dst["remote_task_id"] = ""
		dst["error_message"] = toString(old["error"])
		dst["started_at"] = startedAt
		dst["ended_at"] = endedAt
		dst["last_retried_at"] = lastRetriedAt
		return nil
	}); err != nil {
		return err
	}

	if err := rebuildSQLiteTable(tx, "strm_generation_tasks", "strm_generation_tasks", &models.StrmGenerationTask{}, func(old map[string]any, dst map[string]any) error {
		lastRetriedAt, err := toStrictInt64("strm_generation_tasks", "last_retry_time", old["last_retry_time"])
		if err != nil {
			return err
		}
		dst["local_target_dir"] = ""
		dst["refresh_media_servers"] = toBool(old["refresh_emby"])
		dst["remote_paths_json"] = toString(old["remote_paths_str"])
		refreshTargets := toString(old["refresh_targets_str"])
		if refreshTargets == "" {
			refreshTargets = "[]"
		}
		dst["refresh_targets_json"] = refreshTargets
		dst["last_retried_at"] = lastRetriedAt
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

	// 4. 全部 7 张 notification_* 表（时间戳统一转为 int64 UTC Unix 毫秒，server_chan sckey -> sc_key）。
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
			createdAtMs, err := parseLegacyTimestampToUnixMilli(tableName, "created_at", old["created_at"])
			if err != nil {
				return err
			}
			updatedAtMs, err := parseLegacyTimestampToUnixMilli(tableName, "updated_at", old["updated_at"])
			if err != nil {
				return err
			}
			dst["created_at"] = createdAtMs
			dst["updated_at"] = updatedAtMs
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

	// 5. 重建 migrator 表（列 version_code -> schema_version，created_at 由公共收尾统一切毫秒）。
	if err := rebuildSQLiteTable(tx, "migrator", "migrator", &models.Migrator{}, func(old map[string]any, dst map[string]any) error {
		dst["schema_version"] = models.MaxVersionCode
		return nil
	}); err != nil {
		return err
	}

	// 6. 执行双引擎共享收尾升级：upload_sessions 签名、45 表 142 列时间戳毫秒化、配置键重写、Emby 冻结证据与身份升级、兜底通知及 migrator 版本推进。
	if err := runV75SharedPostSchemaUpgrade(tx, phase1.rescue, keyRewrites); err != nil {
		return err
	}

	// 8. 补齐全部 54 张表定义与全部 v75 索引（含派生索引与 2 列 idx_sync_files_directory_name）。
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
		query := fmt.Sprintf(`SELECT _rowid_ AS __qms_rowid__, * FROM "%s" WHERE _rowid_ > ? ORDER BY _rowid_ ASC LIMIT %d`, oldTable, v75MigrationBatchSize)
		batch, err := scanRawRowsToMaps(tx, query, lastRowID)
		if err != nil {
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
		if err := pgRenameColumnsIfExist(tx, "backup_records", [][2]string{
			{"backup_duration", "duration_ms"},
			{"duration_seconds", "duration_ms"},
		}); err != nil {
			return err
		}
		if err := scaleTableDurationSecColumnToMilli(tx, "backup_records", "duration_ms"); err != nil {
			return err
		}
		if err := pgDropColumnsIfExist(tx, "backup_records",
			"task_id", "is_compressed", "compressed", "database_size", "compression_ratio",
		); err != nil {
			return err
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
		hasOldLogMaxSizeMB := tx.Migrator().HasColumn("settings", "log_max_size_mb")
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
			{"openlist_retry_delay", "openlist_retry_delay_seconds"},
			{"http_proxy", "outbound_proxy_url"},
			{"local_proxy", "local_proxy_enabled"},
			{"cron", "cron_expression"},
			{"min_video_size", "min_video_size_bytes"},
			{"min_video_size_mb", "min_video_size_bytes"},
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
			"UploadRapidWaitEnabled", "UploadRapidWaitTimeoutSeconds", "UploadRapidWaitIntervalSeconds",
			"UploadRapidWaitMaxIntervalSeconds", "UploadRapidWaitMaxAttempts",
			"LogLevel", "LogMaxSizeBytes", "LogMaxBackups", "LogMaxAgeDays",
			"TrustedOriginsJSON", "TrustedProxiesJSON",
			"AutoCheckUpdate", "AutoUpdate", "UpdateCheckCron",
		} {
			if !tx.Migrator().HasColumn(&models.Settings{}, field) {
				if err := tx.Migrator().AddColumn(&models.Settings{}, field); err != nil {
					return fmt.Errorf("添加 settings.%s 失败：%w", field, err)
				}
			}
		}
		if tx.Migrator().HasColumn("settings", "upload_rapid_wait_timeout_seconds") {
			if err := tx.Exec(fmt.Sprintf(
				`ALTER TABLE settings ALTER COLUMN upload_rapid_wait_timeout_seconds SET DEFAULT %d`,
				models.DefaultUploadRapidWaitTimeoutSeconds,
			)).Error; err != nil {
				return fmt.Errorf("更新 settings.upload_rapid_wait_timeout_seconds 默认值失败：%w", err)
			}
		}
		if tx.Migrator().HasColumn("settings", "min_video_size_bytes") {
			var overflowCount int64
			if err := tx.Raw(
				`SELECT COUNT(*) FROM settings WHERE min_video_size_bytes IS NOT NULL AND min_video_size_bytes <> 104857600 AND min_video_size_bytes > ?`,
				v75MaxSafeMiB,
			).Scan(&overflowCount).Error; err != nil {
				return fmt.Errorf("校验 settings.min_video_size_bytes 溢出范围失败：%w", err)
			}
			if overflowCount > 0 {
				return fmt.Errorf("表 settings.min_video_size_bytes 存在 %d 条超出 int64 字节安全范围（上限 %d MiB）的阈值，已中止升级",
					overflowCount, v75MaxSafeMiB)
			}
			if err := tx.Exec(`
				UPDATE settings SET min_video_size_bytes = CASE
					WHEN min_video_size_bytes IS NULL OR min_video_size_bytes <= 0 THEN 0
					WHEN min_video_size_bytes = 104857600 THEN 104857600
					ELSE min_video_size_bytes * 1048576
				END`).Error; err != nil {
				return fmt.Errorf("转换 settings.min_video_size_bytes 为字节失败：%w", err)
			}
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
			"log_max_size_bytes":   b.LogMaxSizeBytes,
			"log_max_backups":      b.LogMaxBackups,
			"log_max_age_days":     b.LogMaxAgeDays,
			"trusted_origins_json": b.TrustedOriginsJSON,
			"trusted_proxies_json": b.TrustedProxiesJSON,
			"auto_check_update":    b.AutoCheckUpdate,
			"auto_update":          b.AutoUpdate,
			"update_check_cron":    b.UpdateCheckCron,
		}).Error; err != nil {
			return fmt.Errorf("回填 settings 新增配置列失败：%w", err)
		}
		if err := tx.Exec(`
			UPDATE settings SET
				upload_rapid_wait_timeout_seconds = CASE
					WHEN COALESCE(upload_rapid_wait_enabled, 0) = 0 AND COALESCE(upload_rapid_wait_timeout_seconds, 0) = 0 THEN ?
					ELSE COALESCE(upload_rapid_wait_timeout_seconds, 0)
				END,
				upload_rapid_wait_max_interval_seconds = CASE
					WHEN COALESCE(upload_rapid_wait_interval_seconds, 0) > ? THEN 0
					ELSE ?
				END,
				upload_rapid_wait_max_attempts = CASE
					WHEN COALESCE(upload_rapid_wait_enabled, 0) <> 0 AND COALESCE(upload_rapid_wait_timeout_seconds, 0) = 0 THEN 0
					ELSE ?
				END`,
			models.DefaultUploadRapidWaitTimeoutSeconds,
			models.DefaultUploadRapidWaitMaxIntervalSeconds,
			models.DefaultUploadRapidWaitMaxIntervalSeconds,
			models.DefaultUploadRapidWaitMaxAttempts,
		).Error; err != nil {
			return fmt.Errorf("回填 settings 秒传等待默认配置失败：%w", err)
		}
		if hasOldLogMaxSizeMB {
			if !inputs.legacyCfg.HasMaxSizeMB {
				var rows []map[string]any
				if err := tx.Raw("SELECT id, log_max_size_mb FROM settings ORDER BY id ASC").Scan(&rows).Error; err != nil {
					return fmt.Errorf("读取旧 settings.log_max_size_mb 失败：%w", err)
				}
				for _, row := range rows {
					id := toUint(row["id"])
					if err := tx.Exec("UPDATE settings SET log_max_size_bytes = ? WHERE id = ?", resolveLegacyLogMaxSizeBytes(row, inputs), id).Error; err != nil {
						return fmt.Errorf("转换 settings #%d log_max_size_bytes 失败：%w", id, err)
					}
				}
			}
			if err := pgDropColumnsIfExist(tx, "settings", "log_max_size_mb"); err != nil {
				return err
			}
		}
	}

	// syncs
	if tx.Migrator().HasTable("syncs") {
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
		if err := tx.Exec(`ALTER TABLE "syncs" ADD COLUMN IF NOT EXISTS scan_summary_json text`).Error; err != nil {
			return fmt.Errorf("添加 syncs.scan_summary_json 列失败：%w", err)
		}
		if err := tx.Exec(`ALTER TABLE "syncs" ADD COLUMN IF NOT EXISTS scan_failures_json text`).Error; err != nil {
			return fmt.Errorf("添加 syncs.scan_failures_json 列失败：%w", err)
		}
		if tx.Migrator().HasColumn("syncs", "scan_result") {
			var lastID uint
			for {
				var rows []struct {
					ID         uint    `gorm:"column:id"`
					ScanResult *string `gorm:"column:scan_result"`
				}
				if err := tx.Table("syncs").
					Select("id, scan_result").
					Where("id > ? AND scan_result IS NOT NULL", lastID).
					Order("id ASC").
					Limit(v75MigrationBatchSize).
					Find(&rows).Error; err != nil {
					return fmt.Errorf("读取旧 syncs.scan_result 失败：%w", err)
				}
				if len(rows) == 0 {
					break
				}
				for _, row := range rows {
					lastID = row.ID
					summaryJSON, failuresJSON, err := models.SplitLegacySyncScanResultJSON(row.ScanResult)
					if err != nil {
						return fmt.Errorf("拆分 syncs #%d scan_result 失败：%w", row.ID, err)
					}
					var summaryVal, failuresVal any
					if summaryJSON != nil {
						summaryVal = *summaryJSON
					}
					if failuresJSON != nil {
						failuresVal = *failuresJSON
					}
					if summaryVal == nil && failuresVal == nil {
						continue
					}
					if err := tx.Exec(
						`UPDATE "syncs" SET scan_summary_json = ?, scan_failures_json = ? WHERE id = ?`,
						summaryVal, failuresVal, row.ID,
					).Error; err != nil {
						return fmt.Errorf("回填 syncs #%d 扫描结果拆列失败：%w", row.ID, err)
					}
				}
				if len(rows) < v75MigrationBatchSize {
					break
				}
			}
			if err := pgDropColumnsIfExist(tx, "syncs", "scan_result"); err != nil {
				return err
			}
		}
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
			{"min_video_size", "min_video_size_bytes"},
			{"min_video_size_mb", "min_video_size_bytes"},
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
		if tx.Migrator().HasColumn("sync_paths", "min_video_size_bytes") {
			var overflowCount int64
			if err := tx.Raw(
				`SELECT COUNT(*) FROM sync_paths WHERE min_video_size_bytes IS NOT NULL AND min_video_size_bytes > ?`,
				v75MaxSafeMiB,
			).Scan(&overflowCount).Error; err != nil {
				return fmt.Errorf("校验 sync_paths.min_video_size_bytes 溢出范围失败：%w", err)
			}
			if overflowCount > 0 {
				return fmt.Errorf("表 sync_paths.min_video_size_bytes 存在 %d 条超出 int64 字节安全范围（上限 %d MiB）的阈值，已中止升级",
					overflowCount, v75MaxSafeMiB)
			}
			if err := tx.Exec(`
				UPDATE sync_paths SET min_video_size_bytes = CASE
					WHEN min_video_size_bytes IS NULL THEN 0
					WHEN min_video_size_bytes < 0 THEN -1
					ELSE min_video_size_bytes * 1048576
				END`).Error; err != nil {
				return fmt.Errorf("转换 sync_paths.min_video_size_bytes 为字节失败：%w", err)
			}
			if err := tx.Exec(`ALTER TABLE sync_paths ALTER COLUMN min_video_size_bytes SET DEFAULT -1`).Error; err != nil {
				return err
			}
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
		if err := pgDropColumnsIfExist(tx, "directory_upload_rules",
			"stability_seconds", "stability_check_interval_seconds", "stability_required_count", "rescan_interval_seconds",
		); err != nil {
			return err
		}
		hasOldMinVideoSizeMB := tx.Migrator().HasColumn("directory_upload_rules", "min_video_size_mb")
		for _, field := range []string{
			"Name", "SourceType", "StrmEnabled", "LocalStrmPath", "CustomStrmConfig",
			"StrmBaseURL", "StrmUrlPathMode", "VideoExtsJSON", "MetaExtsJSON",
			"ExcludeNamesJSON", "ExcludeNameRegexesJSON", "MinVideoSizeBytes", "RefreshMediaServers",
		} {
			if !tx.Migrator().HasColumn(&models.DirectoryUploadRule{}, field) {
				if err := tx.Migrator().AddColumn(&models.DirectoryUploadRule{}, field); err != nil {
					return fmt.Errorf("添加 directory_upload_rules.%s 失败：%w", field, err)
				}
			}
		}
		selectSQL := "SELECT id, sync_path_id, enabled, monitor_path FROM directory_upload_rules ORDER BY id ASC"
		if hasOldMinVideoSizeMB {
			selectSQL = "SELECT id, sync_path_id, enabled, monitor_path, min_video_size_mb FROM directory_upload_rules ORDER BY id ASC"
		}
		var rows []map[string]any
		if err := tx.Raw(selectSQL).Scan(&rows).Error; err != nil {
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
			var minVideoBytes any
			if hasOldMinVideoSizeMB {
				converted, err := convertLegacyNullableMiBToBytes("directory_upload_rules", "min_video_size_mb", row["min_video_size_mb"])
				if err != nil {
					return err
				}
				minVideoBytes = converted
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
				"min_video_size_bytes":      minVideoBytes,
				"refresh_media_servers":     true,
			}).Error; err != nil {
				return fmt.Errorf("更新目录监控规则 #%d 解耦字段失败：%w", ruleID, err)
			}
		}
		if hasOldMinVideoSizeMB {
			if err := pgDropColumnsIfExist(tx, "directory_upload_rules", "min_video_size_mb"); err != nil {
				return err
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
			{"min_video_file_size", "min_video_size_bytes"},
			{"min_video_size_mb", "min_video_size_bytes"},
			{"enable_category", "category_enabled"},
			{"enable_ai", "ai_mode"},
			{"enable_fanart_tv", "fanart_tv_enabled"},
		}); err != nil {
			return err
		}
		if tx.Migrator().HasColumn("scrape_paths", "min_video_size_bytes") {
			var overflowCount int64
			if err := tx.Raw(
				`SELECT COUNT(*) FROM scrape_paths WHERE min_video_size_bytes IS NOT NULL AND min_video_size_bytes > ?`,
				v75MaxSafeMiB,
			).Scan(&overflowCount).Error; err != nil {
				return fmt.Errorf("校验 scrape_paths.min_video_size_bytes 溢出范围失败：%w", err)
			}
			if overflowCount > 0 {
				return fmt.Errorf("表 scrape_paths.min_video_size_bytes 存在 %d 条超出 int64 字节安全范围（上限 %d MiB）的阈值，已中止升级",
					overflowCount, v75MaxSafeMiB)
			}
			if err := tx.Exec(`
				UPDATE scrape_paths SET min_video_size_bytes = CASE
					WHEN min_video_size_bytes IS NULL OR min_video_size_bytes <= 0 THEN 0
					ELSE min_video_size_bytes * 1048576
				END`).Error; err != nil {
				return fmt.Errorf("转换 scrape_paths.min_video_size_bytes 为字节失败：%w", err)
			}
			if err := tx.Exec(`ALTER TABLE scrape_paths ALTER COLUMN min_video_size_bytes SET DEFAULT 0`).Error; err != nil {
				return err
			}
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
			lastAt, err := parseLegacyTimestampToUnixMilli("scrape_paths", "last_cron_run", row["last_cron_run"])
			if err != nil {
				return err
			}
			nextAt, err := parseLegacyTimestampToUnixMilli("scrape_paths", "next_cron_run", row["next_cron_run"])
			if err != nil {
				return err
			}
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
		{"runtime", "runtime_minutes"},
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
		if !tx.Migrator().HasColumn(&models.DbUploadTask{}, "RemoteTaskId") {
			if err := tx.Migrator().AddColumn(&models.DbUploadTask{}, "RemoteTaskId"); err != nil {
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

	// notification_* 全部 7 张表：sckey -> sc_key + created_at/updated_at -> bigint UTC Unix 毫秒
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
		if err := pgConvertTimestampColumnsToUnixMilli(tx, tableName); err != nil {
			return err
		}
	}

	// Step 4: 先清理变更表上的旧非约束索引，避免全表毫秒时间戳更新与目标键更新触发无谓索引维护。
	if err := pgDropOldNonConstraintIndexes(tx); err != nil {
		return err
	}

	// Step 5: 执行双引擎共享收尾升级：upload_sessions 签名、45 表 142 列时间戳毫秒化、配置键重写、Emby 冻结证据与身份升级、兜底通知及 migrator 版本推进。
	if err := runV75SharedPostSchemaUpgrade(tx, phase1.rescue, keyRewrites); err != nil {
		return err
	}

	// Step 6: 按 v75 模型与派生索引规则重建全部索引并修复主键序列。
	if err := tx.AutoMigrate(models.AllTables...); err != nil {
		return fmt.Errorf("补齐 PostgreSQL v75 表结构与索引失败：%w", err)
	}
	if err := ensureV75RuntimeIndexes(tx); err != nil {
		return err
	}
	if err := RepairSequencesTx(tx, models.AllTables); err != nil {
		return err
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

func pgConvertTimestampColumnsToUnixMilli(tx *gorm.DB, tableName string) error {
	if !tx.Migrator().HasTable(tableName) {
		return nil
	}
	if !tx.Migrator().HasColumn(tableName, "created_at") && !tx.Migrator().HasColumn(tableName, "updated_at") {
		return nil
	}
	// 若旧表已是 bigint（如旧整数秒测试夹具），直接校验范围后原地 * 1000；非 bigint（timestamp/text/int4）走临时 bigint 列精确转换。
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
	lowerType := strings.ToLower(strings.TrimSpace(colType))
	if lowerType == "bigint" || lowerType == "int8" {
		return scaleTableUnixSecColumnsToMilli(tx, tableName, []string{"created_at", "updated_at"})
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
			createdMs, err := parseLegacyTimestampToUnixMilli(tableName, "created_at", row["created_at"])
			if err != nil {
				return err
			}
			updatedMs, err := parseLegacyTimestampToUnixMilli(tableName, "updated_at", row["updated_at"])
			if err != nil {
				return err
			}
			if err := tx.Table(tableName).Where("id = ?", id).Updates(map[string]any{
				"created_at__v75": createdMs,
				"updated_at__v75": updatedMs,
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

func scanRawRowsToMaps(tx *gorm.DB, query string, args ...any) ([]map[string]any, error) {
	rows, err := tx.Raw(query, args...).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	colNames, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	result := make([]map[string]any, 0)
	for rows.Next() {
		vals := make([]any, len(colNames))
		ptrs := make([]any, len(colNames))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(colNames))
		for i, name := range colNames {
			if rawBytes, ok := vals[i].([]byte); ok {
				row[name] = slices.Clone(rawBytes)
			} else {
				row[name] = vals[i]
			}
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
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

func nullableRawString(v any) (*string, error) {
	switch val := v.(type) {
	case nil:
		return nil, nil
	case string:
		return &val, nil
	case []byte:
		s := string(val)
		return &s, nil
	default:
		return nil, fmt.Errorf("不支持的文本列类型：%T", v)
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

func firstExistingValue(row map[string]any, keys ...string) (any, bool) {
	for _, key := range keys {
		if val, exists := row[key]; exists {
			return val, true
		}
	}
	return nil, false
}

func toStrictInt64(tableName, colName string, v any) (int64, error) {
	switch val := v.(type) {
	case nil:
		return 0, nil
	case int64:
		return val, nil
	case int:
		return int64(val), nil
	case int32:
		return int64(val), nil
	case int16:
		return int64(val), nil
	case int8:
		return int64(val), nil
	case uint64:
		if val > math.MaxInt64 {
			return 0, fmt.Errorf("表 %s.%s 数值 %d 超出 int64 上限，已中止升级", tableName, colName, val)
		}
		return int64(val), nil
	case uint:
		if uint64(val) > math.MaxInt64 {
			return 0, fmt.Errorf("表 %s.%s 数值 %d 超出 int64 上限，已中止升级", tableName, colName, val)
		}
		return int64(val), nil
	case uint32:
		return int64(val), nil
	case uint16:
		return int64(val), nil
	case uint8:
		return int64(val), nil
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) || val >= float64(math.MaxInt64) || val < float64(math.MinInt64) {
			return 0, fmt.Errorf("表 %s.%s 浮点数值 %v 超出 int64 范围，已中止升级", tableName, colName, val)
		}
		return int64(val), nil
	case float32:
		f := float64(val)
		if math.IsNaN(f) || math.IsInf(f, 0) || f >= float64(math.MaxInt64) || f < float64(math.MinInt64) {
			return 0, fmt.Errorf("表 %s.%s 浮点数值 %v 超出 int64 范围，已中止升级", tableName, colName, val)
		}
		return int64(val), nil
	case bool:
		if val {
			return 1, nil
		}
		return 0, nil
	case string:
		s := strings.TrimSpace(val)
		if s == "" {
			return 0, nil
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("表 %s.%s 无法解析整数值 %q：%w", tableName, colName, val, err)
		}
		return n, nil
	case []byte:
		s := strings.TrimSpace(string(val))
		if s == "" {
			return 0, nil
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("表 %s.%s 无法解析整数值 %q：%w", tableName, colName, s, err)
		}
		return n, nil
	default:
		return 0, fmt.Errorf("表 %s.%s 存在不受支持的整数类型 %T，已中止升级", tableName, colName, v)
	}
}

func scaleLegacyUnixSecToMilli(tableName, colName string, sec int64) (int64, error) {
	if sec == 0 {
		return 0, nil
	}
	ms, ok := helpers.SafeMultiplyInt64(sec, v75UnixSecToMilliFactor)
	if !ok {
		return 0, fmt.Errorf("表 %s.%s 时间戳值 %d 秒转毫秒将溢出 int64，已中止升级", tableName, colName, sec)
	}
	return ms, nil
}

func scaleLegacyRawUnixSecToMilli(tableName, colName string, raw any) (int64, error) {
	sec, err := toStrictInt64(tableName, colName, raw)
	if err != nil {
		return 0, err
	}
	return scaleLegacyUnixSecToMilli(tableName, colName, sec)
}

func scaleLegacyDurationSecToMilli(tableName, colName string, raw any) (int64, error) {
	sec, err := toStrictInt64(tableName, colName, raw)
	if err != nil {
		return 0, err
	}
	if sec == 0 {
		return 0, nil
	}
	ms, ok := helpers.SafeMultiplyInt64(sec, v75UnixSecToMilliFactor)
	if !ok {
		return 0, fmt.Errorf("表 %s.%s 耗时值 %d 秒转毫秒将溢出 int64，已中止升级", tableName, colName, sec)
	}
	return ms, nil
}

func convertLegacySettingsMinVideoSizeToBytes(raw any) (int64, error) {
	val, err := toStrictInt64("settings", "min_video_size", raw)
	if err != nil {
		return 0, err
	}
	if val == 104857600 {
		return 104857600, nil
	}
	if val <= 0 {
		return 0, nil
	}
	bytesVal, ok := helpers.SafeMultiplyInt64(val, v75MiBToBytesFactor)
	if !ok {
		return 0, fmt.Errorf("表 settings.min_video_size 阈值 %d MiB 转字节将溢出 int64，已中止升级", val)
	}
	return bytesVal, nil
}

func convertLegacySyncPathMinVideoSizeToBytes(raw any) (int64, error) {
	val, err := toStrictInt64("sync_paths", "min_video_size", raw)
	if err != nil {
		return 0, err
	}
	if val < 0 {
		return -1, nil
	}
	bytesVal, ok := helpers.SafeMultiplyInt64(val, v75MiBToBytesFactor)
	if !ok {
		return 0, fmt.Errorf("表 sync_paths.min_video_size 阈值 %d MiB 转字节将溢出 int64，已中止升级", val)
	}
	return bytesVal, nil
}

func convertLegacyNonNegativeMiBToBytes(tableName, colName string, raw any) (int64, error) {
	val, err := toStrictInt64(tableName, colName, raw)
	if err != nil {
		return 0, err
	}
	if val <= 0 {
		return 0, nil
	}
	bytesVal, ok := helpers.SafeMultiplyInt64(val, v75MiBToBytesFactor)
	if !ok {
		return 0, fmt.Errorf("表 %s.%s 阈值 %d MiB 转字节将溢出 int64，已中止升级", tableName, colName, val)
	}
	return bytesVal, nil
}

func convertLegacyNullableMiBToBytes(tableName, colName string, raw any) (any, error) {
	if raw == nil {
		return nil, nil
	}
	val, err := toStrictInt64(tableName, colName, raw)
	if err != nil {
		return nil, err
	}
	if val < 0 {
		return nil, nil
	}
	bytesVal, ok := helpers.SafeMultiplyInt64(val, v75MiBToBytesFactor)
	if !ok {
		return nil, fmt.Errorf("表 %s.%s 阈值 %d MiB 转字节将溢出 int64，已中止升级", tableName, colName, val)
	}
	return bytesVal, nil
}

func resolveLegacyLogMaxSizeBytes(old map[string]any, inputs v75PreTxInputs) int64 {
	if inputs.legacyCfg.HasMaxSizeMB {
		return inputs.settingsDefaults.LogMaxSizeBytes
	}
	if raw, exists := old["log_max_size_mb"]; exists && raw != nil {
		if mb, err := toStrictInt64("settings", "log_max_size_mb", raw); err == nil {
			if bytesVal, ok := helpers.SafeMultiplyInt64(mb, v75MiBToBytesFactor); ok {
				return logging.Normalize(logging.Settings{MaxSizeBytes: bytesVal}).MaxSizeBytes
			}
		}
		return logging.DefaultMaxSizeBytes
	}
	return inputs.settingsDefaults.LogMaxSizeBytes
}

func resolveLegacyScrapePathCronEnabled(row map[string]any) bool {
	if raw, ok := row["enable_cron"]; ok && raw != nil {
		return toBool(raw)
	}
	return toBool(row["cron_enabled"]) || toInt64(row["cron_enabled"]) != 0
}

func parseLegacyTimestampToUnixMilli(tableName, colName string, v any) (int64, error) {
	switch val := v.(type) {
	case nil:
		return 0, nil
	case int64:
		return scaleLegacyUnixSecToMilli(tableName, colName, val)
	case int:
		return scaleLegacyUnixSecToMilli(tableName, colName, int64(val))
	case int32:
		return scaleLegacyUnixSecToMilli(tableName, colName, int64(val))
	case int16:
		return scaleLegacyUnixSecToMilli(tableName, colName, int64(val))
	case int8:
		return scaleLegacyUnixSecToMilli(tableName, colName, int64(val))
	case uint64:
		if val > uint64(v75MaxSafeUnixSec) {
			return 0, fmt.Errorf("表 %s.%s 时间戳值 %d 秒转毫秒将溢出 int64，已中止升级", tableName, colName, val)
		}
		return int64(val) * v75UnixSecToMilliFactor, nil
	case uint:
		if uint64(val) > uint64(v75MaxSafeUnixSec) {
			return 0, fmt.Errorf("表 %s.%s 时间戳值 %d 秒转毫秒将溢出 int64，已中止升级", tableName, colName, val)
		}
		return int64(val) * v75UnixSecToMilliFactor, nil
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) || val > float64(v75MaxSafeUnixSec) || val < float64(v75MinSafeUnixSec) {
			return 0, fmt.Errorf("表 %s.%s 时间戳值 %v 秒转毫秒将溢出 int64，已中止升级", tableName, colName, val)
		}
		return scaleLegacyUnixSecToMilli(tableName, colName, int64(val))
	case time.Time:
		if val.IsZero() || val.Year() <= 1 || val.Unix() < 0 {
			return 0, nil
		}
		if val.Unix() > v75MaxSafeUnixSec {
			return 0, fmt.Errorf("表 %s.%s 时间戳值 %v 转毫秒将溢出 int64，已中止升级", tableName, colName, val)
		}
		return val.UTC().UnixMilli(), nil
	case []byte:
		return parseLegacyTimestampStringToUnixMilli(tableName, colName, string(val))
	case string:
		return parseLegacyTimestampStringToUnixMilli(tableName, colName, val)
	default:
		return 0, nil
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

func parseLegacyTimestampStringToUnixMilli(tableName, colName, raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return scaleLegacyUnixSecToMilli(tableName, colName, n)
	} else if errors.Is(err, strconv.ErrRange) {
		return 0, fmt.Errorf("表 %s.%s 时间戳字符串 %q 超出 int64 范围，已中止升级", tableName, colName, s)
	}
	if t, ok := parseLegacyTimeLayout(s); ok {
		if t.Unix() > v75MaxSafeUnixSec {
			return 0, fmt.Errorf("表 %s.%s 时间戳值 %q 转毫秒将溢出 int64，已中止升级", tableName, colName, s)
		}
		return t.UTC().UnixMilli(), nil
	}
	return 0, nil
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
