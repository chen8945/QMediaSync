package v115open

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"qmediasync/internal/cloudkit"
	"qmediasync/internal/helpers"
)

// OpenClient HTTP 客户端
type OpenClient struct {
	AccountId   uint // 账号 ID
	client      *cloudkit.Client
	credentials atomic.Pointer[clientCredentials]
	playback    bool // 播放编排使用单次请求策略，构造后不再修改。
}

// clientCredentials 发布后不可修改，应用 ID 与令牌必须属于同一快照。
type clientCredentials struct {
	appID        string
	accessToken  string
	refreshToken string
}

// openAPIRequest 描述单次 115 开放平台 API 请求的无状态模板。
// 每次执行尝试均由此模板构造全新的 *http.Request，不会在重试间复用或污染请求状态。
type openAPIRequest struct {
	ctx              context.Context
	spec             cloudkit.RequestSpec
	authToken        string
	timeout          time.Duration
	maxResponseBytes int64
	logSecrets       []string
}

func newOpenAPIRequest(method string) *openAPIRequest {
	return &openAPIRequest{
		spec: cloudkit.RequestSpec{
			Method: method,
		},
	}
}

func (r *openAPIRequest) setMethod(method string) *openAPIRequest {
	r.spec.Method = method
	return r
}

func (r *openAPIRequest) setContext(ctx context.Context) *openAPIRequest {
	r.ctx = ctx
	return r
}

func (r *openAPIRequest) setQueryParams(params map[string]string) *openAPIRequest {
	if len(params) == 0 {
		return r
	}
	if r.spec.Query == nil {
		r.spec.Query = make(url.Values, len(params))
	}
	for k, v := range params {
		r.spec.Query.Set(k, v)
	}
	return r
}

func (r *openAPIRequest) setFormData(params map[string]string) *openAPIRequest {
	if r.spec.FormBody == nil {
		r.spec.FormBody = make(url.Values, len(params))
	}
	for k, v := range params {
		r.spec.FormBody.Set(k, v)
	}
	return r
}

func (r *openAPIRequest) setJSONBody(v any) *openAPIRequest {
	r.spec.JSONBody = v
	return r
}

func (r *openAPIRequest) setRawBody(body []byte, contentType string) *openAPIRequest {
	r.spec.Body = body
	r.spec.ContentType = contentType
	return r
}

func (r *openAPIRequest) setHeader(key, value string) *openAPIRequest {
	if r.spec.Headers == nil {
		r.spec.Headers = make(http.Header)
	}
	r.spec.Headers.Set(key, value)
	return r
}

func (r *openAPIRequest) setAuthToken(token string) *openAPIRequest {
	r.authToken = token
	return r
}

func (r *openAPIRequest) setTimeout(d time.Duration) *openAPIRequest {
	r.timeout = d
	return r
}

func (r *openAPIRequest) setMaxResponseBytes(n int64) *openAPIRequest {
	r.maxResponseBytes = n
	return r
}

func (r *openAPIRequest) headerGet(key string) string {
	if r == nil || r.spec.Headers == nil {
		return ""
	}
	return r.spec.Headers.Get(key)
}

// requestLogSecrets 为响应后的校验保留实际请求凭据，缓存更新不影响该副本。
func requestLogSecrets(req *openAPIRequest) []string {
	if req == nil {
		return nil
	}
	secrets := append([]string(nil), req.logSecrets...)
	if req.authToken != "" {
		secrets = append(secrets, req.authToken)
	}
	return secrets
}

func newOpenCloudClient(configure func(*cloudkit.ClientConfig)) *cloudkit.Client {
	cfg := cloudkit.ClientConfig{
		Timeout:               DEFAULT_TIMEOUT * time.Second,
		ResponseHeaderTimeout: DEFAULT_TIMEOUT * time.Second,
		MaxResponseBytes:      cloudkit.DefaultMaxResponseBytes,
	}
	if configure != nil {
		configure(&cfg)
	}
	client, err := cloudkit.NewClient(cfg)
	if err != nil {
		// 未配置代理时 NewClient 不会失败；保底回退默认配置。
		client, _ = cloudkit.NewClient(cloudkit.DefaultClientConfig())
	}
	return client
}

