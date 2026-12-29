package directoryupload

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"sync"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"

	"gorm.io/gorm"
)

// RuleRuntimeMode 是目录监控规则运行模式。
type RuleRuntimeMode string

const (
	RuleRuntimeModeWatcher RuleRuntimeMode = "watcher"
	RuleRuntimeModePolling RuleRuntimeMode = "polling"
)

const (
	defaultProcessedCleanupInterval  = 24 * time.Hour
	defaultProcessedMissingSourceTTL = 30 * 24 * time.Hour
)

// RuleWatcher 是单条目录监控规则的事件监听器。
type RuleWatcher interface {
	Start(ctx context.Context) error
	Close() error
}

// WatcherFactory 创建目录事件监听器。
type WatcherFactory func(service *Service, rule *models.DirectoryUploadRule) (RuleWatcher, error)

// RuleRuntime 保存单条目录监控规则的运行状态。
type RuleRuntime struct {
	RuleID uint
	Mode   RuleRuntimeMode

	statusMu           sync.RWMutex
	configuredMode     string
	fallbackReason     string
	lastScanAt         int64
	lastScanDurationMs int64
	lastScanCandidates int
	lastScanSkipped    int
	lastScanError      string
	lastRuntimeError   string

	rule                   *models.DirectoryUploadRule
	ctx                    context.Context
	cancel                 context.CancelFunc
	watcher                RuleWatcher
	scheduler              *StabilityScheduler
	scanExecutor           *scanExecutor
	pollingSlot            uint64
	done                   chan struct{}
	once                   sync.Once
	pollingMu              sync.Mutex
	pollingSnapshot        map[string]string
	pollingBaselinePending bool
}

// Stop 停止目录监控规则运行时。
func (runtime *RuleRuntime) Stop() {
	if runtime == nil {
		return
	}
	runtime.once.Do(func() {
		if runtime.cancel != nil {
			runtime.cancel()
		}
		if runtime.watcher != nil {
			_ = runtime.watcher.Close()
		}
		if runtime.scheduler != nil {
			runtime.scheduler.Unregister(runtime.RuleID)
		}
		if runtime.done != nil {
			<-runtime.done
		}
		if runtime.scanExecutor != nil {
			runtime.scanExecutor.WaitRule(runtime.RuleID)
		}
	})
}

func (runtime *RuleRuntime) snapshot() map[string]string {
	if runtime == nil {
		return map[string]string{}
	}
	runtime.pollingMu.Lock()
	defer runtime.pollingMu.Unlock()

	snapshot := make(map[string]string, len(runtime.pollingSnapshot))
	maps.Copy(snapshot, runtime.pollingSnapshot)
	return snapshot
}

func (runtime *RuleRuntime) replaceSnapshot(snapshot map[string]string) {
	if runtime == nil {
		return
	}
	next := make(map[string]string, len(snapshot))
	maps.Copy(next, snapshot)
	runtime.pollingMu.Lock()
	defer runtime.pollingMu.Unlock()

	runtime.pollingSnapshot = next
}

func (runtime *RuleRuntime) markPollingBaselinePending() {
	if runtime == nil {
		return
	}
	runtime.pollingMu.Lock()
	runtime.pollingBaselinePending = true
	runtime.pollingMu.Unlock()
}

func (runtime *RuleRuntime) isPollingBaselinePending() bool {
	if runtime == nil {
		return false
	}
	runtime.pollingMu.Lock()
	defer runtime.pollingMu.Unlock()
	return runtime.pollingBaselinePending
}

func (runtime *RuleRuntime) establishPollingBaseline(snapshot map[string]string) {
	if runtime == nil {
		return
	}
	next := make(map[string]string, len(snapshot))
	maps.Copy(next, snapshot)
	runtime.pollingMu.Lock()
	runtime.pollingSnapshot = next
	runtime.pollingBaselinePending = false
	runtime.pollingMu.Unlock()
}

// Start 启动所有已启用的目录上传规则。
func (service *Service) Start(ctx context.Context) error {
	if service == nil {
		return errors.New("目录上传服务为空")
	}
	rules, err := loadDirectoryUploadRules()
	if err != nil {
		return err
	}
	return service.startRules(ctx, rules)
}

func (service *Service) isStopped() bool {
	if service == nil {
		return true
	}
	service.mutex.Lock()
	defer service.mutex.Unlock()
	return service.stopped
}

func (service *Service) beginStop() {
	if service == nil {
		return
	}
	service.mutex.Lock()
	service.stopped = true
	stopCancel := service.stopCancel
	service.stopCancel = nil
	cleanupCancel := service.cleanupCancel
	service.cleanupCancel = nil
	service.mutex.Unlock()
	if stopCancel != nil {
		stopCancel()
	}
	if cleanupCancel != nil {
		cleanupCancel()
	}
}

func (service *Service) activeRunContext() (context.Context, bool) {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	if service.stopped {
		return nil, false
	}
	if service.runContext == nil {
		runCtx, stopCancel := context.WithCancel(context.Background())
		service.runContext = runCtx
		service.stopCancel = stopCancel
	}
	return service.runContext, true
}

func (service *Service) startRules(ctx context.Context, rules []directoryUploadRuleConfig) error {
	if ctx == nil {
		ctx = context.Background()
	}

	service.mutex.Lock()
	if service.stopped {
		service.mutex.Unlock()
		return context.Canceled
	}
	oldCancel := service.stopCancel
	runCtx, stopCancel := context.WithCancel(ctx)
	service.runContext = runCtx
	service.stopCancel = stopCancel
	service.opsWG.Add(1)
	service.mutex.Unlock()
	defer service.opsWG.Done()
	if oldCancel != nil {
		oldCancel()
	}

	service.startProcessedCleanup(runCtx)
	return service.addRules(runCtx, rules)
}

