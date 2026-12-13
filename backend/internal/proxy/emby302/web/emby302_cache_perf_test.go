//go:build perf

package web

import (
	"context"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/perftest"
	"qmediasync/internal/proxy/emby302/config"
	"qmediasync/internal/proxy/emby302/service/emby"
	"qmediasync/internal/proxy/emby302/service/m3u8"
	"qmediasync/internal/proxy/emby302/util/https"
	"qmediasync/internal/proxy/emby302/web/cache"
	"qmediasync/internal/proxy/playback"
)

func TestPerfEmby302Cache(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	prevAppLog := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = prevAppLog })

	const (
		workers        = 64
		directLinkOps  = 10000
		proxyOps       = 10000
		totalOps       = directLinkOps + proxyOps
		coldURLCount   = 100
		proxyItemCount = 100
	)

	prevConfig := config.C
	config.C = &config.Config{
		Cache: &config.Cache{Enable: true},
		Emby:  &config.Emby{DownloadStrategy: "origin"},
	}
	defer func() { config.C = prevConfig }()

	db.Cache.InitWithSize(20 * 1024 * 1024)
	defer db.Cache.Clear()

	var (
		directUpstreamHits atomic.Int64
		embyUpstreamHits   atomic.Int64
	)

	var directServer *httptest.Server
	directServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/strm/") {
			directUpstreamHits.Add(1)
			time.Sleep(1 * time.Millisecond)
			id := strings.TrimPrefix(r.URL.Path, "/strm/")
			w.Header().Set("Location", directServer.URL+"/cdn/"+id)
			w.WriteHeader(http.StatusFound)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/cdn/") {
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Length", "1")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("x"))
			return
		}
		http.NotFound(w, r)
	}))
	defer directServer.Close()

	subtitlePayload := strings.Repeat("WEBVTT\n00:00:01.000 --> 00:00:02.000\nPerfTestSubtitleLine\n\n", 32)
	embyOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		embyUpstreamHits.Add(1)
		time.Sleep(500 * time.Microsecond)
		w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, subtitlePayload)
	}))
	defer embyOrigin.Close()

	embyClient := https.NewClient(https.ClientOptions{})
	defer embyClient.CloseIdleConnections()
	responses := cache.NewStore(time.Hour)
	defer func() { _ = responses.Stop(context.Background()) }()
	playlists := m3u8.NewStore(embyClient)
	defer func() { _ = playlists.Stop(context.Background()) }()

	session := emby.NewSession(emby.SessionOptions{
		Origin: embyOrigin.URL,
		Client: embyClient,
		Cache:  responses.NewScope(),
	})
	defer session.Close()

	router := NewRouter(session, nil, playlists, true)
	proxyServer := httptest.NewServer(router)
	defer proxyServer.Close()

	directTransport := &http.Transport{
		MaxIdleConns:        128,
		MaxIdleConnsPerHost: 128,
		IdleConnTimeout:     30 * time.Second,
	}
	defer directTransport.CloseIdleConnections()

	proxyHTTPClient := &http.Client{
		Transport: &http.Transport{
			MaxIdleConns:        128,
			MaxIdleConnsPerHost: 128,
			IdleConnTimeout:     30 * time.Second,
		},
		Timeout: 10 * time.Second,
	}
	defer proxyHTTPClient.CloseIdleConnections()

	directURLs := make([]string, coldURLCount)
	for i := range coldURLCount {
		directURLs[i] = fmt.Sprintf("%s/strm/movie-%03d.mp4", directServer.URL, i)
	}
	proxyURLs := make([]string, proxyItemCount)
	for i := range proxyItemCount {
		proxyURLs[i] = fmt.Sprintf("%s/Videos/item-%03d/subtitles.vtt?api_key=testkey", proxyServer.URL, i)
	}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	var (
		errTracker    perftest.AtomicErrorTracker
		directSuccess atomic.Int64
		proxySuccess  atomic.Int64
	)

	directSamples := make([][]int64, workers)
	proxySamples := make([][]int64, workers)

	start := time.Now()

	// Phase 1: 10,000 direct-link cold singleflight + cache-hit requests across 64 goroutines
	directStart := time.Now()
	var wg1 sync.WaitGroup
	baseDirect := directLinkOps / workers
	remDirect := directLinkOps % workers
	ctx := context.Background()
	for w := range workers {
		n := baseDirect
		if w < remDirect {
			n++
		}
		samples := make([]int64, n)
		directSamples[w] = samples
		wg1.Add(1)
		go func(wid, ops int, lat []int64) {
			defer wg1.Done()
			rng := rand.New(rand.NewPCG(20260407, uint64(wid+1)))
			headers := http.Header{"User-Agent": {"QMS-Perf-Player/1.0"}}
			for i := range ops {
				var urlIdx int
				if i < coldURLCount {
					urlIdx = i
				} else {
					urlIdx = rng.IntN(coldURLCount)
				}
				opStart := time.Now()
				_, err := playback.ResolveExternalLink(ctx, directURLs[urlIdx], headers, directTransport)
				lat[i] = time.Since(opStart).Nanoseconds()
				if err != nil {
					errTracker.RecordError(err)
				} else {
					directSuccess.Add(1)
					errTracker.RecordSuccess()
				}
			}
		}(w, n, samples)
	}
	wg1.Wait()
	directElapsed := time.Since(directStart)

	// Phase 2: 10,000 Emby 302 proxy keep-alive HTTP requests across 64 goroutines
	proxyStart := time.Now()
	var wg2 sync.WaitGroup
	baseProxy := proxyOps / workers
	remProxy := proxyOps % workers
	for w := range workers {
		n := baseProxy
		if w < remProxy {
			n++
		}
		samples := make([]int64, n)
		proxySamples[w] = samples
		wg2.Add(1)
		go func(wid, ops int, lat []int64) {
			defer wg2.Done()
			rng := rand.New(rand.NewPCG(20260417, uint64(wid+1)))
			for i := range ops {
				var urlIdx int
				if i < proxyItemCount {
					urlIdx = i
				} else {
					urlIdx = rng.IntN(proxyItemCount)
				}
				opStart := time.Now()
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, proxyURLs[urlIdx], nil)
				if err != nil {
					lat[i] = time.Since(opStart).Nanoseconds()
					errTracker.RecordError(err)
					continue
				}
				req.Header.Set("User-Agent", "QMS-Perf-Client/1.0")
				resp, err := proxyHTTPClient.Do(req)
				if err != nil {
					lat[i] = time.Since(opStart).Nanoseconds()
					errTracker.RecordError(err)
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				lat[i] = time.Since(opStart).Nanoseconds()
				if resp.StatusCode != http.StatusOK {
					errTracker.RecordError(fmt.Errorf("unexpected status %d", resp.StatusCode))
				} else {
					proxySuccess.Add(1)
					errTracker.RecordSuccess()
				}
			}
		}(w, n, samples)
	}
	wg2.Wait()
	proxyElapsed := time.Since(proxyStart)
	totalElapsed := time.Since(start)

	memStats := perftest.SnapshotMem(memBefore)

	allDirect := make([]int64, 0, directLinkOps)
	for _, s := range directSamples {
		allDirect = append(allDirect, s...)
	}
	allProxy := make([]int64, 0, proxyOps)
	for _, s := range proxySamples {
		allProxy = append(allProxy, s...)
	}
	allCombined := make([]int64, 0, totalOps)
	allCombined = append(allCombined, allDirect...)
	allCombined = append(allCombined, allProxy...)

	errStats := errTracker.Snapshot()
	dHits := directUpstreamHits.Load()
	eHits := embyUpstreamHits.Load()
	var directCoalesce float64
	if dHits > 0 {
		directCoalesce = float64(directSuccess.Load()) / float64(dHits)
	}
	var proxyCoalesce float64
	if eHits > 0 {
		proxyCoalesce = float64(proxySuccess.Load()) / float64(eHits)
	}

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "emby302-cache",
		Variant:        "v75",
		DurationMs:     float64(totalElapsed.Nanoseconds()) / 1e6,
		Throughput:     float64(errStats.TotalOps) / totalElapsed.Seconds(),
		ThroughputUnit: "qps",
		LatencyMs:      perftest.ComputeLatency(allCombined),
		Errors:         errStats,
		Mem:            memStats,
		Extra: map[string]any{
			"workers":                      workers,
			"direct_link_ops":              directSuccess.Load(),
			"direct_link_qps":              float64(directSuccess.Load()) / directElapsed.Seconds(),
			"direct_link_latency_ms":       perftest.ComputeLatency(allDirect),
			"direct_upstream_hits":         dHits,
			"direct_coalesce_ratio":        directCoalesce,
			"emby302_proxy_ops":            proxySuccess.Load(),
			"emby302_proxy_qps":            float64(proxySuccess.Load()) / proxyElapsed.Seconds(),
			"emby302_proxy_latency_ms":     perftest.ComputeLatency(allProxy),
			"emby302_upstream_hits":        eHits,
			"emby302_cache_coalesce_ratio": proxyCoalesce,
		},
	})
}
