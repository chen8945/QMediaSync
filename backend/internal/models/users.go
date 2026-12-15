package models

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
)

type User struct {
	BaseModel
	SingletonKey           uint8  `gorm:"uniqueIndex;not null;default:1" json:"-"`
	Username               string `gorm:"unique;not null" json:"username"`
	Password               string `gorm:"column:password_hash;not null" json:"-"`
	TwoFactorEnabled       bool   `gorm:"default:false" json:"two_factor_enabled"` // 是否启用两步验证
	TwoFactorSecret        string `gorm:"type:text" json:"-"`                      // 加密后的 TOTP 密钥
	TwoFactorPendingSecret string `gorm:"type:text" json:"-"`                      // 启用确认前的加密 TOTP 密钥
}

// 表名
func (User) TableName() string {
	return "users"
}

func (user *User) BeforeCreate(tx *gorm.DB) error {
	user.SingletonKey = 1
	return nil
}

// IsTwoFactorEnabled 判断用户是否启用两步验证
func (user *User) IsTwoFactorEnabled() bool {
	return user != nil && user.TwoFactorEnabled && user.TwoFactorSecret != ""
}

// EnableTwoFactor 启用两步验证
func (user *User) EnableTwoFactor(encryptedSecret string) {
	user.TwoFactorEnabled = true
	user.TwoFactorSecret = encryptedSecret
	user.TwoFactorPendingSecret = ""
}

// DisableTwoFactor 关闭两步验证
func (user *User) DisableTwoFactor() {
	user.TwoFactorEnabled = false
	user.TwoFactorSecret = ""
	user.TwoFactorPendingSecret = ""
}

// SaveUserTwoFactor 保存用户的两步验证状态。
func SaveUserTwoFactor(user *User) error {
	if err := db.Db.Session(&gorm.Session{Logger: logger.Discard}).Model(&User{}).Where("id = ?", user.ID).Updates(map[string]any{
		"two_factor_enabled":        user.TwoFactorEnabled,
		"two_factor_secret":         user.TwoFactorSecret,
		"two_factor_pending_secret": user.TwoFactorPendingSecret,
	}).Error; err != nil {
		helpers.AppLogger.Errorf("保存用户失败：%v", err)
		return err
	}
	return nil
}

var (
	passwordBcryptCostOverride atomic.Int32
	dummyPasswordHashOverride  atomic.Pointer[[]byte]
	minCostDummyHashOnce       sync.Once
	minCostDummyHashValue      []byte
)

// EffectivePasswordBcryptCost 返回当前生效的 bcrypt 成本；生产固定为 UserPasswordBcryptCost。
func EffectivePasswordBcryptCost() int {
	if override := int(passwordBcryptCostOverride.Load()); override >= bcrypt.MinCost && override <= bcrypt.MaxCost {
		return override
	}
	return UserPasswordBcryptCost
}

// OverridePasswordBcryptCostForTest 仅供测试覆盖 bcrypt 密码成本与虚拟校验哈希，返回还原函数。
func OverridePasswordBcryptCostForTest(cost int) func() {
	prevCost := passwordBcryptCostOverride.Swap(int32(cost))
	var nextDummy *[]byte
	if cost == bcrypt.MinCost {
		minCostDummyHashOnce.Do(func() {
			if h, err := bcrypt.GenerateFromPassword([]byte("dummy-min-cost-password"), bcrypt.MinCost); err == nil {
				minCostDummyHashValue = h
			}
		})
		if len(minCostDummyHashValue) > 0 {
			h := minCostDummyHashValue
			nextDummy = &h
		}
	} else if cost >= bcrypt.MinCost && cost < UserPasswordBcryptCost {
		if h, err := bcrypt.GenerateFromPassword([]byte("dummy-test-password"), cost); err == nil {
			nextDummy = &h
		}
	}
	prevDummy := dummyPasswordHashOverride.Swap(nextDummy)
	return func() {
		passwordBcryptCostOverride.Store(prevCost)
		dummyPasswordHashOverride.Store(prevDummy)
	}
}

func HashUserPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), EffectivePasswordBcryptCost())
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

var (
	ErrInitialAdminAlreadyExists = errors.New("初始管理员已创建")
	ErrNewPasswordMatchesCurrent = errors.New("新密码不能与当前密码相同")
	ErrUserCredentialsUnchanged  = errors.New("用户名和密码未发生变化")
)

// HasAnyUser 判断用户表中是否已有用户。
func HasAnyUser() (bool, error) {
	var count int64
	if err := db.Db.Model(&User{}).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// CreateInitialAdmin 创建首个管理员用户。
func CreateInitialAdmin(username string, password string) (*User, error) {
	username = strings.TrimSpace(username)
	if err := ValidateUserCredentials(username, password); err != nil {
		return nil, err
	}

	var created User
	if err := db.Db.Session(&gorm.Session{Logger: logger.Discard}).Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&User{}).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return ErrInitialAdminAlreadyExists
		}
		hash, err := HashUserPassword(password)
		if err != nil {
			return err
		}
		created = User{SingletonKey: 1, Username: username, Password: hash}
		return tx.Create(&created).Error
	}); err != nil {
		return nil, err
	}

	return &created, nil
}

