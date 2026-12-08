package emby

import (
	"bytes"
	"context"
	"encoding/json"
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
	"qmediasync/internal/proxy/emby302/util/https"
	"qmediasync/internal/proxy/emby302/web/cache"
	"qmediasync/internal/proxy/playback"
)

func TestTransferPlaybackInfoLocalMediaPaths(t *testing.T) {
	for _, tt := range []struct {
		name  string
		path  string
		local bool
	}{
		{"Linux", "/media/movie.mkv", true},
		{"Windows", `D:\media\movie.mkv`, true},
		{"UNC", `\\nas\media\movie.mkv`, true},
		{"SMB", "smb://nas/media/movie.mkv", true},
		{"SMB 大小写", "SmB://nas/media/movie.mkv", true},
		{"正斜杠共享", "//nas/media/movie.mkv", true},
		{"HTTP STRM", "http://qms.test/115/url/movie.mkv?pickcode=test", false},
		{"HTTPS STRM", "https://qms.test/115/newurl?pickcode=test", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, selected := range []struct{ name, query string }{
				{"全部来源", ""},
				{"指定来源", "&MediaSourceId=ms"},
			} {
				t.Run(selected.name, func(t *testing.T) {
					router, _, session := newSTRMRedirectTestRouter(t, tt.path, false)
					config.C.Emby.LocalMediaRoot = "/"
					config.C.VideoPreview = &config.VideoPreview{}
					router.POST("/Items/movie/PlaybackInfo", session.TransferPlaybackInfo)
					rec := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodPost, "/Items/movie/PlaybackInfo?api_key=test"+selected.query, nil)
					router.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						t.Fatalf("PlaybackInfo status=%d body=%q", rec.Code, rec.Body.String())
					}
					var response struct {
						MediaSources []struct {
							Path                string
							DirectStreamURL     string
							TranscodingURL      string
							SupportsTranscoding bool
						}
					}
					if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
						t.Fatal(err)
					}
					if len(response.MediaSources) != 1 {
						t.Fatalf("MediaSources = %v", response.MediaSources)
					}
					source := response.MediaSources[0]
					if source.Path != tt.path || source.SupportsTranscoding != tt.local {
						t.Fatalf("本地分类改变路径或转码能力：source=%+v", source)
					}
					if tt.local {
						if source.DirectStreamURL != "" || source.TranscodingURL != "/origin/transcode" {
							t.Fatalf("本地媒体的播放地址被重写：source=%+v", source)
						}
					} else if source.DirectStreamURL != "/videos/movie/stream?MediaSourceId=ms&api_key=test&Static=true" || source.TranscodingURL != "" {
						t.Fatalf("HTTP STRM 未保留直链处理：source=%+v", source)
					}
				})
			}
		})
	}
}

func TestTransferPlaybackInfoSkipsInternalQMSBaiduPanLoopbackAndRedactsExternalLogs(t *testing.T) {
	playback.DefaultProxyTickets.Clear()
	t.Cleanup(playback.DefaultProxyTickets.Clear)

	var qmsHits atomic.Int32
	fakeQMS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		qmsHits.Add(1)
		w.Header().Set("Location", "/proxy-115?baidupan=1&ticket=should-never-be-minted")
		w.WriteHeader(http.StatusFound)
	}))
	defer fakeQMS.Close()
	fakeQMSURL, err := url.Parse(fakeQMS.URL)
	if err != nil {
		t.Fatal(err)
	}

	var externalHits atomic.Int32
	externalServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		externalHits.Add(1)
		w.Header().Set("Location", "https://d.pcs.baidu.com/file/9988?access_token=ext-secret-tok-123&sign=ext-sig")
		w.WriteHeader(http.StatusFound)
	}))
	defer externalServer.Close()

	oldConfig, oldMode, oldLogger := config.C, gin.Mode(), helpers.AppLogger
	gin.SetMode(gin.TestMode)
	var logBuf bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
	t.Cleanup(func() {
		config.C = oldConfig
		gin.SetMode(oldMode)
		helpers.AppLogger = oldLogger
	})

	runPlaybackInfo := func(t *testing.T, mediaPath string) string {
		t.Helper()
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"MediaSources": []any{map[string]any{
				"Id": "ms", "Path": mediaPath,
			}}})
		}))
		t.Cleanup(origin.Close)

		cacheCfg := &config.Cache{Enable: false, Expired: "1h"}
		_ = cacheCfg.Init()
		config.C = &config.Config{Emby: &config.Emby{Host: origin.URL}, Cache: cacheCfg, VideoPreview: &config.VideoPreview{}}

		client := https.NewClient(https.ClientOptions{})
		t.Cleanup(client.CloseIdleConnections)
		store := cache.NewStore(time.Hour)
		session := NewSession(SessionOptions{
			Origin: origin.URL,
			Client: client,
			Cache:  store.NewScope(),
			TrustedInternalOrigin: func(u *url.URL) ([]string, bool) {
				if u != nil && u.Host == fakeQMSURL.Host {
					return []string{"/qms"}, true
				}
				return nil, false
			},
		})
		t.Cleanup(func() {
			session.Close()
			_ = store.Stop(context.Background())
		})

		router := gin.New()
		router.POST("/Items/movie/PlaybackInfo", session.TransferPlaybackInfo)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/Items/movie/PlaybackInfo?api_key=test", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("PlaybackInfo status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp struct {
			MediaSources []struct {
				DirectStreamURL string
			}
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.MediaSources) != 1 {
			t.Fatalf("MediaSources=%+v", resp.MediaSources)
		}
		return resp.MediaSources[0].DirectStreamURL
	}

	// 1. 本机 QMS 根路径与自定义子路径百度网盘地址：0 次 HTTP 请求，0 张代理票据，保留默认流地址。
	for _, internalPath := range []string{
		fakeQMS.URL + "/baidupan/url/movie.mkv?pickcode=123456&userid=ubd",
		fakeQMS.URL + "/qms/baidupan/url/movie.mkv?pickcode=123456&userid=ubd",
	} {
		gotURL := runPlaybackInfo(t, internalPath)
		if gotURL != "/videos/movie/stream?MediaSourceId=ms&api_key=test&Static=true" {
			t.Fatalf("内部 QMS 百度网盘 DirectStreamUrl = %q，期望保持默认流地址", gotURL)
		}
	}
	if qmsHits.Load() != 0 {
		t.Fatalf("内部 QMS 百度网盘 PlaybackInfo 仍发起了 %d 次 HTTP 自回环", qmsHits.Load())
	}
	if playback.DefaultProxyTickets.Len() != 0 {
		t.Fatalf("内部 QMS 百度网盘 PlaybackInfo 不应签发代理票据，实际=%d", playback.DefaultProxyTickets.Len())
	}

	// 2. 第三方非本机 baidupan/url：继续解析 302，但日志中绝不能泄露 access_token 或查询签名。
	logBuf.Reset()
	extURL := runPlaybackInfo(t, externalServer.URL+"/baidupan/url/movie.mkv?pickcode=9988")
	if externalHits.Load() != 1 || !strings.Contains(extURL, "d.pcs.baidu.com/file/9988") {
		t.Fatalf("第三方百度网盘 PlaybackInfo 解析异常：hits=%d url=%q", externalHits.Load(), extURL)
	}
	if strings.Contains(logBuf.String(), "ext-secret-tok-123") || strings.Contains(logBuf.String(), "ext-sig") {
		t.Fatalf("第三方百度网盘 PlaybackInfo 日志泄露了敏感参数：%s", logBuf.String())
	}
}
