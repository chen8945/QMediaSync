package scrape

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	cloudtypes "qmediasync/internal/cloudkit/types"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/mediautil"
	"qmediasync/internal/models"
	"qmediasync/internal/notification"
	notificationmanager "qmediasync/internal/notification/manager"
	"qmediasync/internal/providers/tmdb"
	"qmediasync/internal/realtime"
	syncstrm "qmediasync/internal/strm/sync"
)

// 处理集的刮削任务，启动 N 个协程
func (t *tvShowScrapeImpl) scrapeEpisode(taskIndex int, wg *sync.WaitGroup) {
	for mediaFileId := range t.episodeTasks {
		if t.ctx.Err() != nil {
			wg.Done()
			continue
		}
		// 查询集详情
		mediaFile := models.GetScrapeMediaFileById(mediaFileId)
		if mediaFile == nil {
			wg.Done() // 处理完成后，计数-1
			helpers.AppLogger.Errorf("根据 ID 查询待刮削文件记录失败，ID：%d", mediaFileId)
			continue
		}
		helpers.AppLogger.Debugf("集刮削整理任务队列 %d 开始处理电视剧 %s 季 %d 集 %d", taskIndex, mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber)
		err := t.Process(mediaFile)
		if err != nil {
			helpers.AppLogger.Errorf("集刮削整理任务队列 %d 刮削电视剧 %s 季 %d 集 %d 失败：原因=%q，错误类型=%T", taskIndex, mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber,
				helpers.SafeLogError(err, t.settings.GetTmdbApiKey(), t.settings.GetTmdbAccessToken(), t.settings.GetFanartApiKey(), configsettings.GetAIApiKey(&t.settings)), err)
		} else {
			helpers.AppLogger.Debugf("集刮削整理任务队列 %d 处理电视剧 %s 季 %d 集 %d 成功", taskIndex, mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber)
		}
		// 触发单个刮削项完成事件
		realtime.BroadcastEvent(realtime.EventScraperItemComplete, map[string]any{
			"item_id": mediaFile.ID,
			"name":    mediaFile.VideoFilename,
			"status":  string(mediaFile.Status),
			"success": err == nil,
		})
		wg.Done() // 处理完成后，计数-1
	}
}

func (t *tvShowScrapeImpl) ScrapeEpisodeMedia(mediaFile *models.ScrapeMediaFile) error {
	// 查询集详情
	episodeDetail, err := t.tmdbClient.GetTvEpisodeDetail(t.ctx, mediaFile.TmdbId, mediaFile.SeasonNumber, mediaFile.EpisodeNumber, t.settings.GetTmdbLanguage())
	if err != nil {
		helpers.AppLogger.Errorf("查询 TMDB 电视剧集详情失败，下次重试，失败原因：%v", err)
		return err
	}
	// 查询集演员
	credits, err := t.tmdbClient.GetTvEpisodeCredits(t.ctx, mediaFile.TmdbId, mediaFile.SeasonNumber, mediaFile.EpisodeNumber, t.settings.GetTmdbLanguage())
	if err != nil {
		helpers.AppLogger.Errorf("查询 TMDB 电视剧集演员失败，下次重试，失败原因：%v", err)
	} else {
		episodeDetail.Cast = credits.Cast
		episodeDetail.Crew = credits.Crew
	}
	t.MakeMediaEpisodeFromTMDB(mediaFile, episodeDetail)
	return nil
}

func (t *tvShowScrapeImpl) Scrape(mediaFile *models.ScrapeMediaFile) error {
	// 改为刮削中…
	mediaFile.Scraping()
	// 跳过已刮削的集
	epError := t.ScrapeEpisodeMedia(mediaFile)
	if epError != nil {
		helpers.AppLogger.Errorf("电视剧 %s 季 %d 集 %d 刮削失败：%v", mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber, epError)
		return epError
	}
	// 下载视频文件解析视频信息
	t.FFprobe(mediaFile)
	t.GenerateNewEpisodeName(mediaFile)
	episodePath := mediaFile.GetTmpFullSeasonPath()
	if !helpers.PathExists(episodePath) {
		// 没有目录就创建
		merr := os.MkdirAll(episodePath, 0700)
		if merr != nil {
			helpers.AppLogger.Errorf("创建季目录 %s 失败，失败原因：%v", episodePath, merr)
			return merr
		}
	}
	if mediaFile.ScrapeType != models.ScrapeTypeOnlyRename {
		// 生成 NFO
		t.GenerateEpisodeNfo(mediaFile)
		// 下载集的图片
		episodeImageList := make(map[string]string)
		episodeImageList[mediaFile.GetEpisodePosterName()] = mediaFile.MediaEpisode.PosterPath
		t.DownloadImages(episodePath, cloudtypes.DefaultUserAgent, episodeImageList)
		helpers.AppLogger.Debugf("电视剧 %s 季 %d 集 %d 生成 NFO 和下载图片成功，路径：%s", mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber, episodePath)
	}
	mediaFile.ScrapeFinish()
	return nil
}

