package transfer

import (
	"context"
	"time"

	configsettings "qmediasync/internal/config/settings"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/realtime"
)

// UploadQueue 封装基于泛型 Queue[*models.DbUploadTask] 的持久化上传队列调度器。
type UploadQueue struct {
	*Queue[*models.DbUploadTask]
}

// DefaultUploadQueue 全局上传队列实例。
var DefaultUploadQueue *UploadQueue

// InitUploadQueue 创建全局上传队列实例；启动恢复完成后由应用调用 Start 开放派发。
func InitUploadQueue() bool {
	if DefaultUploadQueue != nil {
		return true
	}
	DefaultUploadQueue = NewUploadQueue(configsettings.GetThreadSettingsSnapshot().UploadThreads)
	return true
}

// NewUploadQueue 创建指定并发上限的上传队列实例。
func NewUploadQueue(limit int) *UploadQueue {
	if limit < models.DefaultUploadThreads || limit > models.MaxUploadThreads {
		limit = models.DefaultUploadThreads
	}
	uq := &UploadQueue{}
	uq.Queue = NewQueue(QueueConfig[*models.DbUploadTask]{
		Concurrency:  limit,
		BaseInterval: time.Second,
		ID:           func(task *models.DbUploadTask) uint { return task.ID },
		FetchCandidates: func(ctx context.Context, limit int, excluded []uint) ([]*models.DbUploadTask, error) {
			return uq.pendingTasks(ctx, limit, excluded)
		},
		ScopeMatched: func(task *models.DbUploadTask, scope models.TransferSuspendScope) bool {
			if task == nil {
				return false
			}
			return matchesTransferSuspendScope(task.AccountId, task.SyncPathId, task.SourceType, scope)
		},
		Run: ExecuteUploadTask,
		OnRunningChanged: func(running bool) {
			realtime.BroadcastQueueStatusChanged(realtime.EventUploadQueueStatusChanged, running)
		},
	})
	return uq
}

func (uq *UploadQueue) pendingTasks(ctx context.Context, limit int, excluded []uint) ([]*models.DbUploadTask, error) {
	exclusions, epoch := uq.SuspendedScopesWithEpoch()
	total, err := models.CountPendingUploadTasksExcluding(ctx, exclusions)
	if err != nil {
		helpers.AppLogger.Errorf("查询待上传任务失败：%v", err)
		return nil, err
	}
	if total == 0 {
		uploading, err := models.GetUploadingCount(ctx)
		if err != nil {
			return nil, err
		}
		if uploading != 0 {
			return nil, nil
		}
		if claimed, _ := uq.TryClaimIdleRetry(ctx, epoch); claimed {
			if err := models.RetryFailedUploadTasksExcluding(ctx, models.DefaultQueueRetryMax, exclusions); err != nil {
				uq.ReleaseIdleRetry(epoch)
				helpers.AppLogger.Errorf("上传队列自动重试失败任务失败：%v", err)
				return nil, err
			}
		}
		return nil, nil
	}
	uq.ResetIdleRetry()
	tasks, err := models.FindPendingUploadTasksExcluding(ctx, limit, excluded, exclusions)
	if err != nil {
		helpers.AppLogger.Errorf("读取待上传任务失败：%v", err)
		return nil, err
	}
	return tasks, nil
}

// UpdateConcurrency 热更新上传队列并发上限，不改变暂停状态。
func (uq *UploadQueue) UpdateConcurrency(limit int) {
	if uq == nil || limit < models.DefaultUploadThreads || limit > models.MaxUploadThreads {
		return
	}
	uq.Queue.UpdateConcurrency(limit)
}

// Restart 恢复派发，保留已有在途预留。
func (uq *UploadQueue) Restart() {
	if uq != nil {
		uq.Start()
	}
}

// SignalUploadQueue 立即唤醒全局上传队列。
func SignalUploadQueue() {
	if uq := DefaultUploadQueue; uq != nil {
		uq.Signal()
	}
}

// StartUploadQueue 启动全局上传队列。
func StartUploadQueue() {
	if uq := DefaultUploadQueue; uq != nil {
		uq.Start()
	}
}

// StopUploadQueue 停止全局上传队列。
func StopUploadQueue() {
	if uq := DefaultUploadQueue; uq != nil {
		uq.Stop()
	}
}

// RestartUploadQueue 恢复全局上传队列派发。
func RestartUploadQueue() {
	if uq := DefaultUploadQueue; uq != nil {
		uq.Start()
	}
}

// SuspendUploadQueue 临时挂起全局上传队列并返回幂等恢复函数。
func SuspendUploadQueue() func() {
	if uq := DefaultUploadQueue; uq != nil {
		return uq.Suspend()
	}
	return func() {}
}

// SuspendUploadQueueScope 按受影响作用域临时挂起上传队列候选领取并返回幂等恢复函数。
func SuspendUploadQueueScope(scope models.TransferSuspendScope) func() {
	if uq := DefaultUploadQueue; uq != nil {
		return uq.SuspendScope(scope)
	}
	return func() {}
}

// UpdateUploadConcurrency 更新全局上传队列并发上限。
func UpdateUploadConcurrency(limit int) {
	if uq := DefaultUploadQueue; uq != nil {
		uq.UpdateConcurrency(limit)
	}
}

// GetUploadConcurrency 返回全局上传队列并发上限。
func GetUploadConcurrency() int {
	if uq := DefaultUploadQueue; uq != nil {
		return uq.GetConcurrency()
	}
	return 0
}
