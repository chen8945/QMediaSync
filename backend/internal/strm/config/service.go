package syncconfig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
	syncscope "qmediasync/internal/syncscope"

	"gorm.io/gorm"
)

const (
	ErrorCodeInvalidRequest       = "INVALID_REQUEST"
	ErrorCodeAccountSourceInvalid = "ACCOUNT_SOURCE_INVALID"
	ErrorCodeSyncPathNotFound     = "SYNC_PATH_NOT_FOUND"
	ErrorCodeRuleOwnership        = "DIRECTORY_UPLOAD_RULE_OWNERSHIP"
	ErrorCodeRuleBoundary         = "DIRECTORY_UPLOAD_RULE_BOUNDARY"
	ErrorCodeRuleConflict         = "DIRECTORY_UPLOAD_RULE_CONFLICT"
	ErrorCodeIdempotencyConflict  = "IDEMPOTENCY_CONFLICT"
	ErrorCodeDatabaseSave         = "DATABASE_SAVE_FAILED"
)

// FieldError 描述可定位到基础字段或规则 client_id 的校验错误。
type FieldError struct {
	ClientID string `json:"client_id,omitempty"`
	Field    string `json:"field"`
	Message  string `json:"message"`
}

// SaveError 是同步目录聚合保存业务错误。
type SaveError struct {
	Code        string
	Message     string
	FieldErrors []FieldError
	Cause       error
}

func (err *SaveError) Error() string {
	if err == nil {
		return ""
	}
	return err.Message
}

func (err *SaveError) Unwrap() error {
	if err == nil {
		return nil
	}
	return err.Cause
}

// SyncPathInput 描述同步目录基础配置。
type SyncPathInput struct {
	RootPathParts []cloudtypes.PathSegment `json:",omitempty"`
	SourceType    models.SourceType
	AccountID     uint
	BaseCid       string
	LocalPath     string
	RemotePath    string
	EnableCron    bool
	CustomConfig  bool
	Setting       models.SettingStrm
}

// DirectoryUploadRuleInput 描述一条目录监控上传规则。
type DirectoryUploadRuleInput struct {
	ClientID                 string
	ID                       uint
	Enabled                  bool
	MonitorPath              string
	RemoteRootPath           string
	RemoteRootID             string
	Recursive                bool
	UploadMetadata           bool
	WatchMode                models.DirectoryUploadWatchMode
	StartupScanEnabled       bool
	ProcessedCacheTTLSeconds int
	DeleteSourceAfterSuccess bool
	IgnorePatterns           []string
	OverwriteMode            models.DirectoryUploadOverwriteMode
}

// DirectoryUploadInput 描述同步目录的目录上传最终配置。
type DirectoryUploadInput struct {
	Enabled bool
	Rules   []DirectoryUploadRuleInput
}

// SaveSyncPathCommand 保存同步目录聚合。
type SaveSyncPathCommand struct {
	ID              uint
	IdempotencyKey  string
	SyncPath        SyncPathInput
	DirectoryUpload *DirectoryUploadInput
}

// DirectoryUploadResult 是聚合保存后的目录上传配置。
type DirectoryUploadResult struct {
	Enabled bool                          `json:"enabled"`
	Rules   []*models.DirectoryUploadRule `json:"rules"`
}

// SaveSyncPathResult 是同步目录聚合保存结果。
type SaveSyncPathResult struct {
	SyncPath        *models.SyncPath      `json:"sync_path"`
	DirectoryUpload DirectoryUploadResult `json:"directory_upload"`
	Warnings        []string              `json:"warnings"`
	OriginsChanged  bool                  `json:"origins_changed,omitempty"`
	ApplyServices   []string              `json:"-"`
}

// ServiceOptions 配置同步目录保存及事务提交行为。
type ServiceOptions struct {
	DB                   *gorm.DB
	CreateLocalDirectory func(string) error
	RunTransaction       func(context.Context, *gorm.DB, func(*gorm.DB) error) error
	Committed            func(*gorm.DB, *SaveSyncPathResult) error
}

