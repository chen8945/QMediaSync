package requests

import (
	"encoding/json"
	"slices"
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

func TestSaveDirectoryUploadRequestToModelIgnorePatterns(t *testing.T) {
	existing := &models.DirectoryUploadRule{
		IgnorePatterns:    []string{"*.tmp", "*.part"},
		IgnorePatternsStr: `["*.tmp","*.part"]`,
	}

	t.Run("显式传空数组映射为非nil空切片以清空旧规则", func(t *testing.T) {
		var req SaveDirectoryUploadRequest
		raw := `{"account_id":1,"source_type":"115","monitor_path":"/inbox","remote_root_path":"/uploads","remote_root_id":"cid-1","ignore_patterns":[]}`
		if err := json.Unmarshal([]byte(raw), &req); err != nil {
			t.Fatalf("反序列化请求失败：%v", err)
		}
		if req.IgnorePatterns == nil {
			t.Fatal("JSON 空数组应反序列化为非 nil 空切片")
		}
		updated := req.ToModel(existing)
		if updated.IgnorePatterns == nil || len(updated.IgnorePatterns) != 0 {
			t.Fatalf("显式传 [] 时应保留非 nil 空切片，实际 %#v", updated.IgnorePatterns)
		}
	})

	t.Run("省略字段时更新保留旧值而创建默认空切片", func(t *testing.T) {
		var req SaveDirectoryUploadRequest
		raw := `{"account_id":1,"source_type":"115","monitor_path":"/inbox","remote_root_path":"/uploads","remote_root_id":"cid-1"}`
		if err := json.Unmarshal([]byte(raw), &req); err != nil {
			t.Fatalf("反序列化请求失败：%v", err)
		}
		if req.IgnorePatterns != nil {
			t.Fatalf("省略 ignore_patterns 时应为 nil，实际 %#v", req.IgnorePatterns)
		}
		updated := req.ToModel(existing)
		if !slices.Equal(updated.IgnorePatterns, existing.IgnorePatterns) || updated.IgnorePatternsStr != existing.IgnorePatternsStr {
			t.Fatalf("更新省略 ignore_patterns 应保留旧值，实际 slice=%#v str=%q", updated.IgnorePatterns, updated.IgnorePatternsStr)
		}
		created := req.ToModel(nil)
		if created.IgnorePatterns == nil || len(created.IgnorePatterns) != 0 {
			t.Fatalf("创建省略 ignore_patterns 应默认非 nil 空切片，实际 %#v", created.IgnorePatterns)
		}
	})

	t.Run("传非空数组返回独立副本", func(t *testing.T) {
		req := SaveDirectoryUploadRequest{
			AccountID:      1,
			SourceType:     models.SourceType115,
			MonitorPath:    "/inbox",
			RemoteRootPath: "/uploads",
			RemoteRootID:   "cid-1",
			IgnorePatterns: []string{"*.nfo"},
		}
		updated := req.ToModel(existing)
		req.IgnorePatterns[0] = "mutated"
		if !slices.Equal(updated.IgnorePatterns, []string{"*.nfo"}) {
			t.Fatalf("ToModel 应克隆切片副本，实际 %#v", updated.IgnorePatterns)
		}
	})
}