// ChangeUsernameAndPasswordHashAndRevokeSessions 使用已预计算的密码哈希在数据库事务内更新用户凭据并撤销全部浏览器会话。
// 本方法不执行任何 bcrypt 运算，供调用方在锁外完成密码哈希后调用。
func (user *User) ChangeUsernameAndPasswordHashAndRevokeSessions(newUsername, newPasswordHash string) (bool, error) {
	newUsername = strings.TrimSpace(newUsername)
	if newUsername == user.Username && newPasswordHash == "" {
		return false, ErrUserCredentialsUnchanged
	}
	if err := ValidateUserUsername(newUsername); err != nil {
		return false, err
	}
	updates := map[string]any{
		"username": newUsername,
	}
	if newPasswordHash != "" {
		updates["password_hash"] = newPasswordHash
	}
	if err := db.Db.Session(&gorm.Session{Logger: logger.Discard}).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&User{}).Where("id = ?", user.ID).Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		if err := RevokeAllUserSessionsTx(tx, user.ID, "credential_changed"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return false, err
	}
	user.Username = newUsername
	if newPasswordHash != "" {
		user.Password = newPasswordHash
	}
	return true, nil
}

// ChangeUsernameAndPasswordAndRevokeSessions 修改用户凭据并撤销全部浏览器会话。
func (user *User) ChangeUsernameAndPasswordAndRevokeSessions(username, newPassword string) (bool, error) {
	username = strings.TrimSpace(username)
	if username == user.Username && newPassword == "" {
		return false, ErrUserCredentialsUnchanged
	}
	if err := ValidateUserUsername(username); err != nil {
		return false, err
	}
	var newPasswordHash string
	if newPassword != "" {
		if err := ValidateUserPassword(newPassword); err != nil {
			return false, err
		}
		if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(newPassword)); err == nil {
			return false, ErrNewPasswordMatchesCurrent
		} else if !errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
			return false, fmt.Errorf("比较新旧密码: %w", err)
		}
		hash, err := HashUserPassword(newPassword)
		if err != nil {
			helpers.AppLogger.Warnf("生成用户新密码失败：%v", err)
			return false, err
		}
		newPasswordHash = hash
	}
	return user.ChangeUsernameAndPasswordHashAndRevokeSessions(username, newPasswordHash)
}

var dummyUserPasswordHash = []byte("$2a$12$eyXtxzcmLswyVNzJEfNzkexUN6v3Zub6t1KtlbxNsdmuKhKBOczV2")

// CompareDummyPassword 在用户名不存在时执行与真实用户同等成本的密码校验，消除计时差异。
func CompareDummyPassword(password string) {
	target := dummyUserPasswordHash
	if override := dummyPasswordHashOverride.Load(); override != nil && len(*override) > 0 {
		target = *override
	}
	_ = bcrypt.CompareHashAndPassword(target, []byte(password))
}

// 根据用户 ID 查询用户
func GetUserById(userId uint) (*User, error) {
	user := &User{}
	result := db.Db.First(user, userId)
	if result.Error != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("查询用户失败：%v", result.Error)
		}
		// 返回查询错误，由调用方区分记录不存在和内部故障。
		return user, result.Error
	}
	return user, nil
}

// 根据用户名查询用户
// 如果没有找到，则返回一个空的 User 对象和 nil 错误
func GetUserByUsername(username string) (*User, error) {
	user := &User{}
	result := db.Db.First(user, "username = ?", username)
	if result.Error != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("根据用户名查询用户失败：%v", result.Error)
		}
		// 如果没有，则返回 nil
		return user, result.Error
	}
	return user, nil
}

// 检查用户名和密码是否匹配
// 如果匹配，则返回用户对象，否则返回错误
func CheckLogin(username, password string) (*User, error) {
	user, err := GetUserByUsername(username)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			CompareDummyPassword(password)
		}
		return nil, err
	}
	if user.ID == 0 {
		CompareDummyPassword(password)
		return nil, gorm.ErrRecordNotFound
	}
	// helpers.AppLogger.Infof("检查用户 %s 的密码：%s => %s", username, password, user.Password)
	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(password)); err != nil {
		return nil, err
	}
	user.ensurePasswordHashCost(password)
	return user, nil
}

// EnsurePasswordHashCost 在密码哈希成本低于当前要求时升级存储。
func (user *User) EnsurePasswordHashCost(password string) {
	user.ensurePasswordHashCost(password)
}

func (user *User) ensurePasswordHashCost(password string) {
	cost, err := bcrypt.Cost([]byte(user.Password))
	if err != nil || cost >= EffectivePasswordBcryptCost() {
		return
	}
	nextHash, err := HashUserPassword(password)
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("升级用户密码哈希成本失败：%v", err)
		}
		return
	}
	result := db.Db.Session(&gorm.Session{Logger: logger.Discard}).Model(&User{}).
		Where("id = ? AND password_hash = ?", user.ID, user.Password).
		Update("password_hash", nextHash)
	if result.Error != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("保存升级后的用户密码哈希失败：%v", result.Error)
		}
		return
	}
	if result.RowsAffected == 0 {
		return
	}
	user.Password = nextHash
}

// GetPwd 给密码加密
func GetPwd(pwd string) ([]byte, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(pwd), EffectivePasswordBcryptCost())
	return hash, err
}
