package models

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// DirectoryUploadProcessedResult 是目录监控源文件处理结果。
type DirectoryUploadProcessedResult string

const (
	DirectoryUploadProcessedResultQueued                  DirectoryUploadProcessedResult = "queued"
	DirectoryUploadProcessedResultPendingReplace          DirectoryUploadProcessedResult = "pending_replace"
	DirectoryUploadProcessedResultUploadedPendingStrm     DirectoryUploadProcessedResult = "uploaded_pending_strm"
	DirectoryUploadProcessedResultRemoteExistsPendingStrm DirectoryUploadProcessedResult = "remote_exists_pending_strm"
	DirectoryUploadProcessedResultStrmEnqueueFailed       DirectoryUploadProcessedResult = "strm_enqueue_failed"
	DirectoryUploadProcessedResultUploaded                DirectoryUploadProcessedResult = "uploaded"
	DirectoryUploadProcessedResultRemoteExists            DirectoryUploadProcessedResult = "remote_exists"
	DirectoryUploadProcessedResultSkippedExisting         DirectoryUploadProcessedResult = "skipped_existing"
	DirectoryUploadProcessedResultFailed                  DirectoryUploadProcessedResult = "failed"
)

// DirectoryUploadProcessedFile 保存目录监控源文件处理账本。
type DirectoryUploadProcessedFile struct {
	BaseModel
	RuleId               uint                           `json:"rule_id" gorm:"index"`
	SyncPathId           uint                           `json:"sync_path_id" gorm:"index"`
	AccountId            uint                           `json:"account_id" gorm:"index"`
	ScopeHash            string                         `json:"scope_hash" gorm:"size:64;index"`
	SourceKey            string                         `json:"source_key" gorm:"size:64;uniqueIndex"`
	RelativePath         string                         `json:"relative_path" gorm:"type:text;size:1024"`
	LocalFullPath        string                         `json:"local_full_path" gorm:"type:text;size:1024"`
	SourceFingerprint    string                         `json:"source_fingerprint" gorm:"size:128;index"`
	FileSize             int64                          `json:"file_size"`
	LocalMtimeNs         int64                          `json:"-" gorm:"default:0"`
	Result               DirectoryUploadProcessedResult `json:"result" gorm:"size:32;index"`
	UploadTaskId         uint                           `json:"upload_task_id" gorm:"index"`
	ReplacedRemoteFileId string                         `json:"replaced_remote_file_id" gorm:"size:128;not null;default:''"`
	ProcessedAt          int64                          `json:"processed_at" gorm:"index"` // 处理时间（Unix 毫秒）
	LastSeenAt           int64                          `json:"last_seen_at" gorm:"index"` // 最近发现时间（Unix 毫秒）
}

// BuildDirectoryUploadSourceFingerprint 生成目录监控源文件签名。
// 当前 v1 只包含 size 和 mtime_ns，不包含 ctime、inode 或文件 hash。
func BuildDirectoryUploadSourceFingerprint(size int64, mtimeNs int64) string {
	return fmt.Sprintf("v1:%d:%d", size, mtimeNs)
}

func directoryUploadHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// BuildDirectoryUploadScopeHash 生成目录监控规则处理范围哈希（v2）。
// v2 刻意不包含 sync_path_id，保证绑定、改绑或解绑同步目录不会触发已上传文件的重复上传。
func BuildDirectoryUploadScopeHash(rule *DirectoryUploadRule) string {
	if rule == nil {
		return ""
	}
	monitorPath := filepath.ToSlash(filepath.Clean(rule.MonitorPath))
	remoteRootPath := pathpkg.Clean(strings.ReplaceAll(rule.RemoteRootPath, "\\", "/"))
	remoteRootID := strings.TrimSpace(rule.RemoteRootId)
	raw := fmt.Sprintf(
		"v2\nrule=%d\naccount=%d\nmonitor=%s\nremote_root=%s\nremote_root_id=%s",
		rule.ID,
		rule.AccountId,
		monitorPath,
		remoteRootPath,
		remoteRootID,
	)
	return directoryUploadHash(raw)
}

