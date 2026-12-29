package directoryupload

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/transfer"
)

const directoryUploadReplaceDeleteTimeout = 30 * time.Second

// HandleStableFileOptions 是处理稳定文件的内部选项。
type HandleStableFileOptions struct {
	Force          bool
	replacedRemote bool
}

type handleStableFileOptions = HandleStableFileOptions

// HandleStableFile 为已稳定的本地文件创建上传任务。
func (service *Service) HandleStableFile(ctx context.Context, rule *models.DirectoryUploadRule, filePath string) error {
	return service.handleStableFile(ctx, rule, filePath, handleStableFileOptions{})
}

func (service *Service) handleStableFile(ctx context.Context, rule *models.DirectoryUploadRule, filePath string, options handleStableFileOptions) error {
	if service == nil {
		service = NewService(ServiceOptions{})
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if rule == nil {
		return errors.New("目录监控规则为空")
	}
	filePath = filepath.Clean(filePath)
	info, err := statFileWithinMonitor(rule.MonitorPath, filePath)
	if err != nil {
		if errors.Is(err, errPathResolvedOutsideMonitor) {
			return fmt.Errorf("%w：%w", errStableFileNoRetry, err)
		}
		return fmt.Errorf("读取稳定文件失败：%w", err)
	}
	if info.IsDir() {
		return nil
	}
	syncPath, syncPathID, err := resolveRuleSyncPath(rule)
	if err != nil {
		return fmt.Errorf("%w：%w", errStableFileNoRetry, err)
	}
	if !service.shouldUploadFile(rule, syncPath, info.Name()) {
		return nil
	}
	rel, err := safeRelativePath(rule.MonitorPath, filePath)
	if err != nil {
		return err
	}
	plan, err := service.buildTriggerPlan(ctx, rule, rel, filePath, info, options)
	if err != nil {
		return err
	}
	if plan.skip {
		return nil
	}
	sourceState := plan.sourceState

	relativeDir := filepath.ToSlash(filepath.Dir(rel))
	if relativeDir == "." {
		relativeDir = ""
	}
	remoteClient, err := service.remote(ctx, rule)
	if err != nil {
		return err
	}
	remoteDir, err := remoteClient.EnsureDir(ctx, rule, relativeDir)
	if err != nil {
		return fmt.Errorf("确认远端目录失败：%w", err)
	}
	fileName := info.Name()
	remoteFilePath := cleanRemoteFilePath(rule.RemoteRootPath, rel)
	var ruleIDPtr *uint
	if rule.ID > 0 {
		ruleIDPtr = models.UintPtr(rule.ID)
	}
	sourceType := rule.SourceType
	if sourceType == "" && syncPath != nil && syncPath.SourceType != "" {
		sourceType = syncPath.SourceType
	}
	if sourceType == "" && rule.AccountId > 0 && db.Db != nil {
		account, err := models.GetAccountByIDContext(ctx, rule.AccountId)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
		} else if account != nil && account.SourceType != "" {
			sourceType = account.SourceType
		}
	}
	if sourceType == "" {
		sourceType = models.SourceType115
	}
	remoteParentID := ""
	if sourceType == models.SourceType115 {
		remoteParentID = remoteDir.ID
	}
	task := &models.DbUploadTask{
		Source:                models.UploadSourceDirectoryMonitor,
		AccountId:             rule.AccountId,
		SyncPathId:            syncPathID,
		DirectoryUploadRuleId: ruleIDPtr,
		SourceType:            sourceType,
		LocalFullPath:         filePath,
		RelativePath:          filepath.ToSlash(rel),
		SourceFingerprint:     sourceState.sourceFingerprint,
		RemoteFullPath:        remoteFilePath,
		RemotePathId:          remoteParentID,
		FileName:              fileName,
		Status:                models.UploadStatusPending,
		FileSize:              sourceState.fileSize,
		LocalMtime:            info.ModTime().UTC().UnixMilli(),
		LocalMtimeNs:          sourceState.mtimeNs,
		UploadResult:          models.UploadResultUnknown,
		SourceCleanupStatus:   cleanupInitialStatus(rule),
	}

	remoteFile, err := remoteClient.FindFile(ctx, remoteDir.ID, fileName)
	if err != nil {
		return fmt.Errorf("检查远端同名文件失败：%w", err)
	}
	if err := ensureStableFileStillWithinMonitor(rule.MonitorPath, filePath); err != nil {
		return err
	}
	replacedRemote := false
	if hasRemoteFile(remoteFile) {
		if isSameRemoteFile(remoteFile, filePath, info.Size()) {
			task.Status = models.UploadStatusCompleted
			task.UploadResult = models.UploadResultRemoteExists
			task.UploadedBytes = info.Size()
			task.RemoteFileId = remoteFile.ID
			task.RemotePickCode = remoteFile.PickCode
			task.RemoteSha1 = remoteFile.SHA1
			task.RemoteMd5 = remoteFile.MD5
			task.EndTime = service.now().UTC().UnixMilli()
			created, err := service.createDirectoryUploadTaskWithProcessedClaim(task, rule, rel, filePath, sourceState, options)
			if err != nil {
				return err
			}
			if !created {
				return nil
			}
			if err := transfer.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(ctx, task); err != nil {
				if !rule.StrmEnabled {
					return fmt.Errorf("完成纯上传远端已存在文件后处理失败：%w", err)
				}
				return fmt.Errorf("创建 STRM 生成任务失败：%w", err)
			}
			if rule.StrmEnabled {
				logDirectoryUploadRemoteExistsStrmTask(rule, task, latestStrmGenerationTaskIDForUpload(task.ID))
			} else if helpers.AppLogger != nil {
				helpers.AppLogger.Infof(
					"[目录上传] 远端已存在同内容文件，纯上传模式跳过 STRM 生成：rule_id=%d upload_task_id=%d path=%s remote_path=%s remote_file_id=%s cleanup_status=%s",
					rule.ID,
					task.ID,
					task.LocalFullPath,
					task.RemoteFullPath,
					task.RemoteFileId,
					task.SourceCleanupStatus,
				)
			}
			service.markProcessed(rule, rel, sourceState.sourceFingerprint)
			return nil
		}

		switch rule.OverwriteMode {
		case "", models.DirectoryUploadOverwriteSkipSame:
			if err := service.upsertDirectoryUploadProcessed(rule, rel, filePath, sourceState, models.DirectoryUploadProcessedResultSkippedExisting, 0); err != nil {
				return fmt.Errorf("记录跳过已有远端文件失败：%w", err)
			}
			service.markProcessed(rule, rel, sourceState.sourceFingerprint)
			return nil
		case models.DirectoryUploadOverwriteFailConflict:
			if err := service.upsertDirectoryUploadProcessed(rule, rel, filePath, sourceState, models.DirectoryUploadProcessedResultFailed, 0); err != nil {
				return fmt.Errorf("记录远端同名冲突失败：%w", err)
			}
			return fmt.Errorf("%w：远端已存在同名文件且大小或内容校验不一致：%s", errStableFileNoRetry, remoteFilePath)
		case models.DirectoryUploadOverwriteReplaceConflict:
			if snapStatus, err := directoryUploadRuleSnapshotStatusWithDB(db.Db, rule); err != nil {
				return fmt.Errorf("复核目录监控规则状态失败：%w", err)
			} else if snapStatus != directoryUploadRuleSnapshotMatched {
				return nil
			}
			existingActive, err := models.FindActiveUploadTaskByRemoteTarget(ctx, task.SourceType, task.AccountId, task.RemotePathId, task.FileName, task.RemoteFullPath)
			if err != nil {
				return fmt.Errorf("检查远端目标活跃上传任务失败：%w", err)
			}
			if existingActive != nil {
				return fmt.Errorf("远端目标已存在活跃上传任务（ID=%d），取消覆盖删除", existingActive.ID)
			}
			if written, err := service.writePendingReplaceProcessed(rule, rel, filePath, sourceState, remoteFile.ID); err != nil {
				return fmt.Errorf("记录待覆盖远端文件失败：%w", err)
			} else if !written {
				return nil
			}
			deleteTarget := remoteFileDeleteTarget(sourceType, remoteFile, remoteFilePath, fileName)
			// 不可逆远端删除不受规则热重载/删除触发的 ctx 取消截断，避免远端已删而丢回包错过后续脱离规则补传。
			deleteCtx, cancelDelete := context.WithTimeout(context.WithoutCancel(ctx), directoryUploadReplaceDeleteTimeout)
			deleteErr := remoteClient.DeleteFile(deleteCtx, remoteDir.ID, deleteTarget)
			cancelDelete()
			if deleteErr != nil {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Warnf(
						"[目录上传] 覆盖删除远端同名文件未确认成功（本地源文件未删除，待下次重扫或人工核查）：rule_id=%d path=%s remote_path=%s remote_file_id=%s err=%v",
						rule.ID,
						filePath,
						remoteFilePath,
						strings.TrimSpace(remoteFile.ID),
						deleteErr,
					)
				}
				return fmt.Errorf("删除远端同名文件失败：%w", deleteErr)
			}
			replacedRemote = true
			task.ReplacedRemoteFileId = strings.TrimSpace(remoteFile.ID)
		default:
			return fmt.Errorf("%w：不支持的同名文件处理方式：%s", errStableFileNoRetry, rule.OverwriteMode)
		}
	}

	if err := ensureStableFileStillWithinMonitor(rule.MonitorPath, filePath); err != nil {
		return err
	}
	options.replacedRemote = replacedRemote
	created, err := service.createDirectoryUploadTaskWithProcessedClaim(task, rule, rel, filePath, sourceState, options)
	if err != nil {
		return err
	}
	if !created {
		return nil
	}
	return nil
}

