package playback

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coocood/freecache"
	"gorm.io/gorm"

	cloudtypes "qmediasync/internal/cloudkit/types"
	configruntime "qmediasync/internal/config/runtime"
	"qmediasync/internal/db"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func TestDirectLinkServiceSingleflightDedupAndLeaderCancel(t *testing.T) {
	now := time.Unix(1800000000, 0)
	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})

	svc := NewDirectLinkService(DirectLinkOptions{
		DisableSharedCache: true,
		Now:                func() time.Time { return now },
		Settings:           func() DirectLinkSettings { return DirectLinkSettings{} },
		AccountLoader: func(_ context.Context, req DirectLinkRequest) (*models.Account, error) {
			return &models.Account{BaseModel: models.BaseModel{ID: 7}, SourceType: req.SourceType, UserId: "u7"}, nil
		},
		Resolve115: func(ctx context.Context, _ *models.Account, pickCode, ua string) (string, error) {
			n := calls.Add(1)
			if n == 1 {
				close(entered)
				<-release
			}
			return fmt.Sprintf("https://cdn.115cdn.net/%s.mkv?t=%d&n=%d", pickCode, now.Add(time.Hour).Unix(), n), nil
		},
	})

	const concurrency = 16
	results := make([]ResolvedLink, concurrency)
	errs := make([]error, concurrency)
	var wg sync.WaitGroup
	for i := range concurrency {
		wg.Go(func() {
			results[i], errs[i] = svc.Resolve(t.Context(), DirectLinkRequest{
				SourceType:  models.SourceType115,
				AccountID:   7,
				FileKey:     "pick-sf",
				UserAgent:   "Player/1.0",
				ForceDirect: true,
			})
		})
	}
	<-entered
	close(release)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("并发相同直链请求未合并：上游调用次数=%d，期望 1", calls.Load())
	}
	wantURL := fmt.Sprintf("https://cdn.115cdn.net/pick-sf.mkv?t=%d&n=1", now.Add(time.Hour).Unix())
	for i := range concurrency {
		if errs[i] != nil || results[i].URL != wantURL || results[i].UserAgent != "Player/1.0" {
			t.Fatalf("第 %d 个并发调用结果异常：link=%+v err=%v", i, results[i], errs[i])
		}
	}

	// 再次查询命中缓存且不触发上游请求。
	cached, err := svc.Resolve(t.Context(), DirectLinkRequest{
		SourceType:  models.SourceType115,
		AccountID:   7,
		FileKey:     "pick-sf",
		UserAgent:   "Player/1.0",
		ForceDirect: true,
	})
	if err != nil || !cached.FromCache || cached.URL != wantURL || calls.Load() != 1 {
		t.Fatalf("缓存命中异常：link=%+v err=%v calls=%d", cached, err, calls.Load())
	}
}

func TestDirectLinkServiceLeaderCancelAllowsFollowerRetry(t *testing.T) {
	now := time.Unix(1800000000, 0)
	var calls atomic.Int32
	firstStarted := make(chan struct{})

	svc := NewDirectLinkService(DirectLinkOptions{
		DisableSharedCache: true,
		Now:                func() time.Time { return now },
		Settings:           func() DirectLinkSettings { return DirectLinkSettings{} },
		AccountLoader: func(_ context.Context, req DirectLinkRequest) (*models.Account, error) {
			return &models.Account{BaseModel: models.BaseModel{ID: 8}, SourceType: req.SourceType, UserId: "u8"}, nil
		},
		Resolve115: func(ctx context.Context, _ *models.Account, pickCode, _ string) (string, error) {
			n := calls.Add(1)
			if n == 1 {
				close(firstStarted)
				<-ctx.Done()
				return "", ctx.Err()
			}
			return fmt.Sprintf("https://cdn.115cdn.net/%s.mkv?t=%d", pickCode, now.Add(time.Hour).Unix()), nil
		},
	})

	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	leaderErrCh := make(chan error, 1)
	go func() {
		_, err := svc.Resolve(leaderCtx, DirectLinkRequest{
			SourceType: models.SourceType115, AccountID: 8, FileKey: "pick-cancel", UserAgent: "Player/1.0", ForceDirect: true,
		})
		leaderErrCh <- err
	}()
	<-firstStarted

	followerDone := make(chan ResolvedLink, 1)
	followerErrCh := make(chan error, 1)
	go func() {
		link, err := svc.Resolve(t.Context(), DirectLinkRequest{
			SourceType: models.SourceType115, AccountID: 8, FileKey: "pick-cancel", UserAgent: "Player/1.0", ForceDirect: true,
		})
		followerErrCh <- err
		followerDone <- link
	}()

	time.Sleep(30 * time.Millisecond)
	cancelLeader()

	if err := <-leaderErrCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("取消的 leader 应返回 context.Canceled，实际=%v", err)
	}
	if err := <-followerErrCh; err != nil {
		t.Fatalf("存活的 follower 不应被 leader 取消拖死：%v", err)
	}
	link := <-followerDone
	if link.URL == "" || calls.Load() != 2 {
		t.Fatalf("follower 重试结果异常：link=%+v calls=%d", link, calls.Load())
	}
}

