package emby

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/proxy/emby302/config"
	"qmediasync/internal/proxy/emby302/util/https"
	"qmediasync/internal/proxy/emby302/util/jsons"
	"qmediasync/internal/proxy/emby302/util/logs"
	"qmediasync/internal/proxy/emby302/util/urls"
	"qmediasync/internal/proxy/emby302/web/cache"
	"qmediasync/internal/proxy/playback"

	"github.com/gin-gonic/gin"
)

const (

	// PlaybackCacheSpace PlaybackInfo 的缓存空间 key
	PlaybackCacheSpace = "PlaybackInfo"

	// MasterM3U8UrlTemplate 转码 m3u8 地址模板
	MasterM3U8UrlTemplate = `/videos/${itemId}/master.m3u8?DeviceId=a690fc29-1f3e-423b-ba23-f03049361a3b\u0026MediaSourceId=83ed6e4e3d820864a3d07d2ef9efab2e\u0026PlaySessionId=9f01e60a22c74ad0847319175912663b\u0026api_key=f53f3bf34c0543ed81415b86576058f2\u0026LiveStreamId=06044cf0e6f93cdae5f285c9ecfaaeb4_01413a525b3a9622ce6fdf19f7dde354_83ed6e4e3d820864a3d07d2ef9efab2e\u0026VideoCodec=h264,h265,hevc,av1\u0026AudioCodec=mp3,aac\u0026VideoBitrate=6808000\u0026AudioBitrate=192000\u0026AudioStreamIndex=1\u0026TranscodingMaxAudioChannels=2\u0026SegmentContainer=ts\u0026MinSegments=1\u0026BreakOnNonKeyFrames=True\u0026SubtitleStreamIndexes=-1\u0026ManifestSubtitles=vtt\u0026h264-profile=high,main,baseline,constrainedbaseline,high10\u0026h264-level=62\u0026hevc-codectag=hvc1,hev1,hevc,hdmv`

	// PlaybackCommonPayload 请求 PlaybackInfo 的通用请求体
	PlaybackCommonPayload = `{"DeviceProfile":{"MaxStaticBitrate":140000000,"MaxStreamingBitrate":140000000,"MusicStreamingTranscodingBitrate":192000,"DirectPlayProfiles":[{"Container":"mp4,m4v","Type":"Video","VideoCodec":"h264,h265,hevc,av1,vp8,vp9","AudioCodec":"mp3,aac,opus,flac,vorbis"},{"Container":"mkv","Type":"Video","VideoCodec":"h264,h265,hevc,av1,vp8,vp9","AudioCodec":"mp3,aac,opus,flac,vorbis"},{"Container":"flv","Type":"Video","VideoCodec":"h264","AudioCodec":"aac,mp3"},{"Container":"3gp","Type":"Video","VideoCodec":"","AudioCodec":"mp3,aac,opus,flac,vorbis"},{"Container":"mov","Type":"Video","VideoCodec":"h264","AudioCodec":"mp3,aac,opus,flac,vorbis"},{"Container":"opus","Type":"Audio"},{"Container":"mp3","Type":"Audio","AudioCodec":"mp3"},{"Container":"mp2,mp3","Type":"Audio","AudioCodec":"mp2"},{"Container":"m4a","AudioCodec":"aac","Type":"Audio"},{"Container":"mp4","AudioCodec":"aac","Type":"Audio"},{"Container":"flac","Type":"Audio"},{"Container":"webma,webm","Type":"Audio"},{"Container":"wav","Type":"Audio","AudioCodec":"PCM_S16LE,PCM_S24LE"},{"Container":"ogg","Type":"Audio"},{"Container":"webm","Type":"Video","AudioCodec":"vorbis,opus","VideoCodec":"av1,VP8,VP9"}],"TranscodingProfiles":[{"Container":"aac","Type":"Audio","AudioCodec":"aac","Context":"Streaming","Protocol":"hls","MaxAudioChannels":"2","MinSegments":"1","BreakOnNonKeyFrames":true},{"Container":"aac","Type":"Audio","AudioCodec":"aac","Context":"Streaming","Protocol":"http","MaxAudioChannels":"2"},{"Container":"mp3","Type":"Audio","AudioCodec":"mp3","Context":"Streaming","Protocol":"http","MaxAudioChannels":"2"},{"Container":"opus","Type":"Audio","AudioCodec":"opus","Context":"Streaming","Protocol":"http","MaxAudioChannels":"2"},{"Container":"wav","Type":"Audio","AudioCodec":"wav","Context":"Streaming","Protocol":"http","MaxAudioChannels":"2"},{"Container":"opus","Type":"Audio","AudioCodec":"opus","Context":"Static","Protocol":"http","MaxAudioChannels":"2"},{"Container":"mp3","Type":"Audio","AudioCodec":"mp3","Context":"Static","Protocol":"http","MaxAudioChannels":"2"},{"Container":"aac","Type":"Audio","AudioCodec":"aac","Context":"Static","Protocol":"http","MaxAudioChannels":"2"},{"Container":"wav","Type":"Audio","AudioCodec":"wav","Context":"Static","Protocol":"http","MaxAudioChannels":"2"},{"Container":"mkv","Type":"Video","AudioCodec":"mp3,aac,opus,flac,vorbis","VideoCodec":"h264,h265,hevc,av1,vp8,vp9","Context":"Static","MaxAudioChannels":"2","CopyTimestamps":true},{"Container":"ts","Type":"Video","AudioCodec":"mp3,aac","VideoCodec":"h264,h265,hevc,av1","Context":"Streaming","Protocol":"hls","MaxAudioChannels":"2","MinSegments":"1","BreakOnNonKeyFrames":true,"ManifestSubtitles":"vtt"},{"Container":"webm","Type":"Video","AudioCodec":"vorbis","VideoCodec":"vpx","Context":"Streaming","Protocol":"http","MaxAudioChannels":"2"},{"Container":"mp4","Type":"Video","AudioCodec":"mp3,aac,opus,flac,vorbis","VideoCodec":"h264","Context":"Static","Protocol":"http"}],"ContainerProfiles":[],"CodecProfiles":[{"Type":"VideoAudio","Codec":"aac","Conditions":[{"Condition":"Equals","Property":"IsSecondaryAudio","Value":"false","IsRequired":"false"}]},{"Type":"VideoAudio","Conditions":[{"Condition":"Equals","Property":"IsSecondaryAudio","Value":"false","IsRequired":"false"}]},{"Type":"Video","Codec":"h264","Conditions":[{"Condition":"EqualsAny","Property":"VideoProfile","Value":"high|main|baseline|constrained baseline|high 10","IsRequired":false},{"Condition":"LessThanEqual","Property":"VideoLevel","Value":"62","IsRequired":false}]},{"Type":"Video","Codec":"hevc","Conditions":[{"Condition":"EqualsAny","Property":"VideoCodecTag","Value":"hvc1|hev1|hevc|hdmv","IsRequired":false}]}],"SubtitleProfiles":[{"Format":"vtt","Method":"Hls"},{"Format":"eia_608","Method":"VideoSideData","Protocol":"hls"},{"Format":"eia_708","Method":"VideoSideData","Protocol":"hls"},{"Format":"vtt","Method":"External"},{"Format":"ass","Method":"External"},{"Format":"ssa","Method":"External"}],"ResponseProfiles":[{"Type":"Video","Container":"m4v","MimeType":"video/mp4"}]}}`
)

