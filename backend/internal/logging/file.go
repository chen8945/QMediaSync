package logging

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const defaultLogFileMode = os.FileMode(0600)

type fileWriter struct {
	reserved  func(string) bool
	mu        sync.Mutex
	path      string
	file      *os.File
	mode      *os.FileMode
	size      int64
	closed    bool
	notify    func()
	openFile  func(string, os.FileMode) (*os.File, error)
	writeFile func(*os.File, []byte) (int, error)
}

func (w *fileWriter) Write(p []byte) (n int, err error) {
	policy := Snapshot()
	limit := int64(policy.MaxSizeMB) * 1024 * 1024
	n, err = w.write(p, limit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[ERROR] 日志写入失败 file=%q bytes=%d max_bytes=%d cause=%q\n", w.path, len(p), limit, SafeLogError(err))
	}
	return
}
func (w *fileWriter) write(p []byte, limit int64) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	if int64(len(p)) > limit {
		return 0, fmt.Errorf("单条日志大小 %d 超过上限 %d", len(p), limit)
	}
	if w.file == nil {
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	if w.size+int64(len(p)) > limit {
		if err := w.rotate(); err != nil {
			return 0, err
		}
	}
	write := w.writeFile
	if write == nil {
		write = func(f *os.File, p []byte) (int, error) { return f.Write(p) }
	}
	n, err := write(w.file, p)
	w.size += int64(n)
	return n, err
}
func (w *fileWriter) open() error {
	if err := os.MkdirAll(filepath.Dir(w.path), 0755); err != nil {
		return err
	}
	open := w.openFile
	if open == nil {
		open = openAppendLogFile
	}
	mode := defaultLogFileMode
	if w.mode != nil {
		mode = *w.mode
	}
	f, err := open(w.path, mode)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	w.file = f
	w.size = info.Size()
	return nil
}
func (w *fileWriter) rotate() error {
	info, err := w.file.Stat()
	if err != nil {
		return err
	}
	mode := info.Mode().Perm()
	w.mode = &mode
	archive, err := availableArchiveName(w.path, time.Now(), w.reserved)
	if err != nil {
		return err
	}
	f := w.file
	w.file = nil
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(w.path, archive); err != nil {
		return errors.Join(err, w.open())
	}
	if w.notify != nil {
		w.notify()
	}
	return w.open()
}
func (w *fileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.file == nil {
		return nil
	}
	f := w.file
	w.file = nil
	return f.Close()
}
