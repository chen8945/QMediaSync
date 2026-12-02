//go:build !windows

package logging

import "os"

func openAppendLogFile(name string, mode os.FileMode) (*os.File, error) {
	return os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, mode)
}

// OpenReadFile 打开日志供流式读取，调用方拥有返回的句柄。
func OpenReadFile(name string) (*os.File, error) { return os.Open(name) }
