package directoryupload

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
	"qmediasync/internal/transfer"
)

func TestCleanupSourceAfterStrmSuccessConcurrentTriggersConverge(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("保存目录上传规则失败: %v", err)
	}
	uploadTask := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
	createCleanupStrmTask(t, uploadTask.ID, models.StrmGenerationStatusCompleted)

	oldRemove := removeSourceFileInRoot
	var entered atomic.Int32
	firstEntered := make(chan struct{})
	release := make(chan struct{})
	removeSourceFileInRoot = func(root *os.Root, relPath string) error {
		if entered.Add(1) == 1 {
			close(firstEntered)
			<-release
		}
		return root.Remove(relPath)
	}
	t.Cleanup(func() { removeSourceFileInRoot = oldRemove })

	errorsCh := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			errorsCh <- CleanupSourceAfterStrmSuccess(uploadTask.ID)
		})
	}
	<-firstEntered
	// 等待第二个触发者排队在同任务串行锁上，确保在首个删除完成前不会重复进入删盘。
	deadline := time.Now().Add(2 * time.Second)
	for {
		uploadTaskCleanupLocksMu.Lock()
		entry := uploadTaskCleanupLocks[uploadTask.ID]
		queued := entry != nil && entry.refs >= 2
		uploadTaskCleanupLocksMu.Unlock()
		if queued {
			break
		}
		if time.Now().After(deadline) {
			close(release)
			wg.Wait()
			t.Fatal("等待并发清理在单任务锁上排队超时")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := entered.Load(); got != 1 {
		close(release)
		wg.Wait()
		t.Fatalf("同任务并发清理提前重入删盘，remove 调用次数 = %d，期望 1", got)
	}
	close(release)
	wg.Wait()
	close(errorsCh)
	for err := range errorsCh {
		if err != nil {
			t.Fatalf("并发清理失败: %v", err)
		}
	}
	if got := entered.Load(); got != 1 {
		t.Fatalf("同任务并发清理后 remove 调用次数 = %d，期望 1", got)
	}
	assertUploadTaskCleanupLocksEmpty(t)
	assertPathMissing(t, filePath)
	var updated models.DbUploadTask
	if err := db.Db.First(&updated, uploadTask.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if updated.SourceCleanupStatus != models.UploadSourceCleanupStatusCompleted {
		t.Fatalf("并发清理后状态 = %s，期望 completed", updated.SourceCleanupStatus)
	}
}

func TestCleanupCompletedStrmDependenciesRetriesTransientDeleteFailure(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("保存目录上传规则失败: %v", err)
	}
	uploadTask := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
	createCleanupStrmTask(t, uploadTask.ID, models.StrmGenerationStatusCompleted)

	oldRemove := removeSourceFileInRoot
	removeSourceFileInRoot = func(*os.Root, string) error { return os.ErrPermission }
	t.Cleanup(func() { removeSourceFileInRoot = oldRemove })
	if _, err := CleanupCompletedStrmDependencies(100); err == nil {
		t.Fatal("首次临时删除失败应返回错误")
	}

	var afterFailure models.DbUploadTask
	if err := db.Db.First(&afterFailure, uploadTask.ID).Error; err != nil {
		t.Fatalf("读取首次清理后的上传任务失败: %v", err)
	}
	if afterFailure.SourceCleanupStatus != models.UploadSourceCleanupStatusPending {
		t.Fatalf("临时删除失败后状态 = %s，期望 pending 以便补偿重试", afterFailure.SourceCleanupStatus)
	}

	removeSourceFileInRoot = oldRemove
	cleaned, err := CleanupCompletedStrmDependencies(100)
	if err != nil {
		t.Fatalf("补偿重试失败: %v", err)
	}
	if cleaned != 1 {
		t.Fatalf("补偿重试清理数量 = %d，期望 1", cleaned)
	}
	assertPathMissing(t, filePath)
}

func TestCleanupSourceAfterStrmSuccessDeletesFileAndEmptyParents(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	logBuf := setDirectoryUploadTestLogger(t)
	monitorPath := t.TempDir()
	nested := filepath.Join(monitorPath, "show", "Season 01")
	if err := ensureDir(nested); err != nil {
		t.Fatalf("创建测试目录失败: %v", err)
	}
	filePath := filepath.Join(nested, "episode.mkv")
	writeFileWithMtime(t, filePath, []byte("episode"), time.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("保存目录上传规则失败: %v", err)
	}
	task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
	createCleanupStrmTask(t, task.ID, models.StrmGenerationStatusCompleted)

	if err := CleanupSourceAfterStrmSuccess(task.ID); err != nil {
		t.Fatalf("源文件清理失败: %v", err)
	}
	assertPathMissing(t, filePath)
	assertPathMissing(t, nested)
	assertPathMissing(t, filepath.Join(monitorPath, "show"))
	assertPathExists(t, monitorPath)

	var got models.DbUploadTask
	if err := db.Db.First(&got, task.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if got.SourceCleanupStatus != models.UploadSourceCleanupStatusCompleted || got.SourceDeletedAt == 0 || got.SourceCleanupError != "" {
		t.Fatalf("清理状态 = %+v，期望 completed", got)
	}
	logOutput := logBuf.String()
	for _, want := range []string{
		"[目录上传] 已删除源文件",
		"upload_task_id=",
		"rule_id=",
		"path=" + filePath,
		"result=multipart_uploaded",
		"remote_file_id=remote-file",
		"[目录上传] 已删除空目录",
		"path=" + nested,
		"path=" + filepath.Join(monitorPath, "show"),
	} {
		if !strings.Contains(logOutput, want) {
			t.Fatalf("日志缺少 %q，实际日志：%s", want, logOutput)
		}
	}
}

func TestCleanupSourceAfterStrmSuccessUsesQueuedRuleWhenDisabledChildOverlaps(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	parent := t.TempDir()
	child := filepath.Join(parent, "child")
	if err := ensureDir(child); err != nil {
		t.Fatalf("创建子目录失败: %v", err)
	}
	filePath := filepath.Join(child, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
	syncPath, parentRule := createDirectoryUploadRuleForTest(t, parent)
	parentRule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(parentRule).Error; err != nil {
		t.Fatalf("保存父级目录上传规则失败: %v", err)
	}
	childRule := &models.DirectoryUploadRule{
		SyncPathId:               models.UintPtr(syncPath.ID),
		AccountId:                parentRule.AccountId,
		Enabled:                  false,
		MonitorPath:              child,
		RemoteRootPath:           "/remote/child",
		RemoteRootId:             "remote-child",
		Recursive:                true,
		WatchMode:                models.DirectoryUploadWatchModeAuto,
		ProcessedCacheTTLSeconds: 600,
		DeleteSourceAfterSuccess: false,
	}
	if err := db.Db.Create(childRule).Error; err != nil {
		t.Fatalf("创建停用子规则失败: %v", err)
	}
	childRule.Enabled = false
	if err := db.Db.Save(childRule).Error; err != nil {
		t.Fatalf("停用子规则失败: %v", err)
	}
	task := createCleanupUploadTask(t, parentRule, filePath, models.UploadResultMultipartUploaded)
	if err := db.Db.Create(&models.DirectoryUploadProcessedFile{
		RuleId:            parentRule.ID,
		SyncPathId:        syncPath.ID,
		AccountId:         parentRule.AccountId,
		ScopeHash:         models.BuildDirectoryUploadScopeHash(parentRule),
		SourceKey:         models.BuildDirectoryUploadSourceKey(models.BuildDirectoryUploadScopeHash(parentRule), task.RelativePath),
		RelativePath:      task.RelativePath,
		LocalFullPath:     filePath,
		SourceFingerprint: task.SourceFingerprint,
		FileSize:          task.FileSize,
		LocalMtimeNs:      task.LocalMtimeNs,
		Result:            models.DirectoryUploadProcessedResultUploadedPendingStrm,
		UploadTaskId:      task.ID,
		ProcessedAt:       time.Now().UTC().UnixMilli(),
		LastSeenAt:        time.Now().UTC().UnixMilli(),
	}).Error; err != nil {
		t.Fatalf("创建目录监控处理记录失败: %v", err)
	}
	createCleanupStrmTask(t, task.ID, models.StrmGenerationStatusCompleted)

	if err := CleanupSourceAfterStrmSuccess(task.ID); err != nil {
		t.Fatalf("源文件清理失败: %v", err)
	}
	assertPathMissing(t, filePath)
	assertPathMissing(t, child)
	assertPathExists(t, parent)
}

func TestCleanupCompletedStrmDependenciesCompensatesMissedImmediateEvent(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
	syncPath, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("保存目录上传规则失败: %v", err)
	}
	uploadTask := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
	strmTask := &models.StrmGenerationTask{
		Source:       models.StrmGenerationSourceUploadCompleted,
		TaskType:     models.StrmGenerationTaskTypeFile,
		UploadTaskId: uploadTask.ID,
		SyncPathId:   syncPath.ID,
		Status:       models.StrmGenerationStatusCompleted,
	}
	if err := db.Db.Create(strmTask).Error; err != nil {
		t.Fatalf("创建已完成 STRM 任务失败: %v", err)
	}
	if err := db.Db.Create(&models.DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        syncPath.ID,
		AccountId:         rule.AccountId,
		SourceKey:         "dependency-compensation-source",
		LocalFullPath:     filePath,
		SourceFingerprint: uploadTask.SourceFingerprint,
		Result:            models.DirectoryUploadProcessedResultUploaded,
		UploadTaskId:      uploadTask.ID,
		ProcessedAt:       time.Now().UTC().UnixMilli(),
		LastSeenAt:        time.Now().UTC().UnixMilli(),
	}).Error; err != nil {
		t.Fatalf("创建 processed 依赖失败: %v", err)
	}

	cleaned, err := CleanupCompletedStrmDependencies(100)
	if err != nil {
		t.Fatalf("执行 STRM 清理补偿失败: %v", err)
	}
	if cleaned != 1 {
		t.Fatalf("补偿清理数量 = %d，期望 1", cleaned)
	}
	assertPathMissing(t, filePath)
}

func TestCleanupCompletedStrmDependenciesDoesNotCountSkippedCleanup(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
	syncPath, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	uploadTask := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
	strmTask := &models.StrmGenerationTask{
		Source:       models.StrmGenerationSourceUploadCompleted,
		TaskType:     models.StrmGenerationTaskTypeFile,
		UploadTaskId: uploadTask.ID,
		SyncPathId:   syncPath.ID,
		Status:       models.StrmGenerationStatusCompleted,
	}
	if err := db.Db.Create(strmTask).Error; err != nil {
		t.Fatalf("创建已完成 STRM 任务失败: %v", err)
	}
	if err := db.Db.Create(&models.DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        syncPath.ID,
		AccountId:         rule.AccountId,
		SourceKey:         "skipped-cleanup-source",
		LocalFullPath:     filePath,
		SourceFingerprint: uploadTask.SourceFingerprint,
		Result:            models.DirectoryUploadProcessedResultUploaded,
		UploadTaskId:      uploadTask.ID,
		ProcessedAt:       time.Now().UTC().UnixMilli(),
		LastSeenAt:        time.Now().UTC().UnixMilli(),
	}).Error; err != nil {
		t.Fatalf("创建 processed 依赖失败: %v", err)
	}

	cleaned, err := CleanupCompletedStrmDependencies(100)
	if err != nil {
		t.Fatalf("执行 STRM 清理补偿失败: %v", err)
	}
	if cleaned != 0 {
		t.Fatalf("跳过源文件清理时统计数量 = %d，期望 0", cleaned)
	}
	assertPathExists(t, filePath)
}

