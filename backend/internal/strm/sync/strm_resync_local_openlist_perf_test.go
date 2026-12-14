//go:build perf

package syncstrm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/cloud/clients"
	"qmediasync/internal/cloud/openlist"
	cloudtypes "qmediasync/internal/cloudkit/types"
	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	notificationmanager "qmediasync/internal/notification/manager"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
	"qmediasync/internal/realtime"
	"qmediasync/internal/transfer"
)

const (
	resyncDefaultTotalFiles   = 20_000
	resyncFilesPerDir         = 50
	resyncOpenListRemoteRoot  = "/media"
	resyncOpenListSubpath     = "/alist"
	resyncFixtureModifiedRFC  = "2024-01-01T00:00:00Z"
	resyncFixtureModifiedMs   = int64(1_704_067_200_000)
	resyncCompareSampleTarget = 1_000
	resyncSwapSamplePerSource = 5
)

type resyncOpenListMockState struct {
	mu          sync.RWMutex
	dirs        []openlist.FileListItemInfo
	filesByDir  map[string][]openlist.FileListItemInfo
	httpLists   atomic.Int64
	httpDetails atomic.Int64
}

func newResyncOpenListMockState(fileCount int) *resyncOpenListMockState {
	dirCount := max((fileCount+resyncFilesPerDir-1)/resyncFilesPerDir, 1)
	dirs := make([]openlist.FileListItemInfo, dirCount)
	filesByDir := make(map[string][]openlist.FileListItemInfo, dirCount)
	for d := range dirCount {
		dirName := fmt.Sprintf("show-%04d", d)
		dirs[d] = openlist.FileListItemInfo{
			Name:     dirName,
			IsDir:    true,
			Modified: resyncFixtureModifiedRFC,
			ID:       fmt.Sprintf("ol-dir-%04d", d),
		}
		filesByDir[resyncOpenListRemoteRoot+"/"+dirName] = make([]openlist.FileListItemInfo, 0, resyncFilesPerDir)
	}
	for i := range fileCount {
		dirIdx := i / resyncFilesPerDir
		dirPath := fmt.Sprintf("%s/show-%04d", resyncOpenListRemoteRoot, dirIdx)
		filesByDir[dirPath] = append(filesByDir[dirPath], openlist.FileListItemInfo{
			Name:     fmt.Sprintf("video-%05d.mkv", i),
			Size:     1 << 20,
			IsDir:    false,
			Modified: resyncFixtureModifiedRFC,
			Sign:     fmt.Sprintf("sig-secret-fixture-%05d", i),
			ID:       fmt.Sprintf("ol-file-%05d", i),
		})
	}
	return &resyncOpenListMockState{
		dirs:       dirs,
		filesByDir: filesByDir,
	}
}

func (s *resyncOpenListMockState) swapExtension(fileIdx int, newName string) {
	dirIdx := fileIdx / resyncFilesPerDir
	posInDir := fileIdx % resyncFilesPerDir
	dirPath := fmt.Sprintf("%s/show-%04d", resyncOpenListRemoteRoot, dirIdx)
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := s.filesByDir[dirPath]
	if posInDir >= 0 && posInDir < len(entries) {
		entries[posInDir].Name = newName
	}
}