// 全局账号 HTTP 客户端缓存（按账号 ID 隔离）
var cachedClients = cloudkit.NewAccountCache[*OpenClient]()

func UpdateToken(accountId uint, token string, refreshToken string) {
	client, ok := cachedClients.Get(accountId)
	if !ok || client == nil {
		return
	}
	client.SetAuthToken(token, refreshToken)
	helpers.AppLogger.Infof("更新 115 客户端 %d 的 Token 成功", accountId)
}

// UpdateTokenIfCurrent 仅当缓存客户端仍持有预期凭据时更新令牌。
// 远端刷新完成后，授权替换可能已经刷新了同一账号的共享客户端。
func UpdateTokenIfCurrent(accountId uint, expectedToken string, expectedRefreshToken string, token string, refreshToken string) bool {
	client, ok := cachedClients.Get(accountId)
	if !ok || client == nil {
		return false
	}
	if !client.setAuthTokenIfCurrent(expectedToken, expectedRefreshToken, token, refreshToken) {
		return false
	}
	helpers.AppLogger.Debugf("条件更新 115 客户端 %d 的 Token 成功", accountId)
	return true
}

// NewClient 创建不进入共享缓存的 115 HTTP 客户端。
func NewClient(accountId uint, appId string, token string, refreshToken string) *OpenClient {
	openClient := &OpenClient{
		client:    newOpenCloudClient(nil),
		AccountId: accountId,
	}
	openClient.credentials.Store(&clientCredentials{
		appID:        appId,
		accessToken:  token,
		refreshToken: refreshToken,
	})
	return openClient
}

// SetTransport 在首次请求前配置当前实例的 HTTP 传输层。
// 缓存客户端由同账号调用方共享，开始请求后不得替换。
func (c *OpenClient) SetTransport(transport http.RoundTripper) {
	c.client.SetTransport(transport)
}

// GetClient 获取按账号 ID 缓存的 HTTP 客户端，若已存在则以新授权覆盖凭据。
func GetClient(accountId uint, appId string, token string, refreshToken string) *OpenClient {
	return cachedClients.Upsert(
		accountId,
		func(existing *OpenClient) {
			existing.credentials.Store(&clientCredentials{
				appID:        appId,
				accessToken:  token,
				refreshToken: refreshToken,
			})
		},
		func() *OpenClient {
			return NewClient(accountId, appId, token, refreshToken)
		},
	)
}

// GetCachedClient 获取账号共享客户端，但不使用调用方的旧账号快照覆盖已有凭据。
func GetCachedClient(accountId uint, appId string, token string, refreshToken string) *OpenClient {
	return cachedClients.GetOrCreate(accountId, func() *OpenClient {
		return NewClient(accountId, appId, token, refreshToken)
	})
}

// EvictClient 从共享缓存移除指定账号的 115 客户端，并在锁外关闭其空闲 HTTP 连接。
func EvictClient(accountID uint) {
	if evicted, ok := cachedClients.Evict(accountID); ok && evicted != nil {
		_ = evicted.Close()
	}
}

// Close 释放客户端持有的空闲 HTTP 连接资源。
func (c *OpenClient) Close() error {
	if c == nil || c.client == nil {
		return nil
	}
	return c.client.Close()
}

func (c *OpenClient) credentialSnapshot() clientCredentials {
	if current := c.credentials.Load(); current != nil {
		return *current
	}
	return clientCredentials{}
}

// SetAuthToken 保留当前应用 ID，原子替换访问和刷新令牌。
func (c *OpenClient) SetAuthToken(token string, refreshToken string) {
	for {
		current := c.credentials.Load()
		next := &clientCredentials{accessToken: token, refreshToken: refreshToken}
		if current != nil {
			next.appID = current.appID
		}
		if c.credentials.CompareAndSwap(current, next) {
			return
		}
	}
}

