package synccron

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/robfig/cron/v3"

	"qmediasync/internal/cloud/baidupan"
	v115open "qmediasync/internal/cloud/v115/openapi"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/database/cleanup"
	"qmediasync/internal/database/migration"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	notificationmanager "qmediasync/internal/notification/manager"
	"qmediasync/internal/proxy/playback"
	"qmediasync/internal/scrape"
)

const (
	syncRecordRetentionDays   = 7
	requestStatRetentionHours = 7 * 24 // 115 请求统计自动留存 7 天，与同步及传输历史对齐
)

// refreshV115Token 供测试注入 115 刷新结果；为 nil 时调用带取消上下文的默认刷新实现。
var refreshV115Token func(account models.Account) (*v115open.TokenData, error)

// refreshBaiduToken 供测试注入百度网盘刷新结果；为 nil 时调用带取消上下文的默认刷新实现。
var refreshBaiduToken func(accountId uint, refreshToken string) (*baidupan.RefreshResponse, error)

func executeRefreshV115Token(ctx context.Context, account models.Account) (*v115open.TokenData, error) {
	if refreshV115Token != nil {
		return refreshV115Token(account)
	}
	client := v115open.NewClient(account.ID, account.AppId, account.Token, account.RefreshToken)
	return client.RefreshTokenContext(ctx, account.RefreshToken)
}

func executeRefreshBaiduToken(ctx context.Context, accountID uint, refreshToken string) (*baidupan.RefreshResponse, error) {
	if refreshBaiduToken != nil {
		return refreshBaiduToken(accountID, refreshToken)
	}
	return baidupan.RefreshTokenContext(ctx, accountID, refreshToken)
}

// persistAccountToken 将轮换后的凭据写入数据库；变量形式便于测试注入落库失败场景。
var persistAccountToken = func(account *models.Account, token string, refreshToken string, expiresIn int64) error {
	return account.TryUpdateTokenIfCurrent(token, refreshToken, expiresIn)
}

// loadAccountsForTokenRefresh 读取全部账号；变量形式便于测试注入查询失败场景。
var loadAccountsForTokenRefresh = models.GetAllAccount

// 轮换结果落库的重试参数；使用变量便于测试缩短重试等待
var (
	tokenPersistRetryCount = 5
	tokenPersistRetryDelay = 10 * time.Second
)

// pendingToken 保存刷新成功但落库失败的轮换结果，等待后续轮次补写。
// 只在 RefreshOAuthAccessToken 单飞执行期间访问，无需加锁。
type pendingToken struct {
	source          models.SourceType
	expectedToken   string // 轮换开始时的旧 access token，作为补写守卫
	expectedRefresh string // 轮换开始时的旧 refresh token
	token           string
	refreshToken    string
	expiresIn       int64
	rotatedAt       int64 // 轮换完成时刻（Unix 毫秒），补写时按它锚定过期时间
}

var pendingTokenPersists = make(map[uint]pendingToken)

var GlobalCron *cron.Cron
var (
	globalCronMu           sync.Mutex
	globalCronCtx          context.Context
	globalCronCancel       context.CancelFunc
	retiredCronStops       []context.Context
	strmCronPlan           *cron.Cron
	strmCronEntry          cron.EntryID
	strmCronExpression     string
	syncCleanupCronEntry   cron.EntryID
	dbMaintenanceCronEntry cron.EntryID
)
var SyncCron *cron.Cron
var TokenCron *cron.Cron
var (
	tokenCronMu           sync.Mutex
	tokenCronCtx          context.Context
	tokenCronCancel       context.CancelFunc
	tokenCronInitialWG    *sync.WaitGroup
	retiredTokenCronStops []context.Context
)

var tokenRefreshRunning int32 = 0

var playbackCleanupRunning atomic.Bool

// cleanup115PlaybackAccount 使用该轮账号快照，维护与播放共享同一个操作目录登记器。
var cleanup115PlaybackAccount = func(ctx context.Context, account models.Account) error {
	client := v115open.NewPlaybackClient(account.ID, account.AppId, account.Token, account.RefreshToken)
	return playback.DefaultManager.CleanupStaleScheduled(ctx,
		playback.SourceKey{AccountID: account.ID, UserID: account.UserId}, client,
	)
}

