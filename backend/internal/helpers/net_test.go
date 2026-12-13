package helpers

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestURLFileName(t *testing.T) {
	for _, tt := range []struct {
		name string
		url  string
		want string
	}{
		{name: "解码中文文件名", url: "https://cdn.test/%E5%BD%B1%E7%89%87%20S01E01.mkv?t=123&k=signature", want: "影片 S01E01.mkv"},
		{name: "加号和百分号只按路径解码一次", url: "https://cdn.test/a+b%2520%25.mp4?k=a%2Bb", want: "a+b%20%.mp4"},
		{name: "转义的分隔符属于文件名", url: "https://cdn.test/videos/a%2Fb.mkv", want: "a/b.mkv"},
		{name: "不把查询参数当文件名", url: "https://cdn.test/?path=movie.mkv"},
		{name: "没有路径", url: "https://cdn.test"},
		{name: "目录路径", url: "https://cdn.test/videos/"},
		{name: "非法转义不回显原链接", url: "https://user:password@cdn.test/%zz?k=signature"},
		{name: "空地址"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := URLFileName(tt.url); got != tt.want {
				t.Fatalf("文件名 = %q，期望 %q", got, tt.want)
			}
		})
	}
}

func TestPrivateHTTPHelpersCloseConnections(t *testing.T) {
	oldLogger := AppLogger
	AppLogger = &QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		AppLogger = oldLogger
		directHTTPTransport.CloseIdleConnections()
	})

	t.Run("pooled_direct_transport_reuses_connections", func(t *testing.T) {
		for _, operation := range []string{"read", "stream", "file"} {
			t.Run(operation, func(t *testing.T) {
				var newConns atomic.Int32
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.UserAgent() != "test-agent" {
						t.Errorf("UA = %q, want test-agent", r.UserAgent())
					}
					_, _ = io.WriteString(w, "content")
				}))
				server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
					if state == http.StateNew {
						newConns.Add(1)
					}
				}
				server.Start()
				defer func() {
					directHTTPTransport.CloseIdleConnections()
					server.Close()
				}()

				target := server.URL + "/item"
				for i := range 2 {
					switch operation {
					case "read":
						got, err := ReadFromUrlContext(context.Background(), target, "test-agent")
						if err != nil || string(got) != "content" {
							t.Fatalf("call %d ReadFromUrlContext = (%q, %v)", i, got, err)
						}
					case "stream":
						var got []byte
						err := DownloadFileStreamContext(context.Background(), target, "test-agent", func(r io.Reader) error {
							var rerr error
							got, rerr = io.ReadAll(r)
							return rerr
						})
						if err != nil || string(got) != "content" {
							t.Fatalf("call %d DownloadFileStreamContext = (%q, %v)", i, got, err)
						}
					case "file":
						dst := filepath.Join(t.TempDir(), fmt.Sprintf("download-%d", i))
						if err := DownloadFileWithProxy(context.Background(), "", target, dst, "test-agent"); err != nil {
							t.Fatalf("call %d DownloadFileWithProxy err = %v", i, err)
						}
						got, err := os.ReadFile(dst)
						if err != nil || string(got) != "content" {
							t.Fatalf("call %d file content = (%q, %v)", i, got, err)
						}
					}
				}
				if got := newConns.Load(); got != 1 {
					t.Fatalf("pooled direct transport opened %d connections for 2 sequential calls, want 1", got)
				}
			})
		}
	})

	t.Run("proxied_download_closes_private_transport", func(t *testing.T) {
		for _, scenario := range []string{"success", "error", "redirect", "redirect_error"} {
			t.Run(scenario, func(t *testing.T) {
				closed := make(chan struct{}, 4)
				requests := make(chan *http.Request, 4)
				proxyServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests <- r.Clone(context.Background())
					if strings.HasPrefix(scenario, "redirect") && r.URL.Path == "/start" {
						w.Header().Set("Location", "http://origin.invalid/final")
						w.WriteHeader(http.StatusFound)
						return
					}
					if strings.HasSuffix(scenario, "error") {
						w.WriteHeader(http.StatusBadGateway)
						_, _ = io.WriteString(w, "upstream error")
						return
					}
					_, _ = io.WriteString(w, "content")
				}))
				proxyServer.Config.ConnState = func(_ net.Conn, state http.ConnState) {
					if state == http.StateClosed {
						closed <- struct{}{}
					}
				}
				proxyServer.Start()
				defer proxyServer.Close()

				filename := filepath.Join(t.TempDir(), "download")
				err := DownloadFileWithProxy(context.Background(), proxyServer.URL, "http://origin.invalid/start", filename, "test-agent")
				wantError := strings.HasSuffix(scenario, "error")
				if (err != nil) != wantError {
					t.Fatalf("error = %v, want error %t", err, wantError)
				}
				if err == nil {
					content, readErr := os.ReadFile(filename)
					if readErr != nil || string(content) != "content" {
						t.Fatalf("content = (%q, %v)", content, readErr)
					}
				}

				wantRequests := 1
				if strings.HasPrefix(scenario, "redirect") {
					wantRequests = 2
				}
				for range wantRequests {
					select {
					case req := <-requests:
						if got := req.UserAgent(); got != "test-agent" {
							t.Fatalf("UA = %q, want test-agent", got)
						}
					default:
						t.Fatal("missing proxied request")
					}
				}

				select {
				case <-closed:
				case <-time.After(2 * time.Second):
					t.Fatal("private proxy transport retained a connection after returning")
				}
			})
		}
	})
}

