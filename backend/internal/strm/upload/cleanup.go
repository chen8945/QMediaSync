package directoryupload

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"

	"gorm.io/gorm"
)

var removeSourceFile = os.Remove

func init() {
	models.SetDirectoryUploadPureUploadCleanupHook(CleanupPureUploadSourceTask)
}

// CleanupSourceAfterStrmSuccess 在目录监控上传（及启用 STRM 时的 STRM 生成）成功后清理本地源文件。
func CleanupSourceAfterStrmSuccess(uploadTaskID uint) error {
	_, err := cleanupSourceAfterStrmSuccess(uploadTaskID)
	return err
}

// CleanupSourceAfterPureUploadSuccess 在纯上传模式（strm_enabled=false）上传成功后清理本地源文件。
func CleanupSourceAfterPureUploadSuccess(uploadTaskID uint) error {
	_, err := cleanupSourceAfterStrmSuccess(uploadTaskID)
	return err
}

// CleanupPureUploadSourceTask 在纯上传完成收尾时直接执行源文件删除，并同步更新内存中的 task 字段，
// 避免后续 task.complete() 持久化整行时覆盖 source_cleanup_status。
func CleanupPureUploadSourceTask(task *models.DbUploadTask, rule *models.DirectoryUploadRule) error {
	if task == nil || task.Source != models.UploadSourceDirectoryMonitor {
		return nil
	}
	if task.SourceCleanupStatus != models.UploadSourceCleanupStatusPending {
		return nil
	}
	if rule == nil || rule.StrmEnabled || !rule.DeleteSourceAfterSuccess {
		return nil
	}
	if !isSafePureUploadCleanupTask(task) {
		return persistTaskCleanupFields(task, models.UploadSourceCleanupStatusNone, "", 0)
	}
	if err := ensurePathWithinRoot(rule.MonitorPath, task.LocalFullPath); err != nil {
		_ = persistTaskCleanupFields(task, models.UploadSourceCleanupStatusFailed, err.Error(), 0)
		return err
	}
	if err := validateCurrentSourceFileForCleanup(task); err != nil {
		_ = persistTaskCleanupFields(task, models.UploadSourceCleanupStatusFailed, err.Error(), 0)
		return err
	}
	if err := removeSourceFile(task.LocalFullPath); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			wrapped := fmt.Errorf("删除源文件失败：%w", err)
			_ = persistTaskCleanupFields(task, models.UploadSourceCleanupStatusPending, wrapped.Error(), 0)
			return wrapped
		}
	} else if helpers.AppLogger != nil {
		helpers.AppLogger.Infof(
			"[目录上传] 已删除源文件：upload_task_id=%d rule_id=%d path=%s result=%s remote_file_id=%s",
			task.ID,
			rule.ID,
			task.LocalFullPath,
			task.UploadResult,
			task.RemoteFileId,
		)
	}
	if err := removeEmptyParents(filepath.Dir(task.LocalFullPath), rule.MonitorPath, task.ID, rule.ID); err != nil {
		_ = persistTaskCleanupFields(task, models.UploadSourceCleanupStatusPending, err.Error(), 0)
		return err
	}
	return persistTaskCleanupFields(task, models.UploadSourceCleanupStatusCompleted, "", helpers.NowUnixMilli())
}

func isSafePureUploadCleanupTask(task *models.DbUploadTask) bool {
	if task == nil {
		return false
	}
	if task.Status != models.UploadStatusCompleted && task.Status != models.UploadStatusRemoteCompletedFinalizing {
		return false
	}
	return hasSafeCleanupRemoteLocator(task)
}

func persistTaskCleanupFields(task *models.DbUploadTask, status models.UploadSourceCleanupStatus, cleanupErr string, deletedAt int64) error {
	if task == nil {
		return nil
	}
	task.SourceCleanupStatus = status
	task.SourceCleanupError = cleanupErr
	task.SourceDeletedAt = deletedAt
	if db.Db != nil && task.ID > 0 {
		if err := db.Db.Model(&models.DbUploadTask{}).
			Where("id = ?", task.ID).
			Updates(map[string]any{
				"source_cleanup_status": status,
				"source_cleanup_error":  cleanupErr,
				"source_deleted_at":     deletedAt,
			}).Error; err != nil {
			return err
		}
	}
	models.PublishUploadTaskChanged(task, "source_cleanup_changed")
	return nil
}

