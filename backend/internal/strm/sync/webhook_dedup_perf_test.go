//go:build perf

package syncstrm

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
)

const (
	webhookDedupHistoricalTasks = 20_000
	webhookDedupActiveTotal     = 1_000
	webhookDedupActiveSingle    = 500
	webhookDedupActiveChildren  = 500
	webhookDedupActiveParents   = 5
	webhookDedupDefaultWorkers  = 8
	webhookDedupDefaultOps      = 400
)

type webhookDedupSeedState struct {
	standaloneIDs []uint
	batchChildIDs []uint
}

func webhookDedupActiveStatus(idx int) models.StrmGenerationStatus {
	switch idx % 3 {
	case 0:
		return models.StrmGenerationStatusPending
	case 1:
		return models.StrmGenerationStatusRunning
	default:
		return models.StrmGenerationStatusFinalizing
	}
}

func seedWebhookDedupTasks(t *testing.T, syncPath *models.SyncPath) webhookDedupSeedState {
	t.Helper()

	// 1. Seed 20,000 historical completed tasks across 200 directories (half standalone, half batch children).
	histParent := models.StrmGenerationTask{
		Source:      models.StrmGenerationSourceWebhook,
		TaskType:    models.StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  syncPath.ID,
		AccountId:   syncPath.AccountId,
		RequestId:   "strm_hist_parent",
		Status:      models.StrmGenerationStatusCompleted,
		TotalItems:  webhookDedupHistoricalTasks / 2,
		RequestHash: models.BuildStrmRequestHash("webhook:hist_parent", fmt.Sprint(syncPath.ID)),
	}
	if err := db.Db.Create(&histParent).Error; err != nil {
		t.Fatalf("seed historical parent task failed: %v", err)
	}

	histRows := make([]models.StrmGenerationTask, webhookDedupHistoricalTasks)
	for i := range webhookDedupHistoricalTasks {
		parentID := uint(0)
		if i%2 == 1 {
			parentID = histParent.ID
		}
		dir := fmt.Sprintf("/remote/hist-%03d", i%200)
		name := fmt.Sprintf("hist_%05d.mkv", i)
		fid := fmt.Sprintf("fid_hist_%05d", i)
		pc := fmt.Sprintf("pc_hist_%05d", i)
		histRows[i] = models.StrmGenerationTask{
			Source:       models.StrmGenerationSourceWebhook,
			TaskType:     models.StrmGenerationTaskTypeFile,
			ParentTaskId: parentID,
			SyncPathId:   syncPath.ID,
			AccountId:    syncPath.AccountId,
			RequestId:    fmt.Sprintf("strm_hist_%05d", i),
			FileId:       fid,
			PickCode:     pc,
			Path:         dir,
			FileName:     name,
			FileSize:     1 << 20,
			Mtime:        1_700_000_000_000 + int64(i)*1000,
			Status:       models.StrmGenerationStatusCompleted,
			RequestHash:  fmt.Sprintf("archived:hist:%d:%05d", syncPath.ID, i),
		}
	}
	if err := db.Db.CreateInBatches(&histRows, 500).Error; err != nil {
		t.Fatalf("seed historical strm_generation_tasks failed: %v", err)
	}

	// 2. Seed 500 active standalone tasks (pending / running / finalizing) for batch->standalone dedup.
	standaloneRows := make([]models.StrmGenerationTask, webhookDedupActiveSingle)
	for i := range webhookDedupActiveSingle {
		item := WebhookFileItem{
			FileID:   fmt.Sprintf("fid_sa_%04d", i),
			PickCode: fmt.Sprintf("pc_sa_%04d", i),
			Path:     fmt.Sprintf("/remote/active/sa-%02d", i%50),
			FileName: fmt.Sprintf("sa_%04d.mkv", i),
		}
		standaloneRows[i] = models.StrmGenerationTask{
			Source:      models.StrmGenerationSourceWebhook,
			TaskType:    models.StrmGenerationTaskTypeFile,
			SyncPathId:  syncPath.ID,
			AccountId:   syncPath.AccountId,
			RequestId:   fmt.Sprintf("strm_act_sa_%04d", i),
			FileId:      item.FileID,
			PickCode:    item.PickCode,
			Path:        item.Path,
			FileName:    item.FileName,
			FileSize:    1 << 20,
			Mtime:       1_700_010_000_000 + int64(i)*1000,
			Status:      webhookDedupActiveStatus(i),
			RequestHash: webhookFileContentHash(syncPath.ID, 0, models.StrmGenerationTaskTypeFile, false, false, item),
		}
	}
	if err := db.Db.CreateInBatches(&standaloneRows, 250).Error; err != nil {
		t.Fatalf("seed active standalone strm_generation_tasks failed: %v", err)
	}
	standaloneIDs := make([]uint, webhookDedupActiveSingle)
	for i := range standaloneRows {
		standaloneIDs[i] = standaloneRows[i].ID
	}

	// 3. Seed 500 active batch child tasks across 5 waiting_children parents for single->batch dedup.
	childrenPerParent := webhookDedupActiveChildren / webhookDedupActiveParents
	parentRows := make([]models.StrmGenerationTask, webhookDedupActiveParents)
	for p := range webhookDedupActiveParents {
		parentRows[p] = models.StrmGenerationTask{
			Source:      models.StrmGenerationSourceWebhook,
			TaskType:    models.StrmGenerationTaskTypeBatchFiles,
			SyncPathId:  syncPath.ID,
			AccountId:   syncPath.AccountId,
			RequestId:   fmt.Sprintf("strm_act_bp_%02d", p),
			TotalItems:  childrenPerParent,
			Status:      models.StrmGenerationStatusWaitingChildren,
			RequestHash: models.BuildStrmRequestHash("webhook:seed_parent", fmt.Sprint(syncPath.ID), fmt.Sprint(p)),
		}
	}
	if err := db.Db.Create(&parentRows).Error; err != nil {
		t.Fatalf("seed active batch parent tasks failed: %v", err)
	}

	childRows := make([]models.StrmGenerationTask, webhookDedupActiveChildren)
	for i := range webhookDedupActiveChildren {
		parent := parentRows[i/childrenPerParent]
		item := WebhookFileItem{
			FileID:   fmt.Sprintf("fid_bc_%04d", i),
			PickCode: fmt.Sprintf("pc_bc_%04d", i),
			Path:     fmt.Sprintf("/remote/active/bc-%02d", i%50),
			FileName: fmt.Sprintf("bc_%04d.mkv", i),
		}
		canonKey := canonicalWebhookItemKey(models.SourceType115, WebhookFileActionUpsert, item)
		childRows[i] = models.StrmGenerationTask{
			Source:       models.StrmGenerationSourceWebhook,
			TaskType:     models.StrmGenerationTaskTypeFile,
			ParentTaskId: parent.ID,
			SyncPathId:   syncPath.ID,
			AccountId:    syncPath.AccountId,
			RequestId:    parent.RequestId,
			FileId:       item.FileID,
			PickCode:     item.PickCode,
			Path:         item.Path,
			FileName:     item.FileName,
			FileSize:     1 << 20,
			Mtime:        1_700_020_000_000 + int64(i)*1000,
			Status:       webhookDedupActiveStatus(i),
			RequestHash:  webhookBatchChildHash(syncPath.ID, parent.ID, models.StrmGenerationTaskTypeFile, false, false, canonKey),
		}
	}
	if err := db.Db.CreateInBatches(&childRows, 250).Error; err != nil {
		t.Fatalf("seed active batch child strm_generation_tasks failed: %v", err)
	}
	batchChildIDs := make([]uint, webhookDedupActiveChildren)
	for i := range childRows {
		batchChildIDs[i] = childRows[i].ID
	}

	return webhookDedupSeedState{
		standaloneIDs: standaloneIDs,
		batchChildIDs: batchChildIDs,
	}
}

