package synccron

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/baidupan"
	v115open "qmediasync/internal/cloud/v115/openapi"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// TestMain 在所有测试前一次性初始化全局数据库和日志。
// 队列处理器 goroutine 可能跨测试存活并读取这些全局变量，
// 测试期间不再写入，避免数据竞争。
func TestMain(m *testing.M) {
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		os.Stderr.WriteString("打开测试数据库失败: " + err.Error() + "\n")
		os.Exit(1)
	}
	// 内存 SQLite 每个连接独立建库，固定单连接与生产 SQLite 行为一致
	sqlDB, err := testDB.DB()
	if err != nil {
		os.Stderr.WriteString("获取测试数据库底层连接失败: " + err.Error() + "\n")
		os.Exit(1)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := testDB.AutoMigrate(&models.Account{}, &models.Settings{}); err != nil {
		os.Stderr.WriteString("迁移测试表失败: " + err.Error() + "\n")
		os.Exit(1)
	}
	db.Db = testDB
	if err := testDB.Create(&models.Settings{}).Error; err != nil {
		os.Stderr.WriteString("创建测试设置失败: " + err.Error() + "\n")
		os.Exit(1)
	}
	configsettings.LoadSettings()
	os.Exit(m.Run())
}

func TestCleanup115PlaybackDirectoriesFiltersAccountsAndMergesRuns(t *testing.T) {
	previousEnabled := configsettings.SettingsGlobal.MultiPlaybackEnabled
	setEnabled := func(enabled int) {
		t.Helper()
		if err := db.Db.Model(&models.Settings{}).Where("id = ?", configsettings.SettingsGlobal.ID).Update("multi_playback_enabled", enabled).Error; err != nil {
			t.Fatal(err)
		}
		configsettings.LoadSettings()
	}
	setEnabled(1)
	t.Cleanup(func() { setEnabled(previousEnabled) })
	if err := db.Db.Where("1 = 1").Delete(&models.Account{}).Error; err != nil {
		t.Fatal(err)
	}
	accounts := []models.Account{
		{Name: "playback-valid-a", SourceType: models.SourceType115, UserId: "playback-uid-a", AppId: "app-a", Token: "token-a", RefreshToken: "refresh-a"},
		{Name: "playback-valid-b", SourceType: models.SourceType115, UserId: "playback-uid-b", AppId: "app-b", Token: "token-b", RefreshToken: "refresh-b"},
		{Name: "playback-no-token", SourceType: models.SourceType115, UserId: "playback-uid-c"},
		{Name: "playback-no-uid", SourceType: models.SourceType115, Token: "token"},
		{Name: "playback-other-provider", SourceType: models.SourceTypeBaiduPan, UserId: "playback-uid-d", Token: "token"},
	}
	for i := range accounts {
		if err := db.Db.Create(&accounts[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	previousCleanup := cleanup115PlaybackAccount
	t.Cleanup(func() {
		cleanup115PlaybackAccount = previousCleanup
		if err := db.Db.Where("1 = 1").Delete(&models.Account{}).Error; err != nil {
			t.Error(err)
		}
	})
	seen := make(map[uint]models.Account)
	cleanup115PlaybackAccount = func(ctx context.Context, account models.Account) error {
		// Cron 重载或重复触发不能同时清理同一批账号。
		cleanup115PlaybackDirectories(ctx)
		seen[account.ID] = account
		return errors.New("temporary cleanup failure")
	}
	cleanup115PlaybackDirectories(t.Context())
	if len(seen) != 2 {
		t.Fatalf("清理账号数 = %d，期望 2，单账号失败不能阻止后续账号", len(seen))
	}
	for _, expected := range accounts[:2] {
		got := seen[expected.ID]
		if got.UserId != expected.UserId || got.AppId != expected.AppId || got.Token != expected.Token || got.RefreshToken != expected.RefreshToken {
			t.Fatalf("账号 %d 没有使用一致的凭据快照", expected.ID)
		}
	}
	clear(seen)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cleanup115PlaybackDirectories(ctx)
	if len(seen) != 0 {
		t.Fatal("已取消的维护不能继续调用网盘接口")
	}
	for _, tc := range []struct {
		name      string
		enabled   int
		wantCalls int
	}{
		{name: "disabled", enabled: 0, wantCalls: 0},
		{name: "enabled", enabled: 1, wantCalls: 2},
		{name: "disabled_again", enabled: 0, wantCalls: 0},
		{name: "reenabled", enabled: 1, wantCalls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setEnabled(tc.enabled)
			clear(seen)
			cleanup115PlaybackDirectories(t.Context())
			if len(seen) != tc.wantCalls {
				t.Fatalf("多端播放开关 = %d，清理账号数 = %d，期望 %d", tc.enabled, len(seen), tc.wantCalls)
			}
		})
	}
}

func setupTokenRefreshTest(t *testing.T) {
	t.Helper()
	oldV115Refresh := refreshV115Token
	oldBaiduRefresh := refreshBaiduToken
	oldPersist := persistAccountToken
	oldLoadAccounts := loadAccountsForTokenRefresh
	oldRetryCount := tokenPersistRetryCount
	oldRetryDelay := tokenPersistRetryDelay
	t.Cleanup(func() {
		refreshV115Token = oldV115Refresh
		refreshBaiduToken = oldBaiduRefresh
		persistAccountToken = oldPersist
		loadAccountsForTokenRefresh = oldLoadAccounts
		tokenPersistRetryCount = oldRetryCount
		tokenPersistRetryDelay = oldRetryDelay
	})
	tokenPersistRetryCount = 2
	tokenPersistRetryDelay = time.Millisecond
	pendingTokenPersists = make(map[uint]pendingToken)
	// 清空账号表，避免测试间的账号唯一键冲突
	if err := db.Db.Where("1 = 1").Delete(&models.Account{}).Error; err != nil {
		t.Fatalf("清理账号表失败: %v", err)
	}
}

// persistViaModels 使用真实数据库写入，供测试恢复默认落库行为
func persistViaModels(account *models.Account, token string, refreshToken string, expiresIn int64) error {
	return account.TryUpdateTokenIfCurrent(token, refreshToken, expiresIn)
}

func createExpiredV115Account(t *testing.T) models.Account {
	t.Helper()
	account := models.Account{
		Name:              "115 账号",
		SourceType:        models.SourceType115,
		AppId:             "test-app-id",
		Token:             "old-access-token",
		RefreshToken:      "old-refresh-token",
		TokenExpiriesTime: time.Now().UTC().UnixMilli() - 60*1000,
		UserId:            "115-user-1",
		Username:          "115 用户",
	}
	if err := db.Db.Create(&account).Error; err != nil {
		t.Fatalf("创建 115 账号失败: %v", err)
	}
	return account
}

func reloadAccount(t *testing.T, id uint) models.Account {
	t.Helper()
	var account models.Account
	if err := db.Db.First(&account, id).Error; err != nil {
		t.Fatalf("查询账号失败: %v", err)
	}
	return account
}

func TestRefreshOAuthAccessTokenKeepsCredentialsOnRetryableFailure(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredV115Account(t)
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		return nil, v115open.NewOpenAPIError(v115open.REFRESH_TOO_FREQUENT, "刷新太频繁")
	}

	RefreshOAuthAccessToken()

	account := reloadAccount(t, created.ID)
	if account.Token != "old-access-token" || account.RefreshToken != "old-refresh-token" {
		t.Fatal("可重试失败后不应清空数据库凭据")
	}
	if account.TokenFailedReason != "" {
		t.Fatalf("可重试失败不应写入失败原因，实际写入：%s", account.TokenFailedReason)
	}
}

func TestRefreshOAuthAccessTokenClearsCredentialsOnDeadRefreshToken(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredV115Account(t)
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		return nil, v115open.NewOpenAPIError(v115open.REFRESH_TOKEN_INVALID, "no auth")
	}

	RefreshOAuthAccessToken()

	account := reloadAccount(t, created.ID)
	if account.Token != "" || account.RefreshToken != "" {
		t.Fatal("凭证失效后应清空数据库凭据")
	}
	if account.TokenFailedReason == "" {
		t.Fatal("凭证失效后应写入失败原因")
	}
}

