//go:build !windows

package mediautil

import (
	"os/exec"
	"syscall"
)

type ffprobeProcessCleanup struct{}

func prepareFFprobeProcess(cmd *exec.Cmd) *ffprobeProcessCleanup {
	if cmd == nil {
		return &ffprobeProcessCleanup{}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// 终止整个进程组，回收经由包装脚本派生的孙进程，避免其继续持有输出管道。
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return &ffprobeProcessCleanup{}
}

func (*ffprobeProcessCleanup) attach(*exec.Cmd) {}

func (*ffprobeProcessCleanup) close() {}
