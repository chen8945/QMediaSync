package syncstrm

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

const (
	// DefaultStrmDirPerm 与 DefaultStrmFilePerm 严格保持 0777 媒体/STRM 权限契约，绝不收紧。
	DefaultStrmDirPerm  os.FileMode = 0777
	DefaultStrmFilePerm os.FileMode = 0777
)

// StrmContentBuilder 是全站唯一的 STRM 播放内容构造器，统一支持 115 / baidupan / openlist / local 四类来源。
type StrmContentBuilder struct {
	SourceType     models.SourceType
	StrmBaseURL    string
	AccountBaseURL string
	AccountUserID  string
	AddPathMode    int
}

// NewStrmContentBuilder 从配置与账号构造 STRM 内容生成器。
func NewStrmContentBuilder(sourceType models.SourceType, strmBaseURL string, addPathMode int, account *models.Account) StrmContentBuilder {
	b := StrmContentBuilder{
		SourceType:  sourceType,
		StrmBaseURL: strmBaseURL,
		AddPathMode: addPathMode,
	}
	if account != nil {
		if b.SourceType == "" {
			b.SourceType = account.SourceType
		}
		b.AccountBaseURL = account.BaseUrl
		b.AccountUserID = account.UserId
	}
	return b
}

// Build 为给定文件构造 STRM 播放内容；保留 115 文件名/路径空格并规范编码 query。
func (b StrmContentBuilder) Build(file *SyncFileCache) (string, error) {
	if file == nil {
		return "", errors.New("文件信息为空，无法生成 STRM 内容")
	}
	source := b.SourceType
	if source == "" {
		source = file.SourceType
	}
	switch source {
	case models.SourceType115:
		return b.buildProxyURL("/115/url/video", file)
	case models.SourceTypeBaiduPan:
		return b.buildProxyURL("/baidupan/url/video", file)
	case models.SourceTypeOpenList:
		baseURL := b.StrmBaseURL
		if baseURL == "" {
			baseURL = b.AccountBaseURL
		}
		baseURL = strings.TrimSuffix(baseURL, "/")
		if baseURL == "" {
			return "", errors.New("OpenList 缺少 STRM 直连地址")
		}
		return cloudtypes.MakeOpenListUrl(baseURL, file.OpenlistSign, file.GetFileId()), nil
	case models.SourceTypeLocal:
		fullPath := file.GetFileId()
		if fullPath == "" {
			fullPath = file.GetFullRemotePath()
		}
		if fullPath == "" {
			return "", errors.New("本地文件缺少完整路径")
		}
		if runtime.GOOS == "windows" {
			fullPath = strings.ReplaceAll(fullPath, "/", "\\")
		}
		return fullPath, nil
	default:
		return "", fmt.Errorf("不支持的 STRM 存储来源：%s", source)
	}
}

// BuildString 构造 STRM 播放内容；失败时返回空字符串以兼容驱动接口。
func (b StrmContentBuilder) BuildString(file *SyncFileCache) string {
	content, err := b.Build(file)
	if err != nil {
		return ""
	}
	return content
}

func (b StrmContentBuilder) buildProxyURL(pathPrefix string, file *SyncFileCache) (string, error) {
	u, err := url.Parse(b.StrmBaseURL)
	if err != nil {
		return "", fmt.Errorf("解析 STRM 直连地址失败：%w", err)
	}
	if b.StrmBaseURL != "" && (u.Scheme == "" || u.Host == "") {
		return "", fmt.Errorf("STRM 直连地址无效：%s", b.StrmBaseURL)
	}
	ext := filepath.Ext(file.FileName)
	u.Path = fmt.Sprintf("%s%s", pathPrefix, ext)
	params := url.Values{}
	params.Add("pickcode", file.PickCode)
	params.Add("userid", b.AccountUserID)
	if pathValue := StrmQueryPathValue(b.AddPathMode, file.GetFullRemotePath(), file.FileName); pathValue != "" {
		params.Add("path", pathValue)
	}
	u.RawQuery = encodeStrmQueryPathLast(params)
	return u.String(), nil
}

