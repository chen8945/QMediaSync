package controllers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/playback"
)

func baiduURLCacheKey(pickCode, ua string) string {
	return fmt.Sprintf("baidupanurl:%s, ua=%s", pickCode, ua)
}

func TestPlaybackPreloadOrdinaryTakeoverReusesActiveSignature(t *testing.T) {
	setupControllerTestDB(t, &models.Account{}, &models.Settings{})
	synctest.Test(t, func(t *testing.T) {
		setup115PlaybackCache(t)
		setup115PlaybackSettings(t, &models.Settings{URLValidityCheckEnabled: 0})

		p := playback.NewPreloader()
		p.Start(t.Context())
		p.Apply(true, configsettings.GetPlaybackSettingsSnapshot().Generation)
		defer p.Stop()

		previousPreloader, previousManager, previousService := playback.DefaultPreloader, playback.DefaultManager, playback.DefaultDirectLinkService
		playback.DefaultPreloader = p
		playback.DefaultManager = playback.NewManager()
		started, release := make(chan struct{}), make(chan struct{})
		var calls, unexpectedCalls atomic.Int32
		playback.DefaultDirectLinkService = playback.NewDirectLinkService(playback.DirectLinkOptions{
			Preloader: p,
			Manager:   playback.DefaultManager,
			Resolve115: func(ctx context.Context, _ *models.Account, _, _ string) (string, error) {
				if calls.Add(1) == 1 {
					close(started)
					<-release
					expires := time.Now().Add(15 * time.Minute).Unix()
					return fmt.Sprintf("https://a.115cdn.net/video?t=%d&k=do-not-log-secret", expires), nil
				}
				unexpectedCalls.Add(1)
				return "", fmt.Errorf("unexpected duplicate resolve call")
			},
		})
		defer func() {
			playback.DefaultDirectLinkService = previousService
			playback.DefaultPreloader = previousPreloader
			playback.DefaultManager = previousManager
		}()

		account := &models.Account{
			BaseModel:  models.BaseModel{ID: 9000007},
			SourceType: models.SourceType115,
			UserId:     "fixture-user",
			Token:      "fixture-token",
		}
		if err := db.Db.Create(account).Error; err != nil {
			t.Fatal(err)
		}

		rawURL := "/115/newurl?pickcode=fixture-pick&userid=fixture-user&force=1"
		identity, run, ok := NewPlaybackPreload(PlaybackPreloadSource{URL: rawURL, UA: "fixture-player", ForceDirect: true})
		if !ok || !p.Submit(playback.PreloadCandidate{Key: t.Name(), Scope: t.Name(), Kind: playback.PreloadNext, Source: identity, Run: run}) {
			t.Fatal("未接纳 115 预加载候选")
		}
		<-started

		response := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(response)
		c.Request = httptest.NewRequest(http.MethodGet, rawURL, nil)
		c.Request.Header.Set("User-Agent", "fixture-player")
		done := make(chan struct{})
		go func() { Get115UrlByPickCode(c); close(done) }()
		synctest.Wait()
		close(release)
		<-done
		if response.Code != http.StatusFound || calls.Load() != 1 || unexpectedCalls.Load() != 0 || !strings.Contains(response.Header().Get("Location"), "115cdn.net") {
			t.Fatalf("普通播放未复用在途签名：HTTP=%d，sign=%d unexpected=%d loc=%q", response.Code, calls.Load(), unexpectedCalls.Load(), response.Header().Get("Location"))
		}
	})
}

