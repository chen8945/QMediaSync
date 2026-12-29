package mediautil

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"qmediasync/internal/logging"
)

type FFprobeStream struct {
	Index              int               `json:"index"`
	CodecName          string            `json:"codec_name"`
	CodecLongName      string            `json:"codec_long_name"`
	CodecType          string            `json:"codec_type"`
	CodecTagString     string            `json:"codec_tag_string"`
	CodecTag           string            `json:"codec_tag"`
	RFrameRate         string            `json:"r_frame_rate"`   // 原始有理数帧率串，如 "30000/1001"
	AvgFrameRate       string            `json:"avg_frame_rate"` // 平均有理数帧率串，如 "30000/1001"
	TimeBase           string            `json:"time_base"`
	StartTime          string            `json:"start_time"`
	Duration           string            `json:"duration"`
	DurationTS         float64           `json:"duration_ts"`
	Width              int64             `json:"width"`
	Height             int64             `json:"height"`
	Channels           int64             `json:"channels"`
	SampleRate         string            `json:"sample_rate"` // 音频采样率字符串，单位：Hz
	PixelFormat        string            `json:"pix_fmt"`
	DisplayAspectRatio string            `json:"display_aspect_ratio"`
	BitRate            string            `json:"bit_rate"` // 流码率字符串，单位：bps
	NB_Frames          string            `json:"nb_frames"`
	Tags               map[string]string `json:"tags"`
}

type FFprobeFormat struct {
	Filename       string            `json:"filename"`
	NbStreams      int               `json:"nb_streams"`
	NbPrograms     int               `json:"nb_programs"`
	NbStreamGroups int               `json:"nb_stream_groups"`
	FormatName     string            `json:"format_name"`
	FormatLongName string            `json:"format_long_name"`
	StartTime      string            `json:"start_time"`
	Duration       string            `json:"duration"`
	Size           string            `json:"size"`
	BitRate        string            `json:"bit_rate"`
	ProbeScore     int               `json:"probe_score"`
	Tags           map[string]string `json:"tags"`
}
type FFprobeJson struct {
	Streams []FFprobeStream `json:"streams"`
	Format  FFprobeFormat   `json:"format"`
}

const (
	// DefaultFFprobeTimeout 在调用方未设置超时时限制单次 ffprobe 的最长执行耗时。
	DefaultFFprobeTimeout = 30 * time.Second
	ffprobeWaitDelay      = 2 * time.Second
	ffprobeMaxStdoutBytes = 16 << 20
	ffprobeMaxStderrBytes = 64 << 10
)

// FFprobeOptions 控制 ffprobe 执行时的 HTTP 请求头、User-Agent 与超时预算。
type FFprobeOptions struct {
	UserAgent string
	Headers   map[string]string
	Timeout   time.Duration
}

var ffprobeCommandContext = exec.CommandContext

type ffprobeLimitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *ffprobeLimitedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return len(p), nil
	}
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		b.truncated = true
		_, _ = b.buf.Write(p[:remaining])
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

// GetFFprobeJson 使用默认上下文与超时提取视频文件的视频、音频、字幕流信息。
func GetFFprobeJson(videoUrl string) (*FFprobeJson, error) {
	return GetFFprobeJSONContext(context.Background(), videoUrl, FFprobeOptions{})
}

// GetFFprobeJSONWithUserAgent 以显式上下文和 User-Agent 直接调用 ffprobe 解析远端直链或本地文件。
func GetFFprobeJSONWithUserAgent(ctx context.Context, targetURL, userAgent string) (*FFprobeJson, error) {
	return GetFFprobeJSONContext(ctx, targetURL, FFprobeOptions{UserAgent: userAgent})
}