func TestFindCompletedStrmDependencyUploadTasksExcludesUnrelatedPendingCleanup(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	completedFilePath := filepath.Join(monitorPath, "completed.mkv")
	writeFileWithMtime(t, completedFilePath, []byte("completed"), time.Now())
	completedUpload := createCleanupUploadTask(t, rule, completedFilePath, models.UploadResultMultipartUploaded)
	createCleanupStrmTask(t, completedUpload.ID, models.StrmGenerationStatusCompleted)
	var completedStrm models.StrmGenerationTask
	if err := db.Db.Where("upload_task_id = ?", completedUpload.ID).First(&completedStrm).Error; err != nil {
		t.Fatalf("读取 completed STRM 任务失败: %v", err)
	}
	if err := db.Db.Create(&models.DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        rule.SyncPathIDValue(),
		AccountId:         rule.AccountId,
		SourceKey:         "completed-strm-candidate",
		LocalFullPath:     completedFilePath,
		SourceFingerprint: completedUpload.SourceFingerprint,
		Result:            models.DirectoryUploadProcessedResultUploaded,
		UploadTaskId:      completedUpload.ID,
		ProcessedAt:       time.Now().UTC().UnixMilli(),
		LastSeenAt:        time.Now().UTC().UnixMilli(),
	}).Error; err != nil {
		t.Fatalf("创建 completed STRM 依赖失败: %v", err)
	}

	unrelatedFilePath := filepath.Join(monitorPath, "unrelated.mkv")
	writeFileWithMtime(t, unrelatedFilePath, []byte("unrelated"), time.Now())
	unrelatedUpload := createCleanupUploadTask(t, rule, unrelatedFilePath, models.UploadResultMultipartUploaded)

	tasks, err := findCompletedStrmDependencyUploadTasks(0, 100)
	if err != nil {
		t.Fatalf("查询 STRM 清理候选失败: %v", err)
	}
	if len(tasks) != 1 || tasks[0].ID != completedUpload.ID {
		t.Fatalf("STRM 清理候选 = %+v，期望仅包含 upload_task_id=%d，且不包含 %d", tasks, completedUpload.ID, unrelatedUpload.ID)
	}
}

func TestCleanupSourceAfterStrmSuccessKeepsSourceWhenDisabledOrStrmFailed(t *testing.T) {
	tests := []struct {
		name       string
		deleteFlag bool
		strmStatus models.StrmGenerationStatus
	}{
		{name: "删除开关关闭", deleteFlag: false, strmStatus: models.StrmGenerationStatusCompleted},
		{name: "STRM 未完成", deleteFlag: true, strmStatus: models.StrmGenerationStatusFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			monitorPath := t.TempDir()
			filePath := filepath.Join(monitorPath, "movie.mkv")
			writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			rule.DeleteSourceAfterSuccess = tt.deleteFlag
			if err := db.Db.Save(rule).Error; err != nil {
				t.Fatalf("保存目录上传规则失败: %v", err)
			}
			task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
			createCleanupStrmTask(t, task.ID, tt.strmStatus)

			if err := CleanupSourceAfterStrmSuccess(task.ID); err != nil {
				t.Fatalf("源文件清理返回错误: %v", err)
			}
			assertPathExists(t, filePath)
		})
	}
}

func TestCleanupSourceAfterStrmSuccessUsesTaskCleanupIntent(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.DeleteSourceAfterSuccess = false
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("保存目录上传规则失败: %v", err)
	}
	task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
	task.SourceCleanupStatus = models.UploadSourceCleanupStatusNone
	if err := db.Db.Save(task).Error; err != nil {
		t.Fatalf("保存任务清理意图失败: %v", err)
	}
	createCleanupStrmTask(t, task.ID, models.StrmGenerationStatusCompleted)
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("更新目录上传规则失败: %v", err)
	}

	if err := CleanupSourceAfterStrmSuccess(task.ID); err != nil {
		t.Fatalf("源文件清理返回错误: %v", err)
	}
	assertPathExists(t, filePath)

	var got models.DbUploadTask
	if err := db.Db.First(&got, task.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if got.SourceCleanupStatus != models.UploadSourceCleanupStatusNone || got.SourceDeletedAt != 0 {
		t.Fatalf("清理状态 = %+v，期望保持 none 且不删除", got)
	}
}

func TestCleanupSourceAfterStrmSuccessRequiresSafeUploadResult(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("保存目录上传规则失败: %v", err)
	}
	task := createCleanupUploadTask(t, rule, filePath, models.UploadResultSkippedAfterRapidWait)
	createCleanupStrmTask(t, task.ID, models.StrmGenerationStatusCompleted)

	if err := CleanupSourceAfterStrmSuccess(task.ID); err != nil {
		t.Fatalf("源文件清理返回错误: %v", err)
	}
	assertPathExists(t, filePath)
}

func TestCleanupSourceAfterStrmSuccessKeepsReplacedSourceFile(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	originalMtime := time.Unix(1000, 0)
	writeFileWithMtime(t, filePath, []byte("movie"), originalMtime)
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("保存目录上传规则失败: %v", err)
	}
	task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
	createCleanupUploadSession(t, task.ID, filePath)
	createCleanupStrmTask(t, task.ID, models.StrmGenerationStatusCompleted)
	replacedMtime := originalMtime.Add(time.Hour)
	writeFileWithMtime(t, filePath, []byte("new movie content"), replacedMtime)

	if err := CleanupSourceAfterStrmSuccess(task.ID); err == nil {
		t.Fatal("源文件已被替换时应返回错误")
	}
	assertPathExists(t, filePath)

	var got models.DbUploadTask
	if err := db.Db.First(&got, task.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if got.SourceCleanupStatus != models.UploadSourceCleanupStatusFailed || got.SourceCleanupError == "" {
		t.Fatalf("清理状态 = %+v，期望 failed 并记录错误", got)
	}
}

func TestCleanupSourceAfterStrmSuccessUsesSourceFingerprint(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	originalMtime := time.Unix(1000, 100)
	writeFileWithMtime(t, filePath, []byte("movie"), originalMtime)
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("保存目录上传规则失败: %v", err)
	}
	task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
	createCleanupStrmTask(t, task.ID, models.StrmGenerationStatusCompleted)
	replacedMtime := time.Unix(1000, 200)
	writeFileWithMtime(t, filePath, []byte("movie"), replacedMtime)

	if err := CleanupSourceAfterStrmSuccess(task.ID); err == nil {
		t.Fatal("同秒同大小但 fingerprint 不同的源文件不应被删除")
	}
	assertPathExists(t, filePath)

	var got models.DbUploadTask
	if err := db.Db.First(&got, task.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if got.SourceCleanupStatus != models.UploadSourceCleanupStatusFailed || got.SourceCleanupError == "" {
		t.Fatalf("清理状态 = %+v，期望 failed 并记录 fingerprint 错误", got)
	}
}

func TestCleanupSourceAfterStrmSuccessRequiresSourceFingerprint(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("保存目录上传规则失败: %v", err)
	}
	task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
	task.SourceFingerprint = ""
	if err := db.Db.Save(task).Error; err != nil {
		t.Fatalf("清空任务 fingerprint 失败: %v", err)
	}
	createCleanupStrmTask(t, task.ID, models.StrmGenerationStatusCompleted)

	if err := CleanupSourceAfterStrmSuccess(task.ID); err == nil {
		t.Fatal("缺少 source_fingerprint 时应拒绝删除源文件")
	}
	assertPathExists(t, filePath)
}

func TestCleanupSourceAfterStrmSuccessKeepsSourceWhenUploadFailed(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("保存目录上传规则失败: %v", err)
	}
	task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
	task.Status = models.UploadStatusFailed
	if err := db.Db.Save(task).Error; err != nil {
		t.Fatalf("保存上传失败状态失败: %v", err)
	}
	createCleanupStrmTask(t, task.ID, models.StrmGenerationStatusCompleted)

	if err := CleanupSourceAfterStrmSuccess(task.ID); err != nil {
		t.Fatalf("源文件清理返回错误: %v", err)
	}
	assertPathExists(t, filePath)
}

func TestCleanupSourceAfterStrmSuccessStopsAtNonEmptyParent(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	nested := filepath.Join(monitorPath, "show", "Season 01")
	if err := ensureDir(nested); err != nil {
		t.Fatalf("创建测试目录失败: %v", err)
	}
	filePath := filepath.Join(nested, "episode.mkv")
	siblingPath := filepath.Join(monitorPath, "show", "poster.jpg")
	writeFileWithMtime(t, filePath, []byte("episode"), time.Now())
	writeFileWithMtime(t, siblingPath, []byte("poster"), time.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("保存目录上传规则失败: %v", err)
	}
	task := createCleanupUploadTask(t, rule, filePath, models.UploadResultRapidUpload)
	createCleanupStrmTask(t, task.ID, models.StrmGenerationStatusCompleted)

	if err := CleanupSourceAfterStrmSuccess(task.ID); err != nil {
		t.Fatalf("源文件清理失败: %v", err)
	}
	assertPathMissing(t, filePath)
	assertPathMissing(t, nested)
	assertPathExists(t, filepath.Join(monitorPath, "show"))
	assertPathExists(t, siblingPath)
}

