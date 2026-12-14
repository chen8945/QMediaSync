package directoryupload

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"

	"github.com/fsnotify/fsnotify"
)

const defaultWatchMuxWorkers = 2

type watchEventKey struct {
	subID uint64
	path  string
}

type multiplexedRuleSub struct {
	id             uint64
	rule           *models.DirectoryUploadRule
	runtime        *RuleRuntime
	ctx            context.Context
	monitorRoot    string
	compareRoot    string
	ignorePatterns []string
	dirs           map[string]struct{}
}

type watchMuxRun struct {
	fsWatcher *fsnotify.Watcher
	stopCh    chan struct{}
	workWake  chan struct{}
	wg        sync.WaitGroup
}

// watchMultiplexer 通过单一共享 fsnotify.Watcher 按监控根前缀多路复用全部活动规则，
// 对同一路径的高频写入事件进行去重合并，并由有界异步工作池在锁外执行磁盘 I/O。
// 锁序约定：fsOpMu 仅用于串行化 OS fsnotify.Watcher 的创建/Add/Remove 与活跃 run 切换，
// 绝不由 runEventLoop / enqueueEvent / broadcastError / popPendingEvent 获取，
// 且必须在 mux.mu 之前获取、在 stopRun(wg.Wait) 之前释放；mux.mu 绝不在调用 fsWatcher 系统调用时持有。
type watchMultiplexer struct {
	service    *Service
	newWatcher func() (*fsnotify.Watcher, error)

	nextSubID atomic.Uint64

	fsOpMu        sync.Mutex
	mu            sync.Mutex
	activeRun     *watchMuxRun
	subs          map[uint64]*multiplexedRuleSub
	watchedDirs   map[string]int
	watchedDirRaw map[string]string
	pending       map[watchEventKey]fsnotify.Op
	order         []watchEventKey
}

func newWatchMultiplexer(service *Service, newWatcher func() (*fsnotify.Watcher, error)) *watchMultiplexer {
	if newWatcher == nil {
		newWatcher = fsnotify.NewWatcher
	}
	return &watchMultiplexer{
		service:       service,
		newWatcher:    newWatcher,
		subs:          make(map[uint64]*multiplexedRuleSub),
		watchedDirs:   make(map[string]int),
		watchedDirRaw: make(map[string]string),
		pending:       make(map[watchEventKey]fsnotify.Op),
	}
}

func (mux *watchMultiplexer) Register(
	ctx context.Context,
	rule *models.DirectoryUploadRule,
	ruleRuntime *RuleRuntime,
	onWatcherReady func(*fsnotify.Watcher, *multiplexedRuleSub),
) (*multiplexedRuleSub, error) {
	if mux == nil {
		return nil, errors.New("watcher 多路复用器为空")
	}
	if rule == nil {
		return nil, errors.New("目录监控规则为空")
	}
	if err := terminalContextError(ctx, nil); err != nil {
		return nil, err
	}

	ruleCopy := *rule
	monitorRoot := filepath.Clean(ruleCopy.MonitorPath)
	sub := &multiplexedRuleSub{
		id:             mux.nextSubID.Add(1),
		rule:           &ruleCopy,
		runtime:        ruleRuntime,
		ctx:            ctx,
		monitorRoot:    monitorRoot,
		compareRoot:    canonicalWatchDirKey(monitorRoot),
		ignorePatterns: parseIgnorePatterns(ruleCopy.IgnorePatternsStr),
		dirs:           make(map[string]struct{}),
	}

	run, fsWatcher, err := mux.attachSub(sub)
	if err != nil {
		return nil, err
	}

	if onWatcherReady != nil {
		onWatcherReady(fsWatcher, sub)
	}

	if err := mux.addRecursiveForSub(ctx, sub, run, monitorRoot); err != nil {
		_ = mux.Unregister(sub)
		return nil, err
	}
	if err := terminalContextError(ctx, nil); err != nil {
		_ = mux.Unregister(sub)
		return nil, err
	}
	return sub, nil
}