func TestRefreshOAuthAccessTokenUpdatesCredentialsOnSuccess(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredV115Account(t)
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		return &v115open.TokenData{
			AccessToken:  "new-access-token",
			RefreshToken: "new-refresh-token",
			ExpiresIn:    7200,
		}, nil
	}

	RefreshOAuthAccessToken()

	account := reloadAccount(t, created.ID)
	if account.Token != "new-access-token" || account.RefreshToken != "new-refresh-token" {
		t.Fatal("刷新成功后应写入新凭据")
	}
	if account.TokenFailedReason != "" {
		t.Fatalf("刷新成功后不应保留失败原因，实际保留：%s", account.TokenFailedReason)
	}
	if account.TokenExpiriesTime <= time.Now().UTC().UnixMilli() {
		t.Fatalf("刷新成功后应更新过期时间，实际：%d", account.TokenExpiriesTime)
	}
}

func createExpiredBaiduAccount(t *testing.T) models.Account {
	t.Helper()
	account := models.Account{
		Name:              "百度网盘账号",
		SourceType:        models.SourceTypeBaiduPan,
		Token:             "old-access-token",
		RefreshToken:      "old-refresh-token",
		TokenExpiriesTime: time.Now().UTC().UnixMilli() - 60*1000,
		UserId:            "baidu-user-1",
		Username:          "百度用户",
	}
	if err := db.Db.Create(&account).Error; err != nil {
		t.Fatalf("创建百度网盘账号失败: %v", err)
	}
	return account
}

