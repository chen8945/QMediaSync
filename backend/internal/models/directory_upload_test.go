package models

import (
	"context"
	"errors"
	"io"
	"log"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
)

func setupDirectoryUploadRuleTestDB(t *testing.T) {
	t.Helper()
	oldDB, oldLogger := db.Db, helpers.AppLogger
	if helpers.AppLogger == nil {
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	}
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDb.DB()
	if err != nil {
		t.Fatalf("读取测试数据库连接失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	db.Db = testDb
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db, helpers.AppLogger = oldDB, oldLogger
	})
	if err := db.Db.AutoMigrate(&SyncPath{}, &SyncFile{}, &EmbyLibrarySyncPath{}, &EmbyMediaSyncFile{}, &DirectoryUploadRule{}, &DirectoryUploadProcessedFile{}, &DbUploadTask{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
}

func TestSaveDirectoryUploadRulesCancelsPendingCleanupBeforeDeletingRule(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)
	syncPath := &SyncPath{AccountId: 3, SourceType: SourceType115, LocalPath: t.TempDir(), RemotePath: "/remote", BaseCid: "root", DirectoryUploadEnabled: true}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}
	rule := &DirectoryUploadRule{
		SyncPathId:               UintPtr(syncPath.ID),
		AccountId:                syncPath.AccountId,
		Enabled:                  true,
		MonitorPath:              filepath.Join(t.TempDir(), "watch"),
		RemoteRootPath:           "/remote/uploads",
		RemoteRootId:             "uploads",
		Recursive:                true,
		DeleteSourceAfterSuccess: true,
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatalf("创建目录上传规则失败: %v", err)
	}
	uploadTask := &DbUploadTask{Source: UploadSourceDirectoryMonitor, Status: UploadStatusCompleted, SourceCleanupStatus: UploadSourceCleanupStatusPending}
	if err := db.Db.Create(uploadTask).Error; err != nil {
		t.Fatalf("创建待清理上传任务失败: %v", err)
	}
	if err := db.Db.Create(&DirectoryUploadProcessedFile{RuleId: rule.ID, SyncPathId: syncPath.ID, SourceKey: "pending-cleanup", UploadTaskId: uploadTask.ID}).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	if _, err := SaveDirectoryUploadRulesForSyncPath(syncPath.ID, false, []*DirectoryUploadRule{}); err != nil {
		t.Fatalf("删除规则失败: %v", err)
	}
	var updated DbUploadTask
	if err := db.Db.First(&updated, uploadTask.ID).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if updated.SourceCleanupStatus != UploadSourceCleanupStatusNone || updated.SourceCleanupError == "" {
		t.Fatalf("取消后 cleanup=%s error=%q，期望 none 并记录原因", updated.SourceCleanupStatus, updated.SourceCleanupError)
	}
}

func TestSaveDirectoryUploadRulesCancelsPendingCleanupWhenRemoteBoundaryChanges(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(rule *DirectoryUploadRule)
	}{
		{
			name: "修改远端根目录路径",
			mutate: func(rule *DirectoryUploadRule) {
				rule.RemoteRootPath = "/remote/other"
			},
		},
		{
			name: "修改远端根目录 ID",
			mutate: func(rule *DirectoryUploadRule) {
				rule.RemoteRootId = "other-root"
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadRuleTestDB(t)
			syncPath := &SyncPath{AccountId: 3, SourceType: SourceType115, LocalPath: t.TempDir(), RemotePath: "/remote", BaseCid: "root", DirectoryUploadEnabled: true}
			if err := db.Db.Create(syncPath).Error; err != nil {
				t.Fatalf("创建同步目录失败: %v", err)
			}
			rule := &DirectoryUploadRule{
				SyncPathId:               UintPtr(syncPath.ID),
				AccountId:                syncPath.AccountId,
				Enabled:                  true,
				MonitorPath:              filepath.Join(t.TempDir(), "watch"),
				RemoteRootPath:           "/remote/uploads",
				RemoteRootId:             "uploads",
				Recursive:                true,
				DeleteSourceAfterSuccess: true,
			}
			if err := db.Db.Create(rule).Error; err != nil {
				t.Fatalf("创建目录上传规则失败: %v", err)
			}
			uploadTask := &DbUploadTask{Source: UploadSourceDirectoryMonitor, Status: UploadStatusCompleted, SourceCleanupStatus: UploadSourceCleanupStatusPending}
			if err := db.Db.Create(uploadTask).Error; err != nil {
				t.Fatalf("创建待清理上传任务失败: %v", err)
			}
			if err := db.Db.Create(&DirectoryUploadProcessedFile{RuleId: rule.ID, SyncPathId: syncPath.ID, SourceKey: "pending-cleanup", UploadTaskId: uploadTask.ID}).Error; err != nil {
				t.Fatalf("创建 processed 记录失败: %v", err)
			}

			updatedRule := *rule
			tt.mutate(&updatedRule)
			if _, err := SaveDirectoryUploadRulesForSyncPath(syncPath.ID, true, []*DirectoryUploadRule{&updatedRule}); err != nil {
				t.Fatalf("更新规则失败: %v", err)
			}
			var updatedTask DbUploadTask
			if err := db.Db.First(&updatedTask, uploadTask.ID).Error; err != nil {
				t.Fatalf("读取上传任务失败: %v", err)
			}
			if updatedTask.SourceCleanupStatus != UploadSourceCleanupStatusNone || updatedTask.SourceCleanupError == "" {
				t.Fatalf("清理边界变化后 cleanup=%s error=%q，期望 none 并记录原因", updatedTask.SourceCleanupStatus, updatedTask.SourceCleanupError)
			}
		})
	}
}

func TestDirectoryUploadRuleSaveAndDefaults(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)

	syncPath := &SyncPath{
		ID:                     10,
		AccountId:              3,
		SourceType:             SourceType115,
		LocalPath:              "/strm",
		RemotePath:             "/remote",
		BaseCid:                "remote-root",
		DirectoryUploadEnabled: true,
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}

	rule := &DirectoryUploadRule{
		SyncPathId:     UintPtr(syncPath.ID),
		AccountId:      syncPath.AccountId,
		Enabled:        true,
		MonitorPath:    "/watch",
		RemoteRootPath: "/remote/uploads",
		RemoteRootId:   "upload-root",
	}
	if err := SaveDirectoryUploadRule(rule); err != nil {
		t.Fatalf("保存目录监控上传规则失败: %v", err)
	}

	enabled, err := GetEnabledDirectoryUploadRules()
	if err != nil {
		t.Fatalf("查询启用规则失败: %v", err)
	}
	if len(enabled) != 1 {
		t.Fatalf("启用规则数量 = %d，期望 1", len(enabled))
	}
	got := enabled[0]
	if got.WatchMode != DirectoryUploadWatchModeAuto {
		t.Fatalf("watch_mode = %s，期望 auto", got.WatchMode)
	}
	if !got.StartupScanEnabled || got.ProcessedCacheTTLSeconds != 600 {
		t.Fatalf("补偿扫描默认值 = %+v，期望 startup=true ttl=600", got)
	}
	if got.DeleteSourceAfterSuccess {
		t.Fatal("delete_source_after_success 默认应为 false")
	}
	if got.OverwriteMode != DirectoryUploadOverwriteSkipSame {
		t.Fatalf("overwrite_mode = %s，期望 skip_same", got.OverwriteMode)
	}
	if !got.Recursive {
		t.Fatal("recursive 默认应为 true")
	}

	got.DeleteSourceAfterSuccess = true
	if err := SaveDirectoryUploadRule(&got.DirectoryUploadRule); err != nil {
		t.Fatalf("开启删除源文件开关失败: %v", err)
	}
	reloaded, err := GetDirectoryUploadRuleById(got.ID)
	if err != nil {
		t.Fatalf("重新读取规则失败: %v", err)
	}
	if !reloaded.DeleteSourceAfterSuccess {
		t.Fatal("delete_source_after_success 应可保存为 true")
	}
}

func TestSaveDirectoryUploadRulesForSyncPathReplacesFinalSetAndDisablesRulesWhenMasterOff(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)

	syncPath := &SyncPath{
		AccountId:              3,
		SourceType:             SourceType115,
		LocalPath:              filepath.Join(t.TempDir(), "strm"),
		RemotePath:             "/remote",
		BaseCid:                "remote-root",
		DirectoryUploadEnabled: true,
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}

	kept := &DirectoryUploadRule{
		SyncPathId:     UintPtr(syncPath.ID),
		AccountId:      syncPath.AccountId,
		Enabled:        true,
		MonitorPath:    filepath.Join(t.TempDir(), "keep"),
		RemoteRootPath: "/remote/keep",
		RemoteRootId:   "remote-keep",
		Recursive:      true,
	}
	removed := &DirectoryUploadRule{
		SyncPathId:     UintPtr(syncPath.ID),
		AccountId:      syncPath.AccountId,
		Enabled:        true,
		MonitorPath:    filepath.Join(t.TempDir(), "remove"),
		RemoteRootPath: "/remote/remove",
		RemoteRootId:   "remote-remove",
		Recursive:      true,
	}
	rules := []*DirectoryUploadRule{kept, removed}
	if err := db.Db.Create(&rules).Error; err != nil {
		t.Fatalf("创建目录监控规则失败: %v", err)
	}
	if err := db.Db.Create(&DirectoryUploadProcessedFile{
		RuleId:       removed.ID,
		SyncPathId:   syncPath.ID,
		AccountId:    syncPath.AccountId,
		ScopeHash:    "scope",
		SourceKey:    "source",
		RelativePath: "movie.mkv",
		Result:       DirectoryUploadProcessedResultUploaded,
	}).Error; err != nil {
		t.Fatalf("创建目录监控处理记录失败: %v", err)
	}

	kept.MonitorPath = filepath.Join(t.TempDir(), "updated")
	created := &DirectoryUploadRule{
		SyncPathId:     UintPtr(syncPath.ID),
		AccountId:      syncPath.AccountId,
		Enabled:        false,
		MonitorPath:    filepath.Join(t.TempDir(), "created"),
		RemoteRootPath: "/remote/created",
		RemoteRootId:   "remote-created",
		Recursive:      true,
	}
	saved, err := SaveDirectoryUploadRulesForSyncPath(syncPath.ID, false, []*DirectoryUploadRule{kept, created})
	if err != nil {
		t.Fatalf("最终集合保存目录监控规则失败: %v", err)
	}
	if len(saved) != 2 {
		t.Fatalf("保存后规则数量 = %d，期望 2", len(saved))
	}

	var keptReloaded DirectoryUploadRule
	if err := db.Db.First(&keptReloaded, kept.ID).Error; err != nil {
		t.Fatalf("读取保留规则失败: %v", err)
	}
	if keptReloaded.Enabled {
		t.Fatal("关闭总开关后，v75 独立规则的 enabled 应同步置为 false")
	}
	if keptReloaded.MonitorPath != kept.MonitorPath {
		t.Fatalf("保留规则监控目录 = %s，期望 %s", keptReloaded.MonitorPath, kept.MonitorPath)
	}
	var removedTotal int64
	if err := db.Db.Model(&DirectoryUploadRule{}).Where("id = ?", removed.ID).Count(&removedTotal).Error; err != nil {
		t.Fatalf("统计被删除规则失败: %v", err)
	}
	if removedTotal != 0 {
		t.Fatalf("被移出最终集合的规则数量 = %d，期望 0", removedTotal)
	}
	var processedTotal int64
	if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("rule_id = ?", removed.ID).Count(&processedTotal).Error; err != nil {
		t.Fatalf("统计被删除规则处理记录失败: %v", err)
	}
	if processedTotal != 0 {
		t.Fatalf("被删除规则处理记录数量 = %d，期望 0", processedTotal)
	}
}

