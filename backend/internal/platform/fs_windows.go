//go:build windows

package platform

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// LinkUnsupported 判断 Windows 硬链接错误是否源于底层文件系统不支持硬链接。
func LinkUnsupported(_ string, err error) bool {
	return errors.Is(err, windows.ERROR_NOT_SUPPORTED) || errors.Is(err, windows.ERROR_INVALID_FUNCTION)
}

// RenameNoReplace 使用 MoveFileExW(flags=0) 同卷原子重命名，不覆盖已有目标也不跨卷复制。
func RenameNoReplace(source, target string) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(from, to, 0); err != nil {
		return &os.LinkError{Op: "rename_noreplace", Old: source, New: target, Err: err}
	}
	return nil
}