func (c *OpenClient) setAuthTokenIfCurrent(expectedToken, expectedRefreshToken, token, refreshToken string) bool {
	current := c.credentials.Load()
	if current == nil {
		return false
	}
	if current.accessToken != expectedToken || current.refreshToken != expectedRefreshToken {
		return false
	}
	next := &clientCredentials{
		appID:        current.appID,
		accessToken:  token,
		refreshToken: refreshToken,
	}
	return c.credentials.CompareAndSwap(current, next)
}

func respBoolToRespBase(in *RespBaseBool[json.RawMessage]) *RespBase[json.RawMessage] {
	if in == nil {
		return nil
	}
	respBase := &RespBase[json.RawMessage]{
		State:   0,
		Code:    in.Code,
		Errno:   in.Errno,
		Message: in.Message,
		Error:   in.Error,
		Data:    in.Data,
	}
	if in.State {
		respBase.State = 1
	}
	return respBase
}

// doRequest 带重试的请求方法（使用全局队列）
func (c *OpenClient) doRequest(rawURL string, req *openAPIRequest, options *RequestConfig, secrets ...string) (response *cloudkit.Response, data *RespBase[json.RawMessage], err error) {
	if options == nil {
		options = DefaultRequestConfig()
	}
	if req == nil {
		req = newOpenAPIRequest(http.MethodGet)
	}
	method := req.spec.Method
	credentials := c.credentialSnapshot()
	logSecrets := append([]string{credentials.accessToken, credentials.refreshToken}, secrets...)
	ctx := req.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	req.ctx = ctx
	req.logSecrets = append([]string(nil), logSecrets...)

	var lastRequest *RequestResponse
	defer func() {
		c.logRequestFailure(method, rawURL, lastRequest, requestLogFailureCause(lastRequest, err), logSecrets...)
		err = helpers.WithLogSecrets(err, logSecrets...)
	}()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	req.setTimeout(options.Timeout)
	if req.headerGet("User-Agent") == "" {
		req.setHeader("User-Agent", DEFAULTUA)
	}

	var (
		lastErr  error
		lastResp *cloudkit.Response
		lastData *RespBase[json.RawMessage]
	)
	for attempt := 0; attempt <= options.MaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		executor := GetGlobalExecutor()
		respChan := make(chan *RequestResponse, 1)

		queuedReq := &QueuedRequest{
			AccountID:            c.AccountId,
			URL:                  rawURL,
			Method:               method,
			Client:               c.client,
			Request:              req,
			BypassRateLimit:      options.BypassRateLimit,
			DispatchGraceTimeout: options.DispatchGraceTimeout,
			ResponseChan:         respChan,
			CreatedAt:            time.Now(),
			Ctx:                  ctx,
			logSecrets:           logSecrets,
		}

		executor.EnqueueRequest(queuedReq)

		var queueResp *RequestResponse
		select {
		case <-ctx.Done():
			if queuedReq.cancelBeforeDispatch() {
				return nil, nil, ctx.Err()
			}
			queueResp = <-respChan
		case queueResp = <-respChan:
		}
		lastRequest = queueResp
		if queueResp == nil {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			return nil, nil, fmt.Errorf("115 请求未返回结果")
		}

		if queueResp.Error == nil && queueResp.RespData != nil {
			if responseExplicitlyFailed(queueResp.RespBytes, queueResp.RespData) {
				return queueResp.Response, respBoolToRespBase(queueResp.RespData), openAPIResponseError(
					queueResp.RespData.Code, queueResp.RespData.Errno, queueResp.RespData.Message, queueResp.RespData.Error, "115 开放平台请求失败",
				)
			}
			if queueResp.RespData.State || ctx.Err() == nil {
				return queueResp.Response, respBoolToRespBase(queueResp.RespData), nil
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}

		lastErr = queueResp.Error
		lastResp = queueResp.Response
		lastData = respBoolToRespBase(queueResp.RespData)

		// 限流错误直接停止重试
		if queueResp.IsThrottled || IsRateLimited(lastErr) {
			helpers.V115Log.Warn("检测到限流，停止重试")
			return lastResp, lastData, lastErr
		}

		if options.RetryIf != nil && lastErr != nil && !options.RetryIf(lastErr) {
			return lastResp, lastData, lastErr
		}

		// 明确业务拒绝、失效凭据与非 502/503/504 的 HTTP 4xx 立即短路，不浪费配额重试
		if !isRetryableOpenAPIError(lastErr) {
			return lastResp, lastData, lastErr
		}

		// 瞬态网络/5xx/可重试错误继续重试
		if attempt < options.MaxRetries && lastErr != nil {
			helpers.V115Log.Warnf("%s %s 请求失败，错误类型=%T", method, rawURL, lastErr)
			helpers.V115Log.Warnf("%s %s 请求失败，%s后重试（第 %d 次尝试）", method, rawURL, helpers.FormatDuration(options.RetryDelay), attempt+1)
			if err := sleepWithTimer(ctx, options.RetryDelay); err != nil {
				return nil, nil, err
			}
		}
	}
	return lastResp, lastData, lastErr
}

