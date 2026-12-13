package browser

import (
	"context"
	"fmt"
	"math"
	pathpkg "path"
	"path/filepath"
	"strings"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/clients"
	v115open "qmediasync/internal/cloud/v115/openapi"
	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

// ListDirs 按来源浏览本地或网盘子目录列表。
func ListDirs(ctx context.Context, query DirListQuery) ([]DirEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if query.SourceType == models.SourceTypeLocal {
		return ListLocalDirs(ctx, query.ParentID)
	}
	if query.Account == nil {
		return nil, fmt.Errorf("账号不能为空")
	}
	if query.Account.SourceType != query.SourceType {
		return nil, validation.New("source_type", "账号与来源类型不匹配")
	}
	switch query.SourceType {
	case models.SourceTypeOpenList:
		return ListOpenListDirs(ctx, query.ParentID, query.Account, query.Refresh)
	case models.SourceType115:
		return List115Dirs(ctx, query)
	case models.SourceTypeBaiduPan:
		return ListBaiduPanDirs(ctx, query)
	default:
		return nil, ErrUnsupportedSourceType
	}
}

// ListOpenListDirs 使用 OpenList 原生目录接口并保持上游顺序；显式刷新失败时不回退旧缓存。
func ListOpenListDirs(
	ctx context.Context,
	parentPath string,
	account *models.Account,
	refresh bool,
) ([]DirEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	parentPath = NormalizeCachePath(models.SourceTypeOpenList, parentPath)
	key := CacheKey{
		SourceType: string(models.SourceTypeOpenList), AccountID: account.ID, Path: parentPath,
		SortBy: "default", SortOrder: "asc", Filter: "directories",
	}
	cache := DefaultCache()
	if refresh {
		cache.InvalidatePath(key.SourceType, key.AccountID, key.Path)
	}
	batch, _, err := cache.getOrFetch(ctx, key, refresh, func(fetchCtx context.Context) (Batch, error) {
		client := clients.GetOpenListClient(account)
		if refresh {
			if _, err := client.FileListWithRefresh(fetchCtx, parentPath, 1, 1, true); err != nil {
				return Batch{}, err
			}
		}
		items, err := client.DirList(fetchCtx, parentPath, false)
		if err != nil {
			return Batch{}, err
		}
		folders := make([]DirEntry, 0, len(items))
		for _, item := range items {
			path := JoinOpenListPath(parentPath, item.Name)
			folders = append(folders, DirEntry{Id: path, Name: item.Name, Path: path})
		}
		return Batch{Directories: folders}, nil
	})
	return batch.Directories, err
}

// List115Dirs 分页读取当前 115 父目录；显式排序时利用 115 原生目录置顶提前收敛。
func List115Dirs(ctx context.Context, query DirListQuery) ([]DirEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if query.Account == nil {
		return nil, fmt.Errorf("账号不能为空")
	}
	parentID := NormalizeCachePath(models.SourceType115, query.ParentID)
	sortOrder := query.SortOrder
	if query.SortBy != "" && sortOrder == "" {
		sortOrder = "asc"
	}
	foldersFirst := query.SortBy != "" && query.SortBy != "default"
	if query.Refresh {
		InvalidatePath(models.SourceType115, query.Account.ID, parentID)
	}
	cache := DefaultCache()
	return read115DirectoryPages(ctx, foldersFirst, func(offset int) (*v115open.FileListResp, error) {
		key := CacheKey{
			SourceType: string(models.SourceType115), AccountID: query.Account.ID, Path: parentID,
			SortBy: query.SortBy, SortOrder: sortOrder, FoldersFirst: foldersFirst,
			Filter: "none", BatchStart: offset, BatchSize: 1000,
		}
		batch, _, err := cache.getOrFetch(ctx, key, query.Refresh, func(fetchCtx context.Context) (Batch, error) {
			return fetch115NetFileBatch(fetchCtx, query.Account, parentID, offset, 1000, query.SortBy, sortOrder, nil)
		})
		return batch.Raw115, err
	})
}

func read115DirectoryPages(
	ctx context.Context,
	foldersFirst bool,
	fetch func(int) (*v115open.FileListResp, error),
) ([]DirEntry, error) {
	folders := make([]DirEntry, 0)
	seen := make(map[string]struct{})
	for offset := 0; ; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		resp, err := fetch(offset)
		if err != nil {
			return nil, err
		}
		if err := validate115BrowseBatch(resp, offset); err != nil {
			return nil, err
		}
		foundFile := false
		var parentParts []cloudtypes.PathSegment
		parentAmbiguous := false
		for _, part := range resp.Path {
			parentAmbiguous = parentAmbiguous || part.FileId.String() != "0" && strings.ContainsAny(part.Name, "/\\")
		}
		for _, item := range resp.Data {
			if _, exists := seen[item.FileId]; exists || item.FileId == "" {
				return nil, fmt.Errorf("115 目录分页出现重复或无效条目，请刷新重试")
			}
			seen[item.FileId] = struct{}{}
			if item.FileCategory == v115open.TypeFile {
				foundFile = true
				continue
			}
			dir := DirEntry{
				Id: item.FileId, Name: item.FileName,
				Path: pathpkg.Join(resp.PathStr, item.FileName),
			}
			if parentAmbiguous || strings.ContainsAny(item.FileName, "/\\") {
				if parentParts == nil {
					parentParts = make([]cloudtypes.PathSegment, 0, len(resp.Path))
					for _, part := range resp.Path {
						parentParts = append(parentParts, cloudtypes.PathSegment{FileId: part.FileId.String(), Name: part.Name})
					}
				}
				parts := append(append([]cloudtypes.PathSegment(nil), parentParts...), cloudtypes.PathSegment{FileId: item.FileId, Name: item.FileName})
				if err := set115DirectoryParts(&dir, parts); err != nil {
					return nil, err
				}
			}
			folders = append(folders, dir)
		}
		// count 已包含系统目录；offset 必须按原始条目数而非目录数推进。
		offset += len(resp.Data)
		if (foldersFirst && foundFile) || offset >= resp.Count {
			return folders, ctx.Err()
		}
	}
}

