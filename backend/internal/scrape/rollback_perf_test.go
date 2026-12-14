//go:build perf

package scrape

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/cloud/openlist"
	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
	"qmediasync/internal/scrape/rename"
)

func buildOpenListPerfPageBodies(pages, videosPerPage int) [][]byte {
	total := int64(pages * videosPerPage)
	bodies := make([][]byte, pages)
	for p := range pages {
		content := make([]map[string]any, videosPerPage)
		for i := range videosPerPage {
			content[i] = map[string]any{
				"name":   fmt.Sprintf("OtherEpisode_P%02d_%03d.mkv", p+1, i),
				"is_dir": false,
			}
		}
		payload, _ := json.Marshal(map[string]any{
			"code":    http.StatusOK,
			"message": "success",
			"data": map[string]any{
				"total":   total,
				"content": content,
			},
		})
		bodies[p] = payload
	}
	return bodies
}

func TestPerfScrapeRollback(t *testing.T) {
	const (
		totalSeedRows     = 10_000
		seedBatchSize     = 500
		sharedMediaShows  = 100 // 5 rows each -> 500 rows sharing Media.Path
		sharedSeasonShows = 100 // 5 rows each -> 500 rows sharing descendant MediaSeason.Path
		rowsPerSharedShow = 5
		sharedTotalRows   = (sharedMediaShows + sharedSeasonShows) * rowsPerSharedShow
		dbRefMediaOps     = 35
		dbRefSeasonOps    = 35
		dbRefOps          = dbRefMediaOps + dbRefSeasonOps
		inspectBlockedOps = 70
		deletableOps      = 60
		totalOps          = dbRefOps + inspectBlockedOps + deletableOps
		inspectPages      = 5
		videosPerPage     = 200
	)

	prevOpenListLog := helpers.OpenListLog
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.OpenListLog = prevOpenListLog })

	h := perfdb.OpenProductionBenchDB(t, "scrape-rollback")
	if err := migration.Migrate(); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	// Seed 10,000 Media + 10,000 MediaSeason + 10,000 ScrapeMediaFile rows across
	// shared directories (direct media match & season descendant match) and distinct directories.
	mediaRows := make([]models.Media, totalSeedRows)
	for i := range totalSeedRows {
		var dirPath string
		switch {
		case i < sharedMediaShows*rowsPerSharedShow:
			showIdx := i / rowsPerSharedShow
			dirPath = fmt.Sprintf("/dest/SharedMedia/Show_%03d", showIdx)
		case i < sharedTotalRows:
			// Keep Media.Path distinct so rollback of /dest/SharedSeason/Show_XXX exercises
			// Query 2 (media_seasons descendant match) cleanly after Query 1 misses.
			dirPath = fmt.Sprintf("/dest/SharedSeasonMeta/Row_%05d", i)
		case i < sharedTotalRows+inspectBlockedOps:
			dirPath = fmt.Sprintf("/dest/Isolated/InspectBusy/Show_%05d", i)
		case i < sharedTotalRows+inspectBlockedOps+deletableOps:
			dirPath = fmt.Sprintf("/dest/Isolated/Deletable/Show_%05d", i)
		default:
			dirPath = fmt.Sprintf("/dest/Library/Show_%05d", i)
		}
		mediaRows[i] = models.Media{
			ScrapePathId: 1,
			MediaType:    models.MediaTypeTvShow,
			Name:         fmt.Sprintf("Bench Show %05d", i),
			Year:         2024,
			TmdbId:       int64(100000 + i),
			Path:         dirPath,
			PathId:       dirPath,
			Status:       models.MediaStatusRenamed,
		}
	}
	if err := db.Db.CreateInBatches(&mediaRows, seedBatchSize).Error; err != nil {
		t.Fatalf("seed media rows failed: %v", err)
	}

	seasonRows := make([]models.MediaSeason, totalSeedRows)
	for i := range totalSeedRows {
		var seasonPath string
		switch {
		case i < sharedMediaShows*rowsPerSharedShow:
			showIdx := i / rowsPerSharedShow
			seasonPath = fmt.Sprintf("/dest/SharedMedia/Show_%03d/Season 1", showIdx)
		case i < sharedTotalRows:
			offset := i - sharedMediaShows*rowsPerSharedShow
			showIdx := offset / rowsPerSharedShow
			epIdx := offset%rowsPerSharedShow + 1
			seasonPath = fmt.Sprintf("/dest/SharedSeason/Show_%03d/Season %d", showIdx, epIdx)
		default:
			seasonPath = mediaRows[i].Path + "/Season 1"
		}
		seasonRows[i] = models.MediaSeason{
			ScrapePathId: 1,
			MediaId:      mediaRows[i].ID,
			SeasonNumber: 1,
			Path:         seasonPath,
			PathId:       seasonPath,
			Status:       models.MediaStatusRenamed,
		}
	}
	if err := db.Db.CreateInBatches(&seasonRows, seedBatchSize).Error; err != nil {
		t.Fatalf("seed media_seasons rows failed: %v", err)
	}

	smfRows := make([]models.ScrapeMediaFile, totalSeedRows)
	for i := range totalSeedRows {
		smfRows[i] = models.ScrapeMediaFile{
			ScrapePathId:    1,
			MediaType:       models.MediaTypeTvShow,
			SourceType:      models.SourceTypeOpenList,
			ScrapeType:      models.ScrapeTypeScrapeAndRename,
			RenameType:      models.RenameTypeMove,
			SourcePath:      "/src",
			SourcePathId:    "/src",
			DestPath:        "/dest",
			DestPathId:      "/dest",
			MediaId:         mediaRows[i].ID,
			MediaSeasonId:   seasonRows[i].ID,
			Name:            mediaRows[i].Name,
			Year:            2024,
			TmdbId:          mediaRows[i].TmdbId,
			SeasonNumber:    1,
			EpisodeNumber:   1,
			NewPathId:       mediaRows[i].PathId,
			NewSeasonPathId: seasonRows[i].PathId,
			Status:          models.ScrapeMediaStatusRenamed,
		}
	}
	if err := db.Db.CreateInBatches(&smfRows, seedBatchSize).Error; err != nil {
		t.Fatalf("seed scrape_media_files rows failed: %v", err)
	}

	// Build local mock OpenList server serving:
	// - 5 pages x 200 videos (0 subdirs) for /dest/Isolated/InspectBusy/*
	// - metadata-only (poster.jpg, 0 videos, 0 subdirs) for /dest/Isolated/Deletable/*
	busyPages := buildOpenListPerfPageBodies(inspectPages, videosPerPage)
	emptyMetaPage := []byte(`{"code":200,"message":"success","data":{"total":1,"content":[{"name":"poster.jpg","is_dir":false}]}}`)
	removeOKResp := []byte(`{"code":200,"message":"success","data":null}`)

	var inspectPagesTotal atomic.Int64
	var deleteDirCalls atomic.Int64

	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/fs/list":
			inspectPagesTotal.Add(1)
			var req struct {
				Path string `json:"path"`
				Page int    `json:"page"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if strings.HasPrefix(req.Path, "/dest/Isolated/InspectBusy/") {
				idx := max(0, min(req.Page-1, len(busyPages)-1))
				_, _ = w.Write(busyPages[idx])
				return
			}
			_, _ = w.Write(emptyMetaPage)
		case "/api/fs/remove":
			deleteDirCalls.Add(1)
			_, _ = w.Write(removeOKResp)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(mockSrv.Close)

	olClient := openlist.NewTemporaryClient(mockSrv.URL, "", "", "perf-token")
	olClient.SetRateLimitConfig(0, 0, 0)
	t.Cleanup(func() { _ = olClient.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	t.Cleanup(cancel)
	sp := &models.ScrapePath{
		SourceType:   models.SourceTypeOpenList,
		MediaType:    models.MediaTypeTvShow,
		VideoExtList: []string{".mkv", ".mp4"},
	}
	renamer := rename.NewRenameOpenList(ctx, sp, olClient)

	type rollbackBenchCase struct {
		mediaFile *models.ScrapeMediaFile
		dirPath   string
		dirID     string
	}
	cases := make([]rollbackBenchCase, 0, totalOps)
	// 35 ops: shared Media.Path (caught by Query 1 -> early exit, 0 InspectDir calls)
	for i := range dbRefMediaOps {
		rowIdx := i * rowsPerSharedShow
		dir := mediaRows[rowIdx].Path
		cases = append(cases, rollbackBenchCase{
			mediaFile: &smfRows[rowIdx],
			dirPath:   dir,
			dirID:     dir,
		})
	}
	// 35 ops: shared descendant in MediaSeason.Path (caught by Query 2 -> early exit, 0 InspectDir calls)
	for i := range dbRefSeasonOps {
		rowIdx := sharedMediaShows*rowsPerSharedShow + i*rowsPerSharedShow
		showDir := fmt.Sprintf("/dest/SharedSeason/Show_%03d", i)
		cases = append(cases, rollbackBenchCase{
			mediaFile: &smfRows[rowIdx],
			dirPath:   showDir,
			dirID:     showDir,
		})
	}
	// 70 ops: isolated in DB, caught by multi-page mock cloud InspectDir (5 pages x 200 videos -> early exit on page 1)
	for i := range inspectBlockedOps {
		rowIdx := sharedTotalRows + i
		dir := mediaRows[rowIdx].Path
		cases = append(cases, rollbackBenchCase{
			mediaFile: &smfRows[rowIdx],
			dirPath:   dir,
			dirID:     dir,
		})
	}
	// 60 ops: isolated in DB + metadata-only remote dir -> deleted
	for i := range deletableOps {
		rowIdx := sharedTotalRows + inspectBlockedOps + i
		dir := mediaRows[rowIdx].Path
		cases = append(cases, rollbackBenchCase{
			mediaFile: &smfRows[rowIdx],
			dirPath:   dir,
			dirID:     dir,
		})
	}

	protected := []rollbackProtectedDir{
		{path: "/src", id: "/src"},
		{path: "/dest", id: "/dest"},
	}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	h.ResetCounters()
	inspectPagesTotal.Store(0)
	deleteDirCalls.Store(0)

	var errTracker perftest.DetailedErrorTracker
	latenciesNs := make([]int64, len(cases))

	benchStart := time.Now()
	for i, tc := range cases {
		t0 := time.Now()
		err := safeDeleteRollbackDir(renamer, tc.mediaFile, "目标电视剧目录", tc.dirPath, tc.dirID, protected...)
		latenciesNs[i] = time.Since(t0).Nanoseconds()
		if err != nil {
			errTracker.RecordError(err)
		} else {
			errTracker.RecordSuccess()
		}
	}
	benchDur := time.Since(benchStart)

	gotInspectPages := inspectPagesTotal.Load()
	gotDeleteCalls := deleteDirCalls.Load()
	sqlCount := h.SQL.SQLCount.Load()
	sqlNs := h.SQL.SQLElapsedNs.Load()
	txCount := h.Tx.TxCount.Load()
	sqlErrs := h.SQL.Errors.Snapshot()
	memStats := perftest.SnapshotMem(memBefore)

	if gotDeleteCalls != deletableOps {
		t.Fatalf("unexpected delete_dir_calls=%d want=%d", gotDeleteCalls, deletableOps)
	}
	wantInspectPages := int64(inspectBlockedOps + deletableOps)
	if gotInspectPages != wantInspectPages {
		t.Fatalf("unexpected inspect_pages_total=%d want=%d (early exit regression?)", gotInspectPages, wantInspectPages)
	}

	opErrs := errTracker.Snapshot()
	if sqlErrs.ErrorCount > opErrs.ErrorCount {
		opErrs.ErrorCount = sqlErrs.ErrorCount
		opErrs.DeadlockCount = max(opErrs.DeadlockCount, sqlErrs.DeadlockCount)
		opErrs.SQLiteBusyCount = max(opErrs.SQLiteBusyCount, sqlErrs.SQLiteBusyCount)
		opErrs.TimeoutCount = max(opErrs.TimeoutCount, sqlErrs.TimeoutCount)
		opErrs.OtherErrorCount = max(opErrs.OtherErrorCount, sqlErrs.OtherErrorCount)
		if opErrs.TotalOps > 0 {
			opErrs.ErrorRatePct = perftest.Round4(float64(opErrs.ErrorCount) * 100.0 / float64(opErrs.TotalOps))
		}
	}
	samples := errTracker.Samples()
	if len(samples) == 0 {
		samples = h.SQL.Errors.Samples()
	}
	if opErrs.ErrorCount > 0 {
		t.Fatalf("unexpected rollback perf errors=%d samples=%v", opErrs.ErrorCount, samples)
	}

	durMs := float64(benchDur.Nanoseconds()) / 1e6
	throughput := float64(len(cases)) / benchDur.Seconds()

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "scrape-rollback",
		Variant:        h.Variant,
		DurationMs:     perftest.Round4(durMs),
		Throughput:     perftest.Round4(throughput),
		ThroughputUnit: "ops/s",
		LatencyMs:      perftest.ComputeLatency(latenciesNs),
		Errors:         opErrs,
		Mem:            memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"skip_default_transaction": h.SkipTx,
			"db_size_mb":               h.DBSizeMB(),
			"seed_rows":                totalSeedRows,
			"total_ops":                len(cases),
			"db_ref_blocked_ops":       dbRefOps,
			"inspect_blocked_ops":      inspectBlockedOps,
			"deleted_ops":              deletableOps,
			"inspect_pages_total":      gotInspectPages,
			"delete_dir_calls":         gotDeleteCalls,
			"sql_count":                sqlCount,
			"sql_cumulative_ms":        perftest.Round4(float64(sqlNs) / 1e6),
			"tx_count":                 txCount,
			"sql_errors":               sqlErrs,
			"error_samples":            samples,
		},
	})
}
