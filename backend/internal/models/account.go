package models

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type Account struct {
	BaseModel
	Name              string                    `json:"name" gorm:"uniqueIndex:idx_accounts_name,where:name <> ''"` // 账号备注，仅供用户自己识别账号使用，非空唯一
	SourceType        SourceType                `json:"source_type"`
	AppId             string                    `json:"app_id"`
	AppIdName         string                    `json:"app_id_name" gorm:"column:custom_app_name"` // 自定义开放平台应用显示名，内置应用不使用该字段
	AuthSourceType    cloudtypes.AuthSourceType `json:"auth_source_type" gorm:"type:string;size:64"`
	AuthProvider      cloudtypes.AuthProvider   `json:"auth_provider" gorm:"type:string;size:64"`
	Token             string                    `json:"-" gorm:"column:access_token;type:text"`
	RefreshToken      string                    `json:"-" gorm:"column:refresh_token;type:text"`
	TokenExpiriesTime int64                     `json:"token_expiries_time" gorm:"column:token_expires_at"`                                                            // Token 过期时间（Unix 毫秒）
	UserId            string                    `json:"user_id" gorm:"column:provider_user_id;uniqueIndex:idx_accounts_provider_user_id,where:provider_user_id <> ''"` // 账号对应的用户 ID，非空唯一
	Username          string                    `json:"username" gorm:"type:text"`                                                                                     // 网盘对应的用户名或者 OpenList 登录用户名
	Password          string                    `json:"-" gorm:"type:text"`                                                                                            // OpenList 的用户密码
	BaseUrl           string                    `json:"base_url" gorm:"type:text"`                                                                                     // OpenList 的访问地址 HTTP[s]://ip:port
	TokenFailedReason string                    `json:"token_failed_reason" gorm:"column:token_error;type:text"`                                                       // 刷新 Token 失败的原因
}

// V115AuthorizationUpdate 描述 115 账号授权替换需要持久化的字段。
type V115AuthorizationUpdate struct {
	AppID          string
	AppName        string
	AuthSourceType cloudtypes.AuthSourceType
	AuthProvider   cloudtypes.AuthProvider
	Token          string
	RefreshToken   string
	ExpiresIn      int64 // OAuth 有效期（秒）
	UserID         string
	Username       string
}

var (
	ErrAccountNameTaken               = errors.New("账号备注已存在")
	ErrAccountUserIDTaken             = errors.New("当前账号已存在，不允许添加重复账号")
	ErrAccountAuthorizationChanged    = errors.New("OpenList 账号配置已更新或账号已删除，请重新加载后重试")
	ErrAccountHasSyncPaths            = errors.New("账号仍有关联的同步目录")
	ErrAccountHasDirectoryUploadRules = errors.New("账号仍有关联的目录监控规则")
)

func (Account) TableName() string {
	return "accounts"
}

// EnsureAccountIdentityAvailable 校验账号备注与网盘用户 ID 在排除 accountID 后是否未被占用。
func EnsureAccountIdentityAvailable(tx *gorm.DB, accountID uint, name string, userID string) error {
	if strings.TrimSpace(name) != "" {
		query := tx.Model(&Account{}).Where("name = ?", name)
		if accountID != 0 {
			query = query.Where("id <> ?", accountID)
		}
		var count int64
		if err := query.Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return ErrAccountNameTaken
		}
	}
	if strings.TrimSpace(userID) != "" {
		query := tx.Model(&Account{}).Where("provider_user_id = ?", userID)
		if accountID != 0 {
			query = query.Where("id <> ?", accountID)
		}
		var count int64
		if err := query.Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return ErrAccountUserIDTaken
		}
	}
	return nil
}

