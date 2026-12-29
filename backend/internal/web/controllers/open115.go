package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"qmediasync/internal/cloud/clients"
	v115auth "qmediasync/internal/cloud/v115/auth"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/playback"
	"qmediasync/internal/validation"
	"qmediasync/internal/web/requests"

	"github.com/gin-gonic/gin"
)

type v115StatusResp struct {
	UserId      json.Number `json:"user_id"`
	Username    string      `json:"username"`
	UsedSpace   int64       `json:"used_space"`
	TotalSpace  int64       `json:"total_space"`
	MemberLevel string      `json:"member_level"`
	ExpireTime  string      `json:"expire_time"`
}

// Get115Status 查询 115 账号状态。
func Get115Status(c *gin.Context) {
	var req requests.AccountIDRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "参数错误", Cause: err})
		return
	}
	if err := req.Validate(); err != nil {
		writeAccountValidationError(c, err)
		return
	}
	account, err := models.ReadAccount(c.Request.Context(), req.AccountID)
	if err != nil {
		writeAccountLookupError(c, err)
		return
	}
	if account.SourceType != models.SourceType115 {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "当前账号不是 115 网盘账号"})
		return
	}
	client := clients.Get115Client(account)
	var resp v115StatusResp
	// 获取用户信息
	userInfo, err := client.UserInfo()
	if err != nil {
		writeCloudUpstreamError(c, err, "获取 115 用户信息失败", account.Token, account.RefreshToken)
		return
	}
	resp.UserId = userInfo.UserId
	resp.Username = userInfo.UserName
	resp.UsedSpace = userInfo.RtSpaceInfo.AllUse.Size
	resp.TotalSpace = userInfo.RtSpaceInfo.AllTotal.Size
	resp.MemberLevel = userInfo.VipInfo.LevelName
	if userInfo.VipInfo.Expire > 0 {
		resp.ExpireTime = time.Unix(userInfo.VipInfo.Expire, 0).Format("2006-01-02 15:04:05")
	} else {
		resp.ExpireTime = "未开通会员"
	}
	// 返回状态信息
	httpapi.Success(c, http.StatusOK, resp, "获取 115 状态成功")
}

const (
	v115URLCacheModeDirect = playback.ModeDirect
	v115URLCacheModeProxy  = playback.ModeProxy

	v115URLValidityCheckMaxWait = time.Duration(models.MaxURLValidityCheckTimeoutSeconds) * time.Second
)

func v115URLPlaybackMode(force int, localProxy int) string {
	if force == 0 && localProxy == 1 {
		return v115URLCacheModeProxy
	}
	return v115URLCacheModeDirect
}

// 115 直链的 f=1 要求 CDN 请求复用生成链接时完全一致的 User-Agent。
// 因此有效 UA 同时用于生成链接、缓存隔离和 HEAD 有效性检查；f=3 还要求保留 Cookie。
func v115EffectiveUA(force int, localProxy int, requestUA string) string {
	if v115URLPlaybackMode(force, localProxy) == v115URLCacheModeProxy {
		return v115open.DEFAULTUA
	}
	return requestUA
}

func v115URLCacheKey(pickCode string, force int, localProxy int, requestUA string) string {
	mode := v115URLPlaybackMode(force, localProxy)
	ua := v115EffectiveUA(force, localProxy, requestUA)
	return fmt.Sprintf("115url:%s, mode=%s, ua=%s", pickCode, mode, ua)
}

func v115URLValidityCheckTimeout(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		timeout = time.Duration(models.DefaultURLValidityCheckTimeoutSeconds) * time.Second
	}
	if timeout > v115URLValidityCheckMaxWait {
		return v115URLValidityCheckMaxWait
	}
	return timeout
}

