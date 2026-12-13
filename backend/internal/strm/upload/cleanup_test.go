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

	errorsCh := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			errorsCh <- CleanupSourceAfterStrmSuccess(uploadTask.ID)
		})
	}
	<-bothEntered
	close(release)
	wg.Wait()
	close(errorsCh)
	for err := range errorsCh {
		if err != nil {
			t.Fatalf("并发清理失败: %v", err)
		}
	}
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