func TestPlaybackPreloadConstructorRejectsUnknownTargets(t *testing.T) {
	for _, raw := range []string{
		"https://third.invalid/video.mp4", "/115/url/", "/Items/123", "/115/newurl?pickcode=", "/115/newurl?pickcode=a&pickcode=b",
		"/115/newurl?pickcode=a&force=2", "/115/newurl?pickcode=a&force=x", "/115/newurl?pickcode=a&userid=a&userid=b", "https://secret@qms.test/115/newurl?pickcode=a",
	} {
		if _, _, ok := NewPlaybackPreload(PlaybackPreloadSource{URL: raw, UA: "player"}); ok {
			t.Errorf("接受了无效目标 %q", raw)
		}
		if account := PlaybackPreloadAccount(raw); account != (playback.PreloadAccount{}) {
			t.Errorf("无效目标产生了账号提示：%+v", account)
		}
	}
	for _, raw := range []string{"/115/newurl?pickcode=a", "/115/url/video.mkv?pickcode=a&userid=user", "/baidupan/url/video.mkv?pickcode=123&userid=user"} {
		if _, run, ok := NewPlaybackPreload(PlaybackPreloadSource{URL: raw, UA: "player", ForceDirect: true}); !ok || run == nil {
			t.Errorf("拒绝已有稳定入口 %q", raw)
		}
	}
}

func TestPlaybackPreloadAccountHintDoesNotReadDatabase(t *testing.T) {
	setupControllerTestDB(t, &models.Account{})
	var queries atomic.Int32
	if err := db.Db.Callback().Query().Before("gorm:query").Register("preload-account-hint", func(*gorm.DB) { queries.Add(1) }); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name     string
		raw      string
		provider string
		userID   string
	}{
		{"115-encoded-uid", "/115/newurl?pickcode=a&userid=User%2B001", "115", "User+001"},
		{"115-filename-route", "https://qms.invalid/115/url/a.mkv?pickcode=a&userid=USER-2&force=1", "115", "USER-2"},
		{"baidu-separate-provider", "/baidupan/url/a.mkv?pickcode=123&userid=User%2B001", string(models.SourceTypeBaiduPan), "User+001"},
		{"unknown-uid", "/115/newurl?pickcode=a", "", ""},
		{"blank-uid", "/115/newurl?pickcode=a&userid=%20", "", ""},
		{"overlong-uid", "/115/newurl?pickcode=a&userid=" + strings.Repeat("a", 257), "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			account := PlaybackPreloadAccount(test.raw)
			if account.Provider != test.provider || account.UserID != test.userID || account.AccountID != 0 {
				t.Errorf("账号提示=%+v，期望 provider=%q userid=%q", account, test.provider, test.userID)
			}
		})
	}
	if queries.Load() != 0 {
		t.Fatalf("账号提示执行了 %d 次数据库查询", queries.Load())
	}
}

func TestPlaybackPreloadFactoryBaiduCachesForOrdinaryPlayback(t *testing.T) {
	router, target := setupBaiduPlaybackTest(t)
	previousTransport := http.DefaultTransport
	var calls, queries atomic.Int32
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.Host != "pan.baidu.com" || r.URL.Query().Get("method") != "filemetas" {
			t.Fatal("后台访问了媒体或非文件元数据接口")
		}
		fileID := strings.Trim(r.URL.Query().Get("fsids"), "[]")
		return proxy115TestResponse(r, 200, fmt.Sprintf(`{"errno":0,"list":[{"fs_id":%s,"dlink":"https://d.pcs.baidu.com/file?key=private"}]}`, fileID), nil), nil
	})
	t.Cleanup(func() { http.DefaultTransport = previousTransport })
	if err := db.Db.Callback().Query().Before("gorm:query").Register("preload-query-count", func(*gorm.DB) { queries.Add(1) }); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		p := playback.NewPreloader()
		p.Start(t.Context())
		p.Apply(true, configsettings.GetPlaybackSettingsSnapshot().Generation)
		defer p.Stop()
		identity, run, ok := NewPlaybackPreload(PlaybackPreloadSource{URL: target, UA: "Baidu Player"})
		if !ok || !p.Submit(playback.PreloadCandidate{Key: t.Name(), Scope: t.Name(), Source: identity, Kind: playback.PreloadNext, Run: run}) {
			t.Fatal("未接纳已授权百度候选")
		}
		synctest.Wait()
		if calls.Load() != 1 || queries.Load() != 1 || len(db.Cache.Get(baiduURLCacheKey("123", "Baidu Player"))) == 0 || len(db.Cache.Get(baiduURLCacheKey("123", "other"))) != 0 {
			t.Fatalf("取链/账号读取/UA 缓存不符：calls=%d queries=%d", calls.Load(), queries.Load())
		}
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("User-Agent", "Baidu Player")
		router.ServeHTTP(response, request)
		location := response.Header().Get("Location")
		if response.Code != http.StatusFound || !strings.HasPrefix(location, "/proxy-115?baidupan=1&ticket=") || strings.Contains(location, "access_token") || calls.Load() != 1 || queries.Load() != 2 {
			t.Fatalf("普通播放未复用百度缓存或改变代理契约：HTTP=%d location=%q calls=%d queries=%d", response.Code, location, calls.Load(), queries.Load())
		}
		identity, run, ok = NewPlaybackPreload(PlaybackPreloadSource{URL: strings.Replace(target, "pickcode=123", "pickcode=124", 1), UA: "Baidu Player"})
		if !ok || !p.Submit(playback.PreloadCandidate{Key: t.Name() + "-second", Scope: t.Name(), Source: identity, Kind: playback.PreloadNext, Run: run}) {
			t.Fatal("未接纳同账号下一候选")
		}
		synctest.Wait()
		if calls.Load() != 1 || queries.Load() != 3 {
			t.Fatalf("账号间隔内提前取链或重复查库：calls=%d queries=%d", calls.Load(), queries.Load())
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if calls.Load() != 2 || queries.Load() != 3 || len(db.Cache.Get(baiduURLCacheKey("124", "Baidu Player"))) == 0 {
			t.Fatalf("配额恢复未复用已核验账号：calls=%d queries=%d", calls.Load(), queries.Load())
		}
	})
}