func TestCleanupSourceAfterStrmSuccessRecordsPathBoundaryError(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	outsidePath := filepath.Join(t.TempDir(), "movie.mkv")
	writeFileWithMtime(t, outsidePath, []byte("movie"), time.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatalf("保存目录上传规则失败: %v", err)
	}
	task := createCleanupUploadTask(t, rule, outsidePath, models.UploadResultMultipartUploaded)
	createCleanupStrmTask(t, task.ID, models.StrmGenerationStatusCompleted)

	if err := CleanupSourceAfterStrmSuccess(task.ID); err == nil {
		t.Fatal("源文件越界时应返回错误")
	}
	assertPathExists(t, outsidePath)

	var got models.DbUploadTask
	if err := db.Db.First(&got, task.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if got.SourceCleanupStatus != models.UploadSourceCleanupStatusFailed || got.SourceCleanupError == "" {
		t.Fatalf("清理状态 = %+v，期望 failed 并记录错误", got)
	}
}

func createCleanupUploadTask(t *testing.T, rule *models.DirectoryUploadRule, filePath string, result models.UploadResult) *models.DbUploadTask {
	t.Helper()
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("读取测试文件信息失败: %v", err)
	}
	task := &models.DbUploadTask{
		Source:              models.UploadSourceDirectoryMonitor,
		AccountId:           rule.AccountId,
		SyncPathId:          rule.SyncPathIDValue(),
		SourceType:          models.SourceType115,
		LocalFullPath:       filePath,
		RelativePath:        mustRel(t, rule.MonitorPath, filePath),
		RemoteFullPath:      "/remote/" + filepath.Base(filePath),
		RemotePathId:        rule.RemoteRootId,
		FileName:            filepath.Base(filePath),
		Status:              models.UploadStatusCompleted,
		FileSize:            info.Size(),
		LocalMtime:          info.ModTime().UTC().UnixMilli(),
		LocalMtimeNs:        info.ModTime().UnixNano(),
		SourceFingerprint:   models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano()),
		UploadResult:        result,
		RemoteFileId:        "remote-file",
		RemotePickCode:      "pick-code",
		SourceCleanupStatus: models.UploadSourceCleanupStatusPending,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	return task
}

func createCleanupUploadSession(t *testing.T, uploadTaskID uint, filePath string) {
	t.Helper()
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("读取测试文件信息失败: %v", err)
	}
	if err := db.Db.Create(&models.UploadSession{
		UploadTaskId:  uploadTaskID,
		LocalFullPath: filePath,
		FileSize:      info.Size(),
		LocalMtime:    info.ModTime().UTC().UnixMilli(),
		Status:        models.UploadSessionStatusCompleted,
	}).Error; err != nil {
		t.Fatalf("创建上传会话失败: %v", err)
	}
}

func createCleanupStrmTask(t *testing.T, uploadTaskID uint, status models.StrmGenerationStatus) {
	t.Helper()
	if err := db.Db.Create(&models.StrmGenerationTask{
		Source:       models.StrmGenerationSourceUploadCompleted,
		TaskType:     models.StrmGenerationTaskTypeFile,
		UploadTaskId: uploadTaskID,
		SyncPathId:   1,
		Status:       status,
	}).Error; err != nil {
		t.Fatalf("创建 STRM 任务失败: %v", err)
	}
}

func TestRemoveEmptyParentsHandlesCaseInsensitiveRoot(t *testing.T) {
	monitorPath := t.TempDir()
	nested := filepath.Join(monitorPath, "Drama", "Season 01")
	if err := ensureDir(nested); err != nil {
		t.Fatalf("创建测试目录失败: %v", err)
	}

	rootForCheck := monitorPath
	if runtime.GOOS == "windows" {
		if strings.ToLower(monitorPath) == monitorPath {
			rootForCheck = strings.ToUpper(monitorPath)
		} else {
			rootForCheck = strings.ToLower(monitorPath)
		}
	}

	if err := removeEmptyParents(nested, rootForCheck, 1, 1); err != nil {
		t.Fatalf("removeEmptyParents 失败: %v", err)
	}
	assertPathMissing(t, nested)
	assertPathMissing(t, filepath.Join(monitorPath, "Drama"))
	assertPathExists(t, monitorPath)

	if err := removeEmptyParents(monitorPath, rootForCheck, 1, 1); err != nil {
		t.Fatalf("直接从根目录调用 removeEmptyParents 应返回 nil，实际: %v", err)
	}
}

func TestCleanupAllowsPathBasedLocatorForBaiduAndOpenList(t *testing.T) {
	for _, sourceType := range []models.SourceType{models.SourceTypeBaiduPan, models.SourceTypeOpenList} {
		t.Run(string(sourceType)+"_pure_upload_and_strm", func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			account := &models.Account{Name: string(sourceType) + "-cleanup", SourceType: sourceType}
			if err := db.Db.Create(account).Error; err != nil {
				t.Fatal(err)
			}
			monitorPath := t.TempDir()
			filePath := filepath.Join(monitorPath, "Season 01", "ep01.mkv")
			if err := ensureDir(filepath.Dir(filePath)); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filePath, []byte("path-based-video"), 0o600); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(filePath)
			if err != nil {
				t.Fatal(err)
			}
			rule := &models.DirectoryUploadRule{
				AccountId:                account.ID,
				SourceType:               sourceType,
				Enabled:                  true,
				MonitorPath:              monitorPath,
				RemoteRootPath:           "/remote",
				Recursive:                true,
				StrmEnabled:              false,
				DeleteSourceAfterSuccess: true,
			}
			if err := models.CreateDirectoryUploadRule(rule); err != nil {
				t.Fatal(err)
			}
			task := &models.DbUploadTask{
				Source:                models.UploadSourceDirectoryMonitor,
				AccountId:             account.ID,
				DirectoryUploadRuleId: models.UintPtr(rule.ID),
				SourceType:            sourceType,
				LocalFullPath:         filePath,
				RemoteFullPath:        "/remote/Season 01/ep01.mkv",
				FileName:              "ep01.mkv",
				FileSize:              info.Size(),
				SourceFingerprint:     models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano()),
				Status:                models.UploadStatusCompleted,
				UploadResult:          models.UploadResultMultipartUploaded,
				SourceCleanupStatus:   models.UploadSourceCleanupStatusPending,
			}
			if err := db.Db.Create(task).Error; err != nil {
				t.Fatal(err)
			}

			if err := CleanupSourceAfterPureUploadSuccess(task.ID); err != nil {
				t.Fatalf("路径型来源纯上传清理失败: %v", err)
			}
			assertPathMissing(t, filePath)
			assertPathExists(t, monitorPath)
			var reloaded models.DbUploadTask
			if err := db.Db.First(&reloaded, task.ID).Error; err != nil {
				t.Fatalf("重读上传任务失败: %v", err)
			}
			if reloaded.SourceCleanupStatus != models.UploadSourceCleanupStatusCompleted || reloaded.Status != models.UploadStatusCompleted {
				t.Fatalf("清理状态 = %s / task_status=%d，期望 completed", reloaded.SourceCleanupStatus, reloaded.Status)
			}
		})
	}

	t.Run("missing_remote_path_and_115_without_id_rejected", func(t *testing.T) {
		if hasSafeCleanupRemoteLocator(&models.DbUploadTask{
			SourceType:   models.SourceTypeOpenList,
			UploadResult: models.UploadResultMultipartUploaded,
		}) {
			t.Fatal("OpenList 缺少 RemoteFullPath 且缺少 RemoteFileId 时不应允许清理")
		}
		if hasSafeCleanupRemoteLocator(&models.DbUploadTask{
			SourceType:     models.SourceType115,
			UploadResult:   models.UploadResultMultipartUploaded,
			RemoteFullPath: "/remote/only-path.mkv",
		}) {
			t.Fatal("115 缺少 RemoteFileId 与 RemotePickCode 时不应允许清理")
		}
	})
}

func TestCleanupRejectsFinalizingStatusAndOnlyCleansCompletedTasks(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("pure-upload-video"), time.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.StrmEnabled = false
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatal(err)
	}
	task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
	task.DirectoryUploadRuleId = models.UintPtr(rule.ID)
	task.Status = models.UploadStatusRemoteCompletedFinalizing
	if err := db.Db.Save(task).Error; err != nil {
		t.Fatal(err)
	}

	if err := CleanupSourceAfterPureUploadSuccess(task.ID); err != nil {
		t.Fatalf("非 completed 状态调用清理不应报错：%v", err)
	}
	assertPathExists(t, filePath)
	var afterFinalizing models.DbUploadTask
	if err := db.Db.First(&afterFinalizing, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if afterFinalizing.SourceCleanupStatus != models.UploadSourceCleanupStatusPending {
		t.Fatalf("非终态上传任务不应把 source_cleanup_status 抹为 none，实际=%s", afterFinalizing.SourceCleanupStatus)
	}
}

