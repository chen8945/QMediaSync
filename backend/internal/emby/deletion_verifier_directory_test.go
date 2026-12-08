package emby

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"qmediasync/internal/models"
	"qmediasync/internal/testfs"
)

func TestEmbyDirectoryLiveRetentionUsesDirectPhysicalIdentity(t *testing.T) {
	for _, test := range []struct {
		name        string
		source      models.SourceType
		ledger      bool
		childDir    bool
		otherID     bool
		wantAllowed bool
	}{
		{name: "115 stale ledger stable ID", source: models.SourceType115, ledger: true},
		{name: "115 missing local association", source: models.SourceType115},
		{name: "Baidu stale path ledger uses fsid", source: models.SourceTypeBaiduPan, ledger: true},
		{name: "Baidu missing local association", source: models.SourceTypeBaiduPan},
		{name: "other account identity cannot match", source: models.SourceType115, ledger: true, otherID: true, wantAllowed: true},
		{name: "child directory is not recursively inspected", source: models.SourceType115, ledger: true, childDir: true, wantAllowed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newDeletionVerificationFixture(t)
			scope := models.EmbyDirectoryScope{LocalPath: testfs.LocalPath("/media/Show"), Root: models.EmbyFrozenFile{SourceType: test.source, AccountID: 1, AccountIdentity: "owner", FileID: "2", Path: "/cloud", FileName: "Show"}}
			child := models.EmbyRemoteFile{FileID: "20", ParentID: "2", Path: "/cloud/Show", FileName: "renamed.mkv", IsDir: test.childDir}
			if !test.ledger && test.source == models.SourceType115 {
				child.PickCode = "live"
			}
			code := "live"
			if test.source == models.SourceTypeBaiduPan {
				code = "20"
			}
			if test.ledger {
				file := models.SyncFile{SourceType: test.source, AccountId: 1, FileId: "20", RemoteObjectId: "20", RemoteDirPath: "/cloud/Old", FileName: "old.mkv", V115PickCode: code}
				if test.source == models.SourceTypeBaiduPan {
					file.FileId = path.Join(file.RemoteDirPath, file.FileName)
					file.RemoteObjectId = code
					file.V115PickCode = ""
				}
				if test.otherID {
					foreign := file
					foreign.AccountId = 2
					if err := f.conn.Create(&foreign).Error; err != nil {
						t.Fatal(err)
					}
					file.FileId = "30"
					file.RemoteObjectId = "30"
				}
				if err := f.conn.Create(&file).Error; err != nil {
					t.Fatal(err)
				}
			}
			provider := &cleanupWorkerProvider{webhookTestProvider: &webhookTestProvider{files: map[string]models.EmbyRemoteFile{child.FileID: child}}}
			ctx := models.WithEmbyDirectoryProvider(t.Context(), provider)
			snapshot := models.EmbyItemSnapshot{Item: models.EmbyMediaItem{MediaServerType: models.MediaServerEmby, ItemId: "9", Path: "/media/Other/live.strm"}, Sources: []models.EmbySnapshotSource{{Path: "http://qms/stream?pickcode=" + code, PickCode: code}}}
			err := verifyEmbyDirectoryLiveItems(ctx, scope, []models.EmbyItemSnapshot{snapshot})
			if (err == nil) != test.wantAllowed {
				t.Fatalf("allowed=%t err=%v", test.wantAllowed, err)
			}
			if provider.listCalls != 1 || len(provider.statCalls) != 0 {
				t.Fatalf("unexpected recursion or details: lists=%d stats=%v", provider.listCalls, provider.statCalls)
			}
		})
	}
}

type embyDirectoryListingFailureProvider struct {
	*webhookTestProvider
	err error
}

func (p embyDirectoryListingFailureProvider) List(context.Context, models.EmbyFrozenFile) ([]models.EmbyRemoteFile, error) {
	return nil, p.err
}

func TestEmbyDirectoryLiveRetentionRequiresSuccessfulListing(t *testing.T) {
	failure := errors.New("list unavailable")
	provider := embyDirectoryListingFailureProvider{webhookTestProvider: &webhookTestProvider{}, err: failure}
	ctx := models.WithEmbyDirectoryProvider(t.Context(), provider)
	scope := models.EmbyDirectoryScope{LocalPath: testfs.LocalPath("/media/Show"), Root: models.EmbyFrozenFile{SourceType: models.SourceType115, AccountID: 1, Path: "/cloud", FileName: "Show"}}
	if err := verifyEmbyDirectoryLiveItems(ctx, scope, nil); !errors.Is(err, failure) {
		t.Fatalf("empty live inventory hid listing failure: %v", err)
	}
}