func TestGetEnabledDirectoryUploadRulesReturnsBoundAndStandaloneEnabledRules(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)

	syncPath := &SyncPath{
		AccountId:  3,
		SourceType: SourceType115,
		LocalPath:  filepath.Join(t.TempDir(), "enabled-strm"),
		RemotePath: "/enabled",
		BaseCid:    "enabled-root",
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}
	disabledRule := &DirectoryUploadRule{
		SyncPathId:     UintPtr(syncPath.ID),
		AccountId:      3,
		SourceType:     SourceType115,
		Enabled:        false,
		MonitorPath:    filepath.Join(t.TempDir(), "disabled-rule"),
		RemoteRootPath: "/enabled/disabled",
		RemoteRootId:   "disabled-upload",
		Recursive:      true,
	}
	enabledRule := &DirectoryUploadRule{
		SyncPathId:     UintPtr(syncPath.ID),
		AccountId:      3,
		SourceType:     SourceType115,
		Enabled:        true,
		MonitorPath:    filepath.Join(t.TempDir(), "enabled-rule"),
		RemoteRootPath: "/enabled/uploads",
		RemoteRootId:   "enabled-upload",
		Recursive:      true,
	}
	standaloneRule := &DirectoryUploadRule{
		SyncPathId:     nil,
		AccountId:      3,
		SourceType:     SourceType115,
		Enabled:        true,
		MonitorPath:    filepath.Join(t.TempDir(), "standalone-rule"),
		RemoteRootPath: "/standalone/uploads",
		RemoteRootId:   "standalone-upload",
		Recursive:      true,
	}
	for _, rule := range []*DirectoryUploadRule{disabledRule, enabledRule, standaloneRule} {
		if err := createDirectoryUploadRuleWithDB(db.Db, rule); err != nil {
			t.Fatalf("创建目录监控规则失败: %v", err)
		}
	}

	enabledRules, err := GetEnabledDirectoryUploadRules()
	if err != nil {
		t.Fatalf("查询启用目录监控规则失败: %v", err)
	}
	if len(enabledRules) != 2 || enabledRules[0].SyncPathIDValue() != syncPath.ID || enabledRules[1].SyncPathId != nil {
		t.Fatalf("启用规则 = %+v，期望返回绑定启用规则与独立启用规则", enabledRules)
	}
}

func TestSaveDirectoryUploadRuleRejectsDuplicateScope(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)

	syncPath := &SyncPath{
		AccountId:  3,
		SourceType: SourceType115,
		LocalPath:  "/strm",
		RemotePath: "/remote",
		BaseCid:    "remote-root",
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}

	rule := &DirectoryUploadRule{
		SyncPathId:     UintPtr(syncPath.ID),
		AccountId:      syncPath.AccountId,
		Enabled:        true,
		MonitorPath:    "/watch",
		RemoteRootPath: "/remote/uploads",
		RemoteRootId:   "upload-root",
	}
	if err := SaveDirectoryUploadRule(rule); err != nil {
		t.Fatalf("保存第一条目录监控上传规则失败: %v", err)
	}

	duplicate := &DirectoryUploadRule{
		SyncPathId:     UintPtr(syncPath.ID),
		AccountId:      syncPath.AccountId,
		Enabled:        false,
		MonitorPath:    "/watch",
		RemoteRootPath: "/remote/uploads",
		RemoteRootId:   "upload-root",
	}
	if err := SaveDirectoryUploadRule(duplicate); err == nil {
		t.Fatal("完全相同的目录监控上传规则应被拒绝")
	}
}

func TestDeleteSyncPathByIdDeletesDirectoryUploadRules(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)

	deletedSyncPath := &SyncPath{
		AccountId:  3,
		SourceType: SourceType115,
		LocalPath:  "/strm/deleted",
		RemotePath: "/remote/deleted",
		BaseCid:    "remote-deleted",
	}
	if err := db.Db.Create(deletedSyncPath).Error; err != nil {
		t.Fatalf("创建待删除同步目录失败: %v", err)
	}
	keptSyncPath := &SyncPath{
		AccountId:  3,
		SourceType: SourceType115,
		LocalPath:  "/strm/kept",
		RemotePath: "/remote/kept",
		BaseCid:    "remote-kept",
	}
	if err := db.Db.Create(keptSyncPath).Error; err != nil {
		t.Fatalf("创建保留同步目录失败: %v", err)
	}

	rules := []*DirectoryUploadRule{
		{
			SyncPathId:     UintPtr(deletedSyncPath.ID),
			AccountId:      3,
			Enabled:        true,
			MonitorPath:    "/watch/deleted",
			RemoteRootPath: "/remote/deleted/uploads",
			RemoteRootId:   "upload-deleted",
		},
		{
			SyncPathId:     UintPtr(keptSyncPath.ID),
			AccountId:      3,
			Enabled:        true,
			MonitorPath:    "/watch/kept",
			RemoteRootPath: "/remote/kept/uploads",
			RemoteRootId:   "upload-kept",
		},
	}
	if err := db.Db.Create(&rules).Error; err != nil {
		t.Fatalf("创建目录监控规则失败: %v", err)
	}

	if ok := DeleteSyncPathById(deletedSyncPath.ID); !ok {
		t.Fatal("删除同步目录应成功")
	}

	var deletedRuleCount int64
	if err := db.Db.Model(&DirectoryUploadRule{}).Where("sync_path_id = ?", deletedSyncPath.ID).Count(&deletedRuleCount).Error; err != nil {
		t.Fatalf("统计被删除同步目录的规则失败: %v", err)
	}
	if deletedRuleCount != 0 {
		t.Fatalf("被删除同步目录的目录监控规则数量 = %d，期望 0", deletedRuleCount)
	}
	var keptRuleCount int64
	if err := db.Db.Model(&DirectoryUploadRule{}).Where("sync_path_id = ?", keptSyncPath.ID).Count(&keptRuleCount).Error; err != nil {
		t.Fatalf("统计保留同步目录的规则失败: %v", err)
	}
	if keptRuleCount != 1 {
		t.Fatalf("保留同步目录的目录监控规则数量 = %d，期望 1", keptRuleCount)
	}
}

func TestDeleteSyncPathByIdDeletesDirectoryUploadProcessedFiles(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)

	deletedSyncPath := &SyncPath{
		AccountId:  3,
		SourceType: SourceType115,
		LocalPath:  "/strm/deleted",
		RemotePath: "/remote/deleted",
		BaseCid:    "remote-deleted",
	}
	if err := db.Db.Create(deletedSyncPath).Error; err != nil {
		t.Fatalf("创建待删除同步目录失败: %v", err)
	}
	keptSyncPath := &SyncPath{
		AccountId:  3,
		SourceType: SourceType115,
		LocalPath:  "/strm/kept",
		RemotePath: "/remote/kept",
		BaseCid:    "remote-kept",
	}
	if err := db.Db.Create(keptSyncPath).Error; err != nil {
		t.Fatalf("创建保留同步目录失败: %v", err)
	}
	records := []*DirectoryUploadProcessedFile{
		{SyncPathId: deletedSyncPath.ID, SourceKey: "deleted-sync-path-1", SourceFingerprint: "v1:1:1", Result: DirectoryUploadProcessedResultUploaded},
		{SyncPathId: deletedSyncPath.ID, SourceKey: "deleted-sync-path-2", SourceFingerprint: "v1:2:2", Result: DirectoryUploadProcessedResultQueued},
		{SyncPathId: keptSyncPath.ID, SourceKey: "kept-sync-path-1", SourceFingerprint: "v1:3:3", Result: DirectoryUploadProcessedResultRemoteExists},
	}
	if err := db.Db.Create(&records).Error; err != nil {
		t.Fatalf("创建 processed 记录失败: %v", err)
	}

	if ok := DeleteSyncPathById(deletedSyncPath.ID); !ok {
		t.Fatal("删除同步目录应成功")
	}

	var deletedProcessedCount int64
	if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("sync_path_id = ?", deletedSyncPath.ID).Count(&deletedProcessedCount).Error; err != nil {
		t.Fatalf("统计被删除同步目录的 processed 记录失败: %v", err)
	}
	if deletedProcessedCount != 0 {
		t.Fatalf("被删除同步目录的 processed 记录数量 = %d，期望 0", deletedProcessedCount)
	}
	var keptProcessedCount int64
	if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("sync_path_id = ?", keptSyncPath.ID).Count(&keptProcessedCount).Error; err != nil {
		t.Fatalf("统计保留同步目录的 processed 记录失败: %v", err)
	}
	if keptProcessedCount != 1 {
		t.Fatalf("保留同步目录的 processed 记录数量 = %d，期望 1", keptProcessedCount)
	}
}

