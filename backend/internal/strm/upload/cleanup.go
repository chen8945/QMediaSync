package directoryupload

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"

	"gorm.io/gorm"
)

var removeSourceFileInRoot = func(root *os.Root, relPath string) error {
	return root.Remove(relPath)
}

type uploadTaskCleanupLockEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	uploadTaskCleanupLocksMu sync.Mutex
	uploadTaskCleanupLocks   = make(map[uint]*uploadTaskCleanupLockEntry)
)

// lockUploadTaskCleanup 为同一 uploadTaskID 提供引用计数串行互斥，释放时自动回收空条目防止 map 无限增长。
func lockUploadTaskCleanup(uploadTaskID uint) func() {
	uploadTaskCleanupLocksMu.Lock()
	entry := uploadTaskCleanupLocks[uploadTaskID]
	if entry == nil {
		entry = &uploadTaskCleanupLockEntry{}
		uploadTaskCleanupLocks[uploadTaskID] = entry
	}
	entry.refs++
	uploadTaskCleanupLocksMu.Unlock()

	entry.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			entry.mu.Unlock()

			uploadTaskCleanupLocksMu.Lock()
			entry.refs--
			if entry.refs == 0 && uploadTaskCleanupLocks[uploadTaskID] == entry {
				delete(uploadTaskCleanupLocks, uploadTaskID)
			}
			uploadTaskCleanupLocksMu.Unlock()
		})
	}
}

