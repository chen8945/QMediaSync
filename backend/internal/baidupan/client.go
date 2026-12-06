package baidupan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	openapiclient "qmediasync/internal/baidupan/internal/openxpanapi"
	"qmediasync/internal/helpers"
	"qmediasync/internal/validation"
)

// Client 按请求读取 Token 快照；首次使用后不得复制。
type Client struct {
	client      *openapiclient.APIClient
	accessToken atomic.Value // 仅存 string；每次请求读取快照，不持锁执行网络请求。
}

// ErrFileAbsent 表示成功的文件详情响应明确返回空数组。
var ErrFileAbsent = errors.New("百度网盘文件详情为空")

type FileListOptions struct {
	Order string
	Desc  *int32
}

// 解析响应
type RefreshResponse struct {
	AccessToken      string `json:"access_token"`
	ExpiresIn        int64  `json:"expires_in"`
	RefreshToken     string `json:"refresh_token"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// 百度 OAuth 刷新错误码（字符串），见 https://openauth.baidu.com/doc/appendix.html
const (
	oauthErrorInvalidGrant = "invalid_grant" // Refresh Token 无效或已撤销，需重新授权
	oauthErrorExpiredToken = "expired_token" // Refresh Token 已过期或已使用，需重新授权
)

// OAuthError 百度 OAuth 接口返回的业务错误（字符串错误码）。
type OAuthError struct {
	Code        string
	Description string
}

func (e *OAuthError) Error() string {
	if e.Description == "" {
		return fmt.Sprintf("百度 OAuth 错误：%s", e.Code)
	}
	return fmt.Sprintf("百度 OAuth 错误（%s）：%s", e.Code, e.Description)
}

// IsRefreshTokenDead 判断刷新访问凭证的错误是否表示 refresh_token 已无法继续使用。
// 仅百度明确返回 invalid_grant（无效或已撤销）或 expired_token（已过期）时返回 true；
// 网络错误、响应格式异常和 invalid_client 等配置类错误返回 false，调用方应保留凭据等待下次刷新。
func IsRefreshTokenDead(err error) bool {
	if err == nil {
		return false
	}
	oauthErr, ok := errors.AsType[*OAuthError](err)
	if !ok {
		return false
	}
	switch oauthErr.Code {
	case oauthErrorInvalidGrant, oauthErrorExpiredToken:
		return true
	}
	return false
}

// 刷新访问凭证的请求内重试与已派发取消宽限参数；使用变量便于测试缩短等待。
// 宽限需显著小于 App.Stop() 给全部定时任务的 5 秒收尾总预算，为写库留出余量。
var (
	refreshRetryCount    = 5
	refreshRetryDelay    = 10 * time.Second
	refreshDispatchGrace = 3 * time.Second
)

var refreshTokenHTTPClient = &http.Client{Timeout: 60 * time.Second}

// RefreshToken 通过授权中转刷新百度网盘访问凭证。
func RefreshToken(accountId uint, refreshToken string) (*RefreshResponse, error) {
	return RefreshTokenContext(context.Background(), accountId, refreshToken)
}

// withRefreshDispatchGrace 为已派发的单次刷新请求提供有界取消宽限。
// 调用方取消上下文后，按 grace 启动一次性倒计时，让已发往中转的请求有机会收完响应，
// 同时避免远端挂死时无限拖延停机排空；返回值需由调用方 defer 执行。
func withRefreshDispatchGrace(ctx context.Context, grace time.Duration) (context.Context, func()) {
	if grace <= 0 || ctx == nil {
		return ctx, func() {}
	}
	detachedCtx, cancelDetached := context.WithCancel(context.WithoutCancel(ctx))
	var (
		mu       sync.Mutex
		finished bool
		timer    *time.Timer
	)
	stopAfter := context.AfterFunc(ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		if finished {
			return
		}
		timer = time.AfterFunc(grace, cancelDetached)
	})
	return detachedCtx, func() {
		stopAfter()
		mu.Lock()
		finished = true
		activeTimer := timer
		timer = nil
		mu.Unlock()
		if activeTimer != nil {
			activeTimer.Stop()
		}
		cancelDetached()
	}
}

func doRefreshTokenAttempt(ctx context.Context, oauthURL string) (body []byte, retryable bool, err error) {
	reqCtx, cleanup := withRefreshDispatchGrace(ctx, refreshDispatchGrace)
	defer cleanup()

	req, reqErr := http.NewRequestWithContext(reqCtx, http.MethodGet, oauthURL, nil)
	if reqErr != nil {
		return nil, false, reqErr
	}
	resp, err := refreshTokenHTTPClient.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()

	body, ioErr := io.ReadAll(resp.Body)
	if ioErr != nil {
		return nil, true, ioErr
	}
	return body, false, nil
}

// RefreshTokenContext 支持生命周期取消的百度网盘访问凭证刷新。
func RefreshTokenContext(ctx context.Context, accountId uint, refreshToken string) (*RefreshResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 生成 state 参数
	type stateData struct {
		Time         int64  `json:"time"`
		RefreshToken string `json:"refresh_token"`
	}
	stateObj := stateData{
		Time:         time.Now().Unix(),
		RefreshToken: refreshToken,
	}
	stateJson, _ := json.Marshal(stateObj)
	stateEncoded, err := helpers.Encrypt(string(stateJson))
	if err != nil {
		return nil, err
	}
	// 构建授权 URL
	authServerUrl := fmt.Sprintf("%s/baidupan/oauth-url", helpers.GlobalConfig.AuthServer)
	// 注意：redirect_uri 需要与百度开放平台配置一致
	oauthUrl := fmt.Sprintf("%s?action=refresh&state=%s", authServerUrl, stateEncoded)

	var lastErr error
	for attempt := 0; attempt <= refreshRetryCount; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if attempt > 0 {
			timer := time.NewTimer(refreshRetryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		// 发送 GET 请求并读取完整响应，单次尝试在函数返回时立即清理宽限资源。
		body, retryable, err := doRefreshTokenAttempt(ctx, oauthUrl)
		if err != nil {
			if !retryable {
				return nil, err
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// 网络错误（DNS、超时、连接失败）保留凭据，重试
			lastErr = err
			continue
		}
		var refreshResp RefreshResponse
		if jsonErr := json.Unmarshal(body, &refreshResp); jsonErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// 非 JSON 响应（如网关错误页）重试
			excerpt := []rune(string(body))
			if len(excerpt) > 100 {
				excerpt = excerpt[:100]
			}
			lastErr = fmt.Errorf("百度刷新访问凭证响应格式异常：%s", string(excerpt))
			continue
		}
		if refreshResp.Error != "" {
			// OAuth 业务错误不重试，交由调用方按错误码分流
			return nil, &OAuthError{Code: refreshResp.Error, Description: refreshResp.ErrorDescription}
		}
		if refreshResp.AccessToken == "" || refreshResp.ExpiresIn <= 0 {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// 缺少有效凭据字段的异常响应重试
			lastErr = fmt.Errorf("百度刷新访问凭证响应缺少有效凭据字段")
			continue
		}
		if refreshResp.RefreshToken == "" {
			// 中转未返回新 refresh_token 时沿用旧值，避免清空仍有效的凭据
			refreshResp.RefreshToken = refreshToken
		}
		// 设置新的访问凭证
		return &refreshResp, nil
	}
	return nil, lastErr
}

// 全局 HTTP 客户端实例
var cachedClients map[string]*Client = make(map[string]*Client, 0)
var cachedClientsMutex sync.RWMutex

func NewBaiDuPanClient(accountId uint, accessToken string) *Client {
	cachedClientsMutex.Lock()
	defer cachedClientsMutex.Unlock()
	clientKey := fmt.Sprintf("%d", accountId)
	if client, exists := cachedClients[clientKey]; exists {
		client.SetAuthToken(accessToken)
		return client
	}
	client := newBaiDuPanClient(accessToken)
	cachedClients[clientKey] = client
	return client
}

// NewBaiDuPanClientWithToken 创建不进入共享缓存的客户端，用于在授权凭据写入账号前验证新授权。
func NewBaiDuPanClientWithToken(accessToken string) *Client {
	return newBaiDuPanClient(accessToken)
}

func newBaiDuPanClient(accessToken string) *Client {
	config := openapiclient.NewConfiguration()
	// if !helpers.IsRelease {
	// 	config.Debug = true
	// }
	apiClient := openapiclient.NewAPIClient(config)
	client := &Client{
		client: apiClient,
	}
	client.SetAuthToken(accessToken)
	return client
}

func UpdateToken(accountId uint, accessToken string) {
	cachedClientsMutex.Lock()
	defer cachedClientsMutex.Unlock()
	clientKey := fmt.Sprintf("%d", accountId)
	if client, exists := cachedClients[clientKey]; exists {
		client.SetAuthToken(accessToken)
	}
}

// UpdateTokenIfCurrent 仅当缓存客户端仍持有预期令牌时更新 access token。
func UpdateTokenIfCurrent(accountId uint, expectedAccessToken string, accessToken string) bool {
	cachedClientsMutex.Lock()
	defer cachedClientsMutex.Unlock()
	clientKey := fmt.Sprintf("%d", accountId)
	client, exists := cachedClients[clientKey]
	if !exists {
		return false
	}
	return client.accessToken.CompareAndSwap(expectedAccessToken, accessToken)
}

// SetAuthToken 原子更新访问凭据，允许与请求和条件刷新并发调用。
func (c *Client) SetAuthToken(accessToken string) {
	c.accessToken.Store(accessToken)
}

func (c *Client) getAccessToken() string {
	accessToken, _ := c.accessToken.Load().(string)
	return accessToken
}

// 统一处理错误
func (c *Client) handleError(err error, resp *http.Response, respData any) error {
	if err != nil {
		return err
	}
	if resp == nil || resp.Body == nil {
		return fmt.Errorf("百度网盘响应为空")
	}
	// 读取 body 并解码 JSON
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("百度网盘 HTTP 状态异常：%d", resp.StatusCode)
	}
	body, ioErr := io.ReadAll(resp.Body)
	if ioErr != nil {
		return ioErr
	}
	// 记录日志
	helpers.BaiduPanLog.Infof("百度 SDK 请求响应：%s %s\n%s", resp.Request.Method, resp.Request.URL, string(body))
	// 解码 JSON
	type ErrorResponse struct {
		Errmsg string          `json:"errmsg"`
		Errno  int64           `json:"errno"`
		Info   json.RawMessage `json:"info"`
	}
	var respBody ErrorResponse
	err = json.Unmarshal(body, &respBody)
	if err != nil {
		return err
	}
	// 文件管理的顶层成功不代表每个条目成功；其他接口的 info 保持原有语义。
	isFileManager := resp.Request.URL.Query().Get("method") == "filemanager"
	if isFileManager {
		var envelope struct {
			Errno *int64          `json:"errno"`
			Info  json.RawMessage `json:"info"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil || envelope.Errno == nil {
			return fmt.Errorf("百度网盘文件管理响应缺少明确状态")
		}
		if *envelope.Errno == 0 && len(envelope.Info) > 0 {
			var items []struct {
				Errno *int64 `json:"errno"`
			}
			if err := json.Unmarshal(envelope.Info, &items); err != nil || items == nil {
				return fmt.Errorf("百度网盘文件管理逐项响应无效")
			}
			for _, item := range items {
				if item.Errno == nil {
					return fmt.Errorf("百度网盘文件管理逐项状态缺失")
				}
			}
		}
	}
	if isFileManager && respBody.Errno == 0 && len(respBody.Info) > 0 {
		var items []ErrorResponse
		if err := json.Unmarshal(respBody.Info, &items); err != nil {
			return err
		}
		for _, item := range items {
			if item.Errno != 0 {
				respBody = item
				break
			}
		}
	}
	// 检查 errno 是否为 0
	if respBody.Errno != 0 {
		msg := respBody.Errmsg
		if msg == "" {
			var ok bool
			msg, ok = ErrorMap[respBody.Errno]
			if !ok {
				msg = fmt.Sprintf("未知错误码 %d", respBody.Errno)
			}
		}
		if isTokenErrno(respBody.Errno) {
			// 凭证类错误不影响 refresh_token，等待定时任务刷新后自动恢复
			return &TokenInvalidError{Errno: respBody.Errno, Detail: msg}
		}
		return fmt.Errorf("百度 SDK 请求失败：%s", msg)
	}
	// 检查 respData 是否为空
	if respData == nil && !isFileManager {
		helpers.BaiduPanLog.Errorf("百度 SDK 请求失败：响应数据为空")
		return err
	}
	return nil
}

