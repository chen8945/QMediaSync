package browser

import (
	"context"
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"

	"qmediasync/internal/cloud/clients"
	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

// CreateDir 在本地或网盘创建目录并在成功后清理父目录浏览缓存。
func CreateDir(ctx context.Context, input CreateDirInput) (DirEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if input.SourceType != models.SourceTypeLocal {
		if input.Account == nil {
			return DirEntry{}, fmt.Errorf("账号不能为空")
		}
		if input.Account.SourceType != input.SourceType {
			return DirEntry{}, validation.New("source_type", "账号与来源类型不匹配")
		}
	}

	var (
		pathID    string
		rootParts []cloudtypes.PathSegment
		err       error
	)
	switch input.SourceType {
	case models.SourceTypeLocal:
		pathID, err = makeLocalDir(input.ParentID, input.Name)
	case models.SourceTypeOpenList:
		pathID, err = makeOpenListDir(ctx, input.ParentID, input.Name, input.Account)
	case models.SourceType115:
		pathID, rootParts, err = make115Dir(ctx, input.ParentID, input.ParentPath, input.Name, input.Account)
	case models.SourceTypeBaiduPan:
		pathID, err = makeBaiduPanDir(ctx, input.ParentID, input.Name, input.Account)
	default:
		return DirEntry{}, ErrUnsupportedSourceType
	}
	if err != nil {
		return DirEntry{}, err
	}
	if input.SourceType != models.SourceTypeLocal {
		InvalidatePath(input.SourceType, input.Account.ID, input.ParentID)
	}
	entryPath := pathpkg.Join(input.ParentPath, input.Name)
	if input.SourceType == models.SourceTypeLocal {
		entryPath = filepath.ToSlash(filepath.Join(input.ParentPath, input.Name))
	}
	dirEntry := DirEntry{
		Id:   pathID,
		Name: input.Name,
		Path: entryPath,
	}
	if len(rootParts) > 0 {
		if err := set115DirectoryParts(&dirEntry, rootParts); err != nil {
			return DirEntry{}, &CreatedDirPathError{Err: err}
		}
	}
	return dirEntry, nil
}

func makeOpenListDir(ctx context.Context, parentID string, folderName string, account *models.Account) (string, error) {
	if parentID == "" {
		parentID = "/"
	}
	client := clients.GetOpenListClient(account)
	if _, err := client.FileDetailContext(ctx, parentID); err != nil {
		return "", fmt.Errorf("获取 OpenList 目录详情失败，目录可能不存在：%w", err)
	}
	newDir := pathpkg.Join(parentID, folderName)
	if err := client.MkdirContext(ctx, newDir); err != nil {
		return "", fmt.Errorf("创建 OpenList 目录失败：%s，错误：%w", newDir, err)
	}
	return newDir, nil
}

func make115Dir(ctx context.Context, parentID, parentPath, folderName string, account *models.Account) (string, []cloudtypes.PathSegment, error) {
	if parentID == "" {
		parentID = "0"
	}
	client := clients.Get115Client(account)
	var parts []cloudtypes.PathSegment
	if parentID != "0" {
		detail, err := client.GetFsDetailByCid(ctx, parentID)
		if err != nil {
			return "", nil, fmt.Errorf("获取 115 目录详情失败，目录可能不存在：%w", err)
		}
		parts = append(detail.Paths, cloudtypes.PathSegment{FileId: detail.FileId, Name: detail.FileName})
	}
	newDir := pathpkg.Join(parentPath, folderName)
	newPathID, err := client.MkDir(ctx, parentID, folderName)
	if err != nil {
		return "", nil, fmt.Errorf("创建 115 目录失败：%s，错误：%w", newDir, err)
	}
	return newPathID, append(parts, cloudtypes.PathSegment{FileId: newPathID, Name: folderName}), nil
}

func makeBaiduPanDir(ctx context.Context, parentID string, folderName string, account *models.Account) (string, error) {
	if parentID == "" {
		parentID = "/"
	}
	client := clients.GetBaiDuPanClient(account)
	exists, err := client.PathExists(ctx, parentID)
	if err != nil {
		return "", fmt.Errorf("获取百度网盘目录失败，目录可能不存在：%w", err)
	}
	if !exists {
		return "", fmt.Errorf("父目录 %s 不存在：%w", parentID, os.ErrNotExist)
	}
	newDir := pathpkg.Join(parentID, folderName)
	if err := client.Mkdir(ctx, newDir); err != nil {
		return "", fmt.Errorf("创建百度网盘目录失败：%s，错误：%w", newDir, err)
	}
	return newDir, nil
}

// DeleteDir 删除单个网盘目录或文件，成功后清理受影响的目录与子树缓存。
func DeleteDir(ctx context.Context, input DeleteDirInput) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if input.Account == nil {
		return fmt.Errorf("账号不能为空")
	}
	invalidateParentID := input.ParentID
	var err error
	switch input.Account.SourceType {
	case models.SourceType115:
		client := clients.Get115Client(input.Account)
		err = Check115FileOperationResult(client.Del(ctx, []string{input.FileID}, input.ParentID))
	case models.SourceTypeBaiduPan:
		client := clients.GetBaiDuPanClient(input.Account)
		err = client.Del(ctx, []string{input.FileID})
	case models.SourceTypeOpenList:
		client := clients.GetOpenListClient(input.Account)
		var names []string
		invalidateParentID, names, err = BuildOpenListRemoveTarget(input.ParentID, input.FileID)
		if err != nil {
			return validation.New("file_id", err.Error())
		}
		err = client.DelNoRetryContext(ctx, invalidateParentID, names)
	default:
		return ErrUnsupportedFileSystem
	}
	// 上游可能已部分删除目标，即使返回错误也应失效受影响缓存。
	InvalidateDeletedPath(input.Account.SourceType, input.Account.ID, invalidateParentID, input.FileID)
	return err
}