func (mux *watchMultiplexer) UpdateRule(sub *multiplexedRuleSub, rule *models.DirectoryUploadRule) {
	if mux == nil || sub == nil || rule == nil {
		return
	}
	ruleCopy := *rule
	mux.mu.Lock()
	if current, ok := mux.subs[sub.id]; ok && current == sub {
		current.rule = &ruleCopy
		current.ignorePatterns = parseIgnorePatterns(ruleCopy.IgnorePatternsStr)
	}
	mux.mu.Unlock()
}

func (mux *watchMultiplexer) Unregister(sub *multiplexedRuleSub) error {
	if mux == nil || sub == nil {
		return nil
	}

	mux.fsOpMu.Lock()
	mux.mu.Lock()
	current, exists := mux.subs[sub.id]
	if !exists || current != sub {
		mux.mu.Unlock()
		mux.fsOpMu.Unlock()
		return nil
	}
	delete(mux.subs, sub.id)

	run := mux.activeRun
	var pathsToRemove []string
	for dirKey := range sub.dirs {
		if rawPath := mux.decrementDirCountLocked(dirKey); rawPath != "" {
			pathsToRemove = append(pathsToRemove, rawPath)
		}
	}
	clear(sub.dirs)

	if len(mux.pending) > 0 {
		filtered := mux.order[:0]
		for _, key := range mux.order {
			if key.subID == sub.id {
				delete(mux.pending, key)
				continue
			}
			filtered = append(filtered, key)
		}
		mux.order = filtered
	}

	var stoppedRun *watchMuxRun
	if len(mux.subs) == 0 && mux.activeRun != nil {
		stoppedRun = mux.activeRun
		mux.activeRun = nil
		clear(mux.watchedDirs)
		clear(mux.watchedDirRaw)
		clear(mux.pending)
		mux.order = nil
	}
	mux.mu.Unlock()

	var removeErr error
	if stoppedRun == nil && run != nil && run.fsWatcher != nil {
		for _, rawPath := range pathsToRemove {
			if err := run.fsWatcher.Remove(rawPath); err != nil &&
				!errors.Is(err, fsnotify.ErrNonExistentWatch) &&
				!errors.Is(err, os.ErrNotExist) &&
				!errors.Is(err, fsnotify.ErrClosed) {
				if removeErr == nil {
					removeErr = err
				}
			}
		}
	}
	mux.fsOpMu.Unlock()

	if stoppedRun != nil {
		if closeErr := mux.stopRun(stoppedRun); closeErr != nil {
			return closeErr
		}
	}
	return removeErr
}

func (mux *watchMultiplexer) Close() error {
	if mux == nil {
		return nil
	}
	mux.fsOpMu.Lock()
	mux.mu.Lock()
	clear(mux.subs)
	clear(mux.watchedDirs)
	clear(mux.watchedDirRaw)
	clear(mux.pending)
	mux.order = nil
	run := mux.activeRun
	mux.activeRun = nil
	mux.mu.Unlock()
	mux.fsOpMu.Unlock()

	if run != nil {
		return mux.stopRun(run)
	}
	return nil
}

func (mux *watchMultiplexer) ActiveSubscriptionCount() int {
	if mux == nil {
		return 0
	}
	mux.mu.Lock()
	defer mux.mu.Unlock()
	return len(mux.subs)
}

func (mux *watchMultiplexer) WatchedDirectoryCount() int {
	if mux == nil {
		return 0
	}
	mux.mu.Lock()
	defer mux.mu.Unlock()
	return len(mux.watchedDirs)
}

