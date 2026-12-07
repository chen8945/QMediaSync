package models

import (
	"errors"
	"sync"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	v115auth "qmediasync/internal/v115/auth"
)

type recordedAccountChange struct {
	sourceType SourceType
	accountID  uint
}

func captureAccountChangeHooks(t *testing.T) (*[]uint, *[]recordedAccountChange) {
	t.Helper()
	var mu sync.Mutex
	var idCalls []uint
	var sourceCalls []recordedAccountChange
	SetOnAccountChangedHook(func(accountID uint) {
		mu.Lock()
		idCalls = append(idCalls, accountID)
		mu.Unlock()
	})
	SetOnAccountSourceChangedHook(func(sourceType SourceType, accountID uint) {
		mu.Lock()
		sourceCalls = append(sourceCalls, recordedAccountChange{sourceType: sourceType, accountID: accountID})
		mu.Unlock()
	})
	t.Cleanup(func() {
		SetOnAccountChangedHook(nil)
		SetOnAccountSourceChangedHook(nil)
	})
	return &idCalls, &sourceCalls
}

func TestAccountCommitNotifiesAccountChangedHooks(t *testing.T) {
	source := v115auth.Source{SourceType: v115auth.SourceTypeBuiltInAppID, Provider: v115auth.ProviderOfficialPKCE, AppID: "100197849"}
	for _, test := range []struct {
		name string
		run  func(*testing.T, *Account)
	}{
		{"token_refresh", func(t *testing.T, account *Account) {
			if !account.UpdateToken("new-token", "new-refresh", 3600) {
				t.Fatal("更新 Token 失败")
			}
		}},
		{"conditional_refresh", func(t *testing.T, account *Account) {
			if err := account.TryUpdateTokenIfCurrent("new-token", "new-refresh", 3600); err != nil {
				t.Fatal(err)
			}
		}},
		{"clear_token", func(t *testing.T, account *Account) { account.ClearToken("invalid") }},
		{"conditional_clear", func(t *testing.T, account *Account) {
			if !account.ClearTokenIfCredentialsMatch("old-token", "old-refresh", "invalid") {
				t.Fatal("条件清除失败")
			}
		}},
		{"user_identity", func(t *testing.T, account *Account) {
			if !account.UpdateUser("new-user", "new name") {
				t.Fatal("身份更新失败")
			}
		}},
		{"authorization", func(t *testing.T, account *Account) {
			if err := account.ReplaceV115Authorization(source, "new-token", "new-refresh", 3600, "new-user", "new name"); err != nil {
				t.Fatal(err)
			}
		}},
		{"legacy_authorization", func(t *testing.T, account *Account) {
			if err := account.UpdateV115Authorization(source, "new-token", "new-refresh", 3600, "new-user", "new name"); err != nil {
				t.Fatal(err)
			}
		}},
		{"existing_full_account", func(t *testing.T, account *Account) {
			if CreateAccountFull(SourceType115, "new-app", "existing", "new-token", "new-refresh", account.UserId, "new name", 3600) == nil {
				t.Fatal("已有账号覆盖失败")
			}
		}},
		{"delete", func(t *testing.T, account *Account) {
			if err := db.Db.AutoMigrate(&SyncPath{}); err != nil {
				t.Fatal(err)
			}
			if err := account.Delete(); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			setupOpenListAccountTest(t)
			account := &Account{SourceType: SourceType115, AppId: "old-app", UserId: "old-user", Token: "old-token", RefreshToken: "old-refresh"}
			if err := db.Db.Create(account).Error; err != nil {
				t.Fatal(err)
			}
			idCalls, sourceCalls := captureAccountChangeHooks(t)
			test.run(t, account)
			if len(*idCalls) != 1 || (*idCalls)[0] != account.ID {
				t.Fatalf("账号变更回调调用 = %v，期望 [%d]", *idCalls, account.ID)
			}
			if len(*sourceCalls) != 1 || (*sourceCalls)[0] != (recordedAccountChange{sourceType: SourceType115, accountID: account.ID}) {
				t.Fatalf("带来源账号变更回调调用 = %v，期望 [{115 %d}]", *sourceCalls, account.ID)
			}
		})
	}
}

