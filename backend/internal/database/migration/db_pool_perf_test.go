//go:build perf

package migration

import (
	"fmt"
	"math/rand/v2"
	"runtime"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm/clause"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
)

func TestPerfDBPool(t *testing.T) {
	h := perfdb.OpenProductionBenchDB(t, "db-pool")
	if err := Migrate(); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	const (
		seedRows          = 20_000
		seedDirs          = 200
		mixedReaders      = 32
		mixedReadsTotal   = 40_000
		mixedWriters      = 16
		mixedWritesTotal  = 10_000
		batchCount        = 20
		batchSize         = 500
		pureWriters       = 32
		pureWritesTotal   = 10_000
		pureWriteHotSlice = 200

		seedMTimeBaseMs  int64 = 1_700_000_000_000
		sub1MTimeBaseMs  int64 = 1_710_000_000_000
		sub2InsertBaseMs int64 = 1_720_000_000_000
		sub2UpsertBaseMs int64 = 1_730_000_000_000
		sub3MTimeBaseMs  int64 = 1_740_000_000_000
	)

	account := models.Account{SourceType: models.SourceType115, UserId: "db-pool-user", Token: "fixture"}
	if err := h.DB.Create(&account).Error; err != nil {
		t.Fatalf("create account failed: %v", err)
	}
	syncPath := models.SyncPath{
		SourceType: models.SourceType115,
		AccountId:  account.ID,
		BaseCid:    "10",
		RemotePath: "/Library/Movies",
		LocalPath:  t.TempDir(),
	}
	if err := h.DB.Create(&syncPath).Error; err != nil {
		t.Fatalf("create syncPath failed: %v", err)
	}

	seedFiles := make([]models.SyncFile, seedRows)
	for i := range seedRows {
		dirIdx := i % seedDirs
		remoteDir := fmt.Sprintf("/Library/Movies/dir-%03d", dirIdx)
		localPath := fmt.Sprintf("/strm/Library/Movies/dir-%03d/video-%05d.strm", dirIdx, i)
		seedFiles[i] = models.SyncFile{
			SourceType:     models.SourceType115,
			AccountId:      account.ID,
			SyncPathId:     syncPath.ID,
			FileId:         fmt.Sprintf("f-%06d", i),
			ParentId:       fmt.Sprintf("d-%03d", dirIdx),
			FileName:       fmt.Sprintf("video-%05d.mkv", i),
			FileSize:       int64(1_000_000_000 + i),
			FileType:       v115open.TypeFile,
			V115PickCode:   fmt.Sprintf("pc-%06d", i),
			RemoteObjectId: fmt.Sprintf("f-%06d", i),
			ContentSHA1:    fmt.Sprintf("sha1-%06d", i),
			ModifiedAt:     seedMTimeBaseMs + int64(i)*1000,
			RemoteDirPath:  remoteDir,
			LocalFilePath:  localPath,
			IsVideo:        true,
		}
	}
	if err := h.DB.CreateInBatches(&seedFiles, 500).Error; err != nil {
		t.Fatalf("seed sync_files failed: %v", err)
	}
	seededIDs := make([]uint, seedRows)
	seededPaths := make([]string, seedRows)
	for i := range seedRows {
		seededIDs[i] = seedFiles[i].ID
		seededPaths[i] = seedFiles[i].LocalFilePath
	}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	h.ResetCounters()

	var totalErrs perftest.DetailedErrorTracker

	// --- Sub-phase 1: Mixed R/W (32 readers x 40,000 reads + 16 writers x 10,000 updates) ---
	var sub1Errs perftest.DetailedErrorTracker
	readLats := make([][]int64, mixedReaders)
	writeLats := make([][]int64, mixedWriters)
	sub1StartSQL := h.SQL.SQLCount.Load()
	sub1StartTx := h.Tx.TxCount.Load()
	sub1StartTxNs := h.Tx.TxElapsedNs.Load()

	startBarrier := make(chan struct{})
	var sub1WG sync.WaitGroup
	for g := range mixedReaders {
		n := mixedReadsTotal / mixedReaders
		if g < mixedReadsTotal%mixedReaders {
			n++
		}
		readLats[g] = make([]int64, n)
		sub1WG.Add(1)
		go func(gid, count int) {
			defer sub1WG.Done()
			rng := rand.New(rand.NewPCG(uint64(gid+1), 101))
			lats := readLats[gid]
			<-startBarrier
			for i := range count {
				idx := rng.IntN(seedRows)
				t0 := time.Now()
				var row models.SyncFile
				var err error
				if i%2 == 0 {
					err = h.DB.Where("local_file_path = ?", seededPaths[idx]).Take(&row).Error
				} else {
					err = h.DB.Take(&row, seededIDs[idx]).Error
				}
				lats[i] = time.Since(t0).Nanoseconds()
				if err != nil {
					sub1Errs.RecordError(err)
					totalErrs.RecordError(err)
				} else {
					sub1Errs.RecordSuccess()
					totalErrs.RecordSuccess()
				}
			}
		}(g, n)
	}
	for g := range mixedWriters {
		n := mixedWritesTotal / mixedWriters
		if g < mixedWritesTotal%mixedWriters {
			n++
		}
		writeLats[g] = make([]int64, n)
		sub1WG.Add(1)
		go func(gid, count int) {
			defer sub1WG.Done()
			rng := rand.New(rand.NewPCG(uint64(gid+100), 202))
			lats := writeLats[gid]
			<-startBarrier
			for i := range count {
				idx := rng.IntN(seedRows)
				t0 := time.Now()
				err := h.DB.Model(&models.SyncFile{}).Where("id = ?", seededIDs[idx]).Updates(map[string]any{
					"modified_at": sub1MTimeBaseMs + int64(i)*1000,
					"file_size":   int64(1_100_000_000 + gid*10000 + i),
				}).Error
				lats[i] = time.Since(t0).Nanoseconds()
				if err != nil {
					sub1Errs.RecordError(err)
					totalErrs.RecordError(err)
				} else {
					sub1Errs.RecordSuccess()
					totalErrs.RecordSuccess()
				}
			}
		}(g, n)
	}

	sub1T0 := time.Now()
	close(startBarrier)
	sub1WG.Wait()
	sub1Dur := time.Since(sub1T0)
	sub1SQL := h.SQL.SQLCount.Load() - sub1StartSQL
	sub1Tx := h.Tx.TxCount.Load() - sub1StartTx
	sub1TxMs := float64(h.Tx.TxElapsedNs.Load()-sub1StartTxNs) / 1e6

	allSub1ReadLats := make([]int64, 0, mixedReadsTotal)
	for _, s := range readLats {
		allSub1ReadLats = append(allSub1ReadLats, s...)
	}
	allSub1WriteLats := make([]int64, 0, mixedWritesTotal)
	for _, s := range writeLats {
		allSub1WriteLats = append(allSub1WriteLats, s...)
	}
	sub1ReadLatStats := perftest.ComputeLatency(allSub1ReadLats)
	sub1WriteLatStats := perftest.ComputeLatency(allSub1WriteLats)

	// --- Sub-phase 2: Batch Write (20 batches x 500 rows = 10,000 rows: 10 insert + 10 upsert) ---
	var sub2Errs perftest.DetailedErrorTracker
	batchLats := make([]int64, batchCount)
	sub2StartSQL := h.SQL.SQLCount.Load()
	sub2StartTx := h.Tx.TxCount.Load()
	sub2StartTxNs := h.Tx.TxElapsedNs.Load()

	sub2T0 := time.Now()
	for b := range batchCount {
		batch := make([]models.SyncFile, batchSize)
		if b < batchCount/2 {
			base := seedRows + b*batchSize
			for j := range batchSize {
				idx := base + j
				dirIdx := idx % seedDirs
				batch[j] = models.SyncFile{
					SourceType:     models.SourceType115,
					AccountId:      account.ID,
					SyncPathId:     syncPath.ID,
					FileId:         fmt.Sprintf("f-%06d", idx),
					ParentId:       fmt.Sprintf("d-%03d", dirIdx),
					FileName:       fmt.Sprintf("video-%05d.mkv", idx),
					FileSize:       int64(2_000_000_000 + idx),
					FileType:       v115open.TypeFile,
					V115PickCode:   fmt.Sprintf("pc-%06d", idx),
					RemoteObjectId: fmt.Sprintf("f-%06d", idx),
					ContentSHA1:    fmt.Sprintf("sha1-%06d", idx),
					ModifiedAt:     sub2InsertBaseMs + int64(idx)*1000,
					RemoteDirPath:  fmt.Sprintf("/Library/Movies/dir-%03d", dirIdx),
					LocalFilePath:  fmt.Sprintf("/strm/Library/Movies/dir-%03d/video-%05d.strm", dirIdx, idx),
					IsVideo:        true,
				}
			}
			t0 := time.Now()
			err := h.DB.CreateInBatches(&batch, batchSize).Error
			batchLats[b] = time.Since(t0).Nanoseconds()
			if err != nil {
				sub2Errs.RecordError(err)
				totalErrs.RecordError(err)
			} else {
				sub2Errs.RecordSuccessN(batchSize)
				totalErrs.RecordSuccessN(batchSize)
			}
		} else {
			base := (b - batchCount/2) * batchSize
			for j := range batchSize {
				row := seedFiles[base+j]
				row.FileSize = int64(3_000_000_000 + base + j)
				row.ModifiedAt = sub2UpsertBaseMs + int64(base+j)*1000
				batch[j] = row
			}
			t0 := time.Now()
			err := h.DB.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "id"}},
				DoUpdates: clause.AssignmentColumns([]string{"file_size", "modified_at", "updated_at"}),
			}).Create(&batch).Error
			batchLats[b] = time.Since(t0).Nanoseconds()
			if err != nil {
				sub2Errs.RecordError(err)
				totalErrs.RecordError(err)
			} else {
				sub2Errs.RecordSuccessN(batchSize)
				totalErrs.RecordSuccessN(batchSize)
			}
		}
	}
	sub2Dur := time.Since(sub2T0)
	sub2SQL := h.SQL.SQLCount.Load() - sub2StartSQL
	sub2Tx := h.Tx.TxCount.Load() - sub2StartTx
	sub2TxMs := float64(h.Tx.TxElapsedNs.Load()-sub2StartTxNs) / 1e6
	sub2LatStats := perftest.ComputeLatency(batchLats)

	// --- Sub-phase 3: Pure Write Contention (32 concurrent writers x 10,000 updates on 200 hot rows) ---
	var sub3Errs perftest.DetailedErrorTracker
	pureLats := make([][]int64, pureWriters)
	sub3StartSQL := h.SQL.SQLCount.Load()
	sub3StartTx := h.Tx.TxCount.Load()
	sub3StartTxNs := h.Tx.TxElapsedNs.Load()

	sub3Barrier := make(chan struct{})
	var sub3WG sync.WaitGroup
	for g := range pureWriters {
		n := pureWritesTotal / pureWriters
		if g < pureWritesTotal%pureWriters {
			n++
		}
		pureLats[g] = make([]int64, n)
		sub3WG.Add(1)
		go func(gid, count int) {
			defer sub3WG.Done()
			rng := rand.New(rand.NewPCG(uint64(gid+500), 303))
			lats := pureLats[gid]
			<-sub3Barrier
			for i := range count {
				idx := rng.IntN(pureWriteHotSlice)
				t0 := time.Now()
				err := h.DB.Model(&models.SyncFile{}).Where("id = ?", seededIDs[idx]).Updates(map[string]any{
					"modified_at": sub3MTimeBaseMs + int64(i)*1000,
					"file_size":   int64(4_000_000_000 + gid*10000 + i),
				}).Error
				lats[i] = time.Since(t0).Nanoseconds()
				if err != nil {
					sub3Errs.RecordError(err)
					totalErrs.RecordError(err)
				} else {
					sub3Errs.RecordSuccess()
					totalErrs.RecordSuccess()
				}
			}
		}(g, n)
	}
	sub3T0 := time.Now()
	close(sub3Barrier)
	sub3WG.Wait()
	sub3Dur := time.Since(sub3T0)
	sub3SQL := h.SQL.SQLCount.Load() - sub3StartSQL
	sub3Tx := h.Tx.TxCount.Load() - sub3StartTx
	sub3TxMs := float64(h.Tx.TxElapsedNs.Load()-sub3StartTxNs) / 1e6

	allSub3Lats := make([]int64, 0, pureWritesTotal)
	for _, s := range pureLats {
		allSub3Lats = append(allSub3Lats, s...)
	}
	sub3LatStats := perftest.ComputeLatency(allSub3Lats)

	allSingleLats := make([]int64, 0, mixedReadsTotal+mixedWritesTotal+pureWritesTotal)
	allSingleLats = append(allSingleLats, allSub1ReadLats...)
	allSingleLats = append(allSingleLats, allSub1WriteLats...)
	allSingleLats = append(allSingleLats, allSub3Lats...)

	totalDur := sub1Dur + sub2Dur + sub3Dur
	totalOps := float64(mixedReadsTotal + mixedWritesTotal + batchCount*batchSize + pureWritesTotal)
	memStats := perftest.SnapshotMem(memBefore)
	dbSizeMB := h.DBSizeMB()
	sqlErrSnap := h.SQL.Errors.Snapshot()

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "db-pool",
		Variant:        h.Variant,
		DurationMs:     perftest.Round4(float64(totalDur.Nanoseconds()) / 1e6),
		Throughput:     perftest.Round4(totalOps / totalDur.Seconds()),
		ThroughputUnit: "ops/s",
		LatencyMs:      perftest.ComputeLatency(allSingleLats),
		Errors:         totalErrs.Snapshot(),
		Mem:            memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"skip_default_transaction": h.SkipTx,
			"sql_count":                h.SQL.SQLCount.Load(),
			"sql_cumulative_ms":        perftest.Round4(float64(h.SQL.SQLElapsedNs.Load()) / 1e6),
			"tx_count":                 h.Tx.TxCount.Load(),
			"tx_rollback_count":        h.Tx.TxRollbackCount.Load(),
			"tx_cumulative_ms":         perftest.Round4(float64(h.Tx.TxElapsedNs.Load()) / 1e6),
			"db_size_mb":               dbSizeMB,
			"error_samples":            totalErrs.Samples(),
			"sql_error_count":          sqlErrSnap.ErrorCount,
			"sql_deadlock_count":       sqlErrSnap.DeadlockCount,
			"sql_sqlite_busy_count":    sqlErrSnap.SQLiteBusyCount,
			"sql_timeout_count":        sqlErrSnap.TimeoutCount,
			"sql_other_error_count":    sqlErrSnap.OtherErrorCount,
			"sql_error_samples":        h.SQL.Errors.Samples(),

			"sub1_mixed_rw_duration_ms":       perftest.Round4(float64(sub1Dur.Nanoseconds()) / 1e6),
			"sub1_mixed_rw_total_ops_per_sec": perftest.Round4(float64(mixedReadsTotal+mixedWritesTotal) / sub1Dur.Seconds()),
			"sub1_mixed_rw_read_qps":          perftest.Round4(float64(mixedReadsTotal) / sub1Dur.Seconds()),
			"sub1_mixed_rw_write_tps":         perftest.Round4(float64(mixedWritesTotal) / sub1Dur.Seconds()),
			"sub1_mixed_rw_sql_count":         sub1SQL,
			"sub1_mixed_rw_tx_count":          sub1Tx,
			"sub1_mixed_rw_tx_cumulative_ms":  perftest.Round4(sub1TxMs),
			"sub1_mixed_rw_read_latency_ms":   sub1ReadLatStats,
			"sub1_mixed_rw_write_latency_ms":  sub1WriteLatStats,
			"sub1_mixed_rw_errors":            sub1Errs.Snapshot(),

			"sub2_batch_write_duration_ms":      perftest.Round4(float64(sub2Dur.Nanoseconds()) / 1e6),
			"sub2_batch_write_rows_per_sec":     perftest.Round4(float64(batchCount*batchSize) / sub2Dur.Seconds()),
			"sub2_batch_write_sql_count":        sub2SQL,
			"sub2_batch_write_tx_count":         sub2Tx,
			"sub2_batch_write_tx_cumulative_ms": perftest.Round4(sub2TxMs),
			"sub2_batch_write_latency_ms":       sub2LatStats,
			"sub2_batch_write_errors":           sub2Errs.Snapshot(),

			"sub3_pure_write_duration_ms":      perftest.Round4(float64(sub3Dur.Nanoseconds()) / 1e6),
			"sub3_pure_write_tps":              perftest.Round4(float64(pureWritesTotal) / sub3Dur.Seconds()),
			"sub3_pure_write_sql_count":        sub3SQL,
			"sub3_pure_write_tx_count":         sub3Tx,
			"sub3_pure_write_tx_cumulative_ms": perftest.Round4(sub3TxMs),
			"sub3_pure_write_latency_ms":       sub3LatStats,
			"sub3_pure_write_errors":           sub3Errs.Snapshot(),
		},
	})
}
