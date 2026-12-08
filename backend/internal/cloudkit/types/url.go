package types

import (
	"fmt"
	"net/url"
	"path"
	"strings"
)

// V115PlaybackDirectory 是 115 根目录下保留的多端播放临时目录。
const V115PlaybackDirectory = "/多端播放"

// IsV115PlaybackPath 判断 115 完整路径是否位于多端播放临时目录中。
// 115 列表和详情可能省略首个斜杠；调用方负责限制来源为 115。
func IsV115PlaybackPath(remotePath string) bool {
	if remotePath == "" {
		return false
	}
	remotePath = path.Clean("/" + strings.ReplaceAll(remotePath, "\\", "/"))
	return remotePath == V115PlaybackDirectory || strings.HasPrefix(remotePath, V115PlaybackDirectory+"/")
}

// MakeOpenListUrl 构造 OpenList 下载链接并对路径分段进行 URL 编码。
func MakeOpenListUrl(baseUrl, sign, fileId string) string {
	// 去掉 baseURL 末尾的 /
	baseUrl = strings.TrimSuffix(baseUrl, "/")
	// 去掉 fileId 首尾的 /
	fileId = strings.Trim(fileId, "/")
	// 把 fileId 用 / 分隔，分隔后的每一段都做 URL 编码
	parts := strings.Split(fileId, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	fileId = strings.Join(parts, "/")
	rawURL := fmt.Sprintf("%s/d/%s", baseUrl, fileId)
	if sign != "" {
		rawURL += "?sign=" + sign
	}
	return rawURL
}
