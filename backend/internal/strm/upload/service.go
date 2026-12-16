package directoryupload

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/clients"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	configruntime "qmediasync/internal/config/runtime"
	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/transfer"
)

// RemoteDirectory 是目录监控上传目标目录。
type RemoteDirectory struct {
	ID   string
	Path string
}

// RemoteFile 是目录监控上传前检查到的远端文件。
type RemoteFile struct {
	ID       string
	PickCode string
	SHA1     string
	MD5      string
	Name     string
	Path     string
	Size     int64
	Mtime    int64
}

// RemoteClient 封装目录监控创建上传任务前需要的远端能力。
type RemoteClient interface {
	EnsureDir(ctx context.Context, rule *models.DirectoryUploadRule, relativeDir string) (RemoteDirectory, error)
	FindFile(ctx context.Context, parentID string, fileName string) (*RemoteFile, error)
	DeleteFile(ctx context.Context, parentID string, fileID string) error
}

var errStableFileNoRetry = errors.New("稳定文件不再重试")
var errPathResolvedOutsideMonitor = errors.New("文件真实路径越界")

var defaultIgnoredFileSuffixes = []string{
	".part",
	".tmp",
	".download",
	".aria2",
	".torrent",
}

var defaultIgnoredRecycleDirNames = map[string]struct{}{
	"@recycle": {},
	"#recycle": {},
	".trash":   {},
	".trashes": {},
}

// HandleStableFileOptions 是处理稳定文件的内部选项。
type HandleStableFileOptions struct {
	Force          bool
	replacedRemote bool
}

type handleStableFileOptions = HandleStableFileOptions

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

type remoteDirCacheEntry struct {
	dirID     string
	expiresAt time.Time
}

type remoteDirCache struct {
	mu         sync.Mutex
	now        func() time.Time
	ttl        time.Duration
	maxEntries int
	entries    map[string]remoteDirCacheEntry
}

func newRemoteDirCache(now func() time.Time, ttl time.Duration) *remoteDirCache {
	return newRemoteDirCacheWithLimit(now, ttl, defaultRemoteDirCacheMaxEntries)
}

func newRemoteDirCacheWithLimit(now func() time.Time, ttl time.Duration, maxEntries int) *remoteDirCache {
	if now == nil {
		now = time.Now
	}
	if ttl <= 0 {
		ttl = defaultRemoteDirCacheTTL
	}
	if maxEntries <= 0 {
		maxEntries = defaultRemoteDirCacheMaxEntries
	}
	return &remoteDirCache{
		now:        now,
		ttl:        ttl,
		maxEntries: maxEntries,
		entries:    make(map[string]remoteDirCacheEntry),
	}
}

func (cache *remoteDirCache) Get(accountID uint, remotePath string) (string, bool) {
	if cache == nil || accountID == 0 || remotePath == "" {
		return "", false
	}
	key := fmt.Sprintf("%d:%s", accountID, remotePath)
	now := cache.now()
	cache.mu.Lock()
	defer cache.mu.Unlock()
	entry, ok := cache.entries[key]
	if !ok {
		return "", false
	}
	if !entry.expiresAt.IsZero() && now.After(entry.expiresAt) {
		delete(cache.entries, key)
		return "", false
	}
	return entry.dirID, entry.dirID != ""
}

func (cache *remoteDirCache) Set(accountID uint, remotePath string, dirID string) {
	if cache == nil || accountID == 0 || remotePath == "" || dirID == "" {
		return
	}
	key := fmt.Sprintf("%d:%s", accountID, remotePath)
	now := cache.now()
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if _, exists := cache.entries[key]; !exists && cache.maxEntries > 0 && len(cache.entries) >= cache.maxEntries {
		cache.pruneExpiredLocked(now)
		for len(cache.entries) >= cache.maxEntries {
			var oldestKey string
			var oldestExp time.Time
			first := true
			for k, e := range cache.entries {
				if first || e.expiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = e.expiresAt
					first = false
				}
			}
			if first {
				break
			}
			delete(cache.entries, oldestKey)
		}
	}
	cache.entries[key] = remoteDirCacheEntry{
		dirID:     dirID,
		expiresAt: now.Add(cache.ttl),
	}
}

