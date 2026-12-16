package directoryupload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	v115open "qmediasync/internal/cloud/v115/openapi"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
)

type fakeRemoteClient struct {
	parentID       string
	files          map[string]*RemoteFile
	deletedFileIDs []string
	ensureDirErr   error
	ensureDirCalls int
	findFileCalls  int
	onDelete       func(fileID string)
}

func (c *fakeRemoteClient) EnsureDir(context.Context, *models.DirectoryUploadRule, string) (RemoteDirectory, error) {
	c.ensureDirCalls++
	if c.ensureDirErr != nil {
		return RemoteDirectory{}, c.ensureDirErr
	}
	return RemoteDirectory{ID: c.parentID, Path: "/remote/movie"}, nil
}

func (c *fakeRemoteClient) FindFile(_ context.Context, _ string, fileName string) (*RemoteFile, error) {
	c.findFileCalls++
	if c.files == nil {
		return nil, nil
	}
	return c.files[fileName], nil
}

func (c *fakeRemoteClient) DeleteFile(_ context.Context, _ string, fileID string) error {
	c.deletedFileIDs = append(c.deletedFileIDs, fileID)
	if c.onDelete != nil {
		c.onDelete(fileID)
	}
	return nil
}

var (
	directoryUploadTestSchemaOnce sync.Once
	directoryUploadTestSchemaDDL  []string
	directoryUploadTestSchemaErr  error
)

func loadDirectoryUploadTestSchemaDDL() ([]string, error) {
	directoryUploadTestSchemaOnce.Do(func() {
		memDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			directoryUploadTestSchemaErr = err
			return
		}
		if sqlDB, err := memDB.DB(); err == nil {
			sqlDB.SetMaxOpenConns(1)
			defer func() { _ = sqlDB.Close() }()
		}
		if err := memDB.AutoMigrate(
			&models.Account{},
			&models.SyncPath{},
			&models.DirectoryUploadRule{},
			&models.DirectoryUploadProcessedFile{},
			&models.DbUploadTask{},
			&models.UploadSession{},
			&models.StrmGenerationTask{},
		); err != nil {
			directoryUploadTestSchemaErr = err
			return
		}
		var statements []string
		if err := memDB.Raw(`
			SELECT sql FROM sqlite_master
			WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%'
			ORDER BY CASE type WHEN 'table' THEN 0 WHEN 'index' THEN 1 ELSE 2 END, rowid
		`).Scan(&statements).Error; err != nil {
			directoryUploadTestSchemaErr = err
			return
		}
		directoryUploadTestSchemaDDL = statements
	})
	return directoryUploadTestSchemaDDL, directoryUploadTestSchemaErr
}

func setupDirectoryUploadServiceTestDB(t *testing.T) {
	t.Helper()
	oldDB, oldLogger, oldSettings := db.Db, helpers.AppLogger, configsettings.SettingsGlobal
	if helpers.AppLogger == nil {
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	}
	testDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "directoryupload.db")+"?_pragma=synchronous(OFF)&_pragma=journal_mode(MEMORY)&_pragma=temp_store(MEMORY)"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	// SQLite 连接持有文件句柄，Windows 下会让 t.TempDir 的目录清理失败；
	// cleanup 在 TempDir 之后注册，按 LIFO 先于目录删除执行。
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("获取测试数据库连接失败: %v", err)
	}
	t.Cleanup(func() {
		db.Db, helpers.AppLogger, configsettings.SettingsGlobal = oldDB, oldLogger, oldSettings
		if oldSettings != nil {
			configsettings.PublishSettingsSnapshot(*oldSettings)
		}
		_ = sqlDB.Close()
	})
	db.Db = testDB
	statements, err := loadDirectoryUploadTestSchemaDDL()
	if err != nil {
		t.Fatalf("构建测试表模板失败: %v", err)
	}
	if err := db.Db.Transaction(func(tx *gorm.DB) error {
		for _, stmt := range statements {
			if err := tx.Exec(stmt).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	configsettings.SettingsGlobal = &models.Settings{
		SettingStrm: models.SettingStrm{
			VideoExtArr:       []string{".mkv", ".mp4"},
			MetaExtArr:        []string{".nfo"},
			MinVideoSizeBytes: 0,
		},
	}
	configsettings.PublishSettingsSnapshot(*configsettings.SettingsGlobal)
}

func setDirectoryUploadTestLogger(t *testing.T) *bytes.Buffer {
	t.Helper()
	oldLogger := helpers.AppLogger
	var logBuf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	t.Cleanup(func() {
		helpers.AppLogger = oldLogger
	})
	return &logBuf
}

type barrierRemoteClient struct {
	parentID string
	waitFor  int
	release  chan struct{}
	once     sync.Once

	mutex          sync.Mutex
	ensureDirCalls int
	findFileCalls  int
}

func newBarrierRemoteClient(parentID string, waitFor int) *barrierRemoteClient {
	return &barrierRemoteClient{
		parentID: parentID,
		waitFor:  waitFor,
		release:  make(chan struct{}),
	}
}

func (c *barrierRemoteClient) EnsureDir(ctx context.Context, _ *models.DirectoryUploadRule, _ string) (RemoteDirectory, error) {
	c.mutex.Lock()
	c.ensureDirCalls++
	if c.ensureDirCalls >= c.waitFor {
		c.once.Do(func() {
			close(c.release)
		})
	}
	c.mutex.Unlock()

	select {
	case <-c.release:
		return RemoteDirectory{ID: c.parentID, Path: "/remote/movie"}, nil
	case <-ctx.Done():
		return RemoteDirectory{}, ctx.Err()
	}
}

func (c *barrierRemoteClient) FindFile(context.Context, string, string) (*RemoteFile, error) {
	c.mutex.Lock()
	c.findFileCalls++
	c.mutex.Unlock()
	return nil, nil
}

func (c *barrierRemoteClient) DeleteFile(context.Context, string, string) error {
	return nil
}

func createDirectoryUploadRuleForTest(t *testing.T, monitorPath string) (*models.SyncPath, *models.DirectoryUploadRule) {
	t.Helper()
	syncPath := &models.SyncPath{
		SourceType:             models.SourceType115,
		AccountId:              1,
		BaseCid:                "root",
		LocalPath:              filepath.Join(t.TempDir(), "strm"),
		RemotePath:             "/remote",
		DirectoryUploadEnabled: true,
		SyncPathStrm: models.SyncPathStrm{
			VideoExtArr:       []string{".mkv", ".mp4"},
			MinVideoSizeBytes: 0,
		},
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}
	rule := &models.DirectoryUploadRule{
		SyncPathId:               models.UintPtr(syncPath.ID),
		AccountId:                1,
		SourceType:               models.SourceType115,
		Enabled:                  true,
		MonitorPath:              monitorPath,
		RemoteRootPath:           "/remote",
		RemoteRootId:             "remote-root",
		Recursive:                true,
		WatchMode:                models.DirectoryUploadWatchModeAuto,
		ProcessedCacheTTLSeconds: 600,
		StrmEnabled:              true,
		RefreshMediaServers:      true,
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatalf("创建目录监控规则失败: %v", err)
	}
	return syncPath, rule
}

func setSyncPathMetaExtForTest(t *testing.T, syncPathID uint, metaExt []string) {
	t.Helper()
	encoded := models.SettingStrm{MetaExtArr: metaExt}.EncodeArr()
	if encoded == nil {
		t.Fatal("编码测试元数据扩展名失败")
	}
	if err := db.Db.Model(&models.SyncPath{}).
		Where("id = ?", syncPathID).
		Update("meta_exts_json", encoded.MetaExt).Error; err != nil {
		t.Fatalf("更新同步目录元数据扩展名失败: %v", err)
	}
}

func TestScanRuleAddsRecursiveVideoFilesToStabilityQueue(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	nested := filepath.Join(monitorPath, "show", "Season 01")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("创建测试目录失败: %v", err)
	}
	writeFileWithMtime(t, filepath.Join(monitorPath, "movie.mkv"), []byte("movie"), time.Now())
	writeFileWithMtime(t, filepath.Join(nested, "episode.mp4"), []byte("episode"), time.Now())
	writeFileWithMtime(t, filepath.Join(nested, "ignore.tmp"), []byte("tmp"), time.Now())
	writeFileWithMtime(t, filepath.Join(nested, ".hidden.mkv"), []byte("hidden"), time.Now())

	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	service := NewService(ServiceOptions{})
	accepted, err := service.ScanRule(context.Background(), rule)
	if err != nil {
		t.Fatalf("扫描目录失败: %v", err)
	}
	if accepted != 2 {
		t.Fatalf("accepted=%d，期望 2 个视频文件进入稳定性队列", accepted)
	}

	got := service.PendingPaths(rule.ID)
	want := []string{
		filepath.Join(monitorPath, "movie.mkv"),
		filepath.Join(nested, "episode.mp4"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pending paths=%v，期望 %v", got, want)
	}
}

func TestDirectoryUploadDefaultIgnoresTemporaryFiles(t *testing.T) {
	tests := []struct {
		name        string
		fileRel     string
		isDir       bool
		wantPending bool
		wantIgnored bool
	}{
		{
			name:        "忽略 part 临时文件",
			fileRel:     "movie.mkv.part",
			wantIgnored: true,
		},
		{
			name:        "忽略 aria2 临时文件",
			fileRel:     "movie.mkv.aria2",
			wantIgnored: true,
		},
		{
			name:        "忽略 torrent 临时文件",
			fileRel:     "movie.mkv.torrent",
			wantIgnored: true,
		},
		{
			name:        "忽略 aria2 后缀目录",
			fileRel:     filepath.Join("scratch.aria2", "movie.mkv"),
			isDir:       true,
			wantIgnored: true,
		},
		{
			name:        "忽略隐藏文件",
			fileRel:     ".hidden.mkv",
			wantIgnored: true,
		},
		{
			name:        "忽略回收站目录",
			fileRel:     filepath.Join("@Recycle", "movie.mkv"),
			isDir:       true,
			wantIgnored: true,
		},
		{
			name:        "忽略井号回收站目录",
			fileRel:     filepath.Join("#recycle", "movie.mkv"),
			isDir:       true,
			wantIgnored: true,
		},
		{
			name:        "忽略 Trash 回收站目录",
			fileRel:     filepath.Join(".Trash", "movie.mkv"),
			isDir:       true,
			wantIgnored: true,
		},
		{
			name:        "忽略 Trashes 回收站目录",
			fileRel:     filepath.Join(".Trashes", "movie.mkv"),
			isDir:       true,
			wantIgnored: true,
		},
		{
			name:        "普通视频文件不忽略",
			fileRel:     "movie.mkv",
			wantPending: true,
		},
		{
			name:        "类似回收站名称的普通视频文件不忽略",
			fileRel:     "@Recycle.mkv",
			wantPending: true,
		},
		{
			name:    "nfo 元数据文件不默认忽略",
			fileRel: "movie.nfo",
		},
		{
			name:    "jpg 元数据文件不默认忽略",
			fileRel: "poster.jpg",
		},
		{
			name:    "png 元数据文件不默认忽略",
			fileRel: "poster.png",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name := filepath.Base(tt.fileRel)
			rel := filepath.ToSlash(tt.fileRel)
			if tt.isDir {
				name = strings.Split(rel, "/")[0]
				rel = name
			}
			if got := shouldIgnorePath(rel, name, tt.isDir, nil); got != tt.wantIgnored {
				t.Fatalf("shouldIgnorePath(%q, %q, %v)=%v，期望 %v", rel, name, tt.isDir, got, tt.wantIgnored)
			}

			setupDirectoryUploadServiceTestDB(t)
			monitorPath := t.TempDir()
			filePath := filepath.Join(monitorPath, tt.fileRel)
			if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
				t.Fatalf("创建测试目录失败: %v", err)
			}
			writeFileWithMtime(t, filePath, []byte("movie"), time.Now())
			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)

			service := NewService(ServiceOptions{})
			accepted, err := service.ScanRule(context.Background(), rule)
			if err != nil {
				t.Fatalf("扫描目录失败: %v", err)
			}

			wantAccepted := 0
			wantPending := []string{}
			if tt.wantPending {
				wantAccepted = 1
				wantPending = []string{filePath}
			}
			if accepted != wantAccepted {
				t.Fatalf("accepted=%d，期望 %d", accepted, wantAccepted)
			}
			if got := service.PendingPaths(rule.ID); !reflect.DeepEqual(got, wantPending) {
				t.Fatalf("pending paths=%v，期望 %v", got, wantPending)
			}
		})
	}
}

