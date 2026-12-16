package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	pathpkg "path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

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

// directoryUploadScopeAdvisoryLockKey 是 PostgreSQL 下串行化目录监控规则范围校验与写入的全局事务级咨询锁键。
const directoryUploadScopeAdvisoryLockKey int64 = 0x514d534455534350

var directoryUploadCleanupMu sync.RWMutex

// LockDirectoryUploadCleanupMutation 在开启规则变更或删除事务前获取排他写锁，
// 串行化规则清理边界变更与并发源文件删盘操作。
// 调用方必须遵守单调锁序：LockDirectoryUploadCleanupMutation -> db.Transaction，
// 严禁在已开启的 DB 事务（*WithDB）内调用，防止 SQLite 单写者 AB-BA 死锁。
func LockDirectoryUploadCleanupMutation() func() {
	directoryUploadCleanupMu.Lock()
	var once sync.Once
	return func() {
		once.Do(directoryUploadCleanupMu.Unlock)
	}
}

// RLockDirectoryUploadCleanup 在源文件删盘校验与受限根删除阶段获取读锁，
// 阻止并发规则变更或删除在校验通过后、删盘完成前撤销清理授权。
// 删盘完成后须立即释放读锁，再执行 DB 清理状态更新，保持无环锁序。
func RLockDirectoryUploadCleanup() func() {
	directoryUploadCleanupMu.RLock()
	var once sync.Once
	return func() {
		once.Do(directoryUploadCleanupMu.RUnlock)
	}
}

// acquireDirectoryUploadScopeAdvisoryLock 在 PostgreSQL 事务中获取全局排他咨询锁，防止并发保存产生重叠监控范围；SQLite 下为空操作。
func acquireDirectoryUploadScopeAdvisoryLock(tx *gorm.DB) error {
	if tx == nil || tx.Dialector == nil || tx.Dialector.Name() != "postgres" {
		return nil
	}
	if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", directoryUploadScopeAdvisoryLockKey).Error; err != nil {
		return fmt.Errorf("获取目录监控范围事务锁失败：%w", err)
	}
	return nil
}

// ErrDirectoryUploadValidation 表示目录监控上传规则业务校验失败（对应 HTTP 400）。
var ErrDirectoryUploadValidation = errors.New("目录上传规则校验失败")

// ErrDirectoryUploadRuleNotFound 表示目标目录监控上传规则不存在（对应 HTTP 404 DIRECTORY_UPLOAD_RULE_NOT_FOUND）。
var ErrDirectoryUploadRuleNotFound = errors.New("目录监控规则不存在")

type directoryUploadValidationError struct {
	message string
}

func (e directoryUploadValidationError) Error() string {
	return e.message
}

func (e directoryUploadValidationError) Unwrap() error {
	return ErrDirectoryUploadValidation
}

func newDirectoryUploadValidationError(message string) error {
	return directoryUploadValidationError{message: message}
}

func newDirectoryUploadValidationErrorf(format string, args ...any) error {
	return directoryUploadValidationError{message: fmt.Sprintf(format, args...)}
}

// DirectoryUploadRule 保存目录监控上传规则。
type DirectoryUploadRule struct {
	BaseModel
	SyncPathId               *uint                        `json:"sync_path_id" gorm:"column:sync_path_id;index"`
	AccountId                uint                         `json:"account_id" gorm:"index"`
	Name                     string                       `json:"name" gorm:"column:name;type:text;default:''"`
	SourceType               SourceType                   `json:"source_type" gorm:"column:source_type;size:32;default:''"`
	Enabled                  bool                         `json:"enabled" gorm:"default:true;index"`
	MonitorPath              string                       `json:"monitor_path" gorm:"type:text;size:1024"`
	RemoteRootPath           string                       `json:"remote_root_path" gorm:"type:text;size:1024"`
	RemoteRootId             string                       `json:"remote_root_id" gorm:"size:128"`
	Recursive                bool                         `json:"recursive" gorm:"default:true"`
	UploadMetadata           bool                         `json:"upload_metadata" gorm:"default:false"`
	WatchMode                DirectoryUploadWatchMode     `json:"watch_mode" gorm:"size:32;default:auto"`
	StartupScanEnabled       bool                         `json:"startup_scan_enabled" gorm:"default:true"`
	ProcessedCacheTTLSeconds int                          `json:"processed_cache_ttl_seconds" gorm:"default:600"`
	DeleteSourceAfterSuccess bool                         `json:"delete_source_after_success" gorm:"default:false"`
	IgnorePatterns           []string                     `json:"ignore_patterns" gorm:"-"`
	IgnorePatternsStr        string                       `json:"-" gorm:"column:ignore_patterns_json;type:text"`
	OverwriteMode            DirectoryUploadOverwriteMode `json:"overwrite_mode" gorm:"size:32;default:skip_same"`
	StrmEnabled              bool                         `json:"strm_enabled" gorm:"column:strm_enabled;default:true"`
	LocalStrmPath            string                       `json:"local_strm_path" gorm:"column:local_strm_path;type:text;default:''"`
	CustomStrmConfig         bool                         `json:"custom_strm_config" gorm:"column:custom_strm_config;default:false"`
	StrmBaseURL              string                       `json:"strm_base_url" gorm:"column:strm_base_url;type:text;default:''"`
	StrmUrlPathMode          int                          `json:"strm_url_path_mode" gorm:"column:strm_url_path_mode;default:-1"`
	VideoExtsJSON            string                       `json:"video_exts_json" gorm:"column:video_exts_json;type:text;default:''"`
	MetaExtsJSON             string                       `json:"meta_exts_json" gorm:"column:meta_exts_json;type:text;default:''"`
	ExcludeNamesJSON         string                       `json:"exclude_names_json" gorm:"column:exclude_names_json;type:text;default:''"`
	ExcludeNameRegexesJSON   string                       `json:"exclude_name_regexes_json" gorm:"column:exclude_name_regexes_json;type:text;default:'[]'"`
	MinVideoSizeBytes        *int64                       `json:"min_video_size_bytes" gorm:"column:min_video_size_bytes"`
	RefreshMediaServers      bool                         `json:"refresh_media_servers" gorm:"column:refresh_media_servers;default:true"`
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

// DirectoryUploadDeleteAction 描述删除同步目录时对已绑定目录监控规则的处置动作。
type DirectoryUploadDeleteAction string

const (
	DirectoryUploadDeleteActionDetach DirectoryUploadDeleteAction = "detach"
	DirectoryUploadDeleteActionDelete DirectoryUploadDeleteAction = "delete"
)

// ParseDirectoryUploadDeleteAction 解析并校验删除同步目录时的目录监控处置动作（空值默认 detach）。
func ParseDirectoryUploadDeleteAction(raw string) (DirectoryUploadDeleteAction, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(DirectoryUploadDeleteActionDetach):
		return DirectoryUploadDeleteActionDetach, nil
	case string(DirectoryUploadDeleteActionDelete):
		return DirectoryUploadDeleteActionDelete, nil
	default:
		return "", newDirectoryUploadValidationErrorf("不支持的目录监控处置方式：%s", raw)
	}
}

