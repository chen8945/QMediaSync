package transfer

import (
	"context"
	"sync"
	"time"

	"golang.org/x/time/rate"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
)

// DownloadQueue 封装基于泛型 Queue[*models.DbDownloadTask] 的持久化下载队列与启动速率限制器。
type DownloadQueue struct {
	*Queue[*models.DbDownloadTask]
	limiter        *rate.Limiter
	retryMu        sync.Mutex
	retryTriggered bool
}

// DefaultDownloadQueue 全局下载队列实例。
var DefaultDownloadQueue *DownloadQueue

// InitDownloadQueue 创建全局下载队列实例；启动恢复完成后由应用调用 Start 开放派发。
func InitDownloadQueue() bool {
	if DefaultDownloadQueue != nil {
		return true
	}
	DefaultDownloadQueue = NewDownloadQueue(configsettings.GetThreadSettingsSnapshot().DownloadThreads)
	return true
}

// NewDownloadQueue 创建指定并发上限与启动 QPS 的下载队列实例。
func NewDownloadQueue(maxConcurrency int) *DownloadQueue {
	if maxConcurrency <= 0 {
		maxConcurrency = 1
	}
	dq := &DownloadQueue{
		limiter: rate.NewLimiter(rate.Limit(maxConcurrency), maxConcurrency),
	}
	dq.Queue = NewQueue(QueueConfig[*models.DbDownloadTask]{
		Concurrency:  maxConcurrency,
		BaseInterval: 100 * time.Millisecond,
		ID:           func(task *models.DbDownloadTask) uint { return task.ID },
		FetchCandidates: func(ctx context.Context, limit int, excluded []uint) ([]*models.DbDownloadTask, error) {
			return dq.pendingTasks(ctx, limit, excluded)
		},
		ScopeMatched: func(task *models.DbDownloadTask, scope models.TransferSuspendScope) bool {
			if task == nil {
				return false
			}
			return matchesTransferSuspendScope(task.AccountId, task.SyncPathId, task.SourceType, scope)
		},
		Prepare: dq.limiter.Wait,
		Run:     dq.download,
		OnRunningChanged: func(running bool) {
			realtime.BroadcastQueueStatusChanged(realtime.EventDownloadQueueStatusChanged, running)
		},
	})
	return dq
}

func (dq *DownloadQueue) pendingTasks(ctx context.Context, limit int, excluded []uint) ([]*models.DbDownloadTask, error) {
	exclusions := dq.SuspendedScopes()
	total, err := models.CountRunnablePendingDownloadTasksExcluding(ctx, exclusions)
	if err != nil {
		helpers.AppLogger.Errorf("查询待下载任务失败：%v", err)
		return nil, err
	}
	if total == 0 {
		downloading, err := models.CountRunnableDownloadingTasks(ctx)
		if err != nil {
			return nil, err
		}
		dq.retryMu.Lock()
		retry := dq.IsIdleGeneration(ctx) && downloading == 0 && !dq.retryTriggered
		if retry {
			dq.retryTriggered = true
		}
		dq.retryMu.Unlock()
		if retry {
			if err := models.RetryFailedDownloadTasksExcluding(ctx, models.DefaultQueueRetryMax, exclusions); err != nil {
				dq.retryMu.Lock()
				dq.retryTriggered = false
				dq.retryMu.Unlock()
				helpers.AppLogger.Errorf("下载队列自动重试失败任务失败：%v", err)
				return nil, err
			}
			models.TriggerEmbyLibraryRefreshCheck()
		}
		return nil, nil
	}
	dq.retryMu.Lock()
	dq.retryTriggered = false
	dq.retryMu.Unlock()
	tasks, err := models.FindRunnablePendingDownloadTasksExcluding(ctx, limit, excluded, exclusions)
	if err != nil {
		helpers.AppLogger.Errorf("读取待下载任务失败：%v", err)
	}
	return tasks, err
}

func matchesTransferSuspendScope(accountID, syncPathID uint, sourceType models.SourceType, scope models.TransferSuspendScope) bool {
	if scope.AccountID > 0 && accountID == scope.AccountID {
		return true
	}
	if scope.SyncPathID > 0 && syncPathID == scope.SyncPathID {
		return true
	}
	if scope.AccountID == 0 && scope.SyncPathID == 0 && scope.SourceType != "" && sourceType == scope.SourceType {
		return true
	}
	return false
}

