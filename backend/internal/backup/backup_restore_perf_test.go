//go:build perf

package backup

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"

	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/db/database"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
)

func parseSecondaryBenchPGConfig(adminDSN, dbName string) (*database.Config, error) {
	pgxCfg, err := pgx.ParseConfig(adminDSN)
	if err != nil {
		return nil, fmt.Errorf("parse QMS_BENCH_PG_ADMIN_DSN failed: %w", err)
	}

	sslMode := ""
	if u, parseErr := url.Parse(adminDSN); parseErr == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		sslMode = strings.TrimSpace(u.Query().Get("sslmode"))
	}
	if sslMode == "" {
		for field := range strings.FieldsSeq(adminDSN) {
			k, v, ok := strings.Cut(field, "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "sslmode") {
				sslMode = strings.Trim(strings.TrimSpace(v), `"'`)
				break
			}
		}
	}
	if sslMode == "" {
		if pgxCfg.TLSConfig == nil {
			sslMode = "disable"
		} else {
			sslMode = "require"
		}
	}

	host := strings.TrimSpace(pgxCfg.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	port := int(pgxCfg.Port)
	if port <= 0 {
		port = 5432
	}

	return &database.Config{
		Host:         host,
		Port:         port,
		User:         pgxCfg.User,
		Password:     pgxCfg.Password,
		DBName:       dbName,
		SSLMode:      sslMode,
		MaxOpenConns: 25,
		MaxIdleConns: 25,
	}, nil
}

func openSecondaryBenchDB(t *testing.T, src *perfdb.Handle, suffix string) *perfdb.Handle {
	t.Helper()
	sqlCounter := &perftest.SQLCounterLogger{}
	h := &perfdb.Handle{
		SQL:     sqlCounter,
		Engine:  src.Engine,
		Variant: src.Variant,
	}
	if src.Engine == "sqlite" {
		dbFile := filepath.Join(t.TempDir(), fmt.Sprintf("qms_backup_restore_%s.db", suffix))
		h.DBFile = dbFile
		conn := db.InitSqlite3(dbFile)
		if src.SkipTx {
			conn.Config.SkipDefaultTransaction = true
		}
		sqlDB, err := conn.DB()
		if err != nil {
			t.Fatalf("open target sqlite sqlDB failed: %v", err)
		}
		txPool := &perftest.TxCounterPool{DB: sqlDB}
		conn.ConnPool, conn.Statement.ConnPool = txPool, txPool
		conn.Config.Logger = sqlCounter
		conn.Logger = sqlCounter
		h.DB = conn
		h.Tx = txPool
		h.SkipTx = conn.Config.SkipDefaultTransaction
		t.Cleanup(func() { _ = sqlDB.Close() })
		return h
	}

	pgDBName := src.PGDBName + "_" + suffix
	h.PGDBName = pgDBName
	cfg, err := parseSecondaryBenchPGConfig(perftest.BenchPGAdminDSN(), pgDBName)
	if err != nil {
		t.Fatalf("%v", err)
	}
	perftest.CreateBenchPostgresDB(t, pgDBName)
	prevDB := db.Db
	if err := db.ConnectPostgres(cfg); err != nil {
		_ = perftest.DropBenchPostgresDB(pgDBName)
		t.Fatalf("ConnectPostgres target (%s) failed: %v", pgDBName, err)
	}
	conn := db.Db
	db.Db = prevDB
	if src.SkipTx {
		conn.Config.SkipDefaultTransaction = true
	}
	sqlDB, err := conn.DB()
	if err != nil {
		db.StopKeepAlive()
		_ = perftest.DropBenchPostgresDB(pgDBName)
		t.Fatalf("target pg sqlDB failed: %v", err)
	}
	txPool := &perftest.TxCounterPool{DB: sqlDB}
	conn.ConnPool, conn.Statement.ConnPool = txPool, txPool
	conn.Config.Logger = sqlCounter
	conn.Logger = sqlCounter
	h.DB = conn
	h.Tx = txPool
	h.SkipTx = conn.Config.SkipDefaultTransaction
	t.Cleanup(func() {
		db.StopKeepAlive()
		_ = sqlDB.Close()
		if err := perftest.DropBenchPostgresDB(pgDBName); err != nil {
			t.Errorf("drop target pg db %s failed: %v", pgDBName, err)
		}
	})
	return h
}