// DirectoryUploadRuleFilter 描述目录监控上传规则列表的过滤条件。
type DirectoryUploadRuleFilter struct {
	SyncPathID *uint
	Unbound    *bool
	Enabled    *bool
	AccountID  *uint
	SourceType SourceType
}

// SaveDirectoryUploadRule 保存目录监控上传规则。
func SaveDirectoryUploadRule(rule *DirectoryUploadRule) error {
	if rule == nil {
		return newDirectoryUploadValidationError("目录监控上传规则为空")
	}
	unlock := LockDirectoryUploadCleanupMutation()
	defer unlock()
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		if err := acquireDirectoryUploadScopeAdvisoryLock(tx); err != nil {
			return err
		}
		if rule.IgnorePatterns != nil {
			if err := rule.SetIgnorePatterns(rule.IgnorePatterns); err != nil {
				return err
			}
		}
		rule.applyDefaults()
		if err := validateDirectoryUploadRuleWithDB(tx, rule); err != nil {
			return err
		}
		if err := ValidateDirectoryUploadRuleScopeWithDB(tx, rule); err != nil {
			return err
		}
		if rule.ID == 0 {
			if err := createDirectoryUploadRuleWithDB(tx, rule); err != nil {
				return err
			}
		} else {
			if err := tx.Save(rule).Error; err != nil {
				return err
			}
		}
		rule.LoadIgnorePatterns()
		return nil
	})
	unlock()
	if err == nil {
		NotifyStrmOriginsChanged()
	}
	return err
}

// CreateDirectoryUploadRule 创建目录监控上传规则（支持绑定同步目录或独立未绑定规则）。
func CreateDirectoryUploadRule(rule *DirectoryUploadRule) error {
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		return CreateDirectoryUploadRuleWithDB(tx, rule)
	})
	if err == nil {
		NotifyStrmOriginsChanged()
	}
	return err
}

// CreateDirectoryUploadRuleWithDB 在指定事务中创建目录监控上传规则（保留调用方显式布尔配置）。
func CreateDirectoryUploadRuleWithDB(tx *gorm.DB, rule *DirectoryUploadRule) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	if rule == nil {
		return newDirectoryUploadValidationError("目录监控上传规则为空")
	}
	if err := acquireDirectoryUploadScopeAdvisoryLock(tx); err != nil {
		return err
	}
	rule.ID = 0
	if rule.IgnorePatterns != nil {
		if err := rule.SetIgnorePatterns(rule.IgnorePatterns); err != nil {
			return err
		}
	}
	rule.applyExplicitDefaults()
	if err := validateDirectoryUploadRuleWithDB(tx, rule); err != nil {
		return err
	}
	if err := ValidateDirectoryUploadRuleScopeWithDB(tx, rule); err != nil {
		return err
	}
	if err := createDirectoryUploadRuleWithDB(tx, rule); err != nil {
		return err
	}
	rule.LoadIgnorePatterns()
	return nil
}

// UpdateDirectoryUploadRule 更新目录监控上传规则（支持绑定与独立规则更新，边界变化时取消待清理源文件）。
func UpdateDirectoryUploadRule(rule *DirectoryUploadRule) error {
	unlock := LockDirectoryUploadCleanupMutation()
	defer unlock()
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		return UpdateDirectoryUploadRuleWithDB(tx, rule)
	})
	unlock()
	if err == nil {
		NotifyStrmOriginsChanged()
	}
	return err
}

// UpdateDirectoryUploadRuleWithDB 在指定事务中更新目录监控上传规则。
func UpdateDirectoryUploadRuleWithDB(tx *gorm.DB, rule *DirectoryUploadRule) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	if rule == nil || rule.ID == 0 {
		return newDirectoryUploadValidationError("目录监控上传规则 ID 不能为空")
	}
	if err := acquireDirectoryUploadScopeAdvisoryLock(tx); err != nil {
		return err
	}
	var existing DirectoryUploadRule
	if err := tx.First(&existing, rule.ID).Error; err != nil {
		return err
	}
	if rule.CreatedAt == 0 {
		rule.CreatedAt = existing.CreatedAt
	}
	if rule.IgnorePatterns != nil {
		if err := rule.SetIgnorePatterns(rule.IgnorePatterns); err != nil {
			return err
		}
	} else if rule.IgnorePatternsStr == "" && existing.IgnorePatternsStr != "" {
		rule.IgnorePatternsStr = existing.IgnorePatternsStr
	}
	rule.applyExplicitDefaults()
	if err := validateDirectoryUploadRuleWithDB(tx, rule); err != nil {
		return err
	}
	if err := ValidateDirectoryUploadRuleScopeWithDB(tx, rule); err != nil {
		return err
	}
	if cleanupBoundaryChanged(&existing, rule) {
		if err := cancelPendingDirectoryUploadCleanupWithDB(tx, []uint{rule.ID}); err != nil {
			return err
		}
	}
	if err := tx.Save(rule).Error; err != nil {
		return err
	}
	rule.LoadIgnorePatterns()
	return nil
}

// SetDirectoryUploadRuleEnabled 仅更新目录监控上传规则的启用状态，避免列表开关覆盖并发修改的其他策略字段。
func SetDirectoryUploadRuleEnabled(ruleID uint, enabled bool) (*DirectoryUploadRule, error) {
	var updated *DirectoryUploadRule
	unlock := LockDirectoryUploadCleanupMutation()
	defer unlock()
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		var txErr error
		updated, txErr = SetDirectoryUploadRuleEnabledWithDB(tx, ruleID, enabled)
		return txErr
	})
	unlock()
	if err == nil {
		NotifyStrmOriginsChanged()
	}
	return updated, err
}

