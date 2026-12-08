package emby

import (
	"context"

	"qmediasync/internal/models"
)

// EmbyDirectoryLocator 按原 ID 定位已知保护目录，排除同步根已移动进删除子树的情况。
// 仅提供读取，不赋予返回位置任何删除权限。
type EmbyDirectoryLocator interface {
	LocateDirectory(context.Context, string) (models.EmbyRemoteFile, error)
}
