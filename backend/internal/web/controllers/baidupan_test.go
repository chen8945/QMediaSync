package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	fnosproxy "qmediasync/internal/proxy/fnos"
	"qmediasync/internal/proxy/playback"

	"github.com/gin-gonic/gin"
)

func setupBaiduPlaybackTest(t *testing.T) (*gin.Engine, string) {
	t.Helper()
	setupControllerTestDB(t, &models.Account{})
	setup115PlaybackCache(t)
	previousLogger := helpers.BaiduPanLog
	helpers.BaiduPanLog = helpers.AppLogger
	t.Cleanup(func() { helpers.BaiduPanLog = previousLogger })
	account := &models.Account{BaseModel: models.BaseModel{ID: nextControllerTestAccountID()}, SourceType: models.SourceTypeBaiduPan, UserId: "baidu-playback-user", Token: "fixture-token"}
	if err := db.Db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.GET("/baidupan/url/*filename", GetBaiduPanUrlByPickCode)
	return router, "/baidupan/url/video.mp4?userid=" + account.UserId + "&pickcode=123"
}

func TestGetBaiduPanURLPropagatesCancellation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		deadline    bool
		lateSuccess bool
	}{
		{name: "请求取消"},
		{name: "请求超时", deadline: true},
		{name: "取消后接口仍返回成功", lateSuccess: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router, target := setupBaiduPlaybackTest(t)
			started := make(chan context.Context, 1)
			release := make(chan struct{})
			previousTransport := http.DefaultTransport
			http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				started <- r.Context()
				select {
				case <-r.Context().Done():
					if tc.lateSuccess {
						return proxy115TestResponse(r, http.StatusOK, `{"errno":0,"list":[{"dlink":"https://d.pcs.baidu.com/file?id=123"}]}`, nil), nil
					}
					return nil, r.Context().Err()
				case <-release:
					return nil, context.Canceled
				}
			})
			t.Cleanup(func() { http.DefaultTransport = previousTransport })
			ctx, cancel := context.WithCancel(t.Context())
			if tc.deadline {
				cancel()
				ctx, cancel = context.WithTimeout(t.Context(), time.Second)
			}
			defer cancel()
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, target, nil).WithContext(ctx)
			request.Header.Set("User-Agent", "Baidu Player")
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				router.ServeHTTP(response, request)
			}()
			defer func() {
				close(release)
				select {
				case <-finished:
				case <-time.After(3 * time.Second):
					t.Error("百度取链处理器未结束")
				}
			}()
			var outbound context.Context
			select {
			case outbound = <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("没有发送百度文件详情请求")
			}
			if tc.deadline {
				want, _ := ctx.Deadline()
				if got, ok := outbound.Deadline(); !ok || !got.Equal(want) {
					t.Fatal("百度出站请求没有继承元数据截止时间")
				}
			} else {
				cancel()
			}
			for _, signal := range []<-chan struct{}{outbound.Done(), finished} {
				select {
				case <-signal:
				case <-time.After(3 * time.Second):
					t.Fatal("请求取消或超时没有传到实际百度请求")
				}
			}
			wantStatus, wantCode := http.StatusServiceUnavailable, "REQUEST_CANCELED"
			if tc.deadline {
				wantStatus, wantCode = http.StatusGatewayTimeout, "UPSTREAM_TIMEOUT"
			}
			result := decodeAPIMessage(t, response.Body)
			if response.Code != wantStatus || result.Status != response.Code || result.ErrorCode != wantCode || response.Header().Get("Location") != "" {
				t.Fatalf("取消后错误类别或跳转不正确: HTTP=%d response=%+v", response.Code, result)
			}
			if len(db.Cache.Get("baidupanurl:123, ua=Baidu Player")) != 0 {
				t.Fatal("取消后仍回填百度直链缓存")
			}
		})
	}
}

