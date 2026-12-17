package emby

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/emby302/constant"
	"qmediasync/internal/proxy/emby302/util/https"
	"qmediasync/internal/proxy/emby302/util/logs"

	"github.com/gin-gonic/gin"
)

const (
	maxRemoteCustomAssetBytes     int64 = 5 << 20 // 5 MiB
	remoteCustomAssetFetchTimeout       = 15 * time.Second
)

// CustomAssetsStore 以不可变快照管理 Emby 302 自定义脚本与样式，支持热更新且不读写磁盘。
type CustomAssetsStore struct {
	ctx          context.Context
	fetchTimeout time.Duration
	snapshot     atomic.Pointer[customAssetsSnapshot]
}

type customAssetsSnapshot struct {
	js  customAssetBucket
	css customAssetBucket
}

type customAssetBucket struct {
	items []models.CustomAssetItem

	mu     sync.Mutex
	loaded bool
	cached []string
	flight *customAssetFlight
}

type customAssetFlight struct {
	done      chan struct{}
	result    []string
	retryable bool
}

// NewCustomAssetsStore 创建绑定模块取消边界的自定义资源存储。
func NewCustomAssetsStore(ctx context.Context, items []models.CustomAssetItem) *CustomAssetsStore {
	if ctx == nil {
		ctx = context.Background()
	}
	store := &CustomAssetsStore{
		ctx:          ctx,
		fetchTimeout: remoteCustomAssetFetchTimeout,
	}
	store.Update(items)
	return store
}

func (s *CustomAssetsStore) remoteFetchTimeout() time.Duration {
	if s != nil && s.fetchTimeout > 0 {
		return s.fetchTimeout
	}
	return remoteCustomAssetFetchTimeout
}

// Update 原子发布新的自定义资源快照；禁用项会被过滤，旧快照远程缓存随之失效。
func (s *CustomAssetsStore) Update(items []models.CustomAssetItem) {
	if s == nil {
		return
	}
	snap := &customAssetsSnapshot{}
	for _, item := range items {
		if !item.Enabled {
			continue
		}
		item.Kind = strings.TrimSpace(item.Kind)
		item.AssetType = strings.TrimSpace(item.AssetType)
		if item.Kind != models.CustomAssetKindInline && item.Kind != models.CustomAssetKindURL {
			continue
		}
		if item.Kind == models.CustomAssetKindURL {
			item.Content = strings.TrimSpace(item.Content)
		}
		if strings.TrimSpace(item.Content) == "" {
			continue
		}
		switch item.AssetType {
		case models.CustomAssetTypeJS:
			snap.js.items = append(snap.js.items, item)
		case models.CustomAssetTypeCSS:
			snap.css.items = append(snap.css.items, item)
		}
	}
	s.snapshot.Store(snap)
}

// HasEnabled 返回当前快照是否包含已启用的自定义 JS / CSS 资源。
func (s *CustomAssetsStore) HasEnabled() (hasJS, hasCSS bool) {
	if s == nil {
		return false, false
	}
	snap := s.snapshot.Load()
	if snap == nil {
		return false, false
	}
	return len(snap.js.items) > 0, len(snap.css.items) > 0
}

// ResolveJS 解析并独立缓存当前快照下的已启用自定义 JS 内容。
func (s *CustomAssetsStore) ResolveJS(reqCtx context.Context, client *http.Client) []string {
	if s == nil {
		return nil
	}
	snap := s.snapshot.Load()
	if snap == nil {
		return nil
	}
	return s.resolveBucket(reqCtx, client, &snap.js)
}

// ResolveCSS 解析并独立缓存当前快照下的已启用自定义 CSS 内容。
func (s *CustomAssetsStore) ResolveCSS(reqCtx context.Context, client *http.Client) []string {
	if s == nil {
		return nil
	}
	snap := s.snapshot.Load()
	if snap == nil {
		return nil
	}
	return s.resolveBucket(reqCtx, client, &snap.css)
}

