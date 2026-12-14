package requests

import (
	"math"
	"strconv"
	"strings"
	"testing"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/platform/testfs"
)

func TestPaginationRequestValidate(t *testing.T) {
	req := PaginationRequest{}
	if err := req.Normalize(20); err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}
	if req.Page != 1 || req.PageSize != 20 {
		t.Fatalf("Normalize() = %+v", req)
	}

	req = PaginationRequest{Page: 1, PageSize: 101}
	if err := req.Normalize(20); err == nil {
		t.Fatal("Normalize() error = nil, want error")
	}

	req = PaginationRequest{Page: 1, PageSize: 1151}
	if err := req.NormalizeFileList(); err == nil {
		t.Fatal("NormalizeFileList() error = nil, want error")
	}

	req = PaginationRequest{Page: 2, PageSize: 40}
	if err := req.Normalize(20); err != nil || req.Page != 2 || req.PageSize != 40 {
		t.Fatalf("Normalize(canonical) = %+v, err = %v", req, err)
	}
}

func TestNetFileListRequestValidate(t *testing.T) {
	tests := []struct {
		name      string
		req       NetFileListRequest
		wantPage  int
		wantSize  int
		wantSort  string
		wantOrder string
		wantErr   bool
	}{
		{name: "默认分页和排序方向", req: NetFileListRequest{AccountID: 1}, wantPage: 1, wantSize: 50, wantSort: "", wantOrder: "asc"},
		{name: "允许 500 每页", req: NetFileListRequest{AccountID: 1, PaginationRequest: PaginationRequest{Page: 2, PageSize: 500}}, wantPage: 2, wantSize: 500, wantSort: "", wantOrder: "asc"},
		{name: "拒绝超过浏览器分页上限", req: NetFileListRequest{AccountID: 1, PaginationRequest: PaginationRequest{Page: 1, PageSize: 501}}, wantErr: true},
		{name: "允许刷新", req: NetFileListRequest{AccountID: 1, Refresh: true}, wantPage: 1, wantSize: 50, wantSort: "", wantOrder: "asc"},
		{name: "拒绝非法排序字段", req: NetFileListRequest{AccountID: 1, SortBy: "bad"}, wantErr: true},
		{name: "拒绝非法排序方向", req: NetFileListRequest{AccountID: 1, SortOrder: "up"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if tt.req.Page != tt.wantPage || tt.req.PageSize != tt.wantSize {
				t.Fatalf("pagination = (%d,%d), want (%d,%d)", tt.req.Page, tt.req.PageSize, tt.wantPage, tt.wantSize)
			}
			if tt.req.SortBy != tt.wantSort || tt.req.SortOrder != tt.wantOrder {
				t.Fatalf("sort = (%s,%s), want (%s,%s)", tt.req.SortBy, tt.req.SortOrder, tt.wantSort, tt.wantOrder)
			}
		})
	}
}

func TestIDListRequestValidate(t *testing.T) {
	t.Run("ID 列表去重通过", func(t *testing.T) {
		req := IDListRequest{IDs: []uint{2, 1, 2}}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
		if got := req.NormalizedIDs(); len(got) != 2 || got[0] != 2 || got[1] != 1 {
			t.Fatalf("NormalizedIDs() = %+v", got)
		}
	})

	t.Run("ID 列表包含 0 失败", func(t *testing.T) {
		req := IDListRequest{IDs: []uint{1, 0}}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})
}

func TestParsePositiveIDRequest(t *testing.T) {
	tests := []struct {
		name    string
		rawID   string
		wantID  uint
		wantErr bool
	}{
		{name: "合法路径 ID 通过", rawID: "12", wantID: 12},
		{name: "路径 ID 会去除首尾空白", rawID: " 12 ", wantID: 12},
		{name: "路径 ID 为空失败", rawID: " ", wantErr: true},
		{name: "路径 ID 非数字失败", rawID: "bad", wantErr: true},
		{name: "路径 ID 为 0 失败", rawID: "0", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := ParsePositiveIDRequest(tt.rawID)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParsePositiveIDRequest() error = %v, wantErr %v", err, tt.wantErr)
			}
			if req.ID != tt.wantID {
				t.Fatalf("ID = %d, want %d", req.ID, tt.wantID)
			}
		})
	}
}