// cleanupSourceAfterStrmSuccess 返回本次调用是否完成了源文件清理收敛。
func cleanupSourceAfterStrmSuccess(uploadTaskID uint) (bool, error) {
	if uploadTaskID == 0 {
		return false, nil
	}
	var task models.DbUploadTask
	if err := db.Db.First(&task, uploadTaskID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	if task.Source != models.UploadSourceDirectoryMonitor {
		return false, nil
	}
	if task.SourceCleanupStatus != models.UploadSourceCleanupStatusPending {
		return false, nil
	}
	rule, err := findCleanupRule(&task)
	if err != nil {
		return false, markCleanupFailed(&task, err)
	}
	if rule == nil || !rule.DeleteSourceAfterSuccess {
		return false, markCleanupNone(&task)
	}
	if !isSafeCleanupUploadTask(&task) {
		return false, markCleanupNone(&task)
	}
	if rule.StrmEnabled {
		hasCompletedStrm, err := hasCompletedStrmTask(task.ID)
		if err != nil {
			return false, err
		}
		if !hasCompletedStrm {
			return false, nil
		}
	}
	if err := ensurePathWithinRoot(rule.MonitorPath, task.LocalFullPath); err != nil {
		return false, markCleanupFailed(&task, err)
	}
	if err := validateCurrentSourceFileForCleanup(&task); err != nil {
		return false, markCleanupFailed(&task, err)
	}
	if err := removeSourceFile(task.LocalFullPath); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return false, markCleanupPending(&task, fmt.Errorf("删除源文件失败：%w", err))
		}
	} else if helpers.AppLogger != nil {
		helpers.AppLogger.Infof(
			"[目录上传] 已删除源文件：upload_task_id=%d rule_id=%d path=%s result=%s remote_file_id=%s",
			task.ID,
			rule.ID,
			task.LocalFullPath,
			task.UploadResult,
			task.RemoteFileId,
		)
	}
	if err := removeEmptyParents(filepath.Dir(task.LocalFullPath), rule.MonitorPath, task.ID, rule.ID); err != nil {
		return false, markCleanupPending(&task, err)
	}
	task.SourceCleanupStatus = models.UploadSourceCleanupStatusCompleted
	task.SourceCleanupError = ""
	task.SourceDeletedAt = helpers.NowUnixMilli()
	if err := db.Db.Save(&task).Error; err != nil {
		return false, err
	}
	models.PublishUploadTaskChanged(&task, "source_cleanup_changed")
	return true, nil
}

// CleanupCompletedStrmDependencies 分页补偿已完成 STRM 依赖对应的待清理源文件。
func CleanupCompletedStrmDependencies(batchSize int) (int, error) {
	if db.Db == nil || !db.Db.Migrator().HasTable(&models.DbUploadTask{}) {
		return 0, nil
	}
	if batchSize <= 0 {
		batchSize = 200
	}
	cleaned := 0
	lastID := uint(0)
	var resultErr error
	for {
		tasks, err := findCompletedStrmDependencyUploadTasks(lastID, batchSize)
		if err != nil {
			return cleaned, errors.Join(resultErr, err)
		}
		if len(tasks) == 0 {
			return cleaned, resultErr
		}
		for i := range tasks {
			task := &tasks[i]
			lastID = task.ID
			cleanedSource, err := cleanupSourceAfterStrmSuccess(task.ID)
			if err != nil {
				resultErr = errors.Join(resultErr, err)
				continue
			}
			if cleanedSource {
				cleaned++
			}
		}
		if len(tasks) < batchSize {
			return cleaned, resultErr
		}
	}
}

// findCompletedStrmDependencyUploadTasks 查询已满足清理条件（STRM 已完成或纯上传规则已完成）的上传任务。
func findCompletedStrmDependencyUploadTasks(lastID uint, batchSize int) ([]models.DbUploadTask, error) {
	var tasks []models.DbUploadTask
	query := db.Db.Where(
		"id > ? AND source = ? AND status = ? AND source_cleanup_status = ?",
		lastID,
		models.UploadSourceDirectoryMonitor,
		models.UploadStatusCompleted,
		models.UploadSourceCleanupStatusPending,
	)
	if db.Db.Migrator().HasTable(&models.DirectoryUploadRule{}) {
		query = query.Where(
			"("+completedStrmDependencyCondition+") OR ("+completedPureUploadCondition+")",
			models.StrmGenerationTaskTypeFile,
			models.StrmGenerationStatusCompleted,
			false,
			false,
		)
	} else {
		query = query.Where(completedStrmDependencyCondition, models.StrmGenerationTaskTypeFile,
			models.StrmGenerationStatusCompleted,
		)
	}
	err := query.Order("id ASC").Limit(batchSize).Find(&tasks).Error
	return tasks, err
}