// Resolve 解析当前快照下的全部已启用 JS 与 CSS 内容；JS 与 CSS 各自独立缓存，互不影响。
func (s *CustomAssetsStore) Resolve(reqCtx context.Context, client *http.Client) ([]string, []string) {
	if s == nil {
		return nil, nil
	}
	snap := s.snapshot.Load()
	if snap == nil {
		return nil, nil
	}
	hasJS := len(snap.js.items) > 0
	hasCSS := len(snap.css.items) > 0
	if !hasJS && !hasCSS {
		return nil, nil
	}
	if hasJS && !hasCSS {
		return s.resolveBucket(reqCtx, client, &snap.js), nil
	}
	if !hasJS && hasCSS {
		return nil, s.resolveBucket(reqCtx, client, &snap.css)
	}

	var (
		jsList  []string
		cssList []string
		wg      sync.WaitGroup
	)
	wg.Go(func() {
		jsList = s.resolveBucket(reqCtx, client, &snap.js)
	})
	wg.Go(func() {
		cssList = s.resolveBucket(reqCtx, client, &snap.css)
	})
	wg.Wait()
	return jsList, cssList
}

func (s *CustomAssetsStore) resolveBucket(reqCtx context.Context, client *http.Client, bucket *customAssetBucket) []string {
	if bucket == nil || len(bucket.items) == 0 {
		return nil
	}
	if reqCtx == nil {
		reqCtx = context.Background()
	}

	var storeDone <-chan struct{}
	if s.ctx != nil {
		storeDone = s.ctx.Done()
	}

	for {
		bucket.mu.Lock()
		if bucket.loaded {
			cached := bucket.cached
			bucket.mu.Unlock()
			return cached
		}
		if bucket.flight != nil {
			flight := bucket.flight
			bucket.mu.Unlock()
			select {
			case <-flight.done:
				if !flight.retryable || reqCtx.Err() != nil {
					return flight.result
				}
				continue
			case <-reqCtx.Done():
				return nil
			case <-storeDone:
				return nil
			}
		}

		flight := &customAssetFlight{done: make(chan struct{})}
		bucket.flight = flight
		bucket.mu.Unlock()

		var (
			list      []string
			allOK     bool
			retryable bool
		)
		func() {
			defer func() {
				bucket.mu.Lock()
				if allOK {
					bucket.cached = list
					bucket.loaded = true
				}
				flight.result = list
				flight.retryable = retryable
				bucket.flight = nil
				close(flight.done)
				bucket.mu.Unlock()
			}()
			list, allOK, retryable = s.fetchBucketItems(reqCtx, client, bucket.items)
		}()
		return list
	}
}

func (s *CustomAssetsStore) fetchBucketItems(reqCtx context.Context, client *http.Client, items []models.CustomAssetItem) ([]string, bool, bool) {
	fetchCtx, cancel := context.WithTimeout(reqCtx, s.remoteFetchTimeout())
	defer cancel()
	if s.ctx != nil {
		stop := context.AfterFunc(s.ctx, cancel)
		defer stop()
	}

	resolved := make([]string, len(items))
	okFlags := make([]bool, len(items))
	var allOK atomic.Bool
	allOK.Store(true)

	var wg sync.WaitGroup
	for i, item := range items {
		switch item.Kind {
		case models.CustomAssetKindInline:
			resolved[i] = item.Content
			okFlags[i] = true
		case models.CustomAssetKindURL:
			wg.Go(func() {
				content, err := fetchRemoteCustomAsset(fetchCtx, client, item.Content)
				if err != nil {
					allOK.Store(false)
					logs.Error("加载远程自定义资源失败: %s, 错误: %v", item.Name, err)
					return
				}
				resolved[i] = content
				okFlags[i] = true
			})
		}
	}
	wg.Wait()

	list := make([]string, 0, len(items))
	for i := range items {
		if okFlags[i] {
			list = append(list, resolved[i])
		}
	}
	ok := allOK.Load()
	retryable := !ok && reqCtx.Err() != nil && (s.ctx == nil || s.ctx.Err() == nil)
	return list, ok, retryable
}

