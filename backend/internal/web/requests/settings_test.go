package requests

import (
	"encoding/json"
	"testing"

	"qmediasync/internal/logging"
	"qmediasync/internal/models"
)

func TestUpdateLogSettingRequestValidate(t *testing.T) {
	valid := UpdateLogSettingRequest{
		Level:        "info",
		MaxSizeBytes: new(logging.DefaultMaxSizeBytes),
		MaxBackups:   new(3),
		MaxAgeDays:   new(7),
	}

	tests := []struct {
		name    string
		mutate  func(*UpdateLogSettingRequest)
		wantErr bool
	}{
		{name: "合法日志设置通过"},
		{name: "最小 1 MiB 边界通过", mutate: func(r *UpdateLogSettingRequest) { r.MaxSizeBytes = new(logging.MinMaxSizeBytes) }},
		{name: "最大 1024 MiB 边界通过", mutate: func(r *UpdateLogSettingRequest) { r.MaxSizeBytes = new(logging.MaxMaxSizeBytes) }},
		{name: "兼容仅更新日志等级", mutate: func(r *UpdateLogSettingRequest) {
			r.MaxSizeBytes = nil
			r.MaxBackups = nil
			r.MaxAgeDays = nil
		}},
		{name: "日志等级错误失败", mutate: func(r *UpdateLogSettingRequest) { r.Level = "verbose" }, wantErr: true},
		{name: "单文件最大大小小于 1 MiB 失败", mutate: func(r *UpdateLogSettingRequest) { r.MaxSizeBytes = new(logging.MinMaxSizeBytes - 1) }, wantErr: true},
		{name: "单文件最大大小大于 1024 MiB 失败", mutate: func(r *UpdateLogSettingRequest) { r.MaxSizeBytes = new(logging.MaxMaxSizeBytes + 1) }, wantErr: true},
		{name: "备份数小于 1 失败", mutate: func(r *UpdateLogSettingRequest) { r.MaxBackups = new(0) }, wantErr: true},
		{name: "备份数大于 100 失败", mutate: func(r *UpdateLogSettingRequest) { r.MaxBackups = new(101) }, wantErr: true},
		{name: "保留天数小于 1 失败", mutate: func(r *UpdateLogSettingRequest) { r.MaxAgeDays = new(0) }, wantErr: true},
		{name: "保留天数大于 365 失败", mutate: func(r *UpdateLogSettingRequest) { r.MaxAgeDays = new(366) }, wantErr: true},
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

	t.Run("JSON 字段全 snake_case 绑定", func(t *testing.T) {
		var req UpdateLogSettingRequest
		body := `{"level":"debug","max_size_bytes":2097152,"max_backups":5,"max_age_days":14}`
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			t.Fatalf("json.Unmarshal() error = %v", err)
		}
		if req.Level != "debug" || req.MaxSizeBytes == nil || *req.MaxSizeBytes != 2097152 || req.MaxBackups == nil || *req.MaxBackups != 5 || req.MaxAgeDays == nil || *req.MaxAgeDays != 14 {
			t.Fatalf("snake_case JSON decoded unexpectedly: %+v", req)
		}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})
}

