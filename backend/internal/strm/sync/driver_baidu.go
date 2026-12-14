package syncstrm

import (
	"context"
	"fmt"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"qmediasync/internal/cloud/baidupan"
	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/models"
)

type BaiduPanDriver struct {
	s      *SyncStrm
	client *baidupan.Client
}

func NewBaiduPanDriver(client *baidupan.Client) *BaiduPanDriver {
	return &BaiduPanDriver{
		client: client,
	}
}

func (d *BaiduPanDriver) SetSyncStrm(s *SyncStrm) {
	d.s = s
}

func (d *BaiduPanDriver) GetNetFileFiles(ctx context.Context, parentPath, parentPathId string) ([]*SyncFileCache, error) {
	page := 1
	pageSize := 50 // 每次取 50 条
	var fileItems []*SyncFileCache = make([]*SyncFileCache, 0)
	var previousPage []*baidupan.FileInfo
mainloop:
	for {
		select {
		case <-ctx.Done():
			d.s.Logger.Infof("获取百度网盘文件列表的上下文已取消，path=%s，page=%d，pageSize=%d", parentPath, page, pageSize)
			return nil, ctx.Err()
		default:
			resp, err := d.client.GetFileList(ctx, parentPath, 0, 1, int32((page-1)*pageSize), int32(pageSize))
			if err != nil {
				d.s.Logger.Errorf("获取百度网盘文件列表失败：%v", err)
				return nil, err
			}
			if len(resp) == 0 {
				// 取完了
				break mainloop
			}
			// ponytail: 只保留上一完整页；非连续重复需扩展扫描完整性校验。
			if len(resp) == pageSize && slices.EqualFunc(resp, previousPage, func(file, previous *baidupan.FileInfo) bool {
				return file != nil && previous != nil && file.FsId == previous.FsId && file.Path == previous.Path
			}) {
				return nil, fmt.Errorf("百度网盘目录 %s 的第 %d 页重复，文件列表不完整", parentPath, page)
			}
			for _, file := range resp {
				if file == nil || file.Path == "" {
					return nil, fmt.Errorf("百度网盘目录 %s 的第 %d 页包含无路径条目", parentPath, page)
				}
				atomic.AddInt64(&d.s.TotalFile, 1)
				_ = d.s.PublishProgress(false)
				fileSize, err := baidupan.SafeFileSize(file.Size)
				if err != nil {
					return nil, err
				}
				mtime, err := baidupan.SafeUnixSecondsToMilli(file.ServerMtime)
				if err != nil {
					return nil, err
				}
				fileItem := SyncFileCache{
					ParentId:   parentPathId,
					FileId:     file.Path,
					PickCode:   fmt.Sprintf("%d", file.FsId),
					Path:       filepath.ToSlash(filepath.Dir(file.Path)),
					FileName:   filepath.Base(file.Path),
					FileType:   cloudtypes.TypeFile,
					FileSize:   fileSize,
					Sha1:       file.Md5,
					MTime:      mtime,
					SourceType: models.SourceTypeBaiduPan,
				}
				if file.IsDir == 1 {
					fileItem.FileType = cloudtypes.TypeDir
					fileItem.IsVideo = false
					fileItem.IsMeta = false
				}
				fileItems = append(fileItems, &fileItem)
			}
			if len(resp) < pageSize {
				break mainloop
			}
			previousPage = resp
		}
		page += 1
	}
	return fileItems, nil
}

