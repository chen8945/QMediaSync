package syncstrm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/syncscope"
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
			if stat.IsDir() {
				if !file.IsDir() {
					if d.s.IsExcludeName(file.Name()) || d.s.IsExcludePath(filePath) {
						continue
					}
					realTarget, cycle, cycleErr := hasLocalSymlinkDirCycle(d.s.SourcePath, parentPath, filePath)
					if cycleErr != nil {
						d.s.recordScanFailure(parentPath, fmt.Errorf("解析符号链接目录 %s 失败：%w", filePath, cycleErr))
						continue
					}
					if cycle {
						d.s.recordScanFailure(filePath, fmt.Errorf("检测到符号链接目录循环：%s -> %s", filePath, realTarget))
						continue
					}
				}
				fileItem.FileType = cloudtypes.TypeDir
				fileItem.IsVideo = false
				fileItem.IsMeta = false
			}
			fileItems = append(fileItems, &fileItem)
		}
	}
	return fileItems, nil
}

// canonicalLocalCycleKey 统一用于循环检测的路径比较键，剥离 Windows \\?\ 扩展前缀差异。
func canonicalLocalCycleKey(p string) string {
	return canonicalLocalCycleKeyForOS(p, runtime.GOOS == "windows")
}

func canonicalLocalCycleKeyForOS(p string, isWindows bool) string {
	if isWindows {
		if runtime.GOOS == "windows" {
			p = filepath.Clean(p)
		}
		key := helpers.WindowsPathKey(p)
		if strings.HasPrefix(key, "//?/unc/") {
			key = "//" + key[len("//?/unc/"):]
		} else if strings.HasPrefix(key, "//?/") {
			key = key[len("//?/"):]
		}
		if len(key) > 3 || (len(key) > 1 && key[1] != ':') {
			key = strings.TrimRight(key, "/")
		}
		return key
	}
	return filepath.ToSlash(filepath.Clean(p))
}

// hasLocalSymlinkDirCycle 检测指向目录的符号链接或目录联接是否指向自身或任意逻辑祖先的真实目录，
// 仅在 !entry.IsDir() && stat.IsDir() 时触发，普通目录零额外系统调用。
func hasLocalSymlinkDirCycle(sourceRoot, parentPath, filePath string) (string, bool, error) {
	realTarget, err := syncscope.ResolveLocalPath(filepath.Clean(filePath))
	if err != nil {
		return "", false, err
	}
	targetKey := canonicalLocalCycleKey(realTarget)
	rootKey := ""
	if sourceRoot != "" {
		rootKey = canonicalLocalCycleKey(sourceRoot)
	}
	// 保持原生路径分隔符与 Windows \\?\ 扩展前缀，避免 ResolveLocalPath 丢失尾空格/点保护。
	cur := filepath.Clean(parentPath)
	for {
		realCur, err := syncscope.ResolveLocalPath(cur)
		if err != nil {
			return "", false, err
		}
		curKey := canonicalLocalCycleKey(realCur)
		if pathWithin(targetKey, curKey) {
			return realTarget, true, nil
		}
		if rootKey != "" && canonicalLocalCycleKey(cur) == rootKey {
			break
		}
		next := filepath.Clean(filepath.Dir(cur))
		if next == cur {
			break
		}
		cur = next
	}
	return realTarget, false, nil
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
	if d.s != nil && d.s.SourcePath != "" {
		if err := ensureLocalSourcePathWithinRoot(d.s.SourcePath, targetPath); err != nil {
			return "", "", fmt.Errorf("拒绝在源根目录外创建目录：%w", err)
		}
	}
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

// ensureLocalSourcePathWithinRoot 校验本地源侧写删目标在解析符号链接后严格位于配置的源根目录内部，
// 允许目录软链用于只读扫描与 STRM 生成，但禁止经软链删除或回写源根目录之外的文件与目录。
func ensureLocalSourcePathWithinRoot(sourceRoot, targetPath string) error {
	if sourceRoot == "" || targetPath == "" {
		return errors.New("本地源根目录或目标路径为空")
	}
	if err := EnsureLocalPathWithinRoot(sourceRoot, targetPath); err != nil {
		return fmt.Errorf("本地源目标路径超出配置源根目录（可能经符号链接逃逸）：%s：%w", targetPath, err)
	}
	return nil
}

// 删除目录下的某些文件
func (d *localDriver) DeleteFile(ctx context.Context, parentId string, fileIds []string) error {
	var errs []error
	for _, fileId := range fileIds {
		if d.s != nil && d.s.SourcePath != "" {
			if err := ensureLocalSourcePathWithinRoot(d.s.SourcePath, fileId); err != nil {
				if d.s.Logger != nil {
					d.s.Logger.Warnf("拒绝删除源根目录外文件：%v", err)
				}
				errs = append(errs, err)
				continue
			}
		}
		if err := os.Remove(fileId); err != nil && !errors.Is(err, os.ErrNotExist) {
			if d.s != nil && d.s.Logger != nil {
				d.s.Logger.Errorf("删除文件 %s 失败，错误：%v", fileId, err)
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
