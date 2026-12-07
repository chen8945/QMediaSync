package db

import (
	"bytes"
	"crypto/md5"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coocood/freecache"

	"qmediasync/internal/helpers"
)

type fixedFreecacheTimer struct {
	now uint32
}

func (t fixedFreecacheTimer) Now() uint32 {
	return t.now
}

func TestCacheSetReturnsWriteErrors(t *testing.T) {
	cache := NewCache(512 << 10)
	if err := cache.Set("valid", []byte("value"), -1); err != nil || string(cache.Get("valid")) != "value" {
		t.Fatalf("成功写入未保留值：err=%v", err)
	}
	if ttl, err := cache.TTL("valid"); err != nil || ttl == 0 || ttl > DefaultExpire {
		t.Fatalf("默认过期时间异常：ttl=%d err=%v", ttl, err)
	}
	if err := cache.Set("too-large", bytes.Repeat([]byte("x"), 1024), 60); !errors.Is(err, freecache.ErrLargeEntry) {
		t.Fatalf("未返回底层写入错误：err=%v", err)
	}
	if cache.Get("too-large") != nil {
		t.Fatal("失败写入仍留下缓存值")
	}
	if !cache.Delete("valid") {
		t.Fatal("删除已有键应返回 true")
	}
	if cache.Delete("valid") {
		t.Fatal("重复删除不存在键应返回 false")
	}
	var unavailable CacheGlobal
	if err := unavailable.Set("key", []byte("value"), 60); !errors.Is(err, ErrCacheUnavailable) {
		t.Fatalf("未初始化缓存没有安全失败：err=%v", err)
	}
}

func TestCacheNilAndUnavailableSafety(t *testing.T) {
	var nilCache *CacheGlobal
	var zeroCache CacheGlobal
	cases := []struct {
		name  string
		cache *CacheGlobal
	}{
		{name: "nil 指针", cache: nilCache},
		{name: "零值实例", cache: &zeroCache},
		{name: "NewCache(0)", cache: NewCache(0)},
		{name: "NewCache(-1)", cache: NewCache(-1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cache.Available() {
				t.Fatal("不可用缓存 Available() 应返回 false")
			}
			if got := tc.cache.SizeBytes(); got != 0 {
				t.Fatalf("不可用缓存 SizeBytes() = %d，期望 0", got)
			}
			if err := tc.cache.Set("k", []byte("v"), 60); !errors.Is(err, ErrCacheUnavailable) {
				t.Fatalf("不可用缓存 Set() err = %v，期望 ErrCacheUnavailable", err)
			}
			if got := tc.cache.Get("k"); got != nil {
				t.Fatalf("不可用缓存 Get() = %q，期望 nil", got)
			}
			if tc.cache.Delete("k") {
				t.Fatal("不可用缓存 Delete() 应返回 false")
			}
			if ttl, err := tc.cache.TTL("k"); ttl != 0 || !errors.Is(err, ErrCacheUnavailable) {
				t.Fatalf("不可用缓存 TTL() = (%d, %v)，期望 (0, ErrCacheUnavailable)", ttl, err)
			}
		})
	}
	// nil 接收者在生命周期辅助方法上也必须安全不 panic。
	if err := nilCache.Resize(MinCacheSizeBytes); !errors.Is(err, ErrCacheUnavailable) {
		t.Fatalf("nil 缓存 Resize() err = %v，期望 ErrCacheUnavailable", err)
	}
	nilCache.InitWithSize(MinCacheSizeBytes)
	nilCache.Clear()
	zeroCache.Clear()
	if prevInst, prevSize := nilCache.SwapInstance(nil, 0); prevInst != nil || prevSize != 0 {
		t.Fatalf("nil 缓存 SwapInstance() = (%v, %d)，期望 (nil, 0)", prevInst, prevSize)
	}
}

