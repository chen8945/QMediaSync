package scrape

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	configruntime "qmediasync/internal/config/runtime"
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
	syncscope "qmediasync/internal/syncscope"
)

type movieScrapeImpl struct {
	ScrapeBase
}

func NewMovieScrapeImpl(scrapePath *models.ScrapePath, categoryState *CategoryState, ctx context.Context, v115Client *v115open.OpenClient, openlistClient *openlist.Client, baiduPanClient *baidupan.Client) (*movieScrapeImpl, error) {
	base, err := newScrapeBase(scrapePath, categoryState, ctx, v115Client, openlistClient, baiduPanClient)
	if err != nil {
		return nil, err
	}
	tmdbImpl := NewTmdbMovieImpl(scrapePath, ctx, base.tmdbClient, base.settings)
	base.identifyImpl = NewIdMovieImpl(scrapePath, ctx, tmdbImpl, base.aiClient, base.aiPrompt())
	base.categoryImpl = NewCategoryMovieImpl(scrapePath, categoryState)
	base.renameImpl = NewRenameMovieImpl(scrapePath, ctx, v115Client, openlistClient, baiduPanClient)
	return &movieScrapeImpl{ScrapeBase: base}, nil
}

func (m *movieScrapeImpl) Start() error {
	m.fileTasks = make(chan *models.ScrapeMediaFile, m.scrapePath.GetMaxThreads())
	// 每次从数据库中查询 maxThreads 个任务加入队列，等待处理完成后继续下一次查询，直到查不到数据
	// 启动 N 个协程，由 m.ctx 控制是否取消
	wg := &sync.WaitGroup{}
	max := m.scrapePath.GetMaxThreads()
	// 查询数据库中所有待刮削和待整理的记录总数来决定要启动的工作协程数量
	total := models.GetScannedScrapeMediaFilesTotal(m.scrapePath.ID, m.scrapePath.MediaType)
	if total == 0 {
		helpers.AppLogger.Infof("没有待刮削和待整理的记录，无需启动刮削任务")
		return nil
	}
	threads := min(max, int(total))
	var workers sync.WaitGroup
	for i := range threads {
		workers.Go(func() { m.scrapeWorker(i+1, wg) })
	}
	defer func() { close(m.fileTasks); workers.Wait() }()
mainloop:
	for {
		select {
		case <-m.ctx.Done():
			helpers.AppLogger.Infof("电影刮削任务已取消")
			break mainloop
		default:
			// 从数据库取数据
			mediaFiles := models.GetScannedScrapeMediaFiles(m.scrapePath.ID, m.scrapePath.MediaType, m.scrapePath.GetMaxThreads()*2)
			if len(mediaFiles) == 0 {
				helpers.AppLogger.Debugf("所有待刮削和待整理记录都已加入处理队列，关闭队列通道，等待执行完成")
				break mainloop
			}
			for _, mediaFile := range mediaFiles {
				wg.Add(1)
				select {
				case m.fileTasks <- mediaFile:
				case <-m.ctx.Done():
					wg.Done()
					break mainloop
				}
				helpers.AppLogger.Debugf("文件 %s 已加入刮削处理队列", mediaFile.VideoFilename)
			}
			wg.Wait()
		}
	}
	helpers.AppLogger.Infof("所有刮削整理任务都已完成，本次任务结束")
	return m.ctx.Err()
}

func (m *movieScrapeImpl) scrapeWorker(taskIndex int, wg *sync.WaitGroup) {
	for mediaFile := range m.fileTasks {
		if m.ctx.Err() != nil {
			wg.Done()
			continue
		}
		err := m.Process(mediaFile)
		wg.Done() // 处理完成后，计数-1
		if err != nil {
			helpers.AppLogger.Errorf("任务队列 %d 刮削文件 %s 失败：原因=%q，错误类型=%T", taskIndex, mediaFile.VideoFilename,
				m.safeErrorReason(err), err)
		}
		// 触发单个刮削项完成事件
		realtime.BroadcastEvent(realtime.EventScraperItemComplete, map[string]any{
			"item_id": mediaFile.ID,
			"name":    mediaFile.VideoFilename,
			"status":  string(mediaFile.Status),
			"success": err == nil,
		})
	}
}

func (m *movieScrapeImpl) Process(mediaFile *models.ScrapeMediaFile) error {
	// 创建临时目录
	mediaFile.ScrapeRootPath = filepath.Join(helpers.ConfigDir, "tmp", "刮削临时文件", fmt.Sprintf("%d", mediaFile.ScrapePathId), "电影或其他")
	if err := os.MkdirAll(mediaFile.ScrapeRootPath, 0700); err != nil {
		helpers.AppLogger.Errorf("创建临时目录失败：%v", err)
		return err
	}
	var releaseTmpDir func()
	if mediaFile.ID > 0 && mediaFile.ScrapeType != models.ScrapeTypeOnlyRename {
		releaseTmpDir = models.AcquireMovieTmpDir(mediaFile.GetTmpFullMoviePath())
		defer func() {
			if releaseTmpDir != nil {
				releaseTmpDir()
			}
		}()
	}
	// 先从文件名或文件夹名字中提取影片名字+年份或 TMDB ID
	if mediaFile.Status == models.ScrapeMediaStatusScanned {
		// 待刮削，启动刮削流程
		err := m.Scrape(mediaFile)
		if err != nil {
			mediaFile.Failed(m.safeErrorReason(err))
			return err
		}
	}
	// 改为整理中
	mediaFile.Renaming()
	if err := m.MakeParentPath(mediaFile, m.categoryMap()); err != nil {
		// 目标目录创建失败或目标路径不合法时不继续整理
		mediaFile.RenameFailed(m.safeErrorReason(err))
		return err
	}
	// 非仅刮削时，先移动视频文件到新目录；如果是其他类型仅整理，也移动图片和 NFO 到新目录
	if mediaFile.ScrapeType != models.ScrapeTypeOnly {
		if err := m.renameImpl.RenameAndMove(mediaFile, "", "", ""); err != nil {
			// 整理失败
			mediaFile.RenameFailed(m.safeErrorReason(err))
			return err
		}
		mediaFile.Media.Status = models.MediaStatusRenamed
		mediaFile.Media.Save()
	}
	// 上传所有刮削好的元数据
	if mediaFile.ScrapeType != models.ScrapeTypeOnlyRename {
		if uerr := m.UploadMovieScrapeFile(mediaFile); uerr != nil {
			// 标记为整理失败
			mediaFile.RenameFailed(m.safeErrorReason(uerr))
			return uerr
		}
	} else {
		// 将文件同步到 STRM 同步目录内
		if err := m.SyncFilesToSTRMPath(mediaFile, nil); err != nil {
			mediaFile.RenameFailed(m.safeErrorReason(err))
			return err
		}
	}
	// 释放本条电影对临时目录的活跃占用后再进入 FinishMovie 清理空目录。
	if releaseTmpDir != nil {
		releaseTmpDir()
		releaseTmpDir = nil
	}
	// 将自己标记为完成，状态立即完成，网盘的临时文件等网盘上传完成删除
	m.FinishMovie(mediaFile)
	return nil
}

func (m *movieScrapeImpl) Scrape(mediaFile *models.ScrapeMediaFile) error {
	// 改为刮削中…
	mediaFile.Scraping()
	// 识别
	if err := m.identifyImpl.Identify(mediaFile); err != nil {
		return err
	}
	if scrapeErr := m.ScrapeMovieMedia(mediaFile); scrapeErr != nil {
		return scrapeErr
	}
	// 提取分辨率等信息
	if err := m.FFprobe(mediaFile); err != nil {
		helpers.AppLogger.Errorf("提取视频信息失败，文件名：%s，错误：%v", mediaFile.VideoFilename, err)
	}
	// 确定二级分类
	if cerr := m.GenrateCategory(mediaFile); cerr != nil {
		return cerr
	}
	m.GenerateNewName(mediaFile)
	if mediaFile.ScrapeType != models.ScrapeTypeOnlyRename {
		// 下载图片，生成 NFO 文件
		// 生成本地临时路径
		localTempPath := mediaFile.GetTmpFullMoviePath()
		releaseTmpDir, err := models.EnsureMovieTmpDir(localTempPath)
		if err != nil {
			helpers.AppLogger.Errorf("创建临时目录 %s 失败，下次重试，错误：%v", localTempPath, err)
			mediaFile.Scanned()
			return err
		}
		defer releaseTmpDir()
		helpers.AppLogger.Debugf("临时目录 %s 创建成功", localTempPath)
		nfoName := m.GetMovieRealName(mediaFile, "", "nfo")
		// 生成 NFO
		m.GenerateMovieNfo(mediaFile, localTempPath, nfoName, m.scrapePath.ExcludeNoImageActor)
		fileList := map[string]string{}
		posterExt := filepath.Ext(mediaFile.Media.PosterPath)
		fileList[m.GetMovieRealName(mediaFile, fmt.Sprintf("poster%s", posterExt), "image")] = mediaFile.Media.PosterPath
		logoExt := filepath.Ext(mediaFile.Media.LogoPath)
		fileList[m.GetMovieRealName(mediaFile, fmt.Sprintf("clearlogo%s", logoExt), "image")] = mediaFile.Media.LogoPath
		fanartExt := filepath.Ext(mediaFile.Media.BackdropPath)
		fileList[m.GetMovieRealName(mediaFile, fmt.Sprintf("fanart%s", fanartExt), "image")] = mediaFile.Media.BackdropPath
		m.DownloadImages(localTempPath, v115open.DEFAULTUA, fileList)
		// 从 fanart.tv 查询图片并下载
		if m.scrapePath.EnableFanartTv {
			fileList = m.DownloadMovieImagesFromFanart(mediaFile)
			if fileList != nil {
				m.DownloadImages(localTempPath, v115open.DEFAULTUA, fileList)
			}
		}
	}
	mediaFile.ScrapeFinish()
	return nil
}