func TestDeleteSyncPathActionDeletePreservesUnboundAndReboundRuleProcessedFiles(t *testing.T) {
	t.Run("解绑规则后删除原同步目录仅删除仍绑定规则及无主账本", func(t *testing.T) {
		prevDB := db.Db
		t.Cleanup(func() { db.Db = prevDB })
		setupDirectoryUploadRuleTestDB(t)

		syncPathX := &SyncPath{
			AccountId:  3,
			SourceType: SourceType115,
			LocalPath:  filepath.Join(t.TempDir(), "strm-x"),
			RemotePath: "/remote",
			BaseCid:    "cid-remote",
		}
		if err := db.Db.Create(syncPathX).Error; err != nil {
			t.Fatalf("创建同步目录 X 失败: %v", err)
		}

		ruleA := &DirectoryUploadRule{
			SyncPathId:     UintPtr(syncPathX.ID),
			AccountId:      3,
			SourceType:     SourceType115,
			Enabled:        true,
			MonitorPath:    filepath.Join(t.TempDir(), "watch-a"),
			RemoteRootPath: "/remote/a",
			RemoteRootId:   "cid-a",
			Recursive:      true,
			StrmEnabled:    true,
		}
		ruleB := &DirectoryUploadRule{
			SyncPathId:     UintPtr(syncPathX.ID),
			AccountId:      3,
			SourceType:     SourceType115,
			Enabled:        true,
			MonitorPath:    filepath.Join(t.TempDir(), "watch-b"),
			RemoteRootPath: "/remote/b",
			RemoteRootId:   "cid-b",
			Recursive:      true,
			StrmEnabled:    true,
		}
		for _, r := range []*DirectoryUploadRule{ruleA, ruleB} {
			if err := CreateDirectoryUploadRule(r); err != nil {
				t.Fatalf("创建规则失败: %v", err)
			}
		}

		records := []*DirectoryUploadProcessedFile{
			{RuleId: ruleA.ID, SyncPathId: syncPathX.ID, AccountId: 3, SourceKey: "unbind-a-1", SourceFingerprint: "v1:1:1", Result: DirectoryUploadProcessedResultUploaded},
			{RuleId: ruleB.ID, SyncPathId: syncPathX.ID, AccountId: 3, SourceKey: "unbind-b-1", SourceFingerprint: "v1:2:2", Result: DirectoryUploadProcessedResultUploaded},
			{RuleId: 0, SyncPathId: syncPathX.ID, AccountId: 3, SourceKey: "unbind-orphan-1", SourceFingerprint: "v1:3:3", Result: DirectoryUploadProcessedResultUploaded},
		}
		if err := db.Db.Create(&records).Error; err != nil {
			t.Fatalf("创建处理账本失败: %v", err)
		}

		unboundA, err := UnbindDirectoryUploadRuleSyncPath(ruleA.ID)
		if err != nil {
			t.Fatalf("解绑规则 A 失败: %v", err)
		}
		if unboundA.SyncPathId != nil {
			t.Fatalf("解绑后规则 A sync_path_id = %v，期望 nil", unboundA.SyncPathId)
		}

		if err := DeleteSyncPathWithDirectoryUploadAction(context.Background(), syncPathX.ID, DirectoryUploadDeleteActionDelete, nil); err != nil {
			t.Fatalf("删除同步目录 X 失败: %v", err)
		}

		var ruleACount, ruleBCount int64
		if err := db.Db.Model(&DirectoryUploadRule{}).Where("id = ?", ruleA.ID).Count(&ruleACount).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&DirectoryUploadRule{}).Where("id = ?", ruleB.ID).Count(&ruleBCount).Error; err != nil {
			t.Fatal(err)
		}
		if ruleACount != 1 || ruleBCount != 0 {
			t.Fatalf("删除目录 X 后规则存活数 A=%d B=%d，期望 A=1 B=0", ruleACount, ruleBCount)
		}

		var processedA, processedB, processedOrphan int64
		if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("rule_id = ?", ruleA.ID).Count(&processedA).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("rule_id = ?", ruleB.ID).Count(&processedB).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("source_key = ?", "unbind-orphan-1").Count(&processedOrphan).Error; err != nil {
			t.Fatal(err)
		}
		if processedA != 1 || processedB != 0 || processedOrphan != 0 {
			t.Fatalf("删除目录 X 后账本数 A=%d B=%d orphan=%d，期望 A=1 B=0 orphan=0", processedA, processedB, processedOrphan)
		}
	})

	for _, withRemainingRuleB := range []bool{true, false} {
		name := "改绑规则后删除原同步目录_原目录无剩余规则"
		if withRemainingRuleB {
			name = "改绑规则后删除原同步目录_原目录仍有其他规则B"
		}
		t.Run(name, func(t *testing.T) {
			prevDB := db.Db
			t.Cleanup(func() { db.Db = prevDB })
			setupDirectoryUploadRuleTestDB(t)

			syncPathX := &SyncPath{
				AccountId:  3,
				SourceType: SourceType115,
				LocalPath:  filepath.Join(t.TempDir(), "strm-x"),
				RemotePath: "/remote",
				BaseCid:    "cid-remote-x",
			}
			syncPathY := &SyncPath{
				AccountId:  3,
				SourceType: SourceType115,
				LocalPath:  filepath.Join(t.TempDir(), "strm-y"),
				RemotePath: "/remote/a",
				BaseCid:    "cid-remote-y",
			}
			for _, sp := range []*SyncPath{syncPathX, syncPathY} {
				if err := db.Db.Create(sp).Error; err != nil {
					t.Fatalf("创建同步目录失败: %v", err)
				}
			}

			ruleA := &DirectoryUploadRule{
				SyncPathId:     UintPtr(syncPathX.ID),
				AccountId:      3,
				SourceType:     SourceType115,
				Enabled:        true,
				MonitorPath:    filepath.Join(t.TempDir(), "watch-a"),
				RemoteRootPath: "/remote/a",
				RemoteRootId:   "cid-a",
				Recursive:      true,
				StrmEnabled:    true,
			}
			if err := CreateDirectoryUploadRule(ruleA); err != nil {
				t.Fatalf("创建规则 A 失败: %v", err)
			}

			records := []*DirectoryUploadProcessedFile{
				{RuleId: ruleA.ID, SyncPathId: syncPathX.ID, AccountId: 3, SourceKey: "rebind-a-1", SourceFingerprint: "v1:10:10", Result: DirectoryUploadProcessedResultUploaded},
				{RuleId: 0, SyncPathId: syncPathX.ID, AccountId: 3, SourceKey: "rebind-orphan-1", SourceFingerprint: "v1:30:30", Result: DirectoryUploadProcessedResultUploaded},
			}
			var ruleB *DirectoryUploadRule
			if withRemainingRuleB {
				ruleB = &DirectoryUploadRule{
					SyncPathId:     UintPtr(syncPathX.ID),
					AccountId:      3,
					SourceType:     SourceType115,
					Enabled:        true,
					MonitorPath:    filepath.Join(t.TempDir(), "watch-b"),
					RemoteRootPath: "/remote/b",
					RemoteRootId:   "cid-b",
					Recursive:      true,
					StrmEnabled:    true,
				}
				if err := CreateDirectoryUploadRule(ruleB); err != nil {
					t.Fatalf("创建规则 B 失败: %v", err)
				}
				records = append(records, &DirectoryUploadProcessedFile{
					RuleId:            ruleB.ID,
					SyncPathId:        syncPathX.ID,
					AccountId:         3,
					SourceKey:         "rebind-b-1",
					SourceFingerprint: "v1:20:20",
					Result:            DirectoryUploadProcessedResultUploaded,
				})
			}
			if err := db.Db.Create(&records).Error; err != nil {
				t.Fatalf("创建处理账本失败: %v", err)
			}

			reboundA, err := BindDirectoryUploadRuleSyncPath(ruleA.ID, syncPathY.ID)
			if err != nil {
				t.Fatalf("改绑规则 A 到目录 Y 失败: %v", err)
			}
			if reboundA.SyncPathIDValue() != syncPathY.ID {
				t.Fatalf("改绑后规则 A sync_path_id = %d，期望 %d", reboundA.SyncPathIDValue(), syncPathY.ID)
			}

			if err := DeleteSyncPathWithDirectoryUploadAction(context.Background(), syncPathX.ID, DirectoryUploadDeleteActionDelete, nil); err != nil {
				t.Fatalf("删除原同步目录 X 失败: %v", err)
			}

			reloadedA, err := GetDirectoryUploadRuleByID(ruleA.ID)
			if err != nil {
				t.Fatalf("规则 A 不应被删除: %v", err)
			}
			if reloadedA.SyncPathIDValue() != syncPathY.ID {
				t.Fatalf("规则 A 绑定关系受损: got %d want %d", reloadedA.SyncPathIDValue(), syncPathY.ID)
			}

			var processedA, processedOrphan int64
			if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("rule_id = ?", ruleA.ID).Count(&processedA).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("source_key = ?", "rebind-orphan-1").Count(&processedOrphan).Error; err != nil {
				t.Fatal(err)
			}
			if processedA != 1 || processedOrphan != 0 {
				t.Fatalf("删除原目录 X 后账本数 A=%d orphan=%d，期望 A=1 orphan=0", processedA, processedOrphan)
			}

			if ruleB != nil {
				var ruleBCount, processedB int64
				if err := db.Db.Model(&DirectoryUploadRule{}).Where("id = ?", ruleB.ID).Count(&ruleBCount).Error; err != nil {
					t.Fatal(err)
				}
				if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("rule_id = ?", ruleB.ID).Count(&processedB).Error; err != nil {
					t.Fatal(err)
				}
				if ruleBCount != 0 || processedB != 0 {
					t.Fatalf("规则 B 及其账本应被删除，实际 ruleB=%d processedB=%d", ruleBCount, processedB)
				}
			}
		})
	}
}

func TestDirectoryUploadRuleValidateWithSyncPath(t *testing.T) {
	tests := []struct {
		name     string
		rule     DirectoryUploadRule
		syncPath SyncPath
		wantErr  bool
	}{
		{
			name: "合法规则通过校验",
			rule: DirectoryUploadRule{
				MonitorPath:    "/watch",
				RemoteRootPath: "/remote/uploads",
				RemoteRootId:   "uploads",
			},
			syncPath: SyncPath{
				LocalPath:  "/strm",
				RemotePath: "/remote",
			},
		},
		{
			name: "监控目录等于 STRM 本地目录时拒绝",
			rule: DirectoryUploadRule{
				MonitorPath:    "/strm",
				RemoteRootPath: "/remote/uploads",
			},
			syncPath: SyncPath{
				LocalPath:  "/strm",
				RemotePath: "/remote",
			},
			wantErr: true,
		},
		{
			name: "远端上传根目录不在同步远端目录下时拒绝",
			rule: DirectoryUploadRule{
				MonitorPath:    "/watch",
				RemoteRootPath: "/other/uploads",
			},
			syncPath: SyncPath{
				LocalPath:  "/strm",
				RemotePath: "/remote",
			},
			wantErr: true,
		},
		{
			name: "远端上传根目录 ID 为空时拒绝",
			rule: DirectoryUploadRule{
				MonitorPath:    "/watch",
				RemoteRootPath: "/remote/uploads",
			},
			syncPath: SyncPath{
				LocalPath:  "/strm",
				RemotePath: "/remote",
			},
			wantErr: true,
		},
		{
			name: "百度网盘绑定规则初始未填 SourceType 且 RemoteRootId 为空时通过",
			rule: DirectoryUploadRule{
				MonitorPath:    "/watch",
				RemoteRootPath: "/apps/media/uploads",
				RemoteRootId:   "",
			},
			syncPath: SyncPath{
				SourceType: SourceTypeBaiduPan,
				LocalPath:  "/strm",
				RemotePath: "/apps/media",
			},
			wantErr: false,
		},
		{
			name: "OpenList 绑定规则初始未填 SourceType 且 RemoteRootId 为空时通过",
			rule: DirectoryUploadRule{
				MonitorPath:    "/watch",
				RemoteRootPath: "/alist/media/uploads",
				RemoteRootId:   "",
			},
			syncPath: SyncPath{
				SourceType: SourceTypeOpenList,
				LocalPath:  "/strm",
				RemotePath: "/alist/media",
			},
			wantErr: false,
		},
		{
			name: "115 绑定规则初始未填 SourceType 且 RemoteRootId 为空时拒绝",
			rule: DirectoryUploadRule{
				MonitorPath:    "/watch",
				RemoteRootPath: "/remote/uploads",
				RemoteRootId:   "",
			},
			syncPath: SyncPath{
				SourceType: SourceType115,
				LocalPath:  "/strm",
				RemotePath: "/remote",
			},
			wantErr: true,
		},
		{
			name: "115 绑定规则显式 SourceType 且 RemoteRootId 为空时拒绝",
			rule: DirectoryUploadRule{
				SourceType:     SourceType115,
				MonitorPath:    "/watch",
				RemoteRootPath: "/remote/uploads",
				RemoteRootId:   "",
			},
			syncPath: SyncPath{
				SourceType: SourceType115,
				LocalPath:  "/strm",
				RemotePath: "/remote",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.rule.ValidateWithSyncPath(&tt.syncPath)
			if tt.wantErr && err == nil {
				t.Fatal("期望校验失败，实际返回 nil")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("期望校验通过，实际错误: %v", err)
			}
		})
	}
}