func mapAccountIdentityError(err error, updateData map[string]any) error {
	if err == nil {
		return nil
	}

	errorText := strings.ToLower(err.Error())
	isDuplicate := errors.Is(err, gorm.ErrDuplicatedKey) ||
		strings.Contains(errorText, "unique constraint") ||
		strings.Contains(errorText, "unique violation") ||
		strings.Contains(errorText, "duplicate key")
	if !isDuplicate {
		return err
	}

	if strings.Contains(errorText, "idx_accounts_provider_user_id") ||
		strings.Contains(errorText, accountUserIDUniqueIndexName) ||
		strings.Contains(errorText, "provider_user_id") ||
		strings.Contains(errorText, "user_id") {
		return ErrAccountUserIDTaken
	}
	if strings.Contains(errorText, "idx_accounts_name") ||
		strings.Contains(errorText, accountNameUniqueIndexName) ||
		strings.Contains(errorText, "accounts.name") ||
		strings.Contains(errorText, "account.name") {
		return ErrAccountNameTaken
	}

	_, userIDChanged := updateData["provider_user_id"]
	if !userIDChanged {
		_, userIDChanged = updateData["user_id"]
	}
	_, nameChanged := updateData["name"]
	if userIDChanged && !nameChanged {
		return ErrAccountUserIDTaken
	}
	if nameChanged && !userIDChanged {
		return ErrAccountNameTaken
	}
	return err
}

type accountChangedHookHolder struct {
	fn func(accountID uint)
}

type accountSourceChangedHookHolder struct {
	fn func(sourceType SourceType, accountID uint)
}

var (
	onAccountChangedHook       atomic.Pointer[accountChangedHookHolder]
	onAccountSourceChangedHook atomic.Pointer[accountSourceChangedHookHolder]
)

// SetOnAccountChangedHook 注册账号凭据、身份变更或删除提交后的回调。
// 用于解耦 models 对 playback 的反向依赖；传入 nil 可清除已注册回调。
func SetOnAccountChangedHook(fn func(accountID uint)) {
	if fn == nil {
		onAccountChangedHook.Store(nil)
		return
	}
	onAccountChangedHook.Store(&accountChangedHookHolder{fn: fn})
}

// SetOnAccountSourceChangedHook 注册携带账号来源类型的变更回调。
// 传入 nil 可清除已注册回调。
func SetOnAccountSourceChangedHook(fn func(sourceType SourceType, accountID uint)) {
	if fn == nil {
		onAccountSourceChangedHook.Store(nil)
		return
	}
	onAccountSourceChangedHook.Store(&accountSourceChangedHookHolder{fn: fn})
}

// NotifyAccountChanged 在账号凭据、身份变更或删除提交后触发已注册的变更回调。
func NotifyAccountChanged(sourceType SourceType, accountID uint) {
	cancelAccountPreload(sourceType, accountID)
}

func cancelAccountPreload(sourceType SourceType, accountID uint) {
	if accountID == 0 {
		return
	}
	if holder := onAccountChangedHook.Load(); holder != nil && holder.fn != nil {
		holder.fn(accountID)
	}
	if holder := onAccountSourceChangedHook.Load(); holder != nil && holder.fn != nil {
		holder.fn(sourceType, accountID)
	}
}

func updateAccountWithIdentity(account *Account, updateData map[string]any) error {
	// 账号授权字段在一条 UPDATE 中提交，唯一索引负责并发冲突判定。
	// 不再先读后写，避免 SQLite 读快照升级为写事务时出现 SQLITE_BUSY_SNAPSHOT。
	// UPDATE 含明文访问凭证，禁用 GORM SQL 日志避免唯一冲突或慢查询回显 Token。
	result := db.Db.Session(&gorm.Session{Logger: logger.Discard}).Model(&Account{}).Where("id = ?", account.ID).Updates(updateData)
	if result.Error != nil {
		return mapAccountIdentityError(result.Error, updateData)
	}
	if result.RowsAffected != 1 {
		return gorm.ErrRecordNotFound
	}
	cancelAccountPreload(account.SourceType, account.ID)
	return nil
}

type accountTokenSnapshot struct {
	token        string
	refreshToken string
}

func persistAccountTokenFields(account *Account, updateData map[string]any, expected *accountTokenSnapshot) error {
	// SET 与 WHERE 均绑定明文 Token，禁用 GORM SQL 日志避免错误或慢查询泄露凭据。
	query := db.Db.Session(&gorm.Session{Logger: logger.Discard}).Model(&Account{}).Where("id = ?", account.ID)
	if expected != nil {
		query = query.Where("access_token = ? AND refresh_token = ?", expected.token, expected.refreshToken)
	}
	result := query.Updates(updateData)
	if result.Error != nil {
		return result.Error
	}
	if expected != nil && result.RowsAffected != 1 {
		return gorm.ErrRecordNotFound
	}
	if result.RowsAffected == 1 {
		cancelAccountPreload(account.SourceType, account.ID)
	}
	return nil
}

