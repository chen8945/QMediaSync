package v115open

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"qmediasync/internal/helpers"
)

// TokenInvalidEvent 表示 115 开放平台 refresh_token 失效事件，携带触发该次请求的凭据快照。
type TokenInvalidEvent struct {
	AccountID    uint
	Reason       string
	Token        string
	RefreshToken string
}

// TokenInvalidHandler 同步处理 115 访问凭证失效事件。
type TokenInvalidHandler func(event TokenInvalidEvent) error

type tokenInvalidHandlerBox struct {
	fn TokenInvalidHandler
}

var tokenInvalidHandler atomic.Pointer[tokenInvalidHandlerBox]

// SetTokenInvalidCallback 注册 115 访问凭证失效后的同步回调；传 nil 清除回调。
func SetTokenInvalidCallback(fn TokenInvalidHandler) {
	if fn == nil {
		tokenInvalidHandler.Store(nil)
		return
	}
	tokenInvalidHandler.Store(&tokenInvalidHandlerBox{fn: fn})
}

func notifyTokenInvalid(event TokenInvalidEvent) {
	box := tokenInvalidHandler.Load()
	if box == nil || box.fn == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil && helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("115 访问凭证失效回调执行时发生 panic：%v", r)
		}
	}()
	if err := box.fn(event); err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("115 访问凭证失效回调返回错误：账号=%d，原因=%q", event.AccountID, helpers.SafeLogError(err, event.Token, event.RefreshToken))
	}
}

type QrCodeScanStatus int // 二维码扫码状态
const (
	QrCodeScanStatusExpired    QrCodeScanStatus = 5 // 已过期
	QrCodeScanStatusNotScanned QrCodeScanStatus = 2 // 未扫码
	QrCodeScanStatusScanned    QrCodeScanStatus = 3 // 已扫码
	QrCodeScanStatusConfirmed  QrCodeScanStatus = 4 // 已确认
)

type QrCodeData struct {
	Uid    string `json:"uid"`
	Time   int64  `json:"time"`
	Sign   string `json:"sign"`
	Qrcode string `json:"qrcode"`
}

type QrCodeDataReturn struct {
	QrCodeData
	CodeVerifier string `json:"code_verifier"` // 用于开放平台登录
}

type QrCodeStatus struct {
	Msg    string `json:"msg"`
	Status int    `json:"status"` // 1. 已扫码，待确认；2. 已确认，结束轮询。
}

type TokenData struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

// 获取 115 开放平台登录二维码
// POST https://passportapi.115.com/open/authDeviceCode
func (c *OpenClient) GetQrCode() (*QrCodeDataReturn, error) {
	credentials := c.credentialSnapshot()
	data := make(map[string]string)
	codeVerifier := helpers.RandStr(64)
	data["client_id"] = credentials.appID
	data["code_challenge"] = GenCodeChallenge(codeVerifier)
	data["code_challenge_method"] = "sha256"
	req := newOpenAPIRequest(http.MethodPost).setFormData(data)
	qrData := StructOrArray[QrCodeData]{}
	_, respData, err := c.doRequest("https://passportapi.115.com/open/authDeviceCode", req, MakeRequestConfig(0, 0, 0))
	if err != nil {
		return nil, err
	}
	if respData.State != 1 || respData.Code != 0 || respData.Errno != 0 {
		err := helpers.WithLogSecrets(NewOpenAPIResponseError(respData.Code, respData.Errno, respData.Message, respData.Error, "获取 115 开放平台授权二维码失败"), requestLogSecrets(req)...)
		helpers.V115Log.Errorf("获取 115 开放平台授权二维码失败，state=%d，code=%d，errno=%d，原因=%q", respData.State, respData.Code, respData.Errno, helpers.SafeLogError(err))
		return nil, err
	}
	// 解析 respData.Data
	if err := qrData.UnmarshalJSON(respData.Data); err != nil || qrData.Value == nil {
		// 获取二维码失败
		helpers.V115Log.Errorf("获取二维码失败：响应数据格式无效")
		return nil, fmt.Errorf("获取二维码失败")
	}
	var returnData QrCodeDataReturn
	returnData.CodeVerifier = codeVerifier
	returnData.QrCodeData = *qrData.Value
	return &returnData, nil
}

