package fanart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
)

const (
	FANART_API_URL = "https://webservice.fanart.tv/v3/"

	defaultTimeout         = 30 * time.Second
	defaultUserAgent       = "qmediasync-go/1.0"
	defaultCacheTTL        = 5 * time.Minute
	defaultCacheMaxEntries = 512
)

// Client represents a fanart.tv API client.
type Client struct {
	apiKey     string
	httpClient *cloudkit.Client
	sf         singleflight.Group
	cache      *responseCache
}

type cacheEntry struct {
	body      []byte
	expiresAt time.Time
}

type responseCache struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	entries    map[string]cacheEntry
}

func newResponseCache(ttl time.Duration, maxEntries int) *responseCache {
	return &responseCache{
		ttl:        ttl,
		maxEntries: maxEntries,
		entries:    make(map[string]cacheEntry),
	}
}

func (c *responseCache) get(key string, now time.Time) ([]byte, bool) {
	if c == nil || c.ttl <= 0 || c.maxEntries <= 0 {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if !entry.expiresAt.After(now) {
		delete(c.entries, key)
		return nil, false
	}
	return entry.body, true
}

func (c *responseCache) set(key string, body []byte, now time.Time) {
	if c == nil || c.ttl <= 0 || c.maxEntries <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, exists := c.entries[key]; !exists && len(c.entries) >= c.maxEntries {
		for k, entry := range c.entries {
			if !entry.expiresAt.After(now) {
				delete(c.entries, k)
			}
		}
		for len(c.entries) >= c.maxEntries {
			var oldestKey string
			var oldestExp time.Time
			first := true
			for k, entry := range c.entries {
				if first || entry.expiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = entry.expiresAt
					first = false
				}
			}
			if first {
				break
			}
			delete(c.entries, oldestKey)
		}
	}

	copied := make([]byte, len(body))
	copy(copied, body)
	c.entries[key] = cacheEntry{
		body:      copied,
		expiresAt: now.Add(c.ttl),
	}
}

// NewClient creates a new fanart.tv API client.
func NewClient(apiKey, proxyURL string) (*Client, error) {
	httpClient, err := cloudkit.NewClient(cloudkit.ClientConfig{
		BaseURL:   FANART_API_URL,
		UserAgent: defaultUserAgent,
		Timeout:   defaultTimeout,
		ProxyURL:  proxyURL,
		DefaultHeaders: map[string]string{
			"Accept":       "application/json",
			"Content-Type": "application/json",
		},
	})
	if err != nil {
		return nil, err
	}
	return &Client{
		apiKey:     apiKey,
		httpClient: httpClient,
		cache:      newResponseCache(defaultCacheTTL, defaultCacheMaxEntries),
	}, nil
}

// Close 释放本客户端持有的私有连接资源。
func (c *Client) Close() error {
	if c == nil || c.httpClient == nil {
		return nil
	}
	return c.httpClient.Close()
}

// SetBaseURL sets the base URL for the API.
func (c *Client) SetBaseURL(baseURL string) {
	if c == nil || c.httpClient == nil {
		return
	}
	c.httpClient.SetBaseURL(baseURL)
}

// SetTimeout sets the request timeout.
func (c *Client) SetTimeout(timeout time.Duration) {
	if c == nil || c.httpClient == nil {
		return
	}
	c.httpClient.SetTimeout(timeout)
}

// SetTransport replaces the underlying HTTP RoundTripper for testing or custom transport wiring.
func (c *Client) SetTransport(rt http.RoundTripper) {
	if c == nil || c.httpClient == nil {
		return
	}
	c.httpClient.SetTransport(rt)
}

