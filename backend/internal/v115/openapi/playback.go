package v115open

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
)

var playbackClientOnce sync.Once
var playbackHTTPClient atomic.Pointer[cloudkit.Client]

type playbackOperationKey struct{}
type preloadOperationKey struct{}

// WithPreloadOperation 标记可信内部预加载用途；不得从客户端 Header 构造。
func WithPreloadOperation(ctx context.Context) context.Context {
	return context.WithValue(ctx, preloadOperationKey{}, true)
}

func isPreloadOperation(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	preload, _ := ctx.Value(preloadOperationKey{}).(bool)
	return preload
}

func playbackRedirect(req *http.Request, via []*http.Request) error {
	if isPreloadOperation(req.Context()) {
		return http.ErrUseLastResponse
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

// WithPlaybackOperation 将本次生成的操作标识附加到播放请求日志，不能传入凭据或 URL。
func WithPlaybackOperation(ctx context.Context, operationID string) context.Context {
	return context.WithValue(ctx, playbackOperationKey{}, operationID)
}

// NewPlaybackClient 创建绑定本次凭据的包装，共用初始化后不再修改的 HTTP 客户端。
// 包装不进入账号缓存，授权替换不会改变延迟清理的身份；重试和总时限由播放编排控制。
func NewPlaybackClient(accountID uint, appID, token, refreshToken string) *OpenClient {
	playbackClientOnce.Do(func() {
		// Open API 使用请求级 Authorization，共享连接池不能同时共享账号 Cookie。
		playbackHTTPClient.Store(newOpenCloudClient(func(cfg *cloudkit.ClientConfig) {
			cfg.CheckRedirect = playbackRedirect
			cfg.Jar = nil
		}))
	})
	client := &OpenClient{AccountId: accountID, client: playbackHTTPClient.Load(), playback: true}
	client.credentials.Store(&clientCredentials{appID: appID, accessToken: token, refreshToken: refreshToken})
	return client
}

// ClosePlaybackClient 在服务停止接收播放请求且清理结束后释放共享连接；重复调用无影响。
func ClosePlaybackClient() error {
	client := playbackHTTPClient.Load()
	if client == nil {
		return nil
	}
	client.CloseIdleConnections()
	return client.Close()
}

func (c *OpenClient) doPlaybackRequest(
	ctx context.Context,
	rawURL string,
	req *openAPIRequest,
	options *RequestConfig,
	respData any,
) (*cloudkit.Response, []byte, error) {
	if options == nil {
		options = MakeRequestConfig(0, 0, 0)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if req == nil {
		req = newOpenAPIRequest(http.MethodGet)
	}
	credentials := c.credentialSnapshot()
	if credentials.accessToken == "" {
		return nil, nil, NewOpenAPIError(ACCESS_AUTH_INVALID, "115 账号授权失效")
	}
	// 115 直链的 f=1 会把 CDN 请求绑定到生成链接时的 User-Agent。
	// 播放请求没有上游 UA 时使用固定 DEFAULTUA，避免生成链接和后续 CDN 请求不一致。
	// 单次调用时限同时覆盖队列等待和 HTTP 请求，不启动 SDK 内层重试。
	ctx, cancel := context.WithTimeout(ctx, options.Timeout)
	defer cancel()
	logSecrets := []string{credentials.accessToken, credentials.refreshToken}
	req.setContext(ctx).setTimeout(options.Timeout).setAuthToken(credentials.accessToken)
	if len(req.logSecrets) == 0 {
		req.logSecrets = logSecrets
	}
	if isPreloadOperation(ctx) {
		req.setMaxResponseBytes(65536)
	}
	if req.headerGet("User-Agent") == "" {
		req.setHeader("User-Agent", DEFAULTUA)
	}
	respChan := make(chan *RequestResponse, 1)
	queuedReq := &QueuedRequest{
		URL:             rawURL,
		Method:          req.spec.Method,
		Client:          c.client,
		Request:         req,
		BypassRateLimit: options.BypassRateLimit,
		Playback:        true,
		AccountID:       c.AccountId,
		ResponseChan:    respChan,
		CreatedAt:       time.Now(),
		Ctx:             ctx,
		BeforeSend:      options.BeforeSend,
		logSecrets:      logSecrets,
	}
	GetGlobalExecutor().EnqueueRequest(queuedReq)
	select {
	case <-ctx.Done():
		queuedReq.cancelBeforeDispatch()
		return nil, nil, ctx.Err()
	case result := <-respChan:
		if result == nil {
			return nil, nil, fmt.Errorf("115 播放请求未返回结果")
		}
		if result.Error != nil {
			return result.Response, result.RespBytes, result.Error
		}
		if result.RespData == nil {
			return result.Response, result.RespBytes, fmt.Errorf("115 播放响应缺少数据")
		}
		if respData != nil {
			if err := json.Unmarshal(result.RespData.Data, respData); err != nil {
				return result.Response, result.RespBytes, fmt.Errorf("解析 115 播放响应失败：%w", err)
			}
		}
		return result.Response, result.RespBytes, nil
	}
}

func logPlaybackRequest(req *QueuedRequest, queueWait, httpDuration time.Duration, response *cloudkit.Response, data *RespBaseBool[json.RawMessage], err error) {
	// 后台持同键锁期间不写日志，由协调器在释放锁后输出脱敏终态。
	if isPreloadOperation(req.Ctx) {
		return
	}
	phase := "unknown"
	if endpoint, parseErr := url.Parse(req.URL); parseErr == nil {
		phase = endpoint.Path
	}
	operation, _ := req.Ctx.Value(playbackOperationKey{}).(string)
	status, code, errno := 0, 0, 0
	if response != nil {
		status = response.StatusCode
	}
	if data != nil {
		code, errno = data.Code, data.Errno
	} else {
		if apiErr, ok := errors.AsType[*OpenAPIError](err); ok {
			code = apiErr.Code
		}
	}
	outcome := "ok"
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			outcome = "canceled"
		case errors.Is(err, context.DeadlineExceeded):
			outcome = "deadline"
		case IsRateLimited(err):
			outcome = "rate_limited"
		default:
			outcome = "failed"
		}
	}
	helpers.V115Log.Debugf("115 播放接口 account_id=%d operation=%q phase=%s method=%s queue_wait_ms=%d http_ms=%d HTTP=%d code=%d errno=%d outcome=%s",
		req.AccountID, operation, phase, req.Method, queueWait.Milliseconds(), httpDuration.Milliseconds(), status, code, errno, outcome)
}