func (c *Client) GetUserInfo(ctx context.Context) (*UserInfo, error) {
	resp, r, err := c.client.UserinfoApi.Xpannasuinfo(ctx).AccessToken(c.getAccessToken()).Execute()
	// 统一处理错误
	if c.handleError(err, r, resp) != nil {
		return nil, err
	}
	return &UserInfo{
		Uk:        resp.Uk,
		BaiduName: resp.BaiduName,
		VipType:   resp.VipType,
	}, nil
}

func (c *Client) GetQuota(ctx context.Context) (*Quota, error) {
	resp, r, err := c.client.UserinfoApi.Apiquota(ctx).AccessToken(c.getAccessToken()).Execute()
	// 统一处理错误
	if c.handleError(err, r, resp) != nil {
		return nil, err
	}
	return &Quota{
		Used:  resp.Used,
		Total: resp.Total,
	}, nil
}

func (c *Client) GetFileList(ctx context.Context, parentPath string, onlyDir int, showEmby int32, start int32, limit int32) ([]*FileInfo, error) {
	return c.GetFileListWithOptions(ctx, parentPath, onlyDir, showEmby, start, limit, FileListOptions{})
}

func (c *Client) GetFileListWithOptions(ctx context.Context, parentPath string, onlyDir int, showEmby int32, start int32, limit int32, options FileListOptions) ([]*FileInfo, error) {
	startStr := fmt.Sprintf("%d", start)
	onlyDirStr := fmt.Sprintf("%d", onlyDir)
	if parentPath == "" {
		parentPath = "/"
	}
	// 如果 parentPath 不以 / 开头，则加上 /。
	if !strings.HasPrefix(parentPath, "/") {
		parentPath = "/" + parentPath
	}
	// 将所有\转为/
	parentPath = filepath.ToSlash(parentPath)
	req := c.client.FileinfoApi.Xpanfilelist(ctx).
		AccessToken(c.getAccessToken()).
		Web("1").
		Dir(parentPath).
		Folder(onlyDirStr).
		Showempty(showEmby).
		Start(startStr).
		Limit(limit)
	if options.Order != "" {
		req = req.Order(options.Order)
	}
	if options.Desc != nil {
		req = req.Desc(*options.Desc)
	}
	resp, r, err := req.Execute()
	// 统一处理错误
	if herr := c.handleError(err, r, resp); herr != nil {
		helpers.AppLogger.Warnf("获取百度网盘目录列表失败，目录：%s，错误：%v", parentPath, herr)
		return nil, herr
	}
	// 记录日志
	// 解码 resp
	var listStatus struct {
		Errno *int32 `json:"errno"`
	}
	if err := json.Unmarshal([]byte(resp), &listStatus); err != nil || listStatus.Errno == nil || *listStatus.Errno != 0 {
		return nil, fmt.Errorf("百度网盘目录响应缺少明确成功状态")
	}
	var fileList FileListResponse
	err = json.Unmarshal([]byte(resp), &fileList)
	if err != nil {
		return nil, err
	}
	if fileList.List == nil {
		return nil, fmt.Errorf("百度网盘目录响应缺少完整 list 数组")
	}
	return fileList.List, nil
}

