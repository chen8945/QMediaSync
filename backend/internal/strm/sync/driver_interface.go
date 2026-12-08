package syncstrm

import (
	"context"

	"qmediasync/internal/cloud/baidupan"
	v115open "qmediasync/internal/cloud/v115/openapi"
)

// StorageDriver 定义所有存储来源必须实现的最小核心驱动接口。
type StorageDriver interface {
	SetSyncStrm(s *SyncStrm)
	GetPathIdByPath(ctx context.Context, path string) (string, error)
	GetNetFileFiles(ctx context.Context, parentPath, parentPathId string) ([]*SyncFileCache, error)
	DetailByFileId(ctx context.Context, fileId string) (*SyncFileCache, error)
	CreateDirRecursively(ctx context.Context, parentDir string) (parentPathId, remotePath string, err error)
	DeleteFile(ctx context.Context, parentId string, fileIds []string) error
	MakeStrmContent(sf *SyncFileCache) string
}

// Flat115Scanner 是 115 网盘专属的扁平文件枚举与目录预取可选能力接口。
type Flat115Scanner interface {
	GetTotalFileCount(ctx context.Context) (int64, string, error)
	GetDirsByPathId(ctx context.Context, pathId string) ([]pathQueueItem, error)
	GetFilesByPathId(ctx context.Context, rootPathId string, offset, limit int) ([]v115open.File, error)
}

// IncrementalScanner 是支持按修改时间游标增量枚举的可选能力接口（如百度网盘）。
type IncrementalScanner interface {
	GetFilesByPathMtime(ctx context.Context, rootPathId string, offset, limit int, mtime int64) (*baidupan.FileListAllResponse, error)
}

// PathDetailResolver 是支持按远端路径直接反查完整详情的可选能力接口（如 115 网盘）。
type PathDetailResolver interface {
	DetailByPath(ctx context.Context, path string) (*SyncFileCache, error)
}

// DirByPathLister 是支持同时核对父目录路径的直接子目录列举可选能力接口（如 115 网盘）。
type DirByPathLister interface {
	GetDirsByPath(ctx context.Context, parentPath, pathId string) ([]pathQueueItem, error)
}

var (
	_ StorageDriver      = (*open115Driver)(nil)
	_ Flat115Scanner     = (*open115Driver)(nil)
	_ PathDetailResolver = (*open115Driver)(nil)
	_ DirByPathLister    = (*open115Driver)(nil)

	_ StorageDriver      = (*BaiduPanDriver)(nil)
	_ IncrementalScanner = (*BaiduPanDriver)(nil)

	_ StorageDriver = (*openListDriver)(nil)
	_ StorageDriver = (*localDriver)(nil)
)
