package emby

import (
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
)

func init() {
	RegisterOrchestrationHooks()
}

// NewClient 根据媒体服务器配置构造绑定预期产品类型的远端客户端。
func NewClient(config *models.MediaServerConfig) *embyclientrestgo.Client {
	if config == nil {
		return embyclientrestgo.NewClientForProduct("", "", embyclientrestgo.Product("invalid"))
	}
	return config.Client()
}

// RegisterOrchestrationHooks 向 models 注册 internal/emby 承载的全部编排、刷新调度、
// 云盘删盘 Provider、受管 STRM 自动探测与媒体信息提取实现。
// Wave 2 可在 app/bootstrap.go 中显式调用，init() 亦默认完成幂等注册以保证独立测试开箱可用。
func RegisterOrchestrationHooks() {
	models.RegisterEmbyOrchestrationHooks(models.EmbyOrchestrationHooks{
		NewDeleteProvider: NewDeleteProvider,

		PrepareSTRMReferences:         PrepareSTRMReferences,
		RecoverJellyfinSTRMSources:    RecoverJellyfinSTRMSources,
		ValidatePreparedSTRMReference: ValidatePreparedSTRMReference,
		ReadEmbyAutoSTRM:              ReadEmbyAutoSTRM,

		DownloadMediaLibraryInfo:    ExecuteMediaLibraryDownload,
		ValidateLegacyMediaDownload: ValidateLegacyMediaDownload,

		InitRefreshCoordinator:            InitRefreshCoordinator,
		StopRefreshCoordinator:            StopRefreshCoordinator,
		RefreshCoordinatorStopChan:        refreshCoordinatorStopChan,
		CheckPendingRefreshTasks:          CheckPendingRefreshTasks,
		TriggerRefreshCheck:               TriggerRefreshCheck,
		ScheduleNextRefreshCheck:          ScheduleNextRefreshCheck,
		HandleDownloadTaskStatusChanged:   HandleDownloadTaskStatusChanged,
		EnqueueRefreshDownloadTaskChanged: EnqueueRefreshDownloadTaskChanged,

		ResolveEmbyRefreshTarget:                      ResolveEmbyRefreshTarget,
		ResolveMediaLibraryRefreshTarget:              ResolveMediaLibraryRefreshTarget,
		ResolveMediaLibraryRefreshTargets:             ResolveMediaLibraryRefreshTargets,
		ResolveMediaLibraryRefreshTargetsByLocalPath:  ResolveMediaLibraryRefreshTargetsByLocalPath,
		ResolveMediaLibraryRefreshTargetsByLocalPaths: ResolveMediaLibraryRefreshTargetsByLocalPaths,
		RequestEmbyLibraryRefreshBySyncPathId:         RequestEmbyLibraryRefreshBySyncPathId,
		RequestEmbyRefreshTargets:                     RequestEmbyRefreshTargets,
		RequestMediaLibraryRefreshTargets:             RequestMediaLibraryRefreshTargets,
		RequestMediaLibraryRefreshByLocalPaths:        RequestMediaLibraryRefreshByLocalPaths,
		RequestEmbyRefreshBySyncFile:                  RequestEmbyRefreshBySyncFile,
		RequestMediaLibraryRefreshBySyncFile:          RequestMediaLibraryRefreshBySyncFile,

		ResetRefreshTestState:               resetRefreshTestState,
		DrainRefreshCheckChan:               drainRefreshCheckChan,
		RefreshCheckSignalChan:              refreshCheckSignalChan,
		ScheduledRefreshCheckState:          scheduledRefreshCheckState,
		SetNextRefreshCheckTimer:            setNextEmbyLibraryRefreshCheckTimer,
		FlushRefreshDownloadEventBatch:      flushPendingEmbyRefreshDownloadTaskChanges,
		RefreshLibraryTaskContext:           RefreshLibraryTaskContext,
		ExecuteRefreshTaskContext:           ExecuteRefreshTaskContext,
		ResolveTargetLibraryRemoteContext:   ResolveTargetLibraryRemoteContext,
		SchedulableMediaLibraryRefreshTypes: schedulableMediaLibraryRefreshTypes,
	})
}
