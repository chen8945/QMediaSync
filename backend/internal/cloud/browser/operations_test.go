package browser

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/cloud/clients"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

func TestCreateDirLocalAndErrors(t *testing.T) {
	parent := filepath.ToSlash(t.TempDir())
	entry, err := CreateDir(t.Context(), CreateDirInput{
		SourceType: models.SourceTypeLocal,
		ParentID:   parent,
		ParentPath: parent,
		Name:       "Movies",
	})
	if err != nil {
		t.Fatalf("CreateDir local error = %v", err)
	}
	want := parent + "/Movies"
	if entry.Id != want || entry.Path != want || entry.Name != "Movies" {
		t.Fatalf("entry = %+v, want path %q", entry, want)
	}

	account := &models.Account{BaseModel: models.BaseModel{ID: nextBrowserTestAccountID()}, SourceType: models.SourceTypeOpenList}
	if _, err := CreateDir(t.Context(), CreateDirInput{SourceType: models.SourceType115, Account: account, Name: "a"}); err == nil {
		t.Fatal("来源与账号不匹配必须报错")
	} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "source_type" {
		t.Fatalf("期望 source_type 校验错误，实际 %v", err)
	}

	unknownAccount := &models.Account{BaseModel: models.BaseModel{ID: nextBrowserTestAccountID()}, SourceType: models.SourceType("unknown")}
	if _, err := CreateDir(t.Context(), CreateDirInput{SourceType: models.SourceType("unknown"), Account: unknownAccount, Name: "a"}); !errors.Is(err, ErrUnsupportedSourceType) {
		t.Fatalf("期望 ErrUnsupportedSourceType，实际 %v", err)
	}
}

