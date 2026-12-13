package logging

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testPolicy(t *testing.T, s Settings) {
	t.Helper()
	old := Snapshot()
	Publish(s)
	t.Cleanup(func() { Publish(old) })
}
func requireFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("%s: got %q, %v; want %q", path, data, err, want)
	}
}
func TestFileRotationPreservesRecordsAndAppend(t *testing.T) {
	testPolicy(t, Settings{MaxSizeBytes: MinMaxSizeBytes})
	path := filepath.Join(t.TempDir(), "中文 日志", "app.log")
	r := NewRuntime()
	logger := r.NewLogger(path, nil, true)
	logger.SetFlags(0)
	record := strings.Repeat("x", 512*1024-1) + "\n"
	for range 2 {
		if err := logger.Output(2, record); err != nil {
			t.Fatal(err)
		}
	}
	if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "app-*.log")); len(matches) != 0 {
		t.Fatal("exact limit must not rotate")
	}
	reader, err := OpenReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := logger.Output(2, "tail"); err != nil {
		t.Fatal(err)
	}
	logger.Close()
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "app-*.log"))
	if len(matches) != 1 {
		t.Fatalf("archives: %v", matches)
	}
	requireFile(t, matches[0], record+record)
	requireFile(t, path, "tail\n")
	old, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(old, []byte(record+record)) {
		t.Fatalf("reader lost rotated file: %d %v", len(old), err)
	}
	logger = r.NewLogger(path, nil, true)
	logger.Info("restart")
	logger.Close()
	data, _ := os.ReadFile(path)
	if !bytes.HasPrefix(data, []byte("tail\n")) || !bytes.Contains(data, []byte("[INFO] restart")) {
		t.Fatalf("restart truncated: %q", data)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	logger.Info("late")
	logger.Close()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("closed logger reopened")
	}
}
func TestSharedPathAndBorrowedOutputs(t *testing.T) {
	testPolicy(t, Settings{MaxSizeBytes: MinMaxSizeBytes})
	r := NewRuntime()
	path := filepath.Join(t.TempDir(), "shared.log")
	console, err := os.CreateTemp(t.TempDir(), "console")
	if err != nil {
		t.Fatal(err)
	}
	defer console.Close()
	first := r.NewLogger(path, console, true)
	second := r.NewLogger(filepath.Join(filepath.Dir(path), ".", "shared.log"), nil, true)
	first.Info("first")
	first.Close()
	second.Info("second")
	second.Close()
	if _, err := console.WriteString("still owned by caller"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	for _, value := range []string{"[INFO] first", "[INFO] second"} {
		if !bytes.Contains(data, []byte(value)) {
			t.Fatalf("missing %s", value)
		}
	}
}
func TestMaintenanceDoesNotBlockWritesAndStopWaits(t *testing.T) {
	testPolicy(t, Settings{MaxSizeBytes: MinMaxSizeBytes})
	r := NewRuntime()
	a := r.NewLogger(filepath.Join(t.TempDir(), "a.log"), nil, true)
	b := r.NewLogger(filepath.Join(t.TempDir(), "b.log"), nil, true)
	defer a.Close()
	defer b.Close()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.maintainFile = func(ctx context.Context, path string, active map[string]bool, now time.Time, buffer []byte) error {
		once.Do(func() { close(entered); <-release })
		return nil
	}
	r.Start(t.Context())
	<-entered
	done := make(chan struct{})
	go func() {
		a.Info("a")
		b.Info("b")
		for range 10000 {
			r.Notify()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("maintenance blocked writes")
	}
	stopped := make(chan struct{})
	go func() { r.Stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("stop returned before maintenance exited")
	default:
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("stop failed to join")
	}
	r.Stop()
}
func TestFileFailureRecoversWithoutTruncation(t *testing.T) {
	testPolicy(t, Settings{MaxSizeBytes: MinMaxSizeBytes})
	path := filepath.Join(t.TempDir(), "app.log")
	w := &fileWriter{path: path}
	defer w.Close()
	record := bytes.Repeat([]byte("a"), 1024*1024)
	if _, err := w.Write(record); err != nil {
		t.Fatal(err)
	}
	// 临时替换活动路径，稳定触发 rename 失败；原句柄内容必须保持。
	held := path + ".held"
	if err := os.Rename(path, held); err != nil {
		t.Fatal(err)
	}
	if n, err := w.Write([]byte("next")); n != 0 || err == nil {
		t.Fatalf("failed rotation: %d %v", n, err)
	}
	requireFile(t, held, string(record))
	if n, err := w.Write([]byte("retry")); n != 5 || err != nil {
		t.Fatalf("retry: %d %v", n, err)
	}
	requireFile(t, path, "retry")
}
func TestConcurrentSettingsWritesAndClose(t *testing.T) {
	testPolicy(t, Settings{MaxSizeBytes: MinMaxSizeBytes})
	r := NewRuntime()
	logger := r.NewLogger(filepath.Join(t.TempDir(), "app.log"), nil, true)
	r.Start(t.Context())
	var workers sync.WaitGroup
	for worker := range 4 {
		workers.Go(func() {
			for i := range 100 {
				logger.Infof("worker %d record %d", worker, i)
			}
		})
	}
	workers.Go(func() {
		for i := range 100 {
			Publish(Settings{MaxSizeBytes: int64(1+i%2) * MinMaxSizeBytes, MaxBackups: 15 + i%2, MaxAgeDays: 7})
			r.Notify()
		}
	})
	workers.Wait()
	r.Stop()
	logger.Close()
	logger.Close()
}
func BenchmarkLoggerFiltered(b *testing.B) {
	old := Snapshot()
	Publish(Settings{})
	defer Publish(old)
	logger := New(io.Discard)
	b.ReportAllocs()
	for b.Loop() {
		logger.Debugf("%s %d", "hidden", 42)
	}
}
func BenchmarkLoggerFiles(b *testing.B) {
	for _, count := range []int{1, 5} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			old := Snapshot()
			Publish(Settings{MaxSizeBytes: MaxMaxSizeBytes})
			defer Publish(old)
			r := NewRuntime()
			loggers := make([]*QLogger, count)
			for i := range loggers {
				loggers[i] = r.NewLogger(filepath.Join(b.TempDir(), fmt.Sprintf("%d.log", i)), nil, true)
				defer loggers[i].Close()
			}
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				loggers[i%count].Info("normal message")
			}
		})
	}
}

