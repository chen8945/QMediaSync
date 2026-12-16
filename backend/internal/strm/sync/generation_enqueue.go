package syncstrm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	syncscope "qmediasync/internal/syncscope"
)

// DirectStrmGenerationRequest 是面向 Wave 2 刮削（替代 Engine D）与独立直写调用方的统一单文件 STRM 生成输入。
// 当 SyncPathID == 0 时按未绑定模式执行：直接通过共享纯核心写 .strm 并收集 RefreshCollector，绝不写 sync_files。
type DirectStrmGenerationRequest struct {
	SyncPathID            uint
	DirectoryUploadRuleID *uint
	SourceType            models.SourceType
	AccountID             uint
	Account               *models.Account
	RemoteRootPath        string
	LocalRootPath         string
	Root115Parts          []cloudtypes.PathSegment
	File                  *SyncFileCache
	Config                *SyncStrmConfig
	RefreshMediaServers   bool
	Collector             *RefreshCollector
}

// DirectStrmGenerationResult 描述同步单文件 STRM 生成结果。
type DirectStrmGenerationResult struct {
	LocalStrmPath  string
	StrmContent    string
	Changed        bool
	Skipped        bool
	SkipReason     string
	SyncFile       *models.SyncFile
	RefreshTargets []models.EmbyRefreshTarget
}

// GenerateStrmDirect 是包级便捷入口，供刮削与独立目录监控直接调用共享纯核心生成单文件 STRM。
func GenerateStrmDirect(ctx context.Context, req DirectStrmGenerationRequest) (*DirectStrmGenerationResult, error) {
	return NewStrmGenerationService().GenerateDirect(ctx, req)
}

