package models

import (
	"encoding/json"
	"errors"
	"fmt"
	pathpkg "path"
	"path/filepath"
	"runtime"
	"strings"

	"qmediasync/internal/db"

	"gorm.io/gorm"
)

// DirectoryUploadWatchMode 是目录监控模式。
type DirectoryUploadWatchMode string

const (
	DirectoryUploadWatchModeAuto     DirectoryUploadWatchMode = "auto"
	DirectoryUploadWatchModeFSNotify DirectoryUploadWatchMode = "fsnotify"
	DirectoryUploadWatchModePolling  DirectoryUploadWatchMode = "polling"
)

// DirectoryUploadOverwriteMode 是远端已有文件处理策略。
type DirectoryUploadOverwriteMode string

const (
	DirectoryUploadOverwriteSkipSame        DirectoryUploadOverwriteMode = "skip_same"
	DirectoryUploadOverwriteFailConflict    DirectoryUploadOverwriteMode = "fail_conflict"
	DirectoryUploadOverwriteReplaceConflict DirectoryUploadOverwriteMode = "replace_conflict"
)

// 目录监控上传内置计时参数。
const (
	DirectoryUploadDefaultStabilitySeconds              = 15
	DirectoryUploadDefaultStabilityCheckIntervalSeconds = 2
	DirectoryUploadDefaultStabilityRequiredCount        = 3
	DirectoryUploadDefaultRescanIntervalSeconds         = 30
)

// DirectoryUploadRule 保存目录监控上传规则。
type DirectoryUploadRule struct {
	BaseModel
	SyncPathId                    *uint                        `json:"sync_path_id" gorm:"column:sync_path_id;index"`
	AccountId                     uint                         `json:"account_id" gorm:"index"`
	Name                          string                       `json:"name" gorm:"column:name;type:text;default:''"`
	SourceType                    SourceType                   `json:"source_type" gorm:"column:source_type;size:32;default:''"`
	Enabled                       bool                         `json:"enabled" gorm:"default:true;index"`
	MonitorPath                   string                       `json:"monitor_path" gorm:"type:text;size:1024"`
	RemoteRootPath                string                       `json:"remote_root_path" gorm:"type:text;size:1024"`
	RemoteRootId                  string                       `json:"remote_root_id" gorm:"size:128"`
	Recursive                     bool                         `json:"recursive" gorm:"default:true"`
	UploadMetadata                bool                         `json:"upload_metadata" gorm:"default:false"`
	WatchMode                     DirectoryUploadWatchMode     `json:"watch_mode" gorm:"size:32;default:auto"`
	StabilitySeconds              int                          `json:"stability_seconds" gorm:"default:15"`
	StabilityCheckIntervalSeconds int                          `json:"stability_check_interval_seconds" gorm:"default:2"`
	StabilityRequiredCount        int                          `json:"stability_required_count" gorm:"default:3"`
	RescanIntervalSeconds         int                          `json:"rescan_interval_seconds" gorm:"default:30"`
	StartupScanEnabled            bool                         `json:"startup_scan_enabled" gorm:"default:true"`
	ProcessedCacheTTLSeconds      int                          `json:"processed_cache_ttl_seconds" gorm:"default:600"`
	DeleteSourceAfterSuccess      bool                         `json:"delete_source_after_success" gorm:"default:false"`
	IgnorePatterns                []string                     `json:"ignore_patterns" gorm:"-"`
	IgnorePatternsStr             string                       `json:"-" gorm:"column:ignore_patterns_json;type:text"`
	OverwriteMode                 DirectoryUploadOverwriteMode `json:"overwrite_mode" gorm:"size:32;default:skip_same"`
	StrmEnabled                   bool                         `json:"strm_enabled" gorm:"column:strm_enabled;default:true"`
	LocalStrmPath                 string                       `json:"local_strm_path" gorm:"column:local_strm_path;type:text;default:''"`
	CustomStrmConfig              bool                         `json:"custom_strm_config" gorm:"column:custom_strm_config;default:false"`
	StrmBaseURL                   string                       `json:"strm_base_url" gorm:"column:strm_base_url;type:text;default:''"`
	StrmUrlPathMode               int                          `json:"strm_url_path_mode" gorm:"column:strm_url_path_mode;default:-1"`
	VideoExtsJSON                 string                       `json:"video_exts_json" gorm:"column:video_exts_json;type:text;default:''"`
	MetaExtsJSON                  string                       `json:"meta_exts_json" gorm:"column:meta_exts_json;type:text;default:''"`
	ExcludeNamesJSON              string                       `json:"exclude_names_json" gorm:"column:exclude_names_json;type:text;default:''"`
	ExcludeNameRegexesJSON        string                       `json:"exclude_name_regexes_json" gorm:"column:exclude_name_regexes_json;type:text;default:'[]'"`
	MinVideoSizeMB                *int                         `json:"min_video_size_mb" gorm:"column:min_video_size_mb"`
	RefreshMediaServers           bool                         `json:"refresh_media_servers" gorm:"column:refresh_media_servers;default:true"`
}