// doAuthRequest 带重试的认证请求方法（使用全局队列）
func (c *OpenClient) doAuthRequest(ctx context.Context, rawURL string, req *openAPIRequest, options *RequestConfig, respData any) (response *cloudkit.Response, raw []byte, err error) {
	if options == nil {
		options = DefaultRequestConfig()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if req == nil {
		req = newOpenAPIRequest(http.MethodGet)
	}
	// 携带 BeforeSend 的守卫请求（如 DelOnceGuarded）会在队列派发前校验目录写版本；
	// 避免在排队阶段提前自失效 parent_id 写版本导致守卫误拒，实际发送前由 queue_executor.executeRequest 登记写版本。
	if options.BeforeSend == nil {
		defer beginRequestDirectoryWrite(c.AccountId, rawURL, req)()
	}
	method := req.spec.Method
	credentials := c.credentialSnapshot()
	logSecrets := []string{credentials.accessToken, credentials.refreshToken}
	req.ctx = ctx
	req.logSecrets = append([]string(nil), logSecrets...)

	var lastRequest *RequestResponse
	defer func() {
		cause := requestLogFailureCause(lastRequest, err)
		if options != nil && options.DeletionDetail && lastRequest != nil {
			cause = deletionDetailAbsenceError(lastRequest.RespBytes, cause)
		}
		if !c.playback && !isPreloadOperation(ctx) && !(options != nil && options.DeletionDetail && IsAlreadyDeleted(cause)) {
			c.logRequestFailure(method, rawURL, lastRequest, cause, logSecrets...)
		}
		err = helpers.WithLogSecrets(err, logSecrets...)
	}()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if c.playback {
		return c.doPlaybackRequest(ctx, rawURL, req, options, respData)
	}
	if credentials.accessToken == "" {
		// 没有 Token，直接报错
		return nil, nil, NewOpenAPIError(ACCESS_AUTH_INVALID, "115 账号授权失效，请在网盘账号管理中重新授权")
	}
	req.setTimeout(options.Timeout)
	if req.headerGet("User-Agent") == "" {
		req.setHeader("User-Agent", DEFAULTUA)
	}
	req.setAuthToken(credentials.accessToken)

	var (
		lastErr       error
		lastResp      *cloudkit.Response
		lastRespBytes []byte
	)
	for attempt := 0; attempt <= options.MaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		executor := GetGlobalExecutor()
		respChan := make(chan *RequestResponse, 1)

		queuedReq := &QueuedRequest{
			AccountID:       c.AccountId,
			URL:             rawURL,
			Method:          method,
			Client:          c.client,
			Request:         req,
			BypassRateLimit: options.BypassRateLimit,
			ResponseChan:    respChan,
			CreatedAt:       time.Now(),
			Ctx:             ctx,
			BeforeSend:      options.BeforeSend,
			DeletionDetail:  options.DeletionDetail,
			logSecrets:      logSecrets,
		}

		executor.EnqueueRequest(queuedReq)

		var queueResp *RequestResponse
		select {
		case <-ctx.Done():
			queuedReq.cancelBeforeDispatch()
			return nil, nil, ctx.Err()
		case queueResp = <-respChan:
		}
		lastRequest = queueResp
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if queueResp == nil {
			return nil, nil, fmt.Errorf("115 请求未返回结果")
		}

		if queueResp.Error == nil && queueResp.RespData != nil {
			if responseExplicitlyFailed(queueResp.RespBytes, queueResp.RespData) {
				return queueResp.Response, queueResp.RespBytes, openAPIResponseError(
					queueResp.RespData.Code, queueResp.RespData.Errno, queueResp.RespData.Message, queueResp.RespData.Error, "115 开放平台请求失败",
				)
			}
			// 请求成功
			if respData != nil {
				if unmarshalErr := json.Unmarshal(queueResp.RespData.Data, respData); unmarshalErr != nil {
					helpers.V115Log.Errorf("115 %s %s 解包响应数据失败，账号=%d，原因=%q，错误类型=%T",
						method, requestLogEndpoint(rawURL), c.AccountId, helpers.SafeLogError(unmarshalErr, logSecrets...), unmarshalErr)
					return queueResp.Response, queueResp.RespBytes, fmt.Errorf("解析 115 响应数据失败：%w", unmarshalErr)
				}
			}
			return queueResp.Response, queueResp.RespBytes, nil
		}

		lastErr = queueResp.Error
		lastResp = queueResp.Response
		lastRespBytes = queueResp.RespBytes

		// Token 相关错误处理
		if queueResp.RespData != nil {
			code := queueResp.RespData.Code
			if code == 0 {
				code = queueResp.RespData.Errno
			}
			switch code {
			case ACCESS_TOKEN_AUTH_FAIL, ACCESS_AUTH_INVALID, ACCESS_TOKEN_EXPIRY_CODE:
				helpers.V115Log.Errorf("访问凭证过期，等待自动刷新后下次重试")
				lastErr = NewOpenAPIError(code, "访问凭证（Token）过期")
			case REFRESH_TOKEN_INVALID:
				lastErr = NewOpenAPIError(code, "访问凭证（Token）无效，请重新登录")
				return lastResp, lastRespBytes, lastErr
			}
		}

		if options.RetryIf != nil && lastErr != nil && !options.RetryIf(lastErr) {
			return lastResp, lastRespBytes, lastErr
		}

		// 如果是限流错误，仅在仍有重试额度时等待该账号冷却结束后重试
		if queueResp.IsThrottled || IsRateLimited(lastErr) {
			if attempt < options.MaxRetries {
				helpers.V115Log.Warnf("检测到账号 %d 限流，等待冷却恢复后重试", c.AccountId)
				executor.throttleManager.WaitThrottleRecoveryForAccount(ctx, c.AccountId)
				if err := ctx.Err(); err != nil {
					return nil, nil, err
				}
				continue
			}
			break
		}

		// 明确业务拒绝或非 502/503/504 的 HTTP 4xx 立即短路，不浪费重试配额
		if !isRetryableOpenAPIError(lastErr) {
			return lastResp, lastRespBytes, lastErr
		}

		// 瞬态网络/5xx/响应解析错误继续重试
		if attempt < options.MaxRetries && lastErr != nil {
			helpers.V115Log.Warnf("%s %s 请求失败，错误类型=%T", method, rawURL, lastErr)
			helpers.V115Log.Warnf("%s %s 请求失败，%s后重试（第 %d 次尝试）", method, rawURL, helpers.FormatDuration(options.RetryDelay), attempt+1)
			if err := sleepWithTimer(ctx, options.RetryDelay); err != nil {
				return nil, nil, err
			}
		}
	}
	return lastResp, lastRespBytes, lastErr
}

