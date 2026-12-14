package m3u8

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"qmediasync/internal/helpers"
	"qmediasync/internal/proxy/emby302/config"
	"qmediasync/internal/proxy/emby302/service/openlist"
)

func newPlaylistStore(t *testing.T) *Store {
	t.Helper()
	store := NewStore(http.DefaultClient)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := store.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	return store
}

func testPlaylist(key playlistKey) *Info {
	return &Info{OpenlistPath: key.path, TemplateId: key.template, LastUpdate: time.Now().UnixMilli(), RemoteBase: "https://cdn.example/", RemoteTsInfos: []*TsInfo{{Url: "segment.ts"}}}
}

func TestConcurrentRefreshIsScopedToResource(t *testing.T) {
	store := newPlaylistStore(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var slowCalls atomic.Int32
	store.loadInfo = func(ctx context.Context, key playlistKey) (*Info, error) {
		if key.path == "/slow" {
			if slowCalls.Add(1) == 1 {
				close(entered)
			}
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return testPlaylist(key), nil
	}
	canceled, cancel := context.WithCancel(t.Context())
	firstDone := make(chan bool, 1)
	go func() { _, ok := store.GetTsLink(canceled, "/slow", "1", 0); firstDone <- ok }()
	<-entered
	secondDone := make(chan string, 1)
	go func() { value, _ := store.GetTsLink(t.Context(), "/slow", "1", 0); secondDone <- value }()
	cancel()
	if <-firstDone {
		t.Fatal("canceled waiter returned a playlist")
	}
	if link, ok := store.GetTsLink(t.Context(), "/fast", "1", 0); !ok || link != "https://cdn.example/segment.ts" {
		t.Fatal("another resource waited for slow refresh")
	}
	close(release)
	if value := <-secondDone; value != "https://cdn.example/segment.ts" || slowCalls.Load() != 1 {
		t.Fatalf("shared resource refresh changed: value=%q calls=%d", value, slowCalls.Load())
	}
}

func TestStopCancelsRefreshAndRejectsLatePublication(t *testing.T) {
	store := newPlaylistStore(t)
	entered := make(chan struct{})
	store.loadInfo = func(ctx context.Context, key playlistKey) (*Info, error) {
		close(entered)
		<-ctx.Done()
		return testPlaylist(key), nil
	}
	store.PushPlaylistAsync(Info{OpenlistPath: "/slow", TemplateId: "1"})
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := store.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	canceled, cancelAgain := context.WithCancel(t.Context())
	cancelAgain()
	if err := store.Stop(canceled); err != nil {
		t.Fatal("already stopped store reported failure", err)
	}
	if _, ok := store.GetTsLink(t.Context(), "/slow", "1", 0); ok {
		t.Fatal("late refresh revived stopped store")
	}
	store.PushPlaylistAsync(Info{OpenlistPath: "/new", TemplateId: "1"})
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.entries) != 0 || len(store.loading) != 0 {
		t.Fatal("stopped store accepted more work")
	}
}

func TestPlaylistKeysAndTokensRemainIndependent(t *testing.T) {
	store := newPlaylistStore(t)
	store.loadInfo = func(ctx context.Context, key playlistKey) (*Info, error) { return testPlaylist(key), nil }
	first, ok := store.GetPlaylist(t.Context(), "/ab", "c", true, true, "https://proxy.example/videos", "token A")
	if !ok {
		t.Fatal("first playlist unavailable")
	}
	second, ok := store.GetPlaylist(t.Context(), "/a", "bc", true, true, "https://proxy.example/videos", "token B")
	if !ok {
		t.Fatal("second playlist unavailable")
	}
	if !strings.Contains(first, "api_key=token+A") || !strings.Contains(second, "api_key=token+B") || strings.Contains(second, "token+A") {
		t.Fatal("playlist reused previous authorization")
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.entries) != 2 {
		t.Fatal("ambiguous resource keys collided")
	}
}

func TestStopCancelsActualResourceRequests(t *testing.T) {
	for _, blockedPath := range []string{"/api/fs/other", "/playlist.m3u8"} {
		t.Run(blockedPath, func(t *testing.T) {
			entered, canceled, abort := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var origin *httptest.Server
			origin = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == blockedPath {
					// 读完 POST body 后，HTTP/1 服务端才能观察客户端断开。
					_, _ = io.Copy(io.Discard, r.Body)
					close(entered)
					select {
					case <-r.Context().Done():
						close(canceled)
					case <-abort:
					}
					return
				}
				if r.URL.Path == "/api/fs/other" {
					fmt.Fprintf(w, `{"code":200,"data":{"video_preview_play_info":{"live_transcoding_task_list":[{"template_id":"1","url":%q}]}}}`, origin.URL+"/playlist.m3u8")
					return
				}
				t.Errorf("unexpected request: %s", r.URL.Path)
			}))
			defer func() { close(abort); origin.Close() }()
			previous := config.C
			config.C = &config.Config{Openlist: &config.Openlist{Host: origin.URL, Token: "test-token"}}
			defer func() { config.C = previous }()
			store := NewStore(origin.Client())
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := store.Stop(ctx); err != nil {
					t.Error(err)
				}
			}()
			store.PushPlaylistAsync(Info{OpenlistPath: "/movie", TemplateId: "1"})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("resource request did not start")
			}
			if err := store.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case <-canceled:
			case <-ctx.Done():
				t.Fatal("remote request was not canceled")
			}
		})
	}
}

