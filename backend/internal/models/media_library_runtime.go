package models

import (
	"context"
	"sync/atomic"
)

// EmbyOrchestrationHooks 由 internal/medialibrary/emby 注册，仅保留供下层包（models/transfer/syncstrm）
// 触发媒体信息提取与媒体库刷新编排所需的最小回调端口，不依赖任何 medialibrary/client 类型。
type EmbyOrchestrationHooks struct {
	DownloadMediaLibraryInfo          func(ctx context.Context, task *DbDownloadTask)
	TriggerRefreshCheck               func()
	ScheduleNextRefreshCheck          func()
	EnqueueRefreshDownloadTaskChanged func(syncPathID, syncFileID uint, eventAt int64)

	ResolveMediaLibraryRefreshTarget  func(kind MediaServerType, syncFile *SyncFile) (EmbyRefreshTarget, error)
	ResolveMediaLibraryRefreshTargets func(syncFile *SyncFile) ([]EmbyRefreshTarget, error)
	RequestMediaLibraryRefreshTargets func(syncPathID uint, targets []EmbyRefreshTarget) error
}

var embyOrchestrationHooks atomic.Pointer[EmbyOrchestrationHooks]

// RegisterEmbyOrchestrationHooks 注册由 internal/medialibrary/emby 实现的最小运行时回调。
func RegisterEmbyOrchestrationHooks(hooks EmbyOrchestrationHooks) {
	copyHooks := hooks
	embyOrchestrationHooks.Store(&copyHooks)
}

// SwapEmbyOrchestrationHooks 原子替换运行时回调并返回旧值（主要供测试隔离恢复）。
func SwapEmbyOrchestrationHooks(hooks *EmbyOrchestrationHooks) *EmbyOrchestrationHooks {
	if hooks == nil {
		return embyOrchestrationHooks.Swap(nil)
	}
	copyHooks := *hooks
	return embyOrchestrationHooks.Swap(&copyHooks)
}

func getEmbyOrchestrationHooks() *EmbyOrchestrationHooks {
	return embyOrchestrationHooks.Load()
}
