package db

import (
	"crypto/md5"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coocood/freecache"

	"qmediasync/internal/helpers"
)

const (
	// DefaultCacheSizeBytes 表示内存缓存默认大小（20 MiB）。
	DefaultCacheSizeBytes = 20 * 1024 * 1024
	// MinCacheSizeBytes 表示内存缓存允许的最小容量（8 MiB）。
	MinCacheSizeBytes = 8 * 1024 * 1024
	// MaxCacheSizeBytes 表示内存缓存允许的最大容量（512 MiB）。
	MaxCacheSizeBytes = 512 * 1024 * 1024
	// DefaultExpire 表示未指定过期时间时的默认缓存有效期（秒）。
	DefaultExpire = 300
)

var (
	// ErrCacheUnavailable 表示内存缓存尚未初始化。
	ErrCacheUnavailable = errors.New("缓存未初始化")
	// ErrInvalidCacheSize 表示内存缓存容量超出允许范围。
	ErrInvalidCacheSize = errors.New("内存缓存大小必须在 8 MiB 到 512 MiB 之间")
)

type cacheState struct {
	instance *freecache.Cache
	size     int
}

// CacheGlobal 封装进程内内存缓存实例，读写路径无锁，支持运行时热调整容量。
// 该结构包含 sync.Mutex 和原子字段，不得按值复制。
type CacheGlobal struct {
	state    atomic.Pointer[cacheState]
	resizeMu sync.Mutex
}

// Cache 为全局内存缓存实例，初始化前处于不可用状态。
var Cache = NewCache(0)

// NewCache 创建指定字节容量的内存缓存；sizeBytes <= 0 时返回未初始化的不可用实例。
func NewCache(sizeBytes int) *CacheGlobal {
	c := &CacheGlobal{}
	if sizeBytes > 0 {
		c.state.Store(&cacheState{
			instance: freecache.NewCache(sizeBytes),
			size:     sizeBytes,
		})
	}
	return c
}

// ClampCacheSizeBytes 将配置的缓存容量裁剪到允许范围；<= 0 时回落到默认值 20 MiB。
func ClampCacheSizeBytes(sizeBytes int) (clamped int, adjusted bool) {
	if sizeBytes <= 0 {
		return DefaultCacheSizeBytes, true
	}
	if sizeBytes < MinCacheSizeBytes {
		return MinCacheSizeBytes, true
	}
	if sizeBytes > MaxCacheSizeBytes {
		return MaxCacheSizeBytes, true
	}
	return sizeBytes, false
}

// ValidateCacheSizeBytes 严格校验缓存容量是否位于 [MinCacheSizeBytes, MaxCacheSizeBytes]。
func ValidateCacheSizeBytes(sizeBytes int) error {
	if sizeBytes < MinCacheSizeBytes || sizeBytes > MaxCacheSizeBytes {
		return ErrInvalidCacheSize
	}
	return nil
}

// InitCache 按全局配置初始化内存缓存，超出范围时自动裁剪并记录警告日志。
func InitCache() {
	InitCacheWithSize(helpers.GlobalConfig.CacheSize)
}

// InitCacheWithSize 按指定字节数初始化或重置全局内存缓存，超出范围时自动裁剪并记录警告日志。
func InitCacheWithSize(sizeBytes int) {
	clamped, adjusted := ClampCacheSizeBytes(sizeBytes)
	if adjusted && helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("内存缓存大小配置 %d 字节超出允许范围，已调整为 %d 字节", sizeBytes, clamped)
	}
	if Cache == nil {
		Cache = NewCache(0)
	}
	Cache.InitWithSize(clamped)
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("成功初始化内存缓存组件，容量：%d 字节", clamped)
	}
}

// InitWithSize 在锁保护下使用新容量重新初始化底层缓存实例。
func (c *CacheGlobal) InitWithSize(sizeBytes int) {
	if c == nil {
		return
	}
	c.resizeMu.Lock()
	defer c.resizeMu.Unlock()
	if sizeBytes <= 0 {
		c.state.Store(nil)
		return
	}
	c.state.Store(&cacheState{
		instance: freecache.NewCache(sizeBytes),
		size:     sizeBytes,
	})
}