func cleanup115PlaybackDirectories(ctx context.Context) {
	if _, enabled := configsettings.GetPlaybackSettings(); !enabled {
		return
	}
	if !playbackCleanupRunning.CompareAndSwap(false, true) {
		return
	}
	defer playbackCleanupRunning.Store(false)
	accounts, err := models.GetAllAccount()
	if err != nil {
		helpers.AppLogger.Errorf("读取 115 多端播放清理账号失败：%v", err)
		return
	}
	for _, account := range accounts {
		if ctx.Err() != nil {
			return
		}
		if account.SourceType != models.SourceType115 || account.Token == "" || account.UserId == "" {
			continue
		}
		// 每个账号的扫描预算由播放编排器负责。
		if err := cleanup115PlaybackAccount(ctx, account); err != nil {
			helpers.AppLogger.Warnf("115 多端播放定时清理失败：账号=%d，错误=%v", account.ID, err)
		}
	}
}

func StartSyncCron() {
	// 查询所有同步目录
	syncPaths, _ := models.GetSyncPathList(1, 10000000, true, "")
	if len(syncPaths) == 0 {
		// helpers.AppLogger.Info("没有找到同步目录")
		return
	}
	for _, syncPath := range syncPaths {
		// 没开启定时任务，或已配置自定义 Cron 表达式的同步目录跳过
		if syncPath.Cron != "" {
			helpers.AppLogger.Infof("同步目录 %d 已启用自定义定时任务，Cron 表达式：%s", syncPath.ID, syncPath.Cron)
			continue
		}
		// 将同步目录 ID 添加到处理队列，而不是直接执行
		taskObj := &NewSyncTask{
			ID:           syncPath.ID,
			SourcePath:   "",
			SourcePathId: "",
			TargetPath:   "",
			AccountId:    syncPath.AccountId,
			IsFile:       false,
			TaskType:     SyncTaskTypeStrm,
			SourceType:   syncPath.SourceType,
		}
		if err := AddNewSyncTask(taskObj); err != nil {
			helpers.AppLogger.Errorf("将同步任务添加到队列失败：%s", err.Error())
			continue
		}
	}
}

// RefreshOAuthAccessToken 执行一轮 OAuth 访问凭证刷新。
func RefreshOAuthAccessToken() {
	RefreshOAuthAccessTokenContext(context.Background())
}

