package notification

import "time"

// NotificationChannel 通知渠道基础配置
type NotificationChannel struct {
	ID          uint   `json:"id" gorm:"primaryKey"`
	ChannelType string `json:"channel_type" gorm:"index:idx_channel_type"`
	ChannelName string `json:"channel_name"`
	Description string `json:"description"`
	IsEnabled   bool   `json:"is_enabled" gorm:"default:true"`
	CreatedAt   int64  `json:"created_at" gorm:"autoCreateTime:milli"`
	UpdatedAt   int64  `json:"updated_at" gorm:"autoUpdateTime:milli"`
}

// TelegramChannelConfig Telegram 渠道配置
type TelegramChannelConfig struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"uniqueIndex:idx_telegram_channel"`
	BotToken  string `json:"bot_token"`
	ChatID    string `json:"chat_id"`
	ProxyURL  string `json:"proxy_url"`
	CreatedAt int64  `json:"created_at" gorm:"autoCreateTime:milli"`
	UpdatedAt int64  `json:"updated_at" gorm:"autoUpdateTime:milli"`
}

// MeoWChannelConfig MeoW 渠道配置
type MeoWChannelConfig struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"uniqueIndex:idx_meow_channel"`
	Nickname  string `json:"nickname"`
	Endpoint  string `json:"endpoint" gorm:"default:http://api.chuckfang.com"`
	CreatedAt int64  `json:"created_at" gorm:"autoCreateTime:milli"`
	UpdatedAt int64  `json:"updated_at" gorm:"autoUpdateTime:milli"`
}

// BarkChannelConfig Bark 渠道配置
type BarkChannelConfig struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"uniqueIndex:idx_bark_channel"`
	DeviceKey string `json:"device_key"`
	ServerURL string `json:"server_url" gorm:"default:https://api.day.app"`
	Sound     string `json:"sound" gorm:"default:alert"`
	Icon      string `json:"icon"`
	CreatedAt int64  `json:"created_at" gorm:"autoCreateTime:milli"`
	UpdatedAt int64  `json:"updated_at" gorm:"autoUpdateTime:milli"`
}

// ServerChanChannelConfig Server酱渠道配置
type ServerChanChannelConfig struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"uniqueIndex:idx_serverchan_channel"`
	SCKEY     string `json:"sc_key" gorm:"column:sc_key"`
	Endpoint  string `json:"endpoint" gorm:"default:https://sc.ftqq.com"`
	CreatedAt int64  `json:"created_at" gorm:"autoCreateTime:milli"`
	UpdatedAt int64  `json:"updated_at" gorm:"autoUpdateTime:milli"`
}

// NotificationRule 通知规则
type NotificationRule struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"index;uniqueIndex:idx_notification_rules_channel_event"`
	EventType string `json:"event_type" gorm:"index;uniqueIndex:idx_notification_rules_channel_event"`
	IsEnabled bool   `json:"is_enabled" gorm:"default:true"`
	CreatedAt int64  `json:"created_at" gorm:"autoCreateTime:milli"`
	UpdatedAt int64  `json:"updated_at" gorm:"autoUpdateTime:milli"`
}

// NotificationType 通知类型枚举
type NotificationType string

const (
	SyncFinished   NotificationType = "sync_finish"
	SyncError      NotificationType = "sync_error"
	ScrapeFinished NotificationType = "scrape_finish"
	ScrapeError    NotificationType = "scrape_error"
	SystemAlert    NotificationType = "system_alert"
	MediaAdded     NotificationType = "media_added"
	MediaRemoved   NotificationType = "media_removed"
	PlaybackStart  NotificationType = "playback_start" // 播放开始
	PlaybackPause  NotificationType = "playback_pause" // 播放暂停
	PlaybackStop   NotificationType = "playback_stop"  // 播放停止
)

// AllNotificationTypes 所有通知类型，用于创建渠道时的默认规则
var AllNotificationTypes = []NotificationType{
	SyncFinished,
	SyncError,
	ScrapeFinished,
	ScrapeError,
	SystemAlert,
	MediaAdded,
	MediaRemoved,
	PlaybackStart,
	PlaybackPause,
	PlaybackStop,
}

// NotificationPriority 通知优先级
type NotificationPriority string

const (
	HighPriority   NotificationPriority = "high"
	NormalPriority NotificationPriority = "normal"
	LowPriority    NotificationPriority = "low"
)

// Notification 统一通知对象
type Notification struct {
	ID        string               `json:"id"`
	Type      NotificationType     `json:"type"`
	Title     string               `json:"title"`
	Content   string               `json:"content"`
	Metadata  map[string]any       `json:"metadata"`
	Timestamp time.Time            `json:"timestamp"`
	Priority  NotificationPriority `json:"priority"`
	Image     string               `json:"image"`
	// 展示快照仅在进程内只读传递，避免改变其他渠道的正文和外部 JSON。
	ScrapeResult *ScrapeResult `json:"-"`
	BatchResult  *BatchResult  `json:"-"`
}

// ScrapeResult 保存刮削完成时已有的媒体事实。
type ScrapeResult struct {
	Name, MediaType, Category, Resolution, Episodes string
	Year                                            int
}

// BatchResult 保存命令批次的任务类型和各类独立结果计数。
type BatchResult struct {
	TaskName                                                    string
	Succeeded, Failed, Partial, Incomplete, Cancelled, Rejected int
}

// CustomWebhookChannelConfig 自定义 Webhook 渠道配置
type CustomWebhookChannelConfig struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ChannelID uint   `json:"channel_id" gorm:"uniqueIndex:idx_custom_webhook_channel"`
	Endpoint  string `json:"endpoint"`
	Method    string `json:"method"`   // GET | POST
	Template  string `json:"template"` // 模板字符串，支持 {{title}}, {{content}}, {{timestamp}}, {{image}}
	Format    string `json:"format"`   // json | form | text（POST 时必填）
	// 鉴权与扩展
	AuthType      string `json:"auth_type"`                // none|bearer|basic|header|query
	AuthToken     string `json:"auth_token"`               // bearer/header/query 使用
	AuthUser      string `json:"auth_user"`                // basic 用户名
	AuthPass      string `json:"auth_pass"`                // basic 密码
	AuthHeaderKey string `json:"auth_header_key"`          // header 模式下的头名
	AuthQueryKey  string `json:"auth_query_key"`           // query 模式下的查询参数名
	Headers       string `json:"headers" gorm:"type:text"` // 额外头部（JSON 对象字符串）
	QueryParam    string `json:"query_param"`              // GET 模式下用于承载模板的参数名，默认 q
	CreatedAt     int64  `json:"created_at" gorm:"autoCreateTime:milli"`
	UpdatedAt     int64  `json:"updated_at" gorm:"autoUpdateTime:milli"`
}
