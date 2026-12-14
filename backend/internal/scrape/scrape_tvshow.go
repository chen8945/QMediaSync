package scrape

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/mediautil"
	"qmediasync/internal/models"
	"qmediasync/internal/providers/tmdb"
)

type tvShowFinishKey struct {
	scrapePathID uint
	mediaID      uint
	tmdbID       int64
	batchNo      string
	tvshowPath   string
}

type tvShowScrapeImpl struct {
	ScrapeBase
	fileTasks     chan *tvshowTask
	episodeTasks  chan uint
	finishMu      sync.Mutex
	finishedShows map[tvShowFinishKey]bool
}

type tvshowTask struct {
	mediaFile *models.ScrapeMediaFile
	seasons   []uint
}

func NewTvShowScrapeImpl(scrapePath *models.ScrapePath, categoryState *CategoryState, ctx context.Context, v115Client *v115open.OpenClient, openlistClient *openlist.Client, baiduPanClient *baidupan.Client) (*tvShowScrapeImpl, error) {
	base, err := newScrapeBase(scrapePath, categoryState, ctx, v115Client, openlistClient, baiduPanClient)
	if err != nil {
		return nil, err
	}
	tmdbImpl := NewTmdbTvShowImpl(scrapePath, ctx, base.tmdbClient, base.settings)
	base.identifyImpl = NewIdTvShowImpl(scrapePath, ctx, tmdbImpl, base.aiClient, base.aiPrompt())
	base.categoryImpl = NewCategoryTvShowImpl(scrapePath, categoryState)
	base.renameImpl = NewRenameTvShowImpl(scrapePath, ctx, v115Client, openlistClient, baiduPanClient)
	return &tvShowScrapeImpl{ScrapeBase: base}, nil
}

// 先处理电视剧：按 PathId 分组，每组取第一条；识别后更新同批次、同 PathId 记录的 TMDB ID、name、year，再将这些 ID 放入待处理队列
func (t *tvShowScrapeImpl) Start() error {
	// 查询数据库中所有待刮削和待整理的记录总数来决定要启动的工作协程数量
	total := models.GetScannedScrapeMediaFilesTotal(t.scrapePath.ID, t.scrapePath.MediaType)
	if total == 0 {
		helpers.AppLogger.Infof("没有待刮削和待整理的记录，无需启动刮削任务")
		return nil
	}
	t.fileTasks = make(chan *tvshowTask, t.scrapePath.GetMaxThreads())
	t.episodeTasks = make(chan uint, 100)
	// 每次从数据库中查询 maxThreads 个任务加入队列，等待处理完成后继续下一次查询，直到查不到数据
	// 启动 N 个协程，由 t.ctx 控制是否取消
	wg := &sync.WaitGroup{}
	episodeWg := &sync.WaitGroup{}
	var showWorkers, episodeWorkers sync.WaitGroup
	for i := 0; i < t.scrapePath.GetMaxThreads(); i++ {
		showWorkers.Go(func() { t.scrapeTvShow(i+1, wg, episodeWg) })
		episodeWorkers.Go(func() { t.scrapeEpisode(i+1, episodeWg) })
	}
	defer func() {
		close(t.fileTasks)
		showWorkers.Wait()
		close(t.episodeTasks)
		episodeWorkers.Wait()
	}()
mainloop:
	for {
		select {
		case <-t.ctx.Done():
			helpers.AppLogger.Infof("电视剧刮削任务已取消")
			break mainloop
		default:
		}
		// 从数据库取数据
		// 扫描阶段已经提取了季和集的序号，这里获取到的是用剧分组的所有数据，需要处理成剧->季的形式
		mediaFiles := models.GetScannedScrapeMediaFilesGroupByTvshowPathId(t.scrapePath.ID, t.scrapePath.GetMaxThreads()*2)
		if len(mediaFiles) == 0 {
			helpers.AppLogger.Debugf("所有待刮削和待整理记录都已加入处理队列，关闭队列通道，等待执行完成")
			break mainloop
		}
		tvshowTasks := make(map[string]*tvshowTask, 0)
	fileloop:
		for _, mediaFile := range mediaFiles {
			// helpers.AppLogger.Infof("处理电视剧 %s 季 %d", filepath.Base(mediaFile.TvshowPath), mediaFile.SeasonNumber)
			if _, ok := tvshowTasks[mediaFile.TvshowPathId]; !ok {
				tvshowTasks[mediaFile.TvshowPathId] = &tvshowTask{
					mediaFile: mediaFile,
					seasons:   make([]uint, 0),
				}
			}
			// 去重
			if slices.Contains(tvshowTasks[mediaFile.TvshowPathId].seasons, mediaFile.ID) {
				continue fileloop
			}
			tvshowTasks[mediaFile.TvshowPathId].seasons = append(tvshowTasks[mediaFile.TvshowPathId].seasons, mediaFile.ID)
		}
		for _, tvshowTask := range tvshowTasks {
			wg.Add(1)
			select {
			case t.fileTasks <- tvshowTask:
			case <-t.ctx.Done():
				wg.Done()
				break mainloop
			}
			helpers.AppLogger.Debugf("电视剧 %s 已加入处理队列", tvshowTask.mediaFile.VideoFilename)
		}
		helpers.AppLogger.Debugf("已加入 %d 个季到处理队列，等待刮削完成", len(tvshowTasks))
		wg.Wait()
		episodeWg.Wait() // 等待集处理队列完成
	}
	return t.ctx.Err()
}