// RefreshOAuthAccessTokenContext 支持通过 ctx 取消等待和网络请求。
func RefreshOAuthAccessTokenContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil || db.IsMaintenance(db.Db) {
		return
	}
	// 检查是否已在运行，防止并发执行
	if !atomic.CompareAndSwapInt32(&tokenRefreshRunning, 0, 1) {
		helpers.AppLogger.Warn("Token 刷新任务已在运行，跳过本次执行")
		return
	}

	// 使用 defer 确保函数结束时释放锁
	defer atomic.StoreInt32(&tokenRefreshRunning, 0)

	// 刷新 115 的访问凭证
	// 取所有 115 类型的账号
	accounts, err := loadAccountsForTokenRefresh()
	if err != nil {
		// 数据库不可读时保留待写记录原样返回，避免误清理后用旧凭据刷新
		helpers.AppLogger.Errorf("查询账号列表失败，本轮跳过凭证刷新与待写补传：%v", err)
		return
	}
	now := helpers.NowUnixMilli()
	for _, account := range accounts {
		if ctx.Err() != nil || db.IsMaintenance(db.Db) {
			return
		}
		// 上一轮轮换结果落库失败时优先补写，补写成功前不再发起刷新，
		// 避免用已被轮换消费的旧 refresh_token 触发判死清空
		if pending, ok := pendingTokenPersists[account.ID]; ok {
			replayPendingTokenPersist(ctx, &account, pending)
			continue
		}
		if account.RefreshToken == "" {
			helpers.AppLogger.Infof("账号 %d 没有刷新 Token，跳过", account.ID)
			continue
		}
		if account.SourceType == models.SourceType115 {
			if account.TokenExpiriesTime-1800*1000 > now {
				continue
			}
			helpers.AppLogger.Infof("开始刷新 115 账号 Token，账号 ID：%d，115 用户名：%s", account.ID, account.Username)
			expectedToken := account.Token
			expectedRefreshToken := account.RefreshToken
			tokenData, err := executeRefreshV115Token(ctx, account)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				safeErr := helpers.SafeLogError(err, expectedToken, expectedRefreshToken)
				if !v115open.IsRefreshTokenDead(err) {
					// 网络错误或可重试的业务失败保留凭据，等待下一轮定时刷新
					helpers.AppLogger.Warnf("刷新 115 访问凭证失败，保留凭据等待下轮重试，账号 ID：%d，原因=%q，错误类型=%T", account.ID, safeErr, err)
					continue
				}
				helpers.AppLogger.Errorf("刷新 115 访问凭证失败：账号 ID=%d，原因=%q，错误类型=%T", account.ID, safeErr, err)
				// 清空 Token
				if !account.ClearTokenIfCurrent(safeErr) {
					continue
				}
				v115open.UpdateTokenIfCurrent(account.ID, expectedToken, expectedRefreshToken, "", "")
				notif := &models.Notification{
					Type:      models.SystemAlert,
					Title:     "🔐 115 开放平台访问凭证已失效",
					Content:   fmt.Sprintf("账号 ID：%d\n用户名：%s\n请重新授权\n⏰ 时间：%s", int(account.ID), account.Username, time.Now().Format("2006-01-02 15:04:05")),
					Timestamp: time.Now(),
					Priority:  models.HighPriority,
				}
				if notificationmanager.GlobalEnhancedNotificationManager != nil {
					notificationmanager.GlobalEnhancedNotificationManager.EnqueueNotification(notif)
				}
				continue
			}
			// 更新账号的 Token；落库失败时保留待写记录，避免轮换结果随响应丢弃
			if err := persistTokenWithRetry(ctx, &account, tokenData.AccessToken, tokenData.RefreshToken, tokenData.ExpiresIn); err != nil {
				if !models.IsTokenCredentialsChanged(err) {
					pendingTokenPersists[account.ID] = pendingToken{
						source:          models.SourceType115,
						expectedToken:   expectedToken,
						expectedRefresh: expectedRefreshToken,
						token:           tokenData.AccessToken,
						refreshToken:    tokenData.RefreshToken,
						expiresIn:       tokenData.ExpiresIn,
						rotatedAt:       helpers.NowUnixMilli(),
					}
					helpers.AppLogger.Errorf("更新 115 账号 Token 失败，已保留待写记录等待下轮补写，账号 ID：%d", account.ID)
				}
				continue
			}
			// 更新其他客户端的 Token
			v115open.UpdateTokenIfCurrent(account.ID, expectedToken, expectedRefreshToken, tokenData.AccessToken, tokenData.RefreshToken)
			// 刷新成功，更新账号的 Token
			helpers.AppLogger.Infof("刷新 115 账号 Token 成功，账号 ID：%d，新到期时间：%d => %s", account.ID, tokenData.ExpiresIn, helpers.FormatTimestampMs(account.TokenExpiriesTime))
			continue
		}
		if account.SourceType == models.SourceTypeBaiduPan {
			// 刷新百度网盘的访问凭证
			if account.TokenExpiriesTime-86400*1000 > now {
				continue
			}
			expectedToken := account.Token
			// 向授权服务器发送刷新请求，拿到新 Token
			resp, err := executeRefreshBaiduToken(ctx, account.ID, account.RefreshToken)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				safeErr := helpers.SafeLogError(err, expectedToken, account.RefreshToken)
				if !baidupan.IsRefreshTokenDead(err) {
					// 网络错误或可重试的业务失败保留凭据，等待下一轮定时刷新
					helpers.AppLogger.Warnf("刷新百度网盘 Token 失败，保留凭据等待下轮重试，账号 ID：%d：%s", account.ID, safeErr)
					continue
				}
				helpers.AppLogger.Errorf("刷新百度网盘 Token 失败：%s", safeErr)
				// 清空 Token
				if !account.ClearTokenIfCurrent(safeErr) {
					continue
				}
				baidupan.UpdateTokenIfCurrent(account.ID, expectedToken, "")
				notif := &models.Notification{
					Type:      models.SystemAlert,
					Title:     "🔐 百度网盘开放平台访问凭证已失效",
					Content:   fmt.Sprintf("账号 ID：%d\n用户名：%s\n请重新授权\n⏰ 时间：%s", int(account.ID), account.Username, time.Now().Format("2006-01-02 15:04:05")),
					Timestamp: time.Now(),
					Priority:  models.HighPriority,
				}
				if notificationmanager.GlobalEnhancedNotificationManager != nil {
					notificationmanager.GlobalEnhancedNotificationManager.EnqueueNotification(notif)
				}
				continue
			}
			// 更新账号的 Token；落库失败时保留待写记录，避免轮换结果随响应丢弃
			if err := persistTokenWithRetry(ctx, &account, resp.AccessToken, resp.RefreshToken, resp.ExpiresIn); err != nil {
				if !models.IsTokenCredentialsChanged(err) {
					pendingTokenPersists[account.ID] = pendingToken{
						source:          models.SourceTypeBaiduPan,
						expectedToken:   expectedToken,
						expectedRefresh: account.RefreshToken,
						token:           resp.AccessToken,
						refreshToken:    resp.RefreshToken,
						expiresIn:       resp.ExpiresIn,
						rotatedAt:       helpers.NowUnixMilli(),
					}
					helpers.AppLogger.Errorf("更新百度网盘账号 Token 失败，已保留待写记录等待下轮补写，账号 ID：%d", account.ID)
				}
				continue
			}
			// 更新其他客户端的 Token
			baidupan.UpdateTokenIfCurrent(account.ID, expectedToken, resp.AccessToken)
			// 刷新成功，更新账号的 Token
			helpers.AppLogger.Infof("刷新百度网盘账号 Token 成功，账号 ID：%d，新到期时间：%d => %s", account.ID, resp.ExpiresIn, helpers.FormatTimestampMs(account.TokenExpiriesTime))
			continue
		}
	}

	// 清理已删除账号的待写记录
	accountIds := make(map[uint]struct{}, len(accounts))
	for _, account := range accounts {
		accountIds[account.ID] = struct{}{}
	}
	for accountId := range pendingTokenPersists {
		if _, ok := accountIds[accountId]; !ok {
			delete(pendingTokenPersists, accountId)
		}
	}
}

