package syncstrm

import (
	"path/filepath"
	"testing"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

func TestActiveMetadataReplacementScope(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*models.DbDownloadTask)
		want   bool
	}{
		{"pending", func(*models.DbDownloadTask) {}, true},
		{"downloading", func(task *models.DbDownloadTask) { task.Status = models.DownloadStatusDownloading }, true},
		{"completed", func(task *models.DbDownloadTask) { task.Status = models.DownloadStatusCompleted }, false},
		{"failed", func(task *models.DbDownloadTask) { task.Status = models.DownloadStatusFailed }, false},
		{"account", func(task *models.DbDownloadTask) { task.AccountId++ }, false},
		{"sync_path", func(task *models.DbDownloadTask) { task.SyncPathId++ }, false},
		{"target", func(task *models.DbDownloadTask) { task.LocalFullPath += ".other" }, false},
		{"missing_only", func(task *models.DbDownloadTask) { task.ReplaceBaseline = "" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newScanResultTestSync(t)
			if err := db.Db.AutoMigrate(&models.DbDownloadTask{}); err != nil {
				t.Fatal(err)
			}
			task := models.DbDownloadTask{Source: models.DownloadSourceLocalFile, SourceType: s.Account.SourceType, AccountId: s.Account.ID, SyncPathId: s.SyncPathId, LocalFullPath: "/target/movie.nfo", ReplaceBaseline: "baseline", Status: models.DownloadStatusPending}
			tc.change(&task)
			if err := db.Db.Create(&task).Error; err != nil {
				t.Fatal(err)
			}
			got, err := s.hasActiveMetadataReplacement("/target/movie.nfo")
			if err != nil || got != tc.want {
				t.Fatalf("active=%v err=%v want=%v", got, err, tc.want)
			}
		})
	}
}

func TestActiveMetadataReplacementTmpSyncPath(t *testing.T) {
	t.Run("subsequent_tmp_sync_detects_persisted_zero_sync_path_replacement", func(t *testing.T) {
		run1 := newScanResultTestSync(t)
		if err := db.Db.AutoMigrate(&models.DbDownloadTask{}, &models.EmbyMediaSyncFile{}, &models.EmbyLibrarySyncPath{}); err != nil {
			t.Fatal(err)
		}
		account := &models.Account{ID: 42, SourceType: models.SourceType115}
		targetDir := t.TempDir()
		run1.Account = account
		run1.TargetPath = targetDir
		run1.SourcePath = "/Media"
		run1.TmpSyncPath = true
		run1.SyncPathId = 1700000000000000001 // 模拟首次临时同步生成的 UnixNano 假 ID

		cacheItem := &SyncFileCache{
			SourceType: models.SourceType115,
			FileId:     "meta-tmp-1",
			ParentId:   "root-meta",
			Path:       "/Media",
			FileName:   "movie.nfo",
			PickCode:   "pc-meta-tmp-1",
			IsMeta:     true,
		}
		sf := cacheItem.GetSyncFile(run1, "")
		if err := run1.addMetaDownloadTask(sf, "baseline-v1"); err != nil {
			t.Fatalf("addMetaDownloadTask failed: %v", err)
		}

		var persisted models.DbDownloadTask
		if err := db.Db.Where("remote_pick_code = ?", "pc-meta-tmp-1").First(&persisted).Error; err != nil {
			t.Fatalf("query persisted replacement task failed: %v", err)
		}
		if persisted.SyncPathId != 0 {
			t.Fatalf("expected tmp sync download task SyncPathId=0, got %d", persisted.SyncPathId)
		}

		// 第二次临时同步拥有全新的 UnixNano SyncPathId，也必须识别到 sync_path_id = 0 的活跃替换任务。
		run2 := &SyncStrm{
			Context:     t.Context(),
			Account:     account,
			TargetPath:  targetDir,
			SourcePath:  "/Media",
			TmpSyncPath: true,
			SyncPathId:  1700000000000009999,
		}
		got, err := run2.hasActiveMetadataReplacement(persisted.LocalFullPath)
		if err != nil || !got {
			t.Fatalf("subsequent tmp sync should detect active replacement: active=%v err=%v", got, err)
		}

		// 切换到下载中状态仍应命中。
		if err := db.Db.Model(&models.DbDownloadTask{}).Where("id = ?", persisted.ID).
			Update("status", models.DownloadStatusDownloading).Error; err != nil {
			t.Fatal(err)
		}
		got, err = run2.hasActiveMetadataReplacement(persisted.LocalFullPath)
		if err != nil || !got {
			t.Fatalf("subsequent tmp sync should detect downloading replacement: active=%v err=%v", got, err)
		}

		// 不同本地目标路径不应误命中。
		otherPath := filepath.Join(targetDir, "other.nfo")
		got, err = run2.hasActiveMetadataReplacement(otherPath)
		if err != nil || got {
			t.Fatalf("different local path should not match: active=%v err=%v", got, err)
		}
	})

	t.Run("tmp_sync_isolates_from_persisted_sync_path_and_terminal_tasks", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			change func(*models.DbDownloadTask)
			want   bool
		}{
			{"zero_sync_path_pending", func(*models.DbDownloadTask) {}, true},
			{"zero_sync_path_downloading", func(task *models.DbDownloadTask) { task.Status = models.DownloadStatusDownloading }, true},
			{"non_zero_sync_path", func(task *models.DbDownloadTask) { task.SyncPathId = 7 }, false},
			{"synthetic_id_mismatch_persisted", func(task *models.DbDownloadTask) { task.SyncPathId = 1700000000000001234 }, false},
			{"completed", func(task *models.DbDownloadTask) { task.Status = models.DownloadStatusCompleted }, false},
			{"missing_baseline", func(task *models.DbDownloadTask) { task.ReplaceBaseline = "" }, false},
			{"different_account", func(task *models.DbDownloadTask) { task.AccountId++ }, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := newScanResultTestSync(t)
				if err := db.Db.AutoMigrate(&models.DbDownloadTask{}); err != nil {
					t.Fatal(err)
				}
				s.TmpSyncPath = true
				s.SyncPathId = 1700000000000001234
				task := models.DbDownloadTask{
					Source:          models.DownloadSourceLocalFile,
					SourceType:      s.Account.SourceType,
					AccountId:       s.Account.ID,
					SyncPathId:      0,
					LocalFullPath:   "/target/tmp-movie.nfo",
					ReplaceBaseline: "baseline-tmp",
					Status:          models.DownloadStatusPending,
				}
				tc.change(&task)
				if err := db.Db.Create(&task).Error; err != nil {
					t.Fatal(err)
				}
				got, err := s.hasActiveMetadataReplacement("/target/tmp-movie.nfo")
				if err != nil || got != tc.want {
					t.Fatalf("active=%v err=%v want=%v", got, err, tc.want)
				}
			})
		}
	})
}
