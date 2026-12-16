package syncstrm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"qmediasync/internal/cloud/baidupan"
	v115open "qmediasync/internal/cloud/v115/openapi"
	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/mediautil"
	"qmediasync/internal/models"
	directoryupload "qmediasync/internal/strm/upload"
	syncscope "qmediasync/internal/syncscope"
)

var errOldStrmCleanupFailed = errors.New("旧 STRM 清理失败")

const (
	strmGenerationWorkerInterval = 5 * time.Second
	strmGenerationWorkerBatch    = 5
)

var cleanupSourceAfterStrmSuccess = directoryupload.CleanupSourceAfterStrmSuccess

var strmGenerationWorkerState = struct {
	mu       sync.RWMutex
	cancel   context.CancelFunc
	running  bool
	stopping bool
	wg       sync.WaitGroup
	pipeline *StrmGenerationPipeline
	notifyCh chan struct{}
}{}

var strmGenerationParentRefreshLocks = NewNormalizedPathLockTable()

// StrmGenerationInput 是单文件 STRM 生成输入。
type StrmGenerationInput struct {
	Task *models.StrmGenerationTask
}

// StrmGenerationResult 描述单文件 STRM 生成结果。
type StrmGenerationResult struct {
	SkipReason       string
	SyncFile         *models.SyncFile
	Changed          bool
	NewMeta          int
	RefreshTargets   []models.EmbyRefreshTarget
	RefreshSubmitted bool
}

// StrmGenerationService 复用唯一 STRM 纯核心与存储驱动完成单文件/目录/删除/未绑定 STRM 后处理。
type StrmGenerationService struct {
	buildSyncer               func(*models.SyncPath, *models.Account, *SyncStrmConfig) (*SyncStrm, error)
	compareStrm               func(*SyncStrm, *SyncFileCache) int
	processStrmFile           func(*SyncStrm, *SyncFileCache) error
	resolveRefreshTargets     func(*models.SyncFile) ([]models.EmbyRefreshTarget, error)
	requestEmbyRefreshTargets func(uint, []models.EmbyRefreshTarget) error
	acquireRefreshSubmission  func(context.Context) (func(), error)
	detailByFileID            func(context.Context, *SyncStrm, string) (*SyncFileCache, error)
	detailByPath              func(context.Context, *SyncStrm, string) (*SyncFileCache, error)
	resolveStrmOwner          func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error)
}

// NewStrmGenerationService 创建 STRM 生成服务。
func NewStrmGenerationService() *StrmGenerationService {
	service := &StrmGenerationService{}
	service.buildSyncer = func(syncPath *models.SyncPath, account *models.Account, config *SyncStrmConfig) (*SyncStrm, error) {
		var syncer *SyncStrm
		if config == nil {
			syncer = NewSyncStrmForStrmGeneration(syncPath, account)
		} else {
			syncer = newSyncStrmWithConfig(syncPath, account, cloneGenerationConfig(*config), false)
		}
		if syncer == nil {
			return nil, errors.New("初始化 STRM 同步器失败")
		}
		return syncer, nil
	}
	service.compareStrm = func(syncer *SyncStrm, file *SyncFileCache) int {
		return syncer.CompareStrm(file)
	}
	service.processStrmFile = func(syncer *SyncStrm, file *SyncFileCache) error {
		return syncer.writeStrmFile(file)
	}
	service.resolveRefreshTargets = models.ResolveMediaLibraryRefreshTargets
	service.requestEmbyRefreshTargets = models.RequestMediaLibraryRefreshTargets
	service.acquireRefreshSubmission = acquireStrmGenerationRefreshSubmission
	service.detailByFileID = func(ctx context.Context, syncer *SyncStrm, fileID string) (*SyncFileCache, error) {
		if syncer == nil || syncer.SyncDriver == nil {
			return nil, errors.New("STRM 同步器未初始化远端驱动")
		}
		return syncer.SyncDriver.DetailByFileId(ctx, fileID)
	}
	service.detailByPath = func(ctx context.Context, syncer *SyncStrm, fullRemotePath string) (*SyncFileCache, error) {
		if syncer == nil || syncer.SyncDriver == nil {
			return nil, errors.New("STRM 同步器未初始化远端驱动")
		}
		if resolver, ok := syncer.SyncDriver.(PathDetailResolver); ok {
			return resolver.DetailByPath(ctx, fullRemotePath)
		}
		return syncer.SyncDriver.DetailByFileId(ctx, fullRemotePath)
	}
	service.resolveStrmOwner = resolveLatest115StrmOwnerWithDirectory
	return service
}

// Generate 为单个远端文件生成、更新或删除 STRM。
func (service *StrmGenerationService) Generate(ctx context.Context, input StrmGenerationInput) (*StrmGenerationResult, error) {
	return service.generate(ctx, input, nil, nil, nil)
}