// BuildDirectoryUploadScopeHashV1 生成历史 v1 范围哈希（含 sync_path_id），仅用于旧账本回退查询。
func BuildDirectoryUploadScopeHashV1(rule *DirectoryUploadRule, syncPathID uint) string {
	if rule == nil {
		return ""
	}
	monitorPath := filepath.ToSlash(filepath.Clean(rule.MonitorPath))
	remoteRootPath := pathpkg.Clean(strings.ReplaceAll(rule.RemoteRootPath, "\\", "/"))
	remoteRootID := strings.TrimSpace(rule.RemoteRootId)
	raw := fmt.Sprintf(
		"v1\nrule=%d\nsync_path=%d\naccount=%d\nmonitor=%s\nremote_root=%s\nremote_root_id=%s",
		rule.ID,
		syncPathID,
		rule.AccountId,
		monitorPath,
		remoteRootPath,
		remoteRootID,
	)
	return directoryUploadHash(raw)
}

func normalizeDirectoryUploadRelativePath(relativePath string) string {
	rel := strings.ReplaceAll(relativePath, "\\", "/")
	return filepath.ToSlash(filepath.Clean(rel))
}

// BuildDirectoryUploadSourceKey 生成目录监控源文件在规则范围内的稳定键。
func BuildDirectoryUploadSourceKey(scopeHash string, relativePath string) string {
	rel := normalizeDirectoryUploadRelativePath(relativePath)
	return directoryUploadHash(scopeHash + "\n" + rel)
}

// IsDirectoryUploadProcessedTerminal 判断处理结果是否为可跳过的终态。
func IsDirectoryUploadProcessedTerminal(result DirectoryUploadProcessedResult) bool {
	switch result {
	case DirectoryUploadProcessedResultUploaded,
		DirectoryUploadProcessedResultRemoteExists,
		DirectoryUploadProcessedResultSkippedExisting:
		return true
	default:
		return false
	}
}

// IsDirectoryUploadProcessedAwaitingStrm 判断处理结果是否需要重试 STRM 入队。
func IsDirectoryUploadProcessedAwaitingStrm(result DirectoryUploadProcessedResult) bool {
	switch result {
	case DirectoryUploadProcessedResultUploadedPendingStrm,
		DirectoryUploadProcessedResultRemoteExistsPendingStrm,
		DirectoryUploadProcessedResultStrmEnqueueFailed:
		return true
	default:
		return false
	}
}

// FindDirectoryUploadProcessedBySourceKey 按源文件稳定键查询处理记录。
func FindDirectoryUploadProcessedBySourceKey(sourceKey string) (*DirectoryUploadProcessedFile, error) {
	if strings.TrimSpace(sourceKey) == "" {
		return nil, errors.New("目录监控源文件 source_key 为空")
	}
	var record DirectoryUploadProcessedFile
	if err := db.Db.Where("source_key = ?", sourceKey).First(&record).Error; err != nil {
		return nil, err
	}
	return &record, nil
}

// FindDirectoryUploadProcessedForRule 按规则与相对路径只读查询处理记录（优先匹配 v2 scope_hash，未命中时回退匹配历史 v1，不执行写操作）。
func FindDirectoryUploadProcessedForRule(rule *DirectoryUploadRule, relativePath string) (*DirectoryUploadProcessedFile, error) {
	return FindDirectoryUploadProcessedForRuleWithDB(db.Db, rule, relativePath)
}