// Resize 校验新容量后创建新缓存并热迁移未过期条目，随后原子切换底层实例。
func (c *CacheGlobal) Resize(sizeBytes int) error {
	if c == nil {
		return ErrCacheUnavailable
	}
	if err := ValidateCacheSizeBytes(sizeBytes); err != nil {
		return err
	}
	c.resizeMu.Lock()
	defer c.resizeMu.Unlock()

	oldState := c.state.Load()
	var old *freecache.Cache
	if oldState != nil && oldState.instance != nil {
		if oldState.size == sizeBytes {
			return nil
		}
		old = oldState.instance
	}

	newCache := freecache.NewCache(sizeBytes)
	if old != nil {
		it := old.NewIterator()
		for entry := it.Next(); entry != nil; entry = it.Next() {
			ttl := 0
			if entry.ExpireAt != 0 {
				now := time.Now().Unix()
				remaining := int64(entry.ExpireAt) - now
				if remaining <= 0 {
					continue
				}
				if remaining > math.MaxInt {
					remaining = math.MaxInt
				}
				ttl = int(remaining)
			}
			// entry.Key 已是 16 字节 MD5 摘要，直接写入新缓存，不得重复哈希。
			if err := newCache.Set(entry.Key, entry.Value, ttl); err != nil && !errors.Is(err, freecache.ErrLargeEntry) {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Warnf("内存缓存热迁移条目失败，已跳过：%v", err)
				}
			}
		}
	}

	c.state.Store(&cacheState{
		instance: newCache,
		size:     sizeBytes,
	})
	return nil
}

func (c *CacheGlobal) loadState() *cacheState {
	if c == nil {
		return nil
	}
	return c.state.Load()
}

func cacheDigest(key string) []byte {
	sum := md5.Sum([]byte(key))
	return sum[:]
}

// Available 返回当前内存缓存是否已初始化并可用。
func (c *CacheGlobal) Available() bool {
	state := c.loadState()
	return state != nil && state.instance != nil
}

// SizeBytes 返回当前生效的内存缓存字节容量；不可用时返回 0。
func (c *CacheGlobal) SizeBytes() int {
	state := c.loadState()
	if state == nil || state.instance == nil {
		return 0
	}
	return state.size
}

// Set 写入内存缓存；expire 为 -1 时使用默认有效期，为 0 时不过期。
func (c *CacheGlobal) Set(key string, value []byte, expire int) error {
	state := c.loadState()
	if state == nil || state.instance == nil {
		return ErrCacheUnavailable
	}
	if expire == -1 {
		expire = DefaultExpire
	}
	return state.instance.Set(cacheDigest(key), value, expire)
}

// Get 读取内存缓存；缓存不可用或键不存在时返回 nil。
func (c *CacheGlobal) Get(key string) []byte {
	state := c.loadState()
	if state == nil || state.instance == nil {
		return nil
	}
	value, err := state.instance.Get(cacheDigest(key))
	if err != nil {
		return nil
	}
	return value
}

// Delete 删除指定缓存键，返回是否实际删除了条目。
func (c *CacheGlobal) Delete(key string) bool {
	state := c.loadState()
	if state == nil || state.instance == nil {
		return false
	}
	return state.instance.Del(cacheDigest(key))
}

// Clear 清空内存缓存中的全部条目；缓存未初始化或接收者为 nil 时安全忽略。
// 与 Resize 共用 resizeMu，防止并发热迁移把已清空的旧条目写回新缓存实例。
func (c *CacheGlobal) Clear() {
	if c == nil {
		return
	}
	c.resizeMu.Lock()
	defer c.resizeMu.Unlock()
	state := c.state.Load()
	if state == nil || state.instance == nil {
		return
	}
	state.instance.Clear()
}

// TTL 返回指定缓存键剩余有效期（秒）；缓存不可用时返回 ErrCacheUnavailable。
func (c *CacheGlobal) TTL(key string) (uint32, error) {
	state := c.loadState()
	if state == nil || state.instance == nil {
		return 0, ErrCacheUnavailable
	}
	return state.instance.TTL(cacheDigest(key))
}

// SwapInstance 原子替换底层缓存实例与记录容量并返回旧值，供测试安全切换和恢复状态。
func (c *CacheGlobal) SwapInstance(next *freecache.Cache, sizeBytes int) (*freecache.Cache, int) {
	if c == nil {
		return nil, 0
	}
	c.resizeMu.Lock()
	defer c.resizeMu.Unlock()
	var nextState *cacheState
	if next != nil {
		if sizeBytes < 0 {
			sizeBytes = 0
		}
		nextState = &cacheState{
			instance: next,
			size:     sizeBytes,
		}
	}
	prev := c.state.Swap(nextState)
	if prev == nil {
		return nil, 0
	}
	return prev.instance, prev.size
}