func TestAssociationRequestValidate(t *testing.T) {
	t.Run("同步路径关联允许清空刮削路径", func(t *testing.T) {
		req := SaveRelScrapePathRequest{SyncPathID: 1, ScrapePathIDs: []uint{}}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
		if got := req.NormalizedScrapePathIDs(); len(got) != 0 {
			t.Fatalf("NormalizedScrapePathIDs() = %+v, want empty", got)
		}
	})

	t.Run("同步路径关联去重并校验 sync_path_id", func(t *testing.T) {
		req := SaveRelScrapePathRequest{SyncPathID: 2, ScrapePathIDs: []uint{5, 6, 5}}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
		if got := req.NormalizedScrapePathIDs(); len(got) != 2 || got[0] != 5 || got[1] != 6 {
			t.Fatalf("NormalizedScrapePathIDs() = %+v, want [5 6]", got)
		}

		missingSyncPath := SaveRelScrapePathRequest{ScrapePathIDs: []uint{5}}
		if err := missingSyncPath.Validate(); err == nil {
			t.Fatal("Validate(missing sync_path_id) error = nil, want error")
		}
	})

	t.Run("刮削路径关联允许清空同步路径", func(t *testing.T) {
		req := SaveScrapeStrmPathRequest{ScrapePathID: 1, SyncPathIDs: []uint{}}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
		if got := req.NormalizedSyncPathIDs(); len(got) != 0 {
			t.Fatalf("NormalizedSyncPathIDs() = %+v, want empty", got)
		}
	})

	t.Run("刮削路径关联去重重复同步目录 ID", func(t *testing.T) {
		req := SaveScrapeStrmPathRequest{ScrapePathID: 1, SyncPathIDs: []uint{2, 2, 3}}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
		if got := req.NormalizedSyncPathIDs(); len(got) != 2 || got[0] != 2 || got[1] != 3 {
			t.Fatalf("NormalizedSyncPathIDs() = %+v, want [2 3]", got)
		}
	})

	t.Run("查询刮削路径关联同步目录校验正 ID", func(t *testing.T) {
		if err := (GetScrapeStrmPathsRequest{ScrapePathID: 1}).Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
		if err := (GetScrapeStrmPathsRequest{ScrapePathID: 0}).Validate(); err == nil {
			t.Fatal("Validate(0) error = nil, want error")
		}
	})

	t.Run("关联列表包含 0 失败", func(t *testing.T) {
		req := SaveRelScrapePathRequest{SyncPathID: 1, ScrapePathIDs: []uint{1, 0}}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})
}

func TestScrapeRecordsRequestValidate(t *testing.T) {
	t.Run("默认分页", func(t *testing.T) {
		req := ScrapeRecordsRequest{}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
		if req.Page != 1 || req.PageSize != 100 {
			t.Fatalf("defaults = (%d, %d), want (1, 100)", req.Page, req.PageSize)
		}
	})

	t.Run("规范 page_size 生效", func(t *testing.T) {
		req := ScrapeRecordsRequest{Page: 2, PageSize: 25}
		if err := req.Validate(); err != nil || req.Page != 2 || req.PageSize != 25 {
			t.Fatalf("got = (%d, %d), err = %v", req.Page, req.PageSize, err)
		}
	})

	t.Run("非法页码和页大小返回字段错误", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			req  ScrapeRecordsRequest
		}{
			{name: "负页码", req: ScrapeRecordsRequest{Page: -1}},
			{name: "负规范页大小", req: ScrapeRecordsRequest{PageSize: -1}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := tc.req.Validate(); err == nil {
					t.Fatal("Validate() error = nil, want error")
				}
			})
		}
	})
}

