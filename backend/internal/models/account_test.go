package models

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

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

func TestClearTokenRedactsSecretsInDBAndMemory(t *testing.T) {
	t.Run("ClearToken", func(t *testing.T) {
		setupOpenListAccountTest(t)
		const (
			rawAccess   = "access-secret-token-12345"
			rawRefresh  = "refresh-secret-token-67890"
			rawPassword = "account-password-secret-99"
			querySecret = "query-secret-value-55555"
		)
		account := &Account{
			Name:         "redact-clear-token",
			SourceType:   SourceType115,
			Token:        rawAccess,
			RefreshToken: rawRefresh,
			Password:     rawPassword,
			UserId:       "user-redact-1",
		}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatalf("创建测试账号失败: %v", err)
		}

		rawReason := "刷新失败 https://passportapi.115.com/open/refreshToken?refresh_token=" + rawRefresh +
			"&access_token=" + rawAccess + "&client_secret=" + querySecret +
			" echoed " + rawAccess + " " + rawRefresh + " " + rawPassword
		account.ClearToken(rawReason)

		var saved Account
		if err := db.Db.First(&saved, account.ID).Error; err != nil {
			t.Fatalf("重新读取账号失败: %v", err)
		}
		for label, got := range map[string]string{
			"memory": account.TokenFailedReason,
			"db":     saved.TokenFailedReason,
		} {
			for _, forbidden := range []string{rawAccess, rawRefresh, rawPassword, querySecret, "client_secret="} {
				if strings.Contains(got, forbidden) {
					t.Fatalf("%s token_error 泄露敏感凭据 %q: %q", label, forbidden, got)
				}
			}
			if !strings.Contains(got, "https://passportapi.115.com") || !strings.Contains(got, "******") {
				t.Fatalf("%s token_error 未保留来源或脱敏标记: %q", label, got)
			}
		}
		if account.Token != "" || account.RefreshToken != "" || account.TokenExpiriesTime != 0 {
			t.Fatalf("内存凭据未清空: %+v", account)
		}
		if saved.Token != "" || saved.RefreshToken != "" || saved.TokenExpiriesTime != 0 {
			t.Fatalf("数据库凭据未清空: %+v", saved)
		}
	})

	t.Run("ClearTokenIfCredentialsMatch", func(t *testing.T) {
		setupOpenListAccountTest(t)
		const (
			expectedAccess  = "expected-access-token-abcde"
			expectedRefresh = "expected-refresh-token-fghij"
			rawPassword     = "openlist-pass-secret-klmno"
			querySecret     = "extra-query-secret-pqrst"
		)
		account := &Account{
			Name:         "redact-clear-if-match",
			SourceType:   SourceTypeBaiduPan,
			Token:        expectedAccess,
			RefreshToken: expectedRefresh,
			Password:     rawPassword,
			UserId:       "user-redact-2",
		}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatalf("创建测试账号失败: %v", err)
		}

		// 模拟内存中凭据字段为空，仅通过 expected 参数传入请求开始时的凭据快照。
		handle := &Account{
			BaseModel:  BaseModel{ID: account.ID},
			SourceType: account.SourceType,
			Password:   rawPassword,
		}
		rawReason := "invalid_grant url=https://openapi.baidu.com/oauth/2.0/token?refresh_token=" + expectedRefresh +
			"&secret=" + querySecret + " raw_access=" + expectedAccess + " raw_refresh=" + expectedRefresh + " pass=" + rawPassword
		if !handle.ClearTokenIfCredentialsMatch(expectedAccess, expectedRefresh, rawReason) {
			t.Fatal("ClearTokenIfCredentialsMatch 应匹配并清空凭据")
		}

		var saved Account
		if err := db.Db.First(&saved, account.ID).Error; err != nil {
			t.Fatalf("重新读取账号失败: %v", err)
		}
		for label, got := range map[string]string{
			"memory": handle.TokenFailedReason,
			"db":     saved.TokenFailedReason,
		} {
			for _, forbidden := range []string{expectedAccess, expectedRefresh, rawPassword, querySecret, "secret="} {
				if strings.Contains(got, forbidden) {
					t.Fatalf("%s token_error 泄露敏感凭据 %q: %q", label, forbidden, got)
				}
			}
			if !strings.Contains(got, "https://openapi.baidu.com") || !strings.Contains(got, "******") {
				t.Fatalf("%s token_error 未保留来源或脱敏标记: %q", label, got)
			}
		}
		if handle.TokenFailedReason != saved.TokenFailedReason {
			t.Fatalf("内存与数据库脱敏结果不一致: memory=%q db=%q", handle.TokenFailedReason, saved.TokenFailedReason)
		}
	})
}