// persistTokenWithRetry 带重试写入轮换后的凭据；凭据被并发覆盖时立即返回。
// 停机取消时仍保证至少一次条件落库，仅在写库失败后的重试等待阶段响应取消。
func persistTokenWithRetry(ctx context.Context, account *models.Account, token string, refreshToken string, expiresIn int64) error {
	var err error
	for attempt := 1; attempt <= tokenPersistRetryCount; attempt++ {
		if err = persistAccountToken(account, token, refreshToken, expiresIn); err == nil {
			return nil
		}
		if models.IsTokenCredentialsChanged(err) {
			return err
		}
		if attempt < tokenPersistRetryCount {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			timer := time.NewTimer(tokenPersistRetryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	return err
}

// replayPendingTokenPersist 补写上一轮落库失败的轮换结果。
// 无论补写成功、凭据已被覆盖还是仍然失败，本轮都不再发起刷新：
// 旧的 refresh_token 已被服务端消费，再刷新只会触发判死清空。
func replayPendingTokenPersist(ctx context.Context, account *models.Account, pending pendingToken) {
	if account.Token == pending.token && account.RefreshToken == pending.refreshToken {
		// 轮换结果已通过其他路径写入数据库（如写库实际成功但返回了错误）
		syncCachedToken(account, pending)
		delete(pendingTokenPersists, account.ID)
		helpers.AppLogger.Infof("账号 %d 的轮换结果已写入，无需补写", account.ID)
		return
	}
	if account.Token != pending.expectedToken || account.RefreshToken != pending.expectedRefresh {
		// 凭据已被重新授权等操作覆盖，丢弃待写结果
		delete(pendingTokenPersists, account.ID)
		helpers.AppLogger.Infof("账号 %d 凭据已更新，丢弃待写的轮换结果", account.ID)
		return
	}
	// 按轮换时刻锚定过期时间，补写延迟不得延长凭证有效期
	remainingMs := pending.rotatedAt + pending.expiresIn*1000 - helpers.NowUnixMilli()
	expiresIn := max(remainingMs/1000, 1)
	if err := persistTokenWithRetry(ctx, account, pending.token, pending.refreshToken, expiresIn); err != nil {
		if models.IsTokenCredentialsChanged(err) {
			delete(pendingTokenPersists, account.ID)
			helpers.AppLogger.Infof("账号 %d 凭据已更新，丢弃待写的轮换结果", account.ID)
			return
		}
		helpers.AppLogger.Warnf("补写账号 %d Token 失败，继续保留待写记录：%v", account.ID, err)
		return
	}
	delete(pendingTokenPersists, account.ID)
	syncCachedToken(account, pending)
	helpers.AppLogger.Infof("补写账号 %d Token 成功", account.ID)
}

// syncCachedToken 把轮换结果同步到对应来源的内存客户端缓存。
func syncCachedToken(account *models.Account, pending pendingToken) {
	switch account.SourceType {
	case models.SourceType115:
		v115open.UpdateTokenIfCurrent(account.ID, pending.expectedToken, pending.expectedRefresh, pending.token, pending.refreshToken)
	case models.SourceTypeBaiduPan:
		baidupan.UpdateTokenIfCurrent(account.ID, pending.expectedToken, pending.token)
	}
}

var runScheduledDatabaseCleanup = func(ctx context.Context) (cleanup.CleanupResult, error) {
	return cleanup.DefaultCleanupService.RunScheduled(ctx)
}

func runDailyDatabaseMaintenance(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	if db.Db == nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("数据库未初始化，跳过本次每日数据库维护")
		}
		return
	}
	// 每天 4 点补齐数据库表结构，并检查 PostgreSQL 主键序列
	if err := migration.RepairDatabase(db.Db.WithContext(ctx)); err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("修复数据库失败：%v", err)
		}
		return
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("已补齐数据库结构并检查主键序列；传输去重修复可能取消重复的活跃任务")
	}
	if _, err := runScheduledDatabaseCleanup(ctx); err != nil {
		if errors.Is(err, cleanup.ErrCleanupInProgress) {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Infof("[数据库清理] 已有清理或维护任务正在执行，跳过本次定时清理")
			}
			return
		}
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("[数据库清理] 定时清理执行失败：%v", err)
		}
	}
}