func (service *Service) retryDirectoryUploadStrmEnqueue(uploadTaskID uint) error {
	if uploadTaskID == 0 {
		return errors.New("目录监控上传任务 ID 为空")
	}
	var task models.DbUploadTask
	if err := db.Db.First(&task, uploadTaskID).Error; err != nil {
		return fmt.Errorf("读取目录监控上传任务失败：%w", err)
	}
	if task.Source != models.UploadSourceDirectoryMonitor {
		return fmt.Errorf("上传任务来源不是目录监控：%s", task.Source)
	}
	if task.Status != models.UploadStatusCompleted {
		return fmt.Errorf("目录监控上传任务未完成：%s", task.Status.String())
	}
	return transfer.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(context.Background(), &task)
}

func buildProcessedSourceState(rule *models.DirectoryUploadRule, rel string, info os.FileInfo) processedSourceState {
	mtimeNs := info.ModTime().UnixNano()
	scopeHash := models.BuildDirectoryUploadScopeHash(rule)
	return processedSourceState{
		scopeHash:         scopeHash,
		sourceKey:         models.BuildDirectoryUploadSourceKey(scopeHash, rel),
		sourceFingerprint: models.BuildDirectoryUploadSourceFingerprint(info.Size(), mtimeNs),
		fileSize:          info.Size(),
		mtimeNs:           mtimeNs,
	}
}

