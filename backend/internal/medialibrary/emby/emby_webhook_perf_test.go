//go:build perf

package emby

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/clients"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/database/migration"
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
)

const (
	embyWebhookItems               = 500
	embyWebhookDirs                = 50
	embyWebhookLiveItems           = 400
	embyWebhookProducers           = 32
	embyWebhookDefaultEvents       = 4_000
	embyWebhookDrainTimeout        = 15 * time.Minute
	embyWebhookSeedTimeMs    int64 = 1_700_000_000_000
)

type embyWebhookCloudTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (p embyWebhookCloudTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "proapi.115.com" {
		return nil, fmt.Errorf("unexpected emby-webhook 115 host: %s", req.URL.Host)
	}
	fwd := req.Clone(req.Context())
	fwd.URL.Scheme, fwd.URL.Host = p.target.Scheme, p.target.Host
	fwd.Host = p.target.Host
	return p.base.RoundTrip(fwd)
}

type embyWebhookDeleteProvider struct {
	mu          sync.Mutex
	files       map[string]models.EmbyRemoteFile
	deleteCalls atomic.Int64
}

func (p *embyWebhookDeleteProvider) Stat(_ context.Context, file models.EmbyFrozenFile) (models.EmbyRemoteFile, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	remote, ok := p.files[file.FileID]
	if !ok {
		return remote, ErrEmbyRemoteFileAbsent
	}
	return remote, nil
}

func (p *embyWebhookDeleteProvider) List(_ context.Context, file models.EmbyFrozenFile) ([]models.EmbyRemoteFile, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []models.EmbyRemoteFile
	for _, r := range p.files {
		if r.Path == file.Path {
			out = append(out, r)
		}
	}
	return out, nil
}

func (p *embyWebhookDeleteProvider) Delete(_ context.Context, file models.EmbyFrozenFile, guard func() error) (bool, error) {
	if err := guard(); err != nil {
		return false, err
	}
	p.mu.Lock()
	delete(p.files, file.FileID)
	p.mu.Unlock()
	p.deleteCalls.Add(1)
	return true, nil
}