// GetFFprobeJSONContext 以显式上下文、请求选项和超时控制执行 ffprobe 并解析 JSON 输出。
func GetFFprobeJSONContext(ctx context.Context, target string, opts FFprobeOptions) (*FFprobeJson, error) {
	if strings.TrimSpace(target) == "" {
		return nil, errors.New("ffprobe 目标地址不能为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx := ctx
	var cancel context.CancelFunc
	if opts.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
	} else if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		runCtx, cancel = context.WithTimeout(ctx, DefaultFFprobeTimeout)
	}
	if cancel != nil {
		defer cancel()
	}

	args, secrets := buildFFprobeArgs(target, opts)
	safeTarget := redactFFprobeTarget(target)
	if logger := currentLogger(); logger != nil {
		logger.Infof("ffprobe 查询媒体信息：%s", safeTarget)
	}

	cmd := ffprobeCommandContext(runCtx, "ffprobe", args...)
	stdout := &ffprobeLimitedBuffer{limit: ffprobeMaxStdoutBytes}
	stderr := &ffprobeLimitedBuffer{limit: ffprobeMaxStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = ffprobeWaitDelay
	procCleanup := prepareFFprobeProcess(cmd)

	runErr := cmd.Start()
	if runErr == nil {
		procCleanup.attach(cmd)
		runErr = cmd.Wait()
	}
	procCleanup.close()

	if runErr != nil {
		err := runErr
		if ctxErr := runCtx.Err(); ctxErr != nil {
			redactedErr := fmt.Errorf("执行 ffprobe 命令失败（target=%s）：%w", safeTarget, ctxErr)
			if logger := currentLogger(); logger != nil {
				logger.Errorf("%s", redactedErr.Error())
			}
			return nil, redactedErr
		}
		detail := redactFFprobeText(strings.TrimSpace(stderr.buf.String()), secrets)
		safeErr := redactFFprobeText(logging.SafeLogError(err, secrets...), secrets)
		var wrapped error
		if detail != "" {
			wrapped = fmt.Errorf("执行 ffprobe 命令失败（target=%s）：%s（stderr=%s）", safeTarget, safeErr, detail)
		} else {
			wrapped = fmt.Errorf("执行 ffprobe 命令失败（target=%s）：%s", safeTarget, safeErr)
		}
		if logger := currentLogger(); logger != nil {
			logger.Errorf("%s", wrapped.Error())
		}
		return nil, wrapped
	}

	if stdout.truncated {
		err := fmt.Errorf("ffprobe 输出超过上限（target=%s）", safeTarget)
		if logger := currentLogger(); logger != nil {
			logger.Errorf("%s", err.Error())
		}
		return nil, err
	}

	var ffprobeJson FFprobeJson
	if err := json.Unmarshal(stdout.buf.Bytes(), &ffprobeJson); err != nil {
		safeErr := redactFFprobeText(logging.SafeLogError(err, secrets...), secrets)
		wrapped := fmt.Errorf("解析 ffprobe 输出失败（target=%s）：%s", safeTarget, safeErr)
		if logger := currentLogger(); logger != nil {
			logger.Errorf("%s", wrapped.Error())
		}
		return nil, wrapped
	}
	return &ffprobeJson, nil
}

func isFFprobeHTTPTarget(target string) bool {
	u, err := url.Parse(strings.TrimSpace(target))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "http" || scheme == "https") && u.Hostname() != ""
}

func sanitizeFFprobeHeaderToken(raw string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\x00' {
			return -1
		}
		return r
	}, raw)
}

func validFFprobeHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if r <= 0x20 || r >= 0x7f || r == ':' {
			return false
		}
	}
	return true
}

func buildFFprobeArgs(target string, opts FFprobeOptions) ([]string, []string) {
	args := []string{"-v", "error", "-print_format", "json", "-show_streams", "-show_format"}
	secrets := collectFFprobeSecrets(target, opts)

	if isFFprobeHTTPTarget(target) {
		ua := strings.TrimSpace(sanitizeFFprobeHeaderToken(opts.UserAgent))
		var headerKeys []string
		for k := range opts.Headers {
			headerKeys = append(headerKeys, k)
		}
		slices.Sort(headerKeys)

		var headerBuilder strings.Builder
		for _, rawKey := range headerKeys {
			key := strings.TrimSpace(sanitizeFFprobeHeaderToken(rawKey))
			if !validFFprobeHeaderName(key) {
				continue
			}
			val := strings.TrimSpace(sanitizeFFprobeHeaderToken(opts.Headers[rawKey]))
			if strings.EqualFold(key, "User-Agent") {
				if ua == "" && val != "" {
					ua = val
				}
				continue
			}
			if val == "" {
				continue
			}
			headerBuilder.WriteString(key)
			headerBuilder.WriteString(": ")
			headerBuilder.WriteString(val)
			headerBuilder.WriteString("\r\n")
		}
		if ua != "" {
			args = append(args, "-user_agent", ua)
		}
		if headerBuilder.Len() > 0 {
			args = append(args, "-headers", headerBuilder.String())
		}
	}

	args = append(args, "-i", target)
	return args, secrets
}

