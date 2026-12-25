package models

import (
	"context"
	"encoding/json"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
)

// 电影分类
// 默认 ID=1，外语剧分类，语言为空，无法修改
// 语言为空则不匹配 TMDB 的 original_language
// 分类 ID 为空则不匹配 TMDB 的 genre_ids
// TMDB 的 genre_ids 是一个数组，只要数组中有一个分类 ID 匹配，就认为是该分类
// 新增和修改分类时给所有电影类型的刮削目录创建分类文件夹（如果不存在）
type MovieCategory struct {
	BaseModel
	Name          string   `json:"name"`                           // 分类名称
	GenreIds      string   `json:"-" gorm:"column:genre_ids_json"` // 分类 ID，JSON 数字数组
	Language      string   `json:"-" gorm:"column:languages_json"` // 语言，JSON 字符串数组，如果为空则排除所有已设置的语言
	GenreIdArray  []int    `json:"genre_id_array" gorm:"-"`        // 分类 ID 数组
	LanguageArray []string `json:"language_array" gorm:"-"`        // 语言数组
}

// 剧集分类
// 默认 ID=1，外语剧分类，语言为空，无法修改
// 语言为空则不匹配 TMDB 的 original_language
// 分类 ID 为空则不匹配 TMDB 的 genre_ids
// TMDB 的 genre_ids 是一个数组，只要数组中有一个分类 ID 匹配，就认为是该分类
// 新增和修改分类时给所有剧集类型的刮削目录创建分类文件夹（如果不存在）
type TvShowCategory struct {
	BaseModel
	Name         string   `json:"name"`                           // 分类名称
	GenreIds     string   `json:"-" gorm:"column:genre_ids_json"` // 分类 ID，JSON 数字数组
	Countries    string   `json:"-" gorm:"column:countries_json"` // 国家，JSON 字符串数组，如果为空则排除所有已设置的国家
	GenreIdArray []int    `json:"genre_id_array" gorm:"-"`        // 分类 ID 数组
	CountryArray []string `json:"country_array" gorm:"-"`         // 国家数组
}

// 刮削目录分类
// 一个刮削目录可以对应多个分类，每个分类有一个文件 ID，用于指定分类下的文件存储路径
type ScrapePathCategory struct {
	BaseModel
	ScrapePathId uint   `json:"scrape_path_id"`                    // 刮削目录 ID
	CategoryId   uint   `json:"category_id"`                       // 分类 ID
	FileId       string `json:"file_id" gorm:"column:dest_dir_id"` // 目标分类目录 ID，local 和 OpenList 使用相对路径
}

// 查询电影分类列表，不分页
func GetMovieCategory() []*MovieCategory {
	categories, err := ReadMovieCategories(context.Background())
	if err != nil {
		helpers.AppLogger.Errorf("查询媒体分类失败：%v", err)
	}
	return categories
}

// ReadMovieCategories 返回电影分类及查询错误。
func ReadMovieCategories(ctx context.Context) ([]*MovieCategory, error) {
	var movieGenre []*MovieCategory
	if err := db.Db.WithContext(ctx).Model(&MovieCategory{}).Order("id ASC").Find(&movieGenre).Error; err != nil {
		return nil, err
	}
	// 将 GenreIds 和 Language 转换为数组
	for _, genre := range movieGenre {
		genre.GenreIdArray = []int{}
		genre.LanguageArray = []string{}

		if genre.GenreIds != "" {
			err := json.Unmarshal([]byte(genre.GenreIds), &genre.GenreIdArray)
			if err != nil {
				helpers.AppLogger.Errorf("转换电影分类 ID 失败：%v", err)
			}
		}
		if genre.Language != "" {
			err := json.Unmarshal([]byte(genre.Language), &genre.LanguageArray)
			if err != nil {
				helpers.AppLogger.Errorf("转换语言失败：%v", err)
			}
		}
	}
	return movieGenre, nil
}

func GetTvshowCategory() []*TvShowCategory {
	categories, err := ReadTVShowCategories(context.Background())
	if err != nil {
		helpers.AppLogger.Errorf("查询媒体分类失败：%v", err)
	}
	return categories
}

// ReadTVShowCategories 返回剧集分类及查询错误。
func ReadTVShowCategories(ctx context.Context) ([]*TvShowCategory, error) {
	var tvshowGenre []*TvShowCategory
	if err := db.Db.WithContext(ctx).Model(&TvShowCategory{}).Order("id ASC").Find(&tvshowGenre).Error; err != nil {
		return nil, err
	}
	// 将 GenreIds 和 Language 转换为数组
	for _, genre := range tvshowGenre {
		genre.GenreIdArray = []int{}
		genre.CountryArray = []string{}

		if genre.GenreIds != "" {
			err := json.Unmarshal([]byte(genre.GenreIds), &genre.GenreIdArray)
			if err != nil {
				helpers.AppLogger.Errorf("转换剧集分类 ID 失败：%v", err)
			}
		}
		if genre.Countries != "" {
			err := json.Unmarshal([]byte(genre.Countries), &genre.CountryArray)
			if err != nil {
				helpers.AppLogger.Errorf("转换国家失败：%v", err)
			}
		}
	}
	return tvshowGenre, nil
}

