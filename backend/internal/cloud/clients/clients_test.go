package clients

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"gorm.io/gorm"

	v115auth "qmediasync/internal/cloud/v115/auth"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	notificationmanager "qmediasync/internal/notification/manager"
)

func setupAccountClientsTest(t *testing.T) {
	t.Helper()
	oldDB := db.Db
	oldAppLogger := helpers.AppLogger
	oldOpenListLog := helpers.OpenListLog
	oldNotificationManager := notificationmanager.GlobalEnhancedNotificationManager
	t.Cleanup(func() {
		db.Db = oldDB
		helpers.AppLogger = oldAppLogger
		helpers.OpenListLog = oldOpenListLog
		notificationmanager.GlobalEnhancedNotificationManager = oldNotificationManager
	})

	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	db.Db = testDB
	if err := db.Db.AutoMigrate(&models.Account{}); err != nil {
		t.Fatalf("迁移 Account 失败: %v", err)
	}
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	notificationmanager.GlobalEnhancedNotificationManager = nil
}

func writeOpenListResponse(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

func TestReplaceV115AuthorizationRejectsDuplicateUserID(t *testing.T) {
	setupAccountClientsTest(t)
	account := &models.Account{
		Name:         "待更换账号",
		SourceType:   models.SourceType115,
		AppId:        "old-app",
		Token:        "old-token",
		RefreshToken: "old-refresh",
		UserId:       "old-user",
	}
	other := &models.Account{Name: "其他账号", SourceType: models.SourceType115, UserId: "occupied-user"}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建待更换账号失败: %v", err)
	}
	if err := db.Db.Create(other).Error; err != nil {
		t.Fatalf("创建其他账号失败: %v", err)
	}

	source := v115auth.Source{
		SourceType: v115auth.SourceTypeBuiltInAppID,
		Provider:   v115auth.ProviderOfficialPKCE,
		AppID:      "100197849",
		AppName:    "QMediaSync",
	}
	err := ReplaceV115Authorization(account, source, "new-token", "new-refresh", 3600, "occupied-user", "新用户")
	if err == nil {
		t.Fatal("重复 UserId 应阻止授权替换")
	}
	if !errors.Is(err, models.ErrAccountUserIDTaken) {
		t.Fatalf("重复 UserId 错误 = %v，期望 ErrAccountUserIDTaken", err)
	}
	var saved models.Account
	if err := db.Db.First(&saved, account.ID).Error; err != nil {
		t.Fatalf("读取账号失败: %v", err)
	}
	if saved.AppId != "old-app" || saved.Token != "old-token" || saved.RefreshToken != "old-refresh" || saved.UserId != "old-user" {
		t.Fatalf("唯一性冲突不应覆盖旧授权: %+v", saved)
	}
}

func TestUpdateOpenListTokenAuthClearsPassword(t *testing.T) {
	setupAccountClientsTest(t)

	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/me" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		authorization = r.Header.Get("Authorization")
		writeOpenListResponse(w, `{"code":200,"message":"success","data":{"id":7,"username":"token-user"}}`)
	}))
	defer server.Close()

	account := &models.Account{
		SourceType: models.SourceTypeOpenList,
		BaseUrl:    server.URL,
		Username:   "old-user",
		Password:   "old-password",
		Token:      "old-token",
		UserId:     "1",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建测试账号失败: %v", err)
	}

	if err := UpdateOpenList(account, server.URL, "old-user", "", "new-token", "token"); err != nil {
		t.Fatalf("切换 Token 认证失败: %v", err)
	}
	if authorization != "new-token" {
		t.Fatalf("OpenList 请求 Token = %q，期望 new-token", authorization)
	}
	if account.Password != "" {
		t.Fatalf("切换 Token 认证后内存密码 = %q，期望为空", account.Password)
	}

	var saved models.Account
	if err := db.Db.First(&saved, account.ID).Error; err != nil {
		t.Fatalf("读取更新后的账号失败: %v", err)
	}
	if saved.Password != "" {
		t.Fatalf("切换 Token 认证后数据库密码 = %q，期望为空", saved.Password)
	}
}

