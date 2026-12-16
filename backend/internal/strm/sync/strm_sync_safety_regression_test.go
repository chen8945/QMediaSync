package syncstrm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
)

// TestMemorySyncCacheCaseInsensitiveLookupAndOwnerPreservation 覆盖 A2：
// 1) 大小写不敏感索引下按不同大小写和分隔符查询/更新/删除均命中同一槽位；
// 2) 删除非 owner 败者记录不得误清同路径胜出 owner；
// 3) Windows 实盘目录大小写与远端不同时，本地核对不得误删有效 STRM 与元数据。
func TestMemorySyncCacheCaseInsensitiveLookupAndOwnerPreservation(t *testing.T) {
	cache := NewMemorySyncCache(1)
	cache.caseInsensitive = true

	winner := &SyncFileCache{
		SourceType:    models.SourceType115,
		FileId:        "winner",
		ParentId:      "dir1",
		FileName:      "Movie.mkv",
		Path:          "Media/Movies",
		LocalFilePath: "C:/STRM/Media/Movies/Movie.strm",
		FileType:      cloudtypes.TypeFile,
		IsVideo:       true,
	}
	loser := &SyncFileCache{
		SourceType:    models.SourceType115,
		FileId:        "loser",
		ParentId:      "dir1",
		FileName:      "movie.mp4",
		Path:          "Media/Movies",
		LocalFilePath: "C:/STRM/Media/Movies/movie.strm",
		FileType:      cloudtypes.TypeFile,
		IsVideo:       true,
	}
	if err := cache.Insert(loser); err != nil {
		t.Fatal(err)
	}
	if err := cache.Insert(winner); err != nil {
		t.Fatal(err)
	}
	cache.SetLocalPathOwner(winner.LocalFilePath, winner)

	for _, query := range []string{
		"c:/strm/media/movies/movie.strm",
		`C:\STRM\MEDIA\MOVIES\MOVIE.STRM`,
		"C:/STRM/Media/Movies/Movie.strm",
	} {
		got, err := cache.GetByLocalPath(query)
		if err != nil || got != winner {
			t.Fatalf("GetByLocalPath(%q) = (%v, %v), want winner", query, got, err)
		}
		if !cache.ExistsByLocalPath(query) {
			t.Fatalf("ExistsByLocalPath(%q) = false, want true", query)
		}
	}

	// 删除败者记录不得把同一路径槽位上的胜出 owner 一并抹掉。
	if err := cache.DeleteByFileId("loser"); err != nil {
		t.Fatal(err)
	}
	if got, err := cache.GetByLocalPath("c:/strm/media/movies/movie.strm"); err != nil || got != winner {
		t.Fatalf("删除非 owner 败者后胜出者丢失：got=%v err=%v", got, err)
	}

	if err := cache.DeleteByFileId("winner"); err != nil {
		t.Fatal(err)
	}
	if cache.ExistsByLocalPath("c:/strm/media/movies/movie.strm") {
		t.Fatal("删除 owner 后本地路径索引未清理")
	}

	if runtime.GOOS == "windows" {
		s, _ := new115UploadParentSync(t)
		s.Config.NetNotFoundFileAction = models.SyncTreeItemMetaActionDelete
		diskDir := filepath.Join(s.TargetPath, "Media", "movies")
		diskStrm := filepath.Join(diskDir, "film.strm")
		diskMeta := filepath.Join(diskDir, "film.nfo")
		writeScopeFile(t, diskStrm)
		writeScopeFile(t, diskMeta)
		// 远端缓存使用不同大小写（Movies / Film），模拟 Windows 预存大小写目录或大小写重命名。
		for _, item := range []*SyncFileCache{
			{
				SourceType:    models.SourceType115,
				FileId:        "dir-movies",
				ParentId:      "root",
				FileName:      "Movies",
				Path:          "Media",
				FileType:      v115open.TypeDir,
				LocalFilePath: filepath.ToSlash(filepath.Join(s.TargetPath, "Media", "Movies")),
			},
			{
				SourceType:    models.SourceType115,
				FileId:        "vid-film",
				ParentId:      "dir-movies",
				FileName:      "Film.mkv",
				Path:          "Media/Movies",
				FileType:      cloudtypes.TypeFile,
				IsVideo:       true,
				LocalFilePath: filepath.ToSlash(filepath.Join(s.TargetPath, "Media", "Movies", "Film.strm")),
			},
			{
				SourceType:    models.SourceType115,
				FileId:        "meta-film",
				ParentId:      "dir-movies",
				FileName:      "Film.nfo",
				Path:          "Media/Movies",
				FileType:      cloudtypes.TypeFile,
				IsMeta:        true,
				LocalFilePath: filepath.ToSlash(filepath.Join(s.TargetPath, "Media", "Movies", "Film.nfo")),
			},
		} {
			if err := s.memSyncCache.Insert(item); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.compareLocalFilesWithTempTable(); err != nil {
			t.Fatal(err)
		}
		requireScopeFile(t, diskStrm, true)
		requireScopeFile(t, diskMeta, true)
	}
}

// TestOpenListPaginationIntegrityRejectsTruncatedDriftedDuplicateAndInvalid 覆盖 A5：
// 验证 OpenList 分页在缺页、翻页中途 total=0/漂移、跨页重名、非法名称时均报错并保护本地文件。
func TestOpenListPaginationIntegrityRejectsTruncatedDriftedDuplicateAndInvalid(t *testing.T) {
	logger := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	oldLogger := helpers.OpenListLog
	helpers.OpenListLog = logger
	openlist.SetRateLimitConfig(0, 0, 0)
	t.Cleanup(func() {
		helpers.OpenListLog = oldLogger
		openlist.SetRateLimitConfig(0, openlist.DEFAULT_MAX_RETRIES, openlist.DEFAULT_RETRY_DELAY)
	})

	makeItems := func(start, count int) []map[string]any {
		items := make([]map[string]any, 0, count)
		for i := range count {
			items = append(items, map[string]any{
				"name":     fmt.Sprintf("ep-%03d.mkv", start+i),
				"size":     1024,
				"is_dir":   false,
				"modified": "2026-01-01T00:00:00Z",
			})
		}
		return items
	}

	cases := []struct {
		name      string
		wantErr   bool
		wantCount int
		handler   func(page int) (int64, []map[string]any)
	}{
		{
			name:    "页2返回total=0静默截断",
			wantErr: true,
			handler: func(page int) (int64, []map[string]any) {
				if page == 1 {
					return 60, makeItems(1, 50)
				}
				return 0, []map[string]any{}
			},
		},
		{
			name:    "页1条目数少于页长",
			wantErr: true,
			handler: func(page int) (int64, []map[string]any) {
				return 60, makeItems(1, 20)
			},
		},
		{
			name:    "翻页中途total漂移",
			wantErr: true,
			handler: func(page int) (int64, []map[string]any) {
				if page == 1 {
					return 60, makeItems(1, 50)
				}
				return 61, makeItems(51, 11)
			},
		},
		{
			name:    "跨页条目重名",
			wantErr: true,
			handler: func(page int) (int64, []map[string]any) {
				if page == 1 {
					return 60, makeItems(1, 50)
				}
				dup := makeItems(50, 10) // ep-050.mkv 与第 1 页重复
				return 60, dup
			},
		},
		{
			name:    "包含路径分隔符非法文件名",
			wantErr: true,
			handler: func(page int) (int64, []map[string]any) {
				return 1, []map[string]any{{
					"name":     "bad/name.mkv",
					"size":     1024,
					"is_dir":   false,
					"modified": "2026-01-01T00:00:00Z",
				}}
			},
		},
		{
			name:      "合法多页含首尾空格名称",
			wantErr:   false,
			wantCount: 52,
			handler: func(page int) (int64, []map[string]any) {
				if page == 1 {
					return 52, makeItems(1, 50)
				}
				return 52, []map[string]any{
					{"name": " lead.mkv", "size": 1024, "is_dir": false, "modified": "2026-01-01T00:00:00Z"},
					{"name": "trail.mkv ", "size": 1024, "is_dir": false, "modified": "2026-01-01T00:00:00Z"},
				}
			},
		},
		{
			name:      "兼容服务端单页全量返回",
			wantErr:   false,
			wantCount: 55,
			handler: func(page int) (int64, []map[string]any) {
				return 55, makeItems(1, 55)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Page int `json:"page"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				total, content := tc.handler(req.Page)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 200,
					"data": map[string]any{
						"total":   total,
						"content": content,
					},
				})
			}))
			t.Cleanup(server.Close)

			client := openlist.NewTemporaryClient(server.URL, "", "", "fixture-token")
			t.Cleanup(func() { _ = client.Close() })
			driver := NewOpenListDriver(client)
			driver.SetSyncStrm(&SyncStrm{Sync: &models.Sync{}, Logger: logger})

			files, err := driver.GetNetFileFiles(t.Context(), "/media", "/media")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望分页校验失败，实际返回 %d 条且无错", len(files))
				}
				return
			}
			if err != nil {
				t.Fatalf("合法分页返回错误：%v", err)
			}
			if len(files) != tc.wantCount {
				t.Fatalf("返回条目数=%d，期望 %d", len(files), tc.wantCount)
			}
		})
	}

	// 端到端验证：分页中途截断时 StartOther 记录目录失败，本地核对必须保留该目录下已有 STRM。
	t.Run("分页截断端到端保护本地已有STRM", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Page int `json:"page"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			if req.Page == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"total": 60, "content": makeItems(1, 50)}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"total": 0, "content": []map[string]any{}}})
		}))
		t.Cleanup(server.Close)

		targetRoot := t.TempDir()
		existingStrm := filepath.Join(targetRoot, "media", "ep-060.strm")
		writeScopeFile(t, existingStrm)

		client := openlist.NewTemporaryClient(server.URL, "", "", "fixture-token")
		t.Cleanup(func() { _ = client.Close() })
		s := &SyncStrm{
			Context:       t.Context(),
			Account:       &models.Account{SourceType: models.SourceTypeOpenList},
			SourcePath:    "/media",
			SourcePathId:  "/media",
			TargetPath:    targetRoot,
			TmpSyncPath:   true,
			Sync:          &models.Sync{},
			Logger:        logger,
			memSyncCache:  NewMemorySyncCache(1),
			PathErrChan:   make(chan error, 1),
			PathWorkerMax: 1,
			Config:        SyncStrmConfig{VideoExt: []string{".mkv"}},
		}
		driver := NewOpenListDriver(client)
		driver.SetSyncStrm(s)
		s.SyncDriver = driver
		s.StartOther()
		if err := s.compareLocalFilesWithTempTable(); err != nil {
			t.Fatal(err)
		}
		requireScopeFile(t, existingStrm, true)
		if len(s.scanResultSnapshot().Failures) == 0 {
			t.Fatal("分页截断未记录目录扫描失败")
		}
	})
}

