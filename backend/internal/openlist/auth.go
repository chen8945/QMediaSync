package openlist

import (
	"fmt"
	"net/http"
	"sync/atomic"

	"qmediasync/internal/helpers"
)

type TokenData struct {
	Token string `json:"token"`
}

// TokenSaveEvent 携带登录开始前的配置，供账号层条件保存；不得记录其中的凭据。
type TokenSaveEvent struct {
	AccountID     uint
	BaseURL       string
	Username      string
	Password      string
	PreviousToken string
	Token         string
}

// TokenSaveHandler 同步持久化 OpenList 登录后获取的新访问凭证。
type TokenSaveHandler func(event TokenSaveEvent) error

type tokenSaveHandlerBox struct {
	fn TokenSaveHandler
}

var tokenSaveHandler atomic.Pointer[tokenSaveHandlerBox]

// SetTokenSaveCallback 注册 OpenList 访问凭证保存同步回调；传 nil 清除回调。
func SetTokenSaveCallback(fn TokenSaveHandler) {
	if fn == nil {
		tokenSaveHandler.Store(nil)
		return
	}
	tokenSaveHandler.Store(&tokenSaveHandlerBox{fn: fn})
}

func notifyTokenSave(event TokenSaveEvent) {
	box := tokenSaveHandler.Load()
	if box == nil || box.fn == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil && helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("OpenList 访问凭证保存回调执行时发生 panic：%v", r)
		}
	}()
	if err := box.fn(event); err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("OpenList 访问凭证保存回调返回错误：账号=%d，原因=%q", event.AccountID, helpers.SafeLogError(err, event.Password, event.PreviousToken, event.Token))
	}
}

// GetToken 获取开放平台 Token，用于自动登录开放平台（POST /api/auth/login）。
func (c *Client) GetToken() (*TokenData, error) {
	return c.getToken(c.snapshot())
}

func (c *Client) getToken(state clientState) (*TokenData, error) {
	type tokenReq struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	reqData := &tokenReq{
		Username: state.username,
		Password: state.password,
	}
	var result Resp[TokenData]
	req := &openlistRequest{
		method:   http.MethodPost,
		jsonBody: reqData,
		result:   &result,
	}
	_, err := c.doRequestWithState("/api/auth/login", req, MakeRequestConfig(0, 1, 5), state)
	if err != nil {
		return nil, err
	}
	tokenData := result.Data
	if helpers.OpenListLog != nil {
		helpers.OpenListLog.Infof("OpenList 获取访问凭证成功，账号=%d，用户名=%q", state.accountID, helpers.RedactSensitiveLog(state.username, state.password, state.accessToken, tokenData.Token))
	}
	if c.snapshot() == state && state.accountID != 0 {
		// 同步保存不持有客户端锁；数据库必须继续比较登录前的原始配置。
		notifyTokenSave(TokenSaveEvent{
			AccountID:     state.accountID,
			BaseURL:       state.baseURL,
			Username:      state.username,
			Password:      state.password,
			PreviousToken: state.accessToken,
			Token:         tokenData.Token,
		})
	}
	// 回调期间也可能保存新配置，必须在回调结束后再次原子比较。
	c.stateMu.Lock()
	current := c.snapshotLocked()
	if current == state {
		c.AccessToken = tokenData.Token
	} else if current.sameLogin(state) && current.accessToken != "" {
		tokenData.Token = current.accessToken
	}
	c.stateMu.Unlock()
	return &tokenData, nil
}

type UserInfoResp struct {
	ID       uint   `json:"id"`
	Username string `json:"username"`
}
type RespWrapper struct {
	Code    int          `json:"code"`
	Message string       `json:"message"`
	Data    UserInfoResp `json:"data"`
}

// GetUserInfo 验证提供的 Token 是否有效。
// 通过调用用户信息接口来验证 Token，并返回用户名和用户 ID。
func (c *Client) GetUserInfo(token string) (*UserInfoResp, error) {
	var result RespWrapper
	headers := http.Header{}
	if token != "" {
		headers.Set("Authorization", token)
	}
	req := &openlistRequest{
		method:  http.MethodGet,
		headers: headers,
		result:  &result,
	}
	_, err := c.doRequest("/api/me", req, MakeRequestConfig(1, 1, 5))
	if err != nil {
		return nil, err
	}
	if result.Code != http.StatusOK {
		return nil, fmt.Errorf("Token 验证失败：%s", result.Message)
	}
	return &result.Data, nil
}