func fetchCachedJSON[T any](c *Client, ctx context.Context, path string) (*T, error) {
	if c == nil || c.httpClient == nil {
		return nil, errors.New("fanart: client 不能为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	cacheKey := c.httpClient.BaseURL() + "|" + path
	if cached, ok := c.cache.get(cacheKey, time.Now()); ok {
		var out T
		if err := json.Unmarshal(cached, &out); err == nil {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Debugf("Fanart 缓存命中：%s %s", http.MethodGet, path)
			}
			return &out, nil
		}
	}

	ch := c.sf.DoChan(cacheKey, func() (any, error) {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("Fanart 请求开始：%s %s", http.MethodGet, path)
		}

		flightTimeout := c.httpClient.Timeout()
		if flightTimeout <= 0 {
			flightTimeout = defaultTimeout
		}
		flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flightTimeout)
		defer cancel()

		query := url.Values{}
		query.Set("api_key", c.apiKey)
		spec := cloudkit.RequestSpec{
			Method: http.MethodGet,
			Path:   path,
			Query:  query,
		}
		opts := cloudkit.WithRetries(0).WithLogSecrets(c.apiKey)

		resp, err := c.httpClient.Do(flightCtx, spec, opts)
		if err != nil {
			safeErr := helpers.WithLogSecrets(err, c.apiKey)
			if helpers.AppLogger != nil {
				helpers.AppLogger.Debugf("Fanart 请求失败：%s %s，原因：%s", http.MethodGet, path, helpers.SafeLogError(safeErr))
				helpers.AppLogger.Errorf("Fanart 请求失败：%s %s，原因：%s", http.MethodGet, path, helpers.SafeLogError(safeErr))
			}
			return nil, safeErr
		}

		if resp.StatusCode >= http.StatusBadRequest {
			statusErr := &cloudkit.HTTPStatusError{
				StatusCode: resp.StatusCode,
				Header:     resp.Header,
				Body:       resp.Body,
				RetryAfter: cloudkit.ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now()),
			}
			safeErr := helpers.WithLogSecrets(statusErr, c.apiKey)
			if helpers.AppLogger != nil {
				helpers.AppLogger.Debugf("Fanart 请求失败：%s %s，HTTP %d", http.MethodGet, path, resp.StatusCode)
				helpers.AppLogger.SensitiveDebugText("Fanart 异常响应", string(resp.Body), c.apiKey)
				if resp.StatusCode >= http.StatusInternalServerError || resp.StatusCode == http.StatusTooManyRequests {
					helpers.AppLogger.Errorf("Fanart 请求终止：%s %s，HTTP %d", http.MethodGet, path, resp.StatusCode)
				} else {
					helpers.AppLogger.Warnf("Fanart 请求未成功：%s %s，HTTP %d", http.MethodGet, path, resp.StatusCode)
				}
			}
			return nil, safeErr
		}

		var out T
		if err := json.Unmarshal(resp.Body, &out); err != nil {
			safeErr := helpers.WithLogSecrets(fmt.Errorf("解析 Fanart 响应失败：%w", err), c.apiKey)
			if helpers.AppLogger != nil {
				helpers.AppLogger.Debugf("Fanart 响应解析失败：%s %s，原因：%s", http.MethodGet, path, helpers.SafeLogError(safeErr))
				helpers.AppLogger.Errorf("Fanart 响应解析失败：%s %s，原因：%s", http.MethodGet, path, helpers.SafeLogError(safeErr))
			}
			return nil, safeErr
		}

		c.cache.set(cacheKey, resp.Body, time.Now())
		return resp.Body, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		body, _ := res.Val.([]byte)
		var out T
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, helpers.WithLogSecrets(err, c.apiKey)
		}
		return &out, nil
	}
}

// MovieImagesResponse represents the response structure for movie images.
type MovieImagesResponse struct {
	Name            string `json:"name"`
	TmdbID          string `json:"tmdb_id"`
	ImdbID          string `json:"imdb_id"`
	HDMovieClearArt []struct {
		ID    string `json:"id"`
		URL   string `json:"url"`
		Lang  string `json:"lang"`
		Likes string `json:"likes"`
	} `json:"hdmovieclearart"`
	HDMovieLogo []struct {
		ID    string `json:"id"`
		URL   string `json:"url"`
		Lang  string `json:"lang"`
		Likes string `json:"likes"`
	} `json:"hdmovielogo"`
	MovieBackground []struct {
		ID    string `json:"id"`
		URL   string `json:"url"`
		Lang  string `json:"lang"`
		Likes string `json:"likes"`
	} `json:"moviebackground"`
	MovieBanner []struct {
		ID    string `json:"id"`
		URL   string `json:"url"`
		Lang  string `json:"lang"`
		Likes string `json:"likes"`
	} `json:"moviebanner"`
	MovieDisc []struct {
		ID    string `json:"id"`
		URL   string `json:"url"`
		Lang  string `json:"lang"`
		Likes string `json:"likes"`
	} `json:"moviedisc"`
	MovieThumb []struct {
		ID    string `json:"id"`
		URL   string `json:"url"`
		Lang  string `json:"lang"`
		Likes string `json:"likes"`
	} `json:"moviethumb"`
	MoviePoster []struct {
		ID    string `json:"id"`
		URL   string `json:"url"`
		Lang  string `json:"lang"`
		Likes string `json:"likes"`
	} `json:"movieposter"`
	ClearLogo []struct {
		ID    string `json:"id"`
		URL   string `json:"url"`
		Lang  string `json:"lang"`
		Likes string `json:"likes"`
	} `json:"clearlogo"`
	MovieArt []struct {
		ID    string `json:"id"`
		URL   string `json:"url"`
		Lang  string `json:"lang"`
		Likes string `json:"likes"`
	} `json:"movieart"`
	MovieSquare []struct {
		ID    string `json:"id"`
		URL   string `json:"url"`
		Lang  string `json:"lang"`
		Likes string `json:"likes"`
	} `json:"moviesquare"`
	Movie4kBackground []struct {
		ID    string `json:"id"`
		URL   string `json:"url"`
		Lang  string `json:"lang"`
		Likes string `json:"likes"`
	} `json:"movie4kbackground"`
}