func TestCleanupPreservesPendingWhileUploadTaskNonTerminal(t *testing.T) {
	nonTerminalStatuses := []models.UploadStatus{
		models.UploadStatusPending,
		models.UploadStatusUploading,
		models.UploadStatusRemoteCompletedPendingFinalize,
		models.UploadStatusRemoteCompletedFinalizing,
	}
	for _, st := range nonTerminalStatuses {
		t.Run("non_terminal_"+st.String(), func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			monitorPath := t.TempDir()
			filePath := filepath.Join(monitorPath, "movie.mkv")
			writeFileWithMtime(t, filePath, []byte("fast-strm-race"), time.Now())
			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			rule.StrmEnabled = true
			rule.DeleteSourceAfterSuccess = true
			if err := db.Db.Save(rule).Error; err != nil {
				t.Fatal(err)
			}
			task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
			task.DirectoryUploadRuleId = models.UintPtr(rule.ID)
			task.Status = st
			if err := db.Db.Save(task).Error; err != nil {
				t.Fatal(err)
			}
			createCleanupStrmTask(t, task.ID, models.StrmGenerationStatusCompleted)

			if err := CleanupSourceAfterStrmSuccess(task.ID); err != nil {
				t.Fatalf("非终态上传任务调用清理不应报错：%v", err)
			}
			assertPathExists(t, filePath)
			var mid models.DbUploadTask
			if err := db.Db.First(&mid, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if mid.SourceCleanupStatus != models.UploadSourceCleanupStatusPending {
				t.Fatalf("非终态(%s)被 fast STRM 触发后 source_cleanup_status = %s，期望保留 pending", st.String(), mid.SourceCleanupStatus)
			}

			// 上传任务随后落库 completed，二次清理必须成功删除源文件。
			if err := db.Db.Model(&models.DbUploadTask{}).Where("id = ?", task.ID).Update("status", models.UploadStatusCompleted).Error; err != nil {
				t.Fatal(err)
			}
			if err := CleanupSourceAfterStrmSuccess(task.ID); err != nil {
				t.Fatalf("上传完成后再次触发清理失败：%v", err)
			}
			assertPathMissing(t, filePath)
			var done models.DbUploadTask
			if err := db.Db.First(&done, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if done.SourceCleanupStatus != models.UploadSourceCleanupStatusCompleted {
				t.Fatalf("上传完成后清理状态 = %s，期望 completed", done.SourceCleanupStatus)
			}
		})
	}

	terminalUnsafeCases := []struct {
		name   string
		mutate func(*models.DbUploadTask)
	}{
		{
			name:   "terminal_failed",
			mutate: func(task *models.DbUploadTask) { task.Status = models.UploadStatusFailed },
		},
		{
			name:   "terminal_cancelled",
			mutate: func(task *models.DbUploadTask) { task.Status = models.UploadStatusCancelled },
		},
		{
			name: "completed_missing_locator",
			mutate: func(task *models.DbUploadTask) {
				task.Status = models.UploadStatusCompleted
				task.RemoteFileId = ""
				task.RemotePickCode = ""
			},
		},
	}
	for _, tc := range terminalUnsafeCases {
		t.Run(tc.name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			monitorPath := t.TempDir()
			filePath := filepath.Join(monitorPath, "movie.mkv")
			writeFileWithMtime(t, filePath, []byte("terminal-unsafe"), time.Now())
			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			rule.StrmEnabled = true
			rule.DeleteSourceAfterSuccess = true
			if err := db.Db.Save(rule).Error; err != nil {
				t.Fatal(err)
			}
			task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
			task.DirectoryUploadRuleId = models.UintPtr(rule.ID)
			tc.mutate(task)
			if err := db.Db.Save(task).Error; err != nil {
				t.Fatal(err)
			}
			createCleanupStrmTask(t, task.ID, models.StrmGenerationStatusCompleted)

			if err := CleanupSourceAfterStrmSuccess(task.ID); err != nil {
				t.Fatalf("终态不安全任务清理不应报错：%v", err)
			}
			assertPathExists(t, filePath)
			var reloaded models.DbUploadTask
			if err := db.Db.First(&reloaded, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if reloaded.SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
				t.Fatalf("终态不安全任务清理状态 = %s，期望 none", reloaded.SourceCleanupStatus)
			}
		})
	}
}

func TestCleanupBoundaryMutationCancelsPendingAndNeverDeletesFailedStrmSource(t *testing.T) {
	for _, strmStatus := range []models.StrmGenerationStatus{
		models.StrmGenerationStatusFailed,
		models.StrmGenerationStatusSkipped,
		models.StrmGenerationStatusCancelled,
	} {
		t.Run("toggle_strm_enabled_false_preserves_"+string(strmStatus)+"_source", func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			account := &models.Account{BaseModel: models.BaseModel{ID: 1}, Name: "115-acc", SourceType: models.SourceType115}
			if err := db.Db.Create(account).Error; err != nil {
				t.Fatal(err)
			}
			monitorPath := t.TempDir()
			filePath := filepath.Join(monitorPath, "A.mkv")
			writeFileWithMtime(t, filePath, []byte("precious-source"), time.Now())
			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			rule.StrmEnabled = true
			rule.DeleteSourceAfterSuccess = true
			if err := db.Db.Save(rule).Error; err != nil {
				t.Fatal(err)
			}
			task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
			task.DirectoryUploadRuleId = models.UintPtr(rule.ID)
			if err := db.Db.Save(task).Error; err != nil {
				t.Fatal(err)
			}
			createCleanupStrmTask(t, task.ID, strmStatus)

			// 切换 strm_enabled: true -> false，保留 delete_source_after_success = true。
			updated := *rule
			updated.StrmEnabled = false
			if err := models.UpdateDirectoryUploadRule(&updated); err != nil {
				t.Fatalf("更新目录上传规则失败: %v", err)
			}

			var reloaded models.DbUploadTask
			if err := db.Db.First(&reloaded, task.ID).Error; err != nil {
				t.Fatal(err)
			}
			if reloaded.SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
				t.Fatalf("切换 strm_enabled=false 后待清理状态 = %s，期望 none", reloaded.SourceCleanupStatus)
			}

			cleaned, err := CleanupCompletedStrmDependencies(100)
			if err != nil {
				t.Fatalf("补偿清理失败: %v", err)
			}
			if cleaned != 0 {
				t.Fatalf("补偿清理数量 = %d，期望 0（绝不可误删 STRM=%s 的源文件）", cleaned, strmStatus)
			}
			if err := CleanupSourceAfterPureUploadSuccess(task.ID); err != nil {
				t.Fatalf("纯上传清理调用失败: %v", err)
			}
			assertPathExists(t, filePath)
		})
	}

	t.Run("change_account_id_cancels_pending_and_blocks_stale_task", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		acc1 := &models.Account{Name: "115-a", SourceType: models.SourceType115}
		acc2 := &models.Account{Name: "115-b", SourceType: models.SourceType115}
		if err := db.Db.Create(acc1).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Create(acc2).Error; err != nil {
			t.Fatal(err)
		}
		monitorPath := t.TempDir()
		filePath := filepath.Join(monitorPath, "acc-change.mkv")
		writeFileWithMtime(t, filePath, []byte("acc-change"), time.Now())
		rule := &models.DirectoryUploadRule{
			AccountId:                acc1.ID,
			SourceType:               models.SourceType115,
			Enabled:                  true,
			MonitorPath:              monitorPath,
			RemoteRootPath:           "/remote",
			RemoteRootId:             "cid-root",
			Recursive:                true,
			StrmEnabled:              false,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
		task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
		task.DirectoryUploadRuleId = models.UintPtr(rule.ID)
		if err := db.Db.Save(task).Error; err != nil {
			t.Fatal(err)
		}

		updated := *rule
		updated.AccountId = acc2.ID
		if err := models.UpdateDirectoryUploadRule(&updated); err != nil {
			t.Fatalf("修改 account_id 失败: %v", err)
		}
		var reloaded models.DbUploadTask
		if err := db.Db.First(&reloaded, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if reloaded.SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
			t.Fatalf("修改 account_id 后待清理状态 = %s，期望 none", reloaded.SourceCleanupStatus)
		}

		// 模拟旧规则快照在变更后落地的新任务：cleanup 必须核验 task.AccountId == rule.AccountId 并拒绝删除。
		staleTask := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
		staleTask.DirectoryUploadRuleId = models.UintPtr(rule.ID)
		staleTask.AccountId = acc1.ID
		if err := db.Db.Save(staleTask).Error; err != nil {
			t.Fatal(err)
		}
		if err := CleanupSourceAfterPureUploadSuccess(staleTask.ID); err != nil {
			t.Fatalf("账号不匹配时清理不应报错: %v", err)
		}
		assertPathExists(t, filePath)
		var reloadedStale models.DbUploadTask
		if err := db.Db.First(&reloadedStale, staleTask.ID).Error; err != nil {
			t.Fatal(err)
		}
		if reloadedStale.SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
			t.Fatalf("账号不匹配的陈旧任务清理状态 = %s，期望 none", reloadedStale.SourceCleanupStatus)
		}
	})

	t.Run("change_source_type_cancels_pending_and_blocks_stale_task", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		acc115 := &models.Account{Name: "115-src", SourceType: models.SourceType115}
		accBaidu := &models.Account{Name: "baidu-src", SourceType: models.SourceTypeBaiduPan}
		if err := db.Db.Create(acc115).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Create(accBaidu).Error; err != nil {
			t.Fatal(err)
		}
		monitorPath := t.TempDir()
		filePath := filepath.Join(monitorPath, "source-type-change.mkv")
		writeFileWithMtime(t, filePath, []byte("source-type-change"), time.Now())
		rule := &models.DirectoryUploadRule{
			AccountId:                acc115.ID,
			SourceType:               models.SourceType115,
			Enabled:                  true,
			MonitorPath:              monitorPath,
			RemoteRootPath:           "/remote",
			RemoteRootId:             "cid-root",
			Recursive:                true,
			StrmEnabled:              false,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
		task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
		task.DirectoryUploadRuleId = models.UintPtr(rule.ID)
		if err := db.Db.Save(task).Error; err != nil {
			t.Fatal(err)
		}

		updated := *rule
		updated.AccountId = accBaidu.ID
		updated.SourceType = models.SourceTypeBaiduPan
		updated.RemoteRootId = ""
		if err := models.UpdateDirectoryUploadRule(&updated); err != nil {
			t.Fatalf("修改 source_type 失败: %v", err)
		}
		var reloaded models.DbUploadTask
		if err := db.Db.First(&reloaded, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if reloaded.SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
			t.Fatalf("修改 source_type 后待清理状态 = %s，期望 none", reloaded.SourceCleanupStatus)
		}

		// 即使 AccountId 相同，仅 SourceType 不匹配也必须拒绝清理并置 none。
		staleTask := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
		staleTask.DirectoryUploadRuleId = models.UintPtr(rule.ID)
		staleTask.AccountId = accBaidu.ID
		staleTask.SourceType = models.SourceType115
		if err := db.Db.Save(staleTask).Error; err != nil {
			t.Fatal(err)
		}
		if err := CleanupSourceAfterPureUploadSuccess(staleTask.ID); err != nil {
			t.Fatalf("来源类型不匹配时清理不应报错: %v", err)
		}
		assertPathExists(t, filePath)
		var reloadedStale models.DbUploadTask
		if err := db.Db.First(&reloadedStale, staleTask.ID).Error; err != nil {
			t.Fatal(err)
		}
		if reloadedStale.SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
			t.Fatalf("来源类型不匹配的陈旧任务清理状态 = %s，期望 none", reloadedStale.SourceCleanupStatus)
		}
	})
}