func TestCacheClearRemovesAllEntries(t *testing.T) {
	cache := NewCache(MinCacheSizeBytes)
	if err := cache.Set("k1", []byte("v1"), 60); err != nil {
		t.Fatalf("写入 k1 失败：%v", err)
	}
	if err := cache.Set("k2", []byte("v2"), 0); err != nil {
		t.Fatalf("写入 k2 失败：%v", err)
	}
	cache.Clear()
	if !cache.Available() || cache.SizeBytes() != MinCacheSizeBytes {
		t.Fatalf("Clear 后缓存应保持可用与原容量：available=%v size=%d", cache.Available(), cache.SizeBytes())
	}
	if got := cache.Get("k1"); got != nil {
		t.Fatalf("Clear 后 k1 仍存在：%q", got)
	}
	if got := cache.Get("k2"); got != nil {
		t.Fatalf("Clear 后 k2 仍存在：%q", got)
	}
	if err := cache.Set("k3", []byte("v3"), 60); err != nil || string(cache.Get("k3")) != "v3" {
		t.Fatalf("Clear 后缓存写入异常：err=%v got=%q", err, cache.Get("k3"))
	}
}

func TestCacheSizeClampAndValidate(t *testing.T) {
	clampCases := []struct {
		name         string
		input        int
		wantClamped  int
		wantAdjusted bool
	}{
		{name: "零值回落默认 20 MiB", input: 0, wantClamped: DefaultCacheSizeBytes, wantAdjusted: true},
		{name: "负数回落默认 20 MiB", input: -1, wantClamped: DefaultCacheSizeBytes, wantAdjusted: true},
		{name: "1 MiB 裁剪到最小 8 MiB", input: 1 << 20, wantClamped: MinCacheSizeBytes, wantAdjusted: true},
		{name: "小于最小边界", input: MinCacheSizeBytes - 1, wantClamped: MinCacheSizeBytes, wantAdjusted: true},
		{name: "最小边界 8 MiB", input: MinCacheSizeBytes, wantClamped: MinCacheSizeBytes, wantAdjusted: false},
		{name: "默认值 20 MiB", input: DefaultCacheSizeBytes, wantClamped: DefaultCacheSizeBytes, wantAdjusted: false},
		{name: "最大边界 512 MiB", input: MaxCacheSizeBytes, wantClamped: MaxCacheSizeBytes, wantAdjusted: false},
		{name: "大于最大边界", input: MaxCacheSizeBytes + 1, wantClamped: MaxCacheSizeBytes, wantAdjusted: true},
		{name: "1024 MiB 裁剪到最大 512 MiB", input: 1024 << 20, wantClamped: MaxCacheSizeBytes, wantAdjusted: true},
	}
	for _, tc := range clampCases {
		t.Run(tc.name, func(t *testing.T) {
			got, adjusted := ClampCacheSizeBytes(tc.input)
			if got != tc.wantClamped || adjusted != tc.wantAdjusted {
				t.Fatalf("ClampCacheSizeBytes(%d) = (%d, %v)，期望 (%d, %v)", tc.input, got, adjusted, tc.wantClamped, tc.wantAdjusted)
			}
		})
	}

	validateCases := []struct {
		name    string
		input   int
		wantErr error
	}{
		{name: "负数拒绝", input: -1, wantErr: ErrInvalidCacheSize},
		{name: "零值拒绝", input: 0, wantErr: ErrInvalidCacheSize},
		{name: "低于 8 MiB 拒绝", input: MinCacheSizeBytes - 1, wantErr: ErrInvalidCacheSize},
		{name: "等于 8 MiB 通过", input: MinCacheSizeBytes, wantErr: nil},
		{name: "等于 20 MiB 通过", input: DefaultCacheSizeBytes, wantErr: nil},
		{name: "等于 512 MiB 通过", input: MaxCacheSizeBytes, wantErr: nil},
		{name: "高于 512 MiB 拒绝", input: MaxCacheSizeBytes + 1, wantErr: ErrInvalidCacheSize},
	}
	for _, tc := range validateCases {
		t.Run("validate/"+tc.name, func(t *testing.T) {
			err := ValidateCacheSizeBytes(tc.input)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidateCacheSizeBytes(%d) = %v，期望 %v", tc.input, err, tc.wantErr)
			}
		})
	}
}

