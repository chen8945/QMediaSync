package syncstrm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
)

func retryFile(t *testing.T, sp *models.SyncPath, name string) *models.StrmGenerationTask {
	t.Helper()
	task, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source: models.StrmGenerationSourceWebhook, TaskType: models.StrmGenerationTaskTypeFile,
		SyncPathId: sp.ID, AccountId: sp.AccountId, FileId: name, PickCode: name,
		ParentId: "root", Path: "/remote", FileName: name + ".mkv", FileSize: 1, Mtime: 1, Sha1: "sha",
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func retryParent(t *testing.T, child *models.StrmGenerationTask) {
	t.Helper()
	parent := &models.StrmGenerationTask{TaskType: models.StrmGenerationTaskTypeBatchFiles,
		SyncPathId: child.SyncPathId, AccountId: child.AccountId,
		Status: models.StrmGenerationStatusCompleted, TotalItems: 1, AcceptedItems: 1, ChangedItems: 1, RefreshEmby: true,
		RefreshTargetsStr: `[{"target_type":"item","item_id":"item"}]`,
	}
	if err := db.Db.Create(parent).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(child).Updates(map[string]any{"parent_task_id": parent.ID, "status": models.StrmGenerationStatusFinalizing}).Error; err != nil {
		t.Fatal(err)
	}
}

func retryDue(t *testing.T, task *models.StrmGenerationTask) {
	t.Helper()
	if err := db.Db.Model(task).Update("last_retried_at", time.Now().UTC().UnixMilli()-6*1000).Error; err != nil {
		t.Fatal(err)
	}
}

func TestGenerationFinalizingScopeFailureRetry(t *testing.T) {
	account, sp := setupStrmGenerationServiceTestDB(t)
	task := retryFile(t, sp, "scope-retry")
	retryParent(t, task)
	if err := db.Db.First(task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	generated := filepath.Join(sp.LocalPath, "scope-retry.strm")
	if err := os.WriteFile(generated, []byte("generated"), 0600); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(t.TempDir(), "broken-target")
	testfs.Symlink(t, broken, broken)
	if err := db.Db.Model(sp).Update("local_path", broken).Error; err != nil {
		t.Fatal(err)
	}
	writes, attempts, fail := 0, 0, false
	service := retryService(t, sp, account, &writes, &attempts, &fail)
	n, scopeErr := ProcessPendingStrmGenerationTasks(t.Context(), service, 5)
	if n != 1 || scopeErr == nil {
		t.Fatalf("scope failure: n=%d err=%v", n, scopeErr)
	}
	if err := db.Db.First(task, task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if task.Status != models.StrmGenerationStatusFinalizing || task.RetryCount != 1 || task.LastRetryTime == 0 || task.LastError != scopeErr.Error() {
		t.Fatalf("scope failure not saved for retry: %+v", task)
	}
	var parent models.StrmGenerationTask
	if err := db.Db.First(&parent, task.ParentTaskId).Error; err != nil {
		t.Fatal(err)
	}
	if parent.AcceptedItems != 1 || parent.FailedItems != 0 || parent.ChangedItems != 1 || parent.RefreshSubmitted || writes != 0 || attempts != 0 {
		t.Fatalf("scope failure changed generation result: parent=%+v writes=%d refresh=%d", parent, writes, attempts)
	}
	if err := db.Db.Model(sp).Update("local_path", filepath.Dir(generated)).Error; err != nil {
		t.Fatal(err)
	}
	retryDue(t, task)
	if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 5); n != 1 || err != nil {
		t.Fatalf("repaired scope: n=%d err=%v", n, err)
	}
	for _, row := range []*models.StrmGenerationTask{task, &parent} {
		if err := db.Db.First(row, row.ID).Error; err != nil {
			t.Fatal(err)
		}
	}
	if task.Status != models.StrmGenerationStatusCompleted || task.RetryCount != 1 || task.LastError != "" ||
		parent.AcceptedItems != 1 || parent.FailedItems != 0 || parent.ChangedItems != 1 || !parent.RefreshSubmitted || writes != 0 || attempts != 1 {
		t.Fatalf("scope retry repeated generation: task=%+v parent=%+v writes=%d refresh=%d", task, parent, writes, attempts)
	}
	if data, err := os.ReadFile(generated); err != nil || string(data) != "generated" {
		t.Fatalf("generated file changed: data=%q err=%v", data, err)
	}
}

func retryService(t *testing.T, sp *models.SyncPath, account *models.Account, writes *int, attempts *int, fail *bool) *StrmGenerationService {
	service := newTestGenerationService(t, sp, account)
	service.compareStrm = func(*SyncStrm, *SyncFileCache) int { return 0 }
	service.processStrmFile = func(*SyncStrm, *SyncFileCache) error { *writes++; return nil }
	service.requestEmbyRefreshTargets = func(uint, []models.EmbyRefreshTarget) error {
		*attempts++
		if *fail {
			return errors.New("refresh unavailable")
		}
		return nil
	}
	return service
}

func TestGenerationRetryFairness(t *testing.T) {
	account, sp := setupStrmGenerationServiceTestDB(t)
	testGenerationRetryFairness(t, account, sp)
}

func testGenerationRetryFairness(t *testing.T, account *models.Account, sp *models.SyncPath) {
	first := retryFile(t, sp, "first")
	retryParent(t, first)
	upload := &models.DbUploadTask{}
	if err := db.Db.Create(upload).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(first).Update("upload_task_id", upload.ID).Error; err != nil {
		t.Fatal(err)
	}
	cleanups := 0
	oldCleanup := cleanupSourceAfterStrmSuccess
	cleanupSourceAfterStrmSuccess = func(uint) error { cleanups++; return nil }
	t.Cleanup(func() { cleanupSourceAfterStrmSuccess = oldCleanup })

	second := retryFile(t, sp, "independent")
	writes, attempts, fail := 0, 0, true
	service := retryService(t, sp, account, &writes, &attempts, &fail)
	if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 5); n != 1 || err == nil {
		t.Fatalf("first n=%d err=%v", n, err)
	}
	// 重建 service 保留数据库：未到期的失败任务不能挡住同目录独立文件。
	service = retryService(t, sp, account, &writes, &attempts, &fail)
	if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 5); n != 1 || err != nil {
		t.Fatalf("independent n=%d err=%v", n, err)
	}
	if err := db.Db.First(second, second.ID).Error; err != nil {
		t.Fatal(err)
	}
	if second.Status != models.StrmGenerationStatusCompleted || writes != 1 || attempts != 1 {
		t.Fatalf("writes=%d attempts=%d second=%s", writes, attempts, second.Status)
	}
	// 不断新增任务也不能挤掉已到期重试。
	for i := 0; i < 7; i++ {
		retryFile(t, sp, fmt.Sprintf("new-%d", i))
	}
	retryDue(t, first)
	if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 1); n != 1 || err == nil || attempts != 2 {
		t.Fatalf("due n=%d err=%v attempts=%d", n, err, attempts)
	}
	fail = false
	retryDue(t, first)
	if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 1); n != 1 || err != nil {
		t.Fatalf("recover n=%d err=%v", n, err)
	}
	if err := db.Db.First(first, first.ID).Error; err != nil {
		t.Fatal(err)
	}
	var parent models.StrmGenerationTask
	if err := db.Db.First(&parent, first.ParentTaskId).Error; err != nil {
		t.Fatal(err)
	}
	if cleanups != 1 || writes != 1 || parent.AcceptedItems != 1 || !parent.RefreshSubmitted || first.LastError != "" || first.RetryCount != 2 {
		t.Fatalf("writes=%d parent=%+v first=%+v", writes, parent, first)
	}
}

