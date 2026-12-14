package scrape

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/clients"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/providers/tmdb"
	"qmediasync/internal/scrape/scan"
)

// 刮削入口
// 流程：
// 1. 扫描并入库要刮削的文件
// 2. 从数据库查询待刮削的文件
// 3. 识别
// 4. 分类（如果没有开启二级分类则跳过）
// 5. 从 TMDB 和 fanart.tv 刮削元数据（如果是仅整理则跳过）
// 6. 生成 NFO（如果是仅整理则跳过）
// 7. ffprobe 提取视频流（如果是仅整理则跳过）
// 8. 上传刮削到的元数据（图片 + NFO）（如果是仅整理则跳过）
// 9. 重命名视频文件和文件夹（如果是仅刮削则跳过）
// 扫描文件
type scanImpl interface {
	GetNetFileFiles() error
	CheckPathExists() error
}

type IdentifyImpl interface {
	Identify(mediaFile *models.ScrapeMediaFile) error
}

type TmdbImpl interface {
	CheckByNameAndYear(name string, year int, switchYear bool) (string, int64, int, error)
	CheckByTmdbId(tmdbId int64) (string, int, error)
	CheckSeasonByTmdbId(tmdbId int64, seasonNumber int) (*tmdb.SeasonDetail, error)
}

type categoryImpl interface {
	DoCategory(mediaFile *models.ScrapeMediaFile) (string, *models.ScrapePathCategory)
}

type renameImpl interface {
	RenameAndMove(mediaFile *models.ScrapeMediaFile, destPath, destPathId, newName string) error
	CheckAndMkDir(destFullPath, rootPath, rootPathId string) (string, error)
	RemoveMediaSourcePath(mediaFile *models.ScrapeMediaFile, sp *models.ScrapePath) error
	ReadFileContent(fileId string) ([]byte, error)
	CheckAndDeleteFiles(mediaFile *models.ScrapeMediaFile, files []models.WillDeleteFile) error
	MoveFiles(f models.MoveNewFileToSourceFile) error
	InspectDir(dirPath, dirID string) (hasVideo bool, hasSubdir bool, err error)
	DeleteDir(path, pathId string) error
	Rename(fileId, newName string) error
	ExistsAndRename(fileId, newName string) (string, error)
}

// 刮削
type scrapeImpl interface {
	Start() error
	Process(*models.ScrapeMediaFile) error
	Scrape(*models.ScrapeMediaFile) error
	Rollback(*models.ScrapeMediaFile) error
	Close() error
}

type Scrape struct {
	// 刮削路径
	scrapePath     *models.ScrapePath
	categoryState  *CategoryState
	stateMu        sync.Mutex
	started        bool
	stopped        bool
	running        atomic.Bool
	scanImpl       scanImpl
	scrapeImpl     scrapeImpl
	ctx            context.Context    // 用来控制是否取消任务
	ctxCancel      context.CancelFunc // 用来取消任务
	V115Client     *v115open.OpenClient
	OpenlistClient *openlist.Client
	BaiduPanClient *baidupan.Client
}

// scrapePath 要刮削的目录
// ctx 控制刮削任务是否取消
func NewScrape(scrapePath *models.ScrapePath) *Scrape {
	cancelCtx, ctxCancel := context.WithCancel(context.Background())
	return &Scrape{
		scrapePath:    scrapePath,
		categoryState: &CategoryState{},
		ctx:           cancelCtx,
		ctxCancel:     ctxCancel,
	}
}

func (s *Scrape) IsRunning() bool {
	return s != nil && s.running.Load()
}

func (s *Scrape) beginStart() (uint, bool) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.stopped || s.started {
		return 0, false
	}
	s.started = true
	s.running.Store(true)
	if s.scrapePath == nil {
		return 0, true
	}
	s.scrapePath.IsScraping = true
	return s.scrapePath.ID, true
}

func (s *Scrape) finishStart() uint {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.running.Store(false)
	if s.scrapePath == nil {
		return 0
	}
	s.scrapePath.IsScraping = false
	return s.scrapePath.ID
}