var (

	// ValidCacheItemsTypeRegex 校验 Items 的 Type 参数, 匹配后才覆盖 PlaybackInfo 缓存
	ValidCacheItemsTypeRegex = regexp.MustCompile(`(?i)(movie|episode)`)

	// UnvalidCacheItemsUARegex 特定客户端的 Items 请求不覆盖 PlaybackInfo 缓存
	UnvalidCacheItemsUARegex = regexp.MustCompile(`(?i)(infuse)`)
)

// TransferPlaybackInfo 代理 PlaybackInfo 接口, 防止客户端转码
func (upstream *Session) TransferPlaybackInfo(c *gin.Context) {
	// 1 解析资源信息
	itemInfo, err := resolveItemInfo(c, RoutePlaybackInfo)
	// logs.Info("ItemInfo 解析结果: %s", itemInfo)
	if upstream.checkErr(c, err) {
		return
	}

	// 如果是远程资源, 直接代理到源服务器
	if upstream.handleSpecialPlayback(c, itemInfo) {
		if upstream.cacheEnabled() {
			c.Header(cache.HeaderKeyExpired, "-1")
		}
		return
	}

	// 如果是指定 MediaSourceId 的 PlaybackInfo 信息, 就从缓存空间中获取
	if upstream.useCacheSpacePlaybackInfo(c, itemInfo) {
		if upstream.cacheEnabled() {
			c.Header(cache.HeaderKeyExpired, "-1")
		}
		return
	}

	// 2 请求 Emby 源服务器的 PlaybackInfo 信息
	header := https.SanitizeOutboundHeader(c.Request.Header)
	header.Del("Accept-Encoding")
	originRequestBody := c.Request.Body
	c.Request.Body = io.NopCloser(bytes.NewBufferString(PlaybackCommonPayload))
	res, respHeader := upstream.RawFetch(c.Request.Context(), itemInfo.PlaybackInfoUri, c.Request.Method, header, c.Request.Body)
	if res.Code != http.StatusOK {
		upstream.checkErr(c, errors.New(res.Msg))
		return
	}

	// 3 处理 JSON 响应
	resJson := res.Data
	mediaSources, ok := resJson.Attr("MediaSources").Done()
	if !ok || mediaSources.Type() != jsons.JsonTypeArr {
		upstream.checkErr(c, errors.New("获取不到 MediaSources 属性"))
		return
	}

	if mediaSources.Empty() {
		jsons.OkResp(c.Writer, resJson)
		return
	}

	if upstream.rewritePlaybackInfo(c.Request.Context(), itemInfo, mediaSources) {
		c.Request.Body = originRequestBody
		upstream.ProxyOrigin(c)
		return
	}

	https.CloneHeader(c.Writer, respHeader)
	jsons.OkResp(c.Writer, resJson)
}

