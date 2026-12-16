package syncstrm

import (
	"context"
	"fmt"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"qmediasync/internal/cloud/openlist"
	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type openListDriver struct {
	s      *SyncStrm
	client *openlist.Client
}

func NewOpenListDriver(client *openlist.Client) *openListDriver {
	return &openListDriver{
		client: client,
	}
}

func (d *openListDriver) SetSyncStrm(s *SyncStrm) {
	d.s = s
}

func isValidOpenListEntryName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\") && !strings.ContainsRune(name, 0)
}

func (d *openListDriver) GetNetFileFiles(ctx context.Context, parentPath, parentPathId string) ([]*SyncFileCache, error) {
	page := 1
	pageSize := 50 // 每次取 50 条
	fileItems := make([]*SyncFileCache, 0)
	seenNames := make(map[string]struct{})
	var expectedTotal int64
mainloop:
	for {
		select {
		case <-ctx.Done():
			d.s.Logger.Infof("获取 OpenList 文件列表的上下文已取消，path=%s，page=%d，pageSize=%d", parentPath, page, pageSize)
			return nil, ctx.Err()
		default:
			resp, err := d.client.FileList(ctx, parentPath, page, pageSize)
			if err != nil {
				d.s.Logger.Errorf("获取 OpenList 文件列表失败：目录=%s，page=%d，page_size=%d，错误类型=%T", parentPath, page, pageSize, err)
				return nil, err
			}
			if resp == nil {
				return nil, fmt.Errorf("OpenList 文件列表响应为空：目录=%s，page=%d", parentPath, page)
			}
			if resp.Total < 0 {
				return nil, fmt.Errorf("OpenList 文件列表总数非法：目录=%s，page=%d，total=%d", parentPath, page, resp.Total)
			}
			if page == 1 {
				expectedTotal = resp.Total
				if expectedTotal == 0 {
					if len(resp.Content) != 0 {
						return nil, fmt.Errorf("OpenList 文件列表总数与条目数不一致：目录=%s，total=0，实际=%d", parentPath, len(resp.Content))
					}
					break mainloop
				}
			} else if resp.Total != expectedTotal {
				return nil, fmt.Errorf("OpenList 文件列表分页总数发生变化：目录=%s，page=%d，期望=%d，实际=%d", parentPath, page, expectedTotal, resp.Total)
			}

			remaining := expectedTotal - int64(page-1)*int64(pageSize)
			if remaining <= 0 {
				return nil, fmt.Errorf("OpenList 文件列表分页超出总数：目录=%s，page=%d，total=%d", parentPath, page, expectedTotal)
			}
			expectedPageLen := min(int64(pageSize), remaining)
			gotLen := int64(len(resp.Content))
			fullSinglePage := page == 1 && gotLen == expectedTotal
			if gotLen == 0 || (!fullSinglePage && gotLen != expectedPageLen) {
				return nil, fmt.Errorf("OpenList 文件列表分页返回条目数异常：目录=%s，page=%d，期望=%d，实际=%d，total=%d", parentPath, page, expectedPageLen, gotLen, expectedTotal)
			}

			for _, file := range resp.Content {
				if !isValidOpenListEntryName(file.Name) {
					return nil, fmt.Errorf("OpenList 文件列表包含非法名称：目录=%s，page=%d，name=%q", parentPath, page, file.Name)
				}
				if _, dup := seenNames[file.Name]; dup {
					return nil, fmt.Errorf("OpenList 文件列表出现重复条目：目录=%s，page=%d，name=%q", parentPath, page, file.Name)
				}
				seenNames[file.Name] = struct{}{}

				atomic.AddInt64(&d.s.TotalFile, 1)
				d.s.PublishProgress(false)
				// 将 ISO 8601 格式的日期字符串转换为 Unix 毫秒时间戳
				mtime, err := helpers.ParseRFC3339UnixMilli(file.Modified)
				if err != nil {
					d.s.Logger.Errorf("解析时间格式失败：%v，时间字符串：%s", err, file.Modified)
					mtime = 0 // 错误时使用默认值
				}
				sha1, md5 := openlist.KnownHashes(file.HashInfoMap)
				fileItem := SyncFileCache{
					ParentId:         parentPathId,
					FileName:         file.Name,
					FileType:         cloudtypes.TypeFile,
					FileSize:         file.Size,
					MTime:            mtime,
					OpenlistSign:     file.Sign,
					OpenlistObjectId: file.ID,
					OpenlistSHA1:     sha1,
					OpenlistMD5:      md5,
					SourceType:       models.SourceTypeOpenList,
				}
				if file.IsDir {
					fileItem.FileType = cloudtypes.TypeDir
					fileItem.IsVideo = false
					fileItem.IsMeta = false
				}
				fileItems = append(fileItems, &fileItem)
			}
			if int64(len(fileItems)) == expectedTotal {
				break mainloop
			}
			if int64(len(fileItems)) > expectedTotal {
				return nil, fmt.Errorf("OpenList 文件列表累计条目超出总数：目录=%s，已收=%d，total=%d", parentPath, len(fileItems), expectedTotal)
			}
		}
		page += 1
	}
	if int64(len(fileItems)) != expectedTotal {
		return nil, fmt.Errorf("OpenList 文件列表不完整：目录=%s，已收=%d，期望=%d", parentPath, len(fileItems), expectedTotal)
	}
	return fileItems, nil
}

