package emby

import (
	embyclientrestgo "qmediasync/internal/medialibrary/client"
	"qmediasync/internal/models"
)

// NewClient 根据媒体服务器配置构造绑定预期产品类型的远端客户端。
func NewClient(config *models.MediaServerConfig) *embyclientrestgo.Client {
	if config == nil {
		return embyclientrestgo.NewClientForProduct("", "", embyclientrestgo.Product("invalid"))
	}
	expected := embyclientrestgo.Product("invalid")
	if config.MediaServerType == models.MediaServerEmby || config.MediaServerType == models.MediaServerJellyfin {
		expected = embyclientrestgo.Product(config.MediaServerType)
	}
	return embyclientrestgo.NewClientForProduct(config.ServerURL, config.APIKey, expected)
}

// RegisterOrchestrationHooks 向 models 注册供下层包（models/transfer/syncstrm）调用的最小媒体库运行时回调。
// 由 app/bootstrap.go 在启动期统一装配，避免包导入产生进程级副作用。
func RegisterOrchestrationHooks() {
	models.RegisterEmbyOrchestrationHooks(models.EmbyOrchestrationHooks{
		DownloadMediaLibraryInfo:          ExecuteMediaLibraryDownload,
		TriggerRefreshCheck:               TriggerRefreshCheck,
		ScheduleNextRefreshCheck:          ScheduleNextRefreshCheck,
		EnqueueRefreshDownloadTaskChanged: EnqueueRefreshDownloadTaskChanged,
		ResolveMediaLibraryRefreshTarget:  ResolveMediaLibraryRefreshTarget,
		ResolveMediaLibraryRefreshTargets: ResolveMediaLibraryRefreshTargets,
		RequestMediaLibraryRefreshTargets: RequestMediaLibraryRefreshTargets,
	})
}