func (upstream *Session) rewritePlaybackInfo(ctx context.Context, itemInfo ItemInfo, mediaSources *jsons.Item) bool {
	msInfo := itemInfo.MsInfo
	proxyOrigin := false
	resChans := make([]chan []*jsons.Item, 0, mediaSources.Len())
	mediaSources.RangeArr(func(_ int, source *jsons.Item) error {
		simplifyMediaName(source)

		detectVirtualVideoDisplayTitle(source)

		detectSubtitleStreamsDeliveryUrl(source, itemInfo.ApiKey)

		// 如果客户端请求携带了 MediaSourceId 参数
		// 在返回数据时, 需要重新设置回原始的 Id
		if !msInfo.Empty {
			source.Attr("Id").Set(msInfo.RawId)
		}

		// 默认无限流为电视直播, 代理到源服务器
		iis, _ := source.Attr("IsInfiniteStream").Bool()
		if iis {
			proxyOrigin = true
			return jsons.ErrBreakRange
		}

		// 如果是本地媒体, 不处理
		embyPath, _ := source.Attr("Path").String()
		if upstream.isLocalMediaPath(embyPath) {
			return nil
		}
		var path string
		var ok bool
		// 仅解码文件路径，HTTP 地址保留原始编码。
		if path, ok = source.Attr("Path").String(); ok {
			source.Attr("Path").Set(urls.UnescapeMediaPath(path))
		}
		// logs.Info("Path 解码后: %s", path)
		// 转换直链链接
		source.Put("SupportsDirectPlay", jsons.FromValue(true))
		source.Put("SupportsDirectStream", jsons.FromValue(true))
		sourceID, _ := source.Attr("Id").String()
		newUrl := fmt.Sprintf(
			"/videos/%s/stream?MediaSourceId=%s&%s=%s&Static=true",
			itemInfo.Id, sourceID, itemInfo.ApiKeyName, itemInfo.ApiKey,
		)
		if strings.Contains(path, "baidupan/url") {
			if upstream.isInternalQMSBaiduPanURL(path) {
				logs.Warn("检测到本机 QMediaSync 百度网盘链接，需通过本地代理播放，跳过 HTTP 回环并保持回源流地址")
			} else {
				logs.Success("发现百度网盘链接, 正在获取直链: %s", redactBaiduLocationForLog(path))
				location, lerr := https.GetLocation(ctx, upstream.Client, path)
				if lerr != nil {
					logs.Error("请求 302 跳转链接失败: %v", helpers.URLRequestErrorForLog(lerr))
					return lerr
				}
				logs.Success("百度网盘直链地址: %s", redactBaiduLocationForLog(location))
				if !strings.Contains(location, "proxy-115") {
					// 设置中要求使用本地代理播放, 返回默认值
					newUrl = location
				} else {
					logs.Warn("直链地址包含 proxy-115, 无法返回直链, 将回源处理")
				}
			}
		}
		source.Put("DirectStreamUrl", jsons.FromValue(newUrl))
		source.Put("SupportsTranscoding", jsons.FromValue(false))
		source.DelKey("TranscodingUrl")
		source.DelKey("TranscodingSubProtocol")
		source.DelKey("TranscodingContainer")

		// 如果是远程资源, 不获取转码地址
		ir, _ := source.Attr("IsRemote").Bool()
		if ir {
			return nil
		}

		// 添加转码 MediaSource 获取
		if !msInfo.Empty || !upstream.videoPreviewEnabled() {
			return nil
		}
		var cfg *config.VideoPreview
		if config.C != nil {
			cfg = config.C.VideoPreview
		}
		container, _ := source.Attr("Container").String()
		if cfg == nil || !cfg.ContainerValid(container) {
			return nil
		}
		resChan := make(chan []*jsons.Item, 1)
		go upstream.findVideoPreviewInfos(ctx, source, itemInfo.ApiKey, resChan)
		resChans = append(resChans, resChan)
		return nil
	})

	// 收集异步请求的转码资源信息
	for _, resChan := range resChans {
		previewInfos := <-resChan
		if len(previewInfos) > 0 {
			mediaSources.Append(previewInfos...)
		}
	}

	return proxyOrigin
}

