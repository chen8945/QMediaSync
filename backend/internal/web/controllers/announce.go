package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/updater/github"
)

const (
	defaultAnnouncementURL     = "https://raw.githubusercontent.com/chen8945/QMediaSync/announcements/desc.json"
	announcementCacheTTL       = 15 * time.Minute
	announcementFailureBackoff = 1 * time.Minute
	announcementFetchTimeout   = 20 * time.Second
	maxAnnouncementBytes       = int64(1 << 20) // 1 MiB
)

var (
	errAnnouncementResponseInvalid = errors.New("公告响应格式无效")
	announcementURL                = defaultAnnouncementURL
	globalAnnouncementCache        = newAnnouncementCache(
		announcementCacheTTL,
		announcementFailureBackoff,
		announcementFetchTimeout,
		fetchAnnouncementsFromGitHub,
	)
)

// Announcement 表示返回给前端的单条系统公告。
type Announcement struct {
	ID      int    `json:"id"`
	Title   string `json:"title"`
	Content string `json:"content"`
	Time    string `json:"time"`
	Level   string `json:"level,omitempty"`
	Pinned  bool   `json:"pinned,omitempty"`
}

type announcementFetchFunc func(ctx context.Context, etag string) (items []Announcement, newETag string, notModified bool, err error)

type announcementFlight struct {
	done  chan struct{}
	items []Announcement
	err   error
}

// announcementCache 提供短锁内存缓存、ETag 条件刷新、并发单飞与失败降级保旧。
// 网络 I/O 始终在锁外执行；调用方等待结果时实时响应自身 ctx 取消。
type announcementCache struct {
	mu             sync.Mutex
	items          []Announcement // 不可变切片快照
	etag           string
	hasCache       bool
	expiresAt      time.Time
	inFlight       *announcementFlight
	now            func() time.Time
	ttl            time.Duration
	failureBackoff time.Duration
	fetchTimeout   time.Duration
	fetchFn        announcementFetchFunc
}

func newAnnouncementCache(ttl, failureBackoff, fetchTimeout time.Duration, fetchFn announcementFetchFunc) *announcementCache {
	return &announcementCache{
		now:            time.Now,
		ttl:            ttl,
		failureBackoff: failureBackoff,
		fetchTimeout:   fetchTimeout,
		fetchFn:        fetchFn,
	}
}

func (c *announcementCache) get(ctx context.Context) ([]Announcement, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	c.mu.Lock()
	now := c.now()
	if c.hasCache && now.Before(c.expiresAt) {
		items := c.items
		c.mu.Unlock()
		return items, nil
	}

	if c.inFlight != nil {
		call := c.inFlight
		c.mu.Unlock()
		return waitAnnouncementFlight(ctx, call)
	}

	call := &announcementFlight{done: make(chan struct{})}
	c.inFlight = call
	etag := c.etag
	timeout := c.fetchTimeout
	fetchFn := c.fetchFn
	c.mu.Unlock()

	go c.runRefresh(call, etag, timeout, fetchFn)
	return waitAnnouncementFlight(ctx, call)
}

func waitAnnouncementFlight(ctx context.Context, call *announcementFlight) ([]Announcement, error) {
	select {
	case <-call.done:
		return call.items, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *announcementCache) runRefresh(call *announcementFlight, etag string, timeout time.Duration, fetchFn announcementFetchFunc) {
	fetchCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	items, newETag, notModified, err := fetchFn(fetchCtx, etag)

	c.mu.Lock()
	now := c.now()
	if err == nil && notModified && !c.hasCache {
		err = errors.New("公告源在无本地缓存时返回 304")
	}
	switch {
	case err == nil && notModified && c.hasCache:
		if newETag != "" {
			c.etag = newETag
		}
		c.expiresAt = now.Add(c.ttl)
		call.items = c.items
	case err == nil:
		c.items = items
		c.etag = newETag
		c.hasCache = true
		c.expiresAt = now.Add(c.ttl)
		call.items = items
	case c.hasCache:
		// 上游临时故障时保留最后一份有效公告，并进入短退避，避免每次首页请求重复阻塞。
		c.expiresAt = now.Add(c.failureBackoff)
		call.items = c.items
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("刷新系统公告失败，继续使用缓存公告：%v", helpers.SafeLogError(err))
		}
	default:
		call.err = err
	}
	if c.inFlight == call {
		c.inFlight = nil
	}
	close(call.done)
	c.mu.Unlock()
}

