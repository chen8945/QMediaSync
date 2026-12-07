package playback

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	defaultPreloadMetadataLimit = 2 << 20
	defaultPreloadUAMaxLen      = 8192
)

// SweepPreloadDeviceMap 清理过期或跨代际的设备会话记录，供直接持有设备表的适配器复用。
func SweepPreloadDeviceMap[T any](
	entries map[string]T,
	now time.Time,
	ttl time.Duration,
	expired func(T, time.Time, time.Duration) bool,
) {
	if len(entries) == 0 || expired == nil {
		return
	}
	for key, value := range entries {
		if expired(value, now, ttl) {
			delete(entries, key)
		}
	}
}

// PreloadHash 生成带长度前缀的 SHA-256 十六进制指纹，避免多字段拼接碰撞。
func PreloadHash(values ...string) string {
	hash := sha256.New()
	for _, value := range values {
		_, _ = io.WriteString(hash, strconv.Itoa(len(value))+":"+value)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// ValidPreloadUA 校验预加载使用的 User-Agent 非空、长度有界且不包含控制字符。
func ValidPreloadUA(value string, maxLen int) bool {
	if maxLen <= 0 {
		maxLen = defaultPreloadUAMaxLen
	}
	if value == "" || len(value) > maxLen {
		return false
	}
	return strings.IndexFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) < 0
}

// PreloadTriggerLabel 返回统一的中文预加载触发场景展示标签。
func PreloadTriggerLabel(mediaType string, kind PreloadKind) string {
	if kind == PreloadNext {
		if mediaType == "" || mediaType == "Episode" {
			return "播放接近结束"
		}
		return "准备下一分段"
	}
	switch mediaType {
	case "Movie":
		return "电影详情"
	case "Episode":
		return "单集详情"
	case "Series", "TV":
		return "剧集页待播集"
	case "Season":
		return "季页待播集"
	default:
		return ""
	}
}

// FormatPreloadTitle 格式化媒体展示标题；剧集具备合法季集编号时统一展示为 "剧名 S01E02"。
func FormatPreloadTitle(name, series string, season, episode int, numbered bool) string {
	title := name
	if numbered && season >= 0 && season <= 9999 && episode >= 0 && episode <= 9999 {
		if series != "" {
			title = series
		}
		if title != "" {
			return fmt.Sprintf("%s S%02dE%02d", title, season, episode)
		}
	}
	return title
}

// PreloadTicksToDuration 将 Emby/Jellyfin/飞牛兼容协议的 100ns Ticks 安全转换为 time.Duration。
func PreloadTicksToDuration(ticks int64, maxDuration time.Duration) time.Duration {
	if ticks <= 0 || ticks > (1<<63-1)/100 {
		return 0
	}
	duration := time.Duration(ticks) * 100 * time.Nanosecond
	if maxDuration > 0 && duration > maxDuration {
		return 0
	}
	return duration
}

// DecodePreloadMetadata 按有界上限解码元数据响应（支持 identity 与 gzip），可选强制 JSON Content-Type 与语法校验。
func DecodePreloadMetadata(raw []byte, contentType, contentEncoding string, limit int, requireJSON bool) ([]byte, error) {
	if limit <= 0 {
		limit = defaultPreloadMetadataLimit
	}
	if len(raw) > limit {
		return nil, errors.New("metadata_too_large")
	}
	if requireJSON {
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || (mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json")) {
			return nil, errors.New("metadata_not_json")
		}
	}
	if encoding := strings.TrimSpace(contentEncoding); encoding != "" && !strings.EqualFold(encoding, "identity") {
		if !strings.EqualFold(encoding, "gzip") {
			return nil, errors.New("metadata_encoding")
		}
		reader, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, errors.New("metadata_gzip")
		}
		defer reader.Close()
		raw, err = io.ReadAll(io.LimitReader(reader, int64(limit)+1))
		if err != nil || len(raw) > limit {
			return nil, errors.New("metadata_gzip_limit")
		}
	}
	if requireJSON && (len(raw) == 0 || !json.Valid(raw)) {
		return nil, errors.New("metadata_json")
	}
	return raw, nil
}