func (t *tvShowScrapeImpl) Process(mediaFile *models.ScrapeMediaFile) error {
	mediaFile.ScrapeRootPath = filepath.Join(helpers.ConfigDir, "tmp", "刮削临时文件", fmt.Sprintf("%d", mediaFile.ScrapePathId), "电视剧")
	if err := os.MkdirAll(mediaFile.ScrapeRootPath, 0700); err != nil {
		helpers.AppLogger.Errorf("创建临时目录失败：%v", err)
		return err
	}
	if mediaFile.MediaEpisode == nil || (mediaFile.MediaEpisode != nil && mediaFile.MediaEpisode.Status == models.MediaStatusUnScraped) {
		// 刮削
		err := t.Scrape(mediaFile)
		if err != nil {
			mediaFile.Failed(t.safeErrorReason(err))
			return err
		}
	}
	// 改为整理中
	mediaFile.Renaming()
	// 非仅刮削，先移动视频文件到新目录
	if mediaFile.ScrapeType != models.ScrapeTypeOnly {
		if err := t.renameImpl.RenameAndMove(mediaFile, "", "", ""); err != nil {
			// 整理失败
			mediaFile.RenameFailed(t.safeErrorReason(err))
			return err
		}
		mediaFile.MediaEpisode.Status = models.MediaStatusRenamed
		mediaFile.MediaEpisode.Save()
	}
	// 上传所有刮削好的元数据
	if mediaFile.ScrapeType != models.ScrapeTypeOnlyRename {
		if uerr := t.UploadEpisodeScrapeFile(mediaFile); uerr != nil {
			// 标记为整理失败
			mediaFile.RenameFailed(t.safeErrorReason(uerr))
			return uerr
		}
	} else {
		if err := t.SyncFilesToSTRMPath(mediaFile, nil); err != nil {
			mediaFile.RenameFailed(t.safeErrorReason(err))
			return err
		}
	}
	// 将自己标记为完成，状态立即完成，网盘的临时文件等网盘上传完成删除
	t.FinishEpisode(mediaFile)
	// 查询是否还有未完成整理的集，如果全部完成则发送通知
	return nil
}

// 删除集的临时文件
func (t *tvShowScrapeImpl) RemoveEpisodeTmpFiles(mediaFile *models.ScrapeMediaFile) {
	episodeUploadFiles, err := t.GetEpisodeUploadFiles(mediaFile)
	if err != nil {
		helpers.AppLogger.Errorf("读取集 %s 的刮削临时文件失败：%v", mediaFile.Name, err)
		return
	}
	for _, f := range episodeUploadFiles {
		os.Remove(f.SourcePath)
		helpers.AppLogger.Debugf("删除集 %s 的刮削临时文件 %s 成功", mediaFile.Name, f.SourcePath)
	}
}