func TestDownloadFileWithProxyUsesOutboundProxyAndBoundedStreaming(t *testing.T) {
	oldLogger := AppLogger
	oldLimit := maxDownloadFileBytes
	AppLogger = &QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		AppLogger = oldLogger
		maxDownloadFileBytes = oldLimit
		directHTTPTransport.CloseIdleConnections()
	})

	t.Run("使用指定出站代理下载", func(t *testing.T) {
		var proxied atomic.Int32
		proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxied.Add(1)
			_, _ = io.WriteString(w, "poster-bytes")
		}))
		defer proxyServer.Close()

		dst := filepath.Join(t.TempDir(), "nested", "poster.jpg")
		if err := DownloadFileWithProxy(context.Background(), proxyServer.URL, "http://tmdb-image.invalid/poster.jpg", dst, "test-agent"); err != nil {
			t.Fatalf("经代理下载失败：%v", err)
		}
		if proxied.Load() != 1 {
			t.Fatalf("代理请求次数 = %d，期望 1", proxied.Load())
		}
		got, err := os.ReadFile(dst)
		if err != nil || string(got) != "poster-bytes" {
			t.Fatalf("下载内容 = %q, err=%v", got, err)
		}
	})

	t.Run("无效出站代理不退化直连", func(t *testing.T) {
		var directHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			directHits.Add(1)
			_, _ = io.WriteString(w, "unexpected-direct")
		}))
		defer srv.Close()

		dst := filepath.Join(t.TempDir(), "poster.jpg")
		if err := DownloadFileWithProxy(context.Background(), "socks4://127.0.0.1:1080", srv.URL, dst, "test-agent"); err == nil {
			t.Fatal("无效代理应当拒绝下载")
		}
		if directHits.Load() != 0 {
			t.Fatal("无效代理不得退化直连")
		}
	})

	t.Run("超出大小限制中止并清理临时文件", func(t *testing.T) {
		maxDownloadFileBytes = 8
		for _, chunked := range []bool{false, true} {
			name := "declared"
			if chunked {
				name = "chunked"
			}
			t.Run(name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if chunked {
						w.(http.Flusher).Flush()
					}
					_, _ = io.WriteString(w, "0123456789abcdef")
				}))
				defer srv.Close()

				dir := t.TempDir()
				dst := filepath.Join(dir, "too-large.jpg")
				if err := DownloadFileWithProxy(context.Background(), "", srv.URL, dst, "test-agent"); err == nil {
					t.Fatal("超出大小限制应当失败")
				}
				if _, err := os.Stat(dst); !os.IsNotExist(err) {
					t.Fatalf("失败时不应落地目标文件，stat err=%v", err)
				}
				if temps, _ := filepath.Glob(filepath.Join(dir, ".qms-download-*")); len(temps) != 0 {
					t.Fatalf("临时文件未清理：%v", temps)
				}
			})
		}
	})
}

