package scan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	posixpath "path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/mediautil"
	"qmediasync/internal/models"
)

func isScanCloudSourceType(sourceType models.SourceType) bool {
	return sourceType == models.SourceType115 ||
		sourceType == models.SourceTypeBaiduPan ||
		sourceType == models.SourceTypeOpenList
}

func normalizeScanCloudPath(raw string) string {
	if raw == "" {
		return ""
	}
	slashed := strings.ReplaceAll(raw, "\\", "/")
	cleaned := posixpath.Clean(slashed)
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func joinScanCloudPath(dir, name string) string {
	normDir := normalizeScanCloudPath(dir)
	if name == "" {
		return normDir
	}
	cleanName := strings.ReplaceAll(name, "\\", "/")
	if normDir == "" {
		return posixpath.Clean(cleanName)
	}
	joined := posixpath.Join(normDir, cleanName)
	if strings.HasPrefix(normDir, "/") && !strings.HasPrefix(joined, "/") {
		joined = "/" + joined
	}
	return joined
}

func scanCloudRelPath(basePath, targetPath string) string {
	normBase := strings.TrimPrefix(normalizeScanCloudPath(basePath), "/")
	normTarget := strings.TrimPrefix(normalizeScanCloudPath(targetPath), "/")
	if normBase == "" {
		return normTarget
	}
	if normTarget == normBase {
		return "."
	}
	if strings.HasPrefix(normTarget, normBase+"/") {
		return strings.TrimPrefix(normTarget, normBase+"/")
	}
	return normTarget
}

type localFile struct {
	Id       string
	PickCode string
	Name     string
	Size     int64
	Path     string
}
type scanBaseImpl struct {
	ctx          context.Context
	scrapePath   *models.ScrapePath
	BatchNo      string
	pathBuffer   []string     // pathTasks 满了时，先放入这里
	mu           sync.RWMutex // 保护缓冲区的锁
	wg           sync.WaitGroup
	pathTasks    chan string
	scanErrMu    sync.Mutex // 保护分页重试耗尽时的错误收集，不与 pathBuffer 锁混用
	scanErrs     []error
	scanErrCount int
}

const maxRecordedScanErrors = 50

var (
	scanPageMaxRetries   = 3
	scanPageRetryBackoff = 1 * time.Second
)

func (s *scanBaseImpl) resetScanErrors() {
	s.scanErrMu.Lock()
	defer s.scanErrMu.Unlock()
	s.scanErrs = nil
	s.scanErrCount = 0
}

func (s *scanBaseImpl) appendScanError(wrapped error) {
	if wrapped == nil {
		return
	}
	s.scanErrMu.Lock()
	defer s.scanErrMu.Unlock()
	s.scanErrCount++
	if len(s.scanErrs) < maxRecordedScanErrors {
		s.scanErrs = append(s.scanErrs, wrapped)
	}
}

func (s *scanBaseImpl) recordScanError(pathID string, err error) {
	if err == nil {
		return
	}
	wrapped := fmt.Errorf("目录 %s 分页扫描失败（重试 %d 次后仍失败）：%w", pathID, scanPageMaxRetries, err)
	s.appendScanError(wrapped)
}

func (s *scanBaseImpl) recordDirScanError(pathID string, err error) {
	if err == nil {
		return
	}
	wrapped := fmt.Errorf("目录 %s 扫描失败：%w", pathID, err)
	s.appendScanError(wrapped)
}

func (s *scanBaseImpl) scanError() error {
	s.scanErrMu.Lock()
	defer s.scanErrMu.Unlock()
	if s.scanErrCount == 0 {
		return nil
	}
	errs := slices.Clone(s.scanErrs)
	if s.scanErrCount > len(errs) {
		errs = append(errs, fmt.Errorf("另有 %d 个目录扫描失败", s.scanErrCount-len(errs)))
	}
	return errors.Join(errs...)
}

func (s *scanBaseImpl) CheckIsRunning() bool {
	select {
	case <-s.ctx.Done():
		return false
	default:
		return true
	}
}

func (s *scanBaseImpl) runWorkerLoop(workerID int, processDirTask func(workerID int, pathID string) bool) {
	for {
		select {
		case <-s.ctx.Done():
			return
		case pathId, ok := <-s.pathTasks:
			if !ok {
				return
			}
			if !processDirTask(workerID, pathId) {
				return
			}
		}
	}
}

func (s *scanBaseImpl) runWorkers(threadCount int, rootPathID string, processDirTask func(workerID int, pathID string) bool) error {
	if s.ctx == nil {
		s.ctx = context.Background()
	}
	if threadCount <= 0 {
		threadCount = 2
	}
	s.pathTasks = make(chan string, threadCount)
	s.mu.Lock()
	s.pathBuffer = nil
	s.mu.Unlock()
	s.wg = sync.WaitGroup{}
	// 使用独立 context 控制 bufferMonitor，确保 s.ctx 取消时先排空 pathBuffer 并回退 WaitGroup 计数再退出。
	bufferCtx, cancelBuffer := context.WithCancel(context.Background())
	bufferDone := make(chan struct{})
	go func() {
		defer close(bufferDone)
		s.bufferMonitor(bufferCtx)
	}()
	s.addPathToTasks(rootPathID)
	helpers.AppLogger.Debugf("开始处理目录 %s，开启 %d 个任务", s.scrapePath.SourcePath, threadCount)
	var workers sync.WaitGroup
	for i := range threadCount {
		workers.Go(func() { s.runWorkerLoop(i, processDirTask) })
	}
	tasks := s.pathTasks
	scanDone := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		select {
		case <-scanDone:
			return
		case <-s.ctx.Done():
			for range tasks {
				s.wg.Done()
			}
		}
	}()
	s.wg.Wait()    // 等待最后一个目录处理完
	cancelBuffer() // 先停止 bufferMonitor，再关闭任务通道
	<-bufferDone
	close(tasks) // 关闭 pathTasks，释放资源
	close(scanDone)
	workers.Wait()
	<-drainDone
	return s.scanError()
}

