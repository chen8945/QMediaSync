package scan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"qmediasync/internal/baidupan"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/openlist"
	v115open "qmediasync/internal/v115/openapi"
)

func setupScanTestEnv(t *testing.T) {
	t.Helper()
	originalDB, originalLogger, originalSettings := db.Db, helpers.AppLogger, models.SettingsGlobal
	t.Cleanup(func() {
		db.Db, helpers.AppLogger, models.SettingsGlobal = originalDB, originalLogger, originalSettings
	})
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := testDB.AutoMigrate(&models.Settings{}, &models.ScrapeMediaFile{}); err != nil {
		t.Fatal(err)
	}
	if err := testDB.Create(&models.Settings{FileDetailThreads: 2, FileListPageSize: 100}).Error; err != nil {
		t.Fatal(err)
	}
	db.Db = testDB
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	models.SettingsGlobal = nil
	models.LoadSettings()
}

func TestLocalScanUnreadableSubdirDoesNotHangWaitGroup(t *testing.T) {
	setupScanTestEnv(t)

	root := t.TempDir()
	badDir := filepath.Join(root, "unreadable")
	goodDir := filepath.Join(root, "readable")
	if err := os.MkdirAll(badDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(goodDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goodDir, "movie.mkv"), make([]byte, 16), 0o644); err != nil {
		t.Fatal(err)
	}

	origReadDir := readLocalDir
	readLocalDir = func(name string) ([]os.DirEntry, error) {
		if filepath.Clean(name) == filepath.Clean(badDir) {
			return nil, os.ErrPermission
		}
		return origReadDir(name)
	}
	t.Cleanup(func() { readLocalDir = origReadDir })

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	scanner := NewLocalScanImpl(&models.ScrapePath{
		ID:           1,
		SourceType:   models.SourceTypeLocal,
		SourcePath:   root,
		SourcePathId: root,
		MediaType:    models.MediaTypeMovie,
		VideoExtList: []string{".mkv"},
	}, ctx)

	done := make(chan error, 1)
	go func() {
		done <- scanner.GetNetFileFiles()
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("GetNetFileFiles 返回错误：%v", err)
		}
	case <-ctx.Done():
		t.Fatal("不可读子目录导致本地扫描 WaitGroup 挂死")
	}

	var scanned []models.ScrapeMediaFile
	if err := db.Db.Find(&scanned).Error; err != nil {
		t.Fatal(err)
	}
	if len(scanned) != 1 || scanned[0].VideoFilename != "movie.mkv" {
		t.Fatalf("同级正常目录应完成扫描，实际入库：%+v", scanned)
	}
}