func updateDirectoryUploadProcessedLastSeen(sourceKey string, lastSeenAt int64) error {
	return db.Db.Model(&models.DirectoryUploadProcessedFile{}).
		Where("source_key = ?", sourceKey).
		Updates(map[string]any{
			"last_seen_at": lastSeenAt,
		}).Error
}

func deleteDirectoryUploadProcessedIfUnchanged(record *models.DirectoryUploadProcessedFile) (bool, error) {
	if record == nil {
		return false, nil
	}
	result := db.Db.
		Where("source_key = ? AND source_fingerprint = ? AND result = ? AND upload_task_id = ?",
			record.SourceKey,
			record.SourceFingerprint,
			record.Result,
			record.UploadTaskId,
		).
		Delete(&models.DirectoryUploadProcessedFile{})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

func hasActiveDirectoryUploadTask(uploadTaskID uint, filePath string) (bool, error) {
	return hasActiveDirectoryUploadTaskWithDB(nil, uploadTaskID, filePath)
}

func hasActiveDirectoryUploadTaskWithDB(tx *gorm.DB, uploadTaskID uint, filePath string) (bool, error) {
	handle := tx
	if handle == nil {
		handle = db.Db
	}
	query := handle.Model(&models.DbUploadTask{}).
		Where("status IN ?", []models.UploadStatus{
			models.UploadStatusPending,
			models.UploadStatusUploading,
			models.UploadStatusRemoteCompletedPendingFinalize,
			models.UploadStatusRemoteCompletedFinalizing,
		})
	if uploadTaskID > 0 {
		query = query.Where("id = ?", uploadTaskID)
	} else {
		query = query.Where("source = ? AND local_full_path = ?", models.UploadSourceDirectoryMonitor, filePath)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return false, err
	}
	return total > 0, nil
}

func (service *Service) createDirectoryUploadTaskWithProcessedClaim(task *models.DbUploadTask, rule *models.DirectoryUploadRule, rel string, filePath string, state processedSourceState, options ...handleStableFileOptions) (bool, error) {
	var option handleStableFileOptions
	if len(options) > 0 {
		option = options[0]
	}
	// 在开启事务前显式把历史 v1 记录迁移为 v2 source_key，保证事务首条语句始终为写操作（避免 SQLite 读锁升级死锁 SQLITE_BUSY）。
	if option.Force {
		legacy, err := models.FindDirectoryUploadProcessedForRule(rule, rel)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return false, fmt.Errorf("查询历史目录监控处理记录失败：%w", err)
		}
		if legacy != nil && legacy.SourceKey != state.sourceKey {
			if _, err := models.BackfillDirectoryUploadProcessedToV2(db.Db, legacy, state.scopeHash, state.sourceKey); err != nil {
				return false, fmt.Errorf("迁移历史目录监控处理记录失败：%w", err)
			}
		}
	}
	var created bool
	unlockCleanup := models.RLockDirectoryUploadCleanup()
	defer unlockCleanup()
	// 在 RLock 内、事务外复核规则快照：既与写锁 LockDirectoryUploadCleanupMutation 严格互斥，
	// 又保持事务首条语句始终为写操作（避免 SQLite 读锁升级死锁 SQLITE_BUSY）。
	snapStatus, err := directoryUploadRuleSnapshotStatusWithDB(db.Db, rule)
	if err != nil {
		unlockCleanup()
		return false, fmt.Errorf("复核目录监控规则状态失败：%w", err)
	}
	detachRule := snapStatus == directoryUploadRuleSnapshotDeleted || snapStatus == directoryUploadRuleSnapshotScopeChanged
	if snapStatus != directoryUploadRuleSnapshotMatched {
		if !option.replacedRemote && strings.TrimSpace(task.ReplacedRemoteFileId) == "" {
			unlockCleanup()
			return false, nil
		}
		// 覆盖上传已删除远端旧文件：此时绝不跨远端 HTTP 持锁，也不静默丢弃补传；
		// 强制关闭本次删源权限后继续创建替代上传任务，确保远端不丢副本且本地不被误删。
		// 当规则已删除或作用域（MonitorPath/RemoteRoot/Account/SourceType）变更时同步脱离规则绑定，
		// 避免执行前按新 MonitorPath 误取消或对已改目标生成失效独立 STRM 任务。
		task.SourceCleanupStatus = models.UploadSourceCleanupStatusNone
		if detachRule {
			task.DirectoryUploadRuleId = nil
		}
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf(
				"[目录上传] 覆盖删除远端旧文件期间规则已变更或停用，已关闭本次删源并继续入队补传：rule_id=%d path=%s remote_path=%s replaced_remote_file_id=%s",
				rule.ID,
				task.LocalFullPath,
				task.RemoteFullPath,
				task.ReplacedRemoteFileId,
			)
		}
	}
	err = db.Db.Transaction(func(tx *gorm.DB) error {
		if detachRule {
			if err := tx.Where("source_key = ? AND result = ? AND upload_task_id = 0", state.sourceKey, models.DirectoryUploadProcessedResultPendingReplace).
				Delete(&models.DirectoryUploadProcessedFile{}).Error; err != nil {
				return err
			}
			if err := models.SaveDirectoryMonitorUploadTaskWithDB(tx, task); err != nil {
				return err
			}
			created = true
			return nil
		}
		claimResult, err := service.claimDirectoryUploadProcessedWithDB(tx, rule, rel, filePath, state, option)
		if err != nil || !claimResult.claimed {
			return err
		}
		if task.UploadResult != models.UploadResultRemoteExists &&
			strings.TrimSpace(task.ReplacedRemoteFileId) == "" &&
			claimResult.replacedRemoteFileID != "" {
			task.ReplacedRemoteFileId = claimResult.replacedRemoteFileID
		}
		if err := inheritSupersededUploadTaskStateWithDB(tx, claimResult.supersededUploadTaskID, task); err != nil {
			return err
		}
		if err := models.SaveDirectoryMonitorUploadTaskWithDB(tx, task); err != nil {
			return err
		}
		initialProcessedResult := models.DirectoryUploadProcessedResultQueued
		if task.UploadResult == models.UploadResultRemoteExists {
			if rule != nil && rule.StrmEnabled {
				initialProcessedResult = models.DirectoryUploadProcessedResultRemoteExistsPendingStrm
			} else {
				initialProcessedResult = models.DirectoryUploadProcessedResultRemoteExists
			}
		}
		if err := service.upsertDirectoryUploadProcessedWithDB(tx, rule, rel, filePath, state, initialProcessedResult, task.ID); err != nil {
			return err
		}
		if err := service.cancelSupersededFailedUploadTaskWithDB(tx, claimResult.supersededUploadTaskID, task.ID); err != nil {
			return err
		}
		created = true
		return nil
	})
	unlockCleanup()
	if err != nil {
		return false, fmt.Errorf("创建目录监控上传任务失败：%w", err)
	}
	if created {
		models.PublishUploadTaskCreated(task)
		logDirectoryUploadTaskCreated(rule, task)
	}
	return created, nil
}

