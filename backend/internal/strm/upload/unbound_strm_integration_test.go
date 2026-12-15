package directoryupload_test

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	syncstrm "qmediasync/internal/strm/sync"
	directoryupload "qmediasync/internal/strm/upload"
)

type stubRemoteClient struct {
	ensureDir directoryupload.RemoteDirectory
}

func (c *stubRemoteClient) EnsureDir(_ context.Context, _ *models.DirectoryUploadRule, _ string) (directoryupload.RemoteDirectory, error) {
	return c.ensureDir, nil
}

func (c *stubRemoteClient) FindFile(_ context.Context, _ string, _ string) (*directoryupload.RemoteFile, error) {
	return nil, nil
}

func (c *stubRemoteClient) DeleteFile(_ context.Context, _ string, _ string) error {
	return nil
}

func TestUnboundDirectoryUploadEndToEndGeneratesStrmWithZeroSyncFilesAndCleansSource(t *testing.T) {
	oldDB := db.Db
	oldLogger := helpers.AppLogger
	oldV115Log := helpers.V115Log
	oldSettings := configsettings.SettingsGlobal
	t.Cleanup(func() {
		db.Db = oldDB
		helpers.AppLogger = oldLogger
		helpers.V115Log = oldV115Log
		configsettings.SettingsGlobal = oldSettings
		if oldSettings != nil {
			configsettings.PublishSettingsSnapshot(*oldSettings)
		}
	})

	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	dbPath := filepath.Join(t.TempDir(), "unbound-e2e.db")
	testDB, err := gorm.Open(sqlite.Open(dbPath+"?_pragma=synchronous(OFF)&_pragma=journal_mode(MEMORY)&_pragma=temp_store(MEMORY)"), &gorm.Config{SkipDefaultTransaction: true})
	if err != nil {
		t.Fatalf("打开集成测试数据库失败: %v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	db.Db = testDB

	if err := db.Db.AutoMigrate(
		&models.Account{},
		&models.SyncPath{},
		&models.Sync{},
		&models.SyncFile{},
		&models.DbDownloadTask{},
		&models.DbUploadTask{},
		&models.UploadSession{},
		&models.DirectoryUploadRule{},
		&models.DirectoryUploadProcessedFile{},
		&models.StrmGenerationTask{},
		&models.Settings{},
		&models.MediaServerConfig{},
		&models.EmbyLibrary{},
		&models.EmbyLibrarySyncPath{},
		&models.EmbyLibraryRefreshTask{},
	); err != nil {
		t.Fatalf("迁移集成测试表失败: %v", err)
	}

	configsettings.SettingsGlobal = &models.Settings{
		FileDetailThreads: 2,
		SettingStrm: models.SettingStrm{
			StrmBaseUrl: "http://qms.local:12333",
			VideoExtArr: []string{".mkv", ".mp4"},
			MetaExtArr:  []string{".nfo"},
			AddPath:     2,
		},
	}
	configsettings.SettingsGlobal.SettingStrm = *configsettings.SettingsGlobal.SettingStrm.EncodeArr()
	if err := db.Db.Create(configsettings.SettingsGlobal).Error; err != nil {
		t.Fatal(err)
	}
	configsettings.PublishSettingsSnapshot(*configsettings.SettingsGlobal)

	account := &models.Account{
		SourceType: models.SourceType115,
		Name:       "115-unbound-e2e",
		UserId:     "user-115-e2e",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}

	watchRoot := t.TempDir()
	localStrmRoot := t.TempDir()
	nestedDir := filepath.Join(watchRoot, "Season 1")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sourceFile := filepath.Join(nestedDir, "Episode 01.mkv")
	if err := os.WriteFile(sourceFile, []byte("unbound-e2e-video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 创建完全独立的未绑定目录上传规则（sync_path_id = nil, strm_enabled = true, delete_source_after_success = true）。
	rule := &models.DirectoryUploadRule{
		AccountId:                account.ID,
		SourceType:               models.SourceType115,
		Name:                     "独立规则端到端 STRM",
		Enabled:                  true,
		MonitorPath:              watchRoot,
		RemoteRootPath:           "/unbound_media",
		RemoteRootId:             "cid-unbound-root",
		Recursive:                true,
		StrmEnabled:              true,
		LocalStrmPath:            localStrmRoot,
		StrmBaseURL:              "http://qms.local:12333",
		StrmUrlPathMode:          2,
		DeleteSourceAfterSuccess: true,
		RefreshMediaServers:      false,
	}
	if err := models.CreateDirectoryUploadRule(rule); err != nil {
		t.Fatalf("创建未绑定规则失败: %v", err)
	}

	// 1. directoryupload 引擎处理稳定文件 -> 创建 sync_path_id=0, directory_upload_rule_id=rule.ID 的上传任务。
	svc := directoryupload.NewService(directoryupload.ServiceOptions{
		Now: func() time.Time { return time.Unix(1700003000, 0) },
		RemoteClient: &stubRemoteClient{
			ensureDir: directoryupload.RemoteDirectory{
				ID:   "cid-season-1",
				Path: "/unbound_media/Season 1",
			},
		},
	})
	if err := svc.HandleStableFile(context.Background(), rule, sourceFile); err != nil {
		t.Fatalf("HandleStableFile 失败: %v", err)
	}

	var uploadTask models.DbUploadTask
	if err := db.Db.First(&uploadTask).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if uploadTask.SyncPathId != 0 || uploadTask.DirectoryUploadRuleId == nil || *uploadTask.DirectoryUploadRuleId != rule.ID {
		t.Fatalf("上传任务归属异常：sync_path_id=%d rule_id=%v", uploadTask.SyncPathId, uploadTask.DirectoryUploadRuleId)
	}

	// 2. 模拟上传成功并触发后处理入队未绑定 STRM 任务。
	uploadTask.Status = models.UploadStatusCompleted
	uploadTask.UploadResult = models.UploadResultMultipartUploaded
	uploadTask.RemoteFileId = "ub-file-e2e-1"
	uploadTask.RemotePickCode = "ub-pick-e2e-1"
	uploadTask.RemoteSha1 = "sha1-e2e-1"
	uploadTask.EndTime = time.Now().UTC().UnixMilli()
	if err := db.Db.Save(&uploadTask).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(&models.UploadSession{
		UploadTaskId:      uploadTask.ID,
		Status:            models.UploadSessionStatusCompleted,
		CompletedFileId:   uploadTask.RemoteFileId,
		CompletedPickCode: uploadTask.RemotePickCode,
		CompletedParentId: uploadTask.RemotePathId,
		CompletedSha1:     uploadTask.RemoteSha1,
		CompletedSize:     uploadTask.FileSize,
		CompletedMtime:    1700003000_000,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := uploadTask.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(); err != nil {
		t.Fatalf("入队未绑定 STRM 任务失败: %v", err)
	}

	var strmTask models.StrmGenerationTask
	if err := db.Db.Where("upload_task_id = ?", uploadTask.ID).First(&strmTask).Error; err != nil {
		t.Fatalf("未找到已入队的 StrmGenerationTask: %v", err)
	}
	if strmTask.SyncPathId != 0 || strmTask.DirectoryUploadRuleId == nil || *strmTask.DirectoryUploadRuleId != rule.ID {
		t.Fatalf("StrmGenerationTask 归属异常：sync_path_id=%d rule_id=%v", strmTask.SyncPathId, strmTask.DirectoryUploadRuleId)
	}

	// 3. 通过 syncstrm.StrmGenerationPipeline 执行未绑定 STRM 任务，验证 .strm 落盘、0 行 sync_files、且源文件被清理。
	pipeline := syncstrm.NewStrmGenerationPipeline(syncstrm.StrmGenerationPipelineOptions{
		Service:          syncstrm.NewStrmGenerationService(),
		WorkerCount:      2,
		FallbackInterval: 50 * time.Millisecond,
	})
	t.Cleanup(pipeline.Stop)
	pipeline.Start(context.Background())

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		saved, err := models.GetStrmGenerationTaskByID(strmTask.ID)
		if err == nil && saved != nil && saved.Status == models.StrmGenerationStatusCompleted {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	pipeline.Stop()

	savedStrm, err := models.GetStrmGenerationTaskByID(strmTask.ID)
	if err != nil || savedStrm.Status != models.StrmGenerationStatusCompleted {
		t.Fatalf("未绑定 STRM 任务未完成：task=%+v err=%v", savedStrm, err)
	}

	expectedStrm := filepath.Join(localStrmRoot, "unbound_media", "Season 1", "Episode 01.strm")
	strmData, err := os.ReadFile(expectedStrm)
	if err != nil {
		t.Fatalf("未绑定 .strm 文件未生成（%s）: %v", expectedStrm, err)
	}
	if !strings.Contains(string(strmData), "pickcode=ub-pick-e2e-1") {
		t.Fatalf(".strm 文件内容异常: %q", string(strmData))
	}

	// Gate A Lock #12 硬不变量：绝不写入任何 sync_files 行！
	var syncFileCount int64
	if err := db.Db.Model(&models.SyncFile{}).Count(&syncFileCount).Error; err != nil {
		t.Fatal(err)
	}
	if syncFileCount != 0 {
		t.Fatalf("违反 Lock #12：未绑定 STRM 生成向 sync_files 写入了 %d 行记录", syncFileCount)
	}

	// STRM 完成后自动清理本地源文件及空父目录，同时保留监控根目录。
	if _, err := os.Stat(sourceFile); !os.IsNotExist(err) {
		t.Fatalf("STRM 完成后源文件应已删除，stat err=%v", err)
	}
	if _, err := os.Stat(nestedDir); !os.IsNotExist(err) {
		t.Fatalf("空父目录应已清理，stat err=%v", err)
	}
	if _, err := os.Stat(watchRoot); err != nil {
		t.Fatalf("监控根目录必须保留，stat err=%v", err)
	}
}
