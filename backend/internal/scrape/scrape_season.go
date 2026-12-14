package scrape

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/mediautil"
	"qmediasync/internal/models"
	"qmediasync/internal/providers/tmdb"
)

func (t *tvShowScrapeImpl) GetSeasonUploadFiles(seasonMediaFile *models.ScrapeMediaFile) []uploadFile {
	destPath := seasonMediaFile.GetDestFullSeasonPath()
	destPathId := seasonMediaFile.NewSeasonPathId
	if destPathId == "" {
		destPathId = seasonMediaFile.NewPathId
	}
	sourcePath := seasonMediaFile.GetTmpFullSeasonPath()
	tvshowSourcePath := seasonMediaFile.GetTmpFullTvshowPath()
	tvshowPath := seasonMediaFile.GetDestFullTvshowPath()
	tvshowPathId := seasonMediaFile.NewPathId
	fileList := make([]uploadFile, 0)
	nfoName := seasonMediaFile.GetSeasonNfoName()
	nfoFullSourceName := filepath.Join(sourcePath, nfoName)
	file := uploadFile{
		ID:         fmt.Sprintf("%d", seasonMediaFile.ID),
		DestPathId: destPathId,
		DestPath:   destPath,
		FileName:   nfoName,
		SourcePath: nfoFullSourceName,
	}
	fileList = append(fileList, file)
	posterName := fmt.Sprintf("season%02d-poster.jpg", seasonMediaFile.SeasonNumber)
	file = uploadFile{
		ID:         fmt.Sprintf("%d", seasonMediaFile.ID),
		DestPathId: tvshowPathId,
		DestPath:   tvshowPath,
		FileName:   posterName,
		SourcePath: filepath.Join(tvshowSourcePath, posterName),
	}
	fileList = append(fileList, file)
	return fileList
}

func (t *tvShowScrapeImpl) UploadSeasonScrapeFile(seasonMediaFile *models.ScrapeMediaFile) error {
	helpers.AppLogger.Debugf("开始处理电视剧 %s 季 %d 的元数据", seasonMediaFile.Name, seasonMediaFile.SeasonNumber)
	files := t.GetSeasonUploadFiles(seasonMediaFile)
	// 如果是本地文件直接移动到目标位置
	ok, err := t.MoveLocalTempFileToDest(seasonMediaFile, files)
	if err == nil {
		return nil
	}
	if !ok {
		// 标记为失败
		return err
	}
	for _, file := range files {
		err := models.AddUploadTaskFromMediaFile(seasonMediaFile, t.scrapePath, file.FileName, file.SourcePath, joinRollbackPath(seasonMediaFile.SourceType, file.DestPath, file.FileName), file.DestPathId, true)
		if err != nil {
			helpers.AppLogger.Errorf("添加上传任务 %s 失败，失败原因：%v", file.FileName, err)
		}
	}
	// 将上传文件添加到上传队列
	helpers.AppLogger.Debugf("完成电视剧 %s 季 %d 的元数据处理", seasonMediaFile.Name, seasonMediaFile.SeasonNumber)
	return nil
}

func (t *tvShowScrapeImpl) ScrapeFailedAllEpisodeBySeason(seasonMediaFile *models.ScrapeMediaFile, failedReason string) error {
	failedReason = t.safeTextReason(failedReason)
	// 将所有集标记为失败
	err := db.Db.Table("scrape_media_files").Where("scrape_path_id = ? AND tvshow_path = ? AND batch_no = ? AND season_number = ?", seasonMediaFile.ScrapePathId, seasonMediaFile.TvshowPath, seasonMediaFile.BatchNo, seasonMediaFile.SeasonNumber).Updates(map[string]any{
		"status":         models.ScrapeMediaStatusScrapeFailed,
		"failure_reason": failedReason,
	}).Error
	if err != nil {
		helpers.AppLogger.Errorf("批量更新电视剧 %s 季 %d 的所有集为刮削失败状态失败，失败原因：%v", seasonMediaFile.Name, seasonMediaFile.SeasonNumber, err)
		return err
	}
	// 将当前 seasonMediaFile 也标记为失败
	seasonMediaFile.Failed(failedReason)
	helpers.AppLogger.Debugf("批量更新电视剧 %s 季 %d 的所有集为刮削失败状态成功", seasonMediaFile.Name, seasonMediaFile.SeasonNumber)
	return nil
}