func (account *Account) applyTokenFields(token string, refreshToken string, expiresAt int64, reason string) {
	account.Token = token
	account.RefreshToken = refreshToken
	account.TokenExpiriesTime = expiresAt
	account.TokenFailedReason = reason
}

func (account *Account) updateToken(token string, refreshToken string, expiresTime int64, expected *accountTokenSnapshot) error {
	expiresAt := helpers.NowUnixMilli() + expiresTime*1000
	if err := persistAccountTokenFields(account, map[string]any{
		"access_token":     token,
		"refresh_token":    refreshToken,
		"token_expires_at": expiresAt,
		"token_error":      "",
	}, expected); err != nil {
		if expected != nil && errors.Is(err, gorm.ErrRecordNotFound) {
			helpers.AppLogger.Debugf("账号 %d 凭据已更新，跳过过期 Token 写入", account.ID)
		} else {
			helpers.AppLogger.Errorf("更新开放平台登录凭据失败：%v", err)
		}
		return err
	}
	account.applyTokenFields(token, refreshToken, expiresAt, "")
	return nil
}

// UpdateToken 更新 Token 和 refreshToken。
func (account *Account) UpdateToken(token string, refreshToken string, expiresTime int64) bool {
	return account.updateToken(token, refreshToken, expiresTime, nil) == nil
}

// UpdateTokenIfCurrent 仅当数据库中的凭据仍与当前账号快照一致时更新 Token。
// 用于远端刷新耗时较长的场景，避免旧刷新结果覆盖后续授权。
func (account *Account) UpdateTokenIfCurrent(token string, refreshToken string, expiresTime int64) bool {
	expected := &accountTokenSnapshot{token: account.Token, refreshToken: account.RefreshToken}
	return account.updateToken(token, refreshToken, expiresTime, expected) == nil
}

// TryUpdateTokenIfCurrent 与 UpdateTokenIfCurrent 行为一致，但返回错误，
// 便于调用方通过 IsTokenCredentialsChanged 区分凭据被并发覆盖和数据库写入失败。
func (account *Account) TryUpdateTokenIfCurrent(token string, refreshToken string, expiresTime int64) error {
	expected := &accountTokenSnapshot{token: account.Token, refreshToken: account.RefreshToken}
	return account.updateToken(token, refreshToken, expiresTime, expected)
}

// IsTokenCredentialsChanged 判断凭据写入失败是否因数据库中的凭据已被并发修改，此类失败重试无意义。
func IsTokenCredentialsChanged(err error) bool {
	return err != nil && errors.Is(err, gorm.ErrRecordNotFound)
}

// UpdateUser 更新开放平台账号对应的用户信息。
func (account *Account) UpdateUser(userId string, username string) bool {
	err := updateAccountWithIdentity(account, map[string]any{
		"provider_user_id": userId,
		"username":         username,
	})
	if err != nil {
		helpers.AppLogger.Errorf("更新开放平台账号用户信息失败：%v", err)
		return false
	}
	account.UserId = userId
	account.Username = username
	return true
}

// PersistV115Authorization 原子持久化 115 账号的授权来源、凭据与用户信息（不触碰网盘客户端缓存）。
func (account *Account) PersistV115Authorization(update V115AuthorizationUpdate) error {
	if account == nil || account.ID == 0 {
		return fmt.Errorf("账号不存在")
	}
	if account.SourceType != SourceType115 {
		return fmt.Errorf("账号来源不是 115，不能替换 115 授权")
	}
	if update.AuthSourceType == "" || update.AuthProvider == "" {
		return fmt.Errorf("115 授权来源无效")
	}
	if strings.TrimSpace(update.Token) == "" || strings.TrimSpace(update.RefreshToken) == "" {
		return fmt.Errorf("115 访问凭证不能为空")
	}

	expiresAt := helpers.NowUnixMilli() + update.ExpiresIn*1000
	updateData := map[string]any{
		"app_id":           update.AppID,
		"custom_app_name":  update.AppName,
		"auth_source_type": update.AuthSourceType,
		"auth_provider":    update.AuthProvider,
		"access_token":     update.Token,
		"refresh_token":    update.RefreshToken,
		"token_expires_at": expiresAt,
		"provider_user_id": update.UserID,
		"username":         update.Username,
		"token_error":      "",
	}

	if err := updateAccountWithIdentity(account, updateData); err != nil {
		helpers.AppLogger.Errorf("原子替换 115 账号授权失败：%v", err)
		return err
	}

	account.AppId = update.AppID
	account.AppIdName = update.AppName
	account.AuthSourceType = update.AuthSourceType
	account.AuthProvider = update.AuthProvider
	account.Token = update.Token
	account.RefreshToken = update.RefreshToken
	account.TokenExpiriesTime = expiresAt
	account.UserId = update.UserID
	account.Username = update.Username
	account.TokenFailedReason = ""
	return nil
}

