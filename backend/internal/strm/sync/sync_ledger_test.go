package syncstrm

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	syncscope "qmediasync/internal/syncscope"
)

func ledgerTestFile(i int) models.SyncFile {
	fileID := fmt.Sprintf("file-%04d", i)
	return models.SyncFile{
		BaseModel:  models.BaseModel{CreatedAt: 100, UpdatedAt: 200},
		SourceType: models.SourceType115, AccountId: 7, SyncPathId: 1,
		FileId: fileID, ParentId: "old-parent", FileName: fmt.Sprintf("old-%d.mkv", i),
		FileSize: 8192, FileType: cloudtypes.TypeFile, ModifiedAt: 123,
		V115PickCode: "old-pick", RemoteObjectId: fileID, ContentSHA1: "old-sha1", ContentMD5: "",
		RemoteDirPath: "/old", LocalFilePath: fmt.Sprintf("/target/old-%d.strm", i),
		ThumbUrl: "old-thumb", OpenlistSign: "old-sign",
		IsVideo: true, IsMeta: true, Uploaded: true, Processed: true,
	}
}

func ledgerTestCache(row models.SyncFile, changed bool) *SyncFileCache {
	file := &SyncFileCache{
		SourceType: row.SourceType, FileId: row.FileId, ParentId: row.ParentId, FileName: row.FileName,
		FileSize: row.FileSize, MTime: row.ModifiedAt,
		Path: row.RemoteDirPath, LocalFilePath: row.LocalFilePath, ThumbUrl: row.ThumbUrl,
		OpenlistSign: row.OpenlistSign,
	}
	switch row.SourceType {
	case models.SourceType115:
		file.PickCode = row.V115PickCode
		file.Sha1 = row.ContentSHA1
	case models.SourceTypeBaiduPan:
		file.PickCode = row.RemoteObjectId
		file.Sha1 = row.ContentMD5
	case models.SourceTypeOpenList:
		file.OpenlistObjectId = row.RemoteObjectId
		file.OpenlistSHA1 = row.ContentSHA1
		file.OpenlistMD5 = row.ContentMD5
	}
	if changed {
		file.ParentId, file.FileName, file.Path = "new-parent", "new-'?电影.mkv", "/new"
		file.FileSize, file.MTime, file.PickCode, file.Sha1 = 0, 0, "", ""
		file.LocalFilePath, file.ThumbUrl = "/target/new-"+row.FileId+".strm", ""
		file.OpenlistSign, file.OpenlistObjectId = "", "new-object"
		file.OpenlistSHA1, file.OpenlistMD5 = "new-sha1", "new-md5"
	}
	return file
}

func ledgerTestSync(t *testing.T, files []*SyncFileCache) *SyncStrm {
	t.Helper()
	cache := NewMemorySyncCache(1)
	for _, file := range files {
		if err := cache.Insert(file); err != nil {
			t.Fatal(err)
		}
	}
	return &SyncStrm{
		Context: t.Context(), SyncPathId: 1, SourcePath: "/remote", TargetPath: "/target",
		Account: &models.Account{BaseModel: models.BaseModel{ID: 7}, SourceType: models.SourceType115},
		Sync:    &models.Sync{}, Logger: helpers.AppLogger, memSyncCache: cache,
	}
}