func TestReplaceV115AuthorizationKeepsAccountIdentityAndUpdatesAllAuthFields(t *testing.T) {
	setupAccountClientsTest(t)

	account := &models.Account{
		Name:              "原账号",
		SourceType:        models.SourceType115,
		AppId:             "old-app",
		AppIdName:         "旧应用",
		AuthSourceType:    v115auth.SourceTypeBuiltInAppID,
		AuthProvider:      v115auth.ProviderOfficialPKCE,
		Token:             "old-token",
		RefreshToken:      "old-refresh",
		UserId:            "old-user",
		Username:          "旧用户",
		TokenFailedReason: "旧错误",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建测试账号失败: %v", err)
	}
	originalID := account.ID

	source := v115auth.Source{
		SourceType: v115auth.SourceTypeBuiltInAppID,
		Provider:   v115auth.ProviderOfficialPKCE,
		AppID:      "100197849",
		AppName:    "QMediaSync",
	}
	if err := ReplaceV115Authorization(account, source, "new-token", "new-refresh", 3600, "same-or-different-user", "新用户"); err != nil {
		t.Fatalf("替换 115 授权失败: %v", err)
	}

	var saved models.Account
	if err := db.Db.First(&saved, originalID).Error; err != nil {
		t.Fatalf("读取替换后的账号失败: %v", err)
	}
	if saved.ID != originalID || saved.Name != "原账号" {
		t.Fatalf("账号身份被改变: %#v", saved)
	}
	if saved.AppId != source.AppID || saved.AppIdName != source.AppName || saved.AuthProvider != source.Provider ||
		saved.Token != "new-token" || saved.RefreshToken != "new-refresh" || saved.UserId != "same-or-different-user" || saved.Username != "新用户" || saved.TokenFailedReason != "" {
		t.Fatalf("授权字段未完整原子更新: %#v", saved)
	}
}

func TestReplaceV115AuthorizationRejectsDeprecatedTargetWithoutWriting(t *testing.T) {
	setupAccountClientsTest(t)
	account := &models.Account{SourceType: models.SourceType115, AppId: "old-app", Token: "old-token", RefreshToken: "old-refresh"}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建测试账号失败: %v", err)
	}
	deprecated := v115auth.Source{SourceType: v115auth.SourceTypeBuiltInRelay, Provider: v115auth.ProviderMQFamily, AppID: v115auth.BuiltInRelayQ115STRM, Deprecated: true}
	if err := ReplaceV115Authorization(account, deprecated, "new-token", "new-refresh", 60, "user", "name"); err == nil {
		t.Fatal("已废弃目标应被拒绝")
	}
	var saved models.Account
	if err := db.Db.First(&saved, account.ID).Error; err != nil {
		t.Fatalf("读取账号失败: %v", err)
	}
	if saved.AppId != "old-app" || saved.Token != "old-token" || saved.UserId != "" {
		t.Fatalf("拒绝目标时不应写入旧账号: %#v", saved)
	}
}

func TestUpdateV115AuthorizationKeepsLegacyDeprecatedSourceUsable(t *testing.T) {
	setupAccountClientsTest(t)
	account := &models.Account{
		SourceType:   models.SourceType115,
		AppId:        "100197665",
		Token:        "old-token",
		RefreshToken: "old-refresh",
		UserId:       "old-user",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建历史账号失败: %v", err)
	}
	deprecated := v115auth.Source{SourceType: v115auth.SourceTypeBuiltInAppID, Provider: v115auth.ProviderOfficialPKCE, AppID: "100197665", AppName: "Q115-STRM", Deprecated: true}
	if err := UpdateV115Authorization(account, deprecated, "new-token", "new-refresh", 60, "new-user", "新用户"); err != nil {
		t.Fatalf("旧授权路径不应拒绝废弃来源: %v", err)
	}
	var saved models.Account
	if err := db.Db.First(&saved, account.ID).Error; err != nil {
		t.Fatalf("读取历史账号失败: %v", err)
	}
	if saved.Token != "new-token" || saved.RefreshToken != "new-refresh" || saved.UserId != "new-user" || saved.Username != "新用户" {
		t.Fatalf("历史授权路径未完整更新凭据: %#v", saved)
	}
}

