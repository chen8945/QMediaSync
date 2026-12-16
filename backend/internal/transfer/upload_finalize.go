package transfer

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/clients"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	syncscope "qmediasync/internal/syncscope"
)

// FinalizeRemoteCompletedUploadWithClaim 原子抢占待收尾上传任务并执行本地后处理。
func FinalizeRemoteCompletedUploadWithClaim(ctx context.Context, task *models.DbUploadTask) error {
	claimed, err := task.ClaimRemoteCompletedFinalize(ctx)
	if err != nil {
		return fmt.Errorf("抢占待收尾任务失败：%w", err)
	}
	if !claimed {
		return nil
	}
	if err := FinalizeRemoteCompletedUpload(ctx, task); err != nil {
		if revertErr := task.RevertRemoteCompletedFinalizing(err); revertErr != nil {
			return errors.Join(err, fmt.Errorf("恢复待收尾状态失败：%w", revertErr))
		}
		return err
	}
	return nil
}

// FinalizeRemoteCompletedUpload 执行远端上传完成后的账本推进、STRM 生成入队、刮削临时清理与任务完结。
func FinalizeRemoteCompletedUpload(ctx context.Context, task *models.DbUploadTask) error {
	var ruleCache resolvedDirectoryUploadRule
	if err := markDirectoryUploadProcessedAfterUploadComplete(ctx, task, &ruleCache); err != nil {
		return fmt.Errorf("标记目录监控源文件上传完成失败：%w", err)
	}
	notifyStrm, err := enqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(ctx, task, false, &ruleCache)
	if err != nil {
		return fmt.Errorf("创建 STRM 生成任务失败：%w", err)
	}
	if task.Source == models.UploadSourceScrape {
		scrapeMediaFile := models.GetScrapeMediaFileById(task.ScrapeMediaFileId)
		if scrapeMediaFile == nil {
			helpers.AppLogger.Errorf("刮削文件 %d 不存在", task.ScrapeMediaFileId)
		} else {
			scrapeMediaFile.RemoveTmpFiles(task)
		}
	}
	if err := task.CompleteUpload(); err != nil {
		return fmt.Errorf("标记上传任务完成失败：%w", err)
	}
	if notifyStrm {
		models.NotifyStrmGenerationEnqueued()
	}
	if task != nil && task.ID > 0 && task.Source == models.UploadSourceDirectoryMonitor {
		triggerDirectoryUploadCleanupAfterComplete(task.ID)
	}
	return nil
}

type resolvedDirectoryUploadRule struct {
	resolved bool
	rule     *models.DirectoryUploadRule
}

func (cache *resolvedDirectoryUploadRule) get(ctx context.Context, task *models.DbUploadTask) (*models.DirectoryUploadRule, error) {
	if cache != nil && cache.resolved {
		return cache.rule, nil
	}
	rule, err := resolveDirectoryUploadRule(ctx, task)
	if err != nil {
		return nil, err
	}
	if cache != nil {
		cache.rule = rule
		cache.resolved = true
	}
	return rule, nil
}

func isMissingTableErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such table") ||
		strings.Contains(msg, "42p01") ||
		(strings.Contains(msg, "relation") && strings.Contains(msg, "does not exist"))
}

func resolveDirectoryUploadRule(ctx context.Context, task *models.DbUploadTask) (*models.DirectoryUploadRule, error) {
	if task == nil || task.Source != models.UploadSourceDirectoryMonitor || db.Db == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	conn := db.Db.WithContext(ctx)
	if task.DirectoryUploadRuleId != nil && *task.DirectoryUploadRuleId > 0 {
		var rule models.DirectoryUploadRule
		if err := conn.First(&rule, *task.DirectoryUploadRuleId).Error; err == nil {
			rule.LoadIgnorePatterns()
			return &rule, nil
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			if ctx.Err() == nil && isMissingTableErr(err) && !conn.Migrator().HasTable(&models.DirectoryUploadRule{}) {
				return nil, nil
			}
			return nil, err
		}
	}
	if task.ID > 0 {
		var record models.DirectoryUploadProcessedFile
		if err := conn.Select("rule_id").Where("upload_task_id = ?", task.ID).First(&record).Error; err == nil && record.RuleId > 0 {
			var rule models.DirectoryUploadRule
			if err := conn.First(&rule, record.RuleId).Error; err == nil {
				rule.LoadIgnorePatterns()
				return &rule, nil
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				if ctx.Err() == nil && isMissingTableErr(err) && !conn.Migrator().HasTable(&models.DirectoryUploadRule{}) {
					return nil, nil
				}
				return nil, err
			}
		} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			if ctx.Err() == nil && isMissingTableErr(err) && !conn.Migrator().HasTable(&models.DirectoryUploadProcessedFile{}) {
				return nil, nil
			}
			return nil, err
		}
	}
	return nil, nil
}