// 查询扫码状态
// GET https://qrcodeapi.115.com/get/status/
// body: {"uid": "", time: 0, sign: ""}
func (c *OpenClient) QrCodeScanStatus(codeData *QrCodeData) (QrCodeScanStatus, error) {
	data := make(map[string]string)
	data["uid"] = codeData.Uid
	data["time"] = fmt.Sprint(codeData.Time)
	data["sign"] = codeData.Sign
	req := newOpenAPIRequest(http.MethodGet).setQueryParams(data)
	_, respData, err := c.doRequest("https://qrcodeapi.115.com/get/status/", req, MakeRequestConfig(1, 1, 60), codeData.Uid, codeData.Sign)
	if err != nil {
		return QrCodeScanStatusExpired, err
	}
	if respData.State != 1 || respData.Code != 0 || respData.Errno != 0 {
		err := helpers.WithLogSecrets(NewOpenAPIResponseError(respData.Code, respData.Errno, respData.Message, respData.Error, "获取二维码状态失败"), requestLogSecrets(req)...)
		helpers.V115Log.Errorf("获取二维码状态失败，state=%d，code=%d，errno=%d，原因=%q", respData.State, respData.Code, respData.Errno, helpers.SafeLogError(err))
		return QrCodeScanStatusExpired, err
	}
	qrStatusData := StructOrArray[QrCodeStatus]{}
	if err := qrStatusData.UnmarshalJSON(respData.Data); err != nil || qrStatusData.Value == nil {
		helpers.V115Log.Errorf("获取二维码状态失败：响应数据格式无效")
		return QrCodeScanStatusExpired, fmt.Errorf("获取二维码状态失败")
	}
	qrCodeStatus := qrStatusData.Value
	if qrCodeStatus.Status == 0 {
		return QrCodeScanStatusNotScanned, nil
	}
	if qrCodeStatus.Status == 1 {
		helpers.V115Log.Info("二维码已扫码，待确认")
		return QrCodeScanStatusScanned, nil
	}
	if qrCodeStatus.Status == 2 {
		helpers.V115Log.Info("二维码已确认")
		return QrCodeScanStatusConfirmed, nil
	}
	return QrCodeScanStatusExpired, nil
}

func (s QrCodeScanStatus) String() string {
	switch s {
	case QrCodeScanStatusNotScanned:
		return "waiting"
	case QrCodeScanStatusScanned:
		return "scanned"
	case QrCodeScanStatusConfirmed:
		return "confirmed"
	default:
		return "expired"
	}
}

func (s QrCodeScanStatus) Tip() string {
	switch s {
	case QrCodeScanStatusNotScanned:
		return "等待扫码"
	case QrCodeScanStatusScanned:
		return "已扫码，请在 115 客户端确认"
	case QrCodeScanStatusConfirmed:
		return "授权成功"
	default:
		return "二维码已过期"
	}
}

// 获取 115 开放平台 Token
// 用于自动登录 115 开放平台
// POST https://passportapi.115.com/open/deviceCodeToToken
func (c *OpenClient) GetToken(codeData *QrCodeDataReturn) (*TokenData, error) {
	data := make(map[string]string)
	data["uid"] = codeData.Uid
	data["code_verifier"] = codeData.CodeVerifier
	req := newOpenAPIRequest(http.MethodPost).setFormData(data)
	_, respData, err := c.doRequest("https://passportapi.115.com/open/deviceCodeToToken", req, MakeRequestConfig(0, 0, 0), codeData.Uid, codeData.CodeVerifier)
	if err != nil {
		return nil, err
	}
	if respData.State != 1 || respData.Code != 0 || respData.Errno != 0 {
		err := helpers.WithLogSecrets(NewOpenAPIResponseError(respData.Code, respData.Errno, respData.Message, respData.Error, "获取访问凭证失败"), requestLogSecrets(req)...)
		helpers.V115Log.Errorf("获取访问凭证失败，state=%d，code=%d，errno=%d，原因=%q", respData.State, respData.Code, respData.Errno, helpers.SafeLogError(err))
		return nil, err
	}
	tokenDataOrArray := StructOrArray[TokenData]{}
	if err := tokenDataOrArray.UnmarshalJSON(respData.Data); err != nil || tokenDataOrArray.Value == nil {
		helpers.V115Log.Errorf("获取访问凭证失败：响应数据格式无效")
		return nil, fmt.Errorf("获取访问凭证失败")
	}
	tokenData := tokenDataOrArray.Value
	helpers.V115Log.Infof("115 开放平台获取访问凭证成功")
	// 给客户端设置新的 Token
	c.SetAuthToken(tokenData.AccessToken, tokenData.RefreshToken)
	return tokenData, nil
}

