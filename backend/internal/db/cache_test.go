package db

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/coocood/freecache"

	"qmediasync/internal/helpers"
)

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
	nilCache.InitWithSize(DefaultCacheSizeBytes)
	nilCache.Clear()
	zeroCache.Clear()
	if prevInst, prevSize := nilCache.SwapInstance(nil, 0); prevInst != nil || prevSize != 0 {
		t.Fatalf("nil 缓存 SwapInstance() = (%v, %d)，期望 (nil, 0)", prevInst, prevSize)
	}
}

func TestCacheClearRemovesAllEntries(t *testing.T) {
	cache := NewCache(DefaultCacheSizeBytes)
	if err := cache.Set("k1", []byte("v1"), 60); err != nil {
		t.Fatalf("写入 k1 失败：%v", err)
	}
	if err := cache.Set("k2", []byte("v2"), 0); err != nil {
		t.Fatalf("写入 k2 失败：%v", err)
	}
	cache.Clear()
	if !cache.Available() || cache.SizeBytes() != DefaultCacheSizeBytes {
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

func TestCacheInitFixedDefaultAndNilLogger(t *testing.T) {
	prevInst, prevSize := Cache.SwapInstance(nil, 0)
	prevLogger := helpers.AppLogger
	t.Cleanup(func() {
		Cache.SwapInstance(prevInst, prevSize)
		helpers.AppLogger = prevLogger
	})

	// AppLogger 为 nil 时初始化不应 panic，且容量固定为 20 MiB。
	helpers.AppLogger = nil
	InitCache()
	if !Cache.Available() || Cache.SizeBytes() != DefaultCacheSizeBytes {
		t.Fatalf("InitCache() 状态异常：available=%v size=%d", Cache.Available(), Cache.SizeBytes())
	}
}

func TestCacheConcurrentOperationsAndClear(t *testing.T) {
	cache := NewCache(DefaultCacheSizeBytes)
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
				if st := cache.loadState(); st == nil || st.instance == nil || st.size != DefaultCacheSizeBytes {
					t.Errorf("并发访问期间观察到不一致的缓存状态：%#v", st)
				}
				_ = cache.SizeBytes()
				if i%5 == 0 {
					_ = cache.Delete(key)
				}
			}
		})
	}

	wg.Go(func() {
		for range 8 {
			cache.Clear()
		}
	})

	wg.Wait()
	if !cache.Available() {
		t.Fatal("并发操作结束后缓存应保持可用")
	}
}