func TestIndependentDirectoryUploadRuleCRUDAndValidation(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)
	if err := db.Db.AutoMigrate(&Account{}, &Settings{}); err != nil {
		t.Fatal(err)
	}
	account := &Account{Name: "115-main", SourceType: SourceType115}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}

	watchPure := filepath.Join(t.TempDir(), "pure-upload")
	pureRule := &DirectoryUploadRule{
		AccountId:                account.ID,
		SourceType:               SourceType115,
		Name:                     "纯上传任务",
		Enabled:                  true,
		MonitorPath:              watchPure,
		RemoteRootPath:           "/remote/pure",
		RemoteRootId:             "cid-pure",
		Recursive:                true,
		StrmEnabled:              false,
		DeleteSourceAfterSuccess: true,
		RefreshMediaServers:      false,
	}
	if err := CreateDirectoryUploadRule(pureRule); err != nil {
		t.Fatalf("创建未绑定纯上传规则失败: %v", err)
	}
	loadedPure, err := GetDirectoryUploadRuleByID(pureRule.ID)
	if err != nil {
		t.Fatalf("读取纯上传规则失败: %v", err)
	}
	if loadedPure.SyncPathId != nil || loadedPure.StrmEnabled || !loadedPure.DeleteSourceAfterSuccess || loadedPure.RefreshMediaServers {
		t.Fatalf("纯上传规则布尔值未正确落库：%+v", loadedPure)
	}

	// 未绑定规则启用 STRM 但未填写 local_strm_path 应被校验拒绝。
	missingStrmRoot := &DirectoryUploadRule{
		AccountId:      account.ID,
		SourceType:     SourceType115,
		Enabled:        true,
		MonitorPath:    filepath.Join(t.TempDir(), "unbound-strm-missing"),
		RemoteRootPath: "/remote/unbound",
		RemoteRootId:   "cid-unbound",
		StrmEnabled:    true,
	}
	if err := CreateDirectoryUploadRule(missingStrmRoot); err == nil {
		t.Fatal("未绑定规则开启 strm_enabled 且缺少 local_strm_path 时应校验失败")
	}

	// 填写 local_strm_path 后创建未绑定 STRM 规则应成功。
	watchStrm := filepath.Join(t.TempDir(), "unbound-strm-watch")
	localStrm := filepath.Join(t.TempDir(), "unbound-strm-out")
	strmRule := &DirectoryUploadRule{
		AccountId:           account.ID,
		SourceType:          SourceType115,
		Name:                "独立 STRM 规则",
		Enabled:             true,
		MonitorPath:         watchStrm,
		RemoteRootPath:      "/remote/unbound-strm",
		RemoteRootId:        "cid-unbound-strm",
		Recursive:           true,
		StrmEnabled:         true,
		LocalStrmPath:       localStrm,
		StrmBaseURL:         "http://127.0.0.1:12333",
		RefreshMediaServers: true,
	}
	if err := CreateDirectoryUploadRule(strmRule); err != nil {
		t.Fatalf("创建未绑定 STRM 规则失败: %v", err)
	}

	// 监控目录重叠校验应拒绝跨规则重叠。
	overlapRule := &DirectoryUploadRule{
		AccountId:      account.ID,
		SourceType:     SourceType115,
		Enabled:        true,
		MonitorPath:    filepath.Join(watchPure, "nested"),
		RemoteRootPath: "/remote/overlap",
		RemoteRootId:   "cid-overlap",
		StrmEnabled:    false,
	}
	if err := CreateDirectoryUploadRule(overlapRule); err == nil {
		t.Fatal("跨规则重叠监控目录应被拒绝")
	}

	// ListDirectoryUploadRules 过滤条件验证。
	unboundTrue := true
	unboundRules, err := ListDirectoryUploadRules(&DirectoryUploadRuleFilter{Unbound: &unboundTrue})
	if err != nil || len(unboundRules) != 2 {
		t.Fatalf("查询未绑定规则失败：len=%d err=%v", len(unboundRules), err)
	}

	// UpdateDirectoryUploadRule 验证禁用规则可持久保存。
	loadedPure.Enabled = false
	loadedPure.Name = "纯上传任务-已更新"
	if err := UpdateDirectoryUploadRule(loadedPure); err != nil {
		t.Fatalf("更新规则失败: %v", err)
	}
	enabledTrue := true
	enabledRules, err := ListDirectoryUploadRules(&DirectoryUploadRuleFilter{Enabled: &enabledTrue})
	if err != nil || len(enabledRules) != 1 || enabledRules[0].ID != strmRule.ID {
		t.Fatalf("启用过滤结果异常：len=%d err=%v", len(enabledRules), err)
	}

	// DeleteDirectoryUploadRule 验证级联清理 processed 记录。
	if err := db.Db.Create(&DirectoryUploadProcessedFile{
		RuleId:    pureRule.ID,
		AccountId: account.ID,
		SourceKey: "delete-rule-processed-key",
		Result:    DirectoryUploadProcessedResultUploaded,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DeleteDirectoryUploadRule(pureRule.ID); err != nil {
		t.Fatalf("删除规则失败: %v", err)
	}
	var processedCount int64
	if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("rule_id = ?", pureRule.ID).Count(&processedCount).Error; err != nil {
		t.Fatal(err)
	}
	if processedCount != 0 {
		t.Fatalf("删除规则后应级联清理 processed 记录，剩余=%d", processedCount)
	}
}

func TestBindAndUnbindDirectoryUploadRulePreservesProcessedAndSnapshotsSyncPath(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)
	syncPath := &SyncPath{
		AccountId:  7,
		SourceType: SourceType115,
		LocalPath:  filepath.Join(t.TempDir(), "strm-root"),
		RemotePath: "/remote",
		BaseCid:    "cid-root",
		SyncPathStrm: SyncPathStrm{
			StrmBaseUrl: "http://media.local:12333",
			AddPath:     1,
			VideoExt:    `[".mkv",".mp4"]`,
			MetaExt:     `[".nfo"]`,
		},
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatal(err)
	}

	rule := &DirectoryUploadRule{
		SyncPathId:          UintPtr(syncPath.ID),
		AccountId:           syncPath.AccountId,
		SourceType:          SourceType115,
		Enabled:             true,
		MonitorPath:         filepath.Join(t.TempDir(), "watch"),
		RemoteRootPath:      "/remote/uploads",
		RemoteRootId:        "cid-uploads",
		Recursive:           true,
		StrmEnabled:         true,
		RefreshMediaServers: true,
	}
	if err := CreateDirectoryUploadRule(rule); err != nil {
		t.Fatalf("创建绑定规则失败: %v", err)
	}
	scopeHash := BuildDirectoryUploadScopeHash(rule)
	processed := &DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        syncPath.ID,
		AccountId:         rule.AccountId,
		ScopeHash:         scopeHash,
		SourceKey:         BuildDirectoryUploadSourceKey(scopeHash, "movie.mkv"),
		RelativePath:      "movie.mkv",
		SourceFingerprint: "v1:100:200",
		Result:            DirectoryUploadProcessedResultUploaded,
	}
	if err := db.Db.Create(processed).Error; err != nil {
		t.Fatal(err)
	}

	// Unbind：设置 sync_path_id = NULL，拷贝 SyncPath 参数快照，且绝不删除 processed 记录。
	unbound, err := UnbindDirectoryUploadRuleSyncPath(rule.ID)
	if err != nil {
		t.Fatalf("解绑规则失败: %v", err)
	}
	if unbound.SyncPathId != nil {
		t.Fatalf("解绑后 sync_path_id=%v，期望 nil", unbound.SyncPathId)
	}
	if unbound.LocalStrmPath != syncPath.LocalPath || unbound.StrmBaseURL != syncPath.StrmBaseUrl || unbound.VideoExtsJSON != syncPath.VideoExt {
		t.Fatalf("解绑未拷贝同步目录参数快照：got=(local=%q base=%q video=%q)", unbound.LocalStrmPath, unbound.StrmBaseURL, unbound.VideoExtsJSON)
	}
	var count int64
	if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("rule_id = ?", rule.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("解绑不应删除 processed 记录，got=%d", count)
	}

	// Rebind 回同账号同步目录：保持 processed 记录完好。
	rebound, err := BindDirectoryUploadRuleSyncPath(rule.ID, syncPath.ID)
	if err != nil {
		t.Fatalf("重新绑定规则失败: %v", err)
	}
	if rebound.SyncPathIDValue() != syncPath.ID {
		t.Fatalf("重绑后 sync_path_id=%d，期望 %d", rebound.SyncPathIDValue(), syncPath.ID)
	}
	if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("rule_id = ?", rule.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("重绑不应删除 processed 记录，got=%d", count)
	}

	// 账号不一致的同步目录应拒绝绑定。
	otherSyncPath := &SyncPath{
		AccountId:  999,
		SourceType: SourceType115,
		LocalPath:  filepath.Join(t.TempDir(), "other-strm"),
		RemotePath: "/remote",
		BaseCid:    "cid-other",
	}
	if err := db.Db.Create(otherSyncPath).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := BindDirectoryUploadRuleSyncPath(rule.ID, otherSyncPath.ID); err == nil {
		t.Fatal("跨账号绑定同步目录应失败")
	}
}

func TestDeleteSyncPathWithDirectoryUploadActionDetachAndDelete(t *testing.T) {
	t.Run("detach保留规则并拷贝快照且不删processed", func(t *testing.T) {
		setupDirectoryUploadRuleTestDB(t)
		syncPath := &SyncPath{
			AccountId:  2,
			SourceType: SourceType115,
			LocalPath:  filepath.Join(t.TempDir(), "strm-detach"),
			RemotePath: "/remote",
			BaseCid:    "cid-root",
			SyncPathStrm: SyncPathStrm{
				StrmBaseUrl: "http://127.0.0.1:12333",
				VideoExt:    `[".mkv"]`,
			},
		}
		if err := db.Db.Create(syncPath).Error; err != nil {
			t.Fatal(err)
		}
		rule := &DirectoryUploadRule{
			SyncPathId:     UintPtr(syncPath.ID),
			AccountId:      syncPath.AccountId,
			SourceType:     SourceType115,
			Enabled:        true,
			MonitorPath:    filepath.Join(t.TempDir(), "watch-detach"),
			RemoteRootPath: "/remote/uploads",
			RemoteRootId:   "cid-uploads",
			Recursive:      true,
			StrmEnabled:    true,
		}
		if err := CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
		scope := BuildDirectoryUploadScopeHash(rule)
		if err := db.Db.Create(&DirectoryUploadProcessedFile{
			RuleId:       rule.ID,
			SyncPathId:   syncPath.ID,
			AccountId:    rule.AccountId,
			ScopeHash:    scope,
			SourceKey:    BuildDirectoryUploadSourceKey(scope, "a.mkv"),
			RelativePath: "a.mkv",
			Result:       DirectoryUploadProcessedResultUploaded,
		}).Error; err != nil {
			t.Fatal(err)
		}

		if err := DeleteSyncPathWithDirectoryUploadAction(context.Background(), syncPath.ID, DirectoryUploadDeleteActionDetach, nil); err != nil {
			t.Fatalf("detach 删除同步目录失败: %v", err)
		}
		var sp SyncPath
		if err := db.Db.First(&sp, syncPath.ID).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("同步目录应已删除，err=%v", err)
		}
		detached, err := GetDirectoryUploadRuleByID(rule.ID)
		if err != nil {
			t.Fatalf("detach 后规则应仍存在: %v", err)
		}
		if detached.SyncPathId != nil || detached.LocalStrmPath != syncPath.LocalPath {
			t.Fatalf("detach 后规则状态异常：sync_path_id=%v local_strm_path=%q", detached.SyncPathId, detached.LocalStrmPath)
		}
		var processedCount int64
		if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("rule_id = ?", rule.ID).Count(&processedCount).Error; err != nil {
			t.Fatal(err)
		}
		if processedCount != 1 {
			t.Fatalf("detach 后 processed 记录应保留，got=%d", processedCount)
		}
	})

	t.Run("delete级联删除规则与processed", func(t *testing.T) {
		setupDirectoryUploadRuleTestDB(t)
		syncPath := &SyncPath{
			AccountId:  2,
			SourceType: SourceType115,
			LocalPath:  filepath.Join(t.TempDir(), "strm-delete"),
			RemotePath: "/remote",
			BaseCid:    "cid-root",
		}
		if err := db.Db.Create(syncPath).Error; err != nil {
			t.Fatal(err)
		}
		rule := &DirectoryUploadRule{
			SyncPathId:     UintPtr(syncPath.ID),
			AccountId:      syncPath.AccountId,
			SourceType:     SourceType115,
			Enabled:        true,
			MonitorPath:    filepath.Join(t.TempDir(), "watch-delete"),
			RemoteRootPath: "/remote/uploads",
			RemoteRootId:   "cid-uploads",
			Recursive:      true,
			StrmEnabled:    true,
		}
		if err := CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
		scope := BuildDirectoryUploadScopeHash(rule)
		if err := db.Db.Create(&DirectoryUploadProcessedFile{
			RuleId:       rule.ID,
			SyncPathId:   syncPath.ID,
			AccountId:    rule.AccountId,
			ScopeHash:    scope,
			SourceKey:    BuildDirectoryUploadSourceKey(scope, "b.mkv"),
			RelativePath: "b.mkv",
			Result:       DirectoryUploadProcessedResultUploaded,
		}).Error; err != nil {
			t.Fatal(err)
		}

		if err := DeleteSyncPathWithDirectoryUploadAction(context.Background(), syncPath.ID, DirectoryUploadDeleteActionDelete, nil); err != nil {
			t.Fatalf("delete 删除同步目录失败: %v", err)
		}
		if _, err := GetDirectoryUploadRuleByID(rule.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("delete 模式应删除关联规则，err=%v", err)
		}
		var processedCount int64
		if err := db.Db.Model(&DirectoryUploadProcessedFile{}).Where("rule_id = ?", rule.ID).Count(&processedCount).Error; err != nil {
			t.Fatal(err)
		}
		if processedCount != 0 {
			t.Fatalf("delete 模式应级联清理 processed 记录，剩余=%d", processedCount)
		}
	})

	t.Run("非法动作被拒绝", func(t *testing.T) {
		if _, err := ParseDirectoryUploadDeleteAction("invalid-action"); err == nil {
			t.Fatal("非法 directory_upload_action 应返回错误")
		}
		if action, err := ParseDirectoryUploadDeleteAction(""); err != nil || action != DirectoryUploadDeleteActionDetach {
			t.Fatalf("空动作应默认 detach：action=%q err=%v", action, err)
		}
	})
}

