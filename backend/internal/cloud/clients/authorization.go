package clients

import (
	"fmt"
	"strings"
	"sync"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	v115auth "qmediasync/internal/cloud/v115/auth"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

// OpenListVerificationError 保留远端验证原因及调用凭据，供边界分类和安全诊断。
type OpenListVerificationError struct {
	Cause   error
	Secrets []string
}

func (e *OpenListVerificationError) Error() string {
	return "OpenList 账号验证失败：" + e.Cause.Error()
}

func (e *OpenListVerificationError) Unwrap() error {
	return e.Cause
}

const (
	openListAuthTypePassword = "password"
	openListAuthTypeToken    = "token"
)

// 按账号串行化 OpenList 最终写库及缓存安装，避免不同账号授权提交互相阻塞。
var openListAuthorizationLocks = struct {
	mu    sync.Mutex
	locks map[uint]*sync.Mutex
}{locks: make(map[uint]*sync.Mutex)}

func openListAuthorizationMutex(accountID uint) *sync.Mutex {
	openListAuthorizationLocks.mu.Lock()
	defer openListAuthorizationLocks.mu.Unlock()
	mu := openListAuthorizationLocks.locks[accountID]
	if mu == nil {
		mu = &sync.Mutex{}
		openListAuthorizationLocks.locks[accountID] = mu
	}
	return mu
}

// ReplaceV115Authorization 原子替换 115 账号的授权来源、凭据和用户信息，并在提交成功后刷新共享客户端。
// 账号 ID 及其名称、同步目录和其他关联记录不会被修改。
func ReplaceV115Authorization(account *models.Account, source v115auth.Source, token string, refreshToken string, expiresTime int64, userId string, username string) error {
	return replaceV115Authorization(account, source, token, refreshToken, expiresTime, userId, username, true)
}

// UpdateV115Authorization 更新旧的无会话 115 授权路径，并在提交成功后刷新共享客户端。
// 历史账号可能仍使用已废弃的来源，因此来源是否可作为更换目标不在这里判断。
func UpdateV115Authorization(account *models.Account, source v115auth.Source, token string, refreshToken string, expiresTime int64, userId string, username string) error {
	return replaceV115Authorization(account, source, token, refreshToken, expiresTime, userId, username, false)
}

func replaceV115Authorization(account *models.Account, source v115auth.Source, token string, refreshToken string, expiresTime int64, userId string, username string, rejectDeprecated bool) error {
	if account == nil || account.ID == 0 {
		return fmt.Errorf("账号不存在")
	}
	if account.SourceType != models.SourceType115 {
		return fmt.Errorf("账号来源不是 115，不能替换 115 授权")
	}
	if rejectDeprecated && source.Deprecated {
		return fmt.Errorf("已废弃的 115 授权来源不能作为更换目标")
	}
	if err := account.PersistV115Authorization(models.V115AuthorizationUpdate{
		AppID:          source.StorageAppID(),
		AppName:        source.StorageAppName(),
		AuthSourceType: source.SourceType,
		AuthProvider:   source.Provider,
		Token:          token,
		RefreshToken:   refreshToken,
		ExpiresIn:      expiresTime,
		UserID:         userId,
		Username:       username,
	}); err != nil {
		return err
	}
	// 提交成功后再刷新共享客户端，避免失败流程污染旧授权。
	v115open.GetClient(account.ID, account.AppId, account.Token, account.RefreshToken)
	return nil
}

// ReplaceBaiDuPanAuthorization 原子更新百度网盘凭据和用户信息，并在提交成功后刷新共享客户端。
// 依赖唯一索引判定用户身份冲突，在一条 UPDATE 中同时写入凭据与身份。
func ReplaceBaiDuPanAuthorization(account *models.Account, token string, refreshToken string, expiresTime int64, userId string, username string) error {
	if err := account.PersistBaiDuPanAuthorization(token, refreshToken, expiresTime, userId, username); err != nil {
		return err
	}
	baidupan.NewBaiDuPanClient(account.ID, account.Token)
	return nil
}

// UpdateOpenList 验证新的 OpenList 连接与凭据，原子持久化并在提交成功后刷新共享客户端缓存。
func UpdateOpenList(account *models.Account, baseUrl string, username string, password string, token string, authType string) error {
	if account == nil || account.SourceType != models.SourceTypeOpenList {
		return validation.New("id", "当前账号不是 OpenList 账号")
	}
	candidate := *account
	oldUsername := account.Username
	oldPassword := account.Password
	oldBaseUrl := account.BaseUrl
	oldToken := account.Token

	token = strings.TrimSpace(token)
	authType = strings.TrimSpace(authType)
	if authType == "" {
		switch {
		case token != "":
			authType = openListAuthTypeToken
		case strings.TrimSpace(username) != "" || strings.TrimSpace(password) != "":
			authType = openListAuthTypePassword
		case oldPassword != "":
			authType = openListAuthTypePassword
		default:
			authType = openListAuthTypeToken
		}
	}
	if authType != openListAuthTypePassword && authType != openListAuthTypeToken {
		return validation.New("auth_type", "不支持的 OpenList 认证方式")
	}

	usernameProvided := strings.TrimSpace(username) != ""
	passwordProvided := strings.TrimSpace(password) != ""
	if strings.TrimSpace(username) == "" {
		username = oldUsername
	}
	oldAuthType := openListAuthTypeToken
	if oldPassword != "" {
		oldAuthType = openListAuthTypePassword
	}
	candidate.BaseUrl = baseUrl
	candidate.Username = username
	needsNewToken := false
	switch authType {
	case openListAuthTypeToken:
		if token == "" {
			if oldPassword != "" {
				return validation.New("token", "切换为 Token 认证需要提供新的 Token")
			}
			token = oldToken
		}
		if token == "" {
			return validation.New("token", "OpenList Token 不能为空")
		}
		// Token 认证不保留旧密码，避免账号列表和 Token 刷新流程误判为密码认证。
		candidate.Password = ""
		candidate.Token = token
	case openListAuthTypePassword:
		if oldAuthType != openListAuthTypePassword && !usernameProvided {
			return validation.New("username", "切换为用户名密码认证需要提供用户名")
		}
		if oldAuthType != openListAuthTypePassword && !passwordProvided {
			return validation.New("password", "切换为用户名密码认证需要提供密码")
		}
		if strings.TrimSpace(password) == "" {
			password = oldPassword
		}
		if strings.TrimSpace(username) == "" || strings.TrimSpace(password) == "" {
			return validation.New("password", "OpenList 用户名和密码不能为空")
		}
		candidate.Password = password
		credentialsChanged := oldAuthType != openListAuthTypePassword || username != oldUsername || password != oldPassword
		needsNewToken = credentialsChanged || baseUrl != oldBaseUrl || oldToken == ""
		if needsNewToken {
			// 认证方式或登录凭据发生变化时重新获取 Token，避免继续使用旧 Token。
			candidate.Token = ""
		}
	}
	client := openlist.NewTemporaryClient(candidate.BaseUrl, candidate.Username, candidate.Password, candidate.Token)
	defer client.Close()
	secrets := []string{candidate.Username, candidate.Password, candidate.Token}
	if needsNewToken {
		if _, err := client.GetToken(); err != nil {
			return &OpenListVerificationError{Cause: err, Secrets: append(secrets, client.GetAuthToken())}
		}
	}
	verificationToken := client.GetAuthToken()
	userInfo, err := client.GetUserInfo(verificationToken)
	if err != nil {
		return &OpenListVerificationError{Cause: err, Secrets: append(secrets, verificationToken, client.GetAuthToken())}
	}
	// 用户信息查询可能自动刷新 Token，保存最终验证过的实际值。
	candidate.Token = client.GetAuthToken()
	candidate.UserId = fmt.Sprintf("%d", userInfo.ID)
	if err := models.EnsureAccountIdentityAvailable(db.Db, account.ID, candidate.Name, candidate.UserId); err != nil {
		return err
	}
	updateData := map[string]any{
		"base_url":         candidate.BaseUrl,
		"username":         candidate.Username,
		"password":         candidate.Password,
		"access_token":     candidate.Token,
		"provider_user_id": candidate.UserId,
	}
	// 网络验证已结束；数据库提交与缓存安装保持同序，避免慢编辑覆盖后来的配置。
	committed := false
	defer func() {
		if committed {
			models.NotifyAccountChanged(account.SourceType, account.ID)
		}
	}()
	mu := openListAuthorizationMutex(account.ID)
	mu.Lock()
	defer mu.Unlock()
	if err := models.PersistOpenListUpdateIfCurrent(account.ID, oldBaseUrl, oldUsername, oldPassword, oldToken, updateData); err != nil {
		return err
	}
	*account = candidate
	openlist.NewClient(account.ID, account.BaseUrl, account.Username, account.Password, account.Token)
	committed = true
	return nil
}

// CreateOpenListAccount 验证并创建 OpenList 账号，同时安装共享客户端缓存。
// baseURL：OpenList 的访问地址
// username：OpenList 的登录用户名
// password：OpenList 的登录密码
// token：直接提供的 Token（优先使用）
func CreateOpenListAccount(baseUrl string, username string, password string, token string) (*models.Account, error) {
	account := &models.Account{}
	account.Name = username
	account.SourceType = models.SourceTypeOpenList
	account.AppId = ""
	account.BaseUrl = baseUrl
	account.Username = username
	account.Password = password
	account.Token = token

	client := openlist.NewTemporaryClient(baseUrl, username, password, token)
	defer client.Close()
	secrets := []string{username, password, token}
	// 如果提供了 Token，优先使用 Token，否则使用用户名密码获取 Token
	if token == "" {
		if _, err := client.GetToken(); err != nil {
			return nil, &OpenListVerificationError{Cause: err, Secrets: append(secrets, client.GetAuthToken())}
		}
	}
	verificationToken := client.GetAuthToken()
	userInfo, err := client.GetUserInfo(verificationToken)
	if err != nil {
		return nil, &OpenListVerificationError{Cause: err, Secrets: append(secrets, verificationToken, client.GetAuthToken())}
	}
	account.Token = client.GetAuthToken()
	account.UserId = fmt.Sprintf("%d", userInfo.ID)
	account.Name = userInfo.Username

	if err := models.EnsureAccountIdentityAvailable(db.Db, 0, account.Name, account.UserId); err != nil {
		return nil, err
	}

	// 验证完成后才同时保存配置和 Token，并安装共享客户端。
	mu := openListAuthorizationMutex(0)
	mu.Lock()
	defer mu.Unlock()
	if err := models.CreateOpenListAccountRecord(account); err != nil {
		return nil, err
	}
	openlist.NewClient(account.ID, account.BaseUrl, account.Username, account.Password, account.Token)
	helpers.AppLogger.Infof("创建 OpenList 账号成功，用户 ID：%s，用户名：%s", account.UserId, account.Name)
	return account, nil
}