// UintPtr 返回 uint 的指针副本，便于为可空外键赋值。
func UintPtr(v uint) *uint {
	return &v
}

// SyncPathIDValue 安全读取可空绑定同步目录 ID，未绑定时返回 0。
func (rule *DirectoryUploadRule) SyncPathIDValue() uint {
	if rule == nil || rule.SyncPathId == nil {
		return 0
	}
	return *rule.SyncPathId
}

// SaveDirectoryUploadRule 保存目录监控上传规则。
func SaveDirectoryUploadRule(rule *DirectoryUploadRule) error {
	if rule == nil {
		return errors.New("目录监控上传规则为空")
	}
	if rule.IgnorePatterns != nil {
		if err := rule.SetIgnorePatterns(rule.IgnorePatterns); err != nil {
			return err
		}
	}
	rule.applyDefaults()

	if syncPathID := rule.SyncPathIDValue(); syncPathID > 0 {
		syncPath := GetSyncPathById(syncPathID)
		if syncPath == nil {
			return fmt.Errorf("同步目录 %d 不存在", syncPathID)
		}
		if rule.SourceType == "" {
			rule.SourceType = syncPath.SourceType
		}
		if err := rule.ValidateWithSyncPath(syncPath); err != nil {
			return err
		}
	} else {
		rule.SyncPathId = nil
		if cleanLocalPath(rule.MonitorPath) == "" {
			return errors.New("监控目录不能为空")
		}
		if cleanRemotePath(rule.RemoteRootPath) == "" {
			return errors.New("远端上传根目录不能为空")
		}
		if strings.TrimSpace(rule.RemoteRootId) == "" {
			return errors.New("远端上传根目录 ID 不能为空")
		}
	}
	if err := ValidateDirectoryUploadRuleScope(rule); err != nil {
		return err
	}
	if err := db.Db.Save(rule).Error; err != nil {
		return err
	}
	rule.LoadIgnorePatterns()
	return nil
}

// DirectoryUploadRuntimeRule 是规则与同步目录扩展名的只读查询结果，不参与建表。
type DirectoryUploadRuntimeRule struct {
	DirectoryUploadRule
	VideoExt string `gorm:"column:video_ext"`
	MetaExt  string `gorm:"column:meta_ext"`
}

// GetEnabledDirectoryUploadRules 查询启用规则及其生效扩展名（规则自配优先，否则继承绑定同步目录）。
func GetEnabledDirectoryUploadRules() ([]*DirectoryUploadRuntimeRule, error) {
	var rules []*DirectoryUploadRuntimeRule
	if err := db.Db.
		Model(&DirectoryUploadRule{}).
		Select("directory_upload_rules.*, COALESCE(NULLIF(directory_upload_rules.video_exts_json, ''), sync_paths.video_exts_json, '') AS video_ext, COALESCE(NULLIF(directory_upload_rules.meta_exts_json, ''), sync_paths.meta_exts_json, '') AS meta_ext").
		Joins("LEFT JOIN sync_paths ON sync_paths.id = directory_upload_rules.sync_path_id").
		Where("directory_upload_rules.enabled = ?", true).
		Order("directory_upload_rules.id ASC").
		Find(&rules).Error; err != nil {
		return nil, err
	}
	for _, rule := range rules {
		rule.LoadIgnorePatterns()
	}
	return rules, nil
}

// GetEnabledDirectoryUploadRulesBySyncPathId 查询指定同步目录下启用的目录监控上传规则。
func GetEnabledDirectoryUploadRulesBySyncPathId(syncPathID uint) ([]*DirectoryUploadRule, error) {
	var rules []*DirectoryUploadRule
	if err := db.Db.
		Model(&DirectoryUploadRule{}).
		Where("sync_path_id = ? AND enabled = ?", syncPathID, true).
		Order("id ASC").
		Find(&rules).Error; err != nil {
		return nil, err
	}
	loadDirectoryUploadRuleIgnorePatterns(rules)
	return rules, nil
}