func (cache *remoteDirCache) PruneExpired(now time.Time) {
	if cache == nil {
		return
	}
	if now.IsZero() {
		now = cache.now()
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.pruneExpiredLocked(now)
}

func (cache *remoteDirCache) pruneExpiredLocked(now time.Time) {
	for key, entry := range cache.entries {
		if !entry.expiresAt.IsZero() && now.After(entry.expiresAt) {
			delete(cache.entries, key)
		}
	}
}

type ruleExtensionMatcher struct {
	ruleUploadMetadata bool
	ruleVideoExtsJSON  string
	ruleMetaExtsJSON   string
	syncPathID         uint
	inheritsVideo      bool
	inheritsMeta       bool
	videoExts          map[string]struct{}
	metaExts           map[string]struct{}
	sortedExts         []string
}

func (matcher *ruleExtensionMatcher) matches(name string) bool {
	if matcher == nil {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	if ext == "" {
		return false
	}
	if _, ok := matcher.videoExts[ext]; ok {
		return true
	}
	if matcher.ruleUploadMetadata {
		if _, ok := matcher.metaExts[ext]; ok {
			return true
		}
	}
	return false
}

func (matcher *ruleExtensionMatcher) inheritsGlobal() bool {
	if matcher == nil {
		return false
	}
	return matcher.inheritsVideo || (matcher.ruleUploadMetadata && matcher.inheritsMeta)
}

func (matcher *ruleExtensionMatcher) matchesRuleMeta(rule *models.DirectoryUploadRule) bool {
	if matcher == nil || rule == nil {
		return false
	}
	return matcher.ruleUploadMetadata == rule.UploadMetadata &&
		matcher.ruleVideoExtsJSON == rule.VideoExtsJSON &&
		matcher.ruleMetaExtsJSON == rule.MetaExtsJSON &&
		matcher.syncPathID == rule.SyncPathIDValue()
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

	reloadMu       sync.Mutex
	pollingSlotSeq atomic.Uint64
	dirCache       *remoteDirCache

	mutex                     sync.Mutex
	stopped                   bool
	stopCancel                context.CancelFunc
	processed                 map[string]processedFile
	recentlyQueued            map[string]processedFile
	lastRecentlyQueuedCleanup time.Time
	recentlyQueuedSweepAtLen  int
	ruleMatchers              map[uint]*ruleExtensionMatcher
	runtimes                  []*RuleRuntime
	loadedRules               []directoryUploadRuleConfig
	runContext                context.Context
	scanExecutor              *scanExecutor
	scheduler                 *StabilityScheduler
	mux                       *watchMultiplexer
	cleanupCancel             context.CancelFunc
	cleanupDone               chan struct{}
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

// HandleStableFile 为已稳定的本地文件创建上传任务。
func (service *Service) HandleStableFile(ctx context.Context, rule *models.DirectoryUploadRule, filePath string) error {
	return service.handleStableFile(ctx, rule, filePath, handleStableFileOptions{})
}

func (service *Service) handleStableFile(ctx context.Context, rule *models.DirectoryUploadRule, filePath string, options handleStableFileOptions) error {
	if service == nil {
		service = NewService(ServiceOptions{})
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if rule == nil {
		return errors.New("目录监控规则为空")
	}
	filePath = filepath.Clean(filePath)
	info, err := statFileWithinMonitor(rule.MonitorPath, filePath)
	if err != nil {
		if errors.Is(err, errPathResolvedOutsideMonitor) {
			return fmt.Errorf("%w：%w", errStableFileNoRetry, err)
		}
		return fmt.Errorf("读取稳定文件失败：%w", err)
	}
	if info.IsDir() {
		return nil
	}
	syncPath, syncPathID, err := resolveRuleSyncPath(rule)
	if err != nil {
		return fmt.Errorf("%w：%w", errStableFileNoRetry, err)
	}
	if !service.shouldUploadFile(rule, syncPath, info.Name()) {
		return nil
	}
	rel, err := safeRelativePath(rule.MonitorPath, filePath)
	if err != nil {
		return err
	}
	plan, err := service.buildTriggerPlan(ctx, rule, rel, filePath, info, options)
	if err != nil {
		return err
	}
	if plan.skip {
		return nil
	}
	sourceState := plan.sourceState

	relativeDir := filepath.ToSlash(filepath.Dir(rel))
	if relativeDir == "." {
		relativeDir = ""
	}
	remoteClient, err := service.remote(ctx, rule)
	if err != nil {
		return err
	}
	remoteDir, err := remoteClient.EnsureDir(ctx, rule, relativeDir)
	if err != nil {
		return fmt.Errorf("确认远端目录失败：%w", err)
	}
	fileName := info.Name()
	remoteFilePath := cleanRemoteFilePath(rule.RemoteRootPath, rel)
	var ruleIDPtr *uint
	if rule.ID > 0 {
		ruleIDPtr = models.UintPtr(rule.ID)
	}
	sourceType := rule.SourceType
	if sourceType == "" && syncPath != nil && syncPath.SourceType != "" {
		sourceType = syncPath.SourceType
	}
	if sourceType == "" && rule.AccountId > 0 && db.Db != nil {
		account, err := models.GetAccountByIDContext(ctx, rule.AccountId)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
		} else if account != nil && account.SourceType != "" {
			sourceType = account.SourceType
		}
	}
	if sourceType == "" {
		sourceType = models.SourceType115
	}
	remoteParentID := ""
	if sourceType == models.SourceType115 {
		remoteParentID = remoteDir.ID
	}
	task := &models.DbUploadTask{
		Source:                models.UploadSourceDirectoryMonitor,
		AccountId:             rule.AccountId,
		SyncPathId:            syncPathID,
		DirectoryUploadRuleId: ruleIDPtr,
		SourceType:            sourceType,
		LocalFullPath:         filePath,
		RelativePath:          filepath.ToSlash(rel),
		SourceFingerprint:     sourceState.sourceFingerprint,
		RemoteFullPath:        remoteFilePath,
		RemotePathId:          remoteParentID,
		FileName:              fileName,
		Status:                models.UploadStatusPending,
		FileSize:              sourceState.fileSize,
		LocalMtime:            info.ModTime().UTC().UnixMilli(),
		LocalMtimeNs:          sourceState.mtimeNs,
		UploadResult:          models.UploadResultUnknown,
		SourceCleanupStatus:   cleanupInitialStatus(rule),
	}

	remoteFile, err := remoteClient.FindFile(ctx, remoteDir.ID, fileName)
	if err != nil {
		return fmt.Errorf("检查远端同名文件失败：%w", err)
	}
	if err := ensureStableFileStillWithinMonitor(rule.MonitorPath, filePath); err != nil {
		return err
	}
	replacedRemote := false
	if hasRemoteFile(remoteFile) {
		if isSameRemoteFile(remoteFile, filePath, info.Size()) {
			task.Status = models.UploadStatusCompleted
			task.UploadResult = models.UploadResultRemoteExists
			task.UploadedBytes = info.Size()
			task.RemoteFileId = remoteFile.ID
			task.RemotePickCode = remoteFile.PickCode
			task.RemoteSha1 = remoteFile.SHA1
			task.RemoteMd5 = remoteFile.MD5
			task.EndTime = service.now().UTC().UnixMilli()
			created, err := service.createDirectoryUploadTaskWithProcessedClaim(task, rule, rel, filePath, sourceState, options)
			if err != nil {
				return err
			}
			if !created {
				return nil
			}
			if err := transfer.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(ctx, task); err != nil {
				if !rule.StrmEnabled {
					return fmt.Errorf("完成纯上传远端已存在文件后处理失败：%w", err)
				}
				return fmt.Errorf("创建 STRM 生成任务失败：%w", err)
			}
			if rule.StrmEnabled {
				logDirectoryUploadRemoteExistsStrmTask(rule, task, latestStrmGenerationTaskIDForUpload(task.ID))
			} else if helpers.AppLogger != nil {
				helpers.AppLogger.Infof(
					"[目录上传] 远端已存在同内容文件，纯上传模式跳过 STRM 生成：rule_id=%d upload_task_id=%d path=%s remote_path=%s remote_file_id=%s cleanup_status=%s",
					rule.ID,
					task.ID,
					task.LocalFullPath,
					task.RemoteFullPath,
					task.RemoteFileId,
					task.SourceCleanupStatus,
				)
			}
			service.markProcessed(rule, rel, sourceState.sourceFingerprint)
			return nil
		}

		switch rule.OverwriteMode {
		case "", models.DirectoryUploadOverwriteSkipSame:
			if err := service.upsertDirectoryUploadProcessed(rule, rel, filePath, sourceState, models.DirectoryUploadProcessedResultSkippedExisting, 0); err != nil {
				return fmt.Errorf("记录跳过已有远端文件失败：%w", err)
			}
			service.markProcessed(rule, rel, sourceState.sourceFingerprint)
			return nil
		case models.DirectoryUploadOverwriteFailConflict:
			if err := service.upsertDirectoryUploadProcessed(rule, rel, filePath, sourceState, models.DirectoryUploadProcessedResultFailed, 0); err != nil {
				return fmt.Errorf("记录远端同名冲突失败：%w", err)
			}
			return fmt.Errorf("%w：远端已存在同名文件且大小或内容校验不一致：%s", errStableFileNoRetry, remoteFilePath)
		case models.DirectoryUploadOverwriteReplaceConflict:
			if snapStatus, err := directoryUploadRuleSnapshotStatusWithDB(db.Db, rule); err != nil {
				return fmt.Errorf("复核目录监控规则状态失败：%w", err)
			} else if snapStatus != directoryUploadRuleSnapshotMatched {
				return nil
			}
			existingActive, err := models.FindActiveUploadTaskByRemoteTarget(ctx, task.SourceType, task.AccountId, task.RemotePathId, task.FileName, task.RemoteFullPath)
			if err != nil {
				return fmt.Errorf("检查远端目标活跃上传任务失败：%w", err)
			}
			if existingActive != nil {
				return fmt.Errorf("远端目标已存在活跃上传任务（ID=%d），取消覆盖删除", existingActive.ID)
			}
			if written, err := service.writePendingReplaceProcessed(rule, rel, filePath, sourceState); err != nil {
				return fmt.Errorf("记录待覆盖远端文件失败：%w", err)
			} else if !written {
				return nil
			}
			deleteTarget := remoteFileDeleteTarget(sourceType, remoteFile, remoteFilePath, fileName)
			if err := remoteClient.DeleteFile(ctx, remoteDir.ID, deleteTarget); err != nil {
				return fmt.Errorf("删除远端同名文件失败：%w", err)
			}
			replacedRemote = true
			task.ReplacedRemoteFileId = remoteFile.ID
		default:
			return fmt.Errorf("%w：不支持的同名文件处理方式：%s", errStableFileNoRetry, rule.OverwriteMode)
		}
	}

	if err := ensureStableFileStillWithinMonitor(rule.MonitorPath, filePath); err != nil {
		return err
	}
	options.replacedRemote = replacedRemote
	created, err := service.createDirectoryUploadTaskWithProcessedClaim(task, rule, rel, filePath, sourceState, options)
	if err != nil {
		return err
	}
	if !created {
		return nil
	}
	return nil
}

func (service *Service) retryDirectoryUploadStrmEnqueue(uploadTaskID uint) error {
	if uploadTaskID == 0 {
		return errors.New("目录监控上传任务 ID 为空")
	}
	var task models.DbUploadTask
	if err := db.Db.First(&task, uploadTaskID).Error; err != nil {
		return fmt.Errorf("读取目录监控上传任务失败：%w", err)
	}
	if task.Source != models.UploadSourceDirectoryMonitor {
		return fmt.Errorf("上传任务来源不是目录监控：%s", task.Source)
	}
	if task.Status != models.UploadStatusCompleted {
		return fmt.Errorf("目录监控上传任务未完成：%s", task.Status.String())
	}
	return transfer.EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed(context.Background(), &task)
}

func buildProcessedSourceState(rule *models.DirectoryUploadRule, rel string, info os.FileInfo) processedSourceState {
	mtimeNs := info.ModTime().UnixNano()
	scopeHash := models.BuildDirectoryUploadScopeHash(rule)
	return processedSourceState{
		scopeHash:         scopeHash,
		sourceKey:         models.BuildDirectoryUploadSourceKey(scopeHash, rel),
		sourceFingerprint: models.BuildDirectoryUploadSourceFingerprint(info.Size(), mtimeNs),
		fileSize:          info.Size(),
		mtimeNs:           mtimeNs,
	}
}

func updateDirectoryUploadProcessedLastSeen(sourceKey string, lastSeenAt int64) error {
	return db.Db.Model(&models.DirectoryUploadProcessedFile{}).
		Where("source_key = ?", sourceKey).
		Updates(map[string]any{
			"last_seen_at": lastSeenAt,
		}).Error
}

func deleteDirectoryUploadProcessedIfUnchanged(record *models.DirectoryUploadProcessedFile) (bool, error) {
	if record == nil {
		return false, nil
	}
	result := db.Db.
		Where("source_key = ? AND source_fingerprint = ? AND result = ? AND upload_task_id = ?",
			record.SourceKey,
			record.SourceFingerprint,
			record.Result,
			record.UploadTaskId,
		).
		Delete(&models.DirectoryUploadProcessedFile{})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

func hasActiveDirectoryUploadTask(uploadTaskID uint, filePath string) (bool, error) {
	return hasActiveDirectoryUploadTaskWithDB(nil, uploadTaskID, filePath)
}

func hasActiveDirectoryUploadTaskWithDB(tx *gorm.DB, uploadTaskID uint, filePath string) (bool, error) {
	handle := tx
	if handle == nil {
		handle = db.Db
	}
	query := handle.Model(&models.DbUploadTask{}).
		Where("status IN ?", []models.UploadStatus{
			models.UploadStatusPending,
			models.UploadStatusUploading,
			models.UploadStatusRemoteCompletedPendingFinalize,
			models.UploadStatusRemoteCompletedFinalizing,
		})
	if uploadTaskID > 0 {
		query = query.Where("id = ?", uploadTaskID)
	} else {
		query = query.Where("source = ? AND local_full_path = ?", models.UploadSourceDirectoryMonitor, filePath)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return false, err
	}
	return total > 0, nil
}

func (service *Service) createDirectoryUploadTaskWithProcessedClaim(task *models.DbUploadTask, rule *models.DirectoryUploadRule, rel string, filePath string, state processedSourceState, options ...handleStableFileOptions) (bool, error) {
	var option handleStableFileOptions
	if len(options) > 0 {
		option = options[0]
	}
	// 在开启事务前显式把历史 v1 记录迁移为 v2 source_key，保证事务首条语句始终为写操作（避免 SQLite 读锁升级死锁 SQLITE_BUSY）。
	if option.Force {
		legacy, err := models.FindDirectoryUploadProcessedForRule(rule, rel)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return false, fmt.Errorf("查询历史目录监控处理记录失败：%w", err)
		}
		if legacy != nil && legacy.SourceKey != state.sourceKey {
			if _, err := models.BackfillDirectoryUploadProcessedToV2(db.Db, legacy, state.scopeHash, state.sourceKey); err != nil {
				return false, fmt.Errorf("迁移历史目录监控处理记录失败：%w", err)
			}
		}
	}
	var created bool
	unlockCleanup := models.RLockDirectoryUploadCleanup()
	defer unlockCleanup()
	// 在 RLock 内、事务外复核规则快照：既与写锁 LockDirectoryUploadCleanupMutation 严格互斥，
	// 又保持事务首条语句始终为写操作（避免 SQLite 读锁升级死锁 SQLITE_BUSY）。
	snapStatus, err := directoryUploadRuleSnapshotStatusWithDB(db.Db, rule)
	if err != nil {
		unlockCleanup()
		return false, fmt.Errorf("复核目录监控规则状态失败：%w", err)
	}
	detachRule := snapStatus == directoryUploadRuleSnapshotDeleted || snapStatus == directoryUploadRuleSnapshotScopeChanged
	if snapStatus != directoryUploadRuleSnapshotMatched {
		if !option.replacedRemote && strings.TrimSpace(task.ReplacedRemoteFileId) == "" {
			unlockCleanup()
			return false, nil
		}
		// 覆盖上传已删除远端旧文件：此时绝不跨远端 HTTP 持锁，也不静默丢弃补传；
		// 强制关闭本次删源权限后继续创建替代上传任务，确保远端不丢副本且本地不被误删。
		// 当规则已删除或作用域（MonitorPath/RemoteRoot/Account/SourceType）变更时同步脱离规则绑定，
		// 避免执行前按新 MonitorPath 误取消或对已改目标生成失效独立 STRM 任务。
		task.SourceCleanupStatus = models.UploadSourceCleanupStatusNone
		if detachRule {
			task.DirectoryUploadRuleId = nil
		}
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf(
				"[目录上传] 覆盖删除远端旧文件期间规则已变更或停用，已关闭本次删源并继续入队补传：rule_id=%d path=%s remote_path=%s replaced_remote_file_id=%s",
				rule.ID,
				task.LocalFullPath,
				task.RemoteFullPath,
				task.ReplacedRemoteFileId,
			)
		}
	}
	err = db.Db.Transaction(func(tx *gorm.DB) error {
		if detachRule {
			if err := tx.Where("source_key = ? AND result = ? AND upload_task_id = 0", state.sourceKey, models.DirectoryUploadProcessedResultPendingReplace).
				Delete(&models.DirectoryUploadProcessedFile{}).Error; err != nil {
				return err
			}
			if err := models.SaveDirectoryMonitorUploadTaskWithDB(tx, task); err != nil {
				return err
			}
			created = true
			return nil
		}
		claimed, supersededUploadTaskID, err := service.claimDirectoryUploadProcessedWithDB(tx, rule, rel, filePath, state, option)
		if err != nil || !claimed {
			return err
		}
		if err := inheritSupersededUploadTaskStateWithDB(tx, supersededUploadTaskID, task); err != nil {
			return err
		}
		if err := models.SaveDirectoryMonitorUploadTaskWithDB(tx, task); err != nil {
			return err
		}
		initialProcessedResult := models.DirectoryUploadProcessedResultQueued
		if task.UploadResult == models.UploadResultRemoteExists {
			if rule != nil && rule.StrmEnabled {
				initialProcessedResult = models.DirectoryUploadProcessedResultRemoteExistsPendingStrm
			} else {
				initialProcessedResult = models.DirectoryUploadProcessedResultRemoteExists
			}
		}
		if err := service.upsertDirectoryUploadProcessedWithDB(tx, rule, rel, filePath, state, initialProcessedResult, task.ID); err != nil {
			return err
		}
		if err := service.cancelSupersededFailedUploadTaskWithDB(tx, supersededUploadTaskID, task.ID); err != nil {
			return err
		}
		created = true
		return nil
	})
	unlockCleanup()
	if err != nil {
		return false, fmt.Errorf("创建目录监控上传任务失败：%w", err)
	}
	if created {
		models.PublishUploadTaskCreated(task)
		logDirectoryUploadTaskCreated(rule, task)
	}
	return created, nil
}

func logDirectoryUploadTaskCreated(rule *models.DirectoryUploadRule, task *models.DbUploadTask) {
	if helpers.AppLogger == nil || rule == nil || task == nil || task.Status != models.UploadStatusPending {
		return
	}
	helpers.AppLogger.Infof(
		"[目录上传] 已创建上传任务：rule_id=%d upload_task_id=%d path=%s remote_path=%s remote_parent_id=%s size=%d cleanup_status=%s",
		rule.ID,
		task.ID,
		task.LocalFullPath,
		task.RemoteFullPath,
		task.RemotePathId,
		task.FileSize,
		task.SourceCleanupStatus,
	)
}

func logDirectoryUploadRemoteExistsStrmTask(rule *models.DirectoryUploadRule, task *models.DbUploadTask, strmTaskID uint) {
	if helpers.AppLogger == nil || rule == nil || task == nil {
		return
	}
	helpers.AppLogger.Infof(
		"[目录上传] 远端已存在同内容文件，已创建 STRM 后处理任务：rule_id=%d upload_task_id=%d strm_generation_task_id=%d path=%s remote_path=%s remote_file_id=%s",
		rule.ID,
		task.ID,
		strmTaskID,
		task.LocalFullPath,
		task.RemoteFullPath,
		task.RemoteFileId,
	)
}

func latestStrmGenerationTaskIDForUpload(uploadTaskID uint) uint {
	if uploadTaskID == 0 {
		return 0
	}
	var task models.StrmGenerationTask
	if err := db.Db.Where("upload_task_id = ?", uploadTaskID).Order("id DESC").First(&task).Error; err != nil {
		return 0
	}
	return task.ID
}

func (service *Service) claimDirectoryUploadProcessedWithDB(tx *gorm.DB, rule *models.DirectoryUploadRule, rel string, filePath string, state processedSourceState, options handleStableFileOptions) (bool, uint, error) {
	claim := service.newDirectoryUploadProcessedRecord(rule, rel, filePath, state, models.DirectoryUploadProcessedResultQueued, 0)
	insert := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "source_key"}},
		DoNothing: true,
	}).Create(claim)
	if insert.Error != nil {
		return false, 0, insert.Error
	}
	if insert.RowsAffected > 0 {
		return true, 0, nil
	}

	var existing models.DirectoryUploadProcessedFile
	if err := tx.Where("source_key = ?", state.sourceKey).First(&existing).Error; err != nil {
		return false, 0, err
	}
	if existing.SourceFingerprint != state.sourceFingerprint ||
		existing.Result == models.DirectoryUploadProcessedResultFailed {
		claimed, err := service.updateDirectoryUploadProcessedClaimWithDB(tx, &existing, claim)
		if err != nil || claimed {
			return claimed, existing.UploadTaskId, err
		}
		return false, 0, nil
	}
	if existing.Result == models.DirectoryUploadProcessedResultPendingReplace {
		claimed, err := service.updateDirectoryUploadProcessedClaimWithDB(tx, &existing, claim)
		if err != nil || claimed {
			return claimed, existing.UploadTaskId, err
		}
		return false, 0, nil
	}
	if existing.Result == models.DirectoryUploadProcessedResultQueued {
		active, err := hasActiveDirectoryUploadTaskWithDB(tx, existing.UploadTaskId, filePath)
		if err != nil || active {
			return false, 0, err
		}
		claimed, err := service.updateDirectoryUploadProcessedClaimWithDB(tx, &existing, claim)
		if err != nil || claimed {
			return claimed, existing.UploadTaskId, err
		}
		return false, 0, nil
	}
	if options.Force {
		active, err := hasActiveDirectoryUploadTaskWithDB(tx, existing.UploadTaskId, filePath)
		if err != nil || active {
			return false, 0, err
		}
		claimed, err := service.updateDirectoryUploadProcessedClaimWithDB(tx, &existing, claim)
		if err != nil || claimed {
			return claimed, existing.UploadTaskId, err
		}
		return false, 0, nil
	}
	return false, 0, nil
}