func TestCacheInitClampAndNilLogger(t *testing.T) {
	prevInst, prevSize := Cache.SwapInstance(nil, 0)
	prevConfigSize := helpers.GlobalConfig.CacheSize
	prevLogger := helpers.AppLogger
	prevLevel := helpers.ConfiguredLogLevel()
	t.Cleanup(func() {
		Cache.SwapInstance(prevInst, prevSize)
		helpers.GlobalConfig.CacheSize = prevConfigSize
		helpers.AppLogger = prevLogger
		helpers.SetGlobalLogLevel(prevLevel)
	})

	// AppLogger 为 nil 时裁剪和初始化不应 panic。
	helpers.AppLogger = nil
	helpers.GlobalConfig.CacheSize = 0
	InitCache()
	if !Cache.Available() || Cache.SizeBytes() != DefaultCacheSizeBytes {
		t.Fatalf("InitCache(0) 状态异常：available=%v size=%d", Cache.Available(), Cache.SizeBytes())
	}

	// 小于 8 MiB 时裁剪到 8 MiB 并记录 WARN 日志。
	var logBuf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	helpers.SetGlobalLogLevel(helpers.LogLevelWarn)
	InitCacheWithSize(1 << 20)
	if !Cache.Available() || Cache.SizeBytes() != MinCacheSizeBytes {
		t.Fatalf("InitCacheWithSize(1 MiB) 状态异常：available=%v size=%d", Cache.Available(), Cache.SizeBytes())
	}
	if !strings.Contains(logBuf.String(), "已调整为") {
		t.Fatalf("超出范围裁剪时未输出警告日志：%q", logBuf.String())
	}
}

func TestCacheResizeValidationAndNoOp(t *testing.T) {
	cache := NewCache(MinCacheSizeBytes)
	if err := cache.Set("keep", []byte("value"), 120); err != nil {
		t.Fatalf("写入初始值失败：%v", err)
	}
	beforeInst := cache.state.Load().instance

	for _, invalid := range []int{-1, 0, MinCacheSizeBytes - 1, MaxCacheSizeBytes + 1} {
		if err := cache.Resize(invalid); !errors.Is(err, ErrInvalidCacheSize) {
			t.Fatalf("Resize(%d) = %v，期望 ErrInvalidCacheSize", invalid, err)
		}
		if cache.state.Load().instance != beforeInst || cache.SizeBytes() != MinCacheSizeBytes || string(cache.Get("keep")) != "value" {
			t.Fatalf("Resize(%d) 拒绝后意外修改了现有缓存状态", invalid)
		}
	}

	// 相同容量 Resize 应为无操作，不重新分配底层实例。
	if err := cache.Resize(MinCacheSizeBytes); err != nil {
		t.Fatalf("同容量 Resize 失败：%v", err)
	}
	if cache.state.Load().instance != beforeInst || string(cache.Get("keep")) != "value" {
		t.Fatal("同容量 Resize 不应替换底层实例或丢失数据")
	}

	// 不可用实例调用合法容量 Resize 后应变为可用。
	uninit := NewCache(0)
	if err := uninit.Resize(MinCacheSizeBytes); err != nil {
		t.Fatalf("未初始化缓存 Resize 失败：%v", err)
	}
	if !uninit.Available() || uninit.SizeBytes() != MinCacheSizeBytes {
		t.Fatalf("Resize 初始化后状态异常：available=%v size=%d", uninit.Available(), uninit.SizeBytes())
	}
}