// Test115ProtectedDescendantStillConfirmsParentUploadMetadata 覆盖 B3：
// 当父目录下有被排除/失败的子目录导致 cleanupProtected(parent, true)==true 时，
// 仍须先确认父目录并上传直属元数据，绝不可跳过父目录确认而误删 tvshow.nfo / poster.jpg。
func Test115ProtectedDescendantStillConfirmsParentUploadMetadata(t *testing.T) {
	s, old := new115UploadParentSync(t)
	s.Config.DelEmptyLocalDir = true
	// 父目录 Media/Empty 下存在受保护子目录 Extras 与合法直属元数据 tvshow.nfo。
	extrasDir := filepath.Join(old.LocalFilePath, "Extras")
	extrasFile := filepath.Join(extrasDir, "trailer.strm")
	tvshowNfo := filepath.Join(old.LocalFilePath, "tvshow.nfo")
	writeScopeFile(t, extrasFile)
	writeScopeFile(t, tvshowNfo)
	s.recordScanFailure("Media/Empty/Extras", errors.New("子目录读取失败"))

	if !s.cleanupProtected(old.LocalFilePath, true) {
		t.Fatal("测试前置不成立：cleanupProtected(parent, true) 应因受保护子目录返回 true")
	}

	detailCalls := 0
	s.SyncDriver = &uploadParent115Driver{
		detail: func(_ context.Context, id string) (*SyncFileCache, error) {
			detailCalls++
			return uploadParent115Detail(id), nil
		},
	}

	if err := s.compareLocalFilesWithTempTable(); err != nil {
		t.Fatal(err)
	}
	if detailCalls != 1 {
		t.Fatalf("未在受保护后代场景下确认父目录：detailCalls=%d，期望 1", detailCalls)
	}
	requireScopeFile(t, tvshowNfo, true)
	requireScopeFile(t, extrasFile, true)
	requireScopeFile(t, old.LocalFilePath, true)
	if s.NewUpload != 1 {
		t.Fatalf("直属元数据未入队上传：NewUpload=%d，期望 1", s.NewUpload)
	}

	// 仅存在受保护子文件而无其他可上传元数据时，不应多余发起远端父目录确认调用。
	s2, old2 := new115UploadParentSync(t)
	protectedNfo := filepath.Join(old2.LocalFilePath, "failed.nfo")
	writeScopeFile(t, protectedNfo)
	s2.recordLocalFileFailure(protectedNfo, errors.New("前置处理失败"))
	extraCalls := 0
	s2.SyncDriver = &uploadParent115Driver{
		detail: func(_ context.Context, id string) (*SyncFileCache, error) {
			extraCalls++
			return uploadParent115Detail(id), nil
		},
	}
	if err := s2.compareLocalFilesWithTempTable(); err != nil {
		t.Fatal(err)
	}
	if extraCalls != 0 {
		t.Fatalf("仅含受保护子文件时不应发起远端父目录确认：extraCalls=%d", extraCalls)
	}
	requireScopeFile(t, protectedNfo, true)
}