var (
	rollbackCronRunning atomic.Bool
	rollbackCronMu      sync.Mutex
	rollbackCronCancel  context.CancelFunc
	rollbackCronDone    chan struct{}
	rollbackBatchDelay  = 10 * time.Second
)

// rollbackScrapeMediaFile 执行单条刮削记录回滚，变量形式便于测试注入失败或慢操作。
var rollbackScrapeMediaFile = func(scrapePath *models.ScrapePath, mediaFile *models.ScrapeMediaFile) error {
	if scrapePath == nil {
		return fmt.Errorf("未找到刮削目录 %d", mediaFile.ScrapePathId)
	}
	s := scrape.NewScrape(scrapePath)
	return s.Rollback(mediaFile)
}

// StopScrapeRollbackCron 取消正在运行的刮削回滚协程，并返回等待其退出的 context。
func StopScrapeRollbackCron() context.Context {
	rollbackCronMu.Lock()
	cancel := rollbackCronCancel
	done := rollbackCronDone
	rollbackCronMu.Unlock()

	if cancel != nil {
		cancel()
	}
	stoppedCtx, finish := context.WithCancel(context.Background())
	if done == nil {
		finish()
		return stoppedCtx
	}
	go func() {
		<-done
		finish()
	}()
	return stoppedCtx
}