func (t *tvShowScrapeImpl) scrapeTvShow(taskIndex int, wg *sync.WaitGroup, episodeWg *sync.WaitGroup) {
	for tt := range t.fileTasks {
		if t.ctx.Err() != nil {
			wg.Done()
			continue
		}
		helpers.AppLogger.Debugf("电视剧工作线程 %d 开始处理电视剧 %s", taskIndex, filepath.Base(tt.mediaFile.TvshowPath))
		err := t.ProcessTvShow(tt)
		if err != nil {
			wg.Done()
			helpers.AppLogger.Errorf("电视剧工作线程 %d 刮削电视剧 %s 失败：原因=%q，错误类型=%T", taskIndex, filepath.Base(tt.mediaFile.TvshowPath),
				helpers.SafeLogError(err, t.settings.GetTmdbApiKey(), t.settings.GetTmdbAccessToken(), t.settings.GetFanartApiKey(), configsettings.GetAIApiKey(&t.settings)), err)
			continue
		}
		helpers.AppLogger.Debugf("电视剧工作线程 %d 完成处理电视剧 %s", taskIndex, filepath.Base(tt.mediaFile.TvshowPath))
	seasonloop:
		for _, seasonMediaFileID := range tt.seasons {
			if t.ctx.Err() != nil {
				helpers.AppLogger.Debugf("电视剧工作线程 %d 检测到刮削任务已停止，退出", taskIndex)
				break seasonloop
			}
			seasonMediaFile := models.GetScrapeMediaFileById(seasonMediaFileID)
			helpers.AppLogger.Debugf("电视剧工作线程 %d 开始处理电视剧 %s 季 %d", taskIndex, filepath.Base(tt.mediaFile.TvshowPath), seasonMediaFile.SeasonNumber)
			serr := t.ProcessSeason(seasonMediaFile)
			if serr != nil {
				helpers.AppLogger.Errorf("电视剧工作线程 %d 刮削电视剧 %s 季 %d 失败：原因=%q，错误类型=%T", taskIndex, filepath.Base(tt.mediaFile.TvshowPath), seasonMediaFile.SeasonNumber,
					helpers.SafeLogError(serr, t.settings.GetTmdbApiKey(), t.settings.GetTmdbAccessToken(), t.settings.GetFanartApiKey(), configsettings.GetAIApiKey(&t.settings)), serr)
				continue seasonloop
			}
			helpers.AppLogger.Debugf("电视剧工作线程 %d 完成处理电视剧 %s 季 %d", taskIndex, filepath.Base(tt.mediaFile.TvshowPath), seasonMediaFile.SeasonNumber)
			// 将季下所有集加入处理队列
			episodeMediaFileIds := models.GetScrapeMediaFileIdBySeasonId(seasonMediaFile.MediaSeasonId)
			if len(episodeMediaFileIds) == 0 {
				helpers.AppLogger.Debugf("电视剧工作线程 %d 季 %d 下没有集，跳过", taskIndex, seasonMediaFile.SeasonNumber)
				continue seasonloop
			}
			for _, episodeMediaFileID := range episodeMediaFileIds {
				if t.ctx.Err() != nil {
					helpers.AppLogger.Debugf("电视剧工作线程 %d 检测到刮削任务已停止，退出", taskIndex)
					break seasonloop
				}
				episodeWg.Add(1)
				select {
				case t.episodeTasks <- episodeMediaFileID:
				case <-t.ctx.Done():
					episodeWg.Done()
					break seasonloop
				}
				helpers.AppLogger.Debugf("电视剧工作线程 %d 已将 %d 加入集处理队列", taskIndex, episodeMediaFileID)
			}
		}
		// 处理完成后，计数-1
		wg.Done()
	}
}