func inheritSupersededUploadTaskStateWithDB(tx *gorm.DB, oldUploadTaskID uint, task *models.DbUploadTask) error {
	if tx == nil || oldUploadTaskID == 0 || task == nil ||
		task.UploadResult == models.UploadResultRemoteExists ||
		task.SourceFingerprint == "" {
		return nil
	}
	var oldTask models.DbUploadTask
	err := tx.Select("id", "source_type", "account_id", "remote_full_path", "source_fingerprint", "remote_task_id", "replaced_remote_file_id").
		Where("id = ? AND source = ? AND status = ?", oldUploadTaskID, models.UploadSourceDirectoryMonitor, models.UploadStatusFailed).
		First(&oldTask).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if oldTask.SourceType != task.SourceType ||
		oldTask.AccountId != task.AccountId ||
		oldTask.RemoteFullPath != task.RemoteFullPath {
		return nil
	}
	if task.SourceType == models.SourceTypeOpenList &&
		strings.TrimSpace(task.RemoteTaskId) == "" &&
		oldTask.SourceFingerprint == task.SourceFingerprint {
		if remoteTaskID := strings.TrimSpace(oldTask.RemoteTaskId); remoteTaskID != "" {
			task.RemoteTaskId = remoteTaskID
		}
	}
	if strings.TrimSpace(task.ReplacedRemoteFileId) == "" {
		if replacedID := strings.TrimSpace(oldTask.ReplacedRemoteFileId); replacedID != "" {
			task.ReplacedRemoteFileId = replacedID
		}
	}
	return nil
}