func TestRefreshOAuthAccessTokenBaiduKeepsCredentialsOnRetryableFailure(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredBaiduAccount(t)
	refreshBaiduToken = func(accountId uint, refreshToken string) (*baidupan.RefreshResponse, error) {
		return nil, fmt.Errorf("百度刷新访问凭证响应格式异常：<html>")
	}

	RefreshOAuthAccessToken()

	account := reloadAccount(t, created.ID)
	if account.Token != "old-access-token" || account.RefreshToken != "old-refresh-token" {
		t.Fatal("可重试失败后不应清空百度网盘数据库凭据")
	}
	if account.TokenFailedReason != "" {
		t.Fatalf("可重试失败不应写入失败原因，实际写入：%s", account.TokenFailedReason)
	}
}

func TestRefreshOAuthAccessTokenBaiduClearsCredentialsOnDeadRefreshToken(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredBaiduAccount(t)
	refreshBaiduToken = func(accountId uint, refreshToken string) (*baidupan.RefreshResponse, error) {
		return nil, &baidupan.OAuthError{Code: "invalid_grant", Description: "Refresh Token invalid"}
	}

	RefreshOAuthAccessToken()

	account := reloadAccount(t, created.ID)
	if account.Token != "" || account.RefreshToken != "" {
		t.Fatal("凭证失效后应清空百度网盘数据库凭据")
	}
	if account.TokenFailedReason == "" {
		t.Fatal("凭证失效后应写入失败原因")
	}
}

func TestRefreshOAuthAccessTokenBaiduUpdatesCredentialsOnSuccess(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredBaiduAccount(t)
	refreshBaiduToken = func(accountId uint, refreshToken string) (*baidupan.RefreshResponse, error) {
		return &baidupan.RefreshResponse{
			AccessToken:  "new-access-token",
			RefreshToken: "new-refresh-token",
			ExpiresIn:    2592000,
		}, nil
	}

	RefreshOAuthAccessToken()

	account := reloadAccount(t, created.ID)
	if account.Token != "new-access-token" || account.RefreshToken != "new-refresh-token" {
		t.Fatal("刷新成功后应写入百度网盘新凭据")
	}
	if account.TokenExpiriesTime <= time.Now().UTC().UnixMilli() {
		t.Fatalf("刷新成功后应更新过期时间，实际：%d", account.TokenExpiriesTime)
	}
}

func TestRefreshOAuthAccessTokenKeepsPendingTokenOnPersistFailure(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredV115Account(t)
	refreshCalls := 0
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		refreshCalls++
		return &v115open.TokenData{
			AccessToken:  "new-access-token",
			RefreshToken: "new-refresh-token",
			ExpiresIn:    7200,
		}, nil
	}
	persistAttempts := 0
	persistAccountToken = func(account *models.Account, token string, refreshToken string, expiresIn int64) error {
		persistAttempts++
		return fmt.Errorf("database is locked")
	}

	RefreshOAuthAccessToken()

	account := reloadAccount(t, created.ID)
	if account.Token != "old-access-token" || account.RefreshToken != "old-refresh-token" {
		t.Fatal("落库失败后不应改动数据库凭据")
	}
	if account.TokenFailedReason != "" {
		t.Fatalf("落库失败不应写入失败原因，实际写入：%s", account.TokenFailedReason)
	}
	if refreshCalls != 1 {
		t.Fatalf("本轮应只刷新一次，实际刷新 %d 次", refreshCalls)
	}
	if persistAttempts != tokenPersistRetryCount {
		t.Fatalf("落库应重试 %d 次，实际尝试 %d 次", tokenPersistRetryCount, persistAttempts)
	}
	pending, ok := pendingTokenPersists[created.ID]
	if !ok {
		t.Fatal("落库失败后应保留待写记录")
	}
	if pending.token != "new-access-token" || pending.refreshToken != "new-refresh-token" {
		t.Fatal("待写记录应保存轮换后的新凭据")
	}
	if pending.expectedToken != "old-access-token" || pending.expectedRefresh != "old-refresh-token" {
		t.Fatal("待写记录应保存轮换前的旧凭据作为补写守卫")
	}
}