// 刷新访问凭证的请求内重试与已派发取消宽限参数；使用变量便于测试缩短等待。
// 宽限需显著小于 App.Stop() 给全部定时任务的 5 秒收尾总预算，为写库留出余量。
var (
	refreshTokenRetryCount    = 5
	refreshTokenRetryDelay    = 10 * time.Second
	refreshTokenDispatchGrace = 3 * time.Second
)

// RefreshToken 刷新 115 开放平台的 access_token。
// https://passportapi.115.com/open/refreshToken
func (c *OpenClient) RefreshToken(refreshToken string) (*TokenData, error) {
	return c.RefreshTokenContext(context.Background(), refreshToken)
}

// RefreshTokenContext 支持调用取消的 115 开放平台访问凭证刷新入口。
func (c *OpenClient) RefreshTokenContext(ctx context.Context, refreshToken string) (*TokenData, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	credentials := c.credentialSnapshot()
	if refreshToken == "" {
		refreshToken = credentials.refreshToken
	}
	expectedAccessToken := credentials.accessToken
	expectedRefreshToken := refreshToken
	data := make(map[string]string)
	data["refresh_token"] = refreshToken
	req := newOpenAPIRequest(http.MethodPost).setContext(ctx).setFormData(data)
	refreshConfig := &RequestConfig{
		MaxRetries:           refreshTokenRetryCount,
		RetryDelay:           refreshTokenRetryDelay,
		Timeout:              300 * time.Second,
		DispatchGraceTimeout: refreshTokenDispatchGrace,
	}
	_, respData, err := c.doRequest("https://passportapi.115.com/open/refreshToken", req, refreshConfig, expectedAccessToken, expectedRefreshToken)
	if err != nil {
		refreshErr := err
		if respData != nil && (respData.Code != 0 || respData.Errno != 0) {
			refreshErr = NewOpenAPIResponseError(respData.Code, respData.Errno, respData.Message, respData.Error, "115 开放平台刷新访问凭证失败")
		}
		refreshErr = helpers.WithLogSecrets(refreshErr, requestLogSecrets(req)...)
		if IsRefreshTokenDead(refreshErr) {
			c.setAuthTokenIfCurrent(expectedAccessToken, expectedRefreshToken, "", "")
			helpers.AppLogger.Errorf("115 开放平台刷新访问凭证失败，原因=%q，错误类型=%T",
				helpers.SafeLogError(refreshErr), refreshErr)
			// refresh_token 已无法使用，清空 Token，让用户重新授权
			notifyTokenInvalid(TokenInvalidEvent{
				AccountID:    c.AccountId,
				Reason:       helpers.SafeLogError(refreshErr),
				Token:        expectedAccessToken,
				RefreshToken: expectedRefreshToken,
			})
			return nil, refreshErr
		}
		// 网络错误或可重试的业务失败（频控、40140121 等）保留凭据，等待下一轮定时刷新
		helpers.AppLogger.Errorf("115 开放平台刷新访问凭证失败，保留凭据等待下轮重试，原因=%q，错误类型=%T",
			helpers.SafeLogError(refreshErr), refreshErr)
		return nil, refreshErr
	}
	if respData.State != 1 || respData.Code != 0 || respData.Errno != 0 {
		// 无错误码的失败响应按可重试处理，保留凭据等待下一轮定时刷新
		refreshErr := helpers.WithLogSecrets(NewOpenAPIResponseError(respData.Code, respData.Errno, respData.Message, respData.Error, "115 开放平台刷新访问凭证失败"), requestLogSecrets(req)...)
		helpers.AppLogger.Errorf("115 开放平台刷新访问凭证失败，保留凭据等待下轮重试，原因=%q，错误类型=%T",
			helpers.SafeLogError(refreshErr), refreshErr)
		return nil, refreshErr
	}
	tokenDataOrArray := StructOrArray[TokenData]{}
	if err := tokenDataOrArray.UnmarshalJSON(respData.Data); err != nil || tokenDataOrArray.Value == nil {
		helpers.AppLogger.Errorf("115 获取访问凭证失败：响应数据格式无效")
		return nil, fmt.Errorf("115 获取访问凭证失败")
	}
	tokenData := tokenDataOrArray.Value
	helpers.AppLogger.Debugf("115 开放平台刷新访问凭证成功")
	// 仅当客户端仍持有发起刷新时的凭据快照时写入新 Token，避免覆盖并发重授权或更新后的凭据。
	c.setAuthTokenIfCurrent(expectedAccessToken, expectedRefreshToken, tokenData.AccessToken, tokenData.RefreshToken)
	// 通知修改数据库
	return tokenData, nil
}
