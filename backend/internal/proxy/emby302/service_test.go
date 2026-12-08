package emby302

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"qmediasync/internal/models"
	"qmediasync/internal/proxy/emby302/config"
	"qmediasync/internal/proxy/emby302/constant"
	"qmediasync/internal/proxy/emby302/util/https"
	proxyhttp "qmediasync/internal/proxy/http"
)

func serviceConfig(t *testing.T) {
	t.Helper()
	previous, base := config.C, config.BasePath
	config.BasePath = t.TempDir()
	config.C = &config.Config{Emby: &config.Emby{DownloadStrategy: config.DlStrategyOrigin},
		Cache: &config.Cache{Enable: true}, VideoPreview: &config.VideoPreview{}, Openlist: &config.Openlist{}}
	if err := config.C.Cache.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { config.C, config.BasePath = previous, base })
}

func listeningService(t *testing.T, options Options) (*Service, string) {
	t.Helper()
	// 保持监听直到交接，避免 free-port 夹具自身抢占相同端口。
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	options.HTTPAddress = socket.Addr().String()
	options.Listen = func(_, _ string) (net.Listener, error) { return socket, nil }
	s := NewService(options)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	return s, "http://" + socket.Addr().String()
}

func serviceGet(t *testing.T, raw string, wantCode int, wantBody string) {
	t.Helper()
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(raw)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	matches := string(body) == wantBody
	if json.Valid([]byte(wantBody)) {
		var actual, wanted any
		_ = json.Unmarshal([]byte(wantBody), &wanted)
		matches = json.Unmarshal(body, &actual) == nil && reflect.DeepEqual(actual, wanted)
	}
	if err != nil || resp.StatusCode != wantCode || (wantBody != "" && !matches) {
		t.Fatalf("GET %s = %d %q, %v; want %d %q", raw, resp.StatusCode, body, err, wantCode, wantBody)
	}
}

func TestApplyPreservesOldHTTPAndWebSocket(t *testing.T) {
	serviceConfig(t)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	origin := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/embywebsocket" {
				websocket.Handler(func(conn *websocket.Conn) {
					defer conn.Close()
					for {
						var message string
						if err := websocket.Message.Receive(conn, &message); err != nil {
							return
						}
						if err := websocket.Message.Send(conn, name+message); err != nil {
							return
						}
					}
				}).ServeHTTP(w, r)
				return
			}
			if name == "A" && r.URL.Path == "/flow" {
				close(entered)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			_, _ = io.WriteString(w, name)
		}))
	}
	a, b := origin("A"), origin("B")
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	var permits atomic.Int32
	s, base := listeningService(t, Options{RuntimeAcquire: func() (func(), bool) {
		permits.Add(1)
		return func() { permits.Add(-1) }, true
	}})
	apply := func(enabled bool, raw string) {
		t.Helper()
		if err := s.Apply(t.Context(), Configuration{Enabled: enabled, URL: raw, APIKey: "key"}); err != nil {
			t.Fatal(err)
		}
	}
	apply(true, a.URL)
	dial := func() *websocket.Conn {
		t.Helper()
		cfg, err := websocket.NewConfig("ws"+strings.TrimPrefix(base, "http")+"/embywebsocket", base)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		conn, err := cfg.DialContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	echo := func(conn *websocket.Conn, want string) {
		t.Helper()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		if err := websocket.Message.Send(conn, "ping"); err != nil {
			t.Fatal(err)
		}
		var message string
		if err := websocket.Message.Receive(conn, &message); err != nil || message != want {
			t.Fatalf("WS message = %q, %v; want %q", message, err, want)
		}
	}
	oldWS := dial()
	echo(oldWS, "Aping")
	if permits.Load() != 0 {
		t.Fatal("upgraded WebSocket retained its database recovery permit")
	}
	flowDone := make(chan error, 1)
	go func() {
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(base + "/flow?mode=socket")
		if err == nil {
			defer resp.Body.Close()
			body, readErr := io.ReadAll(resp.Body)
			err = readErr
			if string(body) != "A" {
				err = fmt.Errorf("old HTTP body = %q", body)
			}
		}
		flowDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("old HTTP request did not enter")
	}
	if permits.Load() != 1 {
		t.Fatal("unfinished HTTP request lost its recovery permit")
	}
	apply(true, b.URL)
	serviceGet(t, base+"/new", http.StatusOK, "B")
	echo(oldWS, "Aping")
	newWS := dial()
	echo(newWS, "Bping")
	apply(false, b.URL)
	serviceGet(t, base+"/new", http.StatusServiceUnavailable, "")
	echo(oldWS, "Aping")
	echo(newWS, "Bping")
	apply(true, b.URL)
	serviceGet(t, base+"/new", http.StatusOK, "B")
	// 完成旧流后仍保留 WS，最终停止必须关闭已升级连接。
	release <- struct{}{}
	if err := <-flowDone; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := s.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if permits.Load() != 0 {
		t.Fatal("final Stop retained request permits or released one twice")
	}
	for _, conn := range []*websocket.Conn{oldWS, newWS} {
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		var message string
		if err := websocket.Message.Receive(conn, &message); err == nil {
			t.Fatal("stopped service retained upgraded connection")
		}
	}
}