// ParseStrmContent 解析 STRM 文本内容中的 URL 与关键参数。
func ParseStrmContent(raw string) (*StrmData, error) {
	parsedURL, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	queryParams := parsedURL.Query()
	return &StrmData{
		UrlPath:  parsedURL.Path,
		RawQuery: parsedURL.RawQuery,
		PickCode: queryParams.Get("pickcode"),
		UserId:   queryParams.Get("userid"),
		Sign:     queryParams.Get("sign"),
		Path:     queryParams.Get("path"),
		BaseUrl:  fmt.Sprintf("%s://%s", parsedURL.Scheme, parsedURL.Host),
	}, nil
}

// CompareExisting 比对磁盘上已有 STRM 文件是否与当前期望内容一致。
// 返回 unchanged=true 表示无需重写，reason 说明需要重写时的差异原因。
func (b StrmContentBuilder) CompareExisting(localFilePath string, file *SyncFileCache) (unchanged bool, reason string) {
	if localFilePath == "" {
		return false, "目标 STRM 文件不存在"
	}
	data, err := os.ReadFile(localFilePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, "目标 STRM 文件不存在"
		}
		return false, fmt.Sprintf("读取 STRM 文件失败：%v", err)
	}
	if file == nil {
		return false, "文件信息为空"
	}
	source := file.SourceType
	if source == "" {
		source = b.SourceType
	}
	switch source {
	case models.SourceTypeOpenList, models.SourceTypeLocal:
		builder := b
		builder.SourceType = source
		expected, buildErr := builder.Build(file)
		if buildErr != nil {
			return false, fmt.Sprintf("构建期望 STRM 内容失败：%s", helpers.SafeLogError(buildErr))
		}
		actual := strings.TrimSpace(string(data))
		expected = strings.TrimSpace(expected)
		if actual == expected {
			return true, ""
		}
		return false, describeDirectStrmMismatch(source, actual, expected)
	case models.SourceType115, models.SourceTypeBaiduPan:
		strmData, parseErr := ParseStrmContent(string(data))
		if parseErr != nil {
			return false, fmt.Sprintf("解析 STRM 文件失败：%s", helpers.SafeLogError(parseErr))
		}
		expectedPath := StrmQueryPathValue(b.AddPathMode, file.GetFullRemotePath(), file.FileName)
		if expectedPath != "" {
			if strmData.Path != expectedPath {
				return false, fmt.Sprintf("STRM 路径参数不一致，期望=%s，实际=%s", expectedPath, strmData.Path)
			}
		} else if strmData.Path != "" {
			return false, fmt.Sprintf("STRM 包含路径参数 %s，但当前已关闭添加路径", strmData.Path)
		}
		baseURL := strings.TrimSuffix(b.StrmBaseURL, "/")
		if strmData.BaseUrl != baseURL {
			return false, fmt.Sprintf("STRM 主机名不一致，期望=%s，实际=%s", baseURL, strmData.BaseUrl)
		}
		if strmData.PickCode == "" {
			return false, fmt.Sprintf("STRM 内容缺少 PickCode：%s，将补全", strmData.PickCode)
		}
		if strmData.PickCode != file.PickCode {
			return false, fmt.Sprintf("STRM 内容 PickCode 与本地不一致，本地：%s，远程：%s", file.PickCode, strmData.PickCode)
		}
		if strmData.UserId != b.AccountUserID {
			return false, fmt.Sprintf("STRM 用户 ID 不一致，期望=%s，实际=%s", b.AccountUserID, strmData.UserId)
		}
		ext := filepath.Ext(file.FileName)
		if !strings.HasSuffix(strmData.UrlPath, ext) {
			return false, fmt.Sprintf("STRM URL 路径 %s 未以 %s 结尾", strmData.UrlPath, ext)
		}
		expectedRawQuery := expectedStrmQueryForSyncFile(b.AddPathMode, file, b.AccountUserID)
		if strmData.RawQuery != expectedRawQuery {
			return false, fmt.Sprintf("STRM query 规范不一致，期望=%s，实际=%s", expectedRawQuery, strmData.RawQuery)
		}
		return true, ""
	default:
		return true, ""
	}
}