// 调用递归接口获取所有文件，必须传入文件修改时间（上一次同步时间）
func (c *Client) GetAllFiles(ctx context.Context, parentPath string, start int, limit int, mtime int64) (*FileListAllResponse, error) {
	helpers.AppLogger.Infof("递归获取百度网盘文件列表：父目录：%s，开始：%d，限制：%d，修改时间：%s", parentPath, start, limit, helpers.FormatUnixLogTime(mtime))
	if parentPath == "" {
		parentPath = "/"
	}
	// 如果 parentPath 不以 / 开头，则加上 /。
	if !strings.HasPrefix(parentPath, "/") {
		parentPath = "/" + parentPath
	}
	// 将所有\转为/
	parentPath = filepath.ToSlash(parentPath)
	req := c.client.MultimediafileApi.Xpanfilelistall(ctx).AccessToken(c.getAccessToken()).Recursion(int32(1)).Path(parentPath).Start(int32(start)).Limit(int32(limit))
	if mtime > 0 {
		req = req.Mtime(fmt.Sprintf("%d", mtime))
	}
	resp, r, err := req.Execute()
	// 统一处理错误
	if handleErr := c.handleError(err, r, resp); handleErr != nil {
		return nil, handleErr
	}
	// 记录日志
	// 解码 resp
	var fileList *FileListAllResponse
	err = json.Unmarshal([]byte(resp), &fileList)
	if err != nil {
		return nil, err
	}
	return fileList, nil
}

