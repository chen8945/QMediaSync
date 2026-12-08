package models

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	EmbyWebhookPending    = "pending"
	EmbyWebhookRunning    = "running"
	EmbyWebhookRetry      = "retry"
	EmbyWebhookUnresolved = "unresolved"
	EmbyWebhookDone       = "done"
)

// EmbyWebhookMaxStoredBytes 低于备份 JSON Lines 的 16 MiB 单行限制，覆盖 JSON 转义开销。
const EmbyWebhookMaxStoredBytes = 8 << 20

// EmbyWebhookCandidate 仅保存脱敏候选，不能替代独立历史身份。
type EmbyWebhookCandidate struct {
	Path     string `json:"path"`
	PickCode string `json:"pick_code"`
}

// EmbyWebhookEnvelope 是受支持通知的有限字段；不保存原始正文或用户凭据。
type EmbyWebhookEnvelope struct {
	MediaServerType   MediaServerType        `json:"-"`
	Event             string                 `json:"event"`
	ServerID          string                 `json:"server_id"`
	ItemServerID      string                 `json:"item_server_id,omitempty"`
	ItemID            string                 `json:"item_id"`
	ItemType          string                 `json:"item_type"`
	ItemName          string                 `json:"item_name,omitempty"`
	SeriesName        string                 `json:"series_name,omitempty"`
	SeasonName        string                 `json:"season_name,omitempty"`
	ItemPath          string                 `json:"item_path,omitempty"`
	ParentID          string                 `json:"parent_id,omitempty"`
	SeriesID          string                 `json:"series_id,omitempty"`
	SeasonID          string                 `json:"season_id,omitempty"`
	ExtraType         string                 `json:"extra_type,omitempty"`
	IndexNumber       *int                   `json:"index_number,omitempty"`
	ParentIndexNumber *int                   `json:"parent_index_number,omitempty"`
	IsFolder          bool                   `json:"is_folder,omitempty"`
	Date              string                 `json:"date,omitempty"`
	Source            string                 `json:"source"`
	DeepItemPath      string                 `json:"deep_item_path,omitempty"`
	DeepMountPaths    string                 `json:"deep_mount_paths,omitempty"`
	Candidates        []EmbyWebhookCandidate `json:"candidates,omitempty"`
	Issues            []string               `json:"issues,omitempty"`
	Blocked           bool                   `json:"blocked,omitempty"`
}

// EmbyWebhookRecord 每次接收独立保存，接收时授权、删除输入及计划不可提升或替换。
type EmbyWebhookRecord struct {
	MediaServerType MediaServerType `json:"media_server_type" gorm:"not null;default:emby;index:idx_emby_webhook_service_queue,priority:1"`
	BaseModel
	Event            string `json:"event"`
	ServerID         string `json:"server_id" gorm:"index:idx_emby_webhook_server,priority:1"`
	ServerConfigKey  string `json:"server_config_key" gorm:"index:idx_emby_webhook_server,priority:2"`
	ItemID           string `json:"item_id"`
	ItemType         string `json:"item_type"`
	Authorized       bool   `json:"authorized"`
	PayloadJSON      string `json:"payload_json" gorm:"type:text"`
	InputJSON        string `json:"input_json" gorm:"type:text"`
	PlanJSON         string `json:"plan_json" gorm:"type:text"`
	ObservationJSON  string `json:"observation_json" gorm:"type:text"`
	Status           string `json:"status" gorm:"index:idx_emby_webhook_queue,priority:1"`
	ClaimToken       string `json:"claim_token"`
	Reason           string `json:"reason" gorm:"type:text"`
	Attempts         int    `json:"attempts"`
	NextAttemptAt    int64  `json:"next_attempt_at" gorm:"index:idx_emby_webhook_queue,priority:2"`
	DeletionRevision int64  `json:"deletion_revision"`
	ObservedAt       int64  `json:"observed_at"`
}

func (*EmbyWebhookRecord) TableName() string {
	return "media_server_webhook_records"
}

// EmbyWebhookTarget 先于任何远端执行写入；相同物理代际可复用已确认成功。
type EmbyWebhookTarget struct {
	BaseModel
	RecordID        uint                `json:"record_id" gorm:"column:webhook_record_id;uniqueIndex:idx_emby_webhook_target,priority:1;index"`
	TargetKey       string              `json:"target_key" gorm:"uniqueIndex:idx_emby_webhook_target,priority:2;index:idx_emby_webhook_success,priority:3"`
	ServerID        string              `json:"server_id" gorm:"index:idx_emby_webhook_success,priority:1"`
	ServerConfigKey string              `json:"server_config_key" gorm:"index:idx_emby_webhook_success,priority:2"`
	TargetJSON      string              `json:"target_json" gorm:"type:text"`
	Outcome         EmbyDeletionOutcome `json:"outcome"`
	Reason          string              `json:"reason" gorm:"type:text"`
	Attempts        int                 `json:"attempts"`
}

func (*EmbyWebhookTarget) TableName() string {
	return "media_server_webhook_targets"
}

func sanitizeEmbyWebhookName(value string) string {
	value = redactEmbySnapshotError(value)
	value = strings.Map(func(char rune) rune {
		if unicode.IsControl(char) {
			return -1
		}
		return char
	}, value)
	const limit = 200
	if utf8.RuneCountInString(value) > limit {
		value = string([]rune(value)[:limit])
	}
	return strings.TrimSpace(value)
}

// DisplayLabel 返回日志用条目标签；名称缺失时为空串，仅用于诊断展示。
func (envelope EmbyWebhookEnvelope) DisplayLabel() string {
	series := sanitizeEmbyWebhookName(envelope.SeriesName)
	name := sanitizeEmbyWebhookName(envelope.ItemName)
	if envelope.ItemType == "Season" {
		season := envelope.IndexNumber
		if season == nil {
			season = envelope.ParentIndexNumber
		}
		if season != nil && *season >= 0 {
			return strings.TrimSpace(fmt.Sprintf("%s S%02d", series, *season))
		}
		if series != "" {
			return strings.TrimSpace(series + " " + name)
		}
	}
	switch {
	case series != "" && envelope.ParentIndexNumber != nil && envelope.IndexNumber != nil:
		return fmt.Sprintf("%s S%02dE%02d", series, *envelope.ParentIndexNumber, *envelope.IndexNumber)
	case series != "" && envelope.IndexNumber != nil:
		return fmt.Sprintf("%s E%02d", series, *envelope.IndexNumber)
	case series != "" && envelope.ParentIndexNumber != nil:
		return fmt.Sprintf("%s S%02d", series, *envelope.ParentIndexNumber)
	case name != "":
		return name
	default:
		return series
	}
}

// SanitizeEmbyWebhookName 清理并截断 Webhook 名称展示字段。
func SanitizeEmbyWebhookName(value string) string {
	return sanitizeEmbyWebhookName(value)
}