func TestApplySameURLNewKeyIsolatesAuthAndResponseCache(t *testing.T) {
	serviceConfig(t)
	var rejected atomic.Bool
	var authCalls, playbackCalls atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/emby/Auth/Keys" {
			authCalls.Add(1)
			if rejected.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, "Access token is invalid or expired.")
			}
			return
		}
		playbackCalls.Add(1)
		_, _ = io.WriteString(w, `{"MediaSources":[]}`)
	}))
	t.Cleanup(origin.Close)
	s, base := listeningService(t, Options{})
	wanted := Configuration{
		Enabled:      true,
		URL:          origin.URL,
		APIKey:       "old-key",
		ProxyOptions: models.EmbyProxyOptions{CacheEnable: true},
	}
	if err := s.Apply(t.Context(), wanted); err != nil {
		t.Fatal(err)
	}
	path := base + "/Items/20/PlaybackInfo?api_key=player-token"
	serviceGet(t, path, http.StatusOK, `{"MediaSources":[]}`)
	rejected.Store(true)
	if err := s.Apply(t.Context(), wanted); err != nil {
		t.Fatal(err)
	}
	serviceGet(t, path, http.StatusOK, `{"MediaSources":[]}`)
	if authCalls.Load() != 1 || playbackCalls.Load() != 1 {
		t.Fatal("healthy same-config save discarded auth or response cache")
	}
	wanted.APIKey = "new-key"
	if err := s.Apply(t.Context(), wanted); err != nil {
		t.Fatal(err)
	}
	serviceGet(t, path, http.StatusUnauthorized, "鉴权失败")
	rejected.Store(false)
	serviceGet(t, path, http.StatusOK, `{"MediaSources":[]}`)
	if authCalls.Load() != 3 || playbackCalls.Load() != 2 {
		t.Fatalf("new Key reused old identity: auth=%d playback=%d", authCalls.Load(), playbackCalls.Load())
	}
}

func TestLateOldResponseCannotReplaceNewSessionCache(t *testing.T) {
	serviceConfig(t)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/emby/Auth/Keys" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		close(entered)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "A subtitle")
	}))
	t.Cleanup(a.Close)
	var bCalls atomic.Int32
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/emby/Auth/Keys" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		bCalls.Add(1)
		_, _ = io.WriteString(w, "B subtitle")
	}))
	t.Cleanup(b.Close)
	s, base := listeningService(t, Options{})
	if err := s.Apply(t.Context(), Configuration{
		Enabled:      true,
		URL:          a.URL,
		APIKey:       "key",
		ProxyOptions: models.EmbyProxyOptions{CacheEnable: true},
	}); err != nil {
		t.Fatal(err)
	}
	path := base + "/Videos/20/Subtitles/0/0/Stream.srt?api_key=player-token"
	oldDone := make(chan error, 1)
	go func() {
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(path)
		if err == nil {
			defer resp.Body.Close()
			body, readErr := io.ReadAll(resp.Body)
			err = readErr
			if string(body) != "A subtitle" {
				err = fmt.Errorf("old response = %q", body)
			}
		}
		oldDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("old cacheable request did not enter")
	}
	if err := s.Apply(t.Context(), Configuration{
		Enabled:      true,
		URL:          b.URL,
		APIKey:       "key",
		ProxyOptions: models.EmbyProxyOptions{CacheEnable: true},
	}); err != nil {
		t.Fatal(err)
	}
	serviceGet(t, path, http.StatusOK, "B subtitle")
	release <- struct{}{}
	if err := <-oldDone; err != nil {
		t.Fatal(err)
	}
	serviceGet(t, path, http.StatusOK, "B subtitle")
	if bCalls.Load() != 1 {
		t.Fatal("new Session did not retain its own cached response")
	}
}