type directoryUploadRuleSnapshotStatus int

const (
	directoryUploadRuleSnapshotMatched directoryUploadRuleSnapshotStatus = iota
	directoryUploadRuleSnapshotChanged
	directoryUploadRuleSnapshotScopeChanged
	directoryUploadRuleSnapshotDeleted
)

func directoryUploadRuleSnapshotStatusWithDB(tx *gorm.DB, snapshot *models.DirectoryUploadRule) (directoryUploadRuleSnapshotStatus, error) {
	if tx == nil || snapshot == nil || snapshot.ID == 0 {
		return directoryUploadRuleSnapshotMatched, nil
	}
	var current models.DirectoryUploadRule
	if err := tx.First(&current, snapshot.ID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return directoryUploadRuleSnapshotDeleted, nil
		}
		if isMissingDirectoryUploadTableErr(err) {
			return directoryUploadRuleSnapshotMatched, nil
		}
		return directoryUploadRuleSnapshotChanged, err
	}
	if filepath.Clean(current.MonitorPath) != filepath.Clean(snapshot.MonitorPath) ||
		cleanRemoteFilePath(current.RemoteRootPath, "") != cleanRemoteFilePath(snapshot.RemoteRootPath, "") ||
		strings.TrimSpace(current.RemoteRootId) != strings.TrimSpace(snapshot.RemoteRootId) ||
		current.AccountId != snapshot.AccountId ||
		current.SourceType != snapshot.SourceType {
		return directoryUploadRuleSnapshotScopeChanged, nil
	}
	if !current.Enabled {
		return directoryUploadRuleSnapshotChanged, nil
	}
	matched := current.SyncPathIDValue() == snapshot.SyncPathIDValue() &&
		current.Recursive == snapshot.Recursive &&
		current.StrmEnabled == snapshot.StrmEnabled &&
		current.DeleteSourceAfterSuccess == snapshot.DeleteSourceAfterSuccess &&
		normalizeOverwriteMode(current.OverwriteMode) == normalizeOverwriteMode(snapshot.OverwriteMode)
	if !matched {
		return directoryUploadRuleSnapshotChanged, nil
	}
	return directoryUploadRuleSnapshotMatched, nil
}

func normalizeOverwriteMode(mode models.DirectoryUploadOverwriteMode) models.DirectoryUploadOverwriteMode {
	if mode == "" {
		return models.DirectoryUploadOverwriteSkipSame
	}
	return mode
}

func isMissingDirectoryUploadTableErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such table") ||
		(strings.Contains(msg, "relation") && strings.Contains(msg, "does not exist"))
}