func TestScanSubtreeAddsNestedVideoFilesToStabilityQueue(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	newDir := filepath.Join(monitorPath, "Show")
	if err := os.MkdirAll(filepath.Join(newDir, "Season 01"), 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	episode := filepath.Join(newDir, "Season 01", "E01.mkv")
	writeFileWithMtime(t, episode, []byte("episode"), time.Unix(800, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	service := NewService(ServiceOptions{})

	accepted, err := service.ScanSubtree(context.Background(), rule, newDir)
	if err != nil {
		t.Fatalf("扫描子目录失败: %v", err)
	}
	if accepted != 1 {
		t.Fatalf("accepted = %d，期望 1", accepted)
	}
	got := service.PendingPaths(rule.ID)
	if !reflect.DeepEqual(got, []string{episode}) {
		t.Fatalf("pending paths=%v，期望 %v", got, []string{episode})
	}
}

func TestScanSubtreeSkipsNestedFilesWhenRecursiveDisabled(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	newDir := filepath.Join(monitorPath, "Show")
	nested := filepath.Join(newDir, "Season 01")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	episode := filepath.Join(nested, "E01.mkv")
	writeFileWithMtime(t, episode, []byte("episode"), time.Unix(810, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.Recursive = false
	service := NewService(ServiceOptions{})

	accepted, err := service.ScanSubtree(context.Background(), rule, newDir)
	if err != nil {
		t.Fatalf("扫描子目录失败: %v", err)
	}
	if accepted != 0 {
		t.Fatalf("accepted = %d，期望 0", accepted)
	}
	if got := service.PendingPaths(rule.ID); len(got) != 0 {
		t.Fatalf("pending paths=%v，期望空队列", got)
	}
}

func TestScanSubtreeSkipsIgnoredDirectory(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	newDir := filepath.Join(monitorPath, "Show")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	episode := filepath.Join(newDir, "E01.mkv")
	writeFileWithMtime(t, episode, []byte("episode"), time.Unix(820, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.IgnorePatternsStr = `["Show"]`
	service := NewService(ServiceOptions{})

	accepted, err := service.ScanSubtree(context.Background(), rule, newDir)
	if err != nil {
		t.Fatalf("扫描忽略目录失败: %v", err)
	}
	if accepted != 0 {
		t.Fatalf("accepted = %d，期望 0", accepted)
	}
	if got := service.PendingPaths(rule.ID); len(got) != 0 {
		t.Fatalf("pending paths=%v，期望空队列", got)
	}
}

func TestRuleWatcherSkipsNestedIgnoredDirectoryFromMonitorRoot(t *testing.T) {
	monitorPath := t.TempDir()
	rule := &models.DirectoryUploadRule{
		MonitorPath:       monitorPath,
		Recursive:         true,
		IgnorePatternsStr: `["Show/Skip"]`,
	}
	watcher := &fsNotifyRuleWatcher{rule: rule}
	ignorePatterns := parseIgnorePatterns(rule.IgnorePatternsStr)

	shouldWatch, err := watcher.shouldWatchDirectory(filepath.Join(monitorPath, "Show", "Skip"), ignorePatterns)
	if err != nil {
		t.Fatalf("判断忽略目录失败: %v", err)
	}
	if shouldWatch {
		t.Fatal("Show/Skip 按监控根目录命中忽略规则后不应加入 watcher")
	}

	shouldWatch, err = watcher.shouldWatchDirectory(filepath.Join(monitorPath, "Show", "Keep"), ignorePatterns)
	if err != nil {
		t.Fatalf("判断非忽略目录失败: %v", err)
	}
	if !shouldWatch {
		t.Fatal("Show/Keep 未命中忽略规则，应加入 watcher")
	}
}

func TestScanSubtreeReturnsZeroWhenDirectoryRemoved(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	newDir := filepath.Join(monitorPath, "Show")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	if err := os.RemoveAll(newDir); err != nil {
		t.Fatalf("删除测试目录失败: %v", err)
	}
	service := NewService(ServiceOptions{})

	accepted, err := service.ScanSubtree(context.Background(), rule, newDir)
	if err != nil {
		t.Fatalf("扫描已删除目录不应失败: %v", err)
	}
	if accepted != 0 {
		t.Fatalf("accepted = %d，期望 0", accepted)
	}
	if got := service.PendingPaths(rule.ID); len(got) != 0 {
		t.Fatalf("pending paths=%v，期望空队列", got)
	}
}

func TestScanSubtreeRejectsPathOutsideMonitorPath(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	outsideDir := t.TempDir()
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	service := NewService(ServiceOptions{})

	accepted, err := service.ScanSubtree(context.Background(), rule, outsideDir)
	if err == nil {
		t.Fatal("扫描监控目录外路径应失败")
	}
	if accepted != 0 {
		t.Fatalf("accepted = %d，期望 0", accepted)
	}
}

func TestScanSubtreeReturnsContextErrorWhenCanceled(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	newDir := filepath.Join(monitorPath, "Show")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	service := NewService(ServiceOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	accepted, err := service.ScanSubtree(ctx, rule, newDir)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v，期望 context.Canceled", err)
	}
	if accepted != 0 {
		t.Fatalf("accepted = %d，期望 0", accepted)
	}
}

func TestTrackCandidatePathSkipsNestedFileWhenRecursiveDisabled(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	nested := filepath.Join(monitorPath, "show")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("创建测试子目录失败: %v", err)
	}
	rootFile := filepath.Join(monitorPath, "movie.mkv")
	nestedFile := filepath.Join(nested, "episode.mkv")
	writeFileWithMtime(t, rootFile, []byte("movie"), time.Now())
	writeFileWithMtime(t, nestedFile, []byte("episode"), time.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.Recursive = false

	service := NewService(ServiceOptions{})
	tests := []struct {
		name         string
		path         string
		wantAccepted bool
	}{
		{
			name:         "根目录文件允许入队",
			path:         rootFile,
			wantAccepted: true,
		},
		{
			name:         "子目录文件不入队",
			path:         nestedFile,
			wantAccepted: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			accepted, err := service.trackCandidatePath(context.Background(), rule, tt.path)
			if err != nil {
				t.Fatalf("处理候选文件失败: %v", err)
			}
			if accepted != tt.wantAccepted {
				t.Fatalf("accepted=%v，期望 %v", accepted, tt.wantAccepted)
			}
		})
	}

	got := service.PendingPaths(rule.ID)
	want := []string{rootFile}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pending paths=%v，期望只包含根目录文件 %v", got, want)
	}
}

func TestTrackCandidatePathLogsAcceptedFile(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	logBuf := setDirectoryUploadTestLogger(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(900, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	service := NewService(ServiceOptions{})

	accepted, err := service.trackCandidatePath(context.Background(), rule, filePath)
	if err != nil {
		t.Fatalf("处理候选文件失败: %v", err)
	}
	if !accepted {
		t.Fatal("候选文件应进入稳定性队列")
	}

	logOutput := logBuf.String()
	for _, want := range []string{
		"[目录上传] 监控到候选文件",
		"rule_id=",
		"source=fsnotify",
		"path=" + filePath,
		"relative_path=movie.mkv",
		"size=5",
		"fingerprint=v1:",
	} {
		if !strings.Contains(logOutput, want) {
			t.Fatalf("日志缺少 %q，实际日志：%s", want, logOutput)
		}
	}
}

func TestHandleStableFileLogsCreatedUploadTask(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	logBuf := setDirectoryUploadTestLogger(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(910, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	service := NewService(ServiceOptions{
		RemoteClient: &fakeRemoteClient{parentID: "parent-1"},
	})

	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("处理稳定文件失败: %v", err)
	}

	logOutput := logBuf.String()
	for _, want := range []string{
		"[目录上传] 已创建上传任务",
		"rule_id=",
		"upload_task_id=",
		"path=" + filePath,
		"remote_path=/remote/movie.mkv",
		"remote_parent_id=parent-1",
		"size=5",
		"cleanup_status=none",
	} {
		if !strings.Contains(logOutput, want) {
			t.Fatalf("日志缺少 %q，实际日志：%s", want, logOutput)
		}
	}
}

func TestHandleStableFileLogsRemoteExistsStrmTask(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	logBuf := setDirectoryUploadTestLogger(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(920, 0))
	sha1, err := helpers.FileSHA1(filePath)
	if err != nil {
		t.Fatalf("计算测试文件 SHA1 失败: %v", err)
	}
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	service := NewService(ServiceOptions{
		RemoteClient: &fakeRemoteClient{
			parentID: "parent-1",
			files: map[string]*RemoteFile{
				"movie.mkv": {
					ID:       "remote-file-1",
					PickCode: "pick-1",
					SHA1:     sha1,
					Size:     5,
				},
			},
		},
	})

	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("处理远端已存在文件失败: %v", err)
	}

	logOutput := logBuf.String()
	for _, want := range []string{
		"[目录上传] 远端已存在同内容文件，已创建 STRM 后处理任务",
		"rule_id=",
		"upload_task_id=",
		"strm_generation_task_id=",
		"path=" + filePath,
		"remote_path=/remote/movie.mkv",
		"remote_file_id=remote-file-1",
	} {
		if !strings.Contains(logOutput, want) {
			t.Fatalf("日志缺少 %q，实际日志：%s", want, logOutput)
		}
	}
}

func TestTrackCandidatePathSkipsRecentlyQueuedSameFingerprint(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(120, 0)}
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)

	service := NewService(ServiceOptions{Now: clock.Now})
	accepted, err := service.trackCandidatePath(context.Background(), rule, filePath)
	if err != nil {
		t.Fatalf("首次处理候选文件失败: %v", err)
	}
	if !accepted {
		t.Fatal("首次处理候选文件应入队")
	}

	accepted, err = service.trackCandidatePath(context.Background(), rule, filePath)
	if err != nil {
		t.Fatalf("重复处理候选文件失败: %v", err)
	}
	if accepted {
		t.Fatal("相同 source fingerprint 的重复候选文件不应再次入队")
	}

	got := service.PendingPaths(rule.ID)
	want := []string{filePath}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pending paths=%v，期望只保留首次入队文件 %v", got, want)
	}

	clock.Add(time.Duration(rule.ProcessedCacheTTLSeconds+1) * time.Second)
	accepted, err = service.trackCandidatePath(context.Background(), rule, filePath)
	if err != nil {
		t.Fatalf("recently queued TTL 过期后处理候选文件失败: %v", err)
	}
	if !accepted {
		t.Fatal("recently queued TTL 过期后的同 fingerprint 候选文件应重新入队")
	}

	clock.Add(time.Second)
	writeFileWithMtime(t, filePath, []byte("movie changed"), clock.Now())
	accepted, err = service.trackCandidatePath(context.Background(), rule, filePath)
	if err != nil {
		t.Fatalf("fingerprint 变化后处理候选文件失败: %v", err)
	}
	if !accepted {
		t.Fatal("source fingerprint 变化后的候选文件应重新入队")
	}

	var processedTotal int64
	if err := db.Db.Model(&models.DirectoryUploadProcessedFile{}).Count(&processedTotal).Error; err != nil {
		t.Fatalf("统计 processed 记录失败: %v", err)
	}
	if processedTotal != 0 {
		t.Fatalf("最近入队去重不应写 processed 记录，实际 %d 条", processedTotal)
	}
}

func TestTrackCandidatePathCleansExpiredRecentlyQueuedOnNewFingerprint(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(130, 0)}
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.ProcessedCacheTTLSeconds = 1

	service := NewService(ServiceOptions{Now: clock.Now})
	accepted, err := service.trackCandidatePath(context.Background(), rule, filePath)
	if err != nil {
		t.Fatalf("首次处理候选文件失败: %v", err)
	}
	if !accepted {
		t.Fatal("首次处理候选文件应入队")
	}
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("读取测试文件失败: %v", err)
	}
	oldFingerprint := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	oldKey := processedKey(rule.ID, "movie.mkv", oldFingerprint)
	if _, ok := service.recentlyQueued[oldKey]; !ok {
		t.Fatal("首次入队后应记录 recently queued key")
	}

	clock.Add(2 * time.Second)
	writeFileWithMtime(t, filePath, []byte("movie changed"), clock.Now())
	accepted, err = service.trackCandidatePath(context.Background(), rule, filePath)
	if err != nil {
		t.Fatalf("fingerprint 变化后处理候选文件失败: %v", err)
	}
	if !accepted {
		t.Fatal("过期后 fingerprint 变化的候选文件应重新入队")
	}
	if _, ok := service.recentlyQueued[oldKey]; ok {
		t.Fatal("新 mark 路径应机会性清理过期 recently queued key")
	}
	if len(service.recentlyQueued) != 1 {
		t.Fatalf("recently queued key 数量 = %d，期望只保留新 fingerprint key", len(service.recentlyQueued))
	}
}

func TestCleanupProcessedOnceRemovesExpiredMemoryCaches(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(140, 0)}
	service := NewService(ServiceOptions{Now: clock.Now})
	expiredAt := clock.Now().Add(-time.Second)
	futureAt := clock.Now().Add(time.Minute)
	service.processed = map[string]processedFile{
		"processed-expired": {expiresAt: expiredAt},
		"processed-future":  {expiresAt: futureAt},
		"processed-zero":    {},
	}
	service.recentlyQueued = map[string]processedFile{
		"queued-expired": {expiresAt: expiredAt},
		"queued-future":  {expiresAt: futureAt},
		"queued-zero":    {},
	}

	service.cleanupProcessedOnce()

	if _, ok := service.processed["processed-expired"]; ok {
		t.Fatal("cleanupProcessedOnce 应删除过期 processed 内存缓存")
	}
	if _, ok := service.recentlyQueued["queued-expired"]; ok {
		t.Fatal("cleanupProcessedOnce 应删除过期 recently queued 内存缓存")
	}
	if _, ok := service.processed["processed-future"]; !ok {
		t.Fatal("cleanupProcessedOnce 不应删除未过期 processed 内存缓存")
	}
	if _, ok := service.processed["processed-zero"]; !ok {
		t.Fatal("cleanupProcessedOnce 不应删除无过期时间的 processed 内存缓存")
	}
	if _, ok := service.recentlyQueued["queued-future"]; !ok {
		t.Fatal("cleanupProcessedOnce 不应删除未过期 recently queued 内存缓存")
	}
	if _, ok := service.recentlyQueued["queued-zero"]; !ok {
		t.Fatal("cleanupProcessedOnce 不应删除无过期时间的 recently queued 内存缓存")
	}
}

func TestScanRuleUsesUploadMetadataSwitchForMetadataFiles(t *testing.T) {
	tests := []struct {
		name           string
		uploadMetadata bool
		customMetaExt  []string
		files          []string
		wantAccepted   int
		wantPending    []string
	}{
		{
			name:           "关闭上传元数据时只加入视频",
			uploadMetadata: false,
			files:          []string{"movie.mkv", "movie.nfo"},
			wantAccepted:   1,
			wantPending:    []string{"movie.mkv"},
		},
		{
			name:           "开启上传元数据时使用全局元数据扩展名",
			uploadMetadata: true,
			files:          []string{"movie.mkv", "movie.nfo"},
			wantAccepted:   2,
			wantPending:    []string{"movie.mkv", "movie.nfo"},
		},
		{
			name:           "开启上传元数据时自定义元数据扩展名优先",
			uploadMetadata: true,
			customMetaExt:  []string{".poster"},
			files:          []string{"movie.mkv", "movie.nfo", "movie.poster"},
			wantAccepted:   2,
			wantPending:    []string{"movie.mkv", "movie.poster"},
		},
		{
			name:           "开启上传元数据时允许图片元数据扩展名",
			uploadMetadata: true,
			customMetaExt:  []string{".jpg", ".png"},
			files:          []string{"movie.mkv", "movie.nfo", "poster.jpg", "poster.png"},
			wantAccepted:   3,
			wantPending:    []string{"movie.mkv", "poster.jpg", "poster.png"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			monitorPath := t.TempDir()
			for _, name := range tt.files {
				writeFileWithMtime(t, filepath.Join(monitorPath, name), []byte(name), time.Now())
			}
			syncPath, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			rule.UploadMetadata = tt.uploadMetadata
			if len(tt.customMetaExt) > 0 {
				setSyncPathMetaExtForTest(t, syncPath.ID, tt.customMetaExt)
			}

			service := NewService(ServiceOptions{})
			accepted, err := service.ScanRule(context.Background(), rule)
			if err != nil {
				t.Fatalf("扫描目录失败: %v", err)
			}
			if accepted != tt.wantAccepted {
				t.Fatalf("accepted=%d，期望 %d", accepted, tt.wantAccepted)
			}

			want := make([]string, 0, len(tt.wantPending))
			for _, name := range tt.wantPending {
				want = append(want, filepath.Join(monitorPath, name))
			}
			if got := service.PendingPaths(rule.ID); !reflect.DeepEqual(got, want) {
				t.Fatalf("pending paths=%v，期望 %v", got, want)
			}
		})
	}
}

func TestHandleStableFileUsesUploadMetadataSwitchForMetadataFiles(t *testing.T) {
	tests := []struct {
		name           string
		uploadMetadata bool
		wantTasks      int64
	}{
		{name: "关闭上传元数据时跳过元数据文件", uploadMetadata: false, wantTasks: 0},
		{name: "开启上传元数据时创建元数据上传任务", uploadMetadata: true, wantTasks: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			monitorPath := t.TempDir()
			filePath := filepath.Join(monitorPath, "movie.nfo")
			writeFileWithMtime(t, filePath, []byte("metadata"), time.Unix(125, 0))
			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			rule.UploadMetadata = tt.uploadMetadata
			service := NewService(ServiceOptions{})
			service.SetRemoteClient(&fakeRemoteClient{parentID: "remote-root"})

			if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
				t.Fatalf("处理稳定元数据文件失败: %v", err)
			}
			var total int64
			if err := db.Db.Model(&models.DbUploadTask{}).Count(&total).Error; err != nil {
				t.Fatalf("统计上传任务失败: %v", err)
			}
			if total != tt.wantTasks {
				t.Fatalf("上传任务数量 = %d，期望 %d", total, tt.wantTasks)
			}
		})
	}
}

func TestScanRuleStableFilesCreateUploadTasks(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(150, 0)}
	monitorPath := t.TempDir()
	nested := filepath.Join(monitorPath, "show", "Season 01")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("创建测试目录失败: %v", err)
	}
	writeFileWithMtime(t, filepath.Join(monitorPath, "movie.mkv"), []byte("movie"), clock.Now())
	writeFileWithMtime(t, filepath.Join(nested, "episode.mp4"), []byte("episode"), clock.Now())
	writeFileWithMtime(t, filepath.Join(nested, "ignore.tmp"), []byte("tmp"), clock.Now())

	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	service := NewService(ServiceOptions{Now: clock.Now})
	service.SetRemoteClient(&fakeRemoteClient{parentID: "remote-root"})
	if accepted, err := service.ScanRule(context.Background(), rule); err != nil || accepted != 2 {
		t.Fatalf("扫描目录 accepted=%d err=%v，期望 2 个候选视频", accepted, err)
	}
	if ready, err := service.CheckStableFiles(rule); err != nil || len(ready) != 0 {
		t.Fatalf("首次稳定性检查 ready=%v err=%v，期望未就绪", ready, err)
	}
	clock.Add(15 * time.Second)
	for i := 1; i < 3; i++ {
		ready, err := service.CheckStableFiles(rule)
		if err != nil {
			t.Fatalf("第 %d 次稳定性检查失败: %v", i, err)
		}
		if len(ready) != 0 {
			t.Fatalf("第 %d 次稳定性检查 ready=%v，期望未就绪", i, ready)
		}
	}
	ready, err := service.CheckStableFiles(rule)
	if err != nil {
		t.Fatalf("第三次稳定性检查失败: %v", err)
	}
	if len(ready) != 2 {
		t.Fatalf("稳定文件数量 = %d，期望 2: %+v", len(ready), ready)
	}
	for _, file := range ready {
		if err := service.HandleStableFile(context.Background(), rule, file.Path); err != nil {
			t.Fatalf("创建上传任务失败: %v", err)
		}
	}

	var tasks []models.DbUploadTask
	if err := db.Db.Order("id ASC").Find(&tasks).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if len(tasks) != 2 {
		t.Fatalf("上传任务数量 = %d，期望 2", len(tasks))
	}
	for _, task := range tasks {
		if task.Source != models.UploadSourceDirectoryMonitor || task.Status != models.UploadStatusPending {
			t.Fatalf("上传任务 = %+v，期望目录监控 pending 任务", task)
		}
		info, err := os.Stat(task.LocalFullPath)
		if err != nil {
			t.Fatalf("读取任务源文件失败: %v", err)
		}
		if task.FileSize != info.Size() {
			t.Fatalf("file_size = %d，期望 %d", task.FileSize, info.Size())
		}
		if task.LocalMtimeNs != info.ModTime().UnixNano() {
			t.Fatalf("local_mtime_ns = %d，期望 %d", task.LocalMtimeNs, info.ModTime().UnixNano())
		}
		expectedFingerprint := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
		if task.SourceFingerprint != expectedFingerprint {
			t.Fatalf("source_fingerprint = %q，期望 %q", task.SourceFingerprint, expectedFingerprint)
		}
	}
}

