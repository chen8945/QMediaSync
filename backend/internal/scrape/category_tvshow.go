package scrape

import (
	"slices"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// 分类电视剧文件
type CategoryTvShowImpl struct {
	scrapePath *models.ScrapePath
	categories *CategoryState
}

func NewCategoryTvShowImpl(scrapePath *models.ScrapePath, categories *CategoryState) *CategoryTvShowImpl {
	return &CategoryTvShowImpl{
		scrapePath: scrapePath,
		categories: categories,
	}
}

// 分类电视剧文件
func (ct *CategoryTvShowImpl) DoCategory(mediaFile *models.ScrapeMediaFile) (string, *models.ScrapePathCategory) {
	if ct == nil || ct.scrapePath == nil || ct.categories == nil || mediaFile == nil || mediaFile.Media == nil {
		return "", nil
	}
	categories := make([]*models.TvShowCategory, 0, len(ct.categories.TvShowCategory))
	for _, item := range ct.categories.TvShowCategory {
		if item != nil {
			categories = append(categories, item)
		}
	}
	if len(categories) == 0 {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("电视剧二级分类列表为空，跳过分类计算，电视剧名称：%s", mediaFile.Media.Name)
		}
		return "", nil
	}
	var c *models.TvShowCategory
	genres := mediaFile.Media.Genres
	originalCountry := mediaFile.Media.OriginCountry
	if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("计算电视剧二级分类，电视剧名称：%s，流派：%+v，国家：%+v", mediaFile.Media.Name, genres, originalCountry)
	}
	defaultCategory := categories[0]
	if len(genres) == 0 && len(originalCountry) > 0 {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("电视剧只设置了国家要求：%+v，未设置流派要求", originalCountry)
		}
		// 只匹配有国家要求的
	countryloop:
		for _, country := range originalCountry {
			for _, tvShowCategory := range categories {
				if slices.Contains(tvShowCategory.CountryArray, country) {
					if helpers.AppLogger != nil {
						helpers.AppLogger.Debugf("分类 %s 的国家 %+v 命中要求的国家 %s", tvShowCategory.Name, tvShowCategory.CountryArray, country)
					}
					c = tvShowCategory
					break countryloop
				} else if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("分类 %s 的国家 %+v 未命中要求的国家 %s", tvShowCategory.Name, tvShowCategory.CountryArray, country)
				}
			}
		}
		if c == nil {
			// 没有国家命中，返回默认分类
			c = defaultCategory
		}
	} else if len(genres) > 0 && len(originalCountry) == 0 {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("只设置了流派要求：%+v，未设置国家要求", genres)
		}
		// 只匹配有流派要求的
	gennerloop:
		for _, genre := range genres {
			for _, tvShowCategory := range categories {
				if slices.Contains(tvShowCategory.GenreIdArray, genre.ID) {
					if helpers.AppLogger != nil {
						helpers.AppLogger.Debugf("流派 ID %d 命中分类 %s 的流派 ID：%+v", genre.ID, tvShowCategory.Name, tvShowCategory.GenreIdArray)
					}
					c = tvShowCategory
					break gennerloop
				} else if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("流派 ID %d 未命中分类 %s 的流派 ID：%+v", genre.ID, tvShowCategory.Name, tvShowCategory.GenreIdArray)
				}
			}
		}
		if c == nil {
			// 没有流派命中，返回默认分类
			c = defaultCategory
		}
	} else {
		// 匹配同时有流派和国家要求的
		// 取流派命中和国家命中的交集
		fC := make([]*models.TvShowCategory, 0)
		fCA := make([]*models.TvShowCategory, 0)
		fL := make([]*models.TvShowCategory, 0)
		fLA := make([]*models.TvShowCategory, 0)
		// 检查流派 ID 是否命中
		for _, genre := range genres {
			for _, tvShowCategory := range categories {
				if len(tvShowCategory.GenreIdArray) == 0 {
					if helpers.AppLogger != nil {
						helpers.AppLogger.Debugf("分类 %s 没有流派要求，直接命中", tvShowCategory.Name)
					}
					fCA = append(fCA, tvShowCategory)
				}
				if slices.Contains(tvShowCategory.GenreIdArray, genre.ID) {
					if helpers.AppLogger != nil {
						helpers.AppLogger.Debugf("流派 ID %d 命中分类 %s 的流派 ID：%+v", genre.ID, tvShowCategory.Name, tvShowCategory.GenreIdArray)
					}
					fC = append(fC, tvShowCategory)
				}
			}
		}

		// 检查国家是否命中
		for _, country := range originalCountry {
			for _, tvShowCategory := range categories {
				if len(tvShowCategory.CountryArray) == 0 {
					if helpers.AppLogger != nil {
						helpers.AppLogger.Debugf("分类 %s 没有国家要求，直接命中", tvShowCategory.Name)
					}
					fLA = append(fLA, tvShowCategory)
					continue
				}
				if slices.Contains(tvShowCategory.CountryArray, country) {
					if helpers.AppLogger != nil {
						helpers.AppLogger.Debugf("分类 %s 的国家 %+v 命中要求的国家 %s", tvShowCategory.Name, tvShowCategory.CountryArray, country)
					}
					fL = append(fL, tvShowCategory)
					continue
				}
			}
		}
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("有 %d 个没有流派要求的分类命中", len(fCA))
			helpers.AppLogger.Debugf("有 %d 个有流派要求的分类命中", len(fC))
			helpers.AppLogger.Debugf("有 %d 个没有国家要求的分类命中", len(fLA))
			helpers.AppLogger.Debugf("有 %d 个有国家要求的分类命中", len(fL))
		}
		if len(fC) > 0 && len(fL) > 0 {
			for _, tempC := range fC {
				if slices.Contains(fL, tempC) {
					c = tempC
					if helpers.AppLogger != nil {
						helpers.AppLogger.Debugf("取流派 ID 和国家均命中的分类 %d => %s", c.ID, c.Name)
					}
					break
				}
			}
			// 如果没有交集，优先匹配流派
			if c == nil {
				c = fC[0]
				if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("取流派 ID 命中的分类 %d => %s", c.ID, c.Name)
				}
			}
		}
		// 如果有精确的国家命中，没有精确的流派命中
		if len(fL) > 0 && len(fC) == 0 {
			c = fL[0]
			if helpers.AppLogger != nil {
				helpers.AppLogger.Debugf("取国家命中的分类 %d => %s", c.ID, c.Name)
			}
		}
		// 如果有精确的流派命中，没有精确的国家命中
		if len(fC) > 0 && len(fL) == 0 {
			c = fC[0]
			if helpers.AppLogger != nil {
				helpers.AppLogger.Debugf("取流派 ID 命中的分类 %d => %s", c.ID, c.Name)
			}
		}

		if c == nil {
			// 没有交集，优先取没有流派要求的分类
			if len(fCA) > 0 {
				c = fCA[0]
				if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("取没有流派要求的分类 %d => %s", c.ID, c.Name)
				}
			} else if len(fLA) > 0 {
				c = fLA[0]
				if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("取没有国家要求的分类 %d => %s", c.ID, c.Name)
				}
			} else {
				// 没有交集，返回默认分类
				c = defaultCategory
				if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("流派 ID 和国家均未命中分类，自动选择默认分类 %d => %s", c.ID, c.Name)
				}
			}
		}
	}
	if c == nil {
		return "", nil
	}
	// 取 c 对应的 ScrapePathCategory
	for _, spC := range ct.categories.PathCategory {
		if spC != nil && spC.CategoryId == c.ID {
			return c.Name, spC
		}
	}
	return "", nil
}
