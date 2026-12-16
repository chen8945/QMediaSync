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

	trailingSpaceRemote := SaveDirectoryUploadRequest{
		AccountID:      10,
		SourceType:     models.SourceTypeOpenList,
		MonitorPath:    " /downloads/inbox ",
		RemoteRootPath: "/alist/media ",
	}
	if err := trailingSpaceRemote.Validate(); err != nil {
		t.Fatalf("含尾随空格的远端根目录应校验通过：%v", err)
	}
	if got := trailingSpaceRemote.ToModel(nil).RemoteRootPath; got != "/alist/media " {
		t.Fatalf("RemoteRootPath 被错误裁剪：got=%q want=%q", got, "/alist/media ")
	}
	blankRemote := trailingSpaceRemote
	blankRemote.RemoteRootPath = "   "
	if err := blankRemote.Validate(); err == nil {
		t.Fatal("纯空白 remote_root_path 应校验失败")
	}
}

func TestSaveDirectoryUploadRequestMinVideoSizeBytesNormalization(t *testing.T) {
	base := SaveDirectoryUploadRequest{
		AccountID:      1,
		SourceType:     models.SourceType115,
		MonitorPath:    "/inbox",
		RemoteRootPath: "/uploads",
		RemoteRootID:   "cid-1",
	}

	t.Run("负数 min_video_size_bytes 归一化为 nil 表示继承", func(t *testing.T) {
		req := base
		neg := int64(-1)
		req.MinVideoSizeBytes = &neg
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
		if req.MinVideoSizeBytes != nil {
			t.Fatalf("Validate 后负数应归一化为 nil，实际 %d", *req.MinVideoSizeBytes)
		}
		model := req.ToModel(nil)
		if model.MinVideoSizeBytes != nil {
			t.Fatalf("ToModel 后负数应为 nil，实际 %d", *model.MinVideoSizeBytes)
		}
	})

	t.Run("非负 min_video_size_bytes 原值保留字节精度", func(t *testing.T) {
		for _, want := range []int64{0, 1, 524288, 104857600} {
			req := base
			size := want
			req.MinVideoSizeBytes = &size
			if err := req.Validate(); err != nil {
				t.Fatalf("Validate(%d) error = %v", want, err)
			}
			model := req.ToModel(nil)
			if model.MinVideoSizeBytes == nil || *model.MinVideoSizeBytes != want {
				t.Fatalf("ToModel(%d) = %v, want %d", want, model.MinVideoSizeBytes, want)
			}
		}
	})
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

func TestSaveDirectoryUploadRequestValidatesJSONExtLists(t *testing.T) {
	base := SaveDirectoryUploadRequest{
		AccountID:      1,
		SourceType:     models.SourceType115,
		MonitorPath:    "/inbox",
		RemoteRootPath: "/uploads",
		RemoteRootID:   "cid-1",
	}
	for _, tc := range []struct {
		name    string
		mutate  func(*SaveDirectoryUploadRequest)
		wantErr bool
	}{
		{
			name: "valid_video_and_meta_exts_json",
			mutate: func(r *SaveDirectoryUploadRequest) {
				r.VideoExtsJSON = `[".mp4",".mkv"]`
				r.MetaExtsJSON = `[".nfo",".srt"]`
			},
		},
		{
			name: "empty_json_array_allowed",
			mutate: func(r *SaveDirectoryUploadRequest) {
				r.VideoExtsJSON = `[]`
				r.MetaExtsJSON = `[]`
			},
		},
		{
			name: "invalid_video_ext_missing_dot",
			mutate: func(r *SaveDirectoryUploadRequest) {
				r.VideoExtsJSON = `["mp4"]`
			},
			wantErr: true,
		},
		{
			name: "invalid_meta_ext_with_whitespace",
			mutate: func(r *SaveDirectoryUploadRequest) {
				r.MetaExtsJSON = `[".n fo"]`
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := base
			tc.mutate(&req)
			err := req.Validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate() err = %v, wantErr = %v", err, tc.wantErr)
			}
		})
	}
}