func TestSlowFileDoesNotBlockOtherFiles(t *testing.T) {
	testPolicy(t, Settings{MaxSizeBytes: MinMaxSizeBytes})
	r := NewRuntime()
	dir := t.TempDir()
	a := r.NewLogger(filepath.Join(dir, "a.log"), nil, true)
	b := r.NewLogger(filepath.Join(dir, "b.log"), nil, true)
	defer a.Close()
	defer b.Close()
	entered, release := make(chan struct{}), make(chan struct{})
	r.files[PathKey(filepath.Join(dir, "a.log"))].writer.writeFile = func(file *os.File, p []byte) (int, error) { close(entered); <-release; return file.Write(p) }
	done := make(chan struct{})
	go func() { a.Info("slow"); close(done) }()
	<-entered
	other := make(chan struct{})
	go func() { b.Info("independent"); close(other) }()
	select {
	case <-other:
	case <-time.After(5 * time.Second):
		close(release)
		<-done
		t.Fatal("file A blocked file B")
	}
	close(release)
	<-done
}
func TestNewActiveOpenFailureKeepsArchiveAndRetries(t *testing.T) {
	testPolicy(t, Settings{MaxSizeBytes: MinMaxSizeBytes})
	path := filepath.Join(t.TempDir(), "app.log")
	calls := 0
	w := &fileWriter{path: path, openFile: func(name string, mode os.FileMode) (*os.File, error) {
		calls++
		if calls == 2 {
			return nil, os.ErrPermission
		}
		return openAppendLogFile(name, mode)
	}}
	defer w.Close()
	record := bytes.Repeat([]byte("a"), 1024*1024)
	if _, err := w.Write(record); err != nil {
		t.Fatal(err)
	}
	if n, err := w.Write([]byte("new")); n != 0 || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("new active open: %d %v", n, err)
	}
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "app-*.log"))
	if len(files) != 1 {
		t.Fatalf("missing archive %v", files)
	}
	requireFile(t, files[0], string(record))
	if n, err := w.Write([]byte("retry")); n != 5 || err != nil {
		t.Fatalf("retry: %d %v", n, err)
	}
	requireFile(t, path, "retry")
}