func (service *Service) addRules(ctx context.Context, rules []directoryUploadRuleConfig) error {
	var startErr error
	for _, config := range rules {
		if service.isStopped() {
			return context.Canceled
		}
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		ruleCopy := config.rule
		runtime, err := service.StartRule(ctx, &ruleCopy)
		if err != nil {
			helpers.AppLogger.Warnf("[目录上传] 启动规则 %d 失败：%v", ruleCopy.ID, err)
			startErr = errors.Join(startErr, fmt.Errorf("启动目录监控规则 %d 失败：%w", ruleCopy.ID, err))
			continue
		}
		if service.isStopped() || (ctx != nil && ctx.Err() != nil) {
			runtime.Stop()
			service.deleteRuleMatcher(ruleCopy.ID)
			if ctx != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			return context.Canceled
		}
		service.mutex.Lock()
		if service.stopped || (ctx != nil && ctx.Err() != nil) {
			service.mutex.Unlock()
			runtime.Stop()
			service.deleteRuleMatcher(ruleCopy.ID)
			if ctx != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			return context.Canceled
		}
		service.runtimes = append(service.runtimes, runtime)
		service.loadedRules = append(service.loadedRules, config.snapshot())
		service.mutex.Unlock()
	}
	return startErr
}

// Reload 按规则粒度增量重载当前服务中的全部目录监控规则，不中断未变更且健康的规则。
func (service *Service) Reload() error {
	if service == nil {
		return errors.New("目录上传服务为空")
	}
	if service.isStopped() {
		return context.Canceled
	}
	rules, err := loadDirectoryUploadRules()
	if err != nil {
		return err
	}
	return service.diffReload(rules)
}

// ReloadRule 仅按规则 ID 增量重载单条目录监控规则，不影响其他运行中的规则。
func (service *Service) ReloadRule(ruleID uint) error {
	_, err := service.ReloadRuleWithWait(context.Background(), ruleID)
	return err
}

// ReloadRuleWithWait 按规则 ID 触发单飞合并重载，并在 waitCtx 超时前等待结果；
// 超时仅结束当前等待并返回 (false, nil)，后台重载协程继续按最新数据库状态完成收敛，避免慢网盘删除或大目录扫描拖垮 HTTP 请求。
func (service *Service) ReloadRuleWithWait(waitCtx context.Context, ruleID uint) (bool, error) {
	if service == nil {
		return false, errors.New("目录上传服务为空")
	}
	if ruleID == 0 {
		return false, errors.New("目录监控规则 ID 无效")
	}
	if waitCtx == nil {
		waitCtx = context.Background()
	}

	waitCh := make(chan error, 1)

	service.mutex.Lock()
	if service.stopped {
		service.mutex.Unlock()
		return true, context.Canceled
	}
	if service.runContext == nil {
		runCtx, stopCancel := context.WithCancel(context.Background())
		service.runContext = runCtx
		service.stopCancel = stopCancel
	}
	if err := service.runContext.Err(); err != nil {
		service.mutex.Unlock()
		return true, err
	}
	if service.ruleReloads == nil {
		service.ruleReloads = make(map[uint]*ruleReloadState)
	}
	state := service.ruleReloads[ruleID]
	if state == nil {
		state = &ruleReloadState{}
		service.ruleReloads[ruleID] = state
	}
	state.requestedGen++
	targetGen := state.requestedGen
	state.waiters = append(state.waiters, ruleReloadWaiter{
		targetGen: targetGen,
		done:      waitCh,
	})
	shouldStart := !state.running
	if shouldStart {
		state.running = true
		service.opsWG.Add(1)
	}
	service.mutex.Unlock()

	if shouldStart {
		go service.runRuleReloadWorker(ruleID, state)
	}

	select {
	case err := <-waitCh:
		return true, err
	case <-waitCtx.Done():
		select {
		case err := <-waitCh:
			return true, err
		default:
		}
		return false, nil
	}
}

func (service *Service) runRuleReloadWorker(ruleID uint, state *ruleReloadState) {
	defer service.opsWG.Done()
	for {
		service.mutex.Lock()
		if service.stopped || state.completedGen >= state.requestedGen {
			var pendingErr error
			if service.stopped {
				pendingErr = context.Canceled
			}
			remaining := state.waiters
			state.waiters = nil
			state.running = false
			if service.ruleReloads[ruleID] == state {
				delete(service.ruleReloads, ruleID)
			}
			service.mutex.Unlock()
			for _, waiter := range remaining {
				waiter.done <- pendingErr
			}
			return
		}
		gen := state.requestedGen
		runCtx := service.runContext
		service.mutex.Unlock()

		err := service.reconcileRuleFromDB(runCtx, ruleID)

		service.mutex.Lock()
		state.completedGen = gen
		var ready []ruleReloadWaiter
		if len(state.waiters) > 0 {
			kept := state.waiters[:0]
			for _, waiter := range state.waiters {
				if waiter.targetGen <= gen {
					ready = append(ready, waiter)
					continue
				}
				kept = append(kept, waiter)
			}
			if len(kept) == 0 {
				state.waiters = nil
			} else {
				state.waiters = kept
			}
		}
		service.mutex.Unlock()

		for _, waiter := range ready {
			waiter.done <- err
		}
	}
}