func TestPlaybackPreloadFactoryCredentialChangeDuringLookupCancels(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("without-userid=%v", legacy), func(t *testing.T) {
			setupControllerTestDB(t, &models.Account{}, &models.SyncFile{})
			setup115PlaybackCache(t)
			account := &models.Account{SourceType: models.SourceType115, UserId: "lookup-user", Token: "private"}
			if err := db.Db.Create(account).Error; err != nil {
				t.Fatal(err)
			}
			if legacy {
				if err := db.Db.Create(&models.SyncFile{SourceType: models.SourceType115, AccountId: account.ID, V115PickCode: "lookup-pick"}).Error; err != nil {
					t.Fatal(err)
				}
			}
			synctest.Test(t, func(t *testing.T) {
				p := playback.NewPreloader()
				p.Start(t.Context())
				p.Apply(true, configsettings.GetPlaybackSettingsSnapshot().Generation)
				defer p.Stop()
				var lookups atomic.Int32
				if err := db.Db.Callback().Query().After("gorm:query").Register("preload-credential-race", func(query *gorm.DB) {
					if query.Statement.Table == "accounts" {
						lookups.Add(1)
						p.CancelAccount(playback.PreloadAccount{Provider: "115", AccountID: account.ID, UserID: account.UserId})
					}
				}); err != nil {
					t.Fatal(err)
				}
				raw := "/115/newurl?pickcode=lookup-pick"
				if !legacy {
					raw += "&userid=lookup-user"
				}
				identity, run, ok := NewPlaybackPreload(PlaybackPreloadSource{URL: raw, UA: "fixture-player"})
				cacheKey := v115URLCacheKey("lookup-pick", 0, configsettings.GetPlaybackSettingsSnapshot().LocalProxy, "fixture-player")
				db.Cache.Set(cacheKey, []byte("existing-url"), 60)
				results := make(chan playback.PreloadResult, 1)
				if !ok || !p.Submit(playback.PreloadCandidate{Key: t.Name(), Scope: t.Name(), Source: identity, Kind: playback.PreloadNext, Run: func(ctx context.Context, task *playback.PreloadTask) playback.PreloadResult {
					result := run(ctx, task)
					results <- result
					return result
				}}) {
					t.Fatal("候选未接纳")
				}
				synctest.Wait()
				if result := <-results; lookups.Load() != 1 || result.Outcome != playback.PreloadSkipped || string(db.Cache.Get(cacheKey)) != "existing-url" {
					t.Fatal("查询期间授权变更后仍发布")
				}
			})
		})
	}
}