// 从 TMDB 刮削元数据和图片信息（不下载，不创建目录）
func (m *movieScrapeImpl) ScrapeMovieMedia(mediaFile *models.ScrapeMediaFile) error {
	// 如果是其他类型，需要读取 NFO 文件
	if mediaFile.MediaType == models.MediaTypeOther {
		return m.CreateMediaFromNfo(mediaFile)
	}
	tmdbInfo := &models.TmdbInfo{}
	// 查询详情
	movieDetail, err := m.tmdbClient.GetMovieDetail(m.ctx, mediaFile.TmdbId, m.settings.GetTmdbLanguage())
	if err != nil {
		helpers.AppLogger.Errorf("查询 TMDB 电影详情失败，下次重试，失败原因：%v", err)
		return err
	}
	tmdbInfo.MovieDetail = movieDetail
	if mediaFile.ScrapeType != models.ScrapeTypeOnlyRename {
		// 查询演职人员
		cast, _ := m.tmdbClient.GetMoviePepoles(m.ctx, mediaFile.TmdbId, m.settings.GetTmdbLanguage())
		tmdbInfo.Credits = cast
		// 查询图片
		images, _ := m.tmdbClient.GetMovieImages(m.ctx, mediaFile.TmdbId, m.settings.GetTmdbImageLanguage())
		if images != nil {
			helpers.AppLogger.Debugf("查询 TMDB 电影图片成功，TMDB ID：%d，语言：%s", mediaFile.TmdbId, m.settings.GetTmdbImageLanguage())
			// 如果图片为空,则使用详情中的图片
			if len(images.Posters) == 0 && movieDetail.PosterPath != "" {
				images.Posters = append(images.Posters, tmdb.Image{
					FilePath: movieDetail.PosterPath,
				})
			}
			if len(images.Backdrops) == 0 && movieDetail.BackdropPath != "" {
				images.Backdrops = append(images.Backdrops, tmdb.Image{
					FilePath: movieDetail.BackdropPath,
				})
			}
		}
		tmdbInfo.Images = images
		// 查询分级信息
		releasesDate, err := m.tmdbClient.GetReleasesDate(m.ctx, mediaFile.TmdbId)
		if err != nil {
			if m.ctx.Err() != nil {
				return m.ctx.Err()
			}
			helpers.AppLogger.Errorf("查询 TMDB 电影分级信息失败，下次重试，失败原因：%v", err)
		} else {
			tmdbInfo.ReleasesDate = releasesDate.Results
		}
	}
	m.MakeMediaFromTMDB(mediaFile, tmdbInfo)
	return nil
}

func (m *movieScrapeImpl) GenrateCategory(mediaFile *models.ScrapeMediaFile) error {
	// 处理二级分类, 关闭或者其他类型不计算二级分类
	if !mediaFile.EnableCategory || mediaFile.MediaType == models.MediaTypeOther {
		return nil
	}
	categoryName, scrapePathCategory := m.categoryImpl.DoCategory(mediaFile)
	if categoryName == "" || scrapePathCategory == nil {
		// 无法确定二级分类则停止刮削
		helpers.AppLogger.Errorf("根据流派 ID 和语言确定电影二级分类失败，文件名：%s", mediaFile.Name)
		mediaFile.Failed("根据流派 ID 和语言确定电影二级分类失败，停止刮削")
		// 释放信号量
		return errors.New("根据流派 ID 和语言确定电影二级分类失败")
	}
	// 分类名参与目标路径拼接，先收敛为安全的相对路径
	mediaFile.CategoryName = helpers.SanitizePathSegments(categoryName)
	mediaFile.ScrapePathCategoryId = scrapePathCategory.ID
	// 保存
	mediaFile.Save()
	helpers.AppLogger.Debugf("根据流派 ID 和语言确定二级分类：%s，分类目录 ID：%s", categoryName, scrapePathCategory.FileId)
	return nil
}

// 生成新文件名和新文件夹名
// 如果仅刮削，则返回原始名字
// 否则根据文件名模板来生成文件名
func (m *movieScrapeImpl) GenerateNewName(mediaFile *models.ScrapeMediaFile) {
	remotePath := mediaFile.GetRemoteMoviePath()
	mediaFile.VideoExt = filepath.Ext(mediaFile.VideoFilename)
	oldPathName := filepath.Base(remotePath)
	baseName := strings.TrimSuffix(filepath.Base(mediaFile.VideoFilename), mediaFile.VideoExt)
	if mediaFile.ScrapeType == models.ScrapeTypeOnly {
		mediaFile.NewPathName = oldPathName
		mediaFile.NewVideoBaseName = baseName
		mediaFile.Media.Path = oldPathName
		mediaFile.Media.PathId = mediaFile.PathId
		return
	}
	folderTemplate := m.scrapePath.FolderNameTemplate
	if m.scrapePath.FolderNameTemplate == "" && remotePath == "" {
		folderTemplate = "{title} ({year})"
	}
	// 模板变量全部为空时保留的原名称，来源端没有影片文件夹时退回视频文件名
	folderFallback := oldPathName
	if remotePath == "" {
		folderFallback = baseName
	}
	// 根据命名规则生成文件夹名称
	if m.scrapePath.FolderNameTemplate == "" {
		if remotePath == "" {
			mediaFile.NewPathName = GenerateNameByTemplateOrKeep(mediaFile, folderTemplate, folderFallback)
		} else {
			mediaFile.NewPathName = oldPathName
		}
	} else {
		mediaFile.NewPathName = GenerateNameByTemplateOrKeep(mediaFile, m.scrapePath.FolderNameTemplate, folderFallback)
	}
	if m.scrapePath.FileNameTemplate == "" {
		mediaFile.NewVideoBaseName = baseName
	} else {
		mediaFile.NewVideoBaseName = GenerateNameByTemplateOrKeep(mediaFile, m.scrapePath.FileNameTemplate, baseName) // 不含扩展名
	}
	mediaFile.Media.Path = filepath.Join(mediaFile.DestPath, mediaFile.CategoryName, mediaFile.NewPathName)
	mediaFile.Media.VideoFileName = mediaFile.NewVideoBaseName + mediaFile.VideoExt
	// 保存
	mediaFile.Save()
	mediaFile.Media.Save()
}

// SyncFilesToSTRMPath 将电影 STRM 和元数据经由唯一共享 syncstrm 核心写入关联同步目录。
func (m *movieScrapeImpl) SyncFilesToSTRMPath(mediaFile *models.ScrapeMediaFile, files []uploadFile) error {
	if mediaFile == nil || mediaFile.Media == nil {
		return nil
	}
	videoFileName := mediaFile.Media.VideoFileName
	if videoFileName == "" {
		if mediaFile.NewVideoBaseName != "" && mediaFile.VideoExt != "" {
			videoFileName = mediaFile.NewVideoBaseName + mediaFile.VideoExt
		} else {
			videoFileName = mediaFile.VideoFilename
		}
	}
	videoFileID := mediaFile.Media.VideoFileId
	if videoFileID == "" {
		videoFileID = mediaFile.VideoFileId
	}
	videoPickCode := mediaFile.Media.VideoPickCode
	if videoPickCode == "" {
		videoPickCode = mediaFile.VideoPickCode
	}
	return m.syncFilesToSTRMPath(mediaFile.Media.Path, &syncstrm.SyncFileCache{
		SourceType:   mediaFile.SourceType,
		Path:         mediaFile.Media.Path,
		ParentId:     mediaFile.Media.PathId,
		FileType:     v115open.TypeFile,
		FileName:     videoFileName,
		FileId:       videoFileID,
		PickCode:     videoPickCode,
		OpenlistSign: mediaFile.Media.VideoOpenListSign,
		FileSize:     0,
		MTime:        0,
		IsVideo:      true,
		IsMeta:       false,
	}, files)
}

