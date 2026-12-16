package scrape

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/mediautil"
	"qmediasync/internal/models"
	"qmediasync/internal/providers/ai"
	"qmediasync/internal/providers/fanart"
	"qmediasync/internal/providers/tmdb"
	"qmediasync/internal/proxy/playback"
	syncstrm "qmediasync/internal/strm/sync"
)

type uploadFile struct {
	ID         string
	FileName   string
	SourcePath string
	DestPath   string
	DestPathId string
}

type ScrapeBase struct {
	scrapePath        *models.ScrapePath
	categoryState     *CategoryState
	ctx               context.Context
	fileTasks         chan *models.ScrapeMediaFile
	identifyImpl      IdentifyImpl
	categoryImpl      categoryImpl
	renameImpl        renameImpl
	settings          models.ScrapeSettings
	httpProxy         string
	aiClient          *ai.Client
	fanartClient      *fanart.Client
	tmdbClient        *tmdb.Client
	v115Client        *v115open.OpenClient
	openlistClient    *openlist.Client
	baiduPanClient    *baidupan.Client
	directLinkService *playback.DirectLinkService
	ffprobeFunc       func(ctx context.Context, target string, opts mediautil.FFprobeOptions) (*mediautil.FFprobeJson, error)
	generateStrmFunc  func(ctx context.Context, req syncstrm.DirectStrmGenerationRequest) (*syncstrm.DirectStrmGenerationResult, error)
	refreshCollector  func() *syncstrm.RefreshCollector
}

func (s *ScrapeBase) categoryMap() map[uint]string {
	if s == nil || s.categoryState == nil {
		return nil
	}
	return s.categoryState.CategoryMap
}

func (s *ScrapeBase) context() context.Context {
	if s != nil && s.ctx != nil {
		return s.ctx
	}
	return context.Background()
}

func (s *ScrapeBase) directLink() *playback.DirectLinkService {
	if s != nil && s.directLinkService != nil {
		return s.directLinkService
	}
	return playback.DefaultDirectLinkService
}

func (s *ScrapeBase) runFFprobe(ctx context.Context, target string, opts mediautil.FFprobeOptions) (*mediautil.FFprobeJson, error) {
	if s != nil && s.ffprobeFunc != nil {
		return s.ffprobeFunc(ctx, target, opts)
	}
	return mediautil.GetFFprobeJSONContext(ctx, target, opts)
}

func (s *ScrapeBase) generateStrmDirect(ctx context.Context, req syncstrm.DirectStrmGenerationRequest) (*syncstrm.DirectStrmGenerationResult, error) {
	if s != nil && s.generateStrmFunc != nil {
		return s.generateStrmFunc(ctx, req)
	}
	return syncstrm.GenerateStrmDirect(ctx, req)
}

func (s *ScrapeBase) newRefreshCollector() *syncstrm.RefreshCollector {
	if s != nil && s.refreshCollector != nil {
		return s.refreshCollector()
	}
	return syncstrm.NewRefreshCollector()
}

func scrapeLogSecrets(settings models.ScrapeSettings, httpProxy string) []string {
	secrets := []string{
		settings.GetTmdbApiKey(),
		settings.GetTmdbAccessToken(),
		settings.GetFanartApiKey(),
		configsettings.GetAIApiKey(&settings),
	}
	if httpProxy != "" {
		if parsed, err := url.Parse(httpProxy); err == nil && parsed.User != nil {
			if pass, ok := parsed.User.Password(); ok && pass != "" {
				secrets = append(secrets, pass)
				if userinfo := parsed.User.String(); userinfo != "" {
					secrets = append(secrets, userinfo)
				}
			}
		}
	}
	return secrets
}

func (s *ScrapeBase) safeErrorReason(err error) string {
	if s == nil {
		return helpers.SafeLogError(err)
	}
	return helpers.SafeLogError(err, scrapeLogSecrets(s.settings, s.httpProxy)...)
}

func (s *ScrapeBase) safeTextReason(reason string) string {
	if s == nil {
		return helpers.SafeLogText(reason)
	}
	return helpers.SafeLogText(reason, scrapeLogSecrets(s.settings, s.httpProxy)...)
}