// 查询文件详情，也能返回下载链接
func (c *Client) GetFileDetail(ctx context.Context, fileId string, dlink int32) (*FileDetail, error) {
	fsidsArr := []int64{}
	fsidsArr = append(fsidsArr, helpers.StringToInt64(fileId))
	// 转 JSON
	fsidsJson, err := json.Marshal(fsidsArr)
	if err != nil {
		return nil, err
	}
	fsids := string(fsidsJson)
	helpers.AppLogger.Infof("查询百度网盘文件详情：文件 ID：%s，获取下载链接：%d", fsidsJson, dlink)
	req := c.client.MultimediafileApi.Xpanmultimediafilemetas(ctx).AccessToken(c.getAccessToken()).Fsids(fsids)
	if dlink == 1 {
		req = req.Dlink("1")
	}
	resp, r, err := req.Execute()
	// 统一处理错误
	if err := c.handleError(err, r, resp); err != nil {
		return nil, err
	}
	// 解码 resp
	var status struct {
		Errno *int64 `json:"errno"`
	}
	if err := json.Unmarshal([]byte(resp), &status); err != nil || status.Errno == nil || *status.Errno != 0 {
		return nil, fmt.Errorf("百度网盘详情响应缺少明确成功状态")
	}
	var fileDetail FileDetailResponse
	err = json.Unmarshal([]byte(resp), &fileDetail)
	if err != nil {
		return nil, err
	}
	if fileDetail.List == nil {
		return nil, fmt.Errorf("百度网盘详情响应缺少 list 数组")
	}
	if len(fileDetail.List) == 0 {
		return nil, ErrFileAbsent
	}
	if len(fileDetail.List) != 1 || fileDetail.List[0] == nil {
		return nil, fmt.Errorf("百度网盘详情响应条目无效")
	}
	return fileDetail.List[0], nil
}