func collectFFprobeSecrets(target string, opts FFprobeOptions) []string {
	var secrets []string
	addSecret := func(v string) {
		v = strings.TrimSpace(v)
		if len(v) >= 4 {
			secrets = append(secrets, v)
		}
	}
	if u, err := url.Parse(strings.TrimSpace(target)); err == nil {
		if u.User != nil {
			if pass, ok := u.User.Password(); ok {
				addSecret(pass)
			}
		}
		if u.RawQuery != "" {
			addSecret(u.RawQuery)
			for _, values := range u.Query() {
				for _, v := range values {
					addSecret(v)
				}
			}
		}
	}
	if ua := strings.TrimSpace(sanitizeFFprobeHeaderToken(opts.UserAgent)); ua != "" {
		if strings.Contains(strings.ToLower(ua), "token") || strings.Contains(strings.ToLower(ua), "secret") || strings.Contains(strings.ToLower(ua), "bearer") {
			addSecret(ua)
		}
	}
	for k, v := range opts.Headers {
		lower := strings.ToLower(k)
		if strings.Contains(lower, "auth") || strings.Contains(lower, "token") || strings.Contains(lower, "cookie") || strings.Contains(lower, "secret") || strings.Contains(lower, "key") {
			addSecret(v)
		}
	}
	return secrets
}

func redactFFprobeTarget(target string) string {
	trimmed := strings.TrimSpace(target)
	if u, err := url.Parse(trimmed); err == nil && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) && u.Hostname() != "" {
		sanitized := url.URL{
			Scheme: u.Scheme,
			Host:   u.Host,
			Path:   u.Path,
		}
		return logging.RedactSensitiveLog(sanitized.String())
	}
	return logging.RedactSensitiveLog(trimmed)
}

func redactFFprobeText(text string, secrets []string) string {
	result := logging.RedactSensitiveLog(text)
	for _, secret := range secrets {
		if secret != "" {
			result = strings.ReplaceAll(result, secret, "[REDACTED]")
		}
	}
	return result
}

// isHDRFormat 检测是否为 HDR 格式
func IsHDRFormat(pixelFormat string) bool {
	hdrFormats := map[string]bool{
		"yuv420p10le": true,
		"yuv420p10be": true,
		"yuv422p10le": true,
		"yuv422p10be": true,
		"yuv444p10le": true,
		"yuv444p10be": true,
		"yuv420p12le": true,
		"yuv420p12be": true,
		"yuv422p12le": true,
		"yuv422p12be": true,
		"yuv444p12le": true,
		"yuv444p12be": true,
		"gbrp10le":    true,
		"gbrp10be":    true,
		"gbrp12le":    true,
		"gbrp12be":    true,
		"p010le":      true,
		"p010be":      true,
		"p012le":      true,
		"p012be":      true,
	}

	return hdrFormats[pixelFormat]
}

// 常见宽高比映射
var commonAspectRatios = map[string][]string{
	"16:9":  {"16:9", "1.78:1", "1.78"},
	"16:10": {"16:10", "1.6:1", "1.6"},
	"4:3":   {"4:3", "1.33:1", "1.33"},
	"21:9":  {"21:9", "2.33:1", "2.33", "64:27"},
	"18:9":  {"18:9", "2:1", "2.0"},
	"3:2":   {"3:2", "1.5:1", "1.5"},
	"1:1":   {"1:1", "1.0"},
}

// CalculateStandardAspectRatio 计算并返回标准化的宽高比
func CalculateStandardAspectRatio(width, height int) string {
	if width == 0 || height == 0 {
		return "Unknown"
	}

	// 计算精确宽高比
	exactRatio := float64(width) / float64(height)

	// 匹配最常见的宽高比
	return matchCommonAspectRatio(width, height, exactRatio)
}