// Get115UrlByPickCode 查询 115 直链并重定向，底层统一经 playback.DirectLinkService 执行防惊群解析与缓存。
func Get115UrlByPickCode(c *gin.Context) {
	var req playback.RemoteFileURLRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "参数错误", Cause: err})
		return
	}
	if err := req.Validate(); err != nil {
		writeAccountValidationError(c, err)
		return
	}

	originURL := *c.Request.URL
	originURL.Scheme, originURL.Host = httpapi.RequestScheme(c), c.Request.Host
	directReq := playback.DirectLinkRequest{
		SourceType:  models.SourceType115,
		UserID:      req.UserID,
		FileKey:     req.PickCode,
		UserAgent:   c.Request.UserAgent(),
		ForceDirect: req.Force == 1,
		OriginURL:   originURL.String(),
	}
	link, err := activeDirectLinkService().Resolve(c.Request.Context(), directReq)
	if err != nil {
		writeDirectLinkResolveError(c, directReq, err, "获取 115 下载链接失败")
		return
	}

	fileName := helpers.URLFileName(link.URL)
	if link.NeedsProxy {
		if link.FromCache {
			helpers.AppLogger.Infof("命中 115 缓存并通过本地代理访问：文件=%q，PickCode=%s，UA=%q", fileName, req.PickCode, link.UserAgent)
		} else {
			helpers.AppLogger.Debugf("通过本地代理访问 115 下载链接：文件=%q，PickCode=%s，UA=%q", fileName, req.PickCode, link.UserAgent)
		}
		proxyUrl := fmt.Sprintf("/proxy-115?url=%s", url.QueryEscape(link.URL))
		c.Redirect(http.StatusFound, proxyUrl)
		return
	}
	if link.FromCache {
		helpers.AppLogger.Infof("命中 115 缓存并直链跳转：文件=%q，PickCode=%s，UA=%q，状态码=%d", fileName, req.PickCode, link.UserAgent, http.StatusFound)
	} else {
		helpers.AppLogger.Debugf("115 直链跳转：文件=%q，PickCode=%s，UA=%q，状态码=%d", fileName, req.PickCode, link.UserAgent, http.StatusFound)
	}
	c.Redirect(http.StatusFound, link.URL)
}

// GetLoginQrCodeOpen 获取 115 开放平台登录二维码。
func GetLoginQrCodeOpen(c *gin.Context) {
	var req requests.QRCodeOpenRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "参数错误", Cause: err})
		return
	}
	if err := req.Validate(); err != nil {
		writeAccountValidationError(c, err)
		return
	}
	account, err := models.ReadAccount(c.Request.Context(), req.AccountID)
	if err != nil {
		writeAccountLookupError(c, err)
		return
	}
	source, client, err := getV115AuthorizationTarget(account, req.AuthorizationID)
	if err != nil {
		writeAccountPersistenceError(c, err, "授权来源不正确")
		return
	}
	if source.Provider != v115auth.ProviderOfficialPKCE {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "当前账号不是官方 PKCE 授权来源"})
		return
	}
	qrCodeData, err := client.GetQrCode()
	if err != nil {
		writeCloudUpstreamError(c, err, "获取二维码失败", account.Token, account.RefreshToken)
		return
	}
	saveOpen115AuthState(req.AccountID, qrCodeData, strings.TrimSpace(req.AuthorizationID))
	httpapi.Success(c, http.StatusOK, gin.H{
		"uid":     qrCodeData.Uid,
		"time":    qrCodeData.Time,
		"sign":    qrCodeData.Sign,
		"qrcode":  qrCodeData.Qrcode,
		"expires": 300,
	}, "获取二维码成功")
}