func TestAccountTokenWritesDoNotLeakSecretsToGormLogger(t *testing.T) {
	oldDB := db.Db
	oldAppLogger := helpers.AppLogger
	oldOpenListLog := helpers.OpenListLog
	var sqlLog bytes.Buffer
	var appLog bytes.Buffer

	gormLogger := logger.New(log.New(&sqlLog, "", 0), logger.Config{
		SlowThreshold:             time.Nanosecond,
		LogLevel:                  logger.Info,
		IgnoreRecordNotFoundError: false,
		Colorful:                  false,
	})
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: gormLogger})
	if err != nil {
		t.Fatalf("open test db failed: %v", err)
	}
	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatalf("get sql db failed: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	db.Db = testDB
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&appLog, "", 0)}
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		_ = sqlDB.Close()
		db.Db = oldDB
		helpers.AppLogger = oldAppLogger
		helpers.OpenListLog = oldOpenListLog
	})

	if err := db.Db.AutoMigrate(&Account{}); err != nil {
		t.Fatalf("migrate Account failed: %v", err)
	}

	const (
		existingAccess  = "existing-secret-access-aaa111"
		existingRefresh = "existing-secret-refresh-bbb222"
		dupAccess115    = "dup-v115-secret-access-ccc333"
		dupRefresh115   = "dup-v115-secret-refresh-ddd444"
		dupAccessBaidu  = "dup-baidu-secret-access-eee555"
		dupRefreshBaidu = "dup-baidu-secret-refresh-fff666"
		rotatedAccess   = "rotated-secret-access-ggg777"
		rotatedRefresh  = "rotated-secret-refresh-hhh888"
		fullAccess      = "full-create-secret-access-iii999"
		fullRefresh     = "full-create-secret-refresh-jjj000"
	)

	// 先创建占位的已绑定账号，用于触发 duplicate provider_user_id 唯一索引错误。
	owner := &Account{
		Name:         "owner-account",
		SourceType:   SourceType115,
		Token:        existingAccess,
		RefreshToken: existingRefresh,
		UserId:       "dup-provider-user",
	}
	if err := db.Db.Session(&gorm.Session{Logger: logger.Discard}).Create(owner).Error; err != nil {
		t.Fatalf("seed owner failed: %v", err)
	}
	pending115 := &Account{Name: "pending-115", SourceType: SourceType115}
	pendingBaidu := &Account{Name: "pending-baidu", SourceType: SourceTypeBaiduPan}
	if err := db.Db.Session(&gorm.Session{Logger: logger.Discard}).Create([]*Account{pending115, pendingBaidu}).Error; err != nil {
		t.Fatalf("seed pending accounts failed: %v", err)
	}

	sqlLog.Reset()
	appLog.Reset()

	// 1. updateAccountWithIdentity (115 duplicate binding -> SQL unique error)
	if err := pending115.PersistV115Authorization(V115AuthorizationUpdate{
		AppID:          "100197849",
		AppName:        "QMediaSync",
		AuthSourceType: cloudtypes.SourceTypeBuiltInAppID,
		AuthProvider:   cloudtypes.ProviderOfficialPKCE,
		Token:          dupAccess115,
		RefreshToken:   dupRefresh115,
		ExpiresIn:      3600,
		UserID:         "dup-provider-user",
		Username:       "dup-user",
	}); !errors.Is(err, ErrAccountUserIDTaken) {
		t.Fatalf("PersistV115Authorization duplicate binding err = %v, want ErrAccountUserIDTaken", err)
	}

	// 2. updateAccountWithIdentity (BaiduPan duplicate binding -> SQL unique error)
	if err := pendingBaidu.PersistBaiDuPanAuthorization(dupAccessBaidu, dupRefreshBaidu, 3600, "dup-provider-user", "dup-user"); !errors.Is(err, ErrAccountUserIDTaken) {
		t.Fatalf("PersistBaiDuPanAuthorization duplicate binding err = %v, want ErrAccountUserIDTaken", err)
	}

	// 3. persistAccountTokenFields (UpdateTokenIfCurrent & ClearTokenIfCurrent)
	if !owner.UpdateTokenIfCurrent(rotatedAccess, rotatedRefresh, 3600) {
		t.Fatal("UpdateTokenIfCurrent should succeed")
	}
	if !owner.ClearTokenIfCurrent("expired") {
		t.Fatal("ClearTokenIfCurrent should succeed")
	}

	// 4. CreateAccountFull
	created := CreateAccountFull(SourceType115, "app-full", "full-account", fullAccess, fullRefresh, "full-user-id", "full-user", 3600)
	if created == nil || created.ID == 0 {
		t.Fatal("CreateAccountFull should create account")
	}

	capturedSQL := sqlLog.String()
	capturedApp := appLog.String()
	for _, secret := range []string{
		existingAccess, existingRefresh,
		dupAccess115, dupRefresh115,
		dupAccessBaidu, dupRefreshBaidu,
		rotatedAccess, rotatedRefresh,
		fullAccess, fullRefresh,
	} {
		if strings.Contains(capturedSQL, secret) {
			t.Fatalf("GORM SQL logger leaked plaintext token %q:\n%s", secret, capturedSQL)
		}
		if strings.Contains(capturedApp, secret) {
			t.Fatalf("AppLogger leaked plaintext token %q:\n%s", secret, capturedApp)
		}
	}
}

func TestReadAccountsOrdersByIDAsc(t *testing.T) {
	setupOpenListAccountTest(t)
	for _, acc := range []*Account{
		{BaseModel: BaseModel{ID: 30}, Name: "acc-30", SourceType: SourceType115},
		{BaseModel: BaseModel{ID: 10}, Name: "acc-10", SourceType: SourceType115},
		{BaseModel: BaseModel{ID: 20}, Name: "acc-20", SourceType: SourceType115},
	} {
		if err := db.Db.Create(acc).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Db.Model(&Account{}).Where("id = ?", 10).Update("name", "acc-10-updated").Error; err != nil {
		t.Fatal(err)
	}

	var sawOrderAsc bool
	const cb = "test:account_order_asc"
	if err := db.Db.Callback().Query().After("gorm:query").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "accounts" && strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "order by id asc") {
			sawOrderAsc = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(cb) })

	got, err := ReadAccounts(context.Background())
	if err != nil {
		t.Fatalf("ReadAccounts error = %v", err)
	}
	if len(got) != 3 || got[0].ID != 10 || got[1].ID != 20 || got[2].ID != 30 {
		t.Fatalf("账号列表未按 id ASC 返回：%+v", got)
	}
	if !sawOrderAsc {
		t.Fatal("ReadAccounts 未生成 ORDER BY id ASC 子句")
	}
}