func (upstream *Session) isInternalQMSBaiduPanURL(rawURL string) bool {
	origin, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || origin.Host == "" || (origin.Scheme != "http" && origin.Scheme != "https") {
		return false
	}
	prefixes, isLocal := upstream.matchInternalQMSOrigin(origin)
	if !isLocal {
		return false
	}
	req, ok := playback.ParseInternalDirectLinkURLWithPrefixes(rawURL, prefixes)
	return ok && req.SourceType == models.SourceTypeBaiduPan
}

func redactBaiduLocationForLog(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		if before, _, found := strings.Cut(trimmed, "?"); found {
			trimmed = before
		}
		if before, _, found := strings.Cut(trimmed, "#"); found {
			trimmed = before
		}
		return helpers.SafeLogText(trimmed)
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return helpers.RedactSensitiveLog(parsed.String())
}

// handleSpecialPlayback 判断 PlaybackInfo 是否属于特殊类型, 是则直接代理回源服务
func (upstream *Session) handleSpecialPlayback(c *gin.Context, itemInfo ItemInfo) bool {
	// 请求必须携带 MediaSourceId
	if itemInfo.MsInfo.Empty {
		return false
	}

	header := https.SanitizeOutboundHeader(c.Request.Header)
	header.Del("Accept-Encoding")
	originRequestBody := c.Request.Body
	c.Request.Body = io.NopCloser(bytes.NewBufferString(PlaybackCommonPayload))
	res, _ := upstream.RawFetch(c.Request.Context(), itemInfo.PlaybackInfoUri, c.Request.Method, header, c.Request.Body)
	if res.Code != http.StatusOK {
		return false
	}

	mediaSources, ok := res.Data.Attr("MediaSources").Done()
	if !ok || mediaSources.Empty() {
		return false
	}

	var haveReturned = errors.New("have returned")
	err := mediaSources.RangeArr(func(index int, value *jsons.Item) error {
		// 电视直播
		iis, _ := value.Attr("IsInfiniteStream").Bool()
		flag := iis

		// 本地媒体
		path, _ := value.Attr("Path").String()
		if upstream.isLocalMediaPath(path) {
			logs.Debug("本地媒体: %s, 回源处理", path)
			flag = true
		}

		if !flag {
			return nil
		}

		// 特殊媒体直接代理至源服务器
		c.Request.Body = originRequestBody
		upstream.ProxyOrigin(c)
		return haveReturned
	})

	return err == haveReturned
}