func newResyncOpenListMockServer(t *testing.T, state *resyncOpenListMockState) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		apiPath := strings.TrimPrefix(r.URL.Path, resyncOpenListSubpath)
		var payload struct {
			Path    string `json:"path"`
			Page    int    `json:"page"`
			PerPage int    `json:"per_page"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		state.mu.RLock()
		defer state.mu.RUnlock()
		switch apiPath {
		case "/api/fs/get":
			state.httpDetails.Add(1)
			if payload.Path == resyncOpenListRemoteRoot {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 200,
					"data": openlist.FileDetail{
						Name:     "media",
						IsDir:    true,
						Modified: resyncFixtureModifiedRFC,
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 500, "message": "not found"})
		case "/api/fs/list":
			state.httpLists.Add(1)
			var entries []openlist.FileListItemInfo
			if payload.Path == resyncOpenListRemoteRoot {
				entries = state.dirs
			} else {
				entries = state.filesByDir[payload.Path]
			}
			page := max(payload.Page, 1)
			perPage := payload.PerPage
			if perPage <= 0 {
				perPage = resyncFilesPerDir
			}
			start := (page - 1) * perPage
			var slice []openlist.FileListItemInfo
			if start < len(entries) {
				end := min(start+perPage, len(entries))
				slice = entries[start:end]
			} else {
				slice = []openlist.FileListItemInfo{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"data": openlist.FileListResp{
					Content: slice,
					Total:   int64(len(entries)),
				},
			})
		default:
			http.Error(w, "unexpected openlist endpoint: "+r.URL.Path, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

type resyncPhaseMetrics struct {
	GenerationMs    float64
	LedgerTailMs    float64
	TotalMs         float64
	SQLCount        int64
	TxCount         int64
	TxRollbackCount int64
	TxCumulativeMs  float64
	SQLCumulativeMs float64
	NewSTRM         int
	FilesPerSec     float64
	SQLErrors       perftest.ErrorStats
}

func seedLocalResyncFixture(
	t *testing.T,
	syncPath *models.SyncPath,
	sourceRoot string,
	targetRoot string,
	fileCount int,
) ([]*SyncFileCache, int) {
	t.Helper()
	dirCount := max((fileCount+resyncFilesPerDir-1)/resyncFilesPerDir, 1)
	for d := range dirCount {
		dirName := fmt.Sprintf("show-%04d", d)
		if err := os.MkdirAll(filepath.Join(sourceRoot, dirName), 0o755); err != nil {
			t.Fatalf("mkdir local source dir failed: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(targetRoot, dirName), 0o755); err != nil {
			t.Fatalf("mkdir local target dir failed: %v", err)
		}
	}

	builder := NewStrmContentBuilder(models.SourceTypeLocal, "", 0, nil)
	caches := make([]*SyncFileCache, fileCount)
	ledgerRows := make([]models.SyncFile, 0, dirCount+fileCount)

	for d := range dirCount {
		dirName := fmt.Sprintf("show-%04d", d)
		dirCache := &SyncFileCache{
			ParentId:   sourceRoot,
			FileName:   dirName,
			FileType:   cloudtypes.TypeDir,
			SourceType: models.SourceTypeLocal,
		}
		localDirPath := dirCache.GetLocalFilePath(targetRoot, sourceRoot)
		ledgerRows = append(ledgerRows, models.SyncFile{
			SourceType:    models.SourceTypeLocal,
			AccountId:     0,
			SyncPathId:    syncPath.ID,
			FileId:        dirCache.GetFileId(),
			ParentId:      sourceRoot,
			RemoteDirPath: sourceRoot,
			FileName:      dirName,
			FileType:      cloudtypes.TypeDir,
			LocalFilePath: models.SyncFileLocalPathForWrite(localDirPath),
			ModifiedAt:    resyncFixtureModifiedMs,
		})
	}

	workerN := min(max(runtime.GOMAXPROCS(0), 2), 8)
	var writeErr atomic.Value
	var wg sync.WaitGroup
	ch := make(chan int, 256)
	for range workerN {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ch {
				dirName := fmt.Sprintf("show-%04d", i/resyncFilesPerDir)
				srcDir := filepath.ToSlash(filepath.Join(sourceRoot, dirName))
				fileName := fmt.Sprintf("video-%05d.mkv", i)
				srcFile := filepath.Join(sourceRoot, dirName, fileName)
				if err := os.WriteFile(srcFile, []byte("vid-data"), 0o644); err != nil {
					writeErr.CompareAndSwap(nil, err)
					return
				}
				sf := &SyncFileCache{
					ParentId:   srcDir,
					Path:       srcDir,
					FileName:   fileName,
					FileType:   cloudtypes.TypeFile,
					FileSize:   8,
					MTime:      resyncFixtureModifiedMs,
					SourceType: models.SourceTypeLocal,
					IsVideo:    true,
				}
				strmPath := sf.GetLocalFilePath(targetRoot, sourceRoot)
				sf.LocalFilePath = strmPath
				content, err := builder.Build(sf)
				if err != nil {
					writeErr.CompareAndSwap(nil, err)
					return
				}
				if err := os.WriteFile(strmPath, []byte(content), 0o644); err != nil {
					writeErr.CompareAndSwap(nil, err)
					return
				}
				caches[i] = sf
			}
		}()
	}
	for i := range fileCount {
		ch <- i
	}
	close(ch)
	wg.Wait()
	if v := writeErr.Load(); v != nil {
		t.Fatalf("seed local resync files failed: %v", v)
	}

	for _, sf := range caches {
		ledgerRows = append(ledgerRows, models.SyncFile{
			SourceType:    models.SourceTypeLocal,
			AccountId:     0,
			SyncPathId:    syncPath.ID,
			FileId:        sf.GetFileId(),
			ParentId:      sf.ParentId,
			RemoteDirPath: sf.GetPath(),
			FileName:      sf.FileName,
			FileSize:      sf.FileSize,
			FileType:      cloudtypes.TypeFile,
			LocalFilePath: models.SyncFileLocalPathForWrite(sf.LocalFilePath),
			ModifiedAt:    sf.MTime,
			IsVideo:       true,
		})
	}
	if err := db.Db.CreateInBatches(&ledgerRows, 500).Error; err != nil {
		t.Fatalf("seed local sync_files ledger failed: %v", err)
	}
	return caches, dirCount
}

func seedOpenListResyncFixture(
	t *testing.T,
	account *models.Account,
	syncPath *models.SyncPath,
	targetRoot string,
	fileCount int,
) ([]*SyncFileCache, int) {
	t.Helper()
	dirCount := max((fileCount+resyncFilesPerDir-1)/resyncFilesPerDir, 1)
	for d := range dirCount {
		dirName := fmt.Sprintf("show-%04d", d)
		if err := os.MkdirAll(filepath.Join(targetRoot, "media", dirName), 0o755); err != nil {
			t.Fatalf("mkdir openlist target dir failed: %v", err)
		}
	}

	builder := NewStrmContentBuilder(models.SourceTypeOpenList, syncPath.StrmBaseUrl, 0, account)
	caches := make([]*SyncFileCache, fileCount)
	ledgerRows := make([]models.SyncFile, 0, dirCount+fileCount)

	for d := range dirCount {
		dirName := fmt.Sprintf("show-%04d", d)
		dirCache := &SyncFileCache{
			ParentId:         resyncOpenListRemoteRoot,
			FileName:         dirName,
			FileType:         cloudtypes.TypeDir,
			SourceType:       models.SourceTypeOpenList,
			OpenlistObjectId: fmt.Sprintf("ol-dir-%04d", d),
		}
		localDirPath := dirCache.GetLocalFilePath(targetRoot, resyncOpenListRemoteRoot)
		ledgerRows = append(ledgerRows, models.SyncFile{
			SourceType:     models.SourceTypeOpenList,
			AccountId:      account.ID,
			SyncPathId:     syncPath.ID,
			FileId:         dirCache.GetFileId(),
			ParentId:       resyncOpenListRemoteRoot,
			RemoteDirPath:  resyncOpenListRemoteRoot,
			FileName:       dirName,
			FileType:       cloudtypes.TypeDir,
			RemoteObjectId: dirCache.OpenlistObjectId,
			LocalFilePath:  models.SyncFileLocalPathForWrite(localDirPath),
			ModifiedAt:     resyncFixtureModifiedMs,
		})
	}

	workerN := min(max(runtime.GOMAXPROCS(0), 2), 8)
	var writeErr atomic.Value
	var wg sync.WaitGroup
	ch := make(chan int, 256)
	for range workerN {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ch {
				dirIdx := i / resyncFilesPerDir
				parentDir := fmt.Sprintf("%s/show-%04d", resyncOpenListRemoteRoot, dirIdx)
				fileName := fmt.Sprintf("video-%05d.mkv", i)
				sf := &SyncFileCache{
					ParentId:         parentDir,
					Path:             parentDir,
					FileName:         fileName,
					FileType:         cloudtypes.TypeFile,
					FileSize:         1 << 20,
					MTime:            resyncFixtureModifiedMs,
					OpenlistSign:     fmt.Sprintf("sig-secret-fixture-%05d", i),
					OpenlistObjectId: fmt.Sprintf("ol-file-%05d", i),
					SourceType:       models.SourceTypeOpenList,
					IsVideo:          true,
				}
				strmPath := sf.GetLocalFilePath(targetRoot, resyncOpenListRemoteRoot)
				sf.LocalFilePath = strmPath
				content, err := builder.Build(sf)
				if err != nil {
					writeErr.CompareAndSwap(nil, err)
					return
				}
				if err := os.WriteFile(strmPath, []byte(content), 0o644); err != nil {
					writeErr.CompareAndSwap(nil, err)
					return
				}
				caches[i] = sf
			}
		}()
	}
	for i := range fileCount {
		ch <- i
	}
	close(ch)
	wg.Wait()
	if v := writeErr.Load(); v != nil {
		t.Fatalf("seed openlist resync files failed: %v", v)
	}

	for _, sf := range caches {
		ledgerRows = append(ledgerRows, models.SyncFile{
			SourceType:     models.SourceTypeOpenList,
			AccountId:      account.ID,
			SyncPathId:     syncPath.ID,
			FileId:         sf.GetFileId(),
			ParentId:       sf.ParentId,
			RemoteDirPath:  sf.GetPath(),
			FileName:       sf.FileName,
			FileSize:       sf.FileSize,
			FileType:       cloudtypes.TypeFile,
			RemoteObjectId: sf.OpenlistObjectId,
			OpenlistSign:   sf.OpenlistSign,
			LocalFilePath:  models.SyncFileLocalPathForWrite(sf.LocalFilePath),
			ModifiedAt:     sf.MTime,
			IsVideo:        true,
		})
	}
	if err := db.Db.CreateInBatches(&ledgerRows, 500).Error; err != nil {
		t.Fatalf("seed openlist sync_files ledger failed: %v", err)
	}
	return caches, dirCount
}

func TestPerfStrmResyncLocalOpenList(t *testing.T) {
	totalFiles := resyncDefaultTotalFiles
	if raw := strings.TrimSpace(os.Getenv("QMS_BENCH_RESYNC_FILES")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 2 {
			totalFiles = n
		}
	}
	localFiles := totalFiles / 2
	openListFiles := totalFiles - localFiles

	prevSettings := configsettings.SettingsGlobal
	prevSnap := configruntime.Current()
	prevConfigDir := helpers.ConfigDir
	prevOpenListLog := helpers.OpenListLog
	prevNotify := notificationmanager.GlobalEnhancedNotificationManager
	prevDownload, prevUpload := transfer.DefaultDownloadQueue, transfer.DefaultUploadQueue

	h := perfdb.OpenProductionBenchDB(t, "strm-resync-local-openlist")
	if err := migration.Migrate(); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	helpers.ConfigDir = t.TempDir()
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	notificationmanager.GlobalEnhancedNotificationManager = nil
	openlist.SetRateLimitConfig(0, openlist.DEFAULT_MAX_RETRIES, openlist.DEFAULT_RETRY_DELAY)

	localSourceRoot := filepath.ToSlash(t.TempDir())
	localTargetRoot := filepath.ToSlash(t.TempDir())
	openListTargetRoot := filepath.ToSlash(t.TempDir())

	olState := newResyncOpenListMockState(openListFiles)
	olSrv := newResyncOpenListMockServer(t, olState)
	olBaseURL := olSrv.URL + resyncOpenListSubpath
	olAccount := models.Account{
		BaseModel:  models.BaseModel{ID: uint(time.Now().UnixNano())},
		SourceType: models.SourceTypeOpenList,
		Name:       "openlist-resync-bench",
		BaseUrl:    olBaseURL,
		Token:      "fixture-token",
	}

	t.Cleanup(func() {
		clients.EvictAccountClient(models.SourceTypeOpenList, olAccount.ID)
		openlist.SetRateLimitConfig(0, openlist.DEFAULT_MAX_RETRIES, openlist.DEFAULT_RETRY_DELAY)
		_ = os.RemoveAll(localSourceRoot)
		_ = os.RemoveAll(localTargetRoot)
		_ = os.RemoveAll(openListTargetRoot)
		configsettings.SettingsGlobal = prevSettings
		if prevSnap.Generation == 0 {
			configruntime.Reset()
		} else {
			configruntime.Publish(prevSnap)
		}
		helpers.ConfigDir = prevConfigDir
		helpers.OpenListLog = prevOpenListLog
		notificationmanager.GlobalEnhancedNotificationManager = prevNotify
		transfer.DefaultDownloadQueue, transfer.DefaultUploadQueue = prevDownload, prevUpload
	})

	_ = db.Db.Where("1 = 1").Delete(&models.Settings{}).Error
	settingsRow := &models.Settings{
		SettingThreads: models.SettingThreads{
			FileDetailThreads:         4,
			FileListPageSize:          500,
			OpenlistQPS:               16,
			OpenlistRetry:             0,
			OpenlistRetryDelaySeconds: 1,
		},
		SettingStrm: models.SettingStrm{
			StrmBaseUrl:       "http://qms.fixture",
			MinVideoSizeBytes: 0,
			VideoExtArr:       []string{".mkv", ".mp4"},
			MetaExtArr:        []string{},
			Cron:              "0 0 * * *",
		},
	}
	settingsRow.SettingStrm = *settingsRow.SettingStrm.EncodeArr()
	configsettings.SettingsGlobal = settingsRow

	localRoot := models.SyncPath{
		SourceType: models.SourceTypeLocal,
		AccountId:  0,
		BaseCid:    localSourceRoot,
		RemotePath: localSourceRoot,
		LocalPath:  localTargetRoot,
		LastSyncAt: resyncFixtureModifiedMs,
	}
	openListRoot := models.SyncPath{
		SourceType: models.SourceTypeOpenList,
		AccountId:  olAccount.ID,
		BaseCid:    resyncOpenListRemoteRoot,
		RemotePath: resyncOpenListRemoteRoot,
		LocalPath:  openListTargetRoot,
		LastSyncAt: resyncFixtureModifiedMs,
		SyncPathStrm: models.SyncPathStrm{
			StrmBaseUrl: olBaseURL,
		},
	}
	for _, row := range []any{settingsRow, &olAccount, &localRoot, &openListRoot} {
		if err := db.Db.Create(row).Error; err != nil {
			t.Fatalf("seed row failed: %v", err)
		}
	}
	configruntime.Reset()
	configsettings.PublishSettingsSnapshot(*settingsRow)

	// Pre-seed 20,000 existing .strm files (10k Local + 10k OpenList) and initial sync_files ledger before timing.
	localCaches, localDirs := seedLocalResyncFixture(t, &localRoot, localSourceRoot, localTargetRoot, localFiles)
	openListCaches, openListDirs := seedOpenListResyncFixture(t, &olAccount, &openListRoot, openListTargetRoot, openListFiles)

	if h.Engine != "sqlite" {
		_ = db.Db.Exec("ANALYZE sync_files").Error
	}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	var totalErrs perftest.DetailedErrorTracker

	runResyncPhase := func(name string, sp *models.SyncPath, expectedFiles int) resyncPhaseMetrics {
		if err := db.Db.First(sp, sp.ID).Error; err != nil {
			t.Fatalf("%s reload syncPath failed: %v", name, err)
		}
		download, upload := transfer.NewDownloadQueue(1), transfer.NewUploadQueue(1)
		transfer.DefaultDownloadQueue, transfer.DefaultUploadQueue = download, upload
		defer func() {
			download.Stop()
			upload.Stop()
		}()

		h.ResetCounters()
		started := time.Now()
		syncer := NewSyncStrmFromSyncPath(sp)
		if syncer == nil {
			t.Fatalf("%s failed to construct SyncStrm", name)
		}
		syncer.Logger.Close()
		syncer.Logger, syncer.ownsLogger = helpers.AppLogger, false
		service := newSyncBackgroundService()
		syncer.backgroundService = service
		defer func() {
			syncer.Cancel()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_ = service.stop(ctx)
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		stopWatch := context.AfterFunc(ctx, func() {
			syncer.Cancel()
			service.cancel()
		})
		defer stopWatch()

		startErr := syncer.Start()
		genDur := time.Since(started)
		download.Stop()
		upload.Stop()
		if startErr != nil {
			totalErrs.RecordError(startErr)
			t.Fatalf("%s syncer.Start failed: %v", name, startErr)
		}

		done := make(chan struct{})
		go func() {
			service.workers.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatalf("%s background ledger timed out", name)
		}
		totalDur := time.Since(started)
		tailDur := totalDur - genDur

		sqlCnt := h.SQL.SQLCount.Load()
		sqlNs := h.SQL.SQLElapsedNs.Load()
		txCnt := h.Tx.TxCount.Load()
		txRollback := h.Tx.TxRollbackCount.Load()
		txNs := h.Tx.TxElapsedNs.Load()
		sqlErrs := h.SQL.Errors.Snapshot()

		var rec models.Sync
		if err := db.Db.First(&rec, syncer.Sync.ID).Error; err != nil {
			t.Fatalf("%s load sync record failed: %v", name, err)
		}
		if rec.Status != models.SyncStatusCompleted || rec.LedgerStatus == nil || *rec.LedgerStatus != realtime.SyncLedgerCompleted || rec.LedgerError != "" {
			totalErrs.RecordError(fmt.Errorf("%s incomplete sync: status=%v ledger=%v err=%s", name, rec.Status, rec.LedgerStatus, rec.LedgerError))
			t.Fatalf("%s incomplete sync record: %+v", name, rec)
		}
		if rec.NewStrm != 0 {
			totalErrs.RecordError(fmt.Errorf("%s expected no-op NewStrm=0, got=%d", name, rec.NewStrm))
			t.Fatalf("%s expected incremental no-op NewStrm=0, got=%d", name, rec.NewStrm)
		}
		if sqlErrs.ErrorCount > 0 {
			for _, sample := range h.SQL.Errors.Samples() {
				totalErrs.RecordError(fmt.Errorf("%s sql: %s", name, sample))
			}
		} else {
			totalErrs.RecordSuccessN(int64(expectedFiles))
		}

		totalMs := float64(totalDur.Nanoseconds()) / 1e6
		return resyncPhaseMetrics{
			GenerationMs:    perftest.Round4(float64(genDur.Nanoseconds()) / 1e6),
			LedgerTailMs:    perftest.Round4(float64(tailDur.Nanoseconds()) / 1e6),
			TotalMs:         perftest.Round4(totalMs),
			SQLCount:        sqlCnt,
			TxCount:         txCnt,
			TxRollbackCount: txRollback,
			TxCumulativeMs:  perftest.Round4(float64(txNs) / 1e6),
			SQLCumulativeMs: perftest.Round4(float64(sqlNs) / 1e6),
			NewSTRM:         rec.NewStrm,
			FilesPerSec:     perftest.Round4(float64(expectedFiles) / (totalMs / 1000.0)),
			SQLErrors:       sqlErrs,
		}
	}

	localMetrics := runResyncPhase("local_resync_noop", &localRoot, localFiles)
	openListMetrics := runResyncPhase("openlist_resync_noop", &openListRoot, openListFiles)

	// Measure per-file CompareExisting latencies across a balanced sample of Local + OpenList STRM files.
	samplePerSource := min(resyncCompareSampleTarget/2, localFiles, openListFiles)
	compareLatNs := make([]int64, 0, samplePerSource*2)
	localBuilder := NewStrmContentBuilder(models.SourceTypeLocal, "", 0, nil)
	openListBuilder := NewStrmContentBuilder(models.SourceTypeOpenList, openListRoot.StrmBaseUrl, 0, &olAccount)

	localStep := max(localFiles/max(samplePerSource, 1), 1)
	for i := 0; i < localFiles && len(compareLatNs) < samplePerSource; i += localStep {
		sf := localCaches[i]
		t0 := time.Now()
		unchanged, reason := localBuilder.CompareExisting(sf.LocalFilePath, sf)
		compareLatNs = append(compareLatNs, time.Since(t0).Nanoseconds())
		if !unchanged {
			t.Fatalf("local CompareExisting expected unchanged for %s: reason=%q", sf.LocalFilePath, reason)
		}
	}
	openListStep := max(openListFiles/max(samplePerSource, 1), 1)
	for i := 0; i < openListFiles && len(compareLatNs) < samplePerSource*2; i += openListStep {
		sf := openListCaches[i]
		t0 := time.Now()
		unchanged, reason := openListBuilder.CompareExisting(sf.LocalFilePath, sf)
		compareLatNs = append(compareLatNs, time.Since(t0).Nanoseconds())
		if !unchanged {
			t.Fatalf("openlist CompareExisting expected unchanged for %s: reason=%q", sf.LocalFilePath, reason)
		}
	}

	// Verify extension-swap (.mkv -> .mp4) detection & rewrite on a small sample for both Local and OpenList.
	swapSample := min(resyncSwapSamplePerSource, localFiles, openListFiles)
	swapCfg := SyncStrmConfig{VideoExt: []string{".mkv", ".mp4"}}
	localSwapSyncer := &SyncStrm{
		Account:    &models.Account{SourceType: models.SourceTypeLocal},
		SourcePath: localSourceRoot,
		TargetPath: localTargetRoot,
		Config:     swapCfg,
		Sync:       &models.Sync{},
	}
	localSwapDriver := NewLocalDriver()
	localSwapDriver.SetSyncStrm(localSwapSyncer)
	localSwapSyncer.SyncDriver = localSwapDriver

	olSwapSyncer := &SyncStrm{
		Account:    &olAccount,
		SourcePath: resyncOpenListRemoteRoot,
		TargetPath: openListTargetRoot,
		Config:     SyncStrmConfig{VideoExt: []string{".mkv", ".mp4"}, StrmBaseUrl: openListRoot.StrmBaseUrl},
		Sync:       &models.Sync{},
	}
	olSwapDriver := NewOpenListDriver(nil)
	olSwapDriver.SetSyncStrm(olSwapSyncer)
	olSwapSyncer.SyncDriver = olSwapDriver

	swappedVerified := 0
	for i := range swapSample {
		// 1. Local .mkv -> .mp4 swap.
		origLocal := localCaches[i]
		mp4LocalName := strings.TrimSuffix(origLocal.FileName, ".mkv") + ".mp4"
		mp4Local := &SyncFileCache{
			ParentId:   origLocal.ParentId,
			Path:       origLocal.Path,
			FileName:   mp4LocalName,
			FileType:   cloudtypes.TypeFile,
			FileSize:   origLocal.FileSize,
			MTime:      origLocal.MTime + 1000,
			SourceType: models.SourceTypeLocal,
			IsVideo:    true,
		}
		if unchanged, reason := localBuilder.CompareExisting(origLocal.LocalFilePath, mp4Local); unchanged || reason == "" {
			t.Fatalf("local extension-swap sample[%d] must trigger rewrite: got (%v, %q)", i, unchanged, reason)
		}
		if err := localSwapSyncer.ProcessStrmFile(mp4Local); err != nil {
			t.Fatalf("local extension-swap ProcessStrmFile[%d] failed: %v", i, err)
		}
		if unchanged, reason := localBuilder.CompareExisting(origLocal.LocalFilePath, mp4Local); !unchanged {
			t.Fatalf("local extension-swap sample[%d] still mismatched after rewrite: %q", i, reason)
		}
		swappedVerified++

		// 2. OpenList .mkv -> .mp4 swap (same sign=, verifying redaction of sign secrets in mismatch reason).
		origOL := openListCaches[i]
		mp4OLName := strings.TrimSuffix(origOL.FileName, ".mkv") + ".mp4"
		olState.swapExtension(i, mp4OLName)
		mp4OL := &SyncFileCache{
			ParentId:         origOL.ParentId,
			Path:             origOL.Path,
			FileName:         mp4OLName,
			FileType:         cloudtypes.TypeFile,
			FileSize:         origOL.FileSize,
			MTime:            origOL.MTime + 1000,
			OpenlistSign:     origOL.OpenlistSign,
			OpenlistObjectId: origOL.OpenlistObjectId,
			SourceType:       models.SourceTypeOpenList,
			IsVideo:          true,
		}
		unchanged, reason := openListBuilder.CompareExisting(origOL.LocalFilePath, mp4OL)
		if unchanged || reason == "" {
			t.Fatalf("openlist extension-swap sample[%d] must trigger rewrite: got (%v, %q)", i, unchanged, reason)
		}
		if strings.Contains(reason, "sign=") || strings.Contains(reason, origOL.OpenlistSign) {
			t.Fatalf("openlist extension-swap reason leaked sign secret: %q", reason)
		}
		if err := olSwapSyncer.ProcessStrmFile(mp4OL); err != nil {
			t.Fatalf("openlist extension-swap ProcessStrmFile[%d] failed: %v", i, err)
		}
		if unchanged, reason := openListBuilder.CompareExisting(origOL.LocalFilePath, mp4OL); !unchanged {
			t.Fatalf("openlist extension-swap sample[%d] still mismatched after rewrite: %q", i, reason)
		}
		swappedVerified++
	}
	if localSwapSyncer.NewStrm != int64(swapSample) || olSwapSyncer.NewStrm != int64(swapSample) {
		t.Fatalf("unexpected extension-swap rewrite counts: local=%d openlist=%d want=%d", localSwapSyncer.NewStrm, olSwapSyncer.NewStrm, swapSample)
	}

	var localLedgerCount, openListLedgerCount int64
	if err := db.Db.Model(&models.SyncFile{}).Where("sync_path_id = ?", localRoot.ID).Count(&localLedgerCount).Error; err != nil || localLedgerCount != int64(localFiles+localDirs) {
		t.Fatalf("local final ledger count=%d want=%d err=%v", localLedgerCount, localFiles+localDirs, err)
	}
	if err := db.Db.Model(&models.SyncFile{}).Where("sync_path_id = ?", openListRoot.ID).Count(&openListLedgerCount).Error; err != nil || openListLedgerCount != int64(openListFiles+openListDirs) {
		t.Fatalf("openlist final ledger count=%d want=%d err=%v", openListLedgerCount, openListFiles+openListDirs, err)
	}

	dbSizeMB := h.DBSizeMB()
	pgTables := perftest.PostgresTableSizesMB(db.Db, "sync_files", "syncs")
	memStats := perftest.SnapshotMem(memBefore)

	totalMs := localMetrics.TotalMs + openListMetrics.TotalMs
	totalSQL := localMetrics.SQLCount + openListMetrics.SQLCount
	totalTx := localMetrics.TxCount + openListMetrics.TxCount
	totalTxRollback := localMetrics.TxRollbackCount + openListMetrics.TxRollbackCount

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "strm-resync-local-openlist",
		Variant:        h.Variant,
		DurationMs:     perftest.Round4(totalMs),
		Throughput:     perftest.Round4(float64(totalFiles) / (totalMs / 1000.0)),
		ThroughputUnit: "files/s",
		LatencyMs:      perftest.ComputeLatency(compareLatNs),
		Errors:         totalErrs.Snapshot(),
		Mem:            memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"skip_default_transaction": h.SkipTx,
			"total_files":              totalFiles,
			"local_files":              localFiles,
			"openlist_files":           openListFiles,
			"sql_count":                totalSQL,
			"tx_count":                 totalTx,
			"tx_rollback_count":        totalTxRollback,
			"db_size_mb":               dbSizeMB,
			"pg_table_sizes_mb":        pgTables,
			"openlist_http_lists":      olState.httpLists.Load(),
			"openlist_http_details":    olState.httpDetails.Load(),
			"compare_sample_count":     len(compareLatNs),
			"extension_swaps_verified": swappedVerified,
			"error_samples":            totalErrs.Samples(),

			"local_noop_generation_ms":     localMetrics.GenerationMs,
			"local_noop_ledger_tail_ms":    localMetrics.LedgerTailMs,
			"local_noop_total_ms":          localMetrics.TotalMs,
			"local_noop_files_per_sec":     localMetrics.FilesPerSec,
			"local_noop_sql_count":         localMetrics.SQLCount,
			"local_noop_tx_count":          localMetrics.TxCount,
			"local_noop_new_strm":          localMetrics.NewSTRM,
			"local_noop_sql_errors":        localMetrics.SQLErrors,
			"openlist_noop_generation_ms":  openListMetrics.GenerationMs,
			"openlist_noop_ledger_tail_ms": openListMetrics.LedgerTailMs,
			"openlist_noop_total_ms":       openListMetrics.TotalMs,
			"openlist_noop_files_per_sec":  openListMetrics.FilesPerSec,
			"openlist_noop_sql_count":      openListMetrics.SQLCount,
			"openlist_noop_tx_count":       openListMetrics.TxCount,
			"openlist_noop_new_strm":       openListMetrics.NewSTRM,
			"openlist_noop_sql_errors":     openListMetrics.SQLErrors,
		},
	})
}
