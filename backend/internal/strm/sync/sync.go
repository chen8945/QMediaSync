package syncstrm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"qmediasync/internal/cloud/clients"
	cloudtypes "qmediasync/internal/cloudkit/types"
	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/mediautil"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
	"qmediasync/internal/transfer"
)

type metadataMtimeAction int

const (
	metadataMtimeActionNone metadataMtimeAction = iota
	metadataMtimeActionDownload
	metadataMtimeActionUpload
	metadataMtimeActionAlign
	metadataMtimeActionSkipChanged
)

var calculateMetadataFileSHA1 = helpers.FileSHA1

type SyncStrm struct {
	SyncDriver    StorageDriver
	Account       *models.Account // 网盘账号，如果是本地类型则为 nil
	Sync          *models.Sync    // 同步记录，Start 方法会生成
	Logger        *helpers.QLogger
	timing        models.SyncTiming
	SourcePath    string // 来源路径
	SourcePathId  string
	LastSyncAt    int64 // 最后同步时间
	TmpSyncPath   bool
	TargetPath    string
	Config        SyncStrmConfig
	Context       context.Context
	Cancel        context.CancelFunc
	FullSync      bool // 是否是全量同步
	ForceFullSync bool // 本次已受理任务的全量意图，不提前改共享目录
	IsFile        bool // 是否是文件

	threadSettings models.SettingThreadAndRapidWait

	// 路径队列
	PathWorkerMax int64
	PathErrChan   chan error

	// 临时表
	TempTableName string
	SyncPathId    uint

	// 计数
	NewMeta   int64
	NewStrm   int64
	NewUpload int64
	TotalFile int64

	lastProgressPublishedAt   time.Time
	progressMu                sync.Mutex
	progressDone              chan struct{} // 唯一发布者或状态写入者结束后关闭
	progressFinished          bool
	scanMu                    sync.Mutex
	scanSucceededCount        int
	scanSkippedCount          int
	scanFailedCount           int
	scanSkippedIDs            map[string]struct{}
	scanBaiduSucceeded        map[string]struct{}
	scanFailures              map[string]realtime.SyncScanFailure
	protectedFileIDs          map[string]bool
	protectedPickCodes        map[string]bool
	protectedLocalPaths       map[string]bool
	protectedLocalDirectories map[string]bool
	excludedLocalPaths        map[string]bool // 值为 true 时保护整个旧目录子树
	exclusionsPrepared        bool
	missingCleanupReason      string
	cleanupStarted            bool
	generationSaved           bool
	ownsLogger                bool
	backgroundService         *syncBackgroundService
	scopeRelease              func()
	scopeLocalRoot            string

	// 停止状态：避免多次触发停止
	stopped atomic.Bool

	// 账本可读性一次性校验（避免对每条文件重复发送无用单行 SELECT）
	ledgerCheckMu  sync.Mutex
	ledgerReadable atomic.Bool

	// 115 同步器
	sync115 *Sync115

	rootEvidenceMu       sync.Mutex
	rootEvidence         *models.SyncRootEvidence
	rootEvidenceConflict bool
	rootEvidenceBaseID   string
	root115Parts         []cloudtypes.PathSegment
	local115Root         string
	prepared115Root      *SyncFileCache
	prepared115RootAt    int64
	prepared115BaseID    string

	memSyncCache *MemorySyncCache // 同步缓存

	refreshScopesOnce    sync.Once
	refreshScopes        []models.EmbyRefreshTarget
	embyRefreshTargetsMu sync.Mutex
	refreshCollector     *RefreshCollector
}

// BulkSyncPipeline 是 SyncStrm 批量全量/增量同步管道的领域别名。
type BulkSyncPipeline = SyncStrm

func (s *SyncStrm) pathResolver() StrmPathResolver {
	sourceType := models.SourceTypeLocal
	if s.Account != nil && s.Account.SourceType != "" {
		sourceType = s.Account.SourceType
	}
	return StrmPathResolver{
		SourceType:   sourceType,
		SourcePath:   s.SourcePath,
		TargetPath:   s.TargetPath,
		Root115Parts: s.root115Parts,
		Local115Root: s.local115Root,
	}
}

func (s *SyncStrm) filterEvaluator() FilterEvaluator {
	sourceType := models.SourceTypeLocal
	if s.Account != nil && s.Account.SourceType != "" {
		sourceType = s.Account.SourceType
	}
	return buildFilterEvaluator(&s.Config, sourceType, s.SourcePath, s.root115Parts)
}

func (s *SyncStrm) ensureSyncLedgerReadable() error {
	if s.TmpSyncPath || s.ledgerReadable.Load() {
		return nil
	}
	s.ledgerCheckMu.Lock()
	defer s.ledgerCheckMu.Unlock()
	if s.ledgerReadable.Load() {
		return nil
	}
	ctx := s.Context
	if ctx == nil {
		ctx = context.Background()
	}
	var probe []uint
	if err := db.Db.WithContext(ctx).Model(&models.SyncFile{}).Select("id").Where("sync_path_id = ?", s.SyncPathId).Limit(1).Find(&probe).Error; err != nil {
		return fatalSyncError(err)
	}
	s.ledgerReadable.Store(true)
	return nil
}

func (s *SyncStrm) contentBuilder(sourceType models.SourceType) StrmContentBuilder {
	if sourceType == "" && s.Account != nil {
		sourceType = s.Account.SourceType
	}
	account := s.Account
	if sourceType == models.SourceTypeOpenList && s.Config.StrmBaseUrl == "" && account != nil && account.BaseUrl == "" && account.ID > 0 {
		if loaded, err := models.GetAccountById(account.ID); err == nil && loaded != nil {
			account = loaded
		}
	}
	return NewStrmContentBuilder(sourceType, s.Config.StrmBaseUrl, s.Config.StrmUrlNeedPath, account)
}

func (s *SyncStrm) ensureRefreshCollector() *RefreshCollector {
	s.embyRefreshTargetsMu.Lock()
	defer s.embyRefreshTargetsMu.Unlock()
	if s.refreshCollector == nil {
		s.refreshCollector = NewRefreshCollector()
	}
	return s.refreshCollector
}

func (s *SyncStrm) persistedSyncPathID() uint {
	if s == nil || s.TmpSyncPath {
		return 0
	}
	return s.SyncPathId
}

func (s *SyncStrm) transferSuspendScope() models.TransferSuspendScope {
	var scope models.TransferSuspendScope
	if s.Account != nil && s.Account.ID > 0 {
		scope.AccountID = s.Account.ID
	}
	if syncPathID := s.persistedSyncPathID(); syncPathID > 0 {
		scope.SyncPathID = syncPathID
	}
	if scope.AccountID == 0 && scope.SyncPathID == 0 && s.Account != nil && s.Account.SourceType != "" {
		scope.SourceType = s.Account.SourceType
	}
	return scope
}

type pathQueueItem struct {
	Name      string // 115 原始目录名，不能从拼平的 Path 反推。
	LocalPath string
	Path      string // 路径
	PathId    string // 路径 ID，OpenList 和本地的 Path、PathId 相同
	PickCode  string // 百度目录的稳定 fs_id；PathId 会随移动变化
	Depth     uint   // 路径深度
	Mtime     int64  // 最后修改时间
}

func NewSyncStrm(account *models.Account, syncPathId uint, sourcePath, sourcePathId, targetPath string, config SyncStrmConfig, IsFullSync bool, lastSyncAt int64, isFile bool) *SyncStrm {
	return newSyncStrm(account, syncPathId, sourcePath, sourcePathId, targetPath, config, IsFullSync, lastSyncAt, isFile, true)
}