func TestEmbyDirectoryLiveRetentionReusesSeparateDirectoryListings(t *testing.T) {
	provider := &cleanupWorkerProvider{webhookTestProvider: &webhookTestProvider{files: map[string]models.EmbyRemoteFile{}}}
	ctx, release, err := models.BeginEmbyDeletionExecution(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx = models.WithEmbyDirectoryProvider(ctx, provider)
	for range 3 {
		for _, name := range []string{"First", "Second", "Third"} {
			scope := models.EmbyDirectoryScope{LocalPath: testfs.LocalPath(path.Join("/media", name)), Root: models.EmbyFrozenFile{SourceType: models.SourceType115, AccountID: 1, AccountIdentity: "owner", FileID: name, Path: "/cloud", FileName: name}}
			if err := verifyEmbyDirectoryLiveItems(ctx, scope, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	if provider.listCalls != 3 || len(provider.statCalls) != 0 {
		t.Fatalf("expected one direct listing per directory: lists=%d stats=%v", provider.listCalls, provider.statCalls)
	}
}

func TestEmbyDirectoryLiveRetentionUsesMappedEmbyPaths(t *testing.T) {
	for _, tc := range []struct {
		name, root, item, source string
		allowed                  bool
	}{
		{name: "POSIX inside", root: "/emby", item: "/emby/Feature/live.strm"},
		{name: "POSIX outside", root: "/emby", item: "/emby/Other/live.strm", allowed: true},
		{name: "Windows inside", root: `D:\Media`, item: `d:\media\Feature\live.strm`},
		{name: "Windows outside", root: `D:\Media`, item: `D:\Media\Other\live.strm`, allowed: true},
		{name: "Windows source inside", root: `D:\Media`, item: `D:\Media\Other\live.strm`, source: `d:\media\Feature\live.mkv`},
		{name: "Windows traversal", root: `D:\Media`, item: `D:\Media\Other\..\Feature\live.strm`},
		{name: "UNC inside", root: `\\NAS\Media`, item: `\\nas\media\Feature\live.strm`},
		{name: "UNC outside", root: `\\NAS\Media`, item: `\\nas\media\Other\live.strm`, allowed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &cleanupWorkerProvider{webhookTestProvider: &webhookTestProvider{files: map[string]models.EmbyRemoteFile{}}}
			ctx := models.WithEmbyDirectoryProvider(t.Context(), provider)
			scope := models.EmbyDirectoryScope{LocalPath: testfs.LocalPath("/qms/Feature"), Root: models.EmbyFrozenFile{
				SourceType: models.SourceType115, AccountID: 1, AccountIdentity: "owner", FileID: "2", Path: "/cloud", FileName: "Feature", LocalRoot: testfs.LocalPath("/qms"),
				Reference: models.EmbySTRMReference{EmbyPath: tc.root + "/Feature/original.strm", EmbyRoot: tc.root},
			}}
			source := tc.source
			if source == "" {
				source = tc.item
			}
			snapshot := models.EmbyItemSnapshot{Item: models.EmbyMediaItem{MediaServerType: models.MediaServerEmby, ItemId: "9", Path: tc.item}, Sources: []models.EmbySnapshotSource{{Path: source}}}
			err := verifyEmbyDirectoryLiveItems(ctx, scope, []models.EmbyItemSnapshot{snapshot})
			if (err == nil) != tc.allowed {
				t.Fatalf("mapped directory allowed=%t err=%v", tc.allowed, err)
			}
		})
	}
}

func TestEmbyDirectorySourceLedgerPaginationMultiPageExactNoSkipsOrDuplicates(t *testing.T) {
	for _, tc := range []struct {
		name        string
		total       int
		wantQueries int64
	}{
		{name: "non_multiple_3_pages", total: embyDirectorySourceLedgerPageSize*2 + 250, wantQueries: 3},
		{name: "exact_boundary_2_pages_plus_eof", total: embyDirectorySourceLedgerPageSize * 2, wantQueries: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeletionVerificationFixture(t)
			batch := make([]models.SyncFile, 0, tc.total+20)
			for i := 1; i <= tc.total; i++ {
				batch = append(batch, models.SyncFile{
					SourceType:    models.SourceType115,
					AccountId:     1,
					FileId:        fmt.Sprintf("fid-%d", i),
					RemoteDirPath: "/cloud/Library",
					FileName:      fmt.Sprintf("movie-%04d.mkv", i),
					V115PickCode:  fmt.Sprintf("pc-%04d", i),
				})
			}
			// 混入其他账号与空 pick_code 记录，验证不会泄露进入结果或干扰游标。
			for i := 1; i <= 10; i++ {
				batch = append(batch, models.SyncFile{
					SourceType:    models.SourceType115,
					AccountId:     2,
					FileId:        fmt.Sprintf("other-acc-%d", i),
					RemoteDirPath: "/cloud/Library",
					FileName:      fmt.Sprintf("other-%d.mkv", i),
					V115PickCode:  fmt.Sprintf("other-pc-%d", i),
				})
				batch = append(batch, models.SyncFile{
					SourceType:    models.SourceType115,
					AccountId:     1,
					FileId:        fmt.Sprintf("empty-pc-%d", i),
					RemoteDirPath: "/cloud/Library",
					FileName:      fmt.Sprintf("empty-%d.mkv", i),
					V115PickCode:  "",
				})
			}
			if err := f.conn.CreateInBatches(&batch, 200).Error; err != nil {
				t.Fatal(err)
			}
			// 制造主键 ID 断层，验证主键游标 id > lastID 在存在删除空洞时依然无遗漏无重复。
			if err := f.conn.Where("v115_pick_code IN ?", []string{"pc-0005", "pc-0500", "pc-0501"}).Delete(&models.SyncFile{}).Error; err != nil {
				t.Fatal(err)
			}
			deleted := map[string]bool{"pc-0005": true, "pc-0500": true, "pc-0501": true}
			wantCount := tc.total - len(deleted)

			var queries atomic.Int64
			if err := f.conn.Callback().Query().Before("gorm:query").Register("count_paginated_ledger_reads", func(tx *gorm.DB) {
				if tx.Statement.Table == "sync_files" {
					queries.Add(1)
				}
			}); err != nil {
				t.Fatal(err)
			}

			root := models.EmbyFrozenFile{SourceType: models.SourceType115, AccountID: 1}
			all, err := embyDirectorySourceLedger(t.Context(), root, nil)
			if err != nil {
				t.Fatalf("embyDirectorySourceLedger failed: %v", err)
			}
			if got := queries.Load(); got != tc.wantQueries && !(tc.total%embyDirectorySourceLedgerPageSize == 0 && got == tc.wantQueries-1) {
				// 删除 3 条后 exact_boundary 从 1000 变为 997（2 页），non_multiple 1250-3=1247（3 页）。
				t.Fatalf("unexpected page query count: got=%d total=%d", got, wantCount)
			}
			if queries.Load() < 2 {
				t.Fatalf("expected multi-page queries, got only %d", queries.Load())
			}
			if len(all) != wantCount {
				t.Fatalf("entry count=%d want=%d", len(all), wantCount)
			}
			for i := 1; i <= tc.total; i++ {
				code := fmt.Sprintf("pc-%04d", i)
				rows := all[code]
				if deleted[code] {
					if len(rows) != 0 {
						t.Fatalf("deleted code %s unexpectedly present", code)
					}
					continue
				}
				if len(rows) != 1 || rows[0].FileId != fmt.Sprintf("fid-%d", i) {
					t.Fatalf("code %s got=%+v want single fid-%d", code, rows, i)
				}
			}

			// 验证按 wanted 集合过滤：只保留跨页命中的目标条目，其余条目不驻留内存。
			lastCode := fmt.Sprintf("pc-%04d", tc.total)
			wanted := map[string]struct{}{"pc-0001": {}, lastCode: {}, "pc-missing": {}}
			filtered, err := embyDirectorySourceLedger(t.Context(), root, wanted)
			if err != nil {
				t.Fatalf("filtered embyDirectorySourceLedger failed: %v", err)
			}
			if len(filtered) != 2 || len(filtered["pc-0001"]) != 1 || len(filtered[lastCode]) != 1 {
				t.Fatalf("filtered=%+v want only pc-0001 and %s", filtered, lastCode)
			}

			// 验证 ctx 取消立即中止分页。
			canceledCtx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := embyDirectorySourceLedger(canceledCtx, root, nil); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled err=%v want context.Canceled", err)
			}
		})
	}
}
