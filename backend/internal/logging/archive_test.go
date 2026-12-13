package logging

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"qmediasync/internal/platform/testfs"
)

type archivePauseContext struct {
	context.Context
	checkpoint func()
}

func (c archivePauseContext) Err() error {
	c.checkpoint()
	return c.Context.Err()
}

func TestArchiveRetentionUsesLatestSettingsBeforeDelete(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after Settings
		wantOlderGone bool
	}{
		{"increase backups", Settings{MaxBackups: 1, MaxAgeDays: 7}, Settings{MaxBackups: 100, MaxAgeDays: 7}, false},
		{"increase days", Settings{MaxBackups: 100, MaxAgeDays: 1}, Settings{MaxBackups: 100, MaxAgeDays: 7}, false},
		{"decrease backups", Settings{MaxBackups: 100, MaxAgeDays: 7}, Settings{MaxBackups: 1, MaxAgeDays: 7}, true},
		{"decrease days", Settings{MaxBackups: 100, MaxAgeDays: 7}, Settings{MaxBackups: 100, MaxAgeDays: 1}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testPolicy(t, tc.before)
			dir := t.TempDir()
			now := time.Now().UTC()
			path := filepath.Join(dir, "app.log")
			newer := filepath.Join(dir, "app-"+now.Add(-time.Hour).Format(archiveTimeFormat)+".log")
			older := filepath.Join(dir, "app-"+now.Add(-48*time.Hour).Format(archiveTimeFormat)+".log")
			for _, name := range []string{newer, older} {
				if err := os.WriteFile(name, []byte("saved history"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			r := NewRuntime()
			logger := r.NewLogger(path, nil, true)
			defer logger.Close()
			entered, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(resume) })
			var once sync.Once
			ctx := archivePauseContext{t.Context(), func() {
				// 在真实压缩完成后暂停，使设置更新发生在同一维护批次的两次动作之间。
				if _, err := os.Stat(newer + ".gz"); err == nil {
					once.Do(func() { close(entered); <-resume })
				}
			}}
			go func() { r.maintain(ctx, make([]byte, 32768)); close(done) }()
			defer func() { unblock(); <-done }()
			select {
			case <-entered:
			case <-done:
				t.Fatal("maintenance did not reach the pause")
			case <-time.After(5 * time.Second):
				t.Fatal("maintenance did not compress the latest archive")
			}
			Publish(tc.after)
			unblock()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("maintenance did not finish")
			}
			_, rawErr := os.Stat(older)
			_, gzipErr := os.Stat(older + ".gz")
			gone := errors.Is(rawErr, os.ErrNotExist) && errors.Is(gzipErr, os.ErrNotExist)
			if gone != tc.wantOlderGone {
				t.Fatalf("older archive deleted=%v, want %v after publishing %+v", gone, tc.wantOlderGone, tc.after)
			}
		})
	}
}

func TestArchiveRetentionAndClassification(t *testing.T) {
	testPolicy(t, Settings{MaxBackups: 3, MaxAgeDays: 7})
	now := time.Now().UTC().Truncate(time.Millisecond)
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	name := func(age time.Duration, suffix string) string {
		return "app-" + now.Add(-age).Format(archiveTimeFormat) + suffix + ".log"
	}
	expired := name(8*24*time.Hour, "")
	older := name(3*time.Hour, "")
	latest := name(time.Hour, "")
	collision := name(time.Hour, "-1")
	future := name(-time.Hour, "")
	protected := name(9*24*time.Hour, "")
	staleTemp := name(0, "-100") + ".gz.qms-tmp"
	for _, file := range []string{"app.log", "application.keep", "sync_1.log", "app-malformed.log", expired, older, latest, collision, future, protected, staleTemp} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(file), 0644); err != nil {
			t.Fatal(err)
		}
	}
	active := map[string]bool{PathKey(path): true, PathKey(filepath.Join(dir, protected)): true}
	if err := maintainArchives(t.Context(), path, active, now, make([]byte, 32768)); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"app.log", "application.keep", "sync_1.log", "app-malformed.log", protected} {
		requireFile(t, filepath.Join(dir, file), file)
	}
	for _, file := range []string{expired, older, staleTemp} {
		if _, err := os.Stat(filepath.Join(dir, file)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expired retained: %s", file)
		}
	}
	for _, file := range []string{latest, collision, future} {
		f, err := os.Open(filepath.Join(dir, file+".gz"))
		if err != nil {
			t.Fatal(err)
		}
		g, err := gzip.NewReader(f)
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(g)
		closeErr := g.Close()
		f.Close()
		if err != nil || closeErr != nil || string(content) != file {
			t.Fatalf("bad gzip %s: %q %v %v", file, content, err, closeErr)
		}
		if _, err := os.Stat(filepath.Join(dir, file)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("raw source retained %s", file)
		}
	}
}