func TestCatchUpLogsRequestValidate(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	for _, tc := range []struct {
		name      string
		req       CatchUpLogsRequest
		wantLimit int
		wantErr   bool
	}{
		{name: "默认 limit 500", req: CatchUpLogsRequest{LogFileRequest: LogFileRequest{Path: "app.log"}, Cursor: 0}, wantLimit: 500},
		{name: "合法显式 limit", req: CatchUpLogsRequest{LogFileRequest: LogFileRequest{Path: "app.log"}, Cursor: 12, Limit: intPtr(1000)}, wantLimit: 1000},
		{name: "非法路径", req: CatchUpLogsRequest{LogFileRequest: LogFileRequest{Path: "../app.log"}}, wantErr: true},
		{name: "负游标", req: CatchUpLogsRequest{LogFileRequest: LogFileRequest{Path: "app.log"}, Cursor: -1}, wantErr: true},
		{name: "显式零 limit 拒绝", req: CatchUpLogsRequest{LogFileRequest: LogFileRequest{Path: "app.log"}, Limit: intPtr(0)}, wantErr: true},
		{name: "超过上限 limit 拒绝", req: CatchUpLogsRequest{LogFileRequest: LogFileRequest{Path: "app.log"}, Limit: intPtr(1001)}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.req.Validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tc.wantErr)
			}
			if !tc.wantErr && tc.req.NormalizedLimit() != tc.wantLimit {
				t.Fatalf("NormalizedLimit() = %d, want %d", tc.req.NormalizedLimit(), tc.wantLimit)
			}
		})
	}
}