func newScrapeBase(scrapePath *models.ScrapePath, categoryState *CategoryState, ctx context.Context, v115Client *v115open.OpenClient, openlistClient *openlist.Client, baiduPanClient *baidupan.Client) (ScrapeBase, error) {
	settings := configsettings.GetScrapeSettingsSnapshot()
	httpProxy := configsettings.GetHTTPProxy()
	tmdbProxy := settings.GetProxyUrl(httpProxy)
	tmdbClient, err := configsettings.NewTmdbClient(&settings, httpProxy)
	if err != nil {
		return ScrapeBase{}, err
	}
	fanartClient, err := fanart.NewClient(settings.GetFanartApiKey(), tmdbProxy)
	if err != nil {
		_ = tmdbClient.Close()
		return ScrapeBase{}, err
	}
	effectiveAIMode := resolveEffectiveAIMode(scrapePath, settings)
	var aiClient *ai.Client
	if scrapePath == nil || scrapePath.MediaType != models.MediaTypeOther {
		aiClient, err = buildScrapeAIClient(settings, effectiveAIMode)
		if err != nil {
			if effectiveAIMode == models.AiActionEnforce {
				_ = tmdbClient.Close()
				_ = fanartClient.Close()
				return ScrapeBase{}, err
			}
			if helpers.AppLogger != nil {
				helpers.AppLogger.Warnf("初始化 AI 辅助识别客户端失败，将仅使用正则识别：%s", helpers.SafeLogError(err, settings.AiApiKey))
			}
		}
	}
	return ScrapeBase{
		scrapePath: scrapePath, categoryState: categoryState, ctx: ctx,
		settings: settings, httpProxy: tmdbProxy, tmdbClient: tmdbClient,
		aiClient: aiClient, fanartClient: fanartClient,
		v115Client: v115Client, openlistClient: openlistClient, baiduPanClient: baiduPanClient,
	}, nil
}

// Close 只在本轮真实执行结束后释放客户端。
func (s *ScrapeBase) Close() error {
	return errors.Join(s.tmdbClient.Close(), s.aiClient.Close(), s.fanartClient.Close())
}

func (s *ScrapeBase) aiPrompt() string {
	if s.scrapePath != nil && strings.TrimSpace(s.scrapePath.AiPrompt) != "" {
		return s.scrapePath.AiPrompt
	}
	if strings.TrimSpace(s.settings.AiPrompt) != "" {
		return s.settings.AiPrompt
	}
	return ai.DefaultPrompt
}

func (s *ScrapeBase) GetMovieRealName(sm *models.ScrapeMediaFile, name string, filetype string) string {
	if filetype == "nfo" {
		return fmt.Sprintf("%s.nfo", sm.NewVideoBaseName)
	}
	if sm.ScrapeType == models.ScrapeTypeOnly {
		return fmt.Sprintf("%s-%s", sm.NewVideoBaseName, name)
	}
	return name
}

// resolveDestParentPathAndID 解析用于 CheckAndMkDir 的起始父目录路径与目录 ID。
// 开启二级分类且命中已创建的分类目录 ID 时，直接从该分类目录往下建子目录，避免丢弃 parentId 或重复创建分类目录。
func resolveDestParentPathAndID(mediaFile *models.ScrapeMediaFile, categoryMap map[uint]string) (string, string) {
	parentPath := mediaFile.DestPath
	parentID := mediaFile.DestPathId
	if mediaFile.EnableCategory && mediaFile.CategoryName != "" && mediaFile.ScrapePathCategoryId > 0 {
		if categoryID, ok := categoryMap[mediaFile.ScrapePathCategoryId]; ok && categoryID != "" {
			parentPath = filepath.Join(mediaFile.DestPath, mediaFile.CategoryName)
			parentID = categoryID
		}
	}
	return parentPath, parentID
}

func (s *ScrapeBase) FFprobe(mediaFile *models.ScrapeMediaFile) error {
	if mediaFile == nil {
		return errors.New("刮削视频文件为空")
	}
	// 如果是 STRM 则不提取
	if strings.EqualFold(filepath.Ext(mediaFile.VideoFilename), ".strm") {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("STRM 文件，跳过 ffprobe 阶段，文件名：%s", mediaFile.VideoFilename)
		}
		return nil
	}
	if mediaFile.VideoCodecJson != "" && mediaFile.AudioCodecJson != "" && mediaFile.Resolution != "" {
		return nil
	}
	ctx := s.context()
	target, opts, err := s.resolveFFprobeTarget(ctx, mediaFile)
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("解析 ffprobe 视频直链失败，文件=%s，原因=%q", mediaFile.VideoFilename, helpers.SafeLogError(err))
		}
		return err
	}
	return s.extractFFprobeInfo(ctx, mediaFile, target, opts)
}

