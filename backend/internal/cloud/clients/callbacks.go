package clients

import (
	"fmt"
	"time"

	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
	notificationmanager "qmediasync/internal/notification/manager"
)

// HandleV115TokenInvalid 处理 115 访问凭证失效事件。
func HandleV115TokenInvalid(event v115open.TokenInvalidEvent) error {
	helpers.AppLogger.Infof("收到 V115 访问凭证失效事件，开始处理，账号 ID：%d", event.AccountID)
	account, err := models.GetAccountById(event.AccountID)
	if err != nil {
		helpers.AppLogger.Errorf("查询开放平台账号失败：%v", err)
		return err
	}
	if event.RefreshToken == "" {
		err := fmt.Errorf("V115 访问凭证失效事件缺少原始 refresh_token")
		helpers.AppLogger.Warnf("账号 %d %v，跳过清空凭证", account.ID, err)
		return err
	}
	if !account.ClearTokenIfCredentialsMatch(event.Token, event.RefreshToken, event.Reason) {
		helpers.AppLogger.Debugf("账号 %d 凭据已更新，跳过过期凭证清理", account.ID)
		return nil
	}
	v115open.UpdateTokenIfCurrent(account.ID, event.Token, event.RefreshToken, "", "")
	notif := &notification.Notification{
		Type:      notification.SystemAlert,
		Title:     "🔐 115 开放平台访问凭证已失效",
		Content:   fmt.Sprintf("账号 ID：%d\n用户名：%s\n请重新授权\n⏰ 时间：%s", int(account.ID), account.Username, time.Now().Format("2006-01-02 15:04:05")),
		Timestamp: time.Now(),
		Priority:  notification.HighPriority,
	}
	if notificationmanager.GlobalEnhancedNotificationManager != nil {
		notificationmanager.GlobalEnhancedNotificationManager.EnqueueNotification(notif)
	}
	return nil
}

// HandleOpenListTokenSaveSync 同步持久化 OpenList 访问凭证保存事件。
func HandleOpenListTokenSaveSync(eventData openlist.TokenSaveEvent) error {
	if eventData.AccountID == 0 || eventData.Token == "" {
		return fmt.Errorf("OpenList 访问凭证保存事件缺少有效的登录快照")
	}
	committed := false
	defer func() {
		if committed {
			models.NotifyAccountChanged(models.SourceTypeOpenList, eventData.AccountID)
		}
	}()
	mu := openListAuthorizationMutex(eventData.AccountID)
	mu.Lock()
	defer mu.Unlock()
	updated, err := models.PersistOpenListTokenIfCurrent(
		eventData.AccountID,
		eventData.BaseURL,
		eventData.Username,
		eventData.Password,
		eventData.PreviousToken,
		eventData.Token,
		helpers.NowUnixMilli()+48*60*60*1000,
	)
	if err != nil {
		helpers.AppLogger.Errorf("OpenList 账号 %d 访问凭证保存失败：%v", eventData.AccountID, err)
		return err
	}
	if !updated {
		helpers.AppLogger.Debugf("OpenList 账号 %d 配置已更新或已删除，跳过旧登录结果", eventData.AccountID)
	}
	committed = updated
	return nil
}