// 根据提取的信息，先确定电视剧和季
// 然后查询电视剧和季是否存在，如果存在未刮削则刮削电视剧和季；如果存在已刮削，则刮削集
// 整理阶段，先查询电视剧和季是否整理，如果未整理先整理电视剧和季，然后整理集
func (t *tvShowScrapeImpl) ProcessTvShow(tt *tvshowTask) error {
	mediaFile := tt.mediaFile
	// 创建临时目录
	mediaFile.ScrapeRootPath = filepath.Join(helpers.ConfigDir, "tmp", "刮削临时文件", fmt.Sprintf("%d", mediaFile.ScrapePathId), "电视剧")
	if err := os.MkdirAll(mediaFile.ScrapeRootPath, 0700); err != nil {
		helpers.AppLogger.Errorf("创建临时目录失败：%v", err)
		return err
	}
	// 先从文件名或文件夹名字中提取影片名字+年份或 TMDB ID
	if mediaFile.Media == nil || (mediaFile.Media != nil && mediaFile.Media.Status == models.MediaStatusUnScraped) {
		// 检查路径是 tvshow/season/episode.mkv 还是 tvshow/episode.mkv
		t.FillTvshowPath(mediaFile)
		// 待刮削，启动刮削流程
		err := t.ScrapeTvshow(mediaFile)
		if err != nil {
			// 将电视剧下所有集标记为失败
			t.ScrapeFailedAllEdpisode(mediaFile, t.safeErrorReason(err))
			return err
		}
		// 更新电视剧下的所有集的数据
		t.UpdateTvshowDataToAllEpisode(mediaFile)
	}
	if mediaFile.Media != nil && mediaFile.Media.Status == models.MediaStatusScraped {
		// 如果已刮削则整理
		// 整理电视剧
		// 在目标位置创建新目录
		// 上传电视剧的元数据
		// 修改季下所有集的数据
		// 将所有集加入处理队列
		if err := t.MakeTvshowPath(mediaFile, t.categoryMap()); err != nil {
			// 目标目录创建失败或目标路径不合法时不继续整理
			t.RenamedFailedAllEdpisode(mediaFile, t.safeErrorReason(err))
			return err
		}
		// 上传所有刮削好的电视剧的元数据
		if t.scrapePath.ScrapeType != models.ScrapeTypeOnlyRename {
			if uerr := t.UploadTvshowScrapeFile(mediaFile); uerr != nil {
				// 将电视剧下所有集标记为失败
				t.RenamedFailedAllEdpisode(mediaFile, t.safeErrorReason(uerr))
				return uerr
			}
			// 将电视剧标记为已整理
			mediaFile.Media.Status = models.MediaStatusRenamed
			mediaFile.Media.Save()
			helpers.AppLogger.Debugf("电视剧 %s 元数据上传完成，标记为已整理", mediaFile.Media.Name)
		}
	}
	return nil
}

func (t *tvShowScrapeImpl) FillTvshowPath(mediaFile *models.ScrapeMediaFile) error {
	// 根据 tvshowPath 确定 tvshowPathId
	if t.scrapePath.SourceType == models.SourceType115 && mediaFile.TvshowPathId == "" && mediaFile.TvshowPath != "" {
		// 从 115 中查询 tvshowPathId
		tvshowPathDetail, err := t.v115Client.GetFsDetailByPath(t.ctx, mediaFile.TvshowPath)
		if err != nil {
			helpers.AppLogger.Errorf("从 115 中查询电视剧目录详情 %s 失败：错误类型=%T", mediaFile.TvshowPath, err)
			return err
		}
		mediaFile.TvshowPathId = tvshowPathDetail.FileId
	}
	return nil
}

func (t *tvShowScrapeImpl) ScrapeTvshow(mediaFile *models.ScrapeMediaFile) error {
	// 识别
	if err := t.identifyImpl.Identify(mediaFile); err != nil {
		return err
	}
	// 刮削电视剧
	if scrapeErr := t.ScrapeTvshowMedia(mediaFile); scrapeErr != nil {
		return scrapeErr
	}
	// 确定二级分类
	if cerr := t.GenrateCategory(mediaFile); cerr != nil {
		return cerr
	}
	t.GenerateNewTvshowName(mediaFile)
	if mediaFile.ScrapeType != models.ScrapeTypeOnlyRename {
		// 下载图片，生成 NFO 文件
		// 生成本地临时路径
		localTempPath := mediaFile.GetTmpFullTvshowPath()
		if err := os.MkdirAll(localTempPath, 0700); err != nil {
			helpers.AppLogger.Errorf("创建临时目录 %s 失败，下次重试，错误：%v", localTempPath, err)
			return err
		} else {
			helpers.AppLogger.Debugf("临时目录 %s 创建成功", localTempPath)
		}
		// 生成 NFO
		t.GenerateTvShowNfo(mediaFile, localTempPath, t.scrapePath.ExcludeNoImageActor)
		fileList := map[string]string{}
		fileList[t.GetTvshowRealName(mediaFile, "poster.jpg", "image")] = mediaFile.Media.PosterPath
		fileList[t.GetTvshowRealName(mediaFile, "clearlogo.jpg", "image")] = mediaFile.Media.LogoPath
		fileList[t.GetTvshowRealName(mediaFile, "fanart.jpg", "image")] = mediaFile.Media.BackdropPath
		t.DownloadImages(localTempPath, v115open.DEFAULTUA, fileList)
	}
	return nil
}

func (t *tvShowScrapeImpl) ScrapeTvshowMedia(mediaFile *models.ScrapeMediaFile) error {
	helpers.AppLogger.Debugf("刮削电视剧，名称：%s，年份：%d，TMDB ID：%d", mediaFile.Name, mediaFile.Year, mediaFile.TmdbId)
	tmdbInfo := &models.TmdbInfo{}
	// 查询详情
	tvDetail, err := t.tmdbClient.GetTvDetail(t.ctx, mediaFile.TmdbId, t.settings.GetTmdbLanguage())
	if err != nil {
		helpers.AppLogger.Errorf("查询 TMDB 电视剧详情失败，下次重试，失败原因：%v", err)
		return err
	}
	tmdbInfo.TvShowDetail = tvDetail
	// 查询演职人员
	cast, _ := t.tmdbClient.GetTvCredits(t.ctx, mediaFile.TmdbId, t.settings.GetTmdbLanguage())
	tmdbInfo.Credits = cast
	// 查询图片
	images, _ := t.tmdbClient.GetTvImages(t.ctx, mediaFile.TmdbId, t.settings.GetTmdbImageLanguage())
	if images != nil {
		// 如果图片为空,则使用详情中的图片
		if len(images.Posters) == 0 && tvDetail.PosterPath != "" {
			images.Posters = append(images.Posters, tmdb.Image{
				FilePath: tvDetail.PosterPath,
			})
		}
		if len(images.Backdrops) == 0 && tvDetail.BackdropPath != "" {
			images.Backdrops = append(images.Backdrops, tmdb.Image{
				FilePath: tvDetail.BackdropPath,
			})
		}
		tmdbInfo.Images = images
	} else {
		tmdbInfo.Images = &tmdb.Images{}
		if tvDetail.PosterPath != "" {
			tmdbInfo.Images.Posters = append(tmdbInfo.Images.Posters, tmdb.Image{
				FilePath: tvDetail.PosterPath,
			})
		}
		if tvDetail.BackdropPath != "" {
			tmdbInfo.Images.Backdrops = append(tmdbInfo.Images.Backdrops, tmdb.Image{
				FilePath: tvDetail.BackdropPath,
			})
		}
	}
	// 使用 TMDB 信息补全 media 信息
	t.MakeMediaFromTMDB(mediaFile, tmdbInfo)
	return nil
}