func (t *tvShowScrapeImpl) RenamedFailedAllEdpisodeBySeason(seasonMediaFile *models.ScrapeMediaFile, failedReason string) {
	failedReason = t.safeTextReason(failedReason)
	// 将所有集标记为失败
	err := db.Db.Table("scrape_media_files").Where("scrape_path_id = ? AND tvshow_path = ? AND batch_no = ? AND season_number = ?", seasonMediaFile.ScrapePathId, seasonMediaFile.TvshowPath, seasonMediaFile.BatchNo, seasonMediaFile.SeasonNumber).Updates(map[string]any{
		"status":         models.ScrapeMediaStatusRenameFailed,
		"failure_reason": failedReason,
	}).Error
	if err != nil {
		helpers.AppLogger.Errorf("批量更新电视剧 %s 季 %d 的所有集为整理失败状态失败，失败原因：%v", seasonMediaFile.Name, seasonMediaFile.SeasonNumber, err)
		return
	}
	helpers.AppLogger.Debugf("批量更新电视剧 %s 季 %d 的所有集为整理失败状态成功", seasonMediaFile.Name, seasonMediaFile.SeasonNumber)
}

func (t *tvShowScrapeImpl) UpdateSeasonDataToAllEpisodeBySeason(seasonMediaFile *models.ScrapeMediaFile) error {
	// 更新所有集的 NewPathId 为新创建的文件夹 ID
	err := db.Db.Table("scrape_media_files").Where("media_id = ? AND batch_no = ? AND season_number = ?", seasonMediaFile.MediaId, seasonMediaFile.BatchNo, seasonMediaFile.SeasonNumber).Updates(map[string]any{
		"new_season_path_id":   seasonMediaFile.NewSeasonPathId,
		"new_season_path_name": seasonMediaFile.NewSeasonPathName,
		"media_season_id":      seasonMediaFile.MediaSeasonId,
	}).Error
	if err != nil {
		helpers.AppLogger.Errorf("批量更新电视剧 %s 季 %d 的所有集新目录 ID 失败，失败原因：%v", seasonMediaFile.Name, seasonMediaFile.SeasonNumber, err)
		return err
	}
	helpers.AppLogger.Debugf("批量更新电视剧 %s 季 %d 的所有集新目录 ID 成功", seasonMediaFile.Name, seasonMediaFile.SeasonNumber)
	return nil
}

func (t *tvShowScrapeImpl) MakeSeasonPath(seasonMediaFile *models.ScrapeMediaFile) error {
	destFullPath := seasonMediaFile.GetDestFullSeasonPath()
	helpers.AppLogger.Debugf("电视剧 %s 季 %d 文件夹，目标路径：%s", seasonMediaFile.Name, seasonMediaFile.SeasonNumber, destFullPath)
	if seasonMediaFile.ScrapeType == models.ScrapeTypeOnly {
		seasonMediaFile.NewSeasonPathId = seasonMediaFile.PathId
		return nil
	}
	// 创建目录前的最终防线：目标路径必须仍在目标根目录内
	if err := helpers.EnsureWithinDir(seasonMediaFile.DestPath, destFullPath); err != nil {
		helpers.AppLogger.Errorf("季目标路径不在目标目录内，停止整理：%v", err)
		return err
	}
	// 非仅刮削需要创建目标目录
	parentPath, parentId := resolveDestParentPathAndID(seasonMediaFile, t.categoryMap())
	if seasonMediaFile.NewPathId != "" {
		parentPath = seasonMediaFile.GetDestFullTvshowPath()
		parentId = seasonMediaFile.NewPathId
	}
	newPathId, err := t.renameImpl.CheckAndMkDir(destFullPath, parentPath, parentId)
	if err != nil {
		helpers.AppLogger.Errorf("创建目录 %s 失败，错误类型=%T", destFullPath, err)
		return err
	}
	seasonMediaFile.NewSeasonPathId = newPathId
	if seasonMediaFile.MediaSeason != nil {
		seasonMediaFile.MediaSeason.Path = destFullPath
		seasonMediaFile.MediaSeason.PathId = newPathId
		seasonMediaFile.MediaSeason.Save()
	}
	helpers.AppLogger.Debugf("电视剧 %s 第 %d 季的目标目录 %s 创建成功", seasonMediaFile.Name, seasonMediaFile.SeasonNumber, destFullPath)
	return nil
}