// PersistBaiDuPanAuthorization 原子持久化百度网盘凭据与用户信息（不触碰网盘客户端缓存）。
// 依赖唯一索引判定用户身份冲突，在一条 UPDATE 中同时写入凭据与身份。
func (account *Account) PersistBaiDuPanAuthorization(token string, refreshToken string, expiresTime int64, userId string, username string) error {
	if account == nil || account.ID == 0 {
		return fmt.Errorf("账号不存在")
	}
	if account.SourceType != SourceTypeBaiduPan {
		return fmt.Errorf("账号来源不是百度网盘")
	}
	if strings.TrimSpace(token) == "" || strings.TrimSpace(refreshToken) == "" {
		return fmt.Errorf("百度网盘访问凭证不能为空")
	}

	expiresAt := helpers.NowUnixMilli() + expiresTime*1000
	updateData := map[string]any{
		"access_token":     token,
		"refresh_token":    refreshToken,
		"token_expires_at": expiresAt,
		"provider_user_id": userId,
		"username":         username,
		"token_error":      "",
	}
	if err := updateAccountWithIdentity(account, updateData); err != nil {
		helpers.AppLogger.Errorf("原子更新百度网盘授权失败：%v", err)
		return err
	}

	account.Token = token
	account.RefreshToken = refreshToken
	account.TokenExpiriesTime = expiresAt
	account.UserId = userId
	account.Username = username
	account.TokenFailedReason = ""
	return nil
}

func (account *Account) Delete() error {
	var deletedRows int64
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		var syncPathCount int64
		if err := tx.Model(&SyncPath{}).Where("account_id = ?", account.ID).Count(&syncPathCount).Error; err != nil {
			return err
		}
		if syncPathCount > 0 {
			return fmt.Errorf("开放平台账号 %v: %w", account.ID, ErrAccountHasSyncPaths)
		}

		if tx.Migrator().HasTable(&DirectoryUploadRule{}) {
			var ruleCount int64
			if err := tx.Model(&DirectoryUploadRule{}).Where("account_id = ?", account.ID).Count(&ruleCount).Error; err != nil {
				return err
			}
			if ruleCount > 0 {
				return fmt.Errorf("开放平台账号 %v: %w", account.ID, ErrAccountHasDirectoryUploadRules)
			}
		}

		result := tx.Delete(account)
		if result.Error != nil {
			helpers.AppLogger.Errorf("删除开放平台账号失败：%v", result.Error)
			return result.Error
		}
		deletedRows = result.RowsAffected
		return nil
	})
	if err != nil {
		return err
	}
	if deletedRows != 0 {
		cancelAccountPreload(account.SourceType, account.ID)
	}
	return nil
}

func (account *Account) clearToken(reason string, expected *accountTokenSnapshot) bool {
	secrets := make([]string, 0, 5)
	for _, secret := range []string{account.Token, account.RefreshToken, account.Password} {
		if secret != "" {
			secrets = append(secrets, secret)
		}
	}
	if expected != nil {
		if expected.token != "" {
			secrets = append(secrets, expected.token)
		}
		if expected.refreshToken != "" {
			secrets = append(secrets, expected.refreshToken)
		}
	}
	reason = helpers.SafeLogText(reason, secrets...)
	if err := persistAccountTokenFields(account, map[string]any{
		"access_token":     "",
		"refresh_token":    "",
		"token_expires_at": 0,
		"token_error":      reason,
	}, expected); err != nil {
		if expected != nil && errors.Is(err, gorm.ErrRecordNotFound) {
			helpers.AppLogger.Debugf("账号 %d 凭据已更新，跳过过期 Token 清理", account.ID)
		} else {
			helpers.AppLogger.Errorf("清空开放平台访问凭证失败：%v", err)
		}
		return false
	}
	account.applyTokenFields("", "", 0, reason)
	return true
}

func (account *Account) ClearToken(reason string) {
	account.clearToken(reason, nil)
}

