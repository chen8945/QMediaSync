package models

import (
	"errors"
	"io"
	"log"
	"testing"

	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
)

func setupOpenListAccountTest(t *testing.T) {
	t.Helper()
	oldDB := db.Db
	oldAppLogger := helpers.AppLogger
	oldOpenListLog := helpers.OpenListLog
	t.Cleanup(func() {
		db.Db = oldDB
		helpers.AppLogger = oldAppLogger
		helpers.OpenListLog = oldOpenListLog
	})

	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDB
	if err := db.Db.AutoMigrate(&Account{}); err != nil {
		t.Fatalf("迁移 Account 失败: %v", err)
	}
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
}

func TestAccountIdentityIndexesAllowTemporaryEmptyValuesAndRejectDuplicates(t *testing.T) {
	setupOpenListAccountTest(t)

	if !db.Db.Migrator().HasIndex(&Account{}, accountNameUniqueIndexName) || !db.Db.Migrator().HasIndex(&Account{}, accountUserIDUniqueIndexName) {
		t.Fatal("Account 应创建 Name 和 UserId 非空唯一索引")
	}
	if err := db.Db.Create([]*Account{
		{Name: "", UserId: ""},
		{Name: "", UserId: ""},
	}).Error; err != nil {
		t.Fatalf("临时账号的空 Name/UserId 不应互相冲突: %v", err)
	}
	if err := db.Db.Create(&Account{Name: "家庭账号", UserId: "user-1"}).Error; err != nil {
		t.Fatalf("创建首个账号失败: %v", err)
	}
	if err := db.Db.Create(&Account{Name: "家庭账号", UserId: "user-2"}).Error; err == nil {
		t.Fatal("重复 Name 应被唯一索引拒绝")
	}
	if err := db.Db.Create(&Account{Name: "另一账号", UserId: "user-1"}).Error; err == nil {
		t.Fatal("重复 UserId 应被唯一索引拒绝")
	}
}

func TestStaleTokenRefreshCannotOverwriteNewAuthorization(t *testing.T) {
	setupOpenListAccountTest(t)
	account := &Account{
		SourceType:   SourceType115,
		AppId:        "old-app",
		Token:        "old-token",
		RefreshToken: "old-refresh",
		UserId:       "old-user",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建旧授权账号失败: %v", err)
	}
	staleAccount := *account

	replacement := &Account{}
	if err := db.Db.First(replacement, account.ID).Error; err != nil {
		t.Fatalf("读取更换授权账号失败: %v", err)
	}
	if err := replacement.PersistV115Authorization(V115AuthorizationUpdate{
		AppID:          "100197849",
		AppName:        "QMediaSync",
		AuthSourceType: cloudtypes.SourceTypeBuiltInAppID,
		AuthProvider:   cloudtypes.ProviderOfficialPKCE,
		Token:          "new-token",
		RefreshToken:   "new-refresh",
		ExpiresIn:      3600,
		UserID:         "new-user",
		Username:       "新用户",
	}); err != nil {
		t.Fatalf("替换授权失败: %v", err)
	}

	if staleAccount.UpdateTokenIfCurrent("stale-token", "stale-refresh", 3600) {
		t.Fatal("旧刷新结果不应覆盖新授权")
	}
	if staleAccount.ClearTokenIfCurrent("旧刷新失败") {
		t.Fatal("旧刷新失败不应清空新授权")
	}

	var saved Account
	if err := db.Db.First(&saved, account.ID).Error; err != nil {
		t.Fatalf("读取最终账号失败: %v", err)
	}
	if saved.Token != "new-token" || saved.RefreshToken != "new-refresh" || saved.UserId != "new-user" {
		t.Fatalf("旧刷新结果改变了新授权: %#v", saved)
	}
}

func TestCreateAccountFullReusesUniqueUserID(t *testing.T) {
	setupOpenListAccountTest(t)

	first := CreateAccountFull(SourceType115, "app", "第一个账号", "token-1", "refresh-1", "same-user", "用户", 3600)
	second := CreateAccountFull(SourceType115, "app", "第二个账号", "token-2", "refresh-2", "same-user", "用户", 3600)
	if first == nil || second == nil {
		t.Fatal("相同 user_id 的账号应复用已有记录")
	}
	if first.ID != second.ID {
		t.Fatalf("相同 user_id 应复用同一记录: first=%d second=%d", first.ID, second.ID)
	}
	var count int64
	if err := db.Db.Model(&Account{}).Where("provider_user_id = ?", "same-user").Count(&count).Error; err != nil {
		t.Fatalf("统计 user_id 失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("相同 user_id 应只保留一条记录，实际 %d 条", count)
	}
}

func TestAccountDeleteChecksDirectoryUploadRules(t *testing.T) {
	setupOpenListAccountTest(t)
	if err := db.Db.AutoMigrate(&SyncPath{}, &DirectoryUploadRule{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}

	account := &Account{Name: "rule-bound-account", SourceType: SourceType115, Token: "tok"}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	rule := &DirectoryUploadRule{
		AccountId:      account.ID,
		SourceType:     SourceType115,
		Name:           "独立目录监控",
		MonitorPath:    t.TempDir(),
		RemoteRootPath: "/remote/uploads",
		RemoteRootId:   "cid-1",
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatalf("创建独立目录监控规则失败: %v", err)
	}

	idCalls, sourceCalls := captureAccountChangeHooks(t)

	err := account.Delete()
	if !errors.Is(err, ErrAccountHasDirectoryUploadRules) {
		t.Fatalf("删除有关联独立目录监控规则的账号返回 %v，期望 ErrAccountHasDirectoryUploadRules", err)
	}
	if len(*idCalls) != 0 || len(*sourceCalls) != 0 {
		t.Fatalf("拒绝删除不应触发账号变更回调: id=%v source=%v", *idCalls, *sourceCalls)
	}

	var remainingAccounts int64
	if err := db.Db.Model(&Account{}).Where("id = ?", account.ID).Count(&remainingAccounts).Error; err != nil || remainingAccounts != 1 {
		t.Fatalf("拒绝删除后账号应保留: count=%d err=%v", remainingAccounts, err)
	}
	var remainingRules int64
	if err := db.Db.Model(&DirectoryUploadRule{}).Where("id = ?", rule.ID).Count(&remainingRules).Error; err != nil || remainingRules != 1 {
		t.Fatalf("拒绝删除后独立目录监控规则应保留: count=%d err=%v", remainingRules, err)
	}

	syncPath := &SyncPath{AccountId: account.ID, SourceType: SourceType115, BaseCid: "cid-sp"}
	if err := db.Db.Create(syncPath).Error; err != nil {
		t.Fatalf("创建同步目录失败: %v", err)
	}
	if err := account.Delete(); !errors.Is(err, ErrAccountHasSyncPaths) {
		t.Fatalf("同时存在同步目录与规则时返回 %v，期望 ErrAccountHasSyncPaths", err)
	}

	if err := db.Db.Delete(syncPath).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Delete(rule).Error; err != nil {
		t.Fatal(err)
	}
	if err := account.Delete(); err != nil {
		t.Fatalf("清理关联后删除账号失败: %v", err)
	}
	if len(*idCalls) != 1 || (*idCalls)[0] != account.ID {
		t.Fatalf("删除成功后应触发一次账号变更回调: %v", *idCalls)
	}
}
