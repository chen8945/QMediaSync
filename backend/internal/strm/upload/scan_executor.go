package directoryupload

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

const defaultScanConcurrency = 2

type scanSlotHeldKey struct{}

type scanRequest struct {
	rule *models.DirectoryUploadRule
	root string
	scan scanFunc
}

type scanFunc func(context.Context, *models.DirectoryUploadRule, string) (int, error)

type scanEntry struct {
	key     string
	ruleID  uint
	request scanRequest
	ctx     context.Context
	running bool
}

type scanExecutor struct {
	sem         chan struct{}
	wg          sync.WaitGroup
	mu          sync.Mutex
	inflight    map[string]*scanEntry
	rulePending map[uint]int
	ruleDone    map[uint]chan struct{}
	queue       []*scanEntry
	running     bool
	scan        scanFunc
}

func newScanExecutor(scan scanFunc) *scanExecutor {
	return newScanExecutorWithScanFunc(defaultScanConcurrency, scan)
}

func newScanExecutorWithScanFunc(concurrency int, scan scanFunc) *scanExecutor {
	if concurrency <= 0 {
		concurrency = defaultScanConcurrency
	}
	if scan == nil {
		scan = func(context.Context, *models.DirectoryUploadRule, string) (int, error) {
			return 0, nil
		}
	}
	return &scanExecutor{
		sem:         make(chan struct{}, concurrency),
		inflight:    make(map[string]*scanEntry),
		rulePending: make(map[uint]int),
		ruleDone:    make(map[uint]chan struct{}),
		scan:        scan,
	}
}

func (executor *scanExecutor) Enqueue(ctx context.Context, request scanRequest) {
	if executor == nil || ctx == nil || ctx.Err() != nil {
		return
	}
	key, root, ok := request.scanKey()
	if !ok {
		return
	}

	executor.mu.Lock()
	if ctx.Err() != nil {
		executor.mu.Unlock()
		return
	}
	entry := &scanEntry{
		key:     key,
		ruleID:  request.rule.ID,
		request: scanRequest{rule: request.rule, root: root, scan: request.scan},
		ctx:     ctx,
	}
	if existing, exists := executor.inflight[key]; exists {
		if existing.ctx.Err() == nil {
			executor.mu.Unlock()
			return
		}
		executor.inflight[key] = entry
	} else {
		executor.inflight[key] = entry
	}
	executor.queue = append(executor.queue, entry)
	executor.incrementRulePendingLocked(entry.ruleID)
	shouldStart := !executor.running
	if shouldStart {
		executor.running = true
		executor.wg.Add(1)
	}
	executor.mu.Unlock()
	if shouldStart {
		go executor.run()
	}
}

func (executor *scanExecutor) run() {
	defer executor.wg.Done()
	for {
		request, ok := executor.next()
		if !ok {
			return
		}
		executor.start(request)
	}
}

func (executor *scanExecutor) next() (*scanEntry, bool) {
	executor.mu.Lock()
	defer executor.mu.Unlock()
	if len(executor.queue) == 0 {
		executor.running = false
		return nil, false
	}
	request := executor.queue[0]
	executor.queue = executor.queue[1:]
	return request, true
}

func (executor *scanExecutor) start(entry *scanEntry) {
	if entry == nil {
		return
	}
	select {
	case executor.sem <- struct{}{}:
	case <-entry.ctx.Done():
		executor.finishEntry(entry)
		return
	}
	if err := entry.ctx.Err(); err != nil {
		executor.releaseSemaphore()
		executor.finishEntry(entry)
		return
	}
	if !executor.markRunning(entry) {
		executor.releaseSemaphore()
		return
	}

	executor.wg.Go(func() {
		defer executor.releaseSemaphore()
		defer executor.finishEntry(entry)
		scan := entry.request.scan
		if scan == nil {
			scan = executor.scan
		}
		slotCtx := context.WithValue(entry.ctx, scanSlotHeldKey{}, executor)
		if _, err := scan(slotCtx, entry.request.rule, entry.request.root); err != nil &&
			entry.ctx.Err() == nil &&
			!errors.Is(err, context.Canceled) {
			helpers.AppLogger.Warnf("[目录上传] 规则 %d 扫描目录 %s 失败：%v", entry.request.rule.ID, entry.request.root, err)
		}
	})
}