func (service *Service) reconcileRuleFromDB(runCtx context.Context, ruleID uint) error {
	if service.isStopped() {
		return context.Canceled
	}
	if err := runCtx.Err(); err != nil {
		return err
	}

	runtimeRule, err := models.GetDirectoryUploadRuntimeRuleByID(ruleID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			service.removeRuleRuntimeLocked(ruleID, true)
			return nil
		}
		return err
	}
	if service.isStopped() {
		return context.Canceled
	}
	if !runtimeRule.Enabled {
		service.removeRuleRuntimeLocked(ruleID, true)
		return nil
	}

	desired, err := buildDirectoryUploadRuleConfig(runtimeRule, loadGlobalStrmDefaults())
	if err != nil {
		return err
	}
	desiredSnapshot := desired.snapshot()

	existingRuntime, existingConfig, exists := service.findRuleEntry(ruleID)
	if exists && existingRuntime != nil &&
		reflect.DeepEqual(desiredSnapshot, existingConfig) &&
		existingRuntime.status().LastError == "" {
		return nil
	}

	clearPending := !exists || existingConfig.rule.MonitorPath != desiredSnapshot.rule.MonitorPath
	if exists || existingRuntime != nil {
		service.removeRuleRuntimeLocked(ruleID, clearPending)
	}
	if service.isStopped() {
		return context.Canceled
	}
	if err := runCtx.Err(); err != nil {
		return err
	}

	ruleCopy := desired.rule
	runtime, startErr := service.StartRule(runCtx, &ruleCopy)
	if startErr != nil {
		helpers.AppLogger.Warnf("[目录上传] 重载启动规则 %d 失败：%v", ruleCopy.ID, startErr)
		return fmt.Errorf("启动目录监控规则 %d 失败：%w", ruleCopy.ID, startErr)
	}
	service.mutex.Lock()
	if service.stopped || runCtx.Err() != nil {
		service.mutex.Unlock()
		runtime.Stop()
		service.deleteRuleMatcher(ruleCopy.ID)
		if err := runCtx.Err(); err != nil {
			return err
		}
		return context.Canceled
	}
	service.runtimes = append(service.runtimes, runtime)
	service.loadedRules = append(service.loadedRules, desiredSnapshot)
	service.mutex.Unlock()
	return nil
}

func (service *Service) diffReload(rules []directoryUploadRuleConfig) error {
	if service == nil {
		return errors.New("目录上传服务为空")
	}

	runCtx, ok := service.activeRunContext()
	if !ok {
		return context.Canceled
	}
	if err := runCtx.Err(); err != nil {
		return err
	}

	service.mutex.Lock()
	currentRuntimes := append([]*RuleRuntime(nil), service.runtimes...)
	currentLoaded := append([]directoryUploadRuleConfig(nil), service.loadedRules...)
	service.mutex.Unlock()

	desiredIDs := make(map[uint]struct{}, len(rules))
	for _, cfg := range rules {
		desiredIDs[cfg.rule.ID] = struct{}{}
	}

	removedSet := make(map[uint]struct{})
	for _, rt := range currentRuntimes {
		if rt != nil {
			if _, ok := desiredIDs[rt.RuleID]; !ok {
				removedSet[rt.RuleID] = struct{}{}
			}
		}
	}
	for _, loaded := range currentLoaded {
		if _, ok := desiredIDs[loaded.rule.ID]; !ok {
			removedSet[loaded.rule.ID] = struct{}{}
		}
	}
	removedIDs := make([]uint, 0, len(removedSet))
	for id := range removedSet {
		removedIDs = append(removedIDs, id)
	}
	slices.Sort(removedIDs)

	// 1. 先移除已删除或已禁用的规则（按 ruleID 单飞协调，避免与同路径新规则临时重叠）。
	for _, ruleID := range removedIDs {
		if err := service.ReloadRule(ruleID); err != nil {
			if service.isStopped() || errors.Is(err, context.Canceled) {
				return context.Canceled
			}
		}
	}

	// 2. 逐条协调目标启用规则（未变更且健康在 reconcileRuleFromDB 内零开销跳过）。
	var reloadErr error
	for _, cfg := range rules {
		if service.isStopped() {
			return context.Canceled
		}
		if err := runCtx.Err(); err != nil {
			return err
		}
		if err := service.ReloadRule(cfg.rule.ID); err != nil {
			if service.isStopped() || errors.Is(err, context.Canceled) {
				return context.Canceled
			}
			reloadErr = errors.Join(reloadErr, err)
		}
	}
	return reloadErr
}