// useCacheSpacePlaybackInfo 在开启缓存功能后请求缓存空间中的 PlaybackInfo 信息
//
// ① 请求携带 MediaSourceId:
//
//	从全量缓存中匹配 MediaSourceId；缺失时补取一次，匹配失败返回 500 错误
//
// ② 请求不携带 MediaSourceId:
//
//	先判断缓存空间是否有缓存, 没有缓存时返回 false, 由主函数请求全量信息并缓存
//	有缓存时直接返回缓存中的全量信息
func (upstream *Session) useCacheSpacePlaybackInfo(c *gin.Context, itemInfo ItemInfo) bool {
	if c == nil {
		return false
	}
	reqId := itemInfo.MsInfo.RawId

	if !upstream.cacheEnabled() {
		// 未开启缓存功能
		return false
	}

	// updateCache 刷新缓存空间的缓存
	//
	// 1 将 targetIdx 的 MediaSource 移至最前
	// 2 更新所有与 target 一致 ItemId 的 DefaultAudioStreamIndex 和 DefaultSubtitleStreamIndex
	updateCache := func(spaceCache cache.RespCache, jsonBody *jsons.Item, targetIdx int) {
		// 获取所有的 MediaSources
		mediaSources, ok := jsonBody.Attr("MediaSources").Done()
		if !ok {
			return
		}

		// 获取目标 MediaSource
		targetMs, ok := mediaSources.Idx(targetIdx).Done()
		if !ok {
			return
		}

		// 更新 MediaSource
		newAdoIdx, err := strconv.Atoi(c.Query("AudioStreamIndex"))
		var newAdoVal *jsons.Item
		if err == nil {
			newAdoVal = jsons.FromValue(newAdoIdx)
			targetMs.Put("DefaultAudioStreamIndex", newAdoVal)
		}
		var newSubVal *jsons.Item
		newSubIdx, err := strconv.Atoi(c.Query("SubtitleStreamIndex"))
		if err == nil {
			newSubVal = jsons.FromValue(newSubIdx)
			targetMs.Put("DefaultSubtitleStreamIndex", newSubVal)
		}

		// 准备一个新的 MediaSources 数组
		newMediaSources := jsons.NewEmptyArr()
		newMediaSources.Append(targetMs)
		targetItemId, _ := targetMs.Attr("ItemId").String()
		mediaSources.RangeArr(func(index int, value *jsons.Item) error {
			if index == targetIdx {
				return nil
			}
			curItemId, _ := value.Attr("ItemId").String()
			if curItemId == targetItemId {
				if newAdoVal != nil {
					value.Put("DefaultAudioStreamIndex", newAdoVal)
				}
				if newSubVal != nil {
					value.Put("DefaultSubtitleStreamIndex", newSubVal)
				}
			}
			newMediaSources.Append(value)
			return nil
		})
		jsonBody.Put("MediaSources", newMediaSources)

		if spaceCache == nil {
			return
		}
		// 更新缓存
		newBody := []byte(jsonBody.String())
		newHeader := spaceCache.Headers()
		newHeader.Set("Content-Length", strconv.Itoa(len(newBody)))
		spaceCache.Update(0, newBody, newHeader)
	}

	// findMediaSourceAndReturn 从全量 PlaybackInfo 信息中查询指定 MediaSourceId 信息
	// 处理成功返回 true
	findMediaSourceAndReturn := func(jsonBody *jsons.Item, spaceCache cache.RespCache) bool {
		mediaSources, ok := jsonBody.Attr("MediaSources").Done()
		if !ok || mediaSources.Type() != jsons.JsonTypeArr || mediaSources.Empty() {
			return false
		}
		newMediaSources := jsons.NewEmptyArr()
		mediaSources.RangeArr(func(index int, value *jsons.Item) error {
			cacheId, validID := value.Attr("Id").String()
			if validID && cacheId == reqId {
				newMediaSources.Append(value)
				updateCache(spaceCache, jsonBody, index)
				return jsons.ErrBreakRange
			}
			return nil
		})
		if newMediaSources.Empty() {
			return false
		}

		jsonBody.Put("MediaSources", newMediaSources)
		if spaceCache != nil {
			https.CloneHeader(c.Writer, spaceCache.Headers())
		} else {
			c.Header("Content-Type", "application/json")
		}
		jsons.OkResp(c.Writer, jsonBody)
		return true
	}

	// 1 查询缓存空间
	spaceCache, ok := upstream.getPlaybackInfoByCacheSpace(itemInfo)
	if ok {
		// 未传递 MediaSourceId, 返回整个缓存数据
		if itemInfo.MsInfo.Empty {
			c.Status(spaceCache.Code())
			https.CloneHeader(c.Writer, spaceCache.Headers())
			// 避免缓存的请求头中出现脏数据
			c.Header("Access-Control-Allow-Origin", "*")
			c.Writer.Write(spaceCache.BodyBytes())
			c.Writer.Flush()
			return true
		}
		// 尝试从缓存中匹配指定的 MediaSourceId 信息
		jsonBody, err := spaceCache.JsonBody()
		if err != nil {
			logs.Error("解析缓存响应体失败: %v", err)
		} else if findMediaSourceAndReturn(jsonBody, spaceCache) {
			return true
		}
	}

	// 如果是全量查询, 从缓存中拿不到数据, 就触发手动请求全量
	if itemInfo.MsInfo.Empty {
		return false
	}

	// 如果是单个查询, 则手动请求一次全量
	jsonBody, err := upstream.fetchFullPlaybackInfo(c.Request.Context(), itemInfo)
	if err != nil {
		logs.Error("更新缓存空间 PlaybackInfo 信息失败: %v", err)
		c.String(http.StatusInternalServerError, "未找到缓存, 请稍后重新播放")
		return true
	}

	if findMediaSourceAndReturn(jsonBody, nil) {
		return true
	}
	c.String(http.StatusInternalServerError, "未找到缓存, 请稍后重新播放")
	return true
}