// GetDirectoryUploadRuleById 按 ID 查询目录监控上传规则。
func GetDirectoryUploadRuleById(id uint) (*DirectoryUploadRule, error) {
	var rule DirectoryUploadRule
	if err := db.Db.First(&rule, id).Error; err != nil {
		return nil, err
	}
	rule.LoadIgnorePatterns()
	return &rule, nil
}

// GetDirectoryUploadRules 查询目录监控上传规则列表。
func GetDirectoryUploadRules(syncPathID uint) ([]*DirectoryUploadRule, error) {
	var rules []*DirectoryUploadRule
	query := db.Db.Order("id ASC")
	if syncPathID > 0 {
		query = query.Where("sync_path_id = ?", syncPathID)
	}
	if err := query.Find(&rules).Error; err != nil {
		return nil, err
	}
	loadDirectoryUploadRuleIgnorePatterns(rules)
	return rules, nil
}

// SaveDirectoryUploadRulesForSyncPath 批量保存同步目录下目录监控上传规则。
func SaveDirectoryUploadRulesForSyncPath(syncPathID uint, enabled bool, rules []*DirectoryUploadRule) ([]*DirectoryUploadRule, error) {
	syncPath := GetSyncPathById(syncPathID)
	if syncPath == nil {
		return nil, fmt.Errorf("同步目录不存在")
	}

	var saved []*DirectoryUploadRule
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		var err error
		saved, err = SaveDirectoryUploadRulesForSyncPathWithDB(tx, syncPath, enabled, rules)
		return err
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}

// SaveDirectoryUploadRulesForSyncPathWithDB 在指定事务中保存最终目录上传规则集合。
func SaveDirectoryUploadRulesForSyncPathWithDB(tx *gorm.DB, syncPath *SyncPath, enabled bool, rules []*DirectoryUploadRule) ([]*DirectoryUploadRule, error) {
	if tx == nil {
		return nil, errors.New("数据库连接为空")
	}
	if syncPath == nil || syncPath.ID == 0 {
		return nil, errors.New("同步目录不存在")
	}
	syncPathID := syncPath.ID
	syncPath.DirectoryUploadEnabled = enabled

	existingRules, err := getDirectoryUploadRulesWithDB(tx, syncPathID)
	if err != nil {
		return nil, err
	}
	existingByID := make(map[uint]*DirectoryUploadRule, len(existingRules))
	for _, rule := range existingRules {
		existingByID[rule.ID] = rule
	}

	finalRules := make([]*DirectoryUploadRule, 0, len(rules))
	seenRuleIDs := make(map[uint]struct{}, len(rules))
	for _, rule := range rules {
		if rule == nil {
			return nil, errors.New("目录监控上传规则为空")
		}
		if rule.SyncPathIDValue() != syncPathID {
			return nil, fmt.Errorf("目录监控上传规则 %d 不属于当前同步目录", rule.ID)
		}
		if rule.ID > 0 {
			if _, seen := seenRuleIDs[rule.ID]; seen {
				return nil, fmt.Errorf("目录监控上传规则 %d 重复提交", rule.ID)
			}
			seenRuleIDs[rule.ID] = struct{}{}
			if _, ok := existingByID[rule.ID]; !ok {
				return nil, fmt.Errorf("目录监控上传规则 %d 不属于当前同步目录", rule.ID)
			}
		} else {
			if rule.SourceType == "" {
				rule.SourceType = syncPath.SourceType
			}
			rule.StrmEnabled = true
			rule.RefreshMediaServers = true
		}
		if !enabled {
			rule.Enabled = false
		}
		if rule.IgnorePatterns != nil {
			if err := rule.SetIgnorePatterns(rule.IgnorePatterns); err != nil {
				return nil, err
			}
		}
		if err := rule.ValidateWithSyncPath(syncPath); err != nil {
			return nil, err
		}
		finalRules = append(finalRules, rule)
	}
	if enabled && !hasEnabledDirectoryUploadRule(finalRules) {
		return nil, errors.New("目录监控上传已启用，请至少启用一条规则")
	}
	syncPath.DirectoryUploadEnabled = enabled && hasEnabledDirectoryUploadRule(finalRules)
	if err := validateEnabledDirectoryUploadRuleSet(finalRules); err != nil {
		return nil, err
	}

	submittedIDSet := make(map[uint]struct{}, len(seenRuleIDs))
	for id := range seenRuleIDs {
		submittedIDSet[id] = struct{}{}
	}
	deletedIDs := make([]uint, 0)
	for _, rule := range existingRules {
		if _, ok := submittedIDSet[rule.ID]; !ok {
			deletedIDs = append(deletedIDs, rule.ID)
		}
	}
	changedBoundaryIDs := make([]uint, 0)
	for _, rule := range finalRules {
		if rule.ID == 0 {
			continue
		}
		existing := existingByID[rule.ID]
		if existing != nil && existing.DeleteSourceAfterSuccess &&
			(!rule.DeleteSourceAfterSuccess ||
				cleanLocalPath(existing.MonitorPath) != cleanLocalPath(rule.MonitorPath) ||
				existing.Recursive != rule.Recursive ||
				cleanRemotePath(existing.RemoteRootPath) != cleanRemotePath(rule.RemoteRootPath) ||
				strings.TrimSpace(existing.RemoteRootId) != strings.TrimSpace(rule.RemoteRootId)) {
			changedBoundaryIDs = append(changedBoundaryIDs, rule.ID)
		}
	}
	affectedCleanupRuleIDs := append(append([]uint{}, deletedIDs...), changedBoundaryIDs...)
	if err := cancelPendingDirectoryUploadCleanupWithDB(tx, affectedCleanupRuleIDs); err != nil {
		return nil, err
	}
	if len(deletedIDs) > 0 {
		if err := tx.Where("id IN ?", deletedIDs).Delete(&DirectoryUploadRule{}).Error; err != nil {
			return nil, err
		}
	}
	if len(affectedCleanupRuleIDs) > 0 {
		if err := tx.Where("rule_id IN ?", affectedCleanupRuleIDs).Delete(&DirectoryUploadProcessedFile{}).Error; err != nil {
			return nil, err
		}
	}
	for _, rule := range rules {
		if rule.ID == 0 {
			if err := createDirectoryUploadRuleWithDB(tx, rule); err != nil {
				return nil, err
			}
			continue
		}
		if err := tx.Save(rule).Error; err != nil {
			return nil, err
		}
	}
	return getDirectoryUploadRulesWithDB(tx, syncPathID)
}

