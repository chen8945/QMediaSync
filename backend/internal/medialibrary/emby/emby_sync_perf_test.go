//go:build perf

package emby

import (
	"crypto/sha256"
	"encoding/hex"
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
	embySyncItems             = 20_000
	embySyncDirectories       = 2_000
	embySyncSeedTimeMs  int64 = 1_700_000_000_000
)

func embySyncItemID(kind string, number int) string {
	if kind == "guid" {
		sum := sha256.Sum256([]byte("qms-jellyfin-item-" + strconv.Itoa(number)))
		sum[6] = sum[6]&0x0f | 0x40
		sum[8] = sum[8]&0x3f | 0x80
		return hex.EncodeToString(sum[:16])
	}
	return strconv.Itoa(number)
}

type embySyncCloudTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (p embySyncCloudTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "proapi.115.com" {
		return nil, fmt.Errorf("unexpected emby-sync 115 host: %s", req.URL.Host)
	}
	fwd := req.Clone(req.Context())
	fwd.URL.Scheme, fwd.URL.Host = p.target.Scheme, p.target.Host
	fwd.Host = p.target.Host
	return p.base.RoundTrip(fwd)
}

func TestPerfEmbySync(t *testing.T) {
	idKind := strings.ToLower(strings.TrimSpace(os.Getenv("QMS_BENCH_EMBY_ID_MODE")))
	switch idKind {
	case "":
		idKind = "numeric"
	case "numeric", "guid":
	default:
		t.Fatalf("unsupported QMS_BENCH_EMBY_ID_MODE: %q (want numeric or guid)", idKind)
	}

	h := perfdb.OpenProductionBenchDB(t, "emby-sync-"+idKind)
	if err := migration.Migrate(); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	v115open.SetGlobalExecutorConfig(100, 1_000_000, 1_000_000)
	SetEmbySyncRunning(false)
	strmRoot := t.TempDir()
	t.Cleanup(func() {
		SetEmbySyncRunning(false)
		v115open.SetGlobalExecutorConfig(3, 200, 12_000)
		_ = os.RemoveAll(strmRoot)
	})

	account := models.Account{
		BaseModel:  models.BaseModel{ID: 90_000_001},
		SourceType: models.SourceType115,
		UserId:     "emby-sync-user",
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
		ObservedAt:      embySyncSeedTimeMs,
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

	items := make([]embyclientrestgo.BaseItemDtoV2, 0, embySyncItems)
	files := make([]models.SyncFile, 0, embySyncItems+embySyncDirectories)
	directories := make(map[string]string, embySyncDirectories)
	for i := range embySyncItems {
		folder := i / (embySyncItems / embySyncDirectories)
		numericID := strconv.Itoa(100_000 + i)
		parentID := strconv.Itoa(200_000 + folder)
		id := embySyncItemID(idKind, 100_000+i)
		dirName := "movie-" + strconv.Itoa(folder)
		localPath := filepath.Join(root.GetFullLocalPath(), dirName, numericID+".strm")
		playback := "http://qms/stream?pickcode=pc-" + numericID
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
			FileName:       numericID + ".mkv",
			RemoteDirPath:  "/movies/" + dirName,
			LocalFilePath:  localPath,
			V115PickCode:   "pc-" + numericID,
			RemoteObjectId: fileID,
			ContentSHA1:    "hash-" + numericID,
			FileSize:       100,
			ModifiedAt:     embySyncSeedTimeMs,
			IsVideo:        true,
		})
		items = append(items, embyclientrestgo.BaseItemDtoV2{
			Id:        id,
			Type:      "Movie",
			Name:      "movie " + numericID,
			Path:      localPath,
			ParentId:  parentID,
			PartCount: 1,
			MediaSources: []embyclientrestgo.MediaSource{
				{ID: "source-" + numericID, ItemID: id, Path: playback},
			},
		})
	}
	if err := h.DB.CreateInBatches(&files, 500).Error; err != nil {
		t.Fatalf("seed sync_files failed: %v", err)
	}

	var embyHTTP, cloudHTTP atomic.Int64
	byID := make(map[string]embyclientrestgo.BaseItemDtoV2, len(items))
	for _, it := range items {
		byID[it.Id] = it
	}
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		embyHTTP.Add(1)
		w.Header().Set("Content-Type", "application/json")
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
			start, _ := strconv.Atoi(r.URL.Query().Get("StartIndex"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("Limit"))
			if start < 0 || start >= len(items) || limit <= 0 {
				http.Error(w, "invalid pagination", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items":            items[start:min(start+limit, len(items))],
				"TotalRecordCount": len(items),
			})
		case strings.HasSuffix(r.URL.Path, "/Ancestors"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/emby/Items/"), "/Ancestors")
			item, ok := byID[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Id": item.ParentId, "Type": "Folder", "Path": filepath.Dir(item.Path), "IsFolder": true},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(embySrv.Close)

	cloudSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cloudHTTP.Add(1)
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
	clients.Get115Client(&account).SetTransport(embySyncCloudTransport{target: cloudURL, base: transport})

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

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	var totalErrs perftest.DetailedErrorTracker
	var totalSQL, totalTx, totalTxRollback int64
	var totalSQLNs, totalTxNs int64

	// --- Phase 1: full_sync ---
	h.ResetCounters()
	t0 := time.Now()
	processedFull, err := PerformEmbySync()
	fullDur := time.Since(t0)
	fullSQL := h.SQL.SQLCount.Load()
	fullSQLNs := h.SQL.SQLElapsedNs.Load()
	fullTx := h.Tx.TxCount.Load()
	fullTxNs := h.Tx.TxElapsedNs.Load()
	fullSQLErrs := h.SQL.Errors.Snapshot()
	totalSQL += fullSQL
	totalSQLNs += fullSQLNs
	totalTx += fullTx
	totalTxRollback += h.Tx.TxRollbackCount.Load()
	totalTxNs += fullTxNs
	if err != nil {
		totalErrs.RecordError(err)
		t.Fatalf("full_sync failed: %v", err)
	}
	if processedFull != embySyncItems {
		t.Fatalf("full_sync processed=%d want=%d", processedFull, embySyncItems)
	}
	if fullSQLErrs.ErrorCount > 0 {
		for _, s := range h.SQL.Errors.Samples() {
			totalErrs.RecordError(fmt.Errorf("full_sync sql: %s", s))
		}
	} else {
		totalErrs.RecordSuccessN(embySyncItems)
	}

	// --- Phase 2: incremental_sync ---
	h.ResetCounters()
	t0 = time.Now()
	processedIncr, err := PerformEmbyIncrementalSync()
	incrDur := time.Since(t0)
	incrSQL := h.SQL.SQLCount.Load()
	incrSQLNs := h.SQL.SQLElapsedNs.Load()
	incrTx := h.Tx.TxCount.Load()
	incrTxNs := h.Tx.TxElapsedNs.Load()
	incrSQLErrs := h.SQL.Errors.Snapshot()
	totalSQL += incrSQL
	totalSQLNs += incrSQLNs
	totalTx += incrTx
	totalTxRollback += h.Tx.TxRollbackCount.Load()
	totalTxNs += incrTxNs
	if err != nil {
		totalErrs.RecordError(err)
		t.Fatalf("incremental_sync failed: %v", err)
	}
	if processedIncr != embySyncItems {
		t.Fatalf("incremental_sync processed=%d want=%d", processedIncr, embySyncItems)
	}
	if incrSQLErrs.ErrorCount > 0 {
		for _, s := range h.SQL.Errors.Samples() {
			totalErrs.RecordError(fmt.Errorf("incremental_sync sql: %s", s))
		}
	} else {
		totalErrs.RecordSuccessN(embySyncItems)
	}

	// --- Phase 3: index_single_500 ---
	h.ResetCounters()
	singleLats := make([]int64, 500)
	t0 = time.Now()
	for i := range 500 {
		key := items[(i*37)%embySyncItems].Id
		q0 := time.Now()
		var found []models.EmbyMediaSyncFile
		qErr := h.DB.Where("item_id = ?", key).Order("id").Find(&found).Error
		singleLats[i] = time.Since(q0).Nanoseconds()
		if qErr != nil {
			totalErrs.RecordError(qErr)
		} else if len(found) != 1 {
			totalErrs.RecordError(fmt.Errorf("index_single key=%s len=%d", key, len(found)))
		} else {
			totalErrs.RecordSuccess()
		}
	}
	singleDur := time.Since(t0)
	singleSQL := h.SQL.SQLCount.Load()
	singleTx := h.Tx.TxCount.Load()
	singleTxNs := h.Tx.TxElapsedNs.Load()
	totalSQL += singleSQL
	totalSQLNs += h.SQL.SQLElapsedNs.Load()
	totalTx += singleTx
	totalTxRollback += h.Tx.TxRollbackCount.Load()
	totalTxNs += singleTxNs

	// --- Phase 4: index_batch4_200 ---
	h.ResetCounters()
	batch4Lats := make([]int64, 200)
	t0 = time.Now()
	for i := range 200 {
		keys := []string{
			items[(i*13)%embySyncItems].Id,
			items[(i*13+embySyncItems/4)%embySyncItems].Id,
			items[(i*13+embySyncItems/2)%embySyncItems].Id,
			items[(i*13+3*embySyncItems/4)%embySyncItems].Id,
		}
		q0 := time.Now()
		var found []models.EmbyMediaSyncFile
		qErr := h.DB.Where("item_id IN ?", keys).Order("id").Find(&found).Error
		batch4Lats[i] = time.Since(q0).Nanoseconds()
		if qErr != nil {
			totalErrs.RecordError(qErr)
		} else if len(found) != 4 {
			totalErrs.RecordError(fmt.Errorf("index_batch4 i=%d len=%d", i, len(found)))
		} else {
			totalErrs.RecordSuccess()
		}
	}
	batch4Dur := time.Since(t0)
	batch4SQL := h.SQL.SQLCount.Load()
	batch4Tx := h.Tx.TxCount.Load()
	batch4TxNs := h.Tx.TxElapsedNs.Load()
	totalSQL += batch4SQL
	totalSQLNs += h.SQL.SQLElapsedNs.Load()
	totalTx += batch4Tx
	totalTxRollback += h.Tx.TxRollbackCount.Load()
	totalTxNs += batch4TxNs

	dbSizeMB := h.DBSizeMB()
	pgTables := perftest.PostgresTableSizesMB(h.DB, "media_server_items", "media_server_item_sync_files")

	// --- Phase 5: snapshot_cleanup_20k ---
	var latestCfg models.MediaServerConfig
	if err := h.DB.First(&latestCfg, config.ID).Error; err != nil {
		t.Fatalf("reload config failed: %v", err)
	}
	token, err := BeginEmbyIndexRead("performance-server", &latestCfg)
	if err != nil {
		t.Fatalf("BeginEmbyIndexRead failed: %v", err)
	}
	h.ResetCounters()
	t0 = time.Now()
	cleanErr := CleanupEmbyLibrarySnapshot(token, "lib", "perf-cleanup-next-run")
	cleanDur := time.Since(t0)
	cleanSQL := h.SQL.SQLCount.Load()
	cleanSQLNs := h.SQL.SQLElapsedNs.Load()
	cleanTx := h.Tx.TxCount.Load()
	cleanTxNs := h.Tx.TxElapsedNs.Load()
	cleanSQLErrs := h.SQL.Errors.Snapshot()
	totalSQL += cleanSQL
	totalSQLNs += cleanSQLNs
	totalTx += cleanTx
	totalTxRollback += h.Tx.TxRollbackCount.Load()
	totalTxNs += cleanTxNs
	if cleanErr != nil {
		totalErrs.RecordError(cleanErr)
		t.Fatalf("snapshot_cleanup_20k failed: %v", cleanErr)
	}
	var remaining int64
	if err := h.DB.Model(&models.EmbyMediaItem{}).Where("library_id = ?", "lib").Count(&remaining).Error; err != nil || remaining != 0 {
		t.Fatalf("snapshot cleanup left %d rows (err=%v)", remaining, err)
	}
	if cleanSQLErrs.ErrorCount > 0 {
		for _, s := range h.SQL.Errors.Samples() {
			totalErrs.RecordError(fmt.Errorf("cleanup sql: %s", s))
		}
	} else {
		totalErrs.RecordSuccessN(embySyncItems)
	}

	memStats := perftest.SnapshotMem(memBefore)
	_ = os.RemoveAll(strmRoot)

	totalDur := fullDur + incrDur + singleDur + batch4Dur + cleanDur
	allQueryLats := append(append([]int64(nil), singleLats...), batch4Lats...)

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "emby-sync",
		Variant:        h.Variant + "-" + idKind,
		DurationMs:     perftest.Round4(float64(totalDur.Nanoseconds()) / 1e6),
		Throughput:     perftest.Round4(float64(embySyncItems) / fullDur.Seconds()),
		ThroughputUnit: "items/s(full_sync)",
		LatencyMs:      perftest.ComputeLatency(allQueryLats),
		Errors:         totalErrs.Snapshot(),
		Mem:            memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"id_kind":                  idKind,
			"skip_default_transaction": h.SkipTx,
			"sql_count":                totalSQL,
			"sql_cumulative_ms":        perftest.Round4(float64(totalSQLNs) / 1e6),
			"tx_count":                 totalTx,
			"tx_rollback_count":        totalTxRollback,
			"tx_cumulative_ms":         perftest.Round4(float64(totalTxNs) / 1e6),
			"db_size_mb":               dbSizeMB,
			"pg_table_sizes_mb":        pgTables,
			"error_samples":            totalErrs.Samples(),
			"emby_http_count":          embyHTTP.Load(),
			"cloud_http_count":         cloudHTTP.Load(),

			"full_sync_duration_ms":      perftest.Round4(float64(fullDur.Nanoseconds()) / 1e6),
			"full_sync_items_per_sec":    perftest.Round4(float64(embySyncItems) / fullDur.Seconds()),
			"full_sync_sql_count":        fullSQL,
			"full_sync_tx_count":         fullTx,
			"full_sync_tx_cumulative_ms": perftest.Round4(float64(fullTxNs) / 1e6),
			"full_sync_sql_errors":       fullSQLErrs,

			"incremental_sync_duration_ms":      perftest.Round4(float64(incrDur.Nanoseconds()) / 1e6),
			"incremental_sync_items_per_sec":    perftest.Round4(float64(embySyncItems) / incrDur.Seconds()),
			"incremental_sync_sql_count":        incrSQL,
			"incremental_sync_tx_count":         incrTx,
			"incremental_sync_tx_cumulative_ms": perftest.Round4(float64(incrTxNs) / 1e6),
			"incremental_sync_sql_errors":       incrSQLErrs,

			"index_single_500_duration_ms": perftest.Round4(float64(singleDur.Nanoseconds()) / 1e6),
			"index_single_500_qps":         perftest.Round4(500.0 / singleDur.Seconds()),
			"index_single_500_sql_count":   singleSQL,
			"index_single_500_latency_ms":  perftest.ComputeLatency(singleLats),

			"index_batch4_200_duration_ms": perftest.Round4(float64(batch4Dur.Nanoseconds()) / 1e6),
			"index_batch4_200_qps":         perftest.Round4(200.0 / batch4Dur.Seconds()),
			"index_batch4_200_sql_count":   batch4SQL,
			"index_batch4_200_latency_ms":  perftest.ComputeLatency(batch4Lats),

			"snapshot_cleanup_20k_duration_ms":      perftest.Round4(float64(cleanDur.Nanoseconds()) / 1e6),
			"snapshot_cleanup_20k_items_per_sec":    perftest.Round4(float64(embySyncItems) / cleanDur.Seconds()),
			"snapshot_cleanup_20k_sql_count":        cleanSQL,
			"snapshot_cleanup_20k_tx_count":         cleanTx,
			"snapshot_cleanup_20k_tx_cumulative_ms": perftest.Round4(float64(cleanTxNs) / 1e6),
			"snapshot_cleanup_20k_sql_errors":       cleanSQLErrs,
		},
	})
}
