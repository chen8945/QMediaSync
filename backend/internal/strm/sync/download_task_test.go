package syncstrm

import (
	"fmt"
	"io"
	"log"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func setupDownloadTaskTestDB(t *testing.T, migrateModels ...any) *gorm.DB {
	t.Helper()
	prevDB, prevLogger := db.Db, helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("获取测试数据库连接失败: %v", err)
	}
	db.Db = testDB
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = prevDB
		helpers.AppLogger = prevLogger
	})
	if len(migrateModels) > 0 {
		if err := testDB.AutoMigrate(migrateModels...); err != nil {
			t.Fatalf("迁移测试表失败: %v", err)
		}
	}
	return testDB
}

func TestPendingDownloadFileIDsIncludesFinalPage(t *testing.T) {
	for _, count := range []int{1, 1000, 1001} {
		t.Run(fmt.Sprintf("%d_tasks", count), func(t *testing.T) {
			setupDownloadTaskTestDB(t, &models.DbDownloadTask{})

			tasks := make([]models.DbDownloadTask, 0, count)
			for index := range count {
				tasks = append(tasks, models.DbDownloadTask{
					Source:         models.DownloadSourceStrm,
					AccountId:      1,
					SyncPathId:     10,
					SourceType:     models.SourceType115,
					RemoteFileId:   fmt.Sprintf("file-%d", index),
					RemotePickCode: fmt.Sprintf("pick-%d", index),
					Status:         models.DownloadStatusPending,
				})
			}
			if err := db.Db.CreateInBatches(tasks, 100).Error; err != nil {
				t.Fatalf("创建待下载任务失败: %v", err)
			}

			syncer := &SyncStrm{
				Account:    &models.Account{ID: 1, SourceType: models.SourceType115},
				SyncPathId: 10,
				Sync:       &models.Sync{}, Logger: helpers.AppLogger,
			}
			existing, err := syncer.pendingDownloadFileIDs()
			if err != nil {
				t.Fatal(err)
			}
			if len(existing) != count || !existing["pick-0"] || !existing[fmt.Sprintf("pick-%d", count-1)] {
				t.Fatalf("去重集合 = %d 条，期望 %d 条并包含首尾任务", len(existing), count)
			}
		})
	}
}

func TestPendingDownloadFileIDsUsesSourceSpecificLocator(t *testing.T) {
	setupDownloadTaskTestDB(t, &models.DbDownloadTask{})
	if err := db.Db.Create(&models.DbDownloadTask{
		Source:       models.DownloadSourceStrm,
		AccountId:    1,
		SyncPathId:   10,
		SourceType:   models.SourceTypeBaiduPan,
		RemoteFileId: "baidu-fs-id",
		Status:       models.DownloadStatusPending,
	}).Error; err != nil {
		t.Fatalf("创建百度待下载任务失败: %v", err)
	}

	syncer := &SyncStrm{
		Account:    &models.Account{ID: 1, SourceType: models.SourceTypeBaiduPan},
		SyncPathId: 10,
		Sync:       &models.Sync{}, Logger: helpers.AppLogger,
	}
	existing, err := syncer.pendingDownloadFileIDs()
	if err != nil {
		t.Fatal(err)
	}
	if len(existing) != 1 || !existing["baidu-fs-id"] {
		t.Fatalf("百度下载去重集合 = %#v，期望使用 fs_id", existing)
	}
}

func TestPendingDownloadFileIDsIsolatesAccountAndSyncPath(t *testing.T) {
	setupDownloadTaskTestDB(t, &models.DbDownloadTask{})

	tasks := []models.DbDownloadTask{
		{
			Source:         models.DownloadSourceStrm,
			AccountId:      1,
			SyncPathId:     10,
			SourceType:     models.SourceType115,
			RemotePickCode: "current-scope",
			Status:         models.DownloadStatusPending,
		},
		{
			Source:         models.DownloadSourceStrm,
			AccountId:      2,
			SyncPathId:     10,
			SourceType:     models.SourceType115,
			RemotePickCode: "other-account",
			Status:         models.DownloadStatusPending,
		},
		{
			Source:         models.DownloadSourceStrm,
			AccountId:      1,
			SyncPathId:     11,
			SourceType:     models.SourceType115,
			RemotePickCode: "other-sync-path",
			Status:         models.DownloadStatusPending,
		},
	}
	if err := db.Db.Create(&tasks).Error; err != nil {
		t.Fatalf("创建待下载任务失败: %v", err)
	}

	syncer := &SyncStrm{
		Account:    &models.Account{ID: 1, SourceType: models.SourceType115},
		SyncPathId: 10,
		Sync:       &models.Sync{}, Logger: helpers.AppLogger,
	}
	existing, err := syncer.pendingDownloadFileIDs()
	if err != nil {
		t.Fatal(err)
	}
	if len(existing) != 1 || !existing["current-scope"] || existing["other-account"] || existing["other-sync-path"] {
		t.Fatalf("去重集合 = %#v，期望只包含当前账号和同步目录任务", existing)
	}
}