func TestGetBaiduPanURLCancelsCacheLockWait(t *testing.T) {
	router, target := setupBaiduPlaybackTest(t)
	var calls atomic.Int64
	leaderStarted := make(chan struct{})
	releaseLeader := make(chan struct{})
	previousTransport := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(leaderStarted)
		}
		select {
		case <-releaseLeader:
			return proxy115TestResponse(r, http.StatusOK, `{"errno":0,"list":[{"dlink":"https://d.pcs.baidu.com/file?id=123"}]}`, nil), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})
	t.Cleanup(func() { http.DefaultTransport = previousTransport })

	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("User-Agent", "Waiting Player")
		router.ServeHTTP(httptest.NewRecorder(), req)
	}()
	select {
	case <-leaderStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("首个百度取链请求未启动")
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := httptest.NewRequest(http.MethodGet, target, nil).WithContext(ctx)
	request.Header.Set("User-Agent", "Waiting Player")
	response := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		router.ServeHTTP(response, request)
	}()
	defer func() {
		close(releaseLeader)
		<-leaderDone
		select {
		case <-finished:
		case <-time.After(3 * time.Second):
			t.Error("等待方取链处理器未结束")
		}
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("取消后仍等待进行中的百度取链合并请求")
	}
	if calls.Load() != 1 || response.Code == http.StatusFound || response.Header().Get("Location") != "" {
		t.Fatalf("等待取消后仍重复发起取链或返回直链：calls=%d code=%d", calls.Load(), response.Code)
	}
}

func TestGetBaiduPanURLKeepsCacheAndLocalProxy(t *testing.T) {
	router, target := setupBaiduPlaybackTest(t)
	router.GET("/proxy-115", Proxy115)
	previousTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previousTransport })
	calls := 0
	proxyHits := 0
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "d.pcs.baidu.com" {
			proxyHits++
			if r.URL.Query().Get("access_token") != "fixture-token" {
				t.Errorf("proxy 请求未携带服务端 access_token: %q", r.URL.RawQuery)
			}
			return proxy115TestResponse(r, http.StatusOK, "ok", nil), nil
		}
		calls++
		if r.URL.Query().Get("method") != "filemetas" || r.URL.Query().Get("dlink") != "1" {
			t.Error("未请求百度文件下载链接")
		}
		return proxy115TestResponse(r, http.StatusOK, `{"errno":0,"list":[{"dlink":"https://d.pcs.baidu.com/file?id=123"}]}`, nil), nil
	})
	for _, ua := range []string{"First Player", "First Player", "Second Player"} {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("User-Agent", ua)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		rawLoc := response.Header().Get("Location")
		location, err := url.Parse(rawLoc)
		if err != nil || response.Code != http.StatusFound || location.Path != "/proxy-115" ||
			location.Query().Get("baidupan") != "1" || location.Query().Get("ticket") == "" ||
			location.Query().Get("url") != "" || strings.Contains(rawLoc, "fixture-token") {
			t.Fatalf("百度播放代理契约错误或泄露 token: code=%d location=%q err=%v", response.Code, rawLoc, err)
		}
		if ua == "First Player" && len(db.Cache.Get(fmt.Sprintf("baidupanurl:123, ua=%s", ua))) == 0 {
			t.Fatal("正常取链没有缓存成功结果")
		}
		// 同一个 ticket 应可复用于分段请求
		for range 2 {
			proxyRec := httptest.NewRecorder()
			proxyReq := httptest.NewRequest(http.MethodGet, rawLoc, nil)
			router.ServeHTTP(proxyRec, proxyReq)
			if proxyRec.Code != http.StatusOK {
				t.Fatalf("通过 ticket 访问 /proxy-115 失败: code=%d body=%s", proxyRec.Code, proxyRec.Body.String())
			}
		}
	}
	// 百度网盘均通过 /proxy-115 固定 UA 代理播放，不同播放器复用同一份进程内直链缓存，仅发 1 次上游取链。
	if calls != 1 || proxyHits != 6 {
		t.Fatalf("请求次数异常：calls=%d (want 1), proxyHits=%d (want 6)", calls, proxyHits)
	}
}

