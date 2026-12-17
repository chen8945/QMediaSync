package db

import (
	"crypto/md5"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/coocood/freecache"

	"qmediasync/internal/helpers"
)

const (
	// DefaultCacheSizeBytes 表示内置固定内存缓存大小（20 MiB）。
	DefaultCacheSizeBytes = 20 * 1024 * 1024
	// DefaultExpire 表示未指定过期时间时的默认缓存有效期（秒）。
	DefaultExpire = 300
)

var (
	// ErrCacheUnavailable 表示内存缓存尚未初始化。
	ErrCacheUnavailable = errors.New("缓存未初始化")
)

type cacheState struct {
	instance *freecache.Cache
	size     int
}

// CacheGlobal 封装进程内固定容量内存缓存实例，读写路径无锁。
// 该结构包含 sync.Mutex 和原子字段，不得按值复制。
type CacheGlobal struct {
	state atomic.Pointer[cacheState]
	mu    sync.Mutex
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

// InitCache 按固定内置容量（20 MiB）初始化全局内存缓存。
func InitCache() {
	if Cache == nil {
		Cache = NewCache(0)
	}
	Cache.InitWithSize(DefaultCacheSizeBytes)
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("成功初始化内存缓存组件，容量：%s", helpers.FormatBytes(DefaultCacheSizeBytes))
	}
}

// InitWithSize 在锁保护下使用新容量重新初始化底层缓存实例。
func (c *CacheGlobal) InitWithSize(sizeBytes int) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if sizeBytes <= 0 {
		c.state.Store(nil)
		return
	}
	c.state.Store(&cacheState{
		instance: freecache.NewCache(sizeBytes),
		size:     sizeBytes,
	})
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
func (c *CacheGlobal) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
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
	c.mu.Lock()
	defer c.mu.Unlock()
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