func TestCleanupRejectsSymlinkEscapeAndIntermediateDirSwap(t *testing.T) {
	t.Run("leaf_symlink_outside_root", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		outsideDir := t.TempDir()
		outsideFile := filepath.Join(outsideDir, "secret.mkv")
		writeFileWithMtime(t, outsideFile, []byte("outside-secret"), time.Now())
		linkPath := filepath.Join(monitorPath, "escape.mkv")
		testfs.Symlink(t, outsideFile, linkPath)

		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.StrmEnabled = false
		rule.DeleteSourceAfterSuccess = true
		if err := db.Db.Save(rule).Error; err != nil {
			t.Fatal(err)
		}
		task := createCleanupUploadTask(t, rule, linkPath, models.UploadResultMultipartUploaded)
		task.DirectoryUploadRuleId = models.UintPtr(rule.ID)
		if err := db.Db.Save(task).Error; err != nil {
			t.Fatal(err)
		}

		if err := CleanupSourceAfterPureUploadSuccess(task.ID); err == nil {
			t.Fatal("指向监控根外符号链接必须拒绝删除")
		}
		assertPathExists(t, outsideFile)
		if _, err := os.Lstat(linkPath); err != nil {
			t.Fatalf("逃逸符号链接本身不应被误删：%v", err)
		}
		var reloaded models.DbUploadTask
		if err := db.Db.First(&reloaded, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if reloaded.SourceCleanupStatus != models.UploadSourceCleanupStatusFailed || reloaded.Status != models.UploadStatusCompleted {
			t.Fatalf("清理失败不应回滚已完成上传任务：status=%d cleanup=%s", reloaded.Status, reloaded.SourceCleanupStatus)
		}
	})

	t.Run("intermediate_dir_swapped_to_symlink", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		outsideDir := t.TempDir()
		outsideFile := filepath.Join(outsideDir, "movie.mkv")
		writeFileWithMtime(t, outsideFile, []byte("outside-movie"), time.Now())
		subDir := filepath.Join(monitorPath, "sub")
		testfs.Symlink(t, outsideDir, subDir)
		targetViaSymlinkDir := filepath.Join(subDir, "movie.mkv")

		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.StrmEnabled = false
		rule.DeleteSourceAfterSuccess = true
		if err := db.Db.Save(rule).Error; err != nil {
			t.Fatal(err)
		}
		task := createCleanupUploadTask(t, rule, targetViaSymlinkDir, models.UploadResultMultipartUploaded)
		task.DirectoryUploadRuleId = models.UintPtr(rule.ID)
		if err := db.Db.Save(task).Error; err != nil {
			t.Fatal(err)
		}

		if err := CleanupSourceAfterPureUploadSuccess(task.ID); err == nil {
			t.Fatal("中间目录被替换为符号链接时必须拒绝删除")
		}
		assertPathExists(t, outsideFile)
		var reloaded models.DbUploadTask
		if err := db.Db.First(&reloaded, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if reloaded.SourceCleanupStatus != models.UploadSourceCleanupStatusFailed || reloaded.Status != models.UploadStatusCompleted {
			t.Fatalf("期望 failed 且保留 completed 上传态：status=%d cleanup=%s", reloaded.Status, reloaded.SourceCleanupStatus)
		}
	})

	t.Run("regular_file_swapped_with_directory", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		filePath := filepath.Join(monitorPath, "swapped.mkv")
		writeFileWithMtime(t, filePath, []byte("original"), time.Now())
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.StrmEnabled = false
		rule.DeleteSourceAfterSuccess = true
		if err := db.Db.Save(rule).Error; err != nil {
			t.Fatal(err)
		}
		task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
		task.DirectoryUploadRuleId = models.UintPtr(rule.ID)
		if err := db.Db.Save(task).Error; err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filePath); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filePath, 0o755); err != nil {
			t.Fatal(err)
		}

		if err := CleanupSourceAfterPureUploadSuccess(task.ID); err == nil {
			t.Fatal("源文件被替换为目录时必须拒绝删除")
		}
		assertPathExists(t, filePath)
		var reloaded models.DbUploadTask
		if err := db.Db.First(&reloaded, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if reloaded.SourceCleanupStatus != models.UploadSourceCleanupStatusFailed || reloaded.Status != models.UploadStatusCompleted {
			t.Fatalf("目录替换失败后状态异常：status=%d cleanup=%s", reloaded.Status, reloaded.SourceCleanupStatus)
		}
	})
}

func TestCleanupRemovesLegitimateSymlinkInsideRootWithoutRemovingTarget(t *testing.T) {
	for _, absolute := range []bool{false, true} {
		name := "relative_symlink"
		if absolute {
			name = "absolute_symlink"
		}
		t.Run(name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			monitorPath := t.TempDir()
			realDir := filepath.Join(monitorPath, "real")
			linkDir := filepath.Join(monitorPath, "links")
			if err := ensureDir(realDir); err != nil {
				t.Fatal(err)
			}
			if err := ensureDir(linkDir); err != nil {
				t.Fatal(err)
			}
			targetFile := filepath.Join(realDir, "movie.mkv")
			writeFileWithMtime(t, targetFile, []byte("inside-root-movie"), time.Now())
			linkPath := filepath.Join(linkDir, "movie.mkv")
			linkTarget := filepath.Join("..", "real", "movie.mkv")
			if absolute {
				linkTarget = targetFile
			}
			testfs.Symlink(t, linkTarget, linkPath)

			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			rule.StrmEnabled = false
			rule.DeleteSourceAfterSuccess = true
			if err := db.Db.Save(rule).Error; err != nil {
				t.Fatal(err)
			}
			task := createCleanupUploadTask(t, rule, linkPath, models.UploadResultMultipartUploaded)
			task.DirectoryUploadRuleId = models.UintPtr(rule.ID)
			if err := db.Db.Save(task).Error; err != nil {
				t.Fatal(err)
			}

			if err := CleanupSourceAfterPureUploadSuccess(task.ID); err != nil {
				t.Fatalf("监控根内合法符号链接应删除链接本身：%v", err)
			}
			if _, err := os.Lstat(linkPath); !os.IsNotExist(err) {
				t.Fatalf("符号链接应已删除，lstat err=%v", err)
			}
			assertPathMissing(t, linkDir)
			assertPathExists(t, targetFile)
			assertPathExists(t, monitorPath)
		})
	}
}

func TestCleanupConcurrentRuleMutationBlocksOrPreventsDeletion(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, rule *models.DirectoryUploadRule)
	}{
		{
			name: "disable_delete_flag",
			mutate: func(t *testing.T, rule *models.DirectoryUploadRule) {
				t.Helper()
				updated := *rule
				updated.DeleteSourceAfterSuccess = false
				if err := models.UpdateDirectoryUploadRule(&updated); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "change_remote_root",
			mutate: func(t *testing.T, rule *models.DirectoryUploadRule) {
				t.Helper()
				updated := *rule
				updated.RemoteRootPath = "/remote/changed"
				updated.RemoteRootId = "remote-changed"
				if err := models.UpdateDirectoryUploadRule(&updated); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "delete_rule",
			mutate: func(t *testing.T, rule *models.DirectoryUploadRule) {
				t.Helper()
				if err := models.DeleteDirectoryUploadRule(rule.ID); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			monitorPath := t.TempDir()
			filePath := filepath.Join(monitorPath, "movie.mkv")
			writeFileWithMtime(t, filePath, []byte("guarded-movie"), time.Now())
			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			rule.StrmEnabled = false
			rule.DeleteSourceAfterSuccess = true
			if err := db.Db.Save(rule).Error; err != nil {
				t.Fatal(err)
			}
			task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
			task.DirectoryUploadRuleId = models.UintPtr(rule.ID)
			if err := db.Db.Save(task).Error; err != nil {
				t.Fatal(err)
			}

			// 模拟并发规则变更先拿到写锁并提交：清理必须等待锁释放后重读 DB 看到清理已取消并保留源文件。
			unlockMutation := models.LockDirectoryUploadCleanupMutation()
			cleanupDone := make(chan error, 1)
			go func() {
				cleanupDone <- CleanupSourceAfterPureUploadSuccess(task.ID)
			}()
			select {
			case err := <-cleanupDone:
				unlockMutation()
				t.Fatalf("清理在写锁释放前提前结束：err=%v", err)
			case <-time.After(60 * time.Millisecond):
			}
			unlockMutation()

			// 串行规则变更立即撤销清理授权，随后再触发清理也绝不能删除源文件。
			if err := <-cleanupDone; err != nil {
				t.Fatalf("首个清理失败：%v", err)
			}
			// 重建文件与任务，验证规则变更后调用清理立即跳过并保留文件。
			writeFileWithMtime(t, filePath, []byte("guarded-movie-2"), time.Now())
			task2 := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
			task2.DirectoryUploadRuleId = models.UintPtr(rule.ID)
			if err := db.Db.Save(task2).Error; err != nil {
				t.Fatal(err)
			}
			tc.mutate(t, rule)
			if err := CleanupSourceAfterPureUploadSuccess(task2.ID); err != nil {
				t.Fatalf("规则变更后调用清理不应报错：%v", err)
			}
			assertPathExists(t, filePath)
			var reloaded models.DbUploadTask
			if err := db.Db.First(&reloaded, task2.ID).Error; err != nil {
				t.Fatal(err)
			}
			if reloaded.SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
				t.Fatalf("规则变更后清理状态 = %s，期望 none", reloaded.SourceCleanupStatus)
			}
		})
	}
}

type fakeSymlinkFileInfo struct {
	name string
}

func (f fakeSymlinkFileInfo) Name() string       { return f.name }
func (f fakeSymlinkFileInfo) Size() int64        { return 0 }
func (f fakeSymlinkFileInfo) Mode() os.FileMode  { return os.ModeSymlink | 0o777 }
func (f fakeSymlinkFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeSymlinkFileInfo) IsDir() bool        { return false }
func (f fakeSymlinkFileInfo) Sys() any           { return nil }

