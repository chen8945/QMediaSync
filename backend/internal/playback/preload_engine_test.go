package playback

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestMediaPreloadEngineConfigurableWorkersAndCleanDrain(t *testing.T) {
	engine := NewMediaPreloadEngine(MediaPreloadEngineConfig{
		Workers:     3,
		QueueLimit:  8,
		StateLimit:  32,
		DetailDelay: 20 * time.Millisecond,
		WaitLimit:   5 * time.Second,
		RunLimit:    2 * time.Second,
		AccountGap:  10 * time.Millisecond,
	})
	engine.Apply(true, 1)
	engine.Start(t.Context())

	var active, maxActive, completed atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{}, 3)

	for i := range 3 {
		acc := PreloadAccount{Provider: "115", AccountID: uint(i + 1), UserID: "u-" + string(rune('a'+i))}
		key := "job-" + string(rune('a'+i))
		ok := engine.Submit(PreloadCandidate{
			Key: key, Scope: "scope-" + key, Source: key, Account: acc, Kind: PreloadNext,
			Run: func(ctx context.Context, task *PreloadTask) PreloadResult {
				cur := active.Add(1)
				for {
					prev := maxActive.Load()
					if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
						break
					}
				}
				started <- struct{}{}
				select {
				case <-gate:
				case <-ctx.Done():
				}
				active.Add(-1)
				completed.Add(1)
				return PreloadResult{Outcome: PreloadCached}
			},
		})
		if !ok {
			t.Fatalf("任务 %s 未被引擎接纳", key)
		}
	}

	for range 3 {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("3 个可配置 worker 未并发启动任务")
		}
	}
	if maxActive.Load() != 3 {
		t.Fatalf("并发 worker 峰值 = %d，期望 3", maxActive.Load())
	}
	stats := engine.Stats()
	if !stats.Enabled || stats.Generation != 1 || stats.Active != 3 {
		t.Fatalf("引擎运行快照异常：%+v", stats)
	}

	close(gate)
	engine.Stop()
	if completed.Load() != 3 || engine.Stats().Active != 0 || engine.Stats().Queued != 0 {
		t.Fatalf("Stop 未干净排空全部任务：completed=%d stats=%+v", completed.Load(), engine.Stats())
	}
}

func TestSweepPreloadDeviceMapRemovesExpiredEntries(t *testing.T) {
	now := time.Unix(1800000000, 0)
	entries := map[string]time.Time{
		"fresh": now.Add(-2 * time.Minute),
		"stale": now.Add(-10 * time.Minute),
	}
	SweepPreloadDeviceMap(entries, now, 5*time.Minute, func(seen, cur time.Time, ttl time.Duration) bool {
		return cur.Sub(seen) >= ttl
	})
	if len(entries) != 1 {
		t.Fatalf("过期清扫后条目数 = %d，期望 1", len(entries))
	}
	if _, ok := entries["fresh"]; !ok {
		t.Fatal("有效条目不应被清扫")
	}
}

func TestPreloadSharedHelpers(t *testing.T) {
	if got := PreloadTriggerLabel("Movie", PreloadDetail); got != "电影详情" {
		t.Fatalf("Trigger = %q", got)
	}
	if got := PreloadTriggerLabel("TV", PreloadDetail); got != "剧集页待播集" {
		t.Fatalf("Trigger = %q", got)
	}
	if got := PreloadTriggerLabel("Movie", PreloadNext); got != "准备下一分段" {
		t.Fatalf("Trigger = %q", got)
	}
	if got := FormatPreloadTitle("Pilot", "Demo", 1, 2, true); got != "Demo S01E02" {
		t.Fatalf("Title = %q", got)
	}
	if got := PreloadTicksToDuration(10_000_000, time.Hour); got != time.Second {
		t.Fatalf("Ticks = %v", got)
	}
	if got := PreloadTicksToDuration(int64(25*time.Hour/(100*time.Nanosecond)), 24*time.Hour); got != 0 {
		t.Fatalf("超限 Ticks 应返回 0，实际=%v", got)
	}
	if !ValidPreloadUA("Player/1.0", 64) || ValidPreloadUA("Bad\r\nUA", 64) || ValidPreloadUA("", 64) {
		t.Fatal("ValidPreloadUA 校验行为不符")
	}
	if PreloadHash("a", "bc") == PreloadHash("ab", "c") {
		t.Fatal("PreloadHash 缺少长度分隔导致碰撞")
	}

	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(`{"ok":true}`))
	_ = zw.Close()
	decoded, err := DecodePreloadMetadata(gz.Bytes(), "application/json; charset=utf-8", "gzip", 1024, true)
	if err != nil || string(decoded) != `{"ok":true}` {
		t.Fatalf("gzip 元数据解码失败：data=%q err=%v", decoded, err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Id":"42"}`))
	}))
	defer srv.Close()

	engine := NewMediaPreloadEngine(MediaPreloadEngineConfig{DetailDelay: time.Millisecond})
	engine.Apply(true, 1)
	engine.Start(t.Context())
	defer engine.Stop()

	done := make(chan struct{})
	engine.Submit(PreloadCandidate{
		Key: "fetch-test", Scope: "scope-fetch", Kind: PreloadNext,
		Run: func(ctx context.Context, task *PreloadTask) PreloadResult {
			defer close(done)
			var payload map[string]string
			status, err := FetchPreloadMetadataJSON(ctx, task, srv.Client(), func(callCtx context.Context) (*http.Request, error) {
				return http.NewRequestWithContext(callCtx, http.MethodGet, srv.URL+"/item", nil)
			}, &payload, PreloadMetadataFetchOptions{SafeGET: true, RequireJSONType: true})
			if err != nil || status != http.StatusOK || payload["Id"] != "42" {
				t.Errorf("FetchPreloadMetadataJSON 异常：status=%d payload=%v err=%v", status, payload, err)
			}
			return PreloadResult{Outcome: PreloadCached}
		},
	})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("FetchPreloadMetadataJSON 测试任务超时")
	}
}