func (s *ScrapeBase) syncFilesToSTRMPath(remotePath string, video *syncstrm.SyncFileCache, files []uploadFile) error {
	if s == nil || s.scrapePath == nil || video == nil {
		return nil
	}
	ctx := s.context()
	var syncPath *models.SyncPath
	var preparedVideo syncstrm.SyncFileCache
	var videoLocalPath string
	var metaLocalPaths []string
	var protectedTargets []syncscope.Scope
	for {
		candidate, err := s.scrapePath.GetSyncPathByPathContext(ctx, remotePath)
		if err != nil {
			return err
		}
		if candidate == nil {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Debugf("没有关联的 STRM 同步目录，跳过文件同步：%s", remotePath)
			}
			return nil
		}
		resolvedVideo, vLocalPath, mLocalPaths, err := resolveScrapeStrmTargets(candidate, video, files)
		if err != nil {
			return err
		}
		scopes, err := s.strmOutputScopes(ctx, candidate, &resolvedVideo, vLocalPath, files, mLocalPaths)
		if err != nil {
			return err
		}
		// 一次等待所有写入位置，不能拿着目标文件锁再等待其他同步。
		release, err := syncscope.Acquire(ctx, scopes...)
		if err != nil {
			return err
		}
		syncPath, err = s.scrapePath.GetSyncPathByPathContext(ctx, remotePath)
		if err != nil {
			release()
			return err
		}
		if syncPath == nil || candidate.Scope() != syncPath.Scope() {
			// 等待时关联目录可能已被修改或删除，按新配置重新选择。
			release()
			continue
		}
		currentVideo, currentVideoLocal, currentMetaLocals, err := resolveScrapeStrmTargets(syncPath, video, files)
		if err != nil {
			release()
			return err
		}
		currentScopes, err := s.strmOutputScopes(ctx, syncPath, &currentVideo, currentVideoLocal, files, currentMetaLocals)
		if err != nil {
			release()
			return err
		}
		if !slices.Equal(scopes, currentScopes) {
			release()
			continue
		}

		preparedVideo = currentVideo
		videoLocalPath = currentVideoLocal
		metaLocalPaths = currentMetaLocals
		protectedTargets = scopes
		defer release()
		break
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkScrapeOutputPath(videoLocalPath, protectedTargets[1].LocalPath); err != nil {
		return err
	}

	collector := s.newRefreshCollector()
	req := syncstrm.DirectStrmGenerationRequest{
		SyncPathID:          syncPath.ID,
		SourceType:          syncPath.SourceType,
		AccountID:           syncPath.AccountId,
		RemoteRootPath:      syncPath.RemotePath,
		LocalRootPath:       syncPath.LocalPath,
		Root115Parts:        syncPath.RootPathParts,
		File:                &preparedVideo,
		Config:              scrapeStrmConfigForSyncPath(syncPath, preparedVideo.FileSize),
		RefreshMediaServers: true,
		Collector:           collector,
	}
	res, err := s.generateStrmDirect(ctx, req)
	if err != nil {
		if res == nil {
			return fmt.Errorf("生成 STRM 文件失败：%w", err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("解析媒体库刷新目标失败：%v", err)
		}
	}
	if res != nil && res.Skipped {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("按 STRM 规则跳过生成：%s（原因：%s）", res.LocalStrmPath, res.SkipReason)
		}
		return ctx.Err()
	}

	metaCopied := false
	for i, file := range files {
		destFile := metaLocalPaths[i]
		if err := checkScrapeOutputPath(destFile, protectedTargets[i+2].LocalPath); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		destPath := filepath.Dir(destFile)
		if err := helpers.CreateDirWithPerm(destPath, syncstrm.DefaultStrmDirPerm); err != nil {
			return fmt.Errorf("创建目录 %s 失败：%w", destPath, err)
		}
		if err := helpers.CopyFile(file.SourcePath, destFile); err != nil {
			return fmt.Errorf("复制文件 %s 到 %s 失败：%w", file.SourcePath, destFile, err)
		}
		metaCopied = true
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("复制文件 %s 到 %s 成功", file.SourcePath, destFile)
		}
	}

	if res != nil && !res.Skipped && (res.Changed || metaCopied) {
		if !res.Changed && metaCopied && res.SyncFile != nil {
			if _, rerr := collector.RecordSyncFile(res.SyncFile); rerr != nil && helpers.AppLogger != nil {
				helpers.AppLogger.Warnf("解析媒体库刷新目标失败：%v", rerr)
			}
		}
		if ferr := collector.Flush(ctx); ferr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if helpers.AppLogger != nil {
				helpers.AppLogger.Warnf("提交媒体库刷新任务失败：%v", ferr)
			}
		}
	}
	return ctx.Err()
}

func resolveScrapeStrmTargets(syncPath *models.SyncPath, video *syncstrm.SyncFileCache, files []uploadFile) (syncstrm.SyncFileCache, string, []string, error) {
	file := *video
	file.SourceType = syncPath.SourceType
	file.LocalFilePath = ""
	if syncPath.SourceType != models.SourceTypeLocal {
		file.Path = filepath.ToSlash(file.Path)
	}
	if syncPath.SourceType == models.SourceTypeLocal || syncPath.SourceType == models.SourceTypeOpenList {
		file.ParentId = file.Path
	} else if file.ParentId == "" {
		file.ParentId = file.Path
	}

	if syncPath.RemotePath != "" {
		if file.GetPath() != "" && !syncstrm.RemotePathWithinForSource(syncPath.SourceType, file.GetPath(), syncPath.RemotePath) {
			return syncstrm.SyncFileCache{}, "", nil, fmt.Errorf("远端视频目录 %s 不在同步远端根目录 %s 下", file.GetPath(), syncPath.RemotePath)
		}
		remoteVideoPath := file.GetFullRemotePath()
		if !syncstrm.RemotePathWithinForSource(syncPath.SourceType, remoteVideoPath, syncPath.RemotePath) {
			return syncstrm.SyncFileCache{}, "", nil, fmt.Errorf("远端视频文件 %s 不在同步远端根目录 %s 下", remoteVideoPath, syncPath.RemotePath)
		}
	}

	resolver := syncstrm.NewStrmPathResolver(syncPath.SourceType, syncPath.RemotePath, syncPath.LocalPath, syncPath.RootPathParts)
	localBaseDir := resolver.LocalBaseDir()
	videoLocalPath := resolver.ResolveFileLocalPath(&file)
	if videoLocalPath == "" {
		return syncstrm.SyncFileCache{}, "", nil, fmt.Errorf("无法计算 STRM 本地输出路径：%s", file.GetFullRemotePath())
	}
	if err := syncstrm.EnsureLocalPathWithinRoot(localBaseDir, videoLocalPath); err != nil {
		return syncstrm.SyncFileCache{}, "", nil, err
	}

	metaLocalPaths := make([]string, len(files))
	for i, meta := range files {
		destDir := meta.DestPath
		if syncPath.SourceType != models.SourceTypeLocal {
			destDir = filepath.ToSlash(destDir)
		}
		if syncPath.RemotePath != "" {
			if destDir != "" && !syncstrm.RemotePathWithinForSource(syncPath.SourceType, destDir, syncPath.RemotePath) {
				return syncstrm.SyncFileCache{}, "", nil, fmt.Errorf("远端元数据目录 %s 不在同步远端根目录 %s 下", destDir, syncPath.RemotePath)
			}
			joinedMeta := syncstrm.JoinRemotePath(syncPath.SourceType, destDir, meta.FileName)
			if !syncstrm.RemotePathWithinForSource(syncPath.SourceType, joinedMeta, syncPath.RemotePath) {
				return syncstrm.SyncFileCache{}, "", nil, fmt.Errorf("远端元数据文件 %s 不在同步远端根目录 %s 下", joinedMeta, syncPath.RemotePath)
			}
		}
		destFile, _ := resolver.ResolveSubtitleOrMetaPath(destDir, meta.FileName, nil, "")
		if destFile == "" {
			return syncstrm.SyncFileCache{}, "", nil, fmt.Errorf("无法计算元数据本地输出路径：%s", filepath.Join(meta.DestPath, meta.FileName))
		}
		if err := syncstrm.EnsureLocalPathWithinRoot(localBaseDir, destFile); err != nil {
			return syncstrm.SyncFileCache{}, "", nil, err
		}
		metaLocalPaths[i] = destFile
	}
	return file, videoLocalPath, metaLocalPaths, nil
}