func TestRefreshOAuthAccessTokenReplaysPendingTokenNextCycle(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredV115Account(t)
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		return &v115open.TokenData{
			AccessToken:  "new-access-token",
			RefreshToken: "new-refresh-token",
			ExpiresIn:    7200,
		}, nil
	}
	persistAccountToken = func(account *models.Account, token string, refreshToken string, expiresIn int64) error {
		return fmt.Errorf("database is locked")
	}
	RefreshOAuthAccessToken()
	if _, ok := pendingTokenPersists[created.ID]; !ok {
		t.Fatal("第一轮落库失败后应保留待写记录")
	}

	// 数据库恢复后进入下一轮：只允许补写，不允许再刷新
	persistAccountToken = persistViaModels
	refreshCalls := 0
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		refreshCalls++
		return nil, fmt.Errorf("存在待写记录时不应再次刷新")
	}

	RefreshOAuthAccessToken()

	account := reloadAccount(t, created.ID)
	if account.Token != "new-access-token" || account.RefreshToken != "new-refresh-token" {
		t.Fatal("第二轮应补写轮换后的新凭据")
	}
	if account.TokenExpiriesTime <= time.Now().UTC().UnixMilli() {
		t.Fatalf("补写后应更新过期时间，实际：%d", account.TokenExpiriesTime)
	}
	if refreshCalls != 0 {
		t.Fatal("存在待写记录时不应再次发起刷新")
	}
	if _, ok := pendingTokenPersists[created.ID]; ok {
		t.Fatal("补写成功后应删除待写记录")
	}
}

func TestRefreshOAuthAccessTokenDropsPendingTokenWhenCredentialsReplaced(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredV115Account(t)
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		return &v115open.TokenData{
			AccessToken:  "new-access-token",
			RefreshToken: "new-refresh-token",
			ExpiresIn:    7200,
		}, nil
	}
	persistAccountToken = func(account *models.Account, token string, refreshToken string, expiresIn int64) error {
		return fmt.Errorf("database is locked")
	}
	RefreshOAuthAccessToken()
	if _, ok := pendingTokenPersists[created.ID]; !ok {
		t.Fatal("第一轮落库失败后应保留待写记录")
	}

	// 模拟落库失败期间用户重新授权
	if err := db.Db.Model(&models.Account{}).Where("id = ?", created.ID).Updates(map[string]any{
		"access_token":     "reauth-access-token",
		"refresh_token":    "reauth-refresh-token",
		"token_expires_at": time.Now().UTC().UnixMilli() + 7200*1000,
	}).Error; err != nil {
		t.Fatalf("模拟重新授权失败: %v", err)
	}
	persistAccountToken = persistViaModels
	refreshCalls := 0
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		refreshCalls++
		return nil, fmt.Errorf("新授权凭据未到期时不应刷新")
	}

	RefreshOAuthAccessToken()

	account := reloadAccount(t, created.ID)
	if account.Token != "reauth-access-token" || account.RefreshToken != "reauth-refresh-token" {
		t.Fatal("重新授权后的凭据不应被待写记录覆盖")
	}
	if _, ok := pendingTokenPersists[created.ID]; ok {
		t.Fatal("凭据被覆盖后应丢弃待写记录")
	}
	if refreshCalls != 0 {
		t.Fatal("本轮不应发起刷新")
	}
}

