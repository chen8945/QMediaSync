//go:build perf

package controllers

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
	"qmediasync/internal/perftest/perfdb"
)

func TestPerfAuthMiddleware(t *testing.T) {
	h := perfdb.OpenProductionBenchDB(t, "auth-middleware")
	if _, err := migration.InitDB(); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}

	resetAPIKeyLastUsedThrottleForTest()
	prevSecret := helpers.GlobalConfig.JwtSecret
	helpers.GlobalConfig.JwtSecret = "qms-perf-auth-middleware-jwt-secret-key-0123456789"
	prevBg := runAuthBackgroundTask
	var bgWG sync.WaitGroup
	runAuthBackgroundTask = func(fn func()) {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			fn()
		}()
	}
	t.Cleanup(func() {
		bgWG.Wait()
		runAuthBackgroundTask = prevBg
		helpers.GlobalConfig.JwtSecret = prevSecret
		resetAPIKeyLastUsedThrottleForTest()
	})

	user := &models.User{
		Username: "perfadmin",
		Password: "hashed-password-placeholder",
	}
	if err := db.Db.Create(user).Error; err != nil {
		t.Fatalf("create test user failed: %v", err)
	}

	const (
		sessionCount = 50
		apiKeyCount  = 20
		concurrency  = 64
		reqsPerMode  = 20000
	)

	// Seed 50 valid Cookie Sessions (UTC Unix milliseconds; SignSessionJWT converts exp to RFC 7519 seconds).
	expiresAt := time.Now().Add(24 * time.Hour).UTC().UnixMilli()
	sessionCookies := make([]string, sessionCount)
	for i := range sessionCount {
		sess, _, err := models.CreateUserSession(models.CreateUserSessionInput{
			UserID:    user.ID,
			Username:  user.Username,
			UserAgent: "QMS-Perf-Bench/1.0",
			IPAddress: "127.0.0.1",
			ExpiresAt: expiresAt,
		})
		if err != nil {
			t.Fatalf("CreateUserSession %d failed: %v", i, err)
		}
		tok, err := SignSessionJWT(SessionClaimsInput{
			UserID:    user.ID,
			Username:  user.Username,
			SessionID: sess.SessionID,
			TokenID:   sess.TokenID,
			ExpiresAt: expiresAt,
		})
		if err != nil {
			t.Fatalf("SignSessionJWT %d failed: %v", i, err)
		}
		sessionCookies[i] = authCookieName + "=" + tok
	}

	// Seed 20 valid API Keys.
	apiKeys := make([]string, apiKeyCount)
	for i := range apiKeyCount {
		_, rawKey, err := models.CreateAPIKey(user.ID, fmt.Sprintf("bench-key-%02d", i))
		if err != nil {
			t.Fatalf("CreateAPIKey %d failed: %v", i, err)
		}
		apiKeys[i] = rawKey
	}

	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.GET("/api/perf/ping", JWTAuthMiddleware(), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	srv := httptest.NewServer(router)
	defer srv.Close()

	transport := &http.Transport{
		MaxIdleConns:        concurrency * 2,
		MaxIdleConnsPerHost: concurrency * 2,
		IdleConnTimeout:     90 * time.Second,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
	}

	type modeOutcome struct {
		durMs       float64
		qps         float64
		bgDrainMs   float64
		lat         perftest.LatencyStats
		latRaw      []int64
		httpErrs    perftest.ErrorStats
		httpSamples []string
		non200      int64
		status5xx   int64
		sqlCount    int64
		txCount     int64
		sqlErrs     perftest.ErrorStats
		sqlSamples  []string
		peakGorout  int
		baseGorout  int
	}

	runMode := func(isAPIKey bool) modeOutcome {
		h.ResetCounters()
		baseG := runtime.NumGoroutine()
		var peakG atomic.Int64
		peakG.Store(int64(baseG))
		stopMonitor := make(chan struct{})
		monDone := make(chan struct{})
		go func() {
			defer close(monDone)
			tk := time.NewTicker(5 * time.Millisecond)
			defer tk.Stop()
			for {
				select {
				case <-stopMonitor:
					return
				case <-tk.C:
					cur := int64(runtime.NumGoroutine())
					for {
						old := peakG.Load()
						if cur <= old || peakG.CompareAndSwap(old, cur) {
							break
						}
					}
				}
			}
		}()

		var reqTracker perftest.DetailedErrorTracker
		var non200 atomic.Int64
		var status5xx atomic.Int64
		var seq atomic.Int64

		perWorkerLat := make([][]int64, concurrency)
		for i := range concurrency {
			perWorkerLat[i] = make([]int64, 0, reqsPerMode/concurrency+16)
		}

		targetURL := srv.URL + "/api/perf/ping"
		t0 := time.Now()
		var wg sync.WaitGroup
		for w := range concurrency {
			wg.Add(1)
			go func(wid int) {
				defer wg.Done()
				localLat := perWorkerLat[wid]
				for {
					idx := seq.Add(1) - 1
					if idx >= reqsPerMode {
						break
					}
					req, err := http.NewRequest(http.MethodGet, targetURL, nil)
					if err != nil {
						reqTracker.RecordError(err)
						continue
					}
					if isAPIKey {
						req.Header.Set(apiKeyHeaderName, apiKeys[idx%apiKeyCount])
					} else {
						req.Header.Set("Cookie", sessionCookies[idx%sessionCount])
					}
					rt0 := time.Now()
					resp, err := client.Do(req)
					dtNs := time.Since(rt0).Nanoseconds()
					if err != nil {
						reqTracker.RecordError(err)
						continue
					}
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					localLat = append(localLat, dtNs)
					if resp.StatusCode != http.StatusOK {
						non200.Add(1)
						if resp.StatusCode >= 500 {
							status5xx.Add(1)
						}
						reqTracker.RecordError(fmt.Errorf("http status %d", resp.StatusCode))
					} else {
						reqTracker.RecordSuccess()
					}
				}
				perWorkerLat[wid] = localLat
			}(w)
		}
		wg.Wait()
		httpDur := time.Since(t0)

		drainStart := time.Now()
		bgWG.Wait()
		drainDur := time.Since(drainStart)

		close(stopMonitor)
		<-monDone

		allLat := make([]int64, 0, reqsPerMode)
		for _, s := range perWorkerLat {
			allLat = append(allLat, s...)
		}
		durMs := float64(httpDur.Nanoseconds()) / 1e6
		return modeOutcome{
			durMs:       durMs,
			qps:         float64(reqsPerMode) / (durMs / 1000.0),
			bgDrainMs:   float64(drainDur.Nanoseconds()) / 1e6,
			lat:         perftest.ComputeLatency(allLat),
			latRaw:      allLat,
			httpErrs:    reqTracker.Snapshot(),
			httpSamples: reqTracker.Samples(),
			non200:      non200.Load(),
			status5xx:   status5xx.Load(),
			sqlCount:    h.SQL.SQLCount.Load(),
			txCount:     h.Tx.TxCount.Load(),
			sqlErrs:     h.SQL.Errors.Snapshot(),
			sqlSamples:  h.SQL.Errors.Samples(),
			peakGorout:  int(peakG.Load()),
			baseGorout:  baseG,
		}
	}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	cookieRes := runMode(false)
	apiKeyRes := runMode(true)

	memStats := perftest.SnapshotMem(memBefore)

	combinedLat := make([]int64, 0, len(cookieRes.latRaw)+len(apiKeyRes.latRaw))
	combinedLat = append(combinedLat, cookieRes.latRaw...)
	combinedLat = append(combinedLat, apiKeyRes.latRaw...)

	totalDurMs := cookieRes.durMs + apiKeyRes.durMs
	totalOps := cookieRes.httpErrs.TotalOps + apiKeyRes.httpErrs.TotalOps
	httpErrCnt := cookieRes.httpErrs.ErrorCount + apiKeyRes.httpErrs.ErrorCount
	sqlErrCnt := cookieRes.sqlErrs.ErrorCount + apiKeyRes.sqlErrs.ErrorCount
	totalErrs := perftest.ErrorStats{
		TotalOps:        totalOps,
		SuccessOps:      cookieRes.httpErrs.SuccessOps + apiKeyRes.httpErrs.SuccessOps,
		ErrorCount:      max(httpErrCnt, sqlErrCnt),
		DeadlockCount:   max(cookieRes.httpErrs.DeadlockCount+apiKeyRes.httpErrs.DeadlockCount, cookieRes.sqlErrs.DeadlockCount+apiKeyRes.sqlErrs.DeadlockCount),
		SQLiteBusyCount: max(cookieRes.httpErrs.SQLiteBusyCount+apiKeyRes.httpErrs.SQLiteBusyCount, cookieRes.sqlErrs.SQLiteBusyCount+apiKeyRes.sqlErrs.SQLiteBusyCount),
		TimeoutCount:    max(cookieRes.httpErrs.TimeoutCount+apiKeyRes.httpErrs.TimeoutCount, cookieRes.sqlErrs.TimeoutCount+apiKeyRes.sqlErrs.TimeoutCount),
		OtherErrorCount: max(cookieRes.httpErrs.OtherErrorCount+apiKeyRes.httpErrs.OtherErrorCount, cookieRes.sqlErrs.OtherErrorCount+apiKeyRes.sqlErrs.OtherErrorCount),
	}
	if totalErrs.TotalOps > 0 {
		totalErrs.ErrorRatePct = perftest.Round4(float64(totalErrs.ErrorCount) * 100.0 / float64(totalErrs.TotalOps))
	}

	var samples []string
	for _, list := range [][]string{cookieRes.httpSamples, apiKeyRes.httpSamples, cookieRes.sqlSamples, apiKeyRes.sqlSamples} {
		for _, s := range list {
			if len(samples) < 5 {
				samples = append(samples, s)
			}
		}
	}
	if samples == nil {
		samples = []string{}
	}

	result := perftest.RoundResult{
		Scenario:       "auth-middleware",
		Variant:        h.Variant,
		DurationMs:     perftest.Round4(totalDurMs),
		Throughput:     perftest.Round4(float64(totalOps) / (totalDurMs / 1000.0)),
		ThroughputUnit: "req/s",
		LatencyMs:      perftest.ComputeLatency(combinedLat),
		Errors:         totalErrs,
		Mem:            memStats,
		Extra: map[string]any{
			"engine":                   h.Engine,
			"skip_default_transaction": h.SkipTx,
			"db_size_mb":               h.DBSizeMB(),
			"sql_count":                cookieRes.sqlCount + apiKeyRes.sqlCount,
			"tx_count":                 cookieRes.txCount + apiKeyRes.txCount,
			"cookie_duration_ms":       perftest.Round4(cookieRes.durMs),
			"cookie_qps":               perftest.Round4(cookieRes.qps),
			"cookie_latency_ms":        cookieRes.lat,
			"cookie_non200":            cookieRes.non200,
			"cookie_5xx":               cookieRes.status5xx,
			"cookie_sql_count":         cookieRes.sqlCount,
			"cookie_tx_count":          cookieRes.txCount,
			"cookie_sql_errors":        cookieRes.sqlErrs,
			"cookie_peak_goroutines":   cookieRes.peakGorout,
			"apikey_duration_ms":       perftest.Round4(apiKeyRes.durMs),
			"apikey_bg_drain_ms":       perftest.Round4(apiKeyRes.bgDrainMs),
			"apikey_qps":               perftest.Round4(apiKeyRes.qps),
			"apikey_latency_ms":        apiKeyRes.lat,
			"apikey_non200":            apiKeyRes.non200,
			"apikey_5xx":               apiKeyRes.status5xx,
			"apikey_sql_count":         apiKeyRes.sqlCount,
			"apikey_tx_count":          apiKeyRes.txCount,
			"apikey_sql_errors":        apiKeyRes.sqlErrs,
			"apikey_peak_goroutines":   apiKeyRes.peakGorout,
			"peak_goroutines":          max(cookieRes.peakGorout, apiKeyRes.peakGorout),
			"error_samples":            samples,
		},
	}
	perftest.EmitResult(t, result)
}