type responseLogFields struct {
	State json.RawMessage `json:"state"`
	Code  *int            `json:"code"`
	Errno *int            `json:"errno"`
}

func parseResponseLogFields(raw []byte) responseLogFields {
	var fields responseLogFields
	if json.Unmarshal(raw, &fields) != nil {
		return responseLogFields{}
	}
	return fields
}

func logResponseCode(code *int) any {
	if code == nil {
		return "unknown"
	}
	return *code
}

func isExplicitFalseState(raw json.RawMessage) bool {
	state := strings.TrimSpace(string(raw))
	return state == "false" || state == "0"
}

func openAPIResponseError(code, errno int, message, errorText, fallback string) *OpenAPIError {
	if code == 0 {
		code = errno
	}
	if message == "" {
		message = errorText
	}
	if message == "" {
		message = fallback
	}
	return NewOpenAPIError(code, message)
}

func responseExplicitlyFailed(raw []byte, resp *RespBaseBool[json.RawMessage]) bool {
	if resp != nil && (resp.Code != 0 || resp.Errno != 0) {
		return true
	}
	fields := parseResponseLogFields(raw)
	if isExplicitFalseState(fields.State) {
		return true
	}
	return (fields.Code != nil && *fields.Code != 0) || (fields.Errno != nil && *fields.Errno != 0)
}