// GetQrCodeStatus 查询二维码扫码状态
func GetQrCodeStatus(c *gin.Context) {
	var req requests.QRCodeStatusRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "参数错误", Cause: err})
		return
	}
	if err := req.Validate(); err != nil {
		writeAccountValidationError(c, err)
		return
	}
	state, ok := getOpen115AuthState(req.AccountID, req.UID)
	if !ok {
		httpapi.Failure(c, http.StatusNotFound, httpapi.Error{Code: "AUTHORIZATION_STATE_NOT_FOUND", Message: "二维码授权状态不存在或已过期"})
		return
	}
	if strings.TrimSpace(req.AuthorizationID) != state.AuthorizationID {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "AUTHORIZATION_MISMATCH", Message: "二维码授权会话不匹配"})
		return
	}
	account, err := models.ReadAccount(c.Request.Context(), req.AccountID)
	if err != nil {
		writeAccountLookupError(c, err)
		return
	}
	source, client, err := getV115AuthorizationTarget(account, state.AuthorizationID)
	if err != nil {
		writeAccountPersistenceError(c, err, "授权来源不正确")
		return
	}
	status, err := client.QrCodeScanStatus(&state.CodeData.QrCodeData)
	if err != nil {
		writeCloudUpstreamError(c, err, "获取二维码状态失败", account.Token, account.RefreshToken)
		return
	}
	setOpen115AuthLastStatus(req.AccountID, req.UID, status)
	if status != v115open.QrCodeScanStatusConfirmed {
		httpapi.Success(c, http.StatusOK, gin.H{"status": status.String(), "tip": status.Tip()}, "")
		return
	}
	if !markOpen115AuthTokenSaving(req.AccountID, req.UID) {
		httpapi.Success(c, http.StatusOK, gin.H{"status": "confirmed", "tip": "授权处理中"}, "")
		return
	}
	openToken, err := client.GetToken(state.CodeData)
	if err != nil || openToken == nil {
		resetOpen115AuthTokenSaving(req.AccountID, req.UID)
		writeCloudUpstreamError(c, err, "获取 Token 失败", account.Token, account.RefreshToken)
		return
	}
	userInfo, err := client.UserInfo()
	if err != nil {
		resetOpen115AuthTokenSaving(req.AccountID, req.UID)
		writeCloudUpstreamError(c, err, "获取 115 用户信息失败", account.Token, account.RefreshToken, openToken.AccessToken, openToken.RefreshToken)
		return
	}
	if !commitOpen115AuthState(req.AccountID, req.UID, func() bool {
		return save115AuthorizationWithUserInfo(c, account, source, state.AuthorizationID, *openToken, *userInfo)
	}) {
		resetOpen115AuthTokenSaving(req.AccountID, req.UID)
		if !c.Writer.Written() {
			httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "AUTHORIZATION_INACTIVE", Message: "二维码授权状态不存在或已取消"})
		}
		return
	}
	httpapi.Success(c, http.StatusOK, gin.H{"status": "confirmed", "tip": "授权成功"}, "")
}

type OAuthURLResponse struct {
	AuthURL   string `json:"auth_url"`
	State     string `json:"state,omitempty"`
	Polling   bool   `json:"polling"`
	ExpiresIn int64  `json:"expires_in,omitempty"`
}

// 生成并返回 115 OAuth 登录地址
func GetOAuthUrl(c *gin.Context) {
	var req requests.OAuthURLRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "参数错误", Cause: err})
		return
	}
	if err := req.Validate(); err != nil {
		writeAccountValidationError(c, err)
		return
	}
	account, err := models.ReadAccount(c.Request.Context(), req.AccountID)
	if err != nil {
		writeAccountLookupError(c, err)
		return
	}
	authorizationID := strings.TrimSpace(req.AuthorizationID)
	source, _, err := getV115AuthorizationTarget(account, authorizationID)
	if err != nil {
		writeAccountPersistenceError(c, err, "授权来源不正确")
		return
	}
	if source.SourceType != v115auth.SourceTypeBuiltInRelay && source.SourceType != v115auth.SourceTypeThirdPartyService {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "当前账号不是网页授权来源"})
		return
	}
	provider, ok := v115auth.GetOAuthProvider(source.Provider)
	if !ok {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "不支持的 115 网页授权服务"})
		return
	}
	result, err := provider.BuildAuth(c.Request.Context(), v115auth.OAuthURLRequest{
		AccountID:       account.ID,
		AppID:           source.AppID,
		RedirectURL:     req.RedirectURL,
		Provider:        source.Provider,
		AuthorizationID: authorizationID,
		Source:          source,
	})
	if err != nil {
		if source.SourceType == v115auth.SourceTypeBuiltInRelay && helpers.OAuthRelayEncryptionKey == "" {
			httpapi.Failure(c, http.StatusServiceUnavailable, httpapi.Error{Code: "OAUTH_RELAY_UNAVAILABLE", Message: "OAuth 中转未配置 OAUTH_RELAY_ENCRYPTION_KEY", Cause: err})
			return
		}
		writeCloudUpstreamError(c, err, "生成 OAuth 登录地址失败", account.Token, account.RefreshToken)
		return
	}
	httpapi.Success(c, http.StatusOK, OAuthURLResponse{
		AuthURL:   result.AuthURL,
		State:     result.State,
		Polling:   result.Polling,
		ExpiresIn: result.ExpiresIn,
	}, "获取 115 OAuth 登录地址成功")
}