func TestPerfEmbyWebhookBurst(t *testing.T) {
	h := perfdb.OpenProductionBenchDB(t, "emby-webhook")
	if err := migration.Migrate(); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	v115open.SetGlobalExecutorConfig(100, 1_000_000, 1_000_000)
	SetEmbySyncRunning(false)
	strmRoot := t.TempDir()
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = StopWebhookWorker(stopCtx)
		webhookLifecycle.Lock()
		webhookLifecycle.shutdown = false
		webhookLifecycle.worker = nil
		webhookLifecycle.Unlock()
		receiptGate.Lock()
		receiptGate.blocked = false
		receiptGate.Unlock()
		SetEmbySyncRunning(false)
		v115open.SetGlobalExecutorConfig(3, 200, 12_000)
		_ = os.RemoveAll(strmRoot)
	})

	account := models.Account{
		BaseModel:  models.BaseModel{ID: 95_000_001},
		SourceType: models.SourceType115,
		UserId:     "emby-webhook-user",
		Token:      "fixture",
	}
	if err := h.DB.Create(&account).Error; err != nil {
		t.Fatalf("create account failed: %v", err)
	}
	root := models.SyncPath{
		SourceType: models.SourceType115,
		AccountId:  account.ID,
		BaseCid:    "1",
		RemotePath: "/movies",
		LocalPath:  strmRoot,
	}
	if err := h.DB.Create(&root).Error; err != nil {
		t.Fatalf("create syncPath failed: %v", err)
	}
	evidence := models.SyncRootEvidence{
		SyncPathID:      root.ID,
		SourceType:      root.SourceType,
		AccountID:       account.ID,
		AccountIdentity: models.EmbyAccountIdentity(account),
		RootFileID:      root.BaseCid,
		RootPath:        "/movies",
		ObservedAt:      embyWebhookSeedTimeMs,
		Ancestors: []models.EmbyDirectoryAncestor{
			{FileID: "0", Path: "/"},
			{FileID: "1", ParentID: "0", Path: "/movies"},
		},
	}
	if err := h.DB.Transaction(func(tx *gorm.DB) error {
		return models.SaveSyncRootEvidenceTx(tx, evidence, root.BaseCid)
	}); err != nil {
		t.Fatalf("seed root evidence failed: %v", err)
	}

	items := make([]embyclientrestgo.BaseItemDtoV2, 0, embyWebhookItems)
	files := make([]models.SyncFile, 0, embyWebhookItems+embyWebhookDirs)
	directories := make(map[string]string, embyWebhookDirs)
	providerFiles := make(map[string]models.EmbyRemoteFile, embyWebhookItems)
	itemLocalPaths := make([]string, embyWebhookItems)

	for i := range embyWebhookItems {
		folder := i / (embyWebhookItems / embyWebhookDirs)
		id := strconv.Itoa(100_000 + i)
		parentID := strconv.Itoa(200_000 + folder)
		dirName := fmt.Sprintf("movie-%03d", folder)
		localPath := filepath.Join(root.GetFullLocalPath(), dirName, id+".strm")
		itemLocalPaths[i] = localPath
		playback := "http://qms/stream?pickcode=pc-" + id
		if _, exists := directories[parentID]; !exists {
			if err := os.MkdirAll(filepath.Dir(localPath), 0700); err != nil {
				t.Fatal(err)
			}
			directories[parentID] = dirName
			files = append(files, models.SyncFile{
				SourceType:    root.SourceType,
				AccountId:     account.ID,
				SyncPathId:    root.ID,
				FileId:        parentID,
				ParentId:      "1",
				FileName:      dirName,
				RemoteDirPath: "/movies",
				FileType:      v115open.TypeDir,
				LocalFilePath: filepath.Dir(localPath),
			})
		}
		if err := os.WriteFile(localPath, []byte(playback), 0600); err != nil {
			t.Fatal(err)
		}
		fileID := strconv.Itoa(1_000_000 + i)
		files = append(files, models.SyncFile{
			SourceType:     root.SourceType,
			AccountId:      account.ID,
			SyncPathId:     root.ID,
			FileId:         fileID,
			ParentId:       parentID,
			FileName:       id + ".mkv",
			RemoteDirPath:  "/movies/" + dirName,
			LocalFilePath:  localPath,
			V115PickCode:   "pc-" + id,
			RemoteObjectId: fileID,
			ContentSHA1:    "hash-" + id,
			FileSize:       100,
			ModifiedAt:     embyWebhookSeedTimeMs,
			IsVideo:        true,
		})
		providerFiles[fileID] = models.EmbyRemoteFile{
			FileID:   fileID,
			ParentID: parentID,
			FileName: id + ".mkv",
			Path:     "/movies/" + dirName,
			PickCode: "pc-" + id,
			SHA1:     "hash-" + id,
			FileSize: 100,
			MTime:    embyWebhookSeedTimeMs,
		}
		items = append(items, embyclientrestgo.BaseItemDtoV2{
			Id:        id,
			Type:      "Movie",
			Name:      "movie " + id,
			Path:      localPath,
			ParentId:  parentID,
			PartCount: 1,
			MediaSources: []embyclientrestgo.MediaSource{
				{ID: "source-" + id, ItemID: id, Path: playback},
			},
		})
	}
	if err := h.DB.CreateInBatches(&files, 250).Error; err != nil {
		t.Fatalf("seed sync_files failed: %v", err)
	}

	var deletedPhase atomic.Bool
	byID := make(map[string]embyclientrestgo.BaseItemDtoV2, len(items))
	byPath := make(map[string]embyclientrestgo.BaseItemDtoV2, len(items))
	deletedIDs := make(map[string]bool, embyWebhookItems-embyWebhookLiveItems)
	for i, it := range items {
		byID[it.Id] = it
		byPath[it.Path] = it
		if i >= embyWebhookLiveItems {
			deletedIDs[it.Id] = true
		}
	}

	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		isDel := func(id string) bool {
			return deletedPhase.Load() && deletedIDs[id]
		}
		switch {
		case r.URL.Path == "/System/Info/Public" || r.URL.Path == "/emby/System/Info/Public":
			fmt.Fprint(w, `{"Id":"performance-server","ProductName":"Emby","Version":"4.8.0"}`)
		case r.URL.Path == "/emby/Users":
			fmt.Fprint(w, `[{"Id":"user","Policy":{"EnableAllFolders":true}}]`)
		case r.URL.Path == "/emby/Library/MediaFolders":
			fmt.Fprint(w, `{"Items":[{"Id":"lib","Name":"Movies"}]}`)
		case r.URL.Path == "/emby/Library/VirtualFolders":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"ItemId": "lib", "Name": "Movies", "Locations": []string{root.GetFullLocalPath()}},
			})
		case r.URL.Path == "/emby/Items":
			q := r.URL.Query()
			if idsParam := q.Get("Ids"); idsParam != "" {
				matched := make([]embyclientrestgo.BaseItemDtoV2, 0)
				for _, id := range strings.Split(idsParam, ",") {
					id = strings.TrimSpace(id)
					if it, ok := byID[id]; ok && !isDel(id) {
						matched = append(matched, it)
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"Items": matched, "TotalRecordCount": len(matched)})
				return
			}
			if pathParam := q.Get("Path"); pathParam != "" {
				matched := make([]embyclientrestgo.BaseItemDtoV2, 0)
				if it, ok := byPath[pathParam]; ok && !isDel(it.Id) {
					matched = append(matched, it)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"Items": matched, "TotalRecordCount": len(matched)})
				return
			}
			var live []embyclientrestgo.BaseItemDtoV2
			if deletedPhase.Load() {
				live = items[:embyWebhookLiveItems]
			} else {
				live = items
			}
			if q.Get("StartIndex") != "" || q.Get("Limit") != "" {
				start, _ := strconv.Atoi(q.Get("StartIndex"))
				limit, _ := strconv.Atoi(q.Get("Limit"))
				if limit <= 0 {
					limit = len(live)
				}
				if start >= len(live) {
					_ = json.NewEncoder(w).Encode(map[string]any{"Items": []embyclientrestgo.BaseItemDtoV2{}, "TotalRecordCount": len(live)})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"Items": live[start:min(start+limit, len(live))], "TotalRecordCount": len(live)})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": live, "TotalRecordCount": len(live)})
		case strings.HasSuffix(r.URL.Path, "/Ancestors"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/emby/Items/"), "/Ancestors")
			it, ok := byID[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Id": it.ParentId, "Type": "Folder", "Path": filepath.Dir(it.Path), "IsFolder": true},
				{"Id": "lib", "Type": "CollectionFolder", "Path": root.GetFullLocalPath(), "IsFolder": true},
			})
		case strings.HasSuffix(r.URL.Path, "/AdditionalParts"):
			fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(embySrv.Close)

	cloudSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("file_id")
		name, ok := directories[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": true,
			"code":  0,
			"data": map[string]any{
				"file_id":       id,
				"file_name":     name,
				"file_category": "0",
				"paths":         []map[string]string{{"file_id": "0", "file_name": ""}, {"file_id": "1", "file_name": "movies"}},
			},
		})
	}))
	t.Cleanup(cloudSrv.Close)

	cloudURL, err := url.Parse(cloudSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	clients.Get115Client(&account).SetTransport(embyWebhookCloudTransport{target: cloudURL, base: transport})

	_ = h.DB.Where("1 = 1").Delete(&models.MediaServerConfig{}).Error
	config := models.MediaServerConfig{
		MediaServerType:      models.MediaServerEmby,
		ServerURL:            embySrv.URL,
		APIKey:               "fixture",
		SyncEnabled:          true,
		Enabled:              true,
		SyncAllLibraries:     true,
		DeleteNetdiskEnabled: true,
	}
	if err := h.DB.Create(&config).Error; err != nil {
		t.Fatalf("create media server config failed: %v", err)
	}

	if processed, err := PerformEmbySync(); err != nil || processed != embyWebhookItems {
		t.Fatalf("baseline PerformEmbySync failed: processed=%d err=%v", processed, err)
	}

	deletedPhase.Store(true)
	for i := embyWebhookLiveItems; i < embyWebhookItems; i++ {
		_ = os.Remove(itemLocalPaths[i])
	}

	delProv := &embyWebhookDeleteProvider{files: providerFiles}
	startPerfWebhookWorker := func() error {
		webhookLifecycle.Lock()
		defer webhookLifecycle.Unlock()
		if webhookLifecycle.shutdown {
			return ErrWebhookUnavailable
		}
		if webhookLifecycle.worker != nil {
			select {
			case <-webhookLifecycle.worker.done:
				webhookLifecycle.worker = nil
			default:
				return fmt.Errorf("unexpected active webhook worker before emby-webhook start")
			}
		}
		receiptGate.Lock()
		active := receiptGate.active
		receiptGate.Unlock()
		if active > 0 {
			return ErrWebhookUnavailable
		}
		workerCtx, cancel := context.WithCancel(context.Background())
		if err := RecoverEmbyWebhookWork(workerCtx); err != nil {
			cancel()
			return err
		}
		worker := &webhookWorker{
			cancel:   cancel,
			done:     make(chan struct{}),
			verify:   verifyEmbyDeletion,
			provider: func(models.EmbyFrozenFile) (EmbyDeleteProvider, error) { return delProv, nil },
			serviceWake: map[models.MediaServerType]chan struct{}{
				models.MediaServerEmby:     make(chan struct{}, 1),
				models.MediaServerJellyfin: make(chan struct{}, 1),
			},
		}
		webhookLifecycle.worker = worker
		receiptGate.Lock()
		receiptGate.blocked = false
		receiptGate.Unlock()
		go worker.run(workerCtx)
		return nil
	}
	if err := startPerfWebhookWorker(); err != nil {
		t.Fatalf("start emby-webhook worker failed: %v", err)
	}

	totalEvents := embyWebhookDefaultEvents
	if v := strings.TrimSpace(os.Getenv("QMS_BENCH_EMBY_WEBHOOK_EVENTS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			totalEvents = n
		}
	}
	envelopes := make([]models.EmbyWebhookEnvelope, totalEvents)
	for i := range totalEvents {
		switch i % 5 {
		case 0, 1:
			idx := (i * 7) % embyWebhookLiveItems
			envelopes[i] = models.EmbyWebhookEnvelope{
				MediaServerType: models.MediaServerEmby,
				Event:           "library.new",
				ServerID:        "performance-server",
				ItemID:          items[idx].Id,
				ItemType:        "Movie",
				ItemPath:        items[idx].Path,
				Source:          "emby-webhook-bench",
			}
		case 2, 3:
			idx := (i * 11) % embyWebhookLiveItems
			envelopes[i] = models.EmbyWebhookEnvelope{
				MediaServerType: models.MediaServerEmby,
				Event:           "library.modified",
				ServerID:        "performance-server",
				ItemID:          items[idx].Id,
				ItemType:        "Movie",
				ItemPath:        items[idx].Path,
				Source:          "emby-webhook-bench",
			}
		default:
			idx := embyWebhookLiveItems + ((i / 5) % (embyWebhookItems - embyWebhookLiveItems))
			envelopes[i] = models.EmbyWebhookEnvelope{
				MediaServerType: models.MediaServerEmby,
				Event:           "library.deleted",
				ServerID:        "performance-server",
				ItemID:          items[idx].Id,
				ItemType:        "Movie",
				ItemPath:        items[idx].Path,
				Source:          "emby-webhook-bench",
			}
		}
	}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	h.ResetCounters()

	var enqueueErrs perftest.DetailedErrorTracker
	enqueueLats := make([][]int64, embyWebhookProducers)
	startBarrier := make(chan struct{})
	var prodWG sync.WaitGroup
	ctx := context.Background()

	for p := range embyWebhookProducers {
		start := p * (totalEvents / embyWebhookProducers)
		end := start + (totalEvents / embyWebhookProducers)
		if p == embyWebhookProducers-1 {
			end = totalEvents
		}
		enqueueLats[p] = make([]int64, end-start)
		prodWG.Add(1)
		go func(pid, sIdx, eIdx int) {
			defer prodWG.Done()
			lats := enqueueLats[pid]
			<-startBarrier
			for j := sIdx; j < eIdx; j++ {
				t0 := time.Now()
				_, err := ReceiveWebhook(ctx, envelopes[j])
				lats[j-sIdx] = time.Since(t0).Nanoseconds()
				if err != nil {
					enqueueErrs.RecordError(err)
				} else {
					enqueueErrs.RecordSuccess()
				}
			}
		}(p, start, end)
	}

	burstT0 := time.Now()
	close(startBarrier)
	prodWG.Wait()
	enqueueDur := time.Since(burstT0)

	deadline := time.Now().Add(embyWebhookDrainTimeout)
	for {
		var active int64
		if err := h.DB.Model(&models.EmbyWebhookRecord{}).
			Where("status NOT IN ?", []string{models.EmbyWebhookDone, models.EmbyWebhookUnresolved}).
			Count(&active).Error; err != nil {
			t.Fatalf("count active webhook records failed: %v", err)
		}
		if active == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("webhook drain timed out with %d active records remaining", active)
		}
		time.Sleep(25 * time.Millisecond)
	}
	e2eDur := time.Since(burstT0)
	drainTailDur := e2eDur - enqueueDur

	totalSQL := h.SQL.SQLCount.Load()
	totalSQLNs := h.SQL.SQLElapsedNs.Load()
	totalTx := h.Tx.TxCount.Load()
	totalTxRollback := h.Tx.TxRollbackCount.Load()
	totalTxNs := h.Tx.TxElapsedNs.Load()
	sqlErrSnap := h.SQL.Errors.Snapshot()

	var doneCnt, unresolvedCnt, retryAttemptsSum, targetsCnt, obsIndexCnt int64
	_ = h.DB.Model(&models.EmbyWebhookRecord{}).Where("status = ?", models.EmbyWebhookDone).Count(&doneCnt).Error
	_ = h.DB.Model(&models.EmbyWebhookRecord{}).Where("status = ?", models.EmbyWebhookUnresolved).Count(&unresolvedCnt).Error
	_ = h.DB.Model(&models.EmbyWebhookRecord{}).Select("COALESCE(SUM(attempts), 0)").Scan(&retryAttemptsSum).Error
	_ = h.DB.Model(&models.EmbyWebhookTarget{}).Count(&targetsCnt).Error
	_ = h.DB.Model(&models.EmbyObservedEvidenceIndex{}).Count(&obsIndexCnt).Error
	var unresReasons, targetReasons []string
	if unresolvedCnt > 0 {
		_ = h.DB.Model(&models.EmbyWebhookRecord{}).Where("status = ?", models.EmbyWebhookUnresolved).Distinct("reason").Limit(5).Pluck("reason", &unresReasons).Error
		_ = h.DB.Model(&models.EmbyWebhookTarget{}).Where("reason <> ''").Distinct("reason").Limit(5).Pluck("reason", &targetReasons).Error
	}

	allEnqLats := make([]int64, 0, totalEvents)
	for _, s := range enqueueLats {
		allEnqLats = append(allEnqLats, s...)
	}

	enqErrSnap := enqueueErrs.Snapshot()
	combinedErrs := enqErrSnap
	if sqlErrSnap.ErrorCount > 0 && combinedErrs.ErrorCount == 0 {
		combinedErrs.ErrorCount = sqlErrSnap.ErrorCount
		combinedErrs.DeadlockCount = sqlErrSnap.DeadlockCount
		combinedErrs.SQLiteBusyCount = sqlErrSnap.SQLiteBusyCount
		combinedErrs.TimeoutCount = sqlErrSnap.TimeoutCount
		combinedErrs.OtherErrorCount = sqlErrSnap.OtherErrorCount
		if combinedErrs.TotalOps > 0 {
			combinedErrs.ErrorRatePct = perftest.Round4(float64(combinedErrs.ErrorCount) * 100.0 / float64(combinedErrs.TotalOps))
		}
	}

	errorSamples := enqueueErrs.Samples()
	if len(errorSamples) == 0 {
		errorSamples = h.SQL.Errors.Samples()
	}

	memStats := perftest.SnapshotMem(memBefore)
	dbSizeMB := h.DBSizeMB()

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "emby-webhook",
		Variant:        h.Variant,
		DurationMs:     perftest.Round4(float64(e2eDur.Nanoseconds()) / 1e6),
		Throughput:     perftest.Round4(float64(totalEvents) / enqueueDur.Seconds()),
		ThroughputUnit: "enqueues/s",
		LatencyMs:      perftest.ComputeLatency(allEnqLats),
		Errors:         combinedErrs,
		Mem:            memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"skip_default_transaction": h.SkipTx,
			"sql_count":                totalSQL,
			"sql_cumulative_ms":        perftest.Round4(float64(totalSQLNs) / 1e6),
			"tx_count":                 totalTx,
			"tx_rollback_count":        totalTxRollback,
			"tx_cumulative_ms":         perftest.Round4(float64(totalTxNs) / 1e6),
			"db_size_mb":               dbSizeMB,
			"error_samples":            errorSamples,

			"enqueue_duration_ms":    perftest.Round4(float64(enqueueDur.Nanoseconds()) / 1e6),
			"enqueue_qps":            perftest.Round4(float64(totalEvents) / enqueueDur.Seconds()),
			"enqueue_errors":         enqErrSnap,
			"e2e_drain_duration_ms":  perftest.Round4(float64(e2eDur.Nanoseconds()) / 1e6),
			"e2e_drain_events_per_s": perftest.Round4(float64(totalEvents) / e2eDur.Seconds()),
			"drain_tail_duration_ms": perftest.Round4(float64(drainTailDur.Nanoseconds()) / 1e6),

			"records_done":          doneCnt,
			"records_unresolved":    unresolvedCnt,
			"unresolved_reasons":    unresReasons,
			"target_reasons":        targetReasons,
			"retry_attempts_sum":    retryAttemptsSum,
			"webhook_targets_count": targetsCnt,
			"observed_index_count":  obsIndexCnt,
			"remote_delete_calls":   delProv.deleteCalls.Load(),

			"sql_error_count":       sqlErrSnap.ErrorCount,
			"sql_deadlock_count":    sqlErrSnap.DeadlockCount,
			"sql_sqlite_busy_count": sqlErrSnap.SQLiteBusyCount,
			"sql_timeout_count":     sqlErrSnap.TimeoutCount,
			"sql_other_error_count": sqlErrSnap.OtherErrorCount,
			"sql_error_samples":     h.SQL.Errors.Samples(),
		},
	})
}