func describeDirectStrmMismatch(source models.SourceType, actual, expected string) string {
	if source == models.SourceTypeLocal {
		return "本地 STRM 目标路径与当前源文件不一致"
	}
	if actual == "" {
		return "OpenList STRM 内容为空"
	}
	actualData, actualErr := ParseStrmContent(actual)
	expectedData, expectedErr := ParseStrmContent(expected)
	if actualErr != nil || expectedErr != nil || actualData.BaseUrl == "://" || expectedData.BaseUrl == "://" {
		return "OpenList STRM 内容格式不一致"
	}
	if actualData.BaseUrl != expectedData.BaseUrl {
		return helpers.RedactSensitiveLog(fmt.Sprintf("OpenList STRM 主机地址不一致，期望=%s，实际=%s", expectedData.BaseUrl, actualData.BaseUrl))
	}
	if actualData.UrlPath != expectedData.UrlPath {
		return helpers.RedactSensitiveLog(fmt.Sprintf("OpenList STRM 路径不一致，期望=%s，实际=%s", expectedData.UrlPath, actualData.UrlPath))
	}
	if actualData.Sign != expectedData.Sign {
		return "OpenList STRM 签名参数已变更"
	}
	return "OpenList STRM 内容与期望不一致"
}

// StrmWriter 是全站唯一的原子 STRM 文件写入器，保持媒体/STRM 目录 0777 权限不变。
type StrmWriter struct {
	DirPerm  os.FileMode
	FilePerm os.FileMode
}

// NewStrmWriter 创建默认保持 0777 媒体/STRM 权限的原子写入器。
func NewStrmWriter() StrmWriter {
	return StrmWriter{
		DirPerm:  DefaultStrmDirPerm,
		FilePerm: DefaultStrmFilePerm,
	}
}

// WriteAtomic 以同目录临时文件 + Rename 方式原子写入 .strm 文件，并同步文件修改时间。
func (w StrmWriter) WriteAtomic(targetPath string, content string, mtime int64) error {
	if targetPath == "" {
		return errors.New("STRM 目标文件路径为空")
	}
	if content == "" {
		return errors.New("生成 STRM 文件内容失败")
	}
	dirPerm := w.DirPerm
	if dirPerm == 0 {
		dirPerm = DefaultStrmDirPerm
	}
	filePerm := w.FilePerm
	if filePerm == 0 {
		filePerm = DefaultStrmFilePerm
	}

	dir := filepath.Dir(targetPath)
	if dir != "" && dir != "." {
		if err := helpers.CreateDirWithPerm(dir, dirPerm); err != nil {
			return fmt.Errorf("创建 STRM 目录失败：%w", err)
		}
	}

	tmpFile, err := os.CreateTemp(dir, ".qms-strm-*.tmp")
	if err != nil {
		return fmt.Errorf("创建 STRM 临时文件失败：%w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.WriteString(content); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("写入 STRM 临时文件失败：%w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("关闭 STRM 临时文件失败：%w", err)
	}
	if err := os.Chmod(tmpPath, filePerm); err != nil {
		return fmt.Errorf("设置 STRM 文件权限失败：%w", err)
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return fmt.Errorf("原子替换 STRM 文件失败：%w", err)
	}
	cleanupTmp = false

	if mtime > 0 {
		ts := time.UnixMilli(mtime)
		if err := os.Chtimes(targetPath, ts, ts); err != nil {
			return fmt.Errorf("修改 STRM 文件时间失败：%w", err)
		}
	}
	return nil
}