func TestAccountFailedWriteDoesNotNotifyChangedHooks(t *testing.T) {
	for _, test := range []string{"database_failure", "delete_lookup_failure", "stale_refresh", "stale_clear", "duplicate_identity", "missing_account"} {
		t.Run(test, func(t *testing.T) {
			setupOpenListAccountTest(t)
			account := &Account{SourceType: SourceType115, UserId: "old-user", Token: "old-token", RefreshToken: "old-refresh"}
			if err := db.Db.Create(account).Error; err != nil {
				t.Fatal(err)
			}
			idCalls, sourceCalls := captureAccountChangeHooks(t)
			switch test {
			case "database_failure":
				if err := db.Db.Callback().Update().Before("gorm:update").Register("test:preload_commit_failure", func(tx *gorm.DB) { tx.AddError(errors.New("write failed")) }); err != nil {
					t.Fatal(err)
				}
				if account.UpdateToken("new", "refresh", 3600) {
					t.Fatal("失败写入被接受")
				}
			case "delete_lookup_failure":
				if err := db.Db.AutoMigrate(&SyncPath{}); err != nil {
					t.Fatal(err)
				}
				lookupErr := errors.New("sync path lookup failed")
				if err := db.Db.Callback().Query().After("gorm:query").Register("test:preload_delete_lookup_failure", func(tx *gorm.DB) {
					if tx.Statement.Table == "sync_paths" {
						tx.AddError(lookupErr)
					}
				}); err != nil {
					t.Fatal(err)
				}
				deleteErr := account.Delete()
				if err := db.Db.Callback().Query().Remove("test:preload_delete_lookup_failure"); err != nil {
					t.Fatal(err)
				}
				if !errors.Is(deleteErr, lookupErr) {
					t.Fatalf("删除未返回原始查询错误: %v", deleteErr)
				}
			case "stale_refresh", "stale_clear":
				account.Token = "stale-token"
				if test == "stale_refresh" && account.UpdateTokenIfCurrent("new", "refresh", 3600) {
					t.Fatal("过期刷新被接受")
				}
				if test == "stale_clear" && account.ClearTokenIfCurrent("stale failure") {
					t.Fatal("过期清除被接受")
				}
			case "duplicate_identity":
				if err := db.Db.Create(&Account{SourceType: SourceType115, UserId: "occupied"}).Error; err != nil {
					t.Fatal(err)
				}
				if account.UpdateUser("occupied", "name") {
					t.Fatal("重复身份被接受")
				}
			case "missing_account":
				if err := db.Db.Delete(account).Error; err != nil {
					t.Fatal(err)
				}
				if account.UpdateUser("new-user", "name") {
					t.Fatal("不存在账号的身份更新被接受")
				}
			}
			if len(*idCalls) != 0 || len(*sourceCalls) != 0 {
				t.Fatalf("未提交的账号更新错误触发了回调：id=%v source=%v", *idCalls, *sourceCalls)
			}
		})
	}
}

func TestBaiduAuthorizationNotifiesAccountChangedHooks(t *testing.T) {
	setupOpenListAccountTest(t)
	account := &Account{SourceType: SourceTypeBaiduPan, UserId: "old-user", Token: "old-token", RefreshToken: "old-refresh"}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	idCalls, sourceCalls := captureAccountChangeHooks(t)
	if err := account.ReplaceBaiDuPanAuthorization("new-token", "new-refresh", 3600, "new-user", "name"); err != nil {
		t.Fatal(err)
	}
	if len(*idCalls) != 1 || (*idCalls)[0] != account.ID {
		t.Fatalf("百度授权更新未触发账号变更回调：%v", *idCalls)
	}
	if len(*sourceCalls) != 1 || (*sourceCalls)[0] != (recordedAccountChange{sourceType: SourceTypeBaiduPan, accountID: account.ID}) {
		t.Fatalf("百度授权更新未触发带来源变更回调：%v", *sourceCalls)
	}
}

func TestAccountChangedHookConcurrentSwapAndNotify(t *testing.T) {
	t.Cleanup(func() {
		SetOnAccountChangedHook(nil)
		SetOnAccountSourceChangedHook(nil)
	})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 50 {
				if (i+j)%2 == 0 {
					SetOnAccountChangedHook(func(uint) {})
					SetOnAccountSourceChangedHook(func(SourceType, uint) {})
				} else {
					SetOnAccountChangedHook(nil)
					SetOnAccountSourceChangedHook(nil)
				}
				cancelAccountPreload(SourceType115, uint(i+1))
			}
		})
	}
	wg.Wait()
}