func cancelPendingDirectoryUploadCleanupWithDB(tx *gorm.DB, ruleIDs []uint) error {
	ruleIDs = uniqueUintIds(ruleIDs)
	if len(ruleIDs) == 0 {
		return nil
	}
	var uploadTaskIDs []uint
	if err := tx.Model(&DirectoryUploadProcessedFile{}).
		Where("rule_id IN ? AND upload_task_id > 0", ruleIDs).
		Distinct("upload_task_id").
		Pluck("upload_task_id", &uploadTaskIDs).Error; err != nil {
		return err
	}
	if len(uploadTaskIDs) == 0 {
		return nil
	}
	return tx.Model(&DbUploadTask{}).
		Where("id IN ? AND source_cleanup_status = ?", uploadTaskIDs, UploadSourceCleanupStatusPending).
		Updates(map[string]any{
			"source_cleanup_status": UploadSourceCleanupStatusNone,
			"source_cleanup_error":  "目录上传规则或清理边界已变更，取消源文件清理",
		}).Error
}

func getDirectoryUploadRulesWithDB(handle *gorm.DB, syncPathID uint) ([]*DirectoryUploadRule, error) {
	var rules []*DirectoryUploadRule
	if err := handle.
		Where("sync_path_id = ?", syncPathID).
		Order("id ASC").
		Find(&rules).Error; err != nil {
		return nil, err
	}
	loadDirectoryUploadRuleIgnorePatterns(rules)
	return rules, nil
}

// GetDirectoryUploadRulesWithDB 在指定数据库连接中查询目录监控上传规则。
func GetDirectoryUploadRulesWithDB(handle *gorm.DB, syncPathID uint) ([]*DirectoryUploadRule, error) {
	return getDirectoryUploadRulesWithDB(handle, syncPathID)
}