func TestCleanupSourceAfterStrmSuccessParallelGoroutinesRace(t *testing.T) {
	t.Run("regular_file_parallel_deleted_once", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.DeleteSourceAfterSuccess = true
		if err := db.Db.Save(rule).Error; err != nil {
			t.Fatalf("保存目录上传规则失败: %v", err)
		}

		for round := range 5 {
			filePath := filepath.Join(monitorPath, "round-"+string(rune('a'+round))+".mkv")
			writeFileWithMtime(t, filePath, []byte("parallel-movie"), time.Now())
			task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
			createCleanupStrmTask(t, task.ID, models.StrmGenerationStatusCompleted)

			oldRemove := removeSourceFileInRoot
			var removeCalls atomic.Int32
			removeSourceFileInRoot = func(root *os.Root, relPath string) error {
				removeCalls.Add(1)
				return root.Remove(relPath)
			}

			const workers = 12
			start := make(chan struct{})
			errs := make(chan error, workers)
			var cleanedCount atomic.Int32
			var wg sync.WaitGroup
			for range workers {
				wg.Go(func() {
					<-start
					cleaned, err := cleanupSourceAfterStrmSuccess(task.ID)
					if cleaned {
						cleanedCount.Add(1)
					}
					errs <- err
				})
			}
			close(start)
			wg.Wait()
			removeSourceFileInRoot = oldRemove
			close(errs)

			for err := range errs {
				if err != nil {
					t.Fatalf("round %d 并发清理失败: %v", round, err)
				}
			}
			if got := removeCalls.Load(); got != 1 {
				t.Fatalf("round %d 源文件删除调用次数 = %d，期望严格串行仅删除 1 次", round, got)
			}
			if got := cleanedCount.Load(); got != 1 {
				t.Fatalf("round %d cleaned=true 次数 = %d，期望 1", round, got)
			}
			assertPathMissing(t, filePath)
			var updated models.DbUploadTask
			if err := db.Db.First(&updated, task.ID).Error; err != nil {
				t.Fatalf("round %d 读取上传任务失败: %v", round, err)
			}
			if updated.SourceCleanupStatus != models.UploadSourceCleanupStatusCompleted || updated.SourceDeletedAt == 0 || updated.SourceCleanupError != "" {
				t.Fatalf("round %d 并发清理后状态异常: status=%s deleted_at=%d err=%q",
					round, updated.SourceCleanupStatus, updated.SourceDeletedAt, updated.SourceCleanupError)
			}
			assertUploadTaskCleanupLocksEmpty(t)
		}
	})

	t.Run("different_tasks_run_concurrently", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		fileA := filepath.Join(monitorPath, "a.mkv")
		fileB := filepath.Join(monitorPath, "b.mkv")
		writeFileWithMtime(t, fileA, []byte("movie-a"), time.Now())
		writeFileWithMtime(t, fileB, []byte("movie-b"), time.Now())
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.DeleteSourceAfterSuccess = true
		if err := db.Db.Save(rule).Error; err != nil {
			t.Fatal(err)
		}
		taskA := createCleanupUploadTask(t, rule, fileA, models.UploadResultMultipartUploaded)
		taskB := createCleanupUploadTask(t, rule, fileB, models.UploadResultMultipartUploaded)
		createCleanupStrmTask(t, taskA.ID, models.StrmGenerationStatusCompleted)
		createCleanupStrmTask(t, taskB.ID, models.StrmGenerationStatusCompleted)

		oldRemove := removeSourceFileInRoot
		var entered atomic.Int32
		bothEntered := make(chan struct{})
		release := make(chan struct{})
		removeSourceFileInRoot = func(root *os.Root, relPath string) error {
			if entered.Add(1) == 2 {
				close(bothEntered)
			}
			<-release
			return root.Remove(relPath)
		}
		t.Cleanup(func() { removeSourceFileInRoot = oldRemove })

		errs := make(chan error, 2)
		var wg sync.WaitGroup
		for _, id := range []uint{taskA.ID, taskB.ID} {
			wg.Go(func() {
				_, err := cleanupSourceAfterStrmSuccess(id)
				errs <- err
			})
		}
		select {
		case <-bothEntered:
		case <-time.After(2 * time.Second):
			close(release)
			wg.Wait()
			t.Fatal("不同 uploadTaskID 应允许并发删盘，不得互相阻塞")
		}
		close(release)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("不同任务并发清理失败: %v", err)
			}
		}
		assertPathMissing(t, fileA)
		assertPathMissing(t, fileB)
		assertUploadTaskCleanupLocksEmpty(t)
	})

	t.Run("symlink_missing_before_eval_symlinks_marks_completed", func(t *testing.T) {
		monitorPath := t.TempDir()
		realRoot, err := filepath.EvalSymlinks(monitorPath)
		if err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(realRoot)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })

		task := &models.DbUploadTask{ID: 99, LocalFullPath: filepath.Join(monitorPath, "gone.mkv")}
		rule := &models.DirectoryUploadRule{ID: 1, MonitorPath: monitorPath}
		outcome, err := verifyAndRemoveLeafInRoot(root, realRoot, "gone.mkv", fakeSymlinkFileInfo{name: "gone.mkv"}, task, rule)
		if err != nil || outcome != cleanupOutcomeMarkCompleted {
			t.Fatalf("已消失符号链接 EvalSymlinks 返回 ErrNotExist 应按 completed 收敛: outcome=%v err=%v", outcome, err)
		}
	})

	t.Run("real_symlink_parallel_and_dangling_behavior", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		targetFile := filepath.Join(monitorPath, "target.mkv")
		writeFileWithMtime(t, targetFile, []byte("symlink-movie"), time.Now())
		linkPath := filepath.Join(monitorPath, "linked.mkv")
		testfs.Symlink(t, targetFile, linkPath)

		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.StrmEnabled = false
		rule.DeleteSourceAfterSuccess = true
		if err := db.Db.Save(rule).Error; err != nil {
			t.Fatal(err)
		}
		task := createCleanupUploadTask(t, rule, linkPath, models.UploadResultMultipartUploaded)
		task.DirectoryUploadRuleId = models.UintPtr(rule.ID)
		if err := db.Db.Save(task).Error; err != nil {
			t.Fatal(err)
		}

		const workers = 8
		start := make(chan struct{})
		errs := make(chan error, workers)
		var cleanedCount atomic.Int32
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				<-start
				cleaned, err := cleanupSourceAfterStrmSuccess(task.ID)
				if cleaned {
					cleanedCount.Add(1)
				}
				errs <- err
			})
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("并发符号链接清理失败: %v", err)
			}
		}
		if cleanedCount.Load() != 1 {
			t.Fatalf("cleanedCount = %d，期望 1", cleanedCount.Load())
		}
		if _, err := os.Lstat(linkPath); !os.IsNotExist(err) {
			t.Fatalf("符号链接应已删除，lstat err=%v", err)
		}
		assertPathExists(t, targetFile)
		var updated models.DbUploadTask
		if err := db.Db.First(&updated, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if updated.SourceCleanupStatus != models.UploadSourceCleanupStatusCompleted || updated.SourceDeletedAt == 0 {
			t.Fatalf("符号链接并发清理后状态异常: %+v", updated)
		}
		assertUploadTaskCleanupLocksEmpty(t)

		// 悬空符号链接本身仍在磁盘上时不得误标为 completed。
		danglingLink := filepath.Join(monitorPath, "dangling.mkv")
		testfs.Symlink(t, filepath.Join(monitorPath, "missing-target.mkv"), danglingLink)
		realRoot, err := filepath.EvalSymlinks(monitorPath)
		if err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(realRoot)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		leafInfo, err := root.Lstat("dangling.mkv")
		if err != nil {
			t.Fatal(err)
		}
		outcome, err := verifyAndRemoveLeafInRoot(root, realRoot, "dangling.mkv", leafInfo, task, rule)
		if err == nil || outcome != cleanupOutcomeMarkFailed {
			t.Fatalf("悬空符号链接应保持失败，不能误标 completed: outcome=%v err=%v", outcome, err)
		}
	})
}

func assertUploadTaskCleanupLocksEmpty(t *testing.T) {
	t.Helper()
	uploadTaskCleanupLocksMu.Lock()
	remaining := len(uploadTaskCleanupLocks)
	uploadTaskCleanupLocksMu.Unlock()
	if remaining != 0 {
		t.Fatalf("uploadTaskCleanupLocks 未回收，剩余条目数 = %d", remaining)
	}
}

func TestDisableDirectoryUploadRuleCancelsAndBlocksSourceCleanup(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "disable-stop.mkv")
	writeFileWithMtime(t, filePath, []byte("keep-on-disable"), time.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.StrmEnabled = false
	rule.DeleteSourceAfterSuccess = true
	if err := db.Db.Save(rule).Error; err != nil {
		t.Fatal(err)
	}
	task := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
	task.DirectoryUploadRuleId = models.UintPtr(rule.ID)
	if err := db.Db.Save(task).Error; err != nil {
		t.Fatal(err)
	}

	// 1. 独立开关停用规则必须撤销已有待删源意图，并保留源文件。
	if _, err := models.SetDirectoryUploadRuleEnabled(rule.ID, false); err != nil {
		t.Fatalf("停用目录监控规则失败: %v", err)
	}
	var reloaded models.DbUploadTask
	if err := db.Db.First(&reloaded, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reloaded.SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
		t.Fatalf("停用规则后待清理状态 = %s，期望 none", reloaded.SourceCleanupStatus)
	}

	// 2. 即使陈旧任务仍带 pending 落盘，停用状态下任何清理入口与补偿任务均不得删盘，并应收敛为 none。
	staleTask := createCleanupUploadTask(t, rule, filePath, models.UploadResultMultipartUploaded)
	staleTask.DirectoryUploadRuleId = models.UintPtr(rule.ID)
	if err := db.Db.Save(staleTask).Error; err != nil {
		t.Fatal(err)
	}
	if err := CleanupSourceAfterPureUploadSuccess(staleTask.ID); err != nil {
		t.Fatalf("停用规则清理调用不应报错: %v", err)
	}
	assertPathExists(t, filePath)
	var reloadedStale models.DbUploadTask
	if err := db.Db.First(&reloadedStale, staleTask.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reloadedStale.SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
		t.Fatalf("停用规则陈旧任务状态 = %s，期望 none", reloadedStale.SourceCleanupStatus)
	}

	// 3. 补偿扫描同样应收敛孤儿 pending（如 skipped_after_rapid_wait）而非删盘。
	skippedTask := createCleanupUploadTask(t, rule, filePath, models.UploadResultSkippedAfterRapidWait)
	skippedTask.DirectoryUploadRuleId = models.UintPtr(rule.ID)
	if err := db.Db.Save(skippedTask).Error; err != nil {
		t.Fatal(err)
	}
	cleaned, err := CleanupCompletedStrmDependencies(100)
	if err != nil {
		t.Fatalf("补偿清理失败: %v", err)
	}
	if cleaned != 0 {
		t.Fatalf("停用规则与秒传跳过任务不应触发删源，cleaned=%d", cleaned)
	}
	assertPathExists(t, filePath)
	var reloadedSkipped models.DbUploadTask
	if err := db.Db.First(&reloadedSkipped, skippedTask.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reloadedSkipped.SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
		t.Fatalf("skipped_after_rapid_wait 孤儿 pending 未收敛: %s", reloadedSkipped.SourceCleanupStatus)
	}
}