func (t *tvShowScrapeImpl) GetTvshowUploadFiles(mediaFile *models.ScrapeMediaFile) []uploadFile {
	destPath := mediaFile.GetDestFullTvshowPath()
	destPathId := mediaFile.NewPathId
	tvshowSourcePath := mediaFile.GetTmpFullTvshowPath()
	fileList := make([]uploadFile, 0)
	nfoName := t.GetTvshowRealName(mediaFile, "", "nfo")
	nfoPath := filepath.Join(tvshowSourcePath, nfoName)
	helpers.AppLogger.Debugf("NFO 文件路径 %s", nfoPath)
	if helpers.PathExists(nfoPath) {
		file := uploadFile{
			ID:         fmt.Sprintf("%d", mediaFile.ID),
			FileName:   nfoName,
			SourcePath: nfoPath,
			DestPath:   destPath,
			DestPathId: destPathId,
		}

		fileList = append(fileList, file)
	}
	imageList := []string{"poster.jpg", "clearlogo.jpg", "clearart.jpg", "square.jpg", "logo.jpg", "fanart.jpg", "backdrop.jpg", "background.jpg", "4kbackground.jpg", "thumb.jpg", "banner.jpg", "disc.jpg"}
	for _, im := range imageList {
		name := t.GetTvshowRealName(mediaFile, im, "image")
		sPath := filepath.Join(tvshowSourcePath, name)
		// helpers.AppLogger.Infof("图片文件路径 %s", sPath)
		if helpers.PathExists(sPath) {
			file := uploadFile{
				ID:         fmt.Sprintf("%d", mediaFile.ID),
				FileName:   name,
				SourcePath: sPath,
				DestPath:   destPath,
				DestPathId: destPathId,
			}
			fileList = append(fileList, file)
		}
	}
	return fileList
}

// 上传电视剧所有生成好的文件
// 先上传电视剧和季的
// 再上传集的
func (t *tvShowScrapeImpl) UploadTvshowScrapeFile(mediaFile *models.ScrapeMediaFile) error {
	helpers.AppLogger.Debugf("开始处理电视剧 %s 的元数据上传", mediaFile.Name)
	files := t.GetTvshowUploadFiles(mediaFile)
	// 如果是本地文件直接移动到目标位置
	ok, err := t.MoveLocalTempFileToDest(mediaFile, files)
	if err == nil {
		helpers.AppLogger.Debugf("移动本地临时文件到目标位置成功")
		return nil
	}
	if !ok {
		helpers.AppLogger.Errorf("移动本地临时文件到目标位置失败，失败原因：%v", err)
		// 标记为失败
		return err
	}
	// 将上传文件添加到上传队列
	for _, file := range files {
		if !helpers.PathExists(file.SourcePath) {
			helpers.AppLogger.Errorf("本地临时文件 %s 不存在，跳过上传", file.SourcePath)
			continue
		}
		err := models.AddUploadTaskFromMediaFile(mediaFile, t.scrapePath, file.FileName, file.SourcePath, joinRollbackPath(mediaFile.SourceType, file.DestPath, file.FileName), file.DestPathId, true)
		if err != nil {
			helpers.AppLogger.Errorf("添加上传任务 %s 失败，失败原因：%v", file.FileName, err)
		}
	}
	return nil
}

func (t *tvShowScrapeImpl) MakeMediaFromTMDB(mediaFile *models.ScrapeMediaFile, tmdbInfo *models.TmdbInfo) {
	if mediaFile.MediaId != 0 {
		mediaFile.QueryRelation()
	}
	if mediaFile.Media == nil {
		mediaFile.Media = &models.Media{
			ScrapePathId: mediaFile.ScrapePathId,
			MediaType:    mediaFile.MediaType,
			Name:         mediaFile.Name,
			Year:         mediaFile.Year,
			TmdbId:       mediaFile.TmdbId,
			Status:       models.MediaStatusUnScraped,
		}
		helpers.AppLogger.Debugf("创建新的 Media 对象：%s，TMDB ID：%d，类型：%s", mediaFile.Media.Name, mediaFile.Media.TmdbId, mediaFile.Media.MediaType)
	}
	mediaFile.Media.FillInfoByTmdbInfo(tmdbInfo, t.settings.GetTmdbImageUrl())
	mediaFile.MediaId = mediaFile.Media.ID
	mediaFile.Name = mediaFile.Media.Name
	mediaFile.Year = mediaFile.Media.Year
	mediaFile.Save()
}