func TestDirectLinkServiceAllSourcesAndMismatchGuard(t *testing.T) {
	now := time.Unix(1800000000, 0)
	var logBuf bytes.Buffer
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	accounts := map[uint]*models.Account{
		1: {BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceType115, UserId: "u115"},
		2: {BaseModel: models.BaseModel{ID: 2}, SourceType: models.SourceTypeBaiduPan, UserId: "ubd", Token: "bd-secret-token-xyz", TokenExpiriesTime: now.Add(2 * time.Hour).UTC().UnixMilli()},
		3: {BaseModel: models.BaseModel{ID: 3}, SourceType: models.SourceTypeOpenList, UserId: "uol"},
	}

	svc := NewDirectLinkService(DirectLinkOptions{
		DisableSharedCache: true,
		Now:                func() time.Time { return now },
		Settings: func() DirectLinkSettings {
			return DirectLinkSettings{LocalProxy: 1}
		},
		AccountLoader: func(_ context.Context, req DirectLinkRequest) (*models.Account, error) {
			acc, ok := accounts[req.AccountID]
			if !ok {
				return nil, ErrDirectLinkAccountNotFound
			}
			return acc, nil
		},
		Resolve115: func(_ context.Context, _ *models.Account, pickCode, ua string) (string, error) {
			return fmt.Sprintf("https://cdn.115cdn.net/%s.mkv?t=%d&ua=%s", pickCode, now.Add(time.Hour).Unix(), url.QueryEscape(ua)), nil
		},
		ResolveBaiduPan: func(_ context.Context, _ *models.Account, fsID string) (string, error) {
			return "https://d.pcs.baidu.com/file/" + fsID + "?fid=123", nil
		},
		ResolveOpenList: func(_ context.Context, _ *models.Account, remotePath string) (string, error) {
			return "https://openlist.example/d" + remotePath, nil
		},
	})

	// 1. Local passthrough
	localLink, err := svc.Resolve(t.Context(), DirectLinkRequest{SourceType: models.SourceTypeLocal, FileKey: "/media/movie.mkv"})
	if err != nil || localLink.URL != "/media/movie.mkv" || localLink.SourceType != models.SourceTypeLocal {
		t.Fatalf("本地直通解析失败：link=%+v err=%v", localLink, err)
	}

	// 2. 115 proxy mode uses DEFAULTUA and marks NeedsProxy=true
	link115Proxy, err := svc.Resolve(t.Context(), DirectLinkRequest{
		SourceType: models.SourceType115, AccountID: 1, FileKey: "pick1", UserAgent: "Player/1.0", ForceDirect: false,
	})
	if err != nil || !link115Proxy.NeedsProxy || link115Proxy.Mode != ModeProxy || link115Proxy.UserAgent != cloudtypes.DefaultUserAgent {
		t.Fatalf("115 代理模式结果异常：link=%+v err=%v", link115Proxy, err)
	}

	// 3. 115 force direct uses caller UA and marks NeedsProxy=false
	link115Direct, err := svc.Resolve(t.Context(), DirectLinkRequest{
		SourceType: models.SourceType115, AccountID: 1, FileKey: "pick1", UserAgent: "Player/1.0", ForceDirect: true,
	})
	if err != nil || link115Direct.NeedsProxy || link115Direct.Mode != ModeDirect || link115Direct.UserAgent != "Player/1.0" {
		t.Fatalf("115 强制直链结果异常：link=%+v err=%v", link115Direct, err)
	}

	// 4. BaiduPan appends access_token, marks NeedsProxy=true, uses pan.baidu.com UA, and never logs secret token
	linkBD, err := svc.Resolve(t.Context(), DirectLinkRequest{
		SourceType: models.SourceTypeBaiduPan, AccountID: 2, FileKey: "998877", UserAgent: "VLC/3.0",
	})
	if err != nil || !linkBD.NeedsProxy || linkBD.UserAgent != baiduPanPlaybackUA ||
		!strings.Contains(linkBD.URL, "access_token=bd-secret-token-xyz") {
		t.Fatalf("百度网盘解析异常：link=%+v err=%v", linkBD, err)
	}
	if strings.Contains(logBuf.String(), "bd-secret-token-xyz") {
		t.Fatalf("百度网盘日志泄露了 access_token：%s", logBuf.String())
	}

	// 5. OpenList direct link
	linkOL, err := svc.Resolve(t.Context(), DirectLinkRequest{
		SourceType: models.SourceTypeOpenList, AccountID: 3, FileKey: "/movies/a.mkv",
	})
	if err != nil || linkOL.NeedsProxy || linkOL.URL != "https://openlist.example/d/movies/a.mkv" {
		t.Fatalf("OpenList 解析异常：link=%+v err=%v", linkOL, err)
	}

	// 6. Account source type mismatch guard
	if _, err := svc.Resolve(t.Context(), DirectLinkRequest{
		SourceType: models.SourceType115, AccountID: 2, FileKey: "pick1",
	}); !errors.Is(err, ErrDirectLinkAccountSourceMismatch) {
		t.Fatalf("账号来源不匹配应被拒绝，实际 err=%v", err)
	}
}

