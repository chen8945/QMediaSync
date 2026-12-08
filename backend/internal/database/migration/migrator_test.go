package migration

import (
	"errors"
	"io"
	"log"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestResetSequenceReturnsMaxIDQueryFailure(t *testing.T) {
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	originalDB := db.Db
	db.Db = testDB
	t.Cleanup(func() {
		db.Db = originalDB
		if err := sqlDB.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := ResetSequence("missing_restore_table", "id"); err == nil {
		t.Fatal("查询失败不能当作空表而忽略序列修复失败")
	}
}

func TestBatchCreateTableCreatesMigratorTable(t *testing.T) {
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb

	if err := BatchCreateTable(); err != nil {
		t.Fatalf("批量建表失败: %v", err)
	}
	if !db.Db.Migrator().HasTable(models.Migrator{}) {
		t.Fatal("批量建表应创建 migrator 表")
	}
	if !db.Db.Migrator().HasIndex(&models.DbUploadTask{}, models.ActiveUploadTaskUniqueIndexName) {
		t.Fatal("批量建表应创建活跃上传任务唯一索引")
	}
	assertSyncFileLookupIndexes(t)
}

func TestBatchCreateTableCreatesEmbyLibraryRefreshTasksTable(t *testing.T) {
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb

	if err := BatchCreateTable(); err != nil {
		t.Fatalf("批量建表失败: %v", err)
	}
	if !db.Db.Migrator().HasTable(models.EmbyLibraryRefreshTask{}) {
		t.Fatal("批量建表应创建 media_server_refresh_tasks 表")
	}
}

func TestBatchCreateTableCreatesUploadStrmTables(t *testing.T) {
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb

	if err := BatchCreateTable(); err != nil {
		t.Fatalf("批量建表失败: %v", err)
	}
	for _, table := range []any{models.UploadSession{}, models.DirectoryUploadRule{}, models.StrmGenerationTask{}} {
		if !db.Db.Migrator().HasTable(table) {
			t.Fatalf("批量建表应创建 %s 表", models.GetTableName(table))
		}
	}
}

func TestBatchCreateTableCreatesDirectoryUploadProcessedFilesTable(t *testing.T) {
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb

	if err := BatchCreateTable(); err != nil {
		t.Fatalf("批量建表失败: %v", err)
	}
	if !db.Db.Migrator().HasTable(models.DirectoryUploadProcessedFile{}) {
		t.Fatal("批量建表应创建 directory_upload_processed_files 表")
	}
}

func TestInitDBDoesNotCreateDefaultAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb
	helpers.AppLogger = &helpers.QLogger{
		Logger: log.New(io.Discard, "", 0),
	}

	if _, err := InitDB(); err != nil {
		t.Fatalf("初始化数据库失败: %v", err)
	}
	assertSyncFileLookupIndexes(t)

	var count int64
	if err := db.Db.Model(&models.User{}).Count(&count).Error; err != nil {
		t.Fatalf("统计用户失败: %v", err)
	}
	if count != 0 {
		t.Fatalf("新库初始化后用户数量 = %d，期望 0", count)
	}
	var settings models.Settings
	if err := db.Db.First(&settings).Error; err != nil {
		t.Fatal(err)
	}
	if settings.UploadThreads != models.DefaultUploadThreads {
		t.Fatalf("新库同时上传任务数 = %d，期望默认 1", settings.UploadThreads)
	}
	if settings.DownloadThreads != 1 || settings.FileDetailThreads != 3 || settings.OpenlistQPS != 3 || settings.OpenlistRetry != 1 || settings.OpenlistRetryDelay != 60 || settings.FileListPageSize != 1150 {
		t.Fatalf("新库线程/限速默认值异常：%+v", settings.SettingThreads)
	}
	if settings.MultiPlaybackEnabled != 0 {
		t.Fatalf("新库多端播放开关 = %d，期望默认关闭", settings.MultiPlaybackEnabled)
	}
	if settings.StrmPreloadEnabled != 0 || db.Db.Migrator().HasColumn(&models.SyncPath{}, "strm_preload_enabled") {
		t.Fatal("预加载应默认关闭且只存在于全局设置")
	}
	if db.Db.Migrator().HasColumn(&models.SyncPath{}, "multi_playback_enabled") {
		t.Fatal("多端播放应只存在于全局设置，不能扩散到同步目录")
	}
	for range 2 {
		var version models.Migrator
		if err := db.Db.First(&version).Error; err != nil || version.SchemaVersion != models.MaxVersionCode {
			t.Fatalf("新库应直接初始化为版本 %d：%+v %v", models.MaxVersionCode, version, err)
		}
		for _, field := range []string{"ScanResult", "LedgerStatus", "LedgerFinishedAt", "LedgerError"} {
			if !db.Db.Migrator().HasColumn(&models.Sync{}, field) {
				t.Fatalf("新库缺少同步结果字段：%s", field)
			}
		}
		if err := Migrate(); err != nil {
			t.Fatal(err)
		}
	}
}

type accountWithoutIdentityIndexes struct {
	models.BaseModel

	Name           string
	ProviderUserID string `gorm:"column:provider_user_id"`
}

func (accountWithoutIdentityIndexes) TableName() string {
	return "accounts"
}

func TestEnsureAccountIdentityUniqueIndexesRejectsExistingDuplicates(t *testing.T) {
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDb
	if err := db.Db.AutoMigrate(&accountWithoutIdentityIndexes{}); err != nil {
		t.Fatalf("创建测试账号表失败: %v", err)
	}
	if err := db.Db.Create([]*accountWithoutIdentityIndexes{
		{Name: "重复备注", ProviderUserID: "user-1"},
		{Name: "重复备注", ProviderUserID: "user-2"},
	}).Error; err != nil {
		t.Fatalf("写入重复账号失败: %v", err)
	}
	if err := ensureAccountIdentityUniqueIndexes(db.Db); err == nil {
		t.Fatal("已有重复非空 Name 时应拒绝创建唯一索引")
	}
	if db.Db.Migrator().HasIndex(&models.Account{}, models.AccountNameUniqueIndexName) {
		t.Fatal("迁移失败时不应留下 Name 唯一索引")
	}
}

func TestEnsureActiveUploadTaskUniqueIndexKeepsMostAdvancedDuplicate(t *testing.T) {
	setupQueueStatusTestDB(t)
	pending := &models.DbUploadTask{
		Source:         models.UploadSourceStrm,
		SourceType:     models.SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/target/movie.mkv",
		Status:         models.UploadStatusPending,
	}
	uploading := &models.DbUploadTask{
		Source:         models.UploadSourceStrm,
		SourceType:     models.SourceType115,
		AccountId:      1,
		RemoteFullPath: "/remote/target/movie.mkv",
		Status:         models.UploadStatusUploading,
	}
	if err := db.Db.Create([]*models.DbUploadTask{pending, uploading}).Error; err != nil {
		t.Fatalf("创建旧活跃重复上传任务失败: %v", err)
	}

	if err := ensureActiveUploadTaskUniqueIndex(db.Db); err != nil {
		t.Fatalf("迁移活跃上传任务唯一索引失败: %v", err)
	}

	var gotPending, gotUploading models.DbUploadTask
	if err := db.Db.First(&gotPending, pending.ID).Error; err != nil {
		t.Fatalf("读取待上传任务失败: %v", err)
	}
	if err := db.Db.First(&gotUploading, uploading.ID).Error; err != nil {
		t.Fatalf("读取上传中任务失败: %v", err)
	}
	if gotPending.Status != models.UploadStatusCancelled || gotUploading.Status != models.UploadStatusUploading {
		t.Fatalf("迁移应保留进度最高的任务: pending=%+v, uploading=%+v", gotPending, gotUploading)
	}
}

func TestEnsureActiveDownloadTaskUniqueIndexKeepsDownloadingDuplicate(t *testing.T) {
	setupQueueStatusTestDB(t)
	pending := &models.DbDownloadTask{
		Source:       models.DownloadSourceStrm,
		SourceType:   models.SourceType115,
		AccountId:    1,
		SyncPathId:   10,
		RemoteFileId: "115-file-id",
		Status:       models.DownloadStatusPending,
	}
	downloading := &models.DbDownloadTask{
		Source:       models.DownloadSourceStrm,
		SourceType:   models.SourceType115,
		AccountId:    1,
		SyncPathId:   10,
		RemoteFileId: "115-file-id",
		Status:       models.DownloadStatusDownloading,
	}
	if err := db.Db.Create([]*models.DbDownloadTask{pending, downloading}).Error; err != nil {
		t.Fatalf("创建旧活跃重复下载任务失败: %v", err)
	}

	if err := ensureActiveDownloadTaskUniqueIndex(db.Db); err != nil {
		t.Fatalf("迁移活跃下载任务唯一索引失败: %v", err)
	}

	var gotPending, gotDownloading models.DbDownloadTask
	if err := db.Db.First(&gotPending, pending.ID).Error; err != nil {
		t.Fatalf("读取待下载任务失败: %v", err)
	}
	if err := db.Db.First(&gotDownloading, downloading.ID).Error; err != nil {
		t.Fatalf("读取下载中任务失败: %v", err)
	}
	if gotPending.Status != models.DownloadStatusCancelled || gotDownloading.Status != models.DownloadStatusDownloading {
		t.Fatalf("迁移应保留进度最高的任务: pending=%+v, downloading=%+v", gotPending, gotDownloading)
	}
	if gotPending.DedupScopeHash == "" || gotPending.DedupLocatorHash == "" || gotDownloading.DedupScopeHash == "" || gotDownloading.DedupLocatorHash == "" {
		t.Fatalf("迁移应回填下载去重键: pending=%+v, downloading=%+v", gotPending, gotDownloading)
	}
}

func TestBatchCreateTableRepairsSyncFileSiblingPathIndex(t *testing.T) {
	setupSyncLedgerTestDB(t)
	if err := BatchCreateTable(); err != nil {
		t.Fatal(err)
	}
	want := models.SyncFile{SyncPathId: 1, FileId: "kept", RemoteDirPath: "/媒体/旧目录", Uploaded: true}
	if err := db.Db.Create(&want).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Migrator().DropIndex(&models.SyncFile{}, syncFileSiblingPathIndexName); err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Migrator().DropIndex(&models.SyncFile{}, syncFileNameIndexName); err != nil {
		t.Fatal(err)
	}
	failedIndexName := syncFileSiblingPathIndexName
	if db.Db.Dialector.Name() == "sqlite" {
		failedIndexName = syncFileIdentityIndexName
		if err := db.Db.Migrator().DropIndex(&models.SyncFile{}, syncFileIdentityIndexName); err != nil {
			t.Fatal(err)
		}
	}
	indexErr := errors.New("index repair failed")
	failIndex := true
	if err := db.Db.Callback().Raw().Before("gorm:raw").Register("test:fail_sibling_index", func(tx *gorm.DB) {
		if failIndex && strings.Contains(tx.Statement.SQL.String(), "CREATE INDEX IF NOT EXISTS "+failedIndexName) {
			tx.AddError(indexErr)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := BatchCreateTable(); !errors.Is(err, indexErr) {
		t.Fatalf("修复应返回索引失败：%v", err)
	}
	failIndex = false
	for range 2 {
		if err := BatchCreateTable(); err != nil {
			t.Fatal(err)
		}
	}
	assertSyncFileLookupIndexes(t)
	var got models.SyncFile
	if err := db.Db.First(&got, want.ID).Error; err != nil || got != want {
		t.Fatalf("修复不能改写原记录：%+v %v", got, err)
	}
}

func assertSyncFileLookupIndexes(t *testing.T) {
	t.Helper()
	if !db.Db.Migrator().HasIndex(&models.SyncFile{}, syncFileSiblingPathIndexName) {
		t.Fatal("缺少同目录查询索引")
	}
	if db.Db.Migrator().HasIndex(&models.SyncFile{}, syncFileIdentityIndexName) != (db.Db.Dialector.Name() == "sqlite") {
		t.Fatal("文件身份索引应只在 SQLite 创建")
	}
	if !db.Db.Migrator().HasIndex(&models.SyncFile{}, syncFileNameIndexName) {
		t.Fatal("缺少完整名称查询索引")
	}
}

func assertEmbyMigrationVersion(t *testing.T, conn *gorm.DB, want int) {
	t.Helper()
	record, err := readMigrationRecord(conn)
	if err != nil {
		t.Fatalf("读取迁移版本失败: %v", err)
	}
	if record.SchemaVersion != want {
		t.Fatalf("迁移版本 = %d，期望 %d", record.SchemaVersion, want)
	}
}

func TestSyncFileIdentityIndexKeepsLookupResults(t *testing.T) {
	setupSyncLedgerTestDB(t)
	if err := db.Db.AutoMigrate(&models.SyncFile{}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSyncFileLookupIndexes(db.Db); err != nil {
		t.Fatal(err)
	}
	assertSyncFileLookupIndexes(t)
	rows := []models.SyncFile{
		{BaseModel: models.BaseModel{ID: 1}, SyncPathId: 20, FileId: "same"},
		{BaseModel: models.BaseModel{ID: 2}, SyncPathId: 10, FileId: "same"},
		{BaseModel: models.BaseModel{ID: 3}, SyncPathId: 10, FileId: "same"},
	}
	if err := db.Db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		syncPathID uint
		fileID     string
		wantID     uint
	}{
		{"earliest_duplicate", 10, "same", 2},
		{"other_sync_path", 20, "same", 1},
		{"missing", 10, "missing", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got models.SyncFile
			err := db.Db.Where("file_id = ? AND sync_path_id = ?", tc.fileID, tc.syncPathID).First(&got).Error
			if tc.wantID == 0 {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("缺失文件不能匹配其他身份：%+v %v", got, err)
				}
			} else if err != nil || got.ID != tc.wantID {
				t.Fatalf("文件查询结果变化：%+v %v", got, err)
			}
			if db.Db.Dialector.Name() == "sqlite" {
				var plan []struct{ Detail string }
				if err := db.Db.Raw("EXPLAIN QUERY PLAN SELECT * FROM sync_files WHERE file_id = ? AND sync_path_id = ? ORDER BY id LIMIT 1", tc.fileID, tc.syncPathID).Scan(&plan).Error; err != nil {
					t.Fatal(err)
				}
				if len(plan) != 1 || !strings.Contains(plan[0].Detail, syncFileIdentityIndexName) || !strings.Contains(plan[0].Detail, "file_id=?") {
					t.Fatalf("文件查询应同时按同步目录和文件 ID 定位：%+v", plan)
				}
				t.Logf("plan=%s", plan[0].Detail)
			}
		})
	}
}

func TestSyncFileNameIndexKeepsLookupResults(t *testing.T) {
	setupSyncLedgerTestDB(t)
	if err := db.Db.AutoMigrate(&models.SyncFile{}); err != nil {
		t.Fatal(err)
	}
	assertRows := seedSyncFileNameIndexRows(t, db.Db)
	assertRows(db.Db)
	for range 2 {
		if err := EnsureSyncFileLookupIndexes(db.Db); err != nil {
			t.Fatal(err)
		}
		assertSyncFileLookupIndexes(t)
		assertRows(db.Db)
	}
}

func seedSyncFileNameIndexRows(t *testing.T, conn *gorm.DB) func(*gorm.DB) {
	t.Helper()
	// 不可压缩的长名称防止 PostgreSQL 压缩恰好掩盖 B-tree 单项长度限制。
	name := []byte("电影'完整名称-")
	random := rand.New(rand.NewPCG(3, 4))
	for range 16 * 1024 {
		name = append(name, "abcdefghijklmnopqrstuvwxyz0123456789"[random.IntN(36)])
	}
	base := models.SyncFile{SourceType: models.SourceType115, AccountId: 1, SyncPathId: 10,
		FileId: "same-directory", FileType: cloudtypes.TypeDir, RemoteDirPath: "/movies", FileName: string(name)}
	rows := make([]models.SyncFile, 9)
	ids := make([]uint, len(rows))
	for i := range rows {
		rows[i] = base
		rows[i].ID = uint(i + 1)
		ids[i] = rows[i].ID
	}
	rows[2].RemoteDirPath = "movies"
	rows[3].AccountId = 2
	rows[4].SyncPathId = 20
	rows[5].SourceType = models.SourceTypeBaiduPan
	rows[6].RemoteDirPath = "/elsewhere"
	rows[7].FileName += "-suffix"
	rows[8].FileType = cloudtypes.TypeFile
	if err := conn.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec("INSERT INTO sync_files (id, file_name) VALUES (?, NULL)", 10).Error; err != nil {
		t.Fatal(err)
	}
	return func(current *gorm.DB) {
		t.Helper()
		var got []models.SyncFile
		if err := current.Where("id IN ?", ids).Order("id").Find(&got).Error; err != nil || !reflect.DeepEqual(got, rows) {
			t.Fatalf("名称索引改写了长名称或重复名称记录：err=%v", err)
		}
		var nullRows int64
		if err := current.Model(&models.SyncFile{}).Where("id = ? AND file_name IS NULL", 10).Count(&nullRows).Error; err != nil || nullRows != 1 {
			t.Fatalf("NULL 名称变化：count=%d err=%v", nullRows, err)
		}
		for _, lookup := range []struct {
			name string
			ids  []uint
		}{
			{base.FileName, []uint{1, 2, 3}},
			{rows[7].FileName, []uint{8}},
			{base.FileName[:len(base.FileName)-1], nil},
		} {
			var gotIDs []uint
			if err := current.Model(&models.SyncFile{}).
				Where("source_type = ? AND account_id = ? AND sync_path_id = ? AND file_type = ?", base.SourceType, base.AccountId, base.SyncPathId, base.FileType).
				Where("remote_dir_path IN ? AND file_name = ?", embyDirectoryPathRepresentations(base.RemoteDirPath), lookup.name).
				Order("id").Pluck("id", &gotIDs).Error; err != nil || !slices.Equal(gotIDs, lookup.ids) {
				t.Fatalf("完整名称查询的范围或结果变化：got=%v want=%v err=%v", gotIDs, lookup.ids, err)
			}
		}
	}
}