// 保存或者更新电影分类
func (m *MovieCategory) Save(name string, genreIdsArray []int, languageArray []string) error {
	m.Name = name
	m.GenreIdArray = genreIdsArray
	m.LanguageArray = languageArray
	if len(genreIdsArray) == 0 {
		m.GenreIds = ""
	} else {
		genreIds, err := json.Marshal(genreIdsArray)
		if err != nil {
			helpers.AppLogger.Errorf("转换电影分类 ID 失败：%v", err)
			return err
		}
		m.GenreIds = string(genreIds)
	}
	if len(languageArray) == 0 {
		m.Language = ""
	} else {
		language, err := json.Marshal(languageArray)
		if err != nil {
			helpers.AppLogger.Errorf("转换语言失败：%v", err)
			return err
		}
		m.Language = string(language)
	}
	return db.Db.Save(m).Error
}

// 保存或者更新剧集分类
func (m *TvShowCategory) Save(name string, genreIdsArray []int, countryArray []string) error {
	m.Name = name
	m.GenreIdArray = genreIdsArray
	m.CountryArray = countryArray
	if len(genreIdsArray) == 0 {
		m.GenreIds = ""
	} else {
		genreIds, err := json.Marshal(genreIdsArray)
		if err != nil {
			helpers.AppLogger.Errorf("转换剧集分类 ID 失败：%v", err)
			return err
		}
		m.GenreIds = string(genreIds)
	}
	if len(countryArray) == 0 {
		m.Countries = ""
	} else {
		countries, err := json.Marshal(countryArray)
		if err != nil {
			helpers.AppLogger.Errorf("转换国家失败：%v", err)
			return err
		}
		m.Countries = string(countries)
	}
	return db.Db.Save(m).Error
}

// 删除电影分类
func DeleteMovieCategory(id uint) error {
	return db.Db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&MovieCategory{}, id).Error; err != nil {
			return err
		}
		// 仅删除电影类型刮削目录下的分类映射，避免误删同 ID 剧集分类映射。
		if err := tx.Where(
			"category_id = ? AND scrape_path_id IN (SELECT id FROM scrape_paths WHERE media_type = ?)",
			id, MediaTypeMovie,
		).Delete(&ScrapePathCategory{}).Error; err != nil {
			return err
		}
		return nil
	})
}

// 删除电视剧分类
func DeleteTvshowCategory(id uint) error {
	return db.Db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&TvShowCategory{}, id).Error; err != nil {
			return err
		}
		// 仅删除剧集类型刮削目录下的分类映射，避免误删同 ID 电影分类映射。
		if err := tx.Where(
			"category_id = ? AND scrape_path_id IN (SELECT id FROM scrape_paths WHERE media_type = ?)",
			id, MediaTypeTvShow,
		).Delete(&ScrapePathCategory{}).Error; err != nil {
			return err
		}
		return nil
	})
}

// 查询所有刮削目录分类
func GetAllScrapePathCategory(scrapePathId uint) []*ScrapePathCategory {
	var scrapePathCategory []*ScrapePathCategory
	db.Db.Model(&ScrapePathCategory{}).Where("scrape_path_id = ?", scrapePathId).Find(&scrapePathCategory)
	return scrapePathCategory
}

func SaveScrapePathCategory(spcId, scrapePathId uint, categoryId uint, fileId string) (*ScrapePathCategory, error) {
	var scrapePathCategory *ScrapePathCategory
	var err error
	if spcId > 0 {
		scrapePathCategory = GetScrapePathCategoryById(spcId)
		if scrapePathCategory == nil {
			scrapePathCategory = &ScrapePathCategory{
				ScrapePathId: scrapePathId,
				CategoryId:   categoryId,
				FileId:       fileId,
			}
		} else {
			scrapePathCategory.FileId = fileId
		}
		err = db.Db.Save(scrapePathCategory).Error
	} else {
		scrapePathCategory = &ScrapePathCategory{
			ScrapePathId: scrapePathId,
			CategoryId:   categoryId,
			FileId:       fileId,
		}
		// 保存新记录
		err = db.Db.Save(scrapePathCategory).Error
	}
	if err != nil {
		helpers.AppLogger.Errorf("保存刮削目录分类失败：%v", err)
		return nil, err
	}
	return scrapePathCategory, nil
}

func (s *ScrapePathCategory) Delete() error {
	return db.Db.Delete(s).Error
}