// OnGlobalExtensionsChanged 在全局 STRM 扩展名变更后即时刷新所有继承全局扩展名的活动规则，无需重启服务或监听器。
func (service *Service) OnGlobalExtensionsChanged() error {
	if service == nil {
		return nil
	}

	type activeTarget struct {
		ruleID       uint
		rule         models.DirectoryUploadRule
		runtime      *RuleRuntime
		previousExts []string
	}

	service.mutex.Lock()
	if service.stopped || (service.runContext != nil && service.runContext.Err() != nil) {
		service.mutex.Unlock()
		return nil
	}
	service.opsWG.Add(1)
	service.globalExtGen++
	myGen := service.globalExtGen
	reloadingIDs := make(map[uint]struct{}, len(service.ruleReloads))
	for ruleID, state := range service.ruleReloads {
		if state != nil && state.running {
			// 在途单规则重载已读取旧全局扩展名快照，抬高 requestedGen 令其在当前轮结束后再按最新配置收敛一次。
			state.requestedGen++
			reloadingIDs[ruleID] = struct{}{}
		}
	}
	loadedByID := make(map[uint]directoryUploadRuleConfig, len(service.loadedRules))
	for _, cfg := range service.loadedRules {
		loadedByID[cfg.rule.ID] = cfg
	}
	targets := make([]activeTarget, 0, len(service.runtimes))
	for _, rt := range service.runtimes {
		if rt == nil {
			continue
		}
		if _, reloading := reloadingIDs[rt.RuleID]; reloading {
			continue
		}
		var ruleCopy models.DirectoryUploadRule
		var prevExts []string
		if cfg, ok := loadedByID[rt.RuleID]; ok {
			ruleCopy = cfg.rule
			prevExts = slices.Clone(cfg.extensions)
		} else if rt.rule != nil {
			ruleCopy = *rt.rule
			if existingMatcher := service.ruleMatchers[rt.RuleID]; existingMatcher != nil {
				prevExts = slices.Clone(existingMatcher.sortedExts)
			}
		} else {
			continue
		}
		targets = append(targets, activeTarget{
			ruleID:       rt.RuleID,
			rule:         ruleCopy,
			runtime:      rt,
			previousExts: prevExts,
		})
	}
	service.mutex.Unlock()
	defer service.opsWG.Done()

	for _, target := range targets {
		if service.isStopped() {
			return nil
		}
		syncPath, _, err := resolveRuleSyncPath(&target.rule)
		if err != nil {
			helpers.AppLogger.Warnf("[目录上传] 全局扩展名刷新跳过规则 %d：%v", target.ruleID, err)
			continue
		}
		if service.isStopped() {
			return nil
		}
		matcher := buildRuleExtensionMatcher(&target.rule, syncPath)
		service.mutex.Lock()
		stopped := service.stopped
		stillActive := false
		if !stopped && service.globalExtGen == myGen {
			state := service.ruleReloads[target.ruleID]
			if state == nil || !state.running {
				for _, rt := range service.runtimes {
					if rt == target.runtime {
						stillActive = true
						break
					}
				}
			}
		}
		if stillActive {
			if service.ruleMatchers == nil {
				service.ruleMatchers = make(map[uint]*ruleExtensionMatcher)
			}
			service.ruleMatchers[target.ruleID] = matcher
			for i := range service.loadedRules {
				if service.loadedRules[i].rule.ID == target.ruleID {
					service.loadedRules[i].extensions = slices.Clone(matcher.sortedExts)
					break
				}
			}
		}
		service.mutex.Unlock()
		if stopped {
			return nil
		}
		if !stillActive {
			continue
		}

		if slices.Equal(target.previousExts, matcher.sortedExts) {
			continue
		}
		helpers.AppLogger.Debugf(
			"[目录上传] 规则 %d 全局扩展名热刷新生效：extensions=%v",
			target.ruleID,
			matcher.sortedExts,
		)
		if target.runtime != nil && target.runtime.ctx != nil && target.runtime.ctx.Err() == nil && !service.isStopped() {
			ruleCopy := target.rule
			if target.runtime.Mode == RuleRuntimeModePolling {
				service.enqueuePollingSnapshotScan(target.runtime.ctx, target.runtime, &ruleCopy, ruleCopy.MonitorPath, pollingSnapshotDiff)
			} else {
				service.enqueueRuntimeScan(target.runtime.ctx, target.runtime, &ruleCopy, ruleCopy.MonitorPath)
			}
		}
	}
	return nil
}