func TestRefreshOAuthAccessTokenBaiduReplaysPendingToken(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredBaiduAccount(t)
	refreshBaiduToken = func(accountId uint, refreshToken string) (*baidupan.RefreshResponse, error) {
		return &baidupan.RefreshResponse{
			AccessToken:  "new-access-token",
			RefreshToken: "new-refresh-token",
			ExpiresIn:    2592000,
		}, nil
	}
	persistAccountToken = func(account *models.Account, token string, refreshToken string, expiresIn int64) error {
		return fmt.Errorf("database is locked")
	}
	RefreshOAuthAccessToken()
	pending, ok := pendingTokenPersists[created.ID]
	if !ok {
		t.Fatal("百度网盘落库失败后应保留待写记录")
	}
	if pending.source != models.SourceTypeBaiduPan {
		t.Fatalf("待写记录应标记百度网盘来源，实际：%s", pending.source)
	}

	persistAccountToken = persistViaModels
	refreshCalls := 0
	refreshBaiduToken = func(accountId uint, refreshToken string) (*baidupan.RefreshResponse, error) {
		refreshCalls++
		return nil, fmt.Errorf("存在待写记录时不应再次刷新")
	}

	RefreshOAuthAccessToken()

	account := reloadAccount(t, created.ID)
	if account.Token != "new-access-token" || account.RefreshToken != "new-refresh-token" {
		t.Fatal("第二轮应补写百度网盘轮换后的新凭据")
	}
	if refreshCalls != 0 {
		t.Fatal("存在待写记录时不应再次发起百度网盘刷新")
	}
	if _, ok := pendingTokenPersists[created.ID]; ok {
		t.Fatal("补写成功后应删除待写记录")
	}
}

func TestRefreshOAuthAccessTokenDoesNotRetryPersistOnCredentialChange(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredV115Account(t)
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		return &v115open.TokenData{
			AccessToken:  "new-access-token",
			RefreshToken: "new-refresh-token",
			ExpiresIn:    7200,
		}, nil
	}
	persistAttempts := 0
	persistAccountToken = func(account *models.Account, token string, refreshToken string, expiresIn int64) error {
		persistAttempts++
		// 模拟刷新期间账号被并发重新授权，守卫不再匹配
		if persistAttempts == 1 {
			if err := db.Db.Model(&models.Account{}).Where("id = ?", account.ID).Updates(map[string]any{
				"access_token":     "reauth-access-token",
				"refresh_token":    "reauth-refresh-token",
				"token_expires_at": time.Now().UTC().UnixMilli() + 7200*1000,
			}).Error; err != nil {
				t.Fatalf("模拟并发重新授权失败: %v", err)
			}
		}
		return account.TryUpdateTokenIfCurrent(token, refreshToken, expiresIn)
	}

	RefreshOAuthAccessToken()

	if persistAttempts != 1 {
		t.Fatalf("凭据被并发覆盖后不应重试落库，实际尝试 %d 次", persistAttempts)
	}
	if _, ok := pendingTokenPersists[created.ID]; ok {
		t.Fatal("凭据被并发覆盖后不应保留待写记录")
	}
	account := reloadAccount(t, created.ID)
	if account.Token != "reauth-access-token" || account.RefreshToken != "reauth-refresh-token" {
		t.Fatal("并发重新授权的凭据不应被覆盖")
	}
}

func TestRefreshOAuthAccessTokenKeepsPendingOnAccountQueryFailure(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredV115Account(t)
	// 直接预置待写记录，模拟上一轮落库失败
	pendingTokenPersists[created.ID] = pendingToken{
		source:          models.SourceType115,
		expectedToken:   "old-access-token",
		expectedRefresh: "old-refresh-token",
		token:           "new-access-token",
		refreshToken:    "new-refresh-token",
		expiresIn:       7200,
		rotatedAt:       time.Now().UTC().UnixMilli(),
	}
	refreshCalls := 0
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		refreshCalls++
		return nil, fmt.Errorf("数据库不可读时不应刷新")
	}
	loadAccountsForTokenRefresh = func() ([]models.Account, error) {
		return nil, fmt.Errorf("database is locked")
	}

	RefreshOAuthAccessToken()

	if _, ok := pendingTokenPersists[created.ID]; !ok {
		t.Fatal("账号列表查询失败时不得清理待写记录")
	}
	if refreshCalls != 0 {
		t.Fatal("账号列表查询失败时不应发起刷新")
	}

	// 数据库恢复后待写记录仍可正常补写
	loadAccountsForTokenRefresh = models.GetAllAccount
	persistAccountToken = persistViaModels
	RefreshOAuthAccessToken()
	account := reloadAccount(t, created.ID)
	if account.Token != "new-access-token" || account.RefreshToken != "new-refresh-token" {
		t.Fatal("数据库恢复后应补写待写记录")
	}
	if _, ok := pendingTokenPersists[created.ID]; ok {
		t.Fatal("补写成功后应删除待写记录")
	}
}