func (s *scanBaseImpl) addPathToTasks(path string) {
	s.wg.Add(1)
	select {
	case <-s.ctx.Done():
		s.wg.Done()
		return
	case s.pathTasks <- path:
		helpers.AppLogger.Debugf("任务 %s 已添加到 channel", path)
	default:
		// channel 已满时先回退本次计数，再由 addToBuffer 在运行态检查下重新登记。
		s.wg.Done()
		s.addToBuffer(path)
	}
}

// shouldRetryPage 判断目录分页读取失败后是否应继续重试，并执行可取消的指数退避。
// 返回 retry=true 表示已完成退避等待可重试；canceled=true 表示上下文已取消或任务已停止。
func (s *scanBaseImpl) shouldRetryPage(workerID int, pathID string, retryCount int, err error) (retry bool, canceled bool) {
	if s.ctx.Err() != nil || errors.Is(err, context.Canceled) {
		helpers.AppLogger.Debugf("worker %d 处理目录 %s 失败：上下文已取消", workerID, pathID)
		return false, true
	}
	if retryCount >= scanPageMaxRetries {
		helpers.AppLogger.Errorf("worker %d 处理目录 %s 分页失败已达最大重试次数（%d 次），跳过该目录：原因=%q，错误类型=%T",
			workerID, pathID, scanPageMaxRetries, helpers.SafeLogError(err), err)
		s.recordScanError(pathID, err)
		return false, false
	}
	delay := scanPageRetryBackoff << retryCount
	helpers.AppLogger.Warnf("worker %d 处理目录 %s 失败，%s后进行第 %d/%d 次重试：原因=%q，错误类型=%T",
		workerID, pathID, helpers.FormatDuration(delay), retryCount+1, scanPageMaxRetries, helpers.SafeLogError(err), err)
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
		helpers.AppLogger.Debugf("worker %d 处理目录 %s 重试等待已取消", workerID, pathID)
		return false, true
	case <-timer.C:
		return true, false
	}
}

// bufferMonitor 监控缓冲区，尝试将缓冲区任务移入 channel
func (s *scanBaseImpl) bufferMonitor(ctx context.Context) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			// 清空缓存
			s.mu.Lock()
			// 根据 buffer 长度操作 wg
			if n := len(s.pathBuffer); n > 0 {
				s.wg.Add(-n)
			}
			s.pathBuffer = nil
			s.mu.Unlock()
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			// 定期尝试处理缓冲区
			s.tryDrainBuffer()
		}
	}
}

