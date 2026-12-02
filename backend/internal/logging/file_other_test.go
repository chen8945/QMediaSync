//go:build !windows

package logging

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestRotatingLogFilePreservesPermissions(t *testing.T) {
	testPolicy(t, Settings{MaxSizeMB: 1})
	previousMask := syscall.Umask(0022)
	defer syscall.Umask(previousMask)
	for _, mode := range []os.FileMode{0600, 0640, 0000} {
		t.Run(mode.String(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "app.log")
			r := NewRuntime()
			logger := r.NewLogger(path, nil, true)
			defer logger.Close()
			logger.SetFlags(0)
			if err := logger.Output(2, "before rotation"); err != nil {
				t.Fatal(err)
			}
			requireMode := func(name string, want os.FileMode) {
				t.Helper()
				info, err := os.Stat(name)
				if err != nil {
					t.Fatal(err)
				}
				if got := info.Mode().Perm(); got != want {
					t.Fatalf("%s permissions=%#o, want %#o", name, got, want)
				}
			}
			requireMode(path, 0600)
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			if err := logger.Output(2, strings.Repeat("x", 1024*1024-1)); err != nil {
				t.Fatal(err)
			}
			requireMode(path, mode)
			archives, err := filepath.Glob(filepath.Join(filepath.Dir(path), "app-*.log"))
			if err != nil || len(archives) != 1 {
				t.Fatalf("archives=%v, error=%v", archives, err)
			}
			requireMode(archives[0], mode)
		})
	}
}