func (t *tvShowScrapeImpl) FinishEpisode(mediaFile *models.ScrapeMediaFile) {
	if mediaFile == nil {
		return
	}
	mediaFile.StatusFinish()
	key := tvShowFinishKey{
		scrapePathID: mediaFile.ScrapePathId,
		mediaID:      mediaFile.MediaId,
		tmdbID:       mediaFile.TmdbId,
		batchNo:      mediaFile.BatchNo,
	}
	if key.mediaID == 0 && key.tmdbID == 0 {
		key.tvshowPath = mediaFile.TvshowPath
	}

	// 短锁保护完成状态检查与防重入标记，避免多集并发时重复发送整剧通知与重复删除来源目录。
	t.finishMu.Lock()
	if t.finishedShows == nil {
		t.finishedShows = make(map[tvShowFinishKey]bool)
	}
	if t.finishedShows[key] {
		t.finishMu.Unlock()
		return
	}
	if models.GetUnFinishEpisodeCount(mediaFile) != 0 {
		t.finishMu.Unlock()
		return
	}
	// 检查同批次的所有集是否都进入终态
	sameBatchMediaFiles := models.GetAllEpisodeByTvshow(mediaFile.TmdbId, mediaFile.BatchNo)
	allDone := true
	eList := make(map[int][]int)
	for _, f := range sameBatchMediaFiles {
		if slices.Contains([]models.ScrapeMediaStatus{
			models.ScrapeMediaStatusScanned,
			models.ScrapeMediaStatusScraped,
			models.ScrapeMediaStatusScraping,
			models.ScrapeMediaStatusRenaming,
		}, f.Status) {
			allDone = false
			continue
		}
		eList[f.SeasonNumber] = append(eList[f.SeasonNumber], f.EpisodeNumber)
	}
	if !allDone {
		t.finishMu.Unlock()
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("电视剧 %s 季 %d 集 %d 已完成，但还有未完成记录，不能删除来源目录", mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber)
		}
		return
	}
	t.finishedShows[key] = true
	t.finishMu.Unlock()

	seasonNumbers := make([]int, 0, len(eList))
	for sn := range eList {
		seasonNumbers = append(seasonNumbers, sn)
	}
	sort.Ints(seasonNumbers)
	seasonStrArray := make([]string, 0, len(seasonNumbers))
	for _, sn := range seasonNumbers {
		se := eList[sn]
		if len(se) == 0 {
			continue
		}
		sort.Ints(se)
		minEp := se[0]
		maxEp := se[len(se)-1]
		if minEp == maxEp {
			seasonStrArray = append(seasonStrArray, fmt.Sprintf("S%02dE%02d", sn, minEp))
		} else {
			seasonStrArray = append(seasonStrArray, fmt.Sprintf("S%02dE%02d-%02d", sn, minEp, maxEp))
		}
	}
	seasonStr := strings.Join(seasonStrArray, ", ")
	// 发送通知
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("电视剧 %s 刮削整理完成，新路径：%s，季集：%s", mediaFile.Name, mediaFile.NewPathName, seasonStr)
	}
	if mediaFile.Media != nil {
		notif := &models.Notification{
			Type:         models.ScrapeFinished,
			Title:        fmt.Sprintf("✅ %s 刮削整理完成", mediaFile.Name),
			Content:      fmt.Sprintf("📊 类型：电视剧，类别：%s，分辨率：%s\n📺 季集：%s\n⏰ 时间：%s", mediaFile.CategoryName, mediaFile.Resolution, seasonStr, time.Now().Format("2006-01-02 15:04:05")),
			Image:        mediaFile.Media.PosterPath,
			Timestamp:    time.Now(),
			Priority:     models.NormalPriority,
			ScrapeResult: &notification.ScrapeResult{Name: mediaFile.Name, Year: mediaFile.Media.Year, MediaType: "tvshow", Category: mediaFile.CategoryName, Resolution: mediaFile.Resolution, Episodes: seasonStr},
		}
		if notificationmanager.GlobalEnhancedNotificationManager != nil {
			if !notificationmanager.GlobalEnhancedNotificationManager.EnqueueNotification(notif) && helpers.AppLogger != nil {
				helpers.AppLogger.Warnf("电视剧刮削完成通知入队失败（队列已满或已停止），已丢弃：%s", mediaFile.Name)
			}
		}
	}
	if mediaFile.ScrapeType == models.ScrapeTypeOnly || mediaFile.RenameType != models.RenameTypeMove || mediaFile.IsReScrape {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("视频 %s 不符合删除来源目录的条件，跳过删除来源目录：%s", mediaFile.Name, mediaFile.Path)
		}
		return
	}
	if t.renameImpl == nil {
		return
	}
	err := t.renameImpl.RemoveMediaSourcePath(mediaFile, t.scrapePath)
	if err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Errorf("删除来源路径 %s 失败：错误类型=%T", mediaFile.TvshowPath, err)
	}
}

func (t *tvShowScrapeImpl) MakeMediaEpisodeFromTMDB(mediaFile *models.ScrapeMediaFile, episodeDetail *tmdb.Episode) {
	if mediaFile.MediaEpisodeId != 0 {
		// 检查是否存在
		mediaEpisode := models.GetEpisodeByMediaIdAndSeasonNumber(mediaFile.MediaId, mediaFile.SeasonNumber, mediaFile.EpisodeNumber)
		if mediaEpisode != nil {
			mediaFile.MediaEpisode = mediaEpisode
		}
	}
	if mediaFile.MediaEpisode == nil {
		mediaFile.MediaEpisode = &models.MediaEpisode{
			MediaId:       mediaFile.MediaId,
			MediaSeasonId: mediaFile.MediaSeasonId,
			ScrapePathId:  mediaFile.ScrapePathId,
			SeasonNumber:  mediaFile.SeasonNumber,
			EpisodeNumber: mediaFile.EpisodeNumber,
		}
	}
	mediaFile.MediaEpisode.FillInfoByTmdbInfo(episodeDetail, t.settings.GetTmdbImageUrl())
	mediaFile.MediaEpisode.Save()
	mediaFile.MediaEpisodeId = mediaFile.MediaEpisode.ID
	mediaFile.Save()
}