func TestPeriodicMaintenanceCleansIdleBackupsWithoutRotatingCurrent(t *testing.T) {
	testPolicy(t, Settings{MaxSizeBytes: MinMaxSizeBytes})
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	r := NewRuntime()
	logger := r.NewLogger(path, nil, true)
	defer logger.Close()
	logger.Info("idle current")
	completed := make(chan struct{}, 4)
	r.maintainFile = func(ctx context.Context, path string, active map[string]bool, now time.Time, buffer []byte) error {
		err := maintainArchives(ctx, path, active, now, buffer)
		completed <- struct{}{}
		return err
	}
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { r.runMaintenance(ctx, ticks); close(done) }()
	defer func() { cancel(); <-done }()
	<-completed
	expired := filepath.Join(dir, "app-2000-01-01T00-00-00.000.log")
	if err := os.WriteFile(expired, []byte("expired"), 0600); err != nil {
		t.Fatal(err)
	}
	ticks <- time.Now()
	select {
	case <-completed:
	case <-time.After(5 * time.Second):
		t.Fatal("periodic maintenance missed")
	}
	if _, err := os.Stat(expired); !os.IsNotExist(err) {
		t.Fatalf("idle archive not removed: %v", err)
	}
	data, _ := os.ReadFile(path)
	if !bytes.Contains(data, []byte("idle current")) {
		t.Fatal("current file changed")
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "app-*.log*"))
	if len(matches) != 0 {
		t.Fatalf("maintenance rotated current: %v", matches)
	}
}

func TestLoggerLongPathReadAppendAndRemove(t *testing.T) {
	testPolicy(t, Settings{MaxSizeBytes: MinMaxSizeBytes})
	path := t.TempDir()
	for range 10 {
		path = filepath.Join(path, "中文-path-with-spaces")
	}
	path = filepath.Join(path, "app.log")
	r := NewRuntime()
	logger := r.NewLogger(path, nil, true)
	logger.Info("long path")
	logger.Close()
	file, err := OpenReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(file)
	closeErr := file.Close()
	if readErr != nil || closeErr != nil || !bytes.Contains(data, []byte("long path")) {
		t.Fatalf("long path: %v %v", readErr, closeErr)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeMaxSizeBytesBounds(t *testing.T) {
	tests := []struct {
		name  string
		input int64
		want  int64
	}{
		{name: "zero falls back to default", input: 0, want: DefaultMaxSizeBytes},
		{name: "negative falls back to default", input: -1, want: DefaultMaxSizeBytes},
		{name: "below min falls back to default", input: MinMaxSizeBytes - 1, want: DefaultMaxSizeBytes},
		{name: "exact min accepted", input: MinMaxSizeBytes, want: MinMaxSizeBytes},
		{name: "custom middle byte value accepted", input: 15*1024*1024 + 512, want: 15*1024*1024 + 512},
		{name: "exact max accepted", input: MaxMaxSizeBytes, want: MaxMaxSizeBytes},
		{name: "above max falls back to default", input: MaxMaxSizeBytes + 1, want: DefaultMaxSizeBytes},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Normalize(Settings{MaxSizeBytes: tc.input})
			if got.MaxSizeBytes != tc.want {
				t.Fatalf("Normalize(MaxSizeBytes=%d).MaxSizeBytes = %d, want %d", tc.input, got.MaxSizeBytes, tc.want)
			}
		})
	}
}