func ConfirmOAuthCode(c *gin.Context) {
	var req requests.OAuthConfirmRequest
	if err := c.ShouldBind(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "参数错误", Cause: err})
		return
	}
	if err := req.Validate(); err != nil {
		writeAccountValidationError(c, err)
		return
	}
	account, err := models.ReadAccount(c.Request.Context(), req.AccountID)
	if err != nil {
		writeAccountLookupError(c, err)
		return
	}
	payload := req.Payload
	if payload == nil {
		payload = map[string]string{}
	}
	if req.Data != "" {
		payload["data"] = req.Data
	}
	authorizationID := strings.TrimSpace(req.AuthorizationID)
	if callbackAuthorizationID := strings.TrimSpace(payload["authorization_id"]); callbackAuthorizationID != "" {
		if authorizationID != "" && authorizationID != callbackAuthorizationID {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "AUTHORIZATION_MISMATCH", Message: "OAuth 授权会话不匹配"})
			return
		}
		authorizationID = callbackAuthorizationID
	}
	source, _, err := getV115AuthorizationTarget(account, authorizationID)
	if err != nil {
		writeAccountPersistenceError(c, err, "授权来源不正确")
		return
	}
	if source.SourceType != v115auth.SourceTypeBuiltInRelay && source.SourceType != v115auth.SourceTypeThirdPartyService {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "当前账号不是网页授权来源"})
		return
	}
	provider, ok := v115auth.GetOAuthProvider(source.Provider)
	if !ok {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "不支持的 115 网页授权服务"})
		return
	}
	if authorizationID != "" {
		payload["authorization_id"] = authorizationID
	}
	token, err := provider.Confirm(c.Request.Context(), payload)
	if err != nil {
		writeCloudUpstreamError(c, err, "确认 OAuth 登录失败", account.Token, account.RefreshToken, req.Data)
		return
	}
	if !token.Done {
		httpapi.Success(c, http.StatusOK, nil, "授权处理中")
		return
	}
	if !save115OAuthToken(c, account, source, authorizationID, token, "") {
		return
	}
	httpapi.Success(c, http.StatusOK, nil, "OAuth 登录已确认")
}

