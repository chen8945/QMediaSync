package directoryupload

import (
	"context"
	"errors"
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

var errStableFileNoRetry = errors.New("稳定文件不再重试")
var errPathResolvedOutsideMonitor = errors.New("文件真实路径越界")

// ServiceOptions 是目录监控上传服务依赖。
type ServiceOptions struct {
	Now                       func() time.Time
	RemoteClient              RemoteClient
	WatcherFactory            WatcherFactory
	NewFSNotifyWatcher        func() (*fsnotify.Watcher, error)
	StabilityWorkers          int
	watchModeDetector         watchModeDetector
	PollInterval              time.Duration
	StabilityCheckInterval    time.Duration
	ProcessedCleanupInterval  time.Duration
	ProcessedMissingSourceTTL time.Duration
}

type processedFile struct {
	expiresAt time.Time
}

type processedSourceState struct {
	scopeHash         string
	sourceKey         string
	sourceFingerprint string
	fileSize          int64
	mtimeNs           int64
}

type scanResult struct {
	Accepted int
	Snapshot map[string]string
}

type scanTrackFunc func(rel string, path string, fingerprint string, size int64)

type pollingSnapshotScanMode int

const (
	pollingSnapshotDiff pollingSnapshotScanMode = iota
	pollingSnapshotTrackAll
)

const (
	defaultRemoteDirCacheTTL           = 2 * time.Minute
	defaultRemoteDirCacheMaxEntries    = 4096
	recentlyQueuedSweepInterval        = 30 * time.Second
	recentlyQueuedSweepInitialCapacity = 4096
)

type validatedScanRoot struct {
	syncPath        *models.SyncPath
	monitorPath     string
	monitorRealRoot string
	root            string
	rootReal        string
}

type namedFileInfo struct {
	os.FileInfo
	name string
}

func (info namedFileInfo) Name() string {
	return info.name
}

// Service 负责把稳定后的本地文件转换为上传队列任务。
type Service struct {
	now                    func() time.Time
	queue                  *StabilityQueue
	remoteClient           RemoteClient
	watcherFactory         WatcherFactory
	newFSNotifyWatcher     func() (*fsnotify.Watcher, error)
	stabilityWorkers       int
	watchModeDetector      watchModeDetector
	pollInterval           time.Duration
	stabilityCheckInterval time.Duration
	cleanupInterval        time.Duration
	missingSourceTTL       time.Duration

	pollingSlotSeq atomic.Uint64
	dirCache       *remoteDirCache
	opsWG          sync.WaitGroup

	mutex                     sync.Mutex
	stopped                   bool
	stopCancel                context.CancelFunc
	processed                 map[string]processedFile
	recentlyQueued            map[string]processedFile
	lastRecentlyQueuedCleanup time.Time
	recentlyQueuedSweepAtLen  int
	ruleMatchers              map[uint]*ruleExtensionMatcher
	ruleReloads               map[uint]*ruleReloadState
	globalExtGen              uint64
	runtimes                  []*RuleRuntime
	loadedRules               []directoryUploadRuleConfig
	runContext                context.Context
	scanExecutor              *scanExecutor
	scheduler                 *StabilityScheduler
	mux                       *watchMultiplexer
	cleanupCancel             context.CancelFunc
	cleanupDone               chan struct{}
}

type ruleReloadWaiter struct {
	targetGen uint64
	done      chan error
}

type ruleReloadState struct {
	running      bool
	requestedGen uint64
	completedGen uint64
	waiters      []ruleReloadWaiter
}

// NewService 创建目录监控上传服务。
func NewService(options ServiceOptions) *Service {
	now := options.Now
	if now == nil {
		now = time.Now
	}
	watchModeDetector := options.watchModeDetector
	if watchModeDetector == nil {
		watchModeDetector = newOSWatchModeDetector()
	}
	runCtx, stopCancel := context.WithCancel(context.Background())
	service := &Service{
		now:                    now,
		queue:                  NewStabilityQueue(StabilityQueueOptions{Now: now}),
		remoteClient:           options.RemoteClient,
		watcherFactory:         options.WatcherFactory,
		newFSNotifyWatcher:     options.NewFSNotifyWatcher,
		stabilityWorkers:       options.StabilityWorkers,
		watchModeDetector:      watchModeDetector,
		pollInterval:           options.PollInterval,
		stabilityCheckInterval: options.StabilityCheckInterval,
		cleanupInterval:        options.ProcessedCleanupInterval,
		missingSourceTTL:       options.ProcessedMissingSourceTTL,
		dirCache:               newRemoteDirCache(now, defaultRemoteDirCacheTTL),
		runContext:             runCtx,
		stopCancel:             stopCancel,
		processed:              make(map[string]processedFile),
		recentlyQueued:         make(map[string]processedFile),
		ruleMatchers:           make(map[uint]*ruleExtensionMatcher),
		ruleReloads:            make(map[uint]*ruleReloadState),
	}
	service.scanExecutor = newScanExecutor(service.ScanSubtree)
	return service
}

func (service *Service) ensureWatchMultiplexer() *watchMultiplexer {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	if service.mux == nil {
		service.mux = newWatchMultiplexer(service, service.newFSNotifyWatcher)
	}
	return service.mux
}

func (service *Service) ensureStabilityScheduler() *StabilityScheduler {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	if service.scheduler == nil {
		service.scheduler = NewStabilityScheduler(StabilitySchedulerOptions{
			WorkerCount: service.stabilityWorkers,
			Now:         service.now,
			Process:     service.processStableFiles,
		})
	}
	return service.scheduler
}

// SetRemoteClient 设置远端客户端，主要供测试替换。
func (service *Service) SetRemoteClient(client RemoteClient) {
	if service == nil {
		return
	}
	service.mutex.Lock()
	defer service.mutex.Unlock()
	service.remoteClient = client
}

// PendingPaths 返回指定规则当前待稳定文件路径。
func (service *Service) PendingPaths(ruleID uint) []string {
	if service == nil || service.queue == nil {
		return []string{}
	}
	return service.queue.PendingPaths(ruleID)
}

// TrackPath 将文件加入稳定性检查队列。
func (service *Service) TrackPath(ruleID uint, path string) {
	if service == nil || service.queue == nil {
		return
	}
	service.queue.Track(ruleID, path)
}

func (service *Service) trackCandidatePath(ctx context.Context, rule *models.DirectoryUploadRule, path string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if rule == nil {
		return false, errors.New("目录监控规则为空")
	}
	syncPath, _, err := resolveRuleSyncPath(rule)
	if err != nil {
		return false, err
	}
	info, err := statFileWithinMonitor(rule.MonitorPath, path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		if shouldSkipMonitorBoundaryError(err) {
			return false, nil
		}
		return false, err
	}
	if info.IsDir() {
		return false, nil
	}
	rel, err := safeRelativePath(rule.MonitorPath, path)
	if err != nil {
		return false, err
	}
	if !rule.Recursive && isNestedRelativePath(rel) {
		return false, nil
	}
	if shouldIgnorePath(rel, info.Name(), false, parseIgnorePatterns(rule.IgnorePatternsStr)) {
		return false, nil
	}
	if !service.shouldUploadFile(rule, syncPath, info.Name()) {
		return false, nil
	}
	sourceFingerprint := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if service.trackRecentlyQueued(rule, rel, sourceFingerprint) {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	service.queue.Track(rule.ID, path)
	logDirectoryUploadCandidate(rule, "fsnotify", path, rel, sourceFingerprint, info.Size())
	return true, nil
}

// CheckStableFiles 执行指定规则的一轮稳定性检查。
func (service *Service) CheckStableFiles(rule *models.DirectoryUploadRule) ([]StableFile, error) {
	if service == nil || service.queue == nil {
		return []StableFile{}, nil
	}
	return service.queue.Check(rule)
}

// ScanRule 扫描目录上传规则，把候选视频文件加入稳定性队列。
func (service *Service) ScanRule(ctx context.Context, rule *models.DirectoryUploadRule) (int, error) {
	if service == nil {
		service = NewService(ServiceOptions{})
	}
	startedAt := service.now()
	root := ""
	if rule != nil {
		root = rule.MonitorPath
	}
	accepted, err := service.ensureScanExecutor().runWithSlot(ctx, func(slotCtx context.Context) (int, error) {
		return service.scanRoot(slotCtx, rule, root)
	})
	if rule != nil {
		service.recordRuleRuntimeScan(rule.ID, startedAt, accepted, 0, err)
	}
	return accepted, err
}

// ScanSubtree 扫描监控目录下的新子目录，把候选文件加入稳定性队列。
func (service *Service) ScanSubtree(ctx context.Context, rule *models.DirectoryUploadRule, root string) (accepted int, err error) {
	if service == nil {
		service = NewService(ServiceOptions{})
	}
	startedAt := service.now()
	defer func() {
		if rule != nil {
			service.recordRuleRuntimeScan(rule.ID, startedAt, accepted, 0, err)
		}
	}()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if rule == nil {
		return 0, errors.New("目录监控规则为空")
	}
	if err := ensurePathInMonitor(rule.MonitorPath, root); err != nil {
		return 0, err
	}
	accepted, err = service.ensureScanExecutor().runWithSlot(ctx, func(slotCtx context.Context) (int, error) {
		return service.scanRoot(slotCtx, rule, root)
	})
	if err != nil && errors.Is(err, os.ErrNotExist) {
		return accepted, nil
	}
	return accepted, err
}

// EnqueueScan 提交目录扫描任务，由共享执行器合并重复目录并限制并发。
func (service *Service) EnqueueScan(ctx context.Context, rule *models.DirectoryUploadRule, root string) {
	if service == nil || ctx == nil || ctx.Err() != nil || rule == nil || root == "" {
		return
	}
	executor := service.ensureScanExecutor()
	executor.Enqueue(ctx, scanRequest{rule: rule, root: root})
}

func (service *Service) enqueueRuntimeScan(ctx context.Context, runtime *RuleRuntime, rule *models.DirectoryUploadRule, root string) {
	if service == nil || runtime == nil || ctx == nil || ctx.Err() != nil || rule == nil || root == "" {
		return
	}
	executor := service.ensureScanExecutor()
	executor.Enqueue(ctx, scanRequest{
		rule: rule,
		root: root,
		scan: func(scanCtx context.Context, scanRule *models.DirectoryUploadRule, scanRoot string) (int, error) {
			return service.scanSubtreeWithRuntime(scanCtx, runtime, scanRule, scanRoot)
		},
	})
}

func (service *Service) enqueuePollingSnapshotScan(
	ctx context.Context,
	runtime *RuleRuntime,
	rule *models.DirectoryUploadRule,
	root string,
	mode pollingSnapshotScanMode,
) {
	if service == nil || runtime == nil || ctx == nil || ctx.Err() != nil || rule == nil || root == "" {
		return
	}
	executor := service.ensureScanExecutor()
	executor.Enqueue(ctx, scanRequest{
		rule: rule,
		root: root,
		scan: func(scanCtx context.Context, scanRule *models.DirectoryUploadRule, scanRoot string) (int, error) {
			return service.scanPollingSnapshot(scanCtx, runtime, scanRule, scanRoot, mode)
		},
	})
}

func (service *Service) ensureScanExecutor() *scanExecutor {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	if service.scanExecutor == nil {
		service.scanExecutor = newScanExecutor(service.ScanSubtree)
	}
	return service.scanExecutor
}

func (service *Service) scanRoot(ctx context.Context, rule *models.DirectoryUploadRule, root string) (int, error) {
	if service == nil {
		service = NewService(ServiceOptions{})
	}
	result, err := service.scanRootWithSnapshotAndTrack(ctx, rule, root, func(rel string, path string, fingerprint string, size int64) {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		service.queue.Track(rule.ID, path)
		logDirectoryUploadCandidate(rule, "scan", path, rel, fingerprint, size)
	})
	return result.Accepted, err
}

func (service *Service) scanRootWithSnapshot(ctx context.Context, rule *models.DirectoryUploadRule, root string) (scanResult, error) {
	return service.scanRootWithSnapshotAndTrack(ctx, rule, root, nil)
}

func (service *Service) scanPollingSnapshot(
	ctx context.Context,
	runtime *RuleRuntime,
	rule *models.DirectoryUploadRule,
	root string,
	mode pollingSnapshotScanMode,
) (int, error) {
	if service == nil {
		service = NewService(ServiceOptions{})
	}
	startedAt := service.now()
	if ctx != nil && ctx.Err() != nil {
		err := ctx.Err()
		runtime.recordScan(service.now(), startedAt, 0, 0, err)
		return 0, err
	}
	result, err := service.scanRootWithSnapshot(ctx, rule, root)
	if ctx != nil && ctx.Err() != nil {
		if err == nil {
			err = ctx.Err()
		}
		runtime.recordScan(service.now(), startedAt, result.Accepted, result.Accepted, err)
		return 0, err
	}
	if mode == pollingSnapshotDiff && runtime.isPollingBaselinePending() {
		if err == nil {
			runtime.establishPollingBaseline(sanitizePollingSnapshot(rule, result.Snapshot))
		}
		runtime.recordScan(service.now(), startedAt, result.Accepted, result.Accepted, err)
		return 0, err
	}
	tracked := service.applyPollingSnapshotResultWithContext(ctx, runtime, rule, result, mode, err == nil)
	runtime.recordScan(service.now(), startedAt, result.Accepted, result.Accepted-tracked, err)
	return tracked, err
}

func sanitizePollingSnapshot(rule *models.DirectoryUploadRule, raw map[string]string) map[string]string {
	snapshot := make(map[string]string, len(raw))
	if rule == nil {
		return snapshot
	}
	for rel, fingerprint := range raw {
		cleanRel, _, ok := localPathFromSnapshotRel(rule.MonitorPath, rel)
		if !ok {
			helpers.AppLogger.Warnf("[目录上传] 规则 %d polling snapshot 跳过越界相对路径：%s", rule.ID, rel)
			continue
		}
		snapshot[cleanRel] = fingerprint
	}
	return snapshot
}

func (service *Service) scanSubtreeWithRuntime(
	ctx context.Context,
	runtime *RuleRuntime,
	rule *models.DirectoryUploadRule,
	root string,
) (int, error) {
	if service == nil {
		service = NewService(ServiceOptions{})
	}
	startedAt := service.now()
	if err := ctx.Err(); err != nil {
		runtime.recordScan(service.now(), startedAt, 0, 0, err)
		return 0, err
	}
	if rule == nil {
		err := errors.New("目录监控规则为空")
		runtime.recordScan(service.now(), startedAt, 0, 0, err)
		return 0, err
	}
	if err := ensurePathInMonitor(rule.MonitorPath, root); err != nil {
		runtime.recordScan(service.now(), startedAt, 0, 0, err)
		return 0, err
	}
	accepted, err := service.scanRoot(ctx, rule, root)
	if err != nil && errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	runtime.recordScan(service.now(), startedAt, accepted, 0, err)
	return accepted, err
}

func (service *Service) applyPollingSnapshotResult(
	runtime *RuleRuntime,
	rule *models.DirectoryUploadRule,
	result scanResult,
	mode pollingSnapshotScanMode,
	replaceSnapshot bool,
) int {
	return service.applyPollingSnapshotResultWithContext(context.Background(), runtime, rule, result, mode, replaceSnapshot)
}

func (service *Service) applyPollingSnapshotResultWithContext(
	ctx context.Context,
	runtime *RuleRuntime,
	rule *models.DirectoryUploadRule,
	result scanResult,
	mode pollingSnapshotScanMode,
	replaceSnapshot bool,
) int {
	if service == nil {
		service = NewService(ServiceOptions{})
	}
	if service.queue == nil || runtime == nil || rule == nil {
		return 0
	}
	if ctx != nil && ctx.Err() != nil {
		return 0
	}
	previous := runtime.snapshot()
	snapshot := make(map[string]string, len(result.Snapshot))
	tracked := 0
	for rel, fingerprint := range result.Snapshot {
		if ctx != nil && ctx.Err() != nil {
			return tracked
		}
		cleanRel, localPath, ok := localPathFromSnapshotRel(rule.MonitorPath, rel)
		if !ok {
			helpers.AppLogger.Warnf("[目录上传] 规则 %d polling snapshot 跳过越界相对路径：%s", rule.ID, rel)
			continue
		}
		snapshot[cleanRel] = fingerprint
		if mode == pollingSnapshotDiff {
			if previousFingerprint, exists := previous[cleanRel]; exists && previousFingerprint == fingerprint {
				continue
			}
		}
		if ctx != nil && ctx.Err() != nil {
			return tracked
		}
		service.queue.Track(rule.ID, localPath)
		logDirectoryUploadCandidate(rule, "polling", localPath, cleanRel, fingerprint, directoryUploadFingerprintSize(fingerprint))
		tracked++
	}
	if replaceSnapshot && (ctx == nil || ctx.Err() == nil) {
		runtime.replaceSnapshot(snapshot)
	}
	return tracked
}

func localPathFromSnapshotRel(monitorPath string, rel string) (string, string, bool) {
	monitorPath = filepath.Clean(monitorPath)
	rel = pathpkg.Clean(rel)
	if pathpkg.IsAbs(rel) {
		return "", "", false
	}
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return "", "", false
	}
	if os.PathSeparator == '\\' && strings.Contains(rel, "\\") {
		return "", "", false
	}
	if rel == "" || rel == "." {
		return ".", monitorPath, true
	}
	localPath := filepath.Clean(filepath.Join(monitorPath, filepath.FromSlash(rel)))
	if err := ensurePathInMonitor(monitorPath, localPath); err != nil {
		return "", "", false
	}
	return rel, localPath, true
}

func logDirectoryUploadCandidate(rule *models.DirectoryUploadRule, source string, filePath string, rel string, fingerprint string, size int64) {
	if helpers.AppLogger == nil || rule == nil {
		return
	}
	helpers.AppLogger.Infof(
		"[目录上传] 监控到候选文件：rule_id=%d source=%s path=%s relative_path=%s size=%d fingerprint=%s",
		rule.ID,
		source,
		filePath,
		filepath.ToSlash(rel),
		size,
		fingerprint,
	)
}

func directoryUploadFingerprintSize(fingerprint string) int64 {
	parts := strings.Split(fingerprint, ":")
	if len(parts) < 3 || parts[0] != "v1" {
		return 0
	}
	size, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return 0
	}
	return size
}

