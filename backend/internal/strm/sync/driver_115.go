package syncstrm

import (
	"context"
	"fmt"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	v115open "qmediasync/internal/cloud/v115/openapi"
	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type open115Driver struct {
	client *v115open.OpenClient
	s      *SyncStrm
}

func NewOpen115Driver(client *v115open.OpenClient) *open115Driver {
	return &open115Driver{
		client: client,
	}
}

func (d *open115Driver) SetSyncStrm(s *SyncStrm) {
	d.s = s
}

var list115FilesPage = func(ctx context.Context, client *v115open.OpenClient, parentPathID string, showCur bool, onlyDir bool, showDir bool, offset int, limit int) (*v115open.FileListResp, error) {
	return client.GetFsList(ctx, parentPathID, showCur, onlyDir, showDir, offset, limit)
}

// 返回 SyncFile 的内存数据结构
func (d *open115Driver) GetNetFileFiles(ctx context.Context, parentPath, parentPathId string) ([]*SyncFileCache, error) {
	limit := d.s.threadSettings.GetFileListPageSize()
	offset := 0
	fileItems := make([]*SyncFileCache, 0)
	expectedTotal := -1
	seen := make(map[string]struct{})
	var cachedParts []v115open.FileDetailPath
	var cachedRemoteParent, cachedLocalParent string
	hasCachedParts := false
mainloop:
	for {
		select {
		case <-ctx.Done():
			d.s.Logger.Infof("获取 115 网盘文件列表的上下文已取消，offset=%d，limit=%d", offset, limit)
			return nil, ctx.Err()
		default:
			observedAt := helpers.NowUnixMilli()
			resp, err := list115FilesPage(ctx, d.client, parentPathId, true, false, true, offset, limit)
			if err != nil {
				if v115open.IsRateLimited(err) {
					// 访问频率过高，暂停 30 秒后重试。
					d.s.Logger.Warnf("获取 115 网盘文件列表失败：目录 ID %s，offset=%d，limit=%d，错误类型=%T，暂停 30 秒后重试", parentPathId, offset, limit, err)
					if err := wait115RateLimitRetry(ctx); err != nil {
						return nil, err
					}
					continue mainloop
				}
				d.s.Logger.Errorf("获取 115 网盘文件列表失败：目录 ID %s，offset=%d，limit=%d，错误类型=%T", parentPathId, offset, limit, err)
				return nil, err
			}
			if resp == nil {
				return nil, fmt.Errorf("115 目录列表响应为空")
			}
			if expectedTotal < 0 {
				expectedTotal = resp.Count
			}
			if resp.Count != expectedTotal {
				return nil, fmt.Errorf("115 目录总数在分页期间变化")
			}
			if err := validate115FilePage(resp.Data, int64(expectedTotal), offset, limit, seen); err != nil {
				return nil, err
			}
			if err := d.s.observe115RootList(ctx, resp, observedAt); err != nil {
				return nil, err
			}
			if resp.PathStr != "" {
				parentPath = resp.PathStr
			}
			var parentParts []v115open.FileDetailPath
			var remoteParent, localParent string
			if hasCachedParts && len(cachedParts) == len(resp.Path) {
				matched := true
				for i, part := range resp.Path {
					if cachedParts[i].FileId != part.FileId.String() || cachedParts[i].Name != part.Name {
						matched = false
						break
					}
				}
				if matched {
					parentParts = cachedParts
					remoteParent = cachedRemoteParent
					localParent = cachedLocalParent
				}
			}
			if !hasCachedParts || parentParts == nil {
				parentParts = make([]v115open.FileDetailPath, 0, len(resp.Path))
				for _, part := range resp.Path {
					parentParts = append(parentParts, v115open.FileDetailPath{FileId: part.FileId.String(), Name: part.Name})
				}
				remoteParent, localParent = local115ParentPath(parentParts)
				cachedParts = parentParts
				cachedRemoteParent = remoteParent
				cachedLocalParent = localParent
				hasCachedParts = true
			}
			if len(parentParts) > 0 {
				parentPath = remoteParent
				if parentPath == "" {
					parentPath = "/"
				}
			}
		fileloop:
			for _, file := range resp.Data {
				if cloudtypes.IsV115PlaybackPath(pathpkg.Join(parentPath, file.FileName)) {
					continue fileloop
				}
				if file.Aid != "1" {
					d.s.Logger.Debugf("文件 %s 已放入回收站或删除，跳过", file.FileName)
					continue fileloop
				}
				atomic.AddInt64(&d.s.TotalFile, 1)
				d.s.PublishProgress(false)
				fileItem := SyncFileCache{
					FileId:         file.FileId,
					ParentId:       parentPathId,
					Path:           parentPath,
					FileName:       file.FileName,
					PickCode:       file.PickCode,
					FileType:       file.FileCategory,
					FileSize:       file.FileSize,
					MTime:          unixSecondsToMillis(file.ModifiedAt()),
					Sha1:           file.Sha1,
					ThumbUrl:       file.Thumbnail,
					SourceType:     models.SourceType115,
					Paths:          parentParts,
					local115Parent: localParent,
				}
				if file.FileCategory == v115open.TypeDir {
					fileItem.IsVideo = false
					fileItem.IsMeta = false
				}

				fileItems = append(fileItems, &fileItem)
			}
			// 如果返回数据不足一页，说明已经取完了
			if offset+len(resp.Data) >= expectedTotal {
				break mainloop
			}
		}
		offset += limit
	}
	return fileItems, nil
}

func (d *open115Driver) CreateDirRecursively(ctx context.Context, path string) (pathId, remotePath string, err error) {
	if d.s == nil || d.s.TargetPath == "" {
		return "", "", fmt.Errorf("115 目标根路径为空，无法创建目录：%s", path)
	}
	if d.s.has115MappedLocalPaths() {
		return d.createMappedDirectories(ctx, path)
	}
	relPath, err := filepath.Rel(d.s.TargetPath, path)
	if err != nil {
		return "", "", fmt.Errorf("计算相对路径失败：%s，错误：%w", path, err)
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
	lastExistsPathId := ""
	for i := range slices.Backward(pathParts) {
		dir := "/" + pathpkg.Join(pathParts[:i+1]...)
		if d.s.sync115 != nil {
			id, absent, err := d.s.known115UploadDirectory(dir)
			if err != nil {
				return "", "", err
			}
			if id != "" || normalizeStrmRemotePath(dir) == normalizeStrmRemotePath(d.s.SourcePath) {
				lastExistsPathId = id
				if lastExistsPathId == "" {
					lastExistsPathId = d.s.SourcePathId
				}
				break
			}
			if !absent || !slices.Contains(uploadDirNames, strings.ToLower(pathpkg.Base(dir))) {
				return "", "", fmt.Errorf("115 无法确认元数据所属目录是否存在：%s", dir)
			}
			notExistIndex = i
			continue
		}
		fsDetail, err := d.client.GetFsDetailByPath(ctx, dir)
		if ctx != nil && ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		if isFatalSyncError(err) {
			return "", "", fmt.Errorf("查询目录失败：%s，错误：%w", dir, err)
		}
		if err != nil || fsDetail == nil || fsDetail.FileId == "" {
			notExistIndex = i
			continue
		}
		// 一旦发现存在的，就退出
		lastExistsPathId = fsDetail.FileId
		break
	}
	if notExistIndex == -1 {
		return lastExistsPathId, relPath, nil
	}
	if lastExistsPathId == "" {
		if normalizeStrmRemotePath(d.s.SourcePath) == "/" {
			lastExistsPathId = d.s.SourcePathId
			if lastExistsPathId == "" {
				lastExistsPathId = "0"
			}
		} else if d.s.sync115 == nil {
			lastExistsPathId = "0"
		} else {
			return "", "", fmt.Errorf("115 无法确认元数据所属目录的父目录身份：%s", relPath)
		}
	}
	// 从 notExistIndex 开始，正向创建目录
	for i := notExistIndex; i < len(pathParts); i++ {
		dir := "/" + pathpkg.Join(pathParts[:i+1]...)
		var currentFileId string
		currentFileId, err = d.client.MkDir(ctx, lastExistsPathId, pathpkg.Base(dir))
		// 完整本地路径
		if err != nil {
			return "", "", fmt.Errorf("创建目录失败：%s，错误：%w", dir, err)
		}
		if d.s.sync115 != nil {
			if err := d.s.record115CreatedDirectory(ctx, dir, currentFileId, lastExistsPathId); err != nil {
				return "", "", err
			}
		}
		// 将新添加的目录加入同步缓存
		if d.s.memSyncCache != nil {
			syncFileCache := &SyncFileCache{
				FileId:     currentFileId,
				ParentId:   lastExistsPathId,
				Path:       pathpkg.Dir(dir),
				FileName:   pathpkg.Base(dir),
				FileType:   v115open.TypeDir,
				IsVideo:    false,
				IsMeta:     false,
				SourceType: models.SourceType115,
			}
			syncFileCache.GetLocalFilePath(d.s.TargetPath, d.s.SourcePath)
			_ = d.s.memSyncCache.Insert(syncFileCache)
		}
		lastExistsPathId = currentFileId
		if d.s.Logger != nil {
			d.s.Logger.Debugf("创建目录成功：%s，目录 ID：%s", dir, lastExistsPathId)
		}
	}
	return lastExistsPathId, relPath, nil
}

func (d *open115Driver) createMappedDirectories(ctx context.Context, local string) (string, string, error) {
	rootKey := strmTargetKey(normalizedScanPath(d.s.GetLocalBaseDir()))
	var suffix []string
	for dir := normalizedScanPath(local); pathWithin(rootKey, strmTargetKey(dir)); {
		var cached *SyncFileCache
		if d.s.memSyncCache != nil {
			cached, _ = d.s.memSyncCache.GetByLocalPath(dir)
		}
		id, remote := "", ""
		isRoot := strmTargetKey(dir) == rootKey
		if cached != nil && cached.FileType == v115open.TypeDir {
			id, remote = cached.FileId, cached.GetFullRemotePath()
		} else if isRoot {
			id, remote = d.s.SourcePathId, d.s.SourcePath
		}
		if id != "" {
			for i := len(suffix) - 1; i >= 0; i-- {
				dir = filepath.ToSlash(filepath.Join(dir, suffix[i]))
				remote = helpers.Join115RemotePath(remote, suffix[i])
				known, absent, byID, err := d.s.known115MappedUploadChild(dir, remote, id)
				if !byID && err == nil {
					known, absent, err = d.s.known115UploadDirectory(remote)
				}
				if err != nil {
					return "", "", err
				}
				if known != "" {
					id = known
					continue
				}
				if !absent || !slices.Contains(uploadDirNames, strings.ToLower(suffix[i])) {
					return "", "", fmt.Errorf("115 无法确认元数据所属目录是否存在：%q", remote)
				}
				created, err := d.client.MkDir(ctx, id, suffix[i])
				if err != nil {
					return "", "", err
				}
				if err := d.s.record115CreatedDirectory(ctx, remote, created, id); err != nil {
					return "", "", err
				}
				if err := d.s.cache115UploadDirectory(created); err != nil {
					return "", "", err
				}
				id = created
			}
			return id, remote, nil
		}
		if isRoot {
			break
		}
		suffix = append(suffix, filepath.Base(dir))
		next := normalizedScanPath(filepath.Dir(dir))
		if next == dir {
			break
		}
		dir = next
	}
	return "", "", fmt.Errorf("115 无法定位本地元数据目录：%q", local)
}

func (d *open115Driver) GetPathIdByPath(ctx context.Context, path string) (string, error) {
	if d.s != nil && d.s.prepared115Root != nil && sameSourceDirectory(path, d.s.SourcePath) {
		root := d.s.prepared115Root
		if err := d.s.observe115RootPaths(ctx, detail115RootParts(root), root.FileId, d.s.prepared115RootAt); err != nil {
			return "", err
		}
		return root.FileId, nil
	}
	observedAt := helpers.NowUnixMilli()
	fsDetail, err := d.client.GetFsDetailByPath(ctx, path)
	if err != nil {
		return "", err
	}
	if fsDetail == nil || fsDetail.FileCategory != v115open.TypeDir || fsDetail.FileId == "" {
		return "", fmt.Errorf("115 同步根详情缺少目录身份")
	}
	parts := append(slices.Clone(fsDetail.Paths), v115open.FileDetailPath{FileId: fsDetail.FileId, Name: fsDetail.FileName})
	if d.s != nil {
		rootID := d.s.SourcePathId
		if sameSourceDirectory(path, d.s.SourcePath) {
			rootID = fsDetail.FileId
		}
		if err := d.s.observe115RootPaths(ctx, parts, rootID, observedAt); err != nil {
			return "", err
		}
	}
	return fsDetail.FileId, nil
}

// DetailByPath 保留路径查询已经返回的详情，供上传父目录确认复用。
func (d *open115Driver) DetailByPath(ctx context.Context, path string) (*SyncFileCache, error) {
	observedAt := helpers.NowUnixMilli()
	resp, err := d.client.GetFsDetailByPath(ctx, path)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("115 路径详情为空")
	}
	if err := d.observeRootDetail(ctx, resp, observedAt); err != nil {
		return nil, err
	}
	return d.fileDetailCache(resp), nil
}

func (d *open115Driver) MakeStrmContent(sf *SyncFileCache) string {
	builder := NewStrmContentBuilder(models.SourceType115, d.s.Config.StrmBaseUrl, d.s.Config.StrmUrlNeedPath, d.s.Account)
	content, err := builder.Build(sf)
	if err != nil {
		if d.s != nil && d.s.Sync != nil && d.s.Logger != nil {
			d.s.Logger.Errorf("解析 STRM 直连地址失败：%s，错误：%v", d.s.Config.StrmBaseUrl, err)
		}
		return ""
	}
	return content
}

func (d *open115Driver) GetTotalFileCount(ctx context.Context) (int64, string, error) {
	observedAt := helpers.NowUnixMilli()
	resp, err := list115FilesPage(ctx, d.client, d.s.SourcePathId, false, false, false, 0, 1)
	if err != nil {
		return 0, "", err
	}
	if resp == nil {
		return 0, "", fmt.Errorf("115 文件计数响应为空")
	}
	if err := validate115FilePageIdentities(resp.Data, int64(resp.Count), 0, 1, make(map[string]struct{})); err != nil {
		return 0, "", err
	}
	if err := d.s.observe115RootList(ctx, resp, observedAt); err != nil {
		return 0, "", err
	}
	if resp.Count == 0 {
		return 0, "", nil
	}
	return int64(resp.Count), resp.Data[0].FileId, nil
}

// 查询目录下的子目录
func (d *open115Driver) GetDirsByPathId(ctx context.Context, pathId string) ([]pathQueueItem, error) {
	return d.GetDirsByPath(ctx, "", pathId)
}

// GetDirsByPath 同时核对请求路径，避免空列表丢失父目录的位置证据。
func (d *open115Driver) GetDirsByPath(ctx context.Context, parentPath, pathId string) ([]pathQueueItem, error) {
	offset := 0
	limit := d.s.threadSettings.GetFileListPageSize()
	pathDirs := make([]pathQueueItem, 0)
	expectedTotal := -1
	expectedPath := ""
	if parentPath != "" {
		expectedPath = normalizeStrmRemotePath(parentPath)
	}
	seen := make(map[string]struct{})
	for {
		observedAt := helpers.NowUnixMilli()
		resp, err := list115FilesPage(ctx, d.client, pathId, true, true, true, offset, limit)
		if err != nil {
			if v115open.IsRateLimited(err) {
				// 访问频率过高，暂停 30 秒后重试。
				d.s.Logger.Warnf("获取 115 网盘文件列表失败：目录 ID %s，offset=%d，limit=%d，错误类型=%T，暂停 30 秒后重试", pathId, offset, limit, err)
				if err := wait115RateLimitRetry(ctx); err != nil {
					return nil, err
				}
				continue
			}
			d.s.Logger.Errorf("获取 115 网盘目录失败：目录 ID %s，错误类型=%T", pathId, err)
			return nil, err
		}
		if resp == nil {
			return nil, fmt.Errorf("115 子目录列表响应为空")
		}
		if expectedTotal < 0 {
			expectedTotal = resp.Count
		}
		if resp.Count != expectedTotal {
			return nil, fmt.Errorf("115 子目录总数在分页期间变化：path_id=%q，offset=%d，预期=%d，实际=%d", pathId, offset, expectedTotal, resp.Count)
		}
		if err := validate115FilePage(resp.Data, int64(expectedTotal), offset, limit, seen); err != nil {
			return nil, err
		}
		if len(resp.Path) == 0 {
			return nil, fmt.Errorf("115 子目录列表缺少父目录路径：请求 ID=%q", pathId)
		}
		if actualID := resp.Path[len(resp.Path)-1].FileId.String(); actualID != pathId {
			return nil, fmt.Errorf("115 子目录列表父目录身份不匹配：请求 ID=%q，实际 ID=%q", pathId, actualID)
		}
		parts := make([]string, 0, len(resp.Path))
		pathIDs := make(map[string]bool, len(resp.Path))
		for i, part := range resp.Path {
			id := part.FileId.String()
			if id == "0" && i == 0 {
				continue
			}
			if id == "" || id == "0" || pathIDs[id] || part.Name == "" || part.Name == "." || part.Name == ".." || !valid115FileName(part.Name) {
				return nil, fmt.Errorf("115 子目录列表祖先路径不完整：path_id=%q，index=%d，ancestor_id=%q，ancestor_name=%q", pathId, i, id, part.Name)
			}
			pathIDs[id] = true
			parts = append(parts, part.Name)
		}
		currentPath := normalizeStrmRemotePath(strings.Join(parts, "/"))
		if currentPath != normalizeStrmRemotePath(resp.PathStr) || expectedPath != "" && currentPath != expectedPath {
			return nil, fmt.Errorf("115 子目录列表父路径不匹配或在分页期间变化：path_id=%q，预期=%q，实际=%q，响应路径=%q", pathId, expectedPath, currentPath, resp.PathStr)
		}
		expectedPath = currentPath
		if err := d.s.observe115RootList(ctx, resp, observedAt); err != nil {
			return nil, err
		}
		parentParts := make([]v115open.FileDetailPath, 0, len(resp.Path))
		for _, part := range resp.Path {
			parentParts = append(parentParts, v115open.FileDetailPath{FileId: part.FileId.String(), Name: part.Name})
		}
		remoteParent, localParent := local115ParentPath(parentParts)
		for _, file := range resp.Data {
			if file.Aid != "1" || file.FileCategory != v115open.TypeDir && file.FileCategory != v115open.TypeFile || file.FileId == "0" || file.FileId == pathId || file.Pid != pathId ||
				file.FileName == "" || file.FileName == "." || file.FileName == ".." || !valid115FileName(file.FileName) {
				return nil, fmt.Errorf("115 子目录列表条目身份或父目录不匹配：请求父目录=%q，file_id=%q，parent_id=%q，类型=%q，名称=%q，状态=%q", pathId, file.FileId, file.Pid, file.FileCategory, file.FileName, file.Aid)
			}
			// stdir=1 仍可能返回文件，原始页必须全部校验后再筛出目录。
			if file.FileCategory == v115open.TypeFile {
				continue
			}
			path := helpers.Join115RemotePath(remoteParent, file.FileName)
			pathDirs = append(pathDirs, pathQueueItem{
				Path:      path,
				Name:      file.FileName,
				LocalPath: filepath.ToSlash(filepath.Join(localParent, helpers.Local115Name(file.FileName))),
				PathId:    file.FileId,
				Mtime:     unixSecondsToMillis(file.ModifiedAt()),
			})
		}
		if offset+len(resp.Data) >= expectedTotal {
			break
		}
		offset += limit
	}
	return pathDirs, nil
}

// wait115RateLimitRetry 在限流重试期间响应调用方取消。
var wait115RateLimitRetry = func(ctx context.Context) error {
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// 查询目录下的所有文件
func (d *open115Driver) GetFilesByPathId(ctx context.Context, rootPathId string, offset, limit int) ([]v115open.File, error) {
	observedAt := helpers.NowUnixMilli()
	resp, err := list115FilesPage(ctx, d.client, rootPathId, false, false, false, offset, limit)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("115 文件列表响应为空：offset=%d", offset)
	}
	if d.s.sync115 != nil && int64(resp.Count) != d.s.sync115.expectedTotal {
		return nil, fmt.Errorf("115 文件总数在分页期间变化：offset=%d，预期=%d，实际=%d", offset, d.s.sync115.expectedTotal, resp.Count)
	}
	if err := d.s.observe115RootList(ctx, resp, observedAt); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// 所有文件详情，含路径
func (d *open115Driver) DetailByFileId(ctx context.Context, fileId string) (*SyncFileCache, error) {
	observedAt := helpers.NowUnixMilli()
	resp, err := d.client.GetFsDetailByCid(ctx, fileId)
	if err != nil {
		return nil, err
	}
	if resp == nil || resp.FileId != fileId || (len(resp.Paths) == 0 && fileId != "0") {
		if resp == nil {
			return nil, fmt.Errorf("115 详情响应为空：file_id=%q", fileId)
		}
		return nil, fmt.Errorf("115 详情缺少匹配身份或祖先路径：请求 ID=%q，实际 ID=%q，类型=%q，祖先数=%d", fileId, resp.FileId, resp.FileCategory, len(resp.Paths))
	}
	if err := d.observeRootDetail(ctx, resp, observedAt); err != nil {
		return nil, err
	}
	return d.fileDetailCache(resp), nil
}

func (d *open115Driver) observeRootDetail(ctx context.Context, detail *v115open.FileDetail, observedAt int64) error {
	if d.s == nil {
		return nil
	}
	parts := detail.Paths
	if detail.FileCategory == v115open.TypeDir {
		parts = append(slices.Clone(parts), v115open.FileDetailPath{FileId: detail.FileId, Name: detail.FileName})
	}
	return d.s.observe115RootPaths(ctx, parts, d.s.SourcePathId, observedAt)
}

func (d *open115Driver) fileDetailCache(resp *v115open.FileDetail) *SyncFileCache {
	parentId := ""
	if len(resp.Paths) > 0 {
		parentId = resp.Paths[len(resp.Paths)-1].FileId
	}
	// 生成 SyncFileCache
	fileItem := &SyncFileCache{
		FileId:     resp.FileId,
		FileName:   resp.FileName,
		FileType:   resp.FileCategory,
		SourceType: models.SourceType115,
		Path:       resp.Path,
		ParentId:   parentId,
		MTime:      unixSecondsToMillis(resp.ModifiedAt()),
		FileSize:   resp.FileSizeByte,
		PickCode:   resp.PickCode,
		Paths:      resp.Paths,
	}
	parent, local := local115ParentPath(resp.Paths)
	fileItem.local115Parent = local
	if len(resp.Paths) > 0 {
		fileItem.Path = parent
		if parent == "" {
			fileItem.Path = "/"
		}
	}
	if fileItem.FileType == v115open.TypeDir {
		fileItem.IsVideo = false
		fileItem.IsMeta = false
	} else {
		fileItem.IsVideo = d.s.IsValidVideoExt(fileItem.FileName)
		fileItem.IsMeta = d.s.IsValidMetaExt(fileItem.FileName)
	}
	return fileItem
}

// 删除目录下的某些文件
func (d *open115Driver) DeleteFile(ctx context.Context, parentId string, fileIds []string) error {
	ok, err := d.client.Del(ctx, fileIds, parentId)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("115 删除文件未成功：file_ids=%v，parent_id=%q", fileIds, parentId)
	}
	return nil
}