func GetOAuthStatus(c *gin.Context) {
	var req requests.OAuthStatusRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "参数错误", Cause: err})
		return
	}
	if err := req.Validate(); err != nil {
		writeAccountValidationError(c, err)
		return
	}
	account, err := models.ReadAccount(c.Request.Context(), req.AccountID)
	if err != nil {
		writeAccountLookupError(c, err)
		return
	}
	if account.SourceType != models.SourceType115 {
		writeAccountValidationError(c, validation.New("account_id", "当前账号不是 115 网盘账号"))
		return
	}
	oauthState, ok := v115auth.GetOAuthStateForAccount(req.State, account.ID)
	if !ok {
		httpapi.Failure(c, http.StatusNotFound, httpapi.Error{Code: "AUTHORIZATION_STATE_NOT_FOUND", Message: "授权状态不存在或已过期"})
		return
	}
	authorizationID := strings.TrimSpace(req.AuthorizationID)
	if oauthState.AuthorizationID != "" {
		if authorizationID != "" && authorizationID != oauthState.AuthorizationID {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "AUTHORIZATION_MISMATCH", Message: "OAuth 授权会话不匹配"})
			return
		}
		authorizationID = oauthState.AuthorizationID
	} else if authorizationID != "" {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "AUTHORIZATION_MISMATCH", Message: "OAuth 授权会话不匹配"})
		return
	}
	source := clients.V115AuthSource(account)
	if authorizationID != "" {
		targetSession, sessionOK := v115auth.GetAuthorizationSession(authorizationID, account.ID)
		if !sessionOK {
			httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "AUTHORIZATION_INACTIVE", Message: "授权会话不存在或已过期"})
			return
		}
		source = targetSession.Source
	} else if oauthState.Source.Provider != "" {
		source = oauthState.Source
	}
	if source.Provider != oauthState.Provider ||
		(oauthState.Source.Provider != "" &&
			(source.SourceType != oauthState.Source.SourceType || source.Provider != oauthState.Source.Provider || source.AppID != oauthState.Source.AppID)) {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "OAuth 授权服务不匹配"})
		return
	}
	provider, ok := v115auth.GetOAuthProvider(source.Provider)
	if !ok {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "不支持的 115 网页授权服务"})
		return
	}
	token, err := provider.Poll(c.Request.Context(), req.State)
	if err != nil {
		writeCloudUpstreamError(c, err, "查询 OAuth 授权状态失败", account.Token, account.RefreshToken)
		return
	}
	if token.Done {
		// PrepareAccountAuthorization 会在远端请求进行时清理旧状态；读取用户信息
		// 或写入凭据前需要再次确认，避免更换授权开始后旧结果仍然提交。
		currentState, stateStillActive := v115auth.GetOAuthStateForAccount(req.State, account.ID)
		if !stateStillActive || currentState.AuthorizationID != oauthState.AuthorizationID {
			v115auth.ReleaseOAuthState(req.State)
			httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "AUTHORIZATION_INACTIVE", Message: "授权状态不存在或已取消"})
			return
		}
		if !save115OAuthToken(c, account, source, authorizationID, token, req.State) {
			return
		}
	}
	httpapi.Success(c, http.StatusOK, gin.H{"done": token.Done}, "查询 OAuth 授权状态成功")
}

func getV115AuthorizationTarget(account *models.Account, authorizationID string) (v115auth.Source, *v115open.OpenClient, error) {
	if account == nil || account.SourceType != models.SourceType115 {
		return v115auth.Source{}, nil, validation.New("account_id", "当前账号不是 115 网盘账号")
	}
	source := clients.V115AuthSource(account)
	authorizationID = strings.TrimSpace(authorizationID)
	if authorizationID != "" {
		session, ok := v115auth.GetAuthorizationSession(authorizationID, account.ID)
		if !ok {
			return v115auth.Source{}, nil, v115auth.ErrAuthorizationSessionInactive
		}
		source = session.Source
	}
	if source.SourceType == "" || source.Provider == "" {
		return v115auth.Source{}, nil, validation.New("auth_source_type", "115 授权来源无效")
	}
	if authorizationID != "" && source.Deprecated {
		return v115auth.Source{}, nil, validation.New("auth_source_type", "已废弃的 115 授权来源不能用于授权")
	}
	return source, v115open.NewClient(account.ID, source.AppID, account.Token, account.RefreshToken), nil
}

func begin115AuthorizationSession(c *gin.Context, account *models.Account, authorizationID string) (string, bool) {
	authorizationID = strings.TrimSpace(authorizationID)
	if authorizationID != "" && !v115auth.BeginAuthorizationSession(authorizationID, account.ID) {
		httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "AUTHORIZATION_INACTIVE", Message: "授权会话不存在、已过期或已取消"})
		return "", false
	}
	return authorizationID, true
}