// PreloadDownloadError 只公开可记录的分类标量，不携带 URL、响应正文或外部错误文字。
type PreloadDownloadError struct {
	HTTPStatus   int
	Code         int
	RetryAfter   time.Duration
	Risk         bool
	Unauthorized bool
	Transient    bool
}

func (e *PreloadDownloadError) Error() string { return "百度网盘预加载取链未完成" }

type preloadDownloadTransport struct{ base http.RoundTripper }

func (t preloadDownloadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(req)
	if response != nil && response.Body != nil {
		response.Body = &preloadDownloadBody{ReadCloser: response.Body, remaining: 65536}
	}
	return response, err
}

type preloadDownloadBody struct {
	io.ReadCloser
	remaining int64
}

func (b *preloadDownloadBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if int64(len(p)) > b.remaining+1 {
		p = p[:b.remaining+1]
	}
	n, err := b.ReadCloser.Read(p)
	if int64(n) > b.remaining {
		return 0, errors.New("百度网盘预加载响应超限")
	}
	b.remaining -= int64(n)
	return n, err
}

// GetPreloadDownloadURL 使用固定 Token 和现有 SDK，仅执行一次受限文件元数据请求。
// 配置和 HTTP 客户端按本次调用复制，不能改变普通共享客户端或触发媒体重定向。
func (c *Client) GetPreloadDownloadURL(ctx context.Context, fileID string) (string, error) {
	failure := &PreloadDownloadError{}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	id, err := strconv.ParseUint(fileID, 10, 64)
	token := c.getAccessToken()
	if err != nil || id == 0 || token == "" {
		return "", failure
	}
	config := *c.client.GetConfig()
	config.Debug = false
	config.DefaultHeader = make(map[string]string, len(config.DefaultHeader)+1)
	for key, value := range c.client.GetConfig().DefaultHeader {
		config.DefaultHeader[key] = value
	}
	// 禁止自动解压，未知压缩响应直接拒绝，编码体和解码体都受同一上限约束。
	config.DefaultHeader["Accept-Encoding"] = "identity"
	baseHTTP := config.HTTPClient
	if baseHTTP == nil {
		baseHTTP = http.DefaultClient
	}
	httpClient := *baseHTTP
	httpClient.Jar = nil
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	transport := httpClient.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	httpClient.Transport = preloadDownloadTransport{base: transport}
	config.HTTPClient = &httpClient
	client := openapiclient.NewAPIClient(&config)
	body, response, requestErr := client.MultimediafileApi.Xpanmultimediafilemetas(ctx).
		AccessToken(token).Fsids("[" + strconv.FormatUint(id, 10) + "]").Dlink("1").Execute()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if response == nil {
		if errors.Is(requestErr, context.Canceled) || errors.Is(requestErr, context.DeadlineExceeded) {
			return "", requestErr
		}
		if dns, ok := errors.AsType[*net.DNSError](requestErr); ok && dns.IsNotFound {
			return "", failure
		}
		if _, ok := errors.AsType[*net.OpError](requestErr); ok {
			failure.Transient = true
		}
		return "", failure
	}
	defer response.Body.Close()
	failure.HTTPStatus = response.StatusCode
	if seconds, parseErr := strconv.ParseInt(response.Header.Get("Retry-After"), 10, 64); parseErr == nil {
		if seconds > 0 && seconds <= int64((time.Duration(1<<63-1))/time.Second) {
			failure.RetryAfter = time.Duration(seconds) * time.Second
		}
	} else if until, parseErr := http.ParseTime(response.Header.Get("Retry-After")); parseErr == nil && until.After(time.Now()) {
		failure.RetryAfter = time.Until(until)
	}
	var envelope struct {
		Errno *int          `json:"errno"`
		List  []*FileDetail `json:"list"`
	}
	// SDK 在非 2xx 时不返回正文值；重新读取它已受限、可重读的响应副本即可分类。
	if requestErr != nil && response.Body != nil {
		if data, readErr := io.ReadAll(response.Body); readErr == nil && len(data) <= 65536 {
			body = string(data)
		}
	}
	parseErr := json.Unmarshal([]byte(body), &envelope)
	if envelope.Errno != nil {
		failure.Code = *envelope.Errno
	}
	failure.Risk = response.StatusCode == http.StatusTooManyRequests || failure.Code == 20012 || failure.Code == 31034
	failure.Unauthorized = response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden || isTokenErrno(int64(failure.Code))
	if failure.Risk || failure.Unauthorized {
		return "", failure
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		failure.Transient = failure.Code == 0 && (response.StatusCode == 502 || response.StatusCode == 503 || response.StatusCode == 504)
		return "", failure
	}
	if requestErr != nil || parseErr != nil || (response.Header.Get("Content-Encoding") != "" && response.Header.Get("Content-Encoding") != "identity") ||
		envelope.Errno == nil || failure.Code != 0 || len(envelope.List) != 1 || envelope.List[0] == nil {
		return "", failure
	}
	file := envelope.List[0]
	if file.IsDir != 0 || file.FsID != id || validation.DownloadProxyURL("url", file.Dlink) != nil {
		return "", failure
	}
	download, err := url.Parse(file.Dlink)
	if err != nil || download.User != nil || download.Fragment != "" {
		return "", failure
	}
	host := strings.ToLower(strings.TrimSuffix(download.Hostname(), "."))
	if host != "d.pcs.baidu.com" && host != "baidupcs.com" && !strings.HasSuffix(host, ".baidupcs.com") {
		return "", failure
	}
	separator := "?"
	if strings.Contains(file.Dlink, "?") {
		separator = "&"
	}
	return file.Dlink + separator + "access_token=" + url.QueryEscape(token), nil
}