func (mux *watchMultiplexer) attachSub(sub *multiplexedRuleSub) (*watchMuxRun, *fsnotify.Watcher, error) {
	mux.fsOpMu.Lock()
	defer mux.fsOpMu.Unlock()

	mux.mu.Lock()
	run := mux.activeRun
	if run != nil {
		mux.subs[sub.id] = sub
		fsWatcher := run.fsWatcher
		mux.mu.Unlock()
		return run, fsWatcher, nil
	}
	mux.mu.Unlock()

	fsWatcher, err := mux.newWatcher()
	if err != nil {
		return nil, nil, err
	}
	run = &watchMuxRun{
		fsWatcher: fsWatcher,
		stopCh:    make(chan struct{}),
		workWake:  make(chan struct{}, 1),
	}

	mux.mu.Lock()
	mux.activeRun = run
	mux.subs[sub.id] = sub
	run.wg.Add(1 + defaultWatchMuxWorkers)
	go mux.runEventLoop(run)
	for range defaultWatchMuxWorkers {
		go mux.runWorker(run)
	}
	mux.mu.Unlock()
	return run, fsWatcher, nil
}

func (mux *watchMultiplexer) stopRun(run *watchMuxRun) error {
	if run == nil {
		return nil
	}
	close(run.stopCh)
	var err error
	if run.fsWatcher != nil {
		err = run.fsWatcher.Close()
	}
	run.wg.Wait()
	return err
}

func (mux *watchMultiplexer) addRecursiveForSub(ctx context.Context, sub *multiplexedRuleSub, run *watchMuxRun, root string) error {
	if err := terminalContextError(ctx, nil); err != nil {
		return err
	}
	root = filepath.Clean(root)
	mux.mu.Lock()
	ruleCopy := *sub.rule
	ignorePatterns := append([]string(nil), sub.ignorePatterns...)
	mux.mu.Unlock()

	walkRoot := root
	if canonicalWatchDirKey(root) == canonicalWatchDirKey(ruleCopy.MonitorPath) {
		var err error
		walkRoot, err = resolveSymlinkWalkRoot(root)
		if err != nil {
			return err
		}
	}

	return filepath.WalkDir(walkRoot, func(path string, entry os.DirEntry, err error) error {
		if err := terminalContextError(ctx, nil); err != nil {
			return err
		}
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		logicalPath, err := mapWalkedPathToLogical(root, walkRoot, path)
		if err != nil {
			return err
		}
		shouldWatch, err := shouldWatchDirectoryForRule(&ruleCopy, logicalPath, ignorePatterns)
		if err != nil {
			return err
		}
		if !shouldWatch {
			return filepath.SkipDir
		}
		if err := terminalContextError(ctx, nil); err != nil {
			return err
		}
		return mux.addDirForSub(sub, run, logicalPath)
	})
}

func (mux *watchMultiplexer) addDirForSub(sub *multiplexedRuleSub, run *watchMuxRun, dirPath string) error {
	dirPath = filepath.Clean(dirPath)
	dirKey := canonicalWatchDirKey(dirPath)

	mux.fsOpMu.Lock()
	defer mux.fsOpMu.Unlock()

	mux.mu.Lock()
	if mux.subs[sub.id] != sub || mux.activeRun != run || run.fsWatcher == nil {
		mux.mu.Unlock()
		return errors.New("watcher 已关闭")
	}
	if _, exists := sub.dirs[dirKey]; exists {
		mux.mu.Unlock()
		return nil
	}
	if mux.watchedDirs[dirKey] > 0 {
		mux.watchedDirs[dirKey]++
		sub.dirs[dirKey] = struct{}{}
		mux.mu.Unlock()
		return nil
	}
	// 预占引用计数并先释放 mux.mu，再执行 OS fsWatcher.Add，避免与 runEventLoop 产生三方 AB-BA 死锁。
	mux.watchedDirs[dirKey] = 1
	mux.watchedDirRaw[dirKey] = dirPath
	sub.dirs[dirKey] = struct{}{}
	mux.mu.Unlock()

	if err := run.fsWatcher.Add(dirPath); err != nil {
		mux.mu.Lock()
		delete(sub.dirs, dirKey)
		if mux.activeRun == run {
			if count := mux.watchedDirs[dirKey]; count <= 1 {
				delete(mux.watchedDirs, dirKey)
				delete(mux.watchedDirRaw, dirKey)
			} else {
				mux.watchedDirs[dirKey] = count - 1
			}
		}
		mux.mu.Unlock()
		return err
	}
	return nil
}