// 处理季的刮削
func (t *tvShowScrapeImpl) ProcessSeason(seasonMediaFile *models.ScrapeMediaFile) error {
	seasonMediaFile.ScrapeRootPath = filepath.Join(helpers.ConfigDir, "tmp", "刮削临时文件", fmt.Sprintf("%d", seasonMediaFile.ScrapePathId), "电视剧")
	if err := os.MkdirAll(seasonMediaFile.ScrapeRootPath, 0700); err != nil {
		helpers.AppLogger.Errorf("创建临时目录失败：%v", err)
		return err
	}
	// 如果已经关联了 MediaSeason，且 MediaSeason 已刮削完毕，则跳过
	if seasonMediaFile.MediaSeason == nil || (seasonMediaFile.MediaSeason != nil && seasonMediaFile.MediaSeason.Status == models.MediaStatusUnScraped) {
		serr := t.ScrapeSeasonMedia(seasonMediaFile)
		if serr != nil {
			// 将季下所有集都设置为刮削失败
			t.ScrapeFailedAllEpisodeBySeason(seasonMediaFile, t.safeErrorReason(serr))
			return serr
		}
	}
	if seasonMediaFile.MediaSeason != nil && seasonMediaFile.MediaSeason.Status == models.MediaStatusScraped {
		// 上传所有刮削好的电视剧的元数据
		if t.scrapePath.ScrapeType != models.ScrapeTypeOnlyRename {
			if uerr := t.UploadSeasonScrapeFile(seasonMediaFile); uerr != nil {
				// 将季下所有集标记为失败
				t.RenamedFailedAllEdpisodeBySeason(seasonMediaFile, t.safeErrorReason(uerr))
				return uerr
			}
			// 将季标记为已整理
			seasonMediaFile.MediaSeason.Status = models.MediaStatusRenamed
			seasonMediaFile.MediaSeason.Save()
		}
	}
	return nil
}

func (t *tvShowScrapeImpl) ScrapeSeasonMedia(mediaFile *models.ScrapeMediaFile) error {
	seasonNumber := mediaFile.SeasonNumber
	// 如果已经关联了 MediaSeason，且 MediaSeason 已刮削完毕，则跳过
	if mediaFile.MediaSeason != nil && mediaFile.MediaSeason.Status != models.MediaStatusUnScraped {
		helpers.AppLogger.Debugf("电视剧 %s 季 %d 已刮削完毕，跳过刮削", mediaFile.Name, seasonNumber)
		return nil
	}
	// 查询季详情
	seasonDetail, err := t.tmdbClient.GetTvSeasonDetail(t.ctx, mediaFile.TmdbId, mediaFile.SeasonNumber, t.settings.GetTmdbLanguage())
	if err != nil {
		helpers.AppLogger.Errorf("查询 TMDB 电视剧季详情失败，下次重试，失败原因：%v", err)
		return err
	}
	if mediaFile.MediaSeasonId == 0 {
		mediaFile.MediaSeason = &models.MediaSeason{
			MediaId:      mediaFile.MediaId,
			SeasonNumber: mediaFile.SeasonNumber,
		}
	}
	t.MakeMediaSeasonFromTMDB(mediaFile, seasonDetail)
	mediaFile.NewSeasonPathName = mediaFile.GetDestSeasonPath()
	if mediaFile.ScrapeType != models.ScrapeTypeOnlyRename {
		localTempSeasonPath := mediaFile.GetTmpFullSeasonPath()
		if mkdirErr := os.MkdirAll(localTempSeasonPath, 0700); mkdirErr != nil {
			helpers.AppLogger.Errorf("创建临时目录失败，失败原因：%v", mkdirErr)
			// 将所有其他相同电视剧的集也修改为失败
			// 构造更新数据
			t.ScrapeFailedAllEpisodeBySeason(mediaFile, t.safeErrorReason(mkdirErr))
			return mkdirErr
		} else {
			helpers.AppLogger.Debugf("季临时刮削文件存储路径创建成功，电视剧 %s 第 %d 季：%s", mediaFile.Name, mediaFile.SeasonNumber, localTempSeasonPath)
		}
		t.GenerateSeasonNfo(mediaFile)
		// 下载季的图片
		seasonImageList := make(map[string]string)
		seasonPosterFile := fmt.Sprintf("season%02d-poster.jpg", mediaFile.SeasonNumber)
		seasonImageList[seasonPosterFile] = mediaFile.MediaSeason.PosterPath
		localTempTvshowPath := mediaFile.GetTmpFullTvshowPath()
		t.DownloadImages(localTempTvshowPath, cloudtypes.DefaultUserAgent, seasonImageList)
		helpers.AppLogger.Debugf("电视剧 %s 季 %d 的封面文件已下载，路径：%s", mediaFile.Name, mediaFile.SeasonNumber, filepath.Join(localTempTvshowPath, seasonPosterFile))
	}
	// 生成季目录
	if err := t.MakeSeasonPath(mediaFile); err != nil {
		return err
	}
	// 更新季下所有集的新目录和 ID
	if err := t.UpdateSeasonDataToAllEpisodeBySeason(mediaFile); err != nil {
		return err
	}
	return nil
}