func TestLocalScanCancelWithNonEmptyPathBufferDoesNotDeadlock(t *testing.T) {
	setupScanTestEnv(t)
	if err := db.Db.Model(&models.Settings{}).Where("1 = 1").Update("file_detail_threads", 1).Error; err != nil {
		t.Fatal(err)
	}
	models.LoadSettings()

	root := t.TempDir()
	for i := range 5 {
		if err := os.MkdirAll(filepath.Join(root, fmt.Sprintf("dir-%d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	origReadDir := readLocalDir
	t.Cleanup(func() { readLocalDir = origReadDir })

	for iter := range 20 {
		ctx, cancel := context.WithCancel(t.Context())
		childEntered := make(chan struct{})
		var enteredOnce sync.Once

		readLocalDir = func(name string) ([]os.DirEntry, error) {
			if filepath.Clean(name) == filepath.Clean(root) {
				return origReadDir(name)
			}
			enteredOnce.Do(func() { close(childEntered) })
			<-ctx.Done()
			return nil, ctx.Err()
		}

		scanner := NewLocalScanImpl(&models.ScrapePath{
			ID:           1,
			SourceType:   models.SourceTypeLocal,
			SourcePath:   root,
			SourcePathId: root,
			MediaType:    models.MediaTypeMovie,
			VideoExtList: []string{".mkv"},
		}, ctx)

		done := make(chan error, 1)
		go func() {
			done <- scanner.GetNetFileFiles()
		}()

		select {
		case <-childEntered:
		case <-time.After(2 * time.Second):
			cancel()
			t.Fatalf("第 %d 轮未进入子目录扫描", iter)
		}

		scanner.mu.RLock()
		buffered := len(scanner.pathBuffer)
		scanner.mu.RUnlock()
		if buffered == 0 {
			cancel()
			<-done
			t.Fatalf("第 %d 轮取消前 pathBuffer 应非空", iter)
		}

		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("第 %d 轮 GetNetFileFiles 返回错误：%v", iter, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("第 %d 轮取消时 pathBuffer 非空导致 WaitGroup 死锁", iter)
		}
	}
}

func TestAddPathToTasksWaitGroupOrdering(t *testing.T) {
	originalLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = originalLogger })

	for range 100 {
		ctx, cancel := context.WithCancel(t.Context())
		base := scanBaseImpl{
			ctx:       ctx,
			pathTasks: make(chan string, 1),
		}
		bufCtx, bufCancel := context.WithCancel(ctx)
		var monitorWG sync.WaitGroup
		monitorWG.Go(func() {
			base.bufferMonitor(bufCtx)
		})

		var workers sync.WaitGroup
		for range 4 {
			workers.Go(func() {
				for {
					select {
					case <-ctx.Done():
						return
					case _, ok := <-base.pathTasks:
						if !ok {
							return
						}
						base.wg.Done()
					}
				}
			})
		}

		for i := range 20 {
			base.addPathToTasks(fmt.Sprintf("dir-%d", i))
		}

		done := make(chan struct{})
		go func() {
			base.wg.Wait()
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			cancel()
			bufCancel()
			monitorWG.Wait()
			close(base.pathTasks)
			workers.Wait()
			t.Fatal("WaitGroup 等待超时")
		}
		cancel()
		bufCancel()
		monitorWG.Wait()
		close(base.pathTasks)
		workers.Wait()
	}
}

func TestCloudScanPageLoopBoundedErrorExitAndCancel(t *testing.T) {
	setupScanTestEnv(t)

	origRetries, origBackoff := scanPageMaxRetries, scanPageRetryBackoff
	scanPageMaxRetries = 2
	scanPageRetryBackoff = time.Millisecond
	t.Cleanup(func() {
		scanPageMaxRetries = origRetries
		scanPageRetryBackoff = origBackoff
	})

	orig115 := list115ScanFilesPage
	origBaidu := listBaiduPanScanFilesPage
	origOpenlist := listOpenlistScanFilesPage
	t.Cleanup(func() {
		list115ScanFilesPage = orig115
		listBaiduPanScanFilesPage = origBaidu
		listOpenlistScanFilesPage = origOpenlist
	})

	runWorker := func(t *testing.T, ctx context.Context, pathTasks chan string, wg *sync.WaitGroup, worker func(int)) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(pathTasks)
		}()
		go func() {
			defer close(done)
			worker(0)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("分页错误未能退出，导致 WaitGroup 挂死")
		}
	}

	t.Run("115_bounded_exhaustion_and_canceled", func(t *testing.T) {
		var attempts atomic.Int32
		list115ScanFilesPage = func(_ context.Context, _ *v115open.OpenClient, parentID string, _, _ int) (*v115open.FileListResp, error) {
			attempts.Add(1)
			if parentID == "canceled" {
				return nil, fmt.Errorf("wrapped: %w", context.Canceled)
			}
			return nil, errors.New("upstream 500")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		s := New115ScanImpl(&models.ScrapePath{ID: 1, SourceType: models.SourceType115}, nil, ctx)
		s.pathTasks = make(chan string, 2)
		s.wg.Add(1)
		s.pathTasks <- "failing"
		runWorker(t, ctx, s.pathTasks, &s.wg, s.startPathWorkWithLimiter)
		if got := attempts.Load(); got != int32(scanPageMaxRetries+1) {
			t.Fatalf("115 重试次数 = %d，期望 %d", got, scanPageMaxRetries+1)
		}

		attempts.Store(0)
		s2 := New115ScanImpl(&models.ScrapePath{ID: 1, SourceType: models.SourceType115}, nil, ctx)
		s2.pathTasks = make(chan string, 2)
		s2.wg.Add(1)
		s2.pathTasks <- "canceled"
		runWorker(t, ctx, s2.pathTasks, &s2.wg, s2.startPathWorkWithLimiter)
		if got := attempts.Load(); got != 1 {
			t.Fatalf("115 context.Canceled 应立即退出，实际请求 %d 次", got)
		}
	})

	t.Run("baidupan_bounded_exhaustion", func(t *testing.T) {
		var attempts atomic.Int32
		listBaiduPanScanFilesPage = func(_ context.Context, _ *baidupan.Client, _ string, _ int, _ int32, _ int32, _ int32) ([]*baidupan.FileInfo, error) {
			attempts.Add(1)
			return nil, context.DeadlineExceeded
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		s := NewBaiduPanScanImpl(&models.ScrapePath{ID: 1, SourceType: models.SourceTypeBaiduPan}, nil, ctx)
		s.pathTasks = make(chan string, 2)
		s.wg.Add(1)
		s.pathTasks <- "/failing"
		runWorker(t, ctx, s.pathTasks, &s.wg, s.startPathWorkWithLimiter)
		if got := attempts.Load(); got != int32(scanPageMaxRetries+1) {
			t.Fatalf("百度网盘重试次数 = %d，期望 %d", got, scanPageMaxRetries+1)
		}
	})

	t.Run("openlist_bounded_exhaustion", func(t *testing.T) {
		var attempts atomic.Int32
		listOpenlistScanFilesPage = func(_ context.Context, _ *openlist.Client, _ string, _ int, _ int) (*openlist.FileListResp, error) {
			attempts.Add(1)
			return nil, errors.New("network failure")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		s := NewOpenlistScanImpl(&models.ScrapePath{ID: 1, SourceType: models.SourceTypeOpenList}, nil, ctx)
		s.pathTasks = make(chan string, 2)
		s.wg.Add(1)
		s.pathTasks <- "/failing"
		runWorker(t, ctx, s.pathTasks, &s.wg, s.startPathWorkWithLimiter)
		if got := attempts.Load(); got != int32(scanPageMaxRetries+1) {
			t.Fatalf("OpenList 重试次数 = %d，期望 %d", got, scanPageMaxRetries+1)
		}
	})
}