func TestDirectLinkServiceValidityCheckAndEviction(t *testing.T) {
	now := time.Unix(1800000000, 0)
	var resolveCalls, headCalls atomic.Int32
	headOK := atomic.Bool{}
	headOK.Store(true)

	svc := NewDirectLinkService(DirectLinkOptions{
		DisableSharedCache:  true,
		ValidityGraceWindow: 5 * time.Second,
		Now:                 func() time.Time { return now },
		Settings: func() DirectLinkSettings {
			return DirectLinkSettings{
				URLValidityCheckEnabled: true,
				URLValidityCheckTimeout: 2 * time.Second,
			}
		},
		AccountLoader: func(_ context.Context, _ DirectLinkRequest) (*models.Account, error) {
			return &models.Account{BaseModel: models.BaseModel{ID: 11}, SourceType: models.SourceType115, UserId: "u11"}, nil
		},
		Resolve115: func(_ context.Context, _ *models.Account, pickCode, _ string) (string, error) {
			n := resolveCalls.Add(1)
			return fmt.Sprintf("https://cdn.115cdn.net/%s.mkv?t=%d&ver=%d", pickCode, now.Add(time.Hour).Unix(), n), nil
		},
		CheckURLValidity: func(_ context.Context, _ string, _ string, _ time.Duration) bool {
			headCalls.Add(1)
			return headOK.Load()
		},
	})

	req := DirectLinkRequest{SourceType: models.SourceType115, AccountID: 11, FileKey: "pick-v", UserAgent: "Player/1", ForceDirect: true}
	first, err := svc.Resolve(t.Context(), req)
	if err != nil || first.FromCache || resolveCalls.Load() != 1 {
		t.Fatalf("首次解析失败：link=%+v err=%v", first, err)
	}

	// 首次缓存命中执行 HEAD 校验并写入 5 秒宽限期。
	second, err := svc.Resolve(t.Context(), req)
	if err != nil || !second.FromCache || second.URL != first.URL || headCalls.Load() != 1 {
		t.Fatalf("HEAD 校验命中失败：link=%+v err=%v head=%d", second, err, headCalls.Load())
	}

	// 宽限期内不再重复 HEAD。
	now = now.Add(2 * time.Second)
	third, err := svc.Resolve(t.Context(), req)
	if err != nil || !third.FromCache || headCalls.Load() != 1 {
		t.Fatalf("宽限期内不应重复 HEAD：link=%+v err=%v head=%d", third, err, headCalls.Load())
	}

	// 宽限期过期且 HEAD 返回失效 -> 淘汰缓存并重新取链。
	now = now.Add(5 * time.Second)
	headOK.Store(false)
	refreshed, err := svc.Resolve(t.Context(), req)
	if err != nil || refreshed.FromCache || refreshed.URL == first.URL || resolveCalls.Load() != 2 || headCalls.Load() != 2 {
		t.Fatalf("HEAD 失效后未重新取链：link=%+v err=%v resolve=%d head=%d", refreshed, err, resolveCalls.Load(), headCalls.Load())
	}
}

func TestDirectLinkServiceInvalidateAccountFencesInFlight(t *testing.T) {
	now := time.Unix(1800000000, 0)
	var calls, acc21Calls atomic.Int32
	inFlight := make(chan struct{})
	release := make(chan struct{})

	svc := NewDirectLinkService(DirectLinkOptions{
		DisableSharedCache: true,
		Now:                func() time.Time { return now },
		Settings:           func() DirectLinkSettings { return DirectLinkSettings{} },
		AccountLoader: func(_ context.Context, req DirectLinkRequest) (*models.Account, error) {
			return &models.Account{BaseModel: models.BaseModel{ID: req.AccountID}, SourceType: req.SourceType, UserId: fmt.Sprintf("u%d", req.AccountID)}, nil
		},
		Resolve115: func(_ context.Context, acc *models.Account, pickCode, _ string) (string, error) {
			n := calls.Add(1)
			if acc.ID == 21 && acc21Calls.Add(1) == 1 {
				close(inFlight)
				<-release
			}
			return fmt.Sprintf("https://cdn.115cdn.net/%d-%s.mkv?t=%d&n=%d", acc.ID, pickCode, now.Add(time.Hour).Unix(), n), nil
		},
	})

	// 账号 22 先写入缓存，确认失效账号 21 时不受连坐。
	acc22Req := DirectLinkRequest{SourceType: models.SourceType115, AccountID: 22, FileKey: "keep", UserAgent: "UA", ForceDirect: true}
	if _, err := svc.Resolve(t.Context(), acc22Req); err != nil {
		t.Fatal(err)
	}

	// 启动账号 21 的在途请求并在其完成前触发 InvalidateAccount(21)。
	acc21Req := DirectLinkRequest{SourceType: models.SourceType115, AccountID: 21, FileKey: "stale", UserAgent: "UA", ForceDirect: true}
	done := make(chan error, 1)
	go func() {
		_, err := svc.Resolve(t.Context(), acc21Req)
		done <- err
	}()
	<-inFlight
	svc.InvalidateAccount(21)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// 旧在途结果不得污染缓存：再次请求账号 21 必须重新回源。
	fresh, err := svc.Resolve(t.Context(), acc21Req)
	if err != nil || fresh.FromCache || calls.Load() != 3 {
		t.Fatalf("账号失效前的在途请求污染了缓存：link=%+v err=%v calls=%d", fresh, err, calls.Load())
	}
	// 账号 22 缓存保持命中。
	kept, err := svc.Resolve(t.Context(), acc22Req)
	if err != nil || !kept.FromCache || calls.Load() != 3 {
		t.Fatalf("无关账号缓存被误清除：link=%+v err=%v calls=%d", kept, err, calls.Load())
	}
}

func TestDirectLinkServiceMultiPlaybackUsesCopyAndProtectsFirstSlot(t *testing.T) {
	now := time.Unix(1800000000, 0)
	mgr := NewManager()
	t.Cleanup(func() { _ = mgr.Shutdown(context.Background()) })

	var copyCalls atomic.Int32
	svc := NewDirectLinkService(DirectLinkOptions{
		DisableSharedCache: true,
		Manager:            mgr,
		Now:                func() time.Time { return now },
		Settings:           func() DirectLinkSettings { return DirectLinkSettings{MultiPlaybackEnabled: true} },
		AccountLoader: func(_ context.Context, _ DirectLinkRequest) (*models.Account, error) {
			return &models.Account{BaseModel: models.BaseModel{ID: 31}, SourceType: models.SourceType115, UserId: "u31"}, nil
		},
		Resolve115: func(_ context.Context, _ *models.Account, pickCode, _ string) (string, error) {
			return fmt.Sprintf("https://cdn.115cdn.net/orig-%s.mkv?t=%d", pickCode, now.Add(time.Hour).Unix()), nil
		},
		Copy115: func(_ context.Context, _ *models.Account, pickCode, _ string) (string, error) {
			copyCalls.Add(1)
			return fmt.Sprintf("https://cdn.115cdn.net/copy-%s.mkv?t=%d", pickCode, now.Add(time.Hour).Unix()), nil
		},
	})

	first, err := svc.Resolve(t.Context(), DirectLinkRequest{
		SourceType: models.SourceType115, AccountID: 31, FileKey: "same-pick", UserAgent: "Device-A", ForceDirect: true,
	})
	if err != nil || !strings.Contains(first.URL, "orig-same-pick") || copyCalls.Load() != 0 {
		t.Fatalf("首个设备应使用原文件直链：link=%+v err=%v copy=%d", first, err, copyCalls.Load())
	}

	second, err := svc.Resolve(t.Context(), DirectLinkRequest{
		SourceType: models.SourceType115, AccountID: 31, FileKey: "same-pick", UserAgent: "Device-B", ForceDirect: true,
	})
	if err != nil || !strings.Contains(second.URL, "copy-same-pick") || copyCalls.Load() != 1 {
		t.Fatalf("第二个设备应使用多端副本直链：link=%+v err=%v copy=%d", second, err, copyCalls.Load())
	}
}