func save115Authorization(c *gin.Context, account *models.Account, source v115auth.Source, authorizationID string, client *v115open.OpenClient, token v115open.TokenData) bool {
	normalizedAuthorizationID, ok := begin115AuthorizationSession(c, account, authorizationID)
	if !ok {
		return false
	}
	authorizationID = normalizedAuthorizationID

	userInfo, err := client.UserInfo()
	if err != nil {
		if authorizationID != "" {
			v115auth.AbortAuthorizationSession(authorizationID)
		}
		writeCloudUpstreamError(c, err, "获取 115 用户信息失败", account.Token, account.RefreshToken, token.AccessToken, token.RefreshToken)
		return false
	}
	return commit115Authorization(c, account, source, authorizationID, token, *userInfo)
}

func save115AuthorizationWithUserInfo(c *gin.Context, account *models.Account, source v115auth.Source, authorizationID string, token v115open.TokenData, userInfo v115open.UserInfo) bool {
	normalizedAuthorizationID, ok := begin115AuthorizationSession(c, account, authorizationID)
	if !ok {
		return false
	}
	authorizationID = normalizedAuthorizationID
	return commit115Authorization(c, account, source, authorizationID, token, userInfo)
}

func commit115Authorization(c *gin.Context, account *models.Account, source v115auth.Source, authorizationID string, token v115open.TokenData, userInfo v115open.UserInfo) bool {
	commit := func() error {
		return clients.ReplaceV115Authorization(account, source, token.AccessToken, token.RefreshToken, token.ExpiresIn, string(userInfo.UserId), userInfo.UserName)
	}
	var err error
	if authorizationID != "" {
		err = v115auth.CommitAuthorizationSession(authorizationID, account.ID, commit)
	} else {
		err = v115auth.CommitLegacyAuthorization(account.ID, func() error {
			return clients.UpdateV115Authorization(account, source, token.AccessToken, token.RefreshToken, token.ExpiresIn, string(userInfo.UserId), userInfo.UserName)
		})
	}
	if err != nil {
		writeAccountPersistenceError(c, err, "保存 115 授权失败", token.AccessToken, token.RefreshToken)
		return false
	}
	return true
}

func save115OAuthToken(c *gin.Context, account *models.Account, source v115auth.Source, authorizationID string, token v115auth.OAuthTokenResult, oauthState string) bool {
	client := v115open.NewClient(account.ID, source.AppID, token.AccessToken, token.RefreshToken)
	openToken := v115open.TokenData{
		AccessToken:  token.AccessToken,
		RefreshToken: token.RefreshToken,
		ExpiresIn:    token.ExpiresIn,
	}
	if !save115Authorization(c, account, source, authorizationID, client, openToken) {
		if oauthState != "" {
			v115auth.ReleaseOAuthState(oauthState)
		}
		return false
	}
	if oauthState != "" {
		v115auth.ConsumeOAuthState(oauthState)
	}
	return true
}

// queueStatsExecutor 返回 115 队列统计接口读取的执行器实例，便于测试注入独立执行器而不污染全局单例。
var queueStatsExecutor = v115open.GetGlobalExecutor