func TestReplaceBaiDuPanAuthorizationIsAtomic(t *testing.T) {
	setupAccountClientsTest(t)
	account := &models.Account{
		SourceType:        models.SourceTypeBaiduPan,
		AppId:             "baidu-app",
		Token:             "old-token",
		RefreshToken:      "old-refresh",
		UserId:            "old-user",
		Username:          "旧用户",
		TokenFailedReason: "旧错误",
	}
	other := &models.Account{SourceType: models.SourceTypeBaiduPan, UserId: "occupied-user"}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建百度账号失败: %v", err)
	}
	if err := db.Db.Create(other).Error; err != nil {
		t.Fatalf("创建其他百度账号失败: %v", err)
	}

	err := ReplaceBaiDuPanAuthorization(account, "new-token", "new-refresh", 3600, "occupied-user", "新用户")
	if err == nil {
		t.Fatal("重复百度用户 ID 应阻止凭据和用户信息一起更新")
	}
	if !errors.Is(err, models.ErrAccountUserIDTaken) {
		t.Fatalf("重复百度用户 ID 错误 = %v，期望 ErrAccountUserIDTaken", err)
	}
	var saved models.Account
	if err := db.Db.First(&saved, account.ID).Error; err != nil {
		t.Fatalf("读取冲突后的百度账号失败: %v", err)
	}
	if saved.Token != "old-token" || saved.RefreshToken != "old-refresh" || saved.UserId != "old-user" || saved.Username != "旧用户" || saved.TokenFailedReason != "旧错误" {
		t.Fatalf("百度授权冲突不应产生部分更新: %#v", saved)
	}

	if err := ReplaceBaiDuPanAuthorization(account, "new-token", "new-refresh", 3600, "new-user", "新用户"); err != nil {
		t.Fatalf("百度授权原子更新失败: %v", err)
	}
	if err := db.Db.First(&saved, account.ID).Error; err != nil {
		t.Fatalf("读取成功后的百度账号失败: %v", err)
	}
	if saved.Token != "new-token" || saved.RefreshToken != "new-refresh" || saved.UserId != "new-user" || saved.Username != "新用户" || saved.TokenFailedReason != "" {
		t.Fatalf("百度授权字段未完整更新: %#v", saved)
	}
}

func TestUpdateOpenListTokenAuthReusesToken(t *testing.T) {
	setupAccountClientsTest(t)

	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/me" {
			t.Errorf("同认证方式复用凭据时不应请求 %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		authorization = r.Header.Get("Authorization")
		writeOpenListResponse(w, `{"code":200,"message":"success","data":{"id":8,"username":"token-user"}}`)
	}))
	defer server.Close()

	account := &models.Account{
		SourceType: models.SourceTypeOpenList,
		BaseUrl:    server.URL,
		Username:   "old-user",
		Token:      "old-token",
		UserId:     "1",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建测试账号失败: %v", err)
	}

	if err := UpdateOpenList(account, server.URL, "", "", "", "token"); err != nil {
		t.Fatalf("复用 Token 认证失败: %v", err)
	}
	if authorization != "old-token" {
		t.Fatalf("复用 Token 认证请求 Token = %q，期望 old-token", authorization)
	}
}