func (sm *tvShowScrapeImpl) GenerateSeasonNfo(mediaFile *models.ScrapeMediaFile) error {
	season := &mediautil.TVShowSeason{
		Title:         mediaFile.MediaSeason.SeasonName,
		OriginalTitle: mediaFile.MediaSeason.SeasonName,
		Premiered:     mediaFile.MediaSeason.ReleaseDate,
		Releasedate:   mediaFile.MediaSeason.ReleaseDate,
		Year:          mediaFile.MediaSeason.Year,
		SeasonNumber:  mediaFile.MediaSeason.SeasonNumber,
		DateAdded:     time.Now().Format("2006-01-02 15:04:05"),
	}
	seasonPath := mediaFile.GetTmpFullSeasonPath()
	seasonFileName := mediaFile.GetSeasonNfoName()
	seasonNfoFile := filepath.Join(seasonPath, seasonFileName)
	err := mediautil.WriteSeasonNfo(season, seasonNfoFile)
	if err != nil {
		helpers.AppLogger.Errorf("生成电视剧 %s 季 %d 的 NFO 文件失败：%v", mediaFile.Media.Name, mediaFile.MediaSeason.SeasonNumber, err)
		return err
	}
	helpers.AppLogger.Debugf("生成电视剧 %s 季 %d 的 NFO 文件成功：%s", mediaFile.Media.Name, mediaFile.MediaSeason.SeasonNumber, seasonNfoFile)
	return nil
}

func (t *tvShowScrapeImpl) MakeMediaSeasonFromTMDB(mediaFile *models.ScrapeMediaFile, seasonDetail *tmdb.SeasonDetail) {
	if mediaFile.MediaSeasonId != 0 {
		// 检查是否存在
		mediaSeason := models.GetSeasonByMediaIdAndSeasonNumber(mediaFile.MediaId, mediaFile.SeasonNumber)
		if mediaSeason != nil {
			mediaFile.MediaSeason = mediaSeason
		}
	}
	if mediaFile.MediaSeason == nil {
		mediaFile.MediaSeason = &models.MediaSeason{
			MediaId:      mediaFile.MediaId,
			SeasonNumber: mediaFile.SeasonNumber,
			ScrapePathId: mediaFile.ScrapePathId,
		}
	}
	mediaFile.MediaSeason.FillInfoByTmdbInfo(seasonDetail, t.settings.GetTmdbImageUrl())
	mediaFile.MediaSeasonId = mediaFile.MediaSeason.ID
	mediaFile.Save()
}