func TestProcessStableFilesRequeuesFileWhenCreatingUploadTaskFails(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(200, 0)}
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	service := NewService(ServiceOptions{Now: clock.Now})
	service.SetRemoteClient(&fakeRemoteClient{
		parentID:     "remote-root",
		ensureDirErr: errors.New("temporary remote error"),
	})

	if accepted, err := service.ScanRule(context.Background(), rule); err != nil || accepted != 1 {
		t.Fatalf("扫描目录 accepted=%d err=%v，期望 1 个候选视频", accepted, err)
	}
	if ready, err := service.CheckStableFiles(rule); err != nil || len(ready) != 0 {
		t.Fatalf("首次稳定性检查 ready=%v err=%v，期望未就绪", ready, err)
	}
	clock.Add(15 * time.Second)
	for i := 1; i < 3; i++ {
		ready, err := service.CheckStableFiles(rule)
		if err != nil {
			t.Fatalf("第 %d 次稳定性检查失败: %v", i, err)
		}
		if len(ready) != 0 {
			t.Fatalf("第 %d 次稳定性检查 ready=%v，期望未就绪", i, ready)
		}
	}

	service.processStableFiles(context.Background(), rule)

	got := service.PendingPaths(rule.ID)
	want := []string{filePath}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pending paths=%v，期望失败后重新加入稳定性队列 %v", got, want)
	}
	var total int64
	if err := db.Db.Model(&models.DbUploadTask{}).Count(&total).Error; err != nil {
		t.Fatalf("统计上传任务失败: %v", err)
	}
	if total != 0 {
		t.Fatalf("上传任务数量 = %d，期望创建任务失败时不落库", total)
	}
}

func TestProcessStableFilesDoesNotRequeueRemoteConflict(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(250, 0)}
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.OverwriteMode = models.DirectoryUploadOverwriteFailConflict
	service := NewService(ServiceOptions{Now: clock.Now})
	service.SetRemoteClient(&fakeRemoteClient{
		parentID: "remote-root",
		files: map[string]*RemoteFile{
			"movie.mkv": {ID: "remote-file", PickCode: "pick-code", SHA1: "different", Size: 999},
		},
	})

	if accepted, err := service.ScanRule(context.Background(), rule); err != nil || accepted != 1 {
		t.Fatalf("扫描目录 accepted=%d err=%v，期望 1 个候选视频", accepted, err)
	}
	if ready, err := service.CheckStableFiles(rule); err != nil || len(ready) != 0 {
		t.Fatalf("首次稳定性检查 ready=%v err=%v，期望未就绪", ready, err)
	}
	clock.Add(15 * time.Second)
	for i := 1; i < 3; i++ {
		ready, err := service.CheckStableFiles(rule)
		if err != nil {
			t.Fatalf("第 %d 次稳定性检查失败: %v", i, err)
		}
		if len(ready) != 0 {
			t.Fatalf("第 %d 次稳定性检查 ready=%v，期望未就绪", i, ready)
		}
	}

	service.processStableFiles(context.Background(), rule)

	if got := service.PendingPaths(rule.ID); len(got) != 0 {
		t.Fatalf("pending paths=%v，远端冲突属于确定性失败，不应重新加入稳定性队列", got)
	}
	var total int64
	if err := db.Db.Model(&models.DbUploadTask{}).Count(&total).Error; err != nil {
		t.Fatalf("统计上传任务失败: %v", err)
	}
	if total != 0 {
		t.Fatalf("上传任务数量 = %d，期望远端冲突不创建上传任务", total)
	}
}

func TestServiceDedupesProcessedFileUntilTTLExpires(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(300, 0)}
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.ProcessedCacheTTLSeconds = 10

	service := NewService(ServiceOptions{Now: clock.Now})
	service.SetRemoteClient(&fakeRemoteClient{parentID: "remote-root"})
	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("首次处理稳定文件失败: %v", err)
	}
	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("TTL 内重复处理稳定文件失败: %v", err)
	}
	var total int64
	db.Db.Model(&models.DbUploadTask{}).Count(&total)
	if total != 1 {
		t.Fatalf("TTL 内重复处理创建了 %d 条任务，期望 1", total)
	}
	if err := db.Db.Model(&models.DbUploadTask{}).Where("local_full_path = ?", filePath).Update("status", models.UploadStatusCompleted).Error; err != nil {
		t.Fatalf("标记已有上传任务完成失败: %v", err)
	}

	clock.Add(11 * time.Second)
	writeFileWithMtime(t, filePath, []byte("movie changed"), clock.Now())
	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("TTL 过期且签名变化后处理失败: %v", err)
	}
	db.Db.Model(&models.DbUploadTask{}).Count(&total)
	if total != 2 {
		t.Fatalf("TTL 过期且签名变化后任务数 = %d，期望 2", total)
	}
}

func TestHandleStableFileSkipsProcessedRetainedSourceAfterServiceRestart(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(320, 0)}
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)

	firstService := NewService(ServiceOptions{Now: clock.Now})
	firstRemote := &fakeRemoteClient{parentID: "remote-root"}
	firstService.SetRemoteClient(firstRemote)
	if err := firstService.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("首次处理稳定文件失败: %v", err)
	}
	var task models.DbUploadTask
	if err := db.Db.Where("local_full_path = ?", filePath).First(&task).Error; err != nil {
		t.Fatalf("读取首次上传任务失败: %v", err)
	}
	if err := db.Db.Model(&models.DbUploadTask{}).
		Where("id = ?", task.ID).
		Update("status", models.UploadStatusCompleted).Error; err != nil {
		t.Fatalf("标记首次上传任务完成失败: %v", err)
	}
	if err := models.MarkDirectoryUploadProcessedUploaded(task.ID, models.DirectoryUploadProcessedResultUploaded); err != nil {
		t.Fatalf("标记 processed 上传完成失败: %v", err)
	}

	clock.Add(time.Hour)
	restartedService := NewService(ServiceOptions{Now: clock.Now})
	restartedRemote := &fakeRemoteClient{parentID: "remote-root"}
	restartedService.SetRemoteClient(restartedRemote)
	if err := restartedService.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("服务重启后处理已完成源文件失败: %v", err)
	}

	var total int64
	if err := db.Db.Model(&models.DbUploadTask{}).
		Where("source = ? AND local_full_path = ?", models.UploadSourceDirectoryMonitor, filePath).
		Count(&total).Error; err != nil {
		t.Fatalf("统计上传任务失败: %v", err)
	}
	if total != 1 {
		t.Fatalf("上传任务数量 = %d，期望服务重启后保留源文件不重复入队", total)
	}
	if restartedRemote.findFileCalls != 0 || restartedRemote.ensureDirCalls != 0 {
		t.Fatalf("远端调用 ensure=%d find=%d，期望命中 processed 表后不访问远端", restartedRemote.ensureDirCalls, restartedRemote.findFileCalls)
	}

	scopeHash := models.BuildDirectoryUploadScopeHash(rule)
	sourceKey := models.BuildDirectoryUploadSourceKey(scopeHash, "movie.mkv")
	processed, err := models.FindDirectoryUploadProcessedBySourceKey(sourceKey)
	if err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if processed.LastSeenAt != clock.Now().UTC().UnixMilli() {
		t.Fatalf("last_seen_at = %d，期望服务重启后跳过时更新为 %d", processed.LastSeenAt, clock.Now().UTC().UnixMilli())
	}
}

func TestHandleStableFileProcessesAgainWhenSourceFingerprintChanges(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(330, 0)}
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)

	firstService := NewService(ServiceOptions{Now: clock.Now})
	firstService.SetRemoteClient(&fakeRemoteClient{parentID: "remote-root"})
	if err := firstService.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("首次处理稳定文件失败: %v", err)
	}
	var firstTask models.DbUploadTask
	if err := db.Db.Where("local_full_path = ?", filePath).First(&firstTask).Error; err != nil {
		t.Fatalf("读取首次上传任务失败: %v", err)
	}
	if err := db.Db.Model(&models.DbUploadTask{}).
		Where("id = ?", firstTask.ID).
		Update("status", models.UploadStatusCompleted).Error; err != nil {
		t.Fatalf("标记首次上传任务完成失败: %v", err)
	}
	if err := models.MarkDirectoryUploadProcessedUploaded(firstTask.ID, models.DirectoryUploadProcessedResultUploaded); err != nil {
		t.Fatalf("标记 processed 上传完成失败: %v", err)
	}

	clock.Add(time.Hour)
	writeFileWithMtime(t, filePath, []byte("movie changed"), clock.Now())
	restartedService := NewService(ServiceOptions{Now: clock.Now})
	restartedService.SetRemoteClient(&fakeRemoteClient{parentID: "remote-root"})
	if err := restartedService.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("源文件 fingerprint 变化后处理失败: %v", err)
	}

	var tasks []models.DbUploadTask
	if err := db.Db.Where("source = ? AND local_full_path = ?", models.UploadSourceDirectoryMonitor, filePath).
		Order("id ASC").
		Find(&tasks).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if len(tasks) != 2 {
		t.Fatalf("上传任务数量 = %d，期望 fingerprint 变化后重新创建任务", len(tasks))
	}
	if tasks[0].SourceFingerprint == tasks[1].SourceFingerprint {
		t.Fatalf("两次任务 source_fingerprint 相同：%q，期望文件变化后不同", tasks[0].SourceFingerprint)
	}

	scopeHash := models.BuildDirectoryUploadScopeHash(rule)
	sourceKey := models.BuildDirectoryUploadSourceKey(scopeHash, "movie.mkv")
	processed, err := models.FindDirectoryUploadProcessedBySourceKey(sourceKey)
	if err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if processed.UploadTaskId != tasks[1].ID ||
		processed.Result != models.DirectoryUploadProcessedResultQueued ||
		processed.SourceFingerprint != tasks[1].SourceFingerprint {
		t.Fatalf("processed 记录 = %+v，期望更新为第二次 queued 任务", processed)
	}
}

func TestHandleStableFileRetriesStrmEnqueueWithoutNewUpload(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(331, 0)}
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("读取测试文件失败: %v", err)
	}
	fingerprint := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	task := &models.DbUploadTask{
		Source:            models.UploadSourceDirectoryMonitor,
		AccountId:         rule.AccountId,
		SyncPathId:        rule.SyncPathIDValue(),
		SourceType:        models.SourceType115,
		LocalFullPath:     filePath,
		RelativePath:      "movie.mkv",
		SourceFingerprint: fingerprint,
		RemoteFullPath:    "/remote/movie.mkv",
		RemotePathId:      "remote-root",
		FileName:          "movie.mkv",
		Status:            models.UploadStatusCompleted,
		FileSize:          info.Size(),
		LocalMtimeNs:      info.ModTime().UnixNano(),
		UploadResult:      models.UploadResultMultipartUploaded,
		RemoteFileId:      "remote-file",
		RemotePickCode:    "pick-code",
	}
	if err := db.Db.Create(task).Error; err != nil {
		t.Fatalf("创建上传任务失败: %v", err)
	}
	scopeHash := models.BuildDirectoryUploadScopeHash(rule)
	sourceKey := models.BuildDirectoryUploadSourceKey(scopeHash, "movie.mkv")
	if err := db.Db.Create(&models.DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        rule.SyncPathIDValue(),
		AccountId:         rule.AccountId,
		ScopeHash:         scopeHash,
		SourceKey:         sourceKey,
		RelativePath:      "movie.mkv",
		LocalFullPath:     filePath,
		SourceFingerprint: fingerprint,
		FileSize:          info.Size(),
		LocalMtimeNs:      info.ModTime().UnixNano(),
		Result:            models.DirectoryUploadProcessedResultStrmEnqueueFailed,
		UploadTaskId:      task.ID,
		ProcessedAt:       clock.Now().UTC().UnixMilli(),
		LastSeenAt:        clock.Now().UTC().UnixMilli(),
	}).Error; err != nil {
		t.Fatalf("创建 STRM 入队失败记录失败: %v", err)
	}
	remote := &fakeRemoteClient{parentID: "remote-root"}
	service := NewService(ServiceOptions{Now: clock.Now})
	service.SetRemoteClient(remote)

	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("重试 STRM 入队失败: %v", err)
	}

	var tasks []models.DbUploadTask
	if err := db.Db.Where("source = ? AND local_full_path = ?", models.UploadSourceDirectoryMonitor, filePath).
		Find(&tasks).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("上传任务数量 = %d，期望只重试 STRM 不重新上传", len(tasks))
	}
	var processed models.DirectoryUploadProcessedFile
	if err := db.Db.Where("source_key = ?", sourceKey).First(&processed).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if processed.Result != models.DirectoryUploadProcessedResultUploaded {
		t.Fatalf("processed result = %s，期望 STRM 入队成功后 uploaded", processed.Result)
	}
	var strmTask models.StrmGenerationTask
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&strmTask).Error; err != nil {
		t.Fatalf("读取 STRM 任务失败: %v", err)
	}
	if strmTask.FileId != "remote-file" || strmTask.PickCode != "pick-code" {
		t.Fatalf("STRM 任务 = %+v，期望复用已上传任务远端信息", strmTask)
	}
	if remote.ensureDirCalls != 0 || remote.findFileCalls != 0 {
		t.Fatalf("远端调用 ensure=%d find=%d，期望 STRM 补偿不访问上传远端检查", remote.ensureDirCalls, remote.findFileCalls)
	}
}

func TestHandleStableFileReprocessesAwaitingStrmWhenUploadTaskMissing(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(331, 0)}
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("读取测试文件失败: %v", err)
	}
	fingerprint := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	scopeHash := models.BuildDirectoryUploadScopeHash(rule)
	sourceKey := models.BuildDirectoryUploadSourceKey(scopeHash, "movie.mkv")
	if err := db.Db.Create(&models.DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        rule.SyncPathIDValue(),
		AccountId:         rule.AccountId,
		ScopeHash:         scopeHash,
		SourceKey:         sourceKey,
		RelativePath:      "movie.mkv",
		LocalFullPath:     filePath,
		SourceFingerprint: fingerprint,
		FileSize:          info.Size(),
		LocalMtimeNs:      info.ModTime().UnixNano(),
		Result:            models.DirectoryUploadProcessedResultStrmEnqueueFailed,
		UploadTaskId:      99,
		ProcessedAt:       clock.Now().UTC().UnixMilli(),
		LastSeenAt:        clock.Now().UTC().UnixMilli(),
	}).Error; err != nil {
		t.Fatalf("创建 stale STRM 入队失败记录失败: %v", err)
	}
	sha1, err := helpers.FileSHA1(filePath)
	if err != nil {
		t.Fatalf("计算测试文件 SHA1 失败: %v", err)
	}
	remote := &fakeRemoteClient{
		parentID: "remote-root",
		files: map[string]*RemoteFile{
			"movie.mkv": {
				ID:       "remote-file",
				PickCode: "pick-code",
				SHA1:     sha1,
				Size:     info.Size(),
			},
		},
	}
	service := NewService(ServiceOptions{Now: clock.Now})
	service.SetRemoteClient(remote)

	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("处理 stale STRM 等待记录失败: %v", err)
	}

	var tasks []models.DbUploadTask
	if err := db.Db.Where("source = ? AND local_full_path = ?", models.UploadSourceDirectoryMonitor, filePath).
		Find(&tasks).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("上传任务数量 = %d，期望重新创建 1 个远端已存在任务", len(tasks))
	}
	task := tasks[0]
	if task.Status != models.UploadStatusCompleted ||
		task.UploadResult != models.UploadResultRemoteExists ||
		task.RemoteFileId != "remote-file" ||
		task.RemotePickCode != "pick-code" {
		t.Fatalf("上传任务 = %+v，期望远端已存在完成任务", task)
	}
	var processed models.DirectoryUploadProcessedFile
	if err := db.Db.Where("source_key = ?", sourceKey).First(&processed).Error; err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if processed.Result != models.DirectoryUploadProcessedResultRemoteExists ||
		processed.UploadTaskId != task.ID {
		t.Fatalf("processed 记录 = %+v，期望指向新远端已存在任务", processed)
	}
	var strmTask models.StrmGenerationTask
	if err := db.Db.Where("upload_task_id = ?", task.ID).First(&strmTask).Error; err != nil {
		t.Fatalf("读取 STRM 任务失败: %v", err)
	}
	if strmTask.FileId != "remote-file" || strmTask.PickCode != "pick-code" {
		t.Fatalf("STRM 任务 = %+v，期望使用远端已存在文件信息", strmTask)
	}
}