func TestParseInternalDirectLinkURLAndConfiguredOrigin(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		prefixes []string
		wantOK   bool
		wantType models.SourceType
		wantKey  string
		wantAcc  uint
		wantFD   bool
	}{
		{"115 newurl", "http://qms:12333/115/newurl?pickcode=abc&userid=u1&force=1", nil, true, models.SourceType115, "abc", 0, true},
		{"115 filename with prefix", "https://qms.example/sub/115/url/movie.mkv?pickcode=xyz&userid=u2", []string{"/sub"}, true, models.SourceType115, "xyz", 0, false},
		{"baidupan", "http://qms:12333/baidupan/url/movie.mkv?pickcode=123456&userid=bd1", nil, true, models.SourceTypeBaiduPan, "123456", 0, false},
		{"openlist", "http://qms:12333/openlist/url?account_id=5&path=%2Fmovies%2Fa.mkv", nil, true, models.SourceTypeOpenList, "/movies/a.mkv", 5, false},
		{"path traversal rejected", "http://qms:12333/115/url/../api/settings?pickcode=abc", nil, false, "", "", 0, false},
		{"duplicate query rejected", "http://qms:12333/115/newurl?pickcode=a&pickcode=b", nil, false, "", "", 0, false},
		{"third-party URL", "https://external.example/resolve?pickcode=abc", nil, false, "", "", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, ok := ParseInternalDirectLinkURLWithPrefixes(tt.raw, tt.prefixes)
			if ok != tt.wantOK {
				t.Fatalf("ok=%v want=%v req=%+v", ok, tt.wantOK, req)
			}
			if ok && (req.SourceType != tt.wantType || req.FileKey != tt.wantKey || req.AccountID != tt.wantAcc || req.ForceDirect != tt.wantFD) {
				t.Fatalf("parsed=%+v", req)
			}
		})
	}

	t.Cleanup(configruntime.Reset)
	snap := configruntime.DefaultAppSettingsSnapshot()
	snap.StrmDefaults.StrmBaseURL = "https://qms.local:8443/media"
	configruntime.Publish(snap)

	u, _ := url.Parse("https://QMS.LOCAL:8443/media/115/newurl?pickcode=abc")
	prefixes, ok := ConfiguredQMSOriginPrefixes(u)
	if !ok || len(prefixes) != 1 || prefixes[0] != "/media" {
		t.Fatalf("ConfiguredQMSOriginPrefixes = (%v, %v)，期望 ([/media], true)", prefixes, ok)
	}
	other, _ := url.Parse("https://other.local:8443/media/115/newurl?pickcode=abc")
	if IsConfiguredQMSOrigin(other) {
		t.Fatal("其他域名不应匹配已配置 QMS origin")
	}
}

func TestAccountChangedHookInvalidatesPreloadAndDirectLinkCache(t *testing.T) {
	oldDB := db.Db
	oldLogger := helpers.AppLogger
	oldPreloader := DefaultPreloader
	oldDirect := DefaultDirectLinkService
	t.Cleanup(func() {
		models.SetOnAccountChangedHook(nil)
		db.Db = oldDB
		helpers.AppLogger = oldLogger
		DefaultPreloader = oldPreloader
		DefaultDirectLinkService = oldDirect
	})

	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	db.Db = testDB
	if err := db.Db.AutoMigrate(&models.Account{}); err != nil {
		t.Fatal(err)
	}
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&bytes.Buffer{}, "", 0)}

	account := &models.Account{SourceType: models.SourceType115, AppId: "app", UserId: "u-hook", Token: "old-tok", RefreshToken: "old-ref"}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}

	preloader := NewPreloader()
	preloader.Apply(true, 1)
	preloader.Start(t.Context())
	t.Cleanup(preloader.Stop)
	DefaultPreloader = preloader

	now := time.Now()
	var resolveCalls atomic.Int32
	svc := NewDirectLinkService(DirectLinkOptions{
		DisableSharedCache: true,
		Preloader:          preloader,
		Settings:           func() DirectLinkSettings { return DirectLinkSettings{} },
		Resolve115: func(_ context.Context, _ *models.Account, pickCode, _ string) (string, error) {
			n := resolveCalls.Add(1)
			return fmt.Sprintf("https://cdn.115cdn.net/%s.mkv?t=%d&n=%d", pickCode, now.Add(time.Hour).Unix(), n), nil
		},
	})
	DefaultDirectLinkService = svc
	models.SetOnAccountChangedHook(InvalidateAccountCache)

	// 1. 先缓存一条直链
	req := DirectLinkRequest{SourceType: models.SourceType115, AccountID: account.ID, FileKey: "pick-hook", UserAgent: "UA", ForceDirect: true}
	if _, err := svc.Resolve(t.Context(), req); err != nil {
		t.Fatal(err)
	}

	// 2. 启动一个关联该账号的在途预加载作业
	started := make(chan *PreloadTask, 1)
	finish := make(chan struct{})
	published := make(chan bool, 1)
	if !preloader.Submit(PreloadCandidate{
		Key: "hook-job", Scope: "scope-hook", Kind: PreloadNext,
		Account: PreloadAccount{Provider: string(models.SourceType115), AccountID: account.ID, UserID: account.UserId},
		Run: func(ctx context.Context, task *PreloadTask) PreloadResult {
			if !task.BeginSignature(PreloadAccount{Provider: string(models.SourceType115), AccountID: account.ID, UserID: account.UserId}, "hook-job") {
				return PreloadResult{Outcome: PreloadSkipped}
			}
			started <- task
			select {
			case <-finish:
			case <-ctx.Done():
			}
			published <- task.Publish(func() bool { return true })
			return PreloadResult{Outcome: PreloadSkipped}
		},
	}) {
		t.Fatal("预加载任务未接纳")
	}
	task := <-started

	// 3. 通过 models 更新账号 Token：通过钩子自动同时取消预加载与清理直链缓存！
	if !account.UpdateToken("new-tok", "new-ref", 3600) {
		t.Fatal("UpdateToken 失败")
	}
	close(finish)
	if task.Valid() || <-published {
		t.Fatal("账号变更后旧预加载任务未被取消")
	}
	fresh, err := svc.Resolve(t.Context(), req)
	if err != nil || fresh.FromCache || resolveCalls.Load() != 2 {
		t.Fatalf("账号变更后直链缓存未失效：link=%+v err=%v calls=%d", fresh, err, resolveCalls.Load())
	}
}