func TestUpdateOpenListPasswordAuthReusesCredentials(t *testing.T) {
	setupAccountClientsTest(t)

	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/me" {
			t.Errorf("同认证方式复用凭据时不应请求 %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		authorization = r.Header.Get("Authorization")
		writeOpenListResponse(w, `{"code":200,"message":"success","data":{"id":9,"username":"password-user"}}`)
	}))
	defer server.Close()

	account := &models.Account{
		SourceType: models.SourceTypeOpenList,
		BaseUrl:    server.URL,
		Username:   "old-user",
		Password:   "old-password",
		Token:      "old-token",
		UserId:     "1",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建测试账号失败: %v", err)
	}

	if err := UpdateOpenList(account, server.URL, "", "", "", "password"); err != nil {
		t.Fatalf("复用用户名密码认证失败: %v", err)
	}
	if authorization != "old-token" {
		t.Fatalf("复用用户名密码认证请求 Token = %q，期望 old-token", authorization)
	}
}

func TestUpdateOpenListPasswordAuthPersistsRefreshedToken(t *testing.T) {
	setupAccountClientsTest(t)

	var loginCount int
	var meTokens []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			loginCount++
			writeOpenListResponse(w, `{"code":200,"message":"success","data":{"token":"refreshed-token"}}`)
		case "/api/me":
			meToken := r.Header.Get("Authorization")
			meTokens = append(meTokens, meToken)
			if meToken == "old-token" {
				writeOpenListResponse(w, `{"code":401,"message":"token expired","data":null}`)
				return
			}
			if meToken != "refreshed-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			writeOpenListResponse(w, `{"code":200,"message":"success","data":{"id":11,"username":"password-user"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	account := &models.Account{
		SourceType: models.SourceTypeOpenList,
		BaseUrl:    server.URL,
		Username:   "old-user",
		Password:   "old-password",
		Token:      "old-token",
		UserId:     "1",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建测试账号失败: %v", err)
	}

	if err := UpdateOpenList(account, server.URL, "", "", "", "password"); err != nil {
		t.Fatalf("复用密码认证并刷新 Token 失败: %v", err)
	}
	if loginCount != 1 {
		t.Fatalf("自动刷新登录次数 = %d，期望 1", loginCount)
	}
	if len(meTokens) != 2 || meTokens[0] != "old-token" || meTokens[1] != "refreshed-token" {
		t.Fatalf("/api/me 使用的 Token = %#v，期望 [old-token refreshed-token]", meTokens)
	}
	if account.Token != "refreshed-token" {
		t.Fatalf("自动刷新后内存 Token = %q，期望 refreshed-token", account.Token)
	}

	var saved models.Account
	if err := db.Db.First(&saved, account.ID).Error; err != nil {
		t.Fatalf("读取自动刷新后的账号失败: %v", err)
	}
	if saved.Token != "refreshed-token" {
		t.Fatalf("自动刷新后数据库 Token = %q，期望 refreshed-token", saved.Token)
	}
}