func TestProxyTsLinkRedactsPresignedURLInLogs(t *testing.T) {
	oldAppLogger := helpers.AppLogger
	oldLogLevel := helpers.ConfiguredLogLevel()
	t.Cleanup(func() {
		helpers.AppLogger = oldAppLogger
		helpers.SetGlobalLogLevel(oldLogLevel)
	})
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	var logBuf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}

	store := newPlaylistStore(t)
	presigned := "https://alice:ts-pass-secret@cdn.example/live/seg0.ts?sign=ts-sign-secret&auth_key=ts-auth-secret&X-Amz-Signature=ts-amz-secret"
	store.loadInfo = func(_ context.Context, key playlistKey) (*Info, error) {
		return &Info{
			OpenlistPath:  key.path,
			TemplateId:    key.template,
			LastUpdate:    time.Now().UnixMilli(),
			RemoteBase:    "",
			RemoteTsInfos: []*TsInfo{{Url: presigned}},
		}, nil
	}

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/videos/proxy_ts?openlist_path=%2Fmovie&template_id=1&idx=0&api_key=k", nil)

	store.ProxyTsLink(c)

	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != presigned {
		t.Fatalf("ProxyTsLink response mismatch: status=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	logged := logBuf.String()
	if !strings.Contains(logged, "重定向 TS: https://cdn.example/live/seg0.ts") {
		t.Fatalf("期望日志保留去敏后的基地址，实际：%s", logged)
	}
	for _, secret := range []string{"ts-pass-secret", "ts-sign-secret", "ts-auth-secret", "ts-amz-secret"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("TS 重定向日志泄露了敏感参数 %q：%s", secret, logged)
		}
	}
}

type errRoundTripper struct {
	err error
}

func (rt errRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, rt.err
}

