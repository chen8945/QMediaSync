package requests

import (
	"testing"

	"qmediasync/internal/models"
)

func TestStrmWebhookFileRequestValidate(t *testing.T) {
	req := StrmWebhookFileRequest{
		SyncPathID: 1,
		SourceType: models.SourceType115,
		Action:     "upsert",
		RemotePath: "/Movies/ Leading Space /video.mkv ",
	}
	if err := req.Validate(); err != nil {
		t.Fatalf("合法单文件请求校验失败：%v", err)
	}
	if req.RemotePath != "/Movies/ Leading Space /video.mkv " {
		t.Fatalf("RemotePath 首尾空格被意外修改：%q", req.RemotePath)
	}

	for _, tc := range []struct {
		name string
		req  StrmWebhookFileRequest
	}{
		{
			name: "拒绝 local_path",
			req:  StrmWebhookFileRequest{RemotePath: "/Movies/a.mkv", LocalPath: "/tmp/out"},
		},
		{
			name: "拒绝不支持的 source_type",
			req:  StrmWebhookFileRequest{SourceType: "unknown", RemotePath: "/Movies/a.mkv"},
		},
		{
			name: "拒绝不支持的 action",
			req:  StrmWebhookFileRequest{Action: "move", RemotePath: "/Movies/a.mkv"},
		},
		{
			name: "缺少任何文件定位参数",
			req:  StrmWebhookFileRequest{SyncPathID: 1},
		},
		{
			name: "仅提供 pick_code 无法定位文件",
			req:  StrmWebhookFileRequest{SyncPathID: 1, PickCode: "pick-only"},
		},
		{
			name: "负数 file_size",
			req:  StrmWebhookFileRequest{RemotePath: "/Movies/a.mkv", FileSize: -1},
		},
		{
			name: "负数 mtime",
			req:  StrmWebhookFileRequest{RemotePath: "/Movies/a.mkv", Mtime: -1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.req.Validate(); err == nil {
				t.Fatalf("期望 %s 校验失败", tc.name)
			}
		})
	}
}

func TestStrmWebhookFileBatchRequestValidate(t *testing.T) {
	valid := StrmWebhookFileBatchRequest{
		SyncPathID: 1,
		Items:      []StrmWebhookFileItemRequest{{RemotePath: "/Movies/a.mkv"}},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("合法批量请求校验失败：%v", err)
	}

	overLimit := StrmWebhookFileBatchRequest{
		SyncPathID: 1,
		Items:      make([]StrmWebhookFileItemRequest, MaxStrmWebhookBatchSize+1),
	}
	if err := overLimit.Validate(); err == nil {
		t.Fatal("超过 200 条批量请求应校验失败")
	}

	empty := StrmWebhookFileBatchRequest{SyncPathID: 1}
	if err := empty.Validate(); err == nil {
		t.Fatal("空批量请求应校验失败")
	}

	flag := true
	itemFlag := StrmWebhookFileBatchRequest{
		SyncPathID: 1,
		Items:      []StrmWebhookFileItemRequest{{RemotePath: "/Movies/a.mkv", DownloadMeta: &flag}},
	}
	if err := itemFlag.Validate(); err == nil {
		t.Fatal("items[] 设置 download_meta 应校验失败")
	}

	itemRefreshFlag := StrmWebhookFileBatchRequest{
		SyncPathID: 1,
		Items:      []StrmWebhookFileItemRequest{{RemotePath: "/Movies/a.mkv", RefreshMediaServers: &flag}},
	}
	if err := itemRefreshFlag.Validate(); err == nil {
		t.Fatal("items[] 设置 refresh_media_servers 应校验失败")
	}

	itemLocalPath := StrmWebhookFileBatchRequest{
		SyncPathID: 1,
		Items: []StrmWebhookFileItemRequest{
			{RemotePath: "/Movies/good.mkv"},
			{RemotePath: "/Movies/evil.mkv", LocalPath: "/tmp/evil"},
		},
	}
	if err := itemLocalPath.Validate(); err == nil {
		t.Fatal("items[] 设置 local_path 应整批校验失败")
	}

	negativeAttrs := StrmWebhookFileBatchRequest{
		SyncPathID: 1,
		Items: []StrmWebhookFileItemRequest{
			{RemotePath: "/Movies/bad-size.mkv", FileSize: -1},
			{RemotePath: "/Movies/good.mkv"},
			{RemotePath: "/Movies/bad-mtime.mkv", Mtime: -10},
		},
	}
	if err := negativeAttrs.Validate(); err != nil {
		t.Fatalf("批量请求单项负数 file_size/mtime 应下沉至领域层逐项处理，而非顶层拒绝：%v", err)
	}
}

