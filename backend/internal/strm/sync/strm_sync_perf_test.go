//go:build perf

package syncstrm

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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/cloud/clients"
	v115open "qmediasync/internal/cloud/v115/openapi"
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
	strmSyncVideos      = 20_000
	strmSyncDirectories = 2_000
	strmSyncPageSize    = 1_000
	strmSyncRootPath    = "Library/Movies"
)

type strmSyncTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (tr strmSyncTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "proapi.115.com" {
		return nil, fmt.Errorf("unexpected strm-sync host: %s", req.URL.Host)
	}
	fwd := req.Clone(req.Context())
	fwd.URL.Scheme, fwd.URL.Host = tr.target.Scheme, tr.target.Host
	fwd.Host = tr.target.Host
	return tr.base.RoundTrip(fwd)
}

type strmSyncRemoteState struct {
	mu          sync.RWMutex
	files       []v115open.File
	directories []v115open.File
	byID        map[string]v115open.File
	httpLists   atomic.Int64
	httpDetails atomic.Int64
}

func newSTRMSyncRemoteState() *strmSyncRemoteState {
	files := make([]v115open.File, strmSyncVideos)
	dirs := make([]v115open.File, strmSyncDirectories)
	byID := make(map[string]v115open.File, strmSyncVideos+strmSyncDirectories+1)
	byID["10"] = v115open.File{FileId: "10", Pid: "5", FileName: "Movies", FileCategory: v115open.TypeDir}
	for i := range dirs {
		d := v115open.File{
			FileId:       strconv.Itoa(200_000 + i),
			Pid:          "10",
			Aid:          "1",
			FileCategory: v115open.TypeDir,
			FileName:     fmt.Sprintf("movie-%04d", i),
			Utime:        1_700_000_000,
		}
		dirs[i] = d
		byID[d.FileId] = d
	}
	for i := range files {
		id := strconv.Itoa(1_000_000 + i)
		f := v115open.File{
			FileId:       id,
			Pid:          dirs[i/(strmSyncVideos/strmSyncDirectories)].FileId,
			Aid:          "1",
			FileCategory: v115open.TypeFile,
			FileName:     fmt.Sprintf("video-%05d.mkv", i),
			PickCode:     "pc-" + id,
			Sha1:         "sha1-" + id,
			FileSize:     1 << 30,
			Utime:        1_700_000_000,
		}
		files[i] = f
		byID[f.FileId] = f
	}
	return &strmSyncRemoteState{files: files, directories: dirs, byID: byID}
}

func (s *strmSyncRemoteState) mutate25Pct() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := 0
	for i := range s.files {
		if i%4 == 0 {
			s.files[i].FileName = fmt.Sprintf("video-%05d-v2.mkv", i)
			s.files[i].Utime += 3600
			s.byID[s.files[i].FileId] = s.files[i]
			changed++
		}
	}
	return changed
}