func TestCacheResizeWarmMigration(t *testing.T) {
	t.Run("保留剩余 TTL、永不过期项、16 字节摘要键并跳过已过期项", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			cache := NewCache(MinCacheSizeBytes)
			if err := cache.Set("expiring", []byte("alive"), 120); err != nil {
				t.Fatalf("写入 expiring 失败：%v", err)
			}
			if err := cache.Set("short", []byte("gone"), 10); err != nil {
				t.Fatalf("写入 short 失败：%v", err)
			}
			if err := cache.Set("forever", []byte("stay"), 0); err != nil {
				t.Fatalf("写入 forever 失败：%v", err)
			}

			// 验证底层键采用 16 字节原始 MD5 摘要。
			expectedDigest := md5.Sum([]byte("expiring"))
			foundDigest := false
			for it := cache.state.Load().instance.NewIterator(); ; {
				entry := it.Next()
				if entry == nil {
					break
				}
				if len(entry.Key) != md5.Size {
					t.Fatalf("缓存键长度 = %d，期望 16 字节 MD5 摘要", len(entry.Key))
				}
				if bytes.Equal(entry.Key, expectedDigest[:]) {
					foundDigest = true
				}
			}
			if !foundDigest {
				t.Fatal("底层缓存中未找到 expiring 的 16 字节 MD5 摘要键")
			}

			time.Sleep(20 * time.Second)
			if err := cache.Resize(12 * 1024 * 1024); err != nil {
				t.Fatalf("Resize 扩容失败：%v", err)
			}
			if cache.SizeBytes() != 12*1024*1024 {
				t.Fatalf("Resize 后 SizeBytes() = %d，期望 %d", cache.SizeBytes(), 12*1024*1024)
			}

			if got := string(cache.Get("expiring")); got != "alive" {
				t.Fatalf("热迁移未保留未过期条目：got=%q", got)
			}
			ttl, err := cache.TTL("expiring")
			if err != nil || ttl < 98 || ttl > 100 {
				t.Fatalf("热迁移后 expiring 剩余 TTL = %d（err=%v），期望在 [98, 100] 秒内", ttl, err)
			}

			if got := string(cache.Get("forever")); got != "stay" {
				t.Fatalf("热迁移未保留永不过期条目：got=%q", got)
			}
			if ttl, err := cache.TTL("forever"); err != nil || ttl != 0 {
				t.Fatalf("热迁移后永不过期条目 TTL = (%d, %v)，期望 (0, nil)", ttl, err)
			}

			if got := cache.Get("short"); got != nil {
				t.Fatalf("已过期条目不应被迁移：got=%q", got)
			}
			if _, err := cache.TTL("short"); !errors.Is(err, freecache.ErrNotFound) {
				t.Fatalf("已过期条目 TTL 错误 = %v，期望 freecache.ErrNotFound", err)
			}

			// 确认迁移后底层键未被重复哈希。
			foundDigest = false
			for it := cache.state.Load().instance.NewIterator(); ; {
				entry := it.Next()
				if entry == nil {
					break
				}
				if bytes.Equal(entry.Key, expectedDigest[:]) {
					foundDigest = true
				}
			}
			if !foundDigest {
				t.Fatal("热迁移后 expiring 的 16 字节 MD5 键发生变化（疑似重复哈希）")
			}

			// 推进时间确认 expiring 按剩余 TTL 过期，而 forever 仍保留。
			time.Sleep(105 * time.Second)
			if got := cache.Get("expiring"); got != nil {
				t.Fatalf("expiring 到期后仍可读取：%q", got)
			}
			if got := string(cache.Get("forever")); got != "stay" {
				t.Fatalf("forever 在时间推进后丢失：got=%q", got)
			}
		})
	})

	t.Run("迭代器返回临界过期条目时不写成永不过期", func(t *testing.T) {
		now := uint32(time.Now().Unix())
		// 构造落后墙钟 10 秒的底层缓存，写入 5 秒 TTL，使迭代器仍会返回该条目但相对当前墙钟已过期。
		lagging := freecache.NewCacheCustomTimer(MinCacheSizeBytes, fixedFreecacheTimer{now: now - 10})
		cache := NewCache(0)
		cache.SwapInstance(lagging, MinCacheSizeBytes)
		if err := cache.Set("boundary-expired", []byte("stale"), 5); err != nil {
			t.Fatalf("写入临界过期条目失败：%v", err)
		}
		if err := cache.Set("still-valid", []byte("fresh"), 600); err != nil {
			t.Fatalf("写入有效条目失败：%v", err)
		}

		if err := cache.Resize(12 * 1024 * 1024); err != nil {
			t.Fatalf("Resize 失败：%v", err)
		}
		if got := cache.Get("boundary-expired"); got != nil {
			t.Fatalf("相对墙钟已过期的条目不应被迁移为永不过期：got=%q", got)
		}
		if got := string(cache.Get("still-valid")); got != "fresh" {
			t.Fatalf("有效条目未被迁移：got=%q", got)
		}
	})

	t.Run("缩容遇到 ErrLargeEntry 优雅跳过且不失败", func(t *testing.T) {
		cache := NewCache(16 * 1024 * 1024)
		largeVal := bytes.Repeat([]byte("L"), 12*1024)
		if err := cache.Set("small", []byte("ok"), 300); err != nil {
			t.Fatalf("写入小条目失败：%v", err)
		}
		if err := cache.Set("large", largeVal, 300); err != nil {
			t.Fatalf("写入 12 KiB 条目到 16 MiB 缓存失败：%v", err)
		}

		if err := cache.Resize(MinCacheSizeBytes); err != nil {
			t.Fatalf("缩容遇到 ErrLargeEntry 不应返回错误：%v", err)
		}
		if cache.SizeBytes() != MinCacheSizeBytes {
			t.Fatalf("缩容后容量 = %d，期望 %d", cache.SizeBytes(), MinCacheSizeBytes)
		}
		if got := string(cache.Get("small")); got != "ok" {
			t.Fatalf("缩容后小条目丢失：got=%q", got)
		}
		if got := cache.Get("large"); got != nil {
			t.Fatalf("超过新容量单条上限的大条目应被跳过：len=%d", len(got))
		}
	})
}