// 检查每一部分是否存在，不存在就创建
func (d *BaiduPanDriver) CreateDirRecursively(ctx context.Context, path string) (pathId, remotePath string, err error) {
	if d.s == nil || d.s.TargetPath == "" {
		return "", "", fmt.Errorf("百度网盘目标根路径为空，无法创建目录：%s", path)
	}
	relPath, err := filepath.Rel(d.s.TargetPath, path)
	if err != nil {
		return "", "", fmt.Errorf("计算相对路径失败：%s，%w", path, err)
	}
	if relPath == "." || relPath == ".." || strings.HasPrefix(relPath, ".."+string(filepath.Separator)) || filepath.IsAbs(relPath) {
		return "", "", fmt.Errorf("目录路径超出本地目标根目录：%s", path)
	}
	relPath = filepath.ToSlash(relPath)
	if relPath == "." || relPath == ".." || strings.HasPrefix(relPath, "../") {
		return "", "", fmt.Errorf("目录路径超出本地目标根目录：%s", path)
	}
	if !strings.HasPrefix(relPath, "/") {
		relPath = "/" + relPath
	}
	err = d.client.Mkdir(ctx, relPath)
	if err != nil {
		return "", "", fmt.Errorf("创建目录 %s 失败：%w", relPath, err)
	}
	if d.s.memSyncCache != nil {
		parentDir := pathpkg.Dir(relPath)
		syncFileCache := &SyncFileCache{
			FileId:     relPath,
			ParentId:   parentDir,
			Path:       parentDir,
			FileName:   pathpkg.Base(relPath),
			FileType:   cloudtypes.TypeDir,
			IsVideo:    false,
			IsMeta:     false,
			SourceType: models.SourceTypeBaiduPan,
		}
		syncFileCache.GetLocalFilePath(d.s.TargetPath, d.s.SourcePath)
		_ = d.s.memSyncCache.Insert(syncFileCache)
	}
	if d.s.Logger != nil {
		d.s.Logger.Debugf("创建网盘目录：%s", relPath)
	}
	return relPath, relPath, nil
}

func (d *BaiduPanDriver) GetPathIdByPath(ctx context.Context, path string) (string, error) {
	_, err := d.client.GetFileList(ctx, path, 0, 1, 0, 1)
	if err != nil {
		return "", fmt.Errorf("路径 %s 不存在：%v", path, err)
	}
	return path, nil
}

func (d *BaiduPanDriver) MakeStrmContent(sf *SyncFileCache) string {
	return NewStrmContentBuilder(models.SourceTypeBaiduPan, d.s.Config.StrmBaseUrl, d.s.Config.StrmUrlNeedPath, d.s.Account).BuildString(sf)
}

// 所有文件详情，含路径。百度 FileExists 按完整路径列举父目录并匹配文件名。
func (d *BaiduPanDriver) DetailByFileId(ctx context.Context, pathLocator string) (*SyncFileCache, error) {
	resp, err := d.client.FileExists(ctx, pathLocator)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("远端文件不存在：%s", pathLocator)
	}
	filePath := filepath.ToSlash(resp.Path)
	if filePath == "" {
		filePath = filepath.ToSlash(pathLocator)
	}
	parentId := filepath.ToSlash(filepath.Dir(filePath))
	fileSize, err := baidupan.SafeFileSize(resp.Size)
	if err != nil {
		return nil, err
	}
	mtime, err := baidupan.SafeUnixSecondsToMilli(resp.ServerMtime)
	if err != nil {
		return nil, err
	}
	// 生成 SyncFileCache
	fileItem := &SyncFileCache{
		FileId:     filePath,
		FileName:   resp.ServerFilename,
		FileType:   cloudtypes.TypeFile,
		SourceType: models.SourceTypeBaiduPan,
		Path:       parentId,
		ParentId:   parentId,
		MTime:      mtime,
		FileSize:   fileSize,
		IsVideo:    false,
		IsMeta:     false,
		Paths:      []cloudtypes.PathSegment{},
	}
	if resp.IsDir == 1 {
		fileItem.FileType = cloudtypes.TypeDir
		fileItem.IsVideo = false
		fileItem.IsMeta = false
	} else {
		fileItem.PickCode = fmt.Sprintf("%d", resp.FsId)
		fileItem.Sha1 = resp.Md5
		fileItem.IsVideo = d.s.IsValidVideoExt(fileItem.FileName)
		fileItem.IsMeta = d.s.IsValidMetaExt(fileItem.FileName)
	}
	return fileItem, nil
}

// 删除目录下的某些文件
func (d *BaiduPanDriver) DeleteFile(ctx context.Context, parentId string, fileIds []string) error {
	err := d.client.Del(ctx, fileIds)
	if err != nil {
		return err
	}
	return nil
}

// 根据修改时间调用递归接口获取增量更新文件列表（mtime 为 Unix 毫秒，百度上游接口按整秒协议传参）
func (d *BaiduPanDriver) GetFilesByPathMtime(ctx context.Context, rootPathId string, offset, limit int, mtime int64) (*baidupan.FileListAllResponse, error) {
	mtimeSec := int64(0)
	if mtime > 0 {
		mtimeSec = mtime / 1000
	}
	resp, err := d.client.GetAllFiles(ctx, rootPathId, offset, limit, mtimeSec)
	if err != nil {
		return nil, err
	}
	return resp, nil
}
