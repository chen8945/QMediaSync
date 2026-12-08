package requests

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"qmediasync/internal/platform/testfs"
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

func TestEmbyConfigProxyOptionsAndCustomAssetsRequest(t *testing.T) {
	t.Run("omitted and null preserve existing values", func(t *testing.T) {
		for _, body := range []string{`{}`, `{"proxy_options":null,"custom_assets":null}`} {
			var req UpdateEmbyConfigRequest
			if err := json.Unmarshal([]byte(body), &req); err != nil {
				t.Fatalf("unmarshal %s failed: %v", body, err)
			}
			if req.ProxyOptions != nil || req.CustomAssets != nil {
				t.Fatalf("omitted/null should stay nil: proxy=%v assets=%v", req.ProxyOptions, req.CustomAssets)
			}
			if err := req.Validate(); err != nil {
				t.Fatalf("Validate failed: %v", err)
			}
		}
	})

	t.Run("partial proxy_options keeps omitted fields nil and catches explicit invalid bounds", func(t *testing.T) {
		var emptyObj UpdateEmbyConfigRequest
		if err := json.Unmarshal([]byte(`{"proxy_options":{}}`), &emptyObj); err != nil {
			t.Fatalf("unmarshal empty proxy_options failed: %v", err)
		}
		if emptyObj.ProxyOptions == nil {
			t.Fatal("explicit empty object should produce non-nil patch")
		}
		if emptyObj.ProxyOptions.InsecureSkipVerify != nil ||
			emptyObj.ProxyOptions.ImagesOriginal != nil ||
			emptyObj.ProxyOptions.ImagesQuality != nil ||
			emptyObj.ProxyOptions.DownloadStrategy != nil ||
			emptyObj.ProxyOptions.ProxyErrorStrategy != nil ||
			emptyObj.ProxyOptions.ResortRandomItems != nil ||
			emptyObj.ProxyOptions.CacheEnable != nil ||
			emptyObj.ProxyOptions.CacheExpired != nil ||
			emptyObj.ProxyOptions.LocalMediaRoot != nil {
			t.Fatalf("empty object should leave all patch fields nil: %+v", emptyObj.ProxyOptions)
		}
		if err := emptyObj.Validate(); err != nil {
			t.Fatalf("empty proxy_options patch should validate: %v", err)
		}

		var partial UpdateEmbyConfigRequest
		if err := json.Unmarshal([]byte(`{"proxy_options":{"insecure_skip_verify":true,"cache_enable":true,"cache_expired":"2h"}}`), &partial); err != nil {
			t.Fatalf("unmarshal partial proxy_options failed: %v", err)
		}
		if err := partial.Validate(); err != nil {
			t.Fatalf("valid partial proxy_options failed: %v", err)
		}
		if partial.ProxyOptions == nil ||
			partial.ProxyOptions.InsecureSkipVerify == nil || !*partial.ProxyOptions.InsecureSkipVerify ||
			partial.ProxyOptions.CacheEnable == nil || !*partial.ProxyOptions.CacheEnable ||
			partial.ProxyOptions.CacheExpired == nil || *partial.ProxyOptions.CacheExpired != "2h" {
			t.Fatalf("partial proxy_options did not decode provided fields: %+v", partial.ProxyOptions)
		}
		if partial.ProxyOptions.ImagesOriginal != nil ||
			partial.ProxyOptions.ImagesQuality != nil ||
			partial.ProxyOptions.DownloadStrategy != nil ||
			partial.ProxyOptions.ProxyErrorStrategy != nil ||
			partial.ProxyOptions.ResortRandomItems != nil ||
			partial.ProxyOptions.LocalMediaRoot != nil {
			t.Fatalf("partial proxy_options must keep omitted fields nil: %+v", partial.ProxyOptions)
		}

		var full UpdateEmbyConfigRequest
		fullBody := `{"proxy_options":{
			"insecure_skip_verify":true,
			"images_original":true,
			"images_quality":85,
			"download_strategy":"origin",
			"proxy_error_strategy":"reject",
			"resort_random_items":false,
			"cache_enable":true,
			"cache_expired":"12h",
			"local_media_root":"/media"
		}}`
		if err := json.Unmarshal([]byte(fullBody), &full); err != nil {
			t.Fatalf("unmarshal full proxy_options failed: %v", err)
		}
		if err := full.Validate(); err != nil {
			t.Fatalf("full proxy_options failed validation: %v", err)
		}
		if full.ProxyOptions == nil ||
			full.ProxyOptions.ImagesQuality == nil || *full.ProxyOptions.ImagesQuality != 85 ||
			full.ProxyOptions.DownloadStrategy == nil || *full.ProxyOptions.DownloadStrategy != "origin" ||
			full.ProxyOptions.ProxyErrorStrategy == nil || *full.ProxyOptions.ProxyErrorStrategy != "reject" ||
			full.ProxyOptions.ResortRandomItems == nil || *full.ProxyOptions.ResortRandomItems ||
			full.ProxyOptions.LocalMediaRoot == nil || *full.ProxyOptions.LocalMediaRoot != "/media" {
			t.Fatalf("full proxy_options decoded unexpectedly: %+v", full.ProxyOptions)
		}

		for _, badBody := range []string{
			`{"proxy_options":{"images_quality":0}}`,
			`{"proxy_options":{"images_quality":101}}`,
			`{"proxy_options":{"download_strategy":"bad"}}`,
			`{"proxy_options":{"download_strategy":""}}`,
			`{"proxy_options":{"proxy_error_strategy":"bad"}}`,
			`{"proxy_options":{"proxy_error_strategy":""}}`,
			`{"proxy_options":{"cache_expired":"999d"}}`,
			`{"proxy_options":{"cache_expired":"abc"}}`,
			`{"proxy_options":{"cache_expired":""}}`,
		} {
			var req UpdateEmbyConfigRequest
			if err := json.Unmarshal([]byte(badBody), &req); err != nil {
				t.Fatalf("unmarshal %s failed: %v", badBody, err)
			}
			if err := req.Validate(); err == nil || !strings.Contains(err.Error(), "proxy_options") {
				t.Fatalf("invalid proxy_options %s expected error, got: %v", badBody, err)
			}
		}
	})

	t.Run("custom_assets supports clear, valid inline/url, and rejects invalid entries", func(t *testing.T) {
		var clearReq UpdateEmbyConfigRequest
		if err := json.Unmarshal([]byte(`{"custom_assets":[]}`), &clearReq); err != nil {
			t.Fatalf("unmarshal empty custom_assets failed: %v", err)
		}
		if clearReq.CustomAssets == nil || len(*clearReq.CustomAssets) != 0 {
			t.Fatalf("explicit empty custom_assets should be non-nil empty slice: %+v", clearReq.CustomAssets)
		}
		if err := clearReq.Validate(); err != nil {
			t.Fatalf("empty custom_assets should validate: %v", err)
		}

		var validReq UpdateEmbyConfigRequest
		validBody := `{"custom_assets":[
			{"name":"banner","kind":"inline","asset_type":"css","content":"body{color:red}","enabled":true},
			{"name":"ext","kind":"url","asset_type":"js","content":"https://cdn.example.com/a.js","enabled":true}
		]}`
		if err := json.Unmarshal([]byte(validBody), &validReq); err != nil {
			t.Fatalf("unmarshal valid custom_assets failed: %v", err)
		}
		if err := validReq.Validate(); err != nil {
			t.Fatalf("valid custom_assets failed: %v", err)
		}

		for _, badBody := range []string{
			`{"custom_assets":[{"name":"bad-url","kind":"url","asset_type":"js","content":"javascript:alert(1)","enabled":true}]}`,
			`{"custom_assets":[{"name":"bad-type","kind":"inline","asset_type":"html","content":"<b>x</b>","enabled":true}]}`,
			`{"custom_assets":[{"name":"bad-kind","kind":"file","asset_type":"css","content":"body{}","enabled":true}]}`,
			`{"custom_assets":[{"name":"","kind":"inline","asset_type":"css","content":"body{}","enabled":true}]}`,
		} {
			var req UpdateEmbyConfigRequest
			if err := json.Unmarshal([]byte(badBody), &req); err != nil {
				t.Fatalf("unmarshal %s failed: %v", badBody, err)
			}
			if err := req.Validate(); err == nil || !strings.Contains(err.Error(), "custom_assets") {
				t.Fatalf("invalid custom_assets %s expected error, got: %v", badBody, err)
			}
		}
	})
}
