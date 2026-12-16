package scrape

import (
	"context"
	"errors"
	"fmt"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

func init() {
	RegisterHooks()
}

// RegisterHooks 向 models 注册由 internal/scrape 实现的重新刮削回调。
// app/bootstrap.go 在启动期显式调用，同时 init() 完成幂等默认注册以保证独立测试开箱可用。
func RegisterHooks() {
	models.RegisterReScrapeRunner(ReScrapeMediaFile)
}

// ReScrapeMediaFile 使用指定的名称、年份或 TMDB ID 重新校验媒体信息，并重置或标记回滚状态。
func ReScrapeMediaFile(ctx context.Context, sm *models.ScrapeMediaFile, name string, year int, tmdbId int64, season int, episode int) error {
	if sm == nil {
		return errors.New("刮削媒体记录为空")
	}
	sm.TmdbId = tmdbId
	sm.Name = name
	sm.Year = year

	settings := configsettings.GetScrapeSettingsSnapshot()
	tmdbClient, err := configsettings.NewTmdbClient(&settings, configsettings.GetHTTPProxy())
	if err != nil {
		return err
	}
	defer tmdbClient.Close()

	tmdbFailure := func(cause error) error {
		return &models.ScrapeTMDBError{
			Cause:   cause,
			Secrets: []string{settings.GetTmdbApiKey(), settings.GetTmdbAccessToken()},
		}
	}

	if sm.MediaType == models.MediaTypeTvShow {
		if tmdbId > 0 {
			tvDetail, detailErr := tmdbClient.GetTvDetail(ctx, tmdbId, settings.GetTmdbLanguage())
			if detailErr != nil {
				return tmdbFailure(detailErr)
			}
			if tvDetail == nil {
				return models.ErrScrapeMediaNotFound
			}
			sm.Name = tvDetail.Name
			sm.Year = helpers.ParseYearFromDate(tvDetail.FirstAirDate)
		} else {
			tvSearch, searchErr := tmdbClient.SearchTv(ctx, sm.Name, sm.Year, settings.GetTmdbLanguage(), true)
			if searchErr != nil {
				return tmdbFailure(searchErr)
			}
			if len(tvSearch.Results) > 1 {
				return fmt.Errorf("%w：名称 %s，年份 %d", models.ErrScrapeMediaAmbiguous, sm.Name, sm.Year)
			}
			if len(tvSearch.Results) > 0 {
				sm.TmdbId = tvSearch.Results[0].ID
			} else {
				return fmt.Errorf("%w：名称 %s，年份 %d", models.ErrScrapeMediaNotFound, sm.Name, sm.Year)
			}
		}
	} else {
		if sm.TmdbId > 0 {
			movieDetail, detailErr := tmdbClient.GetMovieDetail(ctx, sm.TmdbId, settings.GetTmdbLanguage())
			if detailErr != nil {
				return tmdbFailure(detailErr)
			}
			if movieDetail == nil {
				return models.ErrScrapeMediaNotFound
			}
			sm.Name = movieDetail.Title
			sm.Year = helpers.ParseYearFromDate(movieDetail.ReleaseDate)
		} else {
			movieSearch, searchErr := tmdbClient.SearchMovie(ctx, sm.Name, sm.Year, settings.GetTmdbLanguage(), true, false)
			if searchErr != nil {
				return tmdbFailure(searchErr)
			}
			if len(movieSearch.Results) > 1 {
				return fmt.Errorf("%w：名称 %s，年份 %d", models.ErrScrapeMediaAmbiguous, sm.Name, sm.Year)
			}
			if len(movieSearch.Results) > 0 {
				sm.TmdbId = movieSearch.Results[0].ID
			} else {
				return fmt.Errorf("%w：名称 %s，年份 %d", models.ErrScrapeMediaNotFound, sm.Name, sm.Year)
			}
		}
	}

	oldStatus := sm.Status
	if oldStatus == models.ScrapeMediaStatusScrapeFailed || oldStatus == models.ScrapeMediaStatusScanned {
		if err := sm.ApplyReScrapeReset(sm.MediaId); err != nil {
			return err
		}
		if sm.MediaType == models.MediaTypeTvShow && season > 0 {
			hasEdit := false
			tvSeason, seasonErr := tmdbClient.GetTvSeasonDetail(ctx, sm.TmdbId, season, settings.GetTmdbLanguage())
			if seasonErr != nil || tvSeason == nil {
				if seasonErr == nil {
					seasonErr = models.ErrScrapeMediaNotFound
				} else {
					seasonErr = tmdbFailure(seasonErr)
				}
				return fmt.Errorf("查询 TMDB 剧集第 %d 季失败：%w", season, seasonErr)
			}
			sm.SeasonNumber = season
			hasEdit = true

			if episode > 0 {
				tvEpisode, episodeErr := tmdbClient.GetTvEpisodeDetail(ctx, sm.TmdbId, season, episode, settings.GetTmdbLanguage())
				if episodeErr != nil || tvEpisode == nil {
					if episodeErr == nil {
						episodeErr = models.ErrScrapeMediaNotFound
					} else {
						episodeErr = tmdbFailure(episodeErr)
					}
					return fmt.Errorf("查询 TMDB 剧集第 %d 季第 %d 集失败：%w", season, episode, episodeErr)
				}
				sm.EpisodeNumber = episode
				hasEdit = true
			}
			if hasEdit {
				if err := sm.Save(); err != nil {
					return err
				}
			}
		}
	}
	if oldStatus == models.ScrapeMediaStatusRenamed {
		if err := sm.ApplyReScrapeRollback(); err != nil {
			return err
		}
	}
	return nil
}