func init() {
	models.SetDirectoryUploadPureUploadCleanupHook(CleanupSourceAfterPureUploadSuccess)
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

type cleanupOutcome int

const (
	cleanupOutcomeNoop cleanupOutcome = iota
	cleanupOutcomeMarkFailed
	cleanupOutcomeMarkPending
	cleanupOutcomeMarkCompleted
)

// cleanupSourceAfterStrmSuccess 统一承接纯上传、STRM 后清理与补偿重试，返回本次调用是否完成了源文件清理收敛。
func cleanupSourceAfterStrmSuccess(uploadTaskID uint) (bool, error) {
	if uploadTaskID == 0 || db.Db == nil {
		return false, nil
	}

	// 单任务串行锁先于 RLockDirectoryUploadCleanup 获取、晚于条件 DB 更新释放，
	// 严守 perTaskLock -> RLockDirectoryUploadCleanup -> release RLock -> DB Update 锁序。
	unlockTask := lockUploadTaskCleanup(uploadTaskID)
	defer unlockTask()

	unlockCleanup := models.RLockDirectoryUploadCleanup()
	defer unlockCleanup()

	var task models.DbUploadTask
	if err := db.Db.First(&task, uploadTaskID).Error; err != nil {
		unlockCleanup()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	if task.Source != models.UploadSourceDirectoryMonitor {
		unlockCleanup()
		return false, nil
	}
	if task.SourceCleanupStatus != models.UploadSourceCleanupStatusPending {
		unlockCleanup()
		return false, nil
	}
	rule, err := findCleanupRule(&task)
	if err != nil {
		unlockCleanup()
		return false, markCleanupFailed(&task, err)
	}
	if rule == nil || !rule.Enabled || !rule.DeleteSourceAfterSuccess ||
		task.SourceType != rule.SourceType ||
		(rule.AccountId != 0 && task.AccountId != rule.AccountId) {
		unlockCleanup()
		return false, markCleanupNone(&task)
	}
	if isNonTerminalCleanupUploadStatus(task.Status) {
		unlockCleanup()
		return false, nil
	}
	if !isSafeCleanupUploadTask(&task) {
		unlockCleanup()
		return false, markCleanupNone(&task)
	}
	if rule.StrmEnabled {
		hasCompletedStrm, err := hasCompletedStrmTask(task.ID)
		if err != nil {
			unlockCleanup()
			return false, err
		}
		if !hasCompletedStrm {
			unlockCleanup()
			return false, nil
		}
	}

	outcome, fsErr := deleteSourceFileAndEmptyParentsInRoot(&task, rule)
	// 删盘完成后立即释放读锁，再执行条件 DB 更新，严守 CleanupMutationLock -> DB Transaction 单调锁序。
	unlockCleanup()

	switch outcome {
	case cleanupOutcomeMarkFailed:
		return false, markCleanupFailed(&task, fsErr)
	case cleanupOutcomeMarkPending:
		return false, markCleanupPending(&task, fsErr)
	case cleanupOutcomeMarkCompleted:
		return markCleanupCompleted(&task)
	default:
		return false, nil
	}
}

// deleteSourceFileAndEmptyParentsInRoot 在 RLock 保护下通过 os.OpenRoot(EvalSymlinks(monitor_path)) 校验边界、核验 fingerprint 并执行删盘与空父目录清理。
func deleteSourceFileAndEmptyParentsInRoot(task *models.DbUploadTask, rule *models.DirectoryUploadRule) (cleanupOutcome, error) {
	if task == nil || rule == nil {
		return cleanupOutcomeMarkFailed, errors.New("上传任务或目录监控规则为空")
	}
	monitorPath := strings.TrimSpace(rule.MonitorPath)
	targetPath := strings.TrimSpace(task.LocalFullPath)
	if monitorPath == "" || targetPath == "" || strings.ContainsRune(targetPath, 0) {
		return cleanupOutcomeMarkFailed, fmt.Errorf("源文件路径越界：%s", filepath.Clean(targetPath))
	}
	if hasParentTraversalSegment(targetPath) {
		return cleanupOutcomeMarkFailed, fmt.Errorf("源文件路径越界：%s", filepath.Clean(targetPath))
	}

	absRoot, err := filepath.Abs(monitorPath)
	if err != nil {
		return cleanupOutcomeMarkFailed, fmt.Errorf("解析监控根目录失败：%w", err)
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return cleanupOutcomeMarkFailed, fmt.Errorf("解析监控根目录真实路径失败：%w", err)
	}
	rootInfo, err := os.Lstat(realRoot)
	if err != nil {
		return cleanupOutcomeMarkFailed, fmt.Errorf("读取监控根目录信息失败：%w", err)
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return cleanupOutcomeMarkFailed, fmt.Errorf("监控根目录无效：%s", monitorPath)
	}

	rel, err := relativeCleanupPathInRoot(absRoot, realRoot, targetPath)
	if err != nil {
		return cleanupOutcomeMarkFailed, fmt.Errorf("源文件路径越界：%s", filepath.Clean(targetPath))
	}

	root, err := os.OpenRoot(realRoot)
	if err != nil {
		return cleanupOutcomeMarkFailed, fmt.Errorf("打开监控根目录句柄失败：%w", err)
	}
	defer root.Close()

	parts := strings.Split(rel, string(filepath.Separator))
	alreadyMissing := false
	current := ""
	for i := 0; i < len(parts)-1; i++ {
		if i == 0 {
			current = parts[i]
		} else {
			current = filepath.Join(current, parts[i])
		}
		info, lerr := root.Lstat(current)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				alreadyMissing = true
				break
			}
			return cleanupOutcomeMarkFailed, fmt.Errorf("校验监控子目录失败：%w", lerr)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return cleanupOutcomeMarkFailed, fmt.Errorf("监控子目录被替换为符号链接或非目录，拒绝删除：%s", current)
		}
	}

	if !alreadyMissing {
		leafInfo, lerr := root.Lstat(rel)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				alreadyMissing = true
			} else {
				return cleanupOutcomeMarkFailed, fmt.Errorf("读取源文件信息失败：%w", lerr)
			}
		} else {
			outcome, err := verifyAndRemoveLeafInRoot(root, realRoot, rel, leafInfo, task, rule)
			if err != nil {
				return outcome, err
			}
		}
	}

	dirRel := filepath.Dir(rel)
	if dirRel != "." && dirRel != "" {
		permFailure, err := removeEmptyParentsInRoot(root, dirRel, filepath.Clean(monitorPath), task.ID, rule.ID)
		if err != nil {
			if permFailure {
				return cleanupOutcomeMarkFailed, err
			}
			return cleanupOutcomeMarkPending, err
		}
	}
	return cleanupOutcomeMarkCompleted, nil
}

