package scrape

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
	notificationmanager "qmediasync/internal/notification/manager"
)

// 通过真实通知路由捕获完成事件，避免用展示测试替代生产数据衔接。
type scrapeNotificationRecorder struct {
	mu      sync.Mutex
	notices []*notification.Notification
	gate    <-chan struct{}
}

func (r *scrapeNotificationRecorder) Send(ctx context.Context, n *notification.Notification) error {
	if r.gate != nil {
		select {
		case <-r.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.mu.Lock()
	r.notices = append(r.notices, n)
	r.mu.Unlock()
	return nil
}
func (*scrapeNotificationRecorder) GetChannelType() string { return "telegram" }
func (*scrapeNotificationRecorder) IsHealthy() bool        { return true }

func (r *scrapeNotificationRecorder) snapshot() []*notification.Notification {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*notification.Notification(nil), r.notices...)
}

func TestScrapeCompletionPublishesSavedYearWithoutChangingLegacyContent(t *testing.T) {
	for _, kind := range []models.MediaType{models.MediaTypeMovie, models.MediaTypeTvShow} {
		t.Run(string(kind), func(t *testing.T) {
			setupTemporarySyncRecordTestDB(t)
			sqlDB, err := db.Db.DB()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sqlDB.Close() })
			if err := db.Db.AutoMigrate(&models.ScrapeMediaFile{}, &notification.NotificationChannel{}, &notification.NotificationRule{}, &notification.TelegramChannelConfig{}); err != nil {
				t.Fatal(err)
			}
			channel := notification.NotificationChannel{ChannelType: "telegram", IsEnabled: true}
			if err := db.Db.Create(&channel).Error; err != nil {
				t.Fatal(err)
			}
			for _, row := range []any{&notification.TelegramChannelConfig{ChannelID: channel.ID}, &notification.NotificationRule{ChannelID: channel.ID, EventType: string(notification.ScrapeFinished), IsEnabled: true}} {
				if err := db.Db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			recorder := &scrapeNotificationRecorder{}
			manager := notificationmanager.NewEnhancedNotificationManager(db.Db, nil, notificationmanager.ChannelFactory{Telegram: func(*notification.TelegramChannelConfig, string) (notificationmanager.ChannelHandler, error) {
				return recorder, nil
			}})
			if err := manager.LoadChannels(); err != nil {
				t.Fatal(err)
			}
			old := notificationmanager.GlobalEnhancedNotificationManager
			notificationmanager.GlobalEnhancedNotificationManager = manager
			t.Cleanup(func() {
				_ = manager.StopAllContext(context.Background())
				notificationmanager.GlobalEnhancedNotificationManager = old
			})
			file := &models.ScrapeMediaFile{Name: "真实名称", Year: 1999, MediaType: kind, Media: &models.Media{Year: 2026, PosterPath: "https://example.invalid/poster.jpg"}, CategoryName: "剧情", Resolution: "1080p", SourceType: models.SourceTypeOpenList, ScrapeType: models.ScrapeTypeOnly, SeasonNumber: 1, EpisodeNumber: 3, TmdbId: 42, BatchNo: "batch"}
			if err := db.Db.Create(file).Error; err != nil {
				t.Fatal(err)
			}
			if kind == models.MediaTypeMovie {
				(&movieScrapeImpl{}).FinishMovie(file)
			} else {
				(&tvShowScrapeImpl{}).FinishEpisode(file)
			}
			// 通过排空通知队列等待异步投递完成，避免与后台 worker 竞争。
			if err := manager.StopAllContext(t.Context()); err != nil {
				t.Fatal(err)
			}
			notices := recorder.snapshot()
			if len(notices) != 1 {
				t.Fatal("完成通知次数错误", len(notices))
			}
			n := notices[0]
			r := n.ScrapeResult
			if r == nil || r.Name != file.Name || r.Year != 2026 || r.MediaType != string(kind) || r.Category != file.CategoryName || r.Resolution != file.Resolution {
				t.Fatal("生产数据未使用最终保存的媒体事实", r)
			}
			if n.Title != fmt.Sprintf("✅ %s 刮削整理完成", file.Name) || !strings.Contains(n.Content, "类别：剧情，分辨率：1080p") || n.Image != file.Media.PosterPath {
				t.Fatal("其他渠道的既有内容改变", n)
			}
			if (r.Episodes == "S01E03") != (kind == models.MediaTypeTvShow) {
				t.Fatal("季集快照与完成结果不符", r)
			}
			file.Media.Year = 2030
			file.Name = "后续修改"
			if r.Year != 2026 || r.Name != "真实名称" {
				t.Fatal("已发布快照持有可变媒体对象", r)
			}
		})
	}
}