func fetchRemoteCustomAsset(ctx context.Context, client *http.Client, rawURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("无效的远程资源地址: %q", rawURL)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, remoteCustomAssetFetchTimeout)
		defer cancel()
	}

	req := https.Get(u.String()).Context(ctx)
	if client != nil {
		req.Client(client)
	}
	resp, err := req.Do()
	if err != nil {
		return "", fmt.Errorf("远程加载失败: %s, 错误: %w", u.String(), err)
	}
	defer resp.Body.Close()
	if !https.IsSuccessCode(resp.StatusCode) {
		return "", fmt.Errorf("远程返回错误响应: %s, 状态: %s", u.String(), resp.Status)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRemoteCustomAssetBytes+1))
	if err != nil {
		return "", fmt.Errorf("读取远程内容失败: %s, 错误: %w", u.String(), err)
	}
	if int64(len(data)) > maxRemoteCustomAssetBytes {
		return "", fmt.Errorf("远程资源超过大小限制（%s）：%s", helpers.FormatBytes(maxRemoteCustomAssetBytes), u.String())
	}
	return string(data), nil
}

// ProxyIndexHtml 代理 index.html，按当前快照按需注入已启用的自定义脚本与样式标签。
func (upstream *Session) ProxyIndexHtml(c *gin.Context) {
	req := c.Request.Clone(c.Request.Context())
	req.Header.Del("Accept-Encoding")
	req.Header.Del("If-None-Match")
	req.Header.Del("If-Modified-Since")

	resp, err := https.ProxyRequest(req, upstream.Origin, upstream.Client)
	if upstream.checkErr(c, err) {
		return
	}
	defer resp.Body.Close()

	if !https.IsSuccessCode(resp.StatusCode) {
		upstream.checkErr(c, fmt.Errorf("远程返回错误响应: %v", resp.Status))
		return
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if upstream.checkErr(c, err) {
		return
	}

	content := string(bodyBytes)
	hasJS, hasCSS := upstream.assets.HasEnabled()
	bodyCloseTag := "</body>"
	if hasJS {
		customJsElm := fmt.Sprintf(`    <script src="%s"></script>`, constant.Route_CustomJs)
		content = strings.ReplaceAll(content, bodyCloseTag, customJsElm+"\n"+bodyCloseTag)
	}
	if hasCSS {
		customCssElm := fmt.Sprintf(`    <link rel="stylesheet" type="text/css" href="%s">`, constant.Route_CustomCss)
		content = strings.ReplaceAll(content, bodyCloseTag, customCssElm+"\n"+bodyCloseTag)
	}

	resp.Header.Del("Content-Length")
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("ETag")
	resp.Header.Del("Last-Modified")
	resp.Header.Del("Cache-Control")
	https.CloneHeader(c.Writer, resp.Header)
	c.Header("Cache-Control", "no-store")
	c.Status(resp.StatusCode)
	_, _ = c.Writer.Write([]byte(content))
	c.Writer.Flush()
}

// ProxyCustomJs 代理自定义脚本，等待 ApiClient 初始化后执行。
func (upstream *Session) ProxyCustomJs(c *gin.Context) {
	jsList := upstream.assets.ResolveJS(c.Request.Context(), upstream.Client)

	contentBuilder := strings.Builder{}
	for _, script := range jsList {
		fmt.Fprintf(&contentBuilder, `(function waitForEmby() {
  if (typeof ApiClient === 'undefined' || ApiClient === null) {
    setTimeout(waitForEmby, 100);
    return;
  }
  try {
    (function() {
%s
    })();
  } catch (e) {
    console.error('自定义脚本执行失败:', e);
  }
})();
`, script)
	}
	contentBytes := []byte(contentBuilder.String())

	c.Header("Content-Type", "application/javascript; charset=utf-8")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Length", fmt.Sprintf("%d", len(contentBytes)))
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	c.Header("Expires", "0")
	c.Status(http.StatusOK)
	_, _ = c.Writer.Write(contentBytes)
	c.Writer.Flush()
}

// ProxyCustomCss 代理自定义样式表。
func (upstream *Session) ProxyCustomCss(c *gin.Context) {
	cssList := upstream.assets.ResolveCSS(c.Request.Context(), upstream.Client)

	contentBuilder := strings.Builder{}
	for _, style := range cssList {
		contentBuilder.WriteString(fmt.Sprintf("%s\n\n\n", style))
	}
	contentBytes := []byte(contentBuilder.String())

	c.Header("Content-Type", "text/css; charset=utf-8")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Length", fmt.Sprintf("%d", len(contentBytes)))
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	c.Header("Expires", "0")
	c.Status(http.StatusOK)
	_, _ = c.Writer.Write(contentBytes)
	c.Writer.Flush()
}
