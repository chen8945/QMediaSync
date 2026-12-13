package cache

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/proxy/emby302/constant"
	"qmediasync/internal/proxy/emby302/util/encrypts"
	"qmediasync/internal/proxy/emby302/util/https"
	"qmediasync/internal/proxy/emby302/util/logs"

	"github.com/gin-gonic/gin"
)

const maxCacheKeyBodyBytes = 8 << 20 // 8 MiB

var errCacheBodyTooLarge = errors.New("请求体超过缓存大小限制")

// CacheKeyIgnoreParams 忽略的请求头或参数
//
// 如果请求地址包含列表中的请求头或参数, 则不参与 cache key 运算。
var CacheKeyIgnoreParams = map[string]struct{}{
	// Fileball
	"StartTimeTicks": {}, "X-Playback-Session-Id": {},

	// Emby
	"PlaySessionId": {},

	// Common
	"Range": {}, "Host": {}, "Referrer": {}, "Connection": {},
	"Accept": {}, "Accept-Encoding": {}, "Accept-Language": {}, "Cache-Control": {},
	"Upgrade-Insecure-Requests": {}, "Referer": {}, "Origin": {},
	"Cookie": {},

	// QMS Auth & Maintenance
	"X-API-Key": {}, "X-CSRF-Token": {}, "X-Restore-Receipt": {},

	// StreamMusic
	"X-Streammusic-Audioid": {}, "X-Streammusic-Savepath": {},

	// IP
	"X-Forwarded-For": {}, "X-Real-IP": {}, "X-Real-Ip": {}, "Forwarded": {}, "Client-IP": {},
	"True-Client-IP": {}, "CF-Connecting-IP": {}, "X-Cluster-Client-IP": {},
	"Fastly-Client-IP": {}, "X-Client-IP": {}, "X-ProxyUser-IP": {},
	"Via": {}, "Forwarded-For": {}, "X-From-Cdn": {},
}

func isIgnoredCacheKeyParam(key string) bool {
	if _, ok := CacheKeyIgnoreParams[key]; ok {
		return true
	}
	for ignored := range CacheKeyIgnoreParams {
		if strings.EqualFold(key, ignored) {
			return true
		}
	}
	return false
}

type restoredBody struct {
	io.Reader
	io.Closer
}

func restoreRequestBody(orig io.ReadCloser, readPrefix []byte) io.ReadCloser {
	if len(readPrefix) == 0 {
		return orig
	}
	return restoredBody{
		Reader: io.MultiReader(bytes.NewReader(readPrefix), orig),
		Closer: orig,
	}
}

// CacheableRouteMarker 缓存白名单
// 只有匹配上正则表达式的路由才会被缓存
func CacheableRouteMarker() gin.HandlerFunc {
	cacheablePatterns := []*regexp.Regexp{
		regexp.MustCompile(constant.Reg_PlaybackInfo),
		regexp.MustCompile(constant.Reg_VideoSubtitles),
		regexp.MustCompile(constant.Reg_ResourceStream),
		regexp.MustCompile(constant.Reg_ItemDownload),
		regexp.MustCompile(constant.Reg_UserItemsRandomWithLimit),
	}

	return func(c *gin.Context) {
		for _, pattern := range cacheablePatterns {
			if pattern.MatchString(c.Request.RequestURI) {
				return
			}
		}
		c.Header(HeaderKeyExpired, "-1")
	}
}

// StripInternalHeaders 兜底剥离所有内部缓存控制头，避免缓存禁用或前置中间件早退时泄露给客户端。
func StripInternalHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		stripWriter := &respCacheWriter{ResponseWriter: c.Writer, stripOnly: true}
		c.Writer = stripWriter
		c.Next()
		stripWriter.captureAndStripInternalHeaders()
	}
}

