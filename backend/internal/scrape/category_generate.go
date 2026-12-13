package scrape

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// GenerateCategory 为刮削目录生成或同步二级分类文件夹，并填充 sp.Category 与 sp.CategoryMap。
// CategoryState 保存单次刮削运行期的二级分类目录集合与映射，不持久化到模型。
type CategoryState struct {
	MovieCategory  []*models.MovieCategory
	TvShowCategory []*models.TvShowCategory
	PathCategory   []*models.ScrapePathCategory
	CategoryMap    map[uint]string
}

// GenerateCategory 为刮削目录生成或同步二级分类文件夹，并填充运行期分类状态。
func GenerateCategory(
	ctx context.Context,
	sp *models.ScrapePath,
	state *CategoryState,
	v115Client *v115open.OpenClient,
	openlistClient *openlist.Client,
	baiduPanClient *baidupan.Client,
) {
	if sp == nil || state == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !sp.EnableCategory {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("刮削目录 %s 未启用二级分类", sp.SourcePath)
		}
		return
	}

	scrapePathCategory := models.GetAllScrapePathCategory(sp.ID)
	type categoryTmp struct {
		ID         uint
		Name       string
		CategoryId uint
	}
	*state = CategoryState{}
	added := make([]categoryTmp, 0)
	deleted := make([]*models.ScrapePathCategory, 0)
	spCList := make([]*models.ScrapePathCategory, 0)

	if sp.MediaType == models.MediaTypeMovie {
		categories := models.GetMovieCategory()
		state.MovieCategory = categories
		for _, category := range categories {
			exists := false
			var existsScrapeCategory *models.ScrapePathCategory
			for _, dbCategory := range scrapePathCategory {
				if dbCategory.CategoryId == category.ID {
					if dbCategory.FileId == "" {
						if helpers.AppLogger != nil {
							helpers.AppLogger.Debugf("二级分类 %s 已存在数据库记录，但是没有创建目标路径，ID=%d", category.Name, category.ID)
						}
						existsScrapeCategory = dbCategory
						exists = false
						break
					}
					exists = true
				}
			}
			if !exists {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("二级分类 %s 准备创建目标路径", category.Name)
				}
				if existsScrapeCategory == nil {
					added = append(added, categoryTmp{ID: 0, CategoryId: category.ID, Name: category.Name})
				} else {
					added = append(added, categoryTmp{ID: existsScrapeCategory.ID, CategoryId: category.ID, Name: category.Name})
				}
			}
		}
		for _, sc := range scrapePathCategory {
			exists := false
			for _, category := range categories {
				if sc.CategoryId == category.ID {
					exists = true
					break
				}
			}
			if !exists {
				deleted = append(deleted, sc)
			} else {
				spCList = append(spCList, sc)
			}
		}
	} else if sp.MediaType == models.MediaTypeTvShow {
		categories := models.GetTvshowCategory()
		state.TvShowCategory = categories
		for _, category := range categories {
			exists := false
			var existsScrapeCategory *models.ScrapePathCategory
			for _, dbCategory := range scrapePathCategory {
				if dbCategory.CategoryId == category.ID {
					if dbCategory.FileId == "" {
						existsScrapeCategory = dbCategory
						if helpers.AppLogger != nil {
							helpers.AppLogger.Debugf("二级分类 %s 已存在数据库记录，但是没有创建目标路径，ID=%d", category.Name, category.ID)
						}
						exists = false
						break
					}
					exists = true
				}
			}
			if !exists {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("二级分类 %s 准备创建目标路径", category.Name)
				}
				if existsScrapeCategory == nil {
					added = append(added, categoryTmp{ID: 0, CategoryId: category.ID, Name: category.Name})
				} else {
					added = append(added, categoryTmp{ID: existsScrapeCategory.ID, CategoryId: category.ID, Name: category.Name})
				}
			}
		}
		for _, sc := range scrapePathCategory {
			exists := false
			for _, category := range categories {
				if sc.CategoryId == category.ID {
					exists = true
					break
				}
			}
			if !exists {
				deleted = append(deleted, sc)
			} else {
				spCList = append(spCList, sc)
			}
		}
	}

	for _, category := range added {
		fileId := ""
		var err error
		categoryName := helpers.SanitizePathSegments(category.Name)
		if categoryName == "" {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("二级分类名 %s 不是合法的目录名，跳过创建目录", category.Name)
			}
			continue
		}
		switch sp.SourceType {
		case models.SourceType115:
			if v115Client == nil {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Errorf("创建 115 二级分类目录 %s 失败：115 客户端为空", categoryName)
				}
				continue
			}
			categoryPath := filepath.Join(sp.DestPath, categoryName)
			detail, detailErr := v115Client.GetFsDetailByPath(ctx, categoryPath)
			if detail != nil && detailErr == nil && detail.FileId != "" {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("目录 %s 已存在，目录 ID=%s，返回值：%+v", categoryPath, detail.FileId, detail)
				}
				fileId = detail.FileId
			} else {
				fileId, err = v115Client.MkDir(ctx, sp.DestPathId, categoryName)
				if err != nil {
					if helpers.AppLogger != nil {
						helpers.AppLogger.Errorf("创建 115 目录失败：%v", err)
					}
					continue
				}
			}
		case models.SourceTypeOpenList:
			if openlistClient == nil {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Errorf("创建 OpenList 二级分类目录 %s 失败：OpenList 客户端为空", categoryName)
				}
				continue
			}
			fileId = strings.TrimRight(filepath.ToSlash(sp.DestPathId), "/") + "/" + categoryName
			err = openlistClient.MkdirContext(ctx, fileId)
			if err != nil {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Errorf("创建 OpenList 目录失败：%v", err)
				}
				continue
			}
		case models.SourceTypeLocal:
			categoryPath, joinErr := helpers.SafeJoin(sp.DestPathId, categoryName)
			if joinErr != nil {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Errorf("二级分类 %s 的目录不在目标目录内，跳过创建：%v", category.Name, joinErr)
				}
				continue
			}
			if mkErr := os.MkdirAll(categoryPath, 0777); mkErr != nil {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Errorf("创建本地二级分类目录 %s 失败：%v", categoryPath, mkErr)
				}
				continue
			}
			fileId = categoryPath
		case models.SourceTypeBaiduPan:
			if baiduPanClient == nil {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Errorf("创建百度网盘二级分类目录 %s 失败：百度网盘客户端为空", categoryName)
				}
				continue
			}
			fileId = strings.TrimRight(filepath.ToSlash(sp.DestPathId), "/") + "/" + categoryName
			exists, _ := baiduPanClient.PathExists(ctx, fileId)
			if !exists {
				err = baiduPanClient.Mkdir(ctx, fileId)
				if err != nil {
					if helpers.AppLogger != nil {
						helpers.AppLogger.Errorf("创建百度网盘目录失败：%v", err)
					}
					continue
				}
			} else if helpers.AppLogger != nil {
				helpers.AppLogger.Debugf("百度网盘目录 %s 已存在", fileId)
			}
		}
		if fileId == "" {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("创建二级分类=%s 目录失败", category.Name)
			}
			continue
		}
		spC, saveErr := models.SaveScrapePathCategory(category.ID, sp.ID, category.CategoryId, fileId)
		if saveErr != nil {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("保存目录 ID 失败：%v", saveErr)
			}
			continue
		}
		spCList = append(spCList, spC)
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("创建二级分类=%s 目录 ID=%s 成功", category.Name, fileId)
		}
	}

	for _, category := range deleted {
		if err := category.Delete(); err != nil {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("删除数据库目录记录失败：%v", err)
			}
			continue
		}
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("删除二级分类目录 %d 成功", category.ID)
		}
	}

	state.PathCategory = spCList
	state.CategoryMap = sp.GetAllScrapePathCategory()
}
