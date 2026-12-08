package fnosproxy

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

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/playback"
)

func TestCompatibleAndNativePlaybackUseInProcessDirectLinkWithoutMainHandler(t *testing.T) {
	now := time.Now()
	root := t.TempDir()
	strm115 := filepath.Join(root, "movie115.strm")
	strmOL := filepath.Join(root, "movieol.strm")
	strmBD := filepath.Join(root, "moviebd.strm")
	raw115 := "http://private-qms:12333/115/newurl?pickcode=pick115&userid=u115&force=1"
	rawOL := "http://private-qms:12333/openlist/url?account_id=3&path=%2Fmovies%2Fdemo.mkv"
	rawBD := "http://private-qms:12333/baidupan/url/demo.mkv?pickcode=987654&userid=ubd"
	for path, content := range map[string]string{strm115: raw115, strmOL: rawOL, strmBD: rawBD} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var mainHandlerCalls atomic.Int32
	var resolve115Calls, resolveOLCalls, resolveBDCalls atomic.Int32
	directSvc := playback.NewDirectLinkService(playback.DirectLinkOptions{
		DisableSharedCache: true,
		Settings:           func() playback.DirectLinkSettings { return playback.DirectLinkSettings{} },
		AccountLoader: func(_ context.Context, req playback.DirectLinkRequest) (*models.Account, error) {
			switch req.SourceType {
			case models.SourceType115:
				return &models.Account{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceType115, UserId: "u115"}, nil
			case models.SourceTypeBaiduPan:
				return &models.Account{BaseModel: models.BaseModel{ID: 2}, SourceType: models.SourceTypeBaiduPan, UserId: "ubd", Token: "bd-secret-tok"}, nil
			case models.SourceTypeOpenList:
				return &models.Account{BaseModel: models.BaseModel{ID: 3}, SourceType: models.SourceTypeOpenList, UserId: "uol"}, nil
			default:
				return nil, playback.ErrDirectLinkAccountNotFound
			}
		},
		Resolve115: func(_ context.Context, _ *models.Account, pickCode, ua string) (string, error) {
			resolve115Calls.Add(1)
			return fmt.Sprintf("https://cdn.115cdn.net/%s.mkv?t=%d&ua=%s", pickCode, now.Add(time.Hour).Unix(), url.QueryEscape(ua)), nil
		},
		ResolveOpenList: func(_ context.Context, _ *models.Account, remotePath string) (string, error) {
			resolveOLCalls.Add(1)
			return "https://openlist.example/d" + remotePath, nil
		},
		ResolveBaiduPan: func(_ context.Context, _ *models.Account, fsID string) (string, error) {
			resolveBDCalls.Add(1)
			return "https://d.pcs.baidu.com/file/" + fsID + "?fid=1", nil
		},
	})
	t.Cleanup(playback.DefaultProxyTickets.Clear)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users/Me":
			_, _ = io.WriteString(w, `{"Id":"user"}`)
		case "/Users/user/Items/item115":
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "item115", "Path": strm115, "MediaSources": []any{map[string]any{"Id": "s115", "Path": strm115}}})
		case "/Users/user/Items/itemol":
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "itemol", "Path": strmOL, "MediaSources": []any{map[string]any{"Id": "sol", "Path": strmOL}}})
		case "/Users/user/Items/itembd":
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "itembd", "Path": strmBD, "MediaSources": []any{map[string]any{"Id": "sbd", "Path": strmBD}}})
		case nativeStreamPath:
			_ = json.NewEncoder(w).Encode(nativeStreamPayload(strm115, raw115))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	_, _, base := startService(t, upstream.URL, Options{
		OutputRoots:  func(context.Context) ([]string, error) { return []string{root}, nil },
		KnownOrigins: func(context.Context) ([]string, error) { return []string{"http://private-qms:12333"}, nil },
		DirectLink:   directSvc,
		MainHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mainHandlerCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}),
	})

	client := noRedirectClient()

	// 1. 兼容协议 115 直链走进程内 DirectLinkService
	req, _ := http.NewRequest(http.MethodGet, base+"/Videos/item115/stream?MediaSourceId=s115&api_key=valid", nil)
	req.Header.Set("User-Agent", "InProcessPlayer/1.0")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "https://cdn.115cdn.net/pick115.mkv?") ||
		!strings.Contains(resp.Header.Get("Location"), "InProcessPlayer") {
		t.Fatalf("115 进程内取链响应异常：status=%d location=%q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// 2. 兼容协议 OpenList 直链走进程内 DirectLinkService
	req, _ = http.NewRequest(http.MethodGet, base+"/Videos/itemol/stream?MediaSourceId=sol&api_key=valid", nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "https://openlist.example/d/movies/demo.mkv" {
		t.Fatalf("OpenList 进程内取链响应异常：status=%d location=%q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// 3. 兼容协议百度网盘签发不透明 ticket 且绝不在 Location 中暴露 access_token
	req, _ = http.NewRequest(http.MethodGet, base+"/Videos/itembd/stream?MediaSourceId=sbd&api_key=valid", nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(loc, "/proxy-115?baidupan=1&ticket=") || strings.Contains(loc, "bd-secret-tok") {
		t.Fatalf("百度网盘进程内票据跳转异常：status=%d location=%q", resp.StatusCode, loc)
	}
	parsedLoc, _ := url.Parse(loc)
	entry, ok := playback.DefaultProxyTickets.Resolve(parsedLoc.Query().Get("ticket"))
	if !ok || !entry.BaiduPan || !strings.Contains(entry.Target, "access_token=bd-secret-tok") {
		t.Fatalf("签发的百度网盘票据未能解析目标：ok=%v entry=%+v", ok, entry)
	}

	// 4. 飞牛原生 POST /v/api/v1/stream 走进程内 DirectLinkService（零 MainHandler 调度）
	nativeReq, _ := http.NewRequest(http.MethodPost, base+nativeStreamPath, strings.NewReader(`{}`))
	nativeReq.Header.Set("Content-Type", "application/json")
	nativeResp, err := client.Do(nativeReq)
	if err != nil {
		t.Fatal(err)
	}
	defer nativeResp.Body.Close()
	var payload map[string]any
	if err := json.NewDecoder(nativeResp.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	quality := payload["data"].(map[string]any)["direct_link_qualities"].([]any)[0].(map[string]any)
	nativeURL, _ := quality["url"].(string)
	if !strings.HasPrefix(nativeURL, "https://cdn.115cdn.net/pick115.mkv?") || !strings.Contains(nativeURL, "Native+Player") {
		t.Fatalf("飞牛原生进程内直链改写异常：%q", nativeURL)
	}

	if mainHandlerCalls.Load() != 0 {
		t.Fatalf("配置 DirectLinkService 后不应再调用 MainHandler，实际调用=%d", mainHandlerCalls.Load())
	}
	if resolve115Calls.Load() != 2 || resolveOLCalls.Load() != 1 || resolveBDCalls.Load() != 1 {
		t.Fatalf("上游调用计数异常：115=%d ol=%d bd=%d", resolve115Calls.Load(), resolveOLCalls.Load(), resolveBDCalls.Load())
	}
}

func TestForwardProxyDelegatesToMainHandlerAndFallbackHandlesTimeoutAndCopyError(t *testing.T) {
	playback.DefaultProxyTickets.Clear()
	t.Cleanup(playback.DefaultProxyTickets.Clear)

	if fnosFallbackProxyTransport == nil || fnosFallbackProxyTransport.ResponseHeaderTimeout != 60*time.Second {
		t.Fatalf("共享回退传输层未正确初始化：%+v", fnosFallbackProxyTransport)
	}

	// 1. MainHandler 非空时，/proxy-115?ticket=... 直接进程内委托 MainHandler，零额外回环。
	ticket, err := playback.DefaultProxyTickets.Issue("https://d.pcs.baidu.com/file/123?access_token=sec", true, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var mainCalls atomic.Int32
	instWithMain := &instance{
		service: newTestService(t, Options{
			MainHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mainCalls.Add(1)
				if r.URL.Path != "/proxy-115" || r.URL.Query().Get("ticket") != ticket {
					t.Errorf("转发到 MainHandler 的路径或票据异常：%s", r.URL.String())
				}
				w.WriteHeader(http.StatusPartialContent)
				_, _ = io.WriteString(w, "from-main-handler")
			}),
		}),
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/proxy-115?baidupan=1&ticket="+url.QueryEscape(ticket), nil)
	instWithMain.forwardProxy(rec, req)
	if mainCalls.Load() != 1 || rec.Code != http.StatusPartialContent || rec.Body.String() != "from-main-handler" {
		t.Fatalf("MainHandler 非空时未直接进程内委托：calls=%d status=%d body=%q", mainCalls.Load(), rec.Code, rec.Body.String())
	}

	// 2. MainHandler == nil 回退模式：上游超时返回 504，流复制中断记录 WARN 日志。
	var logBuf bytes.Buffer
	oldLogger := helpers.AppLogger
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	t.Cleanup(func() { helpers.AppLogger = oldLogger })

	timeoutSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer timeoutSrv.Close()
	timeoutTransport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, timeoutSrv.Listener.Addr().String())
		},
	}
	defer timeoutTransport.CloseIdleConnections()

	instTimeout := &instance{
		service:   newTestService(t, Options{}),
		transport: timeoutTransport,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	timeoutRec := httptest.NewRecorder()
	timeoutReq := httptest.NewRequest(http.MethodGet, "/proxy-115?url="+url.QueryEscape("http://cdn.115cdn.net/slow.mkv"), nil).WithContext(ctx)
	instTimeout.forwardProxy(timeoutRec, timeoutReq)
	if timeoutRec.Code != http.StatusGatewayTimeout {
		t.Fatalf("MainHandler==nil 回退模式超时应返回 504，实际=%d", timeoutRec.Code)
	}

	// 3. 流传输中途断连记录 WARN 日志。
	brokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nabcd")
		_ = buf.Flush()
		_ = conn.Close()
	}))
	defer brokenSrv.Close()
	brokenTransport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, brokenSrv.Listener.Addr().String())
		},
	}
	defer brokenTransport.CloseIdleConnections()

	instBroken := &instance{
		service:   newTestService(t, Options{}),
		transport: brokenTransport,
	}
	brokenRec := httptest.NewRecorder()
	brokenReq := httptest.NewRequest(http.MethodGet, "/proxy-115?url="+url.QueryEscape("http://cdn.115cdn.net/cut.mkv"), nil)
	instBroken.forwardProxy(brokenRec, brokenReq)
	if !strings.Contains(logBuf.String(), "反代网盘下载流传输失败") || !strings.Contains(logBuf.String(), "cdn.115cdn.net") {
		t.Fatalf("io.Copy 中断错误未记录日志：%s", logBuf.String())
	}
}