func TestAddMetaDownloadTaskCountsNewMeta(t *testing.T) {
	setupDownloadTaskTestDB(
		t,
		&models.DbDownloadTask{},
		&models.EmbyMediaSyncFile{},
		&models.EmbyLibrarySyncPath{},
	)

	s := &SyncStrm{}
	file := &models.SyncFile{
		SyncPathId:    10,
		SourceType:    models.SourceType115,
		V115PickCode:  "pick-meta",
		FileId:        "file-meta",
		FileName:      "movie.nfo",
		LocalFilePath: "/media/movie/movie.nfo",
		SyncPath:      &models.SyncPath{},
	}

	if err := s.addMetaDownloadTask(file); err != nil {
		t.Fatalf("添加下载任务失败: %v", err)
	}
	if got := atomic.LoadInt64(&s.NewMeta); got != 1 {
		t.Fatalf("NewMeta = %d，期望 1", got)
	}

	if err := s.addMetaDownloadTask(file, "baseline"); err != nil {
		t.Fatalf("duplicate enqueue: %v", err)
	}
	if s.NewMeta != 1 {
		t.Fatalf("duplicate counted: %d", s.NewMeta)
	}
	var task models.DbDownloadTask
	if err := db.Db.Where("remote_pick_code = ?", "pick-meta").First(&task).Error; err != nil {
		t.Fatalf("查询下载任务失败: %v", err)
	}
	if task.SyncPathId != 10 {
		t.Fatalf("下载任务 sync_path_id = %d，期望 10", task.SyncPathId)
	}
}

func TestTmpSyncPathSkipsPendingDownloadQueryAndUsesZeroSyncPathID(t *testing.T) {
	testDB := setupDownloadTaskTestDB(
		t,
		&models.DbDownloadTask{},
		&models.EmbyMediaSyncFile{},
		&models.EmbyLibrarySyncPath{},
	)
	var queries atomic.Int32
	if err := testDB.Callback().Query().Before("gorm:query").Register("count_tmp_sync_queries", func(*gorm.DB) {
		queries.Add(1)
	}); err != nil {
		t.Fatal(err)
	}

	syncer := &SyncStrm{
		Account:     &models.Account{ID: 7, SourceType: models.SourceType115},
		SyncPathId:  9876543210, // 模拟临时同步生成的 UnixNano 假 ID
		TmpSyncPath: true,
		TargetPath:  t.TempDir(),
		SourcePath:  "/Media",
		Sync:        &models.Sync{},
		Logger:      helpers.AppLogger,
	}
	existing, err := syncer.pendingDownloadFileIDs()
	if err != nil {
		t.Fatalf("pendingDownloadFileIDs failed: %v", err)
	}
	if len(existing) != 0 || queries.Load() != 0 {
		t.Fatalf("TmpSyncPath 不应执行 DB 查询：len=%d queries=%d", len(existing), queries.Load())
	}

	cacheItem := &SyncFileCache{
		SourceType: models.SourceType115,
		FileId:     "f-tmp",
		ParentId:   "root",
		Path:       "/Media",
		FileName:   "movie.nfo",
		PickCode:   "p-tmp",
		IsMeta:     true,
	}
	sf := cacheItem.GetSyncFile(syncer, "")
	if err := syncer.addMetaDownloadTask(sf); err != nil {
		t.Fatalf("addMetaDownloadTask failed: %v", err)
	}
	var saved models.DbDownloadTask
	if err := db.Db.Where("remote_pick_code = ?", "p-tmp").First(&saved).Error; err != nil {
		t.Fatalf("查询临时同步下载任务失败: %v", err)
	}
	if saved.SyncPathId != 0 {
		t.Fatalf("TmpSyncPath DbDownloadTask.SyncPathId = %d，期望 0", saved.SyncPathId)
	}
	if scope := syncer.transferSuspendScope(); scope.SyncPathID != 0 {
		t.Fatalf("TmpSyncPath transferSuspendScope.SyncPathID = %d，期望 0", scope.SyncPathID)
	}
}
