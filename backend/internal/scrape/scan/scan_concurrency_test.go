package scan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func setupScanTestEnv(t *testing.T) {
	t.Helper()
	originalDB, originalLogger, originalSettings := db.Db, helpers.AppLogger, configsettings.SettingsGlobal
	t.Cleanup(func() {
		db.Db, helpers.AppLogger, configsettings.SettingsGlobal = originalDB, originalLogger, originalSettings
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
	configsettings.SettingsGlobal = nil
	configsettings.LoadSettings()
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
		if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), badDir) {
			t.Fatalf("不可读子目录必须上报包含路径与原因的错误，实际：%v", err)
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

	// 回归验证 §4.5 Bug #3：同一扫描器再次执行正常扫描时，resetScanErrors 必须清空上一轮残留错误并返回 nil。
	readLocalDir = origReadDir
	if err := scanner.GetNetFileFiles(); err != nil {
		t.Fatalf("问题恢复后再次调用 GetNetFileFiles 应重置旧错误并返回 nil，实际：%v", err)
	}
}

func TestLocalScanCancelWithNonEmptyPathBufferDoesNotDeadlock(t *testing.T) {
	setupScanTestEnv(t)
	if err := db.Db.Model(&models.Settings{}).Where("1 = 1").Update("v115_api_qps", 1).Error; err != nil {
		t.Fatal(err)
	}
	configsettings.LoadSettings()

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
		if err := s.scanError(); err == nil || !strings.Contains(err.Error(), "failing") {
			t.Fatalf("115 重试耗尽应记录失败目录错误，实际为：%v", err)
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
		if err := s2.scanError(); err != nil {
			t.Fatalf("115 context.Canceled 不应记录分页重试耗尽错误，实际为：%v", err)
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
		if err := s.scanError(); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "/failing") {
			t.Fatalf("百度网盘重试耗尽应记录包含目录与原始原因的错误，实际为：%v", err)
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
		if err := s.scanError(); err == nil || !strings.Contains(err.Error(), "/failing") || !strings.Contains(err.Error(), "network failure") {
			t.Fatalf("OpenList 重试耗尽应记录包含目录与原始原因的错误，实际为：%v", err)
		}
	})
}

func TestCloudScanGetNetFileFilesPropagatesRetryExhaustion(t *testing.T) {
	origRetries, origBackoff := scanPageMaxRetries, scanPageRetryBackoff
	orig115Detail, orig115List := get115ScanPathDetail, list115ScanFilesPage
	origBaiduExists, origBaiduList := checkBaiduPanScanPathExists, listBaiduPanScanFilesPage
	origOpenlistExists, origOpenlistList := checkOpenlistScanPathExists, listOpenlistScanFilesPage
	t.Cleanup(func() {
		scanPageMaxRetries, scanPageRetryBackoff = origRetries, origBackoff
		get115ScanPathDetail, list115ScanFilesPage = orig115Detail, orig115List
		checkBaiduPanScanPathExists, listBaiduPanScanFilesPage = origBaiduExists, origBaiduList
		checkOpenlistScanPathExists, listOpenlistScanFilesPage = origOpenlistExists, origOpenlistList
	})

	type providerSpec struct {
		name      string
		setupRoot func(rootID string)
		newScan   func(ctx context.Context, sp *models.ScrapePath) interface{ GetNetFileFiles() error }
		source    models.SourceType
		rootID    string
		badID     string
		goodID    string
		upstream  error
	}

	err115 := errors.New("115 list timeout")
	errBaidu := errors.New("baidu list 500")
	errOpenlist := errors.New("openlist network down")

	providers := []providerSpec{
		{
			name:   "115",
			source: models.SourceType115,
			rootID: "root-cid",
			badID:  "bad-cid",
			goodID: "good-cid",
			setupRoot: func(rootID string) {
				get115ScanPathDetail = func(_ context.Context, _ *v115open.OpenClient, pathID string) (*v115open.FileDetail, error) {
					return &v115open.FileDetail{FileId: pathID}, nil
				}
			},
			newScan: func(ctx context.Context, sp *models.ScrapePath) interface{ GetNetFileFiles() error } {
				return New115ScanImpl(sp, nil, ctx)
			},
			upstream: err115,
		},
		{
			name:   "baidupan",
			source: models.SourceTypeBaiduPan,
			rootID: "/root",
			badID:  "/root/bad",
			goodID: "/root/good",
			setupRoot: func(_ string) {
				checkBaiduPanScanPathExists = func(_ context.Context, _ *baidupan.Client, _ string) (bool, error) {
					return true, nil
				}
			},
			newScan: func(ctx context.Context, sp *models.ScrapePath) interface{ GetNetFileFiles() error } {
				return NewBaiduPanScanImpl(sp, nil, ctx)
			},
			upstream: errBaidu,
		},
		{
			name:   "openlist",
			source: models.SourceTypeOpenList,
			rootID: "/root",
			badID:  "/root/bad",
			goodID: "/root/good",
			setupRoot: func(_ string) {
				checkOpenlistScanPathExists = func(_ context.Context, _ *openlist.Client, _ string) error {
					return nil
				}
			},
			newScan: func(ctx context.Context, sp *models.ScrapePath) interface{ GetNetFileFiles() error } {
				return NewOpenlistScanImpl(sp, nil, ctx)
			},
			upstream: errOpenlist,
		},
	}

	modes := []struct {
		name        string
		mode        string
		wantErr     bool
		wantErrPath bool
		wantSaved   int
	}{
		{name: "root_exhaustion_returns_error", mode: "root_fail", wantErr: true, wantErrPath: true, wantSaved: 0},
		{name: "bad_subdir_fails_while_healthy_sibling_saves", mode: "partial_fail", wantErr: true, wantErrPath: true, wantSaved: 1},
		{name: "transient_failure_recovers_within_retries", mode: "transient_recover", wantErr: false, wantSaved: 1},
	}

	for _, p := range providers {
		for _, m := range modes {
			t.Run(p.name+"/"+m.name, func(t *testing.T) {
				setupScanTestEnv(t)
				scanPageMaxRetries = 2
				scanPageRetryBackoff = time.Millisecond
				p.setupRoot(p.rootID)

				var rootCalls atomic.Int32
				switch p.source {
				case models.SourceType115:
					list115ScanFilesPage = func(_ context.Context, _ *v115open.OpenClient, parentID string, _, _ int) (*v115open.FileListResp, error) {
						switch m.mode {
						case "root_fail":
							return nil, p.upstream
						case "transient_recover":
							if rootCalls.Add(1) == 1 {
								return nil, p.upstream
							}
							return &v115open.FileListResp{
								RespBaseBool: v115open.RespBaseBool[[]v115open.File]{Data: []v115open.File{
									{FileId: "vid-1", PickCode: "pk-1", FileName: "movie.mkv", FileCategory: v115open.TypeFile, Aid: "1", FileSize: 100},
								}},
								PathStr: "/root",
								Count:   1,
							}, nil
						default:
							switch parentID {
							case p.rootID:
								return &v115open.FileListResp{
									RespBaseBool: v115open.RespBaseBool[[]v115open.File]{Data: []v115open.File{
										{FileId: p.badID, FileName: "bad", FileCategory: v115open.TypeDir, Aid: "1"},
										{FileId: p.goodID, FileName: "good", FileCategory: v115open.TypeDir, Aid: "1"},
									}},
									PathStr: "/root",
									Count:   2,
								}, nil
							case p.badID:
								return nil, p.upstream
							case p.goodID:
								return &v115open.FileListResp{
									RespBaseBool: v115open.RespBaseBool[[]v115open.File]{Data: []v115open.File{
										{FileId: "vid-good", PickCode: "pk-good", FileName: "movie.mkv", FileCategory: v115open.TypeFile, Aid: "1", FileSize: 100},
									}},
									PathStr: "/root/good",
									Count:   1,
								}, nil
							}
						}
						return &v115open.FileListResp{}, nil
					}
				case models.SourceTypeBaiduPan:
					listBaiduPanScanFilesPage = func(_ context.Context, _ *baidupan.Client, parentPath string, _ int, _ int32, _ int32, _ int32) ([]*baidupan.FileInfo, error) {
						switch m.mode {
						case "root_fail":
							return nil, p.upstream
						case "transient_recover":
							if rootCalls.Add(1) == 1 {
								return nil, p.upstream
							}
							return []*baidupan.FileInfo{
								{FsId: 101, ServerFilename: "movie.mkv", Size: 100, IsDir: 0},
							}, nil
						default:
							switch parentPath {
							case p.rootID:
								return []*baidupan.FileInfo{
									{FsId: 1, ServerFilename: "bad", IsDir: 1},
									{FsId: 2, ServerFilename: "good", IsDir: 1},
								}, nil
							case p.badID:
								return nil, p.upstream
							case p.goodID:
								return []*baidupan.FileInfo{
									{FsId: 102, ServerFilename: "movie.mkv", Size: 100, IsDir: 0},
								}, nil
							}
						}
						return nil, nil
					}
				case models.SourceTypeOpenList:
					listOpenlistScanFilesPage = func(_ context.Context, _ *openlist.Client, path string, _ int, _ int) (*openlist.FileListResp, error) {
						switch m.mode {
						case "root_fail":
							return nil, p.upstream
						case "transient_recover":
							if rootCalls.Add(1) == 1 {
								return nil, p.upstream
							}
							return &openlist.FileListResp{
								Content: []openlist.FileListItemInfo{
									{Name: "movie.mkv", Size: 100, IsDir: false},
								},
							}, nil
						default:
							switch path {
							case p.rootID:
								return &openlist.FileListResp{
									Content: []openlist.FileListItemInfo{
										{Name: "bad", IsDir: true},
										{Name: "good", IsDir: true},
									},
								}, nil
							case p.badID:
								return nil, p.upstream
							case p.goodID:
								return &openlist.FileListResp{
									Content: []openlist.FileListItemInfo{
										{Name: "movie.mkv", Size: 100, IsDir: false},
									},
								}, nil
							}
						}
						return &openlist.FileListResp{}, nil
					}
				}

				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				sp := &models.ScrapePath{
					ID:           1,
					SourceType:   p.source,
					SourcePath:   p.rootID,
					SourcePathId: p.rootID,
					MediaType:    models.MediaTypeMovie,
					VideoExtList: []string{".mkv"},
				}
				scanner := p.newScan(ctx, sp)
				done := make(chan error, 1)
				go func() {
					done <- scanner.GetNetFileFiles()
				}()

				var err error
				select {
				case err = <-done:
				case <-ctx.Done():
					t.Fatalf("%s/%s 扫描未在超时内完成", p.name, m.name)
				}
				// 触发 s.ctx.Done() 清理 GetNetFileFiles() 内部的取消监听协程。
				cancel()

				if m.wantErr {
					if err == nil {
						t.Fatalf("期望返回非 nil 扫描错误，实际为 nil")
					}
					if !errors.Is(err, p.upstream) {
						t.Fatalf("返回错误未保留原始失败原因：%v", err)
					}
					wantDir := p.rootID
					if m.mode == "partial_fail" {
						wantDir = p.badID
					}
					if m.wantErrPath && !strings.Contains(err.Error(), wantDir) {
						t.Fatalf("错误信息 %q 未包含失败目录 %q", err.Error(), wantDir)
					}
				} else if err != nil {
					t.Fatalf("期望扫描恢复成功，实际返回错误：%v", err)
				}

				var scanned []models.ScrapeMediaFile
				if dbErr := db.Db.Find(&scanned).Error; dbErr != nil {
					t.Fatal(dbErr)
				}
				if len(scanned) != m.wantSaved {
					t.Fatalf("入库文件数 = %d，期望 %d：%+v", len(scanned), m.wantSaved, scanned)
				}
				if m.wantSaved == 1 && scanned[0].VideoFilename != "movie.mkv" {
					t.Fatalf("正常目录文件未正确入库：%+v", scanned[0])
				}
			})
		}
	}
}

func TestCloudScanWorkerLifecycleAndOpenListContext(t *testing.T) {
	t.Run("zero_thread_count_does_not_deadlock_and_no_drainer_leak", func(t *testing.T) {
		setupScanTestEnv(t)
		if err := db.Db.Model(&models.Settings{}).Where("1 = 1").Update("v115_api_qps", 0).Error; err != nil {
			t.Fatal(err)
		}
		configsettings.LoadSettings()

		orig115Detail, orig115List := get115ScanPathDetail, list115ScanFilesPage
		origBaiduExists, origBaiduList := checkBaiduPanScanPathExists, listBaiduPanScanFilesPage
		origOpenlistExists, origOpenlistList := checkOpenlistScanPathExists, listOpenlistScanFilesPage
		t.Cleanup(func() {
			get115ScanPathDetail, list115ScanFilesPage = orig115Detail, orig115List
			checkBaiduPanScanPathExists, listBaiduPanScanFilesPage = origBaiduExists, origBaiduList
			checkOpenlistScanPathExists, listOpenlistScanFilesPage = origOpenlistExists, origOpenlistList
		})

		get115ScanPathDetail = func(_ context.Context, _ *v115open.OpenClient, pathID string) (*v115open.FileDetail, error) {
			return &v115open.FileDetail{FileId: pathID}, nil
		}
		list115ScanFilesPage = func(_ context.Context, _ *v115open.OpenClient, _ string, _, _ int) (*v115open.FileListResp, error) {
			return &v115open.FileListResp{PathStr: "/root", Count: 0}, nil
		}
		checkBaiduPanScanPathExists = func(_ context.Context, _ *baidupan.Client, _ string) (bool, error) {
			return true, nil
		}
		listBaiduPanScanFilesPage = func(_ context.Context, _ *baidupan.Client, _ string, _ int, _ int32, _ int32, _ int32) ([]*baidupan.FileInfo, error) {
			return nil, nil
		}
		checkOpenlistScanPathExists = func(_ context.Context, _ *openlist.Client, _ string) error {
			return nil
		}
		listOpenlistScanFilesPage = func(_ context.Context, _ *openlist.Client, _ string, _ int, _ int) (*openlist.FileListResp, error) {
			return &openlist.FileListResp{}, nil
		}

		// 使用不会被取消的 context 连续运行多轮，验证不会因 threadCount<=0 死锁，也不会泄漏 drainer 协程。
		neverCanceledCtx := context.Background()
		runOnce := func(name string, scanner interface{ GetNetFileFiles() error }) {
			done := make(chan error, 1)
			go func() { done <- scanner.GetNetFileFiles() }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("%s GetNetFileFiles failed: %v", name, err)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("%s threadCount<=0 导致扫描死锁", name)
			}
		}

		// 预热一轮后记录基线协程数
		runOnce("115-warmup", New115ScanImpl(&models.ScrapePath{ID: 1, SourceType: models.SourceType115, SourcePath: "/root", SourcePathId: "root"}, nil, neverCanceledCtx))
		runtime.GC()
		time.Sleep(20 * time.Millisecond)
		baseGoroutines := runtime.NumGoroutine()

		const iterations = 15
		for range iterations {
			runOnce("115", New115ScanImpl(&models.ScrapePath{ID: 1, SourceType: models.SourceType115, SourcePath: "/root", SourcePathId: "root"}, nil, neverCanceledCtx))
			runOnce("baidupan", NewBaiduPanScanImpl(&models.ScrapePath{ID: 2, SourceType: models.SourceTypeBaiduPan, SourcePath: "/root", SourcePathId: "/root"}, nil, neverCanceledCtx))
			runOnce("openlist", NewOpenlistScanImpl(&models.ScrapePath{ID: 3, SourceType: models.SourceTypeOpenList, SourcePath: "/root", SourcePathId: "/root"}, nil, neverCanceledCtx))
		}

		runtime.GC()
		time.Sleep(50 * time.Millisecond)
		afterGoroutines := runtime.NumGoroutine()
		if afterGoroutines-baseGoroutines >= iterations {
			t.Fatalf("云盘扫描存在协程泄漏：baseline=%d after=%d（运行了 %d 轮 x 3 提供方）", baseGoroutines, afterGoroutines, iterations)
		}
	})

	t.Run("openlist_root_check_respects_context_cancel", func(t *testing.T) {
		setupScanTestEnv(t)
		oldOpenListLog := helpers.OpenListLog
		helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
		t.Cleanup(func() { helpers.OpenListLog = oldOpenListLog })

		reqStarted := make(chan struct{})
		releaseServer := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/fs/get" {
				select {
				case <-reqStarted:
				default:
					close(reqStarted)
				}
				select {
				case <-r.Context().Done():
				case <-releaseServer:
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"total":0,"content":[]}}`)
		}))
		defer func() {
			close(releaseServer)
			server.Close()
		}()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		client := openlist.NewClient(0, server.URL, "user", "pass", "test-token")
		scanner := NewOpenlistScanImpl(&models.ScrapePath{
			ID:           1,
			SourceType:   models.SourceTypeOpenList,
			SourcePath:   "/root",
			SourcePathId: "/root",
		}, client, ctx)

		done := make(chan error, 1)
		go func() { done <- scanner.GetNetFileFiles() }()

		select {
		case <-reqStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("未收到 OpenList /api/fs/get 请求")
		}
		cancel()

		select {
		case err := <-done:
			if err == nil {
				t.Fatal("上下文取消后 GetNetFileFiles 应返回错误")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("OpenList 根目录检查未传递 s.ctx，取消后未及时退出")
		}
	})

	t.Run("direct_runWorkers_nonpositive_threads_and_workers_wait", func(t *testing.T) {
		setupScanTestEnv(t)
		for _, tc := range []int{-1, 0} {
			base := &scanBaseImpl{
				ctx:        t.Context(),
				scrapePath: &models.ScrapePath{SourcePath: "/root", SourcePathId: "/root"},
			}
			var processed atomic.Int32
			err := base.runWorkers(tc, "/root", func(_ int, _ string) bool {
				defer base.wg.Done()
				processed.Add(1)
				return true
			})
			if err != nil {
				t.Fatalf("runWorkers(%d) failed: %v", tc, err)
			}
			if processed.Load() != 1 {
				t.Fatalf("runWorkers(%d) processed = %d, want 1", tc, processed.Load())
			}
		}
	})
}

func TestRunWorkersCancelOnStartupNoRace(t *testing.T) {
	setupScanTestEnv(t)

	for iter := range 200 {
		ctx, cancel := context.WithCancel(t.Context())
		if iter%2 == 0 {
			cancel()
		}
		base := &scanBaseImpl{
			ctx:        ctx,
			scrapePath: &models.ScrapePath{SourcePath: "/root", SourcePathId: "/root"},
			pathBuffer: []string{"stale-entry"},
		}
		if iter%2 == 1 {
			go cancel()
		}
		done := make(chan error, 1)
		go func() {
			done <- base.runWorkers(2, "/root", func(_ int, _ string) bool {
				defer base.wg.Done()
				return true
			})
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("第 %d 轮 runWorkers 返回意外错误：%v", iter, err)
			}
		case <-time.After(3 * time.Second):
			cancel()
			t.Fatalf("第 %d 轮启动即取消导致 runWorkers 挂死", iter)
		}
		cancel()
	}
}

func TestCloudScanPersistsPOSIXPathsOnWindows(t *testing.T) {
	t.Run("openlist_tvshow_and_movie_persist_posix_paths", func(t *testing.T) {
		origCheck := checkOpenlistScanPathExists
		origList := listOpenlistScanFilesPage
		t.Cleanup(func() {
			checkOpenlistScanPathExists = origCheck
			listOpenlistScanFilesPage = origList
		})

		checkOpenlistScanPathExists = func(_ context.Context, _ *openlist.Client, _ string) error {
			return nil
		}

		t.Run("tvshow_with_season_folder", func(t *testing.T) {
			setupScanTestEnv(t)
			var requestedPaths []string
			var mu sync.Mutex
			listOpenlistScanFilesPage = func(_ context.Context, _ *openlist.Client, p string, _ int, _ int) (*openlist.FileListResp, error) {
				mu.Lock()
				requestedPaths = append(requestedPaths, p)
				mu.Unlock()
				switch p {
				case "/media/tv":
					return &openlist.FileListResp{Content: []openlist.FileListItemInfo{{Name: "Demo Show", IsDir: true}}}, nil
				case "/media/tv/Demo Show":
					return &openlist.FileListResp{Content: []openlist.FileListItemInfo{{Name: "Season 1", IsDir: true}}}, nil
				case "/media/tv/Demo Show/Season 1":
					return &openlist.FileListResp{Content: []openlist.FileListItemInfo{
						{Name: "Demo.Show.S01E01.mkv", Size: 100, IsDir: false},
						{Name: "Demo.Show.S01E01.zh.srt", Size: 10, IsDir: false},
					}}, nil
				default:
					return &openlist.FileListResp{}, nil
				}
			}

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			sp := &models.ScrapePath{
				ID:           1,
				SourceType:   models.SourceTypeOpenList,
				MediaType:    models.MediaTypeTvShow,
				SourcePath:   "/media/tv",
				SourcePathId: "/media/tv",
				VideoExtList: []string{".mkv"},
			}
			scanner := NewOpenlistScanImpl(sp, nil, ctx)
			if err := scanner.GetNetFileFiles(); err != nil {
				t.Fatalf("OpenList TV scan failed: %v", err)
			}

			var scanned []models.ScrapeMediaFile
			if err := db.Db.Find(&scanned).Error; err != nil {
				t.Fatal(err)
			}
			if len(scanned) != 1 {
				t.Fatalf("scanned count = %d, want 1", len(scanned))
			}
			mf := scanned[0]
			if mf.TvshowPath != "/media/tv/Demo Show" || mf.TvshowPathId != "/media/tv/Demo Show" {
				t.Fatalf("unexpected TvshowPath/Id: path=%q id=%q", mf.TvshowPath, mf.TvshowPathId)
			}
			if mf.Path != "/media/tv/Demo Show/Season 1" || mf.PathId != "/media/tv/Demo Show/Season 1" {
				t.Fatalf("unexpected Season Path/Id: path=%q id=%q", mf.Path, mf.PathId)
			}
			if mf.VideoFileId != "/media/tv/Demo Show/Season 1/Demo.Show.S01E01.mkv" {
				t.Fatalf("unexpected VideoFileId: %q", mf.VideoFileId)
			}
			for _, field := range []string{mf.Path, mf.PathId, mf.TvshowPath, mf.TvshowPathId, mf.VideoFileId, mf.SubtitleFileJson} {
				if strings.Contains(field, `\`) {
					t.Fatalf("persisted cloud field contains backslash: %q", field)
				}
			}
		})

		t.Run("movie_direct_child_dir", func(t *testing.T) {
			setupScanTestEnv(t)
			listOpenlistScanFilesPage = func(_ context.Context, _ *openlist.Client, p string, _ int, _ int) (*openlist.FileListResp, error) {
				switch p {
				case "/media":
					return &openlist.FileListResp{Content: []openlist.FileListItemInfo{{Name: "Incoming", IsDir: true}}}, nil
				case "/media/Incoming":
					return &openlist.FileListResp{Content: []openlist.FileListItemInfo{{Name: "Avatar.2009.mkv", Size: 200, IsDir: false}}}, nil
				default:
					return &openlist.FileListResp{}, nil
				}
			}

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			sp := &models.ScrapePath{
				ID:           2,
				SourceType:   models.SourceTypeOpenList,
				MediaType:    models.MediaTypeMovie,
				SourcePath:   "/media",
				SourcePathId: "/media",
				VideoExtList: []string{".mkv"},
			}
			scanner := NewOpenlistScanImpl(sp, nil, ctx)
			if err := scanner.GetNetFileFiles(); err != nil {
				t.Fatalf("OpenList movie scan failed: %v", err)
			}

			var scanned []models.ScrapeMediaFile
			if err := db.Db.Find(&scanned).Error; err != nil {
				t.Fatal(err)
			}
			if len(scanned) != 1 {
				t.Fatalf("scanned count = %d, want 1", len(scanned))
			}
			mf := scanned[0]
			if mf.Path != "/media/Incoming" || mf.PathId != "/media/Incoming" || mf.VideoFileId != "/media/Incoming/Avatar.2009.mkv" {
				t.Fatalf("unexpected movie POSIX paths: path=%q pathId=%q videoId=%q", mf.Path, mf.PathId, mf.VideoFileId)
			}
		})
	})

	t.Run("extract_season_episode_normalizes_all_cloud_sources", func(t *testing.T) {
		for _, tc := range []struct {
			name           string
			sourceType     models.SourceType
			sourcePath     string
			tvshowPath     string
			tvshowPathID   string
			wantPath       string
			wantPathID     string
			wantTvshowPath string
			wantTvshowID   string
		}{
			{
				name:           "openlist_backslashes",
				sourceType:     models.SourceTypeOpenList,
				sourcePath:     "/media/tv",
				tvshowPath:     `\media\tv\ShowA\Season 2`,
				tvshowPathID:   `\media\tv\ShowA\Season 2`,
				wantPath:       "/media/tv/ShowA/Season 2",
				wantPathID:     "/media/tv/ShowA/Season 2",
				wantTvshowPath: "/media/tv/ShowA",
				wantTvshowID:   "/media/tv/ShowA",
			},
			{
				name:           "baidupan_posix",
				sourceType:     models.SourceTypeBaiduPan,
				sourcePath:     "/media/tv",
				tvshowPath:     "/media/tv/ShowB/Season 1",
				tvshowPathID:   "/media/tv/ShowB/Season 1",
				wantPath:       "/media/tv/ShowB/Season 1",
				wantPathID:     "/media/tv/ShowB/Season 1",
				wantTvshowPath: "/media/tv/ShowB",
				wantTvshowID:   "/media/tv/ShowB",
			},
			{
				name:           "v115_preserves_cid_and_posix_paths",
				sourceType:     models.SourceType115,
				sourcePath:     "/media/tv",
				tvshowPath:     "media/tv/ShowC/Season 3",
				tvshowPathID:   "cid-season-3",
				wantPath:       "media/tv/ShowC/Season 3",
				wantPathID:     "cid-season-3",
				wantTvshowPath: "media/tv/ShowC",
				wantTvshowID:   "",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				setupScanTestEnv(t)
				base := &scanBaseImpl{
					scrapePath: &models.ScrapePath{
						SourceType:   tc.sourceType,
						VideoExtList: []string{".mkv"},
					},
				}
				mf := &models.ScrapeMediaFile{
					SourceType:    tc.sourceType,
					MediaType:     models.MediaTypeTvShow,
					SourcePath:    tc.sourcePath,
					TvshowPath:    tc.tvshowPath,
					TvshowPathId:  tc.tvshowPathID,
					VideoFilename: "Show.S01E01.mkv",
					SeasonNumber:  -1,
					EpisodeNumber: -1,
				}
				if err := base.ExtractSeasonEpisode(mf); err != nil {
					t.Fatalf("ExtractSeasonEpisode failed: %v", err)
				}
				if mf.Path != tc.wantPath || mf.PathId != tc.wantPathID || mf.TvshowPath != tc.wantTvshowPath || mf.TvshowPathId != tc.wantTvshowID {
					t.Fatalf("got (path=%q, pathId=%q, tvshow=%q, tvshowId=%q), want (%q, %q, %q, %q)",
						mf.Path, mf.PathId, mf.TvshowPath, mf.TvshowPathId,
						tc.wantPath, tc.wantPathID, tc.wantTvshowPath, tc.wantTvshowID)
				}
			})
		}
	})

	t.Run("preserves_whitespace_cloud_names_and_prevents_self_loop", func(t *testing.T) {
		if got := joinScanCloudPath("/movies", " "); got != "/movies/ " {
			t.Fatalf("joinScanCloudPath(\"/movies\", \" \") = %q, want %q", got, "/movies/ ")
		}
		if got := joinScanCloudPath("/movies", "Demo "); got != "/movies/Demo " {
			t.Fatalf("joinScanCloudPath(\"/movies\", \"Demo \") = %q, want %q", got, "/movies/Demo ")
		}
		if got := joinScanCloudPath("/movies/ ", " Avatar.mkv"); got != "/movies/ / Avatar.mkv" {
			t.Fatalf("joinScanCloudPath(\"/movies/ \", \" Avatar.mkv\") = %q, want %q", got, "/movies/ / Avatar.mkv")
		}

		origCheck := checkOpenlistScanPathExists
		origList := listOpenlistScanFilesPage
		t.Cleanup(func() {
			checkOpenlistScanPathExists = origCheck
			listOpenlistScanFilesPage = origList
		})
		checkOpenlistScanPathExists = func(_ context.Context, _ *openlist.Client, _ string) error {
			return nil
		}

		setupScanTestEnv(t)
		var visitCount atomic.Int32
		listOpenlistScanFilesPage = func(_ context.Context, _ *openlist.Client, p string, _ int, _ int) (*openlist.FileListResp, error) {
			if visitCount.Add(1) > 20 {
				t.Errorf("scan loop detected on path %q", p)
				return &openlist.FileListResp{}, nil
			}
			switch p {
			case "/movies":
				return &openlist.FileListResp{Content: []openlist.FileListItemInfo{
					{Name: " ", IsDir: true},
					{Name: "Demo ", IsDir: true},
					{Name: ".", IsDir: true},
					{Name: "", IsDir: true},
				}}, nil
			case "/movies/ ":
				return &openlist.FileListResp{Content: []openlist.FileListItemInfo{
					{Name: " Space.mkv", Size: 100, IsDir: false},
				}}, nil
			case "/movies/Demo ":
				return &openlist.FileListResp{Content: []openlist.FileListItemInfo{
					{Name: "Trailing.mkv", Size: 100, IsDir: false},
				}}, nil
			default:
				return &openlist.FileListResp{}, nil
			}
		}

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		sp := &models.ScrapePath{
			ID:           10,
			SourceType:   models.SourceTypeOpenList,
			MediaType:    models.MediaTypeMovie,
			SourcePath:   "/movies",
			SourcePathId: "/movies",
			VideoExtList: []string{".mkv"},
		}
		scanner := NewOpenlistScanImpl(sp, nil, ctx)
		if err := scanner.GetNetFileFiles(); err != nil {
			t.Fatalf("whitespace cloud scan failed: %v", err)
		}

		var scanned []models.ScrapeMediaFile
		if err := db.Db.Find(&scanned).Error; err != nil {
			t.Fatal(err)
		}
		if len(scanned) != 2 {
			t.Fatalf("expected 2 scanned files, got %d: %+v", len(scanned), scanned)
		}
		gotByVideo := map[string]models.ScrapeMediaFile{}
		for _, item := range scanned {
			gotByVideo[item.VideoFileId] = item
		}
		if f, ok := gotByVideo["/movies/ / Space.mkv"]; !ok || f.Path != "/movies/ " {
			t.Fatalf("space-named folder/file corrupted: %+v", gotByVideo)
		}
		if f, ok := gotByVideo["/movies/Demo /Trailing.mkv"]; !ok || f.Path != "/movies/Demo " {
			t.Fatalf("trailing-space folder corrupted: %+v", gotByVideo)
		}
	})
}