func (t *tvShowScrapeImpl) GenrateCategory(mediaFile *models.ScrapeMediaFile) error {
	// 处理二级分类
	if !mediaFile.EnableCategory {
		return nil
	}
	categoryName, scrapePathCategory := t.categoryImpl.DoCategory(mediaFile)
	if categoryName == "" || scrapePathCategory == nil {
		// 无法确定二级分类则停止刮削
		helpers.AppLogger.Errorf("根据流派 ID 和语言确定电视剧二级分类失败，文件名：%s", mediaFile.Name)
		mediaFile.Failed("根据流派 ID 和语言确定电视剧二级分类失败，停止刮削")
		return errors.New("根据流派 ID 和语言确定电视剧二级分类失败")
	}
	// 分类名参与目标路径拼接，先收敛为安全的相对路径
	mediaFile.CategoryName = helpers.SanitizePathSegments(categoryName)
	mediaFile.ScrapePathCategoryId = scrapePathCategory.ID
	// 保存
	mediaFile.Save()
	helpers.AppLogger.Debugf("根据流派 ID 和语言确定二级分类：%s，分类目录 ID：%s", categoryName, scrapePathCategory.FileId)
	return nil
}

// 生成新的电视剧路径
func (t *tvShowScrapeImpl) GenerateNewTvshowName(mediaFile *models.ScrapeMediaFile) {
	remotePath := mediaFile.GetRemoteTvshowPath() // 不含 SourcePath 的路径
	oldPathName := filepath.Base(remotePath)
	if mediaFile.ScrapeType == models.ScrapeTypeOnly {
		mediaFile.NewPathName = oldPathName
		return
	}
	folderTemplate := t.scrapePath.FolderNameTemplate
	if folderTemplate == "" && remotePath == "" {
		folderTemplate = "{title} ({year})"
	}
	// 模板变量全部为空时保留的原名称，来源端没有电视剧文件夹时退回剧集名称
	folderFallback := oldPathName
	if remotePath == "" {
		folderFallback = mediaFile.Name
	}
	// 根据命名规则生成文件夹名称
	if t.scrapePath.FolderNameTemplate == "" {
		if remotePath == "" {
			mediaFile.NewPathName = GenerateNameByTemplateOrKeep(mediaFile, folderTemplate, folderFallback)
		} else {
			mediaFile.NewPathName = oldPathName
		}
	} else {
		mediaFile.NewPathName = GenerateNameByTemplateOrKeep(mediaFile, t.scrapePath.FolderNameTemplate, folderFallback)
	}
	mediaFile.Media.Path = filepath.Join(mediaFile.DestPath, mediaFile.CategoryName, mediaFile.NewPathName)
	// 保存
	mediaFile.Save()
	mediaFile.Media.Save()
}

func (t *tvShowScrapeImpl) GetTvshowRealName(mediaFile *models.ScrapeMediaFile, name string, filetype string) string {
	if filetype == "nfo" {
		return "tvshow.nfo"
	}
	return name
}

func (t *tvShowScrapeImpl) GenerateTvShowNfo(mediaFile *models.ScrapeMediaFile, localTempPath string, excludeNoImageActor bool) error {
	// 解析 TMDB genre
	nfoPath := filepath.Join(localTempPath, "tvshow.nfo")
	rates := []mediautil.Rating{
		{
			Name:  "tmdb",
			Max:   10,
			Value: mediaFile.Media.VoteAverage,
			Votes: mediaFile.Media.VoteCount,
		},
	}
	genres := make([]string, 0)
	for _, genre := range mediaFile.Media.Genres {
		genres = append(genres, genre.Name)
	}
	has, result := helpers.ChineseToPinyin(mediaFile.Media.Name)
	originalTitle := mediaFile.Media.OriginalName
	SortTitle := mediaFile.Media.Name
	if has {
		originalTitle = fmt.Sprintf("%s #(%s)", mediaFile.Media.Name, result)
		SortTitle = fmt.Sprintf("%s #(%s)", result, mediaFile.Media.Name)
	}
	tv := &mediautil.TVShow{
		Title:         mediaFile.Media.Name,
		OriginalTitle: originalTitle,
		SortTitle:     SortTitle,
		Ratings: struct {
			Rating []mediautil.Rating `xml:"rating,omitempty"`
		}{
			Rating: rates,
		},
		UserRating: mediaFile.Media.VoteAverage,
		Outline:    fmt.Sprintf("<![CDATA[%s]]>", mediaFile.Media.Overview),
		Plot:       fmt.Sprintf("<![CDATA[%s]]>", mediaFile.Media.Overview),
		Tagline:    mediaFile.Media.Tagline,
		Year:       mediaFile.Media.Year,
		DateAdded:  time.Now().Format("2006-01-02 15:04:05"),
		Genre:      genres,
		// Actor:      mediaFile.Media.Actors,
		Director:  mediaFile.Media.Director,
		Id:        mediaFile.Media.ImdbId,
		TmdbId:    mediaFile.Media.TmdbId,
		ImdbId:    mediaFile.Media.ImdbId,
		Premiered: mediaFile.Media.ReleaseDate,
		Aired:     mediaFile.Media.ReleaseDate,
		Uniqueid: []mediautil.UniqueId{
			{
				Id:      mediaFile.Media.ImdbId,
				Type:    "imdb",
				Default: true,
			},
			{
				Id:      fmt.Sprintf("%d", mediaFile.TmdbId),
				Type:    "tmdb",
				Default: false,
			},
		},
	}
	if excludeNoImageActor {
		tv.Actor = make([]mediautil.Actor, 0)
		for _, actor := range mediaFile.Media.Actors {
			if actor.Thumb != "" {
				tv.Actor = append(tv.Actor, actor)
			}
		}
	} else {
		tv.Actor = mediaFile.Media.Actors
	}
	err := mediautil.WriteTVShowNfo(tv, nfoPath)
	if err != nil {
		helpers.AppLogger.Errorf("生成电视剧 NFO 文件失败，文件路径：%s，错误：%v", nfoPath, err)
		return err
	} else {
		helpers.AppLogger.Debugf("生成电视剧 NFO 文件成功，文件路径：%s", nfoPath)
	}
	return nil
}

