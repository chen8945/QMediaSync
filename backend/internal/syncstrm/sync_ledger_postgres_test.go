//go:build integration

package syncstrm

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
	v115open "qmediasync/internal/v115/openapi"
)

func setupSyncLedgerPostgres(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("QMS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires QMS_TEST_POSTGRES_DSN for an isolated PostgreSQL test database")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.User == nil || parsed.Host == "" {
		t.Fatal("QMS_TEST_POSTGRES_DSN must be a PostgreSQL URL")
	}
	admin, err := gorm.Open(postgres.New(postgres.Config{DriverName: "pgx", DSN: dsn}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	adminSQL, err := admin.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adminSQL.Close() })
	schema := fmt.Sprintf("qms_ledger_apply_%d_%d", os.Getpid(), time.Now().UnixNano())
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	})
	query := parsed.Query()
	query.Set("search_path", schema)
	query.Set("application_name", schema)
	query.Set("statement_timeout", "10000")
	parsed.RawQuery = query.Encode()
	setupLocalEvidenceDatabase(t, postgres.New(postgres.Config{DriverName: "pgx", DSN: parsed.String()}))
	return schema
}

func TestSyncLedgerPostgresSerializesBeforeSourceRows(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("position_changed=%t", changed), func(t *testing.T) {
			schema := setupSyncLedgerPostgres(t)
			conn := db.Db
			account := models.Account{BaseModel: models.BaseModel{ID: 7}, SourceType: models.SourceType115, UserId: "ledger-owner"}
			root := models.SyncPath{BaseModel: models.BaseModel{ID: 1}, SourceType: account.SourceType, AccountId: account.ID,
				BaseCid: "root", LocalPath: t.TempDir(), RemotePath: "/movies"}
			config := models.MediaServerConfig{MediaServerType: models.MediaServerEmby, Enabled: true, ServerURL: "http://emby.invalid", APIKey: "test-key", SyncEnabled: true}
			for _, row := range []any{&account, &root, &config} {
				if err := conn.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			directory := models.SyncFile{BaseModel: models.BaseModel{CreatedAt: 100, UpdatedAt: 100},
				SourceType: account.SourceType, AccountId: account.ID, SyncPathId: root.ID,
				FileId: "movie-directory", RemoteObjectId: "movie-directory", ParentId: "root", FileType: v115open.TypeDir, RemoteDirPath: "/movies", FileName: "Movie",
				LocalFilePath: filepath.Join(root.GetFullLocalPath(), "Movie")}
			video := models.SyncFile{BaseModel: models.BaseModel{CreatedAt: 100, UpdatedAt: 100},
				SourceType: account.SourceType, AccountId: account.ID, SyncPathId: root.ID,
				FileId: "video", RemoteObjectId: "video", ParentId: directory.FileId, FileType: v115open.TypeFile, RemoteDirPath: "/movies/Movie", FileName: "movie.mkv",
				LocalFilePath: filepath.Join(directory.LocalFilePath, "movie.strm"), V115PickCode: "movie-pick", ContentSHA1: "old-sha", FileSize: 42, ModifiedAt: 123, IsVideo: true}
			directory.LocalFilePath = models.SyncFileLocalPathForWrite(directory.LocalFilePath)
			video.LocalFilePath = models.SyncFileLocalPathForWrite(video.LocalFilePath)
			for _, row := range []any{&directory, &video} {
				if err := conn.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			rootEvidence := models.SyncRootEvidence{SyncPathID: root.ID, SourceType: root.SourceType, AccountID: root.AccountId,
				AccountIdentity: models.EmbyAccountIdentity(account), RootFileID: root.BaseCid, RootPath: "/movies", ObservedAt: 123,
				Ancestors: []models.EmbyDirectoryAncestor{{FileID: "0", Path: "/"}, {FileID: root.BaseCid, ParentID: "0", Path: "/movies"}}}
			if err := models.SaveSyncRootEvidenceTx(conn, rootEvidence, root.BaseCid); err != nil {
				t.Fatal(err)
			}
			token, err := models.BeginEmbyIndexRead("ledger-server", &config)
			if err != nil {
				t.Fatal(err)
			}
			snapshot := models.EmbyItemSnapshot{
				Item: models.EmbyMediaItem{MediaServerType: models.MediaServerEmby, ServerId: "ledger-server", ItemId: "101", Type: "Movie", LibraryId: "lib", Path: video.LocalFilePath},
				Sources: []models.EmbySnapshotSource{{ID: "video-source", ItemID: "101", PickCode: video.V115PickCode,
					Path: "http://qms.fixture/stream?pickcode=" + video.V115PickCode}},
				MembersComplete: true,
			}
			collector := models.EmbyDirectoryEvidenceCollector{}
			if err := collector.Enrich(t.Context(), models.MediaServerEmby, &snapshot, []models.EmbyMediaDirectory{{ItemID: "101", MediaType: "Movie", LocalPath: filepath.Clean(directory.LocalFilePath)}}); err != nil {
				t.Fatal(err)
			}
			if len(snapshot.DirectoryScopes) != 1 {
				t.Fatalf("fixture has no validated directory: %+v", snapshot.DirectoryScopes)
			}
			cachedDirectory, cachedVideo := ledgerTestCache(directory, false), ledgerTestCache(video, false)
			cachedVideo.Sha1 = "new-sha"
			if changed {
				cachedVideo.LocalFilePath = filepath.Join(directory.LocalFilePath, "moved.strm")
			}
			scannedVideoPath := cachedVideo.LocalFilePath
			wantSavedVideoPath := models.SyncFileLocalPathForWrite(scannedVideoPath)
			syncer := ledgerTestSync(t, []*SyncFileCache{cachedDirectory, cachedVideo})
			if models.SameSyncFilePosition(&video, cachedVideo.GetSyncFile(syncer, "")) == changed {
				t.Fatal("fixture did not exercise the intended position-change branch")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			syncer.Context = ctx
			conn.NowFunc = func() time.Time { return time.Unix(300, 0) }
			held := make(chan int, 1)
			released := make(chan struct{})
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(released) }) }
			var paused atomic.Bool
			var sourceWrites atomic.Int32
			const callback = "test:ledger_source_lock_order"
			if err := conn.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
				files, ok := tx.Statement.Dest.(*[]models.SyncFile)
				if tx.Error != nil || !ok || !slices.ContainsFunc(*files, func(file models.SyncFile) bool { return file.ID == video.ID }) || !paused.CompareAndSwap(false, true) {
					return
				}
				if !strings.Contains(tx.Statement.SQL.String(), "FOR SHARE") {
					tx.AddError(fmt.Errorf("snapshot has not locked the video row"))
					return
				}
				var pid int
				if err := tx.Session(&gorm.Session{NewDB: true}).Raw("SELECT pg_backend_pid()").Scan(&pid).Error; err != nil {
					tx.AddError(err)
					return
				}
				held <- pid
				select {
				case <-released:
				case <-ctx.Done():
					tx.AddError(ctx.Err())
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := conn.Callback().Update().After("gorm:update").Register(callback, func(tx *gorm.DB) {
				if tx.Error == nil && tx.Statement.Table == "sync_files" {
					sourceWrites.Add(1)
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := conn.Callback().Raw().After("gorm:raw").Register(callback, func(tx *gorm.DB) {
				if tx.Error == nil && tx.Statement.Table == "sync_files" && strings.HasPrefix(strings.TrimSpace(tx.Statement.SQL.String()), "UPDATE sync_files") {
					sourceWrites.Add(1)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				conn.Callback().Query().Remove(callback)
				conn.Callback().Update().Remove(callback)
				conn.Callback().Raw().Remove(callback)
			})
			finished := make(chan struct{}, 2)
			started := 0
			defer func() {
				release()
				cancel()
				for range started {
					select {
					case <-finished:
					case <-time.After(5 * time.Second):
						t.Error("database operation did not exit during cleanup")
					}
				}
			}()
			applyResult := make(chan error, 1)
			started++
			go func() {
				defer func() { finished <- struct{}{} }()
				applyResult <- models.ApplyEmbySnapshotsContext(ctx, token, []models.EmbyItemSnapshot{snapshot})
			}()
			var blockerPID int
			select {
			case blockerPID = <-held:
			case err := <-applyResult:
				t.Fatalf("snapshot did not reach its video lock: %v", err)
			case <-ctx.Done():
				t.Fatal("snapshot did not reach its video lock")
			}
			ledgerResult := make(chan error, 1)
			started++
			go func() {
				defer func() { finished <- struct{}{} }()
				ledgerResult <- syncer.handleTempTableDiff()
			}()
			waitSyncLedgerPostgresGuard(t, conn, schema, blockerPID, ledgerResult)
			if sourceWrites.Load() != 0 {
				t.Fatal("ledger changed source rows before acquiring the shared snapshot guard")
			}
			release()
			for _, result := range []<-chan error{applyResult, ledgerResult} {
				select {
				case err := <-result:
					if err != nil {
						t.Fatalf("concurrent transaction did not commit successfully: %v", err)
					}
				case <-ctx.Done():
					t.Fatal("concurrent transactions did not finish after releasing the snapshot")
				}
			}
			var savedVideo, savedDirectory models.SyncFile
			if err := conn.First(&savedVideo, video.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := conn.First(&savedDirectory, directory.ID).Error; err != nil {
				t.Fatal(err)
			}
			if cachedVideo.LocalFilePath != scannedVideoPath {
				t.Fatalf("ledger changed scan cache path: got=%q want=%q", cachedVideo.LocalFilePath, scannedVideoPath)
			}
			if savedVideo.LocalFilePath != wantSavedVideoPath {
				t.Fatalf("ledger saved path=%q, want %q", savedVideo.LocalFilePath, wantSavedVideoPath)
			}
			if sourceWrites.Load() != 2 || savedVideo.ContentSHA1 != "new-sha" || savedDirectory.UpdatedAt != 300 || syncer.memSyncCache.Count() != 0 {
				t.Fatalf("ledger did not commit both its unchanged directory and changed video: writes=%d video=%+v directory=%+v", sourceWrites.Load(), savedVideo, savedDirectory)
			}
			var guard models.EmbyIndexState
			if err := conn.First(&guard, 1).Error; err != nil || guard.Revision != token.Revision {
				t.Fatalf("source mutation changed the Emby revision: guard=%+v err=%v", guard, err)
			}
			var item models.EmbyMediaItem
			if err := conn.Where("item_id = ?", snapshot.Item.ItemId).First(&item).Error; err != nil || item.SnapshotID == 0 {
				t.Fatalf("snapshot was not committed: item=%+v err=%v", item, err)
			}
		})
	}
}

func waitSyncLedgerPostgresGuard(t *testing.T, conn *gorm.DB, schema string, blockerPID int, result <-chan error) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-result:
			t.Fatalf("ledger finished before the snapshot released its source locks: %v", err)
		case <-deadline.C:
			t.Fatal("PostgreSQL did not report the ledger waiting for the snapshot guard")
		case <-tick.C:
			var query string
			if err := conn.Raw(`SELECT query FROM pg_stat_activity
				WHERE application_name = ? AND wait_event_type = 'Lock'
				AND ? = ANY(pg_blocking_pids(pid)) LIMIT 1`, schema, blockerPID).Scan(&query).Error; err != nil {
				t.Fatal(err)
			}
			if query == "" {
				continue
			}
			if !strings.Contains(query, "media_server_index_states") {
				t.Fatal("ledger waited for source rows before acquiring the snapshot guard")
			}
			return
		}
	}
}

func TestSyncLedgerPostgresUnnestUpdateChunksOver256Rows(t *testing.T) {
	const (
		totalRows = 260
		updatedAt = int64(1700000900)
	)
	if totalRows <= syncLedgerPostgresBatchSize {
		t.Fatalf("totalRows=%d must exceed syncLedgerPostgresBatchSize=%d", totalRows, syncLedgerPostgresBatchSize)
	}
	wantChunks := []int64{syncLedgerPostgresBatchSize, totalRows - syncLedgerPostgresBatchSize}

	registerUnnestObserver := func(t *testing.T, conn *gorm.DB) *[]int64 {
		t.Helper()
		const callbackName = "test:ledger_pg_unnest_chunks"
		var chunkRows []int64
		if err := conn.Callback().Raw().After("gorm:raw").Register(callbackName, func(tx *gorm.DB) {
			sqlText := strings.TrimSpace(tx.Statement.SQL.String())
			if tx.Error != nil || tx.Statement.Table != "sync_files" || !strings.HasPrefix(sqlText, "UPDATE sync_files") {
				return
			}
			if !strings.Contains(sqlText, "FROM unnest(") {
				t.Errorf("PostgreSQL 更新未走 unnest 路径: %s", sqlText)
			}
			if len(tx.Statement.Vars) != 15 {
				t.Errorf("PostgreSQL unnest 参数数量 = %d，期望 15", len(tx.Statement.Vars))
			}
			chunkRows = append(chunkRows, tx.RowsAffected)
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = conn.Callback().Raw().Remove(callbackName)
		})
		return &chunkRows
	}

	t.Run("direct_unnest_chunks_at_256", func(t *testing.T) {
		setupSyncLedgerPostgres(t)
		conn := db.Db

		rows := make([]models.SyncFile, totalRows)
		for i := range rows {
			rows[i] = ledgerTestFile(i)
		}
		if err := conn.CreateInBatches(&rows, syncLedgerPostgresBatchSize).Error; err != nil {
			t.Fatal(err)
		}
		untouched := ledgerTestFile(totalRows)
		if err := conn.Create(&untouched).Error; err != nil {
			t.Fatal(err)
		}
		sentinel := ledgerTestFile(totalRows + 1)
		sentinel.SyncPathId = 2
		if err := conn.Create(&sentinel).Error; err != nil {
			t.Fatal(err)
		}

		updates := make([]syncLedgerUpdate, totalRows)
		want := make([]models.SyncFile, totalRows)
		for i, row := range rows {
			var values syncLedgerRowValues
			switch i % 3 {
			case 0:
				// 覆盖 UTF-8、数组/SQL 特殊字符以及超过 int32 上限的文件大小。
				values = syncLedgerRowValues{
					fileName:       fmt.Sprintf(`电影「测试」_%04d_'"\,{}?$1%%🎬.mkv`, i),
					v115PickCode:   fmt.Sprintf(`pc_%04d_'"\`, i),
					remoteObjectID: fmt.Sprintf("obj_%04d_{中文}", i),
					fileSize:       (int64(1) << 35) + int64(i),
					modifiedAt:     1700000000 + int64(i),
					remoteDirPath:  fmt.Sprintf(`/媒体/剧集 'S01'/{%04d}`, i),
					localFilePath:  fmt.Sprintf(`/target/媒体/剧集_%04d_'".strm`, i),
					thumbURL:       fmt.Sprintf("https://img.example/%04d?a=1&b='x'", i),
					openlistSign:   fmt.Sprintf("sign_%04d_,{}", i),
					contentSHA1:    fmt.Sprintf("sha1_%04d", i),
					contentMD5:     fmt.Sprintf("md5_%04d", i),
					parentID:       fmt.Sprintf("parent_%04d", i),
				}
			case 1:
				// 清空全部可选文本字段与零值数字；第 256 项（第二块首行）同时清空 file_name。
				fileName := fmt.Sprintf("清空_%04d.mkv", i)
				if i == syncLedgerPostgresBatchSize {
					fileName = ""
				}
				values = syncLedgerRowValues{
					fileName:       fileName,
					v115PickCode:   "",
					remoteObjectID: "",
					fileSize:       0,
					modifiedAt:     0,
					remoteDirPath:  "",
					localFilePath:  "",
					thumbURL:       "",
					openlistSign:   "",
					contentSHA1:    "",
					contentMD5:     "",
					parentID:       "",
				}
			default:
				// 混合日文 UTF-8、特殊字符和部分空字符串字段。
				values = syncLedgerRowValues{
					fileName:       fmt.Sprintf(`アニメ_%04d_a,b"c'd\e.mkv`, i),
					v115PickCode:   "",
					remoteObjectID: fmt.Sprintf("remote-%04d", i),
					fileSize:       int64(i) * 4096,
					modifiedAt:     0,
					remoteDirPath:  fmt.Sprintf("/动画/第%04d季", i),
					localFilePath:  fmt.Sprintf("/target/アニメ_%04d.strm", i),
					thumbURL:       "",
					openlistSign:   "",
					contentSHA1:    fmt.Sprintf("SHA1-%04d", i),
					contentMD5:     "",
					parentID:       "",
				}
			}
			updates[i] = syncLedgerUpdate{id: row.ID, values: values}

			expected := row
			expected.UpdatedAt = updatedAt
			expected.FileName = values.fileName
			expected.V115PickCode = values.v115PickCode
			expected.RemoteObjectId = values.remoteObjectID
			expected.FileSize = values.fileSize
			expected.ModifiedAt = values.modifiedAt
			expected.RemoteDirPath = values.remoteDirPath
			expected.LocalFilePath = values.localFilePath
			expected.ThumbUrl = values.thumbURL
			expected.OpenlistSign = values.openlistSign
			expected.ContentSHA1 = values.contentSHA1
			expected.ContentMD5 = values.contentMD5
			expected.ParentId = values.parentID
			want[i] = expected
		}

		chunkRows := registerUnnestObserver(t, conn)
		if err := conn.Transaction(func(tx *gorm.DB) error {
			return updateSyncLedgerRows(tx, 1, updates, updatedAt)
		}); err != nil {
			t.Fatalf("updateSyncLedgerRows 失败: %v", err)
		}
		if !slices.Equal(*chunkRows, wantChunks) {
			t.Fatalf("unnest 分块更新行数 = %v，期望 %v", *chunkRows, wantChunks)
		}

		var got []models.SyncFile
		if err := conn.Where("sync_path_id = ?", 1).Order("id ASC").Find(&got).Error; err != nil {
			t.Fatal(err)
		}
		if len(got) != totalRows+1 {
			t.Fatalf("sync_path_id=1 行数 = %d，期望 %d", len(got), totalRows+1)
		}
		for i := range totalRows {
			if !reflect.DeepEqual(got[i], want[i]) {
				t.Fatalf("第 %d 行（ID=%d）字段不符：\ngot=%+v\nwant=%+v", i, got[i].ID, got[i], want[i])
			}
		}
		if !reflect.DeepEqual(got[totalRows], untouched) {
			t.Fatalf("同目录未更新行发生变化：\ngot=%+v\nwant=%+v", got[totalRows], untouched)
		}
		var savedSentinel models.SyncFile
		if err := conn.First(&savedSentinel, sentinel.ID).Error; err != nil || !reflect.DeepEqual(savedSentinel, sentinel) {
			t.Fatalf("其他目录行发生变化：got=%+v err=%v", savedSentinel, err)
		}
	})

	t.Run("handle_temp_table_diff_over_256_rows", func(t *testing.T) {
		setupSyncLedgerPostgres(t)
		conn := db.Db
		conn.NowFunc = func() time.Time { return time.Unix(updatedAt, 0) }

		rows := make([]models.SyncFile, totalRows)
		files := make([]*SyncFileCache, totalRows)
		want := make([]models.SyncFile, totalRows)
		for i := range rows {
			rows[i] = ledgerTestFile(i)
			cached := ledgerTestCache(rows[i], true)
			switch i % 3 {
			case 0:
				cached.FileName = fmt.Sprintf(`电影「边界」_%04d_'"\,{}?$1%%🎬.mkv`, i)
				cached.Path = fmt.Sprintf(`/媒体/边界 'S01'/{%04d}`, i)
				cached.LocalFilePath = fmt.Sprintf("/target/媒体/边界_%04d.strm", i)
				cached.PickCode = fmt.Sprintf("pick_%04d", i)
				cached.Sha1 = fmt.Sprintf("sha1_%04d", i)
				cached.ThumbUrl = fmt.Sprintf("https://img.example/%04d?k='v'", i)
				cached.OpenlistSign = fmt.Sprintf("sign_%04d_,{}", i)
				cached.ParentId = fmt.Sprintf("parent_%04d", i)
				cached.FileSize = (int64(1) << 34) + int64(i)
				cached.MTime = 1700001000 + int64(i)
			case 1:
				cached.FileName = fmt.Sprintf("清空字段_%04d.mkv", i)
				cached.Path = "/new"
				cached.LocalFilePath = fmt.Sprintf("/target/empty_%04d.strm", i)
				cached.PickCode = ""
				cached.Sha1 = ""
				cached.ThumbUrl = ""
				cached.OpenlistSign = ""
				cached.ParentId = ""
				cached.FileSize = 0
				cached.MTime = 0
			default:
				cached.FileName = fmt.Sprintf(`アニメ_%04d_a,b"c'd\e.mkv`, i)
				cached.Path = fmt.Sprintf("/动画/第%04d季", i)
				cached.LocalFilePath = fmt.Sprintf("/target/アニメ_%04d.strm", i)
				cached.PickCode = ""
				cached.Sha1 = fmt.Sprintf("SHA1-%04d", i)
				cached.ThumbUrl = ""
				cached.OpenlistSign = ""
				cached.ParentId = ""
				cached.FileSize = int64(i) * 1024
				cached.MTime = 0
			}
			files[i] = cached
		}
		if err := conn.CreateInBatches(&rows, syncLedgerPostgresBatchSize).Error; err != nil {
			t.Fatal(err)
		}
		sentinel := ledgerTestFile(totalRows)
		sentinel.SyncPathId = 2
		if err := conn.Create(&sentinel).Error; err != nil {
			t.Fatal(err)
		}

		for i, row := range rows {
			cached := files[i]
			expected := row
			expected.UpdatedAt = updatedAt
			expected.FileName = cached.FileName
			expected.V115PickCode = cached.PickCode
			expected.RemoteObjectId = cached.FileId
			expected.FileSize = cached.FileSize
			expected.ModifiedAt = cached.MTime
			expected.RemoteDirPath = cached.Path
			expected.LocalFilePath = models.SyncFileLocalPathForWrite(cached.LocalFilePath)
			expected.ThumbUrl = cached.ThumbUrl
			expected.OpenlistSign = cached.OpenlistSign
			expected.ContentSHA1 = cached.Sha1
			expected.ContentMD5 = ""
			expected.ParentId = cached.ParentId
			want[i] = expected
		}

		chunkRows := registerUnnestObserver(t, conn)
		syncer := ledgerTestSync(t, files)
		if err := syncer.handleTempTableDiff(); err != nil {
			t.Fatalf("handleTempTableDiff 失败: %v", err)
		}
		if !slices.Equal(*chunkRows, wantChunks) {
			t.Fatalf("handleTempTableDiff unnest 分块行数 = %v，期望 %v", *chunkRows, wantChunks)
		}
		if syncer.memSyncCache.Count() != 0 {
			t.Fatalf("内存缓存未清空：count=%d", syncer.memSyncCache.Count())
		}

		var got []models.SyncFile
		if err := conn.Where("sync_path_id = ?", 1).Order("id ASC").Find(&got).Error; err != nil {
			t.Fatal(err)
		}
		if len(got) != totalRows {
			t.Fatalf("持久化的行数 = %d，期望 %d", len(got), totalRows)
		}
		for i := range totalRows {
			if !reflect.DeepEqual(got[i], want[i]) {
				t.Fatalf("第 %d 行（ID=%d）字段不符：\ngot=%+v\nwant=%+v", i, got[i].ID, got[i], want[i])
			}
		}
		var savedSentinel models.SyncFile
		if err := conn.First(&savedSentinel, sentinel.ID).Error; err != nil || !reflect.DeepEqual(savedSentinel, sentinel) {
			t.Fatalf("其他目录行发生变化：got=%+v err=%v", savedSentinel, err)
		}
	})
}
