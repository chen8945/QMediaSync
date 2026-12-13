//go:build perf

package logstream

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/perftest"
)

func parsePerfLogTS(msg string) (int64, bool) {
	idx := strings.Index(msg, "ts=")
	if idx < 0 {
		return 0, false
	}
	rest := msg[idx+3:]
	end := strings.IndexByte(rest, ' ')
	if end >= 0 {
		rest = rest[:end]
	}
	v, err := strconv.ParseInt(rest, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func TestPerfLogStream(t *testing.T) {
	const (
		numFiles      = 4
		subsPerFile   = 16
		totalSubs     = numFiles * subsPerFile
		subBuffer     = 4096
		phase1Lines   = 1250
		phase2Burst   = 1250 // 4 * 1250 = 5,000-line burst pulse
		phase3Lines   = 2500
		linesPerFile  = phase1Lines + phase2Burst + phase3Lines // 5,000/file = 20,000 total
		totalSrcLines = numFiles * linesPerFile
		expectedDeliv = totalSrcLines * subsPerFile
	)

	dir := t.TempDir()
	paths := make([]string, numFiles)
	for i := range numFiles {
		p := filepath.Join(dir, fmt.Sprintf("app-%d.log", i))
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatalf("create log file failed: %v", err)
		}
		paths[i] = p
	}

	mgr := NewManager()
	defer mgr.Close()

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		errTracker       perftest.AtomicErrorTracker
		deliveredLines   atomic.Int64
		resyncRotated    atomic.Int64
		resyncOverflow   atomic.Int64
		resyncOther      atomic.Int64
		subDoneCount     atomic.Int64
		perSubSamples    = make([][]int64, totalSubs)
		rotDetectSamples = make([][]int64, totalSubs)
		lastRotateTS     [numFiles]atomic.Int64
	)

	allDone := make(chan struct{})
	var closeAllDone sync.Once

	var subWG sync.WaitGroup
	var subReady sync.WaitGroup
	subReady.Add(totalSubs)

	for fIdx := range numFiles {
		for sIdx := range subsPerFile {
			globalSub := fIdx*subsPerFile + sIdx
			perSubSamples[globalSub] = make([]int64, 0, linesPerFile)
			rotDetectSamples[globalSub] = make([]int64, 0, 4)
			subWG.Add(1)
			go func(fileIdx, sid int, path string) {
				defer subWG.Done()
				ch, unsub, err := mgr.Subscribe(ctx, path, 0, subBuffer, "")
				if err != nil {
					errTracker.RecordError(err)
					subReady.Done()
					return
				}
				subReady.Done()
				defer func() {
					if unsub != nil {
						unsub()
					}
				}()

				var got int64
				markedDone := false
				for {
					select {
					case <-ctx.Done():
						return
					case msg, ok := <-ch:
						if !ok {
							if unsub != nil {
								unsub()
								unsub = nil
							}
							for retry := range 50 {
								if ctx.Err() != nil {
									return
								}
								newCh, newUnsub, subErr := mgr.Subscribe(ctx, path, 0, subBuffer, "")
								if subErr == nil {
									ch, unsub = newCh, newUnsub
									break
								}
								if retry == 49 {
									errTracker.RecordError(subErr)
									return
								}
								time.Sleep(10 * time.Millisecond)
							}
							continue
						}
						switch msg.Type {
						case "log_append":
							nowNs := time.Now().UnixNano()
							if writeTS, ok := parsePerfLogTS(msg.Entry.Message); ok {
								lat := nowNs - writeTS
								if lat < 0 {
									lat = 0
								}
								perSubSamples[sid] = append(perSubSamples[sid], lat)
							}
							got++
							errTracker.RecordSuccess()
							deliveredLines.Add(1)
							if !markedDone && got >= linesPerFile {
								markedDone = true
								if subDoneCount.Add(1) == totalSubs {
									closeAllDone.Do(func() { close(allDone) })
								}
							}
						case "resync_required":
							nowNs := time.Now().UnixNano()
							switch msg.Reason {
							case "log_file_rotated", "log_file_truncated":
								resyncRotated.Add(1)
								if rts := lastRotateTS[fileIdx].Load(); rts > 0 {
									d := nowNs - rts
									if d >= 0 && d < int64(5*time.Second) {
										rotDetectSamples[sid] = append(rotDetectSamples[sid], d)
									}
								}
							case "subscriber_queue_full":
								resyncOverflow.Add(1)
							default:
								resyncOther.Add(1)
							}
							if unsub != nil {
								unsub()
								unsub = nil
							}
							for retry := range 50 {
								if ctx.Err() != nil {
									return
								}
								newCh, newUnsub, subErr := mgr.Subscribe(ctx, path, 0, subBuffer, "")
								if subErr == nil {
									ch, unsub = newCh, newUnsub
									break
								}
								if retry == 49 {
									errTracker.RecordError(subErr)
									return
								}
								time.Sleep(10 * time.Millisecond)
							}
						case "error":
							errTracker.RecordError(fmt.Errorf("tailer error: %s", msg.Reason))
						}
					}
				}
			}(fIdx, globalSub, paths[fIdx])
		}
	}

	subReady.Wait()
	time.Sleep(50 * time.Millisecond)

	start := time.Now()
	var writerWG sync.WaitGroup
	for fIdx := range numFiles {
		writerWG.Add(1)
		go func(fileIdx int, path string) {
			defer writerWG.Done()
			openFile := func() *os.File {
				f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
				if err != nil {
					t.Errorf("open log failed: %v", err)
				}
				return f
			}
			f := openFile()
			if f == nil {
				return
			}
			seq := 0
			writeLine := func() {
				seq++
				line := fmt.Sprintf("2026/12/08 12:00:00.000001 [INFO] ts=%d seq=%d file=%d msg=bench-logstream-payload\n",
					time.Now().UnixNano(), seq, fileIdx)
				if _, err := f.WriteString(line); err != nil {
					t.Errorf("write log failed: %v", err)
				}
			}
			rotate := func(rotNum int) {
				_ = f.Close()
				rotPath := fmt.Sprintf("%s.%d", path, rotNum)
				lastRotateTS[fileIdx].Store(time.Now().UnixNano())
				if err := os.Rename(path, rotPath); err != nil {
					t.Errorf("rotate rename failed: %v", err)
				}
				nf, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
				if err != nil {
					t.Errorf("create rotated log failed: %v", err)
					return
				}
				f = nf
			}

			for i := range phase1Lines {
				writeLine()
				if (i+1)%25 == 0 {
					time.Sleep(10 * time.Millisecond)
				}
			}
			time.Sleep(350 * time.Millisecond)

			rotate(1)
			time.Sleep(350 * time.Millisecond)

			for range phase2Burst {
				writeLine()
			}
			time.Sleep(350 * time.Millisecond)

			rotate(2)
			time.Sleep(350 * time.Millisecond)

			for i := range phase3Lines {
				writeLine()
				if (i+1)%50 == 0 {
					time.Sleep(5 * time.Millisecond)
				}
			}
			_ = f.Close()
		}(fIdx, paths[fIdx])
	}

	writerWG.Wait()
	select {
	case <-allDone:
	case <-time.After(3 * time.Second):
	}
	elapsed := time.Since(start)
	cancel()
	subWG.Wait()

	memStats := perftest.SnapshotMem(memBefore)

	allLat := make([]int64, 0, deliveredLines.Load())
	for _, s := range perSubSamples {
		allLat = append(allLat, s...)
	}
	allRot := make([]int64, 0, resyncRotated.Load())
	for _, s := range rotDetectSamples {
		allRot = append(allRot, s...)
	}

	errStats := errTracker.Snapshot()
	deliv := deliveredLines.Load()
	overflows := resyncOverflow.Load()
	others := resyncOther.Load()
	unexpectedResync := overflows + others
	resyncRatePct := float64(unexpectedResync) * 100.0 / float64(max(int64(1), deliv))
	completenessPct := float64(deliv) * 100.0 / float64(expectedDeliv)

	perftest.EmitResult(t, perftest.RoundResult{
		Scenario:       "log-stream",
		Variant:        "v75",
		DurationMs:     float64(elapsed.Nanoseconds()) / 1e6,
		Throughput:     float64(deliv) / elapsed.Seconds(),
		ThroughputUnit: "delivered_lines/s",
		LatencyMs:      perftest.ComputeLatency(allLat),
		Errors:         errStats,
		Mem:            memStats,
		Extra: map[string]any{
			"files":                      numFiles,
			"subscribers_total":          totalSubs,
			"source_lines_written":       totalSrcLines,
			"source_lines_per_sec":       float64(totalSrcLines) / elapsed.Seconds(),
			"expected_delivered_lines":   expectedDeliv,
			"actual_delivered_lines":     deliv,
			"delivery_completeness_pct":  completenessPct,
			"rotations_per_file":         2,
			"resync_rotated_count":       resyncRotated.Load(),
			"resync_overflow_count":      overflows,
			"resync_other_count":         others,
			"unexpected_resync_rate_pct": resyncRatePct,
			"rotation_detect_latency_ms": perftest.ComputeLatency(allRot),
		},
	})
}