func TestCacheConcurrentOperationsAndResize(t *testing.T) {
	cache := NewCache(MinCacheSizeBytes)
	const workers = 8
	const iterations = 200

	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range iterations {
				key := fmt.Sprintf("worker-%d-key-%d", w, i%16)
				_ = cache.Set(key, []byte("payload"), 60)
				_ = cache.Get(key)
				_, _ = cache.TTL(key)
				_ = cache.Available()
				if st := cache.loadState(); st == nil || st.instance == nil || st.size < MinCacheSizeBytes {
					t.Errorf("并发 Resize 期间观察到不一致的缓存状态：%#v", st)
				}
				_ = cache.SizeBytes()
				if i%5 == 0 {
					_ = cache.Delete(key)
				}
			}
		})
	}

	wg.Go(func() {
		sizes := []int{12 * 1024 * 1024, MinCacheSizeBytes, 10 * 1024 * 1024, MinCacheSizeBytes}
		for i := range 8 {
			size := sizes[i%len(sizes)]
			if err := cache.Resize(size); err != nil {
				t.Errorf("并发 Resize(%d) 失败：%v", size, err)
			}
		}
	})

	wg.Wait()
	if !cache.Available() {
		t.Fatal("并发操作结束后缓存应保持可用")
	}
}

func TestCacheConcurrentResizeAndClearNeverResurrectsEntries(t *testing.T) {
	sizes := []int{12 * 1024 * 1024, MinCacheSizeBytes, 10 * 1024 * 1024, 14 * 1024 * 1024}
	const entryCount = 400

	for round := range 6 {
		cache := NewCache(MinCacheSizeBytes)
		for i := range entryCount {
			if err := cache.Set(fmt.Sprintf("round-%d-key-%d", round, i), []byte("stale-value"), 300); err != nil {
				t.Fatalf("预置缓存条目失败：%v", err)
			}
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			if err := cache.Resize(sizes[round%len(sizes)]); err != nil {
				t.Errorf("并发 Resize 失败：%v", err)
			}
		})
		wg.Go(func() {
			<-start
			cache.Clear()
		})
		// 并发只读探测，确保在 -race 下无读写竞争。
		wg.Go(func() {
			<-start
			for i := range 50 {
				_ = cache.Get(fmt.Sprintf("round-%d-key-%d", round, i))
				_ = cache.SizeBytes()
			}
		})
		close(start)
		wg.Wait()

		for i := range entryCount {
			key := fmt.Sprintf("round-%d-key-%d", round, i)
			if got := cache.Get(key); got != nil {
				t.Fatalf("第 %d 轮并发 Resize+Clear 后条目 %s 被复活：%q", round, key, got)
			}
		}
	}
}