// ClearTokenIfCurrent 仅当数据库中的凭据仍与当前账号快照一致时清空 Token。
func (account *Account) ClearTokenIfCurrent(reason string) bool {
	expected := &accountTokenSnapshot{token: account.Token, refreshToken: account.RefreshToken}
	return account.clearToken(reason, expected)
}

// ClearTokenIfCredentialsMatch 仅清空仍匹配远端请求开始时凭据的账号。
func (account *Account) ClearTokenIfCredentialsMatch(expectedToken string, expectedRefreshToken string, reason string) bool {
	expected := &accountTokenSnapshot{token: expectedToken, refreshToken: expectedRefreshToken}
	return account.clearToken(reason, expected)
}

func openListAccountIfCurrent(accountID uint, baseURL, username, password, token string) *gorm.DB {
	// WHERE 包含原密码与 Token，禁止 GORM 将它们展开到错误或慢 SQL 日志。
	return db.Db.Session(&gorm.Session{Logger: logger.Discard}).Model(&Account{}).
		Where("id = ? AND source_type = ? AND base_url = ? AND username = ? AND password = ? AND access_token = ?",
			accountID, SourceTypeOpenList, baseURL, username, password, token)
}

// PersistOpenListUpdateIfCurrent 仅在数据库中的 OpenList 配置仍与旧快照一致时提交更新。
// 调用方负责在释放账号锁后通过 NotifyAccountChanged 触发变更通知。
func PersistOpenListUpdateIfCurrent(accountID uint, oldBaseURL, oldUsername, oldPassword, oldToken string, updateData map[string]any) error {
	result := openListAccountIfCurrent(accountID, oldBaseURL, oldUsername, oldPassword, oldToken).Updates(updateData)
	if result.Error != nil {
		return mapAccountIdentityError(result.Error, updateData)
	}
	if result.RowsAffected != 1 {
		return ErrAccountAuthorizationChanged
	}
	return nil
}

// CreateOpenListAccountRecord 以静默日志模式写入新的 OpenList 账号记录，避免凭据进入 SQL 日志。
func CreateOpenListAccountRecord(account *Account) error {
	return db.Db.Session(&gorm.Session{Logger: logger.Discard}).Create(account).Error
}