// DeleteFiles 批量删除网盘文件或目录，并在上游调用后无条件失效受影响缓存。
func DeleteFiles(ctx context.Context, input BatchDeleteInput) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if input.Account == nil {
		return fmt.Errorf("账号不能为空")
	}
	fileIDs := NormalizeFileIDs(input.FileIDs, input.Account.SourceType)
	invalidateParentID := input.ParentID
	var err error
	switch input.Account.SourceType {
	case models.SourceType115:
		client := clients.Get115Client(input.Account)
		err = Check115FileOperationResult(client.Del(ctx, fileIDs, input.ParentID))
	case models.SourceTypeBaiduPan:
		client := clients.GetBaiDuPanClient(input.Account)
		err = client.Del(ctx, fileIDs)
	case models.SourceTypeOpenList:
		client := clients.GetOpenListClient(input.Account)
		var names []string
		invalidateParentID, names, err = SplitOpenListFileIDs(input.ParentID, fileIDs)
		if err != nil {
			return validation.New("file_ids", err.Error())
		}
		err = client.DelNoRetryContext(ctx, invalidateParentID, names)
	default:
		return ErrUnsupportedFileSystem
	}
	// 上游可能已删除部分条目，即使返回错误也不能继续使用旧列表。
	for _, fileID := range fileIDs {
		InvalidateDeletedPath(input.Account.SourceType, input.Account.ID, invalidateParentID, fileID)
	}
	return err
}

// MoveFiles 批量移动网盘文件或目录，并在上游调用后失效源目录、目标目录及相关路径子树缓存。
func MoveFiles(ctx context.Context, input BatchTransferInput) (TransferResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if input.Account == nil {
		return TransferResult{}, fmt.Errorf("账号不能为空")
	}
	fileIDs := NormalizeFileIDs(input.FileIDs, input.Account.SourceType)
	var (
		taskIDs []string
		err     error
	)
	switch input.Account.SourceType {
	case models.SourceType115:
		client := clients.Get115Client(input.Account)
		err = Check115FileOperationResult(client.Move(ctx, fileIDs, strings.TrimSpace(input.TargetParentID)))
		cache := DefaultCache()
		for _, fileID := range fileIDs {
			cache.InvalidatePathTree(string(input.Account.SourceType), input.Account.ID, fileID)
		}
	case models.SourceTypeBaiduPan:
		client := clients.GetBaiDuPanClient(input.Account)
		err = client.MoveBatch(ctx, BuildBaiduTransferItems(fileIDs, input.TargetParentID))
	case models.SourceTypeOpenList:
		client := clients.GetOpenListClient(input.Account)
		srcDir, names, splitErr := SplitOpenListFileIDs(input.ParentID, fileIDs)
		if splitErr != nil {
			return TransferResult{}, validation.New("file_ids", splitErr.Error())
		}
		taskIDs, err = client.MoveWithTasksContext(ctx, srcDir, NormalizeOpenListPath(input.TargetParentID), names)
	default:
		return TransferResult{}, ErrUnsupportedFileSystem
	}
	InvalidatePath(input.Account.SourceType, input.Account.ID, input.ParentID)
	InvalidatePath(input.Account.SourceType, input.Account.ID, input.TargetParentID)
	for _, fileID := range fileIDs {
		targetPath := JoinOpenListPath(input.TargetParentID, pathpkg.Base(NormalizeOpenListPath(fileID)))
		InvalidateChangedPaths(input.Account.SourceType, input.Account.ID, fileID, targetPath)
	}
	if err != nil {
		return TransferResult{}, err
	}
	return TransferResult{TaskIDs: taskIDs}, nil
}