// TriggerRuleScan 按规则 ID 触发一次目录扫描（支持绑定与未绑定规则）。
func (service *Service) TriggerRuleScan(ctx context.Context, ruleID uint) (int, error) {
	if service == nil {
		service = NewService(ServiceOptions{})
	}
	if ruleID == 0 {
		return 0, errors.New("目录监控规则 ID 无效")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rule, err := models.GetDirectoryUploadRuleByID(ruleID)
	if err != nil {
		return 0, err
	}
	return service.ScanRule(ctx, rule)
}

func (service *Service) findRuleEntry(ruleID uint) (*RuleRuntime, directoryUploadRuleConfig, bool) {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	var runtime *RuleRuntime
	for _, rt := range service.runtimes {
		if rt != nil && rt.RuleID == ruleID {
			runtime = rt
			break
		}
	}
	for _, loaded := range service.loadedRules {
		if loaded.rule.ID == ruleID {
			return runtime, loaded, true
		}
	}
	return runtime, directoryUploadRuleConfig{}, false
}

func (service *Service) removeRuleRuntimeLocked(ruleID uint, clearPending bool) {
	var removed []*RuleRuntime
	service.mutex.Lock()
	keptRuntimes := service.runtimes[:0]
	for _, rt := range service.runtimes {
		if rt != nil && rt.RuleID == ruleID {
			removed = append(removed, rt)
			continue
		}
		keptRuntimes = append(keptRuntimes, rt)
	}
	service.runtimes = keptRuntimes

	keptLoaded := service.loadedRules[:0]
	for _, loaded := range service.loadedRules {
		if loaded.rule.ID == ruleID {
			continue
		}
		keptLoaded = append(keptLoaded, loaded)
	}
	service.loadedRules = keptLoaded
	delete(service.ruleMatchers, ruleID)
	service.mutex.Unlock()

	for _, rt := range removed {
		rt.Stop()
	}
	if clearPending && service.queue != nil {
		service.queue.ClearRule(ruleID)
	}
}

// Stop 停止目录上传服务运行的所有规则。
func (service *Service) Stop() {
	if service == nil {
		return
	}
	// 先立即取消内部运行上下文并置停止标志，打断在途的 StartRule/ReloadRule/OnGlobalExtensionsChanged，
	// 无锁等待全部在途重载与刷新协程排空后，再统一回收剩余运行时与共享资源。
	service.beginStop()
	service.opsWG.Wait()

	service.mutex.Lock()
	service.stopped = true
	runtimes := append([]*RuleRuntime(nil), service.runtimes...)
	service.runtimes = nil
	service.loadedRules = nil
	clear(service.ruleMatchers)
	clear(service.ruleReloads)
	extraCleanupCancel := service.cleanupCancel
	cleanupDone := service.cleanupDone
	scanExecutor := service.scanExecutor
	scheduler := service.scheduler
	mux := service.mux
	service.cleanupCancel = nil
	service.cleanupDone = nil
	service.mutex.Unlock()

	if extraCleanupCancel != nil {
		extraCleanupCancel()
	}
	if cleanupDone != nil {
		<-cleanupDone
	}
	for _, runtime := range runtimes {
		runtime.Stop()
	}
	if scheduler != nil {
		scheduler.Stop()
	}
	if mux != nil {
		_ = mux.Close()
	}
	if scanExecutor != nil {
		scanExecutor.Wait()
	}
}

// StartRule 启动单条目录上传规则。
func (service *Service) StartRule(ctx context.Context, rule *models.DirectoryUploadRule) (*RuleRuntime, error) {
	if service == nil {
		service = NewService(ServiceOptions{})
	}
	if rule == nil {
		return nil, errors.New("目录监控规则为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if service.isStopped() {
		return nil, context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ruleCopy := *rule
	ruleCtx, cancel := context.WithCancel(ctx)
	runtime := &RuleRuntime{
		RuleID:       ruleCopy.ID,
		rule:         &ruleCopy,
		ctx:          ruleCtx,
		cancel:       cancel,
		scanExecutor: service.ensureScanExecutor(),
		done:         make(chan struct{}),
	}

	if syncPath, _, err := resolveRuleSyncPath(&ruleCopy); err == nil {
		service.setRuleMatcher(&ruleCopy, syncPath)
	}

	if ruleCopy.StartupScanEnabled {
		if _, err := service.validateScanRoot(ruleCtx, &ruleCopy, ruleCopy.MonitorPath); err != nil {
			cancel()
			service.deleteRuleMatcher(ruleCopy.ID)
			return nil, fmt.Errorf("启动补偿扫描失败：%w", err)
		}
	}

	watcher, mode, fallbackReason, err := service.startRuleWatcher(ruleCtx, &ruleCopy, runtime)
	if err != nil {
		cancel()
		service.deleteRuleMatcher(ruleCopy.ID)
		return nil, err
	}
	runtime.watcher = watcher
	runtime.setRuntimeMode(configuredWatchMode(&ruleCopy), mode, fallbackReason)
	if runtime.Mode == RuleRuntimeModePolling {
		runtime.pollingSlot = service.pollingSlotSeq.Add(1) - 1
		if ruleCopy.StartupScanEnabled {
			service.enqueuePollingSnapshotScan(ruleCtx, runtime, &ruleCopy, ruleCopy.MonitorPath, pollingSnapshotTrackAll)
		} else {
			startedAt := service.now()
			result, err := service.scanRootWithSnapshot(ruleCtx, &ruleCopy, ruleCopy.MonitorPath)
			runtime.recordScan(service.now(), startedAt, result.Accepted, result.Accepted, err)
			if err != nil && (ruleCtx.Err() != nil || errors.Is(err, context.Canceled)) {
				cancel()
				service.deleteRuleMatcher(ruleCopy.ID)
				return nil, fmt.Errorf("建立 polling baseline 失败：%w", err)
			}
			if err != nil {
				runtime.markPollingBaselinePending()
				helpers.AppLogger.Warnf("[目录上传] 规则 %d polling baseline 建立失败，后续 polling 将重试：%v", ruleCopy.ID, err)
			} else {
				runtime.replaceSnapshot(result.Snapshot)
			}
		}
	} else if ruleCopy.StartupScanEnabled {
		service.enqueueRuntimeScan(ruleCtx, runtime, &ruleCopy, ruleCopy.MonitorPath)
	}

	if service.isStopped() || ruleCtx.Err() != nil {
		cancel()
		if watcher != nil {
			_ = watcher.Close()
		}
		if runtime.scanExecutor != nil {
			runtime.scanExecutor.WaitRule(runtime.RuleID)
		}
		service.deleteRuleMatcher(ruleCopy.ID)
		if err := ruleCtx.Err(); err != nil {
			return nil, err
		}
		return nil, context.Canceled
	}

	scheduler := service.ensureStabilityScheduler()
	runtime.scheduler = scheduler
	scheduler.Register(ruleCtx, &ruleCopy, service.stabilityInterval(&ruleCopy))

	if runtime.Mode == RuleRuntimeModePolling {
		go func() {
			defer close(runtime.done)
			service.runPollingLoop(ruleCtx, runtime, &ruleCopy)
		}()
	} else {
		close(runtime.done)
	}
	return runtime, nil
}

func (service *Service) startRuleWatcher(
	ctx context.Context,
	rule *models.DirectoryUploadRule,
	runtime *RuleRuntime,
) (RuleWatcher, RuleRuntimeMode, string, error) {
	switch rule.WatchMode {
	case models.DirectoryUploadWatchModePolling:
		return nil, RuleRuntimeModePolling, "", nil
	case models.DirectoryUploadWatchModeFSNotify:
		watcher, err := service.startFSNotifyRuleWatcher(ctx, rule, runtime)
		if err != nil {
			return nil, "", "", fmt.Errorf("启动 watcher 失败：%w", err)
		}
		return watcher, RuleRuntimeModeWatcher, "", nil
	case "", models.DirectoryUploadWatchModeAuto:
	default:
		return nil, "", "", fmt.Errorf("不支持的监控模式：%s", rule.WatchMode)
	}

	decision := service.decideWatchMode(ctx, rule)
	if decision.Err != nil {
		return nil, "", "", decision.Err
	}
	if decision.Mode == RuleRuntimeModePolling {
		helpers.AppLogger.Warnf("[目录上传] 规则 %d auto 选择 polling：%s", rule.ID, decision.Reason)
		return nil, RuleRuntimeModePolling, decision.Reason, nil
	}
	helpers.AppLogger.Debugf("[目录上传] 规则 %d auto 选择 fsnotify：%s", rule.ID, decision.Reason)
	watcher, err := service.startFSNotifyRuleWatcher(ctx, rule, runtime)
	if err == nil {
		return watcher, RuleRuntimeModeWatcher, "", nil
	}
	if cancelErr := terminalContextError(ctx, err); cancelErr != nil {
		return nil, "", "", cancelErr
	}
	helpers.AppLogger.Warnf(
		"[目录上传] 规则 %d auto 选择 fsnotify（%s）但 watcher 启动失败，切换为 polling：%v",
		rule.ID,
		decision.Reason,
		err,
	)
	fallbackReason := fmt.Sprintf("auto 选择 fsnotify（%s）但 watcher 启动失败，切换为 polling：%v", decision.Reason, err)
	return nil, RuleRuntimeModePolling, fallbackReason, nil
}

func (service *Service) decideWatchMode(ctx context.Context, rule *models.DirectoryUploadRule) watchModeDecision {
	if service == nil || service.watchModeDetector == nil {
		return decideWatchMode(ctx, rule, newOSWatchModeDetector())
	}
	return decideWatchMode(ctx, rule, service.watchModeDetector)
}

func (service *Service) startFSNotifyRuleWatcher(
	ctx context.Context,
	rule *models.DirectoryUploadRule,
	runtime *RuleRuntime,
) (RuleWatcher, error) {
	if err := terminalContextError(ctx, nil); err != nil {
		return nil, err
	}
	factory := service.watcherFactory
	if factory == nil {
		factory = NewFSNotifyRuleWatcher
	}
	watcher, err := factory(service, rule)
	if err != nil {
		return nil, err
	}
	if watcher == nil {
		return nil, errors.New("watcher 工厂返回空实例")
	}
	if setter, ok := watcher.(interface{ setRuntimeErrorRecorder(*RuleRuntime) }); ok {
		setter.setRuntimeErrorRecorder(runtime)
	}
	if err := watcher.Start(ctx); err != nil {
		_ = watcher.Close()
		return nil, err
	}
	if err := terminalContextError(ctx, nil); err != nil {
		_ = watcher.Close()
		return nil, err
	}
	return watcher, nil
}

func pollingStaggerDelay(slot uint64, interval time.Duration) time.Duration {
	if slot == 0 || interval <= 0 {
		return 0
	}
	// 使用二进制 van der Corput 低差异序列将多条规则的轮询相位均匀打散在 [0, interval) 内。
	var reversed float64
	factor := 0.5
	for n := slot; n > 0; n >>= 1 {
		if n&1 == 1 {
			reversed += factor
		}
		factor *= 0.5
	}
	delay := time.Duration(float64(interval) * reversed)
	if delay >= interval {
		delay = interval - time.Nanosecond
	}
	if delay < 0 {
		return 0
	}
	return delay
}

func (service *Service) runPollingLoop(ctx context.Context, runtime *RuleRuntime, rule *models.DirectoryUploadRule) {
	interval := service.pollingInterval(rule)
	if delay := pollingStaggerDelay(runtime.pollingSlot, interval); delay > 0 {
		staggerTimer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			staggerTimer.Stop()
			return
		case <-staggerTimer.C:
			service.enqueuePollingSnapshotScan(ctx, runtime, rule, rule.MonitorPath, pollingSnapshotDiff)
		}
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			service.enqueuePollingSnapshotScan(ctx, runtime, rule, rule.MonitorPath, pollingSnapshotDiff)
		}
	}
}

func (service *Service) processStableFiles(ctx context.Context, rule *models.DirectoryUploadRule) {
	if rule == nil {
		return
	}
	files, err := service.CheckStableFiles(rule)
	if err != nil {
		helpers.AppLogger.Warnf("[目录上传] 规则 %d 稳定性检查失败：%v", rule.ID, err)
		service.recordRuleRuntimeError(rule.ID, err)
	}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return
		}
		if err := service.HandleStableFile(ctx, rule, file.Path); err != nil {
			helpers.AppLogger.Warnf("[目录上传] 规则 %d 创建上传任务失败：%v", rule.ID, err)
			if ctx.Err() == nil && shouldRequeueStableFile(err) {
				service.TrackPath(rule.ID, file.Path)
			}
		}
	}
}