func TestUpdateOpenListPasswordAuthSwitchesFromToken(t *testing.T) {
	setupAccountClientsTest(t)

	var loginUsername string
	var loginPassword string
	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			var request struct {
				Username string `json:"username"`
				Password string `json:"password"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("解析登录请求失败: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			loginUsername = request.Username
			loginPassword = request.Password
			writeOpenListResponse(w, `{"code":200,"message":"success","data":{"token":"password-token"}}`)
		case "/api/me":
			authorization = r.Header.Get("Authorization")
			writeOpenListResponse(w, `{"code":200,"message":"success","data":{"id":10,"username":"password-user"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	account := &models.Account{
		SourceType: models.SourceTypeOpenList,
		BaseUrl:    server.URL,
		Username:   "old-user",
		Token:      "old-token",
		UserId:     "1",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatalf("创建测试账号失败: %v", err)
	}

	if err := UpdateOpenList(account, server.URL, "new-user", "new-password", "", "password"); err != nil {
		t.Fatalf("切换用户名密码认证失败: %v", err)
	}
	if loginUsername != "new-user" || loginPassword != "new-password" {
		t.Fatalf("登录凭据 = %q/%q，期望 new-user/new-password", loginUsername, loginPassword)
	}
	if authorization != "password-token" {
		t.Fatalf("密码认证请求 Token = %q，期望 password-token", authorization)
	}
	if account.Password != "new-password" || account.Token != "password-token" {
		t.Fatalf("切换后认证材料 = %q/%q，期望 new-password/password-token", account.Password, account.Token)
	}

	var saved models.Account
	if err := db.Db.First(&saved, account.ID).Error; err != nil {
		t.Fatalf("读取切换后的账号失败: %v", err)
	}
	if saved.Password != "new-password" || saved.Token != "password-token" {
		t.Fatalf("数据库认证材料 = %q/%q，期望 new-password/password-token", saved.Password, saved.Token)
	}
}

func TestUpdateOpenListAuthSwitchRequiresNewCredentials(t *testing.T) {
	t.Run("密码切换到 Token", func(t *testing.T) {
		account := &models.Account{
			Username: "old-user",
			Password: "old-password",
			Token:    "old-token",
			BaseUrl:  "http://old.example.com",
		}
		err := UpdateOpenList(account, account.BaseUrl, "", "", "", "token")
		if err == nil {
			t.Fatal("切换到 Token 时缺少新 Token，期望返回错误")
		}
		if account.Password != "old-password" || account.Token != "old-token" {
			t.Fatalf("失败更新不应修改旧认证材料: %q/%q", account.Password, account.Token)
		}
	})

	t.Run("Token 切换到密码", func(t *testing.T) {
		account := &models.Account{
			Username: "old-user",
			Token:    "old-token",
			BaseUrl:  "http://old.example.com",
		}
		err := UpdateOpenList(account, account.BaseUrl, "old-user", "", "", "password")
		if err == nil {
			t.Fatal("切换到用户名密码时缺少新密码，期望返回错误")
		}
		if account.Password != "" || account.Token != "old-token" {
			t.Fatalf("失败更新不应修改旧认证材料: %q/%q", account.Password, account.Token)
		}
	})

	t.Run("Token 切换到密码不能复用旧用户名", func(t *testing.T) {
		account := &models.Account{
			Username: "old-user",
			Token:    "old-token",
			BaseUrl:  "http://old.example.com",
		}
		err := UpdateOpenList(account, account.BaseUrl, "", "new-password", "", "password")
		if err == nil {
			t.Fatal("切换到用户名密码时缺少新用户名，期望返回错误")
		}
		if account.Password != "" || account.Token != "old-token" {
			t.Fatalf("失败更新不应修改旧认证材料: %q/%q", account.Password, account.Token)
		}
	})
}

func TestAuthorizationReplacementNotifiesAccountChangedHooks(t *testing.T) {
	source := v115auth.Source{SourceType: v115auth.SourceTypeBuiltInAppID, Provider: v115auth.ProviderOfficialPKCE, AppID: "100197849"}
	for _, tc := range []struct {
		name       string
		sourceType models.SourceType
		run        func(*testing.T, *models.Account)
	}{
		{
			name:       "replace_115",
			sourceType: models.SourceType115,
			run: func(t *testing.T, account *models.Account) {
				if err := ReplaceV115Authorization(account, source, "new-token", "new-refresh", 3600, "new-user", "new name"); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:       "update_legacy_115",
			sourceType: models.SourceType115,
			run: func(t *testing.T, account *models.Account) {
				if err := UpdateV115Authorization(account, source, "new-token", "new-refresh", 3600, "new-user", "new name"); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:       "replace_baidupan",
			sourceType: models.SourceTypeBaiduPan,
			run: func(t *testing.T, account *models.Account) {
				if err := ReplaceBaiDuPanAuthorization(account, "new-token", "new-refresh", 3600, "new-user", "new name"); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupAccountClientsTest(t)
			account := &models.Account{
				BaseModel:    models.BaseModel{ID: nextOpenListAuthorizationTestAccountID()},
				SourceType:   tc.sourceType,
				AppId:        "old-app",
				UserId:       "old-user",
				Token:        "old-token",
				RefreshToken: "old-refresh",
			}
			if err := db.Db.Create(account).Error; err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var idCalls []uint
			models.SetOnAccountChangedHook(func(accountID uint) {
				mu.Lock()
				idCalls = append(idCalls, accountID)
				mu.Unlock()
			})
			t.Cleanup(func() { models.SetOnAccountChangedHook(nil) })

			tc.run(t, account)
			if len(idCalls) != 1 || idCalls[0] != account.ID {
				t.Fatalf("授权替换未触发账号变更回调：%v", idCalls)
			}
		})
	}
}

func TestHandleV115TokenInvalidClearsMatchingCredentialsOnly(t *testing.T) {
	setupAccountClientsTest(t)
	account := &models.Account{
		BaseModel:    models.BaseModel{ID: nextOpenListAuthorizationTestAccountID()},
		SourceType:   models.SourceType115,
		AppId:        "100197849",
		Token:        "active-token",
		RefreshToken: "active-refresh",
		Username:     "115-user",
	}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	// 安装共享客户端，验证失效回调同步清理缓存凭据。
	_ = Get115Client(account)

	if err := HandleV115TokenInvalid(v115open.TokenInvalidEvent{
		AccountID: account.ID,
		Token:     "active-token",
		Reason:    "missing refresh",
	}); err == nil {
		t.Fatal("缺少 refresh_token 的失效事件应返回错误")
	}

	if err := HandleV115TokenInvalid(v115open.TokenInvalidEvent{
		AccountID:    account.ID,
		Token:        "stale-token",
		RefreshToken: "stale-refresh",
		Reason:       "stale",
	}); err != nil {
		t.Fatalf("不匹配凭据的失效事件不应报错: %v", err)
	}
	var saved models.Account
	if err := db.Db.First(&saved, account.ID).Error; err != nil {
		t.Fatal(err)
	}
	if saved.Token != "active-token" || saved.RefreshToken != "active-refresh" {
		t.Fatalf("过期的失效事件不应清空当前凭据: %+v", saved)
	}

	if err := HandleV115TokenInvalid(v115open.TokenInvalidEvent{
		AccountID:    account.ID,
		Token:        "active-token",
		RefreshToken: "active-refresh",
		Reason:       "refresh token expired",
	}); err != nil {
		t.Fatalf("匹配的失效事件处理失败: %v", err)
	}
	if err := db.Db.First(&saved, account.ID).Error; err != nil {
		t.Fatal(err)
	}
	if saved.Token != "" || saved.RefreshToken != "" || saved.TokenFailedReason != "refresh token expired" {
		t.Fatalf("匹配的失效事件未清空数据库凭据: %+v", saved)
	}
	if !v115open.UpdateTokenIfCurrent(account.ID, "", "", "restored", "restored-refresh") {
		t.Fatal("匹配的失效事件未同步清空共享 115 客户端缓存凭据")
	}
}

func TestV115AuthSourceResolvesExplicitAndLegacyAccounts(t *testing.T) {
	custom := &models.Account{
		SourceType:     models.SourceType115,
		AuthSourceType: v115auth.SourceTypeCustomAppID,
		AuthProvider:   v115auth.ProviderOfficialPKCE,
		AppId:          "custom-123",
		AppIdName:      "我的应用",
	}
	gotCustom := V115AuthSource(custom)
	if gotCustom.SourceType != v115auth.SourceTypeCustomAppID || gotCustom.AppName != "我的应用" {
		t.Fatalf("自定义 115 授权来源解析错误: %+v", gotCustom)
	}

	legacy := &models.Account{
		SourceType: models.SourceType115,
		AppId:      "100197849",
	}
	gotLegacy := V115AuthSource(legacy)
	if gotLegacy.SourceType != v115auth.SourceTypeBuiltInAppID || gotLegacy.AppID != "100197849" {
		t.Fatalf("历史 115 账号来源回退解析错误: %+v", gotLegacy)
	}
}

func TestEvictAccountClientRemovesCachedClients(t *testing.T) {
	id115 := nextOpenListAuthorizationTestAccountID()
	idBaidu := nextOpenListAuthorizationTestAccountID()
	idOpenList := nextOpenListAuthorizationTestAccountID()
	t.Cleanup(func() {
		EvictAccountClient(models.SourceType115, id115)
		EvictAccountClient(models.SourceTypeBaiduPan, idBaidu)
		EvictAccountClient(models.SourceTypeOpenList, idOpenList)
	})

	acc115 := &models.Account{BaseModel: models.BaseModel{ID: id115}, SourceType: models.SourceType115, AppId: "app", Token: "t1", RefreshToken: "r1"}
	first115 := Get115Client(acc115)
	EvictAccountClient(models.SourceType115, id115)
	if second115 := Get115Client(acc115); second115 == first115 {
		t.Fatal("EvictAccountClient(115) 后应移除旧缓存实例")
	}

	accBaidu := &models.Account{BaseModel: models.BaseModel{ID: idBaidu}, SourceType: models.SourceTypeBaiduPan, Token: "t1"}
	firstBaidu := GetBaiDuPanClient(accBaidu)
	EvictAccountClient(models.SourceTypeBaiduPan, idBaidu)
	if secondBaidu := GetBaiDuPanClient(accBaidu); secondBaidu == firstBaidu {
		t.Fatal("EvictAccountClient(baidupan) 后应移除旧缓存实例")
	}

	accOpenList := &models.Account{BaseModel: models.BaseModel{ID: idOpenList}, SourceType: models.SourceTypeOpenList, BaseUrl: "http://openlist.invalid", Username: "u", Password: "p", Token: "t1"}
	firstOpenList := GetOpenListClient(accOpenList)
	EvictAccountClient(models.SourceTypeOpenList, idOpenList)
	if secondOpenList := GetOpenListClient(accOpenList); secondOpenList == firstOpenList {
		t.Fatal("EvictAccountClient(openlist) 后应移除旧缓存实例")
	}
}

func TestOpenListVerificationErrorIncludesUsernameInSecrets(t *testing.T) {
	setupAccountClientsTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeOpenListResponse(w, `{"code":401,"message":"invalid login","data":null}`)
	}))
	defer server.Close()

	hasSecret := func(secrets []string, want string) bool {
		for _, s := range secrets {
			if s == want {
				return true
			}
		}
		return false
	}

	t.Run("create_account", func(t *testing.T) {
		_, err := CreateOpenListAccount(server.URL, "secret-create-user", "secret-create-pass", "")
		verErr, ok := errors.AsType[*OpenListVerificationError](err)
		if !ok {
			t.Fatalf("期望 OpenListVerificationError，实际 %v", err)
		}
		if !hasSecret(verErr.Secrets, "secret-create-user") || !hasSecret(verErr.Secrets, "secret-create-pass") {
			t.Fatalf("CreateOpenListAccount Secrets 未包含用户名和密码：%v", verErr.Secrets)
		}
	})

	t.Run("update_account", func(t *testing.T) {
		account := &models.Account{
			SourceType: models.SourceTypeOpenList,
			BaseUrl:    server.URL,
			Username:   "old-user",
			Password:   "old-pass",
			Token:      "old-token",
			UserId:     "1",
		}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}
		err := UpdateOpenList(account, server.URL, "secret-update-user", "secret-update-pass", "", "password")
		verErr, ok := errors.AsType[*OpenListVerificationError](err)
		if !ok {
			t.Fatalf("期望 OpenListVerificationError，实际 %v", err)
		}
		if !hasSecret(verErr.Secrets, "secret-update-user") || !hasSecret(verErr.Secrets, "secret-update-pass") {
			t.Fatalf("UpdateOpenList Secrets 未包含用户名和密码：%v", verErr.Secrets)
		}
	})
}
