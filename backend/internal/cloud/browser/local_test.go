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
	"qmediasync/internal/platform/testfs"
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

func TestFnOSLocalAllowlistEnforcement(t *testing.T) {
	oldFnOS := helpers.IsFnOS
	oldFnPaths := fnOSLocalPaths
	t.Cleanup(func() {
		helpers.IsFnOS = oldFnOS
		fnOSLocalPaths = oldFnPaths
	})

	base := t.TempDir()
	allowedRoot := filepath.Join(base, "media")
	allowedSub := filepath.Join(allowedRoot, "movies")
	siblingPrefix := filepath.Join(base, "media2")
	outsideDir := filepath.Join(base, "outside")
	for _, dir := range []string{allowedSub, siblingPrefix, outsideDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	fnOSLocalPaths = func() []DirEntry {
		return []DirEntry{{Id: allowedRoot, Name: allowedRoot, Path: allowedRoot}}
	}

	t.Run("fnos_allows_inside_and_blocks_escape", func(t *testing.T) {
		helpers.IsFnOS = true

		got, err := ListLocalDirs(t.Context(), allowedRoot)
		if err != nil || len(got) != 1 || got[0].Name != "movies" {
			t.Fatalf("允许目录浏览失败：got=%+v err=%v", got, err)
		}
		if _, err := ListLocalDirs(t.Context(), allowedSub); err != nil {
			t.Fatalf("允许子目录浏览失败：%v", err)
		}

		// 前缀混淆目录与 .. 逃逸均必须拦截。
		for _, blocked := range []string{
			outsideDir,
			siblingPrefix,
			filepath.Join(allowedRoot, "..", "outside"),
			filepath.Join(allowedRoot, "..", "media2"),
		} {
			if _, err := ListLocalDirs(t.Context(), blocked); !errors.Is(err, ErrFnOSPathNotAllowed) {
				t.Fatalf("飞牛环境下未拦截越权浏览 %q：err=%v", blocked, err)
			}
			if _, err := makeLocalDir(blocked, "newdir"); !errors.Is(err, ErrFnOSPathNotAllowed) {
				t.Fatalf("飞牛环境下未拦截越权创建目录 %q：err=%v", blocked, err)
			}
		}

		// 通过目录名中的 .. 逃逸也必须拦截。
		if _, err := makeLocalDir(allowedRoot, filepath.Join("..", "escaped-create")); !errors.Is(err, ErrFnOSPathNotAllowed) {
			t.Fatalf("飞牛环境下未拦截目录名 .. 逃逸创建：err=%v", err)
		}

		// 允许范围内的目录创建应成功。
		created, err := makeLocalDir(allowedSub, "action")
		if err != nil {
			t.Fatalf("允许范围内创建目录失败：%v", err)
		}
		if _, statErr := os.Stat(filepath.FromSlash(created)); statErr != nil {
			t.Fatalf("新建目录未落盘：%v", statErr)
		}

		// 验证指向根外的符号链接被拦截。
		t.Run("symlink_escape_blocked", func(t *testing.T) {
			linkPath := filepath.Join(allowedRoot, "link-outside")
			testfs.Symlink(t, outsideDir, linkPath)
			if _, err := ListLocalDirs(t.Context(), linkPath); !errors.Is(err, ErrFnOSPathNotAllowed) {
				t.Fatalf("飞牛环境下未拦截软链逃逸浏览：err=%v", err)
			}
			if _, err := makeLocalDir(linkPath, "inside-link"); !errors.Is(err, ErrFnOSPathNotAllowed) {
				t.Fatalf("飞牛环境下未拦截软链逃逸创建：err=%v", err)
			}
		})
	})

	t.Run("non_fnos_host_not_restricted", func(t *testing.T) {
		helpers.IsFnOS = false

		if _, err := ListLocalDirs(t.Context(), outsideDir); err != nil {
			t.Fatalf("非飞牛宿主不应受白名单限制：%v", err)
		}
		if _, err := makeLocalDir(outsideDir, "unrestricted"); err != nil {
			t.Fatalf("非飞牛宿主创建目录不应受白名单限制：%v", err)
		}
	})
}

func TestFnOSEmptyAllowlistFailsClosed(t *testing.T) {
	oldFnOS := helpers.IsFnOS
	oldFnPaths := fnOSLocalPaths
	oldAccessible := helpers.AccessiblePathesSnapshot()
	oldShare := helpers.SharePathesSnapshot()
	t.Cleanup(func() {
		helpers.IsFnOS = oldFnOS
		fnOSLocalPaths = oldFnPaths
		helpers.ResetAccessiblePathesForTest()
		if oldAccessible != "" {
			helpers.SetAccessiblePathes(oldAccessible)
		}
		helpers.SetSharePathes(oldShare)
	})

	targetDir := t.TempDir()
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", "")
	t.Setenv("TRIM_DATA_SHARE_PATHS", "")
	helpers.ResetAccessiblePathesForTest()
	helpers.SetSharePathes("")

	t.Run("fnos_empty_allowlist_denies_list_and_mkdir", func(t *testing.T) {
		helpers.IsFnOS = true
		fnOSLocalPaths = FnOSLocalPaths

		if _, err := ListLocalDirs(t.Context(), targetDir); !errors.Is(err, ErrFnOSPathNotAllowed) {
			t.Fatalf("飞牛白名单为空时 ListLocalDirs 应返回 ErrFnOSPathNotAllowed，实际 %v", err)
		}
		if _, err := makeLocalDir(targetDir, "should-block"); !errors.Is(err, ErrFnOSPathNotAllowed) {
			t.Fatalf("飞牛白名单为空时 makeLocalDir 应返回 ErrFnOSPathNotAllowed，实际 %v", err)
		}
	})

	t.Run("non_fnos_empty_allowlist_remains_unrestricted", func(t *testing.T) {
		helpers.IsFnOS = false
		fnOSLocalPaths = func() []DirEntry { return nil }

		if _, err := ListLocalDirs(t.Context(), targetDir); err != nil {
			t.Fatalf("非飞牛宿主白名单为空不应受限：%v", err)
		}
		if _, err := makeLocalDir(targetDir, "allowed-non-fnos"); err != nil {
			t.Fatalf("非飞牛宿主白名单为空创建目录不应受限：%v", err)
		}
	})
}
