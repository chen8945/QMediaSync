package controllers

import (
	"context"

	"qmediasync/internal/proxy/playback"
)

// PlaybackPreloadSource 只接受适配器已验证来源、当前用户权限的稳定内部 STRM 地址。
// URL 的主机不会被访问；ForceDirect 对齐 Emby 自有取链接口的 force=1 语义。
type PlaybackPreloadSource struct {
	URL         string
	UA          string
	ForceDirect bool
}

// PlaybackPreloadAccount 从已授权的稳定内部地址提取账号提示，不执行 I/O 或代替授权校验。
func PlaybackPreloadAccount(rawURL string) playback.PreloadAccount {
	return activeDirectLinkService().PreloadAccount(rawURL)
}

// NewPlaybackPreload 不执行 I/O；回调统一委托给 playback.DirectLinkService 复用缓存与失效语义。
func NewPlaybackPreload(input PlaybackPreloadSource) (string, func(context.Context, *playback.PreloadTask) playback.PreloadResult, bool) {
	return activeDirectLinkService().NewPreload(input.URL, input.UA, input.ForceDirect)
}