func (service *StrmGenerationService) generate(ctx context.Context, input StrmGenerationInput, configs generationConfigs, blockers []*models.StrmGenerationTask, directories *generationDirectories) (*StrmGenerationResult, error) {
	if service == nil {
		service = NewStrmGenerationService()
	}
	task := input.Task
	if task == nil {
		return nil, errors.New("STRM 生成任务为空")
	}
	if task.TaskType == models.StrmGenerationTaskTypeFileDelete {
		return service.deleteGeneratedFile(ctx, task, configs, blockers)
	}
	if task.TaskType != "" && task.TaskType != models.StrmGenerationTaskTypeFile {
		return nil, fmt.Errorf("暂不支持的 STRM 生成任务类型：%s", task.TaskType)
	}
	if task.SyncPathId == 0 {
		if task.DirectoryUploadRuleId != nil && *task.DirectoryUploadRuleId > 0 {
			return service.generateUnbound(ctx, task)
		}
		if task.Source == models.StrmGenerationSourceManual {
			return service.generateManualFile(ctx, task)
		}
		return nil, errors.New("STRM 生成任务缺少同步目录")
	}

	if configs == nil {
		var err error
		configs, err = prepareGenerationConfigs(ctx, []*models.StrmGenerationTask{task})
		if err != nil {
			return nil, err
		}
	}

	syncPath, syncer, file, release, err := service.prepareGenerationFile(ctx, task, configs)
	if err != nil {
		return nil, err
	}
	defer release()
	if file.SourceType == models.SourceType115 && cloudtypes.IsV115PlaybackPath(file.GetFullRemotePath()) {
		return nil, fmt.Errorf("115 多端播放临时目录不参与 STRM 生成：%s", file.GetFullRemotePath())
	}
	if err := validateGeneratedFileScope(syncer, syncPath, file); err != nil {
		return nil, err
	}
	if err := checkGenerationDependencies(ctx, task, file, blockers); err != nil {
		return nil, err
	}
	if directories != nil {
		directories.observe(syncer, file)
	}
	if reason := syncer.generationSkipReason(file); reason != "" {
		return &StrmGenerationResult{SkipReason: reason}, nil
	}
	isWebhookFile := task.Source == models.StrmGenerationSourceWebhook && task.TaskType == models.StrmGenerationTaskTypeFile
	hasRule := task.DirectoryUploadRuleId != nil && *task.DirectoryUploadRuleId > 0
	requireExplicitRefresh := isWebhookFile || hasRule
	var refreshTargets []models.EmbyRefreshTarget
	var refreshResolutionErr error
	if (!requireExplicitRefresh || task.RefreshEmby) && file.IsVideo {
		// 在目标锁及文件副作用之前冻结身份；无变化时不提交刷新。
		refreshFile := file.GetSyncFile(syncer, syncer.Account.BaseUrl)
		if existing, err := findExistingGeneratedSyncFile(ctx, task.SyncPathId, file.GetFileId(), file.PickCode); err != nil {
			return nil, err
		} else if existing != nil {
			refreshFile.BaseModel = existing.BaseModel
		}
		refreshTargets, refreshResolutionErr = service.resolveRefreshTargets(refreshFile)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	directory := &generationDirectory{batch: directories}
	var preConflictIDs []string
	if file.IsVideo && file.SourceType == models.SourceType115 {
		var err error
		preConflictIDs, err = list115StrmTargetConflictIDs(ctx, syncer, file)
		if err != nil {
			return nil, err
		}
	}
	// 先在目标锁外完成可能触发远端 listFresh / DetailByFileId 的归属裁决，避免网络阻塞同桶其他目标。
	isStrmOwner, err := service.resolveStrmOwner(ctx, syncer, file, directory)
	if err != nil {
		return nil, err
	}
	var unlockTarget func()
	if file.IsVideo {
		unlockTarget = lockStrmTarget(file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath))
		defer func() {
			if unlockTarget != nil {
				unlockTarget()
			}
		}()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// 若锁前裁决期间有并发写入引入或移除冲突候选，则按最新账本复核一次归属。
		if file.SourceType == models.SourceType115 {
			postConflictIDs, err := list115StrmTargetConflictIDs(ctx, syncer, file)
			if err != nil {
				return nil, err
			}
			if !slices.Equal(preConflictIDs, postConflictIDs) {
				isStrmOwner, err = service.resolveStrmOwner(ctx, syncer, file, directory)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	existing, err := findExistingGeneratedSyncFile(ctx, task.SyncPathId, file.GetFileId(), file.PickCode)
	if err != nil {
		return nil, err
	}

	syncFile := file.GetSyncFile(syncer, syncer.Account.BaseUrl)
	if existing != nil {
		syncFile.BaseModel = existing.BaseModel
	}
	oldLocalPath := ""
	if existing != nil {
		oldLocalPath = existing.LocalFilePath
	}
	newLocalPath := syncFile.LocalFilePath

	changed := file.IsVideo && isStrmOwner && service.compareStrm(syncer, file) != 1
	if refreshResolutionErr != nil && changed {
		return nil, refreshResolutionErr
	}
	if changed {
		if err := service.processStrmFile(syncer, file); err != nil {
			return nil, fmt.Errorf("生成 STRM 文件失败：%w", err)
		}
	}
	if err := copyDirectoryUploadMetadata(syncer, task, file); err != nil {
		return nil, fmt.Errorf("复制目录监控元数据失败：%w", err)
	}

	if err := models.SaveSyncFilePosition(db.Db.WithContext(ctx), syncFile); err != nil {
		return nil, fmt.Errorf("保存 SyncFile 失败：%w", err)
	}
	// 先释放新路径目标锁，再执行目录缓存失效与旧路径清理（外层仍持有目录范围保护），避免持锁拉长与双向移动 AB-BA 死锁。
	if unlockTarget != nil {
		unlockTarget()
		unlockTarget = nil
	}
	if err := invalidateStale115DirCache(ctx, syncFile); err != nil && helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("清理失效 115 目录缓存失败：%v", err)
	}
	if file.IsVideo && existing != nil && oldLocalPath != "" && oldLocalPath != newLocalPath {
		if err := cleanupOldGeneratedStrm(ctx, oldStrmCleanupOptions{
			LocalBaseDir:    syncer.GetLocalBaseDir(),
			ScopeLocalRoot:  syncPath.ScopeLocalRoot,
			OldLocalPath:    oldLocalPath,
			NewLocalPath:    newLocalPath,
			SyncPathID:      task.SyncPathId,
			SourceType:      file.SourceType,
			Existing:        existing,
			Account:         syncer.Account,
			StrmBaseURL:     syncer.Config.StrmBaseUrl,
			StrmUrlNeedPath: syncer.Config.StrmUrlNeedPath,
		}); err != nil && helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("清理旧 STRM 文件失败：%v", err)
		}
	}
	newMeta := 0
	if isWebhookFile && task.DownloadMeta && file.IsVideo {
		newMeta, err = service.downloadMatchedMetadata(ctx, syncer, syncPath, file, directory, refreshResolutionErr)
		if err != nil {
			return nil, err
		}
	}
	result := &StrmGenerationResult{SyncFile: syncFile, Changed: changed, NewMeta: newMeta}
	shouldSubmitRefresh := (!requireExplicitRefresh && changed) ||
		(hasRule && !isWebhookFile && task.RefreshEmby && changed) ||
		(isWebhookFile && task.RefreshEmby && (changed || newMeta > 0))
	if shouldSubmitRefresh {
		result.RefreshTargets = refreshTargets
		if !isWebhookFile || task.ParentTaskId == 0 {
			remaining, err := service.submitEmbyRefreshTargets(ctx, syncFile.SyncPathId, result.RefreshTargets)
			if err != nil {
				result.RefreshTargets = remaining
				if task.ID > 0 {
					applyStrmGenerationResultToTask(task, result, true)
					// 文件已写入，调用取消也必须留下可恢复的刷新目标。
					if saveErr := task.MarkRefreshFinalizing(context.WithoutCancel(ctx), result.RefreshTargets, helpers.SafeLogError(err)); saveErr != nil {
						return result, errors.Join(err, saveErr)
					}
				}
				return result, fmt.Errorf("提交媒体库刷新任务失败：%w", err)
			}
			result.RefreshSubmitted = true
		}
	}
	return result, nil
}

// prepareGenerationFile 先等待相关文件保存完毕，再核对当前目录、账号和远端详情。
func (service *StrmGenerationService) prepareGenerationFile(ctx context.Context, task *models.StrmGenerationTask, configs generationConfigs) (*models.SyncPath, *SyncStrm, *SyncFileCache, func(), error) {
	fileID, pickCode := task.FileId, task.PickCode
	for {
		syncPath, release, err := models.AcquireSyncFileScope(ctx, task.SyncPathId, fileID, pickCode)
		if err != nil {
			return nil, nil, nil, nil, generationScopeError(ctx, task.SyncPathId, err)
		}
		account, err := loadStrmGenerationAccount(ctx, syncPath, task.AccountId)
		if err != nil {
			release()
			return nil, nil, nil, nil, err
		}
		syncer, err := service.buildGenerationSyncerForTask(ctx, syncPath, account, task, configs)
		if err != nil || syncer == nil {
			release()
			if err == nil {
				err = errors.New("STRM 同步器为空")
			}
			return nil, nil, nil, nil, err
		}
		closeSyncer := func() {
			if syncer.Cancel != nil {
				syncer.Cancel()
			}
			release()
		}
		file, err := service.buildFileCache(ctx, syncer, syncPath, account, task)
		if err != nil {
			closeSyncer()
			return nil, nil, nil, nil, err
		}
		if file.GetFileId() == fileID && file.PickCode == pickCode {
			return syncPath, syncer, file, closeSyncer, nil
		}
		covered, err := models.SyncFileScopeCovered(ctx, syncPath, file.GetFileId(), file.PickCode)
		if err != nil {
			closeSyncer()
			return nil, nil, nil, nil, err
		}
		if covered {
			// 身份补全没有扩大范围，原许可仍保护当前详情，不必重新请求。
			return syncPath, syncer, file, closeSyncer, nil
		}
		// 新身份带来未保护的旧位置，重新申请后刷新详情，避免使用等待前的信息。
		fileID, pickCode = file.GetFileId(), file.PickCode
		closeSyncer()
	}
}

func (service *StrmGenerationService) downloadMatchedMetadata(ctx context.Context, syncer *SyncStrm, syncPath *models.SyncPath, video *SyncFileCache, directory *generationDirectory, refreshErr error) (int, error) {
	if syncer == nil || syncer.SyncDriver == nil || video == nil || !video.IsVideo {
		return 0, nil
	}
	if video.ParentId == "" || video.Path == "" {
		return 0, nil
	}
	files, err := directory.list(ctx, syncer, video)
	if err != nil {
		return 0, fmt.Errorf("获取同目录元数据列表失败：%w", err)
	}

	wanted := matchedMetadataNames(video.FileName, syncer.Config.MetaExt)
	checked115Dirs := make(map[string]struct{}, 1)
	if video != nil && video.SourceType == models.SourceType115 && video.ParentId != "" && video.Path != "" {
		checked115Dirs[video.ParentId+"\x00"+normalizeStrmRemotePath(video.Path)] = struct{}{}
	}
	created := 0
	for _, item := range files {
		if item == nil || item.FileType == cloudtypes.TypeDir {
			continue
		}
		if !wanted[item.FileName] || !syncer.IsValidMetaExt(item.FileName) {
			continue
		}
		if item.SourceType == "" {
			item.SourceType = video.SourceType
		}
		if item.ParentId == "" {
			item.ParentId = video.ParentId
		}
		if item.Path == "" {
			item.Path = video.Path
		}
		item.IsVideo = false
		item.IsMeta = true
		if err := validateGeneratedFileScope(syncer, syncPath, item); err != nil {
			return created, err
		}
		if syncer.generationSkipReason(item) != "" {
			continue
		}

		baseURL := ""
		if syncer.Account != nil {
			baseURL = syncer.Account.BaseUrl
		}
		syncFile := item.GetSyncFile(syncer, baseURL)
		if helpers.PathExists(syncFile.LocalFilePath) {
			continue
		}
		if refreshErr != nil {
			// 已有 115 下载不产生新变化，无需本次解析成功才允许复用。
			if syncFile.SourceType == models.SourceType115 {
				var active int64
				if err := db.Db.WithContext(ctx).Model(&models.DbDownloadTask{}).
					Where("source = ? AND source_type = ? AND account_id = ? AND sync_path_id = ? AND remote_file_id = ?",
						models.DownloadSourceStrm, syncFile.SourceType, syncFile.AccountId, syncFile.SyncPathId, syncFile.FileId).
					Where("status IN ?", []models.DownloadStatus{models.DownloadStatusPending, models.DownloadStatusDownloading}).Count(&active).Error; err != nil {
					return created, errors.Join(refreshErr, err)
				}
				if active > 0 {
					continue
				}
			}
			return created, refreshErr
		}
		if err := models.SaveSyncFilePosition(db.Db.WithContext(ctx), syncFile); err != nil {
			return created, fmt.Errorf("保存元数据 SyncFile 失败：%w", err)
		}
		if syncFile.SourceType == models.SourceType115 && syncFile.ParentId != "" && syncFile.RemoteDirPath != "" {
			dirKey := syncFile.ParentId + "\x00" + normalizeStrmRemotePath(syncFile.RemoteDirPath)
			if _, seen := checked115Dirs[dirKey]; !seen {
				if err := invalidateStale115DirCache(ctx, syncFile); err != nil {
					if helpers.AppLogger != nil {
						helpers.AppLogger.Warnf("清理失效 115 目录缓存失败：%v", err)
					}
				} else {
					checked115Dirs[dirKey] = struct{}{}
				}
			}
		}
		if err := models.AddDownloadTaskFromSyncFile(syncFile); err != nil {
			if errors.Is(err, models.ErrActiveDownloadTaskExists) {
				continue
			}
			return created, err
		}
		created++
	}
	return created, nil
}

func matchedMetadataNames(videoName string, metaExt []string) map[string]bool {
	return MatchedMetadataNames(videoName, metaExt)
}

func copyDirectoryUploadMetadata(syncer *SyncStrm, task *models.StrmGenerationTask, file *SyncFileCache) error {
	if syncer == nil || task == nil || file == nil {
		return nil
	}
	if !file.IsMeta || file.IsVideo || task.UploadTaskId == 0 {
		return nil
	}

	var uploadTask models.DbUploadTask
	if err := db.Db.First(&uploadTask, task.UploadTaskId).Error; err != nil {
		return fmt.Errorf("读取上传任务失败：%w", err)
	}
	if uploadTask.Source != models.UploadSourceDirectoryMonitor {
		return nil
	}

	sourcePath := strings.TrimSpace(uploadTask.LocalFullPath)
	if sourcePath == "" {
		return errors.New("目录监控元数据缺少本地源文件路径")
	}
	sourcePath, err := filepath.Abs(sourcePath)
	if err != nil {
		return err
	}
	resolvedSource, err := filepath.EvalSymlinks(sourcePath)
	if err != nil {
		return fmt.Errorf("解析目录监控元数据源文件失败：%w", err)
	}
	// 只有链接源需要重新读取监控规则；普通文件保留历史任务的处理方式。
	validateLinkedSource := func() error {
		if sourcePath == resolvedSource {
			return nil
		}
		current, err := directoryupload.ResolveMetadataSource(&uploadTask)
		if err != nil {
			return err
		}
		current, err = filepath.Abs(current)
		if err != nil {
			return err
		}
		if current != resolvedSource {
			return fmt.Errorf("目录监控元数据源文件指向已变化：%s", sourcePath)
		}
		return nil
	}
	if err := validateLinkedSource(); err != nil {
		return err
	}
	targetPath := file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath)
	if targetPath == "" {
		return errors.New("目录监控元数据缺少 STRM 本地路径")
	}
	if filepath.Clean(sourcePath) == filepath.Clean(targetPath) {
		return fmt.Errorf("目录监控元数据源文件和 STRM 目标文件相同：%s", sourcePath)
	}

	info, err := os.Stat(sourcePath)
	if err != nil {
		return fmt.Errorf("读取目录监控元数据源文件信息失败：%w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("目录监控元数据源路径是目录：%s", sourcePath)
	}
	if err := validateDirectoryUploadMetadataSource(&uploadTask, info); err != nil {
		return err
	}

	baseline, err := mediautil.MetadataFingerprint(targetPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	mtime := uploadTask.LocalMtime
	if mtime == 0 {
		mtime = info.ModTime().UTC().UnixMilli()
	}
	if err := mediautil.CopyMetadataFile(sourcePath, targetPath, baseline, info.Size(), mtime, func(string) error {
		currentPath, err := filepath.EvalSymlinks(sourcePath)
		if err != nil {
			return err
		}
		if currentPath != resolvedSource {
			return fmt.Errorf("目录监控元数据源文件指向已变化：%s", sourcePath)
		}
		if err := validateLinkedSource(); err != nil {
			return err
		}
		current, err := os.Stat(sourcePath)
		if err != nil {
			return err
		}
		if !os.SameFile(info, current) || current.Size() != info.Size() || !current.ModTime().Equal(info.ModTime()) {
			return fmt.Errorf("目录监控元数据源文件已变化：%s", sourcePath)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("复制目录监控元数据失败：%w", err)
	}
	return nil
}

func validateDirectoryUploadMetadataSource(task *models.DbUploadTask, info os.FileInfo) error {
	if task == nil || info == nil {
		return errors.New("目录监控元数据源文件校验参数为空")
	}
	if task.SourceFingerprint != "" && models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano()) != task.SourceFingerprint {
		return errors.New("目录监控元数据源文件与上传时不一致")
	}
	if task.FileSize > 0 && info.Size() != task.FileSize {
		return fmt.Errorf("目录监控元数据源文件已变化，大小不匹配 task=%d current=%d", task.FileSize, info.Size())
	}
	if task.LocalMtime > 0 {
		currentMtime := info.ModTime().UTC().UnixMilli()
		if currentMtime != task.LocalMtime {
			return fmt.Errorf("目录监控元数据源文件已变化，修改时间不匹配 task=%d current=%d", task.LocalMtime, currentMtime)
		}
	}
	return nil
}

func (service *StrmGenerationService) buildFileCache(ctx context.Context, syncer *SyncStrm, syncPath *models.SyncPath, account *models.Account, task *models.StrmGenerationTask) (*SyncFileCache, error) {
	file := &SyncFileCache{
		FileId:     task.FileId,
		ParentId:   task.ParentId,
		FileType:   cloudtypes.TypeFile,
		FileName:   task.FileName,
		Path:       task.Path,
		FileSize:   task.FileSize,
		MTime:      task.Mtime,
		PickCode:   task.PickCode,
		Sha1:       task.Sha1,
		SourceType: syncPath.SourceType,
	}
	if file.SourceType == "" && account != nil {
		file.SourceType = account.SourceType
	}
	if file.SourceType == models.SourceTypeOpenList && task.PickCode != "" {
		file.OpenlistSign = task.PickCode
	}
	if file.SourceType == models.SourceType115 && task.RemotePathsStr != "" {
		if err := json.Unmarshal([]byte(task.RemotePathsStr), &file.Paths); err != nil {
			return nil, fmt.Errorf("读取 STRM 任务原始目录组件失败：%w", err)
		}
	}
	if fileNeedsRemoteDetail(file) {
		if file.SourceType == models.SourceType115 && strings.TrimSpace(file.FileId) == "" && file.Path != "" && file.FileName != "" {
			fullRemote := JoinRemotePath(models.SourceType115, file.Path, file.FileName)
			detail, err := service.detailByPath(ctx, syncer, fullRemote)
			if err != nil {
				return nil, fmt.Errorf("补齐远端文件详情失败：%w", err)
			}
			mergeFileCache(file, detail)
		} else {
			locator, err := remoteDetailLocator(file)
			if err != nil {
				return nil, err
			}
			if locator != "" {
				detail, err := service.detailByFileID(ctx, syncer, locator)
				if err != nil {
					return nil, fmt.Errorf("补齐远端文件详情失败：%w", err)
				}
				mergeFileCache(file, detail)
			}
		}
	}
	if file.FileType == cloudtypes.TypeDir {
		return nil, fmt.Errorf("远端目标 %s 是目录而非文件", file.GetFullRemotePath())
	}
	if file.Path == "" {
		file.Path = syncPath.RemotePath
	}
	if file.SourceType == "" {
		file.SourceType = models.SourceType115
	}
	file.IsVideo = syncer.IsValidVideoExt(file.FileName)
	file.IsMeta = syncer.IsValidMetaExt(file.FileName)
	if file.FileName == "" {
		return nil, errors.New("STRM 生成任务缺少文件名")
	}
	if file.SourceType == models.SourceTypeBaiduPan && file.Path != "" {
		// 和百度普通扫描保持一致：SyncFile.file_id 存完整路径，remote_object_id 存 fs_id。
		file.FileId = pathpkg.Join(file.Path, file.FileName)
	}
	if file.SourceType == models.SourceTypeLocal && file.Path != "" {
		if file.ParentId == "" {
			file.ParentId = file.Path
		}
		if file.FileId == "" {
			file.FileId = JoinRemotePath(models.SourceTypeLocal, file.Path, file.FileName)
		}
	}
	if file.SourceType == models.SourceTypeOpenList && file.Path != "" {
		if file.ParentId == "" {
			file.ParentId = file.Path
		}
		if file.FileId == "" {
			file.FileId = JoinRemotePath(models.SourceTypeOpenList, file.Path, file.FileName)
		}
	}
	if file.SourceType == models.SourceType115 && len(file.Paths) == 0 {
		file.local115Parent = syncer.local115ParentForRemote(file.Path)
	}
	if file.GetFileId() == "" && file.PickCode == "" {
		return nil, errors.New("STRM 生成任务缺少远端文件标识")
	}
	return file, nil
}

// ExpandDirectoryScan 将目录扫描父任务展开为待处理的单文件 STRM 任务。
func (service *StrmGenerationService) ExpandDirectoryScan(ctx context.Context, task *models.StrmGenerationTask) (int, error) {
	return service.expandDirectoryScan(ctx, task, nil, nil)
}

func (service *StrmGenerationService) expandDirectoryScan(ctx context.Context, task *models.StrmGenerationTask, configs generationConfigs, blockers []*models.StrmGenerationTask) (int, error) {
	if service == nil {
		service = NewStrmGenerationService()
	}
	if task == nil {
		return 0, errors.New("STRM 生成任务为空")
	}
	if task.SyncPathId == 0 {
		return 0, errors.New("STRM 生成任务缺少同步目录")
	}
	if task.TaskType != models.StrmGenerationTaskTypeDirectoryScan {
		return 0, fmt.Errorf("非目录扫描 STRM 任务：%s", task.TaskType)
	}

	if configs == nil {
		var err error
		configs, err = prepareGenerationConfigs(ctx, []*models.StrmGenerationTask{task})
		if err != nil {
			return 0, err
		}
	}

	syncPath, release, err := models.AcquireSyncFileScope(ctx, task.SyncPathId, "", "")
	if err != nil {
		return 0, generationScopeError(ctx, task.SyncPathId, err)
	}
	// 展开结束即释放，不能占着范围等待子任务，否则子任务无法开始。
	defer release()
	if err := checkGenerationDependencies(ctx, task, nil, blockers); err != nil {
		return 0, err
	}
	account, err := loadStrmGenerationAccount(ctx, syncPath, task.AccountId)
	if err != nil {
		return 0, err
	}
	syncer, err := service.buildGenerationSyncerForTask(ctx, syncPath, account, task, configs)
	if err != nil {
		return 0, err
	}
	if syncer == nil {
		return 0, errors.New("STRM 同步器为空")
	}
	if syncer.SyncDriver == nil {
		return 0, errors.New("STRM 同步器未初始化远端驱动")
	}
	if syncer.Cancel != nil {
		defer syncer.Cancel()
	}

	directoryPath, directoryID, err := resolveDirectoryScanRoot(ctx, syncer, syncPath, task)
	if err != nil {
		return 0, err
	}
	excluded := syncer.IsExcludePath(directoryPath)
	if syncPath.SourceType == models.SourceType115 && task.RemotePathsStr != "" {
		var parts []cloudtypes.PathSegment
		if err := json.Unmarshal([]byte(task.RemotePathsStr), &parts); err != nil {
			return 0, fmt.Errorf("读取 STRM 目录任务原始组件失败：%w", err)
		}
		excluded = syncer.excluded115Parts(directoryPath, parts)
	}
	if excluded {
		task.SkipReason = "目录名称被排除"
		return 0, nil
	}
	totalItems, err := service.expandDirectoryScanChildren(ctx, task, syncer, syncPath, directoryPath, directoryID)
	if err != nil {
		return 0, err
	}
	task.TotalItems = totalItems
	return totalItems, nil
}

func resolveDirectoryScanRoot(ctx context.Context, syncer *SyncStrm, syncPath *models.SyncPath, task *models.StrmGenerationTask) (string, string, error) {
	directoryID := strings.TrimSpace(task.DirectoryId)
	directoryPath := NormalizeRemotePathForSource(syncPath.SourceType, task.DirectoryPath)
	if directoryPath == "" && directoryID != "" && directoryID == syncPath.BaseCid {
		directoryPath = NormalizeRemotePathForSource(syncPath.SourceType, syncPath.RemotePath)
	}
	if directoryPath == "" && directoryID != "" {
		detail, err := syncer.SyncDriver.DetailByFileId(ctx, directoryID)
		if err != nil {
			return "", "", fmt.Errorf("补齐远端目录详情失败：%w", err)
		}
		if detail == nil {
			return "", "", errors.New("补齐远端目录详情失败：目录不存在")
		}
		if detail.FileType != cloudtypes.TypeDir {
			return "", "", fmt.Errorf("远端文件 %s 不是目录", directoryID)
		}
		if detail.SourceType == "" {
			detail.SourceType = syncPath.SourceType
		}
		if detail.SourceType != syncPath.SourceType {
			return "", "", errors.New("远端目录来源与同步目录不一致")
		}
		if detail.FileId != "" {
			directoryID = detail.FileId
		}
		directoryPath = NormalizeRemotePathForSource(syncPath.SourceType, detail.GetFullRemotePath())
		if detail.SourceType == models.SourceType115 && len(detail.Paths) > 0 {
			encoded, _ := json.Marshal(detail115RootParts(detail))
			task.RemotePathsStr = string(encoded)
		}
	}
	if directoryPath == "" {
		return "", "", errors.New("目录扫描任务缺少远端目录路径")
	}
	if !RemotePathWithinForSource(syncPath.SourceType, directoryPath, syncPath.RemotePath) {
		return "", "", fmt.Errorf("远端目录 %s 不在同步远端目录 %s 下", directoryPath, NormalizeRemotePathForSource(syncPath.SourceType, syncPath.RemotePath))
	}
	if directoryID == "" {
		var err error
		directoryID, err = syncer.SyncDriver.GetPathIdByPath(ctx, directoryPath)
		if err != nil {
			return "", "", fmt.Errorf("获取远端目录 ID 失败：%w", err)
		}
		directoryID = strings.TrimSpace(directoryID)
	}
	if directoryID == "" {
		return "", "", fmt.Errorf("远端目录不存在：%s", directoryPath)
	}
	return directoryPath, directoryID, nil
}

func (service *StrmGenerationService) expandDirectoryScanChildren(ctx context.Context, task *models.StrmGenerationTask, syncer *SyncStrm, syncPath *models.SyncPath, directoryPath string, directoryID string) (int, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	default:
	}
	if syncer.Account != nil && syncer.Account.SourceType == models.SourceType115 && cloudtypes.IsV115PlaybackPath(directoryPath) {
		return 0, nil
	}
	fileItems, err := syncer.SyncDriver.GetNetFileFiles(ctx, directoryPath, directoryID)
	if err != nil {
		return 0, fmt.Errorf("获取远端目录文件列表失败：%w", err)
	}
	totalItems := 0
	var nameConflicts error
	var directories []*SyncFileCache
	hasMappedDirectories := false
	videoFiles := make([]*SyncFileCache, 0, len(fileItems))
	for _, file := range fileItems {
		if file == nil {
			continue
		}
		if file.SourceType == "" {
			file.SourceType = syncPath.SourceType
		}
		if file.ParentId == "" {
			file.ParentId = directoryID
		}
		if file.Path == "" {
			file.Path = directoryPath
		}
		if file.SourceType == models.SourceType115 && cloudtypes.IsV115PlaybackPath(file.GetFullRemotePath()) {
			continue
		}
		file.IsVideo = file.FileType != cloudtypes.TypeDir && syncer.IsValidVideoExt(file.FileName)
		if err := validateGeneratedFileScope(syncer, syncPath, file); err != nil {
			return totalItems, err
		}
		if file.FileType == cloudtypes.TypeDir {
			if syncer.isExcludedFile(file) {
				continue
			}
			directories = append(directories, file)
			hasMappedDirectories = hasMappedDirectories || file.SourceType == models.SourceType115 && file.mapped115
			continue
		}
		if !syncer.IsValidVideoExt(file.FileName) {
			continue
		}
		file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath)
		videoFiles = append(videoFiles, file)
	}

	var directoryOwners map[string]*SyncFileCache
	if hasMappedDirectories {
		directoryOwners = make(map[string]*SyncFileCache, len(directories))
		for _, dir := range directories {
			key := strmTargetKey(dir.LocalFilePath)
			if owner, exists := directoryOwners[key]; exists && (owner == nil || owner.GetFileId() != dir.GetFileId()) {
				directoryOwners[key] = nil
			} else {
				directoryOwners[key] = dir
			}
		}
		for target, owner := range directoryOwners {
			if owner == nil {
				conflict := &name115Conflict{target}
				helpers.V115Log.Warnf("%s", conflict)
				nameConflicts = errors.Join(nameConflicts, conflict)
			}
		}
	}
	for _, dir := range directories {
		if err := ctx.Err(); err != nil {
			return totalItems, err
		}
		if err := ensureDirectoryScanParentNotCancelled(ctx, task.ID); err != nil {
			return totalItems, err
		}
		if hasMappedDirectories && directoryOwners[strmTargetKey(dir.LocalFilePath)] == nil {
			continue
		}
		childPath := NormalizeRemotePathForSource(syncPath.SourceType, dir.GetFullRemotePath())
		childID := dir.GetFileId()
		if childID == "" {
			return totalItems, fmt.Errorf("远端子目录缺少目录 ID：%s", childPath)
		}
		childTotal, err := service.expandDirectoryScanChildren(ctx, task, syncer, syncPath, childPath, childID)
		totalItems += childTotal
		if err != nil {
			if _, ok := errors.AsType[*name115Conflict](err); ok {
				nameConflicts = errors.Join(nameConflicts, err)
				continue
			}
			return totalItems, err
		}
	}

	eligible := make([]*SyncFileCache, 0, len(videoFiles))
	for _, file := range videoFiles {
		if syncer.generationSkipReason(file) == "" {
			eligible = append(eligible, file)
		}
	}
	owners := selectLatest115StrmOwners(eligible)
	for target, owner := range owners {
		if owner == nil {
			conflict := &name115Conflict{target}
			helpers.V115Log.Warnf("%s", conflict)
			nameConflicts = errors.Join(nameConflicts, conflict)
		}
	}
	for _, file := range videoFiles {
		if err := ctx.Err(); err != nil {
			return totalItems, err
		}
		if file.SourceType == models.SourceType115 {
			targetPath := strmTargetKey(file.LocalFilePath)
			if syncer.generationSkipReason(file) == "" && owners[targetPath] != file {
				continue
			}
		}
		childTask := buildDirectoryScanChildTask(task, syncPath, file)
		legacyHash := legacyDirectoryScanChildRequestHash(task, syncPath, file)
		if err := enqueueDirectoryScanChildIfParentActive(ctx, task.ID, childTask, legacyHash); err != nil {
			if errors.Is(err, models.ErrStrmGenerationTaskCancelled) {
				return totalItems, err
			}
			return totalItems, fmt.Errorf("创建目录扫描子任务失败：%w", err)
		}
		totalItems++
	}
	return totalItems, nameConflicts
}

func enqueueDirectoryScanChildIfParentActive(ctx context.Context, parentID uint, childTask *models.StrmGenerationTask, legacyHash string) error {
	return db.Db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := ensureDirectoryScanParentNotCancelledWithDB(tx, parentID); err != nil {
			return err
		}
		_, err := models.EnqueueStrmGenerationTaskWithDBAndLegacyHashes(tx, childTask, legacyHash)
		return err
	})
}

