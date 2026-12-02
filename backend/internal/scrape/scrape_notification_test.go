package scrape

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
	"qmediasync/internal/notificationmanager"
)

// 通过真实通知路由捕获完成事件，避免用展示测试替代生产数据衔接。
type scrapeNotificationRecorder struct{ notices []*notification.Notification }

func (r *scrapeNotificationRecorder) Send(_ context.Context, n *notification.Notification) error {
	r.notices = append(r.notices, n)
	return nil
}
func (*scrapeNotificationRecorder) GetChannelType() string { return "telegram" }
func (*scrapeNotificationRecorder) IsHealthy() bool        { return true }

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
			if len(recorder.notices) != 1 {
				t.Fatal("完成通知次数错误", len(recorder.notices))
			}
			n := recorder.notices[0]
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