// SetDirectoryUploadRuleEnabledWithDB 在指定事务中仅更新目录监控上传规则的启用状态。
func SetDirectoryUploadRuleEnabledWithDB(tx *gorm.DB, ruleID uint, enabled bool) (*DirectoryUploadRule, error) {
	if tx == nil {
		return nil, errors.New("数据库连接为空")
	}
	if ruleID == 0 {
		return nil, newDirectoryUploadValidationError("目录监控上传规则 ID 不能为空")
	}
	if err := acquireDirectoryUploadScopeAdvisoryLock(tx); err != nil {
		return nil, err
	}
	var rule DirectoryUploadRule
	if err := tx.First(&rule, ruleID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: %w", ErrDirectoryUploadRuleNotFound, err)
		}
		return nil, err
	}
	if rule.Enabled == enabled {
		rule.LoadIgnorePatterns()
		return &rule, nil
	}
	wasEnabled := rule.Enabled
	rule.Enabled = enabled
	if enabled {
		checkRule := rule
		if err := validateDirectoryUploadRuleWithDB(tx, &checkRule); err != nil {
			return nil, err
		}
		if err := ValidateDirectoryUploadRuleScopeWithDB(tx, &checkRule); err != nil {
			return nil, err
		}
	} else if wasEnabled {
		// 停用规则时必须撤销既有待删源意图，避免在途或补偿任务在规则停用后仍继续删盘。
		if err := cancelPendingDirectoryUploadCleanupWithDB(tx, []uint{rule.ID}); err != nil {
			return nil, err
		}
	}
	if err := tx.Model(&DirectoryUploadRule{}).Where("id = ?", rule.ID).Updates(map[string]any{
		"enabled": enabled,
	}).Error; err != nil {
		return nil, err
	}
	if err := tx.First(&rule, rule.ID).Error; err != nil {
		return nil, err
	}
	rule.LoadIgnorePatterns()
	return &rule, nil
}

// DeleteDirectoryUploadRule 删除目录监控上传规则并级联清理其处理账本和待清理意图。
func DeleteDirectoryUploadRule(ruleID uint) error {
	unlock := LockDirectoryUploadCleanupMutation()
	defer unlock()
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		return DeleteDirectoryUploadRuleWithDB(tx, ruleID)
	})
	unlock()
	if err == nil {
		NotifyStrmOriginsChanged()
	}
	return err
}

// DeleteDirectoryUploadRuleWithDB 在指定事务中删除目录监控上传规则。
func DeleteDirectoryUploadRuleWithDB(tx *gorm.DB, ruleID uint) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	if ruleID == 0 {
		return newDirectoryUploadValidationError("目录监控上传规则 ID 不能为空")
	}
	var existing DirectoryUploadRule
	if err := tx.First(&existing, ruleID).Error; err != nil {
		return err
	}
	if err := cancelPendingDirectoryUploadCleanupWithDB(tx, []uint{ruleID}); err != nil {
		return err
	}
	if tx.Migrator().HasTable(&DirectoryUploadProcessedFile{}) {
		if err := tx.Where("rule_id = ?", ruleID).Delete(&DirectoryUploadProcessedFile{}).Error; err != nil {
			return err
		}
	}
	return tx.Delete(&DirectoryUploadRule{}, ruleID).Error
}

// BindDirectoryUploadRuleSyncPath 将目录监控规则绑定（或改绑）到指定同步目录，不修改已有 processed 账本。
func BindDirectoryUploadRuleSyncPath(ruleID uint, syncPathID uint) (*DirectoryUploadRule, error) {
	var updated *DirectoryUploadRule
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		var txErr error
		updated, txErr = BindDirectoryUploadRuleSyncPathWithDB(tx, ruleID, syncPathID)
		return txErr
	})
	if err == nil {
		NotifyStrmOriginsChanged()
	}
	return updated, err
}

// BindDirectoryUploadRuleSyncPathWithDB 在指定事务中绑定目录监控规则到同步目录。
func BindDirectoryUploadRuleSyncPathWithDB(tx *gorm.DB, ruleID uint, syncPathID uint) (*DirectoryUploadRule, error) {
	if tx == nil {
		return nil, errors.New("数据库连接为空")
	}
	if ruleID == 0 {
		return nil, newDirectoryUploadValidationError("目录监控上传规则 ID 不能为空")
	}
	if syncPathID == 0 {
		return nil, newDirectoryUploadValidationError("同步目录 ID 不能为空")
	}
	if err := acquireDirectoryUploadScopeAdvisoryLock(tx); err != nil {
		return nil, err
	}
	var rule DirectoryUploadRule
	if err := tx.First(&rule, ruleID).Error; err != nil {
		return nil, err
	}
	var syncPath SyncPath
	if err := tx.First(&syncPath, syncPathID).Error; err != nil {
		return nil, err
	}
	if rule.AccountId != 0 && syncPath.AccountId != 0 && rule.AccountId != syncPath.AccountId {
		return nil, newDirectoryUploadValidationErrorf("目录监控规则账号（%d）与目标同步目录账号（%d）不一致，无法绑定", rule.AccountId, syncPath.AccountId)
	}
	if rule.SourceType != "" && syncPath.SourceType != "" && rule.SourceType != syncPath.SourceType {
		return nil, newDirectoryUploadValidationErrorf("目录监控规则来源类型（%s）与目标同步目录来源类型（%s）不一致，无法绑定", rule.SourceType, syncPath.SourceType)
	}
	rule.SyncPathId = UintPtr(syncPath.ID)
	if rule.SourceType == "" {
		rule.SourceType = syncPath.SourceType
	}
	if rule.AccountId == 0 {
		rule.AccountId = syncPath.AccountId
	}
	rule.LocalStrmPath = syncPath.LocalPath
	if err := rule.ValidateWithSyncPath(&syncPath); err != nil {
		return nil, err
	}
	if err := ValidateDirectoryUploadRuleScopeWithDB(tx, &rule); err != nil {
		return nil, err
	}
	if err := tx.Save(&rule).Error; err != nil {
		return nil, err
	}
	rule.LoadIgnorePatterns()
	return &rule, nil
}

// UnbindDirectoryUploadRuleSyncPath 解绑目录监控规则的同步目录（拷贝当前同步目录参数快照并置 sync_path_id = NULL，不触碰 processed 账本）。
func UnbindDirectoryUploadRuleSyncPath(ruleID uint) (*DirectoryUploadRule, error) {
	var updated *DirectoryUploadRule
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		var txErr error
		updated, txErr = UnbindDirectoryUploadRuleSyncPathWithDB(tx, ruleID)
		return txErr
	})
	if err == nil {
		NotifyStrmOriginsChanged()
	}
	return updated, err
}

