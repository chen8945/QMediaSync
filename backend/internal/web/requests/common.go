package requests

import (
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

// MaxBatchIDCount 是单次批量 ID 请求允许的最大数量上限。
const MaxBatchIDCount = 10000

var versionPattern = regexp.MustCompile(`^v?\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$`)

// PaginationRequest 分页请求。
type PaginationRequest struct {
	Page     int `json:"page" form:"page"`
	PageSize int `json:"page_size" form:"page_size"`
}

// Normalize 规范化通用分页请求。
func (r *PaginationRequest) Normalize(defaultPageSize int) error {
	if r.Page == 0 {
		r.Page = 1
	}
	if r.PageSize == 0 {
		r.PageSize = defaultPageSize
	}
	if err := validation.RangeInt("page", r.Page, 1, 1<<30); err != nil {
		return err
	}
	return validation.RangeInt("page_size", r.PageSize, 1, 100)
}

// NormalizeFileList 规范化 115/网盘文件列表分页请求。
func (r *PaginationRequest) NormalizeFileList() error {
	if r.Page == 0 {
		r.Page = 1
	}
	if r.PageSize == 0 {
		r.PageSize = 1150
	}
	if err := validation.RangeInt("page", r.Page, 1, 1<<30); err != nil {
		return err
	}
	return validation.RangeInt("page_size", r.PageSize, 100, 1150)
}

// NormalizeNetFileUI 规范化网盘文件浏览器 UI 分页请求。
func (r *PaginationRequest) NormalizeNetFileUI() error {
	if r.Page == 0 {
		r.Page = 1
	}
	if r.PageSize == 0 {
		r.PageSize = 50
	}
	if err := validation.RangeInt("page", r.Page, 1, 1<<30); err != nil {
		return err
	}
	switch r.PageSize {
	case 50, 100, 200, 500:
		return nil
	default:
		return validation.New("page_size", "必须是 50、100、200 或 500")
	}
}

// PositiveIDRequest 正 ID 请求。
type PositiveIDRequest struct {
	ID uint `json:"id" form:"id"`
}

// Validate 校验正 ID 请求。
func (r PositiveIDRequest) Validate() error {
	return validation.PositiveID("id", r.ID)
}

// ParsePositiveIDRequest 解析路径中的正 ID。
func ParsePositiveIDRequest(rawID string) (PositiveIDRequest, error) {
	rawID = strings.TrimSpace(rawID)
	if rawID == "" {
		return PositiveIDRequest{}, validation.New("id", "不能为空")
	}
	id, err := parsePositiveUint("id", rawID)
	if err != nil {
		return PositiveIDRequest{}, err
	}
	return PositiveIDRequest{ID: id}, nil
}

// IDListRequest ID 列表请求。
type IDListRequest struct {
	IDs []uint `json:"ids" form:"ids"`
}

// Validate 校验 ID 列表请求。
func (r IDListRequest) Validate() error {
	if len(r.IDs) == 0 {
		return validation.New("ids", "不能为空")
	}
	if len(r.IDs) > MaxBatchIDCount {
		return validation.New("ids", fmt.Sprintf("单次最多操作 %d 项", MaxBatchIDCount))
	}
	for _, id := range r.IDs {
		if err := validation.PositiveID("ids", id); err != nil {
			return err
		}
	}
	return nil
}

// NormalizedIDs 返回去重后的 ID 列表。
func (r IDListRequest) NormalizedIDs() []uint {
	seen := make(map[uint]bool, len(r.IDs))
	result := make([]uint, 0, len(r.IDs))
	for _, id := range r.IDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		result = append(result, id)
	}
	return result
}

// IDCSVRequest 逗号分隔 ID 列表请求。
type IDCSVRequest struct {
	IDs       string `json:"ids" form:"ids"`
	parsedIDs []uint
}

// Validate 校验逗号分隔 ID 列表请求。
func (r *IDCSVRequest) Validate() error {
	rawIDs := strings.TrimSpace(r.IDs)
	if rawIDs == "" {
		return validation.New("ids", "不能为空")
	}
	parts := strings.Split(rawIDs, ",")
	if len(parts) > MaxBatchIDCount {
		return validation.New("ids", fmt.Sprintf("单次最多操作 %d 项", MaxBatchIDCount))
	}
	ids := make([]uint, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return validation.New("ids", "格式不正确")
		}
		id, err := parsePositiveUint("ids", part)
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	req := IDListRequest{IDs: ids}
	if err := req.Validate(); err != nil {
		return err
	}
	r.parsedIDs = req.NormalizedIDs()
	return nil
}

// NormalizedIDs 返回去重后的 ID 列表。
func (r IDCSVRequest) NormalizedIDs() []uint {
	return r.parsedIDs
}

// DirectoryCronRequest 在后台排队时保留用户选择的开关值；旧调用方仍可仅提交 ID。
type DirectoryCronRequest struct {
	PositiveIDRequest
	Enabled *bool `json:"enabled"`
}

// UpdateVersionRequest 更新版本请求。
type UpdateVersionRequest struct {
	Version string `json:"version"`
	Channel string `json:"channel"`
}

// Validate 校验更新版本请求。
func (r *UpdateVersionRequest) Validate() error {
	r.Version = strings.TrimSpace(r.Version)
	if r.Version == "" {
		return validation.New("version", "不能为空")
	}
	if !versionPattern.MatchString(r.Version) {
		return validation.New("version", "版本号格式不正确")
	}
	r.Channel = strings.TrimSpace(r.Channel)
	if r.Channel == "" {
		r.Channel = "github"
	}
	return validation.OneOfString("channel", r.Channel, []string{"github"})
}

func parsePositiveUint(field string, raw string) (uint, error) {
	id, err := strconv.ParseUint(raw, 10, strconv.IntSize)
	if err != nil {
		return 0, validation.New(field, "格式不正确")
	}
	if id > math.MaxInt64 {
		return 0, validation.New(field, "超出允许范围")
	}
	value := uint(id)
	if err := validation.PositiveID(field, value); err != nil {
		return 0, err
	}
	return value, nil
}

func validateIDItems(field string, ids []uint) error {
	if len(ids) > MaxBatchIDCount {
		return validation.New(field, fmt.Sprintf("单次最多操作 %d 项", MaxBatchIDCount))
	}
	for _, id := range ids {
		if err := validation.PositiveID(field, id); err != nil {
			return err
		}
	}
	return nil
}

func validateSourceType(sourceType models.SourceType) error {
	return validation.OneOfString("source_type", string(sourceType), []string{
		string(models.SourceTypeLocal),
		string(models.SourceType115),
		string(models.SourceTypeOpenList),
		string(models.SourceTypeBaiduPan),
	})
}

func validateRelativePath(field string, path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return validation.New(field, "不能为空")
	}
	if filepath.IsAbs(path) {
		return validation.New(field, "不能是绝对路径")
	}
	cleaned := filepath.Clean(path)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return validation.New(field, "不能包含路径穿越")
	}
	return nil
}