// GetQueueStats 获取 115 开放平台请求队列的统计数据。
func GetQueueStats(c *gin.Context) {
	var req requests.QueueStatsRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "请求参数错误", Cause: err})
		return
	}
	if err := req.Validate(); err != nil {
		writeAccountValidationError(c, err)
		return
	}

	nowMs := helpers.NowUnixMilli()
	stats, err := models.GetRequestStatsWindow(nowMs, int(req.TimeWindow))
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "查询队列统计数据失败", Cause: err})
		return
	}

	// 获取队列执行器
	executor := queueStatsExecutor()
	if executor == nil {
		executor = v115open.GetGlobalExecutor()
	}

	// QPS 直接读取内存 100ms 环形时间桶的实时 1 秒滑窗计数，消除异步刷库延迟失真；
	// QPM/QPH、总请求、限流次数、平均响应与上次限流时间继续来自数据库窗口以保留跨重启统计。
	realtimeStats := executor.GetStats(time.Second)
	var qpsCount int64
	if realtimeStats != nil {
		qpsCount = realtimeStats.QPSCount
	}

	// 获取限流状态
	throttleStatus := executor.GetThrottleStatus()

	throttleWaitTime := ""
	throttledElapsedTime := ""
	throttledRemainingTime := ""
	if throttleStatus.IsThrottled {
		throttleWaitTime = helpers.FormatDuration(throttleStatus.WaitTime)
		throttledElapsedTime = helpers.FormatDuration(throttleStatus.ElapsedTime)
		throttledRemainingTime = helpers.FormatDuration(throttleStatus.RemainingTime)
	}

	var lastThrottleTime *int64
	if stats.LastThrottleTime > 0 {
		ts := stats.LastThrottleTime
		lastThrottleTime = &ts
	}

	// 构建响应数据
	responseData := gin.H{
		"total_requests":           stats.TotalRequests,
		"qps_count":                qpsCount,
		"qps_limit":                executor.GetQPSLimit(),
		"qpm_count":                stats.QPMCount,
		"qph_count":                stats.QPHCount,
		"throttled_count":          stats.ThrottledCount,
		"avg_response_time_ms":     stats.AvgResponseTimeMS,
		"last_throttle_time":       lastThrottleTime,
		"throttle_wait_time":       throttleWaitTime,
		"throttle_recover_time":    nil,
		"time_window_seconds":      req.TimeWindow,
		"is_throttled":             throttleStatus.IsThrottled,
		"throttled_elapsed_time":   throttledElapsedTime,
		"throttled_remaining_time": throttledRemainingTime,
	}

	httpapi.Success(c, http.StatusOK, responseData, "获取队列统计数据成功")
}

// GetRequestStatsByDay 获取按自然日分组的请求统计。
func GetRequestStatsByDay(c *gin.Context) {
	getRequestStats(c, false, time.Now())
}

// GetRequestStatsByHour 获取按整点分组的请求统计。
func GetRequestStatsByHour(c *gin.Context) {
	getRequestStats(c, true, time.Now())
}

func getRequestStats(c *gin.Context, hourly bool, now time.Time) {
	var req requests.RequestStatsRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "请求参数错误", Cause: err})
		return
	}

	preset, statsField, keyField, message, defaultDays := "7d", "daily_stats", "date", "获取日统计数据成功", 7
	if hourly {
		preset, statsField, keyField, message, defaultDays = "24h", "hourly_stats", "hour_ts", "获取小时统计数据成功", 1
	}
	if err := req.ValidateRange(preset); err != nil {
		writeAccountValidationError(c, err)
		return
	}

	const dateLayout = "2006-01-02"
	loc := now.Location()
	// UTC 在此仅用作日历运算的载体，日期仍取自统计时区。
	year, month, day := now.Date()
	today := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	var firstHour time.Time
	var buckets []any
	if req.Range == "" {
		if req.StartDate == "" {
			req.StartDate = today.AddDate(0, 0, -defaultDays).Format(dateLayout)
		}
		if req.EndDate == "" {
			req.EndDate = today.Format(dateLayout)
		}
	} else {
		req.EndDate = today.Format(dateLayout)
		if hourly {
			firstHour = now.UTC().Truncate(time.Hour).Add(-23 * time.Hour)
			req.StartDate = firstHour.In(loc).Format(dateLayout)
			for i := range 24 {
				buckets = append(buckets, firstHour.Add(time.Duration(i)*time.Hour).UnixMilli())
			}
		} else {
			firstDay := today.AddDate(0, 0, -6)
			req.StartDate = firstDay.Format(dateLayout)
			for i := range 7 {
				buckets = append(buckets, firstDay.AddDate(0, 0, i).Format(dateLayout))
			}
		}
	}
	if err := req.Validate(); err != nil {
		writeAccountValidationError(c, err)
		return
	}

	startDate, _ := time.Parse(dateLayout, req.StartDate)
	endDate, _ := time.Parse(dateLayout, req.EndDate)
	startMs := requestStatsDayStart(startDate, loc).UnixMilli()
	endMs := now.UnixMilli()
	if req.Range == "" {
		endMs = requestStatsDayStart(endDate.AddDate(0, 0, 1), loc).UnixMilli()
	} else if hourly {
		startMs = firstHour.UnixMilli()
	}

	ctx := c.Request.Context()
	var stats []map[string]any
	var err error
	if hourly {
		stats, err = models.GetHourlyRequestStats(ctx, startMs, endMs)
	} else {
		stats, err = models.GetDailyRequestStats(ctx, startMs, endMs, loc)
	}
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "查询统计数据失败", Cause: err})
		return
	}

	var total, throttled int64
	if req.Range == "" {
		total, err = models.GetRequestStatsCount(ctx, startMs, endMs)
		if err == nil {
			throttled, err = models.GetThrottledRequestsCount(ctx, startMs, endMs)
		}
		if err != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "查询统计数据失败", Cause: err})
			return
		}
	} else {
		for _, row := range stats {
			total += row["total_requests"].(int64)
			throttled += row["throttled_requests"].(int64)
		}
		if len(stats) > 0 {
			stats = fillRequestStatsBuckets(stats, keyField, buckets)
		}
	}

	if hourly {
		for _, row := range stats {
			hour := time.UnixMilli(row["hour_ts"].(int64)).In(loc)
			row["hour_local"] = hour.Format(time.RFC3339)
		}
	}

	httpapi.Success(c, http.StatusOK, gin.H{
		"start_date":            req.StartDate,
		"end_date":              req.EndDate,
		"total_requests":        total,
		"total_throttled":       throttled,
		statsField:              stats,
		"query_time_range_days": int(endDate.Sub(startDate) / (24 * time.Hour)),
	}, message)
}

