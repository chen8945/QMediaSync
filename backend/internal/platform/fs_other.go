//go:build !linux && !windows

package platform

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
)

// LinkUnsupported 判断非 Linux/Windows 平台的硬链接错误是否源于能力不支持。
func LinkUnsupported(_ string, err error) bool {
	return errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOSYS)
}

// RenameNoReplace 在未实现原生非覆盖重命名的平台返回错误。
func RenameNoReplace(_, _ string) error {
	return fmt.Errorf("%s 平台未实现原生非覆盖重命名", runtime.GOOS)
}