func TestSyncLedgerBatchBoundariesAndFields(t *testing.T) {
	for _, mode := range []string{"new", "unchanged", "changed"} {
		for _, count := range []int{1, 31, 32, 33, 255, 256, 257} {
			t.Run(fmt.Sprintf("%s/%d", mode, count), func(t *testing.T) {
				setupSyncStateTestDB(t)
				const now = 900_000
				db.Db.NowFunc = func() time.Time { return time.UnixMilli(now) }
				rows := make([]models.SyncFile, count)
				files := make([]*SyncFileCache, count)
				for i := range rows {
					rows[i] = ledgerTestFile(i)
					files[i] = ledgerTestCache(rows[i], mode == "changed")
				}
				if mode != "new" {
					if err := db.Db.CreateInBatches(&rows, 32).Error; err != nil {
						t.Fatal(err)
					}
				}
				sentinel := ledgerTestFile(count)
				sentinel.SyncPathId = 2
				if err := db.Db.Create(&sentinel).Error; err != nil {
					t.Fatal(err)
				}

				var writes int
				var written int64
				batchSize, parameterLimit := 32, 999
				if db.Db.Dialector.Name() == "postgres" {
					parameterLimit = 65535
					batchSize = 256
				}
				if mode == "unchanged" {
					batchSize = 256
				}
				checkWrite := func(tx *gorm.DB) {
					writes++
					written += tx.RowsAffected
					if mode == "unchanged" {
						if update := tx.Statement.Dest.(map[string]any); len(update) != 1 || update["updated_at"] != int64(now) {
							t.Errorf("无变化记录重写了其他字段：%v", update)
						}
					}
					if tx.RowsAffected < 1 || tx.RowsAffected > int64(batchSize) || len(tx.Statement.Vars) > parameterLimit {
						t.Errorf("SQL 超出子批限制：rows=%d vars=%d", tx.RowsAffected, len(tx.Statement.Vars))
					}
				}
				if err := db.Db.Callback().Create().After("gorm:create").Register("ledger_test_create", checkWrite); err != nil {
					t.Fatal(err)
				}
				if err := db.Db.Callback().Update().After("gorm:update").Register("ledger_test_update", checkWrite); err != nil {
					t.Fatal(err)
				}
				if err := db.Db.Callback().Raw().After("gorm:raw").Register("ledger_test_raw_update", func(tx *gorm.DB) {
					if tx.Statement.Table == "sync_files" && strings.HasPrefix(strings.TrimSpace(tx.Statement.SQL.String()), "UPDATE sync_files") {
						checkWrite(tx)
					}
				}); err != nil {
					t.Fatal(err)
				}
				syncer := ledgerTestSync(t, files)
				if err := syncer.handleTempTableDiff(); err != nil {
					t.Fatal(err)
				}
				if want := (count + batchSize - 1) / batchSize; writes != want || written != int64(count) {
					t.Fatalf("写 SQL=%d rows=%d，期望 SQL=%d rows=%d", writes, written, want, count)
				}
				var got []models.SyncFile
				if err := db.Db.Where("sync_path_id = ?", 1).Order("file_id").Find(&got).Error; err != nil {
					t.Fatal(err)
				}
				if len(got) != count || syncer.memSyncCache.Count() != 0 || len(syncer.memSyncCache.parentIndex) != 0 {
					t.Fatalf("条目遗漏或缓存未释放：rows=%d cache=%d", len(got), syncer.memSyncCache.Count())
				}
				for i, actual := range got {
					want := rows[i]
					want.UpdatedAt = now
					if mode == "new" {
						want.ID, want.CreatedAt = actual.ID, now
						want.FileType, want.IsVideo, want.IsMeta, want.Uploaded, want.Processed = "", false, false, false, false
					}
					if mode == "changed" {
						want.ParentId, want.FileName, want.RemoteDirPath = "new-parent", "new-'?电影.mkv", "/new"
						want.FileSize, want.ModifiedAt, want.V115PickCode, want.ContentSHA1 = 0, 0, "", ""
						want.RemoteObjectId, want.ContentMD5 = want.FileId, ""
						want.LocalFilePath, want.ThumbUrl = "/target/new-"+want.FileId+".strm", ""
						want.OpenlistSign = ""
					}
					if !reflect.DeepEqual(actual, want) {
						t.Fatalf("第 %d 行字段不符：\ngot=%+v\nwant=%+v", i, actual, want)
					}
				}
				var other models.SyncFile
				if err := db.Db.First(&other, sentinel.ID).Error; err != nil || !reflect.DeepEqual(other, sentinel) {
					t.Fatalf("其他目录被修改：%+v err=%v", other, err)
				}
			})
		}
	}
}

