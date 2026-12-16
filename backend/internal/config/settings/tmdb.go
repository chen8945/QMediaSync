package settings

import (
	"context"
	"errors"

	"qmediasync/internal/models"
	"qmediasync/internal/providers/tmdb"
)

// NewTmdbClient 基于刮削设置快照与生效的出站代理构造独立 TMDB 客户端。
func NewTmdbClient(s *models.ScrapeSettings, httpProxy string) (*tmdb.Client, error) {
	if s == nil {
		return nil, errors.New("刮削设置为空，无法创建 TMDB 客户端")
	}
	return tmdb.NewClient(
		s.GetTmdbApiKey(),
		s.GetTmdbAccessToken(),
		s.GetTmdbApiUrl(),
		s.GetTmdbLanguage(),
		s.GetProxyUrl(httpProxy),
	)
}

// TestTmdb 测试独立草稿 TMDB 客户端连通性，不发布业务配置。
func TestTmdb(ctx context.Context, s *models.ScrapeSettings, httpProxy string) bool {
	client, err := NewTmdbClient(s, httpProxy)
	if err != nil {
		return false
	}
	defer client.Close()
	return client.TestToken(ctx)
}