// Test115HistoricalDirsSkippedAfterIncompleteLedgerAndStaleFileHints 覆盖 B4：
// 1) 上次需要账本的同步为 interrupted/failed（即便后续有 not_required 失败同步）时跳过 historicalPaths；
// 2) 历史 TypeDir 与已更新 TypeFile 位置矛盾时淘汰该目录及其全部后代 TypeDir；
// 3) invalidateStale115DirCache 在 115 单文件更新后级联清理过时父目录与后代 TypeDir，一致时零写回。
func Test115HistoricalDirsSkippedAfterIncompleteLedgerAndStaleFileHints(t *testing.T) {
	t.Run("上次后台账本未完成时跳过历史目录复用", func(t *testing.T) {
		s, _ := new115UploadParentSync(t)
		interrupted := realtime.SyncLedgerInterrupted
		notRequired := realtime.SyncLedgerNotRequired
		if err := db.Db.Create(&models.Sync{
			SyncPathId:   s.SyncPathId,
			Status:       models.SyncStatusCompleted,
			LedgerStatus: &interrupted,
		}).Error; err != nil {
			t.Fatal(err)
		}
		// 紧随其后的前台失败（ledger_status=not_required）不得掩盖前一次中断账本。
		if err := db.Db.Create(&models.Sync{
			SyncPathId:   s.SyncPathId,
			Status:       models.SyncStatusFailed,
			LedgerStatus: &notRequired,
		}).Error; err != nil {
			t.Fatal(err)
		}
		n, err := s.GetExistsPath()
		if err != nil {
			t.Fatal(err)
		}
		if n != 0 || len(s.sync115.historicalPaths) != 0 {
			t.Fatalf("未跳过中断账本后的历史目录缓存：count=%d historical=%+v", n, s.sync115.historicalPaths)
		}

		// 当新一轮同步账本完整完成后，恢复历史目录复用。
		completed := realtime.SyncLedgerCompleted
		if err := db.Db.Create(&models.Sync{
			SyncPathId:   s.SyncPathId,
			Status:       models.SyncStatusCompleted,
			LedgerStatus: &completed,
		}).Error; err != nil {
			t.Fatal(err)
		}
		n, err = s.GetExistsPath()
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("账本完成后未恢复历史目录复用：count=%d，期望 1", n)
		}
	})

	t.Run("TypeFile与历史TypeDir矛盾时淘汰整棵过时子树", func(t *testing.T) {
		s, old := new115UploadParentSync(t)
		rows := []models.SyncFile{
			{
				SyncPathId: s.SyncPathId, AccountId: s.Account.ID, SourceType: models.SourceType115,
				FileId: "moved-parent", ParentId: "root", FileName: "OldName", RemoteDirPath: "Media",
				FileType: v115open.TypeDir,
			},
			{
				SyncPathId: s.SyncPathId, AccountId: s.Account.ID, SourceType: models.SourceType115,
				FileId: "moved-child", ParentId: "moved-parent", FileName: "Season 1", RemoteDirPath: "Media/OldName",
				FileType: v115open.TypeDir,
			},
			{
				SyncPathId: s.SyncPathId, AccountId: s.Account.ID, SourceType: models.SourceType115,
				FileId: "webhook-video", ParentId: "moved-parent", FileName: "ep1.mkv", RemoteDirPath: "Media/NewName",
				FileType: cloudtypes.TypeFile, IsVideo: true,
			},
		}
		if err := db.Db.Create(&rows).Error; err != nil {
			t.Fatal(err)
		}
		n, err := s.GetExistsPath()
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("期望仅保留无关目录 old(count=1)，实际 count=%d historical=%+v", n, s.sync115.historicalPaths)
		}
		if _, ok := s.sync115.historicalPaths[old.FileId]; !ok {
			t.Fatal("无关有效目录缓存被误淘汰")
		}
		if _, ok := s.sync115.historicalPaths["moved-parent"]; ok {
			t.Fatal("过时父目录未被淘汰")
		}
		if _, ok := s.sync115.historicalPaths["moved-child"]; ok {
			t.Fatal("过时后代目录未被级联淘汰")
		}
	})

	t.Run("TypeFile同路径换主时淘汰旧TypeDir", func(t *testing.T) {
		s, old := new115UploadParentSync(t)
		rows := []models.SyncFile{
			{
				SyncPathId: s.SyncPathId, AccountId: s.Account.ID, SourceType: models.SourceType115,
				FileId: "dir-old", ParentId: "root", FileName: "Movies", RemoteDirPath: "Media",
				FileType: v115open.TypeDir,
			},
			{
				SyncPathId: s.SyncPathId, AccountId: s.Account.ID, SourceType: models.SourceType115,
				FileId: "dir-old-sub", ParentId: "dir-old", FileName: "Action", RemoteDirPath: "Media/Movies",
				FileType: v115open.TypeDir,
			},
			{
				SyncPathId: s.SyncPathId, AccountId: s.Account.ID, SourceType: models.SourceType115,
				FileId: "file-in-new-dir", ParentId: "dir-new", FileName: "film.mkv", RemoteDirPath: "Media/Movies",
				FileType: cloudtypes.TypeFile, IsVideo: true,
			},
		}
		if err := db.Db.Create(&rows).Error; err != nil {
			t.Fatal(err)
		}
		n, err := s.GetExistsPath()
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("同路径换主后应仅保留无关目录 old(count=1)，实际 count=%d historical=%+v", n, s.sync115.historicalPaths)
		}
		if _, ok := s.sync115.historicalPaths[old.FileId]; !ok {
			t.Fatal("无关有效目录被误淘汰")
		}
		if _, ok := s.sync115.historicalPaths["dir-old"]; ok {
			t.Fatal("已被同路径新父 ID 取代的旧目录未被淘汰")
		}
		if _, ok := s.sync115.historicalPaths["dir-old-sub"]; ok {
			t.Fatal("已被取代旧目录的后代未被级联淘汰")
		}
	})

	t.Run("invalidateStale115DirCache级联清理过时父目录与后代", func(t *testing.T) {
		s, old := new115UploadParentSync(t)
		rows := []models.SyncFile{
			{
				SyncPathId: s.SyncPathId, AccountId: s.Account.ID, SourceType: models.SourceType115,
				FileId: "dir-p", ParentId: "root", FileName: "Before", RemoteDirPath: "Media",
				FileType: v115open.TypeDir,
			},
			{
				SyncPathId: s.SyncPathId, AccountId: s.Account.ID, SourceType: models.SourceType115,
				FileId: "dir-c", ParentId: "dir-p", FileName: "Sub", RemoteDirPath: "Media/Before",
				FileType: v115open.TypeDir,
			},
		}
		if err := db.Db.Create(&rows).Error; err != nil {
			t.Fatal(err)
		}
		// 路径一致时不删除任何记录。
		sameFile := &models.SyncFile{
			SyncPathId: s.SyncPathId, AccountId: s.Account.ID, SourceType: models.SourceType115,
			FileType: cloudtypes.TypeFile, FileId: "f1", ParentId: "dir-p", RemoteDirPath: "Media/Before",
		}
		if err := invalidateStale115DirCache(t.Context(), sameFile); err != nil {
			t.Fatal(err)
		}
		var count int64
		if err := db.Db.Model(&models.SyncFile{}).Where("file_type = ?", v115open.TypeDir).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 3 {
			t.Fatalf("路径一致时不应删除任何 TypeDir：count=%d，期望 3", count)
		}

		// 路径变化后级联清理 dir-p 与 dir-c，但保留无关目录 old。
		movedFile := &models.SyncFile{
			SyncPathId: s.SyncPathId, AccountId: s.Account.ID, SourceType: models.SourceType115,
			FileType: cloudtypes.TypeFile, FileId: "f1", ParentId: "dir-p", RemoteDirPath: "Media/After",
		}
		if err := invalidateStale115DirCache(t.Context(), movedFile); err != nil {
			t.Fatal(err)
		}
		var remaining []models.SyncFile
		if err := db.Db.Where("file_type = ?", v115open.TypeDir).Find(&remaining).Error; err != nil {
			t.Fatal(err)
		}
		if len(remaining) != 1 || remaining[0].FileId != old.FileId {
			t.Fatalf("级联清理结果异常：remaining=%+v", remaining)
		}
	})

	t.Run("invalidateStale115DirCache同路径换主级联清理旧TypeDir", func(t *testing.T) {
		s, old := new115UploadParentSync(t)
		rows := []models.SyncFile{
			{
				SyncPathId: s.SyncPathId, AccountId: s.Account.ID, SourceType: models.SourceType115,
				FileId: "old-owner", ParentId: "root", FileName: "Swapped", RemoteDirPath: "Media",
				FileType: v115open.TypeDir,
			},
			{
				SyncPathId: s.SyncPathId, AccountId: s.Account.ID, SourceType: models.SourceType115,
				FileId: "old-owner-child", ParentId: "old-owner", FileName: "Season 1", RemoteDirPath: "Media/Swapped",
				FileType: v115open.TypeDir,
			},
		}
		if err := db.Db.Create(&rows).Error; err != nil {
			t.Fatal(err)
		}
		// 新目录 ID 占据了同一路径 Media/Swapped。
		swappedFile := &models.SyncFile{
			SyncPathId: s.SyncPathId, AccountId: s.Account.ID, SourceType: models.SourceType115,
			FileType: cloudtypes.TypeFile, FileId: "f-new", ParentId: "new-owner", RemoteDirPath: "/Media/Swapped",
		}
		if err := invalidateStale115DirCache(t.Context(), swappedFile); err != nil {
			t.Fatal(err)
		}
		var remaining []models.SyncFile
		if err := db.Db.Where("file_type = ?", v115open.TypeDir).Find(&remaining).Error; err != nil {
			t.Fatal(err)
		}
		if len(remaining) != 1 || remaining[0].FileId != old.FileId {
			t.Fatalf("同路径换主级联清理结果异常：remaining=%+v", remaining)
		}
	})

	t.Run("115同步根目录为斜杠且含直属文件时不误淘汰历史目录", func(t *testing.T) {
		account, sp := setupStrmExclusionTestDB(t)
		s := newSyncStrm(account, sp.ID, "/", "0", t.TempDir(), SyncStrmConfig{VideoExt: []string{".mkv"}}, false, 100, false, false)
		t.Cleanup(s.Cancel)
		rows := []models.SyncFile{
			{
				SyncPathId: sp.ID, AccountId: account.ID, SourceType: models.SourceType115,
				FileId: "root-file", ParentId: "0", FileName: "readme.nfo", RemoteDirPath: "/",
				FileType: cloudtypes.TypeFile, IsMeta: true,
			},
			{
				SyncPathId: sp.ID, AccountId: account.ID, SourceType: models.SourceType115,
				FileId: "top-movies", ParentId: "0", FileName: "Movies", RemoteDirPath: "",
				FileType: v115open.TypeDir,
			},
			{
				SyncPathId: sp.ID, AccountId: account.ID, SourceType: models.SourceType115,
				FileId: "sub-action", ParentId: "top-movies", FileName: "Action", RemoteDirPath: "Movies",
				FileType: v115open.TypeDir,
			},
		}
		if err := db.Db.Create(&rows).Error; err != nil {
			t.Fatal(err)
		}
		n, err := s.GetExistsPath()
		if err != nil {
			t.Fatal(err)
		}
		if n != 2 {
			t.Fatalf("115 根目录含直属文件不应误淘汰历史目录：count=%d historical=%+v", n, s.sync115.historicalPaths)
		}
		if _, ok := s.sync115.historicalPaths["top-movies"]; !ok {
			t.Fatal("根目录下一级目录被误淘汰")
		}
		if _, ok := s.sync115.historicalPaths["sub-action"]; !ok {
			t.Fatal("根目录下二级目录被误淘汰")
		}
	})

	t.Run("GenerateDirect空FileType默认补齐TypeFile并触发失效且拒绝TypeDir", func(t *testing.T) {
		account, syncPath := setupStrmGenerationServiceTestDB(t)
		service := NewStrmGenerationService()
		staleDir := models.SyncFile{
			SyncPathId: syncPath.ID, AccountId: account.ID, SourceType: models.SourceType115,
			FileId: "dir-renamed", ParentId: syncPath.BaseCid, FileName: "Before", RemoteDirPath: "/remote",
			FileType: v115open.TypeDir,
		}
		if err := db.Db.Create(&staleDir).Error; err != nil {
			t.Fatal(err)
		}

		// 显式传入 TypeDir 必须拒绝。
		if _, err := service.GenerateDirect(t.Context(), DirectStrmGenerationRequest{
			SourceType:     models.SourceType115,
			Account:        account,
			SyncPathID:     syncPath.ID,
			RemoteRootPath: syncPath.RemotePath,
			LocalRootPath:  syncPath.LocalPath,
			File: &SyncFileCache{
				FileId:   "dir-renamed",
				ParentId: syncPath.BaseCid,
				FileType: cloudtypes.TypeDir,
				FileName: "After",
				Path:     "/remote",
			},
		}); err == nil {
			t.Fatal("GenerateDirect 传入 TypeDir 应返回错误")
		}

		// 省略 FileType 时自动补齐 TypeFile，入库后触发过期 TypeDir 清理。
		res, err := service.GenerateDirect(t.Context(), DirectStrmGenerationRequest{
			SourceType:     models.SourceType115,
			Account:        account,
			SyncPathID:     syncPath.ID,
			RemoteRootPath: syncPath.RemotePath,
			LocalRootPath:  syncPath.LocalPath,
			File: &SyncFileCache{
				FileId:   "vid-direct",
				ParentId: "dir-renamed",
				PickCode: "pick-direct",
				FileName: "movie.mkv",
				Path:     "/remote/After",
				FileSize: 1024,
				MTime:    1000,
			},
		})
		if err != nil {
			t.Fatalf("GenerateDirect 失败：%v", err)
		}
		if res.SyncFile == nil || res.SyncFile.FileType != cloudtypes.TypeFile {
			t.Fatalf("GenerateDirect 未默认补齐 FileType=TypeFile：%+v", res.SyncFile)
		}
		var dirCount int64
		if err := db.Db.Model(&models.SyncFile{}).Where("id = ?", staleDir.ID).Count(&dirCount).Error; err != nil {
			t.Fatal(err)
		}
		if dirCount != 0 {
			t.Fatalf("GenerateDirect 写入后过时 TypeDir 未被清理：dirCount=%d", dirCount)
		}
	})
}