// PersistOpenListTokenIfCurrent 仅在 OpenList 配置与原 Token 仍匹配时更新访问凭证，返回是否实际命中更新。
// expiresAt 为 Unix 毫秒绝对时间戳；调用方负责在释放账号锁后通过 NotifyAccountChanged 触发变更通知。
func PersistOpenListTokenIfCurrent(accountID uint, baseURL, username, password, previousToken, token string, expiresAt int64) (bool, error) {
	result := openListAccountIfCurrent(accountID, baseURL, username, password, previousToken).
		Updates(map[string]any{
			"access_token":     token,
			"refresh_token":    "",
			"token_expires_at": expiresAt,
			"token_error":      "",
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected != 0, nil
}

// CreateAccountByName 使用 name 创建一个临时账号，供用户后续授权绑定。
// name：账号备注
func CreateAccountByName(name string, srouceType SourceType, appId string, appIdName string) (*Account, error) {
	return CreateAccountWithAuthSource(name, srouceType, appId, appIdName, "", "")
}

func CreateAccountWithAuthSource(name string, srouceType SourceType, appId string, appIdName string, authSourceType cloudtypes.AuthSourceType, authProvider cloudtypes.AuthProvider) (*Account, error) {
	account := &Account{}
	account.Name = name
	account.SourceType = srouceType
	account.AppId = appId
	account.AppIdName = appIdName
	account.AuthSourceType = authSourceType
	account.AuthProvider = authProvider
	account.Token = ""
	account.RefreshToken = ""
	account.TokenExpiriesTime = 0
	account.UserId = ""
	account.Username = ""

	if err := EnsureAccountIdentityAvailable(db.Db, 0, account.Name, ""); err != nil {
		return nil, err
	}
	// 插入数据库，如果插入失败则报错
	err := db.Db.Save(account).Error
	if err != nil {
		helpers.AppLogger.Errorf("创建开放平台账号失败：%v", err)
		return nil, err
	}
	return account, nil
}

// UpdateInfo 更新账号资料，不修改授权凭据和连接配置；仅在 updateCustomAppName 为 true 时同步更新自定义应用名。
func (account *Account) UpdateInfo(name string, appIdName string, updateCustomAppName bool) error {
	oldName := account.Name
	oldAppIDName := account.AppIdName
	updateData := map[string]any{
		"name": name,
	}
	if updateCustomAppName {
		updateData["custom_app_name"] = appIdName
	}
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		if err := EnsureAccountIdentityAvailable(tx, account.ID, name, ""); err != nil {
			return err
		}
		result := tx.Model(&Account{}).Where("id = ?", account.ID).Updates(updateData)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
	if err != nil {
		account.Name = oldName
		account.AppIdName = oldAppIDName
		helpers.AppLogger.Errorf("更新开放平台账号资料失败：%v", err)
		return err
	}
	account.Name = name
	if updateCustomAppName {
		account.AppIdName = appIdName
	}
	return nil
}

// CreateAccountFull 创建账号；如果 userId 已经存在，则更新已有账号。
func CreateAccountFull(sourceType SourceType, AppId string, name string, token string, refreshToken string, userId string, username string, expiresTime int64) *Account {
	var account *Account
	if strings.TrimSpace(userId) != "" {
		if existing, err := GetAccountByUserId(userId); err == nil {
			account = existing
		}
	}
	if account == nil {
		account = &Account{}
	}
	previousSource, previousID := account.SourceType, account.ID
	now := helpers.NowUnixMilli()
	account.SourceType = sourceType
	account.AppId = AppId
	account.Name = name
	account.Token = token
	account.RefreshToken = refreshToken
	account.TokenExpiriesTime = now + expiresTime*1000
	account.UserId = userId
	account.Username = username
	if err := EnsureAccountIdentityAvailable(db.Db, account.ID, account.Name, account.UserId); err != nil {
		helpers.AppLogger.Errorf("保存开放平台账号失败：%v", err)
		return nil
	}
	if err := db.Db.Session(&gorm.Session{Logger: logger.Discard}).Save(account).Error; err != nil {
		helpers.AppLogger.Errorf("保存开放平台账号失败：%v", err)
		return nil
	}
	cancelAccountPreload(previousSource, previousID)
	return account
}

// GetAccountByUserId 通过 userId 查询开放平台账号。
func GetAccountByUserId(userId string) (*Account, error) {
	if strings.TrimSpace(userId) == "" {
		return nil, gorm.ErrRecordNotFound
	}
	account := &Account{}
	err := db.Db.Where("provider_user_id = ?", userId).First(account).Error
	if err != nil {
		helpers.AppLogger.Errorf("查询开放平台账号失败：%v", err)
		return nil, err
	}
	return account, nil
}

// GetAccountById 通过 ID 查询开放平台账号。
func GetAccountById(id uint) (*Account, error) {
	account, err := ReadAccount(context.Background(), id)
	if err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Errorf("查询开放平台账号失败：%v", err)
	}
	return account, err
}

// ReadAccount 查询账号并返回原始错误，由调用方记录诊断。
func ReadAccount(ctx context.Context, id uint) (*Account, error) {
	return getAccountByIDWithDB(db.Db.WithContext(ctx), id)
}

func getAccountByIDWithDB(conn *gorm.DB, id uint) (*Account, error) {
	account := &Account{}
	err := conn.Where("id = ?", id).First(account).Error
	if err != nil {
		return nil, err
	}
	return account, nil
}

// GetAccountBySourceType 通过 sourceType 查询账号列表。
func GetAccountBySourceType(sourceType SourceType) ([]*Account, error) {
	accounts := []*Account{}
	err := db.Db.Where("source_type = ?", sourceType).Find(&accounts).Error
	if err != nil {
		helpers.AppLogger.Errorf("查询开放平台账号失败：%v", err)
		return nil, err
	}
	return accounts, nil
}

// GetAllAccount 查询账号列表，全部返回。
func GetAllAccount() ([]Account, error) {
	accounts, err := ReadAccounts(context.Background())
	if err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Errorf("查询开放平台账号失败：%v", err)
	}
	return accounts, err
}

// ReadAccounts 读取账号列表并返回原始错误，由调用方记录诊断。
func ReadAccounts(ctx context.Context) ([]Account, error) {
	var accounts []Account
	err := db.Db.WithContext(ctx).Order("id desc").Find(&accounts).Error
	if err != nil {
		return nil, err
	}
	return accounts, nil
}