func (s *Scrape) persistScrapingState(scrapePathID uint, isScraping bool) {
	if scrapePathID == 0 || db.Db == nil {
		return
	}
	if err := db.Db.Model(&models.ScrapePath{}).Where("id = ?", scrapePathID).Update("is_scraping", isScraping).Error; err != nil {
		helpers.AppLogger.Errorf("更新刮削目录 %d 状态失败：%v", scrapePathID, err)
	}
}

func (s *Scrape) initOpenClient() error {
	if s.scrapePath.SourceType == models.SourceTypeLocal {
		return nil
	}
	account, err := s.scrapePath.GetAccount()
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("获取刮削目录 %s 账号失败：%v", s.scrapePath.SourcePath, err)
		}
		return err
	}
	if account == nil || account.SourceType != s.scrapePath.SourceType {
		var actualType models.SourceType
		if account != nil {
			actualType = account.SourceType
		}
		err := fmt.Errorf("刮削目录 %s 绑定账号类型 %s 与来源类型 %s 不匹配", s.scrapePath.SourcePath, actualType, s.scrapePath.SourceType)
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("%v", err)
		}
		return err
	}
	switch s.scrapePath.SourceType {
	case models.SourceType115:
		s.V115Client = clients.Get115Client(account)
	case models.SourceTypeOpenList:
		s.OpenlistClient = clients.GetOpenListClient(account)
	case models.SourceTypeBaiduPan:
		s.BaiduPanClient = clients.GetBaiDuPanClient(account)
	default:
		return fmt.Errorf("不支持的刮削来源类型：%s", s.scrapePath.SourceType)
	}
	return nil
}

func (s *Scrape) CreateTmpRotDir() {
	// 创建临时目录
	if err := os.MkdirAll(s.scrapePath.BuildScrapeRootPath(), 0700); err != nil {
		helpers.AppLogger.Errorf("创建临时目录失败：%v", err)
		return
	}
}

func (s *Scrape) init() error {
	// 1. 准备 115 或 OpenList 客户端
	err := s.initOpenClient()
	if err != nil {
		helpers.AppLogger.Errorf("初始化刮削目录 %s 失败：%v", s.scrapePath.SourcePath, err)
		return err
	}
	// 2. 创建刮削临时目录
	s.CreateTmpRotDir()
	switch s.scrapePath.SourceType {
	case models.SourceTypeLocal:
		s.scanImpl = scan.NewLocalScanImpl(s.scrapePath, s.ctx)
	case models.SourceType115:
		s.scanImpl = scan.New115ScanImpl(s.scrapePath, s.V115Client, s.ctx)
	case models.SourceTypeOpenList:
		s.scanImpl = scan.NewOpenlistScanImpl(s.scrapePath, s.OpenlistClient, s.ctx)
	case models.SourceTypeBaiduPan:
		s.scanImpl = scan.NewBaiduPanScanImpl(s.scrapePath, s.BaiduPanClient, s.ctx)
	}
	// 确定扫描接口，识别接口，刮削接口，重命名接口
	if s.scrapePath.MediaType == models.MediaTypeTvShow {
		s.scrapeImpl, err = NewTvShowScrapeImpl(s.scrapePath, s.categoryState, s.ctx, s.V115Client, s.OpenlistClient, s.BaiduPanClient)
	} else {
		s.scrapeImpl, err = NewMovieScrapeImpl(s.scrapePath, s.categoryState, s.ctx, s.V115Client, s.OpenlistClient, s.BaiduPanClient)
	}
	return err
}