// Claim 原子抢占待下载任务并广播状态变更。
func (dq *DownloadQueue) Claim(ctx context.Context, task *models.DbDownloadTask) bool {
	return models.ClaimPendingDownloadTask(ctx, task)
}

func (dq *DownloadQueue) download(ctx context.Context, task *models.DbDownloadTask) {
	if dq.Claim(ctx, task) {
		ExecuteDownloadTask(ctx, task)
	}
}

// UpdateConcurrency 热更新后续下载任务的并发上限和启动 QPS，保持暂停状态与在途任务不变。
func (dq *DownloadQueue) UpdateConcurrency(limit int) {
	if dq == nil || limit <= 0 {
		return
	}
	dq.limiter.SetLimit(rate.Limit(limit))
	dq.limiter.SetBurst(limit)
	dq.Queue.UpdateConcurrency(limit)
}

// Restart 恢复派发，不重建或复位已有记录。
func (dq *DownloadQueue) Restart() {
	if dq != nil {
		dq.Start()
	}
}

// ResetRetryTrigger 清除空闲自动重试标记并立即唤醒队列检查失败任务。
func (dq *DownloadQueue) ResetRetryTrigger() {
	if dq == nil {
		return
	}
	dq.retryMu.Lock()
	dq.retryTriggered = false
	dq.retryMu.Unlock()
	dq.Signal()
}

// SuspendScope 按作用域临时挂起下载队列，释放时重置空闲自动重试标记并唤醒调度。
func (dq *DownloadQueue) SuspendScope(scope models.TransferSuspendScope) func() {
	if dq == nil || scope.IsEmpty() {
		return func() {}
	}
	release := dq.Queue.SuspendScope(scope)
	return sync.OnceFunc(func() {
		dq.retryMu.Lock()
		dq.retryTriggered = false
		dq.retryMu.Unlock()
		release()
	})
}

// SignalDownloadQueue 立即唤醒全局下载队列。
func SignalDownloadQueue() {
	if dq := DefaultDownloadQueue; dq != nil {
		dq.Signal()
	}
}

// StartDownloadQueue 启动全局下载队列。
func StartDownloadQueue() {
	if dq := DefaultDownloadQueue; dq != nil {
		dq.Start()
	}
}

// StopDownloadQueue 停止全局下载队列。
func StopDownloadQueue() {
	if dq := DefaultDownloadQueue; dq != nil {
		dq.Stop()
	}
}

// RestartDownloadQueue 恢复全局下载队列派发。
func RestartDownloadQueue() {
	if dq := DefaultDownloadQueue; dq != nil {
		dq.Start()
	}
}

// SuspendDownloadQueue 临时挂起全局下载队列并返回幂等恢复函数。
func SuspendDownloadQueue() func() {
	if dq := DefaultDownloadQueue; dq != nil {
		return dq.Suspend()
	}
	return func() {}
}

// SuspendDownloadQueueScope 按受影响作用域临时挂起下载队列候选领取并返回幂等恢复函数。
func SuspendDownloadQueueScope(scope models.TransferSuspendScope) func() {
	if dq := DefaultDownloadQueue; dq != nil {
		return dq.SuspendScope(scope)
	}
	return func() {}
}

// UpdateDownloadConcurrency 更新全局下载队列并发上限。
func UpdateDownloadConcurrency(limit int) {
	if dq := DefaultDownloadQueue; dq != nil {
		dq.UpdateConcurrency(limit)
	}
}

// GetDownloadConcurrency 返回全局下载队列并发上限。
func GetDownloadConcurrency() int {
	if dq := DefaultDownloadQueue; dq != nil {
		return dq.GetConcurrency()
	}
	return 0
}

// TriggerMediaLibraryDownloadCheck 重新检查启用媒体服务器端的失败提取任务。
func TriggerMediaLibraryDownloadCheck() {
	if dq := DefaultDownloadQueue; dq != nil {
		dq.ResetRetryTrigger()
	}
}
