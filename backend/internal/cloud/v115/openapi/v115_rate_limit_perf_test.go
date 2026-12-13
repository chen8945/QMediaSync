//go:build perf

package v115open

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
	"qmediasync/internal/perftest"
)

func TestPerfV115RateLimit(t *testing.T) {
	prevAppLog, prev115Log := helpers.AppLogger, helpers.V115Log
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		helpers.AppLogger = prevAppLog
		helpers.V115Log = prev115Log
	})

	const (
		scanWorkers     = 32
		playbackWorkers = 8
		qpsQuota        = 200
		qpmQuota        = 12000
		qphQuota        = 720000
		runDuration     = 10 * time.Second
	)

	var (
		scanServerHits atomic.Int64
		playServerHits atomic.Int64
		mockSeq        atomic.Int64
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seq := mockSeq.Add(1)
		delayUs := (seq % 11) * 100 // 0..1000us deterministic uniform
		if delayUs > 0 {
			time.Sleep(time.Duration(delayUs) * time.Microsecond)
		}
		if r.URL.Path == "/play" {
			playServerHits.Add(1)
		} else {
			scanServerHits.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":true,"code":0,"data":{"url":"https://cdn.example/video.mkv"}}`))
	}))
	defer server.Close()

	transport := &http.Transport{
		MaxIdleConns:        256,
		MaxIdleConnsPerHost: 256,
		IdleConnTimeout:     30 * time.Second,
	}
	defer transport.CloseIdleConnections()

	cfg := cloudkit.DefaultClientConfig()
	cfg.Transport = transport
	cfg.Timeout = 10 * time.Second
	client, err := cloudkit.NewClient(cfg)
	if err != nil {
		t.Fatalf("cloudkit.NewClient failed: %v", err)
	}
	defer func() { _ = client.Close() }()

	executor := NewQueueExecutor(qpsQuota, qpmQuota, qphQuota)
	executor.Start()
	defer executor.Stop()

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	var (
		errTracker     perftest.AtomicErrorTracker
		scanSuccess    atomic.Int64
		scanCanceled   atomic.Int64
		scanUnexpected atomic.Int64
		playSuccess    atomic.Int64
		playErrors     atomic.Int64
		scanSeq        atomic.Int64
	)

	scanSamples := make([][]int64, scanWorkers)
	playSamples := make([][]int64, playbackWorkers)

	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	stopTimer := time.AfterFunc(runDuration, runCancel)
	defer stopTimer.Stop()

	var wg sync.WaitGroup
	start := time.Now()

	// 32 normal scan workers saturating the rate-limited queue (20% proactively canceled)
	for w := range scanWorkers {
		scanSamples[w] = make([]int64, 0, 256)
		wg.Add(1)
		go func(wid int) {
			defer wg.Done()
			for {
				if runCtx.Err() != nil {
					return
				}
				idx := scanSeq.Add(1)
				proactiveCancel := (idx % 5) == 0 // 20% proactively canceled
				var (
					reqCtx context.Context
					cancel context.CancelFunc
					timer  *time.Timer
				)
				if proactiveCancel {
					reqCtx, cancel = context.WithCancel(runCtx)
					timer = time.AfterFunc(25*time.Millisecond, cancel)
				} else {
					reqCtx = runCtx
					cancel = func() {}
				}

				req := newOpenAPIRequest(http.MethodGet)
				respChan := make(chan *RequestResponse, 1)
				opStart := time.Now()
				executor.EnqueueRequest(&QueuedRequest{
					URL:             server.URL + "/scan",
					Method:          http.MethodGet,
					Client:          client,
					Request:         req,
					BypassRateLimit: false,
					Playback:        false,
					AccountID:       uint((wid % 4) + 1),
					ResponseChan:    respChan,
					CreatedAt:       opStart,
					Ctx:             reqCtx,
				})

				var resp *RequestResponse
				select {
				case resp = <-respChan:
				case <-runCtx.Done():
					if timer != nil {
						timer.Stop()
					}
					cancel()
					return
				}
				durNs := time.Since(opStart).Nanoseconds()
				if timer != nil {
					timer.Stop()
				}
				cancel()

				if resp != nil && resp.Error == nil {
					scanSuccess.Add(1)
					errTracker.RecordSuccess()
					scanSamples[wid] = append(scanSamples[wid], durNs)
				} else if proactiveCancel && resp != nil && (errors.Is(resp.Error, context.Canceled) || errors.Is(resp.Error, context.DeadlineExceeded) || strings.Contains(resp.Error.Error(), "exceed context deadline") || reqCtx.Err() != nil) {
					scanCanceled.Add(1)
				} else if runCtx.Err() != nil {
					return
				} else {
					scanUnexpected.Add(1)
					if resp != nil {
						errTracker.RecordError(resp.Error)
					} else {
						errTracker.RecordError(errors.New("nil response"))
					}
				}
			}
		}(w)
	}

	// 8 playback direct-link bypass workers
	for w := range playbackWorkers {
		playSamples[w] = make([]int64, 0, 4096)
		wg.Add(1)
		go func(wid int) {
			defer wg.Done()
			for {
				if runCtx.Err() != nil {
					return
				}
				req := newOpenAPIRequest(http.MethodGet)
				respChan := make(chan *RequestResponse, 1)
				opStart := time.Now()
				executor.EnqueueRequest(&QueuedRequest{
					URL:             server.URL + "/play",
					Method:          http.MethodGet,
					Client:          client,
					Request:         req,
					BypassRateLimit: true,
					Playback:        true,
					AccountID:       uint((wid % 4) + 1),
					ResponseChan:    respChan,
					CreatedAt:       opStart,
					Ctx:             runCtx,
				})

				var resp *RequestResponse
				select {
				case resp = <-respChan:
				case <-runCtx.Done():
					return
				}
				durNs := time.Since(opStart).Nanoseconds()

				if resp != nil && resp.Error == nil {
					playSuccess.Add(1)
					errTracker.RecordSuccess()
					playSamples[wid] = append(playSamples[wid], durNs)
				} else if runCtx.Err() != nil {
					return
				} else {
					playErrors.Add(1)
					if resp != nil {
						errTracker.RecordError(resp.Error)
					} else {
						errTracker.RecordError(errors.New("nil response"))
					}
				}
			}
		}(w)
	}

	wg.Wait()
	elapsed := time.Since(start)

	memStats := perftest.SnapshotMem(memBefore)

	allPlay := make([]int64, 0, playSuccess.Load())
	for _, s := range playSamples {
		allPlay = append(allPlay, s...)
	}
	allScan := make([]int64, 0, scanSuccess.Load())
	for _, s := range scanSamples {
		allScan = append(allScan, s...)
	}

	errStats := errTracker.Snapshot()
	sSucc := scanSuccess.Load()
	pSucc := playSuccess.Load()
	sHits := scanServerHits.Load()
	pHits := playServerHits.Load()
	totalQPS := float64(sSucc+pSucc) / elapsed.Seconds()

	budgetTokens := float64(qpsQuota) + float64(qpsQuota)*elapsed.Seconds()
	var tokenWastePct float64
	if budgetTokens > 0 {
		wasted := budgetTokens - float64(sSucc)
		if wasted < 0 {
			wasted = 0
		}
		tokenWastePct = wasted * 100.0 / budgetTokens
	}
	canceledUpstreamHits := max(int64(0), sHits-sSucc)

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "v115-rate-limit",
		Variant:        "v75",
		DurationMs:     float64(elapsed.Nanoseconds()) / 1e6,
		Throughput:     totalQPS,
		ThroughputUnit: "qps",
		LatencyMs:      perftest.ComputeLatency(allPlay),
		Errors:         errStats,
		Mem:            memStats,
		Extra: map[string]any{
			"playback_latency_ms":    perftest.ComputeLatency(allPlay),
			"scan_latency_ms":        perftest.ComputeLatency(allScan),
			"playback_qps":           float64(pSucc) / elapsed.Seconds(),
			"scan_qps":               float64(sSucc) / elapsed.Seconds(),
			"playback_success":       pSucc,
			"playback_errors":        playErrors.Load(),
			"scan_success":           sSucc,
			"scan_canceled_expected": scanCanceled.Load(),
			"scan_unexpected_errors": scanUnexpected.Load(),
			"scan_server_hits":       sHits,
			"playback_server_hits":   pHits,
			"canceled_upstream_hits": canceledUpstreamHits,
			"token_budget_est":       budgetTokens,
			"token_waste_rate_pct":   tokenWastePct,
			"bytes_per_op":           (memStats.TotalAllocMB * 1024 * 1024) / float64(max(int64(1), sSucc+pSucc)),
			"allocs_per_op":          float64(memStats.Mallocs) / float64(max(int64(1), sSucc+pSucc)),
		},
	})
}