// 开始扫描识别和刮削
func (s *Scrape) Start() bool {
	if s == nil || s.scrapePath == nil {
		return false
	}
	scrapePathID, ok := s.beginStart()
	if !ok {
		return false
	}
	defer func() {
		s.ctxCancel()
		id := s.finishStart()
		s.persistScrapingState(id, false)
	}()
	// 启动一个协程定时监控是否需要退出
	helpers.AppLogger.Infof("开始刮削目录 %s", s.scrapePath.SourcePath)
	if s.ctx.Err() != nil {
		return false
	}
	s.persistScrapingState(scrapePathID, true)
	if s.ctx.Err() != nil {
		return false
	}
	// 把刮削中的全部改成待刮削
	models.UpdateScrapeMediaStatus(models.ScrapeMediaStatusScraping, models.ScrapeMediaStatusScanned, s.scrapePath.ID)
	if err := s.init(); err != nil {
		helpers.AppLogger.Errorf("初始化刮削失败：%v", err)
		return false
	}
	defer s.scrapeImpl.Close()
	// 检查来源目录和目标目录是否存在
	err := s.scanImpl.CheckPathExists()
	if err != nil {
		helpers.AppLogger.Errorf("检查来源目录 %s 或目标目录 %s 异常：原因=%q，错误类型=%T", s.scrapePath.SourcePathId, s.scrapePath.DestPathId, helpers.SafeLogError(err), err)
		return false
	}
	// 先生成所有二级分类
	GenerateCategory(s.ctx, s.scrapePath, s.categoryState, s.V115Client, s.OpenlistClient, s.BaiduPanClient)
	// 获取视频文件列表并从文件名中提取媒体信息用来刮削
	eerr := s.scanImpl.GetNetFileFiles()
	if eerr != nil {
		helpers.AppLogger.Errorf("获取目录 %s 视频文件列表失败：原因=%q，错误类型=%T", s.scrapePath.SourcePath, helpers.SafeLogError(eerr), eerr)
		return false
	}
	helpers.AppLogger.Infof("获取目录 %s 视频文件列表成功", s.scrapePath.SourcePath)
	err = s.scrapeImpl.Start()
	if err != nil {
		helpers.AppLogger.Errorf("启动刮削 %s 失败：原因=%q", s.scrapePath.SourcePath, helpers.SafeLogError(err))
		return false
	}
	helpers.AppLogger.Infof("刮削整理 #%d %s 成功", s.scrapePath.ID, s.scrapePath.SourcePath)
	return true
}

// Cancel 只撤销执行 context，目录运行态由真实执行退出时收尾。
func (s *Scrape) Cancel() {
	if s != nil && s.ctxCancel != nil {
		s.ctxCancel()
	}
}

func (s *Scrape) Stop() {
	if s == nil {
		return
	}
	sourcePath := ""
	s.stateMu.Lock()
	s.stopped = true
	s.running.Store(false)
	started := s.started
	var scrapePathID uint
	if s.scrapePath != nil {
		sourcePath = s.scrapePath.SourcePath
		s.scrapePath.IsScraping = false
		scrapePathID = s.scrapePath.ID
	}
	s.stateMu.Unlock()

	helpers.AppLogger.Infof("停止刮削目录 %s", sourcePath)
	// 取消上下文，通知其他协程取消任务
	if s.ctxCancel != nil {
		s.ctxCancel()
	}
	helpers.AppLogger.Debugf("刮削目录 %s 停止信号已发送", sourcePath)
	if !started {
		s.persistScrapingState(scrapePathID, false)
	}
}

// 识别错误就回滚所有刮削好的元数据
func (s *Scrape) Rollback(mediaFile *models.ScrapeMediaFile) (err error) {
	defer s.ctxCancel()
	defer func() {
		if r := recover(); r != nil {
			helpers.AppLogger.Errorf("回滚时发生 panic：%v", r)
			err = fmt.Errorf("回滚时发生 panic：%v", r)
		}
	}()
	if err := s.init(); err != nil {
		return err
	}
	if s.scrapeImpl == nil {
		helpers.AppLogger.Errorf("刮削实现为空")
		return errors.New("刮削实现为空")
	}
	defer s.scrapeImpl.Close()
	if mediaFile == nil {
		helpers.AppLogger.Errorf("刮削文件为空")
		return errors.New("刮削文件为空")
	}
	return s.scrapeImpl.Rollback(mediaFile)
}