func loadScrapeStrmDefaults() models.SettingStrm {
	if snap := configruntime.Current(); snap.Generation > 0 {
		defaults := snap.StrmDefaults
		return models.SettingStrm{
			StrmBaseUrl:         defaults.StrmBaseURL,
			MinVideoSizeBytes:   defaults.MinVideoSizeBytes,
			DownloadMeta:        defaults.DownloadMeta,
			UploadMeta:          defaults.UploadMeta,
			AddPath:             defaults.AddPath,
			DeleteDir:           defaults.DeleteDir,
			CheckMetaMtime:      defaults.CheckMetaMtime,
			VideoExtArr:         slices.Clone(defaults.VideoExts),
			MetaExtArr:          slices.Clone(defaults.MetaExts),
			ExcludeNameArr:      slices.Clone(defaults.ExcludeNames),
			ExcludeNameRegexArr: slices.Clone(defaults.ExcludeNameRegex),
		}
	}
	configsettings.LoadSettings()
	defaults, _ := configsettings.StrmSnapshot()
	return defaults
}

func scrapeStrmConfigForSyncPath(syncPath *models.SyncPath, fileSize int64) *syncstrm.SyncStrmConfig {
	defaults := loadScrapeStrmDefaults()
	setting := syncPath.StrmSetting()
	if setting.DownloadMeta == -1 {
		setting.DownloadMeta = defaults.DownloadMeta
	}
	if setting.MinVideoSizeBytes < 0 {
		setting.MinVideoSizeBytes = defaults.MinVideoSizeBytes
	}
	if setting.UploadMeta == -1 {
		setting.UploadMeta = defaults.UploadMeta
	}
	if setting.AddPath == -1 {
		setting.AddPath = defaults.AddPath
	}
	if setting.DeleteDir == -1 {
		setting.DeleteDir = defaults.DeleteDir
	}
	if setting.CheckMetaMtime == -1 {
		setting.CheckMetaMtime = defaults.CheckMetaMtime
	}
	if len(setting.VideoExtArr) == 0 {
		setting.VideoExtArr = defaults.VideoExtArr
	}
	if len(setting.MetaExtArr) == 0 {
		setting.MetaExtArr = defaults.MetaExtArr
	}
	if len(setting.ExcludeNameArr) == 0 {
		setting.ExcludeNameArr = defaults.ExcludeNameArr
	}
	if len(setting.ExcludeNameRegexArr) == 0 {
		setting.ExcludeNameRegexArr = defaults.ExcludeNameRegexArr
	}
	if setting.StrmBaseUrl == "" {
		setting.StrmBaseUrl = defaults.StrmBaseUrl
	}
	cfg := syncstrm.SyncStrmConfig{
		EnableDownloadMeta:    int64(setting.DownloadMeta),
		MinVideoSizeBytes:     setting.MinVideoSizeBytes,
		VideoExt:              slices.Clone(setting.VideoExtArr),
		MetaExt:               slices.Clone(setting.MetaExtArr),
		ExcludeNames:          slices.Clone(setting.ExcludeNameArr),
		ExcludeNameRegexes:    slices.Clone(setting.ExcludeNameRegexArr),
		NetNotFoundFileAction: models.SyncTreeItemMetaAction(setting.UploadMeta),
		StrmUrlNeedPath:       setting.AddPath,
		DelEmptyLocalDir:      setting.DeleteDir == 1,
		CheckMetaMtime:        setting.CheckMetaMtime,
		StrmBaseUrl:           setting.StrmBaseUrl,
	}
	if syncPath.SourceType == models.SourceTypeOpenList {
		cfg.StrmBaseUrl = syncPath.StrmBaseUrl
	}
	// 刮削记录不持久化视频字节大小（扫描阶段已按 ScrapePath 最小体积过滤）；
	// FileSize 未知（<=0）时不做最小体积拦截，避免误跳过已完成整理的刮削视频。
	if fileSize <= 0 {
		cfg.MinVideoSizeBytes = 0
	}
	return &cfg
}

func checkScrapeOutputPath(target, protected string) error {
	resolved, err := syncscope.ResolveLocalPath(target)
	if err != nil {
		return err
	}
	if resolved != protected {
		return fmt.Errorf("刮削输出位置在等待后已变更：%s", target)
	}
	return nil
}

// strmOutputScopes 共享关联配置，分别保护视频新旧位置及元数据输出。
func (s *ScrapeBase) strmOutputScopes(ctx context.Context, candidate *models.SyncPath, video *syncstrm.SyncFileCache, videoLocalPath string, files []uploadFile, metaLocalPaths []string) ([]syncscope.Scope, error) {
	scopes := []syncscope.Scope{{SyncPathID: candidate.ID, SharedConfig: true}, {
		SourceType: string(candidate.SourceType), AccountID: candidate.AccountId,
		RemotePath: syncstrm.JoinRemotePath(candidate.SourceType, video.GetPath(), video.FileName), LocalPath: videoLocalPath,
	}}
	for i, file := range files {
		destDir := file.DestPath
		if candidate.SourceType != models.SourceTypeLocal {
			destDir = filepath.ToSlash(destDir)
		}
		scopes = append(scopes, syncscope.Scope{
			SourceType: string(candidate.SourceType), AccountID: candidate.AccountId,
			RemotePath: syncstrm.JoinRemotePath(candidate.SourceType, destDir, file.FileName),
			LocalPath:  metaLocalPaths[i],
		})
	}
	fileIDs := make([]string, 0, 2)
	if video.FileId != "" {
		fileIDs = append(fileIDs, video.FileId)
	}
	if resolvedID := video.GetFileId(); resolvedID != "" && !slices.Contains(fileIDs, resolvedID) {
		fileIDs = append(fileIDs, resolvedID)
	}
	if len(fileIDs) > 0 || video.PickCode != "" {
		query := db.Db.WithContext(ctx).Where("sync_path_id = ?", candidate.ID)
		var conds []string
		var args []any
		if len(fileIDs) == 1 {
			conds = append(conds, "file_id = ?")
			args = append(args, fileIDs[0])
		} else if len(fileIDs) > 1 {
			conds = append(conds, "file_id IN ?")
			args = append(args, fileIDs)
		}
		if video.PickCode != "" {
			switch candidate.SourceType {
			case models.SourceType115:
				conds = append(conds, "v115_pick_code = ?")
				args = append(args, video.PickCode)
			case models.SourceTypeBaiduPan:
				conds = append(conds, "remote_object_id = ?")
				args = append(args, video.PickCode)
			case models.SourceTypeOpenList:
				conds = append(conds, "file_id = ?", "remote_object_id = ?")
				args = append(args, video.PickCode, video.PickCode)
			default:
				conds = append(conds, "file_id = ?")
				args = append(args, video.PickCode)
			}
		}
		query = query.Where(strings.Join(conds, " OR "), args...)
		var old []models.SyncFile
		if err := query.Order("id").Find(&old).Error; err != nil {
			return nil, err
		}
		for _, file := range old {
			if file.LocalFilePath == "" || file.RemoteDirPath == "" || file.SourceType == "" {
				scopes = append(scopes, syncscope.Scope{Global: true})
				continue
			}
			scopes = append(scopes, syncscope.Scope{SourceType: string(file.SourceType), AccountID: file.AccountId,
				RemotePath: syncstrm.JoinRemotePath(file.SourceType, file.RemoteDirPath, file.FileName), LocalPath: file.LocalFilePath})
		}
	}
	for i := range scopes {
		if scopes[i].LocalPath == "" {
			continue
		}
		resolved, err := syncscope.ResolveLocalPath(scopes[i].LocalPath)
		if err != nil {
			return nil, err
		}
		scopes[i].LocalPath = resolved
	}
	return scopes, nil
}

func (m *movieScrapeImpl) UploadMovieScrapeFile(mediaFile *models.ScrapeMediaFile) error {
	if mediaFile.NewPathId == "" {
		helpers.AppLogger.Errorf("父文件夹不存在，无法上传文件元数据 %s", mediaFile.NewPathName)
		return fmt.Errorf("父文件夹不存在")
	}
	releaseTmpDir := models.AcquireMovieTmpDir(mediaFile.GetTmpFullMoviePath())
	defer releaseTmpDir()
	helpers.AppLogger.Debugf("开始上传文件元数据 %s", mediaFile.NewPathName)
	// 整理要上传的文件
	files := m.GetMovieUploadFiles(mediaFile)
	// 将文件同步到 STRM 同步目录内
	if err := m.SyncFilesToSTRMPath(mediaFile, files); err != nil {
		return err
	}
	// 如果是本地文件直接移动到目标位置
	ok, err := m.MoveLocalTempFileToDest(mediaFile, files)
	if err == nil {
		return nil
	}
	if !ok {
		// 标记为失败
		return err
	}
	for _, file := range files {
		err := models.AddUploadTaskFromMediaFile(mediaFile, m.scrapePath, file.FileName, file.SourcePath, joinRollbackPath(mediaFile.SourceType, file.DestPath, file.FileName), file.DestPathId, false)
		if err != nil {
			helpers.AppLogger.Errorf("添加上传任务 %s 失败，失败原因：%v", file.FileName, err)
		}
	}
	return nil
}

