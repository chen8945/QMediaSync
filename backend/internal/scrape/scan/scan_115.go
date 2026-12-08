package scan

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"time"

	v115open "qmediasync/internal/cloud/v115/openapi"
	cloudtypes "qmediasync/internal/cloudkit/types"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// 从 115 扫描需要刮削的文件入库
type Scan115Impl struct {
	scanBaseImpl
	client         *v115open.OpenClient
	threadSettings models.SettingThreadAndRapidWait
}

func New115ScanImpl(scrapePath *models.ScrapePath, client *v115open.OpenClient, ctx context.Context) *Scan115Impl {
	return &Scan115Impl{ctx: ctx, scrapePath: scrapePath, client: client, threadSettings: configsettings.GetThreadSettingsSnapshot()}
}

var get115ScanPathDetail = func(ctx context.Context, client *v115open.OpenClient, pathID string) (*v115open.FileDetail, error) {
	return client.GetFsDetailByCid(ctx, pathID)
}

var list115ScanFilesPage = func(ctx context.Context, client *v115open.OpenClient, parentID string, offset, limit int) (*v115open.FileListResp, error) {
	return client.GetFsList(ctx, parentID, true, false, true, offset, limit)
}

// 检查来源目录和目标目录是否存在
func (s *Scan115Impl) CheckPathExists() error {
	// 检查来源目录 ID 是否存在
	sourceDetail, err := s.client.GetFsDetailByCid(s.ctx, s.scrapePath.SourcePathId)
	if err != nil {
		return fmt.Errorf("刮削来源目录 %s => %s 疑似不存在，请检查或编辑后重新选择来源目录：%w", s.scrapePath.SourcePathId, s.scrapePath.SourcePath, err)
	}
	if sourceDetail.FileId == "" {
		ferr := fmt.Errorf("刮削来源目录 %s => %s 疑似不存在，请检查或编辑后重新选择来源目录：%v", s.scrapePath.SourcePathId, s.scrapePath.SourcePath, err)
		return ferr
	}
	if s.scrapePath.ScrapeType != models.ScrapeTypeOnly {
		// 检查目标目录 ID 是否存在
		targetDetail, err := s.client.GetFsDetailByCid(s.ctx, s.scrapePath.DestPathId)
		if err != nil {
			return fmt.Errorf("刮削目标目录 %s => %s 疑似不存在，请检查或编辑后重新选择目标目录：%w", s.scrapePath.DestPathId, s.scrapePath.DestPath, err)
		}
		if targetDetail.FileId == "" {
			ferr := fmt.Errorf("刮削目标目录 %s => %s 疑似不存在，请检查或编辑后重新选择目标目录：%v", s.scrapePath.DestPathId, s.scrapePath.DestPath, err)
			return ferr
		}
	}
	return nil
}

// 扫描网盘文件
// 递归扫描指定路径下的所有文件
// 返回收集到的待刮削文件总数
func (s *Scan115Impl) GetNetFileFiles() error {
	s.resetScanErrors()
	// 批次号
	s.BatchNo = time.Now().Format("20060102150405000")
	// 检查是否停止任务
	if !s.CheckIsRunning() {
		return errors.New("任务已停止")
	}
	// 检查来源目录 ID 是否存在
	sourceDetail, err := get115ScanPathDetail(s.ctx, s.client, s.scrapePath.SourcePathId)
	if err != nil {
		return fmt.Errorf("刮削目录 %s => %s 疑似不存在，请检查或编辑后重新选择来源目录：%w", s.scrapePath.SourcePathId, s.scrapePath.SourcePath, err)
	}
	if sourceDetail == nil || sourceDetail.FileId == "" {
		ferr := fmt.Errorf("刮削目录 %s => %s 疑似不存在，请检查或编辑后重新选择来源目录：%v", s.scrapePath.SourcePathId, s.scrapePath.SourcePath, err)
		return ferr
	}
	// 初始化路径队列，容量为接口线程数
	threadCount := s.threadSettings.FileDetailThreads
	s.pathTasks = make(chan string, threadCount)
	// 启动一个控制 buffer 的 context
	bufferCtx, cancelBuffer := context.WithCancel(context.Background())
	bufferDone := make(chan struct{})
	// 启动 buffer 到任务队列的转移协程
	go func() {
		defer close(bufferDone)
		s.bufferMonitor(bufferCtx)
	}()
	// 加入根目录
	s.wg = sync.WaitGroup{}
	s.addPathToTasks(s.scrapePath.SourcePathId)
	// 启动一个协程处理目录
	helpers.AppLogger.Debugf("开始处理目录 %s，开启 %d 个任务", s.scrapePath.SourcePath, threadCount)
	for i := 0; i < threadCount; i++ {
		// 在限速器控制下执行 startPathWork
		go s.startPathWorkWithLimiter(i)
	}
	go func() {
		<-s.ctx.Done()
		for range s.pathTasks {
			s.wg.Done()
		}
	}()
	s.wg.Wait()        // 等待最后一个目录处理完
	close(s.pathTasks) // 关闭 pathTasks，释放资源
	cancelBuffer()     // 取消 bufferMonitor 上下文，释放资源
	<-bufferDone
	return s.scanError()
}