func ensureDirectoryScanParentNotCancelled(ctx context.Context, parentID uint) error {
	return ensureDirectoryScanParentNotCancelledWithDB(db.Db.WithContext(ctx), parentID)
}

func ensureDirectoryScanParentNotCancelledWithDB(tx *gorm.DB, parentID uint) error {
	if parentID == 0 {
		return nil
	}
	var row struct {
		Status models.StrmGenerationStatus
	}
	q := tx.Model(&models.StrmGenerationTask{}).
		Select("status").
		Where("id = ?", parentID)
	if tx.Dialector != nil && tx.Dialector.Name() == "postgres" {
		q = q.Clauses(clause.Locking{Strength: "SHARE"})
	}
	err := q.First(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if row.Status == models.StrmGenerationStatusCancelled {
		return models.ErrStrmGenerationTaskCancelled
	}
	return nil
}

func buildDirectoryScanChildTask(parent *models.StrmGenerationTask, syncPath *models.SyncPath, file *SyncFileCache) *models.StrmGenerationTask {
	source := parent.Source
	if source == "" {
		source = models.StrmGenerationSourceWebhook
	}
	accountID := parent.AccountId
	if accountID == 0 {
		accountID = syncPath.AccountId
	}
	remotePaths := ""
	if file.SourceType == models.SourceType115 && len(file.Paths) > 0 && file.local115Parent != strings.TrimPrefix(file.Path, "/") {
		encoded, _ := json.Marshal(file.Paths)
		remotePaths = string(encoded)
	}
	return &models.StrmGenerationTask{
		Source:         source,
		TaskType:       models.StrmGenerationTaskTypeFile,
		ParentTaskId:   parent.ID,
		SyncPathId:     parent.SyncPathId,
		AccountId:      accountID,
		DownloadMeta:   parent.DownloadMeta,
		RefreshEmby:    parent.RefreshEmby,
		FileId:         file.GetFileId(),
		ParentId:       file.ParentId,
		PickCode:       file.PickCode,
		Path:           file.GetPath(),
		RemotePathsStr: remotePaths,
		FileName:       file.FileName,
		FileSize:       file.FileSize,
		Sha1:           file.Sha1,
		Mtime:          file.MTime,
		RequestHash:    directoryScanChildRequestHash(parent, syncPath, file),
	}
}

func directoryScanChildRequestHash(parent *models.StrmGenerationTask, syncPath *models.SyncPath, file *SyncFileCache) string {
	return models.BuildStrmRequestHash(
		"directory_scan:file",
		fmt.Sprint(syncPath.ID),
		fmt.Sprint(parent.ID),
		file.GetFileId(),
		file.PickCode,
		file.GetPath(),
		file.FileName,
	)
}

func legacyDirectoryScanChildRequestHash(parent *models.StrmGenerationTask, syncPath *models.SyncPath, file *SyncFileCache) string {
	return fmt.Sprintf(
		"directory_scan:file:%d:%d:%s:%s:%s:%s",
		syncPath.ID,
		parent.ID,
		file.GetFileId(),
		file.PickCode,
		file.GetPath(),
		file.FileName,
	)
}

func normalizeStrmRemotePath(value string) string {
	return NormalizeRemotePath(value)
}

func strmRemotePathWithin(remotePath string, basePath string) bool {
	return RemotePathWithin(remotePath, basePath)
}

func fileNeedsRemoteDetail(file *SyncFileCache) bool {
	if file == nil {
		return false
	}
	if file.FileName == "" || file.Path == "" || file.ParentId == "" {
		return true
	}
	if file.SourceType != models.SourceTypeLocal && file.PickCode == "" {
		return true
	}
	if file.MTime <= 0 || file.FileSize <= 0 {
		return true
	}
	return file.SourceType == models.SourceType115 && file.Sha1 == ""
}

// remoteDetailLocator 返回驱动查询详情时所需的定位值。
// 百度网盘、OpenList 与本地来源按完整路径查询；115 保持按文件 ID 查询。
func remoteDetailLocator(file *SyncFileCache) (string, error) {
	if file == nil {
		return "", errors.New("STRM 生成任务缺少远端文件信息")
	}
	if file.SourceType == models.SourceTypeLocal {
		if file.FileId != "" {
			return file.FileId, nil
		}
		if file.Path != "" && file.FileName != "" {
			return JoinRemotePath(models.SourceTypeLocal, file.Path, file.FileName), nil
		}
		return "", errors.New("本地来源的 STRM 生成任务缺少完整路径")
	}
	if !usesPathRemoteDetailLocator(file.SourceType) {
		return strings.TrimSpace(file.FileId), nil
	}

	parentPath := file.Path
	fileName := file.FileName
	if parentPath == "" || fileName == "" {
		return "", errors.New("路径型来源的 STRM 生成任务缺少远端完整路径")
	}
	return JoinRemotePath(file.SourceType, parentPath, fileName), nil
}

func usesPathRemoteDetailLocator(sourceType models.SourceType) bool {
	return sourceType == models.SourceTypeBaiduPan || sourceType == models.SourceTypeOpenList
}

func mergeFileCache(target *SyncFileCache, detail *SyncFileCache) {
	if target == nil || detail == nil {
		return
	}
	if detail.FileId != "" {
		target.FileId = detail.FileId
	}
	if detail.ParentId != "" {
		target.ParentId = detail.ParentId
	}
	if detail.FileType != "" {
		target.FileType = detail.FileType
	}
	if detail.FileName != "" {
		target.FileName = detail.FileName
	}
	if detail.Path != "" {
		target.Path = detail.Path
	}
	if detail.FileSize > 0 {
		target.FileSize = detail.FileSize
	}
	if detail.MTime > 0 {
		target.MTime = detail.MTime
	}
	if detail.PickCode != "" {
		target.PickCode = detail.PickCode
	}
	if detail.Sha1 != "" {
		target.Sha1 = detail.Sha1
	}
	if detail.ThumbUrl != "" {
		target.ThumbUrl = detail.ThumbUrl
	}
	if detail.OpenlistSign != "" {
		target.OpenlistSign = detail.OpenlistSign
	}
	if detail.OpenlistObjectId != "" {
		target.OpenlistObjectId = detail.OpenlistObjectId
	}
	if detail.OpenlistSHA1 != "" {
		target.OpenlistSHA1 = detail.OpenlistSHA1
	}
	if detail.OpenlistMD5 != "" {
		target.OpenlistMD5 = detail.OpenlistMD5
	}
	if detail.SourceType != "" {
		target.SourceType = detail.SourceType
	}
	if len(detail.Paths) > 0 {
		target.Paths = detail.Paths
		target.local115Parent = detail.local115Parent
	}
}

func validateGeneratedFileScope(syncer *SyncStrm, syncPath *models.SyncPath, file *SyncFileCache) error {
	if file.SourceType != syncPath.SourceType {
		return errors.New("远端文件来源与同步目录不一致")
	}
	basePath := syncPath.RemotePath
	if basePath == "" {
		basePath = "/"
	}
	remote := file.GetFullRemotePath()
	if file.SourceType == models.SourceType115 && valid115FileName(file.FileName) {
		// 115 文件名是原始组件，名称中的分隔符不改变所属父目录。
		remote = file.Path
		if remote == "" {
			remote = "/"
		}
	}
	if !RemotePathWithinForSource(syncPath.SourceType, remote, basePath) {
		return fmt.Errorf("远端文件 %s 不在同步远端目录 %s 下", file.GetFullRemotePath(), basePath)
	}
	if syncPath.ScopeLocalRoot != "" {
		return ensureGeneratedStrmPathWithinResolvedRoot(syncPath.ScopeLocalRoot, file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath))
	}
	return ensureGeneratedStrmPathWithinRoot(syncPath.GetFullLocalPath(), file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath))
}