func (mux *watchMultiplexer) removeDirSubtreeForSub(sub *multiplexedRuleSub, run *watchMuxRun, dirPath string) {
	dirKey := canonicalWatchDirKey(dirPath)
	prefix := dirKey
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}

	mux.fsOpMu.Lock()
	defer mux.fsOpMu.Unlock()

	mux.mu.Lock()
	current, exists := mux.subs[sub.id]
	if !exists || current != sub || (run != nil && mux.activeRun != run) {
		mux.mu.Unlock()
		return
	}
	activeRun := mux.activeRun
	var pathsToRemove []string
	for watchedKey := range sub.dirs {
		if watchedKey == dirKey || strings.HasPrefix(watchedKey, prefix) {
			delete(sub.dirs, watchedKey)
			if rawPath := mux.decrementDirCountLocked(watchedKey); rawPath != "" {
				pathsToRemove = append(pathsToRemove, rawPath)
			}
		}
	}
	mux.mu.Unlock()

	if activeRun != nil && activeRun.fsWatcher != nil {
		for _, rawPath := range pathsToRemove {
			_ = activeRun.fsWatcher.Remove(rawPath)
		}
	}
}

func (mux *watchMultiplexer) decrementDirCountLocked(dirKey string) string {
	count, ok := mux.watchedDirs[dirKey]
	if !ok {
		return ""
	}
	if count > 1 {
		mux.watchedDirs[dirKey] = count - 1
		return ""
	}
	delete(mux.watchedDirs, dirKey)
	rawPath := mux.watchedDirRaw[dirKey]
	delete(mux.watchedDirRaw, dirKey)
	return rawPath
}

func (mux *watchMultiplexer) runEventLoop(run *watchMuxRun) {
	defer run.wg.Done()
	for {
		select {
		case <-run.stopCh:
			return
		case event, ok := <-run.fsWatcher.Events:
			if !ok {
				return
			}
			mux.enqueueEvent(run, event)
		case err, ok := <-run.fsWatcher.Errors:
			if !ok {
				return
			}
			mux.broadcastError(run, err)
		}
	}
}

func (mux *watchMultiplexer) enqueueEvent(run *watchMuxRun, event fsnotify.Event) {
	if event.Name == "" {
		return
	}
	cleanPath := filepath.Clean(event.Name)
	comparePath := canonicalWatchDirKey(cleanPath)

	mux.mu.Lock()
	if mux.activeRun != run {
		mux.mu.Unlock()
		return
	}
	matched := mux.matchEventSubsLocked(comparePath)
	enqueued := false
	for _, sub := range matched {
		key := watchEventKey{subID: sub.id, path: cleanPath}
		if prevOp, exists := mux.pending[key]; exists {
			mux.pending[key] = prevOp | event.Op
		} else {
			mux.pending[key] = event.Op
			mux.order = append(mux.order, key)
		}
		enqueued = true
	}
	mux.mu.Unlock()

	if enqueued {
		signalNonBlocking(run.workWake)
	}
}

// matchEventSubsLocked 按监控根前缀匹配所有命中的规则，并按最长前缀优先排序。
func (mux *watchMultiplexer) matchEventSubsLocked(comparePath string) []*multiplexedRuleSub {
	var matched []*multiplexedRuleSub
	for _, sub := range mux.subs {
		if sub == nil || sub.rule == nil {
			continue
		}
		if sub.ctx != nil && sub.ctx.Err() != nil {
			continue
		}
		if matchesWatchRootPrefix(sub.compareRoot, comparePath, sub.rule.Recursive) {
			matched = append(matched, sub)
		}
	}
	if len(matched) > 1 {
		sort.Slice(matched, func(i, j int) bool {
			if len(matched[i].compareRoot) != len(matched[j].compareRoot) {
				return len(matched[i].compareRoot) > len(matched[j].compareRoot)
			}
			return matched[i].id < matched[j].id
		})
	}
	return matched
}