func (c *Client) Mkdir(ctx context.Context, path string) error {
	if path == "" {
		return fmt.Errorf("路径不能为空")
	}
	// 如果 path 不以 / 开头，则加上 /。
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	// 将所有\转为/
	path = filepath.ToSlash(path)
	resp, r, err := c.client.FileuploadApi.Xpanfilecreate(ctx).AccessToken(c.getAccessToken()).Isdir(1).Path(path).Rtype(0).Execute()
	// 统一处理错误
	return c.handleError(err, r, resp)
}

func (c *Client) Del(ctx context.Context, pathes []string) error {
	// 将 pathes 转为 JSON
	newPathes := make([]string, 0)
	for _, path := range pathes {
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		// 将所有\转为/
		path = filepath.ToSlash(path)
		newPathes = append(newPathes, path)
	}
	fileList, err := json.Marshal(newPathes)
	if err != nil {
		return err
	}
	fileListStr := string(fileList)
	r, err := c.client.FilemanagerApi.Filemanagerdelete(ctx).AccessToken(c.getAccessToken()).Async(0).Filelist(fileListStr).Execute()
	// 统一处理错误
	return c.handleError(err, r, nil)
}

func CalculateChunkSizeByFileSize(fileSize int64) int64 {
	// <= 4 GB，4 MB 分片
	if fileSize <= 4*1024*1024*1024 {
		return 4 * 1024 * 1024
	}
	// <= 10 GB，16 MB 分片
	if fileSize <= 10*1024*1024*1024 {
		return 16 * 1024 * 1024
	}
	// <= 20 GB，32 MB 分片
	if fileSize <= 20*1024*1024*1024 {
		return 32 * 1024 * 1024
	}
	return 0
}

// 预上传
func (c *Client) preCreate(ctx context.Context, localPath string, remotePath string) (*openapiclient.Fileprecreateresponse, *helpers.FileChunkMD5Result, error) {
	stat, err := os.Stat(localPath)
	if err != nil {
		return nil, nil, fmt.Errorf("本地文件不存在")
	}
	size := stat.Size()
	chunkSize := CalculateChunkSizeByFileSize(size)
	if chunkSize <= 0 {
		return nil, nil, fmt.Errorf("文件大小超出最大支持范围")
	}
	// 计算文件的分片
	chunkMD5, err := helpers.CalculateFileChunkMD5(localPath, chunkSize)
	if err != nil {
		return nil, nil, fmt.Errorf("计算文件分片 MD5 失败")
	}
	// 将 ChunkMD5.ChunkMD5s 转为 JSON
	chunkMD5sJson, err := json.Marshal(chunkMD5.ChunkMD5s)
	if err != nil {
		return nil, nil, fmt.Errorf("将 ChunkMD5.ChunkMD5s 转为 JSON 失败")
	}
	chunkMD5s := string(chunkMD5sJson)
	chunkMD5.ChunkMD5sJsonStr = chunkMD5s
	req := c.client.FileuploadApi.Xpanfileprecreate(ctx).AccessToken(c.getAccessToken()).Path(remotePath).Size(int32(size)).Isdir(0).Autoinit(1).Rtype(2).BlockList(chunkMD5s)
	resp, r, err := req.Execute()
	// 统一处理错误
	if c.handleError(err, r, resp) != nil {
		return nil, nil, err
	}
	return &resp, chunkMD5, nil
}