// GenerateDirect 通过唯一共享 STRM 纯核心完成同步单文件生成（兼容绑定与未绑定模式，替代刮削旧 Engine D）。
func (service *StrmGenerationService) GenerateDirect(ctx context.Context, req DirectStrmGenerationRequest) (*DirectStrmGenerationResult, error) {
	if service == nil {
		service = NewStrmGenerationService()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if req.File == nil {
		return nil, errors.New("待生成 STRM 的文件信息为空")
	}

	var syncPath *models.SyncPath
	if req.SyncPathID > 0 {
		sp, err := models.GetSyncPathByID(ctx, req.SyncPathID)
		if err != nil {
			return nil, fmt.Errorf("读取同步目录失败：%w", err)
		}
		sp.ParseVideoAndMetaExt()
		syncPath = sp
		if req.SourceType == "" {
			req.SourceType = sp.SourceType
		}
		if req.AccountID == 0 {
			req.AccountID = sp.AccountId
		}
		if req.RemoteRootPath == "" {
			req.RemoteRootPath = sp.RemotePath
		}
		if req.LocalRootPath == "" {
			req.LocalRootPath = sp.LocalPath
		}
		if len(req.Root115Parts) == 0 {
			req.Root115Parts = sp.RootPathParts
		}
	}

	account := req.Account
	if account == nil {
		var err error
		account, err = loadAccountForSource(ctx, req.SourceType, req.AccountID)
		if err != nil {
			return nil, err
		}
	}
	sourceType := req.SourceType
	if sourceType == "" && account != nil {
		sourceType = account.SourceType
	}
	if sourceType == "" {
		sourceType = req.File.SourceType
	}
	if sourceType == "" {
		return nil, errors.New("无法确定 STRM 存储来源")
	}

	var cfg SyncStrmConfig
	switch {
	case req.Config != nil:
		cfg = cloneGenerationConfig(*req.Config)
	case syncPath != nil:
		cfg = configFromSyncPathDefaults(syncPath, loadStrmDefaultsSnapshot())
		if req.DirectoryUploadRuleID != nil && *req.DirectoryUploadRuleID > 0 {
			rule, err := loadBoundDirectoryUploadRule(ctx, *req.DirectoryUploadRuleID)
			if err != nil {
				return nil, fmt.Errorf("读取目录监控规则失败：%w", err)
			}
			cfg = applyDirectoryUploadRuleOverrides(cfg, rule)
		}
	case req.DirectoryUploadRuleID != nil && *req.DirectoryUploadRuleID > 0:
		rule, err := models.GetDirectoryUploadRuleById(*req.DirectoryUploadRuleID)
		if err != nil {
			return nil, fmt.Errorf("读取目录监控规则失败：%w", err)
		}
		cfg = configFromDirectoryUploadRule(rule, loadStrmDefaultsSnapshot())
		if req.RemoteRootPath == "" {
			req.RemoteRootPath = rule.RemoteRootPath
		}
		if req.LocalRootPath == "" {
			req.LocalRootPath = rule.LocalStrmPath
		}
	default:
		cfg = configFromGlobalDefaults(loadStrmDefaultsSnapshot())
	}

	if req.LocalRootPath == "" {
		return nil, errors.New("缺少本地 STRM 输出根目录")
	}
	if (sourceType == models.SourceType115 || sourceType == models.SourceTypeBaiduPan) && cfg.StrmBaseUrl == "" {
		return nil, errors.New("缺少 STRM 直连地址配置")
	}

	filterEval, err := NewFilterEvaluator(cfg, sourceType, req.RemoteRootPath, req.Root115Parts)
	if err != nil {
		return nil, err
	}

	file := *req.File
	file.SourceType = sourceType
	if file.FileType == "" {
		file.FileType = cloudtypes.TypeFile
	} else if file.FileType == cloudtypes.TypeDir {
		return nil, errors.New("单文件 STRM 生成不支持目录条目")
	}
	file.LocalFilePath = "" // 始终由唯一 StrmPathResolver 统一计算本地路径，杜绝旧 Engine D 手拼错位
	if !file.IsVideo && !file.IsMeta {
		file.IsVideo = filterEval.IsVideoExt(file.FileName)
		file.IsMeta = filterEval.IsMetaExt(file.FileName)
	}
	if file.FileName == "" {
		return nil, errors.New("STRM 文件缺少文件名")
	}
	if sourceType == models.SourceTypeLocal && file.ParentId == "" {
		file.ParentId = file.Path
	}
	if sourceType == models.SourceTypeOpenList && file.ParentId == "" {
		file.ParentId = file.Path
	}

	if req.RemoteRootPath != "" {
		if file.GetPath() != "" && !RemotePathWithinForSource(sourceType, file.GetPath(), req.RemoteRootPath) {
			return nil, fmt.Errorf("远端路径 %s 不在 STRM 远端根目录 %s 下", file.GetPath(), req.RemoteRootPath)
		}
		remotePath := file.GetFullRemotePath()
		if !RemotePathWithinForSource(sourceType, remotePath, req.RemoteRootPath) {
			return nil, fmt.Errorf("远端文件 %s 不在 STRM 远端根目录 %s 下", remotePath, req.RemoteRootPath)
		}
	}

	resolver := NewStrmPathResolver(sourceType, req.RemoteRootPath, req.LocalRootPath, req.Root115Parts)
	localPath := resolver.ResolveFileLocalPath(&file)
	if localPath == "" {
		return nil, errors.New("无法计算 STRM 本地输出路径")
	}
	if err := EnsureLocalPathWithinRoot(resolver.LocalBaseDir(), localPath); err != nil {
		return nil, err
	}

	excluded := filterEval.IsExcludedName(file.FileName)
	if !excluded {
		if sourceType == models.SourceType115 && len(file.Paths) > 0 {
			excluded = filterEval.IsExcluded115Parts(file.Path, file.Paths)
		} else {
			excluded = filterEval.IsExcludedPath(file.GetPath())
		}
	}
	if reason := filterEval.GenerationSkipReason(&file, excluded); reason != "" {
		return &DirectStrmGenerationResult{
			LocalStrmPath: localPath,
			Skipped:       true,
			SkipReason:    reason,
		}, nil
	}

	builder := NewStrmContentBuilder(sourceType, cfg.StrmBaseUrl, cfg.StrmUrlNeedPath, account)
	content, err := builder.Build(&file)
	if err != nil {
		return nil, err
	}

	unlock := lockStrmTarget(localPath)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()

	unchanged, _ := builder.CompareExisting(localPath, &file)
	changed := !unchanged
	if changed {
		if err := NewStrmWriter().WriteAtomic(localPath, content, file.MTime); err != nil {
			return nil, fmt.Errorf("写入 STRM 文件失败：%w", err)
		}
	}

	var savedSyncFile *models.SyncFile
	var existing *models.SyncFile
	var oldLocalPath string
	if req.SyncPathID > 0 {
		// 仅绑定同步目录（sync_path_id > 0）更新 sync_files 账本；未绑定模式绝不写 sync_files。
		syncHelper := &SyncStrm{
			Account:    account,
			SyncPathId: req.SyncPathID,
			SourcePath: req.RemoteRootPath,
			TargetPath: req.LocalRootPath,
		}
		sf := file.GetSyncFile(syncHelper, account.BaseUrl)
		existing, err = findExistingGeneratedSyncFile(ctx, req.SyncPathID, file.GetFileId(), file.PickCode)
		if err != nil {
			return nil, fmt.Errorf("查询已有 SyncFile 失败：%w", err)
		}
		if existing != nil {
			sf.BaseModel = existing.BaseModel
			oldLocalPath = existing.LocalFilePath
		}
		if err := models.SaveSyncFilePosition(db.Db.WithContext(ctx), sf); err != nil {
			return nil, fmt.Errorf("保存 SyncFile 失败：%w", err)
		}
		savedSyncFile = sf
	}

	// 先释放新路径目标锁，再执行目录缓存失效与旧路径清理，避免持锁拉长与双向移动 AB-BA 死锁。
	unlock()
	unlock = nil

	if savedSyncFile != nil {
		if err := invalidateStale115DirCache(ctx, savedSyncFile); err != nil && helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("清理失效 115 目录缓存失败：%v", err)
		}
	}

	if req.SyncPathID > 0 && oldLocalPath != "" && oldLocalPath != localPath {
		scopeLocalRoot := ""
		if syncPath != nil {
			scopeLocalRoot = syncPath.ScopeLocalRoot
		}
		if err := cleanupOldGeneratedStrm(ctx, oldStrmCleanupOptions{
			LocalBaseDir:    resolver.LocalBaseDir(),
			ScopeLocalRoot:  scopeLocalRoot,
			OldLocalPath:    oldLocalPath,
			NewLocalPath:    localPath,
			SyncPathID:      req.SyncPathID,
			SourceType:      sourceType,
			Existing:        existing,
			Account:         account,
			StrmBaseURL:     cfg.StrmBaseUrl,
			StrmUrlNeedPath: cfg.StrmUrlNeedPath,
		}); err != nil && helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("清理旧 STRM 文件失败：%v", err)
		}
	}

	res := &DirectStrmGenerationResult{
		LocalStrmPath: localPath,
		StrmContent:   content,
		Changed:       changed,
		SyncFile:      savedSyncFile,
	}

	if changed && req.RefreshMediaServers {
		collector := req.Collector
		ownCollector := collector == nil
		if ownCollector {
			collector = NewRefreshCollector(
				WithRefreshTargetResolver(service.resolveRefreshTargets),
				WithRefreshTargetSubmitter(service.requestEmbyRefreshTargets),
			)
		}
		var targets []models.EmbyRefreshTarget
		if savedSyncFile != nil {
			targets, err = collector.RecordSyncFile(savedSyncFile)
		} else {
			targets, err = collector.RecordUnboundLocalPath(localPath, sourceType, account.ID, file.GetPath(), file.FileName)
		}
		if err != nil {
			return res, err
		}
		res.RefreshTargets = targets
		if ownCollector {
			if err := collector.Flush(ctx); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

// DirectoryUploadStrmEnqueueRequest 是 Wave 2 目录监控（支持绑定与独立未绑定模式）入队 STRM 任务的请求结构。
type DirectoryUploadStrmEnqueueRequest struct {
	UploadTaskID          uint
	SyncPathID            uint  // 0 表示独立未绑定模式
	DirectoryUploadRuleID *uint // 独立目录监控规则 ID
	AccountID             uint
	Source                models.StrmGenerationSource
	RefreshMediaServers   bool
	FileID                string
	ParentID              string
	PickCode              string
	Path                  string
	RemotePaths           []cloudtypes.PathSegment
	FileName              string
	FileSize              int64
	Sha1                  string
	Mtime                 int64
}

// EnqueueDirectoryUploadStrmTask 将目录监控上传完成的文件入队到事件驱动的 STRM 生成管道并立即唤醒处理。
func EnqueueDirectoryUploadStrmTask(ctx context.Context, req DirectoryUploadStrmEnqueueRequest) (*models.StrmGenerationTask, error) {
	if req.SyncPathID == 0 && (req.DirectoryUploadRuleID == nil || *req.DirectoryUploadRuleID == 0) {
		return nil, errors.New("目录监控 STRM 任务必须指定 sync_path_id 或 directory_upload_rule_id")
	}
	source := req.Source
	if source == "" {
		source = models.StrmGenerationSourceUploadCompleted
	}
	remotePathsStr := ""
	if len(req.RemotePaths) > 0 {
		if encoded, err := json.Marshal(req.RemotePaths); err == nil {
			remotePathsStr = string(encoded)
		}
	}
	ruleIDStr := "0"
	if req.DirectoryUploadRuleID != nil {
		ruleIDStr = fmt.Sprint(*req.DirectoryUploadRuleID)
	}
	task := &models.StrmGenerationTask{
		Source:                source,
		TaskType:              models.StrmGenerationTaskTypeFile,
		UploadTaskId:          req.UploadTaskID,
		SyncPathId:            req.SyncPathID,
		DirectoryUploadRuleId: req.DirectoryUploadRuleID,
		AccountId:             req.AccountID,
		RefreshEmby:           req.RefreshMediaServers,
		FileId:                req.FileID,
		ParentId:              req.ParentID,
		PickCode:              req.PickCode,
		Path:                  req.Path,
		RemotePathsStr:        remotePathsStr,
		FileName:              req.FileName,
		FileSize:              req.FileSize,
		Sha1:                  req.Sha1,
		Mtime:                 req.Mtime,
		Status:                models.StrmGenerationStatusPending,
		RequestHash: models.BuildStrmRequestHash(
			"dirupload:file",
			fmt.Sprint(req.SyncPathID),
			ruleIDStr,
			fmt.Sprint(req.AccountID),
			req.FileID,
			req.PickCode,
			req.Path,
			req.FileName,
		),
	}
	created, reused, err := models.EnqueueStrmGenerationTaskWithStatus(db.Db.WithContext(ctx), task)
	if err != nil {
		return nil, err
	}
	if !reused {
		NotifyStrmGenerationQueue()
	}
	return created, nil
}

// ManualFileStrmEnqueueRequest 是手动单文件同步入队 STRM 生成管道的请求结构。
type ManualFileStrmEnqueueRequest struct {
	AccountID      uint
	SourceType     models.SourceType
	LocalTargetDir string
	FileID         string
	ParentID       string
	PickCode       string
	Path           string
	RemotePaths    []cloudtypes.PathSegment
	FileName       string
	FileSize       int64
	Sha1           string
	Mtime          int64
}

// EnqueueManualFileStrmTask 将手动单文件同步请求入队到事件驱动的 STRM 生成管道并立即唤醒。
func EnqueueManualFileStrmTask(ctx context.Context, req ManualFileStrmEnqueueRequest) (*models.StrmGenerationTask, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	localTargetDir := strings.TrimSpace(req.LocalTargetDir)
	if localTargetDir == "" {
		return nil, false, errors.New("手动单文件 STRM 任务缺少本地目标目录")
	}
	if req.AccountID == 0 && req.SourceType != models.SourceTypeLocal {
		return nil, false, errors.New("手动单文件 STRM 任务缺少网盘账号")
	}
	dirPath := req.Path
	fileName := req.FileName
	if fileName == "" && dirPath != "" {
		dirPath, fileName = SplitRemotePath(req.SourceType, dirPath)
	}
	fileID := strings.TrimSpace(req.FileID)
	if fileID == "" && dirPath == "" && fileName == "" {
		return nil, false, errors.New("手动单文件 STRM 任务缺少远端文件定位信息")
	}
	remotePathsStr := ""
	if len(req.RemotePaths) > 0 {
		if encoded, err := json.Marshal(req.RemotePaths); err == nil {
			remotePathsStr = string(encoded)
		}
	}
	task := &models.StrmGenerationTask{
		Source:         models.StrmGenerationSourceManual,
		TaskType:       models.StrmGenerationTaskTypeFile,
		SyncPathId:     0,
		AccountId:      req.AccountID,
		LocalTargetDir: localTargetDir,
		DownloadMeta:   false,
		RefreshEmby:    false,
		FileId:         fileID,
		ParentId:       req.ParentID,
		PickCode:       req.PickCode,
		Path:           dirPath,
		RemotePathsStr: remotePathsStr,
		FileName:       fileName,
		FileSize:       req.FileSize,
		Sha1:           req.Sha1,
		Mtime:          req.Mtime,
		Status:         models.StrmGenerationStatusPending,
		RequestHash: models.BuildStrmRequestHash(
			"manual:file",
			fmt.Sprint(req.AccountID),
			fileID,
			dirPath,
			fileName,
			filepath.Clean(localTargetDir),
		),
	}
	created, reused, err := models.EnqueueStrmGenerationTaskWithStatus(db.Db.WithContext(ctx), task)
	if err != nil {
		return nil, false, err
	}
	if !reused {
		NotifyStrmGenerationQueue()
	}
	return created, reused, nil
}

// generateManualFile 处理手动单文件同步任务（source=manual, sync_path_id=0），
// 复用 GenerateDirect 与唯一共享 STRM 纯核心，不写 sync_files 也不触发媒体库刷新。
func (service *StrmGenerationService) generateManualFile(ctx context.Context, task *models.StrmGenerationTask) (*StrmGenerationResult, error) {
	localTargetDir := strings.TrimSpace(task.LocalTargetDir)
	if localTargetDir == "" {
		return nil, errors.New("手动单文件 STRM 任务缺少本地目标目录")
	}
	account, err := loadAccountForSource(ctx, "", task.AccountId)
	if err != nil {
		return nil, err
	}
	sourceType := account.SourceType
	if sourceType == "" {
		return nil, errors.New("无法确定手动单文件 STRM 存储来源")
	}

	cfg := configFromGlobalDefaults(loadStrmDefaultsSnapshot())
	if sourceType == models.SourceTypeOpenList {
		// OpenList 不使用全局 STRM 直连地址，留空后交由 StrmContentBuilder 回退至账号 BaseUrl。
		cfg.StrmBaseUrl = ""
	}
	if (sourceType == models.SourceType115 || sourceType == models.SourceTypeBaiduPan) && cfg.StrmBaseUrl == "" {
		return nil, errors.New("缺少 STRM 直连地址配置")
	}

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
		SourceType: sourceType,
	}
	if sourceType == models.SourceTypeOpenList && task.PickCode != "" {
		file.OpenlistSign = task.PickCode
	}
	if sourceType == models.SourceType115 && task.RemotePathsStr != "" {
		if err := json.Unmarshal([]byte(task.RemotePathsStr), &file.Paths); err != nil {
			return nil, fmt.Errorf("读取 STRM 任务原始目录组件失败：%w", err)
		}
	}

	expectedParent := task.Path
	expectedFullPath := ""
	if task.Path != "" && task.FileName != "" {
		expectedFullPath = JoinRemotePath(sourceType, task.Path, task.FileName)
	}
	if fileNeedsRemoteDetail(file) {
		syncer := newUnboundSyncerHelper(account, "", localTargetDir, cfg)
		var detail *SyncFileCache
		if sourceType == models.SourceType115 && strings.TrimSpace(file.FileId) == "" && file.Path != "" && file.FileName != "" {
			detail, err = service.detailByPath(ctx, syncer, JoinRemotePath(models.SourceType115, file.Path, file.FileName))
			if err != nil {
				return nil, fmt.Errorf("补齐远端文件详情失败：%w", err)
			}
		} else {
			locator, locErr := remoteDetailLocator(file)
			if locErr != nil {
				return nil, locErr
			}
			if locator != "" {
				detail, err = service.detailByFileID(ctx, syncer, locator)
				if err != nil {
					return nil, fmt.Errorf("补齐远端文件详情失败：%w", err)
				}
			}
		}
		if detail != nil {
			if detail.FileType == cloudtypes.TypeDir {
				return nil, fmt.Errorf("远端目标 %s 是目录而非文件", detail.GetFullRemotePath())
			}
			if expectedParent != "" && detail.GetPath() != "" && !sameSourceDirectory(expectedParent, detail.GetPath()) {
				normExpected := strings.ReplaceAll(strings.TrimPrefix(expectedFullPath, "/"), "\\", "/")
				normActual := strings.ReplaceAll(strings.TrimPrefix(detail.GetFullRemotePath(), "/"), "\\", "/")
				sameFull := expectedFullPath != "" && normExpected == normActual
				if !sameFull {
					return nil, fmt.Errorf("文件所在目录已变更，请重新生成 STRM：%s", detail.GetFullRemotePath())
				}
			}
			mergeFileCache(file, detail)
		}
	}
	if file.FileType == cloudtypes.TypeDir {
		return nil, fmt.Errorf("远端目标 %s 是目录而非文件", file.GetFullRemotePath())
	}
	if file.FileName == "" {
		return nil, errors.New("STRM 生成任务缺少文件名")
	}

	remoteRootPath := ""
	if sourceType == models.SourceTypeLocal {
		remoteRootPath = file.GetPath()
	}
	filterEval, err := NewFilterEvaluator(cfg, sourceType, remoteRootPath, nil)
	if err != nil {
		return nil, err
	}
	file.IsVideo = filterEval.IsVideoExt(file.FileName)
	file.IsMeta = filterEval.IsMetaExt(file.FileName)
	if !file.IsVideo {
		return &StrmGenerationResult{SkipReason: "文件不是视频文件"}, nil
	}

	resolver := NewStrmPathResolver(sourceType, remoteRootPath, localTargetDir, nil)
	localPath := resolver.ResolveFileLocalPath(file)
	if localPath == "" {
		return nil, errors.New("无法计算 STRM 本地输出路径")
	}
	if err := EnsureLocalPathWithinRoot(resolver.LocalBaseDir(), localPath); err != nil {
		return nil, err
	}

	scope := syncscope.Scope{
		SourceType: string(sourceType),
		AccountID:  account.ID,
		RemotePath: file.GetFullRemotePath(),
		LocalPath:  localPath,
	}
	releaseScope, err := syncscope.Acquire(ctx, scope)
	if err != nil {
		return nil, err
	}
	defer releaseScope()

	directRes, err := service.GenerateDirect(ctx, DirectStrmGenerationRequest{
		Account:             account,
		AccountID:           account.ID,
		SourceType:          sourceType,
		RemoteRootPath:      remoteRootPath,
		LocalRootPath:       localTargetDir,
		Config:              &cfg,
		File:                file,
		RefreshMediaServers: false,
	})
	if err != nil {
		return nil, err
	}
	return &StrmGenerationResult{
		SyncFile:   nil,
		Changed:    directRes.Changed,
		SkipReason: directRes.SkipReason,
	}, nil
}

// ScrapeStrmEnqueueRequest 是 Wave 2 刮削完成异步入队 STRM 任务的请求结构。
type ScrapeStrmEnqueueRequest struct {
	SyncPathID          uint
	AccountID           uint
	RefreshMediaServers bool
	FileID              string
	ParentID            string
	PickCode            string
	Path                string
	FileName            string
	FileSize            int64
	Sha1                string
	Mtime               int64
}

// EnqueueScrapeStrmTask 将刮削整理完成的视频文件入队到 STRM 生成管道并立即唤醒。
func EnqueueScrapeStrmTask(ctx context.Context, req ScrapeStrmEnqueueRequest) (*models.StrmGenerationTask, error) {
	if req.SyncPathID == 0 {
		return nil, errors.New("刮削异步入队 STRM 任务缺少 sync_path_id")
	}
	task := &models.StrmGenerationTask{
		Source:      models.StrmGenerationSourceScrape,
		TaskType:    models.StrmGenerationTaskTypeFile,
		SyncPathId:  req.SyncPathID,
		AccountId:   req.AccountID,
		RefreshEmby: req.RefreshMediaServers,
		FileId:      req.FileID,
		ParentId:    req.ParentID,
		PickCode:    req.PickCode,
		Path:        req.Path,
		FileName:    req.FileName,
		FileSize:    req.FileSize,
		Sha1:        req.Sha1,
		Mtime:       req.Mtime,
		Status:      models.StrmGenerationStatusPending,
		RequestHash: models.BuildStrmRequestHash(
			"scrape:file",
			fmt.Sprint(req.SyncPathID),
			fmt.Sprint(req.AccountID),
			req.FileID,
			req.PickCode,
			req.Path,
			req.FileName,
		),
	}
	created, reused, err := models.EnqueueStrmGenerationTaskWithStatus(db.Db.WithContext(ctx), task)
	if err != nil {
		return nil, err
	}
	if !reused {
		NotifyStrmGenerationQueue()
	}
	return created, nil
}