func readArchiveRowTotal(t *testing.T, zipPath string) int64 {
	t.Helper()
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("open backup zip %s failed: %v", zipPath, err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if filepath.Base(f.Name) == logicalManifestFile {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open manifest failed: %v", err)
			}
			defer rc.Close()
			data, err := io.ReadAll(rc)
			if err != nil {
				t.Fatalf("read manifest failed: %v", err)
			}
			var m logicalManifest
			if err := json.Unmarshal(data, &m); err != nil {
				t.Fatalf("unmarshal manifest failed: %v", err)
			}
			var sum int64
			for _, tbl := range m.Tables {
				sum += tbl.RowCount
			}
			return sum
		}
	}
	t.Fatalf("manifest %s not found in archive %s", logicalManifestFile, zipPath)
	return 0
}

func TestPerfBackupRestore(t *testing.T) {
	origConfigDir := helpers.ConfigDir
	origService := models.GlobalBackupService
	origPause, origResume := pauseTasks, resumeTasks
	origMaint := beginRestoreMaintenance
	origResult := *GetRunningResult()
	t.Cleanup(func() {
		pauseTasks, resumeTasks = origPause, origResume
		beginRestoreMaintenance = origMaint
		models.GlobalBackupService = origService
		helpers.ConfigDir = origConfigDir
		progressMu.Lock()
		runningResult = origResult
		progressMu.Unlock()
	})

	helpers.ConfigDir = t.TempDir()
	if err := helpers.InitEncryptionKey(); err != nil {
		t.Fatalf("InitEncryptionKey failed: %v", err)
	}
	pauseTasks = func(context.Context) error { return nil }
	resumeTasks = func() error { return nil }
	progressMu.Lock()
	runningResult = BackupOrRestoreResult{Status: "idle"}
	progressMu.Unlock()

	src := perfdb.OpenProductionBenchDB(t, "backup-restore-src")
	if _, err := migration.InitDB(); err != nil {
		t.Fatalf("src InitDB failed: %v", err)
	}
	models.GlobalBackupService = nil
	models.GetBackupService()

	const (
		nAccounts  = 5
		nSyncPaths = 10
		nSyncFiles = 7000
		nEmbyItems = 5000
		nScrapes   = 2500
		nDownloads = 300
		nUploads   = 200
	)
	seededTotal := int64(nAccounts + nSyncPaths + nSyncFiles + nEmbyItems + nScrapes + nDownloads + nUploads)

	accounts := make([]*models.Account, nAccounts)
	for i := range nAccounts {
		accounts[i] = &models.Account{
			SourceType: models.SourceType115,
			Name:       fmt.Sprintf("bench-acc-%02d", i+1),
			UserId:     fmt.Sprintf("uid-%02d", i+1),
			Username:   fmt.Sprintf("user-%02d", i+1),
		}
	}
	if err := src.DB.CreateInBatches(accounts, 100).Error; err != nil {
		t.Fatalf("seed accounts failed: %v", err)
	}

	syncPaths := make([]*models.SyncPath, nSyncPaths)
	for i := range nSyncPaths {
		syncPaths[i] = &models.SyncPath{
			AccountId:  accounts[i%nAccounts].ID,
			SourceType: models.SourceType115,
			LocalPath:  fmt.Sprintf("/mnt/strm/lib%02d", i+1),
			RemotePath: fmt.Sprintf("/media/lib%02d", i+1),
			BaseCid:    fmt.Sprintf("cid-%02d", i+1),
		}
	}
	if err := src.DB.CreateInBatches(syncPaths, 100).Error; err != nil {
		t.Fatalf("seed sync_paths failed: %v", err)
	}

	nowMs := helpers.NowUnixMilli()
	syncFiles := make([]*models.SyncFile, nSyncFiles)
	for i := range nSyncFiles {
		sp := syncPaths[i%nSyncPaths]
		syncFiles[i] = &models.SyncFile{
			SourceType:    models.SourceType115,
			AccountId:     sp.AccountId,
			SyncPathId:    sp.ID,
			FileId:        fmt.Sprintf("fid-%06d", i),
			ParentId:      fmt.Sprintf("dir-%04d", i/20),
			FileName:      fmt.Sprintf("Movie_%06d.mkv", i),
			FileSize:      1024 * 1024 * 1200,
			V115PickCode:  fmt.Sprintf("pc%08d", i),
			ContentSHA1:   fmt.Sprintf("sha1%036d", i),
			ModifiedAt:    nowMs - int64(i)*1000,
			LocalFilePath: fmt.Sprintf("%s/d%04d/Movie_%06d.strm", sp.LocalPath, i/20, i),
			RemoteDirPath: fmt.Sprintf("%s/d%04d", sp.RemotePath, i/20),
			IsVideo:       true,
		}
	}
	if err := src.DB.CreateInBatches(syncFiles, 500).Error; err != nil {
		t.Fatalf("seed sync_files failed: %v", err)
	}

	embyItems := make([]*models.EmbyMediaItem, nEmbyItems)
	for i := range nEmbyItems {
		embyItems[i] = &models.EmbyMediaItem{
			MediaServerType: models.MediaServerEmby,
			ItemId:          fmt.Sprintf("emby-%06d", i),
			ItemIdInt:       int64(100000 + i),
			ServerId:        "srv-bench-1",
			Name:            fmt.Sprintf("Emby Movie %06d", i),
			Type:            "Movie",
			ParentId:        fmt.Sprintf("lib-%02d", i%10),
			LibraryId:       fmt.Sprintf("lib-%02d", i%10),
			Path:            fmt.Sprintf("/mnt/strm/lib%02d/d%04d/Movie_%06d.strm", (i%10)+1, i/20, i),
			PickCode:        fmt.Sprintf("pc%08d", i),
			ProductionYear:  2020 + (i % 5),
		}
	}
	if err := src.DB.CreateInBatches(embyItems, 500).Error; err != nil {
		t.Fatalf("seed media_server_items failed: %v", err)
	}

	scrapes := make([]*models.ScrapeMediaFile, nScrapes)
	for i := range nScrapes {
		scrapes[i] = &models.ScrapeMediaFile{
			ScrapePathId: 1,
			MediaType:    models.MediaTypeMovie,
			SourceType:   models.SourceTypeLocal,
			ScrapeType:   models.ScrapeTypeOnly,
			SourcePath:   "/media/src",
			SourcePathId: "/media/src",
			DestPath:     "/media/dst",
			DestPathId:   "/media/dst",
			Name:         fmt.Sprintf("Scraped Movie %05d", i),
			Year:         2024,
			TmdbId:       int64(50000 + i),
			Path:         fmt.Sprintf("/media/src/dir_%03d", i/25),
			PathId:       fmt.Sprintf("/media/src/dir_%03d", i/25),
			Status:       models.ScrapeMediaStatusRenamed,
			ScanTime:     nowMs - 3_600_000,
			ScrapeTime:   nowMs - 1_800_000,
			RenameTime:   nowMs - 600_000,
		}
		scrapes[i].VideoFilename = fmt.Sprintf("Movie_%05d.mkv", i)
		scrapes[i].VideoFileId = fmt.Sprintf("/media/src/dir_%03d/Movie_%05d.mkv", i/25, i)
		scrapes[i].VideoPickCode = scrapes[i].VideoFileId
	}
	if err := src.DB.CreateInBatches(scrapes, 500).Error; err != nil {
		t.Fatalf("seed scrape_media_files failed: %v", err)
	}

	dlTasks := make([]*models.DbDownloadTask, nDownloads)
	for i := range nDownloads {
		dlTasks[i] = &models.DbDownloadTask{
			AccountId:      accounts[0].ID,
			SyncPathId:     syncPaths[0].ID,
			SourceType:     models.SourceTypeLocal,
			RemoteFileId:   fmt.Sprintf("dl-%05d", i),
			FileName:       fmt.Sprintf("f_%05d.nfo", i),
			RemotePath:     "/media",
			RemoteFullPath: fmt.Sprintf("/media/f_%05d.nfo", i),
			LocalFullPath:  fmt.Sprintf("/mnt/f_%05d.nfo", i),
			Source:         models.DownloadSourceLocalFile,
			Status:         models.DownloadStatusCompleted,
			Size:           1024,
		}
	}
	if err := src.DB.CreateInBatches(dlTasks, 200).Error; err != nil {
		t.Fatalf("seed download tasks failed: %v", err)
	}

	ulTasks := make([]*models.DbUploadTask, nUploads)
	for i := range nUploads {
		ulTasks[i] = &models.DbUploadTask{
			AccountId:      accounts[0].ID,
			SyncPathId:     syncPaths[0].ID,
			SourceType:     models.SourceTypeLocal,
			Source:         models.UploadSourceStrm,
			FileName:       fmt.Sprintf("u_%05d.ass", i),
			LocalFullPath:  fmt.Sprintf("/mnt/u_%05d.ass", i),
			RemoteFullPath: fmt.Sprintf("/media/u_%05d.ass", i),
			Status:         models.UploadStatusCompleted,
			FileSize:       512,
		}
	}
	if err := src.DB.CreateInBatches(ulTasks, 200).Error; err != nil {
		t.Fatalf("seed upload tasks failed: %v", err)
	}

	var errTracker perftest.DetailedErrorTracker
	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	// Sub-phase 2: Full logical backup export.
	src.ResetCounters()
	exportStart := time.Now()
	if err := Backup(models.BackupTypeManual, "perf-backup-restore-export"); err != nil {
		errTracker.RecordError(err)
		t.Fatalf("Backup export failed: %v", err)
	}
	exportDur := time.Since(exportStart)
	errTracker.RecordSuccess()
	exportSQL := src.SQL.SQLCount.Load()
	exportTx := src.Tx.TxCount.Load()
	exportSQLErrs := src.SQL.Errors.Snapshot()

	var rec models.BackupRecord
	if err := src.DB.Order("id DESC").First(&rec).Error; err != nil {
		t.Fatalf("load backup record failed: %v", err)
	}
	zipStat, err := os.Stat(rec.FilePath)
	if err != nil {
		t.Fatalf("stat backup zip failed: %v", err)
	}
	archiveBytes := zipStat.Size()
	exportedRows := readArchiveRowTotal(t, rec.FilePath)

	// Sub-phase 1: Maintenance gate drain under 16 concurrent readers on Source DB.
	const readerCount = 16
	var activeReaders atomic.Int64
	var totalReads atomic.Int64
	var rejectedReads atomic.Int64
	readyReaders := make(chan struct{}, readerCount)
	stopReaders := make(chan struct{})
	var readerWG sync.WaitGroup
	for r := range readerCount {
		readerWG.Add(1)
		go func(rid int) {
			defer readerWG.Done()
			notified := false
			for iter := 0; ; iter++ {
				select {
				case <-stopReaders:
					return
				default:
				}
				activeReaders.Add(1)
				var cnt int64
				qErr := src.DB.Model(&models.SyncFile{}).Where("sync_path_id = ?", syncPaths[rid%nSyncPaths].ID).Count(&cnt).Error
				activeReaders.Add(-1)
				if qErr != nil {
					if errors.Is(qErr, db.ErrMaintenance) {
						rejectedReads.Add(1)
						return
					}
					errTracker.RecordError(qErr)
					return
				}
				totalReads.Add(1)
				if !notified && iter >= 5 {
					notified = true
					readyReaders <- struct{}{}
				}
			}
		}(r)
	}
	for range readerCount {
		<-readyReaders
	}

	maintCtx, maintCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer maintCancel()
	drainStart := time.Now()
	maint, err := db.BeginMaintenance(maintCtx, src.DB)
	drainDur := time.Since(drainStart)
	if err != nil {
		close(stopReaders)
		readerWG.Wait()
		errTracker.RecordError(err)
		t.Fatalf("BeginMaintenance drain failed: %v", err)
	}
	errTracker.RecordSuccess()

	activeAfterDrain := activeReaders.Load()
	time.Sleep(50 * time.Millisecond)
	close(stopReaders)
	readerWG.Wait()
	activeAfterStop := activeReaders.Load()

	var probeAccounts int64
	if err := maint.Database().Model(&models.Account{}).Count(&probeAccounts).Error; err != nil || probeAccounts != nAccounts {
		errTracker.RecordError(fmt.Errorf("maintenance db probe failed: cnt=%d err=%v", probeAccounts, err))
		t.Fatalf("maintenance db probe failed: cnt=%d err=%v", probeAccounts, err)
	}

	// Sub-phase 3: Full logical restore into fresh empty Target DB.
	dst := openSecondaryBenchDB(t, src, "dst")
	db.Db = dst.DB
	if _, err := migration.InitDB(); err != nil {
		t.Fatalf("dst InitDB failed: %v", err)
	}
	models.GlobalBackupService = nil
	progressMu.Lock()
	runningResult = BackupOrRestoreResult{Status: "idle"}
	progressMu.Unlock()

	// Optional native pgx CopyFrom mode: strip target TxCounterPool wrapper before Restore.
	nativeRestore := os.Getenv("QMS_BENCH_BACKUP_NATIVE_RESTORE") == "1"
	if nativeRestore {
		if dstSQLDB, sqlErr := dst.DB.DB(); sqlErr == nil && dstSQLDB != nil {
			dst.DB.ConnPool = dstSQLDB
			dst.DB.Statement.ConnPool = dstSQLDB
		}
	}

	var restoredMaintDB *gorm.DB
	beginRestoreMaintenance = func(ctx context.Context) (*restoreMaintenance, error) {
		m, mErr := db.BeginMaintenance(ctx, dst.DB)
		if mErr != nil {
			return nil, mErr
		}
		restoredMaintDB = m.Database()
		return &restoreMaintenance{database: m.Database()}, nil
	}

	dst.ResetCounters()
	restoreStart := time.Now()
	if err := Restore(rec.FilePath); err != nil {
		errTracker.RecordError(err)
		t.Fatalf("Restore failed: %v", err)
	}
	restoreDur := time.Since(restoreStart)
	errTracker.RecordSuccess()
	restoreSQL := dst.SQL.SQLCount.Load()
	restoreTx := dst.Tx.TxCount.Load()
	restoreSQLErrs := dst.SQL.Errors.Snapshot()

	verifyDB := restoredMaintDB
	if verifyDB == nil {
		verifyDB = dst.DB
	}
	checkTable := func(model any, expected int64, name string) int64 {
		var got int64
		if err := verifyDB.Model(model).Count(&got).Error; err != nil {
			errTracker.RecordError(err)
			t.Fatalf("verify restored %s count failed: %v", name, err)
		}
		if got != expected {
			errTracker.RecordError(fmt.Errorf("restored %s count=%d want=%d", name, got, expected))
			t.Fatalf("restored %s count=%d want=%d", name, got, expected)
		}
		return got
	}
	restoredVerifiedRows := int64(0)
	restoredVerifiedRows += checkTable(&models.Account{}, nAccounts, "accounts")
	restoredVerifiedRows += checkTable(&models.SyncPath{}, nSyncPaths, "sync_paths")
	restoredVerifiedRows += checkTable(&models.SyncFile{}, nSyncFiles, "sync_files")
	restoredVerifiedRows += checkTable(&models.EmbyMediaItem{}, nEmbyItems, "media_server_items")
	restoredVerifiedRows += checkTable(&models.ScrapeMediaFile{}, nScrapes, "scrape_media_files")
	restoredVerifiedRows += checkTable(&models.DbDownloadTask{}, nDownloads, "download_tasks")
	restoredVerifiedRows += checkTable(&models.DbUploadTask{}, nUploads, "upload_tasks")

	memStats := perftest.SnapshotMem(memBefore)

	exportDurMs := float64(exportDur.Nanoseconds()) / 1e6
	drainDurMs := float64(drainDur.Nanoseconds()) / 1e6
	restoreDurMs := float64(restoreDur.Nanoseconds()) / 1e6
	totalDurMs := exportDurMs + drainDurMs + restoreDurMs

	opErrs := errTracker.Snapshot()
	sqlErrTotal := exportSQLErrs.ErrorCount + restoreSQLErrs.ErrorCount
	if sqlErrTotal > opErrs.ErrorCount {
		opErrs.ErrorCount = sqlErrTotal
		opErrs.DeadlockCount = max(opErrs.DeadlockCount, exportSQLErrs.DeadlockCount+restoreSQLErrs.DeadlockCount)
		opErrs.SQLiteBusyCount = max(opErrs.SQLiteBusyCount, exportSQLErrs.SQLiteBusyCount+restoreSQLErrs.SQLiteBusyCount)
		opErrs.TimeoutCount = max(opErrs.TimeoutCount, exportSQLErrs.TimeoutCount+restoreSQLErrs.TimeoutCount)
		opErrs.OtherErrorCount = max(opErrs.OtherErrorCount, exportSQLErrs.OtherErrorCount+restoreSQLErrs.OtherErrorCount)
	}
	samples := errTracker.Samples()
	if len(samples) == 0 {
		samples = append(src.SQL.Errors.Samples(), dst.SQL.Errors.Samples()...)
	}
	if samples == nil {
		samples = []string{}
	}

	variant := src.Variant
	if nativeRestore {
		variant += "+native"
	}

	result := perftest.RoundResult{
		Scenario:       "backup-restore",
		Variant:        variant,
		DurationMs:     perftest.Round4(totalDurMs),
		Throughput:     perftest.Round4(float64(exportedRows+restoredVerifiedRows) / ((exportDurMs + restoreDurMs) / 1000.0)),
		ThroughputUnit: "rows/s",
		LatencyMs: perftest.ComputeLatency([]int64{
			drainDur.Nanoseconds(),
		}),
		Errors: opErrs,
		Mem:    memStats,
		Extra: map[string]any{
			"engine":                    src.Engine,
			"skip_default_transaction":  src.SkipTx,
			"native_restore":            nativeRestore,
			"db_size_mb":                src.DBSizeMB(),
			"target_db_size_mb":         dst.DBSizeMB(),
			"sql_count":                 exportSQL + restoreSQL,
			"tx_count":                  exportTx + restoreTx,
			"seeded_rows":               seededTotal,
			"exported_total_rows":       exportedRows,
			"restored_verified_rows":    restoredVerifiedRows,
			"backup_record_duration_ms": rec.DurationMs,
			"drain_latency_ms":          perftest.Round4(drainDurMs),
			"drain_active_after_gate":   activeAfterDrain,
			"drain_active_after_stop":   activeAfterStop,
			"drain_reads_completed":     totalReads.Load(),
			"drain_reads_rejected":      rejectedReads.Load(),
			"export_duration_ms":        perftest.Round4(exportDurMs),
			"export_rows_per_sec":       perftest.Round4(float64(exportedRows) / (exportDurMs / 1000.0)),
			"export_sql_count":          exportSQL,
			"export_tx_count":           exportTx,
			"archive_bytes":             archiveBytes,
			"archive_mb":                perftest.Round4(float64(archiveBytes) / (1024 * 1024)),
			"restore_duration_ms":       perftest.Round4(restoreDurMs),
			"restore_rows_per_sec":      perftest.Round4(float64(restoredVerifiedRows) / (restoreDurMs / 1000.0)),
			"restore_sql_count":         restoreSQL,
			"restore_tx_count":          restoreTx,
			"export_sql_errors":         exportSQLErrs,
			"restore_sql_errors":        restoreSQLErrs,
			"error_samples":             samples,
		},
	}
	perftest.EmitResult(t, result)
}
