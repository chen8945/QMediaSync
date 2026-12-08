package models

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
)

const mediaDownloadTestItem = "11111111111111111111111111111111"

func setupMediaDownloadTestDB(t *testing.T) {
	t.Helper()
	oldDB := db.Db
	setupQueueStatusTestDB(t)
	sqlDB, err := db.Db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.Close(); db.Db = oldDB })
	if err := db.Db.AutoMigrate(&MediaServerConfig{}); err != nil {
		t.Fatal(err)
	}
}

func saveMediaDownloadConfig(t *testing.T, kind MediaServerType, address, key string) *MediaServerConfig {
	t.Helper()
	config := &MediaServerConfig{MediaServerType: kind, Enabled: true, ServerURL: address, APIKey: key}
	if err := db.Db.Create(config).Error; err != nil {
		t.Fatal(err)
	}
	return config
}

type cleanupPersistenceDatabase func(*testing.T) (*gorm.DB, func() *gorm.DB)

func setupCleanupSQLite(t *testing.T) (*gorm.DB, func() *gorm.DB) {
	t.Helper()
	previousDB, previousLogger := db.Db, helpers.AppLogger
	databasePath := filepath.Join(t.TempDir(), "cleanup.db")
	var current *gorm.DB
	open := func() *gorm.DB {
		t.Helper()
		if current != nil {
			connection, err := current.DB()
			if err != nil {
				t.Fatal(err)
			}
			if err := connection.Close(); err != nil {
				t.Fatal(err)
			}
		}
		var err error
		current, err = gorm.Open(sqlite.Open(databasePath), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			t.Fatal(err)
		}
		connection, err := current.DB()
		if err != nil {
			t.Fatal(err)
		}
		connection.SetMaxOpenConns(1)
		db.Db = current
		return current
	}
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		if current != nil {
			connection, err := current.DB()
			if err == nil {
				err = connection.Close()
			}
			if err != nil {
				t.Error(err)
			}
		}
		db.Db, helpers.AppLogger = previousDB, previousLogger
	})
	return open(), open
}

func setupEmbyRefreshTestDB(t *testing.T) {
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
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db, helpers.AppLogger = oldDB, oldLogger
	})
	db.Db = testDb
	if err := db.Db.AutoMigrate(
		&MediaServerConfig{},
		&EmbyIndexState{},
		&EmbyMediaItem{},
		&EmbyMediaSyncFile{},
		&EmbyLibrarySyncPath{},
		&EmbyLibraryRefreshTask{},
		&SyncFile{},
		&DbDownloadTask{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	if err := db.Db.Create(&MediaServerConfig{MediaServerType: MediaServerEmby, Enabled: true, ServerURL: "http://emby.invalid", APIKey: "test-key", RefreshLibraryEnabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	IsStrmSyncTaskActiveFunc = nil
}

type baiduUploadTransport http.HandlerFunc

func (transport baiduUploadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	recorder := httptest.NewRecorder()
	transport(recorder, req)
	response := recorder.Result()
	response.Request = req
	return response, nil
}

func setupUpload115ProcessedTestDB(t *testing.T) {
	t.Helper()
	oldDB, oldLogger := db.Db, helpers.AppLogger
	if helpers.AppLogger == nil {
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	}
	testDB := db.InitSqlite3(filepath.Join(t.TempDir(), "upload.db"))
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("读取测试数据库连接失败: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	db.Db = testDB.WithContext(ctx)
	t.Cleanup(func() {
		cancel()
		_ = sqlDB.Close()
		db.Db, helpers.AppLogger = oldDB, oldLogger
	})
	if err := db.Db.AutoMigrate(&DbUploadTask{}, &UploadSession{}, &DirectoryUploadProcessedFile{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
}

func setupFreshInitializationSQLite(t *testing.T) func() *gorm.DB {
	t.Helper()
	filename := filepath.Join(t.TempDir(), "fresh.db")
	previousDB, previousLogger := db.Db, helpers.AppLogger
	var conn *gorm.DB
	open := func() *gorm.DB {
		if conn != nil {
			sqlDB, err := conn.DB()
			if err != nil {
				t.Fatal(err)
			}
			if err := sqlDB.Close(); err != nil {
				t.Fatal(err)
			}
		}
		var err error
		conn, err = gorm.Open(sqlite.Open(filename), &gorm.Config{SkipDefaultTransaction: true, Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			t.Fatal(err)
		}
		sqlDB, err := conn.DB()
		if err != nil {
			t.Fatal(err)
		}
		sqlDB.SetMaxOpenConns(1)
		db.Db = conn
		return conn
	}
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	open()
	t.Cleanup(func() {
		if conn != nil {
			if sqlDB, err := conn.DB(); err == nil {
				_ = sqlDB.Close()
			}
		}
		db.Db, helpers.AppLogger = previousDB, previousLogger
	})
	return open
}

func createActiveDownloadTaskUniqueIndexForTest(dbConn *gorm.DB) error {
	return dbConn.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS ` + ActiveDownloadTaskUniqueIndexName + `
		ON download_tasks (source, source_type, account_id, dedup_scope_hash, dedup_locator_hash)
		WHERE dedup_scope_hash IS NOT NULL AND dedup_scope_hash <> ''
			AND dedup_locator_hash IS NOT NULL AND dedup_locator_hash <> ''
			AND status IN (0, 1)`).Error
}

func createActiveUploadTaskUniqueIndexForTest(dbConn *gorm.DB) error {
	return dbConn.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS ` + ActiveUploadTaskUniqueIndexName + `
		ON upload_tasks (source, source_type, account_id, (` + UploadTaskTargetSQL + `))
		WHERE ` + ActiveUploadTaskPredicateSQL).Error
}

func createStrmGenerationQueueIndexForTest(conn *gorm.DB) error {
	if !conn.Migrator().HasTable(&StrmGenerationTask{}) {
		return nil
	}
	return conn.Exec("CREATE INDEX IF NOT EXISTS idx_strm_generation_tasks_queue ON strm_generation_tasks ((" +
		StrmGenerationQueueOrder + "), id) WHERE " + StrmGenerationQueueActive).Error
}

// 以下导出仅供外部测试包 models_test 复用测试夹具与内部观测断言，避免 models ↔ database/migration 测试环。

func SetupFreshInitializationSQLiteForTest(t *testing.T) func() *gorm.DB {
	return setupFreshInitializationSQLite(t)
}

func SetupStrmGenerationTaskTestDBForTest(t *testing.T) {
	setupStrmGenerationTaskTestDB(t)
}

func SetupStrmGenerationQueuePostgresForTest(t *testing.T) *gorm.DB {
	return setupStrmGenerationQueuePostgres(t)
}

func SetupSyncScopeTestForTest(t *testing.T) *SyncPath {
	return setupSyncScopeTest(t)
}

func ReadSyncLogicalPositionsForTest(ctx context.Context, handle *gorm.DB, id uint, allFiles bool, fileID, pickCode string) ([]SyncFile, error) {
	return readSyncLogicalPositions(ctx, handle, id, allFiles, fileID, pickCode)
}