func TestHandleStableFileRejectsStaleRuleSnapshotAndProtectsReplaceConflict(t *testing.T) {
	t.Run("stale_rule_snapshot_aborts_enqueue_after_disable", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		filePath := filepath.Join(monitorPath, "stale-snapshot.mkv")
		writeFileWithMtime(t, filePath, []byte("stale-payload"), time.Now())
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.DeleteSourceAfterSuccess = true
		if err := db.Db.Save(rule).Error; err != nil {
			t.Fatal(err)
		}
		staleCopy := *rule

		// 模拟 HandleStableFile 持旧快照执行慢网络操作期间，用户停用规则。
		if _, err := models.SetDirectoryUploadRuleEnabled(rule.ID, false); err != nil {
			t.Fatal(err)
		}
		svc := NewService(ServiceOptions{RemoteClient: &fakeRemoteClient{parentID: "parent-1"}})
		if err := svc.HandleStableFile(t.Context(), &staleCopy, filePath); err != nil {
			t.Fatalf("过期快照应静默中止入队，而非报错: %v", err)
		}
		var count int64
		if err := db.Db.Model(&models.DbUploadTask{}).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("已停用规则的过期快照不应创建上传任务，实际数量 = %d", count)
		}
	})

	t.Run("replace_conflict_skips_remote_delete_when_cross_source_active_upload_or_mode_changed", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		filePath := filepath.Join(monitorPath, "conflict.mkv")
		writeFileWithMtime(t, filePath, []byte("new-version"), time.Now())
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.OverwriteMode = models.DirectoryUploadOverwriteReplaceConflict
		if err := db.Db.Save(rule).Error; err != nil {
			t.Fatal(err)
		}

		// 1. 规则快照仍为 replace_conflict，但数据库已改为 skip_same -> 不得删除远端旧文件。
		staleReplaceRule := *rule
		updated := *rule
		updated.OverwriteMode = models.DirectoryUploadOverwriteSkipSame
		if err := models.UpdateDirectoryUploadRule(&updated); err != nil {
			t.Fatal(err)
		}
		remoteModeChanged := &fakeRemoteClient{
			parentID: "parent-1",
			files: map[string]*RemoteFile{
				"conflict.mkv": {ID: "remote-old-id", Name: "conflict.mkv", Size: 999},
			},
		}
		svcModeChanged := NewService(ServiceOptions{RemoteClient: remoteModeChanged})
		if err := svcModeChanged.HandleStableFile(t.Context(), &staleReplaceRule, filePath); err != nil {
			t.Fatalf("规则变更后应静默中止而非报错: %v", err)
		}
		if len(remoteModeChanged.deletedFileIDs) != 0 {
			t.Fatalf("规则改为 skip_same 后绝不可执行覆盖删除，deleted=%v", remoteModeChanged.deletedFileIDs)
		}

		// 2. 切回 replace_conflict，但另一来源（strm_sync）已对同一远端目标存在活跃上传任务 -> 跨来源拦截删旧。
		updated.OverwriteMode = models.DirectoryUploadOverwriteReplaceConflict
		if err := models.UpdateDirectoryUploadRule(&updated); err != nil {
			t.Fatal(err)
		}
		existingActive := &models.DbUploadTask{
			Source:         models.UploadSourceStrm,
			AccountId:      updated.AccountId,
			SourceType:     models.SourceType115,
			LocalFullPath:  filepath.Join(t.TempDir(), "conflict.mkv"),
			RemoteFullPath: "/remote/conflict.mkv",
			RemotePathId:   "parent-1",
			FileName:       "conflict.mkv",
			Status:         models.UploadStatusUploading,
		}
		if err := db.Db.Create(existingActive).Error; err != nil {
			t.Fatal(err)
		}

		remote := &fakeRemoteClient{
			parentID: "parent-1",
			files: map[string]*RemoteFile{
				"conflict.mkv": {ID: "remote-old-id", Name: "conflict.mkv", Size: 999},
			},
		}
		svc := NewService(ServiceOptions{RemoteClient: remote})
		err := svc.HandleStableFile(t.Context(), &updated, filePath)
		if err == nil {
			t.Fatal("跨来源活跃上传任务命中同一远端目标时，replace_conflict 应拒绝覆盖删除")
		}
		if len(remote.deletedFileIDs) != 0 {
			t.Fatalf("存在跨来源活跃上传任务时绝不可先删除远端旧文件，deleted=%v", remote.deletedFileIDs)
		}
	})
}