func loadStrmGenerationAccount(ctx context.Context, syncPath *models.SyncPath, taskAccountID uint) (*models.Account, error) {
	if taskAccountID != 0 && taskAccountID != syncPath.AccountId {
		return nil, errors.New("STRM 任务账号与当前同步目录不一致，请重新创建任务")
	}
	accountID := taskAccountID
	if accountID == 0 && syncPath != nil {
		accountID = syncPath.AccountId
	}
	if accountID == 0 {
		if syncPath.SourceType != models.SourceTypeLocal {
			return nil, errors.New("STRM 同步目录缺少网盘账号")
		}
		return &models.Account{SourceType: models.SourceTypeLocal}, nil
	}
	account := &models.Account{}
	if err := db.Db.WithContext(ctx).First(account, accountID).Error; err != nil {
		return nil, fmt.Errorf("获取网盘账号失败：%w", err)
	}
	if account.SourceType != syncPath.SourceType {
		return nil, errors.New("网盘账号来源与同步目录不一致")
	}
	return account, nil
}

func findExistingGeneratedSyncFile(ctx context.Context, syncPathID uint, fileID string, pickCode string) (*models.SyncFile, error) {
	if fileID == "" && pickCode == "" {
		return nil, nil
	}
	var existing models.SyncFile
	query := db.Db.WithContext(ctx).Where("sync_path_id = ?", syncPathID)
	switch {
	case fileID != "" && pickCode != "":
		query = query.Where("(file_id = ? OR v115_pick_code = ? OR remote_object_id = ?)", fileID, pickCode, pickCode)
	case fileID != "":
		query = query.Where("file_id = ?", fileID)
	default:
		query = query.Where("(v115_pick_code = ? OR remote_object_id = ?)", pickCode, pickCode)
	}
	err := query.Order("id ASC").First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &existing, nil
}