func TestDirectoryUploadRuleValidateWithSyncPathRejectsRecursiveStrmContainment(t *testing.T) {
	monitor := filepath.Join(t.TempDir(), "watch")
	nestedStrm := filepath.Join(monitor, "strm-out")

	boundRecursive := &DirectoryUploadRule{
		MonitorPath:    monitor,
		RemoteRootPath: "/remote/uploads",
		RemoteRootId:   "cid-uploads",
		Recursive:      true,
		StrmEnabled:    true,
	}
	err := boundRecursive.ValidateWithSyncPath(&SyncPath{
		LocalPath:  nestedStrm,
		RemotePath: "/remote",
	})
	if !errors.Is(err, ErrDirectoryUploadValidation) {
		t.Fatalf("绑定规则开启递归监控且 STRM 本地输出位于监控目录内应返回校验错误，实际: %v", err)
	}
	if err.Error() != "STRM 本地输出目录不能位于递归监控目录内" {
		t.Fatalf("错误文案应保持清晰：%q", err.Error())
	}

	// 关闭递归或关闭 STRM 生成时允许（只要不完全相等）。
	nonRecursive := *boundRecursive
	nonRecursive.Recursive = false
	if err := nonRecursive.ValidateWithSyncPath(&SyncPath{LocalPath: nestedStrm, RemotePath: "/remote"}); err != nil {
		t.Fatalf("关闭递归时允许子目录作为 STRM 输出目录，实际错误: %v", err)
	}
	pureUpload := *boundRecursive
	pureUpload.StrmEnabled = false
	if err := pureUpload.ValidateWithSyncPath(&SyncPath{LocalPath: nestedStrm, RemotePath: "/remote"}); err != nil {
		t.Fatalf("纯上传模式（strm_enabled=false）允许同步目录位于监控子目录内，实际错误: %v", err)
	}
}

func TestSnapshotSyncPathUpdatesLocalStrmPathOnUnbindAndDetach(t *testing.T) {
	for _, mode := range []string{"unbind", "detach"} {
		t.Run(mode, func(t *testing.T) {
			setupDirectoryUploadRuleTestDB(t)
			v1Local := filepath.Join(t.TempDir(), "strm-v1")
			v2Local := filepath.Join(t.TempDir(), "strm-v2")
			syncPath := &SyncPath{
				AccountId:  9,
				SourceType: SourceType115,
				LocalPath:  v1Local,
				RemotePath: "/remote",
				BaseCid:    "cid-root",
			}
			if err := db.Db.Create(syncPath).Error; err != nil {
				t.Fatal(err)
			}
			rule := &DirectoryUploadRule{
				SyncPathId:     UintPtr(syncPath.ID),
				AccountId:      syncPath.AccountId,
				SourceType:     SourceType115,
				Enabled:        true,
				MonitorPath:    filepath.Join(t.TempDir(), "watch"),
				RemoteRootPath: "/remote/uploads",
				RemoteRootId:   "cid-uploads",
				Recursive:      true,
				StrmEnabled:    true,
			}
			if err := CreateDirectoryUploadRule(rule); err != nil {
				t.Fatal(err)
			}
			if rule.LocalStrmPath != v1Local {
				t.Fatalf("初始绑定规则 LocalStrmPath=%q，期望 %q", rule.LocalStrmPath, v1Local)
			}

			// 修改 SyncPath.LocalPath 为 v2，再解绑或 detach：必须复制最新 v2 路径而非陈旧 v1 路径。
			if err := db.Db.Model(syncPath).Update("local_path", v2Local).Error; err != nil {
				t.Fatal(err)
			}
			if mode == "unbind" {
				updated, err := UnbindDirectoryUploadRuleSyncPath(rule.ID)
				if err != nil {
					t.Fatal(err)
				}
				if updated.LocalStrmPath != v2Local {
					t.Fatalf("Unbind 后 LocalStrmPath=%q，期望最新 %q", updated.LocalStrmPath, v2Local)
				}
			} else {
				if err := DeleteSyncPathWithDirectoryUploadAction(context.Background(), syncPath.ID, DirectoryUploadDeleteActionDetach, nil); err != nil {
					t.Fatal(err)
				}
				detached, err := GetDirectoryUploadRuleByID(rule.ID)
				if err != nil {
					t.Fatal(err)
				}
				if detached.LocalStrmPath != v2Local {
					t.Fatalf("Detach 后 LocalStrmPath=%q，期望最新 %q", detached.LocalStrmPath, v2Local)
				}
			}
		})
	}
}

func TestUpdateDirectoryUploadRulePreservesCreatedAtAndMissingSyncPathWrapsNotFound(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)

	rule := &DirectoryUploadRule{
		AccountId:           7,
		SourceType:          SourceType115,
		Name:                "created-at-check",
		Enabled:             true,
		MonitorPath:         filepath.Join(t.TempDir(), "watch"),
		RemoteRootPath:      "/remote/watch",
		RemoteRootId:        "cid-watch",
		Recursive:           true,
		StrmEnabled:         false,
		RefreshMediaServers: false,
	}
	if err := CreateDirectoryUploadRule(rule); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(rule).UpdateColumn("created_at", int64(1700001234)).Error; err != nil {
		t.Fatal(err)
	}

	// 调用方构造新结构体且 CreatedAt == 0 时，更新必须保留原 CreatedAt。
	updatePayload := &DirectoryUploadRule{
		BaseModel:           BaseModel{ID: rule.ID, CreatedAt: 0},
		AccountId:           rule.AccountId,
		SourceType:          rule.SourceType,
		Name:                "created-at-check-updated",
		Enabled:             false,
		MonitorPath:         rule.MonitorPath,
		RemoteRootPath:      rule.RemoteRootPath,
		RemoteRootId:        rule.RemoteRootId,
		Recursive:           false,
		StrmEnabled:         false,
		RefreshMediaServers: false,
	}
	if err := UpdateDirectoryUploadRule(updatePayload); err != nil {
		t.Fatalf("UpdateDirectoryUploadRule 失败: %v", err)
	}
	reloaded, err := GetDirectoryUploadRuleByID(rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.CreatedAt != 1700001234 {
		t.Fatalf("更新后 CreatedAt=%d，期望保留 1700001234", reloaded.CreatedAt)
	}

	// 缺失 sync_path_id 时必须包装 gorm.ErrRecordNotFound，供控制器稳定返回 404。
	missingSyncPathRule := &DirectoryUploadRule{
		SyncPathId:     UintPtr(999999),
		AccountId:      7,
		SourceType:     SourceType115,
		MonitorPath:    filepath.Join(t.TempDir(), "missing-sp"),
		RemoteRootPath: "/remote/missing",
		RemoteRootId:   "cid-missing",
	}
	err = CreateDirectoryUploadRule(missingSyncPathRule)
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("缺失同步目录应包装 gorm.ErrRecordNotFound，实际: %v", err)
	}
}

func TestDirectoryUploadRuleValidateStandaloneRejectsLocalAndChecksAccountSourceType(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)
	if err := db.Db.AutoMigrate(&Account{}); err != nil {
		t.Fatal(err)
	}

	localRule := &DirectoryUploadRule{
		SourceType:     SourceTypeLocal,
		MonitorPath:    filepath.Join(t.TempDir(), "local-watch"),
		RemoteRootPath: "/remote/local",
	}
	if err := localRule.ValidateStandalone(); !errors.Is(err, ErrDirectoryUploadValidation) {
		t.Fatalf("ValidateStandalone 应拒绝 local 来源，实际: %v", err)
	}

	localSyncPath := &SyncPath{
		SourceType: SourceTypeLocal,
		LocalPath:  filepath.Join(t.TempDir(), "local-strm"),
		RemotePath: "/remote",
	}
	boundLocalRule := &DirectoryUploadRule{
		SourceType:     SourceTypeLocal,
		MonitorPath:    filepath.Join(t.TempDir(), "bound-local-watch"),
		RemoteRootPath: "/remote/sub",
	}
	if err := boundLocalRule.ValidateWithSyncPath(localSyncPath); !errors.Is(err, ErrDirectoryUploadValidation) {
		t.Fatalf("ValidateWithSyncPath 应拒绝 local 来源，实际: %v", err)
	}

	baiduAccount := &Account{Name: "baidu-main", SourceType: SourceTypeBaiduPan}
	if err := db.Db.Create(baiduAccount).Error; err != nil {
		t.Fatal(err)
	}
	openListAccount := &Account{Name: "openlist-main", SourceType: SourceTypeOpenList}
	if err := db.Db.Create(openListAccount).Error; err != nil {
		t.Fatal(err)
	}
	localAccount := &Account{Name: "local-account", SourceType: SourceTypeLocal}
	if err := db.Db.Create(localAccount).Error; err != nil {
		t.Fatal(err)
	}

	// 账号不存在应包装 gorm.ErrRecordNotFound。
	missingAccountRule := &DirectoryUploadRule{
		AccountId:      999999,
		SourceType:     SourceTypeBaiduPan,
		MonitorPath:    filepath.Join(t.TempDir(), "missing-account"),
		RemoteRootPath: "/apps/media",
	}
	if err := CreateDirectoryUploadRule(missingAccountRule); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("缺失账号应返回 gorm.ErrRecordNotFound，实际: %v", err)
	}

	// 账号类型与规则类型不一致应返回校验错误。
	mismatchRule := &DirectoryUploadRule{
		AccountId:      baiduAccount.ID,
		SourceType:     SourceTypeOpenList,
		MonitorPath:    filepath.Join(t.TempDir(), "mismatch"),
		RemoteRootPath: "/apps/media",
	}
	if err := CreateDirectoryUploadRule(mismatchRule); !errors.Is(err, ErrDirectoryUploadValidation) {
		t.Fatalf("账号类型与规则来源不一致应返回校验错误，实际: %v", err)
	}

	// 账号为 local 来源时，即便省略 rule.SourceType 也应拒绝。
	localAccountRule := &DirectoryUploadRule{
		AccountId:      localAccount.ID,
		MonitorPath:    filepath.Join(t.TempDir(), "local-account-watch"),
		RemoteRootPath: "/local/media",
	}
	if err := CreateDirectoryUploadRule(localAccountRule); !errors.Is(err, ErrDirectoryUploadValidation) {
		t.Fatalf("local 账号创建目录监控规则应被拒绝，实际: %v", err)
	}

	// 百度与 OpenList 账号类型匹配且不要求 remote_root_id，可正常创建。
	baiduRule := &DirectoryUploadRule{
		AccountId:      baiduAccount.ID,
		SourceType:     SourceTypeBaiduPan,
		Enabled:        true,
		MonitorPath:    filepath.Join(t.TempDir(), "baidu-watch"),
		RemoteRootPath: "/apps/media",
		StrmEnabled:    false,
	}
	if err := CreateDirectoryUploadRule(baiduRule); err != nil {
		t.Fatalf("百度独立规则应创建成功，实际: %v", err)
	}
	openListRule := &DirectoryUploadRule{
		AccountId:      openListAccount.ID,
		Enabled:        true,
		MonitorPath:    filepath.Join(t.TempDir(), "openlist-watch"),
		RemoteRootPath: "/alist/media",
		StrmEnabled:    false,
	}
	if err := CreateDirectoryUploadRule(openListRule); err != nil {
		t.Fatalf("OpenList 省略 source_type 时应自动回填账号类型并创建成功，实际: %v", err)
	}
	if openListRule.SourceType != SourceTypeOpenList {
		t.Fatalf("OpenList 规则回填 source_type=%q，期望 %q", openListRule.SourceType, SourceTypeOpenList)
	}
}