func verifyAndRemoveLeafInRoot(
	root *os.Root,
	realRoot string,
	rel string,
	leafInfo os.FileInfo,
	task *models.DbUploadTask,
	rule *models.DirectoryUploadRule,
) (cleanupOutcome, error) {
	switch {
	case leafInfo.Mode().IsRegular():
		file, err := root.Open(rel)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return cleanupOutcomeMarkCompleted, nil
			}
			return cleanupOutcomeMarkFailed, fmt.Errorf("打开源文件失败：%w", err)
		}
		openedInfo, statErr := file.Stat()
		_ = file.Close()
		if statErr != nil {
			return cleanupOutcomeMarkFailed, fmt.Errorf("读取源文件信息失败：%w", statErr)
		}
		if !openedInfo.Mode().IsRegular() || !os.SameFile(leafInfo, openedInfo) {
			return cleanupOutcomeMarkFailed, errors.New("源文件在校验期间发生替换，拒绝删除")
		}
		if err := verifyCleanupFingerprint(task, openedInfo); err != nil {
			return cleanupOutcomeMarkFailed, err
		}
	case leafInfo.Mode()&os.ModeSymlink != 0:
		// 先经 Lstat 确认祖先无符号链接后，再通过 EvalSymlinks 验证符号链接真实目标仍在 realRoot 内，
		// 避免 Go os.Root.Stat 误拒指向监控根内的合法绝对路径符号链接。
		safeLinkPath := filepath.Join(realRoot, rel)
		resolvedTarget, err := filepath.EvalSymlinks(safeLinkPath)
		if err != nil {
			// 符号链接本身已不存在按已完成收敛；若链接仍在而目标缺失（悬空链接）则保持失败。
			if errors.Is(err, os.ErrNotExist) {
				if _, lerr := root.Lstat(rel); errors.Is(lerr, os.ErrNotExist) {
					return cleanupOutcomeMarkCompleted, nil
				}
			}
			return cleanupOutcomeMarkFailed, fmt.Errorf("解析源文件符号链接目标失败：%w", err)
		}
		targetRel, err := relativeCleanupPathInRoot(realRoot, realRoot, resolvedTarget)
		if err != nil {
			return cleanupOutcomeMarkFailed, fmt.Errorf("源文件符号链接目标超出监控根目录，拒绝删除：%s", resolvedTarget)
		}
		targetFile, err := root.Open(targetRel)
		if err != nil {
			return cleanupOutcomeMarkFailed, fmt.Errorf("读取源文件符号链接目标失败：%w", err)
		}
		targetInfo, statErr := targetFile.Stat()
		_ = targetFile.Close()
		if statErr != nil {
			return cleanupOutcomeMarkFailed, fmt.Errorf("读取源文件符号链接目标信息失败：%w", statErr)
		}
		if !targetInfo.Mode().IsRegular() {
			return cleanupOutcomeMarkFailed, errors.New("源文件符号链接目标不是普通文件，拒绝删除")
		}
		if err := verifyCleanupFingerprint(task, targetInfo); err != nil {
			return cleanupOutcomeMarkFailed, err
		}
		recheckInfo, lerr := root.Lstat(rel)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				return cleanupOutcomeMarkCompleted, nil
			}
			return cleanupOutcomeMarkFailed, fmt.Errorf("复核源文件符号链接失败：%w", lerr)
		}
		if recheckInfo.Mode()&os.ModeSymlink == 0 {
			return cleanupOutcomeMarkFailed, errors.New("源文件符号链接在校验期间发生替换，拒绝删除")
		}
	default:
		return cleanupOutcomeMarkFailed, errors.New("目标不是普通文件或受管符号链接，拒绝删除")
	}

	if err := removeSourceFileInRoot(root, rel); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return cleanupOutcomeMarkPending, fmt.Errorf("删除源文件失败：%w", err)
		}
		return cleanupOutcomeMarkCompleted, nil
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof(
			"[目录上传] 已删除源文件：upload_task_id=%d rule_id=%d path=%s result=%s remote_file_id=%s",
			task.ID,
			rule.ID,
			task.LocalFullPath,
			task.UploadResult,
			task.RemoteFileId,
		)
	}
	return cleanupOutcomeMarkCompleted, nil
}