// tryDrainBuffer 尝试从缓冲区取出任务放入 channel
func (s *scanBaseImpl) tryDrainBuffer() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.pathBuffer) == 0 {
		return
	}

	// 尝试将缓冲区任务移入 channel
	for len(s.pathBuffer) > 0 {
		select {
		case <-s.ctx.Done():
			return
		case s.pathTasks <- s.pathBuffer[0]:
			helpers.AppLogger.Debugf("从缓冲区移出任务 %s 到任务处理队列", s.pathBuffer[0])
			s.pathBuffer = s.pathBuffer[1:]
		default:
			// channel 已满，停止尝试
			return
		}
	}
}

// addToBuffer 添加任务到缓冲区
func (s *scanBaseImpl) addToBuffer(task string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.CheckIsRunning() {
		return
	}
	s.wg.Add(1)
	s.pathBuffer = append(s.pathBuffer, task)
	helpers.AppLogger.Debugf("任务 %s 已添加到缓冲区，当前缓冲区大小：%d", task, len(s.pathBuffer))
}

func (s *scanBaseImpl) processVideoFile(parentPath, pathId string, videoFiles, picFiles, nfoFiles, subFiles []*localFile) error {
	waitSaveFiles := make([]*models.ScrapeMediaFile, 0)
	// 因为缺少 NFO 被跳过的视频文件名，扫描完当前目录后统一提示
	missingNfoFiles := make([]string, 0)
	// 记录图片、NFO、字幕文件
	// 如果发现了视频文件，则查找对应的图片、NFO、字幕文件
	// 如果没发现视频文件，则清空
videoloop:
	// 处理 videoFiles 以及对应的字幕等文件
	for _, videoFile := range videoFiles {
		// 检查是否停止任务
		if !s.CheckIsRunning() {
			return errors.New("任务被停止")
		}
		ext := filepath.Ext(videoFile.Name)
		baseName := strings.TrimSuffix(videoFile.Name, ext)
		imageList := make([]*models.MediaMetaFiles, 0)
		var nfoMetaFile *models.MediaMetaFiles
		subMetaFiles := make([]*models.MediaMetaFiles, 0)
		// 只有其他仅整理需要查找图片和 NFO
		if s.scrapePath.MediaType == models.MediaTypeOther && s.scrapePath.ScrapeType == models.ScrapeTypeOnlyRename {
			imageAllowdList := []string{
				"poster",
				"fanart",
				"backdrop",
				"clearlogo",
				"thumb",
				"logo",
				"background",
				"4kbackground",
				baseName + "-poster",
				baseName + "-fanart",
				baseName + "-backdrop",
				baseName + "-clearlogo",
				baseName + "-thumb",
				baseName + "-logo",
				baseName + "-background",
				baseName + "-4kbackground",
			}
			nfoAllowdList := []string{
				"movie.nfo",
				"tvshow.nfo",
				"season.nfo",
			}
			// 查找对应的图片
		picloop:
			for _, picFile := range picFiles {
				imageBaseName := strings.TrimSuffix(picFile.Name, filepath.Ext(picFile.Name))
				if strings.HasPrefix(picFile.Name, baseName) || slices.Contains(imageAllowdList, imageBaseName) {
					imageList = append(imageList, &models.MediaMetaFiles{
						FileName: picFile.Name,
						FileId:   picFile.Id,
						PickCode: picFile.PickCode,
					})
					continue picloop
				}
			}
			// 查找对应的 NFO
		nfoloop:
			for _, nfoFile := range nfoFiles {
				if strings.HasPrefix(nfoFile.Name, baseName) || slices.Contains(nfoAllowdList, nfoFile.Name) {
					nfoMetaFile = &models.MediaMetaFiles{
						FileName: nfoFile.Name,
						FileId:   nfoFile.Id,
						PickCode: nfoFile.PickCode,
					}
					break nfoloop
				}
				// 是否有 season 开头的 NFO 文件
				if strings.HasPrefix(nfoFile.Name, "season") {
					nfoMetaFile = &models.MediaMetaFiles{
						FileName: nfoFile.Name,
						FileId:   nfoFile.Id,
						PickCode: nfoFile.PickCode,
					}
					break nfoloop
				}
			}
		}
		// 查找是否有字幕文件
		for _, subFile := range subFiles {
			if strings.HasPrefix(subFile.Name, baseName) {
				helpers.AppLogger.Debugf("字幕文件 %s 匹配视频文件 %s", subFile.Name, videoFile.Name)
				subMetaFiles = append(subMetaFiles, &models.MediaMetaFiles{
					FileName: subFile.Name,
					FileId:   subFile.Id,
					PickCode: subFile.PickCode,
				})
			} else {
				helpers.AppLogger.Debugf("字幕文件 %s 不匹配视频文件 %s", subFile.Name, videoFile.Name)
			}
		}
		// 生成 ScrapeMediaFiles，并加入待保存列表
		if s.scrapePath.MediaType == models.MediaTypeOther && s.scrapePath.ScrapeType == models.ScrapeTypeOnlyRename && nfoMetaFile == nil {
			// 其他类型仅整理必须有 NFO
			helpers.AppLogger.Warnf("其他类型仅整理模式下，文件 %s 没有对应的 NFO 文件，跳过", videoFile.Name)
			missingNfoFiles = append(missingNfoFiles, videoFile.Name)
			continue videoloop
		}
		mediaFile := s.scrapePath.MakeScrapeMediaFile(parentPath, pathId, videoFile.Name, videoFile.Id, videoFile.PickCode)
		if nfoMetaFile != nil {
			mediaFile.NfoFileId = nfoMetaFile.FileId
			mediaFile.NfoPickCode = nfoMetaFile.PickCode
			mediaFile.NfoFileName = nfoMetaFile.FileName
		}
		if len(subMetaFiles) > 0 {
			jsonStr, _ := json.Marshal(subMetaFiles)
			mediaFile.SubtitleFileJson = string(jsonStr)
		}
		if len(imageList) > 0 {
			mediaFile.ImageFiles = imageList
			// 格式化成 JSON 字符串
			jsonStr, _ := json.Marshal(imageList)
			mediaFile.ImageFilesJson = string(jsonStr)
		}
		// 如果是电视剧，加入批次号
		if s.scrapePath.MediaType == models.MediaTypeTvShow {
			mediaFile.BatchNo = s.BatchNo
			// 识别季和集序号
			// 提取季和集
			// 填充电视剧和季目录（如果有季的话）
			if err := s.ExtractSeasonEpisode(mediaFile); err != nil {
				helpers.AppLogger.Errorf("提取季和集序号失败，文件名：%s，季：%d，集：%d，失败原因：%v", mediaFile.VideoFilename, mediaFile.SeasonNumber, mediaFile.EpisodeNumber, err)
				continue
			}
		}
		mediaFile.Status = models.ScrapeMediaStatusScanned
		mediaFile.ScanTime = helpers.NowUnixMilli()
		waitSaveFiles = append(waitSaveFiles, mediaFile)
		if len(waitSaveFiles) > 100 {
			// 批量入库
			db.Db.Save(waitSaveFiles)
			waitSaveFiles = []*models.ScrapeMediaFile{}
		}
	}
	if len(waitSaveFiles) > 0 {
		// 批量入库
		db.Db.Save(waitSaveFiles)
	}
	if len(missingNfoFiles) > 0 {
		// 文件很多时只列出前若干个，避免单条日志过长
		listed := missingNfoFiles
		if len(listed) > 10 {
			listed = listed[:10]
		}
		helpers.AppLogger.Warnf("目录 %s 下有 %d 个视频文件因缺少 NFO 被跳过（媒体类型为其他且仅整理时必须有 NFO），例如：%s", parentPath, len(missingNfoFiles), strings.Join(listed, "、"))
	}
	return nil
}

