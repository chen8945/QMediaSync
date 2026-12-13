package browser

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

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