func fillRequestStatsBuckets(stats []map[string]any, keyField string, buckets []any) []map[string]any {
	byKey := make(map[any]map[string]any, len(stats))
	for _, row := range stats {
		byKey[row[keyField]] = row
	}
	filled := make([]map[string]any, 0, len(buckets))
	for _, key := range buckets {
		row := byKey[key]
		if row == nil {
			row = map[string]any{
				keyField:             key,
				"total_requests":     int64(0),
				"throttled_requests": int64(0),
				"avg_duration":       nil,
			}
		}
		filled = append(filled, row)
	}
	return filled
}

// requestStatsDayStart 将 UTC 日历日期换算为统计时区当天的第一个有效时刻。
func requestStatsDayStart(day time.Time, loc *time.Location) time.Time {
	year, month, date := day.Date()
	midnight := time.Date(year, month, date, 0, 0, 0, 0, loc)
	_, offset := midnight.Zone()
	candidate := day.Add(-time.Duration(offset) * time.Second)
	start, end := midnight.ZoneBounds()
	if !start.IsZero() {
		// 午夜回拨时，优先选择第一次出现的午夜。
		_, previousOffset := start.Add(-time.Nanosecond).Zone()
		earlier := day.Add(-time.Duration(previousOffset) * time.Second)
		_, actualOffset := earlier.In(loc).Zone()
		if earlier.Before(start) && actualOffset == previousOffset {
			return earlier
		}
		if candidate.Before(start) {
			return start
		}
	}
	if !end.IsZero() && !candidate.Before(end) {
		return end
	}
	return candidate
}

// CleanOldRequestStats 清理旧的请求统计数据
func CleanOldRequestStats(c *gin.Context) {
	var req requests.CleanRequestStatsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "请求参数错误", Cause: err})
		return
	}
	if err := req.Validate(); err != nil {
		writeAccountValidationError(c, err)
		return
	}

	err := models.CleanOldRequestStats(req.Days)
	if err != nil {
		httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "清理统计数据失败", Cause: err})
		return
	}

	helpers.AppLogger.Infof("已清理 %d 天前的请求统计数据", req.Days)

	httpapi.Success(c, http.StatusOK, nil, fmt.Sprintf("已清理 %d 天前的请求统计数据", req.Days))
}

// checkURLValidity 统一委托给 playback.DirectLinkService.CheckURLValidity。
func checkURLValidity(ctx context.Context, urlStr string, ua string, timeout time.Duration) bool {
	return activeDirectLinkService().CheckURLValidity(ctx, urlStr, ua, timeout)
}
