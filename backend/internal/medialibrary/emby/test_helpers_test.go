package emby

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/cloud/baidupan"
	v115open "qmediasync/internal/cloud/v115/openapi"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
	"qmediasync/internal/transfer"
)

func TestMain(m *testing.M) {
	RegisterOrchestrationHooks()
	configsettings.RegisterModelHooks()
	transfer.RegisterHooks()
	// 合并后的 medialibrary/emby 包含大量本地 httptest 网盘替身单测；放宽测试进程内的 115/百度限速器，
	// 避免默认 3 QPS 等待使单包测试超过 go test 默认 10m 超时。
	v115open.SetGlobalExecutorConfig(100, 1_000_000, 1_000_000)
	baidupan.SetAPIRateLimit(100)
	os.Exit(m.Run())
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

func fastTestSQLiteDSN(path string) string {
	return path + "?_pragma=synchronous(OFF)&_pragma=journal_mode(MEMORY)&_pragma=temp_store(MEMORY)"
}

type cachedSQLiteSchema struct {
	once       sync.Once
	statements []string
	err        error
}

var embyCachedSQLiteSchemas sync.Map

func applyCachedEmbySQLiteSchema(t *testing.T, conn *gorm.DB, key string, migrate func(*gorm.DB) error) {
	t.Helper()
	entryAny, _ := embyCachedSQLiteSchemas.LoadOrStore(key, &cachedSQLiteSchema{})
	entry := entryAny.(*cachedSQLiteSchema)
	entry.once.Do(func() {
		memConn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
			Logger: logger.Default.LogMode(logger.Silent),
		})
		if err != nil {
			entry.err = err
			return
		}
		if sqlDB, err := memConn.DB(); err == nil {
			sqlDB.SetMaxOpenConns(1)
			defer func() { _ = sqlDB.Close() }()
		}
		if err := migrate(memConn); err != nil {
			entry.err = err
			return
		}
		var statements []string
		if err := memConn.Raw(`
			SELECT sql FROM sqlite_master
			WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%'
			ORDER BY CASE type WHEN 'table' THEN 0 WHEN 'index' THEN 1 ELSE 2 END, rowid
		`).Scan(&statements).Error; err != nil {
			entry.err = err
			return
		}
		entry.statements = statements
	})
	if entry.err != nil {
		t.Fatalf("构建测试 SQLite 模板 %s 失败: %v", key, entry.err)
	}
	if err := conn.Transaction(func(tx *gorm.DB) error {
		for _, stmt := range entry.statements {
			if err := tx.Exec(stmt).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("重放测试 SQLite 模板 %s 失败: %v", key, err)
	}
}

func setupEmbyMediaTestDB(t *testing.T) {
	t.Helper()
	oldDB, oldLogger := db.Db, helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDB, err := gorm.Open(sqlite.Open(fastTestSQLiteDSN(filepath.Join(t.TempDir(), "emby_media_test.db"))), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("获取数据库连接失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	db.Db = testDB
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db, helpers.AppLogger = oldDB, oldLogger
	})
	if err := db.Db.AutoMigrate(&models.EmbyMediaItem{}, &models.EmbyMediaSyncFile{}); err != nil {
		t.Fatalf("迁移媒体测试表失败: %v", err)
	}
}

func setupQueueStatusTestDB(t *testing.T) {
	t.Helper()
	oldDB, oldLogger := db.Db, helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDB, err := gorm.Open(sqlite.Open(fastTestSQLiteDSN(filepath.Join(t.TempDir(), "queue_status.db"))), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("获取数据库连接失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	db.Db = testDB
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db, helpers.AppLogger = oldDB, oldLogger
	})
	if err := db.Db.AutoMigrate(&models.DbDownloadTask{}, &models.DbUploadTask{}); err != nil {
		t.Fatalf("迁移队列测试表失败: %v", err)
	}
}

func refreshEmbyLibraryTask(task *models.EmbyLibraryRefreshTask) error {
	return RefreshLibraryTaskContext(context.Background(), task)
}

func executeEmbyRefreshTask(client *embyclientrestgo.Client, task *models.EmbyLibraryRefreshTask, configs ...*models.MediaServerConfig) error {
	return ExecuteRefreshTaskContext(context.Background(), client, task, configs...)
}

func resolveEmbyTargetLibraryRemote(target models.EmbyRefreshTarget, configs ...*models.MediaServerConfig) models.EmbyLibraryResolution {
	return ResolveTargetLibraryRemoteContext(context.Background(), target, configs...)
}