func TestRefreshOAuthAccessTokenReplayAnchorsExpiryAtRotationTime(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredV115Account(t)
	// 轮换发生在一小时前：补写不得把过期时间顺延为补写时刻 + 7200
	pendingTokenPersists[created.ID] = pendingToken{
		source:          models.SourceType115,
		expectedToken:   "old-access-token",
		expectedRefresh: "old-refresh-token",
		token:           "new-access-token",
		refreshToken:    "new-refresh-token",
		expiresIn:       7200,
		rotatedAt:       time.Now().UTC().UnixMilli() - 3600*1000,
	}
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		return nil, fmt.Errorf("存在待写记录时不应刷新")
	}
	persistAccountToken = persistViaModels

	RefreshOAuthAccessToken()

	account := reloadAccount(t, created.ID)
	if account.Token != "new-access-token" {
		t.Fatal("本轮应完成补写")
	}
	anchoredExpiry := time.Now().UTC().UnixMilli() + 3600*1000
	if account.TokenExpiriesTime > anchoredExpiry+60_000 || account.TokenExpiriesTime < anchoredExpiry-60_000 {
		t.Fatalf("补写应按轮换时刻锚定过期时间（约 %d），实际：%d", anchoredExpiry, account.TokenExpiriesTime)
	}
}

func TestStopTokenCronCancelsPersistRetrySleep(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredV115Account(t)
	tokenPersistRetryCount = 5
	tokenPersistRetryDelay = 5 * time.Second
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		return &v115open.TokenData{
			AccessToken:  "new-access-token",
			RefreshToken: "new-refresh-token",
			ExpiresIn:    7200,
		}, nil
	}
	retrying := make(chan struct{})
	var attempts int
	persistAccountToken = func(account *models.Account, token string, refreshToken string, expiresIn int64) error {
		attempts++
		if attempts == 1 {
			close(retrying)
		}
		return fmt.Errorf("database is locked")
	}

	InitTokenCron()
	t.Cleanup(func() { <-StopTokenCron().Done() })

	tokenCronMu.Lock()
	ctx := tokenCronCancel
	scheduler := TokenCron
	tokenCronMu.Unlock()
	if ctx == nil || scheduler == nil {
		t.Fatal("InitTokenCron 未初始化生命周期上下文")
	}

	done := make(chan struct{})
	go func() {
		// 使用与 InitTokenCron 相同的 cron 生命周期上下文验证 StopTokenCron 取消语义。
		for _, entry := range scheduler.Entries() {
			entry.Job.Run()
		}
		close(done)
	}()

	select {
	case <-retrying:
	case <-time.After(2 * time.Second):
		t.Fatal("Token 刷新落库重试未启动")
	}

	started := time.Now()
	<-StopTokenCron().Done()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("StopTokenCron 未取消落库重试等待")
	}
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("StopTokenCron 等待了重试延时：%v", elapsed)
	}
	if attempts != 1 {
		t.Fatalf("取消后不应继续落库重试：attempts=%d", attempts)
	}
	if _, ok := pendingTokenPersists[created.ID]; !ok {
		t.Fatal("取消等待时已轮换的凭据仍应保留待写记录")
	}
}

