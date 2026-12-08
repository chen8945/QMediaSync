package models

import (
	"context"
	"sync/atomic"

	"gorm.io/gorm"

	embyclientrestgo "qmediasync/internal/medialibrary/client"
)

// Client 绑定配置所属端的预期产品，远端明确错配由共用客户端拒绝。
func (c *MediaServerConfig) Client() *embyclientrestgo.Client {
	expected := embyclientrestgo.Product("invalid")
	if c.MediaServerType == MediaServerEmby || c.MediaServerType == MediaServerJellyfin {
		expected = embyclientrestgo.Product(c.MediaServerType)
	}
	return embyclientrestgo.NewClientForProduct(c.ServerURL, c.APIKey, expected)
}

// EmbyOrchestrationHooks 由 internal/emby 注册，承载从 models 迁出的外部客户端调用、
// 刷新协调器、云盘联动删盘 Provider、本地 STRM 自动探测与媒体信息提取执行逻辑。
// models 保留既有导出入口的薄转发桥，确保尚未切换到 internal/emby 的调用方与测试无缝兼容。
type EmbyOrchestrationHooks struct {
	NewDeleteProvider func(file EmbyFrozenFile) (EmbyDeleteProvider, error)

	PrepareSTRMReferences         func(ctx context.Context, collector *EmbyDirectoryEvidenceCollector, snapshot *EmbyItemSnapshot, files []EmbyFrozenFile) error
	RecoverJellyfinSTRMSources    func(ctx context.Context, collector *EmbyDirectoryEvidenceCollector, snapshot *EmbyItemSnapshot) (bool, error)
	ValidatePreparedSTRMReference func(tx *gorm.DB, config *MediaServerConfig, source EmbySnapshotSource, prepared EmbyPreparedSTRMReference) error
	ReadEmbyAutoSTRM              func(reference EmbySTRMReference) (string, EmbySTRMObservation, error)

	DownloadMediaLibraryInfo    func(ctx context.Context, task *DbDownloadTask)
	ValidateLegacyMediaDownload func(task *DbDownloadTask, config *MediaServerConfig) error

	InitRefreshCoordinator            func()
	StopRefreshCoordinator            func()
	RefreshCoordinatorStopChan        func() <-chan struct{}
	CheckPendingRefreshTasks          func()
	TriggerRefreshCheck               func()
	ScheduleNextRefreshCheck          func()
	HandleDownloadTaskStatusChanged   func(payload DownloadTaskStatusChangedPayload)
	EnqueueRefreshDownloadTaskChanged func(syncPathID, syncFileID uint)

	ResolveEmbyRefreshTarget                      func(syncFile *SyncFile) (EmbyRefreshTarget, error)
	ResolveMediaLibraryRefreshTarget              func(kind MediaServerType, syncFile *SyncFile) (EmbyRefreshTarget, error)
	ResolveMediaLibraryRefreshTargets             func(syncFile *SyncFile) ([]EmbyRefreshTarget, error)
	ResolveMediaLibraryRefreshTargetsByLocalPath  func(kind MediaServerType, localPath string) ([]EmbyRefreshTarget, error)
	ResolveMediaLibraryRefreshTargetsByLocalPaths func(localPaths []string) ([]EmbyRefreshTarget, error)
	RequestEmbyLibraryRefreshBySyncPathId         func(syncPathID uint) error
	RequestEmbyRefreshTargets                     func(syncPathID uint, targets []EmbyRefreshTarget) error
	RequestMediaLibraryRefreshTargets             func(syncPathID uint, targets []EmbyRefreshTarget) error
	RequestMediaLibraryRefreshByLocalPaths        func(localPaths []string) error
	RequestEmbyRefreshBySyncFile                  func(syncFile *SyncFile) error
	RequestMediaLibraryRefreshBySyncFile          func(syncFile *SyncFile) error

	ResetRefreshTestState               func()
	DrainRefreshCheckChan               func()
	RefreshCheckSignalChan              func() <-chan struct{}
	ScheduledRefreshCheckState          func() (hasTimer bool, nextCheckAt int64)
	SetNextRefreshCheckTimer            func(nextCheckAt int64, hasNext bool)
	FlushRefreshDownloadEventBatch      func() error
	RefreshLibraryTaskContext           func(ctx context.Context, task *EmbyLibraryRefreshTask) error
	ExecuteRefreshTaskContext           func(ctx context.Context, client *embyclientrestgo.Client, task *EmbyLibraryRefreshTask, configs ...*MediaServerConfig) error
	ResolveTargetLibraryRemoteContext   func(ctx context.Context, target EmbyRefreshTarget, configs ...*MediaServerConfig) EmbyLibraryResolution
	SchedulableMediaLibraryRefreshTypes func() []MediaServerType
}

var embyOrchestrationHooks atomic.Pointer[EmbyOrchestrationHooks]

// RegisterEmbyOrchestrationHooks 注册由 internal/emby 实现的媒体库编排与外部客户端执行钩子。
func RegisterEmbyOrchestrationHooks(hooks EmbyOrchestrationHooks) {
	copyHooks := hooks
	embyOrchestrationHooks.Store(&copyHooks)
}

func getEmbyOrchestrationHooks() *EmbyOrchestrationHooks {
	return embyOrchestrationHooks.Load()
}

func executeEmbyRefreshTask(client *embyclientrestgo.Client, task *EmbyLibraryRefreshTask, configs ...*MediaServerConfig) error {
	return executeEmbyRefreshTaskContext(context.Background(), client, task, configs...)
}

func executeEmbyRefreshTaskContext(ctx context.Context, client *embyclientrestgo.Client, task *EmbyLibraryRefreshTask, configs ...*MediaServerConfig) error {
	if hooks := getEmbyOrchestrationHooks(); hooks != nil && hooks.ExecuteRefreshTaskContext != nil {
		return hooks.ExecuteRefreshTaskContext(ctx, client, task, configs...)
	}
	return nil
}