type oldStrmCleanupOptions struct {
	LocalBaseDir    string
	ScopeLocalRoot  string
	OldLocalPath    string
	NewLocalPath    string
	SyncPathID      uint
	SourceType      models.SourceType
	Existing        *models.SyncFile
	Account         *models.Account
	StrmBaseURL     string
	StrmUrlNeedPath int
}

func cleanupOldGeneratedStrm(ctx context.Context, opts oldStrmCleanupOptions) error {
	if opts.OldLocalPath == "" || opts.NewLocalPath == "" {
		return nil
	}
	oldLocalPath := filepath.Clean(opts.OldLocalPath)
	newLocalPath := filepath.Clean(opts.NewLocalPath)
	if oldLocalPath == newLocalPath {
		return nil
	}
	if !strings.EqualFold(filepath.Ext(oldLocalPath), ".strm") {
		return fmt.Errorf("%w: 旧路径不是 .strm 文件：%s", errOldStrmCleanupFailed, oldLocalPath)
	}
	if opts.ScopeLocalRoot != "" {
		if err := ensureGeneratedStrmPathWithinResolvedRoot(opts.ScopeLocalRoot, oldLocalPath); err != nil {
			return fmt.Errorf("%w: %v", errOldStrmCleanupFailed, err)
		}
	} else if err := ensureGeneratedStrmPathWithinRoot(opts.LocalBaseDir, oldLocalPath); err != nil {
		return fmt.Errorf("%w: %v", errOldStrmCleanupFailed, err)
	}

	unlockOld := lockStrmTarget(oldLocalPath)
	defer unlockOld()

	oldInfo, err := os.Stat(oldLocalPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: %v", errOldStrmCleanupFailed, err)
	}
	newInfo, err := os.Stat(newLocalPath)
	if err != nil {
		return fmt.Errorf("%w: %v", errOldStrmCleanupFailed, err)
	}
	// 全平台（含 Windows NTFS / macOS APFS 大小写不敏感与硬链接）先确认旧、新路径不指向同一物理文件。
	if os.SameFile(oldInfo, newInfo) {
		return nil
	}

	openlistBaseURL := ""
	if opts.SourceType == models.SourceTypeOpenList {
		openlistBaseURL = strings.TrimSpace(opts.StrmBaseURL)
		if openlistBaseURL == "" && opts.Account != nil {
			openlistBaseURL = strings.TrimSpace(opts.Account.BaseUrl)
		}
	}

	var remainingRows []models.SyncFile
	if opts.SyncPathID > 0 {
		rows, qErr := querySyncFilesByTargetLocalPath(ctx, opts.SyncPathID, oldLocalPath, true)
		if qErr != nil {
			return fmt.Errorf("%w: 查询旧路径剩余视频记录失败：%v", errOldStrmCleanupFailed, qErr)
		}
		for _, row := range rows {
			if opts.Existing != nil && opts.Existing.ID != 0 && row.ID == opts.Existing.ID {
				// SaveSyncFilePosition 已先将该记录写到新路径；若旧路径锁内重新查到同一记录，
				// 说明并发反向移动已将文件迁回旧路径，立即中止旧路径清理。
				return nil
			}
			remainingRows = append(remainingRows, row)
		}
	}

	rawContent, readErr := os.ReadFile(oldLocalPath)
	if errors.Is(readErr, os.ErrNotExist) {
		return nil
	}
	if readErr != nil {
		return fmt.Errorf("%w: %v", errOldStrmCleanupFailed, readErr)
	}

	if opts.Existing != nil {
		oldFileID, oldPickCode, oldFileName, oldRemoteDir := deletedTargetIdentity(opts.SourceType, opts.Existing, nil)
		if other, reason := strmContentExplicitlyPointsToOtherFile(string(rawContent), opts.SourceType, oldFileID, oldPickCode, oldFileName, oldRemoteDir, openlistBaseURL); other {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Infof("旧路径 STRM 已指向其他文件，跳过清理：path=%s reason=%s", oldLocalPath, reason)
			}
			return nil
		}
	}

	if len(remainingRows) > 0 {
		winner := selectWinnerSyncFileForStrm(remainingRows, opts.SourceType)
		if winner == nil {
			return fmt.Errorf("%w: 旧路径仍存在剩余视频记录但无法选举新版本：%s", errOldStrmCleanupFailed, oldLocalPath)
		}
		builder := NewStrmContentBuilder(winner.SourceType, opts.StrmBaseURL, opts.StrmUrlNeedPath, opts.Account)
		rewriteContent, err := builder.Build(winner)
		if err != nil {
			return fmt.Errorf("%w: 构建剩余视频版本 STRM 内容失败：%v", errOldStrmCleanupFailed, err)
		}
		if strings.TrimSpace(string(rawContent)) == strings.TrimSpace(rewriteContent) {
			return nil
		}
		if err := NewStrmWriter().WriteAtomic(oldLocalPath, rewriteContent, winner.MTime); err != nil {
			return fmt.Errorf("%w: 切换重写旧路径剩余视频版本 STRM 失败：%v", errOldStrmCleanupFailed, err)
		}
		return nil
	}

	if err := os.Remove(oldLocalPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %v", errOldStrmCleanupFailed, err)
	}
	return nil
}