// FindDirectoryUploadProcessedForRuleWithDB 在指定数据库连接/事务中只读查询处理记录（支持 v2 优先与 v1 回退，绝不隐式执行 UPDATE）。
func FindDirectoryUploadProcessedForRuleWithDB(tx *gorm.DB, rule *DirectoryUploadRule, relativePath string) (*DirectoryUploadProcessedFile, error) {
	if tx == nil {
		return nil, errors.New("数据库连接为空")
	}
	if rule == nil {
		return nil, errors.New("目录监控上传规则为空")
	}
	if strings.TrimSpace(relativePath) == "" {
		return nil, errors.New("目录监控源文件相对路径为空")
	}
	v2ScopeHash := BuildDirectoryUploadScopeHash(rule)
	v2SourceKey := BuildDirectoryUploadSourceKey(v2ScopeHash, relativePath)

	// 优先通过单条原子查询同时匹配 v2 与当前绑定 sync_path_id 对应的历史 v1 键，
	// 避免并发 v1->v2 原地回填在两次独立 SELECT 间隙导致误报 ErrRecordNotFound。
	if currentSyncPathID := rule.SyncPathIDValue(); currentSyncPathID > 0 {
		v1ScopeHash := BuildDirectoryUploadScopeHashV1(rule, currentSyncPathID)
		v1SourceKey := BuildDirectoryUploadSourceKey(v1ScopeHash, relativePath)
		var matched []DirectoryUploadProcessedFile
		if err := tx.Where("source_key IN ?", []string{v2SourceKey, v1SourceKey}).
			Order("id DESC").
			Find(&matched).Error; err != nil {
			return nil, err
		}
		var v1Record *DirectoryUploadProcessedFile
		for i := range matched {
			if matched[i].SourceKey == v2SourceKey {
				return &matched[i], nil
			}
			if matched[i].SourceKey == v1SourceKey && v1Record == nil {
				v1Record = &matched[i]
			}
		}
		if v1Record != nil {
			return v1Record, nil
		}
	} else {
		var record DirectoryUploadProcessedFile
		err := tx.Where("source_key = ?", v2SourceKey).First(&record).Error
		if err == nil {
			return &record, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
	}

	// 回退 2：规则已解绑或改绑到其他同步目录时，按 rule_id + account_id + relative_path 校验 v2 或旧 v1 范围哈希。
	// 若查询期间记录已被并发回填为 v2，也能直接命中返回而不误报 ErrRecordNotFound。
	if rule.ID == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	normalizedRel := normalizeDirectoryUploadRelativePath(relativePath)
	relCandidates := []string{normalizedRel}
	if relativePath != normalizedRel {
		relCandidates = append(relCandidates, relativePath)
	}
	var candidates []DirectoryUploadProcessedFile
	if err := tx.Where("rule_id = ? AND account_id = ? AND relative_path IN ?", rule.ID, rule.AccountId, relCandidates).
		Order("id DESC").
		Find(&candidates).Error; err != nil {
		return nil, err
	}
	var v1Candidate *DirectoryUploadProcessedFile
	for i := range candidates {
		candidate := &candidates[i]
		if candidate.SourceKey == v2SourceKey {
			return candidate, nil
		}
		if v1Candidate == nil {
			expectedV1Scope := BuildDirectoryUploadScopeHashV1(rule, candidate.SyncPathId)
			expectedV1Key := BuildDirectoryUploadSourceKey(expectedV1Scope, relativePath)
			if candidate.ScopeHash == expectedV1Scope && candidate.SourceKey == expectedV1Key {
				v1Candidate = candidate
			}
		}
	}
	if v1Candidate != nil {
		return v1Candidate, nil
	}
	return nil, gorm.ErrRecordNotFound
}

// BackfillDirectoryUploadProcessedToV2 显式且冲突安全地将历史 v1 处理记录回填为 v2 scope_hash/source_key。
// 若 conn 已处于事务中，会使用 SavePoint/RollbackTo 隔离唯一键冲突（避免 PostgreSQL 进入 25P02 中止态）；
// 非冲突数据库错误会直接向上传播，绝不吞错。
func BackfillDirectoryUploadProcessedToV2(
	conn *gorm.DB,
	record *DirectoryUploadProcessedFile,
	v2ScopeHash string,
	v2SourceKey string,
) (*DirectoryUploadProcessedFile, error) {
	if conn == nil {
		return nil, errors.New("数据库连接为空")
	}
	if record == nil {
		return nil, errors.New("目录监控源文件处理记录为空")
	}
	if strings.TrimSpace(v2ScopeHash) == "" || strings.TrimSpace(v2SourceKey) == "" {
		return nil, errors.New("目录监控 v2 scope_hash 或 source_key 不能为空")
	}
	if record.ID == 0 || record.SourceKey == v2SourceKey {
		return record, nil
	}

	inTx := isGormDBInTransaction(conn)
	var (
		updateErr    error
		rowsAffected int64
	)
	if inTx {
		const savePointName = "sp_dir_upload_backfill_v2"
		if err := conn.SavePoint(savePointName).Error; err != nil {
			return nil, err
		}
		res := conn.Model(&DirectoryUploadProcessedFile{}).
			Where("id = ? AND source_key = ?", record.ID, record.SourceKey).
			Updates(map[string]any{
				"scope_hash": v2ScopeHash,
				"source_key": v2SourceKey,
			})
		updateErr = res.Error
		rowsAffected = res.RowsAffected
		if updateErr != nil {
			if rbErr := conn.RollbackTo(savePointName).Error; rbErr != nil {
				return nil, errors.Join(updateErr, rbErr)
			}
		} else if relErr := conn.Exec("RELEASE SAVEPOINT " + savePointName).Error; relErr != nil {
			return nil, relErr
		}
	} else {
		res := conn.Model(&DirectoryUploadProcessedFile{}).
			Where("id = ? AND source_key = ?", record.ID, record.SourceKey).
			Updates(map[string]any{
				"scope_hash": v2ScopeHash,
				"source_key": v2SourceKey,
			})
		updateErr = res.Error
		rowsAffected = res.RowsAffected
	}

	if updateErr != nil {
		if !isDirectoryUploadProcessedSourceKeyConflict(updateErr) {
			return nil, updateErr
		}
		var migrated DirectoryUploadProcessedFile
		if err := conn.Where("source_key = ?", v2SourceKey).First(&migrated).Error; err != nil {
			return nil, err
		}
		return &migrated, nil
	}
	if rowsAffected > 0 {
		updated := *record
		updated.ScopeHash = v2ScopeHash
		updated.SourceKey = v2SourceKey
		return &updated, nil
	}

	var migrated DirectoryUploadProcessedFile
	if err := conn.Where("source_key = ?", v2SourceKey).First(&migrated).Error; err == nil {
		return &migrated, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	return record, nil
}

func isGormDBInTransaction(conn *gorm.DB) bool {
	if conn == nil {
		return false
	}
	if conn.Statement != nil && conn.Statement.ConnPool != nil {
		if _, ok := conn.Statement.ConnPool.(gorm.TxCommitter); ok {
			return true
		}
	}
	if conn.Config != nil && conn.Config.ConnPool != nil {
		if _, ok := conn.Config.ConnPool.(gorm.TxCommitter); ok {
			return true
		}
	}
	return false
}

func isDirectoryUploadProcessedSourceKeyConflict(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr != nil {
		return pgErr.Code == "23505"
	}
	if sqlStateErr, ok := errors.AsType[interface {
		error
		SQLState() string
	}](err); ok && sqlStateErr != nil {
		return sqlStateErr.SQLState() == "23505"
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "unique constraint failed") ||
		strings.Contains(lower, "duplicate key value violates unique constraint") ||
		strings.Contains(lower, "sqlstate 23505")
}

// UpsertDirectoryUploadProcessedFile 创建或更新目录监控源文件处理记录。
func UpsertDirectoryUploadProcessedFile(record *DirectoryUploadProcessedFile) error {
	return UpsertDirectoryUploadProcessedFileWithDB(db.Db, record)
}

// UpsertDirectoryUploadProcessedFileWithDB 在指定事务中创建或更新目录监控源文件处理记录。
func UpsertDirectoryUploadProcessedFileWithDB(tx *gorm.DB, record *DirectoryUploadProcessedFile) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	if record == nil {
		return errors.New("目录监控源文件处理记录为空")
	}
	if strings.TrimSpace(record.SourceKey) == "" {
		return errors.New("目录监控源文件 source_key 为空")
	}
	return tx.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "source_key"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"rule_id",
			"sync_path_id",
			"account_id",
			"scope_hash",
			"relative_path",
			"local_full_path",
			"source_fingerprint",
			"file_size",
			"local_mtime_ns",
			"result",
			"upload_task_id",
			"replaced_remote_file_id",
			"processed_at",
			"last_seen_at",
			"updated_at",
		}),
	}).Create(record).Error
}