// TestCleanupOldGeneratedStrmProtectsSiblingsOtherContentRootAndHardlinks 覆盖 B5：
// 验证旧 STRM 清理的根边界收窄、全平台 os.SameFile 硬链接保护、同路径剩余兄弟切换重写及异文件归属保护。
func TestCleanupOldGeneratedStrmProtectsSiblingsOtherContentRootAndHardlinks(t *testing.T) {
	t.Run("同路径仍有剩余视频版本时切换重写而非删除", func(t *testing.T) {
		account, syncPath := setupStrmGenerationServiceTestDB(t)
		baseDir := syncPath.GetFullLocalPath()
		oldPath := filepath.Join(baseDir, "Show", "movie.strm")
		newPath := filepath.Join(baseDir, "Moved", "movie.strm")
		for _, p := range []string{oldPath, newPath} {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		oldContent := "http://qms.local/115/url/movie.mp4?pickcode=pick-moved&userid=user-1"
		if err := os.WriteFile(oldPath, []byte(oldContent), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(newPath, []byte("new-moved"), 0o644); err != nil {
			t.Fatal(err)
		}
		movedRow := models.SyncFile{
			AccountId: account.ID, SyncPathId: syncPath.ID, SourceType: models.SourceType115,
			FileId: "f-moved", ParentId: "p-new", FileName: "movie.mp4", RemoteDirPath: "/remote/Moved",
			V115PickCode: "pick-moved", LocalFilePath: filepath.ToSlash(newPath), IsVideo: true, ModifiedAt: 1000,
		}
		siblingRow := models.SyncFile{
			AccountId: account.ID, SyncPathId: syncPath.ID, SourceType: models.SourceType115,
			FileId: "f-keep", ParentId: "p-old", FileName: "movie.mkv", RemoteDirPath: "/remote/Show",
			V115PickCode: "pick-keep", LocalFilePath: filepath.ToSlash(oldPath), IsVideo: true, ModifiedAt: 2000,
		}
		if err := db.Db.Create(&[]models.SyncFile{movedRow, siblingRow}).Error; err != nil {
			t.Fatal(err)
		}
		existingBeforeMove := movedRow
		existingBeforeMove.RemoteDirPath = "/remote/Show"
		existingBeforeMove.LocalFilePath = filepath.ToSlash(oldPath)

		err := cleanupOldGeneratedStrm(t.Context(), oldStrmCleanupOptions{
			LocalBaseDir:    baseDir,
			OldLocalPath:    oldPath,
			NewLocalPath:    newPath,
			SyncPathID:      syncPath.ID,
			SourceType:      models.SourceType115,
			Existing:        &existingBeforeMove,
			Account:         account,
			StrmBaseURL:     "http://qms.local",
			StrmUrlNeedPath: 3,
		})
		if err != nil {
			t.Fatalf("cleanupOldGeneratedStrm 失败：%v", err)
		}
		got, err := os.ReadFile(oldPath)
		if err != nil {
			t.Fatalf("存在剩余兄弟视频时旧路径不应被删除：%v", err)
		}
		if !strings.Contains(string(got), "pick-keep") {
			t.Fatalf("旧路径未切换重写为剩余视频版本，content=%q", string(got))
		}
	})

	t.Run("磁盘旧STRM内容已指向其他文件时保留不删除", func(t *testing.T) {
		account, syncPath := setupStrmGenerationServiceTestDB(t)
		baseDir := syncPath.GetFullLocalPath()
		oldPath := filepath.Join(baseDir, "Show", "movie.strm")
		newPath := filepath.Join(baseDir, "Moved", "movie.strm")
		for _, p := range []string{oldPath, newPath} {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		otherContent := "http://qms.local/115/url/movie.mkv?pickcode=pick-other&userid=user-1"
		if err := os.WriteFile(oldPath, []byte(otherContent), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(newPath, []byte("new-moved"), 0o644); err != nil {
			t.Fatal(err)
		}
		existingBeforeMove := &models.SyncFile{
			ID: 99, AccountId: account.ID, SyncPathId: syncPath.ID, SourceType: models.SourceType115,
			FileId: "f-moved", FileName: "movie.mkv", RemoteDirPath: "/remote/Show",
			V115PickCode: "pick-moved", LocalFilePath: filepath.ToSlash(oldPath), IsVideo: true,
		}
		err := cleanupOldGeneratedStrm(t.Context(), oldStrmCleanupOptions{
			LocalBaseDir:    baseDir,
			OldLocalPath:    oldPath,
			NewLocalPath:    newPath,
			SyncPathID:      syncPath.ID,
			SourceType:      models.SourceType115,
			Existing:        existingBeforeMove,
			Account:         account,
			StrmBaseURL:     "http://qms.local",
			StrmUrlNeedPath: 3,
		})
		if err != nil {
			t.Fatalf("cleanupOldGeneratedStrm 失败：%v", err)
		}
		got, err := os.ReadFile(oldPath)
		if err != nil || string(got) != otherContent {
			t.Fatalf("指向其他文件的 STRM 被误删或改写：content=%q err=%v", string(got), err)
		}
	})

	t.Run("超出同步目录LocalBaseDir边界的旧路径必须拒绝", func(t *testing.T) {
		targetRoot := t.TempDir()
		baseDir := filepath.Join(targetRoot, "Movies")
		siblingOld := filepath.Join(targetRoot, "TV", "show.strm")
		newPath := filepath.Join(baseDir, "show.strm")
		for _, p := range []string{siblingOld, newPath} {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("keep"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		err := cleanupOldGeneratedStrm(t.Context(), oldStrmCleanupOptions{
			LocalBaseDir: baseDir,
			OldLocalPath: siblingOld,
			NewLocalPath: newPath,
		})
		if !errors.Is(err, errOldStrmCleanupFailed) {
			t.Fatalf("越界兄弟同步目录未被拒绝：err=%v", err)
		}
		requireScopeFile(t, siblingOld, true)
	})

	t.Run("全平台同物理文件硬链接不得误删", func(t *testing.T) {
		root := t.TempDir()
		oldPath := filepath.Join(root, "old.strm")
		newPath := filepath.Join(root, "new.strm")
		if err := os.WriteFile(oldPath, []byte("same-inode"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(oldPath, newPath); err != nil {
			t.Skipf("当前文件系统不支持硬链接：%v", err)
		}
		err := cleanupOldGeneratedStrm(t.Context(), oldStrmCleanupOptions{
			LocalBaseDir: root,
			OldLocalPath: oldPath,
			NewLocalPath: newPath,
		})
		if err != nil {
			t.Fatalf("同物理文件保护应静默跳过，got %v", err)
		}
		requireScopeFile(t, oldPath, true)
		requireScopeFile(t, newPath, true)
	})

	t.Run("双向并发移动已迁回旧路径时中止清理不误删存活STRM", func(t *testing.T) {
		account, syncPath := setupStrmGenerationServiceTestDB(t)
		baseDir := syncPath.GetFullLocalPath()
		pathA := filepath.Join(baseDir, "A", "movie.strm")
		pathB := filepath.Join(baseDir, "B", "movie.strm")
		for _, p := range []string{pathA, pathB} {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		content := "http://qms.local/115/url/movie.mkv?pickcode=pick-bounce&userid=user-1"
		if err := os.WriteFile(pathA, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pathB, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		// 模拟 Worker 2 已把同一记录从 B 迁回 A 并落库。
		liveRow := models.SyncFile{
			AccountId: account.ID, SyncPathId: syncPath.ID, SourceType: models.SourceType115,
			FileId: "f-bounce", ParentId: "p-a", FileName: "movie.mkv", RemoteDirPath: "/remote/A",
			V115PickCode: "pick-bounce", LocalFilePath: filepath.ToSlash(pathA), IsVideo: true, ModifiedAt: 3000,
		}
		if err := db.Db.Create(&liveRow).Error; err != nil {
			t.Fatal(err)
		}
		// Worker 1 持有的旧快照认为该文件从 A 移到了 B，正准备清理 A。
		existingSnapshot := liveRow
		err := cleanupOldGeneratedStrm(t.Context(), oldStrmCleanupOptions{
			LocalBaseDir:    baseDir,
			OldLocalPath:    pathA,
			NewLocalPath:    pathB,
			SyncPathID:      syncPath.ID,
			SourceType:      models.SourceType115,
			Existing:        &existingSnapshot,
			Account:         account,
			StrmBaseURL:     "http://qms.local",
			StrmUrlNeedPath: 3,
		})
		if err != nil {
			t.Fatalf("并发迁回旧路径应静默中止清理，got %v", err)
		}
		requireScopeFile(t, pathA, true)
	})

	t.Run("空LocalBaseDir不得退化为当前工作目录放行清理", func(t *testing.T) {
		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		err = cleanupOldGeneratedStrm(t.Context(), oldStrmCleanupOptions{
			LocalBaseDir: "",
			OldLocalPath: filepath.Join(wd, "should-not-delete.strm"),
			NewLocalPath: filepath.Join(wd, "new.strm"),
		})
		if !errors.Is(err, errOldStrmCleanupFailed) {
			t.Fatalf("空 LocalBaseDir 应 fail-closed 拒绝，got %v", err)
		}
	})
}

// TestRemoveEmptyLocalDirsPreservesTargetAndLocalBaseRoot 覆盖顺手 1：
// 无论 local 来源、云盘根 SourcePath="/" 或子目录根 SourcePath="/Media"，空目录清理均不得删除 TargetPath 与 LocalBaseDir。
func TestRemoveEmptyLocalDirsPreservesTargetAndLocalBaseRoot(t *testing.T) {
	cases := []struct {
		name       string
		sourceType models.SourceType
		sourcePath string
	}{
		{name: "local来源根", sourceType: models.SourceTypeLocal, sourcePath: t.TempDir()},
		{name: "云盘根目录", sourceType: models.SourceTypeOpenList, sourcePath: "/"},
		{name: "云盘子目录根", sourceType: models.SourceTypeOpenList, sourcePath: "/Media"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := t.TempDir()
			s := &SyncStrm{
				Context:      t.Context(),
				Account:      &models.Account{SourceType: tc.sourceType},
				SourcePath:   tc.sourcePath,
				TargetPath:   target,
				Sync:         &models.Sync{},
				Logger:       &helpers.QLogger{Logger: log.New(io.Discard, "", 0)},
				memSyncCache: NewMemorySyncCache(1),
				Config: SyncStrmConfig{
					DelEmptyLocalDir: true,
					VideoExt:         []string{".mkv"},
				},
			}
			baseDir := s.GetLocalBaseDir()
			emptyChild := filepath.Join(baseDir, "EmptyChild")
			if err := os.MkdirAll(emptyChild, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := s.compareLocalFilesWithTempTable(); err != nil {
				t.Fatal(err)
			}
			requireScopeFile(t, target, true)
			requireScopeFile(t, baseDir, true)
			requireScopeFile(t, emptyChild, false)

			// 即使调用方直接将根目录传入 removeEmptyLocalDirs 也必须保留。
			if err := s.removeEmptyLocalDirs([]string{target, baseDir}, nil); err != nil {
				t.Fatal(err)
			}
			requireScopeFile(t, target, true)
			requireScopeFile(t, baseDir, true)
		})
	}
}

func createTestDirLink(t *testing.T, linkPath, targetDir string) {
	t.Helper()
	if err := os.Symlink(targetDir, linkPath); err == nil {
		return
	}
	if runtime.GOOS == "windows" {
		cmd := exec.Command("cmd", "/c", "mklink", "/J", linkPath, targetDir)
		if out, err := cmd.CombinedOutput(); err == nil {
			return
		} else {
			t.Skipf("当前 Windows 环境无法创建目录符号链接或联接：%v (%s)", err, strings.TrimSpace(string(out)))
		}
	}
	t.Skip("当前环境无法创建目录符号链接")
}

// TestLocalDriverFollowsSymlinkDirsAndStopsCycles 覆盖顺手 2：
// 1) 指向外部目录的符号链接/联接按 TypeDir 识别并递归同步，不误删其下 STRM；
// 2) 直接自指循环与双向互指循环均被拦截并记录扫描失败，不无限递归且不影响同级正常文件。
func TestLocalDriverFollowsSymlinkDirsAndStopsCycles(t *testing.T) {
	sourceRoot := t.TempDir()
	externalDir := t.TempDir()
	targetRoot := t.TempDir()

	// 外部真实目录与正常文件。
	extVideo := filepath.Join(externalDir, "ep01.mkv")
	if err := os.WriteFile(extVideo, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	siblingVideo := filepath.Join(sourceRoot, "good.mkv")
	if err := os.WriteFile(siblingVideo, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 有效目录链接：sourceRoot/Linked -> externalDir
	linkedDir := filepath.Join(sourceRoot, "Linked")
	createTestDirLink(t, linkedDir, externalDir)

	// 直接祖先循环：sourceRoot/Sub/LoopBack -> sourceRoot
	subDir := filepath.Join(sourceRoot, "Sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	loopBack := filepath.Join(subDir, "LoopBack")
	createTestDirLink(t, loopBack, sourceRoot)

	// 双向互指循环：dirA/ToB -> dirB，dirB/ToA -> dirA
	dirA := filepath.Join(sourceRoot, "MutualA")
	dirB := t.TempDir()
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	createTestDirLink(t, filepath.Join(dirA, "ToB"), dirB)
	createTestDirLink(t, filepath.Join(dirB, "ToA"), dirA)

	s := &SyncStrm{
		Context:       t.Context(),
		Account:       &models.Account{SourceType: models.SourceTypeLocal},
		SourcePath:    sourceRoot,
		SourcePathId:  sourceRoot,
		TargetPath:    targetRoot,
		TmpSyncPath:   true,
		Sync:          &models.Sync{},
		Logger:        &helpers.QLogger{Logger: log.New(io.Discard, "", 0)},
		memSyncCache:  NewMemorySyncCache(1),
		PathErrChan:   make(chan error, 1),
		PathWorkerMax: 1,
		Config: SyncStrmConfig{
			VideoExt:         []string{".mkv"},
			DelEmptyLocalDir: true,
		},
	}
	driver := NewLocalDriver()
	driver.SetSyncStrm(s)
	s.SyncDriver = driver

	s.StartOther()
	select {
	case err := <-s.PathErrChan:
		t.Fatalf("StartOther 不应因符号链接循环返回致命错误：%v", err)
	default:
	}

	// 有效链接目录内的视频与同级视频均生成了 STRM。
	linkedStrm := filepath.Join(targetRoot, "Linked", "ep01.strm")
	siblingStrm := filepath.Join(targetRoot, "good.strm")
	requireScopeFile(t, linkedStrm, true)
	requireScopeFile(t, siblingStrm, true)

	// 本地核对后，链接目录内的 STRM 必须保留，不会被误删。
	if err := s.compareLocalFilesWithTempTable(); err != nil {
		t.Fatal(err)
	}
	requireScopeFile(t, linkedStrm, true)
	requireScopeFile(t, siblingStrm, true)

	// 两条循环路径均记录了目录扫描失败。
	snap := s.scanResultSnapshot()
	if len(snap.Failures) < 2 {
		t.Fatalf("期望至少记录 2 条循环扫描失败，实际：%#v", snap.Failures)
	}
	foundLoop := false
	for _, f := range snap.Failures {
		if strings.Contains(f.Reason, "循环") {
			foundLoop = true
			break
		}
	}
	if !foundLoop {
		t.Fatalf("扫描失败原因未体现符号链接目录循环：%#v", snap.Failures)
	}

	// 验证被 ExcludeNames 排除的循环目录静默跳过，不产生失败也不标为不完整。
	excludedRoot := t.TempDir()
	excludedTarget := t.TempDir()
	if err := os.WriteFile(filepath.Join(excludedRoot, "ok.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	createTestDirLink(t, filepath.Join(excludedRoot, "LoopIgnored"), excludedRoot)
	sExcluded := &SyncStrm{
		Context:       t.Context(),
		Account:       &models.Account{SourceType: models.SourceTypeLocal},
		SourcePath:    excludedRoot,
		SourcePathId:  excludedRoot,
		TargetPath:    excludedTarget,
		TmpSyncPath:   true,
		Sync:          &models.Sync{},
		Logger:        &helpers.QLogger{Logger: log.New(io.Discard, "", 0)},
		memSyncCache:  NewMemorySyncCache(2),
		PathErrChan:   make(chan error, 1),
		PathWorkerMax: 1,
		Config: SyncStrmConfig{
			VideoExt:     []string{".mkv"},
			ExcludeNames: []string{"LoopIgnored"},
		},
	}
	excludedDriver := NewLocalDriver()
	excludedDriver.SetSyncStrm(sExcluded)
	sExcluded.SyncDriver = excludedDriver
	sExcluded.StartOther()
	if len(sExcluded.scanResultSnapshot().Failures) != 0 {
		t.Fatalf("被排除的循环符号链接目录不应记录扫描失败：%#v", sExcluded.scanResultSnapshot().Failures)
	}
	requireScopeFile(t, filepath.Join(excludedTarget, "ok.strm"), true)

	// 跨平台验证 Windows 扩展前缀键归一化一致（Linux/macOS/Windows CI 均可覆盖）。
	if got := canonicalLocalCycleKeyForOS(`\\?\C:\Media\Show `, true); got != canonicalLocalCycleKeyForOS(`C:\Media\Show `, true) {
		t.Fatalf("Windows 扩展前缀键归一化不一致：%q vs %q", got, canonicalLocalCycleKeyForOS(`C:\Media\Show `, true))
	}
	if got := canonicalLocalCycleKeyForOS(`\\?\UNC\srv\share\Show`, true); got != canonicalLocalCycleKeyForOS(`\\srv\share\show`, true) {
		t.Fatalf("Windows UNC 扩展前缀键归一化不一致：%q vs %q", got, canonicalLocalCycleKeyForOS(`\\srv\share\show`, true))
	}
}

func TestLocalSymlinkDirAllowsReadOnlyStrmButBlocksExternalMetadataWriteAndDelete(t *testing.T) {
	_, _ = setupStrmGenerationServiceTestDB(t)

	sourceRoot := t.TempDir()
	outsideDir := t.TempDir()
	targetRoot := t.TempDir()

	outsideVideo := filepath.Join(outsideDir, "ep01.mkv")
	outsideNFO := filepath.Join(outsideDir, "ep01.nfo")
	if err := os.WriteFile(outsideVideo, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideNFO, []byte("outside-old-nfo"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(outsideNFO, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	linkDir := filepath.Join(sourceRoot, "LinkedShow")
	createTestDirLink(t, linkDir, outsideDir)

	// 输出侧放一份更新的 ep01.nfo（触发 mtime 上传覆盖分支）与一份新的 extra.nfo（触发缺失上传分支）。
	targetShowDir := filepath.Join(targetRoot, "LinkedShow")
	if err := os.MkdirAll(targetShowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	targetNFO := filepath.Join(targetShowDir, "ep01.nfo")
	if err := os.WriteFile(targetNFO, []byte("target-newer-nfo"), 0o644); err != nil {
		t.Fatal(err)
	}
	newTime := time.Now().Truncate(time.Second)
	if err := os.Chtimes(targetNFO, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	targetExtraNFO := filepath.Join(targetShowDir, "extra.nfo")
	if err := os.WriteFile(targetExtraNFO, []byte("target-extra-nfo"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := &SyncStrm{
		Context:       t.Context(),
		Account:       &models.Account{SourceType: models.SourceTypeLocal},
		SourcePath:    sourceRoot,
		SourcePathId:  sourceRoot,
		TargetPath:    targetRoot,
		TmpSyncPath:   true,
		Sync:          &models.Sync{},
		Logger:        &helpers.QLogger{Logger: log.New(io.Discard, "", 0)},
		memSyncCache:  NewMemorySyncCache(4),
		PathErrChan:   make(chan error, 1),
		PathWorkerMax: 1,
		Config: SyncStrmConfig{
			VideoExt:              []string{".mkv"},
			MetaExt:               []string{".nfo"},
			EnableDownloadMeta:    1,
			NetNotFoundFileAction: models.SyncTreeItemMetaActionUpload,
			CheckMetaMtime:        1,
		},
	}
	driver := NewLocalDriver()
	driver.SetSyncStrm(s)
	s.SyncDriver = driver

	s.StartOther()
	if err := s.compareLocalFilesWithTempTable(); err != nil {
		t.Fatalf("compareLocalFilesWithTempTable 失败：%v", err)
	}
	if len(s.scanResultSnapshot().Failures) < 2 {
		t.Fatalf("同步本地核对阶段必须真正拦截 ep01.nfo 覆盖与 extra.nfo 回写两处越界元数据操作，实际 failures=%#v", s.scanResultSnapshot().Failures)
	}

	// 1. 只读扫描与 STRM 生成正常保留。
	requireScopeFile(t, filepath.Join(targetShowDir, "ep01.strm"), true)

	// 2. 外部目录的原 ep01.nfo 绝不能被 DeleteFile 删除或改写。
	gotOutsideNFO, err := os.ReadFile(outsideNFO)
	if err != nil {
		t.Fatalf("软链指向的源根目录外 ep01.nfo 被误删：%v", err)
	}
	if string(gotOutsideNFO) != "outside-old-nfo" {
		t.Fatalf("源根目录外 ep01.nfo 内容被篡改：%q", string(gotOutsideNFO))
	}

	// 3. 绝不能为越界目标入队本地元数据上传任务。
	var uploadCount int64
	if err := db.Db.Model(&models.DbUploadTask{}).Count(&uploadCount).Error; err != nil {
		t.Fatal(err)
	}
	if uploadCount != 0 {
		t.Fatalf("经目录软链指向源根目录外时不应创建上传任务，实际 count=%d", uploadCount)
	}

	// 4. CreateDirRecursively 与 DeleteFile 直接调用同样拦截越界路径。
	if _, _, err := driver.CreateDirRecursively(t.Context(), filepath.Join(targetShowDir, "extrafanart")); err == nil {
		t.Fatal("CreateDirRecursively 经目录软链落出 SourcePath 时必须拒绝")
	}
	if _, err := os.Stat(filepath.Join(outsideDir, "extrafanart")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("源根目录外不应创建目录 extrafanart：err=%v", err)
	}
	if err := driver.DeleteFile(t.Context(), linkDir, []string{filepath.Join(linkDir, "ep01.nfo")}); err == nil {
		t.Fatal("DeleteFile 经目录软链落出 SourcePath 时必须拒绝")
	}
	requireScopeFile(t, outsideNFO, true)
}