// runWithSlot 在同一并发上限（默认最多 2 个并发扫描）内同步执行扫描，若已在执行器工作协程中则直接复用当前槽位。
func (executor *scanExecutor) runWithSlot(ctx context.Context, fn func(context.Context) (int, error)) (int, error) {
	if fn == nil {
		return 0, nil
	}
	if executor == nil || (ctx != nil && ctx.Value(scanSlotHeldKey{}) == executor) {
		return fn(ctx)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case executor.sem <- struct{}{}:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	defer executor.releaseSemaphore()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return fn(context.WithValue(ctx, scanSlotHeldKey{}, executor))
}

func (executor *scanExecutor) Wait() {
	if executor == nil {
		return
	}
	executor.wg.Wait()
}

// WaitRule 等待指定规则已入队或正在执行的扫描任务排空；已取消且尚未开始执行的排队项会立即丢弃，不阻塞在其他规则之后。
func (executor *scanExecutor) WaitRule(ruleID uint) {
	if executor == nil {
		return
	}
	for {
		executor.mu.Lock()
		executor.pruneCanceledQueuedLocked(ruleID)
		if executor.rulePending[ruleID] == 0 {
			executor.mu.Unlock()
			return
		}
		if executor.ruleDone == nil {
			executor.ruleDone = make(map[uint]chan struct{})
		}
		done := executor.ruleDone[ruleID]
		if done == nil {
			done = make(chan struct{})
			executor.ruleDone[ruleID] = done
		}
		executor.mu.Unlock()
		<-done
	}
}

func (executor *scanExecutor) markRunning(entry *scanEntry) bool {
	executor.mu.Lock()
	defer executor.mu.Unlock()
	if executor.inflight[entry.key] != entry {
		executor.decrementRulePendingLocked(entry.ruleID)
		return false
	}
	if err := entry.ctx.Err(); err != nil {
		delete(executor.inflight, entry.key)
		executor.decrementRulePendingLocked(entry.ruleID)
		return false
	}
	entry.running = true
	return true
}

func (executor *scanExecutor) releaseSemaphore() {
	<-executor.sem
}

func (executor *scanExecutor) finishEntry(entry *scanEntry) {
	if entry == nil {
		return
	}
	executor.mu.Lock()
	if executor.inflight[entry.key] == entry {
		delete(executor.inflight, entry.key)
	}
	executor.decrementRulePendingLocked(entry.ruleID)
	executor.mu.Unlock()
}

func (executor *scanExecutor) incrementRulePendingLocked(ruleID uint) {
	if executor.rulePending == nil {
		executor.rulePending = make(map[uint]int)
	}
	executor.rulePending[ruleID]++
}

func (executor *scanExecutor) decrementRulePendingLocked(ruleID uint) {
	count := executor.rulePending[ruleID]
	if count <= 1 {
		delete(executor.rulePending, ruleID)
		if done := executor.ruleDone[ruleID]; done != nil {
			close(done)
			delete(executor.ruleDone, ruleID)
		}
		return
	}
	executor.rulePending[ruleID] = count - 1
}

func (executor *scanExecutor) pruneCanceledQueuedLocked(ruleID uint) {
	if len(executor.queue) == 0 {
		return
	}
	kept := executor.queue[:0]
	for _, entry := range executor.queue {
		if entry != nil && entry.ruleID == ruleID && entry.ctx != nil && entry.ctx.Err() != nil {
			if executor.inflight[entry.key] == entry {
				delete(executor.inflight, entry.key)
			}
			executor.decrementRulePendingLocked(entry.ruleID)
			continue
		}
		kept = append(kept, entry)
	}
	for i := len(kept); i < len(executor.queue); i++ {
		executor.queue[i] = nil
	}
	executor.queue = kept
}

func (request scanRequest) scanKey() (string, string, bool) {
	if request.rule == nil || request.root == "" {
		return "", "", false
	}
	root := filepath.Clean(request.root)
	return fmt.Sprintf("%d:%s", request.rule.ID, root), root, true
}
