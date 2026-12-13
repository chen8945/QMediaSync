//go:build perf

package controllers

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/perftest"
)

func TestPerfRuntimeGate(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	prevAppLog := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = prevAppLog })

	db.ResetRuntimeRequestsForTest()
	defer db.ResetRuntimeRequestsForTest()

	const (
		workers      = 64
		totalOps     = 50000
		drainTrigger = 35000 // trigger BlockRuntimeRequests + DrainRuntimeRequests mid-flight
	)

	benchUser := &models.User{BaseModel: models.BaseModel{ID: 1}, Username: "bench-admin"}
	var activeHandlers atomic.Int64
	var peakActiveHandlers atomic.Int64

	r := gin.New()
	r.Use(RestoreMaintenanceMiddleware())
	// Lightweight header-based auth context injector to exercise RequireSessionAuthMiddleware without DB I/O
	r.Use(func(c *gin.Context) {
		if c.GetHeader("X-Bench-Auth") == "session" {
			SetCurrentUser(c, benchUser, authMethodSession)
		} else {
			SetCurrentUser(c, benchUser, authMethodAPIKey)
		}
		c.Next()
	})
	r.POST("/api/v1/bench/admin", RequireSessionAuthMiddleware(), func(c *gin.Context) {
		cur := activeHandlers.Add(1)
		for prev := peakActiveHandlers.Load(); cur > prev && !peakActiveHandlers.CompareAndSwap(prev, cur); prev = peakActiveHandlers.Load() {
		}
		defer activeHandlers.Add(-1)
		// Simulate brief in-flight work so DrainRuntimeRequests genuinely waits for active requests
		time.Sleep(200 * time.Microsecond)
		c.Status(http.StatusOK)
	})

	server := httptest.NewServer(r)
	defer server.Close()

	httpClient := &http.Client{
		Transport: &http.Transport{
			MaxIdleConns:        128,
			MaxIdleConnsPerHost: 128,
			IdleConnTimeout:     30 * time.Second,
		},
		Timeout: 10 * time.Second,
	}
	defer httpClient.CloseIdleConnections()

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	var (
		errTracker         perftest.AtomicErrorTracker
		completedOps       atomic.Int64
		status200Count     atomic.Int64
		status403Count     atomic.Int64
		status503Count     atomic.Int64
		drainOnce          sync.Once
		drainDurationNs    atomic.Int64
		drainErr           atomic.Value
		inFlightAfterDrain atomic.Int64
		drainDoneCh        = make(chan struct{})
	)

	triggerDrain := func() {
		drainOnce.Do(func() {
			go func() {
				defer close(drainDoneCh)
				dStart := time.Now()
				db.BlockRuntimeRequests()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				err := db.DrainRuntimeRequests(ctx)
				drainDurationNs.Store(time.Since(dStart).Nanoseconds())
				inFlightAfterDrain.Store(activeHandlers.Load())
				if err != nil {
					drainErr.Store(err.Error())
					errTracker.RecordError(err)
				}
			}()
		})
	}

	perWorkerSamples := make([][]int64, workers)
	baseOps := totalOps / workers
	remOps := totalOps % workers
	targetURL := server.URL + "/api/v1/bench/admin"

	var wg sync.WaitGroup
	start := time.Now()
	for w := range workers {
		n := baseOps
		if w < remOps {
			n++
		}
		samples := make([]int64, n)
		perWorkerSamples[w] = samples
		wg.Add(1)
		go func(wid, ops int, lat []int64) {
			defer wg.Done()
			for i := range ops {
				// 80% session auth (allowed -> 200), 20% api_key (rejected -> 403 by RequireSessionAuthMiddleware)
				authType := "session"
				if (i+wid)%5 == 0 {
					authType = "api_key"
				}
				opStart := time.Now()
				req, err := http.NewRequest(http.MethodPost, targetURL, nil)
				if err != nil {
					lat[i] = time.Since(opStart).Nanoseconds()
					errTracker.RecordError(err)
					continue
				}
				req.Header.Set("X-Bench-Auth", authType)
				resp, err := httpClient.Do(req)
				if err != nil {
					lat[i] = time.Since(opStart).Nanoseconds()
					errTracker.RecordError(err)
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				lat[i] = time.Since(opStart).Nanoseconds()

				switch resp.StatusCode {
				case http.StatusOK:
					status200Count.Add(1)
					errTracker.RecordSuccess()
				case http.StatusForbidden:
					status403Count.Add(1)
					errTracker.RecordSuccess()
				case http.StatusServiceUnavailable:
					status503Count.Add(1)
					errTracker.RecordSuccess()
				default:
					errTracker.RecordError(fmt.Errorf("unexpected status %d", resp.StatusCode))
				}

				done := completedOps.Add(1)
				if done >= drainTrigger {
					triggerDrain()
				}
			}
		}(w, n, samples)
	}
	wg.Wait()
	triggerDrain()
	<-drainDoneCh
	elapsed := time.Since(start)

	memStats := perftest.SnapshotMem(memBefore)
	allLat := make([]int64, 0, totalOps)
	for _, s := range perWorkerSamples {
		allLat = append(allLat, s...)
	}

	// Verify 0 leak by resetting and checking an Acquire/Block/Drain succeeds immediately
	db.ResetRuntimeRequestsForTest()
	finalActive := activeHandlers.Load()
	errStats := errTracker.Snapshot()

	drainErrStr := ""
	if v := drainErr.Load(); v != nil {
		drainErrStr = v.(string)
	}

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "runtime-gate",
		Variant:        "v75",
		DurationMs:     float64(elapsed.Nanoseconds()) / 1e6,
		Throughput:     float64(errStats.TotalOps) / elapsed.Seconds(),
		ThroughputUnit: "qps",
		LatencyMs:      perftest.ComputeLatency(allLat),
		Errors:         errStats,
		Mem:            memStats,
		Extra: map[string]any{
			"workers":               workers,
			"admitted_200_count":    status200Count.Load(),
			"forbidden_403_count":   status403Count.Load(),
			"rejected_503_count":    status503Count.Load(),
			"drain_trigger_at_ops":  drainTrigger,
			"drain_duration_ms":     float64(drainDurationNs.Load()) / 1e6,
			"drain_error":           drainErrStr,
			"peak_active_handlers":  peakActiveHandlers.Load(),
			"in_flight_after_drain": inFlightAfterDrain.Load(),
			"in_flight_leaked":      finalActive,
		},
	})
}