func set115DirectoryParts(dir *DirEntry, parts []cloudtypes.PathSegment) error {
	root := models.SyncPath{SourceType: models.SourceType115, BaseCid: dir.Id, RemotePath: models.Raw115RootPath(parts)}
	if err := root.Set115RootPaths(parts); err != nil {
		return err
	}
	if len(root.RootPathParts) > 0 {
		dir.Path, dir.RootPathParts, dir.LocalRelativePath = root.RemotePath, root.RootPathParts, root.RootLocalPath
	}
	return nil
}

// ListBaiduPanDirs 使用百度网盘普通 list 的 folder=1 和 start/limit 分页读取子目录。
func ListBaiduPanDirs(ctx context.Context, query DirListQuery) ([]DirEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if query.Account == nil {
		return nil, fmt.Errorf("账号不能为空")
	}
	options := baidupan.FileListOptions{}
	if query.SortBy != "" {
		order, desc, err := mapBaiduSort(query.SortBy, query.SortOrder)
		if err != nil {
			return nil, err
		}
		options = baidupan.FileListOptions{Order: order, Desc: &desc}
	}
	parentID := NormalizeCachePath(models.SourceTypeBaiduPan, query.ParentID)
	if query.Refresh {
		InvalidatePath(models.SourceTypeBaiduPan, query.Account.ID, parentID)
	}
	folders := make([]DirEntry, 0)
	seen := make(map[string]struct{})
	const limit = 1000
	cache := DefaultCache()
	for start := 0; ; {
		key := CacheKey{
			SourceType: string(models.SourceTypeBaiduPan), AccountID: query.Account.ID, Path: parentID,
			SortBy: query.SortBy, SortOrder: query.SortOrder, Filter: "directories", BatchStart: start, BatchSize: limit,
		}
		batch, _, err := cache.getOrFetch(ctx, key, query.Refresh, func(fetchCtx context.Context) (Batch, error) {
			items, err := clients.GetBaiDuPanClient(query.Account).GetFileListWithOptions(fetchCtx, parentID, 1, 1, int32(start), limit, options)
			if err != nil {
				return Batch{}, err
			}
			page := make([]DirEntry, 0, len(items))
			pageSeen := make(map[string]struct{}, len(items))
			for _, item := range items {
				if item == nil || item.Path == "" {
					return Batch{}, fmt.Errorf("百度网盘目录列表包含无效条目")
				}
				if _, exists := pageSeen[item.Path]; exists {
					return Batch{}, fmt.Errorf("百度网盘目录分页出现重复条目，请刷新重试")
				}
				pageSeen[item.Path] = struct{}{}
				// folder=1 可只返回 path，不依赖 isdir 或时间字段。
				path := strings.TrimPrefix(item.Path, "/")
				page = append(page, DirEntry{Id: path, Name: pathpkg.Base(path), Path: path})
			}
			return Batch{Directories: page}, nil
		})
		if err != nil {
			return nil, err
		}
		for _, item := range batch.Directories {
			if _, exists := seen[item.Id]; exists {
				return nil, fmt.Errorf("百度网盘目录分页出现重复条目，请刷新重试")
			}
			seen[item.Id] = struct{}{}
			folders = append(folders, item)
		}
		if len(batch.Directories) < limit {
			return folders, ctx.Err()
		}
		if int64(start)+int64(len(batch.Directories)) > math.MaxInt32 {
			return nil, fmt.Errorf("百度网盘目录分页超出接口范围")
		}
		start += len(batch.Directories)
	}
}