// LoadCacheItems 拦截并代理 Items 接口
//
// 如果 PlaybackInfo 缓存空间有相应的缓存
// 则将缓存中的 MediaSources 信息覆盖到响应中
//
// 防止转码资源信息丢失
func (upstream *Session) LoadCacheItems(c *gin.Context) {
	// 代理请求
	res, ok := upstream.proxyAndSetRespHeader(c)
	if !ok {
		return
	}
	resJson := res.Data

	// 仅解码文件路径，HTTP 地址保留原始编码。
	if path, jok := resJson.Attr("Path").String(); jok {
		resJson.Attr("Path").Set(urls.UnescapeMediaPath(path))
	}

	defer func() {
		jsons.OkResp(c.Writer, resJson)
	}()

	// 只处理特定类型的 Items 响应
	itemType, _ := resJson.Attr("Type").String()
	if !ValidCacheItemsTypeRegex.MatchString(itemType) {
		return
	}

	// 特定客户端不处理
	if UnvalidCacheItemsUARegex.MatchString(c.GetHeader("User-Agent")) {
		return
	}

	// 解析 ItemId
	itemInfo, err := resolveItemInfo(c, RouteItems)
	if err != nil {
		return
	}
	// logs.Info("itemInfo 解析结果: %s", itemInfo)

	// coverMediaSources 解析 PlaybackInfo 中的 MediaSources 属性
	// 并覆盖到当前请求的响应中
	// 成功覆盖时, 返回 true
	coverMediaSources := func(info *jsons.Item) bool {
		cacheMs, iok := info.Attr("MediaSources").Done()
		if !iok || cacheMs.Type() != jsons.JsonTypeArr {
			return false
		}
		resJson.Put("MediaSources", cacheMs)
		c.Writer.Header().Del("Content-Length")
		return true
	}

	// 获取附带转码信息的 PlaybackInfo 数据
	spaceCache, ok := upstream.getPlaybackInfoByCacheSpace(itemInfo)
	if ok {
		cacheBody, serr := spaceCache.JsonBody()
		if serr == nil && coverMediaSources(cacheBody) {
			return
		}
	}

	// 缓存空间中没有当前 Item 的 PlaybackInfo 数据, 手动请求
	bodyJson, err := upstream.fetchFullPlaybackInfo(c.Request.Context(), itemInfo)
	if err != nil {
		logs.Warn("更新 Items 缓存失败: %v", err)
		return
	}
	coverMediaSources(bodyJson)
}