// MarkDirectoryUploadProcessedUploaded 标记目录监控上传任务关联源文件已上传。
func MarkDirectoryUploadProcessedUploaded(uploadTaskID uint, result DirectoryUploadProcessedResult) error {
	return MarkDirectoryUploadProcessedUploadedWithDB(db.Db, uploadTaskID, result)
}

// MarkDirectoryUploadProcessedUploadedWithDB 在指定事务中标记目录监控上传任务关联源文件已上传。
func MarkDirectoryUploadProcessedUploadedWithDB(tx *gorm.DB, uploadTaskID uint, result DirectoryUploadProcessedResult) error {
	if tx == nil {
		return errors.New("数据库连接为空")
	}
	if uploadTaskID == 0 {
		return errors.New("上传任务 ID 为空")
	}
	now := helpers.NowUnixMilli()
	updates := map[string]any{
		"result":                  result,
		"replaced_remote_file_id": "",
		"processed_at":            now,
		"last_seen_at":            now,
		"updated_at":              now,
	}
	return tx.Model(&DirectoryUploadProcessedFile{}).
		Where("upload_task_id = ?", uploadTaskID).
		Updates(updates).Error
}

// MarkDirectoryUploadProcessedStrmEnqueueFailed 标记目录监控上传任务关联源文件 STRM 入队失败。
func MarkDirectoryUploadProcessedStrmEnqueueFailed(uploadTaskID uint) error {
	return MarkDirectoryUploadProcessedStrmEnqueueFailedWithDB(db.Db, uploadTaskID)
}