func TestHandleStableFileScopeChangeUsesRelativeMemoryCacheUntilForce(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(332, 0)}
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.RemoteRootPath = "/remote/old"
	if err := db.Db.Model(rule).Update("remote_root_path", rule.RemoteRootPath).Error; err != nil {
		t.Fatalf("更新旧远端根目录失败: %v", err)
	}

	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("读取测试文件失败: %v", err)
	}
	oldScopeHash := models.BuildDirectoryUploadScopeHash(rule)
	oldSourceKey := models.BuildDirectoryUploadSourceKey(oldScopeHash, "movie.mkv")
	fingerprint := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	if err := db.Db.Create(&models.DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        rule.SyncPathIDValue(),
		AccountId:         rule.AccountId,
		ScopeHash:         oldScopeHash,
		SourceKey:         oldSourceKey,
		RelativePath:      "movie.mkv",
		LocalFullPath:     filePath,
		SourceFingerprint: fingerprint,
		FileSize:          info.Size(),
		LocalMtimeNs:      info.ModTime().UnixNano(),
		Result:            models.DirectoryUploadProcessedResultUploaded,
		ProcessedAt:       clock.Now().UTC().UnixMilli(),
		LastSeenAt:        clock.Now().UTC().UnixMilli(),
	}).Error; err != nil {
		t.Fatalf("创建旧范围 processed 记录失败: %v", err)
	}

	service := NewService(ServiceOptions{Now: clock.Now})
	remote := &fakeRemoteClient{parentID: "remote-root"}
	service.SetRemoteClient(remote)
	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("旧范围终态缓存预热失败: %v", err)
	}
	if remote.ensureDirCalls != 0 || remote.findFileCalls != 0 {
		t.Fatalf("旧范围命中 processed 后不应访问远端，ensure=%d find=%d", remote.ensureDirCalls, remote.findFileCalls)
	}

	rule.RemoteRootPath = "/remote/new"
	if err := db.Db.Model(rule).Update("remote_root_path", rule.RemoteRootPath).Error; err != nil {
		t.Fatalf("更新新远端根目录失败: %v", err)
	}
	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("范围变更后处理稳定文件失败: %v", err)
	}
	if remote.ensureDirCalls != 0 || remote.findFileCalls != 0 {
		t.Fatalf("范围变更后普通处理应命中 relative memory cache，ensure=%d find=%d", remote.ensureDirCalls, remote.findFileCalls)
	}

	if err := service.handleStableFile(context.Background(), rule, filePath, HandleStableFileOptions{Force: true}); err != nil {
		t.Fatalf("强制重扫范围变更后的稳定文件失败: %v", err)
	}

	var task models.DbUploadTask
	if err := db.Db.Where("source = ? AND local_full_path = ?", models.UploadSourceDirectoryMonitor, filePath).First(&task).Error; err != nil {
		t.Fatalf("强制重扫范围变更后应创建新上传任务: %v", err)
	}
	if task.RemoteFullPath != "/remote/new/movie.mkv" {
		t.Fatalf("新上传任务 remote_full_path = %q，期望使用新远端范围", task.RemoteFullPath)
	}
	newScopeHash := models.BuildDirectoryUploadScopeHash(rule)
	newSourceKey := models.BuildDirectoryUploadSourceKey(newScopeHash, "movie.mkv")
	processed, err := models.FindDirectoryUploadProcessedBySourceKey(newSourceKey)
	if err != nil {
		t.Fatalf("读取新范围 processed 记录失败: %v", err)
	}
	if processed.Result != models.DirectoryUploadProcessedResultQueued || processed.UploadTaskId != task.ID {
		t.Fatalf("新范围 processed 记录 = %+v，期望关联新 queued 任务 %+v", processed, task)
	}
}

func TestHandleStableFileQueuedAllowsRetryWhenTaskInactiveWithinTTL(t *testing.T) {
	tests := []struct {
		name       string
		status     models.UploadStatus
		deleteTask bool
	}{
		{name: "关联任务失败", status: models.UploadStatusFailed},
		{name: "关联任务已取消", status: models.UploadStatusCancelled},
		{name: "关联任务已完成", status: models.UploadStatusCompleted},
		{name: "关联任务不存在", status: models.UploadStatusFailed, deleteTask: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			clock := &fakeClock{now: time.Unix(335, 0)}
			monitorPath := t.TempDir()
			filePath := filepath.Join(monitorPath, "movie.mkv")
			writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			rule.ProcessedCacheTTLSeconds = 600

			service := NewService(ServiceOptions{Now: clock.Now})
			service.SetRemoteClient(&fakeRemoteClient{parentID: "remote-root"})
			if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
				t.Fatalf("首次处理稳定文件失败: %v", err)
			}
			var firstTask models.DbUploadTask
			if err := db.Db.Where("local_full_path = ?", filePath).First(&firstTask).Error; err != nil {
				t.Fatalf("读取首次上传任务失败: %v", err)
			}
			if tt.deleteTask {
				if err := db.Db.Delete(&firstTask).Error; err != nil {
					t.Fatalf("删除首次上传任务失败: %v", err)
				}
			} else if err := db.Db.Model(&models.DbUploadTask{}).
				Where("id = ?", firstTask.ID).
				Update("status", tt.status).Error; err != nil {
				t.Fatalf("更新首次上传任务状态失败: %v", err)
			}

			if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
				t.Fatalf("TTL 内处理非活跃 queued 源文件失败: %v", err)
			}

			var latestTask models.DbUploadTask
			if err := db.Db.Where("source = ? AND local_full_path = ?", models.UploadSourceDirectoryMonitor, filePath).
				Order("id DESC").
				First(&latestTask).Error; err != nil {
				t.Fatalf("读取重新创建的上传任务失败: %v", err)
			}
			if latestTask.ID == firstTask.ID {
				t.Fatalf("最新上传任务 ID = %d，期望 TTL 内非活跃 queued 允许重新创建任务", latestTask.ID)
			}

			scopeHash := models.BuildDirectoryUploadScopeHash(rule)
			sourceKey := models.BuildDirectoryUploadSourceKey(scopeHash, "movie.mkv")
			processed, err := models.FindDirectoryUploadProcessedBySourceKey(sourceKey)
			if err != nil {
				t.Fatalf("读取 processed 记录失败: %v", err)
			}
			if processed.Result != models.DirectoryUploadProcessedResultQueued ||
				processed.UploadTaskId != latestTask.ID ||
				processed.SourceFingerprint != latestTask.SourceFingerprint {
				t.Fatalf("processed 记录 = %+v，期望关联重新创建的 queued 任务 %+v", processed, latestTask)
			}
			if tt.status == models.UploadStatusFailed && !tt.deleteTask {
				var oldTask models.DbUploadTask
				if err := db.Db.First(&oldTask, firstTask.ID).Error; err != nil {
					t.Fatalf("读取旧失败上传任务失败: %v", err)
				}
				if oldTask.Status != models.UploadStatusCancelled || oldTask.Error == "" {
					t.Fatalf("旧失败上传任务 = %+v，期望重新 claim 后取消并记录原因", oldTask)
				}
			}
		})
	}
}

func TestHandleStableFileConcurrentSameSourceCreatesOneTask(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(340, 0)}
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)

	const workers = 8
	remote := newBarrierRemoteClient("remote-root", workers)
	services := make([]*Service, 0, workers)
	for range workers {
		service := NewService(ServiceOptions{Now: clock.Now})
		service.SetRemoteClient(remote)
		services = append(services, service)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := make(chan struct{})
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	for _, service := range services {
		wg.Add(1)
		go func(service *Service) {
			defer wg.Done()
			<-start
			errCh <- service.HandleStableFile(ctx, rule, filePath)
		}(service)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("并发处理稳定文件失败: %v", err)
		}
	}

	var tasks []models.DbUploadTask
	if err := db.Db.Where("source = ? AND local_full_path = ?", models.UploadSourceDirectoryMonitor, filePath).
		Order("id ASC").
		Find(&tasks).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("上传任务数量 = %d，期望并发同一稳定文件只创建 1 个任务: %+v", len(tasks), tasks)
	}
	scopeHash := models.BuildDirectoryUploadScopeHash(rule)
	sourceKey := models.BuildDirectoryUploadSourceKey(scopeHash, "movie.mkv")
	processed, err := models.FindDirectoryUploadProcessedBySourceKey(sourceKey)
	if err != nil {
		t.Fatalf("读取 processed 记录失败: %v", err)
	}
	if processed.Result != models.DirectoryUploadProcessedResultQueued ||
		processed.UploadTaskId != tasks[0].ID ||
		processed.SourceFingerprint != tasks[0].SourceFingerprint {
		t.Fatalf("processed 记录 = %+v，期望 queued 且关联唯一上传任务 %+v", processed, tasks[0])
	}
	if remote.ensureDirCalls != workers {
		t.Fatalf("ensureDir 调用数 = %d，期望 %d 个并发调用都进入创建路径", remote.ensureDirCalls, workers)
	}
}

func TestServiceSkipsStableFileWhenActiveUploadTaskExists(t *testing.T) {
	cases := []struct {
		name   string
		status models.UploadStatus
	}{
		{name: "已有等待任务", status: models.UploadStatusPending},
		{name: "已有上传中任务", status: models.UploadStatusUploading},
		{name: "已有待收尾任务", status: models.UploadStatusRemoteCompletedPendingFinalize},
		{name: "已有收尾中任务", status: models.UploadStatusRemoteCompletedFinalizing},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			monitorPath := t.TempDir()
			filePath := filepath.Join(monitorPath, "movie.mkv")
			writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(350, 0))
			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			existing := &models.DbUploadTask{
				Source:         models.UploadSourceDirectoryMonitor,
				AccountId:      rule.AccountId,
				SyncPathId:     rule.SyncPathIDValue(),
				SourceType:     models.SourceType115,
				LocalFullPath:  filePath,
				RemoteFullPath: "/remote/movie.mkv",
				FileName:       "movie.mkv",
				Status:         tt.status,
				FileSize:       int64(len("movie")),
				UploadResult:   models.UploadResultUnknown,
			}
			if err := db.Db.Create(existing).Error; err != nil {
				t.Fatalf("创建已有上传任务失败: %v", err)
			}

			service := NewService(ServiceOptions{})
			service.SetRemoteClient(&fakeRemoteClient{parentID: "remote-root"})
			if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
				t.Fatalf("处理已有上传任务的稳定文件失败: %v", err)
			}

			var total int64
			if err := db.Db.Model(&models.DbUploadTask{}).
				Where("source = ? AND local_full_path = ?", models.UploadSourceDirectoryMonitor, filePath).
				Count(&total).Error; err != nil {
				t.Fatalf("统计上传任务失败: %v", err)
			}
			if total != 1 {
				t.Fatalf("上传任务数量 = %d，期望跳过重复入队保持 1 条", total)
			}
		})
	}
}

func TestProcessedKeyUsesRuleRelativePathAndFingerprint(t *testing.T) {
	fingerprint := "v1:123:456789"

	got := processedKey(42, "dir\\movie.mkv", fingerprint)
	want := "42:dir/movie.mkv:v1:123:456789"
	if got != want {
		t.Fatalf("processedKey() = %q，期望 %q", got, want)
	}

	gotSlash := processedKey(42, "dir/movie.mkv", fingerprint)
	if gotSlash != got {
		t.Fatalf("processedKey() 未归一化相对路径分隔符，backslash=%q slash=%q", got, gotSlash)
	}

	if otherRule := processedKey(43, "dir/movie.mkv", fingerprint); otherRule == got {
		t.Fatalf("processedKey() 不应在不同规则间复用 key: %q", otherRule)
	}
	if otherFingerprint := processedKey(42, "dir/movie.mkv", "v1:123:999"); otherFingerprint == got {
		t.Fatalf("processedKey() 不应在不同 source fingerprint 间复用 key: %q", otherFingerprint)
	}
}

func TestHandleStableFileForceBypassesTerminalProcessedCache(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(360, 0)}
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)

	service := NewService(ServiceOptions{Now: clock.Now})
	service.SetRemoteClient(&fakeRemoteClient{parentID: "remote-root"})
	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("首次处理稳定文件失败: %v", err)
	}
	var firstTask models.DbUploadTask
	if err := db.Db.Where("local_full_path = ?", filePath).First(&firstTask).Error; err != nil {
		t.Fatalf("读取首次上传任务失败: %v", err)
	}
	if err := db.Db.Model(&models.DbUploadTask{}).
		Where("id = ?", firstTask.ID).
		Update("status", models.UploadStatusCompleted).Error; err != nil {
		t.Fatalf("标记首次上传任务完成失败: %v", err)
	}
	if err := models.MarkDirectoryUploadProcessedUploaded(firstTask.ID, models.DirectoryUploadProcessedResultUploaded); err != nil {
		t.Fatalf("标记 processed 上传完成失败: %v", err)
	}
	service.markProcessed(rule, "movie.mkv", firstTask.SourceFingerprint)

	clock.Add(time.Minute)
	if err := service.handleStableFile(context.Background(), rule, filePath, HandleStableFileOptions{Force: true}); err != nil {
		t.Fatalf("强制重扫已完成源文件失败: %v", err)
	}

	var tasks []models.DbUploadTask
	if err := db.Db.Where("source = ? AND local_full_path = ?", models.UploadSourceDirectoryMonitor, filePath).
		Order("id ASC").
		Find(&tasks).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if len(tasks) != 2 {
		t.Fatalf("上传任务数量 = %d，期望强制重扫再次创建任务: %+v", len(tasks), tasks)
	}
	if tasks[1].Status != models.UploadStatusPending {
		t.Fatalf("强制重扫创建的任务状态 = %s，期望 pending", tasks[1].Status.String())
	}
}

func TestHandleStableFileForceKeepsActiveTaskDedup(t *testing.T) {
	cases := []struct {
		name   string
		status models.UploadStatus
	}{
		{name: "已有等待任务", status: models.UploadStatusPending},
		{name: "已有上传中任务", status: models.UploadStatusUploading},
		{name: "已有待收尾任务", status: models.UploadStatusRemoteCompletedPendingFinalize},
		{name: "已有收尾中任务", status: models.UploadStatusRemoteCompletedFinalizing},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			monitorPath := t.TempDir()
			filePath := filepath.Join(monitorPath, "movie.mkv")
			writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(370, 0))
			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			existing := &models.DbUploadTask{
				Source:         models.UploadSourceDirectoryMonitor,
				AccountId:      rule.AccountId,
				SyncPathId:     rule.SyncPathIDValue(),
				SourceType:     models.SourceType115,
				LocalFullPath:  filePath,
				RemoteFullPath: "/remote/movie.mkv",
				FileName:       "movie.mkv",
				Status:         tt.status,
				FileSize:       int64(len("movie")),
				UploadResult:   models.UploadResultUnknown,
			}
			if err := db.Db.Create(existing).Error; err != nil {
				t.Fatalf("创建已有上传任务失败: %v", err)
			}

			remote := &fakeRemoteClient{parentID: "remote-root"}
			service := NewService(ServiceOptions{})
			service.SetRemoteClient(remote)
			if err := service.handleStableFile(context.Background(), rule, filePath, HandleStableFileOptions{Force: true}); err != nil {
				t.Fatalf("强制重扫已有活跃任务的稳定文件失败: %v", err)
			}

			var total int64
			if err := db.Db.Model(&models.DbUploadTask{}).
				Where("source = ? AND local_full_path = ?", models.UploadSourceDirectoryMonitor, filePath).
				Count(&total).Error; err != nil {
				t.Fatalf("统计上传任务失败: %v", err)
			}
			if total != 1 {
				t.Fatalf("上传任务数量 = %d，期望强制重扫仍跳过活跃任务", total)
			}
			if remote.ensureDirCalls != 0 || remote.findFileCalls != 0 {
				t.Fatalf("远端调用 ensure=%d find=%d，期望活跃任务检查在远端访问前拦截", remote.ensureDirCalls, remote.findFileCalls)
			}
		})
	}
}