func TestUpdateDirectoryUploadRuleClearsOrPreservesIgnorePatterns(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)

	rule := &DirectoryUploadRule{
		AccountId:      7,
		SourceType:     SourceType115,
		Name:           "ignore-patterns-test",
		Enabled:        true,
		MonitorPath:    filepath.Join(t.TempDir(), "watch"),
		RemoteRootPath: "/remote/watch",
		RemoteRootId:   "cid-watch",
		Recursive:      true,
		StrmEnabled:    false,
		IgnorePatterns: []string{"*.tmp", "*.part"},
	}
	if err := CreateDirectoryUploadRule(rule); err != nil {
		t.Fatalf("创建规则失败: %v", err)
	}

	// 传 nil 时应保留数据库中已有的忽略规则。
	keepPayload := *rule
	keepPayload.IgnorePatterns = nil
	keepPayload.IgnorePatternsStr = ""
	if err := UpdateDirectoryUploadRule(&keepPayload); err != nil {
		t.Fatalf("更新保留忽略规则失败: %v", err)
	}
	reloaded, err := GetDirectoryUploadRuleByID(rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reloaded.IgnorePatterns, []string{"*.tmp", "*.part"}) {
		t.Fatalf("传 nil 应保留旧忽略规则，实际 %#v", reloaded.IgnorePatterns)
	}

	// 显式传非 nil 空切片时应清空数据库中的忽略规则。
	clearPayload := *reloaded
	clearPayload.IgnorePatterns = []string{}
	if err := UpdateDirectoryUploadRule(&clearPayload); err != nil {
		t.Fatalf("更新清空忽略规则失败: %v", err)
	}
	cleared, err := GetDirectoryUploadRuleByID(rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(cleared.IgnorePatterns) != 0 || cleared.IgnorePatternsStr != "[]" {
		t.Fatalf("传 [] 应清空忽略规则，实际 slice=%#v str=%q", cleared.IgnorePatterns, cleared.IgnorePatternsStr)
	}
}

func TestSaveDirectoryUploadRulesForSyncPathWithDBRejectsCrossRuleOverlap(t *testing.T) {
	root := t.TempDir()
	standaloneWatch := filepath.Join(root, "standalone-watch")
	otherSyncWatch := filepath.Join(root, "other-sync-watch")
	disabledStandaloneWatch := filepath.Join(root, "disabled-standalone-watch")
	nonOverlapWatch := filepath.Join(root, "non-overlap-watch")

	tests := []struct {
		name        string
		masterOn    bool
		ruleEnabled bool
		monitorPath string
		recursive   bool
		wantErr     bool
	}{
		{
			name:        "与已有启用独立规则同路径时拒绝",
			masterOn:    true,
			ruleEnabled: true,
			monitorPath: standaloneWatch,
			recursive:   true,
			wantErr:     true,
		},
		{
			name:        "位于已有启用递归独立规则子目录下时拒绝",
			masterOn:    true,
			ruleEnabled: true,
			monitorPath: filepath.Join(standaloneWatch, "nested"),
			recursive:   false,
			wantErr:     true,
		},
		{
			name:        "递归包含已有启用独立规则目录时拒绝",
			masterOn:    true,
			ruleEnabled: true,
			monitorPath: root,
			recursive:   true,
			wantErr:     true,
		},
		{
			name:        "与另一同步目录启用规则同路径时拒绝",
			masterOn:    true,
			ruleEnabled: true,
			monitorPath: otherSyncWatch,
			recursive:   true,
			wantErr:     true,
		},
		{
			name:        "位于另一同步目录启用递归规则子目录下时拒绝",
			masterOn:    true,
			ruleEnabled: true,
			monitorPath: filepath.Join(otherSyncWatch, "sub"),
			recursive:   false,
			wantErr:     true,
		},
		{
			name:        "不重叠目录允许保存",
			masterOn:    true,
			ruleEnabled: true,
			monitorPath: nonOverlapWatch,
			recursive:   true,
			wantErr:     false,
		},
		{
			name:        "与已禁用独立规则路径重叠且目标不同时放行",
			masterOn:    true,
			ruleEnabled: true,
			monitorPath: disabledStandaloneWatch,
			recursive:   true,
			wantErr:     false,
		},
		{
			name:        "总开关关闭将新规则置禁用时与启用独立规则同路径且目标不同放行",
			masterOn:    false,
			ruleEnabled: false,
			monitorPath: standaloneWatch,
			recursive:   true,
			wantErr:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadRuleTestDB(t)
			syncPathA := &SyncPath{
				AccountId:  3,
				SourceType: SourceType115,
				LocalPath:  filepath.Join(t.TempDir(), "strm-a"),
				RemotePath: "/remote-a",
				BaseCid:    "cid-a",
			}
			syncPathB := &SyncPath{
				AccountId:  3,
				SourceType: SourceType115,
				LocalPath:  filepath.Join(t.TempDir(), "strm-b"),
				RemotePath: "/remote-b",
				BaseCid:    "cid-b",
			}
			for _, sp := range []*SyncPath{syncPathA, syncPathB} {
				if err := db.Db.Create(sp).Error; err != nil {
					t.Fatalf("创建同步目录失败: %v", err)
				}
			}

			seedRules := []*DirectoryUploadRule{
				{
					SyncPathId:     nil,
					AccountId:      3,
					SourceType:     SourceType115,
					Enabled:        true,
					MonitorPath:    standaloneWatch,
					RemoteRootPath: "/standalone/uploads",
					RemoteRootId:   "cid-standalone",
					Recursive:      true,
				},
				{
					SyncPathId:     UintPtr(syncPathB.ID),
					AccountId:      3,
					SourceType:     SourceType115,
					Enabled:        true,
					MonitorPath:    otherSyncWatch,
					RemoteRootPath: "/remote-b/uploads",
					RemoteRootId:   "cid-other-sync",
					Recursive:      true,
				},
				{
					SyncPathId:     nil,
					AccountId:      3,
					SourceType:     SourceType115,
					Enabled:        false,
					MonitorPath:    disabledStandaloneWatch,
					RemoteRootPath: "/disabled/uploads",
					RemoteRootId:   "cid-disabled",
					Recursive:      true,
				},
			}
			for _, seed := range seedRules {
				if err := createDirectoryUploadRuleWithDB(db.Db, seed); err != nil {
					t.Fatalf("预置目录监控规则失败: %v", err)
				}
			}

			candidate := &DirectoryUploadRule{
				SyncPathId:     UintPtr(syncPathA.ID),
				AccountId:      syncPathA.AccountId,
				SourceType:     syncPathA.SourceType,
				Enabled:        tt.ruleEnabled,
				MonitorPath:    tt.monitorPath,
				RemoteRootPath: "/remote-a/uploads",
				RemoteRootId:   "cid-a-uploads",
				Recursive:      tt.recursive,
			}
			saved, err := SaveDirectoryUploadRulesForSyncPathWithDB(db.Db, syncPathA, tt.masterOn, []*DirectoryUploadRule{candidate})
			if tt.wantErr {
				if !errors.Is(err, ErrDirectoryUploadValidation) {
					t.Fatalf("期望返回目录监控校验错误，实际: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("期望保存成功，实际错误: %v", err)
			}
			if len(saved) != 1 {
				t.Fatalf("保存后规则数量 = %d，期望 1", len(saved))
			}
		})
	}
}

func TestDirectoryUploadRuleMinVideoSizeBytes64BitNormalizeAndUnbindSnapshot(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)

	for _, deadCol := range []string{
		"stability_seconds",
		"stability_check_interval_seconds",
		"stability_required_count",
		"rescan_interval_seconds",
	} {
		if db.Db.Migrator().HasColumn(&DirectoryUploadRule{}, deadCol) {
			t.Fatalf("directory_upload_rules 不应再包含已删除死列 %q", deadCol)
		}
	}
	if !db.Db.Migrator().HasColumn(&DirectoryUploadRule{}, "min_video_size_bytes") {
		t.Fatal("directory_upload_rules 缺少 min_video_size_bytes 列")
	}

	const fiveGiB = int64(5) * 1024 * 1024 * 1024 // 5368709120，超过 int32 上限
	syncPath := &SyncPath{
		AccountId:    11,
		SourceType:   SourceType115,
		LocalPath:    filepath.Join(t.TempDir(), "strm-5gib"),
		RemotePath:   "/remote-5gib",
		BaseCid:      "cid-5gib",
		CustomConfig: true,
		SyncPathStrm: SyncPathStrm{
			MinVideoSizeBytes: fiveGiB,
			StrmBaseUrl:       "http://127.0.0.1:12333",
		},
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}

	// 1. 显式写入 > 32 位字节阈值（5 GiB）不得被截断。
	explicitFiveGiB := fiveGiB
	largeRule := &DirectoryUploadRule{
		AccountId:         syncPath.AccountId,
		SourceType:        SourceType115,
		Enabled:           true,
		MonitorPath:       filepath.Join(t.TempDir(), "watch-5gib"),
		RemoteRootPath:    "/remote-5gib/large",
		RemoteRootId:      "cid-large",
		StrmEnabled:       false,
		MinVideoSizeBytes: &explicitFiveGiB,
	}
	if err := CreateDirectoryUploadRule(largeRule); err != nil {
		t.Fatalf("创建 5 GiB 阈值规则失败: %v", err)
	}
	reloadedLarge, err := GetDirectoryUploadRuleByID(largeRule.ID)
	if err != nil {
		t.Fatalf("读取 5 GiB 阈值规则失败: %v", err)
	}
	if reloadedLarge.MinVideoSizeBytes == nil || *reloadedLarge.MinVideoSizeBytes != fiveGiB {
		t.Fatalf("reloaded MinVideoSizeBytes = %v，期望 %d", reloadedLarge.MinVideoSizeBytes, fiveGiB)
	}

	// 2. 显式传入 0 字节保留为非 nil（&0），不与 nil 继承混淆。
	zeroBytes := int64(0)
	reloadedLarge.MinVideoSizeBytes = &zeroBytes
	if err := UpdateDirectoryUploadRule(reloadedLarge); err != nil {
		t.Fatalf("更新 0 字节阈值失败: %v", err)
	}
	reloadedZero, err := GetDirectoryUploadRuleByID(largeRule.ID)
	if err != nil {
		t.Fatalf("读取 0 字节阈值失败: %v", err)
	}
	if reloadedZero.MinVideoSizeBytes == nil || *reloadedZero.MinVideoSizeBytes != 0 {
		t.Fatalf("0 字节阈值被误清空: %v", reloadedZero.MinVideoSizeBytes)
	}

	// 3. 显式传入负数（如 -1）自动归一化为 nil（唯一继承语义），并在解绑同步目录时无损拷贝原同步目录 5 GiB 有效阈值。
	negative := int64(-1)
	boundRule := &DirectoryUploadRule{
		SyncPathId:        UintPtr(syncPath.ID),
		AccountId:         syncPath.AccountId,
		SourceType:        SourceType115,
		Enabled:           true,
		MonitorPath:       filepath.Join(t.TempDir(), "watch-inherit"),
		RemoteRootPath:    "/remote-5gib/inherit",
		RemoteRootId:      "cid-inherit",
		StrmEnabled:       true,
		MinVideoSizeBytes: &negative,
	}
	if err := CreateDirectoryUploadRule(boundRule); err != nil {
		t.Fatalf("创建负数继承阈值规则失败: %v", err)
	}
	if boundRule.MinVideoSizeBytes != nil {
		t.Fatalf("创建后负数阈值未归一化为 nil: %d", *boundRule.MinVideoSizeBytes)
	}
	reloadedBound, err := GetDirectoryUploadRuleByID(boundRule.ID)
	if err != nil {
		t.Fatalf("读取绑定规则失败: %v", err)
	}
	if reloadedBound.MinVideoSizeBytes != nil {
		t.Fatalf("落库后负数阈值应为 SQL NULL/nil，实际 %d", *reloadedBound.MinVideoSizeBytes)
	}

	// 即使库中残留历史脏值 -1，解绑时也会先归一化为 nil 再无损拷贝同步目录的 5 GiB 有效阈值。
	if err := db.Db.Model(&DirectoryUploadRule{}).Where("id = ?", boundRule.ID).Update("min_video_size_bytes", int64(-1)).Error; err != nil {
		t.Fatalf("写入历史 -1 脏值失败: %v", err)
	}
	unbound, err := UnbindDirectoryUploadRuleSyncPath(boundRule.ID)
	if err != nil {
		t.Fatalf("解绑绑定规则失败: %v", err)
	}
	if unbound.SyncPathId != nil {
		t.Fatalf("解绑后 sync_path_id = %v，期望 nil", unbound.SyncPathId)
	}
	if unbound.MinVideoSizeBytes == nil || *unbound.MinVideoSizeBytes != fiveGiB {
		t.Fatalf("解绑后 MinVideoSizeBytes = %v，期望无损拷贝 %d (5 GiB)", unbound.MinVideoSizeBytes, fiveGiB)
	}
	if !unbound.CustomStrmConfig {
		t.Fatal("解绑拷贝同步目录自定义字节阈值后应置 custom_strm_config=true")
	}
}