// ListNetFiles 分页浏览指定网盘账号目录下的文件夹与文件，并命中批缓存。
func ListNetFiles(ctx context.Context, query FileListQuery) (FileListResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return FileListResult{}, err
	}
	if query.Account == nil {
		return FileListResult{}, fmt.Errorf("账号不能为空")
	}
	sortBy := NormalizeFileSort(query.Account.SourceType, query.SortBy)
	sortOrder := query.SortOrder
	if sortOrder == "" {
		sortOrder = "asc"
	}
	if err := ValidateSort(query.Account.SourceType, "files", sortBy, sortOrder, query.FoldersFirst); err != nil {
		return FileListResult{}, err
	}
	foldersFirst := query.Account.SourceType == models.SourceType115 && sortBy != "default"
	if query.FoldersFirst != nil {
		foldersFirst = *query.FoldersFirst
	}
	capability, err := GetSourceCapability(query.Account.SourceType, sortBy, sortOrder)
	if err != nil {
		return FileListResult{}, err
	}
	cachePath := NormalizeCachePath(query.Account.SourceType, query.ParentID)
	const filter = "none"
	cache := DefaultCache()
	if query.Refresh {
		cache.InvalidatePath(string(query.Account.SourceType), query.Account.ID, cachePath)
	}

	ranges := ComputeBatchRanges(query.Page, query.PageSize, capability.BatchSize)
	items := make([]*FileItem, 0, query.PageSize)
	total := int64(0)
	hasMore := false
	status := CacheHit
	var firstBatch Batch
	hitCount := 0
	missCount := 0

	for _, batchRange := range ranges {
		key := CacheKey{
			SourceType:   string(query.Account.SourceType),
			AccountID:    query.Account.ID,
			Path:         cachePath,
			SortBy:       sortBy,
			SortOrder:    sortOrder,
			FoldersFirst: foldersFirst,
			Filter:       filter,
			BatchStart:   batchRange.Start,
			BatchSize:    batchRange.Size,
		}
		batch, hit, err := cache.getOrFetch(ctx, key, query.Refresh, func(fetchCtx context.Context) (Batch, error) {
			return fetchNetFileBatch(fetchCtx, query.Account, cachePath, batchRange.Start, batchRange.Size, sortBy, sortOrder, query.Refresh, query.FoldersFirst)
		})
		if err != nil {
			return FileListResult{}, err
		}
		if hit {
			hitCount++
		} else {
			missCount++
		}
		if err := ctx.Err(); err != nil {
			return FileListResult{}, err
		}
		if firstBatch.CachedAt == 0 {
			firstBatch = batch
		}
		items = append(items, batch.fileItems()...)
		if batch.Total > total {
			total = batch.Total
		}
		hasMore = hasMore || batch.HasMore
	}
	if query.Refresh {
		status = CacheRefresh
	} else if hitCount > 0 && missCount > 0 {
		status = CachePartialHit
	} else if missCount > 0 {
		status = CacheMiss
	}

	batchStart := 0
	if len(ranges) > 0 {
		batchStart = ranges[0].Start
	}
	pageItems := SliceFileItems(items, batchStart, query.Page, query.PageSize)
	return BuildFileListResult(FileListResultOptions{
		List:       pageItems,
		Total:      total,
		TotalExact: capability.TotalExact,
		HasMore:    hasMore,
		Page:       query.Page,
		PageSize:   query.PageSize,
		SortBy:     sortBy,
		SortOrder:  sortOrder,
		Cache: CacheMeta{
			Status:     status,
			BatchStart: batchStart,
			BatchSize:  capability.BatchSize,
			CachedAt:   firstBatch.CachedAt,
			ExpiresAt:  firstBatch.ExpiresAt,
		},
	}), nil
}