// 收集要上传的文件
// 视频文件对应的 NFO，图片
// {PathId: string, FileName: string}
func (m *movieScrapeImpl) GetMovieUploadFiles(mediaFile *models.ScrapeMediaFile) []uploadFile {
	destPath := mediaFile.GetDestFullMoviePath()
	destPathId := mediaFile.NewPathId
	movieSourcePath := mediaFile.GetTmpFullMoviePath()
	// 将 movieSourcePath 目录下所有文件全部上传
	files, err := os.ReadDir(movieSourcePath)
	if err != nil {
		helpers.AppLogger.Errorf("读取目录 %s 失败：%v", movieSourcePath, err)
		return nil
	}
	fileList := make([]uploadFile, 0)
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		fileList = append(fileList, uploadFile{
			ID:         fmt.Sprintf("%d", mediaFile.ID),
			FileName:   file.Name(),
			SourcePath: filepath.ToSlash(filepath.Join(movieSourcePath, file.Name())),
			DestPath:   destPath,
			DestPathId: destPathId,
		})
	}
	// nfoName := m.GetMovieRealName(mediaFile, "", "nfo")
	// nfoPath := filepath.Join(movieSourcePath, nfoName)
	// if helpers.PathExists(nfoPath) {
	// 	file := uploadFile{
	// 		ID:         fmt.Sprintf("%d", mediaFile.ID),
	// 		FileName:   nfoName,
	// 		SourcePath: nfoPath,
	// 		DestPath:   destPath,
	// 		DestPathId: destPathId,
	// 	}

	// 	fileList = append(fileList, file)
	// }
	// imageList := []string{"poster.jpg", "clearlogo.jpg", "clearart.jpg", "square.jpg", "logo.jpg", "fanart.jpg", "backdrop.jpg", "background.jpg", "4kbackground.jpg", "thumb.jpg", "banner.jpg", "disc.jpg"}
	// for _, im := range imageList {
	// 	name := m.GetMovieRealName(mediaFile, im, "image")
	// 	sPath := filepath.Join(movieSourcePath, name)
	// 	if helpers.PathExists(sPath) {
	// 		file := uploadFile{
	// 			ID:         fmt.Sprintf("%d", mediaFile.ID),
	// 			FileName:   name,
	// 			SourcePath: sPath,
	// 			DestPath:   destPath,
	// 			DestPathId: destPathId,
	// 		}
	// 		fileList = append(fileList, file)
	// 	}
	// }
	return fileList
}

// 创建父文件夹，电影是电影目录
func (m *movieScrapeImpl) MakeParentPath(mediaFile *models.ScrapeMediaFile, categoryMap map[uint]string) error {
	if mediaFile.ScrapeType == models.ScrapeTypeOnly {
		mediaFile.NewPathId = mediaFile.PathId
		mediaFile.Save()
		helpers.AppLogger.Debugf("仅刮削模式下，使用旧目录存放元数据：%s，目录 ID：%s", mediaFile.Path, mediaFile.PathId)
		return nil
	}
	parentPath, parentId := resolveDestParentPathAndID(mediaFile, categoryMap)
	destFullPath := mediaFile.GetDestFullMoviePath()
	// 创建目录前的最终防线：目标路径必须仍在目标根目录内
	if err := helpers.EnsureWithinDir(mediaFile.DestPath, destFullPath); err != nil {
		helpers.AppLogger.Errorf("影视剧目标路径不在目标目录内，停止整理：%v", err)
		return err
	}
	helpers.AppLogger.Debugf("影视剧文件夹，目标路径：%s，父目录：%s，父目录 ID：%s", destFullPath, parentPath, parentId)
	newPathId, err := m.renameImpl.CheckAndMkDir(destFullPath, parentPath, parentId)
	if err != nil {
		helpers.AppLogger.Errorf("创建父文件夹失败：错误类型=%T", err)
		return err
	}
	mediaFile.NewPathId = newPathId
	if mediaFile.Media != nil {
		mediaFile.Media.PathId = newPathId
		mediaFile.Media.Save()
	}
	mediaFile.Save()
	return nil
}

// 检查是否完成，不用管上传（上传负责删除自己产生的临时文件）
// 发送通知
// 删除来源路径
func (m *movieScrapeImpl) FinishMovie(mediaFile *models.ScrapeMediaFile) {
	mediaFile.StatusFinish()
	if mediaFile.SourceType == models.SourceTypeLocal {
		mediaFile.RemoveTmpFiles(nil)
	}
	// 发送通知
	if mediaFile.Media != nil {
		notif := &models.Notification{
			Type:         models.ScrapeFinished,
			Title:        fmt.Sprintf("✅ %s 刮削整理完成", mediaFile.Name),
			Content:      fmt.Sprintf("📊 类型：电影，类别：%s，分辨率：%s\n⏰ 时间：%s", mediaFile.CategoryName, mediaFile.Resolution, time.Now().Format("2006-01-02 15:04:05")),
			Image:        mediaFile.Media.PosterPath,
			Timestamp:    time.Now(),
			Priority:     models.NormalPriority,
			ScrapeResult: &notification.ScrapeResult{Name: mediaFile.Name, Year: mediaFile.Media.Year, MediaType: "movie", Category: mediaFile.CategoryName, Resolution: mediaFile.Resolution},
		}
		if notificationmanager.GlobalEnhancedNotificationManager != nil {
			if !notificationmanager.GlobalEnhancedNotificationManager.EnqueueNotification(notif) && helpers.AppLogger != nil {
				helpers.AppLogger.Warnf("电影刮削完成通知入队失败（队列已满或已停止），已丢弃：%s", mediaFile.Name)
			}
		}
	}
	if mediaFile.ScrapeType == models.ScrapeTypeOnly || mediaFile.RenameType != models.RenameTypeMove || mediaFile.IsReScrape {
		// 如果仅刮削，跳过
		// 如果不是移动模式，跳过
		// 如果是重新刮削（回退后），跳过删除源路径
		// 如果不强制删除来源目录，跳过
		// 如果视频在来源根目录，跳过
		helpers.AppLogger.Debugf("视频 %s 不符合删除来源目录的条件，跳过删除来源目录：%s", mediaFile.Name, mediaFile.Path)
		return
	}
	err := m.renameImpl.RemoveMediaSourcePath(mediaFile, m.scrapePath)
	if err != nil {
		helpers.AppLogger.Errorf("删除来源路径 %s 失败：错误类型=%T", mediaFile.PathId, err)
	}
}

