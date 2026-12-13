package logging

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

type sharedFile struct {
	writer  *fileWriter
	refs    int
	closing chan struct{}
}
type maintenanceRun struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// Runtime 管理固定全局日志的文件所有权和一个维护任务；构造不启动 goroutine。
type Runtime struct {
	mu           sync.Mutex
	files        map[string]*sharedFile
	wake         chan struct{}
	run          *maintenanceRun
	maintainFile func(context.Context, string, map[string]bool, time.Time, []byte) error
}

// NewRuntime 创建日志运行时；维护任务需由调用方显式启动。
func NewRuntime() *Runtime {
	return &Runtime{files: make(map[string]*sharedFile), wake: make(chan struct{}, 1), maintainFile: maintainArchives}
}

// PathKey 统一进程内文件路径，用于共享 writer 和排除活动日志。
func PathKey(name string) string {
	path, err := filepath.Abs(name)
	if err != nil {
		path = filepath.Clean(name)
	}
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	return path
}

// NewLogger 创建拥有文件引用的入口，console 为借用输出；任务日志不登记到维护目录。
func (r *Runtime) NewLogger(path string, console io.Writer, rotate bool) *QLogger {
	var output io.Writer
	var release func() error
	if rotate {
		key := PathKey(path)
		for {
			r.mu.Lock()
			entry := r.files[key]
			if entry != nil && entry.closing != nil {
				done := entry.closing
				r.mu.Unlock()
				<-done
				continue
			}
			if entry == nil {
				entry = &sharedFile{writer: &fileWriter{path: path, notify: r.Notify, reserved: r.isReserved}}
				r.files[key] = entry
			}
			entry.refs++
			r.mu.Unlock()
			output = entry.writer
			release = func() error {
				r.mu.Lock()
				entry.refs--
				if entry.refs != 0 {
					r.mu.Unlock()
					return nil
				}
				entry.closing = make(chan struct{})
				r.mu.Unlock()
				err := entry.writer.Close()
				r.mu.Lock()
				delete(r.files, key)
				close(entry.closing)
				r.mu.Unlock()
				return err
			}
			break
		}
	} else {
		f, err := openAppendLogFile(path, defaultLogFileMode)
		if err != nil {
			log.Printf("Failed to open log file: %v", err)
			output = os.Stdout
			console = nil
		} else {
			output = f
			release = f.Close
		}
	}
	if console != nil {
		output = io.MultiWriter(output, console)
	}
	logger := New(output)
	logger.release = release
	return logger
}

func (r *Runtime) isReserved(path string) bool {
	key := PathKey(path)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.files[key] != nil
}

// Notify 合并维护请求，不携带正文，也不等待维护。
func (r *Runtime) Notify() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Start 在应用装配完成后启动维护；重复调用无副作用。
func (r *Runtime) Start(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.run != nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	run := &maintenanceRun{cancel: cancel, done: make(chan struct{})}
	r.run = run
	go func() {
		defer close(run.done)
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		r.runMaintenance(ctx, ticker.C)
	}()
}

// Stop 取消维护并等待退出；普通文件 I/O 需要实际返回后才能完成停止。
func (r *Runtime) Stop() {
	r.mu.Lock()
	run := r.run
	if run != nil {
		run.cancel()
	}
	r.mu.Unlock()
	if run == nil {
		return
	}
	<-run.done
	r.mu.Lock()
	if r.run == run {
		r.run = nil
	}
	r.mu.Unlock()
}
func (r *Runtime) runMaintenance(ctx context.Context, ticks <-chan time.Time) {
	buffer := make([]byte, 32*1024)
	select {
	case <-r.wake:
	default:
	}
	r.maintain(ctx, buffer)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		case <-r.wake:
		}
		r.maintain(ctx, buffer)
	}
}
func (r *Runtime) maintain(ctx context.Context, buffer []byte) {
	r.mu.Lock()
	paths := make([]string, 0, len(r.files))
	active := make(map[string]bool, len(r.files))
	for key, entry := range r.files {
		paths = append(paths, entry.writer.path)
		active[key] = true
	}
	r.mu.Unlock()
	for _, path := range paths {
		if ctx.Err() != nil {
			return
		}
		if err := r.maintainFile(ctx, path, active, time.Now(), buffer); err != nil && ctx.Err() == nil {
			reportError("维护日志备份", err)
		}
	}
}
func reportError(operation string, err error) {
	fmt.Fprintf(os.Stderr, "[ERROR] %s cause=%q\n", operation, SafeLogError(err))
}