func fetchNetFileBatch(
	ctx context.Context,
	account *models.Account,
	parentID string,
	start, size int,
	sortBy, sortOrder string,
	refresh bool,
	foldersFirst *bool,
) (Batch, error) {
	switch account.SourceType {
	case models.SourceType115:
		return fetch115NetFileBatch(ctx, account, parentID, start, size, sortBy, sortOrder, foldersFirst)
	case models.SourceTypeBaiduPan:
		return fetchBaiduNetFileBatch(ctx, account, parentID, start, size, sortBy, sortOrder)
	case models.SourceTypeOpenList:
		return fetchOpenListNetFileBatch(ctx, account, parentID, start, size, refresh)
	default:
		return Batch{}, fmt.Errorf("未知的网盘类型")
	}
}

func fetch115NetFileBatch(
	ctx context.Context,
	account *models.Account,
	parentID string,
	start, size int,
	sortBy, sortOrder string,
	foldersFirst *bool,
) (Batch, error) {
	if parentID == "" {
		parentID = "0"
	}
	options := v115open.FileListOptions{}
	if sortBy != "" {
		var err error
		options, err = browse115Options(sortBy, sortOrder, foldersFirst)
		if err != nil {
			return Batch{}, err
		}
	}
	// 两个入口均读取当前层全部类型，没有筛选条件，不需要 stdir。
	resp, err := clients.Get115Client(account).GetFsListWithOptions(ctx, parentID, true, false, true, start, size, options)
	if err != nil {
		return Batch{}, err
	}
	if err := validate115BrowseBatch(resp, start); err != nil {
		return Batch{}, err
	}
	return Batch{
		Raw115: resp, Total: int64(resp.Count), TotalExact: true,
		HasMore: start+len(resp.Data) < resp.Count,
	}, nil
}