func newSyncStrm(account *models.Account, syncPathId uint, sourcePath, sourcePathId, targetPath string, config SyncStrmConfig, IsFullSync bool, lastSyncAt int64, isFile bool, createSyncRecord bool) *SyncStrm {
	threadSettings := configsettings.GetThreadSettingsSnapshot()
	if err := config.compileExcludeNameRegexes(); err != nil {
		effectiveSyncLogger().Errorf("初始化 STRM 名称排除规则失败：%v", err)
		return nil
	}
	if account == nil {
		account = &models.Account{SourceType: models.SourceTypeLocal}
	}
	var syncDriver StorageDriver
	switch account.SourceType {
	case models.SourceType115:
		syncDriver = NewOpen115Driver(clients.Get115Client(account))
	case models.SourceTypeOpenList:
		syncDriver = NewOpenListDriver(clients.GetOpenListClient(account))
	case models.SourceTypeLocal:
		syncDriver = NewLocalDriver()
	case models.SourceTypeBaiduPan:
		syncDriver = NewBaiduPanDriver(clients.GetBaiDuPanClient(account))
	}
	pathWorkerMax := int64(threadSettings.FileDetailThreads)
	switch account.SourceType {
	case models.SourceTypeLocal:
		pathWorkerMax = int64(10) // 本地类型（CD2 会自行限制并发），限制为 10 个并发
	case models.SourceTypeOpenList:
		pathWorkerMax = int64(threadSettings.OpenlistQPS)
	case models.SourceType115:
		pathWorkerMax = int64(threadSettings.FileDetailThreads)
	case models.SourceTypeBaiduPan:
		pathWorkerMax = int64(threadSettings.FileDetailThreads)
	}
	if pathWorkerMax <= 1 {
		pathWorkerMax = 2 // 最小为 2，否则并发操作会出错
	}
	// 非 Windows 的本地路径需要以 / 开头。
	if runtime.GOOS != "windows" && account.SourceType == models.SourceTypeLocal {
		// 如果 sourcePath 不以 / 开头，添加一个 /。
		if !strings.HasPrefix(sourcePath, "/") {
			sourcePath = "/" + sourcePath
		}
	}
	if account.SourceType == models.SourceTypeBaiduPan {
		// 保存目录可能省略前导斜杠；百度列表和失败保护统一使用绝对网盘路径。
		sourcePath = path.Clean("/" + filepath.ToSlash(sourcePath))
	}

	ctx, cancel := context.WithCancel(context.Background())
	s := &SyncStrm{
		Context:       ctx,
		Cancel:        cancel,
		SyncDriver:    syncDriver,
		Account:       account,
		SourcePath:    sourcePath,
		SourcePathId:  sourcePathId,
		TargetPath:    targetPath,
		TmpSyncPath:   false,
		PathWorkerMax: pathWorkerMax,
		Config:        config,
		SyncPathId:    syncPathId,
		FullSync:      IsFullSync,
		PathErrChan:   make(chan error, 1),
		LastSyncAt:    lastSyncAt,
		IsFile:        isFile,

		threadSettings:     threadSettings,
		rootEvidenceBaseID: sourcePathId,
	}
	s.memSyncCache = NewMemorySyncCache(syncPathId)
	if s.Account == nil {
		s.Account = &models.Account{SourceType: models.SourceTypeLocal}
	}
	// 如果 SyncPathId = 0，则生成一个唯一的临时 ID。
	if s.SyncPathId == 0 {
		s.SyncPathId = uint(time.Now().UnixNano())
		s.TmpSyncPath = true
	}
	if createSyncRecord {
		// 新增一条 Sync 记录
		s.timing = models.SyncTiming{StartedAt: time.Now()}
		s.Sync = models.CreateSync(s.SyncPathId, s.SourcePath, s.SourcePathId, s.TargetPath)
		if s.Sync == nil {
			return nil
		}
		s.Logger = models.NewSyncLogger(s.Sync.ID)
		s.ownsLogger = true
	} else {
		s.Sync = &models.Sync{
			SyncPathId: s.SyncPathId,
			Status:     models.SyncStatusCompleted,
			SubStatus:  models.SyncSubStatusNone,
			LocalPath:  s.TargetPath,
			RemotePath: s.SourcePath,
			BaseCid:    s.SourcePathId,
			IsFullSync: s.FullSync,
		}
		s.Logger = effectiveSyncLogger()
	}
	s.SyncDriver.SetSyncStrm(s)
	return s
}

func effectiveSyncLogger() *helpers.QLogger {
	if helpers.AppLogger != nil {
		return helpers.AppLogger
	}
	return &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
}

const syncProgressPublishInterval = time.Second