func matchesWatchRootPrefix(compareRoot string, comparePath string, recursive bool) bool {
	if compareRoot == "" || comparePath == "" {
		return false
	}
	if comparePath == compareRoot {
		return true
	}
	prefix := compareRoot
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	if !strings.HasPrefix(comparePath, prefix) {
		return false
	}
	if recursive {
		return true
	}
	rest := comparePath[len(prefix):]
	return rest != "" && !strings.ContainsRune(rest, filepath.Separator)
}

func (mux *watchMultiplexer) broadcastError(run *watchMuxRun, err error) {
	if err == nil {
		return
	}
	mux.mu.Lock()
	if run != nil && mux.activeRun != run {
		mux.mu.Unlock()
		return
	}
	runtimes := make([]*RuleRuntime, 0, len(mux.subs))
	ruleIDs := make([]uint, 0, len(mux.subs))
	for _, sub := range mux.subs {
		if sub == nil {
			continue
		}
		if sub.runtime != nil {
			runtimes = append(runtimes, sub.runtime)
		} else if sub.rule != nil && sub.rule.ID > 0 {
			ruleIDs = append(ruleIDs, sub.rule.ID)
		}
	}
	mux.mu.Unlock()

	for _, rt := range runtimes {
		rt.recordError(err)
	}
	if mux.service != nil {
		for _, ruleID := range ruleIDs {
			mux.service.recordRuleRuntimeError(ruleID, err)
		}
	}
	helpers.AppLogger.Warnf("[目录上传] watcher 错误：%v", err)
}

func (mux *watchMultiplexer) runWorker(run *watchMuxRun) {
	defer run.wg.Done()
	for {
		sub, ctx, ruleCopy, ruleRuntime, event, ok := mux.popPendingEvent(run)
		if !ok {
			select {
			case <-run.stopCh:
				return
			case <-run.workWake:
				continue
			}
		}
		if ctx == nil || ctx.Err() != nil {
			continue
		}
		handleDirectoryWatchEvent(
			ctx,
			mux.service,
			&ruleCopy,
			ruleRuntime,
			event,
			func(addCtx context.Context, dirPath string) error {
				return mux.addRecursiveForSub(addCtx, sub, run, dirPath)
			},
			func(dirPath string) {
				mux.removeDirSubtreeForSub(sub, run, dirPath)
			},
		)
	}
}

func (mux *watchMultiplexer) popPendingEvent(run *watchMuxRun) (
	*multiplexedRuleSub,
	context.Context,
	models.DirectoryUploadRule,
	*RuleRuntime,
	fsnotify.Event,
	bool,
) {
	mux.mu.Lock()
	defer mux.mu.Unlock()
	for len(mux.order) > 0 {
		if mux.activeRun != run {
			return nil, nil, models.DirectoryUploadRule{}, nil, fsnotify.Event{}, false
		}
		key := mux.order[0]
		mux.order = mux.order[1:]
		op, exists := mux.pending[key]
		if !exists {
			continue
		}
		delete(mux.pending, key)
		sub := mux.subs[key.subID]
		if sub == nil || sub.rule == nil {
			continue
		}
		if len(mux.order) > 0 {
			signalNonBlocking(run.workWake)
		}
		return sub, sub.ctx, *sub.rule, sub.runtime, fsnotify.Event{Name: key.path, Op: op}, true
	}
	return nil, nil, models.DirectoryUploadRule{}, nil, fsnotify.Event{}, false
}

func canonicalWatchDirKey(path string) string {
	clean := filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}