func TestServiceSkipsUploadWhenRemoteFileAlreadyExists(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	clock := &fakeClock{now: time.Unix(400, 0)}
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), clock.Now())
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	sha1, err := helpers.FileSHA1(filePath)
	if err != nil {
		t.Fatalf("计算测试文件 SHA1 失败: %v", err)
	}
	service := NewService(ServiceOptions{Now: clock.Now})
	service.SetRemoteClient(&fakeRemoteClient{
		parentID: "remote-root",
		files: map[string]*RemoteFile{
			"movie.mkv": {
				ID:       "remote-file",
				PickCode: "pick-code",
				SHA1:     sha1,
				Size:     int64(len("movie")),
				Mtime:    123_000,
			},
		},
	})

	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("处理远端已存在文件失败: %v", err)
	}
	var task models.DbUploadTask
	if err := db.Db.First(&task).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if task.Status != models.UploadStatusCompleted ||
		task.UploadResult != models.UploadResultRemoteExists ||
		task.RemoteFileId != "remote-file" ||
		task.RemotePickCode != "pick-code" {
		t.Fatalf("上传任务 = %+v，期望远端已存在完成任务", task)
	}
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("读取任务源文件失败: %v", err)
	}
	if task.FileSize != info.Size() {
		t.Fatalf("file_size = %d，期望 %d", task.FileSize, info.Size())
	}
	if task.LocalMtimeNs != info.ModTime().UnixNano() {
		t.Fatalf("local_mtime_ns = %d，期望 %d", task.LocalMtimeNs, info.ModTime().UnixNano())
	}
	expectedFingerprint := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	if task.SourceFingerprint != expectedFingerprint {
		t.Fatalf("source_fingerprint = %q，期望 %q", task.SourceFingerprint, expectedFingerprint)
	}
	var strmTask models.StrmGenerationTask
	if err := db.Db.First(&strmTask).Error; err != nil {
		t.Fatalf("读取 STRM 任务失败: %v", err)
	}
	if strmTask.UploadTaskId != task.ID || strmTask.Source != models.StrmGenerationSourceRemoteExists {
		t.Fatalf("STRM 任务 = %+v，期望关联远端已存在上传任务", strmTask)
	}
}

func TestServiceSkipsRemoteConflictWithoutUpload(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(450, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.OverwriteMode = models.DirectoryUploadOverwriteSkipSame

	remoteClient := &fakeRemoteClient{
		parentID: "remote-root",
		files: map[string]*RemoteFile{
			"movie.mkv": {ID: "remote-file", PickCode: "pick-code", SHA1: "different", Size: int64(len("movie"))},
		},
	}
	service := NewService(ServiceOptions{})
	service.SetRemoteClient(remoteClient)

	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("跳过远端同名不同文件失败: %v", err)
	}
	var total int64
	db.Db.Model(&models.DbUploadTask{}).Count(&total)
	if total != 0 {
		t.Fatalf("上传任务数量 = %d，期望 0", total)
	}
	if len(remoteClient.deletedFileIDs) != 0 {
		t.Fatalf("删除远端文件 = %v，期望不删除", remoteClient.deletedFileIDs)
	}
	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("已跳过文件在缓存期内重复处理失败: %v", err)
	}
	db.Db.Model(&models.DbUploadTask{}).Count(&total)
	if total != 0 {
		t.Fatalf("重复处理后的上传任务数量 = %d，期望 0", total)
	}
}

func TestServiceStopsWhenRemoteConflictExists(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(500, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.OverwriteMode = models.DirectoryUploadOverwriteFailConflict

	service := NewService(ServiceOptions{})
	service.SetRemoteClient(&fakeRemoteClient{
		parentID: "remote-root",
		files: map[string]*RemoteFile{
			"movie.mkv": {ID: "remote-file", PickCode: "pick-code", SHA1: "different", Size: 999},
		},
	})

	err := service.HandleStableFile(context.Background(), rule, filePath)
	if err == nil {
		t.Fatal("远端同名不同文件时应停止创建上传任务")
	}
	var total int64
	db.Db.Model(&models.DbUploadTask{}).Count(&total)
	if total != 0 {
		t.Fatalf("上传任务数量 = %d，期望 0", total)
	}
}

func TestServiceReplacesRemoteConflictBeforeUpload(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(600, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.OverwriteMode = models.DirectoryUploadOverwriteReplaceConflict
	if err := db.Db.Model(rule).Update("overwrite_mode", rule.OverwriteMode).Error; err != nil {
		t.Fatal(err)
	}

	remoteClient := &fakeRemoteClient{
		parentID: "remote-root",
		files: map[string]*RemoteFile{
			"movie.mkv": {ID: "remote-file", PickCode: "pick-code", SHA1: "different", Size: 999},
		},
	}
	service := NewService(ServiceOptions{})
	service.SetRemoteClient(remoteClient)

	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("覆盖远端同名文件后创建上传任务失败: %v", err)
	}
	if !reflect.DeepEqual(remoteClient.deletedFileIDs, []string{"remote-file"}) {
		t.Fatalf("删除远端文件 = %v，期望 [remote-file]", remoteClient.deletedFileIDs)
	}
	var task models.DbUploadTask
	if err := db.Db.First(&task).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if task.Status != models.UploadStatusPending || task.UploadResult != models.UploadResultUnknown {
		t.Fatalf("上传任务 = %+v，期望覆盖后创建 pending 任务", task)
	}
}

func TestServiceWritesPendingReplaceBeforeDeletingRemoteConflict(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	filePath := filepath.Join(monitorPath, "movie.mkv")
	writeFileWithMtime(t, filePath, []byte("movie"), time.Unix(601, 0))
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	rule.OverwriteMode = models.DirectoryUploadOverwriteReplaceConflict
	if err := db.Db.Model(rule).Update("overwrite_mode", rule.OverwriteMode).Error; err != nil {
		t.Fatal(err)
	}

	service := NewService(ServiceOptions{})
	var sawPendingReplace bool
	remoteClient := &fakeRemoteClient{
		parentID: "remote-root",
		files: map[string]*RemoteFile{
			"movie.mkv": {ID: "remote-file", PickCode: "pick-code", SHA1: "different", Size: 999},
		},
		onDelete: func(fileID string) {
			if fileID != "remote-file" {
				t.Fatalf("删除远端文件 ID = %s，期望 remote-file", fileID)
			}
			var record models.DirectoryUploadProcessedFile
			if err := db.Db.First(&record).Error; err != nil {
				t.Fatalf("删除远端前应已写入 processed 账本: %v", err)
			}
			if record.Result != models.DirectoryUploadProcessedResult("pending_replace") ||
				record.UploadTaskId != 0 ||
				record.ReplacedRemoteFileId != "remote-file" {
				t.Fatalf("删除远端前 processed = %+v，期望 pending_replace、未绑定上传任务且记录真实 replaced_remote_file_id=remote-file", record)
			}
			sawPendingReplace = true
		},
	}
	service.SetRemoteClient(remoteClient)

	if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
		t.Fatalf("覆盖远端同名文件后创建上传任务失败: %v", err)
	}
	if !sawPendingReplace {
		t.Fatal("远端删除时未观察到 pending_replace 账本")
	}
	var record models.DirectoryUploadProcessedFile
	if err := db.Db.First(&record).Error; err != nil {
		t.Fatalf("读取 processed 账本失败: %v", err)
	}
	if record.Result != models.DirectoryUploadProcessedResultQueued ||
		record.UploadTaskId == 0 ||
		record.ReplacedRemoteFileId != "" {
		t.Fatalf("创建上传任务后 processed = %+v，期望 queued、绑定上传任务并清空 replaced_remote_file_id", record)
	}
	var task models.DbUploadTask
	if err := db.Db.First(&task, record.UploadTaskId).Error; err != nil {
		t.Fatalf("读取上传任务失败: %v", err)
	}
	if task.ReplacedRemoteFileId != "remote-file" {
		t.Fatalf("上传任务 ReplacedRemoteFileId = %q，期望 remote-file", task.ReplacedRemoteFileId)
	}
}

func TestServicePendingReplaceCrashRecoveryRestoresReplacedRemoteFileID(t *testing.T) {
	t.Run("same_fingerprint_after_delete_crash", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		filePath := filepath.Join(monitorPath, "movie.mkv")
		writeFileWithMtime(t, filePath, []byte("new-movie"), time.Unix(611, 0))
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.OverwriteMode = models.DirectoryUploadOverwriteReplaceConflict
		if err := db.Db.Model(rule).Update("overwrite_mode", rule.OverwriteMode).Error; err != nil {
			t.Fatal(err)
		}

		info, err := os.Stat(filePath)
		if err != nil {
			t.Fatal(err)
		}
		service := NewService(ServiceOptions{})
		state := buildProcessedSourceState(rule, "movie.mkv", info)
		if written, err := service.writePendingReplaceProcessed(rule, "movie.mkv", filePath, state, "old-115-id-1"); err != nil || !written {
			t.Fatalf("预置 pending_replace 失败: written=%v err=%v", written, err)
		}

		// 模拟进程在 DeleteFile 成功之后、建单之前崩溃：重启重扫时远端已无旧文件。
		service.SetRemoteClient(&fakeRemoteClient{parentID: "remote-root"})
		if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
			t.Fatalf("崩溃重扫创建替代上传任务失败: %v", err)
		}

		var task models.DbUploadTask
		if err := db.Db.First(&task).Error; err != nil {
			t.Fatalf("读取恢复上传任务失败: %v", err)
		}
		if task.Status != models.UploadStatusPending || task.ReplacedRemoteFileId != "old-115-id-1" {
			t.Fatalf("恢复上传任务 = %+v，期望 pending 且还原 ReplacedRemoteFileId=old-115-id-1", task)
		}
		var record models.DirectoryUploadProcessedFile
		if err := db.Db.First(&record).Error; err != nil {
			t.Fatalf("读取 processed 账本失败: %v", err)
		}
		if record.Result != models.DirectoryUploadProcessedResultQueued ||
			record.UploadTaskId != task.ID ||
			record.ReplacedRemoteFileId != "" {
			t.Fatalf("认领后 processed = %+v，期望 queued、绑定任务并清空 replaced_remote_file_id", record)
		}
	})

	t.Run("changed_fingerprint_after_delete_crash", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		filePath := filepath.Join(monitorPath, "movie.mkv")
		writeFileWithMtime(t, filePath, []byte("v1-movie"), time.Unix(612, 0))
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.OverwriteMode = models.DirectoryUploadOverwriteReplaceConflict
		if err := db.Db.Model(rule).Update("overwrite_mode", rule.OverwriteMode).Error; err != nil {
			t.Fatal(err)
		}

		oldInfo, err := os.Stat(filePath)
		if err != nil {
			t.Fatal(err)
		}
		service := NewService(ServiceOptions{})
		oldState := buildProcessedSourceState(rule, "movie.mkv", oldInfo)
		if written, err := service.writePendingReplaceProcessed(rule, "movie.mkv", filePath, oldState, "old-115-id-2"); err != nil || !written {
			t.Fatalf("预置 pending_replace 失败: written=%v err=%v", written, err)
		}

		// 崩溃期间本地文件又被更新（指纹变化），仍须从 pending_replace 继承旧远端文件 ID。
		writeFileWithMtime(t, filePath, []byte("v2-movie-updated"), time.Unix(613, 0))
		service.SetRemoteClient(&fakeRemoteClient{parentID: "remote-root"})
		if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
			t.Fatalf("指纹变化后崩溃重扫创建任务失败: %v", err)
		}

		var task models.DbUploadTask
		if err := db.Db.First(&task).Error; err != nil {
			t.Fatalf("读取恢复上传任务失败: %v", err)
		}
		if task.ReplacedRemoteFileId != "old-115-id-2" {
			t.Fatalf("指纹变化后恢复任务 ReplacedRemoteFileId = %q，期望 old-115-id-2", task.ReplacedRemoteFileId)
		}
		var record models.DirectoryUploadProcessedFile
		if err := db.Db.First(&record).Error; err != nil {
			t.Fatalf("读取 processed 账本失败: %v", err)
		}
		if record.ReplacedRemoteFileId != "" {
			t.Fatalf("认领后账本应清空 replaced_remote_file_id，实际=%q", record.ReplacedRemoteFileId)
		}
	})

	t.Run("remote_exists_does_not_inherit_replaced_id", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		filePath := filepath.Join(monitorPath, "movie.mkv")
		content := []byte("already-uploaded-elsewhere")
		writeFileWithMtime(t, filePath, content, time.Unix(614, 0))
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.OverwriteMode = models.DirectoryUploadOverwriteReplaceConflict
		rule.StrmEnabled = false
		if err := db.Db.Model(rule).Updates(map[string]any{
			"overwrite_mode": rule.OverwriteMode,
			"strm_enabled":   false,
		}).Error; err != nil {
			t.Fatal(err)
		}

		info, err := os.Stat(filePath)
		if err != nil {
			t.Fatal(err)
		}
		sha1Hex, err := helpers.FileSHA1(filePath)
		if err != nil {
			t.Fatal(err)
		}
		service := NewService(ServiceOptions{})
		state := buildProcessedSourceState(rule, "movie.mkv", info)
		if written, err := service.writePendingReplaceProcessed(rule, "movie.mkv", filePath, state, "old-115-id-3"); err != nil || !written {
			t.Fatalf("预置 pending_replace 失败: written=%v err=%v", written, err)
		}

		service.SetRemoteClient(&fakeRemoteClient{
			parentID: "remote-root",
			files: map[string]*RemoteFile{
				"movie.mkv": {ID: "new-remote-id", PickCode: "new-pick", SHA1: sha1Hex, Size: int64(len(content))},
			},
		})
		if err := service.HandleStableFile(context.Background(), rule, filePath); err != nil {
			t.Fatalf("远端已存在同内容文件处理失败: %v", err)
		}

		var task models.DbUploadTask
		if err := db.Db.First(&task).Error; err != nil {
			t.Fatalf("读取上传任务失败: %v", err)
		}
		if task.UploadResult != models.UploadResultRemoteExists || task.ReplacedRemoteFileId != "" {
			t.Fatalf("remote_exists 任务不应继承旧 ReplacedRemoteFileId：%+v", task)
		}
		var record models.DirectoryUploadProcessedFile
		if err := db.Db.First(&record).Error; err != nil {
			t.Fatalf("读取 processed 账本失败: %v", err)
		}
		if record.ReplacedRemoteFileId != "" {
			t.Fatalf("远端已存在收敛后应清空账本 replaced_remote_file_id，实际=%q", record.ReplacedRemoteFileId)
		}
	})

	t.Run("tx_rollback_preserves_pending_replace_id", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		filePath := filepath.Join(monitorPath, "movie.mkv")
		writeFileWithMtime(t, filePath, []byte("rollback-movie"), time.Unix(615, 0))
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		rule.OverwriteMode = models.DirectoryUploadOverwriteReplaceConflict
		if err := db.Db.Model(rule).Update("overwrite_mode", rule.OverwriteMode).Error; err != nil {
			t.Fatal(err)
		}

		info, err := os.Stat(filePath)
		if err != nil {
			t.Fatal(err)
		}
		service := NewService(ServiceOptions{})
		state := buildProcessedSourceState(rule, "movie.mkv", info)
		if written, err := service.writePendingReplaceProcessed(rule, "movie.mkv", filePath, state, "old-115-rollback"); err != nil || !written {
			t.Fatalf("预置 pending_replace 失败: written=%v err=%v", written, err)
		}

		// 通过复用已存在任务的主键触发 SaveDirectoryMonitorUploadTaskWithDB 失败并回滚事务。
		conflictTask := &models.DbUploadTask{
			Source:         models.UploadSourceDirectoryMonitor,
			AccountId:      rule.AccountId,
			SyncPathId:     rule.SyncPathIDValue(),
			SourceType:     rule.SourceType,
			LocalFullPath:  filepath.Join(monitorPath, "other.mkv"),
			RemoteFullPath: cleanRemoteFilePath(rule.RemoteRootPath, "movie.mkv"),
			RemotePathId:   "remote-root",
			FileName:       "movie.mkv",
			Status:         models.UploadStatusPending,
		}
		if err := db.Db.Create(conflictTask).Error; err != nil {
			t.Fatal(err)
		}

		newTask := &models.DbUploadTask{
			BaseModel:         models.BaseModel{ID: conflictTask.ID},
			Source:            models.UploadSourceDirectoryMonitor,
			AccountId:         rule.AccountId,
			SyncPathId:        rule.SyncPathIDValue(),
			SourceType:        rule.SourceType,
			LocalFullPath:     filePath,
			RelativePath:      "movie.mkv",
			SourceFingerprint: state.sourceFingerprint,
			RemoteFullPath:    cleanRemoteFilePath(rule.RemoteRootPath, "movie.mkv"),
			RemotePathId:      "remote-root",
			FileName:          "movie.mkv",
			Status:            models.UploadStatusPending,
		}
		if created, err := service.createDirectoryUploadTaskWithProcessedClaim(newTask, rule, "movie.mkv", filePath, state); err == nil || created {
			t.Fatalf("存在活跃目标冲突时应回滚失败：created=%v err=%v", created, err)
		}

		var record models.DirectoryUploadProcessedFile
		if err := db.Db.Where("source_key = ?", state.sourceKey).First(&record).Error; err != nil {
			t.Fatalf("读取 processed 账本失败: %v", err)
		}
		if record.Result != models.DirectoryUploadProcessedResultPendingReplace ||
			record.ReplacedRemoteFileId != "old-115-rollback" {
			t.Fatalf("事务回滚后账本应保持 pending_replace 与 replaced_remote_file_id=old-115-rollback，实际=%+v", record)
		}
	})

	t.Run("switch_overwrite_mode_clears_stale_replaced_id", func(t *testing.T) {
		for _, mode := range []models.DirectoryUploadOverwriteMode{
			models.DirectoryUploadOverwriteSkipSame,
			models.DirectoryUploadOverwriteFailConflict,
		} {
			t.Run(string(mode), func(t *testing.T) {
				setupDirectoryUploadServiceTestDB(t)
				monitorPath := t.TempDir()
				filePath := filepath.Join(monitorPath, "movie.mkv")
				writeFileWithMtime(t, filePath, []byte("local-v2"), time.Unix(616, 0))
				_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
				rule.OverwriteMode = mode
				if err := db.Db.Model(rule).Update("overwrite_mode", mode).Error; err != nil {
					t.Fatal(err)
				}

				info, err := os.Stat(filePath)
				if err != nil {
					t.Fatal(err)
				}
				service := NewService(ServiceOptions{})
				state := buildProcessedSourceState(rule, "movie.mkv", info)
				if written, err := service.writePendingReplaceProcessed(rule, "movie.mkv", filePath, state, "stale-old-id"); err != nil || !written {
					t.Fatalf("预置 pending_replace 失败: written=%v err=%v", written, err)
				}

				service.SetRemoteClient(&fakeRemoteClient{
					parentID: "remote-root",
					files: map[string]*RemoteFile{
						"movie.mkv": {ID: "existing-remote", SHA1: "different", Size: 999},
					},
				})
				err = service.HandleStableFile(context.Background(), rule, filePath)
				if mode == models.DirectoryUploadOverwriteSkipSame && err != nil {
					t.Fatalf("skip_same 意外失败: %v", err)
				}
				if mode == models.DirectoryUploadOverwriteFailConflict && err == nil {
					t.Fatal("fail_conflict 期望返回冲突错误")
				}

				var record models.DirectoryUploadProcessedFile
				if err := db.Db.Where("source_key = ?", state.sourceKey).First(&record).Error; err != nil {
					t.Fatalf("读取 processed 账本失败: %v", err)
				}
				if record.ReplacedRemoteFileId != "" {
					t.Fatalf("切换策略 %s 后应清空旧 replaced_remote_file_id，实际=%q", mode, record.ReplacedRemoteFileId)
				}
			})
		}
	})

	t.Run("cas_rejects_stale_replaced_remote_file_id", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		monitorPath := t.TempDir()
		filePath := filepath.Join(monitorPath, "movie.mkv")
		writeFileWithMtime(t, filePath, []byte("cas-movie"), time.Unix(617, 0))
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
		info, err := os.Stat(filePath)
		if err != nil {
			t.Fatal(err)
		}
		service := NewService(ServiceOptions{})
		state := buildProcessedSourceState(rule, "movie.mkv", info)
		if written, err := service.writePendingReplaceProcessed(rule, "movie.mkv", filePath, state, "old-id-v1"); err != nil || !written {
			t.Fatalf("预置 pending_replace 失败: written=%v err=%v", written, err)
		}

		var snapshot models.DirectoryUploadProcessedFile
		if err := db.Db.Where("source_key = ?", state.sourceKey).First(&snapshot).Error; err != nil {
			t.Fatal(err)
		}
		// 并发更新 replaced_remote_file_id 后，旧快照 CAS 必须返回 false。
		if err := db.Db.Model(&models.DirectoryUploadProcessedFile{}).
			Where("source_key = ?", state.sourceKey).
			Update("replaced_remote_file_id", "old-id-v2").Error; err != nil {
			t.Fatal(err)
		}
		claim := service.newDirectoryUploadProcessedRecord(rule, "movie.mkv", filePath, state, models.DirectoryUploadProcessedResultQueued, 0)
		claimed, err := service.updateDirectoryUploadProcessedClaimWithDB(db.Db, &snapshot, claim)
		if err != nil {
			t.Fatalf("CAS 更新意外报错: %v", err)
		}
		if claimed {
			t.Fatal("replaced_remote_file_id 并发变化后 CAS 应返回 false")
		}
	})
}

