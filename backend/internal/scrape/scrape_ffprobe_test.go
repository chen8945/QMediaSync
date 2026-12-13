package scrape

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/mediautil"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/playback"
)

func sampleFFprobeJSON() *mediautil.FFprobeJson {
	return &mediautil.FFprobeJson{
		Streams: []mediautil.FFprobeStream{
			{
				Index:              0,
				CodecType:          "video",
				CodecName:          "hevc",
				Width:              3840,
				Height:             2160,
				PixelFormat:        "yuv420p10le",
				DisplayAspectRatio: "16:9",
				AvgFrameRate:       "24000/1001",
				BitRate:            "25000000",
			},
			{
				Index:      1,
				CodecType:  "audio",
				CodecName:  "aac",
				Channels:   6,
				SampleRate: "48000",
				BitRate:    "640000",
				Tags:       map[string]string{"language": "chi"},
			},
			{
				Index:     2,
				CodecType: "subtitle",
				CodecName: "subrip",
				Tags:      map[string]string{"language": "chi", "title": "简体中文"},
			},
		},
		Format: mediautil.FFprobeFormat{
			Duration: "7200.5",
			Size:     "22500000000",
		},
	}
}

func TestScrapeFFprobeCloudDirectLinkNoLoopback(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	futureExpire := now.Add(2 * time.Hour).Unix()
	cdn115URL := "https://cdn.115cdn.net/video/movie.mkv?t=" + helpers.Int64ToString(futureExpire) + "&sig=abc"
	baiduDLink := "https://d.pcs.baidu.com/file/abcdef?fid=12345"
	openlistRawURL := "https://storage.openlist.example/media/demo.mkv?sign=xyz"

	cases := []struct {
		name              string
		sourceType        models.SourceType
		accountID         uint
		pickCode          string
		wantFileKey       string
		wantURLPrefix     string
		wantUA            string
		wantHeaderUA      string
		wantContainTokens []string
	}{
		{
			name:          "115直链带UA直调ffprobe无回环",
			sourceType:    models.SourceType115,
			accountID:     11,
			pickCode:      "pick-115-ffprobe",
			wantFileKey:   "pick-115-ffprobe",
			wantURLPrefix: cdn115URL,
			wantUA:        cloudtypes.DefaultUserAgent,
			wantHeaderUA:  cloudtypes.DefaultUserAgent,
		},
		{
			name:              "百度网盘直链带pan.baidu.com直调ffprobe",
			sourceType:        models.SourceTypeBaiduPan,
			accountID:         22,
			pickCode:          "99887766",
			wantFileKey:       "99887766",
			wantURLPrefix:     baiduDLink,
			wantUA:            "pan.baidu.com",
			wantHeaderUA:      "pan.baidu.com",
			wantContainTokens: []string{"access_token=bd-secret-token"},
		},
		{
			name:          "OpenList直链归一化路径直调ffprobe",
			sourceType:    models.SourceTypeOpenList,
			accountID:     33,
			pickCode:      `\Movies\Demo.mkv`,
			wantFileKey:   "/Movies/Demo.mkv",
			wantURLPrefix: openlistRawURL,
			wantUA:        cloudtypes.DefaultUserAgent,
			wantHeaderUA:  cloudtypes.DefaultUserAgent,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			type ctxKey string
			ctx := context.WithValue(context.Background(), ctxKey("trace"), tc.name)

			var resolvedFileKey string
			var resolvedAccountID uint
			var respectedRateLimit bool
			directSvc := playback.NewDirectLinkService(playback.DirectLinkOptions{
				DisableSharedCache: true,
				Now:                func() time.Time { return now },
				Settings: func() playback.DirectLinkSettings {
					return playback.DirectLinkSettings{LocalProxy: 1}
				},
				AccountLoader: func(_ context.Context, req playback.DirectLinkRequest) (*models.Account, error) {
					resolvedAccountID = req.AccountID
					respectedRateLimit = req.RespectRateLimit
					return &models.Account{
						BaseModel:         models.BaseModel{ID: req.AccountID},
						SourceType:        tc.sourceType,
						UserId:            "user-" + tc.name,
						Token:             "bd-secret-token",
						TokenExpiriesTime: now.Add(6 * time.Hour).UTC().UnixMilli(),
					}, nil
				},
				Resolve115: func(resolveCtx context.Context, _ *models.Account, pickCode, ua string) (string, error) {
					if resolveCtx.Value(ctxKey("trace")) != tc.name {
						t.Errorf("DirectLinkService 未传播上下文")
					}
					if ua != tc.wantUA {
						t.Errorf("Resolve115 UA = %q，期望 %q", ua, tc.wantUA)
					}
					resolvedFileKey = pickCode
					return cdn115URL, nil
				},
				ResolveBaiduPan: func(resolveCtx context.Context, _ *models.Account, fsID string) (string, error) {
					if resolveCtx.Value(ctxKey("trace")) != tc.name {
						t.Errorf("DirectLinkService 未传播上下文")
					}
					resolvedFileKey = fsID
					return baiduDLink, nil
				},
				ResolveOpenList: func(resolveCtx context.Context, _ *models.Account, remotePath string) (string, error) {
					if resolveCtx.Value(ctxKey("trace")) != tc.name {
						t.Errorf("DirectLinkService 未传播上下文")
					}
					resolvedFileKey = remotePath
					return openlistRawURL, nil
				},
			})

			var capturedTarget string
			var capturedOpts mediautil.FFprobeOptions
			var capturedCtxTrace any
			base := &ScrapeBase{
				scrapePath: &models.ScrapePath{
					SourceType: tc.sourceType,
					AccountId:  tc.accountID,
				},
				ctx:               ctx,
				directLinkService: directSvc,
				ffprobeFunc: func(probeCtx context.Context, target string, opts mediautil.FFprobeOptions) (*mediautil.FFprobeJson, error) {
					capturedCtxTrace = probeCtx.Value(ctxKey("trace"))
					capturedTarget = target
					capturedOpts = opts
					return sampleFFprobeJSON(), nil
				},
			}

			mediaFile := &models.ScrapeMediaFile{
				SourceType:    tc.sourceType,
				VideoFilename: "demo.mkv",
				VideoPickCode: tc.pickCode,
			}
			if err := base.FFprobe(mediaFile); err != nil {
				t.Fatalf("FFprobe(%s) 失败: %v", tc.name, err)
			}

			if resolvedAccountID != tc.accountID || resolvedFileKey != tc.wantFileKey {
				t.Fatalf("DirectLinkService 入参异常: accountID=%d fileKey=%q，期望 accountID=%d fileKey=%q",
					resolvedAccountID, resolvedFileKey, tc.accountID, tc.wantFileKey)
			}
			if !respectedRateLimit {
				t.Fatalf("批量刮削 ffprobe 必须启用 RespectRateLimit 以遵守 115 全局 QPS 限流")
			}
			if capturedCtxTrace != tc.name {
				t.Fatalf("ffprobe 未收到调用上下文: got=%v want=%v", capturedCtxTrace, tc.name)
			}
			if strings.Contains(capturedTarget, "127.0.0.1") ||
				strings.Contains(capturedTarget, "localhost") ||
				strings.Contains(capturedTarget, "12333") ||
				strings.Contains(capturedTarget, "proxy-115") {
				t.Fatalf("ffprobe 仍在使用本地 HTTP 回环地址: %q", capturedTarget)
			}
			if !strings.HasPrefix(capturedTarget, tc.wantURLPrefix) {
				t.Fatalf("ffprobe 目标 URL = %q，期望前缀 %q", capturedTarget, tc.wantURLPrefix)
			}
			for _, token := range tc.wantContainTokens {
				if !strings.Contains(capturedTarget, token) {
					t.Fatalf("ffprobe 目标 URL = %q，缺少期望片段 %q", capturedTarget, token)
				}
			}
			if capturedOpts.UserAgent != tc.wantUA {
				t.Fatalf("ffprobe UserAgent = %q，期望 %q", capturedOpts.UserAgent, tc.wantUA)
			}
			if capturedOpts.Headers["User-Agent"] != tc.wantHeaderUA {
				t.Fatalf("ffprobe Headers[User-Agent] = %q，期望 %q", capturedOpts.Headers["User-Agent"], tc.wantHeaderUA)
			}

			if mediaFile.VideoCodec == nil || mediaFile.VideoCodec.Codec != "hevc" || mediaFile.VideoCodec.Width != 3840 || mediaFile.VideoCodec.Height != 2160 {
				t.Fatalf("视频流解析异常: %+v", mediaFile.VideoCodec)
			}
			if mediaFile.Resolution != "2160p" || !mediaFile.IsHDR {
				t.Fatalf("分辨率或 HDR 解析异常: resolution=%q isHDR=%v", mediaFile.Resolution, mediaFile.IsHDR)
			}
			if len(mediaFile.AudioCodec) != 1 || mediaFile.AudioCodec[0].Codec != "aac" || mediaFile.AudioCodec[0].Channels != 6 {
				t.Fatalf("音频流解析异常: %+v", mediaFile.AudioCodec)
			}
			if len(mediaFile.SubtitleCodec) != 1 || mediaFile.SubtitleCodec[0].Language != "chi" {
				t.Fatalf("字幕流解析异常: %+v", mediaFile.SubtitleCodec)
			}
		})
	}
}