func (m *movieScrapeImpl) CreateMediaFromNfo(mediaFile *models.ScrapeMediaFile) error {
	if mediaFile.NfoFileId == "" {
		return fmt.Errorf("其他类型必须有 NFO 文件")
	}
	// 读取 NFO 文件内容
	nfoContent, err := m.renameImpl.ReadFileContent(mediaFile.NfoPickCode)
	if err != nil {
		return err
	}
	// 解析 NFO 文件，媒体类型为其他时 NFO 是唯一信息来源，按根节点分派解析
	movie, err := mediautil.ReadNfoAsMovie(nfoContent)
	if err != nil {
		helpers.AppLogger.Errorf("解析 NFO 文件 %s 路径 %s 失败：%v", mediaFile.NfoPath, mediaFile.Path, err)
		return err
	}
	// NFO 里没有任何可用标题时退回视频文件名，避免用空名称创建或命中其他媒体记录
	if movie.MediaTitle() == "" {
		movie.Title = strings.TrimSuffix(filepath.Base(mediaFile.VideoFilename), filepath.Ext(mediaFile.VideoFilename))
		helpers.AppLogger.Warnf("NFO 文件 %s 中没有可用标题，使用视频文件名作为名称：%s", mediaFile.NfoFileName, movie.Title)
	}
	nfoTitle, nfoYear, nfoNum := movie.MediaTitle(), movie.MediaYear(), movie.MediaNum()
	helpers.AppLogger.Debugf("已从 NFO 文件中读取到媒体信息，名称：%s，年份：%d，番号：%s，TMDB ID：%d", nfoTitle, nfoYear, nfoNum, movie.TmdbId)
	var media *models.Media
	existsMedia, _ := models.GetMediaByName(models.MediaTypeMovie, nfoTitle, nfoYear)
	if existsMedia != nil {
		media = existsMedia
		// 已存在的刮削信息可能来自旧版本或 TMDB 刮削，缺少番号和演员时用 NFO 内容补全
		needSave := false
		if media.Num == "" && nfoNum != "" {
			media.Num = nfoNum
			needSave = true
		}
		if len(media.Actors) == 0 && len(movie.Actor) > 0 {
			media.Actors = movie.Actor
			needSave = true
		}
		if needSave {
			if saveErr := media.Save(); saveErr != nil {
				helpers.AppLogger.Warnf("使用 NFO 内容补全刮削信息 %d 失败：%v", media.ID, saveErr)
			}
		}
	} else {
		media, _ = models.MakeMovieMediaFromNfo(movie)
		err := media.Save()
		if err != nil {
			return err
		}
		helpers.AppLogger.Debugf("使用 NFO 文件中的内容创建刮削信息，ID：%d，名称：%s，年份：%d，番号：%s，TMDB ID：%d", media.ID, media.Name, media.Year, media.Num, media.TmdbId)
	}
	mediaFile.MediaId = media.ID
	mediaFile.Media = media
	mediaFile.Name = media.Name
	mediaFile.Year = media.Year
	mediaFile.TmdbId = media.TmdbId
	helpers.AppLogger.Debugf("使用 NFO 中的信息补全刮削视频文件信息，名称：%s，年份：%d，番号：%s，TMDB ID：%d", media.Name, media.Year, media.Num, media.TmdbId)
	fileErr := mediaFile.Save()
	if fileErr != nil {
		return fileErr
	}
	return nil
}

func (sm *movieScrapeImpl) GenerateMovieNfo(mediaFile *models.ScrapeMediaFile, localTempPath string, nfoName string, excludeNoImageActor bool) error {
	// 生成 NFO 文件
	nfoPath := filepath.Join(localTempPath, nfoName)
	rates := []mediautil.Rating{
		{
			Name:  "tmdb",
			Max:   10,
			Value: mediaFile.Media.VoteAverage,
			Votes: mediaFile.Media.VoteCount,
		},
	}
	// 解析 TMDB genre
	genres := make([]string, 0)
	for _, genre := range mediaFile.Media.Genres {
		genres = append(genres, genre.Name)
	}
	// 解析视频流
	videoStreams := make([]mediautil.StreamVideo, 0)
	if mediaFile.VideoCodec != nil {
		videoStreams = append(videoStreams, mediautil.StreamVideo{
			Codec:             mediaFile.VideoCodec.Codec,
			Micodec:           mediaFile.VideoCodec.Micodec,
			Bitrate:           mediaFile.VideoCodec.Bitrate,
			Aspect:            mediaFile.VideoCodec.Aspect,
			AspectRatio:       fmt.Sprintf("%.3f", mediaFile.VideoCodec.AspectRatio),
			Width:             mediaFile.VideoCodec.Width,
			Height:            mediaFile.VideoCodec.Height,
			DurationInSeconds: mediaFile.VideoCodec.DurationInSeconds,
			Duration:          mediaFile.VideoCodec.DurationInMinutes,
			FrameRate:         mediaFile.VideoCodec.Framerate,
		})
	}
	// 解析音频流
	audioStreams := make([]mediautil.StreamAudio, 0)
	if len(mediaFile.AudioCodec) > 0 {
		for _, au := range mediaFile.AudioCodec {
			audioStreams = append(audioStreams, mediautil.StreamAudio{
				Codec:        au.Codec,
				Micodec:      au.Micodec,
				Bitrate:      au.Bitrate,
				SamplingRate: au.SamplingRate,
				Channels:     au.Channels,
				Language:     au.Language,
			})
		}
	}
	subtitleStreams := make([]mediautil.StreamSubtitle, 0)
	if len(mediaFile.SubtitleCodec) > 0 {
		// 解析字幕流
		for _, sub := range mediaFile.SubtitleCodec {
			subtitleStreams = append(subtitleStreams, mediautil.StreamSubtitle{
				Language: sub.Language,
				Codec:    sub.Codec,
				Micodec:  sub.Micodec,
			})
		}
	}
	// 取第一张 poster
	// 取第一张 backdrop
	poster := mediaFile.Media.PosterPath
	backdrop := mediaFile.Media.BackdropPath
	thumbs := make([]mediautil.Thumb, 0)
	thumbs = append(thumbs, mediautil.Thumb{
		Aspect: "poster",
		Link:   poster,
	})
	thumbs = append(thumbs, mediautil.Thumb{
		Aspect: "backdrop",
		Link:   backdrop,
	})
	// 包含中文的情况
	has, result := helpers.ChineseToPinyin(mediaFile.Media.Name)
	originalTitle := mediaFile.Media.OriginalName
	SortTitle := mediaFile.Media.Name
	if has {
		originalTitle = fmt.Sprintf("%s #(%s)", mediaFile.Media.Name, result)
		SortTitle = fmt.Sprintf("%s #(%s)", result, mediaFile.Media.Name)
	}
	m := &mediautil.Movie{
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
		Runtime:    mediaFile.Media.RuntimeMinutes,
		Id:         mediaFile.Media.ImdbId,
		TmdbId:     mediaFile.Media.TmdbId,
		ImdbId:     mediaFile.Media.ImdbId,
		Uniqueid: []mediautil.UniqueId{
			{
				Id:      mediaFile.Media.ImdbId,
				Type:    "imdb",
				Default: true,
			},
			{
				Id:      fmt.Sprintf("%d", mediaFile.Media.TmdbId),
				Type:    "tmdb",
				Default: false,
			},
		},
		Genre:     genres,
		Director:  mediaFile.Media.Director,
		Premiered: mediaFile.Media.ReleaseDate,
		Year:      mediaFile.Media.Year,
		DateAdded: time.Now().Format("2006-01-02 15:04:05"),
		FileInfo: struct {
			StreamDetails struct {
				Video    []mediautil.StreamVideo    `xml:"video,omitempty"`
				Audio    []mediautil.StreamAudio    `xml:"audio,omitempty"`
				Subtitle []mediautil.StreamSubtitle `xml:"subtitle,omitempty"`
			} `xml:"streamdetails,omitempty"`
		}{
			StreamDetails: struct {
				Video    []mediautil.StreamVideo    `xml:"video,omitempty"`
				Audio    []mediautil.StreamAudio    `xml:"audio,omitempty"`
				Subtitle []mediautil.StreamSubtitle `xml:"subtitle,omitempty"`
			}{
				Video:    videoStreams,
				Audio:    audioStreams,
				Subtitle: subtitleStreams,
			},
		},
		Thumb: thumbs,
		Fanart: &mediautil.Fanart{
			Thumb: []mediautil.Thumb{
				{
					Aspect: "fanart",
					Link:   backdrop,
				},
			},
		},
	}
	if excludeNoImageActor {
		m.Actor = make([]mediautil.Actor, 0)
		for _, actor := range mediaFile.Media.Actors {
			if actor.Thumb != "" {
				m.Actor = append(m.Actor, actor)
			}
		}
	} else {
		m.Actor = mediaFile.Media.Actors
	}
	err := mediautil.WriteMovieNfo(m, nfoPath)
	if err != nil {
		helpers.AppLogger.Errorf("生成电影 NFO 文件失败，文件路径：%s，错误：%v", nfoPath, err)
		return err
	}
	helpers.AppLogger.Debugf("生成电影 NFO 文件成功，文件路径：%s", nfoPath)
	return nil
}

func (m *movieScrapeImpl) MakeMediaFromTMDB(mediaFile *models.ScrapeMediaFile, tmdbInfo *models.TmdbInfo) {
	if mediaFile.MediaId == 0 {
		mediaFile.Media = &models.Media{
			ScrapePathId: mediaFile.ScrapePathId,
			MediaType:    mediaFile.MediaType,
			Name:         mediaFile.Name,
			Year:         mediaFile.Year,
			TmdbId:       mediaFile.TmdbId,
			Status:       models.MediaStatusUnScraped,
		}
		helpers.AppLogger.Debugf("创建新的 Media 对象：%s，TMDB ID：%d，类型：%s", mediaFile.Media.Name, mediaFile.Media.TmdbId, mediaFile.Media.MediaType)
	} else {
		mediaFile.QueryRelation()
	}
	mediaFile.Media.FillInfoByTmdbInfo(tmdbInfo, m.settings.GetTmdbImageUrl())
	mediaFile.Media.Save()
	mediaFile.MediaId = mediaFile.Media.ID
	mediaFile.Name = mediaFile.Media.Name
	mediaFile.Year = mediaFile.Media.Year
	mediaFile.Save()
}

