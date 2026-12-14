package directoryupload

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/models"
)

const (
	defaultStabilitySchedulerWorkers = 2
	maxStabilityConsecutiveErrors    = 3
)

// StableFile 是已通过稳定性检查的文件。
type StableFile struct {
	Path      string
	Size      int64
	ModTime   time.Time
	Signature string
}

type stabilityCandidate struct {
	path              string
	signature         string
	size              int64
	modTime           time.Time
	stableSince       time.Time
	stableCount       int
	consecutiveErrors int
}

type stabilityProbe struct {
	path        string
	info        os.FileInfo
	drop        bool
	statErr     error
	boundaryErr error
}

// StabilityQueueOptions 是稳定性队列依赖。
type StabilityQueueOptions struct {
	Now  func() time.Time
	Stat func(string) (os.FileInfo, error)
}

// StabilityQueue 跟踪待稳定的本地文件；所有磁盘 Stat/EvalSymlinks 均在锁外执行。
type StabilityQueue struct {
	mutex      sync.Mutex
	now        func() time.Time
	stat       func(string) (os.FileInfo, error)
	candidates map[uint]map[string]*stabilityCandidate
}

// NewStabilityQueue 创建稳定性队列。
func NewStabilityQueue(options StabilityQueueOptions) *StabilityQueue {
	now := options.Now
	if now == nil {
		now = time.Now
	}
	stat := options.Stat
	if stat == nil {
		stat = os.Stat
	}
	return &StabilityQueue{
		now:        now,
		stat:       stat,
		candidates: make(map[uint]map[string]*stabilityCandidate),
	}
}

// Track 把文件加入稳定性队列。
func (q *StabilityQueue) Track(ruleID uint, path string) {
	if q == nil || ruleID == 0 || path == "" {
		return
	}
	q.mutex.Lock()
	defer q.mutex.Unlock()

	if q.candidates[ruleID] == nil {
		q.candidates[ruleID] = make(map[string]*stabilityCandidate)
	}
	if _, ok := q.candidates[ruleID][path]; !ok {
		q.candidates[ruleID][path] = &stabilityCandidate{path: path}
	}
}

// ClearRule 清理指定规则在稳定性队列中的全部候选路径。
func (q *StabilityQueue) ClearRule(ruleID uint) {
	if q == nil || ruleID == 0 {
		return
	}
	q.mutex.Lock()
	delete(q.candidates, ruleID)
	q.mutex.Unlock()
}