// StartScrapeRollbackCron 启动非重叠的刮削回滚任务，处理所有处于回滚中的媒体记录。
func StartScrapeRollbackCron() {
	rollbackCronMu.Lock()
	if rollbackCronRunning.Load() {
		rollbackCronMu.Unlock()
		helpers.AppLogger.Info("刮削回滚任务已在运行")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	rollbackCronRunning.Store(true)
	rollbackCronCancel = cancel
	rollbackCronDone = done
	rollbackCronMu.Unlock()

	go func() {
		defer func() {
			rollbackCronMu.Lock()
			if rollbackCronDone == done {
				rollbackCronCancel = nil
				rollbackCronDone = nil
			}
			rollbackCronRunning.Store(false)
			rollbackCronMu.Unlock()
			close(done)
			cancel()
		}()
		runScrapeRollbackLoop(ctx)
	}()
}

func runScrapeRollbackLoop(ctx context.Context) {
	const limit = 10
	var lastID uint
	for {
		if ctx.Err() != nil {
			return
		}
		// 按主键游标递增查询，防止失败或未支持的记录卡住 offset=0 引发死循环。
		var mediaFiles []*models.ScrapeMediaFile
		err := db.Db.Where("status = ? AND id > ?", models.ScrapeMediaStatusRollbacking, lastID).
			Order("id ASC").Limit(limit).Find(&mediaFiles).Error
		if err != nil {
			helpers.AppLogger.Errorf("获取刮削失败的媒体文件失败：%v", err)
			return
		}
		if len(mediaFiles) == 0 {
			return
		}
		helpers.AppLogger.Infof("获取到 %d 个刮削失败的媒体文件", len(mediaFiles))
		for _, mediaFile := range mediaFiles {
			if ctx.Err() != nil {
				return
			}
			lastID = mediaFile.ID
			scrapePath := models.GetScrapePathByID(mediaFile.ScrapePathId)
			if err := rollbackScrapeMediaFile(scrapePath, mediaFile); err != nil {
				helpers.AppLogger.Errorf("回滚媒体文件 %s 失败：原因=%q，错误类型=%T", mediaFile.Name, helpers.SafeLogError(err), err)
				markScrapeRollbackFailed(mediaFile.ID, helpers.SafeLogError(err))
			} else if moved := markScrapeRollbackFailed(mediaFile.ID, "当前媒体类型暂不支持回滚"); moved {
				// 诸如电视剧存根或“其他”类型会返回 nil 且不改状态，必须移出 rollbacking 避免下轮重复死循环。
				helpers.AppLogger.Warnf("媒体文件 %s 未执行回滚且仍处于回滚中，已标记为整理失败", mediaFile.Name)
			} else {
				helpers.AppLogger.Infof("成功回滚媒体文件 %s", mediaFile.Name)
			}
		}
		if len(mediaFiles) < limit {
			return
		}
		timer := time.NewTimer(rollbackBatchDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func markScrapeRollbackFailed(id uint, reason string) bool {
	res := db.Db.Model(&models.ScrapeMediaFile{}).
		Where("id = ? AND status = ?", id, models.ScrapeMediaStatusRollbacking).
		Updates(map[string]any{
			"status":         models.ScrapeMediaStatusRenameFailed,
			"failure_reason": reason,
		})
	if res.Error != nil {
		helpers.AppLogger.Errorf("更新刮削回滚失败状态失败（ID=%d）：%v", id, res.Error)
		return false
	}
	return res.RowsAffected > 0
}

func appendRetiredTokenCronStopLocked(stopCtx context.Context) {
	if len(retiredTokenCronStops) > 0 {
		active := retiredTokenCronStops[:0]
		for _, existing := range retiredTokenCronStops {
			if existing != nil && existing.Err() == nil {
				active = append(active, existing)
			}
		}
		for i := len(active); i < len(retiredTokenCronStops); i++ {
			retiredTokenCronStops[i] = nil
		}
		retiredTokenCronStops = active
	}
	if stopCtx != nil && stopCtx.Err() == nil {
		retiredTokenCronStops = append(retiredTokenCronStops, stopCtx)
	}
}

func waitGroupDoneContext(wg *sync.WaitGroup) context.Context {
	if wg == nil {
		return nil
	}
	ctx, finish := context.WithCancel(context.Background())
	go func() {
		defer finish()
		wg.Wait()
	}()
	return ctx
}

// StopTokenCron 取消 Token 定时刷新任务上下文并停止调度器，返回等待在途回调和首轮异步刷新退出的 context。
func StopTokenCron() context.Context {
	tokenCronMu.Lock()
	cancel := tokenCronCancel
	tokenCronCancel = nil
	tokenCronCtx = nil
	wg := tokenCronInitialWG
	tokenCronInitialWG = nil
	scheduler := TokenCron
	if cancel != nil {
		cancel()
	}
	if scheduler != nil {
		appendRetiredTokenCronStopLocked(scheduler.Stop())
	}
	if wg != nil {
		appendRetiredTokenCronStopLocked(waitGroupDoneContext(wg))
	}
	appendRetiredTokenCronStopLocked(nil)
	waits := append([]context.Context(nil), retiredTokenCronStops...)
	tokenCronMu.Unlock()

	switch len(waits) {
	case 0:
		ctx, finish := context.WithCancel(context.Background())
		finish()
		return ctx
	case 1:
		return waits[0]
	default:
		doneCtx, finish := context.WithCancel(context.Background())
		go func() {
			defer finish()
			for _, stopCtx := range waits {
				<-stopCtx.Done()
			}
		}()
		return doneCtx
	}
}

// InitTokenCron 启动 OAuth Token 定时刷新调度，并为每轮执行绑定可取消的生命周期上下文。
func InitTokenCron() {
	tokenCronMu.Lock()
	defer tokenCronMu.Unlock()
	if db.IsMaintenance(db.Db) {
		return
	}
	if tokenCronCancel != nil {
		tokenCronCancel()
	}
	if TokenCron != nil {
		appendRetiredTokenCronStopLocked(TokenCron.Stop())
	}
	if tokenCronInitialWG != nil {
		appendRetiredTokenCronStopLocked(waitGroupDoneContext(tokenCronInitialWG))
	}
	ctx, cancel := context.WithCancel(context.Background())
	wg := &sync.WaitGroup{}
	scheduler := cron.New()
	scheduler.AddFunc("*/5 * * * *", func() {
		// helpers.AppLogger.Info("定时刷新 115 的访问凭证")
		RefreshOAuthAccessTokenContext(ctx)
	})
	scheduler.Start()
	TokenCron = scheduler
	tokenCronCtx = ctx
	tokenCronCancel = cancel
	tokenCronInitialWG = wg
}

// TriggerInitialOAuthRefresh 在 InitTokenCron 启动后异步触发首轮 OAuth 访问凭证刷新，
// 绑定当前 TokenCron 生命周期上下文并由 StopTokenCron 统一取消和等待退出。
func TriggerInitialOAuthRefresh() {
	tokenCronMu.Lock()
	if db.IsMaintenance(db.Db) {
		tokenCronMu.Unlock()
		return
	}
	ctx := tokenCronCtx
	wg := tokenCronInitialWG
	if ctx == nil || wg == nil || ctx.Err() != nil {
		tokenCronMu.Unlock()
		return
	}
	wg.Add(1)
	tokenCronMu.Unlock()
	go func() {
		defer wg.Done()
		RefreshOAuthAccessTokenContext(ctx)
	}()
}

func ensureGlobalCronContextLocked() context.Context {
	if globalCronCtx == nil || globalCronCtx.Err() != nil {
		globalCronCtx, globalCronCancel = context.WithCancel(context.Background())
	}
	return globalCronCtx
}

func currentGlobalStrmCron() string {
	strm, _ := configsettings.StrmSnapshot()
	return strm.Cron
}

func appendRetiredCronStopLocked(stopCtx context.Context) {
	if len(retiredCronStops) > 0 {
		active := retiredCronStops[:0]
		for _, existing := range retiredCronStops {
			if existing != nil && existing.Err() == nil {
				active = append(active, existing)
			}
		}
		for i := len(active); i < len(retiredCronStops); i++ {
			retiredCronStops[i] = nil
		}
		retiredCronStops = active
	}
	if stopCtx != nil && stopCtx.Err() == nil {
		retiredCronStops = append(retiredCronStops, stopCtx)
	}
}

func updateStrmCronLocked(expression string) error {
	if GlobalCron == nil {
		return nil
	}
	if strmCronPlan != GlobalCron {
		strmCronPlan, strmCronEntry, strmCronExpression = GlobalCron, 0, ""
	}
	if expression == strmCronExpression && (expression == "" || GlobalCron.Entry(strmCronEntry).ID == strmCronEntry) {
		return nil
	}
	var entry cron.EntryID
	if expression != "" {
		var err error
		entry, err = GlobalCron.AddFunc(expression, func() {
			// helpers.AppLogger.Info("启动 115 网盘同步任务")
			StartSyncCron()
		})
		if err != nil {
			return err
		}
	}
	if strmCronEntry != 0 {
		GlobalCron.Remove(strmCronEntry)
	}
	strmCronEntry, strmCronExpression = entry, expression
	return nil
}

// UpdateStrmCron 仅更新全局 STRM 定时同步计划，保留在途媒体库同步与其他全局任务。
func UpdateStrmCron() error {
	globalCronMu.Lock()
	defer globalCronMu.Unlock()
	if db.IsMaintenance(db.Db) {
		return errors.New("数据库维护期间无法应用 STRM 定时同步")
	}
	return updateStrmCronLocked(currentGlobalStrmCron())
}

// StopGlobalCron 取消全局定时任务生命周期上下文并停止调度器，返回等待在途回调退出的 context。
func StopGlobalCron() context.Context {
	globalCronMu.Lock()
	cancel := globalCronCancel
	globalCronCancel = nil
	globalCronCtx = nil
	scheduler := GlobalCron
	GlobalCron = nil
	strmCronPlan, strmCronEntry, strmCronExpression = nil, 0, ""
	backupCronPlan, backupCronEntry, backupCronExpression = nil, 0, ""
	updateCronPlan, updateCronEntry, updateCronExpression = nil, 0, ""
	mediaLibraryCronEntries = make(map[models.MediaServerType]cron.EntryID)
	mediaLibraryCronExpressions = make(map[models.MediaServerType]string)
	syncCleanupCronEntry, dbMaintenanceCronEntry = 0, 0
	retired := retiredCronStops
	retiredCronStops = nil
	globalCronMu.Unlock()
	if cancel != nil {
		cancel()
	}
	var waits []context.Context
	for _, stopCtx := range retired {
		if stopCtx != nil && stopCtx.Err() == nil {
			waits = append(waits, stopCtx)
		}
	}
	if scheduler != nil {
		if stopCtx := scheduler.Stop(); stopCtx != nil && stopCtx.Err() == nil {
			waits = append(waits, stopCtx)
		}
	}
	switch len(waits) {
	case 0:
		ctx, finish := context.WithCancel(context.Background())
		finish()
		return ctx
	case 1:
		return waits[0]
	default:
		ctx, finish := context.WithCancel(context.Background())
		go func() {
			for _, stopCtx := range waits {
				<-stopCtx.Done()
			}
			finish()
		}()
		return ctx
	}
}

// 初始化定时任务
func InitCron() {
	if db.IsMaintenance(db.Db) {
		return
	}
	type mediaConfigSnapshot struct {
		kind   models.MediaServerType
		config *models.MediaServerConfig
		err    error
	}
	mediaKinds := []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin}
	mediaSnapshots := make([]mediaConfigSnapshot, 0, len(mediaKinds))
	for _, kind := range mediaKinds {
		cfg, err := models.ReadMediaLibraryConfigSnapshot(kind)
		mediaSnapshots = append(mediaSnapshots, mediaConfigSnapshot{kind: kind, config: cfg, err: err})
	}
	backupConfig := models.GetOrCreateBackupConfig()

	globalCronMu.Lock()
	defer globalCronMu.Unlock()
	if db.IsMaintenance(db.Db) {
		return
	}
	cronCtx := ensureGlobalCronContextLocked()
	if GlobalCron != nil {
		appendRetiredCronStopLocked(GlobalCron.Stop())
	}
	GlobalCron = cron.New()
	strmCronPlan, strmCronEntry, strmCronExpression = GlobalCron, 0, ""
	syncCleanupCronEntry, dbMaintenanceCronEntry = 0, 0
	if err := updateStrmCronLocked(currentGlobalStrmCron()); err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("初始化 STRM 全局定时同步失败：%v", err)
	}
	if entry, err := GlobalCron.AddFunc("0 0 * * *", func() {
		// 每天 0 点清理过期的同步记录，透传 cronCtx 以响应优雅停机与维护排空取消。
		models.ClearExpiredSyncRecordsContext(cronCtx, syncRecordRetentionDays) // 保留最近 7 天的同步记录和对应日志
	}); err == nil {
		syncCleanupCronEntry = entry
	}

	GlobalCron.AddFunc("*/13 * * * *", func() {
		// helpers.AppLogger.Info("启动刮削任务")
		startScrapeCron()
	})
	mediaLibraryCronEntries = make(map[models.MediaServerType]cron.EntryID)
	mediaLibraryCronExpressions = make(map[models.MediaServerType]string)
	for _, snap := range mediaSnapshots {
		if err := updateMediaLibraryCronLocked(snap.kind, snap.config, snap.err); err != nil {
			helpers.AppLogger.Warnf("更新 %s 定时同步失败：%v", snap.kind.DisplayName(), err)
		}
	}

	GlobalCron.AddFunc("*/2 * * * *", func() {
		// helpers.AppLogger.Info("启动刮削回滚任务")
		StartScrapeRollbackCron()
	})
	GlobalCron.AddFunc("0 * * * *", func() {
		// 每小时清理一次请求统计数据，保留最近 7 天
		if err := models.CleanOldRequestStatsByHours(requestStatRetentionHours); err != nil {
			helpers.AppLogger.Errorf("清理请求统计数据失败：%v", err)
		} else {
			helpers.AppLogger.Infof("已清理 7 天前的请求统计数据")
		}
		cleanup115PlaybackDirectories(cronCtx)
	})
	if entry, err := GlobalCron.AddFunc("0 4 * * *", func() {
		runDailyDatabaseMaintenance(cronCtx)
	}); err == nil {
		dbMaintenanceCronEntry = entry
	}

	if err := updateBackupCronLocked(backupConfig); err != nil {
		helpers.AppLogger.Errorf("应用自动备份定时设置失败：%v", err)
	}
	updateState := configsettings.GetUpdateSettingsState()
	if err := updateAutoUpdateCronLocked(updateState.AutoCheckUpdate, updateState.UpdateCheckCron); err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Errorf("应用自动检查更新定时设置失败：%v", err)
	}

	GlobalCron.Start()
}

// 初始化 STRM 同步目录的定时任务
func InitSyncCron() {
	if err := InitSyncCronWithError(); err != nil {
		helpers.AppLogger.Errorf("初始化同步目录定时任务失败：%v", err)
	}
}
