//go:build !windows

package platform

import (
	"os"

	"golang.org/x/sys/unix"
)

// LockFileExclusive 对文件施加非阻塞排他文件锁（Unix flock）。
func LockFileExclusive(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