// 上传文件
func (c *Client) Upload(ctx context.Context, localPath string, remotePath string) (*UploadResult, error) {
	// 预上传
	preResp, chunkMD5, err := c.preCreate(ctx, localPath, remotePath)
	if err != nil {
		return nil, fmt.Errorf("预上传失败：%w", err)
	}
	for _, seqNum := range *preResp.BlockList {
		// 提取文件分片
		tempFilePath, err := helpers.ExtractFileChunkToTemp(localPath, chunkMD5.ChunkSize, seqNum)
		if err != nil {
			return nil, fmt.Errorf("提取文件分片 %d 失败：%w", seqNum, err)
		}
		file, err := os.Open(tempFilePath)
		if err != nil {
			os.Remove(tempFilePath)
			return nil, fmt.Errorf("打开临时文件失败：%w", err)
		}
		// 上传分片
		uresp, ur, uerr := c.client.FileuploadApi.Pcssuperfile2(ctx).AccessToken(c.getAccessToken()).Partseq(fmt.Sprintf("%d", seqNum)).Path(remotePath).Uploadid(*preResp.Uploadid).Type_("tmpfile").File(file).Execute()
		if c.handleError(uerr, ur, uresp) != nil {
			// 关闭且删除分片
			file.Close()
			os.Remove(tempFilePath)
			return nil, fmt.Errorf("上传文件分片 %d 失败：%w", seqNum, uerr)
		}
		// 关闭且删除分片
		file.Close()
		os.Remove(tempFilePath)
	}
	// 创建文件
	resp, r, err := c.client.FileuploadApi.Xpanfilecreate(ctx).AccessToken(c.getAccessToken()).Path(remotePath).Isdir(0).Size(int32(chunkMD5.FileSize)).Uploadid(*preResp.Uploadid).BlockList(chunkMD5.ChunkMD5sJsonStr).Rtype(2).Execute()
	// 统一处理错误
	if c.handleError(err, r, resp) != nil {
		return nil, fmt.Errorf("创建文件失败：%w", err)
	}
	return &UploadResult{
		FsId:  resp.FsId,
		Md5:   resp.Md5,
		Mtime: resp.Mtime,
	}, nil
}

// 路径是否存在
func (c *Client) PathExists(ctx context.Context, path string) (bool, error) {
	if path == "" {
		return false, fmt.Errorf("路径不能为空")
	}
	_, err := c.GetFileList(ctx, path, 0, 1, 0, 1)
	if err != nil {
		return false, err
	}
	return true, nil
}

// 查询文件是否存在
func (c *Client) FileExists(ctx context.Context, path string) (*FileInfo, error) {
	if path == "" {
		return nil, fmt.Errorf("路径不能为空")
	}
	// 查询文件所在文件夹的列表，看文件是否存在
	parentPath := filepath.ToSlash(filepath.Dir(path))
	fileName := filepath.Base(path)
	start := 0
	for {
		fsList, err := c.GetFileList(ctx, parentPath, 0, 1, int32(start), 1000)
		if err != nil {
			return nil, err
		}
		for _, file := range fsList {
			if file.ServerFilename == fileName {
				return file, nil
			}
		}
		if len(fsList) < 1000 {
			break
		}
		start += 1000
	}
	return nil, nil
}

type ReNameItem struct {
	Path    string `json:"path"`
	NewName string `json:"newname"`
}

type MoveOrCopyItem struct {
	Path    string `json:"path"`
	Dest    string `json:"dest"`
	NewName string `json:"newname"`
}

// 重命名
// path：包含文件名的完整路径
// newName：新文件名
func (c *Client) Rename(ctx context.Context, path string, newName string) error {
	if path == "" {
		return fmt.Errorf("路径不能为空")
	}
	if newName == "" {
		return fmt.Errorf("旧文件名不能为空")
	}
	// 提取旧名字
	oldName := filepath.Base(path)
	if oldName == newName {
		return nil
	}
	// 构建请求参数
	fileList := []ReNameItem{
		{
			Path:    path,
			NewName: newName,
		},
	}
	fileListStr, err := json.Marshal(fileList)
	if err != nil {
		return fmt.Errorf("将 fileList 转为 JSON 失败：%w", err)
	}

	r, err := c.client.FilemanagerApi.Filemanagerrename(ctx).AccessToken(c.getAccessToken()).Async(0).Ondup("skip").Filelist(string(fileListStr)).Execute()
	// 统一处理错误
	return c.handleError(err, r, nil)
}