func TestDirectoryUploadRuleMutationsNotifyStrmOriginsChanged(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)
	oldHook := strmOriginsChanged.Load()
	var notifyCount atomic.Int32
	SetStrmOriginsChangeHook(func() {
		// Verify cleanup lock is already released before NotifyStrmOriginsChanged runs.
		release := RLockDirectoryUploadCleanup()
		release()
		release() // idempotent unlock check
		notifyCount.Add(1)
	})
	t.Cleanup(func() {
		strmOriginsChanged.Store(oldHook)
	})

	if err := db.Db.AutoMigrate(&Account{}); err != nil {
		t.Fatal(err)
	}
	account := &Account{Name: "acct-notify", SourceType: SourceType115}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	syncPath := &SyncPath{
		AccountId:  account.ID,
		SourceType: SourceType115,
		LocalPath:  filepath.Join(t.TempDir(), "strm-root"),
		RemotePath: "/remote",
		BaseCid:    "cid-root",
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatal(err)
	}

	expectDelta := func(step string, want int32, fn func()) {
		t.Helper()
		before := notifyCount.Load()
		fn()
		if got := notifyCount.Load() - before; got != want {
			t.Fatalf("%s: NotifyStrmOriginsChanged delta = %d, want %d", step, got, want)
		}
	}

	// 1. CreateDirectoryUploadRule
	rule := &DirectoryUploadRule{
		Name:           "rule-create",
		Enabled:        true,
		AccountId:      account.ID,
		SourceType:     SourceType115,
		MonitorPath:    filepath.Join(t.TempDir(), "watch-1"),
		LocalStrmPath:  filepath.Join(t.TempDir(), "strm-1"),
		RemoteRootPath: "/remote/dir1",
		RemoteRootId:   "cid-dir1",
		StrmEnabled:    true,
	}
	expectDelta("CreateDirectoryUploadRule", 1, func() {
		if err := CreateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
	})

	// 2. UpdateDirectoryUploadRule
	rule.Name = "rule-updated"
	expectDelta("UpdateDirectoryUploadRule", 1, func() {
		if err := UpdateDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
	})

	// 3. BindDirectoryUploadRuleSyncPath
	expectDelta("BindDirectoryUploadRuleSyncPath", 1, func() {
		if _, err := BindDirectoryUploadRuleSyncPath(rule.ID, syncPath.ID); err != nil {
			t.Fatal(err)
		}
	})

	// 4. UnbindDirectoryUploadRuleSyncPath
	expectDelta("UnbindDirectoryUploadRuleSyncPath", 1, func() {
		if _, err := UnbindDirectoryUploadRuleSyncPath(rule.ID); err != nil {
			t.Fatal(err)
		}
	})

	// 5. SaveDirectoryUploadRule (update existing)
	rule.Name = "rule-saved"
	expectDelta("SaveDirectoryUploadRule", 1, func() {
		if err := SaveDirectoryUploadRule(rule); err != nil {
			t.Fatal(err)
		}
	})

	// 6. SaveDirectoryUploadRulesForSyncPath
	expectDelta("SaveDirectoryUploadRulesForSyncPath", 1, func() {
		batchRule := &DirectoryUploadRule{
			SyncPathId:     UintPtr(syncPath.ID),
			AccountId:      account.ID,
			SourceType:     SourceType115,
			Enabled:        true,
			MonitorPath:    filepath.Join(t.TempDir(), "watch-2"),
			RemoteRootPath: "/remote/dir2",
			RemoteRootId:   "cid-dir2",
		}
		if _, err := SaveDirectoryUploadRulesForSyncPath(syncPath.ID, true, []*DirectoryUploadRule{batchRule}); err != nil {
			t.Fatal(err)
		}
	})

	// 7. DeleteDirectoryUploadRule
	expectDelta("DeleteDirectoryUploadRule", 1, func() {
		if err := DeleteDirectoryUploadRule(rule.ID); err != nil {
			t.Fatal(err)
		}
	})

	// 8. Failed mutation must NOT notify
	expectDelta("DeleteDirectoryUploadRule(not found)", 0, func() {
		if err := DeleteDirectoryUploadRule(999999); err == nil {
			t.Fatal("expected error deleting nonexistent rule")
		}
	})
}

func TestDirectoryUploadCleanupLockOrderingAndExclusion(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)
	if err := db.Db.AutoMigrate(&Account{}); err != nil {
		t.Fatal(err)
	}
	account := &Account{Name: "acct-lock", SourceType: SourceType115}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	syncPath := &SyncPath{
		AccountId:  account.ID,
		SourceType: SourceType115,
		LocalPath:  filepath.Join(t.TempDir(), "strm-root"),
		RemotePath: "/remote",
		BaseCid:    "cid-lock-root",
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatal(err)
	}
	rule := &DirectoryUploadRule{
		SyncPathId:               UintPtr(syncPath.ID),
		AccountId:                account.ID,
		SourceType:               SourceType115,
		Enabled:                  true,
		MonitorPath:              filepath.Join(t.TempDir(), "watch-lock"),
		RemoteRootPath:           "/remote/lock",
		RemoteRootId:             "cid-lock",
		DeleteSourceAfterSuccess: true,
	}
	if err := CreateDirectoryUploadRule(rule); err != nil {
		t.Fatal(err)
	}

	assertBlockedByRLock := func(name string, op func() error) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			releaseRead := RLockDirectoryUploadCleanup()
			done := make(chan error, 1)
			go func() {
				done <- op()
			}()
			select {
			case err := <-done:
				releaseRead()
				t.Fatalf("%s completed while RLockDirectoryUploadCleanup was held (err=%v)", name, err)
			case <-time.After(40 * time.Millisecond):
			}
			releaseRead()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("%s failed after RLock release: %v", name, err)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("%s deadlocked after RLock release", name)
			}
		})
	}

	assertBlockedByRLock("UpdateDirectoryUploadRule", func() error {
		rule.Name = "updated-under-lock"
		return UpdateDirectoryUploadRule(rule)
	})
	assertBlockedByRLock("SaveDirectoryUploadRule", func() error {
		rule.Name = "saved-under-lock"
		return SaveDirectoryUploadRule(rule)
	})
	assertBlockedByRLock("SaveDirectoryUploadRulesForSyncPath", func() error {
		reloaded, err := GetDirectoryUploadRuleByID(rule.ID)
		if err != nil {
			return err
		}
		_, err = SaveDirectoryUploadRulesForSyncPath(syncPath.ID, true, []*DirectoryUploadRule{reloaded})
		return err
	})
	assertBlockedByRLock("DeleteDirectoryUploadRule", func() error {
		return DeleteDirectoryUploadRule(rule.ID)
	})

	// Also verify DeleteSyncPathWithDirectoryUploadActionWithDB acquires CleanupMutationLock before tx.
	rule2 := &DirectoryUploadRule{
		SyncPathId:               UintPtr(syncPath.ID),
		AccountId:                account.ID,
		SourceType:               SourceType115,
		Enabled:                  true,
		MonitorPath:              filepath.Join(t.TempDir(), "watch-lock-2"),
		RemoteRootPath:           "/remote/lock2",
		RemoteRootId:             "cid-lock2",
		DeleteSourceAfterSuccess: true,
	}
	if err := CreateDirectoryUploadRule(rule2); err != nil {
		t.Fatal(err)
	}
	assertBlockedByRLock("DeleteSyncPathWithDirectoryUploadActionWithDB", func() error {
		return DeleteSyncPathWithDirectoryUploadActionWithDB(context.Background(), db.Db, syncPath.ID, DirectoryUploadDeleteActionDelete, nil)
	})

	// Stress test concurrent cleanup read-then-update vs rule mutations on single-writer SQLite (no AB-BA deadlock).
	rule3 := &DirectoryUploadRule{
		AccountId:                account.ID,
		SourceType:               SourceType115,
		Enabled:                  true,
		MonitorPath:              filepath.Join(t.TempDir(), "watch-stress"),
		LocalStrmPath:            filepath.Join(t.TempDir(), "strm-stress"),
		RemoteRootPath:           "/remote/stress",
		RemoteRootId:             "cid-stress",
		DeleteSourceAfterSuccess: true,
	}
	if err := CreateDirectoryUploadRule(rule3); err != nil {
		t.Fatal(err)
	}
	task := &DbUploadTask{
		Source:                UploadSourceDirectoryMonitor,
		AccountId:             account.ID,
		DirectoryUploadRuleId: UintPtr(rule3.ID),
		Status:                UploadStatusCompleted,
		SourceCleanupStatus:   UploadSourceCleanupStatusPending,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 25 {
			unlock := RLockDirectoryUploadCleanup()
			var current DirectoryUploadRule
			_ = db.Db.First(&current, rule3.ID).Error
			unlock()
			_ = db.Db.Model(&DbUploadTask{}).
				Where("id = ? AND source_cleanup_status = ?", task.ID, UploadSourceCleanupStatusPending).
				Update("source_cleanup_error", "").Error
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 25 {
			next := *rule3
			next.DeleteSourceAfterSuccess = i%2 == 0
			_ = UpdateDirectoryUploadRule(&next)
		}
	}()
	finished := make(chan struct{})
	go func() {
		wg.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent cleanup RLock and rule mutation deadlocked")
	}
}