// 创建父文件夹，电视剧是电视剧目录
func (t *tvShowScrapeImpl) MakeTvshowPath(mediaFile *models.ScrapeMediaFile, categoryMap map[uint]string) error {
	newPathId := ""
	if mediaFile.ScrapeType == models.ScrapeTypeOnly {
		newPathId = mediaFile.TvshowPathId
	} else {
		parentPath, parentId := resolveDestParentPathAndID(mediaFile, categoryMap)
		destFullPath := mediaFile.GetDestFullTvshowPath()
		// 创建目录前的最终防线：目标路径必须仍在目标根目录内
		if err := helpers.EnsureWithinDir(mediaFile.DestPath, destFullPath); err != nil {
			helpers.AppLogger.Errorf("电视剧目标路径不在目标目录内，停止整理：%v", err)
			return err
		}
		helpers.AppLogger.Debugf("电视剧文件夹，目标路径：%s，父目录：%s，父目录 ID：%s", destFullPath, parentPath, parentId)
		var err error
		newPathId, err = t.renameImpl.CheckAndMkDir(destFullPath, parentPath, parentId)
		if err != nil {
			helpers.AppLogger.Errorf("创建电视剧文件夹失败：错误类型=%T", err)
			return err
		}
	}
	mediaFile.NewPathId = newPathId
	if mediaFile.Media != nil {
		mediaFile.Media.PathId = newPathId
		mediaFile.Media.Save()
	}
	mediaFile.Save()
	// 更新电视剧下所有集的 NewPathId
	t.UpdateNewPathIdToAllEpisode(mediaFile)
	return nil
}

func (t *tvShowScrapeImpl) UpdateTvshowDataToAllEpisode(mediaFile *models.ScrapeMediaFile) error {
	// 更新电视剧下的所有集的数据
	// 如果是电视剧，则更新所有同剧文件的 NewPathId 为新创建的文件夹 ID
	// 批量更新
	// 将所有其他相同电视剧的季也修改信息
	// 构造更新数据
	updateData := map[string]any{
		"media_id":                mediaFile.MediaId,
		"tvshow_path_id":          mediaFile.TvshowPathId,
		"name":                    mediaFile.Name,
		"year":                    mediaFile.Year,
		"tmdb_id":                 mediaFile.TmdbId,
		"new_path_name":           mediaFile.NewPathName,
		"new_path_id":             mediaFile.NewPathId,
		"category_name":           mediaFile.CategoryName,
		"scrape_path_category_id": mediaFile.ScrapePathCategoryId,
	}
	// 批量更新
	affectedRows := db.Db.Table("scrape_media_files").Where("scrape_path_id =? AND tvshow_path = ? AND batch_no = ?", mediaFile.ScrapePathId, mediaFile.TvshowPath, mediaFile.BatchNo).Updates(updateData).RowsAffected
	if affectedRows == 0 {
		helpers.AppLogger.Errorf("批量更新电视剧 %s 的所有集信息失败，未更新任何行", mediaFile.Name)
		return errors.New("no rows affected")
	}
	helpers.AppLogger.Debugf("批量更新电视剧 %s 的所有集的信息成功，共更新 %d 行", mediaFile.Name, affectedRows)
	return nil
}

// 更新电视剧下所有集的 NewPathId
func (t *tvShowScrapeImpl) UpdateNewPathIdToAllEpisode(mediaFile *models.ScrapeMediaFile) error {
	// 更新所有集的 NewPathId 为新创建的文件夹 ID
	affectedRows := db.Db.Table("scrape_media_files").Where("scrape_path_id = ? AND tvshow_path = ? AND batch_no = ?", mediaFile.ScrapePathId, mediaFile.TvshowPath, mediaFile.BatchNo).Updates(map[string]any{
		"new_path_id": mediaFile.NewPathId,
	}).RowsAffected
	if affectedRows == 0 {
		helpers.AppLogger.Errorf("批量更新电视剧 %s 的所有集新目录 ID 失败，未更新任何行", mediaFile.Name)
		return errors.New("no rows affected")
	}
	helpers.AppLogger.Debugf("批量更新电视剧 %s 的所有集新目录 ID 成功，共更新 %d 行", mediaFile.Name, affectedRows)
	return nil
}