func createDirectoryUploadRuleWithDB(handle *gorm.DB, rule *DirectoryUploadRule) error {
	enabled := rule.Enabled
	recursive := rule.Recursive
	uploadMetadata := rule.UploadMetadata
	startupScanEnabled := rule.StartupScanEnabled
	deleteSourceAfterSuccess := rule.DeleteSourceAfterSuccess
	strmEnabled := rule.StrmEnabled
	refreshMediaServers := rule.RefreshMediaServers
	if err := handle.Select("*").Create(rule).Error; err != nil {
		return err
	}
	rule.Enabled = enabled
	rule.Recursive = recursive
	rule.UploadMetadata = uploadMetadata
	rule.StartupScanEnabled = startupScanEnabled
	rule.DeleteSourceAfterSuccess = deleteSourceAfterSuccess
	rule.StrmEnabled = strmEnabled
	rule.RefreshMediaServers = refreshMediaServers
	return handle.Model(rule).Updates(map[string]any{
		"enabled":                     enabled,
		"recursive":                   recursive,
		"upload_metadata":             uploadMetadata,
		"startup_scan_enabled":        startupScanEnabled,
		"delete_source_after_success": deleteSourceAfterSuccess,
		"strm_enabled":                strmEnabled,
		"refresh_media_servers":       refreshMediaServers,
	}).Error
}

// ValidateWithSyncPath 校验目录监控上传规则和同步目录的路径边界。
func (rule *DirectoryUploadRule) ValidateWithSyncPath(syncPath *SyncPath) error {
	if rule == nil {
		return errors.New("目录监控上传规则为空")
	}
	if syncPath == nil {
		return errors.New("同步目录为空")
	}

	monitorPath := cleanLocalPath(rule.MonitorPath)
	localPath := cleanLocalPath(syncPath.LocalPath)
	if monitorPath == "" {
		return errors.New("监控目录不能为空")
	}
	if localPath != "" && monitorPath == localPath {
		return errors.New("监控目录不能等于 STRM 本地目录")
	}

	remoteRootPath := cleanRemotePath(rule.RemoteRootPath)
	syncRemotePath := cleanRemotePath(syncPath.RemotePath)
	if remoteRootPath == "" {
		return errors.New("远端上传根目录不能为空")
	}
	if strings.TrimSpace(rule.RemoteRootId) == "" {
		return errors.New("远端上传根目录 ID 不能为空")
	}
	if syncRemotePath == "" {
		return errors.New("同步远端目录不能为空")
	}
	if !isRemotePathWithin(remoteRootPath, syncRemotePath) {
		return fmt.Errorf("远端上传根目录 %s 不在同步远端目录 %s 下", remoteRootPath, syncRemotePath)
	}
	return nil
}

// ValidateDirectoryUploadRuleScope 校验同归属下目录监控规则是否重复或重叠。
func ValidateDirectoryUploadRuleScope(rule *DirectoryUploadRule) error {
	if rule == nil {
		return errors.New("目录监控上传规则为空")
	}
	var rules []*DirectoryUploadRule
	query := db.Db.Model(&DirectoryUploadRule{})
	if syncPathID := rule.SyncPathIDValue(); syncPathID > 0 {
		query = query.Where("sync_path_id = ?", syncPathID)
	} else {
		query = query.Where("sync_path_id IS NULL")
	}
	if rule.ID > 0 {
		query = query.Where("id <> ?", rule.ID)
	}
	if err := query.Order("id ASC").Find(&rules).Error; err != nil {
		return fmt.Errorf("查询目录监控上传规则失败：%w", err)
	}
	for _, existing := range rules {
		if err := validateDirectoryUploadRulePair(rule, existing); err != nil {
			return err
		}
	}
	return nil
}

// SetIgnorePatterns 设置并编码目录监控上传忽略规则。
func (rule *DirectoryUploadRule) SetIgnorePatterns(patterns []string) error {
	if rule == nil {
		return errors.New("目录监控上传规则为空")
	}
	normalized := normalizeDirectoryUploadIgnorePatterns(patterns)
	raw, err := json.Marshal(normalized)
	if err != nil {
		return fmt.Errorf("忽略规则编码失败：%w", err)
	}
	rule.IgnorePatterns = normalized
	rule.IgnorePatternsStr = string(raw)
	return nil
}

// LoadIgnorePatterns 解析目录监控上传忽略规则。
func (rule *DirectoryUploadRule) LoadIgnorePatterns() {
	if rule == nil {
		return
	}
	rule.IgnorePatterns = parseDirectoryUploadIgnorePatterns(rule.IgnorePatternsStr)
}

