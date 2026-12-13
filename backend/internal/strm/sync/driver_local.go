package syncstrm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type localDriver struct {
	s *SyncStrm
}

func NewLocalDriver() *localDriver {
	return &localDriver{}
}

func (d *localDriver) SetSyncStrm(s *SyncStrm) {
	d.s = s
}

func (d *localDriver) GetNetFileFiles(ctx context.Context, parentPath, parentPathId string) ([]*SyncFileCache, error) {
	var fileItems []*SyncFileCache
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
		// 查询文件列表
		fileList, err := os.ReadDir(parentPath)
		if err != nil {
			return nil, err
		}
		if len(fileList) == 0 {
			return fileItems, nil
		}
		fileItems = make([]*SyncFileCache, 0, len(fileList))
		for _, file := range fileList {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			atomic.AddInt64(&d.s.TotalFile, 1)
			_ = d.s.PublishProgress(false)
			filePath := filepath.ToSlash(filepath.Join(parentPath, file.Name()))
			// 检查视频大小是否合规
			stat, err := os.Stat(filePath)
			if err != nil {
				// 无法确认条目类型时，父目录是缺项清理可保护的最小可信范围。
				d.s.recordScanFailure(parentPath, fmt.Errorf("获取文件 %s 信息失败：%w", filePath, err))
				continue
			}
			fileItem := SyncFileCache{
				ParentId:   parentPathId,
				FileName:   file.Name(),
				FileType:   cloudtypes.TypeFile,
				FileSize:   stat.Size(),
				MTime:      stat.ModTime().UTC().UnixMilli(),
				SourceType: models.SourceTypeLocal,
			}
			if file.IsDir() {
				fileItem.FileType = cloudtypes.TypeDir
				fileItem.IsVideo = false
				fileItem.IsMeta = false
			}
			fileItems = append(fileItems, &fileItem)
		}
	}
	return fileItems, nil
}

func (d *localDriver) CreateDirRecursively(ctx context.Context, path string) (pathId, remotePath string, err error) {
	relPath, err := filepath.Rel(d.s.TargetPath, path)
	if err != nil {
		return "", "", fmt.Errorf("计算相对路径失败：%s，错误：%v", path, err)
	}
	if relPath == ".." || strings.HasPrefix(relPath, ".."+string(filepath.Separator)) || filepath.IsAbs(relPath) {
		return "", "", fmt.Errorf("目录超出 STRM 同步范围：%s", path)
	}
	targetPath := filepath.ToSlash(filepath.Join(d.s.SourcePath, relPath))
	if err := os.MkdirAll(targetPath, 0755); err != nil {
		return "", "", fmt.Errorf("创建目录失败：%s，错误：%v", targetPath, err)
	}
	// 将新添加的目录加入同步缓存
	syncFileCache := &SyncFileCache{
		ParentId:   filepath.ToSlash(filepath.Dir(targetPath)),
		FileName:   filepath.Base(targetPath),
		FileType:   cloudtypes.TypeDir,
		IsVideo:    false,
		IsMeta:     false,
		SourceType: models.SourceTypeLocal,
	}
	if syncFileCache.GetLocalFilePath(d.s.TargetPath, d.s.SourcePath) == "" {
		return "", "", fmt.Errorf("无法计算目录的本地同步路径：%s", targetPath)
	}
	if err := d.s.memSyncCache.Insert(syncFileCache); err != nil {
		return "", "", fmt.Errorf("写入目录同步缓存失败：%s，错误：%w", targetPath, err)
	}
	return targetPath, targetPath, nil
}

func (d *localDriver) GetPathIdByPath(ctx context.Context, path string) (string, error) {
	if !helpers.PathExists(path) {
		return "", fmt.Errorf("路径 %s 不存在", path)
	}
	return path, nil
}

func (d *localDriver) MakeStrmContent(sf *SyncFileCache) string {
	return NewStrmContentBuilder(models.SourceTypeLocal, "", 0, nil).BuildString(sf)
}

// DetailByFileId 按本地路径读取文件或目录详情。
func (d *localDriver) DetailByFileId(ctx context.Context, fileId string) (*SyncFileCache, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if fileId == "" {
		return nil, fmt.Errorf("本地文件路径为空")
	}
	stat, err := os.Stat(fileId)
	if err != nil {
		return nil, fmt.Errorf("读取本地文件详情失败：%w", err)
	}
	normalized := NormalizeRemotePathForSource(models.SourceTypeLocal, fileId)
	parentDir, fileName := SplitRemotePath(models.SourceTypeLocal, normalized)
	fileItem := &SyncFileCache{
		FileId:     normalized,
		ParentId:   parentDir,
		Path:       parentDir,
		FileName:   fileName,
		FileType:   cloudtypes.TypeFile,
		FileSize:   stat.Size(),
		MTime:      stat.ModTime().UTC().UnixMilli(),
		SourceType: models.SourceTypeLocal,
	}
	if stat.IsDir() {
		fileItem.FileType = cloudtypes.TypeDir
	} else if d.s != nil {
		fileItem.IsVideo = d.s.IsValidVideoExt(fileItem.FileName)
		fileItem.IsMeta = d.s.IsValidMetaExt(fileItem.FileName)
	}
	return fileItem, nil
}

// 删除目录下的某些文件
func (d *localDriver) DeleteFile(ctx context.Context, parentId string, fileIds []string) error {
	var errs []error
	for _, fileId := range fileIds {
		if err := os.Remove(fileId); err != nil && !errors.Is(err, os.ErrNotExist) {
			if d.s != nil && d.s.Logger != nil {
				d.s.Logger.Errorf("删除文件 %s 失败，错误：%v", fileId, err)
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