func ensureGeneratedStrmPathWithinRoot(rootPath string, targetPath string) error {
	return EnsureLocalPathWithinRoot(rootPath, targetPath)
}

func ensureGeneratedStrmPathWithinResolvedRoot(rootPath, targetPath string) error {
	return EnsureLocalPathWithinResolvedRoot(rootPath, targetPath)
}

// InitStrmGenerationWorker 初始化事件驱动的多 worker STRM 生成管道。
func InitStrmGenerationWorker() {
	if err := models.ResetRunningStrmGenerationTasks(); err != nil {
		helpers.AppLogger.Errorf("恢复 STRM 生成任务失败：%v", err)
	}
	startStrmGenerationWorker(context.Background(), NewStrmGenerationService())
}

// NotifyStrmGenerationQueue 立即唤醒事件驱动的 STRM 生成管道（非阻塞）。
func NotifyStrmGenerationQueue() {
	strmGenerationWorkerState.mu.RLock()
	p := strmGenerationWorkerState.pipeline
	notifyCh := strmGenerationWorkerState.notifyCh
	strmGenerationWorkerState.mu.RUnlock()
	if p != nil {
		p.Notify()
	}
	if notifyCh != nil {
		select {
		case notifyCh <- struct{}{}:
		default:
		}
	}
}

func startStrmGenerationWorker(ctx context.Context, service *StrmGenerationService) {
	strmGenerationWorkerState.mu.Lock()
	if strmGenerationWorkerState.running {
		strmGenerationWorkerState.mu.Unlock()
		return
	}
	pipeline := NewStrmGenerationPipeline(StrmGenerationPipelineOptions{
		Service:          service,
		WorkerCount:      DefaultStrmGenerationWorkers,
		FallbackInterval: strmGenerationWorkerInterval,
		BatchLimit:       strmGenerationWorkerBatch,
	})
	notifyCh := make(chan struct{}, 1)
	strmGenerationWorkerState.pipeline = pipeline
	strmGenerationWorkerState.notifyCh = notifyCh
	strmGenerationWorkerState.running = true
	strmGenerationWorkerState.stopping = false
	strmGenerationWorkerState.mu.Unlock()

	models.SetStrmGenerationEnqueueHook(NotifyStrmGenerationQueue)
	pipeline.Start(ctx)
}

// StopStrmGenerationWorker 停止 STRM 生成管道并等待全部 worker 排空退出。
func StopStrmGenerationWorker() {
	models.SetStrmGenerationEnqueueHook(nil)
	strmGenerationWorkerState.mu.Lock()
	strmGenerationWorkerState.stopping = true
	pipeline := strmGenerationWorkerState.pipeline
	cancel := strmGenerationWorkerState.cancel
	strmGenerationWorkerState.pipeline = nil
	strmGenerationWorkerState.notifyCh = nil
	strmGenerationWorkerState.running = false
	strmGenerationWorkerState.cancel = nil
	strmGenerationWorkerState.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if pipeline != nil {
		pipeline.Stop()
	}
	strmGenerationWorkerState.wg.Wait()
}

// acquireStrmGenerationRefreshSubmission 在停止开始前获取一次刷新提交许可。
func acquireStrmGenerationRefreshSubmission(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	strmGenerationWorkerState.mu.Lock()
	if strmGenerationWorkerState.stopping {
		strmGenerationWorkerState.mu.Unlock()
		return nil, context.Canceled
	}
	if err := ctx.Err(); err != nil {
		strmGenerationWorkerState.mu.Unlock()
		return nil, err
	}
	strmGenerationWorkerState.mu.Unlock()
	return func() {}, nil
}

func runStrmGenerationWorker(ctx context.Context, service *StrmGenerationService) {
	wakeCh := make(chan struct{}, 1)
	strmGenerationWorkerState.mu.Lock()
	previousNotify := strmGenerationWorkerState.notifyCh
	strmGenerationWorkerState.notifyCh = wakeCh
	strmGenerationWorkerState.mu.Unlock()
	defer func() {
		strmGenerationWorkerState.mu.Lock()
		if strmGenerationWorkerState.notifyCh == wakeCh {
			strmGenerationWorkerState.notifyCh = previousNotify
		}
		strmGenerationWorkerState.mu.Unlock()
	}()

	ticker := time.NewTicker(strmGenerationWorkerInterval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		processed, err := ProcessPendingStrmGenerationTasks(ctx, service, strmGenerationWorkerBatch)
		if err != nil && !errors.Is(err, context.Canceled) {
			helpers.AppLogger.Errorf("处理 STRM 生成队列失败：%v", err)
		}
		// 满批且没有待重试错误时，立即处理下一批。
		if err == nil && processed == strmGenerationWorkerBatch {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-wakeCh:
		case <-ticker.C:
		}
	}
}

