package controllers

import (
	"path/filepath"
	"sync"
	"testing"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	configruntime "qmediasync/internal/config/runtime"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/playback"
	directoryupload "qmediasync/internal/strm/upload"
)

var controllerTestDBMu sync.Mutex

func setupControllerTestDB(t *testing.T, tables ...any) *gorm.DB {
	t.Helper()
	return setupControllerTestDBAt(t, ":memory:", tables...)
}

func setupControllerTestDBAt(t *testing.T, filename string, tables ...any) *gorm.DB {
	t.Helper()

	testDB, err := gorm.Open(sqlite.Open(filename), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("读取底层测试数据库失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)

	controllerTestDBMu.Lock()
	restoreBcryptCost := models.OverridePasswordBcryptCostForTest(bcrypt.MinCost)
	originalDB := db.Db
	originalRunner := runAuthBackgroundTask
	db.Db = testDB
	playback.DefaultDirectLinkService.Clear()
	playback.DefaultProxyTickets.Clear()
	runAuthBackgroundTask = func(fn func()) {
		fn()
	}
	t.Cleanup(func() {
		directoryupload.StopDirectoryUploadService()
		playback.DefaultDirectLinkService.Clear()
		playback.DefaultProxyTickets.Clear()
		if filename != ":memory:" {
			_ = sqlDB.Close()
		}
		db.Db = originalDB
		runAuthBackgroundTask = originalRunner
		configruntime.Reset()
		restoreBcryptCost()
		controllerTestDBMu.Unlock()
	})

	if len(tables) > 0 {
		if err := db.Db.AutoMigrate(tables...); err != nil {
			t.Fatalf("迁移测试表失败: %v", err)
		}
	}
	return testDB
}

func setupConcurrentControllerTestDB(t *testing.T, tables ...any) *gorm.DB {
	t.Helper()

	testDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "controller.db")+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"), &gorm.Config{
		SkipDefaultTransaction: true,
	})
	if err != nil {
		t.Fatalf("打开并发测试数据库失败: %v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("读取底层并发测试数据库失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(8)
	sqlDB.SetMaxIdleConns(8)

	controllerTestDBMu.Lock()
	restoreBcryptCost := models.OverridePasswordBcryptCostForTest(bcrypt.MinCost)
	originalDB := db.Db
	originalRunner := runAuthBackgroundTask
	db.Db = testDB
	playback.DefaultDirectLinkService.Clear()
	playback.DefaultProxyTickets.Clear()
	runAuthBackgroundTask = func(fn func()) {
		fn()
	}
	t.Cleanup(func() {
		directoryupload.StopDirectoryUploadService()
		playback.DefaultDirectLinkService.Clear()
		playback.DefaultProxyTickets.Clear()
		_ = sqlDB.Close()
		db.Db = originalDB
		runAuthBackgroundTask = originalRunner
		configruntime.Reset()
		restoreBcryptCost()
		controllerTestDBMu.Unlock()
	})

	if len(tables) > 0 {
		if err := db.Db.AutoMigrate(tables...); err != nil {
			t.Fatalf("迁移并发测试表失败: %v", err)
		}
	}
	return testDB
}