func TestProxyTicketStoreIssueResolveAndEvict(t *testing.T) {
	now := time.Unix(1800000000, 0)
	store := NewProxyTicketStore(2)
	store.now = func() time.Time { return now }

	t1, err := store.Issue("https://d.pcs.baidu.com/1?access_token=a", true, 10*time.Second)
	if err != nil || len(t1) != 64 {
		t.Fatalf("签发票据 1 失败：ticket=%q err=%v", t1, err)
	}
	t2, err := store.Issue("https://d.pcs.baidu.com/2?access_token=b", true, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// 容量已满 2，再签发第 3 条应淘汰最早过期的 t1。
	t3, err := store.Issue("https://d.pcs.baidu.com/3?access_token=c", false, 60*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Resolve(t1); ok {
		t.Fatal("最早过期的票据未被淘汰")
	}
	if entry, ok := store.Resolve(t2); !ok || !entry.BaiduPan {
		t.Fatalf("票据 2 应有效：%+v %v", entry, ok)
	}
	if entry, ok := store.Resolve(t3); !ok || entry.BaiduPan {
		t.Fatalf("票据 3 应有效：%+v %v", entry, ok)
	}
	now = now.Add(31 * time.Second)
	if _, ok := store.Resolve(t2); ok {
		t.Fatal("已过期票据 2 仍返回有效")
	}
}

func TestDirectLinkServiceCheckURLValidityHTTPServer(t *testing.T) {
	var seenMethod, seenUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMethod = r.Method
		seenUA = r.UserAgent()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := NewDirectLinkService(DirectLinkOptions{DisableSharedCache: true})
	if !svc.CheckURLValidity(t.Context(), srv.URL+"/movie.mkv", "CheckUA/1.0", time.Second) {
		t.Fatal("有效 HEAD 响应应校验通过")
	}
	if seenMethod != http.MethodHead || seenUA != "CheckUA/1.0" {
		t.Fatalf("HEAD 请求不符合预期：method=%q ua=%q", seenMethod, seenUA)
	}
}

func TestDirectLinkServiceLeaderPanicDoesNotDeadlockFollowersOrSubsequent(t *testing.T) {
	now := time.Unix(1800000000, 0)
	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})

	svc := NewDirectLinkService(DirectLinkOptions{
		DisableSharedCache: true,
		Now:                func() time.Time { return now },
		Settings:           func() DirectLinkSettings { return DirectLinkSettings{} },
		AccountLoader: func(_ context.Context, req DirectLinkRequest) (*models.Account, error) {
			return &models.Account{BaseModel: models.BaseModel{ID: 41}, SourceType: req.SourceType, UserId: "u41"}, nil
		},
		Resolve115: func(_ context.Context, _ *models.Account, pickCode, _ string) (string, error) {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
				panic("simulated resolver panic")
			}
			return fmt.Sprintf("https://cdn.115cdn.net/%s.mkv?t=%d", pickCode, now.Add(time.Hour).Unix()), nil
		},
	})

	req := DirectLinkRequest{
		SourceType:  models.SourceType115,
		AccountID:   41,
		FileKey:     "pick-panic",
		UserAgent:   "Player/1.0",
		ForceDirect: true,
	}

	leaderPanicked := make(chan any, 1)
	go func() {
		defer func() { leaderPanicked <- recover() }()
		_, _ = svc.Resolve(t.Context(), req)
	}()
	<-entered

	const followers = 6
	followerErrs := make(chan error, followers)
	var wg sync.WaitGroup
	for range followers {
		wg.Go(func() {
			_, err := svc.Resolve(t.Context(), req)
			followerErrs <- err
		})
	}
	// 等待 followers 挂入同一 singleflight。
	time.Sleep(25 * time.Millisecond)
	close(release)

	select {
	case recovered := <-leaderPanicked:
		if recovered == nil {
			t.Fatal("期望 leader 传播 panic，实际未 panic")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader 未退出")
	}

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("并发 follower 在 leader panic 后发生死锁")
	}
	close(followerErrs)
	for err := range followerErrs {
		if err == nil {
			continue // 若晚于 cleanup 进入则直接执行第 2 次解析成功
		}
		if !strings.Contains(err.Error(), "直链解析内部异常") {
			t.Fatalf("follower 返回非预期错误：%v", err)
		}
	}

	// 后续调用不得被残留的 inFlight 死锁，必须正常成功。
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	link, err := svc.Resolve(ctx, req)
	if err != nil || link.URL == "" {
		t.Fatalf("leader panic 后的后续请求失败或阻塞：link=%+v err=%v", link, err)
	}
}