func (t *tvShowScrapeImpl) ScrapeFailedAllEdpisode(mediaFile *models.ScrapeMediaFile, failedReason string) error {
	failedReason = t.safeTextReason(failedReason)
	// 将所有集标记为失败
	err := db.Db.Table("scrape_media_files").Where("scrape_path_id = ? AND tvshow_path = ? AND batch_no = ?", mediaFile.ScrapePathId, mediaFile.TvshowPath, mediaFile.BatchNo).Updates(map[string]any{
		"status":         models.ScrapeMediaStatusScrapeFailed,
		"failure_reason": failedReason,
	}).Error
	if err != nil {
		helpers.AppLogger.Errorf("批量更新电视剧 %s 的所有集为刮削失败状态失败，失败原因：%v", mediaFile.Name, err)
		return err
	}
	helpers.AppLogger.Debugf("批量更新电视剧 %s 的所有集为刮削失败状态成功", mediaFile.Name)
	return nil
}

func (t *tvShowScrapeImpl) RenamedFailedAllEdpisode(mediaFile *models.ScrapeMediaFile, failedReason string) error {
	failedReason = t.safeTextReason(failedReason)
	// 将所有集标记为失败
	err := db.Db.Table("scrape_media_files").Where("scrape_path_id = ? AND tvshow_path = ? AND batch_no = ?", mediaFile.ScrapePathId, mediaFile.TvshowPath, mediaFile.BatchNo).Updates(map[string]any{
		"status":         models.ScrapeMediaStatusRenameFailed,
		"failure_reason": failedReason,
	}).Error
	if err != nil {
		helpers.AppLogger.Errorf("批量更新电视剧 %s 的所有集为整理失败状态失败，失败原因：%v", mediaFile.Name, err)
		return err
	}
	helpers.AppLogger.Debugf("批量更新电视剧 %s 的所有集为整理失败状态成功", mediaFile.Name)
	return nil
}

// 检查剧和季是否已回滚，没有的话先回滚剧和季，最后回滚集并按引用清理数据库记录。
func (t *tvShowScrapeImpl) Rollback(mediaFile *models.ScrapeMediaFile) error {
	if mediaFile == nil {
		return errors.New("回滚的剧集记录为空")
	}
	if t.renameImpl == nil {
		return errors.New("重命名驱动未初始化")
	}
	// 同批次前序集回滚时可能已经更新了数据库的 TvshowPath/TvshowPathId/Path/PathId，这里先重读最新行避免使用过期路径。
	if mediaFile.ID > 0 {
		var latest models.ScrapeMediaFile
		if err := db.Db.Where("id = ?", mediaFile.ID).First(&latest).Error; err == nil {
			*mediaFile = latest
		}
	}
	mediaFile.DecodeJson()
	mediaFile.QueryRelation()
	if mediaFile.Media == nil {
		helpers.AppLogger.Errorf("电视剧 %s 不存在", mediaFile.Name)
		return fmt.Errorf("电视剧 %s 不存在", mediaFile.Name)
	}
	if mediaFile.MediaSeason == nil {
		helpers.AppLogger.Errorf("电视剧 %s 季 %d 不存在", mediaFile.Name, mediaFile.SeasonNumber)
		return fmt.Errorf("电视剧 %s 季 %d 不存在", mediaFile.Name, mediaFile.SeasonNumber)
	}
	if mediaFile.MediaEpisode == nil {
		helpers.AppLogger.Errorf("电视剧 %s 季 %d 集 %d 不存在", mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber)
		return fmt.Errorf("电视剧 %s 季 %d 集 %d 不存在", mediaFile.Name, mediaFile.SeasonNumber, mediaFile.EpisodeNumber)
	}
	if mediaFile.Media.Status != models.MediaStatusUnScraped {
		// 电视剧未回滚，处理电视剧
		if err := t.RollbackTvShow(mediaFile); err != nil {
			helpers.AppLogger.Errorf("回滚电视剧 %s 失败，失败原因：%v", mediaFile.Name, err)
			return err
		}
		helpers.AppLogger.Infof("回滚电视剧 %s 成功", mediaFile.Name)
	}
	if mediaFile.MediaSeason.Status != models.MediaStatusUnScraped {
		// 季未回滚，处理季
		if err := t.RollbackTvShowSeason(mediaFile); err != nil {
			helpers.AppLogger.Errorf("回滚电视剧 %s 季 %d 失败，失败原因：%v", mediaFile.Name, mediaFile.SeasonNumber, err)
			return err
		}
		helpers.AppLogger.Debugf("回滚电视剧 %s 季 %d 成功", mediaFile.Name, mediaFile.SeasonNumber)
	}
	// 回滚集并按剩余集数量安全清理目标季目录/剧目录与数据库记录
	return t.RollbackEpisode(mediaFile)
}

