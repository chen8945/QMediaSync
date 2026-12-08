package scan

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"qmediasync/internal/cloud/openlist"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// 从 OpenList 扫描需要刮削的文件入库
type ScanOpenlistImpl struct {
	scanBaseImpl
	client *openlist.Client
}

func NewOpenlistScanImpl(scrapePath *models.ScrapePath, client *openlist.Client, ctx context.Context) *ScanOpenlistImpl {
	return &ScanOpenlistImpl{ctx: ctx, scrapePath: scrapePath, client: client}
}

var checkOpenlistScanPathExists = func(client *openlist.Client, path string) error {
	_, err := client.FileDetail(path)
	return err
}

var listOpenlistScanFilesPage = func(ctx context.Context, client *openlist.Client, path string, page int, perPage int) (*openlist.FileListResp, error) {
	return client.FileList(ctx, path, page, perPage)
}

// 检查来源目录和目标目录是否存在
func (s *ScanOpenlistImpl) CheckPathExists() error {
	// 检查来源目录 ID 是否存在
	_, err := s.client.FileDetail(s.scrapePath.SourcePathId)
	if err != nil {
		ferr := fmt.Errorf("刮削来源目录 %s 疑似不存在，请检查或编辑后重新选择来源目录：%w", s.scrapePath.SourcePathId, err)
		return ferr
	}
	if s.scrapePath.ScrapeType != models.ScrapeTypeOnly {
		// 检查目标目录 ID 是否存在
		_, err = s.client.FileDetail(s.scrapePath.DestPathId)
		if err != nil {
			ferr := fmt.Errorf("刮削目标目录 %s 疑似不存在，请检查或编辑后重新选择目标目录：%w", s.scrapePath.DestPathId, err)
			return ferr
		}
	}
	return nil
}

// 扫描 OpenList 文件
// 递归扫描指定路径下的所有文件
// 返回收集到的待刮削文件总数
func (s *ScanOpenlistImpl) GetNetFileFiles() error {
	s.resetScanErrors()
	// 批次号
	s.BatchNo = time.Now().Format("20060102150405000")
	// 检查是否停止任务
	if !s.CheckIsRunning() {
		return errors.New("任务已停止")
	}
	// 检查源目录是否存在
	if err := checkOpenlistScanPathExists(s.client, s.scrapePath.SourcePathId); err != nil {
		return fmt.Errorf("源目录 %s 不存在或者其他错误：%w", s.scrapePath.SourcePathId, err)
	}
	// 初始化路径队列，容量为接口线程数
	threadCount := configsettings.GetThreadSettingsSnapshot().FileDetailThreads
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
	cancelBuffer()     // 让 bufferMonitor 退出
	<-bufferDone
	return s.scanError()
}

func (s *ScanOpenlistImpl) startPathWorkWithLimiter(workerID int) {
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

func (s *ScanOpenlistImpl) processDirTask(workerID int, pathId string) bool {
	defer s.wg.Done()
	page := 1
	limit := 50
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
		// 检查是否停止任务
		if !s.CheckIsRunning() {
			return false
		}
		// 分页取文件夹内容
		// 查询目录下所有文件和文件夹
		helpers.AppLogger.Debugf("worker %d 开始处理目录 %s，page=%d，limit=%d", workerID, pathId, page, limit)
		fsList, err := listOpenlistScanFilesPage(s.ctx, s.client, pathId, page, limit)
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
		parentPath = pathId
		// 取完就跳出
		if len(fsList.Content) == 0 {
			break pageloop
		}

	fileloop:
		for _, file := range fsList.Content {
			if !s.CheckIsRunning() {
				return false
			}
			fullFilePathName := filepath.Join(parentPath, file.Name)
			if file.IsDir {
				// 是目录，加入队列
				s.addPathToTasks(fullFilePathName)
				continue fileloop
			}
			// 检查文件是否允许处理
			if !s.scrapePath.CheckFileIsAllowed(file.Name, file.Size) {
				continue fileloop
			}

			// 检查文件是否已处理，如果已在数据库中，则直接跳过
			exists := models.CheckExistsFileIdAndName(fullFilePathName, s.scrapePath.ID)
			if exists {
				helpers.AppLogger.Debugf("文件 %s 已在数据库中，跳过", fullFilePathName)
				continue fileloop
			}
			ext := filepath.Ext(file.Name)
			if slices.Contains(models.SubtitleExtArr, ext) {
				subFiles = append(subFiles, &localFile{
					Id:       fullFilePathName,
					PickCode: fullFilePathName,
					Name:     file.Name,
					Size:     file.Size,
					Path:     fullFilePathName,
				})
				continue fileloop
			}
			if slices.Contains(models.ImageExtArr, ext) {
				picFiles = append(picFiles, &localFile{
					Id:       fullFilePathName,
					PickCode: fullFilePathName,
					Name:     file.Name,
					Size:     file.Size,
					Path:     fullFilePathName,
				})
				continue fileloop
			}
			if ext == ".nfo" {
				nfoFiles = append(nfoFiles, &localFile{
					Id:       fullFilePathName,
					PickCode: fullFilePathName,
					Name:     file.Name,
					Size:     file.Size,
					Path:     fullFilePathName,
				})
				continue fileloop
			}
			if s.scrapePath.IsVideoFile(file.Name) {
				videoFiles = append(videoFiles, &localFile{
					Id:       fullFilePathName,
					PickCode: fullFilePathName,
					Name:     file.Name,
					Size:     file.Size,
					Path:     fullFilePathName,
				})
				continue fileloop
			}
		}
		if len(fsList.Content) < limit {
			break pageloop
		}
		page++
	}
	verr := s.processVideoFile(parentPath, pathId, videoFiles, picFiles, nfoFiles, subFiles)
	return verr == nil
}
