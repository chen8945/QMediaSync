//go:build perf

package proxyhttp

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/perftest"
)

func TestPerfTLSReloader(t *testing.T) {
	const (
		workers       = 32
		runDuration   = 10 * time.Second
		checkInterval = 100 * time.Millisecond
	)

	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")

	// Pre-generate 5 distinct valid certificate pairs (serials 1..5)
	type certPair struct {
		serial  int64
		certPEM []byte
		keyPEM  []byte
	}
	pairs := make([]certPair, 5)
	for i := range 5 {
		serial := int64(i + 1)
		cPEM, kPEM, _ := generateTestCertPEM(t, fmt.Sprintf("qms-bench-%d.local", serial), serial)
		pairs[i] = certPair{serial: serial, certPEM: cPEM, keyPEM: kPEM}
	}

	baseModTime := time.Now().Add(-10 * time.Second)
	writeCertPair(t, certFile, keyFile, pairs[0].certPEM, pairs[0].keyPEM, baseModTime)

	var warnCount atomic.Int64
	reloader, err := NewCertReloader(
		certFile,
		keyFile,
		WithCheckInterval(checkInterval),
		WithWarnHandler(func(err error) {
			if err != nil {
				warnCount.Add(1)
			}
		}),
	)
	if err != nil {
		t.Fatalf("NewCertReloader failed: %v", err)
	}

	tlsCfg := &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: reloader.GetCertificate,
	}

	ln, err := tls.Listen("tcp", "127.0.0.1:0", tlsCfg)
	if err != nil {
		t.Fatalf("tls.Listen failed: %v", err)
	}
	addr := ln.Addr().String()

	var serverWG sync.WaitGroup
	serverWG.Add(1)
	go func() {
		defer serverWG.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				if tc, ok := c.(*tls.Conn); ok {
					_ = tc.Handshake()
				}
				_, _ = c.Write([]byte("K"))
			}(conn)
		}
	}()
	defer func() {
		_ = ln.Close()
		serverWG.Wait()
	}()

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	var (
		errTracker     perftest.AtomicErrorTracker
		observedMu     sync.Mutex
		observedSerial = make(map[int64]int64)
		rotAttempted   atomic.Int64
	)

	perWorkerSamples := make([][]int64, workers)
	runCtx, runCancel := context.WithTimeout(context.Background(), runDuration)
	defer runCancel()

	// Rotator goroutine: 5 disk rotations (4 valid + 1 corrupted fallback at step 3)
	var rotWG sync.WaitGroup
	rotWG.Add(1)
	go func() {
		defer rotWG.Done()
		schedule := []struct {
			delay   time.Duration
			corrupt bool
			pairIdx int
		}{
			{1500 * time.Millisecond, false, 1}, // valid serial 2
			{3000 * time.Millisecond, false, 2}, // valid serial 3
			{4500 * time.Millisecond, true, -1}, // corrupted cert -> must fallback to serial 3
			{6000 * time.Millisecond, false, 3}, // valid serial 4
			{7500 * time.Millisecond, false, 4}, // valid serial 5
		}
		t0 := time.Now()
		for stepIdx, step := range schedule {
			wait := time.Until(t0.Add(step.delay))
			if wait > 0 {
				select {
				case <-runCtx.Done():
					return
				case <-time.After(wait):
				}
			}
			modTime := baseModTime.Add(time.Duration(stepIdx+2) * time.Second)
			if step.corrupt {
				_ = os.WriteFile(certFile, []byte("-----BEGIN CERTIFICATE-----\nCORRUPTED\n-----END CERTIFICATE-----\n"), 0o600)
				_ = os.Chtimes(certFile, modTime, modTime)
			} else {
				p := pairs[step.pairIdx]
				tmpCert := certFile + ".tmp"
				tmpKey := keyFile + ".tmp"
				_ = os.WriteFile(tmpCert, p.certPEM, 0o600)
				_ = os.WriteFile(tmpKey, p.keyPEM, 0o600)
				_ = os.Chtimes(tmpCert, modTime, modTime)
				_ = os.Chtimes(tmpKey, modTime, modTime)
				_ = os.Rename(tmpCert, certFile)
				_ = os.Rename(tmpKey, keyFile)
			}
			rotAttempted.Add(1)
		}
	}()

	var wg sync.WaitGroup
	start := time.Now()
	for w := range workers {
		perWorkerSamples[w] = make([]int64, 0, 2048)
		wg.Add(1)
		go func(wid int) {
			defer wg.Done()
			dialer := &net.Dialer{Timeout: 3 * time.Second}
			clientTLS := &tls.Config{
				InsecureSkipVerify:     true,
				ServerName:             "127.0.0.1",
				SessionTicketsDisabled: true, // force full TLS handshake every time
			}
			buf := make([]byte, 1)
			localSerials := make(map[int64]int64)
			for {
				if runCtx.Err() != nil {
					break
				}
				opStart := time.Now()
				conn, err := tls.DialWithDialer(dialer, "tcp", addr, clientTLS)
				if err != nil {
					if runCtx.Err() != nil {
						break
					}
					errTracker.RecordError(err)
					continue
				}
				state := conn.ConnectionState()
				_, rerr := conn.Read(buf)
				_ = conn.Close()
				dur := time.Since(opStart).Nanoseconds()
				if rerr != nil || len(state.PeerCertificates) == 0 {
					if runCtx.Err() != nil {
						break
					}
					if rerr == nil {
						rerr = fmt.Errorf("missing peer cert")
					}
					errTracker.RecordError(rerr)
					continue
				}
				serial := state.PeerCertificates[0].SerialNumber.Int64()
				localSerials[serial]++
				perWorkerSamples[wid] = append(perWorkerSamples[wid], dur)
				errTracker.RecordSuccess()
			}
			observedMu.Lock()
			for k, v := range localSerials {
				observedSerial[k] += v
			}
			observedMu.Unlock()
		}(w)
	}
	wg.Wait()
	rotWG.Wait()
	elapsed := time.Since(start)

	memStats := perftest.SnapshotMem(memBefore)
	allLat := make([]int64, 0, errTracker.Snapshot().TotalOps)
	for _, s := range perWorkerSamples {
		allLat = append(allLat, s...)
	}
	errStats := errTracker.Snapshot()

	validRotationsObserved := 0
	serialCounts := make(map[string]int64, len(observedSerial))
	for serial, cnt := range observedSerial {
		serialCounts[fmt.Sprintf("serial_%d", serial)] = cnt
		if serial >= 2 && cnt > 0 {
			validRotationsObserved++
		}
	}

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "tls-reloader",
		Variant:        "v75",
		DurationMs:     float64(elapsed.Nanoseconds()) / 1e6,
		Throughput:     float64(errStats.SuccessOps) / elapsed.Seconds(),
		ThroughputUnit: "handshakes/s",
		LatencyMs:      perftest.ComputeLatency(allLat),
		Errors:         errStats,
		Mem:            memStats,
		Extra: map[string]any{
			"workers":                  workers,
			"rotations_attempted":      rotAttempted.Load(),
			"valid_rotations_observed": validRotationsObserved,
			"corrupt_fallback_warns":   warnCount.Load(),
			"observed_cert_serials":    serialCounts,
		},
	})
}