// UnbindDirectoryUploadRuleSyncPathWithDB 在指定事务中解绑目录监控规则的同步目录。
func UnbindDirectoryUploadRuleSyncPathWithDB(tx *gorm.DB, ruleID uint) (*DirectoryUploadRule, error) {
	if tx == nil {
		return nil, errors.New("数据库连接为空")
	}
	if ruleID == 0 {
		return nil, newDirectoryUploadValidationError("目录监控上传规则 ID 不能为空")
	}
	if err := acquireDirectoryUploadScopeAdvisoryLock(tx); err != nil {
		return nil, err
	}
	var rule DirectoryUploadRule
	if err := tx.First(&rule, ruleID).Error; err != nil {
		return nil, err
	}
	rule.NormalizeMinVideoSizeBytes()
	if syncPathID := rule.SyncPathIDValue(); syncPathID > 0 {
		var syncPath SyncPath
		if err := tx.First(&syncPath, syncPathID).Error; err == nil {
			snapshotSyncPathToDirectoryUploadRule(&rule, &syncPath)
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
	}
	rule.SyncPathId = nil
	if err := tx.Save(&rule).Error; err != nil {
		return nil, err
	}
	rule.LoadIgnorePatterns()
	return &rule, nil
}

// DetachDirectoryUploadRulesBySyncPathIDWithDB 将指定同步目录名下的目录监控规则解绑转为独立规则（保留规则与 processed 账本）。
func DetachDirectoryUploadRulesBySyncPathIDWithDB(tx *gorm.DB, syncPathID uint) (int64, error) {
	if tx == nil {
		return 0, errors.New("数据库连接为空")
	}
	if syncPathID == 0 || !tx.Migrator().HasTable(&DirectoryUploadRule{}) {
		return 0, nil
	}
	var rules []DirectoryUploadRule
	if err := tx.Where("sync_path_id = ?", syncPathID).Order("id ASC").Find(&rules).Error; err != nil {
		return 0, err
	}
	if len(rules) == 0 {
		return 0, nil
	}
	var syncPath SyncPath
	hasSyncPath := tx.First(&syncPath, syncPathID).Error == nil
	for i := range rules {
		rule := &rules[i]
		rule.NormalizeMinVideoSizeBytes()
		if hasSyncPath {
			snapshotSyncPathToDirectoryUploadRule(rule, &syncPath)
		}
		rule.SyncPathId = nil
		if err := tx.Save(rule).Error; err != nil {
			return 0, err
		}
	}
	return int64(len(rules)), nil
}

// DeleteDirectoryUploadRulesBySyncPathIDWithDB 删除指定同步目录名下的目录监控规则并级联清理其 processed 账本与待清理源文件意图。
func DeleteDirectoryUploadRulesBySyncPathIDWithDB(tx *gorm.DB, syncPathID uint) (int64, error) {
	if tx == nil {
		return 0, errors.New("数据库连接为空")
	}
	if syncPathID == 0 || !tx.Migrator().HasTable(&DirectoryUploadRule{}) {
		return 0, nil
	}
	var ruleIDs []uint
	if err := tx.Model(&DirectoryUploadRule{}).Where("sync_path_id = ?", syncPathID).Pluck("id", &ruleIDs).Error; err != nil {
		return 0, err
	}
	if err := cancelPendingDirectoryUploadCleanupWithDB(tx, ruleIDs); err != nil {
		return 0, err
	}
	if tx.Migrator().HasTable(&DirectoryUploadProcessedFile{}) {
		if len(ruleIDs) > 0 {
			if err := tx.Where("rule_id IN ? OR (rule_id = 0 AND sync_path_id = ?)", ruleIDs, syncPathID).Delete(&DirectoryUploadProcessedFile{}).Error; err != nil {
				return 0, err
			}
		} else {
			if err := tx.Where("rule_id = 0 AND sync_path_id = ?", syncPathID).Delete(&DirectoryUploadProcessedFile{}).Error; err != nil {
				return 0, err
			}
		}
	}
	res := tx.Where("sync_path_id = ?", syncPathID).Delete(&DirectoryUploadRule{})
	return res.RowsAffected, res.Error
}

// DeleteSyncPathWithDirectoryUploadAction 删除同步目录并按指定策略解绑或删除关联目录监控规则。
func DeleteSyncPathWithDirectoryUploadAction(
	ctx context.Context,
	id uint,
	action DirectoryUploadDeleteAction,
	committed func(*gorm.DB) error,
) error {
	return DeleteSyncPathWithDirectoryUploadActionWithDB(ctx, db.Db, id, action, committed)
}

// DeleteSyncPathWithDirectoryUploadActionWithDB 在指定数据库连接上删除同步目录并按策略处理关联目录监控规则。
func DeleteSyncPathWithDirectoryUploadActionWithDB(
	ctx context.Context,
	conn *gorm.DB,
	id uint,
	action DirectoryUploadDeleteAction,
	committed func(*gorm.DB) error,
) error {
	if conn == nil {
		conn = db.Db
	}
	if conn == nil {
		return errors.New("数据库连接为空")
	}
	parsedAction, err := ParseDirectoryUploadDeleteAction(string(action))
	if err != nil {
		return err
	}
	_, release, err := AcquireSyncPathConfigScope(ctx, conn, id, nil)
	if err != nil {
		return err
	}
	defer release()
	finish := BeginSyncPositionMutation()
	defer finish()
	unlockCleanup := LockDirectoryUploadCleanupMutation()
	defer unlockCleanup()

	err = conn.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := LockEmbySourceMutationTx(tx); err != nil {
			return err
		}
		var syncPath SyncPath
		if err := tx.First(&syncPath, id).Error; err != nil {
			return err
		}
		switch parsedAction {
		case DirectoryUploadDeleteActionDetach:
			if _, err := DetachDirectoryUploadRulesBySyncPathIDWithDB(tx, id); err != nil {
				return err
			}
		case DirectoryUploadDeleteActionDelete:
			if _, err := DeleteDirectoryUploadRulesBySyncPathIDWithDB(tx, id); err != nil {
				return err
			}
		}
		result := tx.Delete(&SyncPath{}, id)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		for _, model := range []any{
			&SyncFile{},
			&EmbyLibrarySyncPath{},
			&EmbyMediaSyncFile{},
			&SyncRootEvidence{},
			&SyncPathScrapePath{},
			&ScrapeStrmPath{},
			&SyncPathIdempotencyRecord{},
		} {
			if !tx.Migrator().HasTable(model) {
				continue
			}
			if err := tx.Where("sync_path_id = ?", id).Delete(model).Error; err != nil {
				return err
			}
		}
		if committed != nil {
			return committed(tx)
		}
		return nil
	})
	unlockCleanup()
	finish()
	release()
	if err == nil {
		NotifyStrmOriginsChanged()
	}
	return err
}