func TestDownloadFileStreamContextModes(t *testing.T) {
	oldLogger := AppLogger
	AppLogger = &QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		AppLogger = oldLogger
		directHTTPTransport.CloseIdleConnections()
	})

	for _, mode := range []string{"status", "truncated", "chunked", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.UserAgent() != "metadata-test" {
					t.Error("missing UA")
				}
				if mode == "status" {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				if mode == "truncated" {
					w.Header().Set("Content-Length", "20")
					_, _ = io.WriteString(w, "short")
					return
				}
				if mode == "redirect" && r.URL.Path == "/" {
					http.Redirect(w, r, "http://"+r.Host+"/file", http.StatusFound)
					return
				}
				w.(http.Flusher).Flush()
				_, _ = io.WriteString(w, "new")
			}))
			defer server.Close()
			var got string
			err := DownloadFileStreamContext(context.Background(), server.URL, "metadata-test", func(r io.Reader) error {
				b, readErr := io.ReadAll(r)
				if readErr != nil {
					return readErr
				}
				got = string(b)
				return nil
			})
			success := mode == "chunked" || mode == "redirect"
			if (err == nil) != success {
				t.Fatalf("err=%v", err)
			}
			if success && got != "new" {
				t.Fatalf("got %q, want %q", got, "new")
			}
		})
	}
}

func TestDownloadRedirectCodesAndBounds(t *testing.T) {
	oldLogger := AppLogger
	AppLogger = &QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		AppLogger = oldLogger
		directHTTPTransport.CloseIdleConnections()
	})

	codes := []int{
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
	}

	for _, code := range codes {
		t.Run(fmt.Sprintf("status_%d", code), func(t *testing.T) {
			var hopCount atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.UserAgent() != "redirect-ua" {
					t.Errorf("redirect hop UA = %q, want redirect-ua", r.UserAgent())
				}
				hopCount.Add(1)
				if r.URL.Path == "/start" {
					w.Header().Set("Location", "/final")
					w.WriteHeader(code)
					return
				}
				_, _ = io.WriteString(w, "redirect-ok")
			}))
			defer server.Close()

			var streamed string
			err := DownloadFileStreamWithLimitContext(context.Background(), server.URL+"/start", "redirect-ua", 64, func(r io.Reader) error {
				b, rerr := io.ReadAll(r)
				if rerr != nil {
					return rerr
				}
				streamed = string(b)
				return nil
			})
			if err != nil || streamed != "redirect-ok" {
				t.Fatalf("DownloadFileStreamWithLimitContext(%d) = (%q, %v)", code, streamed, err)
			}

			body, err := ReadFromUrlContext(context.Background(), server.URL+"/start", "redirect-ua")
			if err != nil || string(body) != "redirect-ok" {
				t.Fatalf("ReadFromUrlContext(%d) = (%q, %v)", code, body, err)
			}
			if hopCount.Load() != 4 {
				t.Fatalf("hopCount = %d, want 4", hopCount.Load())
			}
		})
	}

	t.Run("too_many_redirects_rejected", func(t *testing.T) {
		var hops atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := hops.Add(1)
			w.Header().Set("Location", fmt.Sprintf("/hop-%d", n))
			w.WriteHeader(http.StatusFound)
		}))
		defer server.Close()

		err := DownloadFileStreamWithLimitContext(context.Background(), server.URL+"/hop-0", "redirect-ua", 64, func(r io.Reader) error {
			_, rerr := io.ReadAll(r)
			return rerr
		})
		if err == nil || !strings.Contains(err.Error(), "重定向次数超过上限") {
			t.Fatalf("expected bounded redirect error, got %v", err)
		}
		if hops.Load() > maxHTTPDownloadRedirects+1 {
			t.Fatalf("redirect hops = %d, exceeded bound %d", hops.Load(), maxHTTPDownloadRedirects)
		}
	})
}