func logDirectoryUploadTaskCreated(rule *models.DirectoryUploadRule, task *models.DbUploadTask) {
	if helpers.AppLogger == nil || rule == nil || task == nil || task.Status != models.UploadStatusPending {
		return
	}
	helpers.AppLogger.Infof(
		"[目录上传] 已创建上传任务：rule_id=%d upload_task_id=%d path=%s remote_path=%s remote_parent_id=%s size=%d cleanup_status=%s",
		rule.ID,
		task.ID,
		task.LocalFullPath,
		task.RemoteFullPath,
		task.RemotePathId,
		task.FileSize,
		task.SourceCleanupStatus,
	)
}

func logDirectoryUploadRemoteExistsStrmTask(rule *models.DirectoryUploadRule, task *models.DbUploadTask, strmTaskID uint) {
	if helpers.AppLogger == nil || rule == nil || task == nil {
		return
	}
	helpers.AppLogger.Infof(
		"[目录上传] 远端已存在同内容文件，已创建 STRM 后处理任务：rule_id=%d upload_task_id=%d strm_generation_task_id=%d path=%s remote_path=%s remote_file_id=%s",
		rule.ID,
		task.ID,
		strmTaskID,
		task.LocalFullPath,
		task.RemoteFullPath,
		task.RemoteFileId,
	)
}