// MarkDirectoryUploadProcessedAfterUploadComplete 在远端上传完成后推进目录监控处理账本状态。
func MarkDirectoryUploadProcessedAfterUploadComplete(task *models.DbUploadTask) error {
	return markDirectoryUploadProcessedAfterUploadComplete(context.Background(), task, nil)
}

func markDirectoryUploadProcessedAfterUploadComplete(ctx context.Context, task *models.DbUploadTask, ruleCache *resolvedDirectoryUploadRule) error {
	if task == nil || task.Source != models.UploadSourceDirectoryMonitor {
		return nil
	}
	if strings.TrimSpace(task.SourceFingerprint) == "" {
		return nil
	}
	rule, err := ruleCache.get(ctx, task)
	if err != nil {
		return err
	}
	if rule != nil && !rule.StrmEnabled {
		result, ok := directoryUploadProcessedResultForUploadResult(task.UploadResult)
		if !ok {
			return nil
		}
		return models.MarkDirectoryUploadProcessedUploaded(task.ID, result)
	}
	result, ok := directoryUploadProcessedPendingStrmResultForUploadResult(task.UploadResult)
	if !ok {
		return nil
	}
	return models.MarkDirectoryUploadProcessedUploaded(task.ID, result)
}

// MarkDirectoryUploadProcessedAfterStrmWithDB 在给定事务中将目录监控处理账本推进为终态。
func MarkDirectoryUploadProcessedAfterStrmWithDB(tx *gorm.DB, task *models.DbUploadTask) error {
	if task == nil || task.Source != models.UploadSourceDirectoryMonitor {
		return nil
	}
	if strings.TrimSpace(task.SourceFingerprint) == "" {
		return nil
	}
	result, ok := directoryUploadProcessedResultForUploadResult(task.UploadResult)
	if !ok {
		return nil
	}
	var record models.DirectoryUploadProcessedFile
	if err := tx.Where("upload_task_id = ?", task.ID).First(&record).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if models.IsDirectoryUploadProcessedTerminal(record.Result) {
		return nil
	}
	return models.MarkDirectoryUploadProcessedUploadedWithDB(tx, task.ID, result)
}

func directoryUploadProcessedResultForUploadResult(result models.UploadResult) (models.DirectoryUploadProcessedResult, bool) {
	switch result {
	case models.UploadResultRapidUpload, models.UploadResultMultipartUploaded:
		return models.DirectoryUploadProcessedResultUploaded, true
	case models.UploadResultRemoteExists:
		return models.DirectoryUploadProcessedResultRemoteExists, true
	default:
		return "", false
	}
}

func directoryUploadProcessedPendingStrmResultForUploadResult(result models.UploadResult) (models.DirectoryUploadProcessedResult, bool) {
	switch result {
	case models.UploadResultRapidUpload, models.UploadResultMultipartUploaded:
		return models.DirectoryUploadProcessedResultUploadedPendingStrm, true
	case models.UploadResultRemoteExists:
		return models.DirectoryUploadProcessedResultRemoteExistsPendingStrm, true
	default:
		return "", false
	}
}

func markDirectoryUploadProcessedStrmEnqueueFailed(task *models.DbUploadTask) error {
	if task == nil || task.Source != models.UploadSourceDirectoryMonitor {
		return nil
	}
	if strings.TrimSpace(task.SourceFingerprint) == "" {
		return nil
	}
	if _, ok := directoryUploadProcessedPendingStrmResultForUploadResult(task.UploadResult); !ok {
		return nil
	}
	return models.MarkDirectoryUploadProcessedStrmEnqueueFailed(task.ID)
}