func TestReplaceConflictRuleDisabledOrDeletedDuringDeleteStillQueuesSafeReplacement(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)

	t.Run("delete_during_rule_disable_queues_replacement_without_source_cleanup", func(t *testing.T) {
		monitorDir := t.TempDir()
		filePath := filepath.Join(monitorDir, "movie.mkv")
		if err := os.WriteFile(filePath, []byte("new-movie-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		account := &models.Account{Name: "a1-disable", SourceType: models.SourceType115, UserId: "u-a1-1"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		rule := &models.DirectoryUploadRule{
			Name:                     "replace-disable-race",
			AccountId:                account.ID,
			SourceType:               models.SourceType115,
			MonitorPath:              monitorDir,
			RemoteRootPath:           "/remote",
			RemoteRootId:             "parent-1",
			Enabled:                  true,
			OverwriteMode:            models.DirectoryUploadOverwriteReplaceConflict,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}

		var disableErr error
		remote := &fakeRemoteClient{
			parentID: "parent-1",
			files: map[string]*RemoteFile{
				"movie.mkv": {ID: "old-remote-id-1", Name: "movie.mkv", Size: 999},
			},
			onDelete: func(string) {
				// 模拟在远端 DeleteFile 发出期间用户停用规则（必须不因读锁跨 HTTP 产生死锁）。
				_, disableErr = models.SetDirectoryUploadRuleEnabled(rule.ID, false)
			},
		}
		svc := NewService(ServiceOptions{RemoteClient: remote})
		if err := svc.HandleStableFile(t.Context(), rule, filePath); err != nil {
			t.Fatalf("HandleStableFile 失败：%v", err)
		}
		if disableErr != nil {
			t.Fatalf("删除远端期间停用规则失败：%v", disableErr)
		}
		if len(remote.deletedFileIDs) != 1 {
			t.Fatalf("预期删除 1 次远端旧文件，实际=%v", remote.deletedFileIDs)
		}

		var tasks []models.DbUploadTask
		if err := db.Db.Where("local_full_path = ?", filePath).Find(&tasks).Error; err != nil {
			t.Fatal(err)
		}
		if len(tasks) != 1 {
			t.Fatalf("远端已删除旧文件后必须创建替代上传任务，实际任务数=%d", len(tasks))
		}
		if tasks[0].ReplacedRemoteFileId != "old-remote-id-1" {
			t.Fatalf("替代上传任务必须保留 ReplacedRemoteFileId，got=%q", tasks[0].ReplacedRemoteFileId)
		}
		if tasks[0].SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
			t.Fatalf("规则已停用时替代上传任务必须关闭删源，got=%q", tasks[0].SourceCleanupStatus)
		}

		var processed models.DirectoryUploadProcessedFile
		if err := db.Db.Where("rule_id = ?", rule.ID).First(&processed).Error; err != nil {
			t.Fatalf("查询处理账本失败：%v", err)
		}
		if processed.Result != models.DirectoryUploadProcessedResultQueued || processed.UploadTaskId != tasks[0].ID {
			t.Fatalf("账本应推进为 queued 且关联上传任务：result=%s upload_task_id=%d want=%d", processed.Result, processed.UploadTaskId, tasks[0].ID)
		}
	})

	t.Run("delete_during_rule_deletion_queues_replacement_without_orphan_processed", func(t *testing.T) {
		monitorDir := t.TempDir()
		filePath := filepath.Join(monitorDir, "movie2.mkv")
		if err := os.WriteFile(filePath, []byte("new-movie-payload-2"), 0o644); err != nil {
			t.Fatal(err)
		}
		account := &models.Account{Name: "a1-delete", SourceType: models.SourceType115, UserId: "u-a1-2"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		rule := &models.DirectoryUploadRule{
			Name:                     "replace-delete-race",
			AccountId:                account.ID,
			SourceType:               models.SourceType115,
			MonitorPath:              monitorDir,
			RemoteRootPath:           "/remote",
			RemoteRootId:             "parent-2",
			Enabled:                  true,
			OverwriteMode:            models.DirectoryUploadOverwriteReplaceConflict,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}

		var deleteRuleErr error
		remote := &fakeRemoteClient{
			parentID: "parent-2",
			files: map[string]*RemoteFile{
				"movie2.mkv": {ID: "old-remote-id-2", Name: "movie2.mkv", Size: 888},
			},
			onDelete: func(string) {
				deleteRuleErr = models.DeleteDirectoryUploadRule(rule.ID)
			},
		}
		svc := NewService(ServiceOptions{RemoteClient: remote})
		if err := svc.HandleStableFile(t.Context(), rule, filePath); err != nil {
			t.Fatalf("HandleStableFile 失败：%v", err)
		}
		if deleteRuleErr != nil {
			t.Fatalf("删除远端期间删除规则失败：%v", deleteRuleErr)
		}

		var tasks []models.DbUploadTask
		if err := db.Db.Where("local_full_path = ?", filePath).Find(&tasks).Error; err != nil {
			t.Fatal(err)
		}
		if len(tasks) != 1 || tasks[0].ReplacedRemoteFileId != "old-remote-id-2" ||
			tasks[0].SourceCleanupStatus != models.UploadSourceCleanupStatusNone || tasks[0].DirectoryUploadRuleId != nil {
			t.Fatalf("规则被删后替代任务属性异常：%+v", tasks)
		}
		var processedCount int64
		if err := db.Db.Model(&models.DirectoryUploadProcessedFile{}).Where("rule_id = ?", rule.ID).Count(&processedCount).Error; err != nil {
			t.Fatal(err)
		}
		if processedCount != 0 {
			t.Fatalf("规则已删除时不应残留孤儿处理账本记录，count=%d", processedCount)
		}

		// 验证已脱离独立规则的补传任务完成上传后能正常收敛为 completed，绝不卡死在 status=5。
		task := tasks[0]
		if err := db.Db.Model(&models.DbUploadTask{}).Where("id = ?", task.ID).Updates(map[string]any{
			"status":         models.UploadStatusUploading,
			"upload_result":  models.UploadResultMultipartUploaded,
			"remote_file_id": "new-remote-id-2",
		}).Error; err != nil {
			t.Fatal(err)
		}
		task.Status = models.UploadStatusUploading
		task.UploadResult = models.UploadResultMultipartUploaded
		task.RemoteFileId = "new-remote-id-2"
		if err := task.MarkRemoteCompletedPendingFinalize(); err != nil {
			t.Fatalf("MarkRemoteCompletedPendingFinalize 失败：%v", err)
		}
		if err := transfer.FinalizeRemoteCompletedUploadWithClaim(t.Context(), &task); err != nil {
			t.Fatalf("已删独立规则补传任务收尾失败（不应卡死在 status=5）：%v", err)
		}
		var finalized models.DbUploadTask
		if err := db.Db.First(&finalized, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if finalized.Status != models.UploadStatusCompleted || finalized.SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
			t.Fatalf("补传任务收尾终态异常：status=%s cleanup=%s", finalized.Status.String(), finalized.SourceCleanupStatus)
		}
		var strmCount int64
		if err := db.Db.Model(&models.StrmGenerationTask{}).Where("upload_task_id = ?", task.ID).Count(&strmCount).Error; err != nil {
			t.Fatal(err)
		}
		if strmCount != 0 {
			t.Fatalf("已删独立规则补传任务不应生成孤儿 STRM 任务，count=%d", strmCount)
		}
	})

	t.Run("openlist_empty_remote_id_delete_during_disable_still_queues_replacement", func(t *testing.T) {
		monitorDir := t.TempDir()
		filePath := filepath.Join(monitorDir, "ol_movie.mkv")
		if err := os.WriteFile(filePath, []byte("openlist-new-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		account := &models.Account{Name: "a1-ol-disable", SourceType: models.SourceTypeOpenList, BaseUrl: "http://openlist.local"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		rule := &models.DirectoryUploadRule{
			Name:                     "replace-ol-empty-id",
			AccountId:                account.ID,
			SourceType:               models.SourceTypeOpenList,
			MonitorPath:              monitorDir,
			RemoteRootPath:           "/alist",
			Enabled:                  true,
			OverwriteMode:            models.DirectoryUploadOverwriteReplaceConflict,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}

		var disableErr error
		remote := &fakeRemoteClient{
			parentID: "/alist",
			files: map[string]*RemoteFile{
				"ol_movie.mkv": {ID: "", Name: "ol_movie.mkv", Path: "/alist/ol_movie.mkv", Size: 777},
			},
			onDelete: func(string) {
				_, disableErr = models.SetDirectoryUploadRuleEnabled(rule.ID, false)
			},
		}
		svc := NewService(ServiceOptions{RemoteClient: remote})
		if err := svc.HandleStableFile(t.Context(), rule, filePath); err != nil {
			t.Fatalf("OpenList HandleStableFile 失败：%v", err)
		}
		if disableErr != nil {
			t.Fatalf("OpenList 删除远端期间停用规则失败：%v", disableErr)
		}
		var tasks []models.DbUploadTask
		if err := db.Db.Where("local_full_path = ?", filePath).Find(&tasks).Error; err != nil {
			t.Fatal(err)
		}
		if len(tasks) != 1 || tasks[0].SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
			t.Fatalf("OpenList 空 ID 删旧后即使规则停用也必须创建无删源补传任务：%+v", tasks)
		}
	})

	t.Run("delete_during_monitor_path_change_detaches_rule_and_validates_fingerprint", func(t *testing.T) {
		monitorDirA := t.TempDir()
		monitorDirB := t.TempDir()
		filePath := filepath.Join(monitorDirA, "moved_rule.mkv")
		if err := os.WriteFile(filePath, []byte("moved-rule-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		account := &models.Account{Name: "a1-monitor-change", SourceType: models.SourceType115, UserId: "u-a1-3"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		rule := &models.DirectoryUploadRule{
			Name:                     "replace-monitor-change",
			AccountId:                account.ID,
			SourceType:               models.SourceType115,
			MonitorPath:              monitorDirA,
			RemoteRootPath:           "/remote",
			RemoteRootId:             "parent-3",
			Enabled:                  true,
			OverwriteMode:            models.DirectoryUploadOverwriteReplaceConflict,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}

		var updateErr error
		remote := &fakeRemoteClient{
			parentID: "parent-3",
			files: map[string]*RemoteFile{
				"moved_rule.mkv": {ID: "old-remote-id-3", Name: "moved_rule.mkv", Size: 666},
			},
			onDelete: func(string) {
				updated := *rule
				updated.MonitorPath = monitorDirB
				updateErr = models.UpdateDirectoryUploadRule(&updated)
			},
		}
		svc := NewService(ServiceOptions{RemoteClient: remote})
		if err := svc.HandleStableFile(t.Context(), rule, filePath); err != nil {
			t.Fatalf("HandleStableFile 失败：%v", err)
		}
		if updateErr != nil {
			t.Fatalf("删除远端期间修改 MonitorPath 失败：%v", updateErr)
		}

		var tasks []models.DbUploadTask
		if err := db.Db.Where("local_full_path = ?", filePath).Find(&tasks).Error; err != nil {
			t.Fatal(err)
		}
		if len(tasks) != 1 || tasks[0].DirectoryUploadRuleId != nil || tasks[0].SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
			t.Fatalf("MonitorPath 变更后补传任务应脱离规则且关闭删源：%+v", tasks)
		}
		if err := tasks[0].ValidateDirectoryMonitorSourceFingerprint(); err != nil {
			t.Fatalf("MonitorPath 变更后脱离规则的补传任务不应在执行前被新 MonitorPath 误取消：%v", err)
		}
		var pendingReplaceCount int64
		if err := db.Db.Model(&models.DirectoryUploadProcessedFile{}).
			Where("rule_id = ? AND result = ?", rule.ID, models.DirectoryUploadProcessedResultPendingReplace).
			Count(&pendingReplaceCount).Error; err != nil {
			t.Fatal(err)
		}
		if pendingReplaceCount != 0 {
			t.Fatalf("MonitorPath 变更后旧 pending_replace 记录应被清理，count=%d", pendingReplaceCount)
		}
	})

	t.Run("delete_during_remote_root_change_detaches_unbound_rule_and_finalizes_completed", func(t *testing.T) {
		monitorDir := t.TempDir()
		filePath := filepath.Join(monitorDir, "remote_root_changed.mkv")
		if err := os.WriteFile(filePath, []byte("remote-root-change-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		account := &models.Account{Name: "a1-remote-root-change", SourceType: models.SourceType115, UserId: "u-a1-4"}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		rule := &models.DirectoryUploadRule{
			Name:                     "replace-remote-root-change",
			AccountId:                account.ID,
			SourceType:               models.SourceType115,
			MonitorPath:              monitorDir,
			RemoteRootPath:           "/remote-a",
			RemoteRootId:             "parent-a",
			StrmEnabled:              true,
			LocalStrmPath:            t.TempDir(),
			Enabled:                  true,
			OverwriteMode:            models.DirectoryUploadOverwriteReplaceConflict,
			DeleteSourceAfterSuccess: true,
		}
		if err := models.CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}

		var updateErr error
		remote := &fakeRemoteClient{
			parentID: "parent-a",
			files: map[string]*RemoteFile{
				"remote_root_changed.mkv": {ID: "old-remote-id-4", Name: "remote_root_changed.mkv", Size: 555},
			},
			onDelete: func(string) {
				updated := *rule
				updated.RemoteRootPath = "/remote-b"
				updated.RemoteRootId = "parent-b"
				updateErr = models.UpdateDirectoryUploadRule(&updated)
			},
		}
		svc := NewService(ServiceOptions{RemoteClient: remote})
		if err := svc.HandleStableFile(t.Context(), rule, filePath); err != nil {
			t.Fatalf("HandleStableFile 失败：%v", err)
		}
		if updateErr != nil {
			t.Fatalf("删除远端期间修改 RemoteRootPath 失败：%v", updateErr)
		}

		var tasks []models.DbUploadTask
		if err := db.Db.Where("local_full_path = ?", filePath).Find(&tasks).Error; err != nil {
			t.Fatal(err)
		}
		if len(tasks) != 1 || tasks[0].DirectoryUploadRuleId != nil || tasks[0].SourceCleanupStatus != models.UploadSourceCleanupStatusNone {
			t.Fatalf("RemoteRootPath 变更后补传任务应脱离规则且关闭删源：%+v", tasks)
		}
		var processedCount int64
		if err := db.Db.Model(&models.DirectoryUploadProcessedFile{}).Where("rule_id = ?", rule.ID).Count(&processedCount).Error; err != nil {
			t.Fatal(err)
		}
		if processedCount != 0 {
			t.Fatalf("RemoteRootPath 变更后不应残留旧 scope_hash 账本记录，count=%d", processedCount)
		}
		task := tasks[0]
		if err := db.Db.Model(&models.DbUploadTask{}).Where("id = ?", task.ID).Updates(map[string]any{
			"status":         models.UploadStatusUploading,
			"upload_result":  models.UploadResultMultipartUploaded,
			"remote_file_id": "new-remote-id-4",
		}).Error; err != nil {
			t.Fatal(err)
		}
		task.Status = models.UploadStatusUploading
		task.UploadResult = models.UploadResultMultipartUploaded
		task.RemoteFileId = "new-remote-id-4"
		if err := task.MarkRemoteCompletedPendingFinalize(); err != nil {
			t.Fatal(err)
		}
		if err := transfer.FinalizeRemoteCompletedUploadWithClaim(t.Context(), &task); err != nil {
			t.Fatalf("脱离独立规则的补传任务收尾失败：%v", err)
		}
		var finalized models.DbUploadTask
		if err := db.Db.First(&finalized, task.ID).Error; err != nil {
			t.Fatal(err)
		}
		if finalized.Status != models.UploadStatusCompleted {
			t.Fatalf("补传任务收尾应进入 completed，got=%s", finalized.Status.String())
		}
	})
}