// 仅刮削的重新刮削逻辑：删除已生成的元数据并清理记录
// 刮削和整理的重新刮削逻辑：
//   - 移动：将文件移动回源目录，如果源目录已删除，则新建同名目录并修改 path、pathId 等
//   - 复制/软链接/硬链接：检查源目录和源视频文件是否依然存在，存在则改名，不存在则从目标目录移回源目录，全部集回滚完成后再删除目标目录
func (t *tvShowScrapeImpl) RollbackTvShow(mediaFile *models.ScrapeMediaFile) error {
	newBaseName := helpers.SanitizePathSegments(fmt.Sprintf("%s (%d) {tmdbid-%d}", mediaFile.Name, mediaFile.Year, mediaFile.TmdbId))
	// 如果是仅刮削则直接按目标路径删除所有上传的剧集元数据（不依赖已被清理的本地临时目录）
	if mediaFile.ScrapeType == models.ScrapeTypeOnly {
		destPath := mediaFile.GetDestFullTvshowPath()
		files := make([]models.WillDeleteFile, 0, 13)
		files = append(files, models.WillDeleteFile{
			FullFilePath: joinRollbackPath(mediaFile.SourceType, destPath, t.GetTvshowRealName(mediaFile, "", "nfo")),
		})
		imageList := []string{"poster.jpg", "clearlogo.jpg", "clearart.jpg", "square.jpg", "logo.jpg", "fanart.jpg", "backdrop.jpg", "background.jpg", "4kbackground.jpg", "thumb.jpg", "banner.jpg", "disc.jpg"}
		for _, im := range imageList {
			files = append(files, models.WillDeleteFile{
				FullFilePath: joinRollbackPath(mediaFile.SourceType, destPath, t.GetTvshowRealName(mediaFile, im, "image")),
			})
		}
		if err := t.renameImpl.CheckAndDeleteFiles(mediaFile, files); err != nil {
			helpers.AppLogger.Errorf("删除已上传的元数据文件失败：错误类型=%T", err)
			return err
		}
		helpers.AppLogger.Debugf("删除已上传的元数据文件成功：%v", files)
	}
	// 如果是刮削和整理或者仅整理
	if mediaFile.ScrapeType == models.ScrapeTypeScrapeAndRename || mediaFile.ScrapeType == models.ScrapeTypeOnlyRename {
		normSourcePath := normalizeScrapePath(mediaFile.SourceType, mediaFile.SourcePath)
		oldTvshowPath := normalizeScrapePath(mediaFile.SourceType, mediaFile.TvshowPath)
		oldTvshowPathId := mediaFile.TvshowPathId
		parentPath := scrapePathDir(mediaFile.SourceType, oldTvshowPath)
		var newPath string
		var pathId string
		existsPathId := ""
		isInSourceRoot := oldTvshowPath == "" || oldTvshowPath == normSourcePath
		if isInSourceRoot {
			newPath = normSourcePath
			pathId = mediaFile.SourcePathId
		} else {
			newPath = joinScrapePath(mediaFile.SourceType, parentPath, newBaseName)
			if mediaFile.RenameType != models.RenameTypeMove && oldTvshowPathId != "" {
				var eerr error
				existsPathId, eerr = t.renameImpl.ExistsAndRename(oldTvshowPathId, newBaseName)
				if eerr != nil {
					helpers.AppLogger.Errorf("重命名旧文件夹 %s 失败：错误类型=%T", oldTvshowPathId, eerr)
					return eerr
				}
			}
			if existsPathId == "" {
				var err error
				pathId, err = t.renameImpl.CheckAndMkDir(newPath, normSourcePath, mediaFile.SourcePathId)
				if err != nil {
					helpers.AppLogger.Errorf("创建父文件夹 %s 失败：错误类型=%T", newPath, err)
					return err
				}
			} else {
				pathId = existsPathId
			}
		}
		mediaFile.TvshowPath = newPath
		mediaFile.TvshowPathId = pathId
		// 更新所有集的电视剧路径与目录 ID
		if err := t.UpdateTvshowPathAndIdToAllEpisode(mediaFile); err != nil {
			helpers.AppLogger.Errorf("更新电视剧 %s 的所有集路径失败：%v", mediaFile.Name, err)
			return err
		}
	}
	// 将 media 设置为已回滚
	mediaFile.Media.Status = models.MediaStatusUnScraped
	mediaFile.Media.Save()
	helpers.AppLogger.Infof("回滚电视剧 %s 成功", mediaFile.Name)
	return nil
}

func (t *tvShowScrapeImpl) UpdateTvshowPathAndIdToAllEpisode(mediaFile *models.ScrapeMediaFile) error {
	// 更新电视剧下的所有集的数据
	// 如果是电视剧，则更新所有同剧文件的 NewPathId 为新创建的文件夹 ID
	// 批量更新
	// 将所有其他相同电视剧的季也修改信息
	// 构造更新数据
	updateData := map[string]any{
		"tvshow_path_id": mediaFile.TvshowPathId,
		"tvshow_path":    mediaFile.TvshowPath,
	}
	// 批量更新
	affectedRows := db.Db.Table("scrape_media_files").Where("scrape_path_id =? AND media_id = ? AND batch_no = ?", mediaFile.ScrapePathId, mediaFile.MediaId, mediaFile.BatchNo).Updates(updateData).RowsAffected
	if affectedRows == 0 {
		helpers.AppLogger.Errorf("批量更新电视剧 %s 的所有集信息失败，未更新任何行", mediaFile.Name)
		return errors.New("no rows affected")
	}
	helpers.AppLogger.Debugf("批量更新电视剧 %s 的所有集的信息成功，共更新 %d 行", mediaFile.Name, affectedRows)
	return nil
}