func TestScrapeFFprobeLocalBypassesDirectLinkAndUsesContext(t *testing.T) {
	directSvc := playback.NewDirectLinkService(playback.DirectLinkOptions{
		DisableSharedCache: true,
		AccountLoader: func(context.Context, playback.DirectLinkRequest) (*models.Account, error) {
			t.Fatal("本地视频 ffprobe 不应查询网盘账号或调用 DirectLinkService")
			return nil, nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var capturedTarget string
	var capturedOpts mediautil.FFprobeOptions
	var capturedCtx context.Context
	base := &ScrapeBase{
		scrapePath:        &models.ScrapePath{SourceType: models.SourceTypeLocal},
		ctx:               ctx,
		directLinkService: directSvc,
		ffprobeFunc: func(probeCtx context.Context, target string, opts mediautil.FFprobeOptions) (*mediautil.FFprobeJson, error) {
			capturedCtx = probeCtx
			capturedTarget = target
			capturedOpts = opts
			return sampleFFprobeJSON(), nil
		},
	}

	localFile := "/mnt/media/ Movies /demo.mkv"
	mediaFile := &models.ScrapeMediaFile{
		SourceType:    models.SourceTypeLocal,
		VideoFilename: "demo.mkv",
		VideoFileId:   localFile,
	}
	if err := base.FFprobe(mediaFile); err != nil {
		t.Fatalf("本地 FFprobe 失败: %v", err)
	}
	if capturedCtx != ctx {
		t.Fatalf("本地 FFprobe 未透传上下文")
	}
	if capturedTarget != localFile {
		t.Fatalf("本地 FFprobe 路径 = %q，期望 %q", capturedTarget, localFile)
	}
	if capturedOpts.UserAgent != "" || len(capturedOpts.Headers) != 0 {
		t.Fatalf("本地 FFprobe 不应附带 HTTP 选项: %+v", capturedOpts)
	}
	if mediaFile.Resolution != "2160p" {
		t.Fatalf("本地 FFprobe 分辨率 = %q，期望 2160p", mediaFile.Resolution)
	}
}

func TestScrapeFFprobeSkipsStrmAndExistingMetadataAndPropagatesCancel(t *testing.T) {
	directCalls := 0
	ffprobeCalls := 0
	directSvc := playback.NewDirectLinkService(playback.DirectLinkOptions{
		DisableSharedCache: true,
		AccountLoader: func(context.Context, playback.DirectLinkRequest) (*models.Account, error) {
			directCalls++
			return &models.Account{BaseModel: models.BaseModel{ID: 1}, SourceType: models.SourceType115}, nil
		},
		Resolve115: func(ctx context.Context, _ *models.Account, _, _ string) (string, error) {
			directCalls++
			return "", ctx.Err()
		},
	})

	base := &ScrapeBase{
		scrapePath:        &models.ScrapePath{SourceType: models.SourceType115, AccountId: 1},
		ctx:               context.Background(),
		directLinkService: directSvc,
		ffprobeFunc: func(context.Context, string, mediautil.FFprobeOptions) (*mediautil.FFprobeJson, error) {
			ffprobeCalls++
			return sampleFFprobeJSON(), nil
		},
	}

	for _, name := range []string{"movie.strm", "MOVIE.STRM"} {
		if err := base.FFprobe(&models.ScrapeMediaFile{SourceType: models.SourceType115, VideoFilename: name, VideoPickCode: "p1"}); err != nil {
			t.Fatalf("STRM 文件应跳过而非报错: %v", err)
		}
	}

	alreadyProbed := &models.ScrapeMediaFile{
		SourceType:     models.SourceType115,
		VideoFilename:  "movie.mkv",
		VideoPickCode:  "p2",
		VideoCodecJson: `{"codec":"hevc"}`,
		AudioCodecJson: `[{"codec":"aac"}]`,
		Resolution:     "1080p",
	}
	if err := base.FFprobe(alreadyProbed); err != nil {
		t.Fatalf("已有媒体流信息应直接跳过: %v", err)
	}
	if directCalls != 0 || ffprobeCalls != 0 {
		t.Fatalf("跳过分支不应触发直链解析或 ffprobe: directCalls=%d ffprobeCalls=%d", directCalls, ffprobeCalls)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	base.ctx = canceledCtx
	err := base.FFprobe(&models.ScrapeMediaFile{
		SourceType:    models.SourceType115,
		VideoFilename: "cancel.mkv",
		VideoPickCode: "p3",
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消上下文应返回 context.Canceled，实际: %v", err)
	}
	if ffprobeCalls != 0 {
		t.Fatalf("直链解析取消后不应继续执行 ffprobe: ffprobeCalls=%d", ffprobeCalls)
	}
}
