package browser

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"qmediasync/internal/helpers"
	"qmediasync/internal/platform"
)

var listLogicalDrivesContext = platform.ListLogicalDrivesContext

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
			return FnOSLocalPaths(), nil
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
	if _, err := os.Stat(parentID); err != nil {
		return "", fmt.Errorf("读取父目录失败：%w", err)
	}
	newDir := filepath.Join(parentID, folderName)
	if err := os.Mkdir(newDir, 0o755); err != nil {
		return "", fmt.Errorf("创建目录失败：%s，错误：%w", newDir, err)
	}
	return filepath.ToSlash(newDir), nil
}