// PreloadMetadataFailure 将元数据请求错误统一映射为安全的 PreloadResult。
func PreloadMetadataFailure(statusSource, defaultReason string, err error, httpStatus int, metadataFailed bool) PreloadResult {
	result := PreloadResult{Outcome: PreloadSkipped, Reason: defaultReason}
	switch {
	case errors.Is(err, ErrPreloadMetadataBudget):
		result.Reason = "metadata_budget"
	case errors.Is(err, ErrPreloadCanceled), errors.Is(err, context.Canceled):
		result.Reason = "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		result.Reason = "timeout"
	case err != nil && metadataFailed:
		result.Reason = "metadata_request_failed"
		result.StatusSource = statusSource
		result.HTTPStatus = httpStatus
	}
	return result
}

// PreloadMetadataFetchOptions 控制统一元数据 GET 补查的额度类型、大小上限与校验行为。
type PreloadMetadataFetchOptions struct {
	SafeGET         bool
	FinalGET        bool
	BodyLimit       int
	RequireJSONType bool
	BeforeCall      func() bool
	RetryNetworkErr bool
}

// FetchPreloadMetadataJSON 在 PreloadTask 元数据额度内执行单跳有界 GET 并解析 JSON 响应。
// 返回末次 HTTP 状态码与错误；不会跟随重定向，响应体大小严格受 BodyLimit 限制。
func FetchPreloadMetadataJSON(
	ctx context.Context,
	task *PreloadTask,
	client *http.Client,
	buildRequest func(context.Context) (*http.Request, error),
	target any,
	opts PreloadMetadataFetchOptions,
) (int, error) {
	if task == nil || buildRequest == nil {
		return 0, ErrPreloadCanceled
	}
	limit := opts.BodyLimit
	if limit <= 0 {
		limit = defaultPreloadMetadataLimit
	}
	var httpClient http.Client
	if client != nil {
		httpClient = *client
	}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	status := 0
	call := func(callCtx context.Context) (bool, error) {
		status = 0
		if opts.BeforeCall != nil && !opts.BeforeCall() {
			return false, ErrPreloadCanceled
		}
		req, err := buildRequest(callCtx)
		if err != nil {
			return false, err
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			if callCtx.Err() != nil {
				return false, callCtx.Err()
			}
			if opts.RetryNetworkErr {
				_, isNet := errors.AsType[net.Error](err)
				return isNet, errors.New("metadata_network")
			}
			return true, errors.New("metadata_network")
		}
		defer resp.Body.Close()
		status = resp.StatusCode
		if resp.StatusCode != http.StatusOK {
			retryable := resp.StatusCode == http.StatusBadGateway ||
				resp.StatusCode == http.StatusServiceUnavailable ||
				resp.StatusCode == http.StatusGatewayTimeout
			return retryable, errors.New("metadata_status")
		}
		if resp.ContentLength > int64(limit) {
			return false, errors.New("metadata_too_large")
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
		if err != nil || len(raw) > limit {
			return false, errors.New("metadata_read")
		}
		data, err := DecodePreloadMetadata(raw, resp.Header.Get("Content-Type"), resp.Header.Get("Content-Encoding"), limit, opts.RequireJSONType)
		if err != nil {
			return false, err
		}
		if err := json.Unmarshal(data, target); err != nil {
			return false, errors.New("metadata_schema")
		}
		if m, ok := target.(*map[string]any); ok && *m == nil {
			return false, errors.New("metadata_schema")
		}
		return false, nil
	}

	var err error
	if opts.SafeGET && opts.FinalGET {
		err = task.FinalMetadataGET(ctx, call)
	} else {
		err = task.Metadata(ctx, opts.SafeGET, call)
	}
	if err == nil && !task.Valid() {
		return status, ErrPreloadCanceled
	}
	return status, err
}