// beginSyncUpdate 保证一次只有一个进度或状态更新；执行 SQL 和发送事件时不占用互斥锁。
func (s *SyncStrm) beginSyncUpdate(ctx context.Context, wait bool) (bool, error) {
	if s == nil || s.Sync == nil || s.Sync.ID == 0 {
		return false, nil
	}
	for {
		s.progressMu.Lock()
		if s.progressFinished {
			s.progressMu.Unlock()
			return false, nil
		}
		if err := ctx.Err(); err != nil {
			s.progressMu.Unlock()
			return false, err
		}
		done := s.progressDone
		if done == nil {
			if !wait && !s.lastProgressPublishedAt.IsZero() && time.Since(s.lastProgressPublishedAt) < syncProgressPublishInterval {
				s.progressMu.Unlock()
				return false, nil
			}
			s.progressDone = make(chan struct{})
			s.progressMu.Unlock()
			return true, nil
		}
		s.progressMu.Unlock()
		if !wait {
			return false, nil
		}
		select {
		case <-done:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

func (s *SyncStrm) endSyncUpdate(finished bool) {
	s.progressMu.Lock()
	s.progressFinished = finished
	close(s.progressDone)
	s.progressDone = nil
	s.progressMu.Unlock()
}

// PublishProgress 按固定间隔发布运行统计；force 会等正在进行的更新完成后再发布。
func (s *SyncStrm) PublishProgress(force bool) error {
	if s == nil {
		return nil
	}
	started, err := s.beginSyncUpdate(s.Context, force)
	if err != nil || !started {
		return err
	}
	defer s.endSyncUpdate(false)
	return s.saveProgress(s.Context)
}

// 调用方已排除其他更新，不会与进度、阶段切换或任务结束同时修改记录。
func (s *SyncStrm) saveProgress(ctx context.Context) error {
	snapshot := *s.Sync
	if err := snapshot.UpdateProgress(ctx,
		int(atomic.LoadInt64(&s.TotalFile)), int(atomic.LoadInt64(&s.NewStrm)),
		int(atomic.LoadInt64(&s.NewMeta)), int(atomic.LoadInt64(&s.NewUpload))); err != nil {
		return err
	}
	s.Sync.Total, s.Sync.NewStrm, s.Sync.NewMeta, s.Sync.NewUpload = snapshot.Total, snapshot.NewStrm, snapshot.NewMeta, snapshot.NewUpload
	s.Sync.UpdatedAt = snapshot.UpdatedAt
	s.progressMu.Lock()
	s.lastProgressPublishedAt = time.Now()
	s.progressMu.Unlock()
	return nil
}

func (s *SyncStrm) updateSyncSubStatus(status models.SyncSubStatus) error {
	started, err := s.beginSyncUpdate(s.Context, true)
	if err != nil || !started {
		return err
	}
	defer s.endSyncUpdate(false)
	snapshot := *s.Sync
	if err := snapshot.UpdateSubStatus(s.Context, status, &s.timing); err != nil {
		return err
	}
	s.Sync.SubStatus, s.Sync.UpdatedAt = snapshot.SubStatus, snapshot.UpdatedAt
	s.Sync.NetFileStartAt, s.Sync.NetFileFinishAt, s.Sync.LocalFileStartAt = snapshot.NetFileStartAt, snapshot.NetFileFinishAt, snapshot.LocalFileStartAt
	s.Sync.NetFileDurationMs = snapshot.NetFileDurationMs
	return nil
}

func (s *SyncStrm) startSync() error {
	started, err := s.beginSyncUpdate(s.Context, true)
	if err != nil || !started {
		return err
	}
	defer s.endSyncUpdate(false)
	return s.Sync.UpdateStatus(s.Context, models.SyncStatusInProgress)
}

func (s *SyncStrm) completeSync() error {
	started, err := s.beginSyncUpdate(s.Context, true)
	if err != nil || !started {
		return err
	}
	finished := false
	defer func() { s.endSyncUpdate(finished) }()
	if err := s.saveProgress(s.Context); err != nil {
		return err
	}
	snapshot := *s.Sync
	snapshot.SetScanResult(s.scanResultSnapshot())
	snapshot.IsFullSync = snapshot.IsFullSync || s.FullSync
	ledgerStatus := realtime.SyncLedgerNotRequired
	if !s.TmpSyncPath {
		ledgerStatus = realtime.SyncLedgerPending
	}
	snapshot.LedgerStatus = &ledgerStatus
	status, outcomeErr := s.scanOutcome()
	reason := ""
	if outcomeErr != nil {
		reason = outcomeErr.Error()
	}
	if err := snapshot.SaveGeneration(s.Context, status, reason, !s.TmpSyncPath && s.SyncPathId > 0, &s.timing); err != nil {
		return err
	}
	s.Sync.Status, s.Sync.FailReason, s.Sync.FinishAt = snapshot.Status, snapshot.FailReason, snapshot.FinishAt
	s.Sync.LocalFileFinishAt, s.Sync.UpdatedAt = snapshot.LocalFileFinishAt, snapshot.UpdatedAt
	s.Sync.ScanSummary, s.Sync.ScanFailures, s.Sync.IsFullSync = snapshot.ScanSummary, snapshot.ScanFailures, snapshot.IsFullSync
	s.Sync.NetFileFinishAt, s.Sync.NetFileDurationMs, s.Sync.LocalFileDurationMs = snapshot.NetFileFinishAt, snapshot.NetFileDurationMs, snapshot.LocalFileDurationMs
	s.Sync.GenerationDurationMs, s.Sync.TotalDurationMs = snapshot.GenerationDurationMs, snapshot.TotalDurationMs
	s.Sync.LedgerStatus, s.Sync.LedgerFinishedAt, s.Sync.LedgerError = snapshot.LedgerStatus, snapshot.LedgerFinishedAt, snapshot.LedgerError
	s.generationSaved = true
	finished = true
	return nil
}

func (s *SyncStrm) failSync(cause error) (resultErr error) {
	defer func() {
		var secrets []string
		if s.Account != nil {
			secrets = []string{s.Account.Token, s.Account.RefreshToken, s.Account.Password}
		}
		logf := s.Logger.Errorf
		if s.Context.Err() != nil || s.stopped.Load() {
			logf = s.Logger.Debugf
		}
		logf("STRM 同步结束：sync_id=%d，目录=%q，原因=%q，错误类型=%T", s.Sync.ID, s.SourcePath, helpers.SafeLogError(resultErr, secrets...), resultErr)
	}()
	// 取消后仍有最多 5 秒用于等待旧发布并保存真实失败，不能无限阻塞来源队列。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.Context), 5*time.Second)
	defer cancel()
	started, err := s.beginSyncUpdate(ctx, true)
	if err != nil || !started {
		return errors.Join(cause, err)
	}
	defer s.endSyncUpdate(true)
	snapshot := *s.Sync
	snapshot.Total, snapshot.NewStrm = int(atomic.LoadInt64(&s.TotalFile)), int(atomic.LoadInt64(&s.NewStrm))
	snapshot.NewMeta, snapshot.NewUpload = int(atomic.LoadInt64(&s.NewMeta)), int(atomic.LoadInt64(&s.NewUpload))
	snapshot.SetScanResult(s.scanResultSnapshot())
	snapshot.IsFullSync = snapshot.IsFullSync || s.FullSync
	ledgerStatus := realtime.SyncLedgerNotRequired
	snapshot.LedgerStatus = &ledgerStatus
	status := models.SyncStatusFailed
	if s.Context.Err() != nil || s.stopped.Load() {
		status = models.SyncStatusCancelled
	}
	if err := snapshot.SaveGeneration(ctx, status, helpers.SafeLogError(cause), false, &s.timing); err != nil {
		return errors.Join(cause, err)
	}
	s.Sync.Status, s.Sync.FailReason, s.Sync.FinishAt = snapshot.Status, snapshot.FailReason, snapshot.FinishAt
	s.Sync.LocalFileFinishAt, s.Sync.UpdatedAt = snapshot.LocalFileFinishAt, snapshot.UpdatedAt
	s.Sync.ScanSummary, s.Sync.ScanFailures, s.Sync.IsFullSync = snapshot.ScanSummary, snapshot.ScanFailures, snapshot.IsFullSync
	s.Sync.LedgerStatus, s.Sync.LedgerFinishedAt, s.Sync.LedgerError = snapshot.LedgerStatus, snapshot.LedgerFinishedAt, snapshot.LedgerError
	s.Sync.Total, s.Sync.NewStrm, s.Sync.NewMeta, s.Sync.NewUpload = snapshot.Total, snapshot.NewStrm, snapshot.NewMeta, snapshot.NewUpload
	s.Sync.NetFileFinishAt, s.Sync.NetFileDurationMs, s.Sync.LocalFileDurationMs = snapshot.NetFileFinishAt, snapshot.NetFileDurationMs, snapshot.LocalFileDurationMs
	s.Sync.GenerationDurationMs, s.Sync.TotalDurationMs = snapshot.GenerationDurationMs, snapshot.TotalDurationMs
	s.generationSaved = true
	return cause
}

func NewSyncStrmFromSyncPath(syncPath *models.SyncPath) *SyncStrm {
	return newSyncStrmFromSyncPath(syncPath, nil, true)
}

// NewSyncStrmForStrmGeneration 创建单文件 STRM 后处理同步器，不创建同步任务记录。
func NewSyncStrmForStrmGeneration(syncPath *models.SyncPath, account *models.Account) *SyncStrm {
	return newSyncStrmFromSyncPath(syncPath, account, false)
}

func newSyncStrmFromSyncPath(syncPath *models.SyncPath, account *models.Account, createSyncRecord bool) *SyncStrm {
	if syncPath == nil {
		return nil
	}
	var err error
	if account == nil && syncPath.AccountId != 0 {
		account, err = models.GetAccountById(syncPath.AccountId)
		if err != nil {
			return nil
		}
	}
	if account == nil {
		account = &models.Account{SourceType: models.SourceTypeLocal}
	}
	// 重新加载设置
	configsettings.LoadSettings()
	config := configFromSyncPath(syncPath)
	return newSyncStrmWithConfig(syncPath, account, config, createSyncRecord)
}

func newSyncStrmWithConfig(syncPath *models.SyncPath, account *models.Account, config SyncStrmConfig, createSyncRecord bool) *SyncStrm {
	if (account.SourceType == models.SourceType115 || account.SourceType == models.SourceTypeBaiduPan) && config.StrmBaseUrl == "" {
		helpers.AppLogger.Errorf("115 或百度网盘同步路径 %s 未配置 STRM 直连地址", syncPath.RemotePath)
		return nil
	}
	s := newSyncStrm(account, syncPath.ID, syncPath.RemotePath, syncPath.BaseCid, syncPath.LocalPath, config, syncPath.IsFullSync, syncPath.LastSyncAt, false, createSyncRecord)
	if s != nil {
		s.set115RootContext(syncPath)
	}
	return s
}

func configFromSyncPath(syncPath *models.SyncPath) SyncStrmConfig {
	defaults, _ := configsettings.StrmSnapshot()
	return configFromSyncPathDefaults(syncPath, defaults)
}

func configFromSyncPathDefaults(syncPath *models.SyncPath, defaults models.SettingStrm) SyncStrmConfig {
	setting := syncPath.StrmSetting()
	if setting.DownloadMeta == -1 {
		setting.DownloadMeta = defaults.DownloadMeta
	}
	if setting.MinVideoSizeBytes == -1 {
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
	config := SyncStrmConfig{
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
		// OpenList 只使用自定义的 STRM 直连地址
		config.StrmBaseUrl = syncPath.StrmBaseUrl
	}
	return config
}

func (s *SyncStrm) logEffectiveStrmConfig() {
	if s == nil || s.TmpSyncPath || s.SyncPathId == 0 {
		return
	}
	syncPath := models.GetSyncPathById(s.SyncPathId)
	if syncPath == nil {
		return
	}
	logEffectiveStrmConfig(syncPath, s.Config.VideoExt, s.Config.MetaExt, s.Config.ExcludeNames, s.Config.ExcludeNameRegexes)
}

func logEffectiveStrmConfig(syncPath *models.SyncPath, videoExt, metaExt, excludeNames, excludeNameRegexes []string) {
	if syncPath == nil {
		return
	}
	helpers.AppLogger.Infof(
		"同步目录 %d 生效 STRM 配置：视频扩展名=%s（来源=%s），元数据扩展名=%s（来源=%s），排除名称=%s（来源=%s），正则排除名称=%s（来源=%s）",
		syncPath.ID,
		formatStrmConfigArray(videoExt),
		strmArrayConfigSource(syncPath.CustomConfig, syncPath.VideoExtArr),
		formatStrmConfigArray(metaExt),
		strmArrayConfigSource(syncPath.CustomConfig, syncPath.MetaExtArr),
		formatStrmConfigArray(excludeNames),
		strmArrayConfigSource(syncPath.CustomConfig, syncPath.ExcludeNameArr),
		formatStrmConfigArray(excludeNameRegexes),
		strmArrayConfigSource(syncPath.CustomConfig, syncPath.ExcludeNameRegexArr),
	)
}

func strmArrayConfigSource(customConfig bool, localValue []string) string {
	if customConfig && len(localValue) > 0 {
		return "同步目录自定义设置"
	}
	return "全局 STRM 设置"
}

func formatStrmConfigArray(values []string) string {
	if len(values) == 0 {
		return "[]"
	}
	quotedValues := make([]string, 0, len(values))
	for _, value := range values {
		quotedValues = append(quotedValues, strconv.Quote(value))
	}
	return "[" + strings.Join(quotedValues, ", ") + "]"
}

// NewSyncStrmByPath 构造临时目录同步器（手动单文件已迁入 STRM 生成管道，isFile=true 仅保留签名兼容并在 Start 中拒绝）。
func NewSyncStrmByPath(account *models.Account, sourcePath, sourcePathId string, targetPath string, isFile bool) *SyncStrm {
	snap := configruntime.Current()
	var config SyncStrmConfig
	if snap.Generation > 0 {
		defaults := snap.StrmDefaults
		config = SyncStrmConfig{
			EnableDownloadMeta:    int64(defaults.DownloadMeta),
			MinVideoSizeBytes:     defaults.MinVideoSizeBytes,
			VideoExt:              slices.Clone(defaults.VideoExts),
			MetaExt:               slices.Clone(defaults.MetaExts),
			ExcludeNames:          slices.Clone(defaults.ExcludeNames),
			ExcludeNameRegexes:    slices.Clone(defaults.ExcludeNameRegex),
			NetNotFoundFileAction: models.SyncTreeItemMetaAction(defaults.UploadMeta),
			StrmUrlNeedPath:       defaults.AddPath,
			DelEmptyLocalDir:      defaults.DeleteDir == 1,
			CheckMetaMtime:        defaults.CheckMetaMtime,
			StrmBaseUrl:           defaults.StrmBaseURL,
		}
	} else {
		defaults, _ := configsettings.StrmSnapshot()
		config = SyncStrmConfig{
			EnableDownloadMeta:    int64(defaults.DownloadMeta),
			MinVideoSizeBytes:     defaults.MinVideoSizeBytes,
			VideoExt:              slices.Clone(defaults.VideoExtArr),
			MetaExt:               slices.Clone(defaults.MetaExtArr),
			ExcludeNames:          slices.Clone(defaults.ExcludeNameArr),
			ExcludeNameRegexes:    slices.Clone(defaults.ExcludeNameRegexArr),
			NetNotFoundFileAction: models.SyncTreeItemMetaAction(defaults.UploadMeta),
			StrmUrlNeedPath:       defaults.AddPath,
			DelEmptyLocalDir:      defaults.DeleteDir == 1,
			CheckMetaMtime:        defaults.CheckMetaMtime,
			StrmBaseUrl:           defaults.StrmBaseUrl,
		}
	}
	if account != nil && account.SourceType == models.SourceTypeOpenList {
		config.StrmBaseUrl = ""
	}
	return NewSyncStrm(account, 0, sourcePath, sourcePathId, targetPath, config, false, 0, isFile)
}

func (s *SyncStrm) Stop() {
	if !s.stopped.CompareAndSwap(false, true) {
		s.Logger.Warnf("同步任务已停止或正在停止")
		return
	}

	s.Logger.Infof("正在停止同步任务…")
	s.Cancel()
}

func (s *SyncStrm) Start() (resultErr error) {
	backgroundStarted := false
	defer func() {
		if !backgroundStarted {
			if s.generationSaved {
				s.startBackground(false)
			} else if s.ownsLogger {
				s.Logger.Close()
			}
		}
		if !backgroundStarted {
			s.releaseSync115ScanMaps()
		}
		s.releaseScope()
		s.Cancel()
	}()
	defer func() {
		if resultErr != nil && !s.generationSaved {
			resultErr = s.failSync(resultErr)
		}
	}()
	if s.IsFile {
		return errors.New("单文件手动同步已迁入 STRM 生成管道，不支持经批量同步器执行")
	}
	if err := s.acquireScope(); err != nil {
		return err
	}
	if s.Account.SourceType == models.SourceType115 && !s.IsExcludePath(s.SourcePath) {
		if err := s.prepare115SyncRoot(); err != nil {
			return err
		}
	}
	// 等到目录空闲后再暂停传输，等待期间不影响上一轮任务。
	suspendScope := s.transferSuspendScope()
	resumeDownload := transfer.SuspendDownloadQueueScope(suspendScope)
	resumeUpload := transfer.SuspendUploadQueueScope(suspendScope)
	defer resumeDownload()
	defer resumeUpload()
	atomic.StoreInt64(&s.NewMeta, 0)
	atomic.StoreInt64(&s.NewStrm, 0)
	atomic.StoreInt64(&s.NewUpload, 0)
	atomic.StoreInt64(&s.TotalFile, 0)
	s.Logger.Infof("本次同步的入口目录：%s，目标目录：%s", s.SourcePath, s.TargetPath)
	s.logEffectiveStrmConfig()
	s.Logger.Debugf("本次同步使用的 STRM 配置%+v", s.Config)
	if err := s.startSync(); err != nil {
		return err
	}
	if s.Account.SourceType != models.SourceType115 || s.IsExcludePath(s.SourcePath) {
		if err := s.prepareSyncExclusions(); err != nil {
			return err
		}
	}
	if s.IsExcludePath(s.SourcePath) {
		s.Logger.Infof("同步入口 %s 命中排除规则，跳过", s.SourcePath)
	} else {
		newPathId, err := s.SyncDriver.GetPathIdByPath(s.Context, s.SourcePath)
		if err != nil {
			return err
		}
		if newPathId != s.SourcePathId {
			// 路径是同步入口的权威来源，ID 只是缓存。两者不一致往往意味着入口路径本身传错，
			// 覆盖后会扫描另一个目录，必须留下线索。
			s.Logger.Warnf("远端路径 %s 反查到的入口 ID 与任务携带的 ID 不一致，改用反查结果：%s => %s", s.SourcePath, s.SourcePathId, newPathId)
			s.SourcePathId = newPathId
		}
		if !s.checkPathExists(s.TargetPath) {
			reason := fmt.Sprintf("目标路径 %s 不存在", s.TargetPath)
			return errors.New(reason)
		}
		// 创建本地根目录
		localBaseDir := s.GetLocalBaseDir()
		if !s.checkPathExists(localBaseDir) {
			if err := os.MkdirAll(localBaseDir, 0777); err != nil {
				reason := fmt.Sprintf("创建本地根目录失败：%s，%v", localBaseDir, err)
				return errors.New(reason)
			}
		}
		switch s.Account.SourceType {
		case models.SourceType115:
			s.Start115Sync()
		case models.SourceTypeBaiduPan:
			s.StartBaiduPanSync()
		default:
			// 其他来源走一套逻辑
			s.StartOther()
		}
		s.Logger.Debug("完成所有路径和文件的处理，检查是否有错误发生")
		select {
		case <-s.Context.Done():
			return fmt.Errorf("同步任务被取消：%w", s.Context.Err())
		case err := <-s.PathErrChan:
			return fmt.Errorf("路径队列处理失败：%w", err)
		default:
		}
		// 开始添加需要下载的文件到下载队列
		s.Logger.Debug("开始将要下载的任务添加到下载队列")
		if err := s.AddDownloadTaskFromMemCache(); err != nil {
			return err
		}
		if err := s.prepareCleanupProtection(); err != nil {
			return err
		}
		s.Logger.Infof("开始比对本地目录并清理多余文件")
		if err := s.compareLocalFilesWithTempTable(); err != nil {
			return err
		}
	}
	if err := s.completeSync(); err != nil {
		return err
	}
	s.startBackground(!s.TmpSyncPath)
	backgroundStarted = true
	s.releaseSync115ScanMaps()
	_, outcomeErr := s.scanOutcome()
	return outcomeErr
}

func (s *SyncStrm) recordEmbyRefreshTarget(syncFile *models.SyncFile) {
	if s == nil || syncFile == nil {
		return
	}
	s.refreshScopesOnce.Do(func() {
		var err error
		s.refreshScopes, err = models.ResolveMediaLibraryRefreshTargets(nil)
		if err != nil {
			effectiveSyncLogger().Warnf("读取媒体刷新连接失败：%v", err)
		}
	})
	for _, scope := range s.refreshScopes {
		target, err := models.ResolveMediaLibraryRefreshTarget(scope.MediaServerType, syncFile)
		if err != nil {
			effectiveSyncLogger().Warnf("解析媒体刷新目标失败：%v", err)
			target = models.EmbyRefreshTarget{TargetType: models.EmbyRefreshTargetTypeLibrary}
		}
		if target.ServerID != "" && target.ServerID != scope.ServerID {
			effectiveSyncLogger().Warn("媒体刷新目标所属服务器已变更，跳过旧目标")
			continue
		}
		target.MediaServerType, target.ServerID = scope.MediaServerType, scope.ServerID
		s.ensureRefreshCollector().AddTarget(syncFile.SyncPathId, syncFile.LocalFilePath, target)
	}
}

func (s *SyncStrm) appendEmbyRefreshTarget(target models.EmbyRefreshTarget) {
	if s == nil {
		return
	}
	s.ensureRefreshCollector().AddTarget(s.SyncPathId, target.LocalPath, target)
}

func (s *SyncStrm) drainEmbyRefreshTargets() []models.EmbyRefreshTarget {
	if s == nil {
		return nil
	}
	s.embyRefreshTargetsMu.Lock()
	collector := s.refreshCollector
	s.embyRefreshTargetsMu.Unlock()
	if collector == nil {
		return nil
	}
	groups := collector.Drain()
	var targets []models.EmbyRefreshTarget
	for _, group := range groups {
		targets = append(targets, group.Targets...)
	}
	return targets
}

func shouldRequestEmbyLibraryRefresh(newMeta, newStrm int64) bool {
	return newMeta > 0 || newStrm > 0
}

// 处理网盘文件，生成 STRM 或添加下载任务
func (s *SyncStrm) processNetFile(file *SyncFileCache) error {
	// 1. 检查对应的本地文件是否存在
	// s.Logger.Infof("正在处理网盘文件 %s => %s", file.FileId, file.FileName)
	localFilePath := file.GetLocalFilePath(s.TargetPath, s.SourcePath)
	if s.isExcludedFile(file) || s.localPathExcluded(localFilePath) {
		s.Logger.Debugf("文件 %s 命中排除规则，跳过", file.GetFullRemotePath())
		s.recordFileSkipped(file)
		return nil
	}
	if file.SourceType == models.SourceType115 && file.FileType != cloudtypes.TypeDir && file.local115Parent != "" {
		file.trusted115Path = true
		file.excluded115Path = false
		file.Paths = nil
	}
	if s.scopeRelease != nil {
		if err := ensureGeneratedStrmPathWithinResolvedRoot(s.scopeLocalRoot, localFilePath); err != nil {
			return err
		}
	}
	s.Logger.Debugf("本地文件和网盘对照路径：本地=%q，文件 ID=%q，远程=%q", localFilePath, file.GetFileId(), file.GetFullRemotePath())
	// 先确认账本可读（每轮同步仅校验一次，避免逐文件重复发送无用单行查询）；旧路径保留到新文件成功及完整清理阶段。
	if err := s.ensureSyncLedgerReadable(); err != nil {
		return err
	}
	if file.IsVideo {
		// s.Logger.Infof("正在处理视频文件 %s", file.FileId)
		if strings.Contains(file.Path, "**") && !file.has115PathIdentity() {
			s.Logger.Debugf("文件 ID %s 所在目录 %s 包含 ** 号，跳过生成 STRM", file.FileId, file.Path)
			s.recordFileSkipped(file)
			return nil
		}
		return s.ProcessStrmFile(file)
	}
	// 再处理元数据文件
	if file.IsMeta {
		if !helpers.PathExists(localFilePath) {
			// 如果文件不存在，则判断是否需要下载，使用 STRM 设置
			if s.Config.EnableDownloadMeta == 1 {
				// 检查目录是否符合规则
				if strings.Contains(file.Path, "**") && !file.has115PathIdentity() {
					s.Logger.Debugf("文件 ID %s 所在目录 %s 包含 ** 号，跳过下载", file.FileId, file.Path)
					s.recordFileSkipped(file)
					return nil
				}
				// 允许下载，添加到下载列表
				s.AddDownloadTaskTemp(file)
				// err := models.AddDownloadTaskFromSyncFile(file)

			}
		}
		return nil
	}
	return nil
}

// 添加下载任务（不实际添加，先记录起来，任务完成后，统一处理）
func (s *SyncStrm) AddDownloadTaskTemp(file *SyncFileCache) {
	file.NeedDownload = true
	// 生成下载索引
	s.memSyncCache.InsertDownloadIndex(file)
}

func (s *SyncStrm) addMetaDownloadTask(file *models.SyncFile, baseline ...string) error {
	if s != nil && s.TmpSyncPath && file != nil {
		copied := *file
		copied.SyncPathId = 0
		file = &copied
	}
	if err := models.AddDownloadTaskFromSyncFile(file, baseline...); err != nil {
		if errors.Is(err, models.ErrActiveDownloadTaskExists) {
			return nil
		}
		return err
	}
	s.recordEmbyRefreshTarget(file)
	atomic.AddInt64(&s.NewMeta, 1)
	s.PublishProgress(false)
	return nil
}

// 遍历同步缓存，添加下载任务
// 先提取下载队列中未完成的任务，再遍历内存同步缓存，把需要下载且未在队列中的文件加入下载队列
func (s *SyncStrm) AddDownloadTaskFromMemCache() error {
	existingDownloads, err := s.pendingDownloadFileIDs()
	if err != nil {
		return fatalSyncError(err)
	}
	// 先在读锁下抓取待下载条目快照，随即释放锁再执行排重判断与数据库写入。
	s.memSyncCache.mu.RLock()
	files := make([]*SyncFileCache, 0, len(s.memSyncCache.downloadIndex))
	for _, file := range s.memSyncCache.downloadIndex {
		files = append(files, file)
	}
	s.memSyncCache.mu.RUnlock()

	for _, file := range files {
		if s.isExcludedFile(file) || s.localPathExcluded(file.GetLocalFilePath(s.TargetPath, s.SourcePath)) {
			s.recordFileSkipped(file)
			continue
		}
		if _, exists := existingDownloads[file.GetPickCode(s.Account.BaseUrl)]; exists {
			// 已经存在下载任务，跳过
			continue
		}
		// 添加下载任务
		if err := s.addMetaDownloadTask(file.GetSyncFile(s, s.Account.BaseUrl)); err != nil {
			s.recordFileFailure(file, err)
			return fatalSyncError(err)
		}
		s.Logger.Debugf("添加下载任务成功：%s => %s", file.Path+"/"+file.FileName, file.GetLocalFilePath(s.TargetPath, s.SourcePath))
	}
	return nil
}

func (s *SyncStrm) pendingDownloadFileIDs() (map[string]bool, error) {
	existingDownloads := make(map[string]bool)
	if s == nil || s.Account == nil || s.TmpSyncPath || s.SyncPathId == 0 {
		// 临时同步需要按每个文件的本地目标去重，由 AddDownloadTaskFromSyncFile 处理。
		return existingDownloads, nil
	}
	source := models.DownloadSourceStrm
	if s.Account.SourceType == models.SourceTypeLocal {
		source = models.DownloadSourceLocalFile
	}
	offset := 0
	limit := 1000
	type existDownloadTask struct {
		SourceType        models.SourceType `json:"source_type"`
		RemoteFileId      string            `json:"remote_file_id"`
		RemotePickCode    string            `json:"remote_pick_code"`
		RemoteDownloadUrl string            `json:"remote_download_url"`
		LocalSourcePath   string            `json:"local_source_path"`
	}
	for {
		var batch []existDownloadTask
		err := db.Db.WithContext(s.Context).Model(models.DbDownloadTask{}).Select("source_type, remote_file_id, remote_pick_code, remote_download_url, local_source_path").Where("source = ? AND source_type = ? AND account_id = ? AND sync_path_id = ? AND status IN ?", source, s.Account.SourceType, s.Account.ID, s.SyncPathId, []int{int(models.DownloadStatusPending), int(models.DownloadStatusDownloading)}).
			Offset(offset).Limit(limit).Order("id ASC").Find(&batch).Error
		if err != nil {
			s.Logger.Errorf("获取未完成的下载任务失败：%v", err)
			return nil, err
		}
		for _, item := range batch {
			switch item.SourceType {
			case models.SourceType115:
				pickCode := item.RemotePickCode
				if pickCode == "" {
					pickCode = item.RemoteFileId
				}
				existingDownloads[pickCode] = true
			case models.SourceTypeOpenList:
				existingDownloads[item.RemoteDownloadUrl] = true
			case models.SourceTypeLocal:
				existingDownloads[item.LocalSourcePath] = true
			default:
				existingDownloads[item.RemoteFileId] = true
			}
		}
		if len(batch) == 0 || len(batch) < limit {
			break
		}
		offset += limit
	}
	return existingDownloads, nil
}

// 对比本地文件和临时表中的文件
func (s *SyncStrm) compareLocalFilesWithTempTable() error {
	if err := s.prepareSyncExclusions(); err != nil {
		return err
	}
	if err := s.updateSyncSubStatus(models.SyncSubStatusProcessLocalFileList); err != nil {
		return err
	}
	select {
	case <-s.Context.Done():
		s.Logger.Info("比对本地目录已取消")
		return s.Context.Err()
	default:
		rootPath := s.GetLocalBaseDir()

		s.Logger.Debugf("开始对比本地文件和同步缓存中的文件，根目录：%s", rootPath)
		if !s.Config.DelEmptyLocalDir {
			s.Logger.Info("本轮未启用空目录删除")
		}
		if s.missingCleanupReason != "" {
			s.Logger.Infof("本轮跳过缺项清理，原因：%s", s.missingCleanupReason)
		}
		var metadataDownloadDisabled, metadataKept int
		defer func() {
			if metadataDownloadDisabled+metadataKept > 0 {
				s.Logger.Infof("本地元数据跳过统计：关闭元数据下载=%d，配置为保留=%d", metadataDownloadDisabled, metadataKept)
			}
		}()
		// 对比本地文件和临时表中的文件
		s.scanMu.Lock()
		s.cleanupStarted = true
		s.scanMu.Unlock()
		var localDirs []string
		var removedFileParents map[string]bool
		if s.Config.DelEmptyLocalDir && s.missingCleanupReason == "" {
			removedFileParents = make(map[string]bool)
		}
		var missingVideos map[string]string
		if s.Config.EnableDownloadMeta != 0 && s.Config.NetNotFoundFileAction == models.SyncTreeItemMetaActionUpload && s.missingCleanupReason == "" {
			missingVideos = make(map[string]string)
		}
		walkErr := filepath.Walk(rootPath, func(path string, info os.FileInfo, err error) error {
			path = filepath.ToSlash(path)
			select {
			case <-s.Context.Done():
				return s.Context.Err()
			default:
				if s.localPathExcluded(path) {
					s.Logger.Debugf("本地路径 %s 命中排除规则，跳过", path)
					if info != nil && info.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if err != nil {
					s.recordScanFailure(s.remotePathForLocal(path), err)
					return nil
				}
				if s.cleanupProtected(path, false) {
					// 祖先仍继续遍历，完整兄弟目录保留独立清理资格。
					return nil
				}
				// 不处理目录（只处理文件）
				if path == "." || strings.Contains(path, ".verysync") || strings.Contains(path, ".deletedByTMM") {
					// 跳过根目录本身
					// 跳过微力同步和 TMM 的临时目录中的文件
					s.Logger.Debugf("跳过文件 %s，错误：%v", path, err)
					return nil
				}
				if s.Account.SourceType == models.SourceType115 {
					remotePath, relErr := filepath.Rel(s.TargetPath, path)
					if relErr == nil && cloudtypes.IsV115PlaybackPath(remotePath) {
						if info.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
				}
				if info.IsDir() {
					if missingVideos != nil {
						if err := s.collectMissingLocalVideos(path, missingVideos); err != nil {
							s.recordScanFailure(s.remotePathForLocal(path), err)
							return filepath.SkipDir
						}
					}
					if err := s.confirm115LocalUploadParent(path); err != nil {
						s.recordScanFailure(s.remotePathForLocal(path), err)
						if isFatalSyncError(err) {
							return err
						}
						return nil
					}
					if s.cleanupProtected(path, true) {
						return nil
					}
					if s.Config.DelEmptyLocalDir && s.missingCleanupReason == "" && !s.isProtectedLocalRootDir(path) {
						localDirs = append(localDirs, path)
					} else {
						s.Logger.Debugf("当前设置不允许删除空目录或为同步根目录，跳过本地目录 %s", path)
					}
					return nil
				}
				ext := filepath.Ext(info.Name())
				isVideo := ext == ".strm"
				isMeta := s.IsValidMetaExt(info.Name())
				if isMeta && s.Config.EnableDownloadMeta == 0 {
					// 如果是元数据文件且设置为不下载，则跳过检查（代表着不上传）
					metadataDownloadDisabled++
					s.Logger.Debugf("本地元数据文件 %s 由于关闭了元数据下载所以不需要处理", info.Name())
					return nil
				}
				if !isVideo && !isMeta {
					// 非视频文件和元数据文件，跳过
					s.Logger.Debugf("本地文件 %s 既不是 STRM 文件也不是元数据文件，跳过", path)
					return nil
				}
				if s.scopeRelease != nil {
					if err := ensureGeneratedStrmPathWithinResolvedRoot(s.scopeLocalRoot, path); err != nil {
						s.recordLocalFileFailure(path, err)
						return nil
					}
				}
				// 检查文件在临时表是否存在
				existsFile, err := s.memSyncCache.GetByLocalPath(path)
				if err != nil {
					s.Logger.Warnf("查询同步缓存失败 %s：%v", path, err)
				}
				if existsFile == nil {
					s.Logger.Debugf("本地文件对比完成：local_path=%s，网盘文件存在：否", path)
				} else {
					s.Logger.Debugf("本地文件对比完成：local_path=%s，网盘文件存在：是，file_id=%s，remote_path=%s", path, existsFile.GetFileId(), existsFile.GetFullRemotePath())
					s.Logger.Debugf("网盘文件详细信息：%+v", *existsFile)
				}
				if existsFile == nil && s.missingCleanupReason != "" {
					return nil
				}
				if isVideo {
					// STRM 文件，检查文件在临时表是否存在，不存在需要删除临时文件
					if existsFile != nil {
						s.Logger.Debugf("本地 STRM 已对应网盘文件，跳过处理：local_path=%s，file_id=%s，remote_path=%s", path, existsFile.GetFileId(), existsFile.GetFullRemotePath())
						return nil
					}
					s.Logger.Infof("本地 STRM 对应的网盘文件不存在，准备删除：local_path=%s", path)
					if err := s.removeLocalFile(path, removedFileParents); err != nil {
						s.Logger.Warnf("删除本地 STRM 文件失败：local_path=%s，错误=%v", path, err)
						s.recordLocalFileFailure(path, err)
					}
					return nil
				}
				if isMeta {
					// 如果选择忽略，则跳过
					if s.Config.NetNotFoundFileAction == models.SyncTreeItemMetaActionKeep {
						metadataKept++
						s.Logger.Debugf("本地元数据文件 %s 由于设置为保留所以不需要处理", path)
						return nil
					}
					// 如果选择删除，则检查是否存在，不存在则删除
					if s.Config.NetNotFoundFileAction == models.SyncTreeItemMetaActionDelete && existsFile == nil {
						if err := s.removeLocalFile(path, removedFileParents); err != nil {
							s.Logger.Warnf("删除本地元数据文件失败：local_path=%s，错误=%v", path, err)
							s.recordLocalFileFailure(path, err)
						}
						return nil
					}
					// 如果允许上传，则检查是否需要上传（文件在网盘不存在）
					if s.Config.NetNotFoundFileAction == models.SyncTreeItemMetaActionUpload && existsFile == nil {
						// 检查 dbupload 表中是否已经有对应的上传任务
						canUpload, err := models.CheckCanUploadByLocalPath(s.Context, models.UploadSourceStrm, path)
						if err != nil {
							s.Logger.Warnf("查询本地元数据上传任务失败：local_path=%s，错误=%v", path, err)
							s.recordLocalFileFailure(path, err)
							return fatalSyncError(err)
						}
						if !canUpload {
							s.Logger.Debugf("本地元数据文件 %s 由于存在上传任务所以不需要处理", path)
							return nil
						}
						if owner := s.missingMetadataVideoOwner(path, missingVideos); owner != "" {
							if s.cleanupProtected(owner, false) {
								return nil
							}
							if s.scopeRelease != nil {
								if err := ensureGeneratedStrmPathWithinResolvedRoot(s.scopeLocalRoot, owner); err != nil {
									s.recordLocalFileFailure(owner, err)
									return nil
								}
							}
							s.Logger.Infof("对应视频已失效，清理本地专属元数据：video_path=%s，local_path=%s", owner, path)
							if err := s.removeLocalFile(path, removedFileParents); err != nil {
								s.Logger.Warnf("删除本地专属元数据失败：local_path=%s，错误=%v", path, err)
								s.recordLocalFileFailure(path, err)
							}
							return nil
						}
						localRootKey := strmTargetKey(normalizedScanPath(s.GetLocalBaseDir()))
						// 添加上传任务
						// 检查文件是否可以上传
						// 普通元数据文件需要父目录存在才可以上传，允许上传目录下的文件需要循环创建目录上传
						parentDir := filepath.Dir(path)
						parentName := filepath.Base(parentDir)
						if parentDir != "" {
							parentDir = filepath.ToSlash(parentDir)
						}
						parentIsRoot := strmTargetKey(normalizedScanPath(parentDir)) == localRootKey
						isAllowedUploadDir := slices.Contains(uploadDirNames, strings.ToLower(parentName))
						// 检查父目录是否在网盘存在
						existsPath, _ := s.memSyncCache.GetByLocalPath(parentDir)
						// 先处理不能上传的缺失目录，确认可上传后再准备任务。
						if existsPath == nil && !parentIsRoot {
							if isAllowedUploadDir && s.Account.SourceType == models.SourceType115 {
								isAllowedUploadDir, err = s.confirm115UploadHost(parentDir)
								if err != nil {
									s.recordScanFailure(s.remotePathForLocal(parentDir), err)
									if isFatalSyncError(err) {
										return err
									}
									return nil
								}
							}
							if !isAllowedUploadDir {
								s.Logger.Debugf("父目录 %s 不存在网盘，进入删除流程：%s", parentDir, path)
								if err := s.removeLocalFile(path, removedFileParents); err != nil {
									s.Logger.Warnf("删除本地元数据文件失败：local_path=%s，错误=%v", path, err)
									s.recordLocalFileFailure(path, err)
								}
								return nil
							}
						}
						var parentPathId, remotePath string
						s.Logger.Debugf("准备上传本地元数据文件 %s，父目录：%s", path, parentDir)
						if existsPath == nil && !parentIsRoot {
							// 递归创建目录，调用对应的 driver
							parentPathId, remotePath, err = s.SyncDriver.CreateDirRecursively(s.Context, parentDir)
							if err != nil {
								s.Logger.Errorf("创建目录 %s 失败：错误类型=%T", parentDir, err)
								s.recordLocalFileFailure(path, err)
								if isFatalSyncError(err) {
									return err
								}
								return nil
							}
						} else {
							if parentIsRoot {
								parentPathId = s.SourcePathId
								remotePath = s.SourcePath
							} else {
								parentPathId = existsPath.GetFileId()
								remotePath = existsPath.GetFullRemotePath()
							}
						}
						// 加入上传队列
						remoteName := info.Name()
						if s.Account.SourceType == models.SourceType115 {
							remoteName = s.remote115UploadName(path)
						}
						if s.Account.SourceType == models.SourceTypeLocal && s.SourcePath != "" {
							targetRemotePath := filepath.Join(remotePath, remoteName)
							if err := ensureLocalSourcePathWithinRoot(s.SourcePath, targetRemotePath); err != nil {
								s.Logger.Warnf("跳过回写源根目录外本地元数据：local_path=%s，target=%s，错误=%v", path, targetRemotePath, err)
								s.recordLocalFileFailure(path, err)
								return nil
							}
						}
						db115File := &models.SyncFile{
							AccountId:     s.Account.ID,
							SyncPathId:    s.persistedSyncPathID(),
							SourceType:    s.Account.SourceType,
							FileType:      cloudtypes.TypeFile,
							FileId:        "", // 上传前 FileId 为空
							ParentId:      parentPathId,
							FileName:      remoteName,
							RemoteDirPath: remotePath,
							FileSize:      info.Size(),
							ModifiedAt:    info.ModTime().UTC().UnixMilli(),
							IsMeta:        isMeta,
							IsVideo:       isVideo,
							LocalFilePath: path,
						}
						s.Logger.Debugf("准备添加上传任务，路径检查：文件 ID=%s，路径=%s，文件名=%s", db115File.FileId, db115File.RemoteDirPath, db115File.FileName)
						if err := models.AddUploadTaskFromSyncFile(db115File); err != nil {
							s.Logger.Warnf("添加本地元数据上传任务失败：local_path=%s，remote_path=%s，错误=%v", db115File.LocalFilePath, db115File.RemoteDirPath, err)
							s.recordLocalFileFailure(path, err)
							return fatalSyncError(err)
						}
						atomic.AddInt64(&s.NewUpload, 1)
						s.PublishProgress(false)
						return nil
					}
					// 网盘存在且设置为上传，需要检查本地是不是比网盘新，如果是的话，需要删除网盘文件并将本地文件上传
					if existsFile != nil && s.Config.CheckMetaMtime == 1 {
						localMTime := info.ModTime().UTC().UnixMilli()
						if s.Config.EnableDownloadMeta == 1 && !helpers.SameSecondUnixMilli(localMTime, existsFile.MTime) {
							active, err := s.hasActiveMetadataReplacement(path)
							if err != nil {
								return fatalSyncError(err)
							}
							if active {
								return nil
							}
						}
						switch s.decideMetadataMtimeAction(path, info, existsFile) {
						case metadataMtimeActionAlign:
							s.alignMetadataMtime(path, existsFile.MTime)
							return nil
						case metadataMtimeActionSkipChanged:
							return nil
						case metadataMtimeActionDownload:
							s.Logger.Debugf("本地元数据文件 %s 由于修改时间比网盘旧 %d < %d 所以需要重新下载", path, localMTime, existsFile.MTime)
							baseline, err := mediautil.MetadataFingerprint(path)
							if err != nil {
								s.recordLocalFileFailure(path, err)
								return nil
							}
							current, err := os.Stat(path)
							if err != nil || current.Size() != info.Size() || !current.ModTime().Equal(info.ModTime()) {
								s.recordLocalFileFailure(path, fmt.Errorf("元数据在扫描期间发生变化：%s", path))
								return nil
							}
							if err := s.addMetaDownloadTask(existsFile.GetSyncFile(s, s.Account.BaseUrl), baseline); err != nil {
								s.Logger.Warnf("添加元数据重新下载任务失败：%v", err)
								s.recordLocalFileFailure(path, err)
								return fatalSyncError(err)
							}
							return nil
						case metadataMtimeActionUpload:
							// 本地比网盘新，先确认本地与远端目标均无活跃上传任务，再删除网盘旧文件并上传新文件。
							canUpload, err := models.CheckCanUploadByLocalPath(s.Context, models.UploadSourceStrm, path)
							if err != nil {
								s.Logger.Warnf("查询本地元数据上传任务失败：local_path=%s，错误=%v", path, err)
								s.recordLocalFileFailure(path, err)
								return fatalSyncError(err)
							}
							if !canUpload {
								s.Logger.Debugf("本地元数据文件 %s 已存在活跃上传任务，跳过覆盖上传", path)
								return nil
							}
							uploadFile := existsFile.GetSyncFile(s, s.Account.BaseUrl)
							uploadFile.SyncPathId = s.persistedSyncPathID()
							activeTarget, err := models.FindActiveUploadTaskForSyncFile(s.Context, uploadFile)
							if err != nil {
								s.Logger.Warnf("查询远端元数据活跃上传任务失败：local_path=%s，file_id=%s，错误=%v", path, existsFile.GetFileId(), err)
								s.recordLocalFileFailure(path, err)
								return fatalSyncError(err)
							}
							if activeTarget != nil {
								s.Logger.Debugf("远端元数据目标已存在活跃上传任务（ID=%d），跳过删除旧文件：local_path=%s，file_id=%s", activeTarget.ID, path, existsFile.GetFileId())
								return nil
							}
							s.Logger.Debugf("本地元数据文件 %s 由于修改时间比网盘新 %d > %d 所以需要上传", path, localMTime, existsFile.MTime)
							// 1. 删除网盘旧文件
							err = s.SyncDriver.DeleteFile(s.Context, existsFile.ParentId, []string{existsFile.GetFileId()})
							if err != nil {
								s.Logger.Errorf("删除网盘旧文件 %s 失败：错误类型=%T", existsFile.GetFileId(), err)
								s.recordLocalFileFailure(path, err)
								if isFatalSyncError(err) {
									return err
								}
								return nil
							}
							// 2. 添加上传任务
							if err := models.AddUploadTaskFromSyncFile(uploadFile); err != nil {
								s.Logger.Warnf("添加元数据上传任务失败：local_path=%s，file_id=%s，错误=%v", path, existsFile.GetFileId(), err)
								s.recordLocalFileFailure(path, err)
								return fatalSyncError(err)
							}
							atomic.AddInt64(&s.NewUpload, 1)
							s.PublishProgress(false)

							// 3. 删除数据库记录（下次同步时会将新上传的文件插入数据库）
							s.memSyncCache.DeleteByFileId(existsFile.GetFileId())
							return nil
						}
					}
				}
			}
			return nil
		})
		if walkErr != nil {
			return walkErr
		}
		return s.removeEmptyLocalDirs(localDirs, removedFileParents)
	}
}

func (s *SyncStrm) decideMetadataMtimeAction(path string, info os.FileInfo, remote *SyncFileCache) metadataMtimeAction {
	if info == nil || remote == nil {
		return metadataMtimeActionNone
	}

	localMtime := info.ModTime().UTC().UnixMilli()
	if helpers.SameSecondUnixMilli(localMtime, remote.MTime) {
		return metadataMtimeActionNone
	}

	contentMatches, localStable := s.metadataContentMatches(path, info, remote)
	if !localStable {
		return metadataMtimeActionSkipChanged
	}
	if contentMatches {
		return metadataMtimeActionAlign
	}
	if localMtime < remote.MTime {
		return metadataMtimeActionDownload
	}
	if localMtime > remote.MTime && s.Config.NetNotFoundFileAction == models.SyncTreeItemMetaActionUpload {
		return metadataMtimeActionUpload
	}
	return metadataMtimeActionNone
}

func (s *SyncStrm) metadataContentMatches(path string, info os.FileInfo, remote *SyncFileCache) (bool, bool) {
	if info.Size() != remote.FileSize || strings.TrimSpace(remote.Sha1) == "" {
		return false, true
	}

	initialSize := info.Size()
	initialMtime := info.ModTime().UnixNano()
	localSHA1, err := calculateMetadataFileSHA1(path)
	if err != nil {
		s.Logger.Warnf("计算本地元数据文件 SHA1 失败，将按修改时间处理：%s，错误：%v", path, err)
		return false, true
	}
	currentInfo, err := os.Stat(path)
	if err != nil {
		s.Logger.Warnf("复核本地元数据文件失败，将按修改时间处理：%s，错误：%v", path, err)
		return false, true
	}
	if currentInfo.Size() != initialSize || currentInfo.ModTime().UnixNano() != initialMtime {
		s.Logger.Warnf("本地元数据文件在 SHA1 计算期间发生变化，跳过本轮处理：%s", path)
		return false, false
	}
	return strings.EqualFold(localSHA1, remote.Sha1), true
}

func (s *SyncStrm) alignMetadataMtime(path string, remoteMtime int64) {
	if remoteMtime <= 0 {
		return
	}
	mtime := time.UnixMilli(remoteMtime)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		s.Logger.Warnf("对齐本地元数据文件修改时间失败：%s，错误：%v", path, err)
		return
	}
	s.Logger.Debugf("本地元数据文件内容与网盘一致，已对齐修改时间：%s => %d", path, remoteMtime)
}

// RunLedgerDiff 使用给定内存缓存执行一次同步文件账本差异持久化，供上层跨包集成测试复用。
func (s *SyncStrm) RunLedgerDiff(cache *MemorySyncCache) error {
	s.memSyncCache = cache
	return s.handleTempTableDiff()
}