func TestDirectDownloadsIgnoreEnvProxy(t *testing.T) {
	oldLogger := AppLogger
	AppLogger = &QLogger{Logger: log.New(io.Discard, "", 0)}
	oldDial := directHTTPTransport.DialContext
	t.Cleanup(func() {
		AppLogger = oldLogger
		directHTTPTransport.DialContext = oldDial
		directHTTPTransport.CloseIdleConnections()
	})

	if directHTTPTransport.Proxy != nil {
		t.Fatal("directHTTPTransport.Proxy must be nil to isolate from HTTP_PROXY/HTTPS_PROXY")
	}

	var trapHits atomic.Int32
	trapProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trapHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer trapProxy.Close()

	t.Setenv("HTTP_PROXY", trapProxy.URL)
	t.Setenv("HTTPS_PROXY", trapProxy.URL)
	t.Setenv("http_proxy", trapProxy.URL)
	t.Setenv("https_proxy", trapProxy.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	var originHits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originHits.Add(1)
		_, _ = io.WriteString(w, "direct-payload")
	}))
	defer origin.Close()

	dialer := &net.Dialer{Timeout: 2 * time.Second}
	directHTTPTransport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == "direct-only.example.test:80" {
			return dialer.DialContext(ctx, network, origin.Listener.Addr().String())
		}
		return oldDial(ctx, network, addr)
	}

	target := "http://direct-only.example.test/meta.nfo"

	body, err := ReadFromUrlContext(context.Background(), target, "direct-test")
	if err != nil || string(body) != "direct-payload" {
		t.Fatalf("ReadFromUrlContext = (%q, %v)", body, err)
	}

	var streamed string
	err = DownloadFileStreamWithLimitContext(context.Background(), target, "direct-test", 64, func(r io.Reader) error {
		b, rerr := io.ReadAll(r)
		if rerr != nil {
			return rerr
		}
		streamed = string(b)
		return nil
	})
	if err != nil || streamed != "direct-payload" {
		t.Fatalf("DownloadFileStreamWithLimitContext = (%q, %v)", streamed, err)
	}

	dst := filepath.Join(t.TempDir(), "meta.nfo")
	if err := DownloadFileWithProxy(context.Background(), "", target, dst, "direct-test"); err != nil {
		t.Fatalf("DownloadFileWithProxy direct err = %v", err)
	}
	if trapHits.Load() != 0 {
		t.Fatalf("direct download hit env proxy %d times, want 0", trapHits.Load())
	}
	if originHits.Load() != 3 {
		t.Fatalf("originHits = %d, want 3", originHits.Load())
	}
}