// MarkDirectoryUploadProcessedStrmEnqueueFailedWithDB 在指定事务中标记目录监控上传任务关联源文件 STRM 入队失败。
func MarkDirectoryUploadProcessedStrmEnqueueFailedWithDB(tx *gorm.DB, uploadTaskID uint) error {
	return MarkDirectoryUploadProcessedUploadedWithDB(tx, uploadTaskID, DirectoryUploadProcessedResultStrmEnqueueFailed)
}

// DeleteDirectoryUploadProcessedFilesByRuleID 删除指定规则的源文件处理记录。
func DeleteDirectoryUploadProcessedFilesByRuleID(ruleID uint) error {
	return db.Db.Where("rule_id = ?", ruleID).Delete(&DirectoryUploadProcessedFile{}).Error
}

// CleanupDirectoryUploadProcessedFiles 清理可安全重试或源文件已消失的处理记录。
func CleanupDirectoryUploadProcessedFiles(now time.Time, missingSourceTTL time.Duration) (int64, error) {
	return CleanupDirectoryUploadProcessedFilesWithDB(db.Db, now, missingSourceTTL)
}

// CleanupDirectoryUploadProcessedFilesWithDB 在指定数据库连接上清理可安全重试、陈旧待替换或源文件已消失的处理记录。
func CleanupDirectoryUploadProcessedFilesWithDB(conn *gorm.DB, now time.Time, missingSourceTTL time.Duration) (int64, error) {
	if conn == nil {
		return 0, errors.New("数据库连接为空")
	}
	cutoff := now.Add(-missingSourceTTL).UTC().UnixMilli()
	var deleted int64

	failedDeleted, err := cleanupDirectoryUploadProcessedFailed(conn, cutoff)
	if err != nil {
		return deleted, err
	}
	deleted += failedDeleted

	queuedDeleted, err := cleanupDirectoryUploadProcessedQueued(conn)
	if err != nil {
		return deleted, err
	}
	deleted += queuedDeleted

	pendingReplaceDeleted, err := cleanupDirectoryUploadProcessedPendingReplace(conn, cutoff)
	if err != nil {
		return deleted, err
	}
	deleted += pendingReplaceDeleted

	awaitingStrmDeleted, err := cleanupDirectoryUploadProcessedAwaitingStrm(conn)
	if err != nil {
		return deleted, err
	}
	deleted += awaitingStrmDeleted

	successDeleted, err := cleanupDirectoryUploadProcessedSuccessful(conn, cutoff)
	if err != nil {
		return deleted, err
	}
	deleted += successDeleted

	return deleted, nil
}

func cleanupDirectoryUploadProcessedFailed(conn *gorm.DB, cutoff int64) (int64, error) {
	var deleted int64
	var lastID uint
	for {
		var records []DirectoryUploadProcessedFile
		if err := conn.
			Where("result = ? AND processed_at <= ? AND id > ?", DirectoryUploadProcessedResultFailed, cutoff, lastID).
			Order("id ASC").
			Limit(500).
			Find(&records).Error; err != nil {
			return deleted, err
		}
		if len(records) == 0 {
			return deleted, nil
		}
		ids := make([]uint, 0, len(records))
		for _, record := range records {
			lastID = record.ID
			ids = append(ids, record.ID)
		}
		batchDeleted, err := deleteDirectoryUploadProcessedFailedIDs(conn, ids, cutoff)
		if err != nil {
			return deleted, err
		}
		deleted += batchDeleted
		if len(records) < 500 {
			return deleted, nil
		}
	}
}