// EnqueueStrmGenerationAfterUpload 根据上传完成结果创建 STRM 生成任务。
func EnqueueStrmGenerationAfterUpload(ctx context.Context, task *models.DbUploadTask) error {
	strmTask, release, err := prepareStrmGenerationAfterUploadWithScope(ctx, task, nil)
	if release != nil {
		defer release()
	}
	if err != nil || strmTask == nil {
		return err
	}
	_, err = models.EnqueueStrmGenerationTask(strmTask)
	return err
}

// EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed 创建 STRM 任务并更新目录监控处理账本，
// 同时完整支持纯上传模式（跳过 STRM 入队并在上传任务已落库完成时触发源文件清理）及未绑定规则的独立 STRM 入队。
func EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(ctx context.Context, task *models.DbUploadTask) error {
	var ruleCache resolvedDirectoryUploadRule
	_, err := enqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(ctx, task, true, &ruleCache)
	return err
}

func enqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(ctx context.Context, task *models.DbUploadTask, triggerImmediatePostActions bool, ruleCache *resolvedDirectoryUploadRule) (bool, error) {
	if task != nil && task.Source == models.UploadSourceDirectoryMonitor && task.UploadResult != models.UploadResultSkippedAfterRapidWait {
		rule, ruleErr := ruleCache.get(ctx, task)
		if ruleErr != nil {
			if markErr := markDirectoryUploadProcessedStrmEnqueueFailed(task); markErr != nil {
				return false, errors.Join(ruleErr, markErr)
			}
			return false, ruleErr
		}
		if rule != nil && !rule.StrmEnabled {
			if err := MarkDirectoryUploadProcessedAfterStrmWithDB(db.Db.WithContext(ctx), task); err != nil {
				return false, err
			}
			if triggerImmediatePostActions && task.Status == models.UploadStatusCompleted && task.ID > 0 {
				triggerDirectoryUploadCleanupAfterComplete(task.ID)
			}
			return false, nil
		}
	}

	strmTask, release, err := prepareStrmGenerationAfterUploadWithScope(ctx, task, ruleCache)
	if release != nil {
		defer release()
	}
	reused := false
	if err == nil && strmTask != nil {
		err = db.Db.Transaction(func(tx *gorm.DB) error {
			var enqueueErr error
			if _, reused, enqueueErr = models.EnqueueStrmGenerationTaskWithStatus(tx, strmTask); enqueueErr != nil {
				return enqueueErr
			}
			return MarkDirectoryUploadProcessedAfterStrmWithDB(tx, task)
		})
	}
	if err != nil {
		if markErr := markDirectoryUploadProcessedStrmEnqueueFailed(task); markErr != nil {
			return false, errors.Join(err, markErr)
		}
		return false, err
	}
	shouldNotify := strmTask != nil && !reused
	if shouldNotify && triggerImmediatePostActions {
		models.NotifyStrmGenerationEnqueued()
	}
	return shouldNotify, nil
}

func triggerDirectoryUploadCleanupAfterComplete(uploadTaskID uint) {
	if uploadTaskID == 0 {
		return
	}
	if handled, err := models.InvokeDirectoryUploadPureUploadCleanupHook(uploadTaskID); handled && err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("[目录上传] 上传完成后清理源文件未完成：task_id=%d err=%s", uploadTaskID, helpers.SafeLogError(err))
	}
}