// 匹配常见宽高比
func matchCommonAspectRatio(width, height int, exactRatio float64) string {
	// 容差范围
	tolerance := 0.05

	// 检查常见宽高比
	for standard := range commonAspectRatios {
		// 解析标准宽高比
		stdWidth, stdHeight := parseAspectRatio(standard)
		if stdWidth == 0 || stdHeight == 0 {
			continue
		}

		stdRatio := float64(stdWidth) / float64(stdHeight)

		// 检查是否在容差范围内
		if math.Abs(exactRatio-stdRatio) <= tolerance {
			return standard
		}
	}

	// 如果没有匹配到常见比例，返回计算出的简化比例
	gcd := calculateGCD(width, height)
	return fmt.Sprintf("%d:%d", width/gcd, height/gcd)
}

// 解析宽高比字符串
func parseAspectRatio(ratio string) (int, int) {
	var w, h int
	_, err := fmt.Sscanf(ratio, "%d:%d", &w, &h)
	if err != nil {
		return 0, 0
	}
	return w, h
}

// 计算最大公约数
func calculateGCD(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// ResolutionDetector 分辨率检测器
type ResolutionDetector struct {
	tolerance int // 容差像素
}

func NewResolutionDetector(tolerance int) *ResolutionDetector {
	return &ResolutionDetector{
		tolerance: tolerance,
	}
}

// VideoResolution 视频分辨率信息
type VideoResolution struct {
	StandardName string // 标准名称："1080p", "2160p" 等
	CommonName   string // 通用名称："Full HD", "4K" 等
	Width        int    // 宽度
	Height       int    // 高度
	IsStandard   bool   // 是否为标准分辨率
}

// 完整的分辨率标准库
var resolutionLibrary = []VideoResolution{
	// 8K 系列
	{StandardName: "4320p", CommonName: "8K UHD", Width: 7680, Height: 4320, IsStandard: true},
	{StandardName: "4320p", CommonName: "8K", Width: 7680, Height: 4320, IsStandard: true},

	// 5K 系列
	{StandardName: "2880p", CommonName: "5K", Width: 5120, Height: 2880, IsStandard: true},

	// 4K 系列
	{StandardName: "2160p", CommonName: "4K UHD", Width: 3840, Height: 2160, IsStandard: true},
	{StandardName: "2160p", CommonName: "4K DCI", Width: 4096, Height: 2160, IsStandard: true},
	{StandardName: "2160p", CommonName: "4K", Width: 3840, Height: 2160, IsStandard: true},

	// 2K 系列
	{StandardName: "1440p", CommonName: "2K QHD", Width: 2560, Height: 1440, IsStandard: true},
	{StandardName: "1080p", CommonName: "2K DCI", Width: 2048, Height: 1080, IsStandard: true},

	// 1080p 系列
	{StandardName: "1080p", CommonName: "Full HD", Width: 1920, Height: 1080, IsStandard: true},
	{StandardName: "1080p", CommonName: "FHD", Width: 1920, Height: 1080, IsStandard: true},

	// 720p 系列
	{StandardName: "720p", CommonName: "HD", Width: 1280, Height: 720, IsStandard: true},
	{StandardName: "720p", CommonName: "HD Ready", Width: 1280, Height: 720, IsStandard: true},

	// 480p 系列
	{StandardName: "480p", CommonName: "SD", Width: 640, Height: 480, IsStandard: true},
	{StandardName: "480p", CommonName: "NTSC", Width: 720, Height: 480, IsStandard: false},
	{StandardName: "480p", CommonName: "PAL", Width: 768, Height: 576, IsStandard: false},

	// 低分辨率
	{StandardName: "360p", CommonName: "nHD", Width: 640, Height: 360, IsStandard: true},
	{StandardName: "240p", CommonName: "240p", Width: 426, Height: 240, IsStandard: true},
	{StandardName: "144p", CommonName: "144p", Width: 256, Height: 144, IsStandard: true},
}

// DetectResolution 检测分辨率（增强版）
func (d *ResolutionDetector) DetectResolution(width, height int) *VideoResolution {
	// 优先精确匹配
	for _, resolution := range resolutionLibrary {
		if width == resolution.Width && height == resolution.Height {
			return &resolution
		}
	}

	// 容差匹配宽度
	for _, resolution := range resolutionLibrary {
		if math.Abs(float64(width)-float64(resolution.Width)) <= float64(d.tolerance) {
			// 检查宽高比是否合理
			expectedHeight := (width * resolution.Height) / resolution.Width
			if math.Abs(float64(height)-float64(expectedHeight)) <= float64(d.tolerance) {
				result := resolution
				result.Width = width
				result.Height = height
				result.IsStandard = false
				return &result
			}
		}
	}

	// 基于宽度和常见宽高比判断
	return d.estimateByWidthAndRatio(width, height)
}

// 基于宽度和宽高比估算
func (d *ResolutionDetector) estimateByWidthAndRatio(width, height int) *VideoResolution {
	aspectRatio := float64(width) / float64(height)

	var standardName, commonName string
	var estimatedHeight int

	// 根据宽高比分类
	switch {
	case aspectRatio >= 2.3: // 超宽屏（21:9）
		estimatedHeight = (width * 9) / 21
		commonName = "Ultra Wide "
	case aspectRatio >= 1.7: // 宽屏（16:9）
		estimatedHeight = (width * 9) / 16
		commonName = "Widescreen "
	case aspectRatio >= 1.5: // 3:2
		estimatedHeight = (width * 2) / 3
		commonName = "3:2 "
	case aspectRatio >= 1.3: // 4:3
		estimatedHeight = (width * 3) / 4
		commonName = "4:3 "
	default: // 其他比例
		estimatedHeight = height
		commonName = "Custom "
	}

	// 确定标准高度分类
	switch {
	case estimatedHeight >= 2000:
		standardName = "2160p"
		commonName += "4K"
	case estimatedHeight >= 1000:
		standardName = "1080p"
		commonName += "Full HD"
	case estimatedHeight >= 700:
		standardName = "720p"
		commonName += "HD"
	case estimatedHeight >= 400:
		standardName = "480p"
		commonName += "SD"
	case estimatedHeight >= 300:
		standardName = "360p"
		commonName += "nHD"
	default:
		standardName = "240p"
		commonName += "Low Res"
	}

	return &VideoResolution{
		StandardName: standardName,
		CommonName:   commonName,
		Width:        width,
		Height:       estimatedHeight,
		IsStandard:   false,
	}
}

// GetSimpleResolutionName 获取简化的分辨率名称
func GetSimpleResolutionName(width int) string {
	switch {
	case width >= 7680:
		return "8K"
	case width >= 5120:
		return "5K"
	case width >= 3840:
		return "4k"
	case width >= 2560:
		return "2160p"
	case width >= 1920:
		return "1080p"
	case width >= 1280:
		return "720p"
	case width >= 720:
		return "480p"
	case width >= 640:
		return "360p"
	default:
		return "240p"
	}
}

func GetResolutionLevel(width, height int64) *VideoResolution {
	detector := NewResolutionDetector(64)
	resolution := detector.DetectResolution(int(width), int(height))
	return resolution
}

// CalculateBitrate 计算视频比特率 (bps)
func CalculateBitrate(stream *FFprobeStream, format *FFprobeFormat) (int64, error) {
	// 方法 1：直接使用流中的比特率
	if stream.BitRate != "" && stream.BitRate != "N/A" && stream.BitRate != "0" {
		bitrate, err := strconv.ParseInt(stream.BitRate, 10, 64)
		if err == nil && bitrate > 0 {
			return bitrate, nil
		}
	}

	// 方法 2：使用格式中的总比特率
	if format.BitRate != "" && format.BitRate != "N/A" && format.BitRate != "0" {
		bitrate, err := strconv.ParseInt(format.BitRate, 10, 64)
		if err == nil && bitrate > 0 {
			return bitrate, nil
		}
	}

	// 方法 3：通过文件大小和时长计算
	if format.Size != "" && format.Duration != "" {
		return calculateBitrateFromSizeAndDuration(format.Size, format.Duration)
	}

	// 方法 4：通过帧数和帧率估算
	if stream.NB_Frames != "" && stream.AvgFrameRate != "" {
		return estimateBitrateFromFrames(stream.NB_Frames, stream.AvgFrameRate, format.Size)
	}

	return 0, fmt.Errorf("无法计算比特率：信息不足")
}

// calculateBitrateFromSizeAndDuration 通过文件大小和时长计算比特率
func calculateBitrateFromSizeAndDuration(sizeStr, durationStr string) (int64, error) {
	size, err := strconv.ParseInt(sizeStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("解析文件大小失败：%v", err)
	}

	duration, err := strconv.ParseFloat(durationStr, 64)
	if err != nil {
		return 0, fmt.Errorf("解析时长失败：%v", err)
	}

	if duration <= 0 {
		return 0, fmt.Errorf("时长必须大于 0")
	}

	// 比特率 =（文件大小 * 8）/ 时长（bps）
	bitrate := float64(size) * 8 / duration
	return int64(math.Round(bitrate)), nil
}

// estimateBitrateFromFrames 通过帧数和帧率估算比特率
func estimateBitrateFromFrames(nbFramesStr, frameRateStr, sizeStr string) (int64, error) {
	nbFrames, err := strconv.ParseInt(nbFramesStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("解析帧数失败：%v", err)
	}

	frameRate, err := parseFrameRate(frameRateStr)
	if err != nil {
		return 0, fmt.Errorf("解析帧率失败：%v", err)
	}

	size, err := strconv.ParseInt(sizeStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("解析文件大小失败：%v", err)
	}

	if frameRate <= 0 || nbFrames <= 0 {
		return 0, fmt.Errorf("帧率和帧数必须大于 0")
	}

	// 时长 = 帧数 / 帧率
	duration := float64(nbFrames) / frameRate
	// 比特率 = (文件大小 * 8) / 时长
	bitrate := float64(size) * 8 / duration

	return int64(math.Round(bitrate)), nil
}

// parseFrameRate 解析帧率字符串（如 "30000/1001"）
func parseFrameRate(frameRateStr string) (float64, error) {
	// 如果是分数形式
	if matches := regexp.MustCompile(`^(\d+)/(\d+)$`).FindStringSubmatch(frameRateStr); len(matches) == 3 {
		numerator, _ := strconv.ParseFloat(matches[1], 64)
		denominator, _ := strconv.ParseFloat(matches[2], 64)
		if denominator != 0 {
			return numerator / denominator, nil
		}
	}

	// 如果是小数形式
	if value, err := strconv.ParseFloat(frameRateStr, 64); err == nil {
		return value, nil
	}

	return 0, fmt.Errorf("无法解析帧率：%s", frameRateStr)
}

// ParseDurationToSeconds 将 ffprobe 的 duration 格式化为秒
func ParseDurationToSeconds(durationStr string) (int64, error) {
	if durationStr == "" || durationStr == "N/A" {
		return 0, fmt.Errorf("duration 为空或不可用")
	}

	// 尝试直接解析为秒（浮点数）
	if seconds, err := strconv.ParseFloat(durationStr, 64); err == nil {
		return int64(math.Round(seconds)), nil
	}

	// 尝试解析时间格式（HH:MM:SS.ms 或 HH:MM:SS）
	if seconds, err := parseTimeFormat(durationStr); err == nil {
		return seconds, nil
	}

	return 0, fmt.Errorf("无法解析 duration 格式：%s", durationStr)
}

// parseTimeFormat 解析时间格式（HH:MM:SS.ms）
func parseTimeFormat(timeStr string) (int64, error) {
	parts := strings.Split(timeStr, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, fmt.Errorf("时间格式不正确")
	}

	var hours, minutes, seconds int64
	var err error

	// 处理不同的时间格式
	switch len(parts) {
	case 2: // MM:SS
		minutes, err = strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			return 0, err
		}
		seconds, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return 0, err
		}

	case 3: // HH:MM:SS 或 HH:MM:SS.ms
		hours, err = strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			return 0, err
		}
		minutes, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return 0, err
		}

		// 处理秒部分（可能包含毫秒）
		seconds, err = parseSecondsWithMilliseconds(parts[2])
		if err != nil {
			return 0, err
		}
	}

	totalSeconds := int64(hours*3600 + minutes*60 + seconds)
	return totalSeconds, nil
}

// parseSecondsWithMilliseconds 解析秒和毫秒
func parseSecondsWithMilliseconds(secondsStr string) (int64, error) {
	// 检查是否包含毫秒
	if strings.Contains(secondsStr, ".") {
		seconds, err := strconv.ParseFloat(secondsStr, 64)
		if err != nil {
			return 0, err
		}
		return int64(math.Round(seconds)), nil
	}
	// 没有毫秒，直接解析为整数
	seconds, err := strconv.ParseFloat(secondsStr, 64)
	if err != nil {
		return 0, err
	}
	return int64(math.Round(seconds)), nil
}