func TestFnosNativePlaybackStopCancelsBaiduDetail(t *testing.T) {
	router, target := setupBaiduPlaybackTest(t)
	started, canceled, release := make(chan context.Context, 1), make(chan struct{}), make(chan struct{})
	previousTransport := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("method") != "filemetas" {
			return nil, fmt.Errorf("非百度文件详情请求：%s", r.URL.Path)
		}
		started <- r.Context()
		select {
		case <-r.Context().Done():
			close(canceled)
			return nil, r.Context().Err()
		case <-release:
			return nil, context.Canceled
		}
	})
	t.Cleanup(func() { http.DefaultTransport = previousTransport })
	root := t.TempDir()
	sourceURL := "http://private-qms:12333" + target
	file := filepath.Join(root, "episode.strm")
	if err := os.WriteFile(file, []byte(sourceURL), 0600); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"file_stream":           map[string]any{"guid": "baidu-file", "path": file, "type": 1, "can_play": 1, "play_error": ""},
			"video_stream":          map[string]any{"media_guid": "baidu-file", "codec_type": "video"},
			"cloud_storage_info":    map[string]any{"valid": true, "disabled": false, "cloud_storage_type": 9001},
			"direct_link_qualities": []any{map[string]any{"url": sourceURL, "is_m3u8": false}},
		}})
	}))
	defer upstream.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	service := fnosproxy.NewService(fnosproxy.Options{
		HTTPHost:     "127.0.0.1:12333",
		HTTPPort:     port,
		MainHandler:  router,
		OutputRoots:  func(context.Context) ([]string, error) { return []string{root}, nil },
		KnownOrigins: func(context.Context) ([]string, error) { return []string{"http://private-qms:12333"}, nil },
	})
	if err := service.Start(models.FnosProxyConfig{Enabled: true, FnosURL: upstream.URL}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := service.Stop(ctx); err != nil {
			t.Error(err)
		}
	}()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		response, err := client.Post(fmt.Sprintf("http://127.0.0.1:%d/v/api/v1/stream", port), "application/json", strings.NewReader(`{}`))
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
	}()
	defer func() {
		close(release)
		select {
		case <-finished:
		case <-time.After(3 * time.Second):
			t.Error("飞牛原生播放请求未结束")
		}
	}()
	var outgoing context.Context
	select {
	case outgoing = <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("飞牛原生播放未进入真实百度取链控制器")
	}
	if deadline, ok := outgoing.Deadline(); !ok || time.Until(deadline) <= 25*time.Second || time.Until(deadline) > 30*time.Second {
		t.Fatal("飞牛的 30 秒元数据期限没有传到百度出站请求")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := service.Stop(ctx); err != nil {
		t.Fatalf("停止飞牛实例没有在期限内完成：%v", err)
	}
	if outgoing.Err() != context.Canceled {
		t.Fatal("停止飞牛实例后百度出站请求仍未取消")
	}
	for _, signal := range []<-chan struct{}{canceled, finished} {
		select {
		case <-signal:
		case <-time.After(time.Second):
			t.Fatal("停止飞牛实例后百度取链或原生播放仍未结束")
		}
	}
}

func TestGetBaiduPanURLRejectsMissingUpstreamLink(t *testing.T) {
	router, target := setupBaiduPlaybackTest(t)
	previousTransport := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return proxy115TestResponse(r, http.StatusOK, `{"errno":0,"list":[{"fs_id":123}]}`, nil), nil
	})
	t.Cleanup(func() { http.DefaultTransport = previousTransport })
	w := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("User-Agent", "Missing Link Player")
	router.ServeHTTP(w, request)
	result := decodeAPIMessage(t, w.Body)
	if w.Code != http.StatusBadGateway || result.Status != w.Code || result.ErrorCode != "UPSTREAM_RESPONSE_INVALID" || w.Header().Get("Location") != "" {
		t.Fatalf("缺少上游直链时未安全拒绝: HTTP=%d response=%+v", w.Code, result)
	}
	if len(db.Cache.Get("baidupanurl:123, ua=Missing Link Player")) != 0 {
		t.Fatal("无效上游结果写入了播放缓存")
	}
}