// fetchFullPlaybackInfo 复用响应处理和缓存取得原始 Path，不从客户端展示响应反推地址。
func (upstream *Session) fetchFullPlaybackInfo(ctx context.Context, itemInfo ItemInfo) (*jsons.Item, error) {
	u, err := url.Parse(itemInfo.PlaybackInfoUri)
	if err != nil {
		return nil, fmt.Errorf("PlaybackInfo 地址异常: %v, URI: %s", err, itemInfo.PlaybackInfoUri)
	}
	q := u.Query()
	q.Del("MediaSourceId")
	u.RawQuery = q.Encode()

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(PlaybackCommonPayload))
	if err != nil {
		return nil, fmt.Errorf("创建全量 PlaybackInfo 请求失败: %v", err)
	}
	request.Header.Set("Content-Type", "text/plain")
	request.Header.Set("Content-Length", strconv.Itoa(len(PlaybackCommonPayload)))
	request.Header.Set("User-Agent", "Go-http-client/1.1")
	if itemInfo.ApiKeyType == Header {
		request.Header.Set(itemInfo.ApiKeyName, itemInfo.ApiKey)
	}
	if upstream.cacheEnabled() {
		if response, ok := upstream.Cache.GetRequestCache(request); ok {
			return response.JsonBody()
		}
	}

	res, header := upstream.RawFetch(ctx, u.String(), http.MethodPost, request.Header.Clone(), request.Body)
	if res.Code != http.StatusOK {
		return nil, fmt.Errorf("获取全量 PlaybackInfo 失败: %s", res.Msg)
	}
	mediaSources, ok := res.Data.Attr("MediaSources").Done()
	if !ok || mediaSources.Type() != jsons.JsonTypeArr {
		return nil, errors.New("获取不到 MediaSources 属性")
	}
	itemInfo.MsInfo = MsInfo{Empty: true}
	if upstream.rewritePlaybackInfo(ctx, itemInfo, mediaSources) {
		res, _ = upstream.RawFetch(ctx, u.String(), http.MethodPost, request.Header.Clone(), io.NopCloser(strings.NewReader(PlaybackCommonPayload)))
		if res.Code != http.StatusOK {
			return nil, fmt.Errorf("获取全量 PlaybackInfo 失败: %s", res.Msg)
		}
		return res.Data, nil
	}
	if upstream.cacheEnabled() {
		request.Body, _ = request.GetBody()
		body := res.Data.Bytes()
		header.Set("Content-Length", strconv.Itoa(len(body)))
		upstream.Cache.PutRequestCache(request, http.StatusOK, body, header)
	}
	return res.Data, nil
}

// calcPlaybackInfoSpaceCacheKey 根据请求的 Item 信息计算 PlaybackInfo 在缓存空间中的 key
func calcPlaybackInfoSpaceCacheKey(itemInfo ItemInfo) string {
	return itemInfo.Id + "_" + itemInfo.ApiKey
}

// getPlaybackInfoByCacheSpace 从缓存空间中获取 PlaybackInfo 信息
func (upstream *Session) getPlaybackInfoByCacheSpace(itemInfo ItemInfo) (cache.RespCache, bool) {
	spaceCache, ok := upstream.Cache.GetSpaceCache(PlaybackCacheSpace, calcPlaybackInfoSpaceCacheKey(itemInfo))
	if !ok {
		return nil, false
	}
	return spaceCache, true
}