// prepareStrmGenerationAfterUploadWithScope 保护旧文件信息，直到后续任务入队完成。
func prepareStrmGenerationAfterUploadWithScope(ctx context.Context, task *models.DbUploadTask, ruleCache *resolvedDirectoryUploadRule) (*models.StrmGenerationTask, func(), error) {
	if db.Db == nil {
		return nil, nil, errors.New("数据库连接为空")
	}
	if task == nil || (task.Source != models.UploadSourceDirectoryMonitor && task.Source != models.UploadSourceStrm) ||
		task.UploadResult == models.UploadResultSkippedAfterRapidWait || !hasStrmGenerationCompletionLocator(task) {
		result, err := prepareStrmGenerationAfterUploadWithRule(ctx, task, ruleCache)
		return result, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		scopes, err := uploadStrmScopes(ctx, task)
		if err != nil {
			return nil, nil, err
		}
		release, err := syncscope.Acquire(ctx, scopes...)
		if err != nil {
			return nil, nil, err
		}
		current, err := uploadStrmScopes(ctx, task)
		if err != nil {
			release()
			return nil, nil, err
		}
		if !slices.Equal(scopes, current) {
			release()
			continue
		}
		result, err := prepareStrmGenerationAfterUploadWithRule(ctx, task, ruleCache)
		return result, release, err
	}
}

func uploadStrmScopes(ctx context.Context, task *models.DbUploadTask) ([]syncscope.Scope, error) {
	scope := syncscope.Scope{
		SyncPathID: task.SyncPathId, SourceType: string(task.SourceType), AccountID: task.AccountId,
		RemotePath: remoteParentPathForStrmTask(task.RemoteFullPath, task.FileName),
	}
	scope.WholeAccount = scope.RemotePath == ""
	scope.Global = task.SourceType == "" || (task.SyncPathId == 0 && task.AccountId == 0)
	scopes := []syncscope.Scope{scope}
	if task.SyncFileId == 0 {
		return scopes, nil
	}
	var file models.SyncFile
	if err := db.Db.WithContext(ctx).First(&file, task.SyncFileId).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return scopes, nil
		}
		return nil, err
	}
	scopes = append(scopes, syncscope.Scope{
		SyncPathID: file.SyncPathId, SourceType: string(file.SourceType), AccountID: file.AccountId,
		RemotePath: file.RemoteDirPath, LocalPath: file.LocalFilePath,
		Global: file.SourceType == "" || file.RemoteDirPath == "" || file.LocalFilePath == "",
	})
	return scopes, nil
}

// prepareStrmGenerationAfterUpload 在事务外读取恢复信息和远端详情，避免占用 SQLite 唯一连接。
func prepareStrmGenerationAfterUpload(ctx context.Context, task *models.DbUploadTask) (*models.StrmGenerationTask, error) {
	return prepareStrmGenerationAfterUploadWithRule(ctx, task, nil)
}