func (m *scanBaseImpl) ExtractSeasonEpisode(mediaFile *models.ScrapeMediaFile) error {
	if mediaFile.EpisodeNumber == -1 {
		// 先识别季集
		info := mediautil.ExtractMediaInfoRe(mediaFile.VideoFilename, false, true, m.scrapePath.VideoExtList, m.scrapePath.DeleteKeyword...)
		if info == nil {
			helpers.AppLogger.Errorf("使用正则从文件名中提取媒体信息失败，文件名 %s", mediaFile.VideoFilename)
			return errors.New("使用正则从文件名中提取媒体信息失败")
		}
		mediaFile.EpisodeNumber = info.Episode
		mediaFile.SeasonNumber = info.Season
		helpers.AppLogger.Debugf("从文件名中提取到季集：%s %d, %d", mediaFile.VideoFilename, mediaFile.SeasonNumber, mediaFile.EpisodeNumber)
	}
	// 提取季相对目录（相对来源目录）
	var (
		relSeasonPath      string
		pathPartCount      int
		seasonFolderNumber int
	)
	if isScanCloudSourceType(mediaFile.SourceType) {
		normTvshowPath := normalizeScanCloudPath(mediaFile.TvshowPath)
		if normTvshowPath != "" {
			mediaFile.TvshowPath = normTvshowPath
		}
		if mediaFile.SourceType != models.SourceType115 {
			if normTvshowPathID := normalizeScanCloudPath(mediaFile.TvshowPathId); normTvshowPathID != "" {
				mediaFile.TvshowPathId = normTvshowPathID
			}
		}
		relSeasonPath = scanCloudRelPath(mediaFile.SourcePath, mediaFile.TvshowPath)
		pathPartCount = strings.Count(relSeasonPath, "/")
		seasonFolderNumber = mediautil.ExtractSeasonsFromSeasonPath(posixpath.Base(mediaFile.TvshowPath))
	} else {
		relSeasonPath, _ = filepath.Rel(mediaFile.SourcePath, mediaFile.TvshowPath)
		pathPartCount = strings.Count(relSeasonPath, string(os.PathSeparator))
		seasonFolderNumber = mediautil.ExtractSeasonsFromSeasonPath(filepath.Base(mediaFile.TvshowPath))
	}
	helpers.AppLogger.Debugf("季相对目录：%s", relSeasonPath)
	helpers.AppLogger.Debugf("识别到的季编号：%d, 路径切片数量：%d", seasonFolderNumber, pathPartCount)
	if seasonFolderNumber >= 0 && pathPartCount >= 1 {
		// 有季文件夹
		mediaFile.Path = mediaFile.TvshowPath
		mediaFile.PathId = mediaFile.TvshowPathId
		if isScanCloudSourceType(mediaFile.SourceType) {
			mediaFile.TvshowPath = posixpath.Dir(mediaFile.Path)
			if mediaFile.SourceType != models.SourceType115 {
				mediaFile.TvshowPathId = posixpath.Dir(mediaFile.PathId)
			} else {
				mediaFile.TvshowPathId = ""
			}
		} else {
			mediaFile.TvshowPath = filepath.Dir(mediaFile.Path)
			if mediaFile.SourceType != models.SourceType115 {
				mediaFile.TvshowPathId = filepath.Dir(mediaFile.PathId)
			} else {
				mediaFile.TvshowPathId = ""
			}
		}
		helpers.AppLogger.Debugf("识别到有季文件夹，电视剧路径：%s， 季路径：%s", mediaFile.TvshowPath, mediaFile.Path)
		if mediaFile.SeasonNumber == -1 {
			// 从季文件夹中提取
			mediaFile.SeasonNumber = seasonFolderNumber
			helpers.AppLogger.Debugf("从季文件夹中提取到季数：%d", mediaFile.SeasonNumber)
		}
	} else {
		// 无季文件夹
		helpers.AppLogger.Debugf("识别到无季文件夹，电视剧路径：%s", mediaFile.TvshowPath)
		seasonNumber := mediautil.ExtractSeasonFromTvshowPath(mediaFile.TvshowPath)
		if seasonNumber != -1 {
			mediaFile.SeasonNumber = seasonNumber
			helpers.AppLogger.Debugf("从电视剧文件夹中提取到季数：%d", mediaFile.SeasonNumber)
		}
	}
	if mediaFile.SeasonNumber == -1 {
		mediaFile.SeasonNumber = 1
		helpers.AppLogger.Warnf("未能从文件名、季文件夹和电视剧文件夹中识别到季数，兜底使用第 1 季，文件名：%s，电视剧路径：%s，季路径：%s", mediaFile.VideoFilename, mediaFile.TvshowPath, mediaFile.Path)
	}
	mediaFile.Save()
	return nil
}
