//go:build perf

package scrape

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
	"qmediasync/internal/providers/tmdb"
	"qmediasync/internal/scrape/scan"
)

type perfStubMovieIdentify struct {
	counter atomic.Int64
}

func (p *perfStubMovieIdentify) Identify(mediaFile *models.ScrapeMediaFile) error {
	id := p.counter.Add(1)
	mediaFile.Name = fmt.Sprintf("Perf Movie %04d", id)
	mediaFile.Year = 2024
	mediaFile.TmdbId = 100000 + id
	// Pre-populate codec structs & JSON so FFprobe short-circuits cleanly without shelling out.
	mediaFile.VideoCodec = &models.VideoCodec{Codec: "hevc", Width: 1920, Height: 1080}
	mediaFile.AudioCodec = []*models.AudioCodec{{Codec: "aac", Channels: 2}}
	mediaFile.VideoCodecJson = `{"codec":"hevc","width":1920,"height":1080}`
	mediaFile.AudioCodecJson = `[{"codec":"aac","channels":2}]`
	mediaFile.Resolution = "1080p"
	mediaFile.Save()
	return nil
}

func startLocalMockTMDBServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/3/movie/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		trimmed := strings.TrimPrefix(r.URL.Path, "/3/movie/")
		parts := strings.Split(strings.Trim(trimmed, "/"), "/")
		movieID, _ := strconv.ParseInt(parts[0], 10, 64)
		if movieID <= 0 {
			movieID = 100001
		}
		if len(parts) == 1 {
			resp := map[string]any{
				"id":                movieID,
				"title":             fmt.Sprintf("Perf Movie %d", movieID),
				"original_title":    fmt.Sprintf("Perf Movie %d", movieID),
				"original_language": "en",
				"overview":          "Local mock TMDB movie metadata for concurrency benchmark.",
				"release_date":      "2024-05-01",
				"runtime":           118,
				"vote_average":      7.8,
				"vote_count":        1200,
				"genres":            []map[string]any{{"id": 28, "name": "Action"}},
				"poster_path":       "",
				"backdrop_path":     "",
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		switch parts[1] {
		case "credits":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":   movieID,
				"cast": []any{},
				"crew": []any{},
			})
		case "images":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":        movieID,
				"backdrops": []any{},
				"logos":     []any{},
				"posters":   []any{},
			})
		case "release_dates":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      movieID,
				"results": []any{},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestPerfScrape(t *testing.T) {
	threads := 8
	if v := strings.TrimSpace(os.Getenv("QMS_BENCH_SCRAPE_THREADS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			threads = n
		}
	}

	origConfigDir := helpers.ConfigDir
	t.Cleanup(func() { helpers.ConfigDir = origConfigDir })
	helpers.ConfigDir = t.TempDir()

	h := perfdb.OpenProductionBenchDB(t, fmt.Sprintf("scrape-t%d", threads))
	if _, err := migration.InitDB(); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}

	tmdbSrv := startLocalMockTMDBServer(t)
	restoreLimiter := tmdb.SetRateLimiterForBench(rate.NewLimiter(rate.Inf, 1))
	t.Cleanup(restoreLimiter)

	// Configure Settings (FileDetailThreads) and ScrapeSettings (TmdbUrl -> local mock).
	var dbSettings models.Settings
	if err := db.Db.First(&dbSettings).Error; err != nil {
		t.Fatalf("load settings failed: %v", err)
	}
	dbSettings.FileDetailThreads = threads
	if err := db.Db.Save(&dbSettings).Error; err != nil {
		t.Fatalf("save settings failed: %v", err)
	}
	var dbScrape models.ScrapeSettings
	if err := db.Db.First(&dbScrape).Error; err != nil {
		t.Fatalf("load scrape settings failed: %v", err)
	}
	dbScrape.TmdbUrl = tmdbSrv.URL
	dbScrape.TmdbImageUrl = tmdbSrv.URL
	dbScrape.TmdbApiKey = "bench-local-key"
	dbScrape.TmdbLanguage = "zh-CN"
	dbScrape.TmdbEnableProxy = false
	dbScrape.EnableAi = models.AiActionOff
	dbScrape.AiTimeoutSeconds = 30
	dbScrape.FanartApiKey = ""
	if err := db.Db.Save(&dbScrape).Error; err != nil {
		t.Fatalf("save scrape settings failed: %v", err)
	}
	configsettings.LoadSettings()
	configsettings.LoadScrapeSettings()

	// Build 1,000 placeholder video files (100 dirs x 10 files) inside temp dir.
	const (
		dirCount    = 100
		filesPerDir = 10
		totalVideos = dirCount * filesPerDir
	)
	workRoot := t.TempDir()
	srcRoot := filepath.Join(workRoot, "source")
	if err := os.MkdirAll(srcRoot, 0755); err != nil {
		t.Fatalf("mkdir source root failed: %v", err)
	}
	payload := []byte("QMS-BENCH-MKV001")
	for d := range dirCount {
		dirPath := filepath.Join(srcRoot, fmt.Sprintf("dir_%03d", d))
		if err := os.MkdirAll(dirPath, 0755); err != nil {
			t.Fatalf("mkdir %s failed: %v", dirPath, err)
		}
		for f := range filesPerDir {
			idx := d*filesPerDir + f
			fpath := filepath.Join(dirPath, fmt.Sprintf("Movie_%04d.2024.1080p.mkv", idx))
			if err := os.WriteFile(fpath, payload, 0644); err != nil {
				t.Fatalf("write placeholder file %s failed: %v", fpath, err)
			}
		}
	}

	videoExtJSON, _ := json.Marshal([]string{".mkv", ".mp4"})
	sp := &models.ScrapePath{
		SourceType:          models.SourceTypeLocal,
		MediaType:           models.MediaTypeMovie,
		SourcePath:          srcRoot,
		SourcePathId:        srcRoot,
		DestPath:            srcRoot,
		DestPathId:          srcRoot,
		ScrapeType:          models.ScrapeTypeOnly,
		RenameType:          models.RenameTypeMove,
		VideoExt:            string(videoExtJSON),
		VideoExtList:        []string{".mkv", ".mp4"},
		MinVideoSizeBytes:   0,
		EnableCategory:      false,
		EnableAi:            models.AiActionOff,
		EnableFanartTv:      false,
		MaxThreads:          threads,
		FileNameTemplate:    "{{title}} ({{year}})",
		FolderNameTemplate:  "{{title}} ({{year}})",
		ExcludeNoImageActor: true,
	}
	if err := db.Db.Create(sp).Error; err != nil {
		t.Fatalf("create ScrapePath failed: %v", err)
	}
	sp.VideoExtList = []string{".mkv", ".mp4"}

	var errTracker perftest.DetailedErrorTracker
	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	// Phase 1: Real local concurrent scan (workers.Go) -> batch save to scrape_media_files.
	h.ResetCounters()
	scanCtx, scanCancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer scanCancel()
	scanner := scan.NewLocalScanImpl(sp, scanCtx)
	scanStart := time.Now()
	if err := scanner.GetNetFileFiles(); err != nil {
		errTracker.RecordError(err)
		t.Fatalf("ScanLocalImpl.GetNetFileFiles failed: %v", err)
	}
	scanDur := time.Since(scanStart)
	scanSQL := h.SQL.SQLCount.Load()
	scanTx := h.Tx.TxCount.Load()
	scanSQLErrs := h.SQL.Errors.Snapshot()

	var scannedRows int64
	if err := db.Db.Model(&models.ScrapeMediaFile{}).Where("scrape_path_id = ?", sp.ID).Count(&scannedRows).Error; err != nil {
		t.Fatalf("count scanned rows failed: %v", err)
	}
	if scannedRows != totalVideos {
		errTracker.RecordError(fmt.Errorf("scanned_rows=%d want=%d", scannedRows, totalVideos))
		t.Fatalf("scanned_rows=%d want=%d", scannedRows, totalVideos)
	}

	// Phase 2: Real movieScrapeImpl concurrent metadata fetch (local TMDB mock) & DB persistence.
	h.ResetCounters()
	scrapeCtx, scrapeCancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer scrapeCancel()
	movieImpl, err := NewMovieScrapeImpl(sp, &CategoryState{}, scrapeCtx, nil, nil, nil)
	if err != nil {
		t.Fatalf("NewMovieScrapeImpl failed: %v", err)
	}
	defer movieImpl.Close()
	movieImpl.identifyImpl = &perfStubMovieIdentify{}

	scrapeStart := time.Now()
	if err := movieImpl.Start(); err != nil {
		errTracker.RecordError(err)
		t.Fatalf("movieScrapeImpl.Start failed: %v", err)
	}
	scrapeDur := time.Since(scrapeStart)
	scrapeSQL := h.SQL.SQLCount.Load()
	scrapeTx := h.Tx.TxCount.Load()
	scrapeSQLErrs := h.SQL.Errors.Snapshot()

	var finishedRows int64
	var failedRows int64
	_ = db.Db.Model(&models.ScrapeMediaFile{}).
		Where("scrape_path_id = ? AND status = ?", sp.ID, models.ScrapeMediaStatusRenamed).
		Count(&finishedRows).Error
	_ = db.Db.Model(&models.ScrapeMediaFile{}).
		Where("scrape_path_id = ? AND status IN ?", sp.ID, []models.ScrapeMediaStatus{models.ScrapeMediaStatusScrapeFailed, models.ScrapeMediaStatusRenameFailed}).
		Count(&failedRows).Error

	errTracker.RecordSuccessN(finishedRows)
	if failedRows > 0 {
		var sampleFail models.ScrapeMediaFile
		_ = db.Db.Where("scrape_path_id = ? AND status IN ?", sp.ID, []models.ScrapeMediaStatus{models.ScrapeMediaStatusScrapeFailed, models.ScrapeMediaStatusRenameFailed}).First(&sampleFail).Error
		for range failedRows {
			errTracker.RecordError(fmt.Errorf("scrape media file failed: %s", sampleFail.FailedReason))
		}
	}

	memStats := perftest.SnapshotMem(memBefore)

	scanDurMs := float64(scanDur.Nanoseconds()) / 1e6
	scrapeDurMs := float64(scrapeDur.Nanoseconds()) / 1e6
	totalDurMs := scanDurMs + scrapeDurMs

	opErrs := errTracker.Snapshot()
	totalSQLErrs := scanSQLErrs.ErrorCount + scrapeSQLErrs.ErrorCount
	if totalSQLErrs > opErrs.ErrorCount {
		opErrs.ErrorCount = totalSQLErrs
		opErrs.DeadlockCount = max(opErrs.DeadlockCount, scanSQLErrs.DeadlockCount+scrapeSQLErrs.DeadlockCount)
		opErrs.SQLiteBusyCount = max(opErrs.SQLiteBusyCount, scanSQLErrs.SQLiteBusyCount+scrapeSQLErrs.SQLiteBusyCount)
		opErrs.TimeoutCount = max(opErrs.TimeoutCount, scanSQLErrs.TimeoutCount+scrapeSQLErrs.TimeoutCount)
		opErrs.OtherErrorCount = max(opErrs.OtherErrorCount, scanSQLErrs.OtherErrorCount+scrapeSQLErrs.OtherErrorCount)
		if opErrs.TotalOps > 0 {
			opErrs.ErrorRatePct = perftest.Round4(float64(opErrs.ErrorCount) * 100.0 / float64(opErrs.TotalOps))
		}
	}
	samples := errTracker.Samples()
	if len(samples) == 0 {
		samples = h.SQL.Errors.Samples()
	}

	result := perftest.RoundResult{
		Scenario:       "scrape",
		Variant:        fmt.Sprintf("%s-t%d", h.Variant, threads),
		DurationMs:     perftest.Round4(totalDurMs),
		Throughput:     perftest.Round4(float64(finishedRows) / (totalDurMs / 1000.0)),
		ThroughputUnit: "files/s",
		LatencyMs: perftest.LatencyStats{
			Count:  int(finishedRows),
			MeanMs: perftest.Round6(totalDurMs / float64(max(finishedRows, 1))),
		},
		Errors: opErrs,
		Mem:    memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"skip_default_transaction": h.SkipTx,
			"max_threads":              threads,
			"db_size_mb":               h.DBSizeMB(),
			"sql_count":                scanSQL + scrapeSQL,
			"tx_count":                 scanTx + scrapeTx,
			"scanned_rows":             scannedRows,
			"finished_rows":            finishedRows,
			"failed_rows":              failedRows,
			"scan_duration_ms":         perftest.Round4(scanDurMs),
			"scan_files_per_sec":       perftest.Round4(float64(scannedRows) / (scanDurMs / 1000.0)),
			"scan_sql_count":           scanSQL,
			"scan_tx_count":            scanTx,
			"scrape_duration_ms":       perftest.Round4(scrapeDurMs),
			"scrape_files_per_sec":     perftest.Round4(float64(finishedRows) / (scrapeDurMs / 1000.0)),
			"scrape_sql_count":         scrapeSQL,
			"scrape_tx_count":          scrapeTx,
			"scan_sql_errors":          scanSQLErrs,
			"scrape_sql_errors":        scrapeSQLErrs,
			"error_samples":            samples,
		},
	}
	perftest.EmitResult(t, result)
}