func TestPerfWebhookDedupBurst(t *testing.T) {
	workers := webhookDedupDefaultWorkers
	if raw := strings.TrimSpace(os.Getenv("QMS_BENCH_WEBHOOK_WORKERS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 && n <= 32 {
			workers = n
		}
	}
	totalOps := webhookDedupDefaultOps
	if raw := strings.TrimSpace(os.Getenv("QMS_BENCH_WEBHOOK_OPS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 12 {
			totalOps = n
		}
	}

	prevSettings := configsettings.SettingsGlobal
	prevSnap := configruntime.Current()
	prevConfigDir := helpers.ConfigDir

	h := perfdb.OpenProductionBenchDB(t, "webhook-dedup")
	if err := migration.Migrate(); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	helpers.ConfigDir = t.TempDir()
	localRoot := t.TempDir()
	t.Cleanup(func() {
		models.SetStrmGenerationEnqueueHook(nil)
		_ = os.RemoveAll(localRoot)
		configsettings.SettingsGlobal = prevSettings
		if prevSnap.Generation == 0 {
			configruntime.Reset()
		} else {
			configruntime.Publish(prevSnap)
		}
		helpers.ConfigDir = prevConfigDir
	})

	account := &models.Account{
		SourceType: models.SourceType115,
		Name:       "115-webhook-dedup-bench",
		UserId:     "webhook-dedup-user-115",
		Token:      "fixture",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("create account failed: %v", err)
	}
	syncPath := &models.SyncPath{
		AccountId:  account.ID,
		SourceType: models.SourceType115,
		LocalPath:  localRoot,
		RemotePath: "/remote",
		BaseCid:    "root-115",
	}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("create syncPath failed: %v", err)
	}

	seed := seedWebhookDedupTasks(t, syncPath)
	if h.Engine != "sqlite" {
		_ = db.Db.Exec("ANALYZE strm_generation_tasks").Error
	}

	svc := NewWebhookService()
	svc.notify = func() {}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	h.ResetCounters()

	var (
		nextOp            atomic.Int64
		singleOps         atomic.Int64
		batchOps          atomic.Int64
		totalItems        atomic.Int64
		singleReused      atomic.Int64
		singleReplacedNew atomic.Int64
		batchReusedItems  atomic.Int64
		batchReplacedNew  atomic.Int64
		batchFreshNew     atomic.Int64
		errTracker        perftest.DetailedErrorTracker
		latMu             sync.Mutex
		latNs             = make([]int64, 0, totalOps)
		singleLatNs       = make([]int64, 0, totalOps)
		batchLatNs        = make([]int64, 0, totalOps)
	)

	ctx := context.Background()
	started := time.Now()
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			localAll := make([]int64, 0, totalOps/workers+8)
			localSingle := make([]int64, 0, totalOps/workers+8)
			localBatch := make([]int64, 0, totalOps/workers+8)
			for {
				opIdx := int(nextOp.Add(1) - 1)
				if opIdx >= totalOps {
					break
				}
				opStart := time.Now()
				var opErr error
				isBatch := false

				switch opIdx % 6 {
				case 0:
					// Single -> active batch child dedup via file_id + path.
					target := opIdx % webhookDedupActiveChildren
					res, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
						SyncPathID: syncPath.ID,
						WebhookFileItem: WebhookFileItem{
							FileID:   fmt.Sprintf("fid_bc_%04d", target),
							PickCode: fmt.Sprintf("pc_bc_%04d", target),
							Path:     fmt.Sprintf("/remote/active/bc-%02d", target%50),
							FileName: fmt.Sprintf("bc_%04d.mkv", target),
						},
					})
					if err != nil {
						opErr = err
					} else if res.ReusedCount != 1 || len(res.TaskIDs) != 1 || res.TaskIDs[0] != seed.batchChildIDs[target] {
						opErr = fmt.Errorf("case0 expected batch child reuse id=%d got res=%+v", seed.batchChildIDs[target], res)
					} else {
						singleReused.Add(1)
					}
					singleOps.Add(1)
					totalItems.Add(1)

				case 1:
					// Single -> active batch child dedup via (path, file_name) partial index (empty file_id).
					target := opIdx % webhookDedupActiveChildren
					res, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
						SyncPathID: syncPath.ID,
						WebhookFileItem: WebhookFileItem{
							PickCode: fmt.Sprintf("pc_bc_%04d", target),
							Path:     fmt.Sprintf("/remote/active/bc-%02d", target%50),
							FileName: fmt.Sprintf("bc_%04d.mkv", target),
						},
					})
					if err != nil {
						opErr = err
					} else if res.ReusedCount != 1 || len(res.TaskIDs) != 1 || res.TaskIDs[0] != seed.batchChildIDs[target] {
						opErr = fmt.Errorf("case1 expected path-only batch child reuse id=%d got res=%+v", seed.batchChildIDs[target], res)
					} else {
						singleReused.Add(1)
					}
					singleOps.Add(1)
					totalItems.Add(1)

				case 2:
					// Single replacement with differing pick_code MUST NOT reuse existing active batch child.
					target := opIdx % webhookDedupActiveChildren
					res, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
						SyncPathID: syncPath.ID,
						WebhookFileItem: WebhookFileItem{
							FileID:   fmt.Sprintf("fid_bc_%04d", target),
							PickCode: fmt.Sprintf("pc_bc_replace_%05d", opIdx),
							Path:     fmt.Sprintf("/remote/active/bc-%02d", target%50),
							FileName: fmt.Sprintf("bc_%04d.mkv", target),
						},
					})
					if err != nil {
						opErr = err
					} else if res.ReusedCount != 0 || len(res.TaskIDs) != 1 || res.TaskIDs[0] == seed.batchChildIDs[target] {
						opErr = fmt.Errorf("case2 replacement pick_code reused old id=%d res=%+v", seed.batchChildIDs[target], res)
					} else {
						singleReplacedNew.Add(1)
					}
					singleOps.Add(1)
					totalItems.Add(1)

				case 3:
					// Single fresh miss (no match on file_id or path/name).
					res, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
						SyncPathID: syncPath.ID,
						WebhookFileItem: WebhookFileItem{
							FileID:   fmt.Sprintf("fid_burst_single_%05d", opIdx),
							PickCode: fmt.Sprintf("pc_burst_single_%05d", opIdx),
							Path:     fmt.Sprintf("/remote/burst/single-%02d", opIdx%20),
							FileName: fmt.Sprintf("fresh_single_%05d.mkv", opIdx),
						},
					})
					if err != nil {
						opErr = err
					} else if res.ReusedCount != 0 || len(res.TaskIDs) != 1 {
						opErr = fmt.Errorf("case3 fresh single unexpected res=%+v", res)
					}
					singleOps.Add(1)
					totalItems.Add(1)

				case 4:
					// Batch mixed: 4 file_id dedup + 4 path-only dedup + 2 pick_code replacements + 2 fresh items.
					isBatch = true
					base := (opIdx * 10) % webhookDedupActiveSingle
					items := make([]WebhookFileItem, 12)
					wantIDs := make([]uint, 10)
					for k := range 4 {
						idx := (base + k) % webhookDedupActiveSingle
						wantIDs[k] = seed.standaloneIDs[idx]
						items[k] = WebhookFileItem{
							FileID:   fmt.Sprintf("fid_sa_%04d", idx),
							PickCode: fmt.Sprintf("pc_sa_%04d", idx),
							Path:     fmt.Sprintf("/remote/active/sa-%02d", idx%50),
							FileName: fmt.Sprintf("sa_%04d.mkv", idx),
						}
					}
					for k := 4; k < 8; k++ {
						idx := (base + k) % webhookDedupActiveSingle
						wantIDs[k] = seed.standaloneIDs[idx]
						items[k] = WebhookFileItem{
							PickCode: fmt.Sprintf("pc_sa_%04d", idx),
							Path:     fmt.Sprintf("/remote/active/sa-%02d", idx%50),
							FileName: fmt.Sprintf("sa_%04d.mkv", idx),
						}
					}
					for k := 8; k < 10; k++ {
						idx := (base + k) % webhookDedupActiveSingle
						wantIDs[k] = seed.standaloneIDs[idx]
						items[k] = WebhookFileItem{
							FileID:   fmt.Sprintf("fid_sa_%04d", idx),
							PickCode: fmt.Sprintf("pc_sa_replace_%05d_%d", opIdx, k),
							Path:     fmt.Sprintf("/remote/active/sa-%02d", idx%50),
							FileName: fmt.Sprintf("sa_%04d.mkv", idx),
						}
					}
					for k := 10; k < 12; k++ {
						items[k] = WebhookFileItem{
							FileID:   fmt.Sprintf("fid_burst_bm_%05d_%d", opIdx, k),
							PickCode: fmt.Sprintf("pc_burst_bm_%05d_%d", opIdx, k),
							Path:     fmt.Sprintf("/remote/burst/bm-%02d", (opIdx+k)%20),
							FileName: fmt.Sprintf("fresh_bm_%05d_%d.mkv", opIdx, k),
						}
					}
					res, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
						SyncPathID: syncPath.ID,
						Items:      items,
					})
					if err != nil {
						opErr = err
					} else if res.AcceptedCount != 12 || res.ReusedCount != 8 || res.ParentTaskID == 0 {
						opErr = fmt.Errorf("case4 mixed batch unexpected counts: accepted=%d reused=%d parent=%d", res.AcceptedCount, res.ReusedCount, res.ParentTaskID)
					} else {
						for k := range 8 {
							if !res.Results[k].Reused || res.Results[k].TaskID != wantIDs[k] {
								opErr = fmt.Errorf("case4 item[%d] expected reuse id=%d got=%+v", k, wantIDs[k], res.Results[k])
								break
							}
						}
						if opErr == nil {
							for k := 8; k < 10; k++ {
								if res.Results[k].Reused || res.Results[k].TaskID == wantIDs[k] {
									opErr = fmt.Errorf("case4 replacement item[%d] reused old id=%d got=%+v", k, wantIDs[k], res.Results[k])
									break
								}
							}
						}
						if opErr == nil {
							batchReusedItems.Add(8)
							batchReplacedNew.Add(2)
							batchFreshNew.Add(2)
						}
					}
					batchOps.Add(1)
					totalItems.Add(12)

				default:
					// Case 5: Batch pure-path lookup (no file_id): 6 path-only dedup + 3 pick_code replacements + 3 fresh items.
					isBatch = true
					base := (opIdx * 9) % webhookDedupActiveSingle
					items := make([]WebhookFileItem, 12)
					wantIDs := make([]uint, 9)
					for k := range 6 {
						idx := (base + k) % webhookDedupActiveSingle
						wantIDs[k] = seed.standaloneIDs[idx]
						items[k] = WebhookFileItem{
							PickCode: fmt.Sprintf("pc_sa_%04d", idx),
							Path:     fmt.Sprintf("/remote/active/sa-%02d", idx%50),
							FileName: fmt.Sprintf("sa_%04d.mkv", idx),
						}
					}
					for k := 6; k < 9; k++ {
						idx := (base + k) % webhookDedupActiveSingle
						wantIDs[k] = seed.standaloneIDs[idx]
						items[k] = WebhookFileItem{
							PickCode: fmt.Sprintf("pc_sa_path_replace_%05d_%d", opIdx, k),
							Path:     fmt.Sprintf("/remote/active/sa-%02d", idx%50),
							FileName: fmt.Sprintf("sa_%04d.mkv", idx),
						}
					}
					for k := 9; k < 12; k++ {
						items[k] = WebhookFileItem{
							Path:     fmt.Sprintf("/remote/burst/bp-%02d", (opIdx+k)%20),
							FileName: fmt.Sprintf("fresh_bp_%05d_%d.mkv", opIdx, k),
						}
					}
					res, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
						SyncPathID: syncPath.ID,
						Items:      items,
					})
					if err != nil {
						opErr = err
					} else if res.AcceptedCount != 12 || res.ReusedCount != 6 || res.ParentTaskID == 0 {
						opErr = fmt.Errorf("case5 path batch unexpected counts: accepted=%d reused=%d parent=%d", res.AcceptedCount, res.ReusedCount, res.ParentTaskID)
					} else {
						for k := range 6 {
							if !res.Results[k].Reused || res.Results[k].TaskID != wantIDs[k] {
								opErr = fmt.Errorf("case5 item[%d] expected reuse id=%d got=%+v", k, wantIDs[k], res.Results[k])
								break
							}
						}
						if opErr == nil {
							for k := 6; k < 9; k++ {
								if res.Results[k].Reused || res.Results[k].TaskID == wantIDs[k] {
									opErr = fmt.Errorf("case5 replacement item[%d] reused old id=%d got=%+v", k, wantIDs[k], res.Results[k])
									break
								}
							}
						}
						if opErr == nil {
							batchReusedItems.Add(6)
							batchReplacedNew.Add(3)
							batchFreshNew.Add(3)
						}
					}
					batchOps.Add(1)
					totalItems.Add(12)
				}

				dt := time.Since(opStart).Nanoseconds()
				localAll = append(localAll, dt)
				if isBatch {
					localBatch = append(localBatch, dt)
				} else {
					localSingle = append(localSingle, dt)
				}
				if opErr != nil {
					errTracker.RecordError(opErr)
				} else {
					errTracker.RecordSuccess()
				}
			}

			latMu.Lock()
			latNs = append(latNs, localAll...)
			singleLatNs = append(singleLatNs, localSingle...)
			batchLatNs = append(batchLatNs, localBatch...)
			latMu.Unlock()
		}()
	}
	wg.Wait()
	elapsed := time.Since(started)

	sqlCount := h.SQL.SQLCount.Load()
	sqlNs := h.SQL.SQLElapsedNs.Load()
	txCount := h.Tx.TxCount.Load()
	txRollback := h.Tx.TxRollbackCount.Load()
	txNs := h.Tx.TxElapsedNs.Load()
	sqlErrs := h.SQL.Errors.Snapshot()
	opErrs := errTracker.Snapshot()
	samples := errTracker.Samples()
	if len(samples) == 0 {
		samples = h.SQL.Errors.Samples()
	}

	dbSizeMB := h.DBSizeMB()
	pgTables := perftest.PostgresTableSizesMB(db.Db, "strm_generation_tasks", "strm_webhook_requests")
	memStats := perftest.SnapshotMem(memBefore)

	elapsedMs := float64(elapsed.Nanoseconds()) / 1e6
	throughput := float64(totalOps) / (elapsedMs / 1000.0)
	itemsPerSec := float64(totalItems.Load()) / (elapsedMs / 1000.0)

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "webhook-dedup",
		Variant:        h.Variant,
		DurationMs:     perftest.Round4(elapsedMs),
		Throughput:     perftest.Round4(throughput),
		ThroughputUnit: "ops/s",
		LatencyMs:      perftest.ComputeLatency(latNs),
		Errors:         opErrs,
		Mem:            memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"skip_default_transaction": h.SkipTx,
			"workers":                  workers,
			"total_ops":                totalOps,
			"single_ops":               singleOps.Load(),
			"batch_ops":                batchOps.Load(),
			"total_items_submitted":    totalItems.Load(),
			"items_per_sec":            perftest.Round4(itemsPerSec),
			"seeded_active_tasks":      webhookDedupActiveTotal,
			"seeded_historical_tasks":  webhookDedupHistoricalTasks,
			"single_reused_ops":        singleReused.Load(),
			"single_replacement_new":   singleReplacedNew.Load(),
			"batch_reused_items":       batchReusedItems.Load(),
			"batch_replacement_new":    batchReplacedNew.Load(),
			"batch_fresh_new":          batchFreshNew.Load(),
			"single_latency_ms":        perftest.ComputeLatency(singleLatNs),
			"batch_latency_ms":         perftest.ComputeLatency(batchLatNs),
			"sql_count":                sqlCount,
			"sql_cumulative_ms":        perftest.Round4(float64(sqlNs) / 1e6),
			"tx_count":                 txCount,
			"tx_rollback_count":        txRollback,
			"tx_cumulative_ms":         perftest.Round4(float64(txNs) / 1e6),
			"db_size_mb":               dbSizeMB,
			"pg_table_sizes_mb":        pgTables,
			"sql_errors":               sqlErrs,
			"error_samples":            samples,
		},
	})

	if opErrs.ErrorCount > 0 {
		t.Fatalf("webhook dedup burst encountered %d errors (samples=%v)", opErrs.ErrorCount, samples)
	}
}