func TestArchiveRetentionWithCustomExtensions(t *testing.T) {
	for _, name := range []string{"app.gz", "app", "app.gz.qms-tmp"} {
		t.Run(name, func(t *testing.T) {
			testPolicy(t, Settings{MaxSizeBytes: MinMaxSizeBytes, MaxBackups: 100, MaxAgeDays: 7})
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			r := NewRuntime()
			logger := r.NewLogger(path, nil, true)
			defer logger.Close()
			logger.SetFlags(0)
			for _, record := range []string{strings.Repeat("a", 1024*1024-1), strings.Repeat("b", 1024*1024-1), "current"} {
				if err := logger.Output(2, record); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now()
			expired, err := availableArchiveName(path, now.Add(-8*24*time.Hour), nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, ending := range []string{"", ".gz.qms-tmp"} {
				if err := os.WriteFile(expired+ending, []byte("expired"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			active := map[string]bool{PathKey(path): true}
			if err := maintainArchives(t.Context(), path, active, now, make([]byte, 32768)); err != nil {
				t.Fatal(err)
			}
			for _, ending := range []string{"", ".gz", ".gz.qms-tmp"} {
				if _, err := os.Stat(expired + ending); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expired backup retained: %s: %v", expired+ending, err)
				}
			}
			backups := func() []string {
				t.Helper()
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				var files []string
				for _, entry := range entries {
					if entry.Name() != name {
						files = append(files, filepath.Join(dir, entry.Name()))
					}
				}
				return files
			}
			if files := backups(); len(files) != 2 {
				t.Fatalf("recent backups=%v, want 2", files)
			}
			Publish(Settings{MaxSizeBytes: MinMaxSizeBytes, MaxBackups: 1, MaxAgeDays: 7})
			if err := maintainArchives(t.Context(), path, active, now, make([]byte, 32768)); err != nil {
				t.Fatal(err)
			}
			files := backups()
			if len(files) != 1 || !strings.HasSuffix(files[0], ".gz") {
				t.Fatalf("compressed backups=%v, want the latest one", files)
			}
			file, err := os.Open(files[0])
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			reader, err := gzip.NewReader(file)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			data, err := io.ReadAll(reader)
			if err != nil || string(data) != strings.Repeat("b", 1024*1024-1)+"\n" {
				t.Fatalf("latest backup content changed: bytes=%d error=%v", len(data), err)
			}
			requireFile(t, path, "current\n")
		})
	}
}

func TestArchiveSymlinksRemainUntouched(t *testing.T) {
	testPolicy(t, Settings{MaxBackups: 1, MaxAgeDays: 7})
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	target := filepath.Join(dir, "keep")
	os.WriteFile(target, []byte("keep"), 0600)
	link := filepath.Join(dir, "app-2000-01-01T00-00-00.000.log")
	testfs.Symlink(t, target, link)
	if err := maintainArchives(t.Context(), path, nil, time.Now(), make([]byte, 32768)); err != nil {
		t.Fatal(err)
	}
	requireFile(t, target, "keep")
	if _, err := os.Lstat(link); err != nil {
		t.Fatal(err)
	}
}
func TestArchiveCollisionAndCompressionFailureKeepSource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	now := time.Now()
	first, err := availableArchiveName(path, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(first+".gz", []byte("existing"), 0600)
	second, err := availableArchiveName(path, now, nil)
	if err != nil || second == first {
		t.Fatalf("collision %s %v", second, err)
	}
	os.WriteFile(first, []byte("source"), 0600)
	if err := compressArchive(t.Context(), first, make([]byte, 32768)); err == nil {
		t.Fatal("existing target must fail")
	}
	requireFile(t, first, "source")
	requireFile(t, first+".gz", "existing")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	os.WriteFile(second, []byte("cancelled"), 0600)
	if err := compressArchive(ctx, second, make([]byte, 32768)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	requireFile(t, second, "cancelled")
	if _, err := os.Stat(second + ".gz"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cancel published partial archive")
	}
	if _, err := os.Stat(second + ".gz.qms-tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cancel leaked temp")
	}
}

func TestArchiveCountUsesCollisionSequenceAndGroupsGzip(t *testing.T) {
	testPolicy(t, Settings{MaxBackups: 1, MaxAgeDays: 7})
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	stamp := time.Now().Add(-time.Hour).UTC().Format(archiveTimeFormat)
	oldest := filepath.Join(dir, "app-"+stamp+".log")
	middle := filepath.Join(dir, "app-"+stamp+"-2.log")
	latest := filepath.Join(dir, "app-"+stamp+"-10.log")
	for _, name := range []string{oldest, middle, latest, latest + ".gz"} {
		if err := os.WriteFile(name, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := maintainArchives(t.Context(), path, nil, time.Now(), make([]byte, 32768)); err == nil {
		t.Fatal("raw/gzip collision should be reported")
	}
	for _, name := range []string{oldest, middle} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatalf("older collision retained: %s", name)
		}
	}
	requireFile(t, latest, "keep")
	requireFile(t, latest+".gz", "keep")
}