func TestCronRequestValidate(t *testing.T) {
	tests := []struct {
		name    string
		req     interface{ Validate() error }
		wantErr bool
	}{
		{name: "下次执行时间 Cron 合法", req: GetCronNextTimeRequest{Cron: "0 2 * * *"}},
		{name: "下次执行时间 Cron 为空失败", req: GetCronNextTimeRequest{Cron: ""}, wantErr: true},
		{name: "下次执行时间 Cron 非法失败", req: GetCronNextTimeRequest{Cron: "bad"}, wantErr: true},
		{name: "Cron 描述校验合法", req: ValidateCronRequest{CronExpression: "0 2 * * *"}},
		{name: "Cron 描述校验为空失败", req: ValidateCronRequest{CronExpression: ""}, wantErr: true},
		{name: "Cron 描述校验非法失败", req: ValidateCronRequest{CronExpression: "bad"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestCronRequestNormalized(t *testing.T) {
	nextReq := GetCronNextTimeRequest{Cron: " 0 2 * * * "}
	if got := nextReq.NormalizedCron(); got != "0 2 * * *" {
		t.Fatalf("NormalizedCron() = %q, want %q", got, "0 2 * * *")
	}

	validateReq := ValidateCronRequest{CronExpression: " 0 2 * * * "}
	if got := validateReq.NormalizedCronExpression(); got != "0 2 * * *" {
		t.Fatalf("NormalizedCronExpression() = %q, want %q", got, "0 2 * * *")
	}
}

func TestUpdateThreadsRequestValidate(t *testing.T) {
	valid := UpdateThreadsRequest{
		DownloadThreads:                   1,
		UploadThreads:                     new(1),
		FileDetailThreads:                 2,
		OpenlistQPS:                       2,
		OpenlistRetry:                     1,
		OpenlistRetryDelaySeconds:         30,
		FileListPageSize:                  1150,
		UploadRapidWaitEnabled:            new(1),
		UploadRapidWaitTimeoutSeconds:     new(1800),
		UploadRapidWaitIntervalSeconds:    new(60),
		UploadRapidWaitMaxIntervalSeconds: new(900),
		UploadRapidWaitMaxAttempts:        new(5),
		UploadRapidWaitMinSize:            new(int64(1073741824)),
		UploadRapidWaitForceSize:          new(int64(5368709120)),
		UploadRapidWaitSkipUpload:         new(0),
		URLValidityCheckEnabled:           new(1),
		URLValidityCheckTimeoutSeconds:    new(3),
	}

	tests := []struct {
		name    string
		mutate  func(*UpdateThreadsRequest)
		wantErr bool
	}{
		{name: "合法线程配置通过"},
		{name: "下载 QPS 为 0 失败", mutate: func(r *UpdateThreadsRequest) { r.DownloadThreads = 0 }, wantErr: true},
		{name: "兼容省略同时上传任务数", mutate: func(r *UpdateThreadsRequest) { r.UploadThreads = nil }},
		{name: "同时上传任务数允许 10", mutate: func(r *UpdateThreadsRequest) { r.UploadThreads = new(10) }},
		{name: "同时上传任务数为 0 失败", mutate: func(r *UpdateThreadsRequest) { r.UploadThreads = new(0) }, wantErr: true},
		{name: "同时上传任务数为负数失败", mutate: func(r *UpdateThreadsRequest) { r.UploadThreads = new(-1) }, wantErr: true},
		{name: "同时上传任务数大于 10 失败", mutate: func(r *UpdateThreadsRequest) { r.UploadThreads = new(11) }, wantErr: true},
		{name: "网盘详情 QPS 小于 2 失败", mutate: func(r *UpdateThreadsRequest) { r.FileDetailThreads = 1 }, wantErr: true},
		{name: "OpenList QPS 大于 10 失败", mutate: func(r *UpdateThreadsRequest) { r.OpenlistQPS = 11 }, wantErr: true},
		{name: "重试间隔小于 30 失败", mutate: func(r *UpdateThreadsRequest) { r.OpenlistRetryDelaySeconds = 29 }, wantErr: true},
		{name: "分页数量大于 1150 失败", mutate: func(r *UpdateThreadsRequest) { r.FileListPageSize = 1151 }, wantErr: true},
		{name: "秒传等待开关非法失败", mutate: func(r *UpdateThreadsRequest) { r.UploadRapidWaitEnabled = new(2) }, wantErr: true},
		{name: "秒传等待间隔小于 1 失败", mutate: func(r *UpdateThreadsRequest) { r.UploadRapidWaitIntervalSeconds = new(0) }, wantErr: true},
		{name: "秒传最大等待间隔允许 0（固定间隔）", mutate: func(r *UpdateThreadsRequest) { r.UploadRapidWaitMaxIntervalSeconds = new(0) }},
		{name: "秒传最大等待间隔等于初始间隔通过", mutate: func(r *UpdateThreadsRequest) { r.UploadRapidWaitMaxIntervalSeconds = new(60) }},
		{name: "秒传最大等待间隔小于初始间隔失败", mutate: func(r *UpdateThreadsRequest) { r.UploadRapidWaitMaxIntervalSeconds = new(30) }, wantErr: true},
		{name: "秒传最大等待间隔大于 3600 失败", mutate: func(r *UpdateThreadsRequest) { r.UploadRapidWaitMaxIntervalSeconds = new(3601) }, wantErr: true},
		{name: "秒传最大等待次数允许 0", mutate: func(r *UpdateThreadsRequest) { r.UploadRapidWaitMaxAttempts = new(0) }},
		{name: "秒传最大等待次数大于 1000 失败", mutate: func(r *UpdateThreadsRequest) { r.UploadRapidWaitMaxAttempts = new(1001) }, wantErr: true},
		{name: "秒传等待超时小于 0 失败", mutate: func(r *UpdateThreadsRequest) { r.UploadRapidWaitTimeoutSeconds = new(-1) }, wantErr: true},
		{name: "秒传等待最小大小小于 0 失败", mutate: func(r *UpdateThreadsRequest) { r.UploadRapidWaitMinSize = new(int64(-1)) }, wantErr: true},
		{name: "URL 有效性检查开关非法失败", mutate: func(r *UpdateThreadsRequest) { r.URLValidityCheckEnabled = new(2) }, wantErr: true},
		{name: "URL 有效性检查超时小于 1 失败", mutate: func(r *UpdateThreadsRequest) { r.URLValidityCheckTimeoutSeconds = new(0) }, wantErr: true},
		{name: "URL 有效性检查超时大于 9 失败", mutate: func(r *UpdateThreadsRequest) { r.URLValidityCheckTimeoutSeconds = new(10) }, wantErr: true},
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

func TestUpdateThreadsRequestToModelIncludesRapidWaitPolicy(t *testing.T) {
	req := UpdateThreadsRequest{
		DownloadThreads:                   1,
		UploadThreads:                     new(3),
		FileDetailThreads:                 3,
		OpenlistQPS:                       2,
		OpenlistRetry:                     1,
		OpenlistRetryDelaySeconds:         30,
		FileListPageSize:                  1150,
		UploadRapidWaitEnabled:            new(1),
		UploadRapidWaitTimeoutSeconds:     new(1800),
		UploadRapidWaitIntervalSeconds:    new(30),
		UploadRapidWaitMaxIntervalSeconds: new(900),
		UploadRapidWaitMaxAttempts:        new(5),
		UploadRapidWaitMinSize:            new(int64(1024)),
		UploadRapidWaitForceSize:          new(int64(2048)),
		UploadRapidWaitSkipUpload:         new(1),
		URLValidityCheckEnabled:           new(0),
		URLValidityCheckTimeoutSeconds:    new(9),
	}

	got := req.ToUpdate().Merge(models.SettingThreadAndRapidWait{})

	if got.OpenlistRetryDelaySeconds != 30 {
		t.Fatalf("OpenlistRetryDelaySeconds = %d，期望 30", got.OpenlistRetryDelaySeconds)
	}
	if got.UploadThreads != 3 {
		t.Fatalf("UploadThreads = %d，期望 3", got.UploadThreads)
	}
	if got.UploadRapidWaitEnabled != 1 {
		t.Fatalf("UploadRapidWaitEnabled = %d，期望 1", got.UploadRapidWaitEnabled)
	}
	if got.UploadRapidWaitTimeoutSeconds != 1800 {
		t.Fatalf("UploadRapidWaitTimeoutSeconds = %d，期望 1800", got.UploadRapidWaitTimeoutSeconds)
	}
	if got.UploadRapidWaitIntervalSeconds != 30 {
		t.Fatalf("UploadRapidWaitIntervalSeconds = %d，期望 30", got.UploadRapidWaitIntervalSeconds)
	}
	if got.UploadRapidWaitMaxIntervalSeconds != 900 {
		t.Fatalf("UploadRapidWaitMaxIntervalSeconds = %d，期望 900", got.UploadRapidWaitMaxIntervalSeconds)
	}
	if got.UploadRapidWaitMaxAttempts != 5 {
		t.Fatalf("UploadRapidWaitMaxAttempts = %d，期望 5", got.UploadRapidWaitMaxAttempts)
	}
	if got.UploadRapidWaitMinSize != 1024 {
		t.Fatalf("UploadRapidWaitMinSize = %d，期望 1024", got.UploadRapidWaitMinSize)
	}
	if got.UploadRapidWaitForceSize != 2048 {
		t.Fatalf("UploadRapidWaitForceSize = %d，期望 2048", got.UploadRapidWaitForceSize)
	}
	if got.UploadRapidWaitSkipUpload != 1 {
		t.Fatalf("UploadRapidWaitSkipUpload = %d，期望 1", got.UploadRapidWaitSkipUpload)
	}
	if got.URLValidityCheckEnabled != 0 {
		t.Fatalf("URLValidityCheckEnabled = %d，期望 0", got.URLValidityCheckEnabled)
	}
	if got.URLValidityCheckTimeoutSeconds != 9 {
		t.Fatalf("URLValidityCheckTimeoutSeconds = %d，期望 9", got.URLValidityCheckTimeoutSeconds)
	}
}

func TestUpdateThreadsRequestToModelKeepsOptionalPoliciesWhenOmitted(t *testing.T) {
	req := UpdateThreadsRequest{
		DownloadThreads:           1,
		FileDetailThreads:         3,
		OpenlistQPS:               2,
		OpenlistRetry:             1,
		OpenlistRetryDelaySeconds: 30,
		FileListPageSize:          1150,
	}
	base := models.SettingUploadRapidWait{
		UploadRapidWaitEnabled:            1,
		UploadRapidWaitTimeoutSeconds:     1800,
		UploadRapidWaitIntervalSeconds:    30,
		UploadRapidWaitMaxIntervalSeconds: 900,
		UploadRapidWaitMaxAttempts:        5,
		UploadRapidWaitMinSize:            1024,
		UploadRapidWaitForceSize:          2048,
		UploadRapidWaitSkipUpload:         1,
	}
	baseURLValidityCheck := models.SettingURLValidityCheck{
		URLValidityCheckEnabled:        0,
		URLValidityCheckTimeoutSeconds: 12,
	}

	got := req.ToUpdate().Merge(models.SettingThreadAndRapidWait{
		UploadThreads:           7,
		SettingUploadRapidWait:  base,
		SettingURLValidityCheck: baseURLValidityCheck,
	})

	if got.UploadThreads != 7 {
		t.Fatalf("UploadThreads = %d，期望保留 7", got.UploadThreads)
	}
	if got.SettingUploadRapidWait != base {
		t.Fatalf("SettingUploadRapidWait = %+v，期望 %+v", got.SettingUploadRapidWait, base)
	}
	if got.SettingURLValidityCheck != baseURLValidityCheck {
		t.Fatalf("SettingURLValidityCheck = %+v，期望 %+v", got.SettingURLValidityCheck, baseURLValidityCheck)
	}
}

func TestUpdateThreadsRequestToModelDefaultsUploadThreads(t *testing.T) {
	for _, tt := range []struct {
		name string
		base int
	}{
		{name: "旧配置空值", base: 0},
		{name: "旧配置负数", base: -1},
		{name: "旧配置超出范围", base: 11},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := (UpdateThreadsRequest{}).ToUpdate().Merge(models.SettingThreadAndRapidWait{
				UploadThreads: tt.base,
			})
			if got.UploadThreads != models.DefaultUploadThreads {
				t.Fatalf("UploadThreads = %d，期望默认 1", got.UploadThreads)
			}
		})
	}
}

func TestUpdateStrmDefaultsRequestValidate(t *testing.T) {
	valid := UpdateStrmDefaultsRequest{
		LocalProxy:        new(0),
		StrmBaseURL:       "http://127.0.0.1:8096",
		Cron:              "0 2 * * *",
		MinVideoSizeBytes: 0,
		VideoExtArr:       []string{".mp4", ".mkv"},
		MetaExtArr:        []string{".nfo", ".jpg"},
		ExcludeNameArr:    []string{},
		UploadMeta:        0,
		DownloadMeta:      1,
		DeleteDir:         1,
		AddPath:           2,
		CheckMetaMtime:    0,
	}

	tests := []struct {
		name    string
		mutate  func(*UpdateStrmDefaultsRequest)
		wantErr bool
	}{
		{name: "合法 STRM 默认配置通过"},
		{name: "允许设置大字节阈值", mutate: func(r *UpdateStrmDefaultsRequest) { r.MinVideoSizeBytes = 104857600 }},
		{name: "本地代理枚举错误失败", mutate: func(r *UpdateStrmDefaultsRequest) { r.LocalProxy = new(-1) }, wantErr: true},
		{name: "全局 STRM 允许完整路径", mutate: func(r *UpdateStrmDefaultsRequest) { r.AddPath = 1 }},
		{name: "全局 STRM 允许只添加文件名", mutate: func(r *UpdateStrmDefaultsRequest) { r.AddPath = 2 }},
		{name: "全局 STRM 允许不添加路径", mutate: func(r *UpdateStrmDefaultsRequest) { r.AddPath = 3 }},
		{name: "全局 STRM 路径模式枚举错误失败", mutate: func(r *UpdateStrmDefaultsRequest) { r.AddPath = -1 }, wantErr: true},
		{name: "URL 缺少协议失败", mutate: func(r *UpdateStrmDefaultsRequest) { r.StrmBaseURL = "127.0.0.1:8096" }, wantErr: true},
		{name: "Cron 格式错误失败", mutate: func(r *UpdateStrmDefaultsRequest) { r.Cron = "bad" }, wantErr: true},
		{name: "最小视频大小为负数失败", mutate: func(r *UpdateStrmDefaultsRequest) { r.MinVideoSizeBytes = -1 }, wantErr: true},
		{name: "下载元数据枚举错误失败", mutate: func(r *UpdateStrmDefaultsRequest) { r.DownloadMeta = 2 }, wantErr: true},
		{name: "空视频扩展名使用配置默认值", mutate: func(r *UpdateStrmDefaultsRequest) { r.VideoExtArr = []string{} }},
		{name: "空元数据扩展名使用配置默认值", mutate: func(r *UpdateStrmDefaultsRequest) { r.MetaExtArr = []string{} }},
		{name: "未提供扩展名使用配置默认值", mutate: func(r *UpdateStrmDefaultsRequest) {
			r.VideoExtArr = nil
			r.MetaExtArr = nil
		}},
		{name: "视频扩展名缺少点失败", mutate: func(r *UpdateStrmDefaultsRequest) { r.VideoExtArr = []string{"mp4"} }, wantErr: true},
		{name: "元数据扩展名缺少点失败", mutate: func(r *UpdateStrmDefaultsRequest) { r.MetaExtArr = []string{"nfo"} }, wantErr: true},
		{name: "视频扩展名包含空项失败", mutate: func(r *UpdateStrmDefaultsRequest) { r.VideoExtArr = []string{".mkv", ""} }, wantErr: true},
		{name: "元数据扩展名包含空项失败", mutate: func(r *UpdateStrmDefaultsRequest) { r.MetaExtArr = []string{".nfo", ""} }, wantErr: true},
		{name: "允许 Go 正则及原文空格", mutate: func(r *UpdateStrmDefaultsRequest) {
			r.ExcludeNameRegexArr = []string{"(?i)^Sample\\.[^.]+$", " A{1,3};B "}
		}},
		{name: "空正则失败", mutate: func(r *UpdateStrmDefaultsRequest) { r.ExcludeNameRegexArr = []string{""} }, wantErr: true},
		{name: "非法正则失败", mutate: func(r *UpdateStrmDefaultsRequest) { r.ExcludeNameRegexArr = []string{"["} }, wantErr: true},
		{name: "不支持前瞻失败", mutate: func(r *UpdateStrmDefaultsRequest) { r.ExcludeNameRegexArr = []string{"(?=sample)"} }, wantErr: true},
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

func TestUpdateStrmDefaultsRequestPreservesRegex(t *testing.T) {
	const pattern = " (?i)Sample\\.[A-Z]{1,3}; "
	req := UpdateStrmDefaultsRequest{ExcludeNameRegexArr: []string{pattern}, MinVideoSizeBytes: 524288}
	model := req.ToModel()
	if len(model.ExcludeNameRegexArr) != 1 || model.ExcludeNameRegexArr[0] != pattern {
		t.Fatalf("ToModel() 正则 = %q，期望原文 %q", model.ExcludeNameRegexArr, pattern)
	}
	if model.MinVideoSizeBytes != 524288 {
		t.Fatalf("ToModel() MinVideoSizeBytes = %d，期望 524288", model.MinVideoSizeBytes)
	}
}

func TestUpdateThreadsRequestBaiduPanQPSValidation(t *testing.T) {
	base := UpdateThreadsRequest{
		DownloadThreads:           1,
		FileDetailThreads:         3,
		OpenlistQPS:               3,
		OpenlistRetry:             1,
		OpenlistRetryDelaySeconds: 60,
		FileListPageSize:          1150,
	}
	for _, tc := range []struct {
		name    string
		qps     *int
		wantErr bool
	}{
		{"omitted", nil, false},
		{"min", new(1), false},
		{"default", new(3), false},
		{"max", new(10), false},
		{"zero", new(0), true},
		{"negative", new(-1), true},
		{"too-large", new(11), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := base
			req.BaiduPanApiQPS = tc.qps
			if err := req.Validate(); (err != nil) != tc.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestDomainSettingsRequestsValidation(t *testing.T) {
	t.Run("AccessSecurity accepts empty trusted_proxies and rejects invalid entries", func(t *testing.T) {
		empty := []string{}
		origins := []string{"https://QMS.example.com:443/", "http://localhost:5173"}
		req := UpdateAccessSecurityRequest{
			TrustedOrigins: &origins,
			TrustedProxies: &empty,
		}
		if err := req.Validate(); err != nil {
			t.Fatalf("valid access-security failed: %v", err)
		}
		upd := req.ToUpdate()
		if upd.TrustedProxies == nil || len(*upd.TrustedProxies) != 0 {
			t.Fatalf("explicit empty trusted_proxies must stay non-nil empty slice: %+v", upd.TrustedProxies)
		}
		if upd.TrustedOrigins == nil || len(*upd.TrustedOrigins) != 2 || (*upd.TrustedOrigins)[0] != "https://qms.example.com" {
			t.Fatalf("normalized trusted_origins mismatch: %+v", upd.TrustedOrigins)
		}

		badProxies := []string{"127.0.0.1/8", "not-an-ip"}
		if err := (UpdateAccessSecurityRequest{TrustedProxies: &badProxies}).Validate(); err == nil {
			t.Fatal("invalid trusted proxy CIDR should fail")
		}
		badOrigins := []string{"https://example.com/path"}
		if err := (UpdateAccessSecurityRequest{TrustedOrigins: &badOrigins}).Validate(); err == nil {
			t.Fatal("origin with path should fail")
		}
	})

	t.Run("NetworkSettings validates proxy and GitHub mirror URLs", func(t *testing.T) {
		proxy := "socks5://127.0.0.1:1080"
		mirror := "https://mirror.example.com/"
		req := UpdateNetworkSettingsRequest{OutboundProxyURL: &proxy, GitHubMirrorURL: &mirror}
		if err := req.Validate(); err != nil {
			t.Fatalf("valid network request failed: %v", err)
		}
		upd := req.ToUpdate()
		if upd.GitHubMirrorURL == nil || *upd.GitHubMirrorURL != "https://mirror.example.com" {
			t.Fatalf("normalized mirror = %v", upd.GitHubMirrorURL)
		}
		badMirror := "https://user:pass@mirror.example.com"
		if err := (UpdateNetworkSettingsRequest{GitHubMirrorURL: &badMirror}).Validate(); err == nil {
			t.Fatal("mirror URL with userinfo should fail")
		}
		if err := (TestNetworkSettingsRequest{}).Validate(); err == nil {
			t.Fatal("empty network test request should fail")
		}
		if err := (TestNetworkSettingsRequest{GitHubMirrorURL: "https://mirror.example.com"}).Validate(); err != nil {
			t.Fatalf("mirror-only test request failed: %v", err)
		}
		trimmedProxy := UpdateNetworkSettingsRequest{OutboundProxyURL: new("  socks5://127.0.0.1:1080  "), PreserveProxyCredentials: new(true)}
		if err := trimmedProxy.Validate(); err != nil {
			t.Fatalf("trimmed outbound_proxy_url should validate: %v", err)
		}
		proxyUpd := trimmedProxy.ToUpdate()
		if proxyUpd.OutboundProxyURL == nil || *proxyUpd.OutboundProxyURL != "socks5://127.0.0.1:1080" || proxyUpd.PreserveCredentials == nil || !*proxyUpd.PreserveCredentials {
			t.Fatalf("unexpected network proxy update normalization: %+v", proxyUpd)
		}
		testReq := TestNetworkSettingsRequest{HTTPProxy: "\t socks5://127.0.0.1:1080 \n", Detailed: 2}
		if testReq.EffectiveOutboundProxyURL() != "socks5://127.0.0.1:1080" {
			t.Fatalf("EffectiveOutboundProxyURL() = %q", testReq.EffectiveOutboundProxyURL())
		}
		if err := testReq.Validate(); err == nil {
			t.Fatal("detailed=2 should fail")
		}
	})

	t.Run("PlaybackSettings validates flags and URL check timeout", func(t *testing.T) {
		valid := UpdatePlaybackSettingsRequest{
			LocalProxy:                     new(1),
			MultiPlaybackEnabled:           new(1),
			StrmPreloadEnabled:             new(0),
			URLValidityCheckEnabled:        new(1),
			URLValidityCheckTimeoutSeconds: new(5),
		}
		if err := valid.Validate(); err != nil {
			t.Fatalf("valid playback settings failed: %v", err)
		}
		for _, bad := range []UpdatePlaybackSettingsRequest{
			{LocalProxy: new(-1)},
			{MultiPlaybackEnabled: new(-1)},
			{MultiPlaybackEnabled: new(2)},
			{StrmPreloadEnabled: new(-1)},
			{StrmPreloadEnabled: new(2)},
			{URLValidityCheckEnabled: new(2)},
			{URLValidityCheckTimeoutSeconds: new(0)},
			{URLValidityCheckTimeoutSeconds: new(10)},
		} {
			if err := bad.Validate(); err == nil {
				t.Fatalf("invalid playback settings %+v should fail", bad)
			}
		}
	})
}
