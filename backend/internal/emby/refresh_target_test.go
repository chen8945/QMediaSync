package emby

import (
	"testing"

	"qmediasync/internal/models"
)

func TestResolveTargetLibraryRemoteNilConfigDoesNotPanic(t *testing.T) {
	target := models.EmbyRefreshTarget{
		MediaServerType: models.MediaServerEmby,
		TargetType:      models.EmbyRefreshTargetTypeItem,
		ItemID:          "item-1",
	}

	if got := ResolveTargetLibraryRemoteContext(t.Context(), target, nil); got.Resolved || len(got.Candidates) != 0 {
		t.Fatalf("显式传入 nil 配置应返回空结果且不 panic，实际：%+v", got)
	}
	if got := resolveEmbyTargetLibraryRemoteUncachedContext(t.Context(), target, nil); got.Resolved || len(got.Candidates) != 0 {
		t.Fatalf("未缓存解析传入 nil 配置应返回空结果且不 panic，实际：%+v", got)
	}
}