func TestApplyBindFailureRetriesAndStopRejectsLateBind(t *testing.T) {
	for _, stopDuringBind := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop=%v", stopDuringBind), func(t *testing.T) {
			serviceConfig(t)
			socket, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer socket.Close()
			entered, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			var attempts atomic.Int32
			s := NewService(Options{HTTPAddress: socket.Addr().String(), Listen: func(_, _ string) (net.Listener, error) {
				if attempts.Add(1) == 1 {
					return nil, errors.New("port in use")
				}
				if stopDuringBind {
					close(entered)
					<-release
				}
				return socket, nil
			}})
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := s.Stop(ctx); err != nil {
					t.Error(err)
				}
			})
			wanted := Configuration{Enabled: true, URL: "http://offline.invalid", APIKey: "key"}
			if err := s.Apply(t.Context(), wanted); err == nil {
				t.Fatal("failed bind was reported as applied")
			}
			if !stopDuringBind {
				if err := s.Apply(t.Context(), wanted); err != nil {
					t.Fatal("same settings did not retry offline startup", err)
				}
				return
			}
			applied := make(chan error, 1)
			go func() { applied <- s.Apply(t.Context(), wanted) }()
			<-entered
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
			if err := s.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("Stop did not wait for real bind preparation", err)
			}
			cancel()
			release <- struct{}{}
			if err := <-applied; err == nil {
				t.Fatal("late bind revived stopped service")
			}
			if err := s.Apply(t.Context(), wanted); err == nil {
				t.Fatal("stopped service accepted another Apply")
			}
		})
	}
}

func TestCustomAssetsHonorModuleTLSAndStopCancellation(t *testing.T) {
	for _, block := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocked=%v", block), func(t *testing.T) {
			serviceConfig(t)
			entered, canceled, abort := make(chan struct{}), make(chan struct{}), make(chan struct{})
			origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if block {
					_, _ = io.WriteString(w, "partial;")
					w.(http.Flusher).Flush()
					close(entered)
					select {
					case <-r.Context().Done():
						close(canceled)
					case <-abort:
					}
					return
				}
				_, _ = io.WriteString(w, "window.loaded = true;")
			}))
			defer func() { close(abort); origin.Close() }()
			s, base := listeningService(t, Options{ClientOptions: https.ClientOptions{InsecureSkipVerify: true}})
			if err := s.Apply(t.Context(), Configuration{
				Enabled:      true,
				URL:          origin.URL,
				APIKey:       "key",
				ProxyOptions: models.EmbyProxyOptions{InsecureSkipVerify: true},
				CustomAssets: []models.CustomAssetItem{
					{
						Name:      "remote.js",
						Kind:      models.CustomAssetKindURL,
						Content:   origin.URL + "/script.js",
						Enabled:   true,
						AssetType: models.CustomAssetTypeJS,
					},
				},
			}); err != nil {
				t.Fatal(err)
			}
			if !block {
				resp, err := (&http.Client{Timeout: 3 * time.Second}).Get(base + "/ge2o/custom.js")
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err != nil || !strings.Contains(string(body), "window.loaded = true;") {
					t.Fatal("custom asset ignored module TLS policy", string(body), err)
				}
				return
			}
			requestDone := make(chan struct{})
			go func() {
				defer close(requestDone)
				resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(base + "/ge2o/custom.js")
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("custom asset did not start")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if err := s.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case <-canceled:
			case <-ctx.Done():
				t.Fatal("module Stop did not cancel remote asset body")
			}
			<-requestDone
		})
	}
}