func (t *tvShowScrapeImpl) GenerateNewEpisodeName(mediaFile *models.ScrapeMediaFile) {
	// 生成去掉扩展名的文件名
	ext := filepath.Ext(mediaFile.VideoFilename)
	baseName := strings.TrimSuffix(filepath.Base(mediaFile.VideoFilename), ext)
	mediaFile.NewVideoBaseName = baseName
	mediaFile.VideoExt = ext
	if mediaFile.ScrapeType == models.ScrapeTypeOnly {
		helpers.AppLogger.Debugf("仅刮削模式下，不改变文件名，生成去掉扩展名的文件名：%s，扩展名：%s", baseName, ext)
		return
	}
	if t.scrapePath.FileNameTemplate != "" {
		baseName = GenerateNameByTemplateOrKeep(mediaFile, t.scrapePath.FileNameTemplate, baseName) // 不含扩展名
	}
	mediaFile.NewVideoBaseName = baseName
	helpers.AppLogger.Debugf("生成去掉扩展名的文件名：%s，扩展名：%s", baseName, ext)
}

func (t *tvShowScrapeImpl) GenerateEpisodeNfo(mediaFile *models.ScrapeMediaFile) error {
	has, result := helpers.ChineseToPinyin(mediaFile.MediaEpisode.EpisodeName)
	originalTitle := mediaFile.MediaEpisode.EpisodeName
	SortTitle := mediaFile.MediaEpisode.EpisodeName
	if has {
		originalTitle = fmt.Sprintf("%s #(%s)", mediaFile.MediaEpisode.EpisodeName, result)
		SortTitle = fmt.Sprintf("%s #(%s)", result, mediaFile.MediaEpisode.EpisodeName)
	}
	episode := &mediautil.TVShowEpisode{
		Title:         mediaFile.MediaEpisode.EpisodeName,
		OriginalTitle: originalTitle,
		SortTitle:     SortTitle,
		Premiered:     mediaFile.MediaEpisode.ReleaseDate,
		Releasedate:   mediaFile.MediaEpisode.ReleaseDate,
		Year:          mediaFile.MediaEpisode.Year,
		SeasonNumber:  mediaFile.MediaSeason.SeasonNumber,
		EpisodeNumber: mediaFile.MediaEpisode.EpisodeNumber,
		Season:        mediaFile.MediaSeason.SeasonNumber,
		Episode:       mediaFile.MediaEpisode.EpisodeNumber,
		DateAdded:     time.Now().Format("2006-01-02 15:04:05"),
		Director:      mediaFile.Media.Director,
		Outline:       fmt.Sprintf("<![CDATA[%s]]>", mediaFile.MediaEpisode.Overview),
		Plot:          fmt.Sprintf("<![CDATA[%s]]>", mediaFile.MediaEpisode.Overview),
	}
	if t.scrapePath.ExcludeNoImageActor {
		episode.Actor = make([]mediautil.Actor, 0)
		for _, actor := range mediaFile.Media.Actors {
			if actor.Thumb != "" {
				episode.Actor = append(episode.Actor, actor)
			}
		}
	} else {
		episode.Actor = mediaFile.Media.Actors
	}
	episodePath := mediaFile.GetTmpFullSeasonPath()
	episodeNfoFile := filepath.Join(episodePath, mediaFile.GetEpisodeNfoName())
	err := mediautil.WriteEpisodeNfo(episode, episodeNfoFile)
	if err != nil {
		helpers.AppLogger.Errorf("生成集的 NFO 文件失败，电视剧 %s 季 %d 集 %d，文件路径：%s，错误：%v", mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber, episodeNfoFile, err)
		return err
	} else {
		helpers.AppLogger.Debugf("生成集的 NFO 文件成功，电视剧 %s 季 %d 集 %d 文件路径：%s", mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber, episodeNfoFile)
	}
	return nil
}

// GetEpisodeUploadFiles 校验本集必需的 NFO，只在海报存在时将其加入文件列表。
func (t *tvShowScrapeImpl) GetEpisodeUploadFiles(mediaFile *models.ScrapeMediaFile) ([]uploadFile, error) {
	destPath := mediaFile.GetDestFullSeasonPath()
	destPathId := mediaFile.NewSeasonPathId
	if destPathId == "" {
		destPathId = mediaFile.NewPathId
	}
	sourcePath := mediaFile.GetTmpFullSeasonPath()
	fileList := make([]uploadFile, 0)
	nfoName := mediaFile.GetEpisodeNfoName()
	file := uploadFile{
		ID:         fmt.Sprintf("%d", mediaFile.ID),
		DestPathId: destPathId,
		DestPath:   destPath,
		FileName:   nfoName,
		SourcePath: filepath.Join(sourcePath, nfoName),
	}
	if _, err := os.Stat(file.SourcePath); err != nil {
		return nil, fmt.Errorf("读取集 NFO 文件 %s 失败：%w", file.SourcePath, err)
	}
	fileList = append(fileList, file)
	jpgName := mediaFile.GetEpisodePosterName()
	file = uploadFile{
		ID:         fmt.Sprintf("%d", mediaFile.ID),
		DestPathId: destPathId,
		DestPath:   destPath,
		FileName:   jpgName,
		SourcePath: filepath.Join(sourcePath, jpgName),
	}
	if _, err := os.Stat(file.SourcePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fileList, nil
		}
		return nil, fmt.Errorf("读取集海报文件 %s 失败：%w", file.SourcePath, err)
	}
	fileList = append(fileList, file)
	return fileList, nil
}

