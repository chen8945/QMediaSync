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
	expected := embyclientrestgo.Product("invalid")
	if config.MediaServerType == models.MediaServerEmby || config.MediaServerType == models.MediaServerJellyfin {
		expected = embyclientrestgo.Product(config.MediaServerType)
	}
	return embyclientrestgo.NewClientForProduct(config.ServerURL, config.APIKey, expected)
}

// RegisterOrchestrationHooks 向 models 注册供下层包（models/transfer/syncstrm）调用的最小媒体库运行时回调。
// init() 默认完成幂等注册以保证独立测试开箱可用。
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