func TestRefreshV115PersistsRotatedTokenEvenWhenCanceledAfterRefresh(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredV115Account(t)
	v115open.GetClient(created.ID, created.AppId, created.Token, created.RefreshToken)
	t.Cleanup(func() {
		v115open.UpdateToken(created.ID, "", "")
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		cancel()
		return &v115open.TokenData{
			AccessToken:  "new-access-token",
			RefreshToken: "new-refresh-token",
			ExpiresIn:    7200,
		}, nil
	}

	RefreshOAuthAccessTokenContext(ctx)

	account := reloadAccount(t, created.ID)
	if account.Token != "new-access-token" || account.RefreshToken != "new-refresh-token" {
		t.Fatalf("刷新成功后即使上下文已取消也应完成首次落库，实际 token=%q refresh=%q", account.Token, account.RefreshToken)
	}
	if _, ok := pendingTokenPersists[created.ID]; ok {
		t.Fatal("首次写库成功后不应保留待写记录")
	}
	if v115open.UpdateTokenIfCurrent(created.ID, "old-access-token", "old-refresh-token", "unexpected", "unexpected") {
		t.Fatal("115 内存客户端缓存不应保留旧凭据")
	}
	if !v115open.UpdateTokenIfCurrent(created.ID, "new-access-token", "new-refresh-token", "new-access-token", "new-refresh-token") {
		t.Fatal("115 内存客户端缓存应更新为轮换后的新凭据")
	}
}

func TestRefreshBaiduPersistsRotatedTokenEvenWhenCanceledAfterRefresh(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredBaiduAccount(t)
	baidupan.NewBaiDuPanClient(created.ID, created.Token)
	t.Cleanup(func() {
		baidupan.UpdateToken(created.ID, "")
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	refreshBaiduToken = func(accountId uint, refreshToken string) (*baidupan.RefreshResponse, error) {
		cancel()
		return &baidupan.RefreshResponse{
			AccessToken:  "new-access-token",
			RefreshToken: "new-refresh-token",
			ExpiresIn:    2592000,
		}, nil
	}

	RefreshOAuthAccessTokenContext(ctx)

	account := reloadAccount(t, created.ID)
	if account.Token != "new-access-token" || account.RefreshToken != "new-refresh-token" {
		t.Fatalf("百度刷新成功后即使上下文已取消也应完成首次落库，实际 token=%q refresh=%q", account.Token, account.RefreshToken)
	}
	if _, ok := pendingTokenPersists[created.ID]; ok {
		t.Fatal("首次写库成功后不应保留待写记录")
	}
	if baidupan.UpdateTokenIfCurrent(created.ID, "old-access-token", "unexpected") {
		t.Fatal("百度内存客户端缓存不应保留旧凭据")
	}
	if !baidupan.UpdateTokenIfCurrent(created.ID, "new-access-token", "new-access-token") {
		t.Fatal("百度内存客户端缓存应更新为轮换后的新凭据")
	}
}

func TestPersistTokenWithRetryStopsImmediatelyAfterFirstAttemptFailsWhenCanceled(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredV115Account(t)
	tokenPersistRetryCount = 5
	tokenPersistRetryDelay = 5 * time.Second

	attempts := 0
	persistAccountToken = func(account *models.Account, token string, refreshToken string, expiresIn int64) error {
		attempts++
		return fmt.Errorf("database is locked")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	started := time.Now()
	err := persistTokenWithRetry(ctx, &created, "new-access-token", "new-refresh-token", 7200)
	elapsed := time.Since(started)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("首次写库失败且上下文已取消时应返回 context.Canceled，实际：%v", err)
	}
	if attempts != 1 {
		t.Fatalf("已取消状态下首次写库失败后不应继续重试：attempts=%d", attempts)
	}
	if elapsed >= time.Second {
		t.Fatalf("已取消状态下首次写库失败后不应进入 retry sleep：%v", elapsed)
	}
}

func TestTriggerInitialOAuthRefreshCanceledAndDrainedByStopTokenCron(t *testing.T) {
	setupTokenRefreshTest(t)
	created := createExpiredV115Account(t)
	tokenPersistRetryCount = 5
	tokenPersistRetryDelay = 5 * time.Second
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		return &v115open.TokenData{
			AccessToken:  "async-access-token",
			RefreshToken: "async-refresh-token",
			ExpiresIn:    7200,
		}, nil
	}
	started := make(chan struct{})
	var attempts atomic.Int32
	persistAccountToken = func(account *models.Account, token string, refreshToken string, expiresIn int64) error {
		if attempts.Add(1) == 1 {
			close(started)
		}
		return fmt.Errorf("database is locked")
	}

	InitTokenCron()
	t.Cleanup(func() { <-StopTokenCron().Done() })

	triggerStart := time.Now()
	TriggerInitialOAuthRefresh()
	if elapsed := time.Since(triggerStart); elapsed >= 500*time.Millisecond {
		t.Fatalf("TriggerInitialOAuthRefresh() blocked caller for %v", elapsed)
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("异步首轮 OAuth 刷新未启动")
	}

	stopStart := time.Now()
	<-StopTokenCron().Done()
	if elapsed := time.Since(stopStart); elapsed >= time.Second {
		t.Fatalf("StopTokenCron() 等待了重试延时，未立即取消异步首轮刷新：%v", elapsed)
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("取消后不应继续落库重试：attempts=%d", got)
	}
	if _, ok := pendingTokenPersists[created.ID]; !ok {
		t.Fatal("取消等待时已轮换的凭据应保留待写记录")
	}
}

func TestStopTokenCronRepeatedCallsWaitForInFlightInitialRefresh(t *testing.T) {
	setupTokenRefreshTest(t)
	_ = createExpiredV115Account(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		close(entered)
		<-release
		return nil, context.Canceled
	}

	InitTokenCron()
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		<-StopTokenCron().Done()
	})

	TriggerInitialOAuthRefresh()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("异步首轮刷新未进入执行")
	}

	stop1 := StopTokenCron()
	stop2 := StopTokenCron()
	select {
	case <-stop1.Done():
		t.Fatal("首次 StopTokenCron 在异步刷新退出前提前完成")
	case <-stop2.Done():
		t.Fatal("重复 StopTokenCron 在异步刷新退出前提前完成")
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	for i, stopCtx := range []context.Context{stop1, stop2} {
		select {
		case <-stopCtx.Done():
		case <-time.After(2 * time.Second):
			t.Fatalf("StopTokenCron #%d 未在刷新退出后完成", i+1)
		}
	}
}