func shouldRequeueStableFile(err error) bool {
	return err != nil && !errors.Is(err, errStableFileNoRetry) && !errors.Is(err, os.ErrNotExist)
}

func (service *Service) startProcessedCleanup(ctx context.Context) {
	if service.isStopped() || (ctx != nil && ctx.Err() != nil) {
		return
	}
	service.cleanupProcessedOnce()

	cleanupCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	service.mutex.Lock()
	if service.stopped || service.cleanupCancel != nil {
		service.mutex.Unlock()
		cancel()
		return
	}
	service.cleanupCancel = cancel
	service.cleanupDone = done
	service.mutex.Unlock()

	go func() {
		defer close(done)
		ticker := time.NewTicker(service.processedCleanupInterval())
		defer ticker.Stop()
		for {
			select {
			case <-cleanupCtx.Done():
				return
			case <-ticker.C:
				service.cleanupProcessedOnce()
			}
		}
	}()
}

func (service *Service) cleanupProcessedOnce() {
	now := service.now()
	service.cleanupExpiredMemoryCaches(now)
	cleaned, cleanupErr := CleanupCompletedStrmDependencies(200)
	if cleanupErr != nil {
		helpers.AppLogger.Warnf("[目录上传] 补偿已完成 STRM 源文件清理失败：%v", cleanupErr)
	}
	if cleaned > 0 {
		helpers.AppLogger.Infof("[目录上传] 补偿清理已完成 STRM 源文件 %d 个", cleaned)
	}

	deleted, err := models.CleanupDirectoryUploadProcessedFiles(now, service.processedMissingSourceTTL())
	if err != nil {
		helpers.AppLogger.Warnf("[目录上传] 清理已处理记录失败：%v", err)
		return
	}
	if deleted > 0 {
		helpers.AppLogger.Debugf("[目录上传] 清理已处理记录 %d 条", deleted)
	}
}

