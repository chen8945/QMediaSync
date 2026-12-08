package browser

import (
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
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