func TestSyncLedgerLocalPathFormat(t *testing.T) {
	for _, tt := range []struct {
		name, previous, next, windows string
	}{
		{"insert-native", "", `F:\\STRM/\Show\\E01.strm`, "F:/STRM/Show/E01.strm"},
		{"insert-unc", "", `\\NAS\\Media\\Show\E01.strm`, "//NAS/Media/Show/E01.strm"},
		{"insert-namespace", "", `\\?\F:\\STRM\\E01.strm`, `\\?\F:\\STRM\\E01.strm`},
		{"native-to-slash", `F:\STRM\Show\E01.strm`, "F:/STRM/Show/E01.strm", "F:/STRM/Show/E01.strm"},
		{"slash-to-native", "F:/STRM/Show/E01.strm", `F:\STRM\Show\E01.strm`, "F:/STRM/Show/E01.strm"},
		{"repeated-to-slash", `F:\\STRM\\Show\\E01.strm`, "F:/STRM/Show/E01.strm", "F:/STRM/Show/E01.strm"},
		{"slash-to-repeated", "F:/STRM/Show/E01.strm", `F:\\STRM\\Show\\E01.strm`, "F:/STRM/Show/E01.strm"},
		{"move", `F:\STRM\Show\E01.strm`, `F:\\STRM\\Other\E02.strm`, "F:/STRM/Other/E02.strm"},
		{"move-unc", `\\NAS\Old\E01.strm`, `\\NAS\\Media\\Show\E01.strm`, "//NAS/Media/Show/E01.strm"},
		{"posix-backslash", "", `/data/STRM/Episode\A.strm`, "/data/STRM/Episode/A.strm"},
		{"posix-repeated-slash", "", "/data/STRM//E01.strm", "/data/STRM/E01.strm"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setupSyncStateTestDB(t)
			const now = 900_000
			db.Db.NowFunc = func() time.Time { return time.UnixMilli(now) }
			row := ledgerTestFile(0)
			row.LocalFilePath = tt.previous
			if tt.previous != "" {
				if err := db.Db.Create(&row).Error; err != nil {
					t.Fatal(err)
				}
			}
			cached := ledgerTestCache(row, false)
			cached.LocalFilePath = tt.next
			protected, sentinel := ledgerTestFile(1), ledgerTestFile(2)
			protected.LocalFilePath, sentinel.LocalFilePath = `F:\\STRM\\protected.strm`, `F:\\STRM\\other-root.strm`
			sentinel.SyncPathId = 2
			if err := db.Db.Create(&protected).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Create(&sentinel).Error; err != nil {
				t.Fatal(err)
			}
			protectedCache := ledgerTestCache(protected, false)
			protectedCache.LocalFilePath = "F:/STRM/protected.strm"
			syncer := ledgerTestSync(t, []*SyncFileCache{cached, protectedCache})
			syncer.protectedFileIDs = map[string]bool{protected.FileId: true}
			var updates []int
			if err := db.Db.Callback().Update().After("gorm:update").Register("ledger_format_updates", func(tx *gorm.DB) {
				if tx.Statement.Table == "sync_files" {
					updates = append(updates, len(tx.Statement.Dest.(map[string]any)))
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Db.Callback().Raw().After("gorm:raw").Register("ledger_format_raw_updates", func(tx *gorm.DB) {
				if tx.Statement.Table == "sync_files" && strings.HasPrefix(strings.TrimSpace(tx.Statement.SQL.String()), "UPDATE sync_files") {
					updates = append(updates, len(syncLedgerColumns)+1)
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := syncer.handleTempTableDiff(); err != nil {
				t.Fatal(err)
			}
			want := tt.next
			if filepath.Separator == '\\' {
				want = tt.windows
			}
			var got []models.SyncFile
			if err := db.Db.Where("sync_path_id = ? AND file_id = ?", 1, row.FileId).Find(&got).Error; err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].LocalFilePath != want || got[0].FileName != row.FileName || got[0].UpdatedAt != now {
				t.Fatalf("saved=%+v, want path=%q", got, want)
			}
			if cached.LocalFilePath != tt.next || protectedCache.LocalFilePath != "F:/STRM/protected.strm" {
				t.Fatal("ledger formatting mutated the scan cache")
			}
			if tt.previous != "" {
				if got[0].ID != row.ID || got[0].CreatedAt != row.CreatedAt || !got[0].Uploaded || !got[0].Processed {
					t.Fatalf("existing row state changed: %+v", got[0])
				}
				columns := len(syncLedgerColumns) + 1
				if want == tt.previous {
					columns = 1
				}
				if len(updates) != 1 || updates[0] != columns {
					t.Fatalf("updated columns=%v, want [%d]", updates, columns)
				}
			}
			for _, untouched := range []models.SyncFile{protected, sentinel} {
				var actual models.SyncFile
				if err := db.Db.First(&actual, untouched.ID).Error; err != nil || !reflect.DeepEqual(actual, untouched) {
					t.Fatalf("protected or unrelated row changed: %+v err=%v", actual, err)
				}
			}
		})
	}
	t.Run("position-cache", func(t *testing.T) {
		setupSyncStateTestDB(t)
		if err := db.Db.AutoMigrate(&models.SyncPath{}); err != nil {
			t.Fatal(err)
		}
		sp := &models.SyncPath{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceType115,
			AccountId: 7, BaseCid: "cache-test", LocalPath: t.TempDir(), RemotePath: "/remote"}
		if err := db.Db.Create(sp).Error; err != nil {
			t.Fatal(err)
		}
		row := ledgerTestFile(0)
		row.RemoteDirPath, row.LocalFilePath = sp.RemotePath, filepath.Join(sp.GetFullLocalPath(), "E01.strm")
		if err := db.Db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		queries := 0
		if err := db.Db.Callback().Query().After("gorm:query").Register("ledger_format_positions", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*[]models.SyncFile); tx.Statement.Table == "sync_files" && ok {
				queries++
			}
		}); err != nil {
			t.Fatal(err)
		}
		acquire := func() {
			t.Helper()
			_, release, err := models.AcquireSyncPathScope(t.Context(), sp.ID)
			if err != nil {
				t.Fatal(err)
			}
			release()
		}
		acquire()
		if queries != 1 {
			t.Fatalf("cold position queries=%d", queries)
		}
		cached := ledgerTestCache(row, false)
		cached.LocalFilePath = filepath.ToSlash(filepath.Dir(row.LocalFilePath)) + "//" + filepath.Base(row.LocalFilePath)
		if err := ledgerTestSync(t, []*SyncFileCache{cached}).handleTempTableDiff(); err != nil {
			t.Fatal(err)
		}
		var saved models.SyncFile
		wantPath := cached.LocalFilePath
		if filepath.Separator == '\\' {
			wantPath = filepath.ToSlash(row.LocalFilePath)
		}
		if err := db.Db.First(&saved, row.ID).Error; err != nil || saved.LocalFilePath != wantPath {
			t.Fatalf("saved=%q want=%q err=%v", saved.LocalFilePath, wantPath, err)
		}
		acquire()
		want := 2
		if filepath.Separator == '\\' {
			want = 1
		}
		if queries != want {
			t.Fatalf("position queries=%d, want %d", queries, want)
		}
	})
}

func TestSyncLedgerChangedPageRollbackAndFreshRetry(t *testing.T) {
	setupSyncStateTestDB(t)
	if err := db.Db.AutoMigrate(&models.SyncPath{}); err != nil {
		t.Fatal(err)
	}
	sp := &models.SyncPath{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceType115, AccountId: 7, BaseCid: "cache-test", LocalPath: t.TempDir(), RemotePath: "/remote"}
	if err := db.Db.Create(sp).Error; err != nil {
		t.Fatal(err)
	}

	rows := make([]models.SyncFile, 600)
	newFiles := func() []*SyncFileCache {
		files := make([]*SyncFileCache, len(rows))
		for i, row := range rows {
			files[i] = ledgerTestCache(row, true)
		}
		return files
	}
	for i := range rows {
		rows[i] = ledgerTestFile(i)
	}
	if err := db.Db.CreateInBatches(&rows, 32).Error; err != nil {
		t.Fatal(err)
	}
	_, release, err := models.AcquireSyncPathScope(t.Context(), sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	release()
	wantErr := errors.New("changed sub-batch failed")
	calls := 0
	failAt := 10
	if db.Db.Dialector.Name() == "postgres" {
		failAt = 2
	}
	if err := db.Db.Callback().Update().Before("gorm:update").Register("ledger_test_failure", func(tx *gorm.DB) {
		calls++
		if calls == failAt {
			tx.AddError(wantErr)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Callback().Raw().Before("gorm:raw").Register("ledger_test_raw_failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "sync_files" && strings.HasPrefix(strings.TrimSpace(tx.Statement.SQL.String()), "UPDATE sync_files") {
			calls++
			if calls == failAt {
				tx.AddError(wantErr)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	syncer := ledgerTestSync(t, newFiles())
	if err := syncer.handleTempTableDiff(); !errors.Is(err, wantErr) {
		t.Fatalf("错误=%v，期望 %v", err, wantErr)
	}

	busy, err := syncscope.Acquire(t.Context(), syncscope.Scope{SourceType: "115", AccountID: 7, RemotePath: "/new"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	_, release, err = models.AcquireSyncPathScope(ctx, sp.ID)
	cancel()
	busy()
	if release != nil {
		release()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("partial commit reused old positions: %v", err)
	}
	var got []models.SyncFile
	if err := db.Db.Order("id").Find(&got).Error; err != nil {
		t.Fatal(err)
	}
	for i, actual := range got {
		if i < 256 {
			if actual.RemoteDirPath != "/new" || actual.ID != rows[i].ID || !actual.Processed || !actual.Uploaded {
				t.Fatalf("已提交页内容错误：%+v", actual)
			}
		} else if !reflect.DeepEqual(actual, rows[i]) {
			t.Fatalf("失败页或未开始页发生变化：%+v", actual)
		}
		_, err := syncer.memSyncCache.GetByFileId(actual.FileId)
		if (err == nil) != (i >= 256) {
			t.Fatalf("缓存消费早于提交：i=%d err=%v", i, err)
		}
	}
	if err := db.Db.Callback().Update().Remove("ledger_test_failure"); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Callback().Raw().Remove("ledger_test_raw_failure"); err != nil {
		t.Fatal(err)
	}
	// 下一次任务重建扫描缓存，保留已提交行的 ID，不复用旧快照。
	if err := ledgerTestSync(t, newFiles()).handleTempTableDiff(); err != nil {
		t.Fatal(err)
	}
	got = nil
	if err := db.Db.Order("id").Find(&got).Error; err != nil || len(got) != len(rows) {
		t.Fatalf("重试行数=%d err=%v", len(got), err)
	}
	for i, actual := range got {
		if actual.ID != rows[i].ID || actual.RemoteDirPath != "/new" || !actual.Processed || !actual.Uploaded {
			t.Fatalf("重试结果错误：%+v", actual)
		}
	}
}

func TestSyncLedgerMixedPageRollback(t *testing.T) {
	setupSyncStateTestDB(t)
	rows := []models.SyncFile{ledgerTestFile(0), ledgerTestFile(1), ledgerTestFile(2)}
	if err := db.Db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	files := []*SyncFileCache{ledgerTestCache(rows[0], false), ledgerTestCache(rows[1], true)}
	wantErr := errors.New("delete after updates failed")
	if err := db.Db.Callback().Delete().Before("gorm:delete").Register("ledger_test_delete", func(tx *gorm.DB) { tx.AddError(wantErr) }); err != nil {
		t.Fatal(err)
	}
	syncer := ledgerTestSync(t, files)
	if err := syncer.handleTempTableDiff(); !errors.Is(err, wantErr) {
		t.Fatalf("错误=%v，期望 %v", err, wantErr)
	}
	var got []models.SyncFile
	if err := db.Db.Order("id").Find(&got).Error; err != nil || !reflect.DeepEqual(got, rows) || syncer.memSyncCache.Count() != 2 {
		t.Fatalf("同页无变化更新时间/变化字段未回滚：%+v cache=%d err=%v", got, syncer.memSyncCache.Count(), err)
	}
}

func TestSyncLedgerUsesEarliestStoredIdentity(t *testing.T) {
	for _, incremental := range []bool{false, true} {
		t.Run(fmt.Sprint(incremental), func(t *testing.T) {
			setupSyncStateTestDB(t)
			rows := make([]models.SyncFile, 257)
			for i := range rows {
				rows[i] = ledgerTestFile(0)
			}
			if err := db.Db.CreateInBatches(&rows, 32).Error; err != nil {
				t.Fatal(err)
			}
			syncer := ledgerTestSync(t, []*SyncFileCache{ledgerTestCache(rows[0], true)})
			if incremental {
				syncer.missingCleanupReason = "增量不按缺项删除"
			}
			if err := syncer.handleTempTableDiff(); err != nil {
				t.Fatal(err)
			}
			var got []models.SyncFile
			if err := db.Db.Order("id").Find(&got).Error; err != nil {
				t.Fatal(err)
			}
			wantCount := 1
			if incremental {
				wantCount = 257
			}
			if len(got) != wantCount || got[0].ID != rows[0].ID || got[0].RemoteDirPath != "/new" {
				t.Fatalf("未保留最早记录：%+v", got)
			}
			if incremental && !reflect.DeepEqual(got[1:], rows[1:]) {
				t.Fatal("增量改写了后续重复身份")
			}
		})
	}
}

func TestSyncLedgerNormalizesLegacyNullSyncFields(t *testing.T) {
	setupSyncStateTestDB(t)
	row := ledgerTestFile(0)
	row.ContentSHA1, row.FileSize = "", 0
	if err := db.Db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Exec("UPDATE sync_files SET content_sha1 = NULL, file_size = NULL, uploaded = NULL WHERE id = ?", row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := ledgerTestSync(t, []*SyncFileCache{ledgerTestCache(row, false)}).handleTempTableDiff(); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Db.Model(&models.SyncFile{}).Where("id = ? AND content_sha1 = '' AND file_size = 0 AND uploaded IS NULL", row.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("未按原语义写零值，或覆盖其他状态：count=%d err=%v", count, err)
	}
}

func TestSyncLedgerFourProviderDeOverloading(t *testing.T) {
	cases := []struct {
		name               string
		sourceType         models.SourceType
		cache              *SyncFileCache
		wantFileID         string
		wantRemoteObjectID string
		wantV115PickCode   string
		wantContentSHA1    string
		wantContentMD5     string
	}{
		{
			name:       "115",
			sourceType: models.SourceType115,
			cache: &SyncFileCache{
				SourceType: models.SourceType115, FileId: "115-fid", ParentId: "115-pid", Path: "/media",
				FileName: "movie.mkv", PickCode: "pc115", Sha1: "sha115", FileSize: 100, MTime: 1000,
				OpenlistObjectId: "ignored-obj", OpenlistSHA1: "ignored-sha", OpenlistMD5: "ignored-md5",
			},
			wantFileID:         "115-fid",
			wantRemoteObjectID: "115-fid",
			wantV115PickCode:   "pc115",
			wantContentSHA1:    "sha115",
			wantContentMD5:     "",
		},
		{
			name:       "baidupan",
			sourceType: models.SourceTypeBaiduPan,
			cache: &SyncFileCache{
				SourceType: models.SourceTypeBaiduPan, FileId: "/media/movie.mkv", ParentId: "/media", Path: "/media",
				FileName: "movie.mkv", PickCode: "987654321", Sha1: "baidumd5", FileSize: 200, MTime: 2000,
			},
			wantFileID:         "/media/movie.mkv",
			wantRemoteObjectID: "987654321",
			wantV115PickCode:   "",
			wantContentSHA1:    "",
			wantContentMD5:     "baidumd5",
		},
		{
			name:       "openlist",
			sourceType: models.SourceTypeOpenList,
			cache: &SyncFileCache{
				SourceType: models.SourceTypeOpenList, ParentId: "/media", Path: "/media",
				FileName: "movie.mkv", PickCode: "ignored-pc", Sha1: "ignored-sha",
				OpenlistObjectId: "ol-obj-1", OpenlistSHA1: "ol-sha1", OpenlistMD5: "ol-md5",
				FileSize: 300, MTime: 3000,
			},
			wantFileID:         "/media/movie.mkv",
			wantRemoteObjectID: "ol-obj-1",
			wantV115PickCode:   "",
			wantContentSHA1:    "ol-sha1",
			wantContentMD5:     "ol-md5",
		},
		{
			name:       "local",
			sourceType: models.SourceTypeLocal,
			cache: &SyncFileCache{
				SourceType: models.SourceTypeLocal, FileId: "/local/movie.mkv", ParentId: "/local", Path: "/local",
				FileName: "movie.mkv", PickCode: "ignored-pc", Sha1: "ignored-sha",
				OpenlistObjectId: "ignored-obj", OpenlistSHA1: "ignored-sha", OpenlistMD5: "ignored-md5",
				FileSize: 400, MTime: 4000,
			},
			wantFileID:         "/local/movie.mkv",
			wantRemoteObjectID: "",
			wantV115PickCode:   "",
			wantContentSHA1:    "",
			wantContentMD5:     "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupSyncStateTestDB(t)
			syncer := ledgerTestSync(t, []*SyncFileCache{tc.cache})
			syncer.Account.SourceType = tc.sourceType
			if err := syncer.handleTempTableDiff(); err != nil {
				t.Fatal(err)
			}
			var got models.SyncFile
			if err := db.Db.Where("sync_path_id = ?", 1).First(&got).Error; err != nil {
				t.Fatal(err)
			}
			if got.FileId != tc.wantFileID ||
				got.RemoteObjectId != tc.wantRemoteObjectID ||
				got.V115PickCode != tc.wantV115PickCode ||
				got.ContentSHA1 != tc.wantContentSHA1 ||
				got.ContentMD5 != tc.wantContentMD5 ||
				got.RemoteDirPath != tc.cache.Path ||
				got.ModifiedAt != tc.cache.MTime {
				t.Fatalf("4-provider de-overloading mismatch: got=%+v", got)
			}
		})
	}
}

func TestMemoryCacheDeletionStillMaintainsParentIndex(t *testing.T) {
	cache := NewMemorySyncCache(1)
	for i := range 3 {
		if err := cache.Insert(ledgerTestCache(ledgerTestFile(i), false)); err != nil {
			t.Fatal(err)
		}
	}
	if err := cache.DeleteByFileId("file-0001"); err != nil {
		t.Fatal(err)
	}
	children, err := cache.GetByParentId("old-parent")
	if err != nil || len(children) != 2 || strings.Join([]string{children[0].FileId, children[1].FileId}, ",") != "file-0000,file-0002" {
		t.Fatalf("前台父目录索引未更新：%v err=%v", children, err)
	}
}
