//go:build windows

package platform

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	defaultLogicalDrivesTimeout = 10 * time.Second
	semFailCriticalErrors       = 0x0001
)

var procSetThreadErrorMode = modKernel32.NewProc("SetThreadErrorMode")

// ListLogicalDrives 返回当前 Windows 系统中可访问的逻辑驱动器根路径（如 C:\、D:\）。
func ListLogicalDrives() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultLogicalDrivesTimeout)
	defer cancel()
	return ListLogicalDrivesContext(ctx)
}

// ListLogicalDrivesContext 在指定上下文超时控制下枚举并校验可访问的逻辑驱动器。
func ListLogicalDrivesContext(ctx context.Context) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, fmt.Errorf("枚举逻辑驱动器失败：%w", err)
	}
	candidates := parseDriveBitmask(mask)
	if len(candidates) == 0 {
		return []string{}, nil
	}

	accessible := make([]bool, len(candidates))
	var slowIndices []int

	for i, root := range candidates {
		rootPtr, err := windows.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		driveType := windows.GetDriveType(rootPtr)
		switch driveType {
		case windows.DRIVE_UNKNOWN, windows.DRIVE_NO_ROOT_DIR:
			continue
		case windows.DRIVE_FIXED, windows.DRIVE_RAMDISK:
			accessible[i] = isDriveRootAccessible(root)
		case windows.DRIVE_REMOVABLE, windows.DRIVE_REMOTE, windows.DRIVE_CDROM:
			slowIndices = append(slowIndices, i)
		}
	}

	if len(slowIndices) > 0 {
		type probeResult struct {
			index int
			ok    bool
		}
		results := make(chan probeResult, len(slowIndices))
		var wg sync.WaitGroup
		for _, idx := range slowIndices {
			root := candidates[idx]
			wg.Go(func() {
				results <- probeResult{
					index: idx,
					ok:    isDriveRootAccessible(root),
				}
			})
		}

		remaining := len(slowIndices)
		for remaining > 0 {
			select {
			case res := <-results:
				accessible[res.index] = res.ok
				remaining--
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		wg.Wait()
	}

	drives := make([]string, 0, len(candidates))
	for i, root := range candidates {
		if accessible[i] {
			drives = append(drives, root)
		}
	}
	return drives, nil
}

// isDriveRootAccessible 使用线程级 SEM_FAILCRITICALERRORS 静默探测盘符根目录是否可访问，避免空光驱弹窗。
func isDriveRootAccessible(root string) bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var oldMode uint32
	if procSetThreadErrorMode.Find() == nil {
		ret, _, _ := procSetThreadErrorMode.Call(
			uintptr(semFailCriticalErrors),
			uintptr(unsafe.Pointer(&oldMode)),
		)
		if ret != 0 {
			defer func() {
				_, _, _ = procSetThreadErrorMode.Call(uintptr(oldMode), 0)
			}()
		}
	}

	rootPtr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return false
	}
	attrs, err := windows.GetFileAttributes(rootPtr)
	if err != nil {
		return false
	}
	return attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0
}