func verifyCleanupFingerprint(task *models.DbUploadTask, info os.FileInfo) error {
	if task == nil {
		return errors.New("上传任务为空")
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

// CleanupCompletedStrmDependencies 分页补偿已完成 STRM 依赖对应的待清理源文件。
func CleanupCompletedStrmDependencies(batchSize int) (int, error) {
	if db.Db == nil || !db.Db.Migrator().HasTable(&models.DbUploadTask{}) {
		return 0, nil
	}
	if batchSize <= 0 {
		batchSize = 200
	}
	convergeOrphanPendingUploadCleanups()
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
		"id > ? AND source = ? AND status = ? AND "+models.UploadTaskPendingSourceCleanupPredicateSQL,
		lastID,
		models.UploadSourceDirectoryMonitor,
		models.UploadStatusCompleted,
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

// convergeOrphanPendingUploadCleanups 收敛永不可能再删源的孤儿 pending 状态（如 115 秒传跳过、已停用或关闭删源的规则），避免长期阻塞留存清理。
func convergeOrphanPendingUploadCleanups() {
	if db.Db == nil || !db.Db.Migrator().HasTable(&models.DbUploadTask{}) {
		return
	}
	_ = db.Db.Model(&models.DbUploadTask{}).
		Where("source = ? AND status = ? AND upload_result = ? AND "+models.UploadTaskPendingSourceCleanupPredicateSQL,
			models.UploadSourceDirectoryMonitor,
			models.UploadStatusCompleted,
			models.UploadResultSkippedAfterRapidWait,
		).
		Updates(map[string]any{
			"source_cleanup_status": models.UploadSourceCleanupStatusNone,
		}).Error
	if !db.Db.Migrator().HasTable(&models.DirectoryUploadRule{}) {
		return
	}
	_ = db.Db.Model(&models.DbUploadTask{}).
		Where("source = ? AND status = ? AND directory_upload_rule_id IS NOT NULL AND "+models.UploadTaskPendingSourceCleanupPredicateSQL,
			models.UploadSourceDirectoryMonitor,
			models.UploadStatusCompleted,
		).
		Where(`NOT EXISTS (
			SELECT 1 FROM directory_upload_rules AS dur
			WHERE dur.id = upload_tasks.directory_upload_rule_id
				AND dur.enabled = ?
				AND dur.delete_source_after_success = ?
		)`, true, true).
		Updates(map[string]any{
			"source_cleanup_status": models.UploadSourceCleanupStatusNone,
		}).Error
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

func isNonTerminalCleanupUploadStatus(status models.UploadStatus) bool {
	switch status {
	case models.UploadStatusPending,
		models.UploadStatusUploading,
		models.UploadStatusRemoteCompletedPendingFinalize,
		models.UploadStatusRemoteCompletedFinalizing:
		return true
	default:
		return false
	}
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

func hasParentTraversalSegment(path string) bool {
	for part := range strings.FieldsFuncSeq(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return true
		}
	}
	return false
}

func relativeCleanupPath(rootPath string, targetPath string) (string, error) {
	rootClean := filepath.Clean(rootPath)
	targetClean := filepath.Clean(targetPath)
	if runtime.GOOS == "windows" {
		lowRel, err := filepath.Rel(strings.ToLower(rootClean), strings.ToLower(targetClean))
		if err != nil {
			return "", err
		}
		if lowRel == "." || lowRel == ".." || strings.HasPrefix(lowRel, "..\\") || filepath.IsAbs(lowRel) {
			return lowRel, nil
		}
		if len(lowRel) <= len(targetClean) {
			candidate := targetClean[len(targetClean)-len(lowRel):]
			if strings.EqualFold(candidate, lowRel) {
				return candidate, nil
			}
		}
		return lowRel, nil
	}
	return filepath.Rel(rootClean, targetClean)
}

func relativeCleanupPathInRoot(absRoot, realRoot, targetPath string) (string, error) {
	if hasParentTraversalSegment(targetPath) {
		return "", errors.New("目标路径包含上级目录引用")
	}
	cleanTarget := filepath.Clean(targetPath)
	if !filepath.IsAbs(cleanTarget) {
		return "", errors.New("目标路径必须为绝对路径")
	}
	for _, base := range []string{absRoot, realRoot} {
		if base == "" {
			continue
		}
		rel, err := relativeCleanupPath(base, cleanTarget)
		if err != nil {
			continue
		}
		if rel != "" && rel != "." && filepath.IsLocal(rel) {
			return rel, nil
		}
	}
	return "", errors.New("目标路径不在监控根目录内")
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
	cleanRoot := filepath.Clean(rootPath)
	cleanDir := filepath.Clean(startDir)
	if isSameCleanupPath(cleanDir, cleanRoot) {
		return nil
	}
	absRoot, err := filepath.Abs(cleanRoot)
	if err != nil {
		return fmt.Errorf("解析监控根目录失败：%w", err)
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return fmt.Errorf("解析监控根目录真实路径失败：%w", err)
	}
	absDir, err := filepath.Abs(cleanDir)
	if err != nil {
		return fmt.Errorf("解析待清理目录失败：%w", err)
	}
	if isSameCleanupPath(absDir, absRoot) || isSameCleanupPath(absDir, realRoot) {
		return nil
	}
	relDir, err := relativeCleanupPathInRoot(absRoot, realRoot, absDir)
	if err != nil {
		return fmt.Errorf("源文件路径越界：%s", cleanDir)
	}
	root, err := os.OpenRoot(realRoot)
	if err != nil {
		return fmt.Errorf("打开监控根目录句柄失败：%w", err)
	}
	defer root.Close()
	_, err = removeEmptyParentsInRoot(root, relDir, cleanRoot, uploadTaskID, ruleID)
	return err
}

func removeEmptyParentsInRoot(root *os.Root, startDirRel string, monitorPathForLog string, uploadTaskID uint, ruleID uint) (permFailure bool, err error) {
	dirRel := filepath.Clean(startDirRel)
	for dirRel != "." && dirRel != "" && filepath.IsLocal(dirRel) {
		info, lerr := root.Lstat(dirRel)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				next := filepath.Dir(dirRel)
				if next == dirRel {
					return false, nil
				}
				dirRel = next
				continue
			}
			return false, fmt.Errorf("读取待清理目录失败：%w", lerr)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return true, fmt.Errorf("待清理目录不是受管真实目录，拒绝删除：%s", dirRel)
		}
		dirFile, oerr := root.Open(dirRel)
		if oerr != nil {
			if errors.Is(oerr, os.ErrNotExist) {
				next := filepath.Dir(dirRel)
				if next == dirRel {
					return false, nil
				}
				dirRel = next
				continue
			}
			return false, fmt.Errorf("打开待清理目录失败：%w", oerr)
		}
		entries, rerr := dirFile.ReadDir(1)
		_ = dirFile.Close()
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return false, fmt.Errorf("读取待清理目录失败：%w", rerr)
		}
		if len(entries) > 0 {
			return false, nil
		}
		if err := root.Remove(dirRel); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				next := filepath.Dir(dirRel)
				if next == dirRel {
					return false, nil
				}
				dirRel = next
				continue
			}
			return false, fmt.Errorf("删除空目录失败：%w", err)
		}
		if helpers.AppLogger != nil {
			helpers.AppLogger.Infof(
				"[目录上传] 已删除空目录：upload_task_id=%d rule_id=%d path=%s",
				uploadTaskID,
				ruleID,
				filepath.Join(monitorPathForLog, dirRel),
			)
		}
		next := filepath.Dir(dirRel)
		if next == dirRel {
			return false, nil
		}
		dirRel = next
	}
	return false, nil
}

