package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/platform"
)

// ErrFnOSPathNotAllowed 表示飞牛环境下目标目录超出了已授权的本地路径范围。
var ErrFnOSPathNotAllowed = errors.New("目标目录不在飞牛已授权的本地路径范围内")

var (
	listLogicalDrivesContext = platform.ListLogicalDrivesContext
	fnOSLocalPaths           = FnOSLocalPaths
)

// ListLocalDirs 获取本地目录列表；parentPath 为空时，Windows 返回盘符列表，飞牛返回已授权目录，其他系统返回根目录子目录。
func ListLocalDirs(ctx context.Context, parentPath string) ([]DirEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	pathes := make([]DirEntry, 0)
	if parentPath == "" {
		if runtime.GOOS == "windows" {
			// 获取盘符列表，限制异常磁盘驱动导致的等待时间。
			driveCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			drives, err := listLogicalDrivesContext(driveCtx)
			if err != nil {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Errorf("获取盘符失败：%v", err)
				}
				return nil, err
			}
			for _, drive := range drives {
				name := strings.TrimRight(drive, "\\")
				root := name + "\\"
				if name == "" {
					name = drive
					root = drive
				}
				pathes = append(pathes, DirEntry{
					Id:   root,
					Name: name,
					Path: root,
				})
			}
			return pathes, nil
		}
		if helpers.IsFnOS {
			return fnOSLocalPaths(), nil
		}
		drives, err := listLogicalDrivesContext(ctx)
		if err != nil {
			return nil, err
		}
		if len(drives) > 0 && drives[0] != "" {
			parentPath = drives[0]
		} else {
			parentPath = "/"
		}
	} else {
		if err := ensureFnOSPathAllowed(parentPath); err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(parentPath)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			fullPath := filepath.ToSlash(filepath.Join(parentPath, entry.Name()))
			directory := DirEntry{Id: fullPath, Name: entry.Name(), Path: fullPath}
			if info, infoErr := entry.Info(); infoErr == nil {
				modified := info.ModTime().UTC().UnixMilli()
				directory.ModifiedTime = &modified
			}
			pathes = append(pathes, directory)
		}
	}
	return pathes, nil
}

// FnOSLocalPaths 返回飞牛环境下已授权的本地目录列表。
func FnOSLocalPaths() []DirEntry {
	pathes := make([]DirEntry, 0)
	accessiblePaths, sharePaths := helpers.FNPathesSnapshot(
		os.Getenv("TRIM_DATA_ACCESSIBLE_PATHS"),
		os.Getenv("TRIM_DATA_SHARE_PATHS"),
	)
	if helpers.AppLogger != nil {
		helpers.AppLogger.Debugf("AccessiblePathes：%s", accessiblePaths)
		helpers.AppLogger.Debugf("SharePathes：%s", sharePaths)
	}
	if accessiblePaths != "" || sharePaths != "" {
		combined := accessiblePaths
		if sharePaths != "" {
			if combined != "" {
				combined += ":" + sharePaths
			} else {
				combined = sharePaths
			}
		}
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("合并后有权限访问的目录为：%s", combined)
		}
		for path := range strings.SplitSeq(combined, ":") {
			path = strings.TrimSpace(path)
			if path == "" {
				continue
			}
			pathes = append(pathes, DirEntry{
				Id:   path,
				Name: path,
				Path: path,
			})
		}
	}
	return pathes
}

func makeLocalDir(parentID string, folderName string) (string, error) {
	if err := ensureFnOSPathAllowed(parentID); err != nil {
		return "", err
	}
	if _, err := os.Stat(parentID); err != nil {
		return "", fmt.Errorf("读取父目录失败：%w", err)
	}
	newDir := filepath.Join(parentID, folderName)
	if err := ensureFnOSPathAllowed(newDir); err != nil {
		return "", err
	}
	if err := os.Mkdir(newDir, 0o755); err != nil {
		return "", fmt.Errorf("创建目录失败：%s，错误：%w", newDir, err)
	}
	return filepath.ToSlash(newDir), nil
}

func ensureFnOSPathAllowed(targetPath string) error {
	if !helpers.IsFnOS {
		return nil
	}
	allowed := fnOSLocalPaths()
	if len(allowed) == 0 {
		return ErrFnOSPathNotAllowed
	}
	trimmed := strings.TrimSpace(targetPath)
	if trimmed == "" {
		return ErrFnOSPathNotAllowed
	}
	canonicalTarget, err := canonicalizeLocalPath(trimmed)
	if err != nil {
		return fmt.Errorf("%w：%w", ErrFnOSPathNotAllowed, err)
	}
	for _, entry := range allowed {
		root := strings.TrimSpace(entry.Path)
		if root == "" {
			continue
		}
		canonicalRoot, rootErr := canonicalizeLocalPath(root)
		if rootErr != nil {
			continue
		}
		if isLocalPathWithinRoot(canonicalTarget, canonicalRoot) {
			return nil
		}
	}
	return ErrFnOSPathNotAllowed
}

func canonicalizeLocalPath(p string) (string, error) {
	abs, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err == nil {
		return filepath.Clean(resolved), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		resolvedParent, parentErr := filepath.EvalSymlinks(cur)
		if parentErr == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolvedParent)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
		if !errors.Is(parentErr, os.ErrNotExist) {
			return "", parentErr
		}
	}
}

func isLocalPathWithinRoot(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}
