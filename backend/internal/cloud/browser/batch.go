package browser

import (
	"fmt"
	pathpkg "path"
	"strings"

	"qmediasync/internal/cloud/baidupan"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

// SourceCapability 描述指定网盘来源单次批拉取的容量和总数精确度。
type SourceCapability struct {
	BatchSize  int
	TotalExact bool
}

// BatchRange 描述覆盖前端分页窗口所需的单个上游拉取区间。
type BatchRange struct {
	Start int
	Size  int
}

func (b Batch) fileItems() []*FileItem {
	if b.Raw115 == nil {
		return b.Items
	}
	items := make([]*FileItem, 0, len(b.Raw115.Data))
	for _, item := range b.Raw115.Data {
		items = append(items, &FileItem{
			Id: item.FileId, IsDirectory: item.FileCategory == v115open.TypeDir,
			Name: item.FileName, Size: item.FileSize,
			ModifiedAt: helpers.UnixSecondsToMillis(max(item.ModifiedAt(), 0)),
		})
	}
	return items
}

// GetSourceCapability 校验排序能力并返回对应来源的批次拉取规格。
func GetSourceCapability(sourceType models.SourceType, sortBy string, sortOrder string) (SourceCapability, error) {
	if err := ValidateSort(sourceType, "files", sortBy, sortOrder, nil); err != nil {
		return SourceCapability{}, err
	}
	switch sourceType {
	case models.SourceType115:
		return SourceCapability{BatchSize: 1000, TotalExact: true}, nil
	case models.SourceTypeBaiduPan:
		return SourceCapability{BatchSize: 1000, TotalExact: false}, nil
	case models.SourceTypeOpenList:
		return SourceCapability{BatchSize: 500, TotalExact: true}, nil
	default:
		return SourceCapability{}, fmt.Errorf("未知的网盘类型")
	}
}

// ComputeBatchRanges 计算满足指定 UI 分页范围所需的对齐上游批次区间。
func ComputeBatchRanges(page int, pageSize int, batchSize int) []BatchRange {
	if page < 1 || pageSize < 1 || batchSize < 1 {
		return nil
	}
	uiStart := (page - 1) * pageSize
	uiEnd := uiStart + pageSize
	firstBatchStart := (uiStart / batchSize) * batchSize
	ranges := make([]BatchRange, 0, 2)
	for start := firstBatchStart; start < uiEnd; start += batchSize {
		ranges = append(ranges, BatchRange{Start: start, Size: batchSize})
	}
	return ranges
}

// NormalizeCachePath 将不同来源的目录标识归一为稳定的缓存路径键。
func NormalizeCachePath(sourceType models.SourceType, value string) string {
	switch sourceType {
	case models.SourceType115:
		value = strings.TrimSpace(value)
		if value == "" {
			return "0"
		}
		return value
	case models.SourceTypeBaiduPan, models.SourceTypeOpenList:
		value = NormalizeOpenListPath(value)
		if value == "" {
			return "/"
		}
		return value
	default:
		return strings.TrimSpace(value)
	}
}

// NormalizeOpenListPath 将 OpenList 或百度网盘路径规范为前导斜杠且无尾斜杠形式，同时保留名称空白。
func NormalizeOpenListPath(value string) string {
	value = strings.ReplaceAll(value, "\\", "/")
	if value == "" {
		return ""
	}
	if !strings.HasPrefix(value, "/") {
		value = "/" + value
	}
	if value != "/" {
		value = strings.TrimRight(value, "/")
		if value == "" {
			return "/"
		}
	}
	return value
}

// JoinOpenListPath 在规范化父路径后安全拼接子条目名称。
func JoinOpenListPath(parentPath string, name string) string {
	parentPath = NormalizeOpenListPath(parentPath)
	if parentPath == "" {
		parentPath = "/"
	}
	return pathpkg.Join(parentPath, name)
}

// BuildOpenListRemoveTarget 把单个 OpenList 文件 ID 拆分为父目录和文件名。
func BuildOpenListRemoveTarget(parentID string, fileID string) (string, []string, error) {
	return SplitOpenListFileIDs(parentID, []string{fileID})
}

func hasDotPathSegment(normalized string) bool {
	for segment := range strings.SplitSeq(normalized, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

// SplitOpenListFileIDs 把同一父目录下的完整路径文件 ID 拆分为父目录和文件名列表。
func SplitOpenListFileIDs(parentID string, fileIDs []string) (string, []string, error) {
	if hasDotPathSegment(strings.ReplaceAll(parentID, "\\", "/")) {
		return "", nil, fmt.Errorf("OpenList 父目录路径无效")
	}
	parentID = NormalizeOpenListPath(parentID)
	dir := parentID
	names := make([]string, 0, len(fileIDs))
	for _, fileID := range fileIDs {
		if hasDotPathSegment(strings.ReplaceAll(fileID, "\\", "/")) {
			return "", nil, fmt.Errorf("OpenList 操作目标路径无效")
		}
		fileID = NormalizeOpenListPath(fileID)
		name := pathpkg.Base(fileID)
		if name == "" || name == "." || name == ".." || name == "/" {
			return "", nil, fmt.Errorf("OpenList 操作目标名称无效")
		}
		if dir == "" || dir == "." {
			dir = pathpkg.Dir(fileID)
		}
		if pathpkg.Dir(fileID) != dir {
			return "", nil, fmt.Errorf("OpenList 操作的文件必须位于同一父目录，且与 parent_id 一致")
		}
		names = append(names, name)
	}
	if dir == "." || dir == "" {
		dir = "/"
	}
	return dir, names, nil
}

func normalizeRemoteTargetDir(targetParentID string) (string, error) {
	if strings.TrimSpace(targetParentID) == "" {
		return "", validation.New("target_parent_id", "目标目录不能为空")
	}
	dest := strings.ReplaceAll(targetParentID, "\\", "/")
	if hasDotPathSegment(dest) {
		return "", validation.New("target_parent_id", "目标目录路径无效")
	}
	if !strings.HasPrefix(dest, "/") {
		dest = "/" + dest
	}
	return pathpkg.Clean(dest), nil
}

// BuildBaiduTransferItems 构造百度网盘批量移动或复制条目，先规范化分隔符再提取原文件名，拒绝空路径、根目录及 . / .. 路径段。
func BuildBaiduTransferItems(fileIDs []string, targetParentID string) ([]baidupan.MoveOrCopyItem, error) {
	if len(fileIDs) == 0 {
		return nil, validation.New("file_ids", "不能为空")
	}
	dest, err := normalizeRemoteTargetDir(targetParentID)
	if err != nil {
		return nil, err
	}

	items := make([]baidupan.MoveOrCopyItem, 0, len(fileIDs))
	for _, fileID := range fileIDs {
		if strings.TrimSpace(fileID) == "" {
			return nil, validation.New("file_ids", "包含无效的文件 ID")
		}
		source := strings.ReplaceAll(fileID, "\\", "/")
		if hasDotPathSegment(source) {
			return nil, validation.New("file_ids", "包含无效的文件 ID")
		}
		if !strings.HasPrefix(source, "/") {
			source = "/" + source
		}
		source = pathpkg.Clean(source)
		if source == "/" {
			return nil, validation.New("file_ids", "包含无效的文件 ID")
		}
		newName := pathpkg.Base(source)
		if newName == "" || newName == "." || newName == ".." || newName == "/" || strings.ContainsAny(newName, "/\\") {
			return nil, validation.New("file_ids", "包含无效的文件名")
		}
		items = append(items, baidupan.MoveOrCopyItem{
			Path:    source,
			Dest:    dest,
			NewName: newName,
		})
	}
	return items, nil
}

// NormalizeFileIDs 仅裁剪 115 数字 ID 的空白，并按原始顺序去重；路径型 ID 保留原始空白。
func NormalizeFileIDs(fileIDs []string, sourceType models.SourceType) []string {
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

// Check115FileOperationResult 校验 115 文件写操作的布尔状态与错误。
func Check115FileOperationResult(ok bool, err error) error {
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("115 未确认操作成功")
	}
	return nil
}

// InvalidatePath 失效指定账号与父目录路径对应的全部浏览缓存。
func InvalidatePath(sourceType models.SourceType, accountID uint, parentID string) {
	if accountID == 0 {
		return
	}
	DefaultCache().InvalidatePath(string(sourceType), accountID, NormalizeCachePath(sourceType, parentID))
}

// InvalidateDeletedPath 失效删除目标所在的父目录及其自身路径子树缓存。
func InvalidateDeletedPath(sourceType models.SourceType, accountID uint, parentID string, fileID string) {
	if accountID == 0 {
		return
	}
	if sourceType == models.SourceTypeBaiduPan || sourceType == models.SourceTypeOpenList {
		parentID = pathpkg.Dir(NormalizeCachePath(sourceType, fileID))
	}
	sourceTypeText := string(sourceType)
	cache := DefaultCache()
	cache.InvalidatePath(sourceTypeText, accountID, NormalizeCachePath(sourceType, parentID))
	cache.InvalidatePathTree(sourceTypeText, accountID, NormalizeCachePath(sourceType, fileID))
}

// InvalidateChangedPaths 清理路径型网盘变更条目的父目录与子树；115 使用稳定数字 ID。
func InvalidateChangedPaths(sourceType models.SourceType, accountID uint, paths ...string) {
	if sourceType != models.SourceTypeBaiduPan && sourceType != models.SourceTypeOpenList {
		return
	}
	for _, value := range paths {
		InvalidateDeletedPath(sourceType, accountID, "", value)
	}
}

// BuildBaiduSyntheticTotal 为不返回总数的百度网盘分页计算合成总数与是否还有下一页。
func BuildBaiduSyntheticTotal(batchStart int, itemCount int, batchSize int) (int64, bool) {
	if itemCount >= batchSize {
		return int64(batchStart + itemCount + 1), true
	}
	return int64(batchStart + itemCount), false
}

// FileListResultOptions 描述组装分页响应结构时的输入参数。
type FileListResultOptions struct {
	List       []*FileItem
	Total      int64
	TotalExact bool
	HasMore    bool
	Page       int
	PageSize   int
	SortBy     string
	SortOrder  string
	Cache      CacheMeta
}

// SliceFileItems 从已加载的批次条目切片中截取当前 UI 页窗口。
func SliceFileItems(items []*FileItem, baseStart int, page int, pageSize int) []*FileItem {
	if page < 1 || pageSize < 1 {
		return []*FileItem{}
	}
	start := max((page-1)*pageSize-baseStart, 0)
	if start >= len(items) {
		return []*FileItem{}
	}
	end := min(start+pageSize, len(items))
	return items[start:end]
}

// BuildFileListResult 组装标准网盘文件分页结果并用已加载条数兜底总数。
func BuildFileListResult(options FileListResultOptions) FileListResult {
	if options.Page < 1 {
		options.Page = 1
	}
	if options.PageSize < 1 {
		options.PageSize = len(options.List)
	}
	loadedTotal := int64((options.Page-1)*options.PageSize + len(options.List))
	total := max(options.Total, loadedTotal)
	return FileListResult{
		List:       options.List,
		Total:      total,
		TotalExact: options.TotalExact,
		HasMore:    options.HasMore,
		Page:       options.Page,
		PageSize:   options.PageSize,
		SortBy:     options.SortBy,
		SortOrder:  options.SortOrder,
		Cache:      options.Cache,
	}
}