func TestDownloadFileStreamWithLimitContextAndReadFromUrlBounds(t *testing.T) {
	oldLogger := AppLogger
	oldDownloadLimit := maxDownloadFileBytes
	oldReadLimit := maxReadFromURLBytes
	AppLogger = &QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		AppLogger = oldLogger
		maxDownloadFileBytes = oldDownloadLimit
		maxReadFromURLBytes = oldReadLimit
		directHTTPTransport.CloseIdleConnections()
	})

	t.Run("stream_explicit_limit", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			limit    int64
			payload  string
			chunked  bool
			wantFail bool
		}{
			{name: "zero_limit_empty_passes", limit: 0, payload: "", wantFail: false},
			{name: "zero_limit_one_byte_fails_declared", limit: 0, payload: "x", wantFail: true},
			{name: "zero_limit_one_byte_fails_chunked", limit: 0, payload: "x", chunked: true, wantFail: true},
			{name: "exact_limit_passes_declared", limit: 8, payload: "12345678", wantFail: false},
			{name: "exact_limit_passes_chunked", limit: 8, payload: "12345678", chunked: true, wantFail: false},
			{name: "limit_plus_one_fails_declared", limit: 8, payload: "123456789", wantFail: true},
			{name: "limit_plus_one_fails_chunked", limit: 8, payload: "123456789", chunked: true, wantFail: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if tc.chunked {
						w.(http.Flusher).Flush()
					}
					_, _ = io.WriteString(w, tc.payload)
				}))
				defer srv.Close()

				var got bytes.Buffer
				err := DownloadFileStreamWithLimitContext(context.Background(), srv.URL, "limit-test", tc.limit, func(r io.Reader) error {
					_, copyErr := io.Copy(&got, r)
					return copyErr
				})
				if (err != nil) != tc.wantFail {
					t.Fatalf("err = %v, wantFail = %v", err, tc.wantFail)
				}
				if !tc.wantFail && got.String() != tc.payload {
					t.Fatalf("got = %q, want %q", got.String(), tc.payload)
				}
			})
		}
	})

	t.Run("stream_negative_limit_uses_default_cap", func(t *testing.T) {
		maxDownloadFileBytes = 6
		for _, tc := range []struct {
			name     string
			payload  string
			wantFail bool
		}{
			{name: "exact_default_passes", payload: "123456", wantFail: false},
			{name: "default_plus_one_fails", payload: "1234567", wantFail: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.(http.Flusher).Flush()
					_, _ = io.WriteString(w, tc.payload)
				}))
				defer srv.Close()

				var got []byte
				err := DownloadFileStreamContext(context.Background(), srv.URL, "default-limit", func(r io.Reader) error {
					var rerr error
					got, rerr = io.ReadAll(r)
					return rerr
				})
				if (err != nil) != tc.wantFail {
					t.Fatalf("err = %v, wantFail = %v", err, tc.wantFail)
				}
				if !tc.wantFail && string(got) != tc.payload {
					t.Fatalf("got = %q, want %q", got, tc.payload)
				}
			})
		}
	})

	t.Run("read_from_url_enforces_cap", func(t *testing.T) {
		maxReadFromURLBytes = 8
		for _, tc := range []struct {
			name     string
			payload  string
			chunked  bool
			wantFail bool
		}{
			{name: "exact_passes", payload: "abcdefgh", wantFail: false},
			{name: "oversize_declared_fails", payload: "abcdefghi", wantFail: true},
			{name: "oversize_chunked_fails", payload: "abcdefghi", chunked: true, wantFail: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if tc.chunked {
						w.(http.Flusher).Flush()
					}
					_, _ = io.WriteString(w, tc.payload)
				}))
				defer srv.Close()

				got, err := ReadFromUrlContext(context.Background(), srv.URL, "read-limit")
				if (err != nil) != tc.wantFail {
					t.Fatalf("err = %v, wantFail = %v", err, tc.wantFail)
				}
				if !tc.wantFail && string(got) != tc.payload {
					t.Fatalf("got = %q, want %q", got, tc.payload)
				}
			})
		}
	})
}

