//go:build !windows

package platform

import "context"

// ListLogicalDrives 在非 Windows 平台返回根目录切片。
func ListLogicalDrives() ([]string, error) {
	return []string{"/"}, nil
}

// ListLogicalDrivesContext 在非 Windows 平台校验上下文后返回根目录切片。
func ListLogicalDrivesContext(ctx context.Context) ([]string, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return []string{"/"}, nil
}