func TestScrapeCompletionEnqueuesNotificationWithoutBlockingWorker(t *testing.T) {
	for _, kind := range []models.MediaType{models.MediaTypeMovie, models.MediaTypeTvShow} {
		t.Run(string(kind), func(t *testing.T) {
			setupTemporarySyncRecordTestDB(t)
			sqlDB, err := db.Db.DB()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sqlDB.Close() })
			if err := db.Db.AutoMigrate(&models.ScrapeMediaFile{}, &notification.NotificationChannel{}, &notification.NotificationRule{}, &notification.TelegramChannelConfig{}); err != nil {
				t.Fatal(err)
			}
			channel := notification.NotificationChannel{ChannelType: "telegram", IsEnabled: true}
			if err := db.Db.Create(&channel).Error; err != nil {
				t.Fatal(err)
			}
			for _, row := range []any{&notification.TelegramChannelConfig{ChannelID: channel.ID}, &notification.NotificationRule{ChannelID: channel.ID, EventType: string(notification.ScrapeFinished), IsEnabled: true}} {
				if err := db.Db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			gate := make(chan struct{})
			var closeGateOnce sync.Once
			releaseGate := func() { closeGateOnce.Do(func() { close(gate) }) }
			recorder := &scrapeNotificationRecorder{gate: gate}
			manager := notificationmanager.NewEnhancedNotificationManager(db.Db, nil, notificationmanager.ChannelFactory{Telegram: func(*notification.TelegramChannelConfig, string) (notificationmanager.ChannelHandler, error) {
				return recorder, nil
			}})
			if err := manager.LoadChannels(); err != nil {
				t.Fatal(err)
			}
			old := notificationmanager.GlobalEnhancedNotificationManager
			notificationmanager.GlobalEnhancedNotificationManager = manager
			t.Cleanup(func() {
				releaseGate()
				_ = manager.StopAllContext(context.Background())
				notificationmanager.GlobalEnhancedNotificationManager = old
			})
			file := &models.ScrapeMediaFile{Name: "慢通知测试", Year: 2025, MediaType: kind, Media: &models.Media{Year: 2025, PosterPath: "https://example.invalid/poster.jpg"}, CategoryName: "剧情", Resolution: "1080p", SourceType: models.SourceTypeOpenList, ScrapeType: models.ScrapeTypeOnly, SeasonNumber: 1, EpisodeNumber: 1, TmdbId: 99, BatchNo: "async-batch"}
			if err := db.Db.Create(file).Error; err != nil {
				t.Fatal(err)
			}
			finished := make(chan struct{})
			go func() {
				if kind == models.MediaTypeMovie {
					(&movieScrapeImpl{}).FinishMovie(file)
				} else {
					(&tvShowScrapeImpl{}).FinishEpisode(file)
				}
				close(finished)
			}()
			select {
			case <-finished:
			case <-time.After(time.Second):
				t.Fatal("FinishMovie/FinishEpisode 被慢通知渠道同步阻塞")
			}
			releaseGate()
			if err := manager.StopAllContext(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := len(recorder.snapshot()); got != 1 {
				t.Fatalf("异步排空后通知数量=%d，期望 1", got)
			}
		})
	}
}