func (s *ScrapeBase) resolveFFprobeTarget(ctx context.Context, mediaFile *models.ScrapeMediaFile) (string, mediautil.FFprobeOptions, error) {
	if mediaFile == nil {
		return "", mediautil.FFprobeOptions{}, errors.New("刮削视频文件为空")
	}
	sourceType := mediaFile.SourceType
	if sourceType == "" && s.scrapePath != nil {
		sourceType = s.scrapePath.SourceType
	}
	if sourceType == models.SourceTypeLocal {
		localPath := mediaFile.VideoPickCode
		if strings.TrimSpace(localPath) == "" {
			localPath = mediaFile.VideoFileId
		}
		if strings.TrimSpace(localPath) == "" {
			return "", mediautil.FFprobeOptions{}, errors.New("本地视频文件路径为空")
		}
		return localPath, mediautil.FFprobeOptions{}, nil
	}

	fileKey := mediaFile.VideoPickCode
	if strings.TrimSpace(fileKey) == "" {
		fileKey = mediaFile.VideoFileId
	}
	if sourceType == models.SourceTypeOpenList {
		fileKey = strings.ReplaceAll(fileKey, "\\", "/")
	}
	if strings.TrimSpace(fileKey) == "" {
		return "", mediautil.FFprobeOptions{}, fmt.Errorf("缺少视频文件标识（来源：%s）", sourceType)
	}
	var accountID uint
	if s.scrapePath != nil {
		accountID = s.scrapePath.AccountId
	}
	link, err := s.directLink().Resolve(ctx, playback.DirectLinkRequest{
		SourceType:       sourceType,
		AccountID:        accountID,
		FileKey:          fileKey,
		UserAgent:        v115open.DEFAULTUA,
		ForceDirect:      true,
		RespectRateLimit: true,
	})
	if err != nil {
		return "", mediautil.FFprobeOptions{}, err
	}
	if strings.TrimSpace(link.URL) == "" {
		return "", mediautil.FFprobeOptions{}, fmt.Errorf("解析视频直链结果为空（来源：%s）", sourceType)
	}
	return link.URL, mediautil.FFprobeOptions{
		UserAgent: link.UserAgent,
		Headers:   link.Headers,
	}, nil
}

func (sm *ScrapeBase) GetFFprobeInfoFromFileOrUrl(mediaFile *models.ScrapeMediaFile, videoPathOrUrl string) {
	_ = sm.extractFFprobeInfo(sm.context(), mediaFile, videoPathOrUrl, mediautil.FFprobeOptions{})
}