// PendingPaths 返回指定规则当前待稳定文件路径。
func (q *StabilityQueue) PendingPaths(ruleID uint) []string {
	if q == nil || ruleID == 0 {
		return []string{}
	}
	q.mutex.Lock()
	defer q.mutex.Unlock()

	paths := make([]string, 0, len(q.candidates[ruleID]))
	for path := range q.candidates[ruleID] {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

// Check 执行一次稳定性检查，返回本轮稳定的文件。
// 阶段 1 短锁拷贝路径；阶段 2 锁外执行 os.Stat 与真实路径边界校验；阶段 3 短锁更新状态。
func (q *StabilityQueue) Check(rule *models.DirectoryUploadRule) ([]StableFile, error) {
	if q == nil || rule == nil || rule.ID == 0 {
		return []StableFile{}, nil
	}

	// Phase 1: 短锁拷贝待探测路径。
	q.mutex.Lock()
	ruleCandidates := q.candidates[rule.ID]
	if len(ruleCandidates) == 0 {
		q.mutex.Unlock()
		return []StableFile{}, nil
	}
	paths := make([]string, 0, len(ruleCandidates))
	for path := range ruleCandidates {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	statFn := q.stat
	nowFn := q.now
	q.mutex.Unlock()

	// Phase 2: 锁外执行全部文件系统 I/O（Stat 与 EvalSymlinks），按路径记录错误以免单文件异常饿死同规则健康文件。
	// 每轮 Check 仅解析一次监控根目录真实路径，避免按候选文件数重复 EvalSymlinks(monitorPath)。
	var (
		hasMonitorPath   = rule.MonitorPath != ""
		cleanMonitorPath string
		monitorRealRoot  string
		monitorRootErr   error
	)
	if hasMonitorPath {
		cleanMonitorPath = filepath.Clean(rule.MonitorPath)
		monitorRealRoot, monitorRootErr = resolveMonitorRoot(rule.MonitorPath)
	}
	probes := make([]stabilityProbe, 0, len(paths))
	for _, path := range paths {
		info, err := statFn(path)
		if err != nil {
			if os.IsNotExist(err) {
				probes = append(probes, stabilityProbe{path: path, drop: true})
				continue
			}
			probes = append(probes, stabilityProbe{path: path, statErr: err})
			continue
		}
		var boundaryErr error
		if hasMonitorPath {
			var checkErr error
			if strings.TrimSpace(rule.MonitorPath) == "" {
				checkErr = errors.New("监控目录不能为空")
			} else if _, err := relativePathInMonitor(cleanMonitorPath, path); err != nil {
				checkErr = err
			} else if monitorRootErr != nil {
				checkErr = monitorRootErr
			} else if _, err := ensurePathResolvesWithinResolvedMonitor(monitorRealRoot, path); err != nil {
				checkErr = err
			}
			if checkErr != nil {
				if shouldSkipMonitorBoundaryError(checkErr) {
					probes = append(probes, stabilityProbe{path: path, drop: true})
					continue
				}
				boundaryErr = checkErr
			}
		}
		probes = append(probes, stabilityProbe{
			path:        path,
			info:        info,
			boundaryErr: boundaryErr,
		})
	}

	// Phase 3: 短锁回写探测结果并收集已稳定文件。
	q.mutex.Lock()
	defer q.mutex.Unlock()

	ruleCandidates = q.candidates[rule.ID]
	if len(ruleCandidates) == 0 {
		return []StableFile{}, nil
	}
	now := nowFn()
	requiredCount := models.DirectoryUploadDefaultStabilityRequiredCount
	requiredDuration := time.Duration(models.DirectoryUploadDefaultStabilitySeconds) * time.Second
	minStableCount := requiredCount
	if requiredDuration <= 0 && minStableCount > 1 {
		minStableCount--
	}
	ready := make([]StableFile, 0)
	var probeErrs []error
	for _, probe := range probes {
		candidate, exists := ruleCandidates[probe.path]
		if !exists {
			continue
		}
		if probe.drop {
			delete(ruleCandidates, probe.path)
			continue
		}
		if probe.boundaryErr != nil {
			delete(ruleCandidates, probe.path)
			probeErrs = append(probeErrs, fmt.Errorf("检查候选文件 %s 失败：%w", probe.path, probe.boundaryErr))
			continue
		}
		if probe.statErr != nil {
			candidate.stableCount = 0
			candidate.consecutiveErrors++
			if isPermanentStabilityProbeError(probe.statErr) || candidate.consecutiveErrors >= maxStabilityConsecutiveErrors {
				delete(ruleCandidates, probe.path)
			}
			probeErrs = append(probeErrs, fmt.Errorf("检查候选文件 %s 失败：%w", probe.path, probe.statErr))
			continue
		}
		if probe.info == nil || probe.info.IsDir() {
			delete(ruleCandidates, probe.path)
			continue
		}
		candidate.consecutiveErrors = 0
		signature := fileSignature(probe.info)
		if candidate.signature == "" || candidate.signature != signature {
			candidate.signature = signature
			candidate.size = probe.info.Size()
			candidate.modTime = probe.info.ModTime()
			candidate.stableSince = now
			candidate.stableCount = 0
			continue
		}
		candidate.stableCount++
		if candidate.stableCount < minStableCount {
			continue
		}
		if requiredDuration > 0 && now.Sub(candidate.stableSince) < requiredDuration {
			continue
		}
		ready = append(ready, StableFile{
			Path:      probe.path,
			Size:      candidate.size,
			ModTime:   candidate.modTime,
			Signature: candidate.signature,
		})
		delete(ruleCandidates, probe.path)
	}
	sort.Slice(ready, func(i, j int) bool {
		return ready[i].Path < ready[j].Path
	})
	return ready, errors.Join(probeErrs...)
}

func isPermanentStabilityProbeError(err error) bool {
	return errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrInvalid)
}

func fileSignature(info os.FileInfo) string {
	if info == nil {
		return ""
	}
	// 目录监控源文件签名保持 v1:size:mtime_ns，避免引入跨平台语义不稳定或 IO 成本高的字段。
	return models.BuildDirectoryUploadSourceFingerprint(info.Size(), info.ModTime().UnixNano())
}

// StabilitySchedulerOptions 配置全局共享稳定性调度器。
type StabilitySchedulerOptions struct {
	WorkerCount int
	Now         func() time.Time
	Process     func(ctx context.Context, rule *models.DirectoryUploadRule)
}

type stabilityScheduleEntry struct {
	ruleID   uint
	rule     *models.DirectoryUploadRule
	ctx      context.Context
	interval time.Duration
	nextRun  time.Time
	inFlight bool
	doneCh   chan struct{}
}

type stabilityJob struct {
	entry     *stabilityScheduleEntry
	rule      *models.DirectoryUploadRule
	ctx       context.Context
	doneCh    chan struct{}
	closeOnce *sync.Once
}

func (j stabilityJob) markDone() {
	if j.doneCh == nil {
		return
	}
	if j.closeOnce != nil {
		j.closeOnce.Do(func() {
			close(j.doneCh)
		})
		return
	}
	close(j.doneCh)
}

type stabilitySchedulerRun struct {
	stopCh          chan struct{}
	scheduleChanged chan struct{}
	workWake        chan struct{}
	wg              sync.WaitGroup
}

// StabilityScheduler 聚合全部活动规则的稳定性检查，通过单一中央调度循环与有界工作池异步执行。
type StabilityScheduler struct {
	workerCount int
	now         func() time.Time
	process     func(ctx context.Context, rule *models.DirectoryUploadRule)

	mu        sync.Mutex
	entries   map[uint]*stabilityScheduleEntry
	pending   []stabilityJob
	activeRun *stabilitySchedulerRun
}

// NewStabilityScheduler 创建全局共享稳定性调度器。
func NewStabilityScheduler(options StabilitySchedulerOptions) *StabilityScheduler {
	workers := options.WorkerCount
	if workers <= 0 {
		workers = defaultStabilitySchedulerWorkers
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	process := options.Process
	if process == nil {
		process = func(context.Context, *models.DirectoryUploadRule) {}
	}
	return &StabilityScheduler{
		workerCount: workers,
		now:         now,
		process:     process,
		entries:     make(map[uint]*stabilityScheduleEntry),
	}
}

// Register 将规则登记到全局稳定性调度器；按需启动中央调度循环与有界工作池。
func (s *StabilityScheduler) Register(ctx context.Context, rule *models.DirectoryUploadRule, interval time.Duration) {
	if s == nil || rule == nil || rule.ID == 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if interval <= 0 {
		interval = time.Duration(models.DirectoryUploadDefaultStabilityCheckIntervalSeconds) * time.Second
	}
	ruleCopy := *rule

	s.mu.Lock()
	s.entries[rule.ID] = &stabilityScheduleEntry{
		ruleID:   rule.ID,
		rule:     &ruleCopy,
		ctx:      ctx,
		interval: interval,
		nextRun:  s.now().Add(interval),
	}
	run := s.ensureRunLocked()
	s.mu.Unlock()

	signalNonBlocking(run.scheduleChanged)
}

// UpdateRule 在不中断调度的前提下热更新规则快照。
func (s *StabilityScheduler) UpdateRule(rule *models.DirectoryUploadRule) {
	if s == nil || rule == nil || rule.ID == 0 {
		return
	}
	ruleCopy := *rule
	s.mu.Lock()
	if entry, ok := s.entries[rule.ID]; ok {
		entry.rule = &ruleCopy
	}
	s.mu.Unlock()
}

// Unregister 从全局稳定性调度器移除规则并等待该规则在途检查结束；无剩余规则时自动回收调度协程。
func (s *StabilityScheduler) Unregister(ruleID uint) {
	if s == nil || ruleID == 0 {
		return
	}
	s.mu.Lock()
	entry, ok := s.entries[ruleID]
	var inflightDone chan struct{}
	if ok {
		delete(s.entries, ruleID)
		if entry.inFlight {
			inflightDone = entry.doneCh
		}
	}
	var dropped []stabilityJob
	var stoppedRun *stabilitySchedulerRun
	var activeChanged chan struct{}
	if len(s.entries) == 0 && s.activeRun != nil {
		stoppedRun = s.activeRun
		s.activeRun = nil
		dropped = s.pending
		s.pending = nil
	} else {
		if ok && entry.inFlight && len(s.pending) > 0 {
			kept := s.pending[:0]
			for _, job := range s.pending {
				if job.entry == entry {
					dropped = append(dropped, job)
					continue
				}
				kept = append(kept, job)
			}
			for i := len(kept); i < len(s.pending); i++ {
				s.pending[i] = stabilityJob{}
			}
			if len(kept) == 0 {
				s.pending = nil
			} else {
				s.pending = kept
			}
		}
		if s.activeRun != nil {
			activeChanged = s.activeRun.scheduleChanged
		}
	}
	s.mu.Unlock()

	for _, job := range dropped {
		job.markDone()
	}
	if stoppedRun != nil {
		close(stoppedRun.stopCh)
		stoppedRun.wg.Wait()
		return
	}
	if activeChanged != nil {
		signalNonBlocking(activeChanged)
	}
	if inflightDone != nil {
		<-inflightDone
	}
}

// Stop 停止全局稳定性调度器并等待所有工作协程完整退出。
func (s *StabilityScheduler) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	clear(s.entries)
	dropped := s.pending
	s.pending = nil
	run := s.activeRun
	s.activeRun = nil
	s.mu.Unlock()

	for _, job := range dropped {
		job.markDone()
	}
	if run != nil {
		close(run.stopCh)
		run.wg.Wait()
	}
}

// ActiveRuleCount 返回当前登记在调度器中的规则数量。
func (s *StabilityScheduler) ActiveRuleCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

// WorkerCount 返回调度器的有界工作协程上限。
func (s *StabilityScheduler) WorkerCount() int {
	if s == nil {
		return 0
	}
	return s.workerCount
}

func (s *StabilityScheduler) ensureRunLocked() *stabilitySchedulerRun {
	if s.activeRun != nil {
		return s.activeRun
	}
	run := &stabilitySchedulerRun{
		stopCh:          make(chan struct{}),
		scheduleChanged: make(chan struct{}, 1),
		workWake:        make(chan struct{}, 1),
	}
	s.activeRun = run
	run.wg.Add(1 + s.workerCount)
	go s.runSchedulerLoop(run)
	for range s.workerCount {
		go s.runWorker(run)
	}
	return run
}

func (s *StabilityScheduler) runSchedulerLoop(run *stabilitySchedulerRun) {
	defer run.wg.Done()
	for {
		waitDuration, hasTimer := s.dispatchDueEntries(run)
		if !hasTimer {
			select {
			case <-run.stopCh:
				return
			case <-run.scheduleChanged:
				continue
			}
		}
		timer := time.NewTimer(waitDuration)
		select {
		case <-run.stopCh:
			timer.Stop()
			return
		case <-run.scheduleChanged:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (s *StabilityScheduler) dispatchDueEntries(run *stabilitySchedulerRun) (time.Duration, bool) {
	s.mu.Lock()
	if s.activeRun != run {
		s.mu.Unlock()
		return 0, false
	}
	now := s.now()
	var earliest time.Time
	hasNext := false
	dispatched := false
	for _, entry := range s.entries {
		if entry.inFlight {
			continue
		}
		if entry.ctx.Err() != nil {
			continue
		}
		if !now.Before(entry.nextRun) {
			entry.inFlight = true
			entry.doneCh = make(chan struct{})
			ruleCopy := *entry.rule
			s.pending = append(s.pending, stabilityJob{
				entry:     entry,
				rule:      &ruleCopy,
				ctx:       entry.ctx,
				doneCh:    entry.doneCh,
				closeOnce: new(sync.Once),
			})
			dispatched = true
			continue
		}
		if !hasNext || entry.nextRun.Before(earliest) {
			earliest = entry.nextRun
			hasNext = true
		}
	}
	s.mu.Unlock()

	if dispatched {
		signalNonBlocking(run.workWake)
	}
	if !hasNext {
		return 0, false
	}
	wait := earliest.Sub(now)
	if wait <= 0 {
		wait = time.Millisecond
	}
	return wait, true
}

func (s *StabilityScheduler) runWorker(run *stabilitySchedulerRun) {
	defer run.wg.Done()
	for {
		job, ok := s.popPendingJob(run)
		if !ok {
			select {
			case <-run.stopCh:
				return
			case <-run.workWake:
				continue
			}
		}
		if job.ctx.Err() == nil {
			s.process(job.ctx, job.rule)
		}
		s.finishJob(run, job)
	}
}

func (s *StabilityScheduler) popPendingJob(run *stabilitySchedulerRun) (stabilityJob, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeRun != run || len(s.pending) == 0 {
		return stabilityJob{}, false
	}
	job := s.pending[0]
	s.pending[0] = stabilityJob{}
	s.pending = s.pending[1:]
	if len(s.pending) == 0 {
		s.pending = nil
	}
	if len(s.pending) > 0 {
		signalNonBlocking(run.workWake)
	}
	return job, true
}

func (s *StabilityScheduler) finishJob(run *stabilitySchedulerRun, job stabilityJob) {
	s.mu.Lock()
	if current, ok := s.entries[job.entry.ruleID]; ok && current == job.entry {
		current.inFlight = false
		current.nextRun = s.now().Add(current.interval)
	}
	active := s.activeRun == run
	s.mu.Unlock()

	job.markDone()
	if active {
		signalNonBlocking(run.scheduleChanged)
	}
}

func signalNonBlocking(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