func (service *Service) cancelSupersededFailedUploadTaskWithDB(tx *gorm.DB, oldUploadTaskID uint, newUploadTaskID uint) error {
	if oldUploadTaskID == 0 || oldUploadTaskID == newUploadTaskID {
		return nil
	}
	now := service.now().UTC().UnixMilli()
	result := tx.Model(&models.DbUploadTask{}).
		Where("id = ? AND source = ? AND status = ?", oldUploadTaskID, models.UploadSourceDirectoryMonitor, models.UploadStatusFailed).
		Updates(map[string]any{
			"status":                models.UploadStatusCancelled,
			"error_message":         fmt.Sprintf("已被新的目录监控上传任务 %d 替代", newUploadTaskID),
			"ended_at":              now,
			"updated_at":            now,
			"source_cleanup_status": models.PendingSourceCleanupToNoneExpr(),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected > 0 {
		return models.DeleteUploadSessionForTaskWithDB(tx, oldUploadTaskID)
	}
	return nil
}

func (service *Service) updateDirectoryUploadProcessedClaimWithDB(tx *gorm.DB, existing *models.DirectoryUploadProcessedFile, claim *models.DirectoryUploadProcessedFile) (bool, error) {
	result := tx.Model(&models.DirectoryUploadProcessedFile{}).
		Where("source_key = ? AND source_fingerprint = ? AND result = ? AND upload_task_id = ?",
			existing.SourceKey,
			existing.SourceFingerprint,
			existing.Result,
			existing.UploadTaskId,
		).
		Updates(map[string]any{
			"rule_id":            claim.RuleId,
			"sync_path_id":       claim.SyncPathId,
			"account_id":         claim.AccountId,
			"scope_hash":         claim.ScopeHash,
			"source_key":         claim.SourceKey,
			"relative_path":      claim.RelativePath,
			"local_full_path":    claim.LocalFullPath,
			"source_fingerprint": claim.SourceFingerprint,
			"file_size":          claim.FileSize,
			"local_mtime_ns":     claim.LocalMtimeNs,
			"result":             claim.Result,
			"upload_task_id":     claim.UploadTaskId,
			"processed_at":       claim.ProcessedAt,
			"last_seen_at":       claim.LastSeenAt,
			"updated_at":         claim.UpdatedAt,
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

func (service *Service) upsertDirectoryUploadProcessed(rule *models.DirectoryUploadRule, rel string, filePath string, state processedSourceState, result models.DirectoryUploadProcessedResult, uploadTaskID uint) error {
	return service.upsertDirectoryUploadProcessedWithDB(db.Db, rule, rel, filePath, state, result, uploadTaskID)
}

func (service *Service) writePendingReplaceProcessed(rule *models.DirectoryUploadRule, rel string, filePath string, state processedSourceState) (bool, error) {
	unlockCleanup := models.RLockDirectoryUploadCleanup()
	defer unlockCleanup()
	// 在 RLock 内、写优先事务外复核规则快照，与规则删除/修改串行互斥，
	// 防止对已删除或已变更规则写入孤儿 pending_replace 或继续发起远端 DeleteFile，且写完即刻释放读锁绝不跨 HTTP。
	snapStatus, err := directoryUploadRuleSnapshotStatusWithDB(db.Db, rule)
	if err != nil {
		unlockCleanup()
		return false, err
	}
	if snapStatus != directoryUploadRuleSnapshotMatched {
		unlockCleanup()
		return false, nil
	}
	err = db.Db.Transaction(func(tx *gorm.DB) error {
		return service.upsertDirectoryUploadProcessedWithDB(tx, rule, rel, filePath, state, models.DirectoryUploadProcessedResultPendingReplace, 0)
	})
	unlockCleanup()
	if err != nil {
		return false, err
	}
	return true, nil
}

func (service *Service) upsertDirectoryUploadProcessedWithDB(tx *gorm.DB, rule *models.DirectoryUploadRule, rel string, filePath string, state processedSourceState, result models.DirectoryUploadProcessedResult, uploadTaskID uint) error {
	record := service.newDirectoryUploadProcessedRecord(rule, rel, filePath, state, result, uploadTaskID)
	return models.UpsertDirectoryUploadProcessedFileWithDB(tx, record)
}

func (service *Service) newDirectoryUploadProcessedRecord(rule *models.DirectoryUploadRule, rel string, filePath string, state processedSourceState, result models.DirectoryUploadProcessedResult, uploadTaskID uint) *models.DirectoryUploadProcessedFile {
	now := service.now().UTC().UnixMilli()
	return &models.DirectoryUploadProcessedFile{
		RuleId:            rule.ID,
		SyncPathId:        rule.SyncPathIDValue(),
		AccountId:         rule.AccountId,
		ScopeHash:         state.scopeHash,
		SourceKey:         state.sourceKey,
		RelativePath:      filepath.ToSlash(rel),
		LocalFullPath:     filePath,
		SourceFingerprint: state.sourceFingerprint,
		FileSize:          state.fileSize,
		LocalMtimeNs:      state.mtimeNs,
		Result:            result,
		UploadTaskId:      uploadTaskID,
		ProcessedAt:       now,
		LastSeenAt:        now,
	}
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

func resolveRuleSyncPath(rule *models.DirectoryUploadRule) (*models.SyncPath, uint, error) {
	if rule == nil {
		return nil, 0, errors.New("目录监控规则为空")
	}
	syncPathID := rule.SyncPathIDValue()
	if syncPathID == 0 {
		return nil, 0, nil
	}
	syncPath := models.GetSyncPathById(syncPathID)
	if syncPath == nil {
		return nil, syncPathID, fmt.Errorf("同步目录不存在：%d", syncPathID)
	}
	return syncPath, syncPathID, nil
}

func loadGlobalStrmDefaults() models.SettingStrm {
	snap := configruntime.Current()
	if snap.Generation > 0 {
		return models.SettingStrm{
			VideoExtArr: slices.Clone(snap.StrmDefaults.VideoExts),
			MetaExtArr:  slices.Clone(snap.StrmDefaults.MetaExts),
		}
	}
	defaults, _ := configsettings.StrmSnapshot()
	return defaults
}

func parseRuleExtensionJSON(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		return nil
	}
	var items []string
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil
	}
	return normalizeExtensionList(items)
}

func normalizeExtensionList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	normalized := make([]string, 0, len(items))
	for _, item := range items {
		ext := strings.ToLower(strings.TrimSpace(item))
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		normalized = append(normalized, ext)
	}
	if len(normalized) == 0 {
		return nil
	}
	slices.Sort(normalized)
	return slices.Compact(normalized)
}

func buildRuleExtensionMatcher(rule *models.DirectoryUploadRule, syncPath *models.SyncPath) *ruleExtensionMatcher {
	defaults := loadGlobalStrmDefaults()
	var videoList []string
	inheritsVideo := false
	if rule != nil {
		videoList = parseRuleExtensionJSON(rule.VideoExtsJSON)
	}
	if len(videoList) == 0 && syncPath != nil && len(syncPath.VideoExtArr) > 0 {
		videoList = normalizeExtensionList(syncPath.VideoExtArr)
	}
	if len(videoList) == 0 {
		videoList = normalizeExtensionList(defaults.VideoExtArr)
		inheritsVideo = true
	}

	var metaList []string
	inheritsMeta := false
	if rule != nil {
		metaList = parseRuleExtensionJSON(rule.MetaExtsJSON)
	}
	if len(metaList) == 0 && syncPath != nil && len(syncPath.MetaExtArr) > 0 {
		metaList = normalizeExtensionList(syncPath.MetaExtArr)
	}
	if len(metaList) == 0 {
		metaList = normalizeExtensionList(defaults.MetaExtArr)
		inheritsMeta = true
	}

	videoSet := make(map[string]struct{}, len(videoList))
	for _, ext := range videoList {
		videoSet[ext] = struct{}{}
	}
	metaSet := make(map[string]struct{}, len(metaList))
	for _, ext := range metaList {
		metaSet[ext] = struct{}{}
	}
	uploadMetadata := rule != nil && rule.UploadMetadata
	sorted := slices.Clone(videoList)
	if uploadMetadata {
		sorted = append(sorted, metaList...)
		slices.Sort(sorted)
		sorted = slices.Compact(sorted)
	}
	var (
		ruleVideoJSON string
		ruleMetaJSON  string
		syncPathID    uint
	)
	if rule != nil {
		ruleVideoJSON = rule.VideoExtsJSON
		ruleMetaJSON = rule.MetaExtsJSON
		syncPathID = rule.SyncPathIDValue()
	}
	return &ruleExtensionMatcher{
		ruleUploadMetadata: uploadMetadata,
		ruleVideoExtsJSON:  ruleVideoJSON,
		ruleMetaExtsJSON:   ruleMetaJSON,
		syncPathID:         syncPathID,
		inheritsVideo:      inheritsVideo,
		inheritsMeta:       inheritsMeta,
		videoExts:          videoSet,
		metaExts:           metaSet,
		sortedExts:         sorted,
	}
}

func (service *Service) setRuleMatcher(rule *models.DirectoryUploadRule, syncPath *models.SyncPath) *ruleExtensionMatcher {
	matcher := buildRuleExtensionMatcher(rule, syncPath)
	if service == nil || rule == nil || rule.ID == 0 {
		return matcher
	}
	service.mutex.Lock()
	if service.ruleMatchers == nil {
		service.ruleMatchers = make(map[uint]*ruleExtensionMatcher)
	}
	service.ruleMatchers[rule.ID] = matcher
	service.mutex.Unlock()
	return matcher
}

func (service *Service) deleteRuleMatcher(ruleID uint) {
	if service == nil || ruleID == 0 {
		return
	}
	service.mutex.Lock()
	delete(service.ruleMatchers, ruleID)
	service.mutex.Unlock()
}

func (service *Service) shouldUploadFile(rule *models.DirectoryUploadRule, syncPath *models.SyncPath, name string) bool {
	if rule == nil {
		return false
	}
	if service != nil && rule.ID > 0 {
		service.mutex.Lock()
		matcher := service.ruleMatchers[rule.ID]
		service.mutex.Unlock()
		if matcher != nil && matcher.matchesRuleMeta(rule) {
			return matcher.matches(name)
		}
	}
	return shouldUploadByRule(rule, syncPath, name)
}

func shouldUploadByRule(rule *models.DirectoryUploadRule, syncPath *models.SyncPath, name string) bool {
	if rule == nil {
		return false
	}
	return buildRuleExtensionMatcher(rule, syncPath).matches(name)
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

func cleanupInitialStatus(rule *models.DirectoryUploadRule) models.UploadSourceCleanupStatus {
	if rule != nil && rule.DeleteSourceAfterSuccess {
		return models.UploadSourceCleanupStatusPending
	}
	return models.UploadSourceCleanupStatusNone
}

func cleanRemoteFilePath(rootPath string, rel string) string {
	return joinRemoteFilePath(rootPath, rel)
}

func joinRemoteFilePath(parentPath string, rel string) string {
	if strings.TrimSpace(parentPath) == "" {
		parentPath = "/"
	} else {
		parentPath = strings.ReplaceAll(parentPath, "\\", "/")
		if !strings.HasPrefix(parentPath, "/") {
			parentPath = "/" + parentPath
		}
	}
	parts := []string{parentPath}
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	return pathpkg.Clean(pathpkg.Join(parts...))
}

func safeRelativePath(basePath string, path string) (string, error) {
	basePath = filepath.Clean(basePath)
	path = filepath.Clean(path)
	rel, err := filepath.Rel(basePath, path)
	if err != nil {
		return "", fmt.Errorf("计算相对路径失败：%w", err)
	}
	if rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." || filepath.IsAbs(rel) {
		return "", fmt.Errorf("文件路径越界：%s", path)
	}
	return filepath.ToSlash(rel), nil
}

func statFileWithinMonitor(monitorPath string, path string) (os.FileInfo, error) {
	if strings.TrimSpace(monitorPath) == "" {
		return nil, errors.New("监控目录不能为空")
	}
	monitorPath = filepath.Clean(monitorPath)
	path = filepath.Clean(path)
	if _, err := relativePathInMonitor(monitorPath, path); err != nil {
		return nil, err
	}
	monitorRealRoot, err := resolveMonitorRoot(monitorPath)
	if err != nil {
		return nil, err
	}
	return statFileWithinResolvedMonitor(monitorPath, monitorRealRoot, path)
}

func statFileWithinResolvedMonitor(monitorPath string, monitorRealRoot string, path string) (os.FileInfo, error) {
	monitorPath = filepath.Clean(monitorPath)
	path = filepath.Clean(path)
	if _, err := relativePathInMonitor(monitorPath, path); err != nil {
		return nil, err
	}
	realPath, err := ensurePathResolvesWithinResolvedMonitor(monitorRealRoot, path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(realPath)
	if err != nil {
		return nil, err
	}
	if base := filepath.Base(path); base != "" && base != info.Name() {
		return namedFileInfo{FileInfo: info, name: base}, nil
	}
	return info, nil
}

func ensureStableFileStillWithinMonitor(monitorPath string, path string) error {
	if _, err := ensurePathResolvesWithinMonitor(monitorPath, path); err != nil {
		if errors.Is(err, errPathResolvedOutsideMonitor) {
			return fmt.Errorf("%w：%w", errStableFileNoRetry, err)
		}
		return fmt.Errorf("校验稳定文件真实路径失败：%w", err)
	}
	return nil
}

func resolveMonitorRoot(monitorPath string) (string, error) {
	if strings.TrimSpace(monitorPath) == "" {
		return "", errors.New("监控目录不能为空")
	}
	monitorPath = filepath.Clean(monitorPath)
	realMonitorPath, err := evalSymlinks(monitorPath)
	if err != nil {
		return "", fmt.Errorf("解析监控目录真实路径失败：%w", err)
	}
	return filepath.Clean(realMonitorPath), nil
}

// resolveSymlinkWalkRootWithResolved 在遍历根本身为符号链接时返回已解析的真实目录路径，
// 使 filepath.WalkDir 能正常向下遍历；当遍历根不是符号链接或 Lstat 失败时保持原路径不变。
func resolveSymlinkWalkRootWithResolved(root string, resolvedRoot string) string {
	root = filepath.Clean(root)
	if strings.TrimSpace(resolvedRoot) == "" {
		return root
	}
	resolvedRoot = filepath.Clean(resolvedRoot)
	if resolvedRoot == root {
		return root
	}
	if linfo, err := lstatFile(root); err == nil && linfo.Mode()&os.ModeSymlink != 0 {
		return resolvedRoot
	}
	return root
}

// resolveSymlinkWalkRoot 在遍历根本身为指向目录的符号链接时解析真实目标目录，
// 避免 filepath.WalkDir 对符号链接根执行 Lstat 后停止向下遍历。
func resolveSymlinkWalkRoot(root string) (string, error) {
	root = filepath.Clean(root)
	linfo, err := lstatFile(root)
	if err != nil || linfo.Mode()&os.ModeSymlink == 0 {
		return root, nil
	}
	resolved, err := evalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("解析符号链接目录失败：%w", err)
	}
	resolved = filepath.Clean(resolved)
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return root, nil
	}
	return resolved, nil
}

// mapWalkedPathToLogical 将在解析后真实根目录 walkRoot 下遍历得到的路径还原回逻辑根 root 下的路径。
func mapWalkedPathToLogical(root string, walkRoot string, walkedPath string) (string, error) {
	if walkRoot == root {
		return walkedPath, nil
	}
	relFromWalkRoot, err := filepath.Rel(walkRoot, walkedPath)
	if err != nil {
		return "", fmt.Errorf("映射遍历路径失败：%w", err)
	}
	if relFromWalkRoot == "." {
		return root, nil
	}
	if relFromWalkRoot == ".." || strings.HasPrefix(relFromWalkRoot, ".."+string(filepath.Separator)) || filepath.IsAbs(relFromWalkRoot) {
		return "", fmt.Errorf("遍历路径越界：%s", walkedPath)
	}
	return filepath.Join(root, relFromWalkRoot), nil
}

func ensurePathResolvesWithinResolvedMonitor(monitorRealRoot string, candidatePath string) (string, error) {
	if strings.TrimSpace(monitorRealRoot) == "" {
		return "", errors.New("监控目录不能为空")
	}
	monitorRealRoot = filepath.Clean(monitorRealRoot)
	candidatePath = filepath.Clean(candidatePath)
	realPath, err := evalSymlinks(candidatePath)
	if err != nil {
		return "", fmt.Errorf("解析源文件真实路径失败：%w", err)
	}
	realPath = filepath.Clean(realPath)
	rel, err := filepath.Rel(monitorRealRoot, realPath)
	if err != nil {
		return "", fmt.Errorf("计算真实路径边界失败：%w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w：%s -> %s", errPathResolvedOutsideMonitor, candidatePath, realPath)
	}
	return realPath, nil
}

func ensurePathResolvesWithinMonitor(monitorPath string, path string) (string, error) {
	if strings.TrimSpace(monitorPath) == "" {
		return "", errors.New("监控目录不能为空")
	}
	monitorPath = filepath.Clean(monitorPath)
	path = filepath.Clean(path)
	if _, err := relativePathInMonitor(monitorPath, path); err != nil {
		return "", err
	}
	realMonitorPath, err := resolveMonitorRoot(monitorPath)
	if err != nil {
		return "", err
	}
	return ensurePathResolvesWithinResolvedMonitor(realMonitorPath, path)
}

func shouldSkipMonitorBoundaryError(err error) bool {
	return errors.Is(err, errPathResolvedOutsideMonitor) || errors.Is(err, os.ErrNotExist)
}

func ensurePathInMonitor(monitorPath string, path string) error {
	_, err := relativePathInMonitor(monitorPath, path)
	return err
}

func relativePathInMonitor(monitorPath string, path string) (string, error) {
	monitorPath = filepath.Clean(monitorPath)
	path = filepath.Clean(path)
	if path == monitorPath {
		return ".", nil
	}
	return safeRelativePath(monitorPath, path)
}

func isNestedRelativePath(rel string) bool {
	rel = pathpkg.Clean(filepath.ToSlash(rel))
	return rel != "." && pathpkg.Dir(rel) != "."
}

func parseIgnorePatterns(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var patterns []string
	if err := json.Unmarshal([]byte(raw), &patterns); err == nil {
		return compactPatterns(patterns)
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ',' || r == ';'
	})
	return compactPatterns(fields)
}

func compactPatterns(patterns []string) []string {
	result := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern != "" {
			result = append(result, pattern)
		}
	}
	return result
}