func TestHandleStableFileRejectsSymlinkEscapingMonitor(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)
	monitorPath := t.TempDir()
	outsideTarget := filepath.Join(t.TempDir(), "outside.mkv")
	linkPath := filepath.Join(monitorPath, "linked.mkv")
	writeFileWithMtime(t, outsideTarget, []byte("outside"), time.Unix(602, 0))
	testfs.Symlink(t, outsideTarget, linkPath)
	_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
	service := NewService(ServiceOptions{RemoteClient: &fakeRemoteClient{parentID: "remote-root"}})

	err := service.HandleStableFile(context.Background(), rule, linkPath)
	if err == nil {
		t.Fatal("symlink 真实目标越界时应拒绝上传")
	}
	var total int64
	if err := db.Db.Model(&models.DbUploadTask{}).Count(&total).Error; err != nil {
		t.Fatalf("统计上传任务失败: %v", err)
	}
	if total != 0 {
		t.Fatalf("上传任务数量 = %d，期望 0", total)
	}
}

func TestRemoteDirCachePrunesExpiredInMemoryCleanupAndEnforcesMaxEntries(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_000, 0)}
	service := NewService(ServiceOptions{Now: clock.Now})
	service.dirCache = newRemoteDirCacheWithLimit(clock.Now, time.Minute, 3)

	service.dirCache.Set(1, "/a", "id-a")
	clock.Add(10 * time.Second)
	service.dirCache.Set(1, "/b", "id-b")
	clock.Add(10 * time.Second)
	service.dirCache.Set(1, "/c", "id-c")

	// 达到容量上限 3，再写入第 4 项时应淘汰最早过期的 /a。
	clock.Add(10 * time.Second)
	service.dirCache.Set(1, "/d", "id-d")

	service.dirCache.mu.Lock()
	countAfterCap := len(service.dirCache.entries)
	service.dirCache.mu.Unlock()
	if countAfterCap != 3 {
		t.Fatalf("超过上限后缓存条目数=%d，期望 3", countAfterCap)
	}
	if _, ok := service.dirCache.Get(1, "/a"); ok {
		t.Fatal("最早过期项 /a 应已被淘汰")
	}
	if id, ok := service.dirCache.Get(1, "/d"); !ok || id != "id-d" {
		t.Fatalf("新写入项 /d 应命中缓存：id=%q ok=%v", id, ok)
	}

	// 时间推进，使 /b 与 /c 过期但 /d 未过期；cleanupExpiredMemoryCaches 必须主动清理过期项。
	clock.Add(55 * time.Second) // now = 1085; /b exp=1070, /c exp=1080, /d exp=1090
	service.cleanupExpiredMemoryCaches(clock.Now())

	service.dirCache.mu.Lock()
	remaining := len(service.dirCache.entries)
	service.dirCache.mu.Unlock()
	if remaining != 1 {
		t.Fatalf("cleanupExpiredMemoryCaches 后 dirCache 剩余条目=%d，期望 1", remaining)
	}
	if id, ok := service.dirCache.Get(1, "/d"); !ok || id != "id-d" {
		t.Fatalf("未过期项 /d 不应被清理：id=%q ok=%v", id, ok)
	}
}

func TestRemoteExistsWritesPreciseInitialProcessedResult(t *testing.T) {
	for _, tc := range []struct {
		name        string
		strmEnabled bool
		wantResult  models.DirectoryUploadProcessedResult
	}{
		{name: "strm_enabled", strmEnabled: true, wantResult: models.DirectoryUploadProcessedResultRemoteExistsPendingStrm},
		{name: "pure_upload", strmEnabled: false, wantResult: models.DirectoryUploadProcessedResultRemoteExists},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupDirectoryUploadServiceTestDB(t)
			monitorPath := t.TempDir()
			filePath := filepath.Join(monitorPath, "movie.mkv")
			writeFileWithMtime(t, filePath, []byte("same-content"), time.Now())
			info, err := os.Stat(filePath)
			if err != nil {
				t.Fatal(err)
			}
			_, rule := createDirectoryUploadRuleForTest(t, monitorPath)
			rule.StrmEnabled = tc.strmEnabled
			if err := db.Db.Save(rule).Error; err != nil {
				t.Fatal(err)
			}

			service := NewService(ServiceOptions{})
			state := buildProcessedSourceState(rule, "movie.mkv", info)
			task := &models.DbUploadTask{
				Source:                models.UploadSourceDirectoryMonitor,
				AccountId:             rule.AccountId,
				SyncPathId:            rule.SyncPathIDValue(),
				DirectoryUploadRuleId: models.UintPtr(rule.ID),
				SourceType:            models.SourceType115,
				LocalFullPath:         filePath,
				RelativePath:          "movie.mkv",
				SourceFingerprint:     state.sourceFingerprint,
				RemoteFullPath:        "/remote/movie.mkv",
				RemotePathId:          rule.RemoteRootId,
				FileName:              "movie.mkv",
				Status:                models.UploadStatusCompleted,
				FileSize:              info.Size(),
				UploadResult:          models.UploadResultRemoteExists,
				RemoteFileId:          "remote-existing-1",
				RemotePickCode:        "pick-existing-1",
				SourceCleanupStatus:   models.UploadSourceCleanupStatusNone,
			}
			created, err := service.createDirectoryUploadTaskWithProcessedClaim(task, rule, "movie.mkv", filePath, state)
			if err != nil || !created {
				t.Fatalf("createDirectoryUploadTaskWithProcessedClaim 失败：created=%v err=%v", created, err)
			}

			var processed models.DirectoryUploadProcessedFile
			if err := db.Db.Where("upload_task_id = ?", task.ID).First(&processed).Error; err != nil {
				t.Fatalf("读取目录监控账本失败：%v", err)
			}
			if processed.Result != tc.wantResult {
				t.Fatalf("remote_exists 初始账本状态 = %s，期望 %s（绝不能为 queued）", processed.Result, tc.wantResult)
			}
		})
	}
}