func TestGenerationRetryDependencyPaging(t *testing.T) {
	for _, kind := range []string{"parent", "upload", "local target", "mapped local target", "old local target", "remote path", "remote identity"} {
		t.Run(kind, func(t *testing.T) {
			account, sp := setupStrmGenerationServiceTestDB(t)
			first := retryFile(t, sp, "first")
			retryParent(t, first)
			if kind == "upload" {
				if err := db.Db.Create(&models.DbUploadTask{BaseModel: models.BaseModel{ID: 42}}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Db.Model(first).Updates(map[string]any{"retry_count": 1, "last_retried_at": time.Now().UTC().UnixMilli()}).Error; err != nil {
				t.Fatal(err)
			}
			other := *sp
			other.ID = 0
			other.BaseCid = "other"
			if kind == "mapped local target" {
				other.LocalPath = filepath.Join(sp.LocalPath, "remote")
				other.RemotePath = "/"
			}
			if kind == "remote identity" {
				other.LocalPath = t.TempDir()
			}
			if err := db.Db.Create(&other).Error; err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 7; i++ {
				blocked := retryFile(t, &other, fmt.Sprintf("blocked-%d", i))
				changes := map[string]any{}
				switch kind {
				case "parent":
					changes["parent_task_id"] = first.ParentTaskId
				case "upload":
					if err := db.Db.Model(first).Update("upload_task_id", 42).Error; err != nil {
						t.Fatal(err)
					}
					changes["upload_task_id"] = 42
				case "mapped local target":
					changes["file_name"] = "first.mkv"
					changes["path"] = "/"
				case "local target", "remote path":
					changes["file_name"] = "first.mkv"
				case "remote identity":
					changes["file_id"] = first.FileId
					changes["path"] = "/remote/moved"
				case "old local target":
					cache := &SyncFileCache{Path: first.Path, FileName: first.FileName, IsVideo: true, SourceType: sp.SourceType}
					old := &models.SyncFile{SyncPathId: other.ID, AccountId: sp.AccountId, SourceType: sp.SourceType,
						FileId: blocked.FileId, V115PickCode: blocked.PickCode, RemoteDirPath: "/previous", FileName: "old.mkv", LocalFilePath: cache.GetLocalFilePath(sp.LocalPath, sp.RemotePath)}
					if err := db.Db.Create(old).Error; err != nil {
						t.Fatal(err)
					}
				}
				if len(changes) > 0 {
					if err := db.Db.Model(blocked).Updates(changes).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			independentPath := sp
			retryFile(t, independentPath, "independent")
			writes, attempts, fail := 0, 0, true
			service := retryService(t, independentPath, account, &writes, &attempts, &fail)
			if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 2); n != 1 || err != nil {
				t.Fatalf("n=%d err=%v", n, err)
			}
			if writes != 1 || attempts != 0 {
				t.Fatalf("writes=%d attempts=%d", writes, attempts)
			}
		})
	}
}

func TestGenerationRetryMoreFailuresThanBatch(t *testing.T) {
	account, sp := setupStrmGenerationServiceTestDB(t)
	for i := 0; i < 7; i++ {
		task := retryFile(t, sp, fmt.Sprintf("failed-%d", i))
		retryParent(t, task)
	}
	retryFile(t, sp, "independent")
	writes, attempts, fail := 0, 0, true
	service := retryService(t, sp, account, &writes, &attempts, &fail)
	for i := 0; i < 7; i++ {
		if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 2); n != 1 || err == nil {
			t.Fatalf("round %d n=%d err=%v", i, n, err)
		}
	}
	if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 2); n != 1 || err != nil {
		t.Fatalf("independent n=%d err=%v", n, err)
	}
	if writes != 1 || attempts != 7 {
		t.Fatalf("writes=%d attempts=%d", writes, attempts)
	}
}

func TestGenerationRetryStorageFailureAndCancellation(t *testing.T) {
	for _, kind := range []string{"completion", "retry save", "cancel"} {
		t.Run(kind, func(t *testing.T) {
			account, sp := setupStrmGenerationServiceTestDB(t)
			first := retryFile(t, sp, "first")
			retryParent(t, first)
			retryFile(t, sp, "later")
			writes, attempts, fail := 0, 0, kind != "completion"
			service := retryService(t, sp, account, &writes, &attempts, &fail)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if kind == "cancel" {
				service.requestEmbyRefreshTargets = func(uint, []models.EmbyRefreshTarget) error { cancel(); return ctx.Err() }
			}
			if err := db.Db.Callback().Update().Before("gorm:update").Register("retry_fault", func(tx *gorm.DB) {
				task, ok := tx.Statement.Model.(*models.StrmGenerationTask)
				if !ok {
					return
				}
				if kind == "completion" && task.ID == first.ID && task.Status == models.StrmGenerationStatusCompleted {
					tx.AddError(errors.New("completion save failed"))
				}
				if values, ok := tx.Statement.Dest.(map[string]any); ok && kind == "retry save" && values["last_retried_at"] != nil {
					tx.AddError(errors.New("retry save failed"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			if n, err := ProcessPendingStrmGenerationTasks(ctx, service, 5); n != 1 || err == nil {
				t.Fatalf("n=%d err=%v", n, err)
			}
			if err := db.Db.First(first, first.ID).Error; err != nil {
				t.Fatal(err)
			}
			want := 0
			if kind == "completion" {
				want = 1
			}
			if writes != 0 || first.RetryCount != want || first.Status != models.StrmGenerationStatusFinalizing {
				t.Fatalf("writes=%d first=%+v", writes, first)
			}
		})
	}
}

func TestGenerationRetryRechecksTargetAfterClaim(t *testing.T) {
	account, sp := setupStrmGenerationServiceTestDB(t)
	first := retryFile(t, sp, "first")
	retryParent(t, first)
	if err := db.Db.Model(first).Updates(map[string]any{"retry_count": 1, "last_retried_at": time.Now().UTC().UnixMilli()}).Error; err != nil {
		t.Fatal(err)
	}
	otherAccount := *account
	otherAccount.ID = 0
	otherAccount.UserId = "other"
	otherAccount.Name = "other"
	if err := db.Db.Create(&otherAccount).Error; err != nil {
		t.Fatal(err)
	}
	other := *sp
	other.ID = 0
	other.AccountId = otherAccount.ID
	other.BaseCid = "other"
	other.LocalPath = t.TempDir()
	if err := db.Db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	moved := retryFile(t, &other, "first")
	independent := retryFile(t, sp, "independent")
	changed := false
	// 领取与申请范围之间的屏障：模拟用户在此时将另一个目录改到相同目标。
	if err := db.Db.Callback().Update().After("gorm:update").Register("move_after_claim", func(tx *gorm.DB) {
		task, ok := tx.Statement.Model.(*models.StrmGenerationTask)
		if !ok || task.ID != moved.ID || changed {
			return
		}
		values, ok := tx.Statement.Dest.(map[string]any)
		if !ok || values["status"] != models.StrmGenerationStatusRunning {
			return
		}
		changed = true
		if err := tx.Session(&gorm.Session{NewDB: true}).Model(&models.SyncPath{}).Where("id = ?", other.ID).Update("local_path", sp.LocalPath).Error; err != nil {
			tx.AddError(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	writes := 0
	service := NewStrmGenerationService()
	service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) { return true, nil }
	service.compareStrm = func(*SyncStrm, *SyncFileCache) int { return 0 }
	service.processStrmFile = func(*SyncStrm, *SyncFileCache) error { writes++; return nil }
	if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 5); n != 1 || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if err := db.Db.First(moved, moved.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.First(independent, independent.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !changed || writes != 1 || moved.Status != models.StrmGenerationStatusPending || independent.Status != models.StrmGenerationStatusCompleted {
		t.Fatalf("changed=%v writes=%d moved=%s independent=%s", changed, writes, moved.Status, independent.Status)
	}
	// 下一轮筛选看到新目录位置，不再反复领取冲突项。
	if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 5); n != 0 || err != nil {
		t.Fatalf("next n=%d err=%v", n, err)
	}
}

func TestGenerationRetryConfirmedDetailWaits(t *testing.T) {
	for _, fault := range []string{"", "return pending", "read scopes"} {
		t.Run(fault, func(t *testing.T) {
			_, sp := setupStrmGenerationServiceTestDB(t)
			first := retryFile(t, sp, "first")
			retryParent(t, first)
			if err := db.Db.Model(first).Updates(map[string]any{"retry_count": 1, "last_retried_at": time.Now().UTC().UnixMilli()}).Error; err != nil {
				t.Fatal(err)
			}
			moved := retryFile(t, sp, "moved")
			independent := retryFile(t, sp, "independent")
			claimed := false
			if err := db.Db.Callback().Update().Before("gorm:update").Register("detail_after_claim", func(tx *gorm.DB) {
				task, ok := tx.Statement.Model.(*models.StrmGenerationTask)
				if !ok {
					return
				}
				values, ok := tx.Statement.Dest.(map[string]any)
				if !ok {
					return
				}
				if task.ID == moved.ID && values["status"] == models.StrmGenerationStatusRunning {
					task.FileSize = 0
					claimed = true
				}
				if fault == "return pending" && values["status"] == models.StrmGenerationStatusPending {
					tx.AddError(errors.New("pending save failed"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			// 只在复查旧文件范围时失败，不影响已完成的领取筛选。
			if err := db.Db.Callback().Query().Before("gorm:query").Register("retry_scope_read", func(tx *gorm.DB) {
				if fault == "read scopes" && claimed && tx.Statement.Table == "sync_files" && slices.Contains(tx.Statement.Selects, "file_name") {
					tx.AddError(errors.New("scope read failed"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			service := NewStrmGenerationService()
			writes, details := 0, 0
			service.detailByFileID = func(context.Context, *SyncStrm, string) (*SyncFileCache, error) {
				details++
				return &SyncFileCache{
					FileId: moved.FileId, PickCode: moved.PickCode, ParentId: "root", FileName: "first.mkv", Path: "/remote", FileSize: 1, MTime: 1, Sha1: "sha", SourceType: sp.SourceType,
				}, nil
			}
			service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) { return true, nil }
			service.compareStrm = func(*SyncStrm, *SyncFileCache) int { return 0 }
			service.processStrmFile = func(*SyncStrm, *SyncFileCache) error { writes++; return nil }
			n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 5)
			if fault == "" {
				if n != 1 || err != nil || writes != 1 {
					t.Fatalf("n=%d err=%v writes=%d", n, err, writes)
				}
			} else if err == nil || writes != 0 {
				t.Fatalf("n=%d err=%v writes=%d", n, err, writes)
			}
			if err := db.Db.First(moved, moved.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.First(independent, independent.ID).Error; err != nil {
				t.Fatal(err)
			}
			want := models.StrmGenerationStatusPending
			if fault == "return pending" {
				want = models.StrmGenerationStatusRunning
			}
			if moved.Status != want || moved.RetryCount != 0 {
				t.Fatalf("moved=%+v", moved)
			}
			if fault == "" {
				if moved.FileName != "first.mkv" || details != 1 {
					t.Fatalf("moved=%+v details=%d", moved, details)
				}
				if n, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 5); n != 0 || err != nil {
					t.Fatalf("next n=%d err=%v", n, err)
				}
				if details != 1 {
					t.Fatalf("details=%d: confirmed dependency must be filtered next time", details)
				}
			}
		})
	}
}

func TestGenerationTaskScopesWithPathPreserves115RootAndRemotePaths(t *testing.T) {
	account, sp := setupStrmGenerationServiceTestDB(t)
	ctx := t.Context()

	t.Run("sanitized_root_parts", func(t *testing.T) {
		rootSP := *sp
		rootSP.ID = 101
		rootSP.SourceType = models.SourceType115
		rootSP.BaseCid = "root-115"
		parts := []cloudtypes.PathSegment{
			{FileId: "0"},
			{FileId: "root-115", Name: "Library/Media"},
		}
		rootSP.RemotePath = models.Raw115RootPath(parts)
		if err := rootSP.Set115RootPaths(parts); err != nil {
			t.Fatal(err)
		}
		task := &models.StrmGenerationTask{
			SyncPathId: rootSP.ID,
			AccountId:  account.ID,
			TaskType:   models.StrmGenerationTaskTypeFile,
			FileId:     "file-root",
			PickCode:   "pick-root",
			ParentId:   "root-115",
			Path:       rootSP.RemotePath,
			FileName:   "movie.mkv",
			FileSize:   1024,
			Mtime:      1700000000000,
			Sha1:       "sha-root",
		}
		scopes, err := generationTaskScopesWithPath(ctx, task, &rootSP)
		if err != nil {
			t.Fatalf("generationTaskScopesWithPath() error = %v", err)
		}
		wantRaw := filepath.ToSlash(filepath.Join(rootSP.LocalPath, "Library／Media", "movie.mkv"))
		wantStrm := filepath.ToSlash(filepath.Join(rootSP.LocalPath, "Library／Media", "movie.strm"))
		if len(scopes) < 2 || scopes[0].LocalPath != wantRaw || scopes[1].LocalPath != wantStrm {
			t.Fatalf("scopes = %+v，期望包含转义根本地路径 %q 和 %q", scopes, wantRaw, wantStrm)
		}
	})

	t.Run("backslash_root_normalized_paths", func(t *testing.T) {
		rootSP := *sp
		rootSP.ID = 104
		rootSP.SourceType = models.SourceType115
		rootSP.BaseCid = "root-115-bs"
		parts := []cloudtypes.PathSegment{
			{FileId: "0"},
			{FileId: "root-115-bs", Name: `Movies\2026`},
		}
		rootSP.RemotePath = models.Raw115RootPath(parts)
		if err := rootSP.Set115RootPaths(parts); err != nil {
			t.Fatal(err)
		}

		for _, tc := range []struct {
			name     string
			path     string
			wantRaw  string
			wantStrm string
		}{
			{
				name:     "normalized_root",
				path:     "/Movies/2026",
				wantRaw:  filepath.ToSlash(filepath.Join(rootSP.LocalPath, "Movies＼2026", "movie.mkv")),
				wantStrm: filepath.ToSlash(filepath.Join(rootSP.LocalPath, "Movies＼2026", "movie.strm")),
			},
			{
				name:     "normalized_subdir",
				path:     "/Movies/2026/Season 1",
				wantRaw:  filepath.ToSlash(filepath.Join(rootSP.LocalPath, "Movies＼2026", "Season 1", "movie.mkv")),
				wantStrm: filepath.ToSlash(filepath.Join(rootSP.LocalPath, "Movies＼2026", "Season 1", "movie.strm")),
			},
			{
				name:     "non_matching_sibling",
				path:     "/Movies/20260/a",
				wantRaw:  filepath.ToSlash(filepath.Join(rootSP.LocalPath, "Movies", "20260", "a", "movie.mkv")),
				wantStrm: filepath.ToSlash(filepath.Join(rootSP.LocalPath, "Movies", "20260", "a", "movie.strm")),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				task := &models.StrmGenerationTask{
					SyncPathId: rootSP.ID,
					AccountId:  account.ID,
					TaskType:   models.StrmGenerationTaskTypeFile,
					FileId:     "file-bs-" + tc.name,
					PickCode:   "pick-bs-" + tc.name,
					ParentId:   "parent-bs",
					Path:       tc.path,
					FileName:   "movie.mkv",
					FileSize:   1024,
					Mtime:      1700000000000,
					Sha1:       "sha-bs",
				}
				scopes, err := generationTaskScopesWithPath(ctx, task, &rootSP)
				if err != nil {
					t.Fatalf("generationTaskScopesWithPath(%q) error = %v", tc.path, err)
				}
				if len(scopes) < 2 || scopes[0].LocalPath != tc.wantRaw || scopes[1].LocalPath != tc.wantStrm {
					t.Fatalf("scopes(%q) = %+v，期望 %q 和 %q", tc.path, scopes, tc.wantRaw, tc.wantStrm)
				}
			})
		}
	})

	t.Run("task_remote_paths_json", func(t *testing.T) {
		subSP := *sp
		subSP.ID = 102
		subSP.SourceType = models.SourceType115
		subSP.BaseCid = "root-normal"
		subSP.RemotePath = "Media"
		subSP.RootPathParts = nil
		parts := []cloudtypes.PathSegment{
			{FileId: "0"},
			{FileId: "root-normal", Name: "Media"},
			{FileId: "sub-literal", Name: "A/B"},
		}
		rawParts, err := json.Marshal(parts)
		if err != nil {
			t.Fatal(err)
		}
		task := &models.StrmGenerationTask{
			SyncPathId:     subSP.ID,
			AccountId:      account.ID,
			TaskType:       models.StrmGenerationTaskTypeFile,
			FileId:         "file-sub",
			PickCode:       "pick-sub",
			ParentId:       "sub-literal",
			Path:           "Media/A/B",
			FileName:       "movie.mkv",
			FileSize:       1024,
			Mtime:          1700000000000,
			Sha1:           "sha-sub",
			RemotePathsStr: string(rawParts),
		}
		scopes, err := generationTaskScopesWithPath(ctx, task, &subSP)
		if err != nil {
			t.Fatalf("generationTaskScopesWithPath() error = %v", err)
		}
		wantRaw := filepath.ToSlash(filepath.Join(subSP.LocalPath, "Media", "A／B", "movie.mkv"))
		wantStrm := filepath.ToSlash(filepath.Join(subSP.LocalPath, "Media", "A／B", "movie.strm"))
		if len(scopes) < 2 || scopes[0].LocalPath != wantRaw || scopes[1].LocalPath != wantStrm {
			t.Fatalf("scopes = %+v，期望保留 RemotePathsStr 本地路径 %q 和 %q", scopes, wantRaw, wantStrm)
		}
	})

	t.Run("batch_parent_remote_paths_object_stays_broad", func(t *testing.T) {
		batchTask := &models.StrmGenerationTask{
			SyncPathId:     sp.ID,
			AccountId:      account.ID,
			TaskType:       models.StrmGenerationTaskTypeBatchFiles,
			RemotePathsStr: `{"items":[]}`,
		}
		scopes, err := generationTaskScopesWithPath(ctx, batchTask, sp)
		if err != nil || len(scopes) == 0 {
			t.Fatalf("batch_files 任务范围计算不应反序列化快照对象失败：scopes=%+v err=%v", scopes, err)
		}
	})

	t.Run("invalid_remote_paths_json_falls_back_to_broad_scope", func(t *testing.T) {
		badSP := *sp
		badSP.ID = 103
		badSP.SourceType = models.SourceType115
		badSP.BaseCid = "root-invalid-json"
		badSP.RemotePath = "Media"
		badSP.RootPathParts = nil
		task := &models.StrmGenerationTask{
			SyncPathId:     badSP.ID,
			AccountId:      account.ID,
			TaskType:       models.StrmGenerationTaskTypeFile,
			FileId:         "file-bad-json",
			PickCode:       "pick-bad-json",
			ParentId:       "root-invalid-json",
			Path:           "Media",
			FileName:       "movie.mkv",
			FileSize:       1024,
			Mtime:          1700000000000,
			Sha1:           "sha-bad-json",
			RemotePathsStr: `{malformed-json`,
		}
		scopes, err := generationTaskScopesWithPath(ctx, task, &badSP)
		wantBroad := badSP.Scope()
		wantBroad.SyncPathID = 0
		if err != nil || len(scopes) != 1 || scopes[0] != wantBroad {
			t.Fatalf("损坏 RemotePathsStr 应保守回退到宽范围而非报错：scopes=%+v want=%+v err=%v", scopes, wantBroad, err)
		}

		// 验证存在 finalizing blocker 时，损坏行不会阻塞整个队列选型。
		blocker := retryFile(t, sp, "blocker-ok")
		if err := db.Db.Model(blocker).Updates(map[string]any{
			"status":          models.StrmGenerationStatusFinalizing,
			"retry_count":     1,
			"last_retried_at": time.Now().UTC().UnixMilli(),
		}).Error; err != nil {
			t.Fatal(err)
		}
		corruptPending := retryFile(t, sp, "corrupt-pending")
		if err := db.Db.Model(corruptPending).Update("remote_paths_json", `{malformed-json`).Error; err != nil {
			t.Fatal(err)
		}
		healthyOtherSP := *sp
		healthyOtherSP.ID = 0
		healthyOtherSP.BaseCid = "other-healthy-root"
		healthyOtherSP.RemotePath = "/other-healthy"
		healthyOtherSP.LocalPath = t.TempDir()
		if err := db.Db.Create(&healthyOtherSP).Error; err != nil {
			t.Fatal(err)
		}
		healthyPending := retryFile(t, &healthyOtherSP, "healthy-pending")
		selected, err := selectGenerationTasks(ctx, 5, []*models.StrmGenerationTask{blocker})
		if err != nil {
			t.Fatalf("损坏 RemotePathsStr 阻塞了队列选型：%v", err)
		}
		if len(selected) != 1 || selected[0].ID != healthyPending.ID {
			t.Fatalf("应跳过同同步根的损坏任务并选出独立健康任务：selected=%+v want=%d", selected, healthyPending.ID)
		}
	})
}

func TestStrmGenerationServiceRedactsAccessTokenInPersistedLastError(t *testing.T) {
	account, sp := setupStrmGenerationServiceTestDB(t)
	const secret = "baidu-secret-access-token-987654"
	rawErr := helpers.WithLogSecrets(
		fmt.Errorf("请求百度接口失败 https://pan.baidu.com/rest/2.0/xpan/file?method=list&access_token=%s 回显=%s", secret, secret),
		secret,
	)

	standalone := retryFile(t, sp, "standalone-redact")
	parent := &models.StrmGenerationTask{
		Source:      models.StrmGenerationSourceWebhook,
		TaskType:    models.StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  sp.ID,
		AccountId:   account.ID,
		TotalItems:  1,
		Status:      models.StrmGenerationStatusWaitingChildren,
		RequestHash: "redact-service:parent",
	}
	if err := db.Db.Create(parent).Error; err != nil {
		t.Fatal(err)
	}
	child := &models.StrmGenerationTask{
		Source:       models.StrmGenerationSourceWebhook,
		TaskType:     models.StrmGenerationTaskTypeFile,
		ParentTaskId: parent.ID,
		SyncPathId:   sp.ID,
		AccountId:    account.ID,
		FileId:       "child-redact",
		PickCode:     "child-redact",
		ParentId:     "root",
		Path:         "/remote",
		FileName:     "child-redact.mkv",
		FileSize:     1,
		Mtime:        1,
		Sha1:         "sha",
		Status:       models.StrmGenerationStatusPending,
		RequestHash:  "redact-service:child",
	}
	if err := db.Db.Create(child).Error; err != nil {
		t.Fatal(err)
	}

	service := NewStrmGenerationService()
	service.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) {
		return false, rawErr
	}

	processed, err := ProcessPendingStrmGenerationTasks(t.Context(), service, 10)
	if err != nil || processed != 2 {
		t.Fatalf("ProcessPendingStrmGenerationTasks() processed=%d err=%v，期望 2, nil", processed, err)
	}

	for _, id := range []uint{standalone.ID, child.ID} {
		saved, err := models.GetStrmGenerationTaskByID(id)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Status != models.StrmGenerationStatusFailed || saved.LastError == "" {
			t.Fatalf("任务 %d 状态异常：%+v", id, saved)
		}
		if strings.Contains(saved.LastError, secret) {
			t.Fatalf("任务 %d 数据库 last_error 泄露明文 access_token：%q", id, saved.LastError)
		}
	}
}