func validate115BrowseBatch(resp *v115open.FileListResp, start int) error {
	if resp == nil || !resp.State || resp.Count < 0 {
		return fmt.Errorf("115 目录列表响应无效")
	}
	if len(resp.Data) == 0 && start < resp.Count {
		return fmt.Errorf("115 目录列表未读取完整，请刷新重试")
	}
	if len(resp.Data) > 0 && (start > resp.Count || len(resp.Data) > resp.Count-start) {
		return fmt.Errorf("115 目录列表条目数超出总数，请刷新重试")
	}
	seen := make(map[string]struct{}, len(resp.Data))
	for _, item := range resp.Data {
		if _, exists := seen[item.FileId]; exists || item.FileId == "" {
			return fmt.Errorf("115 目录分页出现重复或无效条目，请刷新重试")
		}
		seen[item.FileId] = struct{}{}
		if item.FileCategory != v115open.TypeDir && item.FileCategory != v115open.TypeFile {
			return fmt.Errorf("115 目录分页包含无效条目类型，请刷新重试")
		}
	}
	return nil
}

func fetchBaiduNetFileBatch(ctx context.Context, account *models.Account, parentID string, start int, size int, sortBy string, sortOrder string) (Batch, error) {
	if parentID == "" {
		parentID = "/"
	}
	order, desc, err := mapBaiduSort(sortBy, sortOrder)
	if err != nil {
		return Batch{}, err
	}
	client := clients.GetBaiDuPanClient(account)
	fileList, err := client.GetFileListWithOptions(ctx, parentID, 0, 1, int32(start), int32(size), baidupan.FileListOptions{Order: order, Desc: &desc})
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("获取百度网盘文件列表失败：父目录=%s，错误=%v", parentID, err)
		}
		return Batch{}, err
	}
	items := make([]*FileItem, 0, len(fileList))
	for _, item := range fileList {
		if item == nil {
			continue
		}
		sizeBytes, err := baidupan.SafeFileSize(item.Size)
		if err != nil {
			return Batch{}, err
		}
		modifiedAt, err := baidupan.SafeUnixSecondsToMilli(item.ServerMtime)
		if err != nil {
			return Batch{}, err
		}
		name := item.ServerFilename
		if name == "" {
			name = filepath.Base(item.Path)
		}
		items = append(items, &FileItem{
			Id:          item.Path,
			IsDirectory: item.IsDir == 1,
			Name:        name,
			Size:        sizeBytes,
			ModifiedAt:  modifiedAt,
		})
	}
	total, hasMore := BuildBaiduSyntheticTotal(start, len(fileList), size)
	return Batch{
		Items:      items,
		Total:      total,
		TotalExact: false,
		HasMore:    hasMore,
	}, nil
}

func fetchOpenListNetFileBatch(ctx context.Context, account *models.Account, parentPath string, start int, size int, refresh bool) (Batch, error) {
	parentPath = NormalizeOpenListPath(parentPath)
	if parentPath == "" {
		parentPath = "/"
	}
	client := clients.GetOpenListClient(account)
	const perPage = 100
	firstPage := start/perPage + 1
	maxPages := size / perPage
	if size%perPage != 0 {
		maxPages++
	}
	items := make([]*FileItem, 0, size)
	total := int64(0)
	for i := 0; i < maxPages; i++ {
		resp, err := client.FileListWithRefresh(ctx, parentPath, firstPage+i, perPage, refresh && i == 0)
		if err != nil {
			return Batch{}, err
		}
		if resp.Total > 0 || total == 0 {
			total = resp.Total
		}
		if len(resp.Content) == 0 {
			break
		}
		for _, item := range resp.Content {
			modifiedAt := int64(0)
			if parsedAt, parseErr := helpers.ParseRFC3339UnixMilli(item.Modified); parseErr == nil {
				modifiedAt = parsedAt
			}
			items = append(items, &FileItem{
				Id:          JoinOpenListPath(parentPath, item.Name),
				IsDirectory: item.IsDir,
				Name:        item.Name,
				Size:        item.Size,
				ModifiedAt:  modifiedAt,
			})
		}
		if len(items) >= size || int64(start+len(items)) >= total {
			break
		}
	}
	return Batch{
		Items:      items,
		Total:      total,
		TotalExact: true,
		HasMore:    int64(start+len(items)) < total,
	}, nil
}
