package cache

import (
	"bytes"
	"container/list"
	"net/http"
	"sync"

	"qmediasync/internal/proxy/emby302/util/jsons"

	"github.com/gin-gonic/gin"
)

// respCacheWriter 自定义的请求响应器
type respCacheWriter struct {
	gin.ResponseWriter               // Gin 原始响应器
	body               *bytes.Buffer // Gin 回写响应时同步缓存
	stripOnly          bool          // 仅剥离内部缓存控制头, 不缓冲响应体
	meta               respHeader    // 首次写响应前捕获的内部缓存控制头
	metaCaptured       bool
}

func stripInternalCacheHeaders(header http.Header) (expired, space, spaceKey string, hadAny bool) {
	if header == nil {
		return "", "", "", false
	}
	expired = header.Get(HeaderKeyExpired)
	space = header.Get(HeaderKeySpace)
	spaceKey = header.Get(HeaderKeySpaceKey)
	if expired != "" || space != "" || spaceKey != "" {
		hadAny = true
		header.Del(HeaderKeyExpired)
		header.Del(HeaderKeySpace)
		header.Del(HeaderKeySpaceKey)
	}
	return expired, space, spaceKey, hadAny
}

func (rcw *respCacheWriter) captureAndStripInternalHeaders() {
	expired, space, spaceKey, hadAny := stripInternalCacheHeaders(rcw.Header())
	if rcw.stripOnly || !hadAny {
		return
	}
	if !rcw.metaCaptured {
		rcw.meta = respHeader{
			expired:  expired,
			space:    space,
			spaceKey: spaceKey,
		}
		rcw.metaCaptured = true
		return
	}
	// 流复制失败等场景可能在 WriteHeaderNow 后追加写入 HeaderKeyExpired="-1"
	if expired != "" {
		rcw.meta.expired = expired
	}
	if space != "" {
		rcw.meta.space = space
	}
	if spaceKey != "" {
		rcw.meta.spaceKey = spaceKey
	}
}

func (rcw *respCacheWriter) WriteHeader(code int) {
	rcw.captureAndStripInternalHeaders()
	rcw.ResponseWriter.WriteHeader(code)
}

func (rcw *respCacheWriter) WriteHeaderNow() {
	rcw.captureAndStripInternalHeaders()
	rcw.ResponseWriter.WriteHeaderNow()
}

func (rcw *respCacheWriter) Write(b []byte) (int, error) {
	rcw.captureAndStripInternalHeaders()
	if !rcw.stripOnly && rcw.body != nil && rcw.meta.expired != "-1" {
		rcw.body.Write(b)
	}
	return rcw.ResponseWriter.Write(b)
}

func (rcw *respCacheWriter) WriteString(s string) (int, error) {
	rcw.captureAndStripInternalHeaders()
	if !rcw.stripOnly && rcw.body != nil && rcw.meta.expired != "-1" {
		rcw.body.WriteString(s)
	}
	return rcw.ResponseWriter.WriteString(s)
}

func (rcw *respCacheWriter) Flush() {
	rcw.captureAndStripInternalHeaders()
	rcw.ResponseWriter.Flush()
}

// respCache 存放请求的响应信息
type respCache struct {
	scope   *Scope
	element *list.Element
	size    int64

	// code 响应码
	code int

	// body 响应体
	body []byte

	// cacheKey 缓存 key
	cacheKey string

	// expired 缓存过期时间戳 UnixMilli
	expired int64

	// header 响应头信息
	header respHeader

	// mu 读写互斥控制
	mu sync.RWMutex
}

// respHeader 记录特定请求的缓存参数
type respHeader struct {
	expired  string      // 过期时间
	space    string      // 缓存空间名称
	spaceKey string      // 缓存空间 key
	header   http.Header // 原始请求的克隆请求头
}

// Code 响应码
func (c *respCache) Code() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.code
}

// Body 克隆一个响应体, 转换为缓冲区
func (c *respCache) Body() *bytes.Buffer {
	return bytes.NewBuffer(c.BodyBytes())
}

// BodyBytes 克隆一个响应体
func (c *respCache) BodyBytes() []byte {
	c.mu.RLock()
	body := c.body
	c.mu.RUnlock()
	return append([]byte(nil), body...)
}

// JsonBody 将响应体转换成 JSON 返回
func (c *respCache) JsonBody() (*jsons.Item, error) {
	c.mu.RLock()
	body := c.body
	c.mu.RUnlock()
	return jsons.New(string(body))
}

// Header 获取响应头属性
func (c *respCache) Header(key string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.header.header.Get(key)
}

// Headers 获取克隆响应头
func (c *respCache) Headers() http.Header {
	c.mu.RLock()
	header := c.header.header
	c.mu.RUnlock()
	return header.Clone()
}

// Space 获取缓存空间名称
func (c *respCache) Space() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.header.space
}

// SpaceKey 获取缓存空间 key
func (c *respCache) SpaceKey() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.header.spaceKey
}

// Update 更新缓存
//
// code 传递零值时, 会自动忽略更新
//
// body 传递 nil 时, 会自动忽略更新,
// 传递空切片时, 会认为是一个空响应体进行更新
//
// header 传递 nil 时, 会自动忽略更新,
// 不为 nil 时, 缓存的响应头会被清空, 并设置为新值
func (c *respCache) Update(code int, body []byte, header http.Header) {
	if code == 0 && body == nil && header == nil {
		return
	}
	if body != nil {
		body = append([]byte(nil), body...)
	}
	if header != nil {
		header = header.Clone()
	}
	store := c.scope.store
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.closed || c.scope.closed {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if code != 0 {
		c.code = code
	}
	if body != nil {
		if c.element != nil {
			store.size += int64(len(body)) - c.size
		}
		c.body, c.size = body, int64(len(body))
	}
	if header != nil {
		c.header.header = header
	}
	if c.size > MaxCacheSize {
		store.removeLocked(c)
		return
	}
	store.trimLocked()
}