func snapshotSyncPathToDirectoryUploadRule(rule *DirectoryUploadRule, syncPath *SyncPath) {
	if rule == nil || syncPath == nil {
		return
	}
	if syncPath.SourceType != "" {
		rule.SourceType = syncPath.SourceType
	}
	if syncPath.AccountId > 0 {
		rule.AccountId = syncPath.AccountId
	}
	if strings.TrimSpace(syncPath.LocalPath) != "" {
		rule.LocalStrmPath = syncPath.LocalPath
	}
	copiedCustom := false
	if strings.TrimSpace(rule.StrmBaseURL) == "" && strings.TrimSpace(syncPath.StrmBaseUrl) != "" {
		rule.StrmBaseURL = syncPath.StrmBaseUrl
		copiedCustom = true
	}
	if rule.StrmUrlPathMode <= 0 && syncPath.AddPath > 0 {
		rule.StrmUrlPathMode = syncPath.AddPath
		copiedCustom = true
	}
	if isEmptyDirectoryUploadJSONSlice(rule.VideoExtsJSON) && !isEmptyDirectoryUploadJSONSlice(syncPath.VideoExt) {
		rule.VideoExtsJSON = syncPath.VideoExt
		copiedCustom = true
	}
	if isEmptyDirectoryUploadJSONSlice(rule.MetaExtsJSON) && !isEmptyDirectoryUploadJSONSlice(syncPath.MetaExt) {
		rule.MetaExtsJSON = syncPath.MetaExt
		copiedCustom = true
	}
	if isEmptyDirectoryUploadJSONSlice(rule.ExcludeNamesJSON) && !isEmptyDirectoryUploadJSONSlice(syncPath.ExcludeName) {
		rule.ExcludeNamesJSON = syncPath.ExcludeName
		copiedCustom = true
	}
	if isEmptyDirectoryUploadJSONSlice(rule.ExcludeNameRegexesJSON) && !isEmptyDirectoryUploadJSONSlice(syncPath.ExcludeNameRegex) {
		rule.ExcludeNameRegexesJSON = syncPath.ExcludeNameRegex
		copiedCustom = true
	}
	rule.NormalizeMinVideoSizeBytes()
	if rule.MinVideoSizeBytes == nil && syncPath.MinVideoSizeBytes >= 0 && syncPath.CustomConfig {
		sizeBytes := syncPath.MinVideoSizeBytes
		rule.MinVideoSizeBytes = &sizeBytes
		copiedCustom = true
	}
	if copiedCustom && syncPath.CustomConfig {
		rule.CustomStrmConfig = true
	}
}

func isEmptyDirectoryUploadJSONSlice(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	return trimmed == "" || trimmed == "[]" || trimmed == "null"
}

func cleanupBoundaryChanged(existing *DirectoryUploadRule, next *DirectoryUploadRule) bool {
	if existing == nil || next == nil || !existing.DeleteSourceAfterSuccess {
		return false
	}
	return (existing.Enabled && !next.Enabled) || cleanupScopeBoundaryChanged(existing, next)
}

func cleanupScopeBoundaryChanged(existing *DirectoryUploadRule, next *DirectoryUploadRule) bool {
	if existing == nil || next == nil || !existing.DeleteSourceAfterSuccess {
		return false
	}
	return !next.DeleteSourceAfterSuccess ||
		existing.StrmEnabled != next.StrmEnabled ||
		existing.AccountId != next.AccountId ||
		existing.SourceType != next.SourceType ||
		cleanLocalPath(existing.MonitorPath) != cleanLocalPath(next.MonitorPath) ||
		existing.Recursive != next.Recursive ||
		cleanRemotePath(existing.RemoteRootPath) != cleanRemotePath(next.RemoteRootPath) ||
		strings.TrimSpace(existing.RemoteRootId) != strings.TrimSpace(next.RemoteRootId)
}

// DirectoryUploadRuntimeRule 是规则与同步目录扩展名的只读查询结果，不参与建表。
type DirectoryUploadRuntimeRule struct {
	DirectoryUploadRule
	VideoExt string `gorm:"column:video_ext"`
	MetaExt  string `gorm:"column:meta_ext"`
}

const directoryUploadRuntimeSelectSQL = "directory_upload_rules.*, " +
	"COALESCE(NULLIF(NULLIF(directory_upload_rules.video_exts_json, ''), '[]'), NULLIF(NULLIF(sync_paths.video_exts_json, ''), '[]'), '') AS video_ext, " +
	"COALESCE(NULLIF(NULLIF(directory_upload_rules.meta_exts_json, ''), '[]'), NULLIF(NULLIF(sync_paths.meta_exts_json, ''), '[]'), '') AS meta_ext"