func (service *Service) processedCleanupInterval() time.Duration {
	if service.cleanupInterval > 0 {
		return service.cleanupInterval
	}
	return defaultProcessedCleanupInterval
}

func (service *Service) processedMissingSourceTTL() time.Duration {
	if service.missingSourceTTL > 0 {
		return service.missingSourceTTL
	}
	return defaultProcessedMissingSourceTTL
}

func (service *Service) pollingInterval(_ *models.DirectoryUploadRule) time.Duration {
	if service.pollInterval > 0 {
		return service.pollInterval
	}
	return time.Duration(models.DirectoryUploadDefaultRescanIntervalSeconds) * time.Second
}

func (service *Service) stabilityInterval(_ *models.DirectoryUploadRule) time.Duration {
	if service.stabilityCheckInterval > 0 {
		return service.stabilityCheckInterval
	}
	return time.Duration(models.DirectoryUploadDefaultStabilityCheckIntervalSeconds) * time.Second
}

var globalService struct {
	sync.Mutex
	reloading chan struct{}
	revision  uint64
	service   *Service
	cancel    context.CancelFunc
}

// InitDirectoryUploadService 初始化目录监控上传服务。
func InitDirectoryUploadService() {
	if err := InitDirectoryUploadServiceWithError(); err != nil {
		helpers.AppLogger.Errorf("[目录上传] 初始化失败：%v", err)
	}
}

// InitDirectoryUploadServiceWithError 初始化目录监控上传服务并返回启动错误。
func InitDirectoryUploadServiceWithError() error {
	return reloadDirectoryUploadService(true)
}

// StopDirectoryUploadService 停止目录监控上传服务。
func StopDirectoryUploadService() {
	globalService.Lock()
	globalService.revision++
	done := globalService.reloading
	service := globalService.service
	cancel := globalService.cancel
	globalService.service = nil
	globalService.cancel = nil
	globalService.Unlock()
	if cancel != nil {
		cancel()
	}
	if service != nil {
		service.beginStop()
	}
	// 补启或增量重载可能还在推进，先等它响应取消，再统一收尾。
	if done != nil {
		<-done
	}
	if service != nil {
		service.Stop()
	}
}

// ReloadDirectoryUploadService 重载运行中的目录监控上传服务。
func ReloadDirectoryUploadService() {
	if err := ReloadDirectoryUploadServiceWithError(); err != nil {
		helpers.AppLogger.Errorf("[目录上传] 重载失败：%v", err)
	}
}

// ReloadDirectoryUploadServiceWithError 重载目录监控上传服务并返回启动错误。
func ReloadDirectoryUploadServiceWithError() error {
	return reloadDirectoryUploadService(false)
}

// ReloadRule 按规则 ID 增量重载全局目录监控服务中的单条规则。
func ReloadRule(ruleID uint) error {
	_, err := ReloadRuleWithWait(context.Background(), ruleID)
	return err
}

// ReloadRuleWithWait 按规则 ID 触发全局目录监控服务的单飞合并重载，并在 waitCtx 到期前等待结果。
func ReloadRuleWithWait(waitCtx context.Context, ruleID uint) (bool, error) {
	if ruleID == 0 {
		return false, errors.New("目录监控规则 ID 无效")
	}
	globalService.Lock()
	service := globalService.service
	globalService.Unlock()
	if service == nil {
		return true, nil
	}
	return service.ReloadRuleWithWait(waitCtx, ruleID)
}

// ReloadDirectoryUploadRule 是 ReloadRule 的兼容别名。
func ReloadDirectoryUploadRule(ruleID uint) error {
	return ReloadRule(ruleID)
}

// NotifyGlobalExtensionsChanged 在全局 STRM 扩展名更新后即时刷新所有继承全局设置的运行中规则。
func NotifyGlobalExtensionsChanged() error {
	globalService.Lock()
	service := globalService.service
	globalService.Unlock()
	if service == nil {
		return nil
	}
	return service.OnGlobalExtensionsChanged()
}