func TestDownloadSanitizedLogsAndErrors(t *testing.T) {
	t.Cleanup(func() { directHTTPTransport.CloseIdleConnections() })

	const (
		signedToken   = "access_token_secret_987654"
		signedKey     = "signed_k_secret_456789"
		redirectToken = "redirect_sig_secret_123456"
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect-ok":
			w.Header().Set("Location", fmt.Sprintf("http://%s/final.nfo?sig=%s", r.Host, redirectToken))
			w.WriteHeader(http.StatusFound)
		case "/final.nfo":
			_, _ = io.WriteString(w, "ok")
		case "/bad-status":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	signedRedirectURL := fmt.Sprintf("%s/redirect-ok?access_token=%s&k=%s", server.URL, signedToken, signedKey)
	signedErrorURL := fmt.Sprintf("%s/bad-status?access_token=%s&k=%s", server.URL, signedToken, signedKey)

	t.Run("redirect_not_logged_at_info_and_query_stripped_at_debug", func(t *testing.T) {
		useTestLogLevel(t, LogLevelInfo)
		infoBuf := captureAppLogger(t)

		if _, err := ReadFromUrlContext(context.Background(), signedRedirectURL, "sanitize-test"); err != nil {
			t.Fatalf("ReadFromUrlContext err = %v", err)
		}
		if err := DownloadFileStreamWithLimitContext(context.Background(), signedRedirectURL, "sanitize-test", 64, func(r io.Reader) error {
			_, rerr := io.ReadAll(r)
			return rerr
		}); err != nil {
			t.Fatalf("DownloadFileStreamWithLimitContext err = %v", err)
		}
		dst := filepath.Join(t.TempDir(), "final.nfo")
		if err := DownloadFileWithProxy(context.Background(), "", signedRedirectURL, dst, "sanitize-test"); err != nil {
			t.Fatalf("DownloadFileWithProxy err = %v", err)
		}

		infoLogs := infoBuf.String()
		if strings.Contains(infoLogs, "重定向") {
			t.Fatalf("重定向日志不应在 INFO 级别输出：%s", infoLogs)
		}
		for _, secret := range []string{signedToken, signedKey, redirectToken} {
			if strings.Contains(infoLogs, secret) {
				t.Fatalf("INFO 日志泄露签名参数 %q：%s", secret, infoLogs)
			}
		}

		useTestLogLevel(t, LogLevelDebug)
		debugBuf := captureAppLogger(t)
		if _, err := ReadFromUrlContext(context.Background(), signedRedirectURL, "sanitize-test"); err != nil {
			t.Fatalf("ReadFromUrlContext debug err = %v", err)
		}
		debugLogs := debugBuf.String()
		if !strings.Contains(debugLogs, "跟随 302 重定向") || !strings.Contains(debugLogs, "/redirect-ok ->") || !strings.Contains(debugLogs, "/final.nfo") {
			t.Fatalf("DEBUG 级别应记录脱敏后的重定向路径：%s", debugLogs)
		}
		for _, secret := range []string{signedToken, signedKey, redirectToken} {
			if strings.Contains(debugLogs, secret) {
				t.Fatalf("DEBUG 日志泄露签名参数 %q：%s", secret, debugLogs)
			}
		}
	})

	t.Run("errors_strip_signed_query_and_credentials", func(t *testing.T) {
		useTestLogLevel(t, LogLevelInfo)
		buf := captureAppLogger(t)

		_, err1 := ReadFromUrlContext(context.Background(), signedErrorURL, "sanitize-test")
		if err1 == nil {
			t.Fatal("expected HTTP 403 error")
		}
		err2 := DownloadFileStreamWithLimitContext(context.Background(), "http://alice:pwsecret99@127.0.0.1:1/file.nfo?access_token="+signedToken, "sanitize-test", 64, func(r io.Reader) error {
			return nil
		})
		if err2 == nil {
			t.Fatal("expected dial error")
		}

		combined := err1.Error() + "\n" + err2.Error() + "\n" + buf.String()
		for _, secret := range []string{signedToken, signedKey, "pwsecret99", "alice:"} {
			if strings.Contains(combined, secret) {
				t.Fatalf("错误或日志泄露敏感信息 %q：%s", secret, combined)
			}
		}
	})
}