func shouldIgnorePath(rel string, name string, isDir bool, patterns []string) bool {
	if name == "" {
		return false
	}
	if strings.HasPrefix(name, ".") {
		return true
	}
	lowerName := strings.ToLower(name)
	if isDir && isDefaultRecycleDirName(lowerName) {
		return true
	}
	for _, suffix := range defaultIgnoredFileSuffixes {
		if strings.HasSuffix(lowerName, suffix) {
			return true
		}
	}
	rel = filepath.ToSlash(rel)
	for _, pattern := range patterns {
		if matched, _ := pathpkg.Match(pattern, rel); matched {
			return true
		}
		if matched, _ := pathpkg.Match(pattern, name); matched {
			return true
		}
		if isDir && strings.TrimSuffix(pattern, "/") == rel {
			return true
		}
	}
	return false
}

func isDefaultRecycleDirName(lowerName string) bool {
	_, ok := defaultIgnoredRecycleDirNames[lowerName]
	return ok
}

func hasRemoteFile(remoteFile *RemoteFile) bool {
	if remoteFile == nil {
		return false
	}
	return strings.TrimSpace(remoteFile.ID) != "" ||
		strings.TrimSpace(remoteFile.Path) != "" ||
		strings.TrimSpace(remoteFile.Name) != ""
}

func remoteFileDeleteTarget(sourceType models.SourceType, remoteFile *RemoteFile, remoteFilePath string, fileName string) string {
	switch sourceType {
	case models.SourceTypeBaiduPan:
		if remoteFile != nil && remoteFile.Path != "" {
			return remoteFile.Path
		}
		return remoteFilePath
	case models.SourceTypeOpenList:
		if remoteFile != nil && remoteFile.Name != "" {
			return remoteFile.Name
		}
		return fileName
	default:
		if remoteFile != nil {
			return strings.TrimSpace(remoteFile.ID)
		}
		return ""
	}
}

func isSameRemoteFile(remoteFile *RemoteFile, localPath string, size int64) bool {
	if !hasRemoteFile(remoteFile) {
		return false
	}
	if remoteFile.Size != size {
		return false
	}
	remoteSHA1 := strings.TrimSpace(remoteFile.SHA1)
	remoteMD5 := strings.TrimSpace(remoteFile.MD5)
	if remoteSHA1 == "" && remoteMD5 == "" {
		return false
	}
	if remoteSHA1 != "" {
		localSHA1, err := helpers.FileSHA1(localPath)
		if err != nil || !strings.EqualFold(remoteSHA1, localSHA1) {
			return false
		}
	}
	if remoteMD5 != "" {
		localMD5, err := fileMD5(localPath)
		if err != nil || !strings.EqualFold(remoteMD5, localMD5) {
			return false
		}
	}
	return true
}

