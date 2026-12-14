package requests

import (
	"fmt"
	"strings"

	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

const (
	// MaxStrmWebhookBatchSize 是批量 STRM Webhook 单次允许提交的最大文件数硬上限。
	MaxStrmWebhookBatchSize = 200
	// MaxIdempotencyKeyLength 是 HTTP Idempotency-Key 请求头的长度上限。
	MaxIdempotencyKeyLength = 256
)

// ValidateIdempotencyKey 校验可选的 HTTP Idempotency-Key 请求头。
func ValidateIdempotencyKey(raw string) (string, error) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", nil
	}
	if len(key) > MaxIdempotencyKeyLength {
		return "", validation.New("Idempotency-Key", fmt.Sprintf("长度不能超过 %d 个字符", MaxIdempotencyKeyLength))
	}
	if strings.ContainsAny(key, "\r\n\x00") {
		return "", validation.New("Idempotency-Key", "包含非法控制字符")
	}
	return key, nil
}

// StrmWebhookFileItemRequest 描述批量 STRM Webhook 请求中的单条文件项。
// RemotePath、Path 和 FileName 严格保留 115 原始首尾空格，不做 TrimSpace。
type StrmWebhookFileItemRequest struct {
	Action              string `json:"action"`
	RemotePath          string `json:"remote_path"`
	Path                string `json:"path"`
	FileName            string `json:"file_name"`
	FileID              string `json:"file_id"`
	PickCode            string `json:"pick_code"`
	ParentID            string `json:"parent_id"`
	FileSize            int64  `json:"file_size"`
	Sha1                string `json:"sha1"`
	Mtime               int64  `json:"mtime"` // 文件修改时间（Unix 毫秒）
	LocalPath           string `json:"local_path"`
	DownloadMeta        *bool  `json:"download_meta"`
	RefreshMediaServers *bool  `json:"refresh_media_servers"`
}

// StrmWebhookFileRequest 是单文件 STRM Webhook 请求体（POST /api/strm/webhook/files）。
// RemotePath、Path 和 FileName 严格保留 115 原始首尾空格，不做 TrimSpace。
type StrmWebhookFileRequest struct {
	SyncPathID            uint              `json:"sync_path_id"`
	DirectoryUploadRuleID *uint             `json:"directory_upload_rule_id"`
	SourceType            models.SourceType `json:"source_type"`
	AccountID             uint              `json:"account_id"`
	Action                string            `json:"action"`
	RemotePath            string            `json:"remote_path"`
	Path                  string            `json:"path"`
	FileName              string            `json:"file_name"`
	FileID                string            `json:"file_id"`
	PickCode              string            `json:"pick_code"`
	ParentID              string            `json:"parent_id"`
	FileSize              int64             `json:"file_size"`
	Sha1                  string            `json:"sha1"`
	Mtime                 int64             `json:"mtime"` // 文件修改时间（Unix 毫秒）
	LocalPath             string            `json:"local_path"`
	DownloadMeta          bool              `json:"download_meta"`
	RefreshMediaServers   bool              `json:"refresh_media_servers"`
}

// Validate 校验单文件 STRM Webhook 请求体。
func (r *StrmWebhookFileRequest) Validate() error {
	if strings.TrimSpace(r.LocalPath) != "" {
		return validation.New("local_path", "不允许通过 local_path 指定本地写入路径")
	}
	if err := validation.OptionalID("sync_path_id", r.SyncPathID); err != nil {
		return err
	}
	if err := validation.OptionalID("account_id", r.AccountID); err != nil {
		return err
	}
	if err := validateOptionalWebhookSourceType(r.SourceType); err != nil {
		return err
	}
	if err := validateOptionalWebhookFileAction("action", r.Action); err != nil {
		return err
	}
	if r.DirectoryUploadRuleID != nil {
		if *r.DirectoryUploadRuleID == 0 {
			return validation.New("directory_upload_rule_id", "必须是正整数")
		}
		if err := validation.PositiveID("directory_upload_rule_id", *r.DirectoryUploadRuleID); err != nil {
			return err
		}
	}
	if r.FileSize < 0 {
		return validation.New("file_size", "不能为负数")
	}
	if r.Mtime < 0 {
		return validation.New("mtime", "不能为负数")
	}
	if r.RemotePath == "" && (r.Path == "" || r.FileName == "") && strings.TrimSpace(r.FileID) == "" {
		if strings.TrimSpace(r.PickCode) != "" {
			return validation.New("remote_path", "仅提供 pick_code 无法定位文件，请提供 remote_path、path + file_name 或 file_id")
		}
		return validation.New("remote_path", "remote_path、path + file_name 或 file_id 至少需要提供一组")
	}
	return nil
}

