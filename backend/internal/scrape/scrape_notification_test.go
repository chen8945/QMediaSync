package scrape

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
	notificationmanager "qmediasync/internal/notification/manager"
	"qmediasync/internal/providers/tmdb"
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

type stubSecretIdentify struct {
	err error
}

func (s stubSecretIdentify) Identify(*models.ScrapeMediaFile) error {
	return s.err
}

type stubSecretTmdb struct {
	err error
}

func (s stubSecretTmdb) CheckByNameAndYear(string, int, bool) (string, int64, int, error) {
	return "", 0, 0, s.err
}
func (s stubSecretTmdb) CheckByTmdbId(int64) (string, int, error) { return "", 0, s.err }
func (s stubSecretTmdb) CheckSeasonByTmdbId(int64, int) (*tmdb.SeasonDetail, error) {
	return nil, s.err
}

func TestScrapeFailureRedactsCredentialsAcrossPersistenceAndNotifications(t *testing.T) {
	setupTemporarySyncRecordTestDB(t)
	if err := db.Db.AutoMigrate(&models.ScrapeMediaFile{}, &models.Media{}, &models.MediaSeason{}, &models.MediaEpisode{}); err != nil {
		t.Fatal(err)
	}

	var (
		mu      sync.Mutex
		notices []*models.Notification
	)
	models.RegisterNotificationHooks(models.NotificationHooks{
		Enqueue: func(notif *models.Notification) {
			mu.Lock()
			notices = append(notices, notif)
			mu.Unlock()
		},
	})
	t.Cleanup(func() {
		models.RegisterNotificationHooks(models.NotificationHooks{})
	})

	const (
		tmdbKey      = "TMDB_RAW_KEY_ABCDEF12"
		tmdbToken    = "TMDB_BEARER_TOKEN_987654"
		aiKey        = "AI_SECRET_KEY_ZYXWVU99"
		baiduToken   = "BAIDU_ACCESS_TOKEN_778899"
		proxyPass    = "ProxyPassSecret888"
		wrappedToken = "WRAPPED_CUSTOM_SECRET_554433"
	)
	rawErr := helpers.WithLogSecrets(
		fmt.Errorf(
			`upstream failed: Get "https://api.themoviedb.org/3/search/movie?api_key=%s" via http://proxyuser:%s@proxy.local:8080; baidu https://pan.baidu.com/rest/2.0/xpan/file?access_token=%s; ai=%s; raw=%s; bearer=%s`,
			tmdbKey, proxyPass, baiduToken, aiKey, wrappedToken, tmdbToken,
		),
		wrappedToken,
	)

	settings := models.ScrapeSettings{
		TmdbApiKey:      tmdbKey,
		TmdbAccessToken: tmdbToken,
		AiApiKey:        aiKey,
	}
	proxyURL := fmt.Sprintf("http://proxyuser:%s@proxy.local:8080", proxyPass)
	scrapePath := &models.ScrapePath{
		SourceType:   models.SourceTypeLocal,
		MediaType:    models.MediaTypeMovie,
		VideoExtList: []string{".mkv"},
	}

	// 1. IdMovieImpl.Identify 保留 %w 错误链，movieScrapeImpl.Process 持久化脱敏后的 failure_reason。
	movie := &models.ScrapeMediaFile{
		ScrapePathId:  1,
		MediaType:     models.MediaTypeMovie,
		ScrapeType:    models.ScrapeTypeOnly,
		Name:          "测试电影",
		Path:          "/movies/Test.Movie.2024",
		VideoFilename: "Test.Movie.2024.mkv",
		Status:        models.ScrapeMediaStatusScanned,
	}
	if err := db.Db.Create(movie).Error; err != nil {
		t.Fatal(err)
	}
	idMovie := NewIdMovieImpl(scrapePath, t.Context(), stubSecretTmdb{err: rawErr}, nil, "")
	movieImpl := &movieScrapeImpl{
		ScrapeBase: ScrapeBase{
			scrapePath:   scrapePath,
			ctx:          t.Context(),
			settings:     settings,
			httpProxy:    proxyURL,
			identifyImpl: idMovie,
		},
	}
	if err := movieImpl.Process(movie); err == nil {
		t.Fatal("movieImpl.Process() returned nil, want error")
	}

	// 2. IdTvShowImpl.Identify 与电视剧/季批量失败辅助方法均脱敏。
	tvShowPath := &models.ScrapePath{
		SourceType:   models.SourceTypeLocal,
		MediaType:    models.MediaTypeTvShow,
		VideoExtList: []string{".mkv"},
	}
	ep1 := &models.ScrapeMediaFile{
		ScrapePathId:  2,
		MediaType:     models.MediaTypeTvShow,
		ScrapeType:    models.ScrapeTypeOnly,
		Name:          "测试剧集",
		TvshowPath:    "/tv/Show.2024",
		VideoFilename: "Show.S01E01.2024.mkv",
		SeasonNumber:  1,
		EpisodeNumber: 1,
		BatchNo:       "b1",
		Status:        models.ScrapeMediaStatusScanned,
	}
	ep2 := &models.ScrapeMediaFile{
		ScrapePathId:  2,
		MediaType:     models.MediaTypeTvShow,
		ScrapeType:    models.ScrapeTypeOnly,
		Name:          "测试剧集",
		TvshowPath:    "/tv/Show.2024",
		VideoFilename: "Show.S01E02.2024.mkv",
		SeasonNumber:  1,
		EpisodeNumber: 2,
		BatchNo:       "b1",
		Status:        models.ScrapeMediaStatusScanned,
	}
	if err := db.Db.Create([]*models.ScrapeMediaFile{ep1, ep2}).Error; err != nil {
		t.Fatal(err)
	}
	idTv := NewIdTvShowImpl(tvShowPath, t.Context(), stubSecretTmdb{err: rawErr}, nil, "")
	idTv.settings = settings
	if err := idTv.Identify(ep1); err == nil {
		t.Fatal("idTv.Identify() returned nil, want error")
	}
	var ep1AfterID models.ScrapeMediaFile
	if err := db.Db.First(&ep1AfterID, ep1.ID).Error; err != nil {
		t.Fatal(err)
	}
	secrets := []string{tmdbKey, tmdbToken, aiKey, baiduToken, proxyPass, wrappedToken}
	for _, secret := range secrets {
		if strings.Contains(ep1AfterID.FailedReason, secret) {
			t.Fatalf("IdTvShowImpl.Identify leaked secret %q in failure_reason=%q", secret, ep1AfterID.FailedReason)
		}
	}

	tvImpl := &tvShowScrapeImpl{
		ScrapeBase: ScrapeBase{
			scrapePath:   tvShowPath,
			ctx:          t.Context(),
			settings:     settings,
			httpProxy:    proxyURL,
			identifyImpl: stubSecretIdentify{err: rawErr},
		},
	}
	if err := tvImpl.ScrapeFailedAllEpisodeBySeason(ep2, tvImpl.safeErrorReason(rawErr)); err != nil {
		t.Fatalf("ScrapeFailedAllEpisodeBySeason() error = %v", err)
	}
	var ep2AfterSeason models.ScrapeMediaFile
	if err := db.Db.First(&ep2AfterSeason, ep2.ID).Error; err != nil {
		t.Fatal(err)
	}
	for _, secret := range secrets {
		if strings.Contains(ep2AfterSeason.FailedReason, secret) {
			t.Fatalf("ScrapeFailedAllEpisodeBySeason leaked secret %q in failure_reason=%q", secret, ep2AfterSeason.FailedReason)
		}
	}

	// 验证即使直接传入未预脱敏的字符串，批量失败辅助方法仍会对已知配置密钥、URL 凭据与代理口令兜底脱敏。
	rawTextWithoutWrapper := fmt.Sprintf(
		`Get "https://api.themoviedb.org/3/tv/1?api_key=%s" via http://proxyuser:%s@proxy.local:8080; baidu https://pan.baidu.com/rest/2.0/xpan/file?access_token=%s; ai=%s; bearer=%s`,
		tmdbKey, proxyPass, baiduToken, aiKey, tmdbToken,
	)
	if err := tvImpl.RenamedFailedAllEdpisode(ep2, rawTextWithoutWrapper); err != nil {
		t.Fatalf("RenamedFailedAllEdpisode() error = %v", err)
	}

	// 验证所有数据库行和通知文本均未泄露任何凭据。
	var rows []models.ScrapeMediaFile
	if err := db.Db.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.FailedReason == "" {
			t.Fatalf("row id=%d unexpectedly has empty failure_reason", row.ID)
		}
		for _, secret := range secrets {
			if strings.Contains(row.FailedReason, secret) {
				t.Fatalf("DB row id=%d leaked secret %q in failure_reason=%q", row.ID, secret, row.FailedReason)
			}
		}
	}

	mu.Lock()
	captured := append([]*models.Notification(nil), notices...)
	mu.Unlock()
	if len(captured) < 2 {
		t.Fatalf("expected failure notifications, got %d", len(captured))
	}
	for idx, n := range captured {
		for _, secret := range secrets {
			if strings.Contains(n.Content, secret) {
				t.Fatalf("notification[%d] leaked secret %q in content=%q", idx, secret, n.Content)
			}
		}
	}

	// 确认 IdMovieImpl 保留了原始错误包装链（errors.Is 可穿透）。
	sentinel := errors.New("sentinel-upstream")
	idMovieWrapped := NewIdMovieImpl(scrapePath, t.Context(), stubSecretTmdb{err: sentinel}, nil, "")
	if err := idMovieWrapped.Identify(&models.ScrapeMediaFile{
		Path:          "/movies/Test.Movie.2024",
		VideoFilename: "Test.Movie.2024.mkv",
	}); !errors.Is(err, sentinel) {
		t.Fatalf("IdMovieImpl.Identify() did not preserve wrapped error chain: %v", err)
	}
}
