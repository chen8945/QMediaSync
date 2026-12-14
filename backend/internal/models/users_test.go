package models

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
)

func setupUsersTestDB(t *testing.T, modelsToMigrate ...any) {
	t.Helper()
	oldDB := db.Db
	testDb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	sqlDB, err := testDb.DB()
	if err != nil {
		t.Fatalf("读取测试数据库连接失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	db.Db = testDb
	t.Cleanup(func() {
		db.Db = oldDB
		_ = sqlDB.Close()
	})
	if err := db.Db.AutoMigrate(modelsToMigrate...); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
}

func TestCheckLoginRehashesLowCostPassword(t *testing.T) {
	setupUsersTestDB(t, &User{})

	hash, err := bcrypt.GenerateFromPassword([]byte("admin123"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("生成低成本密码失败: %v", err)
	}
	user := &User{Username: "admin", Password: string(hash)}
	if err := db.Db.Create(user).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}

	if _, err := CheckLogin("admin", "admin123"); err != nil {
		t.Fatalf("CheckLogin() error = %v", err)
	}

	var updated User
	if err := db.Db.First(&updated, user.ID).Error; err != nil {
		t.Fatalf("查询用户失败: %v", err)
	}
	cost, err := bcrypt.Cost([]byte(updated.Password))
	if err != nil {
		t.Fatalf("读取 bcrypt cost 失败: %v", err)
	}
	if cost < UserPasswordBcryptCost {
		t.Fatalf("bcrypt cost = %d, want >= %d", cost, UserPasswordBcryptCost)
	}
}

func setupInitialAdminTestDB(t *testing.T) {
	t.Helper()
	setupUsersTestDB(t, &User{})
}

func TestHasAnyUser(t *testing.T) {
	setupInitialAdminTestDB(t)

	hasUser, err := HasAnyUser()
	if err != nil {
		t.Fatalf("HasAnyUser() error = %v", err)
	}
	if hasUser {
		t.Fatal("空用户表 HasAnyUser() = true，期望 false")
	}

	if err := db.Db.Create(&User{Username: "admin", Password: "hashed"}).Error; err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	hasUser, err = HasAnyUser()
	if err != nil {
		t.Fatalf("HasAnyUser() after create error = %v", err)
	}
	if !hasUser {
		t.Fatal("已有用户时 HasAnyUser() = false，期望 true")
	}
}

func TestCreateInitialAdminCreatesHashedFirstUser(t *testing.T) {
	setupInitialAdminTestDB(t)

	user, err := CreateInitialAdmin(" admin ", "admin123")
	if err != nil {
		t.Fatalf("CreateInitialAdmin() error = %v", err)
	}
	if user.ID == 0 {
		t.Fatal("CreateInitialAdmin() 未返回已创建用户 ID")
	}
	if user.Username != "admin" {
		t.Fatalf("Username = %q，期望 admin", user.Username)
	}
	if user.Password == "admin123" {
		t.Fatal("用户密码不应以明文保存")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte("admin123")); err != nil {
		t.Fatalf("保存的密码哈希无法校验原始密码: %v", err)
	}
}

func TestCreateInitialAdminRejectsInvalidCredentials(t *testing.T) {
	setupInitialAdminTestDB(t)
	tests := []struct {
		name     string
		username string
		password string
	}{
		{name: "用户名过短失败", username: "ab", password: "admin123"},
		{name: "用户名过长失败", username: "abcdefghijklmnopqrstu", password: "admin123"},
		{name: "密码过短失败", username: "admin", password: "12345"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := CreateInitialAdmin(tt.username, tt.password); err == nil {
				t.Fatal("CreateInitialAdmin() error = nil，期望校验失败")
			}
		})
	}
}

func TestCreateInitialAdminRejectsWhenUserExists(t *testing.T) {
	setupInitialAdminTestDB(t)
	if _, err := CreateInitialAdmin("admin", "admin123"); err != nil {
		t.Fatalf("首次 CreateInitialAdmin() error = %v", err)
	}

	_, err := CreateInitialAdmin("other", "other123")
	if !errors.Is(err, ErrInitialAdminAlreadyExists) {
		t.Fatalf("第二次 CreateInitialAdmin() error = %v，期望 ErrInitialAdminAlreadyExists", err)
	}
}

func TestUserTableAllowsOnlyOneUser(t *testing.T) {
	setupInitialAdminTestDB(t)
	if err := db.Db.Create(&User{Username: "admin", Password: "hashed"}).Error; err != nil {
		t.Fatalf("创建首个用户失败: %v", err)
	}

	if err := db.Db.Create(&User{Username: "other", Password: "hashed"}).Error; err == nil {
		t.Fatal("创建第二个用户 error = nil，期望被唯一约束拒绝")
	}
}

func TestSaveUserTwoFactorDoesNotOverwriteChangedPasswordFromStaleUser(t *testing.T) {
	setupUsersTestDB(t, &User{}, &UserSession{})
	passwordHash, err := HashUserPassword("old-password")
	if err != nil {
		t.Fatalf("生成旧密码哈希失败: %v", err)
	}
	user := &User{Username: "admin", Password: passwordHash}
	if err := db.Db.Create(user).Error; err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	var staleUser User
	if err := db.Db.First(&staleUser, user.ID).Error; err != nil {
		t.Fatalf("读取陈旧用户失败: %v", err)
	}
	if changed, err := user.ChangeUsernameAndPasswordAndRevokeSessions("admin", "new-password"); err != nil || !changed {
		t.Fatalf("修改密码 changed=%t err=%v，期望成功", changed, err)
	}
	staleUser.TwoFactorPendingSecret = "pending-secret"
	if err := SaveUserTwoFactor(&staleUser); err != nil {
		t.Fatalf("保存两步验证草稿失败: %v", err)
	}
	if _, err := CheckLogin("admin", "old-password"); err == nil {
		t.Fatal("陈旧用户保存不应覆盖新密码")
	}
	if _, err := CheckLogin("admin", "new-password"); err != nil {
		t.Fatalf("新密码应保持可用: %v", err)
	}
}

func TestCheckLoginMissingUserUsesValidCost12DummyHash(t *testing.T) {
	setupInitialAdminTestDB(t)

	cost, err := bcrypt.Cost(dummyUserPasswordHash)
	if err != nil {
		t.Fatalf("解析内置 dummy bcrypt 哈希失败: %v", err)
	}
	if cost != UserPasswordBcryptCost {
		t.Fatalf("dummy bcrypt cost = %d, want %d", cost, UserPasswordBcryptCost)
	}

	if _, err := CheckLogin("nonexistent", "wrong-password"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("不存在用户应返回 gorm.ErrRecordNotFound，实际: %v", err)
	}
}

func TestUserCredentialWritesDoNotLeakSecretsToGormLogger(t *testing.T) {
	oldDB := db.Db
	oldAppLogger := helpers.AppLogger

	var sqlLog bytes.Buffer
	var appLog bytes.Buffer
	activeLogger := logger.New(log.New(&sqlLog, "", 0), logger.Config{
		SlowThreshold:             time.Nanosecond,
		LogLevel:                  logger.Warn,
		IgnoreRecordNotFoundError: true,
		ParameterizedQueries:      false,
		Colorful:                  false,
	})
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: activeLogger})
	if err != nil {
		t.Fatalf("open sqlite failed: %v", err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatalf("get sql.DB failed: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&appLog, "", 0)}
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = oldDB
		helpers.AppLogger = oldAppLogger
	})

	if err := db.Db.Session(&gorm.Session{Logger: logger.Discard}).AutoMigrate(&User{}, &UserSession{}); err != nil {
		t.Fatalf("migrate failed: %v", err)
	}

	const (
		totpSecret        = "aesgcm-totp-secret-sentinel-111"
		totpPendingSecret = "aesgcm-totp-pending-sentinel-222"
		rotatedHash       = "$2a$12$rotatedSentinelHashValueForTest0000000000000000000000"
	)

	sqlLog.Reset()
	appLog.Reset()

	// 1. CreateInitialAdmin
	created, err := CreateInitialAdmin("admin", "initial-pass-123")
	if err != nil {
		t.Fatalf("CreateInitialAdmin failed: %v", err)
	}
	initialHash := created.Password

	// 2. SaveUserTwoFactor
	created.TwoFactorEnabled = true
	created.TwoFactorSecret = totpSecret
	created.TwoFactorPendingSecret = totpPendingSecret
	if err := SaveUserTwoFactor(created); err != nil {
		t.Fatalf("SaveUserTwoFactor failed: %v", err)
	}

	// 3. ChangeUsernameAndPasswordHashAndRevokeSessions
	if changed, err := created.ChangeUsernameAndPasswordHashAndRevokeSessions("admin2", rotatedHash); err != nil || !changed {
		t.Fatalf("ChangeUsernameAndPasswordHashAndRevokeSessions changed=%t err=%v", changed, err)
	}

	// 4. EnsurePasswordHashCost (seed a low-cost hash silently, then upgrade under active logger)
	lowCostHashBytes, err := bcrypt.GenerateFromPassword([]byte("upgrade-pass-123"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("generate low-cost hash failed: %v", err)
	}
	lowCostHash := string(lowCostHashBytes)
	if err := db.Db.Session(&gorm.Session{Logger: logger.Discard}).Model(&User{}).Where("id = ?", created.ID).Update("password_hash", lowCostHash).Error; err != nil {
		t.Fatalf("seed low-cost hash failed: %v", err)
	}
	created.Password = lowCostHash
	created.EnsurePasswordHashCost("upgrade-pass-123")
	upgradedHash := created.Password
	if upgradedHash == lowCostHash {
		t.Fatal("EnsurePasswordHashCost did not upgrade password hash")
	}

	capturedSQL := sqlLog.String()
	capturedApp := appLog.String()
	for _, secret := range []string{initialHash, totpSecret, totpPendingSecret, rotatedHash, lowCostHash, upgradedHash} {
		if strings.Contains(capturedSQL, secret) {
			t.Fatalf("GORM SQL logger leaked user credential %q:\n%s", secret, capturedSQL)
		}
		if strings.Contains(capturedApp, secret) {
			t.Fatalf("AppLogger leaked user credential %q:\n%s", secret, capturedApp)
		}
	}
}