// walkDirectory 是目录遍历入口，测试可替换它以注入确定的遍历错误；生产固定为 filepath.WalkDir。
var walkDirectory = filepath.WalkDir

// evalSymlinks 是符号链接解析入口，测试可替换它以校验调用次数与边界错误；生产固定为 filepath.EvalSymlinks。
var evalSymlinks = filepath.EvalSymlinks

// lstatFile 是符号链接根检测入口，测试可替换它以跨平台覆盖符号链接监控根遍历；生产固定为 os.Lstat。
var lstatFile = os.Lstat

func (service *Service) scanRootWithSnapshotAndTrack(
	ctx context.Context,
	rule *models.DirectoryUploadRule,
	root string,
	track scanTrackFunc,
) (scanResult, error) {
	if service == nil {
		service = NewService(ServiceOptions{})
	}
	validated, err := service.validateScanRoot(ctx, rule, root)
	if err != nil {
		return scanResult{Snapshot: map[string]string{}}, err
	}
	syncPath := validated.syncPath
	monitorPath := validated.monitorPath
	monitorRealRoot := validated.monitorRealRoot
	root = validated.root
	walkRoot := resolveSymlinkWalkRootWithResolved(root, validated.rootReal)

	result := scanResult{Snapshot: map[string]string{}}
	ignorePatterns := parseIgnorePatterns(rule.IgnorePatternsStr)
	walkErr := walkDirectory(walkRoot, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		logicalPath, err := mapWalkedPathToLogical(root, walkRoot, path)
		if err != nil {
			return err
		}
		rel, err := relativePathInMonitor(monitorPath, logicalPath)
		if err != nil {
			return err
		}
		entryName := entry.Name()
		if walkRoot != root && logicalPath == root {
			entryName = filepath.Base(logicalPath)
		}
		if entry.IsDir() {
			if rel != "." {
				if shouldIgnorePath(rel, entryName, true, ignorePatterns) {
					return filepath.SkipDir
				}
				if !rule.Recursive {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !rule.Recursive && isNestedRelativePath(rel) {
			return nil
		}
		if shouldIgnorePath(rel, entryName, false, ignorePatterns) || !service.shouldUploadFile(rule, syncPath, entryName) {
			return nil
		}
		// 使用 os.Stat 跟随 symlink，保持 snapshot fingerprint 与稳定性处理语义一致。
		info, err := statFileWithinResolvedMonitor(monitorPath, monitorRealRoot, logicalPath)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			if shouldSkipMonitorBoundaryError(err) {
				return nil
			}
			return err
		}
		if info.IsDir() {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		fingerprint := models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
		result.Snapshot[rel] = fingerprint
		result.Accepted++
		if track != nil {
			track(rel, logicalPath, fingerprint, info.Size())
		}
		return nil
	})
	if walkErr != nil {
		return result, walkErr
	}
	return result, nil
}

func (service *Service) validateScanRoot(ctx context.Context, rule *models.DirectoryUploadRule, root string) (validatedScanRoot, error) {
	if ctx == nil {
		return validatedScanRoot{}, errors.New("扫描上下文为空")
	}
	if err := ctx.Err(); err != nil {
		return validatedScanRoot{}, err
	}
	if rule == nil {
		return validatedScanRoot{}, errors.New("目录监控规则为空")
	}
	syncPath, _, err := resolveRuleSyncPath(rule)
	if err != nil {
		return validatedScanRoot{}, err
	}
	if strings.TrimSpace(rule.MonitorPath) == "" {
		return validatedScanRoot{}, errors.New("监控目录不能为空")
	}
	if strings.TrimSpace(root) == "" {
		return validatedScanRoot{}, errors.New("扫描目录不能为空")
	}
	monitorPath := filepath.Clean(rule.MonitorPath)
	root = filepath.Clean(root)
	if err := ensurePathInMonitor(monitorPath, root); err != nil {
		return validatedScanRoot{}, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return validatedScanRoot{}, fmt.Errorf("读取监控目录失败：%w", err)
	}
	if !info.IsDir() {
		return validatedScanRoot{}, fmt.Errorf("监控路径不是目录：%s", root)
	}
	monitorRealRoot, err := resolveMonitorRoot(monitorPath)
	if err != nil {
		return validatedScanRoot{}, err
	}
	rootReal := monitorRealRoot
	if root != monitorPath {
		rootReal, err = ensurePathResolvesWithinResolvedMonitor(monitorRealRoot, root)
		if err != nil {
			return validatedScanRoot{}, err
		}
	}
	return validatedScanRoot{
		syncPath:        syncPath,
		monitorPath:     monitorPath,
		monitorRealRoot: monitorRealRoot,
		root:            root,
		rootReal:        rootReal,
	}, nil
}

func (service *Service) remote(ctx context.Context, rule *models.DirectoryUploadRule) (RemoteClient, error) {
	service.mutex.Lock()
	client := service.remoteClient
	cache := service.dirCache
	service.mutex.Unlock()
	if client != nil {
		return client, nil
	}
	return newRemoteClient(ctx, rule, cache)
}

func (service *Service) isProcessed(rule *models.DirectoryUploadRule, rel string, signature string) bool {
	key := processedKey(rule.ID, rel, signature)
	now := service.now()
	service.mutex.Lock()
	defer service.mutex.Unlock()
	item, ok := service.processed[key]
	if !ok {
		return false
	}
	if !item.expiresAt.IsZero() && now.After(item.expiresAt) {
		delete(service.processed, key)
		return false
	}
	return true
}

func (service *Service) markProcessed(rule *models.DirectoryUploadRule, rel string, signature string) {
	key := processedKey(rule.ID, rel, signature)
	ttl := time.Duration(rule.ProcessedCacheTTLSeconds) * time.Second
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	service.mutex.Lock()
	defer service.mutex.Unlock()
	service.processed[key] = processedFile{expiresAt: service.now().Add(ttl)}
}

func (service *Service) trackRecentlyQueued(rule *models.DirectoryUploadRule, rel string, signature string) bool {
	if service == nil || rule == nil {
		return false
	}
	key := processedKey(rule.ID, rel, signature)
	ttl := time.Duration(rule.ProcessedCacheTTLSeconds) * time.Second
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	now := time.Now()
	if service.now != nil {
		now = service.now()
	}
	service.mutex.Lock()
	defer service.mutex.Unlock()
	if service.recentlyQueued == nil {
		service.recentlyQueued = make(map[string]processedFile)
	}
	if len(service.recentlyQueued) > 0 {
		sweepThreshold := max(service.recentlyQueuedSweepAtLen, recentlyQueuedSweepInitialCapacity)
		shouldSweep := service.lastRecentlyQueuedCleanup.IsZero() ||
			now.Sub(service.lastRecentlyQueuedCleanup) >= recentlyQueuedSweepInterval ||
			len(service.recentlyQueued) >= sweepThreshold
		if shouldSweep {
			cleanupExpiredProcessedFileMap(service.recentlyQueued, now)
			service.lastRecentlyQueuedCleanup = now
			service.recentlyQueuedSweepAtLen = max(recentlyQueuedSweepInitialCapacity, len(service.recentlyQueued)*2)
		}
	}
	if item, ok := service.recentlyQueued[key]; ok {
		if item.expiresAt.IsZero() || now.Before(item.expiresAt) || now.Equal(item.expiresAt) {
			return true
		}
		delete(service.recentlyQueued, key)
	}
	service.recentlyQueued[key] = processedFile{expiresAt: now.Add(ttl)}
	return false
}

func (service *Service) cleanupExpiredMemoryCaches(now time.Time) {
	if service == nil {
		return
	}
	service.mutex.Lock()
	cleanupExpiredProcessedFileMap(service.processed, now)
	cleanupExpiredProcessedFileMap(service.recentlyQueued, now)
	service.lastRecentlyQueuedCleanup = now
	service.recentlyQueuedSweepAtLen = max(recentlyQueuedSweepInitialCapacity, len(service.recentlyQueued)*2)
	dirCache := service.dirCache
	service.mutex.Unlock()
	if dirCache != nil {
		dirCache.PruneExpired(now)
	}
}

func cleanupExpiredProcessedFileMap(items map[string]processedFile, now time.Time) {
	for key, file := range items {
		if !file.expiresAt.IsZero() && now.After(file.expiresAt) {
			delete(items, key)
		}
	}
}

func processedKey(ruleID uint, rel string, sourceFingerprint string) string {
	return fmt.Sprintf("%d:%s:%s", ruleID, filepath.ToSlash(strings.ReplaceAll(rel, "\\", "/")), sourceFingerprint)
}
