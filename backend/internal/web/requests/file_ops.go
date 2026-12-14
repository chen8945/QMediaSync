package requests

import (
	"fmt"
	"path"
	"strings"

	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

// PathListRequest 路径列表请求。
type PathListRequest struct {
	SortBy       string            `json:"sort_by" form:"sort_by"`
	SortOrder    string            `json:"sort_order" form:"sort_order"`
	FoldersFirst *bool             `json:"folders_first" form:"folders_first"`
	Refresh      int               `json:"refresh" form:"refresh"`
	ParentID     string            `json:"parent_id" form:"parent_id"`
	ParentPath   string            `json:"parent_path" form:"parent_path"`
	SourceType   models.SourceType `json:"source_type" form:"source_type"`
	AccountID    uint              `json:"account_id" form:"account_id"`
	PaginationRequest
}

// Validate 校验路径列表请求。
func (r *PathListRequest) Validate() error {
	if err := validateSourceType(r.SourceType); err != nil {
		return err
	}
	if r.SourceType != models.SourceTypeLocal {
		if err := validation.PositiveID("account_id", r.AccountID); err != nil {
			return err
		}
	} else if err := validation.OptionalID("account_id", r.AccountID); err != nil {
		return err
	}
	if r.Refresh != 0 && r.Refresh != 1 {
		return validation.New("refresh", "仅支持 0 或 1")
	}
	return ValidateBrowseSort(r.SourceType, "directories", r.SortBy, r.SortOrder, r.FoldersFirst)
}

// NetFileListRequest 网盘文件列表请求。
type NetFileListRequest struct {
	FoldersFirst *bool  `json:"folders_first" form:"folders_first"`
	ParentID     string `json:"parent_id" form:"path"`
	AccountID    uint   `json:"account_id" form:"account_id"`
	Refresh      bool   `json:"refresh" form:"refresh"`
	SortBy       string `json:"sort_by" form:"sort_by"`
	SortOrder    string `json:"sort_order" form:"sort_order"`
	PaginationRequest
}

// Validate 校验网盘文件列表请求。
func (r *NetFileListRequest) Validate() error {
	if err := validation.PositiveID("account_id", r.AccountID); err != nil {
		return err
	}
	if err := r.PaginationRequest.NormalizeNetFileUI(); err != nil {
		return err
	}
	if r.SortOrder == "" {
		r.SortOrder = "asc"
	}
	switch r.SortBy {
	case "", "default", "name", "time", "size", "type":
	default:
		return validation.New("sort_by", "不支持的排序字段")
	}
	switch r.SortOrder {
	case "asc", "desc":
	default:
		return validation.New("sort_order", "不支持的排序方向")
	}
	return nil
}

// CreateDirRequest 创建目录请求。
type CreateDirRequest struct {
	ParentID   string            `json:"parent_id" form:"parent_id"`
	ParentPath string            `json:"parent_path" form:"parent_path"`
	SourceType models.SourceType `json:"source_type" form:"source_type"`
	AccountID  uint              `json:"account_id" form:"account_id"`
	Name       string            `json:"name" form:"name"`
}

// Validate 校验创建目录请求。
func (r CreateDirRequest) Validate() error {
	if err := validateSourceType(r.SourceType); err != nil {
		return err
	}
	if r.SourceType != models.SourceTypeLocal {
		if err := validation.PositiveID("account_id", r.AccountID); err != nil {
			return err
		}
	} else if err := validation.OptionalID("account_id", r.AccountID); err != nil {
		return err
	}
	return validateFolderName(r.Name)
}

// DeleteDirRequest 删除远程目录请求。
type DeleteDirRequest struct {
	ParentID  string `json:"parent_id" form:"parent_id"`
	FileID    string `json:"file_id" form:"file_id"`
	AccountID uint   `json:"account_id" form:"account_id"`
}

// Validate 校验删除远程目录请求。
func (r DeleteDirRequest) Validate() error {
	if err := validation.PositiveID("account_id", r.AccountID); err != nil {
		return err
	}
	if isInvalidRemoteFileID(r.FileID) {
		return validation.New("file_id", "文件 ID 无效")
	}
	return nil
}

// maxBatchFileIDs 限制单次批量操作的文件数量，对齐文件列表单页上限。
const maxBatchFileIDs = 500

// DeleteFilesRequest 批量删除远程文件请求。
type DeleteFilesRequest struct {
	ParentID  string   `json:"parent_id" form:"parent_id"`
	FileIDs   []string `json:"file_ids"`
	AccountID uint     `json:"account_id" form:"account_id"`
}

// Validate 校验批量删除远程文件请求。
func (r DeleteFilesRequest) Validate() error {
	if err := validation.PositiveID("account_id", r.AccountID); err != nil {
		return err
	}
	return validateFileIDs(r.FileIDs)
}

// NormalizedFileIDs 按来源规范化并去重；路径型 ID 保留原始空白。
func (r DeleteFilesRequest) NormalizedFileIDs(sourceType models.SourceType) []string {
	return normalizeFileIDs(r.FileIDs, sourceType)
}

// MoveFilesRequest 批量移动远程文件请求。
type MoveFilesRequest struct {
	ParentID       string   `json:"parent_id" form:"parent_id"`
	FileIDs        []string `json:"file_ids"`
	TargetParentID string   `json:"target_parent_id" form:"target_parent_id"`
	AccountID      uint     `json:"account_id" form:"account_id"`
}

// Validate 校验批量移动远程文件请求。
func (r MoveFilesRequest) Validate() error {
	return validateFileTransferRequest(r.AccountID, r.TargetParentID, r.FileIDs)
}

// NormalizedFileIDs 按来源规范化并去重；路径型 ID 保留原始空白。
func (r MoveFilesRequest) NormalizedFileIDs(sourceType models.SourceType) []string {
	return normalizeFileIDs(r.FileIDs, sourceType)
}

// CopyFilesRequest 批量复制远程文件请求。
type CopyFilesRequest = MoveFilesRequest

// RenameFileRequest 重命名远程文件请求。
type RenameFileRequest struct {
	ParentID  string `json:"parent_id" form:"parent_id"`
	FileID    string `json:"file_id" form:"file_id"`
	NewName   string `json:"new_name" form:"new_name"`
	AccountID uint   `json:"account_id" form:"account_id"`
}

// Validate 校验重命名远程文件请求。
func (r RenameFileRequest) Validate() error {
	if err := validation.PositiveID("account_id", r.AccountID); err != nil {
		return err
	}
	if isInvalidRemoteFileID(r.FileID) {
		return validation.New("file_id", "文件 ID 无效")
	}
	return validateFileEntryName("new_name", r.NewName, "文件名不合法")
}

// FNPathRequest 飞牛路径授权回调请求。
type FNPathRequest struct {
	Path *string `json:"path" form:"path"`
}

// Validate 校验飞牛路径授权回调请求；允许显式传入空字符串以清空授权目录，但拒绝缺失 path 字段。
func (r FNPathRequest) Validate() error {
	if r.Path == nil {
		return validation.New("path", "不能为空")
	}
	return nil
}

// isInvalidRemoteFileID 判断远程文件/目录 ID 是否为空、零等价 115 根 ID（如 "0"/"00"/"+0"/"-0"）、
// 包含 "."/".." 路径遍历段或规范化后的根路径 "/"。
// 保留根目录下合法的纯空白名称（如 "/ "）以及百度网盘/OpenList 中带逗号的合法文件名。
func isInvalidRemoteFileID(fileID string) bool {
	trimmed := strings.TrimSpace(fileID)
	if trimmed == "" || isZeroEquivalentBareID(trimmed) {
		return true
	}
	normalized := strings.ReplaceAll(fileID, "\\", "/")
	if hasDotPathSegment(normalized) {
		return true
	}
	if !strings.HasPrefix(normalized, "/") {
		normalized = "/" + normalized
	}
	return path.Clean(normalized) == "/"
}

func hasDotPathSegment(raw string) bool {
	normalized := strings.ReplaceAll(raw, "\\", "/")
	for segment := range strings.SplitSeq(normalized, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

func isZeroEquivalentBareID(trimmed string) bool {
	s := trimmed
	if strings.HasPrefix(s, "+") || strings.HasPrefix(s, "-") {
		s = s[1:]
	}
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] != '0' {
			return false
		}
	}
	return true
}

// validateFileIDs 校验批量文件 ID 列表：非空、不超上限且不含无效 ID。
func validateFileIDs(fileIDs []string) error {
	if len(fileIDs) == 0 {
		return validation.New("file_ids", "不能为空")
	}
	if len(fileIDs) > maxBatchFileIDs {
		return validation.New("file_ids", fmt.Sprintf("单次最多操作 %d 项", maxBatchFileIDs))
	}
	for _, fileID := range fileIDs {
		if isInvalidRemoteFileID(fileID) {
			return validation.New("file_ids", "包含无效的文件 ID")
		}
	}
	return nil
}

// validateFileTransferRequest 校验批量移动 / 复制请求的公共字段。
func validateFileTransferRequest(accountID uint, targetParentID string, fileIDs []string) error {
	if err := validation.PositiveID("account_id", accountID); err != nil {
		return err
	}
	if strings.TrimSpace(targetParentID) == "" {
		return validation.New("target_parent_id", "不能为空")
	}
	if hasDotPathSegment(targetParentID) {
		return validation.New("target_parent_id", "目标目录路径无效")
	}
	return validateFileIDs(fileIDs)
}

// normalizeFileIDs 仅裁剪 115 数字 ID 的空白，并按原始顺序去重。
func normalizeFileIDs(fileIDs []string, sourceType models.SourceType) []string {
	seen := make(map[string]bool, len(fileIDs))
	result := make([]string, 0, len(fileIDs))
	for _, fileID := range fileIDs {
		if sourceType == models.SourceType115 {
			fileID = strings.TrimSpace(fileID)
		}
		if fileID == "" || seen[fileID] {
			continue
		}
		seen[fileID] = true
		result = append(result, fileID)
	}
	return result
}

func validateFolderName(name string) error {
	return validateFileEntryName("name", name, "文件夹名不合法")
}

// validateFileEntryName 校验文件或目录条目名称：非空、合法且不含路径分隔符。
func validateFileEntryName(field string, name string, illegalMessage string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return validation.New(field, "不能为空")
	}
	if name == "." || name == ".." {
		return validation.New(field, illegalMessage)
	}
	if strings.ContainsAny(name, `/\`) {
		return validation.New(field, "不能包含路径分隔符")
	}
	for _, r := range name {
		if r < 32 || r == 127 {
			return validation.New(field, "不能包含控制字符")
		}
	}
	return nil
}