// SyncFilesToSTRMPath 将剧集 STRM 和元数据经由唯一共享 syncstrm 核心写入关联同步目录。
func (t *tvShowScrapeImpl) SyncFilesToSTRMPath(mediaFile *models.ScrapeMediaFile, files []uploadFile) error {
	if mediaFile == nil || mediaFile.MediaEpisode == nil {
		return nil
	}
	seasonPath := mediaFile.GetDestFullSeasonPath()
	remoteLookupPath := seasonPath
	if mediaFile.Media != nil && mediaFile.Media.Path != "" {
		remoteLookupPath = mediaFile.Media.Path
	}
	videoFileName := mediaFile.MediaEpisode.VideoFileName
	if videoFileName == "" {
		if mediaFile.NewVideoBaseName != "" && mediaFile.VideoExt != "" {
			videoFileName = mediaFile.NewVideoBaseName + mediaFile.VideoExt
		} else {
			videoFileName = mediaFile.VideoFilename
		}
	}
	videoFileID := mediaFile.MediaEpisode.VideoFileId
	if videoFileID == "" {
		videoFileID = mediaFile.VideoFileId
	}
	videoPickCode := mediaFile.MediaEpisode.VideoPickCode
	if videoPickCode == "" {
		videoPickCode = mediaFile.VideoPickCode
	}
	parentID := mediaFile.NewSeasonPathId
	if parentID == "" {
		parentID = mediaFile.NewPathId
	}
	if parentID == "" {
		parentID = seasonPath
	}
	return t.syncFilesToSTRMPath(remoteLookupPath, &syncstrm.SyncFileCache{
		SourceType:   mediaFile.SourceType,
		Path:         seasonPath,
		ParentId:     parentID,
		FileType:     cloudtypes.TypeFile,
		FileName:     videoFileName,
		FileId:       videoFileID,
		PickCode:     videoPickCode,
		OpenlistSign: mediaFile.MediaEpisode.VideoOpenListSign,
		FileSize:     0,
		MTime:        0,
		IsVideo:      true,
		IsMeta:       false,
	}, files)
}

func (t *tvShowScrapeImpl) UploadEpisodeScrapeFile(mediaFile *models.ScrapeMediaFile) error {
	// helpers.AppLogger.Infof("开始处理电视剧 %s 季 %d 集 %d 的元数据", mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber)
	files, err := t.GetEpisodeUploadFiles(mediaFile)
	if err != nil {
		return err
	}
	// 将文件同步到 STRM 同步目录内
	if err := t.SyncFilesToSTRMPath(mediaFile, files); err != nil {
		return err
	}
	// 如果是本地文件直接移动到目标位置
	ok, err := t.MoveLocalTempFileToDest(mediaFile, files)
	if err == nil {
		return nil
	}
	if !ok {
		// 标记为失败
		return err
	}
	for _, file := range files {
		err := models.AddUploadTaskFromMediaFile(mediaFile, t.scrapePath, file.FileName, file.SourcePath, joinRollbackPath(mediaFile.SourceType, file.DestPath, file.FileName), file.DestPathId, false)
		if err != nil {
			helpers.AppLogger.Errorf("添加上传任务 %s 失败，失败原因：%v", file.FileName, err)
		}
	}
	// // 将上传文件添加到上传队列
	// helpers.AppLogger.Infof("完成电视剧 %s 季 %d 集 %d 的元数据处理", mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber)
	return nil
}

