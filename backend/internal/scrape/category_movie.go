package scrape

import (
	"slices"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// 分类电影文件
type CategoryMovieImpl struct {
	scrapePath *models.ScrapePath
	categories *CategoryState
}

func NewCategoryMovieImpl(scrapePath *models.ScrapePath, categories *CategoryState) *CategoryMovieImpl {
	return &CategoryMovieImpl{
		scrapePath: scrapePath,
		categories: categories,
	}
}

// 分类电影文件
func (cm *CategoryMovieImpl) DoCategory(mediaFile *models.ScrapeMediaFile) (string, *models.ScrapePathCategory) {
	if cm == nil || cm.scrapePath == nil || cm.categories == nil || mediaFile == nil || mediaFile.Media == nil {
		return "", nil
	}
	categories := make([]*models.MovieCategory, 0, len(cm.categories.MovieCategory))
	for _, item := range cm.categories.MovieCategory {
		if item != nil {
			categories = append(categories, item)
		}
	}
	if len(categories) == 0 {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("电影二级分类列表为空，跳过分类计算，影片名称：%s", mediaFile.Media.Name)
		}
		return "", nil
	}
	var c *models.MovieCategory
	genres := mediaFile.Media.Genres
	originalLanguage := mediaFile.Media.OriginalLanguage
	if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("计算电影二级分类，影片名称：%s，流派：%+v，语言：%s", mediaFile.Media.Name, genres, originalLanguage)
	}
	defaultCategory := categories[0]
	if len(genres) == 0 && originalLanguage != "" {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("只设置了语言要求：%s，未设置流派要求", originalLanguage)
		}
		// 只匹配有语言要求的
		for _, movieCategory := range categories {
			if slices.Contains(movieCategory.LanguageArray, originalLanguage) {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("分类 %s 的语言 %+v 命中要求的语言 %s", movieCategory.Name, movieCategory.LanguageArray, originalLanguage)
				}
				c = movieCategory
				break
			} else if helpers.AppLogger != nil {
				helpers.AppLogger.Debugf("分类 %s 的语言 %+v 未命中要求的语言 %s", movieCategory.Name, movieCategory.LanguageArray, originalLanguage)
			}
		}
		if c == nil {
			// 没有语言命中，返回默认分类
			c = defaultCategory
		}
	} else if len(genres) > 0 && originalLanguage == "" {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("只设置了流派要求：%+v，未设置语言要求", genres)
		}
		// 只匹配有流派要求的
	gennerloop:
		for _, genre := range genres {
			for _, movieCategory := range categories {
				if slices.Contains(movieCategory.GenreIdArray, genre.ID) {
					if helpers.AppLogger != nil {
						helpers.AppLogger.Debugf("流派 ID %d 命中分类 %s 的流派 ID：%+v", genre.ID, movieCategory.Name, movieCategory.GenreIdArray)
					}
					c = movieCategory
					break gennerloop
				} else if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("流派 ID %d 未命中分类 %s 的流派 ID：%+v", genre.ID, movieCategory.Name, movieCategory.GenreIdArray)
				}
			}
		}
		if c == nil {
			// 没有流派命中，返回默认分类
			c = defaultCategory
		}
	} else {
		// 匹配同时有流派和语言要求的
		// 取流派命中和语言命中的交集
		fC := make([]*models.MovieCategory, 0)
		fCA := make([]*models.MovieCategory, 0)
		fL := make([]*models.MovieCategory, 0)
		fLA := make([]*models.MovieCategory, 0)
		// 检查流派 ID 是否命中
		for _, genre := range genres {
			for _, movieCategory := range categories {
				if len(movieCategory.GenreIdArray) == 0 {
					fCA = append(fCA, movieCategory)
				}
				if slices.Contains(movieCategory.GenreIdArray, genre.ID) {
					fC = append(fC, movieCategory)
				}
			}
		}

		// 检查是否有精确的语言命中
		for _, movieCategory := range categories {
			if len(movieCategory.LanguageArray) == 0 {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("分类 %s 没有语言要求，直接命中", movieCategory.Name)
				}
				fLA = append(fLA, movieCategory)
			}
			if slices.Contains(movieCategory.LanguageArray, originalLanguage) {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("分类 %s 的语言 %+v 命中要求的语言 %s", movieCategory.Name, movieCategory.LanguageArray, originalLanguage)
				}
				fL = append(fL, movieCategory)
			}
		}
		// 从既有流派要求又有语言要求的记录中取交集
		if len(fC) > 0 && len(fL) > 0 {
			for _, tempC := range fC {
				if slices.Contains(fL, tempC) {
					c = tempC
					if helpers.AppLogger != nil {
						helpers.AppLogger.Debugf("取流派 ID 和语言均命中的分类 %d => %s", c.ID, c.Name)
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
		// 如果有精确的语言命中，没有精确的流派命中
		if len(fL) > 0 && len(fC) == 0 {
			c = fL[0]
		}
		// 如果有精确的流派命中，没有精确的语言命中
		if len(fC) > 0 && len(fL) == 0 {
			c = fC[0]
		}
		if c == nil {
			// 没有交集，优先取没有流派要求的分类
			if len(fCA) > 0 {
				c = fCA[0]
			} else if len(fLA) > 0 {
				c = fLA[0]
			} else {
				// 没有交集，返回默认分类
				c = defaultCategory
			}
		}
	}
	if c == nil {
		return "", nil
	}
	// 取 c 对应的 ScrapePathCategory
	for _, spC := range cm.categories.PathCategory {
		if spC != nil && spC.CategoryId == c.ID {
			return c.Name, spC
		}
	}
	return "", nil
}