func TestDirectoryUploadRescanInheritsOpenListRemoteTaskID(t *testing.T) {
	setupDirectoryUploadServiceTestDB(t)

	watchDir := t.TempDir()
	filePath := filepath.Join(watchDir, "episode.mkv")
	if err := os.WriteFile(filePath, []byte("openlist-rescan-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatal(err)
	}

	account := &models.Account{
		BaseModel:  models.BaseModel{ID: 101},
		SourceType: models.SourceTypeOpenList,
		Name:       "ol-rescan",
		BaseUrl:    "http://openlist.invalid",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	rule := &models.DirectoryUploadRule{
		AccountId:      account.ID,
		SourceType:     models.SourceTypeOpenList,
		Enabled:        true,
		MonitorPath:    watchDir,
		RemoteRootPath: "/alist/media",
		Recursive:      true,
	}
	if err := models.CreateDirectoryUploadRule(rule); err != nil {
		t.Fatal(err)
	}

	state := buildProcessedSourceState(rule, "episode.mkv", info)
	oldFailed := &models.DbUploadTask{
		Source:                models.UploadSourceDirectoryMonitor,
		AccountId:             rule.AccountId,
		DirectoryUploadRuleId: models.UintPtr(rule.ID),
		SourceType:            models.SourceTypeOpenList,
		LocalFullPath:         filePath,
		RelativePath:          "episode.mkv",
		SourceFingerprint:     state.sourceFingerprint,
		RemoteFullPath:        "/alist/media/episode.mkv",
		RemoteTaskId:          "tid-keep-403",
		FileName:              "episode.mkv",
		Status:                models.UploadStatusFailed,
		FileSize:              info.Size(),
	}
	if err := db.Db.Create(oldFailed).Error; err != nil {
		t.Fatal(err)
	}
	processed := &models.DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		AccountId:         rule.AccountId,
		ScopeHash:         state.scopeHash,
		SourceKey:         state.sourceKey,
		RelativePath:      "episode.mkv",
		LocalFullPath:     filePath,
		SourceFingerprint: state.sourceFingerprint,
		FileSize:          info.Size(),
		LocalMtimeNs:      state.mtimeNs,
		Result:            models.DirectoryUploadProcessedResultQueued,
		UploadTaskId:      oldFailed.ID,
	}
	if err := db.Db.Create(processed).Error; err != nil {
		t.Fatal(err)
	}

	service := NewService(ServiceOptions{})
	newTask := &models.DbUploadTask{
		Source:                models.UploadSourceDirectoryMonitor,
		AccountId:             rule.AccountId,
		DirectoryUploadRuleId: models.UintPtr(rule.ID),
		SourceType:            models.SourceTypeOpenList,
		LocalFullPath:         filePath,
		RelativePath:          "episode.mkv",
		SourceFingerprint:     state.sourceFingerprint,
		RemoteFullPath:        "/alist/media/episode.mkv",
		FileName:              "episode.mkv",
		Status:                models.UploadStatusPending,
		FileSize:              info.Size(),
	}
	created, err := service.createDirectoryUploadTaskWithProcessedClaim(newTask, rule, "episode.mkv", filePath, state)
	if err != nil || !created {
		t.Fatalf("重扫建单失败：created=%v err=%v", created, err)
	}
	if newTask.RemoteTaskId != "tid-keep-403" {
		t.Fatalf("同指纹目录重扫应继承旧失败任务的 remote_task_id，实际=%q", newTask.RemoteTaskId)
	}
}

type stub115RoundTripper func(*http.Request) (any, error)

func (fn stub115RoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := fn(req)
	if err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(rec).Encode(body); err != nil {
		return nil, err
	}
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func TestOpen115RemoteClientEnsureDirChecksCategoryAndRecoversConcurrentMkdir(t *testing.T) {
	t.Run("rejects_existing_regular_file_at_dir_path", func(t *testing.T) {
		logger := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
		oldLogger := helpers.V115Log
		helpers.V115Log = logger
		t.Cleanup(func() { helpers.V115Log = oldLogger })

		client := v115open.NewClient(7001, "fixture", "fixture-token", "")
		client.SetTransport(stub115RoundTripper(func(req *http.Request) (any, error) {
			if req.URL.Path == "/open/folder/get_info" {
				return map[string]any{
					"state": true,
					"data": map[string]any{
						"file_id":       "file-conflict-1",
						"file_name":     "Show",
						"file_category": string(v115open.TypeFile),
					},
				}, nil
			}
			t.Errorf("同名文件冲突时不应调用 %s", req.URL.Path)
			return map[string]any{"state": false}, nil
		}))
		rc := &open115RemoteClient{client: client, cache: newRemoteDirCache(time.Now, time.Minute)}
		rule := &models.DirectoryUploadRule{AccountId: 7001, RemoteRootPath: "/Media", RemoteRootId: "cid-root"}

		_, err := rc.EnsureDir(t.Context(), rule, "Show")
		if err == nil || !strings.Contains(err.Error(), "已存在同名文件") {
			t.Fatalf("同名文件占位应报错拒绝：err=%v", err)
		}
	})

	t.Run("recovers_from_concurrent_mkdir_conflict_via_requery", func(t *testing.T) {
		logger := &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
		oldLogger := helpers.V115Log
		helpers.V115Log = logger
		t.Cleanup(func() { helpers.V115Log = oldLogger })

		getInfoCalls := 0
		mkdirCalls := 0
		client := v115open.NewClient(7002, "fixture", "fixture-token", "")
		client.SetTransport(stub115RoundTripper(func(req *http.Request) (any, error) {
			switch req.URL.Path {
			case "/open/folder/get_info":
				getInfoCalls++
				if getInfoCalls == 1 {
					return map[string]any{"state": false, "code": 430004, "message": "not found"}, nil
				}
				return map[string]any{
					"state": true,
					"data": map[string]any{
						"file_id":       "cid-concurrent-dir",
						"file_name":     "Season 01",
						"file_category": string(v115open.TypeDir),
					},
				}, nil
			case "/open/folder/add":
				mkdirCalls++
				return map[string]any{"state": false, "code": 20004, "message": "目录已存在"}, nil
			default:
				t.Errorf("unexpected request: %s", req.URL.Path)
				return map[string]any{"state": false}, nil
			}
		}))
		rc := &open115RemoteClient{client: client, cache: newRemoteDirCache(time.Now, time.Minute)}
		rule := &models.DirectoryUploadRule{AccountId: 7002, RemoteRootPath: "/Media", RemoteRootId: "cid-root"}

		dir, err := rc.EnsureDir(t.Context(), rule, "Season 01")
		if err != nil {
			t.Fatalf("并发 MkDir 冲突重查应成功恢复：%v", err)
		}
		if dir.ID != "cid-concurrent-dir" || dir.Path != "/Media/Season 01" || getInfoCalls != 2 || mkdirCalls != 1 {
			t.Fatalf("EnsureDir 结果异常：dir=%+v getInfoCalls=%d mkdirCalls=%d", dir, getInfoCalls, mkdirCalls)
		}
	})
}

func TestEvalSymlinksHoistingAndBoundaryProtection(t *testing.T) {
	t.Run("scan_and_stability_hoist_monitor_root_eval_symlinks", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		clock := &fakeClock{now: time.Unix(500, 0)}
		monitorPath := t.TempDir()
		cleanMonitor := filepath.Clean(monitorPath)

		const fileCount = 20
		paths := make([]string, 0, fileCount)
		for i := range fileCount {
			subDir := filepath.Join(monitorPath, fmt.Sprintf("dir-%02d", i%4))
			if err := os.MkdirAll(subDir, 0o755); err != nil {
				t.Fatalf("创建子目录失败: %v", err)
			}
			filePath := filepath.Join(subDir, fmt.Sprintf("video-%02d.mkv", i))
			writeFileWithMtime(t, filePath, []byte("video-data"), clock.Now())
			paths = append(paths, filePath)
		}
		_, rule := createDirectoryUploadRuleForTest(t, monitorPath)

		var totalCalls atomic.Int64
		var monitorCalls atomic.Int64
		prevEval := evalSymlinks
		evalSymlinks = func(path string) (string, error) {
			totalCalls.Add(1)
			if filepath.Clean(path) == cleanMonitor {
				monitorCalls.Add(1)
			}
			return prevEval(path)
		}
		t.Cleanup(func() { evalSymlinks = prevEval })

		service := NewService(ServiceOptions{Now: clock.Now})
		res, err := service.scanRootWithSnapshotAndTrack(context.Background(), rule, monitorPath, nil)
		if err != nil {
			t.Fatalf("扫描监控目录失败: %v", err)
		}
		if res.Accepted != fileCount {
			t.Fatalf("Accepted = %d，期望 %d", res.Accepted, fileCount)
		}
		if got := monitorCalls.Load(); got != 1 {
			t.Fatalf("scanRoot EvalSymlinks(monitorPath) 次数 = %d，期望 1", got)
		}
		if got := totalCalls.Load(); got != int64(1+fileCount) {
			t.Fatalf("scanRoot EvalSymlinks 总次数 = %d，期望 %d（1 次根目录 + 每文件 1 次）", got, 1+fileCount)
		}

		totalCalls.Store(0)
		monitorCalls.Store(0)
		info, err := statFileWithinMonitor(monitorPath, paths[0])
		if err != nil {
			t.Fatalf("statFileWithinMonitor 失败: %v", err)
		}
		if info.Name() != filepath.Base(paths[0]) {
			t.Fatalf("statFileWithinMonitor Name = %q，期望 %q", info.Name(), filepath.Base(paths[0]))
		}
		if got := monitorCalls.Load(); got != 1 {
			t.Fatalf("statFileWithinMonitor EvalSymlinks(monitorPath) 次数 = %d，期望 1", got)
		}
		if got := totalCalls.Load(); got != 2 {
			t.Fatalf("statFileWithinMonitor EvalSymlinks 总次数 = %d，期望 2（1 次根目录 + 1 次候选文件）", got)
		}

		queue := NewStabilityQueue(StabilityQueueOptions{Now: clock.Now})
		for _, p := range paths {
			queue.Track(rule.ID, p)
		}
		totalCalls.Store(0)
		monitorCalls.Store(0)
		ready, err := queue.Check(rule)
		if err != nil {
			t.Fatalf("StabilityQueue.Check 失败: %v", err)
		}
		if len(ready) != 0 {
			t.Fatalf("首次 Check 不应直接 ready，got=%d", len(ready))
		}
		if got := monitorCalls.Load(); got != 1 {
			t.Fatalf("StabilityQueue.Check EvalSymlinks(monitorPath) 次数 = %d，期望 1", got)
		}
		if got := totalCalls.Load(); got != int64(1+fileCount) {
			t.Fatalf("StabilityQueue.Check EvalSymlinks 总次数 = %d，期望 %d", got, 1+fileCount)
		}
	})

	t.Run("stability_check_resolves_missing_monitor_root_once_and_drops_candidates", func(t *testing.T) {
		clock := &fakeClock{now: time.Unix(600, 0)}
		parentDir := t.TempDir()
		monitorPath := filepath.Join(parentDir, "removed-monitor")
		if err := os.MkdirAll(monitorPath, 0o755); err != nil {
			t.Fatalf("创建临时监控目录失败: %v", err)
		}
		sampleFile := filepath.Join(parentDir, "stub.mkv")
		writeFileWithMtime(t, sampleFile, []byte("stub"), clock.Now())
		stubInfo, err := os.Stat(sampleFile)
		if err != nil {
			t.Fatalf("stat stub 失败: %v", err)
		}
		if err := os.RemoveAll(monitorPath); err != nil {
			t.Fatalf("删除监控目录失败: %v", err)
		}

		var monitorCalls atomic.Int64
		prevEval := evalSymlinks
		evalSymlinks = func(path string) (string, error) {
			if filepath.Clean(path) == filepath.Clean(monitorPath) {
				monitorCalls.Add(1)
			}
			return prevEval(path)
		}
		t.Cleanup(func() { evalSymlinks = prevEval })

		queue := NewStabilityQueue(StabilityQueueOptions{
			Now: clock.Now,
			Stat: func(string) (os.FileInfo, error) {
				return stubInfo, nil
			},
		})
		rule := &models.DirectoryUploadRule{
			BaseModel:   models.BaseModel{ID: 88},
			MonitorPath: monitorPath,
		}
		for i := range 5 {
			queue.Track(rule.ID, filepath.Join(monitorPath, fmt.Sprintf("f-%d.mkv", i)))
		}
		ready, err := queue.Check(rule)
		if err != nil {
			t.Fatalf("监控根目录不存在时 Check 应静默移除候选，err=%v", err)
		}
		if len(ready) != 0 {
			t.Fatalf("ready=%v，期望空", ready)
		}
		if pending := queue.PendingPaths(rule.ID); len(pending) != 0 {
			t.Fatalf("pending=%v，期望全部移除", pending)
		}
		if got := monitorCalls.Load(); got != 1 {
			t.Fatalf("缺失监控根目录时 EvalSymlinks(monitorPath) 次数 = %d，期望 1", got)
		}
	})

	t.Run("symlink_boundary_alias_name_and_root_change_preserved", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		clock := &fakeClock{now: time.Unix(700, 0)}
		rootA := t.TempDir()
		rootB := t.TempDir()
		outsideDir := t.TempDir()
		monitorLink := filepath.Join(t.TempDir(), "monitor-link")
		testfs.Symlink(t, rootA, monitorLink)

		insideTarget := filepath.Join(rootA, "raw_target.dat")
		aliasLink := filepath.Join(monitorLink, "alias.mkv")
		outsideTarget := filepath.Join(outsideDir, "secret.mkv")
		escapeLink := filepath.Join(monitorLink, "escape.mkv")
		writeFileWithMtime(t, insideTarget, []byte("inside-video"), clock.Now())
		writeFileWithMtime(t, outsideTarget, []byte("outside-video"), clock.Now())
		testfs.Symlink(t, insideTarget, aliasLink)
		testfs.Symlink(t, outsideTarget, escapeLink)

		info, err := statFileWithinMonitor(monitorLink, aliasLink)
		if err != nil {
			t.Fatalf("监控根内合法 symlink 应通过校验: %v", err)
		}
		if info.Name() != "alias.mkv" {
			t.Fatalf("内部 symlink FileInfo.Name() = %q，期望保留符号链接名 alias.mkv", info.Name())
		}

		if _, err := statFileWithinMonitor(monitorLink, escapeLink); !errors.Is(err, errPathResolvedOutsideMonitor) {
			t.Fatalf("越界 symlink 应返回 errPathResolvedOutsideMonitor，实际 err=%v", err)
		}

		_, rule := createDirectoryUploadRuleForTest(t, monitorLink)
		service := NewService(ServiceOptions{Now: clock.Now})
		res, err := service.scanRootWithSnapshotAndTrack(context.Background(), rule, monitorLink, nil)
		if err != nil {
			t.Fatalf("扫描包含 symlink 的目录失败: %v", err)
		}
		if res.Accepted != 1 {
			t.Fatalf("Accepted = %d，期望仅接收合法 alias.mkv", res.Accepted)
		}
		if _, ok := res.Snapshot["alias.mkv"]; !ok {
			t.Fatalf("Snapshot 缺少合法 alias.mkv: %v", res.Snapshot)
		}
		if _, ok := res.Snapshot["escape.mkv"]; ok {
			t.Fatalf("Snapshot 不应包含越界 escape.mkv: %v", res.Snapshot)
		}

		// 验证当符号链接监控根目录在两轮 Check 之间改指到新目录时，下一轮立即重解析并拦截旧目标。
		queue := NewStabilityQueue(StabilityQueueOptions{Now: clock.Now})
		queue.Track(rule.ID, aliasLink)
		if ready, err := queue.Check(rule); err != nil || len(ready) != 0 {
			t.Fatalf("首次 Check 异常: ready=%v err=%v", ready, err)
		}
		if err := os.Remove(monitorLink); err != nil {
			t.Fatalf("移除旧监控根符号链接失败: %v", err)
		}
		testfs.Symlink(t, rootB, monitorLink)
		// 在新根 rootB 下也放置同名链接指向原 rootA 内文件（如今已在 rootB 外）。
		testfs.Symlink(t, insideTarget, filepath.Join(rootB, "alias.mkv"))
		clock.Add(15 * time.Second)
		if ready, err := queue.Check(rule); err != nil || len(ready) != 0 {
			t.Fatalf("监控根切换后越界候选应静默移除: ready=%v err=%v", ready, err)
		}
		if pending := queue.PendingPaths(rule.ID); len(pending) != 0 {
			t.Fatalf("监控根切换后旧越界候选应被移出稳定性队列: %v", pending)
		}
	})

	t.Run("simulated_symlink_escape_alias_and_root_switch_cross_platform", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		clock := &fakeClock{now: time.Unix(750, 0)}
		rootA := t.TempDir()
		rootB := t.TempDir()
		outsideDir := t.TempDir()

		realRootA, err := filepath.EvalSymlinks(rootA)
		if err != nil {
			t.Fatalf("EvalSymlinks(rootA) 失败: %v", err)
		}
		realRootB, err := filepath.EvalSymlinks(rootB)
		if err != nil {
			t.Fatalf("EvalSymlinks(rootB) 失败: %v", err)
		}
		realOutside, err := filepath.EvalSymlinks(outsideDir)
		if err != nil {
			t.Fatalf("EvalSymlinks(outsideDir) 失败: %v", err)
		}

		insideTarget := filepath.Join(rootA, "raw_target.dat")
		aliasPath := filepath.Join(rootA, "alias.mkv")
		escapePath := filepath.Join(rootA, "escape.mkv")
		outsideTarget := filepath.Join(outsideDir, "secret.mkv")
		writeFileWithMtime(t, insideTarget, []byte("inside-payload"), clock.Now())
		writeFileWithMtime(t, aliasPath, []byte("stub"), clock.Now())
		writeFileWithMtime(t, escapePath, []byte("stub"), clock.Now())
		writeFileWithMtime(t, outsideTarget, []byte("outside-payload"), clock.Now())

		var currentRoot atomic.Value
		currentRoot.Store(realRootA)
		prevEval := evalSymlinks
		evalSymlinks = func(path string) (string, error) {
			clean := filepath.Clean(path)
			switch clean {
			case filepath.Clean(rootA):
				return currentRoot.Load().(string), nil
			case filepath.Clean(aliasPath):
				return filepath.Join(realRootA, "raw_target.dat"), nil
			case filepath.Clean(escapePath):
				return filepath.Join(realOutside, "secret.mkv"), nil
			default:
				return prevEval(path)
			}
		}
		t.Cleanup(func() { evalSymlinks = prevEval })

		info, err := statFileWithinMonitor(rootA, aliasPath)
		if err != nil {
			t.Fatalf("内部解析目标应通过边界校验: %v", err)
		}
		if info.Name() != "alias.mkv" || info.Size() != int64(len("inside-payload")) {
			t.Fatalf("内部 symlink FileInfo 异常: name=%q size=%d", info.Name(), info.Size())
		}
		if _, err := statFileWithinMonitor(rootA, escapePath); !errors.Is(err, errPathResolvedOutsideMonitor) {
			t.Fatalf("越界解析目标应返回 errPathResolvedOutsideMonitor，实际 err=%v", err)
		}

		_, rule := createDirectoryUploadRuleForTest(t, rootA)
		service := NewService(ServiceOptions{Now: clock.Now})
		res, err := service.scanRootWithSnapshotAndTrack(context.Background(), rule, rootA, nil)
		if err != nil {
			t.Fatalf("扫描应跳过越界项而不是中断: %v", err)
		}
		if res.Accepted != 1 {
			t.Fatalf("Accepted = %d，期望仅接收 alias.mkv", res.Accepted)
		}
		if _, ok := res.Snapshot["alias.mkv"]; !ok {
			t.Fatalf("Snapshot 缺少 alias.mkv: %v", res.Snapshot)
		}
		if _, ok := res.Snapshot["escape.mkv"]; ok {
			t.Fatalf("Snapshot 不应包含越界 escape.mkv: %v", res.Snapshot)
		}

		queue := NewStabilityQueue(StabilityQueueOptions{Now: clock.Now})
		queue.Track(rule.ID, aliasPath)
		queue.Track(rule.ID, escapePath)
		if ready, err := queue.Check(rule); err != nil || len(ready) != 0 {
			t.Fatalf("首次 Check 异常: ready=%v err=%v", ready, err)
		}
		if pending := queue.PendingPaths(rule.ID); len(pending) != 1 || pending[0] != aliasPath {
			t.Fatalf("越界候选应被静默驱逐，pending=%v", pending)
		}

		// 模拟监控根在两次 Check 之间切换为 realRootB：aliasPath 指向 realRootA/raw_target.dat 变为越界。
		currentRoot.Store(realRootB)
		clock.Add(15 * time.Second)
		if ready, err := queue.Check(rule); err != nil || len(ready) != 0 {
			t.Fatalf("监控根切换后 Check 异常: ready=%v err=%v", ready, err)
		}
		if pending := queue.PendingPaths(rule.ID); len(pending) != 0 {
			t.Fatalf("监控根切换后旧目标应被驱逐，pending=%v", pending)
		}
	})
}