func (t *tvShowScrapeImpl) RollbackTvShowSeason(mediaFile *models.ScrapeMediaFile) error {
	// 仅刮削则删除上传的元数据
	if mediaFile.ScrapeType == models.ScrapeTypeOnly {
		uploadFiles := t.GetSeasonUploadFiles(mediaFile)
		files := make([]models.WillDeleteFile, 0)
		for _, uf := range uploadFiles {
			files = append(files, models.WillDeleteFile{FullFilePath: joinRollbackPath(mediaFile.SourceType, uf.DestPath, uf.FileName)})
		}
		// 删除这些文件
		err := t.renameImpl.CheckAndDeleteFiles(mediaFile, files)
		if err != nil {
			helpers.AppLogger.Errorf("删除已上传的元数据文件失败：错误类型=%T", err)
			return err
		}
		helpers.AppLogger.Debugf("删除已上传的元数据文件成功：%v", files)
	}
	// 如果是刮削和整理或者仅整理且来源端原本有季子目录
	if (mediaFile.ScrapeType == models.ScrapeTypeScrapeAndRename || mediaFile.ScrapeType == models.ScrapeTypeOnlyRename) && mediaFile.Path != "" {
		seasonDirName := mediaFile.NewSeasonPathName
		if seasonDirName == "" {
			seasonDirName = scrapePathBase(mediaFile.SourceType, mediaFile.Path)
		}
		if seasonDirName == "" || seasonDirName == "." || seasonDirName == "/" || seasonDirName == string(filepath.Separator) {
			seasonDirName = fmt.Sprintf("Season %d", mediaFile.SeasonNumber)
		}
		parentPath := normalizeScrapePath(mediaFile.SourceType, mediaFile.TvshowPath)
		if parentPath == "" {
			parentPath = scrapePathDir(mediaFile.SourceType, mediaFile.Path)
		}
		newPath := joinScrapePath(mediaFile.SourceType, parentPath, seasonDirName)
		var pathId string
		existsPathId := ""
		if mediaFile.RenameType != models.RenameTypeMove {
			oldSeasonPathId := mediaFile.PathId
			// 非 115 来源在 RollbackTvShow 重命名电视剧目录后，原季目录的新路径已跟随 TvshowPathId 变化。
			if mediaFile.SourceType != models.SourceType115 && mediaFile.TvshowPathId != "" {
				oldSeasonPathId = joinRollbackPath(mediaFile.SourceType, mediaFile.TvshowPathId, scrapePathBase(mediaFile.SourceType, mediaFile.Path))
			}
			if oldSeasonPathId != "" {
				var eerr error
				existsPathId, eerr = t.renameImpl.ExistsAndRename(oldSeasonPathId, seasonDirName)
				if eerr != nil {
					helpers.AppLogger.Errorf("重命名旧文件夹 %s 失败：错误类型=%T", mediaFile.Path, eerr)
					return eerr
				}
			}
		}
		if existsPathId == "" {
			var err error
			pathId, err = t.renameImpl.CheckAndMkDir(newPath, parentPath, mediaFile.TvshowPathId)
			if err != nil {
				helpers.AppLogger.Errorf("创建父文件夹 %s 失败：错误类型=%T", newPath, err)
				return err
			}
		} else {
			pathId = existsPathId
		}
		mediaFile.Path = newPath
		mediaFile.PathId = pathId
		// 更新所有集的路径
		err := t.UpdateSeasonPathAndIdToAllEpisode(mediaFile)
		if err != nil {
			helpers.AppLogger.Errorf("更新电视剧 %s 的所有集路径失败：%v", mediaFile.Name, err)
			return err
		}
	}
	// 将季设置为未刮削
	mediaFile.MediaSeason.Status = models.MediaStatusUnScraped
	mediaFile.MediaSeason.Save()
	helpers.AppLogger.Debugf("回滚电视剧 %s 季 %d 成功", mediaFile.Name, mediaFile.SeasonNumber)
	return nil
}

func (t *tvShowScrapeImpl) UpdateSeasonPathAndIdToAllEpisode(mediaFile *models.ScrapeMediaFile) error {
	// 更新所有集的路径
	updateData := map[string]any{
		"path_id": mediaFile.PathId,
		"path":    mediaFile.Path,
	}
	// 批量更新
	affectedRows := db.Db.Table("scrape_media_files").Where("scrape_path_id =? AND media_season_id = ? AND batch_no = ?", mediaFile.ScrapePathId, mediaFile.MediaSeasonId, mediaFile.BatchNo).Updates(updateData).RowsAffected
	if affectedRows == 0 {
		helpers.AppLogger.Errorf("批量更新电视剧 %s 季 %d 的所有集信息失败，未更新任何行", mediaFile.Name, mediaFile.SeasonNumber)
		return errors.New("no rows affected")
	}
	helpers.AppLogger.Debugf("批量更新电视剧 %s 季 %d 的所有集的信息成功，共更新 %d 行", mediaFile.Name, mediaFile.SeasonNumber, affectedRows)
	return nil
}