const completedPureUploadCondition = `
	EXISTS (
		SELECT 1 FROM directory_upload_rules AS dur
		WHERE dur.id = upload_tasks.directory_upload_rule_id
			AND dur.strm_enabled = ?
	)
	OR EXISTS (
		SELECT 1 FROM directory_upload_processed_files AS dupf
		INNER JOIN directory_upload_rules AS dur ON dur.id = dupf.rule_id
		WHERE dupf.upload_task_id = upload_tasks.id
			AND dur.strm_enabled = ?
	)`

func findCleanupRule(task *models.DbUploadTask) (*models.DirectoryUploadRule, error) {
	if task == nil || task.LocalFullPath == "" {
		return nil, nil
	}
	if task.DirectoryUploadRuleId != nil && *task.DirectoryUploadRuleId > 0 {
		rule, err := models.GetDirectoryUploadRuleById(*task.DirectoryUploadRuleId)
		if err == nil {
			return rule, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("读取目录监控清理规则失败：%w", err)
		}
		return nil, fmt.Errorf("读取目录监控清理规则失败：%w", err)
	}
	rule, found, err := findCleanupRuleByProcessedTask(task.ID)
	if err != nil || found {
		return rule, err
	}
	if task.SyncPathId == 0 {
		return nil, nil
	}
	var rules []*models.DirectoryUploadRule
	if err := db.Db.Where("sync_path_id = ?", task.SyncPathId).Find(&rules).Error; err != nil {
		return nil, err
	}
	var selected *models.DirectoryUploadRule
	selectedLen := -1
	for _, rule := range rules {
		if rule == nil {
			continue
		}
		if err := ensurePathWithinRoot(rule.MonitorPath, task.LocalFullPath); err != nil {
			continue
		}
		cleanLen := len(filepath.Clean(rule.MonitorPath))
		if cleanLen > selectedLen {
			selected = rule
			selectedLen = cleanLen
		}
	}
	if selected == nil && len(rules) > 0 {
		return nil, fmt.Errorf("源文件路径不在目录监控规则内：%s", task.LocalFullPath)
	}
	return selected, nil
}

func findCleanupRuleByProcessedTask(uploadTaskID uint) (*models.DirectoryUploadRule, bool, error) {
	if uploadTaskID == 0 {
		return nil, false, nil
	}
	var record models.DirectoryUploadProcessedFile
	if err := db.Db.Where("upload_task_id = ?", uploadTaskID).First(&record).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, false, nil
		}
		return nil, true, err
	}
	if record.RuleId == 0 {
		return nil, true, fmt.Errorf("目录监控处理记录缺少规则 ID：upload_task_id=%d", uploadTaskID)
	}
	rule, err := models.GetDirectoryUploadRuleById(record.RuleId)
	if err != nil {
		return nil, true, fmt.Errorf("读取目录监控清理规则失败：%w", err)
	}
	return rule, true, nil
}

func isSafeCleanupUploadTask(task *models.DbUploadTask) bool {
	if task == nil || task.Status != models.UploadStatusCompleted {
		return false
	}
	return hasSafeCleanupRemoteLocator(task)
}

func hasSafeCleanupRemoteLocator(task *models.DbUploadTask) bool {
	if task == nil {
		return false
	}
	switch task.UploadResult {
	case models.UploadResultRapidUpload, models.UploadResultMultipartUploaded, models.UploadResultRemoteExists:
	default:
		return false
	}
	switch task.SourceType {
	case models.SourceTypeBaiduPan, models.SourceTypeOpenList:
		return strings.TrimSpace(task.RemoteFullPath) != "" || strings.TrimSpace(task.RemoteFileId) != ""
	default:
		return strings.TrimSpace(task.RemoteFileId) != "" || strings.TrimSpace(task.RemotePickCode) != ""
	}
}

func validateCurrentSourceFileForCleanup(task *models.DbUploadTask) error {
	if task == nil {
		return errors.New("上传任务为空")
	}
	info, err := os.Stat(task.LocalFullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("读取源文件信息失败：%w", err)
	}
	expectedFingerprint := strings.TrimSpace(task.SourceFingerprint)
	if expectedFingerprint == "" {
		return errors.New("上传任务缺少源文件 fingerprint，跳过删除")
	}
	currentFingerprint := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	if currentFingerprint != expectedFingerprint {
		return fmt.Errorf("源文件已变化，跳过删除：fingerprint 不匹配 task=%s current=%s", expectedFingerprint, currentFingerprint)
	}
	return nil
}

