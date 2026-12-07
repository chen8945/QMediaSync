package requests

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"qmediasync/internal/testfs"
)

func TestEmbyConfigRequestValidate(t *testing.T) {
	valid := UpdateEmbyConfigRequest{
		EmbyURL:                "http://127.0.0.1:8096",
		EnableDeleteNetdisk:    1,
		EnableRefreshLibrary:   1,
		EnableExtractMediaInfo: 1,
		EnableAuth:             0,
		SyncEnabled:            1,
		SyncCron:               "0 * * * *",
		SelectedLibraries:      `["movies"]`,
		SyncAllLibraries:       0,
		EnablePlaybackOverview: 1,
		EnablePlaybackProgress: 1,
	}

	tests := []struct {
		name    string
		mutate  func(*UpdateEmbyConfigRequest)
		wantErr bool
	}{
		{name: "合法 Emby 配置通过"},
		{name: "空 URL 允许", mutate: func(r *UpdateEmbyConfigRequest) { r.EmbyURL = "" }},
		{name: "URL 缺少协议失败", mutate: func(r *UpdateEmbyConfigRequest) { r.EmbyURL = "127.0.0.1:8096" }, wantErr: true},
		{name: "同步 Cron 错误失败", mutate: func(r *UpdateEmbyConfigRequest) { r.SyncCron = "bad" }, wantErr: true},
		{name: "开关枚举错误失败", mutate: func(r *UpdateEmbyConfigRequest) { r.EnableAuth = 2 }, wantErr: true},
		{name: "通知开关枚举错误失败", mutate: func(r *UpdateEmbyConfigRequest) {
			value := 2
			r.EnableMediaNotification = &value
		}, wantErr: true},
		{name: "每日首次全量同步开关枚举错误失败", mutate: func(r *UpdateEmbyConfigRequest) {
			value := 2
			r.EnableDailyFirstFullSync = &value
		}, wantErr: true},
		{name: "媒体库 JSON 错误失败", mutate: func(r *UpdateEmbyConfigRequest) { r.SelectedLibraries = "[" }, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := valid
			if tt.mutate != nil {
				tt.mutate(&req)
			}
			err := req.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestEmbyConfigPathMappingRequest(t *testing.T) {
	localRoot := testfs.LocalPath("/mnt/strm")
	filmsRoot := testfs.LocalPath("/mnt/films")
	for _, test := range []struct {
		name, body       string
		present, invalid bool
	}{
		{"omitted", `{}`, false, false},
		{"null preserves", `{"path_mappings":null}`, false, false},
		{"clear", `{"path_mappings":[]}`, true, false},
		{"mapped", fmt.Sprintf(`{"path_mappings":[{"emby_root":"/emby","local_root":%q,"sync_path_id":42}]}`, localRoot), true, false},
		{"relative path", fmt.Sprintf(`{"path_mappings":[{"emby_root":"relative","local_root":%q}]}`, localRoot), true, true},
		{"overlap", fmt.Sprintf(`{"path_mappings":[{"emby_root":"/emby","local_root":%q},{"emby_root":"/emby/films","local_root":%q}]}`, localRoot, filmsRoot), true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var request UpdateEmbyConfigRequest
			if err := json.Unmarshal([]byte(test.body), &request); err != nil {
				t.Fatal(err)
			}
			if (request.PathMappings != nil) != test.present {
				t.Fatalf("field presence = %v", request.PathMappings != nil)
			}
			err := request.Validate()
			if (err != nil) != test.invalid {
				t.Fatalf("validation = %v", err)
			}
			if err != nil && !strings.Contains(err.Error(), "path_mappings") {
				t.Fatalf("missing field: %v", err)
			}
		})
	}
	for _, body := range []string{`{"path_mappings":{}}`, `{"path_mappings":"[]"}`, `{"path_mappings":[{"sync_path_id":-1}]}`} {
		var request UpdateEmbyConfigRequest
		if err := json.Unmarshal([]byte(body), &request); err == nil {
			t.Fatalf("accepted malformed input %s", body)
		}
	}
}

func TestEmbyConfigRequestAcceptsBoolAndNumericFlags(t *testing.T) {
	body := `{
		"enabled": true,
		"emby_url": "http://127.0.0.1:8096",
		"emby_api_key": "k",
		"jellyfin_url": "http://127.0.0.1:8097",
		"jellyfin_api_key": "jk",
		"sync_enabled": true,
		"enable_media_notification": true,
		"enable_refresh_library": false,
		"enable_extract_media_info": 1,
		"enable_delete_netdisk": true,
		"enable_auth": false,
		"sync_all_libraries": true,
		"enable_daily_first_full_sync": false,
		"enable_playback_overview": true,
		"enable_playback_progress": 0
	}`
	var req UpdateEmbyConfigRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("UnmarshalJSON failed: %v", err)
	}
	if err := req.Validate(); err != nil {
		t.Fatalf("Validate() failed: %v", err)
	}
	if req.Enabled == nil || !*req.Enabled ||
		req.JellyfinURL != "http://127.0.0.1:8097" || req.JellyfinAPIKey != "jk" ||
		req.SyncEnabled != 1 || req.EnableRefreshLibrary != 0 || req.EnableExtractMediaInfo != 1 ||
		req.EnableDeleteNetdisk != 1 || req.EnableAuth != 0 || req.SyncAllLibraries != 1 ||
		req.EnablePlaybackOverview != 1 || req.EnablePlaybackProgress != 0 ||
		req.EnableMediaNotification == nil || *req.EnableMediaNotification != 1 ||
		req.EnableDailyFirstFullSync == nil || *req.EnableDailyFirstFullSync != 0 {
		t.Fatalf("unexpected decoded flags: %+v", req)
	}

	var numericEnabled UpdateEmbyConfigRequest
	if err := json.Unmarshal([]byte(`{"enabled": 1, "enable_media_notification": null}`), &numericEnabled); err != nil {
		t.Fatalf("numeric enabled failed: %v", err)
	}
	if numericEnabled.Enabled == nil || !*numericEnabled.Enabled || numericEnabled.EnableMediaNotification != nil {
		t.Fatalf("numeric enabled/null optional mismatch: %+v", numericEnabled)
	}

	var badEnabled UpdateEmbyConfigRequest
	if err := json.Unmarshal([]byte(`{"enabled": 2}`), &badEnabled); err == nil {
		t.Fatal("expected enabled=2 to fail")
	}
}
