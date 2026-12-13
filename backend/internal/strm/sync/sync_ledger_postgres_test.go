//go:build integration

package syncstrm

import (
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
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
	oldDB, oldLog := db.Db, helpers.AppLogger
	conn, err := gorm.Open(postgres.New(postgres.Config{DriverName: "pgx", DSN: parsed.String()}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(4)
	sqlDB.SetMaxIdleConns(4)
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db, helpers.AppLogger = oldDB, oldLog
	})
	if err := db.Db.AutoMigrate(&models.SyncFile{}, &models.EmbyIndexState{}); err != nil {
		t.Fatal(err)
	}
	return schema
}

func TestSyncLedgerPostgresUnnestUpdateChunksOver256Rows(t *testing.T) {
	const (
		totalRows = 260
		updatedAt = int64(1700000900_000)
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
					modifiedAt:     1700000000_000 + int64(i),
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
		conn.NowFunc = func() time.Time { return time.UnixMilli(updatedAt) }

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
				cached.MTime = 1700001000_000 + int64(i)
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