func handleDirectoryWatchEvent(
	ctx context.Context,
	service *Service,
	rule *models.DirectoryUploadRule,
	ruleRuntime *RuleRuntime,
	event fsnotify.Event,
	addSubtree func(context.Context, string) error,
	removeWatchedDir func(string),
) {
	if event.Name == "" {
		return
	}
	recordErr := func(err error) {
		if ruleRuntime != nil {
			ruleRuntime.recordError(err)
			return
		}
		if service != nil && rule != nil {
			service.recordRuleRuntimeError(rule.ID, err)
		}
	}

	if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 && rule != nil {
		if canonicalWatchDirKey(event.Name) == canonicalWatchDirKey(rule.MonitorPath) {
			err := errors.New("监控目录已删除或移动，恢复目录后请重新保存设置")
			recordErr(err)
			helpers.AppLogger.Warnf("[目录上传] 规则 %d：%v，目录：%s", rule.ID, err, rule.MonitorPath)
			return
		}
		if removeWatchedDir != nil {
			removeWatchedDir(event.Name)
		}
	}
	if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Rename) == 0 {
		return
	}
	if event.Op&fsnotify.Create == fsnotify.Create {
		if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
			if rule == nil || !rule.Recursive {
				return
			}
			ignorePatterns := parseIgnorePatterns(rule.IgnorePatternsStr)
			shouldWatch, err := shouldWatchDirectoryForRule(rule, event.Name, ignorePatterns)
			if err != nil {
				recordErr(err)
				helpers.AppLogger.Warnf("[目录上传] 新目录路径越界：%v", err)
				return
			}
			if !shouldWatch {
				return
			}
			if addSubtree != nil {
				if err := addSubtree(ctx, event.Name); err != nil {
					if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
						recordErr(err)
						helpers.AppLogger.Warnf("[目录上传] 新目录加入 watcher 失败：%v", err)
					}
				}
			}
			if service != nil {
				if ruleRuntime != nil {
					service.enqueueRuntimeScan(ctx, ruleRuntime, rule, event.Name)
				} else {
					service.EnqueueScan(ctx, rule, event.Name)
				}
			}
			return
		}
	}
	if service == nil {
		return
	}
	if _, err := service.trackCandidatePath(ctx, rule, event.Name); err != nil && !errors.Is(err, context.Canceled) {
		recordErr(err)
		helpers.AppLogger.Warnf("[目录上传] watcher 处理文件事件失败：%v", err)
	}
}

type fsNotifyRuleWatcher struct {
	service *Service
	rule    *models.DirectoryUploadRule

	mutex                sync.Mutex
	watcher              *fsnotify.Watcher
	mux                  *watchMultiplexer
	sub                  *multiplexedRuleSub
	closed               bool
	runtimeErrorRecorder *RuleRuntime
	once                 sync.Once
}

// NewFSNotifyRuleWatcher 创建基于共享 fsnotify 多路复用器的目录监控 watcher。
func NewFSNotifyRuleWatcher(service *Service, rule *models.DirectoryUploadRule) (RuleWatcher, error) {
	if service == nil {
		return nil, errors.New("目录上传服务为空")
	}
	if rule == nil {
		return nil, errors.New("目录监控规则为空")
	}
	return &fsNotifyRuleWatcher{service: service, rule: rule}, nil
}

func (watcher *fsNotifyRuleWatcher) Start(ctx context.Context) error {
	if watcher == nil {
		return errors.New("watcher 为空")
	}
	if watcher.service == nil {
		return errors.New("目录上传服务为空")
	}
	if watcher.rule == nil {
		return errors.New("目录监控规则为空")
	}
	watcher.mutex.Lock()
	alreadyClosed := watcher.closed
	watcher.mutex.Unlock()
	if alreadyClosed {
		return errors.New("watcher 已关闭")
	}

	mux := watcher.service.ensureWatchMultiplexer()
	sub, err := mux.Register(ctx, watcher.rule, watcher.runtimeRecorder(), func(fsWatcher *fsnotify.Watcher, registeredSub *multiplexedRuleSub) {
		watcher.mutex.Lock()
		if !watcher.closed {
			watcher.watcher = fsWatcher
			watcher.mux = mux
			watcher.sub = registeredSub
		}
		watcher.mutex.Unlock()
	})
	if err != nil {
		watcher.mutex.Lock()
		watcher.watcher = nil
		watcher.mux = nil
		watcher.sub = nil
		watcher.mutex.Unlock()
		return err
	}
	watcher.mutex.Lock()
	closedAfterStart := watcher.closed
	watcher.mutex.Unlock()
	if closedAfterStart {
		_ = mux.Unregister(sub)
		return errors.New("watcher 已关闭")
	}
	return nil
}