// 仅刮削的重新刮削逻辑：将对应刮削记录修改为待刮削
// 刮削和整理的重新刮削逻辑：
//   - 移动：将文件移动回源目录，如果源目录已删除，则新建同名目录并修改 path、pathId 等
//   - 复制：检查源目录和源视频文件是否依然存在，如果存在则删除目标目录；如果不存在，则将目标文件移动回源目录（源目录不存在则新建），并修改 videoFileId、videoFilename、videoPickCode、pathId、pathname 等值
//   - 软链接、硬链接：同复制
//
// 其他类型不支持重新刮削
func (m *movieScrapeImpl) Rollback(mediaFile *models.ScrapeMediaFile) error {
	if mediaFile.MediaType == models.MediaTypeOther {
		return nil
	}
	mediaFile.DecodeJson()
	mediaFile.QueryRelation()
	videoExt := mediaFile.VideoExt
	if videoExt == "" {
		videoExt = filepath.Ext(mediaFile.VideoFilename)
	}
	oldVideoBaseName := strings.TrimSuffix(scrapePathBase(mediaFile.SourceType, mediaFile.VideoFilename), videoExt)
	newBaseName := helpers.SanitizePathSegments(fmt.Sprintf("%s (%d) {tmdbid-%d}", mediaFile.Name, mediaFile.Year, mediaFile.TmdbId))
	if mediaFile.ScrapeType == models.ScrapeTypeOnly {
		files := make([]models.WillDeleteFile, 0)
		// 删除所有上传的元数据
		destPath := mediaFile.GetDestFullMoviePath()
		nfoName := m.GetMovieRealName(mediaFile, "", "nfo")
		files = append(files, models.WillDeleteFile{FullFilePath: joinRollbackPath(mediaFile.SourceType, destPath, nfoName)})
		imageList := []string{"poster.jpg", "clearlogo.jpg", "clearart.jpg", "square.jpg", "logo.jpg", "fanart.jpg", "backdrop.jpg", "background.jpg", "4kbackground.jpg", "thumb.jpg", "banner.jpg", "disc.jpg"}
		for _, im := range imageList {
			imageName := m.GetMovieRealName(mediaFile, im, "image")
			files = append(files, models.WillDeleteFile{FullFilePath: joinRollbackPath(mediaFile.SourceType, destPath, imageName)})
		}
		// 删除这些文件
		err := m.renameImpl.CheckAndDeleteFiles(mediaFile, files)
		if err != nil {
			helpers.AppLogger.Errorf("删除已上传的元数据文件失败：错误类型=%T", err)
			return err
		}
		helpers.AppLogger.Debugf("删除已上传的元数据文件成功：%v", files)
		if mediaFile.Media != nil {
			// 字幕改名
			if mediaFile.Media.SubtitleFiles != nil {
				for _, sub := range mediaFile.Media.SubtitleFiles {
					if sub == nil {
						continue
					}
					targetSubName := rollbackSubtitleTargetName(sub.FileName, oldVideoBaseName, mediaFile.NewVideoBaseName, newBaseName)
					if err := rollbackRenameIfNeeded(m.renameImpl, mediaFile.SourceType, sub.FileId, sub.FileName, targetSubName); err != nil {
						helpers.AppLogger.Errorf("回滚重命名字幕文件 %s 失败：错误类型=%T", sub.FileId, err)
						return err
					}
				}
			}
			// 视频文件改名
			if err := rollbackRenameIfNeeded(m.renameImpl, mediaFile.SourceType, mediaFile.Media.VideoFileId, mediaFile.Media.VideoFileName, newBaseName+videoExt); err != nil {
				helpers.AppLogger.Errorf("回滚重命名视频文件 %s 失败：错误类型=%T", mediaFile.Media.VideoFileId, err)
				return err
			}
		}
		// 文件夹改名
		if isRollbackProtectedDirForSource(
			mediaFile.SourceType,
			mediaFile.Path,
			mediaFile.PathId,
			rollbackProtectedDir{path: mediaFile.SourcePath, id: mediaFile.SourcePathId},
			rollbackProtectedDir{path: mediaFile.DestPath, id: mediaFile.DestPathId},
		) {
			helpers.AppLogger.Warnf("跳过重命名受保护目录：path=%s，pathId=%s", mediaFile.Path, mediaFile.PathId)
		} else if err := rollbackRenameIfNeeded(m.renameImpl, mediaFile.SourceType, mediaFile.PathId, scrapePathBase(mediaFile.SourceType, mediaFile.Path), newBaseName); err != nil {
			helpers.AppLogger.Errorf("回滚重命名文件夹 %s 失败：错误类型=%T", mediaFile.PathId, err)
			return err
		}
	}
	// 如果是移动则使用现在的处理方式
	if mediaFile.ScrapeType == models.ScrapeTypeScrapeAndRename || mediaFile.ScrapeType == models.ScrapeTypeOnlyRename {
		// 检查目录是否存在，如果存在则改名字，如果不存在则创建（云盘来源统一使用 POSIX 规范化，避免 Windows 反斜杠绕过保护判断）
		normSourcePath := normalizeScrapePath(mediaFile.SourceType, mediaFile.SourcePath)
		normMediaPath := normalizeScrapePath(mediaFile.SourceType, mediaFile.Path)
		parentPath := scrapePathDir(mediaFile.SourceType, normMediaPath)
		var newPath string
		var pathId string
		var existsPathId string = ""
		if normMediaPath == "" || normMediaPath == normSourcePath {
			parentPath = normSourcePath
			newPath = normSourcePath
		} else {
			newPath = joinScrapePath(mediaFile.SourceType, parentPath, newBaseName)
		}
		if mediaFile.RenameType != models.RenameTypeMove && parentPath != normSourcePath {
			// 先检查旧文件夹是否存在
			var eerr error
			existsPathId, eerr = m.renameImpl.ExistsAndRename(mediaFile.PathId, newBaseName)
			if eerr != nil {
				helpers.AppLogger.Errorf("重命名旧文件夹 %s 失败：错误类型=%T", mediaFile.PathId, eerr)
				return eerr
			}
		}
		if existsPathId == "" {
			if parentPath != normSourcePath {
				var err error
				pathId, err = m.renameImpl.CheckAndMkDir(newPath, normSourcePath, mediaFile.SourcePathId)
				if err != nil {
					helpers.AppLogger.Errorf("创建父文件夹 %s 失败：错误类型=%T", newPath, err)
					return err
				}
			} else {
				pathId = mediaFile.SourcePathId
				newPath = normSourcePath
			}
		} else {
			pathId = existsPathId
		}

		destMovieDir := ""
		destMovieDirID := ""
		if mediaFile.Media != nil {
			destMovieDir = mediaFile.Media.Path
			destMovieDirID = mediaFile.Media.PathId
			if destMovieDir == "" && isRollbackPathLike(destMovieDirID) {
				destMovieDir = destMovieDirID
			}
		}
		ownDestFiles := make([]models.WillDeleteFile, 0)

		// 将文件移动回 pathId
		// 先移动字幕文件
		if mediaFile.Media != nil && len(mediaFile.Media.SubtitleFiles) == 0 && mediaFile.Media.SubtitleFileJson != "" {
			if subs, subErr := helpers.StringJson[[]*models.MediaMetaFiles](mediaFile.Media.SubtitleFileJson); subErr == nil {
				mediaFile.Media.SubtitleFiles = subs
			}
		}
		if mediaFile.Media != nil && len(mediaFile.Media.SubtitleFiles) > 0 {
			for idx, sub := range mediaFile.Media.SubtitleFiles {
				if sub == nil {
					continue
				}
				subFileName := scrapePathBase(mediaFile.SourceType, sub.FileName)
				if sub.FileName == "" {
					subFileName = scrapePathBase(mediaFile.SourceType, sub.FileId)
				}
				exists := false
				if mediaFile.RenameType != models.RenameTypeMove {
					origSubID := resolveRollbackOrigSubtitleID(mediaFile.SourceType, pathId, mediaFile.SubtitleFiles, idx, sub)
					if origSubID != "" {
						origSubName := subFileName
						if idx >= 0 && idx < len(mediaFile.SubtitleFiles) && mediaFile.SubtitleFiles[idx] != nil && mediaFile.SubtitleFiles[idx].FileName != "" {
							origSubName = mediaFile.SubtitleFiles[idx].FileName
						}
						origTargetSubName := rollbackSubtitleTargetName(origSubName, oldVideoBaseName, mediaFile.NewVideoBaseName, newBaseName)
						// 检查文件是否存在，存在就改名，不存在就移动
						newSubId, err := m.renameImpl.ExistsAndRename(origSubID, origTargetSubName)
						if err != nil {
							helpers.AppLogger.Errorf("回滚重命名原字幕文件 %s 失败：错误类型=%T", origSubID, err)
							return err
						}
						if newSubId != "" {
							exists = true
							destSubPath := resolveRollbackDestFilePath(mediaFile.SourceType, destMovieDir, sub.FileId, subFileName)
							restoredSubPath := joinRollbackPath(mediaFile.SourceType, newPath, origTargetSubName)
							if destSubPath != "" && !isSameRollbackFile(mediaFile.SourceType, destSubPath, sub.FileId, restoredSubPath, origSubID) {
								ownDestFiles = append(ownDestFiles, models.WillDeleteFile{FullFilePath: destSubPath})
							}
						}
					}
				}
				if exists || sub.FileId == "" {
					continue
				}
				targetSubName := rollbackSubtitleTargetName(subFileName, oldVideoBaseName, mediaFile.NewVideoBaseName, newBaseName)
				moveFile := models.MoveNewFileToSourceFile{
					FileId:       sub.FileId,
					FileFullPath: joinRollbackPath(mediaFile.SourceType, newPath, subFileName),
					PathId:       pathId,
				}
				merr := m.renameImpl.MoveFiles(moveFile)
				if merr != nil {
					helpers.AppLogger.Errorf("回滚移动字幕文件 %s 失败：错误类型=%T", sub.FileName, merr)
					return merr
				}
				movedSubID := moveFile.FileId
				if mediaFile.SourceType != models.SourceType115 && pathId != "" {
					movedSubID = joinRollbackPath(mediaFile.SourceType, pathId, scrapePathBase(mediaFile.SourceType, moveFile.FileId))
				}
				// 改名
				if err := rollbackRenameIfNeeded(m.renameImpl, mediaFile.SourceType, movedSubID, subFileName, targetSubName); err != nil {
					helpers.AppLogger.Errorf("回滚重命名字幕文件 %s 失败：错误类型=%T", movedSubID, err)
					return err
				}
			}
		}
		targetVideoName := newBaseName + videoExt
		exists := false
		if mediaFile.RenameType != models.RenameTypeMove {
			videoFileId := mediaFile.VideoFileId
			if mediaFile.SourceType != models.SourceType115 {
				videoFileId = normalizeScrapePath(mediaFile.SourceType, videoFileId)
				if mediaFile.PathId != "" {
					normOldPathID := normalizeScrapePath(mediaFile.SourceType, mediaFile.PathId)
					normNewPathID := normalizeScrapePath(mediaFile.SourceType, pathId)
					if normOldPathID != "" && normNewPathID != "" && strings.HasPrefix(videoFileId, normOldPathID) {
						videoFileId = strings.Replace(videoFileId, normOldPathID, normNewPathID, 1)
					} else if pathId != "" && mediaFile.VideoFilename != "" {
						videoFileId = joinRollbackPath(mediaFile.SourceType, pathId, mediaFile.VideoFilename)
					}
				}
			}
			// 检查文件是否存在，存在就改名，不存在就移动
			newVideoId, err := m.renameImpl.ExistsAndRename(videoFileId, targetVideoName)
			if err != nil {
				helpers.AppLogger.Errorf("回滚重命名原视频文件 %s 失败：错误类型=%T", videoFileId, err)
				return err
			}
			if newVideoId != "" {
				exists = true
				if mediaFile.Media != nil {
					destVideoName := mediaFile.Media.VideoFileName
					if destVideoName == "" && mediaFile.NewVideoBaseName != "" {
						destVideoName = mediaFile.NewVideoBaseName + videoExt
					}
					destVideoPath := resolveRollbackDestFilePath(mediaFile.SourceType, destMovieDir, mediaFile.Media.VideoFileId, destVideoName)
					restoredVideoPath := joinRollbackPath(mediaFile.SourceType, newPath, targetVideoName)
					if destVideoPath != "" && !isSameRollbackFile(mediaFile.SourceType, destVideoPath, mediaFile.Media.VideoFileId, restoredVideoPath, videoFileId) {
						ownDestFiles = append(ownDestFiles, models.WillDeleteFile{FullFilePath: destVideoPath})
					}
				}
			}
		}
		if !exists {
			if mediaFile.Media == nil || mediaFile.Media.VideoFileId == "" {
				return fmt.Errorf("缺少已整理的视频文件标识，无法回滚电影 %s", mediaFile.Name)
			}
			videoFileName := scrapePathBase(mediaFile.SourceType, mediaFile.Media.VideoFileId)
			if mediaFile.SourceType == models.SourceType115 {
				switch {
				case mediaFile.Media.VideoFileName != "":
					videoFileName = scrapePathBase(mediaFile.SourceType, mediaFile.Media.VideoFileName)
				case mediaFile.NewVideoBaseName != "":
					videoFileName = scrapePathBase(mediaFile.SourceType, mediaFile.NewVideoBaseName+videoExt)
				}
			}
			// 再移动视频文件
			moveFile := models.MoveNewFileToSourceFile{
				FileId:       mediaFile.Media.VideoFileId,
				FileFullPath: joinRollbackPath(mediaFile.SourceType, newPath, videoFileName),
				PathId:       pathId,
			}
			merr := m.renameImpl.MoveFiles(moveFile)
			if merr != nil {
				helpers.AppLogger.Errorf("移动视频文件失败：错误类型=%T", merr)
				return merr
			}
			movedVideoID := moveFile.FileId
			if mediaFile.SourceType != models.SourceType115 && pathId != "" {
				movedVideoID = joinRollbackPath(mediaFile.SourceType, pathId, scrapePathBase(mediaFile.SourceType, moveFile.FileId))
			}
			// 改名
			if err := rollbackRenameIfNeeded(m.renameImpl, mediaFile.SourceType, movedVideoID, videoFileName, targetVideoName); err != nil {
				helpers.AppLogger.Errorf("回滚重命名视频文件 %s 失败：错误类型=%T", movedVideoID, err)
				return err
			}
		}

		// 复制/链接模式下先仅删除当前条目自身的目标视频/字幕/独享 NFO，再检查目标目录安全性，避免误删共享目录中的其他版本或影片
		if mediaFile.RenameType != models.RenameTypeMove && mediaFile.ScrapeType != models.ScrapeTypeOnlyRename && mediaFile.NewVideoBaseName != "" && destMovieDir != "" {
			if !isRollbackProtectedDirForSource(
				mediaFile.SourceType,
				destMovieDir,
				destMovieDirID,
				rollbackProtectedDir{path: newPath, id: pathId},
				rollbackProtectedDir{path: mediaFile.Path, id: mediaFile.PathId},
				rollbackProtectedDir{path: mediaFile.SourcePath, id: mediaFile.SourcePathId},
			) {
				nfoName := m.GetMovieRealName(mediaFile, "", "nfo")
				if nfoPath := joinRollbackPath(mediaFile.SourceType, destMovieDir, nfoName); nfoPath != "" {
					ownDestFiles = append(ownDestFiles, models.WillDeleteFile{FullFilePath: nfoPath})
				}
			}
		}
		if len(ownDestFiles) > 0 {
			if err := m.renameImpl.CheckAndDeleteFiles(mediaFile, ownDestFiles); err != nil {
				helpers.AppLogger.Errorf("清理当前电影目标副本文件失败：错误类型=%T", err)
				return err
			}
		}

		// 三层防护后安全删除目标目录
		if mediaFile.Media != nil && (mediaFile.Media.Path != "" || mediaFile.Media.PathId != "") {
			protectedDirs := appendCategoryProtectedDir([]rollbackProtectedDir{
				{path: newPath, id: pathId},
				{path: mediaFile.Path, id: mediaFile.PathId},
				{path: mediaFile.SourcePath, id: mediaFile.SourcePathId},
				{path: mediaFile.DestPath, id: mediaFile.DestPathId},
			}, mediaFile, m.categoryMap())
			if derr := safeDeleteRollbackDir(m.renameImpl, mediaFile, "目标电影目录", mediaFile.Media.Path, mediaFile.Media.PathId, protectedDirs...); derr != nil {
				return derr
			}
		}
	}
	// 删除 media 表的记录
	if mediaFile.MediaId > 0 {
		if err := db.Db.Delete(&models.Media{}, mediaFile.MediaId).Error; err != nil {
			return err
		}
	}
	// 删除 scrape_media_file 表的记录
	if mediaFile.ID > 0 {
		if err := db.Db.Delete(&models.ScrapeMediaFile{}, mediaFile.ID).Error; err != nil {
			return err
		}
	}
	return nil
}
