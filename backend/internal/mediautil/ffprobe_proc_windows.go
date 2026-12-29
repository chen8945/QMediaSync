//go:build windows

package mediautil

import (
	"os/exec"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

type ffprobeProcessCleanup struct {
	mu  sync.Mutex
	job windows.Handle
}

func prepareFFprobeProcess(cmd *exec.Cmd) *ffprobeProcessCleanup {
	cleanup := &ffprobeProcessCleanup{}
	if cmd == nil {
		return cleanup
	}
	cmd.Cancel = func() error {
		cleanup.terminateJob()
		if cmd.Process == nil {
			return nil
		}
		// 在结束直接子进程前先按父 PID 树清理已派生的孙进程（例如 Scoop shim 派生的真实 ffprobe.exe）。
		terminateProcessTreeWindows(uint32(cmd.Process.Pid))
		return cmd.Process.Kill()
	}
	return cleanup
}

func (c *ffprobeProcessCleanup) attach(cmd *exec.Cmd) {
	if c == nil || cmd == nil || cmd.Process == nil {
		return
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil || job == 0 {
		return
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return
	}
	defer windows.CloseHandle(proc)
	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		_ = windows.CloseHandle(job)
		return
	}
	c.mu.Lock()
	c.job = job
	c.mu.Unlock()
}

func (c *ffprobeProcessCleanup) terminateJob() {
	if c == nil {
		return
	}
	c.mu.Lock()
	job := c.job
	c.mu.Unlock()
	if job != 0 {
		_ = windows.TerminateJobObject(job, 1)
	}
}

func (c *ffprobeProcessCleanup) close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	job := c.job
	c.job = 0
	c.mu.Unlock()
	if job != 0 {
		_ = windows.CloseHandle(job)
	}
}

func terminateProcessTreeWindows(rootPID uint32) {
	if rootPID == 0 {
		return
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(snapshot)

	childrenByParent := make(map[uint32][]uint32)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snapshot, &entry); err != nil {
		return
	}
	for {
		if entry.ProcessID != 0 && entry.ProcessID != entry.ParentProcessID {
			childrenByParent[entry.ParentProcessID] = append(childrenByParent[entry.ParentProcessID], entry.ProcessID)
		}
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			break
		}
	}

	var descendants []uint32
	queue := []uint32{rootPID}
	seen := map[uint32]struct{}{rootPID: {}}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, child := range childrenByParent[cur] {
			if _, ok := seen[child]; ok {
				continue
			}
			seen[child] = struct{}{}
			descendants = append(descendants, child)
			queue = append(queue, child)
		}
	}
	// 自底向上终止孙进程与子进程，避免管道写端持续被后代进程占用。
	for i := len(descendants) - 1; i >= 0; i-- {
		proc, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, descendants[i])
		if err != nil {
			continue
		}
		_ = windows.TerminateProcess(proc, 1)
		_ = windows.CloseHandle(proc)
	}
}
