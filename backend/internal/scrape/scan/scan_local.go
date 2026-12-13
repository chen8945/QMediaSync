package scan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

var readLocalDir = os.ReadDir

// 从本地目录扫描需要刮削的文件入库
type ScanLocalImpl struct {
	scanBaseImpl
}

func NewLocalScanImpl(scrapePath *models.ScrapePath, ctx context.Context) *ScanLocalImpl {
	return &ScanLocalImpl{ctx: ctx, scrapePath: scrapePath}
}

// 检查来源目录和目标目录是否存在
func (s *ScanLocalImpl) CheckPathExists() error {
	// 检查来源目录 ID 是否存在
	exists := helpers.PathExists(s.scrapePath.SourcePathId)
	if !exists {
		ferr := fmt.Errorf("刮削来源目录 %s 疑似不存在，请检查或编辑重新选择来源目录", s.scrapePath.SourcePathId)
		return ferr
	}
	if s.scrapePath.ScrapeType != models.ScrapeTypeOnly {
		// 检查目标目录 ID 是否存在
		exists = helpers.PathExists(s.scrapePath.DestPathId)
		if !exists {
			ferr := fmt.Errorf("刮削目标目录 %s 疑似不存在，请检查或编辑重新选择目标目录", s.scrapePath.DestPathId)
			return ferr
		}
	}
	return nil
}

// 扫描网盘文件
// 递归扫描指定路径下的所有文件
// 返回收集到的待刮削文件总数
func (s *ScanLocalImpl) GetNetFileFiles() error {
	s.resetScanErrors()
	// 批次号
	s.BatchNo = time.Now().Format("20060102150405000")
	// 检查是否停止任务
	if !s.CheckIsRunning() {
		return errors.New("任务已停止")
	}
	// 检查源目录是否存在
	if !helpers.PathExists(s.scrapePath.SourcePath) {
		return fmt.Errorf("源目录 %s 不存在", s.scrapePath.SourcePath)
	}
	// 初始化路径队列，容量为接口线程数
	threadCount := configsettings.GetThreadSettingsSnapshot().FileDetailThreads
	return s.runWorkers(threadCount, s.scrapePath.SourcePathId, s.processDirTask)
}

func (s *ScanLocalImpl) startPathWorkWithLimiter(workerID int) {
	s.runWorkerLoop(workerID, s.processDirTask)
}

func (s *ScanLocalImpl) processDirTask(workerID int, pathId string) bool {
	defer s.wg.Done()
	// 记录图片、NFO、字幕文件
	// 如果发现了视频文件，则查找对应的图片、NFO、字幕文件
	// 如果没发现视频文件，则清空
	picFiles := make([]*localFile, 0)
	nfoFiles := make([]*localFile, 0)
	subFiles := make([]*localFile, 0)
	videoFiles := make([]*localFile, 0)
	// 查询目录下所有文件和文件夹
	helpers.AppLogger.Debugf("worker %d 开始处理目录 %s", workerID, pathId)
	fsList, err := readLocalDir(pathId)
	if err != nil {
		if s.ctx.Err() != nil || errors.Is(err, context.Canceled) {
			helpers.AppLogger.Debugf("worker %d 处理目录 %s 失败：上下文已取消", workerID, pathId)
			return false
		}
		helpers.AppLogger.Errorf("worker %d 处理目录 %s 失败：%v", workerID, pathId, err)
		s.recordDirScanError(pathId, err)
		return true
	}
	parentPath := pathId
	if len(fsList) > 0 {
	fileloop:
		for _, dirEntry := range fsList {
			// 检查是否停止任务
			if !s.CheckIsRunning() {
				return false
			}
			fullFilePathName := filepath.Join(parentPath, dirEntry.Name())
			if dirEntry.IsDir() {
				// 是目录，加入队列
				s.addPathToTasks(fullFilePathName)
				continue fileloop
			}
			info, infoErr := dirEntry.Info()
			if infoErr != nil || info == nil {
				continue fileloop
			}
			file := localFile{
				Id:       fullFilePathName,
				PickCode: fullFilePathName,
				Name:     dirEntry.Name(),
				Size:     info.Size(),
				Path:     fullFilePathName,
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
				subFiles = append(subFiles, &file)
				continue fileloop
			}
			if slices.Contains(models.ImageExtArr, ext) {
				picFiles = append(picFiles, &file)
				continue fileloop
			}
			if ext == ".nfo" {
				nfoFiles = append(nfoFiles, &file)
				continue fileloop
			}
			if s.scrapePath.IsVideoFile(file.Name) {
				videoFiles = append(videoFiles, &file)
				continue fileloop
			}
		}
	}
	verr := s.processVideoFile(parentPath, pathId, videoFiles, picFiles, nfoFiles, subFiles)
	return verr == nil
}