func TestM3U8ProxyAndInfoRedactPresignedErrorsAndLogs(t *testing.T) {
	oldAppLogger := helpers.AppLogger
	oldLogLevel := helpers.ConfiguredLogLevel()
	t.Cleanup(func() {
		helpers.AppLogger = oldAppLogger
		helpers.SetGlobalLogLevel(oldLogLevel)
	})
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	var logBuf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}

	const (
		subSign   = "sub-sign-secret-111"
		subAuth   = "sub-auth-secret-222"
		subAmz    = "sub-amz-secret-333"
		subPass   = "sub-pass-secret-444"
		m3u8Sign  = "m3u8-sign-secret-555"
		m3u8Auth  = "m3u8-auth-secret-666"
		m3u8Amz   = "m3u8-amz-secret-777"
		subListTk = "sublist-ticket-secret-888"
		loadTk    = "load-ticket-secret-999"
	)

	// 1. ProxySubtitle 网络错误不得泄露预签名参数或 userinfo。
	failingClient := &http.Client{Transport: errRoundTripper{err: errors.New("connection refused")}}
	store := NewStore(failingClient)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = store.Stop(ctx)
	})
	presignedSub := fmt.Sprintf("https://alice:%s@cdn.example/subs/zh.vtt?sign=%s&auth_key=%s&X-Amz-Signature=%s", subPass, subSign, subAuth, subAmz)
	store.loadInfo = func(_ context.Context, key playlistKey) (*Info, error) {
		return &Info{
			OpenlistPath: key.path,
			TemplateId:   key.template,
			LastUpdate:   time.Now().UnixMilli(),
			Subtitles:    []openlist.TranscodingSubtitleInfo{{Lang: "zh", Url: presignedSub}},
		}, nil
	}
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/videos/proxy_subtitle?openlist_path=%2Fmovie&template_id=1&sub_name=zh.vtt&api_key=k", nil)
	store.ProxySubtitle(c)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("ProxySubtitle status = %d, want 500", rec.Code)
	}

	// 2. NewByRemote 无效地址与网络失败错误均脱敏。
	invalidURL := fmt.Sprintf("noslash?sign=%s&auth_key=%s&X-Amz-Signature=%s", m3u8Sign, m3u8Auth, m3u8Amz)
	_, errInvalid := NewByRemote(t.Context(), failingClient, invalidURL, nil)
	if errInvalid == nil {
		t.Fatal("NewByRemote(invalidURL) returned nil, want error")
	}
	presignedM3U8 := fmt.Sprintf("https://cdn.example/live/index.m3u8?sign=%s&auth_key=%s&X-Amz-Signature=%s", m3u8Sign, m3u8Auth, m3u8Amz)
	_, errRemote := NewByRemote(t.Context(), failingClient, presignedM3U8, nil)
	if errRemote == nil {
		t.Fatal("NewByRemote(presignedM3U8) returned nil, want error")
	}

	// 3. Info.UpdateContent 失败不得格式化原始 res.Data（含 M3U8 与字幕预签名 URL），覆盖正常 HTTP 失败和畸形 URL 失败。
	var returnMalformed atomic.Bool
	openlistSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/fs/other" {
			m3u8Target := "http://" + r.Host + "/fail/index.m3u8?sign=" + m3u8Sign + "&auth_key=" + m3u8Auth + "&X-Amz-Signature=" + m3u8Amz
			if returnMalformed.Load() {
				m3u8Target = r.Host + "/fail/index.m3u8?sign=" + m3u8Sign + "&auth_key=" + m3u8Auth + "&X-Amz-Signature=" + m3u8Amz
			}
			_, _ = fmt.Fprintf(w, `{"code":200,"data":{"video_preview_play_info":{"live_transcoding_task_list":[{"template_id":"1","url":%q}],"live_transcoding_subtitle_task_list":[{"language":"zh","url":"https://cdn.example/sub.vtt?ticket=%s&sign=%s"}]}}}`,
				m3u8Target,
				subListTk, subSign,
			)
			return
		}
		http.NotFound(w, r)
	}))
	defer openlistSrv.Close()
	prevCfg := config.C
	config.C = &config.Config{Openlist: &config.Openlist{Host: openlistSrv.URL, Token: "test-token"}}
	t.Cleanup(func() { config.C = prevCfg })

	info := &Info{OpenlistPath: "/movie", TemplateId: "1"}
	errUpdate := info.UpdateContent(t.Context(), openlistSrv.Client())
	if errUpdate == nil {
		t.Fatal("UpdateContent() returned nil, want error")
	}
	returnMalformed.Store(true)
	errUpdateMalformed := info.UpdateContent(t.Context(), openlistSrv.Client())
	if errUpdateMalformed == nil {
		t.Fatal("UpdateContent(malformed) returned nil, want error")
	}

	// 4. Store.startLoadLocked 记录 loadInfo 返回的 *url.Error 时必须剥离 URL 查询参数。
	store2 := newPlaylistStore(t)
	store2.loadInfo = func(_ context.Context, _ playlistKey) (*Info, error) {
		return nil, &url.Error{
			Op:  "Get",
			URL: fmt.Sprintf("https://cdn.example/play?ticket=%s&url=https://origin.invalid/a.m3u8?sign=%s", loadTk, m3u8Sign),
			Err: errors.New("dial timeout"),
		}
	}
	if _, ok := store2.GetTsLink(t.Context(), "/fail-load", "1", 0); ok {
		t.Fatal("expected load failure")
	}
	// 等待后台 worker 记录日志完成（Stop 会等待 workers.Wait）。
	stopCtx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_ = store2.Stop(stopCtx)

	allOutputs := map[string]string{
		"logs":               logBuf.String(),
		"errInvalid":         errInvalid.Error(),
		"errRemote":          errRemote.Error(),
		"errUpdate":          errUpdate.Error(),
		"errUpdateMalformed": errUpdateMalformed.Error(),
	}
	for label, out := range allOutputs {
		for _, secret := range []string{
			subSign, subAuth, subAmz, subPass,
			m3u8Sign, m3u8Auth, m3u8Amz,
			subListTk, loadTk,
			"sign=", "auth_key=", "X-Amz-Signature=", "ticket=", "url=",
		} {
			if strings.Contains(out, secret) {
				t.Fatalf("%s leaked %q in %q", label, secret, out)
			}
		}
	}
}