func TestTokenCronAndRefreshSkipDuringMaintenance(t *testing.T) {
	setupTokenRefreshTest(t)
	pool, err := db.OpenMaintenanceSQL(sqlite.DriverName, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	maintDB, err := gorm.Open(sqlite.Dialector{Conn: pool}, &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := maintDB.AutoMigrate(&models.Account{}); err != nil {
		t.Fatal(err)
	}
	prevDB := db.Db
	db.Db = maintDB
	t.Cleanup(func() { db.Db = prevDB })
	_ = createExpiredV115Account(t)

	if _, err := db.BeginMaintenance(t.Context(), maintDB); err != nil {
		t.Fatal(err)
	}

	var refreshed atomic.Int32
	refreshV115Token = func(account models.Account) (*v115open.TokenData, error) {
		refreshed.Add(1)
		return nil, errors.New("should not run during maintenance")
	}

	<-StopTokenCron().Done()
	tokenCronMu.Lock()
	TokenCron = nil
	tokenCronMu.Unlock()

	InitTokenCron()
	tokenCronMu.Lock()
	gotScheduler := TokenCron
	gotCtx := tokenCronCtx
	tokenCronMu.Unlock()
	if gotScheduler != nil || gotCtx != nil {
		t.Fatal("维护模式下 InitTokenCron 不应启动新的调度器")
	}

	TriggerInitialOAuthRefresh()
	RefreshOAuthAccessTokenContext(t.Context())
	if refreshed.Load() != 0 {
		t.Fatalf("维护模式下不应触发上游 OAuth 刷新，实际调用 %d 次", refreshed.Load())
	}
}

func TestRequestStatRetentionHoursIsSevenDays(t *testing.T) {
	if requestStatRetentionHours != 7*24 {
		t.Fatalf("requestStatRetentionHours = %d，期望 %d（7 天）", requestStatRetentionHours, 7*24)
	}
}

func TestCountQueueTasksByTypeCountsRunningAndWaitingSeparately(t *testing.T) {
	prevGlobal := GlobalNewSyncQueueManager
	t.Cleanup(func() { GlobalNewSyncQueueManager = prevGlobal })

	GlobalNewSyncQueueManager = nil
	if running, waiting := CountQueueTasksByType(SyncTaskTypeStrm); running != 0 || waiting != 0 {
		t.Fatalf("队列未初始化时 CountQueueTasksByType = (%d, %d)，期望 (0, 0)", running, waiting)
	}

	manager := &NewSyncQueueManager{
		queues:        make(map[models.SourceType]*NewSyncQueuePerType),
		accountQueues: make(map[accountQueueKey]*NewSyncQueuePerType),
	}
	q := NewQueuePerType(models.SourceType115)
	q.currentTask = &NewSyncTask{ID: 1, TaskType: SyncTaskTypeStrm}
	q.waitingQueue["2-strm_sync"] = &NewSyncTask{ID: 2, TaskType: SyncTaskTypeStrm}
	q.waitingQueue["3-scrape_organize"] = &NewSyncTask{ID: 3, TaskType: SyncTaskTypeScrape}
	manager.queues[models.SourceType115] = q
	GlobalNewSyncQueueManager = manager

	strmRun, strmWait := CountQueueTasksByType(SyncTaskTypeStrm)
	if strmRun != 1 || strmWait != 1 {
		t.Fatalf("STRM 队列统计 = (%d, %d)，期望 (1, 1)", strmRun, strmWait)
	}
	scrapeRun, scrapeWait := CountQueueTasksByType(SyncTaskTypeScrape)
	if scrapeRun != 0 || scrapeWait != 1 {
		t.Fatalf("刮削队列统计 = (%d, %d)，期望 (0, 1)", scrapeRun, scrapeWait)
	}
}