// GetMovieImages retrieves images for a specific movie by its TMDB ID.
func (c *Client) GetMovieImages(ctx context.Context, movieID int64) (*MovieImagesResponse, error) {
	path := fmt.Sprintf("movies/%d", movieID)
	return fetchCachedJSON[MovieImagesResponse](c, ctx, path)
}

// ShowImagesResponse represents the response structure for TV show images.
type ShowImagesResponse struct {
	Name       string `json:"name"`
	ThetvdbID  string `json:"thetvdb_id"`
	HDClearArt []struct {
		ID     string `json:"id"`
		URL    string `json:"url"`
		Lang   string `json:"lang"`
		Likes  string `json:"likes"`
		Season string `json:"season,omitempty"`
	} `json:"hdclearart"`
	ClearLogo []struct {
		ID     string `json:"id"`
		URL    string `json:"url"`
		Lang   string `json:"lang"`
		Likes  string `json:"likes"`
		Season string `json:"season,omitempty"`
	} `json:"clearlogo"`
	ShowBackground []struct {
		ID     string `json:"id"`
		URL    string `json:"url"`
		Lang   string `json:"lang"`
		Likes  string `json:"likes"`
		Season string `json:"season,omitempty"`
	} `json:"showbackground"`
	SeasonPoster []struct {
		ID     string `json:"id"`
		URL    string `json:"url"`
		Lang   string `json:"lang"`
		Likes  string `json:"likes"`
		Season string `json:"season"`
	} `json:"seasonposter"`
	ShowBanner []struct {
		ID     string `json:"id"`
		URL    string `json:"url"`
		Lang   string `json:"lang"`
		Likes  string `json:"likes"`
		Season string `json:"season,omitempty"`
	} `json:"showbanner"`
	ShowThumb []struct {
		ID     string `json:"id"`
		URL    string `json:"url"`
		Lang   string `json:"lang"`
		Likes  string `json:"likes"`
		Season string `json:"season,omitempty"`
	} `json:"showthumb"`
	SeasonThumb []struct {
		ID     string `json:"id"`
		URL    string `json:"url"`
		Lang   string `json:"lang"`
		Likes  string `json:"likes"`
		Season string `json:"season"`
	} `json:"seasonthumb"`
	CharacterArt []struct {
		ID    string `json:"id"`
		URL   string `json:"url"`
		Lang  string `json:"lang"`
		Likes string `json:"likes"`
	} `json:"characterart"`
	TVPoster []struct {
		ID     string `json:"id"`
		URL    string `json:"url"`
		Lang   string `json:"lang"`
		Likes  string `json:"likes"`
		Season string `json:"season,omitempty"`
	} `json:"tvposter"`
}

// GetShowImages retrieves images for a specific TV show by its TVDB ID.
func (c *Client) GetShowImages(ctx context.Context, showID string) (*ShowImagesResponse, error) {
	trimmed := strings.TrimSpace(showID)
	if trimmed == "" {
		return nil, errors.New("fanart: showID 不能为空")
	}
	path := fmt.Sprintf("tv/%s", url.PathEscape(trimmed))
	return fetchCachedJSON[ShowImagesResponse](c, ctx, path)
}