func newSTRMSyncMockServer(t *testing.T, state *strmSyncRemoteState) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		state.mu.RLock()
		defer state.mu.RUnlock()
		switch r.URL.Path {
		case "/open/folder/get_info":
			state.httpDetails.Add(1)
			id := r.URL.Query().Get("file_id")
			if r.Method == http.MethodPost {
				if err := r.ParseForm(); err != nil || r.Form.Get("path") != "/"+strmSyncRootPath {
					http.Error(w, "unexpected root", http.StatusBadRequest)
					return
				}
				id = "10"
			}
			file, ok := state.byID[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			ancestors := []v115open.FileDetailPath{{FileId: "0"}, {FileId: "5", Name: "Library"}}
			if id != "10" {
				ancestors = append(ancestors, v115open.FileDetailPath{FileId: "10", Name: "Movies"})
			}
			if file.FileCategory == v115open.TypeFile {
				ancestors = append(ancestors, v115open.FileDetailPath{FileId: file.Pid, Name: state.byID[file.Pid].FileName})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"code":  0,
				"data": v115open.FileDetail{
					FileId:       id,
					FileName:     file.FileName,
					FileCategory: file.FileCategory,
					Paths:        ancestors,
					PickCode:     file.PickCode,
					Sha1:         file.Sha1,
					FileSizeByte: file.FileSize,
					Utime:        strconv.FormatInt(file.Utime, 10),
				},
			})
		case "/open/ufile/files":
			state.httpLists.Add(1)
			q := r.URL.Query()
			offset, _ := strconv.Atoi(q.Get("offset"))
			limit, _ := strconv.Atoi(q.Get("limit"))
			entries := state.files
			if q.Get("cur") == "1" && q.Get("stdir") == "1" && q.Get("show_dir") == "1" {
				entries = state.directories
			}
			if offset < 0 || offset >= len(entries) || limit <= 0 {
				http.Error(w, "invalid pagination", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state":  true,
				"code":   0,
				"count":  len(entries),
				"offset": offset,
				"limit":  limit,
				"data":   entries[offset:min(offset+limit, len(entries))],
				"path":   []v115open.FileParentPath{{FileId: "0"}, {FileId: "5", Name: "Library"}, {FileId: "10", Name: "Movies"}},
			})
		default:
			http.Error(w, "unexpected cloud op", http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

type strmSyncPhaseMetrics struct {
	GenerationMs    float64
	LedgerTailMs    float64
	TotalMs         float64
	SQLCount        int64
	TxCount         int64
	TxCumulativeMs  float64
	SQLCumulativeMs float64
	NewSTRM         int
	SQLErrors       perftest.ErrorStats
}

func TestPerfSTRMSync(t *testing.T) {
	prevSettings := configsettings.SettingsGlobal
	prevConfigDir := helpers.ConfigDir
	prevNotify := notificationmanager.GlobalEnhancedNotificationManager
	prevDownload, prevUpload := transfer.DefaultDownloadQueue, transfer.DefaultUploadQueue

	h := perfdb.OpenProductionBenchDB(t, "strm-sync")
	if err := migration.Migrate(); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	helpers.ConfigDir = t.TempDir()
	notificationmanager.GlobalEnhancedNotificationManager = nil
	configsettings.SettingsGlobal = &models.Settings{
		SettingThreads: models.SettingThreads{
			FileDetailThreads:         2,
			FileListPageSize:          strmSyncPageSize,
			OpenlistRetryDelaySeconds: 60,
		},
		SettingStrm: models.SettingStrm{
			StrmBaseUrl:       "http://qms.fixture",
			MinVideoSizeBytes: 0,
			VideoExt:          `[".mkv"]`,
			MetaExt:           `[]`,
			Cron:              "0 0 * * *",
		},
	}
	v115open.SetGlobalExecutorConfig(100, 1_000_000, 1_000_000)

	strmLocalRoot := t.TempDir()
	t.Cleanup(func() {
		_ = os.RemoveAll(strmLocalRoot)
		v115open.SetGlobalExecutorConfig(3, 200, 12_000)
		configsettings.SettingsGlobal = prevSettings
		helpers.ConfigDir = prevConfigDir
		notificationmanager.GlobalEnhancedNotificationManager = prevNotify
		transfer.DefaultDownloadQueue, transfer.DefaultUploadQueue = prevDownload, prevUpload
	})

	_ = db.Db.Where("1 = 1").Delete(&models.Settings{}).Error
	account := models.Account{BaseModel: models.BaseModel{ID: uint(time.Now().UnixNano())}, SourceType: models.SourceType115, UserId: "strm-sync-user", Token: "fixture"}
	root := models.SyncPath{SourceType: models.SourceType115, AccountId: account.ID, BaseCid: "10", RemotePath: strmSyncRootPath, LocalPath: strmLocalRoot}
	for _, row := range []any{configsettings.SettingsGlobal, &account, &root} {
		if err := db.Db.Create(row).Error; err != nil {
			t.Fatalf("seed row failed: %v", err)
		}
	}

	remote := newSTRMSyncRemoteState()
	srv := newSTRMSyncMockServer(t, remote)
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	clients.Get115Client(&account).SetTransport(strmSyncTransport{target: target, base: transport})

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	var totalErrs perftest.DetailedErrorTracker
	var totalSQL, totalTx, totalTxRollback int64
	var totalTxNs, totalSQLNs int64
	phaseLats := make([]int64, 0, 3)

	runPhase := func(name string, full bool, wantNew int) strmSyncPhaseMetrics {
		if err := db.Db.Model(&root).Update("is_full_sync", full).Error; err != nil {
			t.Fatalf("%s update is_full_sync failed: %v", name, err)
		}
		if err := db.Db.First(&root, root.ID).Error; err != nil {
			t.Fatalf("%s reload root failed: %v", name, err)
		}

		download, upload := transfer.NewDownloadQueue(1), transfer.NewUploadQueue(1)
		transfer.DefaultDownloadQueue, transfer.DefaultUploadQueue = download, upload
		defer func() {
			download.Stop()
			upload.Stop()
		}()

		h.ResetCounters()
		started := time.Now()
		syncer := NewSyncStrmFromSyncPath(&root)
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
		phaseLats = append(phaseLats, totalDur.Nanoseconds())

		sqlCnt := h.SQL.SQLCount.Load()
		sqlNs := h.SQL.SQLElapsedNs.Load()
		txCnt := h.Tx.TxCount.Load()
		txNs := h.Tx.TxElapsedNs.Load()
		sqlErrs := h.SQL.Errors.Snapshot()

		totalSQL += sqlCnt
		totalSQLNs += sqlNs
		totalTx += txCnt
		totalTxRollback += h.Tx.TxRollbackCount.Load()
		totalTxNs += txNs

		var rec models.Sync
		if err := db.Db.First(&rec, syncer.Sync.ID).Error; err != nil {
			t.Fatalf("%s load sync record failed: %v", name, err)
		}
		if rec.Status != models.SyncStatusCompleted || rec.LedgerStatus == nil || *rec.LedgerStatus != realtime.SyncLedgerCompleted || rec.LedgerError != "" {
			totalErrs.RecordError(fmt.Errorf("%s incomplete sync: status=%v ledger=%v err=%s", name, rec.Status, rec.LedgerStatus, rec.LedgerError))
			t.Fatalf("%s incomplete sync record: %+v", name, rec)
		}
		if wantNew >= 0 && rec.NewStrm != wantNew {
			t.Fatalf("%s NewStrm=%d want=%d", name, rec.NewStrm, wantNew)
		}
		if sqlErrs.ErrorCount > 0 {
			for _, s := range h.SQL.Errors.Samples() {
				totalErrs.RecordError(fmt.Errorf("%s sql: %s", name, s))
			}
		} else {
			totalErrs.RecordSuccessN(strmSyncVideos)
		}

		return strmSyncPhaseMetrics{
			GenerationMs:    perftest.Round4(float64(genDur.Nanoseconds()) / 1e6),
			LedgerTailMs:    perftest.Round4(float64(tailDur.Nanoseconds()) / 1e6),
			TotalMs:         perftest.Round4(float64(totalDur.Nanoseconds()) / 1e6),
			SQLCount:        sqlCnt,
			TxCount:         txCnt,
			TxCumulativeMs:  perftest.Round4(float64(txNs) / 1e6),
			SQLCumulativeMs: perftest.Round4(float64(sqlNs) / 1e6),
			NewSTRM:         rec.NewStrm,
			SQLErrors:       sqlErrs,
		}
	}

	p1 := runPhase("full_first", true, strmSyncVideos)
	mutated := remote.mutate25Pct()
	p2 := runPhase("full_changed_25pct", true, mutated)
	p3 := runPhase("incremental_unchanged", false, 0)

	var ledgerCount int64
	if err := db.Db.Model(&models.SyncFile{}).Where("sync_path_id = ?", root.ID).Count(&ledgerCount).Error; err != nil || ledgerCount != strmSyncVideos+strmSyncDirectories {
		t.Fatalf("final ledger rows=%d want=%d err=%v", ledgerCount, strmSyncVideos+strmSyncDirectories, err)
	}
	v2Sample := filepath.Join(root.GetFullLocalPath(), "movie-0000", "video-00000-v2.strm")
	if _, err := os.Stat(v2Sample); err != nil {
		t.Fatalf("expected renamed v2 strm missing: %s err=%v", v2Sample, err)
	}

	dbSizeMB := h.DBSizeMB()
	pgTables := perftest.PostgresTableSizesMB(db.Db, "sync_files")
	memStats := perftest.SnapshotMem(memBefore)

	_ = os.RemoveAll(strmLocalRoot)

	totalMs := p1.TotalMs + p2.TotalMs + p3.TotalMs
	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "strm-sync",
		Variant:        h.Variant,
		DurationMs:     perftest.Round4(totalMs),
		Throughput:     perftest.Round4(float64(strmSyncVideos*3) / (totalMs / 1000.0)),
		ThroughputUnit: "videos/s",
		LatencyMs:      perftest.ComputeLatency(phaseLats),
		Errors:         totalErrs.Snapshot(),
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
			"pg_table_sizes_mb":        pgTables,
			"mutated_videos":           mutated,
			"error_samples":            totalErrs.Samples(),
			"http_lists":               remote.httpLists.Load(),
			"http_details":             remote.httpDetails.Load(),

			"full_first_generation_ms":    p1.GenerationMs,
			"full_first_ledger_tail_ms":   p1.LedgerTailMs,
			"full_first_total_ms":         p1.TotalMs,
			"full_first_sql_count":        p1.SQLCount,
			"full_first_tx_count":         p1.TxCount,
			"full_first_tx_cumulative_ms": p1.TxCumulativeMs,
			"full_first_videos_per_sec":   perftest.Round4(float64(strmSyncVideos) / (p1.TotalMs / 1000.0)),
			"full_first_new_strm":         p1.NewSTRM,
			"full_first_sql_errors":       p1.SQLErrors,

			"full_changed_25pct_generation_ms":    p2.GenerationMs,
			"full_changed_25pct_ledger_tail_ms":   p2.LedgerTailMs,
			"full_changed_25pct_total_ms":         p2.TotalMs,
			"full_changed_25pct_sql_count":        p2.SQLCount,
			"full_changed_25pct_tx_count":         p2.TxCount,
			"full_changed_25pct_tx_cumulative_ms": p2.TxCumulativeMs,
			"full_changed_25pct_videos_per_sec":   perftest.Round4(float64(strmSyncVideos) / (p2.TotalMs / 1000.0)),
			"full_changed_25pct_new_strm":         p2.NewSTRM,
			"full_changed_25pct_sql_errors":       p2.SQLErrors,

			"incremental_unchanged_generation_ms":    p3.GenerationMs,
			"incremental_unchanged_ledger_tail_ms":   p3.LedgerTailMs,
			"incremental_unchanged_total_ms":         p3.TotalMs,
			"incremental_unchanged_sql_count":        p3.SQLCount,
			"incremental_unchanged_tx_count":         p3.TxCount,
			"incremental_unchanged_tx_cumulative_ms": p3.TxCumulativeMs,
			"incremental_unchanged_videos_per_sec":   perftest.Round4(float64(strmSyncVideos) / (p3.TotalMs / 1000.0)),
			"incremental_unchanged_new_strm":         p3.NewSTRM,
			"incremental_unchanged_sql_errors":       p3.SQLErrors,
		},
	})
}