func normalizeAnnouncementLevel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "info":
		return "info"
	case "warning":
		return "warning"
	case "danger":
		return "danger"
	default:
		return ""
	}
}

func parseAnnouncementsJSON(data []byte) ([]Announcement, error) {
	var announces []Announcement
	if err := json.Unmarshal(data, &announces); err != nil {
		return nil, fmt.Errorf("%w：%v", errAnnouncementResponseInvalid, err)
	}
	if announces == nil {
		announces = []Announcement{}
	}
	for i := range announces {
		announces[i].Level = normalizeAnnouncementLevel(announces[i].Level)
	}
	return slices.Clip(announces), nil
}

func fetchAnnouncementsFromGitHub(ctx context.Context, etag string) ([]Announcement, string, bool, error) {
	client, err := github.GetManager().GetDownloadClient(ctx)
	if err != nil {
		return nil, "", false, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, announcementURL, nil)
	if err != nil {
		return nil, "", false, err
	}
	req.Header.Set("User-Agent", cloudtypes.DefaultUserAgent)
	req.Header.Set("Accept", "application/json")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, "", false, err
	}
	defer resp.Body.Close()

	respETag := strings.TrimSpace(resp.Header.Get("ETag"))
	if resp.StatusCode == http.StatusNotModified {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if etag == "" {
			return nil, "", false, errors.New("公告源在未发送 If-None-Match 时返回 304")
		}
		return nil, respETag, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, "", false, fmt.Errorf("公告源返回异常状态码 %d", resp.StatusCode)
	}
	if resp.ContentLength > maxAnnouncementBytes {
		return nil, "", false, fmt.Errorf("%w：响应体超过大小上限", errAnnouncementResponseInvalid)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnnouncementBytes+1))
	if err != nil {
		return nil, "", false, err
	}
	if int64(len(body)) > maxAnnouncementBytes {
		return nil, "", false, fmt.Errorf("%w：响应体超过大小上限", errAnnouncementResponseInvalid)
	}

	items, err := parseAnnouncementsJSON(body)
	if err != nil {
		return nil, "", false, err
	}
	return items, respETag, false, nil
}

func GetAnnounce(c *gin.Context) {
	announces, err := globalAnnouncementCache.get(c.Request.Context())
	if err != nil {
		if errors.Is(c.Request.Context().Err(), context.Canceled) {
			httpapi.Failure(c, http.StatusServiceUnavailable, httpapi.Error{
				Code:    "REQUEST_CANCELED",
				Message: "请求已取消",
				Cause:   err,
			})
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			httpapi.Failure(c, http.StatusGatewayTimeout, httpapi.Error{
				Code:    "UPSTREAM_TIMEOUT",
				Message: "获取公告超时",
				Cause:   err,
			})
			return
		}
		if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
			httpapi.Failure(c, http.StatusGatewayTimeout, httpapi.Error{
				Code:    "UPSTREAM_TIMEOUT",
				Message: "获取公告超时",
				Cause:   err,
			})
			return
		}
		if errors.Is(err, errAnnouncementResponseInvalid) {
			httpapi.Failure(c, http.StatusBadGateway, httpapi.Error{
				Code:    "ANNOUNCEMENT_RESPONSE_INVALID",
				Message: "公告服务响应无效",
				Cause:   err,
			})
			return
		}
		httpapi.Failure(c, http.StatusBadGateway, httpapi.Error{
			Code:    "ANNOUNCEMENT_FETCH_FAILED",
			Message: "获取公告失败",
			Cause:   err,
		})
		return
	}
	httpapi.Success(c, http.StatusOK, announces, "获取公告成功")
}