func (watcher *fsNotifyRuleWatcher) Close() error {
	if watcher == nil {
		return nil
	}
	var err error
	watcher.once.Do(func() {
		watcher.mutex.Lock()
		watcher.closed = true
		mux := watcher.mux
		sub := watcher.sub
		watcher.watcher = nil
		watcher.mux = nil
		watcher.sub = nil
		watcher.mutex.Unlock()
		if mux != nil && sub != nil {
			err = mux.Unregister(sub)
		}
	})
	return err
}

func (watcher *fsNotifyRuleWatcher) updateRule(rule *models.DirectoryUploadRule) {
	if watcher == nil || rule == nil {
		return
	}
	ruleCopy := *rule
	watcher.mutex.Lock()
	watcher.rule = &ruleCopy
	mux := watcher.mux
	sub := watcher.sub
	watcher.mutex.Unlock()
	if mux != nil && sub != nil {
		mux.UpdateRule(sub, &ruleCopy)
	}
}

func (watcher *fsNotifyRuleWatcher) handleEvent(ctx context.Context, event fsnotify.Event) {
	if watcher == nil {
		return
	}
	watcher.mutex.Lock()
	rule := watcher.rule
	mux := watcher.mux
	sub := watcher.sub
	ruleRuntime := watcher.runtimeErrorRecorder
	watcher.mutex.Unlock()

	var addSubtree func(context.Context, string) error
	var removeDir func(string)
	if mux != nil && sub != nil {
		addSubtree = func(addCtx context.Context, dirPath string) error {
			mux.mu.Lock()
			run := mux.activeRun
			mux.mu.Unlock()
			if run == nil {
				return errors.New("watcher 已关闭")
			}
			return mux.addRecursiveForSub(addCtx, sub, run, dirPath)
		}
		removeDir = func(dirPath string) {
			mux.removeDirSubtreeForSub(sub, nil, dirPath)
		}
	}
	handleDirectoryWatchEvent(ctx, watcher.service, rule, ruleRuntime, event, addSubtree, removeDir)
}

func (watcher *fsNotifyRuleWatcher) recordError(err error) {
	if watcher == nil {
		return
	}
	if ruleRuntime := watcher.runtimeRecorder(); ruleRuntime != nil {
		ruleRuntime.recordError(err)
		return
	}
	if watcher.service == nil || watcher.rule == nil {
		return
	}
	watcher.service.recordRuleRuntimeError(watcher.rule.ID, err)
}

func (watcher *fsNotifyRuleWatcher) runtimeRecorder() *RuleRuntime {
	if watcher == nil {
		return nil
	}
	watcher.mutex.Lock()
	defer watcher.mutex.Unlock()
	return watcher.runtimeErrorRecorder
}

func (watcher *fsNotifyRuleWatcher) setRuntimeErrorRecorder(ruleRuntime *RuleRuntime) {
	if watcher == nil {
		return
	}
	watcher.mutex.Lock()
	defer watcher.mutex.Unlock()
	watcher.runtimeErrorRecorder = ruleRuntime
}

func (watcher *fsNotifyRuleWatcher) shouldWatchDirectory(path string, ignorePatterns []string) (bool, error) {
	if watcher == nil || watcher.rule == nil {
		return false, errors.New("目录监控规则为空")
	}
	return shouldWatchDirectoryForRule(watcher.rule, path, ignorePatterns)
}

func shouldWatchDirectoryForRule(rule *models.DirectoryUploadRule, path string, ignorePatterns []string) (bool, error) {
	if rule == nil {
		return false, errors.New("目录监控规则为空")
	}
	rel, err := relativePathInMonitor(rule.MonitorPath, path)
	if err != nil {
		return false, err
	}
	if rel == "." {
		return true, nil
	}
	if shouldIgnorePath(rel, filepath.Base(path), true, ignorePatterns) {
		return false, nil
	}
	if !rule.Recursive {
		return false, nil
	}
	return true, nil
}