func prepareStrmGenerationAfterUploadWithRule(ctx context.Context, task *models.DbUploadTask, ruleCache *resolvedDirectoryUploadRule) (*models.StrmGenerationTask, error) {
	if db.Db == nil {
		return nil, errors.New("数据库连接为空")
	}
	if task == nil {
		return nil, nil
	}
	if task.Source != models.UploadSourceDirectoryMonitor && task.Source != models.UploadSourceStrm {
		return nil, nil
	}
	if task.UploadResult == models.UploadResultSkippedAfterRapidWait {
		return nil, nil
	}
	if !hasStrmGenerationCompletionLocator(task) {
		if task.Source == models.UploadSourceDirectoryMonitor {
			if _, ok := directoryUploadProcessedPendingStrmResultForUploadResult(task.UploadResult); ok {
				return nil, errors.New("目录监控上传任务缺少远端完成信息")
			}
		}
		return nil, nil
	}

	var rule *models.DirectoryUploadRule
	if task.Source == models.UploadSourceDirectoryMonitor {
		var ruleErr error
		rule, ruleErr = ruleCache.get(ctx, task)
		if ruleErr != nil {
			return nil, ruleErr
		}
		if rule != nil && !rule.StrmEnabled {
			return nil, nil
		}
	}

	syncPathID := task.SyncPathId
	ruleIDPtr := task.DirectoryUploadRuleId
	if rule != nil {
		if (ruleIDPtr == nil || *ruleIDPtr == 0) && rule.ID > 0 {
			ruleIDPtr = models.UintPtr(rule.ID)
		}
		if syncPathID == 0 && rule.SyncPathIDValue() > 0 {
			syncPathID = rule.SyncPathIDValue()
		}
	}
	accountID := task.AccountId
	if accountID == 0 && rule != nil && rule.AccountId > 0 {
		accountID = rule.AccountId
	}
	parentID := task.RemotePathId
	fileName := task.FileName
	remotePath := remoteParentPathForStrmTask(task.RemoteFullPath, fileName)
	fileSize := task.FileSize
	sha1 := task.RemoteSha1
	strmPickCode := task.RemotePickCode
	var mtime int64
	if session, err := models.GetUploadSessionByUploadTaskIDContext(ctx, task.ID); err == nil && session != nil {
		if parentID == "" {
			parentID = session.CompletedParentId
		}
		if fileSize == 0 {
			fileSize = session.CompletedSize
		}
		if sha1 == "" {
			// 仅作为 STRM 收尾的内部恢复信息；队列公开字段不会从该 checkpoint 回填。
			sha1 = session.CompletedSha1
		}
		mtime = session.CompletedMtime
	}
	if task.SyncFileId > 0 {
		var syncFile models.SyncFile
		if err := db.Db.WithContext(ctx).Where("id = ?", task.SyncFileId).First(&syncFile).Error; err == nil {
			if syncPathID == 0 {
				syncPathID = syncFile.SyncPathId
			}
			if accountID == 0 {
				accountID = syncFile.AccountId
			}
			if parentID == "" {
				parentID = syncFile.ParentId
			}
			if remotePath == "" {
				remotePath = syncFile.RemoteDirPath
			}
			if fileName == "" {
				fileName = syncFile.FileName
			}
			if fileSize == 0 {
				fileSize = syncFile.FileSize
			}
			if sha1 == "" {
				sha1 = syncFile.ContentSHA1
			}
			if mtime == 0 {
				mtime = syncFile.ModifiedAt
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if remotePath == "" {
		var err error
		remotePath, err = resolveHistoricalStrmRemotePath(ctx, task)
		if err != nil {
			return nil, err
		}
	}
	if hasBaiduImmediateStrmMetadata(task, remotePath, fileName, fileSize) {
		// 百度播放接口沿用 pickcode 参数名接收 fs_id。该值只属于内部 STRM
		// 任务，不能写回上传队列的 remote_pick_code（后者严格只表示 115 PickCode）。
		parentID = remotePath
		strmPickCode = task.RemoteFileId
		mtime = task.BaiduUploadMtime()
	}
	if syncPathID == 0 {
		if task.Source == models.UploadSourceDirectoryMonitor {
			if ruleIDPtr == nil || *ruleIDPtr == 0 {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Infof("[目录上传] 上传任务已脱离目录监控规则且无绑定同步目录，跳过 STRM 生成直接完成收尾：task_id=%d remote_path=%s", task.ID, task.RemoteFullPath)
				}
				return nil, nil
			}
		} else {
			return nil, nil
		}
	}

	source := models.StrmGenerationSourceUploadCompleted
	if task.UploadResult == models.UploadResultRemoteExists {
		source = models.StrmGenerationSourceRemoteExists
	}
	if task.SourceType == models.SourceType115 && task.Source == models.UploadSourceStrm && strings.ContainsAny(task.LocalFullPath, "／＼") &&
		!strings.HasSuffix(filepath.ToSlash(task.LocalFullPath), filepath.ToSlash(filepath.Join(remotePath, helpers.Local115Name(fileName)))) {
		// 旧上传记录只有拼平路径，不能据此反推字面分隔符的目录边界。
		remotePath = ""
	}
	scopeField := fmt.Sprint(syncPathID)
	if syncPathID == 0 && ruleIDPtr != nil && *ruleIDPtr > 0 {
		scopeField = fmt.Sprintf("rule:%d", *ruleIDPtr)
	}
	requestHash := models.BuildStrmRequestHash(
		string(source),
		scopeField,
		fmt.Sprint(task.ID),
		task.RemoteFileId,
		strmPickCode,
	)
	refreshMediaServers := false
	if rule != nil {
		refreshMediaServers = rule.RefreshMediaServers
	}
	return &models.StrmGenerationTask{
		Source:                source,
		TaskType:              models.StrmGenerationTaskTypeFile,
		UploadTaskId:          task.ID,
		SyncPathId:            syncPathID,
		DirectoryUploadRuleId: ruleIDPtr,
		AccountId:             accountID,
		RefreshEmby:           refreshMediaServers,
		FileId:                task.RemoteFileId,
		ParentId:              parentID,
		PickCode:              strmPickCode,
		Path:                  remotePath,
		FileName:              fileName,
		FileSize:              fileSize,
		Sha1:                  sha1,
		Mtime:                 mtime,
		RequestHash:           requestHash,
	}, nil
}

func hasBaiduImmediateStrmMetadata(task *models.DbUploadTask, remotePath string, fileName string, fileSize int64) bool {
	if task == nil || task.SourceType != models.SourceTypeBaiduPan || task.BaiduUploadMtime() <= 0 {
		return false
	}
	return strings.TrimSpace(task.RemoteFileId) != "" &&
		strings.TrimSpace(remotePath) != "" &&
		strings.TrimSpace(fileName) != "" &&
		fileSize > 0
}

func hasStrmGenerationCompletionLocator(task *models.DbUploadTask) bool {
	if task == nil {
		return false
	}
	switch task.SourceType {
	case models.SourceTypeBaiduPan, models.SourceTypeOpenList:
		return strings.TrimSpace(task.RemoteFullPath) != "" ||
			(task.Source == models.UploadSourceStrm && task.SyncFileId > 0)
	default:
		return strings.TrimSpace(task.RemoteFileId) != "" || strings.TrimSpace(task.RemotePickCode) != ""
	}
}

// resolveHistoricalStrmRemotePath 只为缺少完整路径的历史 115 STRM 上传按新完成文件 ID 查询一次详情。
// 查询结果仅用于构造 STRM 任务，不能反写历史上传任务的展示路径。
func resolveHistoricalStrmRemotePath(ctx context.Context, task *models.DbUploadTask) (string, error) {
	if task == nil || task.Source != models.UploadSourceStrm || task.SourceType != models.SourceType115 {
		return "", errors.New("上传任务缺少远端完整路径")
	}
	if strings.TrimSpace(task.RemoteFileId) == "" {
		return "", errors.New("历史 STRM 上传任务缺少新远端文件 ID，无法确定远端路径")
	}

	account := task.Account
	if account == nil {
		var err error
		account, err = models.GetAccountByIDContext(ctx, task.AccountId)
		if err != nil {
			return "", fmt.Errorf("查询历史 STRM 上传账户失败：%w", err)
		}
		task.Account = account
	}
	detail, err := Get115FileDetailByCid(ctx, clients.Get115Client(account), task.RemoteFileId)
	if err != nil {
		return "", fmt.Errorf("查询历史 STRM 上传远端文件详情失败：%w", err)
	}
	if detail == nil {
		return "", errors.New("查询历史 STRM 上传远端文件详情失败：返回空数据")
	}

	fileName := task.FileName
	if fileName == "" {
		fileName = detail.FileName
	}
	for _, candidate := range []string{detail.Path, detail.GetFullPath()} {
		if remotePath := remoteParentPathForStrmTask(candidate, fileName); remotePath != "" {
			return remotePath, nil
		}
	}
	return "", errors.New("查询历史 STRM 上传远端文件详情失败：缺少可用目录路径")
}

func remoteParentPathForStrmTask(remoteFilePath string, fileName string) string {
	if strings.ContainsAny(fileName, "/\\") && strings.HasSuffix(remoteFilePath, "/"+fileName) {
		parent := strings.TrimSuffix(remoteFilePath, "/"+fileName)
		if parent == "" && strings.HasPrefix(remoteFilePath, "/") {
			return "/"
		}
		return parent
	}
	if strings.TrimSpace(remoteFilePath) == "" || fileName == "" || strings.TrimSpace(fileName) == "" {
		return remoteFilePath
	}
	cleaned := path.Clean(remoteFilePath)
	if path.Base(cleaned) != fileName {
		return remoteFilePath
	}
	parent := path.Dir(cleaned)
	if parent == "." {
		return ""
	}
	return parent
}