// StrmWebhookFileBatchRequest 是批量文件 STRM Webhook 请求体（POST /api/strm/webhook/files/batch）。
type StrmWebhookFileBatchRequest struct {
	SyncPathID          uint                         `json:"sync_path_id"`
	SourceType          models.SourceType            `json:"source_type"`
	AccountID           uint                         `json:"account_id"`
	Action              string                       `json:"action"`
	DownloadMeta        bool                         `json:"download_meta"`
	RefreshMediaServers bool                         `json:"refresh_media_servers"`
	LocalPath           string                       `json:"local_path"`
	Items               []StrmWebhookFileItemRequest `json:"items"`
}

// Validate 校验批量文件 STRM Webhook 请求顶层约束；逐项路径与定位校验交由领域服务返回细粒度 results。
func (r *StrmWebhookFileBatchRequest) Validate() error {
	if strings.TrimSpace(r.LocalPath) != "" {
		return validation.New("local_path", "不允许通过 local_path 指定本地写入路径")
	}
	if err := validation.OptionalID("sync_path_id", r.SyncPathID); err != nil {
		return err
	}
	if err := validation.OptionalID("account_id", r.AccountID); err != nil {
		return err
	}
	if err := validateOptionalWebhookSourceType(r.SourceType); err != nil {
		return err
	}
	if err := validateOptionalWebhookFileAction("action", r.Action); err != nil {
		return err
	}
	if len(r.Items) == 0 {
		return validation.New("items", "items 不能为空")
	}
	if len(r.Items) > MaxStrmWebhookBatchSize {
		return validation.New("items", fmt.Sprintf("批量请求单次最多支持 %d 个文件", MaxStrmWebhookBatchSize))
	}
	for i, item := range r.Items {
		if strings.TrimSpace(item.LocalPath) != "" {
			return validation.New(fmt.Sprintf("items[%d].local_path", i), "不允许通过 local_path 指定本地写入路径")
		}
		if item.DownloadMeta != nil || item.RefreshMediaServers != nil {
			return validation.New(fmt.Sprintf("items[%d]", i), "items[] 不允许设置 download_meta 或 refresh_media_servers，请使用请求顶层字段统一控制")
		}
	}
	return nil
}

// StrmWebhookDirectoryRequest 是目录触发 STRM Webhook 请求体（POST /api/strm/webhook/directories）。
// DirectoryPath 与 RemotePath 严格保留 115 原始首尾空格，不做 TrimSpace。
type StrmWebhookDirectoryRequest struct {
	SyncPathID          uint              `json:"sync_path_id"`
	SourceType          models.SourceType `json:"source_type"`
	AccountID           uint              `json:"account_id"`
	DirectoryID         string            `json:"directory_id"`
	DirectoryPath       string            `json:"directory_path"`
	RemotePath          string            `json:"remote_path"`
	DownloadMeta        bool              `json:"download_meta"`
	RefreshMediaServers bool              `json:"refresh_media_servers"`
	LocalPath           string            `json:"local_path"`
}

// Validate 校验目录触发 STRM Webhook 请求体。
func (r *StrmWebhookDirectoryRequest) Validate() error {
	if strings.TrimSpace(r.LocalPath) != "" {
		return validation.New("local_path", "不允许通过 local_path 指定本地写入路径")
	}
	if err := validation.OptionalID("sync_path_id", r.SyncPathID); err != nil {
		return err
	}
	if err := validation.OptionalID("account_id", r.AccountID); err != nil {
		return err
	}
	if err := validateOptionalWebhookSourceType(r.SourceType); err != nil {
		return err
	}
	if strings.TrimSpace(r.DirectoryID) == "" && r.DirectoryPath == "" && r.RemotePath == "" {
		return validation.New("directory_path", "directory_path、remote_path 或 directory_id 至少需要提供一个")
	}
	return nil
}

// StrmTaskDetailRequest 描述 GET /api/strm/tasks/:id 的查询参数。
type StrmTaskDetailRequest struct {
	IncludeChildren bool   `form:"include_children"`
	RequestID       string `form:"request_id"`
}

// Validate 校验 STRM 任务详情查询参数。
func (r *StrmTaskDetailRequest) Validate() error {
	r.RequestID = strings.TrimSpace(r.RequestID)
	if len(r.RequestID) > 128 {
		return validation.New("request_id", "长度不能超过 128 个字符")
	}
	return nil
}

func validateOptionalWebhookSourceType(sourceType models.SourceType) error {
	if sourceType == "" {
		return nil
	}
	switch sourceType {
	case models.SourceType115, models.SourceTypeBaiduPan, models.SourceTypeOpenList, models.SourceTypeLocal:
		return nil
	default:
		return validation.New("source_type", "source_type 仅支持 115、baidupan、openlist 或 local")
	}
}

func validateOptionalWebhookFileAction(field, raw string) error {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "upsert", "delete":
		return nil
	default:
		return validation.New(field, "action 仅支持 upsert 或 delete")
	}
}