func TestPlayingAuxiliaryRetainsSessionAndRuntimePermit(t *testing.T) {
	serviceConfig(t)
	entered, release, completed, abort := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var stops atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if strings.HasSuffix(r.URL.Path, "/Progress") {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			case <-abort:
				return
			}
		} else if stops.Add(1) == 2 {
			close(completed)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer func() { close(abort); origin.Close() }()
	var foreignCalls atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { foreignCalls.Add(1) }))
	defer other.Close()
	var permits atomic.Int32
	s, base := listeningService(t, Options{RuntimeAcquire: func() (func(), bool) {
		permits.Add(1)
		return func() { permits.Add(-1) }, true
	}})
	if err := s.Apply(t.Context(), Configuration{Enabled: true, URL: origin.URL, APIKey: "key"}); err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Post(base+"/Sessions/Playing/Stopped?api_key=token", "application/json", strings.NewReader(`{"ItemId":"20","PositionTicks":4000000000}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("auxiliary Progress did not start")
	}
	if err := s.Apply(t.Context(), Configuration{Enabled: true, URL: other.URL, APIKey: "new-key"}); err != nil {
		t.Fatal(err)
	}
	if permits.Load() != 1 {
		t.Fatalf("accepted auxiliary request lost its recovery permit: %d", permits.Load())
	}
	close(release)
	select {
	case <-completed:
	case <-time.After(time.Second):
		t.Fatal("old auxiliary Stopped did not complete")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := s.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if permits.Load() != 0 || foreignCalls.Load() != 0 {
		t.Fatalf("auxiliary lifetime/config mixed: permits=%d foreign=%d", permits.Load(), foreignCalls.Load())
	}
}

func TestHotApplyProxyOptionsUpdatesSessionTransportCacheAndPlaylists(t *testing.T) {
	serviceConfig(t)
	var imageCalls, subtitleCalls atomic.Int32
	enteredFlow, releaseFlow := make(chan struct{}), make(chan struct{})
	defer close(releaseFlow)

	tlsOrigin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/emby/Auth/Keys":
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(r.URL.Path, "/Items/1/Images/Primary"):
			imageCalls.Add(1)
			_, _ = io.WriteString(w, r.URL.RawQuery)
		case strings.HasPrefix(r.URL.Path, "/Videos/20/Subtitles/"):
			n := subtitleCalls.Add(1)
			_, _ = fmt.Fprintf(w, "subtitle-%d", n)
		case r.URL.Path == "/slow-flow":
			close(enteredFlow)
			select {
			case <-releaseFlow:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, "slow-ok")
		default:
			_, _ = io.WriteString(w, "ok")
		}
	}))
	defer tlsOrigin.Close()

	s, base := listeningService(t, Options{})
	baseCfg := Configuration{
		Enabled: true,
		URL:     tlsOrigin.URL,
		APIKey:  "key",
		ProxyOptions: models.EmbyProxyOptions{
			InsecureSkipVerify: false,
			ImagesOriginal:     false,
			ImagesQuality:      75,
			DownloadStrategy:   "direct",
			ProxyErrorStrategy: "reject",
			ResortRandomItems:  true,
			CacheEnable:        false,
			CacheExpired:       "1h",
			LocalMediaRoot:     "/",
		},
	}
	if err := s.Apply(t.Context(), baseCfg); err != nil {
		t.Fatal(err)
	}
	initialTransport := s.Transport()
	s.mu.Lock()
	initialPlaylists := s.activeHolder.playlists
	s.mu.Unlock()

	// 1. InsecureSkipVerify=false 时访问自签名 TLS 上游会被拒绝。
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get(base + "/Items/1/Images/Primary?Quality=10")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if imageCalls.Load() != 0 {
		t.Fatalf("InsecureSkipVerify=false 不应连通自签名上游，实际命中=%d", imageCalls.Load())
	}

	// 2. 启动并发 Transport() 读取，热切换 InsecureSkipVerify=true 并保持其他字段测试。
	var readers sync.WaitGroup
	stopReaders := make(chan struct{})
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-stopReaders:
					return
				default:
					if s.Transport() == nil {
						t.Error("Transport() 返回 nil")
					}
				}
			}
		})
	}

	cfg2 := baseCfg
	cfg2.ProxyOptions.InsecureSkipVerify = true
	if err := s.Apply(t.Context(), cfg2); err != nil {
		close(stopReaders)
		readers.Wait()
		t.Fatal(err)
	}
	swappedTransport := s.Transport()
	s.mu.Lock()
	swappedPlaylists := s.activeHolder.playlists
	s.mu.Unlock()
	if swappedTransport == initialTransport || swappedPlaylists == initialPlaylists {
		close(stopReaders)
		readers.Wait()
		t.Fatal("切换 InsecureSkipVerify 未重建 Transport 与 m3u8.Store")
	}

	// 验证 ImagesQuality=75 立即生效。
	resp, err = (&http.Client{Timeout: 3 * time.Second}).Get(base + "/Items/1/Images/Primary?Quality=10&maxWidth=300")
	if err != nil {
		close(stopReaders)
		readers.Wait()
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Quality=75") {
		close(stopReaders)
		readers.Wait()
		t.Fatalf("热切换后图片质量未生效: status=%d body=%q", resp.StatusCode, body)
	}

	// 3. 热开启 ImagesOriginal + CacheEnable + CacheExpired="2h"（不重建 Transport）。
	cfg3 := cfg2
	cfg3.ProxyOptions.ImagesOriginal = true
	cfg3.ProxyOptions.CacheEnable = true
	cfg3.ProxyOptions.CacheExpired = "2h"
	if err := s.Apply(t.Context(), cfg3); err != nil {
		close(stopReaders)
		readers.Wait()
		t.Fatal(err)
	}
	if s.Transport() != swappedTransport {
		close(stopReaders)
		readers.Wait()
		t.Fatal("未改变 InsecureSkipVerify 时不应无故重建 Transport")
	}
	resp, err = (&http.Client{Timeout: 3 * time.Second}).Get(base + "/Items/1/Images/Primary?Quality=10&maxWidth=300")
	if err != nil {
		close(stopReaders)
		readers.Wait()
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), "CropWhitespace=false") || strings.Contains(string(body), "maxWidth=") {
		close(stopReaders)
		readers.Wait()
		t.Fatalf("热开启 ImagesOriginal 未生效: %q", body)
	}

	// CacheEnable=true 时两次请求字幕命中缓存（上游只调用一次）。
	subURL := base + "/Videos/20/Subtitles/0/0/Stream.srt?api_key=tok"
	serviceGet(t, subURL, http.StatusOK, "subtitle-1")
	serviceGet(t, subURL, http.StatusOK, "subtitle-1")
	if subtitleCalls.Load() != 1 {
		close(stopReaders)
		readers.Wait()
		t.Fatalf("CacheEnable=true 未生效: upstream calls=%d", subtitleCalls.Load())
	}

	// 4. 在途请求期间把 InsecureSkipVerify 切回 false：旧流正常完成，旧 holder 延迟清理，新请求按新 TLS 策略执行。
	flowErr := make(chan error, 1)
	go func() {
		r, err := (&http.Client{Timeout: 5 * time.Second}).Get(base + "/slow-flow")
		if err != nil {
			flowErr <- err
			return
		}
		defer r.Body.Close()
		b, err := io.ReadAll(r.Body)
		if err == nil && string(b) != "slow-ok" {
			err = fmt.Errorf("unexpected slow body %q", b)
		}
		flowErr <- err
	}()
	select {
	case <-enteredFlow:
	case <-time.After(3 * time.Second):
		close(stopReaders)
		readers.Wait()
		t.Fatal("在途请求未进入上游")
	}

	cfg4 := cfg3
	cfg4.ProxyOptions.InsecureSkipVerify = false
	cfg4.ProxyOptions.CacheEnable = false
	if err := s.Apply(t.Context(), cfg4); err != nil {
		close(stopReaders)
		readers.Wait()
		t.Fatal(err)
	}
	if s.Transport() == swappedTransport {
		close(stopReaders)
		readers.Wait()
		t.Fatal("切回 InsecureSkipVerify=false 未替换 Transport")
	}

	releaseFlow <- struct{}{}
	if err := <-flowErr; err != nil {
		close(stopReaders)
		readers.Wait()
		t.Fatalf("在途旧请求被客户端切换破坏: %v", err)
	}

	close(stopReaders)
	readers.Wait()
}

func TestHotApplyCustomAssetsImmediateOnIndexHTMLAndAssets(t *testing.T) {
	serviceConfig(t)
	remoteAsset := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/remote.js":
			_, _ = io.WriteString(w, "window.remoteJS = 1;")
		case "/remote.css":
			_, _ = io.WriteString(w, "body { background: #111; }")
		default:
			http.NotFound(w, r)
		}
	}))
	defer remoteAsset.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><body><div id='app'></div></body></html>")
	}))
	defer origin.Close()

	s, base := listeningService(t, Options{})
	getBody := func(path string) string {
		t.Helper()
		resp, err := (&http.Client{Timeout: 3 * time.Second}).Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d %q err=%v", path, resp.StatusCode, b, err)
		}
		return string(b)
	}

	// 1. 初始无自定义资源：index.html 不应注入 custom.js / custom.css。
	cfg := Configuration{Enabled: true, URL: origin.URL, APIKey: "key"}
	if err := s.Apply(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	html := getBody("/web/index.html")
	if strings.Contains(html, constant.Route_CustomJs) || strings.Contains(html, constant.Route_CustomCss) {
		t.Fatalf("空自定义资源不应注入标签: %s", html)
	}

	// 2. 热启用一条 inline JS 和一条禁用的 inline CSS。
	cfg.CustomAssets = []models.CustomAssetItem{
		{Name: "inline.js", Kind: models.CustomAssetKindInline, Content: "window.inlineJS = 1;", Enabled: true, AssetType: models.CustomAssetTypeJS},
		{Name: "off.css", Kind: models.CustomAssetKindInline, Content: "body { display: none; }", Enabled: false, AssetType: models.CustomAssetTypeCSS},
	}
	if err := s.Apply(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	html = getBody("/web/index.html")
	if !strings.Contains(html, constant.Route_CustomJs) || strings.Contains(html, constant.Route_CustomCss) {
		t.Fatalf("仅启用 JS 时 index.html 注入不符合预期: %s", html)
	}
	if js := getBody(constant.Route_CustomJs); !strings.Contains(js, "window.inlineJS = 1;") {
		t.Fatalf("custom.js 缺少 inline 内容: %s", js)
	}
	if css := getBody(constant.Route_CustomCss); strings.TrimSpace(css) != "" {
		t.Fatalf("禁用 CSS 不应输出内容: %q", css)
	}

	// 3. 热切换：关闭 inline JS，新增 URL JS 与 URL CSS。
	cfg.CustomAssets = []models.CustomAssetItem{
		{Name: "inline.js", Kind: models.CustomAssetKindInline, Content: "window.inlineJS = 1;", Enabled: false, AssetType: models.CustomAssetTypeJS},
		{Name: "remote.js", Kind: models.CustomAssetKindURL, Content: remoteAsset.URL + "/remote.js", Enabled: true, AssetType: models.CustomAssetTypeJS},
		{Name: "remote.css", Kind: models.CustomAssetKindURL, Content: remoteAsset.URL + "/remote.css", Enabled: true, AssetType: models.CustomAssetTypeCSS},
	}
	if err := s.Apply(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	html = getBody("/web/index.html")
	if !strings.Contains(html, constant.Route_CustomJs) || !strings.Contains(html, constant.Route_CustomCss) {
		t.Fatalf("同时启用 JS/CSS 时 index.html 缺少标签: %s", html)
	}
	js := getBody(constant.Route_CustomJs)
	if strings.Contains(js, "window.inlineJS = 1;") || !strings.Contains(js, "window.remoteJS = 1;") {
		t.Fatalf("custom.js 未热切换至新快照: %s", js)
	}
	if css := getBody(constant.Route_CustomCss); !strings.Contains(css, "background: #111;") {
		t.Fatalf("custom.css 未热加载远程样式: %s", css)
	}

	// 4. 移除全部 JS，仅保留 inline CSS：下一次 index.html 立即移除 script 标签。
	cfg.CustomAssets = []models.CustomAssetItem{
		{Name: "only.css", Kind: models.CustomAssetKindInline, Content: "body { color: #eee; }", Enabled: true, AssetType: models.CustomAssetTypeCSS},
	}
	if err := s.Apply(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	html = getBody("/web/index.html")
	if strings.Contains(html, constant.Route_CustomJs) || !strings.Contains(html, constant.Route_CustomCss) {
		t.Fatalf("移除 JS 后 index.html 未立即更新: %s", html)
	}

	// 5. 全程不得在磁盘创建 custom-js / custom-css 目录。
	for _, subdir := range []string{"custom-js", "custom-css"} {
		if _, err := os.Stat(filepath.Join(config.BasePath, subdir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("不应再创建磁盘目录 %s: err=%v", subdir, err)
		}
	}
}

func TestServiceHTTPSReloadsRenewedCertificateWithoutSNI(t *testing.T) {
	serviceConfig(t)
	makeCert := func(cn string, serial int64) ([]byte, []byte, *x509.Certificate) {
		t.Helper()
		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		keyDER, err := x509.MarshalECPrivateKey(priv)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
			parsed
	}

	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")

	// 初始证书缺失时必须保持既有精确错误文案。
	badSvc := NewService(Options{
		HTTPSAddress:    "127.0.0.1:0",
		CertificateFile: certFile,
		KeyFile:         keyFile,
	})
	t.Cleanup(func() { _ = badSvc.Stop(context.Background()) })
	if err := badSvc.Apply(t.Context(), Configuration{Enabled: true, URL: "http://127.0.0.1:8096", APIKey: "k"}); err == nil ||
		err.Error() != "Emby 302 证书或私钥无法读取，请检查后再次保存" {
		t.Fatalf("缺失证书错误文案改变: %v", err)
	}

	cert1, key1, parsed1 := makeCert("emby302-v1", 101)
	cert2, key2, parsed2 := makeCert("emby302-v2-renewed", 202)
	baseTime := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
	if err := os.WriteFile(certFile, cert1, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, key1, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(certFile, baseTime, baseTime)
	_ = os.Chtimes(keyFile, baseTime, baseTime)

	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	httpsAddr := socket.Addr().String()
	s := NewService(Options{
		HTTPSAddress:    httpsAddr,
		CertificateFile: certFile,
		KeyFile:         keyFile,
		Listen:          func(_, _ string) (net.Listener, error) { return socket, nil },
	})
	s.certReloaderOptions = []proxyhttp.CertReloaderOption{proxyhttp.WithCheckInterval(0)}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := s.Apply(t.Context(), Configuration{Enabled: true, URL: "http://127.0.0.1:8096", APIKey: "key"}); err != nil {
		t.Fatal(err)
	}

	dialCert := func() *x509.Certificate {
		t.Helper()
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", httpsAddr, &tls.Config{
			InsecureSkipVerify: true,
			ServerName:         "",
		})
		if err != nil {
			t.Fatalf("无 SNI 连接失败: %v", err)
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0]
	}

	if got := dialCert(); !got.Equal(parsed1) {
		t.Fatalf("初始证书不匹配: got CN=%q", got.Subject.CommonName)
	}

	// 磁盘续签替换为 v2 证书后，无需重启即可在无 SNI 连接上生效。
	if err := os.WriteFile(certFile, cert2, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, key2, 0o600); err != nil {
		t.Fatal(err)
	}
	nextTime := baseTime.Add(time.Minute)
	if err := os.Chtimes(certFile, nextTime, nextTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(keyFile, nextTime, nextTime); err != nil {
		t.Fatal(err)
	}

	if got := dialCert(); !got.Equal(parsed2) {
		t.Fatalf("Emby 302 HTTPS 未热重载续签后的证书: got CN=%q", got.Subject.CommonName)
	}
}

func TestPerSessionCustomAssetsIsolatesTLSPolicyAcrossHotApply(t *testing.T) {
	serviceConfig(t)
	var hits atomic.Int32
	tlsAsset := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "window.selfSignedAsset = true;")
	}))
	defer tlsAsset.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer origin.Close()

	s, base := listeningService(t, Options{})
	cfg := Configuration{
		Enabled:      true,
		URL:          origin.URL,
		APIKey:       "key",
		ProxyOptions: models.EmbyProxyOptions{InsecureSkipVerify: true},
		CustomAssets: []models.CustomAssetItem{
			{
				Name:      "tls.js",
				Kind:      models.CustomAssetKindURL,
				Content:   tlsAsset.URL + "/tls.js",
				Enabled:   true,
				AssetType: models.CustomAssetTypeJS,
			},
		},
	}
	if err := s.Apply(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}

	getCustomJS := func() string {
		t.Helper()
		resp, err := (&http.Client{Timeout: 3 * time.Second}).Get(base + constant.Route_CustomJs)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET custom.js = %d %q err=%v", resp.StatusCode, body, err)
		}
		return string(body)
	}

	if body := getCustomJS(); !strings.Contains(body, "window.selfSignedAsset = true;") {
		t.Fatalf("InsecureSkipVerify=true 时应加载自签名远程 JS: %q", body)
	}
	if hits.Load() != 1 {
		t.Fatalf("首次加载应命中远端 1 次，实际=%d", hits.Load())
	}

	// 热切换回严格 TLS 校验后，新会话必须拥有独立 CustomAssetsStore，不得复用旧会话缓存的自签名远程脚本。
	cfg.ProxyOptions.InsecureSkipVerify = false
	if err := s.Apply(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if body := getCustomJS(); strings.Contains(body, "window.selfSignedAsset = true;") {
		t.Fatalf("切换至 InsecureSkipVerify=false 后不应复用旧会话缓存的自签名脚本: %q", body)
	}
}