func (sm *ScrapeBase) extractFFprobeInfo(ctx context.Context, mediaFile *models.ScrapeMediaFile, videoPathOrUrl string, opts mediautil.FFprobeOptions) error {
	if mediaFile == nil {
		return errors.New("刮削视频文件为空")
	}
	if mediaFile.VideoCodecJson != "" && mediaFile.AudioCodecJson != "" && mediaFile.Resolution != "" {
		return nil
	}
	ffprobeJson, err := sm.runFFprobe(ctx, videoPathOrUrl, opts)
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("获取 ffprobe 数据失败：%s", helpers.SafeLogError(err))
		}
		return err
	}
	mediaFile.AudioCodec = make([]*models.AudioCodec, 0)
	mediaFile.SubtitleCodec = make([]*models.Subtitle, 0)
	if ffprobeJson == nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Error("获取 ffprobe 数据失败，数据为空")
		}
		return errors.New("获取 ffprobe 数据失败，数据为空")
	}
	for index, stream := range ffprobeJson.Streams {
		// 解析视频编码
		if stream.CodecType == "video" {
			// 只处理第一个视频流，避免封面图流覆盖主视频流的信息
			if mediaFile.VideoCodec == nil {
				mediaFile.VideoCodec = &models.VideoCodec{}
				mediaFile.VideoCodec.StreamIndex = index
				mediaFile.VideoCodec.Codec = stream.CodecName
				mediaFile.VideoCodec.Micodec = stream.CodecName
				mediaFile.VideoCodec.Width = stream.Width
				mediaFile.VideoCodec.Height = stream.Height
				mediaFile.VideoCodec.Duration = ffprobeJson.Format.Duration
				mediaFile.VideoCodec.AspectRatio = helpers.CalculateAspectRatio(stream.Width, stream.Height)
				mediaFile.VideoCodec.Aspect = stream.DisplayAspectRatio
				mediaFile.VideoCodec.PixelFormat = stream.PixelFormat
				bitrate, err := mediautil.CalculateBitrate(&stream, &ffprobeJson.Format)
				if err == nil {
					mediaFile.VideoCodec.Bitrate = bitrate
				} else {
					mediaFile.VideoCodec.Bitrate = 0
				}
				mediaFile.VideoCodec.Framerate = stream.AvgFrameRate
				mediaFile.VideoCodec.DurationInSeconds, _ = mediautil.ParseDurationToSeconds(ffprobeJson.Format.Duration)
				if mediaFile.VideoCodec.DurationInSeconds > 0 {
					mediaFile.VideoCodec.DurationInMinutes = mediaFile.VideoCodec.DurationInSeconds / 60
				} else {
					mediaFile.VideoCodec.DurationInMinutes = 0
				}
			}
		}
		// 解析音频编码
		if stream.CodecType == "audio" {
			au := &models.AudioCodec{
				StreamIndex:  index,
				Codec:        stream.CodecName,
				Micodec:      stream.CodecName,
				Channels:     stream.Channels,
				Language:     stream.Tags["language"],
				SamplingRate: helpers.StringToInt64(stream.SampleRate),
			}
			bitrate, err := mediautil.CalculateBitrate(&stream, &ffprobeJson.Format)
			if err == nil {
				au.Bitrate = bitrate
			} else {
				au.Bitrate = 0
			}
			mediaFile.AudioCodec = append(mediaFile.AudioCodec, au)
		}
		// 解析字幕流
		if stream.CodecType == "subtitle" {
			sub := &models.Subtitle{
				StreamIndex: index,
				Codec:       stream.CodecName,
				Micodec:     stream.CodecName,
				Title:       stream.Tags["title"],
				Language:    stream.Tags["language"],
			}
			mediaFile.SubtitleCodec = append(mediaFile.SubtitleCodec, sub)
		}
	}
	if mediaFile.VideoCodec != nil {
		resolution := mediautil.GetResolutionLevel(mediaFile.VideoCodec.Width, mediaFile.VideoCodec.Height)
		mediaFile.ResolutionLevel = resolution.CommonName
		mediaFile.Resolution = resolution.StandardName
		// 计算是否 HDR 视频
		mediaFile.IsHDR = mediautil.IsHDRFormat(mediaFile.VideoCodec.PixelFormat)
	}
	return nil
}

func (s *ScrapeBase) GetDownloadUrl(mediaFile *models.ScrapeMediaFile) string {
	target, _, err := s.resolveFFprobeTarget(s.context(), mediaFile)
	if err != nil {
		return ""
	}
	return target
}

// 将本地临时文件移动到本地目标路径
func (m *ScrapeBase) MoveLocalTempFileToDest(mediaFile *models.ScrapeMediaFile, files []uploadFile) (bool, error) {
	if mediaFile.SourceType != models.SourceTypeLocal {
		helpers.AppLogger.Warnf("非本地文件刮削，无法移动到目标位置")
		return true, fmt.Errorf("非本地文件刮削，无法移动到目标位置")
	}
	for _, file := range files {
		tempPath := file.SourcePath
		if !helpers.PathExists(tempPath) {
			helpers.AppLogger.Warnf("刮削临时文件 %s 不存在，跳过移动", tempPath)
			continue
		}
		destPath := filepath.Join(file.DestPath, file.FileName)
		err := helpers.MoveFile(tempPath, destPath, true)
		if err != nil {
			helpers.AppLogger.Errorf("移动刮削临时文件 %s 到整理目标位置 %s 失败：%v", tempPath, destPath, err)
			return false, err
		}
		helpers.AppLogger.Debugf("移动刮削临时文件 %s 到整理目标位置 %s 成功", tempPath, destPath)
	}
	return true, nil
}