func (s *Scan115Impl) startPathWorkWithLimiter(workerID int) {
	// 从 channel 获取路径任务
	for {
		select {
		case <-s.ctx.Done():
			return
		case pathId, ok := <-s.pathTasks:
			if !ok {
				return
			}
			if !s.processDirTask(workerID, pathId) {
				return
			}
		}
	}
}

func (s *Scan115Impl) processDirTask(workerID int, pathId string) bool {
	defer s.wg.Done()
	offset := 0
	limit := s.threadSettings.GetFileListPageSize()
	// 记录图片、NFO、字幕文件
	// 如果发现了视频文件，则查找对应的图片、NFO、字幕文件
	// 如果没发现视频文件，则清空
	picFiles := make([]*localFile, 0)
	nfoFiles := make([]*localFile, 0)
	subFiles := make([]*localFile, 0)
	videoFiles := make([]*localFile, 0)
	parentPath := ""
	retryCount := 0
pageloop:
	for {
		if !s.CheckIsRunning() {
			return false
		}
		// 分页取文件夹内容
		// 查询目录下所有文件和文件夹
		helpers.AppLogger.Debugf("worker %d 开始处理目录 %s，offset=%d，limit=%d", workerID, pathId, offset, limit)
		fsList, err := list115ScanFilesPage(s.ctx, s.client, pathId, offset, limit)
		if err != nil {
			retry, canceled := s.shouldRetryPage(workerID, pathId, retryCount, err)
			if canceled {
				return false
			}
			if !retry {
				return true
			}
			retryCount++
			continue pageloop
		}
		retryCount = 0
		parentPath = fsList.PathStr
		// 取完就跳出
		if len(fsList.Data) == 0 {
			break pageloop
		}
	fileloop:
		for _, file := range fsList.Data {
			if !s.CheckIsRunning() {
				return false
			}
			if cloudtypes.IsV115PlaybackPath(filepath.Join(parentPath, file.FileName)) {
				continue fileloop
			}
			if file.FileCategory == v115open.TypeDir {
				// 是目录，加入队列
				s.addPathToTasks(file.FileId)
				continue fileloop
			}
			if file.Aid != "1" {
				helpers.AppLogger.Debugf("文件 %s 已放入回收站或删除，跳过", file.FileName)
				continue
			}
			// 检查文件是否允许处理
			if !s.scrapePath.CheckFileIsAllowed(file.FileName, file.FileSize) {
				continue
			}
			// 检查文件是否已处理，如果已在数据库中，则直接跳过
			exists := models.CheckExistsFileIdAndName(file.FileId, s.scrapePath.ID)
			if exists {
				helpers.AppLogger.Debugf("文件 %s 已在数据库中，跳过", file.FileName)
				continue
			}
			ext := filepath.Ext(file.FileName)
			helpers.AppLogger.Debugf("开始处理文件 %s 扩展名 %s", file.FileName, ext)
			if slices.Contains(models.SubtitleExtArr, ext) {
				helpers.AppLogger.Debugf("文件 %s 是字幕文件", file.FileName)
				subFiles = append(subFiles, &localFile{
					Id:       file.FileId,
					PickCode: file.PickCode,
					Name:     file.FileName,
					Size:     file.FileSize,
					Path:     filepath.Join(parentPath, file.FileName),
				})
				continue fileloop
			}
			if slices.Contains(models.ImageExtArr, ext) {
				helpers.AppLogger.Debugf("文件 %s 是图片文件", file.FileName)
				picFiles = append(picFiles, &localFile{
					Id:       file.FileId,
					PickCode: file.PickCode,
					Name:     file.FileName,
					Size:     file.FileSize,
					Path:     filepath.Join(parentPath, file.FileName),
				})
				continue fileloop
			}
			if ext == ".nfo" {
				helpers.AppLogger.Debugf("文件 %s 是 NFO 文件", file.FileName)
				nfoFiles = append(nfoFiles, &localFile{
					Id:       file.FileId,
					PickCode: file.PickCode,
					Name:     file.FileName,
					Size:     file.FileSize,
					Path:     filepath.Join(parentPath, file.FileName),
				})
				continue fileloop
			}
			if s.scrapePath.IsVideoFile(file.FileName) {
				videoFiles = append(videoFiles, &localFile{
					Id:       file.FileId,
					PickCode: file.PickCode,
					Name:     file.FileName,
					Size:     file.FileSize,
					Path:     filepath.Join(parentPath, file.FileName),
				})
				continue fileloop
			}
		}
		offset += limit
		if offset >= fsList.Count {
			break pageloop
		}
	}

	// 处理视频文件
	verr := s.processVideoFile(parentPath, pathId, videoFiles, picFiles, nfoFiles, subFiles)
	return verr == nil
}
