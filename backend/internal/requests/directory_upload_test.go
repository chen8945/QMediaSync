package requests

import (
	"testing"

	"qmediasync/internal/models"
)

func TestListDirectoryUploadsRequestValidate(t *testing.T) {
	syncPathID := uint(1)
	unbound := true
	req := ListDirectoryUploadsRequest{SyncPathID: &syncPathID, Unbound: &unbound}
	if err := req.Validate(); err == nil {
		t.Fatal("同时指定 sync_path_id 与 unbound=true 应校验失败")
	}

	valid := ListDirectoryUploadsRequest{SourceType: "115", Unbound: &unbound}
	if err := valid.Validate(); err != nil {
		t.Fatalf("合法列表过滤条件校验失败：%v", err)
	}

	invalidSource := ListDirectoryUploadsRequest{SourceType: "local"}
	if err := invalidSource.Validate(); err == nil {
		t.Fatal("不支持的 source_type 应校验失败")
	}
}

func TestSaveDirectoryUploadRequestValidateAndToModel(t *testing.T) {
	strmEnabled := false
	req := SaveDirectoryUploadRequest{
		AccountID:      10,
		Name:           "独立纯上传规则",
		SourceType:     models.SourceType115,
		MonitorPath:    "/downloads/inbox",
		RemoteRootPath: "/uploads",
		RemoteRootID:   "cid-1",
		StrmEnabled:    &strmEnabled,
		VideoExts:      []string{".mkv", ".mp4"},
	}
	if err := req.Validate(); err != nil {
		t.Fatalf("合法独立规则校验失败：%v", err)
	}
	model := req.ToModel(nil)
	if model.SyncPathId != nil || model.StrmEnabled || !model.Enabled || model.VideoExtsJSON != `[".mkv",".mp4"]` {
		t.Fatalf("ToModel 映射异常：%+v", model)
	}

	zero := uint(0)
	badSyncPath := SaveDirectoryUploadRequest{
		SyncPathID:     &zero,
		MonitorPath:    "/a",
		RemoteRootPath: "/b",
	}
	if err := badSyncPath.Validate(); err == nil {
		t.Fatal("sync_path_id=0 应校验失败")
	}

	badRegex := SaveDirectoryUploadRequest{
		MonitorPath:            "/a",
		RemoteRootPath:         "/b",
		ExcludeNameRegexesJSON: `["[invalid"]`,
	}
	if err := badRegex.Validate(); err == nil {
		t.Fatal("非法正则应校验失败")
	}
}

func TestDeleteSyncPathRequestValidate(t *testing.T) {
	defaultReq := DeleteSyncPathRequest{ID: 5}
	if err := defaultReq.Validate(); err != nil {
		t.Fatalf("默认删除动作校验失败：%v", err)
	}
	if defaultReq.NormalizedAction() != models.DirectoryUploadDeleteActionDetach {
		t.Fatalf("空动作应默认 detach，实际 %s", defaultReq.NormalizedAction())
	}

	deleteReq := DeleteSyncPathRequest{ID: 5, DirectoryUploadAction: "delete"}
	if err := deleteReq.Validate(); err != nil || deleteReq.NormalizedAction() != models.DirectoryUploadDeleteActionDelete {
		t.Fatalf("delete 动作校验失败：err=%v action=%s", err, deleteReq.NormalizedAction())
	}

	badReq := DeleteSyncPathRequest{ID: 5, DirectoryUploadAction: "invalid"}
	if err := badReq.Validate(); err == nil {
		t.Fatal("非法 directory_upload_action 应校验失败")
	}
}

func TestSaveDirectoryUploadRequestToModelNormalizesProcessedCacheTTL(t *testing.T) {
	reqZero := SaveDirectoryUploadRequest{
		AccountID:                1,
		SourceType:               models.SourceType115,
		MonitorPath:              "/inbox",
		RemoteRootPath:           "/uploads",
		RemoteRootID:             "cid-1",
		ProcessedCacheTTLSeconds: 0,
	}
	if err := reqZero.Validate(); err != nil {
		t.Fatalf("processed_cache_ttl_seconds=0 应校验通过：%v", err)
	}
	created := reqZero.ToModel(nil)
	if created.ProcessedCacheTTLSeconds != 600 {
		t.Fatalf("创建时 processed_cache_ttl_seconds=0 应归一化为 600，实际 %d", created.ProcessedCacheTTLSeconds)
	}

	existing := &models.DirectoryUploadRule{ProcessedCacheTTLSeconds: 300}
	updatedToDefault := reqZero.ToModel(existing)
	if updatedToDefault.ProcessedCacheTTLSeconds != 600 {
		t.Fatalf("更新为 processed_cache_ttl_seconds=0 应归一化为 600（不应残留旧值 300），实际 %d", updatedToDefault.ProcessedCacheTTLSeconds)
	}

	reqCustom := reqZero
	reqCustom.ProcessedCacheTTLSeconds = 180
	updatedCustom := reqCustom.ToModel(existing)
	if updatedCustom.ProcessedCacheTTLSeconds != 180 {
		t.Fatalf("显式更新 processed_cache_ttl_seconds=180 失败，实际 %d", updatedCustom.ProcessedCacheTTLSeconds)
	}

	reqNegative := reqZero
	reqNegative.ProcessedCacheTTLSeconds = -1
	if err := reqNegative.Validate(); err == nil {
		t.Fatal("负数 processed_cache_ttl_seconds 应校验失败")
	}
}
