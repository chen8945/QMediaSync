package emby

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
	notificationmanager "qmediasync/internal/notification/manager"
)

const notificationTestItem = "0886c67586e970b3684cd408cf1bdeca"

func setupMediaNotificationTestDB(t *testing.T, tables ...any) *gorm.DB {
	t.Helper()
	conn, err := gorm.Open(sqlite.Open(fastTestSQLiteDSN(filepath.Join(t.TempDir(), "notify.db"))), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if sqlDB, err := conn.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	if len(tables) > 0 {
		if err := conn.AutoMigrate(tables...); err != nil {
			t.Fatal(err)
		}
	}
	previousDB, previousLogger := db.Db, helpers.AppLogger
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		db.Db, helpers.AppLogger = previousDB, previousLogger
	})
	return conn
}

func saveMediaNotificationTestConfig(t *testing.T, conn *gorm.DB, kind models.MediaServerType, url string, notify, extract int) *models.MediaServerConfig {
	t.Helper()
	config := &models.MediaServerConfig{
		Enabled:                  true,
		MediaServerType:          kind,
		ServerURL:                url,
		APIKey:                   "test",
		MediaNotificationEnabled: notify == 1,
		ExtractMediaInfoEnabled:  extract == 1,
		DeleteNetdiskEnabled:     true,
		SyncEnabled:              true,
	}
	if err := conn.Create(config).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.UpdateMediaLibraryConfig(kind, map[string]any{"webhook_auth_enabled": false}); err != nil {
		t.Fatal(err)
	}
	return config
}