func fileMD5(localPath string) (string, error) {
	file, err := os.Open(localPath)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hasher := md5.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func newRemoteClient(ctx context.Context, rule *models.DirectoryUploadRule, cache *remoteDirCache) (RemoteClient, error) {
	if rule == nil {
		return nil, errors.New("目录监控规则为空")
	}
	account, err := models.GetAccountByIDContext(ctx, rule.AccountId)
	if err != nil {
		return nil, fmt.Errorf("获取网盘账号失败：%w", err)
	}
	if account == nil {
		return nil, fmt.Errorf("账号不存在：%d", rule.AccountId)
	}
	sourceType := rule.SourceType
	if sourceType == "" {
		sourceType = account.SourceType
	}
	if sourceType != "" && account.SourceType != "" && sourceType != account.SourceType {
		return nil, fmt.Errorf("目录监控规则来源类型（%s）与账号 %d 类型（%s）不一致", sourceType, account.ID, account.SourceType)
	}
	switch sourceType {
	case models.SourceType115:
		client := clients.Get115Client(account)
		if client == nil {
			return nil, fmt.Errorf("账号 %d 未初始化 115 客户端", rule.AccountId)
		}
		return &open115RemoteClient{client: client, cache: cache}, nil
	case models.SourceTypeBaiduPan:
		client := clients.GetBaiDuPanClient(account)
		if client == nil {
			return nil, fmt.Errorf("账号 %d 未初始化百度网盘客户端", rule.AccountId)
		}
		return &baiduPanRemoteClient{client: client, cache: cache}, nil
	case models.SourceTypeOpenList:
		client := clients.GetOpenListClient(account)
		if client == nil {
			return nil, fmt.Errorf("账号 %d 未初始化 OpenList 客户端", rule.AccountId)
		}
		return &openListRemoteClient{client: client, cache: cache}, nil
	default:
		return nil, fmt.Errorf("不支持的目录监控网盘来源类型：%s", sourceType)
	}
}

type open115RemoteClient struct {
	client *v115open.OpenClient
	cache  *remoteDirCache
}

func (client *open115RemoteClient) EnsureDir(ctx context.Context, rule *models.DirectoryUploadRule, relativeDir string) (RemoteDirectory, error) {
	if client == nil || client.client == nil {
		return RemoteDirectory{}, errors.New("115 远端客户端为空")
	}
	if rule == nil {
		return RemoteDirectory{}, errors.New("目录监控规则为空")
	}
	parentID := rule.RemoteRootId
	if parentID == "" {
		return RemoteDirectory{}, errors.New("远端根目录 ID 为空")
	}
	rootPath := rule.RemoteRootPath
	if strings.TrimSpace(rootPath) == "" {
		rootPath = "/"
	}
	relativeDir = strings.Trim(filepath.ToSlash(relativeDir), "/")
	if relativeDir == "" || relativeDir == "." {
		return RemoteDirectory{ID: parentID, Path: cleanRemoteFilePath(rootPath, "")}, nil
	}

	currentPath := strings.TrimSuffix(cleanRemoteFilePath(rootPath, ""), "/")
	if currentPath == "." {
		currentPath = "/"
	}
	for segment := range strings.SplitSeq(relativeDir, "/") {
		if segment == "" || segment == "." {
			continue
		}
		nextPath := joinRemoteFilePath(currentPath, segment)
		if cachedID, ok := client.cache.Get(rule.AccountId, nextPath); ok {
			parentID = cachedID
			currentPath = nextPath
			continue
		}
		detail, err := client.client.GetFsDetailByPath(ctx, nextPath)
		if err == nil && detail != nil && detail.FileId != "" {
			if detail.FileCategory != v115open.TypeDir {
				return RemoteDirectory{}, fmt.Errorf("远端路径 %s 已存在同名文件", nextPath)
			}
			client.cache.Set(rule.AccountId, nextPath, detail.FileId)
			parentID = detail.FileId
			currentPath = nextPath
			continue
		}
		if err != nil && ctx.Err() != nil {
			return RemoteDirectory{}, ctx.Err()
		}
		createdID, err := client.client.MkDir(ctx, parentID, segment)
		if err != nil {
			if ctx.Err() != nil {
				return RemoteDirectory{}, ctx.Err()
			}
			if existing, recheckErr := client.client.GetFsDetailByPath(ctx, nextPath); recheckErr == nil && existing != nil && existing.FileId != "" {
				if existing.FileCategory != v115open.TypeDir {
					return RemoteDirectory{}, fmt.Errorf("远端路径 %s 已存在同名文件", nextPath)
				}
				client.cache.Set(rule.AccountId, nextPath, existing.FileId)
				parentID = existing.FileId
				currentPath = nextPath
				continue
			}
			return RemoteDirectory{}, fmt.Errorf("创建远端目录 %s 失败：%w", nextPath, err)
		}
		client.cache.Set(rule.AccountId, nextPath, createdID)
		parentID = createdID
		currentPath = nextPath
	}
	return RemoteDirectory{ID: parentID, Path: currentPath}, nil
}

func (client *open115RemoteClient) FindFile(ctx context.Context, parentID string, fileName string) (*RemoteFile, error) {
	if client == nil || client.client == nil {
		return nil, errors.New("115 远端客户端为空")
	}
	if parentID == "" || fileName == "" {
		return nil, nil
	}
	const pageSize = 1150
	for offset := 0; ; offset += pageSize {
		resp, err := client.client.GetFsList(ctx, parentID, true, false, false, offset, pageSize)
		if err != nil {
			return nil, err
		}
		if resp == nil || len(resp.Data) == 0 {
			return nil, nil
		}
		for _, item := range resp.Data {
			if item.FileName != fileName {
				continue
			}
			if item.FileCategory != v115open.TypeFile {
				return nil, fmt.Errorf("%w：远端目标路径已存在同名目录：%s", errStableFileNoRetry, fileName)
			}
			return &RemoteFile{
				ID:       item.FileId,
				PickCode: item.PickCode,
				SHA1:     item.Sha1,
				Size:     item.FileSize,
				Mtime:    helpers.UnixSecondsToMillis(max(item.ModifiedAt(), 0)),
			}, nil
		}
		if len(resp.Data) < pageSize {
			return nil, nil
		}
	}
}

func (client *open115RemoteClient) DeleteFile(ctx context.Context, parentID string, fileID string) error {
	if client == nil || client.client == nil {
		return errors.New("115 远端客户端为空")
	}
	if parentID == "" || fileID == "" {
		return errors.New("远端文件信息为空")
	}
	success, err := client.client.Del(ctx, []string{fileID}, parentID)
	if err != nil {
		return err
	}
	if !success {
		return errors.New("115 删除接口返回失败")
	}
	return nil
}

type baiduPanRemoteClient struct {
	client *baidupan.Client
	cache  *remoteDirCache
}

func (client *baiduPanRemoteClient) EnsureDir(ctx context.Context, rule *models.DirectoryUploadRule, relativeDir string) (RemoteDirectory, error) {
	if client == nil || client.client == nil {
		return RemoteDirectory{}, errors.New("百度网盘远端客户端为空")
	}
	if rule == nil {
		return RemoteDirectory{}, errors.New("目录监控规则为空")
	}
	if strings.TrimSpace(rule.RemoteRootPath) == "" {
		return RemoteDirectory{}, errors.New("远端上传根目录不能为空")
	}
	targetPath := cleanRemoteFilePath(rule.RemoteRootPath, relativeDir)
	if cachedPath, ok := client.cache.Get(rule.AccountId, targetPath); ok {
		return RemoteDirectory{ID: cachedPath, Path: cachedPath}, nil
	}
	exists, err := client.client.PathExists(ctx, targetPath)
	if err == nil && exists {
		client.cache.Set(rule.AccountId, targetPath, targetPath)
		return RemoteDirectory{ID: targetPath, Path: targetPath}, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return RemoteDirectory{}, ctx.Err()
		}
		if !isBaiduPathAbsentError(err) {
			return RemoteDirectory{}, fmt.Errorf("检查远端目录 %s 失败：%w", targetPath, err)
		}
	}
	if targetPath != "/" {
		if mkErr := client.client.Mkdir(ctx, targetPath); mkErr != nil {
			if !isBaiduAlreadyExistsError(mkErr) {
				return RemoteDirectory{}, fmt.Errorf("创建远端目录 %s 失败：%w", targetPath, mkErr)
			}
			existsAfter, checkErr := client.client.PathExists(ctx, targetPath)
			if checkErr != nil {
				if ctx.Err() != nil {
					return RemoteDirectory{}, ctx.Err()
				}
				if !isBaiduPathAbsentError(checkErr) {
					return RemoteDirectory{}, fmt.Errorf("复核远端目录 %s 失败：%w", targetPath, checkErr)
				}
				return RemoteDirectory{}, fmt.Errorf("%w：远端路径 %s 已存在同名非目录条目", errStableFileNoRetry, targetPath)
			}
			if !existsAfter {
				return RemoteDirectory{}, fmt.Errorf("%w：远端路径 %s 已存在同名非目录条目", errStableFileNoRetry, targetPath)
			}
		}
	}
	client.cache.Set(rule.AccountId, targetPath, targetPath)
	return RemoteDirectory{ID: targetPath, Path: targetPath}, nil
}

