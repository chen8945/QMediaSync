//go:build windows

package platform

import (
	"os"

	"golang.org/x/sys/windows"
)

// LockFileExclusive 对文件施加非阻塞排他文件锁（Windows LockFileEx）。
func LockFileExclusive(file *os.File) error {
	return windows.LockFileEx(
		windows.Handle(file.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0,
		1,
		0,
		&windows.Overlapped{},
	)
}