// CopyFiles 批量复制网盘文件或目录（同名冲突交由网盘服务端处理），并失效目标目录及相关子树缓存。
func CopyFiles(ctx context.Context, input BatchTransferInput) (TransferResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if input.Account == nil {
		return TransferResult{}, fmt.Errorf("账号不能为空")
	}
	fileIDs := NormalizeFileIDs(input.FileIDs, input.Account.SourceType)
	var (
		taskIDs []string
		err     error
	)
	switch input.Account.SourceType {
	case models.SourceType115:
		client := clients.Get115Client(input.Account)
		err = Check115FileOperationResult(client.Copy(ctx, fileIDs, strings.TrimSpace(input.TargetParentID), false))
	case models.SourceTypeBaiduPan:
		client := clients.GetBaiDuPanClient(input.Account)
		err = client.CopyBatch(ctx, BuildBaiduTransferItems(fileIDs, input.TargetParentID))
	case models.SourceTypeOpenList:
		client := clients.GetOpenListClient(input.Account)
		srcDir, names, splitErr := SplitOpenListFileIDs(input.ParentID, fileIDs)
		if splitErr != nil {
			return TransferResult{}, validation.New("file_ids", splitErr.Error())
		}
		taskIDs, err = client.CopyWithTasksContext(ctx, srcDir, NormalizeOpenListPath(input.TargetParentID), names)
	default:
		return TransferResult{}, ErrUnsupportedFileSystem
	}
	InvalidatePath(input.Account.SourceType, input.Account.ID, input.TargetParentID)
	for _, fileID := range fileIDs {
		targetPath := JoinOpenListPath(input.TargetParentID, pathpkg.Base(NormalizeOpenListPath(fileID)))
		InvalidateChangedPaths(input.Account.SourceType, input.Account.ID, targetPath)
	}
	if err != nil {
		return TransferResult{}, err
	}
	return TransferResult{TaskIDs: taskIDs}, nil
}

// RenameFile 重命名网盘文件或目录，并在上游调用后失效受影响的目录及路径子树缓存。
func RenameFile(ctx context.Context, input RenameInput) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if input.Account == nil {
		return fmt.Errorf("账号不能为空")
	}
	fileID := input.FileID
	if input.Account.SourceType == models.SourceType115 {
		fileID = strings.TrimSpace(fileID)
	}
	newName := strings.TrimSpace(input.NewName)
	var err error
	switch input.Account.SourceType {
	case models.SourceType115:
		client := clients.Get115Client(input.Account)
		err = Check115FileOperationResult(client.ReName(ctx, fileID, newName))
		DefaultCache().InvalidatePathTree(string(input.Account.SourceType), input.Account.ID, fileID)
	case models.SourceTypeBaiduPan:
		client := clients.GetBaiDuPanClient(input.Account)
		err = client.Rename(ctx, fileID, newName)
	case models.SourceTypeOpenList:
		client := clients.GetOpenListClient(input.Account)
		srcDir, names, splitErr := SplitOpenListFileIDs(input.ParentID, []string{fileID})
		if splitErr != nil {
			return validation.New("file_id", splitErr.Error())
		}
		err = client.RenameNoReplaceContext(ctx, JoinOpenListPath(srcDir, names[0]), newName)
	default:
		return ErrUnsupportedFileSystem
	}
	InvalidatePath(input.Account.SourceType, input.Account.ID, input.ParentID)
	newPath := JoinOpenListPath(pathpkg.Dir(NormalizeOpenListPath(fileID)), newName)
	InvalidateChangedPaths(input.Account.SourceType, input.Account.ID, fileID, newPath)
	return err
}