// RequestCacher 请求缓存中间件
func (scope *Scope) RequestCacher() gin.HandlerFunc {
	streamRoute := regexp.MustCompile(constant.Reg_ResourceStream + "$")
	subtitleRoute := regexp.MustCompile(constant.Reg_VideoSubtitles)
	return func(c *gin.Context) {
		// 1 判断请求是否需要缓存
		if c.Writer.Header().Get(HeaderKeyExpired) == "-1" {
			stripWriter := &respCacheWriter{ResponseWriter: c.Writer, stripOnly: true}
			c.Writer = stripWriter
			c.Next()
			stripWriter.captureAndStripInternalHeaders()
			return
		}

		// 2 计算 cache key
		cacheKey, err := calcCacheKey(c)
		if err != nil {
			if errors.Is(err, errCacheBodyTooLarge) {
				logs.Debug("请求体超过缓存大小限制, 跳过缓存")
			} else {
				logs.Warn("计算 cache key 失败: %v, 跳过缓存", err)
			}
			stripWriter := &respCacheWriter{ResponseWriter: c.Writer, stripOnly: true}
			c.Writer = stripWriter
			c.Next()
			stripWriter.captureAndStripInternalHeaders()
			return
		}

		// 3 尝试获取缓存
		if rc, ok := scope.getCache(cacheKey); ok {
			rc.mu.RLock()
			code := rc.code
			header, body := rc.header.header, rc.body
			rc.mu.RUnlock()
			header = header.Clone()
			stripInternalCacheHeaders(header)
			stripInternalCacheHeaders(c.Writer.Header())
			body = append([]byte(nil), body...)
			if https.IsRedirectCode(code) {
				if c.Request.Context().Err() == nil && streamRoute.MatchString(c.Request.URL.Path) &&
					!subtitleRoute.MatchString(c.Request.URL.Path) && header.Get("Location") != "" {
					helpers.LogPlaybackCacheHit("Emby", "播放跳转", header.Get("Location"), c.Request.UserAgent())
				}
				// 适配重定向请求
				c.Redirect(code, header.Get("Location"))
			} else {
				c.Status(code)
				https.CloneHeader(c.Writer, header)
				c.Writer.Write(body)
			}
			c.Abort()
			return
		}

		// 4 使用自定义的响应器
		customWriter := &respCacheWriter{body: &bytes.Buffer{}, ResponseWriter: c.Writer}
		c.Writer = customWriter

		// 5 执行请求处理器
		c.Next()
		customWriter.captureAndStripInternalHeaders()

		// 6 不缓存错误、已取消或明确禁用缓存的响应
		if c.Request.Context().Err() != nil || https.IsErrorStatus(c.Writer.Status()) ||
			customWriter.meta.expired == "-1" {
			return
		}

		// 7 刷新缓存
		clonedHeader := c.Writer.Header().Clone()
		if customWriter.meta.expired != "" {
			clonedHeader.Set(HeaderKeyExpired, customWriter.meta.expired)
		}
		if customWriter.meta.space != "" {
			clonedHeader.Set(HeaderKeySpace, customWriter.meta.space)
		}
		if customWriter.meta.spaceKey != "" {
			clonedHeader.Set(HeaderKeySpaceKey, customWriter.meta.spaceKey)
		}
		respHeader := respHeader{
			expired:  customWriter.meta.expired,
			space:    customWriter.meta.space,
			spaceKey: customWriter.meta.spaceKey,
			header:   clonedHeader,
		}
		if respHeader.header.Get("Content-Length") != "" {
			respHeader.header.Set("Content-Length", strconv.Itoa(customWriter.body.Len()))
		}

		// 响应快照同步入队，后台维护不再访问会被 Gin 复用的 Context。
		scope.putCache(cacheKey, c.Writer.Status(), append([]byte(nil), customWriter.body.Bytes()...), respHeader)
	}
}

// Duration 将标准时间转换成适用于缓存时间的字符串
func Duration(d time.Duration) string {
	expired := d.Milliseconds() + time.Now().UnixMilli()
	return fmt.Sprintf("%v", expired)
}

// calcCacheKey 计算缓存 key
//
// 请求方法、URL、请求体及请求头使用长度前缀编码后进行 MD5 哈希。
// 仅排序参数名和请求头名称，保留字段值及多值顺序，不修改转发请求。
func calcCacheKey(c *gin.Context) (string, error) {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return "", errors.New("请求对象为空")
	}
	u := *c.Request.URL
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", fmt.Errorf("解析请求参数失败: %w", err)
	}
	for key := range q {
		if isIgnoredCacheKeyParam(key) {
			q.Del(key)
		}
	}
	u.RawQuery = q.Encode()

	body := ""
	if c.Request.Body != nil {
		origBody := c.Request.Body
		bodyBytes, err := io.ReadAll(io.LimitReader(origBody, maxCacheKeyBodyBytes+1))
		if err != nil {
			c.Request.Body = restoreRequestBody(origBody, bodyBytes)
			return "", fmt.Errorf("读取请求体失败: %v", err)
		}
		if len(bodyBytes) > maxCacheKeyBodyBytes {
			c.Request.Body = restoreRequestBody(origBody, bodyBytes)
			return "", errCacheBodyTooLarge
		}
		_ = origBody.Close()
		body = string(bodyBytes)
		c.Request.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))
	}
	identity := strings.Builder{}
	writeField := func(value string) {
		fmt.Fprintf(&identity, "%d:", len(value))
		identity.WriteString(value)
	}
	writeField(c.Request.Method)
	writeField(u.String())
	writeField(body)

	headerKeys := make([]string, 0, len(c.Request.Header))
	for key := range c.Request.Header {
		if !isIgnoredCacheKeyParam(key) {
			headerKeys = append(headerKeys, key)
		}
	}
	sort.Strings(headerKeys)
	fmt.Fprintf(&identity, "%d:", len(headerKeys))
	for _, key := range headerKeys {
		values := c.Request.Header[key]
		writeField(key)
		fmt.Fprintf(&identity, "%d:", len(values))
		for _, value := range values {
			writeField(value)
		}
	}

	return encrypts.Md5Hash(identity.String()), nil
}