func TestIDCSVRequestValidate(t *testing.T) {
	t.Run("逗号 ID 列表通过并去重", func(t *testing.T) {
		req := IDCSVRequest{IDs: "2,1,2"}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
		if got := req.NormalizedIDs(); len(got) != 2 || got[0] != 2 || got[1] != 1 {
			t.Fatalf("NormalizedIDs() = %+v", got)
		}
	})

	t.Run("逗号 ID 列表包含 0 失败", func(t *testing.T) {
		req := IDCSVRequest{IDs: "1,0"}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("32 位平台拒绝超过 uint 范围的 ID", func(t *testing.T) {
		if strconv.IntSize != 32 {
			t.Skip("仅在 32 位平台验证 uint 截断风险")
		}
		req := IDCSVRequest{IDs: "4294967297"}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})
}

func TestPathRequestValidate(t *testing.T) {
	t.Run("创建本地目录通过", func(t *testing.T) {
		req := CreateDirRequest{SourceType: models.SourceTypeLocal, ParentID: "/tmp", Name: "movies"}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("远程创建目录缺少账号失败", func(t *testing.T) {
		req := CreateDirRequest{SourceType: models.SourceType115, ParentID: "0", Name: "movies"}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("文件夹名路径穿越失败", func(t *testing.T) {
		req := CreateDirRequest{SourceType: models.SourceTypeLocal, ParentID: "/tmp", Name: ".."}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})
}

func TestLogRequestValidate(t *testing.T) {
	oldSyncLogDir := helpers.GlobalConfig.Log.SyncLogDir
	t.Cleanup(func() { helpers.GlobalConfig.Log.SyncLogDir = oldSyncLogDir })
	helpers.GlobalConfig.Log.SyncLogDir = "logs/sync"

	t.Run("旧日志请求通过", func(t *testing.T) {
		req := OldLogsRequest{Path: "app.log", Limit: 100, Direction: "forward"}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("日志路径穿越失败", func(t *testing.T) {
		req := LogFileRequest{Path: "../app.log"}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("同步任务日志子目录通过", func(t *testing.T) {
		req := OldLogsRequest{Path: "sync/sync_5.log", Limit: 100, Direction: "forward"}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("旧同步任务日志子目录兼容通过", func(t *testing.T) {
		req := OldLogsRequest{Path: "libs/sync_5.log", Limit: 100, Direction: "forward"}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("日志多级子目录失败", func(t *testing.T) {
		req := OldLogsRequest{Path: "sync/nested/sync_5.log", Limit: 100, Direction: "forward"}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("日志非白名单子目录失败", func(t *testing.T) {
		req := OldLogsRequest{Path: "tmp/app.log", Limit: 100, Direction: "forward"}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("旧日志 pos=-1 允许而 pos=-2 拒绝", func(t *testing.T) {
		validReq := OldLogsRequest{Path: "app.log", Pos: -1, Limit: 100, Direction: "backward"}
		if err := validReq.Validate(); err != nil {
			t.Fatalf("Validate(pos=-1) error = %v, want nil", err)
		}
		invalidReq := OldLogsRequest{Path: "app.log", Pos: -2, Limit: 100, Direction: "backward"}
		if err := invalidReq.Validate(); err == nil {
			t.Fatal("Validate(pos=-2) error = nil, want error")
		}
	})
}

func TestUpdateRequestValidate(t *testing.T) {
	req := UpdateVersionRequest{Version: "v1.2.3"}
	if err := req.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	req = UpdateVersionRequest{Version: "latest"}
	if err := req.Validate(); err == nil {
		t.Fatal("Validate() error = nil, want error")
	}
}

func TestTmpImageRequestValidate(t *testing.T) {
	req := TmpImageRequest{Path: "poster.jpg", MediaType: models.MediaTypeMovie}
	if err := req.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	req = TmpImageRequest{Path: testfs.LocalPath("/etc/passwd"), MediaType: models.MediaTypeMovie}
	if err := req.Validate(); err == nil {
		t.Fatal("Validate() error = nil, want error")
	}
}

func TestQueueStatsRequestValidate(t *testing.T) {
	req := QueueStatsRequest{TimeWindow: 3600, StartDate: "2026-06-01", EndDate: "2026-06-15"}
	if err := req.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	req = QueueStatsRequest{TimeWindow: 59}
	if err := req.Validate(); err == nil {
		t.Fatal("Validate() error = nil, want error")
	}
}

func TestFileBatchRequestValidate(t *testing.T) {
	t.Run("根目录下的空格名称不是根路径", func(t *testing.T) {
		if err := (DeleteFilesRequest{AccountID: 1, FileIDs: []string{"/ "}}).Validate(); err != nil {
			t.Fatalf("合法路径被拒绝：%v", err)
		}
	})

	t.Run("路径型 ID 保留空白并按原文去重", func(t *testing.T) {
		for _, source := range []models.SourceType{models.SourceTypeBaiduPan, models.SourceTypeOpenList} {
			t.Run(string(source), func(t *testing.T) {
				ids := []string{"/Movies/a.mkv ", "/Movies/a.mkv", "/Movies/a.mkv "}
				deletion := DeleteFilesRequest{AccountID: 1, FileIDs: ids}
				transfer := MoveFilesRequest{AccountID: 1, FileIDs: ids, TargetParentID: "/target "}
				for _, got := range [][]string{deletion.NormalizedFileIDs(source), transfer.NormalizedFileIDs(source)} {
					if len(got) != 2 || got[0] != ids[0] || got[1] != ids[1] {
						t.Fatalf("文件身份被修改：%q", got)
					}
				}
				if ids[0] != "/Movies/a.mkv " {
					t.Fatal("原始请求被修改")
				}
			})
		}
	})

	t.Run("批量删除通过并去重", func(t *testing.T) {
		req := DeleteFilesRequest{AccountID: 1, FileIDs: []string{" 11 ", "11", "12"}}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
		got := req.NormalizedFileIDs(models.SourceType115)
		if len(got) != 2 || got[0] != "11" || got[1] != "12" {
			t.Fatalf("NormalizedFileIDs() = %+v", got)
		}
	})

	t.Run("批量删除空列表失败", func(t *testing.T) {
		req := DeleteFilesRequest{AccountID: 1}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("批量删除包含无效 ID 失败", func(t *testing.T) {
		for _, fileIDs := range [][]string{{""}, {"0"}, {"/"}, {"1", "  "}} {
			req := DeleteFilesRequest{AccountID: 1, FileIDs: fileIDs}
			if err := req.Validate(); err == nil {
				t.Fatalf("Validate() error = nil, want error for %v", fileIDs)
			}
		}
	})

	t.Run("批量删除超过单页上限失败", func(t *testing.T) {
		fileIDs := make([]string, maxBatchFileIDs+1)
		for i := range fileIDs {
			fileIDs[i] = strconv.Itoa(i + 1)
		}
		req := DeleteFilesRequest{AccountID: 1, FileIDs: fileIDs}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("批量移动通过", func(t *testing.T) {
		req := MoveFilesRequest{AccountID: 1, FileIDs: []string{"1"}, TargetParentID: "0"}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("批量移动缺少目标目录失败", func(t *testing.T) {
		req := MoveFilesRequest{AccountID: 1, FileIDs: []string{"1"}, TargetParentID: " "}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("批量复制通过", func(t *testing.T) {
		req := CopyFilesRequest{AccountID: 1, FileIDs: []string{"1"}, TargetParentID: "/dest"}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("批量复制缺少账号失败", func(t *testing.T) {
		req := CopyFilesRequest{FileIDs: []string{"1"}, TargetParentID: "/dest"}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})

	t.Run("重命名通过", func(t *testing.T) {
		req := RenameFileRequest{AccountID: 1, FileID: "11", NewName: " 新名称.mkv "}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("重命名非法新名称失败", func(t *testing.T) {
		for _, newName := range []string{"", "  ", ".", "..", "a/b", "a\\b", "a\x00b"} {
			req := RenameFileRequest{AccountID: 1, FileID: "11", NewName: newName}
			if err := req.Validate(); err == nil {
				t.Fatalf("Validate() error = nil, want error for %q", newName)
			}
		}
	})

	t.Run("重命名保留根文件 ID 校验", func(t *testing.T) {
		req := RenameFileRequest{AccountID: 1, FileID: "0", NewName: "新名称"}
		if err := req.Validate(); err == nil {
			t.Fatal("Validate() error = nil, want error")
		}
	})
}

func TestConnectionDTOsValidate(t *testing.T) {
	for _, tc := range []struct {
		name     string
		validate func() error
		wantErr  bool
	}{
		{
			name:     "account_id_valid",
			validate: func() error { return AccountIDRequest{AccountID: 1}.Validate() },
		},
		{
			name:     "account_id_zero_invalid",
			validate: func() error { return AccountIDRequest{AccountID: 0}.Validate() },
			wantErr:  true,
		},
		{
			name: "oauth_url_valid",
			validate: func() error {
				return OAuthURLRequest{AccountID: 1, RedirectURL: "https://example.com/callback"}.Validate()
			},
		},
		{
			name:     "oauth_url_invalid_scheme",
			validate: func() error { return OAuthURLRequest{AccountID: 1, RedirectURL: "ftp://example.com"}.Validate() },
			wantErr:  true,
		},
		{
			name:     "oauth_confirm_missing_data_and_payload",
			validate: func() error { return OAuthConfirmRequest{AccountID: 1}.Validate() },
			wantErr:  true,
		},
		{
			name:     "oauth_confirm_valid_data",
			validate: func() error { return OAuthConfirmRequest{AccountID: 1, Data: "opaque"}.Validate() },
		},
		{
			name:     "oauth_status_valid",
			validate: func() error { return OAuthStatusRequest{AccountID: 1, State: "state"}.Validate() },
		},
		{
			name:     "oauth_status_empty_state_invalid",
			validate: func() error { return OAuthStatusRequest{AccountID: 1, State: " "}.Validate() },
			wantErr:  true,
		},
		{
			name:     "clean_request_stats_valid",
			validate: func() error { return CleanRequestStatsRequest{Days: 30}.Validate() },
		},
		{
			name:     "clean_request_stats_zero_invalid",
			validate: func() error { return CleanRequestStatsRequest{Days: 0}.Validate() },
			wantErr:  true,
		},
		{
			name:     "clean_request_stats_over_limit_invalid",
			validate: func() error { return CleanRequestStatsRequest{Days: 366}.Validate() },
			wantErr:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate() err = %v, wantErr = %v", err, tc.wantErr)
			}
		})
	}
}

func TestHighBitUintIDRejectedAcrossRequests(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("high-bit 64-bit uint IDs only apply on 64-bit platforms")
	}
	highBitRaw := uint64(math.MaxInt64) + 1
	highBit := uint(highBitRaw)
	highBitStr := strconv.FormatUint(highBitRaw, 10)
	highBitPtr := func() *uint {
		v := highBit
		return &v
	}

	if _, err := ParsePositiveIDRequest(highBitStr); err == nil {
		t.Fatal("ParsePositiveIDRequest(1<<63) expected error")
	}
	if _, err := ParsePositiveIDRequest(strconv.FormatUint(math.MaxInt64, 10)); err != nil {
		t.Fatalf("ParsePositiveIDRequest(MaxInt64) error = %v", err)
	}

	cases := []struct {
		name     string
		validate func() error
	}{
		{name: "positive_id_request", validate: func() error { return PositiveIDRequest{ID: highBit}.Validate() }},
		{name: "id_list_request", validate: func() error { return IDListRequest{IDs: []uint{1, highBit}}.Validate() }},
		{name: "id_csv_request", validate: func() error {
			req := IDCSVRequest{IDs: "1," + highBitStr}
			return req.Validate()
		}},
		{name: "save_rel_scrape_path_sync_path_id", validate: func() error {
			return SaveRelScrapePathRequest{SyncPathID: highBit}.Validate()
		}},
		{name: "save_rel_scrape_path_item", validate: func() error {
			return SaveRelScrapePathRequest{SyncPathID: 1, ScrapePathIDs: []uint{highBit}}.Validate()
		}},
		{name: "save_scrape_strm_path_id", validate: func() error {
			return SaveScrapeStrmPathRequest{ScrapePathID: highBit}.Validate()
		}},
		{name: "save_scrape_strm_path_item", validate: func() error {
			return SaveScrapeStrmPathRequest{ScrapePathID: 1, SyncPathIDs: []uint{highBit}}.Validate()
		}},
		{name: "movie_category_id", validate: func() error {
			return MovieCategoryRequest{ID: highBit, Name: "Movies"}.Validate()
		}},
		{name: "tvshow_category_id", validate: func() error {
			return TVShowCategoryRequest{ID: highBit, Name: "Shows"}.Validate()
		}},
		{name: "backup_restore_record_id", validate: func() error {
			return BackupRestoreRequest{RecordID: highBit}.Validate()
		}},
		{name: "openlist_account_id", validate: func() error {
			req := CreateOpenListAccountRequest{ID: highBit, BaseURL: "https://ol.example.com", Token: "tok"}
			return req.Validate()
		}},
		{name: "strm_results_id", validate: func() error {
			req := StrmResultsRequest{ID: highBit}
			return req.Validate()
		}},
		{name: "strm_results_parent_task_id", validate: func() error {
			req := StrmResultsRequest{ParentTaskID: highBit}
			return req.Validate()
		}},
		{name: "strm_results_upload_task_id", validate: func() error {
			req := StrmResultsRequest{UploadTaskID: highBit}
			return req.Validate()
		}},
		{name: "strm_results_sync_path_id", validate: func() error {
			req := StrmResultsRequest{SyncPathID: highBit}
			return req.Validate()
		}},
		{name: "strm_results_directory_upload_rule_id", validate: func() error {
			req := StrmResultsRequest{DirectoryUploadRuleID: highBit}
			return req.Validate()
		}},
		{name: "strm_webhook_file_sync_path_id", validate: func() error {
			req := StrmWebhookFileRequest{SyncPathID: highBit, RemotePath: "/movies/a.mkv"}
			return req.Validate()
		}},
		{name: "strm_webhook_file_account_id", validate: func() error {
			req := StrmWebhookFileRequest{AccountID: highBit, RemotePath: "/movies/a.mkv"}
			return req.Validate()
		}},
		{name: "strm_webhook_file_rule_id", validate: func() error {
			req := StrmWebhookFileRequest{DirectoryUploadRuleID: highBitPtr(), RemotePath: "/movies/a.mkv"}
			return req.Validate()
		}},
		{name: "strm_webhook_batch_sync_path_id", validate: func() error {
			req := StrmWebhookFileBatchRequest{SyncPathID: highBit, Items: []StrmWebhookFileItemRequest{{RemotePath: "/a.mkv"}}}
			return req.Validate()
		}},
		{name: "strm_webhook_batch_account_id", validate: func() error {
			req := StrmWebhookFileBatchRequest{AccountID: highBit, Items: []StrmWebhookFileItemRequest{{RemotePath: "/a.mkv"}}}
			return req.Validate()
		}},
		{name: "strm_webhook_directory_sync_path_id", validate: func() error {
			req := StrmWebhookDirectoryRequest{SyncPathID: highBit, DirectoryPath: "/movies"}
			return req.Validate()
		}},
		{name: "strm_webhook_directory_account_id", validate: func() error {
			req := StrmWebhookDirectoryRequest{AccountID: highBit, DirectoryPath: "/movies"}
			return req.Validate()
		}},
		{name: "list_directory_uploads_sync_path_id", validate: func() error {
			req := ListDirectoryUploadsRequest{SyncPathID: highBitPtr()}
			return req.Validate()
		}},
		{name: "list_directory_uploads_account_id", validate: func() error {
			req := ListDirectoryUploadsRequest{AccountID: highBitPtr()}
			return req.Validate()
		}},
		{name: "save_directory_upload_sync_path_id", validate: func() error {
			req := SaveDirectoryUploadRequest{SyncPathID: highBitPtr(), MonitorPath: "/a", RemoteRootPath: "/b"}
			return req.Validate()
		}},
		{name: "save_directory_upload_account_id", validate: func() error {
			req := SaveDirectoryUploadRequest{AccountID: highBit, MonitorPath: "/a", RemoteRootPath: "/b"}
			return req.Validate()
		}},
		{name: "bind_directory_upload_sync_path_id", validate: func() error {
			req := BindDirectoryUploadRequest{SyncPathID: highBit}
			return req.Validate()
		}},
		{name: "notification_status_channel_id", validate: func() error {
			return UpdateNotificationChannelStatusRequest{ChannelID: highBit, IsEnabled: true}.Validate()
		}},
		{name: "notification_rule_channel_id", validate: func() error {
			return UpdateNotificationRuleRequest{ChannelID: highBit, EventType: "system_alert"}.Validate()
		}},
		{name: "notification_telegram_update_channel_id", validate: func() error {
			return UpdateTelegramChannelRequest{ChannelID: highBit, ChannelName: "tg"}.Validate()
		}},
		{name: "notification_meow_update_channel_id", validate: func() error {
			return UpdateMeoWChannelRequest{ChannelID: highBit, ChannelName: "meow"}.Validate()
		}},
		{name: "notification_bark_update_channel_id", validate: func() error {
			return UpdateBarkChannelRequest{ChannelID: highBit, ChannelName: "bark"}.Validate()
		}},
		{name: "notification_serverchan_update_channel_id", validate: func() error {
			return UpdateServerChanChannelRequest{ChannelID: highBit, ChannelName: "sc"}.Validate()
		}},
		{name: "notification_webhook_create_channel_id", validate: func() error {
			req := CustomWebhookChannelRequest{
				ChannelID:   highBit,
				ChannelName: "hook",
				Endpoint:    "https://example.com/hook",
				Method:      "POST",
				Format:      "text",
				Template:    "hello",
			}
			return req.ValidateCreate()
		}},
		{name: "notification_webhook_update_channel_id", validate: func() error {
			req := CustomWebhookChannelRequest{ChannelID: highBit, Endpoint: "https://example.com/hook"}
			return req.ValidateUpdate("GET", "")
		}},
		{name: "sync_path_local_account_id", validate: func() error {
			return SyncPathRequest{
				SourceType: models.SourceTypeLocal,
				AccountID:  highBit,
				BaseCid:    "/media",
				LocalPath:  "/strm",
				RemotePath: "/media",
			}.Validate()
		}},
		{name: "sync_path_cloud_account_id", validate: func() error {
			return SyncPathRequest{
				SourceType: models.SourceType115,
				AccountID:  highBit,
				BaseCid:    "123",
				LocalPath:  "/strm",
				RemotePath: "/media",
			}.Validate()
		}},
		{name: "path_list_local_account_id", validate: func() error {
			req := PathListRequest{SourceType: models.SourceTypeLocal, AccountID: highBit}
			return req.Validate()
		}},
		{name: "create_dir_local_account_id", validate: func() error {
			return CreateDirRequest{SourceType: models.SourceTypeLocal, AccountID: highBit, Name: "movies"}.Validate()
		}},
		{name: "emby_path_mapping_sync_path_id", validate: func() error {
			mappings := []models.EmbyPathMapping{{
				EmbyRoot:   "/emby",
				LocalRoot:  testfs.LocalPath("/local"),
				SyncPathID: highBit,
			}}
			return UpdateEmbyConfigRequest{PathMappings: &mappings}.Validate()
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.validate(); err == nil {
				t.Fatalf("%s: expected error for high-bit uint ID %s", tc.name, highBitStr)
			}
		})
	}
}

func TestBatchIDCountCap(t *testing.T) {
	makeIDs := func(n int) []uint {
		ids := make([]uint, n)
		for i := range ids {
			ids[i] = uint(i + 1)
		}
		return ids
	}
	makeCSV := func(n int) string {
		var b strings.Builder
		for i := range n {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.Itoa(i + 1))
		}
		return b.String()
	}

	atCapIDs := makeIDs(MaxBatchIDCount)
	overCapIDs := makeIDs(MaxBatchIDCount + 1)

	if err := (IDListRequest{IDs: atCapIDs}).Validate(); err != nil {
		t.Fatalf("IDListRequest at cap (%d) error = %v", MaxBatchIDCount, err)
	}
	if err := (IDListRequest{IDs: overCapIDs}).Validate(); err == nil {
		t.Fatalf("IDListRequest over cap (%d) expected error", MaxBatchIDCount+1)
	}

	csvAtCap := IDCSVRequest{IDs: makeCSV(MaxBatchIDCount)}
	if err := csvAtCap.Validate(); err != nil {
		t.Fatalf("IDCSVRequest at cap (%d) error = %v", MaxBatchIDCount, err)
	}
	csvOverCap := IDCSVRequest{IDs: makeCSV(MaxBatchIDCount + 1)}
	if err := csvOverCap.Validate(); err == nil {
		t.Fatalf("IDCSVRequest over cap (%d) expected error", MaxBatchIDCount+1)
	}

	if err := (SaveRelScrapePathRequest{SyncPathID: 1, ScrapePathIDs: atCapIDs}).Validate(); err != nil {
		t.Fatalf("SaveRelScrapePathRequest at cap error = %v", err)
	}
	if err := (SaveRelScrapePathRequest{SyncPathID: 1, ScrapePathIDs: overCapIDs}).Validate(); err == nil {
		t.Fatal("SaveRelScrapePathRequest over cap expected error")
	}

	if err := (SaveScrapeStrmPathRequest{ScrapePathID: 1, SyncPathIDs: atCapIDs}).Validate(); err != nil {
		t.Fatalf("SaveScrapeStrmPathRequest at cap error = %v", err)
	}
	if err := (SaveScrapeStrmPathRequest{ScrapePathID: 1, SyncPathIDs: overCapIDs}).Validate(); err == nil {
		t.Fatal("SaveScrapeStrmPathRequest over cap expected error")
	}
}