func (t *tvShowScrapeImpl) RollbackEpisode(mediaFile *models.ScrapeMediaFile) error {
	if mediaFile == nil {
		return errors.New("回滚的剧集单集记录为空")
	}
	videoExt := mediaFile.VideoExt
	if videoExt == "" {
		videoExt = filepath.Ext(mediaFile.VideoFilename)
	}
	oldVideoBaseName := strings.TrimSuffix(scrapePathBase(mediaFile.SourceType, mediaFile.VideoFilename), videoExt)
	newEpisodeBaseName := helpers.SanitizePathSegments(fmt.Sprintf("%s - S%02dE%02d", mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber))
	if newEpisodeBaseName == "" {
		newEpisodeBaseName = oldVideoBaseName
	}

	if mediaFile.ScrapeType == models.ScrapeTypeOnly {
		destPath := mediaFile.GetDestFullSeasonPath()
		files := []models.WillDeleteFile{
			{FullFilePath: joinRollbackPath(mediaFile.SourceType, destPath, mediaFile.GetEpisodeNfoName())},
			{FullFilePath: joinRollbackPath(mediaFile.SourceType, destPath, mediaFile.GetEpisodePosterName())},
		}
		if err := t.renameImpl.CheckAndDeleteFiles(mediaFile, files); err != nil {
			helpers.AppLogger.Errorf("删除已上传的单集元数据文件失败：错误类型=%T", err)
			return err
		}
	}

	targetDirPath := mediaFile.TvshowPath
	targetDirId := mediaFile.TvshowPathId
	if mediaFile.HasRemoteSeasonPath() {
		targetDirPath = mediaFile.Path
		targetDirId = mediaFile.PathId
	}

	destSeasonDir := ""
	destSeasonDirID := ""
	if mediaFile.MediaSeason != nil {
		destSeasonDir = mediaFile.MediaSeason.Path
		destSeasonDirID = mediaFile.MediaSeason.PathId
		if destSeasonDir == "" && isRollbackPathLike(destSeasonDirID) {
			destSeasonDir = destSeasonDirID
		}
	}
	if destSeasonDir == "" && mediaFile.DestPath != "" {
		destSeasonDir = mediaFile.GetDestFullSeasonPath()
	}

	ownDestFiles := make([]models.WillDeleteFile, 0)

	if mediaFile.ScrapeType == models.ScrapeTypeScrapeAndRename || mediaFile.ScrapeType == models.ScrapeTypeOnlyRename {

		// 回滚外挂字幕文件
		if mediaFile.MediaEpisode != nil {
			if len(mediaFile.MediaEpisode.SubtitleFiles) == 0 && mediaFile.MediaEpisode.SubtitleFileJson != "" {
				if subs, subErr := helpers.StringJson[[]*models.MediaMetaFiles](mediaFile.MediaEpisode.SubtitleFileJson); subErr == nil {
					mediaFile.MediaEpisode.SubtitleFiles = subs
				}
			}
		}
		if mediaFile.MediaEpisode != nil && len(mediaFile.MediaEpisode.SubtitleFiles) > 0 {
			for idx, sub := range mediaFile.MediaEpisode.SubtitleFiles {
				if sub == nil {
					continue
				}
				subFileName := scrapePathBase(mediaFile.SourceType, sub.FileName)
				if sub.FileName == "" {
					subFileName = scrapePathBase(mediaFile.SourceType, sub.FileId)
				}
				subExists := false
				if mediaFile.RenameType != models.RenameTypeMove {
					origSubID := resolveRollbackOrigSubtitleID(mediaFile.SourceType, targetDirId, mediaFile.SubtitleFiles, idx, sub)
					if origSubID != "" {
						origSubName := subFileName
						if idx >= 0 && idx < len(mediaFile.SubtitleFiles) && mediaFile.SubtitleFiles[idx] != nil && mediaFile.SubtitleFiles[idx].FileName != "" {
							origSubName = mediaFile.SubtitleFiles[idx].FileName
						}
						origTargetSubName := rollbackSubtitleTargetName(origSubName, oldVideoBaseName, mediaFile.NewVideoBaseName, newEpisodeBaseName)
						newSubID, err := t.renameImpl.ExistsAndRename(origSubID, origTargetSubName)
						if err != nil {
							helpers.AppLogger.Errorf("回滚重命名原字幕文件 %s 失败：错误类型=%T", origSubID, err)
							return err
						}
						if newSubID != "" {
							subExists = true
							destSubPath := resolveRollbackDestFilePath(mediaFile.SourceType, destSeasonDir, sub.FileId, subFileName)
							restoredSubPath := joinRollbackPath(mediaFile.SourceType, targetDirPath, origTargetSubName)
							if destSubPath != "" && !isSameRollbackFile(mediaFile.SourceType, destSubPath, sub.FileId, restoredSubPath, origSubID) {
								ownDestFiles = append(ownDestFiles, models.WillDeleteFile{FullFilePath: destSubPath})
							}
						}
					}
				}
				if subExists || sub.FileId == "" {
					continue
				}
				targetSubName := rollbackSubtitleTargetName(subFileName, oldVideoBaseName, mediaFile.NewVideoBaseName, newEpisodeBaseName)
				moveFile := models.MoveNewFileToSourceFile{
					FileId:       sub.FileId,
					FileFullPath: joinRollbackPath(mediaFile.SourceType, targetDirPath, subFileName),
					PathId:       targetDirId,
				}
				if err := t.renameImpl.MoveFiles(moveFile); err != nil {
					helpers.AppLogger.Errorf("回滚移动字幕文件 %s 失败：错误类型=%T", sub.FileName, err)
					return err
				}
				movedSubID := moveFile.FileId
				if mediaFile.SourceType != models.SourceType115 && targetDirId != "" {
					movedSubID = joinRollbackPath(mediaFile.SourceType, targetDirId, scrapePathBase(mediaFile.SourceType, moveFile.FileId))
				}
				if err := rollbackRenameIfNeeded(t.renameImpl, mediaFile.SourceType, movedSubID, subFileName, targetSubName); err != nil {
					helpers.AppLogger.Errorf("回滚重命名字幕文件 %s 失败：错误类型=%T", movedSubID, err)
					return err
				}
			}
		}

		// 回滚视频文件
		targetVideoName := newEpisodeBaseName + videoExt
		videoExists := false
		if mediaFile.RenameType != models.RenameTypeMove {
			origVideoID := mediaFile.VideoFileId
			if mediaFile.SourceType != models.SourceType115 && targetDirId != "" {
				origVideoID = joinRollbackPath(mediaFile.SourceType, targetDirId, scrapePathBase(mediaFile.SourceType, mediaFile.VideoFilename))
			}
			if origVideoID != "" {
				newVideoID, err := t.renameImpl.ExistsAndRename(origVideoID, targetVideoName)
				if err != nil {
					helpers.AppLogger.Errorf("回滚重命名原视频文件 %s 失败：错误类型=%T", origVideoID, err)
					return err
				}
				if newVideoID != "" {
					videoExists = true
					if mediaFile.MediaEpisode != nil {
						destVideoName := mediaFile.MediaEpisode.VideoFileName
						if destVideoName == "" && mediaFile.NewVideoBaseName != "" {
							destVideoName = mediaFile.NewVideoBaseName + videoExt
						}
						destVideoPath := resolveRollbackDestFilePath(mediaFile.SourceType, destSeasonDir, mediaFile.MediaEpisode.VideoFileId, destVideoName)
						restoredVideoPath := joinRollbackPath(mediaFile.SourceType, targetDirPath, targetVideoName)
						if destVideoPath != "" && !isSameRollbackFile(mediaFile.SourceType, destVideoPath, mediaFile.MediaEpisode.VideoFileId, restoredVideoPath, origVideoID) {
							ownDestFiles = append(ownDestFiles, models.WillDeleteFile{FullFilePath: destVideoPath})
						}
					}
				}
			}
		}
		if !videoExists {
			destVideoID := ""
			if mediaFile.MediaEpisode != nil {
				destVideoID = mediaFile.MediaEpisode.VideoFileId
			}
			if destVideoID == "" && mediaFile.SourceType != models.SourceType115 && mediaFile.NewVideoBaseName != "" {
				destVideoID = joinRollbackPath(mediaFile.SourceType, mediaFile.GetDestFullSeasonPath(), mediaFile.NewVideoBaseName+videoExt)
			}
			if destVideoID == "" {
				return fmt.Errorf("缺少已整理的视频文件标识，无法回滚电视剧 %s 季 %d 集 %d", mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber)
			}
			videoFileName := scrapePathBase(mediaFile.SourceType, destVideoID)
			if mediaFile.SourceType == models.SourceType115 {
				switch {
				case mediaFile.MediaEpisode != nil && mediaFile.MediaEpisode.VideoFileName != "":
					videoFileName = scrapePathBase(mediaFile.SourceType, mediaFile.MediaEpisode.VideoFileName)
				case mediaFile.NewVideoBaseName != "":
					videoFileName = scrapePathBase(mediaFile.SourceType, mediaFile.NewVideoBaseName+videoExt)
				}
			}
			moveFile := models.MoveNewFileToSourceFile{
				FileId:       destVideoID,
				FileFullPath: joinRollbackPath(mediaFile.SourceType, targetDirPath, videoFileName),
				PathId:       targetDirId,
			}
			if err := t.renameImpl.MoveFiles(moveFile); err != nil {
				helpers.AppLogger.Errorf("回滚移动视频文件失败：错误类型=%T", err)
				return err
			}
			movedVideoID := moveFile.FileId
			if mediaFile.SourceType != models.SourceType115 && targetDirId != "" {
				movedVideoID = joinRollbackPath(mediaFile.SourceType, targetDirId, scrapePathBase(mediaFile.SourceType, moveFile.FileId))
			}
			if err := rollbackRenameIfNeeded(t.renameImpl, mediaFile.SourceType, movedVideoID, videoFileName, targetVideoName); err != nil {
				helpers.AppLogger.Errorf("回滚重命名视频文件失败：错误类型=%T", err)
				return err
			}
		}

		// 仅清理本集自身的目标视频副本、字幕副本以及单集 NFO/封面（绝不清理共享的 tvshow.nfo / season.nfo）
		if mediaFile.ScrapeType != models.ScrapeTypeOnlyRename && mediaFile.NewVideoBaseName != "" && destSeasonDir != "" {
			if !isRollbackProtectedDirForSource(
				mediaFile.SourceType,
				destSeasonDir,
				destSeasonDirID,
				rollbackProtectedDir{path: targetDirPath, id: targetDirId},
				rollbackProtectedDir{path: mediaFile.Path, id: mediaFile.PathId},
				rollbackProtectedDir{path: mediaFile.TvshowPath, id: mediaFile.TvshowPathId},
				rollbackProtectedDir{path: mediaFile.SourcePath, id: mediaFile.SourcePathId},
			) {
				if nfoPath := joinRollbackPath(mediaFile.SourceType, destSeasonDir, mediaFile.GetEpisodeNfoName()); nfoPath != "" {
					ownDestFiles = append(ownDestFiles, models.WillDeleteFile{FullFilePath: nfoPath})
				}
				if posterPath := joinRollbackPath(mediaFile.SourceType, destSeasonDir, mediaFile.GetEpisodePosterName()); posterPath != "" {
					ownDestFiles = append(ownDestFiles, models.WillDeleteFile{FullFilePath: posterPath})
				}
			}
		}
		if len(ownDestFiles) > 0 {
			if err := t.renameImpl.CheckAndDeleteFiles(mediaFile, ownDestFiles); err != nil {
				helpers.AppLogger.Errorf("清理当前单集目标副本及单集元数据失败：错误类型=%T", err)
				return err
			}
		}
	}

	// 检查同季、同剧是否还有其他待回滚/未删除的集，避免多集回滚时提前删除仍被其他集使用的目标目录和元数据。
	var remainingSeasonCount int64
	if mediaFile.MediaSeasonId > 0 {
		if err := db.Db.Model(&models.ScrapeMediaFile{}).Where("media_season_id = ? AND id <> ?", mediaFile.MediaSeasonId, mediaFile.ID).Count(&remainingSeasonCount).Error; err != nil {
			return err
		}
	}
	var remainingShowCount int64
	if mediaFile.MediaId > 0 {
		if err := db.Db.Model(&models.ScrapeMediaFile{}).Where("media_id = ? AND id <> ?", mediaFile.MediaId, mediaFile.ID).Count(&remainingShowCount).Error; err != nil {
			return err
		}
	}

	if mediaFile.ScrapeType != models.ScrapeTypeOnly {
		protectedDirs := appendCategoryProtectedDir([]rollbackProtectedDir{
			{path: targetDirPath, id: targetDirId},
			{path: mediaFile.Path, id: mediaFile.PathId},
			{path: mediaFile.TvshowPath, id: mediaFile.TvshowPathId},
			{path: mediaFile.SourcePath, id: mediaFile.SourcePathId},
			{path: mediaFile.DestPath, id: mediaFile.DestPathId},
		}, mediaFile, t.categoryMap())
		if mediaFile.MediaSeasonId > 0 && remainingSeasonCount == 0 && mediaFile.MediaSeason != nil && (mediaFile.MediaSeason.Path != "" || mediaFile.MediaSeason.PathId != "") {
			if mediaFile.Media == nil || !isSameRollbackDir(mediaFile.SourceType, mediaFile.MediaSeason.Path, mediaFile.MediaSeason.PathId, mediaFile.Media.Path, mediaFile.Media.PathId) {
				if err := safeDeleteRollbackDir(t.renameImpl, mediaFile, "目标季目录", mediaFile.MediaSeason.Path, mediaFile.MediaSeason.PathId, protectedDirs...); err != nil {
					return err
				}
			}
		}
		if mediaFile.MediaId > 0 && remainingShowCount == 0 && mediaFile.Media != nil && (mediaFile.Media.Path != "" || mediaFile.Media.PathId != "") {
			if err := safeDeleteRollbackDir(t.renameImpl, mediaFile, "目标电视剧目录", mediaFile.Media.Path, mediaFile.Media.PathId, protectedDirs...); err != nil {
				return err
			}
		}
	}

	if mediaFile.MediaEpisodeId > 0 {
		if err := db.Db.Delete(&models.MediaEpisode{}, mediaFile.MediaEpisodeId).Error; err != nil {
			return err
		}
	}
	if mediaFile.ID > 0 {
		if err := db.Db.Delete(&models.ScrapeMediaFile{}, mediaFile.ID).Error; err != nil {
			return err
		}
	}
	if mediaFile.MediaSeasonId > 0 && remainingSeasonCount == 0 {
		if err := db.Db.Delete(&models.MediaSeason{}, mediaFile.MediaSeasonId).Error; err != nil {
			return err
		}
	}
	if mediaFile.MediaId > 0 && remainingShowCount == 0 {
		if err := db.Db.Delete(&models.Media{}, mediaFile.MediaId).Error; err != nil {
			return err
		}
	}
	return nil
}