func TestDirectLinkServiceLeaderDeadlineExceededAllowsFollowerRetry(t *testing.T) {
	now := time.Unix(1800000000, 0)
	var calls atomic.Int32
	firstStarted := make(chan struct{})

	svc := NewDirectLinkService(DirectLinkOptions{
		DisableSharedCache: true,
		Now:                func() time.Time { return now },
		Settings:           func() DirectLinkSettings { return DirectLinkSettings{} },
		AccountLoader: func(_ context.Context, req DirectLinkRequest) (*models.Account, error) {
			return &models.Account{BaseModel: models.BaseModel{ID: 42}, SourceType: req.SourceType, UserId: "u42"}, nil
		},
		Resolve115: func(ctx context.Context, _ *models.Account, pickCode, _ string) (string, error) {
			if calls.Add(1) == 1 {
				close(firstStarted)
				<-ctx.Done()
				return "", ctx.Err()
			}
			return fmt.Sprintf("https://cdn.115cdn.net/%s.mkv?t=%d", pickCode, now.Add(time.Hour).Unix()), nil
		},
	})

	req := DirectLinkRequest{
		SourceType:  models.SourceType115,
		AccountID:   42,
		FileKey:     "pick-deadline",
		UserAgent:   "Player/1.0",
		ForceDirect: true,
	}

	leaderCtx, cancelLeader := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancelLeader()
	leaderErrCh := make(chan error, 1)
	go func() {
		_, err := svc.Resolve(leaderCtx, req)
		leaderErrCh <- err
	}()
	<-firstStarted

	followerCtx, cancelFollower := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancelFollower()
	followerLink, followerErr := svc.Resolve(followerCtx, req)
	if err := <-leaderErrCh; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("超时的 leader 应返回 context.DeadlineExceeded，实际=%v", err)
	}
	if followerErr != nil || followerLink.URL == "" || calls.Load() != 2 {
		t.Fatalf("长超时 follower 应在 leader 超时后重试成功：link=%+v err=%v calls=%d", followerLink, followerErr, calls.Load())
	}
}