func TestFileOperationsDomainErrorsAndOpenListTransfers(t *testing.T) {
	unsupported := &models.Account{BaseModel: models.BaseModel{ID: nextBrowserTestAccountID()}, SourceType: models.SourceTypeLocal}
	if err := DeleteDir(t.Context(), DeleteDirInput{Account: unsupported, FileID: "/a"}); !errors.Is(err, ErrUnsupportedFileSystem) {
		t.Fatalf("DeleteDir unsupported = %v", err)
	}
	if err := DeleteFiles(t.Context(), BatchDeleteInput{Account: unsupported, FileIDs: []string{"/a"}}); !errors.Is(err, ErrUnsupportedFileSystem) {
		t.Fatalf("DeleteFiles unsupported = %v", err)
	}
	if _, err := MoveFiles(t.Context(), BatchTransferInput{Account: unsupported, TargetParentID: "/b", FileIDs: []string{"/a"}}); !errors.Is(err, ErrUnsupportedFileSystem) {
		t.Fatalf("MoveFiles unsupported = %v", err)
	}
	if _, err := CopyFiles(t.Context(), BatchTransferInput{Account: unsupported, TargetParentID: "/b", FileIDs: []string{"/a"}}); !errors.Is(err, ErrUnsupportedFileSystem) {
		t.Fatalf("CopyFiles unsupported = %v", err)
	}
	if err := RenameFile(t.Context(), RenameInput{Account: unsupported, FileID: "/a", NewName: "b"}); !errors.Is(err, ErrUnsupportedFileSystem) {
		t.Fatalf("RenameFile unsupported = %v", err)
	}

	calls := 0
	account := setupOpenListBrowseTestAccount(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"tasks":[{"id":"task-1"}]}}`)
	})

	// 跨目录 OpenList 操作返回 file_ids 校验错误且不触发上游请求。
	if _, err := MoveFiles(t.Context(), BatchTransferInput{
		Account:        account,
		ParentID:       "/A",
		TargetParentID: "/target",
		FileIDs:        []string{"/A/one", "/B/two"},
	}); err == nil {
		t.Fatal("跨目录 MoveFiles 必须返回校验错误")
	} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_ids" || calls != 0 {
		t.Fatalf("期望 file_ids 校验错误且不调用上游，实际 err=%v calls=%d", err, calls)
	}

	cache := DefaultCache()
	srcKey := CacheKey{SourceType: "openlist", AccountID: account.ID, Path: "/source", BatchSize: 500}
	dstKey := CacheKey{SourceType: "openlist", AccountID: account.ID, Path: "/target", BatchSize: 500}
	cache.Set(srcKey, Batch{}, time.Now())
	cache.Set(dstKey, Batch{}, time.Now())

	res, err := MoveFiles(t.Context(), BatchTransferInput{
		Account:        account,
		ParentID:       "/source",
		TargetParentID: "/target",
		FileIDs:        []string{"/source/A.mkv"},
	})
	if err != nil || !slices.Equal(res.TaskIDs, []string{"task-1"}) || calls != 1 {
		t.Fatalf("MoveFiles result=%+v err=%v calls=%d", res, err, calls)
	}
	if _, ok := cache.Get(srcKey, time.Now()); ok {
		t.Fatal("MoveFiles 后源目录缓存应失效")
	}
	if _, ok := cache.Get(dstKey, time.Now()); ok {
		t.Fatal("MoveFiles 后目标目录缓存应失效")
	}
}

func TestOpenListOperationsPropagateContextAndDeleteNoRetry(t *testing.T) {
	t.Run("all_6_openlist_write_operations_cancel_with_ctx", func(t *testing.T) {
		ops := []struct {
			name string
			run  func(ctx context.Context, account *models.Account) error
		}{
			{
				name: "CreateDir",
				run: func(ctx context.Context, account *models.Account) error {
					_, err := CreateDir(ctx, CreateDirInput{
						SourceType: models.SourceTypeOpenList,
						Account:    account,
						ParentID:   "/root",
						ParentPath: "/root",
						Name:       "sub",
					})
					return err
				},
			},
			{
				name: "DeleteDir",
				run: func(ctx context.Context, account *models.Account) error {
					return DeleteDir(ctx, DeleteDirInput{
						Account:  account,
						ParentID: "/root",
						FileID:   "/root/a",
					})
				},
			},
			{
				name: "DeleteFiles",
				run: func(ctx context.Context, account *models.Account) error {
					return DeleteFiles(ctx, BatchDeleteInput{
						Account:  account,
						ParentID: "/root",
						FileIDs:  []string{"/root/a.mkv"},
					})
				},
			},
			{
				name: "MoveFiles",
				run: func(ctx context.Context, account *models.Account) error {
					_, err := MoveFiles(ctx, BatchTransferInput{
						Account:        account,
						ParentID:       "/root",
						TargetParentID: "/dest",
						FileIDs:        []string{"/root/a.mkv"},
					})
					return err
				},
			},
			{
				name: "CopyFiles",
				run: func(ctx context.Context, account *models.Account) error {
					_, err := CopyFiles(ctx, BatchTransferInput{
						Account:        account,
						ParentID:       "/root",
						TargetParentID: "/dest",
						FileIDs:        []string{"/root/a.mkv"},
					})
					return err
				},
			},
			{
				name: "RenameFile",
				run: func(ctx context.Context, account *models.Account) error {
					return RenameFile(ctx, RenameInput{
						Account:  account,
						ParentID: "/root",
						FileID:   "/root/a.mkv",
						NewName:  "b.mkv",
					})
				},
			},
		}

		for _, op := range ops {
			t.Run(op.name, func(t *testing.T) {
				started := make(chan struct{})
				account := setupOpenListBrowseTestAccount(t, func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					select {
					case <-started:
					default:
						close(started)
					}
					select {
					case <-r.Context().Done():
					case <-time.After(3 * time.Second):
					}
				})

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				errCh := make(chan error, 1)
				go func() { errCh <- op.run(ctx, account) }()

				select {
				case <-started:
				case <-time.After(2 * time.Second):
					t.Fatalf("%s 未发起上游请求", op.name)
				}
				cancel()
				select {
				case err := <-errCh:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("%s 取消后期望 context.Canceled，实际 %v", op.name, err)
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("%s 未随 ctx 取消及时返回", op.name)
				}
			})
		}
	})

	t.Run("DeleteDir_and_DeleteFiles_do_not_retry_and_DeleteDir_invalidates_on_error", func(t *testing.T) {
		var calls atomic.Int32
		account := setupOpenListBrowseTestAccount(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"code":500,"message":"partial delete failure"}`)
		})

		cache := DefaultCache()
		parentKey := CacheKey{SourceType: "openlist", AccountID: account.ID, Path: "/root", BatchSize: 500}
		childKey := CacheKey{SourceType: "openlist", AccountID: account.ID, Path: "/root/sub", BatchSize: 500}
		cache.Set(parentKey, Batch{}, time.Now())
		cache.Set(childKey, Batch{}, time.Now())

		if err := DeleteDir(t.Context(), DeleteDirInput{
			Account:  account,
			ParentID: "/root",
			FileID:   "/root/sub",
		}); err == nil {
			t.Fatal("DeleteDir 上游 500 应返回错误")
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("DeleteDir 不应重试，实际请求 %d 次", got)
		}
		if _, ok := cache.Get(parentKey, time.Now()); ok {
			t.Fatal("DeleteDir 报错后仍应失效父目录缓存")
		}
		if _, ok := cache.Get(childKey, time.Now()); ok {
			t.Fatal("DeleteDir 报错后仍应失效目标子树缓存")
		}

		calls.Store(0)
		if err := DeleteFiles(t.Context(), BatchDeleteInput{
			Account:  account,
			ParentID: "/root",
			FileIDs:  []string{"/root/a.mkv"},
		}); err == nil {
			t.Fatal("DeleteFiles 上游 500 应返回错误")
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("DeleteFiles 不应重试，实际请求 %d 次", got)
		}
	})
}