func TestMediaLibraryNotificationsStopWaitsAndPreventsOverlap(t *testing.T) {
	if err := StartMediaLibraryNotifications(); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	queueMediaWebhook(func(ctx context.Context) { close(started); <-ctx.Done(); <-release })
	<-started
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if err := StopMediaLibraryNotifications(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("停止没有等待在途任务：%v", err)
	}
	if err := StartMediaLibraryNotifications(); err == nil {
		t.Fatal("旧任务未退出却重新启动")
	}
	var late atomic.Int32
	queueMediaWebhook(func(context.Context) { late.Add(1) })
	close(release)
	if err := StopMediaLibraryNotifications(t.Context()); err != nil {
		t.Fatal(err)
	}
	if late.Load() != 0 {
		t.Fatal("停机期间继续接收通知任务")
	}
	if err := StartMediaLibraryNotifications(); err != nil {
		t.Fatal(err)
	}
	resumed := make(chan struct{})
	queueMediaWebhook(func(context.Context) { close(resumed) })
	<-resumed
	if err := StopMediaLibraryNotifications(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestMediaLibraryNotificationHistoricalDisplay(t *testing.T) {
	event := WebhookNotificationEvent{
		Event:    "library.deleted",
		ServerID: "server",
		Item: WebhookNotificationItem{
			ID:   notificationTestItem,
			Name: "plugin fallback",
		},
	}
	input := models.EmbyDeletionInput{ServerID: "server", Owners: []models.EmbyDeletionOwner{{Item: models.EmbyMediaItem{ServerId: "server", ItemId: notificationTestItem, Name: "原文 \\\"引号\"", SeriesName: "原剧名", SeriesId: "series", ParentIndexNumber: 1, IndexNumber: 2}}}}
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	record := models.EmbyWebhookRecord{MediaServerType: models.MediaServerJellyfin, ServerID: "server", InputJSON: string(body)}
	got := EnrichNotificationEventWithHistory(event, record)
	if got.Item.Name != input.Owners[0].Item.Name || got.Item.SeriesName != "原剧名" || got.Item.IndexNumber != 2 {
		t.Fatalf("未优先历史原文：%+v", got)
	}
	record.ServerID = "other"
	if got = EnrichNotificationEventWithHistory(event, record); got.Item.Name != event.Item.Name {
		t.Fatal("采用了另一实例历史文字")
	}
}

func TestMediaLibrarySeriesBuffersIsolateConnections(t *testing.T) {
	conn := setupMediaNotificationTestDB(t, &models.MediaServerConfig{})
	embyConfig := saveMediaNotificationTestConfig(t, conn, models.MediaServerEmby, "http://same.invalid", 1, 0)
	jellyfinConfig := saveMediaNotificationTestConfig(t, conn, models.MediaServerJellyfin, "http://same.invalid", 1, 0)
	if err := StartMediaLibraryNotifications(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := StopMediaLibraryNotifications(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	n := newMediaNotifier(embyConfig)
	n.addEpisode("series", 1, 1, "episode", "Emby", time.Now(), false)
	newMediaNotifier(jellyfinConfig).addEpisode("series", 2, 2, "episode", "Jellyfin", time.Now(), false)
	if err := models.UpdateMediaLibraryConfig(models.MediaServerEmby, map[string]any{"api_key": "rotated"}); err != nil {
		t.Fatal(err)
	}
	rotated, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
	if err != nil {
		t.Fatal(err)
	}
	newMediaNotifier(rotated).addEpisode("series", 3, 3, "episode", "Emby rotated", time.Now(), false)
	n.addEpisode("series", 9, 9, "stale", "old connection", time.Now(), false)
	future := time.Now().Add(time.Minute)
	added, _ := takeSeriesNotifications(future, models.MediaServerJellyfin)
	if len(added) != 1 || len(added[0].Seasons[2]) != 1 || len(added[0].Seasons[1]) != 0 {
		t.Fatalf("两端同ID缓冲串用：%+v", added)
	}
	added, _ = takeSeriesNotifications(future, models.MediaServerEmby)
	if len(added) != 2 {
		t.Fatalf("换连接的缓冲被旧连接吸收：%+v", added)
	}
	for _, series := range added {
		if len(series.Seasons[9]) != 0 {
			t.Fatal("旧连接继续加入缓冲")
		}
	}
}

func TestMediaNotifierHonorsDisabledConfigAndRules(t *testing.T) {
	conn := setupMediaNotificationTestDB(t, &models.MediaServerConfig{}, &notification.NotificationChannel{}, &notification.NotificationRule{}, &notification.CustomWebhookChannelConfig{})
	captured := make(chan map[string]string, 4)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var message map[string]string
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			t.Error(err)
		}
		captured <- message
		w.WriteHeader(http.StatusNoContent)
	}))
	defer sink.Close()
	channel := notification.NotificationChannel{ChannelType: "webhook", ChannelName: "capture", IsEnabled: true}
	if err := conn.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&notification.CustomWebhookChannelConfig{ChannelID: channel.ID, Endpoint: sink.URL, Method: "POST", Format: "json", Template: `{"title":"{{title}}","content":"{{content}}"}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&notification.NotificationRule{ChannelID: channel.ID, EventType: string(notification.MediaRemoved), IsEnabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	manager := notificationmanager.NewEnhancedNotificationManager(conn, nil, notificationmanager.ChannelFactory{})
	if err := manager.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	previous := notificationmanager.GlobalEnhancedNotificationManager
	notificationmanager.GlobalEnhancedNotificationManager = manager
	t.Cleanup(func() { notificationmanager.GlobalEnhancedNotificationManager = previous })

	config := saveMediaNotificationTestConfig(t, conn, models.MediaServerEmby, "http://emby.invalid", 1, 0)
	if err := models.UpdateMediaLibraryConfig(models.MediaServerEmby, map[string]any{"media_notification_enabled": false}); err != nil {
		t.Fatal(err)
	}
	newMediaNotifier(config).sendDeletedMovie(t.Context(), "stopped")
	select {
	case message := <-captured:
		t.Fatalf("关闭本端通知后仍发送：%v", message)
	default:
	}

	if err := conn.Model(&notification.NotificationRule{}).Where("event_type = ?", notification.MediaRemoved).Update("is_enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	manager.ReloadRules()
	if err := models.UpdateMediaLibraryConfig(models.MediaServerEmby, map[string]any{"media_notification_enabled": true}); err != nil {
		t.Fatal(err)
	}
	fresh, err := models.ReadMediaLibraryConfigSnapshot(models.MediaServerEmby)
	if err != nil {
		t.Fatal(err)
	}
	newMediaNotifier(fresh).sendDeletedMovie(t.Context(), "disabled rule")
	select {
	case message := <-captured:
		t.Fatalf("关闭的规则仍发送：%v", message)
	default:
	}
}