func TestDirectLinkServiceAtomicGenerationFenceSharedCacheAndBaiduTokenRotation(t *testing.T) {
	prevCache, prevSize := db.Cache.SwapInstance(freecache.NewCache(1<<20), 1<<20)
	t.Cleanup(func() { db.Cache.SwapInstance(prevCache, prevSize) })

	now := time.Unix(1800000000, 0)

	// 1. 并发 InvalidateAccount 期间，Resolve 与 warmPreload 均不得把旧代直链写入 db.Cache，HEAD 校验也不得写入 validity 宽限表。
	t.Run("resolve_and_warm_preload_fenced_against_db_cache", func(t *testing.T) {
		resolveEntered := make(chan struct{})
		resolveRelease := make(chan struct{})
		preloadEntered := make(chan struct{})
		preloadRelease := make(chan struct{})
		headEntered := make(chan struct{})
		headRelease := make(chan struct{})

		preloader := NewPreloader()
		preloader.Apply(true, 1)
		preloader.Start(t.Context())
		defer preloader.Stop()

		var resolveCount atomic.Int32
		svc := NewDirectLinkService(DirectLinkOptions{
			Preloader: preloader,
			Now:       func() time.Time { return now },
			Settings: func() DirectLinkSettings {
				return DirectLinkSettings{URLValidityCheckEnabled: true, URLValidityCheckTimeout: time.Second}
			},
			AccountLoader: func(_ context.Context, req DirectLinkRequest) (*models.Account, error) {
				return &models.Account{
					BaseModel:         models.BaseModel{ID: 51},
					SourceType:        req.SourceType,
					UserId:            "u51",
					Token:             "tok-51",
					TokenExpiriesTime: now.Add(2 * time.Hour).UTC().UnixMilli(),
				}, nil
			},
			Resolve115: func(_ context.Context, _ *models.Account, pickCode, _ string) (string, error) {
				if pickCode == "pick-preload-fence" {
					close(preloadEntered)
					<-preloadRelease
					return fmt.Sprintf("https://cdn.115cdn.net/%s.mkv?t=%d", pickCode, now.Add(time.Hour).Unix()), nil
				}
				if resolveCount.Add(1) == 1 {
					close(resolveEntered)
					<-resolveRelease
				}
				return fmt.Sprintf("https://cdn.115cdn.net/%s.mkv?t=%d", pickCode, now.Add(time.Hour).Unix()), nil
			},
			CheckURLValidity: func(_ context.Context, _ string, _ string, _ time.Duration) bool {
				close(headEntered)
				<-headRelease
				return true
			},
		})

		// 1a. Resolve 期间并发 InvalidateAccount -> db.Cache 和内存缓存均为空。
		req := DirectLinkRequest{SourceType: models.SourceType115, AccountID: 51, FileKey: "pick-resolve-fence", UserAgent: "UA", ForceDirect: true}
		sharedKey := shared115CacheKey("pick-resolve-fence", ModeDirect, "UA")
		done := make(chan error, 1)
		go func() {
			_, err := svc.Resolve(t.Context(), req)
			done <- err
		}()
		<-resolveEntered
		svc.InvalidateAccount(51)
		close(resolveRelease)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if got := string(db.Cache.Get(sharedKey)); got != "" {
			t.Fatalf("InvalidateAccount 后的在途 Resolve 污染了 db.Cache：%q", got)
		}

		// 1b. warmPreload 期间并发 InvalidateAccount -> 不得写入 db.Cache 或内存缓存。
		preloadURL := "/115/newurl?pickcode=pick-preload-fence&userid=u51&force=1"
		preloadSharedKey := shared115CacheKey("pick-preload-fence", ModeDirect, "UA")
		identity, run, ok := svc.NewPreload(preloadURL, "UA", true)
		if !ok {
			t.Fatal("NewPreload 构造失败")
		}
		preloadResultCh := make(chan PreloadResult, 1)
		if !preloader.Submit(PreloadCandidate{
			Key: "fence-preload", Scope: "scope-fence", Source: identity, Kind: PreloadNext,
			Account: PreloadAccount{Provider: string(models.SourceType115), AccountID: 51, UserID: "u51"},
			Run: func(ctx context.Context, task *PreloadTask) PreloadResult {
				res := run(ctx, task)
				preloadResultCh <- res
				return res
			},
		}) {
			t.Fatal("Submit 失败")
		}
		<-preloadEntered
		svc.InvalidateAccount(51)
		close(preloadRelease)
		res := <-preloadResultCh
		if res.Outcome == PreloadPublished || len(db.Cache.Get(preloadSharedKey)) != 0 {
			t.Fatalf("InvalidateAccount 后 warmPreload 仍发布了缓存：res=%+v db=%q", res, string(db.Cache.Get(preloadSharedKey)))
		}

		// 1c. HEAD 校验期间并发 InvalidateAccount -> markValidatedIfCurrent 必须拒绝写入宽限表。
		headKey := shared115CacheKey("pick-head-fence", ModeDirect, "UA")
		headURL := fmt.Sprintf("https://cdn.115cdn.net/pick-head-fence.mkv?t=%d", now.Add(time.Hour).Unix())
		_ = db.Cache.Set(headKey, []byte(headURL), 3600)
		headDone := make(chan error, 1)
		go func() {
			_, err := svc.Resolve(t.Context(), DirectLinkRequest{
				SourceType: models.SourceType115, AccountID: 51, FileKey: "pick-head-fence", UserAgent: "UA", ForceDirect: true,
			})
			headDone <- err
		}()
		<-headEntered
		svc.InvalidateAccount(51)
		close(headRelease)
		if err := <-headDone; err != nil {
			t.Fatal(err)
		}
		memKey := fmt.Sprintf("%s|%d|%s|%s:%s", models.SourceType115, 51, "pick-head-fence", ModeDirect, "UA")
		if svc.isRecentlyValidated(memKey, headURL, now) {
			t.Fatal("InvalidateAccount 期间完成的 HEAD 校验不应写入宽限表")
		}
	})

	// 2. 百度网盘 Token 轮换后，db.Cache 中的旧 access_token 条目绝不能回升命中。
	t.Run("baidupan_token_rotation_rejects_stale_db_cache", func(t *testing.T) {
		currentToken := "baidu-token-v1"
		var bdCalls atomic.Int32
		svc := NewDirectLinkService(DirectLinkOptions{
			Now:      func() time.Time { return now },
			Settings: func() DirectLinkSettings { return DirectLinkSettings{} },
			AccountLoader: func(_ context.Context, _ DirectLinkRequest) (*models.Account, error) {
				return &models.Account{
					BaseModel:         models.BaseModel{ID: 52},
					SourceType:        models.SourceTypeBaiduPan,
					UserId:            "ubd52",
					Token:             currentToken,
					TokenExpiriesTime: now.Add(4 * time.Hour).UTC().UnixMilli(),
				}, nil
			},
			ResolveBaiduPan: func(_ context.Context, _ *models.Account, fsID string) (string, error) {
				n := bdCalls.Add(1)
				return fmt.Sprintf("https://d.pcs.baidu.com/file/%s?ver=%d", fsID, n), nil
			},
		})

		sharedKey := sharedBaiduCacheKey("fs-rotate", "Player/1.0")
		_ = db.Cache.Set(sharedKey, []byte("https://d.pcs.baidu.com/file/fs-rotate?ver=0&access_token=baidu-token-revoked"), 3600)

		link, err := svc.Resolve(t.Context(), DirectLinkRequest{
			SourceType: models.SourceTypeBaiduPan, AccountID: 52, FileKey: "fs-rotate", UserAgent: "Player/1.0",
		})
		if err != nil || link.FromCache || bdCalls.Load() != 1 || !strings.Contains(link.URL, "access_token=baidu-token-v1") {
			t.Fatalf("旧 access_token 的 db.Cache 条目应视为未命中并重取：link=%+v err=%v calls=%d", link, err, bdCalls.Load())
		}

		// 模拟内存被清空、账号 Token 轮换为 v2，但 db.Cache 仍留有 v1。
		svc.mu.Lock()
		clear(svc.entries)
		clear(svc.accountKeys)
		svc.mu.Unlock()
		currentToken = "baidu-token-v2"

		link2, err := svc.Resolve(t.Context(), DirectLinkRequest{
			SourceType: models.SourceTypeBaiduPan, AccountID: 52, FileKey: "fs-rotate", UserAgent: "Player/1.0",
		})
		if err != nil || link2.FromCache || bdCalls.Load() != 2 || !strings.Contains(link2.URL, "access_token=baidu-token-v2") {
			t.Fatalf("轮换 Token 后不得复用旧 Token 缓存：link=%+v err=%v calls=%d", link2, err, bdCalls.Load())
		}
	})

	// 3. LRU 淘汰内存条目时同步删除其 db.Cache 共享键，避免后续 InvalidateAccount 漏删。
	t.Run("lru_eviction_deletes_shared_db_cache_key", func(t *testing.T) {
		curTime := now
		svc := NewDirectLinkService(DirectLinkOptions{
			CacheCapacity: 2,
			Now:           func() time.Time { return curTime },
			Settings:      func() DirectLinkSettings { return DirectLinkSettings{} },
			AccountLoader: func(_ context.Context, req DirectLinkRequest) (*models.Account, error) {
				return &models.Account{BaseModel: models.BaseModel{ID: 53}, SourceType: req.SourceType, UserId: "u53"}, nil
			},
			Resolve115: func(_ context.Context, _ *models.Account, pickCode, _ string) (string, error) {
				return fmt.Sprintf("https://cdn.115cdn.net/%s.mkv?t=%d", pickCode, curTime.Add(time.Hour).Unix()), nil
			},
		})

		for i, pick := range []string{"pick-a", "pick-b", "pick-c"} {
			curTime = curTime.Add(time.Second * time.Duration(i+1))
			if _, err := svc.Resolve(t.Context(), DirectLinkRequest{
				SourceType: models.SourceType115, AccountID: 53, FileKey: pick, UserAgent: "UA", ForceDirect: true,
			}); err != nil {
				t.Fatal(err)
			}
		}
		if got := string(db.Cache.Get(shared115CacheKey("pick-a", ModeDirect, "UA"))); got != "" {
			t.Fatalf("LRU 淘汰的条目未同步清理 db.Cache：%q", got)
		}
		if got := string(db.Cache.Get(shared115CacheKey("pick-b", ModeDirect, "UA"))); got == "" {
			t.Fatal("未淘汰条目 pick-b 的 db.Cache 丢失")
		}
		if got := string(db.Cache.Get(shared115CacheKey("pick-c", ModeDirect, "UA"))); got == "" {
			t.Fatal("未淘汰条目 pick-c 的 db.Cache 丢失")
		}
	})
}