func TestGetBaiduPanURLTruncatesCacheAndTicketTTLBeforeTokenExpiry(t *testing.T) {
	setupControllerTestDB(t, &models.Account{})
	setup115PlaybackCache(t)

	var logBuf bytes.Buffer
	oldLogger, oldBaiduLogger, oldLevel := helpers.AppLogger, helpers.BaiduPanLog, helpers.ConfiguredLogLevel()
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	helpers.BaiduPanLog = helpers.AppLogger
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	t.Cleanup(func() {
		helpers.AppLogger = oldLogger
		helpers.BaiduPanLog = oldBaiduLogger
		helpers.SetGlobalLogLevel(oldLevel)
	})

	previousTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previousTransport })
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return proxy115TestResponse(r, http.StatusOK, `{"errno":0,"list":[{"dlink":"https://d.pcs.baidu.com/file?id=123"}]}`, nil), nil
	})

	router := gin.New()
	router.GET("/baidupan/url/*filename", GetBaiduPanUrlByPickCode)

	cases := []struct {
		name           string
		userID         string
		ua             string
		expiresOffset  time.Duration
		minTTLSeconds  uint32
		maxTTLSeconds  uint32
		minTicketRange time.Duration
		maxTicketRange time.Duration
	}{
		{
			name:           "临近过期按五分钟安全窗口截断",
			userID:         "baidu-near-expiry",
			ua:             "NearExpiryPlayer",
			expiresOffset:  8 * time.Minute,
			minTTLSeconds:  165,
			maxTTLSeconds:  185,
			minTicketRange: 165 * time.Second,
			maxTicketRange: 185 * time.Second,
		},
		{
			name:           "低于安全窗口时按30秒下限截断",
			userID:         "baidu-floor-expiry",
			ua:             "FloorExpiryPlayer",
			expiresOffset:  2 * time.Minute,
			minTTLSeconds:  25,
			maxTTLSeconds:  31,
			minTicketRange: 25 * time.Second,
			maxTicketRange: 31 * time.Second,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logBuf.Reset()
			account := &models.Account{
				BaseModel:         models.BaseModel{ID: nextControllerTestAccountID()},
				SourceType:        models.SourceTypeBaiduPan,
				UserId:            tc.userID,
				Token:             "fixture-token",
				TokenExpiriesTime: time.Now().Add(tc.expiresOffset).UnixMilli(),
			}
			if err := db.Db.Create(account).Error; err != nil {
				t.Fatal(err)
			}

			req := httptest.NewRequest(http.MethodGet, "/baidupan/url/video.mp4?userid="+tc.userID+"&pickcode=123", nil)
			req.Header.Set("User-Agent", tc.ua)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusFound {
				t.Fatalf("HTTP = %d，期望 302，body=%s", rec.Code, rec.Body.String())
			}
			location, err := url.Parse(rec.Header().Get("Location"))
			if err != nil {
				t.Fatalf("解析重定向地址失败：%v", err)
			}
			ticket := location.Query().Get("ticket")
			if ticket == "" {
				t.Fatalf("缺少代理 ticket：%q", rec.Header().Get("Location"))
			}

			cacheKey := fmt.Sprintf("baidupanurl:123, ua=%s", tc.ua)
			cacheTTL, err := db.Cache.TTL(cacheKey)
			if err != nil {
				t.Fatalf("读取 db.Cache TTL 失败：%v", err)
			}
			if cacheTTL < tc.minTTLSeconds || cacheTTL > tc.maxTTLSeconds {
				t.Fatalf("db.Cache TTL = %ds，期望在 [%d, %d] 秒内", cacheTTL, tc.minTTLSeconds, tc.maxTTLSeconds)
			}

			entry, ok := playback.DefaultProxyTickets.Resolve(ticket)
			if !ok {
				t.Fatal("未找到已签发的代理票据")
			}
			ticketRemaining := time.Until(entry.ExpiresAt)
			if ticketRemaining < tc.minTicketRange || ticketRemaining > tc.maxTicketRange {
				t.Fatalf("ticket TTL = %v，期望在 [%v, %v] 内", ticketRemaining, tc.minTicketRange, tc.maxTicketRange)
			}

			logText := logBuf.String()
			if !strings.Contains(logText, "通过本地代理访问百度网盘下载链接播放：123") {
				t.Fatalf("缺少面向用户的本地代理播放日志：%s", logText)
			}
			if strings.Contains(logText, "ticket") {
				t.Fatalf("用户可见 INFO 日志不应包含内部术语 ticket：%s", logText)
			}
		})
	}
}

func TestGetStatusRejectsMismatchedSourceType(t *testing.T) {
	setupControllerTestDB(t, &models.Account{})
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	acc115 := &models.Account{Name: "a115", SourceType: models.SourceType115, Token: "tok-115"}
	accBaidu := &models.Account{Name: "abaidu", SourceType: models.SourceTypeBaiduPan, Token: "tok-baidu"}
	if err := db.Db.Create(acc115).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(accBaidu).Error; err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.GET("/115/status", Get115Status)
	router.GET("/baidupan/status", GetBaiDuPanStatus)

	for _, tc := range []struct {
		name string
		url  string
	}{
		{name: "Get115Status_rejects_baidupan_account", url: fmt.Sprintf("/115/status?account_id=%d", accBaidu.ID)},
		{name: "GetBaiDuPanStatus_rejects_115_account", url: fmt.Sprintf("/baidupan/status?account_id=%d", acc115.ID)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.url, nil))
			resp := decodeAPIMessage(t, w.Body)
			if w.Code != http.StatusBadRequest || resp.ErrorCode != "INVALID_REQUEST" {
				t.Fatalf("%s got HTTP=%d body=%s, want 400 INVALID_REQUEST", tc.name, w.Code, w.Body.String())
			}
		})
	}
}
