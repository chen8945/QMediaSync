package playback

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

const defaultProxyTicketCapacity = 4096

// ProxyTicketEntry 保存经短时效不透明票据封装的网盘代理目标，避免在跳转 URL 中暴露敏感凭据。
type ProxyTicketEntry struct {
	Target    string
	BaiduPan  bool
	ExpiresAt time.Time
}

// ProxyTicketStore 管理有界容量、带 TTL 淘汰的 /proxy-115 代理票据。
type ProxyTicketStore struct {
	mu       sync.Mutex
	capacity int
	entries  map[string]ProxyTicketEntry
	now      func() time.Time
}

// DefaultProxyTickets 是进程内共享的 /proxy-115 代理票据仓库。
var DefaultProxyTickets = NewProxyTicketStore(defaultProxyTicketCapacity)

// NewProxyTicketStore 创建有界代理票据仓库。
func NewProxyTicketStore(capacity int) *ProxyTicketStore {
	if capacity <= 0 {
		capacity = defaultProxyTicketCapacity
	}
	return &ProxyTicketStore{
		capacity: capacity,
		entries:  make(map[string]ProxyTicketEntry),
		now:      time.Now,
	}
}

func (s *ProxyTicketStore) timeNow() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now()
}

// Issue 为目标下载地址签发 64 位十六进制短时效代理票据。
func (s *ProxyTicketStore) Issue(target string, baidupan bool, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	ticket := hex.EncodeToString(raw)
	now := s.timeNow()
	expiresAt := now.Add(ttl)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[string]ProxyTicketEntry)
	}
	capacity := s.capacity
	if capacity <= 0 {
		capacity = defaultProxyTicketCapacity
	}
	if len(s.entries) >= capacity {
		for k, v := range s.entries {
			if now.After(v.ExpiresAt) {
				delete(s.entries, k)
			}
		}
		for len(s.entries) >= capacity {
			var oldestKey string
			var oldestExp time.Time
			for k, v := range s.entries {
				if oldestKey == "" || v.ExpiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = v.ExpiresAt
				}
			}
			if oldestKey == "" {
				break
			}
			delete(s.entries, oldestKey)
		}
	}
	s.entries[ticket] = ProxyTicketEntry{
		Target:    target,
		BaiduPan:  baidupan,
		ExpiresAt: expiresAt,
	}
	return ticket, nil
}

// Resolve 解析并验证代理票据，过期条目自动清理。
func (s *ProxyTicketStore) Resolve(ticket string) (ProxyTicketEntry, bool) {
	if s == nil || ticket == "" {
		return ProxyTicketEntry{}, false
	}
	now := s.timeNow()
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[ticket]
	if !ok {
		return ProxyTicketEntry{}, false
	}
	if now.After(entry.ExpiresAt) {
		delete(s.entries, ticket)
		return ProxyTicketEntry{}, false
	}
	return entry, true
}

// Len 返回当前保存的代理票据数量。
func (s *ProxyTicketStore) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

// Clear 清空全部代理票据。
func (s *ProxyTicketStore) Clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	clear(s.entries)
	s.mu.Unlock()
}