func latestStrmGenerationTaskIDForUpload(uploadTaskID uint) uint {
	if uploadTaskID == 0 {
		return 0
	}
	var task models.StrmGenerationTask
	if err := db.Db.Where("upload_task_id = ?", uploadTaskID).Order("id DESC").First(&task).Error; err != nil {
		return 0
	}
	return task.ID
}

type directoryUploadProcessedClaim struct {
	claimed                bool
	supersededUploadTaskID uint
	replacedRemoteFileID   string
}

func (service *Service) claimDirectoryUploadProcessedWithDB(tx *gorm.DB, rule *models.DirectoryUploadRule, rel string, filePath string, state processedSourceState, options handleStableFileOptions) (directoryUploadProcessedClaim, error) {
	claim := service.newDirectoryUploadProcessedRecord(rule, rel, filePath, state, models.DirectoryUploadProcessedResultQueued, 0)
	insert := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "source_key"}},
		DoNothing: true,
	}).Create(claim)
	if insert.Error != nil {
		return directoryUploadProcessedClaim{}, insert.Error
	}
	if insert.RowsAffected > 0 {
		return directoryUploadProcessedClaim{claimed: true}, nil
	}

	var existing models.DirectoryUploadProcessedFile
	if err := tx.Where("source_key = ?", state.sourceKey).First(&existing).Error; err != nil {
		return directoryUploadProcessedClaim{}, err
	}
	pendingReplacedRemoteID := ""
	if existing.Result == models.DirectoryUploadProcessedResultPendingReplace {
		pendingReplacedRemoteID = strings.TrimSpace(existing.ReplacedRemoteFileId)
	}
	if existing.SourceFingerprint != state.sourceFingerprint ||
		existing.Result == models.DirectoryUploadProcessedResultFailed {
		claimed, err := service.updateDirectoryUploadProcessedClaimWithDB(tx, &existing, claim)
		if err != nil || claimed {
			return directoryUploadProcessedClaim{
				claimed:                claimed,
				supersededUploadTaskID: existing.UploadTaskId,
				replacedRemoteFileID:   pendingReplacedRemoteID,
			}, err
		}
		return directoryUploadProcessedClaim{}, nil
	}
	if existing.Result == models.DirectoryUploadProcessedResultPendingReplace {
		claimed, err := service.updateDirectoryUploadProcessedClaimWithDB(tx, &existing, claim)
		if err != nil || claimed {
			return directoryUploadProcessedClaim{
				claimed:                claimed,
				supersededUploadTaskID: existing.UploadTaskId,
				replacedRemoteFileID:   pendingReplacedRemoteID,
			}, err
		}
		return directoryUploadProcessedClaim{}, nil
	}
	if existing.Result == models.DirectoryUploadProcessedResultQueued {
		active, err := hasActiveDirectoryUploadTaskWithDB(tx, existing.UploadTaskId, filePath)
		if err != nil || active {
			return directoryUploadProcessedClaim{}, err
		}
		claimed, err := service.updateDirectoryUploadProcessedClaimWithDB(tx, &existing, claim)
		if err != nil || claimed {
			return directoryUploadProcessedClaim{
				claimed:                claimed,
				supersededUploadTaskID: existing.UploadTaskId,
			}, err
		}
		return directoryUploadProcessedClaim{}, nil
	}
	if options.Force {
		active, err := hasActiveDirectoryUploadTaskWithDB(tx, existing.UploadTaskId, filePath)
		if err != nil || active {
			return directoryUploadProcessedClaim{}, err
		}
		claimed, err := service.updateDirectoryUploadProcessedClaimWithDB(tx, &existing, claim)
		if err != nil || claimed {
			return directoryUploadProcessedClaim{
				claimed:                claimed,
				supersededUploadTaskID: existing.UploadTaskId,
			}, err
		}
		return directoryUploadProcessedClaim{}, nil
	}
	return directoryUploadProcessedClaim{}, nil
}