// 批量重命名
func (c *Client) RenameBatch(ctx context.Context, fileList []ReNameItem) error {
	if len(fileList) == 0 {
		return fmt.Errorf("文件列表不能为空")
	}
	fileListStr, err := json.Marshal(fileList)
	if err != nil {
		return fmt.Errorf("将 fileList 转为 JSON 失败：%w", err)
	}

	r, err := c.client.FilemanagerApi.Filemanagerrename(ctx).AccessToken(c.getAccessToken()).Async(0).Ondup("skip").Filelist(string(fileListStr)).Execute()
	// 统一处理错误
	return c.handleError(err, r, nil)
}

// 移动
// 如果 newName 不等于旧文件名，则会移动并改名
// path：包含文件名的完整路径
// newPath：新路径，不包含文件名
func (c *Client) Move(ctx context.Context, path string, newPath string, newName string) error {
	if path == "" {
		return fmt.Errorf("路径不能为空")
	}
	if newName == "" {
		return fmt.Errorf("旧文件名不能为空")
	}
	// 提取旧名字
	oldName := filepath.Base(path)
	if oldName == newName {
		return nil
	}
	// 构建请求参数
	fileList := []MoveOrCopyItem{
		{
			Path:    path,
			Dest:    newPath,
			NewName: newName,
		},
	}
	fileListStr, err := json.Marshal(fileList)
	if err != nil {
		return fmt.Errorf("将 fileList 转为 JSON 失败：%w", err)
	}

	resp, rerr := c.client.FilemanagerApi.Filemanagermove(ctx).AccessToken(c.getAccessToken()).Async(0).Ondup("skip").Filelist(string(fileListStr)).Execute()
	return c.handleError(rerr, resp, nil)
}

// 批量移动
func (c *Client) MoveBatch(ctx context.Context, fileList []MoveOrCopyItem) error {
	if len(fileList) == 0 {
		return fmt.Errorf("文件列表不能为空")
	}
	newFileList := make([]MoveOrCopyItem, 0)
	// 检查 fileList，如果 path 和 dest 不以 / 开头，则在开头添加 /。
	for _, item := range fileList {
		if !strings.HasPrefix(item.Path, "/") {
			item.Path = "/" + item.Path
		}
		if !strings.HasPrefix(item.Dest, "/") {
			item.Dest = "/" + item.Dest
		}
		newFileList = append(newFileList, item)
	}
	fileListStr, err := json.Marshal(newFileList)
	if err != nil {
		return fmt.Errorf("将 fileList 转为 JSON 失败：%w", err)
	}
	helpers.BaiduPanLog.Debugf("移动文件列表：%s", string(fileListStr))

	resp, rerr := c.client.FilemanagerApi.Filemanagermove(ctx).AccessToken(c.getAccessToken()).Async(0).Ondup("skip").Filelist(string(fileListStr)).Execute()
	return c.handleError(rerr, resp, nil)
}

// 复制
// path：包含文件名的完整路径
// newPath：新路径，不包含文件名
func (c *Client) Copy(ctx context.Context, path string, newPath string) error {
	if path == "" {
		return fmt.Errorf("路径不能为空")
	}
	if newPath == "" {
		return fmt.Errorf("新路径不能为空")
	}
	// 提取旧名字
	oldName := filepath.Base(path)
	// 构建请求参数
	fileList := []MoveOrCopyItem{
		{
			Path:    path,
			Dest:    newPath,
			NewName: oldName,
		},
	}
	fileListStr, err := json.Marshal(fileList)
	if err != nil {
		return fmt.Errorf("将 fileList 转为 JSON 失败：%w", err)
	}

	resp, rerr := c.client.FilemanagerApi.Filemanagercopy(ctx).AccessToken(c.getAccessToken()).Async(0).Ondup("skip").Filelist(string(fileListStr)).Execute()
	return c.handleError(rerr, resp, nil)
}

// 批量复制
func (c *Client) CopyBatch(ctx context.Context, fileList []MoveOrCopyItem) error {
	if len(fileList) == 0 {
		return fmt.Errorf("文件列表不能为空")
	}
	fileListStr, err := json.Marshal(fileList)
	if err != nil {
		return fmt.Errorf("将 fileList 转为 JSON 失败：%w", err)
	}

	resp, rerr := c.client.FilemanagerApi.Filemanagercopy(ctx).AccessToken(c.getAccessToken()).Async(0).Ondup("skip").Filelist(string(fileListStr)).Execute()
	return c.handleError(rerr, resp, nil)
}