// ProcessPendingStrmGenerationTasks 处理一批待生成 STRM 任务。
func ProcessPendingStrmGenerationTasks(ctx context.Context, service *StrmGenerationService, limit int) (int, error) {
	if service == nil {
		service = NewStrmGenerationService()
	}
	var blockers, tasks []*models.StrmGenerationTask
	for {
		var err error
		blockers, err = models.GetStrmGenerationFinalizingRetries()
		if err != nil {
			return 0, err
		}
		tasks, err = selectGenerationTasks(ctx, limit, blockers)
		if err == nil {
			break
		}
		missing, ok := errors.AsType[*generationSyncPathMissingError](err)
		if !ok {
			return 0, err
		}
		if _, retireErr := models.RetireStrmGenerationTasksForMissingSyncPath(ctx, missing.syncPathID); retireErr != nil {
			return 0, retireErr
		}
		// 筛选途中删除目录时重新退休、从第一页开始；不能在变化的集合上继续 offset。
	}
	configs, err := prepareGenerationConfigs(ctx, tasks)
	if err != nil {
		return 0, err
	}
	directories := &generationDirectories{now: time.Now}
	finish := func(task *models.StrmGenerationTask) (bool, error) {
		err := completeStrmGenerationTaskAfterSideEffects(ctx, service, task)
		if missing, ok := errors.AsType[*generationSyncPathMissingError](err); ok {
			_, retireErr := models.RetireStrmGenerationTasksForMissingSyncPath(ctx, missing.syncPathID)
			return true, retireErr
		}
		return err != nil, err
	}
	processed := 0
	for _, task := range tasks {
		select {
		case <-ctx.Done():
			return processed, ctx.Err()
		default:
		}
		if task.Status == models.StrmGenerationStatusFinalizing {
			processed++
			if stop, err := finish(task); stop {
				return processed, err
			}
			continue
		}
		if err := task.MarkRunning(); err != nil {
			return processed, err
		}
		processed++
		result, err := processStrmGenerationTask(ctx, service, task, configs, blockers, directories)
		if err != nil {
			if result != nil {
				return processed, err
			}
			if missing, ok := errors.AsType[*generationSyncPathMissingError](err); ok {
				if _, retireErr := models.RetireStrmGenerationTasksForMissingSyncPath(ctx, missing.syncPathID); retireErr != nil {
					return processed, retireErr
				}
				if task.SyncPathId != missing.syncPathID {
					if saveErr := task.ReturnPending(); saveErr != nil {
						return processed, saveErr
					}
					processed--
				}
				// 同批任务和阻塞项可能同属已退休目录，下一轮重新读取。
				return processed, nil
			}
			if errors.Is(err, errGenerationDependencyWait) || errors.Is(err, errGenerationDependencyCheck) {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Debugf("[STRM 生成] 任务 #%d 等待前序依赖完成，退回待处理：%v", task.ID, err)
				}
				if saveErr := task.ReturnPending(); saveErr != nil {
					return processed, errors.Join(err, saveErr)
				}
				processed--
				if errors.Is(err, errGenerationDependencyCheck) {
					return processed, err
				}
				continue
			}
			if ctx.Err() != nil {
				return processed, ctx.Err()
			}
			if errors.Is(err, context.Canceled) {
				return processed, err
			}
			if errors.Is(err, models.ErrStrmGenerationTaskCancelled) {
				task.Status = models.StrmGenerationStatusCancelled
				continue
			}
			if task.ParentTaskId > 0 {
				parent, progressErr := models.MarkStrmGenerationChildFailed(task.ID, task.ParentTaskId, helpers.SafeLogError(err))
				if progressErr != nil {
					if errors.Is(progressErr, models.ErrStrmGenerationTaskCancelled) {
						task.Status = models.StrmGenerationStatusCancelled
						continue
					}
					return processed, progressErr
				}
				if submitErr := submitStrmGenerationParentRefreshIfReady(ctx, service, parent); submitErr != nil {
					return processed, submitErr
				}
			} else if markErr := task.MarkFailed(helpers.SafeLogError(err)); markErr != nil && !errors.Is(markErr, models.ErrStrmGenerationTaskCancelled) {
				return processed, markErr
			}
			continue
		}
		if result != nil && result.SkipReason != "" {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Debugf("[STRM 生成] 任务 #%d 已跳过，原因：%s", task.ID, result.SkipReason)
			}
			if _, err := task.MarkSkipping(result.SkipReason); err != nil {
				if errors.Is(err, models.ErrStrmGenerationTaskCancelled) {
					task.Status = models.StrmGenerationStatusCancelled
					continue
				}
				return processed, err
			}
			if stop, err := finish(task); stop {
				return processed, err
			}
			continue
		}
		if task.TaskType == models.StrmGenerationTaskTypeDirectoryScan {
			if err := task.MarkDirectoryScanExpanded(task.TotalItems); err != nil {
				if errors.Is(err, models.ErrStrmGenerationTaskCancelled) {
					continue
				}
				return processed, err
			}
			if task.IsReadyToSubmitRefresh() {
				if submitErr := submitReadyParentRefreshOrFinalize(ctx, service, task, NotifyStrmGenerationQueue); submitErr != nil {
					return processed, submitErr
				}
			}
			continue
		}
		if task.ParentTaskId > 0 {
			_, progressErr := markStrmGenerationChildFinalizing(task, result)
			if progressErr != nil {
				if errors.Is(progressErr, models.ErrStrmGenerationTaskCancelled) {
					task.Status = models.StrmGenerationStatusCancelled
					continue
				}
				return processed, progressErr
			}
		} else {
			applyStrmGenerationResultToTask(task, result, true)
		}
		if stop, err := finish(task); stop {
			return processed, err
		}
	}
	return processed, nil
}

func processStrmGenerationTask(ctx context.Context, service *StrmGenerationService, task *models.StrmGenerationTask, configs generationConfigs, blockers []*models.StrmGenerationTask, directories *generationDirectories) (*StrmGenerationResult, error) {
	if task.TaskType == models.StrmGenerationTaskTypeDirectoryScan {
		_, err := service.expandDirectoryScan(ctx, task, configs, blockers)
		if err == nil && task.SkipReason != "" {
			return &StrmGenerationResult{SkipReason: task.SkipReason}, nil
		}
		return nil, err
	}
	return service.generate(ctx, StrmGenerationInput{Task: task}, configs, blockers, directories)
}

func completeStrmGenerationChild(parentTaskID uint, result *StrmGenerationResult, failed bool) (*models.StrmGenerationTask, error) {
	if parentTaskID == 0 {
		return nil, nil
	}
	return models.UpdateStrmGenerationParentProgress(parentTaskID, strmGenerationParentProgress(result, failed))
}

func markStrmGenerationChildFinalizing(task *models.StrmGenerationTask, result *StrmGenerationResult) (*models.StrmGenerationTask, error) {
	if task == nil || task.ParentTaskId == 0 {
		return nil, nil
	}
	progress := strmGenerationParentProgress(result, false)
	parent, err := models.MarkStrmGenerationChildFinalizing(task.ID, task.ParentTaskId, progress)
	if err != nil {
		if errors.Is(err, models.ErrStrmGenerationTaskCancelled) {
			task.Status = models.StrmGenerationStatusCancelled
		}
		return nil, err
	}
	task.Status = models.StrmGenerationStatusFinalizing
	task.TotalItems = 1
	task.AcceptedItems = progress.Accepted
	task.ChangedItems = progress.Changed
	task.NewMetaItems = progress.NewMeta
	task.LastError = ""
	return parent, nil
}

func applyStrmGenerationResultToTask(task *models.StrmGenerationTask, result *StrmGenerationResult, completed bool) {
	if task == nil || result == nil {
		return
	}
	if task.TotalItems < 1 {
		task.TotalItems = 1
	}
	if completed {
		task.AcceptedItems = 1
	}
	task.ChangedItems = boolToInt(result.Changed)
	task.NewMetaItems = result.NewMeta
	if result.RefreshSubmitted {
		task.RefreshSubmitted = true
	}
}

func triggerParentRefreshAfterChildCancel(ctx context.Context, service *StrmGenerationService, parentTaskID uint, notify func()) {
	if parentTaskID == 0 {
		return
	}
	parent, err := models.GetStrmGenerationTaskByID(parentTaskID)
	if err != nil || parent == nil || !parent.IsReadyToSubmitRefresh() {
		return
	}
	_ = submitReadyParentRefreshOrFinalize(ctx, service, parent, notify)
}

func submitReadyParentRefreshOrFinalize(ctx context.Context, service *StrmGenerationService, parent *models.StrmGenerationTask, notify func()) error {
	if parent == nil || parent.ID == 0 || !parent.IsReadyToSubmitRefresh() {
		return nil
	}
	if service == nil {
		service = NewStrmGenerationService()
	}
	err := submitStrmGenerationParentRefreshIfReady(ctx, service, parent)
	if err == nil {
		return nil
	}
	helpers.AppLogger.Warnf("父任务收敛后提交媒体库刷新失败，转入收尾重试：parent_task_id=%d err=%v", parent.ID, err)
	if saveErr := parent.MarkParentRefreshFinalizing(context.WithoutCancel(ctx), helpers.SafeLogError(err)); saveErr != nil {
		helpers.AppLogger.Warnf("保存父任务刷新收尾重试状态失败：parent_task_id=%d err=%v", parent.ID, saveErr)
		return errors.Join(err, saveErr)
	}
	if notify != nil {
		notify()
	}
	return err
}

func strmGenerationParentProgress(result *StrmGenerationResult, failed bool) models.StrmGenerationParentProgress {
	progress := models.StrmGenerationParentProgress{
		Accepted:       boolToInt(!failed),
		Failed:         boolToInt(failed),
		Changed:        boolToInt(result != nil && result.Changed),
		NewMeta:        resultNewMeta(result),
		RefreshTargets: resultRefreshTargets(result),
	}
	return progress
}