func inheritSupersededUploadTaskStateWithDB(tx *gorm.DB, oldUploadTaskID uint, task *models.DbUploadTask) error {
	if tx == nil || oldUploadTaskID == 0 || task == nil ||
		task.UploadResult == models.UploadResultRemoteExists ||
		task.SourceFingerprint == "" {
		return nil
	}
	var oldTask models.DbUploadTask
	err := tx.Select("id", "source_type", "account_id", "remote_full_path", "source_fingerprint", "remote_task_id", "replaced_remote_file_id").
		Where("id = ? AND source = ? AND status = ?", oldUploadTaskID, models.UploadSourceDirectoryMonitor, models.UploadStatusFailed).
		First(&oldTask).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if oldTask.SourceType != task.SourceType ||
		oldTask.AccountId != task.AccountId ||
		oldTask.RemoteFullPath != task.RemoteFullPath {
		return nil
	}
	if task.SourceType == models.SourceTypeOpenList &&
		strings.TrimSpace(task.RemoteTaskId) == "" &&
		oldTask.SourceFingerprint == task.SourceFingerprint {
		if remoteTaskID := strings.TrimSpace(oldTask.RemoteTaskId); remoteTaskID != "" {
			task.RemoteTaskId = remoteTaskID
		}
	}
	if strings.TrimSpace(task.ReplacedRemoteFileId) == "" {
		if replacedID := strings.TrimSpace(oldTask.ReplacedRemoteFileId); replacedID != "" {
			task.ReplacedRemoteFileId = replacedID
		}
	}
	return nil
}

