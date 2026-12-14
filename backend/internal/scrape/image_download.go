package scrape

import (
	"context"
	"path/filepath"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
)

// DownloadImages 将图片映射（本地文件名 -> 远程 URL）下载到 parentPath。
func (s *ScrapeBase) DownloadImages(parentPath, ua string, fileList map[string]string) {
	var tmdbImageBaseURL string
	var proxyURL string
	if s != nil {
		tmdbImageBaseURL = s.settings.GetTmdbImageUrl()
		proxyURL = s.settings.GetProxyUrl(s.httpProxy)
	} else {
		settings := configsettings.GetScrapeSettingsSnapshot()
		tmdbImageBaseURL = settings.GetTmdbImageUrl()
		proxyURL = settings.GetProxyUrl(configsettings.GetHTTPProxy())
	}
	downloadScrapeImages(s.context(), proxyURL, parentPath, ua, tmdbImageBaseURL, fileList)
}

func downloadScrapeImages(ctx context.Context, proxyURL, parentPath, ua, tmdbImageBaseURL string, fileList map[string]string) {
	if ctx == nil {
		ctx = context.Background()
	}
	for fileName, url := range fileList {
		if ctx.Err() != nil {
			return
		}
		filePath := filepath.Join(parentPath, fileName)
		if url == "" || helpers.PathExists(filePath) || (tmdbImageBaseURL != "" && url == tmdbImageBaseURL) {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Warnf("图片 %s 已存在，或者 %s 为空，跳过下载", filePath, url)
			}
			continue
		}
		if err := helpers.DownloadFileWithProxy(ctx, proxyURL, url, filePath, ua); err != nil && helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("下载图片 %s 失败：%v", filePath, err)
		}
	}
}