// TriggerRuleScan 使用运行中的目录上传服务按规则 ID 执行一次扫描。
func TriggerRuleScan(ctx context.Context, ruleID uint) (int, error) {
	globalService.Lock()
	service := globalService.service
	globalService.Unlock()
	if service == nil {
		service = NewService(ServiceOptions{})
	}
	return service.TriggerRuleScan(ctx, ruleID)
}

func reloadDirectoryUploadService(initialize bool) error {
	globalService.Lock()
	requestedRevision := globalService.revision
	globalService.Unlock()
	for {
		globalService.Lock()
		if requestedRevision != globalService.revision {
			globalService.Unlock()
			return fmt.Errorf("目录监控重载已停止")
		}
		if done := globalService.reloading; done != nil {
			globalService.Unlock()
			<-done
			continue
		}
		old := globalService.service
		if initialize && old != nil || !initialize && old == nil {
			globalService.Unlock()
			return nil
		}
		done := make(chan struct{})
		globalService.reloading = done
		revision := globalService.revision
		globalService.Unlock()
		defer func() {
			globalService.Lock()
			globalService.reloading = nil
			close(done)
			globalService.Unlock()
		}()
		rules, err := loadDirectoryUploadRules()
		if err != nil {
			return err
		}
		if old != nil {
			globalService.Lock()
			stillCurrent := revision == globalService.revision && globalService.service == old
			globalService.Unlock()
			if !stillCurrent {
				return fmt.Errorf("目录监控重载已停止")
			}
			startErr := old.diffReload(rules)
			globalService.Lock()
			current := revision == globalService.revision && globalService.service == old
			globalService.Unlock()
			if !current {
				return fmt.Errorf("目录监控重载已停止")
			}
			return startErr
		}
		globalService.Lock()
		if revision != globalService.revision || globalService.service != nil {
			globalService.Unlock()
			return fmt.Errorf("目录监控重载已停止")
		}
		globalService.Unlock()
		service, cancel, startErr := startDirectoryUploadService(rules)
		globalService.Lock()
		current := revision == globalService.revision && globalService.service == nil
		if current {
			globalService.service, globalService.cancel = service, cancel
		}
		globalService.Unlock()
		if !current {
			cancel()
			service.Stop()
			return fmt.Errorf("目录监控重载已停止")
		}
		return startErr
	}
}

// 启动时不占全局状态锁，调用方负责发布或停止返回的实例。
func startDirectoryUploadService(rules []directoryUploadRuleConfig) (*Service, context.CancelFunc, error) {
	ctx, cancel := context.WithCancel(context.Background())
	service := NewService(ServiceOptions{})
	err := service.startRules(ctx, rules)
	return service, cancel, err
}

type directoryUploadRuleConfig struct {
	rule       models.DirectoryUploadRule
	extensions []string
}

func loadDirectoryUploadRules() ([]directoryUploadRuleConfig, error) {
	rules, err := models.GetEnabledDirectoryUploadRules()
	if err != nil {
		return nil, err
	}
	defaults := loadGlobalStrmDefaults()
	configs := make([]directoryUploadRuleConfig, 0, len(rules))
	for _, rule := range rules {
		cfg, err := buildDirectoryUploadRuleConfig(rule, defaults)
		if err != nil {
			return nil, err
		}
		configs = append(configs, cfg)
	}
	return configs, nil
}

func buildDirectoryUploadRuleConfig(rule *models.DirectoryUploadRuntimeRule, defaults models.SettingStrm) (directoryUploadRuleConfig, error) {
	if rule == nil {
		return directoryUploadRuleConfig{}, errors.New("目录监控规则为空")
	}
	setting := (models.SettingStrm{VideoExt: rule.VideoExt, MetaExt: rule.MetaExt}).DecodeArr(false)
	if setting == nil {
		return directoryUploadRuleConfig{}, fmt.Errorf("读取目录监控规则 %d 的扩展名设置失败", rule.ID)
	}
	videoExt := normalizeExtensionList(setting.VideoExtArr)
	metaExt := normalizeExtensionList(setting.MetaExtArr)
	if len(videoExt) == 0 {
		videoExt = normalizeExtensionList(defaults.VideoExtArr)
	}
	if len(metaExt) == 0 {
		metaExt = normalizeExtensionList(defaults.MetaExtArr)
	}
	extensions := slices.Clone(videoExt)
	if rule.UploadMetadata {
		extensions = append(extensions, metaExt...)
	}
	slices.Sort(extensions)
	return directoryUploadRuleConfig{
		rule:       rule.DirectoryUploadRule,
		extensions: slices.Compact(extensions),
	}, nil
}

func (config directoryUploadRuleConfig) snapshot() directoryUploadRuleConfig {
	config.rule.BaseModel = models.BaseModel{ID: config.rule.ID}
	config.rule.IgnorePatterns = nil // 使用已保存的 IgnorePatternsStr 比较，不比较解析后的切片。
	if config.rule.SyncPathId != nil {
		v := *config.rule.SyncPathId
		config.rule.SyncPathId = &v
	}
	if config.rule.MinVideoSizeBytes != nil {
		v := *config.rule.MinVideoSizeBytes
		config.rule.MinVideoSizeBytes = &v
	}
	config.extensions = slices.Clone(config.extensions)
	return config
}

// ScanRuleNow 使用运行中的目录上传服务执行一次补偿扫描。
func ScanRuleNow(ctx context.Context, rule *models.DirectoryUploadRule) (int, error) {
	globalService.Lock()
	service := globalService.service
	globalService.Unlock()
	if service == nil {
		service = NewService(ServiceOptions{})
	}
	return service.ScanRule(ctx, rule)
}