func TestCleanupBoundaryChangedCoversStrmAccountAndSourceType(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)
	if err := db.Db.AutoMigrate(&Account{}); err != nil {
		t.Fatal(err)
	}
	account := &Account{Name: "115-boundary", SourceType: SourceType115}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	syncPath := &SyncPath{
		SourceType:             SourceType115,
		AccountId:              account.ID,
		BaseCid:                "cid-root",
		LocalPath:              t.TempDir(),
		RemotePath:             "/remote",
		DirectoryUploadEnabled: true,
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatal(err)
	}
	rule := &DirectoryUploadRule{
		SyncPathId:               UintPtr(syncPath.ID),
		AccountId:                account.ID,
		SourceType:               SourceType115,
		Enabled:                  true,
		MonitorPath:              filepath.Join(t.TempDir(), "watch-boundary"),
		RemoteRootPath:           "/remote/boundary",
		RemoteRootId:             "cid-boundary",
		StrmEnabled:              true,
		DeleteSourceAfterSuccess: true,
	}
	if err := CreateDirectoryUploadRule(rule); err != nil {
		t.Fatal(err)
	}

	task := &DbUploadTask{
		Source:                UploadSourceDirectoryMonitor,
		AccountId:             account.ID,
		SyncPathId:            syncPath.ID,
		DirectoryUploadRuleId: UintPtr(rule.ID),
		SourceType:            SourceType115,
		Status:                UploadStatusCompleted,
		SourceCleanupStatus:   UploadSourceCleanupStatusPending,
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatal(err)
	}

	reloadedRule, err := GetDirectoryUploadRuleByID(rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	reloadedRule.StrmEnabled = false
	if _, err := SaveDirectoryUploadRulesForSyncPath(syncPath.ID, true, []*DirectoryUploadRule{reloadedRule}); err != nil {
		t.Fatalf("SaveDirectoryUploadRulesForSyncPath 失败: %v", err)
	}

	var gotTask DbUploadTask
	if err := db.Db.First(&gotTask, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if gotTask.SourceCleanupStatus != UploadSourceCleanupStatusNone {
		t.Fatalf("通过 SaveDirectoryUploadRulesForSyncPath 关闭 strm_enabled 后待清理状态 = %s，期望 none", gotTask.SourceCleanupStatus)
	}

	base := &DirectoryUploadRule{
		DeleteSourceAfterSuccess: true,
		StrmEnabled:              true,
		AccountId:                1,
		SourceType:               SourceType115,
		MonitorPath:              "/watch",
		RemoteRootPath:           "/remote",
		RemoteRootId:             "cid-1",
	}
	same := *base
	if cleanupBoundaryChanged(base, &same) {
		t.Fatal("未修改清理边界字段时不应触发 cleanupBoundaryChanged")
	}
	diffStrm := *base
	diffStrm.StrmEnabled = false
	if !cleanupBoundaryChanged(base, &diffStrm) {
		t.Fatal("修改 StrmEnabled 时应触发 cleanupBoundaryChanged")
	}
	diffAccount := *base
	diffAccount.AccountId = 2
	if !cleanupBoundaryChanged(base, &diffAccount) {
		t.Fatal("修改 AccountId 时应触发 cleanupBoundaryChanged")
	}
	diffSourceType := *base
	diffSourceType.SourceType = SourceTypeBaiduPan
	if !cleanupBoundaryChanged(base, &diffSourceType) {
		t.Fatal("修改 SourceType 时应触发 cleanupBoundaryChanged")
	}
}

func TestCancelPendingDirectoryUploadCleanupExceedsSQLiteBindVariableLimit(t *testing.T) {
	setupDirectoryUploadRuleTestDB(t)

	syncPath := &SyncPath{
		AccountId:              7,
		SourceType:             SourceType115,
		LocalPath:              filepath.Join(t.TempDir(), "strm"),
		RemotePath:             "/remote",
		BaseCid:                "cid-root",
		DirectoryUploadEnabled: true,
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}
	targetRule := &DirectoryUploadRule{
		SyncPathId:               UintPtr(syncPath.ID),
		AccountId:                syncPath.AccountId,
		SourceType:               SourceType115,
		Enabled:                  true,
		MonitorPath:              filepath.Join(t.TempDir(), "watch-target"),
		RemoteRootPath:           "/remote/target",
		RemoteRootId:             "cid-target",
		Recursive:                true,
		StrmEnabled:              true,
		DeleteSourceAfterSuccess: true,
	}
	otherRule := &DirectoryUploadRule{
		SyncPathId:               UintPtr(syncPath.ID),
		AccountId:                syncPath.AccountId,
		SourceType:               SourceType115,
		Enabled:                  true,
		MonitorPath:              filepath.Join(t.TempDir(), "watch-other"),
		RemoteRootPath:           "/remote/other",
		RemoteRootId:             "cid-other",
		Recursive:                true,
		StrmEnabled:              true,
		DeleteSourceAfterSuccess: true,
	}
	for _, rule := range []*DirectoryUploadRule{targetRule, otherRule} {
		if err := CreateDirectoryUploadRule(rule); err != nil {
			t.Fatalf("创建目录上传规则失败: %v", err)
		}
	}

	const bulkProcessedRows = 33000
	if err := db.Db.Exec(`
		WITH RECURSIVE cnt(x) AS (
			SELECT 1
			UNION ALL
			SELECT x + 1 FROM cnt WHERE x < ?
		)
		INSERT INTO directory_upload_processed_files (rule_id, sync_path_id, account_id, source_key, upload_task_id, result)
		SELECT ?, ?, ?, 'bulk-bind-limit-' || x, x + 100000, ?
		FROM cnt
	`, bulkProcessedRows, targetRule.ID, syncPath.ID, syncPath.AccountId, DirectoryUploadProcessedResultUploaded).Error; err != nil {
		t.Fatalf("批量写入 processed 账本失败: %v", err)
	}

	matchedByRuleID := &DbUploadTask{
		Source:                UploadSourceDirectoryMonitor,
		AccountId:             syncPath.AccountId,
		SyncPathId:            syncPath.ID,
		DirectoryUploadRuleId: UintPtr(targetRule.ID),
		SourceType:            SourceType115,
		Status:                UploadStatusCompleted,
		SourceCleanupStatus:   UploadSourceCleanupStatusPending,
	}
	matchedByProcessed := &DbUploadTask{
		Source:              UploadSourceDirectoryMonitor,
		AccountId:           syncPath.AccountId,
		SyncPathId:          syncPath.ID,
		SourceType:          SourceType115,
		Status:              UploadStatusCompleted,
		SourceCleanupStatus: UploadSourceCleanupStatusPending,
	}
	unrelatedPending := &DbUploadTask{
		Source:                UploadSourceDirectoryMonitor,
		AccountId:             syncPath.AccountId,
		SyncPathId:            syncPath.ID,
		DirectoryUploadRuleId: UintPtr(otherRule.ID),
		SourceType:            SourceType115,
		Status:                UploadStatusCompleted,
		SourceCleanupStatus:   UploadSourceCleanupStatusPending,
	}
	alreadyCompleted := &DbUploadTask{
		Source:                UploadSourceDirectoryMonitor,
		AccountId:             syncPath.AccountId,
		SyncPathId:            syncPath.ID,
		DirectoryUploadRuleId: UintPtr(targetRule.ID),
		SourceType:            SourceType115,
		Status:                UploadStatusCompleted,
		SourceCleanupStatus:   UploadSourceCleanupStatusCompleted,
	}
	for _, task := range []*DbUploadTask{matchedByRuleID, matchedByProcessed, unrelatedPending, alreadyCompleted} {
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建上传任务失败: %v", err)
		}
	}
	linkedProcessed := []*DirectoryUploadProcessedFile{
		{
			RuleId:       targetRule.ID,
			SyncPathId:   syncPath.ID,
			AccountId:    syncPath.AccountId,
			SourceKey:    "linked-target-update",
			UploadTaskId: matchedByProcessed.ID,
			Result:       DirectoryUploadProcessedResultUploaded,
		},
		{
			RuleId:       otherRule.ID,
			SyncPathId:   syncPath.ID,
			AccountId:    syncPath.AccountId,
			SourceKey:    "linked-other-rule",
			UploadTaskId: unrelatedPending.ID,
			Result:       DirectoryUploadProcessedResultUploaded,
		},
	}
	if err := db.Db.Create(&linkedProcessed).Error; err != nil {
		t.Fatalf("创建关联 processed 账本失败: %v", err)
	}

	var distinctTaskCount int64
	if err := db.Db.Model(&DirectoryUploadProcessedFile{}).
		Where("rule_id = ? AND upload_task_id > 0", targetRule.ID).
		Distinct("upload_task_id").
		Count(&distinctTaskCount).Error; err != nil {
		t.Fatalf("统计 processed 去重 upload_task_id 失败: %v", err)
	}
	if distinctTaskCount <= 32766 {
		t.Fatalf("distinct upload_task_id 数量 = %d，期望超过 SQLite 32766 变量上限", distinctTaskCount)
	}

	assertCleanupStatus := func(taskID uint, want UploadSourceCleanupStatus, wantErrNonEmpty bool) {
		t.Helper()
		var got DbUploadTask
		if err := db.Db.First(&got, taskID).Error; err != nil {
			t.Fatalf("查询任务 %d 失败: %v", taskID, err)
		}
		if got.SourceCleanupStatus != want {
			t.Fatalf("任务 %d source_cleanup_status = %s，期望 %s", taskID, got.SourceCleanupStatus, want)
		}
		if wantErrNonEmpty && got.SourceCleanupError == "" {
			t.Fatalf("任务 %d 取消后 source_cleanup_error 为空", taskID)
		}
	}

	updatedRule := *targetRule
	updatedRule.DeleteSourceAfterSuccess = false
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		return UpdateDirectoryUploadRuleWithDB(tx, &updatedRule)
	}); err != nil {
		t.Fatalf("UpdateDirectoryUploadRuleWithDB 在 >32766 条 processed 记录下失败: %v", err)
	}
	assertCleanupStatus(matchedByRuleID.ID, UploadSourceCleanupStatusNone, true)
	assertCleanupStatus(matchedByProcessed.ID, UploadSourceCleanupStatusNone, true)
	assertCleanupStatus(unrelatedPending.ID, UploadSourceCleanupStatusPending, false)
	assertCleanupStatus(alreadyCompleted.ID, UploadSourceCleanupStatusCompleted, false)

	deleteMatchedByRuleID := &DbUploadTask{
		Source:                UploadSourceDirectoryMonitor,
		AccountId:             syncPath.AccountId,
		SyncPathId:            syncPath.ID,
		DirectoryUploadRuleId: UintPtr(targetRule.ID),
		SourceType:            SourceType115,
		Status:                UploadStatusCompleted,
		SourceCleanupStatus:   UploadSourceCleanupStatusPending,
	}
	deleteMatchedByProcessed := &DbUploadTask{
		Source:              UploadSourceDirectoryMonitor,
		AccountId:           syncPath.AccountId,
		SyncPathId:          syncPath.ID,
		SourceType:          SourceType115,
		Status:              UploadStatusCompleted,
		SourceCleanupStatus: UploadSourceCleanupStatusPending,
	}
	for _, task := range []*DbUploadTask{deleteMatchedByRuleID, deleteMatchedByProcessed} {
		if err := db.Db.Create(task).Error; err != nil {
			t.Fatalf("创建删除阶段待清理任务失败: %v", err)
		}
	}
	if err := db.Db.Create(&DirectoryUploadProcessedFile{
		RuleId:       targetRule.ID,
		SyncPathId:   syncPath.ID,
		AccountId:    syncPath.AccountId,
		SourceKey:    "linked-target-delete",
		UploadTaskId: deleteMatchedByProcessed.ID,
		Result:       DirectoryUploadProcessedResultUploaded,
	}).Error; err != nil {
		t.Fatalf("创建删除阶段 processed 账本失败: %v", err)
	}

	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		return DeleteDirectoryUploadRuleWithDB(tx, targetRule.ID)
	}); err != nil {
		t.Fatalf("DeleteDirectoryUploadRuleWithDB 在 >32766 条 processed 记录下失败: %v", err)
	}
	assertCleanupStatus(deleteMatchedByRuleID.ID, UploadSourceCleanupStatusNone, true)
	assertCleanupStatus(deleteMatchedByProcessed.ID, UploadSourceCleanupStatusNone, true)
	assertCleanupStatus(unrelatedPending.ID, UploadSourceCleanupStatusPending, false)
	assertCleanupStatus(alreadyCompleted.ID, UploadSourceCleanupStatusCompleted, false)

	// 验证超过 500 个 ruleID 分批执行与无 processed 表回退分支。
	manyRuleIDs := make([]uint, 0, 1205)
	manyRuleIDs = append(manyRuleIDs, 0, 0)
	for i := uint(10000); i < 11200; i++ {
		manyRuleIDs = append(manyRuleIDs, i)
	}
	manyRuleIDs = append(manyRuleIDs, otherRule.ID, otherRule.ID)
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		return cancelPendingDirectoryUploadCleanupWithDB(tx, manyRuleIDs)
	}); err != nil {
		t.Fatalf("cancelPendingDirectoryUploadCleanupWithDB 分批取消 >500 ruleIDs 失败: %v", err)
	}
	assertCleanupStatus(unrelatedPending.ID, UploadSourceCleanupStatusNone, true)

	fallbackTask := &DbUploadTask{
		Source:                UploadSourceDirectoryMonitor,
		AccountId:             syncPath.AccountId,
		SyncPathId:            syncPath.ID,
		DirectoryUploadRuleId: UintPtr(otherRule.ID),
		SourceType:            SourceType115,
		Status:                UploadStatusCompleted,
		SourceCleanupStatus:   UploadSourceCleanupStatusPending,
	}
	if err := db.Db.Create(fallbackTask).Error; err != nil {
		t.Fatalf("创建无 processed 表回退测试任务失败: %v", err)
	}
	if err := db.Db.Migrator().DropTable(&DirectoryUploadProcessedFile{}); err != nil {
		t.Fatalf("删除 processed 表失败: %v", err)
	}
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		return cancelPendingDirectoryUploadCleanupWithDB(tx, []uint{otherRule.ID})
	}); err != nil {
		t.Fatalf("缺少 processed 表时 cancelPendingDirectoryUploadCleanupWithDB 失败: %v", err)
	}
	assertCleanupStatus(fallbackTask.ID, UploadSourceCleanupStatusNone, true)
}