func (client *baiduPanRemoteClient) FindFile(ctx context.Context, parentPath string, fileName string) (*RemoteFile, error) {
	if client == nil || client.client == nil {
		return nil, errors.New("百度网盘远端客户端为空")
	}
	if strings.TrimSpace(parentPath) == "" || fileName == "" {
		return nil, nil
	}
	const pageSize = 1000
	for start := 0; ; start += pageSize {
		items, err := client.client.GetFileList(ctx, parentPath, 0, 1, int32(start), pageSize)
		if err != nil {
			if isBaiduPathAbsentError(err) {
				return nil, nil
			}
			return nil, err
		}
		if len(items) == 0 {
			return nil, nil
		}
		for _, item := range items {
			if item == nil || item.ServerFilename != fileName {
				continue
			}
			if item.IsDir != 0 {
				return nil, fmt.Errorf("%w：远端目标路径已存在同名目录：%s", errStableFileNoRetry, joinRemoteFilePath(parentPath, fileName))
			}
			fileID := ""
			if item.FsId > 0 {
				fileID = strconv.FormatUint(item.FsId, 10)
			}
			filePath := item.Path
			if filePath == "" {
				filePath = joinRemoteFilePath(parentPath, fileName)
			}
			sizeBytes, err := baidupan.SafeFileSize(item.Size)
			if err != nil {
				return nil, err
			}
			mtimeMs, err := baidupan.SafeUnixSecondsToMilli(item.ServerMtime)
			if err != nil {
				return nil, err
			}
			return &RemoteFile{
				ID:    fileID,
				Name:  item.ServerFilename,
				Path:  filePath,
				Size:  sizeBytes,
				Mtime: mtimeMs,
			}, nil
		}
		if len(items) < pageSize {
			return nil, nil
		}
	}
}

func (client *baiduPanRemoteClient) DeleteFile(ctx context.Context, parentPath string, fileTarget string) error {
	if client == nil || client.client == nil {
		return errors.New("百度网盘远端客户端为空")
	}
	targetPath := fileTarget
	if targetPath == "" || strings.TrimSpace(targetPath) == "" {
		return errors.New("远端文件信息为空")
	}
	if !strings.HasPrefix(targetPath, "/") {
		if strings.TrimSpace(parentPath) == "" {
			return errors.New("远端文件信息为空")
		}
		targetPath = joinRemoteFilePath(parentPath, targetPath)
	}
	return client.client.Del(ctx, []string{targetPath})
}

func isBaiduPathAbsentError(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := errors.AsType[*baidupan.TokenInvalidError](err); ok {
		return false
	}
	if apiErr, ok := errors.AsType[*baidupan.APIError](err); ok && apiErr != nil {
		switch apiErr.Errno {
		case -9, -3, 31066:
			return true
		}
	}
	return false
}

func isBaiduAlreadyExistsError(err error) bool {
	if apiErr, ok := errors.AsType[*baidupan.APIError](err); ok && apiErr != nil {
		return apiErr.Errno == -8 || apiErr.Errno == 31061
	}
	return false
}

type openListRemoteClient struct {
	client *openlist.Client
	cache  *remoteDirCache
}

func (client *openListRemoteClient) EnsureDir(ctx context.Context, rule *models.DirectoryUploadRule, relativeDir string) (RemoteDirectory, error) {
	if client == nil || client.client == nil {
		return RemoteDirectory{}, errors.New("OpenList 远端客户端为空")
	}
	if rule == nil {
		return RemoteDirectory{}, errors.New("目录监控规则为空")
	}
	if strings.TrimSpace(rule.RemoteRootPath) == "" {
		return RemoteDirectory{}, errors.New("远端上传根目录不能为空")
	}
	rootPath := cleanRemoteFilePath(rule.RemoteRootPath, "")
	targetPath := joinRemoteFilePath(rootPath, relativeDir)
	if cachedPath, ok := client.cache.Get(rule.AccountId, targetPath); ok {
		return RemoteDirectory{ID: cachedPath, Path: cachedPath}, nil
	}
	if targetPath == "/" {
		client.cache.Set(rule.AccountId, "/", "/")
		return RemoteDirectory{ID: "/", Path: "/"}, nil
	}
	exists, err := client.ensureOpenListExistingDir(ctx, targetPath)
	if err != nil {
		return RemoteDirectory{}, err
	}
	if exists {
		client.cache.Set(rule.AccountId, targetPath, targetPath)
		return RemoteDirectory{ID: targetPath, Path: targetPath}, nil
	}
	if rootPath != "/" {
		if err := client.ensureSingleDir(ctx, rule.AccountId, rootPath); err != nil {
			return RemoteDirectory{}, err
		}
	}
	currentPath := rootPath
	cleanRel := strings.Trim(filepath.ToSlash(relativeDir), "/")
	if cleanRel != "" && cleanRel != "." {
		for segment := range strings.SplitSeq(cleanRel, "/") {
			if segment == "" || segment == "." {
				continue
			}
			nextPath := joinRemoteFilePath(currentPath, segment)
			if err := client.ensureSingleDir(ctx, rule.AccountId, nextPath); err != nil {
				return RemoteDirectory{}, err
			}
			currentPath = nextPath
		}
	}
	return RemoteDirectory{ID: currentPath, Path: currentPath}, nil
}

func (client *openListRemoteClient) ensureOpenListExistingDir(ctx context.Context, dirPath string) (bool, error) {
	detail, err := client.client.FileDetailContext(ctx, dirPath)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if errors.Is(err, openlist.ErrTokenExpired) {
			return false, err
		}
		return false, nil
	}
	if detail == nil || detail.Name == "" {
		return false, nil
	}
	if !detail.IsDir {
		return false, fmt.Errorf("远端路径 %s 已存在同名文件", dirPath)
	}
	return true, nil
}

func (client *openListRemoteClient) ensureSingleDir(ctx context.Context, accountID uint, dirPath string) error {
	if _, ok := client.cache.Get(accountID, dirPath); ok {
		return nil
	}
	exists, err := client.ensureOpenListExistingDir(ctx, dirPath)
	if err != nil {
		return err
	}
	if exists {
		client.cache.Set(accountID, dirPath, dirPath)
		return nil
	}
	if mkErr := client.client.MkdirContext(ctx, dirPath); mkErr != nil {
		if existsAfter, checkErr := client.ensureOpenListExistingDir(ctx, dirPath); checkErr == nil && existsAfter {
			client.cache.Set(accountID, dirPath, dirPath)
			return nil
		}
		return fmt.Errorf("创建远端目录 %s 失败：%w", dirPath, mkErr)
	}
	client.cache.Set(accountID, dirPath, dirPath)
	return nil
}

func (client *openListRemoteClient) FindFile(ctx context.Context, parentPath string, fileName string) (*RemoteFile, error) {
	if client == nil || client.client == nil {
		return nil, errors.New("OpenList 远端客户端为空")
	}
	if strings.TrimSpace(parentPath) == "" || fileName == "" {
		return nil, nil
	}
	const pageSize = 200
	for page := 1; ; page++ {
		resp, err := client.client.FileList(ctx, parentPath, page, pageSize)
		if err != nil {
			return nil, err
		}
		if resp == nil || len(resp.Content) == 0 {
			return nil, nil
		}
		for _, item := range resp.Content {
			if item.Name != fileName {
				continue
			}
			if item.IsDir {
				return nil, fmt.Errorf("%w：远端目标路径已存在同名目录：%s", errStableFileNoRetry, joinRemoteFilePath(parentPath, fileName))
			}
			sha1, md5Sum := openlist.KnownHashes(item.HashInfoMap)
			var mtime int64
			if parsedMs, parseErr := helpers.ParseRFC3339UnixMilli(item.Modified); parseErr == nil {
				mtime = parsedMs
			}
			return &RemoteFile{
				ID:    strings.TrimSpace(item.ID),
				Name:  item.Name,
				Path:  joinRemoteFilePath(parentPath, item.Name),
				SHA1:  sha1,
				MD5:   md5Sum,
				Size:  item.Size,
				Mtime: mtime,
			}, nil
		}
		if resp.Total <= int64(page*pageSize) || len(resp.Content) < pageSize {
			return nil, nil
		}
	}
}

func (client *openListRemoteClient) DeleteFile(ctx context.Context, parentPath string, fileTarget string) error {
	if client == nil || client.client == nil {
		return errors.New("OpenList 远端客户端为空")
	}
	fileName := fileTarget
	if strings.Contains(fileName, "/") {
		fileName = pathpkg.Base(fileName)
	}
	if strings.TrimSpace(parentPath) == "" || fileName == "" || strings.TrimSpace(fileName) == "" || fileName == "." || fileName == "/" {
		return errors.New("远端文件信息为空")
	}
	return client.client.DelContext(ctx, parentPath, []string{fileName})
}