func completeStrmGenerationTaskAfterSideEffects(ctx context.Context, service *StrmGenerationService, task *models.StrmGenerationTask) (err error) {
	if task == nil {
		return nil
	}
	// 按进入收尾时的状态处理错误；MarkCompleted 保存失败前也会先修改内存状态。
	finalizing := task.Status == models.StrmGenerationStatusFinalizing
	runningFile := task.Status == models.StrmGenerationStatusRunning && task.ParentTaskId == 0 &&
		(task.TaskType == models.StrmGenerationTaskTypeFile || task.TaskType == models.StrmGenerationTaskTypeFileDelete || task.TaskType == "")
	defer func() {
		if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, models.ErrStrmGenerationTaskCancelled) {
			return
		}
		if _, missing := errors.AsType[*generationSyncPathMissingError](err); missing {
			return
		}
		var saveErr error
		if finalizing {
			saveErr = task.MarkFinalizingRetry(helpers.SafeLogError(err))
		} else if runningFile {
			saveErr = task.MarkRunningFinalizationFailed(ctx, helpers.SafeLogError(err))
		}
		if saveErr != nil && !errors.Is(saveErr, models.ErrStrmGenerationTaskCancelled) {
			err = errors.Join(err, saveErr)
		}
	}()
	// 生成释放范围后目录可能被删除。收尾再次持有范围，直到刷新、完成状态与源清理结束。
	if task.SyncPathId > 0 {
		_, release, scopeErr := models.AcquireSyncFileScope(ctx, task.SyncPathId, task.FileId, task.PickCode)
		if scopeErr != nil {
			return generationScopeError(ctx, task.SyncPathId, scopeErr)
		}
		defer release()
	} else {
		scopes, scopeErr := unboundGenerationTaskScopes(ctx, task)
		if scopeErr != nil {
			return scopeErr
		}
		if len(scopes) > 0 {
			release, scopeErr := syncscope.Acquire(ctx, scopes...)
			if scopeErr != nil {
				return scopeErr
			}
			defer release()
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if task.ParentTaskId == 0 && finalizing && len(task.GetRefreshTargets()) > 0 && !task.RefreshSubmitted {
		if err := service.submitPendingRefresh(ctx, task); err != nil {
			return err
		}
	}
	if task.ParentTaskId > 0 {
		parent, err := models.GetStrmGenerationTaskByID(task.ParentTaskId)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := submitStrmGenerationParentRefreshIfReady(ctx, service, parent); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := task.MarkCompleted(); err != nil {
		if errors.Is(err, models.ErrStrmGenerationTaskCancelled) {
			return nil
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if task.Status != models.StrmGenerationStatusSkipped {
		cleanupDirectoryUploadSourcesAfterStrmSuccess(task)
	} else if task.UploadTaskId > 0 {
		if err := models.ClearPendingSourceCleanupForUploadTaskIfNoActiveStrm(task.UploadTaskId); err != nil {
			helpers.AppLogger.Warnf("STRM 任务跳过后收敛待删源状态失败：upload_task_id=%d err=%v", task.UploadTaskId, err)
		}
	}
	return nil
}

func cleanupDirectoryUploadSourcesAfterStrmSuccess(task *models.StrmGenerationTask) {
	if task == nil {
		return
	}
	if task.UploadTaskId == 0 {
		return
	}
	if err := cleanupSourceAfterStrmSuccess(task.UploadTaskId); err != nil {
		helpers.AppLogger.Warnf("STRM 生成完成后清理目录上传源文件失败：upload_task_id=%d err=%v", task.UploadTaskId, err)
	}
}

func submitStrmGenerationParentRefreshIfReady(ctx context.Context, service *StrmGenerationService, parent *models.StrmGenerationTask) error {
	if parent == nil || parent.ID == 0 || !parent.IsReadyToSubmitRefresh() {
		return nil
	}
	unlock := strmGenerationParentRefreshLocks.Lock(fmt.Sprintf("parent:%d", parent.ID))
	defer unlock()
	fresh, err := models.GetStrmGenerationTaskByID(parent.ID)
	if err != nil {
		return err
	}
	if fresh == nil || !fresh.IsReadyToSubmitRefresh() {
		return nil
	}
	return service.submitPendingRefresh(ctx, fresh)
}

func (service *StrmGenerationService) submitPendingRefresh(ctx context.Context, task *models.StrmGenerationTask) error {
	targets := task.GetRefreshTargets()
	remaining, err := service.submitEmbyRefreshTargets(ctx, task.SyncPathId, targets)
	if err == nil || len(remaining) < len(targets) {
		// 提交已经成功的端即使随后取消，也要留下进度，避免重试重置防抖。
		err = errors.Join(err, task.SaveRefreshSubmissionProgress(context.WithoutCancel(ctx), remaining))
	}
	return err
}

func (service *StrmGenerationService) submitEmbyRefreshTargets(ctx context.Context, syncPathID uint, targets []models.EmbyRefreshTarget) ([]models.EmbyRefreshTarget, error) {
	if service == nil || service.requestEmbyRefreshTargets == nil {
		return targets, errors.New("媒体库刷新任务提交器未初始化")
	}
	for _, target := range targets {
		if err := target.MediaServerType.Validate(); err != nil {
			return targets, err
		}
	}
	acquire := service.acquireRefreshSubmission
	if acquire == nil {
		acquire = acquireStrmGenerationRefreshSubmission
	}
	release, err := acquire(ctx)
	if err != nil {
		return targets, err
	}
	defer release()
	if len(targets) == 0 {
		return nil, service.requestEmbyRefreshTargets(syncPathID, targets)
	}
	var remaining []models.EmbyRefreshTarget
	var errs []error
	for _, kind := range []models.MediaServerType{models.MediaServerEmby, models.MediaServerJellyfin} {
		var selected []models.EmbyRefreshTarget
		for _, target := range targets {
			if target.MediaServerType == kind {
				selected = append(selected, target)
			}
		}
		if len(selected) == 0 {
			continue
		}
		err := ctx.Err()
		if err == nil {
			err = service.requestEmbyRefreshTargets(syncPathID, selected)
		}
		if err != nil {
			remaining = append(remaining, selected...)
			errs = append(errs, err)
		}
	}
	return remaining, errors.Join(errs...)
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func resultNewMeta(result *StrmGenerationResult) int {
	if result == nil {
		return 0
	}
	return result.NewMeta
}

func resultRefreshTargets(result *StrmGenerationResult) []models.EmbyRefreshTarget {
	if result == nil {
		return nil
	}
	return result.RefreshTargets
}

// SetBuildSyncer 覆盖生成服务的同步器构造函数并返回原实现，便于跨层集成测试注入受控驱动。
func (s *StrmGenerationService) SetBuildSyncer(fn func(*models.SyncPath, *models.Account, *SyncStrmConfig) (*SyncStrm, error)) func(*models.SyncPath, *models.Account, *SyncStrmConfig) (*SyncStrm, error) {
	prev := s.buildSyncer
	if fn != nil {
		s.buildSyncer = fn
	}
	return prev
}

// SetRefreshHandlers 覆盖刷新目标解析与提交回调并返回原实现。
func (s *StrmGenerationService) SetRefreshHandlers(
	resolve func(*models.SyncFile) ([]models.EmbyRefreshTarget, error),
	request func(uint, []models.EmbyRefreshTarget) error,
) (func(*models.SyncFile) ([]models.EmbyRefreshTarget, error), func(uint, []models.EmbyRefreshTarget) error) {
	prevResolve, prevRequest := s.resolveRefreshTargets, s.requestEmbyRefreshTargets
	if resolve != nil {
		s.resolveRefreshTargets = resolve
	}
	if request != nil {
		s.requestEmbyRefreshTargets = request
	}
	return prevResolve, prevRequest
}

// SetStrmHandlers 覆盖 STRM 对比与写入回调并返回原实现。
func (s *StrmGenerationService) SetStrmHandlers(
	compare func(*SyncStrm, *SyncFileCache) int,
	process func(*SyncStrm, *SyncFileCache) error,
) (func(*SyncStrm, *SyncFileCache) int, func(*SyncStrm, *SyncFileCache) error) {
	prevCompare, prevProcess := s.compareStrm, s.processStrmFile
	if compare != nil {
		s.compareStrm = compare
	}
	if process != nil {
		s.processStrmFile = process
	}
	return prevCompare, prevProcess
}

// SetAcquireRefreshSubmission 覆盖刷新提交并发门禁函数。
func (s *StrmGenerationService) SetAcquireRefreshSubmission(fn func(context.Context) (func(), error)) {
	if fn != nil {
		s.acquireRefreshSubmission = fn
	}
}

// SetResolveStrmOwner 覆盖 STRM 归属校验函数。
func (s *StrmGenerationService) SetResolveStrmOwner(fn func(context.Context, *SyncStrm, *SyncFileCache) (bool, error)) {
	if fn != nil {
		s.resolveStrmOwner = func(ctx context.Context, syncer *SyncStrm, file *SyncFileCache, _ *generationDirectory) (bool, error) {
			return fn(ctx, syncer, file)
		}
	}
}

// CompleteFinalizingTask 执行已生成 STRM 任务的收尾刷新提交与源文件清理。
func (s *StrmGenerationService) CompleteFinalizingTask(ctx context.Context, task *models.StrmGenerationTask) error {
	return completeStrmGenerationTaskAfterSideEffects(ctx, s, task)
}

// SetCleanupSourceAfterStrmSuccessHook 替换 STRM 成功后清理源文件的回调并返回恢复函数。
func SetCleanupSourceAfterStrmSuccessHook(fn func(uint) error) func() {
	prev := cleanupSourceAfterStrmSuccess
	if fn != nil {
		cleanupSourceAfterStrmSuccess = fn
	}
	return func() {
		cleanupSourceAfterStrmSuccess = prev
	}
}

type staticStrmDriver struct {
	strmContent string
}

// NewStaticStrmDriver 返回不发起网络请求、仅生成固定 STRM 内容的驱动，供跨层集成测试复用。
func NewStaticStrmDriver(strmContent string) StorageDriver {
	return &staticStrmDriver{strmContent: strmContent}
}

func (*staticStrmDriver) GetNetFileFiles(context.Context, string, string) ([]*SyncFileCache, error) {
	return nil, nil
}
func (*staticStrmDriver) GetPathIdByPath(context.Context, string) (string, error) { return "", nil }
func (*staticStrmDriver) SetSyncStrm(*SyncStrm)                                   {}
func (d *staticStrmDriver) MakeStrmContent(*SyncFileCache) string                 { return d.strmContent }
func (*staticStrmDriver) CreateDirRecursively(context.Context, string) (string, string, error) {
	return "", "", nil
}
func (*staticStrmDriver) GetTotalFileCount(context.Context) (int64, string, error) {
	return 0, "", nil
}
func (*staticStrmDriver) GetDirsByPathId(context.Context, string) ([]pathQueueItem, error) {
	return nil, nil
}
func (*staticStrmDriver) GetFilesByPathId(context.Context, string, int, int) ([]v115open.File, error) {
	return nil, nil
}
func (*staticStrmDriver) GetFilesByPathMtime(context.Context, string, int, int, int64) (*baidupan.FileListAllResponse, error) {
	return nil, nil
}
func (*staticStrmDriver) DetailByFileId(context.Context, string) (*SyncFileCache, error) {
	return nil, nil
}
func (*staticStrmDriver) DeleteFile(context.Context, string, []string) error { return nil }