// requestLogFailureCause 只补诊断，不把缺失 state 的默认 false 当成失败或改变返回值。
func requestLogFailureCause(result *RequestResponse, err error) error {
	if err != nil || result == nil || result.RespData == nil {
		return err
	}
	if !responseExplicitlyFailed(result.RespBytes, result.RespData) {
		return nil
	}
	return openAPIResponseError(result.RespData.Code, result.RespData.Errno, result.RespData.Message, result.RespData.Error, "115 开放平台请求未成功")
}

func (c *OpenClient) logRequestFailure(method, rawURL string, result *RequestResponse, err error, secrets ...string) {
	if err == nil {
		return
	}
	var status int
	var code, errno any = "unknown", "unknown"
	if result != nil {
		if result.Response != nil {
			status = result.Response.StatusCode
		}
		fields := parseResponseLogFields(result.RespBytes)
		code, errno = logResponseCode(fields.Code), logResponseCode(fields.Errno)
	}
	if apiErr, ok := errors.AsType[*OpenAPIError](err); ok {
		if apiErr.Code != 0 && (result == nil || result.RespData == nil) {
			code = apiErr.Code
		}
		if status == 0 {
			status = apiErr.HTTPStatus
		}
	}
	category := "请求失败"
	logf := helpers.V115Log.Errorf
	if errors.Is(err, context.Canceled) {
		category, logf = "已取消", helpers.V115Log.Debugf
	} else if networkErr, ok := errors.AsType[net.Error](err); ok {
		category = "网络错误"
		if networkErr.Timeout() || errors.Is(err, context.DeadlineExceeded) {
			category = "超时"
		}
	} else if errors.Is(err, context.DeadlineExceeded) {
		category = "超时"
	} else if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		category = "响应解析失败"
	} else if _, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		category = "响应解析失败"
	} else if status != 0 && (status < http.StatusOK || status >= http.StatusMultipleChoices) {
		category = "HTTP 拒绝"
	} else if _, ok := errors.AsType[*OpenAPIError](err); ok {
		category = "业务拒绝"
	}
	logf("115 %s %s 最终失败，账号=%d，HTTP=%d，code=%v，errno=%v，类别=%s，原因=%q，错误类型=%T",
		method, requestLogEndpoint(rawURL), c.AccountId, status, code, errno, category, helpers.SafeLogError(err, secrets...), err)
}

// requestLogEndpoint 保留接口来源及路径，参数由单独的 DEBUG 记录提供。
func requestLogEndpoint(rawURL string) string {
	endpoint, err := url.Parse(rawURL)
	if err != nil {
		return "<invalid-url>"
	}
	endpoint.User, endpoint.RawQuery, endpoint.Fragment = nil, "", ""
	return endpoint.String()
}