func TestDirectLinkServiceWrapsAccountSecretsInReturnedErrors(t *testing.T) {
	const (
		tok  = "secret-access-token-987654"
		ref  = "secret-refresh-token-654321"
		pass = "secret-openlist-pass-112233"
	)
	svc := NewDirectLinkService(DirectLinkOptions{
		DisableSharedCache: true,
		Settings:           func() DirectLinkSettings { return DirectLinkSettings{} },
		AccountLoader: func(_ context.Context, req DirectLinkRequest) (*models.Account, error) {
			return &models.Account{
				BaseModel:    models.BaseModel{ID: 61},
				SourceType:   req.SourceType,
				UserId:       "u61",
				Token:        tok,
				RefreshToken: ref,
				Password:     pass,
			}, nil
		},
		ResolveOpenList: func(_ context.Context, _ *models.Account, _ string) (string, error) {
			return "", fmt.Errorf("upstream failed with %s / %s / %s", tok, ref, pass)
		},
	})

	_, err := svc.Resolve(t.Context(), DirectLinkRequest{
		SourceType: models.SourceTypeOpenList,
		AccountID:  61,
		FileKey:    "/movies/demo.mkv",
	})
	if err == nil {
		t.Fatal("期望返回错误")
	}
	safe := helpers.SafeLogError(err)
	for _, secret := range []string{tok, ref, pass} {
		if strings.Contains(safe, secret) {
			t.Fatalf("SafeLogError 未脱敏账号凭据 %q：%s", secret, safe)
		}
	}
}

func TestDirectLinkServicePreloadWithPrefixes(t *testing.T) {
	svc := NewDirectLinkService(DirectLinkOptions{DisableSharedCache: true})
	raw := "https://nas.example.com/qms/115/url/movie.mkv?pickcode=pc99&userid=user99&force=1"
	if acc := svc.PreloadAccount(raw); acc != (PreloadAccount{}) {
		t.Fatalf("未提供前缀时不应匹配子路径：%v", acc)
	}
	acc := svc.PreloadAccountWithPrefixes(raw, []string{"/qms"})
	if acc.Provider != string(models.SourceType115) || acc.UserID != "user99" {
		t.Fatalf("PreloadAccountWithPrefixes 结果异常：%+v", acc)
	}
	identity, run, ok := svc.NewPreloadWithPrefixes(raw, []string{"/qms"}, "Player/1.0", true)
	if !ok || identity == "" || run == nil {
		t.Fatalf("NewPreloadWithPrefixes 应接纳已配置子路径：ok=%v identity=%q", ok, identity)
	}
	if _, _, badOK := svc.NewPreloadWithPrefixes(raw, []string{"/other"}, "Player/1.0", true); badOK {
		t.Fatal("未匹配的前缀不应被 NewPreloadWithPrefixes 接纳")
	}
}

func TestDefaultDirectLinkTransportIgnoresEnvProxy(t *testing.T) {
	var proxyHits atomic.Int32
	trapProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits.Add(1)
		http.Error(w, "env proxy must not be used", http.StatusBadGateway)
	}))
	defer trapProxy.Close()

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	t.Setenv("HTTP_PROXY", trapProxy.URL)
	t.Setenv("HTTPS_PROXY", trapProxy.URL)
	t.Setenv("http_proxy", trapProxy.URL)
	t.Setenv("https_proxy", trapProxy.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	if defaultDirectLinkTransport.Proxy != nil {
		t.Fatal("defaultDirectLinkTransport.Proxy 必须显式为 nil，禁止继承环境变量代理")
	}

	targetAddr := target.Listener.Addr().String()
	tr := defaultDirectLinkTransport.Clone()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, targetAddr)
	}
	defer tr.CloseIdleConnections()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://cdn.115cdn.net/video.mp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatalf("直连请求失败: %v", err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK || proxyHits.Load() != 0 {
		t.Fatalf("直连 transport 不应走环境变量代理: status=%d proxyHits=%d", resp.StatusCode, proxyHits.Load())
	}
}
