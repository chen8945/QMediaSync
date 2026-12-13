package browser

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"qmediasync/internal/helpers"
)

func TestLocalDirectoryBrowseIncludesModificationTime(t *testing.T) {
	parent := t.TempDir()
	directory := filepath.Join(parent, "visible")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(parent, ".hidden"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "file.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	modified := time.Unix(1234567890, 0)
	if err := os.Chtimes(directory, modified, modified); err != nil {
		t.Fatal(err)
	}
	got, err := ListLocalDirs(t.Context(), parent)
	if err != nil || len(got) != 1 || got[0].Name != "visible" || got[0].ModifiedTime == nil || *got[0].ModifiedTime != modified.UTC().UnixMilli() {
		t.Fatalf("目录列表=%+v，错误=%v", got, err)
	}
}

func TestLocalRootUsesPlatformLogicalDrives(t *testing.T) {
	oldListDrives := listLogicalDrivesContext
	oldFnOS := helpers.IsFnOS
	oldLogger := helpers.AppLogger
	helpers.IsFnOS = false
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		listLogicalDrivesContext = oldListDrives
		helpers.IsFnOS = oldFnOS
		helpers.AppLogger = oldLogger
	})

	t.Run("枚举驱动器并保持既有 DirEntry 字段格式", func(t *testing.T) {
		tempRoot := t.TempDir()
		if err := os.Mkdir(filepath.Join(tempRoot, "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
		listLogicalDrivesContext = func(ctx context.Context) ([]string, error) {
			if ctx == nil {
				t.Error("expected non-nil context")
			}
			if runtime.GOOS == "windows" {
				return []string{"C:\\", "D:\\"}, nil
			}
			return []string{tempRoot}, nil
		}

		got, err := ListLocalDirs(t.Context(), "")
		if err != nil {
			t.Fatalf("ListLocalDirs(\"\") error = %v", err)
		}
		if runtime.GOOS == "windows" {
			if len(got) != 2 || got[0].Id != "C:\\" || got[0].Name != "C:" || got[0].Path != "C:\\" ||
				got[1].Id != "D:\\" || got[1].Name != "D:" || got[1].Path != "D:\\" {
				t.Fatalf("Windows 盘符映射 = %+v", got)
			}
		} else {
			if len(got) != 1 || got[0].Name != "sub" {
				t.Fatalf("非 Windows 根目录列举 = %+v", got)
			}
		}
	})

	t.Run("枚举失败或上下文取消透传错误", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		listLogicalDrivesContext = func(c context.Context) ([]string, error) {
			return nil, c.Err()
		}
		if _, err := ListLocalDirs(ctx, ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("取消上下文应返回 context.Canceled，实际 %v", err)
		}
	})

	if runtime.GOOS == "windows" {
		t.Run("Windows 真实盘符查询包含 C 盘", func(t *testing.T) {
			listLogicalDrivesContext = oldListDrives
			got, err := ListLocalDirs(context.Background(), "")
			if err != nil {
				t.Fatalf("ListLocalDirs(\"\") error = %v", err)
			}
			foundC := false
			for _, d := range got {
				if d.Id == "C:\\" && d.Name == "C:" && d.Path == "C:\\" {
					foundC = true
					break
				}
			}
			if !foundC {
				t.Fatalf("Windows 盘符结果未包含 C:\\: %+v", got)
			}
		})
	}
}