type directoryUploadRuleSnapshotStatus int

const (
	directoryUploadRuleSnapshotMatched directoryUploadRuleSnapshotStatus = iota
	directoryUploadRuleSnapshotChanged
	directoryUploadRuleSnapshotScopeChanged
	directoryUploadRuleSnapshotDeleted
)

func directoryUploadRuleSnapshotStatusWithDB(tx *gorm.DB, snapshot *models.DirectoryUploadRule) (directoryUploadRuleSnapshotStatus, error) {
	if tx == nil || snapshot == nil || snapshot.ID == 0 {
		return directoryUploadRuleSnapshotMatched, nil
	}
	var current models.DirectoryUploadRule
	if err := tx.First(&current, snapshot.ID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return directoryUploadRuleSnapshotDeleted, nil
		}
		if isMissingDirectoryUploadTableErr(err) {
			return directoryUploadRuleSnapshotMatched, nil
		}
		return directoryUploadRuleSnapshotChanged, err
	}
	if filepath.Clean(current.MonitorPath) != filepath.Clean(snapshot.MonitorPath) ||
		cleanRemoteFilePath(current.RemoteRootPath, "") != cleanRemoteFilePath(snapshot.RemoteRootPath, "") ||
		strings.TrimSpace(current.RemoteRootId) != strings.TrimSpace(snapshot.RemoteRootId) ||
		current.AccountId != snapshot.AccountId ||
		current.SourceType != snapshot.SourceType {
		return directoryUploadRuleSnapshotScopeChanged, nil
	}
	if !current.Enabled {
		return directoryUploadRuleSnapshotChanged, nil
	}
	matched := current.SyncPathIDValue() == snapshot.SyncPathIDValue() &&
		current.Recursive == snapshot.Recursive &&
		current.StrmEnabled == snapshot.StrmEnabled &&
		current.DeleteSourceAfterSuccess == snapshot.DeleteSourceAfterSuccess &&
		normalizeOverwriteMode(current.OverwriteMode) == normalizeOverwriteMode(snapshot.OverwriteMode)
	if !matched {
		return directoryUploadRuleSnapshotChanged, nil
	}
	return directoryUploadRuleSnapshotMatched, nil
}

func normalizeOverwriteMode(mode models.DirectoryUploadOverwriteMode) models.DirectoryUploadOverwriteMode {
	if mode == "" {
		return models.DirectoryUploadOverwriteSkipSame
	}
	return mode
}

func isMissingDirectoryUploadTableErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such table") ||
		(strings.Contains(msg, "relation") && strings.Contains(msg, "does not exist"))
}