func TestBrowserFileOperationsRejectRootAndTrim115DeleteDir(t *testing.T) {
	previousV115Log := helpers.V115Log
	previousBaiduLog := helpers.BaiduPanLog
	previousCache := SwapDefaultCache(NewBatchCache(200, time.Minute))
	helpers.V115Log = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	helpers.BaiduPanLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		helpers.V115Log = previousV115Log
		helpers.BaiduPanLog = previousBaiduLog
		SwapDefaultCache(previousCache)
	})

	t.Run("v115_rejects_root_and_trims_DeleteDir_file_id", func(t *testing.T) {
		var calls atomic.Int32
		var lastDelFileIDs atomic.Value
		account := &models.Account{
			BaseModel:    models.BaseModel{ID: nextBrowserTestAccountID()},
			SourceType:   models.SourceType115,
			AppId:        "app",
			Token:        "tok",
			RefreshToken: "ref",
		}
		client := clients.Get115Client(account)
		client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			body, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if form, err := url.ParseQuery(string(body)); err == nil {
				lastDelFileIDs.Store(form.Get("file_ids"))
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"state":true,"code":0,"data":[]}`)),
				Request:    r,
			}, nil
		}))
		t.Cleanup(func() { clients.EvictAccountClient(models.SourceType115, account.ID) })

		for _, badID := range []string{
			"", "   ", "0", " 0 ", "00", "000", "+0", "-0", "+123", "-123",
			"123,0", "123,456", "123 456", "abc", "123/456", `123\456`, "/", "//", "/a/..", "１２３",
		} {
			if err := DeleteDir(t.Context(), DeleteDirInput{Account: account, ParentID: "0", FileID: badID}); err == nil {
				t.Fatalf("DeleteDir(115, %q) = nil, want error", badID)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_id" {
				t.Fatalf("DeleteDir(115, %q) err = %v, want file_id validation error", badID, err)
			}
			if err := DeleteFiles(t.Context(), BatchDeleteInput{Account: account, ParentID: "0", FileIDs: []string{"123", badID}}); err == nil {
				t.Fatalf("DeleteFiles(115, %q) = nil, want error", badID)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_ids" {
				t.Fatalf("DeleteFiles(115, %q) err = %v, want file_ids validation error", badID, err)
			}
			if _, err := MoveFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "0", TargetParentID: "0", FileIDs: []string{badID}}); err == nil {
				t.Fatalf("MoveFiles(115, %q) = nil, want error", badID)
			}
			if _, err := CopyFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "0", TargetParentID: "0", FileIDs: []string{badID}}); err == nil {
				t.Fatalf("CopyFiles(115, %q) = nil, want error", badID)
			}
			if err := RenameFile(t.Context(), RenameInput{Account: account, ParentID: "0", FileID: badID, NewName: "x"}); err == nil {
				t.Fatalf("RenameFile(115, %q) = nil, want error", badID)
			}
		}
		// 115 目标目录必须是 "0" 或正整数数字 ID，拒绝空白、零等价变体、逗号注入与路径穿越。
		for _, badDest := range []string{"", "   ", "00", "+0", "-0", "123,0", "/dest/../escape", "dest", "123/456"} {
			if _, err := MoveFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "0", TargetParentID: badDest, FileIDs: []string{"123"}}); err == nil {
				t.Fatalf("MoveFiles(115, dest=%q) = nil, want error", badDest)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "target_parent_id" {
				t.Fatalf("MoveFiles(115, dest=%q) err = %v, want target_parent_id validation error", badDest, err)
			}
			if _, err := CopyFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "0", TargetParentID: badDest, FileIDs: []string{"123"}}); err == nil {
				t.Fatalf("CopyFiles(115, dest=%q) = nil, want error", badDest)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "target_parent_id" {
				t.Fatalf("CopyFiles(115, dest=%q) err = %v, want target_parent_id validation error", badDest, err)
			}
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("invalid 115 IDs triggered %d upstream calls, want 0", got)
		}

		// 115 目标目录 "0" 和正整数数字 ID（含首尾空白）须放行。
		if _, err := MoveFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "100", TargetParentID: " 0 ", FileIDs: []string{"123"}}); err != nil {
			t.Fatalf("MoveFiles(115 into root) error = %v", err)
		}
		if _, err := CopyFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "100", TargetParentID: " 200 ", FileIDs: []string{"123"}}); err != nil {
			t.Fatalf("CopyFiles(115 into dir) error = %v", err)
		}

		// DeleteDir 对 115 数字 ID 应裁剪首尾空白后再发往 SDK。
		if err := DeleteDir(t.Context(), DeleteDirInput{Account: account, ParentID: "0", FileID: " 9001 "}); err != nil {
			t.Fatalf("DeleteDir(115 padded valid ID) error = %v", err)
		}
		if got, _ := lastDelFileIDs.Load().(string); got != "9001" {
			t.Fatalf("DeleteDir 115 sent file_ids = %q, want %q", got, "9001")
		}
	})

	t.Run("baidupan_rejects_root_and_preserves_literal_space_entry", func(t *testing.T) {
		var calls atomic.Int32
		account := &models.Account{
			BaseModel:  models.BaseModel{ID: nextBrowserTestAccountID()},
			SourceType: models.SourceTypeBaiduPan,
			Token:      "tok",
		}
		client := clients.GetBaiDuPanClient(account)
		client.SetAPIRateLimit(0)
		client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"errno":0,"info":[{"errno":0}]}`)),
				Request:    r,
			}, nil
		}))
		t.Cleanup(func() { clients.EvictAccountClient(models.SourceTypeBaiduPan, account.ID) })

		for _, badPath := range []string{
			"", "   ", "/", "//", "/.", "/..", "/a/..", "/a/../b", "/a/./b", `\`, `\..`, `\a\..\b`, ".", "..",
		} {
			if err := DeleteDir(t.Context(), DeleteDirInput{Account: account, ParentID: "/", FileID: badPath}); err == nil {
				t.Fatalf("DeleteDir(baidupan, %q) = nil, want error", badPath)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_id" {
				t.Fatalf("DeleteDir(baidupan, %q) err = %v, want file_id validation error", badPath, err)
			}
			if err := DeleteFiles(t.Context(), BatchDeleteInput{Account: account, ParentID: "/", FileIDs: []string{"/ok", badPath}}); err == nil {
				t.Fatalf("DeleteFiles(baidupan, %q) = nil, want error", badPath)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_ids" {
				t.Fatalf("DeleteFiles(baidupan, %q) err = %v, want file_ids validation error", badPath, err)
			}
			if _, err := MoveFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "/", TargetParentID: "/", FileIDs: []string{badPath}}); err == nil {
				t.Fatalf("MoveFiles(baidupan, %q) = nil, want error", badPath)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_ids" {
				t.Fatalf("MoveFiles(baidupan, %q) err = %v, want file_ids validation error", badPath, err)
			}
			if _, err := CopyFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "/", TargetParentID: "/", FileIDs: []string{badPath}}); err == nil {
				t.Fatalf("CopyFiles(baidupan, %q) = nil, want error", badPath)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_ids" {
				t.Fatalf("CopyFiles(baidupan, %q) err = %v, want file_ids validation error", badPath, err)
			}
			if err := RenameFile(t.Context(), RenameInput{Account: account, ParentID: "/", FileID: badPath, NewName: "x"}); err == nil {
				t.Fatalf("RenameFile(baidupan, %q) = nil, want error", badPath)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_id" {
				t.Fatalf("RenameFile(baidupan, %q) err = %v, want file_id validation error", badPath, err)
			}
		}
		// 目标目录包含 .. 或为空白时也必须返回 target_parent_id 校验错误。
		for _, badDest := range []string{"", "   ", "/dest/../escape", `dest\..\escape`, "/."} {
			if _, err := MoveFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "/sub", TargetParentID: badDest, FileIDs: []string{"/sub/a.mkv"}}); err == nil {
				t.Fatalf("MoveFiles(baidupan, dest=%q) = nil, want error", badDest)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "target_parent_id" {
				t.Fatalf("MoveFiles(baidupan, dest=%q) err = %v, want target_parent_id validation error", badDest, err)
			}
			if _, err := CopyFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "/sub", TargetParentID: badDest, FileIDs: []string{"/sub/a.mkv"}}); err == nil {
				t.Fatalf("CopyFiles(baidupan, dest=%q) = nil, want error", badDest)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "target_parent_id" {
				t.Fatalf("CopyFiles(baidupan, dest=%q) err = %v, want target_parent_id validation error", badDest, err)
			}
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("invalid baidupan paths triggered %d upstream calls, want 0", got)
		}

		// 合法根目录下空格名称 "/ "、带逗号文件名、反斜杠路径规范化与移入根目录 "/" 均须放行。
		if err := DeleteDir(t.Context(), DeleteDirInput{Account: account, ParentID: "/", FileID: "/ "}); err != nil {
			t.Fatalf("DeleteDir(baidupan, \"/ \") error = %v", err)
		}
		if _, err := MoveFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "/sub", TargetParentID: "/", FileIDs: []string{"/sub/Good, Bad.mkv"}}); err != nil {
			t.Fatalf("MoveFiles(baidupan comma filename into root) error = %v", err)
		}
		if _, err := CopyFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "/sub", TargetParentID: `dest\dir`, FileIDs: []string{`sub\nested\Movie.mkv`}}); err != nil {
			t.Fatalf("CopyFiles(baidupan backslash path) error = %v", err)
		}
		if got := calls.Load(); got != 3 {
			t.Fatalf("valid baidupan operations calls = %d, want 3", got)
		}
	})

	t.Run("openlist_rejects_dot_segments_and_preserves_comma_and_space_entries", func(t *testing.T) {
		var calls atomic.Int32
		account := setupOpenListBrowseTestAccount(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"tasks":[]}}`)
		})

		for _, badPath := range []string{"", "   ", "/", "//", "/.", "/a/..", "/a/../b", "/a/./b", `\a\..\b`} {
			if err := DeleteDir(t.Context(), DeleteDirInput{Account: account, ParentID: "/", FileID: badPath}); err == nil {
				t.Fatalf("DeleteDir(openlist, %q) = nil, want error", badPath)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_id" {
				t.Fatalf("DeleteDir(openlist, %q) err = %v, want file_id validation error", badPath, err)
			}
			if _, err := MoveFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "/", TargetParentID: "/dest", FileIDs: []string{badPath}}); err == nil {
				t.Fatalf("MoveFiles(openlist, %q) = nil, want error", badPath)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "file_ids" {
				t.Fatalf("MoveFiles(openlist, %q) err = %v, want file_ids validation error", badPath, err)
			}
		}
		cache := DefaultCache()
		srcKey := CacheKey{SourceType: "openlist", AccountID: account.ID, Path: "/Movies", BatchSize: 500}
		cache.Set(srcKey, Batch{}, time.Now())

		for _, badDest := range []string{"", "   ", "/dest/../escape", `dest\..\escape`, "/.", "/..", "/dest/./sub"} {
			if _, err := MoveFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "/Movies", TargetParentID: badDest, FileIDs: []string{"/Movies/a.mkv"}}); err == nil {
				t.Fatalf("MoveFiles(openlist, dest=%q) = nil, want error", badDest)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "target_parent_id" {
				t.Fatalf("MoveFiles(openlist, dest=%q) err = %v, want target_parent_id validation error", badDest, err)
			}
			if _, err := CopyFiles(t.Context(), BatchTransferInput{Account: account, ParentID: "/Movies", TargetParentID: badDest, FileIDs: []string{"/Movies/a.mkv"}}); err == nil {
				t.Fatalf("CopyFiles(openlist, dest=%q) = nil, want error", badDest)
			} else if vErr, ok := errors.AsType[validation.Error](err); !ok || vErr.Field != "target_parent_id" {
				t.Fatalf("CopyFiles(openlist, dest=%q) err = %v, want target_parent_id validation error", badDest, err)
			}
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("invalid openlist paths triggered %d upstream calls, want 0", got)
		}
		if _, ok := cache.Get(srcKey, time.Now()); !ok {
			t.Fatal("target_parent_id 校验失败时不应误清理源目录缓存")
		}

		if err := DeleteDir(t.Context(), DeleteDirInput{Account: account, ParentID: "/", FileID: "/ "}); err != nil {
			t.Fatalf("DeleteDir(openlist, \"/ \") error = %v", err)
		}
		if _, err := MoveFiles(t.Context(), BatchTransferInput{
			Account:        account,
			ParentID:       "/Movies",
			TargetParentID: "/",
			FileIDs:        []string{"/Movies/Good, Bad.mkv"},
		}); err != nil {
			t.Fatalf("MoveFiles(openlist comma filename) error = %v", err)
		}
		if _, err := CopyFiles(t.Context(), BatchTransferInput{
			Account:        account,
			ParentID:       "/Movies",
			TargetParentID: "//",
			FileIDs:        []string{"/Movies/Good, Bad.mkv"},
		}); err != nil {
			t.Fatalf("CopyFiles(openlist double-slash root dest) error = %v", err)
		}
		if got := calls.Load(); got != 3 {
			t.Fatalf("valid openlist operations calls = %d, want 3", got)
		}
	})
}