func cleanupDirectoryUploadProcessedQueued(conn *gorm.DB) (int64, error) {
	hasUploadTasks := conn.Migrator().HasTable(&DbUploadTask{})
	var deleted int64
	var lastID uint
	for {
		var records []DirectoryUploadProcessedFile
		if err := conn.
			Select("id").
			Where("result = ? AND id > ?", DirectoryUploadProcessedResultQueued, lastID).
			Order("id ASC").
			Limit(500).
			Find(&records).Error; err != nil {
			return deleted, err
		}
		if len(records) == 0 {
			return deleted, nil
		}
		ids := make([]uint, 0, len(records))
		for _, record := range records {
			lastID = record.ID
			ids = append(ids, record.ID)
		}
		batchDeleted, err := deleteDirectoryUploadProcessedQueuedIDs(conn, ids, hasUploadTasks)
		if err != nil {
			return deleted, err
		}
		deleted += batchDeleted
		if len(records) < 500 {
			return deleted, nil
		}
	}
}

func cleanupDirectoryUploadProcessedPendingReplace(conn *gorm.DB, cutoff int64) (int64, error) {
	var deleted int64
	var lastID uint
	for {
		var records []DirectoryUploadProcessedFile
		if err := conn.
			Where("result = ? AND last_seen_at <= ? AND id > ?", DirectoryUploadProcessedResultPendingReplace, cutoff, lastID).
			Order("id ASC").
			Limit(500).
			Find(&records).Error; err != nil {
			return deleted, err
		}
		if len(records) == 0 {
			return deleted, nil
		}
		ids := make([]uint, 0, len(records))
		for _, record := range records {
			lastID = record.ID
			if shouldDeletePendingReplaceDirectoryUploadProcessed(conn, record) {
				ids = append(ids, record.ID)
			}
		}
		batchDeleted, err := deleteDirectoryUploadProcessedPendingReplaceIDs(conn, ids, cutoff)
		if err != nil {
			return deleted, err
		}
		deleted += batchDeleted
		if len(records) < 500 {
			return deleted, nil
		}
	}
}

func cleanupDirectoryUploadProcessedAwaitingStrm(conn *gorm.DB) (int64, error) {
	hasUploadTasks := conn.Migrator().HasTable(&DbUploadTask{})
	awaitingResults := []DirectoryUploadProcessedResult{
		DirectoryUploadProcessedResultUploadedPendingStrm,
		DirectoryUploadProcessedResultRemoteExistsPendingStrm,
		DirectoryUploadProcessedResultStrmEnqueueFailed,
	}
	var deleted int64
	var lastID uint
	for {
		var records []DirectoryUploadProcessedFile
		if err := conn.
			Select("id").
			Where("result IN ? AND id > ?", awaitingResults, lastID).
			Order("id ASC").
			Limit(500).
			Find(&records).Error; err != nil {
			return deleted, err
		}
		if len(records) == 0 {
			return deleted, nil
		}
		ids := make([]uint, 0, len(records))
		for _, record := range records {
			lastID = record.ID
			ids = append(ids, record.ID)
		}
		batchDeleted, err := deleteDirectoryUploadProcessedAwaitingStrmIDs(conn, ids, awaitingResults, hasUploadTasks)
		if err != nil {
			return deleted, err
		}
		deleted += batchDeleted
		if len(records) < 500 {
			return deleted, nil
		}
	}
}

func cleanupDirectoryUploadProcessedSuccessful(conn *gorm.DB, cutoff int64) (int64, error) {
	successResults := []DirectoryUploadProcessedResult{
		DirectoryUploadProcessedResultUploaded,
		DirectoryUploadProcessedResultRemoteExists,
		DirectoryUploadProcessedResultSkippedExisting,
	}
	var deleted int64
	var lastID uint
	for {
		var records []DirectoryUploadProcessedFile
		if err := conn.
			Where("result IN ? AND last_seen_at <= ? AND id > ?", successResults, cutoff, lastID).
			Order("id ASC").
			Limit(500).
			Find(&records).Error; err != nil {
			return deleted, err
		}
		if len(records) == 0 {
			return deleted, nil
		}
		ids := make([]uint, 0, len(records))
		for _, record := range records {
			lastID = record.ID
			if _, err := os.Stat(record.LocalFullPath); err != nil && os.IsNotExist(err) {
				ids = append(ids, record.ID)
			}
		}
		batchDeleted, err := deleteDirectoryUploadProcessedSuccessfulIDs(conn, ids, successResults, cutoff)
		if err != nil {
			return deleted, err
		}
		deleted += batchDeleted
		if len(records) < 500 {
			return deleted, nil
		}
	}
}