func TestTrackRecentlyQueuedSweepThrottlingAndExactTTLExpiration(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1000, 0)}
	service := NewService(ServiceOptions{Now: clock.Now})
	rule := &models.DirectoryUploadRule{
		BaseModel:                models.BaseModel{ID: 42},
		ProcessedCacheTTLSeconds: 10,
	}

	if queued := service.trackRecentlyQueued(rule, "ep00.mkv", "v1:100:1"); queued {
		t.Fatal("首次入队 ep00.mkv 不应命中去重")
	}
	if !service.lastRecentlyQueuedCleanup.IsZero() {
		t.Fatal("空 map 首次插入不应执行无意义清扫")
	}

	clock.Add(time.Second) // t=1001
	if queued := service.trackRecentlyQueued(rule, "ep01.mkv", "v1:100:1"); queued {
		t.Fatal("首次入队 ep01.mkv 不应命中去重")
	}
	firstSweepAt := service.lastRecentlyQueuedCleanup
	if !firstSweepAt.Equal(clock.Now()) {
		t.Fatalf("首次非空插入应记录清扫时间 %v，实际 %v", clock.Now(), firstSweepAt)
	}

	for i := 2; i < 100; i++ {
		if queued := service.trackRecentlyQueued(rule, fmt.Sprintf("ep%02d.mkv", i), "v1:100:1"); queued {
			t.Fatalf("ep%02d.mkv 不应命中去重", i)
		}
	}
	if !service.lastRecentlyQueuedCleanup.Equal(firstSweepAt) {
		t.Fatalf("30s 窗口且低于阈值内不应重复全表清扫：got=%v want=%v", service.lastRecentlyQueuedCleanup, firstSweepAt)
	}

	// 推进 10s：ep00.mkv 已过 TTL（expiresAt=1010 < now=1011），但未满 30s 清扫窗口。
	clock.Add(10 * time.Second) // t=1011
	if queued := service.trackRecentlyQueued(rule, "ep00.mkv", "v1:100:1"); queued {
		t.Fatal("过期的单键读取必须立即失效，不能等待后台或节流清扫")
	}
	if queued := service.trackRecentlyQueued(rule, "ep00.mkv", "v1:100:1"); !queued {
		t.Fatal("刷新 TTL 后的同键在窗口内应再次命中去重")
	}
	if !service.lastRecentlyQueuedCleanup.Equal(firstSweepAt) {
		t.Fatal("未达到 30s 清扫周期时不应触发全表清扫")
	}

	// 推进至距离上次清扫 >= 30s：触发一次节流清扫，清理已过期的 ep01..ep99，同时保留未过期的 ep00。
	clock.Add(21 * time.Second) // t=1032 (31s since t=1001; ep00 expiresAt=1021 also expired)
	// 先插入一条存活 key，再验证旧过期 key 全部清出。
	if queued := service.trackRecentlyQueued(rule, "fresh.mkv", "v1:200:2"); queued {
		t.Fatal("fresh.mkv 不应命中去重")
	}
	if !service.lastRecentlyQueuedCleanup.Equal(clock.Now()) {
		t.Fatalf("达到 30s 周期后应执行清扫：got=%v want=%v", service.lastRecentlyQueuedCleanup, clock.Now())
	}
	if len(service.recentlyQueued) != 1 {
		t.Fatalf("清扫后应仅保留 fresh.mkv，实际 len=%d", len(service.recentlyQueued))
	}

	// 高突发容量测试：连续插入 5,000 条未过期 key，触发 4096 阈值后自动翻倍阈值，防止 4096..5000 退化为 O(N^2)。
	rule.ProcessedCacheTTLSeconds = 600
	for i := range 5000 {
		if queued := service.trackRecentlyQueued(rule, fmt.Sprintf("burst-%05d.mkv", i), "v1:512:1"); queued {
			t.Fatalf("burst-%05d.mkv 不应命中去重", i)
		}
	}
	if service.recentlyQueuedSweepAtLen < 8192 {
		t.Fatalf("5,000 条存活项突发后阈值应翻倍避免每事件全扫，实际 sweepAtLen=%d", service.recentlyQueuedSweepAtLen)
	}
}

type symlinkModeFileInfo struct {
	os.FileInfo
}

func (info symlinkModeFileInfo) Mode() os.FileMode {
	return (info.FileInfo.Mode() &^ os.ModeDir) | os.ModeSymlink
}

func (info symlinkModeFileInfo) IsDir() bool {
	return false
}

func TestSymlinkMonitorRootWalkScanWatcherAndCount(t *testing.T) {
	t.Run("real_symlink_monitor_root_scan_watcher_and_watch_count", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		clock := &fakeClock{now: time.Unix(800, 0)}

		realRoot := t.TempDir()
		outsideDir := t.TempDir()
		monitorLink := filepath.Join(t.TempDir(), "monitor-link")
		testfs.Symlink(t, realRoot, monitorLink)

		moviesDir := filepath.Join(realRoot, "movies")
		hiddenDir := filepath.Join(realRoot, ".hidden")
		if err := os.MkdirAll(moviesDir, 0o755); err != nil {
			t.Fatalf("创建 movies 目录失败: %v", err)
		}
		if err := os.MkdirAll(hiddenDir, 0o755); err != nil {
			t.Fatalf("创建 .hidden 目录失败: %v", err)
		}

		insideTarget := filepath.Join(realRoot, "raw_target.dat")
		nestedVideo := filepath.Join(moviesDir, "ep01.mkv")
		hiddenVideo := filepath.Join(hiddenDir, "skip.mkv")
		outsideTarget := filepath.Join(outsideDir, "secret.mkv")
		writeFileWithMtime(t, insideTarget, []byte("inside-video"), clock.Now())
		writeFileWithMtime(t, nestedVideo, []byte("nested-video"), clock.Now())
		writeFileWithMtime(t, hiddenVideo, []byte("hidden-video"), clock.Now())
		writeFileWithMtime(t, outsideTarget, []byte("outside-video"), clock.Now())

		aliasLink := filepath.Join(monitorLink, "alias.mkv")
		escapeLink := filepath.Join(monitorLink, "escape.mkv")
		subLink := filepath.Join(monitorLink, "movies-link")
		testfs.Symlink(t, insideTarget, aliasLink)
		testfs.Symlink(t, outsideTarget, escapeLink)
		testfs.Symlink(t, moviesDir, subLink)

		_, rule := createDirectoryUploadRuleForTest(t, monitorLink)
		service := NewService(ServiceOptions{Now: clock.Now})
		t.Cleanup(service.Stop)

		tracked := make(map[string]string)
		res, err := service.scanRootWithSnapshotAndTrack(context.Background(), rule, monitorLink, func(rel, localPath, _ string, _ int64) {
			tracked[rel] = localPath
		})
		if err != nil {
			t.Fatalf("扫描符号链接监控根目录失败: %v", err)
		}
		if res.Accepted != 2 {
			t.Fatalf("Accepted = %d，期望 2（alias.mkv + movies/ep01.mkv），snapshot=%v", res.Accepted, res.Snapshot)
		}
		wantTracked := map[string]string{
			"alias.mkv":       aliasLink,
			"movies/ep01.mkv": filepath.Join(monitorLink, "movies", "ep01.mkv"),
		}
		if !reflect.DeepEqual(tracked, wantTracked) {
			t.Fatalf("track 逻辑路径 = %v，期望 %v", tracked, wantTracked)
		}
		if _, ok := res.Snapshot["escape.mkv"]; ok {
			t.Fatalf("Snapshot 不应包含越界 escape.mkv: %v", res.Snapshot)
		}
		if _, ok := res.Snapshot[".hidden/skip.mkv"]; ok {
			t.Fatalf("Snapshot 不应包含忽略目录文件 .hidden/skip.mkv: %v", res.Snapshot)
		}

		// 直接扫描监控根内的符号链接子目录也应还原回该子目录的逻辑路径。
		subTracked := make(map[string]string)
		subRes, err := service.scanRootWithSnapshotAndTrack(context.Background(), rule, subLink, func(rel, localPath, _ string, _ int64) {
			subTracked[rel] = localPath
		})
		if err != nil {
			t.Fatalf("扫描监控根内符号链接子目录失败: %v", err)
		}
		if subRes.Accepted != 1 {
			t.Fatalf("子目录 Accepted = %d，期望 1", subRes.Accepted)
		}
		wantSubTracked := map[string]string{
			"movies-link/ep01.mkv": filepath.Join(subLink, "ep01.mkv"),
		}
		if !reflect.DeepEqual(subTracked, wantSubTracked) {
			t.Fatalf("子目录 track 逻辑路径 = %v，期望 %v", subTracked, wantSubTracked)
		}

		// 验证 osWatchModeDetector.WatchDirectoryCount 对符号链接监控根统计正确目录数（monitorLink + movies）。
		detector := &osWatchModeDetector{}
		dirCount, err := detector.WatchDirectoryCount(context.Background(), rule)
		if err != nil {
			t.Fatalf("WatchDirectoryCount 失败: %v", err)
		}
		if dirCount != 2 {
			t.Fatalf("WatchDirectoryCount = %d，期望 2（monitorLink + movies）", dirCount)
		}

		// 验证 watchMultiplexer 为符号链接监控根正确递归注册逻辑路径。
		mux := newWatchMultiplexer(service, nil)
		t.Cleanup(func() { _ = mux.Close() })
		sub, err := mux.Register(context.Background(), rule, nil, nil)
		if err != nil {
			t.Fatalf("watchMultiplexer.Register 失败: %v", err)
		}
		if got := mux.WatchedDirectoryCount(); got != 2 {
			t.Fatalf("WatchedDirectoryCount = %d，期望 2", got)
		}
		mux.mu.Lock()
		_, hasRoot := sub.dirs[canonicalWatchDirKey(monitorLink)]
		_, hasMovies := sub.dirs[canonicalWatchDirKey(filepath.Join(monitorLink, "movies"))]
		mux.mu.Unlock()
		if !hasRoot || !hasMovies {
			t.Fatalf("watcher 注册的逻辑目录缺失: hasRoot=%v hasMovies=%v dirs=%v", hasRoot, hasMovies, sub.dirs)
		}
	})

	t.Run("simulated_symlink_monitor_root_cross_platform", func(t *testing.T) {
		setupDirectoryUploadServiceTestDB(t)
		clock := &fakeClock{now: time.Unix(850, 0)}

		logicalMonitor := t.TempDir()
		realRoot := t.TempDir()

		// logicalMonitor 拥有 movies 与 only_in_logical（无媒体文件）；
		// realRoot 拥有 movies/ep01.mkv 与 .hidden/skip.mkv（无 only_in_logical）。
		// 若未解析符号链接根并切到 realRoot 遍历，扫描将得到 0 文件、计数与 watcher 会误扫 only_in_logical。
		if err := os.MkdirAll(filepath.Join(logicalMonitor, "movies"), 0o755); err != nil {
			t.Fatalf("创建逻辑 movies 目录失败: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(logicalMonitor, "only_in_logical"), 0o755); err != nil {
			t.Fatalf("创建 only_in_logical 目录失败: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(realRoot, "movies"), 0o755); err != nil {
			t.Fatalf("创建真实 movies 目录失败: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(realRoot, ".hidden"), 0o755); err != nil {
			t.Fatalf("创建真实 .hidden 目录失败: %v", err)
		}
		writeFileWithMtime(t, filepath.Join(realRoot, "movies", "ep01.mkv"), []byte("movie-payload"), clock.Now())
		writeFileWithMtime(t, filepath.Join(realRoot, ".hidden", "skip.mkv"), []byte("hidden-payload"), clock.Now())

		cleanLogical := filepath.Clean(logicalMonitor)
		resolvedRealRoot, err := filepath.EvalSymlinks(realRoot)
		if err != nil {
			t.Fatalf("EvalSymlinks(realRoot) 失败: %v", err)
		}
		resolvedRealRoot = filepath.Clean(resolvedRealRoot)

		prevLstat := lstatFile
		lstatFile = func(path string) (os.FileInfo, error) {
			info, err := prevLstat(path)
			if err != nil {
				return nil, err
			}
			if filepath.Clean(path) == cleanLogical {
				return symlinkModeFileInfo{FileInfo: info}, nil
			}
			return info, nil
		}
		t.Cleanup(func() { lstatFile = prevLstat })

		prevEval := evalSymlinks
		evalSymlinks = func(path string) (string, error) {
			clean := filepath.Clean(path)
			if clean == cleanLogical {
				return resolvedRealRoot, nil
			}
			if rel, relErr := filepath.Rel(cleanLogical, clean); relErr == nil &&
				rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
				return filepath.Join(resolvedRealRoot, rel), nil
			}
			return prevEval(path)
		}
		t.Cleanup(func() { evalSymlinks = prevEval })

		_, rule := createDirectoryUploadRuleForTest(t, logicalMonitor)
		service := NewService(ServiceOptions{Now: clock.Now})
		t.Cleanup(service.Stop)

		tracked := make(map[string]string)
		res, err := service.scanRootWithSnapshotAndTrack(context.Background(), rule, logicalMonitor, func(rel, localPath, _ string, _ int64) {
			tracked[rel] = localPath
		})
		if err != nil {
			t.Fatalf("模拟符号链接监控根扫描失败: %v", err)
		}
		if res.Accepted != 1 {
			t.Fatalf("Accepted = %d，期望 1，snapshot=%v", res.Accepted, res.Snapshot)
		}
		wantPath := filepath.Join(logicalMonitor, "movies", "ep01.mkv")
		if got := tracked["movies/ep01.mkv"]; got != wantPath {
			t.Fatalf("track 逻辑路径 = %q，期望 %q", got, wantPath)
		}
		if _, ok := res.Snapshot["movies/ep01.mkv"]; !ok {
			t.Fatalf("Snapshot 缺少 movies/ep01.mkv: %v", res.Snapshot)
		}

		detector := &osWatchModeDetector{}
		dirCount, err := detector.WatchDirectoryCount(context.Background(), rule)
		if err != nil {
			t.Fatalf("WatchDirectoryCount 失败: %v", err)
		}
		if dirCount != 2 {
			t.Fatalf("WatchDirectoryCount = %d，期望 2（仅统计 realRoot 下的根与 movies）", dirCount)
		}

		mux := newWatchMultiplexer(service, nil)
		t.Cleanup(func() { _ = mux.Close() })
		sub, err := mux.Register(context.Background(), rule, nil, nil)
		if err != nil {
			t.Fatalf("watchMultiplexer.Register 失败: %v", err)
		}
		if got := mux.WatchedDirectoryCount(); got != 2 {
			t.Fatalf("WatchedDirectoryCount = %d，期望 2", got)
		}
		mux.mu.Lock()
		_, hasRoot := sub.dirs[canonicalWatchDirKey(logicalMonitor)]
		_, hasMovies := sub.dirs[canonicalWatchDirKey(filepath.Join(logicalMonitor, "movies"))]
		_, hasOnlyInLogical := sub.dirs[canonicalWatchDirKey(filepath.Join(logicalMonitor, "only_in_logical"))]
		mux.mu.Unlock()
		if !hasRoot || !hasMovies || hasOnlyInLogical {
			t.Fatalf("watcher 注册目录异常: hasRoot=%v hasMovies=%v hasOnlyInLogical=%v dirs=%v", hasRoot, hasMovies, hasOnlyInLogical, sub.dirs)
		}

		// 校验 mapWalkedPathToLogical 边界映射行为。
		if got, err := mapWalkedPathToLogical(cleanLogical, cleanLogical, filepath.Join(cleanLogical, "a.mkv")); err != nil || got != filepath.Join(cleanLogical, "a.mkv") {
			t.Fatalf("walkRoot == root 应原样返回: got=%q err=%v", got, err)
		}
		if got, err := mapWalkedPathToLogical(cleanLogical, resolvedRealRoot, resolvedRealRoot); err != nil || got != cleanLogical {
			t.Fatalf("walkRoot 根路径应映射回逻辑根: got=%q err=%v", got, err)
		}
		if _, err := mapWalkedPathToLogical(cleanLogical, resolvedRealRoot, filepath.Dir(resolvedRealRoot)); err == nil {
			t.Fatal("walkRoot 外部路径应被拒绝")
		}
	})
}