func (rule *DirectoryUploadRule) applyDefaults() {
	if rule.WatchMode == "" {
		rule.WatchMode = DirectoryUploadWatchModeAuto
	}
	rule.StabilitySeconds = DirectoryUploadDefaultStabilitySeconds
	rule.StabilityCheckIntervalSeconds = DirectoryUploadDefaultStabilityCheckIntervalSeconds
	rule.StabilityRequiredCount = DirectoryUploadDefaultStabilityRequiredCount
	rule.RescanIntervalSeconds = DirectoryUploadDefaultRescanIntervalSeconds
	if rule.ProcessedCacheTTLSeconds <= 0 {
		rule.ProcessedCacheTTLSeconds = 600
	}
	if rule.OverwriteMode == "" {
		rule.OverwriteMode = DirectoryUploadOverwriteSkipSame
	}
	if rule.ID == 0 {
		rule.Recursive = true
		rule.StartupScanEnabled = true
	}
}

func cleanLocalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func cleanLocalPathForDirectoryUploadCompare(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "\\", string(filepath.Separator))
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

func cleanRemotePath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return pathpkg.Clean(p)
}

func isRemotePathWithin(remotePath string, basePath string) bool {
	if basePath == "/" {
		return strings.HasPrefix(remotePath, "/")
	}
	return remotePath == basePath || strings.HasPrefix(remotePath, basePath+"/")
}

func validateEnabledDirectoryUploadRuleSet(rules []*DirectoryUploadRule) error {
	for i, rule := range rules {
		for _, existing := range rules[i+1:] {
			if err := validateDirectoryUploadRulePair(rule, existing); err != nil {
				return err
			}
		}
	}
	return nil
}

func hasEnabledDirectoryUploadRule(rules []*DirectoryUploadRule) bool {
	for _, rule := range rules {
		if rule != nil && rule.Enabled {
			return true
		}
	}
	return false
}

func validateDirectoryUploadRulePair(rule *DirectoryUploadRule, existing *DirectoryUploadRule) error {
	if rule == nil || existing == nil {
		return nil
	}
	monitorPath := cleanLocalPathForDirectoryUploadCompare(rule.MonitorPath)
	existingMonitorPath := cleanLocalPathForDirectoryUploadCompare(existing.MonitorPath)
	remoteRootPath := cleanRemotePath(rule.RemoteRootPath)
	existingRemoteRootPath := cleanRemotePath(existing.RemoteRootPath)
	remoteRootID := strings.TrimSpace(rule.RemoteRootId)
	existingRemoteRootID := strings.TrimSpace(existing.RemoteRootId)

	if monitorPath == existingMonitorPath &&
		remoteRootPath == existingRemoteRootPath &&
		remoteRootID == existingRemoteRootID {
		return fmt.Errorf("目录监控上传规则重复：监控目录 %s 已绑定到目标目录 %s", rule.MonitorPath, rule.RemoteRootPath)
	}
	if !rule.Enabled || !existing.Enabled {
		return nil
	}
	if monitorPath == existingMonitorPath {
		return fmt.Errorf("目录监控上传规则重叠：监控目录 %s 已被规则 %d 使用", rule.MonitorPath, existing.ID)
	}
	if existing.Recursive && isLocalPathWithinDirectoryUploadMonitor(monitorPath, existingMonitorPath) {
		return fmt.Errorf("目录监控上传规则重叠：监控目录 %s 位于递归监控目录 %s 下", rule.MonitorPath, existing.MonitorPath)
	}
	if rule.Recursive && isLocalPathWithinDirectoryUploadMonitor(existingMonitorPath, monitorPath) {
		return fmt.Errorf("目录监控上传规则重叠：已有监控目录 %s 位于递归监控目录 %s 下", existing.MonitorPath, rule.MonitorPath)
	}
	return nil
}

func isLocalPathWithinDirectoryUploadMonitor(path string, monitorPath string) bool {
	if path == "" || monitorPath == "" || path == monitorPath {
		return false
	}
	rel, err := filepath.Rel(monitorPath, path)
	if err != nil {
		return false
	}
	return rel != "." &&
		rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
		!filepath.IsAbs(rel)
}

func loadDirectoryUploadRuleIgnorePatterns(rules []*DirectoryUploadRule) {
	for _, rule := range rules {
		rule.LoadIgnorePatterns()
	}
}

func parseDirectoryUploadIgnorePatterns(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{}
	}
	var patterns []string
	if err := json.Unmarshal([]byte(raw), &patterns); err == nil {
		return normalizeDirectoryUploadIgnorePatterns(patterns)
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ',' || r == ';'
	})
	return normalizeDirectoryUploadIgnorePatterns(fields)
}

func normalizeDirectoryUploadIgnorePatterns(patterns []string) []string {
	result := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern != "" {
			result = append(result, pattern)
		}
	}
	return result
}