func (service *Service) cancelSupersededFailedUploadTaskWithDB(tx *gorm.DB, oldUploadTaskID uint, newUploadTaskID uint) error {
	if oldUploadTaskID == 0 || oldUploadTaskID == newUploadTaskID {
		return nil
	}
	now := service.now().UTC().UnixMilli()
	result := tx.Model(&models.DbUploadTask{}).
		Where("id = ? AND source = ? AND status = ?", oldUploadTaskID, models.UploadSourceDirectoryMonitor, models.UploadStatusFailed).
		Updates(map[string]any{
			"status":                models.UploadStatusCancelled,
			"error_message":         fmt.Sprintf("已被新的目录监控上传任务 %d 替代", newUploadTaskID),
			"ended_at":              now,
			"updated_at":            now,
			"source_cleanup_status": models.PendingSourceCleanupToNoneExpr(),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected > 0 {
		return models.DeleteUploadSessionForTaskWithDB(tx, oldUploadTaskID)
	}
	return nil
}

func (service *Service) updateDirectoryUploadProcessedClaimWithDB(tx *gorm.DB, existing *models.DirectoryUploadProcessedFile, claim *models.DirectoryUploadProcessedFile) (bool, error) {
	result := tx.Model(&models.DirectoryUploadProcessedFile{}).
		Where("source_key = ? AND source_fingerprint = ? AND result = ? AND upload_task_id = ? AND replaced_remote_file_id = ?",
			existing.SourceKey,
			existing.SourceFingerprint,
			existing.Result,
			existing.UploadTaskId,
			existing.ReplacedRemoteFileId,
		).
		Updates(map[string]any{
			"rule_id":                 claim.RuleId,
			"sync_path_id":            claim.SyncPathId,
			"account_id":              claim.AccountId,
			"scope_hash":              claim.ScopeHash,
			"source_key":              claim.SourceKey,
			"relative_path":           claim.RelativePath,
			"local_full_path":         claim.LocalFullPath,
			"source_fingerprint":      claim.SourceFingerprint,
			"file_size":               claim.FileSize,
			"local_mtime_ns":          claim.LocalMtimeNs,
			"result":                  claim.Result,
			"upload_task_id":          claim.UploadTaskId,
			"replaced_remote_file_id": claim.ReplacedRemoteFileId,
			"processed_at":            claim.ProcessedAt,
			"last_seen_at":            claim.LastSeenAt,
			"updated_at":              claim.UpdatedAt,
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

func (service *Service) upsertDirectoryUploadProcessed(rule *models.DirectoryUploadRule, rel string, filePath string, state processedSourceState, result models.DirectoryUploadProcessedResult, uploadTaskID uint) error {
	return service.upsertDirectoryUploadProcessedWithDB(db.Db, rule, rel, filePath, state, result, uploadTaskID)
}

func (service *Service) writePendingReplaceProcessed(rule *models.DirectoryUploadRule, rel string, filePath string, state processedSourceState, replacedRemoteFileID string) (bool, error) {
	unlockCleanup := models.RLockDirectoryUploadCleanup()
	defer unlockCleanup()
	// 在 RLock 内、写优先事务外复核规则快照，与规则删除/修改串行互斥，
	// 防止对已删除或已变更规则写入孤儿 pending_replace 或继续发起远端 DeleteFile，且写完即刻释放读锁绝不跨 HTTP。
	snapStatus, err := directoryUploadRuleSnapshotStatusWithDB(db.Db, rule)
	if err != nil {
		unlockCleanup()
		return false, err
	}
	if snapStatus != directoryUploadRuleSnapshotMatched {
		unlockCleanup()
		return false, nil
	}
	err = db.Db.Transaction(func(tx *gorm.DB) error {
		record := service.newDirectoryUploadProcessedRecord(rule, rel, filePath, state, models.DirectoryUploadProcessedResultPendingReplace, 0)
		record.ReplacedRemoteFileId = strings.TrimSpace(replacedRemoteFileID)
		return models.UpsertDirectoryUploadProcessedFileWithDB(tx, record)
	})
	unlockCleanup()
	if err != nil {
		return false, err
	}
	return true, nil
}

func (service *Service) upsertDirectoryUploadProcessedWithDB(tx *gorm.DB, rule *models.DirectoryUploadRule, rel string, filePath string, state processedSourceState, result models.DirectoryUploadProcessedResult, uploadTaskID uint) error {
	record := service.newDirectoryUploadProcessedRecord(rule, rel, filePath, state, result, uploadTaskID)
	return models.UpsertDirectoryUploadProcessedFileWithDB(tx, record)
}

func (service *Service) newDirectoryUploadProcessedRecord(rule *models.DirectoryUploadRule, rel string, filePath string, state processedSourceState, result models.DirectoryUploadProcessedResult, uploadTaskID uint) *models.DirectoryUploadProcessedFile {
	now := service.now().UTC().UnixMilli()
	return &models.DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        rule.SyncPathIDValue(),
		AccountId:         rule.AccountId,
		ScopeHash:         state.scopeHash,
		SourceKey:         state.sourceKey,
		RelativePath:      filepath.ToSlash(rel),
		LocalFullPath:     filePath,
		SourceFingerprint: state.sourceFingerprint,
		FileSize:          state.fileSize,
		LocalMtimeNs:      state.mtimeNs,
		Result:            result,
		UploadTaskId:      uploadTaskID,
		ProcessedAt:       now,
		LastSeenAt:        now,
	}
}