func markCleanupCompleted(task *models.DbUploadTask) (bool, error) {
	if task == nil || db.Db == nil || task.ID == 0 {
		return false, nil
	}
	deletedAt := helpers.NowUnixMilli()
	res := db.Db.Model(&models.DbUploadTask{}).
		Where("id = ? AND source_cleanup_status = ?", task.ID, models.UploadSourceCleanupStatusPending).
		Updates(map[string]any{
			"source_cleanup_status": models.UploadSourceCleanupStatusCompleted,
			"source_cleanup_error":  "",
			"source_deleted_at":     deletedAt,
		})
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		return false, nil
	}
	task.SourceCleanupStatus = models.UploadSourceCleanupStatusCompleted
	task.SourceCleanupError = ""
	task.SourceDeletedAt = deletedAt
	models.PublishUploadTaskChanged(task, "source_cleanup_changed")
	return true, nil
}

func markCleanupNone(task *models.DbUploadTask) error {
	if task == nil || db.Db == nil || task.ID == 0 {
		return nil
	}
	res := db.Db.Model(&models.DbUploadTask{}).
		Where("id = ? AND source_cleanup_status = ?", task.ID, models.UploadSourceCleanupStatusPending).
		Updates(map[string]any{
			"source_cleanup_status": models.UploadSourceCleanupStatusNone,
			"source_cleanup_error":  "",
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected > 0 {
		task.SourceCleanupStatus = models.UploadSourceCleanupStatusNone
		task.SourceCleanupError = ""
		models.PublishUploadTaskChanged(task, "source_cleanup_changed")
	}
	return nil
}

func markCleanupFailed(task *models.DbUploadTask, err error) error {
	if task == nil || err == nil {
		return err
	}
	if db.Db != nil && task.ID > 0 {
		res := db.Db.Model(&models.DbUploadTask{}).
			Where("id = ? AND source_cleanup_status = ?", task.ID, models.UploadSourceCleanupStatusPending).
			Updates(map[string]any{
				"source_cleanup_status": models.UploadSourceCleanupStatusFailed,
				"source_cleanup_error":  err.Error(),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 {
			task.SourceCleanupStatus = models.UploadSourceCleanupStatusFailed
			task.SourceCleanupError = err.Error()
			models.PublishUploadTaskChanged(task, "source_cleanup_changed")
		}
	}
	return err
}

// markCleanupPending 记录可重试的清理错误，使启动和周期补偿可以再次尝试。
func markCleanupPending(task *models.DbUploadTask, err error) error {
	if task == nil || err == nil {
		return err
	}
	if db.Db != nil && task.ID > 0 {
		res := db.Db.Model(&models.DbUploadTask{}).
			Where("id = ? AND source_cleanup_status = ?", task.ID, models.UploadSourceCleanupStatusPending).
			Updates(map[string]any{
				"source_cleanup_status": models.UploadSourceCleanupStatusPending,
				"source_cleanup_error":  err.Error(),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 {
			task.SourceCleanupStatus = models.UploadSourceCleanupStatusPending
			task.SourceCleanupError = err.Error()
			models.PublishUploadTaskChanged(task, "source_cleanup_changed")
		}
	}
	return err
}