// Service 保存同步目录配置聚合。
type Service struct {
	db                   *gorm.DB
	createLocalDirectory func(string) error
	runTransaction       func(context.Context, *gorm.DB, func(*gorm.DB) error) error
	committed            func(*gorm.DB, *SaveSyncPathResult) error
}

// NewService 创建同步目录配置保存服务。
func NewService(options ServiceOptions) *Service {
	handle := options.DB
	if handle == nil {
		handle = db.Db
	}
	createLocalDirectory := options.CreateLocalDirectory
	if createLocalDirectory == nil {
		createLocalDirectory = func(string) error { return nil }
	}
	runTransaction := options.RunTransaction
	if runTransaction == nil {
		runTransaction = func(ctx context.Context, handle *gorm.DB, fn func(*gorm.DB) error) error {
			return handle.WithContext(ctx).Transaction(fn)
		}
	}
	return &Service{
		db:                   handle,
		createLocalDirectory: createLocalDirectory,
		runTransaction:       runTransaction,
		committed:            options.Committed,
	}
}

// ErrScopeRequired 表示当前配置需要文件范围协调，立即提交不做写入。
var ErrScopeRequired = errors.New("目录配置变化需要范围协调")

// Save 原子保存同步目录和监控规则，位置变更先在事务外协调。
func (service *Service) Save(ctx context.Context, command SaveSyncPathCommand) (*SaveSyncPathResult, error) {
	for {
		result, err := service.save(ctx, command, false)
		if !errors.Is(err, ErrScopeRequired) {
			return result, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

// SaveImmediately 只提交无需范围等待的配置，变化时交回后台入口。
func (service *Service) SaveImmediately(ctx context.Context, command SaveSyncPathCommand) (*SaveSyncPathResult, error) {
	return service.save(ctx, command, true)
}

func (service *Service) save(ctx context.Context, command SaveSyncPathCommand, immediateOnly bool) (*SaveSyncPathResult, error) {
	if service == nil || service.db == nil {
		return nil, newSaveError(ErrorCodeDatabaseSave, "数据库连接为空", nil)
	}
	if err := validateCommand(command); err != nil {
		return nil, err
	}
	directoryInput, err := normalizeDirectoryUploadInput(command.SyncPath.SourceType, command.DirectoryUpload)
	if err != nil {
		return nil, err
	}
	nextPath := &models.SyncPath{
		SourceType: command.SyncPath.SourceType, AccountId: command.SyncPath.AccountID,
		LocalPath: command.SyncPath.LocalPath, RemotePath: command.SyncPath.RemotePath,
	}
	nextPath.BaseCid = command.SyncPath.BaseCid
	if err := nextPath.Set115RootPaths(command.SyncPath.RootPathParts); err != nil {
		return nil, newSaveError(ErrorCodeInvalidRequest, err.Error(), err)
	}
	release := func() {}
	var previous *models.SyncPath
	var preview *models.SyncPath
	immediate := false
	if command.ID != 0 {
		previous = &models.SyncPath{}
		err = service.db.WithContext(ctx).First(previous, command.ID).Error
		if err == nil {
			err = validateImmutableSyncPathFields(previous, command.SyncPath)
		}
		if err == nil {
			previewEnabled := false
			if directoryInput != nil {
				previewEnabled = directoryInput.Enabled
			}
			preview, err = models.PreviewSyncPathUpdate(previous, command.writeInput(previewEnabled))
		}
		if err == nil {
			immediate, err = service.canSaveImmediately(ctx, previous, preview, directoryInput)
		}
	}
	if err == nil && immediateOnly && !immediate {
		return nil, ErrScopeRequired
	}
	positionChanged := command.ID == 0
	if err == nil && immediate {
		nextPath = preview
	} else if err == nil && command.ID == 0 {
		nextPath.RemotePath = models.NormalizeSyncRemotePath(nextPath.SourceType, nextPath.RemotePath, command.SyncPath.RootPathParts)
		release, err = syncscope.Acquire(ctx, nextPath.Scope())
	} else if err == nil {
		nextPath.RootPathParts = command.SyncPath.RootPathParts
		previous, release, err = models.AcquireSyncPathConfigScope(ctx, service.db, command.ID, nextPath)
		if err == nil {
			positionChanged = !samePosition(previous, nextPath)
		}
	}
	if err != nil {
		if saveErr, ok := errors.AsType[*SaveError](err); ok {
			return nil, saveErr
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, newSaveError(ErrorCodeSyncPathNotFound, "同步目录不存在", err)
		}
		return nil, newSaveError(ErrorCodeDatabaseSave, "保存同步目录失败", err)
	}
	defer release()
	idempotencyKey := strings.TrimSpace(command.IdempotencyKey)
	idempotencyKeyHash := hashIdempotencyKey(idempotencyKey)
	var result *SaveSyncPathResult
	replayed := false
	finishPosition := func() {}
	if positionChanged {
		finishPosition = models.BeginSyncPositionMutation()
	}
	defer finishPosition()
	err = service.runTransaction(ctx, service.db, func(tx *gorm.DB) error {
		if command.ID == 0 && idempotencyKey != "" {
			existing, found, err := findIdempotencyRecordWithDB(tx, idempotencyKeyHash)
			if err != nil {
				return err
			}
			if found {
				if existing.Status != "completed" || existing.SyncPathId == 0 {
					return newSaveError(ErrorCodeIdempotencyConflict, "相同幂等键的创建请求正在处理", nil)
				}
				result, err = loadAggregateWithDB(tx, existing.SyncPathId)
				replayed = err == nil
				return err
			}
			if err := tx.Create(&models.SyncPathIdempotencyRecord{KeyHash: idempotencyKeyHash, Status: "pending"}).Error; err != nil {
				return newSaveError(ErrorCodeIdempotencyConflict, "幂等键冲突", err)
			}
		}
		if replayed {
			return nil
		}
		writeInput := command.writeInput(directoryInput != nil && directoryInput.Enabled)
		writeInput.RemotePath = nextPath.RemotePath

		if len(writeInput.RootPathParts) == 0 {
			writeInput.RootPathParts = nextPath.RootPathParts
		}
		var syncPath *models.SyncPath
		var err error
		if command.ID != 0 {
			syncPath = &models.SyncPath{}
			if err = tx.First(syncPath, command.ID).Error; errors.Is(err, gorm.ErrRecordNotFound) {
				return newSaveError(ErrorCodeSyncPathNotFound, "同步目录不存在", err)
			}
			if err != nil {
				return err
			}
			if immediate && !samePosition(syncPath, nextPath) {
				return ErrScopeRequired
			}
			if err := validateImmutableSyncPathFields(syncPath, command.SyncPath); err != nil {
				return err
			}
		}
		if err := validateAccountWithDB(tx, command.SyncPath); err != nil {
			return err
		}
		var oldRules []*models.DirectoryUploadRule
		if command.ID != 0 {
			oldRules, err = models.GetDirectoryUploadRulesWithDB(tx, command.ID)
		}
		if err != nil {
			return err
		}
		var oldPath *models.SyncPath
		if syncPath != nil {
			copy := *syncPath
			copy.DirectoryUploadEnabled = hasEnabledRules(oldRules)
			oldPath = &copy
		}
		if directoryInput == nil && command.ID != 0 {
			writeInput.DirectoryUploadEnabled = hasEnabledRules(oldRules)
		}
		if command.ID == 0 {
			syncPath, err = models.CreateSyncPathWithDB(tx, writeInput)
		} else {
			err = models.UpdateSyncPathWithDB(tx, syncPath, writeInput)
		}
		if err != nil {
			return newSaveError(ErrorCodeDatabaseSave, "保存同步目录失败", err)
		}
		var savedRules []*models.DirectoryUploadRule
		var directoryUploadEnabled bool
		if directoryInput != nil {
			rules, err := buildRulesWithDB(tx, syncPath, directoryInput.Rules)
			if err != nil {
				return err
			}
			savedRules, err = models.SaveDirectoryUploadRulesForSyncPathWithDB(tx, syncPath, directoryInput.Enabled, rules)
			if err != nil {
				return classifyRuleError(err, directoryInput.Rules)
			}
			directoryUploadEnabled = syncPath.DirectoryUploadEnabled
		} else if command.ID != 0 {
			savedRules, err = preserveBoundRulesOnSyncPathUpdateWithDB(tx, oldPath, syncPath, oldRules)
			if err != nil {
				return err
			}
			directoryUploadEnabled = hasEnabledRules(savedRules)
			syncPath.DirectoryUploadEnabled = directoryUploadEnabled
		} else {
			savedRules = []*models.DirectoryUploadRule{}
			directoryUploadEnabled = false
			syncPath.DirectoryUploadEnabled = false
		}
		result = &SaveSyncPathResult{
			SyncPath:        syncPath,
			DirectoryUpload: DirectoryUploadResult{Enabled: directoryUploadEnabled, Rules: savedRules},
			Warnings:        []string{},
		}
		if oldPath == nil || oldPath.EnableCron != syncPath.EnableCron || oldPath.Cron != syncPath.Cron {
			result.ApplyServices = append(result.ApplyServices, models.ApplySyncCron)
		}
		positionChangedWithRules := oldPath != nil && len(savedRules) > 0 && !samePosition(oldPath, syncPath)
		if oldPath == nil || oldPath.DirectoryUploadEnabled != syncPath.DirectoryUploadEnabled || oldPath.VideoExt != syncPath.VideoExt || oldPath.MetaExt != syncPath.MetaExt || !sameRules(oldRules, savedRules) || positionChangedWithRules {
			result.ApplyServices = append(result.ApplyServices, models.ApplyDirectoryUpload)
		}
		if oldPath != nil && oldPath.EnableCron == syncPath.EnableCron && sameSettings(oldPath.StrmSetting(), syncPath.StrmSetting()) && oldPath.DirectoryUploadEnabled == syncPath.DirectoryUploadEnabled && sameRules(oldRules, savedRules) && samePosition(oldPath, syncPath) {
			result.ApplyServices = []string{models.ApplySyncCron}
			if syncPath.DirectoryUploadEnabled {
				result.ApplyServices = append(result.ApplyServices, models.ApplyDirectoryUpload)
			}
		}
		result.OriginsChanged = previous == nil || previous.LocalPath != syncPath.LocalPath || previous.RemotePath != syncPath.RemotePath || previous.RootPathsStr != syncPath.RootPathsStr || previous.StrmBaseUrl != syncPath.StrmBaseUrl
		if service.committed != nil {
			if err := service.committed(tx, result); err != nil {
				return err
			}
		}
		if command.ID == 0 && idempotencyKey != "" {
			if err := tx.Model(&models.SyncPathIdempotencyRecord{}).
				Where("key_hash = ?", idempotencyKeyHash).
				Updates(map[string]any{"sync_path_id": syncPath.ID, "status": "completed"}).Error; err != nil {
				return newSaveError(ErrorCodeDatabaseSave, "保存幂等结果失败", err)
			}
		}
		return nil
	})
	finishPosition()
	if errors.Is(err, ErrScopeRequired) {
		return nil, err
	}
	if err != nil {
		if saveErr, ok := errors.AsType[*SaveError](err); ok {
			return nil, saveErr
		}
		return nil, newSaveError(ErrorCodeDatabaseSave, "保存同步目录失败", err)
	}
	if result == nil || replayed {
		return result, nil
	}
	if !immediate {
		if err := service.createLocalDirectory(result.SyncPath.GetFullLocalPath()); err != nil {
			result.Warnings = append(result.Warnings, "同步目录已保存，但创建本地目录失败")
		}
	}
	release()
	if result.OriginsChanged {
		models.NotifyStrmOriginsChanged()
	}
	return result, nil
}

func validateCommand(command SaveSyncPathCommand) error {
	if command.SyncPath.SourceType == "" || strings.TrimSpace(command.SyncPath.BaseCid) == "" ||
		strings.TrimSpace(command.SyncPath.LocalPath) == "" || strings.TrimSpace(command.SyncPath.RemotePath) == "" {
		return newSaveError(ErrorCodeInvalidRequest, "请求格式错误", nil)
	}
	return nil
}

func validateImmutableSyncPathFields(existing *models.SyncPath, input SyncPathInput) error {
	if existing.SourceType != input.SourceType {
		return &SaveError{
			Code:        ErrorCodeInvalidRequest,
			Message:     "同步来源不能修改",
			FieldErrors: []FieldError{{Field: "source_type", Message: "同步来源不能修改"}},
		}
	}
	if existing.AccountId != input.AccountID {
		return &SaveError{
			Code:        ErrorCodeInvalidRequest,
			Message:     "同步账号不能修改",
			FieldErrors: []FieldError{{Field: "account_id", Message: "同步账号不能修改"}},
		}
	}
	return nil
}

func hashIdempotencyKey(key string) string {
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func normalizeDirectoryUploadInput(sourceType models.SourceType, input *DirectoryUploadInput) (*DirectoryUploadInput, error) {
	if input == nil {
		return nil, nil
	}
	if sourceType != models.SourceType115 {
		if input.Enabled || len(input.Rules) > 0 {
			return nil, newSaveError(ErrorCodeInvalidRequest, "非 115 来源不能配置目录监控上传", nil)
		}
		return &DirectoryUploadInput{Rules: []DirectoryUploadRuleInput{}}, nil
	}
	normalized := &DirectoryUploadInput{
		Enabled: input.Enabled,
		Rules:   make([]DirectoryUploadRuleInput, len(input.Rules)),
	}
	copy(normalized.Rules, input.Rules)
	return normalized, nil
}

func hasEnabledRules(rules []*models.DirectoryUploadRule) bool {
	for _, rule := range rules {
		if rule != nil && rule.Enabled {
			return true
		}
	}
	return false
}

// preserveBoundRulesOnSyncPathUpdateWithDB 在更新同步目录且请求未携带 directory_upload 时保留既有绑定规则；
// 若同步目录位置发生变更，则按最新同步目录重新校验并同步规则快照列（不删除规则和已处理账本）。
func preserveBoundRulesOnSyncPathUpdateWithDB(
	tx *gorm.DB,
	oldPath *models.SyncPath,
	syncPath *models.SyncPath,
	oldRules []*models.DirectoryUploadRule,
) ([]*models.DirectoryUploadRule, error) {
	if len(oldRules) == 0 {
		return []*models.DirectoryUploadRule{}, nil
	}
	if oldPath != nil && samePosition(oldPath, syncPath) {
		return oldRules, nil
	}
	for _, oldRule := range oldRules {
		if oldRule == nil {
			continue
		}
		updated := *oldRule
		updated.LocalStrmPath = syncPath.LocalPath
		updated.SourceType = syncPath.SourceType
		updated.AccountId = syncPath.AccountId
		if err := updated.ValidateWithSyncPath(syncPath); err != nil {
			return nil, &SaveError{
				Code:        ErrorCodeRuleBoundary,
				Message:     err.Error(),
				FieldErrors: []FieldError{{Field: ruleFieldForError(err), Message: err.Error()}},
				Cause:       err,
			}
		}
		if err := models.ValidateDirectoryUploadRuleScopeWithDB(tx, &updated); err != nil {
			return nil, classifyRuleError(err, nil)
		}
		if err := tx.Model(&models.DirectoryUploadRule{}).Where("id = ?", updated.ID).Updates(map[string]any{
			"local_strm_path": updated.LocalStrmPath,
			"source_type":     updated.SourceType,
			"account_id":      updated.AccountId,
		}).Error; err != nil {
			return nil, newSaveError(ErrorCodeDatabaseSave, "更新目录监控上传规则快照失败", err)
		}
	}
	reloaded, err := models.GetDirectoryUploadRulesWithDB(tx, syncPath.ID)
	if err != nil {
		return nil, newSaveError(ErrorCodeDatabaseSave, "读取目录监控上传规则失败", err)
	}
	return reloaded, nil
}

func validateAccountWithDB(tx *gorm.DB, input SyncPathInput) error {
	if input.SourceType == models.SourceTypeLocal {
		return nil
	}
	var account models.Account
	if err := tx.First(&account, input.AccountID).Error; err != nil {
		return &SaveError{
			Code:        ErrorCodeAccountSourceInvalid,
			Message:     "账号不存在",
			FieldErrors: []FieldError{{Field: "account_id", Message: "账号不存在"}},
			Cause:       err,
		}
	}
	if account.SourceType != input.SourceType {
		return &SaveError{
			Code:        ErrorCodeAccountSourceInvalid,
			Message:     "账号类型与同步源类型不一致",
			FieldErrors: []FieldError{{Field: "account_id", Message: "账号类型与同步源类型不一致"}},
		}
	}
	return nil
}

func buildRulesWithDB(tx *gorm.DB, syncPath *models.SyncPath, inputs []DirectoryUploadRuleInput) ([]*models.DirectoryUploadRule, error) {
	existingRules, err := models.GetDirectoryUploadRulesWithDB(tx, syncPath.ID)
	if err != nil {
		return nil, newSaveError(ErrorCodeDatabaseSave, "读取目录监控上传规则失败", err)
	}
	existingByID := make(map[uint]*models.DirectoryUploadRule, len(existingRules))
	for _, rule := range existingRules {
		existingByID[rule.ID] = rule
	}
	rules := make([]*models.DirectoryUploadRule, 0, len(inputs))
	for _, input := range inputs {
		rule := &models.DirectoryUploadRule{}
		if input.ID > 0 {
			existing := existingByID[input.ID]
			if existing == nil {
				return nil, &SaveError{Code: ErrorCodeRuleOwnership, Message: "目录监控上传规则不属于当前同步目录", FieldErrors: []FieldError{{ClientID: input.ClientID, Field: "id", Message: "规则不属于当前同步目录"}}}
			}
			*rule = *existing
		}
		rule.SyncPathId = models.UintPtr(syncPath.ID)
		rule.AccountId = syncPath.AccountId
		rule.SourceType = syncPath.SourceType
		rule.Enabled = input.Enabled
		rule.MonitorPath = strings.TrimSpace(input.MonitorPath)
		rule.RemoteRootPath = strings.TrimSpace(input.RemoteRootPath)
		rule.RemoteRootId = strings.TrimSpace(input.RemoteRootID)
		rule.Recursive = input.Recursive
		rule.UploadMetadata = input.UploadMetadata
		rule.WatchMode = input.WatchMode
		if rule.WatchMode == "" {
			rule.WatchMode = models.DirectoryUploadWatchModeAuto
		}
		rule.StabilitySeconds = models.DirectoryUploadDefaultStabilitySeconds
		rule.StabilityCheckIntervalSeconds = models.DirectoryUploadDefaultStabilityCheckIntervalSeconds
		rule.StabilityRequiredCount = models.DirectoryUploadDefaultStabilityRequiredCount
		rule.RescanIntervalSeconds = models.DirectoryUploadDefaultRescanIntervalSeconds
		rule.StartupScanEnabled = input.StartupScanEnabled
		rule.ProcessedCacheTTLSeconds = input.ProcessedCacheTTLSeconds
		if rule.ProcessedCacheTTLSeconds <= 0 {
			rule.ProcessedCacheTTLSeconds = 600
		}
		rule.DeleteSourceAfterSuccess = input.DeleteSourceAfterSuccess
		rule.IgnorePatterns = input.IgnorePatterns
		rule.OverwriteMode = input.OverwriteMode
		if rule.OverwriteMode == "" {
			rule.OverwriteMode = models.DirectoryUploadOverwriteSkipSame
		}
		if err := rule.SetIgnorePatterns(input.IgnorePatterns); err != nil {
			return nil, newSaveError(ErrorCodeInvalidRequest, "目录监控上传规则校验失败", err)
		}
		if err := validateRuleEnums(rule); err != nil {
			return nil, &SaveError{Code: ErrorCodeInvalidRequest, Message: err.Error(), FieldErrors: []FieldError{{ClientID: input.ClientID, Field: ruleFieldForError(err), Message: err.Error()}}, Cause: err}
		}
		if err := rule.ValidateWithSyncPath(syncPath); err != nil {
			return nil, &SaveError{Code: ErrorCodeRuleBoundary, Message: err.Error(), FieldErrors: []FieldError{{ClientID: input.ClientID, Field: ruleFieldForError(err), Message: err.Error()}}, Cause: err}
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func validateRuleEnums(rule *models.DirectoryUploadRule) error {
	switch rule.WatchMode {
	case models.DirectoryUploadWatchModeAuto, models.DirectoryUploadWatchModeFSNotify, models.DirectoryUploadWatchModePolling:
	default:
		return fmt.Errorf("不支持的监控模式：%s", rule.WatchMode)
	}
	switch rule.OverwriteMode {
	case models.DirectoryUploadOverwriteSkipSame, models.DirectoryUploadOverwriteFailConflict, models.DirectoryUploadOverwriteReplaceConflict:
	default:
		return fmt.Errorf("不支持的同名文件处理方式：%s", rule.OverwriteMode)
	}
	return nil
}

func ruleFieldForError(err error) string {
	message := err.Error()
	switch {
	case strings.Contains(message, "监控目录"):
		return "monitor_path"
	case strings.Contains(message, "根目录 ID"):
		return "remote_root_id"
	case strings.Contains(message, "远端"):
		return "remote_root_path"
	case strings.Contains(message, "监控模式"):
		return "watch_mode"
	case strings.Contains(message, "同名文件"):
		return "overwrite_mode"
	default:
		return "rules"
	}
}

func classifyRuleError(err error, inputs []DirectoryUploadRuleInput) error {
	message := err.Error()
	code := ErrorCodeRuleBoundary
	if strings.Contains(message, "重复") || strings.Contains(message, "重叠") || strings.Contains(message, "至少启用") {
		code = ErrorCodeRuleConflict
	}
	fieldErrors := make([]FieldError, 0)
	if code == ErrorCodeRuleConflict {
		for _, input := range inputs {
			if input.ClientID == "" {
				continue
			}
			if strings.Contains(message, "至少启用") || strings.Contains(message, strings.TrimSpace(input.MonitorPath)) {
				fieldErrors = append(fieldErrors, FieldError{
					ClientID: input.ClientID,
					Field:    "monitor_path",
					Message:  message,
				})
			}
		}
	}
	return &SaveError{Code: code, Message: message, FieldErrors: fieldErrors, Cause: err}
}

func findIdempotencyRecordWithDB(tx *gorm.DB, keyHash string) (*models.SyncPathIdempotencyRecord, bool, error) {
	var record models.SyncPathIdempotencyRecord
	err := tx.Where("key_hash = ?", strings.TrimSpace(keyHash)).First(&record).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	return &record, err == nil, err
}

func loadAggregateWithDB(tx *gorm.DB, syncPathID uint) (*SaveSyncPathResult, error) {
	var syncPath models.SyncPath
	if err := tx.First(&syncPath, syncPathID).Error; err != nil {
		return nil, err
	}
	rules, err := models.GetDirectoryUploadRulesWithDB(tx, syncPathID)
	if err != nil {
		return nil, err
	}
	for _, rule := range rules {
		if rule != nil && rule.Enabled {
			syncPath.DirectoryUploadEnabled = true
			break
		}
	}
	return &SaveSyncPathResult{
		SyncPath:        &syncPath,
		DirectoryUpload: DirectoryUploadResult{Enabled: syncPath.DirectoryUploadEnabled, Rules: rules},
		Warnings:        []string{},
	}, nil
}

func newSaveError(code string, message string, cause error) *SaveError {
	return &SaveError{Code: code, Message: message, Cause: cause}
}

func (result SaveSyncPathResult) String() string {
	if result.SyncPath == nil {
		return ""
	}
	return fmt.Sprintf("sync_path:%d", result.SyncPath.ID)
}
