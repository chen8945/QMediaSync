package browser

import (
	"errors"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/models"
)

var (
	// ErrUnsupportedSourceType 表示创建目录时传入了不受支持的同步源类型。
	ErrUnsupportedSourceType = errors.New("未知的同步源类型")
	// ErrUnsupportedFileSystem 表示文件操作针对的账号来源不受支持。
	ErrUnsupportedFileSystem = errors.New("不支持的文件系统")
)

// CreatedDirPathError 表示目录已创建成功，但解析新建目录的 115 路径组件失败。
type CreatedDirPathError struct {
	Err error
}

func (e *CreatedDirPathError) Error() string {
	if e == nil || e.Err == nil {
		return "读取新目录路径失败"
	}
	return e.Err.Error()
}

func (e *CreatedDirPathError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// DirEntry 表示单个可浏览目录条目。
type DirEntry struct {
	RootPathParts     []cloudtypes.PathSegment `json:"root_path_parts,omitempty"`
	LocalRelativePath string                   `json:"local_relative_path,omitempty"`
	Id                string                   `json:"id"`
	Name              string                   `json:"name"`
	Path              string                   `json:"path"`
	ModifiedTime      *int64                   `json:"modified_time,omitempty"`
}

// FileItem 表示网盘目录和文件列表中的单个条目。
type FileItem struct {
	Id          string `json:"id"`
	IsDirectory bool   `json:"is_directory"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	ModifiedAt  int64  `json:"modified_time"`
}

// CacheStatus 表示本次网盘浏览分页结果的缓存命中状态。
type CacheStatus string

const (
	CacheHit        CacheStatus = "hit"
	CacheMiss       CacheStatus = "miss"
	CachePartialHit CacheStatus = "partial_hit"
	CacheRefresh    CacheStatus = "refresh"
)

// CacheMeta 描述本次分页响应对应的批次缓存元信息。
type CacheMeta struct {
	Status     CacheStatus `json:"status"`
	BatchStart int         `json:"batch_start"`
	BatchSize  int         `json:"batch_size"`
	CachedAt   int64       `json:"cached_at"`
	ExpiresAt  int64       `json:"expires_at"`
}

// FileListResult 表示分页浏览网盘目录与文件的完整结果。
type FileListResult struct {
	List       []*FileItem `json:"list"`
	Total      int64       `json:"total"`
	TotalExact bool        `json:"total_exact"`
	HasMore    bool        `json:"has_more"`
	Page       int         `json:"page"`
	PageSize   int         `json:"page_size"`
	SortBy     string      `json:"sort_by"`
	SortOrder  string      `json:"sort_order"`
	Cache      CacheMeta   `json:"cache"`
}

// DirListQuery 描述目录列表浏览查询参数。
type DirListQuery struct {
	SourceType   models.SourceType
	Account      *models.Account
	ParentID     string
	Refresh      bool
	SortBy       string
	SortOrder    string
	FoldersFirst *bool
}

// FileListQuery 描述分页浏览网盘文件的查询参数。
type FileListQuery struct {
	FoldersFirst *bool
	Account      *models.Account
	ParentID     string
	Page         int
	PageSize     int
	Refresh      bool
	SortBy       string
	SortOrder    string
}

// CreateDirInput 描述在本地或网盘中创建目录的输入参数。
type CreateDirInput struct {
	SourceType models.SourceType
	Account    *models.Account
	ParentID   string
	ParentPath string
	Name       string
}

// DeleteDirInput 描述删除单个网盘目录或文件的输入参数。
type DeleteDirInput struct {
	Account  *models.Account
	ParentID string
	FileID   string
}

// BatchDeleteInput 描述批量删除网盘文件或目录的输入参数。
type BatchDeleteInput struct {
	Account  *models.Account
	ParentID string
	FileIDs  []string
}

// BatchTransferInput 描述批量移动或复制网盘文件或目录的输入参数。
type BatchTransferInput struct {
	Account        *models.Account
	ParentID       string
	TargetParentID string
	FileIDs        []string
}

// TransferResult 描述批量移动或复制操作返回的任务结果。
type TransferResult struct {
	TaskIDs []string
}

// RenameInput 描述重命名单个网盘文件或目录的输入参数。
type RenameInput struct {
	Account  *models.Account
	ParentID string
	FileID   string
	NewName  string
}