// 清理只认最近一次文件生成结果；旧任务还在处理时也继续保留源文件。
const completedStrmDependencyCondition = `
	EXISTS (
		SELECT 1 FROM strm_generation_tasks AS strm
		WHERE strm.upload_task_id = upload_tasks.id
			AND strm.task_type = ? AND strm.status = ?
			AND NOT EXISTS (
				SELECT 1 FROM strm_generation_tasks AS newer
				WHERE newer.upload_task_id = strm.upload_task_id AND newer.id > strm.id
			)
	)
	AND NOT EXISTS (
		SELECT 1 FROM strm_generation_tasks AS active
		WHERE active.upload_task_id = upload_tasks.id
			AND active.status IN ('pending', 'running', 'finalizing', 'waiting_children')
	)`

func hasCompletedStrmTask(uploadTaskID uint) (bool, error) {
	var total int64
	err := db.Db.Model(&models.DbUploadTask{}).
		Where("id = ?", uploadTaskID).
		Where(completedStrmDependencyCondition, models.StrmGenerationTaskTypeFile,
			models.StrmGenerationStatusCompleted).
		Count(&total).Error
	return total > 0, err
}

func isSameCleanupPath(a string, b string) bool {
	a = filepath.Clean(a)
	b = filepath.Clean(b)
	if a == b {
		return true
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return false
}

func relativeCleanupPath(rootPath string, targetPath string) (string, error) {
	rootClean := filepath.Clean(rootPath)
	targetClean := filepath.Clean(targetPath)
	if runtime.GOOS == "windows" {
		return filepath.Rel(strings.ToLower(rootClean), strings.ToLower(targetClean))
	}
	return filepath.Rel(rootClean, targetClean)
}

func ensurePathWithinRoot(rootPath string, targetPath string) error {
	rel, err := relativeCleanupPath(rootPath, targetPath)
	if err != nil {
		return fmt.Errorf("计算路径边界失败：%w", err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("源文件路径越界：%s", filepath.Clean(targetPath))
	}
	return nil
}

func removeEmptyParents(startDir string, rootPath string, uploadTaskID uint, ruleID uint) error {
	rootPath = filepath.Clean(rootPath)
	dir := filepath.Clean(startDir)
	for {
		if isSameCleanupPath(dir, rootPath) {
			return nil
		}
		rel, err := relativeCleanupPath(rootPath, dir)
		if err != nil {
			return fmt.Errorf("计算路径边界失败：%w", err)
		}
		if rel == "." {
			return nil
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return fmt.Errorf("源文件路径越界：%s", dir)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				parent := filepath.Dir(dir)
				if isSameCleanupPath(parent, dir) {
					return nil
				}
				dir = parent
				continue
			}
			return fmt.Errorf("读取待清理目录失败：%w", err)
		}
		if len(entries) > 0 {
			return nil
		}
		if err := os.Remove(dir); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				parent := filepath.Dir(dir)
				if isSameCleanupPath(parent, dir) {
					return nil
				}
				dir = parent
				continue
			}
			return fmt.Errorf("删除空目录失败：%w", err)
		}
		if helpers.AppLogger != nil {
			helpers.AppLogger.Infof(
				"[目录上传] 已删除空目录：upload_task_id=%d rule_id=%d path=%s",
				uploadTaskID,
				ruleID,
				dir,
			)
		}
		parent := filepath.Dir(dir)
		if isSameCleanupPath(parent, dir) {
			return nil
		}
		dir = parent
	}
}

func markCleanupNone(task *models.DbUploadTask) error {
	if task == nil {
		return nil
	}
	if task.SourceCleanupStatus == models.UploadSourceCleanupStatusNone && task.SourceCleanupError == "" {
		return nil
	}
	task.SourceCleanupStatus = models.UploadSourceCleanupStatusNone
	task.SourceCleanupError = ""
	if err := db.Db.Save(task).Error; err != nil {
		return err
	}
	models.PublishUploadTaskChanged(task, "source_cleanup_changed")
	return nil
}

func markCleanupFailed(task *models.DbUploadTask, err error) error {
	if task == nil || err == nil {
		return err
	}
	task.SourceCleanupStatus = models.UploadSourceCleanupStatusFailed
	task.SourceCleanupError = err.Error()
	if saveErr := db.Db.Save(task).Error; saveErr != nil {
		return saveErr
	}
	models.PublishUploadTaskChanged(task, "source_cleanup_changed")
	return err
}

// markCleanupPending 记录可重试的清理错误，使启动和周期补偿可以再次尝试。
func markCleanupPending(task *models.DbUploadTask, err error) error {
	if task == nil || err == nil {
		return err
	}
	task.SourceCleanupStatus = models.UploadSourceCleanupStatusPending
	task.SourceCleanupError = err.Error()
	if saveErr := db.Db.Save(task).Error; saveErr != nil {
		return saveErr
	}
	models.PublishUploadTaskChanged(task, "source_cleanup_changed")
	return err
}
