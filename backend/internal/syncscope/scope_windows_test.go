package syncscope

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"golang.org/x/sys/windows"

	"qmediasync/internal/platform/testfs"
)

func TestResolveLocalPathWindowsCanonicalPaths(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "MixedCase", "中文目录")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "Movie.strm")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	longDir := dir
	for range 6 {
		longDir = filepath.Join(longDir, strings.Repeat("long", 20))
	}
	if err := os.MkdirAll(longDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, input, want string
	}{
		{"目录", dir, dir},
		{"文件", file, file},
		{"大小写别名", strings.ToLower(file), file},
		{"正斜杠", filepath.ToSlash(file), file},
		{"新文件", filepath.Join(dir, "new.strm"), filepath.Join(dir, "new.strm")},
		{"未创建祖先", filepath.Join(dir, "new", "season", "movie.strm"), filepath.Join(dir, "new", "season", "movie.strm")},
		{"长路径", filepath.Join(longDir, "movie.strm"), filepath.Join(longDir, "movie.strm")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveLocalPath(tc.input)
			if err != nil || got != tc.want {
				t.Fatalf("真实路径 = %q，期望 %q，错误 %v", got, tc.want, err)
			}
		})
	}
	for _, input := range []string{filepath.Join(file, "child"), "bad\x00path"} {
		if got, err := ResolveLocalPath(input); err == nil {
			t.Fatalf("无效路径 %q 不应解析为 %q", input, got)
		}
	}
}

func TestResolveLocalPathWindowsExtendedPrefix(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prefix := `\\?\` + root
	special := filepath.Join(prefix, "trailing. ")
	if err := os.MkdirAll(special, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{prefix, special, filepath.Join(special, "new", "movie.strm")} {
		got, err := ResolveLocalPath(input)
		if err != nil || got != input {
			t.Fatalf("显式前缀路径 = %q，期望 %q，错误 %v", got, input, err)
		}
	}
}

func TestAcquireWindowsDirectoryJunction(t *testing.T) {
	for _, tc := range []struct {
		name, target, plainTarget string
	}{
		{"普通点和空格", "Actual.With Space", "Actual.With Space"},
		{"末尾点", "trailing.", "trailing"},
		{"末尾空格", "trailing ", "trailing"},
		{"末尾点和空格", "trailing. ", "trailing"},
		{"祖先末尾点", filepath.Join("trailing.", "Actual"), filepath.Join("trailing", "Actual")},
		{"祖先末尾空格", filepath.Join("trailing ", "Actual"), filepath.Join("trailing", "Actual")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			actual, plain := filepath.Join(root, tc.target), filepath.Join(root, tc.plainTarget)
			if tc.target != tc.plainTarget {
				actual = `\\?\` + actual
				if err := os.MkdirAll(plain, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(plain, "movie.strm"), []byte("ordinary"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(actual, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(actual, "movie.strm"), []byte("target"), 0o600); err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(root, "Alias")
			createWindowsDirectoryJunction(t, actual, alias)
			if content, err := os.ReadFile(filepath.Join(alias, "movie.strm")); err != nil || string(content) != "target" {
				t.Fatalf("联接必须指向真实目标：内容 %q，错误 %v", content, err)
			}
			var protected string
			for _, suffix := range []string{"", "movie.strm", filepath.Join("new", "movie.strm")} {
				input, want := filepath.Join(alias, suffix), filepath.Join(actual, suffix)
				got, err := ResolveLocalPath(input)
				if err != nil || got != want {
					t.Fatalf("目录联接真实路径 = %q，期望 %q，错误 %v", got, want, err)
				}
				again, err := ResolveLocalPath(got)
				if err != nil || again != want {
					t.Fatalf("再次解析真实路径 = %q，期望 %q，错误 %v", again, want, err)
				}
				if suffix == "" {
					protected = got
				}
			}
			if tc.target != tc.plainTarget {
				if overlaps, err := Overlap([]Scope{{LocalPath: protected}}, []Scope{{LocalPath: plain}}); err != nil || overlaps {
					t.Fatalf("原生名称与普通名称不能保护同一位置：重叠 %t，错误 %v", overlaps, err)
				}
			}
			synctest.Test(t, func(t *testing.T) {
				var c coordinator
				release, err := c.acquire(t.Context(), Scope{LocalPath: protected})
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				next := startAcquire(t.Context(), &c, Scope{LocalPath: filepath.Join(alias, "new", "movie.strm")})
				synctest.Wait()
				assertWaiting(t, next)
				release()
				requireRelease(t, <-next)()
			})
		})
	}
}

func createWindowsDirectoryJunction(t *testing.T, target, alias string) {
	t.Helper()
	// mklink /J 会清理目标的末尾点和空格，直接写入原生联接目标。
	if err := os.Mkdir(alias, 0o755); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(alias)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	substitute, err := windows.UTF16FromString(`\??\` + strings.TrimPrefix(target, `\\?\`))
	if err != nil {
		t.Fatal(err)
	}
	printName, err := windows.UTF16FromString(target)
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 16+2*(len(substitute)+len(printName)))
	binary.LittleEndian.PutUint32(data[0:4], windows.IO_REPARSE_TAG_MOUNT_POINT)
	binary.LittleEndian.PutUint16(data[4:6], uint16(len(data)-8))
	binary.LittleEndian.PutUint16(data[10:12], uint16(2*(len(substitute)-1)))
	binary.LittleEndian.PutUint16(data[12:14], uint16(2*len(substitute)))
	binary.LittleEndian.PutUint16(data[14:16], uint16(2*(len(printName)-1)))
	for i, char := range append(substitute, printName...) {
		binary.LittleEndian.PutUint16(data[16+2*i:18+2*i], char)
	}
	var returned uint32
	if err := windows.DeviceIoControl(handle, windows.FSCTL_SET_REPARSE_POINT, &data[0], uint32(len(data)), nil, 0, &returned, nil); err != nil {
		t.Fatal(err)
	}
}

func TestResolveLocalPathWindowsFileSymlink(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	actual := filepath.Join(root, "movie.strm")
	if err := os.WriteFile(actual, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias.strm")
	testfs.Symlink(t, actual, alias)
	got, err := ResolveLocalPath(alias)
	if err != nil || got != actual {
		t.Fatalf("文件链接真实路径 = %q，期望 %q，错误 %v", got, actual, err)
	}
}