func shouldDeletePendingReplaceDirectoryUploadProcessed(conn *gorm.DB, record DirectoryUploadProcessedFile) bool {
	if record.UploadTaskId > 0 {
		var task DbUploadTask
		if err := conn.Select("id", "status").First(&task, record.UploadTaskId).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return false
			}
		} else if isActiveUploadStatus(task.Status) {
			return false
		}
	}
	if record.LocalFullPath != "" && conn.Migrator().HasTable(&DbUploadTask{}) {
		var activeCount int64
		if err := conn.Model(&DbUploadTask{}).
			Where("source = ? AND local_full_path = ? AND status IN ?", UploadSourceDirectoryMonitor, record.LocalFullPath, activeUploadTaskStatuses()).
			Count(&activeCount).Error; err != nil {
			return false
		}
		if activeCount > 0 {
			return false
		}
	}
	return true
}

func isActiveUploadStatus(status UploadStatus) bool {
	return status == UploadStatusPending ||
		status == UploadStatusUploading ||
		status == UploadStatusRemoteCompletedPendingFinalize ||
		status == UploadStatusRemoteCompletedFinalizing
}

func deleteDirectoryUploadProcessedFailedIDs(conn *gorm.DB, ids []uint, cutoff int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	result := conn.Where(
		"id IN ? AND result = ? AND processed_at <= ?",
		ids,
		DirectoryUploadProcessedResultFailed,
		cutoff,
	).Delete(&DirectoryUploadProcessedFile{})
	return result.RowsAffected, result.Error
}

func deleteDirectoryUploadProcessedQueuedIDs(conn *gorm.DB, ids []uint, hasUploadTasks bool) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if !hasUploadTasks {
		result := conn.Where(
			"id IN ? AND result = ? AND upload_task_id = 0",
			ids,
			DirectoryUploadProcessedResultQueued,
		).Delete(&DirectoryUploadProcessedFile{})
		return result.RowsAffected, result.Error
	}
	result := conn.Where(
		"id IN ? AND result = ? AND (upload_task_id = 0 OR NOT EXISTS (SELECT 1 FROM upload_tasks u WHERE u.id = directory_upload_processed_files.upload_task_id AND u.status IN ?))",
		ids,
		DirectoryUploadProcessedResultQueued,
		activeUploadTaskStatuses(),
	).Delete(&DirectoryUploadProcessedFile{})
	return result.RowsAffected, result.Error
}

func deleteDirectoryUploadProcessedAwaitingStrmIDs(conn *gorm.DB, ids []uint, wantResults []DirectoryUploadProcessedResult, hasUploadTasks bool) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if !hasUploadTasks {
		result := conn.Where(
			"id IN ? AND result IN ? AND upload_task_id = 0",
			ids,
			wantResults,
		).Delete(&DirectoryUploadProcessedFile{})
		return result.RowsAffected, result.Error
	}
	result := conn.Where(
		"id IN ? AND result IN ? AND (upload_task_id = 0 OR NOT EXISTS (SELECT 1 FROM upload_tasks u WHERE u.id = directory_upload_processed_files.upload_task_id))",
		ids,
		wantResults,
	).Delete(&DirectoryUploadProcessedFile{})
	return result.RowsAffected, result.Error
}

func deleteDirectoryUploadProcessedSuccessfulIDs(conn *gorm.DB, ids []uint, wantResults []DirectoryUploadProcessedResult, cutoff int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	result := conn.Where(
		"id IN ? AND result IN ? AND last_seen_at <= ?",
		ids,
		wantResults,
		cutoff,
	).Delete(&DirectoryUploadProcessedFile{})
	return result.RowsAffected, result.Error
}

func deleteDirectoryUploadProcessedPendingReplaceIDs(conn *gorm.DB, ids []uint, cutoff int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	result := conn.Where(
		"id IN ? AND result = ? AND last_seen_at <= ?",
		ids,
		DirectoryUploadProcessedResultPendingReplace,
		cutoff,
	).Delete(&DirectoryUploadProcessedFile{})
	return result.RowsAffected, result.Error
}
