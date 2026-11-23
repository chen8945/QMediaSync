package syncscope

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// ResolveLocalPath 解析本地符号链接；未创建的部分按最近已有父目录定位。
func ResolveLocalPath(original string) (string, error) {
	local := original
	preservePrefix := strings.HasPrefix(local, `\\?\`)
	if preservePrefix && filepath.IsAbs(local) {
		// GetFullPathName 会裁掉末尾点和空格，显式前缀的绝对路径只做词法清理。
		local = filepath.Clean(local)
	} else {
		var err error
		local, err = filepath.Abs(local)
		if err != nil {
			return "", err
		}
	}
	tail := ""
	for {
		openPath := local
		if len(openPath) >= 248 && !strings.HasPrefix(openPath, `\\?\`) && !strings.HasPrefix(openPath, `\\.\`) {
			if strings.HasPrefix(openPath, `\\`) {
				openPath = `\\?\UNC\` + openPath[2:]
			} else {
				openPath = `\\?\` + openPath
			}
		}
		name, err := windows.UTF16PtrFromString(openPath)
		if err != nil {
			return "", err
		}
		// 一个句柄取得真实路径，避免 EvalSymlinks 对每级祖先重复 Lstat 和 FindFirstFile。
		handle, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err == nil {
			if tail != "" {
				var info windows.ByHandleFileInformation
				if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
					windows.CloseHandle(handle)
					return resolveLocalPathDefault(original)
				}
				if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
					windows.CloseHandle(handle)
					return "", &os.PathError{Op: "resolve", Path: original, Err: windows.ERROR_DIRECTORY}
				}
			}
			resolved, err := windowsFinalPath(handle, preservePrefix)
			windows.CloseHandle(handle)
			if err != nil {
				// 兼容不支持句柄路径查询的文件系统，沿用原有解析能力。
				return resolveLocalPathDefault(original)
			}
			return filepath.Join(resolved, tail), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return resolveLocalPathDefault(original)
		}
		if _, statErr := os.Lstat(local); !errors.Is(statErr, os.ErrNotExist) {
			return resolveLocalPathDefault(original)
		}
		parent := filepath.Dir(local)
		if parent == local {
			return resolveLocalPathDefault(original)
		}
		tail = filepath.Join(filepath.Base(local), tail)
		local = parent
	}
}

func windowsFinalPath(handle windows.Handle, preservePrefix bool) (string, error) {
	buffer := make([]uint16, 512)
	for {
		n, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
		if err != nil {
			return "", err
		}
		if n < uint32(len(buffer)) {
			break
		}
		buffer = make([]uint16, n+1)
	}
	resolved := windows.UTF16ToString(buffer)
	// 显式前缀和含末尾点／空格的链接目标都须保留前缀，避免再次解析改变位置。
	if preservePrefix || strings.HasSuffix(resolved, ".") || strings.HasSuffix(resolved, " ") ||
		strings.Contains(resolved, `.\`) || strings.Contains(resolved, ` \`) {
		return resolved, nil
	}
	if strings.HasPrefix(resolved, `\\?\UNC\`) {
		return `\\` + resolved[8:], nil
	}
	if strings.HasPrefix(resolved, `\\?\`) && len(resolved) > 6 && resolved[5] == ':' {
		return resolved[4:], nil
	}
	return resolved, nil
}