func TestStrmWebhookDirectoryRequestValidate(t *testing.T) {
	req := StrmWebhookDirectoryRequest{
		SyncPathID:    1,
		DirectoryPath: "/Movies/ Space Dir ",
	}
	if err := req.Validate(); err != nil {
		t.Fatalf("合法目录请求校验失败：%v", err)
	}
	if req.DirectoryPath != "/Movies/ Space Dir " {
		t.Fatalf("DirectoryPath 空格被意外修改：%q", req.DirectoryPath)
	}

	if err := (&StrmWebhookDirectoryRequest{SyncPathID: 1}).Validate(); err == nil {
		t.Fatal("缺少目录标识应校验失败")
	}
	if err := (&StrmWebhookDirectoryRequest{DirectoryPath: "/a", LocalPath: "/tmp"}).Validate(); err == nil {
		t.Fatal("携带 local_path 应校验失败")
	}
}

func TestValidateIdempotencyKey(t *testing.T) {
	got, err := ValidateIdempotencyKey("  idem-123  ")
	if err != nil || got != "idem-123" {
		t.Fatalf("合法 Idempotency-Key 解析失败：got=%q err=%v", got, err)
	}
	if _, err := ValidateIdempotencyKey("bad\nkey"); err == nil {
		t.Fatal("含换行符的 Idempotency-Key 应被拒绝")
	}
}

func TestStrmResultsRequestValidate(t *testing.T) {
	for _, tc := range []struct {
		name         string
		req          StrmResultsRequest
		wantErr      bool
		wantPage     int
		wantPageSize int
	}{
		{name: "defaults", req: StrmResultsRequest{}, wantPage: 1, wantPageSize: 20},
		{name: "valid_max_page_size", req: StrmResultsRequest{Page: 1, PageSize: 100}, wantPage: 1, wantPageSize: 100},
		{name: "negative_page", req: StrmResultsRequest{Page: -1, PageSize: 20}, wantErr: true},
		{name: "negative_page_size", req: StrmResultsRequest{Page: 1, PageSize: -1}, wantErr: true},
		{name: "page_size_over_cap", req: StrmResultsRequest{Page: 1, PageSize: 101}, wantErr: true},
		{name: "page_over_cap", req: StrmResultsRequest{Page: 1000001, PageSize: 1}, wantErr: true},
		{name: "valid_status_waiting_children", req: StrmResultsRequest{Status: "waiting_children"}, wantPage: 1, wantPageSize: 20},
		{name: "invalid_status", req: StrmResultsRequest{Status: "unknown_status"}, wantErr: true},
		{name: "valid_source_manual", req: StrmResultsRequest{Source: "manual"}, wantPage: 1, wantPageSize: 20},
		{name: "invalid_source", req: StrmResultsRequest{Source: "unknown_source"}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			err := req.Validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate() err = %v, wantErr = %v", err, tc.wantErr)
			}
			if !tc.wantErr && (req.Page != tc.wantPage || req.PageSize != tc.wantPageSize) {
				t.Fatalf("normalized pagination = (%d, %d), want (%d, %d)", req.Page, req.PageSize, tc.wantPage, tc.wantPageSize)
			}
		})
	}
}
