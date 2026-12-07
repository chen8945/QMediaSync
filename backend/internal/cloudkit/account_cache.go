package cloudkit

import "sync"

// AccountCache 按账号 ID 线程安全地缓存客户端实例，避免各 SDK 重复维护全局 map 和锁。
// 零值可直接安全使用，也可通过 NewAccountCache 构造。
type AccountCache[C any] struct {
	mu      sync.RWMutex
	clients map[uint]C
}

// NewAccountCache 创建一个空的账号客户端缓存。
func NewAccountCache[C any]() *AccountCache[C] {
	return &AccountCache[C]{
		clients: make(map[uint]C),
	}
}

// Get 查询指定账号 ID 已缓存的客户端。
func (c *AccountCache[C]) Get(accountID uint) (C, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.clients == nil {
		var zero C
		return zero, false
	}
	client, ok := c.clients[accountID]
	return client, ok
}

// GetOrCreate 获取已有账号客户端；若不存在才调用 create 创建并写入缓存。
// 已存在时直接返回原实例，绝不用调用方快照覆盖现有凭据或运行态状态。
func (c *AccountCache[C]) GetOrCreate(accountID uint, create func() C) C {
	c.mu.RLock()
	if c.clients != nil {
		if existing, ok := c.clients[accountID]; ok {
			c.mu.RUnlock()
			return existing
		}
	}
	c.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.clients != nil {
		if existing, ok := c.clients[accountID]; ok {
			return existing
		}
	}
	if create == nil {
		var zero C
		return zero
	}
	if c.clients == nil {
		c.clients = make(map[uint]C)
	}
	client := create()
	c.clients[accountID] = client
	return client
}

// Set 直接写入或替换指定账号 ID 的客户端，返回被替换的旧实例及是否存在。
func (c *AccountCache[C]) Set(accountID uint, client C) (previous C, replaced bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.clients == nil {
		c.clients = make(map[uint]C)
	}
	previous, replaced = c.clients[accountID]
	c.clients[accountID] = client
	return previous, replaced
}

// Upsert 若账号客户端已存在则在写锁下调用 update 更新并返回原实例，否则调用 create 创建并写入缓存。
// 调用方在 update 回调内只应执行轻量状态同步，不得再重入同一 AccountCache。
func (c *AccountCache[C]) Upsert(accountID uint, update func(C), create func() C) C {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.clients != nil {
		if existing, ok := c.clients[accountID]; ok {
			if update != nil {
				update(existing)
			}
			return existing
		}
	}
	if create == nil {
		var zero C
		return zero
	}
	if c.clients == nil {
		c.clients = make(map[uint]C)
	}
	client := create()
	c.clients[accountID] = client
	return client
}

// Evict 从缓存移除指定账号 ID 的客户端并返回原实例，方便调用方在锁外释放连接资源。
func (c *AccountCache[C]) Evict(accountID uint) (C, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.clients == nil {
		var zero C
		return zero, false
	}
	existing, ok := c.clients[accountID]
	if !ok {
		var zero C
		return zero, false
	}
	delete(c.clients, accountID)
	return existing, true
}

// ForEach 对当前缓存条目快照逐一执行 fn；回调在锁外运行，可安全调用 Evict 或更新其他状态。
func (c *AccountCache[C]) ForEach(fn func(accountID uint, client C)) {
	if fn == nil {
		return
	}
	type cacheEntry struct {
		accountID uint
		client    C
	}
	c.mu.RLock()
	if len(c.clients) == 0 {
		c.mu.RUnlock()
		return
	}
	entries := make([]cacheEntry, 0, len(c.clients))
	for accountID, client := range c.clients {
		entries = append(entries, cacheEntry{accountID: accountID, client: client})
	}
	c.mu.RUnlock()

	for _, entry := range entries {
		fn(entry.accountID, entry.client)
	}
}

// Len 返回当前缓存中的客户端数量。
func (c *AccountCache[C]) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.clients)
}
