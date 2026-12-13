//go:build perf

package models_test

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/database/migration"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
)

func TestPerfPositionCache(t *testing.T) {
	h := perfdb.OpenProductionBenchDB(t, "position-cache")
	if err := migration.Migrate(); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	const (
		numPaths        = 4
		rowsPerPath     = 2_500
		writerRounds    = 20
		pageReadSize    = 125
		mutatePerPage   = 50
		numReaders      = 16
		totalReads      = 5_000
		seedMTimeBaseMs = int64(1_700_000_000_000)
	)

	account := models.Account{SourceType: models.SourceType115, UserId: "position-cache-user", Token: "fixture"}
	if err := h.DB.Create(&account).Error; err != nil {
		t.Fatalf("create account failed: %v", err)
	}

	paths := make([]models.SyncPath, numPaths)
	for p := range numPaths {
		paths[p] = models.SyncPath{
			SourceType: models.SourceType115,
			AccountId:  account.ID,
			BaseCid:    fmt.Sprintf("%d", 100+p),
			RemotePath: fmt.Sprintf("/Library/Dir%d", p),
			LocalPath:  t.TempDir(),
		}
		if err := h.DB.Create(&paths[p]).Error; err != nil {
			t.Fatalf("create syncPath %d failed: %v", p, err)
		}
		batch := make([]models.SyncFile, rowsPerPath)
		for i := range rowsPerPath {
			sub := i % 50
			batch[i] = models.SyncFile{
				SourceType:     models.SourceType115,
				AccountId:      account.ID,
				SyncPathId:     paths[p].ID,
				FileId:         fmt.Sprintf("p%d-f%05d", p, i),
				ParentId:       fmt.Sprintf("p%d-d%02d", p, sub),
				FileName:       fmt.Sprintf("video-%04d.mkv", i),
				FileSize:       int64(500_000_000 + i),
				FileType:       v115open.TypeFile,
				V115PickCode:   fmt.Sprintf("pc-%d-%05d", p, i),
				RemoteObjectId: fmt.Sprintf("p%d-f%05d", p, i),
				ContentSHA1:    fmt.Sprintf("sha1-%d-%05d", p, i),
				ModifiedAt:     seedMTimeBaseMs + int64(i)*1000,
				RemoteDirPath:  fmt.Sprintf("/Library/Dir%d/sub-%02d", p, sub),
				LocalFilePath:  fmt.Sprintf("/strm/Dir%d/sub-%02d/video-%04d.strm", p, sub, i),
				IsVideo:        true,
			}
		}
		if err := h.DB.CreateInBatches(&batch, 500).Error; err != nil {
			t.Fatalf("seed sync_files for path %d failed: %v", p, err)
		}
	}

	readerSQL := &perftest.SQLCounterLogger{TrackFirstPageSelect: true}
	readerDB := h.DB.Session(&gorm.Session{Logger: readerSQL})
	writerDB := h.DB.Session(&gorm.Session{Logger: h.SQL})

	ctx := context.Background()
	for p := range numPaths {
		got, err := models.ReadSyncLogicalPositionsForTest(ctx, readerDB, paths[p].ID, true, "", "")
		if err != nil || len(got) != rowsPerPath {
			t.Fatalf("prewarm path %d failed: len=%d err=%v", p, len(got), err)
		}
	}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	h.ResetCounters()
	readerSQL.Reset()

	var readErrs perftest.DetailedErrorTracker
	var writeErrs perftest.DetailedErrorTracker
	var totalErrs perftest.DetailedErrorTracker

	readLats := make([][]int64, numReaders)
	writeLats := make([][]int64, numPaths)

	startBarrier := make(chan struct{})
	readersStart := make(chan struct{})
	var readersOnce sync.Once
	var readerWG, writerWG sync.WaitGroup
	var readerDur, writerDur time.Duration
	var readerT0 time.Time

	for r := range numReaders {
		n := totalReads / numReaders
		if r < totalReads%numReaders {
			n++
		}
		readLats[r] = make([]int64, n)
		readerWG.Add(1)
		go func(rid, count int) {
			defer readerWG.Done()
			lats := readLats[rid]
			<-readersStart
			for i := range count {
				spID := paths[(rid+i)%numPaths].ID
				t0 := time.Now()
				rows, err := models.ReadSyncLogicalPositionsForTest(ctx, readerDB, spID, true, "", "")
				lats[i] = time.Since(t0).Nanoseconds()
				if err != nil {
					readErrs.RecordError(err)
					totalErrs.RecordError(err)
				} else if len(rows) != rowsPerPath {
					e := fmt.Errorf("unexpected position count=%d want=%d", len(rows), rowsPerPath)
					readErrs.RecordError(e)
					totalErrs.RecordError(e)
				} else {
					readErrs.RecordSuccess()
					totalErrs.RecordSuccess()
				}
			}
		}(r, n)
	}

	for w := range numPaths {
		writeLats[w] = make([]int64, writerRounds)
		writerWG.Add(1)
		go func(wid int) {
			defer writerWG.Done()
			spID := paths[wid].ID
			lats := writeLats[wid]
			var cursor uint
			<-startBarrier
			for round := range writerRounds {
				t0 := time.Now()
				var page []models.SyncFile
				err := writerDB.Where("sync_path_id = ? AND id > ?", spID, cursor).
					Order("id ASC").Limit(pageReadSize).Find(&page).Error
				if err == nil && len(page) > 0 {
					cursor = page[len(page)-1].ID
					nMut := min(mutatePerPage, len(page))
					ids := make([]uint, nMut)
					for k := range nMut {
						ids[k] = page[k].ID
					}
					err = func() error {
						finish := models.BeginSyncPositionPathMutation(spID)
						defer finish()
						readersOnce.Do(func() {
							readerT0 = time.Now()
							close(readersStart)
						})
						return writerDB.Transaction(func(tx *gorm.DB) error {
							if err := models.LockEmbySourceMutationTx(tx); err != nil {
								return err
							}
							now := helpers.NowUnixMilli()
							return tx.Model(&models.SyncFile{}).
								Where("sync_path_id = ? AND id IN ?", spID, ids).
								Updates(map[string]any{
									"remote_dir_path": fmt.Sprintf("/Library/Dir%d/r%02d", wid, round),
									"updated_at":      now,
								}).Error
						})
					}()
				}
				lats[round] = time.Since(t0).Nanoseconds()
				if err != nil {
					writeErrs.RecordError(err)
					totalErrs.RecordError(err)
				} else {
					writeErrs.RecordSuccess()
					totalErrs.RecordSuccess()
				}
			}
		}(w)
	}

	t0 := time.Now()
	close(startBarrier)

	var finishWG sync.WaitGroup
	finishWG.Add(2)
	go func() {
		defer finishWG.Done()
		readerWG.Wait()
		readerDur = time.Since(readerT0)
	}()
	go func() {
		defer finishWG.Done()
		writerWG.Wait()
		readersOnce.Do(func() {
			readerT0 = time.Now()
			close(readersStart)
		})
		writerDur = time.Since(t0)
	}()
	finishWG.Wait()
	totalDur := time.Since(t0)

	allReadLats := make([]int64, 0, totalReads)
	for _, s := range readLats {
		allReadLats = append(allReadLats, s...)
	}
	allWriteLats := make([]int64, 0, numPaths*writerRounds)
	for _, s := range writeLats {
		allWriteLats = append(allWriteLats, s...)
	}

	readLatStats := perftest.ComputeLatency(allReadLats)
	writeLatStats := perftest.ComputeLatency(allWriteLats)

	dbReloads := readerSQL.FirstPageSelects.Load()
	cacheHitReads := max(int64(0), int64(totalReads)-dbReloads)
	cacheHitRatePct := perftest.Round4(float64(cacheHitReads) * 100.0 / float64(totalReads))

	totalSQLCount := h.SQL.SQLCount.Load() + readerSQL.SQLCount.Load()
	totalSQLNs := h.SQL.SQLElapsedNs.Load() + readerSQL.SQLElapsedNs.Load()
	memStats := perftest.SnapshotMem(memBefore)
	dbSizeMB := h.DBSizeMB()

	writerSQLErrs := h.SQL.Errors.Snapshot()
	readerSQLErrs := readerSQL.Errors.Snapshot()

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "position-cache",
		Variant:        h.Variant,
		DurationMs:     perftest.Round4(float64(totalDur.Nanoseconds()) / 1e6),
		Throughput:     perftest.Round4(float64(totalReads) / readerDur.Seconds()),
		ThroughputUnit: "reads/s",
		LatencyMs:      readLatStats,
		Errors:         totalErrs.Snapshot(),
		Mem:            memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"skip_default_transaction": h.SkipTx,
			"sql_count":                totalSQLCount,
			"sql_cumulative_ms":        perftest.Round4(float64(totalSQLNs) / 1e6),
			"reader_sql_count":         readerSQL.SQLCount.Load(),
			"writer_sql_count":         h.SQL.SQLCount.Load(),
			"tx_count":                 h.Tx.TxCount.Load(),
			"tx_rollback_count":        h.Tx.TxRollbackCount.Load(),
			"tx_cumulative_ms":         perftest.Round4(float64(h.Tx.TxElapsedNs.Load()) / 1e6),
			"db_size_mb":               dbSizeMB,
			"error_samples":            totalErrs.Samples(),
			"writer_sql_error_count":   writerSQLErrs.ErrorCount,
			"reader_sql_error_count":   readerSQLErrs.ErrorCount,

			"reader_duration_ms": perftest.Round4(float64(readerDur.Nanoseconds()) / 1e6),
			"reader_qps":         perftest.Round4(float64(totalReads) / readerDur.Seconds()),
			"reader_db_reloads":  dbReloads,
			"cache_hit_reads":    cacheHitReads,
			"cache_hit_rate_pct": cacheHitRatePct,
			"reader_errors":      readErrs.Snapshot(),

			"writer_duration_ms":     perftest.Round4(float64(writerDur.Nanoseconds()) / 1e6),
			"writer_batches_per_sec": perftest.Round4(float64(numPaths*writerRounds) / writerDur.Seconds()),
			"writer_rows_per_sec":    perftest.Round4(float64(numPaths*writerRounds*mutatePerPage) / writerDur.Seconds()),
			"writer_latency_ms":      writeLatStats,
			"writer_errors":          writeErrs.Snapshot(),
		},
	})
}