// GetEnabledDirectoryUploadRules 查询启用规则及其生效扩展名（规则自配优先，否则继承绑定同步目录）。
func GetEnabledDirectoryUploadRules() ([]*DirectoryUploadRuntimeRule, error) {
	var rules []*DirectoryUploadRuntimeRule
	if err := db.Db.
		Model(&DirectoryUploadRule{}).
		Select(directoryUploadRuntimeSelectSQL).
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

// GetDirectoryUploadRuntimeRuleByID 按 ID 查询单条规则及其生效扩展名。
func GetDirectoryUploadRuntimeRuleByID(id uint) (*DirectoryUploadRuntimeRule, error) {
	var rule DirectoryUploadRuntimeRule
	if err := db.Db.
		Model(&DirectoryUploadRule{}).
		Select(directoryUploadRuntimeSelectSQL).
		Joins("LEFT JOIN sync_paths ON sync_paths.id = directory_upload_rules.sync_path_id").
		Where("directory_upload_rules.id = ?", id).
		First(&rule).Error; err != nil {
		return nil, err
	}
	rule.LoadIgnorePatterns()
	return &rule, nil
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

// GetDirectoryUploadRuleByID 按 ID 查询目录监控上传规则。
func GetDirectoryUploadRuleByID(id uint) (*DirectoryUploadRule, error) {
	return GetDirectoryUploadRuleById(id)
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

// ListDirectoryUploadRules 按过滤条件查询目录监控上传规则列表（filter 为 nil 时返回全部规则）。
func ListDirectoryUploadRules(filter *DirectoryUploadRuleFilter) ([]*DirectoryUploadRule, error) {
	var rules []*DirectoryUploadRule
	query := db.Db.Model(&DirectoryUploadRule{}).Order("id ASC")
	if filter != nil {
		if filter.SyncPathID != nil && *filter.SyncPathID > 0 {
			query = query.Where("sync_path_id = ?", *filter.SyncPathID)
		} else if filter.Unbound != nil {
			if *filter.Unbound {
				query = query.Where("sync_path_id IS NULL")
			} else {
				query = query.Where("sync_path_id IS NOT NULL")
			}
		}
		if filter.Enabled != nil {
			query = query.Where("enabled = ?", *filter.Enabled)
		}
		if filter.AccountID != nil && *filter.AccountID > 0 {
			query = query.Where("account_id = ?", *filter.AccountID)
		}
		if filter.SourceType != "" {
			query = query.Where("source_type = ?", filter.SourceType)
		}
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
		return nil, fmt.Errorf("同步目录 %d 不存在: %w", syncPathID, gorm.ErrRecordNotFound)
	}

	unlock := LockDirectoryUploadCleanupMutation()
	defer unlock()
	var saved []*DirectoryUploadRule
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		var err error
		saved, err = SaveDirectoryUploadRulesForSyncPathWithDB(tx, syncPath, enabled, rules)
		return err
	})
	unlock()
	if err != nil {
		return nil, err
	}
	NotifyStrmOriginsChanged()
	return saved, nil
}

// SaveDirectoryUploadRulesForSyncPathWithDB 在指定事务中保存最终目录上传规则集合。
func SaveDirectoryUploadRulesForSyncPathWithDB(tx *gorm.DB, syncPath *SyncPath, enabled bool, rules []*DirectoryUploadRule) ([]*DirectoryUploadRule, error) {
	if tx == nil {
		return nil, errors.New("数据库连接为空")
	}
	if syncPath == nil || syncPath.ID == 0 {
		return nil, fmt.Errorf("同步目录不存在: %w", gorm.ErrRecordNotFound)
	}
	if err := acquireDirectoryUploadScopeAdvisoryLock(tx); err != nil {
		return nil, err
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
			return nil, newDirectoryUploadValidationError("目录监控上传规则为空")
		}
		if rule.SyncPathIDValue() != syncPathID {
			return nil, newDirectoryUploadValidationErrorf("目录监控上传规则 %d 不属于当前同步目录", rule.ID)
		}
		if rule.ID > 0 {
			if _, seen := seenRuleIDs[rule.ID]; seen {
				return nil, newDirectoryUploadValidationErrorf("目录监控上传规则 %d 重复提交", rule.ID)
			}
			seenRuleIDs[rule.ID] = struct{}{}
			if _, ok := existingByID[rule.ID]; !ok {
				return nil, newDirectoryUploadValidationErrorf("目录监控上传规则 %d 不属于当前同步目录", rule.ID)
			}
		} else {
			rule.StrmEnabled = true
			rule.RefreshMediaServers = true
		}
		if rule.SourceType == "" {
			rule.SourceType = syncPath.SourceType
		}
		if strings.TrimSpace(syncPath.LocalPath) != "" {
			rule.LocalStrmPath = syncPath.LocalPath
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
		return nil, newDirectoryUploadValidationError("目录监控上传已启用，请至少启用一条规则")
	}
	syncPath.DirectoryUploadEnabled = enabled && hasEnabledDirectoryUploadRule(finalRules)
	if err := validateEnabledDirectoryUploadRuleSet(finalRules); err != nil {
		return nil, err
	}
	if len(finalRules) > 0 {
		var otherRules []*DirectoryUploadRule
		if err := tx.Model(&DirectoryUploadRule{}).
			Where("sync_path_id IS NULL OR sync_path_id <> ?", syncPathID).
			Order("id ASC").
			Find(&otherRules).Error; err != nil {
			return nil, fmt.Errorf("查询其他目录监控上传规则失败：%w", err)
		}
		for _, rule := range finalRules {
			for _, other := range otherRules {
				if err := validateDirectoryUploadRulePair(rule, other); err != nil {
					return nil, err
				}
			}
		}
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
	resetProcessedIDs := make([]uint, 0)
	for _, rule := range finalRules {
		if rule.ID == 0 {
			continue
		}
		existing := existingByID[rule.ID]
		if cleanupBoundaryChanged(existing, rule) {
			changedBoundaryIDs = append(changedBoundaryIDs, rule.ID)
		}
		if cleanupScopeBoundaryChanged(existing, rule) {
			resetProcessedIDs = append(resetProcessedIDs, rule.ID)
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
	// 仅删除规则或实质修改作用域/删源边界时清理处理账本；单纯停用规则保留账本，避免重启用时重复上传。
	processedResetRuleIDs := append(append([]uint{}, deletedIDs...), resetProcessedIDs...)
	if len(processedResetRuleIDs) > 0 {
		if err := tx.Where("rule_id IN ?", processedResetRuleIDs).Delete(&DirectoryUploadProcessedFile{}).Error; err != nil {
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

const directoryUploadCleanupRuleBatchSize = 500

func cancelPendingDirectoryUploadCleanupWithDB(tx *gorm.DB, ruleIDs []uint) error {
	ruleIDs = uniqueUintIds(ruleIDs)
	if len(ruleIDs) == 0 || !tx.Migrator().HasTable(&DbUploadTask{}) {
		return nil
	}
	hasProcessedTable := tx.Migrator().HasTable(&DirectoryUploadProcessedFile{})
	updates := map[string]any{
		"source_cleanup_status": UploadSourceCleanupStatusNone,
		"source_cleanup_error":  "目录上传规则或清理边界已变更，取消源文件清理",
	}
	for start := 0; start < len(ruleIDs); start += directoryUploadCleanupRuleBatchSize {
		end := min(start+directoryUploadCleanupRuleBatchSize, len(ruleIDs))
		batch := ruleIDs[start:end]
		query := tx.Model(&DbUploadTask{}).Where(UploadTaskPendingSourceCleanupPredicateSQL)
		if hasProcessedTable {
			query = query.Where(
				"directory_upload_rule_id IN ? OR EXISTS (SELECT 1 FROM directory_upload_processed_files p WHERE p.upload_task_id = upload_tasks.id AND p.rule_id IN ?)",
				batch,
				batch,
			)
		} else {
			query = query.Where("directory_upload_rule_id IN ?", batch)
		}
		if err := query.Updates(updates).Error; err != nil {
			return err
		}
	}
	return nil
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
	customStrmConfig := rule.CustomStrmConfig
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
	rule.CustomStrmConfig = customStrmConfig
	rule.RefreshMediaServers = refreshMediaServers
	return handle.Model(rule).Updates(map[string]any{
		"enabled":                     enabled,
		"recursive":                   recursive,
		"upload_metadata":             uploadMetadata,
		"startup_scan_enabled":        startupScanEnabled,
		"delete_source_after_success": deleteSourceAfterSuccess,
		"strm_enabled":                strmEnabled,
		"custom_strm_config":          customStrmConfig,
		"refresh_media_servers":       refreshMediaServers,
	}).Error
}

func validateDirectoryUploadRuleWithDB(tx *gorm.DB, rule *DirectoryUploadRule) error {
	if rule == nil {
		return newDirectoryUploadValidationError("目录监控上传规则为空")
	}
	if syncPathID := rule.SyncPathIDValue(); syncPathID > 0 {
		var syncPath SyncPath
		if err := tx.First(&syncPath, syncPathID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("同步目录 %d 不存在: %w", syncPathID, gorm.ErrRecordNotFound)
			}
			return fmt.Errorf("查询同步目录 %d 失败：%w", syncPathID, err)
		}
		rule.SourceType = syncPath.SourceType
		if syncPath.AccountId > 0 {
			rule.AccountId = syncPath.AccountId
		}
		rule.LocalStrmPath = syncPath.LocalPath
		return rule.ValidateWithSyncPath(&syncPath)
	}
	rule.SyncPathId = nil
	if rule.SourceType != "" {
		if err := validateDirectoryUploadSourceType(rule.SourceType); err != nil {
			return err
		}
	}
	if rule.AccountId == 0 {
		return rule.ValidateStandalone()
	}
	if tx != nil && tx.Migrator().HasTable(&Account{}) {
		var account Account
		if err := tx.First(&account, rule.AccountId).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("账号 %d 不存在: %w", rule.AccountId, gorm.ErrRecordNotFound)
			}
			return fmt.Errorf("查询账号 %d 失败：%w", rule.AccountId, err)
		}
		if rule.SourceType == "" {
			rule.SourceType = account.SourceType
		} else if account.SourceType != rule.SourceType {
			return newDirectoryUploadValidationErrorf("账号 %d 的网盘来源类型（%s）与规则来源类型（%s）不一致", account.ID, account.SourceType, rule.SourceType)
		}
	}
	return rule.ValidateStandalone()
}

func validateDirectoryUploadSourceType(sourceType SourceType) error {
	switch sourceType {
	case SourceType115, SourceTypeBaiduPan, SourceTypeOpenList:
		return nil
	default:
		return newDirectoryUploadValidationErrorf("不支持的网盘来源类型：%s", sourceType)
	}
}

// ValidateStandalone 校验独立（未绑定同步目录）目录监控上传规则。
func (rule *DirectoryUploadRule) ValidateStandalone() error {
	if rule == nil {
		return newDirectoryUploadValidationError("目录监控上传规则为空")
	}
	rule.NormalizeMinVideoSizeBytes()
	if rule.SourceType == "" {
		rule.SourceType = SourceType115
	}
	if err := validateDirectoryUploadSourceType(rule.SourceType); err != nil {
		return err
	}
	if rule.AccountId == 0 {
		return newDirectoryUploadValidationError("网盘账号不能为空")
	}
	monitorPath := cleanLocalPath(rule.MonitorPath)
	if monitorPath == "" {
		return newDirectoryUploadValidationError("监控目录不能为空")
	}
	if cleanRemotePath(rule.RemoteRootPath) == "" {
		return newDirectoryUploadValidationError("远端上传根目录不能为空")
	}
	if rule.SourceType == SourceType115 && strings.TrimSpace(rule.RemoteRootId) == "" {
		return newDirectoryUploadValidationError("远端上传根目录 ID 不能为空")
	}
	if rule.StrmEnabled {
		localStrmPath := cleanLocalPath(rule.LocalStrmPath)
		if localStrmPath == "" {
			return newDirectoryUploadValidationError("独立监控启用 STRM 生成时本地 STRM 输出目录不能为空")
		}
		cmpMonitor := cleanLocalPathForDirectoryUploadCompare(monitorPath)
		cmpStrm := cleanLocalPathForDirectoryUploadCompare(localStrmPath)
		if cmpMonitor == cmpStrm {
			return newDirectoryUploadValidationError("监控目录不能等于 STRM 本地目录")
		}
		if rule.Recursive && isLocalPathWithinDirectoryUploadMonitor(cmpStrm, cmpMonitor) {
			return newDirectoryUploadValidationError("STRM 本地输出目录不能位于递归监控目录内")
		}
	}
	return nil
}

// ValidateWithSyncPath 校验目录监控上传规则和同步目录的路径边界。
func (rule *DirectoryUploadRule) ValidateWithSyncPath(syncPath *SyncPath) error {
	if rule == nil {
		return newDirectoryUploadValidationError("目录监控上传规则为空")
	}
	if syncPath == nil {
		return newDirectoryUploadValidationError("同步目录为空")
	}
	rule.NormalizeMinVideoSizeBytes()
	effectiveSourceType := rule.SourceType
	if effectiveSourceType == "" {
		effectiveSourceType = syncPath.SourceType
	}
	if effectiveSourceType != "" {
		if err := validateDirectoryUploadSourceType(effectiveSourceType); err != nil {
			return err
		}
	}

	monitorPath := cleanLocalPath(rule.MonitorPath)
	localPath := cleanLocalPath(syncPath.LocalPath)
	if monitorPath == "" {
		return newDirectoryUploadValidationError("监控目录不能为空")
	}
	if localPath != "" {
		cmpMonitor := cleanLocalPathForDirectoryUploadCompare(monitorPath)
		cmpLocal := cleanLocalPathForDirectoryUploadCompare(localPath)
		if cmpMonitor == cmpLocal {
			return newDirectoryUploadValidationError("监控目录不能等于 STRM 本地目录")
		}
		if rule.StrmEnabled && rule.Recursive && isLocalPathWithinDirectoryUploadMonitor(cmpLocal, cmpMonitor) {
			return newDirectoryUploadValidationError("STRM 本地输出目录不能位于递归监控目录内")
		}
	}

	remoteRootPath := cleanRemotePath(rule.RemoteRootPath)
	syncRemotePath := cleanRemotePath(syncPath.RemotePath)
	if remoteRootPath == "" {
		return newDirectoryUploadValidationError("远端上传根目录不能为空")
	}
	if (effectiveSourceType == "" || effectiveSourceType == SourceType115) && strings.TrimSpace(rule.RemoteRootId) == "" {
		return newDirectoryUploadValidationError("远端上传根目录 ID 不能为空")
	}
	if syncRemotePath == "" {
		return newDirectoryUploadValidationError("同步远端目录不能为空")
	}
	if !isRemotePathWithin(remoteRootPath, syncRemotePath) {
		return newDirectoryUploadValidationErrorf("远端上传根目录 %s 不在同步远端目录 %s 下", remoteRootPath, syncRemotePath)
	}
	return nil
}

// ValidateDirectoryUploadRuleScope 校验全站目录监控规则是否重复或重叠。
func ValidateDirectoryUploadRuleScope(rule *DirectoryUploadRule) error {
	return ValidateDirectoryUploadRuleScopeWithDB(db.Db, rule)
}

// ValidateDirectoryUploadRuleScopeWithDB 在指定事务中校验目录监控规则是否重复、监控嵌套或输出重叠。
func ValidateDirectoryUploadRuleScopeWithDB(tx *gorm.DB, rule *DirectoryUploadRule) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	if rule == nil {
		return newDirectoryUploadValidationError("目录监控上传规则为空")
	}
	if err := acquireDirectoryUploadScopeAdvisoryLock(tx); err != nil {
		return err
	}
	var rules []*DirectoryUploadRule
	query := tx.Model(&DirectoryUploadRule{})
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
		return newDirectoryUploadValidationError("目录监控上传规则为空")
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
	rule.applyExplicitDefaults()
	if rule.ID == 0 {
		rule.Recursive = true
		rule.StartupScanEnabled = true
	}
}

// NormalizeMinVideoSizeBytes 将负数最小视频大小阈值统一归一化为 nil（唯一继承语义），并隔离调用方指针。
func (rule *DirectoryUploadRule) NormalizeMinVideoSizeBytes() {
	if rule == nil || rule.MinVideoSizeBytes == nil {
		return
	}
	if *rule.MinVideoSizeBytes < 0 {
		rule.MinVideoSizeBytes = nil
		return
	}
	v := *rule.MinVideoSizeBytes
	rule.MinVideoSizeBytes = &v
}

func (rule *DirectoryUploadRule) applyExplicitDefaults() {
	if rule.WatchMode == "" {
		rule.WatchMode = DirectoryUploadWatchModeAuto
	}
	if rule.ProcessedCacheTTLSeconds <= 0 {
		rule.ProcessedCacheTTLSeconds = 600
	}
	if rule.OverwriteMode == "" {
		rule.OverwriteMode = DirectoryUploadOverwriteSkipSame
	}
	if rule.StrmUrlPathMode == 0 {
		rule.StrmUrlPathMode = -1
	}
	if strings.TrimSpace(rule.ExcludeNameRegexesJSON) == "" {
		rule.ExcludeNameRegexesJSON = "[]"
	}
	rule.NormalizeMinVideoSizeBytes()
}

func cleanLocalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

// CleanLocalPathForDirectoryUploadCompare 规范化目录监控本地路径用于包含与重叠比较。
func CleanLocalPathForDirectoryUploadCompare(p string) string {
	return cleanLocalPathForDirectoryUploadCompare(p)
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

// CleanRemotePath 规范化网盘远端路径（统一斜杠前缀与 Clean）。
func CleanRemotePath(p string) string {
	return cleanRemotePath(p)
}

func cleanRemotePath(p string) string {
	if strings.TrimSpace(p) == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return pathpkg.Clean(p)
}

// IsRemotePathWithin 判断远端路径是否位于基准路径之下（含相等）。
func IsRemotePathWithin(remotePath string, basePath string) bool {
	return isRemotePathWithin(remotePath, basePath)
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
		remoteRootID == existingRemoteRootID &&
		rule.AccountId == existing.AccountId {
		return newDirectoryUploadValidationErrorf("目录监控上传规则重复：监控目录 %s 已绑定到目标目录 %s", rule.MonitorPath, rule.RemoteRootPath)
	}
	if !rule.Enabled || !existing.Enabled {
		return nil
	}
	if monitorPath == existingMonitorPath {
		return newDirectoryUploadValidationErrorf("目录监控上传规则重叠：监控目录 %s 已被规则 %d 使用", rule.MonitorPath, existing.ID)
	}
	if existing.Recursive && isLocalPathWithinDirectoryUploadMonitor(monitorPath, existingMonitorPath) {
		return newDirectoryUploadValidationErrorf("目录监控上传规则重叠：监控目录 %s 位于递归监控目录 %s 下", rule.MonitorPath, existing.MonitorPath)
	}
	if rule.Recursive && isLocalPathWithinDirectoryUploadMonitor(existingMonitorPath, monitorPath) {
		return newDirectoryUploadValidationErrorf("目录监控上传规则重叠：已有监控目录 %s 位于递归监控目录 %s 下", existing.MonitorPath, rule.MonitorPath)
	}
	if rule.StrmEnabled && existingMonitorPath != "" {
		if strmOut := cleanLocalPathForDirectoryUploadCompare(rule.LocalStrmPath); strmOut != "" &&
			(strmOut == existingMonitorPath || (existing.Recursive && isLocalPathWithinDirectoryUploadMonitor(strmOut, existingMonitorPath))) {
			return newDirectoryUploadValidationErrorf("目录监控输出重叠：STRM 本地输出目录 %s 与规则 %d 的监控目录 %s 重叠", rule.LocalStrmPath, existing.ID, existing.MonitorPath)
		}
	}
	if existing.StrmEnabled && monitorPath != "" {
		if existingOut := cleanLocalPathForDirectoryUploadCompare(existing.LocalStrmPath); existingOut != "" &&
			(existingOut == monitorPath || (rule.Recursive && isLocalPathWithinDirectoryUploadMonitor(existingOut, monitorPath))) {
			return newDirectoryUploadValidationErrorf("目录监控输出重叠：监控目录 %s 与规则 %d 的 STRM 本地输出目录 %s 重叠", rule.MonitorPath, existing.ID, existing.LocalStrmPath)
		}
	}
	return nil
}

// IsLocalPathWithinDirectoryUploadMonitor 判断本地路径是否严格位于目录监控根目录之下。
func IsLocalPathWithinDirectoryUploadMonitor(path string, monitorPath string) bool {
	return isLocalPathWithinDirectoryUploadMonitor(path, monitorPath)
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