// 检查每一部分是否存在，不存在就创建
func (d *openListDriver) CreateDirRecursively(ctx context.Context, path string) (pathId, remotePath string, err error) {
	if d.s == nil || d.s.TargetPath == "" {
		return "", "", fmt.Errorf("OpenList 目标根路径为空，无法创建目录：%s", path)
	}
	// 检查路径是否存在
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
	rawParts := strings.Split(strings.TrimPrefix(relPath, "/"), "/")
	pathParts := make([]string, 0, len(rawParts))
	for _, part := range rawParts {
		if part == "" || part == "." || part == ".." {
			return "", "", fmt.Errorf("目录路径包含非法路径段：%s", path)
		}
		pathParts = append(pathParts, part)
	}
	if len(pathParts) == 0 {
		return "", "", fmt.Errorf("目录路径超出本地目标根目录：%s", path)
	}
	relPath = "/" + pathpkg.Join(pathParts...)
	// 反向检查，找到哪一级不存在，再正向创建
	notExistIndex := -1
	for i := range slices.Backward(pathParts) {
		dir := "/" + pathpkg.Join(pathParts[:i+1]...)
		fsDetail, err := d.client.FileDetailContext(ctx, dir)
		if ctx != nil && ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		if isFatalSyncError(err) {
			return "", "", fmt.Errorf("查询目录失败：%s，错误：%w", dir, err)
		}
		if err != nil || (fsDetail != nil && fsDetail.Name == "") {
			notExistIndex = i
			continue
		}
		// 一旦发现存在的，就退出
		break
	}
	if notExistIndex == -1 {
		return relPath, relPath, nil
	}
	// 正向创建
	for i := notExistIndex; i < len(pathParts); i++ {
		dir := "/" + pathpkg.Join(pathParts[:i+1]...)
		err := d.client.MkdirContext(ctx, dir)
		if err != nil {
			return "", "", fmt.Errorf("创建目录失败：%s，错误：%w", dir, err)
		}
		// 将新添加的目录加入同步缓存
		if d.s.memSyncCache != nil {
			syncFileCache := &SyncFileCache{
				ParentId:   pathpkg.Dir(dir),
				FileName:   pathpkg.Base(dir),
				FileType:   cloudtypes.TypeDir,
				IsVideo:    false,
				IsMeta:     false,
				SourceType: models.SourceTypeOpenList,
			}
			syncFileCache.GetLocalFilePath(d.s.TargetPath, d.s.SourcePath)
			_ = d.s.memSyncCache.Insert(syncFileCache)
		}
		if d.s.Logger != nil {
			d.s.Logger.Debugf("创建网盘目录：%s", dir)
		}
	}
	return relPath, relPath, nil
}

func (d *openListDriver) GetPathIdByPath(ctx context.Context, path string) (string, error) {
	fsDetail, err := d.client.FileDetailContext(ctx, path)
	if err != nil {
		return "", fmt.Errorf("路径 %s 不存在：%w", path, err)
	}
	if fsDetail != nil && fsDetail.Name == "" {
		return "", fmt.Errorf("路径 %s 不存在：%v", path, err)
	}
	return path, nil
}

func (d *openListDriver) MakeStrmContent(sf *SyncFileCache) string {
	return NewStrmContentBuilder(models.SourceTypeOpenList, d.s.Config.StrmBaseUrl, d.s.Config.StrmUrlNeedPath, d.s.Account).BuildString(sf)
}

// 所有文件详情，含路径
func (d *openListDriver) DetailByFileId(ctx context.Context, fileId string) (*SyncFileCache, error) {
	fsDetail, err := d.client.FileDetailContext(ctx, fileId)
	if err != nil {
		return nil, fmt.Errorf("文件 ID %s 不存在：%w", fileId, err)
	}
	if fsDetail != nil && fsDetail.Name == "" {
		return nil, fmt.Errorf("文件 ID %s 不存在：%v", fileId, err)
	}
	parentId := pathpkg.Dir(fileId)
	mtime, err := helpers.ParseRFC3339UnixMilli(fsDetail.Modified)
	if err != nil {
		d.s.Logger.Errorf("解析时间格式失败：%v，时间字符串：%s", err, fsDetail.Modified)
		mtime = 0 // 错误时使用默认值
	}
	sha1, md5 := openlist.KnownHashes(fsDetail.HashInfoMap)
	fileItem := &SyncFileCache{
		FileId:           fileId,
		FileName:         fsDetail.Name,
		FileType:         cloudtypes.TypeFile,
		SourceType:       models.SourceTypeOpenList,
		Path:             parentId,
		ParentId:         parentId,
		MTime:            mtime,
		FileSize:         int64(fsDetail.Size),
		IsVideo:          false,
		IsMeta:           false,
		Paths:            []cloudtypes.PathSegment{},
		OpenlistSign:     fsDetail.Sign,
		OpenlistObjectId: fsDetail.ID,
		OpenlistSHA1:     sha1,
		OpenlistMD5:      md5,
	}
	if fsDetail.IsDir {
		fileItem.FileType = cloudtypes.TypeDir
		fileItem.IsVideo = false
		fileItem.IsMeta = false
	} else {
		fileItem.PickCode = fileId
		fileItem.IsVideo = d.s.IsValidVideoExt(fileItem.FileName)
		fileItem.IsMeta = d.s.IsValidMetaExt(fileItem.FileName)
	}
	return fileItem, nil
}

// 删除目录下的某些文件
func (d *openListDriver) DeleteFile(ctx context.Context, parentId string, fileIds []string) error {
	names := make([]string, len(fileIds))
	for i, fileId := range fileIds {
		names[i] = pathpkg.Base(fileId)
	}

	err := d.client.DelContext(ctx, parentId, names)
	if err != nil {
		return err
	}
	return nil
}
