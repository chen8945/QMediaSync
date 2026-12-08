package helpers

import (
	"context"
	"errors"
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

	"qmediasync/internal/github"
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
	t.Cleanup(func() { AppLogger = oldLogger })
	for _, operation := range []string{"read", "file", "progress", "post", "head"} {
		for _, scenario := range []string{"success", "error", "redirect", "redirect_error"} {
			t.Run(operation+"/"+scenario, func(t *testing.T) {
				closed := make(chan struct{}, 4)
				requests := make(chan *http.Request, 4)
				var server *httptest.Server
				server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests <- r.Clone(context.Background())
					if strings.HasPrefix(scenario, "redirect") && r.URL.Path == "/start" {
						w.Header().Set("Location", server.URL+"/final")
						w.WriteHeader(http.StatusFound)
					} else if strings.HasSuffix(scenario, "error") {
						w.WriteHeader(http.StatusBadGateway)
					}
					_, _ = io.WriteString(w, "content")
				}))
				server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
					if state == http.StateClosed {
						closed <- struct{}{}
					}
				}
				server.Start()
				defer server.Close()
				target := server.URL + "/start"
				filename := filepath.Join(t.TempDir(), "download")
				var err error
				var content []byte
				switch operation {
				case "read":
					content, err = ReadFromUrl(target, "test-agent")
				case "file":
					err = DownloadFile(target, filename, "test-agent")
				case "progress":
					err = DownloadFileWithProgress(context.Background(), "", target, filename, "test-agent", nil)
				case "post":
					err = PostUrl(target)
				case "head":
					_, err = TestURLConnection("", target, 2)
				}
				wantError := strings.HasSuffix(scenario, "error") && operation != "post"
				if (err != nil) != wantError {
					t.Fatalf("error = %v, want error %t", err, wantError)
				}
				if err == nil {
					if operation == "file" || operation == "progress" {
						content, err = os.ReadFile(filename)
						if err != nil {
							t.Fatal(err)
						}
					}
					if operation == "read" || operation == "file" || operation == "progress" {
						if string(content) != "content" {
							t.Fatalf("content = %q", content)
						}
					}
				}
				wantRequests := 1
				if strings.HasPrefix(scenario, "redirect") && operation != "post" {
					wantRequests = 2
				}
				for range wantRequests {
					select {
					case request := <-requests:
						if operation == "read" || operation == "file" || operation == "progress" {
							if got := request.UserAgent(); got != "test-agent" {
								t.Fatalf("UA = %q", got)
							}
						}
					default:
						t.Fatal("missing upstream request")
					}
				}
				wantConnections := 1
				if strings.HasPrefix(scenario, "redirect") && (operation == "read" || operation == "file") {
					wantConnections = 2
				}
				for range wantConnections {
					select {
					case <-closed:
					case <-time.After(2 * time.Second):
						t.Fatal("private transport retained a connection after returning")
					}
				}
			})
		}
	}
}

type netTestRoundTripFunc func(*http.Request) (*http.Response, error)

func (f netTestRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestGithubUsesRewriteMirrorURL(t *testing.T) {
	oldLogger := AppLogger
	oldTransport := http.DefaultTransport
	AppLogger = &QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		AppLogger = oldLogger
		http.DefaultTransport = oldTransport
		github.InitManager("")
	})

	github.InitManager("")
	http.DefaultTransport = netTestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "api.github.com" {
			return nil, errors.New("direct blocked")
		}
		if req.URL.Host == "gh.llkk.cc" && strings.HasPrefix(req.URL.Path, "/https://api.github.com/") {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("[]")), Request: req}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	})

	official := "https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/QMediaSync_linux_x86_64.tar.gz"
	connType, rewritten := TestGithub(official, "")
	if connType != github.ConnectionTypeGitHubProxy {
		t.Fatalf("connType = %s, want %s", connType, github.ConnectionTypeGitHubProxy)
	}
	want := "https://gh.llkk.cc/" + official
	if rewritten != want {
		t.Fatalf("rewritten = %q, want %q", rewritten, want)
	}

	// 非官方 URL 不得被镜像重写。
	connType, badResult := TestGithub("https://evil.example.com/payload.tar.gz", "")
	if connType != github.ConnectionTypeFailed || badResult != "failed" {
		t.Fatalf("非官方 URL 应当失败：connType=%s result=%q", connType, badResult)
	}
}

func TestDownloadFileUsesOutboundProxyAndBoundedStreaming(t *testing.T) {
	oldLogger := AppLogger
	oldLimit := maxDownloadFileBytes
	AppLogger = &QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		AppLogger = oldLogger
		maxDownloadFileBytes = oldLimit
		github.InitManager("")
	})

	t.Run("使用全局出站代理下载", func(t *testing.T) {
		var proxied atomic.Int32
		proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxied.Add(1)
			_, _ = io.WriteString(w, "poster-bytes")
		}))
		defer proxyServer.Close()

		github.InitManager(proxyServer.URL)
		dst := filepath.Join(t.TempDir(), "nested", "poster.jpg")
		if err := DownloadFile("http://tmdb-image.invalid/poster.jpg", dst, "test-agent"); err != nil {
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

		github.InitManager("socks4://127.0.0.1:1080")
		dst := filepath.Join(t.TempDir(), "poster.jpg")
		if err := DownloadFile(srv.URL, dst, "test-agent"); err == nil {
			t.Fatal("无效代理应当拒绝下载")
		}
		if directHits.Load() != 0 {
			t.Fatal("无效代理不得退化直连")
		}
	})

	t.Run("超出大小限制中止并清理临时文件", func(t *testing.T) {
		github.InitManager("")
		maxDownloadFileBytes = 8
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "0123456789abcdef")
		}))
		defer srv.Close()

		dir := t.TempDir()
		dst := filepath.Join(dir, "too-large.jpg")
		if err := DownloadFile(srv.URL, dst, "test-agent"); err == nil {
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

func TestDownloadFileStreamContextModes(t *testing.T) {
	oldLogger := AppLogger
	AppLogger = &QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { AppLogger = oldLogger })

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
