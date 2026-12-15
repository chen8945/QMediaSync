package dashboard

import "errors"

// 首页只读聚合总览支持按子域按需查询的合法 section 名称常量。
const (
	SectionAccounts         = "accounts"
	SectionSync             = "sync"
	SectionQueues           = "queues"
	SectionScrape           = "scrape"
	SectionMediaLibrary     = "media_library"
	SectionBackup           = "backup"
	SectionRecentActivities = "recent_activities"
	SectionUpcomingTasks    = "upcoming_tasks"
	SectionOnboarding       = "onboarding"
)

// ErrInvalidDashboardSection 表示 sections 查询参数包含不支持或空的子域名称。
var ErrInvalidDashboardSection = errors.New("无效的首页聚合子域")

// Summary 描述首页只读聚合总览接口的完整响应结构。
type Summary struct {
	Accounts         AccountsSummary         `json:"accounts"`
	Sync             SyncSummary             `json:"sync"`
	Queues           QueuesSummary           `json:"queues"`
	Scrape           ScrapeSummary           `json:"scrape"`
	MediaLibrary     MediaLibrarySummary     `json:"media_library"`
	Backup           BackupSummary           `json:"backup"`
	RecentActivities RecentActivitiesSummary `json:"recent_activities"`
	UpcomingTasks    UpcomingTasksSummary    `json:"upcoming_tasks"`
	Onboarding       OnboardingSummary       `json:"onboarding"`
}

// AccountsSummary 描述云盘账号总量、未授权数与按来源类型分布。
type AccountsSummary struct {
	Available    bool             `json:"available"`
	Total        int64            `json:"total"`
	Unauthorized int64            `json:"unauthorized"`
	BySourceType map[string]int64 `json:"by_source_type"`
}

// SyncSummary 描述同步目录配置、运行态队列与近 24 小时失败统计。
type SyncSummary struct {
	Available   bool  `json:"available"`
	Total       int64 `json:"total"`
	Running     int64 `json:"running"`
	Waiting     int64 `json:"waiting"`
	CronEnabled int64 `json:"cron_enabled"`
	Failed24h   int64 `json:"failed_24h"`
}

// QueuesSummary 描述上传与下载队列的活跃及失败任务计数。
type QueuesSummary struct {
	Available      bool  `json:"available"`
	UploadActive   int64 `json:"upload_active"`
	UploadFailed   int64 `json:"upload_failed"`
	DownloadActive int64 `json:"download_active"`
	DownloadFailed int64 `json:"download_failed"`
}

// ScrapeSummary 描述刮削目录总量、运行中任务与失败记录统计。
type ScrapeSummary struct {
	Available   bool  `json:"available"`
	Total       int64 `json:"total"`
	Running     int64 `json:"running"`
	Failed24h   int64 `json:"failed_24h"`
	FailedTotal int64 `json:"failed_total"`
}

// MediaLibrarySummary 描述 Emby 与 Jellyfin 的配置状态、定时同步开关及最近同步结果（时间戳为 UTC Unix 毫秒）。
type MediaLibrarySummary struct {
	Available           bool   `json:"available"`
	EmbyConfigured      bool   `json:"emby_configured"`
	EmbySyncEnabled     bool   `json:"emby_sync_enabled"`
	EmbyLastSyncAt      int64  `json:"emby_last_sync_at"`
	EmbyLastStatus      string `json:"emby_last_status"`
	JellyfinConfigured  bool   `json:"jellyfin_configured"`
	JellyfinSyncEnabled bool   `json:"jellyfin_sync_enabled"`
	JellyfinLastSyncAt  int64  `json:"jellyfin_last_sync_at"`
	JellyfinLastStatus  string `json:"jellyfin_last_status"`
}

// BackupSummary 描述自动备份计划、最近成功时间（UTC Unix 毫秒）与超期状态。
type BackupSummary struct {
	Available            bool   `json:"available"`
	CronEnabled          bool   `json:"cron_enabled"`
	CronExpression       string `json:"cron_expression"`
	LastSuccessAt        int64  `json:"last_success_at"`
	OverdueDaysThreshold int    `json:"overdue_days_threshold"`
	IsOverdue            bool   `json:"is_overdue"`
}

// RecentActivitiesSummary 描述最近完成的跨模块任务活动列表。
type RecentActivitiesSummary struct {
	Available bool                 `json:"available"`
	Items     []RecentActivityItem `json:"items"`
}

// RecentActivityItem 描述单条最近任务活动（仅暴露脱敏标题与前端路由，不含凭据或宿主机路径）。
type RecentActivityItem struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	Status     string `json:"status"`
	FinishedAt int64  `json:"finished_at"`
	RoutePath  string `json:"route_path"`
}

// UpcomingTasksSummary 描述当前已启用定时任务的下一次运行时间列表（按时间升序）。
type UpcomingTasksSummary struct {
	Available bool               `json:"available"`
	Items     []UpcomingTaskItem `json:"items"`
}

// UpcomingTaskItem 描述单条即将运行的定时任务（仅暴露脱敏名称与前端路由，不含凭据或宿主机路径）。
type UpcomingTaskItem struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"`
	Title          string `json:"title"`
	CronExpression string `json:"cron_expression"`
	NextRunAt      int64  `json:"next_run_at"`
	RoutePath      string `json:"route_path"`
}

// OnboardingSummary 描述新实例核心上手步骤的完成状态。
type OnboardingSummary struct {
	Available             bool `json:"available"`
	HasAccount            bool `json:"has_account"`
	HasSyncPath           bool `json:"has_sync_path"`
	HasStrmOrMediaLibrary bool `json:"has_strm_or_media_library"`
	HasCompletedSync      bool `json:"has_completed_sync"`
	AllDone               bool `json:"all_done"`
}
