//go:build !windows

package syncscope

// ResolveLocalPath 解析本地符号链接；未创建的部分按最近已有父目录定位。
func ResolveLocalPath(local string) (string, error) {
	return resolveLocalPathDefault(local)
}
